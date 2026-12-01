//go:build gc.immix && gcbarrier && gc.lxr && !gcnosatb

package runtime

import "unsafe"

// The snapshot-at-the-beginning trace of -gc=lxr (step S5.1, DESIGN.md section 14.9;
// LXR paper, sections 3.2.2 and 3.3). On by default for -gc=lxr with the threads
// scheduler (S5.3 measured it; -tags=gcnosatb leaves it out). In S5.1 only the
// debug check used its result; since S5.2 it reclaims what counting cannot free.
//
// A trace starts in a count-only pause, seeded with the pause's roots (the objects
// the root scan hit; their counts are at least 1 by then). The worker thread goes on
// from there, a slice at a time under gcLock, so a slice never runs next to a pause,
// a death or a sweep, and only the mutators' fast paths run beside it. It marks
// objects with a count above 0 ("mature only": an object with count 0 is dead, or
// young and not yet counted) and follows their pointer fields.
//
// What keeps the marks complete while the program changes the heap:
//
//	S1  the old value of every logged field is marked at each pause: it was in the
//	    snapshot, and the field may be overwritten before the trace reads it;
//	S2  an object that dies (count 0) marks what its fields refer to, before it is
//	    hidden: the trace can no longer read them from it;
//	S3  an object that is promoted (count 0 to 1) while a trace runs is marked: it
//	    was allocated after the snapshot, and counts as live for this trace;
//	S4  the roots of a pause are marked before the trace may finish at it (found
//	    by a load test in S5.3: see satbAtPause).
//
// The trace can only be finished at a pause, after that pause's S1 and S4: until then
// an overwritten value that the trace has not seen is still in the log.
//
// Marks are kept apart from markBits, which the stop-the-world trace and the debug
// verifier use. A full collection cancels the trace.
//
// Deviation from the paper: the paper's tracer runs without a lock and marks
// atomically. Here every slice holds gcLock, which rules out races with the sweep
// and with memory reuse in this step, where a mistake would otherwise show up only
// as a rare crash. Marking needs no atomics for the same reason.

var (
	satbBits      unsafe.Pointer // one bit per granule: marked by the trace
	satbStack     unsafe.Pointer // []uintptr, marked objects not yet scanned
	satbSnap      unsafe.Pointer // debug builds: the stop-the-world marks at the start
	satbTop       uintptr
	satbActive    bool
	satbAuto      bool   // start a trace at every count-only pause that has none (tests)
	satbArm       bool   // start one at the next, once (tests)
	satbWant      bool   // the policy asks for one: the growth or sticky rule fired
	satbPolicy    = true // the policy may ask (tests switch it off)
	satbDone      bool   // a trace finished and reclaimed in this pause
	satbFinishing bool   // the trace is finished and reclaims after this pause's decrements

	satbFreedObjs, satbFreedBytes uint64  // objects the trace reclaimed
	satbBudget                    = 16384 // words one slice scans

	satbStarted, satbCompleted, satbCancelled uint64
	satbMarked                                uint64 // objects marked, all traces
	satbCheckedA, satbBadA                    uint64 // debug: objects the snapshot check looked at, and missed
	satbCheckedB, satbBadB                    uint64 // debug: the same for objects reachable when the trace completed
)

// satbPending reports whether the worker has marks to scan.
func satbPending() bool { return satbActive && satbTop != 0 }

func satbMapBytes() uintptr { return (heapBlocks*granulesPerBlock + 63) / 64 * 8 }

func initSatb() {
	satbBits = reserve((maxBlocks*granulesPerBlock + 63) / 64 * 8)
	satbStack = reserve(rcQueueCap * 8) // an object is pushed once per trace
	if gcVerify {
		satbSnap = reserve((maxBlocks*granulesPerBlock + 63) / 64 * 8)
	}
}

// satbMark marks the object at granule s, if it has a count and no mark yet, and
// queues it for scanning. Under gcLock.
func satbMark(s uintptr) {
	if rcGet(rcTable, s) == 0 || bmGet(satbBits, s) {
		return
	}
	bmSet(satbBits, s)
	satbMarked++
	if bmGet(noscanBits, s) {
		return
	}
	if satbTop == rcQueueCap {
		runtimeFatal("gc: trace mark stack overflow")
	}
	*(*uintptr)(unsafe.Add(satbStack, satbTop*8)) = s
	satbTop++
}

// satbMarkValue marks the object a pointer value refers to.
func satbMarkValue(v uintptr) {
	if isOnHeap(v) {
		if t, ok := findObject(v); ok {
			satbMark(t)
		}
	}
}

// satbMarkFields marks what the pointer fields of the object at granules [s, e]
// refer to, and returns the words it looked at.
func satbMarkFields(s, e uintptr) uint64 {
	base := heapBase + s<<granuleShift
	n := (e + 1 - s) * 2
	for k := uintptr(0); k < n; k++ {
		if wordIsPointer(s, k) {
			satbMarkValue(*(*uintptr)(unsafe.Pointer(base + k*8)))
		}
	}
	return uint64(n)
}

// satbPromoted is rule S3: the object at granule s was just counted for the first
// time.
func satbPromoted(s uintptr) {
	if satbActive && !bmGet(satbBits, s) {
		bmSet(satbBits, s)
		satbMarked++
	}
}

// satbDeath is rule S2: the object at granules [s, e] just died and is about to be
// hidden.
func satbDeath(s, e uintptr) {
	if satbActive {
		satbMarkFields(s, e)
	}
}

// satbSlice scans marked objects until about budget words are done or none is left,
// and returns whether some are left. Under gcLock.
func satbSlice(budget int) bool {
	last := heapBlocks*granulesPerBlock - 1
	for done := 0; satbActive && satbTop != 0 && done < budget; {
		satbTop--
		s := *(*uintptr)(unsafe.Add(satbStack, satbTop*8))
		// It may have died since it was marked (S2 has dealt with its fields) and
		// its memory may belong to another object by now.
		if !bmGet(startBits, s) || rcGet(rcTable, s) == 0 {
			continue
		}
		e, _ := bmNext(endBits, s, last)
		done += int(satbMarkFields(s, e))
	}
	return satbPending()
}

// satbCancel drops a trace in progress.
func satbCancel() {
	if satbActive {
		satbCancelled++
		satbEnd()
	}
}

func satbEnd() {
	memzero(satbBits, satbMapBytes())
	satbTop = 0
	satbActive = false
}

// satbAtPause runs in every pause, after the increments and before any decrement:
// rules S1 and S4, then the decision that the trace is finished. The old values are
// still counted at this point.
//
//	S4  the pause's roots are marked: an object a root refers to is reachable now
//	    whatever the trace saw (a stack word may refer to an object the trace found
//	    unreachable at its start: a stale word, or one in a part of the stack that
//	    was not live then), and every root holds a count that is only given back one
//	    pause later. Reclaiming such an object would leave that decrement for
//	    memory that may belong to another object by then. If marking a root finds
//	    work, the trace is not finished at this pause.
func satbAtPause() {
	if !satbActive {
		return
	}
	for i := uintptr(0); i < rcLogDone; i++ {
		satbMarkValue(barrierEntryAt(i).old)
	}
	for i := uintptr(0); i < rootCurN; i++ {
		satbMark(*(*uintptr)(unsafe.Add(rootCur, i*8)))
	}
	if satbTop != 0 {
		return // the worker has not scanned everything: go on after the pause
	}
	satbCompleted++
	if gcVerify {
		satbCheck()
	}
	satbFinishing = true
	// Everything this pause queues is applied before the world runs again: no
	// decrement may be left that refers to an object just reclaimed, whose memory
	// the allocator could hand out again before it is applied.
	rcLazyEpoch = false
}

// satbFinish runs in the same pause, after its decrements were applied: reclaiming
// only now means that none of them (the roots of the pause before, the old values,
// the references of objects that died) is left to reach an object that is gone.
func satbFinish() {
	if !satbFinishing {
		return
	}
	satbFinishing = false
	satbReclaim()
	rcDrainDecrements(rcAllWork) // what the reclaimed objects held
	satbDone = true
	if gcStats {
		println("gc satb: trace complete: reclaimed", uint(satbFreedObjs), "objects", uint(satbFreedBytes), "bytes in all; marked", uint(satbMarked), "objects in all;",
			"snapshot check", uint(satbCheckedA), "objects,", uint(satbBadA), "missed;",
			"reachable at the end", uint(satbCheckedB), "objects,", uint(satbBadB), "unmarked")
	}
	satbEnd()
}

// satbReclaim runs when a trace is finished, in the pause: an object with a count
// that the trace did not mark was unreachable when the trace started and cannot
// have become reachable (the rules S1 to S3), so it is garbage that counting could
// not see (a cycle, or a count that stuck). It does what death does: it gives
// back the references it held and is hidden. Pinned objects stay. Objects with
// finalizers were roots of the trace, so none is reclaimed here.
//
// What the object held is decremented only where the referent lives on: a
// referent the trace did not mark is reclaimed too, with its count cleared.
func satbReclaim() {
	for b := uintptr(0); b < heapBlocks; b++ {
		if st := blockStateOf(b); st == blockFree || st == blockLargeTail {
			continue
		}
		lo := b * granulesPerBlock
		words := (*[rcBlockWords]uint64)(unsafe.Add(rcTable, b*rcBlockWords*8))
		for w, v := range words {
			for k := uintptr(0); v != 0; k, v = k+1, v>>rcBits {
				if v&rcSticky == 0 {
					continue
				}
				s := lo + uintptr(w)*rcPerWord + k
				if bmGet(satbBits, s) || bmGet(pinBits, s) || !bmGet(startBits, s) {
					continue
				}
				satbReclaimObject(s)
			}
		}
	}
}

func satbReclaimObject(s uintptr) {
	e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
	noscan := bmGet(noscanBits, s)
	base := heapBase + s<<granuleShift
	if !noscan {
		for k := uintptr(0); k < (e+1-s)*2; k++ {
			if !wordIsPointer(s, k) {
				continue
			}
			v := *(*uintptr)(unsafe.Pointer(base + k*8))
			if t, ok := findObject(v); ok && (bmGet(satbBits, t) || bmGet(pinBits, t)) {
				rcQueueDec(v)
			}
		}
	}
	n := uint64(e+1-s) << granuleShift
	satbFreedObjs++
	satbFreedBytes += n
	if liveBytes >= n && liveObjects > 0 {
		liveBytes -= n
		liveObjects--
	}
	rcPut(rcTable, s, 0)
	rcBlockDirty(s / granulesPerBlock)
	rcHide(s, e, noscan)
	if gcVerify {
		// A live object freed by mistake then shows as garbage, not as a stale copy.
		for k := uintptr(0); k < (e+1-s)*2; k++ {
			*(*uintptr)(unsafe.Pointer(base + k*8)) = uintptr(0xdeaddeaddeaddead & uint64(^uintptr(0)))
		}
	}
}

// satbAfterSweep runs at the end of every collection: after a trace reclaimed, the
// growth and sticky rules start from what is live now, as after a full collection.
func satbAfterSweep() {
	if satbDone {
		satbDone = false
		rcLastFull = liveBytes
		rcStickyNew = 0
	}
}

// satbChoose is called by rcChooseKind with the reason it found for a full
// collection. Where a trace can run beside the program, the growth and sticky rules
// start one instead and the collection frees by counts.
func satbChoose(why string) string {
	if satbPolicy && rcWorkerCapable && (why == "growth" || why == "sticky") {
		satbWant = true
		return ""
	}
	return why
}

// satbCheck compares the trace with the stop-the-world marks of this debug build:
//
//	A  every object reachable at the start of the trace that still has a count
//	   must be marked (the trace's guarantee; a miss is fatal);
//	B  every object reachable now that has a count must be marked (what reclaiming
//	   at this pause would rely on). A stale word on a stack can make an object that
//	   was unreachable at the start reachable by the roots' reckoning, so this one
//	   is reported, and the tests that scrub their stacks require zero.
func satbCheck() {
	last := heapBlocks*granulesPerBlock - 1
	bad := 0
	for s, ok := bmNext(startBits, 0, last); ok; s, ok = bmNext(startBits, s+1, last) {
		if rcGet(rcTable, s) != 0 {
			marked := bmGet(satbBits, s)
			if bmGet(satbSnap, s) {
				satbCheckedA++
				if !marked {
					satbBadA++
					bad++
					if bad <= 16 {
						println("gc satb: the trace missed object", heapBase+s<<granuleShift, "reachable at its start, count",
							uint(rcGet(rcTable, s)), "layout id", uint(*(*uint16)(unsafe.Add(layoutIDs, s*2))))
					}
				}
			}
			if bmGet(markBits, s) {
				satbCheckedB++
				if !marked {
					satbBadB++
				}
			}
		}
		if s == last {
			break
		}
	}
	if bad != 0 {
		runtimeFatal("gc satb: the trace missed reachable objects")
	}
}

// satbMaybeStart runs at the end of a count-only pause's epoch, with the pause's
// roots still in rootCur.
func satbMaybeStart() {
	if satbActive || !rcByCounts || !rcWorkerCapable || !(satbAuto || satbArm || satbWant) {
		return
	}
	satbArm, satbWant = false, false
	satbActive = true
	satbStarted++
	if gcVerify {
		memmove(satbSnap, markBits, satbMapBytes())
	}
	for i := uintptr(0); i < rootCurN; i++ {
		satbMark(*(*uintptr)(unsafe.Add(rootCur, i*8)))
	}
}
