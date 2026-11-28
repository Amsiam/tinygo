//go:build gc.immix

package task

// GCAlloc is the per-thread allocator state of the Immix collector (see
// runtime/gc_immix.go). It lives here because the Task struct is the only
// per-thread storage the scheduler provides.
type GCAlloc struct {
	// Current hole: the owner bumps Ptr up to Limit without taking any lock.
	// HoleStart is the first byte of the hole; the collector reserves
	// [HoleStart, Limit) so a thread stopped in the middle of an allocation
	// never loses its half-registered object.
	Ptr, Limit, HoleStart uintptr

	// Block being searched for the next hole, and the next line to look at.
	Block, Line uintptr
	Active      bool

	// Statistics since the last collection, folded into the global counters
	// at every collection.
	Mallocs, RawBytes, Bytes uint64
	Stress                   uint64

	// The range this thread most recently passed through the write barrier,
	// copied from its thread-local variables when the collector stops it. See
	// barrierPrelog in runtime/gc_immix_barrier.go.
	PendingAddr, PendingSize uintptr

	// NoStop is set while the thread is inside the write barrier's slow path. A
	// stop request that arrives then is not served in the signal handler: it sets
	// Deferred, and the thread stops itself when it leaves the section.
	NoStop, Deferred uint32
}
