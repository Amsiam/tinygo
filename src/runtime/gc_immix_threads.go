//go:build gc.immix && scheduler.threads

package runtime

import (
	"internal/task"
	"sync/atomic"
	"unsafe"
)

// With the threads scheduler every goroutine is an OS thread with its own allocator state. The
// state lives outside the collected heap; the task struct only holds a pointer to it (see
// internal/task/gc_data_immix.go).

// immixThreads: other threads run while one collects (design L2-rc-threads).
const immixThreads = true

// immixBoot is used by allocations that happen before the main task exists. There are none in
// practice (task.Init runs right after initHeap), it only makes alloc total.
var immixBoot immixThread

func immixRegisterBoot() {
	immixBoot.next = immixRegistry
	immixRegistry = &immixBoot
}

func immixLocal() *immixThread {
	slot := task.GCLocal()
	if slot == nil {
		return &immixBoot
	}
	if p := *slot; p != 0 {
		return (*immixThread)(unsafe.Pointer(p))
	}
	return immixNewThread(slot)
}

// immixLogState returns the state whose barrier log the calling thread uses. It never creates one and so
// never takes gcLock: the barrier can run while the thread holds a lock that a collection needs (the
// scheduler's list of threads, when a goroutine exits). A thread without a state of its own, new or
// exiting, logs into immixBoot.
func immixLogState() *immixThread {
	if slot := task.GCLocal(); slot != nil && *slot != 0 {
		return (*immixThread)(unsafe.Pointer(*slot))
	}
	return &immixBoot
}

//go:linkname immixBeforeStop internal/task.gcBeforeStop
func immixBeforeStop() { lxrLockLogs() }

// immixAfterFlush releases what immixBeforeStop took.
func immixAfterFlush() { lxrUnlockLogs() }

// immixPauseCount is the collection count, for the planted touch of the T-071 test.
//
//go:linkname immixPauseCount internal/task.gcPauseCount
func immixPauseCount() uint32 { return atomic.LoadUint32(&gcNumGC) }

// immixThreadExit is called when a thread's task leaves the active list.
//
//go:linkname immixThreadExit internal/task.gcThreadExit
func immixThreadExit(t *task.Task) {
	local := t.GCLocalSlot()
	p := *local
	if p == 0 {
		return
	}
	task.GCUnbindNoStop(t)
	gcLock.Lock()
	immixRetire((*immixThread)(unsafe.Pointer(p)))
	gcLock.Unlock()
	*local = 0
}

// immixEnter and immixLeave bracket a no-stop section of the allocator (design L2-rc-threads s2): the GC
// stop signal is deferred while the thread is inside, and taken when it leaves. Nothing inside may take
// gcLock or block. The entry is an atomic read-modify-write, so that no load of the allocator's state is
// moved before it; the leave stores before it reads whether a stop is pending.
func immixEnter(th *immixThread) {
	if !immixNoStopOff {
		atomic.SwapUint32(&th.noStop, 1)
	}
}

func immixLeave(th *immixThread) {
	if !immixNoStopOff {
		atomic.StoreUint32(&th.noStop, 0)
		if atomic.LoadUint32(&th.stopPending) != 0 {
			task.GCNoStopLeft()
		}
	}
}

// immixBindThread points the calling thread's stop handler at the state's words: for a new state and a
// reused one (a reused state's words are the new thread's, review finding 5).
func immixBindThread(th *immixThread) { task.GCBindNoStop(&th.noStop, &th.stopPending) }

const immixThreadPad = 64
