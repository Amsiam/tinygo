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

// lxrLogsSincePause counts the log entries the threads may have filled since the last pause, a chunk
// at a time; the pause resets it.
var lxrLogsSincePause uint64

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
		atomic.AddUint64(&lxrLogsSincePause, lxrChunkEntries) // the increment trigger (T-074), per chunk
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

// lxrFlushLogs empties every thread's log at a collection, with the world stopped. It ends the epoch:
// lxrApplyEntry arms each logged slot again, and under reference counting applies its increment and
// notes its decrement.
func lxrFlushLogs() {
	if lxrWatchN != 0 {
		lxrWatchCheck()
	}
	for th := immixRegistry; th != nil; th = th.next {
		p := th.log.full
		th.log.full = 0
		for p != 0 {
			c := (*lxrChunk)(unsafe.Pointer(p))
			for i := uintptr(0); i < c.n; i++ {
				e := c.entries[i]
				if e.slot&^1 == 0 {
					continue // a carried entry whose object was freed (lxrDropCarried)
				}
				if lxrBulkCovers(e.slot &^ 1) {
					// A bulk copy into this slot may still store after this collection, without a log
					// entry: the epoch of the slot stays open, with its bit clear, until the copy has ended
					// (design L2-threads-windows s9). lxrPush takes free chunks only, never c.
					lxrPush(&th.log, e.slot, e.old)
					continue
				}
				lxrCaptureEntry(e)
				lxrApplyEntry(e)
				lxrEntriesFlushed++
			}
			next := c.next
			c.next = th.log.free
			th.log.free = p
			p = next
		}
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

// A test of the barrier-to-store window (T-060, bench/tests/lxrwindow) watches n armed slots from slots
// on; seen holds the value each had when the previous collection ended its epoch. At every collection,
// with the world stopped and before the logs are flushed, a slot whose bit is still set was not logged
// in the epoch, so it must still hold that value: a different one was stored without a log entry (a
// lost update). Every value is then recorded again: the flush arms each logged slot.
var lxrWatchSlots, lxrWatchSeen, lxrWatchN, lxrWatchLost, lxrWatchChecks uintptr

func lxrTestWatch(slots, seen unsafe.Pointer, n uintptr) {
	gcLock.Lock()
	lxrWatchSlots, lxrWatchSeen, lxrWatchN = uintptr(slots), uintptr(seen), n
	lxrWatchRecord()
	gcLock.Unlock()
}

func lxrTestWatchResult() (checks, lost uintptr) { return lxrWatchChecks, lxrWatchLost }

func lxrWatchRecord() {
	for i := uintptr(0); i < lxrWatchN; i++ {
		if lxrBulkCovers(lxrWatchSlots + i*8) {
			continue // its epoch stays open: the value it began with still stands (lxrFlushLogs)
		}
		*(*uintptr)(unsafe.Pointer(lxrWatchSeen + i*8)) = *(*uintptr)(unsafe.Pointer(lxrWatchSlots + i*8))
	}
}

func lxrWatchCheck() {
	for i := uintptr(0); i < lxrWatchN; i++ {
		slot := lxrWatchSlots + i*8
		if lxrBitGet(&lxrUnlog, slot) && *(*uintptr)(unsafe.Pointer(slot)) != *(*uintptr)(unsafe.Pointer(lxrWatchSeen + i*8)) {
			lxrWatchLost++
		}
	}
	// A lost store that a later store logged: the logged value from before the epoch's first store is
	// not the one the slot held when the epoch began. (A slot is logged at most once in an epoch: its bit
	// is only armed again by the flush.)
	for th := immixRegistry; th != nil; th = th.next {
		for p := th.log.full; p != 0; p = (*lxrChunk)(unsafe.Pointer(p)).next {
			c := (*lxrChunk)(unsafe.Pointer(p))
			for j := uintptr(0); j < c.n; j++ {
				e := c.entries[j]
				if i := (e.slot&^1 - lxrWatchSlots) / 8; e.slot&^1 >= lxrWatchSlots && i < lxrWatchN &&
					e.old != *(*uintptr)(unsafe.Pointer(lxrWatchSeen + i*8)) {
					lxrWatchLost++
				}
			}
		}
	}
	lxrWatchChecks++
	lxrWatchRecord()
}
