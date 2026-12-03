//go:build gc.lxr && (scheduler.tasks || scheduler.cores)

package task

import "unsafe"

// finishStack tells the garbage collector that this stack will never be resumed.
func finishStack(t *Task) { gcStackDone(unsafe.Pointer(t.state.canaryPtr)) }

// gcStackDone is implemented by the runtime (gc_lxr_single.go).
func gcStackDone(stack unsafe.Pointer)
