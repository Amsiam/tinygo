//go:build gc.immix && gcbarrier && gc.lxr && gcsatb

package runtime

import "unsafe"

// The snapshot-at-the-beginning trace of -gc=lxr (step S5.1, DESIGN.md section 14.9;
// LXR paper, sections 3.2.2 and 3.3). Selected with -tags=gcsatb; in this step
// nothing uses its result except the debug check below.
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
//	    was allocated after the snapshot, and counts as live for this trace.
//
// The trace can only be finished at a pause, after that pause's S1: until then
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
	satbBits   unsafe.Pointer // one bit per granule: marked by the trace
	satbStack  unsafe.Pointer // []uintptr, marked objects not yet scanned
	satbSnap   unsafe.Pointer // debug builds: the stop-the-world marks at the start
	satbTop    uintptr
	satbActive bool
	satbAuto   = true  // start a trace at every count-only pause that has none
	satbArm    bool    // start one at the next, once (tests)
	satbBudget = 16384 // words one slice scans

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
// rule S1, then the decision that the trace is finished. The old values are still
// counted at this point.
func satbAtPause() {
	if !satbActive {
		return
	}
	for i := uintptr(0); i < rcLogDone; i++ {
		satbMarkValue(barrierEntryAt(i).old)
	}
	if satbTop != 0 {
		return // the worker has not scanned everything: go on after the pause
	}
	satbCompleted++
	if gcVerify {
		satbCheck()
	}
	if gcStats {
		println("gc satb: trace complete: marked", uint(satbMarked), "objects in all;",
			"snapshot check", uint(satbCheckedA), "objects,", uint(satbBadA), "missed;",
			"reachable at the end", uint(satbCheckedB), "objects,", uint(satbBadB), "unmarked")
	}
	satbEnd()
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
	if satbActive || !rcByCounts || !rcWorkerCapable || !(satbAuto || satbArm) {
		return
	}
	satbArm = false
	satbActive = true
	satbStarted++
	if gcVerify {
		memmove(satbSnap, markBits, satbMapBytes())
	}
	for i := uintptr(0); i < rootCurN; i++ {
		satbMark(*(*uintptr)(unsafe.Add(rootCur, i*8)))
	}
}
