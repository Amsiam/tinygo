//go:build gc.immix && gcbarrier && gc.lxr

package runtime

// The survival trigger (step S2, DESIGN.md section 14.6).
//
// LXR (Zhao, Blackburn, McKinley, PLDI 2022) starts a reference counting pause
// when the heap is full, and also when increment or survival thresholds are reached
// (section 3.2.1). The survival threshold keeps the expected pause short: a pause
// does work for every survivor (increments, and in the paper copying them). An
// exponential decay predictor, biased towards higher survival rates, supplies the
// expectation: after each pause, if the observed young survival rate is above the
// prediction, the new prediction is 3/4 of the observation and 1/4 of the old one,
// otherwise 1/4 and 3/4. The paper uses a 128 MB survival threshold and no
// increment threshold (section 4); neither does this collector.
//
// The paper does not give the comparison or the first prediction. Here a pause
// starts when the predicted rate times the young bytes since the last pause
// reaches the threshold, and the first prediction is 1. Young bytes are counted
// where memory is handed to an allocator under gcLock (a hole, an overflow block,
// a large object), so the lock-free fast path does nothing new. The observed rate
// divides by the same count, so the unused ends of holes cancel out. The
// per-thread byte counts would not do: they are folded in only at a pause, and a
// goroutine that exits first loses them.

// rcSurvivalThreshold is the predicted number of surviving bytes that starts a
// pause: the paper's 128 MB.
const rcSurvivalThreshold = 128 << 20

// Survival rates are fixed point numbers: rcRateOne is a rate of 1.
const rcRateOne = 1 << 16

var (
	rcYoungBytes    uint64 // handed to allocators since the last pause (gcLock)
	rcPromotedBytes uint64 // promoted by the pause in progress

	rcPredictedRate uint64 = rcRateOne           // predicted young survival rate
	rcYoungBudget   uint64 = rcSurvivalThreshold // young bytes that start a pause
)

// rcHandOut counts size bytes handed to an allocator. gcLock is held.
func rcHandOut(size uintptr) { rcYoungBytes += uint64(size) }

// rcSurvivalDue reports whether the survival trigger asks for a pause now.
// gcLock is held.
func rcSurvivalDue() bool { return rcYoungBytes >= rcYoungBudget }

// rcPredictSurvival runs at the end of every collection, with the world stopped.
// It updates the prediction with the survival rate of the epoch that just ended,
// and sets the budget of young bytes for the next one.
func rcPredictSurvival() {
	// An epoch in which less than a block was handed out (two runtime.GC calls in
	// a row, say) says little about the rate.
	if rcYoungBytes >= blockSize {
		// Objects allocated in a hole kept from the previous epoch were counted
		// there, so the ratio can be above 1.
		observed := min(rcPromotedBytes*rcRateOne/rcYoungBytes, rcRateOne)
		if observed > rcPredictedRate {
			rcPredictedRate = (3*observed + rcPredictedRate) / 4
		} else {
			rcPredictedRate = (observed + 3*rcPredictedRate) / 4
		}
		rcYoungBudget = ^uint64(0) // nothing is predicted to survive
		if rcPredictedRate != 0 {
			rcYoungBudget = rcSurvivalThreshold * rcRateOne / rcPredictedRate
		}
	}
	rcYoungBytes, rcPromotedBytes = 0, 0
}
