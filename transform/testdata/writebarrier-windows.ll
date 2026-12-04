; Input of TestExpandWriteBarrierWindows (T-060): barrier calls as InsertWriteBarriers leaves them, in the
; arrangements LLVM's early passes produce, for ExpandWriteBarriers with restartable windows.
target datalayout = "e-m:e-p270:32:32-p271:32:32-p272:64:64-i64:64-i128:128-f80:128-n8:16:32:64-S128"
target triple = "x86_64-unknown-linux-gnu"

%runtime._interface = type { ptr, ptr }

@global = internal global ptr null
@runtime.lxrFastStart = internal global i64 0
@runtime.lxrFastSpan = internal global i64 0
@runtime.lxrFastTable = internal global i64 0

declare void @runtime.other(ptr)

define internal void @runtime.gcWriteBarrier(ptr %slot, ptr %context) {
  store ptr %slot, ptr @global
  ret void
}

define internal void @runtime.gcWriteBarrierSlow(ptr %slot, ptr %context) {
  store ptr %slot, ptr @global
  ret void
}

; a window: the store right after its barrier
define void @adjacent(ptr %obj, ptr %v) {
  call void @runtime.gcWriteBarrier(ptr %obj, ptr undef)
  store ptr %v, ptr %obj, align 8
  ret void
}

; a window: an interface split into its words, the pointer word stored after the type word and through
; another getelementptr than the barrier's
define void @split(ptr %obj, ptr %t, ptr %v) {
  %s = getelementptr inbounds i8, ptr %obj, i64 8
  call void @runtime.gcWriteBarrier(ptr %s, ptr undef)
  store ptr %t, ptr %obj, align 8
  %f = getelementptr inbounds %runtime._interface, ptr %obj, i64 0, i32 1
  store ptr %v, ptr %f, align 8
  ret void
}

; two windows: an aggregate store into data[i], split into its two pointer words
define void @aggregate(ptr %data, i64 %i, %runtime._interface %x) {
  %e = getelementptr inbounds %runtime._interface, ptr %data, i64 %i
  %s = getelementptr inbounds i8, ptr %e, i64 8
  call void @runtime.gcWriteBarrier(ptr %s, ptr undef)
  %d = getelementptr inbounds %runtime._interface, ptr %data, i64 %i
  store %runtime._interface %x, ptr %d, align 8
  ret void
}

; no window: a call between the barrier and the store
define void @call(ptr %obj, ptr %v) {
  call void @runtime.gcWriteBarrier(ptr %obj, ptr undef)
  call void @runtime.other(ptr %v)
  store ptr %v, ptr %obj, align 8
  ret void
}

; no window: a store through a pointer that may be the slot
define void @alias(ptr %obj, ptr %other, ptr %v) {
  call void @runtime.gcWriteBarrier(ptr %obj, ptr undef)
  store ptr %v, ptr %other, align 8
  store ptr %v, ptr %obj, align 8
  ret void
}

; a window: an atomic store (xchg)
define void @atomic(ptr %obj, ptr %v) {
  call void @runtime.gcWriteBarrier(ptr %obj, ptr undef)
  store atomic ptr %v, ptr %obj seq_cst, align 8
  ret void
}

; a window: an exchange, whose result is the old value
define ptr @swap(ptr %obj, ptr %v) {
  call void @runtime.gcWriteBarrier(ptr %obj, ptr undef)
  %old = atomicrmw xchg ptr %obj, ptr %v seq_cst, align 8
  ret ptr %old
}

; a window: a compare-and-swap, whose result is the old value and the success flag
define i1 @cas(ptr %obj, ptr %expected, ptr %v) {
  call void @runtime.gcWriteBarrier(ptr %obj, ptr undef)
  %r = cmpxchg ptr %obj, ptr %expected, ptr %v seq_cst seq_cst, align 8
  %ok = extractvalue { ptr, i1 } %r, 1
  ret i1 %ok
}
