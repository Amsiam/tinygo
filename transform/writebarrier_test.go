package transform_test

import (
	"testing"

	"github.com/tinygo-org/tinygo/transform"
	"tinygo.org/x/go-llvm"
)

func TestAddWriteBarriers(t *testing.T) {
	t.Parallel()
	var stats transform.WriteBarrierStats
	testTransform(t, "testdata/writebarrier", func(mod llvm.Module) {
		var err error
		stats, err = transform.AddWriteBarriers(mod)
		if err != nil {
			t.Fatal(err)
		}
	})
	// storeThroughArg, storeStruct (2), storeArray (3), atomicSwap,
	// atomicCompareSwap and the two runtime functions get barriers (the barrier
	// itself does not); the stack and global stores are counted as skipped; the
	// volatile store is skipped.
	want := transform.WriteBarrierStats{Stores: 7, StackOrGlobal: 4, Volatile: 1, Calls: 1 + 2 + 3 + 1 + 1 + 1 + 1}
	if stats != want {
		t.Errorf("stats: got %+v, want %+v", stats, want)
	}
}
