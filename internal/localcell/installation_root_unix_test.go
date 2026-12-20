//go:build linux || darwin

package localcell

import (
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestCreatedInstallationRoot(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(parent, "cell")
	if err := trust.CreateInstallation(t.Context(), root, "lc_abcdefghijklmnop"); err != nil {
		t.Fatal(err)
	}
	if err := validatePrivateTreeRetried(root); err != nil {
		t.Fatalf("private tree rejected the installation: %v", err)
	}
	cell := &Cell{cfg: Config{Root: root}}
	if err := cell.validateRoot(false); err != nil {
		t.Fatalf("cell rejected the installation: %v", err)
	}
}
