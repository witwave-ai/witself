//go:build linux

package localcell

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

func updatePlanFixture(prep updatePreparation) (updatePlan, []byte) {
	plan := updatePlan{
		Version: updatePlanVersion, OperationDigest: updatePlanOperationDigest(prep.Initial.Scope, prep.OperationID), IntentID: "intent", Platform: update.Platform{OS: "linux", Arch: "amd64"},
		Source:     updateComponentSetIdentity{ManifestDigest: strings.Repeat("b", 64), Channel: prep.Target.Channel, Sequence: prep.Target.Sequence - 1, Tag: "v1"},
		SchemaFrom: update.Schemas{Core: 70, Sync: 30}, SchemaTo: update.Schemas{Core: 70, Sync: 30},
		Migration:        updatePlanMigration{None: true},
		SourcePostgreSQL: "16.9", TargetPostgreSQL: "16.10", Channel: "linux_package", ChannelAction: "managed", ServiceEnabled: true,
		Account: "account", PriorDescriptor: update.Digest([]byte("descriptor")), SpaceReservation: "reserve",
		ReservedBytes: 4096, ReserveBlockSize: 4096, SettlementBytes: 32 * 4096,
		Custody:      updatePlanFixtureCustody(prep),
		SourceEntry:  strings.Repeat("c", 64),
		TargetAnchor: updatePlanAnchor{Document: prep.Target.ManifestDigest, Installed: strings.Repeat("d", 64)}, RevisionLimit: prep.StopEpoch + 3,
		TargetMember: update.HostMember{Path: "bin/host", Role: "service_host", Size: 3, Digest: strings.Repeat("e", 64)},
	}
	plan.SourceGeneration = "stable-" + strconv.FormatUint(plan.Source.Sequence, 10) + "-" + plan.Source.ManifestDigest[:16]
	journal := makeUpdatePlanJournal(&plan, prep, 0)
	return plan, journal
}

func updatePlanFixtureCustody(prep updatePreparation) string {
	return update.CustodyIdentifier(prep.Initial.Scope.InstallationID, prep.OperationID, uint64(prep.Initial.Counter), prep.SourceInventory)
}

func bindUpdatePlanFixture(t *testing.T, prep *updatePreparation, plan updatePlan, journal []byte) {
	t.Helper()
	data, err := plan.updatePlanBytes(journal)
	updateHoldCheck(t, err)
	prep.BindingPlan = update.Digest(data)
}

// Build the v2 journal wire independently, without a trust package dependency.
func makeUpdatePlanJournal(plan *updatePlan, prep updatePreparation, size int) []byte {
	type identity struct {
		Device uint64 `json:"device"`
		Inode  uint64 `json:"inode"`
		Size   int64  `json:"size"`
		Digest string `json:"digest"`
	}
	type receipt struct {
		Version     int      `json:"version"`
		Generation  string   `json:"generation"`
		Host        string   `json:"host"`
		Args        []string `json:"args"`
		Identity    identity `json:"identity"`
		ActivatedAt string   `json:"activated_at"`
	}
	type predecessor struct {
		Revision   uint64 `json:"activation_revision"`
		Generation string `json:"generation"`
	}
	type row struct {
		Revision    uint64           `json:"activation_revision"`
		Predecessor *predecessor     `json:"predecessor"`
		Receipt     *receipt         `json:"receipt"`
		Anchor      updatePlanAnchor `json:"staging_anchor"`
		State       string           `json:"state"`
		Binding     *string          `json:"update_binding"`
	}

	source := &receipt{1, plan.SourceGeneration, "/cell/service_host", []string{""},
		identity{1, 2, 3, strings.Repeat("f", 64)}, "2026-12-30T00:00:00Z"}
	revision := prep.StopEpoch
	rows := map[string]row{
		plan.SourceGeneration: {revision, &predecessor{}, source,
			updatePlanAnchor{plan.Source.ManifestDigest, strings.Repeat("a", 64)}, "activated", nil},
	}
	if plan.SourceBinding != nil {
		current := rows[plan.SourceGeneration]
		binding := update.BindingCommitment(*plan.SourceBinding)
		current.Binding = &binding
		rows[plan.SourceGeneration] = current
	}
	if plan.TargetStaged {
		rows[prep.Generation] = row{Anchor: plan.TargetAnchor, State: "staged"}
	}
	raw, _ := json.Marshal(map[string]any{"generations": rows, "revision": revision, "version": 2})
	if size > len(raw) {
		source.Args[0] = strings.Repeat("x", size-len(raw))
		raw, _ = json.Marshal(map[string]any{"generations": rows, "revision": revision, "version": 2})
	}
	rawReceipt, _ := json.Marshal(source)
	plan.SourceReceipt = update.Digest(rawReceipt)
	plan.OtherRows = update.Digest([]byte("{}"))
	plan.JournalDigest = update.Digest(raw)
	return raw
}

func TestUpdatePlanCanonicalText(t *testing.T) {
	prep := updateStorePreparationFixture(t, newUpdatePlanTestStore(t)).updatePreparation
	plan, journal := updatePlanFixture(prep)
	raw, err := plan.updatePlanBytes(journal)
	updateHoldCheck(t, err)
	golden := `{"version":1,"journal_digest":"@JOURNAL@","operation_digest":"@OPERATION@","intent_id":"intent","platform":{"OS":"linux","Arch":"amd64"},"source":{"manifest_digest":"@B@","channel":"stable","sequence":1,"tag":"v1"},"schema_from":{"Core":70,"Sync":30},"schema_to":{"Core":70,"Sync":30},"migration":{"none":true,"digest":""},"source_postgresql":"16.9","target_postgresql":"16.10","channel":"linux_package","channel_action":"managed","service_enabled":true,"account":"account","prior_descriptor":"@DESCRIPTOR@","space_reservation":"reserve","reserved_bytes":4096,"reserve_block_size":4096,"settlement_bytes":131072,"custody":"@CUSTODY@","source_generation":"stable-1-bbbbbbbbbbbbbbbb","source_entry":"@C@","target_anchor":{"document":"@A@","installed":"@D@"},"target_member":{"path":"bin/host","role":"service_host","size":3,"digest":"@E@"},"revision_limit":10,"source_binding":null,"source_receipt":"@RECEIPT@","other_rows":"@OTHER@","target_staged":false}`
	golden = strings.NewReplacer("@JOURNAL@", update.Digest(journal), "@OPERATION@", plan.OperationDigest, "@RECEIPT@", plan.SourceReceipt,
		"@OTHER@", update.Digest([]byte("{}")), "@A@", strings.Repeat("a", 64), "@B@", strings.Repeat("b", 64),
		"@C@", strings.Repeat("c", 64), "@D@", strings.Repeat("d", 64), "@E@", strings.Repeat("e", 64),
		"@DESCRIPTOR@", plan.PriorDescriptor, "@CUSTODY@", plan.Custody).Replace(golden)
	if !bytes.Equal(raw, []byte(golden)) {
		t.Fatal("canonical plan text changed")
	}
	got, err := decodeUpdatePlan([]byte(golden), journal)
	if err != nil || got.journalRevision != prep.StopEpoch {
		t.Fatal("canonical plan failed to decode")
	}
	got.journalRevision = 0
	if got != plan {
		t.Fatal("decoded plan changed its wire fields")
	}
}

func newUpdatePlanTestStore(t *testing.T) *updateStore {
	t.Helper()
	s := newUpdateStoreFixture(t)
	return &s
}

func TestUpdatePlanStrictWire(t *testing.T) {
	prep := updateStorePreparationFixture(t, newUpdatePlanTestStore(t)).updatePreparation
	plan, journal := updatePlanFixture(prep)
	raw, err := plan.updatePlanBytes(journal)
	updateHoldCheck(t, err)
	for _, row := range []struct {
		name, old, replacement string
	}{
		{"unknown", `"version":1`, `"future":1,"version":1`},
		{"duplicate", `"version":1`, `"version":1,"version":1`},
		{"wrong_order", `"account":"account","prior_descriptor":"` + plan.PriorDescriptor + `"`, `"prior_descriptor":"` + plan.PriorDescriptor + `","account":"account"`},
		{"second_document", `"target_staged":false}`, `"target_staged":false}{}`},
		{"non_canonical_space", `"version":1`, `"version": 1`},
		{"unknown_nested", `"none":true`, `"unknown":false,"none":true`},
		{"duplicate_nested", `"none":true`, `"none":true,"none":true`},
		{"omitted_false", `,"target_staged":false`, ""},
		{"explicit_null_boolean", `"target_staged":false`, `"target_staged":null`},
		{"omitted_reserve_block_size", `"reserve_block_size":4096,`, ""},
		{"omitted_settlement_bytes", `"settlement_bytes":131072,`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := bytes.Replace(raw, []byte(row.old), []byte(row.replacement), 1)
			if bytes.Equal(changed, raw) {
				t.Fatal("wire mutation did not reach its member")
			}
			if _, err := decodeUpdatePlan(changed, journal); err == nil {
				t.Fatal("reader admitted altered wire form")
			}
		})
	}
}

func TestUpdatePlanBounds(t *testing.T) {
	prep := updateStorePreparationFixture(t, newUpdatePlanTestStore(t)).updatePreparation
	plan, journal := updatePlanFixture(prep)
	for _, row := range []struct {
		name   string
		change func(*updatePlan)
	}{
		{"version", func(p *updatePlan) { p.Version++ }},
		{"journal_digest", func(p *updatePlan) { p.JournalDigest = strings.Repeat("f", 64) }},
		{"operation_digest", func(p *updatePlan) { p.OperationDigest = "short" }},
		{"intent_id", func(p *updatePlan) { p.IntentID = "bad/id" }},
		{"platform_os", func(p *updatePlan) { p.Platform.OS = "freebsd" }},
		{"platform_arch", func(p *updatePlan) { p.Platform.Arch = "arm64" }},
		{"source_document", func(p *updatePlan) { p.Source.ManifestDigest = strings.Repeat("B", 64) }},
		{"source_channel", func(p *updatePlan) { p.Source.Channel = strings.Repeat("s", 65) }},
		{"source_sequence", func(p *updatePlan) { p.Source.Sequence = 0 }},
		{"source_tag", func(p *updatePlan) { p.Source.Tag = strings.Repeat("s", 129) }},
		{"source_core", func(p *updatePlan) { p.SchemaFrom.Core = -1 }},
		{"source_sync", func(p *updatePlan) { p.SchemaFrom.Sync = -1 }},
		{"target_core", func(p *updatePlan) { p.SchemaTo.Core-- }},
		{"target_sync", func(p *updatePlan) { p.SchemaTo.Sync-- }},
		{"migration_kind", func(p *updatePlan) { p.Migration.None = false }},
		{"migration_digest", func(p *updatePlan) { p.Migration.Digest = strings.Repeat("f", 64) }},
		{"source_postgresql", func(p *updatePlan) { p.SourcePostgreSQL = "16.09" }},
		{"target_postgresql", func(p *updatePlan) { p.TargetPostgreSQL = "16.010" }},
		{"postgresql_downgrade", func(p *updatePlan) { p.TargetPostgreSQL = "16.8" }},
		{"channel", func(p *updatePlan) { p.Channel = "unknown" }},
		{"channel_action", func(p *updatePlan) { p.ChannelAction = "" }},
		{"account", func(p *updatePlan) { p.Account = "" }},
		{"prior_descriptor", func(p *updatePlan) { p.PriorDescriptor = "" }},
		{"prior_descriptor_label", func(p *updatePlan) { p.PriorDescriptor = "descriptor" }},
		{"reservation", func(p *updatePlan) { p.SpaceReservation = "" }},
		{"no_reservation_bytes", func(p *updatePlan) { p.ReservedBytes = 0 }},
		{"oversize_reservation", func(p *updatePlan) { p.ReservedBytes = math.MaxInt64 + 1 }},
		{"unrounded_reservation", func(p *updatePlan) { p.ReservedBytes++ }},
		{"no_reserve_block_size", func(p *updatePlan) { p.ReserveBlockSize = 0 }},
		{"oversize_reserve_block_size", func(p *updatePlan) { p.ReserveBlockSize = math.MaxInt64 + 1 }},
		{"no_settlement_bytes", func(p *updatePlan) { p.SettlementBytes = 0 }},
		{"oversize_settlement", func(p *updatePlan) { p.SettlementBytes = math.MaxUint64 }},
		{"unrounded_settlement", func(p *updatePlan) { p.SettlementBytes++ }},
		{"custody", func(p *updatePlan) { p.Custody = "" }},
		{"source_generation", func(p *updatePlan) { p.SourceGeneration = "stable-3-bbbbbbbbbbbbbbbb" }},
		{"source_entry", func(p *updatePlan) { p.SourceEntry = "" }},
		{"anchor_document", func(p *updatePlan) { p.TargetAnchor.Document = "short" }},
		{"anchor_installed", func(p *updatePlan) { p.TargetAnchor.Installed = "short" }},
		{"minimum_revision_limit", func(p *updatePlan) { p.RevisionLimit = 3 }},
		{"prior_binding", func(p *updatePlan) { p.SourceBinding = &update.Binding{} }},
		{"receipt", func(p *updatePlan) { p.SourceReceipt = "short" }},
		{"remaining_rows", func(p *updatePlan) { p.OtherRows = "short" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := plan
			row.change(&changed)
			raw, err := json.Marshal(changed)
			updateHoldCheck(t, err)
			if _, err := decodeUpdatePlan(raw, journal); err == nil {
				t.Fatal("reader admitted out-of-bound member")
			}
		})
	}
}

func TestUpdatePlanPreparationAgreement(t *testing.T) {
	s := newUpdatePlanTestStore(t)
	input := updateStorePreparationFixture(t, s)
	for _, row := range []struct {
		name   string
		change func(*updatePreparationInput)
	}{
		{"plan_digest", func(v *updatePreparationInput) { v.BindingPlan = strings.Repeat("f", 64) }},
		{"operation_scope", func(v *updatePreparationInput) {
			v.OperationID = "another-operation"
			v.Fence.OperationID = v.OperationID
		}},
		{"anchor_document", func(v *updatePreparationInput) {
			v.plan.TargetAnchor.Document = strings.Repeat("f", 64)
			bindUpdatePlanFixture(t, &v.updatePreparation, v.plan, v.journal)
		}},
		{"target_channel", func(v *updatePreparationInput) { v.Target.Channel = "different" }},
		{"target_generation", func(v *updatePreparationInput) { v.Generation = "different-generation" }},
		{"owner_layout", func(v *updatePreparationInput) { v.Owner.LayoutVersion++ }},
		{"owner_principal_layout", func(v *updatePreparationInput) { v.Owner.PrincipalLayoutVersion = 0 }},
		{"revision_headroom", func(v *updatePreparationInput) {
			v.plan.RevisionLimit--
			bindUpdatePlanFixture(t, &v.updatePreparation, v.plan, v.journal)
		}},
		{"service_enablement_commitment", func(v *updatePreparationInput) { v.plan.ServiceEnabled = false }},
		{"pre_staged_commitment", func(v *updatePreparationInput) { v.plan.TargetStaged = true }},
		{"second_anchor_commitment", func(v *updatePreparationInput) { v.plan.TargetAnchor.Installed = strings.Repeat("c", 64) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed := input
			row.change(&changed)
			if _, err := s.updatePreparationRecords(changed.updatePreparation, changed.plan, changed.journal); err == nil {
				t.Fatal("admitted mismatched preparation and plan")
			}
		})
	}
}

func TestUpdatePlanAbsentPriorDescriptor(t *testing.T) {
	s := newUpdatePlanTestStore(t)
	input := updateStorePreparationFixture(t, s)
	input.plan.PriorDescriptor = updatePlanNoPriorDescriptor
	bindUpdatePlanFixture(t, &input.updatePreparation, input.plan, input.journal)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), input))
	_, plan, err := s.readUpdatePreparationSet(t.Context(), s.cell.path("journal", "updates", input.OperationID))
	if err != nil || plan.PriorDescriptor != updatePlanNoPriorDescriptor {
		t.Fatal("explicit descriptor absence did not survive publication")
	}
}

func TestUpdatePlanModelConversion(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(strconv.FormatBool(bound), func(t *testing.T) {
			s := newUpdatePlanTestStore(t)
			if bound {
				_, err := s.spendUpdateGeneration(t.Context(), 0)
				updateHoldCheck(t, err)
			}
			input := updateStorePreparationFixture(t, s)
			if bound {
				input.plan.SchemaTo = update.Schemas{Core: 71, Sync: 31}
				input.plan.Migration = updatePlanMigration{Digest: strings.Repeat("e", 64)}
				input.plan.SourceBinding = &update.Binding{
					Intent: "previous-intent", Installation: s.scope.InstallationID, Operation: "previous-operation",
					Generation: 2, HealthLink: "previous-health", HealthRevision: 16, HealthProof: update.Digest([]byte("previous-proof")),
					CandidateData: input.Initial.Data,
				}
				input.plan.ServiceEnabled, input.plan.TargetStaged = false, true
				input.journal = makeUpdatePlanJournal(&input.plan, input.updatePreparation, 0)
				bindUpdatePlanFixture(t, &input.updatePreparation, input.plan, input.journal)
			}
			updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), input))
			prep, plan, err := s.readUpdatePreparationSet(t.Context(), s.cell.path("journal", "updates", input.OperationID))
			updateHoldCheck(t, err)
			evaluator := input.updateTxnOwner()
			evaluator.process, evaluator.pid = updateTxnTestBoot+"-86", 77
			evaluator.fence = maintenanceFence{}
			got := plan.updateTxnPreparation(prep, evaluator)
			if !updateTxnPrepare(got) || updateTxnCompareOwner(got.expectedOwner, got.owner, updateTxnFresh{}) != 0 {
				t.Fatal("stored records did not reconstruct an admissible prepared model")
			}
			scopeBytes, err := json.Marshal(input.Initial.Scope)
			updateHoldCheck(t, err)
			scope := update.Digest(scopeBytes)
			service := updateTxnServiceEnabled
			var previousBinding update.Binding
			var sourceCommitment string
			var targetRow updateTxnRow
			source := updateTxnRowID{input.plan.SourceGeneration, input.plan.SourceEntry, input.plan.Source}
			target := updateTxnRowID{input.Generation, input.Entry, input.Target}
			if bound {
				service = updateTxnServiceDisabled
				previousBinding = *input.plan.SourceBinding
				sourceCommitment = update.BindingCommitment(previousBinding)
				targetRow = updateTxnRow{id: target, state: updateTxnRowStaged}
			}
			intent := updateTxnIntent{
				version: 1, id: "intent", key: updateTxnKey{s.scope.InstallationID, input.OperationID, input.Initial.Counter},
				priorHighWater: input.Initial.Counter - 1, highWaterScope: scope, priorDescriptor: input.plan.PriorDescriptor, account: "account",
				platform: "linux", principal: "1", source: input.plan.Source, target: input.Target, layout: 1, pg: 16,
				schemaFrom: update.Schemas{Core: 70, Sync: 30}, schemaTo: input.plan.SchemaTo,
				channel: "linux_package", channelAction: "managed", service: service, stopEpoch: 7,
				sourceLineage: input.Initial.Lineage, sourceData: input.Initial.Data, stagedData: input.Data,
				spaceReservation: "reserve", custody: updatePlanFixtureCustody(input.updatePreparation), reservedBytes: 4096,
				migration: updateTxnMigration{!bound, input.plan.Migration.Digest}, sourceBinding: previousBinding,
				handoff: updateTxnHandoffPlan{
					old: updateTxnProjection{7, updateTxnRows{
						source: updateTxnRow{source, updateTxnRowActivated, input.plan.SourceReceipt, sourceCommitment},
						target: targetRow, other: input.plan.OtherRows,
					}}, target: target, limit: 10,
				},
			}
			evaluator.fence = input.Fence
			if got != (updateTxnPreparation{
				expected: intent, observed: intent, expectedOwner: input.updateTxnOwner(), owner: evaluator,
				retained: updateTxnRetention{scope, input.Initial.Lineage, input.Initial.Data, input.Initial.Counter},
			}) {
				t.Fatal("model changed a prepared member or supplied a current retained observation")
			}
		})
	}
}

func TestUpdatePlanRecordBudgetLimits(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	if os.Geteuid() == 0 {
		t.Skip("an installation marker requires a nonroot user")
	}
	c := updateHoldPairFixture(t)
	updateHoldCheck(t, os.Mkdir(c.path("journal"), 0o700))
	writeUpdateStoreFixtureOwner(t, c, strings.Repeat("i", 64))
	s := openUpdateStoreFixture(t, c)
	seedUpdateStoreCounter(t, s, updateCounter{s.scope, math.MaxInt - 2})
	input := updateStorePreparationFixture(t, &s)
	plan := &input.plan
	input.Initial.Counter, input.Fence.Generation = math.MaxInt, math.MaxInt
	input.OperationID, input.Fence.OperationID = "update_aaaaaaaaaaaaaaaa", "update_aaaaaaaaaaaaaaaa"
	plan.OperationDigest = updatePlanOperationDigest(s.scope, input.OperationID)
	longID := strings.Repeat("x", 128)
	plan.IntentID, plan.ChannelAction, plan.Account = longID, longID, longID
	plan.SpaceReservation = longID
	plan.Source.Channel, input.Target.Channel = strings.Repeat("<", 64), strings.Repeat("<", 64)
	plan.Source.Tag, input.Target.Tag = strings.Repeat("<", 128), strings.Repeat("<", 128)
	plan.Source.Sequence, input.Target.Sequence = math.MaxUint64-1, math.MaxUint64
	plan.SourceGeneration = "stable-18446744073709551614-bbbbbbbbbbbbbbbb"
	input.Generation = "stable-18446744073709551615-aaaaaaaaaaaaaaaa"
	input.Entry = plan.TargetMember.EntryIdentity(input.Generation, plan.TargetAnchor.Document)
	plan.SchemaFrom, plan.SchemaTo = update.Schemas{Core: math.MaxInt, Sync: math.MaxInt}, update.Schemas{Core: math.MaxInt, Sync: math.MaxInt}
	plan.SourcePostgreSQL, plan.TargetPostgreSQL = "16.18446744073709551615", "16.18446744073709551615"
	plan.Migration = updatePlanMigration{Digest: strings.Repeat("e", 64)}
	plan.ServiceEnabled = false
	plan.ReservedBytes = math.MaxInt64 / plan.ReserveBlockSize * plan.ReserveBlockSize
	plan.SettlementBytes = math.MaxUint64 / (32 * plan.ReserveBlockSize) * (32 * plan.ReserveBlockSize)
	plan.RevisionLimit, input.StopEpoch = math.MaxUint64, math.MaxUint64-3
	plan.SourceBinding = &update.Binding{
		Intent: longID, Operation: longID, HealthLink: strings.Repeat("y", 128), HealthProof: update.Digest([]byte("max-proof")),
		Installation: input.Initial.Scope.InstallationID, CandidateData: longID,
		Generation: math.MaxInt - 1, HealthRevision: 16,
	}
	input.Initial.Data = longID
	plan.Custody = updatePlanFixtureCustody(input.updatePreparation)
	input.journal = makeUpdatePlanJournal(plan, input.updatePreparation, updatePlanJournalMaxBytes)
	bindUpdatePlanFixture(t, &input.updatePreparation, *plan, input.journal)
	budgetSizes, err := s.updatePreparationRecordBytes(input.updatePreparation, *plan, input.journal)
	updateHoldCheck(t, err)
	if len(budgetSizes) != 3 || *budgetSizes[0] != updatePlanJournalMaxBytes || *budgetSizes[1] >= updateStoreMaxBytes || *budgetSizes[2] >= updateStoreMaxBytes {
		t.Fatal("boundary journal and plan did not fit the preparation record limits")
	}
	assertUpdateStoreGeneration(t, s, math.MaxInt-1)
	generation, err := s.spendUpdateGeneration(t.Context(), math.MaxInt-1)
	updateHoldCheck(t, err)
	if generation != input.Initial.Counter {
		t.Fatal("the budget did not measure the next spent generation")
	}
	input.OperationID, input.Fence.OperationID = s.operation, s.operation
	plan.OperationDigest = updatePlanOperationDigest(s.scope, input.OperationID)
	plan.Custody = updatePlanFixtureCustody(input.updatePreparation)
	bindUpdatePlanFixture(t, &input.updatePreparation, *plan, input.journal)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), input))
	dir := s.cell.path("journal", "updates", input.OperationID)
	for i, name := range updatePreparationNames {
		raw, err := readUpdateStoreBytes(t.Context(), filepath.Join(dir, name))
		updateHoldCheck(t, err)
		if uint64(len(raw)) != *budgetSizes[i] {
			t.Fatalf("published record %d differs from its budgeted size", i)
		}
	}
	_, _, err = s.readUpdatePreparationSet(t.Context(), dir)
	updateHoldCheck(t, err)

	plan.JournalDigest = update.Digest(nil)
	if _, err := plan.updatePlanBytes(nil); err == nil {
		t.Fatal("missing opaque journal was admitted")
	}
	tooLarge := append(input.journal, ' ')
	plan.JournalDigest = update.Digest(tooLarge)
	if _, err := plan.updatePlanBytes(tooLarge); err == nil {
		t.Fatal("opaque journal larger than its own limit was admitted")
	}
}

func TestUpdatePlanPriorBinding(t *testing.T) {
	s := newUpdatePlanTestStore(t)
	_, err := s.spendUpdateGeneration(t.Context(), 0)
	updateHoldCheck(t, err)
	input := updateStorePreparationFixture(t, s)
	prior := update.Binding{
		Intent: "older-intent", Installation: s.scope.InstallationID, Operation: "older-update", Generation: 2,
		HealthLink: "health-link", HealthRevision: 16, HealthProof: update.Digest([]byte("proof")), CandidateData: input.Initial.Data,
	}
	t.Run("plan_health", func(t *testing.T) {
		plan := input.plan
		b := prior
		b.HealthLink = b.Intent
		plan.SourceBinding = &b
		journal := makeUpdatePlanJournal(&plan, input.updatePreparation, 0)
		raw, err := json.Marshal(plan)
		updateHoldCheck(t, err)
		if _, err := decodeUpdatePlan(raw, journal); err == nil {
			t.Fatal("plan reader admitted identical intent and health links")
		}
	})
	for _, row := range []struct {
		name   string
		change func(*update.Binding)
	}{
		{"intent", func(b *update.Binding) { b.Intent = "" }},
		{"installation", func(b *update.Binding) { b.Installation = "other" }},
		{"operation", func(b *update.Binding) { b.Operation = input.OperationID }},
		{"generation", func(b *update.Binding) { b.Generation = uint64(input.Initial.Counter) }},
		{"source_data", func(b *update.Binding) { b.CandidateData = "unrelated-data" }},
		{"health_link", func(b *update.Binding) { b.HealthLink = "" }},
		{"health_proof", func(b *update.Binding) { b.HealthProof = b.HealthLink }},
		{"health_revision", func(b *update.Binding) { b.HealthRevision = 0 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan := input.plan
			b := prior
			row.change(&b)
			plan.SourceBinding = &b
			journal := makeUpdatePlanJournal(&plan, input.updatePreparation, 0)
			raw, err := json.Marshal(plan)
			updateHoldCheck(t, err)
			prep := input.updatePreparation
			prep.BindingPlan = update.Digest(raw)
			if _, err := s.updatePreparationRecords(prep, plan, journal); err == nil {
				t.Fatal("admitted an invalid prior binding preimage")
			}
		})
	}
}
