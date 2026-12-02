//go:build gc.immix

package runtime

// Immix heap, rung L0 (-gc=immix). Design: docs/design/L0-immix-heap.md in the project repository.
//
// Steps S1 and S2 are implemented here: build plumbing, reservation of a large
// address space, the block table, and block and large-object allocation. There
// is no collection yet. Memory is never reused, so every block handed out is
// still zero from the operating system and objects need no clearing.

import (
	"internal/gclayout"
	"internal/task"
	"unsafe"
)

// The heap is reserved by this collector itself, not by runtime_unix.go (which
// would reserve a fixed 1 GB).
const needsStaticHeap = false

const (
	immixBlockShift  = 15
	immixBlockSize   = 1 << immixBlockShift // 32 KiB
	immixChunkBlocks = 128                  // heap is committed in 4 MiB steps
	immixGranule     = 16                   // allocation granule
	immixMaxSmall    = immixBlockSize / 2   // larger objects go to the large object space
	immixPageSize    = 4096
	immixMinReserve  = 64 << 20 // give up below this much address space
)

// Block states in the block table.
const (
	immixBlockFree    = 0 // never used (zero value of fresh memory)
	immixBlockImmix   = 1 // holds small objects
	immixBlockLosHead = 2 // first block of a large object; aux = number of blocks
	immixBlockLosTail = 3 // later block of a large object; aux = distance back to the head
)

// Linux constants not provided by os_linux.go.
const (
	immixProtNone     = 0
	immixMapNoReserve = 0x4000
)

// One entry of the block table (8 bytes per 32 KiB block).
type immixBlock struct {
	state uint8
	_     [3]uint8
	aux   uint32
}

//export mprotect
func mprotect(addr unsafe.Pointer, length uintptr, prot int32) int32

var (
	gcLock task.PMutex

	// Addresses are kept as uintptr on purpose: they are not heap pointers.
	immixBase            uintptr // start of the heap, block aligned
	immixTable           uintptr // start of the block table
	immixReserveBlocks   uintptr // blocks of address space reserved
	immixCommittedBlocks uintptr // blocks usable (committed read/write)
	immixTopBlock        uintptr // first block never handed out

	immixCursor uintptr // bump pointer in the current small-object block
	immixLimit  uintptr

	gcMallocs    uint64
	gcTotalAlloc uint64
	gcNumGC      uint32
)

func immixRoundUp(x, align uintptr) uintptr { return (x + align - 1) &^ (align - 1) }

func immixBlockEntry(i uintptr) *immixBlock {
	return (*immixBlock)(unsafe.Pointer(immixTable + i*unsafe.Sizeof(immixBlock{})))
}

func immixBlockAddr(i uintptr) uintptr { return immixBase + i<<immixBlockShift }

// reserve maps address space without committing memory.
func immixReserve(size uintptr) uintptr {
	p := mmap(nil, size, immixProtNone, flag_MAP_PRIVATE|flag_MAP_ANONYMOUS|immixMapNoReserve, -1, 0)
	if p == unsafe.Pointer(^uintptr(0)) {
		return 0
	}
	return uintptr(p)
}

// initHeap reserves the heap and its block table.
func initHeap() {
	shift := uint(38) // 256 GiB; a variable so that 32-bit builds still compile
	reserve := uintptr(1) << shift
	for {
		// Extra room to align the heap to a block boundary.
		raw := immixReserve(reserve + immixBlockSize)
		if raw != 0 {
			immixBase = immixRoundUp(raw, immixBlockSize)
			break
		}
		reserve /= 2
		if reserve < immixMinReserve {
			runtimeFatal("cannot reserve heap")
		}
	}
	immixReserveBlocks = reserve >> immixBlockShift
	tableSize := immixRoundUp(immixReserveBlocks*unsafe.Sizeof(immixBlock{}), immixPageSize)
	immixTable = immixReserve(tableSize)
	if immixTable == 0 {
		runtimeFatal("cannot reserve block table")
	}
	immixProbe() // exercises the C part of the build (real -gc=immix builds only)
}

// immixCommit makes at least `blocks` blocks (rounded up to whole chunks) usable.
func immixCommit(blocks uintptr) {
	newCommitted := immixRoundUp(blocks, immixChunkBlocks)
	if newCommitted > immixReserveBlocks {
		runtimeFatal("out of memory")
	}
	old := immixCommittedBlocks
	if mprotect(unsafe.Pointer(immixBlockAddr(old)), (newCommitted-old)<<immixBlockShift, flag_PROT_READ|flag_PROT_WRITE) != 0 {
		runtimeFatal("out of memory")
	}
	// The block table part for the new blocks, rounded out to whole pages.
	entry := unsafe.Sizeof(immixBlock{})
	tableStart := (immixTable + old*entry) &^ (immixPageSize - 1)
	tableEnd := immixRoundUp(immixTable+newCommitted*entry, immixPageSize)
	if mprotect(unsafe.Pointer(tableStart), tableEnd-tableStart, flag_PROT_READ|flag_PROT_WRITE) != 0 {
		runtimeFatal("out of memory")
	}
	immixCommittedBlocks = newCommitted
}

// immixAllocBlocks hands out n contiguous never-used blocks. Called with gcLock held.
func immixAllocBlocks(n uintptr) uintptr {
	if immixTopBlock+n > immixCommittedBlocks {
		immixCommit(immixTopBlock + n)
	}
	first := immixTopBlock
	immixTopBlock += n
	return first
}

// alloc returns zeroed memory of the given size. The layout is not used yet.
func alloc(size uintptr, layout unsafe.Pointer) unsafe.Pointer {
	if size == 0 {
		return alloc_zero(size, layout)
	}
	total := immixRoundUp(size, immixGranule)
	if total < size {
		runtimeFatal("out of memory")
	}

	gcLock.Lock()
	var p uintptr
	if total <= immixMaxSmall {
		if immixCursor+total > immixLimit || immixCursor == 0 {
			b := immixAllocBlocks(1)
			immixBlockEntry(b).state = immixBlockImmix
			immixCursor = immixBlockAddr(b)
			immixLimit = immixCursor + immixBlockSize
		}
		p = immixCursor
		immixCursor += total
	} else {
		n := immixRoundUp(total, immixBlockSize) >> immixBlockShift
		b := immixAllocBlocks(n)
		head := immixBlockEntry(b)
		head.state = immixBlockLosHead
		head.aux = uint32(n)
		for i := uintptr(1); i < n; i++ {
			t := immixBlockEntry(b + i)
			t.state = immixBlockLosTail
			t.aux = uint32(i)
		}
		p = immixBlockAddr(b)
	}
	gcMallocs++
	gcTotalAlloc += uint64(total)
	gcLock.Unlock()
	return unsafe.Pointer(p)
}

func allocManual(size uintptr) unsafe.Pointer {
	if size == 0 {
		return alloc_zero(size, gclayout.NoPtrs.AsPtr())
	}
	return alloc(size, gclayout.NoPtrs.AsPtr())
}

// free does nothing for now (S4 adds reclamation by the collector).
func free(ptr unsafe.Pointer) {}

func freeTaskStack(addr uintptr) {}

// GC does nothing yet (S4).
func GC() {}

// markRoots and markRoot are called by the stack and global scanners; they
// become real in S4.
func markRoots(start, end uintptr) {}

func markRoot(addr, root uintptr) {}

// markCurrentGoroutineStack is called under the tasks scheduler for the stack of the running goroutine.
func markCurrentGoroutineStack(sp uintptr) {}

func ReadMemStats(m *MemStats) {
	gcLock.Lock()
	m.Sys = uint64(immixCommittedBlocks << immixBlockShift)
	m.HeapSys = m.Sys
	m.HeapInuse = uint64(immixTopBlock << immixBlockShift)
	m.HeapIdle = m.HeapSys - m.HeapInuse
	m.HeapReleased = 0
	m.HeapAlloc = gcTotalAlloc
	m.Alloc = gcTotalAlloc
	m.TotalAlloc = gcTotalAlloc
	m.Mallocs = gcMallocs
	m.HeapObjects = gcMallocs
	m.Frees = 0
	m.NumGC = gcNumGC
	gcLock.Unlock()
}

func mallocs() uint64 {
	gcLock.Lock()
	n := gcMallocs
	gcLock.Unlock()
	return n
}

// SetFinalizer is accepted but finalizers never run in L0.
func SetFinalizer(obj interface{}, finalizer interface{}) {}

// setHeapEnd is called by growHeap in runtime_unix.go, which this collector never uses.
func setHeapEnd(newHeapEnd uintptr) {}
