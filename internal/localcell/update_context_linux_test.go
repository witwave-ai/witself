//go:build linux

package localcell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

func updateCancellationContexts(t *testing.T) (work, operation, held context.Context, endWork, endOperation context.CancelFunc) {
	t.Helper()
	base, endWork := context.WithCancel(t.Context())
	held, endOperation = context.WithCancel(context.WithoutCancel(base))
	t.Cleanup(endWork)
	t.Cleanup(endOperation)
	return WithUpdateOperation(base, held), WithUpdateOperation(held, held), held, endWork, endOperation
}

func expiredUpdateStep(parent context.Context, t *testing.T) context.Context {
	t.Helper()
	step, end := context.WithDeadline(parent, time.Now().Add(-time.Second))
	t.Cleanup(end)
	return step
}

type updateContextPair func(context.Context, string) error

func (f updateContextPair) RevalidatePair(ctx context.Context, root string) error {
	return f(ctx, root)
}

func TestUpdateOperationCarriedHoldChecks(t *testing.T) {
	for _, row := range []string{"work-deadline", "operation-deadline", "work-canceled", "hold-lost", "operation-ended"} {
		t.Run(row, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			work, operation, held, endWork, endOperation := updateCancellationContexts(t)
			ctx := work
			switch row {
			case "work-deadline":
				ctx = expiredUpdateStep(work, t)
			case "operation-deadline":
				ctx = expiredUpdateStep(operation, t)
			case "work-canceled", "hold-lost":
				endWork()
			case "operation-ended":
				endOperation()
			}
			var installation, pair, host []context.Context
			s.installation = updateStoreTestInstallation(func(ctx context.Context, _ string) error {
				installation = append(installation, ctx)
				return nil
			})
			cold := updateColdSource{
				cell: s.cell, installationID: s.scope.InstallationID,
				hold: updateContextPair(func(ctx context.Context, root string) error {
					pair = append(pair, ctx)
					return s.hold.RevalidatePair(ctx, root)
				}),
				hostSession: updateColdTestHost(func(ctx context.Context, _ string) error {
					host = append(host, ctx)
					return ctx.Err()
				}),
			}
			var restore func()
			if row == "hold-lost" {
				restore = commandAuthorityExchange(t, s.cell, updateHoldRunFile)
				t.Cleanup(func() {
					if restore != nil {
						restore()
					}
				})
			}
			err := cold.checkUpdateColdHolds(ctx)
			lost := row == "hold-lost" || row == "operation-ended"
			if lost && !errors.Is(err, errUpdateColdHold) || !lost && err != ctx.Err() {
				t.Fatalf("cold check returned %v, lost hold = %v, step error = %v", err, lost, ctx.Err())
			}
			s.cold = &cold
			if s.checkReadUpdateStore(ctx) {
				t.Fatal("canceled step or failed hold admitted the store read")
			}
			if !lost && len(host) != 2 {
				t.Fatal("ended work prevented the store from checking its host hold")
			}
			if updateProcessHolds(ctx, s) {
				t.Fatal("canceled step or failed hold admitted work")
			}
			if got := s.checkReadUpdateStore(operation); got == lost {
				t.Fatalf("same-hold reread = %v, hold loss = %v", got, lost)
			}
			for _, contexts := range [][]context.Context{installation, pair, host} {
				if len(contexts) == 0 || slices.ContainsFunc(contexts, func(ctx context.Context) bool { return ctx != held }) {
					t.Fatal("hold did not receive the underlying operation context")
				}
			}
			if got := s.hold.RevalidatePair(t.Context(), s.cell.cfg.Root); (got != nil) != lost {
				t.Fatalf("ordinary pair revalidation after the cut = %v", got)
			}
			if lost {
				if restore != nil {
					restore()
					restore = nil
				}
				updateHoldCheck(t, s.hold.Close())
				fresh := openUpdateStoreFixture(t, s.cell)
				if !fresh.checkReadUpdateStore(t.Context()) {
					t.Fatal("fresh holder could not read the stable store")
				}
			}
		})
	}
}

func TestUpdateOperationOwnerCancellation(t *testing.T) {
	for _, lost := range []bool{false, true} {
		name := "work-only"
		if lost {
			name = "pair-lost"
		}
		t.Run(name, func(t *testing.T) {
			cell, hold, manifest := updateOwnerFixture(t)
			work, operation, _, endWork, _ := updateCancellationContexts(t)
			var restore func()
			cell.observeRootWalk = func(begin bool) {
				if !begin {
					cell.observeRootWalk = nil
					endWork()
					if lost {
						restore = commandAuthorityExchange(t, cell, updateHoldRunFile)
					}
				}
			}
			owner, reason := cell.readUpdateStableOwner(work, hold)
			want := updateTxnStableMemberUnreadable
			if lost {
				defer restore()
				want = updateTxnMissingExclusion
			}
			if reason != want || !reflect.DeepEqual(owner, update.StableOwner{}) {
				t.Fatalf("canceled owner read returned reason %v, want %v without owner", reason, want)
			}
			owner, reason = cell.readUpdateStableOwner(operation, hold)
			if lost && reason != updateTxnMissingExclusion || !lost && (reason != 0 || owner.InstallationID != manifest.InstallationID) {
				t.Fatalf("owner reread under same hold returned reason %v", reason)
			}
		})
	}
}

func TestUpdateOperationExclusionCancellation(t *testing.T) {
	for _, cut := range []string{"before", "selection", "revision", "revision-with-hold-loss", "failed-revision-with-hold-loss"} {
		t.Run(cut, func(t *testing.T) {
			f := newUpdateEvidenceFixture(t, false)
			f.appendThrough(t, 1)
			work, operation, _, endWork, _ := updateCancellationContexts(t)
			reader := f.reader(update.HandoffOld, false)
			selection := reader.selection
			revision := reader.revision
			var restore func()
			lost := strings.HasSuffix(cut, "with-hold-loss")
			reader.selection = func(ctx context.Context, generation int, prep updatePreparationInput, seen updateProgressObservation) update.HandoffSelection {
				if ctx != work {
					t.Fatal("selection did not receive work")
				}
				if cut == "selection" {
					endWork()
				}
				return selection(ctx, generation, prep, seen)
			}
			reader.revision = func(ctx context.Context) (uint64, bool) {
				if ctx != work {
					t.Fatal("revision did not receive work")
				}
				if cut == "revision" || lost {
					endWork()
				}
				if lost {
					restore = commandAuthorityExchange(t, f.cell, updateHoldRunFile)
				}
				if cut == "failed-revision-with-hold-loss" {
					return 0, false
				}
				return revision(ctx)
			}
			if cut == "before" {
				endWork()
			}
			seen := f.readUpdateEvidence(work, nil, reader)
			want, wantReread := updateEvidenceChanged, updateEvidenceComplete
			if lost {
				defer restore()
				want, wantReread = updateEvidenceHoldLost, updateEvidenceHoldLost
			}
			if seen.reason != want || seen.input.exclusionProof != "" {
				t.Fatalf("canceled read returned reason %v and exclusion = %v", seen.reason, seen.input.exclusionProof != "")
			}
			seen = f.readUpdateEvidence(operation, nil, f.reader(update.HandoffOld, false))
			if seen.reason != wantReread || (seen.input.exclusionProof != "") != (wantReread == updateEvidenceComplete) {
				t.Fatalf("reread returned reason %v and exclusion = %v", seen.reason, seen.input.exclusionProof != "")
			}
		})
	}
}

func TestUpdateOperationIdleCancellation(t *testing.T) {
	for index, cut := range []string{"owner", "inventory"} {
		t.Run(cut, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			work, operation, _, endWork, _ := updateCancellationContexts(t)
			reads := 0
			s.cell.observeRootWalk = func(begin bool) {
				if !begin {
					reads++
					if reads == index+1 {
						endWork()
					}
				}
			}
			seen := s.readUpdateEvidence(work, nil, updateEvidenceReader{})
			if seen.reason != updateEvidenceChanged || seen.input.presence != updateTxnUnknown || work.Err() == nil {
				t.Fatalf("canceled idle read returned reason %v and presence %v", seen.reason, seen.input.presence)
			}
			seen = s.readUpdateEvidence(operation, nil, updateEvidenceReader{})
			if seen.reason != updateEvidenceNothingOpen || seen.input.presence != updateTxnAbsent {
				t.Fatalf("same-hold idle reread returned reason %v and presence %v", seen.reason, seen.input.presence)
			}
		})
	}
}

func TestUpdateCancellationReserveRecords(t *testing.T) {
	ledgerEffects := []string{"mkdir", "parent-sync", "record-create", "record-write", "record-sync", "record-rename", "directory-sync"}
	allocationEffects := []string{"create", "allocate", "file-sync", "directory-sync"}
	stages := append(slices.Clone(ledgerEffects), allocationEffects...)
	for cut, stage := range stages {
		t.Run(strconv.Itoa(cut)+"/"+stage, func(t *testing.T) {
			f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
			work, operation, _, stopWork, _ := updateCancellationContexts(t)
			var effects []string
			err := updateCopyTestHooks(nil, func(stage string) error {
				effects = append(effects, stage)
				if len(effects) == cut+1 {
					stopWork()
				}
				return nil
			}, func() error { return f.create(work) })
			wantFiles, want := 0, ledgerEffects
			if cut >= len(ledgerEffects) {
				wantFiles, want = 1, stages
			}
			if !errors.Is(err, context.Canceled) || !slices.Equal(effects, want) {
				t.Fatalf("reserve cancellation returned %v after %v, want %v", err, effects, want)
			}
			seen, err := f.store.readUpdateReserve(operation, f.key)
			updateHoldCheck(t, err)
			if seen.phase != updateReserveStarted || seen.ledger != updateReserveRecordName ||
				len(seen.files) != wantFiles || wantFiles == 1 && seen.files[updateReserveTestNames[0]] != 2*f.block {
				t.Fatal("same holder did not reread the exact completed ledger and allocation")
			}
		})
	}

	t.Run("observe", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		work, operation, _, stopWork, _ := updateCancellationContexts(t)
		syncs := 0
		err := updateCopyTestHooks(nil, func(stage string) error {
			if stage == "observe-sync" {
				syncs++
				if syncs == 2 {
					stopWork()
				}
			}
			return nil
		}, func() error {
			seen, err := f.store.readUpdateReserve(work, f.key)
			if err == nil && (seen.phase != updateReserveComplete || seen.files[updateReserveWorkingName] != 3*f.block) {
				t.Fatal("settlement did not finish the full observation")
			}
			return err
		})
		updateHoldCheck(t, err)
		if syncs != len(updateReserveTestNames)+3 || !f.store.checkUpdateStore(operation) {
			t.Fatal("reserve observation did not sync every member under the same hold")
		}
	})

	t.Run("return", func(t *testing.T) {
		f := newUpdateReserveTestFixture(t, newUpdateStoreFixture(t))
		updateHoldCheck(t, f.create(t.Context()))
		work, operation, _, stopWork, _ := updateCancellationContexts(t)
		var effects []string
		err := updateCopyTestHooks(nil, func(stage string) error {
			effects = append(effects, stage)
			if stage == "file-sync" {
				stopWork()
			}
			return nil
		}, func() error { return f.store.shrinkUpdateReserve(work, f.key, f.block) })
		updateHoldCheck(t, err)
		if !slices.Equal(effects, []string{"truncate", "file-sync"}) {
			t.Fatal("reserve return did not finish exactly one truncation and sync")
		}
		seen, err := f.store.readUpdateReserve(operation, f.key)
		updateHoldCheck(t, err)
		if seen.files[updateReserveWorkingName] != 2*f.block {
			t.Fatal("the same holder did not reread the admitted return")
		}
	})
}

func TestUpdateCancellationCopyRecords(t *testing.T) {
	t.Run("between_blocks", func(t *testing.T) {
		f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
		work, operation, _, stopWork, _ := updateCancellationContexts(t)
		var truncations, syncs int
		var afterReturn []string
		fileStarted := false
		err := updateCopyTestHooks(func(stage string) error {
			if stage == "create" {
				fileStarted = true
			}
			if syncs != 0 {
				afterReturn = append(afterReturn, stage)
			}
			return nil
		}, func(stage string) error {
			if !fileStarted {
				return nil
			}
			switch stage {
			case "truncate":
				truncations++
			case "file-sync":
				syncs++
				stopWork()
			}
			return nil
		}, func() error { return f.store.copyUpdateCold(work, f.key, f.witness) })
		if !errors.Is(err, context.Canceled) || truncations != 1 || syncs != 1 ||
			!slices.Equal(afterReturn, []string{"allocate"}) {
			t.Fatal("copy did not stop at the first productive effect after the admitted reserve return")
		}
		seen, err := f.store.readUpdateCopy(operation, f.key, f.witness)
		updateHoldCheck(t, err)
		if seen.phase != updateCopyPartial {
			t.Fatal("same holder could not reread the interrupted copy")
		}
	})

	for _, cut := range []string{"record-create", "record-write", "record-sync", "record-close", "record-rename", "record-directory-sync", "operation-sync"} {
		t.Run("inventory/"+cut, func(t *testing.T) {
			f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
			work, operation, _, stopWork, _ := updateCancellationContexts(t)
			reached := false
			err := updateCopyTestHooks(func(stage string) error {
				if stage == cut {
					reached = true
					stopWork()
				}
				return nil
			}, nil, func() error { return f.store.copyUpdateCold(work, f.key, f.witness) })
			updateHoldCheck(t, err)
			seen, err := f.store.readUpdateCopy(operation, f.key, f.witness)
			updateHoldCheck(t, err)
			if !reached || seen.phase != updateCopyComplete || seen.inventory.CheckpointID != f.key.operation {
				t.Fatal("admitted inventory did not finish its exact copy observation")
			}
		})
	}

	for _, cut := range []string{"witness-create", "witness-write", "witness-sync", "witness-close", "witness-rename", "witness-directory-sync"} {
		t.Run("witness/"+cut, func(t *testing.T) {
			f := completeUpdateWitnessFixture(t)
			work, operation, _, stopWork, _ := updateCancellationContexts(t)
			reached := false
			var digest string
			err := updateCopyTestHooks(func(stage string) error {
				if stage == cut {
					reached = true
					stopWork()
				}
				return nil
			}, nil, func() error {
				var err error
				digest, err = f.store.publishUpdateCopyWitness(work, f.key, f.witness)
				return err
			})
			updateHoldCheck(t, err)
			raw, err := os.ReadFile(filepath.Join(f.copyDir, checkpointWitnessName))
			updateHoldCheck(t, err)
			seen, err := f.store.readUpdateCopy(operation, f.key, f.witness)
			updateHoldCheck(t, err)
			if !reached || seen.phase != updateCopyWitnessed || digest != updateProgressDigest(raw) {
				t.Fatal("admitted witness did not finish its exact byte reread")
			}
		})
	}
}

func TestUpdateCancellationLaunchCuts(t *testing.T) {
	for _, row := range []struct {
		cut   string
		phase updatePermitState
	}{
		{"opened", updatePermitIntentOnly},
		{"rechecked", updatePermitBound},
		{"permitted", updatePermitPermitted},
	} {
		t.Run(row.cut, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			f.store.cell.cfg.Timeout = 600 * time.Millisecond
			work, operation, _, stopWork, _ := updateCancellationContexts(t)
			var cuts []string
			p, err := launchUpdateProcess(work, f.store, f.intent, f.args(), f.environment(), nil, func(cut string, process updateLaunchedProcess) {
				cuts = append(cuts, cut)
				if cut == "opened" {
					group, err := unix.Getpgid(process.PID)
					updateHoldCheck(t, err)
					if group != process.PID {
						t.Error("private launch inherited the command's process group")
					}
				}
				if cut == row.cut {
					if cut == "permitted" {
						stopWork()
					} else {
						time.Sleep(f.store.cell.cfg.Timeout)
					}
				}
			})
			stopUpdateProcess(t, p)
			if err == nil || len(cuts) == 0 || cuts[len(cuts)-1] != row.cut || slices.Contains(cuts, "released") {
				t.Fatalf("expired launch crossed its grant boundary: err=%v cuts=%v", err, cuts)
			}
			if (work.Err() != nil) != (row.cut == "permitted") || !f.store.checkUpdateStore(operation) {
				t.Fatal("launch ended the wrong context or invalidated the hold")
			}
			seen := f.read(t, row.phase)
			if row.cut == "opened" {
				state := f.store.observeUpdateExitAttempt(operation, seen, seen.Intent.Boot, updateExitAbort, nil, 0, nil, updateExitRestricted)
				if state != updateExitStillThere {
					t.Fatal("unbound intent did not retain its living coordinator")
				}
			}
			deadline := time.Now().Add(updateProcessTestLimit)
			for {
				_, alive, err := processIdentity(p.PID)
				updateHoldCheck(t, err)
				assertUpdateProcessNoEffect(t, f.marker())
				if !alive {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("private helper remained after its grant was refused")
				}
				time.Sleep(5 * time.Millisecond)
			}
		})
	}
}

func TestUpdateCancellationPGProfileDirectories(t *testing.T) {
	for cut := 1; cut <= 2; cut++ {
		t.Run(strconv.Itoa(cut), func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			work, operation, _, stopWork, _ := updateCancellationContexts(t)
			hostChecks := 0
			store, err := f.store.underUpdateColdSource(updateColdSource{f.store.cell, f.store.hold, f.store.scope.InstallationID,
				updateColdTestHost(func(received context.Context, _ string) error {
					if received != updateOperation(operation) {
						t.Fatal("profile host check received the productive context")
					}
					hostChecks++
					if hostChecks == cut*2 {
						stopWork()
					}
					return nil
				})})
			updateHoldCheck(t, err)
			config := f.store.cell.path("journal", "updates", f.intent.Scope.Operation, updatePGConfigDir)
			endpoint := filepath.Join(config, updatePGSocketDir)
			syncDir := syncUpdateJournalDirectory
			t.Cleanup(func() { syncUpdateJournalDirectory = syncDir })
			var synced []string
			syncUpdateJournalDirectory = func(name string) error {
				synced = append(synced, name)
				return syncDir(name)
			}
			profile := updatePGConfig{main: []byte("main"), hba: []byte("access")}
			if err := store.prepareUpdatePGProfile(work, config, endpoint, profile, false); err == nil {
				t.Fatal("interrupted directory setup admitted another directory or a profile file")
			}
			if !slices.Equal(synced, []string{filepath.Dir(config), config}[:cut]) {
				t.Fatal("profile did not sync exactly the parents of its admitted directories")
			}
			if _, err := os.Lstat(filepath.Join(config, updatePGMain)); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("cancelled setup published a profile file")
			}
			updateHoldCheck(t, store.prepareUpdatePGProfile(operation, config, endpoint, profile, false))
		})
	}
}

func TestUpdateCancellationPGConnectionLimit(t *testing.T) {
	f := newUpdateProcessFixture(t)
	f.store.cell.cfg.Timeout = 80 * time.Millisecond
	dir := t.TempDir()
	socket, err := os.Open(dir)
	updateHoldCheck(t, err)
	defer func() { _ = socket.Close() }()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: updatePGSocketPath(socket), Net: "unix"})
	updateHoldCheck(t, err)
	defer func() { _ = listener.Close() }()
	updateHoldCheck(t, os.Chmod(updatePGSocketPath(socket), 0o700))
	pid := os.Getpid()
	birth, alive, err := processIdentity(pid)
	if err != nil || !alive {
		t.Fatal("could not record the identity of the stalled listener")
	}
	pidfile := []string{strconv.Itoa(pid), dir, "1790000123", "5432", updatePGSocketRelative, "", "83 10", "ready   ", ""}
	updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "postmaster.pid"), []byte(strings.Join(pidfile, "\n")), 0o600))
	config, err := updatePGClientConfig("fixture")
	updateHoldCheck(t, err)
	work, operation, _, _, _ := updateCancellationContexts(t)
	ctx, cancel := context.WithTimeout(work, time.Second)
	defer cancel()
	got, err := f.store.waitUpdatePG(ctx, updateLaunchedProcess{PID: pid, Identity: birth}, dir, nil, socket, config, "12345", true)
	if got != (updatePGIncarnation{}) || err != errUpdatePGLogin || ctx.Err() != nil || !f.store.checkUpdateStore(operation) {
		t.Fatalf("stalled login did not stop at its independent deadline: %v", err)
	}
	updateHoldCheck(t, listener.SetDeadline(time.Now().Add(time.Second)))
	conn, err := listener.AcceptUnix()
	updateHoldCheck(t, err)
	updateHoldCheck(t, conn.Close())
}

func TestUpdateCancellationPrivatePostgres(t *testing.T) {
	const controller = "WITSELF_UPDATE_CANCEL_CONTROLLER"
	if os.Getenv(controller) == "1" {
		group, err := unix.Getpgid(0)
		updateHoldCheck(t, err)
		if group != os.Getpid() {
			t.Fatal("signal fixture did not start in its own process group")
		}
		work, stop := signal.NotifyContext(t.Context(), os.Interrupt)
		defer stop()
		updateCancellationPrivateReadiness(work, t, func() {
			updateHoldCheck(t, unix.Kill(-group, unix.SIGINT))
			select {
			case <-work.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("controller did not receive its own process-group signal")
			}
		})
		return
	}
	if os.Geteuid() == 0 {
		t.Skip("a private update store requires a nonroot owner")
	}
	t.Run("timeout_then_abort", func(t *testing.T) {
		updateCancellationPrivateReadiness(t.Context(), t, nil)
	})
	t.Run("interrupt_group_then_abort", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/proc/self/exe", "-test.run=^TestUpdateCancellationPrivatePostgres$")
		cmd.Env = []string{controller + "=1", "TMPDIR=" + t.TempDir(), "WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("private start controller failed: %v\n%s", err, out)
		}
	})
}

func updateCancellationPrivateReadiness(work context.Context, t *testing.T, interrupt func()) {
	t.Helper()
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	intent := updatePermitFixtureIntent()
	intent.Scope, intent.Role, intent.Number, intent.Program, intent.Endpoint = f.scope, updatePGPermitRole(false), 1, "candidate", "private-endpoint"
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	intent.Boot = boot
	process := updateProcessFixture{f.store, intent}
	updateHoldCheck(t, os.Mkdir(f.store.cell.path(intent.Endpoint), 0o700))
	process.intent.ProgramDigest = copyUpdateProcessTestImage(t, process.program())
	operation, stop := context.WithCancel(context.WithoutCancel(work))
	defer stop()
	work = WithUpdateOperation(work, operation)
	p, err := launchUpdateProcess(work, f.store, process.intent, process.args(), process.environment(), nil, nil)
	stopUpdateProcess(t, p)
	updateHoldCheck(t, err)
	if waitUpdateProcessEffect(t, process.marker()).PID != p.PID {
		t.Fatal("private readiness fixture ran under a different process identity")
	}
	groupInterrupted := interrupt != nil
	if groupInterrupted {
		host := f.store.cold.hostSession
		f.store.cold.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
			if interrupt != nil {
				interrupt()
				interrupt = nil
			}
			return host.RevalidateHostSession(ctx, root)
		})
	}
	readyCtx, endWait := context.WithTimeout(work, 150*time.Millisecond)
	ready, err := f.store.waitUpdatePG(readyCtx, p, filepath.Join(f.copyDir, "pg"), nil, nil, nil, "12345", false)
	endWait()
	if ready != (updatePGIncarnation{}) || err != errUpdatePGReady || interrupt != nil {
		t.Fatalf("unready private server returned %v", err)
	}
	seen := process.read(t, updatePermitPermitted)
	birth, alive, err := processIdentity(p.PID)
	if err != nil || !alive || birth != seen.Binding.Identity || p.PID != seen.Binding.PID {
		t.Fatal("private server did not survive until its identity-bound departure")
	}
	if groupInterrupted {
		group, err := unix.Getpgid(p.PID)
		if err != nil || group == unix.Getpgrp() {
			t.Fatal("private server shared the interrupted command's process group")
		}
	}
	updateHoldCheck(t, f.store.recordUpdateAbort(operation, f.key, f.decision, f.read))
	updateHoldCheck(t, f.store.withUpdateOperation(operation, f.key, func(parent *os.File, prep updatePreparation) error {
		abort, _, _, err := f.store.readUpdateDisposalRecords(operation, parent, prep)
		if err == nil && abort != f.decision {
			t.Fatal("same holder did not reread the exact abort decision")
		}
		return err
	}))
	if state := f.store.observeUpdateExitAttempt(operation, seen, boot, updateExitAbort, unix.PidfdSendSignal, f.store.cell.cfg.Timeout, nil, updateExitFast); state != updateExitDeparted {
		t.Fatal("same holder could not prove departure after recording the abort")
	}
}

func TestUpdateCancellationEntryChecks(t *testing.T) {
	for _, row := range []struct {
		name string
		file string
		code string
	}{
		{"permission", "update_process_linux.go", `step("rechecked")
	if launchCtx.Err() != nil {
		return p, errUpdateProcessUnverified
	}
	grant.Permission, err = s.writeUpdatePermit(launchCtx,`},
		{"dial", "update_postgres_linux.go", `dialer := net.Dialer{}
	if err := ctx.Err(); err != nil {
		return nil, id, err
	}
	conn, err := dialer.DialContext(ctx,`},
		{"handoff", "update_postgres_linux.go", `config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		if used.Swap(true) || ctx.Err() != nil {
			return nil, errUpdatePGLogin
		}
		return conn, nil
	}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw, err := os.ReadFile(row.file)
			updateHoldCheck(t, err)
			source := strings.ReplaceAll(string(raw), "\r\n", "\n")
			if !strings.Contains(source, row.code) {
				t.Fatal("expired context can reach the effect entry")
			}
		})
	}
}

func TestUpdateRecordCancellationProgressEvents(t *testing.T) {
	cuts := []string{"before", "settlement", "proof", "event", "line"}
	for number := 1; number <= updateTxnEventLimit; number++ {
		for _, cut := range cuts {
			t.Run(fmt.Sprintf("%02d/%s", number, cut), func(t *testing.T) {
				f := newUpdateProgressFixture(t)
				if number >= 6 {
					f.bindStopped(t)
				}
				if number >= 2 {
					updateHoldCheck(t, os.WriteFile(f.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(f.preparation.Fence), 0o600))
				}
				prefix := f.open
				for _, event := range f.events[:number-1] {
					line := progressTestLine(event)
					f.seed(t, event, line, true)
					prefix += line
				}
				repairSeed(t, f.cell, prefix)
				event := f.events[number-1]
				line := progressTestLine(event)
				envelope := progressTestProof(event)
				var ack updateFenceAcknowledgment
				if number == 6 {
					ack = f.ack()
					envelope.Body = updateEvidenceTestJSON(t, ack)
				}
				wantProof := updateEvidenceTestJSON(t, envelope)
				wantEvent := event
				wantEvent.proof = updateProgressDigest(wantProof)
				wantImage := updateEvidenceTestJSON(t, newUpdateProgressRecord(wantEvent, line))
				work, operation, _, cancel, _ := updateCancellationContexts(t)
				var effects []string
				save := syncFile
				t.Cleanup(func() { syncFile = save })
				journal := f.cell.path(repairLog)
				syncFile = func(file *os.File) error {
					if err := save(file); err != nil {
						return err
					}
					var phase string
					switch {
					case file.Name() == journal:
						switch updateLogContents(t, journal) {
						case prefix:
							phase = "settlement"
						case prefix + line:
							phase = "line"
						default:
							t.Fatal("unexpected journal bytes at sync")
						}
					case filepath.Dir(file.Name()) == f.dir:
						phase = "proof"
						if len(effects) == 2 {
							phase = "event"
						}
					default:
						t.Fatal("unexpected file sync during progress append")
					}
					effects = append(effects, phase)
					if phase == cut {
						cancel()
					}
					return nil
				}
				kind, body := progressTestBody(event.link.revision)
				if cut == "before" {
					cancel()
				}
				err := f.appendUpdateProgress(work, event, line, kind, body, ack)
				syncFile = save
				if cut == "before" {
					if err == nil || len(effects) != 0 || updateLogContents(t, journal) != prefix {
						t.Fatal("cancelled append changed the preceding prefix")
					}
					stageClaimTestAbsent(t, f.path("proof", number))
					stageClaimTestAbsent(t, f.path("event", number))
					updateHoldCheck(t, f.appendUpdateProgress(operation, event, line, kind, body, ack))
				} else {
					updateHoldCheck(t, err)
					if work.Err() == nil || !slices.Equal(effects, cuts[1:]) {
						t.Fatal("admitted append did not finish the ordered effects")
					}
				}
				log, err := f.cell.readUpdateLog(operation)
				updateHoldCheck(t, err)
				seen, _, err := f.cell.settleUpdateProgress(operation, f.hold, log, event.subject, &f.updateStore)
				updateHoldCheck(t, err)
				if seen.progress.head != event.link || seen.progress.entries[number-1] != wantEvent ||
					seen.progress.tail != updateTxnCleanTail || updateLogContents(t, journal) != prefix+line {
					t.Fatal("same hold could not settle and reread the exact admitted prefix")
				}
				for path, want := range map[string][]byte{f.path("proof", number): wantProof, f.path("event", number): wantImage} {
					got, err := os.ReadFile(path)
					updateHoldCheck(t, err)
					if !bytes.Equal(got, want) {
						t.Fatal("progress image changed after admission")
					}
				}
			})
		}
	}
}

func TestUpdateRecordCancellationCounterFloorAndSpend(t *testing.T) {
	for _, cut := range []string{"before", "floor_directory", "floor_file", "floor_parent", "spend_file", "spend_parent"} {
		t.Run(cut, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			fileSync, directorySync := syncFile, syncUpdateStoreDirectory
			t.Cleanup(func() { syncFile, syncUpdateStoreDirectory = fileSync, directorySync })
			files, dirs := 0, 0
			syncFile = func(f *os.File) error {
				files++
				if files == 1 && cut == "floor_file" || files == 2 && cut == "spend_file" {
					cancel()
				}
				return fileSync(f)
			}
			syncUpdateStoreDirectory = func(path string) error {
				dirs++
				if dirs == 1 && cut == "floor_parent" || dirs == 2 && cut == "spend_parent" {
					cancel()
				}
				return directorySync(path)
			}
			if cut == "floor_directory" {
				held := s.installation
				s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
					if _, err := os.Stat(s.cell.path("journal", "updates")); err == nil {
						cancel()
					}
					return held.RevalidateInstallation(ctx, root)
				})
			}
			if cut == "before" {
				cancel()
			}
			generation, err := s.spendUpdateGeneration(work, 0)
			syncFile, syncUpdateStoreDirectory = fileSync, directorySync
			switch cut {
			case "before":
				if generation != 0 || err == nil || files != 0 || dirs != 0 {
					t.Fatal("expired counter admission reached a filesystem effect")
				}
				stageClaimTestAbsent(t, s.cell.path("journal", "updates"))
			case "floor_directory", "floor_file", "floor_parent":
				if generation != 0 || err == nil || files != 1 || dirs != 1 || s.issued != 0 || s.operation != "" {
					t.Fatal("expired work did not settle just the virgin floor")
				}
				assertUpdateStoreGeneration(t, s, 1)
			default:
				if generation != 2 || err != nil || files != 2 || dirs != 2 || s.issued != 2 || s.operation == "" {
					t.Fatal("admitted spend did not survive work cancellation")
				}
				assertUpdateStoreGeneration(t, s, 2)
			}
			want := 2
			if generation == 2 {
				want = 3
			}
			next, err := s.spendUpdateGeneration(operation, 0)
			if err != nil || next != want {
				t.Fatal("same hold could not establish the durable next generation")
			}
			assertUpdateStoreGeneration(t, s, want)
		})
	}
}

func TestUpdateRecordCancellationPreparation(t *testing.T) {
	type effect struct{ name, site string }
	order := []effect{{"", "mkdir"}, {"", "parent-sync"}}
	for _, name := range updatePreparationNames {
		for _, site := range []string{"record-create", "record-write", "record-sync", "record-rename", "directory-sync"} {
			order = append(order, effect{name, site})
		}
	}
	cuts := append([]effect{{"", "before"}}, order...)
	for _, cut := range cuts {
		t.Run(cut.name+"/"+cut.site, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			p := updateStorePreparationFixture(t, &s)
			expected, err := s.updatePreparationRecords(p.updatePreparation, p.plan, p.journal)
			updateHoldCheck(t, err)
			dir := s.cell.path("journal", "updates", p.OperationID)
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			var effects []effect
			save := afterUpdatePreparationEffect
			t.Cleanup(func() { afterUpdatePreparationEffect = save })
			afterUpdatePreparationEffect = func(name, site string) error {
				e := effect{name, site}
				effects = append(effects, e)
				if cut == e {
					cancel()
				}
				return nil
			}
			if cut.site == "before" {
				cancel()
			}
			err = s.publishUpdatePreparation(work, p)
			afterUpdatePreparationEffect = save
			if cut.site == "before" {
				if err == nil || len(effects) != 0 {
					t.Fatal("expired preparation admission reached an effect")
				}
				stageClaimTestAbsent(t, dir)
				updateHoldCheck(t, s.publishUpdatePreparation(operation, p))
			} else if err != nil || work.Err() == nil || !slices.Equal(effects, order) {
				t.Fatal("admitted preparation did not settle the ordered image")
			}
			view, got, err := s.observeUpdatePreparation(operation, dir, expected)
			if err != nil || view != updateTxnPresent || got.OperationID != p.OperationID || got.Initial != p.Initial {
				t.Fatal("same hold could not reread the exact preparation")
			}
			for i, name := range updatePreparationNames {
				got, err := os.ReadFile(filepath.Join(dir, name))
				if err != nil || !bytes.Equal(got, expected[i]) {
					t.Fatal("preparation reread changed the canonical bytes")
				}
			}
		})
	}
}

func TestUpdateRecordCancellationSQL(t *testing.T) {
	order := []string{"record-create", "record-write", "record-sync", "record-rename", "directory-sync"}
	for _, final := range []bool{false, true} {
		phase := "target"
		if final {
			phase = "final"
		}
		for _, cut := range append([]string{"before"}, order...) {
			t.Run(phase+"/"+cut, func(t *testing.T) {
				s, _, key, evidence := updateSQLStoreFixture(t)
				if final {
					updateHoldCheck(t, s.publishUpdateSQL(t.Context(), key, evidence, func() bool { return true }))
					evidence = updateSQLStoreFinal(t, evidence)
				}
				work, operation, _, cancel, _ := updateCancellationContexts(t)
				var effects []string
				save := afterUpdateSQLEffect
				t.Cleanup(func() { afterUpdateSQLEffect = save })
				afterUpdateSQLEffect = func(site string) error {
					effects = append(effects, site)
					if site == cut {
						cancel()
					}
					return nil
				}
				// Cancel from the last independent liveness observation before
				// admission or while publishing, with SQL identity still live.
				live := func() bool {
					if cut == "before" {
						cancel()
					}
					return true
				}
				err := s.publishUpdateSQL(work, key, evidence, live)
				afterUpdateSQLEffect = save
				if cut == "before" {
					if err == nil || work.Err() == nil || len(effects) != 0 {
						t.Fatal("expired SQL admission reached an effect")
					}
					if _, err := s.readUpdateSQL(operation, key, evidence.Start, final); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("expired SQL admission left a final or unproved image")
					}
					updateHoldCheck(t, s.publishUpdateSQL(operation, key, evidence, live))
				} else if err != nil || work.Err() == nil || !slices.Equal(effects, order) {
					t.Fatal("admitted SQL publication did not complete its ordered effects")
				}
				got, err := s.readUpdateSQL(operation, key, evidence.Start, final)
				if err != nil || got != evidence {
					t.Fatal("same hold could not settle and reread the exact SQL record")
				}
			})
		}
	}
}

func TestUpdateRecordCancellationLogAndFence(t *testing.T) {
	for _, cut := range []string{"before", "journal-file", "journal-directory", "fence-directory"} {
		t.Run(cut, func(t *testing.T) {
			s, prep := updateMaintenanceStoreFixture(t)
			log := updateLogObserve(t, s.cell)
			journal := s.cell.path(repairLog)
			fence := s.cell.path("journal", "maintenance.json")
			before := updateLogContents(t, journal)
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			if cut == "fence-directory" {
				updateHoldCheck(t, os.WriteFile(fence, updateMaintenanceBytes(prep.Fence), 0o600))
			}
			savedFile, savedDirectory := syncFile, syncUpdateJournalDirectory
			t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = savedFile, savedDirectory })
			fileCalls, dirCalls := 0, 0
			syncFile = func(file *os.File) error {
				if file.Name() == journal {
					fileCalls++
					if cut == "journal-file" {
						cancel()
					}
				}
				return savedFile(file)
			}
			syncUpdateJournalDirectory = func(path string) error {
				dirCalls++
				if cut == "journal-directory" && dirCalls == 1 || cut == "fence-directory" && dirCalls == 2 {
					cancel()
				}
				return savedDirectory(path)
			}
			if cut == "before" {
				cancel()
			}
			err := s.publishUpdateMaintenance(work, prep, log)
			syncFile, syncUpdateJournalDirectory = savedFile, savedDirectory
			if cut == "before" {
				if err == nil || fileCalls != 0 || dirCalls != 0 {
					t.Fatal("expired maintenance publication attempted settlement")
				}
				stageClaimTestAbsent(t, fence)
				updateHoldCheck(t, s.publishUpdateMaintenance(operation, prep, log))
			} else {
				updateHoldCheck(t, err)
				if work.Err() == nil || fileCalls != 1 || dirCalls == 0 {
					t.Fatal("admitted fence did not finish its intended settlement")
				}
			}
			updateHoldCheck(t, s.settleUpdateStoreRecord(operation, fence, updateMaintenanceBytes(prep.Fence)))
			if updateLogContents(t, journal) != before {
				t.Fatal("maintenance settlement changed the existing journal bytes")
			}
		})
	}
}

func TestUpdateRecordCancellationLogCloseReread(t *testing.T) {
	s := newUpdateStoreFixture(t)
	open := journalUpdateTestOpen(journalUpdateTestID)
	repairSeed(t, s.cell, open)
	log := updateLogObserve(t, s.cell)
	closure := updateLogClosure{hold: s.hold, settled: updateSettled{journalUpdateTestID}, line: journalUpdateTestStep("operation", "done")}
	work, operation, _, cancel, _ := updateCancellationContexts(t)
	saved := syncFile
	t.Cleanup(func() { syncFile = saved })
	syncFile = func(file *os.File) error {
		if file.Name() == s.cell.path(repairLog) {
			if updateLogContents(t, file.Name()) != open+closure.line {
				t.Fatal("journal sync preceded the exact closure append")
			}
			cancel()
		}
		return saved(file)
	}
	closed, err := s.cell.closeUpdateLog(work, s.hold, log, closure, nil)
	updateHoldCheck(t, err)
	syncFile = saved
	if work.Err() == nil || !closed.updateComplete || closed.closureLine != closure.line {
		t.Fatal("admitted append did not return its settled closure")
	}
	if _, err := s.cell.closeUpdateLog(operation, s.hold, closed, closure, nil); err == nil {
		t.Fatal("second closure was not refused")
	}
	_, reread, err := s.cell.settleUpdateProgress(operation, s.hold, closed, updateTxnSubject{}, &s)
	updateHoldCheck(t, err)
	if !reread.updateComplete || updateLogContents(t, s.cell.path(repairLog)) != open+closure.line {
		t.Fatal("repeated closure refusal disabled settlement of the exact existing end")
	}
}

func TestUpdateRecordCancellationTerminalAction(t *testing.T) {
	for _, cut := range []string{"before", "journal", "record"} {
		t.Run(cut, func(t *testing.T) {
			f := newUpdateTerminalFixture(t, updateTerminalAborted, 2)
			f.step(t, updateTerminalFenceReplayed)
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			saveLog, saveRecord := syncFile, syncUpdateStoreDirectory
			t.Cleanup(func() { syncFile, syncUpdateStoreDirectory = saveLog, saveRecord })
			fileCalls, dirCalls := 0, 0
			syncFile = func(file *os.File) error {
				if file.Name() == f.cell.path(repairLog) {
					fileCalls++
					if cut == "journal" {
						cancel()
					}
				}
				return saveLog(file)
			}
			syncUpdateStoreDirectory = func(path string) error {
				dirCalls++
				if cut == "record" {
					cancel()
				}
				return saveRecord(path)
			}
			if cut == "before" {
				cancel()
			}
			step, err := f.advanceUpdateTerminal(work, f.preparation, f.events[0].subject,
				updateSettled{operationID: f.preparation.OperationID}, f.direction, &f.removal)
			syncFile, syncUpdateStoreDirectory = saveLog, saveRecord
			if cut == "before" {
				if step != 0 || err == nil || fileCalls != 0 || dirCalls != 0 {
					t.Fatal("expired terminal action reached an effect")
				}
				stageClaimTestAbsent(t, f.path)
				f.step(t, updateTerminalWritten)
			} else if err != nil || step != updateTerminalWritten || work.Err() == nil || fileCalls != 1 || dirCalls != 1 {
				t.Fatal("admitted terminal action did not finish one record")
			}
			f.assertFence(t, true)
			got, _ := f.terminal(t)
			if got.Operation != f.preparation.OperationID || got.Direction != f.direction || got.Events != 2 {
				t.Fatal("admitted terminal action wrote the wrong terminal image")
			}
			if !f.checkUpdateStore(operation) {
				t.Fatal("same hold did not survive settlement of the terminal record")
			}
		})
	}
}

func TestUpdateRecordCancellationStageCallbacks(t *testing.T) {
	for _, row := range []string{"claim", "claim_opener", "ticket", "ticket_opener", "advance", "consume"} {
		t.Run(row, func(t *testing.T) {
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			var s updateStore
			var claim update.StageClaim
			var ticket update.StageTicket
			if row == "claim" || row == "claim_opener" {
				s = stageClaimTestNew(t)
				claim = stageClaimTestPrepare(t, &s, update.StageBuilder)
			} else {
				s, claim, ticket = stageClaimTestFixture(t, update.StageBuilder)
			}
			if row == "advance" {
				updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, stageClaimTestWhole(ticket), false))
			}
			if row == "claim_opener" || row == "ticket_opener" {
				// The stage census checks the installation before and after
				// reading. A new claim has one additional check before it.
				// Cancel at the opener settlement's first hold check.
				at, calls := 3, 0
				if row == "claim_opener" {
					at++
				}
				held := s.installation
				s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
					calls++
					if calls == at {
						cancel()
					}
					return held.RevalidateInstallation(ctx, root)
				})
			}
			saveFile, saveDir := syncFile, syncUpdateJournalDirectory
			t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = saveFile, saveDir })
			syncFile = func(file *os.File) error {
				if (row == "claim" || row == "ticket") && file.Name() == s.cell.path(repairLog) {
					cancel()
				}
				return saveFile(file)
			}
			syncUpdateJournalDirectory = func(path string) error {
				if row == "advance" && path == filepath.Dir(stageClaimTestTicketFile(s, ticket, "ticket")) ||
					row == "consume" && path == filepath.Dir(stageClaimTestFile(s, claim)) {
					cancel()
				}
				return saveDir(path)
			}
			switch row {
			case "claim", "claim_opener":
				updateHoldCheck(t, s.writeUpdateStageClaim(work, claim))
			case "ticket", "ticket_opener":
				updateHoldCheck(t, s.writeUpdateStageTicket(work, ticket, stageClaimTestWhole(ticket), false))
			case "advance":
				updateHoldCheck(t, s.advanceUpdateStageTicket(work, ticket.ID, stageClaimTestAbsence(claim.Object(), ticket.ID), false))
				stageClaimTestAbsent(t, stageClaimTestFile(s, claim))
			case "consume":
				updateHoldCheck(t, s.consumeUpdateStageClaim(work, claim, stageClaimTestAbsence(claim.Object(), ""), false))
				stageClaimTestAbsent(t, stageClaimTestFile(s, claim))
			}
			syncFile, syncUpdateJournalDirectory = saveFile, saveDir
			if work.Err() == nil {
				t.Fatal("fixture did not cancel during the staging effect")
			}
			m, err := s.settleUpdateStageTicket(operation, claim.Object())
			updateHoldCheck(t, err)
			switch row {
			case "claim", "claim_opener":
				if !slices.Equal(m.Claims, []update.StageClaim{claim}) || m.Ticket != nil {
					t.Fatal("issued claim did not settle exact bytes")
				}
			case "ticket", "ticket_opener", "advance":
				if m.Ticket == nil || m.Ticket.ID != ticket.ID || !m.TicketDurable {
					t.Fatal("ticket did not settle with the same hold")
				}
			case "consume":
				if len(m.Claims) != 0 || m.Ticket != nil {
					t.Fatal("settled unlink left a live claim or ticket")
				}
			}
		})
	}
}

func TestUpdateRecordCancellationStageSettlement(t *testing.T) {
	for _, row := range []string{"existing-ticket", "no-ticket-retry"} {
		t.Run(row, func(t *testing.T) {
			var s updateStore
			var claim update.StageClaim
			var record string
			id := "deletion"
			at := 4 // Two census checks and the no-ticket admission check precede this sync's check.
			if row == "existing-ticket" {
				var ticket update.StageTicket
				s, claim, ticket = stageClaimTestFixture(t, update.StageBuilder)
				updateHoldCheck(t, s.writeUpdateStageTicket(t.Context(), ticket, stageClaimTestWhole(ticket), false))
				id, at = ticket.ID, 3 // The existing ticket has only the two census checks before admission.
				record = stageClaimTestTicketFile(s, ticket, "ticket")
			} else {
				s = stageClaimTestNew(t)
				claim = stageClaimTestPrepare(t, &s, update.StageBuilder)
				record = s.cell.path("journal", "updates", "tickets")
				updateHoldCheck(t, os.Mkdir(record, 0o700))
			}
			before, err := os.Lstat(record)
			updateHoldCheck(t, err)
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			calls, syncs := 0, 0
			held := s.installation
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				calls++
				if calls == at {
					cancel()
				}
				return held.RevalidateInstallation(ctx, root)
			})
			save := syncUpdateJournalDirectory
			t.Cleanup(func() { syncUpdateJournalDirectory = save })
			syncUpdateJournalDirectory = func(path string) error {
				if path != s.cell.path("journal", "updates", "tickets") {
					t.Fatal("ticket settlement reached another directory")
				}
				syncs++
				return save(path)
			}
			if row == "existing-ticket" {
				m, err := s.settleUpdateStageTicket(work, claim.Object())
				if err != nil || !m.TicketDurable || m.Ticket == nil || m.Ticket.ID != id {
					t.Fatal("admitted existing ticket did not settle its exact durable image")
				}
			} else if err := s.advanceUpdateStageTicket(work, id, stageClaimTestAbsence(claim.Object(), id), false); err != nil {
				t.Fatal("admitted no-ticket retry did not settle its directory")
			}
			after, err := os.Lstat(record)
			updateHoldCheck(t, err)
			if work.Err() == nil || syncs != 1 || !os.SameFile(before, after) || !s.checkUpdateStore(operation) {
				t.Fatal("ticket settlement did not retain the named image and original hold after one sync")
			}
		})
	}
}

func TestUpdateRecordCancellationReapOneRemoval(t *testing.T) {
	for _, cut := range []string{"pending", "member", "directory"} {
		t.Run(cut, func(t *testing.T) {
			s := newUpdateStoreFixture(t)
			seedUpdateReapIdleJournal(t, s)
			_, dir, _ := updateReapPublishedFixture(t, &s)
			parent := filepath.Dir(dir)
			path, syncPath := dir, parent
			switch cut {
			case "pending":
				path = filepath.Join(parent, ".pending-1234")
				updateHoldCheck(t, os.WriteFile(path, []byte("{"), 0o600))
			case "member":
				path, syncPath = filepath.Join(dir, updatePreparationName), dir
			case "directory":
				for _, name := range updatePreparationNames {
					updateHoldCheck(t, os.Remove(filepath.Join(dir, name)))
				}
			}
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			restore := preserveUpdateReapHooks(t)
			removals, syncs := 0, 0
			removeUpdateReap = func(got string) error {
				if got != path {
					t.Fatal("reap attempted another removal after cancellation")
				}
				updateHoldCheck(t, os.Remove(got))
				removals++
				cancel()
				return nil
			}
			syncUpdateReap = func(got string) error {
				if removals != 0 {
					if got != syncPath {
						t.Fatal("admitted removal synced a different parent")
					}
					syncs++
				}
				return syncDirectory(got)
			}
			_ = s.reapUpdatePreparations(work)
			restore()
			if removals != 1 || syncs != 1 || work.Err() == nil {
				t.Fatal("reap did not settle exactly the admitted unlink")
			}
			stageClaimTestAbsent(t, path)
			updateHoldCheck(t, s.reapUpdatePreparations(operation))
			stageClaimTestAbsent(t, dir)
		})
	}
}

func TestUpdateRecordCancellationStandaloneSettlements(t *testing.T) {
	for _, section := range []string{"store-settle", "store-ensure", "preparation", "progress", "closed-progress", "torn-journal"} {
		t.Run(section, func(t *testing.T) {
			f := newUpdateProgressFixture(t)
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			saveFile, saveDir := syncFile, syncUpdateJournalDirectory
			t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = saveFile, saveDir })
			if section == "store-settle" || section == "store-ensure" || section == "preparation" {
				syncUpdateJournalDirectory = func(directory string) error {
					if directory == f.dir {
						cancel()
					}
					return saveDir(directory)
				}
				p := filepath.Join(f.dir, updatePreparationName)
				raw, err := os.ReadFile(p)
				updateHoldCheck(t, err)
				switch section {
				case "store-settle":
					updateHoldCheck(t, f.settleUpdateStoreRecord(work, p, raw))
				case "store-ensure":
					updateHoldCheck(t, f.ensureUpdateStoreRecord(work, p, raw))
				case "preparation":
					var expected [3][]byte
					for i, name := range updatePreparationNames {
						expected[i], err = os.ReadFile(filepath.Join(f.dir, name))
						updateHoldCheck(t, err)
					}
					view, got, err := f.observeUpdatePreparation(work, f.dir, expected)
					if view != updateTxnPresent || got.OperationID != f.preparation.OperationID || err != nil {
						t.Fatal("admitted preparation sync did not establish the exact existing image")
					}
				}
			} else {
				event := f.events[0]
				line := progressTestLine(event)
				var suffix updateLogSuffix
				subject := event.subject
				want := f.open
				switch section {
				case "progress":
					f.seed(t, event, line, true)
					want += line
					repairSeed(t, f.cell, want)
				case "closed-progress":
					subject = updateTxnSubject{}
					want += journalUpdateTestStep("operation", "done")
					repairSeed(t, f.cell, want)
				case "torn-journal":
					suffix = updateLogSuffix{operationID: f.preparation.OperationID, line: line}
					repairSeed(t, f.cell, want+strings.TrimSuffix(line, "\n"))
				}
				log := updateLogObserve(t, f.cell)
				syncFile = func(file *os.File) error {
					if file.Name() == f.cell.path(repairLog) {
						if updateLogContents(t, file.Name()) != want {
							t.Fatal("settlement reached file sync without its exact prefix")
						}
						cancel()
					}
					return saveFile(file)
				}
				var after updateLog
				var err error
				if section == "torn-journal" {
					after, err = f.cell.settleUpdateLog(work, f.hold, log, suffix, &f.updateStore)
				} else {
					var seen updateProgressObservation
					seen, after, err = f.cell.settleUpdateProgress(work, f.hold, log, subject, &f.updateStore)
					if section == "progress" && (seen.progress.tail != updateTxnCleanTail || seen.progress.head != event.link) {
						t.Fatal("settlement did not return the exact clean progress prefix")
					}
				}
				if err != nil || after.tornTail || after.updateComplete != (section == "closed-progress") ||
					updateLogContents(t, f.cell.path(repairLog)) != want {
					t.Fatal("admitted journal settlement did not finish its sync and reread")
				}
			}
			if work.Err() == nil || !f.checkUpdateStore(operation) {
				t.Fatal("work cut failed to leave a usable original holder")
			}
		})
	}
}

func TestUpdateRecordCancellationPermitIntent(t *testing.T) {
	for _, cut := range []string{"before", "permits-directory", "attempt-directory", "intent-file"} {
		t.Run(cut, func(t *testing.T) {
			s := bindStoppedUpdateStore(t, newUpdateStoreFixture(t))
			prep := updateStorePreparationFixture(t, &s)
			updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), prep))
			intent := updatePermitIntent{
				Scope: updatePermitScope{s.scope.InstallationID, prep.OperationID, prep.Initial.Counter, prep.Data},
				Role:  updatePGPermitRole(false), Number: 1, Program: "private/postgres", ProgramDigest: strings.Repeat("a", 64),
				Endpoint: "private/socket", Boot: prep.Barrier.BootID, Namespace: "pid:[4026531836]", Attempt: "attempt_aaaaaaaaaaaaaaaa",
				ParentPID: 46, ParentIdentity: prep.Barrier.BootID + ":10",
			}
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			saveFile, saveDir := syncFile, syncUpdateJournalDirectory
			t.Cleanup(func() { syncFile, syncUpdateJournalDirectory = saveFile, saveDir })
			dir := updatePermitDir(s.cell.cfg.Root, prep.OperationID)
			fileCalls, dirCalls := 0, 0
			syncFile = func(file *os.File) error {
				fileCalls++
				if cut == "intent-file" {
					cancel()
				}
				return saveFile(file)
			}
			syncUpdateJournalDirectory = func(path string) error {
				dirCalls++
				if cut == "permits-directory" && path == filepath.Dir(dir) || cut == "attempt-directory" && path == dir {
					cancel()
				}
				return saveDir(path)
			}
			if cut == "before" {
				cancel()
			}
			err := s.beginUpdatePermit(work, intent)
			syncFile, syncUpdateJournalDirectory = saveFile, saveDir
			if cut == "before" {
				if err == nil || fileCalls != 0 || dirCalls != 0 {
					t.Fatal("expired intent reached a file or directory effect")
				}
				stageClaimTestAbsent(t, dir)
				updateHoldCheck(t, s.beginUpdatePermit(operation, intent))
			} else if err != nil || work.Err() == nil || fileCalls != 1 || dirCalls != 2 {
				t.Fatal("admitted intent did not finish both directories and the one intent image")
			}
			seen := readUpdatePermit(operation, s.cell.cfg.Root, intent.Scope, intent.Attempt)
			if seen.State != updatePermitIntentOnly || seen.Intent != intent || !s.checkUpdateStore(operation) {
				t.Fatal("same hold did not read the exact unbound intent")
			}
		})
	}
}

func TestUpdateCancellationNativeStarts(t *testing.T) {
	const controller = "WITSELF_UPDATE_NATIVE_CANCEL_CONTROLLER"
	bin := updateColdNativeBin(t, os.Getenv("WITSELF_LOCALCELL_PGBIN"), "initdb", "postgres", "pg_controldata")
	if os.Getenv(controller) == "1" {
		group, err := unix.Getpgid(0)
		updateHoldCheck(t, err)
		if group != os.Getpid() {
			t.Fatal("native signal controller lacks its own process group")
		}
		f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap})
		f.prove(updateExitAbort)
		first, start := copyUpdateCancellationNativeFirst(t, f)
		work, stop := signal.NotifyContext(f.ctx, os.Interrupt)
		defer stop()
		operation, end := context.WithCancel(context.WithoutCancel(work))
		defer end()
		var signalErr error
		p, ready, started, err := updateCancellationNativeStart(WithUpdateOperation(work, operation), t, first.store, start, nil, func() {
			signalErr = unix.Kill(-group, unix.SIGINT)
			if signalErr == nil {
				select {
				case <-work.Done():
				case <-time.After(3 * time.Second):
					signalErr = errors.New("controller did not receive the group signal")
				}
			}
		})
		stopUpdateProcess(t, p)
		updateHoldCheck(t, signalErr)
		if ready != (updatePGIncarnation{}) || !started || err != errUpdatePGReady || work.Err() == nil {
			t.Fatalf("native readiness after the group signal returned %v", err)
		}
		pgid, err := unix.Getpgid(p.PID)
		if err != nil || pgid == group {
			t.Fatal("the private PostgreSQL did not survive in its own process group")
		}
		finishUpdateCancellationNativeFirst(operation, t, first, start, p)
		return
	}

	t.Run("interrupt_native_group", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/proc/self/exe", "-test.run=^TestUpdateCancellationNativeStarts$", "-test.v")
		cmd.Env = []string{controller + "=1", "WITSELF_LOCALCELL_PGBIN=" + bin,
			"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("native readiness controller failed: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "--- SKIP: TestUpdateCancellationNativeStarts") {
			t.Skip("native controller could not acquire the fixture prerequisites")
		}
	})

	t.Run("scaled_readiness", func(t *testing.T) {
		f := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap})
		f.prove(updateExitAbort)
		gone := f.prove(updateExitCommit)
		first, start := copyUpdateCancellationNativeFirst(t, f)
		const (
			firstLimit     = 4 * time.Second
			readinessDelay = firstLimit * 3 / 2
		)
		first.store.cell.cfg.Timeout = firstLimit
		work, operation, _, _, _ := updateCancellationContexts(t)
		delay := func() { time.Sleep(readinessDelay) }
		p, ready, started, err := updateCancellationNativeStart(work, t, first.store, start, nil, delay)
		stopUpdateProcess(t, p)
		if ready != (updatePGIncarnation{}) || !started || err != errUpdatePGReady || work.Err() != nil {
			t.Fatalf("first native start after the scaled delay returned %v", err)
		}
		finishUpdateCancellationNativeFirst(operation, t, first, start, p)

		start = f.start
		start.intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
		f.store.cell.cfg.Timeout = firstLimit
		p, ready, started, err = updateCancellationNativeStart(WithUpdateOperation(f.ctx, f.ctx), t, f.store, start, gone, delay)
		f.register(p)
		updateHoldCheck(t, err)
		if !started || ready.PID != p.PID || ready.Birth != p.Identity {
			t.Fatal("recovery did not authenticate the private PostgreSQL after the scaled delay")
		}
		f.prove(updateExitAbort)
	})
}

func copyUpdateCancellationNativeFirst(t *testing.T, f updatePGNativeFixture) (disposalFixture, updatePGStart) {
	t.Helper()
	clone := newDisposalFixture(t, nil)
	data := filepath.Join(clone.copyDir, "pg")
	updateHoldCheck(t, os.MkdirAll(data, 0o700))
	updateHoldCheck(t, os.CopyFS(data, os.DirFS(f.copyDir)))
	updateHoldCheck(t, filepath.WalkDir(data, func(name string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		mode := os.FileMode(0o600)
		if entry.IsDir() {
			mode = 0o700
		}
		return os.Chmod(name, mode)
	}))
	start := f.start
	start.intent.Scope = clone.scope
	image, err := os.ReadFile(f.store.cell.path(start.intent.Program))
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(clone.store.cell.path(start.intent.Program), image, 0o700))
	control, err := os.ReadFile(f.store.cell.path(filepath.Dir(start.intent.Program), "pg_controldata"))
	updateHoldCheck(t, err)
	writeUpdateTargetControl(t, &clone.store, start.intent.Program, control)
	clone.store.cell.cfg.Binaries.PostgresDir = f.store.cell.cfg.Binaries.PostgresDir
	return clone, start
}

func updateCancellationNativeStart(ctx context.Context, t *testing.T, store updateStore, start updatePGStart, gone *updateAllGone,
	duringReadiness func()) (updateLaunchedProcess, updatePGIncarnation, bool, error) {
	t.Helper()
	host := store.cold.hostSession
	defer func() { store.cold.hostSession = host }()
	image, err := os.Stat(store.cell.path(start.intent.Program))
	updateHoldCheck(t, err)
	afterExec := 0
	store.cold.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
		if err := host.RevalidateHostSession(ctx, root); err != nil {
			return err
		}
		seen := readUpdatePermit(ctx, root, start.intent.Scope, start.intent.Attempt)
		if seen.State != updatePermitPermitted {
			return nil
		}
		running, err := os.Stat(filepath.Join("/proc", strconv.Itoa(seen.Binding.PID), "exe"))
		if err == nil && os.SameFile(image, running) {
			afterExec++
			// The launcher revalidates once after exec. Its next check is
			// the first poll for readiness in waitUpdatePG.
			if afterExec == 2 {
				duringReadiness()
			}
		}
		return nil
	})
	launch := store.startUpdatePostgres
	if gone != nil {
		launch = func(ctx context.Context, start updatePGStart) (updateLaunchedProcess, updatePGIncarnation, error) {
			return store.recoverUpdatePostgres(ctx, start, gone)
		}
	}
	process, ready, err := launch(ctx, start)
	return process, ready, afterExec >= 2, err
}

func finishUpdateCancellationNativeFirst(ctx context.Context, t *testing.T, f disposalFixture, start updatePGStart, p updateLaunchedProcess) {
	t.Helper()
	seen := readUpdatePermit(ctx, f.store.cell.cfg.Root, start.intent.Scope, p.Attempt)
	birth, live, err := processIdentity(p.PID)
	if err != nil || !live || seen.State != updatePermitPermitted ||
		seen.Binding.PID != p.PID || birth != seen.Binding.Identity {
		t.Fatal("the private native process did not retain its exact permitted identity")
	}
	updateHoldCheck(t, f.store.recordUpdateAbort(ctx, f.key, f.decision, f.read))
	expected := []updateExitExpectation{{p.Attempt, updatePGPermitRole(false), updatePermitPermitted}}
	bound, stop := context.WithTimeout(WithUpdateOperation(ctx, updateOperation(ctx)), 15*time.Second)
	defer stop()
	for {
		if result := f.store.proveUpdateExit(bound, start.intent.Scope, updateExitAbort, expected, nil); result.allGone != nil {
			return
		}
		select {
		case <-bound.Done():
			t.Fatal("same holder could not prove native departure after abort")
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// A temporary record that is already unlinked keeps its parent sync when the
// work ends there. A sweep that has not begun unlinks nothing.
func TestUpdateRecordCancellationTemporarySweep(t *testing.T) {
	for _, row := range []string{"before", "unlinked"} {
		t.Run(row, func(t *testing.T) {
			s, path, o := stageClaimTestTemporary(t)
			work, operation, _, cancel, _ := updateCancellationContexts(t)
			held, calls := s.installation, 0
			s.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
				calls++
				_, err := os.Lstat(path)
				if row == "before" && calls == 2 || row == "unlinked" && errors.Is(err, os.ErrNotExist) {
					cancel()
				}
				return held.RevalidateInstallation(ctx, root)
			})
			syncs := stageClaimTestSyncs(t)
			err := s.sweepUpdateStageTemporary(work, path, o, false)
			if work.Err() == nil {
				t.Fatal("fixture did not cancel during the sweep")
			}
			if row == "before" {
				if _, statErr := os.Lstat(path); !errors.Is(err, errUpdateStageClaim) || statErr != nil || len(syncs) != 0 {
					t.Fatal("a canceled sweep began its removal")
				}
				updateHoldCheck(t, s.sweepUpdateStageTemporary(operation, path, o, false))
			} else if err != nil || syncs[filepath.Dir(path)] != 1 {
				t.Fatalf("an admitted sweep did not sync its parent: %v", err)
			}
			stageClaimTestAbsent(t, path)
			if s.hold.PublicationUnproved() || !s.checkUpdateStore(operation) {
				t.Fatal("a canceled sweep ended the hold")
			}
		})
	}
}
