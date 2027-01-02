//go:build linux

package localcell

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

func updateManifestTestOriginal(installation string) Manifest {
	return Manifest{
		LayoutVersion: LayoutVersion, InstallationID: installation, CreatedAt: time.Unix(1700000000, 0).UTC(),
		PostgreSQLVersion: "postgres (PostgreSQL) 16.9", ServerVersion: "server v1", WorkerVersion: "worker v1",
		Ports:    Ports{Postgres: 10101, ServerAPI: 10102, ServerHealth: 10103, ServerMetrics: 10104, WorkerHealth: 10105, WorkerMetrics: 10106},
		Database: localDatabaseName, Role: "localcell", PrincipalLayoutVersion: PrincipalLayoutVersion, PrincipalRoles: installerRoleNames(),
		AccountID: "acc_aaaaaaaaaaaaaaaa", LastVerifiedSchemaVersion: 70, LastOperation: "start", Installed: true,
		MigrationWait: time.Second, JobRestartPolicy: "never",
	}
}

var updateManifestTestTarget = update.ManifestTuple{
	PostgreSQLVersion: "postgres (PostgreSQL) 16.10", ServerVersion: "server v2", WorkerVersion: "worker v2",
	LastVerifiedSchemaVersion: 71,
}

func updateManifestTestJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	updateHoldCheck(t, err)
	return raw
}

func updateManifestTestWriterBytes(t *testing.T, m Manifest) []byte {
	t.Helper()
	dir := t.TempDir()
	updateHoldCheck(t, os.Chmod(dir, 0o700))
	path := filepath.Join(dir, "manifest.json")
	updateHoldCheck(t, writeAtomicOnce(path, m, nil))
	raw, err := os.ReadFile(path)
	updateHoldCheck(t, err)
	return raw
}

func updateManifestTestReplace(m Manifest, target update.ManifestTuple) Manifest {
	m.PostgreSQLVersion = target.PostgreSQLVersion
	m.ServerVersion = target.ServerVersion
	m.WorkerVersion = target.WorkerVersion
	m.LastVerifiedSchemaVersion = target.LastVerifiedSchemaVersion
	return m
}

func TestUpdateManifestBytes(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*Manifest)
		reason string
	}{
		{name: "all_members"},
		{name: "layout_version", change: func(m *Manifest) { m.LayoutVersion++ }, reason: "unsupported local cell layout version"},
		{name: "installation_id", change: func(m *Manifest) { m.InstallationID = "other-installation" }},
		{name: "created_at", change: func(m *Manifest) { m.CreatedAt = m.CreatedAt.Add(time.Hour) }},
		{name: "postgresql_version", change: func(m *Manifest) { m.PostgreSQLVersion = "other postgres" }},
		{name: "server_version", change: func(m *Manifest) { m.ServerVersion = "other server" }},
		{name: "worker_version", change: func(m *Manifest) { m.WorkerVersion = "other worker" }},
		{name: "ports", change: func(m *Manifest) { m.Ports.WorkerHealth += 2 }},
		{name: "database", change: func(m *Manifest) { m.Database = "private-database" }, reason: "invalid local cell manifest identity"},
		{name: "role", change: func(m *Manifest) { m.Role = "private-role" }, reason: "invalid local cell manifest identity"},
		{name: "principal_layout_version", change: func(m *Manifest) { m.PrincipalLayoutVersion++ }, reason: errPrincipalLayout.Error()},
		{name: "principal_roles", change: func(m *Manifest) { m.PrincipalRoles = nil }, reason: errPrincipalLayout.Error()},
		{name: "account_id", change: func(m *Manifest) { m.AccountID = "acc_bbbbbbbbbbbbbbbb" }},
		{name: "last_verified_schema_version", change: func(m *Manifest) { m.LastVerifiedSchemaVersion-- }},
		{name: "last_operation", change: func(m *Manifest) { m.LastOperation = "repair" }},
		{name: "installed", change: func(m *Manifest) { m.Installed = false }, reason: "update_manifest_installed"},
		{name: "removal_retained", change: func(m *Manifest) { m.RemovalRetained = true }, reason: "update_manifest_removal_retained"},
		{name: "cleanup", change: func(m *Manifest) {
			m.Cleanup = &journalEntry{Operation: "remove", Step: "runtime_cleanup", State: "started", At: m.CreatedAt}
		}, reason: "update_manifest_cleanup"},
		{name: "migration_wait", change: func(m *Manifest) { m.MigrationWait = 2 * time.Second }},
		{name: "job_restart_policy", change: func(m *Manifest) { m.JobRestartPolicy = "on-failure" }},
		{name: "without_installation", change: func(m *Manifest) { m.InstallationID = "" }, reason: "invalid local cell manifest identity"},
		{name: "without_account", change: func(m *Manifest) { m.AccountID = "" }, reason: "update_manifest_account_id"},
		{name: "without_verified_schema", change: func(m *Manifest) { m.LastVerifiedSchemaVersion = 0 }, reason: "update_manifest_last_verified_schema_version"},
		{name: "higher_schema", change: func(m *Manifest) { m.LastVerifiedSchemaVersion = 72 }, reason: "update_manifest_last_verified_schema_version"},
		{name: "legacy_logins", change: func(m *Manifest) { m.PrincipalLayoutVersion, m.PrincipalRoles = 0, nil }, reason: "update_manifest_principal_layout_version"},
		{name: "bad_ports", change: func(m *Manifest) { m.Ports.WorkerHealth = m.Ports.ServerHealth }, reason: "invalid local cell manifest ports"},
		{name: "bad_migration_wait", change: func(m *Manifest) { m.MigrationWait = -1 }, reason: "local cell migration wait must be positive"},
		{name: "bad_restart_policy", change: func(m *Manifest) { m.JobRestartPolicy = "private-policy" }, reason: "local cell job restart policy is unsupported"},
		{name: "no_migration_wait", change: func(m *Manifest) { m.MigrationWait = 0 }},
		{name: "no_restart_policy", change: func(m *Manifest) { m.JobRestartPolicy = "" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			original := updateManifestTestOriginal("installation")
			if row.change != nil {
				row.change(&original)
			}
			published, err := updateManifestBytes(updateManifestTestJSON(t, original), updateManifestTestTarget)
			if row.reason != "" {
				if err == nil || err.Error() != row.reason || published != nil {
					t.Fatalf("manifest member %s produced wrong refusal: %v", row.name, err)
				}
				return
			}
			updateHoldCheck(t, err)
			want := updateManifestTestWriterBytes(t, updateManifestTestReplace(original, updateManifestTestTarget))
			if !bytes.Equal(published, want) {
				t.Fatal("transformation changed a member outside the four measurements or diverged from the writer's encoding")
			}
		})
	}
	t.Run("equal_versions", func(t *testing.T) {
		original := updateManifestTestWriterBytes(t, updateManifestTestReplace(updateManifestTestOriginal("installation"), updateManifestTestTarget))
		published, err := updateManifestBytes(original, updateManifestTestTarget)
		updateHoldCheck(t, err)
		if !bytes.Equal(published, original) {
			t.Fatal("identical measurements changed the canonical manifest")
		}
	})
}

func TestUpdateManifestUnknownMember(t *testing.T) {
	original := updateManifestTestJSON(t, updateManifestTestOriginal("installation"))
	for _, row := range []struct {
		name string
		raw  []byte
	}{
		{name: "unknown_member", raw: append(bytes.Clone(original[:len(original)-1]), []byte(`,"private-member":"private-value"}`)...)},
		{name: "unknown_port_member", raw: []byte(strings.Replace(string(original), `"ports":{`, `"ports":{"other_port":10133,`, 1))},
		{name: "alternate_member_spelling", raw: []byte(strings.Replace(string(original), `"server_version":`, `"Server_Version":`, 1))},
		{name: "duplicate_member", raw: append(bytes.Clone(original[:len(original)-1]), []byte(`,"server_version":"private-value"}`)...)},
		{name: "missing_known_member", raw: []byte(strings.Replace(string(original), `,"last_operation":"start"`, "", 1))},
		{name: "null_known_member", raw: []byte(strings.Replace(string(original), `"last_operation":"start"`, `"last_operation":null`, 1))},
	} {
		t.Run(row.name, func(t *testing.T) {
			published, err := updateManifestBytes(row.raw, updateManifestTestTarget)
			if err == nil || err.Error() != "update_manifest_member" || published != nil {
				t.Fatal("manifest with an unsupported member did not receive a closed refusal")
			}
		})
	}
}

type updateManifestFixture struct {
	*updateLandFixture
	original, target, prior []byte
	source                  updateReferenceSource
	prep                    updatePreparation
	landing                 updateLandingBinding
}

func newUpdateManifestFixture(t *testing.T, prior bool) *updateManifestFixture {
	t.Helper()
	s := newUpdateStoreFixture(t)
	original := updateManifestTestOriginal(s.scope.InstallationID)
	return prepareUpdateManifestFixture(t, s, original, updateManifestTestTarget, prior)
}

func prepareUpdateManifestFixture(t *testing.T, s updateStore, original Manifest, target update.ManifestTuple, prior bool) *updateManifestFixture {
	t.Helper()
	f := &updateManifestFixture{updateLandFixture: &updateLandFixture{store: s}}
	f.original = updateManifestTestWriterBytes(t, original)
	f.target = updateManifestTestWriterBytes(t, updateManifestTestReplace(original, target))
	updateHoldCheck(t, os.WriteFile(s.cell.path("manifest.json"), f.original, 0o600))
	f.manifest = f.original
	if prior {
		_, err := f.store.spendUpdateGeneration(t.Context(), 0)
		updateHoldCheck(t, err)
	}
	input := updateStorePreparationFixture(t, &f.store)
	if prior {
		binding := update.Binding{
			Intent: "previous-intent", Installation: s.scope.InstallationID, Operation: updateReferenceTestPrior,
			Generation: 2, HealthLink: "previous-health", HealthRevision: 16, HealthProof: update.Digest([]byte("previous-proof")), CandidateData: input.Initial.Data,
		}
		input.plan.SourceBinding = &binding
		record := updateReferenceRecord{
			Scope: s.scope, Operation: binding.Operation, Generation: int(binding.Generation),
			Lineage: input.Initial.Lineage, Data: input.Initial.Data, Binding: binding,
		}
		f.prior = updateManifestTestJSON(t, record)
		updateReferenceTestWrite(t, s, updateReferenceName, f.prior)
	} else {
		input.Initial.Lineage, input.Initial.Data = update.FirstReference(s.scope.InstallationID, input.plan.SourceGeneration, input.plan.SourceReceipt)
	}
	input.plan.SchemaFrom.Core, input.plan.SchemaTo.Core = original.LastVerifiedSchemaVersion, target.LastVerifiedSchemaVersion
	if input.plan.SchemaFrom != input.plan.SchemaTo {
		input.plan.Migration = updatePlanMigration{Digest: strings.Repeat("e", 64)}
	}
	input.journal = makeUpdatePlanJournal(&input.plan, input.updatePreparation, 0)
	bindUpdatePlanFixture(t, &input.updatePreparation, input.plan, input.journal)
	updateHoldCheck(t, f.store.publishUpdatePreparation(t.Context(), input))
	f.prep, f.source = input.updatePreparation, input.plan.updateReferenceSource()
	// The simulated selected target stays fixed when a test changes the supplied binding.
	f.landing = updateTestLandingBinding(input.plan, f.prep)
	f.setUpDisk(t, s.scope.Root, input.OperationID)
	f.ticket.InstallationID, f.ticket.Generation = s.scope.InstallationID, input.Initial.Counter
	f.ticket.Lineage, f.ticket.OldData, f.ticket.NewData = input.Initial.Lineage, input.Initial.Data, input.Data
	f.ticket.Target = target
	f.writeTicket(t)
	updateHoldCheck(t, os.WriteFile(s.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(input.Fence), 0o600))
	updateHoldCheck(t, os.WriteFile(s.cell.path(updateHoldHostFile), nil, 0o600))
	f.takeHost(t)
	return f
}

func updateTestLandingBinding(plan updatePlan, prep updatePreparation) updateLandingBinding {
	health := updateTxnFixture(16).progress.entries[15]
	binding := update.Binding{
		Intent: plan.IntentID, Installation: prep.Initial.Scope.InstallationID, Operation: prep.OperationID,
		Generation: uint64(prep.Initial.Counter), CandidateData: prep.Data,
		HealthLink: health.link.id, HealthRevision: health.link.revision, HealthProof: health.proof,
	}
	return updateLandingBinding{binding: binding, target: update.BindingCommitment(binding)}
}

func (f *updateManifestFixture) writeTicket(t *testing.T) {
	t.Helper()
	raw, err := f.ticket.Canonical()
	updateHoldCheck(t, err)
	f.ticketBytes = raw
	path := filepath.Join(f.parent, "move.json")
	updateHoldCheck(t, os.WriteFile(path, raw, 0o600))
	f.ticketInfo, err = os.Lstat(path)
	updateHoldCheck(t, err)
}

func (f *updateManifestFixture) reland(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{}))
}

func (f *updateManifestFixture) publishManifest(t *testing.T, hooks updateLandHooks) error {
	t.Helper()
	return f.store.publishUpdateManifest(t.Context(), f.ticket, f.proof, f.original, hooks)
}

func (f *updateManifestFixture) publishReference(t *testing.T, hooks updateLandHooks) error {
	t.Helper()
	return f.store.publishUpdateReference(t.Context(), f.ticket, f.proof, f.original, f.source, f.prep, f.landing, hooks)
}

func (f *updateManifestFixture) assertNames(t *testing.T, want updateLandingNames) {
	t.Helper()
	state, err := f.store.readUpdateLandingNames(t.Context(), f.ticket, f.original, f.source, f.prep, f.landing)
	if state != want || (want == updateNamesUnknown) != (err != nil) {
		t.Fatalf("landing names = %v, %v, want %v", state, err, want)
	}
}

func (f *updateManifestFixture) assertRecords(t *testing.T, manifest, reference []byte) {
	t.Helper()
	cell := f.store.cell
	updateReapFileUnchanged(t, cell.path("manifest.json"), manifest)
	path := cell.path("journal", "updates", updateReferenceName)
	if reference == nil {
		updateReapAbsent(t, path)
	} else {
		updateReapFileUnchanged(t, path, reference)
	}
}

func (f *updateManifestFixture) successor(t *testing.T) []byte {
	t.Helper()
	return updateManifestTestJSON(t, f.successorRecord())
}

func (f *updateManifestFixture) successorRecord() updateReferenceRecord {
	return updateReferenceRecord{
		Scope: f.store.scope, Operation: f.ticket.OperationID, Generation: f.ticket.Generation,
		Lineage: f.prep.Initial.Lineage, Data: f.ticket.NewData, Binding: f.landing.binding,
	}
}

var updateManifestPublishEffects = []string{"record-create", "record-write", "record-sync", "record-rename", "directory-sync"}
var updateManifestSettleEffects = []string{"record-sync", "directory-sync"}

func updateManifestTrace(trace *[]string) updateLandHooks {
	return updateLandHooks{apply: func(effect string, run func() error) error {
		*trace = append(*trace, effect)
		return run()
	}}
}

func updateManifestCut(t *testing.T, f *updateManifestFixture, cutAfter string, publish func(*testing.T, updateLandHooks) error) (trace []string) {
	t.Helper()
	cut := new(int)
	defer func() {
		if stopped := recover(); stopped != cut {
			if stopped == nil {
				t.Fatalf("cut at %s was never exercised", cutAfter)
			}
			panic(stopped)
		}
	}()
	err := publish(t, updateLandHooks{apply: func(effect string, run func() error) error {
		trace = append(trace, effect)
		updateHoldCheck(t, run())
		if effect == cutAfter {
			f.store.hold.failUpdatePublication(errors.New("cut"))
			panic(cut)
		}
		return nil
	}})
	t.Fatalf("publication finished before cut at %s: %v", cutAfter, err)
	return nil
}

func TestUpdateManifestPublicationCuts(t *testing.T) {
	for i, cut := range updateManifestPublishEffects {
		t.Run(cut, func(t *testing.T) {
			f := newUpdateManifestFixture(t, false)
			f.finish(t, 0)
			trace := updateManifestCut(t, f, cut, f.publishManifest)
			updateLandAssertTrace(t, trace, updateManifestPublishEffects[:i+1])
			f.fresh(t)
			f.reland(t)
			want := updateNamesNeither
			wantBytes, wantEffects := f.original, updateManifestPublishEffects
			if i >= 3 {
				want = updateNamesManifest
				wantBytes, wantEffects = f.target, updateManifestSettleEffects
			}
			f.assertRecords(t, wantBytes, nil)
			f.assertNames(t, want)
			trace = nil
			updateHoldCheck(t, f.publishManifest(t, updateManifestTrace(&trace)))
			updateLandAssertTrace(t, trace, wantEffects)
			updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
			f.assertRecords(t, f.target, f.successor(t))
			f.assertNames(t, updateNamesComplete)
		})
	}
}

func TestUpdateReferencePublicationCuts(t *testing.T) {
	for _, source := range []struct {
		name  string
		prior bool
	}{{name: "first"}, {name: "prior", prior: true}} {
		for i, cut := range updateManifestPublishEffects {
			t.Run(source.name+"/"+cut, func(t *testing.T) {
				f := newUpdateManifestFixture(t, source.prior)
				f.finish(t, 0)
				updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
				trace := updateManifestCut(t, f, cut, f.publishReference)
				updateLandAssertTrace(t, trace, updateManifestPublishEffects[:i+1])
				f.fresh(t)
				f.reland(t)
				want := updateNamesManifest
				wantRef, wantEffects := f.prior, updateManifestPublishEffects
				if i >= 3 {
					want = updateNamesComplete
					wantRef, wantEffects = f.successor(t), updateManifestSettleEffects
				}
				f.assertRecords(t, f.target, wantRef)
				f.assertNames(t, want)
				trace = nil
				updateHoldCheck(t, f.publishReference(t, updateManifestTrace(&trace)))
				if i < 3 {
					wantEffects = append([]string{"pending-remove", "pending-sync"}, wantEffects...)
				}
				updateLandAssertTrace(t, trace, wantEffects)
				f.assertRecords(t, f.target, f.successor(t))
				f.assertNames(t, updateNamesComplete)
			})
		}
	}
}

func TestUpdateReferenceLandingBindingRefusals(t *testing.T) {
	for _, row := range updateReferenceBindingChanges {
		for _, matchesTarget := range []bool{false, true} {
			label := "different_target"
			if matchesTarget {
				switch row.name {
				case "installation", "operation", "generation", "candidate_data":
					label = "matching_target"
				default:
					continue
				}
			}
			t.Run(label+"/"+row.name, func(t *testing.T) {
				f := newUpdateManifestFixture(t, true)
				f.finish(t, 0)
				updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
				original := f.landing
				row.change(&f.landing.binding)
				if matchesTarget {
					f.landing.target = update.BindingCommitment(f.landing.binding)
				}
				pending := []byte("publication interrupted before rename")
				updateReferenceTestWrite(t, f.store, ".pending-47", pending)
				f.fresh(t)
				f.reland(t)
				if err := f.publishReference(t, updateManifestRejectEffects(t)); err != errUpdateStoreRecord {
					t.Fatalf("incorrect supplied binding returned %v", err)
				}
				f.assertNames(t, updateNamesUnknown)
				f.assertRecords(t, f.target, f.prior)
				updateReapFileUnchanged(t, f.store.cell.path("journal", "updates", ".pending-47"), pending)
				f.landing = original
				updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
				f.assertRecords(t, f.target, f.successor(t))
			})
		}
	}
}

func TestUpdateReferenceAdvancedBindingRefusals(t *testing.T) {
	for _, fault := range []string{"different_target_commitment", "different_saved_binding"} {
		t.Run(fault, func(t *testing.T) {
			f := newUpdateManifestFixture(t, true)
			f.finish(t, 0)
			updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
			updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
			original := f.landing
			successor := f.successorRecord()
			reference := f.successor(t)
			successor.Binding.HealthProof = update.Digest([]byte("different health proof"))
			if fault == "different_saved_binding" {
				reference = updateManifestTestJSON(t, successor)
				updateReferenceTestWrite(t, f.store, updateReferenceName, reference)
			} else {
				f.landing.target = update.BindingCommitment(successor.Binding)
			}
			pending := []byte("publication interrupted before rename")
			updateReferenceTestWrite(t, f.store, ".pending-47", pending)
			f.fresh(t)
			f.reland(t)
			path := f.store.cell.path("journal", "updates", ".pending-47")
			prior, err := os.Lstat(path)
			updateHoldCheck(t, err)

			if err := f.publishReference(t, updateManifestRejectEffects(t)); err != errUpdateStoreRecord {
				t.Fatalf("advanced binding mismatch returned %v", err)
			}
			f.assertNames(t, updateNamesUnknown)
			f.assertRecords(t, f.target, reference)
			updateReapFileUnchanged(t, path, pending)
			after, err := os.Lstat(path)
			updateHoldCheck(t, err)
			if !sameUpdateLogFile(prior, after) || prior.Mode() != after.Mode() {
				t.Fatal("advanced binding refusal changed the inherited pending file")
			}

			f.landing = original
			if fault == "different_saved_binding" {
				updateReferenceTestWrite(t, f.store, updateReferenceName, f.successor(t))
			}
			var trace []string
			updateHoldCheck(t, f.publishReference(t, updateManifestTrace(&trace)))
			updateLandAssertTrace(t, trace, append([]string{"pending-remove", "pending-sync"}, updateManifestSettleEffects...))
			f.assertRecords(t, f.target, f.successor(t))
			f.assertNames(t, updateNamesComplete)
		})
	}
}

func TestUpdateReferencePriorBindingRechecked(t *testing.T) {
	f := newUpdateManifestFixture(t, true)
	f.finish(t, 0)
	updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
	var changed updateReferenceRecord
	updateHoldCheck(t, json.Unmarshal(f.prior, &changed))
	changed.Binding.HealthProof = update.Digest([]byte("different prior health proof"))
	replacement := updateManifestTestJSON(t, changed)
	reached := false
	err := f.publishReference(t, updateLandHooks{before: func(effect string) {
		if effect == "record-rename" {
			reached = true
			updateReferenceTestWrite(t, f.store, updateReferenceName, replacement)
		}
	}})
	if !reached || err != errUpdateStoreRecord {
		t.Fatalf("changed prior binding returned %v at rename = %t", err, reached)
	}
	f.assertRecords(t, f.target, replacement)
	updateReferenceTestWrite(t, f.store, updateReferenceName, f.prior)
	f.fresh(t)
	f.reland(t)
	updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
	f.assertRecords(t, f.target, f.successor(t))
}

func TestUpdateReferencePostSyncBindingFailureEndsHold(t *testing.T) {
	for _, row := range []struct {
		name    string
		settled bool
	}{{name: "publishing"}, {name: "settling", settled: true}} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateManifestFixture(t, true)
			f.finish(t, 0)
			updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
			if row.settled {
				updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
			}
			changed := f.successorRecord()
			changed.Binding.HealthProof = update.Digest([]byte("different health proof"))
			replacement := updateManifestTestJSON(t, changed)
			reached := false
			err := f.publishReference(t, updateLandHooks{apply: func(effect string, run func() error) error {
				updateHoldCheck(t, run())
				if effect == "directory-sync" {
					reached = true
					f.assertRecords(t, f.target, f.successor(t))
					updateReferenceTestWrite(t, f.store, updateReferenceName, replacement)
				}
				return nil
			}})
			if !reached || err != errUpdateStoreRecord {
				t.Fatalf("changed post-sync health proof returned %v after sync = %t", err, reached)
			}
			f.assertRecords(t, f.target, replacement)
			updateReferenceTestWrite(t, f.store, updateReferenceName, f.successor(t))
			if err := f.publishReference(t, updateManifestRejectEffects(t)); err != errUpdateLandScope {
				t.Fatalf("holder could still publish after mismatched post-sync reference: %v", err)
			}
			f.fresh(t)
			f.reland(t)
			var trace []string
			updateHoldCheck(t, f.publishReference(t, updateManifestTrace(&trace)))
			updateLandAssertTrace(t, trace, updateManifestSettleEffects)
			f.assertRecords(t, f.target, f.successor(t))
			f.assertNames(t, updateNamesComplete)
		})
	}
}

func TestUpdateReferencePostSyncManifestFailureEndsHold(t *testing.T) {
	f := newUpdateManifestFixture(t, true)
	f.finish(t, 0)
	updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
	reached := false
	err := f.publishReference(t, updateLandHooks{apply: func(effect string, run func() error) error {
		updateHoldCheck(t, run())
		if effect == "directory-sync" {
			reached = true
			updateHoldCheck(t, os.WriteFile(f.store.cell.path("manifest.json"), f.original, 0o600))
		}
		return nil
	}})
	if !reached || err != errUpdateLandIdentity {
		t.Fatalf("changed post-sync manifest returned %v after sync = %t", err, reached)
	}
	f.assertRecords(t, f.original, f.successor(t))
	updateHoldCheck(t, os.WriteFile(f.store.cell.path("manifest.json"), f.target, 0o600))
	if err := f.publishReference(t, updateManifestRejectEffects(t)); err != errUpdateLandScope {
		t.Fatalf("holder could still publish after mismatched post-sync manifest: %v", err)
	}
}

func TestUpdateReferencePendingCleanupThenOpenFailureEndsHold(t *testing.T) {
	f := newUpdateManifestFixture(t, true)
	f.finish(t, 0)
	updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
	updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
	const pending = ".pending-7"
	updateReferenceTestWrite(t, f.store, pending, []byte("{"))
	f.fresh(t)
	f.reland(t)
	cell := f.store.cell
	path := cell.path("journal", "updates", updateReferenceName)
	var trace []string
	err := f.publishReference(t, updateLandHooks{apply: func(effect string, run func() error) error {
		trace = append(trace, effect)
		updateHoldCheck(t, run())
		if effect == "pending-sync" {
			updateHoldCheck(t, os.Chmod(path, 0o644))
		}
		return nil
	}})
	updateLandAssertTrace(t, trace, []string{"pending-remove", "pending-sync"})
	if err != errUpdateOwnerUnreadable {
		t.Fatalf("open after pending cleanup returned %v", err)
	}
	updateReapAbsent(t, cell.path("journal", "updates", pending))
	updateHoldCheck(t, os.Chmod(path, 0o600))
	if err := f.publishReference(t, updateManifestRejectEffects(t)); err != errUpdateLandScope {
		t.Fatalf("holder could still publish after a failure following pending cleanup: %v", err)
	}
}

func TestUpdateManifestRepeatedSettlementCuts(t *testing.T) {
	for _, phase := range []string{"manifest", "reference"} {
		for _, cut := range updateManifestSettleEffects {
			t.Run(phase+"/"+cut, func(t *testing.T) {
				f := newUpdateManifestFixture(t, true)
				f.finish(t, 0)
				publish := f.publishManifest
				path := f.store.cell.path("manifest.json")
				if phase == "reference" {
					updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
					publish = f.publishReference
					path = f.store.cell.path("journal", "updates", updateReferenceName)
				}
				updateManifestCut(t, f, "record-rename", publish)
				before, err := os.Lstat(path)
				updateHoldCheck(t, err)
				f.fresh(t)
				f.reland(t)
				updateManifestCut(t, f, cut, publish)
				f.fresh(t)
				f.reland(t)
				var trace []string
				updateHoldCheck(t, publish(t, updateManifestTrace(&trace)))
				updateLandAssertTrace(t, trace, updateManifestSettleEffects)
				after, err := os.Lstat(path)
				updateHoldCheck(t, err)
				if !os.SameFile(before, after) {
					t.Fatal("settling published bytes replaced the original inode")
				}
				updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
				f.assertRecords(t, f.target, f.successor(t))
				f.assertNames(t, updateNamesComplete)
			})
		}
	}
}

func TestUpdateManifestPublicationEndsHold(t *testing.T) {
	for _, phase := range []string{"manifest", "reference"} {
		for _, fail := range []string{"record-sync", "record-rename", "directory-sync"} {
			t.Run(phase+"/"+fail, func(t *testing.T) {
				f := newUpdateManifestFixture(t, true)
				f.finish(t, 0)
				publish := f.publishManifest
				if phase == "reference" {
					updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
					publish = f.publishReference
				}
				err := publish(t, updateLandHooks{apply: func(effect string, run func() error) error {
					if effect != fail {
						return run()
					}
					updateHoldCheck(t, run())
					return errors.New("the effect completed without an acknowledgment")
				}})
				if err == nil {
					t.Fatal("publication acknowledged an uncertain effect")
				}
				if err := publish(t, updateManifestRejectEffects(t)); err == nil {
					t.Fatal("holder retained publication authority after an uncertain effect")
				}
				f.fresh(t)
				f.reland(t)
				updateHoldCheck(t, publish(t, updateLandHooks{}))
				updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
				f.assertNames(t, updateNamesComplete)
			})
		}
	}
}

func TestUpdateManifestPublicationRechecks(t *testing.T) {
	t.Run("source_shift_at_create", func(t *testing.T) {
		f := newUpdateManifestFixture(t, true)
		f.finish(t, 0)
		moved := false
		err := f.publishManifest(t, updateLandHooks{
			before: func(effect string) {
				if effect == "record-create" {
					updateHoldCheck(t, os.Rename(f.places[1], f.places[1]+".moved"))
					moved = true
				}
			},
			apply: func(effect string, _ func() error) error {
				t.Fatalf("publication reached %s after the retained database moved", effect)
				return nil
			},
		})
		if !moved || err == nil {
			t.Fatal("publication did not refuse the changed data placement")
		}
		f.assertRecords(t, f.original, f.prior)
	})
	for _, phase := range []string{"manifest", "reference"} {
		for _, fault := range []string{"lost_hold_before_effect", "lost_hold_at_end", "changed_readback"} {
			t.Run(phase+"/"+fault, func(t *testing.T) {
				f := newUpdateManifestFixture(t, true)
				f.finish(t, 0)
				publish := f.publishManifest
				if phase == "reference" {
					updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
					publish = f.publishReference
				}
				err := publish(t, updateLandHooks{
					before: func(effect string) {
						if effect == "record-write" && fault == "lost_hold_before_effect" {
							updateHoldCheck(t, f.host.Close())
						}
					},
					apply: func(effect string, run func() error) error {
						if effect == "record-write" && fault == "lost_hold_before_effect" {
							t.Fatal("publication reached an effect after its host hold ended")
						}
						updateHoldCheck(t, run())
						if effect == "directory-sync" {
							switch fault {
							case "lost_hold_at_end":
								updateHoldCheck(t, f.host.Close())
							case "changed_readback":
								if phase == "reference" {
									updateReferenceTestWrite(t, f.store, updateReferenceName, f.prior)
								} else {
									updateHoldCheck(t, os.WriteFile(f.store.cell.path("manifest.json"), f.original, 0o600))
								}
							}
						}
						return nil
					},
				})
				if err == nil {
					t.Fatal("publication acknowledged a lost hold or changed readback")
				}
				if phase == "manifest" && fault == "changed_readback" {
					updateHoldCheck(t, os.WriteFile(f.store.cell.path("manifest.json"), f.target, 0o600))
					if publish(t, updateManifestRejectEffects(t)) == nil {
						t.Fatal("same hold accepted the restored manifest after changed readback")
					}
				}
			})
		}
	}
}

func updateManifestRejectEffects(t *testing.T) updateLandHooks {
	t.Helper()
	return updateLandHooks{before: func(effect string) {
		t.Fatalf("refused publication reached filesystem effect %s", effect)
	}}
}

func TestUpdateManifestPublicationRefusals(t *testing.T) {
	t.Run("foreign_manifest_bytes", func(t *testing.T) {
		f := newUpdateManifestFixture(t, true)
		f.finish(t, 0)
		foreign := append(bytes.Clone(f.original), '\n')
		updateHoldCheck(t, os.WriteFile(f.store.cell.path("manifest.json"), foreign, 0o600))
		hooks := updateManifestRejectEffects(t)
		if f.publishManifest(t, hooks) == nil || f.publishReference(t, hooks) == nil {
			t.Fatal("publication accepted a byte-foreign manifest")
		}
		f.assertNames(t, updateNamesUnknown)
		f.assertRecords(t, foreign, f.prior)
	})
	t.Run("foreign_reference", func(t *testing.T) {
		f := newUpdateManifestFixture(t, true)
		f.finish(t, 0)
		updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
		foreign := updateManifestTestJSON(t, updateReferenceRecord{
			Scope: f.store.scope, Operation: updateReferenceTestPrior, Generation: 2,
			Lineage: "other-lineage", Data: f.ticket.OldData, Binding: *f.source.binding,
		})
		updateReferenceTestWrite(t, f.store, updateReferenceName, foreign)
		if f.publishReference(t, updateManifestRejectEffects(t)) == nil {
			t.Fatal("reference publication accepted a foreign predecessor")
		}
		f.assertNames(t, updateNamesUnknown)
		f.assertRecords(t, f.target, foreign)
	})
	t.Run("reference_before_manifest", func(t *testing.T) {
		f := newUpdateManifestFixture(t, true)
		f.finish(t, 0)
		if f.publishReference(t, updateManifestRejectEffects(t)) == nil {
			t.Fatal("reference publication ran before manifest publication")
		}
		f.assertNames(t, updateNamesNeither)
		f.assertRecords(t, f.original, f.prior)
	})
	t.Run("successor_before_manifest", func(t *testing.T) {
		f := newUpdateManifestFixture(t, true)
		f.finish(t, 0)
		successor := f.successor(t)
		updateReferenceTestWrite(t, f.store, updateReferenceName, successor)
		f.assertNames(t, updateNamesUnknown)
		f.assertRecords(t, f.original, successor)
	})
}

func TestUpdateManifestPublicationArrangement(t *testing.T) {
	for _, shape := range []string{"before_first_move", "between_moves", "copy_present", "root_missing", "source_missing"} {
		t.Run(shape, func(t *testing.T) {
			f := newUpdateManifestFixture(t, true)
			switch shape {
			case "between_moves":
				updateHoldCheck(t, os.Mkdir(filepath.Dir(f.places[1]), 0o700))
				updateHoldCheck(t, os.Rename(f.places[0], f.places[1]))
			case "copy_present", "root_missing", "source_missing":
				f.finish(t, 0)
				switch shape {
				case "copy_present":
					updateLandFixtureTree(t, f.places[2], "foreign copy")
				case "root_missing":
					updateHoldCheck(t, os.Rename(f.places[0], f.store.cell.path("moved-root")))
				case "source_missing":
					updateHoldCheck(t, os.Rename(f.places[1], f.store.cell.path("moved-source")))
				}
			}
			hooks := updateManifestRejectEffects(t)
			if f.publishManifest(t, hooks) == nil {
				t.Fatal("manifest publication accepted a nonfinal placement")
			}
			f.assertRecords(t, f.original, f.prior)
			updateHoldCheck(t, os.WriteFile(f.store.cell.path("manifest.json"), f.target, 0o600))
			if f.publishReference(t, hooks) == nil {
				t.Fatal("reference publication accepted a nonfinal placement")
			}
			f.assertNames(t, updateNamesUnknown)
			f.assertRecords(t, f.target, f.prior)
		})
	}
}

func TestUpdateManifestPublicationScope(t *testing.T) {
	for _, fault := range []string{"lost_host_hold", "foreign_fence", "changed_ticket", "changed_preparation"} {
		t.Run(fault, func(t *testing.T) {
			f := newUpdateManifestFixture(t, true)
			f.finish(t, 0)
			updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
			switch fault {
			case "lost_host_hold":
				updateHoldCheck(t, f.host.Close())
			case "foreign_fence":
				fence := f.prep.Fence
				fence.Generation++
				updateHoldCheck(t, os.WriteFile(f.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(fence), 0o600))
			case "changed_ticket":
				ticket := f.ticket
				f.ticket.Target.ServerVersion = "foreign measurement"
				f.writeTicket(t)
				f.ticket = ticket
			case "changed_preparation":
				f.prep.Data = "foreign-data"
			}
			hooks := updateManifestRejectEffects(t)
			if f.publishReference(t, hooks) == nil {
				t.Fatal("reference publication used an unbound operation")
			}
			if fault != "changed_preparation" && f.publishManifest(t, hooks) == nil {
				t.Fatal("manifest publication used an unbound operation")
			}
			f.assertRecords(t, f.target, f.prior)
			if fault == "lost_host_hold" {
				f.fresh(t)
				f.reland(t)
				updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
				f.assertNames(t, updateNamesComplete)
			}
		})
	}
}

func TestUpdatePublicationRequiresLandingProof(t *testing.T) {
	for _, phase := range []string{"manifest", "reference"} {
		for _, fault := range []string{"missing_proof", "earlier_hold", "other_ticket", "different_time", "swapped", "root_replaced", "source_replaced"} {
			t.Run(phase+"/"+fault, func(t *testing.T) {
				f := newUpdateManifestFixture(t, true)
				f.finish(t, 0)
				publish, manifest := f.publishManifest, f.original
				if phase == "reference" {
					updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
					publish, manifest = f.publishReference, f.target
				}
				want := errUpdateLandScope
				switch fault {
				case "missing_proof":
					f.proof = nil
				case "earlier_hold":
					f.fresh(t)
				case "other_ticket":
					f.ticket.Target.WorkerVersion = "another worker"
					f.writeTicket(t)
				case "different_time":
					fence := f.prep.Fence
					fence.Since = fence.Since.Add(time.Nanosecond)
					updateHoldCheck(t, os.WriteFile(f.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(fence), 0o600))
				case "swapped":
					want = errUpdateLandIdentity
					saved := f.places[0] + ".saved"
					updateHoldCheck(t, os.Rename(f.places[0], saved))
					updateHoldCheck(t, os.Rename(f.places[1], f.places[0]))
					updateHoldCheck(t, os.Rename(saved, f.places[1]))
				case "root_replaced", "source_replaced":
					want = errUpdateLandIdentity
					place := f.places[landRoot]
					if fault == "source_replaced" {
						place = f.places[landSource]
					}
					updateHoldCheck(t, os.Rename(place, place+".saved"))
					updateHoldCheck(t, os.Mkdir(place, 0o700))
					copyUpdateCheckpointPG(t, place+".saved", place)
				}
				if err := publish(t, updateManifestRejectEffects(t)); !errors.Is(err, want) {
					t.Fatalf("publication returned %v, want %v", err, want)
				}
				f.assertRecords(t, manifest, f.prior)
			})
		}
	}
}

func TestUpdateManifestPublicationEqualVersions(t *testing.T) {
	s := newUpdateStoreFixture(t)
	original := updateManifestTestReplace(updateManifestTestOriginal(s.scope.InstallationID), updateManifestTestTarget)
	f := prepareUpdateManifestFixture(t, s, original, updateManifestTestTarget, false)
	f.finish(t, 0)
	f.assertNames(t, updateNamesManifest)
	path := s.cell.path("manifest.json")
	inode, err := os.Lstat(path)
	updateHoldCheck(t, err)
	var trace []string
	updateHoldCheck(t, f.publishManifest(t, updateManifestTrace(&trace)))
	updateLandAssertTrace(t, trace, updateManifestSettleEffects)
	got, err := os.Lstat(path)
	updateHoldCheck(t, err)
	if !os.SameFile(inode, got) {
		t.Fatal("equal versions unnecessarily replaced the manifest")
	}
	updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
	f.assertNames(t, updateNamesComplete)
	f.assertRecords(t, f.original, f.successor(t))
	updateHoldCheck(t, os.Remove(s.cell.path("journal", "maintenance.json")))
	updateHoldCheck(t, f.host.Close())
	updateHoldCheck(t, f.store.hold.Close())
	f.store = openUpdateStoreFixture(t, s.cell)
	f.assertNames(t, updateNamesComplete)
	f.assertRecords(t, f.original, f.successor(t))
}

func TestUpdateManifestCheckpoints(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("an installation marker requires a nonroot user")
	}
	cell, original := updateCheckpointFixture(t)
	oldCheckpoint := takeUpdateCheckpoint(t, cell, original)
	marker, err := lockfile.EncodeInstallationRecord(cell.cfg.Root, strconv.Itoa(os.Geteuid()), original.InstallationID)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(cell.path(updateHoldMarker), marker, 0o600))
	saved := filepath.Join(t.TempDir(), "pg")
	updateHoldCheck(t, os.Rename(cell.path("pg"), saved))
	target := updateManifestTestTarget
	target.LastVerifiedSchemaVersion = original.LastVerifiedSchemaVersion + 1
	f := prepareUpdateManifestFixture(t, openUpdateStoreFixture(t, cell), original, target, false)
	for _, place := range []string{f.places[0], f.places[2]} {
		updateHoldCheck(t, os.Remove(filepath.Join(place, "global", "pg_control")))
		updateHoldCheck(t, os.Remove(filepath.Join(place, "global")))
		copyUpdateCheckpointPG(t, saved, place)
	}
	control, err := os.ReadFile(filepath.Join(saved, "global", "pg_control"))
	updateHoldCheck(t, err)
	f.ticket.OldControl = update.Digest(control)
	f.writeTicket(t)
	updateHoldCheck(t, f.land(t.Context(), t, updateLandFixtureInventory, updateLandHooks{}))
	updateHoldCheck(t, f.publishManifest(t, updateLandHooks{}))
	updateHoldCheck(t, f.publishReference(t, updateLandHooks{}))
	f.assertNames(t, updateNamesComplete)
	updateHoldCheck(t, os.Remove(cell.path("journal", "maintenance.json")))
	updateHoldCheck(t, f.host.Close())
	updateHoldCheck(t, f.store.hold.Close())
	checkUpdateCheckpoint(t, cell, oldCheckpoint, original)
	takeUpdateCheckpoint(t, cell, updateManifestTestReplace(original, target))
}

func copyUpdateCheckpointPG(t *testing.T, source, place string) {
	t.Helper()
	updateHoldCheck(t, filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil || rel == "." {
			return err
		}
		dst := filepath.Join(place, rel)
		if entry.IsDir() {
			return os.Mkdir(dst, 0o700)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o600)
	}))
}
