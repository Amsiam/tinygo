//go:build gc.immix && gcbarrier

package runtime

// Field-logging write barrier for the Immix collector (-tags=gcbarrier).
//
// Reference: Zhao, Blackburn, McKinley, "Low-Latency, High-Throughput Garbage
// Collection" (LXR), PLDI 2022, section 3.2 (coalescing reference counting with
// a field-logging barrier).
//
// The compiler (transform/writebarrier.go) calls gcWriteBarrier(addr) before
// every store of a pointer into possibly-heap memory. There is one "unlogged"
// bit per pointer-sized word of the heap. The first time an unlogged field is
// written in an epoch (the time between two collections), the slow path clears
// the bit and records {field address, old value} in the log. The collector can
// then decrement the old referent and, at the next pause, read the field's new
// value from its address (coalescing: later writes to the field cost nothing).
//
// Which fields are unlogged: at every collection the fields of all surviving
// (mature) objects that can hold pointers are marked unlogged. Objects allocated
// since the last collection are "young": their bits are clear, so initialising
// stores need no logging (LXR calls these implicitly dead if never referenced).
//
// In this milestone nothing consumes the log yet (there is no reference
// counting): the log is emptied at every collection. That is exactly what is
// needed to measure the barrier's own cost with the collector otherwise
// unchanged.
//
// Known limitations, listed in DESIGN.md: a thread stopped by the collector's
// signal between the barrier and its store (M5), two threads racing on one
// field, and stores made by the runtime itself (bulk barriers, next step).

import (
	"math/bits"
	"sync/atomic"
	"unsafe"
)

const gcBarrier = true

const barrierLogEntries = 4 << 20

type barrierEntry struct {
	addr uintptr // address of the field that was overwritten
	old  uintptr // the value it held before
}

var (
	unloggedBits   unsafe.Pointer // one bit per pointer-sized word of the heap
	gcHeapSpan     uintptr        // size in bytes of the usable heap, for the fast path
	barrierLog     unsafe.Pointer // []barrierEntry
	barrierTop     uint64         // next free log entry (atomic)
	barrierSlowN   uint64         // slow path executions in the current epoch (atomic)
	barrierSlowAll uint64         // slow path executions since start (atomic)
)

func initBarrier() {
	words := maxBlocks * blockSize / 8
	unloggedBits = reserve((words + 63) / 64 * 8)
	barrierLog = reserve(barrierLogEntries * unsafe.Sizeof(barrierEntry{}))
	gcHeapSpan = heapBlocks << blockShift
	if gcCheck {
		initCheck()
	}
}

func barrierHeapGrew() { gcHeapSpan = heapBlocks << blockShift }

// gcWriteBarrier is the fast path. It is inlined at every pointer store.
//
//go:inline
func gcWriteBarrier(addr unsafe.Pointer) {
	if gcCheck {
		checkNotePending(uintptr(addr), unsafe.Sizeof(uintptr(0)))
	}
	off := uintptr(addr) - heapBase
	if off < gcHeapSpan {
		w := *(*uint64)(unsafe.Add(unloggedBits, (off>>9)<<3))
		if w>>((off>>3)&63)&1 != 0 {
			gcWriteBarrierSlow(addr)
		}
		barrierDelay()
	}
}

// gcWriteBarrierSlow logs the field's old value, once per epoch.
//
//go:noinline
func gcWriteBarrierSlow(addr unsafe.Pointer) {
	barrierLogWord((uintptr(addr) - heapBase) >> 3)
}

// barrierLogWord logs the heap word with index i (address heapBase + 8*i) if it
// is still unlogged.
func barrierLogWord(i uintptr) {
	mask := uint64(1) << (i & 63)
	// Clearing the bit atomically makes exactly one thread the logger.
	if atomic.AndUint64(bmWord(unloggedBits, i), ^mask)&mask == 0 {
		return
	}
	n := atomic.AddUint64(&barrierTop, 1) - 1
	if n >= barrierLogEntries {
		runtimeFatal("gc: write barrier log overflow")
	}
	e := (*barrierEntry)(unsafe.Add(barrierLog, uintptr(n)*unsafe.Sizeof(barrierEntry{})))
	e.addr = heapBase + i<<3
	e.old = *(*uintptr)(unsafe.Pointer(e.addr))
	atomic.AddUint64(&barrierSlowN, 1)
}

// gcBulkWriteBarrier is called before memcpy, memmove and memset overwrite the
// size bytes at dst (the compiler inserts it, see transform/writebarrier.go).
// Those operations write pointer fields without the compiler seeing individual
// stores, so every field of the range that is still unlogged gets logged,
// treating every word as a potential pointer field. That is harmless: the
// collector ignores values that do not point into the heap. Destinations that
// hold no pointers (noscan objects, young objects) have no unlogged bits, so
// this costs one bitmap word per 512 bytes of the range and logs nothing.
//
// The first part is inlined at every call: copies are mostly small and mostly
// have nothing to log, so a range outside the heap, or a short range whose few
// bitmap bits are all clear, returns without a call.
//
//go:inline
func gcBulkWriteBarrier(dst unsafe.Pointer, size uintptr) {
	if gcCheck {
		checkNotePending(uintptr(dst), size)
	}
	off := uintptr(dst) - heapBase
	if size == 0 || off >= gcHeapSpan {
		return
	}
	if size <= 64 {
		first, last := off>>3, (off+size-1)>>3
		if first>>6 == last>>6 { // inside one bitmap word
			w := *(*uint64)(unsafe.Add(unloggedBits, (first>>6)<<3))
			if w&(^uint64(0)>>(63-(last-first))<<(first&63)) == 0 {
				return
			}
		}
	}
	gcBulkWriteBarrierSlow(dst, size)
}

// gcBulkWriteBarrierSlow is the general case of gcBulkWriteBarrier.
//
//go:noinline
func gcBulkWriteBarrierSlow(dst unsafe.Pointer, size uintptr) {
	off := uintptr(dst) - heapBase
	if off >= gcHeapSpan {
		return
	}
	end := off + size // exclusive
	if end > gcHeapSpan {
		end = gcHeapSpan
	}
	first := off >> 3
	last := (end - 1) >> 3 // inclusive word index
	for wi := first >> 6; wi <= last>>6; wi++ {
		w := *(*uint64)(unsafe.Add(unloggedBits, wi<<3))
		if w == 0 {
			continue
		}
		// Keep only the bits inside [first, last].
		if wi == first>>6 {
			w &= ^uint64(0) << (first & 63)
		}
		if wi == last>>6 {
			w &= ^uint64(0) >> (63 - last&63)
		}
		for w != 0 {
			b := uintptr(bits.TrailingZeros64(w))
			w &= w - 1
			barrierLogWord(wi<<6 + b)
		}
	}
}

// bitRange sets (or clears) the bits [lo, hi] of the unlogged bitmap. Only the
// collector uses it, with the world stopped.
func unloggedRange(lo, hi uintptr, set bool) {
	for i := lo; i <= hi; {
		w := bmWord(unloggedBits, i)
		first := i & 63
		last := uintptr(63)
		if hi-(i&^63) < 63 {
			last = hi - (i &^ 63)
		}
		mask := ^uint64(0) >> (63 - (last - first)) << first
		if set {
			*w |= mask
		} else {
			*w &^= mask
		}
		i = (i &^ 63) + 64
	}
}

// barrierObjectLive marks the fields of a surviving object, given as granules
// [s, e], unlogged. Objects without pointers never need the barrier.
func barrierObjectLive(s, e uintptr) {
	if bmGet(noscanBits, s) {
		return
	}
	unloggedRange(s*2, (e+1)*2-1, true) // a granule is two pointer-sized words
}

// barrierObjectDead clears the bits of a reclaimed object so that a new object
// at the same address starts young.
func barrierObjectDead(s, e uintptr) {
	unloggedRange(s*2, (e+1)*2-1, false)
}

// barrierEpochEnd runs at the end of every collection, world stopped. Nothing
// consumes the log yet, so it is simply emptied.
func barrierEpochEnd() {
	slow := atomic.LoadUint64(&barrierSlowN)
	atomic.AddUint64(&barrierSlowAll, slow)
	if gcStats {
		println("gc: barrier slow paths this epoch:", uint(slow), "total:", uint(atomic.LoadUint64(&barrierSlowAll)))
	}
	atomic.StoreUint64(&barrierTop, 0)
	atomic.StoreUint64(&barrierSlowN, 0)
	if gcCheck {
		barrierSnapshot()
	}
}
