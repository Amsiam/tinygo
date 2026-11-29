//go:build gc.immix

package runtime

// The phases of a collection that -tags=gcphases times (gc_immix_phase_on.go).
const (
	phaseRoots      = iota // set up, stop the world, scan stacks and globals
	phaseMark              // drain the mark stack (full collections only)
	phaseEpochRoots        // RC: increment the objects roots hit
	phaseEpochLog          // RC: process the log (increments, promotion)
	phaseEpochDec          // RC: queue the decrements (previous roots, old values)
	phaseFinalizers        // finalizer scan and RC fix-up (full collections only)
	phaseThreads           // fold per-thread allocator state
	phaseSweep             // sweep every block
	phaseEpochEnd          // barrier epoch end (pre-log, reset bits and log)
	phaseResume            // resume the world
	phaseLogScan           // RC: the loop over the log entries
	phasePromote           // RC: scanning the fields of promoted objects
	phaseDrain             // RC: apply the queued decrements in the pause (lazy ones come after it)
	phaseCount
)

// Event counters of the profile.
const (
	cntEntries       = iota // log entries processed
	cntPromoted             // objects promoted
	cntDied                 // objects that died
	cntWords                // words looked at while scanning fields
	cntPointers             // pointer words that led to findObject
	cntBlocksYoung          // count-only: blocks handled because a thread allocated into them
	cntBlocksDirty          // count-only: blocks handled only because an object in them died
	cntBlocksStale          // count-only: blocks that were already stale
	cntBlocksSkipped        // count-only: blocks left alone (neither young nor dirty)
	cntStuck                // objects whose count became sticky
	cntTraceFreed           // objects a full trace freed although their count was above 0
	cntCount
)
