//go:build gc.immix && !(gcbarrier && gcrc)

package runtime

// Without -tags=gcbarrier,gcrc the reference counting hooks compile to nothing.

const gcRC = false

func initRC()                {}
func rcRecordRoot(s uintptr) {}
func rcEpoch()               {}
func rcAfterFinalizers()     {}

func rcNotePrelog() {}

func scanPrecise(s, e uintptr) {}

func rcPointerWord(s, k uintptr) bool { return true }
