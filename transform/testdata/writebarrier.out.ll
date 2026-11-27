target datalayout = "e-m:e-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"
target triple = "x86_64-unknown-linux-gnu"

@global = global ptr null
@globalStruct = global { ptr, i64 } zeroinitializer

; Function Attrs: alwaysinline
declare void @runtime.gcWriteBarrier(ptr) #0

define void @storeThroughArg(ptr %obj, ptr %value) {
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
  call void @runtime.gcWriteBarrier(ptr %obj)
  %wb.field = getelementptr inbounds i8, ptr %obj, i64 16
  call void @runtime.gcWriteBarrier(ptr %wb.field)
  store { ptr, i64, ptr } %value, ptr %obj, align 8
  ret void
}

define void @storeArray(ptr %obj, [3 x ptr] %value) {
  call void @runtime.gcWriteBarrier(ptr %obj)
  %wb.field = getelementptr inbounds i8, ptr %obj, i64 8
  call void @runtime.gcWriteBarrier(ptr %wb.field)
  %wb.field1 = getelementptr inbounds i8, ptr %obj, i64 16
  call void @runtime.gcWriteBarrier(ptr %wb.field1)
  store [3 x ptr] %value, ptr %obj, align 8
  ret void
}

define void @storeVolatile(ptr %reg, ptr %value) {
  store volatile ptr %value, ptr %reg, align 8
  ret void
}

define ptr @atomicSwap(ptr %obj, ptr %value) {
  call void @runtime.gcWriteBarrier(ptr %obj)
  %old = atomicrmw xchg ptr %obj, ptr %value seq_cst, align 8
  ret ptr %old
}

define i64 @atomicAdd(ptr %obj, i64 %value) {
  %old = atomicrmw add ptr %obj, i64 %value seq_cst, align 8
  ret i64 %old
}

define i1 @atomicCompareSwap(ptr %obj, ptr %expected, ptr %value) {
  call void @runtime.gcWriteBarrier(ptr %obj)
  %pair = cmpxchg ptr %obj, ptr %expected, ptr %value seq_cst seq_cst, align 8
  %ok = extractvalue { ptr, i1 } %pair, 1
  ret i1 %ok
}

; Function Attrs: noinline
define void @runtime.gcWriteBarrierSlow(ptr %obj) #1 {
  store ptr null, ptr %obj, align 8
  ret void
}

define void @runtime.storeInRuntime(ptr %obj, ptr %value) {
  call void @runtime.gcWriteBarrier(ptr %obj)
  store ptr %value, ptr %obj, align 8
  ret void
}

define void @"(*runtime.T).store"(ptr %obj, ptr %value) {
  call void @runtime.gcWriteBarrier(ptr %obj)
  store ptr %value, ptr %obj, align 8
  ret void
}

attributes #0 = { alwaysinline }
attributes #1 = { noinline }
