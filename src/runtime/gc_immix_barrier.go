//go:build gc.immix && gcbarrier

package runtime

// Field-logging write barrier for the Immix collector (-tags=gcbarrier).
//
// Reference: Zhao, Blackburn, McKinley, "Low-Latency, High-Throughput Garbage
// Collection" (LXR), PLDI 2022, section 3.2 (coalescing reference counting with
// a field-logging barrier).
//
// The compiler (transform/writebarrier.go) calls gcWriteBarrier(addr) before
// every store of a pointer into possibly-heap memory. There is one "unlogged"
// bit per pointer-sized word of the heap. The first time an unlogged field is
// written in an epoch (the time between two collections), the slow path clears
// the bit and records {field address, old value} in the log. The collector can
// then decrement the old referent and, at the next pause, read the field's new
// value from its address (coalescing: later writes to the field cost nothing).
//
// Which fields are unlogged: at every collection the fields of all surviving
// (mature) objects that can hold pointers are marked unlogged. Objects allocated
// since the last collection are "young": their bits are clear, so initialising
// stores need no logging (LXR calls these implicitly dead if never referenced).
//
// In this milestone nothing consumes the log yet (there is no reference
// counting): the log is emptied at every collection. That is exactly what is
// needed to measure the barrier's own cost with the collector otherwise
// unchanged.
//
// Known limitations, listed in DESIGN.md: a thread stopped by the collector's
// signal between the barrier and its store (M5), two threads racing on one
// field, and stores made by the runtime itself (bulk barriers, next step).

import (
	"internal/task"
	"math/bits"
	"sync/atomic"
	"unsafe"
)

const gcBarrier = true

type barrierEntry struct {
	addr uintptr // address of the field that was overwritten
	old  uintptr // the value it held before
}

var (
	unloggedBits   unsafe.Pointer // one bit per pointer-sized word of the heap
	gcHeapSpan     uintptr        // size in bytes of the usable heap, for the fast path
	barrierLog     unsafe.Pointer // []barrierEntry
	barrierLogCap  uint64         // entries the log can hold (see initBarrier)
	barrierTop     uint64         // next free log entry (atomic)
	barrierSlowN   uint64         // slow path executions in the current epoch (atomic)
	barrierSlowAll uint64         // slow path executions since start (atomic)
)

func initBarrier() {
	words := maxBlocks * blockSize / 8
	unloggedBits = reserve((words + 63) / 64 * 8)
	initLayouts()
	// One entry per heap word is the most the log ever needs. Logging a word
	// clears its unlogged bit, so each word has one logger. Bits are set again only
	// during a pause: for objects it promotes (young until then, so not logged
	// yet), and by the sweep and the re-arm, after which nothing is logged until
	// barrierEpochEnd has emptied the log. So the log cannot overflow, however much
	// the mutators store; the check in barrierAppend is an assertion. The log is
	// large (2 GiB for a 1 GiB heap), but only the pages an epoch uses are touched.
	barrierLogCap = uint64(words)
	barrierLog = reserve(words * unsafe.Sizeof(barrierEntry{}))
	gcHeapSpan = heapBlocks << blockShift
	if gcCheck {
		initCheck()
	}
}

func barrierHeapGrew() { gcHeapSpan = heapBlocks << blockShift }

// gcWriteBarrier is the fast path. It is inlined at every pointer store.
//
//go:inline
func gcWriteBarrier(addr unsafe.Pointer) {
	off := uintptr(addr) - heapBase
	if off < gcHeapSpan {
		w := *(*uint64)(unsafe.Add(unloggedBits, (off>>9)<<3))
		if w>>((off>>3)&63)&1 != 0 {
			gcWriteBarrierSlow(addr)
		}
		barrierDelay()
	}
}

// gcWriteBarrierSlow logs the field's old value, once per epoch.
//
//go:noinline
func gcWriteBarrierSlow(addr unsafe.Pointer) {
	barrierLogWord((uintptr(addr) - heapBase) >> 3)
}

// barrierLogWord logs the heap word with index i (address heapBase + 8*i) if it
// is still unlogged.
func barrierLogWord(i uintptr) {
	mask := uint64(1) << (i & 63)
	addr := heapBase + i<<3
	// Read the old value BEFORE clearing the bit. Once the bit is clear, another
	// thread that checks the same field skips logging and may store at once, so a
	// read after the clear could see its new value instead of the old one. Read
	// first, the value cannot have changed yet: every store to this field is
	// preceded by a barrier that, if the bit is still set, also reads it first.
	old := *(*uintptr)(unsafe.Pointer(addr))
	// From the claim (clearing the bit) to the append the thread must not be
	// stopped: a pause in between would leave a field marked as logged with no
	// entry in the log, and the pending-range pre-log cannot repair that. A stop
	// request that arrives in these few instructions is served right after them.
	ta := task.EnterNoStop()
	// Clearing the bit atomically makes exactly one thread the logger.
	if atomic.AndUint64(bmWord(unloggedBits, i), ^mask)&mask != 0 {
		barrierAppend(addr, old)
	}
	task.LeaveNoStop(ta)
}

// barrierAppend adds an entry to the log.
func barrierAppend(addr, old uintptr) {
	n := atomic.AddUint64(&barrierTop, 1) - 1
	if n >= barrierLogCap {
		runtimeFatal("gc: write barrier log overflow")
	}
	e := (*barrierEntry)(unsafe.Add(barrierLog, uintptr(n)*unsafe.Sizeof(barrierEntry{})))
	e.addr = addr
	e.old = old
	atomic.AddUint64(&barrierSlowN, 1)
}

// gcBulkWriteBarrier is called before memcpy, memmove and memset overwrite the
// size bytes at dst (the compiler inserts it, see transform/writebarrier.go).
// Those operations write pointer fields without the compiler seeing individual
// stores, so every field of the range that is still unlogged gets logged,
// treating every word as a potential pointer field. That is harmless: the
// collector ignores values that do not point into the heap. Destinations that
// hold no pointers (noscan objects, young objects) have no unlogged bits, so
// this costs one bitmap word per 512 bytes of the range and logs nothing.
//
// The first part is inlined at every call: copies are mostly small and mostly
// have nothing to log, so a range outside the heap, or a short range whose few
// bitmap bits are all clear, returns without a call.
//
//go:inline
func gcBulkWriteBarrier(dst unsafe.Pointer, size uintptr) {
	off := uintptr(dst) - heapBase
	if size == 0 || off >= gcHeapSpan {
		return
	}
	if size <= 64 {
		first, last := off>>3, (off+size-1)>>3
		if first>>6 == last>>6 { // inside one bitmap word
			w := *(*uint64)(unsafe.Add(unloggedBits, (first>>6)<<3))
			if w&(^uint64(0)>>(63-(last-first))<<(first&63)) == 0 {
				return
			}
		}
	}
	gcBulkWriteBarrierSlow(dst, size)
}

// gcBulkWriteBarrierSlow is the general case of gcBulkWriteBarrier.
//
//go:noinline
func gcBulkWriteBarrierSlow(dst unsafe.Pointer, size uintptr) {
	off := uintptr(dst) - heapBase
	if off >= gcHeapSpan {
		return
	}
	end := off + size // exclusive
	if end > gcHeapSpan {
		end = gcHeapSpan
	}
	first := off >> 3
	last := (end - 1) >> 3 // inclusive word index
	for wi := first >> 6; wi <= last>>6; wi++ {
		w := *(*uint64)(unsafe.Add(unloggedBits, wi<<3))
		if w == 0 {
			continue
		}
		// Keep only the bits inside [first, last].
		if wi == first>>6 {
			w &= ^uint64(0) << (first & 63)
		}
		if wi == last>>6 {
			w &= ^uint64(0) >> (63 - last&63)
		}
		for w != 0 {
			b := uintptr(bits.TrailingZeros64(w))
			w &= w - 1
			barrierLogWord(wi<<6 + b)
		}
	}
}

// bitRange sets (or clears) the bits [lo, hi] of the unlogged bitmap. Only the
// collector uses it, with the world stopped.
func unloggedRange(lo, hi uintptr, set bool) {
	for i := lo; i <= hi; {
		w := bmWord(unloggedBits, i)
		first := i & 63
		last := uintptr(63)
		if hi-(i&^63) < 63 {
			last = hi - (i &^ 63)
		}
		mask := ^uint64(0) >> (63 - (last - first)) << first
		if set {
			*w |= mask
		} else {
			*w &^= mask
		}
		i = (i &^ 63) + 64
	}
}

// barrierObjectLive marks the fields of a surviving object, given as granules
// [s, e], unlogged. Objects without pointers never need the barrier.
func barrierObjectLive(s, e uintptr) {
	if bmGet(noscanBits, s) {
		return
	}
	// A granule is two pointer-sized words. Only the words the layout says are
	// pointers become unlogged; the others are never the target of a barrier.
	layout, known := layoutOf(s)
	if !known {
		unloggedRange(s*2, (e+1)*2-1, true)
		return
	}
	first, n := s*2, (e+1-s)*2
	if layout&1 != 0 {
		// Inline layout: decode it once and set the bits a 64-word chunk at a time.
		size := (layout >> 1) & (1<<checkSizeBits - 1)
		if size == 0 {
			return
		}
		pat := layout >> (1 + checkSizeBits)
		for done := uintptr(0); done < n; done += 64 {
			chunk := n - done
			if chunk > 64 {
				chunk = 64
			}
			var m uint64
			for k := uintptr(0); k < chunk; k++ {
				m |= uint64(pat>>((done+k)%size)&1) << k
			}
			unloggedOr(first+done, m)
		}
		return
	}
	for k := uintptr(0); k < n; k++ {
		if layoutIsPointer(layout, k) {
			bmSet(unloggedBits, first+k)
		}
	}
}

// unloggedOr sets the bits of m (bit k is word i+k) in the unlogged bitmap. The
// world is stopped, so plain read-modify-writes are fine. The 64 bits may
// straddle two bitmap words.
func unloggedOr(i uintptr, m uint64) {
	if m == 0 {
		return
	}
	w := bmWord(unloggedBits, i)
	sh := i & 63
	*w |= m << sh
	if sh != 0 && m>>(64-sh) != 0 {
		*bmWord(unloggedBits, i+64) |= m >> (64 - sh)
	}
}

// barrierObjectDead clears the bits of a reclaimed object so that a new object
// at the same address starts young.
func barrierObjectDead(s, e uintptr) {
	unloggedRange(s*2, (e+1)*2-1, false)
}

// barrierEpochEnd runs at the end of every collection, world stopped. Nothing
// consumes the log yet, so it is simply emptied.
func barrierEpochEnd() {
	slow := atomic.LoadUint64(&barrierSlowN)
	atomic.AddUint64(&barrierSlowAll, slow)
	if gcStats {
		println("gc: barrier slow paths this epoch:", uint(slow), "total:", uint(atomic.LoadUint64(&barrierSlowAll)))
	}
	atomic.StoreUint64(&barrierTop, 0)
	atomic.StoreUint64(&barrierSlowN, 0)
	// The stores that threads were in the middle of must be logged in the epoch
	// that starts now, before the checker takes its snapshot.
	barrierPrelog()
	if gcCheck {
		barrierSnapshot()
	}
}

// The barrier/store race and how it is closed (milestone M5, DESIGN.md section 3).
//
// A thread can be stopped by the collector after it passed the barrier but before
// its store. The epoch then ends and the field is marked unlogged again; the
// thread's store lands in the new epoch without being logged. For reference
// counting that loses the increment of the new referent.
//
// Every barrier (the pass emits this, see transform/writebarrier.go) first
// publishes the range it is about to write in two thread-local variables. The
// stop handler of a stopped thread copies them into its task record
// (gcOnThreadStop). At the end of every collection barrierPrelog logs those
// fields itself for the new epoch and leaves their unlogged bits clear. That is
// exact in both cases: if the store had not happened, the entry holds the old
// value and the late store is seen at the next pause; if it had, the entry holds
// the value the field has now, which gets one increment and one decrement that
// cancel. A field is only touched if its bit would otherwise be unlogged, so
// young objects and non-pointer words cost nothing. Dead objects are skipped too
// (deadUnswept).
var (
	gcPendingAddr uintptr // thread-local (the pass marks it): field range of this thread's latest barrier
	gcPendingSize uintptr // thread-local
)

// gcOnThreadStop runs on the stopped thread itself, in the stop signal handler
// (and on the collecting thread, which has no handler), and records its
// thread-local pending range in its task record.
func gcOnThreadStop() {
	if a := task.CurrentGCAlloc(); a != nil {
		a.PendingAddr, a.PendingSize = gcPendingAddr, gcPendingSize
	}
}

// barrierPrelogThread logs the unlogged fields of one thread's pending range.
func barrierPrelogThread(a *task.GCAlloc) {
	if a.PendingSize == 0 {
		return
	}
	lo := a.PendingAddr
	if lo < heapBase || lo-heapBase >= gcHeapSpan {
		return
	}
	hi := lo + a.PendingSize // exclusive
	if hi > heapBase+gcHeapSpan {
		hi = heapBase + gcHeapSpan
	}
	// The world is stopped, so plain reads and writes are fine here.
	for w := lo &^ 7; w < hi; w += 8 {
		i := (w - heapBase) >> 3
		if bmGet(unloggedBits, i) && !deadUnswept(w) {
			bmClear(unloggedBits, i)
			rcNotePrelog()
			barrierAppend(w, *(*uintptr)(unsafe.Pointer(w)))
		}
	}
}

// deadUnswept reports whether the heap word at address w belongs to a dead object
// in a block that has not been swept yet, which only -gc=lxr has. A collection that
// frees by counts leaves most blocks for the allocator to sweep, and until then
// their dead objects keep the unlogged bits (rcRearmLogged sets the bits of logged
// fields again without checking whether the object survived).
//
// A pending range is a thread's latest one, however old, and zeroing a new object
// runs the bulk barrier, so it is often the object the thread allocated last. It
// can therefore lie in such a dead object, whose words must not be logged: the
// entry's old value would be decremented at the next collection although the
// object's death already did that. Once the memory has been reused, nothing
// cancels the second decrement, and an object that is still referenced can be
// freed. findObject hides the dead objects of unswept blocks.
func deadUnswept(w uintptr) bool {
	if blockStateOf((w-heapBase)>>blockShift) != blockStale {
		return false
	}
	_, ok := findObject(w)
	return !ok
}

// barrierPrelog is called at the end of a collection with the world stopped.
func barrierPrelog() {
	gcOnThreadStop() // the collecting thread was not stopped by the handler
	task.ForEachGCAllocStopped(barrierPrelogThread)
}
