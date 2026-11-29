//go:build !windows

package main

import (
	"os"
	"strings"
	"testing"
)

func setRunnerGoFlags(t *testing.T, f *processFixture, flags, fatal string) {
	t.Helper()
	// Set GOFLAGS at the -exec boundary so cmd/go does not reject the two-word form.
	f.execPrefix = append(f.execPrefix, hostileScript(t, `#!/bin/sh
GOFLAGS="$STORE_FIXTURE_RUNNER_GOFLAGS" exec "$@"
`, fatal))
	f.env = append(f.env, "STORE_FIXTURE_RUNNER_GOFLAGS="+flags)
	f.execOptions = []string{"-route", f.route, "-converter", fixtureConverter(t, fatal)}
}

func checkExecModfileRefusal(t *testing.T, flags, fatal string) {
	t.Helper()
	f := newProcessFixture(t)
	status := f.recordRunnerStatus(t)
	setRunnerGoFlags(t, f, flags, fatal)
	invocations := t.TempDir()
	f.recordIn(invocations)
	routed := f.goTest(true, fixtureStore)
	entries, err := os.ReadDir(invocations)
	if err != nil || len(entries) != 0 || !routed.packageStatus(1, fixtureRoute) ||
		!strings.Contains(routed.output, "store-runner: FAIL module: -modfile is unsupported in GOFLAGS\n") ||
		string(readProcessFile(t, status, fatal)) != "2\n" {
		t.Fatal(fatal)
	}
	if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecRefusesGoFlagsModfileWithEquals(t *testing.T) {
	checkExecModfileRefusal(t, "-modfile=x.mod", "GOFLAGS -modfile with equals did not refuse before the test binary ran")
}

func TestExecRefusesGoFlagsModfileInTwoWords(t *testing.T) {
	checkExecModfileRefusal(t, "-mod=mod -modfile x.mod", "GOFLAGS -modfile in two words did not refuse before the test binary ran")
}

func TestExecAllowsGoFlagsMod(t *testing.T) {
	const fatal = "GOFLAGS -mod=mod did not run the routed test binary"
	f := newProcessFixture(t)
	setRunnerGoFlags(t, f, "-mod=mod", fatal)
	invocations := t.TempDir()
	f.recordIn(invocations)
	if !f.goTest(true, fixtureStore).packageStatus(0, fixtureRoute) {
		t.Fatal(fatal)
	}
	readInvocation(t, invocations, "worker", fatal)
	requireRoutedModuleLedger(t, f, fatal)
	f.checkScratch(t, fatal)
}

func TestExecFindsQuotedGoFlagsModfile(t *testing.T) {
	if !hasModfileFlag(`'-modfile=module copy.mod'`) {
		t.Fatal("quoted GOFLAGS module-file flag went undetected")
	}
}

func TestExecFindsDoubleDashGoFlagsModfile(t *testing.T) {
	if !hasModfileFlag("--modfile=x.mod") {
		t.Fatal("double-dash GOFLAGS module-file flag went undetected")
	}
}

func TestExecIgnoresModfileInsideQuotedGoFlagsValue(t *testing.T) {
	if hasModfileFlag(`'-ldflags=-X main.value= -modfile x.mod'`) {
		t.Fatal("GOFLAGS module-file text inside a flag value was treated as a flag")
	}
}
