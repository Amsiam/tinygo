//go:build scheduler.threads && !(gc.immix && gcbarrier)

package runtime

// Only the Immix write barrier needs to know what a stopped thread was in the
// middle of (gc_immix_barrier.go); every other collector ignores it.
func gcOnThreadStop() {}
