package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

// pairProofs is the closed list of what a receipt must name.
var pairProofs = []string{"own TestUpdateRun", "released TestUpdateRun", "old TestOldRelease"}

// pairReceipt protects against forgetting, and against a run for another commit
// or another set. It is no protection against a manager who writes a false one.
type pairReceipt struct {
	Version                int
	Commit, Source, Target string
	Passed                 []string
	Made                   time.Time // for the reader
}

type pairsCommand struct {
	tool  *debug.BuildInfo
	pairs func() []update.Pair
	roots func() ([]trust.PublicKey, error)
	now   func() time.Time
	out   io.Writer
}

func newPairsCommand() pairsCommand {
	info, _ := debug.ReadBuildInfo()
	return pairsCommand{info, update.ProductionPairs, trust.CheckedProductionRoots, time.Now, os.Stdout}
}

func (cmd pairsCommand) run(args []string, stderr io.Writer) int {
	lines, word := cmd.check(args)
	if word == "" {
		if _, err := io.WriteString(cmd.out, lines); err == nil {
			return 0
		}
		word = "output"
	}
	_, _ = fmt.Fprintln(stderr, "component-release: pairs refused: "+word)
	return 1
}

type pairsOptions struct{ tag, commit, evidence, document, signed string }

func (o *pairsOptions) parse(args []string) bool {
	flags := map[string]*string{"--tag": &o.tag, "--commit": &o.commit, "--evidence": &o.evidence, "--document": &o.document, "--signed": &o.signed}
	for len(args) >= 2 && flags[args[0]] != nil && *flags[args[0]] == "" && args[1] != "" {
		*flags[args[0]], args = args[1], args[2:]
	}
	return len(args) == 0 && releaseSequence(o.tag) != 0 && commitPattern.MatchString(o.commit) &&
		o.evidence != "" && (o.document == "" || o.signed == "")
}

// check returns the lines for the caller, or the word of the first refusal.
func (cmd pairsCommand) check(args []string) (lines, word string) {
	var o pairsOptions
	if !o.parse(args) {
		return "", "arguments"
	}
	// toolMatches lets a tool without a record pass, and this one must know its commit.
	if cmd.tool == nil || buildRecord(cmd.tool).VCSRevision != o.commit || buildRecord(cmd.tool).VCSModified != "false" {
		return "", "program"
	}
	pairs := cmd.pairs()
	proved, err := os.ReadDir(o.evidence)
	if err != nil && !os.IsNotExist(err) || slices.ContainsFunc(proved, func(entry os.DirEntry) bool {
		return !entry.Type().IsRegular() && !strings.HasPrefix(entry.Name(), ".") &&
			!slices.ContainsFunc(pairs, func(pair update.Pair) bool { return pair.Source.Tag == entry.Name() })
	}) {
		return "", "evidence" // somebody proved a pair that this program does not carry
	}
	if len(pairs) == 0 {
		return "pairs none\n", ""
	}
	// Before the tag B has no document: its tag gives the sequence, and zeros stand for the digest.
	target := pairSide{commit: o.commit, Set: update.Set{
		ManifestDigest: strings.Repeat("0", 64), Channel: "stable", Sequence: releaseSequence(o.tag), Tag: o.tag}}
	if o.signed != "" {
		if target, err = cmd.signed(o.signed, o.tag, cmd.now()); err != nil {
			return "", "target_set " + err.Error()
		}
	} else if o.document != "" {
		target, _ = readPairSide(o.document)
	}
	if target.commit != o.commit {
		return "", "document"
	}
	for i := 0; i < len(pairs) && word == ""; i++ {
		var line string
		line, word = cmd.row(o, pairs[i], target)
		lines += line
	}
	return lines, word
}

// pairSide is what one document says of its release.
type pairSide struct {
	update.Set
	commit, postgres string
	core             uint64
}

// readPairSide also returns the issue time. An unreadable document gives no commit.
func readPairSide(path string) (pairSide, time.Time) {
	raw, _, _ := readBoundedInput(path, trust.MaxComponentSetBytes)
	doc, err := trust.ParseComponentSet(raw)
	if err != nil {
		return pairSide{}, time.Time{}
	}
	issued, _ := time.Parse(time.RFC3339, doc.IssuedAt)
	return newPairSide(raw, doc), issued
}

func newPairSide(raw []byte, doc trust.ComponentSet) pairSide {
	side := pairSide{commit: doc.Source.Commit, Set: update.Set{
		ManifestDigest: digest(raw), Channel: doc.Channel, Sequence: doc.ReleaseSequence, Tag: doc.ReleaseTag}}
	for _, platform := range doc.Platforms {
		for _, c := range platform.Components {
			if platform.OS == "linux" && platform.Arch == "amd64" && c.Role == "postgresql" {
				side.core, side.postgres = c.Schema.Target, c.Version
			}
		}
	}
	return side
}

// signed verifies a downloaded set with the compiled roots.
func (cmd pairsCommand) signed(dir, tag string, now time.Time) (pairSide, error) {
	roots, err := cmd.roots()
	if err != nil {
		return pairSide{}, err
	}
	bundle, err := trust.ReadSetDirectory(dir, "", roots, trust.Clock{Now: now, Trusted: true}, tag, "linux", "amd64", false)
	return newPairSide(bundle.Set.Document, bundle.Manifest), err
}

// row proves one row against the older set N and the receipt in its folder.
func (cmd pairsCommand) row(o pairsOptions, pair update.Pair, target pairSide) (line, word string) {
	if pair.Target.ManifestDigest != "" || pair.Target.Sequence != 0 {
		return "", "row"
	}
	dir := filepath.Join(o.evidence, pair.Source.Tag)
	// An installed release may be past the expiry of its set, and an update from
	// it is still right. So N is judged at its own issue time.
	_, issued := readPairSide(filepath.Join(dir, "set", setName))
	source, err := cmd.signed(filepath.Join(dir, "set"), pair.Source.Tag, issued)
	if err != nil {
		return "", "source_set " + err.Error()
	}
	entry, want := pair, target.ManifestDigest
	entry.Target.ManifestDigest, entry.Target.Sequence = target.ManifestDigest, target.Sequence
	// No set names the layouts and the sync version, so these come from the row:
	// a test holds the layouts, and the private copy measures sync.
	seen := update.Observed{
		Source: source.Set, Target: target.Set, Platform: update.Platform{OS: "linux", Arch: "amd64"},
		InstalledSchemas: update.Schemas{Core: int(source.core)}, SourcePostgreSQL: source.postgres, TargetPostgreSQL: target.postgres,
		LayoutVersion: pair.LayoutVersion, PrincipalLayoutVersion: pair.PrincipalLayoutVersion, RunningRelease: o.tag[1:],
	}
	for _, schemas := range pair.EligibleSourceSchemas {
		seen.InstalledSchemas.Sync = schemas.Sync
	}
	if o.document+o.signed == "" {
		minor, _ := strconv.ParseUint(strings.TrimPrefix(source.postgres, "16."), 10, 64)
		want, seen.TargetPostgreSQL = "candidate", fmt.Sprintf("16.%d", max(minor, pair.TargetMinMinor))
	}
	if _, reason := update.AdmitPair([]update.Pair{entry}, seen); reason != update.ReasonAllowed {
		return "", "pair " + reason.String()
	}
	if pair.OldestSourceSequence != source.Sequence {
		return "", "floor" // a lower one promises something for releases that nobody exercised
	}
	// M659 point 6 wants the migration row (M639 point 24, T2) before the first such
	// pair. The order that builds it puts its names into pairProofs and removes this.
	if pair.MigrationDigest != "" {
		return "", "migration"
	}
	line = fmt.Sprintln("pair", source.Tag, source.commit, source.ManifestDigest, cmp.Or(pair.MigrationDigest, "none"))
	word = checkPairReceipt(filepath.Join(dir, "receipt.json"), o.commit, source.ManifestDigest, want)
	if word == "" && o.document+o.signed != "" && uint64(pair.TargetSchemas.Core) != target.core {
		return "", "target_schema"
	}
	return line, word
}

func checkPairReceipt(path, commit, source, target string) string {
	raw, _, _ := readBoundedInput(path, 1<<16)
	var got pairReceipt
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	switch {
	case trust.StrictProfile(raw) != nil || dec.Decode(&got) != nil || got.Version != 1 || got.Made.IsZero():
		return "receipt"
	case got.Commit != commit:
		return "receipt commit"
	case got.Source != source:
		return "receipt source"
	case got.Target != target:
		return "receipt target"
	case !slices.Equal(got.Passed, pairProofs):
		return "receipt passed"
	}
	return ""
}
