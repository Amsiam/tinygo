//go:build gc.immix && gc.custom

package runtime

import "unsafe"

// Development route: `tinygo build -gc=custom -tags=gc.immix` lets the stock compiler binary build this
// collector without a compiler that accepts -gc=immix. The real -gc=immix build gets freeManual from
// gc_manual.go (tagged !gc.custom), so this file is only for the dev route.

func freeManual(ptr unsafe.Pointer) {
	if ptr != nil && ptr != unsafe.Pointer(zeroSizeAllocPtr) {
		free(ptr)
	}
}
