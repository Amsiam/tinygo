//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none) && !lxr_trace

package runtime

// Hooks for bench/tests/lxrtrace (reached with go:linkname; unused ones are removed by the linker). They
// let a test run pauses and the sliced trace one step at a time, so that each rule of design L3 s3 can be
// provoked at a known point (T-066). Run such a test with GOGC=off, so that no pause is paced.
//
// Stacks are scanned conservatively, and the frames of a pause reuse stack memory that earlier calls left
// pointers in: a slot the pause has not written yet would hold a stale pointer, and a stale pointer to the
// object under test would hide the bug the test is looking for. So every hook does its work through
// lxrTestRun, which leaves no stale word behind.

import "unsafe"

// lxrManual stops slices: pending decrements and trace work wait for the hooks or the next pause.
var lxrManual bool

func lxrTestManual() { lxrManual = true }

// lxrTestRun runs f with gcLock held, below a zeroed frame that covers the dead frames of earlier calls
// next to this one, and zeroes what f left below the stack pointer afterwards.
//
//go:noinline
func lxrTestRun(f func()) {
	var pad [512]uintptr
	lxrTestKeep(&pad)
	gcLock.Lock()
	f()
	gcLock.Unlock()
	sp := getCurrentStackPointer()
	obj, kind := immixResolve(sp)
	if obj == 0 {
		// not on a goroutine stack in the heap (-scheduler=none): the stale words could not be cleared and
		// the test would prove nothing
		runtimeFatal("lxr test hooks: run with -scheduler=tasks")
	}
	_, payload, _ := lxrPayload(obj, kind)
	// 64: the frame of memzero (a call to memset, which uses none); the first word of a goroutine stack is
	// its canary
	if end := sp - 64; end > payload+8 {
		memzero(unsafe.Pointer(payload+8), end-payload-8)
	}
}

//go:noinline
func lxrTestKeep(p *[512]uintptr) { p[0] = 1 }

var lxrTestStartTrace bool

func lxrTestPauseNow() {
	immixCollect()
	if lxrTestStartTrace && lxrTPhase == lxrTOff {
		lxrTStart() // nothing ran since the pause: its roots are still lxrRootsOld
	}
}

// lxrTestPause runs a paced pause; with start, a sliced trace begins at its end (if none is running), as
// it would when lxrTraceDue holds there.
func lxrTestPause(start bool) {
	lxrTestStartTrace = start
	lxrTestRun(lxrTestPauseNow)
}

// lxrTestDrain applies every pending decrement and frees what reaches zero, as slices would.
func lxrTestDrain() { lxrTestRun(lxrTestDrainNow) }

func lxrTestDrainNow() { lxrDrain(0) }

// lxrTestMarkAll runs marking until no marking work is left (finishing begins at the next pause).
func lxrTestMarkAll() { lxrTestRun(lxrTestMarkNow) }

func lxrTestMarkNow() {
	for lxrTPhase == lxrTMarking {
		if lxrTScan.obj != 0 {
			lxrTScanStep()
			continue
		}
		e, ok := lxrTWork.pop()
		if !ok {
			return
		}
		lxrTBeginScan(e&^(immixGranule-1), e&(immixGranule-1))
	}
}

// lxrTestFinish runs the finishing phase to its end.
func lxrTestFinish() { lxrTestRun(lxrTestFinishNow) }

func lxrTestFinishNow() {
	if lxrTPhase == lxrTFinishing {
		lxrTStep(1 << 62)
	}
}

func lxrTestPhase() int                   { return int(lxrTPhase) }
func lxrTestMarked(p unsafe.Pointer) bool { return lxrTIsMarked(uintptr(p)) }
func lxrTestTraces() (done, abandoned uintptr) {
	return lxrNTraces, lxrNAbandoned
}
