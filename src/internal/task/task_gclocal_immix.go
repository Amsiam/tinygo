//go:build scheduler.threads && gc.immix

package task

import "sync/atomic"

// GCLocal returns the slot reserved for the garbage collector's thread-local state in the calling
// thread's task, or nil if the thread has no task yet (before Init).
func GCLocal() *uintptr {
	t := (*Task)(tinygo_task_current())
	if t == nil {
		return nil
	}
	return &t.gcData.local
}

// GCLocalSlot returns the same slot for a given task.
func (t *Task) GCLocalSlot() *uintptr { return &t.gcData.local }

// gcThreadExit is called when a task is removed from the active list. Implemented by the runtime
// (gc_immix_threads.go); it returns the thread's allocator state to the collector.
func gcThreadExit(t *Task)

// gcBeforeStop is called by GCStopWorldAndScan with activeTaskLock held, before any thread is stopped.
// Implemented by the runtime (gc_immix_threads.go).
func gcBeforeStop()

// gcPauseCount returns the number of collections so far (runtime, gc_immix_threads.go).
func gcPauseCount() uint32

// gcPlantAfterExit is the planted touch TINYGO_LXR_PLANT=71 (and 72) of the T-071 test (design L3-thread-exit s2):
// an exited thread keeps reading its task until two more collections have run, as any code after the
// unlink would. It fails if the task was freed meanwhile (poisoned or reused).
func gcPlantAfterExit(t *Task) {
	if (lxrPlant != 71 && lxrPlant != 72) || t.state.id%16 != 0 {
		return
	}
	id := t.state.id
	n := gcPauseCount()
	for i := 0; i < 2000000 && gcPauseCount()-n < 2; i++ {
		if t.state.id != id {
			plantFreed()
		}
		Yield()
	}
	if t.state.id != id {
		plantFreed()
	}
}

var plantFreedOnce uint32

// plantFreed reports the freed task from one thread only (several at once would interleave the message).
func plantFreed() {
	if atomic.SwapUint32(&plantFreedOnce, 1) == 0 {
		runtimeFatal("lxr: an exited task was freed while its thread still ran")
	}
	for {
		Yield()
	}
}

// gcPlantDropExiting is the planted bug TINYGO_LXR_PLANT=72 of the T-071 test: exiting tasks are dropped
// before their threads are done with them (the behaviour before T-071).
func gcPlantDropExiting() bool { return lxrPlant == 72 }
