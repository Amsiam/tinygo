//go:build gc.lxr && gc.barrier.full && !((scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace)

package runtime

// The tracing collector has no use for a log entry beyond ending the epoch.
func lxrApplyEntry(e lxrEntry) { lxrBitSet(&lxrUnlog, e.slot&^1) }
