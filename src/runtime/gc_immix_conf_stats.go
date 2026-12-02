//go:build gc.immix && gcstats

package runtime

import "unsafe"

// immixReportConfig prints the settings in effect, so that a benchmark harness can check that the
// environment variables it set were honoured: GCCONF gogc=<percent|off> heap_mb=<MiB, 0 for no limit>.
// (print shows a uintptr as a pointer, hence the conversions.)
func immixReportConfig() {
	if immixPacingOff {
		print("GCCONF gogc=off heap_mb=", uint64(immixCapMB), "\n")
	} else {
		print("GCCONF gogc=", immixPercent, " heap_mb=", uint64(immixCapMB), "\n")
	}
}

// immixReportOOM says why the heap limit stopped the program: the live bytes the last collection found,
// and how much of the rest is in free blocks (usable by any object) and in holes (usable only by small
// objects). It runs with gcLock held, just before the fatal error.
func immixReportOOM() {
	var freeBlocks, holeLines uintptr
	for r := immixFreeRuns; r != 0; r = uintptr(immixEntry(r - 1).next) {
		freeBlocks += uintptr(immixEntry(r - 1).aux)
	}
	for h := immixHoleHead; h != immixHoleTail; h++ {
		holeLines += uintptr(*(*uint64)(unsafe.Pointer(immixHoles.base + h*8))) & 0xff
	}
	print("GCOOM limit_mb=", uint64(immixCapMB), " heap_kb=", uint64(immixTop)<<(immixBlockShift-10),
		" live_kb=", immixLiveBytes>>10, " free_block_kb=", uint64(freeBlocks)<<(immixBlockShift-10),
		" hole_kb=", (uint64(holeLines)<<immixLineShift)>>10, "\n")
}
