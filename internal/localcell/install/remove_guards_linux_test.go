package install

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestRemoveLastGuards(t *testing.T) {
	for _, change := range []string{"cell_lock", "inspect_error", "foreground"} {
		t.Run(change, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.registered = true
			cell, err := localcell.New(localcell.Config{Root: r.Root})
			removeMust(t, err)
			before := removeSnapshot(t, r.Root)
			checked := false
			manager.onInspect = func() {
				if len(manager.calls) != 3 {
					return
				}
				checked = true
				switch change {
				case "cell_lock":
					hold, err := cell.HoldForRemoval(t.Context())
					if hold != nil {
						_ = hold.Close()
					}
					if err != localcell.ErrLocked {
						t.Fatalf("third adapter call entered the cell: got %v, want ErrLocked", err)
					}
				case "inspect_error":
					manager.inspectErr = errors.New("last question failed")
				}
			}
			if change == "foreground" {
				manager.onRemove = func(localcell.ServiceDescriptor) {
					removeServiceRecord(t, r.Root, "foreground")
					before = removeSnapshot(t, r.Root)
				}
			}
			_, err = Remove(t.Context(), r)
			switch change {
			case "cell_lock":
				if !checked || err != nil {
					t.Fatalf("missing locked third call or incomplete deletion: checked=%t err=%v", checked, err)
				}
			case "inspect_error":
				if !checked || err != RemoveFailed || !maps.Equal(before, removeSnapshot(t, r.Root)) {
					t.Fatalf("third-call error did not preserve the installation with failed: %v", err)
				}
			case "foreground":
				if checked || err != RemoveFailed || !maps.Equal(before, removeSnapshot(t, r.Root)) {
					t.Fatalf("foreground rewrite during unregister admitted deletion: %v", err)
				}
			}
		})
	}
}

// These callbacks are private to two other packages. Replace them only on
// fresh, unshared instances, without exposing a production override for a
// mount check or a service manager command.
func removeReplaceCallback(t *testing.T, instance any, name string, replacement any) {
	t.Helper()
	field := reflect.ValueOf(instance).Elem().FieldByName(name)
	fn := reflect.ValueOf(replacement)
	if !field.CanAddr() || field.Kind() != reflect.Func || !fn.Type().AssignableTo(field.Type()) {
		t.Fatalf("cannot replace %s callback", name)
	}
	reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem().Set(fn)
}

func removeDeviceLook(t *testing.T, look func(string, uint64) uint64) {
	t.Helper()
	old := removeOpen
	t.Cleanup(func() { removeOpen = old })
	removeOpen = func(root string) (*trust.Removal, error) {
		r, err := old(root)
		if err == nil {
			removeReplaceCallback(t, r, "device", func(dir *os.File) (uint64, error) {
				info, err := dir.Stat()
				if err != nil {
					return 0, err
				}
				return look(dir.Name(), uint64(info.Sys().(*syscall.Stat_t).Dev)), nil
			})
		}
		return r, err
	}
}

// A removal that is cut off after its mark leaves an unfinished cell whose other
// data still stands, and the next removal finishes.
func TestRemoveCutAfterMark(t *testing.T) {
	r, _ := removeFixture(t)
	removeServiceRecord(t, r.Root, "foreground")
	removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
	removeWrite(t, r.Root, "pg/base/1", []byte("data"))
	gone := func(name string) bool {
		_, err := os.Lstat(filepath.Join(r.Root, name))
		return errors.Is(err, os.ErrNotExist)
	}
	cut, reached := true, false
	removeDeviceLook(t, func(path string, device uint64) uint64 {
		if cut && path == filepath.Join(r.Root, "pg") && gone("pg/PG_VERSION") {
			reached = true
			return device + 1
		}
		return device
	})
	if _, err := Remove(t.Context(), r); err != RemoveFailed || !reached {
		t.Fatalf("the removal was not cut off after its mark: %v", err)
	}
	if !gone(removeDescriptor) || string(fixtureBytes(t, filepath.Join(r.Root, "pg/base/1"))) != "data" {
		t.Fatal("the cut left a service record or took other data")
	}
	if s, err := Status(t.Context(), r.Root); err != nil || s.State != "unfinished" {
		t.Fatalf("state after the cut = %q, error %v", s.State, err)
	}
	cut = false
	removeGone(t, r, "account")
}

func TestRemoveForeignDevice(t *testing.T) {
	for _, name := range []string{"logs", "home/a/b/shared", "pg/base/1", "payload/generation/bin"} {
		t.Run(name, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.registered = true
			removeWrite(t, r.Root, name+"/keep", []byte("outside"))
			if name == "payload/generation/bin" {
				dir := filepath.Join(r.Root, "payload/generation")
				removeMust(t, os.Chmod(dir, 0500))
				t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			}
			mounted, seen := true, false
			removeDeviceLook(t, func(path string, device uint64) uint64 {
				if mounted && path == filepath.Join(r.Root, name) {
					seen = true
					return device + 1
				}
				return device
			})
			removeUnchanged(t.Context(), t, r, RemoveForeignContent, "")
			if !seen || len(manager.calls) != 0 || !manager.registered {
				t.Fatal("device check missed mount or changed the unit")
			}
			mounted = false
			removeGone(t, r, "account")
			if manager.registered || !slices.Equal(manager.calls, []string{"inspect", "remove", "inspect"}) {
				t.Fatal("retry after unmount missed the unit")
			}
		})
	}
}

func TestRemoveSealedDirectories(t *testing.T) {
	for _, name := range []string{"home/cache", "pg/base/1", "payload/generation/bin", "trust/extra"} {
		t.Run(name, func(t *testing.T) {
			r, _ := removeFixture(t)
			removeWrite(t, r.Root, name+"/file", nil)
			dir := filepath.Join(r.Root, name)
			removeMust(t, os.Chmod(dir, 0500))
			t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
			if name == "payload/generation/bin" {
				removeMust(t, os.Chmod(filepath.Dir(dir), 0500))
				t.Cleanup(func() { _ = os.Chmod(filepath.Dir(dir), 0700) })
			}
			removeGone(t, r, "account")
		})
	}
}

func TestRemoveFenceModes(t *testing.T) {
	for i := range trust.InstallationFenceLocations("") {
		for _, kind := range []string{"directory", "lock", "special", "hardlink", "symlink"} {
			t.Run(fmt.Sprintf("%d/%s", i, kind), func(t *testing.T) {
				r, manager := removeFixture(t)
				manager.registered = true
				removeServiceRecord(t, r.Root, "systemd-user")
				fence := trust.InstallationFenceLocations(r.Root)[i]
				path := filepath.Join(fence.Dir, fence.Name)
				switch kind {
				case "directory":
					removeMust(t, os.Chmod(fence.Dir, 0500))
					t.Cleanup(func() { _ = os.Chmod(fence.Dir, 0700) })
				case "lock":
					removeMust(t, os.Chmod(path, 0400))
				case "special":
					removeMust(t, os.Chmod(path, os.ModeSticky|0600))
				case "hardlink":
					removeMust(t, os.Link(path, filepath.Join(filepath.Dir(r.Root), "other")))
				case "symlink":
					removeMust(t, os.Remove(path))
					removeMust(t, os.Symlink(filepath.Join(r.Root, "manifest.json"), path))
				}
				removeUnchanged(t.Context(), t, r, RemoveUnreadable, "")
				if len(manager.calls) != 0 || !manager.registered {
					t.Fatal("invalid fence reached the adapter")
				}
			})
		}
	}
}

func TestRemoveInspectionGuards(t *testing.T) {
	for _, row := range []struct {
		name    string
		want    RemoveReason
		account string
	}{
		{"first_cancel", RemoveCancelled, "account"},
		{"last_cancel", RemoveCancelled, "account"},
		{"no_owner", RemoveFailed, "account"},
		{"no_manifest", RemoveUnreadable, ""},
		{"late_pg", RemoveFailed, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, manager := removeFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			switch row.name {
			case "first_cancel":
				removeManifest(t, r.Root, "other")
				removeDeviceLook(t, func(_ string, device uint64) uint64 {
					cancel()
					return device
				})
			case "last_cancel":
				removeServiceRecord(t, r.Root, "systemd-user")
				manager.registered = true
				manager.onInspect = func() {
					if len(manager.calls) == 3 {
						cancel()
						manager.inspectErr = errors.New("inspection interrupted")
					}
				}
			case "no_owner":
				removeMust(t, os.Remove(filepath.Join(r.Root, ".owner.lock")))
			case "no_manifest", "late_pg":
				removeMust(t, os.Remove(filepath.Join(r.Root, "manifest.json")))
				if row.name == "late_pg" {
					looks := 0
					removeDeviceLook(t, func(path string, device uint64) uint64 {
						if path == filepath.Join(r.Root, "run") {
							looks++
							if looks == 2 {
								removeWrite(t, r.Root, "pg/data", nil)
							}
						}
						return device
					})
					_, err := Remove(ctx, r)
					if _, statErr := os.Stat(filepath.Join(r.Root, "pg/data")); err != row.want || statErr != nil {
						t.Fatalf("late PostgreSQL data lost or admitted: %v", err)
					}
					return
				}
				removeWrite(t, r.Root, "pg/data", nil)
			}
			removeUnchanged(ctx, t, r, row.want, row.account)
		})
	}
}
