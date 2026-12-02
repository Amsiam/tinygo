//go:build gc.barrier.noop

package runtime

import (
	"runtime/volatile"
	"unsafe"
)

// Write barrier entry points of -gc-barrier=noop, called by the compiler's write barrier pass
// (transform/writebarrier.go) when it is enabled with -gc-barrier=noop|check|full. The pass calls
// gcWriteBarrier before a store of a pointer into memory that may be heap memory, with the address of
// the slot about to be overwritten, and gcWriteBarrierBulk before a memcpy, memmove or memset that
// moves pointers, with the destination and the size in bytes. The pass skips functions with these two
// names. Nothing here may itself store a pointer into the heap.
//
// In "noop" mode the bodies only make a volatile store to a sink, so that the call cannot be optimised
// away (a plain store to a global nobody reads is deleted by LLVM, and with it every call) and its cost can
// be measured, without storing the pointer it is given (a captured pointer stops TinyGo from moving the
// allocation it points to onto the stack, which would add allocations the barrier itself does not cost);
// the real work arrives with the reference counting collector (L2).

var gcBarrierSink uint64

//go:noinline
func gcWriteBarrier(slot unsafe.Pointer) {
	volatile.StoreUint64(&gcBarrierSink, 1) // the address is not stored: that would make the caller's allocations look captured
}

//go:noinline
func gcWriteBarrierBulk(dst unsafe.Pointer, size uintptr) {
	volatile.StoreUint64(&gcBarrierSink, 2)
}
