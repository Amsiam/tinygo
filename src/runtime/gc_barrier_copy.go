//go:build gc.barrier

package runtime

import "unsafe"

// Bulk write barriers for the runtime's own untyped copies (memcpy, memmove, memzero of data that can hold
// pointers into memory that may be heap memory). The compiler's pass cannot see inside these copies, so
// the call sites ask for the barrier first (docs/kb/barrier-store-sites.md, section 5.1). Without the build
// tag gc.barrier the same names exist as empty functions (gc_barrier_none.go) and cost nothing.

// gcBarrierEnabled is a constant so that the call sites compile to nothing, arguments included (loads and
// nil checks of an argument expression would otherwise stay in stock builds), when the tag is off.
const gcBarrierEnabled = true

// layoutHasPointers reports whether data of the given layout can contain pointers. An inline layout (bit 0
// set) has the pointer mask above the size field; anything else (nil, Conservative, a global bitmap) is
// assumed to.
func layoutHasPointers(layout unsafe.Pointer) bool {
	const sizeShift = 4 + unsafe.Sizeof(uintptr(0))/4 + 1 // internal/gclayout
	v := uintptr(layout)
	if v&1 != 0 {
		return v>>sizeShift != 0
	}
	return true
}

// barrierBulk is called before overwriting size bytes at dst that have the given layout.
func barrierBulk(dst unsafe.Pointer, size uintptr, layout unsafe.Pointer) {
	if size != 0 && layoutHasPointers(layout) {
		gcWriteBarrierBulk(dst, size)
	}
}

// barrierBulkSized is the same where the layout is not known: anything the size of a pointer or more may
// hold one.
func barrierBulkSized(dst unsafe.Pointer, size uintptr) {
	if size >= unsafe.Sizeof(uintptr(0)) {
		gcWriteBarrierBulk(dst, size)
	}
}

// barrierBulkEnd follows the copy that a barrierBulk or barrierBulkSized call came before: on threads
// under -gc=lxr it ends the bulk range that the barrier began (design L2-threads-windows s9).
func barrierBulkEnd() { gcWriteBarrierBulkEnd() }
