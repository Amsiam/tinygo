//go:build gc.immix && !gc.lxr

package runtime

// -gc=immix has no reference-counting tables.

func lxrReserveMeta(heap uintptr) bool { return true }

func lxrCommitMeta(n uintptr) {}

func lxrClearLines(start, end uintptr) {}
