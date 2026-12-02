//go:build none

// This file is included in the build for -gc=immix, despite the //go:build line above.
//
// Thread-local state for the Immix collector (-gc=immix); see gc_immix.go.
// S1/S2: only a probe exists to exercise the build plumbing; the per-thread
// allocator arrives in step S3.

#include <stdint.h>

static __thread uintptr_t immix_thread_probe;

uintptr_t tinygo_immix_thread_probe(void) {
    return (uintptr_t)&immix_thread_probe;
}
