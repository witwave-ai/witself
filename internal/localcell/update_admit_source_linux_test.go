package localcell

import (
	"go/ast"
	"strconv"
	"strings"
	"testing"
)

func TestUpdateColdAdmissionSourceContract(t *testing.T) {
	var row sourceParses
	defer row.close()
	const guard = "if err := o.source.admitUpdateSource(ctx); err != nil {"
	const syncEntry = "func (o updateColdObservation) syncUpdateColdWith("
	references := 0
	for name, source := range admissionReadSources(t) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := row.admissionReadOnlyParse(name, source)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok && selector.Sel.Name == "admitUpdateSource" {
				references++
			}
			return true
		})
		if name == "update_cold_linux.go" {
			_, after, _ := strings.Cut(strings.ReplaceAll(source, "\r\n", "\n"), syncEntry)
			_, body, _ := strings.Cut(after, "\n")
			if !strings.HasPrefix(strings.TrimSpace(body), guard) {
				t.Fatal("cold admission must precede every other step of syncUpdateColdWith")
			}
		}
	}
	if references != 1 {
		t.Fatalf("fresh cold admission has %d production references, want one", references)
	}
}

func TestUpdateZeroWaitPollSourceContract(t *testing.T) {
	var row sourceParses
	defer row.close()
	for name, source := range admissionReadSources(t) {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := row.admissionReadOnlyParse(name, source)
		if err != nil {
			t.Fatal(err)
		}
		for _, imported := range file.Imports {
			if imported.Path.Value != `"golang.org/x/sys/unix"` {
				continue
			}
			pkg := "unix"
			if imported.Name != nil {
				pkg = imported.Name.Name
			}
			for _, declaration := range file.Decls {
				if fn, ok := declaration.(*ast.FuncDecl); ok && name == "update_cold_linux.go" && fn.Recv == nil && fn.Name.Name == "pollUpdateNow" {
					continue
				}
				ast.Inspect(declaration, func(node ast.Node) bool {
					call, ok := node.(*ast.CallExpr)
					if !ok || len(call.Args) != 2 {
						return true
					}
					isPoll := false
					switch fun := ast.Unparen(call.Fun).(type) {
					case *ast.SelectorExpr:
						receiver, ok := fun.X.(*ast.Ident)
						isPoll = ok && receiver.Name == pkg && fun.Sel.Name == "Poll"
					case *ast.Ident:
						isPoll = pkg == "." && fun.Name == "Poll"
					}
					if wait, ok := ast.Unparen(call.Args[1]).(*ast.BasicLit); ok && isPoll {
						if value, err := strconv.ParseInt(wait.Value, 0, 64); err == nil && value == 0 {
							t.Errorf("%s: zero-wait unix.Poll must use pollUpdateNow", name)
						}
					}
					return true
				})
			}
		}
	}
}
