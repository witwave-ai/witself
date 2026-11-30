//go:build !windows

package main

import (
	"regexp"
	"strings"
	"testing"
)

func TestExecLiteralMarkerRenderLimit(t *testing.T) {
	const fatal = "failure replay at the literal marker limit lost the test failure or a line fragment"
	plain, routed := checkReplayLimit(t, "literal-marker-limit", "fixture marker failure", fatal)
	const left, right = "fixture marker left", "fixture marker right"
	leftAt, rightAt := strings.Index(routed, left), strings.Index(routed, right)
	if !strings.Contains(plain, left+"\x16"+right+"\n") || leftAt < 0 || rightAt < leftAt+len(left) {
		t.Fatal(fatal)
	}
}

func TestExecParallelRawContinuationLimit(t *testing.T) {
	const fatal = "an ambiguous continuation hid the failed test or its failure message"
	checkReplayLimit(t, "parallel-raw-continuation-limit", "fixture ambiguous print failure", fatal)
}

func TestExecParallelRawLocationLimit(t *testing.T) {
	const fatal = "an ambiguous source location hid the failed test or its failure message"
	checkReplayLimit(t, "parallel-raw-location-limit", "fixture ambiguous print failure", fatal)
}

func checkReplayLimit(t *testing.T, scenario, failure, fatal string) (plain, routed string) {
	t.Helper()
	f := newFramesFixture(t, scenario)
	f.execOptions = []string{"-route", f.route, "-converter", fixtureConverterPath(t, fatal)}
	plainResult, routedResult := f.goTest(false, framesDir), f.goTest(true, framesDir)
	source := regexp.MustCompile(`(?m)^    frames_test\.go:[0-9]+: ` + regexp.QuoteMeta(failure) + `$`)
	for _, result := range []fixtureResult{plainResult, routedResult} {
		if !result.packageStatus(1, framesImport) || !strings.Contains(result.output, "--- FAIL: TestFrameLeft (") ||
			!source.MatchString(result.output) {
			result.log(t, "fixture package")
			t.Fatal(fatal)
		}
	}
	f.checkScratch(t, fatal)
	return plainResult.output, routedResult.output
}
