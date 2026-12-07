//go:build gc.immix

package runtime

// Immix heap, rung L0 of the TinyGo-LXR project (-gc=immix).
//
// Design and rationale: docs/design/L0-immix-heap.md in the project repository. In short:
//
//   - One large address-space reservation, committed in 4 MiB steps, cut into 32 KiB blocks of 128
//     lines of 256 bytes. Objects up to 16 KiB live in blocks, larger ones in runs of whole blocks.
//   - Every object has a header: 8 bytes (the layout word) when the allocation is exactly one
//     element, 16 bytes (layout and size) otherwise. Side tables, indexed by address arithmetic,
//     hold the block table, an object-start map (2 bits per 16-byte granule), mark bits, and line
//     marks.
//   - Each thread bump-allocates without locking inside a "hole" (a run of free lines) handed out
//     under gcLock. Objects larger than one line use a separate overflow block, so they do not eat
//     the small holes.
//   - Collection is stop-the-world and does not move objects: conservative roots resolve (possibly
//     interior) pointers through the start map, objects are scanned precisely from their layout, and
//     the sweep turns unmarked blocks into free runs and runs of unmarked lines into holes.
//   - A thread's current hole is never reclaimed while the thread may still bump into it, because the
//     collector can stop a thread at any instruction: the hole is pinned (its lines count as live).

import (
	"internal/gclayout"
	"internal/task"
	"unsafe"
)

// The heap is reserved by this collector itself, not by runtime_unix.go (which reserves a fixed 1 GB).
const needsStaticHeap = false

const (
	immixBlockShift    = 15
	immixBlockSize     = 1 << immixBlockShift // 32 KiB
	immixLineShift     = 8
	immixLineSize      = 1 << immixLineShift // 256 B
	immixLinesPerBlock = immixBlockSize / immixLineSize
	immixGranuleShift  = 4
	immixGranule       = 1 << immixGranuleShift // allocation granule, 16 B
	immixMaxSmall      = immixBlockSize / 2     // above this, objects go to whole blocks
	immixCommitBlocks  = 128                    // heap commit step: 4 MiB
	immixRegionStep    = 1 << 20                // commit step for metadata regions
	immixMinReserve    = 256 << 20              // give up below this much address space
	immixMinTrigger    = 4 << 20                // first collection after 4 MiB of allocation
	immixHolesPerBlock = immixLinesPerBlock / 2 // most holes a block can have
)

// Linux constants not provided by os_linux.go.
const (
	immixProtNone     = 0
	immixMapNoReserve = 0x4000
)

// Block states in the block table.
const (
	immixBlockFree    = 0 // free; the first block of a run also holds the run length and link
	immixBlockImmix   = 1 // holds small and medium objects
	immixBlockLosHead = 2 // first block of a large object; aux = number of blocks
	immixBlockLosTail = 3 // later block of a large object; aux = distance back to the head
)

// Object kinds: the value in the start map (2 bits) and the tag in the low bits of a mark stack entry.
const (
	immixKindHdr8  = 1 // small object with an 8-byte header (exactly one element)
	immixKindHdr16 = 2 // small object with a 16-byte header
	immixKindLarge = 3 // large object (mark stack tag only; found through the block table)
)

// One entry of the block table (12 bytes per 32 KiB block).
type immixBlock struct {
	state uint8
	_     [3]uint8
	aux   uint32
	next  uint32 // free run head: index of the next run head plus one, 0 for none
}

// Per-thread allocation state. Lives outside the garbage-collected heap.
type immixThread struct {
	log lxrThreadLog // -gc=lxr -gc-barrier=full only, empty otherwise; first, so that it adds no padding

	cursor, limit, holeStart      uintptr // small objects: [holeStart, limit) is the hole, cursor the next free byte
	ovfCursor, ovfLimit, ovfStart uintptr // medium objects: the same for the overflow block
	bytes, count                  uint64  // objects allocated by this thread (for MemStats)
	next                          *immixThread
	poolNext                      *immixThread
	pooled                        bool
	// threads: the no-stop words of this state's thread (immixEnter), with the state padded and aligned to
	// whole cache lines so that no other thread writes them (or the cursors)
	noStop, stopPending uint32
	_                   [immixThreadPad]byte
}

// immixRegion is address space that is reserved without access rights and made read/write on demand.
// Used for all collector metadata, which must not live in the collected heap.
type immixRegion struct {
	base, committed, reserved uintptr
}

//export mprotect
func mprotect(addr unsafe.Pointer, length uintptr, prot int32) int32

//export munmap
func munmap(addr unsafe.Pointer, length uintptr) int32

var (
	gcLock task.PMutex

	// Addresses are uintptr on purpose: they are not heap pointers.
	immixBase          uintptr // start of the heap, block aligned
	immixReserveBlocks uintptr // blocks of address space reserved
	immixCommitted     uintptr // blocks usable (heap and per-block tables committed)
	immixTop           uintptr // first block never handed out

	immixTable, immixStarts, immixMarks, immixLines immixRegion
	immixStack, immixHoles, immixThreadMem          immixRegion

	immixFreeRuns  uintptr // block index plus one of the first free run, 0 for none
	immixHoleHead  uintptr // hole queue: indices of the next hole to hand out and of the end
	immixHoleTail  uintptr
	immixStackTop  uintptr // bytes in use in the mark stack
	immixThreadTop uintptr // bytes in use in immixThreadMem

	immixRegistry *immixThread // every thread state ever created (live or pooled)
	immixPool     *immixThread // pooled (retired) thread states for reuse

	// Pacing and statistics, guarded by gcLock.
	immixAllocSince   uintptr // bytes of holes, blocks and large objects handed out since the last collection
	immixTrigger      uintptr
	immixLiveBytes    uint64
	immixLiveObjects  uint64
	immixMallocsAtGC  uint64
	immixRetiredBytes uint64
	immixRetiredCount uint64
	gcNumGC           uint32
)

func immixRoundUp(x, align uintptr) uintptr { return (x + align - 1) &^ (align - 1) }

// ---- address space ------------------------------------------------------------------------------

func immixMap(size uintptr) uintptr {
	p := mmap(nil, size, immixProtNone, flag_MAP_PRIVATE|flag_MAP_ANONYMOUS|immixMapNoReserve, -1, 0)
	if p == unsafe.Pointer(^uintptr(0)) {
		return 0
	}
	return uintptr(p)
}

// ensure makes the first n bytes of the region readable and writable.
func (r *immixRegion) ensure(n uintptr) {
	if n <= r.committed {
		return
	}
	if n > r.reserved {
		runtimeFatal("gc: metadata region exhausted")
	}
	c := immixRoundUp(n, immixRegionStep)
	if c > r.reserved {
		c = r.reserved
	}
	if mprotect(unsafe.Pointer(r.base+r.committed), c-r.committed, flag_PROT_READ|flag_PROT_WRITE) != 0 {
		runtimeFatal("out of memory")
	}
	r.committed = c
}

// immixTryReserve reserves the heap of the given size and every metadata region sized for it,
// all or nothing.
func immixTryReserve(heap uintptr) bool {
	blocks := heap >> immixBlockShift
	var sizes, bases [8]uintptr
	sizes[0] = heap + immixBlockSize                // heap, with room to align
	sizes[1] = blocks * unsafe.Sizeof(immixBlock{}) // block table
	sizes[2] = heap >> (immixGranuleShift + 2)      // start map: 2 bits per granule
	sizes[3] = heap >> (immixGranuleShift + 3)      // mark bits: 1 bit per granule
	sizes[4] = heap >> immixLineShift               // line marks: 1 byte per line
	sizes[5] = heap >> 3                            // mark stack
	sizes[6] = blocks * immixHolesPerBlock * 8      // hole queue
	sizes[7] = 64 << 20                             // thread states
	for i := range sizes {
		sizes[i] = immixRoundUp(sizes[i], 4096)
		bases[i] = immixMap(sizes[i])
		if bases[i] == 0 {
			for j := 0; j < i; j++ {
				munmap(unsafe.Pointer(bases[j]), sizes[j])
			}
			return false
		}
	}
	if !lxrReserveMeta(heap) {
		for i := range sizes {
			munmap(unsafe.Pointer(bases[i]), sizes[i])
		}
		return false
	}
	immixBase = immixRoundUp(bases[0], immixBlockSize)
	immixReserveBlocks = heap >> immixBlockShift
	immixTable = immixRegion{base: bases[1], reserved: sizes[1]}
	immixStarts = immixRegion{base: bases[2], reserved: sizes[2]}
	immixMarks = immixRegion{base: bases[3], reserved: sizes[3]}
	immixLines = immixRegion{base: bases[4], reserved: sizes[4]}
	immixStack = immixRegion{base: bases[5], reserved: sizes[5]}
	immixHoles = immixRegion{base: bases[6], reserved: sizes[6]}
	immixThreadMem = immixRegion{base: bases[7], reserved: sizes[7]}
	return true
}

func initHeap() {
	shift := uint(38) // 256 GiB of address space; a variable so that 32-bit builds still compile
	heap := uintptr(1) << shift
	for !immixTryReserve(heap) {
		heap /= 2
		if heap < immixMinReserve {
			runtimeFatal("cannot reserve heap")
		}
	}
	immixConfigure() // heap limit and pacing from the environment (gc_immix_env.go)
	immixRegisterBoot()
}

// immixGrowTo commits heap and per-block tables up to at least the given number of blocks.
func immixGrowTo(blocks uintptr) {
	if blocks <= immixCommitted {
		return
	}
	n := immixRoundUp(blocks, immixCommitBlocks)
	if n > immixMaxBlocks { // the heap limit, at most the reservation
		n = immixMaxBlocks
		if blocks > n {
			runtimeFatal("out of memory")
		}
	}
	old := immixCommitted
	if mprotect(unsafe.Pointer(immixBase+old<<immixBlockShift), (n-old)<<immixBlockShift, flag_PROT_READ|flag_PROT_WRITE) != 0 {
		runtimeFatal("out of memory")
	}
	immixTable.ensure(n * unsafe.Sizeof(immixBlock{}))
	immixStarts.ensure(n << (immixBlockShift - immixGranuleShift - 2))
	immixMarks.ensure(n << (immixBlockShift - immixGranuleShift - 3))
	immixLines.ensure(n * immixLinesPerBlock)
	lxrCommitMeta(n)
	immixCommitted = n
}

func immixEntry(b uintptr) *immixBlock {
	return (*immixBlock)(unsafe.Pointer(immixTable.base + b*unsafe.Sizeof(immixBlock{})))
}

func immixBlockAddr(b uintptr) uintptr { return immixBase + b<<immixBlockShift }

// ---- object layout and the start map --------------------------------------------------------------

// immixElemSize returns the size in bytes of one element of the given layout, 0 if unknown.
func immixElemSize(lay uintptr) uintptr {
	if lay&1 != 0 {
		// Inline layout: the size, in words, is stored in the value itself.
		return ((lay >> 1) & (1<<sizeFieldBits - 1)) * unsafe.Sizeof(uintptr(0))
	}
	if lay == uintptr(gclayout.Conservative) || lay == 0 {
		return 0
	}
	// The layout is a global: the first word is the element size in words.
	return *(*uintptr)(unsafe.Pointer(lay)) * unsafe.Sizeof(uintptr(0))
}

func immixSetStart(g, kind uintptr) {
	p := (*uint8)(unsafe.Pointer(immixStarts.base + g>>2))
	*p |= uint8(kind << ((g & 3) * 2))
}

// immixObjTotal returns the extent in bytes of a small object (header, payload and padding).
func immixObjTotal(obj, kind uintptr) uintptr {
	var t uintptr
	if kind == immixKindHdr8 {
		t = immixRoundUp(8+immixElemSize(*(*uintptr)(unsafe.Pointer(obj))), immixGranule)
	} else {
		t = immixRoundUp(16+*(*uintptr)(unsafe.Pointer(obj + 8)), immixGranule)
	}
	// A damaged header must never make an object reach past its block.
	if limit := immixBlockSize - (obj-immixBase)&(immixBlockSize-1); t > limit {
		t = limit
	}
	return t
}

// ---- thread-local allocation ----------------------------------------------------------------------

// immixInit writes the header and start bit of a freshly carved small object.
func immixInit(th *immixThread, p, total, hdr, lay, size uintptr) unsafe.Pointer {
	*(*uintptr)(unsafe.Pointer(p)) = lay
	kind := uintptr(immixKindHdr8)
	if hdr == 16 {
		*(*uintptr)(unsafe.Pointer(p + 8)) = size
		kind = immixKindHdr16
	}
	immixSetStart((p-immixBase)>>immixGranuleShift, kind)
	th.bytes += uint64(total)
	th.count++
	return unsafe.Pointer(p + hdr)
}

// alloc returns zeroed memory for an object of the given size and layout.
func alloc(size uintptr, layout unsafe.Pointer) unsafe.Pointer {
	if size == 0 {
		return alloc_zero(size, layout)
	}
	if immixStress {
		immixStressTick()
	}
	lay := uintptr(layout)
	if lay == 0 {
		lay = uintptr(gclayout.Conservative)
	}
	hdr := uintptr(16)
	if elem := immixElemSize(lay); elem != 0 && elem == size {
		hdr = 8 // exactly one element: the layout alone describes the object
	}
	total := (size + hdr + immixGranule - 1) &^ (immixGranule - 1)
	if total < size {
		runtimeFatal("out of memory")
	}
	th := immixLocal()
	// On threads, from reading the cursor to a finished object no collection may stop this thread
	// (design L2-rc-threads s2): it would take the hole back while the object is half made. A refill
	// returns inside the section, which it entered before it let go of gcLock.
	if total <= immixLineSize {
		immixEnter(th)
		p := th.cursor
		if p+total <= th.limit {
			th.cursor = p + total
			obj := immixInit(th, p, total, hdr, lay, size)
			immixLeave(th)
			return obj
		}
		immixLeave(th)
		immixRefillSmall(th)
		p = th.cursor
		th.cursor = p + total
		obj := immixInit(th, p, total, hdr, lay, size)
		immixLeave(th)
		immixFinalizerWake()
		return obj
	}
	if total <= immixMaxSmall {
		// Not tried here: the Immix paper (p. 4) lets a medium object use the current hole first.
		// Measured on these workloads it made tight heaps worse (T-059 evidence): mixing medium and small
		// objects in holes breaks the whole-block reclamation that medium-only blocks give.
		immixEnter(th)
		p := th.ovfCursor
		if p+total <= th.ovfLimit {
			th.ovfCursor = p + total
			obj := immixInit(th, p, total, hdr, lay, size)
			immixLeave(th)
			return obj
		}
		immixLeave(th)
		immixRefillOverflow(th, total)
		p = th.ovfCursor
		th.ovfCursor = p + total
		obj := immixInit(th, p, total, hdr, lay, size)
		immixLeave(th)
		immixFinalizerWake()
		return obj
	}
	return immixAllocLarge(th, total, lay, size)
}

// immixClearRange prepares recycled memory for allocation: first the start bits (so that no stale
// object is visible), then the memory itself. Both ranges are line aligned.
func immixClearRange(start, end uintptr) {
	lxrClearLines(start, end) // whatever the previous tenants logged or counted is gone
	memzero(unsafe.Pointer(immixStarts.base+(start-immixBase)>>(immixGranuleShift+2)), (end-start)>>(immixGranuleShift+2))
	memzero(unsafe.Pointer(start), end-start)
}

// immixRefillSmall gives the thread a new hole. The hole is recorded in the thread state before
// gcLock is released, so a collection starting meanwhile pins it.
func immixRefillSmall(th *immixThread) {
	gcLock.Lock()
	collected := immixMaybeCollect(0)
	lxrSlice()
	var start, end uintptr
	dirty := true
	for {
		if immixHoleHead != immixHoleTail {
			h := *(*uint64)(unsafe.Pointer(immixHoles.base + immixHoleHead*8))
			immixHoleHead++
			blk := uintptr(h >> 16)
			start = immixBlockAddr(blk) + (uintptr(h>>8)&0xff)<<immixLineShift
			end = start + (uintptr(h)&0xff)<<immixLineShift
			break
		}
		if blk, d, ok := immixTakeBlocks(1); ok {
			e := immixEntry(blk)
			e.state, e.aux, e.next = immixBlockImmix, 0, 0
			start = immixBlockAddr(blk)
			end = start + immixBlockSize
			dirty = d
			break
		}
		collected = immixHeapFull(collected) // look for holes and blocks again after the collection
	}
	immixAllocSince += end - start
	th.cursor, th.limit, th.holeStart = start, end, start
	immixEnter(th) // left by the caller, after the object is made
	gcLock.Unlock()
	if dirty {
		immixClearRange(start, end)
	}
	lxrHandOut(start, end)
}

// immixTakeHoleFit removes from the hole queue the first hole of at least n lines and returns its
// bounds. It looks at the whole queue: it only runs when the heap is full and no free block is left,
// where finding a fitting hole matters more than the cost of the search (a bounded search gave false
// out-of-memory results in review). Called with gcLock held.
func immixTakeHoleFit(n uintptr) (start, end uintptr, ok bool) {
	limit := immixHoleTail
	for i := immixHoleHead; i < limit; i++ {
		h := *(*uint64)(unsafe.Pointer(immixHoles.base + i*8))
		if uintptr(h)&0xff < n {
			continue
		}
		// Swap the head entry into the slot and drop the head: the queue is not ordered.
		head := (*uint64)(unsafe.Pointer(immixHoles.base + immixHoleHead*8))
		*(*uint64)(unsafe.Pointer(immixHoles.base + i*8)) = *head
		immixHoleHead++
		start = immixBlockAddr(uintptr(h>>16)) + (uintptr(h>>8)&0xff)<<immixLineShift
		return start, start + (uintptr(h)&0xff)<<immixLineShift, true
	}
	return 0, 0, false
}

// immixRefillOverflow gives the thread room for a medium object of the given total size: a whole
// free block, or, when none is left under the heap limit, a hole that fits (a last resort: the paper
// takes blocks only, because searching holes wastes them; here it only runs where the alternative
// is stopping with out of memory).
func immixRefillOverflow(th *immixThread, total uintptr) {
	gcLock.Lock()
	collected := immixMaybeCollect(0)
	lxrSlice()
	blk, dirty, ok := immixTakeBlocks(1)
	for !ok {
		if start, end, found := immixTakeHoleFit((total + immixLineSize - 1) >> immixLineShift); found {
			immixAllocSince += end - start
			th.ovfCursor, th.ovfLimit, th.ovfStart = start, end, start
			immixEnter(th) // left by the caller, after the object is made
			gcLock.Unlock()
			immixClearRange(start, end)
			lxrHandOut(start, end)
			return
		}
		collected = immixHeapFull(collected)
		blk, dirty, ok = immixTakeBlocks(1)
	}
	e := immixEntry(blk)
	e.state, e.aux, e.next = immixBlockImmix, 0, 0
	start := immixBlockAddr(blk)
	end := start + immixBlockSize
	immixAllocSince += immixBlockSize
	th.ovfCursor, th.ovfLimit, th.ovfStart = start, end, start
	immixEnter(th) // left by the caller, after the object is made
	gcLock.Unlock()
	if dirty {
		immixClearRange(start, end)
	}
	lxrHandOut(start, end)
}

// immixHeapFull is called with gcLock held when there is no free block left under the heap limit.
// If no collection has run during this allocation yet it runs one, which may free blocks; if one
// already has, the program needs more memory than the limit allows and stops. It returns true, the new
// value of the caller's "collected" flag.
func immixHeapFull(collected bool) bool {
	if collected {
		immixReportOOM()
		runtimeFatal("out of memory")
	}
	lxrRequestTrace() // a full heap: reference counting alone may not be enough
	immixCollect()
	return true
}

// immixTakeBlocks returns n contiguous free blocks, first fit from the free runs, else new blocks
// from the top of the heap. dirty reports whether the memory may be non-zero. ok is false when the
// heap limit leaves no room: the caller then collects (immixHeapFull) and tries again.
// Called with gcLock held.
func immixTakeBlocks(n uintptr) (blk uintptr, dirty, ok bool) {
	var prev uintptr
	havePrev := false
	for r := immixFreeRuns; r != 0; {
		b := r - 1
		e := immixEntry(b)
		if uintptr(e.aux) >= n {
			rest := uintptr(e.aux) - n
			next := uintptr(e.next)
			if rest > 0 {
				ne := immixEntry(b + n)
				ne.state, ne.aux, ne.next = immixBlockFree, uint32(rest), uint32(next)
				next = b + n + 1
			}
			if havePrev {
				immixEntry(prev).next = uint32(next)
			} else {
				immixFreeRuns = next
			}
			return b, true, true
		}
		prev, havePrev = b, true
		r = uintptr(e.next)
	}
	if immixTop+n > immixMaxBlocks {
		return 0, false, false
	}
	immixGrowTo(immixTop + n)
	b := immixTop
	immixTop += n
	return b, false, true
}

// immixAllocLarge allocates an object in a run of whole blocks.
func immixAllocLarge(th *immixThread, total, lay, size uintptr) unsafe.Pointer {
	n := immixRoundUp(total, immixBlockSize) >> immixBlockShift
	gcLock.Lock()
	collected := immixMaybeCollect(n << immixBlockShift)
	lxrSlice()
	blk, dirty, ok := immixTakeBlocks(n)
	for !ok { // under a heap limit the free runs may be too short even after a collection (no moving)
		collected = immixHeapFull(collected)
		blk, dirty, ok = immixTakeBlocks(n)
	}
	immixAllocSince += n << immixBlockShift
	head := immixEntry(blk)
	head.state, head.aux, head.next = immixBlockLosHead, uint32(n), 0
	for i := uintptr(1); i < n; i++ {
		t := immixEntry(blk + i)
		t.state, t.aux, t.next = immixBlockLosTail, uint32(i), 0
	}
	addr := immixBlockAddr(blk)
	// Until the object is initialised the collector must see an empty header, not stale data.
	*(*uintptr)(unsafe.Pointer(addr)) = 0
	*(*uintptr)(unsafe.Pointer(addr + 8)) = 0
	immixEnter(th) // no collection until the object is made (design L2-rc-threads, review finding 2)
	gcLock.Unlock()
	if dirty {
		lxrClearLines(addr, addr+n<<immixBlockShift)
		memzero(unsafe.Pointer(addr+16), size)
	}
	lxrHandOut(addr, addr+n<<immixBlockShift)
	*(*uintptr)(unsafe.Pointer(addr + 8)) = size
	*(*uintptr)(unsafe.Pointer(addr)) = lay // written last: from here on the collector scans the object
	th.bytes += uint64(total)
	th.count++
	immixLeave(th)
	immixFinalizerWake()
	return unsafe.Pointer(addr + 16)
}

func allocManual(size uintptr) unsafe.Pointer {
	runtimeFatal("immix: manual allocation is not supported")
	return nil
}

// free does nothing: memory is reclaimed by the collector.
func free(ptr unsafe.Pointer) {}

func freeTaskStack(addr uintptr) {}

// setHeapEnd is called by growHeap in runtime_unix.go, which this collector never uses.
func setHeapEnd(newHeapEnd uintptr) {}

// ---- collection ---------------------------------------------------------------------------------

// immixMaybeCollect starts a collection when enough has been allocated, and reports whether it did.
// Called with gcLock held.
func immixMaybeCollect(extra uintptr) bool {
	if immixAllocSince+extra >= immixTrigger || lxrLogsDue() {
		immixCollect()
		// Under reference counting a paced pause may leave cyclic garbage: it does not count as the
		// collection after which a full heap means out of memory (immixHeapFull then traces).
		return !lxrRCMode
	}
	return false
}

// GC runs a garbage collection cycle.
func GC() {
	gcLock.Lock()
	lxrRequestTrace()
	immixCollect()
	gcLock.Unlock()
	immixFinalizerWake()
}

// immixCollect runs a stop-the-world, non-moving collection. Called with gcLock held.
func immixCollect() {
	if lxrRCMode {
		if pinStudyOn {
			pinStudyCapture() // the pinning study (T-064): where the program's stack ends
		}
		lxrPause() // reference counting instead of tracing (gc_lxr_rc.go)
		return
	}
	start := gcStatsNow()

	// Forget last cycle's marks. Allocation does not look at them: holes come from the queue.
	memzero(unsafe.Pointer(immixMarks.base), immixTop<<(immixBlockShift-immixGranuleShift-3))
	memzero(unsafe.Pointer(immixLines.base), immixTop*immixLinesPerBlock)
	immixStackTop = 0
	immixLiveBytes, immixLiveObjects = 0, 0

	gcMarkReachable() // stops the other threads and marks everything the roots reach
	lxrFlushLogs()
	immixAfterFlush()
	immixPinThreadRegions()
	immixDrain()
	immixScanFinalizers() // before the sweep: keeps objects whose finalizer is due (T-058)
	immixVerify()
	immixSweep()
	gcResumeWorld()

	end := gcStatsNow()
	gcStatsRecord(start, end, end) // pause = world stopped for mark and sweep
	gcNumGC++
	immixAllocSince = 0
	immixTrigger = immixNextTrigger()
	immixMallocsAtGC = immixTotalMallocs()
}

// immixPinThreadRegions marks the lines of every thread's current hole and overflow block as live.
// A thread can be stopped anywhere, even between taking space from its hole and initialising the
// object there, so the collector must not hand any of that space to someone else.
func immixPinThreadRegions() {
	for th := immixRegistry; th != nil; th = th.next {
		if th.limit != 0 {
			immixMarkLineRange(th.holeStart, th.limit)
		}
		if th.ovfLimit != 0 {
			immixMarkLineRange(th.ovfStart, th.ovfLimit)
		}
	}
}

// immixMarkLineRange marks the lines in [start, end); both are line aligned.
func immixMarkLineRange(start, end uintptr) {
	for l := (start - immixBase) >> immixLineShift; l < (end-immixBase)>>immixLineShift; l++ {
		*(*uint8)(unsafe.Pointer(immixLines.base + l)) = 1
	}
}

func immixPush(v uintptr) {
	if immixStackTop+8 > immixStack.committed {
		immixStack.ensure(immixStackTop + 8)
	}
	*(*uintptr)(unsafe.Pointer(immixStack.base + immixStackTop)) = v
	immixStackTop += 8
}

// immixFindSmall finds the small object containing the address at byte offset off inside block blk,
// looking backwards through the start map. It returns 0 if the address is not inside an object.
func immixFindSmall(addr, off, blk uintptr) (obj, kind uintptr) {
	g := off >> immixGranuleShift
	first := blk << (immixBlockShift - immixGranuleShift)
	for {
		bi := g >> 2
		by := *(*uint8)(unsafe.Pointer(immixStarts.base + bi))
		if by == 0 {
			// Four empty granules: skip to the last granule of the previous byte.
			if bi<<2 <= first {
				return 0, 0
			}
			g = bi<<2 - 1
			continue
		}
		if v := uintptr(by>>((g&3)*2)) & 3; v != 0 {
			obj = immixBase + g<<immixGranuleShift
			if addr >= obj+immixObjTotal(obj, v) {
				return 0, 0 // past the end of the nearest object before it
			}
			return obj, v
		}
		if g == first {
			return 0, 0
		}
		g--
	}
}

// immixResolve returns the header address and kind of the object containing addr, or 0 if the
// address is not inside an object.
func immixResolve(addr uintptr) (obj, kind uintptr) {
	off := addr - immixBase
	if off >= immixTop<<immixBlockShift {
		return 0, 0 // not in the heap (this also catches addresses below it)
	}
	blk := off >> immixBlockShift
	e := immixEntry(blk)
	switch e.state {
	case immixBlockImmix:
		return immixFindSmall(addr, off, blk)
	case immixBlockLosHead:
		return immixBlockAddr(blk), immixKindLarge
	case immixBlockLosTail:
		return immixBlockAddr(blk - uintptr(e.aux)), immixKindLarge
	}
	return 0, 0
}

// immixMarkAddr marks the object containing addr, if there is one.
func immixMarkAddr(addr uintptr) {
	if lxrRCMode && lxrPhase != lxrPhaseOff {
		lxrVisit(0, addr) // a word of a conservatively scanned range
		return
	}
	if obj, kind := immixResolve(addr); obj != 0 {
		immixMark(obj, kind)
	}
}

// immixMark marks an object and queues it for scanning if it can contain pointers.
func immixMark(obj, kind uintptr) {
	g := (obj - immixBase) >> immixGranuleShift
	w := (*uint64)(unsafe.Pointer(immixMarks.base + (g>>6)<<3))
	m := uint64(1) << (g & 63)
	if *w&m != 0 {
		return
	}
	*w |= m
	lay := *(*uintptr)(unsafe.Pointer(obj))
	if kind == immixKindLarge {
		immixLiveBytes += uint64(immixEntry((obj-immixBase)>>immixBlockShift).aux) << immixBlockShift
	} else {
		total := immixObjTotal(obj, kind)
		immixMarkObjectLines(obj, total)
		immixLiveBytes += uint64(total)
	}
	immixLiveObjects++
	if lay == 0 || gcLayout(lay).pointerFree() {
		return // not yet initialised, or nothing to scan
	}
	immixPush(obj | kind)
}

func immixMarkObjectLines(obj, total uintptr) {
	for l := (obj - immixBase) >> immixLineShift; l <= (obj+total-1-immixBase)>>immixLineShift; l++ {
		*(*uint8)(unsafe.Pointer(immixLines.base + l)) = 1
	}
}

// immixDrain scans queued objects until none are left.
func immixDrain() {
	for immixStackTop != 0 {
		immixStackTop -= 8
		e := *(*uintptr)(unsafe.Pointer(immixStack.base + immixStackTop))
		obj, kind := e&^(immixGranule-1), e&(immixGranule-1)
		lay := *(*uintptr)(unsafe.Pointer(obj))
		var payload, n uintptr
		if kind == immixKindHdr8 {
			payload = obj + 8
			n = immixElemSize(lay)
		} else {
			payload = obj + 16
			n = *(*uintptr)(unsafe.Pointer(obj + 8))
			// Never scan more than belongs to the object.
			var limit uintptr
			if kind == immixKindLarge {
				limit = obj + uintptr(immixEntry((obj-immixBase)>>immixBlockShift).aux)<<immixBlockShift
			} else {
				limit = obj + immixObjTotal(obj, kind)
			}
			if payload+n > limit {
				n = limit - payload
			}
		}
		gcLayout(lay).scan(payload, n)
	}
}

// markRoot is called for every word the root scanners and the object scanner find.
func markRoot(addr, root uintptr) {
	if lxrRCMode && lxrPhase != lxrPhaseOff {
		lxrVisit(addr, root)
		return
	}
	if immixVerifying {
		immixVerifyWord(addr, root)
		return
	}
	if root-immixBase < immixTop<<immixBlockShift {
		immixMarkAddr(root)
	}
}

// markRoots conservatively scans [start, end) for pointers into the heap.
func markRoots(start, end uintptr) {
	base, top := immixBase, immixTop<<immixBlockShift
	for p := start; p+unsafe.Sizeof(uintptr(0)) <= end; p += unsafe.Sizeof(uintptr(0)) {
		if v := *(*uintptr)(unsafe.Pointer(p)); v-base < top {
			immixMarkAddr(v)
		}
	}
}

// scanConservative scans an object without pointer information.
func scanConservative(addr, len uintptr) {
	markRoots(addr, addr+len)
}

// markCurrentGoroutineStack is called under the tasks scheduler for the stack of the running
// goroutine. Under reference counting its live part is scanned now, while tinygo_scanCurrentStack has the
// registers pushed at sp, and later scans in the pause skip it (lxrRunningStack, T-067). Otherwise the
// whole stack object is scanned conservatively once marked.
func markCurrentGoroutineStack(sp uintptr) {
	lxrScanRunningStack(sp)
	markRoot(0, sp)
}

// immixSweep turns the marks into free runs of blocks and a queue of holes.
func immixSweep() {
	none := ^uintptr(0)
	immixHoleHead, immixHoleTail = 0, 0
	immixFreeRuns = 0
	runStart, runLen, prevHead := none, uintptr(0), none
	top := immixTop
	for b := uintptr(0); b < top; {
		e := immixEntry(b)
		free, step := uintptr(0), uintptr(1)
		switch e.state {
		case immixBlockFree:
			free = 1
		case immixBlockImmix:
			lines := immixLines.base + b*immixLinesPerBlock
			marked := immixCountMarked(lines)
			if marked == 0 {
				e.state = immixBlockFree
				immixPoison(immixBlockAddr(b), immixBlockAddr(b)+immixBlockSize)
				free = 1
			} else if marked < immixLinesPerBlock {
				immixEmitHoles(b, lines)
			}
		case immixBlockLosHead:
			n := uintptr(e.aux)
			step = n
			g := (immixBlockAddr(b) - immixBase) >> immixGranuleShift
			if *(*uint64)(unsafe.Pointer(immixMarks.base + (g>>6)<<3))&(1<<(g&63)) == 0 {
				for i := uintptr(0); i < n; i++ {
					immixEntry(b + i).state = immixBlockFree
				}
				immixPoison(immixBlockAddr(b), immixBlockAddr(b+n))
				free = n
			}
		default:
			runtimeFatal("gc: corrupt block table")
		}
		if free != 0 {
			if runStart != none && runStart+runLen == b {
				runLen += free
			} else {
				if runStart != none {
					prevHead = immixLinkRun(prevHead, runStart, runLen)
				}
				runStart, runLen = b, free
			}
		}
		b += step
	}
	if runStart != none {
		immixLinkRun(prevHead, runStart, runLen)
	}
}

// immixLinkRun appends a free run to the list and returns its first block.
func immixLinkRun(prev, start, n uintptr) uintptr {
	e := immixEntry(start)
	e.state, e.aux, e.next = immixBlockFree, uint32(n), 0
	if prev == ^uintptr(0) {
		immixFreeRuns = start + 1
	} else {
		immixEntry(prev).next = uint32(start + 1)
	}
	return start
}

// immixCountMarked returns the number of marked lines in a block (its 128 line bytes are 0 or 1).
func immixCountMarked(lines uintptr) uintptr {
	var n uintptr
	for i := uintptr(0); i < immixLinesPerBlock; i += 8 {
		w := *(*uint64)(unsafe.Pointer(lines + i))
		n += uintptr((w * 0x0101010101010101) >> 56)
	}
	return n
}

// immixEmitHoles queues every run of unmarked lines of a block as a hole.
func immixEmitHoles(b, lines uintptr) {
	i := uintptr(0)
	for i < immixLinesPerBlock {
		if *(*uint8)(unsafe.Pointer(lines + i)) != 0 {
			i++
			continue
		}
		j := i + 1
		for j < immixLinesPerBlock && *(*uint8)(unsafe.Pointer(lines + j)) == 0 {
			j++
		}
		immixPoison(immixBlockAddr(b)+i<<immixLineShift, immixBlockAddr(b)+j<<immixLineShift)
		immixHoles.ensure((immixHoleTail + 1) * 8)
		*(*uint64)(unsafe.Pointer(immixHoles.base + immixHoleTail*8)) = uint64(b)<<16 | uint64(i)<<8 | uint64(j-i)
		immixHoleTail++
		i = j
	}
}

// ---- thread registry and statistics -----------------------------------------------------------------

// immixNewThread returns a thread state, reusing a retired one if possible, and stores it in slot.
func immixNewThread(slot *uintptr) *immixThread {
	gcLock.Lock()
	th := immixPool
	if th != nil {
		immixPool = th.poolNext
		th.poolNext = nil
		th.pooled = false
	} else {
		size := immixRoundUp(unsafe.Sizeof(immixThread{}), 128)
		immixThreadTop = immixRoundUp(immixThreadTop, 128)
		immixThreadMem.ensure(immixThreadTop + size)
		th = (*immixThread)(unsafe.Pointer(immixThreadMem.base + immixThreadTop))
		immixThreadTop += size
		th.next = immixRegistry
		immixRegistry = th
	}
	gcLock.Unlock()
	immixBindThread(th) // also for a reused state: the words belong to this thread's task (review finding 5)
	*slot = uintptr(unsafe.Pointer(th))
	return th
}

// immixRetire returns the state of an exiting thread to the pool. Called with gcLock held.
func immixRetire(th *immixThread) {
	immixRetiredBytes += th.bytes
	immixRetiredCount += th.count
	th.bytes, th.count = 0, 0
	th.cursor, th.limit, th.holeStart = 0, 0, 0
	th.ovfCursor, th.ovfLimit, th.ovfStart = 0, 0, 0
	th.noStop, th.stopPending = 0, 0
	th.pooled = true
	th.poolNext = immixPool
	immixPool = th
}

func immixTotalMallocs() uint64 {
	n := immixRetiredCount
	for th := immixRegistry; th != nil; th = th.next {
		n += th.count
	}
	return n
}

func ReadMemStats(m *MemStats) {
	gcLock.Lock()
	bytes := immixRetiredBytes
	count := immixRetiredCount
	for th := immixRegistry; th != nil; th = th.next {
		bytes += th.bytes
		count += th.count
	}
	m.Sys = uint64(immixCommitted) << immixBlockShift
	m.HeapSys = m.Sys
	m.HeapInuse = uint64(immixTop) << immixBlockShift
	m.HeapIdle = m.HeapSys - m.HeapInuse
	m.HeapReleased = 0
	m.HeapAlloc = immixLiveBytes + uint64(immixAllocSince)
	m.Alloc = m.HeapAlloc
	m.TotalAlloc = bytes
	m.Mallocs = count
	m.HeapObjects = immixLiveObjects + (count - immixMallocsAtGC)
	m.Frees = count - m.HeapObjects
	m.NumGC = gcNumGC
	gcLock.Unlock()
}

func mallocs() uint64 {
	gcLock.Lock()
	n := immixTotalMallocs()
	gcLock.Unlock()
	return n
}
