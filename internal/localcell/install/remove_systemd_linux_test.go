package install

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
)

// Exercise the real ownership check, descriptor read and drain. An owned
// file with LoadState=not-found is a registration that has not been loaded.
func removeSystemd(t *testing.T, root string, show func(int) error) string {
	t.Helper()
	home, runtimeDir := t.TempDir(), t.TempDir()
	// The unit check refuses group-writable parents, whatever the umask made.
	removeMust(t, os.Chmod(home, 0700))
	removeMust(t, os.Chmod(runtimeDir, 0700))
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	removeServiceRecord(t, root, "systemd-user")
	cell, err := localcell.New(localcell.Config{Root: root})
	removeMust(t, err)
	d, err := cell.ServiceDescriptor()
	removeMust(t, err)
	unit, err := localcell.RenderSystemdUserUnit(d)
	removeMust(t, err)
	name := ".config/systemd/user/witself-cell-" + removeID + ".service"
	removeWrite(t, home, name, unit)
	a := localcell.NewServiceAdapter()
	queries := 0
	removeReplaceCallback(t, a, "command", func(_ context.Context, _ string, args ...string) ([]byte, error) {
		switch {
		case slices.Contains(args, "--property=Version"), slices.Contains(args, "Version"):
			return nil, nil
		case slices.Contains(args, "show"):
			queries++
			if err := show(queries); err != nil {
				return nil, err
			}
			return []byte("Id=" + filepath.Base(name) + "\nLoadState=not-found\nFragmentPath=\nDropInPaths=\n"), nil
		default:
			t.Fatal("unexpected manager mutation")
			return nil, nil
		}
	})
	removeAdapter = func() localcell.ServiceAdapter { return a }
	return home
}

func TestRemoveSystemdFailure(t *testing.T) {
	for _, source := range []string{"owner", "operation", "child", "host", "first_cancel"} {
		t.Run(source, func(t *testing.T) {
			r, _ := removeFixture(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := RemoveBusy
			if source == "first_cancel" {
				want = RemoveCancelled
			}
			triggered := false
			home := removeSystemd(t, r.Root, func(query int) error {
				if source == "first_cancel" {
					triggered = true
					cancel()
					return errors.New("manager cancelled")
				}
				// Remove asks the adapter to inspect again before its drain.
				if query == 2 {
					triggered = true
					switch source {
					case "owner":
						removeHeld(t, r.Root, ".owner.lock")
					case "operation":
						removeHeld(t, filepath.Join(r.Root, "run"), "operation.lock")
					case "child":
						removeProcess(t, r.Root, "server", removeChild(t), "wrong")
					case "host":
						removeHeld(t, r.Root, ".service-host.lock")
					}
				}
				return nil
			})
			before := removeSnapshot(t, home)
			result, err := Remove(ctx, r)
			if !triggered || err != want || result.AccountID != "account" {
				t.Fatalf("systemd %s: reached=%t got %v, want %v", source, triggered, err, want)
			}
			if _, err := os.Stat(filepath.Join(r.Root, removeMarker)); err != nil || !maps.Equal(before, removeSnapshot(t, home)) {
				t.Fatal("manager failure removed installation or changed unit")
			}
		})
	}
}

func TestRemoveSystemdUpdateBeforeDrain(t *testing.T) {
	for _, row := range []struct {
		name    string
		earlier bool
		plant   func(*testing.T, string)
		want    RemoveReason
	}{
		{"line", false, func(t *testing.T, root string) { removeOpenOperation(t, root, "update") }, RemoveUnfinished},
		{"fence", false, removeMaintenanceFence, RemoveUnfinished},
		{"after_boot_cleanup", true, removeMaintenanceFence, RemoveFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
			if row.earlier {
				removeProcess(t, r.Root, "worker", exitedRemovalPID(t), "linux:previous:1")
			}
			var before map[string]removeEntry
			home := removeSystemd(t, r.Root, func(query int) error {
				if query == 2 {
					// The initial inspection and any earlier-boot cleanup
					// have finished. The adapter has yet to write stopped.
					_, err := os.Lstat(filepath.Join(r.Root, "run/worker.json"))
					if !errors.Is(err, os.ErrNotExist) {
						t.Fatal("old boot cleanup did not precede the drain")
					}
					row.plant(t, r.Root)
					before = removeSnapshot(t, r.Root)
				}
				return nil
			})
			units := removeSnapshot(t, home)
			got, err := Remove(t.Context(), r)
			if before == nil || err != row.want || got != (RemoveResult{AccountID: "account"}) ||
				!maps.Equal(before, removeSnapshot(t, r.Root)) || !maps.Equal(units, removeSnapshot(t, home)) {
				t.Fatalf("pre-drain refusal got %v with %+v, want %v and no subsequent effect", err, got, row.want)
			}
		})
	}
}
