//go:build gc.barrier.full && !gc.lxr

package runtime

import "unsafe"

// Slow path of -gc-barrier=full: the bit is cleared and the slot is recorded in a ring log, which stands
// for the thread-local buffer that the reference counting collector fills (L2 records the slot and the old
// value there). The log is not synchronised: it is for measurement.

const gcBarrierLogSize = 1 << 12

var (
	gcBarrierLog    [gcBarrierLogSize]uintptr
	gcBarrierLogPos uintptr
)

//go:noinline
func gcWriteBarrierSlow(slot unsafe.Pointer) {
	if gcBarrierClear(uintptr(slot)) {
		gcBarrierSlowCalls++
		gcBarrierLog[gcBarrierLogPos&(gcBarrierLogSize-1)] = uintptr(slot)
		gcBarrierLogPos++
	}
}
