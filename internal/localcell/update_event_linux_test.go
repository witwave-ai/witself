//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	updateEventTestJournal = "fixture-handoff.json"
	updateEventTestReceipt = "fixture-handoff-receipt"
	updateEventTestAttempt = "fixture-interrupted-proof"
)

type updateEventTestHandoff struct {
	Current, Previous, Old update.HandoffProjection
	Meaning                update.HandoffMeaning
}

type updateEventTestFixture struct {
	updateEvidenceFixture
	land   *updateLandFixture
	marker *trust.InstallationHold
	key    updateTxnKey
	body   []byte
	prefix string
}

func newUpdateEventTestFixture(t *testing.T, number uint64, meaning update.HandoffMeaning, differentEvaluator ...bool) updateEventTestFixture {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	cell, marker, hold := newCommandUpdateTestFixture(t, "lc_abcdefghijklmnop")
	s, err := newUpdateStore(t.Context(), cell, hold)
	updateHoldCheck(t, err)
	s.installation = marker
	input := updateStorePreparationFixture(t, &s)
	evaluator, err := currentUpdateEvaluator()
	updateHoldCheck(t, err)
	if len(differentEvaluator) != 0 && differentEvaluator[0] {
		evaluator.PID++
	}
	input.Witness = update.PreparationWitness(evaluator)
	input.Barrier.Observer, input.Barrier.BootID = input.Witness, "linux:"+strings.TrimPrefix(evaluator.BootID, "linux-")
	input.Initial.Lineage, input.Initial.Data = update.FirstReference(s.scope.InstallationID, input.plan.SourceGeneration, input.plan.SourceReceipt)
	input.journal = makeUpdatePlanJournal(&input.plan, input.updatePreparation, 0)
	bindUpdatePlanFixture(t, &input.updatePreparation, input.plan, input.journal)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), input))
	key := updateTxnKey{s.scope.InstallationID, input.OperationID, input.Initial.Counter}
	fixture := updateEvidenceFixture{updateProgressFixture: updateProgressFixture{
		updateStore: s, preparation: input.updatePreparation, dir: cell.path("journal", "updates", key.operation),
		events: updateTxnFixture(updateTxnEventLimit).progress.entries,
		intent: updateRecord{OperationID: key.operation, InstallationID: key.installation, MaintenanceGeneration: key.generation,
			Target: input.Target, Channel: "unmanaged", LayoutVersion: LayoutVersion, PGMajor: 16, State: updatePrepared},
	}, plan: input.plan}
	for i := range fixture.events {
		fixture.events[i].subject = updateTxnSubject{key: key, owner: input.updateTxnOwner(), intent: input.plan.IntentID}
		fixture.events[i].proof = ""
	}
	fixture.events[0].previous.id = input.plan.IntentID
	updateHoldCheck(t, beginUpdateRecordFixture(t, cell, &fixture.intent))
	fixture.open = updateLogContents(t, cell.path(repairLog))
	fixture.appendThrough(t, 5)
	updateHoldCheck(t, os.WriteFile(cell.path(updateHoldHostFile), nil, 0o600))
	land := &updateLandFixture{store: fixture.updateStore}
	land.takeHost(t)
	fixture.updateStore = land.store
	event := fixture.events[5]
	ack, err := fixture.acknowledgeUpdateMaintenance(t.Context(), input.updatePreparation, input.StopEpoch, event.subject)
	updateHoldCheck(t, err)
	updateHoldCheck(t, fixture.appendUpdateProgress(t.Context(), event, progressTestLine(event), "", nil, ack))
	updateHoldCheck(t, fixture.writeUpdateDerived(t.Context(), event.subject))
	fixture.appendThrough(t, 16)
	seen, err := fixture.observe(t)
	updateHoldCheck(t, err)
	selection := fixture.selection(meaning, false, seen)
	if meaning == update.HandoffCommitted {
		receipt := updateEventTestDigest([]byte("independent activation receipt"))
		selection.Current.Target.Receipt, selection.Receipt = receipt, receipt
	}
	fixture.writeHandoff(t, selection)
	testFixture := updateEventTestFixture{updateEvidenceFixture: fixture, land: land, marker: marker, key: key}
	if meaning == update.HandoffCommitted {
		testFixture.body = fmt.Appendf(nil, `{"version":1,"journal_revision":%d,"binding":%q,"receipt":%q}`,
			selection.Revision, selection.Current.Target.Binding, selection.Receipt)
	}
	if number == 18 {
		updateHoldCheck(t, fixture.appendUpdateProgress(t.Context(), fixture.events[16], progressTestLine(fixture.events[16]),
			"commit-verified", testFixture.body, updateFenceAcknowledgment{}))
		original := updateManifestTestOriginal(key.installation)
		raw := updateManifestTestWriterBytes(t, original)
		updateHoldCheck(t, os.WriteFile(cell.path("manifest.json"), raw, 0o600))
		land.setUpDisk(t, cell.cfg.Root, key.operation)
		updateHoldCheck(t, os.WriteFile(filepath.Join(fixture.dir, "copy", "manifest.json"), raw, 0o600))
		land.ticket.InstallationID, land.ticket.Generation = key.installation, key.generation
		land.ticket.Lineage, land.ticket.OldData, land.ticket.NewData = input.Initial.Lineage, input.Initial.Data, input.Data
		land.ticket.Target = updateManifestTestTarget
		land.ticketBytes, err = land.ticket.Canonical()
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(filepath.Join(fixture.dir, updateMoveTicketName), land.ticketBytes, 0o600))
		testFixture.body = fmt.Appendf(nil, `{"version":1,"ticket":%q}`, updateEventTestDigest(land.ticketBytes))
	}
	testFixture.prefix = updateLogContents(t, cell.path(repairLog))
	return testFixture
}

func (f updateEventTestFixture) close(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.land.host.Close())
	updateHoldCheck(t, f.hold.Close())
	updateHoldCheck(t, f.marker.Close())
}

func (f updateEvidenceFixture) writeHandoff(t *testing.T, selection update.HandoffSelection) {
	t.Helper()
	wire := updateEventTestHandoff{selection.Current, selection.Previous, selection.Old, selection.Meaning}
	updateHoldCheck(t, os.WriteFile(f.cell.path(updateEventTestJournal), updateEvidenceTestJSON(t, wire), 0o600))
	updateHoldCheck(t, os.WriteFile(f.cell.path(updateEventTestReceipt), []byte(selection.Receipt), 0o600))
}

func updateEventTestDigest(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func updateEventTestReadHandoff(t *testing.T, cell *Cell) updateEventTestHandoff {
	t.Helper()
	var journal updateEventTestHandoff
	updateHoldCheck(t, json.Unmarshal(updateEventTestRead(t, cell.path(updateEventTestJournal)), &journal))
	return journal
}

func updateEventTestRead(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	return raw
}

func updateEventTestReader(t *testing.T, cell *Cell, continuous bool, change func(*update.HandoffSelection)) updateEvidenceReader {
	t.Helper()
	return updateEvidenceReader{
		selection: func(ctx context.Context, _ int, _ updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
			updateHoldCheck(t, ctx.Err())
			if seen.progress.tail != updateTxnCleanTail {
				t.Fatal("fresh selection read before the prefix settled")
			}
			journal := updateEventTestReadHandoff(t, cell)
			receipt := updateEventTestRead(t, cell.path(updateEventTestReceipt))
			selection := update.HandoffSelection{Current: journal.Current, Previous: journal.Previous, Old: journal.Old,
				Meaning: journal.Meaning, Revision: journal.Current.Revision, Count: seen.progress.head.revision,
				Continuous: continuous, Receipt: string(receipt)}
			if change != nil {
				change(&selection)
			}
			return selection
		},
		revision: func(ctx context.Context) (uint64, bool) {
			updateHoldCheck(t, ctx.Err())
			return updateEventTestReadHandoff(t, cell).Current.Revision, true
		},
	}
}

func updateEventTestOpen(t *testing.T, cell *Cell) *updateLandFixture {
	t.Helper()
	marker, err := trust.HoldInstallation(t.Context(), cell.cfg.Root)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, marker.Close()) })
	store := openUpdateStoreFixture(t, cell)
	store.installation = marker
	land := &updateLandFixture{store: store}
	land.takeHost(t)
	if store.issued != 0 || store.operation != "" {
		t.Fatal("fresh recovery holder inherited the original spend")
	}
	return land
}

func updateEventTestSettleLanding(t *testing.T, store updateStore, key updateTxnKey) *updateLandingPublicationReceipt {
	t.Helper()
	prep, plan, err := store.readUpdatePreparationSet(t.Context(), store.cell.path("journal", "updates", key.operation))
	updateHoldCheck(t, err)
	return updateEventTestSettleLandingAt(t, store, key, prep, plan)
}

func updateEventTestSettleLandingAt(t *testing.T, store updateStore, key updateTxnKey, prep updatePreparation, plan updatePlan) *updateLandingPublicationReceipt {
	t.Helper()
	dir := store.cell.path("journal", "updates", key.operation)
	original := updateEventTestRead(t, filepath.Join(dir, "copy", "manifest.json"))
	raw := updateEventTestRead(t, filepath.Join(dir, updateMoveTicketName))
	ticket, err := update.ReadMoveTicket(raw)
	updateHoldCheck(t, err)
	proof, err := store.landUpdateData(t.Context(), ticket, updateLandFixtureInventory, updateLandHooks{})
	updateHoldCheck(t, err)
	fixture := updateEvidenceFixture{updateProgressFixture: updateProgressFixture{updateStore: store, preparation: prep}, plan: plan}
	fixture.events[0].subject = updateTxnSubject{key: key, intent: plan.IntentID, owner: prep.updateTxnOwner()}
	binding := fixture.landedBinding(t)
	landing := updateLandingBinding{binding: binding, target: updateEventTestReadHandoff(t, store.cell).Current.Target.Binding}
	updateHoldCheck(t, store.publishUpdateManifest(t.Context(), ticket, proof, original, updateLandHooks{}))
	updateHoldCheck(t, store.publishUpdateReference(t.Context(), ticket, proof, original, plan.updateReferenceSource(), prep, landing, updateLandHooks{}))
	names, err := store.readUpdateLandingNames(t.Context(), ticket, original, plan.updateReferenceSource(), prep, landing)
	updateHoldCheck(t, err)
	if names != updateNamesComplete {
		t.Fatal("landing fixture did not settle both publications")
	}
	return &updateLandingPublicationReceipt{hold: store.hold, proof: proof, ticket: updateEventTestDigest(raw)}
}

func TestUpdateEventContinuationChild(t *testing.T) {
	const arg = "update-event-continuation-child"
	if len(os.Args) != 9 || os.Args[4] != arg {
		return
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	cell, err := New(Config{Root: os.Args[5]})
	updateHoldCheck(t, err)
	number, err := strconv.ParseUint(os.Args[6], 10, 64)
	updateHoldCheck(t, err)
	cut := os.Args[7]
	var store updateStore
	if os.Args[8] == "starting" {
		store, _ = startingUpdateTestStore(t, updateStore{cell: cell}, nil, false)
	} else {
		store = updateEventTestOpen(t, cell).store
	}
	log := updateLogObserve(t, cell)
	dir := cell.path("journal", "updates", log.updateID)
	prep, _, err := store.readUpdatePreparationSet(t.Context(), dir)
	updateHoldCheck(t, err)
	key := updateTxnKey{store.scope.InstallationID, log.updateID, prep.Initial.Counter}
	var receipt *updateLandingPublicationReceipt
	if number == 18 {
		receipt = updateEventTestSettleLanding(t, store, key)
	}
	reader := updateEventTestReader(t, cell, false, nil)
	if cut == "pass" {
		if err := store.continueUpdateProgress(t.Context(), key, number, nil, reader, receipt); err != nil {
			t.Fatalf("reacquired holder failed to complete the surviving progress: %v", err)
		}
	} else {
		updateEventTestCut(t, store, key, number, reader, receipt, cut)
	}
	t.Log("continuation child finished")
}

func updateEventTestCut(t *testing.T, store updateStore, key updateTxnKey, number uint64, reader updateEvidenceReader, receipt *updateLandingPublicationReceipt, cut string) {
	t.Helper()
	dir := store.cell.path("journal", "updates", key.operation)
	proofPath := filepath.Join(dir, updateProgressName("proof", int(number)))
	eventPath := filepath.Join(dir, updateProgressName("event", int(number)))
	journalPath := store.cell.path(repairLog)
	before := updateLogObserve(t, store.cell).durableBytes
	interrupt := errors.New("interrupted continuation test fixture")
	hit := false
	fileSync, storeSync := syncFile, syncUpdateStoreDirectory
	defer func() { syncFile, syncUpdateStoreDirectory = fileSync, storeSync }()
	syncUpdateStoreDirectory = func(path string) error {
		if path == dir && (cut == "proof" || cut == "event") {
			_, proofErr := os.Stat(proofPath)
			_, eventErr := os.Stat(eventPath)
			if proofErr == nil && (cut == "proof" && errors.Is(eventErr, os.ErrNotExist) || cut == "event" && eventErr == nil) {
				hit = true
				return interrupt
			}
		}
		return storeSync(path)
	}
	syncFile = func(file *os.File) error {
		if cut == "before_proof" && filepath.Dir(file.Name()) == dir {
			attempted := updateEventTestRead(t, file.Name())
			updateHoldCheck(t, os.WriteFile(store.cell.path(updateEventTestAttempt), attempted, 0o600))
			hit = true
			return interrupt
		}
		if file.Name() != journalPath {
			return fileSync(file)
		}
		info, err := file.Stat()
		updateHoldCheck(t, err)
		if info.Size() <= before {
			return fileSync(file)
		}
		switch cut {
		case "half_line":
			hit = true
			updateHoldCheck(t, file.Truncate(before+(info.Size()-before)/2))
			return interrupt
		case "line_lf":
			hit = true
			return interrupt
		case "final_reread", "permanent_record_loss":
			hit = true
			if cut == "final_reread" {
				updateHoldCheck(t, os.Chmod(eventPath, 0o644))
			} else {
				updateHoldCheck(t, os.Remove(eventPath))
			}
		}
		return fileSync(file)
	}
	if err := store.continueUpdateProgress(t.Context(), key, number, nil, reader, receipt); err == nil || !hit {
		t.Fatalf("continuation did not report refusal at the %s cut (cut reached %t)", cut, hit)
	}
	syncFile, syncUpdateStoreDirectory = fileSync, storeSync
	if cut == "final_reread" {
		updateHoldCheck(t, os.Chmod(eventPath, 0o600))
	}
	interrupted := updateHoldTree(t, store.cell)
	if err := store.continueUpdateProgress(t.Context(), key, number, nil, reader, receipt); err == nil {
		t.Fatal("the interrupted writer reused its original hold after the cut")
	}
	updateHoldUnchanged(t, store.cell, interrupted)
}

func updateEventTestChild(t *testing.T, cell *Cell, number uint64, cut, holder string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.run=^TestUpdateEventContinuationChild$", "--",
		"update-event-continuation-child", cell.cfg.Root, strconv.FormatUint(number, 10), cut, holder)
	output, err := cmd.CombinedOutput()
	if err != nil || !bytes.Contains(output, []byte("continuation child finished")) {
		redacted := regexp.MustCompile(`[a-fA-F0-9]{64}`).ReplaceAll(output, []byte("<hex>"))
		t.Fatalf("continuation child did not complete its checks: %v\n%s", err, redacted)
	}
}

type updateEventTestImage struct {
	proof, event         []byte
	proofInfo, eventInfo os.FileInfo
	log                  string
}

func (f updateEventTestFixture) image(t *testing.T, number uint64) updateEventTestImage {
	t.Helper()
	image := updateEventTestImage{log: updateLogContents(t, f.cell.path(repairLog))}
	var err error
	read := func(name string, data *[]byte, info *os.FileInfo) {
		path := f.path(name, int(number))
		*data, err = os.ReadFile(path)
		if !errors.Is(err, os.ErrNotExist) {
			updateHoldCheck(t, err)
			*info, err = os.Stat(path)
			updateHoldCheck(t, err)
		}
	}
	read("proof", &image.proof, &image.proofInfo)
	read("event", &image.event, &image.eventInfo)
	return image
}

func TestUpdateEventContinuationCuts(t *testing.T) {
	rows := []struct {
		name  string
		cuts  []string
		proof bool
		event bool
		line  string
	}{
		{"clean", nil, false, false, "absent"},
		{"before_proof", []string{"before_proof"}, false, false, "absent"},
		{"proof_only", []string{"proof"}, true, false, "absent"},
		{"event_only", []string{"event"}, true, true, "absent"},
		{"half_line", []string{"half_line"}, true, true, "half"},
		{"line_lf", []string{"line_lf"}, true, true, "complete"},
		{"two_proof_event", []string{"proof", "event"}, true, true, "absent"},
		{"two_event_half", []string{"event", "half_line"}, true, true, "half"},
		{"final_reread", []string{"final_reread"}, true, true, "complete"},
	}
	// A starting host may finish what either kind of holder left.
	for _, holders := range []struct{ cut, retry, name string }{
		{"command", "command", ""}, {"command", "starting", "command_then_starting/"}, {"starting", "starting", "starting_then_starting/"},
	} {
		for _, number := range []uint64{17, 18} {
			for _, row := range rows {
				t.Run(fmt.Sprintf("%s%d/%s", holders.name, number, row.name), func(t *testing.T) {
					f := newUpdateEventTestFixture(t, number, update.HandoffCommitted)
					f.close(t)
					beforeRetry := time.Time{}
					prior := f.image(t, number)
					for _, cut := range row.cuts {
						updateEventTestChild(t, f.cell, number, cut, holders.cut)
						afterCut := f.image(t, number)
						assertUpdateEventTestSurvivors(t, prior, afterCut)
						prior = afterCut
						beforeRetry = time.Now().UTC()
					}
					if (prior.proof != nil) != row.proof || (prior.event != nil) != row.event {
						t.Fatal("the cut did not preserve the specified immutable files")
					}
					var proposed updateProgressRecord
					if prior.event != nil {
						updateHoldCheck(t, json.Unmarshal(prior.event, &proposed))
					}
					line := prior.log[len(f.prefix):]
					switch row.line {
					case "absent":
						if line != "" {
							t.Fatal("a proof or event publication also published a line")
						}
					case "complete":
						if line != proposed.Line {
							t.Fatal("the complete cut did not leave the exact proposed line")
						}
					case "half":
						if line == "" || line == proposed.Line || !strings.HasPrefix(proposed.Line, line) {
							t.Fatal("the torn cut did not leave an authenticated partial line")
						}
					}
					updateEventTestChild(t, f.cell, number, "pass", holders.retry)
					final := f.image(t, number)
					assertUpdateEventTestSurvivors(t, prior, final)
					event, proof := f.assertCompletion(t, number, final)
					if !row.event {
						entry, ok := canonicalUpdateLogLine(event.Line)
						if !ok || entry.At.Before(beforeRetry) {
							t.Fatal("successor did not assign a new time to the unproposed event")
						}
					}
					if row.name == "before_proof" {
						var attempted updateProgressProof
						updateHoldCheck(t, json.Unmarshal(updateEventTestRead(t, f.cell.path(updateEventTestAttempt)), &attempted))
						if attempted.Event == "" || proof.Event == attempted.Event {
							t.Fatal("successor reused an event identity that was never published")
						}
						if !bytes.Equal(attempted.Body, proof.Body) {
							t.Fatal("the same durable facts produced different proof bodies under different holders")
						}
					}
				})
			}
		}
	}
}

func TestStartingUpdateAppendFinalProgress(t *testing.T) {
	for _, number := range []uint64{17, 18} {
		t.Run(strconv.FormatUint(number, 10), func(t *testing.T) {
			f := newUpdateEventTestFixture(t, number, update.HandoffCommitted)
			f.close(t)
			startingUpdateTestGuard(t, f.cell, updateHoldMarker)
			places := trust.InstallationFenceLocations(f.cell.cfg.Root)
			for _, place := range places[:len(places)-1] {
				guard, err := lockfile.AcquireExisting(t.Context(), place.Dir, place.Name)
				updateHoldCheck(t, err)
				t.Cleanup(func() { updateHoldCheck(t, guard.Close()) })
			}
			seedStartingUpdateStage(t, f.cell, f.key.operation)
			staging := startingUpdateStageTree(t, f.cell)
			store, _ := startingUpdateTestStore(t, f.updateStore, nil, false)
			if number == 18 {
				updateEventTestSettleLanding(t, store, f.key)
			}
			event := f.events[number-1]
			updateHoldCheck(t, store.appendUpdateProgress(t.Context(), event, progressTestLine(event), update.ProgressEvidenceKind(int(number)), f.body, updateFenceAcknowledgment{}))
			f.assertCompletion(t, number, f.image(t, number))
			assertStartingUpdateStoreUsable(t, store)
			assertStartingUpdateStageUnchanged(t, f.cell, staging)
		})
	}
}

func assertUpdateEventTestSurvivors(t *testing.T, before, after updateEventTestImage) {
	t.Helper()
	if before.proofInfo != nil && (after.proofInfo == nil || !os.SameFile(before.proofInfo, after.proofInfo) || !bytes.Equal(before.proof, after.proof)) {
		t.Fatal("successor replaced or changed the surviving proof")
	}
	if before.eventInfo != nil && (after.eventInfo == nil || !os.SameFile(before.eventInfo, after.eventInfo) || !bytes.Equal(before.event, after.event)) {
		t.Fatal("successor replaced or changed the surviving event or its original line")
	}
}

func (f updateEventTestFixture) assertCompletion(t *testing.T, number uint64, final updateEventTestImage) (updateProgressRecord, updateProgressProof) {
	t.Helper()
	var event updateProgressRecord
	var proof updateProgressProof
	updateHoldCheck(t, json.Unmarshal(final.event, &event))
	updateHoldCheck(t, json.Unmarshal(final.proof, &proof))
	kind, _ := progressTestBody(number)
	if proof.Kind != kind || proof.Version != 1 || !bytes.Equal(proof.Body, f.body) {
		t.Fatal("continuation did not prove the independently expected canonical body")
	}
	if final.log != f.prefix+event.Line || len(updateLogObserve(t, f.cell).lines) != int(number) {
		t.Fatal("the completed journal did not contain exactly one new line")
	}
	model := event.event(f.events[0].subject)
	previous := f.events[number-2].link
	if proof.Event != model.link.id || model.previous != previous || model.link.revision != number || model.link.id == previous.id ||
		model.proof != updateEventTestDigest(final.proof) || !validUpdateProgressLine(model, event.Line) {
		t.Fatal("continuation did not preserve the authenticated event binding and line")
	}
	return event, proof
}

func TestUpdateEventContinuationEvaluator(t *testing.T) {
	for _, row := range []struct {
		name                             string
		reacquire, differentEvaluator    bool
		claimsContinuous, wantContinuous bool
	}{
		{name: "original_hold_and_evaluator", claimsContinuous: true, wantContinuous: true},
		{name: "original_with_fresh_observation"},
		{name: "reacquired_pair_same_evaluator", reacquire: true, claimsContinuous: true},
		{name: "original_pair_different_evaluator", differentEvaluator: true, claimsContinuous: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const number = 17
			f := newUpdateEventTestFixture(t, number, update.HandoffCommitted, row.differentEvaluator)
			original := f.hold
			store := f.updateStore
			if row.reacquire {
				f.close(t)
				store = updateEventTestOpen(t, f.cell).store
				if store.hold == original {
					t.Fatal("fixture reused the original preparation hold")
				}
			}

			evaluator, err := currentUpdateEvaluator()
			updateHoldCheck(t, err)
			evaluatorMatches := update.PreparationWitness(evaluator) == f.preparation.Witness
			if evaluatorMatches != !row.differentEvaluator {
				t.Fatal("fixture did not isolate the evaluator comparison from the hold comparison")
			}

			ctx := t.Context()
			subject := f.events[0].subject
			seen, log, err := f.cell.settleUpdateProgress(ctx, store.hold, updateLogObserve(t, f.cell), subject, &store)
			updateHoldCheck(t, err)
			scan, ok := updateTxnScan(subject, seen.progress)
			if !ok || scan.head.revision != number-1 {
				t.Fatal("fixture lacks the clean health prefix")
			}
			reader := updateEventTestReader(t, f.cell, row.claimsContinuous, nil)
			_, selection, err := store.readUpdateEventSelection(ctx, original, reader, f.dir, f.preparation, f.plan, subject, seen, log, scan)
			updateHoldCheck(t, err)
			if selection.bridge == nil || selection.bridge.continuous != row.wantContinuous {
				t.Fatal("commit selection took the wrong continuous or fresh observation path")
			}
			updateHoldCheck(t, store.continueUpdateProgress(ctx, f.key, number, original, reader, nil))
			f.assertCompletion(t, number, f.image(t, number))
		})
	}
}

func TestUpdateEventContinuationSelection(t *testing.T) {
	rows := []struct {
		name   string
		change func(*update.HandoffSelection)
	}{
		{"revision", func(selection *update.HandoffSelection) {
			selection.Revision++
			selection.Current.Revision++
			selection.Previous.Revision++
		}},
		{"binding", func(selection *update.HandoffSelection) {
			selection.Current.Target.Binding = updateEventTestDigest([]byte("unrelated binding"))
			selection.Previous.Target.Binding = selection.Current.Target.Binding
		}},
		{"independent_receipt", func(selection *update.HandoffSelection) {
			selection.Receipt = updateEventTestDigest([]byte("unrelated independent receipt"))
		}},
		{"target_receipt", func(selection *update.HandoffSelection) {
			selection.Current.Target.Receipt = updateEventTestDigest([]byte("unrelated target receipt"))
		}},
		{"previous", func(selection *update.HandoffSelection) {
			selection.Previous.Other = updateEventTestDigest([]byte("changed previous"))
		}},
		{"old", func(selection *update.HandoffSelection) {
			selection.Old.Other = updateEventTestDigest([]byte("changed old"))
		}},
		{"other_rows", func(selection *update.HandoffSelection) {
			selection.Current.Other = updateEventTestDigest([]byte("changed other rows"))
			selection.Previous.Other = selection.Current.Other
		}},
		{"count", func(selection *update.HandoffSelection) { selection.Count++ }},
		{"complete_health_proof", nil},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateEventTestFixture(t, 17, update.HandoffCommitted)
			if row.change == nil {
				var health updateProgressProof
				raw, err := readUpdateProgressRecord(t.Context(), f.path("proof", 16), &health)
				updateHoldCheck(t, err)
				health.Body = bytes.Replace(health.Body, []byte(`"AP8B"`), []byte(`"AP8C"`), 1)
				if bytes.Equal(raw, updateEvidenceTestJSON(t, health)) {
					t.Fatal("health fixture did not change the live evidence")
				}
				f.seedProof(t, f.events[15], progressTestLine(f.events[15]), true, health)
			}
			f.close(t)
			store := updateEventTestOpen(t, f.cell).store
			calls := 0
			reader := updateEventTestReader(t, f.cell, false, func(selection *update.HandoffSelection) {
				calls++
				if row.change != nil {
					row.change(selection)
				}
			})
			if row.name == "revision" {
				// Reconfirm the altered revision so rejection tests the committed image.
				reader.revision = func(context.Context) (uint64, bool) {
					return updateEventTestReadHandoff(t, f.cell).Current.Revision + 1, true
				}
			}
			f.assertHold(t, store, f.key, 17, reader, nil)
			if calls == 0 {
				t.Fatal("the fixture refused progress before rereading the independent selection")
			}
		})
	}
}

func (f updateEventTestFixture) assertHold(t *testing.T, store updateStore, key updateTxnKey, number uint64, reader updateEvidenceReader, landing *updateLandingPublicationReceipt) {
	t.Helper()
	before := updateHoldTree(t, f.cell)
	if err := store.continueUpdateProgress(t.Context(), key, number, nil, reader, landing); err == nil {
		t.Fatal("conflicting evidence admitted continuation")
	}
	updateHoldUnchanged(t, f.cell, before)
}

func TestUpdateEventContinuationPublishedBody(t *testing.T) {
	for _, number := range []uint64{17, 18} {
		for _, proposed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/proposed=%t", number, proposed), func(t *testing.T) {
				f := newUpdateEventTestFixture(t, number, update.HandoffCommitted)
				var receipt *updateLandingPublicationReceipt
				if number == 18 {
					receipt = updateEventTestSettleLanding(t, f.updateStore, f.key)
				}
				event := f.events[number-1]
				proof := progressTestProof(event)
				if number == 17 {
					old := updateEventTestRead(t, f.cell.path(updateEventTestReceipt))
					changed := updateEventTestDigest([]byte("other well-formed orphan receipt"))
					proof.Body = bytes.Replace(f.body, old, []byte(changed), 1)
				}
				if bytes.Equal(f.body, proof.Body) {
					t.Fatal("conflicting body fixture equals the independently derived body")
				}
				f.seedProof(t, event, progressTestLine(event), proposed, proof)
				reader := updateEventTestReader(t, f.cell, false, nil)
				f.assertHold(t, f.updateStore, f.key, number, reader, receipt)
			})
		}
	}
}

func TestUpdateEventContinuationComplete(t *testing.T) {
	for _, row := range []struct {
		complete, request uint64
	}{{17, 17}, {18, 18}, {18, 17}} {
		t.Run(fmt.Sprintf("%d/request_%d", row.complete, row.request), func(t *testing.T) {
			f := newUpdateEventTestFixture(t, row.complete, update.HandoffCommitted)
			f.close(t)
			updateEventTestChild(t, f.cell, row.complete, "pass", "command")
			store := updateEventTestOpen(t, f.cell).store
			before := updateHoldTree(t, f.cell)
			publication, journal := syncUpdateStoreDirectory, syncUpdateJournalDirectory
			defer func() { syncUpdateStoreDirectory, syncUpdateJournalDirectory = publication, journal }()
			var eventPublishes, settles int
			syncUpdateStoreDirectory = func(dir string) error {
				if dir == f.dir {
					eventPublishes++
				}
				return publication(dir)
			}
			syncUpdateJournalDirectory = func(dir string) error {
				switch dir {
				case f.dir:
					eventPublishes++
				case f.cell.path("journal"):
					settles++
				}
				return journal(dir)
			}
			updateHoldCheck(t, store.continueUpdateProgress(t.Context(), f.key, row.request, nil, updateEvidenceReader{}, nil))
			if settles == 0 || eventPublishes != 0 {
				t.Fatalf("completed event must settle without reentering publication (settles %d, publications %d)", settles, eventPublishes)
			}
			updateHoldUnchanged(t, f.cell, before)
		})
	}
}

func TestUpdateEventContinuationFence(t *testing.T) {
	for _, number := range []uint64{17, 18} {
		for _, name := range []string{"missing", "changed_time", "unreadable"} {
			t.Run(fmt.Sprintf("%d/%s", number, name), func(t *testing.T) {
				f := newUpdateEventTestFixture(t, number, update.HandoffCommitted)
				var landing *updateLandingPublicationReceipt
				if number == 18 {
					landing = updateEventTestSettleLanding(t, f.updateStore, f.key)
				}
				f.seedProof(t, f.events[number-1], progressTestLine(f.events[number-1]), false,
					updateProgressProof{Version: 1, Event: f.events[number-1].link.id, Kind: update.ProgressEvidenceKind(int(number)),
						Subject: updateProgressProofSubject(f.events[number-1], int(number)), Body: f.body})
				path := f.cell.path("journal", "maintenance.json")
				switch name {
				case "missing":
					updateHoldCheck(t, os.Remove(path))
				case "unreadable":
					updateHoldCheck(t, os.Chmod(path, 0o644))
				case "changed_time":
					changed := f.preparation.Fence
					changed.Since = changed.Since.Add(time.Nanosecond)
					updateHoldCheck(t, os.WriteFile(path, updateMaintenanceBytes(changed), 0o600))
				}
				oldSync := syncFile
				defer func() { syncFile = oldSync }()
				reads, effects := 0, 0
				reader := updateEventTestReader(t, f.cell, false, func(*update.HandoffSelection) { reads++ })
				syncFile = func(file *os.File) error {
					effects++
					return oldSync(file)
				}
				before := updateHoldTree(t, f.cell)
				survivor := f.image(t, number)
				watch, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
				updateHoldCheck(t, err)
				defer func() { updateHoldCheck(t, unix.Close(watch)) }()
				_, err = unix.InotifyAddWatch(watch, f.path("proof", int(number)), unix.IN_OPEN)
				updateHoldCheck(t, err)
				err = f.continueUpdateProgress(t.Context(), f.key, number, nil, reader, landing)
				var events [4096]byte
				orphanOpen, readErr := unix.Read(watch, events[:])
				if err == nil || (name == "missing") != errors.Is(err, errUpdateEventNeedsFence) || effects != 0 || reads != 0 ||
					orphanOpen > 0 || !errors.Is(readErr, unix.EAGAIN) {
					t.Fatalf("fence step did not precede settlement and selection (selection reads %d, effects %d, orphan open %t)", reads, effects, orphanOpen > 0)
				}
				updateHoldUnchanged(t, f.cell, before)
				syncFile = oldSync
				switch name {
				case "missing":
					updateHoldCheck(t, f.publishUpdateMaintenance(t.Context(), f.preparation, updateLogObserve(t, f.cell)))
				case "unreadable":
					updateHoldCheck(t, os.Chmod(path, 0o600))
				case "changed_time":
					updateHoldCheck(t, os.WriteFile(path, updateMaintenanceBytes(f.preparation.Fence), 0o600))
				}
				updateHoldCheck(t, f.continueUpdateProgress(t.Context(), f.key, number, nil, reader, landing))
				if reads == 0 {
					t.Fatal("restored fence continued without a new selection observation")
				}
				final := f.image(t, number)
				assertUpdateEventTestSurvivors(t, survivor, final)
				f.assertCompletion(t, number, final)
			})
		}
	}
}

func TestUpdateEventContinuationDirection(t *testing.T) {
	for _, row := range []struct {
		name    string
		meaning update.HandoffMeaning
	}{{"staged", update.HandoffOwnStaged}, {"activating", update.HandoffActivating}, {"faulted", update.HandoffFaulted}} {
		for _, proposed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/proposed=%t", row.name, proposed), func(t *testing.T) {
				f := newUpdateEventTestFixture(t, 17, row.meaning)
				event := f.events[16]
				f.seed(t, event, progressTestLine(event), proposed)
				reader := updateEventTestReader(t, f.cell, false, nil)
				f.assertHold(t, f.updateStore, f.key, 17, reader, nil)
				ctx := t.Context()
				subject := event.subject
				seen, log, err := f.cell.settleUpdateProgress(ctx, f.hold, updateLogObserve(t, f.cell), subject, &f.updateStore)
				updateHoldCheck(t, err)
				scan, ok := updateTxnScan(subject, seen.progress)
				if !ok || scan.head.revision != 16 {
					t.Fatal("the direction fixture must settle through health verification")
				}
				if _, _, err := f.readUpdateEventSelection(ctx, nil, reader, f.dir, f.preparation, f.plan, subject, seen, log, scan); err == nil {
					t.Fatal("noncommitted selection crossed the committed direction check")
				}
			})
		}
	}
}

func TestUpdateEventContinuationPredecessor(t *testing.T) {
	for _, name := range []string{"clean_16_requested_18", "orphan_18_without_17", "proposed_18_without_17", "wrong_predecessor", "repeated_identity", "conflicting_successor", "unexplained_torn_suffix"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateEventTestFixture(t, 17, update.HandoffCommitted)
			number := uint64(17)
			reader := updateEventTestReader(t, f.cell, false, nil)
			event := f.events[16]
			proof := progressTestProof(event)
			proof.Body = f.body
			line := progressTestLine(event)
			switch name {
			case "clean_16_requested_18":
				number = 18
				reader = updateEventTestReader(t, f.cell, false, func(*update.HandoffSelection) {
					t.Fatal("a gap before the requested event reached selection")
				})
			case "orphan_18_without_17", "proposed_18_without_17":
				number = 18
				event = f.events[17]
				f.seed(t, event, progressTestLine(event), name == "proposed_18_without_17")
			case "wrong_predecessor":
				event.previous.id = "different-predecessor"
				f.seedProof(t, event, line, true, proof)
			case "repeated_identity":
				event.link.id = f.events[13].link.id
				proof.Event = event.link.id
				f.seedProof(t, event, line, true, proof)
			case "conflicting_successor":
				f.seedProof(t, event, line, true, proof)
				f.seed(t, f.events[17], progressTestLine(f.events[17]), true)
			case "unexplained_torn_suffix":
				f.seedProof(t, event, line, true, proof)
				repairSeed(t, f.cell, f.prefix+" "+line[:len(line)/2])
				if parsed := updateLogObserve(t, f.cell); !parsed.tornTail {
					t.Fatal("fixture did not create a torn journal suffix")
				}
			}
			f.assertHold(t, f.updateStore, f.key, number, reader, nil)
		})
	}
}

func TestUpdateEventContinuationRange(t *testing.T) {
	f := newUpdateEventTestFixture(t, 17, update.HandoffOwnStaged)
	log := updateLogObserve(t, f.cell)
	for i := 13; i <= 16; i++ {
		updateHoldCheck(t, os.Remove(f.path("proof", i)))
		updateHoldCheck(t, os.Remove(f.path("event", i)))
	}
	updateHoldCheck(t, os.Remove(f.cell.updateRecordPath(f.key.operation)))
	repairSeed(t, f.cell, f.open+strings.Join(log.lines[:12], ""))
	f.seed(t, f.events[12], progressTestLine(f.events[12]), false)
	f.close(t)
	fresh := updateEventTestOpen(t, f.cell).store
	before := updateHoldTree(t, f.cell)
	fileSync := syncFile
	defer func() { syncFile = fileSync }()
	syncs := 0
	syncFile = func(file *os.File) error {
		syncs++
		return fileSync(file)
	}
	reader := updateEventTestReader(t, f.cell, false, func(*update.HandoffSelection) {
		t.Fatal("range refusal reread selection")
	})
	numbers := []uint64{19, ^uint64(0)}
	for number := uint64(0); number <= 16; number++ {
		numbers = append(numbers, number)
	}
	for _, number := range numbers {
		if err := fresh.continueUpdateProgress(t.Context(), f.key, number, nil, reader, nil); err == nil || syncs != 0 {
			t.Fatalf("out-of-range event %d reached settlement or continued", number)
		}
	}
	syncFile = fileSync
	reader = updateEventTestReader(t, f.cell, false, nil)
	f.assertHold(t, fresh, f.key, 17, reader, nil)
	f.assertHold(t, fresh, f.key, 18, reader, nil)
	observed := fresh.readUpdateEvidence(t.Context(), nil, reader)
	expectUpdateEvidenceReason(t, observed, updateEvidenceComplete)
	updateTxnWant(t, updateTxnEvaluate(observed.input, observed.observer), updateTxnAbort, updateMigrating, updateTxnSelectedSource)
	updateHoldUnchanged(t, f.cell, before)
}

func TestUpdateEventContinuationLostCompleteRecord(t *testing.T) {
	for _, number := range []uint64{17, 18} {
		t.Run(strconv.FormatUint(number, 10), func(t *testing.T) {
			f := newUpdateEventTestFixture(t, number, update.HandoffCommitted)
			f.close(t)
			updateEventTestChild(t, f.cell, number, "permanent_record_loss", "command")
			fresh := updateEventTestOpen(t, f.cell).store
			if len(updateLogObserve(t, f.cell).lines) != int(number) {
				t.Fatal("fixture lost the line that names the missing event")
			}
			f.assertHold(t, fresh, f.key, number, updateEventTestReader(t, f.cell, false, nil), nil)
		})
	}
}

func TestUpdateEventContinuationLanding(t *testing.T) {
	rows := map[string]func(*testing.T, updateEventTestFixture, *updateLandingPublicationReceipt) *updateLandingPublicationReceipt{
		"missing_receipt": func(_ *testing.T, _ updateEventTestFixture, _ *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			return nil
		},
		"missing_proof": func(_ *testing.T, _ updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			receipt.proof = nil
			return receipt
		},
		"foreign_receipt_hold": func(_ *testing.T, _ updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			receipt.hold = new(UpdateHold)
			return receipt
		},
		"foreign_proof_hold": func(_ *testing.T, _ updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			receipt.proof.hold = new(UpdateHold)
			return receipt
		},
		"exchanged_names": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			root, source := f.land.places[0], f.land.places[1]
			displaced := filepath.Join(f.cell.cfg.Root, "retained-test-pg")
			updateHoldCheck(t, os.Rename(root, displaced))
			updateHoldCheck(t, os.Rename(source, root))
			updateHoldCheck(t, os.Rename(displaced, source))
			return receipt
		},
		"root_new_inode": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			updateEventReplaceTree(t, f.land.places[0], updateLandNewPayload)
			return receipt
		},
		"source_new_inode": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			updateEventReplaceTree(t, f.land.places[1], updateLandOldPayload)
			return receipt
		},
		"manifest_only": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			updateHoldCheck(t, os.Remove(f.cell.path("journal", "updates", updateReferenceName)))
			return receipt
		},
		"reference_only": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			raw := updateEventTestRead(t, filepath.Join(f.dir, "copy", "manifest.json"))
			updateHoldCheck(t, os.WriteFile(f.cell.path("manifest.json"), raw, 0o600))
			return receipt
		},
		"copied_manifest_unreadable": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			updateHoldCheck(t, os.Remove(filepath.Join(f.dir, "copy", "manifest.json")))
			return receipt
		},
		"different_valid_ticket": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			other := f.land.ticket
			other.Target.ServerVersion += " replacement"
			raw, err := other.Canonical()
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updateMoveTicketName), raw, 0o600))
			return receipt
		},
		"noncanonical_ticket_byte": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			raw := bytes.Replace(f.land.ticketBytes, []byte(`"Version":1`), []byte(`"Version":2`), 1)
			if bytes.Equal(raw, f.land.ticketBytes) {
				t.Fatal("ticket fixture did not change")
			}
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updateMoveTicketName), raw, 0o600))
			return receipt
		},
		"unreadable_ticket": func(t *testing.T, f updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			path := filepath.Join(f.dir, updateMoveTicketName)
			updateHoldCheck(t, os.Rename(path, path+".displaced"))
			updateHoldCheck(t, os.Mkdir(path, 0o700))
			return receipt
		},
		"different_ticket_commitment": func(_ *testing.T, _ updateEventTestFixture, receipt *updateLandingPublicationReceipt) *updateLandingPublicationReceipt {
			receipt.ticket = updateEventTestDigest([]byte("other ticket"))
			return receipt
		},
	}
	for name, change := range rows {
		t.Run(name, func(t *testing.T) {
			f := newUpdateEventTestFixture(t, 18, update.HandoffCommitted)
			receipt := updateEventTestSettleLanding(t, f.updateStore, f.key)
			receipt = change(t, f, receipt)
			f.assertHold(t, f.updateStore, f.key, 18, updateEventTestReader(t, f.cell, false, nil), receipt)
		})
	}
	t.Run("earlier_hold", func(t *testing.T) {
		f := newUpdateEventTestFixture(t, 18, update.HandoffCommitted)
		prior := updateEventTestSettleLanding(t, f.updateStore, f.key)
		f.close(t)
		fresh := updateEventTestOpen(t, f.cell).store
		prior.hold = fresh.hold
		f.assertHold(t, fresh, f.key, 18, updateEventTestReader(t, f.cell, false, nil), prior)
	})
	t.Run("different_target_commitment", func(t *testing.T) {
		f := newUpdateEventTestFixture(t, 18, update.HandoffCommitted)
		receipt := updateEventTestSettleLanding(t, f.updateStore, f.key)
		landing := updateLandingBinding{
			binding: f.landedBinding(t), target: updateEventTestDigest([]byte("other target")),
		}
		before := updateHoldTree(t, f.cell)
		if _, _, err := f.readUpdateEventLanding(t.Context(), f.dir, f.preparation, f.plan, receipt, landing); err == nil {
			t.Fatal("landing accepted a different independent target commitment")
		}
		updateHoldUnchanged(t, f.cell, before)
	})
}

func updateEventReplaceTree(t *testing.T, path, payload string) {
	t.Helper()
	displaced := path + ".displaced"
	updateHoldCheck(t, os.Rename(path, displaced))
	updateLandFixtureTree(t, path, payload)
	updateLandFixtureControl(t, path, payload)
	for _, name := range []string{"payload", "global/pg_control"} {
		if !bytes.Equal(updateEventTestRead(t, filepath.Join(path, name)), updateEventTestRead(t, filepath.Join(displaced, name))) {
			t.Fatal("database identity fixture changed file contents")
		}
	}
}

func TestUpdateEventContinuationLandingVisibleBeforeSync(t *testing.T) {
	f := newUpdateEventTestFixture(t, 18, update.HandoffCommitted)
	ctx := t.Context()
	original := updateEventTestRead(t, filepath.Join(f.dir, "copy", "manifest.json"))
	landing := updateLandingBinding{
		binding: f.landedBinding(t), target: updateEventTestReadHandoff(t, f.cell).Current.Target.Binding,
	}
	reader := updateEventTestReader(t, f.cell, false, nil)
	f.assertHold(t, f.updateStore, f.key, 18, reader, nil)
	proof, err := f.landUpdateData(ctx, f.land.ticket, updateLandFixtureInventory, updateLandHooks{})
	updateHoldCheck(t, err)
	updateHoldCheck(t, f.publishUpdateManifest(ctx, f.land.ticket, proof, original, updateLandHooks{}))
	interrupted := false
	err = f.publishUpdateReference(ctx, f.land.ticket, proof, original, f.plan.updateReferenceSource(), f.preparation, landing, updateLandHooks{
		apply: func(effect string, run func() error) error {
			err := run()
			if err == nil && effect == "record-rename" {
				interrupted = true
				return errors.New("acknowledgment lost after reference rename")
			}
			return err
		},
	})
	if err == nil || !interrupted {
		t.Fatal("fixture did not interrupt the reference publication after rename")
	}
	f.close(t)
	fresh := updateEventTestOpen(t, f.cell).store
	_, err = fresh.landUpdateData(ctx, f.land.ticket, updateLandFixtureInventory, updateLandHooks{})
	updateHoldCheck(t, err)
	names, err := fresh.readUpdateLandingNames(ctx, f.land.ticket, original, f.plan.updateReferenceSource(), f.preparation, landing)
	updateHoldCheck(t, err)
	if names != updateNamesComplete {
		t.Fatal("fixture lacks the visible but unsettled pair of publications")
	}
	f.assertHold(t, fresh, f.key, 18, reader, nil)
	receipt := updateEventTestSettleLanding(t, fresh, f.key)
	updateHoldCheck(t, fresh.continueUpdateProgress(ctx, f.key, 18, nil, reader, receipt))
	f.assertCompletion(t, 18, f.image(t, 18))
}

func TestUpdateEventContinuationAssociation(t *testing.T) {
	for _, name := range []string{"installation_key", "operation_key", "generation_key", "preparation", "installation_hold", "operation_hold", "cold_hold"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateEventTestFixture(t, 17, update.HandoffCommitted)
			other := newUpdateEventTestFixture(t, 17, update.HandoffCommitted)
			store, key := f.updateStore, f.key
			reader := updateEventTestReader(t, f.cell, false, func(*update.HandoffSelection) {
				t.Fatal("foreign operation evidence reached the selection reader")
			})
			switch name {
			case "installation_key":
				key.installation = "lc_qrstuvwxyzabcdef"
			case "operation_key":
				key.operation = other.key.operation
			case "generation_key":
				key.generation++
			case "preparation":
				raw := updateEventTestRead(t, filepath.Join(other.dir, updatePreparationName))
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updatePreparationName), raw, 0o600))
			case "installation_hold":
				store.installation = other.marker
			case "operation_hold":
				store.hold = other.hold
			case "cold_hold":
				cold := *store.cold
				cold.hold = other.hold
				store.cold = &cold
			}
			f.assertHold(t, store, key, 17, reader, nil)
		})
	}
}

func TestUpdateEventContinuationLosesHold(t *testing.T) {
	for _, name := range []string{"installation", "pair", "host", "starting/pair", "starting/host"} {
		for _, cut := range []string{"before_settlement", "after_selection", "at_append"} {
			held, starting := strings.CutPrefix(name, "starting/")
			if starting && cut == "before_settlement" {
				continue // The stricter rows below compare the whole tree.
			}
			t.Run(name+"/"+cut, func(t *testing.T) {
				f := newUpdateEventTestFixture(t, 17, update.HandoffCommitted)
				store, host := f.updateStore, f.land.host
				if starting {
					f.close(t)
					store, host = startingUpdateTestStore(t, f.updateStore, nil, false)
				}
				oldSync := syncFile
				defer func() { syncFile = oldSync }()
				lost := false
				loseHold := func() {
					if lost {
						return
					}
					lost = true
					switch held {
					case "installation":
						updateHoldCheck(t, f.marker.Close())
					case "pair":
						updateHoldCheck(t, store.hold.Close())
					case "host":
						updateHoldCheck(t, host.Close())
					}
				}
				reader := updateEventTestReader(t, f.cell, false, nil)
				switch cut {
				case "before_settlement":
					loseHold()
				case "after_selection":
					original := reader.revision
					readings := 0
					reader.revision = func(ctx context.Context) (uint64, bool) {
						revision, ok := original(ctx)
						readings++
						if readings == 2 {
							loseHold()
						}
						return revision, ok
					}
				case "at_append":
					syncFile = func(file *os.File) error {
						if filepath.Dir(file.Name()) == f.dir {
							loseHold()
						}
						return oldSync(file)
					}
				}
				if err := store.continueUpdateProgress(t.Context(), f.key, 17, nil, reader, nil); err == nil || !lost {
					t.Fatalf("continuation did not refuse the lost %s hold at %s", name, cut)
				}
				image := f.image(t, 17)
				if image.log != f.prefix || image.proof != nil || image.event != nil {
					t.Fatal("continuation published after losing a required hold")
				}
			})
		}
	}
	for _, name := range []string{"pair", "host"} {
		t.Run("starting/"+name+"/before_settlement", func(t *testing.T) {
			f := newUpdateEventTestFixture(t, 17, update.HandoffCommitted)
			f.close(t)
			store, host := startingUpdateTestStore(t, f.updateStore, nil, false)
			ctx := t.Context()
			before := updateHoldTree(t, f.cell)
			if name == "pair" {
				updateHoldCheck(t, store.hold.Close())
			} else {
				updateHoldCheck(t, host.Close())
			}
			err := store.continueUpdateProgress(ctx, f.key, 17, nil, updateEventTestReader(t, f.cell, false, nil), nil)
			if err != errUpdateStoreScope || store.hold.RevalidatePair(ctx, f.cell.cfg.Root) == nil {
				t.Fatalf("continuation did not refuse and invalidate the lost starting %s hold: %v", name, err)
			}
			updateHoldUnchanged(t, f.cell, before)
		})
	}
}
