//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace && !gcstats

package runtime

func lxrReportPause(start, drained, roots, logs, promote, decs, trace, end int64, entries uint64) {}
