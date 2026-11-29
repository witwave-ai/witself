//go:build !windows

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeExecModule(t *testing.T, file, contents string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(contents), 0o600); err != nil {
		t.Fatal("write routing module fixture")
	}
}

func requireRoutedModuleLedger(t *testing.T, f *processFixture, fatal string) {
	t.Helper()
	ledger := readProcessFile(t, f.ledger, fatal)
	if !bytes.Contains(ledger, []byte("listed=4 pass=2 skip=2 fail=0")) {
		t.Fatal(fatal)
	}
}

func TestExecRoutesModuleBlock(t *testing.T) {
	f := newProcessFixture(t)
	writeExecModule(t, filepath.Join(f.root, "go.mod"), `module ( // opening comment
	// module comment.example/ignored
	example.com/storefixture // path comment
) // closing comment

go 1.27.0
`)
	const fatal = "module block did not route and publish a ledger"
	f.pair(t, 0, 0, fatal)
	requireRoutedModuleLedger(t, f, fatal)
}

func TestExecRoutesQuotedModule(t *testing.T) {
	f := newProcessFixture(t)
	writeExecModule(t, filepath.Join(f.root, "go.mod"), `module "example.com\x2fstorefixture"//attached comment

go 1.27.0
`)
	const fatal = "quoted module path did not route and publish a ledger"
	f.pair(t, 0, 0, fatal)
	requireRoutedModuleLedger(t, f, fatal)
}

func TestExecRoutesModuleAfterLongComment(t *testing.T) {
	f := newProcessFixture(t)
	writeExecModule(t, filepath.Join(f.root, "go.mod"), "//"+strings.Repeat("x", 70_000)+
		"\nmodule example.com/storefixture\n\ngo 1.27.0\n")
	const fatal = "long module comment prevented routing and ledger publication"
	f.pair(t, 0, 0, fatal)
	requireRoutedModuleLedger(t, f, fatal)
}

func TestExecRoutesSymlinkedModule(t *testing.T) {
	const fatal = "symlinked go.mod did not route and publish a ledger"
	f := newProcessFixture(t)
	module := filepath.Join(f.root, "go.mod")
	const target = "linked.mod"
	if err := os.Rename(module, filepath.Join(f.root, target)); err != nil {
		t.Fatal(fatal)
	}
	if err := os.Symlink(target, module); err != nil {
		t.Fatal(fatal)
	}
	f.pair(t, 0, 0, fatal)
	requireRoutedModuleLedger(t, f, fatal)
}

// The test binary is already built when this shim changes the fixture's module.
// This lets the runner see input cmd/go itself would have refused earlier.
func stageExecModule(t *testing.T, f *processFixture, contents string) {
	t.Helper()
	dir := t.TempDir()
	candidate := filepath.Join(dir, "candidate.mod")
	writeExecModule(t, candidate, contents)
	shim := filepath.Join(dir, "stage-module")
	const script = `#!/bin/sh
cp "$STORE_FIXTURE_GO_MOD" "$STORE_FIXTURE_GO_MOD_BACKUP" || exit 97
cp "$STORE_FIXTURE_GO_MOD_CANDIDATE" "$STORE_FIXTURE_GO_MOD" || exit 97
"$@"
status=$?
mv "$STORE_FIXTURE_GO_MOD_BACKUP" "$STORE_FIXTURE_GO_MOD" || exit 97
exit "$status"
`
	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatal("write routing module shim")
	}
	f.execPrefix = append(f.execPrefix, shim)
	f.env = append(f.env, "STORE_FIXTURE_GO_MOD="+filepath.Join(f.root, "go.mod"),
		"STORE_FIXTURE_GO_MOD_BACKUP="+filepath.Join(dir, "original.mod"), "STORE_FIXTURE_GO_MOD_CANDIDATE="+candidate)
}

func checkExecModuleRefusal(t *testing.T, contents, fatal string) {
	t.Helper()
	f := newProcessFixture(t)
	plain := f.goTest(false, fixtureStore)
	if !plain.packageStatus(0, fixtureRoute) {
		plain.log(t, "plain")
		t.Fatal(fatal)
	}
	status := f.recordRunnerStatus(t)
	stageExecModule(t, f, contents)
	invocations := t.TempDir()
	f.recordIn(invocations)
	routed := f.goTest(true, fixtureStore)
	if !routed.packageStatus(1, fixtureRoute) ||
		!strings.Contains(routed.output, "store-runner: FAIL module: cannot determine module path\n") ||
		string(readProcessFile(t, status, fatal)) != "2\n" {
		routed.log(t, "routed")
		t.Fatal(fatal)
	}
	if entries, err := os.ReadDir(invocations); err != nil || len(entries) != 0 {
		t.Fatal(fatal)
	}
	if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
		t.Fatal(fatal)
	}
	f.checkScratch(t, fatal)
}

func TestExecRefusesModuleWithoutDirective(t *testing.T) {
	checkExecModuleRefusal(t, "go 1.27.0\n", "go.mod without module path did not refuse before the test binary ran")
}

func TestExecRefusesDuplicateModuleDirectives(t *testing.T) {
	checkExecModuleRefusal(t, "module example.com/first\nmodule example.com/storefixture\n\ngo 1.27.0\n",
		"go.mod with two module directives did not refuse before the test binary ran")
}

func TestExecRefusesModuleAboveSizeBound(t *testing.T) {
	const limit = 1 << 20
	const header = "module example.com/storefixture\n\ngo 1.27.0\n//"
	checkExecModuleRefusal(t, header+strings.Repeat("x", limit-len(header)+1),
		"go.mod above one MiB did not refuse before the test binary ran")
}

func TestExecAcceptsModuleAtSizeBound(t *testing.T) {
	const limit = 1 << 20
	const header = "module example.com/storefixture\n\ngo 1.27.0\n//"
	if modulePath(strings.NewReader(header+strings.Repeat("x", limit-len(header)))) != "example.com/storefixture" {
		t.Fatal("go.mod at one MiB lost its module path")
	}
}

func TestExecModuleIgnoresNestedDirective(t *testing.T) {
	const file = `replace (
	module => ./fixture
)
module example.com/storefixture
`
	if modulePath(strings.NewReader(file)) != "example.com/storefixture" {
		t.Fatal("line in a replace block was mistaken for a module declaration")
	}
}

func TestExecModulePathMatchesGoEdit(t *testing.T) {
	const fatal = "module path differed from go mod edit for an accepted directive"
	for _, test := range []struct {
		name string
		file string
	}{
		{"escaped quote", "module \"example.com/quote\\\"path\"//comment\n"},
		{"quoted slashes", "module \"example.com/suffix//inside\" // comment\n"},
		{"inline empty block", "module ( ) // empty\r\nmodule (\r\n\texample.com/crlf\r\n)\r\n"},
		{"multiline empty block", "module (\n)\nmodule example.com/no-terminal-newline"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			writeExecModule(t, filepath.Join(dir, "go.mod"), test.file)
			ctx, cancel := context.WithTimeout(t.Context(), processLimit)
			defer cancel()
			cmd := exec.CommandContext(ctx, fixtureGo(), "mod", "edit", "-json")
			cmd.Dir = dir
			cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off")
			output, err := cmd.Output()
			var goModule struct {
				Module struct{ Path string }
			}
			if err != nil || json.Unmarshal(output, &goModule) != nil || goModule.Module.Path == "" ||
				modulePath(strings.NewReader(test.file)) != goModule.Module.Path {
				t.Fatal(fatal)
			}
		})
	}
}

func TestExecMissingModulePassesThrough(t *testing.T) {
	f := newProcessFixture(t)
	shim := filepath.Join(t.TempDir(), "outside-module")
	const script = `#!/bin/sh
cd "$STORE_FIXTURE_NO_MODULE" || exit 97
exec "$@"
`
	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatal("write no-module routing shim")
	}
	f.execPrefix = []string{shim}
	f.env = append(f.env, "STORE_FIXTURE_NO_MODULE="+t.TempDir())
	const fatal = "directory outside every module did not preserve the plain selection"
	f.pair(t, 0, 0, fatal, "-run=TestAlpha")
	if _, err := os.Stat(f.ledger); !os.IsNotExist(err) {
		t.Fatal(fatal)
	}
}

func TestExecWholeListHasNoSelection(t *testing.T) {
	f := newProcessFixture(t)
	f.route = "example.com/storefixture/internal/many"
	dir := filepath.Join(f.root, "internal", "many")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal("create many-tests fixture package")
	}
	var source strings.Builder
	source.WriteString(`package many

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestMain(m *testing.M) {
	if slices.Contains(os.Args, "-test.v=test2json") {
		path := os.Getenv("STORE_FIXTURE_MANY_ARGS")
		if err := os.WriteFile(path, []byte(strings.Join(os.Args[1:], "\n")), 0600); err != nil {
			os.Exit(43)
		}
	}
	os.Exit(m.Run())
}
`)
	for i := range 1600 {
		fmt.Fprintf(&source, "func Test%04d%s(t *testing.T) {}\n", i, strings.Repeat("z", 80))
	}
	if err := os.WriteFile(filepath.Join(dir, "many_test.go"), []byte(source.String()), 0o600); err != nil {
		t.Fatal("write many-tests fixture package")
	}
	args := filepath.Join(t.TempDir(), "worker-args")
	f.env = append(f.env, "STORE_FIXTURE_MANY_ARGS="+args)
	const fatal = "the 1600-test worker did not run the whole list without a selection argument"
	f.pairPackage(t, "./internal/many", f.route, 0, 0, fatal)
	for arg := range strings.SplitSeq(string(readProcessFile(t, args, fatal)), "\n") {
		flag, _, _ := strings.Cut(arg, "=")
		if flag == "-test.run" {
			t.Fatal(fatal)
		}
	}
	if ledger := readProcessFile(t, f.ledger, fatal); !bytes.Contains(ledger, []byte("listed=1600 pass=1600 skip=0 fail=0")) {
		t.Fatal(fatal)
	}
}

func TestExecPartialWorkerSelectionIsExact(t *testing.T) {
	selection, err := workerSelection([]string{"TestBravo", "TestEcho"}, []string{"TestAlpha", "TestBravo", "TestEcho"})
	if err != nil || selection != "-test.run=^(TestBravo|TestEcho)$" {
		t.Fatal("partial worker lost its exact selection")
	}
}

func TestExecPartialWorkerSelectionAtLimit(t *testing.T) {
	const limit = 64 << 10
	name := "Test" + strings.Repeat("z", limit-len("^(Test)$"))
	selection, err := workerSelection([]string{name}, []string{name, "TestOther"})
	if err != nil || selection != "-test.run=^("+name+")$" {
		t.Fatal("partial worker refused a selection exactly at 64 KiB")
	}
}

func TestExecPartialWorkerSelectionAboveLimit(t *testing.T) {
	const limit = 64 << 10
	name := "Test" + strings.Repeat("z", limit-len("^(Test)$")+1)
	selection, err := workerSelection([]string{name}, []string{name, "TestOther"})
	if selection != "" || err == nil || err.Error() != "store-runner: FAIL worker: selection exceeds size limit" {
		t.Fatal("partial worker did not refuse a selection one byte over 64 KiB")
	}
}

func TestExecShuffleOnUsesNanosecondSeed(t *testing.T) {
	if shuffleSeed("on", time.Unix(12, 345)) != 12_000_000_345 {
		t.Fatal("shuffle on did not use the known instant in nanoseconds")
	}
}
