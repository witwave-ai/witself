package localcell

import (
	"bufio"
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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
			updateHoldCheck(t, hold.Revalidate(t.Context()))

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
			if err := hold.Revalidate(t.Context()); err == nil {
				t.Fatal("Revalidate accepted the replacement inode")
			}
			for _, child := range row.children {
				updateHoldCheck(t, os.Rename(filepath.Join(path, child), filepath.Join(parked, child)))
			}
			updateHoldCheck(t, os.Remove(path))
			updateHoldCheck(t, os.Rename(parked, path))
			if err := hold.Revalidate(t.Context()); err == nil {
				t.Error("Revalidate recovered after the original inode returned")
			}
		})
	}
}

func TestUpdateHoldCloseReleasesPair(t *testing.T) {
	cell := updateHoldPairFixture(t)
	hold, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = hold.Close() })
	updateHoldCheck(t, hold.Close())
	updateHoldCheck(t, hold.Close())
	if err := hold.Revalidate(t.Context()); err == nil {
		t.Fatal("Revalidate accepted a closed hold")
	}
	other := newUpdateHoldChild(t, cell, "update")
	other.expect(t, "held")
	other.finish(t, false)
}

func TestUpdateHoldRevalidationCancellationIsSticky(t *testing.T) {
	cell := updateHoldPairFixture(t)
	hold, err := cell.HoldUpdate(t.Context())
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, hold.Close()) })

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := hold.Revalidate(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Revalidate with a canceled context returned %v", err)
	}
	if err := hold.Revalidate(t.Context()); err == nil {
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
	updateHoldCheck(t, record.Revalidate(t.Context()))
	updateHoldCheck(t, pair.Revalidate(t.Context()))
	updateHoldCheck(t, pair.Close())
	host.expect(t, "held")
	updateHoldCheck(t, record.Revalidate(t.Context()))
	host.finish(t, false)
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
