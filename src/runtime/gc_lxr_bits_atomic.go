//go:build gc.lxr && (scheduler.threads || scheduler.cores)

package runtime

// Several threads change unlog bits at once (many words share a table word), so changes are atomic.

import "sync/atomic"

func lxrBitGet(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	return atomic.LoadUint32(p)&m != 0
}

// lxrBitSet sets the bit of the word at addr and reports whether it was set before.
func lxrBitSet(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	for {
		v := atomic.LoadUint32(p)
		if v&m != 0 {
			return true
		}
		if atomic.CompareAndSwapUint32(p, v, v|m) {
			return false
		}
	}
}

// lxrBitClear clears the bit and reports whether it was set before: of several threads that clear
// one set bit, exactly one gets true (the barrier's log winner).
func lxrBitClear(table *immixRegion, addr uintptr) bool {
	p, m := lxrBit(table, addr)
	for {
		v := atomic.LoadUint32(p)
		if v&m == 0 {
			return false
		}
		if atomic.CompareAndSwapUint32(p, v, v&^m) {
			return true
		}
	}
}

// lxrWordClear clears the bits of mask in one table word.
func lxrWordClear(p *uint32, mask uint32) {
	for {
		v := atomic.LoadUint32(p)
		if v&mask == 0 || atomic.CompareAndSwapUint32(p, v, v&^mask) {
			return
		}
	}
}
