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

func TestExecReplaysFailedWorkerInterruptedDuringConverterDrain(t *testing.T) {
	const fatal = "signal during converter drain lost the failed test's name or source-located message before the interruption"
	f, coord := newHostileFixture(t, "f6-failed-converter-drain")
	checkF6PlainFailure(t, f, coord, fatal)
	installOutputProxy(t, f, "converter-drain", fatal)
	f.execOptions = []string{"-route", f.route, "-converter", f.execPrefix[0]}
	f.env = append(f.env, "STORE_FIXTURE_REAL_CONVERTER="+fixtureConverterPath(t, fatal))
	status := f.recordRunnerStatus(t)
	run := startHostile(t, f, true, fatal, f2TimeoutFlag)
	ids := processReceipt(t, coord, run, true, fatal)
	fixturePIDs{worker: ids.runner}.cleanupWorker(t)
	ids.cleanupWorker(t)

	// EOF on converter stdin requires the runner to have reaped the worker
	// and reached conversion, with replay still behind the converter gate.
	marker := filepath.Join(coord, "converter-input-ended")
	awaitHostile(t, 2*f2Delay, func() bool {
		_, err := os.Stat(marker)
		return err == nil
	}, fatal)
	converter, err := strconv.Atoi(string(readProcessFile(t, marker, fatal)))
	if err != nil || converter <= 1 || converter == ids.worker || converter == ids.runner || !workerDead(ids.worker) {
		t.Fatal(fatal)
	}
	fixturePIDs{worker: converter}.cleanupWorker(t)

	interruptF6Replay(t, coord, ids.runner, fatal)
	checkF6WorkerFailure(t, run.result(t, fatal), true, fatal)
	if strings.TrimSpace(string(readProcessFile(t, status, fatal))) != "1" || !workerDead(converter) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecReplaysFailedWorkerInterruptedDuringSlowReplay(t *testing.T) {
	const fatal = "signal during slow replay lost the failed test's name or source-located message before the interruption"
	f, coord := newHostileFixture(t, "f6-failed-replay")
	checkF6PlainFailure(t, f, coord, fatal)
	installOutputProxy(t, f, "failed-replay", fatal)
	run := startHostile(t, f, true, fatal, f2TimeoutFlag)
	ids := processReceipt(t, coord, run, true, fatal)
	fixturePIDs{worker: ids.runner}.cleanupWorker(t)
	ids.cleanupWorker(t)
	awaitFixtureEvidence(t, coord, "failed-replay-started", "ready", fatal)
	if !workerDead(ids.worker) {
		t.Fatal(fatal)
	}

	interruptF6Replay(t, coord, ids.runner, fatal)
	checkF6WorkerFailure(t, run.result(t, fatal), true, fatal)
	if string(readProcessFile(t, filepath.Join(coord, "proxy-status"), fatal)) != "1" {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func checkF6PlainFailure(t *testing.T, f *processFixture, coord, fatal string) {
	t.Helper()
	checkF6WorkerFailure(t, f.goTest(false, hostilePkg, f2TimeoutFlag), false, fatal)
	if err := os.Remove(filepath.Join(coord, "ready")); err != nil {
		t.Fatal(fatal)
	}
}

func interruptF6Replay(t *testing.T, coord string, runner int, fatal string) {
	t.Helper()
	signalRecorded(t, runner, syscall.SIGTERM, fatal)
	// Keep the gate in place briefly after sending the signal. The converter
	// or the reader then resumes with most of the delay still available.
	time.Sleep(f2Delay / 20)
	if err := os.WriteFile(filepath.Join(coord, "release-failed-replay"), nil, 0600); err != nil {
		t.Fatal(fatal)
	}
}

var f6WorkerFailureLocation = regexp.MustCompile(`(?m)^ +f6_failure_replay_test\.go:[0-9]+: fixture failed before runner was signaled$`)

func checkF6WorkerFailure(t *testing.T, result fixtureResult, routed bool, fatal string) {
	t.Helper()
	const frame = "--- FAIL: TestFixture "
	name := strings.Index(result.output, frame)
	message := f6WorkerFailureLocation.FindStringIndex(result.output)
	diagnostic := strings.Index(result.output, "store-runner: FAIL interrupted by terminated; 0 results missing")
	if !result.packageStatus(1, hostileImport) || name < 0 || message == nil ||
		(routed && (diagnostic < name+len(frame) || diagnostic < message[1])) {
		result.log(t, "failed replay")
		t.Logf("failure frame at %d, source location at %v, interruption at %d", name, message, diagnostic)
		t.Fatal(fatal)
	}
}
