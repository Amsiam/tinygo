//go:build scheduler.tasks && lxr_pinstudy

package task

import "unsafe"

// For the pinning study (runtime/gc_lxr_pinstudy.go, T-064): it finds the Task objects in the heap and
// bounds each goroutine stack by its saved stack pointer.

// StudyTaskSize is the size of a Task.
const StudyTaskSize = unsafe.Sizeof(Task{})

// StudyCanary is the word at the lowest address of every goroutine stack.
const StudyCanary = stackCanary

// StudyStack reads, without checking anything, what a Task at p would hold: the saved stack pointer and
// the lowest address of its stack. The caller checks that low is a stack holding StudyCanary.
func StudyStack(p unsafe.Pointer) (sp, low uintptr) {
	t := (*Task)(p)
	return t.state.sp, uintptr(unsafe.Pointer(t.state.canaryPtr))
}
