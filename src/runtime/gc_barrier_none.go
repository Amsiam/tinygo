//go:build !gc.barrier

package runtime

import "unsafe"

const gcBarrierEnabled = false

// Without -gc-barrier the bulk barrier helpers do nothing (see gc_barrier_copy.go).

func barrierBulk(dst unsafe.Pointer, size uintptr, layout unsafe.Pointer) {}

func barrierBulkSized(dst unsafe.Pointer, size uintptr) {}

func barrierBulkEnd() {}
