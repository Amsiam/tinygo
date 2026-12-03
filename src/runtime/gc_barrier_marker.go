//go:build gc.barrier.check || gc.barrier.full

package runtime

import (
	"runtime/volatile"
	"unsafe"
)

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

// gcBarrierSlowCalls counts calls of the slow path (racy: for tests and micro-benchmarks only).
var gcBarrierSlowCalls uint64

// gcBarrierSlowCount returns the number of slow-path calls so far (for the tests of the barrier).
func gcBarrierSlowCount() uint64 { return gcBarrierSlowCalls }
