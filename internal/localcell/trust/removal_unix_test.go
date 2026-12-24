//go:build linux || darwin

package trust

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func openTestRemoval(t *testing.T, root string) *Removal {
	t.Helper()
	r, err := OpenRemoval(root)
	requireInstallationPublishFixture(t, err)
	t.Cleanup(func() { requireInstallationPublishFixture(t, r.Close()) })
	return r
}

func TestRemovalDeleteStops(t *testing.T) {
	for cut := 1; cut <= 9; cut++ {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			root := installedRoot(t)
			requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, "service"), 0700))
			for _, name := range []string{"service/descriptor.json", "manifest.json", ".pending-2", ".owner.lock"} {
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, name), nil, 0600))
			}
			for _, name := range []string{installationEntryName, installationEntryTemporary} {
				entryTestLink(t, root, name, entryTestText)
			}
			r := openTestRemoval(t, root)
			requireInstallationPublishFixture(t, r.Lock(t.Context()))
			stopped := false
			r.before = func(step int) error {
				if step != cut {
					return nil
				}
				stopped = true
				return ReasonStateIO
			}
			if r.Delete() == nil || !stopped {
				t.Fatal("did not stop at requested boundary")
			}
			requireInstallationPublishFixture(t, r.Close())
			for name, through := range map[string]int{
				installationEntryName: 1, installationEntryTemporary: 1,
				"service/descriptor.json": 2, "service": 3, ".pending-2": 4, "manifest.json": 4,
				"payload": 5, "trust": 5, "channel": 5, ".owner.lock": 6, ".service-host.lock": 6, installationMarker: 8,
			} {
				_, err := os.Lstat(filepath.Join(root, name))
				if cut <= through && err != nil || cut > through && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("wrong lifetime of %s before step %d", name, cut)
				}
			}
			if cut == 9 {
				if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
					t.Fatal("expected empty directory after record removal")
				}
				if _, err := OpenRemoval(root); err != os.ErrNotExist {
					t.Fatal("removed record was still admitted")
				}
				return
			}
			next := openTestRemoval(t, root)
			requireInstallationPublishFixture(t, next.Lock(t.Context()))
			requireInstallationPublishFixture(t, next.Delete())
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("retry left a directory")
			}
		})
	}
}

// The parent belongs to somebody else, as below a directory that an
// administrator made. Everything inside is deleted, so the removal succeeded.
func TestRemovalKeepsUndeletableRoot(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	root := installedRoot(t)
	r := openTestRemoval(t, root)
	requireInstallationPublishFixture(t, r.Lock(t.Context()))
	parent := filepath.Dir(root)
	r.before = func(step int) error {
		if step == 9 {
			return os.Chmod(parent, 0500)
		}
		return nil
	}
	err := r.Delete()
	requireInstallationPublishFixture(t, os.Chmod(parent, 0700))
	if err != nil {
		t.Fatal("a finished removal reported a failure")
	}
	if files, err := os.ReadDir(root); err != nil || len(files) != 0 {
		t.Fatal("expected only the empty directory")
	}
	// A file that appeared meanwhile is not ours and still stops the removal.
	root = installedRoot(t)
	r = openTestRemoval(t, root)
	requireInstallationPublishFixture(t, r.Lock(t.Context()))
	r.before = func(step int) error {
		if step == 9 {
			return os.WriteFile(filepath.Join(root, "new"), nil, 0600)
		}
		return nil
	}
	if r.Delete() == nil {
		t.Fatal("ignored a file in the root")
	}
}

func TestRemovalLocks(t *testing.T) {
	ctx := t.Context()
	t.Run("remover_first", func(t *testing.T) {
		root := installedRoot(t)
		a, b := openTestRemoval(t, root), openTestRemoval(t, root)
		requireInstallationPublishFixture(t, a.Lock(ctx))
		if err := b.Lock(ctx); err != ReasonInstallationBusy {
			t.Fatal("second removal was not busy")
		}
		requireWriterRefusal(t, root, ReasonInstallationBusy)
		requireInstallationPublishFixture(t, a.Close())
		requireInstallationPublishFixture(t, b.Lock(ctx))
	})
	t.Run("writer_first", func(t *testing.T) {
		root := installedRoot(t)
		writer, err := openWriterSession(ctx, root)
		requireInstallationPublishFixture(t, err)
		r := openTestRemoval(t, root)
		if err := r.Lock(ctx); err != ReasonInstallationBusy {
			t.Fatal("removal missed writer")
		}
		requireInstallationPublishFixture(t, writer.close())
		next := openTestRemoval(t, root)
		if err := next.Lock(ctx); err != nil {
			t.Fatal("busy removal kept a lock")
		}
	})
	t.Run("last_fence", func(t *testing.T) {
		root := installedRoot(t)
		g, err := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
		requireInstallationPublishFixture(t, err)
		r := openTestRemoval(t, root)
		if err := r.Lock(ctx); err != ReasonInstallationBusy {
			t.Fatal("missed final session lock")
		}
		requireInstallationPublishFixture(t, g.Close())
		writer, err := openWriterSession(ctx, root)
		if err != nil {
			t.Fatal("busy removal kept an earlier session lock")
		}
		requireInstallationPublishFixture(t, writer.close())
	})
	t.Run("record_alone", func(t *testing.T) {
		root := installedRoot(t)
		a, b := openTestRemoval(t, root), openTestRemoval(t, root)
		requireInstallationPublishFixture(t, a.Lock(ctx))
		var seen int
		a.before = func(step int) error {
			switch step {
			case 7, 8:
				seen++
				if err := b.Lock(ctx); err != ReasonInstallationBusy {
					t.Fatalf("record did not exclude second removal at step %d", step)
				}
			case 9:
				return ReasonStateIO
			}
			return nil
		}
		if a.Delete() == nil || seen != 2 {
			t.Fatal("missed record-only window")
		}
		requireInstallationPublishFixture(t, a.Close())
		if err := b.Lock(ctx); err != ReasonInstallationInvalid {
			t.Fatal("admitted missing record")
		}
		// Even identical record bytes now belong to another installation.
		requireInstallationPublishFixture(t, CreateInstallation(ctx, root, testInstallationID))
		before := installationSnapshot(t, root)
		if err := b.Lock(ctx); err != ReasonInstallationInvalid {
			t.Fatal("admitted replacement record")
		}
		requireUnchangedInstallation(t, root, before)
		requireInstallationPublishFixture(t, openTestRemoval(t, root).Lock(ctx))
	})
}

func TestRemovalNewNames(t *testing.T) {
	t.Run("replacement_during_delete", func(t *testing.T) {
		root := installedRoot(t)
		r := openTestRemoval(t, root)
		requireInstallationPublishFixture(t, r.Lock(t.Context()))
		var replacement map[string]installationEntry
		r.before = func(step int) error {
			if step == 3 {
				requireInstallationPublishFixture(t, os.Rename(root, root+".moved"))
				requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, testInstallationID))
				replacement = installationSnapshot(t, root)
			}
			return nil
		}
		if r.Delete() == nil || replacement == nil {
			t.Fatal("continued past a changed installation root")
		}
		requireUnchangedInstallation(t, root, replacement)
	})
	for _, change := range []string{"owner", "record", "root"} {
		t.Run(change, func(t *testing.T) {
			root := installedRoot(t)
			r := openTestRemoval(t, root)
			requireInstallationPublishFixture(t, r.Lock(t.Context()))
			var before map[string]installationEntry
			r.before = func(step int) error {
				switch {
				case change == "owner" && step == 7:
					requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, ".owner.lock"), nil, 0600))
				case change == "record" && step == 7:
					path := filepath.Join(root, installationMarker)
					requireInstallationPublishFixture(t, os.Remove(path))
					requireInstallationPublishFixture(t, os.WriteFile(path, r.view.raw, 0600))
				case change == "root" && step == 9:
					requireInstallationPublishFixture(t, os.Rename(root, root+".moved"))
					requireInstallationPublishFixture(t, os.Mkdir(root, 0700))
				default:
					return nil
				}
				before = installationSnapshot(t, filepath.Dir(root))
				return nil
			}
			if r.Delete() == nil || before == nil {
				t.Fatal("removal accepted a changed name")
			}
			requireUnchangedInstallation(t, filepath.Dir(root), before)
		})
	}
}

func TestRemovalCheckLive(t *testing.T) {
	root := installedRoot(t)
	r := openTestRemoval(t, root)
	logs := filepath.Join(root, "logs")
	requireInstallationPublishFixture(t, os.Mkdir(logs, 0700))
	stop, started, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		pending := filepath.Join(root, ".pending-17")
		manifest := filepath.Join(root, "manifest.json")
		tmp := filepath.Join(logs, "rotating")
		for i := 0; ; i++ {
			select {
			case <-stop:
				done <- nil
				return
			default:
			}
			if err := os.WriteFile(pending, []byte("{}"), 0600); err != nil {
				done <- err
				return
			}
			if err := os.Mkdir(tmp, 0700); err != nil {
				done <- err
				return
			}
			if i == 0 {
				close(started)
			}
			if err := os.Rename(pending, manifest); err != nil {
				done <- err
				return
			}
			if err := os.Remove(tmp); err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case err := <-done:
		t.Fatalf("publisher stopped: %v", err)
	case <-started:
	}
	defer func() {
		close(stop)
		requireInstallationPublishFixture(t, <-done)
	}()
	for i := range 1000 {
		if err := r.Check(); err != nil {
			t.Fatalf("live check %d refused publication: %v", i, err)
		}
	}
}

func TestRemovalWalkErrors(t *testing.T) {
	root := installedRoot(t)
	r := openTestRemoval(t, root)
	pending := filepath.Join(root, ".pending-17")
	requireInstallationPublishFixture(t, os.WriteFile(pending, nil, 0600))
	entries, err := os.ReadDir(root)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.Remove(pending))
	for _, locked := range []bool{false, true} {
		var want error
		if locked {
			requireInstallationPublishFixture(t, r.Lock(t.Context()))
			want = ReasonInstallationInvalid
		}
		if err := r.checkEntries(entries); err != want {
			t.Fatalf("vanished pending name locked=%t: got %v, want %v", locked, err, want)
		}
		if err := r.walkDirectory(r.view.dir, "logs", false); err != want {
			t.Fatalf("vanished directory locked=%t: got %v, want %v", locked, err, want)
		}
		r.device = func(*os.File) (uint64, error) { return 0, os.ErrPermission }
		if err := r.Check(); err != ReasonInstallationInvalid {
			t.Fatalf("walk permission error locked=%t: got %v, want installation_invalid", locked, err)
		}
		r.device = removalDevice
	}
}

func TestRemovalWritableWalk(t *testing.T) {
	for _, name := range []string{"home/cache", "payload/generation/bin"} {
		t.Run(name, func(t *testing.T) {
			root := installedRoot(t)
			r := openTestRemoval(t, root)
			dir := filepath.Join(root, name)
			requireInstallationPublishFixture(t, os.MkdirAll(dir, 0700))
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0600))
			requireInstallationPublishFixture(t, os.Chmod(dir, 0500))
			t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			requireInstallationPublishFixture(t, r.Lock(t.Context()))
			seen := false
			r.before = func(step int) error {
				if step == 3 {
					r.device = func(f *os.File) (uint64, error) {
						if f.Name() == dir {
							seen = true
							return r.rootDevice + 1, nil
						}
						return removalDevice(f)
					}
				}
				return nil
			}
			if r.Delete() == nil || !seen {
				t.Fatal("writable walk crossed a new mount")
			}
			if info, err := os.Stat(dir); err != nil || info.Mode().Perm() != 0500 {
				t.Fatal("writable walk changed mounted directory permissions")
			}
		})
	}
	t.Run("link_swap", func(t *testing.T) {
		root := installedRoot(t)
		r := openTestRemoval(t, root)
		outside := filepath.Join(filepath.Dir(root), "outside")
		requireInstallationPublishFixture(t, os.Mkdir(outside, 0750))
		requireInstallationPublishFixture(t, os.Chmod(outside, 0750))
		home := filepath.Join(root, "home")
		requireInstallationPublishFixture(t, os.Mkdir(home, 0700))
		requireInstallationPublishFixture(t, r.Lock(t.Context()))
		r.before = func(step int) error {
			if step == 3 {
				requireInstallationPublishFixture(t, os.Remove(home))
				requireInstallationPublishFixture(t, os.Symlink(outside, home))
			}
			return nil
		}
		err := r.Delete()
		if info, statErr := os.Stat(outside); err == nil || statErr != nil || info.Mode().Perm() != 0750 {
			t.Fatal("writable walk followed a substituted link")
		}
	})
}

func TestRemovalNonemptyRootWithReadOnlyParent(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory modes")
	}
	root := installedRoot(t)
	r := openTestRemoval(t, root)
	requireInstallationPublishFixture(t, r.Lock(t.Context()))
	parent := filepath.Dir(root)
	extra := filepath.Join(root, "new")
	r.before = func(step int) error {
		if step == 9 {
			requireInstallationPublishFixture(t, os.WriteFile(extra, nil, 0600))
			return os.Chmod(parent, 0500)
		}
		return nil
	}
	err := r.Delete()
	requireInstallationPublishFixture(t, os.Chmod(parent, 0700))
	if err == nil {
		t.Fatal("parent permissions hid a nonempty root")
	}
	_, err = os.Lstat(extra)
	requireInstallationPublishFixture(t, err)
}
