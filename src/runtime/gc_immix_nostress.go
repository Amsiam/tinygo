//go:build gc.immix && !gcimmix_stress

package runtime

const immixStress = false

func immixStressTick() {}
