//go:build gc.immix && gcdebug

package runtime

// Debug build (-tags=gcdebug): verify the heap after every collection, force a
// collection every 64 allocations and print one line per collection. A small budget
// for the batches of lazy decrements (-gc=lxr) spreads them out and leaves some to
// the next collection.
const (
	gcVerify         = true
	gcStressInterval = 64
	gcStats          = true
	gcLazyBudget     = 32
)
