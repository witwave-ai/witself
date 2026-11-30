//go:build !windows

package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestExecShowsListPanicBeforeRefusal(t *testing.T) {
	const fatal = "list panic and TestMain frame were not shown before the fixed refusal"
	f := newProcessFixture(t)
	f.scenario("f2-list-panic")
	routed := f.pair(t, 0, 1, fatal)
	if !bootstrapDiagnosticsBefore(routed.output, "store-runner: FAIL list: test binary exited 2",
		"panic: fixture list bootstrap panic", "/internal/store.TestMain(") {
		t.Fatal(fatal)
	}
}

func TestExecShowsDenominatorPanicBeforeRefusal(t *testing.T) {
	const fatal = "denominator panic and TestMain frame were not shown before the fixed refusal"
	f := newProcessFixture(t)
	f.scenario("f2-denominator-panic")
	routed := f.pair(t, 0, 1, fatal, "-coverprofile="+filepath.Join(t.TempDir(), "profile.out"))
	if !bootstrapDiagnosticsBefore(routed.output, "store-runner: FAIL coverage: denominator exited 2",
		"panic: fixture denominator bootstrap panic", "/internal/store.TestMain(") {
		t.Fatal(fatal)
	}
}

func TestExecShowsBoundedBootstrapHeadAndTail(t *testing.T) {
	const fatal = "bootstrap refusal lost its bounded head, tail, stderr, or marker removal"
	f := newProcessFixture(t)
	f.scenario("f2-bootstrap-head-tail")
	routed := f.pair(t, 0, 1, fatal)
	if len(routed.output) >= 40<<10 || strings.Contains(routed.output, "\x16") ||
		!bootstrapDiagnosticsBefore(routed.output, "store-runner: FAIL list: test binary exited 3",
			"fixture bootstrap head", "fixture bootstrap tail", "fixture bootstrap stderr", "[bootstrap output truncated]") {
		t.Logf("bytes=%d marker=%t head=%t tail=%t stderr=%t truncated=%t refusal=%t", len(routed.output),
			strings.Contains(routed.output, "\x16"), strings.Contains(routed.output, "fixture bootstrap head"),
			strings.Contains(routed.output, "fixture bootstrap tail"), strings.Contains(routed.output, "fixture bootstrap stderr"),
			strings.Contains(routed.output, "[bootstrap output truncated]"), strings.Contains(routed.output, "list: test binary exited 3"))
		t.Fatal(fatal)
	}
}

func TestExecRefusesOneByteOverListingLimitFromChild(t *testing.T) {
	const fatal = "a child listing one byte over one MiB did not hit the capture limit"
	f := newProcessFixture(t)
	f.scenario("f2-large-list")
	routed := f.pair(t, 0, 1, fatal)
	if !strings.Contains(routed.output, "store-runner: FAIL list: cannot read test names\n") {
		t.Fatal(fatal)
	}
}

func TestExecListingBoundAllowsExactLimit(t *testing.T) {
	const fatal = "the listing capture did not accept exactly one MiB"
	var listing boundedListing
	data := bytes.Repeat([]byte{'A'}, 1<<20)
	if n, err := listing.Write(data); n != len(data) || err != nil || listing.oversized {
		t.Fatal(fatal)
	}
}

func TestExecListingHasNoReadFrom(t *testing.T) {
	const fatal = "listing capture exposed ReaderFrom and let callers bypass its bound"
	if _, ok := any(new(boundedListing)).(io.ReaderFrom); ok {
		t.Fatal(fatal)
	}
}

func TestExecDelayedConverterPreparesBeforeWorker(t *testing.T) {
	const fatal = "delayed converter resolution consumed the stream wait or started the worker early"
	f := newProcessFixture(t)
	dir := t.TempDir()
	f.recordIn(dir)
	started := filepath.Join(dir, "resolution-started")
	answered := filepath.Join(dir, "resolution-answered")
	// Resolution lasts longer than the stream wait but fits inside the run.
	pause := 6 * f2Delay / 5
	f.env = append(f.env, "STORE_FIXTURE_RESOLUTION_STARTED="+started,
		"STORE_FIXTURE_RESOLUTION_ANSWERED="+answered,
		"STORE_FIXTURE_RESOLVE_PAUSE="+strconv.FormatFloat(pause.Seconds(), 'f', -1, 64),
		"STORE_FIXTURE_CONVERTER="+fixtureConverter(t, fatal))
	installFixtureGoShim(t, f, fatal, `#!/bin/sh
if [ "$1" = tool ] && [ "$2" = -n ] && [ "$3" = test2json ]; then
	: > "$STORE_FIXTURE_RESOLUTION_STARTED" || exit 23
	sleep "$STORE_FIXTURE_RESOLVE_PAUSE" || exit 23
	: > "$STORE_FIXTURE_RESOLUTION_ANSWERED" || exit 23
	printf '%s\n' "$STORE_FIXTURE_CONVERTER"
	exit 0
fi
exec "$STORE_FIXTURE_REAL_GO" "$@"
`)
	flags := []string{"-json", "-timeout=" + (pause + f2Delay/2).String()}
	plain := f.goTest(false, fixtureStore, flags...)
	if !plain.packageStatus(0, fixtureRoute) {
		t.Fatal(fatal)
	}
	if err := os.Remove(filepath.Join(dir, "worker.json")); err != nil {
		t.Fatal(fatal)
	}
	routed := f.goTest(true, fixtureStore, flags...)
	if !routed.packageStatus(0, fixtureRoute) ||
		!strings.Contains(routed.output, "store-runner: listed=4 pass=2 skip=2 fail=0") {
		t.Fatal(fatal)
	}
	request, startErr := os.Stat(started)
	answer, answerErr := os.Stat(answered)
	list := readInvocation(t, dir, "list", fatal)
	worker := readInvocation(t, dir, "worker", fatal)
	if startErr != nil || answerErr != nil || answer.ModTime().Sub(request.ModTime()) <= f2Delay ||
		list.Started.Before(answer.ModTime()) || worker.Started.Before(answer.ModTime()) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecProvidedConverterSkipsResolution(t *testing.T) {
	const fatal = "explicit converter did not bypass a go shim rejecting every tool command"
	f := newProcessFixture(t)
	path := fixtureConverter(t, fatal)
	installFixtureGoShim(t, f, fatal, `#!/bin/sh
if [ "$1" = tool ]; then
	exit 23
fi
exec "$STORE_FIXTURE_REAL_GO" "$@"
`)
	if !f.goTest(false, fixtureStore, "-json").packageStatus(0, fixtureRoute) {
		t.Fatal(fatal)
	}
	for _, options := range [][]string{
		{"-converter", path, "-route", f.route},
		{"-route", f.route, "-converter", path},
	} {
		f.execOptions = options
		routed := f.goTest(true, fixtureStore, "-json")
		if !routed.packageStatus(0, fixtureRoute) ||
			!strings.Contains(routed.output, "store-runner: listed=4 pass=2 skip=2 fail=0") {
			t.Fatal(fatal)
		}
		f.checkScratch(t, fatal)
	}
}

func TestExecRefusesRelativeConverterBeforeRunningTests(t *testing.T) {
	const fatal = "relative converter did not fail with exit 2 before a test ran"
	f := newProcessFixture(t)
	const relative = "./converter-tool"
	if err := os.Symlink(fixtureConverter(t, fatal), filepath.Join(f.root, fixtureStore, relative)); err != nil {
		t.Fatal(fatal)
	}
	checkInvalidConverter(t, f, relative, fatal)
}

func TestExecRefusesConverterDirectoryBeforeRunningTests(t *testing.T) {
	const fatal = "converter directory did not fail with exit 2 before a test ran"
	f := newProcessFixture(t)
	checkInvalidConverter(t, f, t.TempDir(), fatal)
}

func TestExecRefusesNonExecutableConverterBeforeRunningTests(t *testing.T) {
	const fatal = "non-executable converter did not fail with exit 2 before a test ran"
	f := newProcessFixture(t)
	path := filepath.Join(t.TempDir(), "converter-tool")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0600); err != nil {
		t.Fatal(fatal)
	}
	checkInvalidConverter(t, f, path, fatal)
}

func checkInvalidConverter(t *testing.T, f *processFixture, path, fatal string) {
	t.Helper()
	if !f.goTest(false, fixtureStore).packageStatus(0, fixtureRoute) {
		t.Fatal(fatal)
	}
	status := f.recordRunnerStatus(t)
	invocations := t.TempDir()
	f.recordIn(invocations)
	f.execOptions = []string{"-route", f.route, "-converter", path}
	routed := f.goTest(true, fixtureStore)
	entries, err := os.ReadDir(invocations)
	if err != nil || len(entries) != 0 || !routed.packageStatus(1, fixtureRoute) ||
		!strings.Contains(routed.output, "store-runner: FAIL converter: path must be an absolute executable regular file\n") ||
		string(readProcessFile(t, status, fatal)) != "2\n" {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func fixtureConverter(t *testing.T, fatal string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), processLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, fixtureGo(), "tool", "-n", "test2json")
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local")
	output, err := cmd.Output()
	path := strings.TrimSuffix(string(output), "\n")
	if err != nil || !executableConverter(path) {
		t.Fatal(fatal)
	}
	return path
}

func installFixtureGoShim(t *testing.T, f *processFixture, fatal, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(script), 0700); err != nil {
		t.Fatal(fatal)
	}
	const wrapper = `#!/bin/sh
PATH="$STORE_FIXTURE_GO_SHIM:$PATH" exec "$@"
`
	f.execPrefix = append([]string{hostileScript(t, wrapper, fatal)}, f.execPrefix...)
	f.env = append(f.env, "STORE_FIXTURE_GO_SHIM="+dir, "STORE_FIXTURE_REAL_GO="+fixtureGo())
}

func TestExecConverterResolutionFailureRunsNoTests(t *testing.T) {
	const fatal = "converter resolution failure lost its fixed exit or ran a test binary"
	f := newProcessFixture(t)
	if !f.goTest(false, fixtureStore).packageStatus(0, fixtureRoute) {
		t.Fatal(fatal)
	}
	status := f.recordRunnerStatus(t)
	dir := t.TempDir()
	const shim = `#!/bin/sh
if [ "$1" = tool ] && [ "$2" = -n ] && [ "$3" = test2json ]; then
	exit 23
fi
exec "$STORE_FIXTURE_REAL_GO" "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(shim), 0700); err != nil {
		t.Fatal(fatal)
	}
	invocations := t.TempDir()
	f.env = append(f.env, "STORE_FIXTURE_GO_SHIM="+dir,
		"STORE_FIXTURE_REAL_GO="+fixtureGo(), "STORE_FIXTURE_INVOCATIONS="+invocations)
	prefix := hostileScript(t, `#!/bin/sh
PATH="$STORE_FIXTURE_GO_SHIM:$PATH" exec "$@"
`, fatal)
	f.execPrefix = append([]string{prefix}, f.execPrefix...)
	routed := f.goTest(true, fixtureStore)
	entries, err := os.ReadDir(invocations)
	if err != nil || len(entries) != 0 || !routed.packageStatus(1, fixtureRoute) ||
		!strings.Contains(routed.output, "store-runner: FAIL converter: cannot resolve test2json\n") ||
		strings.TrimSpace(string(readProcessFile(t, status, fatal))) != "1" {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

const resolverDrainTimeout = 2 * f2Delay / 5

func installOutputHoldingResolver(t *testing.T, f *processFixture, converter string, stderrOnly bool, exitCode int, fatal string) string {
	t.Helper()
	const hold = 2 * resolverDrainTimeout
	receipt := filepath.Join(t.TempDir(), "resolver-child")
	f.env = append(f.env, "STORE_FIXTURE_CONVERTER="+converter, "STORE_FIXTURE_RESOLVER_CHILD="+receipt,
		"STORE_FIXTURE_RESOLVE_HOLD="+strconv.FormatFloat(hold.Seconds(), 'f', -1, 64),
		"STORE_FIXTURE_RESOLVER_STDERR_ONLY="+strconv.FormatBool(stderrOnly),
		"STORE_FIXTURE_RESOLVER_EXIT="+strconv.Itoa(exitCode))
	installFixtureGoShim(t, f, fatal, `#!/bin/sh
if [ "$1" = tool ] && [ "$2" = -n ] && [ "$3" = test2json ]; then
	if [ "$STORE_FIXTURE_RESOLVER_STDERR_ONLY" = true ]; then
		/bin/sleep "$STORE_FIXTURE_RESOLVE_HOLD" >/dev/null &
	else
		/bin/sleep "$STORE_FIXTURE_RESOLVE_HOLD" &
	fi
	printf '%s\n' "$!" > "$STORE_FIXTURE_RESOLVER_CHILD" || exit 23
	printf '%s\n' "$STORE_FIXTURE_CONVERTER"
	exit "$STORE_FIXTURE_RESOLVER_EXIT"
fi
exec "$STORE_FIXTURE_REAL_GO" "$@"
`)
	t.Cleanup(func() {
		data, err := os.ReadFile(receipt)
		if os.IsNotExist(err) {
			return
		}
		pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || parseErr != nil || pid <= 1 {
			t.Fatal(fatal)
		}
		awaitHostile(t, 2*hold, func() bool { return workerDead(pid) }, fatal)
	})
	return receipt
}

func TestExecConverterResolutionDeadlineIncludesPipeDrain(t *testing.T) {
	const fatal = "the exited resolver's held output did not return the converter refusal at its deadline"
	checkResolverDrainDeadline(t, false, 0, fatal)
}

func TestExecConverterResolutionDeadlineIncludesStderrDrain(t *testing.T) {
	const fatal = "the resolver's held stderr outlasted its resolution deadline"
	checkResolverDrainDeadline(t, true, 0, fatal)
}

func TestExecConverterResolutionDeadlineIncludesFailedResolverDrain(t *testing.T) {
	const fatal = "the failed resolver's held output outlasted its resolution deadline"
	checkResolverDrainDeadline(t, false, 7, fatal)
}

func checkResolverDrainDeadline(t *testing.T, stderrOnly bool, exitCode int, fatal string) {
	t.Helper()
	f := newProcessFixture(t)
	flags := []string{"-timeout=" + resolverDrainTimeout.String()}
	if plain := f.goTest(false, fixtureStore, flags...); !plain.packageStatus(0, fixtureRoute) {
		plain.log(t, "plain")
		t.Fatal(fatal)
	}
	status := f.recordRunnerStatus(t)
	receipt := installOutputHoldingResolver(t, f, fixtureConverter(t, fatal), stderrOnly, exitCode, fatal)
	invocations := t.TempDir()
	f.recordIn(invocations)
	routed := f.goTest(true, fixtureStore, flags...)
	finished := time.Now()
	started, probeErr := os.Stat(receipt)
	entries, dirErr := os.ReadDir(invocations)
	if probeErr != nil || dirErr != nil || len(entries) != 0 || !routed.packageStatus(1, fixtureRoute) ||
		!strings.Contains(routed.output, "store-runner: FAIL converter: cannot resolve test2json\n") ||
		strings.Contains(routed.output, "store-runner: FAIL list:") ||
		string(readProcessFile(t, status, fatal)) != "1\n" {
		routed.log(t, "fallback")
		t.Fatal(fatal)
	}
	if elapsed := finished.Sub(started.ModTime()); elapsed < resolverDrainTimeout/2 || elapsed >= 3*resolverDrainTimeout/2 {
		t.Logf("resolution took %s with fixture timeout %s", elapsed, resolverDrainTimeout)
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecExplicitConverterBypassesOutputHoldingResolver(t *testing.T) {
	const fatal = "explicit converter did not bypass the resolver that left its output open"
	f := newProcessFixture(t)
	converter := fixtureConverter(t, fatal)
	receipt := installOutputHoldingResolver(t, f, converter, false, 0, fatal)
	f.execOptions = []string{"-route", f.route, "-converter", converter}
	f.pair(t, 0, 0, fatal, "-timeout="+resolverDrainTimeout.String())
	if _, err := os.Stat(receipt); !os.IsNotExist(err) {
		t.Fatal(fatal)
	}
	requireRoutedModuleLedger(t, f, fatal)
	f.checkScratch(t, fatal)
}

func TestExecConverterRunsAsSingleBinary(t *testing.T) {
	const fatal = "worker did not observe a single direct test2json sibling"
	if runtime.GOOS != "linux" {
		t.Skip("NOT RUN direct converter census uses Linux procfs")
	}
	f := newProcessFixture(t)
	f.scenario("f2-converter-process")
	if !f.goTest(false, fixtureStore).packageStatus(0, fixtureRoute) {
		t.Fatal(fatal)
	}
	census := filepath.Join(t.TempDir(), "siblings.txt")
	f.env = append(f.env, "STORE_FIXTURE_SIBLINGS="+census)
	routed := f.goTest(true, fixtureStore)
	if !routed.packageStatus(0, fixtureRoute) || string(readProcessFile(t, census, fatal)) != "test2json" {
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}
