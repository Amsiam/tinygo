//go:build gc.immix && gcbarrier && gccheckdelay

package runtime

import "sync/atomic"

// Experiment only (-tags=gccheckdelay): spin for a while between the barrier and
// the store it guards. A thread stopped by the collector in that window stores
// into an object that the collector has already marked unlogged, which the
// coverage checker reports. Widening the window makes that visible, which shows
// whether reported misses come from this race or from stores without a barrier.
var barrierDelaySink uint64

//go:noinline
func barrierDelay() {
	for i := 0; i < 300; i++ {
		atomic.AddUint64(&barrierDelaySink, 1)
	}
}
