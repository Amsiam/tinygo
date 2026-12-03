package transform

import (
	"fmt"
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
	unlogTableGlobal     = "runtime.gcBarrierUnlog"     // stand-in table of unlogged bits, one bit per 8-byte word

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
func InsertWriteBarriers(mod llvm.Module, mode string, skipInit bool) (WriteBarrierStats, error) {
	var stats WriteBarrierStats
	bulk := mod.NamedFunction(writeBarrierBulkFunc)
	barrier := mod.NamedFunction(writeBarrierFunc)
	if bulk.IsNil() || barrier.IsNil() {
		return stats, fmt.Errorf("-gc-barrier=%s needs %s and %s in the runtime (build tag gc.barrier.%s)", mode, writeBarrierFunc, writeBarrierBulkFunc, mode)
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
						if k := classifyDest(inst.Operand(0), inst); k == destHeap {
							emitSlot(inst, inst.Operand(0))
							stats.Atomics++
						}
					}
				case opAtomicCmpXchg:
					// Operands: pointer, expected, new.
					if inst.Operand(2).Type().TypeKind() == llvm.PointerTypeKind {
						if k := classifyDest(inst.Operand(0), inst); k == destHeap {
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
						if k := classifyDest(inst.Operand(0), inst); k != destHeap {
							continue // memory that needs no barrier; skipped like the stores
						}
						call(bulk, inst, inst.Operand(0), inst.Operand(2))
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
func ExpandWriteBarriers(mod llvm.Module, mode string) (WriteBarrierStats, error) {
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
	// testBit branches from the end of the current block to slowBlock when bit number n&7 of the byte at
	// addr is set, and to cont otherwise.
	testBit := func(addr, n llvm.Value) llvm.Value {
		bits := builder.CreateLoad(i8, addr, "wb.bits")
		bit := builder.CreateTrunc(builder.CreateAnd(n, seven, ""), i8, "")
		set := builder.CreateAnd(bits, builder.CreateShl(one8, bit, ""), "")
		return builder.CreateICmp(llvm.IntNE, set, llvm.ConstInt(i8, 0, false), "wb.unlogged")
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
