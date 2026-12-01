//go:build !windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestExecAttributesAlternatingFailureLogs(t *testing.T) {
	const fatal = "alternating failure log escaped its test's attribution"
	f := newFramesFixture(t, "alternating-frames")
	plain := f.goTest(false, framesDir)
	routed := f.goTest(true, framesDir)
	if !plain.packageStatus(1, framesImport) || !routed.packageStatus(1, framesImport) ||
		strings.Count(plain.output, "alternating ") != 4 || !alternatingFrameLogs(routed.output) ||
		strings.Contains(routed.output, "TestFramePass") {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func alternatingFrameLogs(out string) bool {
	expected := []struct{ log, test string }{
		{"alternating left first", "TestFrameLeft"},
		{"alternating right first", "TestFrameRight"},
		{"alternating left second", "TestFrameLeft"},
		{"alternating right second", "TestFrameRight"},
	}
	name := ""
	for line := range strings.SplitSeq(out, "\n") {
		for _, prefix := range []string{"=== RUN   ", "=== CONT  ", "=== NAME  "} {
			if testName, ok := strings.CutPrefix(line, prefix); ok {
				name = testName
			}
		}
		if !strings.Contains(line, "alternating ") {
			continue
		}
		if len(expected) == 0 || !strings.HasSuffix(line, expected[0].log) || name != expected[0].test {
			return false
		}
		expected = expected[1:]
		name = ""
	}
	return len(expected) == 0
}

func TestExecCoverpkgPrintsPlainCoverageSuffix(t *testing.T) {
	const fatal = "coverpkg coverage or its final package text differed from plain go test"
	f := newProcessFixture(t)
	plain, routed, plainPath, routedPath := runProfilePair(t, f, "-coverpkg=./...")
	plainText, routedText := packageCoverageText(plain.output), packageCoverageText(routed.output)
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(0, fixtureRoute) ||
		!strings.HasSuffix(plainText, " in ./...") || plainText != routedText ||
		!slices.Equal(profileBlocks(t, plainPath, fatal), profileBlocks(t, routedPath, fatal)) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecPublishesProfileAfterTimeout(t *testing.T) {
	const fatal = "timeout lost the plain coverage blocks or added coverage to a fixed failure"
	f := newProcessFixture(t)
	f.scenario("timeout")
	plain, routed, plainPath, routedPath := runProfilePair(t, f, "-timeout=4s")
	if !plain.packageStatus(1, fixtureRoute) || !routed.packageStatus(1, fixtureRoute) ||
		!strings.Contains(plain.output, "panic: test timed out") ||
		!strings.Contains(routed.output, "store-runner: FAIL worker reported a test timeout\n") ||
		strings.Contains(routed.output, "store-runner: FAIL coverage:") ||
		!slices.Equal(profileBlocks(t, plainPath, fatal), profileBlocks(t, routedPath, fatal)) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecKeepsFirstCoverageLine(t *testing.T) {
	const fatal = "a coverage line printed after m.Run replaced the first coverage line"
	f := newProcessFixture(t)
	f.scenario("second-coverage-line")
	plain, routed, plainPath, routedPath := runProfilePair(t, f)
	plainText := packageCoverageText(plain.output)
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(0, fixtureRoute) || plainText == "" ||
		strings.Contains(plainText, "1.0%") || plainText != packageCoverageText(routed.output) ||
		!slices.Equal(profileBlocks(t, plainPath, fatal), profileBlocks(t, routedPath, fatal)) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecPublishesAbnormalProfileWithoutCoverageLine(t *testing.T) {
	const fatal = "an abnormal exit without a coverage line lost its complete profile"
	f := newProcessFixture(t)
	f.scenario("missing-cover-fail")
	plain, routed, plainPath, routedPath := runProfilePair(t, f)
	if !plain.packageStatus(1, fixtureRoute) || !routed.packageStatus(1, fixtureRoute) ||
		strings.Contains(plain.output, "coverage: ") || strings.Contains(routed.output, "coverage: ") ||
		!slices.Equal(profileBlocks(t, plainPath, fatal), profileBlocks(t, routedPath, fatal)) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecRequiresCoverageLineForSuccessfulWorker(t *testing.T) {
	const fatal = "status zero let a worker with no coverage line bypass the percentage check"
	f := newProcessFixture(t)
	f.scenario("missing-cover-pass")
	plain, routed, _, _ := runProfilePair(t, f)
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(1, fixtureRoute) ||
		!strings.Contains(routed.output, "store-runner: FAIL coverage: invalid worker percentage\n") {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecCoverageIgnoresMalformedAndPartialLines(t *testing.T) {
	const fatal = "a malformed or partial line was preferred over whole coverage output"
	stream := newExecContractStream()
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Test":"TestOne","Output":"coverage: 7.0% of statements invalid suffix\ncoverage: 2.0% of statements"}`))
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Test":"TestOne","OutputType":"frame","Output":"--- FAIL: TestOne\n"}`))
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Test":"TestOne","Output":"coverage: [no statements]\n"}`))
	if stream.percentage != "[no statements]" {
		t.Fatal(fatal)
	}
}

func TestExecCoverageAcceptsLineAttributedToActiveTest(t *testing.T) {
	const fatal = "coverage emitted under an active test was not collected"
	stream := newExecContractStream()
	stream.accept([]byte(`{"Action":"run","Package":"example.test/fixture","Test":"TestOne"}`))
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Test":"TestOne","Output":"coverage: 75.0% of statements\n"}`))
	if stream.percentage != "75.0" {
		t.Fatal(fatal)
	}
}

func TestExecCoverageReassemblesFragmentsFromActiveTest(t *testing.T) {
	const fatal = "fragments emitted by one active test lost their coverage percentage"
	stream := newExecContractStream()
	stream.accept([]byte(`{"Action":"run","Package":"example.test/fixture","Test":"TestOne"}`))
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Test":"TestOne","Output":"coverage: "}`))
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Test":"TestOne","Output":"75.0% of statements\n"}`))
	if stream.percentage != "75.0" {
		t.Fatal(fatal)
	}
}

func TestExecCoverageAcceptsLongPackageSuffix(t *testing.T) {
	const fatal = "coverage with a fragmented package suffix longer than 64 KiB was lost"
	stream := newExecContractStream()
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Output":"coverage: 75.0% of statements in "}`))
	fragment := []byte(`{"Action":"output","Package":"example.test/fixture","Output":"` + strings.Repeat("example.test/p,", 64) + `"}`)
	for range 100 {
		stream.accept(fragment)
	}
	stream.accept([]byte(`{"Action":"output","Package":"example.test/fixture","Output":"example.test/last\n"}`))
	if stream.percentage != "75.0" {
		t.Fatal(fatal)
	}
}

func TestExecAbnormalCoverageStillRequiresMatchingStructure(t *testing.T) {
	const fatal = "abnormal worker bypassed the coverage profile's structure check"
	denominator, err := ParseProfile([]byte("mode: set\nexample.test/fixture/covered.go:1.1,2.1 1 0\n"))
	if err != nil {
		t.Fatal(fatal)
	}
	dir := t.TempDir()
	workerPath, publishedPath := filepath.Join(dir, "worker.out"), filepath.Join(dir, "published.out")
	if err := os.WriteFile(workerPath, []byte("mode: set\n"), 0600); err != nil {
		t.Fatal(fatal)
	}
	run := routedRun{flags: TestFlags{CoverProfile: publishedPath}}
	err = run.checkWorkerProfile(workerPath, denominator, "", true)
	if err == nil || err.Error() != "store-runner: FAIL coverage: block missing from worker profile: <external>:1.1,2.1" {
		t.Fatal(fatal)
	}
	if _, err := os.Stat(publishedPath); !os.IsNotExist(err) {
		t.Fatal(fatal)
	}
}

func TestExecPublishesLegacyDuplicateSpanOrder(t *testing.T) {
	const first, second = "p/a.go:1.1,2.1 1 1\n", "p/a.go:1.1,2.1 2 1\n"
	const want = "mode: atomic\n" + second + first
	denominator := testProfile(t, "mode: atomic\n"+first+second)
	dir := t.TempDir()
	workerPath, published := filepath.Join(dir, "worker.out"), filepath.Join(dir, "published.out")
	if err := os.WriteFile(workerPath, []byte(want), 0o600); err != nil {
		t.Fatal(err)
	}
	run := routedRun{flags: TestFlags{CoverProfile: published}}
	if err := run.checkWorkerProfile(workerPath, denominator, "100.0", false); err != nil {
		t.Fatalf("legacy worker profile rejected: %v", err)
	}
	if got := readProcessFile(t, published, "worker profile missing"); string(got) != want {
		t.Fatalf("published profile = %q; want %q", got, want)
	}
}

func TestExecConverterRecordCeilingIsOneMiB(t *testing.T) {
	const fatal = "converter record limit differed from one MiB"
	const oneMiB = 1024 * 1024
	start := []byte(`{"Action":"start","Package":"example.test/fixture"}`)
	for _, n := range []int{oneMiB, oneMiB + 1} {
		stream := newExecContractStream()
		_, _ = stream.Write(start)
		_, _ = stream.Write(append(bytes.Repeat([]byte{' '}, n-len(start)), '\n'))
		if n == oneMiB {
			if stream.err != nil || !stream.accounting.packageSeen {
				t.Fatal(fatal)
			}
		} else if stream.err == nil || stream.err.Error() != "store-runner: FAIL converter: event exceeds size limit" {
			t.Fatal(fatal)
		}
	}
}

func TestExecLedgerCountsWorkerCoveredStatements(t *testing.T) {
	const fatal = "ledger used the denominator's covered count instead of the worker's profile"
	f := newProcessFixture(t)
	plain, routed, plainPath, _ := runProfilePair(t, f)
	blocks := profileBlocks(t, plainPath, fatal)
	total, covered := (Profile{Blocks: blocks}).Totals()
	ledger := readProcessFile(t, f.ledger, fatal)
	if !plain.packageStatus(0, fixtureRoute) || !routed.packageStatus(0, fixtureRoute) || covered != 2 ||
		!bytes.Contains(ledger, fmt.Appendf(nil, "blocks=%d statements=%d covered-statements=%d ", len(blocks), total, covered)) {
		plain.log(t, "plain")
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecWorkerSuccessDoesNotInferPackageRace(t *testing.T) {
	const fatal = "status zero plus printed race text produced a race observation"
	f := newProcessFixture(t)
	f.scenario("printed-race")
	routed := f.pair(t, 0, 0, fatal, "-json")
	if !strings.Contains(routed.output, "WARNING: DATA RACE") || strings.Contains(routed.output, "worker reported a package-level race") {
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
}

func runProfilePair(t *testing.T, f *processFixture, flags ...string) (plain, routed fixtureResult, plainPath, routedPath string) {
	t.Helper()
	dir := t.TempDir()
	plainPath, routedPath = filepath.Join(dir, "plain.out"), filepath.Join(dir, "routed.out")
	plain = f.goTest(false, fixtureStore, append(slices.Clone(flags), "-coverprofile="+plainPath)...)
	routed = f.goTest(true, fixtureStore, append(slices.Clone(flags), "-coverprofile="+routedPath)...)
	return plain, routed, plainPath, routedPath
}

func packageCoverageText(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		if !strings.HasPrefix(line, "ok  \t"+fixtureRoute+"\t") {
			continue
		}
		_, text, _ := strings.Cut(line, "\tcoverage: ")
		return text
	}
	return ""
}

func profileBlocks(t *testing.T, path, fatal string) []CoverageBlock {
	t.Helper()
	profile, err := ParseProfile(readProcessFile(t, path, fatal))
	if err != nil || len(profile.Blocks) == 0 {
		t.Fatal(fatal)
	}
	return profile.Blocks
}
