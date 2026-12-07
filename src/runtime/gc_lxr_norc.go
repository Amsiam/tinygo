//go:build gc.immix && !(gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace)

package runtime

// Every build but -gc=lxr -gc-barrier=full on a single thread of execution collects by tracing.
const lxrRCMode = false

const lxrPhaseOff = 0

var lxrPhase uint8

func lxrPause() {}

func lxrLogsDue() bool { return false }

func lxrVisit(slot, value uintptr) {}

func lxrHandOut(start, end uintptr) {}

func lxrStackDone(stack uintptr) {}

func lxrScanRunningStack(sp uintptr) {}

func lxrRequestTrace() {}

func lxrSlice() {}
