package reflectlite

import "unsafe"

// Some of code here has been copied from the Go sources:
//   https://github.com/golang/go/blob/go1.15.2/src/reflect/swapper.go
// It has the following copyright note:
//
// 		Copyright 2016 The Go Authors. All rights reserved.
// 		Use of this source code is governed by a BSD-style
// 		license that can be found in the LICENSE file.

func Swapper(slice interface{}) func(i, j int) {
	v := ValueOf(slice)
	if v.Kind() != Slice {
		panic(&ValueError{Method: "Swapper"})
	}

	// Just return Nop func if nothing to swap.
	if v.Len() < 2 {
		return func(i, j int) {}
	}

	typ := v.typecode.Elem()
	size := typ.Size()

	header := (*sliceHeader)(v.value)
	// Between the second and third copy tmp holds the only reference to what was in val1: it must be
	// scanned for pointers, so it is a slice of pointer words, not of bytes (T-068 review finding 5).
	tmp := unsafe.Pointer(&make([]unsafe.Pointer, (size+unsafe.Sizeof(uintptr(0))-1)/unsafe.Sizeof(uintptr(0)))[0])

	return func(i, j int) {
		if uint(i) >= uint(header.len) || uint(j) >= uint(header.len) {
			panic("reflect: slice index out of range")
		}
		val1 := unsafe.Add(header.data, uintptr(i)*size)
		val2 := unsafe.Add(header.data, uintptr(j)*size)
		memcpy(tmp, val1, size)
		if barrierEnabled {
			barrierBulkSized(val1, size)
		}
		memcpy(val1, val2, size)
		if barrierEnabled {
			barrierBulkEnd()
		}
		if barrierEnabled {
			barrierBulkSized(val2, size)
		}
		memcpy(val2, tmp, size)
		if barrierEnabled {
			barrierBulkEnd()
		}
	}
}
