//go:build gc.immix && scheduler.threads

package task

type gcData struct {
	alloc GCAlloc
}

func (gcd *gcData) swap() {}

// CurrentGCAlloc returns the allocator state of the calling thread, or nil if
// the thread has no task yet (very early during startup).
func CurrentGCAlloc() *GCAlloc {
	t := (*Task)(tinygo_task_current())
	if t == nil {
		return nil
	}
	return &t.gcData.alloc
}

// ForEachGCAllocStopped calls f for every thread. It must only be used while
// the world is stopped, where activeTaskLock is already held by the collector.
//
//go:noheap
func ForEachGCAllocStopped(f func(*GCAlloc)) {
	for t := activeTasks; t != nil; t = t.state.QueueNext {
		f(&t.gcData.alloc)
	}
}

// ForEachGCAlloc is like ForEachGCAllocStopped but can be used at any time.
func ForEachGCAlloc(f func(*GCAlloc)) {
	activeTaskLock.Lock()
	for t := activeTasks; t != nil; t = t.state.QueueNext {
		f(&t.gcData.alloc)
	}
	activeTaskLock.Unlock()
}

//export tinygo_task_block_gc_signal
func tinygo_task_block_gc_signal()

//export tinygo_task_unblock_gc_signal
func tinygo_task_unblock_gc_signal()

// BlockGCSignal keeps the collector from stopping the calling thread until
// UnblockGCSignal. The stop is delayed, not lost.
func BlockGCSignal() { tinygo_task_block_gc_signal() }

func UnblockGCSignal() { tinygo_task_unblock_gc_signal() }
