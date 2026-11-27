//go:build gc.immix

package runtime

import (
	"internal/reflectlite"
	"unsafe"
)

// Heap-layout specific parts of the finalizer table for the Immix collector
// (the generic table is in gc_finalizer.go).

// finalizerBits has one bit per pointer-sized word of the heap and is a hint
// that a finalizer is registered for exactly that address, so SetFinalizer can
// skip scanning the table. It must be exact per address: a coarser granularity
// (for example one bit per 32 KB block) would lose other registrations in the
// same block when one object's bit is cleared after its finalizer was queued.
// Hold gcLock for every access because heap growth can require a wider slice.
var finalizerBits []byte

// finalizerBitsShortfall returns the required bitmap size or zero.
// Call it with gcLock held and release the lock before allocation.
func finalizerBitsShortfall() uintptr {
	need := ((heapBlocks << blockShift) >> 3 / 8) + 1
	if uintptr(len(finalizerBits)) >= need {
		return 0
	}
	return need
}

// adoptFinalizerBits installs a wider bitmap while gcLock is held.
func adoptFinalizerBits(buf []byte) {
	if len(buf) <= len(finalizerBits) {
		return
	}
	copy(buf, finalizerBits)
	finalizerBits = buf
}

func finalizerBitIndex(addr uintptr) uintptr { return (addr - heapBase) >> 3 }

func finalizerBitGet(addr uintptr) bool {
	i := finalizerBitIndex(addr)
	if i/8 >= uintptr(len(finalizerBits)) {
		// Not covered: answer "maybe registered" so no second entry is added.
		return true
	}
	return finalizerBits[i/8]&(1<<(i%8)) != 0
}

func finalizerBitSet(addr uintptr) {
	i := finalizerBitIndex(addr)
	if i/8 >= uintptr(len(finalizerBits)) {
		return
	}
	finalizerBits[i/8] |= 1 << (i % 8)
}

func finalizerBitClear(addr uintptr) {
	i := finalizerBitIndex(addr)
	if i/8 >= uintptr(len(finalizerBits)) {
		return
	}
	finalizerBits[i/8] &^= 1 << (i % 8)
}

// finalizerObjectMarked reports whether the object containing addr is marked in
// the collection that is in progress. Pinned (manual) objects count as marked.
func finalizerObjectMarked(addr uintptr) bool {
	s, ok := findObject(addr)
	return ok && (bmGet(markBits, s) || bmGet(pinBits, s))
}

// finalizerObjectFreed reports whether the memory at addr no longer belongs to
// a live allocation.
func finalizerObjectFreed(addr uintptr) bool {
	_, ok := findObject(addr)
	return !ok
}

// finalizerFinishMark marks everything reachable from newly marked objects.
func finalizerFinishMark() { drainMarkStack() }

// SetFinalizer registers finalizer to run once after obj becomes unreachable.
// See gc_finalizer.go for the supported semantics.
func SetFinalizer(obj interface{}, finalizer interface{}) {
	// Validate the arguments up front, like the standard library does, so misuse
	// fails fast at registration instead of corrupting state when the finalizer
	// is later invoked.
	if reflectlite.ValueOf(obj).Kind() != reflectlite.Pointer {
		runtimeFatal("runtime.SetFinalizer: first argument is not a pointer")
	}
	if finalizer != nil && reflectlite.ValueOf(finalizer).Kind() != reflectlite.Func {
		runtimeFatal("runtime.SetFinalizer: second argument is not a function")
	}

	// For an interface holding a pointer, the value word is the pointer itself.
	objPtr := (*_interface)(unsafe.Pointer(&obj)).value
	if objPtr == nil {
		return
	}

	// Manual allocations (allocManual) are never collected, so they cannot have
	// finalizers.
	addr := uintptr(objPtr)
	gcLock.Lock()
	manual := false
	if isOnHeap(addr) {
		if s, ok := findObject(addr); ok {
			manual = bmGet(pinBits, s)
		}
	}
	gcLock.Unlock()
	if manual && finalizer != nil {
		runtimeFatal("runtime.SetFinalizer: manual allocation")
	}

	registerFinalizer(addr, finalizer)
}
