package localcell

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"
)

func TestUpdateCopyHasNoFileRemoval(t *testing.T) {
	const name = "update_copy_linux.go"
	source, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok {
			switch id.Name {
			case "Remove", "RemoveAll", "Unlink", "Unlinkat", "Rmdir", "SYS_UNLINK", "SYS_UNLINKAT", "SYS_RMDIR":
				t.Errorf("%s uses %s outside ticketed disposal", fset.Position(id.Pos()), id.Name)
			}
		}
		return true
	})
}
