//go:build gc.immix && !(gc.lxr && gc.barrier.full)

package runtime

// Only -gc=lxr -gc-barrier=full has barrier logs.

type lxrThreadLog struct{}

func lxrLockLogs() {}

func lxrFlushLogs() {}

func lxrUnlockLogs() {}
