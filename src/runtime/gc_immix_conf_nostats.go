//go:build gc.immix && !gcstats

package runtime

// Without the gcstats build tag nothing is printed (see gc_immix_conf_stats.go).
func immixReportConfig() {}

func immixReportOOM() {}
