//go:build gc.immix && gcbarrier && gc.lxr && !gcnosatb && gctesthooks

package runtime

// Test-only hooks for the concurrent trace (on unless -tags=gcnosatb; with gctesthooks), reached by
// the tests with go:linkname. They decide when a trace starts and how far it goes,
// so that the program's steps and the trace's work happen in the same order in
// every run.

// lxrTestSatbAuto switches the start of a trace at every count-only pause on or
// off. With it off, lxrTestSatbArm starts one.
func lxrTestSatbAuto(on bool) {
	gcLock.Lock()
	satbAuto = on
	gcLock.Unlock()
}

// lxrTestSatbArm makes the next count-only pause start a trace.
func lxrTestSatbArm() {
	gcLock.Lock()
	satbArm = true
	gcLock.Unlock()
}

// lxrTestSatbSlice scans marked objects, about budget words of them, and reports
// whether some are left.
func lxrTestSatbSlice(budget int) bool {
	gcLock.Lock()
	pending := satbSlice(budget)
	gcLock.Unlock()
	return pending
}

// lxrTestSatbState reports whether a trace is in progress and how many marked
// objects wait to be scanned.
func lxrTestSatbState() (active bool, pending uintptr) {
	gcLock.Lock()
	active, pending = satbActive, satbTop
	gcLock.Unlock()
	return
}

// lxrTestSatbReport returns the counters: traces started, completed and cancelled;
// objects the snapshot check (A) looked at and found unmarked; objects the check at
// the end (B) looked at and found unmarked.
func lxrTestSatbReport() (started, completed, cancelled, checkedA, badA, checkedB, badB uint64) {
	gcLock.Lock()
	started, completed, cancelled = satbStarted, satbCompleted, satbCancelled
	checkedA, badA, checkedB, badB = satbCheckedA, satbBadA, satbCheckedB, satbBadB
	gcLock.Unlock()
	return
}

// lxrTestSatbPolicy lets the growth and sticky rules start a trace (the default) or
// not, so that a test decides what runs.
func lxrTestSatbPolicy(on bool) {
	gcLock.Lock()
	satbPolicy = on
	gcLock.Unlock()
}

// lxrTestSatbFreed returns what traces reclaimed so far.
func lxrTestSatbFreed() (objects, bytes uint64) {
	gcLock.Lock()
	objects, bytes = satbFreedObjs, satbFreedBytes
	gcLock.Unlock()
	return
}
