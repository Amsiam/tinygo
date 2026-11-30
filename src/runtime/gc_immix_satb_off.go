//go:build gc.immix && gcbarrier && gc.lxr && !gcsatb

package runtime

// Without -tags=gcsatb there is no concurrent trace (step S5.1).

func initSatb()                    {}
func satbPending() bool            { return false }
func satbSlice(budget int) bool    { return false }
func satbPromoted(s uintptr)       {}
func satbDeath(s, e uintptr)       {}
func satbCancel()                  {}
func satbAtPause()                 {}
func satbMaybeStart()              {}
func satbAfterSweep()              {}
func satbChoose(why string) string { return why }

const satbBudget = 0
