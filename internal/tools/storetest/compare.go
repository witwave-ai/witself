// Package main accounts for one package's test2json stream and compares runs.
// The test binary must list every top-level name once, and each subtest must
// have a unique name for the run. Identical internal and external test names
// are refused as "list: duplicate name <name>". Colliding fuzz corpus names
// are refused as "duplicate start: a subtest of <Top> (event n)". A fuzz
// result reported under a different spelling is refused as
// "result without start: a subtest of <Top> (event n)". Names are used as emitted.
// Two listed names with the same printed ledger label are refused with
// "store-runner: FAIL accounting: duplicate listed name".
// TestMain and init must leave stdout to the test names during listing. The
// runner shows the output and refuses to run tests if listing fails or prints
// malformed names. Failed test output uses test2json's replacement characters
// for invalid UTF-8. Panic, timeout and race observations come from output and
// exit status, which tests can deliberately reproduce.
// The -exec runner keeps the worker in the inherited process group and
// session. A terminal signal to the foreground group therefore reaches the
// worker both from the terminal and again from the runner's direct relay.
// The runner makes the same guarantees about test descendants as plain go test.
//
// The runner routes using go.mod on disk and refuses -modfile in the process's
// own GOFLAGS. Alternate module files set through the Go configuration file or
// the cmd/go command line are invisible to the runner. The gate's ledger check
// catches an alternate module that bypasses the runner.
//
// With no -converter path supplied, preparing test2json in a cold build
// cache costs time from the run's deadline. If fallback resolution ends at the
// deadline, processes started by the Go tool may continue until they exit.
// The gate supplies -converter and skips fallback resolution.
//
// An exact coverage line printed by a test before the real report supplies
// the value checked against the profile. A mismatch fails the run.
// The runner ignores other text after "coverage: " when reading coverage,
// and cmd/go displays it.
//
// The signal cutoff is when notification stops and restores inherited
// dispositions, so an inherited ignore is honored as in plain go test.
//
// The stock converter splits a record at a literal 0x16 byte, which is its
// marker. The byte is absent from rendered text. JSON bypasses the renderer.
// Multi-worker replay cannot distinguish a byte-identical line in the position
// of a genuine worker frame from the genuine frame itself.
//
// The converter attributes raw prints to whichever test it last saw. In a
// failed parallel run, a failing test's raw line that looks like a log or
// continuation can be hidden, and a passed test's TB.Output line can be shown.
// In a run that no signal interrupted, a failed test's name and its own
// failure message are always shown.
//
// A run interrupted by a signal ends with status 1 inside the delay and leaves
// no process and no scratch directory. Output the worker had already produced
// is shown as far as the shutdown allows: a converter that outlives the end of
// its input, or a replay longer than the cutoff at three quarters of the delay,
// can end the run before a captured failure is shown.
//
// Without -converter, a resolver that ignores its stop signal is killed half a
// delay after the resolution deadline, and a holder of the resolver's error
// stream can make a timely answer be refused.
package main

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
)

const comparePrefix = "store-runner: compare: "

func compareError(format string, args ...any) error {
	return fmt.Errorf(comparePrefix+format, args...)
}

type parityRun struct {
	starts              []string
	results             map[string]*result
	packageName, status string
	rawNotRun           rawDiagnostics
}

func readParityRun(data []byte, side string) (parityRun, error) {
	// A capture has no independent list, shuffle seed or worker exit status.
	// The shared accounting code infers its roster from the observed names.
	a := &Accounting{ledger: Ledger{Tests: make(map[string]*result)}, inferListed: true}
	for line := 1; len(data) != 0; line++ {
		var raw []byte
		raw, data, _ = bytes.Cut(data, []byte("\n"))
		event, err := ParseEvent(raw, line)
		if err != nil || a.Add(event) != nil {
			return parityRun{}, compareError("invalid event stream %s", side)
		}
	}
	ledger, err := a.Finish(0)
	if err != nil {
		return parityRun{}, compareError("invalid event stream %s", side)
	}
	return parityRun{starts: a.topStarts, results: ledger.Tests, packageName: a.packageName, status: a.packageStatus, rawNotRun: ledger.rawNotRun}, nil
}

func onlyIn(a, b map[string]*result) string {
	first := ""
	for name := range a {
		if _, ok := b[name]; !ok && (first == "" || name < first) {
			first = name
		}
	}
	return first
}

func parityLabel(run parityRun, name string) string {
	if strings.Contains(name, "/") {
		return subtestLabel(name, run.results[name].startedAt)
	}
	return testLabel(name)
}

func compareRuns(a, b parityRun) error {
	if a.packageName != b.packageName {
		return compareError("package differs between streams")
	}
	onlyA, onlyB := onlyIn(a.results, b.results), onlyIn(b.results, a.results)
	switch {
	case onlyA != "" && onlyB != "":
		return compareError("only in A: %s; only in B: %s", parityLabel(a, onlyA), parityLabel(b, onlyB))
	case onlyA != "":
		return compareError("only in A: %s", parityLabel(a, onlyA))
	case onlyB != "":
		return compareError("only in B: %s", parityLabel(b, onlyB))
	}
	// Equal result sets have one start per top-level result in both streams.
	for i, name := range a.starts {
		if name != b.starts[i] {
			return compareError("order differs at %d", i+1)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(a.results)) {
		left, right := a.results[name], b.results[name]
		switch {
		case left.status != right.status:
			return compareError("status differs: %s %s→%s", parityLabel(a, name), left.status, right.status)
		case left.status == "skip" && (left.skipPresent != right.skipPresent || !left.skip.equal(&right.skip)):
			return compareError("skip text differs: %s", parityLabel(a, name))
		case !left.notRun.equal(&right.notRun):
			return compareError("NOT RUN diagnostics differ: %s", parityLabel(a, name))
		}
	}
	if a.status != b.status {
		return compareError("package status differs: %s→%s", a.status, b.status)
	}
	if a.rawNotRun != b.rawNotRun {
		return compareError("NOT RUN diagnostics differ: package output")
	}
	return nil
}

func compareProfiles(a, b Profile) ([]string, error) {
	var diagnostics []string
	left, right := summarizeCoverage(a), summarizeCoverage(b)
	for _, name := range left.order {
		leftSpan, rightSpan := left.spans[name], right.spans[name]
		if rightSpan != nil && leftSpan.count.Cmp(&rightSpan.count) != 0 {
			diagnostics = append(diagnostics, fmt.Sprintf(comparePrefix+"coverage: count differs: %s %d→%d", safeSpan(name), &leftSpan.count, &rightSpan.count))
		}
		leftHit, rightHit := leftSpan.count.Sign() != 0, rightSpan != nil && rightSpan.count.Sign() != 0
		switch {
		case leftHit && !rightHit:
			diagnostics = append(diagnostics, comparePrefix+"coverage: hit only in A: "+safeSpan(name))
		case !leftHit && rightHit:
			diagnostics = append(diagnostics, comparePrefix+"coverage: hit only in B: "+safeSpan(name))
		}
	}
	for _, name := range right.order {
		if left.spans[name] == nil && right.spans[name].count.Sign() != 0 {
			diagnostics = append(diagnostics, comparePrefix+"coverage: hit only in B: "+safeSpan(name))
		}
	}
	missing, extra, order, weight := coverageStructure(left, right)
	switch {
	case missing != "" && extra != "":
		return diagnostics, compareError("coverage: block only in A: %s; block only in B: %s", safeSpan(extra), safeSpan(missing))
	case missing != "":
		return diagnostics, compareError("coverage: block only in B: %s", safeSpan(missing))
	case extra != "":
		return diagnostics, compareError("coverage: block only in A: %s", safeSpan(extra))
	case order:
		return diagnostics, compareError("coverage: block order differs")
	case weight != "":
		return diagnostics, compareError("coverage: statement weight differs: %s", safeSpan(weight))
	}
	return diagnostics, nil
}

// Compare returns informational coverage differences and the first parity failure.
// Pass nil for both profiles to compare events alone.
func Compare(aEvents, bEvents, aCoverage, bCoverage []byte) ([]string, error) {
	a, err := readParityRun(aEvents, "A")
	if err != nil {
		return nil, err
	}
	b, err := readParityRun(bEvents, "B")
	if err != nil {
		return nil, err
	}
	eventErr := compareRuns(a, b)
	diagnostics, coverageErr := compareCoverage(aCoverage, bCoverage)
	if eventErr != nil {
		return diagnostics, eventErr
	}
	return diagnostics, coverageErr
}

func compareCoverage(aCoverage, bCoverage []byte) ([]string, error) {
	if aCoverage == nil && bCoverage == nil {
		return nil, nil
	}
	if aCoverage == nil || bCoverage == nil {
		return nil, compareError("coverage profiles must be supplied as a pair")
	}
	left, err := ParseProfile(aCoverage)
	if err != nil {
		return nil, compareError("invalid coverage profile A")
	}
	right, err := ParseProfile(bCoverage)
	if err != nil {
		return nil, compareError("invalid coverage profile B")
	}
	return compareProfiles(left, right)
}

func runCLI(args []string, stderr io.Writer, readFile func(string) ([]byte, error)) int {
	if len(args) == 0 || args[0] != "compare" {
		_, _ = fmt.Fprintln(stderr, "store-runner: -exec mode is not built yet")
		return 2
	}
	if len(args) != 3 && len(args) != 5 {
		_, _ = fmt.Fprintln(stderr, compareError("usage: compare <A.json> <B.json> [<A.profile> <B.profile>]"))
		_, _ = fmt.Fprintln(stderr, "An event stream with an unfinished test is not comparable.\n"+
			"Capture inputs with go test -json without -v so unconverted frame markers are preserved.")
		return 2
	}
	var data [4][]byte
	for i, path := range args[1:] {
		contents, err := readFile(path)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, comparePrefix+"cannot read comparison input")
			return 1
		}
		data[i] = contents
	}
	diagnostics, err := Compare(data[0], data[1], data[2], data[3])
	for _, diagnostic := range diagnostics {
		_, _ = fmt.Fprintln(stderr, diagnostic)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func main() {
	args := os.Args[1:]
	if len(args) != 0 && args[0] == "compare" {
		os.Exit(runCLI(args, os.Stderr, os.ReadFile))
	}
	os.Exit(runExec(args))
}
