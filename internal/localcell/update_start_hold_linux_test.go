//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func newStartingUpdateTestCell(t *testing.T, id string) *Cell {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("installation records require a non-root user")
	}
	c, err := New(Config{Root: filepath.Join(testPrivateRoot(t), "cell")})
	updateHoldCheck(t, err)
	updateHoldCheck(t, trust.CreateInstallation(t.Context(), c.cfg.Root, id))
	writeUpdateStoreFixtureOwner(t, c, id)
	updateHoldCheck(t, os.Mkdir(c.path("journal"), 0o700))
	updateHoldCheck(t, os.Mkdir(c.path("run"), 0o700))
	updateHoldCheck(t, os.WriteFile(c.path(updateHoldOwnerFile), nil, 0o600))
	updateHoldCheck(t, os.WriteFile(c.path(updateHoldRunFile), nil, 0o600))
	return c
}

func startingUpdateTestGuard(t *testing.T, c *Cell, name string) *lockfile.Guard {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), c.cfg.Root, name)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, guard.Close()) })
	return guard
}

func newStartingUpdateTestFixture(t *testing.T, id string) (*Cell, *lockfile.Guard, *UpdateHold) {
	t.Helper()
	c := newStartingUpdateTestCell(t, id)
	guard := startingUpdateTestGuard(t, c, updateHoldHostFile)
	hold, err := c.HoldUpdateForStart(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, hold.Close()) })
	return c, guard, hold
}

func TestStartingUpdateReadTargetVersions(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	updateHoldCheck(t, c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(recovery port.Recovery) error {
		if recovery.ReadTargetVersions == nil {
			t.Fatal("starting port has no target version reader")
		}
		if versions, err := recovery.ReadTargetVersions(ctx); err == nil || versions != (port.Versions{}) {
			t.Fatal("target version reader did not refuse an absent update with empty lines")
		}
		if prefix, err := recovery.ReadPrefix(ctx); err != nil || !prefix.Absent {
			t.Fatalf("prefix reader did not report absence after the target version refusal: %v", err)
		}
		return nil
	}))
}

func TestStartingUpdateReadSwitch(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	var saved port.Recovery
	updateHoldCheck(t, c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(recovery port.Recovery) error {
		saved = recovery
		checkAbsentUpdateReadSwitch(ctx, t, saved)
		return nil
	}))
	got, err := saved.ReadSwitch(ctx, port.Subject{})
	switchTestRefused(t, got, err, update.ReasonLockLost, errUpdateCommandUnavailable)
}

func TestStartingUpdateUseTarget(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	target := commandTargetTestValues()
	before := updateHoldTree(t, c)
	var saved port.Recovery
	updateHoldCheck(t, c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(recovery port.Recovery) error {
		if recovery.UseTarget == nil {
			t.Fatal("starting port has no target setter")
		}
		saved = recovery
		updateHoldCheck(t, recovery.UseTarget(ctx, target))
		return nil
	}))
	if err := saved.UseTarget(ctx, target); err != errUpdateCommandUnavailable {
		t.Fatalf("copied target setter survived the starting callback: %v", err)
	}
	updateHoldUnchanged(t, c, before)
}

func TestStartingUpdateAbortMembers(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	before := updateHoldTree(t, c)
	subject := port.Subject{ID: "absent_update", Generation: 1}
	var saved port.Recovery
	updateHoldCheck(t, c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(recovery port.Recovery) error {
		saved = recovery
		t.Run("absent", func(t *testing.T) {
			checkAbortRecoveryMembers(ctx, t, recovery, subject, errUpdateReserveInvalid)
		})
		return nil
	}))
	t.Run("closed_callback", func(t *testing.T) {
		checkAbortRecoveryMembers(ctx, t, saved, subject, errUpdateCommandUnavailable)
	})
	updateHoldUnchanged(t, c, before)
}

func TestStartingUpdateDecideAbort(t *testing.T) {
	f := newCommandSwitchTestFixture(t)
	ctx := t.Context()
	updateHoldCheck(t, os.WriteFile(f.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(f.preparation.Fence), 0o600))
	prep, plan, err := f.readUpdatePreparationSet(ctx, f.dir)
	updateHoldCheck(t, err)
	evidence := updateEvidenceFixture{updateProgressFixture: f.updateProgressFixture, plan: plan}
	selection := evidence.selection(update.HandoffPreStaged, false, updateProgressObservation{})
	store, guard := startingUpdateTestStore(t, f.updateStore, nil, false)
	updateHoldCheck(t, f.cell.WithStartingUpdate(ctx, store.hold, guard, store.scope.InstallationID, func(recovery port.Recovery) error {
		if recovery.DecideAbort == nil {
			t.Fatal("starting port has no abort decision member")
		}
		judge := func(image port.Switch) (update.HandoffSelection, error) {
			assertCommandSwitch(t, image, f.want, nil)
			return selection, nil
		}
		if err := recovery.DecideAbort(ctx, f.want.Subject, judge); err != nil {
			t.Fatalf("starting abort decision refused the open update: %v", err)
		}
		return nil
	}))
	want := updateAbortDecision{Operation: prep.OperationID, Generation: prep.Fence.Generation,
		Selected: plan.SourceGeneration, Revision: prep.StopEpoch, Reason: updateAbortFailedStep}
	var got updateAbortDecision
	present, err := readUpdateDisposalRecord(ctx, filepath.Join(f.dir, updateAbortName), &got)
	if !present || err != nil || got != want {
		t.Fatal("starting abort decision did not write the expected zero-event abort record")
	}
}

func TestStartingUpdateAbortDisposal(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	for _, name := range []string{"BackOut", "DisposeAbortReserve"} {
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			ctx, c := t.Context(), f.store.cell
			root := filepath.Dir(f.copyDir)
			prep, plan, err := f.store.readUpdatePreparationSet(ctx, root)
			updateHoldCheck(t, err)
			f.seedCopy(t)
			writeRemainderFile(t, c.path("journal", "maintenance.json"), updateMaintenanceBytes(prep.Fence))
			reserve := filepath.Join(root, "reserve")
			if name == "DisposeAbortReserve" {
				block, err := updateReserveVolume(f.store.hold.directories[0])
				if errors.Is(err, errUpdateReserveUnsupported) {
					t.Skip("reserve disposal needs the supported extent filesystem")
				}
				updateHoldCheck(t, err)
				updateHoldCheck(t, f.store.createUpdateReserve(ctx, f.key, block, plan.ReservedBytes, plan.SettlementBytes))
			}
			startingUpdateTestCopy(t, &f.updateCopyTestFixture)
			if name == "DisposeAbortReserve" {
				f.runToTerminal(t, true)
				if info, err := os.Lstat(reserve); err != nil || !info.IsDir() {
					t.Fatalf("the completed backout did not keep the reserve: %v", err)
				}
			} else {
				updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
			}
			subject := port.Subject{ID: f.key.operation, Generation: f.key.generation}
			judge := func(seen port.Switch) (update.HandoffSelection, error) {
				if seen.Subject != subject || seen.Count != 0 {
					t.Fatal("starting disposal read the wrong update")
				}
				return commandAbortOldProjection(plan, prep), nil
			}
			var syncs int
			updateReserveTestHook(t, func(effect string) error {
				if effect == "parent-sync" {
					syncs++
				}
				return nil
			})
			updateHoldCheck(t, c.WithStartingUpdate(ctx, f.store.hold, f.host, f.store.scope.InstallationID, func(recovery port.Recovery) error {
				if name == "BackOut" {
					if err := recovery.BackOut(ctx, subject, judge); err != nil {
						t.Fatalf("starting backout did not reach complete disposal: %v", err)
					}
				} else if err := recovery.DisposeAbortReserve(ctx, subject, judge); err != nil {
					t.Fatalf("starting reserve disposal refused a completed backout: %v", err)
				}
				return nil
			}))
			if name == "DisposeAbortReserve" {
				if syncs != 1 {
					t.Fatalf("starting reserve disposal synced the parent %d times, want once", syncs)
				}
				requireNoCommandAbortFile(t, reserve)
			}
			requireRemainderComplete(t, f)
			requireNoCommandAbortFile(t, f.copyDir)
		})
	}
}

func TestStartingUpdateRefusesInvalidEntrance(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	type arguments struct {
		cell  *Cell
		ctx   context.Context
		pair  *UpdateHold
		guard *lockfile.Guard
		id    string
		use   func(port.Recovery) error
	}
	for _, row := range []struct {
		name   string
		change func(*testing.T, *arguments)
	}{
		{"nil-cell", func(_ *testing.T, a *arguments) { a.cell = nil }},
		{"nil-context", func(_ *testing.T, a *arguments) { a.ctx = nil }},
		{"typed-nil-context", func(_ *testing.T, a *arguments) { a.ctx = (*commandAuthorityNilContext)(nil) }},
		{"nil-callback", func(_ *testing.T, a *arguments) { a.use = nil }},
		{"H-alone", func(t *testing.T, a *arguments) {
			updateHoldCheck(t, a.pair.Close())
			a.pair = nil
		}},
		{"OP-alone", func(t *testing.T, a *arguments) {
			updateHoldCheck(t, a.guard.Close())
			a.guard = nil
		}},
		{"empty-ID", func(_ *testing.T, a *arguments) { a.id = "" }},
		{"wrong-ID", func(_ *testing.T, a *arguments) { a.id = commandAuthoritySecond }},
		{"closed-H", func(t *testing.T, a *arguments) { updateHoldCheck(t, a.guard.Close()) }},
		{"closed-OP", func(t *testing.T, a *arguments) { updateHoldCheck(t, a.pair.Close()) }},
		{"foreign-H", func(t *testing.T, a *arguments) {
			_, a.guard, _ = newStartingUpdateTestFixture(t, commandAuthoritySecond)
		}},
		{"foreign-OP", func(t *testing.T, a *arguments) {
			_, _, a.pair = newStartingUpdateTestFixture(t, commandAuthoritySecond)
		}},
		{"wrong-H-name", func(t *testing.T, a *arguments) {
			const name = ".other-host.lock"
			updateHoldCheck(t, os.WriteFile(a.cell.path(name), nil, 0o600))
			a.guard = startingUpdateTestGuard(t, a.cell, name)
		}},
		{"command-OP", func(t *testing.T, a *arguments) {
			updateHoldCheck(t, a.pair.Close())
			var err error
			a.pair, err = a.cell.HoldUpdate(a.ctx)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, a.pair.Close()) })
		}},
		{"ended-context", func(_ *testing.T, a *arguments) {
			ctx, cancel := context.WithCancel(a.ctx)
			cancel()
			a.ctx = ctx
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
			entries := 0
			use := func(port.Recovery) error { entries++; return nil }
			a := arguments{c, t.Context(), pair, guard, commandAuthorityFirst, use}
			row.change(t, &a)
			defer func() {
				if recover() != nil {
					t.Error("invalid starting entrance panicked")
				}
			}()
			err := a.cell.WithStartingUpdate(a.ctx, a.pair, a.guard, a.id, a.use)
			if err == nil || entries != 0 {
				t.Fatalf("invalid starting entrance returned %v and entered %d times", err, entries)
			}
			if row.name == "ended-context" && err != context.Canceled {
				t.Fatalf("ended starting entrance returned %v, want cancellation", err)
			}
			if row.name == "OP-alone" && pair.RevalidatePair(t.Context(), c.cfg.Root) != nil {
				t.Fatal("the missing guard poisoned a live operation pair")
			}
		})
	}
}

func TestStartingUpdateChecksExactHostLocation(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, method := range []struct {
		name  string
		check func(*startingUpdateHold, context.Context, string) error
	}{
		{"installation", func(s *startingUpdateHold, ctx context.Context, root string) error {
			return s.RevalidateInstallation(ctx, root)
		}},
		{"host", func(s *startingUpdateHold, ctx context.Context, root string) error {
			return s.RevalidateHostSession(ctx, root)
		}},
	} {
		t.Run(method.name, func(t *testing.T) {
			c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
			ctx, root := t.Context(), c.cfg.Root
			s := &startingUpdateHold{root: root, guard: guard, pair: pair, starting: true}
			updateHoldCheck(t, method.check(s, ctx, root))
			t.Run("nil-receiver", func(t *testing.T) {
				defer func() {
					if recover() != nil {
						t.Error("typed nil starting authority panicked")
					}
				}()
				if method.check(nil, ctx, root) == nil {
					t.Fatal("typed nil starting authority passed its check")
				}
			})
			t.Run("wrong-root", func(t *testing.T) {
				if method.check(s, ctx, root+"/.") == nil {
					t.Fatal("check accepted another spelling of the held root")
				}
				wrong := *s
				wrong.root = root + "/."
				if method.check(&wrong, ctx, root) == nil {
					t.Fatal("check accepted the guard root with a different recorded root")
				}
			})
			t.Run("wrong-guard-name", func(t *testing.T) {
				const name = ".other-host.lock"
				updateHoldCheck(t, os.WriteFile(c.path(name), nil, 0o600))
				wrong := *s
				wrong.guard = startingUpdateTestGuard(t, c, name)
				if method.check(&wrong, ctx, root) == nil {
					t.Fatal("check accepted another held file at the right root")
				}
			})
			t.Run("replaced-host-file", func(t *testing.T) {
				restore := commandAuthorityExchange(t, c, updateHoldHostFile)
				defer restore()
				if method.check(s, ctx, root) == nil {
					t.Fatal("check accepted a replaced host file")
				}
			})
			updateHoldCheck(t, method.check(s, ctx, root))
		})
	}
}

func TestStartingUpdateRefusesCrossedAuthority(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
	_, _, otherPair := newStartingUpdateTestFixture(t, commandAuthoritySecond)
	ctx, root := t.Context(), c.cfg.Root
	start := &startingUpdateHold{root: root, guard: guard, pair: pair, starting: true}
	s, err := newUpdateStore(ctx, c, pair)
	updateHoldCheck(t, err)
	s.installation = start
	s, err = s.underUpdateColdSource(updateColdSource{cell: c, hold: pair, installationID: commandAuthorityFirst, hostSession: start})
	updateHoldCheck(t, err)
	if !s.checkUpdateStore(ctx) {
		t.Fatal("correctly associated starting store was refused")
	}
	ordinaryInstallation := updateStoreTestInstallation(func(context.Context, string) error { return nil })
	ordinaryHost := updateColdTestHost(func(context.Context, string) error { return nil })
	copyOfStart, unmarked, differentPair := *start, *start, *start
	unmarked.starting = false
	differentPair.pair = otherPair
	for _, row := range []struct {
		name   string
		change func(*updateStore)
	}{
		{"no-installation", func(s *updateStore) { s.installation = nil }},
		{"typed-nil-installation", func(s *updateStore) { s.installation = (*startingUpdateHold)(nil) }},
		{"no-cold-source", func(s *updateStore) { s.cold = nil }},
		{"no-host", func(s *updateStore) { s.cold.hostSession = nil }},
		{"typed-nil-host", func(s *updateStore) { s.cold.hostSession = (*startingUpdateHold)(nil) }},
		{"ordinary-installation", func(s *updateStore) { s.installation = ordinaryInstallation }},
		{"ordinary-host", func(s *updateStore) { s.cold.hostSession = ordinaryHost }},
		{"two-ordinary-members", func(s *updateStore) {
			s.installation, s.cold.hostSession = ordinaryInstallation, ordinaryHost
		}},
		{"two-starting-pointers", func(s *updateStore) { s.cold.hostSession = &copyOfStart }},
		{"starting-mark-cleared", func(s *updateStore) { s.installation, s.cold.hostSession = &unmarked, &unmarked }},
		{"different-source-cell", func(s *updateStore) { s.cold.cell = &Cell{} }},
		{"different-source-pair", func(s *updateStore) { s.cold.hold = otherPair }},
		{"different-source-ID", func(s *updateStore) { s.cold.installationID = commandAuthoritySecond }},
		{"different-exact-pair", func(s *updateStore) {
			s.installation, s.cold.hostSession = &differentPair, &differentPair
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			changed, cold := s, *s.cold
			changed.cold = &cold
			row.change(&changed)
			if changed.checkReadUpdateStore(ctx) {
				t.Fatal("crossed starting authority reached the store reader")
			}
			updateHoldCheck(t, pair.RevalidatePair(ctx, root))
		})
	}
	use := func(port.Local) error { t.Error("starting authority entered the command"); return nil }
	if err := startingUpdateTestCommand(ctx, c, pair, start, start, use); err == nil {
		t.Fatal("valid starting store was admitted by the command entrance")
	}
	if err := startingUpdateTestCommand(ctx, c, pair, ordinaryInstallation, ordinaryHost, use); err == nil {
		t.Fatal("non-starting interface assignments hid a starting acquisition")
	}
	updateHoldCheck(t, pair.Close())
	commandPair, err := c.HoldUpdate(ctx)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, commandPair.Close()) })
	startWithCommand := *start
	startWithCommand.pair = commandPair
	for _, row := range []struct {
		name         string
		installation port.Installation
		host         port.HostSession
	}{
		{"starting-installation", &startWithCommand, ordinaryHost},
		{"starting-host", ordinaryInstallation, &startWithCommand},
		{"both-starting", &startWithCommand, &startWithCommand},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := startingUpdateTestCommand(ctx, c, commandPair, row.installation, row.host, use); err == nil {
				t.Fatal("an interface exposing starting authority entered the command")
			}
		})
	}
	commandStore, err := newUpdateStore(ctx, c, commandPair)
	updateHoldCheck(t, err)
	if !commandStore.checkReadUpdateStore(ctx) {
		t.Fatal("standalone read-only command store was refused")
	}
}

func TestStartingUpdateInsideHostObservation(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, row := range []string{"valid", "wrong-expected-ID", "lost-H"} {
		t.Run(row, func(t *testing.T) {
			c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
			ctx, root := t.Context(), c.cfg.Root
			entries, innerEntries := 0, 0
			var innerErr error
			var restore func()
			outerErr := trust.WithUpdateHost(ctx, guard, pair, root, commandAuthorityFirst,
				func(observation trust.UpdateObservation, _ func(trust.HandoffJournal) error, _ func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) error {
					entries++
					expectedID := observation.InstallationID
					switch row {
					case "wrong-expected-ID":
						expectedID = commandAuthoritySecond
					case "lost-H":
						restore = commandAuthorityExchange(t, c, updateHoldHostFile)
					}
					innerErr = c.WithStartingUpdate(ctx, pair, guard, expectedID, func(recovery port.Recovery) error {
						innerEntries++
						prefix, err := recovery.ReadPrefix(ctx)
						if err != nil || prefix.InstallationID != commandAuthorityFirst || !prefix.Absent {
							t.Fatalf("valid starting reader returned an invalid prefix: %v", err)
						}
						return nil
					})
					return nil
				})
			if restore != nil {
				restore()
			}
			if entries != 1 {
				t.Fatalf("the outer host check prevented the inner entrance: %v", outerErr)
			}
			switch row {
			case "valid":
				if innerErr != nil || innerEntries != 1 || outerErr != nil {
					t.Fatalf("valid host and scope returned outer %v, inner %v, entries %d", outerErr, innerErr, innerEntries)
				}
			case "wrong-expected-ID":
				if innerErr == nil || innerEntries != 0 || outerErr != nil {
					t.Fatalf("the ID mismatch returned outer %v, inner %v, entries %d", outerErr, innerErr, innerEntries)
				}
			case "lost-H":
				if innerErr == nil || innerEntries != 0 || outerErr == nil {
					t.Fatalf("the H loss returned outer %v, inner %v, entries %d", outerErr, innerErr, innerEntries)
				}
				if pair.RevalidatePair(ctx, root) == nil {
					t.Fatal("outer return and restoration revived the pair after the inner H loss")
				}
			}
		})
	}
}

// startingUpdateReadCut invokes a test cut on the first context query in the
// read body, after the member check and with a separate live operation context.
type startingUpdateReadCut struct {
	context.Context
	calls int
	cut   func()
}

func (c *startingUpdateReadCut) Err() error {
	c.calls++
	if c.calls == 2 {
		c.cut()
	}
	return c.Context.Err()
}

func startingUpdateTestExchange(t *testing.T, c *Cell, name string) func() {
	t.Helper()
	switch name {
	case ".", "run":
		path := c.path(name)
		parked := path + ".parked"
		updateHoldCheck(t, os.Rename(path, parked))
		updateHoldCheck(t, os.Mkdir(path, 0o700))
		children, err := os.ReadDir(parked)
		updateHoldCheck(t, err)
		// Keep all child identities and bytes while replacing the held directory.
		for _, child := range children {
			updateHoldCheck(t, os.Rename(filepath.Join(parked, child.Name()), filepath.Join(path, child.Name())))
		}
		return func() {
			for _, child := range children {
				updateHoldCheck(t, os.Rename(filepath.Join(path, child.Name()), filepath.Join(parked, child.Name())))
			}
			updateHoldCheck(t, os.Remove(path))
			updateHoldCheck(t, os.Rename(parked, path))
		}
	case updateHoldMarker:
		path, saved := c.path(name), c.path("saved-marker")
		replacement, err := lockfile.EncodeInstallationRecord(c.cfg.Root, strconv.Itoa(os.Geteuid()), commandAuthoritySecond)
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.Rename(path, saved))
		updateHoldCheck(t, os.WriteFile(path, replacement, 0o600))
		return func() { updateHoldCheck(t, os.Rename(saved, path)) }
	default:
		return commandAuthorityExchange(t, c, name)
	}
}

func TestStartingUpdateRechecksEachHeldName(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, target := range []struct{ label, path string }{
		{"H", updateHoldHostFile}, {"owner-lock", updateHoldOwnerFile}, {"operation-lock", updateHoldRunFile},
		{"root-directory", "."}, {"run-directory", "run"}, {"marker", updateHoldMarker},
	} {
		for _, phase := range []string{"entrance", "before-read", "during-read", "before-return"} {
			t.Run(target.label+"/"+phase, func(t *testing.T) {
				c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
				ctx := t.Context()
				before := markSnapshot(t, c.cfg.Root)
				var restore func()
				exchange := func() { restore = startingUpdateTestExchange(t, c, target.path) }
				defer func() {
					if restore != nil {
						restore()
					}
				}()
				if phase == "entrance" {
					exchange()
				}
				entries := 0
				err := c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(recovery port.Recovery) error {
					entries++
					if phase == "before-return" {
						_, err := recovery.ReadPrefix(ctx)
						updateHoldCheck(t, err)
						exchange()
						return nil
					}
					if phase == "before-read" {
						exchange()
					}
					cut := &startingUpdateReadCut{Context: WithUpdateOperation(ctx, ctx), cut: func() {
						if phase != "during-read" {
							t.Fatal("a lost hold let the member reach the read body")
						}
						exchange()
					}}
					got, err := recovery.ReadPrefix(cut)
					if err == nil || !reflect.DeepEqual(got, port.Prefix{}) || restore == nil {
						t.Fatal("the reader missed the cut or exposed a prefix after it")
					}
					restore()
					restore = nil
					if prefix, err := recovery.ReadPrefix(ctx); err == nil || !reflect.DeepEqual(prefix, port.Prefix{}) {
						t.Fatal("restoring the original name revived the failed scope")
					}
					// The final result must carry the failure even if use suppresses it.
					return nil
				})
				if restore != nil {
					restore()
					restore = nil
				}
				wantEntries := 1
				if phase == "entrance" {
					wantEntries = 0
				}
				if err == nil || entries != wantEntries {
					t.Fatalf("starting scope returned %v with %d callback entrances, want refusal and %d entrances", err, entries, wantEntries)
				}
				if target.path != updateHoldMarker && pair.RevalidatePair(ctx, c.cfg.Root) == nil {
					t.Fatal("restoring the original name revived the failed operation pair")
				}
				after := markSnapshot(t, c.cfg.Root)
				for name, member := range before {
					if member.mode.IsDir() {
						// The fixture renames members and recreates held directories.
						// Keep directory membership and mode while ignoring those metadata changes.
						current, present := after[name]
						if !present || current.mode != member.mode {
							t.Fatal("starting reader changed directory membership or mode")
						}
						delete(before, name)
						delete(after, name)
					}
				}
				if !reflect.DeepEqual(before, after) {
					t.Fatal("starting reader changed bytes or membership across the refusal")
				}
			})
		}
	}
}

func TestStartingUpdateRejectsNewInstallationAtSameRoot(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
	ctx := t.Context()
	writeUpdateStoreFixtureOwner(t, c, commandAuthoritySecond)
	before := markSnapshot(t, c.cfg.Root)
	err := c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(port.Recovery) error {
		t.Error("old admission adopted a different installation")
		return nil
	})
	if err == nil || !reflect.DeepEqual(before, markSnapshot(t, c.cfg.Root)) {
		t.Fatal("stale admission succeeded or changed bytes in the replacement installation")
	}
}

func TestStartingUpdateFinalCheckAfterCallbackFailure(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, outcome := range []string{"error", "panic"} {
		t.Run(outcome, func(t *testing.T) {
			c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
			ctx := t.Context()
			callbackError := errors.New("starting callback failure")
			var restore func()
			func() {
				defer func() {
					if got := recover(); outcome == "panic" && got != callbackError || outcome == "error" && got != nil {
						t.Errorf("start changed callback panic: %v", got)
					}
				}()
				err := c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(port.Recovery) error {
					restore = commandAuthorityExchange(t, c, updateHoldHostFile)
					if outcome == "panic" {
						panic(callbackError)
					}
					return callbackError
				})
				if outcome != "error" || err != callbackError {
					t.Fatalf("start changed callback result: %v", err)
				}
			}()
			if restore == nil {
				t.Fatal("fixture did not reach callback")
			}
			restore()
			if pair.RevalidatePair(ctx, c.cfg.Root) == nil {
				t.Fatal("the final check skipped the H loss after a callback failure")
			}
		})
	}
}

func TestStartingUpdatePrefixWhileOtherFencesHeld(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
	ctx, root := t.Context(), c.cfg.Root
	startingUpdateTestGuard(t, c, updateHoldMarker)
	places := trust.InstallationFenceLocations(root)
	for _, place := range places[:len(places)-1] {
		fence, err := lockfile.AcquireExisting(ctx, place.Dir, place.Name)
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, fence.Close()) })
	}
	repairSeed(t, c, journalUpdateTestOpen(journalUpdateTestID)+journalUpdateTestStep("prepared", "started"))
	control := maintenanceFence{Generation: 7, OperationID: journalUpdateTestID, Since: time.Unix(1700000000, 0).UTC()}
	updateHoldCheck(t, os.WriteFile(c.path("journal", "maintenance.json"), updateMaintenanceBytes(control), 0o600))
	before := markSnapshot(t, root)

	var saved port.Recovery
	err := trust.WithUpdateHost(ctx, guard, pair, root, commandAuthorityFirst,
		func(observation trust.UpdateObservation, _ func(trust.HandoffJournal) error, _ func(trust.UpdatePublicationRecord) trust.UpdatePublicationEvidence) error {
			return c.WithStartingUpdate(ctx, pair, guard, observation.InstallationID, func(recovery port.Recovery) error {
				saved = recovery
				if prefix, err := saved.ReadPrefix(ctx); err != nil || prefix.Absent ||
					prefix.UpdateID != journalUpdateTestID || prefix.Operation != "update" || prefix.Step != "prepared" ||
					prefix.Fence == nil || prefix.Fence.Generation != control.Generation || prefix.Fence.OperationID != control.OperationID {
					t.Fatalf("starting reader did not observe the open update and maintenance fence: %v", err)
				}
				return nil
			})
		})
	updateHoldCheck(t, err)
	if prefix, err := saved.ReadPrefix(ctx); err != errUpdateCommandUnavailable || !reflect.DeepEqual(prefix, port.Prefix{}) {
		t.Fatal("copied prefix reader survived host observation")
	}
	if !reflect.DeepEqual(before, markSnapshot(t, root)) {
		t.Fatal("starting prefix reader changed the open update")
	}

	updateHoldCheck(t, pair.RevalidatePair(ctx, root))
	assertHBusy := func() {
		t.Helper()
		second, err := lockfile.AcquireExisting(ctx, root, updateHoldHostFile)
		if second != nil {
			updateHoldCheck(t, second.Close())
		}
		if err != lockfile.ErrBusy {
			t.Fatalf("second start did not contend on H: %v", err)
		}
	}
	assertHBusy()
	updateHoldCheck(t, pair.Close())
	reacquired, err := c.HoldUpdate(ctx)
	updateHoldCheck(t, err)
	updateHoldCheck(t, reacquired.Close())
	assertHBusy()
}

func newStartingUpdateOpeningFixture(t *testing.T, torn bool) updateProgressFixture {
	t.Helper()
	c, marker, pair := newCommandUpdateTestFixture(t, updateOpenTestInstallation)
	ctx := t.Context()
	s, err := newUpdateStore(ctx, c, pair)
	updateHoldCheck(t, err)
	s.installation = marker
	prep := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(ctx, prep))
	f := updateProgressFixture{
		updateStore: s,
		open:        journalUpdateTestOpen(prep.OperationID),
		dir:         c.path("journal", "updates", prep.OperationID),
		events:      updateTxnFixture(updateTxnEventLimit).progress.entries,
		preparation: prep.updatePreparation,
		intent: updateRecord{
			OperationID: prep.OperationID, InstallationID: marker.ID(),
			MaintenanceGeneration: prep.Fence.Generation, Target: prep.Target,
			Channel: "unmanaged", LayoutVersion: LayoutVersion, PGMajor: 16, State: updatePrepared,
		},
	}
	for i := range f.events {
		event := &f.events[i]
		event.subject.key = updateTxnKey{installation: marker.ID(), operation: prep.OperationID, generation: prep.Initial.Counter}
		event.subject.owner = prep.updateTxnOwner()
		event.proof = ""
	}
	raw, err := json.Marshal(f.intent)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(c.updateIntentPath(prep.OperationID), raw, 0o600))
	repairSeed(t, c, f.open)
	normalizeTestPG(t, c)
	if torn {
		event := f.events[0]
		line := progressTestLine(event)
		updateHoldCheck(t, f.append(t, event, line))
		updateHoldCheck(t, os.Truncate(c.path(repairLog), int64(len(f.open)+len(line)/2)))
	}
	updateHoldCheck(t, pair.Close())
	updateHoldCheck(t, marker.Close())
	return f
}

func TestStartingUpdateNormalizeOpening(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	for _, row := range []struct {
		name string
		torn bool
	}{
		{"missing_fence", false},
		{"torn_line", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newStartingUpdateOpeningFixture(t, row.torn)
			c, ctx := f.cell, t.Context()
			hostPath := c.path(updateHoldHostFile)
			_, err := os.Lstat(hostPath)
			if errors.Is(err, os.ErrNotExist) {
				err = os.WriteFile(hostPath, nil, 0o600)
			}
			updateHoldCheck(t, err)
			guard := startingUpdateTestGuard(t, c, updateHoldHostFile)
			pair, err := c.HoldUpdateForStart(ctx)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, pair.Close()) })
			startingUpdateTestGuard(t, c, updateHoldMarker)
			places := trust.InstallationFenceLocations(c.cfg.Root)
			for _, place := range places[:len(places)-1] {
				fence, err := lockfile.AcquireExisting(ctx, place.Dir, place.Name)
				updateHoldCheck(t, err)
				t.Cleanup(func() { updateHoldCheck(t, fence.Close()) })
			}

			logPath := c.path(repairLog)
			fencePath := c.path("journal", "maintenance.json")
			before := updateHoldTree(t, c)
			want := normalizeTestOpenWant(f.preparation, 0, update.NextFenceAbsent)
			if row.torn {
				want.Suffix = update.NextExact
			}
			subject := want.Subject
			var saved port.Recovery
			var settled map[string]updateHoldTreeEntry
			updateHoldCheck(t, c.WithStartingUpdate(ctx, pair, guard, updateOpenTestInstallation, func(recovery port.Recovery) error {
				if recovery.Normalize == nil {
					t.Fatal("starting port has no normalization member")
				}
				if !row.torn {
					if recovery.ReadPhysical == nil {
						t.Fatal("starting port has no physical reader")
					}
					physical, err := recovery.ReadPhysical(ctx, subject, update.NextUntouched, port.Shortage{})
					updateHoldCheck(t, err)
					want := port.Physical{Facts: update.NextFacts{Mark: update.NextAbsent, Prefix: update.NextPending,
						Suffix: update.NextAbsent, Operation: update.NextOpen, Fence: update.NextFenceAbsent, Events: 1}}
					if physical != want {
						t.Fatal("starting physical reader did not stop at the unsettled prefix")
					}
					updateHoldUnchanged(t, c, before)
				}
				saved = recovery
				read := func(subject port.Subject, want port.Opening) {
					t.Helper()
					got, err := recovery.Normalize(ctx, subject)
					updateHoldCheck(t, err)
					if got != want {
						t.Fatalf("starting opening = %+v, want %+v", got, want)
					}
				}
				read(port.Subject{}, want)
				updateHoldUnchanged(t, c, before)
				var proof, event string
				if row.torn {
					proof = updateLogContents(t, f.path("proof", 1))
					event = updateLogContents(t, f.path("event", 1))
				}
				changed := port.Opening{Subject: subject, Changed: true}
				read(subject, changed)
				if updateLogContents(t, logPath) != f.open {
					t.Fatal("first normalization did not leave exactly the complete journal prefix")
				}
				if !row.torn {
					updateHoldUnchanged(t, c, before)
				}
				want.Prefix, want.Suffix = update.NextExact, update.NextAbsent
				read(port.Subject{}, want)
				read(subject, changed)
				if updateLogContents(t, fencePath) != string(updateMaintenanceBytes(f.preparation.Fence)) {
					t.Fatal("starting normalization did not replay the prepared fence bytes and time")
				}
				settled = updateHoldTree(t, c)
				want.Fence = update.NextFenceExact
				read(subject, want)
				if updateLogContents(t, logPath) != f.open {
					t.Fatal("fence settlement changed the journal prefix")
				}
				if row.torn {
					if updateLogContents(t, f.path("proof", 1)) != proof || updateLogContents(t, f.path("event", 1)) != event {
						t.Fatal("starting normalization changed the protected event or proof")
					}
				} else {
					physical, err := recovery.ReadPhysical(ctx, subject, update.NextUntouched, port.Shortage{})
					updateHoldCheck(t, err)
					if physical.Facts.Prefix != update.NextExact || physical.Facts.Fence != update.NextFenceExact || physical.Facts.Events != 1 ||
						physical.Facts.Abort != update.NextAbsent || physical.Facts.Disposal != update.NextNoDisposal {
						t.Fatal("starting physical reader did not report the settled opening and absent disposal")
					}
				}
				updateHoldUnchanged(t, c, settled)
				return nil
			}))
			if got, err := saved.Normalize(ctx, subject); err != errUpdateCommandUnavailable || got != (port.Opening{}) {
				t.Fatal("copied normalization member survived the starting callback")
			}
			if !row.torn {
				if got, err := saved.ReadPhysical(ctx, subject, update.NextUntouched, port.Shortage{}); err != errUpdateCommandUnavailable || got != (port.Physical{}) {
					t.Fatal("copied physical reader survived the starting callback")
				}
			}
			updateHoldUnchanged(t, c, settled)
			updateHoldCheck(t, pair.RevalidatePair(ctx, c.cfg.Root))
			updateHoldCheck(t, guard.RevalidateAt(ctx, c.cfg.Root, updateHoldHostFile))
		})
	}
}

func TestStartingUpdateCancellationAndPublication(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	for _, row := range []string{"member", "work", "operation", "attempted", "unproved-at-entrance", "unproved-at-member"} {
		t.Run(row, func(t *testing.T) {
			c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
			work, operation, held, endWork, endOperation := updateCancellationContexts(t)
			if row == "attempted" {
				pair.MarkPublicationAttempted()
			}
			if row == "unproved-at-entrance" {
				pair.MarkPublicationUnproved()
			}
			entries := 0
			err := c.WithStartingUpdate(work, pair, guard, commandAuthorityFirst, func(recovery port.Recovery) error {
				entries++
				first, err := recovery.ReadPrefix(work)
				updateHoldCheck(t, err)
				member := work
				switch row {
				case "member":
					// The member carries no OPERATION; the scope already has it.
					member = expiredUpdateStep(t.Context(), t)
				case "work":
					endWork()
				case "operation":
					endOperation()
				case "unproved-at-member":
					pair.MarkPublicationUnproved()
				}
				got, err := recovery.ReadPrefix(member)
				switch row {
				case "member", "work":
					if !reflect.DeepEqual(got, port.Prefix{}) || err != member.Err() {
						t.Fatalf("ended member exposed an observation or returned %v, want %v", err, member.Err())
					}
				case "operation", "unproved-at-member":
					if !reflect.DeepEqual(got, port.Prefix{}) || err != errUpdateStoreScope {
						t.Fatalf("lost authority exposed an observation or returned %v", err)
					}
				case "attempted":
					if err != nil || !reflect.DeepEqual(got, first) {
						t.Fatalf("the separate attempted marker prevented a prefix read: %v", err)
					}
				}
				got, err = recovery.ReadPrefix(operation)
				if row == "operation" || row == "unproved-at-member" {
					if err != errUpdateCommandUnavailable || !reflect.DeepEqual(got, port.Prefix{}) {
						t.Fatal("another member revived the failed reader")
					}
				} else if err != nil || !reflect.DeepEqual(got, first) {
					t.Fatalf("live operation did not recover the original prefix: %v", err)
				}
				return nil
			})
			switch row {
			case "operation", "unproved-at-member":
				if err == nil || entries != 1 {
					t.Fatalf("failed scope returned %v and entered %d times", err, entries)
				}
			case "unproved-at-entrance":
				if err == nil || entries != 0 {
					t.Fatalf("unproved scope returned %v and entered %d times", err, entries)
				}
			default:
				if err != nil || entries != 1 {
					t.Fatalf("live scope returned %v and entered %d times", err, entries)
				}
				updateHoldCheck(t, pair.RevalidatePair(held, c.cfg.Root))
			}
		})
	}
}

func TestStartingUpdateJoinsReaderAndRetiresCopies(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	synctest.Test(t, func(t *testing.T) {
		c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
		ctx := t.Context()
		type readResult struct {
			prefix port.Prefix
			err    error
		}
		ready := make(chan port.Recovery, 1)
		recursive := make(chan readResult, 1)
		readDone := make(chan readResult, 1)
		scopeDone := make(chan error, 1)
		blocked, release := make(chan struct{}), make(chan struct{})
		stopUse, leaving := make(chan struct{}), make(chan struct{})
		releaseReader := sync.OnceFunc(func() { close(release) })
		endUse := sync.OnceFunc(func() { close(stopUse) })
		defer releaseReader()
		defer endUse()

		go func() {
			scopeDone <- c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(recovery port.Recovery) error {
				ready <- recovery
				go func() {
					cut := &startingUpdateReadCut{Context: ctx, cut: func() {
						prefix, err := recovery.ReadPrefix(ctx)
						recursive <- readResult{prefix, err}
						close(blocked)
						<-release
					}}
					prefix, err := recovery.ReadPrefix(cut)
					readDone <- readResult{prefix, err}
				}()
				<-stopUse
				close(leaving)
				return nil
			})
		}()

		recovery := commandAuthorityReceive(t, ready, "starting callback")
		copied := recovery
		saved := recovery.ReadPrefix
		recursiveRead := commandAuthorityReceive(t, recursive, "recursive prefix refusal")
		if recursiveRead.err != errUpdateCommandUnavailable || !reflect.DeepEqual(recursiveRead.prefix, port.Prefix{}) {
			t.Fatal("recursive read entered through the starting prefix")
		}
		commandAuthorityReceive(t, blocked, "the admitted starting reader")
		refuseReads := func() {
			t.Helper()
			for _, read := range []func(context.Context) (port.Prefix, error){recovery.ReadPrefix, copied.ReadPrefix, saved} {
				member := &startingUpdateReadCut{Context: ctx, cut: func() {}}
				prefix, err := read(member)
				if member.calls != 0 {
					t.Fatal("unavailable reader entered its scope check")
				}
				if err != errUpdateCommandUnavailable || !reflect.DeepEqual(prefix, port.Prefix{}) {
					t.Fatal("copy of the starting prefix reader admitted an unavailable read")
				}
			}
		}
		refuseEntrance := func() {
			t.Helper()
			err := c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(port.Recovery) error {
				t.Error("same pair acquired a second starting scope")
				return nil
			})
			if err != errUpdateCommandUnavailable {
				t.Fatalf("same-pair reservation returned %v", err)
			}
		}
		refuseReads()
		refuseEntrance()
		endUse()
		commandAuthorityReceive(t, leaving, "callback exit")
		synctest.Wait()
		select {
		case <-scopeDone:
			t.Fatal("starting scope retired before the admitted reader finished")
		default:
		}
		refuseReads()
		refuseEntrance()
		releaseReader()

		read := commandAuthorityReceive(t, readDone, "joined prefix reader")
		if read.err != errUpdateCommandUnavailable || !reflect.DeepEqual(read.prefix, port.Prefix{}) {
			t.Fatal("reader overtaken by scope closure exposed a prefix")
		}
		updateHoldCheck(t, commandAuthorityReceive(t, scopeDone, "starting scope retirement"))
		refuseReads()
		err := c.WithStartingUpdate(ctx, pair, guard, commandAuthorityFirst, func(fresh port.Recovery) error {
			refuseReads()
			refuseEntrance()
			_, err := fresh.ReadPrefix(ctx)
			return err
		})
		updateHoldCheck(t, err)
	})
}

func TestStartingUpdateBusyPairMutex(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	c, guard, pair := newStartingUpdateTestFixture(t, commandAuthorityFirst)
	pair.mu.Lock()
	refused := make(chan error, 1)
	go func() {
		refused <- c.WithStartingUpdate(t.Context(), pair, guard, commandAuthorityFirst, func(port.Recovery) error {
			t.Error("starting entrance used an occupied pair")
			return nil
		})
	}()
	select {
	case err := <-refused:
		pair.mu.Unlock()
		if err != errUpdateCommandUnavailable {
			t.Fatalf("busy pair mutex returned %v", err)
		}
	case <-time.After(time.Second):
		pair.mu.Unlock()
		err := commandAuthorityReceive(t, refused, "blocked starting entrance")
		t.Fatalf("starting entrance waited for the busy pair mutex and returned %v", err)
	}
}
