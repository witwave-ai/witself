package update

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func pairFixture() Pair {
	return Pair{
		Source:                 Set{ManifestDigest: strings.Repeat("a", 64), Channel: "stable", Sequence: 4, Tag: "v1.2.3"},
		Target:                 Set{ManifestDigest: strings.Repeat("b", 64), Channel: "stable", Sequence: 6, Tag: "v1.2.5"},
		OldestSourceSequence:   4,
		Platform:               Platform{OS: "linux", Arch: "amd64"},
		EligibleSourceSchemas:  []Schemas{{Core: 21, Sync: 31}, {Core: 23, Sync: 33}},
		TargetSchemas:          Schemas{Core: 24, Sync: 34},
		PostgreSQLMajor:        16,
		SourceMinMinor:         9,
		TargetMinMinor:         10,
		LayoutVersion:          2,
		PrincipalLayoutVersion: 1,
		MigrationDigest:        strings.Repeat("c", 64),
	}
}

func observePair(p Pair) Observed {
	major := strconv.FormatUint(p.PostgreSQLMajor, 10)
	o := Observed{
		Source:                 p.Source,
		Target:                 p.Target,
		Platform:               p.Platform,
		SourcePostgreSQL:       major + "." + strconv.FormatUint(p.SourceMinMinor, 10),
		TargetPostgreSQL:       major + "." + strconv.FormatUint(p.TargetMinMinor, 10),
		LayoutVersion:          p.LayoutVersion,
		PrincipalLayoutVersion: p.PrincipalLayoutVersion,
		RunningRelease:         strings.TrimPrefix(p.Target.Tag, "v"),
	}
	if len(p.EligibleSourceSchemas) > 0 {
		o.InstalledSchemas = p.EligibleSourceSchemas[0]
	}
	return o
}

func checkResult(t *testing.T, got Pair, reason Reason, want Pair, wantReason Reason) {
	t.Helper()
	if reason != wantReason {
		t.Fatalf("reason = %q, want %q", reason, wantReason)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatal("returned pair differs from expected pair")
	}
}

func TestAdmitPairAllowed(t *testing.T) {
	tests := []struct {
		name  string
		entry func(*Pair)
		seen  func(*Observed)
	}{
		{name: "exact"},
		{name: "tested_source_above_compatibility_floor", entry: func(p *Pair) { p.OldestSourceSequence-- }},
		{name: "digits_in_digest", entry: func(p *Pair) { p.Source.ManifestDigest = strings.Repeat("09af", 16) }},
		{name: "second_eligible_schema_pair", seen: func(o *Observed) { o.InstalledSchemas = Schemas{Core: 23, Sync: 33} }},
		{name: "dev_program", seen: func(o *Observed) { o.RunningRelease = "dev" }},
		{name: "no_migration_equal_schemas", entry: func(p *Pair) {
			p.MigrationDigest = ""
			p.EligibleSourceSchemas = []Schemas{p.TargetSchemas}
		}},
		{name: "equal_schema_versions_with_migration", entry: func(p *Pair) {
			p.TargetSchemas = p.EligibleSourceSchemas[1]
		}},
		{name: "largest_target_sequence", entry: func(p *Pair) { p.Target.Sequence = math.MaxUint64 }},
		{name: "largest_consecutive_sequences", entry: func(p *Pair) {
			p.Source.Sequence, p.Target.Sequence = math.MaxUint64-1, math.MaxUint64
		}},
		{name: "zero_minor", entry: func(p *Pair) { p.SourceMinMinor, p.TargetMinMinor = 0, 0 }},
		{name: "largest_minor", entry: func(p *Pair) { p.SourceMinMinor, p.TargetMinMinor = math.MaxUint64, math.MaxUint64 }},
		{name: "source_above_floor", seen: func(o *Observed) { o.SourcePostgreSQL = "16.10" }},
		{name: "target_above_floor", seen: func(o *Observed) { o.TargetPostgreSQL = "16.100" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := pairFixture()
			if tc.entry != nil {
				tc.entry(&p)
			}
			o := observePair(p)
			if tc.seen != nil {
				tc.seen(&o)
			}
			got, reason := AdmitPair([]Pair{p}, o)
			checkResult(t, got, reason, p, ReasonAllowed)
		})
	}
}

func TestAdmitPairSourceBelowCompatibilityFloor(t *testing.T) {
	p := pairFixture()
	p.OldestSourceSequence = 5
	got, reason := AdmitPair([]Pair{p}, observePair(p))
	checkResult(t, got, reason, Pair{}, ReasonSource)
}

func TestAdmitPairSetLabels(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Pair)
		want   Reason
	}{
		{"at_bounds", func(p *Pair) {
			p.Source.Channel = strings.Repeat("c", 63) + "~"
			p.Target.Channel = p.Source.Channel
			p.Source.Tag = "!" + strings.Repeat("s", 127)
			p.Target.Tag = "v" + strings.Repeat("t", 126) + "~"
			p.Target.Sequence = math.MaxUint64
		}, ReasonAllowed},
		{"channel_above_bound", func(p *Pair) {
			p.Source.Channel = strings.Repeat("c", 65)
			p.Target.Channel = p.Source.Channel
		}, ReasonInvalidEntry},
		{"tag_above_bound", func(p *Pair) { p.Target.Tag = "v" + strings.Repeat("t", 128) }, ReasonInvalidEntry},
		{"digest_above_bound", func(p *Pair) { p.Target.ManifestDigest += "b" }, ReasonInvalidEntry},
		{"channel_below_printable", func(p *Pair) {
			p.Source.Channel = "stable "
			p.Target.Channel = p.Source.Channel
		}, ReasonInvalidEntry},
		{"tag_above_printable", func(p *Pair) { p.Target.Tag += "\x7f" }, ReasonInvalidEntry},
		{"forward_separator", func(p *Pair) { p.Target.Tag += "/" }, ReasonInvalidEntry},
		{"back_separator", func(p *Pair) { p.Target.Tag += "\\" }, ReasonInvalidEntry},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := pairFixture()
			tc.change(&p)
			var want Pair
			if tc.want == ReasonAllowed {
				want = p
			}
			got, reason := AdmitPair([]Pair{p}, observePair(p))
			checkResult(t, got, reason, want, tc.want)
		})
	}
}

func TestAdmitPairObservation(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Observed)
		want   Reason
	}{
		{"platform_os", func(o *Observed) { o.Platform.OS = "darwin" }, ReasonPlatform},
		{"platform_arch", func(o *Observed) { o.Platform.Arch = "arm64" }, ReasonPlatform},
		{"source_digest", func(o *Observed) { o.Source.ManifestDigest = strings.Repeat("d", 64) }, ReasonSource},
		{"source_channel", func(o *Observed) { o.Source.Channel = "other" }, ReasonSource},
		{"source_sequence_lower", func(o *Observed) { o.Source.Sequence-- }, ReasonSource},
		{"source_sequence_higher", func(o *Observed) { o.Source.Sequence++ }, ReasonSource},
		{"source_tag_earlier", func(o *Observed) { o.Source.Tag = "v1.2.2" }, ReasonSource},
		{"source_tag_later", func(o *Observed) { o.Source.Tag = "v1.2.4" }, ReasonSource},
		{"target_digest", func(o *Observed) { o.Target.ManifestDigest = strings.Repeat("d", 64) }, ReasonTarget},
		{"target_channel", func(o *Observed) { o.Target.Channel = "other" }, ReasonTarget},
		{"target_sequence_lower", func(o *Observed) { o.Target.Sequence-- }, ReasonTarget},
		{"target_sequence_higher", func(o *Observed) { o.Target.Sequence++ }, ReasonTarget},
		{"target_tag_earlier", func(o *Observed) { o.Target.Tag = "v1.2.4" }, ReasonTarget},
		{"target_tag_later", func(o *Observed) { o.Target.Tag = "v1.2.6" }, ReasonTarget},
		{"running_release_earlier", func(o *Observed) { o.RunningRelease = "1.2.4" }, ReasonRelease},
		{"running_release_later", func(o *Observed) { o.RunningRelease = "1.2.6" }, ReasonRelease},
		{"running_release_empty", func(o *Observed) { o.RunningRelease = "" }, ReasonRelease},
		{"running_release_snapshot", func(o *Observed) { o.RunningRelease = "1.2.5-SNAPSHOT" }, ReasonRelease},
		{"installed_core_lower", func(o *Observed) { o.InstalledSchemas.Core-- }, ReasonSchemas},
		{"installed_core_between", func(o *Observed) { o.InstalledSchemas.Core++ }, ReasonSchemas},
		{"installed_sync_lower", func(o *Observed) { o.InstalledSchemas.Sync-- }, ReasonSchemas},
		{"installed_sync_between", func(o *Observed) { o.InstalledSchemas.Sync++ }, ReasonSchemas},
		{"schemas_mixed_core", func(o *Observed) { o.InstalledSchemas.Core = 23 }, ReasonSchemas},
		{"schemas_mixed_sync", func(o *Observed) { o.InstalledSchemas.Sync = 33 }, ReasonSchemas},
		{"source_postgres_below_floor", func(o *Observed) { o.SourcePostgreSQL = "16.8" }, ReasonSourcePostgreSQL},
		{"source_postgres_lower_major", func(o *Observed) { o.SourcePostgreSQL = "15.9" }, ReasonSourcePostgreSQL},
		{"source_postgres_higher_major", func(o *Observed) { o.SourcePostgreSQL = "17.9" }, ReasonSourcePostgreSQL},
		{"source_postgres_empty", func(o *Observed) { o.SourcePostgreSQL = "" }, ReasonSourcePostgreSQL},
		{"source_postgres_unknown", func(o *Observed) { o.SourcePostgreSQL = "unknown" }, ReasonSourcePostgreSQL},
		{"source_postgres_minor_only", func(o *Observed) { o.SourcePostgreSQL = "9" }, ReasonSourcePostgreSQL},
		{"source_postgres_major_only", func(o *Observed) { o.SourcePostgreSQL = "16" }, ReasonSourcePostgreSQL},
		{"source_postgres_missing_minor", func(o *Observed) { o.SourcePostgreSQL = "16." }, ReasonSourcePostgreSQL},
		{"source_postgres_major_leading_zero", func(o *Observed) { o.SourcePostgreSQL = "016.9" }, ReasonSourcePostgreSQL},
		{"source_postgres_minor_leading_zero", func(o *Observed) { o.SourcePostgreSQL = "16.09" }, ReasonSourcePostgreSQL},
		{"source_postgres_suffix", func(o *Observed) { o.SourcePostgreSQL = "16.9beta" }, ReasonSourcePostgreSQL},
		{"source_postgres_third_component", func(o *Observed) { o.SourcePostgreSQL = "16.9.1" }, ReasonSourcePostgreSQL},
		{"source_postgres_signed_minor", func(o *Observed) { o.SourcePostgreSQL = "16.+9" }, ReasonSourcePostgreSQL},
		{"source_postgres_whitespace", func(o *Observed) { o.SourcePostgreSQL = "16.9 " }, ReasonSourcePostgreSQL},
		{"target_postgres_below_floor", func(o *Observed) { o.TargetPostgreSQL = "16.9" }, ReasonTargetPostgreSQL},
		{"target_postgres_lower_major", func(o *Observed) { o.TargetPostgreSQL = "15.10" }, ReasonTargetPostgreSQL},
		{"target_postgres_higher_major", func(o *Observed) { o.TargetPostgreSQL = "17.10" }, ReasonTargetPostgreSQL},
		{"target_postgres_empty", func(o *Observed) { o.TargetPostgreSQL = "" }, ReasonTargetPostgreSQL},
		{"target_postgres_unknown", func(o *Observed) { o.TargetPostgreSQL = "unknown" }, ReasonTargetPostgreSQL},
		{"target_postgres_leading_zero", func(o *Observed) { o.TargetPostgreSQL = "16.010" }, ReasonTargetPostgreSQL},
		{"target_postgres_suffix", func(o *Observed) { o.TargetPostgreSQL = "16.10beta" }, ReasonTargetPostgreSQL},
		{"target_postgres_minor_overflow", func(o *Observed) { o.TargetPostgreSQL = "16.18446744073709551616" }, ReasonTargetPostgreSQL},
		{"postgres_downgrade_above_floors", func(o *Observed) { o.SourcePostgreSQL = "16.11" }, ReasonPostgreSQLDowngrade},
		{"layout_lower", func(o *Observed) { o.LayoutVersion-- }, ReasonLayout},
		{"layout_higher", func(o *Observed) { o.LayoutVersion++ }, ReasonLayout},
		{"principal_layout_lower", func(o *Observed) { o.PrincipalLayoutVersion-- }, ReasonPrincipalLayout},
		{"principal_layout_higher", func(o *Observed) { o.PrincipalLayoutVersion++ }, ReasonPrincipalLayout},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := pairFixture()
			o := observePair(p)
			tc.change(&o)
			got, reason := AdmitPair([]Pair{p}, o)
			checkResult(t, got, reason, Pair{}, tc.want)
		})
	}
}

func TestAdmitPairInvalidEntry(t *testing.T) {
	tests := []struct {
		name   string
		change func(*Pair)
	}{
		{"source_digest_missing", func(p *Pair) { p.Source.ManifestDigest = "" }},
		{"target_digest_wrong_length", func(p *Pair) { p.Target.ManifestDigest = strings.Repeat("b", 63) }},
		{"target_digest_nonhex", func(p *Pair) { p.Target.ManifestDigest = strings.Repeat("g", 64) }},
		{"target_digest_uppercase", func(p *Pair) { p.Target.ManifestDigest = strings.Repeat("B", 64) }},
		{"digest_unchanged", func(p *Pair) { p.Target.ManifestDigest = p.Source.ManifestDigest }},
		{"channel_changed", func(p *Pair) { p.Target.Channel = "other" }},
		{"source_channel_missing", func(p *Pair) { p.Source.Channel = "" }},
		{"target_channel_missing", func(p *Pair) { p.Target.Channel = "" }},
		{"both_channels_missing", func(p *Pair) { p.Source.Channel, p.Target.Channel = "", "" }},
		{"source_sequence_zero", func(p *Pair) { p.Source.Sequence = 0 }},
		{"target_sequence_zero", func(p *Pair) { p.Target.Sequence = 0 }},
		{"target_sequence_equal", func(p *Pair) { p.Target.Sequence = p.Source.Sequence }},
		{"target_sequence_earlier", func(p *Pair) { p.Target.Sequence = p.Source.Sequence - 1 }},
		{"compatibility_floor_unset", func(p *Pair) { p.OldestSourceSequence = 0 }},
		{"compatibility_floor_at_target", func(p *Pair) { p.OldestSourceSequence = p.Target.Sequence }},
		{"source_tag_missing", func(p *Pair) { p.Source.Tag = "" }},
		{"target_tag_missing", func(p *Pair) { p.Target.Tag = "" }},
		{"platform_os", func(p *Pair) { p.Platform.OS = "darwin" }},
		{"platform_arch", func(p *Pair) { p.Platform.Arch = "arm64" }},
		{"postgres_major_lower", func(p *Pair) { p.PostgreSQLMajor = 15 }},
		{"postgres_major_higher", func(p *Pair) { p.PostgreSQLMajor = 17 }},
		{"target_minor_floor_earlier", func(p *Pair) { p.TargetMinMinor = p.SourceMinMinor - 1 }},
		{"layout_zero", func(p *Pair) { p.LayoutVersion = 0 }},
		{"principal_layout_zero", func(p *Pair) { p.PrincipalLayoutVersion = 0 }},
		{"principal_layout_negative", func(p *Pair) { p.PrincipalLayoutVersion = -1 }},
		{"no_eligible_schemas", func(p *Pair) { p.EligibleSourceSchemas = nil }},
		{"source_core_negative", func(p *Pair) { p.EligibleSourceSchemas[1].Core = -1 }},
		{"source_sync_negative", func(p *Pair) { p.EligibleSourceSchemas[1].Sync = -1 }},
		{"target_core_before_second_source", func(p *Pair) { p.TargetSchemas.Core = 22 }},
		{"target_sync_before_second_source", func(p *Pair) { p.TargetSchemas.Sync = 32 }},
		{"migration_digest_invalid", func(p *Pair) { p.MigrationDigest = "unknown" }},
		{"migration_digest_missing", func(p *Pair) { p.MigrationDigest = "" }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := pairFixture()
			tc.change(&p)
			got, reason := AdmitPair([]Pair{p}, observePair(p))
			checkResult(t, got, reason, Pair{}, ReasonInvalidEntry)
		})
	}
}

func TestAdmitPairNoMigration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Schemas)
	}{
		{"core_changes", func(s *Schemas) { s.Core++ }},
		{"sync_changes", func(s *Schemas) { s.Sync++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pairFixture()
			p.MigrationDigest = ""
			p.EligibleSourceSchemas = []Schemas{p.TargetSchemas}
			tc.change(&p.TargetSchemas)
			got, reason := AdmitPair([]Pair{p}, observePair(p))
			checkResult(t, got, reason, Pair{}, ReasonInvalidEntry)
		})
	}
}

func TestAdmitPairNoMigrationSecondEligibleSchema(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Schemas)
	}{
		{"core_changes", func(s *Schemas) { s.Core-- }},
		{"sync_changes", func(s *Schemas) { s.Sync-- }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pairFixture()
			p.MigrationDigest = ""
			p.EligibleSourceSchemas = []Schemas{p.TargetSchemas, p.TargetSchemas}
			tc.change(&p.EligibleSourceSchemas[1])
			got, reason := AdmitPair([]Pair{p}, observePair(p))
			checkResult(t, got, reason, Pair{}, ReasonInvalidEntry)
		})
	}
}

func TestAdmitPairExactVersionWithoutFloor(t *testing.T) {
	p := pairFixture()
	p.SourceMinMinor, p.TargetMinMinor = 0, 0
	for _, tc := range []struct {
		name   string
		change func(*Observed)
		want   Reason
	}{
		{"source", func(o *Observed) { o.SourcePostgreSQL = "" }, ReasonSourcePostgreSQL},
		{"target", func(o *Observed) { o.TargetPostgreSQL = "" }, ReasonTargetPostgreSQL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := observePair(p)
			tc.change(&o)
			got, reason := AdmitPair([]Pair{p}, o)
			checkResult(t, got, reason, Pair{}, tc.want)
		})
	}
}

func TestAdmitPairReasonOrder(t *testing.T) {
	t.Run("invalid_entry_before_platform", func(t *testing.T) {
		p := pairFixture()
		o := observePair(p)
		p.MigrationDigest = ""
		o.Platform.OS = "darwin"
		got, reason := AdmitPair([]Pair{p}, o)
		checkResult(t, got, reason, Pair{}, ReasonInvalidEntry)
	})

	// Each adjacent pair isolates one priority relationship.
	faults := []struct {
		name   string
		change func(*Observed)
		want   Reason
	}{
		{"platform", func(o *Observed) { o.Platform.OS = "darwin" }, ReasonPlatform},
		{"source", func(o *Observed) { o.Source.Sequence-- }, ReasonSource},
		{"target", func(o *Observed) { o.Target.Sequence++ }, ReasonTarget},
		{"release", func(o *Observed) { o.RunningRelease = "other" }, ReasonRelease},
		{"schemas", func(o *Observed) { o.InstalledSchemas.Core-- }, ReasonSchemas},
		{"source_postgres", func(o *Observed) { o.SourcePostgreSQL = "" }, ReasonSourcePostgreSQL},
		{"target_postgres", func(o *Observed) { o.TargetPostgreSQL = "16.9" }, ReasonTargetPostgreSQL},
		{"postgres_downgrade", func(o *Observed) { o.SourcePostgreSQL = "16.11" }, ReasonPostgreSQLDowngrade},
		{"layout", func(o *Observed) { o.LayoutVersion++ }, ReasonLayout},
		{"principal_layout", func(o *Observed) { o.PrincipalLayoutVersion++ }, ReasonPrincipalLayout},
	}
	for i := 0; i < len(faults)-1; i++ {
		early, late := faults[i], faults[i+1]
		t.Run(early.name+"_before_"+late.name, func(t *testing.T) {
			p := pairFixture()
			o := observePair(p)
			late.change(&o)
			early.change(&o)
			got, reason := AdmitPair([]Pair{p}, o)
			checkResult(t, got, reason, Pair{}, early.want)
		})
	}
}

func TestAdmitPairList(t *testing.T) {
	p := pairFixture()
	o := observePair(p)
	clashing := pairFixture()
	clashing.MigrationDigest = strings.Repeat("d", 64)
	bad := pairFixture()
	bad.MigrationDigest = ""
	unrelated := pairFixture()
	unrelated.Source.ManifestDigest = strings.Repeat("e", 64)
	nearby := pairFixture()
	nearby.LayoutVersion++
	tests := []struct {
		name    string
		entries []Pair
		want    Pair
		reason  Reason
	}{
		{"empty", nil, Pair{}, ReasonEmpty},
		{"same_entry_twice", []Pair{p, p}, Pair{}, ReasonAmbiguous},
		{"two_different_matches", []Pair{p, clashing}, Pair{}, ReasonAmbiguous},
		{"invalid_entry_does_not_hide_match", []Pair{bad, p}, p, ReasonAllowed},
		{"unrelated_entry_does_not_hide_match", []Pair{unrelated, p}, p, ReasonAllowed},
		{"invalid_entry_does_not_hide_refusal", []Pair{bad, nearby}, Pair{}, ReasonLayout},
		{"closest_refusal_after_unrelated_entry", []Pair{unrelated, nearby}, Pair{}, ReasonLayout},
		{"closest_refusal_before_unrelated_entry", []Pair{nearby, unrelated}, Pair{}, ReasonLayout},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, reason := AdmitPair(tc.entries, o)
			checkResult(t, got, reason, tc.want, tc.reason)
		})
	}
}

func TestAdmitPairResultDoesNotShareSchemas(t *testing.T) {
	p := pairFixture()
	got, reason := AdmitPair([]Pair{p}, observePair(p))
	checkResult(t, got, reason, p, ReasonAllowed)
	want := p.EligibleSourceSchemas[0]
	got.EligibleSourceSchemas[0].Core++
	if p.EligibleSourceSchemas[0] != want {
		t.Fatal("editing the returned schemas changed the input pair")
	}
}

func TestAdmitProductionPairEmpty(t *testing.T) {
	if len(production) != 0 {
		t.Fatal("production contains an update pair")
	}
	released := observePair(pairFixture())
	dev := released
	dev.RunningRelease = "dev"
	for _, tc := range []struct {
		name string
		seen Observed
	}{{"released", released}, {"zero_observation", Observed{}}, {"dev", dev}} {
		t.Run(tc.name, func(t *testing.T) {
			got, schemas, reason := AdmitProductionPair(tc.seen)
			checkProductionPairResult(t, got, schemas, reason, Pair{}, Schemas{}, ReasonEmpty)
		})
	}
}

func overlayInBuild(name, text string) error {
	if strings.Contains(text, "-overlay") {
		return errors.New(name + " hands the compiler an overlay")
	}
	return nil
}

// A test reaches the list above through a file that exists only in a compiler
// overlay. No build of a release and no check may use one.
func TestNoBuildUsesAnOverlay(t *testing.T) {
	for _, row := range []struct {
		text string
		want bool
	}{
		{"go build -overlay=x", true}, {"go build -overlay x", true}, {"GOFLAGS=-overlay=x", true}, {"mount -t overlayfs", false},
	} {
		if got := overlayInBuild("row", row.text) != nil; got != row.want {
			t.Errorf("%q is an overlay: %t, want %t", row.text, got, row.want)
		}
	}
	root := filepath.Join("..", "..", "..")
	var read, images int
	look := func(path string) {
		t.Helper()
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := overlayInBuild(path, string(text)); err != nil {
			t.Error(err)
		}
		read++
	}
	look(filepath.Join(root, "Makefile"))
	look(filepath.Join(root, ".goreleaser.yaml"))
	for _, folder := range []string{"scripts", ".github", "images"} {
		before := read
		if err := filepath.WalkDir(filepath.Join(root, folder), func(path string, entry fs.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() || folder == "images" && entry.Name() != "Dockerfile" {
				return err
			}
			look(path)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if folder == "images" {
			images = read - before
		} else if read == before {
			t.Errorf("%s has no file to read", folder)
		}
	}
	if images != 4 {
		t.Errorf("read %d image builds, want 4", images)
	}
}

func productionRow(p Pair) productionPairRow {
	row := productionPairRow{Pair: p, Channel: p.Target.Channel, Tag: p.Target.Tag}
	row.Target = Set{}
	return row
}

func checkProductionPairResult(t *testing.T, got Pair, schemas Schemas, reason Reason, want Pair, wantSchemas Schemas, wantReason Reason) {
	t.Helper()
	checkResult(t, got, reason, want, wantReason)
	if schemas != wantSchemas {
		t.Fatalf("source schemas = %+v, want %+v", schemas, wantSchemas)
	}
}

func TestAdmitProductionPairAccepted(t *testing.T) {
	p := pairFixture()
	row := productionRow(p)
	first, second := p.EligibleSourceSchemas[0], p.EligibleSourceSchemas[1]
	for _, tc := range []struct {
		name    string
		change  func(*Observed)
		schemas Schemas
	}{
		{"own_tag", func(*Observed) {}, first},
		{"different_sync", func(o *Observed) { o.InstalledSchemas.Sync++ }, first},
		{"second_core", func(o *Observed) { o.InstalledSchemas.Core = second.Core }, second},
		{"different_verified_identity", func(o *Observed) {
			o.Target.ManifestDigest = strings.Repeat("d", 64)
			o.Target.Sequence--
		}, first},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := observePair(p)
			tc.change(&o)
			want := p
			want.Target = o.Target
			got, schemas, reason := admitProductionPair([]productionPairRow{row}, o)
			checkProductionPairResult(t, got, schemas, reason, want, tc.schemas, ReasonAllowed)
		})
	}
}

func TestAdmitProductionPairRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*productionPairRow, *Observed)
		reason Reason
	}{
		{"other_row_tag", func(r *productionPairRow, _ *Observed) { r.Tag = "v1.2.6" }, ReasonTarget},
		{"other_row_channel", func(r *productionPairRow, _ *Observed) { r.Channel = "other" }, ReasonInvalidEntry},
		{"other_verified_channel", func(r *productionPairRow, o *Observed) {
			r.Source.Channel, r.Channel, o.Source.Channel = "other", "other", "other"
		}, ReasonTarget},
		{"older_set", func(_ *productionPairRow, o *Observed) { o.Target.Sequence = o.Source.Sequence - 1 }, ReasonInvalidEntry},
		{"equal_sequence", func(_ *productionPairRow, o *Observed) { o.Target.Sequence = o.Source.Sequence }, ReasonInvalidEntry},
		{"other_source_digest", func(r *productionPairRow, _ *Observed) {
			r.Source.ManifestDigest = strings.Repeat("d", 64)
		}, ReasonSource},
		{"other_running_release", func(_ *productionPairRow, o *Observed) { o.RunningRelease = "1.2.6" }, ReasonRelease},
		{"dev", func(_ *productionPairRow, o *Observed) { o.RunningRelease = "dev" }, ReasonRelease},
		{"missing_core", func(_ *productionPairRow, o *Observed) { o.InstalledSchemas.Core++ }, ReasonSchemas},
		{"duplicate_core", func(r *productionPairRow, _ *Observed) {
			r.EligibleSourceSchemas = slices.Clone(r.EligibleSourceSchemas)
			r.EligibleSourceSchemas[1].Core = r.EligibleSourceSchemas[0].Core
		}, ReasonSchemas},
		{"embedded_target_digest", func(r *productionPairRow, o *Observed) {
			r.Target.ManifestDigest = o.Target.ManifestDigest
		}, ReasonInvalidEntry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := pairFixture()
			row, o := productionRow(p), observePair(p)
			tc.change(&row, &o)
			got, schemas, reason := admitProductionPair([]productionPairRow{row}, o)
			checkProductionPairResult(t, got, schemas, reason, Pair{}, Schemas{}, tc.reason)
		})
	}
}

func TestAdmitProductionPairRows(t *testing.T) {
	p := pairFixture()
	good := productionRow(p)
	bad := good
	bad.Tag = "v1.2.6"
	near := good
	near.LayoutVersion++
	for _, tc := range []struct {
		name   string
		rows   []productionPairRow
		reason Reason
	}{
		{"two_matches", []productionPairRow{good, good}, ReasonAmbiguous},
		{"bad_before_good", []productionPairRow{bad, good}, ReasonAllowed},
		{"bad_after_good", []productionPairRow{good, bad}, ReasonAllowed},
		{"furthest_first", []productionPairRow{near, bad}, ReasonLayout},
		{"furthest_last", []productionPairRow{bad, near}, ReasonLayout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := observePair(p)
			var want Pair
			var wantSchemas Schemas
			if tc.reason == ReasonAllowed {
				want, wantSchemas = p, p.EligibleSourceSchemas[0]
			}
			got, schemas, reason := admitProductionPair(tc.rows, o)
			checkProductionPairResult(t, got, schemas, reason, want, wantSchemas, tc.reason)
		})
	}
}

func TestProductionPairs(t *testing.T) {
	first, second := pairFixture(), pairFixture()
	second.Source = Set{ManifestDigest: strings.Repeat("d", 64), Channel: "stable", Sequence: 5, Tag: "v1.2.4"}
	rows := []productionPairRow{productionRow(first), productionRow(second)}
	for i := range rows {
		rows[i].EligibleSourceSchemas = slices.Clone(rows[i].EligibleSourceSchemas)
	}
	first.Target = Set{Channel: "stable", Tag: "v1.2.5"}
	second.Target = first.Target
	t.Run("order", func(t *testing.T) {
		if got := productionPairs(rows); !reflect.DeepEqual(got, []Pair{first, second}) {
			t.Fatal("the shipped rows did not come out in order with their channel and tag")
		}
	})
	t.Run("copies", func(t *testing.T) {
		productionPairs(rows)[0].EligibleSourceSchemas[0].Core++
		if rows[0].EligibleSourceSchemas[0] != first.EligibleSourceSchemas[0] {
			t.Fatal("a change of the result reached the list")
		}
	})
	t.Run("digest_in_target", func(t *testing.T) {
		row := productionRow(pairFixture())
		row.Target = Set{ManifestDigest: strings.Repeat("b", 64)}
		if got := productionPairs([]productionPairRow{row}); got[0].Target != row.Target {
			t.Fatal("a filled target was changed, so the release check cannot refuse it")
		}
	})
	// A target with only a channel and a tag looks like a good row in the result.
	t.Run("shipped_targets_empty", func(t *testing.T) {
		for _, row := range production {
			if row.Target != (Set{}) {
				t.Fatalf("the row of %s fills its target, so it admits no update", row.Source.Tag)
			}
		}
	})
}

func TestPairReasonTokens(t *testing.T) {
	reasons := [...]struct {
		reason Reason
		token  string
	}{
		{ReasonEmpty, "empty"},
		{ReasonInvalidEntry, "invalid_entry"},
		{ReasonPlatform, "platform"},
		{ReasonSource, "source_set"},
		{ReasonTarget, "target_set"},
		{ReasonRelease, "running_release"},
		{ReasonSchemas, "source_schemas"},
		{ReasonSourcePostgreSQL, "source_postgresql"},
		{ReasonTargetPostgreSQL, "target_postgresql"},
		{ReasonPostgreSQLDowngrade, "postgresql_downgrade"},
		{ReasonLayout, "layout"},
		{ReasonPrincipalLayout, "principal_layout"},
		{ReasonAmbiguous, "ambiguous"},
		{ReasonAllowed, "allowed"},
	}
	for i, tc := range reasons {
		t.Run(tc.token, func(t *testing.T) {
			if got := tc.reason.String(); got != tc.token {
				t.Fatalf("token = %q, want %q", got, tc.token)
			}
			if want := Reason(i + 1); tc.reason != want {
				t.Fatalf("reason rank = %d, want %d", tc.reason, want)
			}
		})
	}
	for _, invalid := range []Reason{0, Reason(len(reasons) + 1), math.MaxUint8} {
		if got := invalid.String(); got != "" {
			t.Fatalf("unknown reason %d has token %q", invalid, got)
		}
	}
}

func TestNextUpdateRemovalMark(t *testing.T) {
	facts := nextCommitInput()
	facts.Events, facts.Programs, facts.Candidate = 18, NextDeparted, NextClean
	facts.SQL, facts.Settings, facts.Ticket = NextExact, NextExact, NextExact
	facts.Layout, facts.LayoutDurable = NextFirstMove, NextPending
	for _, row := range []struct {
		name   string
		mark   NextProof
		step   NextStep
		reason NextReason
	}{
		{"begun", NextExact, NextNotOurs, nextMark},
		{"first_move", NextAbsent, NextSyncSource, nextLayout},
		{"other", NextOther, NextHold, nextMark},
		{"unread", 0, NextUnfinished, nextMark},
	} {
		t.Run(row.name, func(t *testing.T) {
			observed := facts
			observed.Mark = row.mark
			if step, reason := NextUpdateStep(observed); step != row.step || reason != row.reason {
				t.Fatalf("step = %d (%s), want %d (%s)", step, reason, row.step, row.reason)
			}
		})
	}
}

func TestValidProcessNumber(t *testing.T) {
	for _, row := range []struct {
		name string
		pid  int64
		want bool
	}{
		{"zero", 0, false},
		{"first", 1, true},
		{"last", math.MaxInt32, true},
		{"too_large", math.MaxInt32 + 1, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := ValidProcessNumber(row.pid); got != row.want {
				t.Fatalf("PID %d validity = %t, want %t", row.pid, got, row.want)
			}
		})
	}
}

// The server and the worker carry this package through package localcell, so it
// stays free of the trust records. Package bridge holds what needs them.
func TestPairImports(t *testing.T) {
	want := map[string][]string{
		"binding.go":      {"crypto/sha256", "encoding/binary", "encoding/hex"},
		"budget.go":       {"math"},
		"claim.go":        {"slices", "strings"},
		"discard.go":      nil,
		"identifier.go":   {"math", "strings"},
		"land.go":         {"bytes", "encoding/json", "path", "strings", "unicode/utf8"},
		"next.go":         nil,
		"owner.go":        {"strconv", "strings"},
		"pair.go":         {"slices", "strconv", "strings"},
		"projection.go":   nil,
		"result.go":       nil,
		"selection.go":    nil,
		"sql_evidence.go": {"bytes", "encoding/json", "errors", "path", "strconv", "strings", "unicode/utf8"},
		"status.go":       nil,
		"switch_proof.go": nil,
		"migration.go":    {"encoding/json", "slices"},

		"progress_evidence.go": {"bytes", "encoding/json", "errors"},
	}
	files, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := file.Name()
		if file.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		var imports []string
		for _, item := range parsed.Imports {
			path, err := strconv.Unquote(item.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			imports = append(imports, path)
		}
		slices.Sort(imports)
		if expected, ok := want[name]; !ok || !slices.Equal(imports, expected) {
			t.Fatalf("%s imports = %q, want %q", name, imports, expected)
		}
		delete(want, name)
	}
	if len(want) != 0 {
		t.Fatalf("missing production files in import inventory: %v", want)
	}
}

func TestDiscardResultAndStageClaimRemainUnwired(t *testing.T) {
	const discard = "internal/localcell/update/discard.go"
	const result = "internal/localcell/update/result.go"
	const claim = "internal/localcell/update/claim.go"
	const bridge = "internal/localcell/update/bridge/bridge.go"
	const claimStore = "internal/localcell/update_claim.go"
	const progress = "internal/localcell/update_progress.go"
	const progressEvidence = "internal/localcell/update/progress_evidence.go"
	const progressEvent = "internal/localcell/update_event_linux.go"
	const health = "internal/localcell/update_health_linux.go"
	const sweep = "internal/localcell/trust/update_sweep_linux.go"
	const stage = "internal/localcell/trust/update_stage_linux.go"
	const session = "internal/localcell/trust/update_session_linux.go"
	const landing = "internal/localcell/update/land.go"
	const migration = "internal/localcell/update/migration.go"
	const landRunner = "internal/localcell/update_land_linux.go"
	const landStore = "internal/localcell/update_store.go"
	const ticket = "internal/localcell/update_ticket_linux.go"
	const recoverySource = "internal/localcell/update_recovery_source_linux.go"
	const binding = "internal/localcell/update/binding.go"
	const plan = "internal/localcell/update_plan.go"
	const projection = "internal/localcell/update/projection.go"
	const trustProjection = "internal/localcell/trust/update_project_linux.go"
	const trustSelection = "internal/localcell/trust/update_selection_linux.go"
	const fault = "internal/localcell/trust/update_fault_linux.go"
	const migrateAttempt = "internal/localcell/update_migrate_linux.go"
	const localPort = "internal/localcell/update/port/local.go"
	const prepare = "internal/localcell/update_prepare_linux.go"
	const prepareRun = "internal/localcell/update/run/prepare_linux.go"
	const stagePort = "internal/localcell/update_stage_port_linux.go"
	const stageRecords = "internal/localcell/update/run/stage_records.go"
	const stageRun = "internal/localcell/update/run/stage_run_linux.go"
	const normalize = "internal/localcell/update/run/normalize.go"
	const discardRun = "internal/localcell/update/run/discard_linux.go"
	const status = "internal/localcell/update/status.go"
	const statusRun = "internal/localcell/update/run/status_linux.go"
	entries := map[string][]string{
		"ConsentToDiscard":      {discard, normalize},
		"AdmitDiscard":          {discard, fault, normalize, discardRun},
		"ReadDiscard":           {discard, discardRun},
		"OperationForDiscard":   {discard},
		"matchesDiscard":        {discard},
		"FinalUpdateResult":     {result, "internal/localcell/update/run/result.go"},
		"MeasureMigration":      {migration, migrateAttempt},
		"MigrationProgress":     {migration, migrateAttempt},
		"ClassifyStageClaim":    {claim, claimStore, sweep, stage},
		"StageClaim":            {claim, claimStore, progress, sweep, stage, localPort, stagePort, stageRun},
		"StageTicket":           {claim, claimStore, progress, sweep, stagePort},
		"StageMember":           {claim, claimStore, sweep, session, stage, localPort, prepare, prepareRun, stagePort, stageRecords, stageRun, "internal/localcell/update_port_linux.go"},
		"StageObservation":      {claim, claimStore, sweep, session, stage, localPort, stagePort, stageRecords, stageRun},
		"StageUnsealed":         {claim, sweep},
		"SweepPlace":            {claim, claimStore, sweep},
		"AtTicket":              {claim, sweep},
		"PayloadTemporary":      {claim, sweep, stage},
		"HostMember":            {binding, plan, session, trustProjection, localPort, prepareRun, status, statusRun, "internal/localcell/trust/update_status_linux.go", "internal/localcell/trust/update_names_linux.go", "internal/localcell/trust/update_host_linux.go", "internal/localcell/trust/update_read.go"},
		"StatusReading":         {status, statusRun, "internal/localcell/update_status_linux.go"},
		"JudgeUpdateStatus":     {status, statusRun},
		"EntryIdentity":         {binding, bridge, plan, trustSelection, prepare},
		"EntryText":             {binding, plan, trustProjection},
		"ValidHealth":           {binding, bridge, plan, "internal/localcell/update_reference.go", "internal/localcell/update_transaction.go", fault},
		"TargetDiscardRevision": {projection, trustProjection},

		"MigrationFirstAttemptDeparted": {migration, migrateAttempt},

		"ProgressEvidence":       {progressEvidence, progress},
		"ProgressEvidenceKind":   {progressEvidence, progress, migrateAttempt, "internal/localcell/update_copy_port_linux.go", "internal/localcell/update_quiesce_linux.go", "internal/localcell/update_candidate_linux.go"},
		"DecodeProgressEvidence": {progressEvidence, progress},
		"MigratedProgress":       {progressEvidence, migrateAttempt},
		"ProgramsProgress":       {progressEvidence, health},
		"HealthProgress":         {progressEvidence, health},
		"CommitProgress":         {progressEvidence, progressEvent},
		"LandedProgress":         {progressEvidence, progressEvent},
		"CopyProgress":           {progressEvidence, "internal/localcell/update_copy_port_linux.go"},
		"ProductionPairs":        {"internal/localcell/update/pair.go", "tools/component-release/pairs.go"},
	}
	for _, name := range strings.Fields(`
		MoveTicket DataMove ManifestTuple ReadMoveTicket DecideLanding
		LandingPlace LandUnreadable LandAbsent LandOld LandNew LandOther
		LandingSync LandRootSynced LandSourceSynced LandCopySynced LandingObservation
		LandingStep LandRefuse LandMoveFirst LandSyncFirst LandMoveSecond LandSyncSecond Landed
		LandingRefusal ErrMoveTicket ErrLandingUnreadable ErrLandingArrangement ErrLandingSyncProof
	`) {
		entries[name] = []string{landing, landRunner, landStore, "internal/localcell/update_manifest_linux.go", "internal/localcell/update_reference.go"}
	}
	for _, name := range strings.Fields("MoveTicket DataMove ManifestTuple ReadMoveTicket DecideLanding LandMoveFirst") {
		entries[name] = append(entries[name], ticket)
	}
	entries["ReadMoveTicket"] = append(entries["ReadMoveTicket"], "internal/localcell/update_mark.go", progressEvent)
	for _, name := range []string{"ReadMoveTicket", "DecideLanding", "LandMoveFirst", "LandSyncFirst", "LandSyncSecond"} {
		entries[name] = append(entries[name], recoverySource)
	}
	entries["ManifestTuple"] = append(entries["ManifestTuple"], "internal/localcell/update_cold_linux.go")
	entries["MoveSourceExact"] = []string{landing, ticket, landRunner}
	entries["MoveSourceDiffers"] = []string{landing, ticket, landRunner}
	repo := os.DirFS("../../..")
	fset := token.NewFileSet()
	err := fs.WalkDir(repo, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != "." && (strings.HasPrefix(entry.Name(), ".") || slices.Contains([]string{"node_modules", "secrets", "testdata", "vendor"}, entry.Name())) {
				return fs.SkipDir
			}
			return nil
		}
		if !entry.Type().IsRegular() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := fs.ReadFile(repo, path)
		if err != nil {
			return err
		}
		for name, owners := range entries {
			if slices.Contains(owners, path) || !bytes.Contains(source, []byte(name)) {
				continue
			}
			file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			ast.Inspect(file, func(node ast.Node) bool {
				if id, ok := node.(*ast.Ident); ok && id.Name == name {
					t.Errorf("%s references unwired decision %s", fset.Position(id.Pos()), name)
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
