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
	// storeThroughArg, atomicSwap, atomicCompareSwap and the two runtime
	// functions get a single-field barrier (5 calls). storeStruct and storeArray
	// hold several pointers and get one bulk barrier each, as do the three range
	// writes in bulkWrites (5 bulk calls in total, 2 of them aggregates); the
	// range write into the stack is skipped and runtime.alloc is exempt. The stack
	// and global stores are skipped, and so is the volatile store.
	want := transform.WriteBarrierStats{Stores: 5, StackOrGlobal: 4, Volatile: 1, Calls: 5, Bulk: 5, Aggregate: 2, BulkSkipped: 1}
	if stats != want {
		t.Errorf("stats: got %+v, want %+v", stats, want)
	}
}
