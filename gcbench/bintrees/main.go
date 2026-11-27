// binary-trees: allocation-heavy, builds and checks many short-lived trees of
// several depths while a long-lived tree stays alive.
package main

import "gcbench/probe"

type node struct{ l, r *node }

func build(d int) *node {
	if d == 0 {
		return &node{}
	}
	return &node{build(d - 1), build(d - 1)}
}

func (n *node) check() int {
	if n.l == nil {
		return 1
	}
	return 1 + n.l.check() + n.r.check()
}

func main() {
	probe.Run("bintrees", func() int {
		const maxDepth = 16
		long := build(maxDepth)
		total := 0
		for d := 4; d <= maxDepth; d += 4 {
			iters := 1 << (maxDepth - d + 6)
			for i := 0; i < iters; i++ {
				total += build(d).check()
			}
		}
		return total + long.check()
	})
}
