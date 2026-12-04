package runtime

// This file implements compiler builtins for slices: append() and copy().

import (
	"math/bits"
	"unsafe"
)

// Builtin append(src, elements...) function: append elements to src and return
// the modified (possibly expanded) slice.
func sliceAppend(srcBuf, elemsBuf unsafe.Pointer, srcLen, srcCap, elemsLen, elemSize uintptr, layout unsafe.Pointer) (unsafe.Pointer, uintptr, uintptr) {
	newLen := srcLen + elemsLen
	if elemsLen > 0 {
		// Allocate a new slice with capacity for elemsLen more elements, if necessary;
		// otherwise, reuse the passed slice.
		srcBuf, _, srcCap = sliceGrow(srcBuf, srcLen, srcCap, newLen, elemSize, layout)

		// Append the new elements in-place. They overwrite whatever the spare capacity held (stale
		// pointers if the slice was cut short earlier), so this is not an initialising store.
		if gcBarrierEnabled {
			barrierBulk(unsafe.Add(srcBuf, srcLen*elemSize), elemsLen*elemSize, layout)
		}
		memmove(unsafe.Add(srcBuf, srcLen*elemSize), elemsBuf, elemsLen*elemSize)
		if gcBarrierEnabled {
			barrierBulkEnd()
		}
	}

	return srcBuf, newLen, srcCap
}

// sliceGrow returns a new slice with space for at least newCap elements
func sliceGrow(oldBuf unsafe.Pointer, oldLen, oldCap, newCap, elemSize uintptr, layout unsafe.Pointer) (unsafe.Pointer, uintptr, uintptr) {
	if oldCap >= newCap {
		// No need to grow, return the input slice.
		return oldBuf, oldLen, oldCap
	}

	// This can be made more memory-efficient by multiplying by some other constant, such as 1.5,
	// which seems to be allowed by the Go language specification (but this can be observed by
	// programs); however, due to memory fragmentation and the current state of the TinyGo
	// memory allocators, this causes some difficult to debug issues.
	newCap = 1 << bits.Len(uint(newCap))

	buf := alloc(newCap*elemSize, layout)
	if oldLen > 0 {
		// copy any data to new slice
		if gcBarrierEnabled {
			// buf is new, so nothing is logged, but on threads a collection may promote buf while this
			// copy runs: the range keeps it from arming the slots under the copy (design L2-rc-threads s4)
			barrierBulk(buf, oldLen*elemSize, layout)
		}
		memmove(buf, oldBuf, oldLen*elemSize)
		if gcBarrierEnabled {
			barrierBulkEnd()
		}
	}

	return buf, oldLen, newCap
}
