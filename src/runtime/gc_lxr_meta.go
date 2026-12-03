//go:build gc.lxr

package runtime

// Side tables of the reference-counting collector (-gc=lxr, rung L2), reserved and committed with
// the Immix heap. Design: docs/design/L2-rc-immix.md in the project repository, section 2.
//
//	RC table     2 bits per 16 B granule   count 0..3; 3 is stuck: it is never changed again
//	unlog bits   1 bit per 8 B word        1: the next store to this word must be logged
//	counted bits 1 bit per 8 B word        1: the value in this word was counted (D-019)
//	young lines  1 byte per 256 B line     not 0: handed to an allocator since the last pause (D-022)
//	trace marks  1 bit per 16 B granule    the sliced backup trace reached the object (design L3 s3)
//
// Nothing here is used by the collector yet: -gc=lxr still collects by tracing, as -gc=immix does.
// The accessors take heap addresses; the caller checks that an address is in the heap.

import "unsafe"

const (
	lxrRCStuck = 3

	// log2 of the heap bytes covered by one byte of each table
	lxrRCShift    = immixGranuleShift + 2 // 4 counts per byte: 64 B
	lxrBitShift   = 6                     // 8 words per byte: 64 B
	lxrYoungShift = immixLineShift        // 256 B
	lxrTMarkShift = immixGranuleShift + 3 // mark bits of the sliced trace, one per granule: 128 B
)

var lxrRC, lxrUnlog, lxrCounted, lxrYoung, lxrTMarks immixRegion

// lxrReserveMeta reserves the tables for a heap of the given size, all or nothing.
func lxrReserveMeta(heap uintptr) bool {
	sizes := [5]uintptr{heap >> lxrRCShift, heap >> lxrBitShift, heap >> lxrBitShift, heap >> lxrYoungShift, heap >> lxrTMarkShift}
	var bases [5]uintptr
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
	lxrTMarks = immixRegion{base: bases[4], reserved: sizes[4]}
	return true
}

// lxrCommitMeta commits the parts of the tables that cover the first n blocks.
func lxrCommitMeta(n uintptr) {
	lxrRC.ensure(n << (immixBlockShift - lxrRCShift))
	lxrUnlog.ensure(n << (immixBlockShift - lxrBitShift))
	lxrCounted.ensure(n << (immixBlockShift - lxrBitShift))
	lxrYoung.ensure(n << (immixBlockShift - lxrYoungShift))
	lxrTMarks.ensure(n << (immixBlockShift - lxrTMarkShift))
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
// The operations are in gc_lxr_bits_atomic.go and gc_lxr_bits_plain.go.

func lxrBit(table *immixRegion, addr uintptr) (p *uint32, mask uint32) {
	word := (addr - immixBase) >> 3
	return (*uint32)(unsafe.Pointer(table.base + (word>>5)<<2)), 1 << (word & 31)
}

// lxrClearBits clears the bits of the heap words in [start, end), both word aligned.
func lxrClearBits(table *immixRegion, start, end uintptr) {
	if start >= end {
		return
	}
	first, last := (start-immixBase)>>3, (end-immixBase)>>3-1 // first and last word
	low := ^uint32(0) << (first & 31)
	high := ^uint32(0) >> (31 - last&31)
	p := func(word uintptr) *uint32 { return (*uint32)(unsafe.Pointer(table.base + (word>>5)<<2)) }
	if first>>5 == last>>5 {
		lxrWordClear(p(first), low&high)
		return
	}
	lxrWordClear(p(first), low)
	for w := (first | 31) + 1; w>>5 < last>>5; w += 32 {
		*p(w) = 0 // every word of the heap behind it belongs to the range
	}
	lxrWordClear(p(last), high)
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
