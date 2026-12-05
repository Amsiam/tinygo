//go:build gc.lxr && gc.barrier.full && (scheduler.tasks || scheduler.none || scheduler.threads) && !lxr_trace && gcimmix_verify

package runtime

import (
	"internal/gclayout"
	"unsafe"
)

// After a pause, trace the heap from the roots as a tracing collector would and check the books:
//
//   - every object that can be reached has a count that is not zero (a zero one was, or will be, freed
//     while in use);
//   - in every reachable object with a precise layout, a pointer slot is marked counted exactly when it
//     refers to a counted object, and a counted slot never refers to freed memory.
//
// Words of stacks and other conservative ranges may refer to dead objects: those are stale.

var lxrToCheck lxrList

var lxrVerifyStaleWords uint64 // see lxrVerifyWord; printed as LXRSTALE when it grows

func lxrVerifyWord(slot, value uintptr) {
	obj, kind := immixResolve(value)
	if o, k := lxrFind(value); o != obj || (obj != 0 && k != kind) {
		lxrBroken("verify: lxrFind and immixResolve disagree", slot, value)
	}
	live := obj != 0 && lxrRCGet(obj) != 0
	carried := false
	if slot != 0 && lxrNCarried != 0 {
		if e := lxrCarriedFind(slot); e != nil {
			// The slot counts the entry's old value until a copy has ended (design L2-rc-threads s3): that
			// one must be alive; what the slot holds now is followed if it is counted, and may not be yet.
			carried = true
			if o, _ := lxrFind(e.old); e.slot&1 != 0 && (o == 0 || lxrRCGet(o) == 0) {
				lxrBroken("verify: a carried entry counts freed memory", slot, e.old)
			}
		}
	}
	if slot != 0 && lxrSlotChecked && !carried {
		if counted := lxrBitGet(&lxrCounted, slot); counted != live {
			if live {
				lxrBroken("verify: a slot refers to a counted object and is not marked counted", slot, value)
			}
			lxrBroken("verify: a counted slot refers to freed memory", slot, value)
		}
		if obj != 0 && !live {
			return // an integer that looks like a pointer, or a typecode: nothing counted, nothing to follow
		}
	}
	if !live {
		return
	}
	if lxrTPhase == lxrTFinishing && !lxrTIsMarked(obj) {
		if slot == 0 {
			// A word of a stack or conservative object that appeared after the trace's last marking pause
			// and resolves into a condemned object: no real reference can (design L3 s3), so it is a stale
			// or integer word. Counted, not fatal; such words are not followed.
			lxrVerifyStaleWords++
			return
		}
		lxrBroken("verify: the sliced trace is about to free a reachable object", slot, value)
	}
	g := (obj - immixBase) >> immixGranuleShift
	w := (*uint64)(unsafe.Pointer(immixMarks.base + (g>>6)<<3))
	if m := uint64(1) << (g & 63); *w&m == 0 {
		*w |= m
		lxrToCheck.push(obj | kind)
	}
}

var lxrSlotChecked bool // the words being visited are slots of a precise layout

// lxrVerify prints LXRSTALE when the pass counted new stale words. No defer: a deferred closure in
// the collector hung the program (T-067).
func lxrVerify() {
	stale := lxrVerifyStaleWords
	lxrVerifyPass()
	if lxrVerifyStaleWords != stale {
		println("LXRSTALE", lxrVerifyStaleWords)
	}
}

func lxrVerifyPass() {
	memzero(unsafe.Pointer(immixMarks.base), immixTop<<(immixBlockShift-immixGranuleShift-3))
	lxrPhase = lxrPhaseVerify
	lxrSlotChecked = false // stacks and globals: not counted slot by slot
	gcMarkReachable()
	for {
		e, ok := lxrToCheck.pop()
		if !ok {
			break
		}
		obj, kind := e&^(immixGranule-1), e&(immixGranule-1)
		lay, payload, n := lxrPayload(obj, kind)
		if lay == uintptr(gclayout.Conservative) {
			lxrSlotChecked = false
			if !lxrRunningStack(payload, n) { // the running stack: scanned at the register push
				markRoots(payload, payload+n)
			}
		} else if lay != 0 && !gcLayout(lay).pointerFree() {
			lxrSlotChecked = true
			gcLayout(lay).scan(payload, n)
		}
	}
	lxrPhase = lxrPhaseOff
}
