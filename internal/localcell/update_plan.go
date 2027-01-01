//go:build linux

package localcell

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	updatePlanVersion = 1
	// The opaque image keeps the generation journal's own wire limit.
	updatePlanJournalMaxBytes = 8 << 20
	// updatePlanNoPriorDescriptor records that no service descriptor existed.
	updatePlanNoPriorDescriptor = "none"
)

type updatePlanAnchor struct {
	Document  string `json:"document"`
	Installed string `json:"installed"`
}

type updatePlanMigration struct {
	None   bool   `json:"none"`
	Digest string `json:"digest"`
}

// The existing preparation supplies the target set and row, lineage, and
// layouts. These values are shared with the plan without repeating them on disk.
type updatePlan struct {
	Version          int                        `json:"version"`
	JournalDigest    string                     `json:"journal_digest"`
	OperationDigest  string                     `json:"operation_digest"`
	IntentID         string                     `json:"intent_id"`
	Platform         update.Platform            `json:"platform"`
	Source           updateComponentSetIdentity `json:"source"`
	SchemaFrom       update.Schemas             `json:"schema_from"`
	SchemaTo         update.Schemas             `json:"schema_to"`
	Migration        updatePlanMigration        `json:"migration"`
	SourcePostgreSQL string                     `json:"source_postgresql"`
	TargetPostgreSQL string                     `json:"target_postgresql"`
	Channel          string                     `json:"channel"`
	ChannelAction    string                     `json:"channel_action"`
	ServiceEnabled   bool                       `json:"service_enabled"`
	Account          string                     `json:"account"`
	PriorDescriptor  string                     `json:"prior_descriptor"`
	SpaceReservation string                     `json:"space_reservation"`
	ReservedBytes    uint64                     `json:"reserved_bytes"`
	ReserveBlockSize uint64                     `json:"reserve_block_size"`
	SettlementBytes  uint64                     `json:"settlement_bytes"`
	Custody          string                     `json:"custody"`
	SourceGeneration string                     `json:"source_generation"`
	SourceEntry      string                     `json:"source_entry"`
	TargetAnchor     updatePlanAnchor           `json:"target_anchor"`
	TargetMember     update.HostMember          `json:"target_member"`
	RevisionLimit    uint64                     `json:"revision_limit"`
	SourceBinding    *update.Binding            `json:"source_binding"`
	// The caller projects the previously verified image for the decision model.
	SourceReceipt string `json:"source_receipt"`
	OtherRows     string `json:"other_rows"`
	TargetStaged  bool   `json:"target_staged"`

	// Read from the digest-checked journal image, never from the plan wire.
	journalRevision uint64
}

func updatePlanOperationDigest(scope updateStoreScope, operation string) string {
	raw, _ := json.Marshal([5]string{"witself-localcell-update-plan-operation-v1", scope.InstallationID, scope.Root, scope.UID, operation})
	return update.Digest(raw)
}

func (p updatePlan) updatePlanBytes(journal []byte) ([]byte, error) {
	if p.Version != updatePlanVersion || len(journal) == 0 || len(journal) > updatePlanJournalMaxBytes ||
		p.JournalDigest != update.Digest(journal) || !update.ValidDigest(p.OperationDigest) || !p.validUpdatePlan() {
		return nil, errUpdateStoreRecord
	}
	raw, err := json.Marshal(p)
	if err != nil || len(raw) > updateStoreMaxBytes {
		return nil, errUpdateStoreRecord
	}
	return raw, nil
}

func (p updatePlan) validUpdatePlan() bool {
	sourceMinor, sourceExact := updatePlanPostgreSQLMinor(p.SourcePostgreSQL)
	targetMinor, targetExact := updatePlanPostgreSQLMinor(p.TargetPostgreSQL)
	layout, reason := update.ReserveAllocation(p.ReservedBytes, p.SettlementBytes, p.ReserveBlockSize)
	if !updateTxnIDs(p.IntentID, p.ChannelAction, p.Account, p.SpaceReservation, p.Custody) ||
		(p.PriorDescriptor != updatePlanNoPriorDescriptor && !update.ValidDigest(p.PriorDescriptor)) ||
		!update.ValidSet(update.Set(p.Source)) || !matchesUpdatePlanGeneration(p.SourceGeneration, p.Source) ||
		!update.ValidDigest(p.SourceEntry) ||
		!update.ValidDigest(p.SourceReceipt) || !update.ValidDigest(p.OtherRows) ||
		!update.ValidDigest(p.TargetAnchor.Installed) || !update.ValidDigest(p.TargetAnchor.Document) ||
		p.Platform != (update.Platform{OS: "linux", Arch: "amd64"}) ||
		!sourceExact || !targetExact || targetMinor < sourceMinor ||
		reason != update.BudgetFits || layout.WorkingBytes != p.ReservedBytes ||
		layout.SettlementBytes != p.SettlementBytes || p.RevisionLimit < 4 ||
		!updateTxnValidSchemas(p.SchemaFrom, p.SchemaTo, updateTxnMigration{p.Migration.None, p.Migration.Digest}) {
		return false
	}
	switch p.Channel {
	case "shell", "homebrew", "linux_package", "msi", "unmanaged":
	default:
		return false
	}
	if b := p.SourceBinding; b != nil && (!update.ValidOperationIdentifier(b.Operation, b.Generation) ||
		!updateTxnIDs(b.Intent, b.Installation, b.HealthLink, b.CandidateData) || !b.ValidHealth()) {
		return false
	}

	return true
}

func updatePlanPostgreSQLMinor(version string) (uint64, bool) {
	minor, ok := strings.CutPrefix(version, "16.")
	n, err := strconv.ParseUint(minor, 10, 64)
	return n, ok && err == nil && strconv.FormatUint(n, 10) == minor
}

func matchesUpdatePlanGeneration(name string, set updateComponentSetIdentity) bool {
	return name == "stable-"+strconv.FormatUint(set.Sequence, 10)+"-"+set.ManifestDigest[:16]
}

func decodeUpdatePlan(data, journal []byte) (updatePlan, error) {
	var p updatePlan
	if len(data) > updateStoreMaxBytes || json.Unmarshal(data, &p) != nil {
		return updatePlan{}, errUpdateStoreRecord
	}
	canonical, err := p.updatePlanBytes(journal)
	if err != nil || !bytes.Equal(canonical, data) || !p.readUpdatePlanJournalRevision(journal) {
		return updatePlan{}, errUpdateStoreRecord
	}
	return p, nil
}

func (p *updatePlan) readUpdatePlanJournalRevision(journal []byte) bool {
	var image struct {
		Revision uint64 `json:"revision"`
	}
	if json.Unmarshal(journal, &image) != nil || image.Revision == 0 {
		return false
	}
	p.journalRevision = image.Revision
	return true
}

func (p updatePlan) matchesUpdatePreparation(prep updatePreparation) bool {
	if p.OperationDigest != updatePlanOperationDigest(prep.Initial.Scope, prep.OperationID) ||
		p.journalRevision != prep.StopEpoch ||
		p.Custody != update.CustodyIdentifier(prep.Initial.Scope.InstallationID, prep.OperationID, uint64(prep.Initial.Counter), prep.SourceInventory) ||
		p.TargetAnchor.Document != prep.Target.ManifestDigest || !update.ValidSet(update.Set(prep.Target)) ||
		!matchesUpdatePlanGeneration(prep.Generation, prep.Target) ||
		p.TargetMember.Role != "service_host" || !update.ValidDigest(p.TargetMember.Digest) ||
		!validUpdatePermitPath(p.TargetMember.EntryText(prep.Generation)) ||
		prep.Entry != p.TargetMember.EntryIdentity(prep.Generation, p.TargetAnchor.Document) ||
		!updateTxnValidIntent(p.updatePlanIntent(prep)) {
		return false
	}
	// Reuse the pair grammar for both exact PostgreSQL versions and for the
	// persisted pair's labels and bounds.
	pair := update.Pair{
		Source: update.Set(p.Source), Target: update.Set(prep.Target), OldestSourceSequence: p.Source.Sequence,
		Platform: p.Platform, EligibleSourceSchemas: []update.Schemas{p.SchemaFrom}, TargetSchemas: p.SchemaTo,
		PostgreSQLMajor: 16, LayoutVersion: prep.Owner.LayoutVersion, PrincipalLayoutVersion: prep.Owner.PrincipalLayoutVersion, MigrationDigest: p.Migration.Digest,
	}
	_, reason := update.AdmitPair([]update.Pair{pair}, update.Observed{
		Source: pair.Source, Target: pair.Target, Platform: p.Platform, InstalledSchemas: p.SchemaFrom,
		SourcePostgreSQL: p.SourcePostgreSQL, TargetPostgreSQL: p.TargetPostgreSQL,
		LayoutVersion: prep.Owner.LayoutVersion, PrincipalLayoutVersion: prep.Owner.PrincipalLayoutVersion, RunningRelease: "dev",
	})
	return reason == update.ReasonAllowed
}

// updatePreparationRecords returns the exact publication bytes in effect order.
func (s updateStore) updatePreparationRecords(p updatePreparation, plan updatePlan, journal []byte) ([3][]byte, error) {
	rawPlan, err := plan.updatePlanBytes(journal)
	if err != nil || p.BindingPlan != update.Digest(rawPlan) ||
		!plan.readUpdatePlanJournalRevision(journal) || !plan.matchesUpdatePreparation(p) {
		return [3][]byte{}, errUpdateStoreRecord
	}
	rawPrep, err := s.updatePreparationBytes(p)
	if err != nil || len(rawPrep) > updateStoreMaxBytes {
		return [3][]byte{}, errUpdateStoreRecord
	}
	return [3][]byte{journal, rawPlan, rawPrep}, nil
}

func (s updateStore) updatePreparationRecordBytes(p updatePreparation, plan updatePlan, journal []byte) ([]*uint64, error) {
	records, err := s.updatePreparationRecords(p, plan, journal)
	if err != nil {
		return nil, err
	}
	sizes := make([]*uint64, len(records))
	for i, record := range records {
		size := uint64(len(record))
		sizes[i] = &size
	}
	return sizes, nil
}

func (p updatePlan) updatePlanIntent(prep updatePreparation) updateTxnIntent {
	scope, _ := json.Marshal(prep.Initial.Scope)
	service := updateTxnServiceDisabled
	if p.ServiceEnabled {
		service = updateTxnServiceEnabled
	}
	retainedSource := p.updateReferenceSource()
	source := updateTxnRowID{retainedSource.generation, p.SourceEntry, p.Source}
	target := updateTxnRowID{prep.Generation, prep.Entry, prep.Target}
	var previousBinding update.Binding
	rows := updateTxnRows{
		source: updateTxnRow{id: source, state: updateTxnRowActivated, receipt: retainedSource.receipt},
		other:  p.OtherRows,
	}
	if p.TargetStaged {
		rows.target = updateTxnRow{id: target, state: updateTxnRowStaged}
	}
	if retainedSource.binding != nil {
		previousBinding = *retainedSource.binding
		rows.source.binding = update.BindingCommitment(previousBinding)
	}
	return updateTxnIntent{
		version: updateTxnVersion, id: p.IntentID,
		key:            updateTxnKey{prep.Initial.Scope.InstallationID, prep.OperationID, prep.Initial.Counter},
		priorHighWater: prep.Initial.Counter - 1, highWaterScope: update.Digest(scope), priorDescriptor: p.PriorDescriptor,
		platform: p.Platform.OS, principal: strconv.Itoa(prep.Owner.PrincipalLayoutVersion), account: p.Account,
		source: p.Source, target: prep.Target, layout: prep.Owner.LayoutVersion, pg: 16, schemaFrom: p.SchemaFrom, schemaTo: p.SchemaTo,
		channel: p.Channel, channelAction: p.ChannelAction, service: service,
		stopEpoch: prep.StopEpoch, sourceLineage: prep.Initial.Lineage, sourceData: prep.Initial.Data, stagedData: prep.Data,
		spaceReservation: p.SpaceReservation, reservedBytes: p.ReservedBytes, custody: p.Custody,
		migration: updateTxnMigration{p.Migration.None, p.Migration.Digest}, sourceBinding: previousBinding,
		handoff: updateTxnHandoffPlan{old: updateTxnProjection{prep.StopEpoch, rows}, target: target, limit: p.RevisionLimit},
	}
}

// updateTxnPreparation consumes only admitted stored records and the evaluator's owner.
func (p updatePlan) updateTxnPreparation(prep updatePreparation, evaluator updateTxnOwner) updateTxnPreparation {
	intent := p.updatePlanIntent(prep)
	evaluator.fence = prep.Fence
	return updateTxnPreparation{
		expected: intent, observed: intent, expectedOwner: prep.updateTxnOwner(), owner: evaluator,
		retained: updateTxnRetention{intent.highWaterScope, intent.sourceLineage, intent.sourceData, prep.Initial.Counter},
	}
}
