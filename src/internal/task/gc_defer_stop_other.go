//go:build scheduler.threads && !gc.immix

package task

// Only the Immix collector's write barrier has sections that must not be stopped.
func gcDeferStop() bool { return false }
