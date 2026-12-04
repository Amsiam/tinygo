//go:build gc.lxr && (gc.barrier.check || gc.barrier.full) && scheduler.threads

package runtime

// Bulk ranges of -gc=lxr on threads (design L2-threads-windows s9, T-068). A thread stopped between a bulk
// barrier and the end of its copy would store after the collection re-armed the slots it logged; the
// collection leaves the log entries of slots in any thread's range for the next epoch instead.

import "internal/task"

func lxrBulkBegin(start, end uintptr) { task.GCBulkBegin(start, end) }

// gcWriteBarrierBulkEnd follows every bulk copy: the runtime's own (barrierBulkEnd) and those of compiled
// code (the barrier pass puts a call after each tagged memcpy, memmove, memset and long array store).
//
//go:noinline
func gcWriteBarrierBulkEnd() { task.GCBulkEnd() }

// lxrBulkCovers reports whether a collection must leave the slot at addr in the log. World stopped.
func lxrBulkCovers(addr uintptr) bool { return task.GCBulkCovers(addr) }

func lxrBulkAny() bool { return task.GCBulkAny() }

func lxrPlantedNoCarry() bool { return task.GCPlantedNoCarry() }

// lxrPlant is a numbered planted bug of the T-070 tests (TINYGO_LXR_PLANT=n), 0 normally:
// 1 logged old values not marked (SATB), 2 no allocate-black, 3 carried old values not marked,
// 4 slices resolve with lxrFind instead of lxrFindCounted.
func lxrPlant() int { return task.GCPlant() }
