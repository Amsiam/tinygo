//go:build gc.lxr && (gc.barrier.check || gc.barrier.full)

package runtime

import "unsafe"

// The write barrier of -gc=lxr (design L2 section 3). The compiler's pass sees these variables and emits,
// for every pointer store that survives heap-to-stack:
//
//	off := slot - lxrFastStart
//	if off < lxrFastSpan {                                    // the slot is in the collected heap
//		if *(lxrFastTable + off>>6) & (1 << (off>>3&7)) != 0 { // its unlog bit is set
//			gcWriteBarrierSlow(slot)
//		}
//	}
//
// They are zero until the first heap block is committed, so earlier stores take no barrier.
var lxrFastStart, lxrFastSpan, lxrFastTable uintptr

func lxrPublishBarrier() {
	lxrFastStart = immixBase
	lxrFastSpan = immixReserveBlocks << immixBlockShift
	lxrFastTable = lxrUnlog.base
}

// gcWriteBarrierBulk is the barrier of a copy or clear of [dst, dst+size) that may overwrite pointers.
//
//go:noinline
func gcWriteBarrierBulk(dst unsafe.Pointer, size uintptr) {
	// On threads the copy that follows is a bulk range until gcWriteBarrierBulkEnd: a collection keeps
	// the epoch of its slots open meanwhile (design L2-threads-windows s9). Published before any bit is cleared.
	lxrBulkBegin(uintptr(dst)&^7, uintptr(dst)+size)
	for a, end := uintptr(dst)&^7, uintptr(dst)+size; a < end; a += 8 {
		if a-lxrFastStart < lxrFastSpan && lxrBitGet(&lxrUnlog, a) {
			gcWriteBarrierSlow(unsafe.Pointer(a))
		}
	}
}

// gcBarrierSetUnlogged arms the words of [addr, addr+size), which must be in the heap. L2 does this when
// it promotes an object; until then only tests and benchmarks use it.
func gcBarrierSetUnlogged(addr unsafe.Pointer, size uintptr) {
	for off := uintptr(0); off < size; off += 8 {
		lxrBitSet(&lxrUnlog, uintptr(addr)+off)
	}
}
