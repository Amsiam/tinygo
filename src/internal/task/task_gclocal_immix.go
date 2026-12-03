//go:build scheduler.threads && gc.immix

package task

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
