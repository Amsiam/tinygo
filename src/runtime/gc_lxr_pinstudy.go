//go:build gc.lxr && gc.barrier.full && scheduler.tasks && lxr_pinstudy && !lxr_trace

package runtime

// The pinning study (T-064, docs/design/L5-pinning-study.md): at sampled pauses, with the world stopped,
// a separate full trace classifies every live object by what would keep a moving collector from moving
// it, and prints one PINSTUDY line. It changes no collector state: its marks, classes and lists are its
// own, outside the heap.
//
//	PINSTUDY pause sample live young young_large young_cons
//	         {stack stackdead stackobj iface closure mapkey S1 S2 S2whole} x {all young}
//	         young_lines freed_S1 freed_S2 blocks_freed_S1 blocks_freed_S2 lines_in_use
//
// Bytes, except the last six (lines and blocks). "young" in a class is young evacuable bytes: objects
// promoted at this pause that the study's trace reaches, neither large nor conservative.
// S1 = any class; S2 = stack | stackobj (stacks bounded by their saved sp); S2whole = S2 | stackdead.

import (
	"internal/gclayout"
	"internal/reflectlite"
	"internal/task"
	"unsafe"
)

const pinStudyOn = true

const (
	psStack     = 1 << iota // a live stack word (above the saved sp) or a register refers to it
	psStackDead             // only a stack word below a goroutine's saved sp refers to it
	psStackObj              // it is a goroutine stack (conservative layout)
	psIface                 // an interface value word refers to it (upper bound, s3)
	psClosure               // a closure context word refers to it
	psMapKey                // a map key hashes its address (pin or rehash)
	psYoung                 // promoted at this pause
	psMarked                // reached by the study's trace
)

const (
	psS1  = psStack | psStackDead | psStackObj | psIface | psClosure | psMapKey
	psS2  = psStack | psStackObj
	psS2W = psStack | psStackDead | psStackObj
)

const (
	plAny     = 1 << iota // a live object touches the line
	plYoung               // a young evacuable object touches it
	plMoveS1              // a young evacuable object movable under S1
	plBlockS1             // something that stays under S1 (old, pinned, large, conservative)
	plMoveS2
	plBlockS2
)

var (
	psClass, psLines immixRegion // a byte per granule (object starts), a byte per line
	psRegistry       uintptr     // open-addressing table of map addresses (psRegCap words)
	psRegCount       uintptr
	psLastMap        uintptr
	psYoungList      lxrList // promoted at this pause
	psWork           lxrList // objects to scan
	psStacks         lxrList // pairs: stack object (with kind), then its saved sp (0: unknown)
	psCapturing      bool
	psEntrySP        uintptr
	psRegs           [8]uintptr // what tinygo_scanCurrentStack pushed: padding, 6 callee-saved, return
	psImageLo        uintptr    // the program image: every PT_LOAD segment
	psImageHi        uintptr
	psTextLo         uintptr // the executable segment
	psTextHi         uintptr
	psEvery          uintptr
	psNext           uintptr // pause number of the next sample
	psSamples        uintptr
	psRand           uint64 = 0x9e3779b97f4a7c15
	psInit           bool
	psFnHash32       uintptr
	psFnString       uintptr
	psFnIface        uintptr
	psPrevSlot       uintptr // adjacency state of the slot walk
	psPrevVal        uintptr
	psPendSlot       uintptr
	psPendVal        uintptr
	psPendIface      bool
	psSums           [6 + 18 + 6]uint64
)

const psRegCap = 1 << 20

//go:extern __ehdr_start
var psEhdr [0]byte

func pinStudyInit() {
	psInit = true
	heap := immixReserveBlocks << immixBlockShift
	psClass = immixRegion{base: immixMap(immixRoundUp(heap>>immixGranuleShift, 4096)), reserved: immixRoundUp(heap>>immixGranuleShift, 4096)}
	psLines = immixRegion{base: immixMap(immixRoundUp(heap>>immixLineShift, 4096)), reserved: immixRoundUp(heap>>immixLineShift, 4096)}
	psRegEnsure()
	if psClass.base == 0 || psLines.base == 0 {
		runtimeFatal("pinstudy: out of address space")
	}
	// the image, from the program headers (ELF64)
	eh := uintptr(unsafe.Pointer(&psEhdr))
	phoff := *(*uint64)(unsafe.Pointer(eh + 0x20))
	phentsize := uintptr(*(*uint16)(unsafe.Pointer(eh + 0x36)))
	phnum := uintptr(*(*uint16)(unsafe.Pointer(eh + 0x38)))
	bias := uintptr(0)
	for i := uintptr(0); i < phnum; i++ {
		ph := eh + uintptr(phoff) + i*phentsize
		if *(*uint32)(unsafe.Pointer(ph)) == 1 && *(*uint64)(unsafe.Pointer(ph + 8)) == 0 { // PT_LOAD at offset 0
			bias = eh - uintptr(*(*uint64)(unsafe.Pointer(ph + 16)))
		}
	}
	psImageLo = ^uintptr(0)
	for i := uintptr(0); i < phnum; i++ {
		ph := eh + uintptr(phoff) + i*phentsize
		if *(*uint32)(unsafe.Pointer(ph)) != 1 {
			continue
		}
		lo := bias + uintptr(*(*uint64)(unsafe.Pointer(ph + 16)))
		hi := lo + uintptr(*(*uint64)(unsafe.Pointer(ph + 0x28)))
		psImageLo, psImageHi = min(psImageLo, lo), max(psImageHi, hi)
		if *(*uint32)(unsafe.Pointer(ph + 4))&1 != 0 { // PF_X
			psTextLo, psTextHi = lo, hi
		}
	}
	psFnHash32 = psFn(hash32)
	psFnString = psFn(hashmapStringPtrHash)
	psFnIface = psFn(hashmapInterfacePtrHash)
	psEvery = 1
	if v, _, found, bad := immixEnvNumber("TINYGO_PINSTUDY_EVERY", false); found && !bad && v > 0 {
		psEvery = v
	}
	psNext = uintptr(gcNumGC)
}

func psFn(f func(key unsafe.Pointer, size, seed uintptr) uint32) uintptr {
	return (*[2]uintptr)(unsafe.Pointer(&f))[1]
}

func psInText(v uintptr) bool { return v >= psTextLo && v < psTextHi }

// psInData reports a pointer into the image outside the text: a typecode or another global.
func psInData(v uintptr) bool {
	return v >= psImageLo && v < psImageHi && !psInText(v) && v-immixBase >= immixTop<<immixBlockShift
}

// ---- hooks --------------------------------------------------------------------------------------

// pinStudyCapture records the program's stack pointer and callee-saved registers on entry to the
// collector, so that the study does not scan the collector's own frames (review finding B2). It is
// inlined into immixCollect, whose frame stays in place for the whole pause.
//
//go:inline
func pinStudyCapture() {
	psCapturing = true
	scanCurrentStack()
	psCapturing = false
}

func pinStudyCaptureSP(sp uintptr) {
	for i := range psRegs {
		psRegs[i] = *(*uintptr)(unsafe.Pointer(sp + uintptr(i)*8))
	}
	psEntrySP = sp + uintptr(len(psRegs))*8
}

func pinStudyYoung(e uintptr) { psYoungList.push(e) }

// pinStudyMap registers a map at an insert (finding M2: compiled maps record no algorithm, and maps
// built by interp call no constructor).
func pinStudyMap(m unsafe.Pointer) {
	a := uintptr(m)
	if a == psLastMap {
		return
	}
	psLastMap = a
	psRegEnsure()
	psRegInsert(a)
}

func psRegEnsure() {
	if psRegistry != 0 {
		return
	}
	psRegistry = immixMap(psRegCap * 8)
	if psRegistry == 0 || mprotect(unsafe.Pointer(psRegistry), psRegCap*8, flag_PROT_READ|flag_PROT_WRITE) != 0 {
		runtimeFatal("pinstudy: out of address space")
	}
}

func psRegInsert(a uintptr) {
	h := (a >> 3) * 0x9e3779b97f4a7c15 >> (64 - 20)
	for {
		p := (*uintptr)(unsafe.Pointer(psRegistry + h*8))
		switch *p {
		case a:
			return
		case 0:
			if psRegCount >= psRegCap*3/4 {
				runtimeFatal("pinstudy: map registry full")
			}
			*p = a
			psRegCount++
			return
		}
		h = (h + 1) & (psRegCap - 1)
	}
}

// ---- the sample ---------------------------------------------------------------------------------

func pinStudySample() {
	if !psInit {
		pinStudyInit()
	}
	if uintptr(gcNumGC) < psNext {
		for {
			if _, ok := psYoungList.pop(); !ok {
				return
			}
		}
	}
	psRand = psRand*6364136223846793005 + 1442695040888963407
	gap := psEvery/2 + uintptr(psRand>>33)%(psEvery+1) // uniform in [K/2, 3K/2] (finding M4)
	psNext = uintptr(gcNumGC) + max(gap, 1)
	psSamples++

	psClass.ensure(immixTop << (immixBlockShift - immixGranuleShift))
	psLines.ensure(immixTop << (immixBlockShift - immixLineShift))
	memzero(unsafe.Pointer(psClass.base), immixTop<<(immixBlockShift-immixGranuleShift))
	memzero(unsafe.Pointer(psLines.base), immixTop<<(immixBlockShift-immixLineShift))

	for {
		e, ok := psYoungList.pop()
		if !ok {
			break
		}
		*psClassOf(e &^ (immixGranule - 1)) |= psYoung
	}
	psTrace()
	psClassifyStacks()
	psMaps()
	psCount()
}

func psClassOf(obj uintptr) *uint8 {
	return (*uint8)(unsafe.Pointer(psClass.base + (obj-immixBase)>>immixGranuleShift))
}

// psReach marks the object a word refers to, if any, adds the class bits and queues it.
func psReach(v uintptr, class uint8) (obj uintptr) {
	if v-immixBase >= immixTop<<immixBlockShift {
		return 0
	}
	obj, kind := lxrResolve(v)
	if obj == 0 {
		return 0
	}
	c := psClassOf(obj)
	if *c&psMarked == 0 {
		*c |= psMarked
		psWork.push(obj | kind)
	}
	*c |= class
	return obj
}

func psTrace() {
	// registers and the program's part of the current stack (finding B2)
	for _, v := range psRegs {
		psReach(v, psStack)
	}
	cur := task.Current()
	curStack := uintptr(0)
	if task.OnSystemStack() {
		psScanWords(psEntrySP, stackTop, psStack)
	} else {
		psScanWords(task.SystemStack(), stackTop, psStack)
		obj, kind := lxrFind(psEntrySP)
		if obj != 0 {
			curStack = obj
			*psClassOf(obj) |= psMarked | psStackObj
			psScanWords(psEntrySP, obj+lxrObjectBytes(obj, kind), psStack)
		}
	}
	// globals: runs of pointer slots, walked as one object each (adjacency applies inside a run)
	for i := uintptr(0); i < gcGlobalRootCount(); i++ {
		addr := uintptr(gcGlobalRoot(i))
		size := gcGlobalRootSize(i)
		psBegin()
		for off := uintptr(0); off < size; off += 8 {
			psSlot(addr+off, *(*uintptr)(unsafe.Pointer(addr + off)))
		}
		psEnd()
	}
	// the other goroutine stacks are roots, as for the collector; their words are classified later
	for {
		e, ok := lxrConservative.pop()
		if !ok {
			break
		}
		lxrKept.push(e)
		obj := e &^ (immixGranule - 1)
		if obj == curStack || lxrRCGet(obj) == 0 {
			continue
		}
		c := psClassOf(obj)
		if *c&psMarked == 0 {
			*c |= psMarked
			psWork.push(e)
		}
		*c |= psStackObj
	}
	lxrConservative, lxrKept = lxrKept, lxrConservative

	for {
		e, ok := psWork.pop()
		if !ok {
			break
		}
		obj, kind := e&^(immixGranule-1), e&(immixGranule-1)
		lay, payload, n := lxrPayload(obj, kind)
		switch {
		case lay == uintptr(gclayout.Conservative):
			*psClassOf(obj) |= psStackObj
			if obj != curStack {
				psStacks.push(e)
				psStacks.push(0)
			}
			for a := payload; a+8 <= payload+n; a += 8 {
				psReach(*(*uintptr)(unsafe.Pointer(a)), 0)
			}
		case lay == 0 || gcLayout(lay).pointerFree():
		default:
			if n >= task.StudyTaskSize && n < task.StudyTaskSize+immixGranule {
				psNoteTask(payload, cur)
			}
			psBegin()
			lxrScanSlots(lay, payload, n, psSlot)
			psEnd()
		}
	}
}

func psScanWords(lo, hi, class uintptr) {
	for a := lo &^ 7; a+8 <= hi; a += 8 {
		psReach(*(*uintptr)(unsafe.Pointer(a)), uint8(class))
	}
}

// psNoteTask records a goroutine's saved stack pointer if the object is a Task whose stack checks out.
var psTaskSP lxrList // pairs: stack low address, saved sp

func psNoteTask(payload uintptr, cur *task.Task) {
	if payload == uintptr(unsafe.Pointer(cur)) {
		return // running: its saved sp is stale; the capture bounds its stack
	}
	sp, low := task.StudyStack(unsafe.Pointer(payload))
	if low-immixBase >= immixTop<<immixBlockShift {
		return
	}
	obj, kind := lxrFind(low)
	if obj == 0 {
		return
	}
	lay, p, n := lxrPayload(obj, kind)
	if lay != uintptr(gclayout.Conservative) || p != low || sp < p || sp >= p+n || *(*uintptr)(unsafe.Pointer(low)) != task.StudyCanary {
		return
	}
	psTaskSP.push(low)
	psTaskSP.push(sp)
}

// The slot walk with adjacency (s3 item 2): a slot whose previous pointer slot holds a pointer into the
// image outside the text is an interface value word; a slot whose next pointer slot holds a pointer into
// the text is a closure context word. The class of a slot is decided when the next slot is seen.
func psBegin() { psPrevSlot, psPendSlot = 0, 0 }

func psSlot(slot, value uintptr) {
	if psPendSlot != 0 {
		psFinish(psInText(value) && slot == psPendSlot+8)
	}
	iface := psPrevSlot != 0 && slot == psPrevSlot+8 && psInData(psPrevVal)
	psPrevSlot, psPrevVal = slot, value
	psPendSlot, psPendVal, psPendIface = slot, value, iface
}

func psEnd() {
	if psPendSlot != 0 {
		psFinish(false)
	}
}

func psFinish(closure bool) {
	class := uint8(0)
	if psPendIface {
		class |= psIface
	}
	if closure {
		class |= psClosure
	}
	psPendSlot = 0
	psReach(psPendVal, class)
}

// psClassifyStacks classifies the targets of every other goroutine stack's words: above the saved sp
// (live frames and the saved registers) as stack, below it as stackdead. Without a known sp, the whole
// stack counts as live.
func psClassifyStacks() {
	for {
		sp, ok := psStacks.pop()
		e, _ := psStacks.pop()
		if !ok {
			break
		}
		_ = sp
		obj, kind := e&^(immixGranule-1), e&(immixGranule-1)
		_, payload, n := lxrPayload(obj, kind)
		bound := payload
		for {
			s, ok := psTaskSP.pop()
			low, _ := psTaskSP.pop()
			if !ok {
				break
			}
			lxrKept.push(low)
			lxrKept.push(s)
			if low == payload {
				bound = s
			}
		}
		for {
			s, ok := lxrKept.pop()
			low, _ := lxrKept.pop()
			if !ok {
				break
			}
			psTaskSP.push(low)
			psTaskSP.push(s)
		}
		for a := payload; a+8 <= payload+n; a += 8 {
			class := uint8(psStack)
			if a < bound {
				class = psStackDead
			}
			if v := *(*uintptr)(unsafe.Pointer(a)); v-immixBase < immixTop<<immixBlockShift {
				if o, _ := lxrResolve(v); o != 0 && *psClassOf(o)&psMarked != 0 {
					*psClassOf(o) |= class
				}
			}
		}
	}
	for {
		if _, ok := psTaskSP.pop(); !ok {
			break
		}
	}
}

// ---- maps (s3 item 3) ---------------------------------------------------------------------------

func psMaps() {
	var keep lxrList
	for i := uintptr(0); i < psRegCap; i++ {
		p := (*uintptr)(unsafe.Pointer(psRegistry + i*8))
		if *p == 0 {
			continue
		}
		a := *p
		*p = 0
		if psMapLive(a) {
			keep.push(a)
			psMap((*hashmap)(unsafe.Pointer(a)))
		}
	}
	psRegCount = 0
	psLastMap = 0
	for {
		a, ok := keep.pop()
		if !ok {
			break
		}
		psRegInsert(a)
	}
}

// psMapLive reports whether a registered address still holds a live map: a heap object reached by the
// study (or a global), with fields that look like a map's.
func psMapLive(a uintptr) bool {
	if a-immixBase < immixTop<<immixBlockShift {
		obj, kind := lxrResolve(a)
		if obj == 0 || *psClassOf(obj)&psMarked == 0 {
			return false
		}
		lay, payload, n := lxrPayload(obj, kind)
		if lay == uintptr(gclayout.Conservative) || payload != a || n < unsafe.Sizeof(hashmap{}) {
			return false
		}
	} else if !psInData(a) {
		return false // a stack temporary (hashmapCopy)
	}
	m := (*hashmap)(unsafe.Pointer(a))
	return psInData(uintptr(unsafe.Pointer(m.typeInfo))) && psInText(psFn(m.keyHash)) &&
		m.keySize <= hashmapMaxKeySize && m.valueSize <= hashmapMaxValueSize && m.bucketBits < 48
}

func psMap(m *hashmap) {
	fn := psFn(m.keyHash)
	if fn == psFnString || m.buckets == nil {
		return
	}
	keyLay := uintptr(m.typeInfo.keyLayout)
	if fn != psFnIface && (keyLay == 0 || gcLayout(keyLay).pointerFree()) {
		return
	}
	for b := uintptr(0); b < uintptr(1)<<m.bucketBits; b++ {
		for bucket := hashmapBucketAddr(m, m.buckets, b); bucket != nil; bucket = bucket.next {
			for i := uint8(0); i < 8; i++ {
				if bucket.tophash[i] == 0 {
					continue
				}
				key := uintptr(hashmapSlotKeyData(m, hashmapSlotKey(m, bucket, i)))
				if fn == psFnIface {
					psIfaceKey(key)
				} else {
					// hash32: every pointer slot is hashed by address; generated hashes: interfaces by their
					// dynamic type, other pointer slots counted as hashed by address (an upper bound: a
					// string's data pointer is hashed by contents)
					psPrevSlot = 0
					lxrScanSlots(keyLay, key, m.keySize, psKeySlot)
				}
			}
		}
	}
}

// psKeySlot is called for each pointer slot of a key. An interface inside a key (a typecode word, then
// the value word) is hashed by its dynamic type (compiled maps use generated hash functions that call
// hashmapInterfacePtrHash for it); any other pointer slot by address.
func psKeySlot(slot, value uintptr) {
	if psPrevSlot != 0 && slot == psPrevSlot+8 && psInData(psPrevVal) {
		psIfaceKey(psPrevSlot)
	} else {
		psMarkKey(value)
	}
	psPrevSlot, psPrevVal = slot, value
}

// psBoxSlot is called for each pointer slot of a boxed interface value in a key.
func psBoxSlot(slot, value uintptr) { psMarkKey(value) }

func psMarkKey(v uintptr) {
	if v-immixBase >= immixTop<<immixBlockShift {
		return
	}
	if o, _ := lxrResolve(v); o != 0 && *psClassOf(o)&psMarked != 0 {
		*psClassOf(o) |= psMapKey
	}
}

func psIfaceKey(key uintptr) {
	itf := *(*interface{})(unsafe.Pointer(key))
	value := *(*uintptr)(unsafe.Pointer(key + 8))
	switch reflectlite.ValueOf(itf).RawType().Kind() {
	case reflectlite.Chan, reflectlite.Ptr, reflectlite.UnsafePointer:
		psMarkKey(value)
		return
	}
	// a boxed value: its pointer slots are hashed by address if they are pointers (upper bound)
	if value-immixBase >= immixTop<<immixBlockShift {
		return
	}
	obj, kind := lxrResolve(value)
	if obj == 0 {
		return
	}
	lay, payload, n := lxrPayload(obj, kind)
	if payload == value && lay != 0 && lay != uintptr(gclayout.Conservative) && !gcLayout(lay).pointerFree() {
		lxrScanSlots(lay, payload, n, psBoxSlot)
	}
}

// ---- counting -----------------------------------------------------------------------------------

func psCount() {
	for i := range psSums {
		psSums[i] = 0
	}
	for b := uintptr(0); b < immixTop; b++ {
		switch immixEntry(b).state {
		case immixBlockImmix:
			first := (immixBlockAddr(b) - immixBase) >> immixGranuleShift
			for g := first; g < first+immixBlockSize>>immixGranuleShift; g += 4 {
				by := *(*uint8)(unsafe.Pointer(immixStarts.base + g>>2))
				for i := uintptr(0); by != 0; i, by = i+1, by>>2 {
					if kind := uintptr(by & 3); kind != 0 {
						psObject(immixBase+(g+i)<<immixGranuleShift, kind)
					}
				}
			}
		case immixBlockLosHead:
			psObject(immixBlockAddr(b), immixKindLarge)
		}
	}
	// lines and blocks
	nl := immixTop * immixLinesPerBlock
	for b := uintptr(0); b < immixTop; b++ {
		used, free1, free2 := 0, 0, 0
		for l := b * immixLinesPerBlock; l < (b+1)*immixLinesPerBlock && l < nl; l++ {
			f := *(*uint8)(unsafe.Pointer(psLines.base + l))
			if f&plAny == 0 {
				continue
			}
			used++
			psSums[29]++
			if f&plYoung != 0 {
				psSums[24]++
			}
			if f&plMoveS1 != 0 && f&plBlockS1 == 0 {
				psSums[25]++
				free1++
			}
			if f&plMoveS2 != 0 && f&plBlockS2 == 0 {
				psSums[26]++
				free2++
			}
		}
		if used != 0 && free1 == used {
			psSums[27]++
		}
		if used != 0 && free2 == used {
			psSums[28]++
		}
	}
	print("PINSTUDY ", gcNumGC, " ", uint64(psSamples), " ", psLive, " ", psYoungB, " ", psYoungLarge, " ", psYoungCons)
	for i := 0; i < 18; i++ {
		print(" ", psSums[i])
	}
	for i := 24; i < 30; i++ {
		print(" ", psSums[i])
	}
	print("\n")
	psLive, psYoungB, psYoungLarge, psYoungCons = 0, 0, 0, 0
}

var psLive, psYoungB, psYoungLarge, psYoungCons uint64

var psClassBits = [9]uint8{psStack, psStackDead, psStackObj, psIface, psClosure, psMapKey, psS1, psS2, psS2W}

func psObject(obj, kind uintptr) {
	c := *psClassOf(obj)
	if c&psMarked == 0 {
		return
	}
	bytes := lxrObjectBytes(obj, kind)
	lay := *(*uintptr)(unsafe.Pointer(obj))
	cons := lay == uintptr(gclayout.Conservative)
	psLive += uint64(bytes)
	evac := false
	if c&psYoung != 0 {
		switch {
		case kind == immixKindLarge:
			psYoungLarge += uint64(bytes)
		case cons:
			psYoungCons += uint64(bytes)
		default:
			psYoungB += uint64(bytes)
			evac = true
		}
	}
	for i, bits := range psClassBits {
		if c&bits != 0 {
			psSums[2*i] += uint64(bytes)
			if evac {
				psSums[2*i+1] += uint64(bytes)
			}
		}
	}
	// lines (a straddling object touches each line it reaches)
	var f uint8 = plAny
	if evac {
		f |= plYoung
		if c&psS1 != 0 {
			f |= plBlockS1
		} else {
			f |= plMoveS1
		}
		if c&psS2 != 0 {
			f |= plBlockS2
		} else {
			f |= plMoveS2
		}
	} else {
		f |= plBlockS1 | plBlockS2
	}
	for a := obj &^ (immixLineSize - 1); a < obj+bytes; a += immixLineSize {
		*(*uint8)(unsafe.Pointer(psLines.base + (a-immixBase)>>immixLineShift)) |= f
	}
}
