package servicebinding

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBindingStandardLibraryDependencyBoundary(t *testing.T) {
	for _, target := range []string{"linux", "darwin", "windows"} {
		t.Run(target, func(t *testing.T) {
			cmd := exec.Command("go", "list", "-deps", "-json", ".")
			for _, entry := range cmd.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				if !strings.EqualFold(key, "GOOS") && !strings.EqualFold(key, "GOARCH") && !strings.EqualFold(key, "CGO_ENABLED") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "GOOS="+target, "GOARCH=amd64", "CGO_ENABLED=0")
			raw, err := cmd.Output()
			if err != nil {
				t.Fatalf("go list failed for %s/amd64: %v", target, err)
			}
			const leaf = "github.com/witwave-ai/witself/internal/localcell/servicebinding"
			dec := json.NewDecoder(bytes.NewReader(raw))
			foundLeaf := false
			for dec.More() {
				var dependency struct {
					ImportPath string
					Standard   bool
				}
				if err := dec.Decode(&dependency); err != nil {
					t.Fatalf("invalid dependency listing for %s/amd64: %v", target, err)
				}
				if !dependency.Standard && dependency.ImportPath != leaf {
					t.Errorf("nonstandard dependency on %s/amd64: %q", target, dependency.ImportPath)
				}
				foundLeaf = foundLeaf || dependency.ImportPath == leaf
			}
			if !foundLeaf {
				t.Fatal("dependency listing omitted the servicebinding package")
			}
		})
	}
}

// bindingStartWork names what of a file runs when a program starts.
func bindingStartWork(t *testing.T, name string, source any) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("could not parse a source file (%T)", err)
	}
	var found []string
	for _, declaration := range file.Decls {
		switch declaration := declaration.(type) {
		case *ast.GenDecl:
			if declaration.Tok == token.VAR {
				found = append(found, "var")
			}
		case *ast.FuncDecl:
			if declaration.Recv == nil && declaration.Name.Name == "init" {
				found = append(found, "init")
			}
		}
	}
	return found
}

// A value that is made when a program starts would need a row in the server's
// dependency census once the server's graph holds this package.
func TestBindingNothingRunsAtStart(t *testing.T) {
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	sources := 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		sources++
		if found := bindingStartWork(t, name, nil); found != nil {
			t.Errorf("%s has %q at package level", name, found)
		}
	}
	if sources == 0 {
		t.Fatal("no source file was read")
	}
	for name, source := range map[string]string{
		"pattern": "var form = regexp.MustCompile(`^stable$`)",
		"error":   `var errRefused = errors.New("refused")`,
		"init":    "func init() {}",
	} {
		if found := bindingStartWork(t, name+".go", "package servicebinding\n"+source); len(found) != 1 {
			t.Errorf("the check misses the %s fixture", name)
		}
	}
}
