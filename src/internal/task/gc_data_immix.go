//go:build gc.immix

package task

// gcData holds the garbage collector's per-task state. The Immix collector keeps a pointer to its
// thread-local allocator here (see runtime/gc_immix_threads.go); the other schedulers only use one
// thread and keep that state in a global.
type gcData struct {
	local uintptr
}

func (gcd *gcData) swap() {
}
