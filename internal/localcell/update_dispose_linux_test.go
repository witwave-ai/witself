package localcell

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

type disposalFixture struct {
	updateCopyTestFixture
	decision updateAbortDecision
	read     func() (updateTxnSelection, error)
	scope    updatePermitScope
}

func newDisposalFixture(t *testing.T, cell *Cell) disposalFixture {
	t.Helper()
	f := disposalFixture{updateCopyTestFixture: newUpdateCopyTestFixture(t, cell, 0)}
	f.bind(t)
	prep, plan, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
	updateHoldCheck(t, err)
	old := plan.updatePlanIntent(prep).handoff.old
	f.decision = updateAbortDecision{Operation: f.key.operation, Generation: f.key.generation, Selected: plan.SourceGeneration,
		Revision: old.revision, Reason: updateAbortFailedStep}
	f.read = func() (updateTxnSelection, error) {
		return updateTxnSelection{journal: old, bridge: &updateTxnBridgeEvidence{current: old, old: old}}, nil
	}
	f.scope = updatePermitScope{f.key.installation, f.key.operation, f.key.generation, prep.Data}
	return f
}

func (f *disposalFixture) bind(t *testing.T) {
	t.Helper()
	s, err := f.store.underUpdateColdSource(f.witness.initial.source)
	updateHoldCheck(t, err)
	f.store = s
}

func (f *disposalFixture) renew(t *testing.T) {
	t.Helper()
	f.fresh(t)
	f.bind(t)
}

func (f disposalFixture) gone(t *testing.T) *updateAllGone {
	t.Helper()
	survey := &processSurvey{proc: newCensusFake(), root: filepath.Dir(f.copyDir), uid: censusFakeUser, self: censusFakeSelf}
	result := f.store.proveUpdateExitWith(t.Context(), f.scope, updateExitAbort, nil, nil, survey, unix.PidfdSendSignal, f.store.cell.cfg.Timeout, true)
	if result.allGone == nil {
		t.Fatal("fixture has no departure proof")
	}
	return result.allGone
}

func (f disposalFixture) apply(t *testing.T, step update.NextStep) error {
	t.Helper()
	if step == update.NextRecordAbort {
		return f.store.recordUpdateAbort(t.Context(), f.key, f.decision, f.read)
	}
	var gone *updateAllGone
	if step == update.NextPublishDisposal {
		gone = f.gone(t)
	}
	return f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		if step == update.NextPublishDisposal {
			return d.publishUpdateDisposal(gone)
		}
		return d.settleUpdateDisposal(step)
	})
}

func (f disposalFixture) seedCopy(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, os.MkdirAll(filepath.Join(f.copyDir, "pg"), 0o700))
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "pg", "unlisted-file"), []byte("candidate"), 0o600))
}

func (f disposalFixture) ticket(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
	updateHoldCheck(t, f.apply(t, update.NextPublishDisposal))
}

func (f disposalFixture) runToTerminal(t *testing.T, remainder bool) {
	t.Helper()
	ctx := t.Context()
	updateHoldCheck(t, f.store.withUpdateDisposal(ctx, f.key, func(d *updateDisposalSession) error {
		for range 8 {
			facts := update.NextFacts{
				Operation: update.NextOpen, Mark: update.NextAbsent, Prefix: update.NextExact, Suffix: update.NextAbsent,
				Admission: update.NextExact, Reserve: update.NextAbsent, Fence: update.NextFenceExact,
				Selection: update.NextUntouched, Events: 1, TerminalAbort: update.NextAbsent, TerminalForward: update.NextAbsent,
				Programs: update.NextDeparted, Candidate: update.NextNoCandidate, Layout: update.NextSourceLayout,
				Manifest: update.NextOriginal, Reference: update.NextOriginal, ReferenceDurable: update.NextExact,
				Claims: update.NextExact, Entry: update.NextOriginal, Binding: update.NextNotApplicable, Asker: update.NextCommand,
			}
			facts.Abort, facts.Disposal = d.readUpdateDisposal()
			if _, err := os.Lstat(f.copyDir); err == nil {
				facts.Candidate = update.NextPartial
			}
			step, reason := update.NextUpdateStep(facts)
			switch step {
			case update.NextRecordAbort:
				updateHoldCheck(t, f.apply(t, step))
			case update.NextPublishDisposal:
				updateHoldCheck(t, d.publishUpdateDisposal(f.gone(t)))
			case update.NextRemoveCandidate, update.NextSyncDisposal, update.NextCompleteDisposal:
				updateHoldCheck(t, d.settleUpdateDisposal(step))
			case update.NextSettleRemainder:
				if !remainder {
					t.Fatal("unexpected private remainder")
				}
				return nil
			case update.NextPublishAbortTerminal:
				if remainder {
					t.Fatal("private remainder did not block abort settlement")
				}
				return nil
			default:
				t.Fatalf("unexpected recovery step %d: %s", step, reason)
			}
		}
		return errors.New("disposal recovery did not reach its terminal boundary")
	}))
}

func TestUpdateDisposalWalkToTerminal(t *testing.T) {
	for _, shape := range []string{"absent", "partial", "replacement", "remainder", "deep"} {
		t.Run(shape, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			root := filepath.Dir(f.copyDir)
			keep := filepath.Join(root, "keep")
			updateHoldCheck(t, os.WriteFile(keep, []byte("keep"), 0o600))
			if shape != "absent" {
				f.seedCopy(t)
			}
			if shape == "replacement" {
				f.ticket(t)
				updateHoldCheck(t, os.Rename(f.copyDir, filepath.Join(root, "former-copy")))
				f.seedCopy(t)
				f.renew(t)
			}
			if shape == "remainder" {
				updateHoldCheck(t, os.MkdirAll(filepath.Join(root, updatePGConfigDir, updatePGSocketDir), 0o700))
				updateHoldCheck(t, os.WriteFile(filepath.Join(root, updateProcessLogName), nil, 0o600))
			}
			if shape == "deep" {
				dir := f.copyDir
				for range updateDisposalDepth - 1 {
					dir = filepath.Join(dir, "d")
				}
				updateHoldCheck(t, os.MkdirAll(dir, 0o700))
			}
			f.runToTerminal(t, shape == "remainder")
			if _, err := os.Lstat(f.copyDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("copy basename survived disposal")
			}
			for _, name := range []string{keep, filepath.Join(root, updateDisposalName), f.store.cell.path("pg", "PG_VERSION")} {
				_, err := os.Lstat(name)
				updateHoldCheck(t, err)
			}
		})
	}
}

func TestUpdateDisposalRefusesUnsafeTreeBeforeUnlink(t *testing.T) {
	for _, row := range []struct {
		name  string
		plant func(*testing.T, disposalFixture, string)
		want  error
	}{
		{"symlink", func(t *testing.T, f disposalFixture, path string) {
			updateHoldCheck(t, os.Symlink(f.store.cell.path("pg"), path))
		}, errUpdateDisposalSymlink},
		{"hardlink", func(t *testing.T, f disposalFixture, path string) {
			updateHoldCheck(t, os.Link(f.store.cell.path("pg", "PG_VERSION"), path))
		}, errUpdateDisposalLinks},
		{"socket", func(t *testing.T, _ disposalFixture, path string) {
			dir, err := os.Open(filepath.Dir(path))
			updateHoldCheck(t, err)
			t.Cleanup(func() { _ = dir.Close() })
			socket, err := net.Listen("unix", fmt.Sprintf("/proc/self/fd/%d/%s", dir.Fd(), filepath.Base(path)))
			updateHoldCheck(t, err)
			t.Cleanup(func() { _ = socket.Close() })
		}, errUpdateDisposalSocket},
		{"fifo", func(t *testing.T, _ disposalFixture, path string) {
			updateHoldCheck(t, unix.Mkfifo(path, 0o600))
		}, errUpdateDisposalKind},
		{"depth", func(t *testing.T, _ disposalFixture, path string) {
			for range updateDisposalDepth {
				path = filepath.Join(path, "d")
			}
			updateHoldCheck(t, os.MkdirAll(path, 0o700))
		}, errUpdateDisposalBoundary},
		{"mount", func(t *testing.T, f disposalFixture, path string) {
			updateHoldCheck(t, os.Mkdir(path, 0o700))
			if err := unix.Mount(f.store.cell.path("pg"), path, "", unix.MS_BIND, ""); err != nil {
				t.Skip("bind mount unavailable")
			}
			t.Cleanup(func() { updateHoldCheck(t, unix.Unmount(path, unix.MNT_DETACH)) })
		}, errUpdateDisposalBoundary},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			f.ticket(t)
			row.plant(t, f, filepath.Join(f.copyDir, "unsafe"))
			if err := f.apply(t, update.NextRemoveCandidate); !errors.Is(err, row.want) {
				t.Fatalf("removal returned %v, want %v", err, row.want)
			}
			_, err := os.Stat(filepath.Join(f.copyDir, "pg", "unlisted-file"))
			updateHoldCheck(t, err)
		})
	}
}

func TestUpdateDisposalSourceChangeBetweenUnlinks(t *testing.T) {
	for _, row := range []struct {
		name string
		stop bool
		edit func(pg string) error
	}{
		{"server_started", true, func(pg string) error {
			return os.WriteFile(filepath.Join(pg, "postmaster.pid"), nil, 0o600)
		}},
		{"folder_replaced", true, func(pg string) error {
			if err := os.Rename(pg, pg+"-aside"); err != nil {
				return err
			}
			return os.Mkdir(pg, 0o700)
		}},
		{"content_found_at_the_end", false, func(pg string) error {
			return os.WriteFile(filepath.Join(pg, "PG_VERSION"), []byte("changed"), 0o600)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "pg", "another"), nil, 0o600))
			f.ticket(t)
			t.Cleanup(func() { afterUpdateDisposalEffect = nil })
			var removed int
			afterUpdateDisposalEffect = func(site string) error {
				if site == "unlink" {
					removed++
					if removed == 1 {
						return row.edit(f.store.cell.path("pg"))
					}
				}
				return nil
			}
			if err := f.apply(t, update.NextRemoveCandidate); !errors.Is(err, errUpdateDisposalSource) || row.stop != (removed == 1) {
				t.Fatalf("changed source returned %v after %d deletions", err, removed)
			}
		})
	}
}

func TestUpdateDisposalDoubleCuts(t *testing.T) {
	for _, first := range []struct {
		step           update.NextStep
		record, effect string
	}{
		{update.NextRecordAbort, updateAbortName, "record-rename"},
		{update.NextPublishDisposal, updateDisposalName, "record-rename"},
		{update.NextRemoveCandidate, "", "unlink"},
		{update.NextSyncDisposal, "", "absence-sync"},
		{update.NextCompleteDisposal, updateDisposedName, "record-rename"},
	} {
		t.Run(fmt.Sprintf("%d", first.step), func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			for _, step := range []update.NextStep{update.NextRecordAbort, update.NextPublishDisposal, update.NextRemoveCandidate} {
				if step == first.step {
					break
				}
				updateHoldCheck(t, f.apply(t, step))
			}
			if first.record == "" {
				afterUpdateDisposalEffect = func(site string) error {
					if site == first.effect {
						return errUpdateDisposalEffect
					}
					return nil
				}
			} else {
				afterUpdateDisposalRecordEffect = func(name, site string) error {
					if name == first.record && site == first.effect {
						return errUpdateDisposalEffect
					}
					return nil
				}
			}
			t.Cleanup(func() { afterUpdateDisposalEffect, afterUpdateDisposalRecordEffect = nil, nil })
			if first.step == update.NextCompleteDisposal {
				updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
					updateHoldCheck(t, d.settleUpdateDisposal(update.NextSyncDisposal))
					if d.settleUpdateDisposal(first.step) == nil {
						t.Fatal("completion cut did not fire")
					}
					return nil
				}))
			} else if f.apply(t, first.step) == nil {
				t.Fatal("first cut did not fire")
			}
			afterUpdateDisposalEffect, afterUpdateDisposalRecordEffect = nil, nil
			f.renew(t)
			updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
			if first.step <= update.NextRemoveCandidate {
				if first.step == update.NextRecordAbort {
					updateHoldCheck(t, f.apply(t, update.NextPublishDisposal))
				}
				updateHoldCheck(t, f.apply(t, update.NextRemoveCandidate))
			}
			if first.step != update.NextCompleteDisposal {
				afterUpdateDisposalEffect = func(string) error { return errUpdateDisposalEffect }
				if f.apply(t, update.NextSyncDisposal) == nil {
					t.Fatal("second cut did not fire")
				}
				afterUpdateDisposalEffect = nil
			} else {
				afterUpdateDisposalRecordEffect = func(name, site string) error {
					if name == updateDisposedName && site == "directory-sync" {
						return errUpdateDisposalEffect
					}
					return nil
				}
				updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
					if _, disposal := d.readUpdateDisposal(); disposal != update.NextDisposalOther {
						t.Fatal("cut settling completion gave a definite answer")
					}
					return nil
				}))
				afterUpdateDisposalRecordEffect = nil
			}
			f.renew(t)
			f.runToTerminal(t, false)
		})
	}
}

func TestUpdateDisposalWideTree(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	for i := range 512 {
		updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, fmt.Sprintf("generated-%d", i)), nil, 0o600))
	}
	f.runToTerminal(t, false)
}

func TestUpdateDisposalRejectsStaleDeparture(t *testing.T) {
	f := newDisposalFixture(t, nil)
	updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
	gone := f.gone(t)
	f.renew(t)
	err := f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		return d.publishUpdateDisposal(gone)
	})
	if !errors.Is(err, errUpdateDisposalBoundary) {
		t.Fatalf("old holder's departure proof returned %v", err)
	}
}

func TestUpdateDisposalNativePostgres(t *testing.T) {
	bin := updateColdNativeBin(t, os.Getenv("WITSELF_LOCALCELL_PGBIN"), "postgres", "pg_controldata", "initdb", "pg_ctl", "psql")
	for _, mode := range []string{"clean", "immediate"} {
		t.Run(mode, func(t *testing.T) {
			c, m := unitCell(t)
			c.cfg.Binaries.PostgresDir = bin
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			updateHoldCheck(t, updateColdNativeCommand(ctx, c, "initdb", "--no-locale", "--encoding=UTF8", "--auth=trust", "--username=postgres", "-D", c.path("pg")))
			updateHoldCheck(t, c.configurePostgres(m))
			f := newDisposalFixture(t, c)
			updateHoldCheck(t, f.store.createUpdateReserve(ctx, f.key, f.block, 96<<20, 8*f.block))
			updateHoldCheck(t, f.store.copyUpdateCold(ctx, f.key, f.witness))
			before := snapshotUpdateCopyNative(ctx, t, c)
			pg, socket := filepath.Join(f.copyDir, "pg"), t.TempDir()
			stop := startUpdateCopyNative(ctx, t, c, pg, socket, mode)
			updateCopyNativeSQL(ctx, t, c, socket, m.Ports.Postgres, "CREATE TABLE disposal_proof (n int); INSERT INTO disposal_proof VALUES (41)")
			if mode == "clean" {
				stop()
			} else {
				updateHoldCheck(t, updateColdNativeCommand(ctx, c, "pg_ctl", "stop", "-D", pg, "-m", "immediate", "-w", "-t", "12"))
			}
			f.runToTerminal(t, false)
			if !maps.Equal(before, snapshotUpdateCopyNative(ctx, t, c)) {
				t.Fatal("disposal changed the source database")
			}
		})
	}
}

func TestUpdateDisposalCompletionRequiresAbsenceSync(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.ticket(t)
	if err := f.apply(t, update.NextCompleteDisposal); !errors.Is(err, errUpdateDisposalBoundary) {
		t.Fatalf("completion without absence sync returned %v", err)
	}
	updateHoldCheck(t, f.apply(t, update.NextSyncDisposal))
	f.renew(t)
	if err := f.apply(t, update.NextCompleteDisposal); !errors.Is(err, errUpdateDisposalBoundary) {
		t.Fatalf("another holder borrowed the absence receipt: %v", err)
	}
	f.runToTerminal(t, false)
}

func TestUpdateDisposalContinuousReplacementRefuses(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		updateHoldCheck(t, d.publishUpdateDisposal(f.gone(t)))
		updateHoldCheck(t, os.Rename(f.copyDir, filepath.Join(filepath.Dir(f.copyDir), "original")))
		f.seedCopy(t)
		if err := d.settleUpdateDisposal(update.NextRemoveCandidate); !errors.Is(err, errUpdateDisposalBoundary) {
			t.Fatalf("continuous holder accepted a replaced copy: %v", err)
		}
		return nil
	}))
}

func TestUpdateDisposalRejectsForeignMember(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		st, err := statUpdateDisposal(d.parent, updateCopyDirectory)
		updateHoldCheck(t, err)
		st.Uid++
		if err := walkUpdateDisposal(d.parent, updateCopyDirectory, st, 0, d.disposalHeld, nil); !errors.Is(err, errUpdateDisposalOwner) {
			t.Fatalf("foreign ownership returned %v", err)
		}
		return nil
	}))
}

func TestUpdateDisposalReaderContradictions(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.runToTerminal(t, false)
	root := filepath.Dir(f.copyDir)
	assertOther := func() {
		t.Helper()
		updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
			if abort, proof := d.readUpdateDisposal(); abort != update.NextExact || proof != update.NextDisposalOther {
				t.Fatalf("contradictory disposal read as %d, %q", abort, proof)
			}
			return nil
		}))
	}
	f.seedCopy(t)
	assertOther()
	updateHoldCheck(t, os.Rename(f.copyDir, filepath.Join(root, "late-copy")))
	updateHoldCheck(t, os.Rename(filepath.Join(root, updateDisposalName), filepath.Join(root, "saved-ticket")))
	assertOther()
}

func TestUpdateDisposalSourceChangeAfterLastUnlink(t *testing.T) {
	f := newDisposalFixture(t, nil)
	updateHoldCheck(t, os.Mkdir(f.copyDir, 0o700))
	f.ticket(t)
	t.Cleanup(func() { afterUpdateDisposalEffect = nil })
	afterUpdateDisposalEffect = func(site string) error {
		if site == "unlink" {
			return os.WriteFile(f.store.cell.path("pg", "PG_VERSION"), []byte("changed"), 0o600)
		}
		return nil
	}
	if err := f.apply(t, update.NextRemoveCandidate); !errors.Is(err, errUpdateDisposalSource) {
		t.Fatalf("changed source after last unlink returned %v", err)
	}
}

func TestUpdateDisposalRevokesChangedOperationAfterEffect(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	f.ticket(t)
	t.Cleanup(func() { afterUpdateDisposalEffect = nil })
	dir := filepath.Dir(f.copyDir)
	afterUpdateDisposalEffect = func(site string) error {
		if site == "unlink" {
			return os.Rename(dir, dir+"-moved")
		}
		return nil
	}
	if err := f.apply(t, update.NextRemoveCandidate); !errors.Is(err, errUpdateDisposalEffect) {
		t.Fatalf("operation folder moved after unlink returned %v", err)
	}
	if err := f.store.hold.RevalidatePair(t.Context(), f.store.scope.Root); err == nil {
		t.Fatal("holder retained write authority after an uncertain unlink")
	}
}

func TestUpdateDisposalTicketSourceChangedDuringPublication(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
	t.Cleanup(func() { afterUpdateDisposalRecordEffect = nil })
	afterUpdateDisposalRecordEffect = func(name, site string) error {
		if name == updateDisposalName && site == "record-create" {
			return os.WriteFile(f.store.cell.path("pg", "PG_VERSION"), []byte("changed"), 0o600)
		}
		return nil
	}
	if err := f.apply(t, update.NextPublishDisposal); !errors.Is(err, errUpdateStoreRecord) {
		t.Fatalf("source change during ticket publication returned %v", err)
	}
	_, err := os.Lstat(filepath.Join(filepath.Dir(f.copyDir), updateDisposalName))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ticket became visible: %v", err)
	}
}

func TestUpdateDisposalEffectsRequireTheirPredecessors(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	for _, step := range []update.NextStep{update.NextPublishDisposal, update.NextRemoveCandidate} {
		if err := f.apply(t, step); !errors.Is(err, errUpdateStoreRecord) {
			t.Fatalf("effect %d without its predecessor returned %v", step, err)
		}
	}
	_, err := os.Stat(filepath.Join(f.copyDir, "pg", "unlisted-file"))
	updateHoldCheck(t, err)
}
