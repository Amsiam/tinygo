//go:build gcstats

package runtime

// Pause measurements for the block collectors (-gc=conservative / -gc=precise),
// enabled with -tags=gcstats. Records are kept in a static array because the
// collector must not allocate. A program prints them by calling gcPauseReport
// through //go:linkname gcPauseReport runtime.gcPauseReport.
//
// Per collection: markNs is the time from the start of runGC until the world is
// resumed (the stop-the-world pause, including stopping threads); sweepNs is the
// sweep that follows (other threads run, allocators still wait on gcLock).

type gcStatsRec struct {
	startNs int64
	markNs  int64
	sweepNs int64
}

const gcStatsMax = 1 << 16

var (
	gcStatsRecs    [gcStatsMax]gcStatsRec
	gcStatsCount   int
	gcStatsDropped int
)

func gcStatsNow() int64 { return nanotime() }

func gcStatsRecord(start, markDone, end int64) {
	if gcStatsCount >= gcStatsMax {
		gcStatsDropped++
		return
	}
	gcStatsRecs[gcStatsCount] = gcStatsRec{startNs: start, markNs: markDone - start, sweepNs: end - markDone}
	gcStatsCount++
}

// gcPauseReport prints one line per collection:
// GCSTAT,<index>,<start_ns>,<mark_pause_ns>,<sweep_ns>
func gcPauseReport() {
	for i := 0; i < gcStatsCount; i++ {
		r := gcStatsRecs[i]
		println("GCSTAT,", i, ",", r.startNs, ",", r.markNs, ",", r.sweepNs)
	}
	if gcStatsDropped > 0 {
		println("GCSTAT_DROPPED,", gcStatsDropped)
	}
}
