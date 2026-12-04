//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace

package runtime

// Carried log entries under reference counting (design L2-rc-threads s3, L2-threads-windows s9). An entry
// (slot, old, counted) left in a log by lxrFlushLogs, or added by a promotion inside an open bulk range,
// says: the slot's counted value is old, whatever it holds now, until the entry is applied at a pause
// after the range has closed. Every step of a pause that reads what a slot counts goes through
// lxrSlotCounted. Only threads have bulk ranges; elsewhere the table stays empty.

import "unsafe"

var (
	lxrCarried  lxrList // addresses of carried entries (*lxrEntry), lxrNCarried of them
	lxrNCarried uintptr
	lxrAnyRange bool // some thread had a bulk range open when this pause stopped the world
)

// lxrCarriedReset finds the entries the flush left in the logs. World stopped, after lxrFlushLogs.
func lxrCarriedReset() {
	for {
		if _, ok := lxrCarried.pop(); !ok {
			break
		}
	}
	lxrNCarried = 0
	lxrAnyRange = lxrBulkAny()
	if lxrPlantedNoCarry() {
		lxrAnyRange = false // TINYGO_LXR_NO_CARRY=1: the planted bug of the T-069 tests ignores them all
		return
	}
	for th := immixRegistry; th != nil; th = th.next {
		for p := th.log.full; p != 0; p = (*lxrChunk)(unsafe.Pointer(p)).next {
			c := (*lxrChunk)(unsafe.Pointer(p))
			for i := uintptr(0); i < c.n; i++ {
				if e := &c.entries[i]; e.slot&^1 != 0 {
					lxrCarriedAdd(e)
					if e.slot&1 != 0 && lxrTPhase == lxrTMarking && lxrPlant() != 3 {
						// the value the slot held before the copy: a snapshot edge, like an applied entry's
						// (design L3-threads-concurrent, review finding 1)
						if obj, kind := lxrFind(e.old); obj != 0 {
							lxrTReach(obj, kind)
						}
					}
				}
			}
		}
	}
}

// lxrCarriedRoots counts what each carried slot holds now as a root of this pause: a copy may have moved
// a value there that no counted reference holds any more, or a young one that would otherwise not be
// promoted and be swept with its line. The count is taken back at the next pause, like any root's.
func lxrCarriedRoots() {
	lxrPhase = lxrPhaseRoot
	for p := lxrCarried.top; p != 0; p = (*lxrListChunk)(unsafe.Pointer(p)).next {
		c := (*lxrListChunk)(unsafe.Pointer(p))
		for i := uintptr(0); i < c.n; i++ {
			e := (*lxrEntry)(unsafe.Pointer(c.items[i]))
			lxrVisit(0, *(*uintptr)(unsafe.Pointer(e.slot &^ 1)))
		}
	}
}

func lxrCarriedAdd(e *lxrEntry) {
	lxrCarried.push(uintptr(unsafe.Pointer(e)))
	lxrNCarried++
}

// lxrCarriedFind returns the carried entry of slot, or nil. Linear: carried entries are rare and few
// (one copy per thread at most is in flight at a pause). No closures here: nothing in a pause may
// allocate.
func lxrCarriedFind(slot uintptr) *lxrEntry {
	for p := lxrCarried.top; p != 0; p = (*lxrListChunk)(unsafe.Pointer(p)).next {
		c := (*lxrListChunk)(unsafe.Pointer(p))
		for i := uintptr(0); i < c.n; i++ {
			if e := (*lxrEntry)(unsafe.Pointer(c.items[i])); e.slot&^1 == slot {
				return e
			}
		}
	}
	return nil
}

// lxrSlotCounted returns the value slot counts and whether it counts it: the carried entry's old value,
// or what the slot holds now and its counted bit.
func lxrSlotCounted(slot, value uintptr) (uintptr, bool) {
	if lxrNCarried != 0 {
		if e := lxrCarriedFind(slot); e != nil {
			return e.old, e.slot&1 != 0
		}
	}
	return value, lxrBitGet(&lxrCounted, slot)
}

// lxrDropCarried forgets the carried entries of slots in [start, end), an object being freed: what they
// counted was released by the kill (lxrSlotCounted), or is dropped with the object by the backup trace.
func lxrDropCarried(start, end uintptr) {
	for p := lxrCarried.top; p != 0; p = (*lxrListChunk)(unsafe.Pointer(p)).next {
		c := (*lxrListChunk)(unsafe.Pointer(p))
		for i := uintptr(0); i < c.n; i++ {
			if e := (*lxrEntry)(unsafe.Pointer(c.items[i])); e.slot&^1 >= start && e.slot&^1 < end {
				e.slot = 0 // a tombstone: the flush skips it
			}
		}
	}
}

// lxrPromoteSlot counts a slot of an object being promoted. Inside a bulk range that is still open, a copy
// may store into the slot after this pause without logging: the slot is counted but not armed, and an
// entry carries its epoch to the pause after the copy (design L2-rc-threads s3 point 2).
func lxrPromoteSlot(slot, value uintptr) {
	if !lxrAnyRange || !lxrBulkCovers(slot) {
		lxrCountSlot(slot, value)
		return
	}
	var counted uintptr
	if obj, kind := lxrResolve(value); obj != 0 {
		lxrInc(obj, kind)
		lxrBitSet(&lxrCounted, slot)
		counted = 1
		if lxrTPhase == lxrTMarking {
			lxrTReach(obj, kind)
		}
	} else {
		lxrBitClear(&lxrCounted, slot)
	}
	th := immixLogState()
	lxrPush(&th.log, slot|counted, value)
	c := (*lxrChunk)(unsafe.Pointer(th.log.full))
	lxrCarriedAdd(&c.entries[c.n-1])
}
