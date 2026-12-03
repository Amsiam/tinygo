//go:build gc.lxr && !scheduler.threads

package runtime

import "unsafe"

//go:linkname lxrTaskStackDone internal/task.gcStackDone
func lxrTaskStackDone(stack unsafe.Pointer) { lxrStackDone(uintptr(stack)) }
