//go:build gc.immix && !(gcbarrier && gc.lxr && gctesthooks)

package runtime

// Without -tags=gctesthooks nothing counts lazy sweeps.
func testNoteSweep() {}

// rcSkipStale reports whether the allocator leaves stale blocks alone (nextBlockWith).
func rcSkipStale() bool { return rcWorkPending() }
