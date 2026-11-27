//go:build gc.immix && gcdebug

package runtime

// Debug build (-tags=gcdebug): verify the heap after every collection, force a
// collection every 64 allocations and print one line per collection.
const (
	gcVerify         = true
	gcStressInterval = 64
	gcStats          = true
)
