//go:build gc.immix && !gcphases

package runtime

// Without -tags=gcphases the phase timers compile to nothing.

func phaseLeftover()      {}
func phaseAllocated()     {}
func phaseStart()         {}
func phase(i int)         {}
func cnt(i int, n uint64) {}
func phaseEnd()           {}
