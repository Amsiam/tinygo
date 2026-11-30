//go:build gc.immix && !(gcbarrier && gc.lxr && scheduler.threads)

package runtime

// Without -gc=lxr and the threads scheduler there is no worker: slow paths apply
// the lazy decrements (rcLazyBatch).

// rcWorkerCapable says that the build has a worker thread.
const rcWorkerCapable = false

var rcWorkerOff bool

func rcWorkerActive() bool { return false }
func rcWorkerWake()        {}
