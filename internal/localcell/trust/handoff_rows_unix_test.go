//go:build linux || darwin

// The version 2 codec refuses a row that lacks a member, but it accepts any
// value of the right form. These rows therefore assert the values themselves:
// what the production writers record in a row, what a later step leaves alone,
// and that a refused settlement writes nothing in the whole installation
// (ruling M560 D.2 and D.4 to D.8).

package trust

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// claimJournal reads the journal from disk.
func claimJournal(t *testing.T, root string) HandoffJournal {
	t.Helper()
	j, err := loadHandoff(root)
	if err != nil {
		t.Fatalf("load: %s", reasonOf(err))
	}
	return j
}

// claimFixture returns the input of A, then A (activated) and B (staged). An
// activation of B therefore records a claim that is not the empty pair.
func claimFixture(t *testing.T) (payloadFixtureInput, Generation, Generation) {
	t.Helper()
	f := payloadInput(t)
	a, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
	if err != nil {
		t.Fatal("stage a")
	}
	if _, _, err := Activate(t.Context(), f.root, a.Name, f.clock); err != nil {
		t.Fatal("activate a")
	}
	n := payloadNext(t, f, 2)
	b, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
	if err != nil {
		t.Fatal("stage b")
	}
	return f, a, b
}

func TestHandoffRowContents(t *testing.T) {
	// D.5: the claim is the name and own revision of the activated row.
	t.Run("claim_of_second_activation", func(t *testing.T) {
		f, a, b := claimFixture(t)
		want := HandoffPredecessor{Generation: a.Name, Revision: claimJournal(t, f.root).Generations[a.Name].Revision}
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != nil {
			t.Fatal("activate b")
		}
		if got := claimJournal(t, f.root).Generations[b.Name].Predecessor; got == nil || *got != want {
			t.Fatalf("second activation recorded claim %+v, want %+v", got, want)
		}
	})
	// D.5, D.7(b): the production intent, left behind by an activation that
	// stops after its first save, carries the claim and settles later.
	t.Run("interrupted_second_activation_settles", func(t *testing.T) {
		f, a, b := claimFixture(t)
		want := HandoffPredecessor{Generation: a.Name, Revision: claimJournal(t, f.root).Generations[a.Name].Revision}
		host := filepath.Join(f.root, "payload", b.Name, filepath.FromSlash(b.Host))
		body, err := os.ReadFile(host)
		if err != nil {
			t.Fatal(err)
		}
		err = withWriterSession(t.Context(), f.root, func(s *writerSession) error {
			s.observe = func(step string) {
				if step == "published handoff.json" {
					_ = os.WriteFile(host, []byte("evil"), 0755)
				}
			}
			_, _, err := activate(t.Context(), s, b.Name, f.clock)
			return err
		})
		if err != ReasonPayloadIdentity || os.WriteFile(host, body, 0755) != nil {
			t.Fatalf("activation not interrupted after its intent: %s", reasonOf(err))
		}
		r := claimJournal(t, f.root).Generations[b.Name]
		if r.State != "activating" {
			t.Fatalf("no intent left: %s", r.State)
		}
		if r.Predecessor == nil || *r.Predecessor != want {
			t.Fatalf("intent recorded claim %+v, want %+v", r.Predecessor, want)
		}
		if _, err := InspectHandoff(t.Context(), f.root); err != nil {
			t.Fatalf("interrupted second activation does not settle: %s", reasonOf(err))
		}
		r = claimJournal(t, f.root).Generations[b.Name]
		if r.State != "activated" || r.Predecessor == nil || *r.Predecessor != want {
			t.Fatalf("settled row %s %+v", r.State, r.Predecessor)
		}
	})
	// D.4: the document digest and the commitment of its installed record.
	t.Run("anchor_content", func(t *testing.T) {
		f := payloadInput(t)
		g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatal("stage")
		}
		state, err := ReadInstallationTrust(f.root)
		if err != nil {
			t.Fatal("trust")
		}
		record, ok := state.Installed[digestBytes(g.Document)]
		if !ok {
			t.Fatal("no installed record")
		}
		want := HandoffAnchor{Document: digestBytes(g.Document), Installed: installedCommitment(record)}
		if claimJournal(t, f.root).Generations[g.Name].StagingAnchor != want {
			t.Fatal("staging anchor is not the document digest and the commitment of its installed record")
		}
	})
	t.Run("stage_without_installed_record", func(t *testing.T) {
		root, g, _ := payloadFixture(t)
		g.Name = "stable-9-9999999999999999"
		record := g.Trust.Installed[digestBytes(g.Document)]
		g.Document = append(append([]byte{}, g.Document...), ' ')
		g.Trust.Installed[digestBytes(g.Document)] = record // the generation's own copy does not count
		before, err := os.ReadFile(filepath.Join(root, "payload", "handoff.json"))
		if err != nil {
			t.Fatal(err)
		}
		if err := withWriterSession(t.Context(), root, func(s *writerSession) error { return stageHandoff(t.Context(), s, g) }); err != ReasonStateInvalid {
			t.Fatalf("staging without an installed record: %s", reasonOf(err))
		}
		requireJournalUnchanged(t, root, before)
	})
	// M567 C.2: a generation that no longer passes its check keeps its row as it
	// is. The caller learns that only a discard ends it.
	t.Run("damage_keeps_row", func(t *testing.T) {
		f, a, b := claimFixture(t)
		funnelRecordActivatingIntent(t, f.root, b.Name)
		before := claimJournal(t, f.root)
		if before.Generations[b.Name].Predecessor.Generation != a.Name {
			t.Fatal("fixture claim is empty")
		}
		if os.WriteFile(filepath.Join(f.root, "payload", b.Name, filepath.FromSlash(b.Host)), []byte("evil"), 0755) != nil {
			t.Fatal("tamper")
		}
		if _, err := InspectHandoff(t.Context(), f.root); err != ReasonActivationPendingDiscard {
			t.Fatalf("inspect: %s", reasonOf(err))
		}
		if !reflect.DeepEqual(claimJournal(t, f.root), before) {
			t.Fatal("a failed check changed the journal")
		}
	})
	// D.7(b): one member of an otherwise matching claim is wrong. The refusal
	// comes before the activation check, which would write the trust state.
	for _, row := range []struct {
		name string
		edit func(p *HandoffPredecessor)
	}{
		{"name_only", func(p *HandoffPredecessor) { p.Generation = "stable-9-9999999999999999" }},
		{"revision_above", func(p *HandoffPredecessor) { p.Revision++ }},
		{"revision_below", func(p *HandoffPredecessor) { p.Revision-- }},
	} {
		t.Run("refusal_"+row.name, func(t *testing.T) {
			f, _, b := claimFixture(t)
			funnelRecordActivatingIntent(t, f.root, b.Name)
			j := claimJournal(t, f.root)
			r := j.Generations[b.Name]
			p := *r.Predecessor
			row.edit(&p)
			r.Predecessor = &p
			j.Generations[b.Name] = r
			if err := fixtureSaveHandoff(t, f.root, &j); err != nil {
				t.Fatalf("save: %s", reasonOf(err))
			}
			before := installationSnapshot(t, f.root)
			var steps []string
			err := withWriterSession(t.Context(), f.root, func(s *writerSession) error {
				j, err := loadHandoff(s.root)
				if err != nil {
					return err
				}
				s.observe = func(step string) { steps = append(steps, step) }
				defer func() { s.observe = nil }()
				return reconcileHandoff(t.Context(), s, &j, f.clock)
			})
			if err != ReasonHandoffTransition {
				t.Fatalf("claim mismatch not refused: %s", reasonOf(err))
			}
			if len(steps) != 0 {
				t.Fatalf("refusal attempted writes: %s", strings.Join(steps, ", "))
			}
			requireUnchangedInstallation(t, f.root, before)
		})
	}
	// D.6: a later clock makes the new receipt differ from the old one.
	t.Run("refresh_replaces_only_receipt", func(t *testing.T) {
		f, _, b := claimFixture(t)
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != nil {
			t.Fatal("activate b")
		}
		before := claimJournal(t, f.root)
		clock := f.clock
		clock.Now = clock.Now.Add(time.Hour)
		_, receipt, err := Activate(t.Context(), f.root, b.Name, clock)
		if err != nil {
			t.Fatal("refresh")
		}
		after := claimJournal(t, f.root)
		if !receipt.ActivatedAt.Equal(clock.Now) {
			t.Fatal("refresh returned an old receipt")
		}
		want := before.Generations[b.Name]
		want.Receipt = &receipt
		if !reflect.DeepEqual(after.Generations[b.Name], want) {
			t.Fatal("refresh changed more or less than the receipt")
		}
		if after.Revision != before.Revision+1 {
			t.Fatal("refresh did not advance the journal's revision")
		}
	})
	// D.5, D.8: B's claim is not the empty pair, so a reset would show. A is
	// retired before C's activation, which happens an hour later than B's.
	t.Run("supersession_and_retirement_change_state_only", func(t *testing.T) {
		f, a, b := claimFixture(t)
		c := payloadNext(t, f, 3)
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != nil {
			t.Fatal("activate b")
		}
		if err := fixtureRetire(t.Context(), f.root, a.Name, noGenerationProcess); err != nil {
			t.Fatalf("retire a: %s", reasonOf(err))
		}
		retired := claimJournal(t, f.root).Generations[a.Name]
		want := claimJournal(t, f.root).Generations[b.Name] // non-empty claim
		g, err := StageGeneration(t.Context(), c.v, c.state, c.set, c.components, c.archives, c.root)
		if err != nil {
			t.Fatalf("stage c: %s", reasonOf(err))
		}
		later := f.clock
		later.Now = later.Now.Add(time.Hour)
		if _, _, err := Activate(t.Context(), f.root, g.Name, later); err != nil {
			t.Fatal("activate c")
		}
		if !reflect.DeepEqual(claimJournal(t, f.root).Generations[a.Name], retired) {
			t.Fatal("an activation changed a retired row")
		}
		want.State = "superseded"
		if !reflect.DeepEqual(claimJournal(t, f.root).Generations[b.Name], want) {
			t.Fatal("supersession changed more than the state")
		}
		if err := fixtureRetire(t.Context(), f.root, b.Name, noGenerationProcess); err != nil {
			t.Fatalf("retire: %s", reasonOf(err))
		}
		want.State = "retired"
		if !reflect.DeepEqual(claimJournal(t, f.root).Generations[b.Name], want) {
			t.Fatal("retirement changed more than the state")
		}
	})
	// D.2: every trust entry returns the loader's reason unchanged, and since
	// the admission (M567 B.3) before it writes anything.
	t.Run("version_1_every_entry", func(t *testing.T) {
		f, a, b := claimFixture(t)
		path := filepath.Join(f.root, "payload", "handoff.json")
		v1 := []byte(`{"version":1,"revision":3,"generations":{}}` + "\n")
		if os.WriteFile(path, v1, 0600) != nil {
			t.Fatal("write")
		}
		before := installationSnapshot(t, f.root)
		n := payloadNext(t, f, 3)
		for name, call := range map[string]func() error{
			"activate":  func() error { _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); return err },
			"discard":   func() error { return DiscardPendingActivation(t.Context(), f.root, b.Name, HandoffPredecessor{}) },
			"inspect":   func() error { _, err := InspectHandoff(t.Context(), f.root); return err },
			"retire":    func() error { return Retire(t.Context(), f.root, a.Name) },
			"republish": func() error { _, err := Republish(t.Context(), f.root, testInstallationID, allowRepublish); return err },
			"read":      func() error { _, err := ReadActivatedGeneration(t.Context(), f.root); return err },
			"receipt":   func() error { return WriteChannelReceipt(t.Context(), f.root, channelTestReceipt(f.root, "shell")) },
			"stage": func() error {
				_, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
				return err
			},
		} {
			if err := call(); err != ReasonInstallationOutdated {
				t.Errorf("%s on a version 1 journal: %v", name, err)
			}
		}
		requireUnchangedInstallation(t, f.root, before)
	})
}

func TestHandoffSettlementRows(t *testing.T) {
	// pend records the intent of the named row and gives it another claim.
	pend := func(t *testing.T, root, name string, claim HandoffPredecessor) {
		t.Helper()
		funnelRecordActivatingIntent(t, root, name)
		j := claimJournal(t, root)
		r := j.Generations[name]
		r.Predecessor = &claim
		j.Generations[name] = r
		if err := fixtureSaveHandoff(t, root, &j); err != nil {
			t.Fatalf("save: %s", reasonOf(err))
		}
	}
	refused := func(t *testing.T, root string) {
		t.Helper()
		before := installationSnapshot(t, root)
		if _, err := InspectHandoff(t.Context(), root); err != ReasonHandoffTransition {
			t.Fatalf("claim that does not name the activated row not refused: %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, root, before)
	}
	// D.7(b): the named row must be activated. A's row has exactly the own
	// revision that the claim states, but A is superseded.
	t.Run("refusal_superseded_row", func(t *testing.T) {
		f, a, b := claimFixture(t)
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != nil {
			t.Fatal("activate b")
		}
		n := payloadNext(t, f, 3)
		c, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
		if err != nil {
			t.Fatalf("stage c: %s", reasonOf(err))
		}
		pend(t, f.root, c.Name, HandoffPredecessor{Generation: a.Name, Revision: claimJournal(t, f.root).Generations[a.Name].Revision})
		refused(t, f.root)
	})
	// D.7(b): a pair needs an activated row. A is staged and was never activated.
	t.Run("refusal_no_activated_row", func(t *testing.T) {
		f := payloadInput(t)
		a, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
		if err != nil {
			t.Fatal("stage a")
		}
		n := payloadNext(t, f, 2)
		b, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
		if err != nil {
			t.Fatal("stage b")
		}
		pend(t, f.root, b.Name, HandoffPredecessor{Generation: a.Name, Revision: 1})
		refused(t, f.root)
	})
	// D.7(b): staging returns the settlement's refusal and adds no row. Since
	// M567 C.6 it settles before it saves the trust, so it writes nothing at all.
	t.Run("refusal_through_staging", func(t *testing.T) {
		f, a, b := claimFixture(t)
		pend(t, f.root, b.Name, HandoffPredecessor{Generation: a.Name, Revision: 1})
		n := payloadNext(t, f, 3)
		before := installationSnapshot(t, f.root)
		if _, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root); err != ReasonHandoffTransition {
			t.Fatalf("staging beside a refused settlement: %s", reasonOf(err))
		}
		requireUnchangedInstallation(t, f.root, before)
	})
	// D.7(b): activation and retirement return the refusal too, also when the
	// request names another row, which they would otherwise write. Neither
	// checks the pending generation first, because that check rewrites the
	// trust state.
	t.Run("refusal_through_activation_and_retirement", func(t *testing.T) {
		f, a, b := claimFixture(t)
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != nil {
			t.Fatal("activate b")
		}
		n := payloadNext(t, f, 3)
		c, err := StageGeneration(t.Context(), n.v, n.state, n.set, n.components, n.archives, n.root)
		if err != nil {
			t.Fatalf("stage c: %s", reasonOf(err))
		}
		// A is superseded, B is activated, and C claims B one revision too low.
		pend(t, f.root, c.Name, HandoffPredecessor{Generation: b.Name, Revision: claimJournal(t, f.root).Generations[b.Name].Revision - 1})
		before := installationSnapshot(t, f.root)
		for _, request := range []struct {
			name string
			call func() error
		}{
			{"activation of the pending row", func() error { _, _, err := Activate(t.Context(), f.root, c.Name, f.clock); return err }},
			{"activation of the activated row", func() error { _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); return err }},
			{"retirement of the superseded row", func() error { return fixtureRetire(t.Context(), f.root, a.Name, noGenerationProcess) }},
		} {
			if err := request.call(); err != ReasonHandoffTransition {
				t.Errorf("%s beside a refused settlement: %s", request.name, reasonOf(err))
			}
			requireUnchangedInstallation(t, f.root, before)
		}
	})
	// M567 C.2: an error that can pass keeps the claim, the anchor and every
	// other row. The caller learns that the same command can still complete it.
	t.Run("transient_error_keeps_rows", func(t *testing.T) {
		f, _, b := claimFixture(t)
		funnelRecordActivatingIntent(t, f.root, b.Name)
		want := claimJournal(t, f.root)
		err := withWriterSession(t.Context(), f.root, func(s *writerSession) error {
			j, err := loadHandoff(s.root)
			if err != nil {
				return err
			}
			return reconcileHandoff(t.Context(), s, &j, Clock{Now: f.clock.Now})
		})
		if err != ReasonActivationPendingRetry {
			t.Fatalf("settle: %s", reasonOf(err))
		}
		if !reflect.DeepEqual(claimJournal(t, f.root), want) {
			t.Fatal("a transient error changed the journal")
		}
	})
	// D.6: two saves, after which the own revision is one below the journal's.
	t.Run("own_pending_row_settles_then_refreshes", func(t *testing.T) {
		f, _, b := claimFixture(t)
		funnelRecordActivatingIntent(t, f.root, b.Name)
		before := claimJournal(t, f.root)
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != nil {
			t.Fatalf("activate: %s", reasonOf(err))
		}
		after := claimJournal(t, f.root)
		if after.Revision != before.Revision+2 || after.Generations[b.Name].Revision != after.Revision-1 {
			t.Fatalf("journal %d to %d, own revision %d", before.Revision, after.Revision, after.Generations[b.Name].Revision)
		}
	})
	// D.5, D.6: the headroom rule is a new activation's; a refresh is one save.
	t.Run("refresh_at_last_revision", func(t *testing.T) {
		f, g := preservationFixture(t)
		j := claimJournal(t, f.root)
		j.Revision = ^uint64(0) - 1
		writeJournalRevision(t, f.root, j)
		if _, _, err := Activate(t.Context(), f.root, g.Name, f.clock); err != nil {
			t.Fatalf("refresh at 2^64-2 refused: %s", reasonOf(err))
		}
	})
	// D.5: the headroom check comes after the settlement, which is one save.
	t.Run("settlement_at_last_revision", func(t *testing.T) {
		f, _, b := claimFixture(t)
		funnelRecordActivatingIntent(t, f.root, b.Name)
		j := claimJournal(t, f.root)
		j.Revision = ^uint64(0) - 1
		writeJournalRevision(t, f.root, j)
		if _, _, err := Activate(t.Context(), f.root, b.Name, f.clock); err != ReasonStateInvalid {
			t.Fatalf("refresh at 2^64-1: %s", reasonOf(err))
		}
		if after := claimJournal(t, f.root); after.Revision != ^uint64(0) || after.Generations[b.Name].State != "activated" {
			t.Fatal("the headroom check stopped a settlement")
		}
	})
}
