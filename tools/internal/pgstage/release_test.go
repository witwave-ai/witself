package pgstage

import (
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestReleaseComponent(t *testing.T) {
	fixture := archiveFixtureFor(t)
	var entries []trust.InventoryEntry
	for _, row := range fixture.mapping.Members {
		entries = append(entries, trust.InventoryEntry{Path: row.Path, Mode: row.Mode, Executable: row.Mode == "0755", Size: row.Size, SHA256: row.SHA256})
	}
	slices.SortFunc(entries, func(a, b trust.InventoryEntry) int { return strings.Compare(a.Path, b.Path) })
	archive := fixtureArchive()
	archive.SHA256 = strings.Repeat("abcdef01", 8)
	schema := trust.Schema{Target: 222, AcceptedMin: 222, AcceptedMax: 222}
	c, err := ReleaseComponent(archive, entries, schema)
	if err != nil || c.Schema != schema || c.PostgreSQL == nil || c.PostgreSQL.Build != "abcdef01abcd" ||
		!slices.Equal(c.Inventory, entries) || !slices.Equal(c.PostgreSQL.RuntimeLibraries, []string{
		"postgresql/lib/libpq.so.5", "postgresql/lib/libpq.so.5.16", "postgresql/lib/libpqwalreceiver.so",
	}) {
		t.Fatal("release declaration differs from inspected inventory or requested schema")
	}
	t.Run("unknown", func(t *testing.T) {
		rows := append(slices.Clone(entries), trust.InventoryEntry{Path: "postgresql/unknown", Mode: "0644", SHA256: archive.SHA256})
		if _, err := ReleaseComponent(archive, rows, schema); err != errStageMember {
			t.Fatal("unclassified member passed stage mapping")
		}
	})
	for _, kind := range []string{"name", "format", "digest", "executable", "duplicate", "schema"} {
		t.Run(kind, func(t *testing.T) {
			a, s, rows := archive, schema, slices.Clone(entries)
			switch kind {
			case "name":
				a.Name = "other.zip"
			case "format":
				a.Format = "tar.gz"
			case "digest":
				a.SHA256 = "short"
			case "executable":
				rows[0].Executable = !rows[0].Executable
			case "duplicate":
				rows = append(rows, rows[0])
			case "schema":
				s.AcceptedMin++
			}
			if _, err := ReleaseComponent(a, rows, s); err == nil {
				t.Fatal("invalid release declaration accepted")
			}
		})
	}
}
