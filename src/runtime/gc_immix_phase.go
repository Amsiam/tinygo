//go:build gc.immix

package runtime

// The phases of a collection that -tags=gcphases times (gc_immix_phase_on.go).
const (
	phaseRoots      = iota // set up, stop the world, scan stacks and globals
	phaseMark              // drain the mark stack (full collections only)
	phaseEpochRoots        // RC: increment the objects roots hit
	phaseEpochLog          // RC: process the log (increments, promotion)
	phaseEpochDec          // RC: decrements, dead objects
	phaseFinalizers        // finalizer scan and RC fix-up (full collections only)
	phaseThreads           // fold per-thread allocator state
	phaseSweep             // sweep every block
	phaseEpochEnd          // barrier epoch end (pre-log, reset bits and log)
	phaseResume            // resume the world
	phaseCount
)
