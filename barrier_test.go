package main

import (
	"bytes"
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tinygo-org/tinygo/builder"
)

// immixBarrierOutput builds and runs a program with -gc=immix and the given
// extra build tags, returning its combined output and the run error.
func immixBarrierOutput(t *testing.T, path string, args []string, tags ...string) (string, error) {
	t.Helper()
	options := optionsFromTarget("", sema)
	options.GC = "immix"
	options.Tags = append(options.Tags, tags...)
	config, err := builder.NewConfig(&options)
	if err != nil {
		t.Fatal(err)
	}
	output := &bytes.Buffer{}
	_, err = buildAndRun(path, config, output, args, nil, time.Minute, func(cmd *exec.Cmd, result *builder.BuildResult) error {
		cmd.Stdout = nil
		cmd.Stderr = nil
		data, runErr := cmd.CombinedOutput()
		output.Write(data)
		return runErr
	})
	return output.String(), err
}

func skipUnlessImmixHost(t *testing.T) {
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("-gc=immix is only supported on linux/amd64")
	}
}

// TestImmixBarrierLogging checks the field-logging behaviour of the write
// barrier: 1000 first stores to mature fields are logged exactly once each, and
// the second store to every field is not logged at all.
func TestImmixBarrierLogging(t *testing.T) {
	t.Parallel()
	skipUnlessImmixHost(t)
	out, err := immixBarrierOutput(t, "testdata/gcimmix-barrier/main.go", nil, "gcbarrier", "gcdebug")
	if err != nil || !strings.Contains(out, "PASS") {
		t.Fatalf("program failed: %v\n%s", err, out)
	}
	// The first barrier line after the marker belongs to the collection that
	// ends the epoch with the stores.
	after := out[strings.Index(out, "stores begin"):]
	var barrierLine string
	for _, line := range strings.Split(after, "\n") {
		if strings.Contains(line, "barrier slow paths this epoch") {
			barrierLine = line
			break
		}
	}
	if !strings.Contains(barrierLine, "epoch: 1000 ") {
		t.Errorf("expected exactly 1000 slow path executions for the stores, got %q in:\n%s", barrierLine, after)
	}
}

// TestImmixBarrierCoverageChecker checks that the coverage checker aborts when a
// pointer is written in a way the barrier cannot see, and stays quiet when all
// stores go through the barrier or the bulk barrier (copy, append, clear).
func TestImmixBarrierCoverageChecker(t *testing.T) {
	t.Parallel()
	skipUnlessImmixHost(t)
	for _, test := range []struct {
		arg       string
		wantMiss  bool
		wantInOut string
	}{
		{"", false, "no violation detected"},
		// A pointer written as an integer is invisible to the compiler.
		{"uintptr", true, "write without barrier"},
		// Range writes are covered by the bulk barrier.
		{"copy", false, "no violation detected"},
		{"append", false, "no violation detected"},
		{"clear", false, "no violation detected"},
	} {
		t.Run("case="+test.arg, func(t *testing.T) {
			out, err := immixBarrierOutput(t, "testdata/gcimmix-barrier-miss/main.go", []string{test.arg}, "gcbarrier", "gccheck")
			missed := strings.Contains(out, "missed write barrier")
			if test.wantMiss && (err == nil || !missed) {
				t.Errorf("the checker should have aborted (err=%v):\n%s", err, out)
			}
			if !test.wantMiss && (err != nil || missed) {
				t.Errorf("unexpected failure (err=%v):\n%s", err, out)
			}
			if !strings.Contains(out, test.wantInOut) {
				t.Errorf("output should contain %q:\n%s", test.wantInOut, out)
			}
		})
	}
}

// TestImmixBarrierRaceIsClosed checks the fix for the barrier/store race (a
// thread stopped by the collector between its barrier and its store). The program
// only does correctly barriered stores; the gccheckdelay tag widens the window so
// that the race happens in nearly every run. The collector must log the pending
// field itself (barrierPrelog), so the coverage checker, which has no excuse for
// this, must not abort. Without the fix this program aborts in about 7 of 12 runs.
func TestImmixBarrierRaceIsClosed(t *testing.T) {
	t.Parallel()
	skipUnlessImmixHost(t)
	for run := 0; run < 5; run++ {
		out, err := immixBarrierOutput(t, "testdata/gcimmix-barrier-race/main.go", nil, "gcbarrier", "gccheck", "gccheckdelay")
		if err != nil || !strings.Contains(out, "PASS") || strings.Contains(out, "missed write barrier") {
			t.Fatalf("run %d: a store was lost across a collection (err=%v):\n%s", run, err, out)
		}
	}
}
