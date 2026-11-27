// Concurrency stress test for the Immix per-thread allocators: many threads
// allocate small objects lock-free while other threads force collections, so
// threads get stopped at arbitrary points inside alloc. Every thread keeps a
// linked list alive and checks it, so a lost or double-allocated object is
// detected as corruption.
package main

import (
	"runtime"
	"sync"
	"sync/atomic"
)

type item struct {
	next *item
	id   uint64
	pad  [3]uint64
}

func check(head *item, id uint64, n int) bool {
	count := 0
	for it := head; it != nil; it = it.next {
		if it.id != id+uint64(n-1-count) || it.pad[0] != it.id*3 || it.pad[2] != it.id*7 {
			return false
		}
		count++
	}
	return count == n
}

func main() {
	const workers, rounds, listLen = 8, 200, 300
	var stop atomic.Bool
	var failures atomic.Int32
	var wg, gcwg sync.WaitGroup

	for g := 0; g < 2; g++ {
		gcwg.Add(1)
		go func() {
			defer gcwg.Done()
			for !stop.Load() {
				runtime.GC()
			}
		}()
	}
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			var keep *item
			keepID := uint64(w) << 32
			for i := 0; i < listLen; i++ {
				id := keepID + uint64(i)
				keep = &item{next: keep, id: id, pad: [3]uint64{id * 3, 0, id * 7}}
			}
			for r := 0; r < rounds; r++ {
				var head *item
				base := uint64(w)<<40 | uint64(r)<<20
				for i := 0; i < listLen; i++ {
					id := base + uint64(i)
					head = &item{next: head, id: id, pad: [3]uint64{id * 3, 0, id * 7}}
					_ = make([]byte, 16+i%100) // garbage of mixed sizes
				}
				if !check(head, base, listLen) {
					failures.Add(1)
				}
			}
			if !check(keep, keepID, listLen) {
				failures.Add(1)
			}
		}(w)
	}
	wg.Wait()
	stop.Store(true)
	gcwg.Wait()
	if failures.Load() != 0 {
		println("FAIL: corrupted lists:", failures.Load())
		return
	}
	println("PASS")
}
