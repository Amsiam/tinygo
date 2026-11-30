//go:build gc.conservative || gc.precise

package runtime

// Heap-layout specific parts of the finalizer table for the block-based
// collector. Moved here unchanged from gc_finalizer.go so the Immix collector
// can provide its own versions (gc_finalizer_immix.go).

// finalizerBits records finalizer registrations by heap block for fast lookup.
// Hold gcLock for every access because heap growth can replace the slice.
var finalizerBits []byte

// finalizerBitsShortfall returns the required bitmap size or zero.
// Call it with gcLock held and release the lock before allocation.
func finalizerBitsShortfall() uintptr {
	need := (uintptr(endBlock) + 7) / 8
	if uintptr(len(finalizerBits)) >= need {
		return 0
	}
	return need
}

// adoptFinalizerBits installs a wider bitmap while gcLock is held.
// It accepts a stale size because the heap can grow during allocation.
func adoptFinalizerBits(buf []byte) {
	if len(buf) <= len(finalizerBits) {
		return
	}
	copy(buf, finalizerBits)
	finalizerBits = buf
}

func finalizerBitIndex(addr uintptr) uintptr { return uintptr(blockFromAddr(addr)) }

func finalizerBitGet(addr uintptr) bool {
	i := finalizerBitIndex(addr)
	if i/8 >= uintptr(len(finalizerBits)) {
		// Return true when the bitmap does not cover the address.
		// A false result could register a second finalizer for the object.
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
// the collection that is in progress.
func finalizerObjectMarked(addr uintptr) bool {
	return blockFromAddr(addr).findHead().state() == blockStateMark
}

// finalizerObjectFreed reports whether the memory at addr has been freed.
func finalizerObjectFreed(addr uintptr) bool {
	return blockFromAddr(addr).state() == blockStateFree
}

// finalizerFinishMark marks everything reachable from newly marked objects.
func finalizerFinishMark() { finishMark() }

// rcWorkerWake is called by the code shared with the Immix collector, which has
// a worker thread for -gc=lxr; these collectors have none.
func rcWorkerWake() {}
