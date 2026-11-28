//go:build gc.immix && !gcphases

package runtime

// Without -tags=gcphases the phase timers compile to nothing.

func phaseStart() {}
func phase(i int) {}
func phaseEnd()   {}
