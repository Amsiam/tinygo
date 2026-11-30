//go:build gc.immix && gcphases

package runtime

// Pause profile (-tags=gcphases). Times the phases of a collection with nanotime
// and prints, after every collection, one line with its pause (from the start of
// runGC to the world resumed) and one with the running totals, so the last totals
// line a program prints is its total. It exists to find out where a pause goes
// (PROGRESS.md, step 4.5) and to report what LXR's Table 7 reports (pause
// percentiles, barrier rate, reclamation split); it does not verify anything.
//
// For the lazy decrements (-gc=lxr) it also reports: on the pause line, the
// decrements still queued when the collection, or the failed allocation before
// it, started to apply them (left); the time of every batch an allocation applied
// ("gc batches: ns="); a failed allocation that applied what was queued and then
// found room without a collection ("gc alloc-finish:"); and, whenever the queue
// empties outside a collection, the deaths so far ("gc lazy: died="), which the
// totals of the last pause do not include.

var (
	phaseTotal [phaseCount]int64 // nanoseconds
	phaseCnts  [cntCount]uint64
	phaseLeft  int64 // when the work the next pause waits for started, 0 if none
	phaseBegin int64
	phaseLast  int64
	phaseGCs   uint64
	phaseFulls uint64

	phaseLeftN   uintptr         // decrements that were queued when that work started
	phaseBatchNs [1 << 12]uint64 // times of the batches not printed yet
	phaseBatchN  uintptr
)

// phaseLeftover marks the start of finishing the pending lazy decrements, which the
// next pause may wait for; queued is how many there are. A failed allocation
// finishes them and then may collect, and a collection finishes them first; the
// pause line reports the time from the first of the two to the pause as left_us,
// apart from the pause.
func phaseLeftover(queued uintptr) {
	if phaseLeft == 0 {
		phaseLeft = nanotime()
	}
	phaseLeftN += queued
}

// phaseAllocated runs when a slow-path allocation found room. If it had finished
// the pending decrements first, no collection followed, and it waited for them.
func phaseAllocated() {
	if phaseLeft != 0 {
		print("gc alloc-finish: ns=", nanotime()-phaseLeft, " left=", uint(phaseLeftN), "\n")
		phaseLeft, phaseLeftN = 0, 0
		phaseEmptied()
	}
}

// phaseBatchStart and phaseBatchEnd time a batch of lazy decrements, which the
// allocation that applies it waits for.
func phaseBatchStart() int64 { return nanotime() }

func phaseBatchEnd(start int64) {
	ns := uint64(nanotime() - start)
	if phaseBatchN == uintptr(len(phaseBatchNs)) {
		phasePrintBatches()
	}
	phaseBatchNs[phaseBatchN] = ns
	phaseBatchN++
	if !rcWorkPending() {
		phaseEmptied()
	}
}

// phaseEmptied prints, once the queue is empty outside a collection, what would be
// lost if the program ended before the next pause.
func phaseEmptied() {
	phasePrintBatches()
	print("gc lazy: died=", phaseCnts[cntDied], "\n")
}

// phasePrintBatches prints the batch times collected so far. They are not printed
// one by one: the runtime makes a system call for every byte it prints.
func phasePrintBatches() {
	if phaseBatchN == 0 {
		return
	}
	print("gc batches: ns=")
	for i := uintptr(0); i < phaseBatchN; i++ {
		if i != 0 {
			print(",")
		}
		print(phaseBatchNs[i])
	}
	println()
	phaseBatchN = 0
}

func phaseStart() {
	phaseLast = nanotime()
	phaseBegin = phaseLast
}

func cnt(i int, n uint64) { phaseCnts[i] += n }

func phase(i int) {
	now := nanotime()
	phaseTotal[i] += now - phaseLast
	phaseLast = now
}

// phaseEnd runs when the world has resumed.
func phaseEnd() {
	phase(phaseResume)
	phaseGCs++
	full := 0
	if !rcByCounts {
		phaseFulls++
		full = 1
	}
	phasePrintBatches() // those since the last collection
	print("gc pause: us=", (phaseLast-phaseBegin)/1000, " full=", full, " cause=", gcCauseNames[gcCause],
		" left_us=", (phaseBegin-phaseLeft)/1000, " left=", uint(phaseLeftN), "\n")
	phaseLeft, phaseLeftN = 0, 0
	print("gc phases: n=", phaseGCs, " full=", phaseFulls)
	var total int64
	for i, name := range [...]string{"roots", "mark", "eroots", "elog", "edec", "fin", "threads", "sweep", "eend", "resume", "logscan", "promote", "drain"} {
		print(" ", name, "=", phaseTotal[i]/1000)
		total += phaseTotal[i]
	}
	print(" total_us=", total/1000)
	for i, name := range [...]string{"entries", "promoted", "died", "words", "ptrs", "bYoung", "bDirty", "bStale", "bSkip", "stuck", "traceFreed"} {
		print(" ", name, "=", phaseCnts[i])
	}
	print(" allocs=", gcMallocs)
	println()
}
