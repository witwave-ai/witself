package pgstage

import (
	"fmt"
	"os"
	"testing"
)

func selectedArtifacts(t *testing.T, phase string) nativeInputs {
	t.Helper()
	root := os.Getenv(selectorKey)
	if root == "" {
		if os.Getenv(requireNativeKey) == "1" {
			t.Fatal("missing native artifact selection")
		}
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no native PostgreSQL artifacts\n", t.Name())
		t.Skip("no native PostgreSQL artifacts")
	}
	n, err := loadNativeInputs(root, phase)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPostgres16StageMeasure(t *testing.T) {
	n := selectedArtifacts(t, phaseA)
	if err := checkELFClosure(n.tree, n.inventory); err != nil {
		t.Fatal(err)
	}
	m, err := measureCompact(n.inventory, n.aliases, n.selection.SchemaTarget)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s", m.receipt())
}
