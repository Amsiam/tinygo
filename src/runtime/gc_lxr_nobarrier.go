//go:build gc.immix && !(gc.lxr && (gc.barrier.check || gc.barrier.full))

package runtime

func lxrPublishBarrier() {}
