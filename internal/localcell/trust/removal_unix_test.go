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
	for cut := 1; cut <= 8; cut++ {
		t.Run(fmt.Sprint(cut), func(t *testing.T) {
			root := installedRoot(t)
			requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, "service"), 0700))
			for _, name := range []string{"service/descriptor.json", "manifest.json", ".pending-2", ".owner.lock"} {
				requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, name), nil, 0600))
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
				"service/descriptor.json": 1, "service": 2, ".pending-2": 3, "manifest.json": 3,
				"payload": 4, "trust": 4, "channel": 4, ".owner.lock": 5, ".service-host.lock": 5, installationMarker: 7,
			} {
				_, err := os.Lstat(filepath.Join(root, name))
				if cut <= through && err != nil || cut > through && !errors.Is(err, os.ErrNotExist) {
					t.Errorf("wrong lifetime of %s before step %d", name, cut)
				}
			}
			if cut == 8 {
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
			case 6, 7:
				seen++
				if err := b.Lock(ctx); err != ReasonInstallationBusy {
					t.Fatalf("record did not exclude second removal at step %d", step)
				}
			case 8:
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
			if step == 2 {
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
				case change == "owner" && step == 6:
					requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, ".owner.lock"), nil, 0600))
				case change == "record" && step == 6:
					path := filepath.Join(root, installationMarker)
					requireInstallationPublishFixture(t, os.Remove(path))
					requireInstallationPublishFixture(t, os.WriteFile(path, r.view.raw, 0600))
				case change == "root" && step == 8:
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
