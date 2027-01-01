package localcell

import (
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/store"
)

// checkUpdatePairsFit says what is wrong with the shipped rows of this build. Once a row
// and the signed set of its release are public, nobody can take the row back.
func checkUpdatePairsFit(pairs []update.Pair) []string {
	var wrong []string
	tags, digests := map[string]bool{}, map[string]bool{}
	for _, pair := range pairs {
		report := func(bad bool, text string) {
			if bad {
				wrong = append(wrong, pair.Source.Tag+": "+text)
			}
		}
		// Without a digest all entries would be equal, and a digest covers one range only.
		report(len(pair.EligibleSourceSchemas) != 1, "not exactly one source entry")
		report(pair.TargetSchemas != update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()},
			"the target schemas are not those of this build")
		if len(pair.EligibleSourceSchemas) != 0 {
			source := pair.EligibleSourceSchemas[0]
			if pair.MigrationDigest == "" {
				report(source != pair.TargetSchemas, "different schemas without a migration digest")
			} else {
				// The server program of this build asks the same function before it writes.
				described, err := store.DescribeMigration(store.MigrationVersions(source), store.MigrationVersions(pair.TargetSchemas))
				report(err != nil || described.Digest != pair.MigrationDigest, "the migration digest is not that of this range")
			}
		}
		report(pair.LayoutVersion != LayoutVersion, "another layout version")
		report(pair.PrincipalLayoutVersion != PrincipalLayoutVersion, "another principal layout version")
		report(pair.Target.Channel != pairs[0].Target.Channel || pair.Target.Tag != pairs[0].Target.Tag, "another target than the first row")
		report(tags[pair.Source.Tag], "the source tag stands twice")
		report(digests[pair.Source.ManifestDigest], "the source digest stands twice")
		tags[pair.Source.Tag], digests[pair.Source.ManifestDigest] = true, true
	}
	return wrong
}

func TestUpdatePairsFitThisBuild(t *testing.T) {
	for _, text := range checkUpdatePairsFit(update.ProductionPairs()) {
		t.Error(text)
	}
}

func TestUpdatePairsFitRules(t *testing.T) {
	built := update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	earlier := update.Schemas{Core: built.Core - 1, Sync: built.Sync}
	described, err := store.DescribeMigration(store.MigrationVersions(earlier), store.MigrationVersions(built))
	if err != nil {
		t.Fatal("cannot describe the last core migration")
	}
	plain := update.Pair{
		Source:                update.Set{ManifestDigest: strings.Repeat("a", 64), Channel: "stable", Sequence: 4, Tag: "v1.2.3"},
		Target:                update.Set{Channel: "stable", Tag: "v1.2.5"},
		EligibleSourceSchemas: []update.Schemas{built}, TargetSchemas: built,
		LayoutVersion: LayoutVersion, PrincipalLayoutVersion: PrincipalLayoutVersion,
	}
	migrated := plain
	migrated.Source.ManifestDigest, migrated.Source.Tag = strings.Repeat("b", 64), "v1.2.4"
	migrated.EligibleSourceSchemas, migrated.MigrationDigest = []update.Schemas{earlier}, described.Digest
	// The first row is plain and the second has a migration.
	for _, row := range []struct {
		name   string
		change func(plain, migrated *update.Pair)
		want   string
	}{
		{"good", func(*update.Pair, *update.Pair) {}, ""},
		{"entry_twice", func(p, _ *update.Pair) { p.EligibleSourceSchemas = []update.Schemas{built, built} }, "v1.2.3: not exactly one source entry"},
		{"no_entry", func(p, _ *update.Pair) { p.EligibleSourceSchemas = nil }, "v1.2.3: not exactly one source entry"},
		{"core", func(p, _ *update.Pair) {
			p.TargetSchemas.Core++
			p.EligibleSourceSchemas = []update.Schemas{p.TargetSchemas}
		}, "v1.2.3: the target schemas are not those of this build"},
		{"sync", func(p, _ *update.Pair) {
			p.TargetSchemas.Sync++
			p.EligibleSourceSchemas = []update.Schemas{p.TargetSchemas}
		}, "v1.2.3: the target schemas are not those of this build"},
		{"digest_missing", func(p, _ *update.Pair) { p.EligibleSourceSchemas = []update.Schemas{earlier} }, "v1.2.3: different schemas without a migration digest"},
		{"digest_other", func(_, m *update.Pair) { m.MigrationDigest = strings.Repeat("c", 64) }, "v1.2.4: the migration digest is not that of this range"},
		{"layout", func(p, _ *update.Pair) { p.LayoutVersion++ }, "v1.2.3: another layout version"},
		{"principal_layout", func(p, _ *update.Pair) { p.PrincipalLayoutVersion++ }, "v1.2.3: another principal layout version"},
		{"target_tag", func(_, m *update.Pair) { m.Target.Tag = "v1.2.6" }, "v1.2.4: another target than the first row"},
		{"target_channel", func(_, m *update.Pair) { m.Target.Channel = "other" }, "v1.2.4: another target than the first row"},
		{"source_tag_twice", func(p, m *update.Pair) { m.Source.Tag = p.Source.Tag }, "v1.2.3: the source tag stands twice"},
		{"source_digest_twice", func(p, m *update.Pair) { m.Source.ManifestDigest = p.Source.ManifestDigest }, "v1.2.4: the source digest stands twice"},
	} {
		t.Run(row.name, func(t *testing.T) {
			first, second := plain, migrated
			row.change(&first, &second)
			var want []string
			if row.want != "" {
				want = []string{row.want}
			}
			if got := checkUpdatePairsFit([]update.Pair{first, second}); !slices.Equal(got, want) {
				t.Fatalf("the rows were judged %q, want %q", got, want)
			}
		})
	}
}
