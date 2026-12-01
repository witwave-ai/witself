//go:build !windows

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestExecAccountingRowsStayInFile(t *testing.T) {
	f := newProcessFixture(t)
	routed := f.pair(t, 0, 0, "accounting changed package status", "-json", "-shuffle=47")
	data := string(readProcessFile(t, f.ledger, "accounting did not publish the ledger"))
	const legacy = `^package example\.com/storefixture/internal/store
store-runner: listed=4 pass=2 skip=2 fail=0 subtests=1 subtest-pass=1 subtest-skip=0 subtest-fail=0 blocks=0 statements=0 covered-statements=0 seed=47 worker-wall=[^[:space:]]+
TestDelta: NOT RUN fixture_optional
TestEcho: \(text withheld, 20 bytes\)
benchmark BenchmarkUnselected: not run
worker 0: wall=[^[:space:]]+ exit=0 names=TestAlpha,TestBravo,TestDelta,TestEcho
`
	prefix := regexp.MustCompile(legacy).FindString(data)
	if prefix == "" {
		t.Fatal("ledger legacy rows changed or were displaced")
	}
	const rows = `listed TestAlpha
listed TestBravo
listed TestDelta
listed TestEcho
assigned parallel 0 TestAlpha
assigned parallel 0 TestBravo
assigned parallel 0 TestDelta
assigned parallel 0 TestEcho
observed parallel 0 TestAlpha 1 1 pass
observed parallel 0 TestBravo 1 1 pass
observed parallel 0 TestDelta 1 1 skip
observed parallel 0 TestEcho 1 1 skip
store-runner-accounting: listed=4 started=4 completed=4 duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=1 exclusive-workers=0
`
	if got := data[len(prefix):]; got != rows {
		t.Fatalf("ledger accounting rows differ: %q", hexValue.ReplaceAllString(got, "<hex>"))
	}
	if !routed.hasOutput("store-runner: listed=4 pass=2 skip=2 fail=0 subtests=1") {
		t.Fatal("routed output lost the legacy summary")
	}
	for _, prefix := range []string{"listed ", "assigned ", "observed ", "store-runner-accounting:"} {
		if routed.hasOutput(prefix) {
			t.Fatalf("accounting row %q escaped the ledger file", prefix)
		}
	}
}

func TestExecAccountingReceiptsIncludeCompletedFailures(t *testing.T) {
	f := newProcessFixture(t)
	f.scenario("child-fail")
	f.pair(t, 1, 1, "accounting changed ordinary failure status")
	data := string(readProcessFile(t, f.ledger, "ordinary failure did not publish the ledger"))
	const end = `observed parallel 0 TestAlpha 1 1 fail
observed parallel 0 TestBravo 1 1 pass
observed parallel 0 TestDelta 1 1 skip
observed parallel 0 TestEcho 1 1 skip
store-runner-accounting: listed=4 started=4 completed=4 duplicate=0 missing=0 unexpected=0 wrong-worker=0 parallel-workers=1 exclusive-workers=0
`
	if !strings.HasSuffix(data, end) {
		t.Fatal("ledger did not certify complete lifecycles on ordinary test failure")
	}
}

func TestExecAccountingRejectsDuplicateListedLabels(t *testing.T) {
	f := newProcessFixture(t)
	f.route = "example.com/storefixture/internal/one"
	nameA := "Test" + strings.Repeat("A", 64)
	nameB := "Test" + strings.Repeat("B", 64)
	const source = "package one\nimport \"testing\"\nfunc %s(*testing.T) {}\nfunc %s(*testing.T) {}\n"
	if err := os.WriteFile(filepath.Join(f.root, fixtureOne, "collision_test.go"), []byte(fmt.Sprintf(source, nameA, nameB)), 0600); err != nil {
		t.Fatal(err)
	}
	routed := f.goTest(true, fixtureOne)
	const diagnostic = "store-runner: FAIL accounting: duplicate listed name"
	if !routed.packageStatus(1, f.route) || !strings.Contains("\n"+routed.output, "\n"+diagnostic+"\n") {
		t.Fatalf("routed run did not fail with %q", diagnostic)
	}
	data := string(readProcessFile(t, f.ledger, "refused run did not publish its partial ledger"))
	if !strings.Contains(data, "\nlisted <name>\nlisted <name>\n") || strings.Contains(data, "\nstore-runner-accounting:") {
		t.Fatal("ledger must list both colliding labels without a receipt")
	}
}

func TestExecAccountingCountsParallelLifecycle(t *testing.T) {
	f := newProcessFixture(t)
	f.route = "example.com/storefixture/internal/one"
	const source = "package one\nimport \"testing\"\nfunc TestParallel(t *testing.T) { t.Parallel() }\n"
	if err := os.WriteFile(filepath.Join(f.root, fixtureOne, "parallel_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	routed := f.goTest(true, fixtureOne, "-json")
	data := string(readProcessFile(t, f.ledger, "parallel test did not publish its ledger"))
	const row = "observed parallel 0 TestParallel 1 1 pass"
	if !strings.Contains(data, "\n"+row+"\n") {
		for line := range strings.SplitSeq(data, "\n") {
			if strings.HasPrefix(line, "observed parallel 0 TestParallel ") {
				t.Fatalf("got %q, want %q", line, row)
			}
		}
		t.Fatalf("ledger missing %q", row)
	}
	for _, action := range []string{"run", "pause", "cont", "pass"} {
		if !routed.hasEvent(action, f.route, "TestParallel") {
			t.Errorf("parallel test missing the %q event", action)
		}
	}
	if !routed.packageStatus(0, f.route) {
		t.Fatal("parallel test run failed")
	}
}

func TestFileLedgerKeepsBinaryListSeparate(t *testing.T) {
	assignment, err := plan([]string{"TestPlanned"}, 1)
	if err != nil {
		t.Fatal("cannot build fixture plan")
	}
	run := routedRun{pkg: "example.com/fixture", names: []string{"TestListed"}, assignment: assignment}
	data, err := run.fileLedger("legacy summary\n")
	const rows = "package example.com/fixture\nlegacy summary\nlisted TestListed\nassigned parallel 0 TestPlanned\n"
	if data != rows || err == nil || err.Error() != "store-runner: FAIL accounting: unlisted assignment" {
		t.Fatal("file ledger did not preserve distinct listed and assigned sources")
	}
}

func TestExecAccountingRefusesBadStreams(t *testing.T) {
	const (
		run  = `{"Test":"TestFixture","Action":"run","Package":"example.com/storefixture/internal/hostile"}`
		pass = `{"Test":"TestFixture","Action":"pass","Package":"example.com/storefixture/internal/hostile"}`
		done = `{"Action":"pass","Package":"example.com/storefixture/internal/hostile"}`
	)
	for _, tc := range []struct {
		name, diagnostic, observed string
		events                     []string
	}{
		{"missing-start", "store-runner: FAIL accounting: start count is not one",
			"observed parallel 0 TestFixture 0 1 pass\n", []string{pass, done}},
		{"missing-terminal", "store-runner: FAIL accounting: terminal count is not one",
			"observed parallel 0 TestFixture 1 0 -\n", []string{run, done}},
		{"duplicate-start", "store-runner: FAIL accounting: start count is not one",
			"observed parallel 0 TestFixture 2 1 pass\n", []string{run, run, pass, done}},
		{"duplicate-terminal", "store-runner: FAIL accounting: terminal count is not one",
			"observed parallel 0 TestFixture 1 2 skip\n", []string{run, pass,
				`{"Test":"TestFixture","Action":"skip","Package":"example.com/storefixture/internal/hostile"}`, done}},
		{"unassigned", "store-runner: FAIL accounting: unexpected observation",
			"observed parallel 0 TestUnexpected 1 1 pass\n", []string{
				`{"Test":"TestUnexpected","Action":"run","Package":"example.com/storefixture/internal/hostile"}`,
				`{"Test":"TestUnexpected","Action":"pass","Package":"example.com/storefixture/internal/hostile"}`, done}},
		{"invalid-package", "store-runner: FAIL package results 0, want 1",
			"observed parallel 0 TestFixture 1 1 pass\n", []string{run, pass}},
		{"invalid-subtest", "store-runner: FAIL subtest started outside parent: a subtest of TestFixture (event 3)",
			"observed parallel 0 TestFixture 1 1 pass\n", []string{run, pass,
				`{"Test":"TestFixture/child","Action":"run","Package":"example.com/storefixture/internal/hostile"}`, done}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := newHostileFixture(t, "")
			shim := "#!/bin/sh\n/bin/cat >/dev/null\n"
			for _, event := range tc.events {
				shim += fmt.Sprintf("printf '%%s\\n' '%s'\n", event)
			}
			setConverter(t, f, shim, "could not install accounting converter fixture")
			routed := f.goTest(true, hostilePkg)
			if !routed.packageStatus(1, hostileImport) || !strings.Contains(routed.output, tc.diagnostic+"\n") {
				t.Fatalf("routed run did not fail with %q", tc.diagnostic)
			}
			data := string(readProcessFile(t, f.ledger, "refused stream did not publish its partial ledger"))
			const listedAndAssigned = "listed TestFixture\nassigned parallel 0 TestFixture\n"
			if !strings.HasSuffix(data, listedAndAssigned+tc.observed) {
				t.Fatalf("partial ledger must end with %q and no receipt", listedAndAssigned+tc.observed)
			}
			if tc.name == "missing-start" {
				f.env = append(f.env, "WITSELF_STORE_TEST_LEDGER=")
				unpublished := f.goTest(true, hostilePkg)
				if !unpublished.packageStatus(1, hostileImport) || !strings.Contains(unpublished.output, tc.diagnostic+"\n") {
					t.Fatalf("routed run without a ledger path did not fail with %q", tc.diagnostic)
				}
			}
		})
	}
}
