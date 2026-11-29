//go:build !windows

package main

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	framesDir    = "./internal/frames"
	framesImport = "example.com/storefixture/internal/frames"
)

func newFramesFixture(t *testing.T, scenario string) *processFixture {
	t.Helper()
	f := newProcessFixture(t)
	f.route = framesImport
	f.scenario(scenario)
	return f
}

func TestExecRendersParallelFailureFrames(t *testing.T) {
	const fatal = "parallel failure frames were lost, printed for a passing test, or reordered"
	f := newFramesFixture(t, "parallel-frames")
	// All three tests synchronize while parallel, so reserve three slots.
	f.env = append(f.env, "GOMAXPROCS=3")
	capture := captureFrameConverter(t, f, fatal)
	routed := f.goTest(true, framesDir)
	if !routed.packageStatus(1, framesImport) || strings.Contains(routed.output, "\x16") ||
		strings.Contains(routed.output, "TestFramePass") || strings.Contains(routed.output, "fixture passing output") {
		routed.log(t, "routed")
		t.Fatal(fatal)
	}

	events, err := ParseEvents(readProcessFile(t, capture, fatal))
	if err != nil {
		t.Fatal(fatal)
	}
	var ordered strings.Builder
	for _, event := range events {
		if event.Action == "output" && (event.Test == "TestFrameLeft" || event.Test == "TestFrameRight") {
			ordered.WriteString(event.Output)
		}
	}
	block := ordered.String()
	// test2json uses === NAME to update attribution and emits === CONT.
	for _, name := range []string{"TestFrameLeft", "TestFrameRight"} {
		for _, frame := range []string{"=== RUN   ", "=== PAUSE ", "=== CONT  ", "--- FAIL: "} {
			if !strings.Contains(block, frame+name) {
				t.Fatal(fatal)
			}
		}
	}
	first := strings.Index(block, "fixture left first")
	middle := strings.Index(block, "fixture right")
	last := strings.Index(block, "fixture left last")
	var replay strings.Builder
	for line := range strings.SplitAfterSeq(routed.output, "\n") {
		if !strings.HasPrefix(line, "=== NAME  ") {
			replay.WriteString(line)
		}
	}
	if first < 0 || middle <= first || last <= middle || !strings.Contains(replay.String(), block) {
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func captureFrameConverter(t *testing.T, f *processFixture, fatal string) string {
	t.Helper()
	tee, err := exec.LookPath("tee")
	if err != nil {
		t.Fatal(fatal)
	}
	capture := filepath.Join(t.TempDir(), "converter.json")
	f.env = append(f.env, "STORE_FIXTURE_REAL_CONVERTER="+fixtureConverterPath(t, fatal),
		"STORE_FIXTURE_TEE="+tee, "STORE_FIXTURE_CONVERTER_CAPTURE="+capture)
	setConverter(t, f, `#!/bin/sh
"$STORE_FIXTURE_REAL_CONVERTER" "$@" | "$STORE_FIXTURE_TEE" "$STORE_FIXTURE_CONVERTER_CAPTURE"
`, fatal)
	return capture
}

func TestExecRendersRunningTestFramesAtPanic(t *testing.T) {
	const fatal = "a test without a result at panic lost its frame or output"
	f := newFramesFixture(t, "real-panic")
	result := f.goTest(true, framesDir)
	if !result.packageStatus(1, framesImport) ||
		!strings.Contains(result.output, "=== RUN   TestFrameLeft\nfixture before panic\n") ||
		strings.Contains(result.output, "--- FAIL: TestFrameLeft") {
		result.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecRendersParentFramesWithoutPassingOrSkippedSubtests(t *testing.T) {
	const fatal = "failing parent frames were lost or included passing or skipped subtest output"
	f := newFramesFixture(t, "subtest-frames")
	result := f.goTest(true, framesDir)
	if !result.packageStatus(1, framesImport) ||
		!strings.Contains(result.output, "=== RUN   TestFrameLeft\n") ||
		!strings.Contains(result.output, "--- FAIL: TestFrameLeft (") ||
		!strings.Contains(result.output, "fixture failing parent output") ||
		strings.Contains(result.output, "TestFrameLeft/passes") ||
		strings.Contains(result.output, "TestFrameLeft/skips") ||
		strings.Contains(result.output, "fixture passing subtest output") ||
		strings.Contains(result.output, "fixture skipped subtest output") {
		result.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecRenderedOutputRemovesFrameMarker(t *testing.T) {
	const fatal = "a retained frame was rendered with its marker byte"
	renderer, err := newFailureRenderer(t.TempDir())
	if err != nil {
		t.Fatal(fatal)
	}
	t.Cleanup(func() { _ = renderer.file.Close() })
	renderer.observe(Event{Action: "output", Test: "TestFrameLeft", OutputType: "frame", Output: "\x16=== RUN   TestFrameLeft\n"})
	var rendered strings.Builder
	if err := renderer.render(context.Background(), &rendered, ""); err != nil || rendered.String() != "=== NAME  TestFrameLeft\n=== RUN   TestFrameLeft\n" {
		t.Fatal(fatal)
	}
}

func TestExecRetainsTestLinesMatchingPackageClosingFrame(t *testing.T) {
	const fatal = "replay lost a test-owned closing-shaped line or duplicated the package closing frame"
	f := newFramesFixture(t, "closing-frames")
	plain := f.goTest(false, framesDir)
	capture := captureFrameConverter(t, f, fatal)
	routed := f.goTest(true, framesDir)
	prefix := "FAIL\t" + framesImport + "\t"
	for _, result := range []fixtureResult{plain, routed} {
		var lines []string
		for line := range strings.SplitSeq(result.output, "\n") {
			if strings.HasPrefix(line, prefix) {
				lines = append(lines, line)
			}
		}
		if !result.packageStatus(1, framesImport) || len(lines) != 101 {
			result.log(t, "package closing output")
			t.Fatal(fatal)
		}
		for ms := range 100 {
			if lines[ms] != fmt.Sprintf("%s0.%03ds", prefix, ms) {
				result.log(t, "package closing output")
				t.Fatal(fatal)
			}
		}
	}
	events, err := ParseEvents(readProcessFile(t, capture, fatal))
	if err != nil || len(events) < 2 {
		t.Fatal(fatal)
	}
	closing := events[len(events)-2]
	if closing.Action != "output" || closing.Test != "" || closing.OutputType != "frame" ||
		!strings.HasPrefix(closing.Output, prefix) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecConverterReceivesPassingPackageClosingRecord(t *testing.T) {
	const fatal = "the passing package's closing record was absent from the converter stream"
	f := newFramesFixture(t, "")
	plain := f.goTest(false, framesDir)
	capture := captureFrameConverter(t, f, fatal)
	routed := f.goTest(true, framesDir)
	events, err := ParseEvents(readProcessFile(t, capture, fatal))
	if !plain.packageStatus(0, framesImport) || !routed.packageStatus(0, framesImport) || err != nil || len(events) < 2 {
		t.Fatal(fatal)
	}
	closing, result := events[len(events)-2], events[len(events)-1]
	if result.Action != "pass" || result.Test != "" || closing.Action != "output" || closing.Test != "" ||
		!strings.HasPrefix(closing.Output, "ok  \t"+framesImport+"\t") {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecReplaysEarlierPackageFrameMatchingClosing(t *testing.T) {
	const fatal = "an earlier package frame vanished because it matched the footer"
	renderer, err := newFailureRenderer(t.TempDir())
	if err != nil {
		t.Fatal(fatal)
	}
	t.Cleanup(func() { _ = renderer.file.Close() })
	const closing = "FAIL\texample.test/fixture\t0.010s\n"
	frame := Event{Action: "output", OutputType: "frame", Output: closing}
	renderer.observe(frame)
	renderer.observe(Event{Action: "output", Output: "package diagnostic\n"})
	renderer.observe(frame)
	renderer.observe(Event{Action: "fail"})
	var rendered strings.Builder
	if err := renderer.render(context.Background(), &rendered, closing); err != nil ||
		rendered.String() != closing+"package diagnostic\n" {
		t.Fatal(fatal)
	}
}

func TestExecReplaysPackageDiagnosticMatchingClosing(t *testing.T) {
	const fatal = "a package diagnostic in the footer position vanished despite its distinct kind"
	renderer, err := newFailureRenderer(t.TempDir())
	if err != nil {
		t.Fatal(fatal)
	}
	t.Cleanup(func() { _ = renderer.file.Close() })
	const closing = "FAIL\texample.test/fixture\t0.010s\n"
	renderer.observe(Event{Action: "output", OutputType: "error", Output: closing})
	renderer.observe(Event{Action: "fail"})
	var rendered strings.Builder
	if err := renderer.render(context.Background(), &rendered, closing); err != nil || rendered.String() != closing {
		t.Fatal(fatal)
	}
}

func TestExecProtectsTestFramesAtPackageResultPosition(t *testing.T) {
	const fatal = "an output frame naming a test was mistaken for a package closing frame"
	renderer, err := newFailureRenderer(t.TempDir())
	if err != nil {
		t.Fatal(fatal)
	}
	t.Cleanup(func() { _ = renderer.file.Close() })
	const closing = "FAIL\texample.test/fixture\t0.010s\n"
	renderer.observe(Event{Action: "output", Test: "TestFrameLeft", OutputType: "frame", Output: closing})
	renderer.observe(Event{Action: "fail"})
	var rendered strings.Builder
	if err := renderer.render(context.Background(), &rendered, closing); err != nil ||
		rendered.String() != "=== NAME  TestFrameLeft\n"+closing {
		t.Fatal(fatal)
	}
}

func TestExecPrintedPanicDoesNotProduceObservation(t *testing.T) {
	checkRuntimeObservation(t, "printed-panic", "panic: fixture printed panic", "worker reported a panic", "1",
		"exit status 1 and printed panic text produced a panic observation")
}

func TestExecRealPanicProducesObservation(t *testing.T) {
	checkRuntimeObservation(t, "real-panic", "panic: fixture real panic", "worker reported a panic", "2",
		"exit status 2 and a real panic lost its panic observation")
}

func TestExecPrintedTimeoutDoesNotProduceObservation(t *testing.T) {
	checkRuntimeObservation(t, "printed-timeout", "panic: test timed out after fixture printed timeout", "worker reported a test timeout", "1",
		"exit status 1 and printed timeout text produced a timeout observation")
}

func TestExecRealTimeoutProducesObservation(t *testing.T) {
	checkRuntimeObservation(t, "real-timeout", "panic: test timed out after ", "worker reported a test timeout", "2",
		"exit status 2 and a real timeout lost its timeout observation", "-timeout=2s")
}

func checkRuntimeObservation(t *testing.T, scenario, line, observation, status, fatal string, flags ...string) {
	t.Helper()
	f := newFramesFixture(t, scenario)
	result := f.goTest(true, framesDir, flags...)
	ledger := string(readProcessFile(t, f.ledger, fatal))
	diagnostic := "store-runner: FAIL " + observation + "\n"
	if status == "1" {
		diagnostic = "store-runner: FAIL worker reported a "
	}
	observed := strings.Contains(result.output, diagnostic)
	if !result.packageStatus(1, framesImport) || !strings.Contains(ledger, " exit="+status+" names=") ||
		!strings.Contains(result.output, "\n"+line) || observed != (status == "2") {
		result.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}
