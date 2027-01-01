//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateEvidenceFixture struct {
	updateProgressFixture
	plan updatePlan
}

func newUpdateEvidenceFixture(t *testing.T, prestaged bool) updateEvidenceFixture {
	t.Helper()
	f := openUpdateEvidenceFixture(t, prestaged, false)
	f.appendThrough(t, 1)
	return f
}

// The opened update has neither an event nor the maintenance mark: event one is
// accepted only without the mark, and every later event only with it.
func openUpdateEvidenceFixture(t *testing.T, prestaged, bound bool) updateEvidenceFixture {
	t.Helper()
	store := newUpdateStoreFixture(t)
	if bound {
		_, err := store.spendUpdateGeneration(t.Context(), 0)
		updateHoldCheck(t, err)
	}
	prepared := updateStorePreparationFixture(t, &store)
	evaluator, err := currentUpdateEvaluator()
	updateHoldCheck(t, err)
	prepared.Witness = update.PreparationWitness(evaluator)
	prepared.Barrier.Observer = prepared.Witness
	prepared.Barrier.BootID = "linux:" + strings.TrimPrefix(evaluator.BootID, "linux-")
	plan := prepared.plan
	plan.TargetStaged = prestaged
	var prior updateReferenceRecord
	if bound {
		prior = *updateReferenceTestFixture(store).record
		plan.SourceBinding = &prior.Binding
	}
	journal := makeUpdatePlanJournal(&plan, prepared.updatePreparation, 0)
	prepared.Initial.Lineage, prepared.Initial.Data = update.FirstReference(store.scope.InstallationID, plan.SourceGeneration, plan.SourceReceipt)
	if bound {
		prepared.Initial.Lineage, prepared.Initial.Data = prior.Lineage, prior.Data
		raw, err := store.updateReferenceBytes(prior)
		updateHoldCheck(t, err)
		updateHoldCheck(t, store.writeUpdateStoreRecord(t.Context(), store.cell.path("journal", "updates", updateReferenceName), nil, raw))
	}
	bindUpdatePlanFixture(t, &prepared.updatePreparation, plan, journal)
	prepared.plan, prepared.journal = plan, journal
	updateHoldCheck(t, store.publishUpdatePreparation(t.Context(), prepared))
	f := updateEvidenceFixture{
		updateProgressFixture: updateProgressFixture{
			updateStore: store, preparation: prepared.updatePreparation,
			dir:    store.cell.path("journal", "updates", prepared.OperationID),
			events: updateTxnFixture(updateTxnEventLimit).progress.entries,
			intent: updateRecord{
				OperationID: prepared.OperationID, InstallationID: store.scope.InstallationID,
				MaintenanceGeneration: prepared.Fence.Generation, Target: prepared.Target,
				Channel: "unmanaged", LayoutVersion: LayoutVersion, PGMajor: 16, State: updatePrepared,
			},
		},
		plan: plan,
	}
	f.events[0].previous.id = plan.IntentID
	for index := range f.events {
		event := &f.events[index]
		event.subject = updateTxnSubject{
			intent: plan.IntentID,
			key:    updateTxnKey{store.scope.InstallationID, prepared.OperationID, prepared.Initial.Counter},
			owner:  prepared.updateTxnOwner(),
		}
		event.proof = ""
	}
	updateHoldCheck(t, beginUpdateRecordFixture(t, f.cell, &f.intent))
	f.open = updateLogContents(t, f.cell.path(repairLog))
	return f
}

func (f *updateEvidenceFixture) appendEvent(t *testing.T, number int) {
	t.Helper()
	event := f.events[number-1]
	var ack updateFenceAcknowledgment
	if number == 6 {
		const name = ".service-host.lock"
		updateHoldCheck(t, os.WriteFile(f.cell.path(name), nil, 0o600))
		host, err := lockfile.AcquireExisting(t.Context(), f.cell.cfg.Root, name)
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, host.Close()) })
		f.updateStore, err = f.underUpdateColdSource(updateColdSource{
			cell: f.cell, hold: f.hold, installationID: f.scope.InstallationID,
			hostSession: updateColdTestHost(func(ctx context.Context, root string) error {
				return host.RevalidateAt(ctx, root, name)
			}),
		})
		updateHoldCheck(t, err)
		ack, err = f.acknowledgeUpdateMaintenance(t.Context(), f.preparation, f.preparation.StopEpoch, event.subject)
		updateHoldCheck(t, err)
	}
	kind, body := progressTestBody(event.link.revision)
	updateHoldCheck(t, f.appendUpdateProgress(t.Context(), event, progressTestLine(event), kind, body, ack))
	if number == 1 {
		updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
	}
	if event.kind == updateTxnCompleted {
		updateHoldCheck(t, f.writeUpdateDerived(t.Context(), event.subject))
	}
}

func (f *updateEvidenceFixture) appendThrough(t *testing.T, count int) {
	t.Helper()
	for number := len(updateLogObserve(t, f.cell).lines) + 1; number <= count; number++ {
		f.appendEvent(t, number)
	}
}

func (f updateEvidenceFixture) referenceBinding(health updateTxnEvent) update.Binding {
	p := f.preparation
	return update.Binding{
		Intent: f.plan.IntentID, Installation: f.scope.InstallationID, Operation: p.OperationID,
		Generation: uint64(p.Initial.Counter), CandidateData: p.Data,
		HealthLink: health.link.id, HealthRevision: health.link.revision, HealthProof: health.proof,
	}
}

func (f updateEvidenceFixture) landedBinding(t *testing.T) update.Binding {
	t.Helper()
	seen, err := f.observe(t)
	updateHoldCheck(t, err)
	binding := f.referenceBinding(seen.progress.entries[15])
	if !binding.ValidHealth() {
		t.Fatal("landing fixture lacks its complete health event")
	}
	return binding
}

func (f updateEvidenceFixture) landReference(t *testing.T, binding update.Binding) {
	t.Helper()
	p := f.preparation
	record := updateReferenceRecord{
		Scope: f.scope, Operation: p.OperationID, Generation: p.Initial.Counter,
		Lineage: p.Initial.Lineage, Data: p.Data, Binding: binding,
	}
	path := f.cell.path("journal", "updates", updateReferenceName)
	prior, err := readUpdateStoreBytes(t.Context(), path)
	if !errors.Is(err, os.ErrNotExist) {
		updateHoldCheck(t, err)
	}
	raw, err := f.updateReferenceBytes(record)
	updateHoldCheck(t, err)
	updateHoldCheck(t, f.writeUpdateStoreRecord(t.Context(), path, prior, raw))
}

func (f updateEvidenceFixture) selection(meaning update.HandoffMeaning, continuous bool, seen updateProgressObservation) update.HandoffSelection {
	p, prep := f.plan, f.preparation
	old := update.HandoffProjection{
		Revision: prep.StopEpoch, Other: p.OtherRows,
		Source: update.HandoffRow{Generation: p.SourceGeneration, Entry: p.SourceEntry, State: "activated", Receipt: p.SourceReceipt},
	}
	if p.SourceBinding != nil {
		old.Source.Binding = update.BindingCommitment(*p.SourceBinding)
	}
	staged := old
	staged.Target = update.HandoffRow{Generation: prep.Generation, Entry: prep.Entry, State: "staged"}
	if p.TargetStaged {
		old = staged
	} else {
		staged.Revision++
	}
	activating := staged
	activating.Revision++
	activating.Target.State = "activating"
	activating.Target.Binding = update.BindingCommitment(f.referenceBinding(seen.progress.entries[15]))
	current, previous := old, update.HandoffProjection{}
	switch meaning {
	case update.HandoffOwnStaged:
		current, previous = staged, old
	case update.HandoffActivating:
		current, previous = activating, staged
	case update.HandoffCommitted:
		current, previous = activating, activating
		current.Revision++
		current.Source.State = "superseded"
		current.Target.State, current.Target.Receipt = "activated", "independent-commit-receipt"
	case update.HandoffFaulted:
		current, previous = activating, activating
		current.Revision++
		current.Target.State = "faulted"
	}
	return update.HandoffSelection{
		Current: current, Previous: previous, Old: old, Meaning: meaning, Revision: current.Revision,
		Count: seen.progress.head.revision, Continuous: continuous, Receipt: current.Target.Receipt,
	}
}

func TestUpdateEvidenceSettledSwitchBinding(t *testing.T) {
	const health = 16
	f := newUpdateEvidenceFixture(t, false)
	f.appendThrough(t, health)
	seen, _, err := f.cell.settleUpdateProgress(t.Context(), f.hold, updateLogObserve(t, f.cell), f.events[0].subject, &f.updateStore)
	updateHoldCheck(t, err)
	scanned, ok := updateTxnScan(f.events[0].subject, seen.progress)
	if !ok || scanned.health.link != f.events[health-1].link {
		t.Fatal("settled scan lacked the complete health event")
	}
	observed := f.readUpdateEvidence(t.Context(), nil, f.reader(update.HandoffCommitted, false))
	expectUpdateEvidenceReason(t, observed, updateEvidenceComplete)
	intent := observed.input.preparation.expected
	want := f.referenceBinding(seen.progress.entries[15])
	binding := updateTxnSwitchBinding(intent, scanned)
	t.Run("commitment", func(t *testing.T) {
		if update.BindingCommitment(binding) != observed.input.selection.journal.rows.target.binding {
			t.Fatal("switch binding disagreed with the independent settled commitment")
		}
	})
	t.Run("fresh_selection", func(t *testing.T) {
		if got := updateTxnSelect(intent, scanned, observed.input.selection, observed.observer); got != updateTxnCommitSelected {
			t.Fatal("fresh selection refused the independently bound commit")
		}
	})
	for _, row := range []struct {
		name   string
		field  func(update.Binding) any
		change func(*updateTxnIntent, *updateTxnScanResult)
	}{
		{"intent", func(b update.Binding) any { return b.Intent },
			func(i *updateTxnIntent, _ *updateTxnScanResult) { i.id = "different-intent" }},
		{"installation", func(b update.Binding) any { return b.Installation },
			func(i *updateTxnIntent, _ *updateTxnScanResult) { i.key.installation = "different-installation" }},
		{"operation", func(b update.Binding) any { return b.Operation },
			func(i *updateTxnIntent, _ *updateTxnScanResult) { i.key.operation = "different-operation" }},
		{"generation", func(b update.Binding) any { return b.Generation },
			func(i *updateTxnIntent, _ *updateTxnScanResult) { i.key.generation++ }},
		{"health_link", func(b update.Binding) any { return b.HealthLink },
			func(_ *updateTxnIntent, s *updateTxnScanResult) { s.health.link.id = "different-health-link" }},
		{"health_revision", func(b update.Binding) any { return b.HealthRevision },
			func(_ *updateTxnIntent, s *updateTxnScanResult) { s.health.link.revision++ }},
		{"health_proof", func(b update.Binding) any { return b.HealthProof },
			func(_ *updateTxnIntent, s *updateTxnScanResult) {
				s.health.proof = update.Digest([]byte("different-envelope"))
			}},
		{"candidate_data", func(b update.Binding) any { return b.CandidateData },
			func(i *updateTxnIntent, _ *updateTxnScanResult) {
				i.stagedData = update.Digest([]byte("different-data"))
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.field(binding) != row.field(want) {
				t.Fatal("switch binding member disagreed with the complete progress and checked intent")
			}
			changedIntent, changedScan := intent, scanned
			row.change(&changedIntent, &changedScan)
			if got := updateTxnSelect(changedIntent, changedScan, observed.input.selection, observed.observer); got != updateTxnSelectionUnknown {
				t.Fatal("fresh selection admitted the original commitment after one binding member changed")
			}
		})
	}
	t.Run("sql_target_as_proof", func(t *testing.T) {
		changed := scanned
		changed.health.proof = (*seen.evidence)[health-1].Health.SQLTarget
		if got := updateTxnSelect(intent, changed, observed.input.selection, observed.observer); got != updateTxnSelectionUnknown {
			t.Fatal("fresh selection accepted the SQL target digest as the proof envelope digest")
		}
	})
}

func TestUpdateEvidenceSwitchNeedsCompleteHealth(t *testing.T) {
	for _, state := range []string{"orphan", "proposal", "torn", "changed_body", "missing_health_commitment"} {
		t.Run(state, func(t *testing.T) {
			const health = 16
			f := newUpdateEvidenceFixture(t, false)
			f.appendThrough(t, health-1)
			event := f.events[health-1]
			line := progressTestLine(event)
			prefix := updateLogContents(t, f.cell.path(repairLog))
			genuine := progressTestProof(event)
			genuineEvent := event
			genuineEvent.proof = updateProgressDigest(updateEvidenceTestJSON(t, genuine))
			var fixed updateProgressObservation
			if state != "missing_health_commitment" {
				fixed.progress.entries[health-1] = genuineEvent
			}
			selection := f.selection(update.HandoffCommitted, false, fixed)
			reader := updateEvidenceReader{
				selection: func(_ context.Context, _ int, _ updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
					result := selection
					result.Count = seen.progress.head.revision
					return result
				},
				revision: func(context.Context) (uint64, bool) { return selection.Revision, true },
			}
			wantCount, wantState := uint64(health-1), f.events[health-3].state
			switch state {
			case "orphan":
				f.seed(t, event, line, false)
			case "proposal":
				f.seed(t, event, line, true)
			case "torn":
				f.seed(t, event, line, true)
				repairSeed(t, f.cell, prefix+line[:len(line)-1])
			case "changed_body":
				genuine.Body = bytes.Replace(genuine.Body, []byte(`"AP8B"`), []byte(`"AP8C"`), 1)
				f.seedProof(t, event, line, true, genuine)
				repairSeed(t, f.cell, prefix+line)
				wantCount, wantState = health, event.state
			}
			joined := f.readUpdateEvidence(t.Context(), nil, reader)
			expectUpdateEvidenceReason(t, joined, updateEvidenceComplete)
			if joined.input.progress.head.revision != wantCount {
				t.Fatal("held selection read the wrong complete prefix")
			}
			updateTxnWant(t, updateTxnEvaluate(joined.input, joined.observer), updateTxnHold, wantState, updateTxnUnsettledSelection)
		})
	}
}

func (f updateEvidenceFixture) reader(meaning update.HandoffMeaning, continuous bool) updateEvidenceReader {
	revision := f.selection(meaning, continuous, updateProgressObservation{}).Revision
	return updateEvidenceReader{
		selection: func(_ context.Context, _ int, _ updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
			return f.selection(meaning, continuous, seen)
		},
		revision: func(context.Context) (uint64, bool) { return revision, true },
	}
}

func TestUpdateEvidenceWrittenImages(t *testing.T) {
	for _, preparation := range []struct {
		name      string
		prestaged bool
	}{
		{name: "new_target"},
		{name: "prestaged_target", prestaged: true},
	} {
		t.Run(preparation.name, func(t *testing.T) {
			f := newUpdateEvidenceFixture(t, preparation.prestaged)
			type imageRow struct {
				name        string
				image       update.HandoffMeaning
				first, last int
				outcome     updateTxnOutcome
				reason      updateTxnReason
			}
			initial := []imageRow{
				{"old", update.HandoffOld, 0, 9, updateTxnAbort, updateTxnSelectedSource},
				{"staged", update.HandoffOwnStaged, 9, 16, updateTxnAbort, updateTxnSelectedSource},
			}
			if preparation.prestaged {
				initial = []imageRow{{"pre_staged", update.HandoffPreStaged, 0, 16, updateTxnAbort, updateTxnSelectedSource}}
			}
			images := append(initial,
				imageRow{"activating", update.HandoffActivating, 16, 16, updateTxnHold, updateTxnPendingSwitch},
				imageRow{"committed", update.HandoffCommitted, 16, 18, updateTxnRollForward, updateTxnCommitObserved},
				imageRow{"faulted", update.HandoffFaulted, 16, 16, updateTxnAbort, updateTxnSelectedSource},
			)
			for count := 1; count <= updateTxnEventLimit; count++ {
				if count == updateTxnEventLimit {
					f.landReference(t, f.landedBinding(t))
				}
				f.appendThrough(t, count)
				var completed updateState
				if count >= 2 {
					completed = f.events[count-count%2-1].state
				}
				for _, image := range images {
					for _, continuous := range []bool{false, true} {
						t.Run(fmt.Sprintf("%02d/%s/continuous=%t", count, image.name, continuous), func(t *testing.T) {
							var prepared *UpdateHold
							if continuous {
								prepared = f.hold
							}
							evidence := f.readUpdateEvidence(t.Context(), prepared, f.reader(image.image, continuous))
							if count == updateTxnEventLimit && image.image != update.HandoffCommitted {
								if evidence.reason != updateEvidenceReferenceImage {
									t.Fatalf("completed prefix admitted a noncommitted reference image (reason %v)", evidence.reason)
								}
								updateTxnWant(t, updateTxnEvaluate(evidence.input, evidence.observer), updateTxnHold, "", updateTxnUnverified)
								return
							}
							if evidence.reason != updateEvidenceComplete || evidence.input.progress.head.revision != uint64(count) {
								t.Fatalf("joined read lost the real prefix at event %d: %v", count, evidence.reason)
							}
							if _, held := evidence.observer.(updateTxnContinuous); held != continuous {
								t.Fatal("joined read changed the admitted observer")
							}
							wantData := f.preparation.Initial.Data
							if count == updateTxnEventLimit {
								wantData = f.preparation.Data
							}
							if evidence.input.preparation.currentRetained.sourceData != wantData {
								t.Fatal("joined read did not report the retained data image")
							}
							want, reason := image.outcome, image.reason
							if count < image.first || count > image.last {
								want, reason = updateTxnHold, updateTxnUnsettledSelection
							}
							updateTxnWant(t, updateTxnEvaluate(evidence.input, evidence.observer), want, completed, reason)
						})
					}
				}
			}
		})
	}
}

func TestUpdateEvidenceBeforeMaintenanceMark(t *testing.T) {
	f := openUpdateEvidenceFixture(t, false, false)
	reader := f.reader(update.HandoffOld, false)
	refused := func(t *testing.T) {
		t.Helper()
		tree := updateHoldTree(t, f.cell)
		expectUpdateEvidenceReason(t, f.cell.observeUpdateEvidence(t.Context(), reader), updateEvidenceFence)
		expectUpdateEvidenceReason(t, f.readUpdateEvidence(t.Context(), nil, reader), updateEvidenceFence)
		updateHoldUnchanged(t, f.cell, tree)
	}
	t.Run("before_progress", func(t *testing.T) {
		noProgressPublication(t, "reading evidence without the fence")
		refused(t)
	})
	event := f.events[0]
	updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	t.Run("after_progress", func(t *testing.T) {
		noProgressPublication(t, "reading evidence without the fence")
		refused(t)
	})
	updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
	got := f.readUpdateEvidence(t.Context(), nil, reader)
	expectUpdateEvidenceReason(t, got, updateEvidenceComplete)
	if got.input.progress.head != event.link {
		t.Fatal("the marked update lost its first event")
	}
}

func TestUpdateEvidenceBeforeClosingLine(t *testing.T) {
	f := newUpdateTerminalFixture(t, updateTerminalAborted, 1)
	f.step(t, updateTerminalFenceReplayed)
	f.step(t, updateTerminalWritten)
	f.step(t, updateTerminalFenceRemoved)
	f.assertFence(t, false)
	prepared := f.hold
	f.successor(t)
	tree := updateHoldTree(t, f.cell)
	noProgressPublication(t, "reading evidence without the fence")
	expectUpdateEvidenceReason(t, f.cell.observeUpdateEvidence(t.Context(), updateEvidenceReader{}), updateEvidenceFence)
	expectUpdateEvidenceReason(t, f.readUpdateEvidence(t.Context(), prepared, updateEvidenceReader{}), updateEvidenceFence)
	updateHoldUnchanged(t, f.cell, tree)
}

func TestUpdateEvidenceRetainedReferenceImages(t *testing.T) {
	testUpdateEvidenceReferenceImages(t, false)
}

func testUpdateEvidenceReferenceImages(t *testing.T, bound bool) {
	t.Helper()
	for _, row := range []struct {
		name      string
		count     int
		original  updateEvidenceReason
		successor updateEvidenceReason
	}{
		{"before_landing", 16, updateEvidenceComplete, updateEvidenceReferenceImage},
		{"landing", 17, updateEvidenceComplete, updateEvidenceComplete},
		{"after_completion", 18, updateEvidenceReference, updateEvidenceComplete},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := openUpdateEvidenceFixture(t, false, bound)
			f.appendThrough(t, row.count)
			reader := f.reader(update.HandoffCommitted, false)
			original := row.original
			if bound && row.count == updateTxnEventLimit {
				original = updateEvidenceReferenceImage
			}
			checkUpdateEvidenceReference(t, f, reader, original, f.preparation.Initial.Data)
			binding := f.landedBinding(t)
			if !bound && row.count == updateTxnEventLimit {
				path := f.cell.path("journal", "updates", updateReferenceName)
				foreignScope := f.scope
				foreignScope.InstallationID = "other-installation"
				foreignBinding := binding
				foreignBinding.Installation = foreignScope.InstallationID
				foreign, err := json.Marshal(updateReferenceRecord{
					Scope: foreignScope, Operation: f.preparation.OperationID, Generation: f.preparation.Initial.Counter,
					Lineage: f.preparation.Initial.Lineage, Data: f.preparation.Data, Binding: foreignBinding,
				})
				updateHoldCheck(t, err)
				t.Run("damaged", func(t *testing.T) {
					updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
					checkUpdateEvidenceReference(t, f, reader, updateEvidenceReference, "")
				})
				t.Run("foreign", func(t *testing.T) {
					updateHoldCheck(t, os.WriteFile(path, foreign, 0o600))
					checkUpdateEvidenceReference(t, f, reader, updateEvidenceReference, "")
				})
				if err := os.Remove(path); !errors.Is(err, os.ErrNotExist) {
					updateHoldCheck(t, err)
				}
			}
			f.landReference(t, binding)
			checkUpdateEvidenceReference(t, f, reader, row.successor, f.preparation.Data)
			if row.successor == updateEvidenceComplete {
				t.Run("wrong_target_commitment", func(t *testing.T) {
					wrong := reader
					wrong.selection = func(ctx context.Context, generation int, prepared updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
						selection := reader.selection(ctx, generation, prepared, seen)
						selection.Current.Target.Binding = update.Digest([]byte("different target binding"))
						return selection
					}
					checkUpdateEvidenceReference(t, f, wrong, updateEvidenceReferenceImage, "")
				})
				t.Run("wrong_health_proof", func(t *testing.T) {
					binding.HealthProof = update.Digest([]byte("different health proof"))
					f.landReference(t, binding)
					checkUpdateEvidenceReference(t, f, reader, updateEvidenceReferenceImage, "")
				})
			}
		})
	}
}

func checkUpdateEvidenceReference(t *testing.T, f updateEvidenceFixture, reader updateEvidenceReader, want updateEvidenceReason, data string) {
	t.Helper()
	check := func(name string, evidence updateEvidence) {
		t.Helper()
		if evidence.reason != want || want == updateEvidenceComplete && evidence.input.preparation.currentRetained.sourceData != data {
			t.Fatalf("%s did not report this reference image (reason %v, want %v)", name, evidence.reason, want)
		}
		if want != updateEvidenceComplete && (evidence.input != (updateTxnInput{}) || evidence.observer != nil) {
			t.Fatalf("%s left usable evidence after refusing the reference", name)
		}
	}
	check("held read", f.readUpdateEvidence(t.Context(), nil, reader))
	before := updateHoldTree(t, f.cell)
	check("status", f.cell.observeUpdateEvidence(t.Context(), reader))
	if !maps.Equal(before, updateHoldTree(t, f.cell)) {
		t.Fatal("status changed the observed files")
	}
}

func TestUpdateEvidenceBoundSourceReference(t *testing.T) {
	f := openUpdateEvidenceFixture(t, false, true)
	f.appendThrough(t, 1)
	reader := f.reader(update.HandoffOld, false)
	bound := f.readUpdateEvidence(t.Context(), nil, reader)
	if bound.reason != updateEvidenceComplete || bound.input.preparation.currentRetained.sourceData != f.plan.SourceBinding.CandidateData {
		t.Fatal("joined read lost the admitted prior binding's retained data")
	}
	f.appendThrough(t, updateTxnEventLimit)
	reader = f.reader(update.HandoffCommitted, false)
	if old := f.readUpdateEvidence(t.Context(), nil, reader); old.reason != updateEvidenceReferenceImage {
		t.Fatalf("retained original after completion got reason %v", old.reason)
	}
	path := f.cell.path("journal", "updates", updateReferenceName)
	foreign := *updateReferenceTestFixture(f.updateStore).record
	foreign.Scope.InstallationID = "other-installation"
	foreign.Binding.Installation = foreign.Scope.InstallationID
	foreignBytes, err := json.Marshal(foreign)
	updateHoldCheck(t, err)
	for _, row := range []struct {
		name string
		data []byte
	}{
		{name: "missing"},
		{name: "damaged", data: []byte("{")},
		{name: "foreign", data: foreignBytes},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.data == nil {
				updateHoldCheck(t, os.Remove(path))
			} else {
				updateHoldCheck(t, os.WriteFile(path, row.data, 0o600))
			}
			if got := f.readUpdateEvidence(t.Context(), nil, reader); got.reason != updateEvidenceReference {
				t.Fatalf("unusable bound-source reference got reason %v", got.reason)
			}
		})
	}
	t.Run("images", func(t *testing.T) {
		testUpdateEvidenceReferenceImages(t, true)
	})
}

func TestUpdateEvidenceSuccessorComparisonPrecedence(t *testing.T) {
	for _, row := range []struct {
		name string
		want updateEvidenceReason
	}{
		{"lost_during_selection", updateEvidenceHoldLost},
		{"changed_log", updateEvidenceChanged},
		{"changed_revision", updateEvidenceChanged},
		{"invalid_selection", updateEvidenceSelection},
		{"wrong_count", updateEvidenceSelection},
		{"lost_during_revision", updateEvidenceHoldLost},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateEvidenceFixture(t, false)
			f.appendThrough(t, updateTxnEventLimit-1)
			binding := f.landedBinding(t)
			binding.HealthProof = update.Digest([]byte("different health proof"))
			f.landReference(t, binding)
			good := f.reader(update.HandoffCommitted, false)
			reader := updateEvidenceReader{
				selection: func(ctx context.Context, generation int, prepared updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
					selection := good.selection(ctx, generation, prepared, seen)
					switch row.name {
					case "lost_during_selection":
						updateHoldCheck(t, f.hold.Close())
					case "changed_log":
						f.appendThrough(t, updateTxnEventLimit)
					case "invalid_selection":
						selection.Current.Target.Entry = "unexpected-entry"
					case "wrong_count":
						selection.Count--
					}
					return selection
				},
				revision: func(ctx context.Context) (uint64, bool) {
					revision, ok := good.revision(ctx)
					switch row.name {
					case "changed_revision":
						revision++
					case "lost_during_revision":
						updateHoldCheck(t, f.hold.Close())
					}
					return revision, ok
				},
			}
			evidence := f.readUpdateEvidence(t.Context(), nil, reader)
			expectUpdateEvidenceReason(t, evidence, row.want)
			if evidence.input != (updateTxnInput{}) || evidence.observer != nil {
				t.Fatal("a refused join left usable evidence")
			}
		})
	}
}

func TestUpdateEvidenceContinuityNeedsOriginalHold(t *testing.T) {
	for _, name := range []string{"unproven_hold", "reacquired_hold", "older_witness", "observer_unproven"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateEvidenceFixture(t, false)
			if name == "older_witness" {
				f = openUpdateEvidenceFixture(t, false, false)
				prep := f.preparation
				prep.Witness.PID++
				prep.Barrier.Observer = prep.Witness
				raw, err := f.updatePreparationBytes(prep)
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updatePreparationName), raw, 0o600))
				f.preparation = prep
				for index := range f.events {
					f.events[index].subject.owner = prep.updateTxnOwner()
				}
				f.appendThrough(t, 1)
			}
			store, prepared := f.updateStore, f.hold
			switch name {
			case "unproven_hold":
				prepared = nil
			case "reacquired_hold":
				updateHoldCheck(t, store.hold.Close())
				store = openUpdateStoreFixture(t, f.cell)
			}
			got := store.readUpdateEvidence(t.Context(), prepared, f.reader(update.HandoffOld, name != "observer_unproven"))
			if _, fresh := got.observer.(updateTxnFresh); got.reason != updateEvidenceComplete || !fresh {
				t.Fatalf("read did not fall back to fresh evidence (reason %v)", got.reason)
			}
			updateTxnWant(t, updateTxnEvaluate(got.input, got.observer), updateTxnAbort, "", updateTxnSelectedSource)
		})
	}
}

func TestUpdateEvidenceExclusion(t *testing.T) {
	f := newUpdateEvidenceFixture(t, false)
	read := func(image update.HandoffMeaning) updateEvidence {
		t.Helper()
		got := f.readUpdateEvidence(t.Context(), nil, f.reader(image, false))
		if got.reason != updateEvidenceComplete || !updateTxnIDs(got.input.exclusionProof) {
			t.Fatalf("joined read did not create a proof (reason %v)", got.reason)
		}
		return got
	}
	original := read(update.HandoffOld)
	same := read(update.HandoffOld)
	if same.input.exclusionProof == original.input.exclusionProof {
		t.Fatal("joined read reused its last proof")
	}
	f.appendThrough(t, 9)
	advanced := read(update.HandoffOld)
	staged := read(update.HandoffOwnStaged)
	if advanced.input.exclusion.head == original.input.exclusion.head ||
		staged.input.exclusion.head != advanced.input.exclusion.head ||
		staged.input.exclusion.journalRevision == advanced.input.exclusion.journalRevision ||
		advanced.input.exclusionProof == same.input.exclusionProof ||
		staged.input.exclusionProof == advanced.input.exclusionProof {
		t.Fatal("log or journal change did not get a new exclusion")
	}
	for _, row := range []struct {
		name   string
		change func(*updateTxnExclusion)
	}{
		{"boot", func(e *updateTxnExclusion) { e.boot = updateTxnRestartBoot }},
		{"process", func(e *updateTxnExclusion) { e.process = e.boot + "-1" }},
		{"pid", func(e *updateTxnExclusion) { e.pid++ }},
		{"progress", func(e *updateTxnExclusion) { e.head = original.input.exclusion.head }},
		{"journal", func(e *updateTxnExclusion) { e.journalRevision = advanced.input.exclusion.journalRevision }},
		{"proof", func(e *updateTxnExclusion) { e.proof = advanced.input.exclusionProof }},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := staged.input
			row.change(&input.exclusion)
			updateTxnWant(t, updateTxnEvaluate(input, staged.observer), updateTxnHold, updateQuiesced, updateTxnMissingExclusion)
		})
	}
}

func TestUpdateEvidenceSettlesOnlyHeldEntry(t *testing.T) {
	for _, row := range []struct {
		name      string
		cut, torn bool
	}{
		{name: "unsynced", cut: true},
		{name: "torn", cut: true, torn: true},
		{name: "whole"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateEvidenceFixture(t, false)
			event := f.events[1]
			line := progressTestLine(event)
			path := f.cell.path(repairLog)
			before := updateLogContents(t, path)
			realSync := syncFile
			t.Cleanup(func() { syncFile = realSync })
			const cutSize = 1
			if row.cut {
				cut := errors.New("interrupted append")
				syncFile = func(file *os.File) error {
					info, err := file.Stat()
					if err != nil || file.Name() != path || info.Size() <= int64(len(before)) {
						return realSync(file)
					}
					if row.torn {
						updateHoldCheck(t, file.Truncate(info.Size()-cutSize))
					}
					return cut
				}
				if err := f.append(t, event, line); err == nil {
					t.Fatal("append did not see its injected interruption")
				}
				syncFile = realSync
			} else {
				updateHoldCheck(t, f.append(t, event, line))
			}
			updateHoldCheck(t, f.hold.Close())
			wantPrefix := before + line
			wantObserved, wantCount, wantState := wantPrefix, uint64(2), event.state
			if row.torn {
				wantObserved, wantPrefix, wantCount, wantState = wantPrefix[:len(wantPrefix)-cutSize], before, 1, ""
			}
			reader := f.reader(update.HandoffOld, false)
			wantHead := f.events[wantCount-1].link
			fileSyncs, folderSyncs, storeSyncs := 0, 0, 0
			realFolderSync, realStoreSync := syncUpdateJournalDirectory, syncUpdateStoreDirectory
			t.Cleanup(func() {
				syncUpdateJournalDirectory, syncUpdateStoreDirectory = realFolderSync, realStoreSync
			})
			syncUpdateJournalDirectory = func(dir string) error {
				folderSyncs++
				return realFolderSync(dir)
			}
			syncUpdateStoreDirectory = func(dir string) error {
				storeSyncs++
				return realStoreSync(dir)
			}
			var flushedFiles map[string]updateHoldTreeEntry
			syncFile = func(file *os.File) error {
				fileSyncs++
				err := realSync(file)
				if file.Name() == path {
					flushedFiles = updateHoldTree(t, f.cell)
				}
				return err
			}
			beforeStatus := updateHoldTree(t, f.cell)
			status := f.cell.observeUpdateEvidence(t.Context(), reader)
			if status.reason != updateEvidenceComplete || status.input.progress.head != wantHead ||
				status.input.progress.tail != updateTxnTailObserved || fileSyncs != 0 || folderSyncs != 0 || storeSyncs != 0 ||
				updateLogContents(t, path) != wantObserved || !maps.Equal(beforeStatus, updateHoldTree(t, f.cell)) {
				t.Fatalf("status did not preserve the unsynchronized observation (reason %v, count %d, tail %v, syncs %d/%d/%d)",
					status.reason, status.input.progress.head.revision, status.input.progress.tail, fileSyncs, folderSyncs, storeSyncs)
			}
			if decision := updateTxnEvaluate(status.input, status.observer); decision.outcome != updateTxnHold {
				t.Fatal("status conferred a recovery direction")
			}
			fresh := openUpdateStoreFixture(t, f.cell)
			settled := fresh.readUpdateEvidence(t.Context(), f.hold, reader)
			if settled.reason != updateEvidenceComplete || settled.input.progress.head != wantHead ||
				settled.input.progress.tail != updateTxnCleanTail || fileSyncs != 1 || folderSyncs != 1 || storeSyncs != 0 ||
				updateLogContents(t, path) != wantPrefix || !maps.Equal(flushedFiles, updateHoldTree(t, f.cell)) {
				t.Fatalf("held read did not flush and join the surviving prefix once (reason %v, count %d, tail %v, syncs %d/%d/%d)",
					settled.reason, settled.input.progress.head.revision, settled.input.progress.tail, fileSyncs, folderSyncs, storeSyncs)
			}
			updateTxnWant(t, updateTxnEvaluate(settled.input, settled.observer), updateTxnAbort, wantState, updateTxnSelectedSource)
		})
	}
}

func TestUpdateEvidenceRequiredRecords(t *testing.T) {
	type record struct {
		name    string
		reason  updateEvidenceReason
		path    func(updateEvidenceFixture) string
		foreign func(*testing.T, updateEvidenceFixture) []byte
	}
	records := []record{
		{"log", updateEvidenceLog,
			func(f updateEvidenceFixture) string { return f.cell.path(repairLog) },
			func(t *testing.T, _ updateEvidenceFixture) []byte {
				return []byte(repairRecord(t, "install", "operation", "started"))
			},
		},
		{"fence", updateEvidenceFence,
			func(f updateEvidenceFixture) string { return f.cell.path("journal", "maintenance.json") },
			func(_ *testing.T, f updateEvidenceFixture) []byte {
				fence := f.preparation.Fence
				fence.Generation++
				return updateMaintenanceBytes(fence)
			},
		},
		{"preparation", updateEvidencePreparation,
			func(f updateEvidenceFixture) string { return filepath.Join(f.dir, updatePreparationName) },
			func(t *testing.T, _ updateEvidenceFixture) []byte {
				foreign := newUpdateEvidenceFixture(t, false)
				return readUpdateEvidenceTestFile(t, filepath.Join(foreign.dir, updatePreparationName))
			},
		},
		{"plan", updateEvidencePreparation,
			func(f updateEvidenceFixture) string { return filepath.Join(f.dir, updatePlanName) },
			func(t *testing.T, _ updateEvidenceFixture) []byte {
				foreign := newUpdateEvidenceFixture(t, false)
				return readUpdateEvidenceTestFile(t, filepath.Join(foreign.dir, updatePlanName))
			},
		},
		{"anchor", updateEvidencePreparation,
			func(f updateEvidenceFixture) string { return filepath.Join(f.dir, updateOldJournalName) },
			func(t *testing.T, _ updateEvidenceFixture) []byte {
				foreign := newUpdateEvidenceFixture(t, true)
				return readUpdateEvidenceTestFile(t, filepath.Join(foreign.dir, updateOldJournalName))
			},
		},
		{"event", updateEvidenceProgress,
			func(f updateEvidenceFixture) string { return f.path("event", 1) },
			func(t *testing.T, _ updateEvidenceFixture) []byte {
				foreign := newUpdateEvidenceFixture(t, false)
				foreign.appendThrough(t, 1)
				return readUpdateEvidenceTestFile(t, foreign.path("event", 1))
			},
		},
		{"proof", updateEvidenceProgress,
			func(f updateEvidenceFixture) string { return f.path("proof", 1) },
			func(t *testing.T, f updateEvidenceFixture) []byte {
				event := f.events[0]
				proof := progressTestProof(event)
				proof.Event = f.events[1].link.id
				raw := updateEvidenceTestJSON(t, proof)
				event.proof = updateProgressDigest(raw)
				record := newUpdateProgressRecord(event, progressTestLine(event))
				updateHoldCheck(t, os.WriteFile(f.path("event", 1), updateEvidenceTestJSON(t, record), 0o600))
				return raw
			},
		},
		{"reference", updateEvidenceReference,
			func(f updateEvidenceFixture) string { return f.cell.path("journal", "updates", "high-water.json") },
			func(t *testing.T, f updateEvidenceFixture) []byte {
				scope := f.scope
				scope.InstallationID = "foreign-installation"
				return updateEvidenceTestJSON(t, updateCounter{scope, f.preparation.Initial.Counter})
			},
		},
	}
	for _, record := range records {
		for _, state := range []string{"missing", "damaged", "foreign"} {
			t.Run(record.name+"/"+state, func(t *testing.T) {
				f := newUpdateEvidenceFixture(t, false)
				f.appendThrough(t, 1)
				path := record.path(f)
				switch state {
				case "missing":
					updateHoldCheck(t, os.Remove(path))
				case "damaged":
					updateHoldCheck(t, os.WriteFile(path, []byte("invalid\n"), 0o600))
				case "foreign":
					raw := record.foreign(t, f)
					if bytes.Equal(raw, readUpdateEvidenceTestFile(t, path)) {
						t.Fatal("foreign record matched the control")
					}
					updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
				}
				expectUpdateEvidenceReason(t, f.readUpdateEvidence(t.Context(), nil, updateEvidenceReader{}), record.reason)
			})
		}
	}
}

func readUpdateEvidenceTestFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	return raw
}

func updateEvidenceTestJSON(t *testing.T, record any) []byte {
	t.Helper()
	raw, err := json.Marshal(record)
	updateHoldCheck(t, err)
	return raw
}

func expectUpdateEvidenceReason(t *testing.T, result updateEvidence, want updateEvidenceReason) {
	t.Helper()
	if result.reason != want {
		t.Fatalf("closed reason = %v, want %v", result.reason, want)
	}
}

func TestUpdateEvidenceReasons(t *testing.T) {
	t.Run("nothing_open", func(t *testing.T) {
		store := newUpdateStoreFixture(t)
		result := store.readUpdateEvidence(t.Context(), nil, updateEvidenceReader{})
		expectUpdateEvidenceReason(t, result, updateEvidenceNothingOpen)
		if decision := updateTxnEvaluate(result.input, result.observer); decision.outcome != updateTxnNothing {
			t.Fatal("empty operation was reported without independently validated absence")
		}
	})
	for _, row := range []struct {
		name   string
		reason updateEvidenceReason
		mutate func(*testing.T, updateEvidenceFixture)
	}{
		{"unopened", updateEvidenceUnopenedPreparation, func(t *testing.T, f updateEvidenceFixture) {
			updateHoldCheck(t, os.Remove(f.cell.path(repairLog)))
		}},
		{"incomplete_opener", updateEvidenceIncompleteOpener, func(t *testing.T, f updateEvidenceFixture) {
			repairSeed(t, f.cell, f.open[:len(f.open)-1])
		}},
		{"unexplained_preparation", updateEvidencePreparation, func(t *testing.T, f updateEvidenceFixture) {
			updateHoldCheck(t, os.Remove(f.cell.path(repairLog)))
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, "unexplained"), nil, 0o600))
		}},
		{"owner_missing", updateEvidenceStableOwner, func(t *testing.T, f updateEvidenceFixture) {
			updateHoldCheck(t, os.Remove(f.cell.path("manifest.json")))
		}},
		{"owner_mismatch", updateEvidenceStableOwner, func(t *testing.T, f updateEvidenceFixture) {
			path := f.cell.path("manifest.json")
			var manifest Manifest
			updateHoldCheck(t, json.Unmarshal(readUpdateEvidenceTestFile(t, path), &manifest))
			manifest.CreatedAt = manifest.CreatedAt.Add(time.Second)
			updateHoldCheck(t, os.WriteFile(path, updateEvidenceTestJSON(t, manifest), 0o600))
		}},
		{"hold_lost", updateEvidenceHoldLost, func(t *testing.T, f updateEvidenceFixture) {
			updateHoldCheck(t, f.hold.Close())
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := openUpdateEvidenceFixture(t, false, false)
			if row.reason == updateEvidenceStableOwner || row.reason == updateEvidenceHoldLost {
				f.appendThrough(t, 1)
			}
			row.mutate(t, f)
			expectUpdateEvidenceReason(t, f.readUpdateEvidence(t.Context(), nil, updateEvidenceReader{}), row.reason)
		})
	}
	t.Run("selection_absent", func(t *testing.T) {
		f := newUpdateEvidenceFixture(t, false)
		reader := f.reader(update.HandoffOld, false)
		reader.selection = func(context.Context, int, updatePreparationInput, updateProgressObservation) update.HandoffSelection {
			return update.HandoffSelection{}
		}
		expectUpdateEvidenceReason(t, f.readUpdateEvidence(t.Context(), nil, reader), updateEvidenceSelection)
	})
	t.Run("premature_successor", func(t *testing.T) {
		f := newUpdateEvidenceFixture(t, false)
		binding := f.referenceBinding(updateTxnEvent{
			link:  updateTxnLink{id: "premature-health", revision: 16},
			proof: update.Digest([]byte("premature health proof")),
		})
		f.landReference(t, binding)
		expectUpdateEvidenceReason(t, f.readUpdateEvidence(t.Context(), nil, f.reader(update.HandoffOld, false)), updateEvidenceReferenceImage)
	})
}

func TestUpdateEvidenceChangedDuringSelection(t *testing.T) {
	for _, row := range []struct {
		name   string
		reason updateEvidenceReason
		mutate func(*testing.T, updateEvidenceFixture)
	}{
		{"unchanged", updateEvidenceComplete, func(*testing.T, updateEvidenceFixture) {}},
		{"log_length", updateEvidenceChanged, func(t *testing.T, f updateEvidenceFixture) {
			f.appendThrough(t, 2)
		}},
		{"log_identity", updateEvidenceChanged, func(t *testing.T, f updateEvidenceFixture) {
			path := f.cell.path(repairLog)
			replace := filepath.Join(filepath.Dir(path), "replacement")
			updateHoldCheck(t, os.WriteFile(replace, readUpdateEvidenceTestFile(t, path), 0o600))
			updateHoldCheck(t, os.Rename(replace, path))
		}},
		{"hold_lost", updateEvidenceHoldLost, func(t *testing.T, f updateEvidenceFixture) {
			updateHoldCheck(t, f.hold.Close())
		}},
		{"revision", updateEvidenceChanged, func(*testing.T, updateEvidenceFixture) {}},
		{"revision_unreadable", updateEvidenceChanged, func(*testing.T, updateEvidenceFixture) {}},
		{"selection_count", updateEvidenceSelection, func(*testing.T, updateEvidenceFixture) {}},
		{"hold_lost_during_revision", updateEvidenceHoldLost, func(*testing.T, updateEvidenceFixture) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateEvidenceFixture(t, false)
			f.appendThrough(t, 1)
			reader := f.reader(update.HandoffOld, false)
			selection := reader.selection
			selections, confirmations := 0, 0
			journal := readUpdateEvidenceTestFile(t, filepath.Join(f.dir, updateOldJournalName))
			planned := readUpdateEvidenceTestFile(t, filepath.Join(f.dir, updatePlanName))
			reader.selection = func(ctx context.Context, operation int, prepared updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
				selections++
				plan, err := prepared.plan.updatePlanBytes(prepared.journal)
				updateHoldCheck(t, err)
				if ctx != t.Context() || operation != f.preparation.Initial.Counter ||
					!bytes.Equal(plan, planned) || !reflect.DeepEqual(prepared.updatePreparation, f.preparation) ||
					!bytes.Equal(prepared.journal, journal) || seen.progress.head != f.events[0].link || seen.progress.tail != updateTxnCleanTail {
					t.Fatal("selection received other than the held operation, plan and settled progress")
				}
				result := selection(ctx, operation, prepared, seen)
				if row.name == "selection_count" {
					result.Count--
				}
				row.mutate(t, f)
				return result
			}
			reader.revision = func(ctx context.Context) (uint64, bool) {
				confirmations++
				if ctx != t.Context() || selections != 1 {
					t.Fatal("journal revision confirmed without selecting once under the original context")
				}
				if row.name == "hold_lost_during_revision" {
					updateHoldCheck(t, f.hold.Close())
				}
				revision := f.preparation.StopEpoch
				if row.name == "revision" {
					revision++
				}
				return revision, row.name != "revision_unreadable"
			}
			result := f.readUpdateEvidence(t.Context(), nil, reader)
			expectUpdateEvidenceReason(t, result, row.reason)
			if selections != 1 || confirmations > 1 {
				t.Fatal("the join retried a read")
			}
			if (row.name == "unchanged" || strings.HasPrefix(row.name, "revision")) && confirmations != 1 {
				t.Fatal("the join failed to independently confirm the journal revision")
			}
		})
	}
}

func TestUpdateEvidenceChangedDuringSettlement(t *testing.T) {
	// The settled prefix is read against the preparation again, so a changed
	// preparation is refused there; the mark is compared by the join itself.
	for record, want := range map[string]updateEvidenceReason{"fence": updateEvidenceChanged, "preparation": updateEvidenceProgress} {
		t.Run(record, func(t *testing.T) {
			f := newUpdateEvidenceFixture(t, false)
			sync := syncFile
			t.Cleanup(func() { syncFile = sync })
			changed := false
			syncFile = func(file *os.File) error {
				if file.Name() == f.cell.path(repairLog) && !changed {
					changed = true
					switch record {
					case "fence":
						fence := f.preparation.Fence
						fence.Since = fence.Since.Add(time.Second)
						updateHoldCheck(t, os.WriteFile(f.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(fence), 0o600))
					case "preparation":
						prep := f.preparation
						prep.SourceInventory = strings.Repeat("c", 64)
						prep.Barrier.SourceDigest = prep.SourceInventory
						raw, err := f.updatePreparationBytes(prep)
						updateHoldCheck(t, err)
						updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updatePreparationName), raw, 0o600))
					}
				}
				return sync(file)
			}
			reader := f.reader(update.HandoffOld, false)
			result := f.readUpdateEvidence(t.Context(), nil, reader)
			if !changed || result.reason != want {
				t.Fatalf("settlement lost the %s change (reason %v)", record, result.reason)
			}
		})
	}
}

func TestUpdateEvidenceSettlesClosedLogBeforeAbsence(t *testing.T) {
	f := newUpdateEvidenceFixture(t, false)
	updateHoldCheck(t, os.Remove(f.cell.path("journal", "maintenance.json")))
	sync := syncFile
	t.Cleanup(func() { syncFile = sync })
	path := f.cell.path(repairLog)
	before := updateLogContents(t, path)
	syncFile = func(file *os.File) error {
		if file.Name() == path {
			return errors.New("outer closure sync interrupted")
		}
		return sync(file)
	}
	proof := updateLogClosure{hold: f.hold, settled: updateSettled{f.preparation.OperationID}, line: journalUpdateTestStep("operation", "done")}
	if _, err := f.cell.closeUpdateLog(t.Context(), f.hold, updateLogObserve(t, f.cell), proof, nil); err == nil {
		t.Fatal("closure write did not meet the injected sync cut")
	}
	visible := updateLogContents(t, path)
	if visible != before+proof.line {
		t.Fatal("closure never became visible")
	}
	updateHoldCheck(t, f.hold.Close())
	flushes := 0
	syncFile = func(file *os.File) error {
		if file.Name() == path {
			flushes++
		}
		return sync(file)
	}
	fresh := openUpdateStoreFixture(t, f.cell)
	result := fresh.readUpdateEvidence(t.Context(), f.hold, updateEvidenceReader{})
	if result.reason != updateEvidenceNothingOpen || flushes != 1 || updateLogContents(t, path) != visible {
		t.Fatalf("absence lacked the settled closure (reason %v, flushes %d)", result.reason, flushes)
	}
}
