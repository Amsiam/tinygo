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
// On any miss the program aborts with the field address, the object, the
// offset inside it and the old and new values.

import (
	"math/bits"
	"unsafe"
)

const gcCheck = true

const maxCheckReports = 16

var (
	shadow unsafe.Pointer // copy of every unlogged word at the end of the last collection
)

func initCheck() {
	shadow = reserve(maxBlocks << blockShift)
}

// barrierSnapshot copies all currently unlogged words into the shadow heap. It
// runs at the end of a collection with the world stopped, after the sweep set
// the bits of the surviving objects.
func barrierSnapshot() {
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
				if bmGet(noscanBits, s) || !wordIsPointer(s, (addr-(heapBase+s<<granuleShift))/unsafe.Sizeof(uintptr(0))) {
					continue // an integer or padding word, not a pointer field
				}
			}
			reports++
			if reports <= maxCheckReports {
				print("gc check: write without barrier: field ", addr, " old ", old, " new ", cur)
				if s, ok := findObject(addr); ok {
					e, _ := bmNext(endBits, s, heapBlocks*granulesPerBlock-1)
					base := heapBase + s<<granuleShift
					print(" in object ", base, " size ", uint((e-s+1)<<granuleShift),
						" offset ", uint(addr-base), " layout id ", uint(*(*uint16)(unsafe.Add(layoutIDs, s*2))))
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
	if reports != 0 {
		println("gc check:", reports, "write(s) without a barrier since the last collection")
		runtimeFatal("gc check: missed write barrier")
	}
}
