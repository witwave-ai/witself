//go:build linux || darwin

// A writer session's first step compares every row of the journal with the live
// trust state and refuses before any write (ruling M567 B). These rows pin what
// is compared, what is not, where the step stands in each session, and that the
// ways out of the refusal do not pass it.

package trust

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// writeTrustState replaces the live trust state behind the installation's back,
// as a restored backup would.
func writeTrustState(t *testing.T, root string, state StateSnapshot) {
	t.Helper()
	data, err := json.Marshal(state)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "trust", "trust-state.json"), data, 0600))
}

// admitInstallation runs the admission alone, in a session of its own.
func admitInstallation(t *testing.T, root string) error {
	t.Helper()
	return withWriterSession(t.Context(), root, func(s *writerSession) error { return admitWriterSession(t.Context(), s) })
}

func TestWriterSessionRegressed(t *testing.T) {
	// The state goes back to what it was when A was staged. B's row stays.
	t.Run("older_state", func(t *testing.T) {
		f, a, b := claimFixture(t)
		_, _, err := Activate(t.Context(), f.root, b.Name, f.clock)
		requireInstallationPublishFixture(t, err)
		writeTrustState(t, f.root, a.Trust)
		requireWritersRefused(t.Context(), t, payloadNext(t, f, 3), f.root, f.root, ReasonInstallationRegressed)
	})
	// Without the admission a settlement would judge this row against the empty
	// state, and a staging would take the caller's state whole.
	t.Run("empty_state_beside_pending_row", func(t *testing.T) {
		f, _, b := claimFixture(t)
		funnelRecordActivatingIntent(t, f.root, b.Name)
		writeTrustState(t, f.root, emptyState())
		requireWritersRefused(t.Context(), t, payloadNext(t, f, 3), f.root, f.root, ReasonInstallationRegressed)
	})
	// B.3: the loader's answer comes before the first write in every session,
	// also where the session itself would read no journal or read it later.
	t.Run("damaged_journal", func(t *testing.T) {
		f := payloadInput(t)
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(f.root, "payload", "handoff.json"), []byte(`{"version":2}`), 0600))
		requireWritersRefused(t.Context(), t, f, f.root, f.root, ReasonStateInvalid)
	})
	// B.1: where a session has an ownership check, that check answers first.
	t.Run("after_ownership_check", func(t *testing.T) {
		f, a, b := claimFixture(t)
		_, _, err := Activate(t.Context(), f.root, b.Name, f.clock)
		requireInstallationPublishFixture(t, err)
		requireInstallationPublishFixture(t, WriteChannelReceipt(t.Context(), f.root, channelTestReceipt(f.root, "shell")))
		writeTrustState(t, f.root, a.Trust)
		before := installationSnapshot(t, f.root)
		n := payloadNext(t, f, 3)
		if _, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root); err != ReasonOwnershipOverlap {
			t.Errorf("staging below a declared package path: %s", reasonOf(err))
		}
		if err := Retire(t.Context(), f.root, a.Name); err != ReasonOwnershipOverlap {
			t.Errorf("retirement below a declared package path: %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, f.root, before)
	})
	// B.2: removal reads the activated name through a session that is not
	// admitted. The start does too, and its own acceptance refuses.
	t.Run("ways_out", func(t *testing.T) {
		f, a, b := claimFixture(t)
		_, _, err := Activate(t.Context(), f.root, b.Name, f.clock)
		requireInstallationPublishFixture(t, err)
		writeTrustState(t, f.root, a.Trust)
		if err := admitInstallation(t, f.root); err != ReasonInstallationRegressed {
			t.Fatalf("fixture is not regressed: %s", reasonOf(err))
		}
		before := installationSnapshot(t, f.root)
		if name, err := ReadActivatedGeneration(t.Context(), f.root); err != nil || name != b.Name {
			t.Fatalf("removal cannot read the activated generation: %s", reasonOf(err))
		}
		host := filepath.Join(f.root, "payload", b.Name, filepath.FromSlash(b.Host))
		if _, err := observeHostStart(t.Context(), f.root, b.Name, host); err != ReasonNotInstalled {
			t.Fatalf("start on a regressed installation: %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, f.root, before)
		r := openTestRemoval(t, f.root)
		requireInstallationPublishFixture(t, r.Check())
		requireInstallationPublishFixture(t, r.Lock(t.Context()))
		if err := r.Delete(); err != nil {
			t.Fatalf("removal of a regressed installation: %s", reasonOf(err))
		}
		if _, err := os.Lstat(f.root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("removal left the regressed root")
		}
	})
}

// admissionFixture saves a journal with one row in the given state and, where
// the codec asks for one, an activated row beside it. The state holds the
// records of both rows and nothing that the verifier would accept as a state.
// Its sequences are those of the first row's record. The other row's record has
// lower ones, so a state one below them still covers it. No row has a
// generation's directory.
func admissionFixture(t *testing.T, state string) (string, string, StateSnapshot) {
	t.Helper()
	root := installedRoot(t)
	live := emptyState()
	live.RootSequence, live.DelegationSequence = 2, 3
	j := claimJournal(t, root)
	add := func(name, state string, root, delegation uint64) string {
		funnelSetHandoffRow(&j, name, state)
		record := InstalledRecord{EnvelopeDigest: digestBytes([]byte(name)), KeyID: "key", RootSequence: root, DelegationSequence: delegation, ReleaseSequence: 1, ReleaseTag: "v1", OS: "linux", Arch: "amd64"}
		row := j.Generations[name]
		row.StagingAnchor.Installed = installedCommitment(record)
		j.Generations[name] = row
		live.Installed[row.StagingAnchor.Document] = record
		return row.StagingAnchor.Document
	}
	document := add("stable-1-1111111111111111", state, 2, 3)
	if state == "superseded" || state == "retired" {
		j.Revision++
		add("stable-2-2222222222222222", "activated", 1, 1)
	}
	requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &j))
	writeTrustState(t, root, live)
	return root, document, live
}

func TestAdmitWriterSession(t *testing.T) {
	// B.4: every comparison is made for every row, whatever its state. The first
	// call also shows that neither a generation's directory nor the verifier's
	// validation is asked.
	for _, state := range []string{"staged", "activating", "activated", "superseded", "retired", "faulted"} {
		for _, row := range []struct {
			name string
			edit func(live *StateSnapshot, document string)
		}{
			{"missing_record", func(live *StateSnapshot, document string) { delete(live.Installed, document) }},
			{"changed_record", func(live *StateSnapshot, document string) {
				record := live.Installed[document]
				record.Arch = "arm64"
				live.Installed[document] = record
			}},
			{"root_sequence_below", func(live *StateSnapshot, _ string) { live.RootSequence-- }},
			{"delegation_sequence_below", func(live *StateSnapshot, _ string) { live.DelegationSequence-- }},
		} {
			t.Run("row_"+state+"_"+row.name, func(t *testing.T) {
				root, document, live := admissionFixture(t, state)
				if generationVerifier(Generation{Roots: []PublicKey{live.Root}}, Clock{}).validateState(&live) == nil {
					t.Fatal("fixture state would pass the verifier")
				}
				if err := admitInstallation(t, root); err != nil {
					t.Fatalf("%s row: a state that covers it was refused: %s", state, reasonOf(err))
				}
				row.edit(&live, document)
				writeTrustState(t, root, live)
				before := installationSnapshot(t, root)
				if err := admitInstallation(t, root); err != ReasonInstallationRegressed {
					t.Fatalf("%s row, %s: %s", state, row.name, reasonOf(err))
				}
				requireUnchangedInstallation(t, root, before)
			})
		}
	}
	for _, row := range []struct {
		name string
		edit func(live *StateSnapshot)
	}{
		{"sequences_above", func(live *StateSnapshot) { live.RootSequence++; live.DelegationSequence++ }},
		// Limit of B.7: a record that no row names is not missed.
		{"record_without_row", func(live *StateSnapshot) { delete(live.Installed, digestBytes([]byte("no row"))) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, _, live := admissionFixture(t, "staged")
			live.Installed[digestBytes([]byte("no row"))] = InstalledRecord{RootSequence: 1, DelegationSequence: 1}
			writeTrustState(t, root, live)
			if err := admitInstallation(t, root); err != nil {
				t.Fatalf("fixture refused: %s", reasonOf(err))
			}
			row.edit(&live)
			writeTrustState(t, root, live)
			before := installationSnapshot(t, root)
			if err := admitInstallation(t, root); err != nil {
				t.Fatalf("a state that covers every row was refused: %s", reasonOf(err))
			}
			requireUnchangedInstallation(t, root, before)
		})
	}
	// B.4 asks for the record itself, not only for the commitment that an absent
	// record's empty value would have. Staging never writes such an anchor.
	t.Run("absent_empty_record", func(t *testing.T) {
		root, document, live := admissionFixture(t, "staged")
		j := claimJournal(t, root)
		for name, row := range j.Generations {
			row.StagingAnchor.Installed = installedCommitment(InstalledRecord{})
			j.Generations[name] = row
		}
		requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &j))
		delete(live.Installed, document)
		writeTrustState(t, root, live)
		if err := admitInstallation(t, root); err != ReasonInstallationRegressed {
			t.Fatalf("an absent record passed as an empty one: %s", reasonOf(err))
		}
	})
	t.Run("no_rows", func(t *testing.T) {
		if err := admitInstallation(t, installedRoot(t)); err != nil {
			t.Fatalf("a journal without rows was refused: %s", reasonOf(err))
		}
	})
	// B.3: the state is loaded also when there is nothing to compare.
	t.Run("damaged_state_without_rows", func(t *testing.T) {
		root := installedRoot(t)
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "trust", "trust-state.json"), []byte("{"), 0600))
		if err := admitInstallation(t, root); err != ReasonStateInvalid {
			t.Fatalf("a damaged trust state: %s", reasonOf(err))
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		root, _, _ := admissionFixture(t, "staged")
		writeTrustState(t, root, emptyState())
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		err := withWriterSession(ctx, root, func(s *writerSession) error {
			cancel()
			return admitWriterSession(ctx, s)
		})
		if err != ReasonStateIO {
			t.Fatalf("a cancelled admission: %s", reasonOf(err))
		}
	})
}

// admissionSites maps every function that opens a writer session to the
// statements of the session's body up to the admission. A body that never calls
// the admission as a statement of its own maps to nil.
func admissionSites(files map[string]*ast.File) map[string][]string {
	const admission = "if err := admitWriterSession(ctx, s); err != nil {\n\treturn err\n}"
	sites := map[string][]string{}
	for _, file := range files {
		for _, declaration := range file.Decls {
			fn, ok := declaration.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			for _, call := range entrySourceCalls(fn.Body) {
				if entrySourceName(call.Fun) != "withWriterSession" {
					continue
				}
				sites[fn.Name.Name] = nil
				body, ok := call.Args[len(call.Args)-1].(*ast.FuncLit)
				if !ok {
					continue
				}
				first := []string{}
				for _, statement := range body.Body.List {
					text := handoffGuardSyntax(statement)
					if text == admission {
						sites[fn.Name.Name] = first
						break
					}
					first = append(first, text)
				}
			}
		}
	}
	return sites
}

// The install session is built for one platform only, so this source check is
// what covers its place in the session on every other one.
func TestWriterSessionAdmissionSites(t *testing.T) {
	const ownership = "if err := checkPayloadOwnership(s.root); err != nil {\n\treturn err\n}"
	want := map[string][]string{
		"stageGeneration":          {ownership},
		"InstallGeneration":        {"if s.id != id {\n\treturn ReasonInstallationInvalid\n}"},
		"Activate":                 {},
		"InspectHandoff":           {},
		"DiscardPendingActivation": {},
		"Retire":                   {ownership},
		"Republish":                {"if s.id != id {\n\treturn ReasonInstallationInvalid\n}"},
		"WriteChannelReceipt":      {},
		// Not admitted: removal and the start read through it.
		"ReadActivatedGeneration": nil,
	}
	files := entrySourceFiles(t)
	if got := admissionSites(files); !reflect.DeepEqual(got, want) {
		t.Fatalf("writer sessions and what precedes their admission: %#v", got)
	}
	for name, file := range files {
		for _, declaration := range file.Decls {
			if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Body != nil && fn.Name.Name != "withWriterSession" {
				for _, call := range entrySourceCalls(fn.Body) {
					if entrySourceName(call.Fun) == "openWriterSession" {
						t.Errorf("%s in %s opens a writer session outside withWriterSession", fn.Name.Name, name)
					}
				}
			}
		}
	}
	other := entrySourceParse(t, "other.go", `package trust
func dropped() error {
	return withWriterSession(ctx, root, func(s *writerSession) error {
		_ = admitWriterSession(ctx, s)
		return nil
	})
}
func named() error { return withWriterSession(ctx, root, body) }`)
	if got := admissionSites(map[string]*ast.File{"other.go": other}); !reflect.DeepEqual(got, map[string][]string{"dropped": nil, "named": nil}) {
		t.Fatalf("the check misses a session that does not refuse: %#v", got)
	}
}
