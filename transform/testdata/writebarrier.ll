target datalayout = "e-m:e-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"
target triple = "x86_64-unknown-linux-gnu"

@global = global ptr null
@runtime.gcPendingAddr = global i64 0
@runtime.gcPendingSize = global i64 0
@globalStruct = global { ptr, i64 } zeroinitializer

declare void @runtime.gcWriteBarrier(ptr)
declare void @runtime.gcBulkWriteBarrier(ptr, i64)
declare void @llvm.memcpy.p0.p0.i64(ptr noalias nocapture writeonly, ptr noalias nocapture readonly, i64, i1 immarg)
declare void @llvm.memmove.p0.p0.i64(ptr nocapture writeonly, ptr nocapture readonly, i64, i1 immarg)
declare void @llvm.memset.p0.i64(ptr nocapture writeonly, i8, i64, i1 immarg)

; A pointer stored through a pointer argument may be a heap field.
define void @storeThroughArg(ptr %obj, ptr %value) {
  store ptr %value, ptr %obj
  ret void
}

; Stores to the stack and to globals need no barrier (both are scanned roots).
define void @storeToStackAndGlobal(ptr %value) {
  %slot = alloca ptr
  store ptr %value, ptr %slot
  %arr = alloca [4 x ptr]
  %elem = getelementptr inbounds [4 x ptr], ptr %arr, i32 0, i32 2
  store ptr %value, ptr %elem
  store ptr %value, ptr @global
  store ptr %value, ptr getelementptr inbounds ({ ptr, i64 }, ptr @globalStruct, i32 0, i32 0)
  ret void
}

; Non-pointer stores never need a barrier.
define void @storeInteger(ptr %obj, i64 %value) {
  store i64 %value, ptr %obj
  ret void
}

; A struct store writes every pointer field: one barrier per pointer, at its
; field offset ({ptr, i64, ptr}: offsets 0 and 16).
define void @storeStruct(ptr %obj, { ptr, i64, ptr } %value) {
  store { ptr, i64, ptr } %value, ptr %obj
  ret void
}

; An array store likewise.
define void @storeArray(ptr %obj, [3 x ptr] %value) {
  store [3 x ptr] %value, ptr %obj
  ret void
}

; Volatile stores are device registers, not heap fields.
define void @storeVolatile(ptr %reg, ptr %value) {
  store volatile ptr %value, ptr %reg
  ret void
}

; An atomic exchange installs a new pointer; an atomic add does not.
define ptr @atomicSwap(ptr %obj, ptr %value) {
  %old = atomicrmw xchg ptr %obj, ptr %value seq_cst
  ret ptr %old
}

define i64 @atomicAdd(ptr %obj, i64 %value) {
  %old = atomicrmw add ptr %obj, i64 %value seq_cst
  ret i64 %old
}

define i1 @atomicCompareSwap(ptr %obj, ptr %expected, ptr %value) {
  %pair = cmpxchg ptr %obj, ptr %expected, ptr %value seq_cst seq_cst
  %ok = extractvalue { ptr, i1 } %pair, 1
  ret i1 %ok
}

; The barrier itself must not run the barrier. Other runtime code does: the
; runtime stores pointers into heap objects (timers, channels, maps) too.
define void @runtime.gcWriteBarrierSlow(ptr %obj) {
  store ptr null, ptr %obj
  ret void
}

define void @runtime.storeInRuntime(ptr %obj, ptr %value) {
  store ptr %value, ptr %obj
  ret void
}

define void @"(*runtime.T).store"(ptr %obj, ptr %value) {
  store ptr %value, ptr %obj
  ret void
}

; Range writes (copy, append, clear, large struct assignment) overwrite pointer
; fields without individual stores: one bulk barrier before each of them.
define void @bulkWrites(ptr %dst, ptr %src, i64 %n) {
  call void @llvm.memcpy.p0.p0.i64(ptr %dst, ptr %src, i64 %n, i1 false)
  call void @llvm.memmove.p0.p0.i64(ptr %dst, ptr %src, i64 %n, i1 false)
  call void @llvm.memset.p0.i64(ptr %dst, i8 0, i64 %n, i1 false)
  ret void
}

; Range writes into the stack or a global need no barrier.
define void @bulkWriteToStack(ptr %src, i64 %n) {
  %buf = alloca [64 x i8]
  call void @llvm.memcpy.p0.p0.i64(ptr %buf, ptr %src, i64 %n, i1 false)
  ret void
}

; The allocator only writes memory it just handed out: exempt.
define void @runtime.alloc(ptr %mem, i64 %n) {
  call void @llvm.memset.p0.i64(ptr %mem, i8 0, i64 %n, i1 false)
  ret void
}
