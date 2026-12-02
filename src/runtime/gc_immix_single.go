//go:build gc.immix && !scheduler.threads

package runtime

// With a single thread of execution (the tasks scheduler, or none) the allocator state is a global.

var immixSingle immixThread

func immixLocal() *immixThread { return &immixSingle }

func immixRegisterBoot() {
	immixSingle.next = immixRegistry
	immixRegistry = &immixSingle
}
