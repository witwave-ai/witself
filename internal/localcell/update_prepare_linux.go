//go:build linux

package localcell

import (
	"context"
	"errors"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const (
	updateIntentPrefix = "intent"
	updateSpacePrefix  = "space"
	updateDataPrefix   = "data"
)

type updatePreparationIDs struct{ intent, space, data string }

func newUpdatePreparationIDs() (updatePreparationIDs, error) {
	var ids [3]string
	for i, prefix := range [...]string{updateIntentPrefix, updateSpacePrefix, updateDataPrefix} {
		var err error
		ids[i], err = id.New(prefix)
		if err != nil {
			return updatePreparationIDs{}, err
		}
	}
	return updatePreparationIDs{intent: ids[0], space: ids[1], data: ids[2]}, nil
}

func buildUpdatePreparation(store *updateStore, values port.Preparation, admission *updateSourceAdmission,
	owner update.StableOwner, evaluator update.EvaluatorIdentity, reference updateReferenceObservation,
	operation string, since time.Time, ids updatePreparationIDs) (updatePreparationInput, error) {
	postgres := postgresVersionPattern.FindStringSubmatch(admission.postgresVersion)
	if len(postgres) == 0 || values.SchemaFrom.Core != admission.coreVersion {
		return updatePreparationInput{}, errUpdateStoreRecord
	}
	cold := admission.cold
	barrier := cold.witness.barrier
	journal := []byte(values.Journal)
	plan := updatePlan{
		Version: updatePlanVersion, JournalDigest: update.Digest(journal),
		OperationDigest: updatePlanOperationDigest(reference.Scope, operation), IntentID: ids.intent,
		Platform: update.Platform{OS: "linux", Arch: "amd64"}, Source: updateComponentSetIdentity(values.Source),
		SchemaFrom: values.SchemaFrom, SchemaTo: values.SchemaTo,
		Migration:        updatePlanMigration{None: values.Migration == "", Digest: values.Migration},
		SourcePostgreSQL: postgres[1], TargetPostgreSQL: values.PostgreSQL,
		Channel: values.Channel, ChannelAction: values.ChannelAction,
		ServiceEnabled: cold.enabled, Account: cold.account, PriorDescriptor: cold.priorDescriptor,
		SpaceReservation: ids.space, ReservedBytes: values.WorkingBytes,
		ReserveBlockSize: values.BlockSize, SettlementBytes: values.SettlementBytes,
		Custody:          update.CustodyIdentifier(reference.Scope.InstallationID, operation, uint64(reference.Counter), barrier.SourceDigest),
		SourceGeneration: values.SourceGeneration, SourceEntry: values.SourceEntry, SourceReceipt: values.SourceReceipt,
		TargetAnchor: updatePlanAnchor{Document: values.TargetDocument, Installed: values.TargetInstalled},
		TargetMember: values.Host, OtherRows: values.OtherRows, TargetStaged: values.TargetStaged,
	}
	var noBinding update.Binding
	if reference.binding != noBinding {
		plan.SourceBinding = &reference.binding
	}
	if !plan.readUpdatePlanJournalRevision(journal) {
		return updatePreparationInput{}, errUpdateStoreRecord
	}
	plan.RevisionLimit = plan.journalRevision + 3
	raw, err := plan.updatePlanBytes(journal)
	if err != nil {
		return updatePreparationInput{}, err
	}
	preparation := updatePreparation{
		Initial: reference.updateRetainedReference, OperationID: operation, SourceInventory: barrier.SourceDigest,
		SourceSystem: cold.sourceSystem, Owner: owner, Witness: update.PreparationWitness(evaluator),
		Fence:     maintenanceFence{Generation: reference.Counter, OperationID: operation, Since: since},
		StopEpoch: plan.journalRevision, Target: updateComponentSetIdentity(values.Target), Generation: values.TargetGeneration,
		Entry: values.Host.EntryIdentity(values.TargetGeneration, values.TargetDocument),
		Data:  ids.data, BindingPlan: update.Digest(raw), Barrier: barrier,
	}
	_, err = store.updatePreparationRecords(preparation, plan, journal)
	return updatePreparationInput{updatePreparation: preparation, plan: plan, journal: journal}, err
}

// readCommandRoom asks the budget for a prospective preparation. The scope
// keeps nothing of it, and Prepare builds its own.
func (s *updateCommandScope) readCommandRoom(ctx context.Context, values port.Preparation,
	measure func(context.Context, uint64, map[string]update.StageMember) (port.StageRoom, error)) (port.Room, error) {
	if s.store.heldByStartingHost() {
		return port.Room{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}
	}
	input, err := s.estimateCommandPreparation(ctx, values)
	if err != nil {
		return port.Room{}, updateAdmissionRefusal(ctx, err, updateAdmissionRoom)
	}
	pair := update.Pair{
		Source: values.Source, Target: values.Target, Platform: input.plan.Platform,
		TargetSchemas: values.SchemaTo, MigrationDigest: values.Migration,
		LayoutVersion: input.Owner.LayoutVersion, PrincipalLayoutVersion: input.Owner.PrincipalLayoutVersion,
	}
	approved, reason, err := s.approveUpdateBudget(ctx, s.store.scope.InstallationID, pair, input, func(ctx context.Context, block uint64) (updateStageBudget, error) {
		if measure == nil {
			return updateStageBudget{}, errUpdateCapacityUnknown
		}
		claims, err := s.store.readUpdateStageClaims(ctx)
		if err != nil {
			return updateStageBudget{}, err
		}
		stage, err := measure(ctx, block, claims)
		if err != nil {
			return updateStageBudget{}, err
		}
		if stage.Object != "" {
			return updateStageBudget{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonLeftoverUnexplained, Object: stage.Object}
		}
		// A new target takes one claim for its builder and one for the introduced tree.
		if !stage.Fits || !stage.Staged && updateStageObligations(claims)+2 > updateStageLimit {
			return updateStageBudget{}, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonNotEnoughSpace}
		}
		return updateStageBudget{
			revision: stage.Revision, rows: stage.Rows, trust: stage.TrustBytes,
			folders: stage.Folders, inventory: stage.FolderBytes, target: stage.TargetBytes,
			binding: stage.BindingBasis, movements: stage.BindingMovements, images: stage.Images,
			staged: stage.Staged, tree: updateRecordBudgetUse{stage.TreeBlocks, stage.TreeNames},
		}, nil
	})
	if err != nil {
		return port.Room{}, updateAdmissionRefusal(ctx, err, updateAdmissionRoom)
	}
	if reason != update.BudgetFits {
		return port.Room{}, updateBudgetRefusal(reason)
	}
	return port.Room{
		WorkingBytes: approved.plan.ReservedBytes, SettlementBytes: approved.plan.SettlementBytes, BlockSize: approved.plan.ReserveBlockSize,
		DueBlocks: approved.use[0].blocks, DueNames: approved.use[0].names, CopyNames: approved.copy.inodes,
	}, nil
}

// updateBudgetRefusal lists the reasons that more room can cure. Any other
// reason is unclear, so a missing measurement never asks for a larger disk.
func updateBudgetRefusal(reason update.BudgetReason) *update.Refusal {
	refusal := &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear, Cause: errors.New("localcell: update budget: " + string(reason))}
	switch reason {
	case update.BudgetBlocks, update.BudgetInodes, update.BudgetPrivateCopy, update.BudgetSettlement,
		update.BudgetGenerationFolders, update.BudgetGenerationBytes:
		refusal.Token, refusal.Reason = update.ResultRefused, update.ReasonNotEnoughSpace
	}
	return refusal
}

// estimateCommandPreparation builds the prospective preparation. The budget
// widens its number, operation, time and amounts to their full width.
func (s *updateCommandScope) estimateCommandPreparation(ctx context.Context, values port.Preparation) (updatePreparationInput, error) {
	var input updatePreparationInput
	err := s.withCommandRead(ctx, func() error {
		store := s.store
		s.mu.Lock()
		admission := s.sourceAdmission
		kept := !s.prepareAttempted && !s.coldAdmitting && admission != nil && admission.cold != nil &&
			admission.cold.source == store.cold && admission.cold.witness.plan != nil
		s.mu.Unlock()
		if !kept {
			return errUpdateColdChanged
		}
		owner, reason := store.cell.readUpdateStableOwner(ctx, store.hold)
		switch reason {
		case updateTxnMissingExclusion:
			return errUpdateStoreScope
		case updateTxnStableMemberUnreadable:
			return errUpdateOwnerUnreadable
		}
		evaluator, err := currentUpdateEvaluator()
		if err != nil {
			return err
		}
		reference := admission.reference
		reference.Counter++
		operation, err := id.New("update")
		if err != nil {
			return err
		}
		ids, err := newUpdatePreparationIDs()
		if err != nil {
			return err
		}
		// Any valid layout will do here: one-byte blocks in equal pieces.
		values.WorkingBytes, values.SettlementBytes, values.BlockSize = 1, 1<<10, 1
		input, err = buildUpdatePreparation(store, values, admission, owner, evaluator, reference, operation, updateBudgetFenceTime(), ids)
		return err
	})
	if err != nil {
		return updatePreparationInput{}, err
	}
	return input, nil
}

func (s *updateCommandScope) prepareCommandUpdate(ctx context.Context, values port.Preparation) (port.Prepared, error) {
	if s.store.heldByStartingHost() {
		return port.Prepared{}, &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}
	}
	var prepared port.Prepared
	err := s.withCommandEffect(ctx, false, func() error {
		store := s.store
		s.mu.Lock()
		admission := s.sourceAdmission
		if s.prepareAttempted || s.coldAdmitting || admission == nil || admission.cold == nil ||
			admission.cold.source != store.cold || admission.cold.witness.plan == nil {
			s.mu.Unlock()
			return errUpdateColdChanged
		}
		s.prepareAttempted = true
		s.mu.Unlock()

		owner, reason := store.cell.readUpdateStableOwner(ctx, store.hold)
		switch reason {
		case updateTxnMissingExclusion:
			return errUpdateStoreScope
		case updateTxnStableMemberUnreadable:
			return errUpdateOwnerUnreadable
		}
		evaluator, err := currentUpdateEvaluator()
		if err != nil {
			return err
		}
		trial := admission.reference
		trial.Counter++
		operation, err := id.New("update")
		if err != nil {
			return err
		}
		trialIDs, err := newUpdatePreparationIDs()
		if err != nil {
			return err
		}
		if _, err := buildUpdatePreparation(store, values, admission, owner, evaluator, trial, operation, time.Now().UTC().Round(0), trialIDs); err != nil {
			return err
		}
		if _, err := store.spendUpdateGeneration(ctx, admission.reference.spendMinimum()); err != nil {
			return err
		}
		source := updateReferenceSource{generation: values.SourceGeneration, receipt: values.SourceReceipt}
		kept := admission.reference
		var noBinding update.Binding
		if kept.binding != noBinding {
			source.commitment = update.BindingCommitment(kept.binding)
		}
		reference, err := store.currentUpdateReference(ctx, source, nil, false)
		if err != nil {
			return err
		}
		if reference.Lineage != kept.Lineage || reference.Data != kept.Data {
			return errUpdateReferenceImage
		}
		since := time.Now().UTC().Round(0)
		ids, err := newUpdatePreparationIDs()
		if err != nil {
			return err
		}
		input, err := buildUpdatePreparation(store, values, admission, owner, evaluator, reference, store.operation, since, ids)
		if err != nil {
			return err
		}
		if err := store.publishUpdatePreparation(ctx, input); err != nil {
			return err
		}
		s.mu.Lock()
		if !s.closed {
			s.preparation = &input
		}
		s.mu.Unlock()
		prepared = port.Prepared{UpdateID: input.OperationID, Generation: uint64(input.Initial.Counter)}
		return nil
	})
	if err != nil {
		return port.Prepared{}, err
	}
	return prepared, nil
}

func (s *updateCommandScope) openCommandUpdate(ctx context.Context) error {
	if s.store.heldByStartingHost() {
		return &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost, Cause: errUpdateStartingHost}
	}
	return s.withCommandEffect(ctx, false, func() error {
		s.mu.Lock()
		input := s.preparation
		s.mu.Unlock()
		if input == nil {
			return errUpdatePartialState
		}
		log, err := s.store.cell.readUpdateLog(ctx)
		if err != nil {
			return err
		}
		_, err = s.store.openUpdateLog(ctx, *input, log)
		return err
	})
}

// withCommandEffect keeps the effect's own result when the exit check reports
// a cancellation or a lost scope. Behind the opening line nothing is refused.
func (s *updateCommandScope) withCommandEffect(ctx context.Context, opened bool, effect func() error) error {
	var reached bool
	var workErr error
	err := s.withCommandRead(ctx, func() error {
		reached = true
		workErr = effect()
		return workErr
	})
	return s.answerCommandEffect(ctx, opened, reached, workErr, err)
}

func (s *updateCommandScope) answerCommandEffect(ctx context.Context, opened, reached bool, workErr, err error) error {
	s.mu.Lock()
	lost := s.failed || s.closed
	s.mu.Unlock()
	if lost || !reached && updateAdmissionLockLost(err) {
		reason := update.ReasonLockLost
		if workErr != nil && !updateAdmissionLockLost(workErr) {
			reason = update.ReasonStateUnclear
		}
		return &update.Refusal{Token: update.ResultUnfinished, Reason: reason, Cause: err}
	}
	if reached && workErr == nil {
		return nil
	}
	var kept *update.Refusal
	if opened && errors.As(workErr, &kept) {
		return kept
	}
	if !reached || ctx.Err() != nil {
		token := update.ResultRefused
		if opened {
			token = update.ResultNotUpdated
		}
		return &update.Refusal{Token: token, Reason: update.ReasonStopped, Cause: err}
	}
	if opened {
		return &update.Refusal{Token: update.ResultNotUpdated, Reason: update.ReasonStepFailed, Cause: workErr}
	}
	return &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear, Cause: workErr}
}
