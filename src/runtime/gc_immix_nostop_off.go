//go:build gc.immix && scheduler.threads && lxr_nostop_off

package runtime

// Measurement only (T-069): the allocator's no-stop sections cost nothing and protect nothing. Unsound
// under -gc=lxr on threads; the tracing collectors pin the threads' holes instead.
const immixNoStopOff = true
