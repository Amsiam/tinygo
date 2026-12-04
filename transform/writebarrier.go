package transform

import (
	"fmt"
	"os"
	"strings"

	"github.com/tinygo-org/tinygo/compiler/llvmutil"
	"tinygo.org/x/go-llvm"
)

// This file implements the write barrier pass (-gc-barrier=noop|check|full). It inserts a call
// before every instruction that overwrites a pointer in memory that may be heap memory. What the
// pass has to cover, and why it runs where it does, is in docs/kb/barrier-store-sites.md:
//
//   - plain and atomic stores of pointers, split per pointer word when the stored value is an
//     aggregate (R1);
//   - atomicrmw xchg and cmpxchg on pointers (R2);
//   - memcpy, memmove and memset calls that the compiler tagged as moving pointers (R3), because
//     LLVM's first instcombine rewrites small ones into integer loads and stores and drops any tag
//     (R4): the pass has to run before it, at the start of Optimize.
//
// Not instrumented, and counted instead: stores into stack slots and globals (R7), initialising
// stores into an object that was just allocated (R6), calls of the runtime's untyped
// memcpy/memmove/memzero (the runtime's own copies, converted by T-036), and untagged LLVM
// intrinsics. The pass leaves the two entry points themselves alone.

const (
	writeBarrierFunc     = "runtime.gcWriteBarrier"
	writeBarrierBulkFunc = "runtime.gcWriteBarrierBulk"
	writeBarrierSlowFunc = "runtime.gcWriteBarrierSlow" // slow path of check and full
	// end of a bulk copy that a bulk barrier began (-gc=lxr on threads)
	writeBarrierBulkEndFunc = "runtime.gcWriteBarrierBulkEnd"
	unlogTableGlobal        = "runtime.gcBarrierUnlog" // stand-in table of unlogged bits, one bit per 8-byte word

	// -gc=lxr has real unlog bits: one per word of the heap, found with these three runtime variables.
	lxrStartGlobal = "runtime.lxrFastStart" // first byte of the heap
	lxrSpanGlobal  = "runtime.lxrFastSpan"  // bytes the heap may grow to
	lxrTableGlobal = "runtime.lxrFastTable" // address of the unlog bits

	// PointerBulkMetadata is the metadata kind the compiler attaches to a bulk operation that moves
	// pointers (compiler.markPointerBulk uses the same name).
	PointerBulkMetadata = "tinygo.ptrbulk"

	// Aggregate stores of arrays longer than this many elements get one bulk call, not one call per slot.
	maxSlotsPerStore = 64
)

// WriteBarrierStats counts what InsertWriteBarriers found.
type WriteBarrierStats struct {
	Stores       int // stores that got at least one barrier call
	StoreSlots   int // pointer words covered by those stores (single calls for long arrays count as one)
	Atomics      int // atomic stores, atomicrmw xchg and cmpxchg of pointers
	Bulk         int // tagged memcpy, memmove, memset calls
	SkippedStack int // pointer stores into allocas
	SkippedGlobl int // pointer stores into global variables (roots)
	InitStores   int // pointer stores into an object allocated just before, with no call in between
	SkippedInit  int // of those, the ones left without a barrier (only with skipInit)
	UntypedBulk  int // llvm.memcpy/memmove/memset calls without the tag: not instrumented
	RuntimeBulk  int // calls of runtime.memcpy, memmove, memzero: untyped, not instrumented
	// ExpandWriteBarriers with restartable windows (-gc=lxr on threads, T-060):
	Windows    int // fast paths emitted as a restartable test-and-store window
	Unwindowed int // fast paths left as plain IR: the store is not the next instruction or not one pointer
}

// Total is the number of barrier call sites inserted.
func (s WriteBarrierStats) Total() int { return s.Stores + s.Atomics + s.Bulk }

func (s WriteBarrierStats) String() string {
	return fmt.Sprintf("barrier sites %d (stores %d covering %d pointer words, atomics %d, bulk %d); skipped: stack %d, global %d, init %d (of %d initialising stores); not instrumented: untagged bulk %d, runtime memcpy/memmove/memzero calls %d",
		s.Total(), s.Stores, s.StoreSlots, s.Atomics, s.Bulk, s.SkippedStack, s.SkippedGlobl, s.SkippedInit, s.InitStores, s.UntypedBulk, s.RuntimeBulk)
}

// Opcodes that go-llvm has no constant for; the values are the LLVMOpcode enum of llvm-c/Core.h.
const (
	opAddrSpaceCast llvm.Opcode = 60
	opAtomicCmpXchg llvm.Opcode = 56
	opAtomicRMW     llvm.Opcode = 57
)

type destKind int

const (
	destHeap   destKind = iota // may be heap memory (or unknown): needs a barrier
	destStack                  // an alloca
	destGlobal                 // a global variable
	destFresh                  // the result of runtime.alloc, with no call since
)

// InsertWriteBarriers adds barrier calls to every function of the module. mode is the value of
// -gc-barrier and must not be "none" (the caller does not run the pass then, which keeps the output
// identical to a build without the option). skipInit leaves initialising stores without a barrier. It
// returns what it found.
func InsertWriteBarriers(mod llvm.Module, mode string, skipInit, bulkEnd bool) (WriteBarrierStats, error) {
	var stats WriteBarrierStats
	bulk := mod.NamedFunction(writeBarrierBulkFunc)
	barrier := mod.NamedFunction(writeBarrierFunc)
	if bulk.IsNil() || barrier.IsNil() {
		return stats, fmt.Errorf("-gc-barrier=%s needs %s and %s in the runtime (build tag gc.barrier.%s)", mode, writeBarrierFunc, writeBarrierBulkFunc, mode)
	}
	// With bulkEnd (-gc=lxr on threads, T-068) every bulk barrier's copy is followed by a call that ends the
	// bulk range the barrier began (design L2-threads-windows s9).
	end := mod.NamedFunction(writeBarrierBulkEndFunc)
	if bulkEnd && end.IsNil() {
		return stats, fmt.Errorf("-gc-barrier=%s on threads needs %s in the runtime", mode, writeBarrierBulkEndFunc)
	}
	ctx := mod.Context()
	td := llvm.NewTargetData(mod.DataLayout())
	defer td.Dispose()
	builder := ctx.NewBuilder()
	defer builder.Dispose()
	bulkKind := ctx.MDKindID(PointerBulkMetadata)
	i8 := ctx.Int8Type()
	ptrType := llvm.PointerType(i8, 0)
	uintptrType := ctx.IntType(int(td.TypeSizeInBits(ptrType)))

	// call emits fn(args...) before inst, filling the trailing context parameter that every Go-compiled
	// function takes, and gives the call the debug location of inst (a function with debug info
	// rejects a call without one).
	call := func(fn llvm.Value, inst llvm.Value, args ...llvm.Value) {
		for len(args) < fn.ParamsCount() {
			args = append(args, llvm.Undef(ptrType))
		}
		builder.SetInsertPointBefore(inst)
		c := builder.CreateCall(fn.GlobalValueType(), fn, args, "")
		c.SetInstructionCallConv(fn.FunctionCallConv()) // a call with another convention than the callee's is undefined behaviour
		if loc := inst.InstructionDebugLoc(); loc.C != nil {
			c.InstructionSetDebugLoc(loc)
		}
	}
	slotAddr := func(dest llvm.Value, inst llvm.Value, off uint64) llvm.Value {
		if off == 0 {
			return dest
		}
		builder.SetInsertPointBefore(inst)
		return builder.CreateInBoundsGEP(i8, dest, []llvm.Value{llvm.ConstInt(ctx.Int64Type(), off, false)}, "")
	}

	// endAfter puts the end of a bulk range right after inst, the copy that the bulk barrier came before.
	endAfter := func(inst llvm.Value) {
		if !bulkEnd {
			return
		}
		args := []llvm.Value{}
		for len(args) < end.ParamsCount() {
			args = append(args, llvm.Undef(ptrType))
		}
		builder.SetInsertPointBefore(llvm.NextInstruction(inst))
		c := builder.CreateCall(end.GlobalValueType(), end, args, "")
		c.SetInstructionCallConv(end.FunctionCallConv())
		if loc := inst.InstructionDebugLoc(); loc.C != nil {
			c.InstructionSetDebugLoc(loc)
		}
	}
	// emitSlot puts the barrier call for the word at slot before inst. In check and full mode
	// ExpandWriteBarriers turns the call into the inline fast path later.
	emitSlot := func(inst, slot llvm.Value) { call(barrier, inst, slot) }

	for fn := mod.FirstFunction(); !fn.IsNil(); fn = llvm.NextFunction(fn) {
		if fn.IsDeclaration() || fn == barrier || fn == bulk {
			continue
		}
		for bb := fn.FirstBasicBlock(); !bb.IsNil(); bb = llvm.NextBasicBlock(bb) {
			var next llvm.Value
			for inst := bb.FirstInstruction(); !inst.IsNil(); inst = next {
				next = llvm.NextInstruction(inst) // inserting before inst must not disturb the walk
				switch inst.InstructionOpcode() {
				case llvm.Store:
					if inst.IsVolatile() {
						continue
					}
					val, dest := inst.Operand(0), inst.Operand(1)
					if !typeHasPointers(val.Type()) {
						continue
					}
					atomic := inst.Ordering() != llvm.AtomicOrderingNotAtomic
					switch classifyDest(dest, inst) {
					case destStack:
						stats.SkippedStack++
						continue
					case destGlobal:
						stats.SkippedGlobl++
						continue
					case destFresh:
						// Sound only if no collection can begin between the allocation and this
						// store. Threads are stopped by signals at any instruction under
						// -scheduler=threads, so a pause could promote the new object with this field
						// still zero and the skipped store would then install an uncounted pointer.
						// Off by default (-gc-barrier-skip-init, D-015); the count says what skipping
						// would save.
						stats.InitStores++
						if skipInit {
							stats.SkippedInit++
							continue
						}
					}
					var offsets []uint64
					if !pointerOffsets(td, val.Type(), 0, &offsets) {
						// A long array of pointers: one bulk call for the whole store.
						call(bulk, inst, dest, llvm.ConstInt(uintptrType, td.TypeAllocSize(val.Type()), false))
						endAfter(inst)
						stats.Stores++
						stats.StoreSlots++
						continue
					}
					if len(offsets) == 0 {
						continue // the only pointer words were ones that never point into the heap
					}
					for _, off := range offsets {
						emitSlot(inst, slotAddr(dest, inst, off))
					}
					if atomic {
						stats.Atomics++
					} else {
						stats.Stores++
					}
					stats.StoreSlots += len(offsets)
				case opAtomicRMW:
					// Operands: pointer, value. Only an exchange installs the value as is.
					// (go-llvm has no accessor for the operation, so it is read from the printed instruction.)
					if inst.Operand(1).Type().TypeKind() == llvm.PointerTypeKind && strings.Contains(inst.String(), "atomicrmw xchg") {
						if k := classifyDest(inst.Operand(0), inst); k == destHeap || (bulkEnd && k == destFresh) {
							emitSlot(inst, inst.Operand(0))
							stats.Atomics++
						}
					}
				case opAtomicCmpXchg:
					// Operands: pointer, expected, new.
					if inst.Operand(2).Type().TypeKind() == llvm.PointerTypeKind {
						if k := classifyDest(inst.Operand(0), inst); k == destHeap || (bulkEnd && k == destFresh) {
							emitSlot(inst, inst.Operand(0))
							stats.Atomics++
						}
					}
				case llvm.Call:
					callee := inst.CalledValue()
					if callee.IsNil() {
						continue
					}
					name := callee.Name()
					switch {
					case strings.HasPrefix(name, "llvm.memcpy.") || strings.HasPrefix(name, "llvm.memmove.") || strings.HasPrefix(name, "llvm.memset."):
						if inst.Metadata(bulkKind).IsNil() {
							stats.UntypedBulk++
							continue
						}
						// On threads a collection may promote a fresh object while it is filled (design
						// L2-rc-threads s4): fresh destinations get the barrier too.
						if k := classifyDest(inst.Operand(0), inst); k != destHeap && !(bulkEnd && k == destFresh) {
							continue // memory that needs no barrier; skipped like the stores
						}
						call(bulk, inst, inst.Operand(0), inst.Operand(2))
						endAfter(inst)
						stats.Bulk++
					case name == "runtime.memcpy" || name == "runtime.memmove" || name == "runtime.memzero":
						stats.RuntimeBulk++
					}
				}
			}
		}
	}
	return stats, nil
}

// classifyDest finds out what kind of memory a store at dest (before inst) writes to, by walking back
// through address arithmetic to the object it started from.
func classifyDest(dest llvm.Value, inst llvm.Value) destKind {
	v := dest
	for i := 0; i < 32; i++ {
		if !v.IsAAllocaInst().IsNil() {
			return destStack
		}
		if !v.IsAGlobalVariable().IsNil() {
			return destGlobal
		}
		if !v.IsAInstruction().IsNil() {
			switch v.InstructionOpcode() {
			case llvm.GetElementPtr, llvm.BitCast, opAddrSpaceCast:
				v = v.Operand(0)
				continue
			case llvm.Call:
				if callee := v.CalledValue(); !callee.IsNil() && callee.Name() == "runtime.alloc" && freshSince(v, inst) {
					return destFresh
				}
			}
			return destHeap
		}
		if !v.IsAConstantExpr().IsNil() {
			switch v.Opcode() {
			case llvm.GetElementPtr, llvm.BitCast, opAddrSpaceCast:
				v = v.Operand(0)
				continue
			}
		}
		return destHeap
	}
	return destHeap
}

// freshSince reports whether nothing can have seen the object that alloc returned by the time of inst:
// there is no call (other than debug, lifetime and barrier calls) on the way from alloc to inst. The way
// follows the single predecessor of a block, because the nil check the compiler puts after an
// allocation ends the block it is in.
func freshSince(alloc, inst llvm.Value) bool {
	bb := inst.InstructionParent()
	end := inst // scan up to, not including, end; a nil value means the whole block
	for depth := 0; depth < 8; depth++ {
		first := bb.FirstInstruction()
		if alloc.InstructionParent() == bb {
			first = llvm.NextInstruction(alloc)
		}
		if !noCallsBetween(first, end) {
			return false
		}
		if alloc.InstructionParent() == bb {
			return true
		}
		pred, ok := singlePredecessor(bb)
		if !ok {
			return false
		}
		bb, end = pred, llvm.Value{}
	}
	return false
}

// noCallsBetween reports whether the instructions from first up to (not including) end, or to the end of
// the block if end is nil, contain no call that could let something else see new memory.
func noCallsBetween(first, end llvm.Value) bool {
	for v := first; !v.IsNil() && v != end; v = llvm.NextInstruction(v) {
		if v.InstructionOpcode() != llvm.Call {
			continue
		}
		callee := v.CalledValue()
		if callee.IsNil() {
			return false
		}
		name := callee.Name()
		if strings.HasPrefix(name, "llvm.dbg.") || strings.HasPrefix(name, "llvm.lifetime.") || name == writeBarrierFunc || name == writeBarrierBulkFunc {
			continue
		}
		return false
	}
	return true
}

// singlePredecessor returns the block that branches to bb, if exactly one branch does.
func singlePredecessor(bb llvm.BasicBlock) (llvm.BasicBlock, bool) {
	use := bb.AsValue().FirstUse()
	if use.IsNil() || !use.NextUse().IsNil() {
		return llvm.BasicBlock{}, false
	}
	user := use.User()
	if user.IsAInstruction().IsNil() || user.InstructionOpcode() != llvm.Br {
		return llvm.BasicBlock{}, false
	}
	return user.InstructionParent(), true
}

// pointerOffsets appends the byte offset of every pointer word in a value of type t stored at base. The
// type code word of an interface (%runtime._interface) is skipped: it points to a constant global, never
// to the heap (docs/kb/barrier-store-sites.md, H7). It returns false when t is an array so long that one
// bulk call is better than one call per word.
func pointerOffsets(td llvm.TargetData, t llvm.Type, base uint64, out *[]uint64) bool {
	switch t.TypeKind() {
	case llvm.PointerTypeKind:
		*out = append(*out, base)
	case llvm.StructTypeKind:
		name := t.StructName()
		for i, ft := range t.StructElementTypes() {
			if name == "runtime._interface" && i == 0 {
				continue
			}
			if !typeHasPointers(ft) {
				continue
			}
			if !pointerOffsets(td, ft, base+td.ElementOffset(t, i), out) {
				return false
			}
		}
	case llvm.ArrayTypeKind:
		et := t.ElementType()
		if !typeHasPointers(et) {
			return true
		}
		if t.ArrayLength() > maxSlotsPerStore {
			return false
		}
		size := td.TypeAllocSize(et)
		for i := 0; i < t.ArrayLength(); i++ {
			if !pointerOffsets(td, et, base+uint64(i)*size, out) {
				return false
			}
		}
	}
	return true
}

// ExpandWriteBarriers is the second half of check and full mode. It runs after TinyGo's heap-to-stack
// passes and replaces every call of runtime.gcWriteBarrier by the inline fast path: test the bit that stands
// for the 8-byte word at the slot in the table runtime.gcBarrierUnlog and call runtime.gcWriteBarrierSlow if
// it is set. Doing this late has two reasons. The test takes the address of the slot as an integer, which
// counts as a capture and would stop TinyGo from moving allocations to the stack (measured: 20 to 40% more
// heap allocations); and a call whose slot turned out to be in a stack object can simply be dropped.
func ExpandWriteBarriers(mod llvm.Module, mode string, windows bool) (WriteBarrierStats, error) {
	var stats WriteBarrierStats
	barrier := mod.NamedFunction(writeBarrierFunc)
	slow := mod.NamedFunction(writeBarrierSlowFunc)
	table := mod.NamedGlobal(unlogTableGlobal)
	lxrStart, lxrSpan, lxrTable := mod.NamedGlobal(lxrStartGlobal), mod.NamedGlobal(lxrSpanGlobal), mod.NamedGlobal(lxrTableGlobal)
	exact := !lxrStart.IsNil() && !lxrSpan.IsNil() && !lxrTable.IsNil()
	if barrier.IsNil() || slow.IsNil() || (table.IsNil() && !exact) {
		return stats, fmt.Errorf("-gc-barrier=%s needs %s, %s and %s in the runtime (build tag gc.barrier.%s)", mode, writeBarrierFunc, writeBarrierSlowFunc, unlogTableGlobal, mode)
	}
	ctx := mod.Context()
	td := llvm.NewTargetData(mod.DataLayout())
	defer td.Dispose()
	builder := ctx.NewBuilder()
	defer builder.Dispose()
	i8 := ctx.Int8Type()
	ptrType := llvm.PointerType(i8, 0)
	uintptrType := ctx.IntType(int(td.TypeSizeInBits(ptrType)))
	var tableType llvm.Type
	var mask uint64
	if !exact {
		tableType = table.GlobalValueType()
		mask = uint64(tableType.ArrayLength() - 1)
	}
	one8, seven := llvm.ConstInt(i8, 1, false), llvm.ConstInt(uintptrType, 7, false)
	// expandWindow replaces the barrier call c and the store st that follows it by a range check, a plain
	// store outside the heap, and in the heap the restartable window of design L2-threads-windows s3: one
	// asm block tests the bit and stores only if it is clear, and reports whether it skipped the store; the
	// slow path runs and the block is tried again until it stores. The block's address range goes into
	// section lxr_windows, which the stop-signal handler rewinds a stopped thread to the start of.
	i32 := ctx.Int32Type()
	windowType := llvm.FunctionType(i32, []llvm.Type{ptrType, i8, ptrType, ptrType}, false)
	window := llvm.InlineAsm(windowType,
		"1: testb $2, ($1)\n\tjnz 2f\n\tmovq $4, ($3)\n2:\n\t.pushsection lxr_windows,\"awR\"\n\t.quad 1b, 2b\n\t.popsection",
		"={@ccnz},r,r,r,r,~{memory},~{dirflag},~{fpsr},~{flags}", true, false, llvm.InlineAsmDialectATT, false)
	setLoc := func(inst, from llvm.Value) {
		if loc := from.InstructionDebugLoc(); loc.C != nil {
			inst.InstructionSetDebugLoc(loc)
		}
	}
	expandWindow := func(st llvm.Value) {
		fn := st.InstructionParent().Parent()
		oldBlock := st.InstructionParent()
		builder.SetInsertPointBefore(st)
		addr := builder.CreatePtrToInt(st.Operand(1), uintptrType, "")
		off := builder.CreateSub(addr, builder.CreateLoad(uintptrType, lxrStart, ""), "wb.off")
		inHeap := builder.CreateICmp(llvm.IntULT, off, builder.CreateLoad(uintptrType, lxrSpan, ""), "wb.inheap")
		heapBlock := ctx.AddBasicBlock(fn, "wb.heap")
		plainBlock := ctx.AddBasicBlock(fn, "wb.plain")
		loopBlock := ctx.AddBasicBlock(fn, "wb.window")
		slowBlock := ctx.AddBasicBlock(fn, "wb.slow")
		cont := llvmutil.SplitBasicBlock(builder, inHeap, heapBlock, "wb.cont")
		builder.SetInsertPointAtEnd(oldBlock)
		builder.CreateCondBr(inHeap, heapBlock, plainBlock)
		// read again after the split, which may have replaced PHI nodes
		slot, val := st.Operand(1), st.Operand(0)
		builder.SetInsertPointAtEnd(plainBlock)
		ps := builder.CreateStore(val, slot)
		ps.SetAlignment(st.Alignment())
		setLoc(ps, st)
		builder.CreateBr(cont)
		builder.SetInsertPointAtEnd(heapBlock)
		base := builder.CreateLoad(uintptrType, lxrTable, "")
		byteAddr := builder.CreateIntToPtr(builder.CreateAdd(base, builder.CreateLShr(off, llvm.ConstInt(uintptrType, 6, false), ""), "wb.byte"), ptrType, "")
		bit := builder.CreateTrunc(builder.CreateAnd(builder.CreateLShr(off, llvm.ConstInt(uintptrType, 3, false), ""), seven, ""), i8, "")
		mask := builder.CreateShl(one8, bit, "wb.mask")
		builder.CreateBr(loopBlock)
		builder.SetInsertPointAtEnd(loopBlock)
		skipped := builder.CreateCall(windowType, window, []llvm.Value{byteAddr, mask, slot, val}, "wb.skipped")
		setLoc(skipped, st)
		builder.CreateCondBr(builder.CreateICmp(llvm.IntNE, skipped, llvm.ConstInt(i32, 0, false), ""), slowBlock, cont)
		builder.SetInsertPointAtEnd(slowBlock)
		sc := builder.CreateCall(slow.GlobalValueType(), slow, []llvm.Value{slot, llvm.Undef(ptrType)}, "")
		sc.SetInstructionCallConv(slow.FunctionCallConv())
		setLoc(sc, st)
		builder.CreateBr(loopBlock)
		st.EraseFromParentAsInstruction()
	}
	// splitStore replaces an aggregate store by one store per scalar part, and returns the parts that store
	// a pointer (each then gets its own window; parts that never point into the heap fail its range check).
	splitStore := func(st llvm.Value) []llvm.Value {
		var ptrs []llvm.Value
		dest, align := st.Operand(1), uint64(st.Alignment())
		builder.SetInsertPointBefore(st)
		var walk func(v llvm.Value, t llvm.Type, off uint64)
		walk = func(v llvm.Value, t llvm.Type, off uint64) {
			switch t.TypeKind() {
			case llvm.StructTypeKind:
				for i, et := range t.StructElementTypes() {
					walk(builder.CreateExtractValue(v, i, ""), et, off+td.ElementOffset(t, i))
				}
			case llvm.ArrayTypeKind:
				et, size := t.ElementType(), td.TypeAllocSize(t.ElementType())
				for i := 0; i < t.ArrayLength(); i++ {
					walk(builder.CreateExtractValue(v, i, ""), et, off+uint64(i)*size)
				}
			default:
				a := align
				for a > 1 && off%a != 0 {
					a /= 2
				}
				addr := dest
				if off != 0 {
					addr = builder.CreateInBoundsGEP(i8, dest, []llvm.Value{llvm.ConstInt(ctx.Int64Type(), off, false)}, "")
				}
				part := builder.CreateStore(v, addr)
				part.SetAlignment(int(a))
				setLoc(part, st)
				if t.TypeKind() == llvm.PointerTypeKind {
					ptrs = append(ptrs, part)
				}
			}
		}
		walk(st.Operand(0), st.Operand(0).Type(), 0)
		st.EraseFromParentAsInstruction()
		return ptrs
	}
	// expandAtomicWindow does for an atomic store, atomicrmw xchg or cmpxchg of a pointer what expandWindow
	// does for a plain store (design L2-threads-windows s9): outside the heap the instruction runs as it is;
	// in the heap one asm block tests the bit and, if it is clear, does the operation (xchg, lock cmpxchg),
	// else reports that it skipped. Each register the block writes before its last instruction is written
	// again from its start, so the stop handler can rewind it like the plain window.
	ptrTy := ptrType
	xchgType := llvm.FunctionType(ctx.StructType([]llvm.Type{i32, ptrTy}, false), []llvm.Type{ptrType, i8, ptrType, ptrTy}, false)
	xchgAsm := llvm.InlineAsm(xchgType,
		"1: testb $3, ($2)\n\tjnz 2f\n\txchgq $1, ($4)\n2:\n\t.pushsection lxr_windows,\"awR\"\n\t.quad 1b, 2b\n\t.popsection",
		"={@ccnz},=r,r,r,r,1,~{memory},~{dirflag},~{fpsr},~{flags}", true, false, llvm.InlineAsmDialectATT, false)
	casType := llvm.FunctionType(ctx.StructType([]llvm.Type{i32, i32, ptrTy}, false), []llvm.Type{ptrType, i8, ptrType, ptrTy, ptrTy}, false)
	casAsm := llvm.InlineAsm(casType,
		"1: movl $$1, ${0:k}\n\ttestb $4, ($3)\n\tjnz 2f\n\tmovl $$0, ${0:k}\n\tlock cmpxchgq $6, ($5)\n2:\n\t.pushsection lxr_windows,\"awR\"\n\t.quad 1b, 2b\n\t.popsection",
		"=&r,={@ccz},={ax},r,r,r,r,2,~{memory},~{dirflag},~{fpsr},~{flags}", true, false, llvm.InlineAsmDialectATT, false)
	expandAtomicWindow := func(inst llvm.Value) {
		fn := inst.InstructionParent().Parent()
		oldBlock := inst.InstructionParent()
		op := inst.InstructionOpcode()
		slotOperand := 0
		if op == llvm.Store {
			slotOperand = 1
		}
		builder.SetInsertPointBefore(inst)
		addr := builder.CreatePtrToInt(inst.Operand(slotOperand), uintptrType, "")
		off := builder.CreateSub(addr, builder.CreateLoad(uintptrType, lxrStart, ""), "wb.off")
		inHeap := builder.CreateICmp(llvm.IntULT, off, builder.CreateLoad(uintptrType, lxrSpan, ""), "wb.inheap")
		heapBlock := ctx.AddBasicBlock(fn, "wb.heap")
		plainBlock := ctx.AddBasicBlock(fn, "wb.plain")
		loopBlock := ctx.AddBasicBlock(fn, "wb.window")
		slowBlock := ctx.AddBasicBlock(fn, "wb.slow")
		cont := llvmutil.SplitBasicBlock(builder, inHeap, heapBlock, "wb.cont")
		builder.SetInsertPointAtEnd(oldBlock)
		builder.CreateCondBr(inHeap, heapBlock, plainBlock)
		slot := inst.Operand(slotOperand)
		// outside the heap: the instruction itself
		inst.RemoveFromParentAsInstruction()
		builder.SetInsertPointAtEnd(plainBlock)
		builder.Insert(inst)
		builder.CreateBr(cont)
		builder.SetInsertPointAtEnd(heapBlock)
		base := builder.CreateLoad(uintptrType, lxrTable, "")
		byteAddr := builder.CreateIntToPtr(builder.CreateAdd(base, builder.CreateLShr(off, llvm.ConstInt(uintptrType, 6, false), ""), "wb.byte"), ptrType, "")
		bit := builder.CreateTrunc(builder.CreateAnd(builder.CreateLShr(off, llvm.ConstInt(uintptrType, 3, false), ""), seven, ""), i8, "")
		mask := builder.CreateShl(one8, bit, "wb.mask")
		builder.CreateBr(loopBlock)
		builder.SetInsertPointAtEnd(loopBlock)
		var call, result llvm.Value
		if op == opAtomicCmpXchg {
			call = builder.CreateCall(casType, casAsm, []llvm.Value{byteAddr, mask, slot, inst.Operand(2), inst.Operand(1)}, "wb.cas")
			old := builder.CreateExtractValue(call, 2, "")
			ok := builder.CreateICmp(llvm.IntNE, builder.CreateExtractValue(call, 1, ""), llvm.ConstInt(i32, 0, false), "")
			result = builder.CreateInsertValue(builder.CreateInsertValue(llvm.Undef(inst.Type()), old, 0, ""), ok, 1, "")
		} else {
			val := inst.Operand(1)
			if op == llvm.Store {
				val = inst.Operand(0)
			}
			call = builder.CreateCall(xchgType, xchgAsm, []llvm.Value{byteAddr, mask, slot, val}, "wb.xchg")
			result = builder.CreateExtractValue(call, 1, "")
		}
		setLoc(call, inst)
		skipped := builder.CreateICmp(llvm.IntNE, builder.CreateExtractValue(call, 0, ""), llvm.ConstInt(i32, 0, false), "")
		builder.CreateCondBr(skipped, slowBlock, cont)
		builder.SetInsertPointAtEnd(slowBlock)
		sc := builder.CreateCall(slow.GlobalValueType(), slow, []llvm.Value{slot, llvm.Undef(ptrType)}, "")
		sc.SetInstructionCallConv(slow.FunctionCallConv())
		setLoc(sc, inst)
		builder.CreateBr(loopBlock)
		if op != llvm.Store {
			// the result: the instruction's own outside the heap, the block's inside
			builder.SetInsertPointBefore(cont.FirstInstruction())
			phi := builder.CreatePHI(inst.Type(), "wb.result")
			inst.ReplaceAllUsesWith(phi)
			phi.AddIncoming([]llvm.Value{inst, result}, []llvm.BasicBlock{plainBlock, loopBlock})
		}
	}
	// testBit branches from the end of the current block to slowBlock when bit number n&7 of the byte at
	// addr is set, and to cont otherwise.
	testBit := func(addr, n llvm.Value) llvm.Value {
		bits := builder.CreateLoad(i8, addr, "wb.bits")
		bit := builder.CreateTrunc(builder.CreateAnd(n, seven, ""), i8, "")
		set := builder.CreateAnd(bits, builder.CreateShl(one8, bit, ""), "")
		return builder.CreateICmp(llvm.IntNE, set, llvm.ConstInt(i8, 0, false), "wb.unlogged")
	}

	if exact && windows {
		// Find the store each heap barrier stands for, give every pointer it stores a window and drop the
		// barrier call; barriers whose store is not found keep the plain fast path below (counted).
		var scalars, aggregates, atomics []llvm.Value
		seen := map[llvm.Value]bool{}
		for _, c := range getUses(barrier) {
			if c.IsACallInst().IsNil() || c.CalledValue() != barrier || c.OperandsCount() < 3 {
				continue
			}
			if k := classifyDest(c.Operand(0), c); k == destStack || k == destGlobal {
				continue
			}
			st, aggregate := barrierStore(td, c, c.Operand(0))
			if st.IsNil() {
				if os.Getenv("TINYGO_WB_DEBUG") != "" { // which barrier found no store, and what stopped the search
					fmt.Fprintf(os.Stderr, "no window in %s: slot %s\n", c.InstructionParent().Parent().Name(), strings.TrimSpace(c.Operand(0).String()))
					for i, n := 0, llvm.NextInstruction(c); i < 12 && !n.IsNil(); i, n = i+1, llvm.NextInstruction(n) {
						fmt.Fprintf(os.Stderr, "    %s\n", strings.TrimSpace(n.String()))
					}
				}
				continue
			}
			if !seen[st] {
				seen[st] = true
				switch {
				case aggregate:
					aggregates = append(aggregates, st)
				case st.InstructionOpcode() == llvm.Store && st.Ordering() == llvm.AtomicOrderingNotAtomic:
					scalars = append(scalars, st)
				default:
					atomics = append(atomics, st)
				}
			}
			c.EraseFromParentAsInstruction()
		}
		for _, st := range aggregates {
			scalars = append(scalars, splitStore(st)...)
		}
		for _, st := range scalars {
			expandWindow(st)
			stats.Windows++
			stats.Stores++
		}
		for _, inst := range atomics {
			expandAtomicWindow(inst)
			stats.Windows++
			stats.Stores++
		}
	}

	for _, c := range getUses(barrier) {
		if c.IsACallInst().IsNil() || c.CalledValue() != barrier {
			continue
		}
		if c.OperandsCount() < 3 || c.Operand(0).Type().TypeKind() != llvm.PointerTypeKind {
			// The marker lost its argument (dead argument elimination): there is no slot to test.
			return stats, fmt.Errorf("-gc-barrier=%s: a call of %s has no slot argument any more", mode, writeBarrierFunc)
		}
		slot := c.Operand(0)
		switch classifyDest(slot, c) {
		case destStack:
			stats.SkippedStack++
			c.EraseFromParentAsInstruction()
			continue
		case destGlobal:
			stats.SkippedGlobl++
			c.EraseFromParentAsInstruction()
			continue
		}
		if exact && windows {
			if a := nextAtomic(c); !a.IsNil() {
				// An atomic keeps no plain fast path on threads: it would be stopped between test and write.
				return stats, fmt.Errorf("-gc-barrier=%s: no restartable window for the atomic in %s: %s", mode, c.InstructionParent().Parent().Name(), strings.TrimSpace(a.String()))
			}
			stats.Unwindowed++
		}
		builder.SetInsertPointBefore(c)
		oldBlock := c.InstructionParent()
		var slowBlock, cont llvm.BasicBlock
		if exact {
			// A range check first: only heap slots have a bit.
			addr := builder.CreatePtrToInt(slot, uintptrType, "")
			off := builder.CreateSub(addr, builder.CreateLoad(uintptrType, lxrStart, ""), "wb.off")
			inHeap := builder.CreateICmp(llvm.IntULT, off, builder.CreateLoad(uintptrType, lxrSpan, ""), "wb.inheap")
			heapBlock := ctx.AddBasicBlock(oldBlock.Parent(), "wb.heap")
			cont = llvmutil.SplitBasicBlock(builder, inHeap, heapBlock, "wb.cont")
			builder.SetInsertPointAtEnd(oldBlock)
			builder.CreateCondBr(inHeap, heapBlock, cont)
			builder.SetInsertPointAtEnd(heapBlock)
			base := builder.CreateLoad(uintptrType, lxrTable, "")
			byteAddr := builder.CreateAdd(base, builder.CreateLShr(off, llvm.ConstInt(uintptrType, 6, false), ""), "wb.byte")
			word := builder.CreateLShr(off, llvm.ConstInt(uintptrType, 3, false), "wb.word")
			unlogged := testBit(builder.CreateIntToPtr(byteAddr, ptrType, ""), word)
			slowBlock = ctx.AddBasicBlock(oldBlock.Parent(), "wb.slow")
			builder.CreateCondBr(unlogged, slowBlock, cont)
		} else {
			word := builder.CreateLShr(builder.CreatePtrToInt(slot, uintptrType, ""), llvm.ConstInt(uintptrType, 3, false), "wb.word")
			byteIndex := builder.CreateAnd(builder.CreateLShr(word, llvm.ConstInt(uintptrType, 3, false), ""), llvm.ConstInt(uintptrType, mask, false), "wb.byte")
			addr := builder.CreateInBoundsGEP(tableType, table, []llvm.Value{llvm.ConstInt(uintptrType, 0, false), byteIndex}, "")
			unlogged := testBit(addr, word)
			slowBlock = ctx.AddBasicBlock(oldBlock.Parent(), "wb.slow")
			cont = llvmutil.SplitBasicBlock(builder, unlogged, slowBlock, "wb.cont")
			builder.SetInsertPointAtEnd(oldBlock)
			builder.CreateCondBr(unlogged, slowBlock, cont)
		}
		builder.SetInsertPointAtEnd(slowBlock)
		// SplitBasicBlock replaces PHI nodes (a slot that is a loop variable) with new ones and deletes the old,
		// so the slot must be read again from the call that was updated with them.
		slot = c.Operand(0)
		sc := builder.CreateCall(slow.GlobalValueType(), slow, []llvm.Value{slot, llvm.Undef(ptrType)}, "")
		// LLVM has given internal functions the fast calling convention by now; a call that does not match is
		// undefined behaviour, which instcombine turns into unreachable, taking the whole slow path with it.
		sc.SetInstructionCallConv(slow.FunctionCallConv())
		if loc := c.InstructionDebugLoc(); loc.C != nil {
			sc.InstructionSetDebugLoc(loc)
		}
		builder.CreateBr(cont)
		c.EraseFromParentAsInstruction()
		stats.Stores++ // here: inline fast paths emitted
	}
	return stats, nil
}

// barrierStore finds the store that barrier call c was put before. The pass inserted c right before a
// store into slot, but LLVM's early passes may have split an aggregate store into its words and reordered
// them, or put address arithmetic in between. So it looks further in c's block, passing only instructions
// that cannot write slot: arithmetic, loads, other barrier calls, and stores into words of the same object
// that provably do not overlap slot. It returns an ordinary (not atomic or volatile) store of one pointer
// into slot, or of an aggregate that covers slot (aggregate is then true), or nil: a call, an atomic, a
// store it cannot tell apart from slot, or the end of the block stops the search.
func barrierStore(td llvm.TargetData, c, slot llvm.Value) (st llvm.Value, aggregate bool) {
	sBase, sOff, sOK := constOffset(td, slot)
	same := func(p llvm.Value) bool {
		if p == slot {
			return true
		}
		b, o, ok := constOffset(td, p)
		return sOK && ok && b == sBase && o == sOff
	}
	for inst := llvm.NextInstruction(c); !inst.IsNil(); inst = llvm.NextInstruction(inst) {
		switch inst.InstructionOpcode() {
		case opAtomicRMW:
			// an exchange of a pointer: its own barrier (InsertWriteBarriers)
			if same(inst.Operand(0)) && inst.Operand(1).Type().TypeKind() == llvm.PointerTypeKind && strings.Contains(inst.String(), "atomicrmw xchg") {
				return inst, false
			}
			return llvm.Value{}, false
		case opAtomicCmpXchg:
			if same(inst.Operand(0)) && inst.Operand(2).Type().TypeKind() == llvm.PointerTypeKind {
				return inst, false
			}
			return llvm.Value{}, false
		case llvm.GetElementPtr, llvm.ExtractValue, llvm.InsertValue, llvm.BitCast, llvm.PtrToInt, llvm.IntToPtr,
			llvm.Trunc, llvm.ZExt, llvm.SExt, llvm.Add, llvm.Sub, llvm.Mul, llvm.And, llvm.Or, llvm.Xor, llvm.Shl,
			llvm.LShr, llvm.AShr, llvm.ICmp, llvm.Select:
			continue
		case llvm.Load:
			if inst.IsVolatile() || inst.Ordering() != llvm.AtomicOrderingNotAtomic {
				return llvm.Value{}, false
			}
			continue
		case llvm.Call:
			if callee := inst.CalledValue(); callee == c.CalledValue() || strings.HasPrefix(callee.Name(), "llvm.dbg.") {
				continue // the barrier of another word of the same store, or debug information
			}
			return llvm.Value{}, false
		case llvm.Store:
			if inst.IsVolatile() {
				return llvm.Value{}, false
			}
			if inst.Ordering() != llvm.AtomicOrderingNotAtomic {
				if same(inst.Operand(1)) && inst.Operand(0).Type().TypeKind() == llvm.PointerTypeKind {
					return inst, false // an atomic store of a pointer into the slot
				}
				return llvm.Value{}, false
			}
			val, dest := inst.Operand(0), inst.Operand(1)
			kind := val.Type().TypeKind()
			agg := kind == llvm.StructTypeKind || kind == llvm.ArrayTypeKind
			if dest == slot {
				if kind == llvm.PointerTypeKind || agg {
					return inst, agg
				}
				return llvm.Value{}, false
			}
			dBase, dOff, dOK := constOffset(td, dest)
			if !sOK || !dOK || dBase != sBase {
				return llvm.Value{}, false // may be slot under another name
			}
			size := int64(td.TypeAllocSize(val.Type()))
			if sOff+8 <= dOff || dOff+size <= sOff {
				continue // another word of the same object
			}
			if dOff == sOff && kind == llvm.PointerTypeKind {
				return inst, false // slot under another name
			}
			if agg {
				return inst, true
			}
			return llvm.Value{}, false
		default:
			return llvm.Value{}, false
		}
	}
	return llvm.Value{}, false
}

// addrBase is the part of an address that is not a constant offset: a pointer, or a pointer indexed by a
// variable element number (data[i] of a slice).
type addrBase struct {
	ptr, index llvm.Value
	elem       llvm.Type
}

// constOffset splits an address into a base and a constant byte offset, through getelementptrs whose
// indices are constants, except that the first index of the innermost one may be a variable.
func constOffset(td llvm.TargetData, v llvm.Value) (base addrBase, off int64, ok bool) {
	for !v.IsAGetElementPtrInst().IsNil() || (v.IsAConstantExpr().C != nil && v.Opcode() == llvm.GetElementPtr) {
		t := v.GEPSourceElementType()
		var index llvm.Value
		for i := 1; i < v.OperandsCount(); i++ {
			idx := v.Operand(i)
			if idx.IsAConstantInt().IsNil() {
				if i != 1 {
					return base, 0, false
				}
				index = idx
				continue
			}
			n := idx.SExtValue()
			if i == 1 {
				off += n * int64(td.TypeAllocSize(t))
				continue
			}
			switch t.TypeKind() {
			case llvm.StructTypeKind:
				off += int64(td.ElementOffset(t, int(n)))
				t = t.StructElementTypes()[n]
			case llvm.ArrayTypeKind:
				t = t.ElementType()
				off += n * int64(td.TypeAllocSize(t))
			default:
				return base, 0, false
			}
		}
		if !index.IsNil() {
			return addrBase{v.Operand(0), index, v.GEPSourceElementType()}, off, true
		}
		v = v.Operand(0)
	}
	return addrBase{ptr: v}, off, true
}

// CountWriteBarrierSites counts the barrier sites left in the module once dead code is gone: the calls of
// the runtime's barrier entry points, which in check and full mode are the slow-path calls of the inline
// fast paths. The number InsertWriteBarriers reports counts sites before unused functions are removed.
func CountWriteBarrierSites(mod llvm.Module, mode string) int {
	names := []string{writeBarrierFunc, writeBarrierBulkFunc}
	if mode == "check" || mode == "full" {
		names = []string{writeBarrierSlowFunc, writeBarrierBulkFunc}
	}
	n := 0
	for _, name := range names {
		fn := mod.NamedFunction(name)
		if fn.IsNil() {
			continue
		}
		for _, u := range getUses(fn) {
			if !u.IsACallInst().IsNil() && u.CalledValue() == fn {
				n++
			}
		}
	}
	return n
}

// keepWriteBarrierEntryPoints sets the linkage of the entry points that only ExpandWriteBarriers refers to
// (external keeps them through the dead-code passes, internal lets later passes remove what is unused).
func keepWriteBarrierEntryPoints(mod llvm.Module, mode string, linkage llvm.Linkage) {
	if mode != "check" && mode != "full" {
		return
	}
	for _, name := range []string{writeBarrierFunc, writeBarrierSlowFunc, writeBarrierBulkFunc} {
		if fn := mod.NamedFunction(name); !fn.IsNil() && !fn.IsDeclaration() {
			fn.SetLinkage(linkage)
		}
	}
	for _, name := range []string{unlogTableGlobal, lxrStartGlobal, lxrSpanGlobal, lxrTableGlobal} {
		if g := mod.NamedGlobal(name); !g.IsNil() {
			g.SetLinkage(linkage)
		}
	}
}

// nextAtomic returns the first instruction after barrier call c in its block that writes memory, if it is
// an atomic store, exchange or compare-and-swap; nil otherwise.
func nextAtomic(c llvm.Value) llvm.Value {
	for inst := llvm.NextInstruction(c); !inst.IsNil(); inst = llvm.NextInstruction(inst) {
		switch inst.InstructionOpcode() {
		case opAtomicRMW, opAtomicCmpXchg:
			return inst
		case llvm.Store:
			if inst.Ordering() != llvm.AtomicOrderingNotAtomic {
				return inst
			}
			return llvm.Value{}
		case llvm.Call, llvm.Br, llvm.Ret, llvm.Switch, llvm.Unreachable:
			return llvm.Value{}
		}
	}
	return llvm.Value{}
}
