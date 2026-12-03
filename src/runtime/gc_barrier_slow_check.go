//go:build gc.barrier.check && !gc.lxr

package runtime

import "unsafe"

// Slow path of -gc-barrier=check: the bit is cleared and nothing is logged.
//
//go:noinline
func gcWriteBarrierSlow(slot unsafe.Pointer) {
	if gcBarrierClear(uintptr(slot)) {
		gcBarrierSlowCalls++
	}
}
