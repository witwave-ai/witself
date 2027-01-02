package localcell

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

type updateBudgetMeasurement struct {
	volume          updateCapacityVolume
	copy            updateCapacityUsage
	walSegmentBytes uint64
}

func measureUpdateBudgetVolume(ctx context.Context, root *os.File) (updateCapacityVolume, error) {
	volume, err := observeUpdateCapacityVolume(root)
	if err != nil {
		return updateCapacityVolume{}, err
	}
	if unit, err := updateReserveVolume(root); err != nil || unit != volume.blockSize {
		return updateCapacityVolume{}, errUpdateReserveUnsupported
	}
	if _, err := measureUpdateCapacityTree(ctx, root, ".", volume.blockSize, updateCapacityInstallation); err != nil {
		return updateCapacityVolume{}, err
	}
	return volume, nil
}

// A nil admission requests just the volume gate, before cold admission syncs.
func (s *updateCommandScope) measureUpdateBudget(ctx context.Context, installation string, admission *updateColdAdmission) (updateBudgetMeasurement, error) {
	return s.measureUpdateBudgetWith(ctx, installation, admission, nil)
}

func (s *updateCommandScope) measureUpdateBudgetWith(ctx context.Context, installation string, admission *updateColdAdmission,
	use func(updateBudgetMeasurement) error) (updateBudgetMeasurement, error) {
	var result updateBudgetMeasurement
	err := s.withCommandRead(ctx, func() error {
		hold := s.store.hold
		hold.mu.Lock()
		root := hold.directories[0]
		hold.mu.Unlock()
		if root == nil || root.Name() != s.store.scope.Root || installation != s.store.scope.InstallationID {
			return errUpdateStoreScope
		}
		volume, err := measureUpdateBudgetVolume(ctx, root)
		if err != nil {
			return err
		}
		result.volume = volume
		if admission == nil {
			return nil
		}
		w := admission.witness
		source := s.store.cold
		if admission.source != source || w.plan == nil ||
			w.initial.source.cell != source.cell || w.initial.source.hold != hold ||
			w.initial.source.installationID != installation || w.barrier.InstallationID != installation ||
			!w.barrier.validUpdateBarrier() || w.barrier.SourceDigest != w.initial.pg.updateColdDurableDigest() {
			return errUpdateColdChanged
		}
		if result.copy, err = measureUpdateCopy(ctx, root, w, volume.blockSize); err != nil {
			return err
		}
		pg, err := w.measureUpdatePGSource(ctx)
		if err != nil {
			return err
		}
		if pg.system != admission.sourceSystem || pg.settings != admission.settings || pg.walSegmentBytes != admission.walSegmentBytes {
			return errUpdateColdChanged
		}
		result.walSegmentBytes = pg.walSegmentBytes
		if use != nil {
			return use(result)
		}
		return nil
	})
	if err != nil {
		return updateBudgetMeasurement{}, err
	}
	return result, nil
}

const updateMeasuredOperationPeak = 0 // Not measured on a real cell yet; the plan adds nothing for it.

type updateStageBudget struct {
	revision, rows, trust, folders, inventory, target, binding, movements uint64
	images                                                                [4]uint64
	staged                                                                bool
	tree                                                                  updateRecordBudgetUse
}

type updateBudgetApproval struct {
	scope updateStoreScope
	stage updateStageBudget
	plan  updatePlan
	copy  updateCapacityUsage
	rows  []updateRecordBudgetRow
	use   [3]updateRecordBudgetUse
}

// The adapter closes over the expected writer observation and complete claims read before entry.
func (s *updateCommandScope) approveUpdateBudget(ctx context.Context, installation string, pair update.Pair, input updatePreparationInput,
	measure func(context.Context, uint64) (updateStageBudget, error),
) (updateBudgetApproval, update.BudgetReason, error) {
	var approved updateBudgetApproval
	reason := update.BudgetUnknown
	s.mu.Lock()
	source := s.sourceAdmission
	if source == nil || source.cold == nil || measure == nil {
		s.mu.Unlock()
		return approved, reason, errUpdateColdChanged
	}
	admission := source.cold
	s.mu.Unlock()
	_, err := s.measureUpdateBudgetWith(ctx, installation, admission, func(m updateBudgetMeasurement) error {
		plan, prep := input.plan, input.updatePreparation
		postgres := postgresVersionPattern.FindStringSubmatch(admission.postgresVersion)
		if len(postgres) == 0 || plan.SourcePostgreSQL != postgres[1] ||
			prep.Initial.Scope != s.store.scope || prep.Owner.Evidence() != s.store.owner ||
			pair.Source != update.Set(plan.Source) || pair.Target != update.Set(prep.Target) ||
			pair.Platform != plan.Platform || pair.TargetSchemas != plan.SchemaTo ||
			pair.MigrationDigest != plan.Migration.Digest || pair.LayoutVersion != prep.Owner.LayoutVersion ||
			pair.PrincipalLayoutVersion != prep.Owner.PrincipalLayoutVersion ||
			plan.SchemaFrom.Core != admission.coreVersion ||
			prep.SourceSystem != admission.sourceSystem || prep.Barrier != admission.witness.barrier ||
			prep.Barrier.Method == updateBarrierCensus && prep.Witness != prep.Barrier.Observer {
			return errUpdateColdChanged
		}
		history := source.reference
		if history.Lineage != prep.Initial.Lineage || history.Data != prep.Initial.Data ||
			(plan.SourceBinding == nil) != (history.binding.Operation == "") ||
			plan.SourceBinding != nil && *plan.SourceBinding != history.binding {
			return errUpdateReferenceImage
		}
		block := m.volume.blockSize
		stage, err := measure(ctx, block)
		if err != nil {
			return err
		}
		if stage.revision != prep.StopEpoch || stage.staged != plan.TargetStaged ||
			!stage.staged && (stage.tree.blocks == 0 || stage.tree.names == 0) {
			return errUpdateStoreRecord
		}
		expected := admission.witness.plan.source["manifest.json"]
		root := s.store.hold.directories[0]
		reader := updateCopySession{ctx: ctx, dir: root}
		manifest, err := reader.readCopyMember("manifest.json", updateStoreMaxBytes, &expected)
		if err != nil {
			return err
		}
		volume, err := observeUpdateCapacityVolume(root)
		if err != nil || volume.blockSize != block || volume.kind != m.volume.kind {
			return errUpdateCapacityUnknown
		}
		m.volume = volume
		estimated, sizes, estimateErr := s.store.estimateUpdatePreparationRecordBytes(input, block)
		rows, use, settlement, known := measureUpdateRecordBudget(estimated.updatePreparation, estimated.plan, manifest,
			block, m.walSegmentBytes, !history.counterPresent, history.binding.Operation == "", updateCapacityUsage{}, updateCapacityUsage{})
		if estimateErr != nil || !known {
			// Keep earlier refusals and the measured O bound ahead of unknown records.
			original := uint64(len(input.journal))
			sizes = []*uint64{&original, nil, nil}
		}
		o, lim := makeUpdateBudgetObservation(m, stage, history.Counter, plan.RevisionLimit, sizes, rows, &use, settlement)
		reason = update.CheckBudget(o, lim)
		if reason == update.BudgetFits {
			working, _ := update.CheckpointSpace(*o.SourceBytes)
			layout, _ := update.ReserveAllocation(max(working, *o.MeasuredPeakBytes), settlement, block)
			plan.ReserveBlockSize, plan.ReservedBytes, plan.SettlementBytes = block, layout.WorkingBytes, layout.SettlementBytes
			approved = updateBudgetApproval{s.store.scope, stage, plan, m.copy, rows, use}
		}
		return nil
	})
	if err != nil {
		return updateBudgetApproval{}, update.BudgetUnknown, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.failed || s.sourceAdmission != source || source.cold != admission {
		return updateBudgetApproval{}, update.BudgetUnknown, errUpdateCommandUnavailable
	}
	return approved, reason, nil
}

func makeUpdateBudgetObservation(m updateBudgetMeasurement, stage updateStageBudget, counter int, revisionLimit uint64,
	sizes []*uint64, rows []updateRecordBudgetRow, use *[3]updateRecordBudgetUse, settlement uint64,
) (update.BudgetObservation, update.BudgetLimits) {
	count, peak := uint64(max(0, counter)), uint64(updateMeasuredOperationPeak)
	o := update.BudgetObservation{
		Counter: &count, JournalRevision: &stage.revision, JournalRows: &stage.rows, TrustBytes: &stage.trust,
		GenerationFolders: &stage.folders, GenerationBytes: &stage.inventory, TargetBytes: &stage.target, TargetExists: &stage.staged,
		BindingRevision: &stage.binding, BindingMoves: &stage.movements,
		FreeBlocks: &m.volume.availableBlocks, BlockSize: &m.volume.blockSize, FreeInodes: &m.volume.freeInodes,
		SourceBytes: &m.copy.copyBytes, MeasuredPeakBytes: &peak, SettlementBytes: &settlement,
		JournalImages: [4]*uint64{&stage.images[0], &stage.images[1], &stage.images[2], &stage.images[3]},
		RecordBytes:   append([]*uint64(nil), sizes...),
	}
	lim := update.BudgetLimits{Counter: math.MaxInt, JournalRevision: revisionLimit, JournalRows: 1024,
		JournalImageBytes: updatePlanJournalMaxBytes, TrustBytes: updatePlanJournalMaxBytes,
		GenerationFolders: 4, GenerationBytes: 2 << 30, BindingRevision: math.MaxUint64,
		RecordBytes: []uint64{updatePlanJournalMaxBytes, updateStoreMaxBytes, updateStoreMaxBytes},
	}
	for _, row := range rows {
		amount := row.bytes
		o.RecordBytes = append(o.RecordBytes, &amount)
		lim.RecordBytes = append(lim.RecordBytes, row.limit)
	}
	due, block := &use[0], m.volume.blockSize
	if block != 0 && due.add(stage.tree.blocks, stage.tree.names) {
		for _, size := range sizes {
			if size == nil || !due.add(*size/block+min(*size%block, 1), 1) {
				return o, lim
			}
		}
		o.OtherBlocks = &due.blocks
		if m.copy.inodes <= math.MaxUint64-due.names {
			needed := due.names + m.copy.inodes
			o.NeededInodes = &needed
		}
	}
	return o, lim
}

func updateBudgetFenceTime() time.Time {
	return time.Date(9999, time.December, 31, 23, 59, 59, 999999999, time.UTC)
}

// Preserve the admitted journal and plan members. The estimate uses full
// widths for the values still to be issued, including the rounded allocation.
func (s updateStore) estimateUpdatePreparationRecordBytes(input updatePreparationInput, blockSize uint64) (updatePreparationInput, []*uint64, error) {
	if blockSize == 0 {
		return updatePreparationInput{}, nil, errUpdateCapacityUnknown
	}
	const fullWidthSettlement = 10_000_000_000_000_000_000
	layout, reason := update.ReserveAllocation(math.MaxInt64-math.MaxInt64%blockSize, fullWidthSettlement, blockSize)
	if reason != update.BudgetFits {
		return updatePreparationInput{}, nil, errUpdateCapacityUnknown
	}
	prep, plan := input.updatePreparation, input.plan
	prep.OperationID, prep.Fence.OperationID = updateCopyEstimateOperation, updateCopyEstimateOperation
	prep.Initial.Counter, prep.Fence.Generation = math.MaxInt, math.MaxInt
	prep.Fence.Since = updateBudgetFenceTime()
	prep.Witness.PID = math.MaxInt
	prep.Witness.StartIdentity = prep.Witness.BootID + "-" + strconv.FormatUint(math.MaxUint64, 10)
	if prep.Barrier.Method == updateBarrierCensus {
		prep.Barrier.Observer = prep.Witness
	}
	plan.JournalDigest = update.Digest(input.journal)
	plan.OperationDigest = updatePlanOperationDigest(prep.Initial.Scope, prep.OperationID)
	plan.Custody = update.CustodyIdentifier(prep.Initial.Scope.InstallationID, prep.OperationID, uint64(prep.Initial.Counter), prep.SourceInventory)
	plan.ReserveBlockSize, plan.ReservedBytes, plan.SettlementBytes = blockSize, layout.WorkingBytes, layout.SettlementBytes
	rawPlan, err := plan.updatePlanBytes(input.journal)
	if err != nil {
		return updatePreparationInput{}, nil, err
	}
	prep.BindingPlan = update.Digest(rawPlan)
	sizes, err := s.updatePreparationRecordBytes(prep, plan, input.journal)
	if err != nil {
		return updatePreparationInput{}, nil, err
	}
	return updatePreparationInput{prep, plan, input.journal}, sizes, nil
}

// Counts are the allocations before C, on forward settlement, and on abort.
// The three preparation records are measured separately.
type updateRecordBudgetRow struct {
	name         string
	bytes, limit uint64
	copies       [3]uint64
	alreadyNamed bool
}

type updateRecordBudgetUse struct{ blocks, names uint64 }

func (u *updateRecordBudgetUse) add(blocks, names uint64) bool {
	if blocks > math.MaxUint64-u.blocks || names > math.MaxUint64-u.names {
		return false
	}
	u.blocks += blocks
	u.names += names
	return true
}

func measureUpdateRecordBudget(prep updatePreparation, plan updatePlan, originalManifest []byte, block, segment uint64,
	counterAbsent, firstReference bool, metadata, tree updateCapacityUsage) ([]updateRecordBudgetRow, [3]updateRecordBudgetUse, uint64, bool) {
	const store, permit, sql, starts = updateStoreMaxBytes, updatePermitRecordMax, 16 << 10, update.FundedRecoveryStarts
	var use [3]updateRecordBudgetUse
	var manifest Manifest
	if block == 0 || segment < 1<<20 || segment > 1<<30 || segment&(segment-1) != 0 || json.Unmarshal(originalManifest, &manifest) != nil {
		return nil, use, 0, false
	}
	scope, op, generation := prep.Initial.Scope, prep.OperationID, prep.Fence.Generation
	size := func(v any) uint64 { raw, _ := json.Marshal(v); return uint64(len(raw)) }
	digest := strings.Repeat("a", 64)
	version := strings.Repeat("<", 1024) // All three measured version lines can use six JSON bytes per byte.
	manifest.PostgreSQLVersion, manifest.ServerVersion, manifest.WorkerVersion, manifest.LastVerifiedSchemaVersion = version, version, version, math.MaxInt
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return nil, use, 0, false
	}
	binding, validBinding := servicebinding.Encode(servicebinding.Record{Generation: prep.Generation, ActivationRevision: math.MaxUint64, Revision: math.MaxUint64})
	if !validBinding {
		return nil, use, 0, false
	}
	// A reference carries the committed binding's strings and numbers in
	// addition to its own identity. Size its zero-value binding before widening.
	ref := size(updateReferenceRecord{Scope: scope, Operation: op, Generation: generation, Lineage: prep.Initial.Lineage, Data: prep.Data}) +
		size(plan.IntentID) + size(scope.InstallationID) + size(op) + size("event_aaaaaaaaaaaaaaaa") +
		size(digest) + size(prep.Data) - 12 + size(generation) + size(16) - 2
	// Fixed wire overhead includes both moves, all keys, punctuation, and the
	// Final object; variable values are sized with the same JSON escaping.
	move := uint64(len(`{"Version":1,"Generation":,"InstallationID":,"OperationID":,"Root":,"Lineage":,"OldMove":{"From":"pg","To":"source/pg"},"NewMove":{"From":"copy/pg","To":"pg"},"OldData":,"NewData":,"OldControl":,"OldState":"exact","OldInventory":,"NewInventory":,"Witness":,"Final":{"Attempt":"attempt_aaaaaaaaaaaaaaaa","Digest":},"Target":{"postgresql_version":,"server_version":,"worker_version":,"last_verified_schema_version":}}`)) +
		size(generation) + size(scope.InstallationID) + size(op) + size(scope.Root) + size(prep.Initial.Lineage) + size(prep.Initial.Data) + size(prep.Data) +
		5*size(digest) + 3*size(version) + size(math.MaxInt)
	var virgin, first uint64
	if counterAbsent {
		virgin = 1
	}
	if firstReference {
		first = 1
	}
	fence := uint64(len(updateMaintenanceBytes(prep.Fence)))
	abort := uint64(len(updateDisposalRecordBytes(updateAbortDecision{op, generation, updateTxnEventLimit - 2, plan.SourceGeneration, math.MaxUint64, updateAbortDiscardConsent})))
	identity := updateDisposalIdentity{Device: math.MaxUint64, Inode: math.MaxUint64}
	control := [5]string{"4294967295", "4294967295", prep.SourceSystem, "shut down", "FFFFFFFF/FFFFFFFF"}
	disposal := uint64(len(updateDisposalRecordBytes(updateDisposalTicket{op, generation, prep.Data, plan.Custody, identity, identity, control})))
	terminal := size(updateTerminalRecord{1, op, updateTerminalCommitted, updateTxnEventLimit, "event_aaaaaaaaaaaaaaaa",
		generation, "", prep.Witness, prep.Fence.Since}) + max(size(prep.Initial.Data), size(prep.Data)) - 2
	at := prep.Fence.Since
	open := size(updateJournalEntry{Operation: "update", Step: "operation", State: "started", At: at, UpdateID: op}) + 1
	progressLines := func(step updateState) uint64 {
		line := updateJournalEntry{Operation: "update", Step: string(step), State: "started", At: at}
		started := size(line) + 1
		line.State = "done"
		return started + size(line) + 1
	}
	for _, step := range [...]updateState{updatePrepared, updateMaintenanceRequested, updateAcknowledged,
		updateQuiesced, updateRecoveryVerified, updateMigrating, updateActivated, updateHealthVerified} {
		open += progressLines(step)
	}
	closeLine := uint64(len(updateTerminalLine(at)))
	staging := uint64(1)
	if plan.TargetStaged {
		staging = 0
	}
	const claimWire = uint64(len(`{"Installation":,"Operation":,"Maintenance":,"Generation":,"Document":,"Location":1}`))
	claim := claimWire + size(scope.InstallationID) + size(op) + size(generation) + size(prep.Generation) + size(prep.Target.ManifestDigest)
	const setting = math.MaxInt32
	profile, err := renderUpdatePGConfig(updatePGSettings{setting, setting, setting, setting, setting},
		[]updatePGRole{updatePGBootstrap, updatePGMigrator, updatePGProof})
	if err != nil {
		return nil, use, 0, false
	}
	bootstrap, _ := updatePGRoleName(updatePGBootstrap)
	rows := []updateRecordBudgetRow{
		{"counter directory", block, block, [3]uint64{virgin}, false},
		{"counter and its pending replacement", size(updateCounter{scope, math.MaxInt}), store, [3]uint64{1 + virgin}, false},
		{"operation directory", block, block, [3]uint64{1}, false},
		{"maintenance fence", fence, maintenanceFenceMaxBytes, [3]uint64{1, 1, 1}, false},
		{"journal append with LF", open, 17 * 65536, [3]uint64{1}, true},
		{"journal settlement append with LF", progressLines(updateCommitted) + closeLine, 3 * 65536, [3]uint64{0, 1}, true},
		{"journal abort closure with LF", closeLine, 65536, [3]uint64{0, 0, 1}, true},
		{"event", store, store, [3]uint64{updateTxnEventLimit - 2, 2, 1}, false},
		{"proof and embedded receipts", store, store, [3]uint64{updateTxnEventLimit - 2, 2, 1}, false},
		{"permit parent", block, block, [3]uint64{1}, false},
		{"permit attempt directory", block, block, [3]uint64{updatePermitLimit, starts}, false},
		{"permit intent", permit, permit, [3]uint64{updatePermitLimit, starts}, false},
		{"permit binding", size(updatePermitBinding{digest, math.MaxInt32, "linux:00000000-0000-0000-0000-000000000000:18446744073709551615"}), permit, [3]uint64{updatePermitLimit, starts}, false},
		{"permit permission", size(updatePermitPermission{digest}), permit, [3]uint64{updatePermitLimit, starts}, false},
		{"PostgreSQL profile and socket directories", block, block, [3]uint64{2}, false},
		{"PostgreSQL private configuration", uint64(len(profile.main)), store, [3]uint64{1}, false},
		{"PostgreSQL initial HBA", uint64(len(profile.hba)), store, [3]uint64{1}, false},
		{"PostgreSQL recovery HBA", uint64(len(updatePGAccessLine(bootstrap))), store, [3]uint64{1}, false},
		{"PostgreSQL ident", uint64(len(profile.ident)), store, [3]uint64{1}, false},
		{"PostgreSQL log", updateProcessLogLimit, updateProcessLogLimit, [3]uint64{1}, false},
		{"SQL target", sql, sql, [3]uint64{1}, false},
		{"SQL final records", sql, sql, [3]uint64{0, 1 + starts}, false},
		{"copy witness", size(updateCopyWitness{op, generation, prep.Data, prep.Initial.Data, digest, digest, prep.SourceInventory, digest, math.MaxInt64}), updateCopyWitnessLimit, [3]uint64{1}, false},
		{"stage claim parent", block, block, [3]uint64{staging}, false},
		{"stage claims", claim, store, [3]uint64{2 * staging}, false},
		{"stage ticket parent and sweep directory", block, block, [3]uint64{2}, false},
		{"stage sweep ticket", store, store, [3]uint64{1}, false},
		{"trust replacement", updatePlanJournalMaxBytes, updatePlanJournalMaxBytes, [3]uint64{staging}, false},
		{"handoff replacement", updatePlanJournalMaxBytes, updatePlanJournalMaxBytes, [3]uint64{1, 0, 1}, false},
		{"entry", 1024, 1024, [3]uint64{1, 0, 1}, false},
		{"service binding before spend or on abort", uint64(len(binding)), servicebinding.MaxBytes, [3]uint64{1, 0, 1}, false},
		{"move ticket", move, store, [3]uint64{0, 1}, false},
		{"retained source folder", block, block, [3]uint64{0, 1}, false},
		{"serial manifest, reference, binding and entry replacement", max(uint64(len(manifestBytes))+1, ref, uint64(len(binding)), 1024), store, [3]uint64{0, 1}, false},
		{"first reference", ref, store, [3]uint64{0, first}, false},
		{"abort decision", abort, store, [3]uint64{0, 0, 1}, false},
		{"disposal ticket", disposal, store, [3]uint64{0, 0, 1}, false},
		{"disposal completion", uint64(len(updateDisposalRecordBytes(updateDisposalCompletion{digest}))), store, [3]uint64{0, 0, 1}, false},
		{"terminal", terminal, store, [3]uint64{0, 1, 1}, false},
		{"terminal pending residue after a cut", terminal, store, [3]uint64{0, 0, 1}, false},
		{"recovery WAL growth", segment, 1 << 30, [3]uint64{0, starts}, true},
	}
	for _, row := range rows {
		perFile := row.bytes/block + min(row.bytes%block, 1)
		for i, count := range row.copies {
			if count != 0 && (perFile > (math.MaxUint64-use[i].blocks)/count || count > math.MaxUint64-use[i].names) {
				return nil, [3]updateRecordBudgetUse{}, 0, false
			}
			use[i].blocks += count * perFile
			if !row.alreadyNamed {
				use[i].names += count
			}
		}
	}
	for _, stage := range [...]updateCapacityUsage{metadata, tree} {
		if stage.copyBytes%block != 0 || stage.copyBytes/block > math.MaxUint64-use[0].blocks || stage.inodes > math.MaxUint64-use[0].names {
			return nil, [3]updateRecordBudgetUse{}, 0, false
		}
		use[0].blocks += stage.copyBytes / block
		use[0].names += stage.inodes
	}
	settlement := max(use[1].blocks, use[2].blocks)
	if settlement > math.MaxUint64/block {
		return nil, [3]updateRecordBudgetUse{}, 0, false
	}
	return rows, use, settlement * block, true
}

type updateBudgetShortage struct{ Bytes, Inodes uint64 }

// WORK checks outstanding demand. Staging supplies its tree after the sweep.
func (s *updateCommandScope) checkUpdateWorkRoom(ctx context.Context, key updateTxnKey, due updateRecordBudgetUse, beforeAllocation bool, measure func(uint64) (updateRecordBudgetUse, error)) error {
	return s.withCommandRead(ctx, func() error {
		short, err := s.store.readUpdateBudgetRoom(ctx, key, due, beforeAllocation, false, measure)
		if err == nil && short != (updateBudgetShortage{}) {
			return errUpdateReserveInsufficient
		}
		return err
	})
}

// Settlement reads also run inside an existing command read or a starting
// hold. The release reading subtracts only the proved settlement remainder.
func (s updateStore) readUpdateSettlementRoom(ctx context.Context, key updateTxnKey, due updateRecordBudgetUse, release bool) (updateBudgetShortage, error) {
	return s.readUpdateBudgetRoom(updateOperation(ctx), key, due, false, release, nil)
}

// Forward uses the outstanding step's record budget. Only a recovery start
// can grow WAL. Its admitted plan bounds that growth even in a fresh holder.
func (s updateStore) readUpdateForwardBudgetRoom(ctx context.Context, key updateTxnKey, work updateForwardRoomWork) (updateBudgetShortage, error) {
	var short updateBudgetShortage
	err := s.withUpdateReserve(ctx, key, false, func(r *updateReserveSession, seen updateReserveState) error {
		if n, ok := seen.files[updateReserveWorkingName]; seen.phase != updateReserveAbsent && (!ok || n != 0 || seen.ledger != updateReserveRecordName) {
			return errUpdateReserveInvalid
		}
		due := updateForwardRoomDemand(work, r.block, r.approved.SettlementBytes)
		var err error
		short, err = readUpdateBudgetVolumeRoom(r, due, seen, false)
		return err
	})
	if err != nil {
		return updateBudgetShortage{}, err
	}
	if !s.checkUpdateStore(ctx) || s.hold.PublicationUnproved() {
		return updateBudgetShortage{}, errUpdateStoreScope
	}
	return short, nil
}

func updateForwardRoomDemand(work updateForwardRoomWork, block, settlement uint64) updateRecordBudgetUse {
	blocks := func(bytes uint64) uint64 { return bytes/block + min(bytes%block, 1) }
	record := blocks(updateStoreMaxBytes)
	switch work.step {
	case update.NextAppendCommit, update.NextAppendLanding:
		return updateRecordBudgetUse{2*record + blocks(65536), 2} // Proof, event, and journal append.
	case update.NextPublishTicket:
		return updateRecordBudgetUse{record, 1}
	case update.NextMoveSource, update.NextSyncSource, update.NextMoveCandidate, update.NextSyncCandidate,
		update.NextPublishManifest, update.NextAdvanceReference, update.NextSyncReference:
		var due updateRecordBudgetUse
		if work.layout == update.NextSourceLayout {
			due = updateRecordBudgetUse{1, 1} // Retained source directory.
		}
		if work.manifest == update.NextOriginal || work.reference == update.NextOriginal {
			// Visible publications only need syncs on replay.
			due.blocks += record
			due.names++
		}
		if work.manifest == update.NextOriginal && work.reference == update.NextOriginal {
			// A first reference can require its own allocation after the
			// manifest replacement has consumed space.
			due.blocks += record
			due.names++
		}
		return due
	case update.NextPersistSQL:
		return updateRecordBudgetUse{blocks(16 << 10), 1}
	case update.NextRecoverCandidate:
		// The plan includes a WAL segment for each funded start. Its
		// per-start share bounds one segment plus the permit records.
		return updateRecordBudgetUse{blocks(settlement / update.FundedRecoveryStarts), 4}
	}
	return updateRecordBudgetUse{}
}

func (s updateStore) readUpdateBudgetRoom(ctx context.Context, key updateTxnKey, due updateRecordBudgetUse, beforeAllocation, release bool, measure func(uint64) (updateRecordBudgetUse, error)) (updateBudgetShortage, error) {
	var short updateBudgetShortage
	err := s.withUpdateReserve(ctx, key, false, func(r *updateReserveSession, seen updateReserveState) error {
		if beforeAllocation {
			if seen.phase != updateReserveAbsent {
				return errUpdateReserveInvalid
			}
			layout, reason := update.ReserveAllocation(r.approved.WorkingBytes, r.approved.SettlementBytes, r.block)
			if reason != update.BudgetFits || !due.add(layout.Blocks, layout.Names) {
				return errUpdateCapacityUnknown
			}
		} else if n, ok := seen.files[updateReserveWorkingName]; !ok || n != 0 || seen.ledger != updateReserveRecordName {
			return errUpdateReserveInvalid
		}
		if measure != nil {
			tree, err := measure(r.block)
			if err != nil {
				return err
			}
			if !due.add(tree.blocks, tree.names) || !r.reserveNamed(r.dir, r.path) {
				return errUpdateCapacityUnknown
			}
		}
		var err error
		short, err = readUpdateBudgetVolumeRoom(r, due, seen, release)
		return err
	})
	if err != nil {
		return updateBudgetShortage{}, err
	}
	if !s.checkUpdateStore(ctx) || s.hold.PublicationUnproved() {
		return updateBudgetShortage{}, errUpdateStoreScope
	}
	return short, nil
}

func readUpdateBudgetVolumeRoom(r *updateReserveSession, due updateRecordBudgetUse, seen updateReserveState, release bool) (updateBudgetShortage, error) {
	volume, err := observeUpdateCapacityVolume(r.parent)
	if err != nil || volume.blockSize != r.block {
		return updateBudgetShortage{}, errUpdateCapacityUnknown
	}
	return calculateUpdateBudgetShortage(volume, due, seen, release)
}

func calculateUpdateBudgetShortage(volume updateCapacityVolume, due updateRecordBudgetUse, seen updateReserveState, release bool) (updateBudgetShortage, error) {
	blocks := due.blocks - min(due.blocks, volume.availableBlocks)
	if volume.blockSize == 0 || blocks > math.MaxUint64/volume.blockSize {
		return updateBudgetShortage{}, errUpdateCapacityUnknown
	}
	short := updateBudgetShortage{Bytes: blocks * volume.blockSize, Inodes: due.names - min(due.names, volume.freeInodes)}
	if release {
		for _, n := range seen.files { // The working file has been proved empty.
			short.Bytes -= min(short.Bytes, n)
		}
		short.Inodes -= min(short.Inodes, uint64(max(0, len(seen.files)-1)))
	}
	return short, nil
}
