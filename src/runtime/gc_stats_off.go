//go:build !gcstats

package runtime

// Measurement hooks (see gc_stats.go). Without the gcstats build tag these are
// empty and inlined, so stock builds are unchanged.

func gcStatsNow() int64 { return 0 }

func gcStatsRecord(start, markDone, end int64) {}

func gcStatsBoehmInit() {}
