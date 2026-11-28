//go:build gc.immix && scheduler.threads

package task

import "runtime/volatile"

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

// EnterNoStop marks the calling thread as not stoppable until LeaveNoStop. The
// write barrier brackets the few instructions between claiming a field and
// logging it with this pair: a thread stopped in between would leave a field
// marked as logged without an entry in the log (DESIGN.md section 3).
//
// A stop request that arrives meanwhile is delayed, not lost: the stop handler
// records it in Deferred and returns, and LeaveNoStop stops the thread. Both
// run on the same thread, so plain (volatile) accesses are enough; there is no
// system call on the common path. The first version blocked the signal with
// pthread_sigmask, which cost two system calls per logged store and made
// mapcache 2.6 times slower (PROGRESS.md, step 4.3b).
func EnterNoStop() *GCAlloc {
	a := CurrentGCAlloc()
	if a != nil {
		volatile.StoreUint32(&a.NoStop, 1)
	}
	return a
}

// LeaveNoStop ends the section begun by EnterNoStop (a is its result).
func LeaveNoStop(a *GCAlloc) {
	if a == nil {
		return
	}
	volatile.StoreUint32(&a.NoStop, 0)
	if volatile.LoadUint32(&a.Deferred) != 0 {
		volatile.StoreUint32(&a.Deferred, 0)
		// Serve the stop request that arrived inside the section: send the stop
		// signal to this thread. It is delivered before the call returns.
		tinygo_task_send_gc_signal(Current().state.thread)
	}
}

// gcDeferStop is called first by the stop handler. It reports that the thread is
// inside a no-stop section and that the handler must return without stopping.
func gcDeferStop() bool {
	a := CurrentGCAlloc()
	if a != nil && volatile.LoadUint32(&a.NoStop) != 0 {
		volatile.StoreUint32(&a.Deferred, 1)
		return true
	}
	return false
}
