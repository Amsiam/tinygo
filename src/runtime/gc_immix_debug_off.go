//go:build gc.immix && !gcdebug

package runtime

const (
	gcVerify         = false
	gcStressInterval = 0
	gcStats          = false
)
