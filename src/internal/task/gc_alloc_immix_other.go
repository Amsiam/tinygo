//go:build gc.immix && !scheduler.threads

package task

// Without threads there is only one allocator, owned by the runtime.

func CurrentGCAlloc() *GCAlloc { return nil }

func ForEachGCAllocStopped(f func(*GCAlloc)) {}

func ForEachGCAlloc(f func(*GCAlloc)) {}

// No other thread can stop this one.
func EnterNoStop() *GCAlloc  { return nil }
func LeaveNoStop(a *GCAlloc) {}
