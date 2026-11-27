//go:build gc.immix && gcbarrier && !gccheck

package runtime

import "unsafe"

// Without -tags=gccheck the coverage checker compiles to nothing.

const gcCheck = false

func initCheck()                                         {}
func barrierSnapshot()                                   {}
func barrierCheck()                                      {}
func checkRecordLayout(g uintptr, layout unsafe.Pointer) {}
func checkNotePending(addr, size uintptr)                {}
