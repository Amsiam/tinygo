//go:build !gc.barrier

package reflectlite

import "unsafe"

const barrierEnabled = false

func barrierBulkSized(dst unsafe.Pointer, size uintptr) {}

func barrierBulkEnd() {}
