//go:build !gc.barrier

package reflectlite

import "unsafe"

func barrierBulkSized(dst unsafe.Pointer, size uintptr) {}
