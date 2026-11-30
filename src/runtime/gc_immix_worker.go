//go:build gc.immix && gcbarrier && gc.lxr && scheduler.threads

package runtime

import "internal/task"

// The worker applies the lazy decrements of -gc=lxr on a thread of its own (step
// S4, DESIGN.md section 14.8; LXR section 3.2.1, Figure 2). It does what an
// allocation slow path does on each visit (rcLazyBatch): one batch under gcLock,
// then it lets go of the lock. So the ordering rules R1 to R5 hold as they do for
// several program threads running next to a batch. A collection still finishes
// what is left before it stops the world (R1), and a failed allocation does too.
//
// The worker is a goroutine started by the first collection that leaves
// decrements pending, as finalizerRunner is: starting it allocates, so it cannot
// happen while gcLock is held. It sleeps on a futex when the queue is empty.

// rcWorkerCapable says that the build has a worker thread.
const rcWorkerCapable = true

var (
	rcWorkerFutex   task.Futex
	rcWorkerStarted bool // serialized by gcLock
	rcWorkerOff     bool // for tests: the worker applies nothing (gcLock)
)

// rcWorkerActive reports whether a worker exists: slow paths then leave the
// batches to it. gcLock is held.
func rcWorkerActive() bool { return rcWorkerStarted && !rcWorkerOff }

// rcWorkerWake runs after a collection, with gcLock released. If decrements are
// pending, or a trace has objects to scan, it starts the worker, the first time,
// and wakes it.
func rcWorkerWake() {
	if !rcLazy && !satbPending() { // read without the lock: a stale value only delays the wake
		return
	}
	gcLock.Lock()
	start := !rcWorkerStarted
	rcWorkerStarted = true
	gcLock.Unlock()
	if start {
		go rcWorker()
	}
	rcWorkerFutex.Add(1)
	rcWorkerFutex.Wake()
}

func rcWorker() {
	for {
		// Sample the futex first, so that a wake between the last look at the
		// queue and the wait is not lost.
		val := rcWorkerFutex.Load()
		for busy := true; busy; {
			gcLock.Lock()
			switch {
			case rcWorkerOff:
				busy = false
			case rcLazy && rcBatchBudget != 0:
				rcLazyBatch() // first: the next pause waits for them (R1)
			case satbPending():
				satbSlice(satbBudget)
			default:
				busy = false
			}
			gcLock.Unlock()
			if busy {
				Gosched()
			}
		}
		rcWorkerFutex.Wait(val)
	}
}
