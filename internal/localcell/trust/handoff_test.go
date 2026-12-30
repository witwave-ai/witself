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

// A first activation that fails its check stays pending, and the caller gets the
// journal beside the reason.
func TestHandoffInterruptedActivationCompletesOrStaysPending(t *testing.T) {
	for _, tamper := range []bool{false, true} {
		name := "complete"
		if tamper {
			name = "stay_pending"
		}
		t.Run(name, func(t *testing.T) {
			root, g, _ := payloadFixture(t)
			funnelRecordActivatingIntent(t, root, g.Name)
			if tamper && os.WriteFile(filepath.Join(root, "payload", g.Name, filepath.FromSlash(g.Host)), []byte("evil"), 0755) != nil {
				t.Fatal("fixture tamper")
			}
			want, reason := "activated", error(nil)
			if tamper {
				want, reason = "activating", ReasonActivationPendingReinstall
			}
			// The second call meets what the first one left.
			for range 2 {
				j, err := InspectHandoff(t.Context(), root)
				if err != reason {
					t.Fatalf("settlement returned %s", reasonOf(err))
				}
				if j.Generations[g.Name].State != want {
					t.Fatalf("settled state=%s", j.Generations[g.Name].State)
				}
				if !tamper && j.Generations[g.Name].Receipt == nil {
					t.Fatal("settlement lacks activation receipt")
				}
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
	// The first row carries a duplicate "version" member. The local JSON
	// profile refuses duplicate keys, so the version probe answers false and
	// the codec refuses the bytes as damage. The second row is a well-formed
	// v1 object with an unexpected member; handoffVersionProbe judges by the
	// version member alone, so loadHandoff returns ReasonInstallationOutdated
	// and InspectHandoff returns it unchanged. On Windows the fixture skips.
	badRows := []struct {
		name       string
		data       []byte
		wantReason Reason
	}{
		{"duplicate version member", []byte(`{"version":1,"version":1,"revision":1,"generations":{}}`), ReasonStateInvalid},
		{"version 1 with an unexpected member", []byte(`{"version":1,"revision":1,"generations":{},"unexpected":true}`), ReasonInstallationOutdated},
	}
	for _, bad := range badRows {
		if os.WriteFile(name, bad.data, 0600) != nil {
			t.Fatal("fixture corrupt write")
		}
		if _, err := InspectHandoff(t.Context(), root); err != bad.wantReason {
			t.Fatalf("invalid journal, %s: want %q, got %q", bad.name, bad.wantReason, reasonOf(err))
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
	activatingRow := map[string]any{
		"state":               "activating",
		"receipt":             nil,
		"activation_revision": uint64(0),
		"predecessor":         map[string]any{"generation": "", "activation_revision": uint64(0)},
		"update_binding":      nil,
		"staging_anchor":      anchor,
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
			first.Name:  activatingRow,
			second.Name: activatingRow,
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
			first.Name:  activatingRow,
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
	// The control only loads the journal and settles nothing: the refusal
	// above came from the second activating row and from no other member.
	if _, err := loadHandoff(f.root); err != nil {
		t.Fatalf("control does not load: %s", reasonOf(err))
	}
}

func TestHandoffRechecksOwnershipAndRetirementIdentity(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func([]byte) []byte
		want error
	}{
		{"ownership", nil, ReasonOwnershipOverlap},
		{"same_size_changed_bytes", func(data []byte) []byte { data[0] ^= 1; return data }, ReasonPayloadIdentity},
		{"different_size", func(data []byte) []byte { return append(data, 0) }, ReasonPayloadIdentity},
		{"same_bytes_and_mode_new_file", func(data []byte) []byte { return data }, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, first, next := handoffSupersededFixture(t)
			generation := filepath.Join(root, "payload", first.Name)
			host := filepath.Join(generation, filepath.FromSlash(first.Host))
			if test.edit == nil {
				receipt := ChannelReceipt{Channel: "shell", OwnedPaths: []string{generation}, InstallingIdentity: strconv.Itoa(os.Getuid()), DeclaredAt: first.StagedAt, Revision: 1}
				if WriteChannelReceipt(t.Context(), root, receipt) != nil {
					t.Fatal("fixture ownership revision")
				}
				if p, _, err := Activate(t.Context(), root, next.Name, Clock{Now: next.StagedAt, Trusted: true}); err != test.want || p.Host != "" {
					t.Fatal("activation ignored changed package ownership")
				}
			} else {
				data, err := os.ReadFile(host)
				if err != nil || len(data) == 0 {
					t.Fatal("fixture original host bytes unavailable")
				}
				before, err := os.Stat(host)
				if err != nil {
					t.Fatal("fixture original host mode unavailable")
				}
				replacement := filepath.Join(root, "replacement")
				mode := before.Mode().Perm()
				if os.WriteFile(replacement, test.edit(data), mode) != nil || os.Chmod(replacement, mode) != nil || os.Rename(replacement, host) != nil {
					t.Fatal("fixture host replacement failed")
				}
				if after, err := os.Stat(host); err != nil || os.SameFile(before, after) || before.Mode() != after.Mode() {
					t.Fatal("fixture host must be a new file with the original mode")
				}
			}
			called := false
			err := fixtureRetire(t.Context(), root, first.Name, func(context.Context, string) (bool, error) { called = true; return false, nil })
			if err != test.want {
				t.Fatalf("retirement returned %v, want %v", err, test.want)
			}
			if called != (test.want == nil) {
				t.Fatalf("retirement process observation called = %t", called)
			}
			wantState := "superseded"
			if test.want == nil {
				wantState = "retired"
				if _, err := os.Lstat(generation); !os.IsNotExist(err) {
					t.Fatal("successful retirement left the generation on disk")
				}
			} else if _, err := os.Lstat(host); err != nil {
				t.Fatal("refused retirement removed the host")
			}
			if j, err := loadHandoff(root); err != nil || j.Generations[first.Name].State != wantState {
				t.Fatalf("retirement did not leave the generation in state %s", wantState)
			}
		})
	}
}

func TestRetireReceiptIdentityFields(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*ActivationReceipt)
		want error
	}{
		{"size", func(r *ActivationReceipt) { r.Identity.Size++ }, ReasonPayloadIdentity},
		{"sha256", func(r *ActivationReceipt) { r.Identity.Digest = digestBytes([]byte("different host")) }, ReasonPayloadIdentity},
		{"path", func(r *ActivationReceipt) { r.Host += ".other" }, ReasonPayloadIdentity},
		{"arguments", func(r *ActivationReceipt) { r.Args = []string{"--other"} }, ReasonPayloadIdentity},
		{"device", func(r *ActivationReceipt) { r.Identity.Device++ }, nil},
		{"inode", func(r *ActivationReceipt) { r.Identity.Inode++ }, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, first, _ := handoffSupersededFixture(t)
			j, err := loadHandoff(root)
			if err != nil {
				t.Fatal("fixture handoff unavailable")
			}
			row.edit(j.Generations[first.Name].Receipt)
			if err := fixtureSaveHandoff(t, root, &j); err != nil {
				t.Fatal("fixture receipt edit failed")
			}
			called := false
			err = fixtureRetire(t.Context(), root, first.Name, func(context.Context, string) (bool, error) {
				called = true
				return false, nil
			})
			if err != row.want || called != (row.want == nil) {
				t.Fatalf("retirement returned %v, want %v (process observation called: %t)", err, row.want, called)
			}
			wantState := "superseded"
			if row.want == nil {
				wantState = "retired"
			}
			j, err = loadHandoff(root)
			if err != nil || j.Generations[first.Name].State != wantState {
				t.Fatalf("retirement did not leave the generation in state %s", wantState)
			}
			path := filepath.Join(root, "payload", first.Name, filepath.FromSlash(first.Host))
			_, err = os.Lstat(path)
			if row.want == nil && !os.IsNotExist(err) || row.want != nil && err != nil {
				t.Fatal("generation on disk did not match the retirement outcome")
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
