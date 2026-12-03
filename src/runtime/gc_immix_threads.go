//go:build gc.immix && scheduler.threads

package runtime

import (
	"internal/task"
	"unsafe"
)

// With the threads scheduler every goroutine is an OS thread with its own allocator state. The
// state lives outside the collected heap; the task struct only holds a pointer to it (see
// internal/task/gc_data_immix.go).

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

// immixThreadExit is called when a thread's task leaves the active list.
//
//go:linkname immixThreadExit internal/task.gcThreadExit
func immixThreadExit(t *task.Task) {
	local := t.GCLocalSlot()
	p := *local
	if p == 0 {
		return
	}
	gcLock.Lock()
	immixRetire((*immixThread)(unsafe.Pointer(p)))
	gcLock.Unlock()
	*local = 0
}
