//go:build gc.immix && !gcdebug

package runtime

const (
	gcVerify         = false
	gcStressInterval = 0
	gcStats          = false

	// The work of one batch of lazy decrements (-gc=lxr, rcDrainDecrements).
	gcLazyBudget = 1024
)
