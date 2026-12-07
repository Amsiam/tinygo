//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace

package runtime

// Pause triggers of the counting collector (task T-074), after LXR's (paper s3.2.1, "RC Triggers").
// Paced like the tracing collector alone (the heap may grow by GOGC percent of the live bytes), a pause
// waited for hundreds of MiB of allocation on a large heap, and then spent hundreds of milliseconds
// promoting the survivors and applying the logged slots (live-churn: 564 ms, 1.48 million objects
// promoted). Two more triggers bound that work per pause:
//   - survival: the young objects that survive are promoted in the pause. A prediction of promoted
//     objects per allocated MiB sets the allocation after which lxrPromoteBudget objects are expected;
//   - increments: the logged slots are applied in the pause. Once lxrLogBudget entries are logged, the
//     next allocation slow path pauses.
// The predictor is LXR's exponential decay biased to higher survival: 3/4 of a higher observation,
// 1/4 of a lower one.
//
// Both are off unless asked for (TINYGO_LXR_PROMOTE, TINYGO_LXR_LOGS, TINYGO_LXR_MINPACE_MB). With 32k
// budgets they cut the longest pause 5 to 20 times, but shorter epochs promote objects before they die
// and log stores into them: live-churn ran 1.9 times longer, ptr-mutation 4 to 8 times
// (docs/evidence/2026-12-07-lxr-long-pauses.md). Doing the pause's work in parallel is the next step.

import "sync/atomic"

const lxrBudgetOff = 1 << 62

var (
	lxrPromoteBudget uint64 = lxrBudgetOff // promoted objects per pause (100 to 170 ns each on threads)
	lxrLogBudget     uint64 = lxrBudgetOff // logged slots per pause (190 to 360 ns each on threads)
	lxrMinPaceBytes         = uintptr(1 << 20)

	lxrSurvival      uint64  // predicted promoted objects per MiB allocated; 0: no prediction yet
	lxrGrowthTrigger uintptr // the trigger GOGC alone gives (stalled sliced traces are measured in it)
)

// lxrLogsDue reports whether the logged slots since the last pause reach the budget. Called with gcLock
// held, from the allocation slow paths.
func lxrLogsDue() bool {
	return !immixPacingOff && atomic.LoadUint64(&lxrLogsSincePause) >= lxrLogBudget
}

var lxrPaceRead bool

// lxrPaceEnv reads the budgets once: TINYGO_LXR_PROMOTE and TINYGO_LXR_LOGS, in thousands (1024) of
// objects or entries; off disables that trigger.
func lxrPaceEnv() {
	lxrPaceRead = true
	if v, off, found, bad := immixEnvNumber("TINYGO_LXR_PROMOTE", true); bad {
		runtimeFatal("TINYGO_LXR_PROMOTE must be a number or off")
	} else if off {
		lxrPromoteBudget = lxrBudgetOff
	} else if found && v > 0 {
		lxrPromoteBudget = uint64(v) << 10
	}
	if v, _, found, bad := immixEnvNumber("TINYGO_LXR_MINPACE_MB", false); bad {
		runtimeFatal("TINYGO_LXR_MINPACE_MB must be a number")
	} else if found {
		lxrMinPaceBytes = v << 20
	}
	if v, off, found, bad := immixEnvNumber("TINYGO_LXR_LOGS", true); bad {
		runtimeFatal("TINYGO_LXR_LOGS must be a number or off")
	} else if off {
		lxrLogBudget = lxrBudgetOff
	} else if found && v > 0 {
		lxrLogBudget = uint64(v) << 10
	}
}

// lxrPace sets the trigger of the next pause, at the end of a pause that promoted the given objects.
func lxrPace(promoted uintptr) {
	if !lxrPaceRead {
		lxrPaceEnv()
	}
	if since := uint64(immixAllocSince); since >= 64<<10 {
		obs := uint64(promoted) << 20 / since
		if obs > lxrSurvival {
			lxrSurvival = (3*obs + lxrSurvival) / 4
		} else {
			lxrSurvival = (obs + 3*lxrSurvival) / 4
		}
	}
	atomic.StoreUint64(&lxrLogsSincePause, 0)
	immixAllocSince = 0
	lxrGrowthTrigger = immixNextTrigger()
	immixTrigger = lxrGrowthTrigger
	if immixPacingOff || lxrSurvival == 0 || lxrPromoteBudget >= 1<<40 {
		return
	}
	t := lxrPromoteBudget << 20 / lxrSurvival
	if t < uint64(lxrMinPaceBytes) {
		t = uint64(lxrMinPaceBytes)
	}
	if t < uint64(immixTrigger) {
		immixTrigger = uintptr(t)
	}
}

// lxrTStalled reports whether a sliced trace has run for longer than lxrTMaxPauses pauses would have
// lasted under GOGC pacing alone: the survival and increment triggers make pauses more frequent.
func lxrTStalled() bool {
	if lxrTPauses <= lxrTMaxPauses {
		return false
	}
	if immixPacingOff {
		return true
	}
	return lxrTAlloc >= lxrTMaxPauses*uint64(lxrGrowthTrigger)
}
