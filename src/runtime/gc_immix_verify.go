//go:build gc.immix && gcimmix_verify

package runtime

import "unsafe"

// Verification mode (-tags=gcimmix_verify): after marking, check the heap invariants the sweep
// relies on, and after sweeping poison the memory it freed (clearing the start bits too) so that a
// premature free shows up at once as garbage instead of silently reading intact old data.
//
//   - every marked object has a non-empty header and all its lines are marked;
//   - every pointer field of a marked object that points into an object points to a marked object.
//
// It cannot find a root that was missed altogether; the stress mode and the workload checksums do.

var immixVerifying bool

func immixPoison(start, end uintptr) {
	memzero(unsafe.Pointer(immixStarts.base+(start-immixBase)>>(immixGranuleShift+2)), (end-start)>>(immixGranuleShift+2))
	for p := start; p < end; p += 8 {
		*(*uintptr)(unsafe.Pointer(p)) = 0xdeaddeaddeaddead
	}
}

func immixIsMarked(obj uintptr) bool {
	g := (obj - immixBase) >> immixGranuleShift
	return *(*uint64)(unsafe.Pointer(immixMarks.base + (g>>6)<<3))&(1<<(g&63)) != 0
}

func immixVerifyWord(slot, value uintptr) {
	obj, _ := immixResolve(value)
	if obj != 0 && !immixIsMarked(obj) {
		println("gc verify: field at", slot, "holds", value, "inside unmarked object", obj)
		runtimeFatal("gc verify: marked object points to an unmarked object")
	}
}

func immixVerify() {
	immixVerifying = true
	for b := uintptr(0); b < immixTop; b++ {
		e := immixEntry(b)
		switch e.state {
		case immixBlockImmix:
			first := (immixBlockAddr(b) - immixBase) >> immixGranuleShift
			for g := first; g < first+immixBlockSize>>immixGranuleShift; g++ {
				kind := uintptr(*(*uint8)(unsafe.Pointer(immixStarts.base + g>>2))>>((g&3)*2)) & 3
				if kind == 0 {
					continue
				}
				obj := immixBase + g<<immixGranuleShift
				if !immixIsMarked(obj) {
					continue
				}
				total := immixObjTotal(obj, kind)
				for l := (obj - immixBase) >> immixLineShift; l <= (obj+total-1-immixBase)>>immixLineShift; l++ {
					if *(*uint8)(unsafe.Pointer(immixLines.base + l)) == 0 {
						runtimeFatal("gc verify: line of a marked object is not marked")
					}
				}
				lay := *(*uintptr)(unsafe.Pointer(obj))
				if lay == 0 {
					runtimeFatal("gc verify: marked object with an empty header")
				}
				payload, n := obj+16, *(*uintptr)(unsafe.Pointer(obj + 8))
				if kind == immixKindHdr8 {
					payload, n = obj+8, immixElemSize(lay)
				}
				if payload+n > obj+total {
					n = obj + total - payload
				}
				gcLayout(lay).scan(payload, n)
			}
		case immixBlockLosHead:
			obj := immixBlockAddr(b)
			if !immixIsMarked(obj) {
				continue
			}
			lay := *(*uintptr)(unsafe.Pointer(obj))
			if lay == 0 {
				continue
			}
			gcLayout(lay).scan(obj+16, *(*uintptr)(unsafe.Pointer(obj + 8)))
		}
	}
	immixVerifying = false
}
