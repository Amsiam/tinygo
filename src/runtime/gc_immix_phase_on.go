//go:build gc.immix && gcphases

package runtime

// Pause profile (-tags=gcphases). Times the phases of a collection with nanotime
// and prints, after every collection, one line with its pause (from the start of
// runGC to the world resumed) and one with the running totals, so the last totals
// line a program prints is its total. It exists to find out where a pause goes
// (PROGRESS.md, step 4.5) and to report what LXR's Table 7 reports (pause
// percentiles, barrier rate, reclamation split); it does not verify anything.

var (
	phaseTotal [phaseCount]int64 // nanoseconds
	phaseCnts  [cntCount]uint64
	phaseLeft  int64 // when the work the next pause waits for started, 0 if none
	phaseBegin int64
	phaseLast  int64
	phaseGCs   uint64
	phaseFulls uint64
)

// phaseLeftover marks the start of finishing the pending lazy decrements, which the
// next pause may wait for. A failed allocation finishes them and then may collect,
// and a collection finishes them first; the pause line reports the time from the
// first of the two to the pause as left_us, apart from the pause.
func phaseLeftover() {
	if phaseLeft == 0 {
		phaseLeft = nanotime()
	}
}

// phaseAllocated runs when a slow-path allocation found room: whatever it finished
// first did not lead to a collection.
func phaseAllocated() { phaseLeft = 0 }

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
	print("gc pause: us=", (phaseLast-phaseBegin)/1000, " full=", full, " cause=", gcCauseNames[gcCause],
		" left_us=", (phaseBegin-phaseLeft)/1000, "\n")
	phaseLeft = 0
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
