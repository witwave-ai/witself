//go:build linux

package localcell

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"golang.org/x/sys/unix"
)

// startingUpdateTestStore takes over the fixture's cell with the real starting
// pair and reuses H when the fixture already owns it.
func startingUpdateTestStore(t *testing.T, old updateStore, host *lockfile.Guard, keepIssued bool) (updateStore, *lockfile.Guard) {
	t.Helper()
	ctx, c := t.Context(), old.cell
	if old.hold != nil {
		updateHoldCheck(t, old.hold.Close())
	}
	if marker, ok := old.installation.(*trust.InstallationHold); ok {
		updateHoldCheck(t, marker.Close())
	}
	if host == nil {
		f, err := os.OpenFile(c.path(updateHoldHostFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			updateHoldCheck(t, f.Close())
		} else if !errors.Is(err, os.ErrExist) {
			t.Fatal(err)
		}
		host = startingUpdateTestGuard(t, c, updateHoldHostFile)
	}
	pair, err := c.HoldUpdateForStart(ctx)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, pair.Close()) })
	s, err := newUpdateStore(ctx, c, pair)
	updateHoldCheck(t, err)
	authority := &startingUpdateHold{root: c.cfg.Root, guard: host, pair: pair, starting: true}
	s.installation = authority
	s, err = s.underUpdateColdSource(updateColdSource{cell: c, hold: pair, installationID: s.scope.InstallationID, hostSession: authority})
	updateHoldCheck(t, err)
	if old.targetControlDigest != "" {
		s, err = s.underUpdateTarget(old.targetControlDigest)
		updateHoldCheck(t, err)
	}
	if keepIssued {
		s.issued, s.operation = old.issued, old.operation
	}
	assertStartingUpdateStoreUsable(t, s)
	return s, host
}

func startingUpdateTestCopy(t *testing.T, f *updateCopyTestFixture) {
	t.Helper()
	f.store, f.host = startingUpdateTestStore(t, f.store, f.host, false)
	source := &f.witness.initial.source
	source.hold, source.hostSession = f.store.hold, f.store.cold.hostSession
}

func assertStartingUpdateStoreUsable(t *testing.T, s updateStore) {
	t.Helper()
	updateHoldCheck(t, s.hold.RevalidatePair(t.Context(), s.cell.cfg.Root))
	if s.hold.PublicationUnproved() {
		t.Fatal("starting hold reported an unproved publication")
	}
	if !s.checkUpdateStore(t.Context()) {
		t.Fatal("starting store stopped accepting its held authority")
	}
}

func assertStartingUpdateZero(t *testing.T, values ...any) {
	t.Helper()
	for _, value := range values {
		if value != nil && !reflect.ValueOf(value).IsZero() {
			t.Errorf("starting-host refusal returned a nonzero %T", value)
		}
	}
}

func assertStartingUpdateRefusal(t *testing.T, s updateStore, before map[string]updateHoldTreeEntry, err error) {
	t.Helper()
	updateHoldUnchanged(t, s.cell, before)
	if err != errUpdateStartingHost {
		t.Errorf("starting-host effect returned %v, want %v", err, errUpdateStartingHost)
	}
	assertStartingUpdateStoreUsable(t, s)
}

func TestStartingUpdateEffectUsesHoldMark(t *testing.T) {
	t.Run("nil_store", func(t *testing.T) {
		var store *updateStore
		log, err := store.openUpdateLog(t.Context(), updatePreparationInput{}, updateLog{})
		assertStartingUpdateZero(t, log)
		if err != errUpdateStoreScope {
			t.Fatalf("nil opener returned %v, want %v", err, errUpdateStoreScope)
		}
	})
	t.Run("wrong_authority", func(t *testing.T) {
		s, _ := startingUpdateTestStore(t, newUpdateStoreFixture(t), nil, false)
		bad := s
		bad.installation = nil
		before := updateHoldTree(t, s.cell)
		log, err := bad.openUpdateLog(t.Context(), updatePreparationInput{}, updateLog{})
		assertStartingUpdateZero(t, log)
		assertStartingUpdateRefusal(t, s, before, err)
	})
}

func TestStartingUpdateFirstEffectChecks(t *testing.T) {
	s, _ := startingUpdateTestStore(t, newUpdateStoreFixture(t), nil, false)
	// A closed scope distinguishes its own guard from a refusal by the store it calls.
	scope := updateCommandScope{store: &s, ctx: t.Context(), closed: true}
	portCause := func(t *testing.T, err error) error {
		t.Helper()
		refusal, ok := err.(*update.Refusal)
		if !ok || refusal == nil || refusal.Token != update.ResultUnfinished || refusal.Reason != update.ReasonLockLost {
			t.Fatalf("starting-host port effect returned %v, want unfinished with lock_lost", err)
		}
		return refusal.Cause
	}
	rows := []struct {
		name string
		call func(*testing.T) error
	}{
		{"acknowledgeUpdateMaintenance", func(t *testing.T) error {
			got, err := s.acknowledgeUpdateMaintenance(t.Context(), updatePreparation{}, 0, updateTxnSubject{})
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"openUpdateLog", func(t *testing.T) error {
			got, err := s.openUpdateLog(t.Context(), updatePreparationInput{}, updateLog{})
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"writeUpdateDerived", func(t *testing.T) error {
			return s.writeUpdateDerived(t.Context(), updateTxnSubject{})
		}},
		{"spendUpdateGeneration", func(t *testing.T) error {
			s.issued, s.operation = 2, "update_aaaaaaaaaaaaaaaa"
			wantIssued, wantOperation := s.issued, s.operation
			got, err := s.spendUpdateGeneration(t.Context(), 0)
			assertStartingUpdateZero(t, got)
			if s.issued != wantIssued || s.operation != wantOperation {
				t.Error("generation refusal changed the issued generation or operation")
			}
			return err
		}},
		{"observeUpdatePreparation", func(t *testing.T) error {
			presence, prep, err := s.observeUpdatePreparation(t.Context(), "", [3][]byte{})
			assertStartingUpdateZero(t, prep)
			if presence != updateTxnUnknown {
				t.Error("preparation refusal reported a known presence")
			}
			return err
		}},
		{"publishUpdatePreparation", func(t *testing.T) error {
			return s.publishUpdatePreparation(t.Context(), updatePreparationInput{})
		}},
		{"readUpdateReapInventory", func(t *testing.T) error {
			got, err := s.readUpdateReapInventory(t.Context())
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"reapUpdatePreparations", func(t *testing.T) error {
			return s.reapUpdatePreparations(t.Context())
		}},
		{"readUpdateStageClaims", func(t *testing.T) error {
			got, err := s.readUpdateStageClaims(t.Context())
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"writeUpdateStageClaim", func(t *testing.T) error {
			return s.writeUpdateStageClaim(t.Context(), update.StageClaim{})
		}},
		{"writeUpdateStageTicket", func(t *testing.T) error {
			return s.writeUpdateStageTicket(t.Context(), update.StageTicket{}, update.StageObservation{}, false)
		}},
		{"settleUpdateStageTicket", func(t *testing.T) error {
			got, err := s.settleUpdateStageTicket(t.Context(), "")
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"sweepUpdateStageTemporary", func(t *testing.T) error {
			return s.sweepUpdateStageTemporary(t.Context(), "", update.StageObservation{}, false)
		}},
		{"consumeUpdateStageClaim", func(t *testing.T) error {
			return s.consumeUpdateStageClaim(t.Context(), update.StageClaim{}, update.StageObservation{}, false)
		}},
		{"advanceUpdateStageTicket", func(t *testing.T) error {
			return s.advanceUpdateStageTicket(t.Context(), "", update.StageObservation{}, false)
		}},
		{"createUpdateReserve", func(t *testing.T) error {
			return s.createUpdateReserve(t.Context(), updateTxnKey{}, 0, 0, 0)
		}},
		{"copyUpdateCold", func(t *testing.T) error {
			return s.copyUpdateCold(t.Context(), updateTxnKey{}, updateColdWitness{})
		}},
		{"publishUpdateCopyWitness", func(t *testing.T) error {
			got, err := s.publishUpdateCopyWitness(t.Context(), updateTxnKey{}, updateColdWitness{})
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"createUpdateProofRole", func(t *testing.T) error {
			got, err := s.createUpdateProofRole(t.Context(), updatePGStart{}, updateLaunchedProcess{}, updatePGIncarnation{}, time.Time{})
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"admitCommandCold", func(t *testing.T) error {
			scope := updateCommandScope{store: &s, ctx: t.Context()}
			got, err := scope.admitCommandCold(t.Context(), false, nil)
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"runUpdatePostgres", func(t *testing.T) error {
			p, inc, err := s.runUpdatePostgres(t.Context(), updatePGStart{}, nil)
			assertStartingUpdateZero(t, p, inc)
			return err
		}},
		{"recordUpdateSQL", func(t *testing.T) error {
			got, err := s.recordUpdateSQL(t.Context(), updatePGStart{}, updateLaunchedProcess{}, updatePGIncarnation{}, false, nil)
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"readUpdateSource", func(t *testing.T) error {
			got, err := scope.readUpdateSource(t.Context(), updateAdmissionTestSource())
			assertStartingUpdateZero(t, got)
			if scope.sourceRead != 0 {
				t.Error("starting-host refusal advanced the source read")
			}
			return err
		}},
		{"readCommandSwitch", func(t *testing.T) error {
			got, err := scope.readCommandSwitch(t.Context(), updateOpeningObservation{}.Subject)
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"proveCommandCandidate", func(t *testing.T) error {
			return scope.proveCommandCandidate(t.Context(), port.Programs{}, nil)
		}},
		{"decideCommandAbort", func(t *testing.T) error {
			return scope.decideCommandAbort(t.Context(), updateOpeningObservation{}.Subject, nil)
		}},
		{"backOutCommandAbort", func(t *testing.T) error {
			return scope.backOutCommandAbort(t.Context(), updateOpeningObservation{}.Subject, nil)
		}},
		{"releaseCommandAbort", func(t *testing.T) error {
			return scope.releaseCommandAbort(t.Context(), updateOpeningObservation{}.Subject, nil)
		}},
		{"finishCommandUpdate", func(t *testing.T) error {
			got, err := scope.finishCommandUpdate(t.Context(), updateOpeningObservation{}.Subject, update.NextFacts{Asker: update.NextCommand}, nil)
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"finishCommandForward", func(t *testing.T) error {
			got, err := scope.finishCommandForward(t.Context(), updateOpeningObservation{}.Subject, update.NextFacts{Asker: update.NextCommand}, struct{ Bytes, Inodes uint64 }{}, nil, updateForwardReadings{})
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"admitUpdateCold", func(t *testing.T) error {
			return scope.admitUpdateCold(t.Context(), nil, nil)
		}},
		{"reapCommandPreparations", func(t *testing.T) error {
			return scope.reapCommandPreparations(t.Context())
		}},
		{"readCommandRoom", func(t *testing.T) error {
			got, err := scope.readCommandRoom(t.Context(), emptyUpdatePreparation(), nil)
			assertStartingUpdateZero(t, got)
			return portCause(t, err)
		}},
		{"prepareCommandUpdate", func(t *testing.T) error {
			got, err := scope.prepareCommandUpdate(t.Context(), emptyUpdatePreparation())
			assertStartingUpdateZero(t, got)
			return portCause(t, err)
		}},
		{"openCommandUpdate", func(t *testing.T) error {
			return portCause(t, scope.openCommandUpdate(t.Context()))
		}},
		{"beginCommandUpdate", func(t *testing.T) error {
			return portCause(t, scope.beginCommandUpdate(t.Context()))
		}},
		{"quiesceCommandUpdate", func(t *testing.T) error {
			return portCause(t, scope.quiesceCommandUpdate(t.Context()))
		}},
		{"startCommandCopy", func(t *testing.T) error {
			return scope.startCommandCopy(t.Context())
		}},
		{"copyCommandCold", func(t *testing.T) error {
			return scope.copyCommandCold(t.Context())
		}},
		{"finishCommandCopy", func(t *testing.T) error {
			return scope.finishCommandCopy(t.Context(), "")
		}},
		{"writeCommandStageClaim", func(t *testing.T) error {
			return scope.writeCommandStageClaim(t.Context(), update.StageClaim{})
		}},
		{"issueCommandStageTicket", func(t *testing.T) error {
			return scope.issueCommandStageTicket(t.Context(), nil, update.StageObservation{})
		}},
		{"settleCommandStageTicket", func(t *testing.T) error {
			got, err := scope.settleCommandStageTicket(t.Context(), "")
			assertStartingUpdateZero(t, got)
			return err
		}},
		{"sweepCommandStageRecord", func(t *testing.T) error {
			return scope.sweepCommandStageRecord(t.Context(), "", update.StageObservation{})
		}},
		{"consumeCommandStageClaim", func(t *testing.T) error {
			return scope.consumeCommandStageClaim(t.Context(), update.StageClaim{}, update.StageObservation{})
		}},
		{"advanceCommandStageTicket", func(t *testing.T) error {
			return scope.advanceCommandStageTicket(t.Context(), "", update.StageObservation{})
		}},
		{"runUpdateMigration", func(t *testing.T) error {
			login, err := s.runUpdateMigration(t.Context(), updateMigrationInput{})
			assertStartingUpdateZero(t, login)
			return err
		}},
		{"runUpdateMigrationAttempt", func(t *testing.T) error {
			attempt, err := s.runUpdateMigrationAttempt(t.Context(), updateMigrationInput{})
			assertStartingUpdateZero(t, attempt)
			return err
		}},
		{"withUpdateHealth", func(t *testing.T) error {
			return s.withUpdateHealth(t.Context(), updateHealthRunInput{}, updateHealthLimits{}, nil, nil)
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before := updateHoldTree(t, s.cell)
			assertStartingUpdateRefusal(t, s, before, row.call(t))
		})
	}
	t.Run("appendUpdateProgress", func(t *testing.T) {
		for revision := range uint64(20) {
			t.Run(strconv.FormatUint(revision, 10), func(t *testing.T) {
				before := updateHoldTree(t, s.cell)
				event := updateTxnEvent{}
				event.link.revision = revision
				err := s.appendUpdateProgress(t.Context(), event, "", "", nil, updateFenceAcknowledgment{})
				if revision != 17 && revision != 18 {
					assertStartingUpdateRefusal(t, s, before, err)
					return
				}
				updateHoldUnchanged(t, s.cell, before)
				if err == nil || err == errUpdateStartingHost {
					t.Errorf("allowed revision %d with empty input returned %v", revision, err)
				}
				assertStartingUpdateStoreUsable(t, s)
			})
		}
	})
	t.Run("beginUpdatePermit", func(t *testing.T) {
		for _, role := range []string{"postmaster", "helper", "migrator", "server", "worker", "", "unknown"} {
			name := role
			if name == "" {
				name = "empty"
			}
			t.Run(name, func(t *testing.T) {
				before := updateHoldTree(t, s.cell)
				err := s.beginUpdatePermit(t.Context(), updatePermitIntent{Role: role})
				assertStartingUpdateRefusal(t, s, before, err)
			})
		}
	})
}

func TestStartingUpdateValidEffects(t *testing.T) {
	t.Run("openUpdateLog", func(t *testing.T) {
		old, input, log := newUpdateOpenFixture(t)
		closeUpdateOpenFixture(t, old)
		s, _ := startingUpdateTestStore(t, old, nil, true)
		before := updateHoldTree(t, s.cell)
		got, err := s.openUpdateLog(t.Context(), input, log)
		assertStartingUpdateRefusal(t, s, before, err)
		assertStartingUpdateZero(t, got)
	})
	t.Run("spendUpdateGeneration", func(t *testing.T) {
		old := newUpdateStoreFixture(t)
		_, err := old.spendUpdateGeneration(t.Context(), 0)
		updateHoldCheck(t, err)
		s, _ := startingUpdateTestStore(t, old, nil, true)
		before := updateHoldTree(t, s.cell)
		got, err := s.spendUpdateGeneration(t.Context(), 0)
		assertStartingUpdateRefusal(t, s, before, err)
		assertStartingUpdateZero(t, got)
		if s.issued != old.issued || s.operation != old.operation {
			t.Error("generation refusal changed the issued generation or operation")
		}
	})
	t.Run("publishUpdatePreparation", func(t *testing.T) {
		old := newUpdateStoreFixture(t)
		input := updateStorePreparationFixture(t, &old)
		s, _ := startingUpdateTestStore(t, old, nil, true)
		before := updateHoldTree(t, s.cell)
		err := s.publishUpdatePreparation(t.Context(), input)
		assertStartingUpdateRefusal(t, s, before, err)
	})
	t.Run("admitCommandCold", func(t *testing.T) {
		var old updateStore
		withColdAdmissionScope(t, nil, func(_ *Cell, scope *updateCommandScope) {
			old = *scope.store
		})
		s, _ := startingUpdateTestStore(t, old, nil, false)
		scope := updateCommandScope{store: &s, ctx: t.Context()}
		before := updateHoldTree(t, s.cell)
		originalSync := syncFile
		defer func() { syncFile = originalSync }()
		syncs := 0
		syncFile = func(f *os.File) error {
			syncs++
			return originalSync(f)
		}
		got, err := scope.admitCommandCold(t.Context(), true, coldAdmissionNoService)
		if syncs != 0 {
			t.Error("refused cold admission synced the source")
		}
		assertStartingUpdateRefusal(t, s, before, err)
		assertStartingUpdateZero(t, got)
	})
	t.Run("createUpdateReserve", func(t *testing.T) {
		old := newUpdateStoreFixture(t)
		requireStartingUpdateReserveVolume(t, old.cell.cfg.Root)
		f := newUpdateReserveTestFixture(t, old)
		f.store, _ = startingUpdateTestStore(t, f.store, nil, false)
		before := updateHoldTree(t, f.store.cell)
		assertStartingUpdateRefusal(t, f.store, before, f.create(t.Context()))
	})
	t.Run("shrinkUpdateReserve", testStartingUpdateShrinkReserve)
	t.Run("copyUpdateCold", func(t *testing.T) {
		requireStartingUpdateReserveVolume(t, os.TempDir())
		f := newUpdateCopyTestFixture(t, nil, updateCopyTestWorking)
		startingUpdateTestCopy(t, &f)
		before := updateHoldTree(t, f.store.cell)
		assertStartingUpdateRefusal(t, f.store, before, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
	})
	t.Run("appendUpdateProgress", func(t *testing.T) {
		f := newUpdateProgressFixture(t)
		for _, event := range f.events[:4] {
			updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
		}
		f.updateStore, _ = startingUpdateTestStore(t, f.updateStore, nil, false)
		before := updateHoldTree(t, f.cell)
		event := f.events[4]
		assertStartingUpdateRefusal(t, f.updateStore, before, f.append(t, event, progressTestLine(event)))
	})
	t.Run("beginUpdatePermit", testStartingUpdatePermit)
	t.Run("startUpdatePostgres", func(t *testing.T) {
		old, input, op, _ := newUpdatePGPreflightFixture(t)
		s, _ := startingUpdateTestStore(t, old, nil, false)
		before := updateHoldTree(t, s.cell)
		p, inc, err := s.startUpdatePostgres(t.Context(), input)
		assertUpdatePGNoPreflightEffects(t, op)
		assertStartingUpdateRefusal(t, s, before, err)
		assertStartingUpdateZero(t, p, inc)
	})
	t.Run("recoverUpdatePostgres", func(t *testing.T) {
		old, input, op, _ := newUpdatePGPreflightFixture(t)
		s, _ := startingUpdateTestStore(t, old, nil, false)
		stage := startingUpdateStageTree(t, s.cell)
		gone := &updateAllGone{scope: input.intent.Scope, hold: s.hold, reason: updateExitCommit}
		_, _, err := s.recoverUpdatePostgres(t.Context(), input, gone)
		if err == errUpdateStartingHost {
			t.Error("starting-host PostgreSQL recovery refused a same-hold commit proof")
		}
		if _, err := os.Stat(filepath.Join(op, "control-ran")); err != nil {
			t.Error("starting-host PostgreSQL recovery did not reach the control reader")
		}
		assertStartingUpdateStageUnchanged(t, s.cell, stage)
		assertStartingUpdateStoreUsable(t, s)
	})
}

func requireStartingUpdateReserveVolume(t *testing.T, path string) {
	t.Helper()
	var volume unix.Statfs_t
	updateHoldCheck(t, unix.Statfs(path, &volume))
	if volume.Type != unix.EXT4_SUPER_MAGIC {
		t.Skip("starting-host reserve fixture needs an ext4 temporary directory")
	}
}

func testStartingUpdateShrinkReserve(t *testing.T) {
	old := newUpdateStoreFixture(t)
	requireStartingUpdateReserveVolume(t, old.cell.cfg.Root)
	f := newUpdateReserveTestFixture(t, old)
	updateHoldCheck(t, f.create(t.Context()))
	f.store, _ = startingUpdateTestStore(t, f.store, nil, false)
	for _, blocks := range []uint64{1, 0} {
		t.Run(strconv.FormatUint(blocks, 10), func(t *testing.T) {
			updateReserveTestHook(t, func(site string) error {
				t.Fatalf("partial return reached reserve effect %s", site)
				return nil
			})
			before := updateHoldTree(t, f.store.cell)
			err := f.store.shrinkUpdateReserve(t.Context(), f.key, blocks*f.block)
			assertStartingUpdateRefusal(t, f.store, before, err)
		})
	}
	stage := startingUpdateStageTree(t, f.store.cell)
	updateHoldCheck(t, f.store.shrinkUpdateReserve(t.Context(), f.key, 3*f.block))
	working, present := f.read(t).files[updateReserveWorkingName]
	if !present || working != 0 {
		t.Error("full return did not leave an empty working reserve file")
	}
	assertStartingUpdateStageUnchanged(t, f.store.cell, stage)
	assertStartingUpdateStoreUsable(t, f.store)
}

func testStartingUpdatePermit(t *testing.T) {
	old, input := newUpdatePermitStoreFixture(t)
	ctx := t.Context()
	first := input
	first.Role, first.Number = "postmaster", 1
	updateHoldCheck(t, old.beginUpdatePermit(ctx, first))
	s, _ := startingUpdateTestStore(t, old, nil, false)
	input.Attempt = "attempt_bbbbbbbbbbbbbbbb"
	before := updateHoldTree(t, s.cell)
	assertStartingUpdateRefusal(t, s, before, s.beginUpdatePermit(ctx, input))
	stage := startingUpdateStageTree(t, s.cell)
	input.Role, input.Number = "recovery", 2
	updateHoldCheck(t, s.beginUpdatePermit(ctx, input))
	if got := readUpdatePermit(ctx, s.cell.cfg.Root, input.Scope, input.Attempt); got.State != updatePermitIntentOnly || got.Intent != input {
		t.Error("starting-host recovery permit did not leave the exact intent")
	}
	assertStartingUpdateStageUnchanged(t, s.cell, stage)
	assertStartingUpdateStoreUsable(t, s)
}

func startingUpdateStageTree(t *testing.T, c *Cell) map[string]updateHoldTreeEntry {
	t.Helper()
	tree := updateHoldTree(t, c)
	stage := make(map[string]updateHoldTreeEntry)
	root := filepath.Base(c.cfg.Root) + string(filepath.Separator)
	for name, entry := range tree {
		rel, underRoot := strings.CutPrefix(name, root)
		if !underRoot {
			continue
		}
		parts := strings.Split(rel, string(filepath.Separator))
		payload := parts[0] == "payload"
		journal := len(parts) >= 3 && slices.Equal(parts[:2], []string{"journal", "updates"})
		tickets := journal && parts[2] == "tickets"
		claims := journal && len(parts) >= 4 && parts[3] == "claims"
		if payload || tickets || claims {
			info, err := os.Lstat(c.path(rel))
			updateHoldCheck(t, err)
			stat := info.Sys().(*syscall.Stat_t)
			entry.ctime, entry.mtime = stat.Ctim, stat.Mtim
			stage[rel] = entry
		}
	}
	return stage
}

func assertStartingUpdateStageUnchanged(t *testing.T, c *Cell, before map[string]updateHoldTreeEntry) {
	t.Helper()
	if !maps.Equal(before, startingUpdateStageTree(t, c)) {
		t.Error("starting-host recovery changed payload, claims, or staging tickets")
	}
}

func seedStartingUpdateStage(t *testing.T, c *Cell, operation string) {
	t.Helper()
	for _, dir := range []string{
		c.path("payload"),
		c.path("journal", "updates", operation, "claims"),
		c.path("journal", "updates", "tickets"),
	} {
		updateHoldCheck(t, os.MkdirAll(dir, 0o700))
		updateHoldCheck(t, os.WriteFile(filepath.Join(dir, "fixture-stage-leftover"), []byte("leave this in place"), 0o600))
	}
}

func TestStartingUpdateDisposalRecovery(t *testing.T) {
	for _, row := range []string{"after_first_unlink", "before_abort", "backout_after_first_unlink"} {
		t.Run(row, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			if row != "before_abort" {
				f.ticket(t)
				f.cutFirstUnlink(t)
				if _, err := os.Lstat(filepath.Join(f.copyDir, "pg", "unlisted-file")); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("the first unlink did not remove the candidate file")
				}
				_, err := os.Lstat(f.copyDir)
				updateHoldCheck(t, err)
			}
			seedStartingUpdateStage(t, f.store.cell, f.key.operation)
			startingUpdateTestCopy(t, &f.updateCopyTestFixture)
			stage := startingUpdateStageTree(t, f.store.cell)
			if row == "backout_after_first_unlink" {
				prep, _, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
				updateHoldCheck(t, err)
				updateHoldCheck(t, os.WriteFile(f.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(prep.Fence), 0o600))
				read := func(updateProgressObservation) (updateTxnSelection, error) { return f.read() }
				updateHoldCheck(t, f.store.backOutUpdate(t.Context(), f.key, read))
				var reserveSites []string
				updateReserveTestHook(t, func(site string) error {
					reserveSites = append(reserveSites, site)
					return nil
				})
				updateHoldCheck(t, f.store.disposeUpdateAbortReserve(t.Context(), f.key, read))
				if !slices.Equal(reserveSites, []string{"parent-sync"}) {
					t.Fatalf("starting-host reserve disposal reached sites %v", reserveSites)
				}
			} else {
				f.runToTerminal(t, false)
			}
			if _, err := os.Lstat(f.copyDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("starting-host disposal left the candidate directory")
			}
			updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
				abort, disposal := d.readUpdateDisposal()
				if abort != update.NextExact || disposal != update.NextDisposalComplete {
					t.Error("starting-host disposal did not prove its completed abort")
				}
				return nil
			}))
			assertStartingUpdateStageUnchanged(t, f.store.cell, stage)
			assertStartingUpdateStoreUsable(t, f.store)
		})
	}
}
