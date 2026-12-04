//go:build gc.barrier && !(gc.lxr && (gc.barrier.check || gc.barrier.full) && scheduler.threads)

package runtime

// Without threads under -gc=lxr no collection can come between a bulk barrier and its copy: no ranges.

func lxrBulkBegin(start, end uintptr) {}

func gcWriteBarrierBulkEnd() {}

func lxrBulkCovers(addr uintptr) bool { return false }

func lxrBulkAny() bool { return false }

func lxrPlantedNoCarry() bool { return false }

func lxrPlant() int { return 0 }
