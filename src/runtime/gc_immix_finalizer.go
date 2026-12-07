//go:build gc.immix && !(gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace)

package runtime

// Finalizers for -gc=immix (L0, task T-058), on the same plan as gc_finalizer.go for the block
// collectors: SetFinalizer(p, f) registers f to run once after p becomes unreachable; SetFinalizer(p,
// nil) removes it. After marking and before the sweep, immixScanFinalizers moves the entries of
// unmarked objects to a pending list and marks those objects again (with all they reach), so they
// survive until their finalizer has run. A background goroutine runs them with gcLock released.
//
// No ordering between finalizers and no cycle detection, as in the block collectors. Registered
// objects are found by a walk of the list (no bitmap): registration costs O(registered).
//
// Builds of -gc=lxr that count references do not use this file: they free objects in pauses and slices,
// outside any trace (gc_lxr_finalizer.go). Those without counting (lxr_trace) trace like L0 and do.

import (
	"internal/reflectlite"
	"internal/task"
	"sync/atomic"
	"unsafe"
)

type finalizerEntry struct {
	next *finalizerEntry
	obj  uintptr // the pointer given to SetFinalizer, stored bitwise-NOT so no scanner sees it
	fn   interface{}
}

var (
	finalizers *finalizerEntry // registered; a global, so the fn values stay alive
	// Objects found dead, finalizer not run yet. Pushed only by immixScanFinalizers (world stopped),
	// popped by the runner without gcLock: with gcLock a program that collects in a loop starved the
	// runner on threads (3.6 ms waits, measured).
	finalizerPending atomic.Pointer[finalizerEntry]
	// The entry whose finalizer the runner is about to run or is running; the scan keeps its object
	// too. Published before the entry leaves the pending list, cleared after the finalizer returns.
	finalizerRunning       atomic.Pointer[finalizerEntry]
	numFinalizers          uintptr
	finalizersSinceGC      uintptr // registrations since the last collection (pressure trigger)
	finalizersQueued       bool    // a collection queued finalizers: wake the runner after gcLock
	finalizerFutex         task.Futex
	finalizerDraining      bool
	finalizerRunnerStarted bool
)

func encodeFinalizerPtr(addr uintptr) uintptr { return ^addr }
func decodeFinalizerPtr(enc uintptr) uintptr  { return ^enc }

// immixMarkedObj reports whether the object with header obj is marked in this collection.
func immixMarkedObj(obj uintptr) bool {
	g := (obj - immixBase) >> immixGranuleShift
	return *(*uint64)(unsafe.Pointer(immixMarks.base + (g>>6)<<3))&(1<<(g&63)) != 0
}

func SetFinalizer(obj interface{}, finalizer interface{}) {
	if reflectlite.ValueOf(obj).Kind() != reflectlite.Pointer {
		runtimeFatal("runtime.SetFinalizer: first argument is not a pointer")
	}
	if finalizer != nil && reflectlite.ValueOf(finalizer).Kind() != reflectlite.Func {
		runtimeFatal("runtime.SetFinalizer: second argument is not a function")
	}
	objPtr := (*_interface)(unsafe.Pointer(&obj)).value
	if objPtr == nil {
		return
	}
	if finalizer == nil {
		enc := encodeFinalizerPtr(uintptr(objPtr))
		gcLock.Lock()
		for prev := &finalizers; *prev != nil; {
			if n := *prev; n.obj == enc {
				*prev = n.next
				numFinalizers--
				if finalizersSinceGC != 0 {
					finalizersSinceGC--
				}
			} else {
				prev = &n.next
			}
		}
		gcLock.Unlock()
		return
	}
	// The caller may hold the object nowhere else, and the encoded address is no root: obj must stay a live
	// pointer until the entry is in the list, across the allocation below and the wait for gcLock (another
	// thread may be collecting). The order of the source does not ensure it, since the compiler may
	// compute the encoding early and drop the pointer; KeepAlive at the end does (T-073).
	entry := &finalizerEntry{fn: finalizer}
	enc := encodeFinalizerPtr(uintptr(objPtr))
	entry.obj = enc
	gcLock.Lock()
	found := false
	for n := finalizers; n != nil; n = n.next {
		if n.obj == enc {
			n.fn = finalizer // replace: the finalizer still runs once
			found = true
			break
		}
	}
	if !found {
		entry.next = finalizers
		finalizers = entry
		numFinalizers++
		finalizersSinceGC++
	}
	spawn := !finalizerRunnerStarted
	finalizerRunnerStarted = true
	gcLock.Unlock()
	KeepAlive(obj)
	if spawn {
		spawnFinalizerRunner() // allocates: after the lock
	}
}

// immixScanFinalizers runs in immixCollect after marking and before the sweep, world stopped.
func immixScanFinalizers() {
	finalizersSinceGC = 0
	if numFinalizers == 0 && finalizerPending.Load() == nil && finalizerRunning.Load() == nil {
		return
	}
	for prev := &finalizers; *prev != nil; {
		n := *prev
		obj, _ := immixResolve(decodeFinalizerPtr(n.obj))
		if obj == 0 || immixMarkedObj(obj) {
			prev = &n.next // not a heap object (never finalized), or still reachable
			continue
		}
		*prev = n.next
		numFinalizers--
		n.next = finalizerPending.Load()
		finalizerPending.Store(n)
		finalizersQueued = true
	}
	// Keep every pending object, new or left from an earlier collection, and what it reaches: its only
	// reference is the encoded entry.
	marked := false
	if n := finalizerRunning.Load(); n != nil {
		if obj, kind := immixResolve(decodeFinalizerPtr(n.obj)); obj != 0 {
			immixMark(obj, kind)
			marked = true
		}
	}
	for n := finalizerPending.Load(); n != nil; n = n.next {
		obj, kind := immixResolve(decodeFinalizerPtr(n.obj))
		if obj == 0 {
			runtimeFatal("gc: pending finalizer for an address outside any object")
		}
		immixMark(obj, kind)
		marked = true
	}
	if marked {
		immixDrain()
	}
}

// immixFinalizerWake is called by the allocation slow paths and GC after gcLock is released and the
// new object is made.
func immixFinalizerWake() {
	if finalizersQueued {
		finalizersQueued = false
		wakeFinalizer()
	}
}

func drainFinalizers() {
	if finalizerDraining {
		return // a finalizer started a collection (scheduler.none drains inline)
	}
	finalizerDraining = true
	for {
		n, p := dequeueFinalizer()
		if n == nil {
			break
		}
		callFinalizer(p, n.fn)
		finalizerRunning.Store(nil)
	}
	finalizerDraining = false
}

// dequeueFinalizer pops a pending entry. There is one consumer (the runner, or the inline drain of
// scheduler.none), so a compare-and-swap needs no ABA guard: a failed swap means the scan pushed
// entries meanwhile. The entry is published in finalizerRunning before it leaves the list, so every
// collection keeps its object until drainFinalizers clears it after the finalizer. Decoding the pointer
// before the swap is not enough: the compiler moves the decode after it, so a thread stopped in between
// holds only the encoded address and the object is freed (T-073: 1 run in 300 under stress on threads,
// nearly every run with a spin after the swap; the stack scan itself is sound).
func dequeueFinalizer() (*finalizerEntry, unsafe.Pointer) {
	for {
		n := finalizerPending.Load()
		if n == nil {
			return nil, nil
		}
		finalizerRunning.Store(n)
		if finalizerPending.CompareAndSwap(n, n.next) {
			return n, unsafe.Pointer(decodeFinalizerPtr(n.obj))
		}
	}
}

// finalizerPressureGC collects when many finalizers were registered since the last collection (the
// idle hook of the cooperative schedulers, as in gc_finalizer.go).
func finalizerPressureGC() bool {
	trigger := finalizerGCTrigger(numFinalizers)
	if trigger == 0 || finalizersSinceGC < trigger {
		return false
	}
	gcLock.Lock()
	immixCollect()
	gcLock.Unlock()
	immixFinalizerWake()
	return true
}

func wakeFinalizer() {
	if hasScheduler || hasParallelism {
		finalizerFutex.Add(1)
		finalizerFutex.Wake()
	} else {
		drainFinalizers()
	}
}

func finalizerRunner() {
	for {
		val := finalizerFutex.Load()
		drainFinalizers()
		finalizerFutex.Wait(val)
	}
}
