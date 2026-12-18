package elffixture

import (
	"bytes"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	modulePath  = "github.com/witwave-ai/witself"
	fixturePath = modulePath + "/tools/internal/elffixture"
	stagePath   = modulePath + "/tools/internal/pgstage"
)

func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal("working directory")
	}
	for {
		raw, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil {
			line, _, _ := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
			if line != "module "+modulePath {
				t.Fatal("unexpected enclosing module")
			}
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("module root not found")
		}
		dir = parent
	}
}

// nonTestImporters returns every non-test Go file of the module that imports
// the named package. It skips the directories the go command ignores
// (testdata and names beginning with a dot or an underscore) and nested
// modules, and it parses every file whose bytes name the package.
func nonTestImporters(t *testing.T, root, importPath string) (importers []string, scanned int) {
	t.Helper()
	quoted := []byte(strconv.Quote(importPath))
	err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if name == root {
				return nil
			}
			base := entry.Name()
			if base == "testdata" || base == "node_modules" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(name, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || !entry.Type().IsRegular() {
			return nil
		}
		scanned++
		raw, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		if !bytes.Contains(raw, quoted) {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, raw, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			if spec.Path.Value == string(quoted) {
				relative, err := filepath.Rel(root, name)
				if err != nil {
					return err
				}
				importers = append(importers, filepath.ToSlash(relative))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("module scan: %v", err)
	}
	return importers, scanned
}

// TestNoProgramImportsFixture keeps this package out of every non-test
// build. The internal directory already limits importers to the tools tree;
// the scan covers every non-test file of the module, so nothing that
// go list -deps reports for a command or tool can reach this package.
func TestNoProgramImportsFixture(t *testing.T) {
	root := moduleRoot(t)
	importers, scanned := nonTestImporters(t, root, fixturePath)
	if len(importers) != 0 {
		t.Fatalf("non-test files import the test-input builder: %q", importers)
	}
	t.Logf("scanned %d non-test Go files", scanned)
	// The same scan finds a known non-test import, so an empty result above
	// is not an empty scan.
	known, again := nonTestImporters(t, root, stagePath)
	if scanned < 100 || again != scanned || !slices.Contains(known, "tools/component-release/main.go") {
		t.Fatal("module import scan did not see the known importer")
	}
}
