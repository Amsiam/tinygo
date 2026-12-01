//go:build gc.immix

package runtime

// Immix mark-region garbage collector (-gc=immix).
//
// Reference: Blackburn & McKinley, "Immix: A Mark-Region Garbage Collector with
// Space Efficiency, Fast Collection, and Mutator Performance", PLDI 2008.
//
// Heap organisation (paper section 3.1):
//   - The heap is divided into 32 KB blocks, each made of 128 lines of 256 B.
//   - Small and medium objects (<= 8 KB) live inside one block and may span
//     lines. Large objects (> 8 KB) take whole contiguous blocks (our large
//     object space; it shares the block pool, deviation from the paper's
//     separate LOS to keep the metadata simple).
//   - Allocation is bump-pointer allocation into "holes" (runs of free lines)
//     of recyclable blocks, then into completely free blocks (section 3.2).
//     Medium objects that do not fit the current hole go to an overflow block
//     taken from the free blocks (section 3.2, "overflow allocation").
//   - Collection is stop-the-world mark-region (section 3.3): mark objects,
//     then derive line and block liveness. There is no evacuation here. Every
//     object is effectively pinned, which is what we need for conservative
//     stack roots anyway.
//
// Metadata is kept on the side, because TinyGo objects have no header. All
// side tables are mmap'ed once for the maximum heap size (virtual memory only
// costs RAM when touched), so growing the heap never moves them:
//   - start/end/mark/noscan/pin bitmaps, one bit per 16 byte granule.
//     start: first granule of an object; end: last granule of an object.
//     A conservative pointer is resolved to its object by searching backwards
//     for a start bit and forwards for an end bit.
//   - lineMarks: one byte per line, set when a live object touches the line.
//   - blockState: one byte per block.
//
// Deviations from the paper, all deliberate for this milestone:
//   - Each thread bump-allocates in its own hole without any lock (state in
//     task.GCAlloc, stored in the thread's Task). Taking a new hole or block,
//     medium and large objects, and collections take gcLock. The paper uses
//     thread-local allocators the same way (section 3.2).
//   - Objects are scanned conservatively. Only objects allocated with the
//     NoPtrs layout are skipped (noscan bit).
//   - Linux/amd64 (64-bit) and a stop-the-world scheduler (threads/none) only.

import (
	"internal/gclayout"
	"internal/task"
	"math/bits"
	"sync/atomic"
	"unsafe"
)

const needsStaticHeap = true

const (
	granuleShift = 4 // 16 byte allocation granule
	granuleSize  = 1 << granuleShift
	lineShift    = 8 // 256 byte lines
	lineSize     = 1 << lineShift
	blockShift   = 15 // 32 KB blocks
	blockSize    = 1 << blockShift

	linesPerBlock    = blockSize / lineSize
	granulesPerBlock = blockSize / granuleSize
	maxSmallSize     = 8192 // larger objects go to the large object space

	markStackEntries = 4 << 20 // see markOverflow for what happens when it is full
)

// Block states.
const (
	blockFree      uint8 = iota // no objects
	blockRecycle                // some lines are free (after a collection)
	blockFull                   // no free lines
	blockInUse                  // currently being allocated into
	blockLargeHead              // first block of a large object
	blockLargeTail              // other blocks of a large object
	blockStale                  // not swept since the last (count-only) collection; swept when the allocator reaches it
)

var (
	heapBase   uintptr // heapStart rounded up to a block boundary
	heapBlocks uintptr // number of blocks in the currently usable heap
	maxBlocks  uintptr // number of blocks the reserved address range can hold

	// Side metadata.
	startBits, endBits, markBits, noscanBits, pinBits unsafe.Pointer
	lineMarks                                         unsafe.Pointer
	blockStates                                       unsafe.Pointer

	// Mark queue (object start granules). If it fills up, marking continues but
	// children are not pushed: markOverflow makes the collector rescan all
	// marked objects until nothing is left unmarked (like the overflow
	// handling in classic mark-sweep collectors).
	markQueue    unsafe.Pointer
	markTop      uintptr
	markOverflow bool

	// Allocator state shared by all threads. Protected by gcLock. The per-thread
	// holes live in task.GCAlloc; globalAlloc is used by code that runs before
	// the calling thread has a task (and in non-threaded builds).
	globalAlloc      task.GCAlloc
	ovfPtr, ovfLimit uintptr // overflow block for medium objects
	recycleCursor    uintptr
	freeCursor       uintptr

	// Statistics.
	gcTotalAlloc  uint64
	gcMallocs     uint64
	gcNumGC       uint32
	liveBytes     uint64 // live after the last collection
	liveObjects   uint64
	sinceBytes    uint64 // allocated since the last collection
	sinceObjects  uint64
	stressCounter uint64

	gcLock task.PMutex

	// gcForceFull makes the next collection a full one (a trace) even when the
	// reference counts could reclaim on their own (-gc=lxr only; runGC clears it).
	gcForceFull bool

	// gcCause is why the next or current collection starts (statistics only;
	// runGC resets it to causeCall).
	gcCause uint8
)

// Why a collection started, as -tags=gcdebug and gcphases report it.
const (
	causeCall     = iota // runtime.GC() or finalizer pressure
	causeStress          // the stress interval of -tags=gcdebug
	causeHeap            // an allocation found no room
	causeRetry           // still no room after that: collect again, with a trace
	causeSurvival        // the survival trigger of -gc=lxr (gc_immix_trigger.go)
)

var gcCauseNames = [...]string{causeCall: "call", causeStress: "stress",
	causeHeap: "heap", causeRetry: "retry", causeSurvival: "survival"}

// ---------------------------------------------------------------------------
// Bitmap helpers. Index i is a granule number relative to heapBase.

func bmWord(bm unsafe.Pointer, i uintptr) *uint64 {
	return (*uint64)(unsafe.Add(bm, (i>>6)*8))
}

func bmGet(bm unsafe.Pointer, i uintptr) bool {
	return *bmWord(bm, i)>>(i&63)&1 != 0
}

// bmSet and bmClear are for the stopped world (collector) only.
func bmSet(bm unsafe.Pointer, i uintptr) {
	*bmWord(bm, i) |= 1 << (i & 63)
}

func bmClear(bm unsafe.Pointer, i uintptr) {
	*bmWord(bm, i) &^= 1 << (i & 63)
}

// Threads register their objects concurrently and bitmap words are shared
// between neighbouring holes, so the mutator side uses atomic updates.
func bmSetAtomic(bm unsafe.Pointer, i uintptr) {
	atomic.OrUint64(bmWord(bm, i), 1<<(i&63))
}

func bmClearAtomic(bm unsafe.Pointer, i uintptr) {
	atomic.AndUint64(bmWord(bm, i), ^(uint64(1) << (i & 63)))
}

// bmNext returns the lowest set bit in [i, hi].
func bmNext(bm unsafe.Pointer, i, hi uintptr) (uintptr, bool) {
	for i <= hi {
		w := *bmWord(bm, i) >> (i & 63)
		if w != 0 {
			r := i + uintptr(bits.TrailingZeros64(w))
			return r, r <= hi
		}
		i = (i | 63) + 1
	}
	return 0, false
}

// bmPrev returns the highest set bit in [lo, i].
func bmPrev(bm unsafe.Pointer, i, lo uintptr) (uintptr, bool) {
	for {
		w := *bmWord(bm, i) << (63 - i&63)
		if w != 0 {
			r := i - uintptr(bits.LeadingZeros64(w))
			return r, r >= lo
		}
		first := i &^ 63
		if first <= lo {
			return 0, false
		}
		i = first - 1
	}
}

func blockAddr(b uintptr) uintptr { return heapBase + b<<blockShift }

func blockStateOf(b uintptr) uint8 { return *(*uint8)(unsafe.Add(blockStates, b)) }

func setBlockState(b uintptr, s uint8) { *(*uint8)(unsafe.Add(blockStates, b)) = s }

func lineMark(b, line uintptr) uint8 {
	return *(*uint8)(unsafe.Add(lineMarks, b*linesPerBlock+line))
}

func isOnHeap(ptr uintptr) bool {
	return ptr >= heapBase && ptr < heapBase+heapBlocks<<blockShift
}

// mapNoReserve is MAP_NORESERVE on linux/amd64, the only target -gc=immix
// supports.
const mapNoReserve = 0x4000

// reserve maps size bytes of zeroed memory for side metadata. The tables are
// sized for the worst case of the maximum heap, and only the pages that get
// touched use memory. mapNoReserve keeps the kernel from counting a whole table
// against its memory limit up front; it has no effect when overcommit is strict
// (vm.overcommit_memory=2).
func reserve(size uintptr) unsafe.Pointer {
	p := mmap(nil, size, flag_PROT_READ|flag_PROT_WRITE, flag_MAP_PRIVATE|flag_MAP_ANONYMOUS|mapNoReserve, -1, 0)
	if p == unsafe.Pointer(^uintptr(0)) {
		runtimeFatal("gc: cannot allocate side metadata")
	}
	return p
}

// ---------------------------------------------------------------------------
// Initialisation and heap growth.

func initHeap() {
	if unsafe.Sizeof(uintptr(0)) != 8 {
		runtimeFatal("gc: immix needs a 64-bit target")
	}
	heapBase = (heapStart + blockSize - 1) &^ (blockSize - 1)
	maxBlocks = (heapStart + heapMaxSize - heapBase) >> blockShift
	heapBlocks = (heapEnd - heapBase) >> blockShift

	granules := maxBlocks * granulesPerBlock
	bitmapBytes := (granules + 63) / 64 * 8
	startBits = reserve(bitmapBytes)
	endBits = reserve(bitmapBytes)
	markBits = reserve(bitmapBytes)
	noscanBits = reserve(bitmapBytes)
	pinBits = reserve(bitmapBytes)
	lineMarks = reserve(maxBlocks * linesPerBlock)
	blockStates = reserve(maxBlocks)
	markQueue = reserve(markStackEntries * 8)
	if gcBarrier {
		initBarrier()
		initRC()
	}
}

// setHeapEnd is called to grow the heap. New blocks are zero in blockStates,
// which means free, so nothing else has to be done.
func setHeapEnd(newHeapEnd uintptr) {
	heapEnd = newHeapEnd
	heapBlocks = (heapEnd - heapBase) >> blockShift
	if heapBlocks > maxBlocks {
		heapBlocks = maxBlocks
	}
	if gcBarrier {
		barrierHeapGrew()
	}
}

// ---------------------------------------------------------------------------
// Allocation.

// nextBlockWith returns the next block with the given state at or after
// *cursor, and advances the cursor past it.
func nextBlockWith(state uint8, cursor *uintptr) (uintptr, bool) {
	for b := *cursor; b < heapBlocks; b++ {
		if blockStateOf(b) == blockStale {
			if rcSkipStale() {
				// Decrements are pending: objects in this block may still die,
				// and the block would be swept a second time when the queue
				// empties (rcLazyDone). Leave it. If no block is left, the
				// failed allocation finishes the decrements (allocSlow) and
				// the walk starts again.
				continue
			}
			lazySweepBlock(b)
		}
		if blockStateOf(b) == state {
			*cursor = b + 1
			return b, true
		}
	}
	*cursor = heapBlocks
	return 0, false
}

// nextHole makes a's bump allocator point at the next run of free lines.
// It reports false when there is no recyclable or free block left.
func nextHole(a *task.GCAlloc) bool {
	for {
		if a.Active {
			l := a.Line
			for l < linesPerBlock && lineMark(a.Block, l) != 0 {
				l++
			}
			if l < linesPerBlock {
				start := l
				for l < linesPerBlock && lineMark(a.Block, l) == 0 {
					l++
				}
				a.Line = l
				a.Ptr = blockAddr(a.Block) + start<<lineShift
				a.HoleStart = a.Ptr
				a.Limit = blockAddr(a.Block) + l<<lineShift
				rcHandOut(a.Limit - a.Ptr)
				return true
			}
			a.Active = false // block exhausted; stays blockInUse until the next GC
		}
		b, ok := nextBlockWith(blockRecycle, &recycleCursor)
		if !ok {
			b, ok = nextBlockWith(blockFree, &freeCursor)
			if !ok {
				return false
			}
		}
		setBlockState(b, blockInUse)
		rcBlockYoung(b)
		a.Block = b
		a.Line = 0
		a.Active = true
	}
}

// allocSmall allocates size bytes (a multiple of the granule size, at most
// maxSmallSize) for the thread owning a. It returns 0 if the heap has no room.
func allocSmall(a *task.GCAlloc, size uintptr) uintptr {
	if a.Ptr+size <= a.Limit {
		p := a.Ptr
		a.Ptr += size
		return p
	}
	fragTail(a.Limit-a.Ptr, size)
	if size > lineSize {
		// Medium object that doesn't fit the hole: overflow allocation.
		if ovfPtr+size > ovfLimit {
			b, ok := nextBlockWith(blockFree, &freeCursor)
			if !ok {
				// No wholly free block left. Before giving up (which would
				// collect or grow the heap) look for a hole that is big enough:
				// a fragmented heap can have plenty of free lines and no free
				// block. Holes that are too small are skipped, and stay unused
				// until the next collection.
				for nextHole(a) {
					if a.Ptr+size <= a.Limit {
						p := a.Ptr
						a.Ptr += size
						return p
					}
					fragSkip(a.Limit - a.Ptr)
				}
				return 0
			}
			setBlockState(b, blockInUse)
			rcBlockYoung(b)
			ovfPtr = blockAddr(b)
			ovfLimit = ovfPtr + blockSize
			rcHandOut(blockSize)
		}
		p := ovfPtr
		ovfPtr += size
		fragOverflow(size)
		return p
	}
	for nextHole(a) {
		if a.Ptr+size <= a.Limit {
			p := a.Ptr
			a.Ptr += size
			return p
		}
		fragSkip(a.Limit - a.Ptr)
	}
	return 0
}

// allocLarge finds n contiguous free blocks. It returns 0 if there are none.
func allocLarge(size uintptr) uintptr {
	n := (size + blockSize - 1) >> blockShift
	run := uintptr(0)
	for b := uintptr(0); b < heapBlocks; b++ {
		if blockStateOf(b) == blockStale {
			lazySweepBlock(b)
		}
		if blockStateOf(b) != blockFree {
			run = 0
			continue
		}
		run++
		if run == n {
			first := b + 1 - n
			setBlockState(first, blockLargeHead)
			for i := first + 1; i <= b; i++ {
				setBlockState(i, blockLargeTail)
			}
			rcHandOut(size)
			return blockAddr(first)
		}
	}
	return 0
}

// registerObject publishes a new object in the side metadata. The order
// matters: a thread can be stopped by the collector between any two of these
// stores. noscan and end are set before start, so an object whose start bit is
// not set yet is simply invisible (its hole is reserved, see reserveHole) and
// one with a start bit is complete.
func registerObject(addr, size uintptr, layout unsafe.Pointer) {
	g := (addr - heapBase) >> granuleShift
	if layout == gclayout.NoPtrs.AsPtr() {
		bmSetAtomic(noscanBits, g)
	} else if gcBarrier {
		// Pointer-free objects are identified by the noscan bit and need no id.
		recordLayout(g, layout)
	}
	bmSetAtomic(endBits, g+size>>granuleShift-1)
	bmSetAtomic(startBits, g)
}

// alloc returns size zeroed bytes. layout is only used to detect pointer-free
// objects. It may run a garbage collection or grow the heap.
//
//go:noinline
func alloc(size uintptr, layout unsafe.Pointer) unsafe.Pointer {
	if size == 0 {
		return alloc_zero(size, layout)
	}
	rounded := (size + granuleSize - 1) &^ (granuleSize - 1)
	if rounded < size {
		runtimeFatal("out of memory")
	}

	a := task.CurrentGCAlloc()
	forceGC, visit := false, false
	if a != nil && rounded <= maxSmallSize {
		if gcStressInterval != 0 {
			a.Stress++
			if a.Stress >= gcStressInterval {
				a.Stress = 0
				forceGC = true
			} else if a.Stress == gcStressInterval/2 && rcLazy {
				// Halfway to the next forced collection, while lazy decrements
				// (-gc=lxr) are pending, one allocation takes the slow path too,
				// so that a batch runs between the program's writes. More visits,
				// or visits with nothing pending, make the threads of a program
				// that collects all the time crawl: they queue for gcLock, which
				// is not fair. (rcLazy is read without gcLock: a stale value only
				// moves a visit.)
				visit = true
			}
		}
		// Fast path: bump allocation in this thread's hole, no lock.
		if p := a.Ptr; !forceGC && !visit && p+rounded <= a.Limit {
			a.Ptr = p + rounded
			a.Mallocs++
			a.RawBytes += uint64(size)
			a.Bytes += uint64(rounded)
			// Zero first, then register: a collection must never see a
			// registered object that still holds the garbage of the memory's
			// previous use. Until it is registered the object is invisible to
			// the collector, which is safe because this thread's whole hole is
			// reserved at every collection (see finishThread).
			memzero(unsafe.Pointer(p), rounded)
			registerObject(p, rounded, layout)
			return unsafe.Pointer(p)
		}
	}
	return allocSlow(a, size, rounded, layout, forceGC)
}

// allocSlow handles everything that needs the heap lock: getting a new hole or
// block, medium and large objects, collections and heap growth.
func allocSlow(a *task.GCAlloc, size, rounded uintptr, layout unsafe.Pointer, forceGC bool) unsafe.Pointer {
	gcLock.Lock()
	if a == nil {
		a = &globalAlloc
		if gcStressInterval != 0 {
			stressCounter++
			if stressCounter >= gcStressInterval {
				stressCounter = 0
				forceGC = true
			}
		}
	}
	gcTotalAlloc += uint64(size)
	gcMallocs++
	sinceBytes += uint64(rounded)
	sinceObjects++

	if forceGC {
		gcCause = causeStress
		runGC()
	}

	var addr uintptr
	ranGC, ranFull := false, false
	if gcRC && rcSurvivalDue() {
		// LXR section 3.2.1: collect before the objects expected to survive make
		// the pause long (gc_immix_trigger.go). Then make room as after a full
		// heap; if the allocation still fails, the next step is the trace.
		gcCause = causeSurvival
		rcGrowAfterGC(runGC())
		ranGC = true
	} else if !forceGC && !rcWorkerActive() {
		// -gc=lxr applies a share of the last collection's decrements on each
		// visit (lazy decrements).
		rcLazyBatch()
	}
	for {
		if rounded <= maxSmallSize {
			addr = allocSmall(a, rounded)
		} else {
			addr = allocLarge(rounded)
		}
		if addr != 0 {
			break
		}
		if rcWorkPending() {
			// The pending decrements may free enough: finish them and try again
			// before collecting.
			phaseLeftover(rcQueuedDecrements()) // a collection that follows waits too
			rcFinishLazy()
			continue
		}
		if !ranGC {
			gcCause = causeHeap
			freeBytes := runGC()
			ranGC = true
			rcGrowAfterGC(freeBytes)
			continue
		}
		if gcRC && !ranFull {
			// The counts alone did not free enough (cycles, saturated counts):
			// trace before asking the OS for more memory.
			ranFull = true
			gcForceFull = true
			gcCause = causeRetry
			growAfterGC(runGC())
			continue
		}
		if growHeap() {
			continue
		}
		if gcStats {
			println("gc: out of memory, need", uint(rounded))
		}
		runtimeFatal("out of memory")
	}
	phaseAllocated()

	// Zero first, then register, as in the fast path. Unlike there, the zeroing
	// happens under gcLock: this region is not covered by a thread's reserved
	// hole (large objects and overflow blocks), so the collector could treat it
	// as free until it is registered, and no collection can run while the lock
	// is held.
	memzero(unsafe.Pointer(addr), rounded)
	registerObject(addr, rounded, layout)
	gcLock.Unlock()

	// If the collection above queued finalizers, run them now that gcLock is free.
	if finalizersQueued {
		finalizersQueued = false
		wakeFinalizer()
	}
	rcWorkerWake()

	return unsafe.Pointer(addr)
}

// growAfterGC grows the heap until the free space after a collection is at least
// a third of the heap (the same headroom the block collector keeps).
//
// A larger target, "free space at least as large as the live data" (Go's default
// heap goal), was measured and rejected: it halves the number of collections but
// raises memory use and lengthens the p99 pause (see gcbench/README.md).
func growAfterGC(freeBytes uintptr) {
	for {
		target := (heapBlocks << blockShift) / 3
		if freeBytes >= target {
			return
		}
		before := heapBlocks
		if !growHeap() {
			return
		}
		freeBytes += (heapBlocks - before) << blockShift
	}
}

// allocManual allocates pointer-free memory that stays alive until free.
func allocManual(size uintptr) unsafe.Pointer {
	if size == 0 {
		return alloc_zero(size, gclayout.NoPtrs.AsPtr())
	}
	ptr := alloc(size, gclayout.NoPtrs.AsPtr())
	bmSetAtomic(pinBits, (uintptr(ptr)-heapBase)>>granuleShift)
	return ptr
}

// free releases a manual allocation. The memory is reclaimed by the next
// collection, not immediately.
func free(ptr unsafe.Pointer) {
	if ptr == nil {
		return
	}
	gcLock.Lock()
	addr := uintptr(ptr)
	if !isOnHeap(addr) || addr&(granuleSize-1) != 0 || !bmGet(pinBits, (addr-heapBase)>>granuleShift) {
		gcLock.Unlock()
		runtimeFatal("free: invalid pointer")
	}
	bmClearAtomic(pinBits, (addr-heapBase)>>granuleShift)
	rcBlockDirty((addr - heapBase) >> blockShift) // no decrement will tell the next count-only sweep
	gcLock.Unlock()
}

func freeTaskStack(addr uintptr) {
	// Task stacks are only used by schedulers immix does not support.
}

// ---------------------------------------------------------------------------
// Marking.

// findObject resolves a (possibly interior) pointer to the start granule of the
// heap object containing it.
func findObject(root uintptr) (uintptr, bool) {
	if !isOnHeap(root) {
		return 0, false
	}
	b := (root - heapBase) >> blockShift
	g := (root - heapBase) >> granuleShift
	var s uintptr
	switch blockStateOf(b) {
	case blockFree:
		return 0, false
	case blockLargeTail:
		for blockStateOf(b) == blockLargeTail {
			b--
		}
		s = b * granulesPerBlock
		if !bmGet(startBits, s) {
			return 0, false
		}
	case blockLargeHead:
		s = b * granulesPerBlock
		if !bmGet(startBits, s) {
			return 0, false
		}
	default:
		var ok bool
		s, ok = bmPrev(startBits, g, b*granulesPerBlock)
		if !ok {
			return 0, false
		}
	}
	e, ok := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
	if !ok || g > e {
		return 0, false
	}
	if rcStaleDead(s) {
		return 0, false
	}
	return s, true
}

// markRoot marks the object root points into, if any.
func markRoot(addr, root uintptr) {
	s, ok := findObject(root)
	if !ok {
		return
	}
	if gcRC && addr != 0 && !isOnHeap(addr) {
		// The slot is outside the heap (a stack or a global): a root hit. Heap
		// scans pass a heap address, the finalizer pass passes 0.
		rcRecordRoot(s)
	}
	if rcTraceOff {
		return // a count-only collection: the counts decide what is live
	}
	if bmGet(markBits, s) {
		return
	}
	bmSet(markBits, s)
	if bmGet(noscanBits, s) {
		return
	}
	if markTop == markStackEntries {
		markOverflow = true
		return
	}
	*(*uintptr)(unsafe.Add(markQueue, markTop*8)) = s
	markTop++
}

// markRoots scans [start, end) conservatively. start must be word aligned.
func markRoots(start, end uintptr) {
	if gcAsserts && (start >= end || start%unsafe.Alignof(start) != 0) {
		runtimeFatal("gc: unexpected range to mark")
	}
	scanConservative(start, end-start)
}

func scanConservative(addr, length uintptr) {
	for length >= unsafe.Sizeof(addr) {
		markRoot(addr, *(*uintptr)(unsafe.Pointer(addr)))
		addr += unsafe.Sizeof(addr)
		length -= unsafe.Sizeof(addr)
	}
}

// scanObject marks everything the object starting at granule s points to.
func scanObject(s uintptr) {
	if gcInjectBug && s%97 == 0 {
		return // deliberately lose the children of some objects (see gcverify)
	}
	e, ok := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
	if !ok {
		runtimeFatal("gc: object without end bit")
	}
	if gcRC {
		// Reference counting only sees the pointer fields of the layout, so the
		// trace must agree with it about what is reachable.
		scanPrecise(s, e)
		return
	}
	scanConservative(heapBase+s<<granuleShift, (e-s+1)<<granuleShift)
}

func drainMarkStack() {
	for {
		for markTop != 0 {
			markTop--
			scanObject(*(*uintptr)(unsafe.Add(markQueue, markTop*8)))
		}
		if !markOverflow {
			return
		}
		// The stack overflowed: rescan every marked object. Children that are
		// still unmarked get marked (and pushed) by scanObject.
		markOverflow = false
		for b := uintptr(0); b < heapBlocks; b++ {
			st := blockStateOf(b)
			if st == blockFree || st == blockLargeTail {
				continue
			}
			g := b * granulesPerBlock
			hi := g + granulesPerBlock - 1
			if st == blockLargeHead {
				hi = g
			}
			for {
				s, ok := bmNext(startBits, g, hi)
				if !ok {
					break
				}
				if bmGet(markBits, s) && !bmGet(noscanBits, s) {
					scanObject(s)
				}
				g = s + 1
			}
		}
	}
}

// With a single stack (scheduler none) gc_stack_raw.go scans the system stack
// itself. Goroutine stacks on the heap only exist with the tasks scheduler,
// which -gc=immix refuses at build time.
func markCurrentGoroutineStack(sp uintptr) {
	runtimeFatal("gc: goroutine stacks are not supported by immix")
}
func markLiveStack(sp uintptr) { runtimeFatal("gc: goroutine stacks are not supported by immix") }

// ---------------------------------------------------------------------------
// Collection.

// GC performs a garbage collection cycle.
func GC() {
	gcLock.Lock()
	gcForceFull = true // an explicit request gets a full collection (finalizers, cycles)
	runGC()
	gcLock.Unlock()

	// If the collection queued finalizers, run them now that gcLock is free.
	if finalizersQueued {
		finalizersQueued = false
		wakeFinalizer()
		waitForFinalizers()
	}
}

// waitForFinalizers gives the finalizer thread a short, bounded time to run
// what an explicit runtime.GC() just queued. Immix collects so fast that a
// program calling runtime.GC() in a loop can otherwise outrun the finalizer
// thread's wake-up by a wide margin. Go does not promise this, but nothing
// forbids it; the bound keeps a blocking finalizer from stalling the caller.
func waitForFinalizers() {
	if !hasParallelism {
		return // scheduler.none already drained inline in wakeFinalizer
	}
	deadline := nanotime() + 2e6 // 2 ms
	for nanotime() < deadline {
		gcLock.Lock()
		done := finalizerPending == nil
		gcLock.Unlock()
		if done {
			return
		}
		Gosched()
	}
}

// runGC does a stop-the-world mark-region collection and returns the number of
// free bytes afterwards. gcLock must be held.
//
// The world stays stopped until the sweep is done: threads allocate without
// the lock, so letting them run would race with the sweep on the bitmaps.
func runGC() (freeBytes uintptr) {
	// -gc=lxr first finishes the decrements the last collection left, while the
	// other threads still run: only the root scan must not see an object that is
	// about to die. Only then is the kind of this collection chosen, so that the
	// policy sees exact numbers.
	phaseLeftover(rcQueuedDecrements())
	rcFinishLazy()

	// The global allocator and the overflow block are abandoned; the sweep
	// recomputes which of their lines are really in use.
	phaseStart()
	globalAlloc = task.GCAlloc{}
	ovfPtr, ovfLimit = 0, 0

	// A full collection traces; a count-only one (-gc=lxr) lets the counts
	// decide. Debug builds trace in both, to check the counts against the marks.
	rcChooseKind()

	// The line marks are rebuilt by the sweep. A count-only collection only sweeps
	// the blocks that changed, so only their marks are cleared (rcSweepBlock).
	if rcByCounts {
		zeroYoungLineMarks()
	} else {
		// A full collection changes counts before it sweeps, while rcStaleDead takes
		// a count of 0 in a stale block to mean "dead since an earlier collection".
		// An object whose count fell to 0 in this collection would be hidden from
		// the finalizer pass, which could then not resurrect it: it was freed with
		// its finalizer still to run. So the lazy sweep is finished first, while
		// that rule is still true.
		sweepAllStale()
		memzero(lineMarks, heapBlocks*linesPerBlock)
	}

	// A debug build (gcdebug, gccheck) prints while the world is stopped. A thread
	// stopped in the middle of a print would keep printLock, and the collector would
	// wait for it forever. Holding the lock while the world stops means that no
	// stopped thread holds it. Only print and println take it, after their
	// arguments are evaluated, so nothing waits for gcLock while holding it.
	if gcStats || gcCheck {
		printlock()
	}
	gcMarkReachable() // stops the world, marks stacks and globals
	if gcStats || gcCheck {
		printunlock()
	}
	phase(phaseRoots)
	if !rcTraceOff {
		drainMarkStack()
		if gcVerify {
			verifyMarked()
		}
	}
	if gcVerify && rcByCounts {
		rcKeepMarks()
	}
	phase(phaseMark)
	// Barrier coverage checker: the bits and the shadow describe the epoch that
	// is ending. It must run before the RC epoch, which sets bits of its own for
	// the objects it promotes.
	if gcBarrier && gcCheck {
		barrierCheck()
	}
	if gcRC {
		if rcByCounts {
			rcFinalizerRoots()
		}
		rcEpoch()
	}

	// Queue finalizers of unreachable objects and resurrect those objects (and
	// everything they reference) for this cycle. World is stopped, gcLock held.
	// A count-only collection leaves finalizers to the next full one.
	if !rcByCounts {
		scanFinalizers()
		if gcRC {
			rcAfterFinalizers()
		}
	}

	phase(phaseFinalizers)

	// Per-thread allocator: fold statistics and reserve current holes.
	sinceBytes, sinceObjects = 0, 0
	task.ForEachGCAllocStopped(finishThread)
	phase(phaseThreads)

	freeBytes = sweep()
	phase(phaseSweep)
	recycleCursor, freeCursor = 0, 0
	gcNumGC++
	rcAfterSweep()

	if gcVerify {
		rcVerifyUnlogged() // before any lazy sweep below hides what it looks for

		// verifyHeap looks at swept blocks. After a count-only collection most are
		// not, so every fourth one sweeps them all first (rcSweepForVerify); the
		// others stay lazy, which lets the count verifier (rcVerify, which needs no
		// sweep) and the stress tests run lazy sweeping and lazy decrements for real.
		if !rcByCounts || rcSweepForVerify() {
			if rcByCounts {
				sweepAllStale()
			}
			verifyHeap()
		}
	}
	if gcStats {
		print("gc: n=", gcNumGC, " full=", !rcByCounts, " why=", rcWhy, " live=", uint(liveBytes), " objects=", uint(liveObjects),
			" free=", uint(freeBytes), " heap=", uint(heapBlocks<<blockShift), " cause=", gcCauseNames[gcCause], " lazy=", rcLazy, "\n")
	}
	if gcBarrier {
		barrierEpochEnd()
	}
	phase(phaseEpochEnd)
	fragSample()
	gcResumeWorld()
	phaseEnd()
	fragPrint()
	parPrint()
	gcCause = causeCall
	return freeBytes
}

// finishThread runs for every thread while the world is stopped.
//
// The thread may have been stopped between bumping its pointer and setting the
// object's start bit. Such an object is invisible to the collector, so its
// memory must not be handed out again: the whole current hole is therefore
// marked as in use (it is released at the next collection if the thread has
// moved on). The thread's search position in its block is dropped, because the
// block's remaining lines are free for everybody after this collection.
func finishThread(a *task.GCAlloc) {
	gcMallocs += a.Mallocs
	gcTotalAlloc += a.RawBytes
	a.Mallocs, a.RawBytes, a.Bytes = 0, 0, 0
	a.Active = false
	if a.Limit > a.HoleStart && isOnHeap(a.HoleStart) {
		rcCheckHoleYoung((a.HoleStart - heapBase) >> blockShift)
		for l := (a.HoleStart - heapBase) >> lineShift; l < (a.Limit-heapBase)>>lineShift; l++ {
			*(*uint8)(unsafe.Add(lineMarks, l)) = 1
		}
	}
}

// sweep reclaims unmarked objects and recomputes block states from the marks.
func sweep() (freeBytes uintptr) {
	// A count-only collection keeps the statistics the RC epoch maintained and
	// leaves most blocks to the allocator (rcSweepBlock); a full one recomputes
	// them from the sweep.
	savedBytes, savedObjects := liveBytes, liveObjects
	liveBytes, liveObjects = 0, 0
	lastGranule := heapBlocks*granulesPerBlock - 1
	for b := uintptr(0); b < heapBlocks; b++ {
		switch blockStateOf(b) {
		case blockFree:
			freeBytes += blockSize
		case blockLargeTail:
			// handled together with its head
		case blockLargeHead:
			s := b * granulesPerBlock
			e, _ := bmNext(endBits, s, lastGranule)
			n := uintptr(1)
			for b+n < heapBlocks && blockStateOf(b+n) == blockLargeTail {
				n++
			}
			if sweepLive(s) {
				bmClear(markBits, s)
				liveBytes += uint64(e-s+1) << granuleShift
				liveObjects++
				if gcBarrier {
					barrierObjectLive(s, e)
				}
			} else {
				if gcBarrier {
					barrierObjectDead(s, e)
				}
				bmClear(startBits, s)
				bmClear(endBits, e)
				bmClear(noscanBits, s)
				for i := uintptr(0); i < n; i++ {
					setBlockState(b+i, blockFree)
				}
				freeBytes += n << blockShift
			}
		default:
			if rcByCounts {
				freeBytes += rcSweepBlock(b)
			} else {
				freeBytes += rcFullSweepBlock(b)
			}
		}
	}
	if rcByCounts {
		if gcVerify {
			// Debug builds traced as well. The marks of the blocks that were not swept
			// would make the next trace skip their objects as already visited.
			memzero(markBits, (heapBlocks*granulesPerBlock+63)/64*8)
		}
		// Count-only: the statistics come from the RC epoch, free space is an
		// estimate (the heap less the live bytes; line fragmentation is ignored).
		liveBytes, liveObjects = savedBytes, savedObjects
		freeBytes = freeEstimate()
	}
	return freeBytes
}

// freeEstimate is the free space as a collection that frees by counts sees it: the
// heap less the live bytes (line fragmentation is ignored).
func freeEstimate() uintptr {
	if total := uint64(heapBlocks) << blockShift; total > liveBytes {
		return uintptr(total - liveBytes)
	}
	return 0
}

// sweepBlock handles a block of small and medium objects. It returns the
// number of free bytes in the block.
func sweepBlock(b uintptr) uintptr {
	lo := b * granulesPerBlock
	hi := lo + granulesPerBlock - 1
	g := lo
	for g <= hi {
		s, ok := bmNext(startBits, g, hi)
		if !ok {
			break
		}
		e, ok := bmNext(endBits, s, hi)
		if !ok {
			runtimeFatal("gc: object without end bit")
		}
		if sweepLive(s) {
			bmClear(markBits, s)
			liveBytes += uint64(e-s+1) << granuleShift
			liveObjects++
			if gcBarrier {
				barrierObjectLive(s, e)
			}
			first := (s - lo) >> (lineShift - granuleShift)
			last := (e - lo) >> (lineShift - granuleShift)
			for l := first; l <= last; l++ {
				*(*uint8)(unsafe.Add(lineMarks, b*linesPerBlock+l)) = 1
			}
		} else {
			if gcBarrier {
				barrierObjectDead(s, e)
			}
			bmClear(startBits, s)
			bmClear(endBits, e)
			bmClear(noscanBits, s)
		}
		g = e + 1
	}

	used := uintptr(0)
	for l := uintptr(0); l < linesPerBlock; l++ {
		if lineMark(b, l) != 0 {
			used++
		}
	}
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

// ---------------------------------------------------------------------------
// Heap verifier (build with -tags=gcverify). It fails loudly on any violation.

// verifyMarked runs after marking: every pointer found in a marked, scannable
// object must refer to a marked (or pinned) object. This catches lost marks.
func verifyMarked() {
	for b := uintptr(0); b < heapBlocks; b++ {
		st := blockStateOf(b)
		if st == blockFree || st == blockLargeTail {
			continue
		}
		g := b * granulesPerBlock
		hi := g + granulesPerBlock - 1
		if st == blockLargeHead {
			hi = g
		}
		for {
			s, ok := bmNext(startBits, g, hi)
			if !ok {
				break
			}
			g = s + 1
			if !bmGet(markBits, s) || bmGet(noscanBits, s) {
				continue
			}
			e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
			for a := heapBase + s<<granuleShift; a < heapBase+(e+1)<<granuleShift; a += unsafe.Sizeof(a) {
				if gcRC && !rcPointerWord(s, (a-(heapBase+s<<granuleShift))/unsafe.Sizeof(a)) {
					continue // the trace skips integer words under reference counting
				}
				t, ok := findObject(*(*uintptr)(unsafe.Pointer(a)))
				if ok && !bmGet(markBits, t) && !bmGet(pinBits, t) {
					println("gc verify: marked object at", heapBase+s<<granuleShift, "points to unmarked object at", heapBase+t<<granuleShift, "via slot", a)
					runtimeFatal("gc verify: lost mark")
				}
			}
		}
	}
}

// verifyHeap runs after the sweep and checks the side metadata invariants.
func verifyHeap() {
	lastGranule := heapBlocks*granulesPerBlock - 1
	for b := uintptr(0); b < heapBlocks; b++ {
		st := blockStateOf(b)
		lo := b * granulesPerBlock
		hi := lo + granulesPerBlock - 1
		if st == blockInUse {
			runtimeFatal("gc verify: block still in use after sweep")
		}
		if st == blockFree || st == blockLargeTail {
			if _, found := bmNext(startBits, lo, hi); found {
				runtimeFatal("gc verify: object start in a free or tail block")
			}
			continue
		}
		if st == blockLargeHead {
			if !bmGet(startBits, lo) {
				runtimeFatal("gc verify: large block without object")
			}
			continue
		}
		g := lo
		for {
			s, ok := bmNext(startBits, g, hi)
			if !ok {
				break
			}
			e, ok := bmNext(endBits, s, hi)
			if !ok {
				runtimeFatal("gc verify: object without end bit")
			}
			if bmGet(markBits, s) {
				runtimeFatal("gc verify: mark bit left set after sweep")
			}
			rcVerifySwept(s)
			for l := (s - lo) >> (lineShift - granuleShift); l <= (e-lo)>>(lineShift-granuleShift); l++ {
				if lineMark(b, l) == 0 {
					runtimeFatal("gc verify: live object in a free line")
				}
			}
			g = e + 1
			if g > hi {
				break
			}
		}
	}
	_ = lastGranule
}

// ---------------------------------------------------------------------------
// Statistics.

// ReadMemStats populates m with memory statistics.
func ReadMemStats(m *MemStats) {
	gcLock.Lock()
	heapBytes := uint64(heapBlocks << blockShift)
	m.Sys = uint64(heapEnd - heapStart)
	m.HeapSys = heapBytes
	m.GCSys = m.Sys - heapBytes
	m.HeapReleased = 0
	threadMallocs, threadRaw, threadBytes = 0, 0, 0
	task.ForEachGCAlloc(sumThread)
	inUse := liveBytes + sinceBytes + threadBytes
	m.HeapInuse = inUse
	m.HeapAlloc = inUse
	m.Alloc = inUse
	if inUse < heapBytes {
		m.HeapIdle = heapBytes - inUse
	} else {
		m.HeapIdle = 0
	}
	m.HeapObjects = liveObjects + sinceObjects + threadMallocs
	m.Mallocs = gcMallocs + threadMallocs
	m.Frees = m.Mallocs - m.HeapObjects
	m.TotalAlloc = gcTotalAlloc + threadRaw
	m.NumGC = gcNumGC
	gcLock.Unlock()
}

var threadMallocs, threadRaw, threadBytes uint64

// sumThread adds the not yet folded statistics of one thread (ReadMemStats).
func sumThread(a *task.GCAlloc) {
	threadMallocs += a.Mallocs
	threadRaw += a.RawBytes
	threadBytes += a.Bytes
}

func mallocs() uint64 {
	var m MemStats
	ReadMemStats(&m)
	return m.Mallocs
}
