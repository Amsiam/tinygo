//go:build gc.immix && !gcbarrier

package runtime

import "unsafe"

// Without -tags=gcbarrier the write barrier hooks (and the coverage checker,
// which needs the barrier) compile to nothing.

const gcBarrier = false

const gcCheck = false

func initBarrier()                   {}
func barrierHeapGrew()               {}
func barrierObjectLive(s, e uintptr) {}
func barrierObjectDead(s, e uintptr) {}
func barrierEpochEnd()               {}
func barrierSnapshot()               {}
func barrierCheck()                  {}

func checkRecordLayout(g uintptr, layout unsafe.Pointer) {}
func checkNotePending(addr, size uintptr)                {}
