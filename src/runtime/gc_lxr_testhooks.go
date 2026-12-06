//go:build gc.lxr

package runtime

// Hooks for bench/tests/lxrmeta (reached with go:linkname); unused ones are removed by the linker.

import "unsafe"

func lxrTestTable(which int) *immixRegion {
	if which == 0 {
		return &lxrUnlog
	}
	return &lxrCounted
}

func lxrTestRCGet(p unsafe.Pointer) uint8        { return lxrRCGet(uintptr(p)) }
func lxrTestRCSet(p unsafe.Pointer, v uint8)     { lxrRCSet(uintptr(p), v) }
func lxrTestRCInc(p unsafe.Pointer) uint8        { return lxrRCInc(uintptr(p)) }
func lxrTestRCDec(p unsafe.Pointer) uint8        { return lxrRCDec(uintptr(p)) }
func lxrTestBitGet(t int, p unsafe.Pointer) bool { return lxrBitGet(lxrTestTable(t), uintptr(p)) }
func lxrTestBitSet(t int, p unsafe.Pointer) bool { return lxrBitSet(lxrTestTable(t), uintptr(p)) }
func lxrTestBitClear(t int, p unsafe.Pointer) bool {
	return lxrBitClear(lxrTestTable(t), uintptr(p))
}
func lxrTestYoung(p unsafe.Pointer) *uint8 { return lxrLineYoung(uintptr(p)) }

func lxrTestClearLines(p unsafe.Pointer, n uintptr) {
	lxrClearLines(uintptr(p), uintptr(p)+n)
}

func lxrTestCountedSet(p unsafe.Pointer) { lxrBitSet(&lxrCounted, uintptr(p)) }

// lxrTestThreadBytes is the memory used for thread states.
func lxrTestThreadBytes() uintptr { return immixThreadTop }

func lxrTestClearBits(t int, p unsafe.Pointer, n uintptr) {
	lxrClearBits(lxrTestTable(t), uintptr(p), uintptr(p)+n)
}

// lxrTestRCStuck is the stuck count of this build's width (T-065).
func lxrTestRCStuck() uint8 { return lxrRCStuck }

func lxrTestLineCounted(p unsafe.Pointer) bool { return lxrLineCounted(uintptr(p)) }
