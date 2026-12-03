//go:build gc.lxr && gc.barrier.check

package runtime

import (
	"sync/atomic"
	"unsafe"
)

// Slow path of -gc-barrier=check under -gc=lxr: the bit is cleared and nothing is logged. For measuring
// only; the reference counting collector needs the log of -gc-barrier=full.
//
//go:noinline
func gcWriteBarrierSlow(slot unsafe.Pointer) {
	if lxrBitClear(&lxrUnlog, uintptr(slot)) {
		atomic.AddUint64(&gcBarrierSlowCalls, 1) // threads clear different bits at once
	}
}
