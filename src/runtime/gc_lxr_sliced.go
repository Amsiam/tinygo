//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace

package runtime

// The sliced backup trace (design L3 section 3, revised after review): a snapshot-at-the-beginning trace
// whose work runs in the same slices as the lazy decrements, so that a pause does not hold the whole
// trace. It reclaims cycles and objects whose counts are stuck at 3 among those dead at the snapshot.
//
// Marking: it starts at the end of a pause from that pause's roots (every stack and live conservative
// object included) and follows every word of a precise slot that resolves to a counted object. While it
// marks, the counted old values of logged slots are marked too (the first store into an armed slot logs
// the value the slot held at the snapshot), objects promoted later are marked without scanning, and an
// object freed by counting first marks what it referred to.
//
// Finishing: at the first pause where nothing is left to mark, every counted object that is not marked was
// garbage at the snapshot and still is. The slices free those, taking back only the counts they hold on
// marked objects. Meanwhile no root or slot may resolve to them (lxrResolve). Counts are not recomputed:
// a stuck count on a live object stays stuck (the stop-the-world trace, kept for a full heap and
// runtime.GC, recomputes them).

import (
	"internal/gclayout"
	"unsafe"
)

// A sliced trace still running after this many pauses is finished by a stop-the-world one.
const lxrTMaxPauses = 32

const (
	lxrTOff = iota
	lxrTMarking
	lxrTFinishing
)

var (
	lxrTPhase     uint8
	lxrTWork      lxrList      // marked objects to scan
	lxrTScan      lxrKillState // the object being scanned, a chunk at a time
	lxrTBlock     uintptr      // finishing: next block to look at
	lxrTCondemned lxrList      // finishing: released, to be freed when all are released
	lxrTPauses    uintptr      // pauses since the trace started
	lxrTAlloc     uint64       // bytes allocated since the trace started, counted at pauses (lxrTStalled)
	lxrNTraces    uintptr      // sliced traces completed
	lxrNAbandoned uintptr      // sliced traces replaced by a stop-the-world one
)

func lxrTBit(obj uintptr) (p *uint64, m uint64) {
	g := (obj - immixBase) >> immixGranuleShift
	return (*uint64)(unsafe.Pointer(lxrTMarks.base + (g>>6)<<3)), 1 << (g & 63)
}

func lxrTIsMarked(obj uintptr) bool {
	p, m := lxrTBit(obj)
	return *p&m != 0
}

func lxrTMark(obj uintptr) {
	p, m := lxrTBit(obj)
	*p |= m
}

// lxrTReach marks a counted object and queues it for scanning.
func lxrTReach(obj, kind uintptr) {
	if lxrRCGet(obj) == 0 {
		return // young (kept anyway) or dead
	}
	if p, m := lxrTBit(obj); *p&m == 0 {
		*p |= m
		lxrTWork.push(obj | kind)
	}
}

func lxrTReachValue(slot, value uintptr) {
	find := lxrFindCounted
	if lxrPlant() == 4 {
		find = lxrFind
	}
	if obj, kind := find(value); obj != 0 {
		lxrTReach(obj, kind)
	}
}

// lxrFindCounted is lxrFind for a slice, which on threads runs beside other threads: it returns the
// counted object containing addr, and reads an object's header only once its count says the object is
// counted. Another thread may be clearing and filling a hole at that moment, under a stale start bit; a
// hole's counts are all zero (design L3-threads-concurrent, review finding 2).
func lxrFindCounted(addr uintptr) (obj, kind uintptr) {
	off := addr - immixBase
	if off >= immixTop<<immixBlockShift {
		return 0, 0
	}
	blk := off >> immixBlockShift
	switch e := immixEntry(blk); e.state {
	case immixBlockImmix:
		g := off >> immixGranuleShift
		first := blk << (immixBlockShift - immixGranuleShift)
		for {
			if v := lxrStartKind(g); v != 0 {
				obj = immixBase + g<<immixGranuleShift
				if lxrRCGet(obj) == 0 || addr >= obj+immixObjTotal(obj, v) {
					return 0, 0
				}
				return obj, v
			}
			if g == first {
				return 0, 0
			}
			g--
		}
	case immixBlockLosHead:
		obj = immixBlockAddr(blk)
	case immixBlockLosTail:
		obj = immixBlockAddr(blk - uintptr(e.aux))
	default:
		return 0, 0
	}
	if lxrRCGet(obj) == 0 {
		return 0, 0
	}
	return obj, immixKindLarge
}

// lxrTStart takes the snapshot: the roots of the pause that just ended.
func lxrTStart() {
	memzero(unsafe.Pointer(lxrTMarks.base), immixTop<<(immixBlockShift-lxrTMarkShift))
	lxrTPhase = lxrTMarking
	lxrTPauses, lxrTAlloc = 0, 0
	if lxrTWork.top != 0 || lxrTScan.obj != 0 || lxrTCondemned.top != 0 {
		runtimeFatal("lxr: sliced trace started with work left from the last one")
	}
	for {
		e, ok := lxrRootsOld.pop()
		if !ok {
			break
		}
		lxrKept.push(e)
		lxrTReach(e&^(immixGranule-1), e&(immixGranule-1))
	}
	lxrRootsOld, lxrKept = lxrKept, lxrRootsOld
}

// lxrTStep does trace work until the deadline. Called from a slice after the decrements are done.
func lxrTStep(deadline int64) {
	for n, check := 0, 0; ; n++ {
		if n >= check { // n counts work units; the clock is read about every 64 of them
			if nanotime() >= deadline {
				return
			}
			check = n + 64
		}
		switch lxrTPhase {
		case lxrTMarking:
			if lxrTScan.obj != 0 {
				lxrTScanStep()
				n += 31
				continue
			}
			e, ok := lxrTWork.pop()
			if !ok {
				return // finishing begins at the next pause, after its log entries are marked
			}
			lxrTBeginScan(e&^(immixGranule-1), e&(immixGranule-1))
		case lxrTFinishing:
			if lxrKilled.top != 0 || lxrKill.obj != 0 {
				if lxrDrain(max(deadline-nanotime(), 1)) {
					continue
				}
				return
			}
			if lxrTBlock >= immixTop {
				// every condemned object is released: now they may be freed
				if e, ok := lxrTCondemned.pop(); ok {
					lxrNTraceFreed++
					lxrFree(e&^(immixGranule-1), e&3)
					continue
				}
				lxrTEnd()
				return
			}
			lxrTFinishBlock(lxrTBlock)
			lxrTBlock++
			n += 31
		default:
			return
		}
	}
}

// lxrTBeginScan starts scanning a queued object, unless memory has been reused since it was queued
// (finding 7: the address must still hold a counted object of the same kind).
func lxrTBeginScan(obj, kind uintptr) {
	if !lxrTStillThere(obj, kind) {
		return
	}
	lay, payload, n := lxrPayload(obj, kind)
	if lay == 0 || (lay != uintptr(gclayout.Conservative) && gcLayout(lay).pointerFree()) {
		return
	}
	if lay == uintptr(gclayout.Conservative) {
		payload, n = lxrLiveRange(payload, n)
	}
	lxrTScan = lxrKillState{obj, kind, lay, payload, n, lxrChunkBytes(lay), false}
}

// lxrTStillThere reports whether the address still holds the counted object of that kind that was queued.
func lxrTStillThere(obj, kind uintptr) bool {
	if lxrRCGet(obj) == 0 {
		return false
	}
	b := (obj - immixBase) >> immixBlockShift
	if kind == immixKindLarge {
		return immixEntry(b).state == immixBlockLosHead && immixBlockAddr(b) == obj
	}
	return immixEntry(b).state == immixBlockImmix && lxrStartKind((obj-immixBase)>>immixGranuleShift) == kind
}

func lxrTScanStep() {
	s := &lxrTScan
	if !lxrTStillThere(s.obj, s.kind) {
		s.obj = 0
		return
	}
	n := min(s.left, s.chunk)
	if s.lay == uintptr(gclayout.Conservative) {
		for a := s.payload; a+8 <= s.payload+n; a += 8 {
			lxrTReachValue(a, *(*uintptr)(unsafe.Pointer(a)))
		}
	} else {
		lxrScanSlots(s.lay, s.payload, n, lxrTReachValue)
	}
	s.payload += n
	s.left -= n
	if s.left == 0 {
		s.obj = 0
	}
}

// lxrTBeginFinish is called in a pause once marking is complete.
func lxrTBeginFinish() {
	lxrDrain(0) // no pending decrement or kill may name an object the trace frees (finding 5)
	if lxrTWork.top != 0 || lxrTScan.obj != 0 {
		return // the drain marked more (review 2, finding 4): finish at a later pause
	}
	lxrTPhase = lxrTFinishing
	lxrTBlock = 0
	// the roots of this pause were counted before marking was known to be complete: drop the ones the
	// trace frees, so that the next pause does not take back their counts
	for {
		e, ok := lxrRootsOld.pop()
		if !ok {
			break
		}
		if lxrTIsMarked(e &^ (immixGranule - 1)) {
			lxrKept.push(e)
		}
	}
	lxrRootsOld, lxrKept = lxrKept, lxrRootsOld
}

// lxrTFinishBlock queues every counted, unmarked object of one block for freeing.
func lxrTFinishBlock(b uintptr) {
	switch immixEntry(b).state {
	case immixBlockImmix:
		first := (immixBlockAddr(b) - immixBase) >> immixGranuleShift
		for g := first; g < first+immixBlockSize>>immixGranuleShift; g += 4 {
			by := *(*uint8)(unsafe.Pointer(immixStarts.base + g>>2))
			for i := uintptr(0); by != 0; i, by = i+1, by>>2 {
				if kind := uintptr(by & 3); kind != 0 {
					lxrTCondemn(immixBase+(g+i)<<immixGranuleShift, kind)
				}
			}
		}
	case immixBlockLosHead:
		lxrTCondemn(immixBlockAddr(b), immixKindLarge)
	}
}

func lxrTCondemn(obj, kind uintptr) {
	if lxrRCGet(obj) == 0 || lxrTIsMarked(obj) {
		return
	}
	// Not marked: it must stay invisible to lxrResolve, and the slots of other condemned objects must not
	// take back counts on it. The walk passes each block once, so it is queued once.
	lxrKilled.push(obj | kind | lxrFreedByTrace)
}

// lxrTFinishAll completes the finishing phase at once.
func lxrTFinishAll() {
	for ; lxrTBlock < immixTop; lxrTBlock++ {
		lxrTFinishBlock(lxrTBlock)
	}
	lxrDrain(0)
	for {
		e, ok := lxrTCondemned.pop()
		if !ok {
			break
		}
		lxrNTraceFreed++
		lxrFree(e&^(immixGranule-1), e&3)
	}
}

func lxrTEnd() {
	lxrTPhase = lxrTOff
	lxrNTraces++
	lxrLiveAfterTrace = immixLiveBytes
}

// lxrTAbandon stops a sliced trace before a stop-the-world one. Pending frees of the finishing phase are
// completed first, under its rules (their slots must not take back counts of unmarked objects).
func lxrTAbandon() {
	if lxrTPhase != lxrTOff {
		lxrNAbandoned++
	}
	lxrDrain(0)
	if lxrTPhase == lxrTFinishing {
		// condemned objects not yet released are released and freed now (they are garbage)
		lxrTFinishAll()
	}
	lxrTPhase = lxrTOff
	lxrTPauses, lxrTAlloc = 0, 0 // or every later pause would see a stalled trace and trace the whole heap again
	for {
		if _, ok := lxrTWork.pop(); !ok {
			break
		}
	}
	lxrTScan.obj = 0
}
