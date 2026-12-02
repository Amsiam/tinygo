//go:build gc.immix && !gcimmix_verify

package runtime

const immixVerifying = false

func immixVerify()                       {}
func immixVerifyWord(addr, root uintptr) {}
func immixPoison(start, end uintptr)     {}
