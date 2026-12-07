//go:build gc.immix

package runtime

import "unsafe"

// Settings read from the environment when the heap is set up (immixConfigure):
//
//	GOGC=<percent>|off     Pacing. Collect after allocating <percent>% of the bytes that survived the
//	                       last collection, but at least 4 MiB. Default 100, the behaviour without the
//	                       variable. "off": no pacing, collect only when the heap is full.
//	TINYGO_GC_HEAP_MB=<n>  Heap limit. The heap never grows beyond n MiB of blocks (the metadata, about
//	                       3% of that, comes on top). A collection runs when the heap is full; if it does
//	                       not make room the program stops with "out of memory". Default, or 0: no limit
//	                       beyond the address space that was reserved.
//
// The counting collector (-gc=lxr -gc-barrier=full) also reads, at its first pause (gc_lxr_pace.go):
//
//	TINYGO_LXR_PROMOTE=<k>|off  Pause when about k*1024 young objects are predicted to survive. Default off.
//	TINYGO_LXR_LOGS=<k>|off     Pause when k*1024 slots are logged. Default off.
//	TINYGO_LXR_MINPACE_MB=<n>   No pause from the survival trigger before n MiB are allocated. Default 1.
//
// GOGC means the same as in Go. TINYGO_GC_HEAP_MB is a hard limit where Go's GOMEMLIMIT is a soft one:
// this collector has no CPU limiter, so a limit close to the live size makes it collect over and over.
//
// Both are read before the heap exists, so nothing here may allocate. A value that is not a number
// stops the program: a setting that is silently ignored would mislabel a measurement.

var (
	immixMaxBlocks uintptr // limit for immixTop (blocks); the whole reservation when there is no limit
	immixCapMB     uintptr // the limit in MiB as it is in effect, 0 for none (printed by the stats build)
	immixPercent   uint64  // pacing: percentage of the live bytes to allocate before the next collection
	immixPacingOff bool    // GOGC=off
)

// immixEnv looks NAME=value up in the process environment. It returns a pointer to the first byte of
// the value and the length, without allocating.
func immixEnv(name string) (value unsafe.Pointer, n uintptr, found bool) {
	env := environ
	if env == nil {
		return nil, 0, false
	}
	for ; *env != nil; env = (*unsafe.Pointer)(unsafe.Add(unsafe.Pointer(env), unsafe.Sizeof(environ))) {
		s := *env
		i := uintptr(0)
		for i < uintptr(len(name)) && *(*byte)(unsafe.Add(s, i)) == name[i] {
			i++
		}
		if i < uintptr(len(name)) || *(*byte)(unsafe.Add(s, i)) != '=' {
			continue
		}
		value = unsafe.Add(s, i+1)
		for *(*byte)(unsafe.Add(value, n)) != 0 {
			n++
		}
		return value, n, true
	}
	return nil, 0, false
}

// immixEnvNumber reads a decimal variable. found is false when it is unset or empty; off is true for the
// value "off" (only when allowOff); bad is true for anything else that is not a number below 2^40.
func immixEnvNumber(name string, allowOff bool) (v uintptr, off, found, bad bool) {
	p, n, ok := immixEnv(name)
	if !ok || n == 0 {
		return 0, false, false, false
	}
	if allowOff && n == 3 && *(*byte)(p) == 'o' && *(*byte)(unsafe.Add(p, 1)) == 'f' && *(*byte)(unsafe.Add(p, 2)) == 'f' {
		return 0, true, true, false
	}
	for i := uintptr(0); i < n; i++ {
		c := *(*byte)(unsafe.Add(p, i))
		if c < '0' || c > '9' || v >= 1<<40 {
			return 0, false, true, true
		}
		v = v*10 + uintptr(c-'0')
	}
	return v, false, true, false
}

// immixConfigure applies the environment settings. Called from initHeap after the address space is
// reserved, before anything is allocated.
func immixConfigure() {
	immixPercent = 100
	immixMaxBlocks = immixReserveBlocks
	if v, off, found, bad := immixEnvNumber("GOGC", true); bad || v > 1<<20 {
		runtimeFatal("GOGC must be a number up to 1048576, or off")
	} else if found {
		immixPacingOff = off
		if !off {
			immixPercent = uint64(v)
		}
	}
	if v, _, found, bad := immixEnvNumber("TINYGO_GC_HEAP_MB", false); bad {
		runtimeFatal("TINYGO_GC_HEAP_MB must be a number of MiB")
	} else if found && v > 0 {
		// A request beyond the reservation is cut to it; the stats line then shows the value in effect.
		if v < immixReserveBlocks>>(20-immixBlockShift) {
			immixMaxBlocks = v << (20 - immixBlockShift)
		}
		immixCapMB = immixMaxBlocks >> (20 - immixBlockShift)
	}
	immixTrigger = immixNextTrigger()
	immixReportConfig()
}

// immixNextTrigger is the number of bytes to allocate before the next collection, given the live bytes
// the last collection found.
func immixNextTrigger() uintptr {
	if immixPacingOff {
		return ^uintptr(0)
	}
	t := uintptr(uint64(immixLiveBytes) * immixPercent / 100)
	if t < immixMinTrigger {
		t = immixMinTrigger
	}
	return t
}
