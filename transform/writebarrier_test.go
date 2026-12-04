package transform_test

import (
	"testing"

	"github.com/tinygo-org/tinygo/transform"
	"tinygo.org/x/go-llvm"
)

func TestInsertWriteBarriers(t *testing.T) {
	t.Parallel()
	testTransform(t, "testdata/writebarrier", func(mod llvm.Module) {
		if _, err := transform.InsertWriteBarriers(mod, "noop", true, false); err != nil {
			t.Fatal(err)
		}
	})
}

// TestInsertWriteBarriersInit is the same input with initialising stores instrumented (the default).
func TestInsertWriteBarriersInit(t *testing.T) {
	t.Parallel()
	testTransform(t, "testdata/writebarrier-init", func(mod llvm.Module) {
		if _, err := transform.InsertWriteBarriers(mod, "noop", false, false); err != nil {
			t.Fatal(err)
		}
	})
}

// TestInsertWriteBarriersCheck is the same input in check mode: the fast path inline.
func TestInsertWriteBarriersCheck(t *testing.T) {
	t.Parallel()
	testTransform(t, "testdata/writebarrier-check", func(mod llvm.Module) {
		if _, err := transform.InsertWriteBarriers(mod, "check", false, false); err != nil {
			t.Fatal(err)
		}
		if _, err := transform.ExpandWriteBarriers(mod, "check", false); err != nil {
			t.Fatal(err)
		}
	})
}

// TestExpandWriteBarrierWindows checks which barriers ExpandWriteBarriers turns into restartable windows
// (T-060): only those whose store it can find with nothing in between that might write the slot.
func TestExpandWriteBarrierWindows(t *testing.T) {
	t.Parallel()
	ctx := llvm.NewContext()
	defer ctx.Dispose()
	buf, err := llvm.NewMemoryBufferFromFile("testdata/writebarrier-windows.ll")
	if err != nil {
		t.Fatal(err)
	}
	mod, err := ctx.ParseIR(buf)
	if err != nil {
		t.Fatal(err)
	}
	defer mod.Dispose()
	stats, err := transform.ExpandWriteBarriers(mod, "full", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := llvm.VerifyModule(mod, llvm.ReturnStatusAction); err != nil {
		t.Fatalf("invalid IR after expansion: %v", err)
	}
	// adjacent 1, split 1, aggregate 2 (both words of the interface), atomic store, swap and cas 1 each
	// (T-068); call and alias keep the plain fast path
	if stats.Windows != 7 || stats.Unwindowed != 2 {
		t.Errorf("windows %d, without %d; want 7 and 2", stats.Windows, stats.Unwindowed)
	}
	asm := 0
	for fn := mod.FirstFunction(); !fn.IsNil(); fn = llvm.NextFunction(fn) {
		for bb := fn.FirstBasicBlock(); !bb.IsNil(); bb = llvm.NextBasicBlock(bb) {
			for inst := bb.FirstInstruction(); !inst.IsNil(); inst = llvm.NextInstruction(inst) {
				if !inst.IsACallInst().IsNil() && !inst.CalledValue().IsAInlineAsm().IsNil() {
					asm++
				}
				if !inst.IsAStoreInst().IsNil() && fn.Name() == "aggregate" && inst.Operand(0).Type().TypeKind() == llvm.StructTypeKind {
					t.Errorf("the aggregate store was not split")
				}
			}
		}
	}
	if asm != 7 {
		t.Errorf("%d window blocks in the module, want 7", asm)
	}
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
	stats, err := transform.InsertWriteBarriers(mod, "noop", true, false)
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
