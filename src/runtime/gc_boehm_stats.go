//go:build gc.boehm && gcstats

package runtime

// Pause records for the Boehm collector (-gc=boehm, the default on Linux/macOS/Windows), enabled with
// -tags=gcstats. bdwgc reports START and END of every collection; the pause recorded is START to END as
// seen by the allocating thread (other threads are stopped for about as long, because they are resumed
// right after the library call returns). The sweep field is left at zero. See gc_stats.go for the output.

//export tinygo_runtime_bdwgc_stats_init
func gcBoehmStatsInit()

var gcBoehmStartNs int64

//export tinygo_runtime_bdwgc_event
func gcBoehmEvent(event int32, ns int64) {
	switch event {
	case 0: // GC_EVENT_START
		gcBoehmStartNs = ns
	case 5: // GC_EVENT_END
		gcStatsRecord(gcBoehmStartNs, ns, ns)
	}
}

func gcStatsBoehmInit() {
	gcBoehmStatsInit()
}
