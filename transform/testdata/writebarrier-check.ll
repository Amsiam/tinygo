target datalayout = "e-m:e-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"
target triple = "x86_64-unknown-linux-gnu"

%runtime._string = type { ptr, i64 }
%runtime._interface = type { ptr, ptr }
%node = type { ptr, i64, %runtime._string }

@global = internal global ptr null

declare noalias nonnull ptr @runtime.alloc(i64, ptr, ptr)
declare void @runtime.other(ptr)
declare void @runtime.memcpy(ptr, ptr, i64, ptr)
declare void @llvm.memmove.p0.p0.i64(ptr, ptr, i64, i1)
declare void @llvm.memcpy.p0.p0.i64(ptr, ptr, i64, i1)
declare void @llvm.memset.p0.i64(ptr, i8, i64, i1)

define internal void @runtime.gcWriteBarrier(ptr %slot, ptr %context) {
  store ptr %slot, ptr @global
  ret void
}

@runtime.gcBarrierUnlog = internal global [1048576 x i8] zeroinitializer

define internal void @runtime.gcWriteBarrierSlow(ptr %slot, ptr %context) {
  %i = ptrtoint ptr %slot to i64
  %w = lshr i64 %i, 3
  %b = lshr i64 %w, 3
  %m = and i64 %b, 1048575
  %p = getelementptr inbounds [1048576 x i8], ptr @runtime.gcBarrierUnlog, i64 0, i64 %m
  store i8 0, ptr %p
  ret void
}

define internal void @runtime.gcWriteBarrierBulk(ptr %dst, i64 %size, ptr %context) {
  ret void
}

; A pointer into memory that may be on the heap: barrier.
define void @heap_store(ptr %p, ptr %q) {
  store ptr %q, ptr %p
  ret void
}

; Not pointers: nothing to do.
define void @int_store(ptr %p, i64 %v) {
  store i64 %v, ptr %p
  ret void
}

; Stack slots and globals are not heap memory.
define void @stack_store(ptr %q) {
  %slot = alloca ptr
  store ptr %q, ptr %slot
  ret void
}

define void @global_store(ptr %q) {
  store ptr %q, ptr @global
  ret void
}

; A field of a stack object, through address arithmetic.
define void @stack_field_store(ptr %q) {
  %obj = alloca %node
  %f = getelementptr inbounds %node, ptr %obj, i32 0, i32 2
  store %runtime._string zeroinitializer, ptr %f
  store ptr %q, ptr %obj
  ret void
}

; Initialising stores into an object allocated just before: no barrier.
define ptr @init_store(ptr %q) {
  %o = call ptr @runtime.alloc(i64 16, ptr null, ptr undef)
  store ptr %q, ptr %o
  ret ptr %o
}

; The nil check after an allocation ends the block; the store is still initialising.
define ptr @init_store_after_nil_check(ptr %q) {
entry:
  %o = call ptr @runtime.alloc(i64 16, ptr null, ptr undef)
  %isnil = icmp eq ptr %o, null
  br i1 %isnil, label %throw, label %next
next:
  store ptr %q, ptr %o
  ret ptr %o
throw:
  unreachable
}

; A call in between lets something else see the object: barrier.
define ptr @not_fresh(ptr %q) {
  %o = call ptr @runtime.alloc(i64 16, ptr null, ptr undef)
  call void @runtime.other(ptr %o)
  store ptr %q, ptr %o
  ret ptr %o
}

; A string has one pointer word; a slice-like struct too; an interface has two words but only the second
; can point into the heap.
define void @string_store(ptr %p, %runtime._string %s) {
  store %runtime._string %s, ptr %p
  ret void
}

define void @interface_store(ptr %p, %runtime._interface %v) {
  store %runtime._interface %v, ptr %p
  ret void
}

; Pointer words at offsets 0 and 16 of a struct.
define void @struct_store(ptr %p, %node %n) {
  store %node %n, ptr %p
  ret void
}

; A short array of pointers: one call per element.
define void @array_store(ptr %p, [3 x ptr] %a) {
  store [3 x ptr] %a, ptr %p
  ret void
}

; A long array of pointers: one bulk call for the whole store.
define void @long_array_store(ptr %p, [100 x ptr] %a) {
  store [100 x ptr] %a, ptr %p
  ret void
}

define void @atomic_store(ptr %p, ptr %q) {
  store atomic ptr %q, ptr %p seq_cst, align 8
  ret void
}

define ptr @atomic_swap(ptr %p, ptr %q) {
  %old = atomicrmw xchg ptr %p, ptr %q seq_cst
  ret ptr %old
}

define i64 @atomic_add_int(ptr %p, i64 %v) {
  %old = atomicrmw add ptr %p, i64 %v seq_cst
  ret i64 %old
}

define i1 @atomic_cas(ptr %p, ptr %old, ptr %new) {
  %r = cmpxchg ptr %p, ptr %old, ptr %new seq_cst seq_cst
  %ok = extractvalue { ptr, i1 } %r, 1
  ret i1 %ok
}

; Bulk operations: only those the compiler tagged are instrumented.
define void @bulk_tagged(ptr %d, ptr %s, i64 %n) {
  call void @llvm.memmove.p0.p0.i64(ptr %d, ptr %s, i64 %n, i1 false), !tinygo.ptrbulk !0
  call void @llvm.memset.p0.i64(ptr %d, i8 0, i64 %n, i1 false), !tinygo.ptrbulk !0
  ret void
}

define void @bulk_untagged(ptr %d, ptr %s, i64 %n) {
  call void @llvm.memcpy.p0.p0.i64(ptr %d, ptr %s, i64 %n, i1 false)
  ret void
}

define void @bulk_tagged_stack(ptr %s) {
  %buf = alloca [4 x ptr]
  call void @llvm.memcpy.p0.p0.i64(ptr %buf, ptr %s, i64 32, i1 false), !tinygo.ptrbulk !0
  ret void
}

define void @runtime_copy(ptr %d, ptr %s, i64 %n) {
  call void @runtime.memcpy(ptr %d, ptr %s, i64 %n, ptr undef)
  ret void
}

!0 = !{!"ptrs"}
