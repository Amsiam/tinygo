//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none) && !lxr_trace && gcstats

package runtime

// lxrReportPause prints where the time of a pause went, one line per pause:
//
//	LXRPAUSE n total roots logs promote decrements trace sweep entries promoted killed freed_by_trace live_kb heap_kb
//
// Times are in microseconds. "decrements" includes freeing the dead; "sweep" includes retiring the
// allocator's holes. The line is printed after the pause has been timed.
func lxrReportPause(start, roots, logs, promote, decs, trace, end int64, entries uint64) {
	print("LXRPAUSE ", gcNumGC, " ", (end-start)/1000, " ", (roots-start)/1000, " ", (logs-roots)/1000, " ",
		(promote-logs)/1000, " ", (decs-promote)/1000, " ", (trace-decs)/1000, " ", (end-trace)/1000, " ", entries, " ",
		uint64(lxrNPromoted), " ", uint64(lxrNKilled), " ", uint64(lxrNTraceFreed), " ", immixLiveBytes>>10, " ",
		uint64(immixTop)<<(immixBlockShift-10), "\n")
	lxrNTraceFreed = 0
}
