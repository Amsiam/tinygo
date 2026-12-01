//go:build gc.immix && gcbarrier && gc.lxr

package runtime

// Reference counts for the Immix heap (milestone M4; DESIGN.md sections 4 to 6
// and 14). Selected with -gc=lxr.
//
// References: Zhao, Blackburn, McKinley, "Low-Latency, High-Throughput Garbage
// Collection" (LXR), PLDI 2022, sections 3.1 to 3.3 (coalescing, deferred
// reference counting; implicitly dead young objects); Shahriyar, Blackburn,
// Yang, McKinley, "Taking Off the Gloves with Reference Counting Immix",
// OOPSLA 2013.
//
// Each collection pause runs one RC epoch (rcEpoch):
//
//  1. increments: every object a root scan hit (once per object), then the
//     current value of every field in the barrier log. An object whose count
//     goes 0 to 1 is promoted: it increments everything its layout says it
//     points to. Young objects are never logged, so this is the only place
//     their fields get counted.
//  2. a count-only collection re-arms the barrier bits of the logged fields.
//  3. decrements: the roots of the previous epoch (deferral) and the old value
//     of every logged field go on the decrement queue. An object whose count
//     reaches 0 is dead (rcDeath): its references join the queue. A full
//     collection empties the queue in the pause. A count-only one leaves it for
//     after the pause ("lazy decrements", see below), and hides each object as
//     it dies.
//  4. verification (-tags=gcdebug): the counts are recomputed from the heap and
//     compared with the table (rcVerify). It needs the queue empty, so a debug
//     build empties it in the pause in every other count-only collection too.
//  5. in a full collection, after finalizers (rcAfterFinalizers): objects the
//     trace is about to free give back the references they held; objects the
//     finalizer pass resurrected get a sticky count (DESIGN.md D3).
//
// A count-only collection then frees what the counts say is dead; a full one,
// what its trace did not mark (see "Count-only collections" below).
//
// A count is six bits and sticky at 63: it is never decremented once it reached 63.
// Objects with an unknown layout count as sticky, and so do resurrected ones.
//
// The counted state after an epoch is: count(o) = number of distinct-root hits
// of o in this epoch + number of pointer fields, in objects with a nonzero
// count, that point into o. Stuck counts (rcSticky) are exempt from the comparison.
//
// Lazy decrements (step S3.1, DESIGN.md section 14.7; LXR section 3.2.1). After a
// count-only collection, each visit of the allocation slow path applies a batch of
// the queued decrements; the next collection finishes what is left before it stops
// the world, and so does an allocation that finds no room. When the queue is empty,
// the blocks where only deaths changed something are left to be swept again, and
// the heap grows as it would have after the pause (rcLazyDone). Five ordering
// rules keep this safe:
//
//	R1  a collection's decrements all finish before the next root scan, so that the
//	    scan cannot record an object that is about to die;
//	R2  a dead object is hidden at once (the fast conservative paper clears the
//	    object map bit when a count falls to 0, section 3.3), so that no stale
//	    pointer on a stack brings it back;
//	R3  what a dead object refers to is queued before its memory can be reused;
//	R4  the logged fields are re-armed before any death in the same pause;
//	R5  entries the last pause pre-logged for objects that have died since are
//	    dropped before any increment (rcDropStalePrelogs).
//
// Known deviation from DESIGN.md section 3: when the pause pre-logs a pending
// store that had already happened, the value the store replaced is never
// decremented. That is an over-count (safe: it only delays reclamation), so
// the verifier reports over-counts as statistics once a pre-log happened, and
// treats under-counts as fatal always.

import (
	"math/bits"
	"sync/atomic"
	"unsafe"
)

const gcRC = true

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

// The table is laid out block by block: each block has rcBlockWords words, so the
// sweep can read a block's counts as a run of words and skip the empty ones
// without looking at each object.
const rcBlockWords = (granulesPerBlock + rcPerWord - 1) / rcPerWord

func rcTableBytes() uintptr {
	return maxBlocks * rcBlockWords * 8
}

const (
	rcOpInc     = iota // increment every referent
	rcOpComp           // add every referent to the verifier's table
	rcOpDecLive        // decrement the referents that were marked
)

// Per-block flags that say which blocks a count-only collection must look at (step
// S1, DESIGN.md section 14.5; LXR section 3.3.1 sweeps "the blocks that contain
// young objects" and, after the decrements, the blocks "containing objects which
// received a decrement"). Only a decrement to zero can free a line, so only that
// marks a block dirty. Nothing else changes, so no other block is touched.
const (
	flagYoung uint8 = 1 << iota // an allocator may have put objects here since the block was last swept
	flagDirty                   // an object here reached count 0, or was freed, since then
)

var (
	blockFlags unsafe.Pointer // one byte per block
	rcTable    unsafe.Pointer // 6 bits per granule
	rcCheckTab unsafe.Pointer // the verifier's recomputation
	rootBits   unsafe.Pointer // one bit per granule: hit by a root scan this epoch
	rootCur    unsafe.Pointer // []uintptr, granules hit by root scans in this epoch
	rootPrev   unsafe.Pointer // the same for the previous epoch
	promoteQ   unsafe.Pointer // []uintptr, objects promoted and not yet scanned
	rcQueueCap uintptr        // entries each of these three queues can hold (see initRC)
	rootCurN   uintptr
	rootPrevN  uintptr
	promoteN   uintptr

	decQ   unsafe.Pointer // []uintptr, the decrement queue: pointer values to decrement the referents of
	decCap uintptr        // entries it can hold (see initRC)
	decN   uintptr

	rcLazy         bool           // decrements are left from the last collection
	rcLazyEpoch    bool           // this collection leaves its decrements for after the pause
	rcGrowPending  bool           // ... and the heap growth that follows it
	rcCopiedWords  uint64         // words of dead objects whose references were queued
	rcCountOnlyN   uint64         // collections that freed by counts
	rcPauseMarks   unsafe.Pointer // debug builds: the marks of the last collection (rcKeepMarks)
	rcStalePrelogs uint64         // pre-logged entries dropped (R5)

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

// rcBatchBudget is the work of one batch of lazy decrements (rcDrainDecrements).
var rcBatchBudget uint64 = gcLazyBudget

func initRC() {
	bytes := rcTableBytes()
	rcTable = reserve(bytes)
	rcCheckTab = reserve(bytes)
	rootBits = reserve((maxBlocks*granulesPerBlock + 63) / 64 * 8)
	// No queue holds an object twice at once. rootBits sees to it for the roots.
	// An object enters the promote queue only when its count leaves 0, and that
	// queue is empty before any count is decremented (rcEpoch,
	// rcAfterFinalizers). So one entry per granule of the maximum heap is always
	// enough, and the check in rcPush is an assertion. Only the pages used are
	// touched.
	rcQueueCap = maxBlocks * granulesPerBlock
	rootCur = reserve(rcQueueCap * 8)
	rootPrev = reserve(rcQueueCap * 8)
	promoteQ = reserve(rcQueueCap * 8)
	initPar()
	// The decrement queue is empty when it receives an epoch's decrements: at most
	// one old value per heap word (the log's bound) and one root per granule. Then,
	// while it is emptied, it receives the references of the objects that die, and
	// no word twice: counts only go down meanwhile, so no object dies twice, and
	// memory a death frees cannot hold another object with a count before the next
	// collection, which empties the queue first. So 2.5 entries per heap word are
	// always enough.
	decCap = maxBlocks * blockSize / 8 * 5 / 2
	decQ = reserve(decCap * 8)
	if gcVerify {
		rcPauseMarks = reserve((maxBlocks*granulesPerBlock + 63) / 64 * 8)
	}
	blockFlags = reserve(maxBlocks)
	initSatb()
}

func blockFlagsOf(b uintptr) uint8     { return *(*uint8)(unsafe.Add(blockFlags, b)) }
func setBlockFlags(b uintptr, f uint8) { *(*uint8)(unsafe.Add(blockFlags, b)) = f }

// rcBlockYoung records that an allocator was handed the block (gcLock is held).
func rcBlockYoung(b uintptr) { *(*uint8)(unsafe.Add(blockFlags, b)) |= flagYoung }

// rcBlockDirty records that an object in the block died or was freed. It runs in the
// pause (rcDec) or under gcLock (free). Large objects are not flagged: the sweep
// visits every one of them in each collection anyway.
func rcBlockDirty(b uintptr) {
	if blockStateOf(b) != blockLargeHead {
		*(*uint8)(unsafe.Add(blockFlags, b)) |= flagDirty
	}
}

// rcCheckHoleYoung is a debug check, called by finishThread: the block of every
// thread's current hole is young (rcBlockYoung sets the flag when the block is
// taken, and the sweeps keep it while the hole's lines are reserved). If it were
// not, a count-only collection could treat the block as only dirty, clear the
// reservation with the old line marks, and hand the thread's lines to another one.
func rcCheckHoleYoung(b uintptr) {
	if gcVerify && blockFlagsOf(b)&flagYoung == 0 {
		println("gc verify: thread hole in block", b, "state", blockStateOf(b), "flags", blockFlagsOf(b))
		runtimeFatal("gc verify: a thread's hole is in a block that is not young")
	}
}

// zeroYoungLineMarks runs at the start of a count-only collection. The line marks of
// a block that is not young stay valid (nothing was allocated in it, and a dirty
// block's are zeroed when it is handled), but a young block's marks are rebuilt, and
// finishThread is about to reserve the threads' holes on top of them.
func zeroYoungLineMarks() {
	for b := uintptr(0); b < heapBlocks; b++ {
		if blockFlagsOf(b)&flagYoung != 0 {
			memzero(unsafe.Add(lineMarks, b*linesPerBlock), linesPerBlock)
		}
	}
}

func rcGet(tab unsafe.Pointer, s uintptr) uint64 {
	g := s % granulesPerBlock
	return *(*uint64)(unsafe.Add(tab, (s/granulesPerBlock*rcBlockWords+g/rcPerWord)*8)) >> (g % rcPerWord * rcBits) & rcSticky
}

func rcPut(tab unsafe.Pointer, s uintptr, v uint64) {
	g := s % granulesPerBlock
	w := (*uint64)(unsafe.Add(tab, (s/granulesPerBlock*rcBlockWords+g/rcPerWord)*8))
	sh := g % rcPerWord * rcBits
	*w = *w&^(rcSticky<<sh) | v<<sh
}

func rcPush(q unsafe.Pointer, n *uintptr, v uintptr) {
	if *n == rcQueueCap {
		runtimeFatal("gc: reference counting queue overflow")
	}
	*(*uintptr)(unsafe.Add(q, *n*8)) = v
	*n++
}

// rcQueueDec puts a pointer value on the decrement queue.
func rcQueueDec(v uintptr) {
	if decN == decCap {
		runtimeFatal("gc: decrement queue overflow")
	}
	*(*uintptr)(unsafe.Add(decQ, decN*8)) = v
	decN++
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
		satbPromoted(s)
		if _, known := layoutOf(s); !known && !bmGet(noscanBits, s) {
			rcPut(rcTable, s, rcSticky) // unknown layout: sticky
			rcStickyNew++
			cnt(cntStuck, 1)
		} else {
			rcPut(rcTable, s, 1)
		}
		rcPush(promoteQ, &promoteN, s)
		parPushed()
	case c < rcSticky:
		rcPut(rcTable, s, c+1)
		if c+1 == rcSticky {
			rcStickyNew++
			cnt(cntStuck, 1)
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
			rcDeath(s)
		}
	}
}

// rcDeath handles the object at granule s, whose count just reached 0 (DESIGN.md
// 14.7, "Death"). Its references are queued for decrement at once, while its
// memory is certainly still its own.
//
// In a collection that frees by counts the object is then hidden: its start, end
// and noscan bits are cleared, so that no stale pointer on a stack can bring it
// back (the fast conservative paper clears the object map bit when a count falls
// to 0, section 3.3), and so are its unlogged bits, so that no barrier logs its
// words once the memory is reused. A large object's blocks are freed at once; a
// small object's lines come back when its block is swept. A pinned object is
// not hidden: it lives until free.
//
// A full collection leaves the bits alone: the world stays stopped until its sweep
// clears every dead object, and the finalizer pass must still find, and may
// resurrect, objects whose count fell to 0.
func rcDeath(s uintptr) {
	rcDied++
	cnt(cntDied, 1)
	e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
	// The object is dead: its bytes leave the live statistics.
	if n := uint64(e+1-s) << granuleShift; liveBytes >= n && liveObjects > 0 {
		liveBytes -= n
		liveObjects--
	}
	rcBlockDirty(s / granulesPerBlock)
	noscan := bmGet(noscanBits, s)
	if !noscan {
		satbDeath(s, e) // before its memory can change (rule S2)
		rcQueueReferents(s, e)
	}
	if rcByCounts && !bmGet(pinBits, s) {
		if gcVerify && bmGet(rcPauseMarks, s) {
			// The debug trace of the last collection reached it, so something
			// still referred to it then, and nothing has dropped that reference
			// since. Once it is hidden, rcVerify cannot see it anymore.
			println("gc rc verify: a reachable object's count reached 0: object", heapBase+s<<granuleShift,
				"layout id", uint(*(*uint16)(unsafe.Add(layoutIDs, s*2))))
			runtimeFatal("gc rc verify: freeing a reachable object")
		}
		rcHide(s, e, noscan)
	}
}

// rcQueueReferents queues for decrement every value in a pointer field of the
// object at granules [s, e] that points into the heap.
func rcQueueReferents(s, e uintptr) {
	base := heapBase + s<<granuleShift
	n := (e + 1 - s) * 2
	rcCopiedWords += uint64(n)
	cnt(cntWords, uint64(n))
	for k := uintptr(0); k < n; k++ {
		if !wordIsPointer(s, k) {
			continue
		}
		cnt(cntPointers, 1)
		if v := *(*uintptr)(unsafe.Pointer(base + k*8)); isOnHeap(v) {
			rcQueueDec(v)
		}
	}
}

// rcHide removes the dead object at granules [s, e] from the side metadata. Its
// neighbours share the bitmap words, and in lazy work threads allocate and run
// barriers while objects die, so every clear is atomic.
func rcHide(s, e uintptr, noscan bool) {
	bmClearAtomic(startBits, s)
	bmClearAtomic(endBits, e)
	if noscan {
		bmClearAtomic(noscanBits, s) // such objects never have unlogged bits
	} else {
		unloggedClearAtomic(s*2, (e+1)*2-1)
	}
	if b := s / granulesPerBlock; blockStateOf(b) == blockLargeHead {
		setBlockState(b, blockFree)
		for t := b + 1; t < heapBlocks && blockStateOf(t) == blockLargeTail; t++ {
			setBlockState(t, blockFree)
		}
	}
}

// rcScanFields applies op to every object the pointer fields of the object at
// granule s refer to.
func rcScanFields(s uintptr, op int) {
	e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
	if bmGet(noscanBits, s) {
		return
	}
	base := heapBase + s<<granuleShift
	n := (e + 1 - s) * 2
	cnt(cntWords, uint64(n))
	for k := uintptr(0); k < n; k++ {
		if !wordIsPointer(s, k) {
			continue
		}
		cnt(cntPointers, 1)
		t, ok := findObject(*(*uintptr)(unsafe.Pointer(base + k*8)))
		if !ok {
			continue
		}
		switch op {
		case rcOpInc:
			rcInc(t)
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
		cnt(cntPromoted, 1)
		s := *(*uintptr)(unsafe.Add(promoteQ, promoteN*8))
		// From now on stores to this object must be logged. The sweep would set
		// the bits too, but the finalizer pass writes pointers into objects that
		// were promoted a moment ago, between this epoch and the sweep.
		e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
		size := uint64(e+1-s) << granuleShift
		liveBytes += size // statistics of a count-only collection
		liveObjects++
		rcPromotedBytes += size // survivors, for the survival trigger
		barrierObjectLive(s, e)
		parPopped(e + 1 - s)
		rcScanFields(s, rcOpInc)
	}
	parDrained()
}

// rcAllWork is the budget that empties the queue.
const rcAllWork = ^uint64(0)

// rcDrainDecrements applies queued decrements, including those of the objects that
// die on the way, until the queue is empty or about budget units of work are done:
// one per decrement, and one per 8 words a dying object's references are queued
// from.
func rcDrainDecrements(budget uint64) {
	done, copied := uint64(0), rcCopiedWords
	for decN != 0 && done+(rcCopiedWords-copied)/8 < budget {
		decN--
		if t, ok := findObject(*(*uintptr)(unsafe.Add(decQ, decN*8))); ok {
			rcDec(t)
		}
		done++
	}
}

// rcEpoch runs after marking, world stopped. See the header comment.
func rcEpoch() {
	rcDropStalePrelogs() // R5: before any increment

	for i := uintptr(0); i < rootCurN; i++ {
		s := *(*uintptr)(unsafe.Add(rootCur, i*8))
		bmClear(rootBits, s)
		rcInc(s)
	}
	phase(phaseEpochRoots)
	parNoteInputs(uintptr(barrierTop), rootCurN)
	rcLogDone = rcLogProcess(0)
	phase(phaseEpochLog)

	if rcByCounts {
		// Re-arm before anything can die: a death clears its object's bits, and
		// arming them afterwards would leave bits in free memory (R4).
		rcRearmLogged()
		phase(phaseEpochEnd) // profile: the re-arm is counted with the epoch end
	}

	// The previous epoch's roots (deferral), as addresses, then the old values of
	// this epoch's log.
	for i := uintptr(0); i < rootPrevN; i++ {
		rcQueueDec(heapBase + *(*uintptr)(unsafe.Add(rootPrev, i*8))<<granuleShift)
	}
	satbAtPause() // the old values are still counted: rule S1, and the trace may end
	rcQueueOldValues(0, rcLogDone)
	phase(phaseEpochDec)
	if rcLazyEpoch {
		// Applied after the world runs again, by allocation slow paths and, at
		// the latest, at the start of the next collection.
		rcLazy = decN != 0
	} else {
		rcDrainDecrements(rcAllWork)
	}
	satbFinish()
	phase(phaseDrain)

	if gcVerify && !rcLazyEpoch {
		rcVerify()
	}
	satbMaybeStart()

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
	rcQueueOldValues(late, rcLogDone)
	rcDrainDecrements(rcAllWork)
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
				cnt(cntTraceFreed, 1)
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
	rcDrainDecrements(rcAllWork)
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
	// Only the part of the table that covers the current heap. The whole table covers
	// the maximum heap size (51 MB for 1 GB), the heap never shrinks, and nothing past
	// its end is ever written.
	memzero(rcCheckTab, heapBlocks*rcBlockWords*8)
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
		println("gc rc: promoted", uint(rcPromoted), "died", uint(rcDied), "over-counts", uint(rcOverCounts), "roots", uint(rootCurN),
			"stale pre-logs dropped", uint(rcStalePrelogs))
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
	cnt(cntEntries, uint64(end-from))
	for i := from; i < end; i++ {
		ent := barrierEntryAt(i)
		if t, ok := findObject(*(*uintptr)(unsafe.Pointer(ent.addr))); ok {
			rcInc(t)
		}
	}
	phase(phaseLogScan)
	rcDrainPromote()
	phase(phasePromote)
	return end
}

// rcQueueOldValues queues for decrement the old values of the log entries
// [from, to). The log is emptied at the end of the pause; the queue keeps them.
func rcQueueOldValues(from, to uintptr) {
	for i := from; i < to; i++ {
		ent := barrierEntryAt(i)
		if isOnHeap(ent.old) {
			rcQueueDec(ent.old)
		}
	}
}

// ---------------------------------------------------------------------------
// Count-only collections (step 4.3b).
//
// Two kinds of collection exist in a -gc=lxr build:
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
// no live object is freed by mistake.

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
	why = satbChoose(why)
	rcWhy = why
	rcByCounts = why == ""
	if !rcByCounts {
		satbCancel() // a full collection frees by its own marks
	}
	rcTraceOff = rcByCounts && !gcVerify
	if rcByCounts {
		rcCountOnlyN++
	} else {
		rcFullsTotal++
	}
	// A full collection needs exact counts before it sweeps. A debug build keeps
	// every other count-only collection's decrements in the pause too, so that it
	// can verify the counts.
	rcLazyEpoch = rcByCounts && (!gcVerify || rcCountOnlyN%2 == 1)
}

// rcAfterSweep runs at the end of every collection, after the sweep.
func rcAfterSweep() {
	if !rcByCounts {
		rcLastFull = liveBytes
		rcStickyNew = 0
	}
	satbAfterSweep()
	rcPredictSurvival()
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

// sweepBlockCounts is the sweep of a count-only collection for a block of small
// and medium objects. It does not visit dead objects: the live ones are exactly
// those with a count above 0 (or pinned), found by reading the block's counts a
// word at a time. The block's start, end and noscan bitmaps are rebuilt from them,
// and everything else in the block, dead objects included, is cleared in bulk.
// It returns the number of free bytes in the block.
func sweepBlockCounts(b uintptr) uintptr {
	const bmWords = granulesPerBlock / 64
	lo := b * granulesPerBlock
	// The collector must not allocate (it holds gcLock), so the bitmaps being
	// rebuilt are globals, not locals a closure could capture.
	sweepNS, sweepNE, sweepNN = [bmWords]uint64{}, [bmWords]uint64{}, [bmWords]uint64{}
	sweepMask = [granulesPerBlock / 32]uint64{}

	words := (*[rcBlockWords]uint64)(unsafe.Add(rcTable, b*rcBlockWords*8))
	for w, v := range words {
		if v == 0 {
			continue
		}
		for k := uintptr(0); v != 0; k, v = k+1, v>>rcBits {
			if v&rcSticky != 0 {
				sweepKeep(b, lo+uintptr(w)*rcPerWord+k)
			}
		}
	}
	// Pinned objects have no count. Count each of them once.
	for w := uintptr(0); w < bmWords; w++ {
		for p := *(*uint64)(unsafe.Add(pinBits, (lo/64+w)*8)); p != 0; p &= p - 1 {
			s := lo + w*64 + uintptr(bits.TrailingZeros64(p))
			if bmGet(startBits, s) && rcGet(rcTable, s) == 0 {
				sweepKeep(b, s)
			}
		}
	}

	for w := uintptr(0); w < bmWords; w++ {
		*(*uint64)(unsafe.Add(startBits, (lo/64+w)*8)) = sweepNS[w]
		*(*uint64)(unsafe.Add(endBits, (lo/64+w)*8)) = sweepNE[w]
		*(*uint64)(unsafe.Add(noscanBits, (lo/64+w)*8)) = sweepNN[w]
		*(*uint64)(unsafe.Add(markBits, (lo/64+w)*8)) = 0
	}
	// Barrier bits: dead objects lose theirs, live objects keep theirs. The bits of
	// live objects are already right: the fields that were logged in this epoch are
	// armed again from the log (rcRearmLogged) and promoted objects by promotion.
	// The AND is atomic, one word at a time, so a bit a running thread clears at the
	// same moment (a barrier claim) is never put back.
	for w := uintptr(0); w < granulesPerBlock/32; w++ {
		atomic.AndUint64((*uint64)(unsafe.Add(unloggedBits, (lo/32+w)*8)), sweepMask[w])
	}

	used := uintptr(0)
	for l := uintptr(0); l < linesPerBlock; l++ {
		if lineMark(b, l) != 0 {
			used++
		}
	}
	setBlockFlags(b, 0)
	switch used {
	case 0:
		setBlockState(b, blockFree)
	case linesPerBlock:
		setBlockState(b, blockFull)
	default:
		setBlockState(b, blockRecycle)
	}
	return (linesPerBlock - used) << lineShift
}

// Scratch bitmaps of sweepBlockCounts: the start, end and noscan bits of the
// objects that survive in the block being swept.
var (
	sweepNS, sweepNE, sweepNN [granulesPerBlock / 64]uint64
	sweepMask                 [granulesPerBlock / 32]uint64 // unlogged-bit words of the surviving objects
)

// sweepKeep records the object starting at granule s of block b as surviving.
func sweepKeep(b, s uintptr) {
	lo := b * granulesPerBlock
	e, ok := bmNext(endBits, s, lo+granulesPerBlock-1)
	if !ok {
		runtimeFatal("gc: object without end bit")
	}
	i := s - lo
	sweepNS[i>>6] |= 1 << (i & 63)
	j := e - lo
	sweepNE[j>>6] |= 1 << (j & 63)
	if bmGet(noscanBits, s) {
		sweepNN[i>>6] |= 1 << (i & 63)
	}
	// The pointer words of the object: two per granule.
	for k := i * 2; k <= j*2+1; k++ {
		sweepMask[k>>6] |= 1 << (k & 63)
	}
	first := i >> (lineShift - granuleShift)
	last := j >> (lineShift - granuleShift)
	for l := first; l <= last; l++ {
		*(*uint8)(unsafe.Add(lineMarks, b*linesPerBlock+l)) = 1
	}
}

// rcRearmLogged runs in a count-only collection after the increments and before any
// decrement. The sweep no longer re-arms every live object, so the fields that were
// logged in the epoch that is ending (their unlogged bit is clear) get it back here.
//
// It does not ask whether the entry's object is alive, because it is: the program
// only stores into objects it can reach, none of which has died since the previous
// collection, and the pre-logged entries of objects that have are dropped (R5). An
// entry exists only for a word whose bit was armed, which makes it a pointer word.
// An object that dies after this has its bits cleared again (rcHide).
// Asking findObject here would be slow anyway: a field inside a large object (a big
// map bucket array) makes it walk back over every block of the object, which cost
// 4.5 s over a mapcache run.
func rcRearmLogged() {
	end := uintptr(barrierTop)
	for i := uintptr(0); i < end; i++ {
		bmSet(unloggedBits, (barrierEntryAt(i).addr-heapBase)>>3)
	}
}

// rcDropStalePrelogs removes from the log the pre-logged entries whose object has
// died since (R5). The last pause pre-logged fields of objects that were alive then.
// One that has died since, in lazy work, gave back what its fields held when it
// died, and its memory may hold new objects by now: the entry would increment
// whatever they hold there and decrement the old value a second time. Only
// pre-logged entries can be stale: the program only stores into objects it could
// reach at that pause, or new ones, and neither can have died. It runs before any
// increment, while a count of 0 still means that no counted object holds the field.
func rcDropStalePrelogs() {
	n, top := barrierPrelogged, uintptr(barrierTop)
	var lo, hi uintptr // granules [lo, hi) of the live object found last
	for i := uintptr(0); i < n; {
		addr := barrierEntryAt(i).addr
		if g := (addr - heapBase) >> granuleShift; g < lo || g >= hi {
			// A pre-logged range can be long and lie in a large object, whose
			// start findObject reaches block by block: look it up once.
			s, ok := findObject(addr)
			if !ok || rcGet(rcTable, s) == 0 {
				// Drop entry i: the last pre-logged entry takes its place, and
				// the last entry of the log takes that one's.
				n--
				top--
				*barrierEntryAt(i) = *barrierEntryAt(n)
				*barrierEntryAt(n) = *barrierEntryAt(top)
				rcStalePrelogs++
				continue
			}
			e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
			lo, hi = s, e+1
		}
		i++
	}
	barrierPrelogged = n
	barrierTop = uint64(top)
}

// ---------------------------------------------------------------------------
// Lazy decrements (step S3.1).

// rcWorkPending reports whether decrements of the last collection are still queued.
// gcLock is held, as for the rest of this section.
func rcWorkPending() bool { return rcLazy }

// rcQueuedDecrements is how many decrements are queued.
func rcQueuedDecrements() uintptr { return decN }

// rcLazyBatch applies a share of them. The allocation slow path calls it on each
// visit.
func rcLazyBatch() {
	if rcLazy {
		start := phaseBatchStart()
		rcLazyWork(rcBatchBudget)
		phaseBatchEnd(start)
	}
}

// rcFinishLazy applies all of them.
func rcFinishLazy() {
	if rcLazy {
		rcLazyWork(rcAllWork)
	}
}

func rcLazyWork(budget uint64) {
	rcDrainDecrements(budget)
	if decN == 0 {
		rcLazyDone()
	}
}

// rcLazyDone runs when the lazy decrements are done. A dirty block that nothing was
// allocated into since the collection still has the line marks of the sweep before
// the deaths: it is left to be swept lazily again, as LXR sweeps the blocks that
// received a decrement once they are all done (section 3.3.1). The allocator starts
// over, to find what the deaths freed, and the heap grows if the collection asked
// for it.
func rcLazyDone() {
	rcLazy = false
	for b := uintptr(0); b < heapBlocks; b++ {
		if blockFlagsOf(b) == flagDirty {
			if gcVerify && blockStateOf(b) == blockInUse {
				runtimeFatal("gc verify: block in use without the young flag")
			}
			memzero(unsafe.Add(lineMarks, b*linesPerBlock), linesPerBlock)
			setBlockFlags(b, 0)
			setBlockState(b, blockStale)
		}
	}
	recycleCursor, freeCursor = 0, 0
	if rcGrowPending {
		rcGrowPending = false
		growAfterGC(freeEstimate())
	}
}

// rcGrowAfterGC applies the growth rule after a collection: now, or, if the
// collection left decrements for later, when they are done, so that it counts what
// they free.
func rcGrowAfterGC(freeBytes uintptr) {
	if rcLazy {
		rcGrowPending = true
		return
	}
	growAfterGC(freeBytes)
}

// rcKeepMarks copies the marks of a debug build's trace for the check at death
// (rcDeath): lazy work kills after the sweep has cleared them.
func rcKeepMarks() {
	memmove(rcPauseMarks, markBits, (heapBlocks*granulesPerBlock+63)/64*8)
}

// rcSweepForVerify reports whether a debug build sweeps every stale block and
// verifies the heap after this collection that frees by counts: every fourth one,
// which keeps its decrements in the pause. The others leave their stale blocks to
// meet the lazy decrements.
func rcSweepForVerify() bool { return rcCountOnlyN%4 == 0 }

// ---------------------------------------------------------------------------
// Lazy sweeping (step 4.6, DESIGN.md section 13).

// rcSweepBlock is the sweep of a count-only collection for one block (step S1). Only
// a block that can have changed is handled: one that is young or dirty (see the flags).
// Every other block keeps its state and line marks, and a stale block stays stale.
//
// A handled block with a line reserved for a thread's current hole is swept now, object
// by object (see the comment on blockHasReservedLine), and stays young because the
// thread keeps allocating into it. Every other handled block becomes stale and is swept
// by the allocator when it gets there (lazySweepBlock). It returns the free bytes of a
// block it swept now.
func rcSweepBlock(b uintptr) uintptr {
	f := blockFlagsOf(b)
	switch {
	case blockStateOf(b) == blockStale:
		// Not swept since an earlier collection, and no allocator has been into it:
		// the lazy sweep reads everything it needs from the counts.
		setBlockFlags(b, 0)
		cnt(cntBlocksStale, 1)
		return 0
	case f == 0:
		if blockStateOf(b) == blockInUse {
			runtimeFatal("gc: block in use without the young flag")
		}
		cnt(cntBlocksSkipped, 1)
		return 0
	}
	if f&flagYoung == 0 {
		// Dirty only. Its marks are those of its last sweep; a young block's were zeroed
		// at the start of the collection (zeroYoungLineMarks), and no thread's hole
		// can be in this one.
		memzero(unsafe.Add(lineMarks, b*linesPerBlock), linesPerBlock)
		cnt(cntBlocksDirty, 1)
	} else {
		cnt(cntBlocksYoung, 1)
	}
	if blockHasReservedLine(b) {
		setBlockFlags(b, flagYoung)
		return sweepBlock(b)
	}
	setBlockFlags(b, 0)
	setBlockState(b, blockStale)
	return 0
}

// rcVerifySwept runs in verifyHeap for every object that is left after a collection
// (all stale blocks swept). One with count 0 that is not pinned should have been freed.
// This is what catches a count-only collection that skipped a block it should have
// handled: a missing dirty flag keeps a dead object and its lines.
func rcVerifySwept(s uintptr) {
	if rcGet(rcTable, s) == 0 && !bmGet(pinBits, s) {
		println("gc verify: object", heapBase+s<<granuleShift, "has count 0 and survived the sweep; block state", blockStateOf(s/granulesPerBlock), "flags", blockFlagsOf(s/granulesPerBlock))
		runtimeFatal("gc verify: dead object kept by the sweep")
	}
}

// rcVerifyUnlogged runs in debug builds at the end of every collection, world
// stopped: every unlogged bit must lie in a live object, one with a count above 0 or
// pinned. A bit left in free memory is dangerous: zeroing a new object there would
// log whatever the words hold as old values, and the next collection would decrement
// what they point to.
func rcVerifyUnlogged() {
	var s, end uintptr // the object found last: granules [s, end)
	words := (gcHeapSpan>>3 + 63) / 64
	for wi := uintptr(0); wi < words; wi++ {
		for w := *(*uint64)(unsafe.Add(unloggedBits, wi*8)); w != 0; w &= w - 1 {
			i := wi*64 + uintptr(bits.TrailingZeros64(w))
			if g := i / 2; g >= s && g < end { // two words per granule
				continue
			}
			t, ok := findObject(heapBase + i<<3)
			if !ok || rcGet(rcTable, t) == 0 && !bmGet(pinBits, t) {
				println("gc rc verify: unlogged bit outside a live object: word", heapBase+i<<3,
					"block state", blockStateOf(i/(2*granulesPerBlock)), "full collection", !rcByCounts)
				runtimeFatal("gc rc verify: unlogged bit in dead memory")
			}
			e, _ := bmNext(endBits, t, heapBlocks*granulesPerBlock-1)
			s, end = t, e+1
		}
	}
}

// rcFullSweepBlock is the sweep of a full collection for one block. The flags come out
// as after a count-only collection: a block that holds a thread's hole is young.
func rcFullSweepBlock(b uintptr) uintptr {
	reserved := blockHasReservedLine(b)
	free := sweepBlock(b)
	if reserved {
		setBlockFlags(b, flagYoung)
	} else {
		setBlockFlags(b, 0)
	}
	return free
}

// blockHasReservedLine reports whether a line of the block is marked at this point
// of a collection, which is only the case if finishThread reserved it because a
// thread allocates into it. That thread may have been stopped halfway through
// registerObject, which sets the noscan, end and start bits one by one. The bits it
// set so far belong to no object yet, and rebuilding the bitmaps from the counts
// would erase them, so such a block must not be rebuilt. The per-object sweep leaves
// them alone. The thread also keeps allocating into the block after the collection,
// and young objects have no count, so it could not be swept from the counts later.
func blockHasReservedLine(b uintptr) bool {
	for w := uintptr(0); w < linesPerBlock/8; w++ {
		if *(*uint64)(unsafe.Add(lineMarks, b*linesPerBlock+w*8)) != 0 {
			return true
		}
	}
	return false
}

// lazySweepBlock sweeps a stale block: the allocator calls it, with gcLock held, on
// the way to a block it wants to allocate into. Threads keep running meanwhile, but
// none of them allocates into a stale block, and the barrier only touches the
// unlogged bits, which sweepBlockCounts updates with atomic operations.
func lazySweepBlock(b uintptr) {
	testNoteSweep()
	sweepBlockCounts(b)
}

// sweepAllStale sweeps every stale block now. Debug builds do it before they verify
// the heap, and the allocator could do it when it runs out of blocks.
func sweepAllStale() {
	for b := uintptr(0); b < heapBlocks; b++ {
		if blockStateOf(b) == blockStale {
			lazySweepBlock(b)
		}
	}
}

// rcStaleDead reports whether the object at granule s is dead and only still has
// its start bit because its block has not been swept: an object with count 0 in a
// stale block. A stale block is one that was not swept since the previous collection,
// so count 0 there means dead; the young objects of a block live in blocks swept
// after that collection. findObject hides such objects, so that a stale pointer on a
// stack cannot resurrect one. Pinned objects have no count and are never dead here.
func rcStaleDead(s uintptr) bool {
	return blockStateOf(s/granulesPerBlock) == blockStale && rcGet(rcTable, s) == 0 && !bmGet(pinBits, s)
}
