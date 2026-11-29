//go:build !windows

package main

import (
	"slices"
	"strings"
	"testing"
)

func TestExecShowsBootstrapNewlineBeforeRefusal(t *testing.T) {
	const fatal = "unterminated bootstrap output joined the fixed refusal line"
	f := newProcessFixture(t)
	f.scenario("f3-bootstrap-no-newline")
	routed := f.pair(t, 0, 1, fatal)
	const want = "fixture unterminated bootstrap output\nstore-runner: FAIL list: test binary exited 4\n"
	if !strings.Contains(routed.output, want) {
		t.Fatal(fatal)
	}
}

func TestExecListStderrDoesNotPolluteListing(t *testing.T) {
	const fatal = "list stderr notice contaminated stdout test names"
	f := newProcessFixture(t)
	f.scenario("f3-list-stderr")
	f.pair(t, 0, 0, fatal)
	requireRoutedModuleLedger(t, f, fatal)
}

func TestExecPassesExplicitCountWithoutShuffle(t *testing.T) {
	const fatal = "explicit count one did not reach the worker without a shuffle flag"
	f := newProcessFixture(t)
	const count = "-count=1"
	for _, routed := range []bool{false, true} {
		dir := t.TempDir()
		f.recordIn(dir)
		if result := f.goTest(routed, fixtureStore, count); !result.packageStatus(0, fixtureRoute) {
			result.log(t, "worker")
			t.Fatal(fatal)
		}
		args := readInvocation(t, dir, "worker", fatal).Arguments
		if !slices.Contains(args, "-test.count=1") || hasProcessFlag(args, "-test.shuffle") {
			t.Fatal(fatal)
		}
	}
	f.checkScratch(t, fatal)
}
