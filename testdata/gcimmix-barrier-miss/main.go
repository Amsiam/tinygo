// Negative test for the barrier coverage checker (build with
// -gc=immix -tags=gcbarrier,gccheck). The program writes pointers into mature
// objects in ways the compiler's write barrier cannot see, so the checker must
// abort. Run it with one argument naming the case: "uintptr", "copy" or "append".
// Without an argument it only does stores that go through the barrier and must
// finish normally.
package main

import (
	"os"
	"runtime"
	"unsafe"
)

// Globals make the slices escape, so that they are heap objects (the compiler
// moves non-escaping allocations to the stack, where the barrier does not apply).
var sinkNodes, sinkExtra []*node

type node struct {
	next *node
	id   int
}

func main() {
	what := ""
	if len(os.Args) > 1 {
		what = os.Args[1]
	}
	a, b := &node{id: 1}, &node{id: 2}
	nodes := []*node{a, b, nil, nil}
	extra := make([]*node, 0, 8)
	extra = append(extra, a)
	sinkNodes, sinkExtra = nodes, extra
	runtime.GC() // a, b, nodes and extra are mature now: their pointer words are unlogged
	runtime.GC()

	switch what {
	case "uintptr":
		// A pointer written as an integer: invisible to the compiler pass.
		*(*uintptr)(unsafe.Pointer(&a.next)) = uintptr(unsafe.Pointer(b))
	case "copy":
		// The copy builtin writes pointers with a memmove, not with stores.
		copy(sinkNodes[2:], sinkNodes[:2])
	case "append":
		// Appending within capacity writes the new element with a memmove.
		sinkExtra = append(sinkExtra, b)
	default:
		a.next = b // an ordinary store: has a barrier
	}
	runtime.GC() // the checker runs here
	println("no violation detected", what, len(sinkExtra), len(sinkNodes))
}
