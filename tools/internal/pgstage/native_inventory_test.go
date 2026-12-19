package pgstage

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func verifiedArchive(t *testing.T, n nativeInputs) trust.Component {
	t.Helper()
	declared := n.selection.Archive
	archive, entries, err := trust.InspectArchive(t.Context(), n.archive, "zip")
	if err != nil || archive.Name != archiveName || archive.Size != declared.Size || archive.SHA256 != declared.SHA256 {
		t.Fatal("verified archive identity mismatch")
	}
	component, err := declaredComponent(n.inventory, archive, n.selection.SchemaTarget)
	if err != nil || !slices.Equal(component.Inventory, entries) {
		t.Fatal("verified archive inventory mismatch")
	}
	return component
}

func extractVerifiedMembers(t *testing.T, n nativeInputs, c trust.Component, tree string) {
	t.Helper()
	if err := trust.ExtractVerified(t.Context(), n.archive, c, tree); err != nil {
		t.Fatal("verified extraction failed")
	}
	if err := trust.RecheckInventory(tree, c); err != nil {
		t.Fatal("verified extraction inventory mismatch")
	}
}

func TestPostgres16NativeInventory(t *testing.T) {
	n := selectedArtifacts(t, phaseB)
	component := verifiedArchive(t, n)
	tree := filepath.Join(t.TempDir(), "postgresql")
	extractVerifiedMembers(t, n, component, tree)
	if err := checkELFClosure(tree, n.inventory); err != nil {
		t.Fatal(err)
	}
}
