// Barrier/store race test (build with -gc=immix -tags=gcbarrier,gccheck,gccheckdelay).
//
// Several threads overwrite pointer fields with ordinary, correctly barriered
// stores while another thread forces collections all the time. A thread can be
// stopped by the collector after its write barrier but before its store; the
// store then lands in the next epoch without being logged. That is the barrier
// atomicity problem (milestone M5), not a missing barrier.
//
// With -tags=gccheckdelay every barrier spins before its store, which makes that
// window large. The collector closes the race: every barrier publishes the range
// it is about to write in thread-local variables, the stop handler copies them
// into the task record, and the pause logs those fields itself for the next epoch
// (barrierPrelog in runtime/gc_immix_barrier.go). The coverage checker has no
// excuse for this race, so the program must not abort. Without the fix it aborts
// in about 7 of 12 runs.
package main

import (
	"runtime"
	"sync"
	"sync/atomic"
)

type node struct {
	next *node
	id   int
}

var nodes [64]*node

func main() {
	for i := range nodes {
		nodes[i] = &node{id: i}
	}
	runtime.GC()
	var stop atomic.Bool
	var wg, gw sync.WaitGroup
	gw.Add(1)
	go func() {
		defer gw.Done()
		for !stop.Load() {
			runtime.GC()
		}
	}()
	for w := 0; w < 4; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for r := 0; r < 100000; r++ {
				i := (r*7 + w) % len(nodes)
				nodes[i].next = nodes[(i+1)%len(nodes)] // an ordinary barriered store
			}
		}(w)
	}
	wg.Wait()
	stop.Store(true)
	gw.Wait()
	println("PASS")
}
