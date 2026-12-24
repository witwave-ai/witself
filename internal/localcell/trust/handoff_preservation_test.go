//go:build linux || darwin

// The preservation subtests drive real writers on Unix fixtures, so the file
// carries the same build constraint as the other Unix trust-package tests.
// Pair-match refusals and the nil-claim case do not need a running writer and
// are kept together here so a reader finds every reconcile preservation and
// refusal in one file (ruling D.10, R2 §9).

package trust

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// preservationFixture stages one generation, activates it, and returns the
// journal row that the writer produced. Callers capture the row's four new
// members (Revision, Predecessor, UpdateBinding, StagingAnchor) before driving
// a further transition.
func preservationFixture(t *testing.T) (payloadFixtureInput, Generation) {
	t.Helper()
	f := payloadInput(t)
	g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatalf("fixture stage failed: %s", reasonOf(err))
	}
	if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
		t.Fatalf("fixture activation failed: %s", reasonOf(err))
	}
	return f, g
}

// requireRowEqual fails fatally when got differs from want in any of the four
// SWAP1 members. The helper carries the subtest's own message so each failure
// names the preservation site that broke.
func requireRowEqual(t *testing.T, label string, got, want HandoffRecord) {
	t.Helper()
	if got.StagingAnchor != want.StagingAnchor {
		t.Fatalf("%s: staging anchor changed", label)
	}
	// Predecessor is a pointer; compare its value through dereference so a
	// future refactor that copies the struct without copying the pointer is
	// still accepted.
	switch {
	case got.Predecessor == nil && want.Predecessor == nil:
	case got.Predecessor == nil || want.Predecessor == nil:
		t.Fatalf("%s: predecessor presence changed", label)
	case *got.Predecessor != *want.Predecessor:
		t.Fatalf("%s: predecessor changed", label)
	}
	switch {
	case got.UpdateBinding == nil && want.UpdateBinding == nil:
	case got.UpdateBinding == nil || want.UpdateBinding == nil:
		t.Fatalf("%s: update binding presence changed", label)
	case *got.UpdateBinding != *want.UpdateBinding:
		t.Fatalf("%s: update binding changed", label)
	}
	if got.Revision != want.Revision {
		t.Fatalf("%s: row revision changed", label)
	}
}

// seedUpdateBinding reads the journal and sets a non-nil UpdateBinding on the
// named row. No production writer yet produces a bound row, so the fixture
// writes one through saveHandoff. The binding is a codec-valid opaque digest.
func seedUpdateBinding(t *testing.T, root, name string) string {
	t.Helper()
	binding := strings.Repeat("c", 64)
	j, err := loadHandoff(root)
	if err != nil {
		t.Fatalf("fixture journal read failed: %s", reasonOf(err))
	}
	r, ok := j.Generations[name]
	if !ok {
		t.Fatalf("fixture journal has no row for %s", name)
	}
	r.UpdateBinding = &binding
	j.Generations[name] = r
	if err := fixtureSaveHandoff(t, root, &j); err != nil {
		t.Fatalf("fixture binding save failed: %s", reasonOf(err))
	}
	return binding
}

func TestHandoffPreservation(t *testing.T) {
	t.Run("anchor_through_completion", func(t *testing.T) {
		// Capture the anchor after staging; verify it survives completion.
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("staged journal read failed: %s", reasonOf(err))
		}
		anchor := j.Generations[g.Name].StagingAnchor
		if anchor == (HandoffAnchor{}) {
			t.Fatal("staged row carries no staging anchor")
		}
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
			t.Fatalf("activation refused: %s", reasonOf(err))
		}
		j, err = loadHandoff(f.root)
		if err != nil {
			t.Fatalf("activated journal read failed: %s", reasonOf(err))
		}
		if j.Generations[g.Name].StagingAnchor != anchor {
			t.Fatal("completion changed the staging anchor")
		}
	})

	t.Run("anchor_through_supersession", func(t *testing.T) {
		// Capture A's anchor after activation; stage and activate B; confirm
		// that A stays with its anchor as it becomes superseded.
		root, first, next := handoffSupersededFixture(t)
		j, err := loadHandoff(root)
		if err != nil {
			t.Fatalf("supersession journal read failed: %s", reasonOf(err))
		}
		if j.Generations[first.Name].State != "superseded" || j.Generations[next.Name].State != "activated" {
			t.Fatal("supersession fixture states not as expected")
		}
		if j.Generations[first.Name].StagingAnchor == (HandoffAnchor{}) {
			t.Fatal("superseded row lost its staging anchor")
		}
	})

	t.Run("anchor_through_refresh", func(t *testing.T) {
		// Activate once, capture anchor, then activate again (refresh) and
		// confirm the anchor is unchanged.
		f, g := preservationFixture(t)
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("activated journal read failed: %s", reasonOf(err))
		}
		anchor := j.Generations[g.Name].StagingAnchor
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
			t.Fatalf("refresh refused: %s", reasonOf(err))
		}
		j, err = loadHandoff(f.root)
		if err != nil {
			t.Fatalf("refreshed journal read failed: %s", reasonOf(err))
		}
		if j.Generations[g.Name].StagingAnchor != anchor {
			t.Fatal("refresh changed the staging anchor")
		}
	})

	t.Run("anchor_through_return_to_staged", func(t *testing.T) {
		// Stage A, record activating intent on A, then cause a transient
		// check error during reconcile (a channel receipt whose owned path
		// overlaps the installation's payload lifecycle). The row returns
		// to staged with its anchor preserved (reconcileHandoff D.7(d)
		// transient branch).
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		funnelRecordActivatingIntent(t, f.root, g.Name)
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("intent journal read failed: %s", reasonOf(err))
		}
		anchor := j.Generations[g.Name].StagingAnchor
		receipt := ChannelReceipt{
			Channel:            "shell",
			OwnedPaths:         []string{filepath.Join(f.root, "payload", g.Name)},
			InstallingIdentity: strconv.Itoa(os.Getuid()),
			DeclaredAt:         f.clock.Now,
			Revision:           1,
		}
		if WriteChannelReceipt(t.Context(), f.root, receipt) != nil {
			t.Fatal("fixture channel receipt write failed")
		}
		if _, err := InspectHandoff(t.Context(), f.root); err != nil {
			t.Fatalf("inspect after transient error: %s", reasonOf(err))
		}
		j, err = loadHandoff(f.root)
		if err != nil {
			t.Fatalf("recovered journal read failed: %s", reasonOf(err))
		}
		r := j.Generations[g.Name]
		if r.State != "staged" {
			t.Fatalf("row did not return to staged (state=%s)", r.State)
		}
		if r.StagingAnchor != anchor {
			t.Fatal("return to staged changed the staging anchor")
		}
	})

	t.Run("anchor_through_check_error_fault", func(t *testing.T) {
		// Stage A, record activating intent on A, tamper A's host
		// executable to change its digest, inspect: the non-transient
		// check error faults the row with the anchor preserved
		// (reconcileHandoff D.7(d) default branch).
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		funnelRecordActivatingIntent(t, f.root, g.Name)
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("intent journal read failed: %s", reasonOf(err))
		}
		anchor := j.Generations[g.Name].StagingAnchor
		host := filepath.Join(f.root, "payload", g.Name, filepath.FromSlash(g.Host))
		if os.WriteFile(host, []byte("evil"), 0755) != nil {
			t.Fatal("fixture host tamper failed")
		}
		if _, err := InspectHandoff(t.Context(), f.root); err != nil {
			t.Fatalf("inspect after tamper: %s", reasonOf(err))
		}
		j, err = loadHandoff(f.root)
		if err != nil {
			t.Fatalf("faulted journal read failed: %s", reasonOf(err))
		}
		r := j.Generations[g.Name]
		if r.State != "faulted" {
			t.Fatalf("row did not fault (state=%s)", r.State)
		}
		if r.StagingAnchor != anchor {
			t.Fatal("fault changed the staging anchor")
		}
	})

	t.Run("anchor_through_retirement", func(t *testing.T) {
		// Supersede A, then retire A; confirm A's anchor survives the
		// retirement transition.
		root, first, _ := handoffSupersededFixture(t)
		j, err := loadHandoff(root)
		if err != nil {
			t.Fatalf("supersession journal read failed: %s", reasonOf(err))
		}
		anchor := j.Generations[first.Name].StagingAnchor
		if err := fixtureRetire(t.Context(), root, first.Name, noGenerationProcess); err != nil {
			t.Fatalf("retirement refused: %s", reasonOf(err))
		}
		j, err = loadHandoff(root)
		if err != nil {
			t.Fatalf("retired journal read failed: %s", reasonOf(err))
		}
		if j.Generations[first.Name].State != "retired" {
			t.Fatalf("retirement did not record (state=%s)", j.Generations[first.Name].State)
		}
		if j.Generations[first.Name].StagingAnchor != anchor {
			t.Fatal("retirement changed the staging anchor")
		}
	})

	t.Run("predecessor_and_revision_through_refresh", func(t *testing.T) {
		// Activate once, capture predecessor and own revision; activate
		// again (refresh) and confirm neither changed.
		f, g := preservationFixture(t)
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("activated journal read failed: %s", reasonOf(err))
		}
		row := j.Generations[g.Name]
		if row.Predecessor == nil {
			t.Fatal("activated row lacks a predecessor")
		}
		wantPred := *row.Predecessor
		wantRevision := row.Revision
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
			t.Fatalf("refresh refused: %s", reasonOf(err))
		}
		j, err = loadHandoff(f.root)
		if err != nil {
			t.Fatalf("refreshed journal read failed: %s", reasonOf(err))
		}
		refreshed := j.Generations[g.Name]
		if refreshed.Predecessor == nil || *refreshed.Predecessor != wantPred {
			t.Fatal("refresh changed the predecessor")
		}
		if refreshed.Revision != wantRevision {
			t.Fatal("refresh changed the row's own revision")
		}
	})

	t.Run("binding_through_refresh", func(t *testing.T) {
		// Seed a bound activated row through a fixture save (no production
		// writer yet writes UpdateBinding); refresh and confirm the binding
		// survives.
		f, g := preservationFixture(t)
		binding := seedUpdateBinding(t, f.root, g.Name)
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
			t.Fatalf("refresh refused: %s", reasonOf(err))
		}
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("refreshed journal read failed: %s", reasonOf(err))
		}
		got := j.Generations[g.Name].UpdateBinding
		if got == nil || *got != binding {
			t.Fatal("refresh dropped or changed the update binding")
		}
	})

	t.Run("binding_through_supersession", func(t *testing.T) {
		// Seed A with an update binding, then activate B. A's state should
		// become superseded; A's binding should survive the supersession.
		f := payloadInput(t)
		first, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("first fixture stage failed: %s", reasonOf(err))
		}
		if _, _, err := Activate(t.Context(), f.root, first.Name, f.clock); err != nil {
			t.Fatalf("first activation refused: %s", reasonOf(err))
		}
		binding := seedUpdateBinding(t, f.root, first.Name)
		next := payloadNext(t, f, 2)
		second, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, next.root)
		if err != nil {
			t.Fatalf("second fixture stage failed: %s", reasonOf(err))
		}
		if _, _, err := Activate(t.Context(), f.root, second.Name, f.clock); err != nil {
			t.Fatalf("second activation refused: %s", reasonOf(err))
		}
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("superseded journal read failed: %s", reasonOf(err))
		}
		if j.Generations[first.Name].State != "superseded" {
			t.Fatal("first row did not become superseded")
		}
		got := j.Generations[first.Name].UpdateBinding
		if got == nil || *got != binding {
			t.Fatal("supersession dropped or changed the update binding")
		}
	})

	t.Run("binding_through_retirement", func(t *testing.T) {
		// Supersede A, seed A with an update binding, retire A; the binding
		// must survive the retirement transition (handoffTransition keeps
		// every member but the state).
		root, first, _ := handoffSupersededFixture(t)
		binding := seedUpdateBinding(t, root, first.Name)
		if err := fixtureRetire(t.Context(), root, first.Name, noGenerationProcess); err != nil {
			t.Fatalf("retirement refused: %s", reasonOf(err))
		}
		j, err := loadHandoff(root)
		if err != nil {
			t.Fatalf("retired journal read failed: %s", reasonOf(err))
		}
		got := j.Generations[first.Name].UpdateBinding
		if got == nil || *got != binding {
			t.Fatal("retirement dropped or changed the update binding")
		}
	})

	t.Run("own_revision_equals_journal_after_new_activation", func(t *testing.T) {
		// After Activate on a staged row, the row's own revision equals the
		// journal's revision right after the completion save (D.5, D.10).
		f, g := preservationFixture(t)
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("activated journal read failed: %s", reasonOf(err))
		}
		if j.Generations[g.Name].Revision != j.Revision {
			t.Fatalf("row revision %d differs from journal revision %d after completion", j.Generations[g.Name].Revision, j.Revision)
		}
	})

	t.Run("own_revision_equals_journal_after_reconcile_completion", func(t *testing.T) {
		// Record an activating intent and let InspectHandoff settle it; the
		// row's own revision must equal the journal's revision right after
		// the reconcile save (not followed by a refresh).
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		funnelRecordActivatingIntent(t, f.root, g.Name)
		if _, err := InspectHandoff(t.Context(), f.root); err != nil {
			t.Fatalf("inspect refused: %s", reasonOf(err))
		}
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("settled journal read failed: %s", reasonOf(err))
		}
		if j.Generations[g.Name].State != "activated" {
			t.Fatalf("reconcile did not settle (state=%s)", j.Generations[g.Name].State)
		}
		if j.Generations[g.Name].Revision != j.Revision {
			t.Fatalf("row revision %d differs from journal revision %d after reconcile completion", j.Generations[g.Name].Revision, j.Revision)
		}
	})

	t.Run("completion_journal_round_trips_through_bridge", func(t *testing.T) {
		// Drive Activate on a staged generation with a Clock whose Now is a
		// LOCAL time that carries a monotonic reading. The returned receipt
		// must equal the row's Receipt loaded back from the journal file
		// under reflect.DeepEqual, and the loaded journal must round-trip
		// through the bridge (M563.2(c)). The receipt equality holds only
		// because checkActivation (activation.go:100) strips the monotonic
		// reading and the location through .UTC() before encode; without
		// that, the returned receipt would carry a monotonic reading that
		// JSON drops, and reflect.DeepEqual would fail.
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		clock := Clock{Now: time.Now(), Trusted: true}
		_, returned, err := Activate(t.Context(), f.root, g.Name, clock)
		if err != nil {
			t.Fatalf("activation refused: %s", reasonOf(err))
		}
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("activated journal read failed: %s", reasonOf(err))
		}
		row := j.Generations[g.Name]
		if row.Receipt == nil {
			t.Fatal("activated row has no receipt")
		}
		if !reflect.DeepEqual(returned, *row.Receipt) {
			t.Fatalf("returned receipt differs from journal receipt: returned=%+v journal=%+v", returned, *row.Receipt)
		}
		data, err := encodeHandoffJournal(j)
		if err != nil {
			t.Fatalf("encode refused: %s", reasonOf(err))
		}
		got, err := decodeHandoffJournal(data)
		if err != nil {
			t.Fatalf("decode refused: %s", reasonOf(err))
		}
		if !reflect.DeepEqual(got, j) {
			t.Fatal("journal loaded from disk does not round-trip through the bridge")
		}
	})

	t.Run("retired_name_refused_with_tree_gone", func(t *testing.T) {
		// A retired generation's name is refused at staging even after the
		// generation's tree has been cleaned up (M563.1(d), R2 §10(e)).
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		// Seed a retired row for g; because the codec requires an activated
		// row of higher own revision beside a receipt-bearing row, add a
		// sibling activated row through the funnel helper.
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("fixture journal read failed: %s", reasonOf(err))
		}
		funnelSetHandoffRow(&j, g.Name, "retired")
		j.Revision++
		funnelSetHandoffRow(&j, "stable-2-0000000000000002", "activated")
		if err := fixtureSaveHandoff(t, f.root, &j); err != nil {
			t.Fatalf("fixture retirement save failed: %s", reasonOf(err))
		}
		// The tree is gone before the next stage attempt.
		dir := filepath.Join(f.root, "payload", g.Name)
		if os.Chmod(dir, 0700) != nil || os.RemoveAll(dir) != nil {
			t.Fatalf("fixture generation tree removal failed")
		}
		if _, err := os.Lstat(dir); !os.IsNotExist(err) {
			t.Fatal("fixture generation tree still present")
		}
		if _, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root); err != ReasonGenerationExists {
			t.Fatalf("retired name not refused with tree gone: %s", reasonOf(err))
		}
	})
}

// reconcileRefusalFixture stages generation A, activates A, stages generation
// B, and seeds B into activating state with the given predecessor edit. The
// function returns the root and B's name. Where the edit would leave the row
// in a shape the codec refuses to encode, the caller uses the direct-call
// variant below.
func reconcileRefusalFixture(t *testing.T, mutate func(*HandoffJournal, string)) (string, string) {
	t.Helper()
	f := payloadInput(t)
	a, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatalf("first fixture stage failed: %s", reasonOf(err))
	}
	if _, _, err := Activate(t.Context(), f.root, a.Name, f.clock); err != nil {
		t.Fatalf("first fixture activation failed: %s", reasonOf(err))
	}
	next := payloadNext(t, f, 2)
	b, err := StageGeneration(t.Context(), next.v, next.state, next.set, next.components, next.archives, next.root)
	if err != nil {
		t.Fatalf("second fixture stage failed: %s", reasonOf(err))
	}
	j, err := loadHandoff(f.root)
	if err != nil {
		t.Fatalf("fixture journal read failed: %s", reasonOf(err))
	}
	// Move B to activating with the caller's chosen predecessor.
	funnelSetHandoffRow(&j, b.Name, "activating")
	mutate(&j, b.Name)
	if err := fixtureSaveHandoff(t, f.root, &j); err != nil {
		t.Fatalf("fixture refusal save failed: %s", reasonOf(err))
	}
	return f.root, b.Name
}

// requireJournalUnchanged fails fatally when the journal bytes differ from
// before. The whole file's bytes are compared; a byte-identical disk is
// D.7(a)/D.7(b)'s invariant.
func requireJournalUnchanged(t *testing.T, root string, before []byte) {
	t.Helper()
	after, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
	if err != nil {
		t.Fatalf("post-refusal journal read failed: %s", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("refusal mutated the journal on disk")
	}
}

func TestReconcileHandoffRefusals(t *testing.T) {
	t.Run("binding_on_pending_row_refused", func(t *testing.T) {
		// D.7(a): an activating row whose UpdateBinding is non-nil is
		// refused at reconcile with ReasonHandoffTransition and the
		// journal file is byte-identical before and after.
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		funnelRecordActivatingIntent(t, f.root, g.Name)
		binding := strings.Repeat("d", 64)
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("intent journal read failed: %s", reasonOf(err))
		}
		row := j.Generations[g.Name]
		row.UpdateBinding = &binding
		j.Generations[g.Name] = row
		if err := fixtureSaveHandoff(t, f.root, &j); err != nil {
			t.Fatalf("fixture binding save failed: %s", reasonOf(err))
		}
		before, err := os.ReadFile(filepath.Join(f.root, "payload", "handoff.json"))
		if err != nil {
			t.Fatalf("bound journal read failed: %s", err)
		}
		if _, err := InspectHandoff(t.Context(), f.root); err != ReasonHandoffTransition {
			t.Fatalf("binding on pending row not refused: %s", reasonOf(err))
		}
		requireJournalUnchanged(t, f.root, before)
	})

	t.Run("empty_pair_with_activated_row_refused", func(t *testing.T) {
		// D.7(b): the empty pair matches only a journal without an
		// activated row. With A activated, B's empty-pair claim refuses.
		root, _ := reconcileRefusalFixture(t, func(j *HandoffJournal, name string) {
			r := j.Generations[name]
			empty := HandoffPredecessor{}
			r.Predecessor = &empty
			j.Generations[name] = r
		})
		before, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
		if err != nil {
			t.Fatalf("empty-pair journal read failed: %s", err)
		}
		if _, err := InspectHandoff(t.Context(), root); err != ReasonHandoffTransition {
			t.Fatalf("empty pair with activated row not refused: %s", reasonOf(err))
		}
		requireJournalUnchanged(t, root, before)
	})

	t.Run("non_empty_wrong_name_refused", func(t *testing.T) {
		// D.7(b): a non-empty pair naming a generation that is not the
		// activated one is refused.
		root, _ := reconcileRefusalFixture(t, func(j *HandoffJournal, name string) {
			r := j.Generations[name]
			r.Predecessor = &HandoffPredecessor{Generation: "stable-9-9999999999999999", Revision: 1}
			j.Generations[name] = r
		})
		before, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
		if err != nil {
			t.Fatalf("wrong-name journal read failed: %s", err)
		}
		if _, err := InspectHandoff(t.Context(), root); err != ReasonHandoffTransition {
			t.Fatalf("wrong name not refused: %s", reasonOf(err))
		}
		requireJournalUnchanged(t, root, before)
	})

	t.Run("non_empty_wrong_revision_refused", func(t *testing.T) {
		// D.7(b): a non-empty pair with the activated row's name but a
		// different own revision is refused. The activated row's own
		// revision after one stage+activate is 3; the claim's revision
		// must be below the journal's and not equal to the activated
		// row's.
		root, _ := reconcileRefusalFixture(t, func(j *HandoffJournal, name string) {
			var activeName string
			var activeRevision uint64
			for other, record := range j.Generations {
				if record.State == "activated" {
					activeName = other
					activeRevision = record.Revision
					break
				}
			}
			if activeRevision < 2 {
				t.Fatalf("fixture needs activated revision above 1, got %d", activeRevision)
			}
			r := j.Generations[name]
			r.Predecessor = &HandoffPredecessor{Generation: activeName, Revision: activeRevision - 1}
			j.Generations[name] = r
		})
		before, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
		if err != nil {
			t.Fatalf("wrong-revision journal read failed: %s", err)
		}
		if _, err := InspectHandoff(t.Context(), root); err != ReasonHandoffTransition {
			t.Fatalf("wrong revision not refused: %s", reasonOf(err))
		}
		requireJournalUnchanged(t, root, before)
	})

	t.Run("nil_claim_refused", func(t *testing.T) {
		// D.7(b): a nil predecessor on an activating row refuses with
		// ReasonHandoffTransition. The codec refuses to encode or decode
		// this shape, so the journal is built in memory and reconcile
		// is called directly. The journal file on disk stays untouched.
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		anchor := HandoffAnchor{Document: strings.Repeat("a", 64), Installed: strings.Repeat("b", 64)}
		before, err := os.ReadFile(filepath.Join(f.root, "payload", "handoff.json"))
		if err != nil {
			t.Fatalf("pre-nil journal read failed: %s", err)
		}
		var observed error
		runErr := withWriterSession(t.Context(), f.root, func(s *writerSession) error {
			j := HandoffJournal{Version: 2, Revision: 2, Generations: map[string]HandoffRecord{
				g.Name: {
					State:         "activating",
					Predecessor:   nil,
					StagingAnchor: anchor,
				},
			}}
			observed = reconcileHandoff(t.Context(), s, &j, f.clock)
			return nil
		})
		if runErr != nil {
			t.Fatalf("writer session for nil-claim refusal failed: %s", reasonOf(runErr))
		}
		if observed != ReasonHandoffTransition {
			t.Fatalf("nil claim not refused: %s", reasonOf(observed))
		}
		requireJournalUnchanged(t, f.root, before)
	})

	t.Run("interrupted_first_activation_settles", func(t *testing.T) {
		// Positive case: on a journal with no activated row, an activating
		// intent with the empty pair claim is settled by reconcile. The
		// row becomes activated when the check passes.
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		funnelRecordActivatingIntent(t, f.root, g.Name)
		j, err := InspectHandoff(t.Context(), f.root)
		if err != nil {
			t.Fatalf("inspect refused: %s", reasonOf(err))
		}
		if j.Generations[g.Name].State != "activated" || j.Generations[g.Name].Receipt == nil {
			t.Fatalf("interrupted first activation did not settle (state=%s)", j.Generations[g.Name].State)
		}
	})
}

// TestHandoffBridgeDecodedMapNonNil pins M563.2(d): a decoded journal's
// Generations map is never nil. Callers test the error or the map's length.
func TestHandoffBridgeDecodedMapNonNil(t *testing.T) {
	// The empty journal has zero rows but still decodes to a non-nil map.
	data, err := encodeHandoffJournal(HandoffJournal{Version: 2, Generations: map[string]HandoffRecord{}})
	if err != nil {
		t.Fatalf("empty journal encode refused: %s", reasonOf(err))
	}
	got, err := decodeHandoffJournal(data)
	if err != nil {
		t.Fatalf("empty journal decode refused: %s", reasonOf(err))
	}
	if got.Generations == nil {
		t.Fatal("decoded journal map is nil for the empty journal")
	}
}

// TestHandoffWriterBytesTemporaryPrefixByName pins M563.2(a): the session's
// exact-bytes writer picks its temporary-file prefix by the record name.
// handoff.json gets .handoff-tmp-; trust-state.json gets .trust-state-.
func TestHandoffWriterBytesTemporaryPrefixByName(t *testing.T) {
	for _, row := range []struct {
		dirName    string
		recordName string
		prefix     string
	}{
		{"payload", "handoff.json", ".handoff-tmp-"},
		{"trust", "trust-state.json", ".trust-state-"},
	} {
		t.Run(row.recordName, func(t *testing.T) {
			root, _, _ := payloadFixture(t)
			dir := filepath.Join(root, row.dirName)
			var seen string
			other := ".trust-state-"
			if row.prefix == ".trust-state-" {
				other = ".handoff-tmp-"
			}
			record := func(string) {
				if seen != "" {
					return
				}
				entries, err := os.ReadDir(dir)
				if err != nil {
					return
				}
				for _, e := range entries {
					name := e.Name()
					if strings.HasPrefix(name, row.prefix) || strings.HasPrefix(name, other) {
						seen = name
						return
					}
				}
			}
			err := withWriterSession(t.Context(), root, func(s *writerSession) error {
				s.observe = record
				return s.writeRecordBytes(context.Background(), dir, row.recordName, []byte("{}"))
			})
			if err != nil {
				t.Fatalf("session write refused: %s", reasonOf(err))
			}
			if !strings.HasPrefix(seen, row.prefix) {
				t.Fatalf("temporary file %q does not start with %s", seen, row.prefix)
			}
		})
	}
}

// TestSaveHandoffRevisionBackstop pins R2 §11: saveHandoff refuses a journal
// whose Revision is already 2^64-1 (the pre-increment backstop) and leaves the
// file on disk byte-identical.
func TestSaveHandoffRevisionBackstop(t *testing.T) {
	root, _, _ := payloadFixture(t)
	before, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
	if err != nil {
		t.Fatalf("pre-backstop journal read failed: %s", err)
	}
	j := HandoffJournal{Version: 2, Revision: ^uint64(0), Generations: map[string]HandoffRecord{}}
	if err := fixtureSaveHandoff(t, root, &j); err != ReasonStateInvalid {
		t.Fatalf("revision 2^64-1 save not refused: %s", reasonOf(err))
	}
	requireJournalUnchanged(t, root, before)
}

// writeJournalRevision overwrites the installation's handoff.json with the
// given journal encoded as version 2 bytes. The function sets Version to 2
// before encoding so a caller cannot write anything else by accident.
func writeJournalRevision(t *testing.T, root string, j HandoffJournal) {
	t.Helper()
	j.Version = 2
	data, err := encodeHandoffJournal(j)
	if err != nil {
		t.Fatalf("headroom encode refused: %s", reasonOf(err))
	}
	if err := os.WriteFile(filepath.Join(root, "payload", "handoff.json"), data, 0600); err != nil {
		t.Fatalf("headroom journal write failed: %s", err)
	}
}

// TestActivateRevisionHeadroom pins R2 §11: Activate refuses on a journal at
// revision 2^64-2 (headroom violated) and succeeds on a journal at 2^64-3.
// Both bytes are written directly because no fixture can reach those heights
// through 2^64 saves.
func TestActivateRevisionHeadroom(t *testing.T) {
	refused := func(t *testing.T, root, name string, revision uint64) {
		t.Helper()
		j, err := loadHandoff(root)
		if err != nil {
			t.Fatalf("pre-headroom journal read failed: %s", reasonOf(err))
		}
		j.Revision = revision
		writeJournalRevision(t, root, j)
		before, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
		if err != nil {
			t.Fatalf("headroom journal read failed: %s", err)
		}
		clock := Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
		if _, _, err := Activate(t.Context(), root, name, clock); err != ReasonStateInvalid {
			t.Fatalf("activate at 2^64-2 not refused: %s", reasonOf(err))
		}
		requireJournalUnchanged(t, root, before)
	}
	t.Run("revision_2_pow_64_minus_2_refused", func(t *testing.T) {
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		refused(t, f.root, g.Name, ^uint64(0)-1)
	})
	t.Run("revision_2_pow_64_minus_3_succeeds", func(t *testing.T) {
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatalf("fixture stage failed: %s", reasonOf(err))
		}
		j, err := loadHandoff(f.root)
		if err != nil {
			t.Fatalf("pre-headroom journal read failed: %s", reasonOf(err))
		}
		j.Revision = ^uint64(0) - 2
		writeJournalRevision(t, f.root, j)
		clock := Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
		if _, _, err := Activate(t.Context(), f.root, g.Name, clock); err != nil {
			t.Fatalf("activate at 2^64-3 refused: %s", reasonOf(err))
		}
		j, err = loadHandoff(f.root)
		if err != nil {
			t.Fatalf("post-activation journal read failed: %s", reasonOf(err))
		}
		if j.Revision != ^uint64(0) {
			t.Fatalf("post-activation journal revision %x, want 2^64-1", j.Revision)
		}
	})
}

// Keep a trivial reference to encoding/json so the file compiles without the
// extra imports becoming unused if the future removes one of the raw-bytes
// steps.
var _ = json.Marshal
