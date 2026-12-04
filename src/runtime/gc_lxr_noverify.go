//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace && !gcimmix_verify

package runtime

func lxrVerify() {}

func lxrVerifyWord(slot, value uintptr) {}
