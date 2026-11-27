// Barrier/store race test (build with -gc=immix -tags=gcbarrier,gccheck,gccheckdelay).
//
// Several threads overwrite pointer fields with ordinary, correctly barriered
// stores while another thread forces collections all the time. A thread can be
// stopped by the collector after its write barrier but before its store; the
// store then lands in the next epoch without being logged. That is the barrier
// atomicity problem (milestone M5), not a missing barrier.
//
// With -tags=gccheckdelay every barrier spins before its store, which makes that
// window large. The coverage checker must classify those writes as the known
// race and not abort: without the checker's excuse this program aborts almost
// every run, with it never.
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
