//go:build gc.immix && !gcbarrier

package runtime

// Without -tags=gcbarrier the write barrier hooks compile to nothing.

const gcBarrier = false

func initBarrier()                   {}
func barrierHeapGrew()               {}
func barrierObjectLive(s, e uintptr) {}
func barrierObjectDead(s, e uintptr) {}
func barrierEpochEnd()               {}
