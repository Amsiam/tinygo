package transform

// This file implements the compiler side of the write barrier used by the
// Immix collector's field-logging scheme (see src/runtime/gc_immix_barrier.go
// and DESIGN.md). Before every store that writes a pointer into memory that
// may be on the heap, a call to runtime.gcWriteBarrier(addr) is inserted. That
// Go function is small and marked //go:inline, so LLVM's inliner turns the call
// into an inline check of one bit ("is this field unlogged?") and a rare call to
// the slow path. Keeping the barrier logic in Go keeps this pass simple.
//
// The barrier is called with the address of the field that is about to be
// overwritten, because the collector needs the field's OLD value (to decrement
// the old referent) and later reads the new value from the address.

import (
	"errors"
	"fmt"
	"strings"

	"tinygo.org/x/go-llvm"
)

// writeBarrierFunctions are the runtime functions the barrier pass relies on.
var writeBarrierFunctions = []string{"runtime.gcWriteBarrier", "runtime.gcWriteBarrierSlow"}

// WriteBarrierStats counts what AddWriteBarriers did, for tests and debugging.
type WriteBarrierStats struct {
	Stores        int // stores that got a barrier
	StackOrGlobal int // pointer stores skipped because the target is a stack slot or global
	Volatile      int // pointer stores skipped because they are volatile (device registers)
	Calls         int // barrier calls inserted (an aggregate store needs one per pointer field)
}

// barrierExemptPrefixes are the packages whose code must not run the barrier:
// the collector itself and the scheduler state it manipulates while the world is
// stopped. The barrier in them would recurse into the collector. Stores these
// packages make into user objects (maps, channels, append, copy) are covered by
// explicit bulk barriers instead.
var barrierExemptPrefixes = []string{
	"runtime.", "(*runtime.", "(runtime.",
	"runtime/", "(*runtime/", "(runtime/",
	"internal/task.", "(*internal/task.", "(internal/task.",
	"internal/gclayout.",
}

func barrierExempt(name string) bool {
	for _, p := range barrierExemptPrefixes {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// maxBarrierFields limits how many barrier calls a single aggregate store may
// need. Larger ones would need a bulk barrier, which is not implemented here.
const maxBarrierFields = 256

// AddWriteBarriers inserts write barrier calls into every function that is not
// part of the runtime. See the file comment.
func AddWriteBarriers(mod llvm.Module) (WriteBarrierStats, error) {
	var stats WriteBarrierStats
	barrier := mod.NamedFunction("runtime.gcWriteBarrier")
	if barrier.IsNil() {
		return stats, errors.New("write barrier requested but runtime.gcWriteBarrier is missing (-tags=gcbarrier needs -gc=immix)")
	}
	barrierType := barrier.GlobalValueType()

	ctx := mod.Context()
	// The fast path must be inlined at every store, and the slow path must not
	// be, whatever the optimization level.
	barrier.AddFunctionAttr(ctx.CreateEnumAttribute(llvm.AttributeKindID("alwaysinline"), 0))
	if slow := mod.NamedFunction("runtime.gcWriteBarrierSlow"); !slow.IsNil() {
		slow.AddFunctionAttr(ctx.CreateEnumAttribute(llvm.AttributeKindID("noinline"), 0))
	}
	builder := ctx.NewBuilder()
	defer builder.Dispose()
	targetData := llvm.NewTargetData(mod.DataLayout())
	defer targetData.Dispose()
	i8 := ctx.Int8Type()
	intptr := targetData.IntPtrType()

	for fn := mod.FirstFunction(); !fn.IsNil(); fn = llvm.NextFunction(fn) {
		if fn.IsDeclaration() || barrierExempt(fn.Name()) {
			continue
		}
		// Collect first: inserting calls while iterating would revisit them.
		type pending struct {
			inst    llvm.Value
			addr    llvm.Value
			offsets []uint64
		}
		var work []pending
		for bb := fn.FirstBasicBlock(); !bb.IsNil(); bb = llvm.NextBasicBlock(bb) {
			for inst := bb.FirstInstruction(); !inst.IsNil(); inst = llvm.NextInstruction(inst) {
				var stored, addr llvm.Value
				switch inst.InstructionOpcode() {
				case llvm.Store:
					stored, addr = inst.Operand(0), inst.Operand(1)
				case llvm.AtomicRMW:
					// Only an exchange can install a new pointer.
					stored, addr = inst.Operand(1), inst.Operand(0)
				case llvm.AtomicCmpXchg:
					stored, addr = inst.Operand(2), inst.Operand(0)
				default:
					continue
				}
				offsets, err := pointerOffsets(targetData, stored.Type())
				if err != nil {
					return stats, fmt.Errorf("%s: %w", fn.Name(), err)
				}
				if len(offsets) == 0 {
					continue
				}
				if inst.InstructionOpcode() == llvm.Store && inst.IsVolatile() {
					stats.Volatile++
					continue
				}
				if inst.InstructionOpcode() == llvm.AtomicRMW && inst.AtomicRMWBinOp() != llvm.AtomicRMWBinOpXchg {
					continue
				}
				if targetsStackOrGlobal(addr) {
					stats.StackOrGlobal++
					continue
				}
				work = append(work, pending{inst, addr, offsets})
			}
		}
		for _, w := range work {
			builder.SetInsertPointBefore(w.inst)
			for _, off := range w.offsets {
				fieldAddr := w.addr
				if off != 0 {
					fieldAddr = builder.CreateInBoundsGEP(i8, w.addr, []llvm.Value{llvm.ConstInt(intptr, off, false)}, "wb.field")
				}
				args := []llvm.Value{fieldAddr}
				// Functions may carry trailing parameters (such as a closure
				// context); the barrier has no use for them.
				for _, pt := range barrierType.ParamTypes()[1:] {
					args = append(args, llvm.Undef(pt))
				}
				builder.CreateCall(barrierType, barrier, args, "")
				stats.Calls++
			}
			stats.Stores++
		}
	}
	return stats, nil
}

// pointerOffsets returns the byte offsets of all pointers inside a value of type
// t, in order. A store of a struct or array value writes each of them.
func pointerOffsets(td llvm.TargetData, t llvm.Type) ([]uint64, error) {
	var offsets []uint64
	var walk func(t llvm.Type, base uint64) error
	walk = func(t llvm.Type, base uint64) error {
		switch t.TypeKind() {
		case llvm.PointerTypeKind:
			offsets = append(offsets, base)
		case llvm.StructTypeKind:
			var off uint64
			for _, et := range t.StructElementTypes() {
				align := uint64(td.ABITypeAlignment(et))
				if align > 1 {
					off = (off + align - 1) / align * align
				}
				if err := walk(et, base+off); err != nil {
					return err
				}
				off += td.TypeAllocSize(et)
			}
		case llvm.ArrayTypeKind:
			et := t.ElementType()
			size := td.TypeAllocSize(et)
			for i := 0; i < t.ArrayLength(); i++ {
				if err := walk(et, base+uint64(i)*size); err != nil {
					return err
				}
				if len(offsets) > maxBarrierFields {
					return fmt.Errorf("store of an aggregate with more than %d pointers needs a bulk barrier", maxBarrierFields)
				}
			}
		}
		if len(offsets) > maxBarrierFields {
			return fmt.Errorf("store of an aggregate with more than %d pointers needs a bulk barrier", maxBarrierFields)
		}
		return nil
	}
	if err := walk(t, 0); err != nil {
		return nil, err
	}
	return offsets, nil
}

// targetsStackOrGlobal reports whether addr provably points into a stack slot or
// a global variable. Stack slots are roots that are scanned at every collection,
// and so are globals (see gcGlobalRoot*), so neither needs the barrier.
func targetsStackOrGlobal(addr llvm.Value) bool {
	for depth := 0; depth < 32; depth++ {
		if !addr.IsAAllocaInst().IsNil() || !addr.IsAGlobalVariable().IsNil() {
			return true
		}
		if !addr.IsAGetElementPtrInst().IsNil() {
			addr = addr.Operand(0)
			continue
		}
		if !addr.IsAConstantExpr().IsNil() && addr.Opcode() == llvm.GetElementPtr {
			addr = addr.Operand(0)
			continue
		}
		return false
	}
	return false
}
