//go:build !windows

package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	hostilePkg    = "./internal/hostile"
	hostileImport = "example.com/storefixture/internal/hostile"
	hostileWindow = 10 * time.Second
)

func newHostileFixture(t *testing.T, scenario string) (*processFixture, string) {
	t.Helper()
	f := newProcessFixture(t)
	f.route = hostileImport
	coord := t.TempDir()
	f.env = append(f.env,
		"STORE_FIXTURE_SCENARIO="+scenario,
		"STORE_FIXTURE_COORD="+coord,
		"STORE_FIXTURE_WINDOW="+hostileWindow.String(),
	)
	return f, coord
}

func TestProcessRefusesUnconvertedWorkerFrame(t *testing.T) {
	const fatal = "a real unconverted frame did not fail with its fixed observation"
	f, _ := newHostileFixture(t, "unconverted")
	plain := f.goTest(false, hostilePkg)
	routed := f.goTest(true, hostilePkg)
	if !plain.packageStatus(0, hostileImport) || !routed.packageStatus(1, hostileImport) ||
		!strings.Contains(routed.output, "store-runner: FAIL events: unconverted frame at event ") {
		t.Fatal(fatal)
	}
	for line := range strings.SplitSeq(routed.output, "\n") {
		if strings.HasPrefix(line, "store-runner:") && strings.Contains(line, "fixture-subtest-name-") {
			t.Fatal(fatal)
		}
	}
	f.checkScratch(t, fatal)
}

func TestProcessPreservesWorkerTailAfterPASS(t *testing.T) {
	const fatal = "worker output after PASS was lost or delivered after the package result"
	f, _ := newHostileFixture(t, "tail")
	for _, routed := range []bool{false, true} {
		r := f.goTest(routed, hostilePkg, "-json")
		workerPass := strings.Index(r.output, `"Output":"PASS\n"`)
		tail := strings.Index(r.output, `"Output":"fixture output after PASS\n"`)
		packagePass := strings.LastIndex(r.output, `"Action":"pass"`)
		if r.status != 0 || workerPass < 0 || tail <= workerPass || packagePass <= tail {
			t.Fatal(fatal)
		}
	}
	f.checkScratch(t, fatal)
}

func TestProcessRefusesOutputAfterConverterResult(t *testing.T) {
	const fatal = "converter output after the terminal event escaped accounting"
	f, _ := newHostileFixture(t, "")
	plain := f.goTest(false, hostilePkg)
	if !plain.packageStatus(0, hostileImport) {
		t.Fatal(fatal)
	}
	const afterResult = `#!/bin/sh
/bin/cat >/dev/null
printf '%s\n' \
'{"Package":"example.com/storefixture/internal/hostile","Action":"start"}' \
'{"Package":"example.com/storefixture/internal/hostile","Action":"run","Test":"TestFixture"}' \
'{"Package":"example.com/storefixture/internal/hostile","Action":"pass","Test":"TestFixture"}' \
'{"Package":"example.com/storefixture/internal/hostile","Action":"pass"}' \
'{"Package":"example.com/storefixture/internal/hostile","Action":"output","Output":"fixture after result\n"}'
`
	setConverter(t, f, afterResult, fatal)
	routed := f.goTest(true, hostilePkg)
	if !routed.packageStatus(1, hostileImport) || !strings.Contains(routed.output, "store-runner: FAIL events: event after package result\n") {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestProcessReportsWorkerDeathBySignal(t *testing.T) {
	const fatal = "worker signal death lost the signal or the running-test observation"
	f, _ := newHostileFixture(t, "die")
	plain := f.goTest(false, hostilePkg)
	routed := f.goTest(true, hostilePkg)
	if !plain.packageStatus(1, hostileImport) || !routed.packageStatus(1, hostileImport) ||
		!strings.Contains(routed.output, "store-runner: FAIL worker ended by killed\n") {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestProcessReportsMissingConverter(t *testing.T) {
	const fatal = "the missing converter did not fail with a fixed resolution observation"
	f, _ := newHostileFixture(t, "")
	plain := f.goTest(false, hostilePkg)
	setConverter(t, f, "", fatal)
	routed := f.goTest(true, hostilePkg)
	if !plain.packageStatus(0, hostileImport) || !routed.packageStatus(1, hostileImport) ||
		!strings.Contains(routed.output, "store-runner: FAIL converter: cannot resolve test2json\n") {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestProcessReportsResolvedConverterCannotStart(t *testing.T) {
	const fatal = "an executable converter with a missing interpreter lost the fixed start observation"
	f, _ := newHostileFixture(t, "")
	plain := f.goTest(false, hostilePkg)
	setConverter(t, f, "#!/storetest-fixture-missing-interpreter/test2json\n", fatal)
	routed := f.goTest(true, hostilePkg)
	if !plain.packageStatus(0, hostileImport) || !routed.packageStatus(1, hostileImport) ||
		!strings.Contains(routed.output, "store-runner: FAIL converter: cannot start\n") {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestProcessReportsConverterExit(t *testing.T) {
	const fatal = "a nonzero converter exit did not fail with the converter's status"
	f, _ := newHostileFixture(t, "")
	plain := f.goTest(false, hostilePkg)
	setConverter(t, f, "#!/bin/sh\n/bin/cat >/dev/null\nexit 23\n", fatal)
	routed := f.goTest(true, hostilePkg)
	if !plain.packageStatus(0, hostileImport) || !routed.packageStatus(1, hostileImport) ||
		!strings.Contains(routed.output, "store-runner: FAIL converter: exited 23\n") {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func setConverter(t *testing.T, f *processFixture, shim, fatal string) {
	t.Helper()
	converterDir := t.TempDir()
	f.env = append(f.env, "STORE_FIXTURE_CONVERTER_DIR="+converterDir)
	if shim != "" {
		converter := filepath.Join(converterDir, "test2json")
		f.env = append(f.env, "STORE_FIXTURE_CONVERTER="+converter)
		const resolver = `#!/bin/sh
if [ "$#:$1:$2:$3" != "3:tool:-n:test2json" ]; then exit 3; fi
printf '%s\n' "$STORE_FIXTURE_CONVERTER"
`
		if os.WriteFile(converter, []byte(shim), 0700) != nil ||
			os.WriteFile(filepath.Join(converterDir, "go"), []byte(resolver), 0700) != nil {
			t.Fatal(fatal)
		}
	}
	// cmd/go prepends GOROOT/bin, so change PATH only inside the -exec wrapper.
	f.execPrefix = []string{hostileScript(t, `#!/bin/sh
PATH=$STORE_FIXTURE_CONVERTER_DIR exec "$@"
`, fatal)}
}

func fixtureConverterPath(t *testing.T, fatal string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, fixtureGo(), "tool", "-n", "test2json")
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local")
	output, err := cmd.Output()
	if err != nil || !filepath.IsAbs(strings.TrimSpace(string(output))) {
		t.Fatal(fatal)
	}
	return strings.TrimSpace(string(output))
}

func TestProcessReportsMissingLedgerDirectory(t *testing.T) {
	const fatal = "an impossible ledger publication did not fail with its fixed text"
	f, _ := newHostileFixture(t, "")
	f.ledger = filepath.Join(t.TempDir(), "missing", "ledger")
	plain := f.goTest(false, hostilePkg)
	routed := f.goTest(true, hostilePkg)
	if !plain.packageStatus(0, hostileImport) || !routed.packageStatus(1, hostileImport) ||
		!strings.Contains(routed.output, "store-runner: FAIL ledger: cannot publish file\n") ||
		strings.Contains(routed.output, f.ledger) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestProcessRejectsUnusableCoverageDirectory(t *testing.T) {
	const fatal = "a worker with an unusable coverage directory published an accepted profile"
	f, _ := newHostileFixture(t, "unusable-coverdir")
	plain := f.goTest(false, hostilePkg, "-covermode=atomic", "-coverprofile="+filepath.Join(t.TempDir(), "plain.out"))
	profile := filepath.Join(t.TempDir(), "routed.out")
	routed := f.goTest(true, hostilePkg, "-covermode=atomic", "-coverprofile="+profile)
	cover, coverErr := os.ReadFile(profile)
	if !plain.packageStatus(1, hostileImport) || !routed.packageStatus(1, hostileImport) ||
		strings.Contains(plain.output, "fixture did not obstruct coverage directory") ||
		strings.Contains(routed.output, "fixture did not obstruct coverage directory") ||
		(coverErr == nil && bytes.Contains(cover, []byte(".go:"))) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestProcessCleansScratchWithSpaces(t *testing.T) {
	const fatal = "a scratch directory containing spaces broke coverage or cleanup"
	f, _ := newHostileFixture(t, "")
	f.tmp = filepath.Join(t.TempDir(), "scratch with spaces")
	if os.Mkdir(f.tmp, 0700) != nil {
		t.Fatal(fatal)
	}
	for _, routed := range []bool{false, true} {
		result := f.goTest(routed, hostilePkg, "-covermode=atomic", "-coverprofile="+filepath.Join(t.TempDir(), "cover.out"))
		if !result.packageStatus(0, hostileImport) {
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

func TestProcessPassthroughPreservesIdentity(t *testing.T) {
	const fatal = "a package sharing the route prefix did not preserve pid, argv, cwd, PWD, GOCOVERDIR or exit 3"
	f, coord := newHostileFixture(t, "")
	profile := "-coverprofile=" + filepath.Join(t.TempDir(), "passthrough.out")
	const pkg = "./internal/hostileextra"
	const importPath = hostileImport + "extra"
	plain := f.goTest(false, pkg, "-covermode=atomic", profile)
	if !plain.packageStatus(1, importPath) {
		t.Fatal(fatal)
	}
	if os.Remove(filepath.Join(coord, "identity-after")) != nil {
		t.Fatal(fatal)
	}
	preexec := hostileScript(t, `#!/bin/sh
runner=$1
shift
routeflag=$1
shift
routevalue=$1
shift
{ printf '%s\n' "$$"; pwd -P; printf '%s\n' "$PWD" "$GOCOVERDIR" "$@"; } >"$STORE_FIXTURE_COORD/identity-before"
exec "$runner" "$routeflag" "$routevalue" "$@"
`, fatal)
	f.env = append(f.env, "STORE_FIXTURE_PREEXEC="+preexec)
	f.execPrefix = []string{hostileScript(t, `#!/bin/sh
"$STORE_FIXTURE_PREEXEC" "$@"
result=$?
printf '%s\n' "$result" >"$STORE_FIXTURE_COORD/status"
exit "$result"
`, fatal)}
	routed := f.goTest(true, pkg, "-covermode=atomic", profile)
	before, e1 := os.ReadFile(filepath.Join(coord, "identity-before"))
	after, e2 := os.ReadFile(filepath.Join(coord, "identity-after"))
	status, e3 := os.ReadFile(filepath.Join(coord, "status"))
	_, ledgerErr := os.Stat(f.ledger)
	fields := strings.Split(string(before), "\n")
	if !routed.packageStatus(1, importPath) || e1 != nil || e2 != nil || e3 != nil ||
		!bytes.Equal(before, after) || string(status) != "3\n" || len(fields) < 5 || fields[3] == "" ||
		!os.IsNotExist(ledgerErr) || strings.Contains(routed.output, "store-runner:") {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func hostileScript(t *testing.T, body, fatal string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "fixture-wrapper")
	if os.WriteFile(file, []byte(body), 0700) != nil {
		t.Fatal(fatal)
	}
	return file
}

type runningFixture struct {
	cmd    *exec.Cmd
	output bytes.Buffer
	done   chan error
}

func startHostile(t *testing.T, f *processFixture, routed bool, fatal string, flags ...string) *runningFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*hostileWindow)
	t.Cleanup(cancel)
	cmd := f.command(ctx, routed, hostilePkg, flags...)
	cmd.WaitDelay = hostileWindow / 2
	r := &runningFixture{cmd: cmd, done: make(chan error, 1)}
	cmd.Stdout, cmd.Stderr = &r.output, &r.output
	if cmd.Start() != nil {
		t.Fatal(fatal)
	}
	go func() { r.done <- cmd.Wait(); close(r.done) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(hostileWindow):
			t.Error(fatal)
		}
	})
	return r
}

func (r *runningFixture) result(t *testing.T, fatal string) fixtureResult {
	t.Helper()
	select {
	case err := <-r.done:
		status := 0
		if err != nil {
			if exit, ok := err.(*exec.ExitError); ok {
				status = exit.ExitCode()
			} else {
				t.Fatal(fatal)
			}
		}
		return fixtureResult{output: r.output.String(), status: status}
	case <-time.After(hostileWindow):
		t.Fatal(fatal)
		return fixtureResult{}
	}
}

func awaitHostile(t *testing.T, window time.Duration, condition func() bool, fatal string) {
	t.Helper()
	if !waitForHostile(window, condition) {
		t.Fatal(fatal)
	}
}

func waitForHostile(window time.Duration, condition func() bool) bool {
	deadline := time.NewTimer(window)
	defer deadline.Stop()
	ticker := time.NewTicker(hostileWindow / 500)
	defer ticker.Stop()
	for !condition() {
		select {
		case <-deadline.C:
			return false
		case <-ticker.C:
		}
	}
	return true
}

type fixturePIDs struct{ worker, runner int }

func processReceipt(t *testing.T, coord string, r *runningFixture, routed bool, fatal string) fixturePIDs {
	t.Helper()
	var ids fixturePIDs
	awaitHostile(t, 4*hostileWindow, func() bool {
		data, err := os.ReadFile(filepath.Join(coord, "ready"))
		if err != nil {
			return false
		}
		count, err := fmt.Sscan(string(data), &ids.worker, &ids.runner)
		if err != nil || count != 2 || ids.worker <= 1 || ids.runner <= 1 || ids.worker == ids.runner ||
			(ids.runner != r.cmd.Process.Pid) != routed {
			t.Fatal(fatal)
		}
		return true
	}, fatal)
	return ids
}

func workerDead(pid int) bool {
	if syscall.Kill(pid, 0) == syscall.ESRCH {
		return true
	}
	if runtime.GOOS == "linux" {
		// A killed orphan can linger as a zombie until PID 1 reaps it.
		stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		_, state, found := strings.Cut(string(stat), ") ")
		return os.IsNotExist(err) || (found && strings.HasPrefix(state, "Z "))
	}
	return false
}

func signalRecorded(t *testing.T, pid int, sig syscall.Signal, fatal string) {
	t.Helper()
	if syscall.Kill(pid, sig) != nil {
		t.Fatal(fatal)
	}
}

func (ids fixturePIDs) cleanupWorker(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		if !workerDead(ids.worker) {
			_ = syscall.Kill(ids.worker, syscall.SIGKILL)
		}
	})
}

func checkRelay(t *testing.T, sig syscall.Signal, fatal string) {
	t.Helper()
	f, coord := newHostileFixture(t, "relay")
	for _, routed := range []bool{false, true} {
		r := startHostile(t, f, routed, fatal)
		ids := processReceipt(t, coord, r, routed, fatal)
		ids.cleanupWorker(t)
		pid := ids.worker
		if routed {
			pid = ids.runner
		}
		signalRecorded(t, pid, sig, fatal)
		result := r.result(t, fatal)
		got, err := os.ReadFile(filepath.Join(coord, "relayed"))
		if err != nil || string(got) != sig.String() || !result.packageStatus(1, hostileImport) {
			t.Fatal(fatal)
		}
		if routed && !strings.Contains(result.output, "store-runner: FAIL interrupted by "+sig.String()+"; 1 results missing\n") {
			t.Fatal(fatal)
		}
		awaitHostile(t, hostileWindow, func() bool { return workerDead(ids.worker) }, fatal)
		f.checkScratch(t, fatal)
		if os.Remove(filepath.Join(coord, "ready")) != nil || os.Remove(filepath.Join(coord, "relayed")) != nil {
			t.Fatal(fatal)
		}
	}
}

func TestProcessRelaysTERM(t *testing.T) {
	checkRelay(t, syscall.SIGTERM, "SIGTERM was not relayed and drained before cleanup")
}

func TestProcessRelaysINT(t *testing.T) {
	checkRelay(t, syscall.SIGINT, "SIGINT was not relayed and drained before cleanup")
}

func TestProcessRelaysQUIT(t *testing.T) {
	checkRelay(t, syscall.SIGQUIT, "SIGQUIT was not relayed and drained before cleanup")
}

func TestProcessKillsWorkerIgnoringTERM(t *testing.T) {
	const fatal = "a worker ignoring SIGTERM was not killed within its fixture wait window"
	f, coord := newHostileFixture(t, "ignore")
	checkPlainWorkerKill(t, f, coord, fatal)
	r := startHostile(t, f, true, fatal)
	ids := processReceipt(t, coord, r, true, fatal)
	ids.cleanupWorker(t)
	signalRecorded(t, ids.runner, syscall.SIGTERM, fatal)
	result := r.result(t, fatal)
	if !result.packageStatus(1, hostileImport) ||
		strings.Contains(result.output, "fixture waited for a kill") {
		t.Fatal(fatal)
	}
	awaitHostile(t, hostileWindow, func() bool { return workerDead(ids.worker) }, fatal)
	f.checkScratch(t, fatal)
}

func TestProcessParentDeathKillsWorker(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("NOT RUN Linux provides the parent-death signal")
	}
	const fatal = "a SIGKILLed runner left a runnable worker or published a result"
	f, coord := newHostileFixture(t, "ignore")
	profile := filepath.Join(t.TempDir(), "cover.out")
	checkPlainWorkerKill(t, f, coord, fatal, "-covermode=atomic", "-coverprofile="+profile)
	r := startHostile(t, f, true, fatal, "-covermode=atomic", "-coverprofile="+profile)
	ids := processReceipt(t, coord, r, true, fatal)
	ids.cleanupWorker(t)
	signalRecorded(t, ids.runner, syscall.SIGKILL, fatal)
	result := r.result(t, fatal)
	awaitHostile(t, hostileWindow/2, func() bool { return workerDead(ids.worker) }, fatal)
	_, ledgerErr := os.Stat(f.ledger)
	cover, coverErr := os.ReadFile(profile)
	if !result.packageStatus(1, hostileImport) || !os.IsNotExist(ledgerErr) ||
		(coverErr == nil && bytes.Contains(cover, []byte(".go:"))) {
		t.Fatal(fatal)
	}
}

func checkPlainWorkerKill(t *testing.T, f *processFixture, coord, fatal string, flags ...string) {
	t.Helper()
	r := startHostile(t, f, false, fatal, flags...)
	ids := processReceipt(t, coord, r, false, fatal)
	ids.cleanupWorker(t)
	signalRecorded(t, ids.worker, syscall.SIGKILL, fatal)
	if !r.result(t, fatal).packageStatus(1, hostileImport) || os.Remove(filepath.Join(coord, "ready")) != nil {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestProcessBoundedRendererRSS(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("NOT RUN peak resident size of the live runner requires Linux procfs")
	}
	const fatal = "the renderer's peak RSS scaled with one test's 64 MiB of discarded passing output"
	plain, coord := newHostileFixture(t, "rss-large")
	if os.WriteFile(filepath.Join(coord, "release"), nil, 0600) != nil ||
		!plain.goTest(false, hostilePkg).packageStatus(0, hostileImport) {
		t.Fatal(fatal)
	}
	plain.checkScratch(t, fatal)
	measure := func(scenario string) uint64 {
		f, coord := newHostileFixture(t, scenario)
		r := startHostile(t, f, true, fatal)
		ids := processReceipt(t, coord, r, true, fatal)
		ids.cleanupWorker(t)
		awaitHostile(t, 3*hostileWindow, func() bool {
			_, err := os.Stat(filepath.Join(coord, "printed"))
			return err == nil
		}, fatal)
		peak := readPeakRSS(t, ids.runner, fatal)
		if os.WriteFile(filepath.Join(coord, "release"), nil, 0600) != nil ||
			!r.result(t, fatal).packageStatus(0, hostileImport) {
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
		return peak
	}
	baseline, large := measure("rss-small"), measure("rss-large")
	if large > 4*baseline {
		t.Fatal(fatal)
	}
}

func readPeakRSS(t *testing.T, pid int, fatal string) uint64 {
	t.Helper()
	contents, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err == nil {
		for line := range strings.SplitSeq(string(contents), "\n") {
			if value, ok := strings.CutPrefix(line, "VmHWM:"); ok {
				var kib uint64
				if _, err := fmt.Sscan(value, &kib); err == nil && kib > 0 {
					return kib
				}
			}
		}
	}
	t.Fatal(fatal)
	return 0
}
