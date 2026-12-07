//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace

package runtime

// Finalizers for the reference counting collector (task T-072, design L3-lxr-finalizers). Objects die
// here outside any trace (counting, the young sweep, the sliced trace), so the table of registered
// objects is a root in every pause (lxrFinalizerRoots): nothing frees them while they are in it. Only
// the stop-the-world trace finds finalizers due (lxrFinalizerDetect): it marks from the real roots
// first, then marks the table before it frees anything. A due slot stays a root until its finalizer has
// returned.
//
// Builds of -gc=lxr without counting (lxr_trace, other barrier modes) trace like -gc=immix and use
// gc_immix_finalizer.go.
//
// The runner takes no lock: under gcLock a program that collects in a loop starved it on threads (T-058,
// and here finalizerbits: none of a batch ran in 200 collections). So slots never move (a list of
// fixed chunks), due slots are popped from a lock-free stack, and the runner frees a slot itself.

import (
	"internal/reflectlite"
	"internal/task"
	"sync/atomic"
	"unsafe"
)

const (
	finSlotFree       = iota
	finSlotRegistered // under gcLock: free -> registered -> free (cleared) or pending (by the trace)
	finSlotPending    // due: queued for the runner or running; a root until the runner frees it
)

type finalizerSlot struct {
	obj   uintptr // the pointer given to SetFinalizer, stored bitwise-NOT so no scanner sees it; 0: none
	fn    interface{}
	state atomic.Uintptr
	next  uintptr // pending: the next slot on the due stack (its address), 0 at the end
}

const finalizerChunkSlots = 64

type finalizerChunk struct {
	next  *finalizerChunk
	slots [finalizerChunkSlots]finalizerSlot
}

var (
	// The table: chunks are only ever added. The global keeps them and the closures alive like any
	// program data.
	finalizerChunks *finalizerChunk
	// Due slots, by address. Pushed only by the stop-the-world trace, with the world stopped; popped by
	// the runner. One consumer, and a slot is pushed again only after the runner freed it, so a
	// compare-and-swap needs no ABA guard.
	finalizerDue           atomic.Uintptr
	numFinalizers          uintptr // registered slots
	finalizersSinceGC      uintptr // registrations since the last stop-the-world trace
	finalizersQueued       bool    // a trace found finalizers due: wake the runner after gcLock
	finalizerFutex         task.Futex
	finalizerDraining      bool
	finalizerRunnerStarted bool
)

func encodeFinalizerPtr(addr uintptr) uintptr { return ^addr }
func decodeFinalizerPtr(enc uintptr) uintptr  { return ^enc }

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
	for {
		gcLock.Lock()
		if uintptr(objPtr)-immixBase >= immixTop<<immixBlockShift {
			gcLock.Unlock()
			return // not on the heap (a global): never finalized, as in Go
		}
		// The caller may hold the object nowhere else, and the encoded address is no root. The order of
		// the source does not keep objPtr live (the compiler may encode early and drop it); KeepAlive
		// after the slot is filled does, across the chunk allocation and the waits for gcLock (T-073).
		enc := encodeFinalizerPtr(uintptr(objPtr))
		var free *finalizerSlot
		for c := finalizerChunks; c != nil; c = c.next {
			for i := range c.slots {
				s := &c.slots[i]
				switch s.state.Load() {
				case finSlotRegistered:
					if s.obj != enc {
						continue
					}
					if finalizer == nil { // clear; a due finalizer stays due
						s.obj, s.fn = 0, nil
						s.state.Store(finSlotFree)
						numFinalizers--
					} else {
						s.fn = finalizer // replace: it still runs once
					}
					gcLock.Unlock()
					return
				case finSlotFree:
					if free == nil {
						free = s
					}
				}
			}
		}
		if finalizer == nil {
			gcLock.Unlock()
			return
		}
		if free != nil {
			free.obj, free.fn = enc, finalizer
			free.state.Store(finSlotRegistered)
			numFinalizers++
			finalizersSinceGC++
			if finalizersSinceGC >= finalizerGCTrigger(numFinalizers) {
				lxrRequestTrace() // only a stop-the-world trace finds finalizers due
			}
			spawn := !finalizerRunnerStarted
			finalizerRunnerStarted = true
			gcLock.Unlock()
			KeepAlive(obj) // a root until it is in the table (see the encoding above)
			if spawn {
				spawnFinalizerRunner() // allocates: after the lock
			}
			return
		}
		// Grow: allocate outside the lock (alloc takes it), link it under the lock, then look again.
		gcLock.Unlock()
		c := new(finalizerChunk)
		gcLock.Lock()
		c.next = finalizerChunks
		finalizerChunks = c
		gcLock.Unlock()
	}
}

// lxrFinalizerRoots visits the objects in the table as roots of this pause (lxrPhaseRoot or
// lxrPhaseTraceRoot); with due only, those whose finalizer is due or running and not the registered
// ones. World stopped.
func lxrFinalizerRoots(due bool) {
	for c := finalizerChunks; c != nil; c = c.next {
		for i := range c.slots {
			s := &c.slots[i]
			st := s.state.Load()
			if st == finSlotFree || due && st == finSlotRegistered || s.obj == 0 {
				continue // obj 0: a due slot the runner is freeing, its finalizer has returned
			}
			addr := decodeFinalizerPtr(s.obj)
			if lxrPhase == lxrPhaseRoot {
				// Every table object must still be there (review M1): a trace that freed one would go
				// unseen by the verifier, which follows only the real roots.
				if obj, _ := lxrResolve(addr); obj == 0 {
					lxrBroken("finalizer: an object in the table was freed", 0, addr)
				}
			}
			lxrVisit(0, addr)
		}
	}
}

// lxrFinalizerDetect runs in the stop-the-world trace after marking from the real roots: a registered
// object that is not marked is reachable only through the table, and its finalizer is due.
func lxrFinalizerDetect() {
	finalizersSinceGC = 0
	for c := finalizerChunks; c != nil; c = c.next {
		for i := range c.slots {
			s := &c.slots[i]
			if s.state.Load() != finSlotRegistered {
				continue
			}
			obj, _ := lxrLive(decodeFinalizerPtr(s.obj))
			if obj == 0 {
				lxrBroken("finalizer: a registered object is not counted", decodeFinalizerPtr(s.obj), 0)
			}
			if w, m := lxrMarked(obj); *w&m == 0 {
				s.state.Store(finSlotPending)
				s.next = finalizerDue.Load()
				finalizerDue.Store(uintptr(unsafe.Pointer(s)))
				numFinalizers--
				finalizersQueued = true
			}
		}
	}
}

// immixScanFinalizers is the hook of the tracing collector, which counting builds do not use.
func immixScanFinalizers() {}

// immixFinalizerWake is called by the allocation slow paths and GC after gcLock is released.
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
		h := finalizerDue.Load()
		if h == 0 {
			break
		}
		s := (*finalizerSlot)(unsafe.Pointer(h))
		if !finalizerDue.CompareAndSwap(h, s.next) {
			continue // the trace pushed more
		}
		// Pending, so a root, until obj is cleared below: the object survives its finalizer.
		callFinalizer(unsafe.Pointer(decodeFinalizerPtr(s.obj)), s.fn)
		// Free it without gcLock. obj and fn first: once the state is free, a registration under gcLock
		// may take the slot. A pause in between skips the slot (obj 0).
		s.obj, s.fn, s.next = 0, nil, 0
		s.state.Store(finSlotFree)
	}
	finalizerDraining = false
}

// finalizerPressureGC runs a stop-the-world trace when many finalizers were registered since the last
// one (the idle hook of the cooperative schedulers).
func finalizerPressureGC() bool {
	trigger := finalizerGCTrigger(numFinalizers)
	if trigger == 0 || finalizersSinceGC < trigger {
		return false
	}
	gcLock.Lock()
	lxrRequestTrace()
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
