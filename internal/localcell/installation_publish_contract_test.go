package localcell

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
)

func TestInstallationPublishSource(t *testing.T) {
	for _, platform := range []struct {
		name string
		call string
		flag string
	}{
		{"linux", "Renameat2", "RENAME_NOREPLACE"},
		{"darwin", "RenameatxNp", "RENAME_EXCL"},
	} {
		t.Run(platform.name, func(t *testing.T) {
			name := "installation_publish_" + platform.name + ".go"
			source, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("could not parse platform source (%T)", err)
			}
			if len(source.Imports) != 1 || source.Imports[0].Name != nil || source.Imports[0].Path.Value != `"golang.org/x/sys/unix"` {
				t.Fatal("the platform wrapper must bind unix to the expected package")
			}
			var wrapper *ast.FuncDecl
			for _, declaration := range source.Decls {
				fn, ok := declaration.(*ast.FuncDecl)
				if !ok || fn.Name.Name != "renameInstallationMarker" {
					continue
				}
				if wrapper != nil {
					t.Fatal("found more than one platform wrapper")
				}
				wrapper = fn
			}
			if wrapper == nil {
				t.Fatal("platform wrapper is missing")
			}
			want, err := parser.ParseFile(token.NewFileSet(), "", fmt.Sprintf(`package localcell
func renameInstallationMarker(parent int, temporary string) error {
	return unix.%s(parent, temporary, parent, ".witself-installation.json", unix.%s)
}
`, platform.call, platform.flag), parser.SkipObjectResolution)
			if err != nil {
				t.Fatal("could not parse the expected wrapper")
			}
			if !bytes.Equal(installationPublishAST(t, wrapper), installationPublishAST(t, want.Decls[0])) {
				t.Fatalf("wrapper must return one unix.%s operation using the held descriptor twice, the temporary leaf, the fixed installation marker leaf, and only unix.%s", platform.call, platform.flag)
			}
		})
	}
}

func installationPublishAST(t *testing.T, node ast.Node) []byte {
	t.Helper()
	var shape bytes.Buffer
	err := ast.Fprint(&shape, nil, node, func(_ string, value reflect.Value) bool {
		_, position := value.Interface().(token.Pos)
		return !position
	})
	if err != nil {
		t.Fatal("could not inspect the wrapper AST")
	}
	return shape.Bytes()
}
