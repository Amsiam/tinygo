//go:build gc.immix && gcphases

package runtime

// Pause profile (-tags=gcphases). Times the phases of a collection with nanotime
// and prints the running totals every phaseReportEvery collections, so the last
// line a program prints is its total. It exists to find out where a pause goes
// (PROGRESS.md, step 4.5); it does not verify anything and is cheap enough to
// leave the program's behavior alone.

const phaseReportEvery = 8

var (
	phaseTotal [phaseCount]int64 // nanoseconds
	phaseCnts  [cntCount]uint64
	phaseLast  int64
	phaseGCs   uint64
	phaseFulls uint64
)

func phaseStart() { phaseLast = nanotime() }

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
	if !rcByCounts {
		phaseFulls++
	}
	if phaseGCs%phaseReportEvery != 0 {
		return
	}
	print("gc phases: n=", phaseGCs, " full=", phaseFulls)
	var total int64
	for i, name := range [...]string{"roots", "mark", "eroots", "elog", "edec", "fin", "threads", "sweep", "eend", "resume", "logscan", "promote", "dead"} {
		print(" ", name, "=", phaseTotal[i]/1000)
		total += phaseTotal[i]
	}
	print(" total_us=", total/1000)
	for i, name := range [...]string{"entries", "promoted", "died", "words", "ptrs"} {
		print(" ", name, "=", phaseCnts[i])
	}
	println()
}
