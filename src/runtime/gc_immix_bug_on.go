//go:build gc.immix && gcinjectbug

package runtime

const gcInjectBug = true // test-only: makes the verifier fire
