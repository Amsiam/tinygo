//go:build gc.immix && gcbarrier && gcrc

package runtime

// Reference counts for the Immix heap (milestone M4, step 4.2; DESIGN.md
// sections 4 to 6). Build tag: gcrc (needs gcbarrier).
//
// References: Zhao, Blackburn, McKinley, "Low-Latency, High-Throughput Garbage
// Collection" (LXR), PLDI 2022, sections 3.1 to 3.3 (coalescing, deferred
// reference counting; implicitly dead young objects); Shahriyar, Blackburn,
// Yang, McKinley, "Taking Off the Gloves with Reference Counting Immix",
// OOPSLA 2013.
//
// In this step the counts are built and verified but not yet used to free
// anything: the stop-the-world trace stays the reclaimer. Each collection
// pause runs one RC epoch between marking and sweeping:
//
//  1. increments: every object a root scan hit (once per object), then the
//     current value of every field in the barrier log. An object whose count
//     goes 0 to 1 is promoted: it increments everything its layout says it
//     points to. Young objects are never logged, so this is the only place
//     their fields get counted.
//  2. decrements: the roots of the previous epoch (deferral), then the old value
//     of every logged field. An object whose count reaches 0 is dead and
//     decrements everything it points to.
//  3. verification (-tags=gcverify): the counts are recomputed from the heap and
//     compared with the table (rcVerify).
//  4. after finalizers (rcAfterFinalizers): objects the trace is about to free
//     give back the references they held; objects the finalizer pass resurrected
//     get a sticky count (DESIGN.md D3).
//
// A count is six bits and sticky at 63: it is never decremented once it reached 63.
// Objects with an unknown layout count as sticky, and so do resurrected ones.
//
// The counted state after an epoch is: count(o) = number of distinct-root hits
// of o in this epoch + number of pointer fields, in objects with a nonzero
// count, that point into o. Stuck counts (rcSticky) are exempt from the comparison.
//
// Known deviation from DESIGN.md section 3: when the pause pre-logs a pending
// store that had already happened, the value the store replaced is never
// decremented. That is an over-count (safe: it only delays reclamation), so
// the verifier reports over-counts as statistics once a pre-log happened, and
// treats under-counts as fatal always.

import "unsafe"

const gcRC = true

const rcQueueEntries = 4 << 20

// A count has six bits, packed ten to a 64-bit word (four bits of each word are
// unused). rcSticky is the largest count: once reached it is never decremented
// again. The LXR paper uses two bits, which saturated far too often here: in
// jsonloop 85% of the garbage the counts could not free had a saturated count
// (PROGRESS.md, step 4.3a). Six bits cost 1/10 of a byte per 16-byte granule
// (about 5% of the heap) and make saturation a rare event.
const (
	rcBits    = 6
	rcPerWord = 64 / rcBits
	rcSticky  = 1<<rcBits - 1
)

func rcTableBytes() uintptr {
	return (maxBlocks*granulesPerBlock + rcPerWord - 1) / rcPerWord * 8
}

const (
	rcOpInc     = iota // increment every referent
	rcOpDec            // decrement every referent
	rcOpComp           // add every referent to the verifier's table
	rcOpDecLive        // decrement the referents that were marked
)

var (
	rcTable    unsafe.Pointer // 6 bits per granule
	rcCheckTab unsafe.Pointer // the verifier's recomputation
	rootBits   unsafe.Pointer // one bit per granule: hit by a root scan this epoch
	rootCur    unsafe.Pointer // []uintptr, granules hit by root scans in this epoch
	rootPrev   unsafe.Pointer // the same for the previous epoch
	promoteQ   unsafe.Pointer // []uintptr, objects promoted and not yet scanned
	deadQ      unsafe.Pointer // []uintptr, objects that died and are not yet scanned
	rootCurN   uintptr
	rootPrevN  uintptr
	promoteN   uintptr
	deadN      uintptr

	rcLenient    bool // a pre-log happened: over-counts are expected
	rcOverCounts uint64
	rcLogDone    uintptr // log entries below this index were processed by rcEpoch
	rcPromoted   uint64
	rcDied       uint64
	rcUnderflow  uint64 // decrements of an object whose count was already 0

	// What the trace freed, split by what the counts said (step 4.3a). Objects the
	// trace freed whose count was already 0 are what a count-only collector would
	// reclaim; the rest are held back by cycles, sticky counts, over-counts, or
	// the one-epoch deferral of root decrements.
	rcFreeObjs, rcFreeBytes uint64
	rcKeepObjs, rcKeepBytes uint64
	// Why the kept ones are kept, in bytes (the over-count split needs the
	// verifier's recomputation, so it is only filled with gcVerify).
	rcKeepSticky, rcKeepUnknown, rcKeepOver, rcKeepOther uint64
)

func initRC() {
	bytes := rcTableBytes()
	rcTable = reserve(bytes)
	rcCheckTab = reserve(bytes)
	rootBits = reserve((maxBlocks*granulesPerBlock + 63) / 64 * 8)
	rootCur = reserve(rcQueueEntries * 8)
	rootPrev = reserve(rcQueueEntries * 8)
	promoteQ = reserve(rcQueueEntries * 8)
	deadQ = reserve(rcQueueEntries * 8)
}

func rcGet(tab unsafe.Pointer, s uintptr) uint64 {
	return *(*uint64)(unsafe.Add(tab, s/rcPerWord*8)) >> (s % rcPerWord * rcBits) & rcSticky
}

func rcPut(tab unsafe.Pointer, s uintptr, v uint64) {
	w := (*uint64)(unsafe.Add(tab, s/rcPerWord*8))
	sh := s % rcPerWord * rcBits
	*w = *w&^(rcSticky<<sh) | v<<sh
}

func rcPush(q unsafe.Pointer, n *uintptr, v uintptr) {
	if *n == rcQueueEntries {
		runtimeFatal("gc: reference counting queue overflow")
	}
	*(*uintptr)(unsafe.Add(q, *n*8)) = v
	*n++
}

// rcRecordRoot remembers that a root scan hit the object at granule s. Called
// by markRoot; each object is recorded once per epoch.
func rcRecordRoot(s uintptr) {
	if !bmGet(rootBits, s) {
		bmSet(rootBits, s)
		rcPush(rootCur, &rootCurN, s)
	}
}

func rcInc(s uintptr) {
	switch c := rcGet(rcTable, s); {
	case c == 0:
		rcPromoted++
		if _, known := layoutOf(s); !known && !bmGet(noscanBits, s) {
			rcPut(rcTable, s, rcSticky) // unknown layout: sticky
			rcStickyNew++
		} else {
			rcPut(rcTable, s, 1)
		}
		rcPush(promoteQ, &promoteN, s)
	case c < rcSticky:
		rcPut(rcTable, s, c+1)
		if c+1 == rcSticky {
			rcStickyNew++
		}
	}
}

func rcDec(s uintptr) {
	switch c := rcGet(rcTable, s); {
	case c == rcSticky:
	case c == 0:
		rcUnderflow++
	default:
		rcPut(rcTable, s, c-1)
		if c == 1 {
			rcDied++
			rcPush(deadQ, &deadN, s)
		}
	}
}

// rcScanFields applies op to every object the pointer fields of the object at
// granule s refer to.
func rcScanFields(s uintptr, op int) {
	if bmGet(noscanBits, s) {
		return
	}
	e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
	base := heapBase + s<<granuleShift
	n := (e + 1 - s) * 2
	for k := uintptr(0); k < n; k++ {
		if !wordIsPointer(s, k) {
			continue
		}
		t, ok := findObject(*(*uintptr)(unsafe.Pointer(base + k*8)))
		if !ok {
			continue
		}
		switch op {
		case rcOpInc:
			rcInc(t)
		case rcOpDec:
			rcDec(t)
		case rcOpComp:
			if c := rcGet(rcCheckTab, t); c < rcSticky {
				rcPut(rcCheckTab, t, c+1)
			}
		case rcOpDecLive:
			if bmGet(markBits, t) {
				rcDec(t)
			}
		}
	}
}

func rcDrainPromote() {
	for promoteN != 0 {
		promoteN--
		s := *(*uintptr)(unsafe.Add(promoteQ, promoteN*8))
		// From now on stores to this object must be logged. The sweep would set
		// the bits too, but the finalizer pass writes pointers into objects that
		// were promoted a moment ago, between this epoch and the sweep.
		e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
		barrierObjectLive(s, e)
		rcScanFields(s, rcOpInc)
	}
}

func rcDrainDead() {
	for deadN != 0 {
		deadN--
		rcScanFields(*(*uintptr)(unsafe.Add(deadQ, deadN*8)), rcOpDec)
	}
}

// rcEpoch runs after marking, world stopped. See the header comment.
func rcEpoch() {
	for i := uintptr(0); i < rootCurN; i++ {
		s := *(*uintptr)(unsafe.Add(rootCur, i*8))
		bmClear(rootBits, s)
		rcInc(s)
	}
	rcLogDone = rcLogProcess(0)

	for i := uintptr(0); i < rootPrevN; i++ {
		rcDec(*(*uintptr)(unsafe.Add(rootPrev, i*8)))
	}
	rcLogDecrement(0, rcLogDone)
	rcDrainDead()

	if gcVerify {
		rcVerify()
	}
	// This epoch's roots are decremented in the next one.
	rootPrev, rootCur = rootCur, rootPrev
	rootPrevN, rootCurN = rootCurN, 0
}

// rcAfterFinalizers runs after the finalizer pass, before the sweep.
func rcAfterFinalizers() {
	last := heapBlocks*granulesPerBlock - 1
	// The finalizer pass stores pointers into the finalizer lists, with the
	// barrier. Those entries came after the ones rcEpoch consumed and the log is
	// emptied at the end of this pause, so count them now.
	late := rcLogDone
	rcLogDone = rcLogProcess(late)
	rcLogDecrement(late, rcLogDone)
	rcDrainDead()
	// Objects the sweep will free give back the references they hold, so the
	// counts of the objects that survive stay exact.
	for s, ok := bmNext(startBits, 0, last); ok; s, ok = bmNext(startBits, s+1, last) {
		if !bmGet(markBits, s) && !bmGet(pinBits, s) {
			e, _ := bmNext(endBits, s, last)
			if rcGet(rcTable, s) == 0 {
				rcFreeObjs++
				rcFreeBytes += uint64(e-s+1) << granuleShift
			} else {
				n := uint64(e-s+1) << granuleShift
				rcKeepObjs++
				rcKeepBytes += n
				c := rcGet(rcTable, s)
				switch _, known := layoutOf(s); {
				case c == rcSticky && !known && !bmGet(noscanBits, s):
					rcKeepUnknown += n // unknown layout: counted sticky on purpose
				case c == rcSticky:
					rcKeepSticky += n // sixty-three or more references: the count saturated
				case gcVerify && c > rcGet(rcCheckTab, s):
					rcKeepOver += n // a pre-log left the count too high
				default:
					rcKeepOther += n // held by other garbage: a cycle, or what hangs off one
				}
			}
		}
		if !bmGet(markBits, s) && rcGet(rcTable, s) != 0 {
			rcScanFields(s, rcOpDecLive)
			rcPut(rcTable, s, 0)
		}
		if s == last {
			break
		}
	}
	rcDrainDead()
	if gcStats {
		println("gc rc: trace freed", uint(rcFreeObjs), "objects", uint(rcFreeBytes), "bytes with count 0;",
			uint(rcKeepObjs), "objects", uint(rcKeepBytes), "bytes with a count above 0 (cumulative)")
		println("gc rc: kept bytes: saturated", uint(rcKeepSticky), "unknown layout", uint(rcKeepUnknown),
			"over-counted", uint(rcKeepOver), "other (cycles etc)", uint(rcKeepOther))
	}
	// A marked object with no count was resurrected for a finalizer (or lost its
	// count above): count it as sticky, with its referents incremented.
	for s, ok := bmNext(startBits, 0, last); ok; s, ok = bmNext(startBits, s+1, last) {
		if bmGet(markBits, s) && rcGet(rcTable, s) == 0 {
			rcPut(rcTable, s, rcSticky)
			rcScanFields(s, rcOpInc)
			rcDrainPromote()
		}
		if s == last {
			break
		}
	}
}

// rcVerify recomputes the counts from the heap and compares them with the table.
func rcVerify() {
	memzero(rcCheckTab, rcTableBytes())
	last := heapBlocks*granulesPerBlock - 1
	for i := uintptr(0); i < rootCurN; i++ {
		s := *(*uintptr)(unsafe.Add(rootCur, i*8))
		if c := rcGet(rcCheckTab, s); c < rcSticky {
			rcPut(rcCheckTab, s, c+1)
		}
	}
	for s, ok := bmNext(startBits, 0, last); ok; s, ok = bmNext(startBits, s+1, last) {
		if rcGet(rcTable, s) != 0 {
			rcScanFields(s, rcOpComp)
		}
		if s == last {
			break
		}
	}
	bad := 0
	for s, ok := bmNext(startBits, 0, last); ok; s, ok = bmNext(startBits, s+1, last) {
		stored, comp := rcGet(rcTable, s), rcGet(rcCheckTab, s)
		msg := ""
		switch {
		case bmGet(markBits, s) && stored == 0:
			msg = "reachable object has count 0"
		case stored < rcSticky && stored < comp:
			msg = "count lower than references"
		case stored < rcSticky && stored > comp:
			rcOverCounts++
			if !rcLenient {
				msg = "count higher than references"
			}
		}
		if msg != "" {
			bad++
			if bad <= 16 {
				println("gc rc verify:", msg, ": object", heapBase+s<<granuleShift, "stored", uint(stored), "recomputed", uint(comp),
					"marked", bmGet(markBits, s), "layout id", uint(*(*uint16)(unsafe.Add(layoutIDs, s*2))))
			}
		}
		if s == last {
			break
		}
	}
	if rcUnderflow != 0 {
		println("gc rc verify: decrements of objects with count 0:", uint(rcUnderflow))
		bad++
	}
	if gcStats {
		println("gc rc: promoted", uint(rcPromoted), "died", uint(rcDied), "over-counts", uint(rcOverCounts), "roots", uint(rootCurN))
	}
	if bad != 0 {
		runtimeFatal("gc: reference count verification failed")
	}
}

// rcNotePrelog is called when the pause pre-logs a pending store (see the
// header comment about over-counts).
func rcNotePrelog() { rcLenient = true }

// scanPrecise marks what the pointer fields of the object at granules [s, e]
// point to. Words the layout calls integers are not looked at.
func scanPrecise(s, e uintptr) {
	base := heapBase + s<<granuleShift
	for k := uintptr(0); k < (e+1-s)*2; k++ {
		if wordIsPointer(s, k) {
			markRoot(0, *(*uintptr)(unsafe.Pointer(base + k*8)))
		}
	}
}

// rcPointerWord reports whether word k of the object at granule s is a pointer.
func rcPointerWord(s, k uintptr) bool { return wordIsPointer(s, k) }

// rcLogProcess increments the current referent of every log entry from index
// from on, promotes what needs it, and returns the end of the log it covered.
func rcLogProcess(from uintptr) uintptr {
	end := uintptr(barrierTop)
	for i := from; i < end; i++ {
		ent := (*barrierEntry)(unsafe.Add(barrierLog, i*unsafe.Sizeof(barrierEntry{})))
		if t, ok := findObject(*(*uintptr)(unsafe.Pointer(ent.addr))); ok {
			rcInc(t)
		}
	}
	rcDrainPromote()
	return end
}

// rcLogDecrement decrements the old referent of the log entries [from, to).
func rcLogDecrement(from, to uintptr) {
	for i := from; i < to; i++ {
		ent := (*barrierEntry)(unsafe.Add(barrierLog, i*unsafe.Sizeof(barrierEntry{})))
		if t, ok := findObject(ent.old); ok {
			rcDec(t)
		}
	}
}

// ---------------------------------------------------------------------------
// Count-only collections (step 4.3b).
//
// Two kinds of collection exist in a gcrc build:
//
//   - full: the stop-the-world trace of steps 1 to 4.2, followed by an RC epoch
//     that is checked against the marks. It runs for runtime.GC(), when a
//     count-only collection left too little room, and when rcChooseKind sees
//     retained bytes or saturated counts piling up. It is the "backup trace" of
//     the LXR paper (section 3.4).
//   - count-only: roots are scanned (and only recorded), the RC epoch runs, and
//     the sweep keeps exactly the objects with a count above 0, plus pinned ones.
//     Young objects nothing promoted are dead (LXR: "implicitly dead").
//
// Garbage the counts cannot see (cycles, objects at the sticky count) survives
// count-only collections and is reclaimed by the next full one.
//
// Finalizers need the trace, so a count-only collection does not run them. It
// treats every registered or pending finalizer object as a root instead
// (DESIGN.md D3), which keeps the object and everything it points to alive until
// a full collection finds it unreachable.
//
// Debug builds (gcdebug) still trace during a count-only collection. The marks
// are not used for the sweep; they are only there so the verifier can check that
// no marked object has a count of 0, which would be a live object freed by mistake.

// When a full collection is due (the policy of step 4.3c). Counts cannot free
// cycles or objects whose count saturated, so such garbage piles up as retained
// bytes. Two signals say that tracing would now pay off, and neither needs a
// trace to be read:
//
//   - growth: the bytes that survived the last collection are well above what the
//     last full collection left (by half, and at least rcGrowthMin). Garbage
//     that counts cannot free shows up here. Live data that really grows triggers
//     it too, but then the baseline moves up with it, so the trace count stays
//     logarithmic in the growth (the same shape as Go's heap goal).
//   - saturation: enough objects reached the sticky count since the last full
//     collection (more than a sixteenth of the live objects, and at least
//     rcStickyMin). Each one is garbage-in-waiting that only a trace can free.
//
// Explicit runtime.GC() and a failed allocation force a full collection as well.
const (
	rcGrowthMin = 1 << 20
	rcStickyMin = 1024
)

var (
	rcByCounts   bool   // this collection frees by counts
	rcTraceOff   bool   // ... and does not trace at all
	rcLastFull   uint64 // bytes live after the last full collection
	rcStickyNew  uint64 // objects whose count saturated since the last full collection
	rcWhy        string // why the current collection is full (statistics)
	rcFullsTotal uint64
)

// rcChooseKind decides the kind of the collection that is about to run.
func rcChooseKind() {
	why := ""
	switch {
	case gcForceFull:
		why = "forced"
	case liveBytes > rcLastFull+max(rcLastFull/2, rcGrowthMin):
		why = "growth"
	case rcStickyNew > rcStickyMin && rcStickyNew*16 > liveObjects:
		why = "sticky"
	}
	gcForceFull = false
	rcWhy = why
	rcByCounts = why == ""
	rcTraceOff = rcByCounts && !gcVerify
	if !rcByCounts {
		rcFullsTotal++
	}
}

// rcAfterSweep runs at the end of every collection, after the sweep.
func rcAfterSweep() {
	if !rcByCounts {
		rcLastFull = liveBytes
		rcStickyNew = 0
	}
}

// rcFinalizerRoots records the objects of registered and pending finalizers as
// roots of this epoch. Their addresses are stored complemented, so no scan sees
// them.
func rcFinalizerRoots() {
	for _, list := range [...]*finalizerEntry{finalizers, finalizerPending} {
		for n := list; n != nil; n = n.next {
			if s, ok := findObject(decodeFinalizerPtr(n.obj)); ok {
				rcRecordRoot(s)
			}
		}
	}
}

// sweepLive reports whether the object at granule s survives the sweep.
func sweepLive(s uintptr) bool {
	if bmGet(pinBits, s) {
		return true
	}
	if rcByCounts {
		return rcGet(rcTable, s) != 0
	}
	return bmGet(markBits, s)
}
