target datalayout = "e-m:e-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"
target triple = "x86_64-unknown-linux-gnu"

@global = global ptr null
@runtime.gcPendingAddr = thread_local global i64 0
@runtime.gcPendingSize = thread_local global i64 0
@globalStruct = global { ptr, i64 } zeroinitializer

; Function Attrs: alwaysinline
declare void @runtime.gcWriteBarrier(ptr) #0

; Function Attrs: alwaysinline
declare void @runtime.gcBulkWriteBarrier(ptr, i64) #0

; Function Attrs: nocallback nofree nounwind willreturn memory(argmem: readwrite)
declare void @llvm.memcpy.p0.p0.i64(ptr noalias writeonly captures(none), ptr noalias readonly captures(none), i64, i1 immarg) #1

; Function Attrs: nocallback nofree nounwind willreturn memory(argmem: readwrite)
declare void @llvm.memmove.p0.p0.i64(ptr writeonly captures(none), ptr readonly captures(none), i64, i1 immarg) #1

; Function Attrs: nocallback nofree nounwind willreturn memory(argmem: write)
declare void @llvm.memset.p0.i64(ptr writeonly captures(none), i8, i64, i1 immarg) #2

define void @storeThroughArg(ptr %obj, ptr %value) {
  %wb.pending = ptrtoint ptr %obj to i64
  store volatile i64 %wb.pending, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 8, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcWriteBarrier(ptr %obj)
  store ptr %value, ptr %obj, align 8
  ret void
}

define void @storeToStackAndGlobal(ptr %value) {
  %slot = alloca ptr, align 8
  store ptr %value, ptr %slot, align 8
  %arr = alloca [4 x ptr], align 8
  %elem = getelementptr inbounds [4 x ptr], ptr %arr, i32 0, i32 2
  store ptr %value, ptr %elem, align 8
  store ptr %value, ptr @global, align 8
  store ptr %value, ptr @globalStruct, align 8
  ret void
}

define void @storeInteger(ptr %obj, i64 %value) {
  store i64 %value, ptr %obj, align 8
  ret void
}

define void @storeStruct(ptr %obj, { ptr, i64, ptr } %value) {
  %wb.pending = ptrtoint ptr %obj to i64
  store volatile i64 %wb.pending, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 24, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcBulkWriteBarrier(ptr %obj, i64 24)
  store { ptr, i64, ptr } %value, ptr %obj, align 8
  ret void
}

define void @storeArray(ptr %obj, [3 x ptr] %value) {
  %wb.pending = ptrtoint ptr %obj to i64
  store volatile i64 %wb.pending, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 24, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcBulkWriteBarrier(ptr %obj, i64 24)
  store [3 x ptr] %value, ptr %obj, align 8
  ret void
}

define void @storeVolatile(ptr %reg, ptr %value) {
  store volatile ptr %value, ptr %reg, align 8
  ret void
}

define ptr @atomicSwap(ptr %obj, ptr %value) {
  %wb.pending = ptrtoint ptr %obj to i64
  store volatile i64 %wb.pending, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 8, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcWriteBarrier(ptr %obj)
  %old = atomicrmw xchg ptr %obj, ptr %value seq_cst, align 8
  ret ptr %old
}

define i64 @atomicAdd(ptr %obj, i64 %value) {
  %old = atomicrmw add ptr %obj, i64 %value seq_cst, align 8
  ret i64 %old
}

define i1 @atomicCompareSwap(ptr %obj, ptr %expected, ptr %value) {
  %wb.pending = ptrtoint ptr %obj to i64
  store volatile i64 %wb.pending, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 8, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcWriteBarrier(ptr %obj)
  %pair = cmpxchg ptr %obj, ptr %expected, ptr %value seq_cst seq_cst, align 8
  %ok = extractvalue { ptr, i1 } %pair, 1
  ret i1 %ok
}

; Function Attrs: noinline
define void @runtime.gcWriteBarrierSlow(ptr %obj) #3 {
  store ptr null, ptr %obj, align 8
  ret void
}

define void @runtime.storeInRuntime(ptr %obj, ptr %value) {
  %wb.pending = ptrtoint ptr %obj to i64
  store volatile i64 %wb.pending, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 8, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcWriteBarrier(ptr %obj)
  store ptr %value, ptr %obj, align 8
  ret void
}

define void @"(*runtime.T).store"(ptr %obj, ptr %value) {
  %wb.pending = ptrtoint ptr %obj to i64
  store volatile i64 %wb.pending, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 8, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcWriteBarrier(ptr %obj)
  store ptr %value, ptr %obj, align 8
  ret void
}

define void @bulkWrites(ptr %dst, ptr %src, i64 %n) {
  %wb.pending = ptrtoint ptr %dst to i64
  store volatile i64 %wb.pending, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 %n, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcBulkWriteBarrier(ptr %dst, i64 %n)
  call void @llvm.memcpy.p0.p0.i64(ptr %dst, ptr %src, i64 %n, i1 false)
  %wb.pending1 = ptrtoint ptr %dst to i64
  store volatile i64 %wb.pending1, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 %n, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcBulkWriteBarrier(ptr %dst, i64 %n)
  call void @llvm.memmove.p0.p0.i64(ptr %dst, ptr %src, i64 %n, i1 false)
  %wb.pending2 = ptrtoint ptr %dst to i64
  store volatile i64 %wb.pending2, ptr @runtime.gcPendingAddr, align 8
  store volatile i64 %n, ptr @runtime.gcPendingSize, align 8
  call void asm sideeffect "", "~{memory}"()
  call void @runtime.gcBulkWriteBarrier(ptr %dst, i64 %n)
  call void @llvm.memset.p0.i64(ptr %dst, i8 0, i64 %n, i1 false)
  ret void
}

define void @bulkWriteToStack(ptr %src, i64 %n) {
  %buf = alloca [64 x i8], align 1
  call void @llvm.memcpy.p0.p0.i64(ptr %buf, ptr %src, i64 %n, i1 false)
  ret void
}

define void @runtime.alloc(ptr %mem, i64 %n) {
  call void @llvm.memset.p0.i64(ptr %mem, i8 0, i64 %n, i1 false)
  ret void
}

attributes #0 = { alwaysinline }
attributes #1 = { nocallback nofree nounwind willreturn memory(argmem: readwrite) }
attributes #2 = { nocallback nofree nounwind willreturn memory(argmem: write) }
attributes #3 = { noinline }
