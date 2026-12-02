//go:build gc.immix && gcimmix_stress

package runtime

import "sync/atomic"

// Stress mode (-tags=gcimmix_stress): collect on every 23rd allocation, from whichever thread is
// allocating, to shake out missing roots and races between allocation and collection.

const immixStress = true

var immixStressCount atomic.Uint32

func immixStressTick() {
	if immixStressCount.Add(1)%23 == 0 {
		gcLock.Lock()
		immixCollect()
		gcLock.Unlock()
	}
}
