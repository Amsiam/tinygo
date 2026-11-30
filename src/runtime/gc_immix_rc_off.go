//go:build gc.immix && !(gcbarrier && gc.lxr)

package runtime

// Without -gc=lxr the reference counting hooks compile to nothing.

const gcRC = false

// No count-only collections: every collection traces.
const rcByCounts, rcTraceOff, rcLazy = false, false, false

// No lazy decrements.
func rcWorkPending() bool             { return false }
func rcQueuedDecrements() uintptr     { return 0 }
func rcLazyBatch()                    {}
func rcFinishLazy()                   {}
func rcGrowAfterGC(freeBytes uintptr) { growAfterGC(freeBytes) }
func rcKeepMarks()                    {}
func rcSweepForVerify() bool          { return false }

func initRC()                {}
func rcRecordRoot(s uintptr) {}
func rcEpoch()               {}
func rcAfterFinalizers()     {}

func rcNotePrelog() {}

func scanPrecise(s, e uintptr) {}

func rcPointerWord(s, k uintptr) bool { return true }

func rcChooseKind()                      {}
func sweepBlockCounts(b uintptr) uintptr { return 0 }
func rcSweepBlock(b uintptr) uintptr     { return 0 }
func rcFullSweepBlock(b uintptr) uintptr { return sweepBlock(b) }
func rcBlockYoung(b uintptr)             {}
func rcBlockDirty(b uintptr)             {}
func zeroYoungLineMarks()                {}
func rcCheckHoleYoung(b uintptr)         {}
func rcVerifySwept(s uintptr)            {}
func rcVerifyUnlogged()                  {}
func lazySweepBlock(b uintptr)           {}
func sweepAllStale()                     {}
func rcStaleDead(s uintptr) bool         { return false }
func rcAfterSweep()                      {}
func rcHandOut(size uintptr)             {}
func rcSurvivalDue() bool                { return false }

const rcWhy = ""

func rcFinalizerRoots() {}

func sweepLive(s uintptr) bool { return bmGet(markBits, s) || bmGet(pinBits, s) }
