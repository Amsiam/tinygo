//go:build gc.barrier

package reflectlite

import "unsafe"

const barrierEnabled = true

// Bulk write barrier for reflection's untyped copies; see runtime/gc_barrier_copy.go.

//go:linkname gcWriteBarrierBulk runtime.gcWriteBarrierBulk
func gcWriteBarrierBulk(dst unsafe.Pointer, size uintptr)

func barrierBulkSized(dst unsafe.Pointer, size uintptr) {
	if size >= unsafe.Sizeof(uintptr(0)) {
		gcWriteBarrierBulk(dst, size)
	}
}

//go:linkname gcWriteBarrierBulkEnd runtime.gcWriteBarrierBulkEnd
func gcWriteBarrierBulkEnd()

func barrierBulkEnd() { gcWriteBarrierBulkEnd() }
