//go:build scheduler.threads && !gc.immix

package task

// Only the Immix collector keeps per-thread state in the task; for every other collector this is a no-op.
func gcThreadExit(t *Task) {}

func gcBeforeStop() {}

func gcPlantAfterExit(t *Task) {}

func gcPlantDropExiting() bool { return false }
