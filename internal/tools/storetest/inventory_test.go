package main

import (
	"encoding/json"
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestStoreTestInventorySourceContract(t *testing.T) {
	entries := append(slices.Clone(exclusiveStoreTests), pinnedStoreTest)
	for _, entry := range entries {
		if entry.reason == "" {
			t.Errorf("inventory member %q has no documented reason", entry.name)
		}
	}
	for _, build := range []struct{ label, tags string }{{"linux", ""}, {"linux-race", "race"}} {
		t.Run(build.label, func(t *testing.T) {
			names := listedStoreTestNames(t, filepath.Join("..", "..", "store"), build.tags)
			for _, entry := range entries {
				if !slices.Contains(names, entry.name) {
					t.Errorf("inventory member %q is not a top-level store test in files selected by go list for %s", entry.name, build.label)
				}
			}
		})
	}
}

func TestStoreTestInventoryRespectsBuildConstraints(t *testing.T) {
	dir := t.TempDir()
	for filename, content := range map[string]string{
		"go.mod":           "module example.test/inventory\n",
		"store.go":         "package store\n",
		"ordinary_test.go": "package store\nimport \"testing\"\nfunc TestOrdinary(t *testing.T) {}\n",
		"race_test.go":     "//go:build race\n\npackage store_test\nimport \"testing\"\nfunc TestRace(t *testing.T) {}\n",
		"nonrace_test.go":  "//go:build !race\n\npackage store_test\nimport \"testing\"\nfunc TestNonRace(t *testing.T) {}\n",
		"nonlinux_test.go": "//go:build !linux\n\npackage store\nimport \"testing\"\nfunc TestNonLinux(t *testing.T) {}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, filename), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	checkStoreNames(t, "Linux inventory", listedStoreTestNames(t, dir, ""), "TestNonRace", "TestOrdinary")
	checkStoreNames(t, "Linux race inventory", listedStoreTestNames(t, dir, "race"), "TestOrdinary", "TestRace")
}

func TestStorePlanPinsCaptureMixMatrix(t *testing.T) {
	const want = "TestCaptureMixMatrix"
	if got := pinnedStoreTest.name; got != want {
		t.Errorf("pinned store test = %q, want %q", got, want)
	}
	names := storeTestNames(t)
	for workers := 2; workers <= 4; workers++ {
		partition, err := plan(names, workers)
		if err != nil {
			t.Fatalf("%d workers: %v", workers, err)
		}
		if !slices.Contains(partition.slot(0).names(), want) {
			t.Errorf("%d workers: %s must be in slot 0", workers, want)
		}
	}
}

func TestStorePlanExclusiveMembership(t *testing.T) {
	want := []string{
		"TestSyncCaptureStaleSnapshots",
		"TestSyncCaptureCapabilityEnableFencesOldSnapshots",
		"TestSyncCaptureInheritedHorizonSnapshot",
		"TestSyncCaptureRawMissingControlSnapshots",
		"TestSyncCaptureTruncateStaleSnapshot",
		"TestImportPeakMemory",
		"TestSyncCaptureFixtureProbeDeadline",
		"TestFounderMemoryBounds",
		"TestImportPeakMemoryGateIsWired",
		"TestSyncPrincipalFixtureProvisioningPostgres",
		"TestSyncPrincipalDProcedureContract",
	}
	if len(want) != 11 {
		t.Fatalf("exclusive test policy has %d names, want 11", len(want))
	}
	names := storeTestNames(t)
	for workers := 2; workers <= 4; workers++ {
		partition, err := plan(names, workers)
		if err != nil {
			t.Fatalf("%d workers: %v", workers, err)
		}
		exclusive := partition.exclusive().names()
		if len(exclusive) != len(want) {
			t.Errorf("%d workers: exclusive phase has %d names, want %d", workers, len(exclusive), len(want))
		}
		for _, name := range want {
			if !slices.Contains(exclusive, name) {
				t.Errorf("%d workers: %s must be in the exclusive phase", workers, name)
			}
		}
		for slot := range partition.workers() {
			assigned := partition.slot(slot).names()
			for _, name := range want {
				if slices.Contains(assigned, name) {
					t.Errorf("%d workers: exclusive test %s appeared in slot %d", workers, name, slot)
				}
			}
		}
	}
}

// storeTestNames reads the runnable Linux parents without building store.
func storeTestNames(t *testing.T) []string {
	t.Helper()
	return listedStoreTestNames(t, filepath.Join("..", "..", "store"), "")
}

func listedStoreTestNames(t *testing.T, dir, tags string) []string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), fixtureGo(), "list", "-json=TestGoFiles,XTestGoFiles", "-tags="+tags, ".")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOFLAGS=-mod=readonly", "GOPROXY=off", "GOTOOLCHAIN=local", "GOWORK=off",
		"GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=1")
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list test sources: %v", err)
	}
	var listed struct {
		TestGoFiles  []string
		XTestGoFiles []string
	}
	if err := json.Unmarshal(output, &listed); err != nil {
		t.Fatalf("decode listed test sources: %v", err)
	}
	paths := append(listed.TestGoFiles, listed.XTestGoFiles...)
	var names []string
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, path), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && (isStoreTestFunc(fn, "Test", "T") || isStoreTestFunc(fn, "Fuzz", "F")) {
				names = append(names, fn.Name.Name)
			}
		}
		for _, example := range doc.Examples(file) {
			if example.Output != "" || example.EmptyOutput {
				names = append(names, "Example"+example.Name)
			}
		}
	}
	slices.Sort(names)
	return names
}

func isStoreTestFunc(fn *ast.FuncDecl, prefix, parameter string) bool {
	suffix, matches := strings.CutPrefix(fn.Name.Name, prefix)
	first, _ := utf8.DecodeRuneInString(suffix)
	if !matches || unicode.IsLower(first) || fn.Recv != nil || fn.Type.TypeParams != nil ||
		fn.Type.Params.NumFields() != 1 || fn.Type.Results.NumFields() != 0 {
		return false
	}
	pointer, ok := fn.Type.Params.List[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	switch expr := pointer.X.(type) {
	case *ast.Ident:
		return expr.Name == parameter
	case *ast.SelectorExpr:
		return expr.Sel.Name == parameter
	default:
		return false
	}
}
