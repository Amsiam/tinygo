//go:build gc.immix && gcbarrier && !gccheckdelay

package runtime

func barrierDelay() {}
