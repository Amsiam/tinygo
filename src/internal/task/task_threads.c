//go:build none

#define _GNU_SOURCE
#include <pthread.h>
#include <signal.h>
#include <stdint.h>
#include <stdio.h>
#include <unistd.h>

#ifdef __linux__
#include <semaphore.h>

// BDWGC also uses SIGRTMIN+6 on Linux, which seems like a reasonable choice.
#define taskPauseSignal (SIGRTMIN + 6)

#elif __APPLE__
#include <dispatch/dispatch.h>
// SIGIO is for interrupt-driven I/O.
// I don't think anybody should be using this nowadays, so I think we can
// repurpose it as a signal for GC.
// BDWGC uses a special way to pause/resume other threads on MacOS, which may be
// better but needs more work. Using signal keeps the code similar between Linux
// and MacOS.
#define taskPauseSignal SIGIO

#endif // __linux__, __APPLE__

// Pointer to the current task.Task structure.
// Ideally the entire task.Task structure would be a thread-local variable but
// this also works.
static __thread void *current_task;

struct state_pass {
    void      *(*start)(void*);
    void      *args;
    void      *task;
    uintptr_t *stackTop;
    #if __APPLE__
    dispatch_semaphore_t startlock;
    #else
    sem_t     startlock;
    #endif
};

// Handle the GC pause in Go.
void tinygo_task_gc_pause(int sig);

#if defined(__linux__) && defined(__x86_64__)
#include <stdlib.h>
#include <ucontext.h>

// Restartable barrier windows of -gc=lxr (design L2-threads-windows, T-060): the compiler emits each
// pointer store into the heap as one asm block that tests the slot's unlog bit and stores only if it is
// clear, and records the block's [start, end) here. A thread stopped after the test and before the store
// would store after the pause re-armed the bit, unlogged; it is moved back to the test instead. Every
// register the block reads is an input it never writes, so running the test again is safe. The section is
// absent in other builds (weak symbols, null).
extern uintptr_t __start_lxr_windows[] __attribute__((weak));
extern uintptr_t __stop_lxr_windows[] __attribute__((weak));
static int lxr_no_rewind; // TINYGO_LXR_NO_REWIND=1: the planted bug of the T-060 stress test
int tinygo_lxr_no_ranges;  // TINYGO_LXR_NO_RANGES=1: collections ignore bulk ranges (planted bug, T-068)
int tinygo_lxr_no_nostop;  // TINYGO_LXR_NO_NOSTOP=1: the allocator's no-stop sections are ignored (T-069)
int tinygo_lxr_no_carry;   // TINYGO_LXR_NO_CARRY=1: pauses ignore carried log entries (T-069)
int tinygo_lxr_plant;      // TINYGO_LXR_PLANT=n: one numbered planted bug of the T-070 tests

static int lxr_window_cmp(const void *a, const void *b) {
    uintptr_t x = *(const uintptr_t *)a, y = *(const uintptr_t *)b;
    return x < y ? -1 : x > y;
}

// Sorted by start once, before a second thread exists (the section is writable); windows never overlap.
static void lxr_windows_sort(void) {
    if (__start_lxr_windows != NULL && __stop_lxr_windows > __start_lxr_windows) {
        qsort(__start_lxr_windows, (__stop_lxr_windows - __start_lxr_windows) / 2, 2 * sizeof(uintptr_t), lxr_window_cmp);
    }
}

static void tinygo_task_gc_pause_info(int sig, siginfo_t *info, void *context) {
    ucontext_t *uc = context;
    uintptr_t pc = uc->uc_mcontext.gregs[REG_RIP];
    if (!lxr_no_rewind && __start_lxr_windows != NULL) {
        // the last window that starts before pc
        size_t lo = 0, hi = (__stop_lxr_windows - __start_lxr_windows) / 2;
        while (lo < hi) {
            size_t mid = (lo + hi) / 2;
            if (__start_lxr_windows[2 * mid] < pc) {
                lo = mid + 1;
            } else {
                hi = mid;
            }
        }
        if (lo > 0) {
            uintptr_t *w = &__start_lxr_windows[2 * (lo - 1)];
            if (pc > w[0] && pc < w[1]) {
                uc->uc_mcontext.gregs[REG_RIP] = w[0];
            }
        }
    }
    tinygo_task_gc_pause(sig);
}
#endif

// Initialize the main thread.
void tinygo_task_init(void *mainTask, pthread_t *thread, int *numCPU, void *context) {
    // Make sure the current task pointer is set correctly for the main
    // goroutine as well.
    current_task = mainTask;

    // Store the thread ID of the main thread.
    *thread = pthread_self();

    // Register the "GC pause" signal for the entire process.
    // Using pthread_kill, we can still send the signal to a specific thread.
    struct sigaction act = { 0 };
#if defined(__linux__) && defined(__x86_64__)
    const char *nr = getenv("TINYGO_LXR_NO_REWIND");
    lxr_no_rewind = nr != NULL && nr[0] == '1';
    const char *ng = getenv("TINYGO_LXR_NO_RANGES");
    tinygo_lxr_no_ranges = ng != NULL && ng[0] == '1';
    const char *nn = getenv("TINYGO_LXR_NO_NOSTOP");
    tinygo_lxr_no_nostop = nn != NULL && nn[0] == '1';
    const char *nc = getenv("TINYGO_LXR_NO_CARRY");
    tinygo_lxr_no_carry = nc != NULL && nc[0] == '1';
    const char *np = getenv("TINYGO_LXR_PLANT");
    tinygo_lxr_plant = np != NULL ? atoi(np) : 0;
    lxr_windows_sort();
    act.sa_sigaction = tinygo_task_gc_pause_info;
    act.sa_flags = SA_RESTART | SA_SIGINFO;
#else
    act.sa_handler = tinygo_task_gc_pause;
    act.sa_flags = SA_RESTART;
#endif
    sigaction(taskPauseSignal, &act, NULL);

    // Obtain the number of CPUs available on program start (for NumCPU).
    int num = sysconf(_SC_NPROCESSORS_ONLN);
    if (num <= 0) {
        // Fallback in case there is an error.
        num = 1;
    }
    *numCPU = num;
}

uint32_t *tinygo_task_exited(void*);

// Helper to start a goroutine while also storing the 'task' structure.
static void* start_wrapper(void *arg) {
    struct state_pass *state = arg;
    void *(*start)(void*) = state->start;
    void *args = state->args;
    current_task = state->task;

    // Save the current stack pointer in the goroutine state, for the GC.
    int stackAddr;
    *(state->stackTop) = (uintptr_t)(&stackAddr);

    // Notify the caller that the thread has successfully started and
    // initialized.
    #if __APPLE__
    dispatch_semaphore_signal(state->startlock);
    #else
    sem_post(&state->startlock);
    #endif

    // Run the goroutine function.
    start(args);

    // Notify the Go side this thread will exit. The store to *exited is the thread's last access to its
    // task: until then the task stays reachable (T-071).
    uint32_t *exited = tinygo_task_exited(current_task);
    __atomic_store_n(exited, 1, __ATOMIC_RELEASE);

    return NULL;
};

// Start a new goroutine in an OS thread.
int tinygo_task_start(uintptr_t fn, void *args, void *task, pthread_t *thread, uintptr_t *stackTop, uintptr_t stackSize, void *context) {
    // Sanity check. Should get optimized away.
    if (sizeof(pthread_t) != sizeof(void*)) {
        __builtin_trap();
    }

    struct state_pass state = {
        .start     = (void*)fn,
        .args      = args,
        .task      = task,
        .stackTop  = stackTop,
    };
    #if __APPLE__
    state.startlock = dispatch_semaphore_create(0);
    #else
    sem_init(&state.startlock, 0, 0);
    #endif
    pthread_attr_t attrs;
    pthread_attr_init(&attrs);
	pthread_attr_setdetachstate(&attrs, PTHREAD_CREATE_DETACHED);
    pthread_attr_setstacksize(&attrs, stackSize);
    int result = pthread_create(thread, &attrs, &start_wrapper, &state);
    pthread_attr_destroy(&attrs);
	if (result != 0) {
		return result;
	}

    // Wait until the thread has been created and read all state_pass variables.
    #if __APPLE__
    dispatch_semaphore_wait(state.startlock, DISPATCH_TIME_FOREVER);
    dispatch_release(state.startlock);
    #else
    sem_wait(&state.startlock);
    sem_destroy(&state.startlock);
    #endif

    return result;
}

// Return the current task (for task.Current()).
void* tinygo_task_current(void) {
    return current_task;
}

// Exit the current thread.
void tinygo_task_exit_thread(uint32_t *exited) {
    __atomic_store_n(exited, 1, __ATOMIC_RELEASE); // the last access to the task (T-071)
    pthread_exit(NULL);
}

// Send a signal to cause the task to pause for the GC mark phase.
void tinygo_task_send_gc_signal(pthread_t thread) {
    pthread_kill(thread, taskPauseSignal);
}
