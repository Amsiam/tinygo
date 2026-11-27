// Write barrier test (build with -gc=immix -tags=gcbarrier,gcdebug).
//
// Objects that survive a collection are "mature": the first pointer store into
// each of their fields logs once (slow path); later stores to the same field in
// the same epoch cost nothing. The collection after the stores prints
// "gc: barrier slow paths this epoch: N" with N == the number of fields written.
package main

import "runtime"

type node struct {
	next *node
	id   int
}

//go:noinline
func link(nodes []*node, step int) {
	for i := range nodes {
		nodes[i].next = nodes[(i+step)%len(nodes)]
	}
}

func main() {
	const n = 1000
	nodes := make([]*node, n)
	for i := range nodes {
		nodes[i] = &node{id: i}
	}
	runtime.GC() // the nodes survive: their fields become unlogged
	runtime.GC()

	println("stores begin")
	link(nodes, 1) // first store to each field: n slow paths
	link(nodes, 2) // second store to each field: already logged, no slow path
	runtime.GC()   // prints the slow path count for the epoch with the stores
	println("stores end")

	for i, nd := range nodes {
		if nd.id != i || nd.next != nodes[(i+2)%n] {
			println("FAIL: list corrupted at", i)
			return
		}
	}
	println("PASS")
}
