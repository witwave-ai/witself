//go:build windows

package localcell

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"golang.org/x/sys/windows"
)

// windowsBasicTimes is FILE_BASIC_INFO; a zero time or attribute is left as it is.
type windowsBasicTimes struct {
	creation, access, write, change int64
	attributes, _                   uint32
}

// Each row plants one fault at one stage: before the repair, after the root is
// held, or after the parse with every hold taken. None may cut or report status.
func TestRepairCheckpointJournalWindowsBinding(t *testing.T) {
	wire := windowsHintCommand(t)
	ioClass, layout := "local_checkpoint_operation_failed", "local_cell_layout_refused"
	for _, tc := range []struct{ name, stage, class, failure string }{
		{"alias", "prepare", layout, "repair accepted an aliased journal"}, {"owner-alias", "prepare", layout, "repair bypassed the ownership gate"},
		{"open-writer", "prepare", ioClass, "repair truncated beside an open writer"}, {"mapped-view", "prepare", ioClass, "repair truncated beside a mapped view"},
		{"read-only", "prepare", ioClass, "repair modified a protected object"},
		{"junction-dir", "hold", layout, "repair accepted a reparse journal"}, {"symlink-file", "hold", layout, "repair accepted a reparse journal"},
		{"journal-file", "hold", ioClass, "a journal/ that is not a directory was treated as absence"},
		{"journal-dir", "hold", layout, "repair accepted a directory as the journal"},
		{"absent-dir-owner-alias", "hold", layout, "failed metadata was treated as absence"},
		{"absent-cancelled", "hold", "local_checkpoint_interrupted", "cancelled repair reported absence"},
		{"owner-replaced", "validated", ioClass, "repair accepted a different journal"}, {"privacy", "validated", layout, "repair accepted a shared journal"},
		{"seek", "validated", ioClass, "repair trusted a parse that did not end at the observed size"},
		{"size", "validated", ioClass, "repair trusted a journal whose size moved"},
		{"change-time", "validated", ioClass, "repair trusted a journal whose change time moved"},
		{"write-time", "validated", ioClass, "repair trusted a journal whose write time moved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _ := checkpointFixture(t, "legacy", false)
			c, outside := f.cell, filepath.Join(testPrivateRoot(t), "other")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			log, expect, stages := c.path(repairLog), string(f.prefix)+"{", ""
			repairSeed(t, c, expect)
			var release func() error
			setup := func(err error) { t.Helper(); drillAssert(t, err == nil, "cannot prepare binding fixture") }
			c.beforeJournalSettlement = func(stage string, held *os.File) {
				if stages += stage + " "; stage != tc.stage {
					return
				}
				switch tc.name {
				case "alias":
					setup(os.Link(log, outside))
				case "owner-alias":
					setup(os.Link(c.path(".owner.lock"), outside))
				case "absent-dir-owner-alias": // only the absence path's own proof can refuse
					setup(os.RemoveAll(c.path("journal")))
					setup(os.Link(c.path(".owner.lock"), outside))
				case "absent-cancelled": // the absence is seen with the context already ended
					setup(os.RemoveAll(c.path("journal")))
					cancel()
				case "journal-file": // a private regular file where journal/ was
					setup(errors.Join(os.Rename(c.path("journal"), c.path("journal.saved")), testWriteFile(c.path("journal"), nil, 0o600)))
					log = c.path("journal.saved", "operations.jsonl")
				case "journal-dir": // a private directory where the journal was
					setup(errors.Join(os.Rename(log, log+".saved"), testMkdir(log, 0o700)))
					log += ".saved"
				case "open-writer":
					writer, err := runtimeconfig.WindowsPrivateOpenFile(log, os.O_WRONLY|os.O_APPEND)
					setup(err)
					t.Cleanup(func() { _ = writer.Close() })
				case "mapped-view": // a writable view outlives its file and mapping handles
					name, err := windows.UTF16PtrFromString(log)
					setup(err)
					file, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
					setup(err)
					mapping, err := windows.CreateFileMapping(file, nil, windows.PAGE_READWRITE, 0, 0, nil)
					setup(errors.Join(err, windows.CloseHandle(file)))
					view, err := windows.MapViewOfFile(mapping, windows.FILE_MAP_WRITE, 0, 0, 0)
					setup(errors.Join(err, windows.CloseHandle(mapping)))
					release = func() error { return windows.UnmapViewOfFile(view) }
				case "read-only":
					name, err := windows.UTF16PtrFromString(log)
					setup(errors.Join(err, windows.SetFileAttributes(name, windows.FILE_ATTRIBUTE_READONLY)))
					release = func() error { return windows.SetFileAttributes(name, windows.FILE_ATTRIBUTE_NORMAL) }
				case "junction-dir":
					setup(os.Rename(c.path("journal"), c.path("journal.saved")))
					createTestJunction(t, c.path("journal"), c.path("journal.saved"))
					log = c.path("journal.saved", "operations.jsonl")
				case "symlink-file":
					setup(os.Rename(log, log+".saved"))
					if err := os.Symlink(log+".saved", log); errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
						t.Skip("LC-S2-PW3: Windows symlink fixture privileges unavailable")
					} else {
						setup(err)
					}
					log += ".saved"
				case "owner-replaced": // the held lock keeps its one link under another name
					setup(errors.Join(os.Rename(c.path(".owner.lock"), outside), testWriteFile(c.path(".owner.lock"), nil, 0o600)))
				case "privacy":
					setTestDACL(t, log, "(A;;FR;;;WD)", false, false)
				case "seek":
					_, err := held.Seek(0, io.SeekStart)
					setup(err)
				case "size", "change-time", "write-time": // exactly one property moves; the bytes read stay the same
					observed, err := runtimeconfig.WindowsPrivateIdentity(held)
					setup(err)
					times := windowsBasicTimes{write: observed.WriteTime, change: observed.ChangeTime}
					switch tc.name {
					case "size":
						setup(held.Truncate(observed.Size + 1))
						expect += "\x00"
					case "change-time":
						times.change++
					case "write-time":
						times.write++
					}
					setup(windows.SetFileInformationByHandle(windows.Handle(held.Fd()), windows.FileBasicInfo, (*byte)(unsafe.Pointer(&times)), uint32(unsafe.Sizeof(times))))
					now, err := runtimeconfig.WindowsPrivateIdentity(held)
					setup(err)
					drillAssert(t, (now.Size != observed.Size) == (tc.name == "size") && (now.ChangeTime != observed.ChangeTime) == (tc.name == "change-time") &&
						(now.WriteTime != observed.WriteTime) == (tc.name == "write-time"), "cannot move exactly one journal property")
				}
			}
			c.beforeJournalSettlement("prepare", nil)
			if release != nil {
				t.Cleanup(func() {
					if release != nil {
						_ = release()
					}
				})
				before := checkpointInspectInventory(t, c)
				wire(t, c.cfg.Root, "installed", true)
				obs, err := c.Inspect(ctx)
				if err != nil || obs.CheckpointListing != "listed" {
					t.Fatal("inspect changed native path or sharing behavior")
				}
				if !obs.CheckpointJournalRepairSuggested {
					t.Fatal("inspect predicted a successful Windows repair hold")
				}
				if !maps.Equal(before, checkpointInspectInventory(t, c)) {
					t.Fatal("inspect changed the checkpoint root")
				}
			}
			status, err := c.RepairCheckpointJournal(ctx)
			drillAssert(t, err != nil, tc.failure)
			repairDiagnostic(t, err, tc.class, "repair diagnostic class changed")
			drillAssert(t, status == "", "repair reported status on failure")
			drillAssert(t, tc.stage != "prepare" || !strings.Contains(stages, "validated"), "repair parsed a journal it had not bound")
			if _, err := os.Lstat(c.path("journal")); strings.HasPrefix(tc.name, "absent-") {
				drillAssert(t, errors.Is(err, os.ErrNotExist), "absence refusal created a journal")
				return
			}
			assertFileBytes(t, log, []byte(expect), "refusal changed journal bytes")
			if release != nil {
				setup(release())
				release = nil
				wire(t, c.cfg.Root, "installed", true)
				c.beforeJournalSettlement = nil
				if status, err := c.RepairCheckpointJournal(ctx); err != nil || status != CheckpointJournalTailDiscarded {
					t.Fatal("repair did not recheck the observed cell")
				}
			}
		})
	}
}

// While the repair holds the journal, the cell's own writer cannot open it,
// nothing can rename, replace or remove it, and a reader still opens it. After
// the repair, repaired or refused, journal/ and the root can be renamed: with
// the collector off no finalizer can close a leaked hold, only the repair's own.
func TestRepairCheckpointJournalWindowsHold(t *testing.T) {
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	for _, row := range []string{"repaired", "refused"} {
		t.Run(row, func(t *testing.T) {
			f, _ := checkpointFixture(t, "legacy", false)
			c := f.cell
			log, other, torn := c.path(repairLog), c.path("journal", "other.jsonl"), string(f.prefix)+"{"
			repairSeed(t, c, torn)
			drillAssert(t, testWriteFile(other, f.prefix, 0o600) == nil, "cannot prepare hold fixture")
			c.beforeJournalSettlement = func(stage string, held *os.File) {
				if stage != "validated" {
					return
				}
				writer, err := openRegularWriter(t.Context(), log, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600, errors.New("irregular"), errors.New("failed"))
				if err == nil {
					_ = writer.Close()
				}
				drillAssert(t, err != nil, "repair admitted a concurrent writer")
				drillAssert(t, os.Rename(log, log+".moved") != nil, "repair let the journal be renamed")
				drillAssert(t, os.Rename(other, log) != nil, "repair let the journal be replaced")
				drillAssert(t, os.Remove(log) != nil, "repair let the journal be removed")
				reader, err := openPrivateReader(t.Context(), log)
				drillAssert(t, err == nil && reader.Close() == nil, "repair refused a reader during its hold")
				if row == "refused" {
					_, err := held.Seek(0, io.SeekStart)
					drillAssert(t, err == nil, "cannot prepare hold fixture")
				}
			}
			status, err := c.RepairCheckpointJournal(t.Context())
			if row == "refused" {
				drillAssert(t, err != nil, "repair trusted a parse that did not end at the observed size")
				repairDiagnostic(t, err, "local_checkpoint_operation_failed", "repair diagnostic class changed")
				drillAssert(t, status == "", "repair reported status on failure")
				assertFileBytes(t, log, []byte(torn), "refusal changed journal bytes")
			} else {
				drillAssert(t, err == nil && status == CheckpointJournalTailDiscarded, "eligible repair status changed")
				assertFileBytes(t, log, f.prefix, "repair changed a validated byte")
			}
			for _, kept := range []struct{ name, failure string }{{c.path("journal"), "a repair left journal/ held"}, {c.cfg.Root, "a repair left the cell root held"}} {
				drillAssert(t, os.Rename(kept.name, kept.name+".moved") == nil && os.Rename(kept.name+".moved", kept.name) == nil, kept.failure)
			}
		})
	}
}

// A root named in another letter case is admitted, as the released verbs admit
// it. One named by its 8.3 short name is refused as noncanonical, although the
// released verbs admit it: the departure the design names.
func TestRepairCheckpointJournalWindowsRootSpelling(t *testing.T) {
	wire := windowsHintCommand(t)
	for _, spelling := range []string{"own", "case", "short", "subst", "second-letter"} {
		t.Run(spelling, func(t *testing.T) {
			f, _ := checkpointFixture(t, "legacy", false)
			root, prefix := f.cell.cfg.Root, string(f.prefix)
			repairSeed(t, f.cell, prefix+"{")
			configured := filepath.Join(filepath.Dir(root), strings.ToUpper(filepath.Base(root)))
			if spelling == "own" {
				configured = root
			}
			if spelling == "subst" || spelling == "second-letter" {
				// The owner can supply an existing spelling of the temp directory.
				// Prove the newly made cell is the same object before using that path.
				subst := os.Getenv("WITSELF_TEST_CHECKPOINT_SUBST_TEMP")
				alias := subst
				if spelling == "second-letter" {
					alias = os.Getenv("WITSELF_TEST_CHECKPOINT_SECOND_DRIVE_TEMP")
					if subst != "" && alias != "" && strings.EqualFold(filepath.VolumeName(subst), filepath.VolumeName(alias)) {
						_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: the second drive letter must differ from the substituted drive\n", t.Name())
						return
					}
				}
				if alias == "" {
					_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no owner-supplied alternate drive for the test temp directory\n", t.Name())
					return
				}
				rel, err := filepath.Rel(os.TempDir(), root)
				if err != nil || !filepath.IsLocal(rel) || !filepath.IsAbs(alias) || strings.EqualFold(filepath.VolumeName(alias), filepath.VolumeName(root)) {
					t.Fatal("cannot prepare root spelling fixture")
				}
				configured = filepath.Join(alias, rel)
				original, err := os.Stat(root)
				other, aliasErr := os.Stat(configured)
				if err != nil || aliasErr != nil || !os.SameFile(original, other) {
					t.Fatal("cannot prepare root spelling fixture")
				}
			}
			if spelling == "short" {
				long, buffer := root+"-with-a-long-name", make([]uint16, windows.MAX_LONG_PATH)
				pointer, err := windows.UTF16PtrFromString(long)
				drillAssert(t, err == nil && os.Rename(root, long) == nil, "cannot prepare root spelling fixture")
				n, err := windows.GetShortPathName(pointer, &buffer[0], uint32(len(buffer)))
				drillAssert(t, err == nil && n > 0 && n < uint32(len(buffer)), "cannot prepare root spelling fixture")
				root, configured = long, filepath.Join(filepath.Dir(long), filepath.Base(windows.UTF16ToString(buffer[:n])))
				if strings.EqualFold(filepath.Base(configured), filepath.Base(long)) {
					_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: this volume gives the root no 8.3 short name\n", t.Name())
					return
				}
			}
			cfg := f.cell.cfg
			cfg.Root = configured
			c, err := New(cfg)
			drillAssert(t, err == nil && filepath.Base(c.cfg.Root) == filepath.Base(configured), "cannot prepare root spelling fixture")
			wire(t, configured, "installed", true)
			obs, err := c.Inspect(t.Context())
			if err != nil || obs.CheckpointListing != "listed" {
				t.Fatal("inspect changed native path or sharing behavior")
			}
			if !obs.CheckpointJournalRepairSuggested {
				t.Fatal("inspect predicted a successful Windows repair hold")
			}
			progress, err := c.readJournal(t.Context())
			drillAssert(t, err == nil, "cannot read journal under admitted root spelling")
			drillAssert(t, c.syncCheckpointJournalPrefix(t.Context(), progress) == nil, "barrier refused an admitted root spelling")
			status, err := c.RepairCheckpointJournal(t.Context())
			log := filepath.Join(root, "journal", "operations.jsonl")
			if spelling == "own" || spelling == "case" {
				drillAssert(t, err == nil && status == CheckpointJournalTailDiscarded, "repair refused a root the released verbs admit")
				assertFileBytes(t, log, []byte(prefix), "repair changed a validated byte")
				return
			}
			repairDiagnostic(t, err, "local_checkpoint_operation_failed", "repair accepted a noncanonical root")
			drillAssert(t, status == "", "repair reported status on failure")
			assertFileBytes(t, log, []byte(prefix+"{"), "refusal changed journal bytes")
			cfg.Root = root
			wire(t, root, "installed", true)
			own, err := New(cfg)
			if err != nil {
				t.Fatal("cannot prepare root spelling fixture")
			}
			if status, err := own.RepairCheckpointJournal(t.Context()); err != nil || status != CheckpointJournalTailDiscarded {
				t.Fatal("repair did not recheck the observed cell")
			}
		})
	}
}

// Windows flushes no directory: the production directory step returns before it
// touches the root it is given, so even a closed one succeeds.
func TestRepairCheckpointJournalWindowsNoDirectorySync(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	drillAssert(t, err == nil && root.Close() == nil, "cannot prepare directory fixture")
	drillAssert(t, syncCheckpointRoot(root) == nil, "Windows flushed a journal directory")
}

type repairBarrierPath struct {
	name, data       string
	cleanup          bool
	flushes, appends int
	prefix           int // the barrier's own flushes, apart from the discard's and the retained resync's
}

func TestRepairJournalBarrierEmptyManifestCleanup(t *testing.T) {
	repairBarrierPath{"read-only", "", true, 0, 0, 0}.check(t)
}

func TestRepairJournalBarrierPaths(t *testing.T) {
	start := func(op string) string { return repairRecord(t, op, "operation", "started") }
	completed := start("remove") + repairRecord(t, "remove", "operation", "done")
	for _, row := range []repairBarrierPath{
		{"none", completed, false, 0, 0, 0}, {"start", start("start"), false, 1, 3, 1}, {"stop", start("stop"), false, 1, 3, 1},
		{"remove", start("remove"), false, 1, 3, 1}, {"empty", "", true, 1, 0, 1}, {"nonempty", completed, true, 2, 0, 1},
		{"torn", "{", true, 2, 0, 1}, {"torn-read-only", "{", true, 1, 0, 0}, {"deny-no-append", "", true, 0, 0, 0},
		{"decision", "", true, 1, 4, 1}, // includes the interposed writer
	} {
		t.Run(row.name, row.check)
	}
}

func (row repairBarrierPath) check(t *testing.T) {
	var c *Cell
	if row.cleanup {
		c = writerRetainedCleanup(t)
	} else {
		c, _ = unitCell(t)
	}
	repairSeed(t, c, row.data)
	path, trace := c.path(repairLog), traceBarrier(t, c)
	file, prefix := syncFile, 0
	t.Cleanup(func() { syncFile = file })
	syncFile = func(f *os.File) error {
		if f.Name() == "private flush" {
			prefix++
		}
		return file(f)
	}
	readOnly := func() {
		drillAssert(t, os.Chmod(path, 0400) == nil, "cannot mark the empty fixture journal read-only")
		t.Cleanup(func() { _ = os.Chmod(path, 0600) })
	}
	switch row.name {
	case "read-only":
		readOnly()
	case "deny-no-append":
		denyJournalWrites(t, c)
	case "torn-read-only":
		barrier := runWindowsJournalBarrier
		t.Cleanup(func() { runWindowsJournalBarrier = barrier })
		runWindowsJournalBarrier = func(c *Cell, ctx context.Context, p journalProgress) error {
			assertFileBytes(t, path, nil, "Repair reached the barrier before the discard")
			readOnly()
			return barrier(c, ctx, p)
		}
	case "decision":
		c.cfg.Failpoint = func(_, step string) error {
			if step == "removal_retained" {
				drillAssert(t, slices.Equal(trace.events, []string{"file"}), "Repair missed the flush before the second journal read")
				return c.journal(t.Context(), "remove", "operation", "started")
			}
			return nil
		}
	}
	drillAssert(t, c.Repair(t.Context()) == nil, "Repair refused an admitted journal")
	if row.name == "torn-read-only" {
		info, err := os.Stat(path)
		drillAssert(t, err == nil && info.Mode()&0200 == 0, "Repair skipped the protected post-discard boundary")
	}
	flushes := slices.DeleteFunc(slices.Clone(trace.events), func(event string) bool { return event == "append" })
	drillAssert(t, slices.Equal(flushes, slices.Repeat(barrierStages, row.flushes)), "Repair made the wrong number of journal flushes")
	drillAssert(t, slices.Equal(trace.events[:len(flushes)], flushes), "Repair flushed the prefix after an append")
	drillAssert(t, len(trace.events)-len(flushes) == row.appends, "Repair made the wrong number of journal appends")
	drillAssert(t, prefix == row.prefix, "Repair made the wrong number of barrier flushes")
	if row.appends == 0 {
		assertFileBytes(t, path, []byte(strings.TrimSuffix(row.data, "{")), "Repair changed the validated journal bytes")
	}
	m, err := readManifest(t.Context(), c.cfg.Root)
	drillAssert(t, err == nil && m != nil && m.Cleanup == nil, "manifest-only cleanup left its checkpoint")
}

func TestCheckpointInspectJournalHintWindowsPendingPID(t *testing.T) {
	wire := windowsHintCommand(t)
	f, _ := checkpointFixture(t, "legacy", false)
	c := f.cell
	repairSeed(t, c, "{")
	record := signalSafetyChild(t)
	// Pin the dead process object until both reads complete so its PID cannot be recycled.
	held, alive, err := openVerifiedWindowsProcess(record, windows.PROCESS_TERMINATE)
	if err != nil || !alive {
		t.Fatal("cannot retain partial postmaster witness")
	}
	defer func() { _ = windows.CloseHandle(held) }()
	if windows.TerminateProcess(held, 0) != nil {
		t.Fatal("cannot simulate postmaster crash")
	}
	assertWindowsProcessExited(t, held)
	record.Root, record.Component, record.LaunchPending = c.cfg.Root, "postgres", true
	if writeAtomic(c.path("run", "postgres.json"), record, nil) != nil {
		t.Fatal("cannot publish partial postmaster crash state")
	}
	for _, part := range []string{"absent", "partial"} {
		t.Run(part, func(t *testing.T) {
			if part == "partial" {
				if testWriteFile(c.path("pg", "postmaster.pid"), []byte(fmt.Sprint(record.PID)[:1]), 0600) != nil {
					t.Fatal("cannot publish partial postmaster crash state")
				}
			}
			if pid, err := c.postmaster(t.Context()); err != nil || pid != 0 {
				t.Fatal("inspect changed native path or sharing behavior")
			}
			wire(t, c.cfg.Root, "installed", part == "absent")
			obs := checkpointInspectState(t, c, "listed")
			if obs.Processes["postgres"] != (ProcessState{PID: record.PID}) {
				t.Fatal("inspect changed native path or sharing behavior")
			}
			if obs.CheckpointJournalRepairSuggested != (part == "absent") {
				t.Fatal("inspect lost the observed postmaster file")
			}
		})
	}
}

func TestLocalCheckpointInspectJournalHintWindows(t *testing.T) {
	wire := windowsHintCommand(t)
	const shared = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	const ioClass = "local_checkpoint_operation_failed"
	for _, row := range []struct {
		name, listing, class string
		access, share        uint32
	}{
		{"writer", "listed", ioClass, windows.GENERIC_WRITE, shared},
		{"appender", "listed", ioClass, windows.FILE_APPEND_DATA, shared},
		{"reader-denies-write", "listed", ioClass, windows.GENERIC_READ, windows.FILE_SHARE_READ},
		{"deleter", "", ioClass, windows.DELETE, shared},
		{"reader-denies-read", "", ioClass, windows.GENERIC_READ, shared &^ windows.FILE_SHARE_READ},
		{"changed-dacl", "", ioClass, 0, 0}, {"reparse", "", ioClass, 0, 0},
		{".owner.lock", "busy", "local_cell_locked", 0, 0}, {"run/operation.lock", "busy", "local_cell_locked", 0, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := locklessDirs(t, locklessRoot(t), "journal", "run")
			locklessLock(t, c, ".owner.lock", false)
			locklessLock(t, c, "run/operation.lock", false)
			log := c.path(repairLog)
			repairSeed(t, c, "{")
			before := checkpointInspectInventory(t, c)
			t.Run("held", func(t *testing.T) {
				switch row.name {
				case ".owner.lock", "run/operation.lock":
					locklessLock(t, c, row.name, true)
				case "changed-dacl":
					setTestDACL(t, log, "(A;;FR;;;WD)", false, false)
					t.Cleanup(func() { setTestDACL(t, log, "", false, false) })
				case "reparse":
					link := c.path("fixture-junction")
					createTestJunction(t, link, c.path("journal"))
					t.Cleanup(func() { _ = os.Remove(link) })
				default:
					name, err := windows.UTF16PtrFromString(log)
					if err != nil {
						t.Fatal("cannot prepare the journal sharing fixture")
					}
					h, err := windows.CreateFile(name, row.access, row.share, nil, windows.OPEN_EXISTING, 0, 0)
					if err != nil {
						t.Fatal("cannot hold the journal")
					}
					t.Cleanup(func() { _ = windows.CloseHandle(h) })
				}
				wire(t, c.cfg.Root, row.listing, row.listing == "listed")
				obs, err := c.Inspect(t.Context())
				if obs.CheckpointListing != row.listing || (err != nil) != (row.listing == "") {
					t.Fatal("inspect changed native path or sharing behavior")
				}
				if err != nil && ClassifyCheckpointFailure(err).Class != row.class {
					t.Fatal("inspect changed a released read refusal")
				}
				if obs.CheckpointJournalRepairSuggested != (row.listing == "listed") {
					t.Fatal("inspect predicted a successful Windows repair hold")
				}
				if _, err := c.RepairCheckpointJournal(t.Context()); ClassifyCheckpointFailure(err).Class != row.class {
					t.Fatal("repair did not recheck the observed cell")
				}
			})
			if !maps.Equal(before, checkpointInspectInventory(t, c)) {
				t.Fatal("inspect changed the checkpoint root")
			}
			wire(t, c.cfg.Root, "listed", true)
			if status, err := c.RepairCheckpointJournal(t.Context()); err != nil || status != CheckpointJournalTailDiscarded {
				t.Fatal("repair did not recheck the observed cell")
			}
		})
	}
}

// Both executables inspect the same native spelling and live fixture, before
// releasing the handle or touching the journal. Only the parent is optional.
func windowsHintCommand(t *testing.T) func(*testing.T, string, string, bool) {
	t.Helper()
	exe := os.Getenv("WITSELF_INSTALLED_COMMAND_ACCEPTANCE_BINARY")
	if exe == "" {
		exe = filepath.Join(t.TempDir(), "witself.exe")
		build := exec.CommandContext(t.Context(), "go", "build", "-o", exe, "../../cmd/witself")
		build.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
		if build.Run() != nil {
			t.Fatal("cannot build the Windows checkpoint command")
		}
	}
	parent := os.Getenv("WITSELF_TEST_CHECKPOINT_PARENT_CLI")
	if !filepath.IsAbs(exe) || (parent != "" && !filepath.IsAbs(parent)) {
		t.Fatal("expected absolute Windows checkpoint executable paths")
	}
	const trailer = `,"verification":"not_performed","notice":"Checkpoint journal history may remain, including after purged-root delete; another purge does not prune it. Older readers may refuse that history; downgrade compatibility is unsupported."`
	const pair = `,"next_action":"repair_checkpoint_journal","next_command":"witself local checkpoint repair-journal --checkpoint-mode=cold-v1 --root=ABSOLUTE_PATH --confirm=discard-tail"`
	return func(t *testing.T, root, listing string, hint bool) {
		t.Helper()
		var identity string
		if listing == "installed" {
			identity = `,"installation_id":"lc_test"`
		}
		base := `{"operation":"inspect","outcome":"succeeded","after":{"status":"listed"` + identity + `,"count":0,"unknown_count":0}`
		wantExit := 0
		switch listing {
		case "busy":
			base, wantExit = `{"operation":"inspect","outcome":"refused","after":{"status":"busy"}`, 1
		case "":
			const failure = `"failure":{"class":"local_checkpoint_operation_failed","cleanup_incomplete":false}`
			base, wantExit = `{"operation":"inspect","outcome":"refused",`+failure+`,"after":{"status":"unavailable",`+failure+`}`, 1
		}
		for index, binary := range []string{exe, parent} {
			if binary == "" {
				continue
			}
			home := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			child := exec.CommandContext(ctx, binary, "local", "checkpoint", "inspect", "--checkpoint-mode=cold-v1", "--root="+root)
			child.Env = []string{"HOME=" + home, "USERPROFILE=" + home, "XDG_CONFIG_HOME=" + home, "WITSELF_HOME=" + home, "DSH_HOME=" + home, "PATH=" + home}
			var stderr bytes.Buffer
			child.Stderr = &stderr
			raw, err := child.Output()
			cancel()
			var exit *exec.ExitError
			if err != nil && !errors.As(err, &exit) {
				t.Fatal("cannot run the Windows checkpoint command")
			}
			if child.ProcessState.ExitCode() != wantExit {
				t.Fatal("checkpoint exit status changed")
			}
			if stderr.Len() != 0 {
				t.Fatal("checkpoint stderr changed")
			}
			want := base + trailer
			if index == 0 && hint {
				want += pair
			}
			if string(raw) != want+"}\n" {
				t.Fatal("inspect changed native path or sharing behavior")
			}
		}
	}
}
