//go:build gc.lxr

package runtime

// Side tables of the reference-counting collector (-gc=lxr, rung L2), reserved and committed with
// the Immix heap. Design: docs/design/L2-rc-immix.md in the project repository, section 2.
//
//	RC table     2 bits per 16 B granule   count 0..3; 3 is stuck: it is never changed again
//	unlog bits   1 bit per 8 B word        1: the next store to this word must be logged
//	counted bits 1 bit per 8 B word        1: the value in this word was counted (D-019)
//	young lines  1 byte per 256 B line     not 0: handed to an allocator since the last pause (D-022)
//
// Nothing here is used by the collector yet: -gc=lxr still collects by tracing, as -gc=immix does.
// The accessors take heap addresses; the caller checks that an address is in the heap.

import (
	"sync/atomic"
	"unsafe"
)

const (
	lxrRCStuck = 3

	// log2 of the heap bytes covered by one byte of each table
	lxrRCShift    = immixGranuleShift + 2 // 4 counts per byte: 64 B
	lxrBitShift   = 6                     // 8 words per byte: 64 B
	lxrYoungShift = immixLineShift        // 256 B
)

var lxrRC, lxrUnlog, lxrCounted, lxrYoung immixRegion

// lxrReserveMeta reserves the tables for a heap of the given size, all or nothing.
func lxrReserveMeta(heap uintptr) bool {
	sizes := [4]uintptr{heap >> lxrRCShift, heap >> lxrBitShift, heap >> lxrBitShift, heap >> lxrYoungShift}
	var bases [4]uintptr
	for i := range sizes {
		sizes[i] = immixRoundUp(sizes[i], 4096)
		bases[i] = immixMap(sizes[i])
		if bases[i] == 0 {
			for j := 0; j < i; j++ {
				munmap(unsafe.Pointer(bases[j]), sizes[j])
			}
			return false
		}
	}
	lxrRC = immixRegion{base: bases[0], reserved: sizes[0]}
	lxrUnlog = immixRegion{base: bases[1], reserved: sizes[1]}
	lxrCounted = immixRegion{base: bases[2], reserved: sizes[2]}
	lxrYoung = immixRegion{base: bases[3], reserved: sizes[3]}
	return true
}

// lxrCommitMeta commits the parts of the tables that cover the first n blocks.
func lxrCommitMeta(n uintptr) {
	lxrRC.ensure(n << (immixBlockShift - lxrRCShift))
	lxrUnlog.ensure(n << (immixBlockShift - lxrBitShift))
	lxrCounted.ensure(n << (immixBlockShift - lxrBitShift))
	lxrYoung.ensure(n << (immixBlockShift - lxrYoungShift))
	lxrPublishBarrier()
}

// ---- reference counts ---------------------------------------------------------------------------
// Counts change only while the world is stopped, so these are plain reads and writes.

func lxrRCByte(addr uintptr) (p *uint8, shift uint8) {
	off := addr - immixBase
	return (*uint8)(unsafe.Pointer(lxrRC.base + off>>lxrRCShift)), uint8(off>>immixGranuleShift&3) * 2
}

func lxrRCGet(addr uintptr) uint8 {
	p, s := lxrRCByte(addr)
	return *p >> s & lxrRCStuck
}

func lxrRCSet(addr uintptr, v uint8) {
	p, s := lxrRCByte(addr)
	*p = *p&^(lxrRCStuck<<s) | (v&lxrRCStuck)<<s
}

// lxrRCInc adds one to the count of the granule at addr and returns the count before. A count of 3
// stays 3.
func lxrRCInc(addr uintptr) uint8 {
	p, s := lxrRCByte(addr)
	old := *p >> s & lxrRCStuck
	if old != lxrRCStuck {
		*p += 1 << s
	}
	return old
}

// lxrRCDec subtracts one and returns the count before. A stuck count stays; a decrement of zero
// means the collector's books are wrong and stops the program.
func lxrRCDec(addr uintptr) uint8 {
	p, s := lxrRCByte(addr)
	old := *p >> s & lxrRCStuck
	if old == 0 {
		runtimeFatal("lxr: decrement of a zero count")
	}
	if old != lxrRCStuck {
		*p -= 1 << s
	}
	return old
}

// ---- bit tables ---------------------------------------------------------------------------------
// Mutators change unlog bits concurrently (several words share a byte), so changes are atomic.

func lxrBit(table *immixRegion, addr uintptr) (p *uint32, mask uint32) {
	word := (addr - immixBase) >> 3
	return (*uint32)(unsafe.Pointer(table.base + (word>>5)<<2)), 1 << (word & 31)
}

func lxrBitGet(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	return atomic.LoadUint32(p)&m != 0
}

// lxrBitSet sets the bit of the word at addr and reports whether it was set before.
func lxrBitSet(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	for {
		v := atomic.LoadUint32(p)
		if v&m != 0 {
			return true
		}
		if atomic.CompareAndSwapUint32(p, v, v|m) {
			return false
		}
	}
}

// lxrBitClear clears the bit and reports whether it was set before: of several threads that clear
// one set bit, exactly one gets true (the barrier's log winner).
func lxrBitClear(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	for {
		v := atomic.LoadUint32(p)
		if v&m == 0 {
			return false
		}
		if atomic.CompareAndSwapUint32(p, v, v&^m) {
			return true
		}
	}
}

// lxrClearLines zeroes every table for the line-aligned heap range [start, end). Only while no
// thread can store into the range. An unaligned range would silently clear too little, so it stops
// the program. Clearing a huge range also touches its table pages (about 5% of its size).
func lxrClearLines(start, end uintptr) {
	if (start|end)&(immixLineSize-1) != 0 {
		runtimeFatal("lxr: unaligned line range")
	}
	off, n := start-immixBase, end-start
	memzero(unsafe.Pointer(lxrRC.base+off>>lxrRCShift), n>>lxrRCShift)
	memzero(unsafe.Pointer(lxrUnlog.base+off>>lxrBitShift), n>>lxrBitShift)
	memzero(unsafe.Pointer(lxrCounted.base+off>>lxrBitShift), n>>lxrBitShift)
	memzero(unsafe.Pointer(lxrYoung.base+off>>lxrYoungShift), n>>lxrYoungShift)
}

func lxrLineYoung(addr uintptr) *uint8 {
	return (*uint8)(unsafe.Pointer(lxrYoung.base + (addr-immixBase)>>lxrYoungShift))
}
