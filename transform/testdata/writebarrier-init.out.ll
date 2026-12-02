target datalayout = "e-m:e-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"
target triple = "x86_64-unknown-linux-gnu"

%node = type { ptr, i64, %runtime._string }
%runtime._string = type { ptr, i64 }
%runtime._interface = type { ptr, ptr }

@global = internal global ptr null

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

define internal void @runtime.gcWriteBarrierBulk(ptr %dst, i64 %size, ptr %context) {
  ret void
}

define void @heap_store(ptr %p, ptr %q) {
  call void @runtime.gcWriteBarrier(ptr %p, ptr undef)
  store ptr %q, ptr %p, align 8
  ret void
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
  call void @runtime.gcWriteBarrier(ptr %o, ptr undef)
  store ptr %q, ptr %o, align 8
  ret ptr %o
}

define ptr @init_store_after_nil_check(ptr %q) {
entry:
  %o = call ptr @runtime.alloc(i64 16, ptr null, ptr undef)
  %isnil = icmp eq ptr %o, null
  br i1 %isnil, label %throw, label %next

next:                                             ; preds = %entry
  call void @runtime.gcWriteBarrier(ptr %o, ptr undef)
  store ptr %q, ptr %o, align 8
  ret ptr %o

throw:                                            ; preds = %entry
  unreachable
}

define ptr @not_fresh(ptr %q) {
  %o = call ptr @runtime.alloc(i64 16, ptr null, ptr undef)
  call void @runtime.other(ptr %o)
  call void @runtime.gcWriteBarrier(ptr %o, ptr undef)
  store ptr %q, ptr %o, align 8
  ret ptr %o
}

define void @string_store(ptr %p, %runtime._string %s) {
  call void @runtime.gcWriteBarrier(ptr %p, ptr undef)
  store %runtime._string %s, ptr %p, align 8
  ret void
}

define void @interface_store(ptr %p, %runtime._interface %v) {
  %1 = getelementptr inbounds i8, ptr %p, i64 8
  call void @runtime.gcWriteBarrier(ptr %1, ptr undef)
  store %runtime._interface %v, ptr %p, align 8
  ret void
}

define void @struct_store(ptr %p, %node %n) {
  call void @runtime.gcWriteBarrier(ptr %p, ptr undef)
  %1 = getelementptr inbounds i8, ptr %p, i64 16
  call void @runtime.gcWriteBarrier(ptr %1, ptr undef)
  store %node %n, ptr %p, align 8
  ret void
}

define void @array_store(ptr %p, [3 x ptr] %a) {
  call void @runtime.gcWriteBarrier(ptr %p, ptr undef)
  %1 = getelementptr inbounds i8, ptr %p, i64 8
  call void @runtime.gcWriteBarrier(ptr %1, ptr undef)
  %2 = getelementptr inbounds i8, ptr %p, i64 16
  call void @runtime.gcWriteBarrier(ptr %2, ptr undef)
  store [3 x ptr] %a, ptr %p, align 8
  ret void
}

define void @long_array_store(ptr %p, [100 x ptr] %a) {
  call void @runtime.gcWriteBarrierBulk(ptr %p, i64 800, ptr undef)
  store [100 x ptr] %a, ptr %p, align 8
  ret void
}

define void @atomic_store(ptr %p, ptr %q) {
  call void @runtime.gcWriteBarrier(ptr %p, ptr undef)
  store atomic ptr %q, ptr %p seq_cst, align 8
  ret void
}

define ptr @atomic_swap(ptr %p, ptr %q) {
  call void @runtime.gcWriteBarrier(ptr %p, ptr undef)
  %old = atomicrmw xchg ptr %p, ptr %q seq_cst, align 8
  ret ptr %old
}

define i64 @atomic_add_int(ptr %p, i64 %v) {
  %old = atomicrmw add ptr %p, i64 %v seq_cst, align 8
  ret i64 %old
}

define i1 @atomic_cas(ptr %p, ptr %old, ptr %new) {
  call void @runtime.gcWriteBarrier(ptr %p, ptr undef)
  %r = cmpxchg ptr %p, ptr %old, ptr %new seq_cst seq_cst, align 8
  %ok = extractvalue { ptr, i1 } %r, 1
  ret i1 %ok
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
