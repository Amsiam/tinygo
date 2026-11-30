//go:build gc.immix && !(gcbarrier && gc.lxr && gcfrag)

package runtime

func fragSample() {}
func fragPrint()  {}

func fragTail(free, size uintptr) {}
func fragSkip(free uintptr)       {}
func fragOverflow(size uintptr)   {}
