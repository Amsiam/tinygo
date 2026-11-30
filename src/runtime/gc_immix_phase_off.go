//go:build gc.immix && !gcphases

package runtime

// Without -tags=gcphases the phase timers compile to nothing.

func phaseLeftover(queued uintptr) {}
func phaseAllocated()              {}
func phaseBatchStart() int64       { return 0 }
func phaseBatchEnd(start int64)    {}
func phaseStart()                  {}
func phase(i int)                  {}
func cnt(i int, n uint64)          {}
func phaseEnd()                    {}
