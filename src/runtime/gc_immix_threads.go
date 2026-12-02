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
