package trust

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func TestHandoffTransitionTable(t *testing.T) {
	states := []string{"staged", "activating", "activated", "superseded", "retired", "faulted"}
	for _, from := range states {
		for _, to := range states {
			t.Run(from+"_to_"+to, func(t *testing.T) {
				j := HandoffJournal{Generations: map[string]HandoffRecord{"fixture": {State: from}}}
				allowed := from != to && (from == "activating" && to == "faulted" || from == "staged" && to == "activating" || from == "activating" && to == "activated" || from == "activated" && to == "superseded" || from == "superseded" && to == "retired")
				err := handoffTransition(&j, "fixture", to)
				if (err == nil) != allowed {
					t.Fatal("incorrect transition classification")
				}
				if err != nil && j.Generations["fixture"].State != from {
					t.Fatal("refused transition mutated state")
				}
			})
		}
	}
}

func TestHandoffInterruptedActivationReconcilesOrFaults(t *testing.T) {
	for _, tamper := range []bool{false, true} {
		name := "complete"
		if tamper {
			name = "fault"
		}
		t.Run(name, func(t *testing.T) {
			root, g, _ := payloadFixture(t)
			funnelRecordActivatingIntent(t, root, g.Name)
			if tamper && os.WriteFile(filepath.Join(root, "payload", g.Name, filepath.FromSlash(g.Host)), []byte("evil"), 0755) != nil {
				t.Fatal("fixture tamper")
			}
			j, err := InspectHandoff(t.Context(), root)
			if err != nil {
				t.Fatalf("reconciliation: %s", reasonOf(err))
			}
			want := "activated"
			if tamper {
				want = "faulted"
			}
			if j.Generations[g.Name].State != want {
				t.Fatalf("reconciled state=%s", j.Generations[g.Name].State)
			}
			if !tamper && j.Generations[g.Name].Receipt == nil {
				t.Fatal("reconciliation lacks activation receipt")
			}
			if _, err = InspectHandoff(t.Context(), root); err != nil {
				t.Fatal("reconciliation not stable")
			}
		})
	}
}

func handoffSupersededFixture(t *testing.T) (string, Generation, Generation) {
	t.Helper()
	f := payloadInput(t)
	first, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatal("fixture stage")
	}
	if _, _, err = Activate(t.Context(), f.root, first.Name, f.clock); err != nil {
		t.Fatal("fixture activate")
	}
	f = payloadNext(t, f, 2)
	next, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatal("fixture next stage")
	}
	if _, _, err = Activate(t.Context(), f.root, next.Name, f.clock); err != nil {
		t.Fatal("fixture next activate")
	}
	return f.root, first, next
}

func TestRetireActivatedDescriptorAndProcessReferences(t *testing.T) {
	root, first, next := handoffSupersededFixture(t)
	j, err := InspectHandoff(t.Context(), root)
	if err != nil || j.Generations[first.Name].State != "superseded" {
		t.Fatal("previous activation not superseded")
	}
	if _, err := LoadGeneration(root, first.Name); err != nil {
		t.Fatal("superseded generation removed automatically")
	}
	noProcess := func(context.Context, string) (bool, error) { return false, nil }
	if err := fixtureRetire(t.Context(), root, next.Name, noProcess); err != ReasonGenerationReferenced {
		t.Fatal("active retirement not refused")
	}
	dir := filepath.Join(root, "service")
	if privateDirectory(dir, true) != nil {
		t.Fatal("fixture service directory")
	}
	d := map[string]any{"payload": ServicePayload{Generation: first.Name, Host: filepath.Join(root, "payload", first.Name, filepath.FromSlash(first.Host))}}
	if writePrivateJSON(dir, "descriptor.json", d) != nil {
		t.Fatal("fixture descriptor")
	}
	if err := fixtureRetire(t.Context(), root, first.Name, noProcess); err != ReasonGenerationReferenced {
		t.Fatal("descriptor reference not refused")
	}
	if os.Remove(filepath.Join(dir, "descriptor.json")) != nil {
		t.Fatal("fixture descriptor removal")
	}
	if err := fixtureRetire(t.Context(), root, first.Name, func(context.Context, string) (bool, error) { return true, nil }); err != ReasonGenerationReferenced {
		t.Fatal("process reference not refused")
	}
	if err := fixtureRetire(t.Context(), root, first.Name, func(context.Context, string) (bool, error) { return false, ReasonProcessObservationUnavailable }); err != ReasonProcessObservationUnavailable {
		t.Fatal("unknown process visibility allowed retirement")
	}
	if err := fixtureRetire(t.Context(), root, first.Name, noProcess); err != nil {
		t.Fatal("unreferenced superseded retirement failed")
	}
	j, err = loadHandoff(root)
	if err != nil || j.Generations[first.Name].State != "retired" {
		t.Fatal("retirement not recorded")
	}
	if _, err = os.Lstat(filepath.Join(root, "payload", first.Name)); !os.IsNotExist(err) {
		t.Fatal("retired generation retained")
	}
	if _, err = LoadGeneration(root, next.Name); err != nil {
		t.Fatal("retirement damaged active generation")
	}
}

func TestHandoffPrivateReadsAndStrictLocalJSON(t *testing.T) {
	root, g, _ := payloadFixture(t)
	dir := filepath.Join(root, "payload")
	name := filepath.Join(dir, "handoff.json")
	original, err := os.ReadFile(name)
	if err != nil {
		t.Fatal("fixture journal read")
	}
	// The first row carries a duplicate "version" member; the local JSON
	// profile rejects duplicate keys before the version probe runs, so the
	// specific reason is the codec's own refusal and the row asserts only
	// err != nil. The second row is a well-formed v1 object with an
	// unexpected member; handoffVersionProbe judges by the version member
	// alone, so loadHandoff returns ReasonInstallationOutdated. Asserting
	// that exact reason pins the v1 → installation_outdated path at
	// InspectHandoff for every platform.
	badRows := []struct {
		data       []byte
		wantReason Reason
	}{
		{[]byte(`{"version":1,"version":1,"revision":1,"generations":{}}`), ""},
		{[]byte(`{"version":1,"revision":1,"generations":{},"unexpected":true}`), ReasonInstallationOutdated},
	}
	for _, bad := range badRows {
		if os.WriteFile(name, bad.data, 0600) != nil {
			t.Fatal("fixture corrupt write")
		}
		_, err := InspectHandoff(t.Context(), root)
		if err == nil {
			t.Fatal("invalid journal accepted")
		}
		if bad.wantReason != "" && err != bad.wantReason {
			t.Fatalf("version-1 journal with unexpected member: want %q, got %q", bad.wantReason, reasonOf(err))
		}
	}
	if os.WriteFile(name, original, 0600) != nil || os.Chmod(name, 0644) != nil {
		t.Fatal("fixture privacy change")
	}
	if _, err := InspectHandoff(t.Context(), root); err == nil {
		t.Fatal("public journal accepted")
	}
	if os.Chmod(name, 0600) != nil {
		t.Fatal("fixture privacy restore")
	}
	var j HandoffJournal
	if json.Unmarshal(original, &j) != nil || j.Generations[g.Name].State != "staged" {
		t.Fatal("fixture original invalid")
	}
	if runtime.GOOS != "linux" {
		if err := Retire(t.Context(), root, g.Name); err != ReasonHandoffTransition {
			t.Fatal("staged retirement classification")
		}
	}
}

func TestRetireResumesCommittedCleanup(t *testing.T) {
	root, first, next := handoffSupersededFixture(t)
	j, err := loadHandoff(root)
	if err != nil {
		t.Fatal("fixture handoff")
	}
	if handoffTransition(&j, first.Name, "retired") != nil || fixtureSaveHandoff(t, root, &j) != nil {
		t.Fatal("fixture retirement intent")
	}
	if os.Chmod(filepath.Join(root, "payload", first.Name), 0700) != nil {
		t.Fatal("fixture interrupted cleanup")
	}
	noProcess := func(context.Context, string) (bool, error) { return false, nil }
	if err := fixtureRetire(t.Context(), root, first.Name, noProcess); err != nil {
		t.Fatal("committed cleanup did not resume")
	}
	if err := fixtureRetire(t.Context(), root, first.Name, noProcess); err != nil {
		t.Fatal("completed cleanup not idempotent")
	}
	if _, err := LoadGeneration(root, next.Name); err != nil {
		t.Fatal("resumed cleanup damaged current generation")
	}
}

func TestHandoffRefusesAmbiguousIntents(t *testing.T) {
	f := payloadInput(t)
	first, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatal("first fixture stage")
	}
	f = payloadNext(t, f, 2)
	second, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatal("second fixture stage")
	}
	// The codec refuses two activating rows, so the encoder cannot produce
	// these bytes from an in-memory journal. Hand-build the bytes with the
	// real wire member names and all six per-row members, then confirm the
	// probe stays false (version is 2) and the codec refuses at the
	// "at most one activating" guard. The control is that the same bytes
	// with one row flipped to a staged row load.
	anchor := map[string]any{"document": strings.Repeat("a", 64), "installed": strings.Repeat("b", 64)}
	activatingRow := func(predGen string) map[string]any {
		return map[string]any{
			"state":               "activating",
			"receipt":             nil,
			"activation_revision": uint64(0),
			"predecessor":         map[string]any{"generation": predGen, "activation_revision": uint64(0)},
			"update_binding":      nil,
			"staging_anchor":      anchor,
		}
	}
	stagedRow := map[string]any{
		"state":               "staged",
		"receipt":             nil,
		"activation_revision": uint64(0),
		"predecessor":         nil,
		"update_binding":      nil,
		"staging_anchor":      anchor,
	}
	path := filepath.Join(f.root, "payload", "handoff.json")
	ambiguous := map[string]any{
		"version":  uint64(2),
		"revision": uint64(2),
		"generations": map[string]any{
			first.Name:  activatingRow(""),
			second.Name: activatingRow(""),
		},
	}
	data, err := json.Marshal(ambiguous)
	if err != nil {
		t.Fatal("fixture ambiguous intent marshal")
	}
	if os.WriteFile(path, data, 0600) != nil {
		t.Fatal("fixture ambiguous intent write")
	}
	if _, err := InspectHandoff(t.Context(), f.root); err != ReasonStateInvalid {
		t.Fatal("ambiguous intents guessed an activation order")
	}
	// Control: flip one row to staged and the file loads.
	control := map[string]any{
		"version":  uint64(2),
		"revision": uint64(2),
		"generations": map[string]any{
			first.Name:  activatingRow(""),
			second.Name: stagedRow,
		},
	}
	controlData, err := json.Marshal(control)
	if err != nil {
		t.Fatal("control marshal")
	}
	if os.WriteFile(path, controlData, 0600) != nil {
		t.Fatal("control write")
	}
	// Control loads (one activating row, one staged, both predecessors OK).
	// The journal is rejected by reconcile because the staged row has no
	// ActivatedAt in any activated row; but the load itself succeeds, which
	// is what the ambiguity guard distinguishes.
	if _, err := loadHandoff(f.root); err != nil {
		t.Fatalf("control does not load: %s", reasonOf(err))
	}
}

func TestHandoffRechecksOwnershipAndRetirementIdentity(t *testing.T) {
	for _, kind := range []string{"ownership", "identity"} {
		t.Run(kind, func(t *testing.T) {
			root, first, next := handoffSupersededFixture(t)
			want := ReasonOwnershipOverlap
			if kind == "ownership" {
				receipt := ChannelReceipt{Channel: "shell", OwnedPaths: []string{filepath.Join(root, "payload", first.Name)}, InstallingIdentity: strconv.Itoa(os.Getuid()), DeclaredAt: first.StagedAt, Revision: 1}
				if WriteChannelReceipt(t.Context(), root, receipt) != nil {
					t.Fatal("fixture ownership revision")
				}
				if p, _, err := Activate(t.Context(), root, next.Name, Clock{Now: next.StagedAt, Trusted: true}); err != want || p.Host != "" {
					t.Fatal("activation ignored changed package ownership")
				}
			} else {
				want = ReasonPayloadIdentity
				host := filepath.Join(root, "payload", first.Name, filepath.FromSlash(first.Host))
				replacement := host + ".replacement"
				if os.WriteFile(replacement, []byte("data"), 0755) != nil || os.Rename(replacement, host) != nil {
					t.Fatal("fixture host identity swap")
				}
			}
			called := false
			err := fixtureRetire(t.Context(), root, first.Name, func(context.Context, string) (bool, error) { called = true; return false, nil })
			if err != want || called {
				t.Fatal("retirement failed to fence ownership or original executable identity before process observation")
			}
			if _, err := os.Lstat(filepath.Join(root, "payload", first.Name)); err != nil {
				t.Fatal("refused retirement removed generation")
			}
		})
	}
}

func TestLocalRecordJSONRejectsInvalidUnicode(t *testing.T) {
	for _, raw := range [][]byte{[]byte("{\"field\":\"\\ud800\"}"), {'{', '"', 'f', '"', ':', '"', 0xff, '"', '}'}} {
		if localJSONProfile(raw) != ReasonStateInvalid {
			t.Fatal("invalid local JSON unicode accepted")
		}
	}
}
