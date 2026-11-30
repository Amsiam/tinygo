// cycles: garbage that reference counting alone cannot free. It builds rings of
// doubly linked nodes (every node is pointed at by two others, and by the ring's
// head), keeps a sliding window of recent rings alive and drops the rest, so
// the dropped rings are cyclic garbage that only a trace reclaims. A long-lived
// table stays alive throughout.
package main

import "gcbench/probe"

type node struct {
	next, prev, head *node
	pad              [4]uint64
}

func ring(n int) *node {
	h := &node{}
	h.head = h
	h.next, h.prev = h, h
	for i := 1; i < n; i++ {
		x := &node{head: h}
		x.prev = h.prev
		x.next = h
		h.prev.next = x
		h.prev = x
	}
	return h
}

func (h *node) check() int {
	c := 1
	for x := h.next; x != h; x = x.next {
		if x.head != h || x.next.prev != x {
			return -1
		}
		c++
	}
	return c
}

func main() {
	probe.Run("cycles", func() int {
		const (
			window = 64      // rings kept alive
			size   = 200     // nodes in a ring
			rounds = 2 << 14 // rings built in all
			stable = 1 << 16 // long-lived nodes
		)
		long := make([]*node, stable)
		for i := range long {
			long[i] = &node{}
			if i > 0 {
				long[i].next = long[i-1]
			}
		}
		live := make([]*node, window)
		total := 0
		for i := 0; i < rounds; i++ {
			r := ring(size)
			live[i%window] = r // drops the ring built window rounds ago
			total += r.check()
		}
		for _, r := range live {
			total += r.check()
		}
		return total + len(long)
	})
}
