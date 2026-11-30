//go:build gc.immix && gcbarrier && gc.lxr && gctesthooks

package runtime

// Test-only hooks (-tags=gctesthooks) for the tests of the lazy decrements
// (-gc=lxr). They run collections and batches of lazy work at points the test
// chooses, so that the program's steps and the collector's work happen in the same
// order in every run. The test reaches them with go:linkname.

// lxrTestCollect runs a collection of the kind the policy picks and reports whether
// it frees by counts. Such a one leaves its decrements for later, in a debug build
// too, where every other one would keep them in the pause.
func lxrTestCollect() bool {
	gcLock.Lock()
	if rcCountOnlyN%2 == 1 {
		rcCountOnlyN++ // the next collection that frees by counts is then odd: lazy
	}
	runGC()
	countOnly := rcByCounts
	gcLock.Unlock()
	rcWorkerWake()
	return countOnly
}

// lxrTestWorker switches the worker that applies the lazy decrements (step S4) on or
// off. The tests that need the decrements to wait for them switch it off.
func lxrTestWorker(on bool) {
	gcLock.Lock()
	rcWorkerOff = !on
	gcLock.Unlock()
}

// lxrTestBatch does about budget units of the pending lazy decrements, as an
// allocation slow path does, and reports whether some are still pending.
func lxrTestBatch(budget uint64) bool {
	gcLock.Lock()
	if rcLazy {
		rcLazyWork(budget)
	}
	pending := rcLazy
	gcLock.Unlock()
	return pending
}

// lxrTestPending returns the number of decrements still queued.
func lxrTestPending() uintptr {
	gcLock.Lock()
	n := decN
	gcLock.Unlock()
	return n
}

// lxrTestSetBudget sets the budget of the batches allocation slow paths do and
// returns the old one. With 0 they do nothing; an allocation that finds no room
// still finishes the pending decrements.
func lxrTestSetBudget(budget uint64) uint64 {
	gcLock.Lock()
	old := rcBatchBudget
	rcBatchBudget = budget
	gcLock.Unlock()
	return old
}

var testSweeps uint64

// testNoteSweep counts the blocks the allocator swept lazily.
func testNoteSweep() { testSweeps++ }

// lxrTestSweeps returns the number of blocks swept lazily so far.
func lxrTestSweeps() uint64 {
	gcLock.Lock()
	n := testSweeps
	gcLock.Unlock()
	return n
}

// lxrTestStale returns the number of blocks waiting for a lazy sweep.
func lxrTestStale() int {
	gcLock.Lock()
	n := 0
	for b := uintptr(0); b < heapBlocks; b++ {
		if blockStateOf(b) == blockStale {
			n++
		}
	}
	gcLock.Unlock()
	return n
}

var testSweepPending bool

// rcSkipStale reports whether the allocator leaves stale blocks alone (nextBlockWith).
func rcSkipStale() bool { return rcWorkPending() && !testSweepPending }

// lxrTestSweepPending lets the allocator sweep stale blocks while decrements are
// pending again, as before step S3.3, so that the test of rule R3 can build its
// situation. The rule still holds, but without this nothing reaches it.
func lxrTestSweepPending(on bool) {
	gcLock.Lock()
	testSweepPending = on
	gcLock.Unlock()
}
