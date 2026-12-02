package transform_test

import (
	"testing"

	"github.com/tinygo-org/tinygo/transform"
	"tinygo.org/x/go-llvm"
)

func TestInsertWriteBarriers(t *testing.T) {
	t.Parallel()
	testTransform(t, "testdata/writebarrier", func(mod llvm.Module) {
		if _, err := transform.InsertWriteBarriers(mod, "noop", true); err != nil {
			t.Fatal(err)
		}
	})
}

// TestInsertWriteBarriersInit is the same input with initialising stores instrumented (the default).
func TestInsertWriteBarriersInit(t *testing.T) {
	t.Parallel()
	testTransform(t, "testdata/writebarrier-init", func(mod llvm.Module) {
		if _, err := transform.InsertWriteBarriers(mod, "noop", false); err != nil {
			t.Fatal(err)
		}
	})
}

// TestInsertWriteBarriersCheck is the same input in check mode: the fast path inline.
func TestInsertWriteBarriersCheck(t *testing.T) {
	t.Parallel()
	testTransform(t, "testdata/writebarrier-check", func(mod llvm.Module) {
		if _, err := transform.InsertWriteBarriers(mod, "check", false); err != nil {
			t.Fatal(err)
		}
		if _, err := transform.ExpandWriteBarriers(mod, "check"); err != nil {
			t.Fatal(err)
		}
	})
}

// TestWriteBarrierStats checks the counts the pass reports, independently of how the IR is printed.
func TestWriteBarrierStats(t *testing.T) {
	t.Parallel()
	ctx := llvm.NewContext()
	defer ctx.Dispose()
	buf, err := llvm.NewMemoryBufferFromFile("testdata/writebarrier.ll")
	if err != nil {
		t.Fatal(err)
	}
	mod, err := ctx.ParseIR(buf)
	if err != nil {
		t.Fatal(err)
	}
	defer mod.Dispose()
	stats, err := transform.InsertWriteBarriers(mod, "noop", true)
	if err != nil {
		t.Fatal(err)
	}
	// The expectations that matter, one by one, so that a failure names the form that broke.
	check := func(name string, got, want int) {
		if got != want {
			t.Errorf("%s: got %d, want %d (all stats: %v)", name, got, want, stats)
		}
	}
	// Barriered stores: heap_store 1 word, not_fresh 1, string 1, interface 1 (the type code word is
	// skipped), struct 2, array 3, long array 1 (one bulk call); plus the atomic store's 1 word.
	check("stores", stats.Stores, 7)
	check("store slots", stats.StoreSlots, 1+1+1+1+2+3+1+1)
	check("atomics", stats.Atomics, 3)
	check("bulk", stats.Bulk, 2)
	check("skipped stack", stats.SkippedStack, 3) // stack_store, and the string and pointer stores of stack_field_store
	check("skipped init", stats.SkippedInit, 2)
	check("skipped global", stats.SkippedGlobl, 1)
	check("untagged bulk", stats.UntypedBulk, 1)
	check("runtime bulk", stats.RuntimeBulk, 1)
}
