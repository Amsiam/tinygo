//go:build gc.immix && !(gcbarrier && gc.lxr && gcpar)

package runtime

func initPar()                             {}
func parPushed()                           {}
func parPopped(words uintptr)              {}
func parDrained()                          {}
func parNoteInputs(entries, roots uintptr) {}
func parPrint()                            {}
