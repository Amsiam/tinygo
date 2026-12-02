//go:build gc.barrier.check || gc.barrier.full

package runtime

import (
	"runtime/volatile"
	"unsafe"
)

// Barrier of -gc-barrier=check and -gc-barrier=full (docs/kb/decisions/D-016). The compiler's pass first
// calls gcWriteBarrier before every pointer store, like noop mode, and after TinyGo's heap-to-stack passes
// replaces each call by the fast path inline (transform.ExpandWriteBarriers): it tests the bit that stands for
// the 8-byte word at the slot in gcBarrierUnlog and calls gcWriteBarrierSlow when it is set. Both modes have
// the same fast path; they differ in the slow path: check only clears the bit (so that the table is
// written and LLVM cannot fold the test away), full also records the slot in a log, like the reference
// counting collector will. No bit is ever set by L0 or the stock collectors, so the slow path does not run
// in ordinary programs; gcBarrierSetUnlogged sets bits for the micro-benchmark that measures it.
//
// The table is a stand-in for the side table of "unlogged" bits of L2 (one bit per word of heap): it is
// 1 MiB, indexed by the address bits 6 to 25 (hashed), so it costs the instructions of the real fast path
// and some of its cache behaviour but not its memory footprint. Nothing here may store a pointer into the
// heap.

// gcWriteBarrier is only the marker that the pass inserts and later expands. It must not capture the slot
// (see gc_barrier_noop.go), its volatile store keeps LLVM from deleting the calls before they are expanded,
// and it must use its argument: LLVM removes an unused argument from the function and from every call, and
// the expansion then has no slot to test (it did, with -gc=boehm). Comparing with nil uses it without
// capturing it.
var gcBarrierSink uint64

//go:noinline
func gcWriteBarrier(slot unsafe.Pointer) {
	if slot == nil {
		volatile.StoreUint64(&gcBarrierSink, 2)
		return
	}
	volatile.StoreUint64(&gcBarrierSink, 1)
}

const gcBarrierTableBits = 20 // log2 of the size of gcBarrierUnlog in bytes

var gcBarrierUnlog [1 << gcBarrierTableBits]byte

// The table is only ever read by the inline fast path and written here. If these writes were plain
// stores, LLVM's interprocedural analysis would find that the table only receives values derived from itself,
// starting at zero, conclude that it is always zero, and delete every slow branch (measured: all of them in
// go-parser). Any volatile access to the global stops it from tracking the contents, so they are volatile.

// gcBarrierSetUnlogged marks the words of [addr, addr+size) as not yet logged.
func gcBarrierSetUnlogged(addr unsafe.Pointer, size uintptr) {
	for off := uintptr(0); off < size; off += 8 {
		i := (uintptr(addr) + off) >> 3
		b := &gcBarrierUnlog[(i>>3)&(1<<gcBarrierTableBits-1)]
		volatile.StoreUint8(b, volatile.LoadUint8(b)|1<<(i&7))
	}
}

// gcBarrierSlowCalls counts calls of the slow path (racy: for tests and micro-benchmarks only).
var gcBarrierSlowCalls uint64

// gcBarrierClear clears the bit of the word at slot and reports whether it was set.
func gcBarrierClear(slot uintptr) bool {
	i := slot >> 3
	b := &gcBarrierUnlog[(i>>3)&(1<<gcBarrierTableBits-1)]
	m := byte(1) << (i & 7)
	v := volatile.LoadUint8(b)
	volatile.StoreUint8(b, v&^m)
	return v&m != 0
}

//go:noinline
func gcWriteBarrierBulk(dst unsafe.Pointer, size uintptr) {
	for off := uintptr(0); off < size; off += 8 {
		i := (uintptr(dst) + off) >> 3
		if gcBarrierUnlog[(i>>3)&(1<<gcBarrierTableBits-1)]&(1<<(i&7)) != 0 {
			gcWriteBarrierSlow(unsafe.Add(dst, off))
		}
	}
}

// gcBarrierSlowCount returns the number of slow-path calls so far (for the tests of the barrier).
func gcBarrierSlowCount() uint64 { return gcBarrierSlowCalls }
