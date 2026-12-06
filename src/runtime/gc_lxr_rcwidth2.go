//go:build gc.lxr && !lxr_rc4 && !lxr_rc8

package runtime

// Reference counts of 2 bits per granule (T-065; build tags lxr_rc4, lxr_rc8; the default is 2 bits).
const lxrRCLogBits = 1
