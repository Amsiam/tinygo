// Package probe times a benchmark and measures the pauses a program observes.
//
// The collectors we compare do not all report their pause times (the stock
// TinyGo collectors report none), so a probe goroutine sleeps for a fixed
// interval in a loop and records how late it wakes up. A stop-the-world pause
// stops this goroutine too, so the lateness is the latency a program sees,
// measured identically for every collector.
package probe

import (
	"fmt"
	"runtime"
	"sort"
	"time"
)

const interval = time.Millisecond

type probe struct {
	samples []int32 // lateness in microseconds, preallocated and pointer-free
	n       int
	stop    chan struct{}
	done    chan struct{}
}

func start() *probe {
	p := &probe{
		samples: make([]int32, 1<<21),
		stop:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	go func() {
		defer close(p.done)
		for {
			select {
			case <-p.stop:
				return
			default:
			}
			t0 := time.Now()
			time.Sleep(interval)
			late := time.Since(t0) - interval
			if late < 0 {
				late = 0
			}
			if p.n < len(p.samples) {
				p.samples[p.n] = int32(late / time.Microsecond)
				p.n++
			}
		}
	}()
	return p
}

func (p *probe) finish() (max, p99, p999 int64) {
	close(p.stop)
	<-p.done
	s := append([]int32(nil), p.samples[:p.n]...)
	if len(s) == 0 {
		return
	}
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	at := func(q float64) int64 {
		i := int(float64(len(s)-1) * q)
		return int64(s[i])
	}
	return int64(s[len(s)-1]), at(0.99), at(0.999)
}

// Run executes f once, measuring wall time, collections, allocation volume and
// observed pauses, and prints one machine-readable RESULT line. f returns a
// checksum so the work cannot be optimised away; it is printed too.
func Run(name string, f func() int) {
	var before, after runtime.MemStats
	runtime.GC() // start from a clean heap
	runtime.ReadMemStats(&before)
	p := start()
	t0 := time.Now()
	sum := f()
	elapsed := time.Since(t0)
	max, p99, p999 := p.finish()
	runtime.ReadMemStats(&after)
	fmt.Printf("RESULT name=%s ms=%.1f gcs=%d maxpause_us=%d p99_us=%d p999_us=%d alloc_mb=%.1f sum=%d\n",
		name, float64(elapsed.Microseconds())/1000,
		after.NumGC-before.NumGC, max, p99, p999,
		float64(after.TotalAlloc-before.TotalAlloc)/1e6, sum)
}
