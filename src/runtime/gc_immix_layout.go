//go:build gc.immix && gcbarrier

package runtime

// Per-object pointer layouts for the Immix collector (milestone M4, step 4.1;
// DESIGN.md decision D1).
//
// Reference counting needs to know exactly which words of an object are
// pointers: a word that is wrongly treated as a pointer would be incremented
// and decremented as if it were a reference. The compiler already passes such a
// layout to runtime.alloc (it is what -gc=precise uses, see gc_precise.go). The
// heap has no object headers, so the layout is kept in side metadata:
//
//   - layoutIDs holds one 16-bit id per 16 byte granule (only the entry of an
//     object's first granule is used; the rest of the table is never touched, so
//     it costs address space but not memory, like the other bitmaps).
//   - ids are handed out by an intern table, because a program has few
//     distinct layouts. Id 0 means "none recorded" and 0xFFFF means "unknown or
//     conservative": every word is treated as a possible pointer.
//   - the intern table is a lock-free-for-readers open-addressing hash table.
//     Inserting a new layout takes a spin lock; looking one up does not.
//
// Objects with the NoPtrs layout never get an id. They are identified by the
// noscan bit.

import (
	"internal/gclayout"
	"sync/atomic"
	"unsafe"
)

const (
	layoutNone    = 0
	layoutUnknown = 0xFFFF
	layoutMaxID   = 0xFFFE

	layoutHashBits = 17 // twice the number of ids keeps probe chains short
	layoutHashSize = 1 << layoutHashBits
)

const checkSizeBits = 4 + unsafe.Sizeof(uintptr(0))/4

var (
	layoutIDs   unsafe.Pointer // uint16 per granule
	layoutByID  unsafe.Pointer // [65536]uintptr: id -> layout
	layoutKeys  unsafe.Pointer // [layoutHashSize]uintptr: layout, 0 = empty slot
	layoutVals  unsafe.Pointer // [layoutHashSize]uint16: id for the key in the same slot
	layoutNext  uint32         // next free id, guarded by layoutLock
	layoutLock  uint32         // spin lock for inserts
	layoutStats [2]uint64      // [0] ids assigned, [1] layouts that did not fit (atomic)
)

func initLayouts() {
	layoutIDs = reserve(maxBlocks * granulesPerBlock * 2)
	layoutByID = reserve(65536 * unsafe.Sizeof(uintptr(0)))
	layoutKeys = reserve(layoutHashSize * unsafe.Sizeof(uintptr(0)))
	layoutVals = reserve(layoutHashSize * 2)
	layoutNext = 1
}

func layoutHash(layout uintptr) uintptr {
	// Fibonacci hashing: layouts are small odd integers or aligned pointers.
	return (layout * 0x9E3779B97F4A7C15) >> (64 - layoutHashBits)
}

// layoutID returns the id of a layout, interning it if it is new.
func layoutID(layout uintptr) uint16 {
	if layout == uintptr(gclayout.Conservative) {
		return layoutUnknown
	}
	keys := layoutKeys
	for i := layoutHash(layout); ; i = (i + 1) & (layoutHashSize - 1) {
		k := atomic.LoadUintptr((*uintptr)(unsafe.Add(keys, i*unsafe.Sizeof(uintptr(0)))))
		if k == layout {
			return *(*uint16)(unsafe.Add(layoutVals, i*2))
		}
		if k == 0 {
			return layoutIntern(layout)
		}
	}
}

// layoutIntern is the slow path of layoutID: it inserts the layout, or returns
// the id another thread inserted in the meantime.
func layoutIntern(layout uintptr) uint16 {
	for !atomic.CompareAndSwapUint32(&layoutLock, 0, 1) {
	}
	defer atomic.StoreUint32(&layoutLock, 0)
	for i := layoutHash(layout); ; i = (i + 1) & (layoutHashSize - 1) {
		kp := (*uintptr)(unsafe.Add(layoutKeys, i*unsafe.Sizeof(uintptr(0))))
		k := atomic.LoadUintptr(kp)
		if k == layout {
			return *(*uint16)(unsafe.Add(layoutVals, i*2))
		}
		if k != 0 {
			continue
		}
		if layoutNext > layoutMaxID {
			// Out of ids: the object is treated conservatively, which is
			// safe (more words are considered pointers, never fewer).
			atomic.AddUint64(&layoutStats[1], 1)
			return layoutUnknown
		}
		id := uint16(layoutNext)
		layoutNext++
		*(*uintptr)(unsafe.Add(layoutByID, uintptr(id)*unsafe.Sizeof(uintptr(0)))) = layout
		*(*uint16)(unsafe.Add(layoutVals, i*2)) = id
		atomic.StoreUintptr(kp, layout) // publishes the entry to lock-free readers
		atomic.AddUint64(&layoutStats[0], 1)
		return id
	}
}

// recordLayout stores the layout of the object that starts at granule g. It is
// called before the object's start bit is set.
func recordLayout(g uintptr, layout unsafe.Pointer) {
	*(*uint16)(unsafe.Add(layoutIDs, g*2)) = layoutID(uintptr(layout))
}

// layoutOf returns the layout of the object starting at granule s, and false if
// it is unknown, in which case every word counts as a pointer.
func layoutOf(s uintptr) (uintptr, bool) {
	id := *(*uint16)(unsafe.Add(layoutIDs, s*2))
	if id == layoutNone || id == layoutUnknown {
		return 0, false
	}
	return *(*uintptr)(unsafe.Add(layoutByID, uintptr(id)*unsafe.Sizeof(uintptr(0)))), true
}

// wordIsPointer reports whether word number wordIdx of the object starting at
// granule s can hold a pointer.
func wordIsPointer(s, wordIdx uintptr) bool {
	layout, ok := layoutOf(s)
	return !ok || layoutIsPointer(layout, wordIdx)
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
