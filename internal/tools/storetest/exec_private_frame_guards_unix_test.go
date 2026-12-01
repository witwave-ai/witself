//go:build !windows

package main

import (
	"strings"
	"testing"
)

const ordinaryReplayWorker = `{"Action":"output","Output":"other worker\n"}` + "\n"

func TestExecReplayPrivateFrameGuards(t *testing.T) {
	const (
		markedPass      = `{"Action":"output","OutputType":"frame","Output":"PASS\n"}` + "\n"
		unmarkedPass    = `{"Action":"output","Output":"PASS\n"}` + "\n"
		markedNote      = `{"Action":"output","OutputType":"frame","Output":"=== NAME  \n"}` + "\n"
		testMarkedPass  = `{"Action":"output","Test":"TestLeft","OutputType":"frame","Output":"PASS\n"}` + "\n"
		coverage        = `{"Action":"output","Output":"coverage: 17.0% of statements\n"}` + "\n"
		testCoverage    = `{"Action":"output","Test":"TestLeft","Output":"coverage: 17.0% of statements\n"}` + "\n"
		typedCoverage   = `{"Action":"output","OutputType":"frame","Output":"coverage: 17.0% of statements\n"}` + "\n"
		partialCoverage = `{"Action":"output","Output":"coverage: 17.0% of statements"}` + "\n"
		partialTest     = `{"Action":"output","Test":"TestLeft","Output":"coverage: 17.0% of statements"}` + "\n"
		malformed       = `{"Action":"output","Test":"TestLeft","Output":"coverage: worker diagnostic\n"}` + "\n"
		ordinaryPanic   = `{"Action":"output","Test":"TestLeft","Output":"panic: fixture panic\n"}` + "\n"
		timeoutPanic    = `{"Action":"output","Test":"TestLeft","Output":"panic: test timed out after 1ns\n"}` + "\n"
		alarmStack      = `{"Action":"output","Test":"TestLeft","Output":"\n"}` + "\n" +
			`{"Action":"output","Test":"TestLeft","Output":"goroutine 8 [running]:\n"}` + "\n" +
			`{"Action":"output","Test":"TestLeft","Output":"testing.(*M).startAlarm.func1()\n"}` + "\n"
		closeFailure   = `{"Action":"output","OutputType":"frame","Output":"FAIL\treplay\t0.010s\n"}` + "\n"
		packageFailure = `{"Action":"fail"}` + "\n"
		testRun        = `{"Action":"run","Test":"TestLeft"}` + "\n"
		testPass       = `{"Action":"pass","Test":"TestLeft"}` + "\n"
		testSeed       = `{"Action":"output","Test":"TestLeft","Output":"-test.shuffle 42\n"}` + "\n"
		otherSeed      = `{"Action":"output","Output":"-test.shuffle 43\n"}` + "\n"
		seedWithSuffix = `{"Action":"output","Output":"-test.shuffle 42\nextra output\n"}` + "\n"
	)
	for _, tc := range []struct {
		name, input string
		cover       bool
		status      int
	}{
		{"coverage_disabled", markedPass + coverage, false, 0},
		{"result_must_be_marked", unmarkedPass + coverage, true, 0},
		{"result_must_be_pass_or_fail", markedNote + coverage, true, 0},
		{"coverage_needs_result", coverage + packageFailure, true, 2},
		{"receipt_must_be_package_scoped", markedPass + testCoverage, true, 0},
		{"receipt_must_be_untyped", markedPass + typedCoverage, true, 0},
		{"receipt_must_be_complete", markedPass + partialCoverage, true, 0},
		{"ordinary_panic_keeps_coverage", testRun + testCoverage + ordinaryPanic + alarmStack + packageFailure, true, 2},
		{"timeout_receipt_must_be_complete", testRun + partialTest + timeoutPanic + alarmStack + packageFailure, true, 2},
		{"timeout_receipt_must_match_grammar", testRun + malformed + timeoutPanic + alarmStack + packageFailure, true, 2},
		{"footer_must_precede_terminal_event", closeFailure + testRun + packageFailure, true, 1},
		{"seed_must_be_package_scoped", testSeed + testRun + testPass + markedPass, true, 0},
		{"seed_must_match_exactly", otherSeed + seedWithSuffix + testRun + testPass + markedPass, true, 0},
		{"result_must_be_package_scoped", testMarkedPass + coverage, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			first := replayFixtureWorker(t, "parallel", 0, true)
			first.renderer.cover = tc.cover
			second := replayFixtureWorker(t, "parallel", 1, true)
			feedReplayGuardTranscript(t, first, tc.input, tc.status)
			feedReplayGuardTranscript(t, second, ordinaryReplayWorker, 0)
			assertGuardReplayBytes(t, []workerTranscript{first, second}, tc.input+ordinaryReplayWorker)
		})
	}
}

func TestExecReplaySoleWorkerJSONPreservesClosingRecord(t *testing.T) {
	const transcript = `{"Action":"output","OutputType":"frame","Output":"FAIL\treplay\t0.010s\n"}` + "\n" +
		`{"Action":"fail"}` + "\n"
	worker := replayFixtureWorker(t, "parallel", 0, true)
	feedReplayGuardTranscript(t, worker, transcript, 1)
	assertGuardReplayBytes(t, []workerTranscript{worker}, transcript)
}

func TestExecReplayWorkerSpoolIsolation(t *testing.T) {
	dir := t.TempDir()
	workers := make([]workerTranscript, 2)
	for i := range workers {
		renderer, err := newFailureRenderer(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = renderer.file.Close() })
		renderer.jsonMode = true
		workers[i] = workerTranscript{workerLocation: workerLocation{"parallel", i}, renderer: renderer}
	}
	const left = `{"Action":"output","Output":"alpha\n"}` + "\n"
	const right = `{"Action":"output","Output":"bravo\n"}` + "\n"
	feedReplayGuardTranscript(t, workers[0], left, 0)
	feedReplayGuardTranscript(t, workers[1], right, 0)
	assertGuardReplayBytes(t, workers, left+right)
}

func feedReplayGuardTranscript(t *testing.T, worker workerTranscript, input string, status int) {
	t.Helper()
	stream := eventStream{accounting: NewAccounting("replay", nil, 0), renderer: worker.renderer}
	_, _ = stream.Write([]byte(input))
	_, _ = stream.finish(status, false) // Synthetic transcripts intentionally omit accounting detail.
	if stream.err != nil {
		t.Fatal(stream.err)
	}
}

func assertGuardReplayBytes(t *testing.T, workers []workerTranscript, want string) {
	t.Helper()
	var replay strings.Builder
	if err := replayWorkers(t.Context(), &replay, workers, replayJSON); err != nil {
		t.Fatal(err)
	}
	if got := replay.String(); got != want {
		t.Fatalf("replay bytes = %q; want %q", got, want)
	}
}
