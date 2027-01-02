package localcell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
	return newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, cell, 0))
}

func newDisposalFixtureFromCopy(t *testing.T, fixture updateCopyTestFixture) disposalFixture {
	t.Helper()
	f := disposalFixture{updateCopyTestFixture: fixture}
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

func (f disposalFixture) fill(t *testing.T) {
	t.Helper()
	updateHoldCheck(t, f.store.copyUpdateCold(t.Context(), f.key, f.witness))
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
				Entry: update.NextOriginal, Binding: update.NextNotApplicable, Asker: update.NextCommand,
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
				updateHoldCheck(t, d.settleUpdateRemainder(f.gone(t)))
			case update.NextPublishAbortTerminal:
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
			if shape == "remainder" {
				for _, name := range []string{updatePGConfigDir, updateProcessLogName} {
					if _, err := os.Lstat(filepath.Join(root, name)); !errors.Is(err, os.ErrNotExist) {
						t.Fatal("private remainder survived disposal")
					}
				}
			}
			for _, name := range []string{keep, filepath.Join(root, updateDisposalName), f.store.cell.path("pg", "PG_VERSION")} {
				_, err := os.Lstat(name)
				updateHoldCheck(t, err)
			}
		})
	}
}

// updateDepthTestName names an entry of the database folder that lies at the
// given level below a copy, where the folder pg is level 1.
func updateDepthTestName(c *Cell, level int, leaf string) string {
	return c.path("pg") + strings.Repeat("/d", level-2) + "/" + leaf
}

func TestUpdateCopyAdmitsNoDeeperTreeThanDisposal(t *testing.T) {
	f := newUpdateCopyTestFixture(t, nil, 0)
	c := f.store.cell
	for _, row := range []struct {
		name  string
		level int
		file  bool
	}{
		{"folder_at_limit", updateDisposalDepth, false},
		{"file_at_limit", updateDisposalDepth, true},
		{"folder_beyond", updateDisposalDepth + 1, false},
		{"file_beyond", updateDisposalDepth + 1, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Cleanup(func() { updateHoldCheck(t, os.RemoveAll(c.path("pg", "d"))) })
			name := updateDepthTestName(c, row.level, "leaf")
			updateHoldCheck(t, os.MkdirAll(filepath.Dir(name), 0o700))
			if row.file {
				updateHoldCheck(t, os.WriteFile(name, []byte("leaf"), 0o600))
			} else {
				updateHoldCheck(t, os.Mkdir(name, 0o700))
			}
			plan, err := planUpdateCopy(t.Context(), c, f.key.installation)
			if row.level > updateDisposalDepth {
				if err != errUpdateCopyInvalid || plan != nil {
					t.Fatalf("a tree that the disposal cannot remove was admitted: %v", err)
				}
				return
			}
			if err != nil || plan == nil {
				t.Fatalf("the deepest tree that the disposal removes was refused: %v", err)
			}
		})
	}
}

func TestUpdateDisposalRemovesDeepestCopy(t *testing.T) {
	c, _ := unitCell(t)
	writeUpdateBarrierPG(t, c)
	leaf := updateDepthTestName(c, updateDisposalDepth, "leaf")
	updateHoldCheck(t, os.MkdirAll(filepath.Dir(leaf), 0o700))
	updateHoldCheck(t, os.WriteFile(leaf, []byte("leaf"), 0o600))
	f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, c, updateCopyTestWorking))
	f.fill(t)
	if _, err := os.Lstat(f.copyDir + strings.TrimPrefix(leaf, c.cfg.Root)); err != nil {
		t.Fatalf("the copy lacks its deepest member: %v", err)
	}
	updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
	if err := f.apply(t, update.NextPublishDisposal); err != nil {
		t.Fatalf("the disposal refused the deepest admitted copy: %v", err)
	}
	f.renew(t)
	f.runToTerminal(t, false)
	if _, err := os.Lstat(f.copyDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the deepest copy survived its disposal")
	}
	_, err := os.Lstat(leaf)
	updateHoldCheck(t, err)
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

// The device number of the copy can change with a restart, and the ticket of the
// next holder then differs from the one that a cut left unpublished.
func TestUpdateDisposalPendingTicketOfEarlierDevice(t *testing.T) {
	for _, row := range []string{"complete", "cut_inside_number"} {
		t.Run(row, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
			afterUpdateDisposalRecordEffect = func(name, site string) error {
				if name == updateDisposalName && site == "record-sync" {
					return errUpdateDisposalEffect
				}
				return nil
			}
			t.Cleanup(func() { afterUpdateDisposalRecordEffect = nil })
			if f.apply(t, update.NextPublishDisposal) == nil {
				t.Fatal("fixture did not stop before publishing the ticket")
			}
			afterUpdateDisposalRecordEffect = nil
			root := filepath.Dir(f.copyDir)
			pending := filepath.Join(root, ".pending-"+updateDisposalName)
			var ticket updateDisposalTicket
			if _, err := readUpdateDisposalRecord(t.Context(), pending, &ticket); err != nil || ticket.PG.Inode == 0 {
				t.Fatalf("fixture did not leave a complete ticket: %v", err)
			}
			want := updateDisposalRecordBytes(ticket)
			// The first two digits differ, so a cut behind them differs too.
			device := uint64(987654)
			if strings.HasPrefix(strconv.FormatUint(ticket.Copy.Device, 10), "98") {
				device = 123456
			}
			ticket.Copy.Device, ticket.PG.Device = device, device
			leftover := updateDisposalRecordBytes(ticket)
			if row == "cut_inside_number" {
				at := bytes.Index(leftover, strconv.AppendUint(nil, device, 10))
				if at < 0 {
					t.Fatal("fixture ticket does not name the earlier device")
				}
				leftover = leftover[:at+2]
			}
			updateHoldCheck(t, os.WriteFile(pending, leftover, 0o600))
			f.renew(t)
			if err := f.apply(t, update.NextPublishDisposal); err != nil {
				t.Fatalf("a leftover ticket of an earlier device stopped the disposal: %v", err)
			}
			updateReapAbsent(t, pending)
			updateReapFileUnchanged(t, filepath.Join(root, updateDisposalName), want)
			f.runToTerminal(t, false)
			updateReapAbsent(t, f.copyDir)
		})
	}
}

var unsafeLeftoverForms = []string{"mode", "second_name", "link", "folder"}

// plantUnsafeLeftover puts an empty object at path that is no private file with
// one name, and returns the check that it still stands.
func plantUnsafeLeftover(t *testing.T, path, beside, form string) func() {
	t.Helper()
	switch form {
	case "mode":
		updateHoldCheck(t, os.WriteFile(path, nil, 0o600))
		updateHoldCheck(t, os.Chmod(path, 0o644))
	case "second_name":
		updateHoldCheck(t, os.WriteFile(path, nil, 0o600))
		updateHoldCheck(t, os.Link(path, beside))
	case "link":
		updateHoldCheck(t, os.WriteFile(beside, nil, 0o600))
		updateHoldCheck(t, os.Symlink(beside, path))
	case "folder":
		updateHoldCheck(t, os.Mkdir(path, 0o700))
	default:
		t.Fatalf("unknown unsafe form %q", form)
	}
	before, err := os.Lstat(path)
	updateHoldCheck(t, err)
	return func() {
		t.Helper()
		after, err := os.Lstat(path)
		if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
			t.Fatalf("the unsafe leftover did not stay in place: %v", err)
		}
	}
}

func TestUpdateDisposalUnsafePendingTicket(t *testing.T) {
	for _, form := range unsafeLeftoverForms {
		t.Run(form, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			f.seedCopy(t)
			updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
			root := filepath.Dir(f.copyDir)
			stands := plantUnsafeLeftover(t, filepath.Join(root, ".pending-"+updateDisposalName), filepath.Join(root, "beside"), form)
			if err := f.apply(t, update.NextPublishDisposal); err != errUpdateStoreRecord {
				t.Fatalf("an unsafe leftover returned %v", err)
			}
			stands()
			updateReapAbsent(t, filepath.Join(root, updateDisposalName))
		})
	}
}

// The completion holds only digests, so its leftover is still compared.
func TestUpdateDisposalForeignPendingCompletion(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	f.ticket(t)
	updateHoldCheck(t, f.apply(t, update.NextRemoveCandidate))
	root := filepath.Dir(f.copyDir)
	pending := filepath.Join(root, ".pending-"+updateDisposedName)
	foreign := updateDisposalRecordBytes(updateDisposalCompletion{Ticket: update.Digest([]byte("other ticket"))})
	updateHoldCheck(t, os.WriteFile(pending, foreign, 0o600))
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		updateHoldCheck(t, d.settleUpdateDisposal(update.NextSyncDisposal))
		if d.settleUpdateDisposal(update.NextCompleteDisposal) == nil {
			t.Fatal("a foreign leftover completion was removed")
		}
		return nil
	}))
	updateReapFileUnchanged(t, pending, foreign)
	updateReapAbsent(t, filepath.Join(root, updateDisposedName))
}

func TestUpdatePendingTicketSwappedBetweenLooks(t *testing.T) {
	for _, name := range []string{updateDisposalName, updateMoveTicketName} {
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixture(t, nil)
			root := filepath.Dir(f.copyDir)
			pending := filepath.Join(root, ".pending-"+name)
			updateHoldCheck(t, os.WriteFile(pending, []byte("tick"), 0o600)) // A prefix of the record.
			swapped := false
			err := f.store.withUpdateOperation(t.Context(), f.key, func(parent *os.File, _ updatePreparation) error {
				return f.store.saveUpdatePrivateRecord(t.Context(), parent, name, []byte("ticket"), func() bool {
					if !swapped {
						swapped = true
						updateHoldCheck(t, os.Rename(pending, pending+"-beside"))
						updateHoldCheck(t, os.WriteFile(pending, []byte("other"), 0o600))
					}
					return true
				}, true)
			})
			if !swapped {
				t.Fatalf("the writer refused before its second look: %v", err)
			}
			if raw, readErr := os.ReadFile(pending); readErr != nil || string(raw) != "other" {
				t.Fatal("the removal took a file that it had not looked at")
			}
			if err != errUpdateStoreRecord {
				t.Fatalf("a swapped leftover returned %v", err)
			}
			updateReapAbsent(t, filepath.Join(root, name))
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
			f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, c, 96<<20))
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
	f := newDisposalProjectionFixture(t)
	f.runToTerminal(t, false)
	root := filepath.Dir(f.copyDir)
	f.seedCopy(t)
	t.Run("completed_with_copy", func(t *testing.T) {
		checkUpdateDisposalProjection(t, f, update.NextExact, update.NextDisposalOther)
	})
	updateHoldCheck(t, os.Rename(f.copyDir, filepath.Join(root, "late-copy")))
	updateHoldCheck(t, os.Rename(filepath.Join(root, updateDisposalName), filepath.Join(root, "saved-ticket")))
	t.Run("completion_without_ticket", func(t *testing.T) {
		checkUpdateDisposalProjection(t, f, update.NextExact, update.NextDisposalOther)
	})
}

func newDisposalProjectionFixture(t *testing.T) disposalFixture {
	t.Helper()
	f := newDisposalFixture(t, nil)
	updateHoldCheck(t, os.Remove(f.store.cell.path("journal", "maintenance.json")))
	physicalTestQuiet(t, normalizeTestScope(t, f.store))
	return f
}

func TestUpdateDisposalPassiveProjection(t *testing.T) {
	for _, row := range []struct {
		name, remainder string
		steps           int
		copy            bool
		wantAbort       update.NextProof
		wantDisposal    update.NextDisposal
	}{
		{name: "none", wantAbort: update.NextAbsent, wantDisposal: update.NextNoDisposal},
		{name: "abort", steps: 1, wantAbort: update.NextExact, wantDisposal: update.NextNoDisposal},
		{name: "ticket_with_copy", steps: 2, copy: true, wantAbort: update.NextExact, wantDisposal: update.NextDisposalTicket},
		{name: "ticket_without_copy", steps: 2, wantAbort: update.NextExact, wantDisposal: update.NextDisposalRemoved},
		{name: "removed", steps: 3, copy: true, wantAbort: update.NextExact, wantDisposal: update.NextDisposalRemoved},
		{name: "complete_with_postgres", steps: 4, remainder: updatePGConfigDir, wantAbort: update.NextExact, wantDisposal: update.NextDisposalRemainder},
		{name: "complete_with_postgres_log", steps: 4, remainder: updateProcessLogName, wantAbort: update.NextExact, wantDisposal: update.NextDisposalRemainder},
		{name: "complete", steps: 4, wantAbort: update.NextExact, wantDisposal: update.NextDisposalComplete},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalProjectionFixture(t)
			if row.copy {
				f.seedCopy(t)
			}
			steps := []update.NextStep{update.NextRecordAbort, update.NextPublishDisposal, update.NextRemoveCandidate}
			for _, step := range steps[:min(row.steps, len(steps))] {
				updateHoldCheck(t, f.apply(t, step))
			}
			if row.steps > len(steps) {
				updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
					updateHoldCheck(t, d.settleUpdateDisposal(update.NextSyncDisposal))
					return d.settleUpdateDisposal(update.NextCompleteDisposal)
				}))
			}
			remainder := filepath.Join(filepath.Dir(f.copyDir), row.remainder)
			switch row.remainder {
			case updatePGConfigDir:
				updateHoldCheck(t, os.Mkdir(remainder, 0o700))
			case updateProcessLogName:
				updateHoldCheck(t, os.WriteFile(remainder, nil, 0o600))
			}
			checkUpdateDisposalProjection(t, f, row.wantAbort, row.wantDisposal)
		})
	}
}

func checkUpdateDisposalProjection(t *testing.T, f disposalFixture, wantAbort update.NextProof, wantDisposal update.NextDisposal) {
	t.Helper()
	var effects int
	prior := afterUpdateDisposalRecordEffect
	afterUpdateDisposalRecordEffect = func(string, string) error {
		effects++
		return nil
	}
	defer func() { afterUpdateDisposalRecordEffect = prior }()
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		abort, disposal, err := d.projectUpdateDisposal(nil)
		if abort != wantAbort || disposal != wantDisposal || err != nil {
			t.Fatalf("passive projection = (%d, %q, %v), want (%d, %q, nil)", abort, disposal, err, wantAbort, wantDisposal)
		}
		return nil
	}))
	if effects != 0 {
		t.Fatalf("passive projection made %d record effects", effects)
	}
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		abort, disposal := d.readUpdateDisposal()
		if abort != wantAbort || disposal != wantDisposal {
			t.Fatalf("settling projection = (%d, %q), want (%d, %q)", abort, disposal, wantAbort, wantDisposal)
		}
		return nil
	}))
}

func TestUpdateDisposalPassiveRequiresOwnAbsenceReceipt(t *testing.T) {
	f := newDisposalProjectionFixture(t)
	f.ticket(t)
	updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
		updateHoldCheck(t, d.settleUpdateDisposal(update.NextSyncDisposal))
		if abort, disposal := d.readUpdateDisposal(); abort != update.NextExact || disposal != update.NextDisposalDurable {
			t.Fatalf("settling projection after its own sync = (%d, %q), want durable absence", abort, disposal)
		}
		return nil
	}))
	checkUpdateDisposalProjection(t, f, update.NextExact, update.NextDisposalRemoved)
}

func TestUpdateDisposalProjectionLostHold(t *testing.T) {
	for _, row := range []string{"passive", "settling", "canceled"} {
		t.Run(row, func(t *testing.T) {
			f := newDisposalProjectionFixture(t)
			updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
				if row == "canceled" {
					ctx, cancel := context.WithCancel(d.ctx)
					cancel()
					d.ctx = ctx
				} else {
					source := *d.store.cold
					source.hostSession = updateColdTestHost(func(context.Context, string) error { return os.ErrPermission })
					d.store.cold = &source
				}
				if row == "settling" {
					if abort, disposal := d.readUpdateDisposal(); abort != update.NextOther || disposal != update.NextDisposalOther {
						t.Fatalf("settling projection with lost hold = (%d, %q), want other", abort, disposal)
					}
				} else if abort, disposal, err := d.projectUpdateDisposal(nil); abort != 0 || disposal != "" || err == nil {
					t.Fatalf("passive projection without authority = (%d, %q, %v), want unread with an error", abort, disposal, err)
				}
				return nil
			}))
		})
	}
}

func TestUpdateDisposalSettlingReadSyncFailure(t *testing.T) {
	for _, row := range []struct {
		name      string
		wantAbort update.NextProof
	}{
		{updateAbortName, update.NextOther},
		{updateDisposedName, update.NextExact},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newDisposalProjectionFixture(t)
			f.runToTerminal(t, false)
			t.Cleanup(func() { afterUpdateDisposalRecordEffect = nil })
			var failed bool
			afterUpdateDisposalRecordEffect = func(name, site string) error {
				if name != row.name || site != "directory-sync" {
					return nil
				}
				failed = true
				return os.ErrPermission
			}
			updateHoldCheck(t, f.store.withUpdateDisposal(t.Context(), f.key, func(d *updateDisposalSession) error {
				abort, disposal := d.readUpdateDisposal()
				if !failed || abort != row.wantAbort || disposal != update.NextDisposalOther {
					t.Fatalf("settling projection after sync failure = (%d, %q), want (%d, %q)", abort, disposal, row.wantAbort, update.NextDisposalOther)
				}
				return nil
			}))
		})
	}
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

func TestUpdateDisposalRequiresSourceBytes(t *testing.T) {
	for _, name := range []string{"before_ticket", "new_holder", "after_unlink", "unreadable_relation", "damaged_inventory", "unreadable_inventory", "damaged_inventory_after_ticket"} {
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
			f.fill(t)
			updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
			step := update.NextPublishDisposal
			switch name {
			case "new_holder", "after_unlink", "unreadable_relation", "damaged_inventory_after_ticket":
				updateHoldCheck(t, f.apply(t, update.NextPublishDisposal))
				step = update.NextRemoveCandidate
				if name == "after_unlink" {
					f.cutFirstUnlink(t)
				}
				f.renew(t)
			}
			relation := f.store.cell.path(updateCopyTestRelation)
			inventory := filepath.Join(f.copyDir, checkpointInventoryName)
			switch name {
			case "unreadable_relation":
				// The cold walk can open the relation. It becomes unreadable
				// after that walk, when the fixture measures pg_control.
				tool := filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
				raw, err := os.ReadFile(tool)
				updateHoldCheck(t, err)
				script := string(raw) + "\n/bin/chmod 000 -- " + updateCopyTestRelation + "\n"
				updateHoldCheck(t, os.WriteFile(tool, []byte(script), 0o700))
				t.Cleanup(func() { updateHoldCheck(t, os.Chmod(relation, 0o600)) })
			case "damaged_inventory", "damaged_inventory_after_ticket":
				updateHoldCheck(t, os.WriteFile(inventory, []byte("incomplete"), 0o600))
			case "unreadable_inventory":
				updateHoldCheck(t, os.Chmod(inventory, 0))
				t.Cleanup(func() { updateHoldCheck(t, os.Chmod(inventory, 0o600)) })
				if _, err := os.ReadFile(inventory); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("fixture inventory is readable: %v", err)
				}
			default:
				mutateUpdateWitnessRelation(t, relation)
			}
			before := f.cutMembers(t)
			if err := f.apply(t, step); !errors.Is(err, errUpdateDisposalSource) {
				t.Fatalf("disposal accepted unproved source bytes: %v", err)
			}
			if name == "unreadable_relation" {
				if _, err := os.ReadFile(relation); !errors.Is(err, os.ErrPermission) {
					t.Fatalf("fixture relation is readable: %v", err)
				}
			}
			if !maps.Equal(before, f.cutMembers(t)) {
				t.Fatal("disposal changed the copy or reserve after refusing the source")
			}
			for _, path := range []string{relation, f.copyDir, inventory} {
				_, err := os.Stat(path)
				updateHoldCheck(t, err)
			}
			if step == update.NextPublishDisposal {
				if _, err := os.Lstat(filepath.Join(filepath.Dir(f.copyDir), updateDisposalName)); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("disposal ticket became visible with an unproved source: %v", err)
				}
			}
		})
	}
}

func (f disposalFixture) cutFirstUnlink(t *testing.T) {
	t.Helper()
	afterUpdateDisposalEffect = func(site string) error {
		if site == "unlink" {
			return unix.EIO
		}
		return nil
	}
	defer func() { afterUpdateDisposalEffect = nil }()
	if err := f.apply(t, update.NextRemoveCandidate); !errors.Is(err, errUpdateDisposalEffect) {
		t.Fatalf("first unlink cut returned %v", err)
	}
}

func TestUpdateDisposalIgnoresUnneededSourceChanges(t *testing.T) {
	for _, name := range []string{"file_times", "folder_times", "transient_file", "unfinished", "deep_folder", "copy_gone"} {
		t.Run(name, func(t *testing.T) {
			f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
			switch name {
			case "unfinished", "deep_folder":
				f.seedCopy(t)
			case "copy_gone":
				f.seedCopy(t)
				f.ticket(t)
				updateHoldCheck(t, f.apply(t, update.NextRemoveCandidate))
				f.renew(t)
			default:
				f.fill(t)
			}
			cell := f.store.cell
			change := func() {
				switch name {
				case "file_times":
					now := time.Unix(200, 0)
					updateHoldCheck(t, os.Chtimes(cell.path(updateCopyTestRelation), now, now))
				case "folder_times":
					now := time.Unix(300, 0)
					updateHoldCheck(t, os.Chtimes(cell.path("pg", "base"), now, now))
				case "transient_file":
					path := cell.path("pg", "base", "temporary")
					updateHoldCheck(t, os.WriteFile(path, nil, 0o600))
					updateHoldCheck(t, os.Remove(path))
				case "deep_folder":
					// The admission's depth limit must not become a limit of the abort.
					updateHoldCheck(t, os.MkdirAll(updateDepthTestName(cell, updateDisposalDepth+1, "d"), 0o700))
				default:
					updateHoldCheck(t, os.WriteFile(cell.path(updateCopyTestRelation), []byte("changed relation"), 0o600))
				}
			}
			change()
			if name != "copy_gone" {
				f.ticket(t)
				change()
				f.renew(t)
			}
			f.runToTerminal(t, false)
		})
	}
}

func TestUpdateDisposalDoesNotRecompareBetweenUnlinks(t *testing.T) {
	f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
	f.fill(t)
	f.ticket(t)
	relation := f.store.cell.path(updateCopyTestRelation)
	unlinks := 0
	t.Cleanup(func() { afterUpdateDisposalEffect = nil })
	afterUpdateDisposalEffect = func(site string) error {
		if site == "unlink" {
			unlinks++
			if unlinks <= 2 {
				mutateUpdateWitnessRelation(t, relation)
			}
		}
		return nil
	}
	if err := f.apply(t, update.NextRemoveCandidate); err != nil || unlinks <= 2 {
		t.Fatalf("disposal rechecked relation bytes between unlinks: %v after %d unlinks", err, unlinks)
	}
	f.runToTerminal(t, false)
}

func TestUpdateDisposalAcceptsChangedCandidate(t *testing.T) {
	f := newDisposalFixtureFromCopy(t, completeUpdateWitnessFixture(t))
	publishUpdateWitnessFixture(t, f.updateCopyTestFixture)
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, updateCopyTestRelation), []byte("new transaction"), 0o600))
	updateHoldCheck(t, os.WriteFile(filepath.Join(f.copyDir, "pg", "base", "101"), []byte("new relation"), 0o600))
	if err := f.store.verifyUpdateCopyBytes(t.Context(), f.key, f.witness); err == nil {
		t.Fatal("fixture still matches the cold copy inventory")
	}
	f.runToTerminal(t, false)
}

func TestUpdateDisposalCutsEveryRemovalEffect(t *testing.T) {
	for _, shape := range []string{"unfinished", "complete", "pending_witness", "final_witness"} {
		t.Run(shape, func(t *testing.T) {
			fixture := func(t *testing.T) disposalFixture {
				t.Helper()
				f := newDisposalFixtureFromCopy(t, newUpdateCopyTestFixture(t, nil, updateCopyTestWorking))
				if shape == "unfinished" {
					f.seedCopy(t)
				} else {
					f.fill(t)
				}
				if shape == "pending_witness" || shape == "final_witness" {
					cut := "witness-sync"
					if shape == "final_witness" {
						cut = "witness-directory-sync"
					}
					err := updateCopyTestHooks(func(site string) error {
						if site == cut {
							return unix.EIO
						}
						return nil
					}, nil, func() error {
						_, err := f.store.publishUpdateCopyWitness(t.Context(), f.key, f.witness)
						return err
					})
					if err == nil {
						t.Fatal("witness publication passed its cut")
					}
					witness := updateCopyPendingWitness
					if shape == "final_witness" {
						witness = checkpointWitnessName
					}
					_, err = os.Stat(filepath.Join(f.copyDir, witness))
					updateHoldCheck(t, err)
					f.renew(t)
				}
				f.ticket(t)
				return f
			}
			var effects []string
			trace := func(t *testing.T) {
				f := fixture(t)
				start, err := os.ReadDir(f.copyDir)
				updateHoldCheck(t, err)
				syncedPG := false
				defer func() { afterUpdateDisposalEffect = nil }()
				afterUpdateDisposalEffect = func(site string) error {
					effects = append(effects, site)
					if site == "copy-sync" {
						if _, err := os.Stat(filepath.Join(f.copyDir, "pg")); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("copy synced before its pg folder was gone: %v", err)
						}
						for _, e := range start {
							if e.Name() != "pg" {
								_, err := os.Stat(filepath.Join(f.copyDir, e.Name()))
								updateHoldCheck(t, err)
							}
						}
						syncedPG = true
					}
					if site == "unlink" && shape != "unfinished" {
						inventory := filepath.Join(f.copyDir, checkpointInventoryName)
						if _, err := os.Stat(inventory); errors.Is(err, os.ErrNotExist) {
							if !syncedPG {
								t.Fatal("inventory removed before pg folder deletion was synced")
							}
							remaining, err := os.ReadDir(f.copyDir)
							if !errors.Is(err, os.ErrNotExist) {
								updateHoldCheck(t, err)
								if len(remaining) != 0 {
									t.Fatal("inventory removed before another copy member")
								}
							}
						} else {
							updateHoldCheck(t, err)
						}
					}
					return nil
				}
				f.runToTerminal(t, false)
				if !syncedPG {
					t.Fatal("removal lacked a sync after pg folder deletion")
				}
				for i, effect := range effects {
					if effect == "unlink" && (i+1 == len(effects) || effects[i+1] != "unlink-sync") {
						t.Fatalf("unlink %d did not sync its parent", i)
					}
				}
			}
			t.Run("trace", trace)
			if len(effects) == 0 && !t.Failed() {
				trace(t)
			}
			for cut, site := range effects {
				t.Run(fmt.Sprintf("%02d_%s", cut+1, site), func(t *testing.T) {
					f := fixture(t)
					t.Cleanup(func() { afterUpdateDisposalEffect = nil })
					at := 0
					var interrupted map[string]updateCopyCutMember
					afterUpdateDisposalEffect = func(site string) error {
						if at >= len(effects) || site != effects[at] {
							t.Fatalf("removal effect %d diverged at %s", at+1, site)
						}
						at++
						if at == cut+1 {
							interrupted = f.cutMembers(t)
							return unix.EIO
						}
						return nil
					}
					step := update.NextRemoveCandidate
					if site == "absence-sync" {
						updateHoldCheck(t, f.apply(t, step))
						step = update.NextSyncDisposal
					}
					if err := f.apply(t, step); !errors.Is(err, errUpdateDisposalEffect) || at != cut+1 {
						t.Fatalf("disposal passed its cut at %s: %v after %d effects", site, err, at)
					}
					if !maps.Equal(interrupted, f.cutMembers(t)) {
						t.Fatal("copy or reserve changed after the cut")
					}
					afterUpdateDisposalEffect = nil
					f.renew(t)
					inventory := filepath.Join(f.copyDir, checkpointInventoryName)
					_, pgPresent := interrupted[filepath.Join(f.copyDir, "pg")]
					_, inventoryPresent := interrupted[inventory]
					if !pgPresent && inventoryPresent {
						first := true
						afterUpdateDisposalEffect = func(site string) error {
							if first && site != "copy-sync" {
								t.Fatal("new holder deleted from copy before syncing the absent pg folder")
							}
							first = false
							return nil
						}
					}
					f.runToTerminal(t, false)
					if _, err := os.Stat(f.copyDir); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("copy survived recovery: %v", err)
					}
				})
			}
		})
	}
}

func TestUpdateDisposalStopsAtFenceChangeBetweenUnlinks(t *testing.T) {
	f := newDisposalFixtureFromCopy(t, completeUpdateWitnessFixture(t))
	f.ticket(t)
	prep, _, err := f.store.readUpdatePreparationSet(t.Context(), filepath.Dir(f.copyDir))
	updateHoldCheck(t, err)
	prep.Fence.Since = prep.Fence.Since.Add(time.Second)
	t.Cleanup(func() { afterUpdateDisposalEffect = nil })
	unlinks := 0
	afterUpdateDisposalEffect = func(site string) error {
		if site == "unlink" {
			unlinks++
			if unlinks == 1 {
				return writeAtomic(f.store.cell.path("journal", "maintenance.json"), prep.Fence, nil)
			}
		}
		return nil
	}
	if err := f.apply(t, update.NextRemoveCandidate); err == nil || unlinks != 1 {
		t.Fatalf("disposal passed a changed fence: %v after %d unlinks", err, unlinks)
	}
	_, err = os.Stat(filepath.Join(f.copyDir, checkpointInventoryName))
	updateHoldCheck(t, err)
}

func TestUpdateDisposalReopensAbsenceAfterSync(t *testing.T) {
	f := newDisposalFixture(t, nil)
	f.seedCopy(t)
	f.ticket(t)
	updateHoldCheck(t, f.apply(t, update.NextRemoveCandidate))
	t.Cleanup(func() { afterUpdateDisposalEffect = nil })
	afterUpdateDisposalEffect = func(site string) error {
		if site == "absence-sync" {
			return os.Mkdir(f.copyDir, 0o700)
		}
		return nil
	}
	if err := f.apply(t, update.NextSyncDisposal); !errors.Is(err, errUpdateDisposalBoundary) {
		t.Fatalf("absence sync accepted a reappeared copy: %v", err)
	}
}

func TestUpdateDisposalStopsWhenHostHoldIsLost(t *testing.T) {
	f := newDisposalFixtureFromCopy(t, completeUpdateWitnessFixture(t))
	f.ticket(t)
	t.Cleanup(func() { afterUpdateDisposalEffect = nil })
	var atLoss map[string]updateCopyCutMember
	advanced := false
	afterUpdateDisposalEffect = func(site string) error {
		if atLoss != nil {
			advanced = true
		} else if site == "unlink" {
			atLoss = f.cutMembers(t)
			updateHoldCheck(t, f.host.Close())
		}
		return nil
	}
	if err := f.apply(t, update.NextRemoveCandidate); err == nil || atLoss == nil || advanced {
		t.Fatalf("disposal advanced after losing host hold: %v", err)
	}
	if !maps.Equal(atLoss, f.cutMembers(t)) {
		t.Fatal("copy or reserve changed after the host hold was lost")
	}
}

func TestUpdateDisposalStopsWhenCopyPGMoves(t *testing.T) {
	f := newDisposalFixtureFromCopy(t, completeUpdateWitnessFixture(t))
	f.ticket(t)
	moved := f
	moved.copyDir = filepath.Join(filepath.Dir(f.copyDir), "moved-pg")
	t.Cleanup(func() { afterUpdateDisposalEffect = nil })
	var atMove map[string]updateCopyCutMember
	unlinks := 0
	afterUpdateDisposalEffect = func(site string) error {
		if site == "unlink" {
			unlinks++
			if unlinks == 1 {
				updateHoldCheck(t, os.Rename(filepath.Join(f.copyDir, "pg"), moved.copyDir))
				atMove = moved.cutMembers(t)
				updateHoldCheck(t, os.Mkdir(filepath.Join(f.copyDir, "pg"), 0o700))
			}
		}
		return nil
	}
	if err := f.apply(t, update.NextRemoveCandidate); err == nil || unlinks != 1 {
		t.Fatalf("disposal accepted a replaced pg: %v after %d unlinks", err, unlinks)
	}
	if !maps.Equal(atMove, moved.cutMembers(t)) {
		t.Fatal("disposal changed members under pg after it moved outside the copy")
	}
}

func TestUpdateDisposalChecksFallbackControl(t *testing.T) {
	for _, row := range []struct{ name, before, changed string }{
		{"wrong_system", "7161146583039329445", "7161146583039329446"},
		{"dirty_database", "Database cluster state: shut down", "Database cluster state: in production"},
	} {
		for _, phase := range []string{"ticket", "removal"} {
			t.Run(row.name+"/"+phase, func(t *testing.T) {
				f := newDisposalFixture(t, nil)
				f.seedCopy(t)
				step := update.NextPublishDisposal
				if phase == "ticket" {
					updateHoldCheck(t, f.apply(t, update.NextRecordAbort))
				} else {
					f.ticket(t)
					f.renew(t)
					step = update.NextRemoveCandidate
				}
				tool := filepath.Join(f.store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
				raw, err := os.ReadFile(tool)
				updateHoldCheck(t, err)
				changed := strings.Replace(string(raw), row.before, row.changed, 1)
				if changed == string(raw) {
					t.Fatal("fixture did not change the reported control value")
				}
				updateHoldCheck(t, os.WriteFile(tool, []byte(changed), 0o700))
				if err := f.apply(t, step); !errors.Is(err, errUpdateDisposalSource) {
					t.Fatalf("fallback accepted an unproved system or shutdown: %v", err)
				}
				_, err = os.Stat(filepath.Join(f.copyDir, "pg", "unlisted-file"))
				updateHoldCheck(t, err)
			})
		}
	}
}
