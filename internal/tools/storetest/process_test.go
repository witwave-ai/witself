package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	fixtureRoute = "example.com/storefixture/internal/store"
	fixtureStore = "./internal/store"
	fixtureOne   = "./internal/one"
	processLimit = 90 * time.Second
)

var (
	buildProcessRunner sync.Once
	processRunnerDir   string
	processRunnerPath  string
	processRunnerError error
)

func TestMain(m *testing.M) {
	status := m.Run()
	if processRunnerDir != "" {
		if err := os.RemoveAll(processRunnerDir); err != nil {
			fmt.Fprintln(os.Stderr, "remove process runner build directory")
			status = 1
		}
	}
	os.Exit(status)
}

func fixtureGo() string {
	path, err := exec.LookPath("go")
	if err != nil {
		return "go"
	}
	return path
}

func processRunner(t *testing.T) string {
	t.Helper()
	buildProcessRunner.Do(func() {
		processRunnerDir, processRunnerError = os.MkdirTemp("", "storetest-process-build-")
		if processRunnerError != nil {
			return
		}
		processRunnerPath = filepath.Join(processRunnerDir, "storetest")
		if runtime.GOOS == "windows" {
			processRunnerPath += ".exe"
		}
		ctx, cancel := context.WithTimeout(context.Background(), processLimit)
		defer cancel()
		cmd := exec.CommandContext(ctx, fixtureGo(), "build", "-buildvcs=false", "-o", processRunnerPath, ".")
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local")
		output, err := cmd.CombinedOutput()
		if err != nil {
			processRunnerError = fmt.Errorf("build process runner: %w\n%s", err, hexValue.ReplaceAll(output, []byte("<hex>")))
		}
	})
	if processRunnerError != nil {
		t.Fatal(processRunnerError)
	}
	return processRunnerPath
}

type processFixture struct {
	t           *testing.T
	root        string
	runner      string
	tmp         string
	ledger      string
	route       string
	env         []string
	execPrefix  []string
	execOptions []string
}

func newProcessFixture(t *testing.T) *processFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("NOT RUN Windows does not support routed fixtures")
	}
	base := t.TempDir()
	fixture := &processFixture{
		t: t, root: filepath.Join(base, "fixture"),
		tmp: filepath.Join(base, "go-tmp"), ledger: filepath.Join(base, "ledger", "run.txt"),
		route: fixtureRoute,
	}
	for _, dir := range []string{fixture.tmp, filepath.Dir(fixture.ledger)} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal("create fixture scratch directories")
		}
	}
	copyProcessFixture(t, fixture.root)
	fixture.runner = processRunner(t)
	return fixture
}

func (f *processFixture) command(ctx context.Context, routed bool, pkg string, flags ...string) *exec.Cmd {
	args := []string{"test", "-vet=off", "-p=2"}
	if !hasProcessFlag(flags, "-count") {
		args = append(args, "-count=1")
	}
	if !hasProcessFlag(flags, "-timeout") {
		args = append(args, "-timeout=2m")
	}
	if routed {
		words := append([]string{}, f.execPrefix...)
		words = append(words, f.runner)
		options := f.execOptions
		if options == nil {
			options = []string{"-route", f.route}
		}
		words = append(words, options...)
		for i, word := range words {
			words[i] = strconv.Quote(word)
		}
		args = append(args, "-exec", strings.Join(words, " "))
	}
	args = append(args, pkg)
	args = append(args, flags...)
	cmd := exec.CommandContext(ctx, fixtureGo(), args...)
	cmd.Dir = f.root
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local",
		"GOWORK=off", "TMPDIR="+f.tmp, "TMP="+f.tmp, "TEMP="+f.tmp,
		"WITSELF_HOME="+filepath.Join(f.root, "fixture-home"), "DSH_HOME="+filepath.Join(f.root, "fixture-dsh"),
		"WITSELF_STORE_TEST_LEDGER="+f.ledger, "STORE_FIXTURE_SCENARIO=", "STORE_FIXTURE_PROFILE=",
		"STORE_FIXTURE_INVOCATIONS=", "STORE_FIXTURE_CHILD=", "GOMAXPROCS=2", "GORACE=atexit_sleep_ms=0")
	cmd.Env = append(cmd.Env, f.env...)
	cmd.WaitDelay = 3 * time.Second
	return cmd
}

func hasProcessFlag(args []string, name string) bool {
	for _, arg := range args {
		flag, _, _ := strings.Cut(arg, "=")
		if flag == name {
			return true
		}
	}
	return false
}

type fixtureResult struct {
	output string
	status int
}

func completedProcess(output []byte, err error) fixtureResult {
	r := fixtureResult{output: string(output)}
	if err != nil {
		r.status = -1
		if exit, ok := err.(*exec.ExitError); ok {
			r.status = exit.ExitCode()
		}
	}
	return r
}

func (f *processFixture) goTest(routed bool, pkg string, flags ...string) fixtureResult {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	cmd := f.command(ctx, routed, pkg, flags...)
	output, err := cmd.CombinedOutput()
	return completedProcess(output, err)
}

func (f *processFixture) checkScratch(t *testing.T, fatal string) {
	t.Helper()
	if !f.scratchEmpty() {
		t.Fatal(fatal)
	}
}

func (f *processFixture) scratchEmpty() bool {
	entries, err := os.ReadDir(f.tmp)
	return err == nil && len(entries) == 0
}

func (f *processFixture) scenario(name string) {
	f.env = append(f.env, "STORE_FIXTURE_SCENARIO="+name)
}

func (f *processFixture) recordRunnerStatus(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	shim := filepath.Join(dir, "record-status")
	const script = `#!/bin/sh
"$@"
status=$?
printf '%s\n' "$status" > "$STORE_FIXTURE_RUNNER_STATUS"
exit "$status"
`
	if err := os.WriteFile(shim, []byte(script), 0700); err != nil {
		t.Fatal("write fixture runner status recorder")
	}
	status := filepath.Join(dir, "status")
	f.env = append(f.env, "STORE_FIXTURE_RUNNER_STATUS="+status)
	f.execPrefix = []string{shim}
	return status
}

func (r fixtureResult) log(t *testing.T, label string) {
	t.Helper()
	const excerptLimit = 4096
	out := hexValue.ReplaceAllString(r.output, "<hex>")
	if len(out) > excerptLimit {
		out = out[:excerptLimit]
	}
	t.Logf("%s status %d with output %q", label, r.status, out)
}

func (r fixtureResult) packageStatus(status int, pkg string) bool {
	if status != r.status {
		return false
	}
	prefix := "ok"
	if status != 0 {
		prefix = "FAIL"
	}
	for line := range strings.SplitSeq(r.output, "\n") {
		left, rest, ok := strings.Cut(line, "\t")
		if !ok {
			continue
		}
		if strings.TrimSpace(left) == prefix && strings.HasPrefix(rest, pkg+"\t") {
			return true
		}
	}
	if !strings.Contains(r.output, `"Action":"`) {
		return false
	}
	action := "pass"
	if status != 0 {
		action = "fail"
	}
	return r.hasEvent(action, pkg, "")
}

func (r fixtureResult) hasEvent(action, pkg, test string) bool {
	for line := range strings.SplitSeq(r.output, "\n") {
		e, err := ParseEvent([]byte(line), 1)
		if err == nil && e.Action == action && e.Package == pkg && e.Test == test {
			return true
		}
	}
	return false
}

func (f *processFixture) pair(t *testing.T, plainStatus, routedStatus int, fatal string, flags ...string) fixtureResult {
	t.Helper()
	return f.pairPackage(t, fixtureStore, fixtureRoute, plainStatus, routedStatus, fatal, flags...)
}

func (f *processFixture) pairPackage(t *testing.T, dir, pkg string, plainStatus, routedStatus int, fatal string, flags ...string) fixtureResult {
	t.Helper()
	plain := f.goTest(false, dir, flags...)
	routed := f.goTest(true, dir, flags...)
	if !plain.packageStatus(plainStatus, pkg) || !routed.packageStatus(routedStatus, pkg) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, "plain or routed process left scratch files")
	return routed
}

func readProcessFile(t *testing.T, name, fatal string) []byte {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(fatal)
	}
	return data
}

func TestExecPassingPackage(t *testing.T) {
	f := newProcessFixture(t)
	routed := f.pair(t, 0, 0, "passing routed package diverged from plain cmd/go")
	if strings.Contains(routed.output, "fixture passing output") || strings.Contains(routed.output, "store-runner:") {
		t.Fatal("successful non-verbose run exposed worker output")
	}
}

func TestExecChildFailure(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("child-fail")
	runnerStatus := f.recordRunnerStatus(t)
	routed := f.pair(t, 1, 1, "child failure changed cmd/go status")
	if !strings.Contains(routed.output, "fixture child failed") {
		t.Fatal("non-verbose renderer dropped failed child output")
	}
	if strings.Contains(routed.output, "store-runner: FAIL") {
		t.Fatal("ordinary worker failure introduced an accounting failure")
	}
	if status := readProcessFile(t, runnerStatus, "ordinary failure left no runner status"); string(status) != "1\n" {
		t.Fatal("ordinary worker failure did not preserve runner status 1")
	}
}

func TestExecPassingOutputHiddenOnFailure(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("panic")
	routed := f.pair(t, 1, 1, "renderer comparison lost the package failure")
	if strings.Contains(routed.output, "fixture passing output") || strings.ContainsRune(routed.output, '\x16') {
		t.Fatal("non-verbose renderer exposed passing output or a frame marker")
	}
	if !strings.Contains(routed.output, "fixture panic") {
		t.Fatal("non-verbose renderer dropped package panic output")
	}
}

func TestExecExitZeroWithoutResults(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("early")
	runnerStatus := f.recordRunnerStatus(t)
	routed := f.pair(t, 0, 1, "exit zero without results was not refused")
	if !strings.Contains(routed.output, "store-runner: FAIL missing result: TestAlpha (not started; worker exited 0)") {
		routed.log(t, "routed")
		t.Fatal("missing result did not name the listed test and observed status")
	}
	if string(readProcessFile(t, runnerStatus, "missing results left no runner status")) != "1\n" {
		t.Fatal("missing results did not return runner status 1")
	}
}

func TestExecPanicGetsClosingLine(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("panic")
	routed := f.pair(t, 1, 1, "panic changed the cmd/go package result", "-json")
	if !routed.hasEvent("fail", fixtureRoute, "TestBravo") {
		t.Fatal("cmd/go did not retain the panicking test result")
	}
	for _, text := range []string{
		"store-runner: FAIL missing result: TestDelta (not started; worker exited 2)",
		"store-runner: listed=4 pass=1 skip=0 fail=1",
		"store-runner: FAIL worker reported a panic",
	} {
		if !strings.Contains(routed.output, text) {
			routed.log(t, "routed")
			t.Fatal("internal converter did not account the panic closing line")
		}
	}
}

func TestExecRaceAfterTestMainRun(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("race-after")
	runnerStatus := f.recordRunnerStatus(t)
	routed := f.pair(t, 1, 1, "post-Run race changed the cmd/go package failure", "-race")
	if !strings.Contains(routed.output, "worker exited 66") || !strings.Contains(routed.output, "worker reported a package-level race") {
		routed.log(t, "routed")
		t.Fatal("post-Run race did not retain the worker exit status")
	}
	if string(readProcessFile(t, runnerStatus, "post-Run race left no runner status")) != "66\n" {
		t.Fatal("post-Run race did not return runner status 66")
	}
}

// raceEvidenceLimit bounds each source a failed race test reads back. A fixture
// ledger takes a few kilobytes and the recorder writes one number.
const raceEvidenceLimit = 64 << 10

const exitStatusPattern = `(0|[1-9][0-9]?|1[0-9][0-9]|2[0-4][0-9]|25[0-5])`

var (
	evidenceSummary = regexp.MustCompile(`^store-runner: listed=([0-9]{1,5}) pass=([0-9]{1,5}) skip=([0-9]{1,5}) fail=([0-9]{1,5}) subtests=`)
	evidenceWorker  = regexp.MustCompile(`^worker ([0-9]{1,3}): wall=[^ ]+ exit=` + exitStatusPattern + ` names=`)
	evidenceRunner  = regexp.MustCompile(`^` + exitStatusPattern + `\n$`)
)

type failureReporter interface {
	Helper()
	Failed() bool
	Log(args ...any)
}

// reportRaceEvidence tells a failed test what the routed worker and the runner
// each returned. cmd/go shows neither number, and a passing routed run prints
// no ledger. It copies only matched numbers, so nothing else in either file
// reaches the log, and a source it cannot trust gets a word instead of a number.
func reportRaceEvidence(t failureReporter, ledger, recorded string) {
	t.Helper()
	if !t.Failed() {
		return
	}
	t.Log("routed worker (runner ledger): " + workerEvidence(ledger))
	t.Log("routed runner (recorder shim): " + runnerEvidence(recorded))
}

func workerEvidence(name string) string {
	text, refusal := boundedEvidence(name)
	if refusal != "" {
		return refusal
	}
	if !strings.HasPrefix(text, "package "+fixtureRoute+"\n") {
		return "invalid"
	}
	summary, refusal := soleEvidenceRow(text, "store-runner: ", evidenceSummary)
	if refusal != "" {
		return refusal
	}
	worker, refusal := soleEvidenceRow(text, "worker ", evidenceWorker)
	if refusal != "" {
		return refusal
	}
	return fmt.Sprintf("worker=%s exit=%s listed=%s pass=%s skip=%s fail=%s",
		worker[1], worker[2], summary[1], summary[2], summary[3], summary[4])
}

func runnerEvidence(name string) string {
	text, refusal := boundedEvidence(name)
	if refusal != "" {
		return refusal
	}
	status := evidenceRunner.FindStringSubmatch(text)
	if status == nil {
		return "invalid"
	}
	return "exit=" + status[1]
}

func boundedEvidence(name string) (text, refusal string) {
	file, err := os.Open(name)
	if err != nil {
		return "", "unavailable"
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, raceEvidenceLimit+1))
	switch {
	case err != nil:
		return "", "unavailable"
	case len(data) > raceEvidenceLimit:
		return "", "oversized"
	case !bytes.HasSuffix(data, []byte("\n")):
		return "", "incomplete"
	}
	return string(data), ""
}

func soleEvidenceRow(text, prefix string, row *regexp.Regexp) (fields []string, refusal string) {
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		if fields != nil {
			return nil, "invalid"
		}
		if fields = row.FindStringSubmatch(line); fields == nil {
			return nil, "invalid"
		}
	}
	if fields == nil {
		return nil, "incomplete"
	}
	return fields, ""
}

type recordedReporter struct {
	failed bool
	logs   []string
}

func (*recordedReporter) Helper()           {}
func (r *recordedReporter) Failed() bool    { return r.failed }
func (r *recordedReporter) Log(args ...any) { r.logs = append(r.logs, fmt.Sprint(args...)) }

func TestExecRaceEvidence(t *testing.T) {
	const (
		absent   = "absent"
		sentinel = "private-sentinel"
		header   = "package " + fixtureRoute + "\n"
		counted  = " listed=6 pass=3 skip=2 fail=1"
		zero     = "worker=0 exit=0" + counted
	)
	accounted := NewAccounting(fixtureRoute, strings.Fields("TestA TestB TestC TestD TestE TestF"), 42).ledger
	accounted.Top = counts{pass: 3, skip: 2, fail: 1}
	summary := FormatLedger(accounted, 42, time.Second, 5, 8, 7)
	row := func(index int, exit string) string {
		return fmt.Sprintf("worker %d: wall=1.5s exit=%s names=TestA,TestB\n", index, exit)
	}
	valid := header + summary + row(0, "0")
	fill := func(text string, size int) string {
		return text + strings.Repeat("x", size-len(text)-1) + "\n"
	}
	type evidence struct{ ledger, recorded, worker, runner string }
	for _, test := range []struct {
		name  string
		cases []evidence
	}{
		{"zero", []evidence{{valid, "0\n", zero, "exit=0"}}},
		{"distinct", []evidence{
			{header + summary + row(2, "66"), "1\n", "worker=2 exit=66" + counted, "exit=1"},
			{header + summary + row(0, "1"), "0\n", "worker=0 exit=1" + counted, "exit=0"},
			{valid, "255\n", zero, "exit=255"},
		}},
		{"no_ledger", []evidence{{absent, "0\n", "unavailable", "exit=0"}}},
		{"no_shim", []evidence{{valid, absent, zero, "unavailable"}}},
		{"malformed", []evidence{
			{"unrelated\n", "0\n", "invalid", "exit=0"},
			{"package other\n" + summary + row(0, "0"), "0\n", "invalid", "exit=0"},
			{header + summary + row(0, "256"), "0\n", "invalid", "exit=0"},
			{header + summary + row(0, "-1"), "0\n", "invalid", "exit=0"},
			{header + summary + row(0, ""), "0\n", "invalid", "exit=0"},
			{valid + row(1, "0"), "0\n", "invalid", "exit=0"},
			{valid + summary, "0\n", "invalid", "exit=0"},
			{header + "store-runner: listed=6\n" + row(0, "0"), "0\n", "invalid", "exit=0"},
			{header + summary, "0\n", "incomplete", "exit=0"},
			{header + row(0, "0"), "0\n", "incomplete", "exit=0"},
			{strings.TrimSuffix(valid, "\n"), "0\n", "incomplete", "exit=0"},
			{"", "0\n", "incomplete", "exit=0"},
			{valid, "", zero, "incomplete"},
			{valid, "0", zero, "incomplete"},
			{valid, "\n", zero, "invalid"},
			{valid, "00\n", zero, "invalid"},
			{valid, "-1\n", zero, "invalid"},
			{valid, "256\n", zero, "invalid"},
			{valid, "0\n0\n", zero, "invalid"},
		}},
		{"oversized", []evidence{
			{fill(valid, raceEvidenceLimit), "0\n", zero, "exit=0"},
			{fill(valid, raceEvidenceLimit+1), "0\n", "oversized", "exit=0"},
			{valid, fill("0\n", raceEvidenceLimit+1), zero, "oversized"},
		}},
		{"withheld", []evidence{
			{valid + "SKIP " + sentinel + "\nbenchmark " + sentinel + "\n" + sentinel + "\n", "0\n", zero, "exit=0"},
			{header + summary + "worker 0: wall=" + sentinel + " exit=0 names=" + sentinel + "\n", "0\n", zero, "exit=0"},
			{header + summary + row(0, sentinel), sentinel + "\n", "invalid", "invalid"},
			{sentinel + "\n" + valid, "0\n" + sentinel, "invalid", "incomplete"},
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			for i, sample := range test.cases {
				dir := t.TempDir()
				ledger, recorded := filepath.Join(dir, "ledger"), filepath.Join(dir, "status")
				for name, text := range map[string]string{ledger: sample.ledger, recorded: sample.recorded} {
					if text == absent {
						continue
					}
					if err := os.WriteFile(name, []byte(text), 0600); err != nil {
						t.Fatal("could not write synthetic evidence")
					}
				}
				var passing recordedReporter
				reportRaceEvidence(&passing, ledger, recorded)
				if len(passing.logs) != 0 {
					t.Fatalf("case %d: a passing test logged evidence", i)
				}
				failing := recordedReporter{failed: true}
				reportRaceEvidence(&failing, ledger, recorded)
				logged := strings.Join(failing.logs, "\n")
				if len(failing.logs) != 2 || len(logged) > 200 {
					t.Fatalf("case %d: evidence is not two short lines", i)
				}
				if strings.Contains(logged, sentinel) || strings.Contains(logged, dir) {
					t.Fatalf("case %d: evidence copied unrelated contents", i)
				}
				if failing.logs[0] != "routed worker (runner ledger): "+sample.worker {
					t.Fatalf("case %d: worker evidence does not match the ledger", i)
				}
				if failing.logs[1] != "routed runner (recorder shim): "+sample.runner {
					t.Fatalf("case %d: runner status does not match the recorder", i)
				}
			}
		})
	}
}

func TestExecRaceOutsideTest(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("race-before")
	runnerStatus := f.recordRunnerStatus(t)
	t.Cleanup(func() { reportRaceEvidence(t, f.ledger, runnerStatus) })
	routed := f.pair(t, 1, 1, "outside race changed the cmd/go package failure", "-race", "-shuffle=7")
	if !strings.Contains(routed.output, "store-runner: FAIL worker detected race outside test execution") {
		routed.log(t, "routed")
		t.Fatal("outside race lost its observed cause")
	}
}

func TestExecTimeout(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("timeout")
	routed := f.pair(t, 1, 1, "worker timeout changed the cmd/go package result", "-timeout=2s")
	if !strings.Contains(routed.output, "panic: test timed out") ||
		!strings.Contains(routed.output, "store-runner: FAIL worker reported a test timeout") ||
		!strings.Contains(routed.output, "missing result: TestDelta (not started; worker exited 2)") ||
		!strings.Contains(routed.output, "missing result: TestBravo (started, no result; worker exited 2)") {
		routed.log(t, "routed")
		t.Fatal("timeout lost its observed cause or missing result")
	}
}

func TestExecRefusedFlag(t *testing.T) {
	f := newProcessFixture(t)
	runnerStatus := f.recordRunnerStatus(t)
	routed := f.pair(t, 0, 1, "unsupported selection was not refused before running tests", "-run=TestAlpha")
	if !strings.Contains(routed.output, "store-runner: FAIL unsupported test flag -test.run") {
		routed.log(t, "routed")
		t.Fatal("unsupported flag lost its fixed diagnostic")
	}
	if status := readProcessFile(t, runnerStatus, "refused flag left no runner status"); string(status) != "2\n" {
		t.Fatal("refused flag did not return runner status 2")
	}
}

func TestExecListExit(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("list-exit")
	routed := f.pair(t, 0, 1, "failed list run did not fail the package")
	if !strings.Contains(routed.output, "store-runner: FAIL list: test binary exited 1") {
		routed.log(t, "routed")
		t.Fatal("list exit status lost its fixed diagnostic")
	}
}

func bootstrapDiagnosticsBefore(output, fixed string, diagnostics ...string) bool {
	stop := strings.Index(output, fixed+"\n")
	if stop < 0 {
		return false
	}
	for _, sample := range diagnostics {
		if !strings.Contains(output[:stop], sample) {
			return false
		}
		for line := range strings.SplitSeq(output, "\n") {
			if strings.HasPrefix(line, "store-runner: FAIL ") && strings.Contains(line, sample) {
				return false
			}
		}
	}
	return true
}

func TestExecListRejectsUnexpectedLine(t *testing.T) {
	const fatal = "invalid list output was not shown separately before the fixed refusal"
	f := newProcessFixture(t)
	f.scenario("list-banner")
	routed := f.pair(t, 0, 1, fatal)
	if !bootstrapDiagnosticsBefore(routed.output, "store-runner: FAIL list: unexpected line", "fixture private banner") {
		t.Fatal(fatal)
	}
}

func TestExecJSONParity(t *testing.T) {
	f := newProcessFixture(t)
	plain := f.goTest(false, fixtureStore, "-json", "-shuffle=281126")
	routed := f.goTest(true, fixtureStore, "-json", "-shuffle=281126")
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(0, fixtureRoute) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal("JSON parity arms did not both pass")
	}
	if _, err := Compare([]byte(plain.output), []byte(routed.output), nil, nil); err != nil {
		t.Log(err)
		t.Fatal("passing JSON differed from plain cmd/go")
	}
	if !strings.Contains(routed.output, "fixture passing output") {
		t.Fatal("JSON forwarding dropped worker output")
	}
	f.checkScratch(t, "JSON parity left scratch files")
}

func TestExecUnterminatedWorkerOutput(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("unterminated-tail")
	plain := f.goTest(false, fixtureStore, "-json")
	routed := f.goTest(true, fixtureStore, "-json")
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(0, fixtureRoute) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal("unterminated worker output obscured the package result")
	}
	if _, err := Compare([]byte(plain.output), []byte(routed.output), nil, nil); err != nil {
		t.Log(err)
		t.Fatal("unterminated worker output changed JSON accounting")
	}
	const tail = "fixture unterminated tail"
	for _, arm := range []fixtureResult{plain, routed} {
		if !arm.hasOutput(tail) {
			arm.log(t, "tail")
			t.Fatal("JSON did not preserve the worker's unterminated tail")
		}
	}
	if !routed.hasOutput("store-runner: listed=4 pass=2 skip=2 fail=0") {
		routed.log(t, "routed")
		t.Fatal("JSON ledger was joined to the unterminated worker tail")
	}
	f.checkScratch(t, "unterminated worker output left scratch files")
}

func (r fixtureResult) hasOutput(prefix string) bool {
	for line := range strings.SplitSeq(r.output, "\n") {
		event, err := ParseEvent([]byte(line), 1)
		if err == nil && event.Action == "output" && event.Test == "" && strings.HasPrefix(event.Output, prefix) {
			return true
		}
	}
	return false
}

var processShuffleSeed = regexp.MustCompile(`-test\.shuffle ([0-9]+)`)

func TestExecShuffleOnReplay(t *testing.T) {
	f := newProcessFixture(t)
	routed := f.goTest(true, fixtureStore, "-json", "-shuffle=on")
	seeds := processShuffleSeed.FindAllStringSubmatch(routed.output, -1)
	if !routed.packageStatus(0, fixtureRoute) || len(seeds) != 1 {
		routed.log(t, "routed")
		t.Fatal("shuffle on did not forward exactly one resolved integer seed")
	}
	plain := f.goTest(false, fixtureStore, "-json", "-shuffle="+seeds[0][1])
	if !plain.packageStatus(0, fixtureRoute) {
		plain.log(t, "plain")
		t.Fatal("plain replay at the worker seed did not pass")
	}
	if _, err := Compare([]byte(plain.output), []byte(routed.output), nil, nil); err != nil {
		t.Log(err)
		t.Fatal("resolved seed did not reproduce the worker's plain order")
	}
	f.checkScratch(t, "shuffle replay left scratch files")
}

func TestExecLedger(t *testing.T) {
	f := newProcessFixture(t)
	routed := f.pair(t, 0, 0, "ledger run changed package status", "-json", "-shuffle=47")
	data := string(readProcessFile(t, f.ledger, "runner did not publish the ledger file"))
	if !strings.HasPrefix(data, "package "+fixtureRoute+"\n") {
		t.Fatal("file ledger did not begin with the package header")
	}
	for _, text := range []string{
		"store-runner: listed=4 pass=2 skip=2 fail=0 subtests=1 subtest-pass=1 subtest-skip=0 subtest-fail=0",
		"seed=47", "worker-wall=", "TestDelta: NOT RUN fixture_optional\n",
		"TestEcho: (text withheld, 20 bytes)\n",
	} {
		if !strings.Contains(data, text) {
			t.Logf("ledger output %q", hexValue.ReplaceAllString(data, "<hex>"))
			t.Fatal("ledger omitted counts, seed, wall time or the redacted skip")
		}
	}
	if strings.Contains(data, "fixture private skip") || !strings.Contains(routed.output, "store-runner: listed=4") {
		t.Fatal("ledger exposed private text or did not appear on JSON stdout")
	}
	if !strings.Contains(data, "benchmark BenchmarkUnselected: not run\n") {
		t.Fatal("ledger omitted the listed benchmark")
	}
	workerRow := regexp.MustCompile(`(?m)^worker 0: wall=[^ ]+ exit=0 names=TestAlpha,TestBravo,TestDelta,TestEcho$`)
	if !workerRow.MatchString(data) {
		t.Fatal("ledger omitted the worker names, wall time or exit status")
	}
}

func TestExecLedgerNamesExplicitRoute(t *testing.T) {
	f := newProcessFixture(t)
	f.route = "example.com/storefixture/internal/one"
	const fatal = "file ledger did not name the explicit route only in the file"
	routed := f.goTest(true, fixtureOne, "-json")
	data := readProcessFile(t, f.ledger, fatal)
	header := "package " + f.route + "\n"
	if !routed.packageStatus(0, f.route) || !bytes.HasPrefix(data, []byte(header)) || routed.hasOutput(header) {
		t.Fatal(fatal)
	}
}

func TestExecLedgerLeavesNoTemporaryFile(t *testing.T) {
	f := newProcessFixture(t)
	f.pair(t, 0, 0, "ledger publication changed package status")
	files, err := os.ReadDir(filepath.Dir(f.ledger))
	if err != nil || len(files) != 1 || files[0].Name() != filepath.Base(f.ledger) {
		t.Fatal("publishing ledger left a neighboring temporary file")
	}
}

func TestExecOneListedTest(t *testing.T) {
	f := newProcessFixture(t)
	f.route = "example.com/storefixture/internal/one"
	f.pairPackage(t, fixtureOne, f.route, 0, 0, "package with one test did not run")
	data := readProcessFile(t, f.ledger, "one-test package did not leave a ledger")
	if !bytes.Contains(data, []byte("listed=1 pass=1 skip=0 fail=0")) {
		t.Fatal("one-test package lost its sole result")
	}
}

func TestExecEdgeListedName(t *testing.T) {
	f := newProcessFixture(t)
	f.route = "example.com/storefixture/internal/one"
	routed := f.pairPackage(t, fixtureOne, f.route, 0, 0, "package with an edge list name did not run", "-json")
	if !routed.hasEvent("pass", f.route, "Test世界_９") {
		t.Fatal("routed worker did not select the edge list name")
	}
}

func TestExecSingleCoverageBlock(t *testing.T) {
	f := newProcessFixture(t)
	f.route = "example.com/storefixture/internal/one"
	profile := filepath.Join(filepath.Dir(f.ledger), "one.cover")
	f.pairPackage(t, fixtureOne, f.route, 0, 0, "coverage with one block refused the package", "-coverprofile="+profile)
	data := readProcessFile(t, profile, "single coverage block left no profile")
	parsed, err := ParseProfile(data)
	if err != nil || len(parsed.Blocks) != 1 || parsed.Percentage() != "100.0" {
		t.Fatal("one-block profile lost its statement or coverage percentage")
	}
}

type recordedFixtureInvocation struct {
	Arguments []string
	CoverDir  string
	Started   time.Time
}

func (f *processFixture) recordIn(dir string) {
	f.env = append(f.env, "STORE_FIXTURE_INVOCATIONS="+dir)
}

func readInvocation(t *testing.T, dir, role, fatal string) recordedFixtureInvocation {
	t.Helper()
	var recorded recordedFixtureInvocation
	if err := json.Unmarshal(readProcessFile(t, filepath.Join(dir, role+".json"), fatal), &recorded); err != nil {
		t.Fatal(fatal)
	}
	return recorded
}

func TestExecCoverDirectories(t *testing.T) {
	f := newProcessFixture(t)
	dir := t.TempDir()
	plain := f.goTest(false, fixtureStore, "-coverprofile="+filepath.Join(t.TempDir(), "plain.cover"))
	f.recordIn(dir)
	routed := f.goTest(true, fixtureStore, "-coverprofile="+filepath.Join(t.TempDir(), "routed.cover"))
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(0, fixtureRoute) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal("coverage-dir comparison did not pass")
	}
	dirs := make(map[string]bool)
	for _, role := range []string{"list", "denominator", "worker"} {
		r := readInvocation(t, dir, role, "coverage run did not record exactly one invocation per role")
		if r.CoverDir == "" || dirs[r.CoverDir] {
			t.Fatal("list, denominator and worker shared a coverage directory")
		}
		dirs[r.CoverDir] = true
		if role == "worker" && !strings.Contains(strings.Join(r.Arguments, " "), "-test.gocoverdir="+r.CoverDir) {
			t.Fatal("worker coverage flag and environment selected different directories")
		}
	}
	f.checkScratch(t, "coverage run left scratch files")
}

func TestExecProfileMatchesWorkerBytes(t *testing.T) {
	f := newProcessFixture(t)
	dir := t.TempDir()
	profile := filepath.Join(dir, "cmdgo.cover")
	f.env = append(f.env, "STORE_FIXTURE_PROFILE="+filepath.Join(dir, "worker.cover"))
	f.pair(t, 0, 0, "profile publication changed the package result", "-covermode=atomic", "-coverprofile="+profile)
	emitted := readProcessFile(t, profile, "cmd/go did not receive a profile")
	worker := readProcessFile(t, filepath.Join(dir, "worker.cover"), "worker profile snapshot missing")
	if !bytes.Equal(emitted, worker) {
		t.Fatal("cmd/go profile was not byte-identical to worker profile")
	}
}

func blockHit(t *testing.T, data []byte, filename string) uint64 {
	t.Helper()
	p, err := ParseProfile(data)
	if err != nil {
		t.Fatal("parse the routed fixture profile")
	}
	for _, b := range p.Blocks {
		if strings.Contains(b.Span, "/"+filename+":") {
			return b.Count
		}
	}
	t.Fatal("fixture profile is missing the expected block")
	return 0
}

func TestExecInitCoverageCountsOnce(t *testing.T) {
	f := newProcessFixture(t)
	profile := filepath.Join(t.TempDir(), "init.cover")
	f.pair(t, 0, 0, "init coverage changed package result", "-covermode=count", "-coverprofile="+profile)
	if blockHit(t, readProcessFile(t, profile, "init profile missing"), "init.go") != 1 {
		t.Fatal("init coverage included the list or denominator run")
	}
}

func TestExecReexecChildCoverage(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("child-cover")
	profile := filepath.Join(t.TempDir(), "child.cover")
	f.pair(t, 0, 0, "coverage re-exec changed package result", "-covermode=atomic", "-coverprofile="+profile)
	if blockHit(t, readProcessFile(t, profile, "child profile missing"), "child.go") != 1 {
		t.Fatal("worker coverage omitted the re-exec child")
	}
}

func TestExecAcceptedGoFlags(t *testing.T) {
	f := newProcessFixture(t)
	dir := t.TempDir()
	plain := f.goTest(false, fixtureStore, "-json", "-count", "1", "-timeout", "0", "-shuffle", "7", "-coverprofile", filepath.Join(dir, "plain.cover"))
	f.recordIn(dir)
	routed := f.goTest(true, fixtureStore, "-json", "-count", "1", "-timeout", "0", "-shuffle", "7", "-coverprofile", filepath.Join(dir, "routed.cover"))
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(0, fixtureRoute) {
		routed.log(t, "routed")
		t.Fatal("routed run refused accepted cmd/go flag spellings")
	}
	invocation := readInvocation(t, dir, "worker", "accepted flags did not reach one worker")
	args := strings.Join(invocation.Arguments, " ")
	for _, want := range []string{
		"-test.paniconexit0", "-test.v=test2json",
		"-test.count=1", "-test.shuffle=7", "-test.coverprofile=", "-test.gocoverdir=",
	} {
		if !strings.Contains(args, want) {
			t.Logf("missing worker argument %q", want)
			t.Fatal("worker lost an accepted flag")
		}
	}
	for _, arg := range invocation.Arguments {
		if flag, _, _ := strings.Cut(arg, "="); flag == "-test.run" {
			t.Fatal("worker selected tests despite owning the whole list")
		}
		if value, ok := strings.CutPrefix(arg, "-test.timeout="); ok {
			if timeout, err := time.ParseDuration(value); err != nil || timeout != 0 {
				t.Fatal("worker treated the accepted zero timeout as finite")
			}
		}
	}
	f.checkScratch(t, "accepted Go flags left scratch files")
}

func TestExecDeadlineIncludesList(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("list-slow")
	dir := t.TempDir()
	plain := f.goTest(false, fixtureStore, "-timeout=2s")
	f.recordIn(dir)
	routed := f.goTest(true, fixtureStore, "-timeout=2s")
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(0, fixtureRoute) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal("worker did not pass inside the shared deadline")
	}
	invocation := readInvocation(t, dir, "worker", "deadline run did not record the worker")
	for _, arg := range invocation.Arguments {
		value, ok := strings.CutPrefix(arg, "-test.timeout=")
		if !ok {
			continue
		}
		remaining, err := time.ParseDuration(value)
		if err == nil && remaining > 0 && remaining <= 2*time.Second-350*time.Millisecond {
			f.checkScratch(t, "deadline run left scratch files")
			return
		}
	}
	t.Fatal("worker timeout did not deduct the elapsed list run")
}

func TestExecWindowsUnsupported(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("NOT RUN native Windows runner requires Windows")
	}
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	output, err := exec.CommandContext(ctx, processRunner(t), "unused.test").CombinedOutput()
	r := completedProcess(output, err)
	if r.status != 2 || strings.TrimSpace(r.output) != "store-runner: -exec is unsupported on windows" {
		t.Fatal("Windows runner did not return its fixed unsupported diagnostic and status")
	}
}
