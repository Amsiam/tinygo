//go:build gc.immix && gcbarrier && gc.lxr && gcpar

package runtime

import "unsafe"

// A measurement of how much of the work of a pause could run in parallel (step
// S8.0, DESIGN.md section 14.14). Selected with -tags=gcpar; it changes no
// decision and verifies nothing.
//
// Promoting an object (counting it for the first time and scanning its fields) pushes
// the objects it refers to, which are promoted in turn: a tree of dependencies. For
// every pause this records the total work W of the promotions (the words scanned, one
// unit per object plus one per word) and the critical path CP (the longest chain of
// parent and child, in the same units). With T threads the pause cannot take less
// than max(W/T, CP) units, and a greedy scheduler takes at most W/T + CP, so
// W/CP is the parallelism the pause offers. The log entries and the roots are
// independent increments: they are counted separately (units: one each).

// parChunk is the size in words a large object's scan is split into.
const parChunk = 1024

var (
	parDepth    unsafe.Pointer // []uint32, depth of the object at the same index of promoteQ
	parPath     unsafe.Pointer // []uint64, work on the chain up to its parent
	parPathC    unsafe.Pointer // the same when an object's work is split in chunks of parChunk words
	parCurPathC uint64
	parCurPath  uint64 // work on the chain up to and including the object being scanned
	parCurDep   uint32
	parInDrain  bool

	parW, parCP, parCPC uint64
	parObjs, parMaxDep  uint64
	parEntries, parRts  uint64
	parDepthW           [64]uint64 // objects per depth (the last bucket takes the deeper ones)
)

func initPar() {
	parDepth = reserve(rcQueueCap * 4)
	parPath = reserve(rcQueueCap * 8)
	parPathC = reserve(rcQueueCap * 8)
}

// parPushed runs right after an object was pushed on the promote queue.
func parPushed() {
	i := promoteN - 1
	if parInDrain {
		*(*uint32)(unsafe.Add(parDepth, i*4)) = parCurDep + 1
		*(*uint64)(unsafe.Add(parPath, i*8)) = parCurPath
		*(*uint64)(unsafe.Add(parPathC, i*8)) = parCurPathC
	} else {
		*(*uint32)(unsafe.Add(parDepth, i*4)) = 0
		*(*uint64)(unsafe.Add(parPath, i*8)) = 0
		*(*uint64)(unsafe.Add(parPathC, i*8)) = 0
	}
}

// parPopped runs after an object was popped (promoteN already decreased) and before
// its fields are scanned; words is its size in words.
func parPopped(words uintptr) {
	i := promoteN
	parInDrain = true
	parCurDep = *(*uint32)(unsafe.Add(parDepth, i*4))
	w := uint64(words) + 1
	parCurPath = *(*uint64)(unsafe.Add(parPath, i*8)) + w
	c := uint64(words)
	if c > parChunk {
		c = parChunk
	}
	parCurPathC = *(*uint64)(unsafe.Add(parPathC, i*8)) + c + 1
	if parCurPathC > parCPC {
		parCPC = parCurPathC
	}
	parW += w
	parObjs++
	if parCurPath > parCP {
		parCP = parCurPath
	}
	d := uint64(parCurDep)
	if d > parMaxDep {
		parMaxDep = d
	}
	if d > 63 {
		d = 63
	}
	parDepthW[d]++
}

func parDrained() { parInDrain = false }

// parEntries and roots of this pause.
func parNoteInputs(entries, roots uintptr) {
	parEntries, parRts = uint64(entries), uint64(roots)
}

// parPrint prints the pause's numbers after the world has resumed and starts the next.
func parPrint() {
	print("gc par: n=", gcNumGC, " full=", !rcByCounts, " objs=", uint(parObjs), " W=", uint(parW), " CP=", uint(parCP), " CPC=", uint(parCPC),
		" depth=", uint(parMaxDep), " entries=", uint(parEntries), " roots=", uint(parRts), "\n")
	parW, parCP, parCPC, parObjs, parMaxDep, parEntries, parRts = 0, 0, 0, 0, 0, 0, 0
	for i := range parDepthW {
		parDepthW[i] = 0
	}
}
