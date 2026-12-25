//go:build linux || darwin

// The settlement of a pending activation has two outcomes: the check passes and
// the activation completes, or the row stays pending and the caller ends with
// the reason that names the way out (ruling M567 C). These rows pin both through
// each of the four callers, what a staging does in which order, and that each
// way out leads somewhere (ruling M567 E, as amended by M569). A row with an
// update binding or a claim that does not match is in handoff_rows_unix_test.go
// and handoff_preservation_test.go.

package trust

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

// newPendingFirst returns the interrupted first activation of an installation:
// nothing is activated, so there is nothing to fall back to.
func newPendingFirst(t *testing.T) writerOperation {
	t.Helper()
	return newWriterOperation(t, "reconcile")
}

// settlementSnapshot is installationSnapshot without the identity of the trust
// state's file. A check that gets as far as accepting the pending generation
// saves that state again with the same contents, also when it refuses later.
func settlementSnapshot(t *testing.T, root string) map[string]installationEntry {
	t.Helper()
	tree := installationSnapshot(t, root)
	name := filepath.Join("trust", "trust-state.json")
	entry := tree[name]
	entry.inode = 0
	tree[name] = entry
	return tree
}

// stagingInput returns what a staging of the given release needs. The
// generation is staged in an installation of its own, so f's installation has no
// part of it yet.
func stagingInput(t *testing.T, f payloadFixtureInput, sequence uint64) (payloadFixtureInput, Generation) {
	t.Helper()
	n := payloadNext(t, f, sequence)
	g, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, payloadInput(t).root)
	requireInstallationPublishFixture(t, err)
	return n, g
}

func stageNext(t *testing.T, n payloadFixtureInput) error {
	t.Helper()
	_, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
	return err
}

func breakHost(t *testing.T, root string, g Generation) {
	t.Helper()
	host := filepath.Join(root, "payload", g.Name, filepath.FromSlash(g.Host))
	requireInstallationPublishFixture(t, os.WriteFile(host, []byte("evil"), 0755))
}

// C.2, C.3, M227.6: whatever the check answers, each caller returns the reason
// that names the way out and leaves the journal, the trust state and everything
// else as they were, so the next caller meets the same pending row. For a first
// activation the reason is always the same one.
func TestSettlementKeepsPendingActivation(t *testing.T) {
	for _, first := range []bool{false, true} {
		for _, row := range settlementCauses() {
			kind, want, fixture := "pair", row.want, newPendingPair
			if first {
				kind, want, fixture = "first", ReasonActivationPendingReinstall, newPendingFirst
			}
			t.Run(kind+"/"+string(row.cause), func(t *testing.T) {
				op := fixture(t)
				root, pending := op.input.root, op.generation.Name
				other := pending // The row that a caller asks for instead.
				for name, record := range claimJournal(t, root).Generations {
					if record.State == "activated" {
						other = name
					}
				}
				if first == (other != pending) {
					t.Fatal("fixture has the wrong activated row")
				}
				_, next := stagingInput(t, op.input, 3)
				clock, _ := failActivationCheck(t, op, row.cause)
				before, journal := settlementSnapshot(t, root), claimJournal(t, root)
				// An ownership check of the caller's own answers before the
				// settlement does.
				owned := want
				if row.cause == ReasonOwnershipOverlap {
					owned = ReasonOwnershipOverlap
				}
				activation := func(name string) error {
					p, r, err := Activate(t.Context(), root, name, clock)
					if !reflect.DeepEqual(p, ServicePayload{}) || !reflect.DeepEqual(r, ActivationReceipt{}) {
						t.Error("refused activation handed off a payload")
					}
					return err
				}
				for _, caller := range []struct {
					name  string
					clock bool // Whether the caller checks with the given clock, not the host's.
					want  Reason
					call  func() error
				}{
					{"activate_pending", true, want, func() error { return activation(pending) }},
					{"activate_other", true, want, func() error { return activation(other) }},
					{"inspect", false, want, func() error {
						j, err := InspectHandoff(t.Context(), root)
						if !reflect.DeepEqual(j, journal) {
							t.Error("inspection returned another journal beside its reason")
						}
						return err
					}},
					{"retire", false, owned, func() error { return Retire(t.Context(), root, other) }},
					{"stage", true, owned, func() error {
						return withWriterSession(t.Context(), root, func(s *writerSession) error {
							return stageAcceptedGeneration(t.Context(), s, next, op.input.archives, clock, DefaultPayloadBudget)
						})
					}},
				} {
					if clock != op.input.clock && !caller.clock {
						continue
					}
					if err := caller.call(); err != caller.want {
						t.Fatalf("%s returned %s, want %s", caller.name, reasonOf(err), caller.want)
					}
					if !reflect.DeepEqual(settlementSnapshot(t, root), before) {
						t.Fatalf("%s changed the installation", caller.name)
					}
				}
			})
		}
	}
}

// C.2: an installation that is moved away or replaced during the settlement is
// reported as lost, whatever the check then meets. A way out would be aimed at
// the installation that has taken its place.
func TestSettlementReportsLostInstallation(t *testing.T) {
	for _, row := range []struct {
		name    string
		fixture func(*testing.T) writerOperation
	}{{"pair", newPendingPair}, {"first", newPendingFirst}} {
		for _, loss := range []string{"moved", "replaced"} {
			for _, step := range []string{"before check", "published trust-state.json"} {
				t.Run(row.name+"/"+loss+"/"+step, func(t *testing.T) {
					op := row.fixture(t)
					root := op.input.root
					trees := map[string]map[string]installationEntry{}
					lose := func(current string) {
						if current != step {
							return
						}
						old := moveWriterTree(t, root)
						trees[old] = installationSnapshot(t, old)
						if loss == "replaced" {
							createTestInstallation(t, root)
							trees[root] = installationSnapshot(t, root)
						}
					}
					// The session's own close refuses too, so the answer is read here.
					_ = withWriterSession(t.Context(), root, func(s *writerSession) error {
						j, err := loadHandoff(root)
						requireInstallationPublishFixture(t, err)
						s.observe = lose
						lose("before check")
						if err := reconcileHandoff(t.Context(), s, &j, op.input.clock); err != ReasonInstallationInvalid {
							t.Errorf("settlement in a lost installation returned %s", reasonOf(err))
						}
						return nil
					})
					if len(trees) == 0 {
						t.Fatal("the installation was not lost")
					}
					for tree, before := range trees {
						requireUnchangedInstallation(t, tree, before)
					}
				})
			}
		}
	}
}

// C.2, C.4: a pending activation that passes its check completes through each of
// the four callers, also a first one. The caller then does its own work.
func TestSettlementCompletesPendingActivation(t *testing.T) {
	for _, first := range []bool{false, true} {
		kind, fixture := "pair", newPendingPair
		if first {
			kind, fixture = "first", newPendingFirst
		}
		for _, caller := range []string{"activate", "inspect", "retire", "stage"} {
			t.Run(kind+"/"+caller, func(t *testing.T) {
				op := fixture(t)
				root, pending := op.input.root, op.generation.Name
				before := claimJournal(t, root)
				replaced := before.Generations[pending].Predecessor.Generation
				var err, want error
				// What the caller leaves of the row that the activation replaced,
				// and how many rows there are.
				state, rows := "superseded", len(before.Generations)
				switch caller {
				case "activate":
					_, _, err = Activate(t.Context(), root, pending, op.input.clock)
				case "inspect":
					_, err = InspectHandoff(t.Context(), root)
				case "retire":
					// A first activation replaces nothing, so its own row is asked
					// for, which is in use once it has settled.
					name := replaced
					state = "retired"
					if first {
						name, want = pending, ReasonGenerationReferenced
					}
					err = fixtureRetire(t.Context(), root, name, noGenerationProcess)
				case "stage":
					err = stageNext(t, payloadNext(t, op.input, 3))
					rows++
				}
				if err != want {
					t.Fatalf("%s returned %s", caller, reasonOf(err))
				}
				after := claimJournal(t, root)
				row, was := after.Generations[pending], before.Generations[pending]
				if row.State != "activated" || row.Receipt == nil || row.Revision != before.Revision+1 {
					t.Fatalf("%s left the pending row %s at revision %d", caller, row.State, row.Revision)
				}
				if *row.Predecessor != *was.Predecessor || row.StagingAnchor != was.StagingAnchor {
					t.Fatal("completion changed the claim or the anchor")
				}
				if !first && after.Generations[replaced].State != state {
					t.Fatalf("%s left the replaced row %s", caller, after.Generations[replaced].State)
				}
				if len(after.Generations) != rows {
					t.Fatalf("%s left %d rows, want %d", caller, len(after.Generations), rows)
				}
			})
		}
	}
}

// C.6: ownership check, settlement, trust write, then the rest.
func TestSettlementBeforeStaging(t *testing.T) {
	// stage runs the staging of release 3 and returns its steps and its answer.
	stage := func(t *testing.T, op writerOperation, edit func(next *Generation)) ([]string, error) {
		t.Helper()
		_, next := stagingInput(t, op.input, 3)
		edit(&next)
		var steps []string
		err := withWriterSession(t.Context(), op.input.root, func(s *writerSession) error {
			s.observe = func(step string) { steps = append(steps, step) }
			return stageAcceptedGeneration(t.Context(), s, next, op.input.archives, op.input.clock, DefaultPayloadBudget)
		})
		return steps, err
	}
	// The pending release 2 is judged against the state as it was. After the
	// trust write for release 3 its check would answer that it is a replay.
	t.Run("order", func(t *testing.T) {
		op := newPendingPair(t)
		steps, err := stage(t, op, func(*Generation) {})
		if err != nil {
			t.Fatalf("staging beside an activation that completes: %s", reasonOf(err))
		}
		if want := slices.Concat(expectedWriterSteps("reconcile"), expectedWriterSteps("stage")); !slices.Equal(steps, want) {
			t.Fatalf("staging wrote in another order: %v, want %v", steps, want)
		}
		if state := claimJournal(t, op.input.root).Generations[op.generation.Name].State; state != "activated" {
			t.Fatalf("staging left the pending activation %s", state)
		}
		// The premise: with the state that the staging leaves, the check refuses.
		err = withWriterSession(t.Context(), op.input.root, func(s *writerSession) error {
			_, _, err := checkActivation(t.Context(), s, op.generation.Name, op.input.clock, false)
			return err
		})
		if err != ReasonReplay {
			t.Fatalf("release 2 after the trust of release 3: %s", reasonOf(err))
		}
	})
	// A check that stops before it accepts writes nothing, and then neither does
	// the staging.
	t.Run("refused_writes_nothing", func(t *testing.T) {
		op := newPendingPair(t)
		_, _ = failActivationCheck(t, op, ReasonStateIO)
		before := installationSnapshot(t, op.input.root)
		steps, err := stage(t, op, func(*Generation) {})
		if err != ReasonActivationPendingRetry || len(steps) != 0 {
			t.Fatalf("staging beside a pending activation: %s after %v", reasonOf(err), steps)
		}
		requireUnchangedInstallation(t, op.input.root, before)
	})
	// The completion is durable before the staging's own trust write, and stays
	// when that write or a later check of the staging refuses.
	for _, row := range []struct {
		name  string
		edit  func(next, pending *Generation)
		steps []string // After those of the completion.
		want  Reason
	}{
		{"trust_write", func(next, _ *Generation) { next.Trust.DelegationDigest = digestBytes([]byte("another")) }, nil, ReasonSequence},
		{"name_check", func(next, pending *Generation) { *next = *pending }, recordSteps("trust-state.json"), ReasonGenerationExists},
	} {
		t.Run("completion_survives_refused_"+row.name, func(t *testing.T) {
			op := newPendingPair(t)
			steps, err := stage(t, op, func(next *Generation) { row.edit(next, &op.generation) })
			if err != row.want || !slices.Equal(steps, slices.Concat(expectedWriterSteps("reconcile"), row.steps)) {
				t.Fatalf("staging returned %s after %v", reasonOf(err), steps)
			}
			j := claimJournal(t, op.input.root)
			if len(j.Generations) != 2 || j.Generations[op.generation.Name].State != "activated" {
				t.Fatalf("refused staging left the settled activation %s", j.Generations[op.generation.Name].State)
			}
		})
	}
}

// E: each answer of a settlement leads out of the pending activation.
func TestSettlementWaysOut(t *testing.T) {
	// discard gives up B as a user would: with the pair that B's row names.
	discard := func(t *testing.T, root, name string) {
		t.Helper()
		if err := DiscardPendingActivation(t.Context(), root, name, *claimJournal(t, root).Generations[name].Predecessor); err != nil {
			t.Fatalf("discard: %s", reasonOf(err))
		}
	}
	// serves fails unless A is the activated generation and its start is
	// admitted.
	serves := func(t *testing.T, root string, a Generation) {
		t.Helper()
		if name, err := ReadActivatedGeneration(t.Context(), root); err != nil || name != a.Name {
			t.Fatalf("activated generation after a discard: %s (%s)", name, reasonOf(err))
		}
		start := hostStartFixtureFor(root, a)
		got, err := observeHostStart(t.Context(), root, a.Name, start.host)
		assertHostStartAccepted(t, start, got, err)
	}
	// An error that can pass: the same command later is a row of
	// TestInstallationWriterRecovery for each such error. This is the discard.
	t.Run("retry_or_discard", func(t *testing.T) {
		f, a, b, _ := discardFixture(t)
		clock, _ := failActivationCheck(t, writerOperation{f, b, "reconcile"}, ReasonExpired)
		if _, _, err := Activate(t.Context(), f.root, b.Name, clock); err != ReasonActivationPendingRetry {
			t.Fatalf("activation that expired: %s", reasonOf(err))
		}
		discard(t, f.root, b.Name)
		serves(t, f.root, a)
	})
	// An error that stays: the discard, after which the earlier generation runs
	// and an update can be staged and activated. Every directory still has a
	// readable record, which that staging asks for (M569). With ReasonReplay the
	// update is the release whose trust an earlier build already saved.
	for _, cause := range []Reason{ExtractEntryDigest, ReasonReplay} {
		t.Run("discard/"+string(cause), func(t *testing.T) {
			f, a, b, _ := discardFixture(t)
			_, _ = failActivationCheck(t, writerOperation{f, b, "reconcile"}, cause)
			n := payloadNext(t, f, 3)
			if err := stageNext(t, n); err != ReasonActivationPendingDiscard {
				t.Fatalf("staging beside a pending generation that cannot pass: %s", reasonOf(err))
			}
			discard(t, f.root, b.Name)
			serves(t, f.root, a)
			g, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
			if err != nil {
				t.Fatalf("staging after a discard: %s", reasonOf(err))
			}
			if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
				t.Fatalf("activation after a discard: %s", reasonOf(err))
			}
		})
	}
	// The known limit (M569.1): the discard keeps the directory, so a staging
	// still meets a record that nobody can read. The earlier generation runs.
	t.Run("discard_of_unreadable_record", func(t *testing.T) {
		f, a, b, _ := discardFixture(t)
		_, _ = failActivationCheck(t, writerOperation{f, b, "reconcile"}, ReasonStateInvalid)
		if _, err := InspectHandoff(t.Context(), f.root); err != ReasonActivationPendingDiscard {
			t.Fatalf("settlement of an unreadable generation: %s", reasonOf(err))
		}
		discard(t, f.root, b.Name)
		serves(t, f.root, a)
		if err := stageNext(t, payloadNext(t, f, 3)); err != ReasonStateInvalid {
			t.Fatalf("staging beside an unreadable record: %s", reasonOf(err))
		}
	})
	// C.3: a pending activation that does not settle also stops the retirement of
	// a generation that it has nothing to do with, until it is discarded.
	t.Run("retirement_of_unrelated_generation", func(t *testing.T) {
		f, a, b, _ := discardFixture(t)
		_, err := InspectHandoff(t.Context(), f.root) // B completes, A is superseded.
		requireInstallationPublishFixture(t, err)
		c := discardPendNext(t, f)
		breakHost(t, f.root, c)
		before := settlementSnapshot(t, f.root)
		if err := fixtureRetire(t.Context(), f.root, a.Name, noGenerationProcess); err != ReasonActivationPendingDiscard {
			t.Fatalf("retirement beside a damaged pending generation: %s", reasonOf(err))
		}
		if !reflect.DeepEqual(settlementSnapshot(t, f.root), before) {
			t.Fatal("refused retirement changed the installation")
		}
		discard(t, f.root, c.Name)
		if err := fixtureRetire(t.Context(), f.root, a.Name, noGenerationProcess); err != nil {
			t.Fatalf("retirement after a discard: %s", reasonOf(err))
		}
		serves(t, f.root, b)
	})
	// Nothing to fall back to: removal, which asks neither the admission nor the
	// settlement, and then an installation at the same place.
	t.Run("reinstall", func(t *testing.T) {
		op := newPendingFirst(t)
		f, g := op.input, op.generation
		breakHost(t, f.root, g)
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != ReasonActivationPendingReinstall {
			t.Fatalf("damaged first activation: %s", reasonOf(err))
		}
		if err := DiscardPendingActivation(t.Context(), f.root, g.Name, HandoffPredecessor{}); err != ReasonActivationPendingReinstall {
			t.Fatalf("discard of a first activation: %s", reasonOf(err))
		}
		r := openTestRemoval(t, f.root)
		requireInstallationPublishFixture(t, r.Check())
		requireInstallationPublishFixture(t, r.Lock(t.Context()))
		if err := r.Delete(); err != nil {
			t.Fatalf("removal of a pending first activation: %s", reasonOf(err))
		}
		if _, err := os.Lstat(f.root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("removal left the root")
		}
		createTestInstallation(t, f.root)
		if err := stageNext(t, f); err != nil {
			t.Fatalf("staging after a removal: %s", reasonOf(err))
		}
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
			t.Fatalf("activation after a removal: %s", reasonOf(err))
		}
		serves(t, f.root, g)
	})
	// C.7: a build before this one could leave a first activation faulted, with no
	// activated row beside it. Nothing writes such a journal now, and it is still
	// one to go on from.
	t.Run("journal_with_faulted_first_activation", func(t *testing.T) {
		op := newPendingFirst(t)
		f, g := op.input, op.generation
		editHandoffRow(t, f.root, g.Name, func(r *HandoffRecord) { r.State = "faulted" })
		before := installationSnapshot(t, f.root)
		if _, err := InspectHandoff(t.Context(), f.root); err != nil {
			t.Fatalf("inspection of a faulted first activation: %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, f.root, before)
		n := payloadNext(t, f, 2)
		b, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
		if err != nil {
			t.Fatalf("staging beside a faulted first activation: %s", reasonOf(err))
		}
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != nil {
			t.Fatalf("activation beside a faulted first activation: %s", reasonOf(err))
		}
		serves(t, f.root, b)
	})
	// C.2: beside such a row the next first activation has nothing to fall back to
	// either, so the way out is the same as when its row is alone.
	t.Run("first_activation_beside_faulted_one", func(t *testing.T) {
		op := newPendingFirst(t)
		f := op.input
		editHandoffRow(t, f.root, op.generation.Name, func(r *HandoffRecord) { r.State = "faulted" })
		b := discardPendNext(t, f)
		clock, _ := failActivationCheck(t, writerOperation{f, b, "reconcile"}, ReasonExpired)
		if _, _, err := Activate(t.Context(), f.root, b.Name, clock); err != ReasonActivationPendingReinstall {
			t.Fatalf("first activation beside a faulted one: %s", reasonOf(err))
		}
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != nil {
			t.Fatalf("the same activation once its check passes: %s", reasonOf(err))
		}
		serves(t, f.root, b)
	})
}
