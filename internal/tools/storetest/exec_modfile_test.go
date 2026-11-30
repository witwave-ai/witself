//go:build !windows

package main

import (
	"os"
	"path/filepath"
	"strconv"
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

const alternateFixtureModule = "example.com/alternatefixture"

func checkExecAlternateModfileRefusal(t *testing.T, route, fatal string) {
	t.Helper()
	f := newProcessFixture(t)
	f.route = route
	alt := filepath.Join(f.root, "alternate.mod")
	writeExecModule(t, alt, "module "+alternateFixtureModule+"\n\ngo 1.27.0\n")
	f.env = append(f.env, "GOFLAGS=-mod=readonly "+strconv.Quote("-modfile="+alt))
	plainInvocations := t.TempDir()
	f.recordIn(plainInvocations)
	const pkg = alternateFixtureModule + "/internal/store"
	if plain := f.goTest(false, fixtureStore); !plain.packageStatus(0, pkg) {
		plain.log(t, "plain alternate module")
		t.Fatal(fatal)
	}
	readInvocation(t, plainInvocations, "worker", fatal)

	status := f.recordRunnerStatus(t)
	routedInvocations := t.TempDir()
	f.recordIn(routedInvocations)
	routed := f.goTest(true, fixtureStore)
	entries, err := os.ReadDir(routedInvocations)
	if err != nil || len(entries) != 0 || !routed.packageStatus(1, pkg) ||
		!strings.Contains(routed.output, "store-runner: FAIL module: -modfile is unsupported in GOFLAGS\n") ||
		string(readProcessFile(t, status, fatal)) != "2\n" {
		routed.log(t, "routed alternate module")
		t.Fatal(fatal)
	}
	if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecRefusesAlternateModuleSelectedByGoFlags(t *testing.T) {
	checkExecAlternateModfileRefusal(t, alternateFixtureModule+"/internal/store",
		"the alternate module's GOFLAGS route did not refuse with exit 2 before running the binary")
}

func TestExecRefusesGoFlagsModfileOutsideRoute(t *testing.T) {
	checkExecAlternateModfileRefusal(t, "example.com/unrelated/internal/store",
		"an unrelated route passed through a binary with GOFLAGS -modfile")
}

func TestExecAlternateRouteWithoutGoFlagsModfilePassesThrough(t *testing.T) {
	const fatal = "an alternate route without GOFLAGS -modfile changed plain test execution"
	f := newProcessFixture(t)
	f.route = alternateFixtureModule + "/internal/store"
	writeExecModule(t, filepath.Join(f.root, "alternate.mod"), "module "+alternateFixtureModule+"\n\ngo 1.27.0\n")
	f.pair(t, 0, 0, fatal)
	if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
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
