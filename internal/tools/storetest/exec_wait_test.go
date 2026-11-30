//go:build !windows

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	waitFixtureTimeout = time.Minute
	waitFixtureDelay   = waitFixtureTimeout / 10
)

func TestExecConverterResolutionDeadlineWinsReadyResults(t *testing.T) {
	const fatal = "process and pipes ready together let an expired resolver answer through"
	control, settle := interruptionContext(waitFixtureDelay)
	defer control.stopTimer()
	defer settle()
	resolver, err := startProcess(exec.Command("/bin/sh", "-c", "exit 0"), control, io.Discard, io.Discard, true)
	if err != nil {
		t.Fatal(fatal)
	}
	result := <-resolver.done
	if result != (processResult{}) {
		t.Fatal(fatal)
	}
	for _, pipe := range resolver.output {
		if <-pipe.done != nil {
			t.Fatal(fatal)
		}
	}

	done := make(chan processResult, 1)
	resolver.done = done
	resolver.deadlineDuringDrain = true
	// Make the real completion results ready at the cutoff repeatedly, so
	// select choosing the timer cannot mask a missing final deadline check.
	for range 128 {
		done <- result
		for _, pipe := range resolver.output {
			pipe.done <- nil
		}
		if !resolver.wait(time.Now(), 0).expired {
			t.Fatal(fatal)
		}
	}
}

func TestExecWaitsForInheritedOutputPipe(t *testing.T) {
	const fatal = "go test -exec lost output held open after the test binary exited"
	f, _ := newHostileFixture(t, "hold-output-pipe")
	f.env = append(f.env, "STORE_FIXTURE_HOLD="+(waitFixtureDelay/6).String())
	flags := []string{"-json", "-timeout=" + waitFixtureTimeout.String()}
	plain := f.goTest(false, hostilePkg, flags...)
	routed := f.goTest(true, hostilePkg, flags...)
	const tail = "fixture pipe holder's last line"
	for _, arm := range []fixtureResult{plain, routed} {
		if !arm.packageStatus(0, hostileImport) || !arm.hasOutput(tail) {
			plain.log(t, "plain")
			routed.log(t, "routed")
			t.Fatal(fatal)
		}
	}
	f.checkScratch(t, fatal)
}

func TestExecDrainsWorkerAfterTERM(t *testing.T) {
	const fatal = "go test -exec cut off the test that finished after relayed SIGTERM"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "slow-term")
		f.env = append(f.env, "STORE_FIXTURE_HOLD="+(waitFixtureDelay/6).String())
		run := startHostile(t, f, routed, fatal, "-timeout="+waitFixtureTimeout.String())
		ids := processReceipt(t, coord, run, routed, fatal)
		ids.cleanupWorker(t)
		pid := ids.worker
		if routed {
			pid = ids.runner
		}
		signalRecorded(t, pid, syscall.SIGTERM, fatal)
		result := run.result(t, fatal)
		_, receiptErr := os.Stat(filepath.Join(coord, "term-complete"))
		if !result.packageStatus(1, hostileImport) || receiptErr != nil ||
			!strings.Contains(result.output, "fixture finished after SIGTERM\n") ||
			(routed && !strings.Contains(result.output, "store-runner: FAIL interrupted by terminated; 0 results missing")) {
			result.log(t, "signal result")
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

func TestExecKillsIgnoringWorkerAtHalfDelay(t *testing.T) {
	const fatal = "go test -exec did not kill the TERM-ignoring worker between half and all of the fixture delay"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "ignore")
		run := startHostile(t, f, routed, fatal, "-timeout="+waitFixtureTimeout.String())
		ids := processReceipt(t, coord, run, routed, fatal)
		ids.cleanupWorker(t)
		var elapsed time.Duration
		if !routed {
			signalRecorded(t, ids.worker, syscall.SIGTERM, fatal)
			time.Sleep(waitFixtureDelay / 8)
			if workerDead(ids.worker) {
				t.Fatal(fatal)
			}
			signalRecorded(t, ids.worker, syscall.SIGKILL, fatal)
		} else {
			started := time.Now()
			signalRecorded(t, ids.runner, syscall.SIGTERM, fatal)
			awaitHostile(t, waitFixtureDelay, func() bool { return workerDead(ids.worker) }, fatal)
			elapsed = time.Since(started)
		}
		result := run.result(t, fatal)
		if !result.packageStatus(1, hostileImport) {
			result.log(t, "kill result")
			t.Fatal(fatal)
		}
		if routed && (elapsed < waitFixtureDelay/2 || elapsed >= waitFixtureDelay) {
			t.Logf("worker died after %s with fixture delay %s", elapsed, waitFixtureDelay)
			result.log(t, "kill result")
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

var timeoutTraceTail = regexp.MustCompile(`(?m)^created by .*\.startTimeoutTraceTail in goroutine [0-9]+\n\t[^\n]*waits_test\.go:[0-9]+[^\n]*\n`)

func TestExecKeepsCompleteTimeoutTrace(t *testing.T) {
	const fatal = "go test -exec truncated the timeout traceback or lost the timed-out test failure"
	const timeout = time.Second
	const converterHold = 2 * timeout
	f, _ := newHostileFixture(t, "timeout-trace")
	flags := []string{"-timeout=" + timeout.String()}
	plain := f.goTest(false, hostilePkg, flags...)
	// Backpressure keeps a genuine alarm traceback in flight past the old watchdog.
	// The shim delays reading, then hands the complete stream to the real converter.
	f.env = append(f.env, "STORE_FIXTURE_REAL_CONVERTER="+fixtureConverterPath(t, fatal),
		"STORE_FIXTURE_CONVERTER_HOLD="+strconv.Itoa(int(converterHold/time.Second)))
	setConverter(t, f, `#!/bin/sh
/bin/sleep "$STORE_FIXTURE_CONVERTER_HOLD"
exec "$STORE_FIXTURE_REAL_CONVERTER" "$@"
`, fatal)
	routed := f.goTest(true, hostilePkg, flags...)
	for _, arm := range []fixtureResult{plain, routed} {
		tail := timeoutTraceTail.FindStringIndex(arm.output)
		if !arm.packageStatus(1, hostileImport) || !strings.Contains(arm.output, "panic: test timed out after ") ||
			tail == nil || strings.Contains(arm.output[tail[1]:], "goroutine ") || strings.Contains(arm.output, "worker exceeded deadline") {
			plain.log(t, "plain")
			routed.log(t, "routed")
			t.Logf("final trace frame present: %t, watchdog failure present: %t", tail != nil,
				strings.Contains(arm.output, "worker exceeded deadline"))
			t.Fatal(fatal)
		}
	}
	if !strings.Contains(routed.output, "store-runner: FAIL missing result: TestFixture (started, no result; worker exited 2)") {
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}
