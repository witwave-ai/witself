package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	pairsOld = "v1.2.3"
	pairsNew = "v1.2.4"
)

type pairsKeys struct{ root, release, foreign *rsa.PrivateKey }

// pairsFixture holds N's folder, B's document in both forms, the row and the receipt.
type pairsFixture struct {
	keys             pairsKeys
	oldRoot, newRoot *rsa.PrivateKey
	oldSet, newSet   trust.ComponentSet
	evidence, signed string
	cmd              pairsCommand
	rows             []update.Pair
	receipt          map[string]any
	tag, mode        string
	oldDigest, tail  string // tail follows the receipt
}

func pairsDocument(tag, commit, issued, expires string) trust.ComponentSet {
	sum := fixtureSum([]byte("x"))
	platform := trust.Platform{OS: "linux", Arch: "amd64", MinOS: "linux", GlibcFloor: "2.35"}
	for _, role := range []string{"app", "service_host", "server", "worker", "postgresql"} {
		c := trust.Component{
			Role: role, Version: tag[1:], Archive: trust.Archive{Name: role + ".zip", Size: 10, SHA256: sum, Format: "zip"},
			Inventory: []trust.InventoryEntry{{Path: "bin/" + role, Size: 1, SHA256: sum, Mode: "0755", Executable: true}},
			DependsOn: []string{}, RequiredExtensions: []trust.Extension{}, Schema: trust.Schema{Target: 100, AcceptedMin: 100, AcceptedMax: 100},
			Ownership: trust.Ownership{PackageOwnedPaths: []string{}, PrivatePayloadPaths: []string{"bin/" + role}},
		}
		platform.Components = append(platform.Components, c)
	}
	set := trust.ComponentSet{
		FormatVersion: 1, Critical: []string{}, Kind: "component_set", RootSequence: 1, DelegationSequence: 1,
		ReleaseSequence: releaseSequence(tag), ReleaseTag: tag, Channel: "stable", IssuedAt: issued, ExpiresAt: expires,
		Source: trust.Source{Repository: "fixture", Commit: commit}, Provenance: trust.Provenance{ChecksumsSHA256: sum, SigstoreBundle: "sums.json"},
		License: "LICENSE", SBOM: "sbom.json", Rollback: trust.Rollback{AllowedTargets: []uint64{}}, Platforms: []trust.Platform{platform},
	}
	setPairsPostgres(&set, "16.16")
	return set
}

func setPairsPostgres(set *trust.ComponentSet, version string) {
	c := &set.Platforms[0].Components[4]
	c.Version = version
	c.PostgreSQL = &trust.PostgreSQL{Major: 16, Version: version, Distribution: "fixture", Build: "fixture", RuntimeLibraries: []string{}, DataLayoutVersion: 1}
}

func newPairsFixture(t *testing.T, keys pairsKeys, mode string) *pairsFixture {
	commit := strings.Repeat("b", 40)
	return &pairsFixture{
		keys: keys, oldRoot: keys.root, newRoot: keys.root, tag: pairsNew, mode: mode,
		evidence: filepath.Join(t.TempDir(), "evidence"), signed: filepath.Join(t.TempDir(), "signed"),
		oldSet: pairsDocument(pairsOld, strings.Repeat("a", 40), "2026-01-02T00:00:00Z", "2026-02-01T00:00:00Z"),
		newSet: pairsDocument(pairsNew, commit, "2026-01-10T00:00:00Z", "2026-02-10T00:00:00Z"),
		cmd: pairsCommand{
			tool: &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: commit}, {Key: "vcs.modified", Value: "false"}}},
			roots: func() ([]trust.PublicKey, error) {
				root, err := trust.PublicKeyFromRSA(&keys.root.PublicKey)
				return []trust.PublicKey{root}, err
			},
			now: func() time.Time { return time.Date(2026, 1, 15, 0, 0, 0, 0, time.UTC) },
		},
	}
}

func (f *pairsFixture) sign(t *testing.T, dir string, set trust.ComponentSet, root *rsa.PrivateKey) string {
	t.Helper()
	release, err := trust.PublicKeyFromRSA(&f.keys.release.PublicKey)
	commandFileCheck(t, err)
	commandFileCheck(t, os.MkdirAll(dir, 0700))
	var raw []byte
	for _, doc := range []struct {
		name, kind string
		value      any
		key        *rsa.PrivateKey
	}{
		{"delegation.json", "delegation", trust.Delegation{
			Kind: "delegation", FormatVersion: 1, Critical: []string{}, RootSequence: 1, DelegationSequence: 1,
			IssuedAt: "2026-01-01T00:00:00Z", ExpiresAt: "2026-03-01T00:00:00Z", Keys: []trust.PublicKey{release}, RevokedKeyIDs: []string{},
		}, root},
		{setName, "component_set", set, f.keys.release},
	} {
		raw, err = json.Marshal(doc.value)
		commandFileCheck(t, err)
		envelope, err := trust.SignDocument(raw, doc.kind, doc.key)
		commandFileCheck(t, err)
		writeFixture(t, filepath.Join(dir, doc.name), raw)
		writeFixture(t, filepath.Join(dir, doc.name+".sig.json"), envelope)
	}
	return fixtureSum(raw)
}

// publish writes both documents, and a row and a receipt that fit them.
func (f *pairsFixture) publish(t *testing.T) {
	t.Helper()
	f.oldDigest = f.sign(t, filepath.Join(f.evidence, pairsOld, "set"), f.oldSet, f.oldRoot)
	target := f.sign(t, f.signed, f.newSet, f.newRoot)
	if f.mode == "" {
		target = "candidate"
	}
	schemas := update.Schemas{Core: 100, Sync: 7}
	f.rows = []update.Pair{{
		Source: update.Set{ManifestDigest: f.oldDigest, Channel: "stable", Sequence: releaseSequence(pairsOld), Tag: pairsOld},
		Target: update.Set{Channel: "stable", Tag: pairsNew}, OldestSourceSequence: releaseSequence(pairsOld),
		Platform: update.Platform{OS: "linux", Arch: "amd64"}, EligibleSourceSchemas: []update.Schemas{schemas}, TargetSchemas: schemas,
		PostgreSQLMajor: 16, SourceMinMinor: 16, TargetMinMinor: 16, LayoutVersion: 3, PrincipalLayoutVersion: 2,
	}}
	f.receipt = map[string]any{
		"version": 1, "commit": strings.Repeat("b", 40), "source": f.oldDigest, "target": target,
		"passed": []string{"own TestUpdateRun", "released TestUpdateRun", "old TestOldRelease"}, "made": "2026-01-14T00:00:00Z",
	}
}

func (f *pairsFixture) run(t *testing.T) (code int, stdout, stderr string) {
	t.Helper()
	raw, err := json.Marshal(f.receipt)
	commandFileCheck(t, err)
	writeFixture(t, filepath.Join(f.evidence, pairsOld, "receipt.json"), append(raw, f.tail...))
	args := []string{"--tag", f.tag, "--commit", strings.Repeat("b", 40), "--evidence", f.evidence}
	switch f.mode {
	case "--document":
		args = append(args, f.mode, filepath.Join(f.signed, setName))
	case "--signed":
		args = append(args, f.mode, f.signed)
	}
	var out, refusal bytes.Buffer
	if f.cmd.out == nil {
		f.cmd.out = &out
	}
	f.cmd.pairs = func() []update.Pair { return f.rows }
	code = f.cmd.run(args, &refusal)
	return code, out.String(), refusal.String()
}

type pairsFailingWriter struct{}

func (pairsFailingWriter) Write([]byte) (int, error) { return 0, errors.New("full") }

func TestPairs(t *testing.T) {
	var keys pairsKeys
	for _, key := range []**rsa.PrivateKey{&keys.root, &keys.release, &keys.foreign} {
		var err error
		*key, err = rsa.GenerateKey(rand.Reader, 3072)
		commandFileCheck(t, err)
	}
	type fixture = pairsFixture
	record := func(f *fixture, i int, value string) { f.cmd.tool.Settings[i].Value = value }
	at := func(f *fixture, month time.Month, day int) {
		f.cmd.now = func() time.Time { return time.Date(2026, month, day, 0, 0, 0, 0, time.UTC) }
	}
	folder := func(f *fixture, name string) { commandFileCheck(t, os.MkdirAll(filepath.Join(f.evidence, name), 0700)) }
	otherTargetCore := func(f *fixture) {
		f.newSet.Platforms[0].Components[4].Schema = trust.Schema{Target: 101, AcceptedMin: 100, AcceptedMax: 101}
	}
	for _, row := range []struct {
		name, mode string
		document   func(*fixture) // before the documents are signed
		change     func(*fixture) // afterwards
		word       string
	}{
		{name: "good_before_tag"},
		{name: "good_document", mode: "--document"},
		{name: "good_signed", mode: "--signed"},
		{name: "program_other_commit", change: func(f *fixture) { record(f, 0, strings.Repeat("c", 40)) }, word: "program"},
		{name: "program_modified", change: func(f *fixture) { record(f, 1, "true") }, word: "program"},
		{name: "program_without_record", change: func(f *fixture) { f.cmd.tool = nil }, word: "program"},
		{name: "source_foreign_root", document: func(f *fixture) { f.oldRoot = f.keys.foreign }, word: "source_set unknown_key"},
		{name: "roots_refused", change: func(f *fixture) {
			f.cmd.roots = func() ([]trust.PublicKey, error) { return nil, trust.ReasonInvalidKey }
		}, word: "source_set invalid_key"},
		{name: "source_expired", change: func(f *fixture) { at(f, time.February, 5) }},
		{name: "source_digest", change: func(f *fixture) {
			last := "0"
			if strings.HasSuffix(f.oldDigest, last) {
				last = "1"
			}
			f.rows[0].Source.ManifestDigest = f.oldDigest[:63] + last
		}, word: "pair source_set"},
		{name: "source_core", change: func(f *fixture) {
			f.rows[0].EligibleSourceSchemas[0].Core--
			f.rows[0].TargetSchemas.Core--
		}, word: "pair source_schemas"},
		{name: "source_postgresql", change: func(f *fixture) {
			f.rows[0].SourceMinMinor, f.rows[0].TargetMinMinor = 17, 17
		}, word: "pair source_postgresql"},
		{name: "target_postgresql_candidate", change: func(f *fixture) { f.rows[0].TargetMinMinor = 17 }},
		{name: "target_postgresql_document", mode: "--document", document: func(f *fixture) { setPairsPostgres(&f.newSet, "16.15") }, word: "pair target_postgresql"},
		{name: "target_schema_candidate", document: otherTargetCore},
		{name: "target_schema_document", mode: "--document", document: otherTargetCore, word: "target_schema"},
		{name: "target_schema_signed", mode: "--signed", document: otherTargetCore, word: "target_schema"},
		{name: "target_schema_admission_precedence", mode: "--signed", document: otherTargetCore,
			change: func(f *fixture) { f.rows[0].TargetMinMinor++ }, word: "pair target_postgresql"},
		{name: "target_schema_receipt_precedence", mode: "--document", document: otherTargetCore,
			change: func(f *fixture) { f.receipt["target"] = "candidate" }, word: "receipt target"},
		{name: "target_other_tag", change: func(f *fixture) { f.tag = "v1.2.5" }, word: "pair target_set"},
		{name: "target_document_tag", mode: "--document", document: func(f *fixture) { f.newSet.ReleaseTag = "v1.2.5" }, word: "pair target_set"},
		{name: "migration", change: func(f *fixture) {
			f.rows[0].TargetSchemas.Core++
			f.rows[0].MigrationDigest = strings.Repeat("d", 64)
		}, word: "migration"},
		{name: "floor", change: func(f *fixture) { f.rows[0].OldestSourceSequence-- }, word: "floor"},
		{name: "row_digest", change: func(f *fixture) { f.rows[0].Target.ManifestDigest = strings.Repeat("e", 64) }, word: "row"},
		{name: "row_sequence", change: func(f *fixture) { f.rows[0].Target.Sequence = 9 }, word: "row"},
		{name: "document_other_commit", mode: "--document", document: func(f *fixture) { f.newSet.Source.Commit = strings.Repeat("c", 40) }, word: "document"},
		{name: "document_unreadable", mode: "--document", change: func(f *fixture) {
			writeFixture(t, filepath.Join(f.signed, setName), []byte("{"))
		}, word: "document"},
		{name: "signed_foreign_root", mode: "--signed", document: func(f *fixture) { f.newRoot = f.keys.foreign }, word: "target_set unknown_key"},
		{name: "signed_expired", mode: "--signed", change: func(f *fixture) { at(f, time.February, 11) }, word: "target_set expired"},
		{name: "receipt_commit", change: func(f *fixture) { f.receipt["commit"] = strings.Repeat("c", 40) }, word: "receipt commit"},
		{name: "receipt_source", change: func(f *fixture) { f.receipt["source"] = strings.Repeat("d", 64) }, word: "receipt source"},
		{name: "receipt_target", mode: "--signed", change: func(f *fixture) { f.receipt["target"] = strings.Repeat("d", 64) }, word: "receipt target"},
		{name: "receipt_candidate", mode: "--document", change: func(f *fixture) { f.receipt["target"] = "candidate" }, word: "receipt target"},
		{name: "receipt_name_missing", change: func(f *fixture) { f.receipt["passed"] = f.receipt["passed"].([]string)[:2] }, word: "receipt passed"},
		{name: "receipt_name_more", change: func(f *fixture) { f.receipt["passed"] = append(f.receipt["passed"].([]string), "more") }, word: "receipt passed"},
		{name: "receipt_member", change: func(f *fixture) { f.receipt["note"] = "x" }, word: "receipt"},
		{name: "receipt_tail", change: func(f *fixture) { f.tail = "{}" }, word: "receipt"},
		{name: "receipt_version", change: func(f *fixture) { f.receipt["version"] = 2 }, word: "receipt"},
		{name: "receipt_time", change: func(f *fixture) { delete(f.receipt, "made") }, word: "receipt"},
		{name: "second_row_unproved", change: func(f *fixture) {
			second := f.rows[0]
			second.Source.Tag = "v1.2.2"
			f.rows = append(f.rows, second)
		}, word: "source_set input_unavailable"},
		{name: "evidence_without_row", change: func(f *fixture) { f.rows = nil }, word: "evidence"},
		{name: "evidence_more", change: func(f *fixture) { folder(f, "v1.2.1") }, word: "evidence"},
		{name: "evidence_ignored_names", change: func(f *fixture) {
			folder(f, ".other")
			writeFixture(t, filepath.Join(f.evidence, "notes.txt"), nil)
		}},
		{name: "output", change: func(f *fixture) { f.cmd.out = pairsFailingWriter{} }, word: "output"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newPairsFixture(t, keys, row.mode)
			if row.document != nil {
				row.document(f)
			}
			f.publish(t)
			if row.change != nil {
				row.change(f)
			}
			code, stdout, stderr := f.run(t)
			wantCode, wantOut, wantErr := 0, "pair "+pairsOld+" "+strings.Repeat("a", 40)+" "+f.oldDigest+" none\n", ""
			if row.word != "" {
				wantCode, wantOut, wantErr = 1, "", "component-release: pairs refused: "+row.word+"\n"
			}
			if stderr != wantErr {
				t.Fatalf("refusal = %q, want %q", stderr, wantErr)
			}
			if code != wantCode || stdout != wantOut {
				t.Fatalf("status %d with %d lines, want %d with %d exact lines", code, strings.Count(stdout, "\n"), wantCode, strings.Count(wantOut, "\n"))
			}
		})
	}
}

func TestPairsNone(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "file")
	writeFixture(t, file, nil)
	args := []string{"--tag", pairsNew, "--commit", strings.Repeat("b", 40), "--evidence", filepath.Join(dir, "missing")}
	for _, row := range []struct{ name, evidence, stdout, stderr string }{
		{"no_row", args[5], "pairs none\n", ""},
		{"evidence_not_a_folder", file, "", "component-release: pairs refused: evidence\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cmd := newPairsFixture(t, pairsKeys{}, "").cmd
			var stdout, stderr bytes.Buffer
			cmd.out, cmd.pairs = &stdout, func() []update.Pair { return nil }
			code := cmd.run(append(args[:5:5], row.evidence), &stderr)
			if stdout.String() != row.stdout || stderr.String() != row.stderr || (code == 0) != (row.stderr == "") {
				t.Fatalf("status %d with %q and %q", code, stdout.String(), stderr.String())
			}
		})
	}
	for name, tc := range map[string]struct {
		args []string
		word string
	}{
		"missing":      {args[:4], "arguments"},
		"odd":          {append(args[:6:6], "--document"), "arguments"},
		"twice":        {append(args[:6:6], "--tag", pairsNew), "arguments"},
		"unknown":      {append(args[:6:6], "--other", "x"), "arguments"},
		"two_targets":  {append(args[:6:6], "--document", "x", "--signed", "y"), "arguments"},
		"bad_tag":      {append([]string{"--tag", "1.2.4"}, args[2:]...), "arguments"},
		"short_commit": {append([]string{"--tag", pairsNew, "--commit", "bbbb"}, args[4:]...), "arguments"},
	} {
		t.Run(name, func(t *testing.T) {
			var stderr bytes.Buffer
			if code := run(append([]string{"pairs"}, tc.args...), &stderr); code != 1 || stderr.String() != "component-release: pairs refused: "+tc.word+"\n" {
				t.Fatalf("status %d with %q, want the word %q", code, stderr.String(), tc.word)
			}
		})
	}
}
