//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/run"
	"golang.org/x/sys/unix"
)

func TestCommandUpdateSpentStageRecords(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	ctx := t.Context()
	store := stageClaimTestNew(t)
	scope := updateCommandScope{store: &store, ctx: ctx}
	local := port.Local{WriteStageClaim: scope.writeCommandStageClaim, IssueStageTicket: scope.issueCommandStageTicket}

	claims := make([]update.StageClaim, 2)
	for i := range claims {
		claims[i] = stageClaimTestPrepare(t, &store, update.StageBuilder)
		if err := local.WriteStageClaim(ctx, claims[i]); err != nil {
			t.Fatalf("write builder claim %d: %v", i+1, err)
		}
	}
	issuer := stageClaimTestPrepare(t, &store, update.StageBuilder)
	observations := []update.StageObservation{
		{Object: claims[0].Object(), Kind: update.StageWhole, TicketKind: update.StageAbsent, Digest: update.Digest([]byte("first tree"))},
		{Object: claims[1].Object(), Kind: update.StagePartial, TicketKind: update.StageAbsent, Digest: update.Digest([]byte("second tree"))},
	}
	closedScope := updateCommandScope{store: &store, ctx: ctx, closed: true}
	closed := port.Local{WriteStageClaim: closedScope.writeCommandStageClaim, IssueStageTicket: closedScope.issueCommandStageTicket}
	t.Run("closed-write", func(t *testing.T) {
		before := updateHoldTree(t, store.cell)
		if err := closed.WriteStageClaim(ctx, issuer); err != errUpdateCommandUnavailable {
			t.Fatalf("closed claim writer returned %v", err)
		}
		updateHoldUnchanged(t, store.cell, before)
	})
	t.Run("closed-issue", func(t *testing.T) {
		before := updateHoldTree(t, store.cell)
		if err := closed.IssueStageTicket(ctx, claims[:1], observations[0]); err != errUpdateCommandUnavailable {
			t.Fatalf("closed ticket issuer returned %v", err)
		}
		updateHoldUnchanged(t, store.cell, before)
	})

	t.Run("issuer", func(t *testing.T) {
		for i, claim := range claims {
			member := stageClaimTestRead(t, store, claim)
			if !slices.Equal(member.Claims, []update.StageClaim{claim}) || member.Ticket != nil {
				t.Fatalf("builder claim %d was not stored exactly once", i+1)
			}
			if err := local.IssueStageTicket(ctx, []update.StageClaim{claim}, observations[i]); err != nil {
				t.Fatalf("issue ticket %d: %v", i+1, err)
			}
		}
		var firstID string
		for i, claim := range claims {
			member := stageClaimTestRead(t, store, claim)
			ticket := member.Ticket
			if ticket == nil || !ticket.Valid() || !slices.Equal(ticket.Claims, []update.StageClaim{claim}) ||
				!slices.Equal(member.Claims, ticket.Claims) || ticket.Operation != issuer.Operation ||
				ticket.Digest != observations[i].Digest || member.TicketDurable {
				t.Fatalf("ticket %d does not bind the given claim and observation to the issuing operation", i+1)
			}
			if ticket.ID == firstID {
				t.Fatal("both tickets used the same identifier")
			}
			firstID = ticket.ID
		}
	})
}

type realStageTargetFixture struct {
	cell       *Cell
	input      signedUpdateSwitchFixture
	directory  string
	clock      trust.Clock
	target     updateComponentSetIdentity
	generation string
}

func newRealStageTargetFixture(t *testing.T) realStageTargetFixture {
	t.Helper()
	return realStageTargetWithRow(t, false)
}

func realStageTargetWithRow(t *testing.T, staged bool) realStageTargetFixture {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	c := newCommandUpdateTestCell(t, commandAuthorityFirst)
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	input := newSignedUpdateSwitchFixture(t)
	stageSignedUpdateSwitch(t, c.cfg.Root, clock, input, staged)
	manifest, err := trust.ParseComponentSet(input.target.Document)
	updateHoldCheck(t, err)
	digest := update.Digest(input.target.Document)
	generation := fmt.Sprintf("%s-%d-%s", manifest.Channel, manifest.ReleaseSequence, digest[:16])
	t.Cleanup(func() {
		tree := c.path("payload", generation)
		if _, err := os.Lstat(tree); errors.Is(err, fs.ErrNotExist) {
			return
		}
		updateHoldCheck(t, filepath.WalkDir(tree, func(path string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				return os.Chmod(path, 0o700)
			}
			return err
		}))
	})
	return realStageTargetFixture{
		cell: c, input: input, directory: writeSignedUpdateTarget(t, input), clock: clock,
		target:     updateComponentSetIdentity{ManifestDigest: digest, Channel: manifest.Channel, Sequence: manifest.ReleaseSequence, Tag: manifest.ReleaseTag},
		generation: generation,
	}
}

func (f realStageTargetFixture) withOperation(ctx context.Context, t *testing.T, adapt func(*UpdateHold) trust.UpdateOperationPair,
	use func(trust.UpdateSession, *updateStore, port.Local, run.StageTargetRequest) error) error {
	t.Helper()
	return f.withTargetOperation(ctx, t, f.target, f.generation, adapt, use)
}

func (f realStageTargetFixture) withTargetOperation(ctx context.Context, t *testing.T, target updateComponentSetIdentity, generation string,
	adapt func(*UpdateHold) trust.UpdateOperationPair, use func(trust.UpdateSession, *updateStore, port.Local, run.StageTargetRequest) error) error {
	t.Helper()
	c := f.cell
	marker, err := trust.HoldInstallation(ctx, c.cfg.Root)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, marker.Close()) }()
	pair, err := c.HoldUpdate(ctx)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, pair.Close()) }()
	var sessionPair trust.UpdateOperationPair = pair
	if adapt != nil {
		sessionPair = adapt(pair)
	}
	return trust.WithUpdateSession(ctx, marker, sessionPair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		req := readSignedUpdateStage(t, session, f.directory, f.input, f.clock, "", 0)
		store, err := newUpdateStore(ctx, c, pair)
		updateHoldCheck(t, err)
		store.installation = marker
		store, err = store.underUpdateColdSource(updateColdSource{
			cell: c, hold: pair, installationID: marker.ID(), hostSession: session.HostSession,
		})
		updateHoldCheck(t, err)
		prep := updateStorePreparationForTarget(ctx, t, &store, target, generation)
		updateHoldCheck(t, store.publishUpdatePreparation(ctx, prep))
		prior, err := os.ReadFile(c.path(repairLog))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			updateHoldCheck(t, err)
		}
		history := string(prior)
		if history != "" {
			history += journalUpdateTestStep("operation", "done")
		}
		stageClaimTestSeedLog(t, store, history+journalUpdateTestOpen(prep.OperationID))

		scope := updateCommandScope{store: &store, ctx: ctx}
		defer func() { scope.closed = true }()
		local := port.Local{
			ReadClaims:         scope.readCommandClaims,
			WriteStageClaim:    scope.writeCommandStageClaim,
			IssueStageTicket:   scope.issueCommandStageTicket,
			SettleStageTicket:  scope.settleCommandStageTicket,
			SweepStageRecord:   scope.sweepCommandStageRecord,
			ConsumeStageClaim:  scope.consumeCommandStageClaim,
			AdvanceStageTicket: scope.advanceCommandStageTicket,
		}
		req.Stage.Operation, req.Stage.Maintenance = prep.OperationID, uint64(prep.Initial.Counter)
		return use(session, &store, local, req)
	})
}

type stageTargetCall struct {
	kind   string
	name   string
	ticket string
	claim  update.StageClaim
	claims []update.StageClaim
}

func recordRealStageTarget(local port.Local, calls *[]stageTargetCall) port.Local {
	recorded := local
	recorded.ReadClaims = func(ctx context.Context) (map[string]update.StageMember, error) {
		*calls = append(*calls, stageTargetCall{kind: "read"})
		return local.ReadClaims(ctx)
	}
	recorded.WriteStageClaim = func(ctx context.Context, claim update.StageClaim) error {
		*calls = append(*calls, stageTargetCall{kind: "write", name: claim.Object(), claim: claim})
		return local.WriteStageClaim(ctx, claim)
	}
	recorded.IssueStageTicket = func(ctx context.Context, claims []update.StageClaim, observed update.StageObservation) error {
		*calls = append(*calls, stageTargetCall{kind: "issue", name: observed.Object, claims: slices.Clone(claims)})
		return local.IssueStageTicket(ctx, claims, observed)
	}
	recorded.SettleStageTicket = func(ctx context.Context, name string) (update.StageMember, error) {
		*calls = append(*calls, stageTargetCall{kind: "settle", name: name})
		return local.SettleStageTicket(ctx, name)
	}
	recorded.SweepStageRecord = func(ctx context.Context, name string, observed update.StageObservation) error {
		*calls = append(*calls, stageTargetCall{kind: "sweep", name: name})
		return local.SweepStageRecord(ctx, name, observed)
	}
	recorded.ConsumeStageClaim = func(ctx context.Context, claim update.StageClaim, observed update.StageObservation) error {
		*calls = append(*calls, stageTargetCall{kind: "consume", name: claim.Object(), claim: claim})
		return local.ConsumeStageClaim(ctx, claim, observed)
	}
	recorded.AdvanceStageTicket = func(ctx context.Context, ticket string, observed update.StageObservation) error {
		*calls = append(*calls, stageTargetCall{kind: "advance", name: observed.Object, ticket: ticket})
		return local.AdvanceStageTicket(ctx, ticket, observed)
	}
	return recorded
}

func assertRealStageTarget(t *testing.T, f realStageTargetFixture, store *updateStore, local port.Local, req run.StageTargetRequest, result run.StageTargetResult) {
	t.Helper()
	if result.Generation.Name != f.generation || result.AlreadyStaged {
		t.Fatal("staging lost the new target generation")
	}
	proof := result.Publication
	if proof.Outcome != trust.UpdateSwitchReplaced || proof.Publication.Attempt == 0 ||
		!proof.Publication.Holds || !proof.Publication.Stages.ParentSynced || !proof.Publication.Stages.Reopened {
		t.Fatal("staging did not return a proved S")
	}
	row, ok := proof.After.Journal.Generations[f.generation]
	if !ok || row.State != "staged" || row.StagingAnchor != req.Anchor {
		t.Fatal("staging did not publish the target row and selection anchor")
	}
	info, err := os.Lstat(f.cell.path("payload", f.generation))
	updateHoldCheck(t, err)
	if !info.IsDir() || info.Mode().Perm() != 0o500 {
		t.Fatal("the introduced tree is not sealed")
	}
	generation, err := trust.LoadGeneration(f.cell.cfg.Root, f.generation)
	updateHoldCheck(t, err)
	updateHoldCheck(t, trust.RecheckGeneration(f.cell.cfg.Root, generation))
	members, err := local.ReadClaims(t.Context())
	updateHoldCheck(t, err)
	if len(members) != 2 {
		t.Fatal("staging did not leave exactly the two current claims")
	}
	for _, location := range []update.StageLocation{update.StageBuilder, update.StageIntroduced} {
		claim := update.StageClaim{
			Installation: store.scope.InstallationID, Operation: req.Stage.Operation, Maintenance: req.Stage.Maintenance,
			Generation: f.generation, Document: f.target.ManifestDigest, Location: location,
		}
		member := members[claim.Object()]
		if !slices.Equal(member.Claims, []update.StageClaim{claim}) || member.Ticket != nil || member.Temporary {
			t.Fatalf("staging did not retain the exact current claim at location %v", location)
		}
	}
}

func TestStageTargetNew(t *testing.T) {
	f := newRealStageTargetFixture(t)
	work, operation, _, _, _ := updateCancellationContexts(t)
	oldClaim, oldTree := seedRealStageTargetBuilder(operation, t, f)
	updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
		var calls []stageTargetCall
		var callerCallbacks []string
		unexpected := errors.New("caller's staging record callbacks were used")
		req.Stage.ReadMembers = func() (map[string]update.StageMember, error) {
			callerCallbacks = append(callerCallbacks, "read")
			return nil, unexpected
		}
		req.Stage.WriteClaim = func(update.StageClaim) error {
			callerCallbacks = append(callerCallbacks, "write")
			return unexpected
		}
		req.Stage.StageRecord = func(string, update.StageMember, update.StageObservation, update.StageStep) (update.StageMember, error) {
			callerCallbacks = append(callerCallbacks, "record")
			return update.StageMember{}, unexpected
		}
		rooms := 0
		req.Stage.CheckRoom = func() error {
			rooms++
			return nil
		}
		session.SettleHandoff = func(trust.UpdateObservation) trust.UpdateHandoffSettlement {
			t.Fatal("staging repeated the caller's handoff settlement")
			return trust.UpdateHandoffSettlement{}
		}
		publish := session.PublishStage
		session.PublishStage = func(observed trust.UpdateObservation, anchor trust.HandoffAnchor, read func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
			if observed.Trust.Installed[f.target.ManifestDigest] == req.First.Trust.Installed[f.target.ManifestDigest] {
				t.Fatal("staged publication did not receive the observation after the trust advance")
			}
			return publish(observed, anchor, read)
		}
		result, err := run.StageTarget(work, session, recordRealStageTarget(local, &calls), req)
		if len(callerCallbacks) != 0 {
			t.Fatalf("staging called the supplied record callbacks %v", callerCallbacks)
		}
		updateHoldCheck(t, err)
		if rooms != 1 {
			t.Fatalf("staging asked the caller's room callback %d times", rooms)
		}
		assertRealStageTarget(t, f, store, local, req, result)
		var oldSteps []string
		for _, call := range calls {
			if call.name == oldClaim.Object() {
				oldSteps = append(oldSteps, call.kind)
			}
		}
		if want := []string{"issue", "settle", "advance", "settle", "advance"}; !slices.Equal(oldSteps, want) {
			t.Fatalf("old builder steps = %v, want %v", oldSteps, want)
		}
		updateReapAbsent(t, oldTree)
		return nil
	}))
}

func TestStageTargetRequiresSettlement(t *testing.T) {
	for _, row := range []string{"empty", "earlier-session"} {
		t.Run(row, func(t *testing.T) {
			f := newRealStageTargetFixture(t)
			work, operation, _, _, _ := updateCancellationContexts(t)
			var wrong trust.UpdateHandoffSettlement
			if row == "earlier-session" {
				updateHoldCheck(t, f.withOperation(operation, t, nil, func(_ trust.UpdateSession, _ *updateStore, _ port.Local, req run.StageTargetRequest) error {
					wrong = req.Settled
					return nil
				}))
			}
			updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
				before := updateHoldTree(t, f.cell)
				var calls []stageTargetCall
				req.Settled = wrong
				_, err := run.StageTarget(work, session, recordRealStageTarget(local, &calls), req)
				if err != trust.ReasonStateInvalid || len(calls) != 0 || store.hold.PublicationAttempted() {
					t.Fatalf("bad handoff settlement reached staging or was not refused (error %v, member calls %d)", err, len(calls))
				}
				updateHoldUnchanged(t, f.cell, before)
				return nil
			}))
		})
	}
}

func TestStageTargetCanceledWork(t *testing.T) {
	f := newRealStageTargetFixture(t)
	work, operation, _, stop, _ := updateCancellationContexts(t)
	updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
		before := updateHoldTree(t, f.cell)
		var calls []stageTargetCall
		stop()
		_, err := run.StageTarget(work, session, recordRealStageTarget(local, &calls), req)
		if err != context.Canceled || len(calls) != 1 || calls[0].kind != "read" || store.hold.PublicationAttempted() {
			t.Fatalf("ended WORK did not stop staging at the first read (error %v, member calls %d)", err, len(calls))
		}
		updateHoldUnchanged(t, f.cell, before)
		_, err = local.ReadClaims(operation)
		updateHoldCheck(t, err)
		return nil
	}))
}

func TestStageTargetKeepsMissingRoomCheck(t *testing.T) {
	f := newRealStageTargetFixture(t)
	work, operation, _, _, _ := updateCancellationContexts(t)
	updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
		before := updateHoldTree(t, f.cell)
		var calls []stageTargetCall
		req.Stage.CheckRoom = nil
		_, err := run.StageTarget(work, session, recordRealStageTarget(local, &calls), req)
		if err != trust.ReasonStateInvalid || len(calls) != 0 || store.hold.PublicationAttempted() {
			t.Fatalf("missing room callback reached staging or was not refused (error %v, member calls %d)", err, len(calls))
		}
		updateHoldUnchanged(t, f.cell, before)
		return nil
	}))
}

func TestStageTargetStopsAfterStageError(t *testing.T) {
	f := newRealStageTargetFixture(t)
	work, operation, _, _, _ := updateCancellationContexts(t)
	updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
		dir := f.cell.path("journal", "updates", "tickets")
		updateHoldCheck(t, os.Mkdir(dir, 0o700))
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, ".pending-7"), nil, 0o600))
		before := updateHoldTree(t, f.cell)
		refusal := errors.New("stage record sweep refused")
		var calls []stageTargetCall
		memberCallsAtError := 0
		local.SweepStageRecord = func(context.Context, string, update.StageObservation) error {
			memberCallsAtError = len(calls)
			return refusal
		}
		observe, observes := session.Observe, 0
		session.Observe = func() (trust.UpdateObservation, error) {
			observes++
			return observe()
		}
		_, err := run.StageTarget(work, session, recordRealStageTarget(local, &calls), req)
		if observes != 0 || store.hold.PublicationAttempted() {
			t.Fatalf("staging observed or attempted publication after the sweep error (observations %d)", observes)
		}
		if err != refusal || memberCallsAtError == 0 || len(calls) != memberCallsAtError || calls[len(calls)-1].kind != "sweep" {
			t.Fatalf("first staging error did not stop member calls (error %v, calls at error %d, total %d)", err, memberCallsAtError, len(calls))
		}
		for _, call := range calls[:len(calls)-1] {
			if call.kind != "read" {
				t.Fatalf("unexpected effect %s before the refused sweep", call.kind)
			}
		}
		updateHoldUnchanged(t, f.cell, before)
		return nil
	}))
}

func TestStageTargetAfterAbort(t *testing.T) {
	f := newRealStageTargetFixture(t)
	normalizeTestPG(t, f.cell)
	work, operation, _, _, _ := updateCancellationContexts(t)
	updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
		dir := f.cell.path("journal", "updates", store.operation)
		prep, plan, err := store.readUpdatePreparationSet(operation, dir)
		updateHoldCheck(t, err)
		evidence := updateEvidenceFixture{plan: plan, updateProgressFixture: updateProgressFixture{
			updateStore: *store, dir: dir, preparation: prep, events: updateTxnFixture(updateTxnEventLimit).progress.entries,
		}}
		key := updateTxnKey{store.scope.InstallationID, prep.OperationID, prep.Initial.Counter}
		evidence.events[0].previous.id = plan.IntentID
		for i := range evidence.events[:9] {
			event := &evidence.events[i]
			event.subject, event.proof = updateTxnSubject{plan.IntentID, key, prep.updateTxnOwner()}, ""
			updateHoldCheck(t, evidence.append(t, *event, progressTestLine(*event)))
		}
		// The selection follows the handoff journal as it stands at each read.
		read := func(seen updateProgressObservation) (updateTxnSelection, error) {
			current, err := session.Observe()
			updateHoldCheck(t, err)
			meaning := update.HandoffOld
			if current.Journal.Generations[f.generation].State == "staged" {
				meaning = update.HandoffOwnStaged
			}
			return updateAbortReader(t, evidence, meaning, false)(seen)
		}
		publish := session.PublishStage
		session.PublishStage = func(observed trust.UpdateObservation, anchor trust.HandoffAnchor, members func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
			updateHoldCheck(t, store.decideUpdateAbort(operation, key, read))
			return publish(observed, anchor, members)
		}
		result, err := run.StageTarget(work, session, local, req)
		if result.Publication.Outcome != trust.UpdateSwitchNotReplaced || result.Publication.Publication.Attempt != 0 || err != trust.ReasonHandoffTransition {
			t.Errorf("staged publication after the abort has outcome %v and error %v", result.Publication.Outcome, err)
		}
		if err := store.withUpdateDisposal(operation, key, func(d *updateDisposalSession) error {
			input, err := d.readUpdateAbortDeparture(read)
			updateHoldCheck(t, err)
			_, err = store.checkUpdatePGDeparture(d.ctx, input)
			return err
		}); err != nil {
			t.Fatalf("the departure no longer accepts the recorded abort: %v", err)
		}
		return nil
	}))
}

func TestStageTargetStopsAfterObservationError(t *testing.T) {
	f := newRealStageTargetFixture(t)
	work, operation, _, _, _ := updateCancellationContexts(t)
	updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, _ *updateStore, local port.Local, req run.StageTargetRequest) error {
		refusal := errors.New("post-staging observation refused")
		session.Observe = func() (trust.UpdateObservation, error) {
			return trust.UpdateObservation{}, refusal
		}
		session.PublishStage = func(trust.UpdateObservation, trust.HandoffAnchor, func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
			t.Fatal("staging attempted S after the observation error")
			return trust.UpdateSwitchResult{}, nil
		}
		result, err := run.StageTarget(work, session, local, req)
		if err != refusal || result.Generation.Name != f.generation || result.AlreadyStaged {
			t.Fatal("staging lost the generation or the post-staging observation error")
		}
		return nil
	}))
}

func TestStageTargetReturnsProvedPublicationWithError(t *testing.T) {
	f := newRealStageTargetFixture(t)
	work, operation, _, _, _ := updateCancellationContexts(t)
	updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
		late := errors.New("last staging tree check refused")
		publish := session.PublishStage
		var proved trust.UpdateSwitchResult
		session.PublishStage = func(observed trust.UpdateObservation, anchor trust.HandoffAnchor, read func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
			var err error
			proved, err = publish(observed, anchor, read)
			updateHoldCheck(t, err)
			return proved, late
		}
		result, err := run.StageTarget(work, session, local, req)
		if err != late || result.Publication.Publication != proved.Publication {
			t.Fatal("staging lost the proved publication evidence or the last check error")
		}
		assertRealStageTarget(t, f, store, local, req, result)
		return nil
	}))
}

func seedRealStageTargetBuilder(ctx context.Context, t *testing.T, f realStageTargetFixture) (claim update.StageClaim, tree string) {
	t.Helper()
	target := f.target
	target.ManifestDigest = update.Digest([]byte("older builder target"))
	generation := fmt.Sprintf("%s-%d-%s", target.Channel, target.Sequence, target.ManifestDigest[:16])
	updateHoldCheck(t, f.withTargetOperation(ctx, t, target, generation, nil,
		func(_ trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
			if _, exists := req.First.Journal.Generations[generation]; exists {
				t.Fatal("the older builder fixture has a journal row")
			}
			claim = update.StageClaim{Installation: store.scope.InstallationID, Operation: store.operation,
				Maintenance: uint64(store.issued), Generation: generation, Document: target.ManifestDigest, Location: update.StageBuilder}
			if err := local.WriteStageClaim(ctx, claim); err != nil {
				return err
			}
			tree = f.cell.path("journal", "updates", claim.Operation, "build", generation)
			return os.MkdirAll(filepath.Join(tree, "app"), 0o700)
		}))
	return claim, tree
}

type stageTargetCutPair struct {
	*UpdateHold
	cut func() error
}

func (p *stageTargetCutPair) RevalidatePair(ctx context.Context, root string) error {
	if err := p.UpdateHold.RevalidatePair(ctx, root); err != nil {
		return err
	}
	return p.cut()
}

func stageTargetCutPathPresent(t *testing.T, name string) bool {
	t.Helper()
	if _, err := os.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
		updateHoldCheck(t, err)
		return true
	}
	return false
}

func stageTargetCutCalls(t *testing.T, calls []stageTargetCall, kinds []string, claim update.StageClaim, pending, ticket string) {
	t.Helper()
	var got []string
	sweeps := 0
	for _, call := range calls {
		switch call.kind {
		case "read":
			continue
		case "write":
			if call.claim.Operation == claim.Operation {
				t.Fatal("later holder rewrote the older claim")
			}
		case "issue":
			if !slices.Equal(call.claims, []update.StageClaim{claim}) {
				t.Fatal("ticket issuance did not transfer exactly the older claim")
			}
		case "advance":
			if call.ticket != ticket {
				t.Fatal("advance did not use the ticket that owned the older claim")
			}
		}
		switch call.kind {
		case "sweep":
			if pending == "" || call.name != pending || slices.Contains(got, "write") {
				t.Fatal("sweep did not remove the partial ticket before writing claims")
			}
			sweeps++
			continue
		case "issue", "settle", "advance":
			if call.name != claim.Object() {
				t.Fatal("record effect did not name the older builder")
			}
		}
		got = append(got, call.kind)
	}
	if sweeps > 1 || (sweeps == 1) != (pending != "") {
		t.Fatalf("got %d partial-ticket sweeps", sweeps)
	}
	if !slices.Equal(got, kinds) {
		t.Fatalf("record calls = %v, want %v", got, kinds)
	}
}

func TestRealStageTargetResumesCuts(t *testing.T) {
	cutError := errors.New("interrupted staging")
	issued := []string{"issue"}
	settled := []string{"issue", "settle"}
	consume := []string{"issue", "settle", "advance"}
	advance := []string{"issue", "settle", "advance", "settle", "advance"}
	resumeConsume := []string{"settle", "advance", "settle", "advance", "write", "write"}
	for _, row := range []struct {
		name                 string
		cutCalls, laterCalls []string
		wantError            error
	}{
		{"pending-ticket", issued, []string{"issue", "settle", "advance", "settle", "advance", "write", "write"}, cutError},
		{"moved-tree", settled, resumeConsume, cutError},
		{"partial-deletion", settled, resumeConsume, cutError},
		{"claim-unlinked", consume, resumeConsume, errUpdateStoreScope},
		{"absence-unlinked", advance, []string{"settle", "advance", "write", "write"}, errUpdateStoreScope},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRealStageTargetFixture(t)
			_, firstOperation, _, _, _ := updateCancellationContexts(t)
			older, oldTree := seedRealStageTargetBuilder(firstOperation, t, f)

			var calls []stageTargetCall
			var ticket update.StageTicket
			const pendingID = "update_aaaaaaaaaaaaaaaa"
			var pending, oldClaim, ticketDir, movedTree string
			cutAt := -1
			stop := func() error {
				cutAt = len(calls)
				return cutError
			}
			var adapt func(*UpdateHold) trust.UpdateOperationPair
			if row.name == "moved-tree" || row.name == "partial-deletion" {
				adapt = func(pair *UpdateHold) trust.UpdateOperationPair {
					return &stageTargetCutPair{pair, func() error {
						if cutAt < 0 && movedTree != "" && stageTargetCutPathPresent(t, movedTree) &&
							(row.name == "moved-tree" || !stageTargetCutPathPresent(t, filepath.Join(movedTree, "app"))) {
							return stop()
						}
						return nil
					}}
				}
			}
			work, operation, _, _, _ := updateCancellationContexts(t)
			err := f.withOperation(operation, t, adapt, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
				oldClaim = stageClaimTestFile(*store, older)
				ticketDir = f.cell.path("journal", "updates", "tickets")
				issue := local.IssueStageTicket
				local.IssueStageTicket = func(ctx context.Context, claims []update.StageClaim, observation update.StageObservation) error {
					if row.name == "pending-ticket" {
						ticket = update.StageTicket{Claims: claims, ID: pendingID, Operation: store.operation, Digest: observation.Digest}
						updateHoldCheck(t, os.Mkdir(ticketDir, 0o700))
						file, err := createPrivateTemp(ticketDir)
						updateHoldCheck(t, err)
						pending = file.Name()
						raw, err := json.Marshal(ticket)
						updateHoldCheck(t, err)
						_, err = file.Write(raw[:len(raw)/2])
						updateHoldCheck(t, errors.Join(err, file.Close()))
						return stop()
					}
					if err := issue(ctx, claims, observation); err != nil {
						return err
					}
					member := stageClaimTestRead(t, *store, older)
					if member.Ticket == nil {
						t.Fatal("issued ticket was absent before the cut")
					}
					ticket = *member.Ticket
					movedTree = f.cell.path("journal", "updates", ticket.SweepPlace())
					return nil
				}
				originalSync := syncUpdateJournalDirectory
				defer func() { syncUpdateJournalDirectory = originalSync }()
				syncUpdateJournalDirectory = func(dir string) error {
					if cutAt < 0 && ticket.ID != "" {
						absent := stageClaimTestTicketFile(*store, ticket, "absent")
						if row.name == "claim-unlinked" && dir == filepath.Dir(oldClaim) && !stageTargetCutPathPresent(t, oldClaim) ||
							row.name == "absence-unlinked" && dir == ticketDir && stageTargetCutPathPresent(t, stageClaimTestTicketFile(*store, ticket, "retiring")) &&
								!stageTargetCutPathPresent(t, absent) {
							return stop()
						}
					}
					return originalSync(dir)
				}
				local = recordRealStageTarget(local, &calls)
				got, err := run.StageTarget(work, session, local, req)
				if cutAt < 0 || len(calls) != cutAt {
					t.Fatalf("cut fired after %d calls, holder made %d calls", cutAt, len(calls))
				}
				if err != row.wantError {
					t.Fatalf("stage error at cut = %v, want %v", err, row.wantError)
				}
				if store.hold.PublicationAttempted() || got.Generation.Name != "" || got.Publication.Publication.Attempt != 0 || got.AlreadyStaged {
					t.Fatal("cut holder reached publication or returned a generation")
				}
				return err
			})
			if err == nil {
				t.Fatal("cut holder's session reported success")
			}
			stageTargetCutCalls(t, calls, row.cutCalls, older, "", ticket.ID)
			switch row.name {
			case "pending-ticket":
				if !stageTargetCutPathPresent(t, pending) || !stageTargetCutPathPresent(t, oldTree) {
					t.Fatal("half-written ticket did not leave the original builder and temporary")
				}
				stageClaimTestAbsent(t, filepath.Join(ticketDir, "ticket-"+ticket.ID+".json"))
			case "moved-tree", "partial-deletion":
				stageClaimTestAbsent(t, oldTree)
				if !stageTargetCutPathPresent(t, movedTree) ||
					stageTargetCutPathPresent(t, filepath.Join(movedTree, "app")) != (row.name == "moved-tree") {
					t.Fatal("tree cut did not leave the expected ticket-owned tree")
				}
			case "claim-unlinked":
				stageClaimTestAbsent(t, oldClaim)
				stageClaimTestAbsent(t, filepath.Join(ticketDir, "consumed-"+ticket.ID+".json"))
				if !stageTargetCutPathPresent(t, filepath.Join(ticketDir, "absent-"+ticket.ID+".json")) {
					t.Fatal("claim unlink did not leave the absence mark")
				}
			case "absence-unlinked":
				stageClaimTestAbsent(t, filepath.Join(ticketDir, "absent-"+ticket.ID+".json"))
				if !stageTargetCutPathPresent(t, filepath.Join(ticketDir, "retiring-"+ticket.ID+".json")) ||
					!stageTargetCutPathPresent(t, filepath.Join(ticketDir, "consumed-"+ticket.ID+".json")) {
					t.Fatal("absence unlink did not leave the retiring ticket and consumed mark")
				}
			}

			work, operation, _, _, _ = updateCancellationContexts(t)
			calls = nil
			updateHoldCheck(t, f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
				if store.operation == ticket.Operation || store.operation == older.Operation {
					t.Fatal("recovery did not prepare a fresh operation")
				}
				issue := local.IssueStageTicket
				local.IssueStageTicket = func(ctx context.Context, claims []update.StageClaim, observation update.StageObservation) error {
					if err := issue(ctx, claims, observation); err != nil {
						return err
					}
					member := stageClaimTestRead(t, *store, older)
					if row.name != "pending-ticket" || member.Ticket == nil || member.Ticket.ID == pendingID || member.Ticket.Operation != store.operation {
						t.Fatal("resumed issue did not make a fresh ticket for the later operation")
					}
					ticket = *member.Ticket
					movedTree = f.cell.path("journal", "updates", ticket.SweepPlace())
					return nil
				}
				got, err := run.StageTarget(work, session, recordRealStageTarget(local, &calls), req)
				updateHoldCheck(t, err)
				stageTargetCutCalls(t, calls, row.laterCalls, older, pending, ticket.ID)
				assertRealStageTarget(t, f, store, local, req, got)
				return nil
			}))
			stageClaimTestAbsent(t, oldTree)
			stageClaimTestAbsent(t, oldClaim)
			stageClaimTestAbsent(t, movedTree)
			if pending != "" {
				stageClaimTestAbsent(t, pending)
			}
			names, err := os.ReadDir(ticketDir)
			updateHoldCheck(t, err)
			if len(names) != 0 {
				t.Fatal("later operation left a staging ticket or mark")
			}
		})
	}
}

func TestCopyAndStageCandidate(t *testing.T) {
	needManagedInstallation(t)
	for _, name := range []string{"new-sealed", "new-unsealed", "standing", "unexplained-name", "room", "existing-room", "proved-with-error"} {
		t.Run(name, func(t *testing.T) {
			standing := name == "standing"
			f := realStageTargetWithRow(t, standing)
			prepareCopyStageColdSource(t, f.cell)
			work, operation, _, _, _ := updateCancellationContexts(t)
			tree := f.cell.path("payload", f.generation)
			var oldTree os.FileInfo
			var leftovers []string
			var pending string
			switch name {
			case "new-sealed", "new-unsealed":
				leftovers = append(leftovers, seedCopyStageIntroduction(work, operation, t, f))
				file, err := os.Open(tree)
				updateHoldCheck(t, err)
				// Keep the old directory open so its inode cannot be reused.
				t.Cleanup(func() { updateHoldCheck(t, file.Close()) })
				oldTree, err = file.Stat()
				updateHoldCheck(t, err)
				if oldTree.Mode().Perm() != 0o500 {
					t.Fatal("the earlier holder did not leave a sealed tree")
				}
				if name == "new-unsealed" {
					updateHoldCheck(t, os.Chmod(tree, 0o700))
				}
				fallthrough
			case "standing":
				leftovers = append(leftovers, seedCopyStageLeftovers(operation, t, f)...)
			case "room", "existing-room":
				_, pending = seedCopyStageClaim(operation, t, f, "partial claim", true)
			}

			withCopiedStageTarget(work, operation, t, f, func(session trust.UpdateSession, local port.Local, req run.StageTargetRequest, copied commandCopyFixture) {
				journal := f.cell.path("payload", "handoff.json")
				state := f.cell.path("trust", "trust-state.json")
				beforeJournal := updateEventTestRead(t, journal)
				beforeTrust := updateEventTestRead(t, state)
				anchor := req.Anchor
				req.Anchor = trust.HandoffAnchor{}
				req.Stage.CheckRoom = nil
				marked := errors.New("composed stage refusal")
				var measurements, roomCalls int
				measure := session.MeasureUpdateStage
				session.MeasureUpdateStage = func(ctx context.Context, observed trust.UpdateObservation, input trust.UpdateStageMeasurementRequest) (trust.UpdateStageMeasurement, error) {
					measurements++
					if ctx != work || !reflect.DeepEqual(observed, req.First) || input.Anchor != anchor {
						t.Fatal("stage measurement did not use WORK, the first observation and the accepted anchor")
					}
					if len(input.Members) != 0 {
						t.Fatal("stage measurement did not use the post-sweep claims census")
					}
					return measure(ctx, observed, input)
				}
				switch name {
				case "unexplained-name":
					updateHoldCheck(t, os.WriteFile(f.cell.path("payload", "foreign"), []byte("unexplained"), 0o600))
				case "room", "existing-room":
					if name == "existing-room" {
						req.Stage.CheckRoom = func() error { return nil }
					}
					local.CheckSweptRoom = func(ctx context.Context, _ func(context.Context, uint64) (uint64, uint64, error)) error {
						roomCalls++
						if ctx != work {
							t.Fatal("the room check did not receive WORK")
						}
						stageClaimTestAbsent(t, pending)
						return marked
					}
				case "proved-with-error":
					publish := session.PublishStage
					session.PublishStage = func(observed trust.UpdateObservation, anchor trust.HandoffAnchor, read func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
						result, err := publish(observed, anchor, read)
						updateHoldCheck(t, err)
						return result, marked
					}
				}

				result, err := run.StageCandidate(work, session, local, req)
				log := updateLogObserve(t, f.cell)
				switch name {
				case "unexplained-name", "room", "existing-room":
					if name != "unexplained-name" && (roomCalls != 1 || err != marked) {
						t.Fatalf("stage did not stop at the swept room check: calls %d, error %v", roomCalls, err)
					}
					if len(log.lines) != 9 || log.tornTail {
						t.Fatal("refused staging did not leave exactly nine complete progress lines")
					}
					if name == "unexplained-name" && err != trust.ReasonStateInvalid {
						t.Fatalf("the staging census did not refuse the unexplained payload name: %v", err)
					}
					assertCommandCopyAbsent(t, tree)
				case "proved-with-error":
					if err != marked || result.Publication.Outcome != trust.UpdateSwitchReplaced || result.AlreadyStaged || result.Generation.Name != f.generation {
						t.Fatal("stage lost the proved replacement or its error")
					}
					if len(log.lines) != 9 || log.tornTail {
						t.Fatal("a proved S with an error did not stop at nine complete progress lines")
					}
				default:
					updateHoldCheck(t, err)
					if measurements != 1 || result.AlreadyStaged != standing || result.Generation.Name != f.generation ||
						!standing && result.Publication.Outcome != trust.UpdateSwitchReplaced {
						t.Fatal("stage did not measure once and return the expected staged generation")
					}
					assertCopyStageEvent(work, t, f.cell, copied, log)
					for _, path := range leftovers {
						assertCommandCopyAbsent(t, path)
					}
					tickets, err := os.ReadDir(f.cell.path("journal", "updates", "tickets"))
					updateHoldCheck(t, err)
					if len(tickets) != 0 {
						t.Fatal("staging left a deletion ticket or mark")
					}
					info, err := os.Lstat(tree)
					updateHoldCheck(t, err)
					if !info.IsDir() || info.Mode().Perm() != 0o500 || oldTree != nil && os.SameFile(info, oldTree) {
						t.Fatal("staging did not leave the expected sealed target tree")
					}
				}

				if standing || name == "unexplained-name" || name == "room" || name == "existing-room" {
					if !bytes.Equal(beforeJournal, updateEventTestRead(t, journal)) || !bytes.Equal(beforeTrust, updateEventTestRead(t, state)) {
						t.Fatal("staging changed the handoff journal or trust record")
					}
				}
				if err == nil || name == "proved-with-error" {
					observed, err := session.Observe()
					updateHoldCheck(t, err)
					if row := observed.Journal.Generations[f.generation]; row.State != "staged" || row.StagingAnchor != anchor {
						t.Fatal("the handoff journal did not retain S with the accepted target anchor")
					}
					generation, err := trust.LoadGeneration(f.cell.cfg.Root, f.generation)
					updateHoldCheck(t, err)
					updateHoldCheck(t, trust.RecheckGeneration(f.cell.cfg.Root, generation))
				}
			})
		})
	}
}

// The programs of the target may run only behind a staging without an error,
// even when the error stands beside a proved S.
func TestMigrateTargetBehindStaging(t *testing.T) {
	needManagedInstallation(t)
	marked := errors.New("composed stage refusal")
	for _, row := range []struct {
		name     string
		stageErr error
		lines    int
		calls    []string
	}{
		{"proved-with-error", marked, 9, nil},
		{"clean", nil, 10, []string{"MeasureTarget", "UseTarget", "StartCandidate", "MigrateCandidate"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := realStageTargetWithRow(t, false)
			prepareCopyStageColdSource(t, f.cell)
			work, operation, _, _, _ := updateCancellationContexts(t)
			withCopiedStageTarget(work, operation, t, f, func(session trust.UpdateSession, local port.Local, req run.StageTargetRequest, copied commandCopyFixture) {
				anchor := req.Anchor
				req.Anchor = trust.HandoffAnchor{}
				digest := func(name string) string { return update.Digest([]byte(name)) }
				// The signed fixture has one entry for each role and none of these names.
				stage := session.StageUpdate
				session.StageUpdate = func(r trust.UpdateStageRequest) (trust.Generation, error) {
					generation, err := stage(r)
					generation.Components = slices.Clone(generation.Components)
					for i := range generation.Components {
						component := &generation.Components[i].Component
						component.Inventory = slices.Clone(component.Inventory)
						for _, name := range map[string][]string{
							"postgresql": {"postgresql/bin/postgres", "postgresql/bin/pg_controldata"},
							"server":     {"server/witself-server"},
							"worker":     {"worker/witself-worker"},
						}[component.Role] {
							component.Inventory = append(component.Inventory, trust.InventoryEntry{Path: name, SHA256: digest(name), Executable: true})
						}
					}
					return generation, err
				}
				publish := session.PublishStage
				session.PublishStage = func(observed trust.UpdateObservation, anchor trust.HandoffAnchor, read func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
					result, err := publish(observed, anchor, read)
					updateHoldCheck(t, err)
					return result, row.stageErr
				}

				program := func(role, name string) port.Program {
					return port.Program{Path: "payload/" + f.generation + "/" + role + "/" + name, Digest: digest(name)}
				}
				programs := port.Programs{
					PostgreSQL: program("postgresql", "postgresql/bin/postgres"),
					Server:     program("server", "server/witself-server"),
					Worker:     program("worker", "worker/witself-worker"),
				}
				target := commandTargetTestValues()
				target.Control = digest("postgresql/bin/pg_controldata")
				versions := port.Versions{PostgreSQL: target.PostgreSQL, Server: target.Server, Worker: target.Worker}
				pair := update.Pair{MigrationDigest: digest("migration")}
				var calls []string
				record := func(ctx context.Context, name string, got, want any) {
					calls = append(calls, name)
					if ctx != work || !reflect.DeepEqual(got, want) {
						t.Errorf("%s did not receive WORK and its values", name)
					}
				}
				local.MeasureTarget = func(ctx context.Context, got port.Programs) (port.Versions, error) {
					record(ctx, "MeasureTarget", got, programs)
					return versions, nil
				}
				useTarget := local.UseTarget
				local.UseTarget = func(ctx context.Context, got port.Target) error {
					record(ctx, "UseTarget", got, target)
					return useTarget(ctx, got)
				}
				local.StartCandidate = func(ctx context.Context, got port.Program) error {
					record(ctx, "StartCandidate", got, programs.PostgreSQL)
					return nil
				}
				local.MigrateCandidate = func(ctx context.Context, gotPair update.Pair, got port.Program) error {
					record(ctx, "MigrateCandidate", []any{gotPair, got}, []any{pair, programs.Server})
					return nil
				}

				result, err := run.MigrateTarget(work, session, local, run.MigrateTargetRequest{Stage: req, Pair: pair})
				if err != row.stageErr || !slices.Equal(calls, row.calls) {
					t.Fatalf("error %v after the members %v, want %v after %v", err, calls, row.stageErr, row.calls)
				}
				staged := result.Stage
				if staged.Publication.Outcome != trust.UpdateSwitchReplaced || staged.AlreadyStaged || staged.Generation.Name != f.generation {
					t.Fatal("the answer lost the proved replacement")
				}
				observed, err := session.Observe()
				updateHoldCheck(t, err)
				if standing := observed.Journal.Generations[f.generation]; standing.State != "staged" || standing.StagingAnchor != anchor {
					t.Fatal("the handoff journal does not hold the target's row with the accepted anchor")
				}
				if log := updateLogObserve(t, f.cell); len(log.lines) != row.lines || log.tornTail {
					t.Fatalf("the operation has %d progress lines, torn %t; want %d complete lines", len(log.lines), log.tornTail, row.lines)
				}
				assertCommandCopyAbsent(t, filepath.Join(copied.dir, "permits"))
				if row.stageErr != nil {
					if result.Programs != (port.Programs{}) || result.Versions != (port.Versions{}) {
						t.Fatal("a refused staging gave programs or version lines")
					}
					return
				}
				if result.Programs != programs || result.Versions != versions {
					t.Fatal("the answer lost the programs or the version lines")
				}
				// The real setter keeps the first values of this scope and refuses others.
				other := target
				other.Worker = "witself-worker v0.0.401"
				if err := useTarget(work, other); err != errUpdateStoreScope {
					t.Fatalf("the scope did not keep the target of the driver: %v", err)
				}
				updateHoldCheck(t, useTarget(work, target))
			})
		})
	}
}

func prepareCopyStageColdSource(t *testing.T, c *Cell) {
	t.Helper()
	t.Setenv("DSH_HOME", t.TempDir())
	updateHoldCheck(t, c.layout())
	updateHoldCheck(t, os.Mkdir(c.path("service"), 0o700))
	updateHoldCheck(t, writeAtomic(c.path("service", "boot.json"), serviceBootRecord{commandAuthorityFirst, updateStoppedEarlierBoot}, nil))
	m, err := readManifest(t.Context(), c.cfg.Root)
	updateHoldCheck(t, err)
	m.PostgreSQLVersion = "16.7"
	updateHoldCheck(t, c.makePassword())
	updateHoldCheck(t, c.makePrincipalPasswords(t.Context(), m))
	writeUpdateBarrierPG(t, c)
	writeColdAdmissionControl(t, c, coldAdmissionBounds[:])
	updateHoldCheck(t, writeAtomic(c.path("manifest.json"), m, nil))
}

func withCopiedStageTarget(work, operation context.Context, t *testing.T, f realStageTargetFixture,
	use func(trust.UpdateSession, port.Local, run.StageTargetRequest, commandCopyFixture)) {
	t.Helper()
	updateHoldCheck(t, withCopiedStageTargetPlan(work, operation, t, f, nil,
		func(session trust.UpdateSession, _ *updateCommandScope, local port.Local, req run.StageTargetRequest, copied commandCopyFixture) {
			use(session, local, req, copied)
		}))
}

func withCopiedStageTargetPlan(work, operation context.Context, t *testing.T, f realStageTargetFixture,
	change func(trust.UpdateSession, run.StageTargetRequest, *updatePreparationInput),
	use func(trust.UpdateSession, *updateCommandScope, port.Local, run.StageTargetRequest, commandCopyFixture)) error {
	t.Helper()
	c := f.cell
	marker, err := trust.HoldInstallation(work, c.cfg.Root)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, marker.Close()) }()
	pair, err := c.HoldUpdate(work)
	updateHoldCheck(t, err)
	defer func() { updateHoldCheck(t, pair.Close()) }()
	return trust.WithUpdateSession(operation, marker, pair, marker.ID(), func(session trust.UpdateSession, _ trust.TrustState) error {
		req := readSignedUpdateStage(t, session, f.directory, f.input, f.clock, "", 0)
		return c.withUpdateStore(operation, pair, marker, session.HostSession, "", func(scope *updateCommandScope) error {
			copied := prepareCommandCopyFixture(t, c, scope, func(input *updatePreparationInput) {
				input.Target, input.Generation = f.target, f.generation
				input.plan.TargetAnchor = updatePlanAnchor(req.Anchor)
				if change != nil {
					change(session, req, input)
				}
				input.Entry = input.plan.TargetMember.EntryIdentity(input.Generation, input.plan.TargetAnchor.Document)
			})
			req.Stage.Operation, req.Stage.Maintenance = copied.input.OperationID, uint64(copied.input.Initial.Counter)
			local := port.Local{
				ReadClaims:         scope.readCommandClaims,
				WriteStageClaim:    scope.writeCommandStageClaim,
				IssueStageTicket:   scope.issueCommandStageTicket,
				SettleStageTicket:  scope.settleCommandStageTicket,
				SweepStageRecord:   scope.sweepCommandStageRecord,
				ConsumeStageClaim:  scope.consumeCommandStageClaim,
				AdvanceStageTicket: scope.advanceCommandStageTicket,
				StartCopy:          scope.startCommandCopy,
				CheckCopyRoom:      scope.checkCommandCopyRoom,
				CopyCold:           scope.copyCommandCold,
				CheckStageRoom:     scope.checkCommandStageRoom,
				CheckSweptRoom:     scope.checkCommandSweptRoom,
				FinishCopy:         scope.finishCommandCopy,
				CheckMigrationRoom: scope.checkCommandMigrationRoom,
				CheckColdSource:    scope.recheckCommandSource,
				Recovery:           port.Recovery{UseTarget: scope.useCommandTarget},
			}
			// The copy fixture binds the working reserve. StageCandidate measures the real tree after the sweep.
			updateHoldCheck(t, run.CopySource(work, local, func(context.Context, uint64, bool) (uint64, uint64, error) {
				return 0, 0, nil
			}))
			use(session, scope, local, req, copied)
			return nil
		})
	})
}

func seedCopyStageIntroduction(work, operation context.Context, t *testing.T, f realStageTargetFixture) string {
	t.Helper()
	stopped := errors.New("older holder stopped before S")
	var path string
	err := f.withOperation(operation, t, nil, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
		session.PublishStage = func(trust.UpdateObservation, trust.HandoffAnchor, func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
			return trust.UpdateSwitchResult{}, stopped
		}
		result, err := run.StageTarget(work, session, local, req)
		if err != stopped || result.Generation.Name != f.generation {
			t.Fatalf("older operation did not introduce the target before the cut: %v", err)
		}
		path = stageClaimTestFile(*store, update.StageClaim{Operation: req.Stage.Operation, Location: update.StageIntroduced})
		return nil
	})
	updateHoldCheck(t, err)
	return path
}

func seedCopyStageClaim(operation context.Context, t *testing.T, f realStageTargetFixture, label string, partial bool) (update.StageClaim, string) {
	t.Helper()
	target := f.target
	target.ManifestDigest = update.Digest([]byte(label))
	generation := fmt.Sprintf("%s-%d-%s", target.Channel, target.Sequence, target.ManifestDigest[:16])
	var claim update.StageClaim
	var path string
	updateHoldCheck(t, f.withTargetOperation(operation, t, target, generation, nil,
		func(_ trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
			if _, exists := req.First.Journal.Generations[generation]; exists {
				t.Fatal("the older staging fixture has a journal row")
			}
			claim = update.StageClaim{Installation: store.scope.InstallationID, Operation: store.operation,
				Maintenance: uint64(store.issued), Generation: generation, Document: target.ManifestDigest, Location: update.StageBuilder}
			path = stageClaimTestFile(*store, claim)
			if !partial {
				return local.WriteStageClaim(operation, claim)
			}
			dir := filepath.Dir(path)
			updateHoldCheck(t, os.Mkdir(dir, 0o700))
			file, err := createPrivateTemp(dir)
			updateHoldCheck(t, err)
			path = file.Name()
			raw, err := json.Marshal(claim)
			updateHoldCheck(t, err)
			_, err = file.Write(raw[:len(raw)/2])
			return errors.Join(err, file.Close())
		}))
	return claim, path
}

func seedCopyStageLeftovers(operation context.Context, t *testing.T, f realStageTargetFixture) []string {
	t.Helper()
	c := f.cell
	builder, tree := seedRealStageTargetBuilder(operation, t, f)
	_, empty := seedCopyStageClaim(operation, t, f, "empty claim", false)
	_, partial := seedCopyStageClaim(operation, t, f, "partial claim", true)
	removed := []string{tree, c.path("journal", "updates", builder.Operation, "claims", "builder.json"), empty, partial}
	tickets := c.path("journal", "updates", "tickets")
	updateHoldCheck(t, os.Mkdir(tickets, 0o700))
	for i, phase := range []string{"before-consumption", "absence-marked", "consumed"} {
		claim, claimPath := seedCopyStageClaim(operation, t, f, phase, false)
		removed = append(removed, claimPath)
		updateHoldCheck(t, f.withOperation(operation, t, nil,
			func(_ trust.UpdateSession, _ *updateStore, _ port.Local, req run.StageTargetRequest) error {
				id := "update_" + []string{"aaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbb", "cccccccccccccccc"}[i]
				ticket := update.StageTicket{ID: id, Operation: req.Stage.Operation, Digest: update.Digest([]byte(phase)), Claims: []update.StageClaim{claim}}
				for _, prefix := range []string{"ticket", "absent", "consumed"}[:i+1] {
					path := filepath.Join(tickets, prefix+"-"+id+".json")
					stageClaimTestWriteJSON(t, path, ticket)
					removed = append(removed, path)
				}
				if phase == "consumed" {
					return os.Remove(claimPath)
				}
				return nil
			}))
	}
	return removed
}

func assertCopyStageEvent(work context.Context, t *testing.T, c *Cell, copied commandCopyFixture, log updateLog) {
	t.Helper()
	if len(log.lines) != 10 || log.tornTail {
		t.Fatal("staging did not leave exactly ten complete progress lines")
	}
	seen, err := c.observeUpdateProgress(work, log, copied.subject)
	updateHoldCheck(t, err)
	var proof updateProgressProof
	_, err = readUpdateProgressRecord(work, filepath.Join(copied.dir, updateProgressName("proof", 10)), &proof)
	updateHoldCheck(t, err)
	witness := updateEventTestRead(t, filepath.Join(copied.dir, "copy", "witness.json"))
	wantBody := fmt.Sprintf(`{"version":1,"witness":"%s"}`, update.Digest(witness))
	if seen.progress.head.revision != 10 || proof.Event != seen.progress.head.id || proof.Kind != "copy-witness" || string(proof.Body) != wantBody {
		t.Fatal("event ten did not identify the durable copy witness")
	}
}

func TestCommitTargetWithCommandSwitch(t *testing.T) {
	needManagedInstallation(t)
	for _, cut := range []string{"good", "changed_source", "lost_lock", "intent_deadline", "commit_deadline", "work_ends", "settle_fails", "append_error", "shortage", "escaped_round"} {
		t.Run(cut, func(t *testing.T) { testCommitTargetWithCommandSwitch(t, cut, -1) })
	}
	for process, role := range [...]string{"server", "worker", "postmaster"} {
		for _, cut := range []string{"before_sample", "intent_check", "after_intent", "commit_check"} {
			t.Run(role+"_"+cut, func(t *testing.T) { testCommitTargetWithCommandSwitch(t, cut, process) })
		}
	}
}

func testCommitTargetWithCommandSwitch(t *testing.T, cut string, process int) {
	t.Helper()
	f := newRealStageTargetFixture(t)
	prepareCopyStageColdSource(t, f.cell)
	work, operation, _, endWork, _ := updateCancellationContexts(t)
	outer := withCopiedStageTargetPlan(work, operation, t, f,
		func(session trust.UpdateSession, req run.StageTargetRequest, input *updatePreparationInput) {
			prepareJoinedSwitchPlan(t, session, req, input)
		},
		func(session trust.UpdateSession, scope *updateCommandScope, local port.Local, req run.StageTargetRequest, copied commandCopyFixture) {
			staged, err := run.StageCandidate(work, session, local, req)
			updateHoldCheck(t, err)
			if staged.Publication.Outcome != trust.UpdateSwitchReplaced || staged.Generation.Name != f.generation {
				t.Fatal("the switch fixture did not publish S")
			}
			stagedBytes := updateEventTestRead(t, f.cell.path("payload", "handoff.json"))
			join := joinedCommandSwitch{scope: scope, copied: copied, binding: appendJoinedSwitchHealth(operation, t, scope.store, copied), endWork: endWork}
			forwardTestReturnWorking(t, *scope.store, copied.subject.key)
			join.run(work, operation, t, session, local, stagedBytes, cut, process)
		})
	if cut == "lost_lock" {
		if !errors.Is(outer, errUpdateStoreScope) {
			t.Fatalf("the lost hold left the outer scope with %v", outer)
		}
	} else {
		updateHoldCheck(t, outer)
	}
}

// A session that has published the trust record and S can still settle the
// handoff record, so the run that failed behind S aborts under its own holds.
func TestReconcileAfterProvedStage(t *testing.T) {
	needManagedInstallation(t)
	f := newRealStageTargetFixture(t)
	prepareCopyStageColdSource(t, f.cell)
	work, operation, _, _, _ := updateCancellationContexts(t)
	updateHoldCheck(t, withCopiedStageTargetPlan(work, operation, t, f,
		func(session trust.UpdateSession, req run.StageTargetRequest, input *updatePreparationInput) {
			prepareJoinedSwitchPlan(t, session, req, input)
		},
		func(session trust.UpdateSession, scope *updateCommandScope, local port.Local, req run.StageTargetRequest, _ commandCopyFixture) {
			late, decided := errors.New("late staging error"), errors.New("abort reached")
			publish := session.PublishStage
			session.PublishStage = func(observed trust.UpdateObservation, anchor trust.HandoffAnchor, read func() (map[string]update.StageMember, error)) (trust.UpdateSwitchResult, error) {
				result, err := publish(observed, anchor, read)
				updateHoldCheck(t, err)
				return result, late
			}
			staged, err := run.StageCandidate(work, session, local, req)
			if err != late || staged.Publication.Outcome != trust.UpdateSwitchReplaced || !scope.store.hold.PublicationAttempted() {
				t.Fatalf("staging did not return its late error beside a proved S: %v", err)
			}
			local.Normalize, local.ReadSwitch = scope.normalizeCommandOpening, scope.readCommandSwitch
			local.Forward = func(context.Context, port.Subject, update.NextFacts, port.Shortage, func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
				return port.Forwarded{Step: update.NextRecordAbort}, nil
			}
			local.DecideAbort = func(ctx context.Context, subject port.Subject, judge func(port.Switch) (update.HandoffSelection, error)) error {
				seen, err := scope.readCommandSwitch(ctx, subject)
				updateHoldCheck(t, err)
				selection, err := judge(seen)
				updateHoldCheck(t, err)
				if selection.Meaning != update.HandoffOwnStaged {
					t.Errorf("the abort was given the meaning %v, want the update's own staged row", selection.Meaning)
				}
				return decided
			}
			if _, err := run.Reconcile(operation, local, session); err != decided {
				t.Errorf("reconciliation behind a proved S ended with %v, want %v", err, decided)
			}
		}))
}

// The run of a publication that is not proved takes no further step. The mark
// on the pair alone stops reconciliation at its first reading.
func TestReconcileAfterUnprovedPublication(t *testing.T) {
	for _, row := range []struct {
		name, record string
		want         trust.UpdatePublicationRecord
	}{
		{"trust_record", "trust/trust-state.json", 0},
		{"handoff_record", "payload/handoff.json", trust.UpdatePublicationHandoff},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newRealStageTargetFixture(t)
			normalizeTestPG(t, f.cell)
			work, operation, _, _, _ := updateCancellationContexts(t)
			refused := errors.New("hold check refused once")
			record := f.cell.path(filepath.FromSlash(row.record))
			var before []byte
			cut := false
			outer := f.withOperation(operation, t, func(hold *UpdateHold) trust.UpdateOperationPair {
				return &stageTargetCutPair{UpdateHold: hold, cut: func() error {
					if before == nil || cut || bytes.Equal(before, updateEventTestRead(t, record)) {
						return nil
					}
					cut = true
					return refused
				}}
			}, func(session trust.UpdateSession, store *updateStore, local port.Local, req run.StageTargetRequest) error {
				before = updateEventTestRead(t, record)
				result, err := run.StageTarget(work, session, local, req)
				if err == nil || !cut {
					t.Fatalf("the refused check did not stop the publication: cut=%t, err=%v", cut, err)
				}
				if got := result.Publication; got.Publication.Record != row.want || got.Outcome != trust.UpdateSwitchUnproved {
					t.Errorf("publication has record %d and outcome %v, want record %d, unproved", got.Publication.Record, got.Outcome, row.want)
				}
				// The session refuses by itself now. Without it only the mark is left to refuse.
				store.cold.hostSession = updateColdTestHost(func(context.Context, string) error { return nil })
				scope := &updateCommandScope{store: store, ctx: operation}
				local.Normalize = scope.normalizeCommandOpening
				observed := 0
				session.Observe = func() (trust.UpdateObservation, error) {
					observed++
					return trust.UpdateObservation{}, errors.New("observation reached")
				}
				tree := updateHoldTree(t, f.cell)
				if _, err := run.Reconcile(operation, local, session); err == nil || observed != 0 {
					t.Errorf("reconciliation got past its first reading: observations=%d, err=%v", observed, err)
				}
				updateHoldUnchanged(t, f.cell, tree)
				return nil
			})
			if outer == nil {
				t.Error("the session ended without the error of its refused check")
			}
		})
	}
}

func prepareJoinedSwitchPlan(t *testing.T, session trust.UpdateSession, req run.StageTargetRequest, input *updatePreparationInput) {
	t.Helper()
	before, err := session.ReadUpdateSelection(req.First)
	updateHoldCheck(t, err)
	source := before.Generation
	manifest, err := trust.ParseComponentSet(req.Stage.Set.Document)
	updateHoldCheck(t, err)
	bundle := trust.SetBundle{Manifest: manifest, Platform: manifest.Platforms[0], Set: req.Stage.Set}
	target, err := bundle.GenerationMetadata()
	updateHoldCheck(t, err)
	host, err := trust.HandoffSignedHost(target)
	updateHoldCheck(t, err)
	others, err := trust.HandoffRemaining(before.Canonical, source.Name, target.Name)
	updateHoldCheck(t, err)
	row := before.Rows[source.Name]
	input.StopEpoch, input.journal = before.Journal.Revision, []byte(before.Canonical)
	plan := &input.plan
	plan.Source = updateComponentSetIdentity{ManifestDigest: source.ManifestDigest, Channel: source.Channel, Sequence: source.Sequence, Tag: source.Tag}
	plan.SourceGeneration, plan.SourceEntry, plan.SourceReceipt = source.Name, row.Entry, row.Receipt
	plan.OtherRows, plan.JournalDigest = update.Digest([]byte(others)), update.Digest(input.journal)
	plan.RevisionLimit = input.StopEpoch + 3
	plan.TargetMember = update.HostMember{Path: host.Path, Role: host.Role, Size: host.Size, Digest: host.Digest}
	plan.PriorDescriptor = updatePlanNoPriorDescriptor
	input.Initial.Lineage, input.Initial.Data = update.FirstReference(input.Initial.Scope.InstallationID, source.Name, row.Receipt)
}

func appendJoinedSwitchHealth(operation context.Context, t *testing.T, store *updateStore, copied commandCopyFixture) update.Binding {
	t.Helper()
	for number := 11; number <= 16; number++ {
		log, err := store.cell.readUpdateLog(operation)
		updateHoldCheck(t, err)
		if log.tornTail || len(log.lines) != number-1 {
			t.Fatalf("health fixture has %d lines before event %d", len(log.lines), number)
		}
		seen, err := store.cell.observeUpdateProgress(operation, log, copied.subject)
		updateHoldCheck(t, err)
		step := [...]updateState{updateMigrating, updateActivated, updateHealthVerified}[(number-11)/2]
		event, line, err := newUpdateEventLine(copied.subject, seen.progress.head, fmt.Sprintf("proof-fixture-%d", number), step, uint64(number))
		updateHoldCheck(t, err)
		kind := update.ProgressEvidenceKind(number)
		var body []byte
		switch number {
		case 12:
			kind, body, err = update.MigratedProgress("attempt_aaaaaaaaaaaaaaaa", "attempt_bbbbbbbbbbbbbbbb", []byte{0, 255, 1})
		case 14:
			kind, body, err = update.ProgramsProgress("attempt_cccccccccccccccc", "attempt_dddddddddddddddd")
		case 16:
			kind, body, err = update.HealthProgress(update.Digest([]byte("target SQL fixture")), []byte{0, 255, 1})
		}
		updateHoldCheck(t, err)
		updateHoldCheck(t, store.appendUpdateProgress(operation, event, line, kind, body, updateFenceAcknowledgment{}))
	}
	binding, err := store.readUpdateHealthBinding(operation, copied.input.updatePreparation, copied.input.plan, copied.subject)
	updateHoldCheck(t, err)
	return binding
}

type joinedCommandSwitch struct {
	scope   *updateCommandScope
	copied  commandCopyFixture
	binding update.Binding
	endWork context.CancelFunc
}

// joinedSwitchFinishes names the cuts that reach event 17 and the release.
func joinedSwitchFinishes(cut string) bool { return cut == "good" || cut == "work_ends" }

func (j joinedCommandSwitch) run(work, operation context.Context, t *testing.T, session trust.UpdateSession, local port.Local,
	staged []byte, cut string, process int) {
	t.Helper()
	store, key := j.scope.store, j.copied.subject.key
	processes, kill := joinedSwitchProcesses(t)
	killSelected := func() { kill(process) }

	var checks int
	gateContext := operation
	limits := defaultCommandSwitchTestLimits()
	if cut == "intent_deadline" || cut == "commit_deadline" {
		var cancel context.CancelFunc
		gateContext, cancel = context.WithTimeout(operation, limits.hold)
		defer cancel()
	}
	var restore func()
	gate, released, closeLines := newCommandSwitchTestGate(gateContext, t, j.binding, processes, limits, func(ctx context.Context) error {
		checks++
		switch {
		case cut == "intent_check" && checks == 1, cut == "commit_check" && checks == 2:
			killSelected()
		case cut == "intent_deadline":
			<-ctx.Done()
		case cut == "lost_lock":
			restore = commandAuthorityExchange(t, store.cell, updateHoldRunFile)
		}
		return nil
	})
	defer func() {
		if restore != nil {
			restore()
		}
	}()

	var memberErr error
	var escaped port.Round
	var liveJudge func(port.Switch) (update.HandoffSelection, error)
	var releaseCalls int
	marked := errors.New("cut at the event 17 append")
	shortage := port.Shortage{Bytes: 4096, Inodes: 2}
	permitted := func(ctx context.Context) error { return j.scope.permitCommandSwitchRelease(ctx, j.copied.subject) }
	local.ProveCandidate = func(ctx context.Context, _ port.Programs, use func(port.Round) error) error {
		defer closeLines()
		memberErr = j.scope.withCommandRead(ctx, func() error {
			return j.scope.completeCommandSwitchRound(newUpdateSwitchRound(gate, permitted), j.binding, j.copied.subject, func(round port.Round) error {
				escaped = round
				release := round.Release
				round.Release = func(ctx context.Context) error {
					releaseCalls++
					return release(ctx)
				}
				switch cut {
				case "before_sample":
					checkSource := round.CheckSource
					round.CheckSource = func(ctx context.Context) error {
						err := checkSource(ctx)
						if err == nil {
							killSelected()
						}
						return err
					}
				case "append_error", "escaped_round":
					round.AppendCommit = func(_ context.Context, judge func(port.Switch) (update.HandoffSelection, error)) (port.Shortage, error) {
						liveJudge = judge
						return port.Shortage{}, marked
					}
				case "shortage":
					round.AppendCommit = func(ctx context.Context, judge func(port.Switch) (update.HandoffSelection, error)) (port.Shortage, error) {
						return j.scope.appendCommandSwitchCommit(ctx, port.Subject{ID: key.operation, Generation: key.generation}, judge,
							func(context.Context, updateTxnKey, updateForwardRoomWork) (updateBudgetShortage, error) {
								return updateBudgetShortage(shortage), nil
							})
					}
				}
				return use(round)
			})
		})
		return memberErr
	}
	var calls [2]int
	publishIntent, publishCommit := session.PublishActivationIntent, session.PublishActivationCommit
	session.PublishActivationIntent = func(before trust.UpdateObservation, source trust.HandoffPredecessor, target, binding string, proof update.SwitchProof) trust.UpdateSwitchResult {
		calls[0]++
		result := publishIntent(before, source, target, binding, proof)
		if result.Outcome == trust.UpdateSwitchReplaced {
			switch cut {
			case "after_intent":
				killSelected()
			case "work_ends":
				j.endWork()
			case "commit_deadline":
				<-gateContext.Done()
			}
		}
		return result
	}
	session.PublishActivationCommit = func(before trust.UpdateObservation, source trust.HandoffPredecessor, target, binding string, proof update.SwitchProof) trust.UpdateSwitchResult {
		calls[1]++
		return publishCommit(before, source, target, binding, proof)
	}
	if cut == "settle_fails" {
		settle := session.SettleHandoff
		session.SettleHandoff = func(committed trust.UpdateObservation) trust.UpdateHandoffSettlement {
			settle(committed)
			return trust.UpdateHandoffSettlement{UpdatePublicationEvidence: trust.UpdatePublicationEvidence{FirstError: marked}}
		}
	}
	if cut == "changed_source" {
		manifest := store.cell.path("manifest.json")
		data := updateEventTestRead(t, manifest)
		updateHoldCheck(t, os.WriteFile(manifest, append(data, ' '), 0o600))
	}

	result, err := run.CommitTarget(work, operation, session, local, j.copied.input.Generation, port.Programs{})
	j.checkResult(t, result, err, memberErr, marked, shortage, calls, cut, staged)
	wantChecks := 2
	switch cut {
	case "changed_source", "before_sample":
		wantChecks = 0
	case "intent_check", "intent_deadline", "lost_lock", "after_intent", "commit_deadline":
		wantChecks = 1
	}
	if checks != wantChecks {
		t.Errorf("the kernel process check ran %d times, want %d", checks, wantChecks)
	}
	finished := joinedSwitchFinishes(cut)
	wantRelease := 0
	if finished {
		wantRelease = 1
	}
	if releaseCalls != wantRelease {
		t.Errorf("the driver asked for release %d times, want %d", releaseCalls, wantRelease)
	}
	if cut == "escaped_round" {
		checkEscapedSwitchRound(operation, t, escaped, liveJudge)
	}
	log := updateLogObserve(t, store.cell)
	head := 16
	if finished {
		head = 17
	}
	if log.tornTail || len(log.lines) != head {
		t.Fatalf("the switch left %d complete lines, want %d", len(log.lines), head)
	}
	checkJoinedSwitchReplies(operation, t, released, processes, cut)
	switch cut {
	case "good", "work_ends":
		if store.hold.PublicationUnproved() || store.hold.RevalidatePair(operation, store.cell.cfg.Root) != nil {
			t.Fatal("the completed switch lost its pair")
		}
		seen, readErr := store.cell.observeUpdateProgress(operation, log, j.copied.subject)
		updateHoldCheck(t, readErr)
		commit := seen.evidence[16].Commit
		if commit == nil || commit.JournalRevision != result.Commit.After.Journal.Revision || commit.Binding != result.Binding || commit.Receipt != result.Commit.ReceiptIdentity {
			t.Fatal("event 17 does not name the proved commit")
		}
	case "before_sample", "intent_check", "intent_deadline":
		observed, observeErr := session.Observe()
		updateHoldCheck(t, observeErr)
		settled, ok := observed.SettledHandoff(session.SettleHandoff(observed))
		if !ok || settled.Generations[j.copied.input.Generation].State != "staged" {
			t.Fatal("the session did not settle the staged handoff after the refused intent")
		}
		j.recordAbort(operation, t)
	}
}

func joinedSwitchProcesses(t *testing.T) ([3]*os.File, func(int)) {
	t.Helper()
	var processes [3]*os.File
	for i := range processes {
		child := startUpdateHealthTestChild(t, t.TempDir())
		fd, err := unix.PidfdOpen(child.PID, 0)
		updateHoldCheck(t, err)
		file := os.NewFile(uintptr(fd), "switch process fixture")
		t.Cleanup(func() { updateHoldCheck(t, file.Close()) })
		processes[i] = file
	}
	return processes, func(process int) {
		fd := int(processes[process].Fd())
		updateHoldCheck(t, unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0))
		ready, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 1000)
		updateHoldCheck(t, err)
		if ready != 1 {
			t.Fatal("the killed process did not become ready on its pidfd")
		}
	}
}

func (j joinedCommandSwitch) checkResult(t *testing.T, result run.CommitTargetResult, err, memberErr, marked error,
	shortage port.Shortage, calls [2]int, cut string, staged []byte) {
	t.Helper()
	var direction port.Direction
	var outcomes [2]trust.UpdateSwitchOutcome
	var expectedShort port.Shortage
	var expectedErr error
	expectedCalls, row := [2]int{1, 0}, "staged"
	switch cut {
	case "changed_source":
		direction, expectedErr, expectedCalls = port.Direction{GiveUp: true}, errUpdateColdChanged, [2]int{}
	case "before_sample", "intent_check", "intent_deadline":
		direction, outcomes[0] = port.Direction{GiveUp: true}, trust.UpdateSwitchNotReplaced
		expectedErr = result.Intent.Publication.FirstError
	case "lost_lock":
		expectedErr = result.Intent.Publication.FirstError
		if memberErr != errUpdateStoreScope || result.Intent.Publication.Stages.RenameTried || expectedErr == nil {
			t.Fatal("the hold lost inside the first round reached rename or did not invalidate the scope")
		}
	case "after_intent", "commit_check", "commit_deadline":
		direction, expectedCalls, row = port.Direction{Hold: true}, [2]int{1, 1}, "activating"
		outcomes = [2]trust.UpdateSwitchOutcome{trust.UpdateSwitchReplaced, trust.UpdateSwitchNotReplaced}
		expectedErr = result.Commit.Publication.FirstError
	default:
		direction, expectedCalls, row = port.Direction{Forward: true}, [2]int{1, 1}, "activated"
		outcomes = [2]trust.UpdateSwitchOutcome{trust.UpdateSwitchReplaced, trust.UpdateSwitchReplaced}
		switch cut {
		case "work_ends":
			if memberErr != context.Canceled {
				t.Fatalf("the proof member returned %v after WORK ended, want %v", memberErr, context.Canceled)
			}
		case "settle_fails":
			expectedErr = errUpdateProgress
		case "append_error", "escaped_round":
			expectedErr = marked
		case "shortage":
			expectedShort = shortage
		}
	}
	if calls != expectedCalls || result.Direction != direction || [2]trust.UpdateSwitchOutcome{result.Intent.Outcome, result.Commit.Outcome} != outcomes {
		t.Fatalf("switch calls %v, direction %+v, outcomes %d and %d, want %v, %+v, and %v",
			calls, result.Direction, result.Intent.Outcome, result.Commit.Outcome, expectedCalls, direction, outcomes)
	}
	if !errors.Is(err, expectedErr) || result.Event17Complete != joinedSwitchFinishes(cut) || result.Shortage != expectedShort || result.ReleaseError != nil {
		t.Fatalf("switch event or error differs: event 17 %t, shortage %+v, error %v", result.Event17Complete, result.Shortage, err)
	}
	current := updateEventTestRead(t, j.scope.store.cell.path("payload", "handoff.json"))
	if row == "staged" {
		if !bytes.Equal(staged, current) {
			t.Fatal("the failed first round changed the staged handoff bytes")
		}
		return
	}
	journal, readErr := trust.DecodeSavedHandoff(string(current))
	updateHoldCheck(t, readErr)
	target := journal.Generations[j.copied.input.Generation]
	if target.State != row || target.UpdateBinding == nil || *target.UpdateBinding != update.BindingCommitment(j.binding) ||
		result.Binding != *target.UpdateBinding {
		t.Fatal("the on-disk publication does not have the expected state and binding")
	}
}

func checkEscapedSwitchRound(operation context.Context, t *testing.T, round port.Round,
	judge func(port.Switch) (update.HandoffSelection, error)) {
	t.Helper()
	if judge == nil {
		t.Fatal("the callback did not lend the real commit judge")
	}
	if err := round.CheckSource(operation); err != errUpdateCommandUnavailable {
		t.Errorf("expired source check returned %v", err)
	}
	if short, err := round.AppendCommit(operation, judge); err != errUpdateCommandUnavailable || short != (port.Shortage{}) {
		t.Errorf("expired append returned %v", err)
	}
	if err := round.Release(operation); err != errUpdateCommandUnavailable {
		t.Errorf("expired release returned %v", err)
	}
}

func checkJoinedSwitchReplies(operation context.Context, t *testing.T, released [2]<-chan bool, processes [3]*os.File, cut string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(operation, time.Second)
	defer cancel()
	for _, reply := range released {
		select {
		case got := <-reply:
			if want := joinedSwitchFinishes(cut); got != want {
				t.Errorf("restricted line saw release %t, want %t", got, want)
			}
		case <-ctx.Done():
			t.Fatal("restricted line did not end at callback return")
		}
	}
	if cut == "append_error" {
		for _, process := range processes {
			ready, err := unix.Poll([]unix.PollFd{{Fd: int32(process.Fd()), Events: unix.POLLIN}}, 0)
			updateHoldCheck(t, err)
			if ready != 0 {
				t.Fatal("closing the restricted lines signaled a child")
			}
		}
	}
}

func (j joinedCommandSwitch) recordAbort(operation context.Context, t *testing.T) {
	t.Helper()
	prep, plan := j.copied.input.updatePreparation, j.copied.input.plan
	handoff := plan.updatePlanIntent(prep).handoff
	staged := handoff.old
	staged.revision++
	staged.rows.target = updateTxnRow{id: handoff.target, state: updateTxnRowStaged}
	selection := updateTxnSelection{journal: staged, bridge: &updateTxnBridgeEvidence{
		current: staged, previous: handoff.old, old: handoff.old, count: 16,
	}}
	abort := updateAbortDecision{Operation: prep.OperationID, Generation: prep.Fence.Generation, Events: 16,
		Selected: plan.SourceGeneration, Revision: staged.revision, Reason: updateAbortFailedStep}
	updateHoldCheck(t, j.scope.store.recordUpdateAbort(operation, j.copied.subject.key, abort, func() (updateTxnSelection, error) {
		return selection, nil
	}))
}
