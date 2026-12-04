//go:build scheduler.threads

package task

import (
	"sync/atomic"
	"unsafe"
)

// If true, print verbose debug logs.
const verbose = false

// Scheduler-specific state.
type state struct {
	// Goroutine ID. The number here is not really significant and after a while
	// it could wrap around. But it is useful for debugging.
	id uintptr

	// Thread ID, pthread_t or similar (typically implemented as a pointer).
	thread threadID

	// Highest address of the stack. It is stored when the goroutine starts, and
	// is needed to be able to scan the stack.
	stackTop uintptr

	// Lowest address of the stack.
	// This is populated when the thread is stopped by the GC.
	stackBottom uintptr

	// Next task in the activeTasks queue.
	QueueNext *Task

	// Semaphore to pause/resume the thread atomically.
	pauseSem Semaphore

	// The heap range a bulk copy of -gc=lxr is writing, from its barrier until the copy is done (end 0:
	// none). See GCBulkBegin.
	bulkStart, bulkEnd atomic.Uintptr

	// A no-stop section of the allocator (design L2-rc-threads s2): while *noStop is set, the GC stop
	// signal only sets *stopPending, and the thread stops itself when it leaves the section. The words
	// live in the allocator's per-thread state, on cache lines no other thread writes (GCBindNoStop).
	noStop, stopPending *uint32

	// Set to 1 by the thread, from C, as its last access to this task once it has left activeTasks (design
	// L3-thread-exit, T-071). Until then the task stays on exitingTasks, so that it is not freed.
	exited uint32
}

// Goroutine counter, starting at 0 for the main goroutine.
var goroutineID uintptr

var numCPU int32

var mainTask Task

// Queue of tasks (see QueueNext) that currently exist in the program.
var activeTasks = &mainTask
var activeTaskCount uint32 = 1
var activeTaskLock PMutex

// Tasks that have left activeTasks and whose threads may still be running (linked by QueueNext, under
// activeTaskLock). A pause neither stops nor scans these threads; the list only keeps the tasks reachable
// until each thread has set state.exited.
var exitingTasks *Task
var mainExitedByGoexit bool

func OnSystemStack() bool {
	runtimeFatal("todo: task.OnSystemStack")
	return false
}

// Initialize the main goroutine state. Must be called by the runtime on
// startup, before starting any other goroutines.
func Init(sp uintptr) {
	mainTask.state.stackTop = sp
	tinygo_task_init(&mainTask, &mainTask.state.thread, &numCPU)
}

// Return the task struct for the current thread.
func Current() *Task {
	t := (*Task)(tinygo_task_current())
	if t == nil {
		runtimeFatal("unknown current task")
	}
	return t
}

func NumGoroutine() int {
	activeTaskLock.Lock()
	count := activeTaskCount
	activeTaskLock.Unlock()
	return int(count)
}

// Pause pauses the current task, until it is resumed by another task.
// It is possible that another task has called Resume() on the task before it
// hits Pause(), in which case the task won't be paused but continues
// immediately.
func Pause() {
	// Wait until resumed
	t := Current()
	if verbose {
		println("*** pause:  ", t.state.id)
	}
	t.state.pauseSem.Wait()
}

// Resume the given task.
// It is legal to resume a task before it gets paused, it means that the next
// call to Pause() won't pause but will continue immediately. This happens in
// practice sometimes in channel operations, where the Resume() might get called
// between the channel unlock and the call to Pause().
func (t *Task) Resume() {
	if verbose {
		println("*** resume: ", t.state.id)
	}
	// Increment the semaphore counter.
	// If the task is currently paused in Wait(), it will resume.
	// If the task is not yet paused, the next call to Wait() will continue
	// immediately.
	t.state.pauseSem.Post()
}

// Start a new OS thread.
func start(fn uintptr, args unsafe.Pointer, stackSize uintptr) {
	t := &Task{}
	inheritSynctest(t)
	t.state.id = atomic.AddUintptr(&goroutineID, 1)
	if verbose {
		println("*** start:  ", t.state.id, "from", Current().state.id)
	}

	// Start the new thread, and add it to the list of threads.
	// Do this with a lock so that only started threads are part of the queue
	// and the stop-the-world GC won't see threads that haven't started yet or
	// are not fully started yet.
	activeTaskLock.Lock()
	pruneExiting()
	errCode := tinygo_task_start(fn, args, t, &t.state.thread, &t.state.stackTop, stackSize)
	if errCode != 0 {
		runtimeFatal("could not start thread")
	}
	t.state.QueueNext = activeTasks
	activeTasks = t
	activeTaskCount++
	activeTaskLock.Unlock()
}

// taskExited is called by the thread's start function after the goroutine returned. It returns the word the
// C side sets as the thread's last access to t.
//
//export tinygo_task_exited
func taskExited(t *Task) *uint32 {
	if verbose {
		println("*** exit:", t.state.id)
	}

	if exit(t) {
		runtimeFatal("all goroutines are asleep - deadlock!")
	}
	gcPlantAfterExit(t)
	return &t.state.exited
}

func exit(t *Task) bool {
	exitSynctest(t)
	gcThreadExit(t)

	// Remove from the queue.
	// TODO: this can be made more efficient by using a doubly linked list.
	activeTaskLock.Lock()
	pruneExiting()
	found := false
	for q := &activeTasks; *q != nil; q = &(*q).state.QueueNext {
		if *q == t {
			*q = t.state.QueueNext
			found = true
			activeTaskCount--
			break
		}
	}
	if found {
		// keep t reachable until its thread stops touching it (it sets state.exited)
		t.state.QueueNext = exitingTasks
		exitingTasks = t
	}
	deadlocked := mainExitedByGoexit && activeTaskCount == 0
	activeTaskLock.Unlock()

	// Sanity check.
	if !found {
		runtimeFatal("taskExited failed")
	}
	return deadlocked
}

// pruneExiting drops the tasks whose threads no longer touch them. Called with activeTaskLock held, and
// never while the collector holds the log locks (its stores have write barriers).
func pruneExiting() {
	for q := &exitingTasks; *q != nil; {
		if atomic.LoadUint32(&(*q).state.exited) != 0 || gcPlantDropExiting() {
			*q = (*q).state.QueueNext
		} else {
			q = &(*q).state.QueueNext
		}
	}
}

func otherTasks(current *Task) uint32 {
	if activeTaskCount == 0 {
		return 0
	}
	return activeTaskCount - 1
}

// Goexit exits the current task. If this is the main task and there are no other
// goroutines, it reports a deadlock.
func Goexit() {
	t := Current()
	if t == &mainTask {
		activeTaskLock.Lock()
		noOtherTasks := otherTasks(t) == 0
		if !noOtherTasks {
			mainExitedByGoexit = true
		}
		activeTaskLock.Unlock()
		if noOtherTasks {
			runtimeFatal("all goroutines are asleep - deadlock!")
		}
	}
	if exit(t) {
		runtimeFatal("all goroutines are asleep - deadlock!")
	}
	tinygo_task_exit(&t.state.exited)
}

func CoroExit(next *Task) {
	t := Current()
	synctestTaskWake(next)
	if exit(t) {
		runtimeFatal("all goroutines are asleep - deadlock!")
	}
	scheduleTaskNoWake(next)
	tinygo_task_exit(&t.state.exited)
}

// Yield yields the current thread to the OS scheduler.
func Yield() {
	sched_yield()
}

// scanWaitGroup is used to wait on until all threads have finished the current state transition.
var scanWaitGroup waitGroup

type waitGroup struct {
	f Futex
}

//go:noheap
func (wg *waitGroup) reset(n uint32) {
	wg.f.Store(n)
}

//go:noheap
func (wg *waitGroup) done() {
	if wg.f.Add(^uint32(0)) == 0 {
		wg.f.WakeAll()
	}
}

//go:noheap
func (wg *waitGroup) wait() {
	for {
		val := wg.f.Load()
		if val == 0 {
			return
		}
		wg.f.Wait(val)
	}
}

// gcState is used to track and notify threads when the GC is stopping/resuming.
var gcState Futex

const (
	gcStateResumed = iota
	gcStateStopped
)

// GC scan phase. Because we need to stop the world while scanning, this kinda
// needs to be done in the tasks package.
//
// After calling this function, GCResumeWorld needs to be called once to resume
// all threads again.
//
//go:noheap
func GCStopWorldAndScan() {
	current := Current()

	// NOTE: This does not need to be atomic.
	if gcState.Load() == gcStateResumed {
		// Don't allow new goroutines to be started while pausing/resuming threads
		// in the stop-the-world phase.
		activeTaskLock.Lock()

		// Drop the exiting tasks whose threads are done with them: only now may a collection free them.
		// Before gcBeforeStop, which takes the log locks that these stores' barriers need.
		pruneExiting()

		// Wait for threads to finish resuming.
		scanWaitGroup.wait()

		// Change the gc state to stopped.
		// NOTE: This does not need to be atomic.
		gcState.Store(gcStateStopped)

		// Anything the collector must hold before the other threads stop. It comes after activeTaskLock:
		// a thread that holds that lock may still need it (the write barrier logs of -gc=lxr).
		gcBeforeStop()

		// Set the number of threads to wait for.
		scanWaitGroup.reset(otherTasks(current))

		// Pause all other threads.
		for t := activeTasks; t != nil; t = t.state.QueueNext {
			if t != current {
				tinygo_task_send_gc_signal(t.state.thread)
			}
		}

		// Wait for the threads to finish stopping.
		scanWaitGroup.wait()
	}

	// Scan other thread stacks.
	for t := activeTasks; t != nil; t = t.state.QueueNext {
		if t != current {
			markRoots(t.state.stackBottom, t.state.stackTop)
		}
	}

	// Scan the current stack, and all current registers.
	scanCurrentStack()

	// Scan all globals (implemented in the runtime).
	gcScanGlobals()
}

// After the GC is done scanning, resume all other threads.
//
//go:noheap
func GCResumeWorld() {
	// NOTE: This does not need to be atomic.
	if gcState.Load() == gcStateResumed {
		// This is already resumed.
		return
	}

	// Set the wait group to track resume progress.
	scanWaitGroup.reset(otherTasks(Current()))

	// Set the state to resumed.
	gcState.Store(gcStateResumed)

	// Wake all of the stopped threads.
	gcState.WakeAll()

	// Allow goroutines to start and exit again.
	activeTaskLock.Unlock()
}

//go:linkname markRoots runtime.markRoots
func markRoots(start, end uintptr)

// Scan globals, implemented in the runtime package.
func gcScanGlobals()

var stackScanLock PMutex

//export tinygo_task_gc_pause
func tingyo_task_gc_pause(sig int32) {
	if s := &Current().state; s.noStop != nil && atomic.LoadUint32(s.noStop) != 0 && lxrNoNoStop == 0 {
		// inside a no-stop section: the thread stops when it leaves it (GCNoStopLeft)
		atomic.StoreUint32(s.stopPending, 1)
		return
	}

	// Write the entrty stack pointer to the state.
	Current().state.stackBottom = uintptr(stacksave())

	// Notify the GC that we are stopped.
	scanWaitGroup.done()

	// Wait for the GC to resume.
	for gcState.Load() == gcStateStopped {
		gcState.Wait(gcStateStopped)
	}

	// Notify the GC that we have resumed.
	scanWaitGroup.done()
}

//go:export tinygo_scanCurrentStack
func scanCurrentStack()

//go:linkname stacksave runtime.stacksave
func stacksave() unsafe.Pointer

// Return the highest address of the current stack.
func StackTop() uintptr {
	return Current().state.stackTop
}

// Using //go:linkname instead of //export so that we don't tell the compiler
// that the 't' parameter won't escape (because it will).
//
//go:linkname tinygo_task_init tinygo_task_init
func tinygo_task_init(t *Task, thread *threadID, numCPU *int32)

// Here same as for tinygo_task_init.
//
//go:linkname tinygo_task_start tinygo_task_start
func tinygo_task_start(fn uintptr, args unsafe.Pointer, t *Task, thread *threadID, stackTop *uintptr, stackSize uintptr) int32

// Stores 1 to *exited (the thread's last access to its task), then exits the thread.
//
//go:linkname tinygo_task_exit tinygo_task_exit_thread
func tinygo_task_exit(exited *uint32)

// Pause the thread by sending it a signal.
//
//export tinygo_task_send_gc_signal
func tinygo_task_send_gc_signal(threadID)

//export tinygo_task_current
func tinygo_task_current() unsafe.Pointer

//export sched_yield
func sched_yield() int32

func NumCPU() int {
	return int(numCPU)
}

// GCBulkBegin records that the current thread is about to log and then copy into [start, end), which a
// collection must not end the epoch of until GCBulkEnd (design L2-threads-windows s9, T-068). One range per
// thread: the runtime's helpers begin, copy and end with nothing in between. The end is stored last, so a
// thread stopped halfway shows no range (it has logged nothing for it yet).
//
//go:noinline
func GCBulkBegin(start, end uintptr) {
	s := &Current().state
	if s.bulkEnd.Load() != 0 {
		runtimeFatal("lxr: a bulk copy began inside another (a missing end)")
	}
	s.bulkStart.Store(start)
	s.bulkEnd.Store(end)
}

// GCBulkEnd ends the current thread's range, after the copy's last store.
//
//go:noinline
func GCBulkEnd() {
	Current().state.bulkEnd.Store(0)
}

// GCBulkAny reports whether any thread has a bulk range open. Only while the world is stopped.
func GCBulkAny() bool {
	if lxrNoRanges != 0 {
		return false
	}
	for t := activeTasks; t != nil; t = t.state.QueueNext {
		if t.state.bulkEnd.Load() != 0 {
			return true
		}
	}
	return false
}

//go:extern tinygo_lxr_no_ranges
var lxrNoRanges int32

//go:extern tinygo_lxr_no_nostop
var lxrNoNoStop int32

//go:extern tinygo_lxr_no_carry
var lxrNoCarry int32

//go:extern tinygo_lxr_plant
var lxrPlant int32

// GCPlant returns the planted bug TINYGO_LXR_PLANT=n of the T-070 tests (0: none).
func GCPlant() int { return int(lxrPlant) }

// GCPlantedNoCarry reports the planted bug TINYGO_LXR_NO_CARRY=1 (T-069 tests).
func GCPlantedNoCarry() bool { return lxrNoCarry != 0 }

// GCBulkCovers reports whether addr is in a thread's bulk range. Only while the world is stopped.
func GCBulkCovers(addr uintptr) bool {
	if lxrNoRanges != 0 {
		return false
	}
	for t := activeTasks; t != nil; t = t.state.QueueNext {
		if end := t.state.bulkEnd.Load(); end != 0 && addr >= t.state.bulkStart.Load() && addr < end {
			return true
		}
	}
	return false
}

// GCBindNoStop tells the stop handler of the current thread where its no-stop words are; nil, nil when
// its allocator state goes away.
func GCBindNoStop(noStop, pending *uint32) {
	s := &Current().state
	s.noStop, s.stopPending = noStop, pending
}

// GCUnbindNoStop is GCBindNoStop(nil, nil) for an exiting task t.
func GCUnbindNoStop(t *Task) { t.state.noStop, t.state.stopPending = nil, nil }

// GCNoStopLeft is called by a thread that left a no-stop section with a stop pending: it stops now, in an
// ordinary signal handler call, so that the stack scan sees its registers in the signal frame.
//
//go:noinline
func GCNoStopLeft() {
	s := &Current().state
	atomic.StoreUint32(s.stopPending, 0)
	tinygo_task_send_gc_signal(s.thread)
}
