package localcell

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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
			"the target schemas are not those of this build. If "+pair.Target.Tag+" is already released, take its rows out of update/pair.go.")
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

// askUpdatePairs asks the real comparison whether this build could ever admit each row.
// The digest and the sequence of the target are stand-ins: only its signed set has them.
func askUpdatePairs(pairs []update.Pair, postgres string) []string {
	var wrong []string
	for _, pair := range pairs {
		if len(pair.EligibleSourceSchemas) == 0 {
			continue // checkUpdatePairsFit names this row
		}
		pair.Target.ManifestDigest, pair.Target.Sequence = strings.Repeat("0", 64), pair.Source.Sequence+1
		_, reason := update.AdmitPair([]update.Pair{pair}, update.Observed{
			Source: pair.Source, Target: pair.Target, Platform: update.Platform{OS: "linux", Arch: "amd64"},
			InstalledSchemas: pair.EligibleSourceSchemas[0],
			SourcePostgreSQL: "16." + strconv.FormatUint(pair.SourceMinMinor, 10), TargetPostgreSQL: postgres,
			LayoutVersion: LayoutVersion, PrincipalLayoutVersion: PrincipalLayoutVersion,
			RunningRelease: strings.TrimPrefix(pair.Target.Tag, "v"),
		})
		if reason != update.ReasonAllowed {
			wrong = append(wrong, pair.Source.Tag+": "+reason.String())
		}
	}
	return wrong
}

const updatePairsPostgresPins = "../../scripts/build-postgres16-linux.json"

// pinnedUpdatePostgres reads which PostgreSQL the component set of this build gets.
func pinnedUpdatePostgres(pins []byte) (string, error) {
	var got struct {
		Minor uint64 `json:"current_minor"`
	}
	if err := json.Unmarshal(pins, &got); err != nil {
		return "", err
	}
	if got.Minor == 0 {
		return "", errors.New("the pins name no current_minor")
	}
	return "16." + strconv.FormatUint(got.Minor, 10), nil
}

func readUpdatePairsFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestUpdatePairsFitThisBuild(t *testing.T) {
	postgres, err := pinnedUpdatePostgres(readUpdatePairsFile(t, updatePairsPostgresPins))
	if err != nil {
		t.Fatal(err)
	}
	pairs := update.ProductionPairs()
	var tags []string
	for _, pair := range pairs {
		tags = append(tags, pair.Source.Tag+" to "+pair.Target.Tag)
	}
	t.Log("update pairs: " + cmp.Or(strings.Join(tags, ", "), "none"))
	for _, text := range slices.Concat(checkUpdatePairsFit(pairs), askUpdatePairs(pairs, postgres)) {
		t.Error(text)
	}
}

// plainUpdatePair fits this build and has no migration. It has only what checkUpdatePairsFit reads.
func plainUpdatePair() update.Pair {
	built := update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	return update.Pair{
		Source:                update.Set{ManifestDigest: strings.Repeat("a", 64), Channel: "stable", Sequence: 4, Tag: "v1.2.3"},
		Target:                update.Set{Channel: "stable", Tag: "v1.2.5"},
		EligibleSourceSchemas: []update.Schemas{built}, TargetSchemas: built,
		LayoutVersion: LayoutVersion, PrincipalLayoutVersion: PrincipalLayoutVersion,
	}
}

func TestUpdatePairsFitRules(t *testing.T) {
	plain := plainUpdatePair()
	built := plain.TargetSchemas
	earlier := update.Schemas{Core: built.Core - 1, Sync: built.Sync}
	described, err := store.DescribeMigration(store.MigrationVersions(earlier), store.MigrationVersions(built))
	if err != nil {
		t.Fatal("cannot describe the last core migration")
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
		}, "v1.2.3: the target schemas are not those of this build. If v1.2.5 is already released, take its rows out of update/pair.go."},
		{"sync", func(p, _ *update.Pair) {
			p.TargetSchemas.Sync++
			p.EligibleSourceSchemas = []update.Schemas{p.TargetSchemas}
		}, "v1.2.3: the target schemas are not those of this build. If v1.2.5 is already released, take its rows out of update/pair.go."},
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

func TestUpdatePairsAskRules(t *testing.T) {
	postgres, err := pinnedUpdatePostgres(readUpdatePairsFile(t, updatePairsPostgresPins))
	if err != nil {
		t.Fatal(err)
	}
	minor, err := strconv.ParseUint(strings.TrimPrefix(postgres, "16."), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	good := plainUpdatePair()
	good.Platform, good.PostgreSQLMajor = update.Platform{OS: "linux", Arch: "amd64"}, 16
	good.SourceMinMinor, good.TargetMinMinor = minor, minor
	good.OldestSourceSequence = good.Source.Sequence
	for _, row := range []struct {
		name   string
		change func(pairs []update.Pair) []update.Pair
		want   []string
	}{
		{"good", func(p []update.Pair) []update.Pair { return p }, nil},
		{"target_minor", func(p []update.Pair) []update.Pair { p[0].TargetMinMinor++; return p }, []string{"v1.2.3: target_postgresql"}},
		{"platform", func(p []update.Pair) []update.Pair { p[0].Platform.Arch = "arm64"; return p }, []string{"v1.2.3: invalid_entry"}},
		{"target_tag", func(p []update.Pair) []update.Pair { p[0].Target.Tag = "1.2.5"; return p }, []string{"v1.2.3: running_release"}},
		{"no_entry", func(p []update.Pair) []update.Pair { p[0].EligibleSourceSchemas = nil; return p }, nil},
		{"second_row", func(p []update.Pair) []update.Pair {
			second := p[0]
			second.Source.ManifestDigest, second.Source.Tag = strings.Repeat("b", 64), "v1.2.4"
			second.Platform.Arch = "arm64"
			return append(p, second)
		}, []string{"v1.2.4: invalid_entry"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := askUpdatePairs(row.change([]update.Pair{good}), postgres); !slices.Equal(got, row.want) {
				t.Fatalf("the rows were judged %q, want %q", got, row.want)
			}
		})
	}
}

func TestUpdatePairsPostgresPin(t *testing.T) {
	raw := readUpdatePairsFile(t, updatePairsPostgresPins)
	postgres, err := pinnedUpdatePostgres(raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("other_minor", func(t *testing.T) {
		changed := bytes.Replace(raw, []byte(`"current_minor": `), []byte(`"current_minor": 9`), 1)
		want := "16.9" + strings.TrimPrefix(postgres, "16.")
		if got, err := pinnedUpdatePostgres(changed); err != nil || got != want {
			t.Fatalf("the version is %q (%v), want %q", got, err, want)
		}
	})
	t.Run("no_minor", func(t *testing.T) {
		if got, err := pinnedUpdatePostgres(bytes.Replace(raw, []byte(`"current_minor"`), []byte(`"other_minor"`), 1)); err == nil {
			t.Fatalf("pins without a minor give the version %q", got)
		}
	})
}

// The release document says for every value of a row where it comes from.
func TestUpdatePairsDocument(t *testing.T) {
	raw := readUpdatePairsFile(t, "../../docs/release-and-build.md")
	_, part, found := strings.Cut(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n#### What a pair is\n")
	part, _, ended := strings.Cut(part, "\n#")
	if !found || !ended {
		t.Fatal("the release document has no part on what a pair is")
	}
	var got []string
	for _, line := range regexp.MustCompile("(?m)^\\| `([^`]*)` \\|").FindAllStringSubmatch(part, -1) {
		got = append(got, line[1])
	}
	want := []string{"Channel", "Tag"}
	for _, member := range reflect.VisibleFields(reflect.TypeFor[update.Pair]()) {
		want = append(want, member.Name)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the table names %q, want %q", got, want)
	}
}
