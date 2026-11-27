//go:build gc.immix && gcbarrier && gccheck

package runtime

// Barrier coverage checker (-tags=gcbarrier,gccheck).
//
// Every word of a surviving object that can hold a pointer is marked unlogged at
// the end of a collection, and its value is copied into a shadow heap. A store
// that went through the write barrier clears the word's unlogged bit. So at the
// next pause a word that is still unlogged but whose value changed was written
// without a barrier: a missed barrier. Young objects (allocated since the last
// collection) never have the bit set and are not checked.
//
// The bits cover whole objects, integer fields included, and integer stores do
// not (and must not) run the barrier. Two filters keep those out of the report:
//   - the object's pointer layout (recorded at allocation in a debug-only side
//     table) says whether the word is a pointer field at all; this matters for
//     runtime structures such as the scheduler's Task, whose per-thread allocator
//     state is made of uintptr fields that always hold heap addresses;
//   - the old or new value must point into the heap, because that is all
//     reference counting would need to know about.
//
// One kind of write is excused: a thread can be stopped by the collector's signal
// after it passed the write barrier but before its store. The collector then ends
// the epoch and marks the field unlogged, and the thread's store lands in the new
// epoch without logging. That is the barrier atomicity problem of milestone M5,
// not a missing barrier. Each thread records the range of its most recent barrier
// (noted in gcWriteBarrier); at the end of every collection those ranges are
// copied (barrierSnapshot), and at the next check a changed word inside one of
// them is counted as excused instead of reported. The effect shows up one epoch
// late, which is why the ranges of the boundary are what matters.
//
// On any other miss the program aborts with the field address, the object, the
// offset inside it and the old and new values.

import (
	"internal/gclayout"
	"internal/task"
	"math/bits"
	"unsafe"
)

const gcCheck = true

const maxCheckReports = 16

var (
	shadow    unsafe.Pointer // copy of every unlogged word at the end of the last collection
	layoutTab unsafe.Pointer // the layout passed to alloc, per object start granule
)

const checkSizeBits = 4 + unsafe.Sizeof(uintptr(0))/4

func initCheck() {
	shadow = reserve(maxBlocks << blockShift)
	layoutTab = reserve(maxBlocks * granulesPerBlock * unsafe.Sizeof(uintptr(0)))
}

// checkRecordLayout remembers the layout of the object starting at granule g.
func checkRecordLayout(g uintptr, layout unsafe.Pointer) {
	*(*uintptr)(unsafe.Add(layoutTab, g*unsafe.Sizeof(uintptr(0)))) = uintptr(layout)
}

// layoutIsPointer reports whether word number wordIdx of an object with the given
// layout is a pointer field. The layout encodings are described in gc_precise.go.
func layoutIsPointer(layout, wordIdx uintptr) bool {
	switch {
	case layout == uintptr(gclayout.Conservative):
		return true
	case layout&1 != 0:
		size := (layout >> 1) & (1<<checkSizeBits - 1)
		if size == 0 {
			return false
		}
		return (layout>>(1+checkSizeBits))>>(wordIdx%size)&1 != 0
	default:
		size := *(*uintptr)(unsafe.Pointer(layout))
		if size == 0 {
			return false
		}
		pos := wordIdx % size
		return *(*byte)(unsafe.Add(unsafe.Pointer(layout), unsafe.Sizeof(uintptr(0))+pos/8))>>(pos%8)&1 != 0
	}
}

// checkNotePending records the range this thread is about to write.
func checkNotePending(addr, size uintptr) {
	if a := task.CurrentGCAlloc(); a != nil {
		a.PendingAddr, a.PendingSize = addr, size
	}
}

const maxBoundaryRanges = 4096

var (
	checkBoundary  [maxBoundaryRanges][2]uintptr // pending {address, size} of every thread at the last epoch end
	checkBoundaryN int
	checkExcused   uint64 // total, since the program started
)

// checkSaveThread copies one thread's pending range (world stopped).
func checkSaveThread(a *task.GCAlloc) {
	if a.PendingSize != 0 && checkBoundaryN < maxBoundaryRanges {
		checkBoundary[checkBoundaryN] = [2]uintptr{a.PendingAddr, a.PendingSize}
		checkBoundaryN++
	}
}

// pendingStore reports whether some thread had passed the barrier for addr, but
// maybe not stored yet, when the last epoch ended.
func pendingStore(addr uintptr) bool {
	for i := 0; i < checkBoundaryN; i++ {
		if addr >= checkBoundary[i][0] && addr < checkBoundary[i][0]+checkBoundary[i][1] {
			return true
		}
	}
	return false
}

// barrierSnapshot copies all currently unlogged words into the shadow heap. It
// runs at the end of a collection with the world stopped, after the sweep set
// the bits of the surviving objects.
func barrierSnapshot() {
	checkBoundaryN = 0
	task.ForEachGCAllocStopped(checkSaveThread)
	n := (gcHeapSpan>>3 + 63) / 64
	for wi := uintptr(0); wi < n; wi++ {
		w := *(*uint64)(unsafe.Add(unloggedBits, wi*8))
		for w != 0 {
			i := wi*64 + uintptr(bits.TrailingZeros64(w))
			w &= w - 1
			*(*uintptr)(unsafe.Add(shadow, i*8)) = *(*uintptr)(unsafe.Pointer(heapBase + i<<3))
		}
	}
}

// barrierCheck runs after marking and before the sweep, world stopped, while the
// bits still describe the epoch that is ending.
func barrierCheck() {
	reports := 0
	n := (gcHeapSpan>>3 + 63) / 64
	for wi := uintptr(0); wi < n; wi++ {
		w := *(*uint64)(unsafe.Add(unloggedBits, wi*8))
		for w != 0 {
			i := wi*64 + uintptr(bits.TrailingZeros64(w))
			w &= w - 1
			addr := heapBase + i<<3
			old := *(*uintptr)(unsafe.Add(shadow, i*8))
			cur := *(*uintptr)(unsafe.Pointer(addr))
			if cur == old || (!isOnHeap(old) && !isOnHeap(cur)) {
				continue
			}
			if s, ok := findObject(addr); ok {
				layout := *(*uintptr)(unsafe.Add(layoutTab, s*unsafe.Sizeof(uintptr(0))))
				if !layoutIsPointer(layout, (addr-(heapBase+s<<granuleShift))/unsafe.Sizeof(uintptr(0))) {
					continue // an integer or padding word, not a pointer field
				}
			}
			if pendingStore(addr) {
				checkExcused++
				continue
			}
			reports++
			if reports <= maxCheckReports {
				print("gc check: write without barrier: field ", addr, " old ", old, " new ", cur)
				if s, ok := findObject(addr); ok {
					e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
					base := heapBase + s<<granuleShift
					print(" in object ", base, " size ", uint((e-s+1)<<granuleShift),
						" offset ", uint(addr-base), " layout ", *(*uintptr)(unsafe.Add(layoutTab, s*unsafe.Sizeof(uintptr(0)))))
					// The object's first words help to identify what it is.
					print(" words:")
					for w := uintptr(0); w < 12 && base+w*8 < heapBase+(e+1)<<granuleShift; w++ {
						print(" ", *(*uintptr)(unsafe.Pointer(base + w*8)))
					}
				}
				println()
			}
		}
	}
	if gcStats && checkExcused != 0 {
		println("gc check: writes excused as barrier/store race so far:", uint(checkExcused))
	}
	if reports != 0 {
		println("gc check:", reports, "write(s) without a barrier since the last collection")
		runtimeFatal("gc check: missed write barrier")
	}
}
