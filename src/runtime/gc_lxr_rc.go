//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none) && !lxr_trace

package runtime

// The reference counting pause of -gc=lxr -gc-barrier=full (design L2 sections 2, 4 and 6; D-019, D-022,
// D-023). Only for a single thread of execution (D-021): with threads the barrier is not yet safe against a
// stop between it and the store, and those builds trace.
//
// The count of an object is the number of heap slots holding a counted reference to it, plus the
// references that roots held at the last pause. A pause
//
//  1. counts what the roots refer to (stacks, globals, live conservative objects) and remembers it,
//  2. applies the logged slots: counts the value each holds now and notes the counted value it held,
//  3. promotes every object whose count left zero: counts what its slots refer to and arms them,
//  4. takes back the root counts of the previous pause and the noted old values; an object that reaches
//     zero gives back the counts of its own slots, and so on,
//  5. frees the lines no counted object covers, and empties the "young" marks.
//
// Cycles, and counts stuck at 3, are reclaimed by the backup trace (gc_lxr_backup.go).
//
// An object allocated since the last pause is young: it has count zero and lies in a line marked by
// lxrHandOut. An object with count zero anywhere else is dead and no word can revive it.

import (
	"internal/gclayout"
	"unsafe"
)

const lxrRCMode = true

const (
	lxrPhaseOff       = iota
	lxrPhaseRoot      // every word that refers to an object counts it until the next pause
	lxrPhaseSlot      // scanning the slots of a promoted object
	lxrPhaseKill      // scanning the slots of a dead object
	lxrPhaseVerify    // checking the books after a pause (-tags=gcimmix_verify)
	lxrPhaseTraceRoot // backup trace (gc_lxr_backup.go): a word of a root or conservative range
	lxrPhaseTraceSlot // backup trace: a slot of a reached object
	lxrPhaseRecount   // backup trace: counting the slots of the surviving objects again
)

var lxrPhase uint8

// Counters of the work of the current pause (reported by the stats build).
var lxrNPromoted, lxrNKilled uintptr

// All lists live outside the collected heap.
var (
	lxrRootsNew, lxrRootsOld lxrList // objects the roots counted, this pause and the last one
	lxrPromoted              lxrList // objects whose count left zero, to be scanned
	lxrDecs                  lxrList // counted old values of the logged slots
	lxrKilled                lxrList // objects whose count reached zero, to be scanned and freed
	lxrConservative, lxrKept lxrList // live objects without a precise layout (goroutine stacks)
)

// lxrHandOut marks the lines of memory given to the allocator: what is allocated there is young until
// the next pause.
func lxrHandOut(start, end uintptr) {
	for a := start; a < end; a += immixLineSize {
		*lxrLineYoung(a) = 1
	}
}

// lxrFind is immixResolve with a short way for the usual word, the address that alloc returned: then
// the object's header is right before it, and no walk over the start map or size computation is needed.
func lxrFind(addr uintptr) (obj, kind uintptr) {
	off := addr - immixBase
	if off < immixTop<<immixBlockShift && immixEntry(off>>immixBlockShift).state == immixBlockImmix {
		g := off >> immixGranuleShift
		switch addr & (immixGranule - 1) {
		case 8: // the payload of an object with an 8-byte header starts in the object's first granule
			if lxrStartKind(g) == immixKindHdr8 {
				return addr - 8, immixKindHdr8
			}
		case 0: // the payload behind a 16-byte header starts one granule after the object
			if off&(immixBlockSize-1) != 0 && lxrStartKind(g) == 0 && lxrStartKind(g-1) == immixKindHdr16 {
				return addr - 16, immixKindHdr16
			}
		}
	}
	return immixResolve(addr)
}

func lxrStartKind(g uintptr) uintptr {
	return uintptr(*(*uint8)(unsafe.Pointer(immixStarts.base + g>>2))>>((g&3)*2)) & 3
}

// lxrResolve is immixResolve without the dead: it returns the object containing the address if it is
// counted or young.
func lxrResolve(addr uintptr) (obj, kind uintptr) {
	obj, kind = lxrFind(addr)
	if obj != 0 && lxrRCGet(obj) == 0 && *lxrLineYoung(obj) == 0 {
		return 0, 0
	}
	return obj, kind
}

func lxrObjectBytes(obj, kind uintptr) uintptr {
	if kind == immixKindLarge {
		return uintptr(immixEntry((obj-immixBase)>>immixBlockShift).aux) << immixBlockShift
	}
	return immixObjTotal(obj, kind)
}

// lxrPayload returns the layout of an object and the bytes it describes.
func lxrPayload(obj, kind uintptr) (lay, payload, n uintptr) {
	lay = *(*uintptr)(unsafe.Pointer(obj))
	if kind == immixKindHdr8 {
		return lay, obj + 8, immixElemSize(lay)
	}
	payload, n = obj+16, *(*uintptr)(unsafe.Pointer(obj + 8))
	if limit := obj + lxrObjectBytes(obj, kind); payload+n > limit {
		n = limit - payload
	}
	return lay, payload, n
}

// lxrTrailingLines sets the count entry at the start of every further line a small object reaches into,
// so that the sweep sees those lines as occupied. No object starts there.
func lxrTrailingLines(obj, kind uintptr, v uint8) {
	if kind == immixKindLarge {
		return // the sweep looks at the count of the first block only
	}
	end := obj + immixObjTotal(obj, kind)
	for a := (obj | (immixLineSize - 1)) + 1; a < end; a += immixLineSize {
		lxrRCSet(a, v)
	}
}

func lxrInc(obj, kind uintptr) {
	if lxrRCInc(obj) != 0 {
		return
	}
	// 0 to 1: the object is promoted
	lxrTrailingLines(obj, kind, 1)
	immixLiveBytes += uint64(lxrObjectBytes(obj, kind))
	immixLiveObjects++
	lxrPromoted.push(obj | kind)
}

func lxrDec(obj, kind uintptr) {
	if lxrRCDec(obj) == 1 {
		lxrKilled.push(obj | kind)
	}
}

// lxrVisit receives every word the root scanners and the object scanner find while a pause runs. slot
// is 0 for a word of a conservatively scanned range.
func lxrVisit(slot, value uintptr) {
	switch lxrPhase {
	case lxrPhaseRoot:
		// Once per object and pause: that the roots hold it is all that matters, and one count per word
		// would stick at 3 any stack that points into itself a few times.
		if obj, kind := lxrResolve(value); obj != 0 && lxrFirstRoot(obj) {
			lxrInc(obj, kind)
			lxrRootsNew.push(obj | kind)
		}
	case lxrPhaseSlot:
		lxrCountSlot(slot, value)
	case lxrPhaseKill:
		if lxrBitGet(&lxrCounted, slot) {
			obj, kind := lxrFind(value)
			if obj == 0 {
				lxrBroken("a counted slot of a dead object refers to nothing", slot, value)
			}
			lxrDec(obj, kind)
		}
	case lxrPhaseVerify:
		lxrVerifyWord(slot, value)
	default:
		lxrVisitBackup(slot, value)
	}
}

// lxrFirstRoot notes that the roots hold the object and reports whether this pause had not noted it yet.
// It uses the mark bits of the tracing collector, cleared at the start of the pause.
func lxrFirstRoot(obj uintptr) bool {
	g := (obj - immixBase) >> immixGranuleShift
	w := (*uint64)(unsafe.Pointer(immixMarks.base + (g>>6)<<3))
	m := uint64(1) << (g & 63)
	if *w&m != 0 {
		return false
	}
	*w |= m
	return true
}

// lxrStackDone is called when a goroutine exits: its stack will never run again, so what it holds is dead.
// The object stays until nothing refers to it; from now on it is data without pointers.
func lxrStackDone(stack uintptr) {
	if obj, kind := immixResolve(stack); obj != 0 {
		if lay, _, _ := lxrPayload(obj, kind); lay == uintptr(gclayout.Conservative) {
			*(*uintptr)(unsafe.Pointer(obj)) = uintptr(gclayout.NoPtrs)
		}
	}
}

// lxrScanSlots calls f for every pointer slot of a precisely described object: the same walk as
// gcLayout.scan, without going through markRoot for every word.
func lxrScanSlots(lay, start, n uintptr, f func(slot, value uintptr)) {
	if lay&1 != 0 {
		size := (lay >> 1) & (1<<sizeFieldBits - 1) * 8
		mask := lay >> (1 + sizeFieldBits)
		if size == 0 {
			return
		}
		for ; n >= size; start, n = start+size, n-size {
			for m, a := mask, start; m != 0; m, a = m>>1, a+8 {
				if m&1 != 0 {
					f(a, *(*uintptr)(unsafe.Pointer(a)))
				}
			}
		}
		return
	}
	words := *(*uintptr)(unsafe.Pointer(lay))
	bitmap := lay + 8
	size := words * 8
	if size == 0 {
		return
	}
	for ; n >= size; start, n = start+size, n-size {
		for i := uintptr(0); i < words; i++ {
			if *(*uint8)(unsafe.Pointer(bitmap + i>>3))&(1<<(i&7)) != 0 {
				a := start + i*8
				f(a, *(*uintptr)(unsafe.Pointer(a)))
			}
		}
	}
}

// lxrReleaseSlot takes back the count a slot of a dead object holds.
func lxrReleaseSlot(slot, value uintptr) {
	if lxrBitGet(&lxrCounted, slot) {
		obj, kind := lxrFind(value)
		if obj == 0 {
			lxrBroken("a counted slot of a dead object refers to nothing", slot, value)
		}
		lxrDec(obj, kind)
	}
}

// lxrCountSlot counts what a heap slot holds now, records whether it did (D-019) and arms the slot.
func lxrCountSlot(slot, value uintptr) {
	if obj, kind := lxrResolve(value); obj != 0 {
		lxrInc(obj, kind)
		lxrBitSet(&lxrCounted, slot)
	} else {
		lxrBitClear(&lxrCounted, slot)
	}
	lxrBitSet(&lxrUnlog, slot)
}

func lxrApplyEntry(e lxrEntry) {
	slot := e.slot &^ 1
	if e.slot&1 != 0 {
		obj, kind := lxrFind(e.old) // alive: this slot's count has not been taken back yet
		if obj == 0 || lxrRCGet(obj) == 0 {
			lxrBroken("a counted old value refers to nothing", slot, e.old)
		}
		lxrDecs.push(obj | kind)
	}
	lxrCountSlot(slot, *(*uintptr)(unsafe.Pointer(slot)))
}

func lxrBroken(what string, slot, value uintptr) {
	println("lxr:", what, "- slot", slot, "value", value)
	runtimeFatal("lxr: reference counts are wrong")
}

// lxrScanConservative counts, as roots, everything a live object without a precise layout refers to.
func lxrScanConservative(obj, kind uintptr) {
	_, payload, n := lxrPayload(obj, kind)
	lxrPhase = lxrPhaseRoot
	markRoots(payload, payload+n)
}

func lxrPromoteAll() {
	for {
		e, ok := lxrPromoted.pop()
		if !ok {
			return
		}
		obj, kind := e&^(immixGranule-1), e&(immixGranule-1)
		lay, payload, n := lxrPayload(obj, kind)
		lxrNPromoted++
		switch {
		case lay == uintptr(gclayout.Conservative):
			lxrConservative.push(e)
			lxrScanConservative(obj, kind)
		case lay == 0:
			lxrBroken("an object without a layout was promoted", obj, 0) // only possible with threads
		case !gcLayout(lay).pointerFree():
			lxrScanSlots(lay, payload, n, lxrCountSlot)
		}
	}
}

// lxrKillAll takes back the counts held by the slots of dead objects and frees them. Their lines are
// freed by the sweep.
func lxrKillAll() {
	for {
		e, ok := lxrKilled.pop()
		if !ok {
			return
		}
		obj, kind := e&^(immixGranule-1), e&(immixGranule-1)
		lay, payload, n := lxrPayload(obj, kind)
		if lay != uintptr(gclayout.Conservative) && !gcLayout(lay).pointerFree() {
			lxrScanSlots(lay, payload, n, lxrReleaseSlot)
		}
		lxrNKilled++
		lxrFree(obj, kind)
	}
}

// lxrFree removes a dead object from the books: nothing can resolve to it any more, and the sweep sees
// its space as unused.
func lxrFree(obj, kind uintptr) {
	bytes := lxrObjectBytes(obj, kind)
	immixLiveBytes -= uint64(bytes)
	immixLiveObjects--
	if kind == immixKindLarge {
		lxrClearLines(obj, obj+bytes)
		return
	}
	lxrRCSet(obj, 0)
	lxrTrailingLines(obj, kind, 0)
	lxrClearBits(&lxrUnlog, obj, obj+bytes)
	lxrClearBits(&lxrCounted, obj, obj+bytes)
	g := (obj - immixBase) >> immixGranuleShift
	p := (*uint8)(unsafe.Pointer(immixStarts.base + g>>2))
	*p &^= 3 << ((g & 3) * 2) // no word may resolve to it again
}

// lxrSweep describes the heap to the sweep of the tracing collector: a line is occupied if any count in
// it is not zero.
func lxrSweep() {
	memzero(unsafe.Pointer(immixMarks.base), immixTop<<(immixBlockShift-immixGranuleShift-3))
	memzero(unsafe.Pointer(immixLines.base), immixTop*immixLinesPerBlock)
	for b := uintptr(0); b < immixTop; b++ {
		addr := immixBlockAddr(b)
		switch immixEntry(b).state {
		case immixBlockImmix:
			for l := uintptr(0); l < immixLinesPerBlock; l++ {
				if *(*uint32)(unsafe.Pointer(lxrRC.base + (addr+l<<immixLineShift-immixBase)>>lxrRCShift)) != 0 {
					*(*uint8)(unsafe.Pointer(immixLines.base + b*immixLinesPerBlock + l)) = 1
				}
			}
		case immixBlockLosHead:
			if lxrRCGet(addr) != 0 {
				g := (addr - immixBase) >> immixGranuleShift
				*(*uint64)(unsafe.Pointer(immixMarks.base + (g>>6)<<3)) |= 1 << (g & 63)
			}
		}
	}
	immixSweep()
}

// lxrPause is a collection. Called with gcLock held.
func lxrPause() {
	start := gcStatsNow()
	lxrNPromoted, lxrNKilled = 0, 0
	entries := lxrEntriesFlushed

	memzero(unsafe.Pointer(immixMarks.base), immixTop<<(immixBlockShift-immixGranuleShift-3)) // lxrFirstRoot
	lxrPhase = lxrPhaseRoot
	gcMarkReachable() // stacks and globals
	// live conservative objects are roots too; those promoted below are scanned as they are promoted
	for {
		e, ok := lxrConservative.pop()
		if !ok {
			break
		}
		obj, kind := e&^(immixGranule-1), e&(immixGranule-1)
		if lay, _, _ := lxrPayload(obj, kind); lay != uintptr(gclayout.Conservative) {
			continue // the stack of a goroutine that has exited
		}
		lxrKept.push(e)
		lxrScanConservative(obj, kind)
	}
	lxrConservative, lxrKept = lxrKept, lxrConservative
	tRoots := gcStatsNow()
	lxrFlushLogs() // lxrApplyEntry
	tLogs := gcStatsNow()
	lxrPromoteAll()
	tPromote := gcStatsNow()

	for {
		e, ok := lxrRootsOld.pop()
		if !ok {
			break
		}
		lxrDec(e&^(immixGranule-1), e&(immixGranule-1))
	}
	for {
		e, ok := lxrDecs.pop()
		if !ok {
			break
		}
		lxrDec(e&^(immixGranule-1), e&(immixGranule-1))
	}
	lxrKillAll()
	lxrPhase = lxrPhaseOff
	lxrRootsOld, lxrRootsNew = lxrRootsNew, lxrRootsOld
	tDecs := gcStatsNow()
	if lxrTraceDue() {
		lxrBackupTrace() // cycles and stuck counts
	}
	tTrace := gcStatsNow()

	// forget the conservative objects that died
	for {
		e, ok := lxrConservative.pop()
		if !ok {
			break
		}
		if lxrRCGet(e&^(immixGranule-1)) != 0 {
			lxrKept.push(e)
		}
	}
	lxrConservative, lxrKept = lxrKept, lxrConservative

	// the allocator gives up its holes: with one thread nothing is half allocated (D-022)
	for th := immixRegistry; th != nil; th = th.next {
		th.cursor, th.limit, th.holeStart = 0, 0, 0
		th.ovfCursor, th.ovfLimit, th.ovfStart = 0, 0, 0
	}
	lxrSweep()
	memzero(unsafe.Pointer(lxrYoung.base), immixTop*immixLinesPerBlock)
	lxrVerify()
	gcResumeWorld()

	end := gcStatsNow()
	gcStatsRecord(start, end, end)
	lxrReportPause(start, tRoots, tLogs, tPromote, tDecs, tTrace, end, lxrEntriesFlushed-entries)
	gcNumGC++
	immixAllocSince = 0
	immixTrigger = immixNextTrigger()
	immixMallocsAtGC = immixTotalMallocs()
}

// ---- lists --------------------------------------------------------------------------------------

type lxrListChunk struct {
	next, n uintptr
	items   [(lxrChunkSize - 2*8) / 8]uintptr
}

// lxrList is a stack of words in chunks outside the collected heap.
type lxrList struct{ top, free uintptr }

func (l *lxrList) push(v uintptr) {
	c := (*lxrListChunk)(unsafe.Pointer(l.top))
	if c == nil || c.n == uintptr(len(c.items)) {
		p := l.free
		if p != 0 {
			l.free = (*lxrListChunk)(unsafe.Pointer(p)).next
		} else {
			p = immixMap(lxrChunkSize)
			if p == 0 || mprotect(unsafe.Pointer(p), lxrChunkSize, flag_PROT_READ|flag_PROT_WRITE) != 0 {
				runtimeFatal("lxr: out of memory for the collector's lists")
			}
		}
		c = (*lxrListChunk)(unsafe.Pointer(p))
		c.next, c.n = l.top, 0
		l.top = p
	}
	c.items[c.n] = v
	c.n++
}

func (l *lxrList) pop() (uintptr, bool) {
	for l.top != 0 {
		c := (*lxrListChunk)(unsafe.Pointer(l.top))
		if c.n != 0 {
			c.n--
			return c.items[c.n], true
		}
		next := c.next
		c.next = l.free
		l.free, l.top = l.top, next
	}
	return 0, false
}
