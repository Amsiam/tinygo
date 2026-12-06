//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace && gcstats

package runtime

// lxrReportPause prints where the time of a pause went, one line per pause:
//
//	LXRPAUSE n total roots logs promote decrements trace sweep entries promoted killed freed_by_trace live_kb heap_kb drain slices slice_total slice_max traces_done traces_abandoned trace_phase stuck
//
// "stuck" is cumulative: counting increments that made a count stuck (T-065).
//
// "drain" is the work the slices left, done at the start of the pause (inside "total"); the last three
// describe the slices since the previous pause (not inside "total"): their number, total and longest
// duration in microseconds.
//
// Times are in microseconds. "decrements" includes freeing the dead; "sweep" includes retiring the
// allocator's holes. The line is printed after the pause has been timed.
func lxrReportPause(start, drained, roots, logs, promote, decs, trace, end int64, entries uint64) {
	print("LXRPAUSE ", gcNumGC, " ", (end-start)/1000, " ", (roots-drained)/1000, " ", (logs-roots)/1000, " ",
		(promote-logs)/1000, " ", (decs-promote)/1000, " ", (trace-decs)/1000, " ", (end-trace)/1000, " ", entries, " ",
		uint64(lxrNPromoted), " ", uint64(lxrNKilled), " ", uint64(lxrNTraceFreed), " ", immixLiveBytes>>10, " ",
		uint64(immixTop)<<(immixBlockShift-10), " ", (drained-start)/1000, " ", uint64(lxrSlices), " ",
		lxrSliceTotal/1000, " ", lxrSliceMax/1000, " ", uint64(lxrNTraces), " ", uint64(lxrNAbandoned), " ", lxrTPhase, " ", uint64(lxrNStuck), "\n")
	lxrSlices, lxrSliceTotal, lxrSliceMax = 0, 0, 0
	lxrNTraceFreed = 0
}
