// prodcons: goroutine-heavy producer/consumer. Producers allocate messages of
// varying size, consumers keep a window of recent messages alive.
package main

import (
	"sync"

	"gcbench/probe"
)

type msg struct {
	id      int
	payload []byte
	next    *msg
}

func main() {
	probe.Run("prodcons", func() int {
		const producers, consumers, perProducer = 4, 4, 1000000
		ch := make(chan *msg, 128)
		var pw, cw sync.WaitGroup
		for p := 0; p < producers; p++ {
			pw.Add(1)
			go func(p int) {
				defer pw.Done()
				x := uint32(p*7919 + 1)
				for i := 0; i < perProducer; i++ {
					x = x*1664525 + 1013904223
					ch <- &msg{id: i, payload: make([]byte, 32+int(x>>24))}
				}
			}(p)
		}
		sums := make([]int, consumers)
		for c := 0; c < consumers; c++ {
			cw.Add(1)
			go func(c int) {
				defer cw.Done()
				window := make([]*msg, 1000)
				i := 0
				for m := range ch {
					m.payload[0] = byte(m.id)
					window[i%len(window)] = m
					i++
					sums[c] += len(m.payload)
				}
			}(c)
		}
		pw.Wait()
		close(ch)
		cw.Wait()
		t := 0
		for _, s := range sums {
			t += s
		}
		return t
	})
}
