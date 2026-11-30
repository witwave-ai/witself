//go:build !windows

package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	f2Delay       = 5 * time.Second
	f2TimeoutFlag = "-timeout=40s"
	f2HolderTail  = "fixture pipe holder's last line"
)

func installOutputProxy(t *testing.T, f *processFixture, mode, fatal string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "output-proxy")
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, fixtureGo(), "build", "-buildvcs=false", "-o", path,
		filepath.Join("testdata", "outputproxy", "main.go"))
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local")
	if err := cmd.Run(); err != nil {
		t.Fatal(fatal)
	}
	f.execPrefix = []string{path}
	f.env = append(f.env, "STORE_FIXTURE_PROXY_MODE="+mode, "STORE_FIXTURE_PROXY_DELAY="+f2Delay.String())
}

func TestExecSlowJSONConsumerPreservesEveryByte(t *testing.T) {
	const fatal = "slow JSON consumer lost worker bytes or changed a passing package result"
	checkSlowOutputProxy(t, "f2-slow-forward", fatal, "-json")
}

func TestExecSlowNonverboseConsumerPreservesEveryByte(t *testing.T) {
	const fatal = "slow non-verbose consumer lost retained package bytes or changed a passing package result"
	checkSlowOutputProxy(t, "f2-slow-render", fatal)
}

func checkSlowOutputProxy(t *testing.T, scenario, fatal string, format ...string) {
	t.Helper()
	f, coord := newHostileFixture(t, scenario)
	flags := append([]string{f2TimeoutFlag}, format...)
	plain := f.goTest(false, hostilePkg, flags...)
	installOutputProxy(t, f, "slow", fatal)
	routed := f.goTest(true, hostilePkg, flags...)
	const kib = 80
	line := strings.Repeat("o", 1023)
	copied := readProcessFile(t, filepath.Join(coord, "proxy-copy"), fatal)
	if !plain.packageStatus(0, hostileImport) || !routed.packageStatus(0, hostileImport) ||
		strings.Count(string(copied), line+"\n") != kib {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	// cmd/go suppresses passing output in non-verbose mode. The proxy's copy
	// above tests the retained bytes before cmd/go applies that rule.
	if len(format) != 0 {
		for _, result := range []fixtureResult{plain, routed} {
			if strings.Count(result.output, line+`\n"`) != kib {
				t.Fatal(fatal)
			}
		}
	}
	f.checkScratch(t, fatal)
}

func TestExecSilentInheritedPipeTimesOutAfterExit(t *testing.T) {
	const fatal = "silent inherited output pipe did not fail around one delay after the test binary exited"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f2-silent-pipe")
		f.env = append(f.env, "STORE_FIXTURE_HOLD="+(3*f2Delay/2).String())
		started := startHostile(t, f, routed, fatal, "-json", f2TimeoutFlag)
		trackFixturePipeHolder(t, coord, fatal)
		awaitFixtureEvidence(t, coord, "pipe-owner-exited", "closed", fatal)
		exited := time.Now()
		result := started.result(t, fatal)
		elapsed := time.Since(exited)
		if !result.packageStatus(1, hostileImport) || result.hasOutput(f2HolderTail) ||
			elapsed < 3*f2Delay/4 || elapsed > 3*f2Delay/2 {
			result.log(t, "pipe timeout")
			t.Logf("time since test binary closed its exit pipe: %s", elapsed)
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

func TestExecInheritedPipeIsTimedFromExitNotFromLastByte(t *testing.T) {
	const fatal = "a trickling inherited output pipe did not fail one delay after the test binary exited, as plain go test does"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f2-trickle-pipe")
		f.env = append(f.env, "STORE_FIXTURE_HOLD="+(2*f2Delay/5).String())
		started := startHostile(t, f, routed, fatal, "-json", f2TimeoutFlag)
		trackFixturePipeHolder(t, coord, fatal)
		result := started.result(t, fatal)
		// cmd/go's WaitDelay is measured from process exit and a later byte
		// does not renew it. The holder writes for longer than one delay.
		if !result.packageStatus(1, hostileImport) || result.hasOutput(f2HolderTail) {
			result.log(t, "trickled output")
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

func TestExecUnlimitedInheritedPipeKeepsLastLine(t *testing.T) {
	const fatal = "timeout zero dropped the final line from an inherited output pipe"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f2-silent-pipe")
		f.env = append(f.env, "STORE_FIXTURE_HOLD="+(f2Delay/2).String())
		started := startHostile(t, f, routed, fatal, "-json", "-timeout=0")
		trackFixturePipeHolder(t, coord, fatal)
		result := started.result(t, fatal)
		if !result.packageStatus(0, hostileImport) || !result.hasOutput(f2HolderTail) {
			result.log(t, "unlimited pipe")
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

func TestExecZeroTimeoutHasNoSilenceDeadline(t *testing.T) {
	const fatal = "timeout zero used the shutdown bound as an output silence deadline"
	run := routedRun{runControl: &runControl{delay: time.Minute}}
	if run.captureSilence() != 0 {
		t.Fatal(fatal)
	}
}

func trackFixturePipeHolder(t *testing.T, coord, fatal string) int {
	t.Helper()
	var pid int
	awaitHostile(t, 8*f2Delay, func() bool {
		data, err := os.ReadFile(filepath.Join(coord, "pipe-holder"))
		if err != nil {
			return false
		}
		pid, err = strconv.Atoi(string(data))
		if err != nil || pid <= 1 {
			t.Fatal(fatal)
		}
		return true
	}, fatal)
	fixturePIDs{worker: pid}.cleanupWorker(t)
	return pid
}

func awaitFixtureEvidence(t *testing.T, coord, name, want, fatal string) {
	t.Helper()
	awaitHostile(t, f2Delay/2, func() bool {
		data, err := os.ReadFile(filepath.Join(coord, name))
		return err == nil && string(data) == want
	}, fatal)
}

func TestExecSignalEndsBlockedConsumerWithinDelay(t *testing.T) {
	const fatal = "SIGTERM did not end the runner and worker within the delay with nobody reading output"
	plain, _ := newHostileFixture(t, "f2-fail-output")
	if !plain.goTest(false, hostilePkg, f2TimeoutFlag).packageStatus(1, hostileImport) {
		t.Fatal(fatal)
	}
	f, coord := newHostileFixture(t, "f2-fail-output")
	installOutputProxy(t, f, "blocked", fatal)
	started := startHostile(t, f, true, fatal, "-json", f2TimeoutFlag)
	ids := processReceipt(t, coord, started, true, fatal)
	ids.cleanupWorker(t)
	fixturePIDs{worker: ids.runner}.cleanupWorker(t)
	when := time.Now()
	signalRecorded(t, ids.runner, syscall.SIGTERM, fatal)
	awaitHostile(t, f2Delay, func() bool { return workerDead(ids.runner) && workerDead(ids.worker) }, fatal)
	if time.Since(when) >= f2Delay || !started.result(t, fatal).packageStatus(1, hostileImport) ||
		string(readProcessFile(t, filepath.Join(coord, "proxy-status"), fatal)) != "1" {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecRelaysINTAndThenTERM(t *testing.T) {
	const fatal = "the second signal was not relayed to the worker before the kill deadline"
	for _, routed := range []bool{false, true} {
		f, coord := newHostileFixture(t, "f2-double-signal")
		started := startHostile(t, f, routed, fatal, f2TimeoutFlag)
		ids := processReceipt(t, coord, started, routed, fatal)
		ids.cleanupWorker(t)
		pid := ids.worker
		if routed {
			pid = ids.runner
		}
		signalRecorded(t, pid, syscall.SIGINT, fatal)
		awaitFixtureEvidence(t, coord, "signal-0", syscall.SIGINT.String(), fatal)
		signalRecorded(t, pid, syscall.SIGTERM, fatal)
		awaitFixtureEvidence(t, coord, "signal-1", syscall.SIGTERM.String(), fatal)
		result := started.result(t, fatal)
		if !result.packageStatus(1, hostileImport) || strings.Contains(result.output, "worker ended by killed") {
			result.log(t, "INT then TERM")
			t.Fatal(fatal)
		}
		if routed {
			ledger := readProcessFile(t, f.ledger, fatal)
			if !strings.Contains(string(ledger), " exit=1 names=TestFixture\n") {
				t.Fatal(fatal)
			}
		}
		f.checkScratch(t, fatal)
	}
}

func TestExecClosedJSONConsumerCleansScratch(t *testing.T) {
	const fatal = "closed JSON consumer left a child or scratch directory behind"
	checkClosedOutputProxy(t, fatal, "-json")
}

func TestExecClosedNonverboseConsumerCleansScratch(t *testing.T) {
	const fatal = "closed non-verbose consumer left a child or scratch directory behind"
	checkClosedOutputProxy(t, fatal)
}

func checkClosedOutputProxy(t *testing.T, fatal string, format ...string) {
	t.Helper()
	plain, _ := newHostileFixture(t, "f2-close-output")
	flags := append([]string{f2TimeoutFlag}, format...)
	if !plain.goTest(false, hostilePkg, flags...).packageStatus(1, hostileImport) {
		t.Fatal(fatal)
	}
	f, coord := newHostileFixture(t, "f2-close-output")
	installOutputProxy(t, f, "close", fatal)
	if len(format) != 0 {
		// The plain and non-verbose fixtures already fail on their own.
		// Keep the JSON worker alive until the runner relays EPIPE shutdown.
		f.env = append(f.env, "STORE_FIXTURE_WAIT_FOR_READER=1")
	}
	started := startHostile(t, f, true, fatal, flags...)
	ids := processReceipt(t, coord, started, true, fatal)
	ids.cleanupWorker(t)
	fixturePIDs{worker: ids.runner}.cleanupWorker(t)
	awaitHostile(t, f2Delay, func() bool { return workerDead(ids.worker) && workerDead(ids.runner) }, fatal)
	result := started.result(t, fatal)
	if !result.packageStatus(1, hostileImport) || !workerDead(ids.worker) ||
		len(readProcessFile(t, filepath.Join(coord, "first-line"), fatal)) == 0 ||
		string(readProcessFile(t, filepath.Join(coord, "proxy-status"), fatal)) != "1" {
		result.log(t, "closed consumer")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecParentDeathKillsList(t *testing.T) {
	const fatal = "SIGKILL of the runner left a list test binary alive"
	checkPreflightParentDeath(t, "list", fatal)
}

func TestExecParentDeathKillsDenominator(t *testing.T) {
	const fatal = "SIGKILL of the runner left a denominator test binary alive"
	checkPreflightParentDeath(t, "denominator", fatal,
		"-covermode=atomic", "-coverprofile="+filepath.Join(t.TempDir(), "fixture.cover"))
}

func checkPreflightParentDeath(t *testing.T, phase, fatal string, extra ...string) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("NOT RUN Linux provides the parent-death signal")
	}
	f, coord := newHostileFixture(t, "f2-"+phase+"-parent-death")
	flags := append([]string{f2TimeoutFlag}, extra...)
	if !f.goTest(false, hostilePkg, flags...).packageStatus(0, hostileImport) {
		t.Fatal(fatal)
	}
	started := startHostile(t, f, true, fatal, flags...)
	ids := processReceipt(t, coord, started, true, fatal)
	ids.cleanupWorker(t)
	signalRecorded(t, ids.runner, syscall.SIGKILL, fatal)
	awaitHostile(t, f2Delay/2, func() bool { return workerDead(ids.worker) }, fatal)
	if !started.result(t, fatal).packageStatus(1, hostileImport) {
		t.Fatal(fatal)
	}
	if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
		t.Fatal(fatal)
	}
}

func TestExecSIGKILLWorkerStatusInLedger(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("NOT RUN the exact SIGKILL worker ledger row is required on Linux")
	}
	const fatal = "worker SIGKILL did not publish exit 137 in the ledger"
	f, _ := newHostileFixture(t, "die")
	f.pairPackage(t, hostilePkg, hostileImport, 1, 1, fatal, f2TimeoutFlag)
	ledger := readProcessFile(t, f.ledger, fatal)
	if !strings.Contains(string(ledger), " exit=137 names=TestFixture\n") {
		t.Fatal(fatal)
	}
}
