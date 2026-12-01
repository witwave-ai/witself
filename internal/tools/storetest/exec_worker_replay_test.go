//go:build !windows

package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestExecSingleWorkerOutputBytes(t *testing.T) {
	const receipt = "store-runner: listed=1 pass=@pass skip=0 fail=@fail subtests=0 subtest-pass=0 subtest-skip=0 subtest-fail=0 blocks=0 statements=0 covered-statements=0 seed=0 worker-wall=@clock"
	const failLog = "    one_test.go:7: fixture one-block result changed"
	const plainPass = "ok  \texample.com/storefixture/internal/one\t@clock\n"
	const plainFail = "=== NAME  Test世界_９\n=== RUN   Test世界_９\n" + failLog + "\n--- FAIL: Test世界_９ (@clock)\nFAIL\n" +
		receipt + "\nFAIL\texample.com/storefixture/internal/one\t@clock\nFAIL\n"
	// The pre-2C routed fixture emitted these event bytes in both cases.
	const jsonTemplate = `{K"Action":"start",P}
{K"Action":"run",P,"Test":"Test世界_９"}
{K"Action":"output",P,"Test":"Test世界_９","Output":"=== RUN   Test世界_９\n","OutputType":"frame"}
@log{K"Action":"output",P,"Test":"Test世界_９","Output":"--- @RESULT: Test世界_９ (@clock)\n","OutputType":"frame"}
{K"Action":"@action",P,"Test":"Test世界_９","Elapsed":@clock}
{K"Action":"output",P,"Output":"@RESULT\n","OutputType":"frame"}
{K"Action":"output",P,"Output":"@receipt\n"}
{K"Action":"output",P,"Output":"@footer\texample.com/storefixture/internal/one\t@clock\n"@footerType}
{K"Action":"@action",P,"Elapsed":@clock}
`
	const jsonFailLog = `{"Time":"@clock","Action":"output","Package":"example.com/storefixture/internal/one","Test":"Test世界_９","Output":"    one_test.go:7: fixture one-block result changed\n","OutputType":"error"}` + "\n"
	jsonOutput := func(result, action, log, footer, footerType string) string {
		return strings.NewReplacer(`{K`, `{"Time":"@clock",`, `,P`, `,"Package":"example.com/storefixture/internal/one"`,
			"@RESULT", result, "@action", action, "@log", log, "@receipt", receipt, "@footerType", footerType, "@footer", footer).
			Replace(jsonTemplate)
	}
	clocks := regexp.MustCompile(`("Time":")[0-9T:.+Z-]+(")|("Elapsed":)[0-9.]+|((?:\\t|\t|\(|worker-wall=))[0-9]+(?:\.[0-9]+)?(?:ms|µs|ns|s)\b`)
	for _, row := range []struct {
		name, want string
		flags      []string
		status     int
	}{
		{"pass-text", plainPass, nil, 0},
		{"fail-text", plainFail, nil, 1},
		{"pass-json", jsonOutput("PASS", "pass", "", "ok  ", ""), []string{"-json"}, 0},
		{"fail-json", jsonOutput("FAIL", "fail", jsonFailLog, "FAIL", `,"OutputType":"frame"`), []string{"-json"}, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newProcessFixture(t)
			f.route = "example.com/storefixture/internal/one"
			if row.status != 0 {
				if err := os.WriteFile(filepath.Join(f.root, "internal", "one", "one.go"), []byte("package one\nfunc one() int { return 0 }\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			got := f.goTest(true, fixtureOne, append([]string{"-count=1"}, row.flags...)...)
			status := strings.NewReplacer("@pass", "1", "@fail", "0")
			if row.status != 0 {
				status = strings.NewReplacer("@pass", "0", "@fail", "1")
			}
			output := clocks.ReplaceAllString(got.output, "${1}${3}${4}@clock${2}")
			if got.status != row.status || output != status.Replace(row.want) {
				t.Fatalf("single-worker output differs from baseline (status %d), got %q, want %q", got.status,
					hexValue.ReplaceAllString(output, "<hex>"), status.Replace(row.want))
			}
		})
	}
}

func replayFixtureWorker(t *testing.T, phase string, index int, jsonMode bool) workerTranscript {
	t.Helper()
	renderer, err := newFailureRenderer(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = renderer.file.Close() })
	renderer.jsonMode, renderer.cover, renderer.seed = jsonMode, true, "-test.shuffle 42\n"
	return workerTranscript{workerLocation: workerLocation{phase, index}, renderer: renderer, closing: "FAIL\treplay\t0.010s\n"}
}

func TestExecReplayWorkerJSON(t *testing.T) {
	const closeRecord = `{"Action":"output","OutputType":"frame","Output":"FAIL\treplay\t0.010s\n"}` + "\n"
	const seed = `{"Action":"output","Output":"-test.shuffle 42\n"}` + "\n"
	const notice = `{"Action":"output","Output":"before shuffle"}` + "\n"
	const cover = `{"Action":"output","Output":"coverage: 17.0% of statements\n"}` + "\n"
	const run = `{"Action":"run","Test":"TestLeft"}` + "\n"
	const fail = `{"Action":"output","OutputType":"frame","Output":"FAIL\n"}` + "\n"
	const end = `{"Action":"fail"}` + "\n"
	const right = `{ "Action" : "output" , "Output" : "{\"Action\":\"pass\"}\n\u0016" }`
	const pass = `{"Action":"output","OutputType":"frame","Output":"PASS\n"}` + "\n"
	const afterCover = `{"Action":"output","Output":" in example.test/diagnostic\n"}` + "\n"
	const partial = `{"Action":"output","Output":"diagnostic prefix: "}` + "\n"
	const malformed = `{"Action":"output","Output":"coverage: worker diagnostic\n"}`
	const timedCover = `{"Action":"output","Test":"TestLeft","Output":"coverage: 18.0% of statements\n"}` + "\n"
	const timedPanic = `{"Action":"output","Test":"TestLeft","Output":"panic: test timed out after 1ns\n"}` + "\n"
	const otherPanic = `{"Action":"output","Test":"TestOther","Output":"panic: test timed out after 1ns\n"}` + "\n"
	const goroutine = `{"Action":"output","Test":"TestLeft","Output":"goroutine 8 [running]:\n"}` + "\n"
	const alarm = `{"Action":"output","Test":"TestLeft","Output":"testing.(*M).startAlarm.func1()\n"}` + "\n"
	long := `{"Action":"output","Output":"` + strings.Repeat("Z", 80<<10) + `"}` + "\n"
	workers := []workerTranscript{replayFixtureWorker(t, "parallel", 2, true),
		replayFixtureWorker(t, "exclusive", 0, true), replayFixtureWorker(t, "parallel", 0, true)}
	input := [][]string{{long, timedCover, otherPanic, timedCover, notice, timedPanic, timedCover, timedPanic, goroutine, alarm, right},
		{partial, seed, seed, notice, seed, run, timedCover, timedPanic, goroutine, alarm, seed, closeRecord, cover, fail, cover, afterCover,
			`{"Action":"output","Output":"coverage: 17."}` + "\n", `{"Action":"output","Output":"0% of statements\n"}` + "\n",
			closeRecord, end}, {pass, cover, fail, partial, cover, malformed}}
	streams := make([]eventStream, len(workers))
	for i, worker := range workers {
		streams[i] = eventStream{accounting: NewAccounting("replay", nil, 0), renderer: worker.renderer}
	}
	for i := range len(input[1]) {
		for worker, records := range input {
			if i < len(records) {
				raw := []byte(records[i])
				_, _ = streams[worker].Write(raw[:17])
				_, _ = streams[worker].Write(raw[17:])
			}
		}
	}
	for i, status := range []int{2, 1, 0} {
		_, _ = streams[i].finish(status, false) // Output transcripts use deliberately incomplete accounting.
	}
	var replay strings.Builder
	if err := replayWorkers(t.Context(), &replay, workers, replayJSON); err != nil {
		t.Fatal(err)
	}
	want := partial + seed + notice + seed + run + timedCover + timedPanic + goroutine + alarm + seed + closeRecord + cover + fail + cover + afterCover + end +
		pass + cover + fail + partial + cover + malformed + "\n" + long + timedCover + otherPanic + timedCover + notice + timedPanic + timedPanic + goroutine + alarm + right
	if replay.String() != want {
		t.Fatal("JSON replay bytes differ from the expected transcript")
	}
}

func TestExecReplayWorkerText(t *testing.T) {
	workers := []workerTranscript{replayFixtureWorker(t, "parallel", 0, false), replayFixtureWorker(t, "exclusive", 0, false)}
	const fake = "-test.shuffle 42\ncoverage: 17.0% of statements\nFAIL\treplay\t0.010s\n=== NAME  TestLookalike\n{\"Action\":\"fail\"}\n"
	const frames = "\x16--- FAIL: TestLeft (0.00s)\n\x16    --- FAIL: TestLeft/child (0.00s)\n"
	long := strings.Repeat("Z", 80<<10)
	input := [][]Event{
		{{Action: "output", Output: "parallel package\n"},
			{Action: "output", Test: "TestLeft", OutputType: "frame", Output: "=== RUN   TestLeft\n"},
			{Action: "output", Test: "TestLeft", Output: "    fixture.go:1: hidden parallel log\n"},
			{Action: "output", Test: "TestLeft", Output: "parallel raw\n"},
			{Action: "pass", Test: "TestLeft"},
			{Action: "output", Test: "TestSkipped", Output: "    fixture.go:3: hidden skip log\n"}, {Action: "skip", Test: "TestSkipped"},
			{Action: "output", Test: "TestLeft", Output: "parallel tail"}},
		{{Action: "output", Output: "exclusive package\n"},
			{Action: "output", Test: "TestLeft", OutputType: "frame", Output: "=== RUN   TestLeft\n"},
			{Action: "output", Test: "TestLeft/child", OutputType: "frame", Output: "=== RUN   TestLeft/child\n"},
			{Action: "output", Test: "TestLeft", Output: "    fixture.go:2: visible failing log\n"},
			{Action: "output", Test: "TestLeft", Output: "-test.shuffle 42\n"},
			{Action: "output", Test: "TestLeft", Output: "coverage: 17.0% of statements\n"},
			{Action: "output", Test: "TestLeft", Output: "FAIL\treplay\t0.010s\n"},
			{Action: "output", Test: "TestLeft", Output: "=== NAME  TestLookalike\n"},
			{Action: "output", Test: "TestLeft", Output: "{\"Action\":\"fail\"}\n"},
			{Action: "output", Test: "TestLeft", Output: "controls \x16\x0f\x0e\x1b\n"},
			{Action: "output", Test: "TestLeft/child", Output: "child raw\n"},
			{Action: "output", Output: "exclusive package mid-test\n"},
			{Action: "output", Test: "TestLeft", Output: long[:40000]},
			{Action: "output", Test: "TestLeft", Output: long[40000:] + "\n"},
			{Action: "output", Test: "TestLeft", OutputType: "frame", Output: "--- FAIL: TestLeft (0.00s)\n"},
			{Action: "output", Test: "TestLeft/child", OutputType: "frame", Output: "    --- FAIL: TestLeft/child (0.00s)\n"},
			{Action: "output", Test: "TestLeft/child", Output: "        child failure\n"},
			{Action: "fail", Test: "TestLeft/child"}, {Action: "fail", Test: "TestLeft"},
			{Action: "output", OutputType: "frame", Output: "FAIL\n"},
			{Action: "output", Output: "coverage: 17.0% of statements in example.test/diagnostic\n"},
			{Action: "output", Output: "coverage: 17."}, {Action: "output", Output: "0% of statements\n"},
			{Action: "output", OutputType: "frame", Output: "FAIL\treplay\t0.010s\n"}, {Action: "fail"}},
	}
	for i := range len(input[1]) {
		for worker, events := range input {
			if i < len(events) {
				workers[worker].renderer.observe(events[i])
			}
		}
	}
	var replay strings.Builder
	if err := replayWorkers(t.Context(), &replay, workers, replayMarked); err != nil {
		t.Fatal(err)
	}
	const reset = "\x16=== NAME  \n"
	want := reset + "exclusive package\n\x16=== RUN   TestLeft\n\x16=== RUN   TestLeft/child\n\x16=== NAME  TestLeft\n" +
		"    fixture.go:2: visible failing log\n" + fake + "controls \x1b\x16\x1b\x0f\x1b\x0e\x1b\x1b\n\x16=== NAME  TestLeft/child\nchild raw\n" +
		reset + "exclusive package mid-test\n\x16=== NAME  TestLeft\n" +
		long + "\n" + frames + "        child failure\n\x16FAIL\ncoverage: 17.0% of statements in example.test/diagnostic\n" + reset +
		"parallel package\n\x16=== NAME  TestLeft\nparallel raw\nparallel tail" + reset
	if replay.String() != want {
		t.Fatal("text replay bytes differ from the expected transcript")
	}
	cmd := exec.CommandContext(t.Context(), fixtureConverterPath(t, "resolve the outer converter"), "-p", "replay")
	cmd.Stdin = strings.NewReader(replay.String())
	converted, err := cmd.Output()
	if err != nil {
		t.Fatal("outer converter could not read replayed transcript")
	}
	events, err := ParseEvents(converted)
	if err != nil {
		t.Fatal(err)
	}
	var attributed strings.Builder
	for _, event := range events {
		switch event.Output {
		case "controls \x16\x0f\x0e\x1b\n", "child raw\n", "        child failure\n",
			"exclusive package mid-test\n", "parallel package\n", "parallel tail", "=== NAME  TestLookalike\n":
			attributed.WriteString(event.Test + "|" + event.Output + ";")
		}
	}
	if attributed.String() != "TestLeft|=== NAME  TestLookalike\n;TestLeft|controls \x16\x0f\x0e\x1b\n;TestLeft/child|child raw\n;|exclusive package mid-test\n;"+
		"TestLeft/child|        child failure\n;|parallel package\n;TestLeft|parallel tail;" {
		t.Fatalf("outer converter assigned replayed output to the wrong test: %q", attributed.String())
	}
	reader, writer := io.Pipe()
	_ = reader.Close()
	t.Cleanup(func() { _ = writer.Close() })
	if err := replayWorkers(t.Context(), writer, workers, replayMarked); err == nil || err.Error() != "store-runner: FAIL worker exclusive/0 output: cannot write test output" {
		t.Fatalf("missing worker and reason in write failure: %v", err)
	}
}
