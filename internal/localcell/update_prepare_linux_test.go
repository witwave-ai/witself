//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const (
	commandPreparationRevision   = 17
	commandPreparationBlock      = 8192
	commandPreparationWorking    = 64 * commandPreparationBlock
	commandPreparationSettlement = 96 * commandPreparationBlock
	commandPreparationGeneration = "stable-2-aaaaaaaaaaaaaaaa"
)

func withCommandPreparation(t *testing.T, later bool, use func(*Cell, *updateCommandScope, port.Preparation)) {
	t.Helper()
	withColdAdmissionScope(t, func(c *Cell, m *Manifest) {
		m.PostgreSQLVersion = "postgres (PostgreSQL) 16.7"
		repairSeed(t, c, journalUpdateTestLine("stop", "operation", "started", "")+
			journalUpdateTestLine("stop", "operation", "done", ""))
	}, func(c *Cell, scope *updateCommandScope) {
		template := updatePreparation{
			Initial:    updateRetainedReference{Scope: scope.store.scope},
			Target:     updateComponentSetIdentity{ManifestDigest: strings.Repeat("a", 64), Sequence: 2, Tag: "v2", Channel: "stable"},
			Generation: commandPreparationGeneration,
			StopEpoch:  commandPreparationRevision,
		}
		plan, _ := updatePlanFixture(template)
		plan.TargetStaged = true
		var commitment string
		if later {
			ref := updateReferenceTestFixture(*scope.store)
			ref.counter = 5
			ref.write(t, *scope.store)
			plan.SourceBinding = ref.source.binding
			commitment = ref.source.commitment
		}
		journal := makeUpdatePlanJournal(&plan, template, 0)
		values := port.Preparation{
			Journal: string(journal),
			Source:  update.Set(plan.Source), Target: update.Set(template.Target),
			SchemaFrom: update.Schemas{Core: 100, Sync: 31}, SchemaTo: update.Schemas{Core: 101, Sync: 32},
			Migration: update.Digest([]byte("migration")), PostgreSQL: "16.10",
			Channel: "shell", ChannelAction: "none",
			SourceGeneration: plan.SourceGeneration, SourceEntry: plan.SourceEntry, SourceReceipt: plan.SourceReceipt,
			TargetGeneration: template.Generation, TargetDocument: plan.TargetAnchor.Document, TargetInstalled: plan.TargetAnchor.Installed,
			Host: plan.TargetMember, OtherRows: plan.OtherRows, TargetStaged: plan.TargetStaged,
			WorkingBytes: commandPreparationWorking, SettlementBytes: commandPreparationSettlement, BlockSize: commandPreparationBlock,
		}
		_, err := scope.readUpdateSource(t.Context(), port.Source{
			Generation: values.SourceGeneration, Receipt: values.SourceReceipt, Commitment: commitment, PostgreSQL: "16.7", Core: 100,
		})
		updateHoldCheck(t, err)
		admission, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
		updateHoldCheck(t, err)
		scope.sourceAdmission.cold = &admission
		use(c, scope, values)
	})
}

// withOpenedCommandUpdate goes on to the durable opening line.
func withOpenedCommandUpdate(t *testing.T, use func(*Cell, *updateCommandScope)) {
	t.Helper()
	withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
		_, err := scope.prepareCommandUpdate(t.Context(), values)
		updateHoldCheck(t, err)
		updateHoldCheck(t, scope.openCommandUpdate(t.Context()))
		use(c, scope)
	})
}

func assertCommandPreparationRefusal(t *testing.T, err error, token update.ResultToken, reason update.ResultReason) {
	t.Helper()
	refusal, ok := err.(*update.Refusal)
	if !ok || refusal.Token != token || refusal.Reason != reason {
		t.Fatalf("preparation answer = %v, want %s, %s", err, token, reason)
	}
}

func assertCommandPreparationID(t *testing.T, id, prefix string) {
	t.Helper()
	body, ok := strings.CutPrefix(id, prefix+"_")
	if !ok || len(body) != 16 || strings.Trim(body, "abcdefghijklmnopqrstuvwxyz234567") != "" {
		t.Fatalf("did not persist a generated %s identifier", prefix)
	}
}

func commandPreparationNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	updateHoldCheck(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names
}

func assertCommandPreparationPrivate(t *testing.T, c *Cell) {
	t.Helper()
	assertUpdateOpenNoDerived(t, c)
	updateReapAbsent(t, c.path("journal", "maintenance.json"))
}

func TestCommandPrepareFirstUpdate(t *testing.T) {
	withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
		ctx := t.Context()
		updateReapAbsent(t, c.path("journal", "updates"))
		before := updateLogContents(t, c.path(repairLog))
		start := time.Now().UTC()
		got, err := scope.prepareCommandUpdate(ctx, values)
		if err != nil {
			t.Fatalf("first preparation failed: %v", err)
		}
		if got.Generation != 2 || got.UpdateID == "" {
			t.Fatal("first preparation did not return operation and generation 2")
		}
		assertCommandPreparationID(t, got.UpdateID, "update")
		assertUpdateStoreGeneration(t, *scope.store, 2)
		dir := c.path("journal", "updates", got.UpdateID)
		if names := commandPreparationNames(t, dir); !slices.Equal(names, []string{"journal-before.json", "plan.json", "preparation.json"}) {
			t.Fatal("publication did not contain exactly the three protected files")
		}
		journal, err := readUpdateStoreBytes(ctx, c.path("journal", "updates", got.UpdateID, "journal-before.json"))
		updateHoldCheck(t, err)
		if string(journal) != values.Journal {
			t.Fatal("saved journal differs from the admitted journal bytes")
		}
		planBytes, err := readUpdateStoreBytes(ctx, c.path("journal", "updates", got.UpdateID, "plan.json"))
		updateHoldCheck(t, err)
		prep, plan, err := scope.store.readUpdatePreparationSet(ctx, dir)
		updateHoldCheck(t, err)
		assertCommandPreparationID(t, plan.IntentID, "intent")
		assertCommandPreparationID(t, plan.SpaceReservation, "space")
		assertCommandPreparationID(t, prep.Data, "data")

		var savedJournal struct {
			Generations map[string]struct {
				Receipt json.RawMessage
			}
		}
		updateHoldCheck(t, json.Unmarshal(journal, &savedJournal))
		sourceReceipt := update.Digest(savedJournal.Generations["stable-1-bbbbbbbbbbbbbbbb"].Receipt)
		barrier := scope.sourceAdmission.cold.witness.barrier
		wantPlan := updatePlan{
			Version: 1, JournalDigest: update.Digest([]byte(values.Journal)),
			OperationDigest: updatePlanOperationDigest(scope.store.scope, got.UpdateID),
			IntentID:        plan.IntentID, Platform: update.Platform{OS: "linux", Arch: "amd64"},
			Source:     updateComponentSetIdentity{ManifestDigest: strings.Repeat("b", 64), Channel: "stable", Sequence: 1, Tag: "v1"},
			SchemaFrom: update.Schemas{Core: 100, Sync: 31}, SchemaTo: update.Schemas{Core: 101, Sync: 32},
			Migration:        updatePlanMigration{Digest: update.Digest([]byte("migration"))},
			SourcePostgreSQL: "16.7", TargetPostgreSQL: "16.10", Channel: "shell", ChannelAction: "none",
			ServiceEnabled: false, Account: "acc_aaaaaaaaaaaaaaaa", PriorDescriptor: "none",
			SpaceReservation: plan.SpaceReservation, ReservedBytes: 64 * 8192, ReserveBlockSize: 8192, SettlementBytes: 96 * 8192,
			Custody:          update.CustodyIdentifier(coldAdmissionInstallation, got.UpdateID, 2, barrier.SourceDigest),
			SourceGeneration: "stable-1-bbbbbbbbbbbbbbbb", SourceEntry: strings.Repeat("c", 64),
			TargetAnchor:  updatePlanAnchor{Document: strings.Repeat("a", 64), Installed: strings.Repeat("d", 64)},
			TargetMember:  update.HostMember{Path: "bin/host", Role: "service_host", Size: 3, Digest: strings.Repeat("e", 64)},
			RevisionLimit: 20, SourceBinding: nil,
			SourceReceipt: sourceReceipt, OtherRows: update.Digest([]byte("{}")), TargetStaged: true,
			journalRevision: 17,
		}
		if plan.SourceEntry != wantPlan.SourceEntry {
			t.Error("plan source entry differs from the admitted entry")
		}
		if plan.SourceReceipt != wantPlan.SourceReceipt {
			t.Error("plan source receipt differs from the admitted receipt")
		}
		if plan.OtherRows != wantPlan.OtherRows {
			t.Error("plan other rows differ from the admitted projection")
		}
		if plan.ReservedBytes != wantPlan.ReservedBytes || plan.SettlementBytes != wantPlan.SettlementBytes {
			t.Error("plan working and settlement amounts differ from the admitted amounts")
		}
		if plan != wantPlan {
			t.Fatal("plan differs from the expected protected plan")
		}
		owner, reason := c.readUpdateStableOwner(ctx, scope.store.hold)
		if reason != 0 {
			t.Fatal("fixture could not read the expected stable owner")
		}
		evaluator, err := currentUpdateEvaluator()
		updateHoldCheck(t, err)
		lineage, data := update.FirstReference(coldAdmissionInstallation, "stable-1-bbbbbbbbbbbbbbbb", sourceReceipt)
		if prep.Fence.Since.Before(start) || prep.Fence.Since.After(time.Now()) || prep.Fence.Since != prep.Fence.Since.UTC().Round(0) {
			t.Fatal("fence time is not a current UTC wall-clock instant")
		}
		wantPrep := updatePreparation{
			Initial:     updateRetainedReference{Scope: scope.store.scope, Counter: 2, Lineage: lineage, Data: data},
			OperationID: got.UpdateID, SourceInventory: barrier.SourceDigest, SourceSystem: "7161146583039329445",
			Owner: owner, Witness: update.PreparationWitness(evaluator),
			Fence: maintenanceFence{Generation: 2, OperationID: got.UpdateID, Since: prep.Fence.Since}, StopEpoch: 17,
			Target:     updateComponentSetIdentity{ManifestDigest: strings.Repeat("a", 64), Sequence: 2, Tag: "v2", Channel: "stable"},
			Generation: "stable-2-aaaaaaaaaaaaaaaa", Entry: wantPlan.TargetMember.EntryIdentity("stable-2-aaaaaaaaaaaaaaaa", wantPlan.TargetAnchor.Document),
			Data: prep.Data, BindingPlan: update.Digest(planBytes), Barrier: barrier,
		}
		if prep.Initial != wantPrep.Initial {
			t.Fatal("preparation does not record the first reference with the spent counter")
		}
		if !reflect.DeepEqual(prep, wantPrep) {
			t.Fatal("preparation differs from expected protected preparation")
		}
		if updateLogContents(t, c.path(repairLog)) != before {
			t.Fatal("Prepare changed the operations journal")
		}
		updateHoldCheck(t, scope.openCommandUpdate(ctx))
		after := updateLogContents(t, c.path(repairLog))
		line, hasPrefix := strings.CutPrefix(after, before)
		entry, err := c.readUpdateLog(ctx)
		updateHoldCheck(t, err)
		opener, updateID, wire := decodeJournalUpdate([]byte(line))
		if !hasPrefix || !wire || updateID != got.UpdateID || opener.State != "started" || strings.Count(line, "\n") != 1 || !strings.HasSuffix(line, "\n") ||
			entry.updateID != got.UpdateID || entry.pending == nil ||
			entry.pending.Operation != "update" || entry.pending.Step != "operation" ||
			len(entry.lines) != 0 {
			t.Fatal("Open did not append exactly one opening line for the prepared operation")
		}
		assertCommandPreparationPrivate(t, c)
	})
}

func TestCommandPrepareLaterUpdate(t *testing.T) {
	withCommandPreparation(t, true, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
		assertUpdateStoreGeneration(t, *scope.store, 5)
		got, err := scope.prepareCommandUpdate(t.Context(), values)
		updateHoldCheck(t, err)
		if got.Generation != 6 {
			t.Fatal("later preparation did not spend generation 6")
		}
		prep, plan, err := scope.store.readUpdatePreparationSet(t.Context(), c.path("journal", "updates", got.UpdateID))
		updateHoldCheck(t, err)
		want := updateReferenceTestFixture(*scope.store).record
		if plan.SourceBinding == nil || *plan.SourceBinding != want.Binding {
			t.Fatal("plan does not contain the binding from the retained source record")
		}
		if prep.Initial != (updateRetainedReference{Scope: scope.store.scope, Counter: 6, Lineage: want.Lineage, Data: want.Data}) {
			t.Fatal("preparation does not retain the bound lineage and data at the spent counter")
		}
		assertUpdateStoreGeneration(t, *scope.store, 6)
		updateHoldCheck(t, scope.openCommandUpdate(t.Context()))
	})
}

func TestCommandPrepareBadValueCostsNoNumber(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(*port.Preparation)
	}{
		{"zero_working_bytes", func(p *port.Preparation) { p.WorkingBytes = 0 }},
		{"foreign_core", func(p *port.Preparation) {
			p.SchemaFrom.Core = 99
			p.SchemaTo = p.SchemaFrom
			p.Migration = ""
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
				row.edit(&values)
				before := updateHoldTree(t, c)
				got, err := scope.prepareCommandUpdate(t.Context(), values)
				updateReapAbsent(t, c.path("journal", "updates"))
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
				if got != (port.Prepared{}) {
					t.Fatal("invalid values returned a prepared update")
				}
				updateHoldUnchanged(t, c, before)
			})
		})
	}
}

func TestCommandPrepareRechecksKeptReference(t *testing.T) {
	for _, field := range []string{"lineage", "data"} {
		t.Run(field, func(t *testing.T) {
			withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
				if field == "lineage" {
					scope.sourceAdmission.reference.Lineage = "other-lineage"
				} else {
					scope.sourceAdmission.reference.Data = "other-data"
				}
				_, err := scope.prepareCommandUpdate(t.Context(), values)
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
				assertUpdateStoreGeneration(t, *scope.store, 2)
				if names := commandPreparationNames(t, c.path("journal", "updates")); !slices.Equal(names, []string{"high-water.json"}) {
					t.Fatal("changed retained reference allowed publication of an operation directory")
				}
			})
		})
	}
}

func TestCommandPrepareRequiresKeptColdAdmission(t *testing.T) {
	for _, field := range []string{"copied_source", "missing_witness_plan"} {
		t.Run(field, func(t *testing.T) {
			withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
				cold := scope.sourceAdmission.cold
				if field == "copied_source" {
					copyOfSource := *cold.source
					cold.source = &copyOfSource
				} else {
					cold.witness.plan = nil
				}
				before := updateHoldTree(t, c)
				_, err := scope.prepareCommandUpdate(t.Context(), values)
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
				updateHoldUnchanged(t, c, before)
			})
		})
	}
}

func cutCommandPreparationSpendSync(t *testing.T, cut func()) {
	t.Helper()
	old := syncUpdateStoreDirectory
	t.Cleanup(func() { syncUpdateStoreDirectory = old })
	calls := 0
	syncUpdateStoreDirectory = func(dir string) error {
		err := old(dir)
		calls++
		if calls == 2 && err == nil {
			cut()
		}
		return err
	}
}

func TestCommandPrepareOnce(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		name := "after_success"
		if stopped {
			name = "after_spend_stopped"
		}
		t.Run(name, func(t *testing.T) {
			withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
				work, operation, _, endWork, _ := updateCancellationContexts(t)
				if stopped {
					cutCommandPreparationSpendSync(t, endWork)
				}
				_, err := scope.prepareCommandUpdate(work, values)
				if stopped {
					assertCommandPreparationRefusal(t, err, update.ResultRefused, update.ReasonStopped)
				} else {
					updateHoldCheck(t, err)
				}
				before := updateHoldTree(t, c)
				_, err = scope.prepareCommandUpdate(operation, values)
				assertUpdateStoreGeneration(t, *scope.store, 2)
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
				updateHoldUnchanged(t, c, before)
			})
		})
	}
}

func TestCommandPreparationWorkEnds(t *testing.T) {
	for _, when := range []string{"before_prepare", "last_counter_sync", "first_publication_effect", "before_open", "inside_open_append"} {
		t.Run(when, func(t *testing.T) {
			withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
				work, operation, _, endWork, _ := updateCancellationContexts(t)
				before := updateHoldTree(t, c)
				logBefore := updateLogContents(t, c.path(repairLog))
				switch when {
				case "before_prepare":
					endWork()
				case "last_counter_sync":
					cutCommandPreparationSpendSync(t, endWork)
				case "first_publication_effect":
					saved := afterUpdatePreparationEffect
					t.Cleanup(func() { afterUpdatePreparationEffect = saved })
					afterUpdatePreparationEffect = func(_ string, effect string) error {
						if effect == "mkdir" {
							endWork()
						}
						return nil
					}
				}
				got, err := scope.prepareCommandUpdate(work, values)
				switch when {
				case "before_prepare":
					assertCommandPreparationRefusal(t, err, update.ResultRefused, update.ReasonStopped)
					updateHoldUnchanged(t, c, before)
				case "last_counter_sync":
					assertCommandPreparationRefusal(t, err, update.ResultRefused, update.ReasonStopped)
					assertUpdateStoreGeneration(t, *scope.store, 2)
					if names := commandPreparationNames(t, c.path("journal", "updates")); !slices.Equal(names, []string{"high-water.json"}) {
						t.Fatal("stopped work published a preparation directory")
					}
				default:
					updateHoldCheck(t, err)
					assertUpdateStoreGeneration(t, *scope.store, 2)
					if got.Generation != 2 || got.UpdateID == "" {
						t.Fatal("Prepare did not return its proved operation")
					}
				}
				if when == "first_publication_effect" {
					_, _, err := scope.store.readUpdatePreparationSet(operation, c.path("journal", "updates", got.UpdateID))
					updateHoldCheck(t, err)
				}
				if when == "before_open" {
					endWork()
					err := scope.openCommandUpdate(work)
					assertCommandPreparationRefusal(t, err, update.ResultRefused, update.ReasonStopped)
				}
				if when == "inside_open_append" {
					effects := updateOpenEffects(t, scope.store)
					effects.write = func(f *os.File, raw []byte) (int, error) {
						endWork()
						return f.Write(raw)
					}
					updateHoldCheck(t, scope.openCommandUpdate(work))
					if len(effects.writes) != 1 || !slices.Equal(effects.calls, updateOpenEffectOrder) {
						t.Fatal("Open did not finish its append and syncs after WORK ended")
					}
				}
				if work.Err() != context.Canceled {
					t.Fatal("fixture did not end WORK at the chosen site")
				}
				if when != "inside_open_append" && updateLogContents(t, c.path(repairLog)) != logBefore {
					t.Fatal("a stopped or unpublished opener changed the log")
				}
				seen, err := scope.readCommandPrefix(operation)
				updateHoldCheck(t, err)
				if when == "inside_open_append" && seen.UpdateID != got.UpdateID {
					t.Fatal("live OPERATION could not read the acknowledged opener")
				}
			})
		})
	}
}

func TestCommandPrepareCounterCuts(t *testing.T) {
	for _, row := range []struct {
		site  string
		floor int
	}{
		{"folder_created", 0},
		{"floor_published", 1},
		{"before_increment", 1},
		{"increment_published", 2},
	} {
		t.Run(row.site, func(t *testing.T) {
			withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
				cut := errors.New("injected counter cut")
				atCut := false
				oldFile, oldDirectory, oldInstallation := syncFile, syncUpdateStoreDirectory, scope.store.installation
				restore := func() {
					syncFile, syncUpdateStoreDirectory, scope.store.installation = oldFile, oldDirectory, oldInstallation
				}
				defer restore()
				fileSyncs, dirSyncs := 0, 0
				switch row.site {
				case "folder_created":
					scope.store.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
						if _, err := os.Stat(c.path("journal", "updates")); err == nil {
							atCut = true
							return cut
						}
						return oldInstallation.RevalidateInstallation(ctx, root)
					})
				case "before_increment":
					syncFile = func(f *os.File) error {
						fileSyncs++
						if fileSyncs == 2 {
							atCut = true
							return cut
						}
						return oldFile(f)
					}
				default:
					syncUpdateStoreDirectory = func(dir string) error {
						dirSyncs++
						if row.site == "floor_published" && dirSyncs == 1 {
							atCut = true
							return cut
						}
						err := oldDirectory(dir)
						if err == nil && row.site == "increment_published" && dirSyncs == 2 {
							atCut = true
							return cut
						}
						return err
					}
				}
				_, err := scope.prepareCommandUpdate(t.Context(), values)
				if !atCut {
					t.Fatal("Prepare never reached the chosen counter cut")
				}
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
				restore()
				before := updateHoldTree(t, c)
				_, err = scope.prepareCommandUpdate(t.Context(), values)
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonLockLost)
				assertCommandPreparationRefusal(t, scope.openCommandUpdate(t.Context()), update.ResultUnfinished, update.ReasonLockLost)
				updateHoldUnchanged(t, c, before)
				fresh := updateReapResume(t, *scope.store)
				if row.floor == 0 {
					updateReapAbsent(t, c.path("journal", "updates", "high-water.json"))
				} else {
					assertUpdateStoreGeneration(t, fresh, row.floor)
				}
				updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
				assertCommandPreparationRecoveredNumber(t, fresh, values, max(1, row.floor)+1)
			})
		})
	}
}

func assertCommandPreparationRecoveredNumber(t *testing.T, fresh updateStore, values port.Preparation, want int) {
	t.Helper()
	reference, err := fresh.currentUpdateReference(t.Context(), updateReferenceSource{
		generation: values.SourceGeneration, receipt: values.SourceReceipt,
	}, nil, false)
	updateHoldCheck(t, err)
	next, err := fresh.spendUpdateGeneration(t.Context(), reference.spendMinimum())
	updateHoldCheck(t, err)
	if next != want {
		t.Fatalf("fresh holder spent generation %d, want %d", next, want)
	}
	assertUpdateStoreGeneration(t, fresh, want)
}

func TestCommandPreparePublicationCuts(t *testing.T) {
	type point struct{ file, effect string }
	cuts := []point{{"", "mkdir"}, {"", "parent-sync"}}
	for _, name := range updatePreparationNames {
		for _, effect := range []string{"record-create", "record-write", "record-sync", "record-rename", "directory-sync"} {
			cuts = append(cuts, point{name, effect})
		}
	}
	for i, at := range cuts {
		t.Run(at.file+"/"+at.effect, func(t *testing.T) {
			withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
				journalNames := commandPreparationNames(t, c.path("journal"))
				idle := updateLogContents(t, c.path(repairLog))
				var effects []point
				saved := afterUpdatePreparationEffect
				defer func() { afterUpdatePreparationEffect = saved }()
				afterUpdatePreparationEffect = func(file, effect string) error {
					effects = append(effects, point{file, effect})
					if (point{file, effect}) == at {
						return errors.New("injected preparation publication cut")
					}
					return nil
				}
				_, err := scope.prepareCommandUpdate(t.Context(), values)
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
				afterUpdatePreparationEffect = saved
				if !slices.Equal(effects, cuts[:i+1]) {
					t.Fatal("Prepare did not stop at the selected publication cut")
				}
				beforeOpen := updateHoldTree(t, c)
				assertCommandPreparationRefusal(t, scope.openCommandUpdate(t.Context()), update.ResultUnfinished, update.ReasonLockLost)
				updateHoldUnchanged(t, c, beforeOpen)
				fresh := updateReapResume(t, *scope.store)
				updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
				names := commandPreparationNames(t, c.path("journal"))
				if !slices.Contains(names, "updates") || !slices.Equal(slices.DeleteFunc(names, func(name string) bool { return name == "updates" }), journalNames) ||
					updateLogContents(t, c.path(repairLog)) != idle {
					t.Fatal("reap changed the idle journal or its surrounding names")
				}
				if names := commandPreparationNames(t, c.path("journal", "updates")); !slices.Equal(names, []string{"high-water.json"}) {
					t.Fatal("fresh holder kept an unopened preparation folder after reap")
				}
				assertCommandPreparationRecoveredNumber(t, fresh, values, 3)
			})
		})
	}
}

func TestCommandOpenCuts(t *testing.T) {
	for _, when := range []string{"before_first_sync", "inside_line", "after_line_feed"} {
		t.Run(when, func(t *testing.T) {
			withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
				_, err := scope.prepareCommandUpdate(t.Context(), values)
				updateHoldCheck(t, err)
				idle := updateLogContents(t, c.path(repairLog))
				probe := updateOpenEffects(t, scope.store)
				cut := errors.New("injected opener cut")
				survived := ""
				switch when {
				case "before_first_sync":
					probe.barrier = func(name string, after bool) error {
						if name == "idle-file" && !after {
							return cut
						}
						return nil
					}
				case "inside_line":
					probe.write = func(f *os.File, raw []byte) (int, error) {
						survived = string(raw[:len(raw)/2])
						return f.Write([]byte(survived))
					}
				case "after_line_feed":
					probe.write = func(f *os.File, raw []byte) (int, error) {
						survived = string(raw)
						n, err := f.Write(raw)
						return n, errors.Join(err, cut)
					}
				}
				err = scope.openCommandUpdate(t.Context())
				assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
				wantCalls := updateOpenEffectOrder[:3]
				if when == "before_first_sync" {
					wantCalls = updateOpenEffectOrder[:1]
				}
				if !slices.Equal(probe.calls, wantCalls) || updateLogContents(t, c.path(repairLog)) != idle+survived {
					t.Fatal("Open did not stop at the selected opener cut")
				}
				before := updateHoldTree(t, c)
				assertCommandPreparationRefusal(t, scope.openCommandUpdate(t.Context()), update.ResultUnfinished, update.ReasonLockLost)
				if !slices.Equal(probe.calls, wantCalls) {
					t.Fatal("Open tried another effect after the cut")
				}
				updateHoldUnchanged(t, c, before)
				assertCommandPreparationPrivate(t, c)
			})
		})
	}
}

func TestCommandOpenFreshHolderCannotOpen(t *testing.T) {
	withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
		got, err := scope.prepareCommandUpdate(t.Context(), values)
		updateHoldCheck(t, err)
		fresh, err := newUpdateStore(t.Context(), c, scope.store.hold)
		updateHoldCheck(t, err)
		fresh.installation = scope.store.installation
		fresh, err = fresh.underUpdateColdSource(*scope.store.cold)
		updateHoldCheck(t, err)
		unissued := &updateCommandScope{store: &fresh, ctx: t.Context()}
		before := updateHoldTree(t, c)
		assertCommandPreparationRefusal(t, unissued.openCommandUpdate(t.Context()), update.ResultUnfinished, update.ReasonStateUnclear)
		// Even copying the in-memory input cannot replace the issuing store.
		unissued.preparation = scope.preparation
		assertCommandPreparationRefusal(t, unissued.openCommandUpdate(t.Context()), update.ResultUnfinished, update.ReasonStateUnclear)
		updateHoldUnchanged(t, c, before)
		updateHoldCheck(t, fresh.reapUpdatePreparations(t.Context()))
		updateReapAbsent(t, c.path("journal", "updates", got.UpdateID))
	})
}

func TestCommandPreparationLostHolds(t *testing.T) {
	for _, row := range []struct {
		name string
		lose func(*testing.T, *Cell, *updateCommandScope)
	}{
		{"installation", func(t *testing.T, _ *Cell, scope *updateCommandScope) {
			updateHoldCheck(t, scope.store.installation.(*trust.InstallationHold).Close())
		}},
		{"operation_pair", func(t *testing.T, _ *Cell, scope *updateCommandScope) {
			updateHoldCheck(t, scope.store.hold.Close())
		}},
		{"host_session", func(t *testing.T, c *Cell, _ *updateCommandScope) {
			updateHoldCheck(t, os.Rename(c.path(updateHoldHostFile), c.path("former-host-lock")))
			checkpointWrite(t, c, updateHoldHostFile, "")
		}},
	} {
		for _, when := range []string{"before_prepare", "before_open", "last_counter_sync"} {
			t.Run(row.name+"/"+when, func(t *testing.T) {
				withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, values port.Preparation) {
					switch when {
					case "before_prepare":
						row.lose(t, c, scope)
						before := updateHoldTree(t, c)
						_, err := scope.prepareCommandUpdate(t.Context(), values)
						assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonLockLost)
						updateHoldUnchanged(t, c, before)
					case "before_open":
						_, err := scope.prepareCommandUpdate(t.Context(), values)
						updateHoldCheck(t, err)
						row.lose(t, c, scope)
						before := updateHoldTree(t, c)
						assertCommandPreparationRefusal(t, scope.openCommandUpdate(t.Context()), update.ResultUnfinished, update.ReasonLockLost)
						updateHoldUnchanged(t, c, before)
					case "last_counter_sync":
						reached := false
						cutCommandPreparationSpendSync(t, func() {
							reached = true
							row.lose(t, c, scope)
						})
						_, err := scope.prepareCommandUpdate(t.Context(), values)
						var refusal *update.Refusal
						if !reached || !errors.As(err, &refusal) || refusal.Token != update.ResultUnfinished {
							t.Fatal("losing a hold after the counter sync did not end the effect as unfinished")
						}
						assertUpdateStoreGeneration(t, *scope.store, 2)
						if names := commandPreparationNames(t, c.path("journal", "updates")); !slices.Equal(names, []string{"high-water.json"}) {
							t.Fatal("losing a hold after the spend allowed publication")
						}
					}
				})
			})
		}
	}
}

func TestCommandPreparationLastCheck(t *testing.T) {
	withCommandPreparation(t, false, func(c *Cell, scope *updateCommandScope, _ port.Preparation) {
		before := updateHoldTree(t, c)
		err := scope.withCommandEffect(t.Context(), false, func() error { return errUpdateStoreScope })
		assertCommandPreparationRefusal(t, err, update.ResultUnfinished, update.ReasonStateUnclear)
		if _, err := scope.readCommandPrefix(t.Context()); err != nil {
			t.Fatal("inner error ended the live scope")
		}
		updateHoldUnchanged(t, c, before)
	})
}
