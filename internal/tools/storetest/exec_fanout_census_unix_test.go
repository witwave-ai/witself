//go:build !windows

package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

type fanoutReceiptWriter struct {
	buf    bytes.Buffer
	reject string
}

func (w *fanoutReceiptWriter) Write(data []byte) (int, error) {
	if strings.HasPrefix(string(data), w.reject) {
		return 0, io.ErrClosedPipe
	}
	return w.buf.Write(data)
}

func TestExecFanoutReplayReceiptErrors(t *testing.T) {
	for _, tc := range []struct {
		name, reject, forwarded, diagnostic string
	}{
		{"seed", "-test.shuffle ", "", "store-runner: FAIL output: cannot forward seed"},
		{"result", "PASS\n", "-test.shuffle 773411\n", "store-runner: FAIL output: cannot forward test result"},
		{"coverage", "coverage: ", "-test.shuffle 773411\nPASS\n", "store-runner: FAIL output: cannot forward coverage receipt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := replayFixtureWorker(t, "exclusive", 0, false)
			worker.renderer.batch = true
			output := &fanoutReceiptWriter{reject: tc.reject}
			run := &routedRun{
				runControl:    &runControl{ctx: t.Context(), output: t.Context()},
				flags:         TestFlags{Shuffle: "773411"},
				seed:          773411,
				workerProfile: Profile{Mode: "atomic"},
			}
			run.replayFanout(output, []workerTranscript{worker})
			if got := errors.Join(run.errs...); got == nil || got.Error() != tc.diagnostic {
				t.Fatalf("receipt write error = %v, want %q", got, tc.diagnostic)
			}
			if got := output.buf.String(); got != tc.forwarded {
				t.Fatalf("output before or after the failed receipt = %q, want %q", got, tc.forwarded)
			}
		})
	}
}

func TestExecFanoutReplayTerminalStatus(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		status     int
		err        error
		interrupt  bool
		noWorkers  bool
	}{
		{name: "passed", want: "PASS\ncoverage: [no statements]\n"},
		{name: "child-status", want: "FAIL\ncoverage: [no statements]\n", status: 17},
		{name: "recorded-error", want: "FAIL\ncoverage: [no statements]\n", err: errors.New("fixture error")},
		{name: "interrupted", want: "FAIL\ncoverage: [no statements]\n", interrupt: true},
		{name: "no-transcripts", noWorkers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			worker := replayFixtureWorker(t, "exclusive", 0, false)
			worker.renderer.batch = true
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.interrupt {
				cancel()
			}
			run := &routedRun{
				runControl:    &runControl{ctx: ctx, output: t.Context()},
				rows:          []workerRow{{status: tc.status}},
				workerProfile: Profile{Mode: "atomic"},
			}
			run.record(tc.err)
			var output bytes.Buffer
			workers := []workerTranscript{worker}
			if tc.noWorkers {
				workers = nil
			}
			run.replayFanout(&output, workers)
			if got := output.String(); got != tc.want {
				t.Fatalf("terminal output = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExecFanoutReplayErrorGroups(t *testing.T) {
	events := []Event{
		{Test: "TestOwner", OutputType: "error", Output: "first\x16\n"},
		{Test: "TestOwner", OutputType: "error-continue", Output: "continuation\n"},
		{Test: "TestOwner", OutputType: "error", Output: "second\n"},
		{Test: "TestNext", OutputType: "error", Output: "unterminated"},
		{Test: "TestNext", Output: "ordinary\n"},
	}
	const framed = "\x16=== NAME  TestOwner\n\x0ffirst\x1b\x16\ncontinuation\x0e\n" +
		"\x0fsecond\x0e\n\x16=== NAME  TestNext\n\x0funterminated\x0eordinary\n"
	for _, tc := range []struct {
		name, reject, want string
		errorEvent         int
	}{
		{"complete", "never matched", framed, -1},
		{"owner-frame", "\x16=== NAME", "", 0},
		{"continuation-newline", "\n", "\x16=== NAME  TestOwner\n\x0ffirst\x1b\x16", 1},
		{"end-group", "\x0e", "\x16=== NAME  TestOwner\n\x0ffirst\x1b\x16\ncontinuation", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writer := &fanoutReceiptWriter{reject: tc.reject}
			out := replayOutput{out: writer, batch: true, marked: true, atLineStart: true}
			for i, event := range events {
				err := out.writeEvent(event)
				const diagnostic = "store-runner: FAIL output: cannot write test output"
				if i == tc.errorEvent {
					if err == nil || err.Error() != diagnostic {
						t.Fatalf("writing event %d returned %v, want %q", i, err, diagnostic)
					}
				} else if err != nil {
					t.Fatalf("writing event %d returned %v, want no error", i, err)
				}
				if err != nil {
					break
				}
			}
			if got := writer.buf.String(); got != tc.want {
				t.Fatalf("framed error output = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExecFanoutTimeoutPercentage(t *testing.T) {
	for _, tc := range []struct {
		name, percentage, want string
		timeout                bool
		exit                   int
	}{
		{name: "after-timeout", timeout: true, exit: 2, want: "12.3"},
		{name: "regular-receipt", percentage: "45.6", timeout: true, exit: 2, want: "45.6"},
		{name: "other-exit", timeout: true, exit: 1},
		{name: "no-timeout-alarm", exit: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			renderer := failureRenderer{percentage: tc.percentage, timeoutPercentage: "12.3", timeoutAlarm: tc.timeout}
			if got := renderer.workerPercentage(tc.exit); got != tc.want {
				t.Fatalf("selected coverage percentage = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestExecFanoutCoverageFrameSelection(t *testing.T) {
	t.Run("most-recent-result", func(t *testing.T) {
		worker := replayFixtureWorker(t, "exclusive", 0, false)
		worker.renderer.observe(Event{Action: "output", OutputType: "frame", Output: "PASS\n"})
		worker.renderer.observe(Event{Action: "output", Output: "coverage: 45.6% of statements\n"})
		if got := worker.renderer.workerPercentage(0); got != "45.6" {
			t.Fatalf("coverage after a package result = %q, want 45.6", got)
		}
		worker.renderer.observe(Event{Action: "output", OutputType: "frame", Output: "FAIL\n"})
		if got := worker.renderer.workerPercentage(1); got != "" {
			t.Fatalf("old coverage survived a later package result: %q", got)
		}
	})
	t.Run("confirmed-timeout", func(t *testing.T) {
		worker := replayFixtureWorker(t, "exclusive", 0, false)
		for _, line := range []string{
			"coverage: 12.3% of statements\n",
			"panic: test timed out after 20s\n",
			"goroutine 2 [running]:\n",
			"testing.(*M).startAlarm.func1()\n",
		} {
			worker.renderer.observe(Event{Action: "output", Output: line})
		}
		if got := worker.renderer.workerPercentage(2); got != "12.3" {
			t.Fatalf("coverage from the confirmed timeout = %q, want 12.3", got)
		}
	})
}

func TestExecFanoutReplayWorkerBoundary(t *testing.T) {
	t.Run("last-marked-error", func(t *testing.T) {
		worker := replayFixtureWorker(t, "exclusive", 0, false)
		worker.renderer.batch, worker.renderer.allOutput = true, true
		worker.renderer.observe(Event{Action: "output", Test: "TestOwner", OutputType: "error", Output: "unfinished\n"})
		var output bytes.Buffer
		if err := replayWorkers(t.Context(), &output, []workerTranscript{worker}, replayMarked); err != nil {
			t.Fatal(err)
		}
		const want = "\x16=== NAME  TestOwner\n\x0funfinished\x0e\n\x16=== NAME  \n"
		if got := output.String(); got != want {
			t.Fatalf("marked worker boundary = %q, want %q", got, want)
		}
		for _, prefix := range []string{"\x0f", "\x0e"} {
			writer := &fanoutReceiptWriter{reject: prefix}
			err := replayWorkers(t.Context(), writer, []workerTranscript{worker}, replayMarked)
			const diagnostic = "store-runner: FAIL worker exclusive/0 output: cannot write test output"
			if err == nil || err.Error() != diagnostic {
				t.Fatalf("rejecting marked bytes %q returned %v, want %q", prefix, err, diagnostic)
			}
		}
	})
	t.Run("single-worker-diagnostic", func(t *testing.T) {
		worker := replayFixtureWorker(t, "parallel", 0, false)
		worker.renderer.observe(Event{Action: "output", Output: "close this writer\n"})
		writer := &fanoutReceiptWriter{reject: "close this writer"}
		err := replayWorkers(t.Context(), writer, []workerTranscript{worker}, replayText)
		const diagnostic = "store-runner: FAIL output: cannot write test output"
		if err == nil || err.Error() != diagnostic {
			t.Fatalf("single-worker replay returned %v, want %q", err, diagnostic)
		}
	})
	t.Run("text-owner-and-incomplete-line", func(t *testing.T) {
		worker := replayFixtureWorker(t, "exclusive", 0, false)
		worker.renderer.batch = true
		worker.renderer.observe(Event{Action: "output", Test: "TestOwner", Output: "owned tail"})
		worker.renderer.observe(Event{Action: "pass", Test: "TestOwner"})
		next := replayFixtureWorker(t, "parallel", 0, false)
		next.renderer.batch = true
		next.renderer.observe(Event{Action: "output", Output: "package tail"})
		var output bytes.Buffer
		if err := replayWorkers(t.Context(), &output, []workerTranscript{worker, next}, replayText); err != nil {
			t.Fatal(err)
		}
		const want = "=== NAME  TestOwner\nowned tail\n=== NAME  \npackage tail\n"
		if got := output.String(); got != want {
			t.Fatalf("text worker boundary = %q, want %q", got, want)
		}
	})
	t.Run("text-final-owner", func(t *testing.T) {
		var output bytes.Buffer
		out := replayOutput{out: &output, batch: true, previous: "TestTail", atLineStart: true}
		if err := out.endTextWorker(); err != nil {
			t.Fatal(err)
		}
		if got, want := output.String(), "=== NAME  \n"; got != want {
			t.Fatalf("final owner reset = %q, want %q", got, want)
		}
	})
	t.Run("sole-worker-text-mark", func(t *testing.T) {
		var output bytes.Buffer
		out := replayOutput{out: &output, atLineStart: true}
		if err := out.write("", "legacy \x16text\n", false); err != nil {
			t.Fatal(err)
		}
		if got, want := output.String(), "legacy text\n"; got != want {
			t.Fatalf("single-worker text = %q, want %q", got, want)
		}
	})
}

func TestExecFanoutRecordsOnlyStartedWorkers(t *testing.T) {
	for _, tc := range []struct {
		name, diagnostic string
		interrupted      bool
	}{
		{name: "expired", diagnostic: "store-runner: FAIL deadline exhausted before worker exclusive/0 started\n" +
			"store-runner: FAIL missing result: TestExclusive (not started; deadline exhausted before worker exclusive/0 started)\n" +
			"store-runner: FAIL missing result: TestParallelA (not started; exclusive phase failed)\n" +
			"store-runner: FAIL missing result: TestParallelB (not started; exclusive phase failed)"},
		{name: "interrupted", interrupted: true, diagnostic: "store-runner: FAIL missing result: TestExclusive (not started; interrupted)\n" +
			"store-runner: FAIL missing result: TestParallelA (not started; interrupted)\n" +
			"store-runner: FAIL missing result: TestParallelB (not started; interrupted)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var deadline time.Time
			if tc.interrupted {
				cancel()
			} else {
				deadline = time.Now().Add(-time.Second)
			}
			names := []string{"TestExclusive", "TestParallelA", "TestParallelB"}
			run := &routedRun{
				runControl: &runControl{ctx: ctx, output: t.Context()},
				workers:    2,
				deadline:   deadline,
				names:      names,
				assignment: storePlan{
					first: testSlot{assigned: names[:1]},
					slots: []testSlot{{assigned: names[1:2]}, {assigned: names[2:]}},
				},
			}
			run.runFanout(Profile{})
			if got := errors.Join(run.errs...); got == nil || got.Error() != tc.diagnostic {
				t.Fatalf("unstarted results = %v, want %q", got, tc.diagnostic)
			}
			if got := len(run.rows); got != 0 {
				t.Fatalf("ledger has %d process rows for unstarted workers, want 0", got)
			}
		})
	}
}

func TestExecFanoutFinishedLedger(t *testing.T) {
	const receipt = "store-runner-accounting: listed=3 started=3 completed=3 duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=2 exclusive-workers=1\n"
	for _, tc := range []struct {
		name, diagnostic string
		failed           bool
		lateSignal       bool
		status, want     int
	}{
		{name: "passed"},
		{name: "failed-subtest", failed: true},
		{name: "late-signal", lateSignal: true, want: 1, diagnostic: "store-runner: FAIL interrupted by terminated; 0 results missing\n"},
		{name: "late-signal-with-child-status", lateSignal: true, status: 17, want: 17, diagnostic: "store-runner: FAIL interrupted by terminated; 0 results missing\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledgerFile := filepath.Join(t.TempDir(), "ledger.txt")
			t.Setenv("WITSELF_STORE_TEST_LEDGER", ledgerFile)
			out, err := os.CreateTemp(t.TempDir(), "stdout")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = out.Close() })
			stderr, err := os.CreateTemp(t.TempDir(), "stderr")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stderr.Close() })
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var signal os.Signal
			if tc.lateSignal {
				cancel()
				signal = syscall.SIGTERM
			}
			control := &runControl{ctx: ctx, output: t.Context()}
			names := []string{"TestExclusive", "TestParallelA", "TestParallelB"}
			run := &routedRun{
				runControl: control,
				stdout:     &consumerOutput{file: out, control: control},
				stderr:     &consumerOutput{file: stderr, control: control},
				pkg:        "fixture/store",
				workers:    2,
				names:      names,
				assignment: storePlan{
					first: testSlot{assigned: names[:1]},
					slots: []testSlot{{assigned: names[1:2]}, {assigned: names[2:]}},
				},
				ledger: NewAccounting("fixture/store", names, 0).ledger,
				rows:   []workerRow{{status: tc.status}},
			}
			run.ledger.Top.pass = 3
			if tc.failed {
				run.ledger.Sub.fail = 1
			}
			for i, location := range []workerLocation{{"exclusive", 0}, {"parallel", 0}, {"parallel", 1}} {
				run.observations = append(run.observations, workerObservations{location, observations{
					names[i]: {starts: 1, terminals: 1, status: "pass"},
				}})
			}
			if got := run.finish(func() os.Signal { return signal }); got != tc.want {
				t.Fatalf("finished fan-out status = %d, want %d", got, tc.want)
			}
			stderrBytes, err := os.ReadFile(stderr.Name())
			if err != nil {
				t.Fatal(err)
			}
			if got := string(stderrBytes); got != tc.diagnostic {
				t.Fatalf("late interruption diagnostic = %q, want %q", got, tc.diagnostic)
			}
			ledger, err := os.ReadFile(ledgerFile)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := strings.HasSuffix(string(ledger), receipt), !tc.failed && !tc.lateSignal; got != want {
				t.Fatalf("complete ledger has success receipt = %t, want %t", got, want)
			}
		})
	}
}

func TestExecFanoutMergesOnlyValidatedCoverage(t *testing.T) {
	denominator := testProfile(t, "mode: atomic\nfixture.test/example.go:1.1,1.2 1 0\n")
	wrongMode := testProfile(t, "mode: count\nfixture.test/example.go:1.1,1.2 1 0\n")
	badBytes := denominator
	badBytes.raw = []byte("bad header\n")
	for _, tc := range []struct {
		name, diagnostic string
		coverage         []workerCoverage
	}{
		{name: "missing-profile", coverage: []workerCoverage{{id: "parallel/0", profile: denominator}, {id: "parallel/1"}}},
		{name: "incompatible-profile", diagnostic: "store-runner: FAIL coverage: profile mode differs for worker parallel/1", coverage: []workerCoverage{{id: "parallel/0", profile: denominator}, {id: "parallel/1", profile: wrongMode}}},
		{name: "unparsable-merge", diagnostic: "store-runner: FAIL coverage: invalid mode line", coverage: []workerCoverage{{id: "parallel/0", profile: badBytes}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "merged.out")
			run := &routedRun{flags: TestFlags{CoverProfile: path}}
			err := run.mergeWorkerCoverage(denominator, tc.coverage)
			var got string
			if err != nil {
				got = err.Error()
			}
			if got != tc.diagnostic {
				t.Fatalf("profile merge diagnostic = %q, want %q", got, tc.diagnostic)
			}
			if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unvalidated merge left a coverage file: %v", err)
			}
		})
	}
}

func TestExecFanoutKeepsCoverageWorkerAndFailure(t *testing.T) {
	const profileText = "mode: atomic\nfixture.test/example.go:1.1,1.2 1 0\n"
	const workerFailure = "store-runner: FAIL fixture worker failed"
	denominator := testProfile(t, profileText)
	path := filepath.Join(t.TempDir(), "private.out")
	if err := os.WriteFile(path, []byte(profileText), 0o600); err != nil {
		t.Fatal(err)
	}
	execution := workerExecution{
		row:        workerRow{workerPlan: workerPlan{workerLocation: workerLocation{"parallel", 2}}, status: 7},
		profile:    path,
		percentage: "0.0",
		err:        failf("fixture worker failed"),
	}
	run := &routedRun{}
	coverage, err := run.collectWorkerCoverage(execution, denominator)
	if coverage.id != "parallel/2" || coverage.profile.Mode != "atomic" || err == nil || err.Error() != workerFailure {
		t.Fatalf("valid coverage input = worker %q mode %q error %v, want parallel/2, atomic, and the worker failure", coverage.id, coverage.profile.Mode, err)
	}
	execution.profile = filepath.Join(t.TempDir(), "absent.out")
	coverage, err = run.collectWorkerCoverage(execution, denominator)
	const missing = workerFailure + "\nstore-runner: FAIL coverage: missing profile for worker parallel/2"
	if coverage.profile.Mode != "" || err == nil || err.Error() != missing {
		t.Fatalf("missing coverage input = mode %q error %v, want empty mode and %q", coverage.profile.Mode, err, missing)
	}
}
