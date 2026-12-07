//go:build gc.lxr

package runtime

// -gc=lxr accepts SetFinalizer but never runs finalizers. Reference counting frees an object in a
// pause or a slice when its count reaches zero, outside any trace; finalizers would need a check on
// that path (follow-up to T-058, which covers -gc=immix only).
func SetFinalizer(obj interface{}, finalizer interface{}) {}

func immixScanFinalizers() {}

func immixFinalizerWake() {}
