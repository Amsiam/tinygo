//go:build gc.immix && gcbarrier && gc.lxr && gcfrag

package runtime

// A measurement of how fragmented the heap of -gc=lxr is (step S6.0, DESIGN.md
// section 14; Immix paper, section 5 on defragmentation). Selected with
// -tags=gcfrag; it verifies nothing and changes no decision.
//
// At the end of every collection, with the world stopped, it counts for every
// block that holds small objects which lines a live object touches, where "live"
// means a start bit and a count above 0. It records the blocks by occupancy, the
// free lines by the length of the hole they lie in, and what moving the blocks that
// are at most half full would cost and free. The line is printed after the world
// has resumed (printing in a pause can deadlock on printLock).
//
// In a count-only collection the lazy decrements may still be pending, so an
// object that has died but whose decrement is queued counts as live: the numbers
// then overstate the live space a little. The line says whether the collection was
// full, whose numbers are exact.

const (
	fragOcc   = 6 // occupancy classes: empty, up to 25%, 50%, 75%, under 100%, full
	fragHoles = 6 // hole classes: 1 line, 2, 3-4, 5-8, 9-31, 32 or more
)

type fragSampleT struct {
	full                   bool
	pending                bool // lazy decrements were still queued
	heap, free, large      uintptr
	occ                    [fragOcc]uintptr
	holes, holeLines       [fragHoles]uintptr
	evacBlocks, evacLive   uintptr // blocks at most half full, and the bytes their live objects fill
	evacLines, liveBytes   uintptr // lines those blocks would give back, live bytes in small blocks
	partialFree, usedLines uintptr
	markedLines            uintptr // after a full collection: lines the sweep marked (a check; at least usedLines)
}

var fragRec fragSampleT

func fragHoleClass(n uintptr) int {
	switch {
	case n == 1:
		return 0
	case n == 2:
		return 1
	case n <= 4:
		return 2
	case n <= 8:
		return 3
	case n < 32:
		return 4
	}
	return 5
}

// What the allocator gives up because of fragmentation, since the start of the
// program (under gcLock, like the allocator): the free bytes left at the end of a
// hole when the next request did not fit (tail; a bump allocator loses these even
// in a heap without fragmentation), the bytes of holes that were fetched and were
// too small for the request (skipped; only a fragmented heap does this), and the
// medium objects that went to the overflow block.
var fragTailBytes, fragSkipBytes, fragSkipHoles, fragOverflowObjs, fragOverflowBytes uint64

func fragTail(free, size uintptr) {
	if free != 0 && free < size {
		fragTailBytes += uint64(free)
	}
}

func fragSkip(free uintptr) { fragSkipBytes += uint64(free); fragSkipHoles++ }

func fragOverflow(size uintptr) { fragOverflowObjs++; fragOverflowBytes += uint64(size) }

// fragSample runs in the pause, after the collection's work.
func fragSample() {
	r := &fragRec
	*r = fragSampleT{full: !rcByCounts, heap: heapBlocks, pending: rcQueuedDecrements() != 0}
	var live [linesPerBlock]bool
	for b := uintptr(0); b < heapBlocks; b++ {
		switch blockStateOf(b) {
		case blockFree:
			r.free++
			continue
		case blockLargeHead, blockLargeTail:
			r.large++
			continue
		}
		for l := range live {
			live[l] = false
		}
		lo := b * granulesPerBlock
		hi := lo + granulesPerBlock - 1
		bytes := uintptr(0)
		for g := lo; g <= hi; {
			s, ok := bmNext(startBits, g, hi)
			if !ok {
				break
			}
			e, _ := bmNext(endBits, s, hi)
			if rcGet(rcTable, s) != 0 {
				bytes += (e + 1 - s) << granuleShift
				for l := (s - lo) >> (lineShift - granuleShift); l <= (e-lo)>>(lineShift-granuleShift); l++ {
					live[l] = true
				}
			}
			g = e + 1
		}
		used := uintptr(0)
		for l := range live {
			if live[l] {
				used++
			}
		}
		// The free lines of a block that is not empty lie in holes.
		run := uintptr(0)
		for l := 0; l <= linesPerBlock; l++ {
			if l < linesPerBlock && !live[l] {
				run++
				continue
			}
			if run != 0 && used != 0 {
				c := fragHoleClass(run)
				r.holes[c]++
				r.holeLines[c] += run
			}
			run = 0
		}
		switch {
		case used == 0:
			r.occ[0]++
		case used == linesPerBlock:
			r.occ[5]++
		default:
			r.occ[1+(used-1)*4/linesPerBlock]++
			r.partialFree += linesPerBlock - used
		}
		if r.full {
			for l := uintptr(0); l < linesPerBlock; l++ {
				if lineMark(b, l) != 0 {
					r.markedLines++
				}
			}
		}
		if used != 0 {
			r.usedLines += used
			r.liveBytes += bytes
			if used*2 <= linesPerBlock {
				r.evacBlocks++
				r.evacLive += bytes
				r.evacLines += linesPerBlock - used
			}
		}
	}
}

// fragPrint prints the recorded sample, after the world has resumed.
func fragPrint() {
	r := &fragRec
	print("gc frag: n=", gcNumGC, " full=", r.full, " pending=", r.pending, " heap=", uint(r.heap), " free=", uint(r.free), " large=", uint(r.large), " occ=")
	for i, v := range r.occ {
		if i != 0 {
			print(",")
		}
		print(uint(v))
	}
	print(" holes=")
	for i, v := range r.holes {
		if i != 0 {
			print(",")
		}
		print(uint(v))
	}
	print(" holelines=")
	for i, v := range r.holeLines {
		if i != 0 {
			print(",")
		}
		print(uint(v))
	}
	print(" tail=", uint(fragTailBytes), " skipped=", uint(fragSkipBytes), " skipholes=", uint(fragSkipHoles), " ovfobjs=", uint(fragOverflowObjs), " ovfbytes=", uint(fragOverflowBytes), " alloc=", uint(gcTotalAlloc))
	println(" usedlines=", uint(r.usedLines), " stat=", uint(liveBytes), " markedlines=", uint(r.markedLines), " live=", uint(r.liveBytes), " evacblocks=", uint(r.evacBlocks), " evaclive=", uint(r.evacLive), " evaclines=", uint(r.evacLines))
}
