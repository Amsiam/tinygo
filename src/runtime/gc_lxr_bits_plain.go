//go:build gc.lxr && !(scheduler.threads || scheduler.cores)

package runtime

// With one thread of execution no two changes of a table word can overlap: the pause runs inside an
// allocation, and the barrier is not interrupted.

func lxrBitGet(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	return *p&m != 0
}

// lxrBitSet sets the bit of the word at addr and reports whether it was set before.
func lxrBitSet(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	v := *p
	*p = v | m
	return v&m != 0
}

// lxrBitClear clears the bit and reports whether it was set before.
func lxrBitClear(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	v := *p
	*p = v &^ m
	return v&m != 0
}

// lxrWordClear clears the bits of mask in one table word.
func lxrWordClear(p *uint32, mask uint32) { *p &^= mask }
