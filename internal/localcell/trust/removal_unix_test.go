//go:build linux || darwin

package trust

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	removalDeleteStops(t, false)
	t.Run("held", func(t *testing.T) { removalDeleteStops(t, true) })
}

func removalDeleteStops(t *testing.T, held bool) {
	t.Helper()
	for cut := 1; cut <= 9; cut++ {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			root := installedRoot(t)
			requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, "service"), 0700))
			requireInstallationPublishFixture(t, os.MkdirAll(filepath.Join(root, "pg", "base"), 0700))
			for _, name := range []string{"service/descriptor.json", "pg/PG_VERSION", "pg/base/1", "manifest.json", ".pending-2", ".owner.lock"} {
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, name), nil, 0600))
			}
			for _, name := range []string{installationEntryName, installationEntryTemporary} {
				entryTestLink(t, root, name, entryTestText)
			}
			r := openTestRemoval(t, root)
			if held {
				if err := r.HoldRecord(t.Context()); err != nil {
					t.Fatalf("could not hold the first removal's record: %v", err)
				}
			}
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
				"service/descriptor.json": 2, "pg/PG_VERSION": 2, "service": 3, "pg/base/1": 3, "pg": 3, ".pending-2": 4, "manifest.json": 4,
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
			if held {
				if err := next.HoldRecord(t.Context()); err != nil {
					t.Fatalf("could not hold the retry's record: %v", err)
				}
			}
			requireInstallationPublishFixture(t, next.Lock(t.Context()))
			requireInstallationPublishFixture(t, next.Delete())
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("retry left a directory")
			}
		})
	}
}

// The second step deletes the service record and then pg/PG_VERSION to mark a
// begun removal. Other data goes only after both.
func TestRemovalMark(t *testing.T) {
	const record, mark, data = "service/descriptor.json", "pg/PG_VERSION", "pg/base/1"
	for _, tc := range []struct {
		name  string
		found []string
		left  []string
		third bool // The removal reaches its third step.
	}{
		{"whole", []string{record, mark, data}, []string{data}, true},
		{"no_service", []string{mark, data}, []string{data}, true},
		{"no_mark", []string{record, data}, []string{data}, true},
		{"no_pg", []string{record}, nil, true},
		{"record_stays", []string{record + "/file", mark, data}, []string{record + "/file", mark, data}, false},
		{"mark_stays", []string{record, mark + "/file", data}, []string{mark + "/file", data}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := installedRoot(t)
			for _, name := range tc.found {
				path := filepath.Join(root, name)
				requireInstallationPublishFixture(t, os.MkdirAll(filepath.Dir(path), 0700))
				requireInstallationPublishFixture(t, os.WriteFile(path, nil, 0600))
			}
			r := openTestRemoval(t, root)
			requireInstallationPublishFixture(t, r.Lock(t.Context()))
			third := false
			r.before = func(step int) error {
				if step != 3 {
					return nil
				}
				third = true
				return ReasonStateIO
			}
			if err := r.Delete(); err != ReasonStateIO || third != tc.third {
				t.Fatalf("the removal ended with %v, third step reached %t", err, third)
			}
			var left []string
			for _, name := range tc.found {
				if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
					left = append(left, name)
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("cannot look at %s", name)
				}
			}
			if !slices.Equal(left, tc.left) {
				t.Fatalf("the second step left %q, want %q", left, tc.left)
			}
		})
	}
}

func TestRemovalNested(t *testing.T) {
	for _, place := range []string{"spool", "home/a/b", "payload", "trust"} {
		for _, kind := range []string{"file", "folder", "link"} {
			t.Run(place+"/"+kind, func(t *testing.T) {
				root := installedRoot(t)
				dir := filepath.Join(root, place)
				requireInstallationPublishFixture(t, os.MkdirAll(dir, 0700))
				marker := filepath.Join(dir, installationMarker)
				switch kind {
				case "file":
					requireInstallationPublishFixture(t, os.WriteFile(marker, []byte("{}"), 0600))
				case "folder":
					requireInstallationPublishFixture(t, os.Mkdir(marker, 0700))
				case "link":
					requireInstallationPublishFixture(t, os.Symlink("missing", marker))
				}
				parent := filepath.Dir(root)
				before := installationSnapshot(t, parent)
				r := openTestRemoval(t, root)
				if err := r.Check(); err != ReasonInstallationForeign {
					t.Fatalf("unlocked check of a nested record returned %v, want installation_foreign", err)
				}
				requireInstallationPublishFixture(t, r.Lock(t.Context()))
				if err := r.Check(); err != ReasonInstallationForeign {
					t.Fatalf("locked check of a nested record returned %v, want installation_foreign", err)
				}
				if err := r.Delete(); err != ReasonInstallationInvalid {
					t.Fatalf("deletion with a nested record returned %v, want installation_invalid", err)
				}
				requireUnchangedInstallation(t, parent, before)
			})
		}
	}
	t.Run("late", func(t *testing.T) {
		root := installedRoot(t)
		dir := filepath.Join(root, "spool")
		requireInstallationPublishFixture(t, os.Mkdir(dir, 0700))
		marker := filepath.Join(dir, installationMarker)
		r := openTestRemoval(t, root)
		requireInstallationPublishFixture(t, r.Lock(t.Context()))
		r.before = func(step int) error {
			if step == 3 {
				requireInstallationPublishFixture(t, os.WriteFile(marker, []byte("{}"), 0600))
			}
			return nil
		}
		if err := r.Delete(); err != ReasonStateIO {
			t.Fatalf("deletion with a late nested record returned %v, want state_io", err)
		}
		if data, err := os.ReadFile(marker); err != nil || string(data) != "{}" {
			t.Fatal("the late nested record did not survive deletion")
		}
	})
}

// Run a fixture action at the first Err check made by the lock acquisition.
type removalLockLook struct {
	context.Context
	first func()
}

func (c *removalLockLook) Err() error {
	if first := c.first; first != nil {
		c.first = nil
		first()
	}
	return c.Context.Err()
}

func TestRemovalHoldRecord(t *testing.T) {
	t.Run("excludes", func(t *testing.T) {
		ctx := t.Context()
		root := installedRoot(t)
		a, b := openTestRemoval(t, root), openTestRemoval(t, root)
		requireInstallationPublishFixture(t, a.HoldRecord(ctx))
		if err := b.HoldRecord(ctx); err != ReasonInstallationBusy {
			t.Fatalf("held record admitted a second hold: %v", err)
		}
		if err := b.Lock(ctx); err != ReasonInstallationBusy {
			t.Fatalf("held record admitted a second Lock: %v", err)
		}
		requireWriterRoundTrip(t, root)
		requireInstallationPublishFixture(t, a.Close())
		if err := b.HoldRecord(ctx); err != nil {
			t.Fatalf("Close did not release the standalone record hold: %v", err)
		}
	})
	t.Run("taken_over", func(t *testing.T) {
		ctx := t.Context()
		root := installedRoot(t)
		a := openTestRemoval(t, root)
		requireInstallationPublishFixture(t, a.HoldRecord(ctx))
		held := a.record
		probe := openTestRemoval(t, root)
		var inside error
		look := &removalLockLook{Context: ctx, first: func() {
			inside = probe.HoldRecord(ctx)
			requireInstallationPublishFixture(t, probe.Close())
		}}
		if err := a.Lock(look); err != nil {
			t.Fatalf("Lock did not take over the held record: %v", err)
		}
		if look.first != nil {
			t.Fatal("Lock did not reach the contention probe")
		}
		if held == nil || a.record != nil || a.guards[0] != held {
			t.Fatal("Lock did not keep the guard that HoldRecord acquired")
		}
		if inside != ReasonInstallationBusy {
			t.Fatalf("Lock let another removal hold the record during takeover: %v", inside)
		}
		b := openTestRemoval(t, root)
		if err := b.HoldRecord(ctx); err != ReasonInstallationBusy {
			t.Fatalf("Lock left the record free after takeover: %v", err)
		}
		requireWriterRefusal(t, root, ReasonInstallationBusy)
		requireInstallationPublishFixture(t, a.Close())
		if err := b.HoldRecord(ctx); err != nil {
			t.Fatalf("Close did not release the taken-over record: %v", err)
		}
		requireWriterRoundTrip(t, root)
	})
	t.Run("not_enough_to_delete", func(t *testing.T) {
		root := installedRoot(t)
		r := openTestRemoval(t, root)
		requireInstallationPublishFixture(t, r.HoldRecord(t.Context()))
		parent := filepath.Dir(root)
		before := installationSnapshot(t, parent)
		if err := r.Delete(); err != ReasonInstallationInvalid {
			t.Fatalf("standalone record hold admitted Delete: %v", err)
		}
		if !maps.Equal(before, installationSnapshot(t, parent)) {
			t.Fatal("Delete under a standalone record hold changed the tree")
		}
	})
	t.Run("failed_lock", func(t *testing.T) {
		ctx := t.Context()
		root := installedRoot(t)
		host, err := lockfile.AcquireExisting(ctx, root, ".service-host.lock")
		requireInstallationPublishFixture(t, err)
		t.Cleanup(func() { requireInstallationPublishFixture(t, host.Close()) })
		a, b := openTestRemoval(t, root), openTestRemoval(t, root)
		requireInstallationPublishFixture(t, a.HoldRecord(ctx))
		if err := a.Lock(ctx); err != ReasonInstallationBusy {
			t.Fatalf("Lock under a record hold missed the busy host fence: %v", err)
		}
		if err := b.HoldRecord(ctx); err != nil {
			t.Fatalf("failed Lock kept the record while the removal was still open: %v", err)
		}
	})
	t.Run("replaced", func(t *testing.T) {
		for _, name := range []string{"before", "before_busy", "while_locking", "while_locking_busy"} {
			t.Run(name, func(t *testing.T) {
				ctx := t.Context()
				root := installedRoot(t)
				parent := filepath.Dir(root)
				a := openTestRemoval(t, root)
				var rival *Removal // A removal of the replacement, which holds its record.
				marker := filepath.Join(filepath.Base(root), installationMarker)
				original := installationSnapshot(t, parent)[marker]
				var replacement map[string]installationEntry
				replace := func() {
					b := openTestRemoval(t, root)
					requireInstallationPublishFixture(t, b.Lock(ctx))
					// Leave the same directory in place after unlinking A's record.
					b.before = func(step int) error {
						if step == 9 {
							return ReasonStateIO
						}
						return nil
					}
					if err := b.Delete(); err != ReasonStateIO {
						t.Fatalf("fixture removal did not stop before deleting the root: %v", err)
					}
					requireInstallationPublishFixture(t, b.Close())
					requireInstallationPublishFixture(t, CreateInstallation(ctx, root, testInstallationID))
					replacement = installationSnapshot(t, parent)
					if replacement[marker].data != original.data {
						t.Fatal("replacement record bytes differ from the original")
					}
					if replacement[marker].inode == original.inode {
						t.Fatal("replacement reused the original record inode")
					}
					if strings.HasSuffix(name, "_busy") {
						rival = openTestRemoval(t, root)
						requireInstallationPublishFixture(t, rival.HoldRecord(ctx))
					}
				}
				holdCtx := ctx
				want := ReasonInstallationInvalid
				if name == "while_locking_busy" {
					want = ReasonInstallationBusy // The lock is asked for before the second look.
				}
				if strings.HasPrefix(name, "before") {
					replace()
				} else {
					holdCtx = &removalLockLook{Context: ctx, first: replace}
				}
				if err := a.HoldRecord(holdCtx); err != want {
					t.Fatalf("HoldRecord of a replaced record returned %v, want %v", err, want)
				}
				if replacement == nil {
					t.Fatal("replacement did not happen during acquisition")
				}
				if !maps.Equal(replacement, installationSnapshot(t, parent)) {
					t.Fatal("refused HoldRecord changed the replacement tree")
				}
				if rival != nil {
					requireInstallationPublishFixture(t, rival.Close())
				}
				b := openTestRemoval(t, root)
				if err := b.HoldRecord(ctx); err != nil {
					t.Fatalf("refused HoldRecord left the replacement record locked: %v", err)
				}
			})
		}
	})
	t.Run("twice", func(t *testing.T) {
		ctx := t.Context()
		root := installedRoot(t)
		a, b := openTestRemoval(t, root), openTestRemoval(t, root)
		requireInstallationPublishFixture(t, a.HoldRecord(ctx))
		if err := a.HoldRecord(ctx); err != ReasonInstallationInvalid {
			t.Fatalf("a second HoldRecord on the same removal returned %v, want invalid", err)
		}
		if err := b.HoldRecord(ctx); err != ReasonInstallationBusy {
			t.Fatalf("the second HoldRecord released the original hold: %v", err)
		}
		requireInstallationPublishFixture(t, a.Lock(ctx))
		if err := a.HoldRecord(ctx); err != ReasonInstallationInvalid {
			t.Fatalf("HoldRecord after Lock returned %v, want invalid", err)
		}
		if err := b.HoldRecord(ctx); err != ReasonInstallationBusy {
			t.Fatalf("the refusal after Lock released the taken-over hold: %v", err)
		}
	})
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

func TestRemovalAfterMarkerDeparture(t *testing.T) {
	for _, name := range []string{"replacement_root", "reused_root"} {
		t.Run(name, func(t *testing.T) {
			root := installedRoot(t)
			r := openTestRemoval(t, root)
			requireInstallationPublishFixture(t, r.HoldRecord(t.Context()))
			requireInstallationPublishFixture(t, r.Lock(t.Context()))
			r.before = func(step int) error {
				if step == 9 {
					return ReasonStateIO
				}
				return nil
			}
			if err := r.Delete(); err != ReasonStateIO {
				t.Fatalf("cut before deleting the root returned %v", err)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatal("the cut did not leave the empty root after marker departure")
			}
			if name == "replacement_root" {
				requireInstallationPublishFixture(t, os.Rename(root, root+".moved"))
			}
			requireInstallationPublishFixture(t, CreateInstallation(t.Context(), root, "lc_bbcdefghijklmnop"))
			parent := filepath.Dir(root)
			before := installationSnapshot(t, parent)
			if err := r.deleteRoot(); err != ReasonInstallationInvalid {
				t.Fatalf("the old removal did not refuse at the root check, got %v", err)
			}
			requireUnchangedInstallation(t, parent, before)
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
