//go:build gc.lxr && gc.barrier.full

package runtime

// Slow path and logs of -gc-barrier=full under -gc=lxr (design L2 section 3).
//
// The first store to an armed slot in an epoch saves the slot, the value it held and whether that value
// was counted, then clears the slot's unlog bit; later stores take the fast path. Of several threads that
// find the bit set, the one that clears it logs, and what it read before clearing is the value from before
// the epoch's first store.
//
// Every thread logs into its own chain of chunks outside the collected heap and holds that log's lock while
// it is in the slow path. A collection takes all these locks before it stops the world, so that no thread is
// stopped halfway through logging; it takes them after the scheduler's list of threads is locked
// (immixBeforeStop). The slow path takes no other lock (immixLogState). (A stop between the return from the slow path, or the test of the fast
// path, and the store itself is not covered: design L2 section 8, task T-060.)
//
// Everything here is addressed with uintptr, so the pass puts no barrier on the logging itself, and nothing
// allocates from the collected heap.

import (
	"internal/task"
	"sync/atomic"
	"unsafe"
)

const (
	lxrChunkSize    = 64 << 10
	lxrChunkEntries = (lxrChunkSize - 2*8) / 16
)

type lxrChunk struct {
	next    uintptr // the chunk filled before this one, or the next free one
	n       uintptr // entries in use
	entries [lxrChunkEntries]lxrEntry
}

type lxrEntry struct {
	slot uintptr // the slot's address; bit 0: the old value was counted
	old  uintptr
}

type lxrThreadLog struct {
	lock       task.PMutex
	full, free uintptr // chains of chunks: in use (newest first) and empty
}

var lxrEntriesFlushed uint64

//go:noinline
func gcWriteBarrierSlow(slot unsafe.Pointer) {
	addr := uintptr(slot)
	if addr&7 != 0 {
		runtimeFatal("lxr: unaligned pointer slot") // one bit per word; Go itself never stores such a pointer
	}
	th := immixLogState()
	th.log.lock.Lock()
	if lxrBitGet(&lxrUnlog, addr) {
		old := *(*uintptr)(slot)
		var counted uintptr
		if lxrBitGet(&lxrCounted, addr) {
			counted = 1
		}
		if lxrBitClear(&lxrUnlog, addr) {
			atomic.AddUint64(&gcBarrierSlowCalls, 1) // threads log under their own locks
			lxrPush(&th.log, addr|counted, old)
		}
	}
	th.log.lock.Unlock()
}

func lxrPush(log *lxrThreadLog, slot, old uintptr) {
	c := (*lxrChunk)(unsafe.Pointer(log.full))
	if c == nil || c.n == lxrChunkEntries {
		p := log.free
		if p != 0 {
			log.free = (*lxrChunk)(unsafe.Pointer(p)).next
		} else {
			p = immixMap(lxrChunkSize)
			if p == 0 || mprotect(unsafe.Pointer(p), lxrChunkSize, flag_PROT_READ|flag_PROT_WRITE) != 0 {
				runtimeFatal("lxr: out of memory for the barrier log")
			}
		}
		c = (*lxrChunk)(unsafe.Pointer(p))
		c.next, c.n = log.full, 0
		log.full = p
	}
	c.entries[c.n] = lxrEntry{slot, old}
	c.n++
}

// lxrLockLogs is called by the collecting thread, which holds gcLock (so no state joins the registry),
// before it stops the world.
func lxrLockLogs() {
	for th := immixRegistry; th != nil; th = th.next {
		th.log.lock.Lock()
	}
}

// lxrFlushLogs empties every thread's log at a collection, with the world stopped. It ends the epoch: each
// logged slot is armed again. The reference counting pause (T-042) will apply the entries here; the
// tracing collector has no use for them.
func lxrFlushLogs() {
	for th := immixRegistry; th != nil; th = th.next {
		for p := th.log.full; p != 0; {
			c := (*lxrChunk)(unsafe.Pointer(p))
			for i := uintptr(0); i < c.n; i++ {
				e := c.entries[i]
				lxrBitSet(&lxrUnlog, e.slot&^1)
				lxrCaptureEntry(e)
			}
			lxrEntriesFlushed += uint64(c.n)
			next := c.next
			c.next = th.log.free
			th.log.free = p
			p = next
		}
		th.log.full = 0
	}
}

func lxrUnlockLogs() {
	for th := immixRegistry; th != nil; th = th.next {
		th.log.lock.Unlock()
	}
}

// Tests ask for a copy of what the collections flush.
var lxrCapture, lxrCaptureCap, lxrCaptureLen uintptr

func lxrCaptureEntry(e lxrEntry) {
	if lxrCaptureLen < lxrCaptureCap {
		*(*lxrEntry)(unsafe.Pointer(lxrCapture + lxrCaptureLen*unsafe.Sizeof(e))) = e
	}
	if lxrCapture != 0 {
		lxrCaptureLen++ // beyond the capacity too, so that a test sees an overflow
	}
}

// lxrTestCapture starts recording into buf, which holds entries of two words: slot|counted, old.
func lxrTestCapture(buf unsafe.Pointer, entries uintptr) {
	lxrCapture, lxrCaptureCap, lxrCaptureLen = uintptr(buf), entries, 0
}

func lxrTestCaptured() uintptr { return lxrCaptureLen }
