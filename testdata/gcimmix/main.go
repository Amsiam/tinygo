// Integrity test for the Immix collector: live data must survive collections
// unchanged while garbage is produced around it. Runs on several threads.
package main

import (
	"runtime"
	"sync"
)

type node struct {
	l, r *node
	v    int
}

func build(d, v int) *node {
	if d == 0 {
		return &node{v: v}
	}
	return &node{build(d-1, v*2), build(d-1, v*2+1), v}
}

func sum(n *node) int {
	if n == nil {
		return 0
	}
	return n.v + sum(n.l) + sum(n.r)
}

func worker(id int, wg *sync.WaitGroup, errs chan<- string) {
	defer wg.Done()
	keep := build(12, 1)
	want := sum(keep)
	m := map[int]string{}
	var bufs [][]byte
	var strs []string
	for i := 0; i < 300; i++ {
		build(10, i) // garbage
		m[i] = string(make([]byte, 10+i%200))
		if i%25 == 0 {
			b := make([]byte, 20000+i*100) // large objects
			for j := range b {
				b[j] = byte(j + id)
			}
			bufs = append(bufs, b)
		}
		strs = append(strs, "x"+string(rune('a'+i%26)))
		if i%50 == 0 {
			runtime.GC()
		}
	}
	if got := sum(keep); got != want {
		errs <- "tree corrupted"
	}
	for i, b := range bufs {
		for j := range b {
			if b[j] != byte(j+id) {
				errs <- "large buffer corrupted"
				return
			}
		}
		_ = i
	}
	for i := 0; i < 300; i++ {
		if len(m[i]) != 10+i%200 || strs[i] != "x"+string(rune('a'+i%26)) {
			errs <- "map or strings corrupted"
			return
		}
	}
}

func main() {
	var wg sync.WaitGroup
	errs := make(chan string, 16)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go worker(i, &wg, errs)
	}
	wg.Wait()
	close(errs)
	failed := false
	for e := range errs {
		println("FAIL:", e)
		failed = true
	}
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if failed {
		println("FAILED")
		return
	}
	println("PASS numgc>0:", ms.NumGC > 0)
}
