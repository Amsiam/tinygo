//go:build !(gc.lxr && gc.barrier.full && scheduler.tasks && lxr_pinstudy && !lxr_trace)

package runtime

import "unsafe"

// The pinning study (gc_lxr_pinstudy.go) is off: its hooks are empty.

const pinStudyOn = false

var psCapturing bool

func pinStudyCapture()             {}
func pinStudyCaptureSP(sp uintptr) {}
func pinStudyYoung(e uintptr)      {}
func pinStudyMap(m unsafe.Pointer) {}
func pinStudySample()              {}
