//go:build (!(gc.conservative || gc.custom || gc.precise) || !tinygo.wasm) && !gc.immix

package task

type gcData struct{}

func (gcd *gcData) swap() {
}
