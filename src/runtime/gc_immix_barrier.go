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
	off := uintptr(addr) - heapBase
	if off < gcHeapSpan {
		w := *(*uint64)(unsafe.Add(unloggedBits, (off>>9)<<3))
		if w>>((off>>3)&63)&1 != 0 {
			gcWriteBarrierSlow(addr)
		}
	}
}

// gcWriteBarrierSlow logs the field's old value, once per epoch.
//
//go:noinline
func gcWriteBarrierSlow(addr unsafe.Pointer) {
	i := (uintptr(addr) - heapBase) >> 3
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
	e.addr = uintptr(addr)
	e.old = *(*uintptr)(addr)
	atomic.AddUint64(&barrierSlowN, 1)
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
