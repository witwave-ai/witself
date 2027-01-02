package localcell

import (
	"embed"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// Only admission validators register fingerprints. Temporary entries are
// checked on release, retained entries after m.Run.
type admissionFingerprints struct {
	shared sync.Map // *sourceParse -> original fingerprint
}

var admissionParseCache admissionFingerprints

// Validators only. Keep the admission fingerprint check for every shared
// tree, on eviction for temporary texts and in TestMain for retained ones.
func (row *sourceParses) admissionEntry(name, source string) *sourceParse {
	p := row.entry(name, source, 0)
	p.admissionOnce.Do(func() {
		admissionParseCache.shared.Store(p, newAdmissionTreeFingerprint().sum(p.file))
	})
	return p
}

func (row *sourceParses) admissionReadOnlyParse(name, source string) (*ast.File, error) {
	p := row.admissionEntry(name, source)
	return p.file, p.err
}

func (p *sourceParse) verifyAdmission() {
	if fingerprint, ok := admissionParseCache.shared.LoadAndDelete(p); ok && newAdmissionTreeFingerprint().sum(p.file) != fingerprint {
		panic("admission parse cache entry mutated")
	}
}

func (c *admissionFingerprints) verify() bool {
	h := newAdmissionTreeFingerprint()
	ok := true
	c.shared.Range(func(key, fingerprint any) bool {
		ok = h.sum(key.(*sourceParse).file) == fingerprint
		return ok
	})
	return ok
}

type admissionTreeFingerprint struct {
	value   uint64
	inspect func(ast.Node) bool
}

// Bind the visitor once, outside the allocation-free fingerprint walk.
func newAdmissionTreeFingerprint() *admissionTreeFingerprint {
	h := &admissionTreeFingerprint{}
	h.inspect = h.visit
	return h
}

func (h *admissionTreeFingerprint) sum(file *ast.File) uint64 {
	h.value = 14695981039346656037
	if file != nil {
		ast.Inspect(file, h.inspect)
	}
	return h.value
}

func (h *admissionTreeFingerprint) number(value uint64) {
	for range 8 {
		h.value = (h.value ^ (value & 255)) * 1099511628211
		value >>= 8
	}
}

func (h *admissionTreeFingerprint) text(value string) {
	h.number(uint64(len(value)))
	for i := range len(value) {
		h.value = (h.value ^ uint64(value[i])) * 1099511628211
	}
}

func (h *admissionTreeFingerprint) visit(node ast.Node) bool {
	if node == nil {
		h.number(0) // Preserve child boundaries as well as preorder node values.
		return true
	}
	h.text(reflect.TypeOf(node).String())
	h.number(uint64(node.Pos()))
	h.number(uint64(node.End()))
	switch node := node.(type) {
	case *ast.Ident:
		h.text(node.Name)
	case *ast.BasicLit:
		h.number(uint64(node.Kind))
		h.text(node.Value)
	case *ast.UnaryExpr:
		h.number(uint64(node.Op))
	case *ast.BinaryExpr:
		h.number(uint64(node.Op))
	case *ast.AssignStmt:
		h.number(uint64(node.Tok))
	case *ast.IncDecStmt:
		h.number(uint64(node.Tok))
	case *ast.BranchStmt:
		h.number(uint64(node.Tok))
	case *ast.RangeStmt:
		h.number(uint64(node.Tok))
	case *ast.GenDecl:
		h.number(uint64(node.Tok))
	}
	return true
}

// These fixtures deliberately edit their trees. Give each a private parse
// and the same fingerprint verification used after the test run.
func admissionFingerprintFixture(t *testing.T, source string) (*ast.File, *admissionFingerprints) {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "fixture.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	cache := &admissionFingerprints{}
	cache.shared.Store(&sourceParse{file: file}, newAdmissionTreeFingerprint().sum(file))
	if !cache.verify() {
		t.Fatal("fingerprint fixture did not parse unchanged")
	}
	return file, cache
}

func TestAdmissionParseCacheFingerprint(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*ast.FuncDecl)
	}{
		{"DeleteStatement", func(fn *ast.FuncDecl) { fn.Body.List = fn.Body.List[1:] }},
		{"Identifier", func(fn *ast.FuncDecl) { fn.Name.Name = "g" }},
		{"Operator", func(fn *ast.FuncDecl) { fn.Body.List[0].(*ast.AssignStmt).Tok = token.ASSIGN }},
		{"StatementPosition", func(fn *ast.FuncDecl) { fn.Body.List[1].(*ast.ReturnStmt).Return++ }},
		{"StatementEnd", func(fn *ast.FuncDecl) { fn.Body.Rbrace++ }},
		{"LiteralValue", func(fn *ast.FuncDecl) { fn.Body.List[0].(*ast.AssignStmt).Rhs[0].(*ast.BasicLit).Value = "2" }},
		{"LiteralKind", func(fn *ast.FuncDecl) { fn.Body.List[0].(*ast.AssignStmt).Rhs[0].(*ast.BasicLit).Kind = token.FLOAT }},
	} {
		t.Run(test.name, func(t *testing.T) {
			file, cache := admissionFingerprintFixture(t, "package localcell; func f() int { x := 1; return x }")
			test.edit(file.Decls[0].(*ast.FuncDecl))
			if cache.verify() {
				t.Fatal("admission parse cache mutation was not detected")
			}
		})
	}
}

// Hoisting the last statement out of a nested block keeps the preorder node
// sequence and every position; only the child boundaries move.
func TestAdmissionParseCacheFingerprintChildBoundary(t *testing.T) {
	file, cache := admissionFingerprintFixture(t, "package localcell; func f() { { g(); h() } }")
	outer := file.Decls[0].(*ast.FuncDecl).Body
	inner := outer.List[0].(*ast.BlockStmt)
	outer.List = append(outer.List, inner.List[1])
	inner.List = inner.List[:1]
	if cache.verify() {
		t.Fatal("admission parse cache mutation was not detected")
	}
}

func TestAdmissionParseCacheReleaseGuard(t *testing.T) {
	var row sourceParses
	entry := row.admissionEntry("release_guard.go", "package localcell; func f() {}")
	if entry.err != nil {
		t.Fatal(entry.err)
	}
	// Simulate a mismatch without editing a shared tree.
	defer sourceFileSet.RemoveFile(sourceFileSet.File(entry.file.FileStart))
	sum := newAdmissionTreeFingerprint().sum(entry.file)
	if !admissionParseCache.shared.CompareAndSwap(entry, sum, ^sum) {
		t.Fatal("admission parse did not register its fingerprint")
	}
	defer func() {
		if recover() != "admission parse cache entry mutated" {
			t.Fatal("cache release did not reject the mutated entry")
		}
	}()
	row.close()
}

func TestAdmissionParseCacheFingerprintAllocations(t *testing.T) {
	file, _ := admissionFingerprintFixture(t, "package localcell; func f(x int) int { return x + 1 }")
	h := newAdmissionTreeFingerprint()
	if testing.AllocsPerRun(100, func() { h.sum(file) }) != 0 {
		t.Fatal("fingerprint walk allocated")
	}
}

// Embed source contracts so go test -overlay mutations are visible to the
// validator, including on platforms where runtime source reads use disk bytes.
//
//go:embed process_test.go update_admission_contract_test.go update_service_admission_contract_test.go service_maintenance_contract_test.go update_service_adapter_admission_contract_test.go windows_launch_contract_test.go service_native_progress_test.go
var admissionContractSources embed.FS

func admissionSelectorCall(expression ast.Expr, receiver, method string) (*ast.CallExpr, bool) {
	call, ok := expression.(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return nil, false
	}
	name, ok := selector.X.(*ast.Ident)
	return call, ok && name.Name == receiver && selector.Sel.Name == method
}

func TestAdmissionParseCachePostRunVerification(t *testing.T) {
	var row sourceParses
	defer row.close()
	source, err := admissionContractSources.ReadFile("process_test.go")
	if err != nil {
		t.Fatal("cannot read post-run cache source contract")
	}
	lf := strings.ReplaceAll(string(source), "\r\n", "\n")
	for _, variant := range []struct{ name, source string }{{"LF", lf}, {"CRLF", strings.ReplaceAll(lf, "\n", "\r\n")}} {
		t.Run(variant.name, func(t *testing.T) {
			file, err := row.parse("process_test.go", variant.source, 0)
			if err != nil {
				t.Fatal("post-run cache source contract did not parse")
			}
			var main *ast.FuncDecl
			for _, declaration := range file.Decls {
				if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == "TestMain" {
					main = fn
				}
			}
			if main == nil || main.Body == nil || len(main.Body.List) != 3 {
				t.Fatal("post-run cache verification missing")
			}
			run, ok := main.Body.List[0].(*ast.AssignStmt)
			if !ok || len(run.Lhs) != 1 || len(run.Rhs) != 1 || run.Tok != token.DEFINE {
				t.Fatal("post-run cache result was not retained")
			}
			result, ok := run.Lhs[0].(*ast.Ident)
			if !ok {
				t.Fatal("post-run cache result was not retained")
			}
			if call, ok := admissionSelectorCall(run.Rhs[0], "m", "Run"); !ok || len(call.Args) != 0 {
				t.Fatal("post-run cache verification must follow the tests")
			}
			guard, ok := main.Body.List[1].(*ast.IfStmt)
			if !ok || guard.Init != nil || guard.Else != nil {
				t.Fatal("post-run cache verification missing")
			}
			condition, ok := guard.Cond.(*ast.UnaryExpr)
			if !ok || condition.Op != token.NOT {
				t.Fatal("post-run cache verification missing")
			}
			if call, ok := admissionSelectorCall(condition.X, "admissionParseCache", "verify"); !ok || len(call.Args) != 0 {
				t.Fatal("post-run cache verification missing")
			}
			if len(guard.Body.List) != 2 {
				t.Fatal("post-run cache failure must report and fail")
			}
			diagnostic, ok := guard.Body.List[0].(*ast.ExprStmt)
			if !ok {
				t.Fatal("post-run cache fatal diagnostic missing")
			}
			call, ok := admissionSelectorCall(diagnostic.X, "fmt", "Fprintln")
			if !ok || len(call.Args) != 2 {
				t.Fatal("post-run cache fatal diagnostic missing")
			}
			stderr, ok := call.Args[0].(*ast.SelectorExpr)
			if !ok {
				t.Fatal("post-run cache fatal diagnostic missing")
			}
			output, ok := stderr.X.(*ast.Ident)
			if !ok || output.Name != "os" || stderr.Sel.Name != "Stderr" {
				t.Fatal("post-run cache fatal diagnostic missing")
			}
			message, ok := call.Args[1].(*ast.BasicLit)
			if !ok || message.Kind != token.STRING || message.Value != `"admission parse cache entry mutated"` {
				t.Fatal("post-run cache fatal diagnostic changed")
			}
			failed, ok := guard.Body.List[1].(*ast.AssignStmt)
			if !ok || failed.Tok != token.ASSIGN || len(failed.Lhs) != 1 || len(failed.Rhs) != 1 {
				t.Fatal("post-run cache failure did not change exit status")
			}
			failedResult, ok := failed.Lhs[0].(*ast.Ident)
			if !ok || failedResult.Name != result.Name {
				t.Fatal("post-run cache failure did not change exit status")
			}
			status, ok := failed.Rhs[0].(*ast.BasicLit)
			if !ok || status.Kind != token.INT || status.Value != "1" {
				t.Fatal("post-run cache failure did not change exit status")
			}
			exit, ok := main.Body.List[2].(*ast.ExprStmt)
			if !ok {
				t.Fatal("post-run cache result was not returned")
			}
			exitCall, ok := admissionSelectorCall(exit.X, "os", "Exit")
			if !ok || len(exitCall.Args) != 1 {
				t.Fatal("post-run cache result was not returned")
			}
			exitResult, ok := exitCall.Args[0].(*ast.Ident)
			if !ok || exitResult.Name != result.Name {
				t.Fatal("post-run cache result was not returned")
			}
		})
	}
}

func TestAdmissionMutableParsersStayFresh(t *testing.T) {
	var row sourceParses
	defer row.close()
	for _, fixture := range []struct {
		file  string
		names []string
	}{
		{"update_admission_contract_test.go", []string{"admissionStatements", "admissionMutateFunction", "admissionEditStatements", "admissionApprovedOwners", "TestMaintenanceFenceAdmissionSourceContractMutations", "TestMaintenanceFenceAdmissionAppendixC"}},
		{"update_service_admission_contract_test.go", []string{"serviceAdmissionFunction", "serviceAdmissionInsert", "serviceAdmissionEditAt"}},
		{"service_maintenance_contract_test.go", []string{"maintenanceHostMutateDecision", "maintenanceHostSchedulerMutationFixtures"}},
		{"update_service_adapter_admission_contract_test.go", []string{"TestWindowsTaskMaintenanceAdmissionSourceContract"}},
		{"windows_launch_contract_test.go", []string{"TestWindowsPostgresCommandContractMutations"}},
		{"service_native_progress_test.go", []string{"TestNativeServiceProgressSourceContract"}},
	} {
		source, err := admissionContractSources.ReadFile(fixture.file)
		if err != nil {
			t.Fatal("cannot read fresh-parser source contract")
		}
		lf := strings.ReplaceAll(string(source), "\r\n", "\n")
		for _, variant := range []struct{ name, source string }{{"LF", lf}, {"CRLF", strings.ReplaceAll(lf, "\n", "\r\n")}} {
			t.Run(fixture.file+"/"+variant.name, func(t *testing.T) {
				file, err := row.parse(fixture.file, variant.source, 0)
				if err != nil {
					t.Fatal("fresh-parser source contract did not parse")
				}
				for _, name := range fixture.names {
					found := false
					for _, declaration := range file.Decls {
						fn, ok := declaration.(*ast.FuncDecl)
						if !ok || fn.Name.Name != name {
							continue
						}
						found = true
						ast.Inspect(fn, func(node ast.Node) bool {
							switch n := node.(type) {
							case *ast.Ident:
								switch n.Name {
								case "admissionReadOnlyParse", "admissionEntry", "fileIdentityParse", "updateAbortTypedSources", "sourceCache":
									t.Error("mutation builder used the read-only parse cache")
								}
							case *ast.SelectorExpr:
								switch n.Sel.Name {
								case "entry", "parse", "parseDisk":
									t.Error("mutation builder used the read-only parse cache")
								}
							}
							return true
						})
					}
					if !found {
						t.Error("fresh-parser source contract lost a mutation builder")
					}
				}
			})
		}
	}
}
