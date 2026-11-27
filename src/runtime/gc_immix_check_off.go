//go:build gc.immix && gcbarrier && !gccheck

package runtime

// Without -tags=gccheck the coverage checker compiles to nothing.

const gcCheck = false

func initCheck()       {}
func barrierSnapshot() {}
func barrierCheck()    {}
