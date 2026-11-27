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
	"strings"

	"tinygo.org/x/go-llvm"
)

// writeBarrierFunctions are the runtime functions the barrier pass relies on.
var writeBarrierFunctions = []string{"runtime.gcWriteBarrier", "runtime.gcWriteBarrierSlow", "runtime.gcBulkWriteBarrier", "runtime.gcBulkWriteBarrierSlow"}

// WriteBarrierStats counts what AddWriteBarriers did, for tests and debugging.
type WriteBarrierStats struct {
	Stores        int // stores that got a barrier
	StackOrGlobal int // pointer stores skipped because the target is a stack slot or global
	Volatile      int // pointer stores skipped because they are volatile (device registers)
	Calls         int // barrier calls inserted (an aggregate store needs one per pointer field)
	Bulk          int // bulk barrier calls inserted (memcpy/memmove/memset and aggregate stores)
	Aggregate     int // of which: stores of a struct or array holding several pointers
	BulkSkipped   int // memcpy/memmove/memset calls into a stack slot or global
}

// barrierExempt reports whether a function must not run the barrier: the
// barrier itself. Everything else, including the rest of the runtime, is
// instrumented: the runtime stores pointers into heap objects (timers, channels,
// maps, tasks) that the collector has to see like any other. The collector's own
// code mostly writes uintptr values and off-heap memory, which never need a
// barrier, and the barrier's range check ignores stores outside the heap.
//
// runtime.alloc and runtime.allocSlow are exempt too: they only write memory that
// was just handed out (young, so nothing there is unlogged) and the zeroing of
// every new object would otherwise pay for a bulk barrier it can never need.
func barrierExempt(name string) bool {
	return strings.HasPrefix(name, "runtime.gcWriteBarrier") || strings.HasPrefix(name, "runtime.gcBulkWriteBarrier") ||
		name == "runtime.alloc" || name == "runtime.allocSlow"
}

// bulkIntrinsic reports whether callee is an LLVM intrinsic that writes a range
// of memory: its destination is operand 0 and its length operand 2.
func bulkIntrinsic(callee llvm.Value) bool {
	if callee.IsNil() {
		return false
	}
	name := callee.Name()
	return strings.HasPrefix(name, "llvm.memcpy.") || strings.HasPrefix(name, "llvm.memmove.") || strings.HasPrefix(name, "llvm.memset.")
}

// AddWriteBarriers inserts write barrier calls into every function that is not
// part of the runtime. See the file comment.
func AddWriteBarriers(mod llvm.Module) (WriteBarrierStats, error) {
	var stats WriteBarrierStats
	barrier := mod.NamedFunction("runtime.gcWriteBarrier")
	if barrier.IsNil() {
		return stats, errors.New("write barrier requested but runtime.gcWriteBarrier is missing (-tags=gcbarrier needs -gc=immix)")
	}
	barrierType := barrier.GlobalValueType()
	bulk := mod.NamedFunction("runtime.gcBulkWriteBarrier")
	if bulk.IsNil() {
		return stats, errors.New("write barrier requested but runtime.gcBulkWriteBarrier is missing")
	}
	bulkType := bulk.GlobalValueType()

	// Each barrier first publishes the range it is about to write in two
	// thread-local variables, so that a collector that stops this thread between
	// the barrier and the store can log the field itself (DESIGN.md, section 3).
	// The Go runtime declares the variables; they become thread-local here.
	pendingAddr := mod.NamedGlobal("runtime.gcPendingAddr")
	pendingSize := mod.NamedGlobal("runtime.gcPendingSize")
	if pendingAddr.IsNil() || pendingSize.IsNil() {
		return stats, errors.New("write barrier requested but runtime.gcPendingAddr/gcPendingSize are missing")
	}
	pendingAddr.SetThreadLocal(true)
	pendingSize.SetThreadLocal(true)

	ctx := mod.Context()
	// The fast path must be inlined at every store, and the slow path must not
	// be, whatever the optimization level.
	barrier.AddFunctionAttr(ctx.CreateEnumAttribute(llvm.AttributeKindID("alwaysinline"), 0))
	bulk.AddFunctionAttr(ctx.CreateEnumAttribute(llvm.AttributeKindID("alwaysinline"), 0))
	if slow := mod.NamedFunction("runtime.gcBulkWriteBarrierSlow"); !slow.IsNil() {
		slow.AddFunctionAttr(ctx.CreateEnumAttribute(llvm.AttributeKindID("noinline"), 0))
	}
	if slow := mod.NamedFunction("runtime.gcWriteBarrierSlow"); !slow.IsNil() {
		slow.AddFunctionAttr(ctx.CreateEnumAttribute(llvm.AttributeKindID("noinline"), 0))
	}
	builder := ctx.NewBuilder()
	defer builder.Dispose()
	targetData := llvm.NewTargetData(mod.DataLayout())
	defer targetData.Dispose()
	i8 := ctx.Int8Type()
	// The stop handler that reads the pending range is invisible to LLVM. The
	// stores are volatile so LLVM cannot drop them as dead, and an empty inline
	// asm statement with a memory clobber after them stops LLVM from moving the
	// guarded store above them.
	asmType := llvm.FunctionType(ctx.VoidType(), nil, false)
	compilerBarrier := llvm.InlineAsm(asmType, "", "~{memory}", true, false, 0, false)
	intptr := ctx.IntType(targetData.PointerSize() * 8) // not IntPtrType(): that one belongs to the global context

	for fn := mod.FirstFunction(); !fn.IsNil(); fn = llvm.NextFunction(fn) {
		if fn.IsDeclaration() || barrierExempt(fn.Name()) {
			continue
		}
		// Collect first: inserting calls while iterating would revisit them.
		type pending struct {
			inst    llvm.Value
			addr    llvm.Value
			offsets []uint64
			length  llvm.Value // for a bulk barrier; nil for single stores
		}
		var work []pending
		for bb := fn.FirstBasicBlock(); !bb.IsNil(); bb = llvm.NextBasicBlock(bb) {
			for inst := bb.FirstInstruction(); !inst.IsNil(); inst = llvm.NextInstruction(inst) {
				var stored, addr llvm.Value
				switch inst.InstructionOpcode() {
				case llvm.Call:
					if callee := inst.CalledValue(); bulkIntrinsic(callee) {
						dst := inst.Operand(0)
						if targetsStackOrGlobal(dst) {
							stats.BulkSkipped++
						} else {
							work = append(work, pending{inst: inst, addr: dst, length: inst.Operand(2)})
						}
					}
					continue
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
				offsets := pointerOffsets(targetData, stored.Type())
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
				p := pending{inst: inst, addr: addr, offsets: offsets}
				if len(offsets) > 1 {
					// An aggregate with several pointers: one bulk barrier over
					// the whole value, right before the store. Separate barriers
					// per field would put a long stretch of code between the
					// first barrier and the store, a wide window for a thread
					// stopped by the collector (see the coverage checker).
					p.offsets = nil
					p.length = llvm.ConstInt(intptr, targetData.TypeAllocSize(stored.Type()), false)
					stats.Aggregate++
				}
				work = append(work, p)
			}
		}
		publish := func(addr, size llvm.Value) {
			a := builder.CreatePtrToInt(addr, intptr, "wb.pending")
			builder.CreateStore(a, pendingAddr).SetVolatile(true)
			builder.CreateStore(size, pendingSize).SetVolatile(true)
			builder.CreateCall(asmType, compilerBarrier, nil, "")
		}
		for _, w := range work {
			builder.SetInsertPointBefore(w.inst)
			if !w.length.IsNil() {
				length := w.length
				if length.Type().IntTypeWidth() != intptr.IntTypeWidth() {
					length = builder.CreateZExtOrBitCast(length, intptr, "wb.len")
				}
				publish(w.addr, length)
				args := []llvm.Value{w.addr, length}
				for _, pt := range bulkType.ParamTypes()[2:] {
					args = append(args, llvm.Undef(pt))
				}
				builder.CreateCall(bulkType, bulk, args, "")
				stats.Bulk++
				continue
			}
			for _, off := range w.offsets {
				fieldAddr := w.addr
				if off != 0 {
					fieldAddr = builder.CreateInBoundsGEP(i8, w.addr, []llvm.Value{llvm.ConstInt(intptr, off, false)}, "wb.field")
				}
				publish(fieldAddr, llvm.ConstInt(intptr, uint64(targetData.PointerSize()), false))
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

// pointerOffsets returns the byte offsets of the pointers inside a value of type
// t, in order, but stops after finding two: callers only need to tell apart no
// pointer, one pointer (barrier on that field) and several (bulk barrier over the
// whole value).
func pointerOffsets(td llvm.TargetData, t llvm.Type) []uint64 {
	var offsets []uint64
	var walk func(t llvm.Type, base uint64)
	walk = func(t llvm.Type, base uint64) {
		if len(offsets) >= 2 {
			return
		}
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
				walk(et, base+off)
				off += td.TypeAllocSize(et)
			}
		case llvm.ArrayTypeKind:
			et := t.ElementType()
			size := td.TypeAllocSize(et)
			for i := 0; i < t.ArrayLength() && len(offsets) < 2; i++ {
				walk(et, base+uint64(i)*size)
			}
		}
	}
	walk(t, 0)
	return offsets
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
