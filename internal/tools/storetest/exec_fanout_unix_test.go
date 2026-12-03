//go:build !windows

package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const fanoutDSN = "host=fixture.invalid user=fixture dbname=fixture_primary sslmode=disable passfile=/dev/null"

//go:embed testdata/fanout_fixture.go.txt
var fanoutFixtureSource string

type fanoutFixture struct {
	runner, converter, dir, binary string
	names                          []string
}

func newFanoutFixture(t *testing.T) *fanoutFixture {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "internal", "store")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal("create fan-out fixture package")
	}
	writeExecModule(t, filepath.Join(root, "go.mod"), "module github.com/witwave-ai/witself\n\ngo 1.27.0\n")
	writeExecModule(t, filepath.Join(dir, "cover.go"), "package store\nvar hits int\nfunc hit() { hits++ }\n")
	f := &fanoutFixture{
		runner: fanoutRunner(t), converter: fixtureConverter(t, "resolve fan-out fixture converter"),
		dir: dir, binary: filepath.Join(root, "store.test"), names: fanoutNames(),
	}
	replaceStoreWeights(t, weightTable(f.names))
	var source strings.Builder
	source.WriteString(fanoutFixtureSource)
	fmt.Fprintf(&source, "\nconst exclusiveWitness = %q\n", exclusiveStoreTests[0].name)
	for _, name := range f.names {
		fmt.Fprintf(&source, "func %s(t *testing.T) { fanoutTest(t) }\n", name)
	}
	writeExecModule(t, filepath.Join(dir, "store_test.go"), source.String())
	buildFanoutFixture(t, f, "-covermode=count")
	return f
}

func buildFanoutFixture(t *testing.T, f *fanoutFixture, flags ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	args := append([]string{"test", "-vet=off", "-c", "-o", f.binary}, flags...)
	cmd := exec.CommandContext(ctx, fixtureGo(), args...)
	cmd.Dir = f.dir
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off")
	if data, err := cmd.CombinedOutput(); err != nil {
		t.Fatal("build fan-out fixture:", hexValue.ReplaceAllString(string(data), "<hex>"))
	}
}

// fanoutNames lists the fixture's tests: the pinned test, nine of its own and the exclusive tests.
func fanoutNames() []string {
	names := []string{pinnedStoreTest.name, "TestFanoutA", "TestFanoutB", "TestFanoutC", "TestFanoutD",
		"TestFanoutE", "TestFanoutF", "TestFanoutG", "TestFanoutH", "TestFanoutSkip"}
	for _, entry := range exclusiveStoreTests {
		names = append(names, entry.name)
	}
	return names
}

var (
	buildFanoutRunner sync.Once
	fanoutRunnerPath  string
	fanoutRunnerError error
)

// fanoutRunner returns the runner built with the fixture's weight table, which weighs every fixture test
// the same, so the plan places the fixture's names as the fallback did. The fixture is a store package of
// its own: under the real table most of its names have no measured weight, and the runner refuses such a
// plan. A runner given by STORETEST_FANOUT_RUNNER must embed the fixture's table as well.
func fanoutRunner(t *testing.T) string {
	t.Helper()
	if runner := os.Getenv("STORETEST_FANOUT_RUNNER"); runner != "" {
		return runner
	}
	processRunner(t) // TestMain removes its build directory, which holds this build too.
	buildFanoutRunner.Do(func() {
		fanoutRunnerPath, fanoutRunnerError = buildWeightedRunner(filepath.Join(processRunnerDir, "fanout"), weightTable(fanoutNames()))
	})
	if fanoutRunnerError != nil {
		t.Fatal(fanoutRunnerError)
	}
	return fanoutRunnerPath
}

// buildWeightedRunner builds the runner into dir with its embedded weight table replaced by table.
func buildWeightedRunner(dir, table string) (string, error) {
	embedded, err := filepath.Abs("store-weights.tsv")
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	replacement, overlay := filepath.Join(dir, "store-weights.tsv"), filepath.Join(dir, "overlay.json")
	data, err := json.Marshal(map[string]map[string]string{"Replace": {embedded: replacement}})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(replacement, []byte(table), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(overlay, data, 0o600); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "storetest")
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, fixtureGo(), "build", "-buildvcs=false", "-overlay", overlay, "-o", path, ".")
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local")
	if output, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build weighted runner: %w\n%s", err, hexValue.ReplaceAll(output, []byte("<hex>")))
	}
	return path, nil
}

func convertFanout(t *testing.T, converter, input string) []byte {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), converter, "-p", storePackage)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal("convert outer fan-out JSON")
	}
	return out
}

type fanoutRun struct {
	*fanoutFixture
	dir, allocation, ledger, profile, scratch string
	workers                                   int
	scenario                                  string
	json, probeConverter                      bool
	timeout                                   string
	shuffle                                   string
}

func newFanoutRun(t *testing.T, f *fanoutFixture) *fanoutRun {
	t.Helper()
	dir := t.TempDir()
	r := &fanoutRun{
		fanoutFixture: f, dir: dir, workers: 2, scenario: "pass", timeout: "8s", shuffle: "573",
		allocation: filepath.Join(dir, "allocation"), ledger: filepath.Join(dir, "ledger"),
		profile: filepath.Join(dir, "profile"), scratch: filepath.Join(dir, "scratch"),
	}
	for _, name := range []string{"receipts", "scratch", "home", "dsh"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0700); err != nil {
			t.Fatal("create fan-out fixture run directory")
		}
	}
	writeExecModule(t, r.allocation, "store-runner-allocation v1\nslot 1 fixture_secondary\n")
	return r
}

func (r *fanoutRun) command(t *testing.T, options ...string) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	t.Cleanup(cancel)
	converter := r.converter
	if r.probeConverter {
		converter = filepath.Join(r.dir, "probe-converter")
		script := `#!/bin/sh
printf '%s\n' "$$" > "$FANOUT_RECEIPTS/converter-$$"
exec "$FANOUT_CONVERTER" "$@"
`
		if err := os.WriteFile(converter, []byte(script), 0700); err != nil {
			t.Fatal("write fan-out converter probe")
		}
	}
	argv := append([]string{"-route", storePackage, "-converter", converter}, options...)
	argv = append(argv, r.binary, "-test.timeout="+r.timeout, "-test.coverprofile="+r.profile)
	if r.shuffle != "" {
		argv = append(argv, "-test.shuffle="+r.shuffle)
	}
	if r.json {
		argv = append(argv, "-test.v=test2json")
	}
	cmd := exec.CommandContext(ctx, r.runner, argv...)
	cmd.Dir = r.fanoutFixture.dir
	cmd.Env = []string{
		"GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local", "GORACE=atexit_sleep_ms=0",
		"WITSELF_TEST_DATABASE_URL=" + fanoutDSN, "WITSELF_TEST_REQUIRE_DATABASE=1",
		"WITSELF_HOME=" + filepath.Join(r.dir, "home"), "DSH_HOME=" + filepath.Join(r.dir, "dsh"),
		"FANOUT_RECEIPTS=" + filepath.Join(r.dir, "receipts"), "FANOUT_WORKERS=" + strconv.Itoa(r.workers),
		"FANOUT_SCENARIO=" + r.scenario, "TMPDIR=" + r.scratch, "WITSELF_STORE_TEST_LEDGER=" + r.ledger,
	}
	if r.probeConverter {
		cmd.Env = append(cmd.Env, "FANOUT_CONVERTER="+r.converter)
	}
	cmd.WaitDelay = time.Second
	return cmd
}

func (r *fanoutRun) fanoutCommand(t *testing.T) *exec.Cmd {
	t.Helper()
	var allocation strings.Builder
	allocation.WriteString("store-runner-allocation v1\n")
	for slot, database := range []string{"fixture_secondary", "fixture_tertiary", "fixture_fourth"}[:r.workers-1] {
		fmt.Fprintf(&allocation, "slot %d %s\n", slot+1, database)
	}
	writeExecModule(t, r.allocation, allocation.String())
	r.probeConverter = true
	return r.command(t, "-allocation", r.allocation, "-workers", strconv.Itoa(r.workers))
}

func (r *fanoutRun) receipt(t *testing.T, role string) map[string]string {
	t.Helper()
	raw := readProcessFile(t, filepath.Join(r.dir, "receipts", role), "missing "+role+" invocation receipt")
	var got map[string]string
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal("invalid fixture invocation receipt", role)
	}
	return got
}

func (r *fanoutRun) run(t *testing.T, cmd *exec.Cmd, status int, diagnostics ...string) string {
	t.Helper()
	var out []byte
	var err error
	if r.json && r.workers > 1 && r.scenario == "pass" {
		writer := fanoutReplayObserver{receipts: filepath.Join(r.dir, "receipts"), workers: r.workers}
		var stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &writer, &stderr
		err = cmd.Run()
		out = append(writer.buffer.Bytes(), stderr.Bytes()...)
		if writer.early {
			t.Error("JSON output began before every worker exited")
		}
	} else {
		out, err = cmd.CombinedOutput()
	}
	requireFanoutText(t, string(out), diagnostics...)
	if got := completedProcess(out, err); got.status != status {
		got.log(t, "fan-out")
		t.Fatalf("fan-out exit=%d, want %d", got.status, status)
	}
	r.checkScratch(t)
	return string(out)
}

type fanoutReplayObserver struct {
	buffer   bytes.Buffer
	receipts string
	workers  int
	early    bool
}

func (w *fanoutReplayObserver) Write(data []byte) (int, error) {
	if len(data) > 0 && w.buffer.Len() == 0 {
		for slot := range w.workers {
			raw, err := os.ReadFile(filepath.Join(w.receipts, fmt.Sprintf("parallel-%d.done", slot)))
			pid, _ := strconv.Atoi(string(raw))
			if err != nil || pid <= 0 || syscall.Kill(pid, 0) != syscall.ESRCH {
				w.early = true
			}
		}
	}
	return w.buffer.Write(data)
}

func (r *fanoutRun) checkScratch(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(r.scratch)
	if err != nil || len(entries) != 0 {
		t.Fatal("fan-out left runner scratch behind")
	}
}

func (r *fanoutRun) checkConverters(t *testing.T, want int) {
	t.Helper()
	entries, err := filepath.Glob(filepath.Join(r.dir, "receipts", "converter-*"))
	if err != nil || len(entries) != want {
		t.Fatalf("got %d converter receipts, want %d", len(entries), want)
	}
	for _, entry := range entries {
		raw := readProcessFile(t, entry, "missing converter process receipt")
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 0 || syscall.Kill(pid, 0) != syscall.ESRCH {
			t.Fatal("fan-out converter was not reaped")
		}
	}
}

func (r *fanoutRun) checkLedger(t *testing.T, want string) string {
	t.Helper()
	cmd := exec.Command("bash", "../../../scripts/check-store-ledger.sh", r.ledger)
	out, err := cmd.CombinedOutput()
	if (err == nil) != (want == "store-ledger: PASS\n") || string(out) != want {
		t.Fatalf("ledger checker=%q, want %q", out, want)
	}
	return string(readProcessFile(t, r.ledger, "fan-out ledger missing"))
}

func requireFanoutText(t *testing.T, result string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(result, text) {
			t.Errorf("fan-out result missing %q", text)
		}
	}
}

func TestExecFanoutPass(t *testing.T) {
	f := newFanoutFixture(t)
	for _, workers := range []int{2, 3, 4} {
		for _, jsonMode := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/JSON=%t", workers, jsonMode), func(t *testing.T) {
				r := newFanoutRun(t, f)
				r.workers, r.json, r.shuffle = workers, jsonMode, "on"
				cmd := r.fanoutCommand(t)
				out := r.run(t, cmd, 0)
				r.checkConverters(t, workers+1)
				ledger := r.checkLedger(t, "store-ledger: PASS\n")
				top := len(f.names)
				requireFanoutText(t, ledger, fmt.Sprintf("listed=%d pass=%d skip=1 fail=0 subtests=2 subtest-pass=1 subtest-skip=1 subtest-fail=0", top, top-1),
					"TestFanoutSkip: NOT RUN fanout-top\n", "a subtest of TestFanoutA (event ", "): NOT RUN fanout-child\n",
					fmt.Sprintf("store-runner-accounting: listed=%d started=%d completed=%d duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=%d exclusive-workers=1", top, top, top, workers))
				checkFanoutReceipts(t, r, cmd.Env, ledger)
				profile := profileBlocks(t, r.profile, "merged fixture coverage missing")
				if len(profile) != 1 || profile[0].Count != uint64(top+1) {
					t.Fatal("merged profile did not add every worker's block counts")
				}
				if !jsonMode {
					seed := r.receipt(t, "exclusive")["seed"]
					want := "-test.shuffle " + seed + "\nPASS\ncoverage: 100.0% of statements\n"
					if out != want {
						fixtureResult{output: out}.log(t, "fan-out")
						t.Fatal("successful text fan-out output differed from its single seed and coverage receipts")
					}
					return
				}
				data := convertFanout(t, r.converter, out)
				got := fixtureResult{output: string(data)}
				if !got.hasEvent("pass", storePackage, "TestFanoutA/child") ||
					!got.hasEvent("skip", storePackage, "TestFanoutA/skipped") || !got.hasEvent("skip", storePackage, "TestFanoutSkip") {
					t.Fatal("outer converter lost a subtest or skip")
				}
				last := -1
				for _, role := range []string{"exclusive", "parallel-0", "parallel-1", "parallel-2", "parallel-3"}[:workers+1] {
					next := strings.Index(out, "fixture output "+role+"\n")
					if next <= last || strings.Count(out, "fixture output "+role+"\n") != 1 {
						t.Fatalf("JSON replay did not keep %s once in phase and slot order", role)
					}
					last = next
				}
				if strings.Count(out, "-test.shuffle ") != 1 || strings.Count(out, "coverage: ") != 1 ||
					strings.Count(out, "\x16PASS\n") != 1 {
					t.Fatal("JSON replay did not produce one seed, coverage receipt and package result")
				}
			})
		}
	}
}

func checkFanoutReceipts(t *testing.T, r *fanoutRun, inherited []string, ledger string) {
	t.Helper()
	p, err := plan(r.names, r.workers)
	if err != nil {
		t.Fatal("fixture inventory cannot be partitioned")
	}
	roles := []string{"list", "denominator", "exclusive", "parallel-0", "parallel-1", "parallel-2", "parallel-3"}[:r.workers+3]
	coverdirs, profiles := map[string]bool{}, map[string]bool{}
	var seed string
	var exclusiveTimeout time.Duration
	lastWorker := -1
	for i, role := range roles {
		database := []string{"fixture_primary", "fixture_primary", "fixture_primary", "fixture_primary", "fixture_secondary", "fixture_tertiary", "fixture_fourth"}[i]
		row := requireFanoutWorkerEnvironment(t, r, inherited, role, database)
		if _, err := os.Stat(filepath.Join(r.dir, "receipts", role+".duplicate")); !os.IsNotExist(err) {
			t.Fatalf("%s launched more than once", role)
		}
		if row["coverdir"] == "" || row["coverdir"] != row["flagdir"] || coverdirs[row["coverdir"]] {
			t.Fatalf("%s did not receive its own coverage directory", role)
		}
		coverdirs[row["coverdir"]] = true
		if i > 0 {
			if row["profile"] == "" || profiles[row["profile"]] {
				t.Fatalf("%s did not receive its own profile path", role)
			}
			profiles[row["profile"]] = true
		}
		if i < 2 {
			continue
		}
		slot := p.exclusive()
		workerLine := "worker exclusive 0:"
		if i > 2 {
			slot = p.slot(i - 3)
			workerLine = fmt.Sprintf("worker parallel %d:", i-3)
		}
		if row["selection"] != slot.expression() {
			t.Fatalf("%s selection differs from its immutable plan", role)
		}
		pos := strings.Index(ledger, workerLine)
		if pos <= lastWorker {
			t.Fatalf("ledger missing ordered worker line %q", workerLine)
		}
		lastWorker = pos
		d, err := time.ParseDuration(row["timeout"])
		if i == 2 {
			exclusiveTimeout = d
			seed = row["seed"]
		}
		_, seedErr := strconv.ParseInt(seed, 10, 64)
		if seedErr != nil || row["seed"] != seed || !strings.Contains(ledger, "seed="+seed) {
			t.Fatalf("%s did not receive the run's numeric shuffle seed", role)
		}
		if err != nil || d <= 0 || d >= 8*time.Second || i > 2 && exclusiveTimeout-d < 70*time.Millisecond {
			t.Fatalf("%s timeout did not use the shared remaining budget", role)
		}
	}
	if err := syscall.Kill(fanoutPID(t, r.receipt(t, "exclusive")), 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatal("exclusive worker survived fan-out")
	}
}

func fanoutPID(t *testing.T, receipt map[string]string) int {
	t.Helper()
	pid, err := strconv.Atoi(receipt["pid"])
	if err != nil || pid <= 0 {
		t.Fatal("invalid fixture process ID")
	}
	return pid
}

func TestExecFanoutFailure(t *testing.T) {
	f := newFanoutFixture(t)
	p, err := plan(f.names, 2)
	if err != nil {
		t.Fatal("plan failure fixture")
	}
	for _, tc := range []struct {
		scenario string
		status   int
		checker  string
	}{
		{"fail-exclusive", 1, "tests missing"},
		{"exit-exclusive-zero", 1, "tests missing"},
		{"fail-slot", 1, "accounting receipt absent"},
		{"fail-slot-json", 1, "accounting receipt absent"},
		{"two-statuses", 17, "accounting receipt absent"},
		{"kill-slot", 137, "tests missing"},
		{"deadline", 1, "tests missing"},
		{"missing-profile", 1, "accounting receipt absent"},
		{"wrong-receipt", 1, "accounting receipt absent"},
		{"missing-exclusive-profile", 1, "tests missing"},
		{"exclusive-start-refusal", 1, "tests missing"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			r := newFanoutRun(t, f)
			r.scenario = strings.TrimSuffix(tc.scenario, "-json")
			r.json = tc.scenario == "fail-slot-json"
			if tc.scenario == "deadline" {
				r.timeout = "1s"
			}
			if tc.scenario == "exclusive-start-refusal" {
				// The denominator removes executable permission after it has finished.
				// Keep the shared test binary usable by the other fixture runs.
				fixture := *f
				fixture.binary = filepath.Join(r.dir, "store.test")
				binary := readProcessFile(t, f.binary, "read generated fixture binary")
				if err := os.WriteFile(fixture.binary, binary, 0700); err != nil {
					t.Fatal("copy fixture for exclusive start refusal")
				}
				r.fanoutFixture = &fixture
			}
			out := r.run(t, r.fanoutCommand(t), tc.status)
			ledger := r.checkLedger(t, "store-ledger: FAIL "+tc.checker+"\n")
			switch tc.scenario {
			case "fail-exclusive", "exit-exclusive-zero", "deadline", "missing-exclusive-profile", "exclusive-start-refusal":
				for slot := range 2 {
					if tc.scenario == "deadline" {
						requireFanoutText(t, out, fmt.Sprintf("store-runner: FAIL deadline exhausted before worker parallel/%d started", slot))
					}
					for _, name := range p.slot(slot).names() {
						cause := "exclusive phase failed"
						if tc.scenario == "deadline" {
							cause = fmt.Sprintf("deadline exhausted before worker parallel/%d started", slot)
						}
						requireFanoutText(t, out, "store-runner: FAIL missing result: "+name+" (not started; "+cause+")")
					}
					r.assertNoSlot(t, slot)
				}
			default:
				peer := "parallel-0"
				for _, name := range p.slot(0).names() {
					requireFanoutText(t, ledger, "observed parallel 0 "+name+" 1 1 ")
				}
				requireFanoutText(t, string(readProcessFile(t, filepath.Join(r.dir, "receipts", peer+".done"), "worker failure prematurely canceled its peer")), r.receipt(t, peer)["pid"])
			}
			switch tc.scenario {
			case "two-statuses":
				first, second := strings.Index(out, "fixture failure parallel-0"), strings.Index(out, "fixture failure parallel-1")
				if first == -1 || second <= first {
					t.Fatal("text replay did not order failure diagnostics by slot")
				}
				for slot, status := range []int{17, 23} {
					pattern := fmt.Sprintf(`(?m)^worker parallel %d: wall=\S+ exit=%d names=`, slot, status)
					if !regexp.MustCompile(pattern).MatchString(ledger) {
						t.Fatalf("ledger lost exit %d for parallel slot %d", status, slot)
					}
				}
			case "missing-profile", "wrong-receipt", "missing-exclusive-profile":
				diagnostic := map[string]string{
					"missing-profile":           "coverage: missing profile for worker parallel/1",
					"wrong-receipt":             "coverage: worker parallel/1: computed 100.0% differs from worker 0.0%",
					"missing-exclusive-profile": "coverage: missing profile for worker exclusive/0",
				}
				requireFanoutText(t, out, "store-runner: FAIL "+diagnostic[tc.scenario])
				if _, err := os.Stat(r.profile); !os.IsNotExist(err) {
					t.Fatal("runner published a partial merged profile")
				}
			case "exclusive-start-refusal":
				requireFanoutText(t, out, "store-runner: FAIL worker: cannot start test binary")
				r.checkConverters(t, 1)
			case "fail-slot", "fail-slot-json":
				requireFanoutText(t, out, "fixture failure parallel-1", "skip=1 fail=1 subtests=3 subtest-pass=1 subtest-skip=1 subtest-fail=1")
				if r.json {
					checkFanoutJSONFailure(t, r, out)
				}
			case "kill-slot":
				requireFanoutText(t, out, "store-runner: FAIL worker ended by killed")
				r.checkConverters(t, 3)
				if strings.Count(out, "store-runner: FAIL missing result: ") != len(p.slot(1).names()) {
					t.Fatal("worker death did not lose exactly the killed slot's results")
				}
				for _, name := range p.slot(1).names() {
					before := "store-runner: FAIL missing result: " + name
					if !strings.Contains(out, before+" (not started; worker exited 137)") &&
						!strings.Contains(out, before+" (started, no result; worker exited 137)") {
						t.Fatalf("killed slot lost its unfinished result for %s", name)
					}
				}
			}
		})
	}
}

func checkFanoutJSONFailure(t *testing.T, r *fanoutRun, out string) {
	t.Helper()
	data := convertFanout(t, r.converter, out)
	events, err := ParseEvents(data)
	if err != nil {
		t.Fatal("outer converter returned invalid JSON failure events")
	}
	var failedLeaf, attributed string
	for _, e := range events {
		if e.Action == "fail" && strings.HasSuffix(e.Test, "/failing") {
			failedLeaf = e.Test
		}
		if e.Action == "output" && strings.Contains(e.Output, "fixture failure parallel-1") {
			attributed = e.Test
		}
	}
	got := fixtureResult{output: string(data)}
	if failedLeaf == "" || attributed != failedLeaf ||
		!got.hasEvent("fail", storePackage, strings.TrimSuffix(failedLeaf, "/failing")) ||
		!got.hasEvent("fail", storePackage, "") {
		t.Fatal("JSON replay lost the marked nested failure or its output attribution")
	}
}

func (r *fanoutRun) assertNoSlot(t *testing.T, slot int) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(r.dir, "receipts", fmt.Sprintf("parallel-%d", slot))); !os.IsNotExist(err) {
		t.Fatalf("parallel slot %d started when launch was blocked", slot)
	}
}

func TestExecFanoutInterrupt(t *testing.T) {
	f := newFanoutFixture(t)
	for _, scenario := range []string{"interrupt", "interrupt-exclusive"} {
		t.Run(scenario, func(t *testing.T) {
			r := newFanoutRun(t, f)
			r.scenario = scenario
			roles := []string{"parallel-0", "parallel-1"}
			missing := len(f.names) - len(exclusiveStoreTests)
			if scenario == "interrupt-exclusive" {
				roles, missing = []string{"exclusive"}, len(f.names)
			}
			cmd := r.fanoutCommand(t)
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Start(); err != nil {
				t.Fatal("start interruptible fan-out fixture")
			}
			t.Cleanup(func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			})
			for _, role := range roles {
				awaitFanoutFile(t, r, role)
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal("interrupt fan-out runner")
			}
			if got := completedProcess(nil, cmd.Wait()); got.status != 96 {
				t.Fatalf("interrupted fan-out exit=%d, want first worker status 96", got.status)
			}
			requireFanoutText(t, out.String(), fmt.Sprintf("store-runner: FAIL interrupted by terminated; %d results missing", missing))
			for _, role := range roles {
				requireFanoutText(t, string(readProcessFile(t, filepath.Join(r.dir, "receipts", role+".signal"), role+" did not receive the interrupt")), "TERM")
				if err := syscall.Kill(fanoutPID(t, r.receipt(t, role)), 0); !errors.Is(err, syscall.ESRCH) {
					t.Fatalf("%s survived interruption", role)
				}
			}
			if scenario == "interrupt-exclusive" {
				for slot := range 2 {
					r.assertNoSlot(t, slot)
				}
				requireFanoutText(t, out.String(), "store-runner: FAIL missing result: "+pinnedStoreTest.name+" (not started; interrupted)")
			}
			r.checkScratch(t)
			wantConverters := 3
			if scenario == "interrupt-exclusive" {
				wantConverters = 1
			}
			r.checkConverters(t, wantConverters)
			r.checkLedger(t, "store-ledger: FAIL tests missing\n")
		})
	}
}

func awaitFanoutFile(t *testing.T, r *fanoutRun, role string) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for {
		info, err := os.Stat(filepath.Join(r.dir, "receipts", role))
		if err == nil && info.Size() > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("fixture did not start", role)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func TestExecFanoutSoleWorkerIdentity(t *testing.T) {
	f := newFanoutFixture(t)
	clocks := regexp.MustCompile(`((?:worker-wall=|wall=|\(|\t))[0-9]+(?:\.[0-9]+)?(?:ms|µs|ns|s)\b`)
	for _, tc := range []struct {
		name, scenario string
		marked         bool
		status         int
	}{
		{"text_pass", "pass", false, 0},
		{"text_fail", "fail-single", false, 1},
		{"marked_pass", "pass", true, 0},
		{"marked_fail", "fail-single", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var baseline [3]string
			for i, variant := range []string{"default", "explicit-one", "parent"} {
				r := newFanoutRun(t, f)
				r.workers, r.json, r.scenario = 1, tc.marked, tc.scenario
				var args []string
				if variant == "explicit-one" {
					args = []string{"-workers", "1"}
				}
				if variant == "parent" {
					parent := os.Getenv("STORETEST_PARENT_RUNNER")
					if parent == "" {
						continue
					}
					fixture := *f
					fixture.runner = parent
					r.fanoutFixture = &fixture
				}
				out := r.run(t, r.command(t, args...), tc.status)
				ledger := string(readProcessFile(t, r.ledger, "one-worker ledger missing"))
				if tc.status == 0 {
					r.checkLedger(t, "store-ledger: PASS\n")
				}
				// Keep each clock's context so masking cannot conceal reordered or missing frames.
				mask := func(text string) string { return clocks.ReplaceAllString(text, "${1}<clock>") }
				got := [3]string{mask(out), mask(ledger), string(readProcessFile(t, r.profile, "one-worker profile missing"))}
				if i == 0 {
					baseline = got
					continue
				}
				for j, want := range baseline {
					if got[j] != want {
						t.Fatalf("%s changed one-worker %s bytes after clock normalization", variant, []string{"output", "ledger", "profile"}[j])
					}
				}
			}
		})
	}
}

// A decayed weight table stops the runner after the listing and the coverage denominator and before any
// fixture test starts; the run fails with the guard's line and leaves its scratch directory empty.
func TestExecFanoutRefusesDecayedWeightTable(t *testing.T) {
	f := newFanoutFixture(t)
	runner, err := buildWeightedRunner(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	f.runner = runner
	r := newFanoutRun(t, f)
	const refusal = "store-runner: FAIL invalid worker plan: 21 listed names without a measured weight outnumber 0 with one; regenerate internal/tools/storetest/store-weights.tsv\n"
	r.run(t, r.fanoutCommand(t), 1, refusal, "store-runner: listed=21 pass=0 skip=0 fail=0 subtests=0 ")
	for _, role := range []string{"list", "denominator", "one", "exclusive", "parallel-0", "parallel-1"} {
		_, err := os.Stat(filepath.Join(r.dir, "receipts", role))
		if ran := !errors.Is(err, os.ErrNotExist); ran != (role == "list" || role == "denominator") {
			t.Errorf("fixture test binary as %s: ran = %v after the refused plan", role, ran)
		}
	}
}
