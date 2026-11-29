//go:build !windows

package main

import (
	"strings"
	"testing"
)

func TestExecNonVerboseFailureReplay(t *testing.T) {
	const failingPrintFatal = "failing parallel print attributed to a passing test did not match plain go test"
	f := newFramesFixture(t, "nonverbose-replay")
	capture := captureFrameConverter(t, f, failingPrintFatal)
	plain := f.goTest(false, framesDir)
	routed := f.goTest(true, framesDir)
	f.checkScratch(t, "non-verbose replay left scratch files")

	check := func(t *testing.T, wantCount int, fatal string, lines ...string) {
		t.Helper()
		for _, result := range []fixtureResult{plain, routed} {
			if !result.packageStatus(1, framesImport) {
				result.log(t, "fixture package")
				t.Fatal(fatal)
			}
			for _, line := range lines {
				if strings.Count(result.output, line+"\n") != wantCount {
					result.log(t, "fixture package")
					t.Fatal(fatal)
				}
			}
		}
	}
	t.Run("failing_parallel_print", func(t *testing.T) {
		const line = "fixture failing parallel plain print"
		events, err := ParseEvents(readProcessFile(t, capture, failingPrintFatal))
		if err != nil {
			t.Fatal(failingPrintFatal)
		}
		for _, event := range events {
			if event.Action == "output" && event.Test == "TestFramePass" && event.Output == line+"\n" {
				check(t, 1, failingPrintFatal, line)
				return
			}
		}
		t.Fatal(failingPrintFatal)
	})
	t.Run("passing_multiline_log", func(t *testing.T) {
		const fatal = "passing test's three log lines were not all suppressed as in plain go test"
		check(t, 0, fatal, "fixture passing log source", "fixture passing log continuation one", "fixture passing log continuation two")
	})
	t.Run("passing_plain_print", func(t *testing.T) {
		const fatal = "passing test's plain print did not match plain go test in a failing package"
		check(t, 1, fatal, "fixture passing parallel plain print")
	})
	t.Run("failing_multiline_log", func(t *testing.T) {
		const fatal = "failing test's three log lines did not all match plain go test"
		check(t, 1, fatal, "fixture failing log source", "fixture failing log continuation one", "fixture failing log continuation two")
	})
}
