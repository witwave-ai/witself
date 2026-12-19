package pgstage

import (
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestPostgres16FunctionTree(t *testing.T) {
	n := selectedArtifacts(t, phaseB)
	c := verifiedArchive(t, n)
	r := n.selection.Relocation
	tree := extractedTree(r.Prefixes[1])
	if r.SelectedBin != filepath.Join(tree, "postgresql", "bin") {
		t.Fatal("function tree bin selection mismatch")
	}
	if err := trust.RecheckInventory(tree, c); err != nil {
		t.Fatal("function tree inventory mismatch")
	}
}
