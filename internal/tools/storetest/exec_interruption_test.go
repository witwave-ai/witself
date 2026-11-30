//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const f5PackageFailure = "FAIL\t" + hostileImport + "\t"

func TestExecQUITShowsWorkerTraceBeforeInterruption(t *testing.T) {
	const fatal = "SIGQUIT lost the sleeping test's stack or put the interruption before its package failure"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f5-quit")
		result := interruptF5Fixture(t, f, coord, routed, syscall.SIGQUIT, fatal)
		quit := strings.Index(result.output, "SIGQUIT: quit")
		frame := strings.Index(result.output, "f5SleepForQUIT(")
		failed := strings.Index(result.output, f5PackageFailure)
		diagnostic := strings.Index(result.output, "store-runner: FAIL interrupted by quit")
		if !result.packageStatus(1, hostileImport) || quit < 0 || frame < quit || failed < frame ||
			(routed && diagnostic < failed) {
			result.log(t, "SIGQUIT")
			t.Fatal(fatal)
		}
	}
}

func TestExecTERMShowsWorkerFailureBeforeInterruption(t *testing.T) {
	const fatal = "SIGTERM lost the worker's source-located failure or rendered it after the interruption"
	location := regexp.MustCompile(`(?m)^ +direct_signal_test\.go:[0-9]+: fixture failed after SIGTERM$`)
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f5-term")
		result := interruptF5Fixture(t, f, coord, routed, syscall.SIGTERM, fatal)
		failure := location.FindStringIndex(result.output)
		diagnostic := strings.Index(result.output, "store-runner: FAIL interrupted by terminated")
		if !result.packageStatus(1, hostileImport) || failure == nil || (routed && diagnostic < failure[1]) {
			result.log(t, "SIGTERM")
			t.Fatal(fatal)
		}
	}
}

func interruptF5Fixture(t *testing.T, f *processFixture, coord string, routed bool, sig syscall.Signal, fatal string) fixtureResult {
	t.Helper()
	run := startHostile(t, f, routed, fatal, f2TimeoutFlag)
	ids := processReceipt(t, coord, run, routed, fatal)
	ids.cleanupWorker(t)
	pid := ids.worker
	if routed {
		pid = ids.runner
	}
	signalRecorded(t, pid, sig, fatal)
	result := run.result(t, fatal)
	f.checkScratch(t, fatal)
	return result
}

func TestExecKilledWorkerClosesConverterInput(t *testing.T) {
	const fatal = "the converter did not receive EOF and exit after the TERM-ignoring worker was killed"
	const converter = `#!/bin/sh
printf '%s' "$$" >"$STORE_FIXTURE_COORD/f5-converter-pid"
while IFS= read -r line; do :; done
printf '%s' eof >"$STORE_FIXTURE_COORD/f5-converter-eof"
`
	coord := checkF5ConverterShutdown(t, converter, fatal)
	if string(readProcessFile(t, filepath.Join(coord, "f5-converter-eof"), fatal)) != "eof" {
		t.Fatal(fatal)
	}
}

func TestExecKillsConverterStuckAfterWorker(t *testing.T) {
	const fatal = "the converter that ignored EOF survived the interrupted run's shutdown budget"
	const converter = `#!/bin/sh
printf '%s' "$$" >"$STORE_FIXTURE_COORD/f5-converter-pid"
exec /bin/sleep "$STORE_FIXTURE_WINDOW_SECONDS"
`
	checkF5ConverterShutdown(t, converter, fatal)
}

func checkF5ConverterShutdown(t *testing.T, converter, fatal string) string {
	t.Helper()
	f, coord := newHostileFixture(t, "ignore")
	checkPlainWorkerKill(t, f, coord, fatal, f2TimeoutFlag)
	f.env = append(f.env, "STORE_FIXTURE_WINDOW_SECONDS="+strconv.FormatFloat((2*f2Delay).Seconds(), 'f', -1, 64))
	setConverter(t, f, converter, fatal)
	run := startHostile(t, f, true, fatal, f2TimeoutFlag)
	ids := processReceipt(t, coord, run, true, fatal)
	ids.cleanupWorker(t)
	var converterPID int
	awaitHostile(t, f2Delay/2, func() bool {
		data, err := os.ReadFile(filepath.Join(coord, "f5-converter-pid"))
		if err != nil {
			return false
		}
		converterPID, err = strconv.Atoi(string(data))
		return err == nil && converterPID > 1 && converterPID != ids.worker && converterPID != ids.runner
	}, fatal)
	fixturePIDs{worker: converterPID}.cleanupWorker(t)
	when := time.Now()
	signalRecorded(t, ids.runner, syscall.SIGTERM, fatal)
	result := run.result(t, fatal)
	if time.Since(when) >= f2Delay || !result.packageStatus(1, hostileImport) ||
		!workerDead(ids.worker) || !workerDead(converterPID) {
		result.log(t, "converter shutdown")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
	return coord
}

func TestExecRelaysTERMInListing(t *testing.T) {
	const fatal = "SIGTERM did not reach the listing test process as under plain go test -list"
	checkF5PreflightTERM(t, "f5-list-term", fatal, []string{"-list=.*"}, nil)
}

func TestExecRelaysTERMInDenominator(t *testing.T) {
	const fatal = "SIGTERM did not reach the denominator test process as under plain go test -run=^$"
	coverage := []string{"-covermode=atomic", "-coverprofile=" + filepath.Join(t.TempDir(), "fixture.out")}
	plain := append([]string{"-run=^$"}, coverage...)
	checkF5PreflightTERM(t, "f5-denominator-term", fatal, plain, coverage)
}

func checkF5PreflightTERM(t *testing.T, scenario, fatal string, plain, routedFlags []string) {
	t.Helper()
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, scenario)
		flags := plain
		if routed {
			flags = routedFlags
		}
		run := startHostile(t, f, routed, fatal, append([]string{f2TimeoutFlag}, flags...)...)
		ids := processReceipt(t, coord, run, routed, fatal)
		ids.cleanupWorker(t)
		pid := ids.worker
		if routed {
			pid = ids.runner
		}
		signalRecorded(t, pid, syscall.SIGTERM, fatal)
		awaitFixtureEvidence(t, coord, "preflight-term", "TERM", fatal)
		if !run.result(t, fatal).packageStatus(1, hostileImport) {
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}
