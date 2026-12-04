//go:build gc.immix && !scheduler.threads

package runtime

// With a single thread of execution (the tasks scheduler, or none) the allocator state is a global.

var immixSingle immixThread

func immixLocal() *immixThread { return &immixSingle }

func immixRegisterBoot() {
	immixSingle.next = immixRegistry
	immixRegistry = &immixSingle
}

func immixLogState() *immixThread { return &immixSingle }

// With one thread of execution nothing can be inside the barrier while the collector runs.
func immixAfterFlush() {}

const immixThreads = false

// Without threads a collection runs only on the allocating goroutine: no no-stop sections.
func immixEnter(th *immixThread)      {}
func immixLeave(th *immixThread)      {}
func immixBindThread(th *immixThread) {}

const immixThreadPad = 0
