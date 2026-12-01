package main

import (
	"go/ast"
	"go/doc"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

func TestStoreTestInventorySourceContract(t *testing.T) {
	names := storeTestNames(t)
	for _, entry := range append(slices.Clone(exclusiveStoreTests), pinnedStoreTest) {
		if !slices.Contains(names, entry.name) {
			t.Errorf("inventory member %q is not a top-level store test", entry.name)
		}
		if entry.reason == "" {
			t.Errorf("inventory member %q has no documented reason", entry.name)
		}
	}
}

// storeTestNames reads the runnable parents from Go source without building store.
func storeTestNames(t *testing.T) []string {
	t.Helper()
	paths, err := filepath.Glob("../../store/*_test.go")
	if err != nil || len(paths) == 0 {
		t.Fatalf("locate store test sources: found %d files, error %v", len(paths), err)
	}
	var names []string
	for _, path := range paths {
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ParseComments|parser.SkipObjectResolution)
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
