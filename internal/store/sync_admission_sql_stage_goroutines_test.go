package store

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// TestSyncDStageGoroutinesReportOnTheTest (A111, RB N9): no call that can end
// a test runs off the test's goroutine in the stage's test files. A goroutine
// started there touches neither t nor a fixture's method nor an assertion
// helper; it sends its result over a channel, and the test's goroutine
// reports it with the leaf's own text. go vet does not see an assertion that
// reaches t.Fatal through syncDAssert, so the files are read here. The
// reserve's test files (piece FIN1, A112 N8) are read by the same rule.
func TestSyncDStageGoroutinesReportOnTheTest(t *testing.T) {
	files, err := filepath.Glob("sync_admission_sql_stage*_test.go")
	syncDAssert(t, err == nil && len(files) >= 5, "stage goroutines: the stage's test files were not found")
	reserve, err := filepath.Glob("sync_admission_sql_reserve*_test.go")
	syncDAssert(t, err == nil && len(reserve) >= 4, "stage goroutines: the reserve's test files were not found")
	files = append(files, reserve...)
	inReserve := map[string]bool{}
	for _, name := range reserve {
		inReserve[name] = true
	}
	reserveGoroutines := 0
	forbidden := map[string]bool{"syncDAssert": true, "syncDExec": true, "syncDSeed": true}
	fixtures := map[string]bool{"t": true, "f": true, "g": true, "p": true}
	goroutines := 0
	for _, name := range files {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, name, nil, 0)
		syncDAssert(t, err == nil, "stage goroutines: "+name+" does not parse")
		ast.Inspect(file, func(n ast.Node) bool {
			g, ok := n.(*ast.GoStmt)
			if !ok {
				return true
			}
			goroutines++
			if inReserve[name] {
				reserveGoroutines++
			}
			at := fset.Position(g.Pos()).String()
			body, ok := g.Call.Fun.(*ast.FuncLit)
			syncDAssert(t, ok, "stage goroutines: the goroutine at "+at+" is not a function literal")
			sends := false
			ast.Inspect(body.Body, func(m ast.Node) bool {
				switch m := m.(type) {
				case *ast.SendStmt:
					sends = true
				case *ast.Ident:
					syncDAssert(t, m.Name != "t", "stage goroutines: the goroutine at "+at+" uses the test")
				case *ast.CallExpr:
					switch fn := m.Fun.(type) {
					case *ast.Ident:
						syncDAssert(t, !forbidden[fn.Name], "stage goroutines: the goroutine at "+at+" calls an assertion helper")
					case *ast.SelectorExpr:
						x, ok := fn.X.(*ast.Ident)
						syncDAssert(t, !ok || !fixtures[x.Name], "stage goroutines: the goroutine at "+at+" calls a method of the test or a fixture")
					}
				}
				return true
			})
			syncDAssert(t, sends, "stage goroutines: the goroutine at "+at+" does not send its result to the test")
			return true
		})
	}
	syncDAssert(t, goroutines >= 1, "stage goroutines: no goroutine was found")
	syncDAssert(t, reserveGoroutines >= 1, "stage goroutines: no goroutine was found in the reserve's test files")
}
