package localcell

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	updateHoldOwnerFile = ".owner.lock"
	updateHoldRunFile   = "run/operation.lock"
	updateHoldHostFile  = ".service-host.lock"
	updateHoldMarker    = ".witself-installation.json"
)

func updateHoldCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func updateHoldCell(t *testing.T, artifacts ...string) *Cell {
	t.Helper()
	cell, err := New(Config{Root: filepath.Join(testPrivateRoot(t), "cell")})
	updateHoldCheck(t, err)
	for _, name := range artifacts {
		switch name {
		case ".", "run", "logs":
			updateHoldCheck(t, os.Mkdir(cell.path(name), 0o700))
		default:
			updateHoldCheck(t, os.WriteFile(cell.path(name), []byte("fixture "+name), 0o600))
		}
	}
	return cell
}

func updateHoldPairFixture(t *testing.T, extra ...string) *Cell {
	t.Helper()
	return updateHoldCell(t, append([]string{".", "run", updateHoldOwnerFile, updateHoldRunFile}, extra...)...)
}

type updateHoldTreeEntry struct {
	mode  fs.FileMode
	data  string
	ctime syscall.Timespec
	mtime syscall.Timespec
}

func updateHoldTree(t *testing.T, cell *Cell) map[string]updateHoldTreeEntry {
	t.Helper()
	root := filepath.Dir(cell.cfg.Root)
	snapshot := make(map[string]updateHoldTreeEntry)
	updateHoldCheck(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		item := updateHoldTreeEntry{mode: info.Mode()}
		switch {
		case info.IsDir():
			stat := info.Sys().(*syscall.Stat_t)
			item.ctime, item.mtime = stat.Ctim, stat.Mtim
		case info.Mode()&os.ModeSymlink != 0:
			item.data, err = os.Readlink(path)
		case info.Mode().IsRegular():
			var data []byte
			data, err = os.ReadFile(path)
			item.data = string(data)
		}
		snapshot[rel] = item
		return err
	}))
	return snapshot
}

func updateHoldUnchanged(t *testing.T, cell *Cell, before map[string]updateHoldTreeEntry) {
	t.Helper()
	if !maps.Equal(before, updateHoldTree(t, cell)) {
		t.Error("refused update hold changed tree names, bytes, modes, or directory times")
	}
}

func TestUpdateHoldMissingDoesNotWrite(t *testing.T) {
	for _, row := range []struct {
		name string
		tree []string
	}{
		{"root", nil},
		{"empty_root", []string{"."}},
		{"foreign_file", []string{".", "foreign"}},
		{"marker_only", []string{".", updateHoldMarker}},
		{"purged_owner_only", []string{".", updateHoldOwnerFile}},
		{"installation_without_run", []string{".", updateHoldMarker, updateHoldOwnerFile}},
		{"installation_without_operation", []string{".", "run", updateHoldMarker, updateHoldOwnerFile}},
		{"owner_missing_operation_intact", []string{".", "run", updateHoldRunFile}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := updateHoldCell(t, row.tree...)
			before := updateHoldTree(t, cell)
			hold, err := cell.HoldUpdate(t.Context())
			if hold != nil {
				updateHoldCheck(t, hold.Close())
			}
			if hold != nil || err != os.ErrNotExist {
				t.Errorf("incomplete pair returned hold=%t error=%v, want the fixed missing error", hold != nil, err)
			}
			updateHoldUnchanged(t, cell, before)
		})
	}
}

func TestUpdateHoldDanglingParentIsInvalid(t *testing.T) {
	cell := updateHoldPairFixture(t)
	parent := filepath.Dir(cell.cfg.Root)
	parked := parent + ".parked"
	updateHoldCheck(t, os.Rename(parent, parked))
	t.Cleanup(func() {
		updateHoldCheck(t, os.Remove(parent))
		updateHoldCheck(t, os.Rename(parked, parent))
	})
	updateHoldCheck(t, os.Symlink(parked+".missing", parent))
	hold, err := cell.HoldUpdate(t.Context())
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	if hold != nil || err != errLocalParentUnavailable {
		t.Fatalf("dangling parent returned hold=%t error=%v, want an unavailable parent", hold != nil, err)
	}
}

func TestUpdateHoldDanglingRunOnOpenIsInvalid(t *testing.T) {
	cell := updateHoldPairFixture(t)
	lease := checkpointLease(t, cell, updateHoldRunFile)
	run := cell.path("run")
	pause := &updateHoldPauseContext{Context: t.Context(), onPause: func() {
		updateHoldCheck(t, os.Rename(run, run+".parked"))
		updateHoldCheck(t, os.Symlink(run+".missing", run))
		updateHoldCheck(t, lease.Close())
	}}
	hold, err := cell.HoldUpdate(pause)
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	if hold != nil || err != errLocalDirectoryPrivate {
		t.Fatalf("dangling run parent returned hold=%t error=%v, want an invalid directory", hold != nil, err)
	}
}

func TestUpdateHoldReplacedRunOnOpenIsChanged(t *testing.T) {
	cell := updateHoldPairFixture(t)
	lease := checkpointLease(t, cell, updateHoldRunFile)
	run := cell.path("run")
	pause := &updateHoldPauseContext{Context: t.Context(), onPause: func() {
		updateHoldCheck(t, os.Rename(run, run+".parked"))
		updateHoldCheck(t, os.Mkdir(run, 0o700))
		updateHoldCheck(t, lease.Close())
	}}
	hold, err := cell.HoldUpdate(pause)
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	if hold != nil || err != errUpdateHoldChanged {
		t.Fatalf("replaced run parent returned hold=%t error=%v, want an identity refusal", hold != nil, err)
	}
}

func TestUpdateHoldUnsafeDoesNotWrite(t *testing.T) {
	for _, name := range []string{updateHoldOwnerFile, updateHoldRunFile} {
		for _, row := range []struct {
			name   string
			change func(*testing.T, string)
		}{
			{"symlink", func(t *testing.T, path string) {
				updateHoldCheck(t, os.Rename(path, path+".target"))
				updateHoldCheck(t, os.Symlink(path+".target", path))
			}},
			{"hard_link", func(t *testing.T, path string) {
				updateHoldCheck(t, os.Link(path, path+".alias"))
			}},
			{"mode", func(t *testing.T, path string) {
				updateHoldCheck(t, os.Chmod(path, 0o644))
			}},
			{"directory", func(t *testing.T, path string) {
				updateHoldCheck(t, os.Remove(path))
				updateHoldCheck(t, os.Mkdir(path, 0o700))
			}},
		} {
			t.Run(name+"/"+row.name, func(t *testing.T) {
				cell := updateHoldPairFixture(t)
				row.change(t, cell.path(name))
				before := updateHoldTree(t, cell)
				hold, err := cell.HoldUpdate(t.Context())
				if hold != nil {
					updateHoldCheck(t, hold.Close())
				}
				if hold != nil || !errors.Is(err, errUpdateLockUnsafe) {
					t.Errorf("unsafe lock returned hold=%t error=%v, want an unsafe-path cause", hold != nil, err)
				}
				updateHoldUnchanged(t, cell, before)
			})
		}
	}
}

func TestUpdateHoldValidatesLayoutAtBothBoundaries(t *testing.T) {
	for _, row := range []struct {
		name string
		walk int
	}{
		{"before_locking", 1},
		{"after_locking", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := updateHoldPairFixture(t, "logs")
			if row.walk == 1 {
				owner := newUpdateHoldChild(t, cell, "owner")
				owner.expect(t, "held")
				updateHoldCheck(t, os.Chmod(cell.path("logs"), 0o755))
				defer owner.finish(t, false)
			} else {
				walks := 0
				cell.observeRootWalk = func(before bool) {
					if before {
						walks++
						if walks == row.walk {
							updateHoldCheck(t, os.Chmod(cell.path("logs"), 0o755))
						}
					}
				}
			}
			hold, err := cell.HoldUpdate(t.Context())
			if hold != nil {
				updateHoldCheck(t, hold.Close())
			}
			if hold != nil || !errors.Is(err, errLocalDirectoryPrivate) {
				t.Fatalf("unsafe layout at %s returned hold=%t error=%v", row.name, hold != nil, err)
			}
			if row.walk == 2 {
				updateHoldCheck(t, os.Chmod(cell.path("logs"), 0o700))
				peer := newUpdateHoldChild(t, cell, "update")
				peer.expect(t, "held")
				peer.finish(t, false)
			}
		})
	}
}

func TestUpdateHoldRootLostDuringLayoutReturnsMissing(t *testing.T) {
	for _, row := range []struct {
		name string
		walk int
	}{
		{"before_locking", 1},
		{"after_locking", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := updateHoldPairFixture(t)
			walks := 0
			cell.observeRootWalk = func(before bool) {
				if before {
					walks++
					if walks == row.walk {
						updateHoldCheck(t, os.Rename(cell.cfg.Root, cell.cfg.Root+".parked"))
					}
				}
			}
			hold, err := cell.HoldUpdate(t.Context())
			if hold != nil {
				updateHoldCheck(t, hold.Close())
			}
			if hold != nil || err != os.ErrNotExist {
				t.Fatalf("root vanished during %s, got hold=%t error=%v, want the fixed missing error", row.name, hold != nil, err)
			}
		})
	}
}

func TestUpdateHoldRevalidateReplacedIdentity(t *testing.T) {
	for _, row := range []struct {
		name     string
		path     string
		children []string
	}{
		{"owner_file", updateHoldOwnerFile, nil},
		{"operation_file", updateHoldRunFile, nil},
		{"run_directory", "run", []string{"operation.lock"}},
		{"root_directory", ".", []string{updateHoldOwnerFile, "run"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := updateHoldPairFixture(t)
			hold, err := cell.HoldUpdate(t.Context())
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, hold.Close()) })
			updateHoldCheck(t, hold.RevalidatePair(t.Context(), cell.cfg.Root))

			path := cell.path(row.path)
			parked := path + ".parked"
			updateHoldCheck(t, os.Rename(path, parked))
			if row.children == nil {
				updateHoldCheck(t, os.WriteFile(path, []byte("replacement"), 0o600))
			} else {
				// Preserve the lock-file inodes so only the directory replacement
				// can account for the refusal in these rows.
				updateHoldCheck(t, os.Mkdir(path, 0o700))
				for _, child := range row.children {
					updateHoldCheck(t, os.Rename(filepath.Join(parked, child), filepath.Join(path, child)))
				}
			}
			if err := hold.RevalidatePair(t.Context(), cell.cfg.Root); err == nil {
				t.Fatal("Revalidate accepted the replacement inode")
			}
			for _, child := range row.children {
				updateHoldCheck(t, os.Rename(filepath.Join(path, child), filepath.Join(parked, child)))
			}
			updateHoldCheck(t, os.Remove(path))
			updateHoldCheck(t, os.Rename(parked, path))
			if err := hold.RevalidatePair(t.Context(), cell.cfg.Root); err == nil {
				t.Error("Revalidate recovered after the original inode returned")
			}
		})
	}
}

func TestUpdateHoldPinsDeletedRun(t *testing.T) {
	cell := updateHoldPairFixture(t)
	hold, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = hold.Close() })
	root, run := hold.directories[0], hold.directories[1]
	rootInfo, err := root.Stat()
	updateHoldCheck(t, err)
	currentRoot, err := os.Lstat(cell.cfg.Root)
	updateHoldCheck(t, err)
	if !os.SameFile(rootInfo, currentRoot) {
		t.Fatal("root descriptor did not retain the admitted root")
	}
	parked := cell.path("operation.parked")
	updateHoldCheck(t, os.Rename(cell.path(updateHoldRunFile), parked))
	updateHoldCheck(t, os.Remove(cell.path("run")))
	updateHoldCheck(t, os.Mkdir(cell.path("run"), 0o700))
	updateHoldCheck(t, os.Rename(parked, cell.path(updateHoldRunFile)))
	unlinked, err := run.Stat()
	if err != nil || unlinked.Sys().(*syscall.Stat_t).Nlink != 0 {
		t.Fatalf("hold did not pin the unlinked run directory: %v", err)
	}
	if err := hold.RevalidatePair(t.Context(), cell.cfg.Root); err != errUpdateHoldChanged {
		t.Fatalf("run recreated with its original lock returned %v, want an identity refusal", err)
	}
	updateHoldCheck(t, hold.Close())
	for _, directory := range []*os.File{root, run} {
		if _, err := directory.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Fatalf("directory still open after the hold closed: %v", err)
		}
	}
}

func TestUpdateHoldCloseReleasesPair(t *testing.T) {
	cell := updateHoldPairFixture(t)
	hold, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = hold.Close() })
	updateHoldCheck(t, hold.Close())
	updateHoldCheck(t, hold.Close())
	if err := hold.RevalidatePair(t.Context(), cell.cfg.Root); err == nil {
		t.Fatal("Revalidate accepted a closed hold")
	}
	other := newUpdateHoldChild(t, cell, "update")
	other.expect(t, "held")
	other.finish(t, false)
}

func TestUpdateHoldUnprovedPublicationLastsUntilReacquisition(t *testing.T) {
	cell := updateHoldPairFixture(t)
	hold, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = hold.Close() })

	hold.MarkPublicationAttempted()
	if hold.PublicationUnproved() {
		t.Fatal("an attempt alone marked the hold unproved")
	}
	hold.MarkPublicationUnproved()
	updateHoldCheck(t, hold.RevalidatePair(t.Context(), cell.cfg.Root))
	if !hold.PublicationUnproved() {
		t.Fatal("the pair forgot the unproved publication while still held")
	}
	updateHoldCheck(t, hold.Close())

	reacquired, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = reacquired.Close() })
	if reacquired.PublicationUnproved() || reacquired.PublicationAttempted() {
		t.Fatal("a separate acquisition inherited publication history")
	}
}

func TestUpdateHoldRevalidationCancellationIsSticky(t *testing.T) {
	cell := updateHoldPairFixture(t)
	hold, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, hold.Close()) })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := hold.RevalidatePair(ctx, cell.cfg.Root); !errors.Is(err, context.Canceled) {
		t.Fatalf("Revalidate with a canceled context returned %v", err)
	}
	if err := hold.RevalidatePair(t.Context(), cell.cfg.Root); err == nil {
		t.Fatal("Revalidate recovered after the canceled check")
	}
}

func TestUpdateHoldReleasesOwnerOnBusyOperation(t *testing.T) {
	cell := updateHoldPairFixture(t)
	operation := newUpdateHoldChild(t, cell, "operation")
	operation.expect(t, "held")

	hold, err := cell.HoldUpdate(t.Context())
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	if hold != nil || err != ErrLocked {
		t.Fatalf("held operation lock returned hold=%t error=%v, want ErrLocked", hold != nil, err)
	}

	owner := newUpdateHoldChild(t, cell, "owner")
	owner.expect(t, "held")
	owner.finish(t, false)
	operation.finish(t, false)
}

func TestUpdateHoldDoesNotRepairPairLostDuringAcquisition(t *testing.T) {
	for _, role := range []string{"lost_run", "lost_operation"} {
		t.Run(role, func(t *testing.T) {
			cell := updateHoldPairFixture(t)
			probe := newUpdateHoldChild(t, cell, role)
			probe.expect(t, "missing")

			owner := newUpdateHoldChild(t, cell, "owner")
			owner.expect(t, "held")
			owner.finish(t, false)
			probe.finish(t, false)
		})
	}
}

func TestUpdateHoldRejectsOperationReplacementBeforeOpen(t *testing.T) {
	cell := updateHoldPairFixture(t)
	lease := checkpointLease(t, cell, updateHoldOwnerFile)
	operation := cell.path(updateHoldRunFile)
	pause := &updateHoldPauseContext{Context: t.Context(), onPause: func() {
		updateHoldCheck(t, os.Rename(operation, operation+".parked"))
		updateHoldCheck(t, os.WriteFile(operation, []byte("replacement"), 0o600))
		updateHoldCheck(t, lease.Close())
	}}
	hold, err := cell.HoldUpdate(pause)
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	if hold != nil || err != errUpdateHoldChanged {
		t.Fatalf("operation lock changed before open: hold=%t error=%v, want an identity refusal", hold != nil, err)
	}
}

func TestUpdateHoldCommandReturnsBusy(t *testing.T) {
	cell := updateHoldPairFixture(t)
	child := newUpdateHoldChild(t, cell, "update")
	child.expect(t, "held")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	hold, err := cell.HoldUpdate(ctx)
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	if hold != nil || err != ErrLocked || ctx.Err() != nil {
		t.Fatalf("command did not return ErrLocked before its context ended: hold=%t error=%v", hold != nil, err)
	}
	child.finish(t, false)
}

func TestUpdateHoldForStartRetriesUntilPairReleased(t *testing.T) {
	for _, row := range []struct {
		name string
		kill bool
	}{
		{"clean_exit", false},
		{"killed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := updateHoldPairFixture(t, updateHoldHostFile)
			holder := newUpdateHoldChild(t, cell, "update")
			holder.expect(t, "held")
			start := newUpdateHoldChild(t, cell, "host")
			start.expect(t, "host-held")
			start.proceed(t)
			start.expect(t, "waiting")
			holder.finish(t, row.kill)
			start.expect(t, "held")
			start.finish(t, false)
		})
	}
}

func TestUpdateHoldForStartEndsWithContext(t *testing.T) {
	cell := updateHoldPairFixture(t)
	holder := newUpdateHoldChild(t, cell, "update")
	holder.expect(t, "held")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pause := &updateHoldPauseContext{Context: ctx, onPause: cancel}
	hold, err := cell.HoldUpdateForStart(pause)
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	if hold != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("contended start returned hold=%t error=%v, want context cancellation", hold != nil, err)
	}
	holder.finish(t, false)
}

func TestUpdateHoldForStartDoesNotRetryMissing(t *testing.T) {
	cell := updateHoldCell(t, ".", "run", updateHoldOwnerFile)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pause := &updateHoldPauseContext{Context: ctx, onPause: cancel}
	hold, err := cell.HoldUpdateForStart(pause)
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	if hold != nil || err != os.ErrNotExist || ctx.Err() != nil {
		t.Fatalf("incomplete start did not immediately return the missing error: hold=%t error=%v", hold != nil, err)
	}
}

func TestUpdateHoldKeepsLeaseCancellationWrapped(t *testing.T) {
	cell := updateHoldPairFixture(t)
	checkpointLease(t, cell, updateHoldRunFile)
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
	defer cancel()
	hold, err := cell.HoldUpdate(ctx)
	if hold != nil {
		updateHoldCheck(t, hold.Close())
	}
	var cut *leaseWaitCut
	if hold != nil || !errors.As(err, &cut) || err == cut || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lease did not return the wrapped deadline: hold=%t error=%v", hold != nil, err)
	}
}

func TestUpdateHoldInstallationThenPairWithStartingHost(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("an installation record hold requires a nonroot running user")
	}
	cell := updateHoldPairFixture(t, updateHoldHostFile)
	const id = "pair-lock-installation"
	marker, err := lockfile.EncodeInstallationRecord(cell.cfg.Root, strconv.Itoa(os.Getuid()), id)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(cell.path(updateHoldMarker), marker, 0o600))

	host := newUpdateHoldChild(t, cell, "host")
	host.expect(t, "host-held")
	record, err := trust.HoldInstallation(t.Context(), cell.cfg.Root)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, record.Close()) })
	if record.ID() != id {
		t.Fatal("record hold did not retain the installation ID")
	}
	pair, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, pair.Close()) })
	host.proceed(t)
	host.expect(t, "waiting")
	updateHoldCheck(t, record.RevalidateInstallation(t.Context(), cell.cfg.Root))
	updateHoldCheck(t, pair.RevalidatePair(t.Context(), cell.cfg.Root))
	updateHoldCheck(t, pair.Close())
	host.expect(t, "held")
	updateHoldCheck(t, record.RevalidateInstallation(t.Context(), cell.cfg.Root))
	host.finish(t, false)
}

func TestUpdateHoldChecksCallerRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("installation records require a nonroot running user")
	}
	first, second := updateHoldPairFixture(t), updateHoldPairFixture(t)
	for i, cell := range []*Cell{first, second} {
		marker, err := lockfile.EncodeInstallationRecord(cell.cfg.Root, strconv.Itoa(os.Geteuid()), "installation-"+strconv.Itoa(i))
		updateHoldCheck(t, err)
		updateHoldCheck(t, os.WriteFile(cell.path(updateHoldMarker), marker, 0o600))
	}
	installation, err := trust.HoldInstallation(t.Context(), first.cfg.Root)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, installation.Close()) })
	pair, err := second.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, pair.Close()) })
	for _, row := range []struct {
		name, own, foreign string
		check              func(context.Context, string) error
		want               error
	}{
		{"installation", first.cfg.Root, second.cfg.Root, installation.RevalidateInstallation, trust.ReasonInstallationInvalid},
		{"operation_pair", second.cfg.Root, first.cfg.Root, pair.RevalidatePair, errUpdateHoldChanged},
	} {
		t.Run(row.name, func(t *testing.T) {
			updateHoldCheck(t, row.check(t.Context(), row.own))
			if err := row.check(t.Context(), row.foreign); err != row.want {
				t.Fatalf("hold accepted another installation's root: got %v, want %v", err, row.want)
			}
			if err := row.check(t.Context(), row.own); err != row.want {
				t.Fatalf("hold recovered after the root mismatch: got %v, want %v", err, row.want)
			}
		})
	}
}

func TestUpdateHoldsRejectServiceHostLockAssignments(t *testing.T) {
	dir := t.TempDir()
	packageDir, err := os.Getwd()
	updateHoldCheck(t, err)
	negative := filepath.Join(dir, "wrong_lock.go")
	updateHoldCheck(t, os.WriteFile(negative, []byte(`package localcell

import "github.com/witwave-ai/witself/internal/localcell/trust"

var _ ServiceHostLock = (*UpdateHold)(nil)
var _ ServiceHostLock = (*trust.InstallationHold)(nil)
`), 0o600))
	overlayBytes, err := json.Marshal(struct{ Replace map[string]string }{
		Replace: map[string]string{filepath.Join(packageDir, "role_assignment_test.go"): negative},
	})
	updateHoldCheck(t, err)
	overlay := filepath.Join(dir, "overlay.json")
	updateHoldCheck(t, os.WriteFile(overlay, overlayBytes, 0o600))
	command := exec.CommandContext(t.Context(), "go", "test", "-overlay", overlay, "-run", "^$", ".")
	command.Env = append(command.Environ(), "WITSELF_HOME="+t.TempDir(), "DSH_HOME="+t.TempDir())
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatal("compiler accepted both holds as host locks")
	}
	for _, candidate := range []string{"*UpdateHold", "*trust.InstallationHold"} {
		t.Run(contractRowName(candidate), func(t *testing.T) {
			for line := range strings.Lines(string(output)) {
				if strings.Contains(line, "cannot use ("+candidate+")(nil)") && strings.Contains(line, "missing method Revalidate") {
					return
				}
			}
			t.Fatalf("compiler did not reject %s as a host lock: %v", candidate, err)
		})
	}
}

type updateHoldPauseContext struct {
	context.Context
	once    sync.Once
	onPause func()
}

func (c *updateHoldPauseContext) Done() <-chan struct{} {
	c.once.Do(c.onPause)
	return c.Context.Done()
}

type updateHoldChild struct {
	cmd    *exec.Cmd
	input  io.WriteCloser
	output *bufio.Reader
	waited bool
}

func newUpdateHoldChild(t *testing.T, cell *Cell, role string) *updateHoldChild {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUpdateHoldHelperProcess$", "--", "update-hold-helper", role, cell.cfg.Root)
	cmd.Env = []string{"GORACE=atexit_sleep_ms=0"}
	input, err := cmd.StdinPipe()
	updateHoldCheck(t, err)
	output, err := cmd.StdoutPipe()
	updateHoldCheck(t, err)
	updateHoldCheck(t, cmd.Start())
	child := &updateHoldChild{cmd: cmd, input: input, output: bufio.NewReader(output)}
	t.Cleanup(func() {
		if !child.waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	return child
}

func (c *updateHoldChild) expect(t *testing.T, want string) {
	t.Helper()
	line, err := c.output.ReadString('\n')
	if err != nil || line != want+"\n" {
		t.Fatalf("contender did not report %q: got %q, error %v", want, line, err)
	}
}

func (c *updateHoldChild) proceed(t *testing.T) {
	t.Helper()
	_, err := io.WriteString(c.input, "s")
	updateHoldCheck(t, err)
}

func (c *updateHoldChild) finish(t *testing.T, kill bool) {
	t.Helper()
	if kill {
		updateHoldCheck(t, c.cmd.Process.Kill())
	} else {
		updateHoldCheck(t, c.input.Close())
	}
	err := c.cmd.Wait()
	c.waited = true
	if kill {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("holder did not exit by SIGKILL: %v", err)
		}
		return
	}
	updateHoldCheck(t, err)
}

func TestUpdateHoldHelperProcess(t *testing.T) {
	if len(os.Args) < 4 || os.Args[len(os.Args)-3] != "update-hold-helper" {
		return
	}
	role, root := os.Args[len(os.Args)-2], os.Args[len(os.Args)-1]
	cell, err := New(Config{Root: root})
	updateHoldCheck(t, err)
	say := func(status string) {
		_, err := io.WriteString(os.Stdout, status+"\n")
		updateHoldCheck(t, err)
	}
	status := "held"
	switch role {
	case "update":
		hold, err := cell.HoldUpdate(t.Context())
		updateHoldCheck(t, err)
		defer func() { updateHoldCheck(t, hold.Close()) }()
	case "host":
		host := updateHoldChildFile(t, cell.path(updateHoldHostFile))
		defer func() { updateHoldCheck(t, host.Close()) }()
		say("host-held")
		var goAhead [1]byte
		_, err := io.ReadFull(os.Stdin, goAhead[:])
		updateHoldCheck(t, err)
		pause := &updateHoldPauseContext{Context: t.Context(), onPause: func() { say("waiting") }}
		hold, err := cell.HoldUpdateForStart(pause)
		updateHoldCheck(t, err)
		defer func() { updateHoldCheck(t, hold.Close()) }()
	case "owner", "operation":
		name := updateHoldOwnerFile
		if role == "operation" {
			name = updateHoldRunFile
		}
		file := updateHoldChildFile(t, cell.path(name))
		defer func() { updateHoldCheck(t, file.Close()) }()
	case "lost_run", "lost_operation":
		lease := checkpointLease(t, cell, updateHoldOwnerFile)
		name := updateHoldRunFile
		if role == "lost_run" {
			name = "run"
		}
		// The existing-only acquirer reaches this lease pause after its
		// preflight. Remove the second name before letting it take the first.
		pause := &updateHoldPauseContext{Context: t.Context(), onPause: func() {
			updateHoldCheck(t, os.RemoveAll(cell.path(name)))
			updateHoldCheck(t, lease.Close())
		}}
		hold, err := cell.HoldUpdate(pause)
		if hold != nil {
			updateHoldCheck(t, hold.Close())
		}
		if hold != nil || err != os.ErrNotExist {
			t.Fatalf("partially purged pair returned hold=%t error=%v, want the fixed missing error", hold != nil, err)
		}
		if _, err := os.Lstat(cell.path(name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("the existing-only acquirer repaired the partially purged pair")
		}
		status = "missing"
	default:
		t.Fatalf("unknown update hold contender role %q", role)
	}
	say(status)
	_, err = io.Copy(io.Discard, os.Stdin)
	updateHoldCheck(t, err)
}

func updateHoldChildFile(t *testing.T, path string) *os.File {
	t.Helper()
	file, err := openLockFile(t.Context(), path, false)
	updateHoldCheck(t, err)
	if err := lockFile(file); err != nil {
		_ = file.Close()
		t.Fatal(err)
	}
	return file
}
