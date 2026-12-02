//go:build gc.immix && !gc.custom

package runtime

//export tinygo_immix_thread_probe
func immixThreadProbe() uintptr

func immixProbe() { immixThreadProbe() }
