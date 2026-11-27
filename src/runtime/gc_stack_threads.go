//go:build scheduler.threads

package runtime

import "internal/task"

func gcMarkReachable() {
	task.GCStopWorldAndScan()
}

// Scan globals inside the stop-the-world phase. Called from the STW
// implementation in the internal/task package.
//
//go:linkname gcScanGlobals internal/task.gcScanGlobals
func gcScanGlobals() {
	markGlobals()
}

// Function called from assembly with all registers pushed, to actually scan the
// stack.
//
//go:export tinygo_scanstack
func scanstack(sp uintptr) {
	markRoots(sp, task.StackTop())
}

// Called by internal/task on every thread the collector stopped, on that thread.
//
//go:linkname gcThreadStopped internal/task.gcThreadStopped
func gcThreadStopped() {
	gcOnThreadStop()
}

func gcResumeWorld() {
	task.GCResumeWorld()
}
