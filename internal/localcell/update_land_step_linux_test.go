//go:build linux

package localcell

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateLandingStepFixture struct {
	*updateTicketFixture
	read               func() (updateTxnSelection, error)
	original, manifest []byte
	prior, reference   []byte
	journal, head16    []byte
	oldDB, newDB       os.FileInfo
}

type updateLandingStepOptions struct {
	prior, saveHead16 bool
	editManifest      func(*Manifest)
	issueTicket       func(*testing.T, *updateTicketFixture)
	selection         update.HandoffMeaning
}

var updateLandingStepTarget = update.ManifestTuple{
	PostgreSQLVersion: updateTicketVersions[0], ServerVersion: updateTicketVersions[1], WorkerVersion: updateTicketVersions[2],
	LastVerifiedSchemaVersion: 71,
}

var updateLandingStepEffects = slices.Concat(updateLandEffectOrder, updateManifestPublishEffects, updateManifestPublishEffects)

func newUpdateLandingStepFixture(t *testing.T, options updateLandingStepOptions) *updateLandingStepFixture {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("a private update store requires a nonroot owner")
	}
	const installation = "copy-installation"
	f := &updateLandingStepFixture{}
	var cell *Cell
	var earlier updateStore
	if options.prior {
		cell, _ = unitCell(t)
		writeUpdateBarrierPG(t, cell)
		writeUpdateStoreFixtureOwner(t, cell, installation)
		for _, name := range []string{updateHoldOwnerFile, updateHoldRunFile, updateHoldHostFile} {
			updateHoldCheck(t, os.WriteFile(cell.path(name), nil, 0o600))
		}
		earlier = openUpdateStoreFixture(t, cell)
		_, err := earlier.spendUpdateGeneration(t.Context(), 0)
		updateHoldCheck(t, err)
		updateHoldCheck(t, earlier.hold.Close())
	}
	copyFixture := newUpdateCopyTestFixture(t, cell, updateCopyTestWorking, func(prep *updatePreparationInput) {
		prep.plan.SchemaTo.Core++
		prep.plan.Migration = updatePlanMigration{Digest: strings.Repeat("c", 64)}
		if !options.prior {
			prep.Initial.Lineage, prep.Initial.Data = update.FirstReference(installation, prep.plan.SourceGeneration, prep.plan.SourceReceipt)
			return
		}
		binding := update.Binding{
			Intent: "previous-intent", Installation: installation, Operation: updateReferenceTestPrior,
			Generation: 2, HealthLink: "previous-health", HealthRevision: 16,
			HealthProof: update.Digest([]byte("previous-proof")), CandidateData: prep.Initial.Data,
		}
		prep.plan.SourceBinding = &binding
		f.prior = updateManifestTestJSON(t, updateReferenceRecord{
			Scope: prep.Initial.Scope, Operation: binding.Operation, Generation: int(binding.Generation),
			Lineage: prep.Initial.Lineage, Data: prep.Initial.Data, Binding: binding,
		})
		updateReferenceTestWrite(t, earlier, updateReferenceName, f.prior)
		prep.journal = makeUpdatePlanJournal(&prep.plan, prep.updatePreparation, 0)
	})
	original := updateManifestTestOriginal(installation)
	if options.editManifest != nil {
		options.editManifest(&original)
	}
	f.original = updateManifestTestWriterBytes(t, original)
	updateHoldCheck(t, os.WriteFile(copyFixture.store.cell.path("manifest.json"), f.original, 0o600))
	var err error
	copyFixture.witness.plan, err = planUpdateCopy(t.Context(), copyFixture.store.cell, installation)
	updateHoldCheck(t, err)
	updateHoldCheck(t, copyFixture.store.copyUpdateCold(t.Context(), copyFixture.key, copyFixture.witness))
	witness := publishUpdateWitnessFixture(t, copyFixture)
	prep, plan, err := copyFixture.store.readUpdatePreparationSet(t.Context(), filepath.Dir(copyFixture.copyDir))
	updateHoldCheck(t, err)
	f.updateTicketFixture = &updateTicketFixture{
		updateCopyTestFixture: copyFixture, preparation: prep, plan: plan, witnessDigest: update.Digest(witness),
	}
	f.bind(t)
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.candidate(), "base", "100"), []byte("candidate has worked"), 0o600))
	f.seedSQL(t, update.SQLStart{
		Attempt: "attempt_aaaaaaaaaaaaaaaa", Birth: updateExitOldBoot + ":12", PID: 51, Started: 1700000001000000,
	}, 52, 160010)
	f.depart(t)
	// A ticket needs settled custody: the copied credentials are gone.
	updateHoldCheck(t, os.RemoveAll(filepath.Join(f.copyDir, "run")))
	if options.saveHead16 {
		f.progress(t, 16)
		f.head16, err = os.ReadFile(f.store.cell.path(repairLog))
		updateHoldCheck(t, err)
	}
	f.progress(t, 17)

	p := f.progressFixture(t)
	seen, _, err := p.cell.settleUpdateProgress(t.Context(), p.hold, updateLogObserve(t, p.cell), p.events[0].subject, &p.updateStore)
	updateHoldCheck(t, err)
	if seen.progress.head.revision != 17 {
		t.Fatal("fixture did not establish complete event 17")
	}
	evidence := updateEvidenceFixture{updateProgressFixture: *p, plan: plan}
	intent := plan.updatePlanIntent(prep)
	meaning := options.selection
	if meaning == 0 {
		meaning = update.HandoffCommitted
	}
	selection, ok := updateTxnAdmitSelection(intent.handoff, evidence.selection(meaning, false, seen))
	if !ok {
		t.Fatalf("fixture's selection %d did not admit", meaning)
	}
	f.read = func() (updateTxnSelection, error) { return selection, nil }

	f.manifest = updateManifestTestWriterBytes(t, updateManifestTestReplace(original, updateLandingStepTarget))
	f.reference = updateManifestTestJSON(t, updateReferenceRecord{
		Scope: prep.Initial.Scope, Operation: prep.OperationID, Generation: prep.Initial.Counter,
		Lineage: prep.Initial.Lineage, Data: prep.Data, Binding: evidence.referenceBinding(seen.progress.entries[15]),
	})
	f.journal, err = os.ReadFile(f.store.cell.path(repairLog))
	updateHoldCheck(t, err)
	f.oldDB = updateLandingStepStat(t, f.source())
	f.newDB = updateLandingStepStat(t, f.candidate())
	if options.issueTicket == nil {
		f.ready(t)
	} else {
		options.issueTicket(t, f.updateTicketFixture)
	}
	return f
}

func (f *updateLandingStepFixture) nextHold(t *testing.T) {
	t.Helper()
	f.updateCopyTestFixture.fresh(t)
	f.bind(t)
}

func (f *updateLandingStepFixture) retained() string {
	return filepath.Join(filepath.Dir(f.copyDir), "source", "pg")
}

func (f *updateLandingStepFixture) referencePath() string {
	return f.store.cell.path("journal", "updates", updateReferenceName)
}

func updateLandingStepStat(t *testing.T, path string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	updateHoldCheck(t, err)
	return info
}

func updateLandingStepSameFile(t *testing.T, path string, want os.FileInfo) {
	t.Helper()
	if !os.SameFile(updateLandingStepStat(t, path), want) {
		t.Fatalf("%s inode changed", filepath.Base(path))
	}
}

func updateLandingStepBytes(t *testing.T, path string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	if !bytes.Equal(got, want) {
		t.Fatalf("%s image differs", filepath.Base(path))
	}
}

func (f *updateLandingStepFixture) assertArrangement(t *testing.T, arrangement int) {
	t.Helper()
	places := [3][3]os.FileInfo{
		{f.oldDB, nil, f.newDB},
		{nil, f.oldDB, f.newDB},
		{f.newDB, f.oldDB, nil},
	}
	f.assertTrees(t, places[arrangement])
}

func (f *updateLandingStepFixture) assertTrees(t *testing.T, trees [3]os.FileInfo) {
	t.Helper()
	paths := [3]string{f.source(), f.retained(), f.candidate()}
	for index, want := range trees {
		if want == nil {
			updateReapAbsent(t, paths[index])
		} else {
			updateLandingStepSameFile(t, paths[index], want)
		}
	}
}

func (f *updateLandingStepFixture) assertReceipt(t *testing.T, receipt *updateLandingPublicationReceipt) {
	t.Helper()
	if receipt == nil || receipt.hold != f.store.hold || receipt.proof == nil || receipt.proof.hold != f.store.hold {
		t.Fatal("receipt did not name the holder that settled the landing")
	}
	raw, err := os.ReadFile(f.ticketPath())
	updateHoldCheck(t, err)
	ticket, err := update.ReadMoveTicket(raw)
	updateHoldCheck(t, err)
	if receipt.proof.ticket != ticket || receipt.ticket != update.Digest(raw) {
		t.Fatal("receipt did not name the durable ticket")
	}
	updateLandingStepSameFile(t, f.source(), receipt.proof.root)
	updateLandingStepSameFile(t, f.retained(), receipt.proof.source)
}

func (f *updateLandingStepFixture) finish(t *testing.T, want []string) *updateLandingPublicationReceipt {
	t.Helper()
	var trace []string
	return f.finishWithTrace(t, &trace, want)
}

func (f *updateLandingStepFixture) finishWithTrace(t *testing.T, trace *[]string, want []string) *updateLandingPublicationReceipt {
	t.Helper()
	receipt, err := f.store.landUpdateOperation(t.Context(), f.key, f.read, updateManifestTrace(trace))
	updateHoldCheck(t, err)
	updateLandAssertTrace(t, *trace, want)
	f.assertReceipt(t, receipt)
	f.assertPublished(t)
	return receipt
}

func (f *updateLandingStepFixture) assertPublished(t *testing.T) {
	t.Helper()
	f.assertArrangement(t, 2)
	updateLandingStepBytes(t, f.store.cell.path("manifest.json"), f.manifest)
	updateLandingStepBytes(t, f.referencePath(), f.reference)
	updateLandingStepBytes(t, f.store.cell.path(repairLog), f.journal)
}

func (f *updateLandingStepFixture) cut(t *testing.T, after int) (trace []string) {
	t.Helper()
	cut := new(int)
	defer func() {
		if stopped := recover(); stopped != cut {
			if stopped == nil {
				t.Fatalf("cut after effect %d was never exercised", after)
			}
			panic(stopped)
		}
	}()
	_, err := f.store.landUpdateOperation(t.Context(), f.key, f.read, updateLandHooks{apply: func(site string, run func() error) error {
		trace = append(trace, site)
		updateHoldCheck(t, run())
		if len(trace) == after {
			f.store.hold.failUpdatePublication(errors.New("cut"))
			panic(cut)
		}
		return nil
	}})
	t.Fatalf("landing returned before cut after effect %d: %v", after, err)
	return nil
}

func TestUpdateLandingStepUncut(t *testing.T) {
	f := newUpdateLandingStepFixture(t, updateLandingStepOptions{})
	first := f.finish(t, updateLandingStepEffects)
	manifest := updateLandingStepStat(t, f.store.cell.path("manifest.json"))
	reference := updateLandingStepStat(t, f.referencePath())
	f.nextHold(t)
	second := f.finish(t, slices.Concat(updateLandEffectOrder[6:], updateManifestSettleEffects, updateManifestSettleEffects))
	if second.hold == first.hold || second.proof == first.proof {
		t.Fatal("later holder reused the first holder's receipt")
	}
	updateLandingStepSameFile(t, f.store.cell.path("manifest.json"), manifest)
	updateLandingStepSameFile(t, f.referencePath(), reference)
}

func updateLandingStepRest(after int) []string {
	switch {
	case after <= 2:
		return slices.Concat(updateLandEffectOrder[1:], updateManifestPublishEffects, updateManifestPublishEffects)
	case after <= 5:
		return slices.Concat(updateLandEffectOrder[3:], updateManifestPublishEffects, updateManifestPublishEffects)
	case after <= 11:
		return slices.Concat(updateLandEffectOrder[6:], updateManifestPublishEffects, updateManifestPublishEffects)
	case after <= 13:
		return slices.Concat(updateLandEffectOrder[6:], updateManifestSettleEffects, updateManifestPublishEffects)
	case after <= 16:
		return slices.Concat(updateLandEffectOrder[6:], updateManifestSettleEffects, []string{"pending-remove", "pending-sync"}, updateManifestPublishEffects)
	default:
		return slices.Concat(updateLandEffectOrder[6:], updateManifestSettleEffects, updateManifestSettleEffects)
	}
}

func (f *updateLandingStepFixture) recoverCut(t *testing.T, after int, twice bool) {
	t.Helper()
	manifestPath := f.store.cell.path("manifest.json")
	referencePath := f.referencePath()
	originalManifest := updateLandingStepStat(t, manifestPath)
	var priorReference os.FileInfo
	if f.prior != nil {
		priorReference = updateLandingStepStat(t, referencePath)
	}
	trace := f.cut(t, after)
	updateLandAssertTrace(t, trace, updateLandingStepEffects[:after])
	f.assertArrangement(t, updateLandArrangementAfter(trace))
	updateLandingStepBytes(t, f.store.cell.path(repairLog), f.journal)
	rest := updateLandingStepRest(after)

	if after < 12 {
		updateLandingStepBytes(t, manifestPath, f.original)
		updateLandingStepSameFile(t, manifestPath, originalManifest)
	}
	if after < 17 {
		if f.prior == nil {
			updateReapAbsent(t, referencePath)
		} else {
			updateLandingStepBytes(t, referencePath, f.prior)
			updateLandingStepSameFile(t, referencePath, priorReference)
		}
	}
	pendingManifest, err := filepath.Glob(f.store.cell.path(".pending-*"))
	updateHoldCheck(t, err)
	wantPending := 0
	if after >= 9 && after <= 11 {
		wantPending = 1
	}
	if len(pendingManifest) != wantPending {
		t.Fatalf("cut left %d pending manifest names, want %d", len(pendingManifest), wantPending)
	}
	f.nextHold(t)
	if twice {
		switch after {
		case 4:
			updateLandAssertTrace(t, f.cut(t, 1), rest[:1])
			f.assertArrangement(t, 1)
		case 16:
			// Cut after the reference rename while its directory sync is still due.
			n := len(rest) - 1
			updateLandAssertTrace(t, f.cut(t, n), rest[:n])
			after, rest = 17, updateLandingStepRest(17)
			f.assertArrangement(t, 2)
		default:
			t.Fatal("fixture has no second cut for this row")
		}
		updateLandingStepBytes(t, f.store.cell.path(repairLog), f.journal)
		f.nextHold(t)
	}
	var manifest, reference os.FileInfo
	if after >= 12 {
		updateLandingStepBytes(t, manifestPath, f.manifest)
		manifest = updateLandingStepStat(t, manifestPath)
	}
	if after >= 17 {
		updateLandingStepBytes(t, referencePath, f.reference)
		reference = updateLandingStepStat(t, referencePath)
		if priorReference != nil && os.SameFile(reference, priorReference) {
			t.Fatal("reference rename retained the prior inode")
		}
	}
	var pending os.FileInfo
	if wantPending == 1 {
		pending = updateLandingStepStat(t, pendingManifest[0])
	}
	f.finish(t, rest)
	if manifest != nil {
		updateLandingStepSameFile(t, manifestPath, manifest)
	}
	if reference != nil {
		updateLandingStepSameFile(t, referencePath, reference)
	}
	if pending != nil {
		updateLandingStepSameFile(t, pendingManifest[0], pending)
	}
}

func TestUpdateLandingStepCuts(t *testing.T) {
	for after := 1; after <= 18; after++ {
		t.Run(fmt.Sprintf("after_%02d", after), func(t *testing.T) {
			newUpdateLandingStepFixture(t, updateLandingStepOptions{}).recoverCut(t, after, false)
		})
	}
	for _, after := range []int{4, 16} {
		t.Run(fmt.Sprintf("double_after_%02d", after), func(t *testing.T) {
			newUpdateLandingStepFixture(t, updateLandingStepOptions{}).recoverCut(t, after, true)
		})
	}
	for _, after := range []int{16, 17} {
		t.Run(fmt.Sprintf("prior_reference_after_%02d", after), func(t *testing.T) {
			f := newUpdateLandingStepFixture(t, updateLandingStepOptions{prior: true})
			f.recoverCut(t, after, false)
		})
	}
}

func TestUpdateLandingStepEqualImage(t *testing.T) {
	f := newUpdateLandingStepFixture(t, updateLandingStepOptions{editManifest: func(m *Manifest) {
		*m = updateManifestTestReplace(*m, updateLandingStepTarget)
	}})
	path := f.store.cell.path("manifest.json")
	updateLandingStepBytes(t, path, f.manifest)
	manifest := updateLandingStepStat(t, path)
	f.finish(t, slices.Concat(updateLandEffectOrder, updateManifestSettleEffects, updateManifestPublishEffects))
	updateLandingStepSameFile(t, path, manifest)
}

func TestUpdateLandingStepUnacknowledged(t *testing.T) {
	f := newUpdateLandingStepFixture(t, updateLandingStepOptions{})
	want := updateLandingStepEffects
	var trace []string
	hooks := updateLandHooks{apply: func(site string, run func() error) error {
		trace = append(trace, site)
		if err := run(); err != nil {
			return err
		}
		if len(trace) == len(want) && site == "directory-sync" {
			return errors.New("final reference sync was unacknowledged")
		}
		return nil
	}}
	receipt, err := f.store.landUpdateOperation(t.Context(), f.key, f.read, hooks)
	updateLandAssertTrace(t, trace, want)
	f.assertPublished(t)
	if receipt != nil {
		t.Fatal("unacknowledged publication returned a receipt")
	}
	if !errors.Is(err, errUpdateStoreRecord) {
		t.Fatalf("unacknowledged publication returned %v", err)
	}
	receipt, err = f.store.landUpdateOperation(t.Context(), f.key, f.read, updateManifestRejectEffects(t))
	if receipt != nil || err == nil {
		t.Fatal("same holder could continue after the unacknowledged publication")
	}
}

func TestUpdateLandingStepSettlesTicketBeforeMove(t *testing.T) {
	f := newUpdateLandingStepFixture(t, updateLandingStepOptions{issueTicket: func(t *testing.T, f *updateTicketFixture) {
		var trace []string
		restore := afterUpdateTicketTestEffect(t, func(site string) error {
			trace = append(trace, site)
			if site == "record-rename" {
				return errors.New("cut after ticket rename")
			}
			return nil
		})
		defer restore()
		if ticket, err := f.prepare(t); err != errUpdateTicketUnreadable || ticket != (update.MoveTicket{}) {
			t.Fatalf("ticket publication did not report the interrupted rename: %v", err)
		}
		start := slices.Index(trace, "record-create")
		if start < 0 {
			t.Fatal("ticket publication never began")
		}
		updateLandAssertTrace(t, trace[start:], updateManifestPublishEffects[:4])
	}})
	f.assertArrangement(t, 0)
	ticket := updateLandingStepStat(t, f.ticketPath())
	f.nextHold(t)
	var trace []string
	restore := afterUpdateTicketTestEffect(t, func(site string) error {
		trace = append(trace, site)
		return nil
	})
	defer restore()
	f.finishWithTrace(t, &trace, slices.Concat(updateManifestSettleEffects, updateLandingStepEffects))
	updateLandingStepSameFile(t, f.ticketPath(), ticket)
}

func TestUpdateLandingStepAfterTicket(t *testing.T) {
	t.Run("evidence_removed", func(t *testing.T) {
		f := newUpdateLandingStepFixture(t, updateLandingStepOptions{})
		for _, path := range []string{
			filepath.Join(f.copyDir, checkpointInventoryName), filepath.Join(f.copyDir, checkpointWitnessName),
			f.targetPath(), f.finalPath(),
		} {
			updateHoldCheck(t, os.Remove(path))
		}
		f.nextHold(t)
		f.finish(t, updateLandingStepEffects)
	})
	t.Run("old_relation_changed", func(t *testing.T) {
		f := newUpdateLandingStepFixture(t, updateLandingStepOptions{})
		checkRelation := (updateLandingDamage{member: "base/100"}).apply(t, f.source())
		f.nextHold(t)
		receipt := f.finish(t, updateLandingStepEffects)
		if !receipt.proof.oldDiffers {
			t.Fatal("receipt lost the old database difference")
		}
		checkRelation(f.retained())
	})
}

func assertUpdateLandingStepRefused(t *testing.T, receipt *updateLandingPublicationReceipt, err, want error, trace []string) {
	t.Helper()
	if receipt != nil || err == nil || want != nil && !errors.Is(err, want) {
		t.Fatalf("landing refusal: receipt present = %t, error = %v, expected refusal cause = %v", receipt != nil, err, want)
	}
	updateLandAssertTrace(t, trace, nil)
}

func TestUpdateLandingStepHead(t *testing.T) {
	for _, row := range []struct {
		name   string
		head16 bool
	}{
		{name: "before_commit", head16: true},
		{name: "after_landing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateLandingStepFixture(t, updateLandingStepOptions{saveHead16: row.head16})
			arrangement := 0
			journal := f.head16
			if row.head16 {
				p := f.progressFixture(t)
				repairSeed(t, p.cell, string(journal))
				updateHoldCheck(t, os.Remove(p.path("event", 17)))
				updateHoldCheck(t, os.Remove(p.path("proof", 17)))
			} else {
				f.finish(t, updateLandingStepEffects)
				f.progress(t, 18)
				var err error
				journal, err = os.ReadFile(f.store.cell.path(repairLog))
				updateHoldCheck(t, err)
				arrangement = 2
			}
			f.nextHold(t)
			var calls int
			var trace []string
			read := func() (updateTxnSelection, error) {
				calls++
				return f.read()
			}
			receipt, err := f.store.landUpdateOperation(t.Context(), f.key, read, updateManifestTrace(&trace))
			if calls != 0 {
				t.Fatalf("selection read %d times at the wrong complete head", calls)
			}
			assertUpdateLandingStepRefused(t, receipt, err, errUpdateProgress, trace)
			f.assertArrangement(t, arrangement)
			updateLandingStepBytes(t, f.store.cell.path(repairLog), journal)
		})
	}
}

func TestUpdateLandingStepEvent18Begun(t *testing.T) {
	for _, row := range []struct {
		name         string
		eventVisible bool
	}{
		{name: "proof_only"},
		{name: "proof_and_proposal", eventVisible: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateLandingStepFixture(t, updateLandingStepOptions{})
			f.finish(t, updateLandingStepEffects)
			p := f.progressFixture(t)
			event := p.events[17]
			ticket, err := os.ReadFile(f.ticketPath())
			updateHoldCheck(t, err)
			proof := progressTestProof(event)
			_, proof.Body = updateTicketProgressBody(18, update.Digest(ticket))
			p.seedProof(t, event, progressTestLine(event), row.eventVisible, proof)
			seen, err := p.observe(t)
			updateHoldCheck(t, err)
			if seen.progress.head.revision != 17 ||
				(row.eventVisible && seen.proposed.link != event.link) || (!row.eventVisible && seen.replay.number != 18) {
				t.Fatal("fixture did not leave a valid event-18 suffix at complete head 17")
			}
			proofPath, eventPath := p.path("proof", 18), p.path("event", 18)
			proofBytes, err := os.ReadFile(proofPath)
			updateHoldCheck(t, err)
			var eventBytes []byte
			if row.eventVisible {
				eventBytes, err = os.ReadFile(eventPath)
				updateHoldCheck(t, err)
			}
			f.nextHold(t)
			f.finish(t, slices.Concat(updateLandEffectOrder[6:], updateManifestSettleEffects, updateManifestSettleEffects))
			updateLandingStepBytes(t, proofPath, proofBytes)
			if row.eventVisible {
				updateLandingStepBytes(t, eventPath, eventBytes)
			} else {
				updateReapAbsent(t, eventPath)
			}
		})
	}
}

func TestUpdateLandingStepSelection(t *testing.T) {
	readError := errors.New("selection read failed")
	for _, row := range []struct {
		name    string
		meaning update.HandoffMeaning
		err     error
	}{
		{name: "nil_reader", err: errUpdateStoreRecord},
		{name: "committed_with_error", meaning: update.HandoffCommitted, err: readError},
		{name: "intent", meaning: update.HandoffActivating, err: errUpdateProgress},
		{name: "faulted", meaning: update.HandoffFaulted, err: errUpdateProgress},
		{name: "committed", meaning: update.HandoffCommitted},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateLandingStepFixture(t, updateLandingStepOptions{selection: row.meaning})
			var trace []string
			var calls, wantCalls int
			var read func() (updateTxnSelection, error)
			if row.meaning != 0 {
				wantCalls = 1
				read = func() (updateTxnSelection, error) {
					if len(trace) != 0 {
						t.Fatal("selection read followed a landing effect")
					}
					calls++
					selection, err := f.read()
					updateHoldCheck(t, err)
					if row.err == readError {
						return selection, readError
					}
					return selection, nil
				}
			}
			receipt, err := f.store.landUpdateOperation(t.Context(), f.key, read, updateManifestTrace(&trace))
			if calls != wantCalls {
				t.Fatalf("selection read %d times, want %d", calls, wantCalls)
			}
			if row.err == nil {
				updateHoldCheck(t, err)
				updateLandAssertTrace(t, trace, updateLandingStepEffects)
				f.assertReceipt(t, receipt)
				f.assertPublished(t)
				return
			}
			assertUpdateLandingStepRefused(t, receipt, err, row.err, trace)
			f.assertArrangement(t, 0)
		})
	}
}

func TestUpdateLandingStepRemovalMark(t *testing.T) {
	f := newUpdateLandingStepFixture(t, updateLandingStepOptions{})
	markPath := filepath.Join(f.source(), "PG_VERSION")
	updateHoldCheck(t, os.Remove(markPath))
	mark, err := f.store.cell.readUpdateMark(t.Context())
	updateHoldCheck(t, err)
	if mark != update.NextOther {
		t.Fatalf("fixture removal mark = %v, want NextOther", mark)
	}
	var trace []string
	receipt, err := f.store.landUpdateOperation(t.Context(), f.key, f.read, updateManifestTrace(&trace))
	assertUpdateLandingStepRefused(t, receipt, err, errUpdateLandScope, trace)
	f.assertArrangement(t, 0)
	updateReapAbsent(t, markPath)
}

func TestUpdateLandingStepImages(t *testing.T) {
	for _, row := range []struct {
		name      string
		copied    func(*Manifest)
		installed func(*testing.T, *updateLandingStepFixture)
		err       error
	}{
		{name: "installed_manifest_differs", err: errUpdateStoreRecord, installed: func(t *testing.T, f *updateLandingStepFixture) {
			m := updateManifestTestOriginal(f.store.scope.InstallationID)
			m.LastOperation = "different operation"
			updateHoldCheck(t, os.WriteFile(f.store.cell.path("manifest.json"), updateManifestTestWriterBytes(t, m), 0o600))
		}},
		{name: "copied_schema_ahead", err: fixedCause("update_manifest_last_verified_schema_version"), copied: func(m *Manifest) {
			m.LastVerifiedSchemaVersion = 72
		}},
		{name: "foreign_reference_binding", err: errUpdateReferenceImage, installed: func(t *testing.T, f *updateLandingStepFixture) {
			var record updateReferenceRecord
			updateHoldCheck(t, json.Unmarshal(f.reference, &record))
			record.Binding.HealthLink = "foreign-health"
			updateReferenceTestWrite(t, f.store, updateReferenceName, record)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateLandingStepFixture(t, updateLandingStepOptions{editManifest: row.copied})
			if row.installed != nil {
				row.installed(t, f)
			}
			var trace []string
			receipt, err := f.store.landUpdateOperation(t.Context(), f.key, f.read, updateManifestTrace(&trace))
			if len(trace) != 0 {
				t.Errorf("image preflight reached filesystem effects %v", trace)
			}
			f.assertArrangement(t, 0)
			assertUpdateLandingStepRefused(t, receipt, err, row.err, trace)
		})
	}
}

func TestUpdateLandingStepSelectedDataLost(t *testing.T) {
	for _, row := range []string{"changed_selected_relation", "selected_tree_missing", "three_trees"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateLandingStepFixture(t, updateLandingStepOptions{})
			f.finish(t, updateLandingStepEffects)
			f.nextHold(t)
			trees := [3]os.FileInfo{f.newDB, f.oldDB, nil}
			var want error
			var checkRelation func(string)
			switch row {
			case "changed_selected_relation":
				checkRelation = (updateLandingDamage{member: "base/100"}).apply(t, f.source())
			case "selected_tree_missing":
				updateHoldCheck(t, os.RemoveAll(f.source()))
				trees[0] = nil
				want = errUpdateLandScope
			case "three_trees":
				updateHoldCheck(t, os.Mkdir(f.candidate(), 0o700))
				trees[2] = updateLandingStepStat(t, f.candidate())
			}
			var trace []string
			receipt, err := f.store.landUpdateOperation(t.Context(), f.key, f.read, updateManifestTrace(&trace))
			assertUpdateLandingStepRefused(t, receipt, err, want, trace)
			f.assertTrees(t, trees)
			if checkRelation != nil {
				checkRelation(f.source())
			}
		})
	}
}
