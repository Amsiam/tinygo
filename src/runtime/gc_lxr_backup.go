//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace

package runtime

// The backup trace (design L2 section 7). Reference counting never frees a cycle, and a count that reached
// 3 stays. At the end of a pause, when the counted heap has grown enough since the last trace (or the heap
// is full, or the program called runtime.GC), the heap is traced from the roots, every counted object that
// is not reached is freed, and the counts of the others are computed again from what refers to them now.
//
// The trace runs after the pause has applied everything, so the books are exact: a slot of a counted
// object is marked counted exactly when it refers to a counted object. The trace follows those slots, and
// the words of roots and of reached objects without a precise layout. The root set it finds replaces the
// one of the pause: a stack that nothing refers to any more is no longer a root.

import (
	"internal/gclayout"
	"unsafe"
)

const lxrTraceFloor = 8 << 20 // no trace for a counted heap smaller than this

// lxrTraceShare is the part, in percent, of the growth GOGC allows that may pass before a sliced trace
// starts (a stop-the-world trace waits for all of it). A sliced trace frees later, so it starts earlier:
// 100, 50 and 25 were measured on a cyclic test (peak RSS 154, 133, 107 MB); 50 is a compromise.
var lxrTraceShare uint64 = 50

var (
	lxrTraceWanted    bool
	lxrLiveAfterTrace uint64
	lxrNTraceFreed    uintptr
	lxrWork, lxrSeen  lxrList // to scan; all reached objects
)

// lxrRequestTrace makes the next pause end with a backup trace.
func lxrRequestTrace() { lxrTraceWanted = true }

// lxrTraceDue: pacing. GOGC applies to the counted heap as it does to the allocation between pauses:
// by default a trace runs when the counted bytes have doubled since the last one.
func lxrTraceDue() bool {
	if lxrTraceWanted {
		return true
	}
	if immixPacingOff {
		return false
	}
	share := uint64(100)
	if lxrSliced {
		share = lxrTraceShare
	}
	limit := lxrLiveAfterTrace + lxrLiveAfterTrace*immixPercent*share/10000
	return immixLiveBytes > max(limit, lxrTraceFloor)
}

// lxrLive returns the counted object containing the address, if any.
func lxrLive(addr uintptr) (obj, kind uintptr) {
	obj, kind = lxrFind(addr)
	if obj != 0 && lxrRCGet(obj) == 0 {
		return 0, 0
	}
	return obj, kind
}

func lxrMarked(obj uintptr) (p *uint64, m uint64) {
	g := (obj - immixBase) >> immixGranuleShift
	return (*uint64)(unsafe.Pointer(immixMarks.base + (g>>6)<<3)), 1 << (g & 63)
}

func lxrReach(obj, kind uintptr) {
	if w, m := lxrMarked(obj); *w&m == 0 {
		*w |= m
		lxrWork.push(obj | kind)
	}
}

func lxrVisitBackup(slot, value uintptr) {
	switch lxrPhase {
	case lxrPhaseTraceRoot:
		if obj, kind := lxrLive(value); obj != 0 {
			// Once in the root set. The counted bit of the header word, which is never a slot, notes it.
			if !lxrBitSet(&lxrCounted, obj) {
				lxrRootsOld.push(obj | kind)
			}
			lxrReach(obj, kind)
		}
	case lxrPhaseTraceSlot:
		if v, counted := lxrSlotCounted(slot, value); counted {
			obj, kind := lxrLive(v)
			if obj == 0 {
				lxrBroken("backup trace: a counted slot refers to nothing", slot, v)
			}
			lxrReach(obj, kind)
		}
		if lxrNCarried != 0 && lxrCarriedFind(slot) != nil {
			// What a carried slot holds now may be held by it alone (a copy moved it here): it is
			// reachable, and is counted when the entry is applied (design L2-rc-threads s3 point 3).
			if obj, kind := lxrLive(value); obj != 0 {
				lxrReach(obj, kind)
			}
		}
	case lxrPhaseRecount:
		if value, counted := lxrSlotCounted(slot, value); counted {
			obj, _ := lxrFind(value)
			lxrRCInc(obj)
		}
	}
}

func lxrBackupTrace() {
	lxrTraceWanted = false
	lxrNTraceFreed = 0
	for {
		if _, ok := lxrRootsOld.pop(); !ok {
			break
		}
	}
	memzero(unsafe.Pointer(immixMarks.base), immixTop<<(immixBlockShift-immixGranuleShift-3))

	lxrPhase = lxrPhaseTraceRoot
	gcMarkReachable()
	lxrFinalizerRoots(true) // objects whose finalizer is due or running: what they use is not due yet
	lxrBackupDrain()
	// Finalizers (T-072): a registered object the roots did not reach is due. Then the whole table is a
	// root like in every pause, so those objects and what they reach survive until the finalizer has run.
	lxrFinalizerDetect()
	lxrPhase = lxrPhaseTraceRoot
	lxrFinalizerRoots(false)
	lxrBackupDrain()

	// Free what was not reached; the rest starts again from zero.
	for b := uintptr(0); b < immixTop; b++ {
		switch immixEntry(b).state {
		case immixBlockImmix:
			first := (immixBlockAddr(b) - immixBase) >> immixGranuleShift
			for g := first; g < first+immixBlockSize>>immixGranuleShift; g += 4 {
				by := *(*uint8)(unsafe.Pointer(immixStarts.base + g>>2))
				for i := uintptr(0); by != 0; i, by = i+1, by>>2 {
					if kind := uintptr(by & 3); kind != 0 {
						lxrRetire(immixBase+(g+i)<<immixGranuleShift, kind)
					}
				}
			}
		case immixBlockLosHead:
			lxrRetire(immixBlockAddr(b), immixKindLarge)
		}
	}

	// Count again: one for the roots, one for every counted slot of a survivor.
	for {
		e, ok := lxrRootsOld.pop()
		if !ok {
			break
		}
		obj := e &^ (immixGranule - 1)
		if w, m := lxrMarked(obj); *w&m == 0 {
			lxrBroken("backup trace: the root set holds an object the trace did not reach", obj, 0)
		}
		lxrRCInc(obj)
		lxrBitClear(&lxrCounted, obj)
		lxrKept.push(e)
	}
	lxrRootsOld, lxrKept = lxrKept, lxrRootsOld
	for {
		e, ok := lxrSeen.pop()
		if !ok {
			break
		}
		lay, payload, n := lxrPayload(e&^(immixGranule-1), e&(immixGranule-1))
		if lay != uintptr(gclayout.Conservative) && !gcLayout(lay).pointerFree() {
			lxrPhase = lxrPhaseRecount
			gcLayout(lay).scan(payload, n)
		}
	}
	lxrPhase = lxrPhaseOff
	lxrLiveAfterTrace = immixLiveBytes
}

// lxrBackupDrain scans every object marked so far, and what they reach, in the trace's phases.
func lxrBackupDrain() {
	for {
		e, ok := lxrWork.pop()
		if !ok {
			break
		}
		lxrSeen.push(e)
		lay, payload, n := lxrPayload(e&^(immixGranule-1), e&(immixGranule-1))
		if lay == uintptr(gclayout.Conservative) {
			lxrPhase = lxrPhaseTraceRoot
			if !lxrRunningStack(payload, n) { // the running stack: scanned at the register push
				markRoots(payload, payload+n)
			}
		} else if !gcLayout(lay).pointerFree() {
			lxrPhase = lxrPhaseTraceSlot
			gcLayout(lay).scan(payload, n)
		}
	}
}

// lxrRetire deals with one object after the trace.
func lxrRetire(obj, kind uintptr) {
	if lxrRCGet(obj) == 0 {
		return // already dead
	}
	if w, m := lxrMarked(obj); *w&m == 0 {
		lxrNTraceFreed++
		lxrFree(obj, kind)
		return
	}
	lxrRCSet(obj, 0)
}
