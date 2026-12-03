//go:build !gc.lxr && (scheduler.tasks || scheduler.cores)

package task

// finishStack: only the reference counting collector wants to know that a goroutine's stack is dead.
func finishStack(t *Task) {}
