//go:build linux

package localcell

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

type commandCopyFixture struct {
	input   updatePreparationInput
	subject updateTxnSubject
	dir     string
}

func prepareCommandCopyFixture(t *testing.T, c *Cell, scope *updateCommandScope, change func(*updatePreparationInput)) commandCopyFixture {
	t.Helper()
	ctx := t.Context()
	store := scope.store
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Fstatfs(int(store.hold.directories[0].Fd()), &volume))
	if volume.Type != unix.EXT4_SUPER_MAGIC {
		t.Skip("command copy fixture needs ext4 temporary storage")
	}
	if volume.Frsize <= 0 {
		t.Fatal("command copy fixture needs a positive filesystem block size")
	}
	block := uint64(volume.Frsize)
	admission, err := scope.admitCommandCold(ctx, true, coldAdmissionNoService)
	updateHoldCheck(t, err)
	scope.sourceAdmission = &updateSourceAdmission{cold: &admission}

	input := updateStorePreparationFixture(t, store)
	evaluator, err := currentUpdateEvaluator()
	updateHoldCheck(t, err)
	input.Witness = update.PreparationWitness(evaluator)
	input.Barrier = admission.witness.barrier
	input.SourceInventory = admission.witness.barrier.SourceDigest
	input.SourceSystem = admission.witness.initial.pg.control.system
	input.plan.Custody = updatePlanFixtureCustody(input.updatePreparation)
	allocation, reason := update.ReserveAllocation(updateCopyTestWorking, updateCopyTestWorking+updateReserveTestPieces*block, block)
	if reason != update.BudgetFits {
		t.Fatalf("command copy reserve layout refused: %s", reason)
	}
	input.plan.ReserveBlockSize = block
	input.plan.ReservedBytes, input.plan.SettlementBytes = allocation.WorkingBytes, allocation.SettlementBytes
	if change != nil {
		change(&input)
	}
	bindUpdatePlanFixture(t, &input.updatePreparation, input.plan, input.journal)
	updateHoldCheck(t, store.publishUpdatePreparation(ctx, input))
	repairSeed(t, c, journalUpdateTestOpen(input.OperationID))

	key := updateTxnKey{store.scope.InstallationID, input.OperationID, input.Initial.Counter}
	subject := updateTxnSubject{intent: input.plan.IntentID, key: key, owner: input.updateTxnOwner()}
	events := updateTxnFixture(updateTxnEventLimit).progress.entries
	events[0].previous.id = input.plan.IntentID
	for _, event := range events[:8] {
		event.subject, event.proof = subject, ""
		var ack updateFenceAcknowledgment
		if event.link.revision == 6 {
			ack, err = store.acknowledgeUpdateMaintenance(ctx, input.updatePreparation, input.StopEpoch, subject)
			updateHoldCheck(t, err)
		}
		kind, body := progressTestBody(event.link.revision)
		updateHoldCheck(t, store.appendUpdateProgress(ctx, event, progressTestLine(event), kind, body, ack))
		if event.link.revision == 1 {
			updateHoldCheck(t, store.publishUpdateMaintenance(ctx, input.updatePreparation, updateLogObserve(t, c)))
		}
	}
	return commandCopyFixture{input: input, subject: subject, dir: c.path("journal", "updates", key.operation)}
}

func assertCommandCopyAbsent(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be absent: %v", filepath.Base(name), err)
	}
}

func commandCopyPGTree(t *testing.T, c *Cell) map[string]updateHoldTreeEntry {
	t.Helper()
	pg := filepath.Join(filepath.Base(c.cfg.Root), "pg")
	tree := updateHoldTree(t, c)
	maps.DeleteFunc(tree, func(name string, _ updateHoldTreeEntry) bool {
		return name != pg && !strings.HasPrefix(name, pg+"/")
	})
	return tree
}

func startCommandCopyFixture(t *testing.T, c *Cell, scope *updateCommandScope, copyCold bool) commandCopyFixture {
	t.Helper()
	f := prepareCommandCopyFixture(t, c, scope, nil)
	updateHoldCheck(t, scope.startCommandCopy(t.Context()))
	if copyCold {
		updateHoldCheck(t, scope.copyCommandCold(t.Context()))
	}
	return f
}

func freshCommandCopyScope(t *testing.T, c *Cell, original *updateCommandScope) *updateCommandScope {
	t.Helper()
	ctx := t.Context()
	store, err := newUpdateStore(ctx, c, original.store.hold)
	updateHoldCheck(t, err)
	store.installation = original.store.installation
	store, err = store.underUpdateColdSource(*original.store.cold)
	updateHoldCheck(t, err)
	cold := *original.sourceAdmission.cold
	cold.source = store.cold
	return &updateCommandScope{store: &store, ctx: ctx, sourceAdmission: &updateSourceAdmission{cold: &cold}}
}

func TestCommandCopySuccess(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := prepareCommandCopyFixture(t, c, scope, nil)
		ctx := t.Context()
		before := commandCopyPGTree(t, c)
		updateHoldCheck(t, scope.startCommandCopy(ctx))
		updateHoldCheck(t, scope.copyCommandCold(ctx))

		log := updateLogObserve(t, c)
		if len(log.lines) != 9 || log.tornTail {
			t.Fatal("copy did not leave exactly nine complete progress lines")
		}
		seen, err := c.observeUpdateProgress(ctx, log, f.subject)
		updateHoldCheck(t, err)
		event := seen.progress.entries[8]
		if seen.progress.head != event.link || event.link.revision != 9 || !strings.HasPrefix(event.link.id, "event_") ||
			event.previous != seen.progress.entries[7].link || event.kind != updateTxnStarted || event.state != updateRecoveryVerified {
			t.Fatal("line nine did not carry a fresh, linked copy start event")
		}
		var proof updateProgressProof
		_, err = readUpdateProgressRecord(ctx, filepath.Join(f.dir, updateProgressName("proof", 9)), &proof)
		updateHoldCheck(t, err)
		if proof.Event != event.link.id || proof.Kind != "copy-and-stage" || proof.Body != nil {
			t.Fatal("copy start proof did not name its event, kind and null body")
		}

		copyState, err := scope.store.readUpdateCopy(ctx, f.subject.key, scope.sourceAdmission.cold.witness)
		updateHoldCheck(t, err)
		if copyState.phase != updateCopyWitnessed {
			t.Fatal("completed database copy had no durable witness")
		}
		working, err := os.Stat(filepath.Join(f.dir, "reserve", "working"))
		updateHoldCheck(t, err)
		if working.Size() != 0 {
			t.Fatal("working reserve was not fully returned")
		}
		pieceSize := f.input.plan.SettlementBytes / updateReserveTestPieces
		for _, name := range updateReserveTestNames[:updateReserveTestPieces] {
			piece, err := os.Stat(filepath.Join(f.dir, "reserve", name))
			updateHoldCheck(t, err)
			if uint64(piece.Size()) != pieceSize {
				t.Fatalf("incorrect retained size for %s", name)
			}
		}
		if !maps.Equal(before, commandCopyPGTree(t, c)) {
			t.Fatal("copy changed the source database tree")
		}
		witness := updateEventTestRead(t, filepath.Join(f.dir, "copy", "witness.json"))
		if scope.copyWitnessDigest != fmt.Sprintf("%x", sha256.Sum256(witness)) {
			t.Fatal("kept digest does not identify the durable copy witness")
		}
	})
}

func TestCommandCopyRequiresEventNine(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := prepareCommandCopyFixture(t, c, scope, nil)
		err := scope.copyCommandCold(t.Context())
		assertCommandCopyAbsent(t, filepath.Join(f.dir, "reserve"))
		if !errors.Is(err, errUpdateProgress) {
			t.Fatalf("copy at event eight returned %v", err)
		}
	})
}

func TestCommandCopyAdmission(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*updateSourceAdmission)
	}{
		{"empty", func(a *updateSourceAdmission) { *a = updateSourceAdmission{} }},
		{"foreign_source", func(a *updateSourceAdmission) { source := *a.cold.source; a.cold.source = &source }},
		{"nil_plan", func(a *updateSourceAdmission) { a.cold.witness.plan = nil }},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				f := prepareCommandCopyFixture(t, c, scope, nil)
				ctx := t.Context()
				updateHoldCheck(t, scope.startCommandCopy(ctx))
				row.change(scope.sourceAdmission)
				err := scope.copyCommandCold(ctx)
				assertCommandCopyAbsent(t, filepath.Join(f.dir, "reserve"))
				if !errors.Is(err, errUpdateColdChanged) {
					t.Fatalf("copy with changed cold admission returned %v", err)
				}
			})
		})
	}
}

func TestCommandCopyFreshHolder(t *testing.T) {
	for _, step := range []string{"start", "copy"} {
		t.Run(step, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, original *updateCommandScope) {
				prepareCommandCopyFixture(t, c, original, nil)
				ctx := t.Context()
				if step == "copy" {
					updateHoldCheck(t, original.startCommandCopy(ctx))
				}
				fresh := freshCommandCopyScope(t, c, original)
				call := fresh.startCommandCopy
				if step == "copy" {
					call = fresh.copyCommandCold
				}
				before := updateHoldTree(t, c)
				err := call(ctx)
				updateHoldUnchanged(t, c, before)
				if !errors.Is(err, errUpdateStoreScope) {
					t.Fatalf("fresh holder used an operation it did not spend: %v", err)
				}
			})
		})
	}
}

func TestCommandCopyAbortRecord(t *testing.T) {
	for _, step := range []string{"start", "copy"} {
		t.Run(step, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				f := prepareCommandCopyFixture(t, c, scope, nil)
				ctx := t.Context()
				call := scope.startCommandCopy
				if step == "copy" {
					updateHoldCheck(t, scope.startCommandCopy(ctx))
					call = scope.copyCommandCold
				}
				updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updateAbortName), []byte("{}"), 0o600))
				before := updateHoldTree(t, c)
				err := call(ctx)
				updateHoldUnchanged(t, c, before)
				if !errors.Is(err, errUpdateProgress) {
					t.Fatalf("copy step ignored the existing abort record: %v", err)
				}
			})
		})
	}
}

func TestCommandCopySourceChanges(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := prepareCommandCopyFixture(t, c, scope, nil)
		ctx := t.Context()
		updateHoldCheck(t, scope.startCommandCopy(ctx))
		var changed bool
		err := updateCopyTestHooks(func(stage string) error {
			if stage == "operation-sync" {
				file, err := os.OpenFile(c.path("pg", "base", "100"), os.O_WRONLY|os.O_APPEND, 0)
				updateHoldCheck(t, err)
				_, writeErr := file.WriteString("x")
				updateHoldCheck(t, errors.Join(writeErr, file.Close()))
				changed = true
			}
			return nil
		}, nil, func() error { return scope.copyCommandCold(ctx) })
		if !changed {
			t.Fatal("copy did not reach the source-change injection")
		}
		assertCommandCopyAbsent(t, filepath.Join(f.dir, "copy", "witness.json"))
		working, statErr := os.Stat(filepath.Join(f.dir, "reserve", "working"))
		updateHoldCheck(t, statErr)
		if working.Size() == 0 {
			t.Fatal("working reserve was returned after the witness refused the changed source")
		}
		if !errors.Is(err, errUpdateCopyInvalid) || scope.copyWitnessDigest != "" {
			t.Fatalf("changed source returned %v or retained a witness digest", err)
		}
	})
}

func TestCommandCopyWorkEnds(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := prepareCommandCopyFixture(t, c, scope, nil)
		updateHoldCheck(t, scope.startCommandCopy(t.Context()))
		work, operation, _, endWork, _ := updateCancellationContexts(t)
		err := updateCopyTestHooks(func(stage string) error {
			if stage == "record-create" {
				endWork()
			}
			return nil
		}, nil, func() error { return scope.copyCommandCold(work) })
		if err != context.Canceled {
			t.Fatalf("copy did not return the WORK cancellation: %v", err)
		}
		assertCommandCopyAbsent(t, filepath.Join(f.dir, "copy", "witness.json"))
		copyState, err := scope.store.readUpdateCopy(operation, f.subject.key, scope.sourceAdmission.cold.witness)
		updateHoldCheck(t, err)
		if copyState.phase != updateCopyComplete {
			t.Fatal("the inventory publication did not finish on OPERATION")
		}
		prefix, err := scope.readCommandPrefix(operation)
		updateHoldCheck(t, err)
		if len(prefix.Lines) != 9 || prefix.UpdateID != f.subject.key.operation || prefix.TornTail {
			t.Fatal("the operation could not reread its complete prefix after WORK ended")
		}
	})
}

func TestCommandCopyReserveReturnFails(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := prepareCommandCopyFixture(t, c, scope, nil)
		ctx := t.Context()
		updateHoldCheck(t, scope.startCommandCopy(ctx))
		var failedTruncate bool
		err := updateCopyTestHooks(nil, func(stage string) error {
			if stage == "truncate" {
				if _, err := os.Stat(filepath.Join(f.dir, "copy", "witness.json")); err == nil {
					failedTruncate = true
					return unix.EIO
				} else if !errors.Is(err, os.ErrNotExist) {
					updateHoldCheck(t, err)
				}
			}
			return nil
		}, func() error { return scope.copyCommandCold(ctx) })
		if !failedTruncate || err == nil || scope.store.hold.RevalidatePair(ctx, c.cfg.Root) == nil {
			t.Fatal("post-witness truncate did not end the holder's right to write")
		}
		if scope.copyWitnessDigest != "" {
			t.Fatal("kept a witness digest before returning the working reserve")
		}
	})
}

func TestCommandCopyRoom(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := prepareCommandCopyFixture(t, c, scope, nil)
		ctx := t.Context()
		updateHoldCheck(t, scope.startCommandCopy(ctx))

		work, _, _, _, _ := updateCancellationContexts(t)
		for _, check := range []struct {
			name             string
			beforeAllocation bool
			call             func(context.Context, func(context.Context, uint64, bool) (uint64, uint64, error)) error
		}{
			{"copy", true, scope.checkCommandCopyRoom},
			{"stage", false, scope.checkCommandStageRoom},
		} {
			if !check.beforeAllocation {
				updateHoldCheck(t, scope.copyCommandCold(ctx))
			}
			t.Run(check.name, func(t *testing.T) {
				tree := updateHoldTree(t, c)
				calls := 0
				measure := func(names uint64) func(context.Context, uint64, bool) (uint64, uint64, error) {
					return func(got context.Context, block uint64, beforeAllocation bool) (uint64, uint64, error) {
						calls++
						if got != work || block != f.input.plan.ReserveBlockSize || beforeAllocation != check.beforeAllocation {
							t.Fatal("room measurement received the wrong context, block size or allocation phase")
						}
						return 1, names, nil
					}
				}
				if err := check.call(work, measure(1)); err != nil {
					t.Fatalf("room reading refused a small staging tree: %v", err)
				}
				if err := check.call(work, measure(math.MaxUint64/2)); err != errUpdateReserveInsufficient {
					t.Fatalf("room reading failed to charge staging inodes: %v", err)
				}
				if calls != 2 {
					t.Fatalf("measured the staging tree %d times for two readings", calls)
				}
				updateHoldUnchanged(t, c, tree)
			})
		}
	})
}

func TestCommandFinishCopy(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := startCommandCopyFixture(t, c, scope, true)
		ctx := t.Context()
		updateHoldCheck(t, scope.finishCommandCopy(ctx, f.input.Generation))

		log := updateLogObserve(t, c)
		if len(log.lines) != 10 || log.tornTail {
			t.Fatal("copy completion did not leave exactly ten complete progress lines")
		}
		seen, err := c.observeUpdateProgress(ctx, log, f.subject)
		updateHoldCheck(t, err)
		event := seen.progress.entries[9]
		if seen.progress.head != event.link || event.link.revision != 10 || !strings.HasPrefix(event.link.id, "event_") ||
			event.link.id == event.previous.id || event.previous != seen.progress.entries[8].link ||
			event.kind != updateTxnCompleted || event.state != updateRecoveryVerified {
			t.Fatal("line ten did not carry a fresh, linked copy completion event")
		}
		var proof updateProgressProof
		_, err = readUpdateProgressRecord(ctx, filepath.Join(f.dir, updateProgressName("proof", 10)), &proof)
		updateHoldCheck(t, err)
		if proof.Event != event.link.id || proof.Kind != "copy-witness" {
			t.Fatal("copy completion proof did not name its event and kind")
		}
		witness := updateEventTestRead(t, filepath.Join(f.dir, "copy", "witness.json"))
		want := fmt.Sprintf(`{"version":1,"witness":"%x"}`, sha256.Sum256(witness))
		if string(proof.Body) != want {
			t.Fatal("copy completion proof body did not identify the durable copy witness")
		}
	})
}

func TestCommandFinishCopyRefuses(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"no_witness", nil},
		{"wrong_generation", errUpdateProgress},
		{"fresh_holder", errUpdateStoreScope},
		{"abort_record", errUpdateProgress},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				f := startCommandCopyFixture(t, c, scope, row.name != "no_witness")
				generation := f.input.Generation
				switch row.name {
				case "wrong_generation":
					generation = "stable-2-ffffffffffffffff"
				case "fresh_holder":
					digest := scope.copyWitnessDigest
					scope = freshCommandCopyScope(t, c, scope)
					scope.copyWitnessDigest = digest
				case "abort_record":
					updateHoldCheck(t, os.WriteFile(filepath.Join(f.dir, updateAbortName), []byte("{}"), 0o600))
				}
				before := updateHoldTree(t, c)
				err := scope.finishCommandCopy(t.Context(), generation)
				log := updateLogObserve(t, c)
				if len(log.lines) != 9 || log.tornTail {
					t.Error("refused copy completion changed the nine complete progress lines")
				}
				updateHoldUnchanged(t, c, before)
				if err == nil || (row.want != nil && !errors.Is(err, row.want)) {
					t.Fatalf("copy completion refusal returned %v", err)
				}
			})
		})
	}
}

func TestCommandRecheckSource(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"good", nil},
		{"changed", errUpdateColdChanged},
		{"foreign_source", errUpdateColdChanged},
	} {
		t.Run(row.name, func(t *testing.T) {
			withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
				f := startCommandCopyFixture(t, c, scope, true)
				ctx := t.Context()
				updateHoldCheck(t, scope.finishCommandCopy(ctx, f.input.Generation))
				switch row.name {
				case "changed":
					file, err := os.OpenFile(c.path("pg", "base", "100"), os.O_WRONLY|os.O_APPEND, 0)
					updateHoldCheck(t, err)
					_, writeErr := file.WriteString("x")
					updateHoldCheck(t, errors.Join(writeErr, file.Close()))
				case "foreign_source":
					cold := scope.sourceAdmission.cold
					source := *cold.source
					cold.source = &source
				}
				before := updateHoldTree(t, c)
				if err := scope.recheckCommandSource(ctx); err != row.want {
					t.Errorf("cold-source recheck returned %v, want %v", err, row.want)
				}
				updateHoldUnchanged(t, c, before)
			})
		})
	}
}

func TestCommandSweptAndMigrationRoom(t *testing.T) {
	withColdAdmissionScope(t, nil, func(c *Cell, scope *updateCommandScope) {
		f := startCommandCopyFixture(t, c, scope, true)
		work, _, _, _, _ := updateCancellationContexts(t)
		for _, row := range []struct {
			name          string
			blocks, names uint64
			want          error
		}{
			{"swept_fits", 1, 1, nil},
			{"swept_blocks", 1 << 40, 1, errUpdateReserveInsufficient},
			{"swept_inodes", 1, 1 << 50, errUpdateReserveInsufficient},
		} {
			t.Run(row.name, func(t *testing.T) {
				before := updateHoldTree(t, c)
				calls := 0
				err := scope.checkCommandSweptRoom(work, func(ctx context.Context, unit uint64) (uint64, uint64, error) {
					calls++
					if ctx != work || unit != f.input.plan.ReserveBlockSize {
						t.Fatal("post-sweep measurement received the wrong context or allocation unit")
					}
					return row.blocks, row.names, nil
				})
				if err != row.want {
					t.Errorf("post-sweep room returned %v, want %v", err, row.want)
				}
				if calls != 1 {
					t.Errorf("post-sweep room measured the staging tree %d times, want one", calls)
				}
				updateHoldUnchanged(t, c, before)
			})
		}
		t.Run("migration_before_event_ten", func(t *testing.T) {
			before := updateHoldTree(t, c)
			if err := scope.checkCommandMigrationRoom(work); err != errUpdateProgress {
				t.Errorf("migration room before event ten returned %v", err)
			}
			updateHoldUnchanged(t, c, before)
		})
		updateHoldCheck(t, scope.finishCommandCopy(work, f.input.Generation))
		t.Run("migration_after_event_ten", func(t *testing.T) {
			before := updateHoldTree(t, c)
			if err := scope.checkCommandMigrationRoom(work); err != nil {
				t.Errorf("migration room after event ten returned %v", err)
			}
			updateHoldUnchanged(t, c, before)
		})
	})
}
