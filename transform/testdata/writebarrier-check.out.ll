target datalayout = "e-m:e-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"
target triple = "x86_64-unknown-linux-gnu"

%node = type { ptr, i64, %runtime._string }
%runtime._string = type { ptr, i64 }
%runtime._interface = type { ptr, ptr }

@global = internal global ptr null
@runtime.gcBarrierUnlog = internal global [1048576 x i8] zeroinitializer

declare noalias nonnull ptr @runtime.alloc(i64, ptr, ptr)

declare void @runtime.other(ptr)

declare void @runtime.memcpy(ptr, ptr, i64, ptr)

; Function Attrs: nocallback nofree nounwind willreturn memory(argmem: readwrite)
declare void @llvm.memmove.p0.p0.i64(ptr nocapture writeonly, ptr nocapture readonly, i64, i1 immarg) #0

; Function Attrs: nocallback nofree nounwind willreturn memory(argmem: readwrite)
declare void @llvm.memcpy.p0.p0.i64(ptr noalias nocapture writeonly, ptr noalias nocapture readonly, i64, i1 immarg) #0

; Function Attrs: nocallback nofree nounwind willreturn memory(argmem: write)
declare void @llvm.memset.p0.i64(ptr nocapture writeonly, i8, i64, i1 immarg) #1

define internal void @runtime.gcWriteBarrier(ptr %slot, ptr %context) {
  store ptr %slot, ptr @global, align 8
  ret void
}

define internal void @runtime.gcWriteBarrierSlow(ptr %slot, ptr %context) {
  %i = ptrtoint ptr %slot to i64
  %w = lshr i64 %i, 3
  %b = lshr i64 %w, 3
  %m = and i64 %b, 1048575
  %p = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %m
  store i8 0, ptr %p, align 1
  ret void
}

define internal void @runtime.gcWriteBarrierBulk(ptr %dst, i64 %size, ptr %context) {
  ret void
}

define void @heap_store(ptr %p, ptr %q) {
  %1 = ptrtoint ptr %p to i64
  %wb.word = lshr i64 %1, 3
  %2 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %3, align 1
  %4 = and i64 %wb.word, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits, %6
  %wb.unlogged = icmp ne i8 %7, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

wb.cont:                                          ; preds = %wb.slow, %0
  store ptr %q, ptr %p, align 8
  ret void

wb.slow:                                          ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %p, ptr undef)
  br label %wb.cont
}

define void @int_store(ptr %p, i64 %v) {
  store i64 %v, ptr %p, align 8
  ret void
}

define void @stack_store(ptr %q) {
  %slot = alloca ptr, align 8
  store ptr %q, ptr %slot, align 8
  ret void
}

define void @global_store(ptr %q) {
  store ptr %q, ptr @global, align 8
  ret void
}

define void @stack_field_store(ptr %q) {
  %obj = alloca %node, align 8
  %f = getelementptr inbounds %node, ptr %obj, i32 0, i32 2
  store %runtime._string zeroinitializer, ptr %f, align 8
  store ptr %q, ptr %obj, align 8
  ret void
}

define ptr @init_store(ptr %q) {
  %o = call ptr @runtime.alloc(i64 16, ptr null, ptr undef)
  %1 = ptrtoint ptr %o to i64
  %wb.word = lshr i64 %1, 3
  %2 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %3, align 1
  %4 = and i64 %wb.word, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits, %6
  %wb.unlogged = icmp ne i8 %7, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

wb.cont:                                          ; preds = %wb.slow, %0
  store ptr %q, ptr %o, align 8
  ret ptr %o

wb.slow:                                          ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %o, ptr undef)
  br label %wb.cont
}

define ptr @init_store_after_nil_check(ptr %q) {
entry:
  %o = call ptr @runtime.alloc(i64 16, ptr null, ptr undef)
  %isnil = icmp eq ptr %o, null
  br i1 %isnil, label %throw, label %next

next:                                             ; preds = %entry
  %0 = ptrtoint ptr %o to i64
  %wb.word = lshr i64 %0, 3
  %1 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %1, 1048575
  %2 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %2, align 1
  %3 = and i64 %wb.word, 7
  %4 = trunc i64 %3 to i8
  %5 = shl i8 1, %4
  %6 = and i8 %wb.bits, %5
  %wb.unlogged = icmp ne i8 %6, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

throw:                                            ; preds = %entry
  unreachable

wb.cont:                                          ; preds = %wb.slow, %next
  store ptr %q, ptr %o, align 8
  ret ptr %o

wb.slow:                                          ; preds = %next
  call void @runtime.gcWriteBarrierSlow(ptr %o, ptr undef)
  br label %wb.cont
}

define ptr @not_fresh(ptr %q) {
  %o = call ptr @runtime.alloc(i64 16, ptr null, ptr undef)
  call void @runtime.other(ptr %o)
  %1 = ptrtoint ptr %o to i64
  %wb.word = lshr i64 %1, 3
  %2 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %3, align 1
  %4 = and i64 %wb.word, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits, %6
  %wb.unlogged = icmp ne i8 %7, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

wb.cont:                                          ; preds = %wb.slow, %0
  store ptr %q, ptr %o, align 8
  ret ptr %o

wb.slow:                                          ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %o, ptr undef)
  br label %wb.cont
}

define void @string_store(ptr %p, %runtime._string %s) {
  %1 = ptrtoint ptr %p to i64
  %wb.word = lshr i64 %1, 3
  %2 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %3, align 1
  %4 = and i64 %wb.word, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits, %6
  %wb.unlogged = icmp ne i8 %7, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

wb.cont:                                          ; preds = %wb.slow, %0
  store %runtime._string %s, ptr %p, align 8
  ret void

wb.slow:                                          ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %p, ptr undef)
  br label %wb.cont
}

define void @interface_store(ptr %p, %runtime._interface %v) {
  %1 = getelementptr inbounds i8, ptr %p, i64 8
  %2 = ptrtoint ptr %1 to i64
  %wb.word = lshr i64 %2, 3
  %3 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %3, 1048575
  %4 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %4, align 1
  %5 = and i64 %wb.word, 7
  %6 = trunc i64 %5 to i8
  %7 = shl i8 1, %6
  %8 = and i8 %wb.bits, %7
  %wb.unlogged = icmp ne i8 %8, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

wb.cont:                                          ; preds = %wb.slow, %0
  store %runtime._interface %v, ptr %p, align 8
  ret void

wb.slow:                                          ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %1, ptr undef)
  br label %wb.cont
}

define void @struct_store(ptr %p, %node %n) {
  %1 = ptrtoint ptr %p to i64
  %wb.word1 = lshr i64 %1, 3
  %2 = lshr i64 %wb.word1, 3
  %wb.byte2 = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte2
  %wb.bits3 = load i8, ptr %3, align 1
  %4 = and i64 %wb.word1, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits3, %6
  %wb.unlogged4 = icmp ne i8 %7, 0
  br i1 %wb.unlogged4, label %wb.slow5, label %wb.cont6

wb.cont:                                          ; preds = %wb.slow, %wb.cont6
  store %node %n, ptr %p, align 8
  ret void

wb.slow:                                          ; preds = %wb.cont6
  call void @runtime.gcWriteBarrierSlow(ptr %8, ptr undef)
  br label %wb.cont

wb.cont6:                                         ; preds = %wb.slow5, %0
  %8 = getelementptr inbounds i8, ptr %p, i64 16
  %9 = ptrtoint ptr %8 to i64
  %10 = lshr i64 %9, 3
  %11 = lshr i64 %10, 3
  %12 = and i64 %11, 1048575
  %13 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %12
  %14 = load i8, ptr %13, align 1
  %15 = and i64 %10, 7
  %16 = trunc i64 %15 to i8
  %17 = shl i8 1, %16
  %18 = and i8 %14, %17
  %19 = icmp ne i8 %18, 0
  br i1 %19, label %wb.slow, label %wb.cont

wb.slow5:                                         ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %p, ptr undef)
  br label %wb.cont6
}

define void @array_store(ptr %p, [3 x ptr] %a) {
  %1 = ptrtoint ptr %p to i64
  %wb.word = lshr i64 %1, 3
  %2 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %3, align 1
  %4 = and i64 %wb.word, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits, %6
  %wb.unlogged = icmp ne i8 %7, 0
  br i1 %wb.unlogged, label %wb.slow7, label %wb.cont8

wb.cont:                                          ; preds = %wb.slow, %wb.cont6
  store [3 x ptr] %a, ptr %p, align 8
  ret void

wb.slow:                                          ; preds = %wb.cont6
  call void @runtime.gcWriteBarrierSlow(ptr %8, ptr undef)
  br label %wb.cont

wb.cont6:                                         ; preds = %wb.slow5, %wb.cont8
  %8 = getelementptr inbounds i8, ptr %p, i64 16
  %9 = ptrtoint ptr %8 to i64
  %10 = lshr i64 %9, 3
  %11 = lshr i64 %10, 3
  %12 = and i64 %11, 1048575
  %13 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %12
  %14 = load i8, ptr %13, align 1
  %15 = and i64 %10, 7
  %16 = trunc i64 %15 to i8
  %17 = shl i8 1, %16
  %18 = and i8 %14, %17
  %19 = icmp ne i8 %18, 0
  br i1 %19, label %wb.slow, label %wb.cont

wb.slow5:                                         ; preds = %wb.cont8
  call void @runtime.gcWriteBarrierSlow(ptr %20, ptr undef)
  br label %wb.cont6

wb.cont8:                                         ; preds = %wb.slow7, %0
  %20 = getelementptr inbounds i8, ptr %p, i64 8
  %21 = ptrtoint ptr %20 to i64
  %22 = lshr i64 %21, 3
  %23 = lshr i64 %22, 3
  %24 = and i64 %23, 1048575
  %25 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %24
  %26 = load i8, ptr %25, align 1
  %27 = and i64 %22, 7
  %28 = trunc i64 %27 to i8
  %29 = shl i8 1, %28
  %30 = and i8 %26, %29
  %31 = icmp ne i8 %30, 0
  br i1 %31, label %wb.slow5, label %wb.cont6

wb.slow7:                                         ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %p, ptr undef)
  br label %wb.cont8
}

define void @long_array_store(ptr %p, [100 x ptr] %a) {
  call void @runtime.gcWriteBarrierBulk(ptr %p, i64 800, ptr undef)
  store [100 x ptr] %a, ptr %p, align 8
  ret void
}

define void @atomic_store(ptr %p, ptr %q) {
  %1 = ptrtoint ptr %p to i64
  %wb.word = lshr i64 %1, 3
  %2 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %3, align 1
  %4 = and i64 %wb.word, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits, %6
  %wb.unlogged = icmp ne i8 %7, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

wb.cont:                                          ; preds = %wb.slow, %0
  store atomic ptr %q, ptr %p seq_cst, align 8
  ret void

wb.slow:                                          ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %p, ptr undef)
  br label %wb.cont
}

define ptr @atomic_swap(ptr %p, ptr %q) {
  %1 = ptrtoint ptr %p to i64
  %wb.word = lshr i64 %1, 3
  %2 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %3, align 1
  %4 = and i64 %wb.word, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits, %6
  %wb.unlogged = icmp ne i8 %7, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

wb.cont:                                          ; preds = %wb.slow, %0
  %8 = atomicrmw xchg ptr %p, ptr %q seq_cst, align 8
  ret ptr %8

wb.slow:                                          ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %p, ptr undef)
  br label %wb.cont
}

define i64 @atomic_add_int(ptr %p, i64 %v) {
  %old = atomicrmw add ptr %p, i64 %v seq_cst, align 8
  ret i64 %old
}

define i1 @atomic_cas(ptr %p, ptr %old, ptr %new) {
  %1 = ptrtoint ptr %p to i64
  %wb.word = lshr i64 %1, 3
  %2 = lshr i64 %wb.word, 3
  %wb.byte = and i64 %2, 1048575
  %3 = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %wb.byte
  %wb.bits = load i8, ptr %3, align 1
  %4 = and i64 %wb.word, 7
  %5 = trunc i64 %4 to i8
  %6 = shl i8 1, %5
  %7 = and i8 %wb.bits, %6
  %wb.unlogged = icmp ne i8 %7, 0
  br i1 %wb.unlogged, label %wb.slow, label %wb.cont

wb.cont:                                          ; preds = %wb.slow, %0
  %8 = cmpxchg ptr %p, ptr %old, ptr %new seq_cst seq_cst, align 8
  %9 = extractvalue { ptr, i1 } %8, 1
  ret i1 %9

wb.slow:                                          ; preds = %0
  call void @runtime.gcWriteBarrierSlow(ptr %p, ptr undef)
  br label %wb.cont
}

define void @bulk_tagged(ptr %d, ptr %s, i64 %n) {
  call void @runtime.gcWriteBarrierBulk(ptr %d, i64 %n, ptr undef)
  call void @llvm.memmove.p0.p0.i64(ptr %d, ptr %s, i64 %n, i1 false), !tinygo.ptrbulk !0
  call void @runtime.gcWriteBarrierBulk(ptr %d, i64 %n, ptr undef)
  call void @llvm.memset.p0.i64(ptr %d, i8 0, i64 %n, i1 false), !tinygo.ptrbulk !0
  ret void
}

define void @bulk_untagged(ptr %d, ptr %s, i64 %n) {
  call void @llvm.memcpy.p0.p0.i64(ptr %d, ptr %s, i64 %n, i1 false)
  ret void
}

define void @bulk_tagged_stack(ptr %s) {
  %buf = alloca [4 x ptr], align 8
  call void @llvm.memcpy.p0.p0.i64(ptr %buf, ptr %s, i64 32, i1 false), !tinygo.ptrbulk !0
  ret void
}

define void @runtime_copy(ptr %d, ptr %s, i64 %n) {
  call void @runtime.memcpy(ptr %d, ptr %s, i64 %n, ptr undef)
  ret void
}

attributes #0 = { nocallback nofree nounwind willreturn memory(argmem: readwrite) }
attributes #1 = { nocallback nofree nounwind willreturn memory(argmem: write) }

!0 = !{!"ptrs"}
