// Package update defines the admission rules for tested Local Cell release pairs.
package update

import (
	"slices"
	"strconv"
	"strings"
)

// Set identifies a verified component set.
type Set struct {
	ManifestDigest string
	Channel        string
	Sequence       uint64
	Tag            string
}

// Platform identifies the operating system and architecture of both sets.
type Platform struct{ OS, Arch string }

// Schemas holds the core and sync schema versions together.
type Schemas struct{ Core, Sync int }

// Pair describes a tested update. An empty MigrationDigest means no migrations.
type Pair struct {
	Source, Target         Set
	OldestSourceSequence   uint64 // same-channel compatibility floor for the target's writes
	Platform               Platform
	EligibleSourceSchemas  []Schemas
	TargetSchemas          Schemas
	PostgreSQLMajor        uint64
	SourceMinMinor         uint64
	TargetMinMinor         uint64
	LayoutVersion          int
	PrincipalLayoutVersion int
	MigrationDigest        string
}

// Observed contains facts supplied by the caller. PostgreSQL measurements must
// be exact major.minor strings, and RunningRelease is the program's raw version.
type Observed struct {
	Source, Target                     Set
	Platform                           Platform
	InstalledSchemas                   Schemas
	SourcePostgreSQL, TargetPostgreSQL string
	LayoutVersion                      int
	PrincipalLayoutVersion             int
	RunningRelease                     string
}

// Reason identifies a single admission outcome. Its order also ranks the
// checks an entry reaches when comparing it with the observations.
type Reason uint8

// Admission reasons are ordered by how far an entry gets through the checks.
const (
	ReasonEmpty Reason = iota + 1
	ReasonInvalidEntry
	ReasonPlatform
	ReasonSource
	ReasonTarget
	ReasonRelease
	ReasonSchemas
	ReasonSourcePostgreSQL
	ReasonTargetPostgreSQL
	ReasonPostgreSQLDowngrade
	ReasonLayout
	ReasonPrincipalLayout
	ReasonAmbiguous
	ReasonAllowed
)

// String returns the value-free outcome token.
func (r Reason) String() string {
	if r < ReasonEmpty || r > ReasonAllowed {
		return ""
	}
	return [...]string{
		ReasonEmpty:               "empty",
		ReasonInvalidEntry:        "invalid_entry",
		ReasonPlatform:            "platform",
		ReasonSource:              "source_set",
		ReasonTarget:              "target_set",
		ReasonRelease:             "running_release",
		ReasonSchemas:             "source_schemas",
		ReasonSourcePostgreSQL:    "source_postgresql",
		ReasonTargetPostgreSQL:    "target_postgresql",
		ReasonPostgreSQLDowngrade: "postgresql_downgrade",
		ReasonLayout:              "layout",
		ReasonPrincipalLayout:     "principal_layout",
		ReasonAmbiguous:           "ambiguous",
		ReasonAllowed:             "allowed",
	}[r]
}

type productionPairRow struct {
	Pair         // Target must be empty. The verified set supplies its digest and sequence.
	Channel, Tag string
}

// production holds the pairs that install this build's own release. A program of
// another release never admits them. A row cannot name its target's digest,
// because that digest is taken over a document that names this program.
// docs/release-and-build.md says where the values come from, and when a release
// needs a row.
//
// A row names one target tag: the release check refuses every later release, a
// security release too, until the rows name its own tag with new evidence or are
// taken out, which costs nothing because a stale row admits no update.
var production []productionPairRow

// ProductionPairs returns copies of the shipped rows for the release check.
// Target holds what the row holds: a channel and a tag. No update may ask it.
func ProductionPairs() []Pair { return productionPairs(production) }

func productionPairs(rows []productionPairRow) []Pair {
	var pairs []Pair
	for _, row := range rows {
		pair := row.Pair
		pair.EligibleSourceSchemas = slices.Clone(pair.EligibleSourceSchemas)
		if pair.Target == (Set{}) {
			pair.Target = Set{Channel: row.Channel, Tag: row.Tag}
		}
		pairs = append(pairs, pair)
	}
	return pairs
}

// AdmitProductionPair applies the shipped allowlist and returns the selected
// source schemas for the plan. It ignores the caller's installed sync version.
func AdmitProductionPair(observed Observed) (Pair, Schemas, Reason) {
	return admitProductionPair(production, observed)
}

func admitProductionPair(rows []productionPairRow, observed Observed) (Pair, Schemas, Reason) {
	if len(rows) == 0 {
		return Pair{}, Schemas{}, ReasonEmpty
	}
	if observed.RunningRelease == "dev" {
		return Pair{}, Schemas{}, ReasonRelease
	}

	var match Pair
	var source Schemas
	best := ReasonEmpty
	for _, row := range rows {
		if row.Target != (Set{}) {
			best = max(best, ReasonInvalidEntry)
			continue
		}
		entry := row.Pair
		entry.Target = Set{
			ManifestDigest: observed.Target.ManifestDigest,
			Channel:        row.Channel,
			Sequence:       observed.Target.Sequence,
			Tag:            row.Tag,
		}
		seen := observed
		seen.InstalledSchemas = productionSourceSchemas(entry.EligibleSourceSchemas, observed.InstalledSchemas.Core)
		pair, reason := AdmitPair([]Pair{entry}, seen)
		if reason != ReasonAllowed {
			best = max(best, reason)
			continue
		}
		if best == ReasonAllowed || best == ReasonAmbiguous {
			match, source, best = Pair{}, Schemas{}, ReasonAmbiguous
			continue
		}
		match, source, best = pair, seen.InstalledSchemas, ReasonAllowed
	}
	return match, source, best
}

func productionSourceSchemas(eligible []Schemas, core int) Schemas {
	missing := Schemas{Core: -1, Sync: -1}
	source := missing
	found := false
	for _, entry := range eligible {
		if entry.Core != core {
			continue
		}
		if found {
			return missing
		}
		source = entry
		found = true
	}
	return source
}

// AdmitPair returns the sole sound matching entry, or a zero Pair on refusal.
// When no entry matches, the first failure of the entry that passed the most
// checks determines the reason, regardless of list order.
func AdmitPair(entries []Pair, observed Observed) (Pair, Reason) {
	var match Pair
	best := ReasonEmpty
	for _, entry := range entries {
		reason := compare(entry, observed)
		if reason == ReasonAllowed {
			if best == ReasonAllowed {
				return Pair{}, ReasonAmbiguous
			}
			match = entry
		}
		best = max(best, reason)
	}
	match.EligibleSourceSchemas = slices.Clone(match.EligibleSourceSchemas)
	return match, best
}

func compare(entry Pair, observed Observed) Reason {
	sourceMinor, sourceExact := postgresMinor(observed.SourcePostgreSQL)
	targetMinor, targetExact := postgresMinor(observed.TargetPostgreSQL)
	switch {
	case !sound(entry):
		return ReasonInvalidEntry
	case observed.Platform != entry.Platform:
		return ReasonPlatform
	case observed.Source != entry.Source || observed.Source.Sequence < entry.OldestSourceSequence:
		return ReasonSource
	case observed.Target != entry.Target:
		return ReasonTarget
	// Match the installer: dev accepts any release, and other builds require
	// their own tag, formed by prefixing their program version with v.
	case observed.RunningRelease != "dev" && (observed.RunningRelease == "" || "v"+observed.RunningRelease != entry.Target.Tag):
		return ReasonRelease
	case !slices.Contains(entry.EligibleSourceSchemas, observed.InstalledSchemas):
		return ReasonSchemas
	case !sourceExact || sourceMinor < entry.SourceMinMinor:
		return ReasonSourcePostgreSQL
	case !targetExact || targetMinor < entry.TargetMinMinor:
		return ReasonTargetPostgreSQL
	case targetMinor < sourceMinor:
		return ReasonPostgreSQLDowngrade
	case observed.LayoutVersion != entry.LayoutVersion:
		return ReasonLayout
	case observed.PrincipalLayoutVersion != entry.PrincipalLayoutVersion:
		return ReasonPrincipalLayout
	default:
		return ReasonAllowed
	}
}

func sound(entry Pair) bool {
	if !ValidSet(entry.Source) || !ValidSet(entry.Target) ||
		entry.Source.Channel != entry.Target.Channel || entry.Source.Sequence >= entry.Target.Sequence ||
		entry.OldestSourceSequence == 0 || entry.OldestSourceSequence >= entry.Target.Sequence ||
		entry.Source.ManifestDigest == entry.Target.ManifestDigest ||
		entry.Platform.OS != "linux" || entry.Platform.Arch != "amd64" ||
		entry.PostgreSQLMajor != 16 || entry.TargetMinMinor < entry.SourceMinMinor ||
		entry.LayoutVersion <= 0 || entry.PrincipalLayoutVersion < 1 ||
		len(entry.EligibleSourceSchemas) == 0 || (entry.MigrationDigest != "" && !ValidDigest(entry.MigrationDigest)) {
		return false
	}
	for _, source := range entry.EligibleSourceSchemas {
		if source.Core < 0 || source.Sync < 0 ||
			entry.TargetSchemas.Core < source.Core || entry.TargetSchemas.Sync < source.Sync ||
			(entry.MigrationDigest == "" && entry.TargetSchemas != source) {
			return false
		}
	}
	return true
}

// ValidSet reports whether a component set fits the stored identity format.
func ValidSet(set Set) bool {
	return ValidDigest(set.ManifestDigest) && set.Sequence != 0 &&
		validSetLabel(set.Channel, 64) && validSetLabel(set.Tag, 128)
}

func validSetLabel(value string, limit int) bool {
	if value == "" || len(value) > limit {
		return false
	}
	for _, ch := range value {
		if ch < 0x21 || ch > 0x7e || ch == '/' || ch == '\\' {
			return false
		}
	}
	return true
}

// ValidDigest reports whether digest is a lowercase SHA-256 in hexadecimal.
func ValidDigest(digest string) bool {
	if len(digest) != 64 {
		return false
	}
	for _, c := range digest {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func postgresMinor(version string) (uint64, bool) {
	minor, ok := strings.CutPrefix(version, "16.")
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(minor, 10, 64)
	return n, err == nil && strconv.FormatUint(n, 10) == minor
}
