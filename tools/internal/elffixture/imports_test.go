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

// TestNoProgramImportsFixture refuses a non-test import of this package. The
// internal directory already limits importers to the tools tree. The check is
// textual: it reads the regular non-test Go files outside the directories
// nonTestImporters skips, parses only those whose bytes hold the package path
// as a plain interpreted string literal, and compares their import paths. It
// does not follow symbolic links, see an import spelled as a raw string
// literal or with escapes, or consult the go command's own package graph.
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
