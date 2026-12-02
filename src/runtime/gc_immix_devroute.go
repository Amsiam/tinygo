//go:build gc.immix && gc.custom

package runtime

import "unsafe"

// Development route: `tinygo build -gc=custom -tags=gc.immix` lets the stock compiler binary build this
// collector without recompiling the compiler (which would otherwise have to accept -gc=immix and add
// gc_immix.c). The real -gc=immix build gets these from gc_manual.go and gc_immix_probe.go.

func immixProbe() {}

func freeManual(ptr unsafe.Pointer) {
	if ptr != nil && ptr != unsafe.Pointer(zeroSizeAllocPtr) {
		free(ptr)
	}
}
