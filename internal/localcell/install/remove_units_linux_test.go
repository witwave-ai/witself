package install

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"golang.org/x/sys/unix"
)

// Put the whole login beside the cell so removeUnchanged covers both.
func removeLogin(t *testing.T, root string) string {
	t.Helper()
	home := filepath.Join(filepath.Dir(root), "login")
	removeMust(t, os.Mkdir(home, 0700))
	for key, dir := range map[string]string{
		"HOME": ".", "WITSELF_HOME": ".witself", "DSH_HOME": ".dsh",
		"XDG_CONFIG_HOME": "config", "XDG_RUNTIME_DIR": "runtime", "XDG_DATA_HOME": "data",
		"XDG_CONFIG_DIRS": "etc", "XDG_DATA_DIRS": "share", "SYSTEMD_UNIT_PATH": "extra",
	} {
		t.Setenv(key, filepath.Join(home, dir))
	}
	return home
}

const removeUnit = "witself-cell-" + removeID + ".service"

func TestRemoveOffline(t *testing.T) {
	r, manager := removeFixture(t)
	home := removeLogin(t, r.Root)
	removeServiceRecord(t, r.Root, "systemd-user")
	manager.inspectErr = localcell.ErrServiceManagerUnavailable
	removeWrite(t, home, "config/systemd/user/other.service", nil)
	before := removeSnapshot(t, home)
	removeGone(t, r, "account")
	if !maps.Equal(before, removeSnapshot(t, home)) || !slices.Equal(manager.calls, []string{"inspect", "inspect"}) {
		t.Fatal("changed login or missed a manager inspection")
	}
}

func TestRemoveOfflineUnits(t *testing.T) {
	for _, path := range []string{
		"config/systemd/user", ".config/systemd/user", "runtime/systemd/user",
		"config/systemd/user/default.target.wants", ".config/systemd/user/default.target.wants",
		"config/systemd/user.control", ".config/systemd/user.control", "runtime/systemd/user.control",
		"runtime/systemd/transient", "runtime/systemd/generator.early", "runtime/systemd/generator", "runtime/systemd/generator.late",
		"data/systemd/user", ".local/share/systemd/user", "etc/systemd/user", "share/systemd/user", "extra",
	} {
		t.Run(path, func(t *testing.T) {
			r, manager := removeFixture(t)
			home := removeLogin(t, r.Root)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.inspectErr = fmt.Errorf("bus: %w", localcell.ErrServiceManagerUnavailable)
			removeWrite(t, home, filepath.Join(path, removeUnit), nil)
			removeUnchanged(t.Context(), t, r, RemoveManagerUnavailable, "account")
			if !slices.Equal(manager.calls, []string{"inspect"}) {
				t.Fatal("did not ask the manager first")
			}
		})
	}
}

func TestRemoveOfflineSystemPaths(t *testing.T) {
	removeLogin(t, filepath.Join(t.TempDir(), "root"))
	dirs := removeUnitDirectories()
	for _, path := range []string{
		"/etc/systemd/user", "/etc/xdg/systemd/user", "/run/systemd/user",
		"/usr/local/lib/systemd/user", "/usr/lib/systemd/user", "/lib/systemd/user",
		"/usr/local/share/systemd/user", "/usr/share/systemd/user",
		fmt.Sprintf("/run/user/%d/systemd/user", os.Getuid()),
	} {
		if !slices.Contains(dirs, path) {
			t.Errorf("missing system unit directory %s", path)
		}
	}
}

func TestRemoveOfflineHomes(t *testing.T) {
	current, err := user.LookupId(fmt.Sprint(os.Getuid()))
	removeMust(t, err)
	for _, name := range []string{"different", "unset"} {
		t.Run(name, func(t *testing.T) {
			home := removeLogin(t, filepath.Join(t.TempDir(), "root"))
			homes := []string{current.HomeDir}
			if name == "unset" {
				removeMust(t, os.Unsetenv("HOME"))
			} else {
				homes = append(homes, home)
			}
			dirs := removeUnitDirectories()
			for _, base := range homes {
				for _, path := range []string{".config/systemd/user", ".config/systemd/user.control", ".local/share/systemd/user"} {
					if !slices.Contains(dirs, filepath.Join(base, path)) {
						t.Errorf("missing home search path %s", path)
					}
				}
			}
		})
	}
}

func TestRemoveOfflineSearch(t *testing.T) {
	for _, scenario := range []string{"XDG_CONFIG_HOME", "XDG_DATA_DIRS", "SYSTEMD_UNIT_PATH", "multiple", "requires", "upholds", "registered", "record_link", "record_directory"} {
		t.Run(scenario, func(t *testing.T) {
			r, manager := removeFixture(t)
			home := removeLogin(t, r.Root)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.inspectErr = localcell.ErrServiceManagerUnavailable
			switch scenario {
			case "XDG_CONFIG_HOME", "SYSTEMD_UNIT_PATH":
				t.Setenv(scenario, "relative")
			case "XDG_DATA_DIRS":
				t.Setenv(scenario, filepath.Join(home, "share")+":relative")
			case "multiple":
				t.Setenv("XDG_DATA_DIRS", filepath.Join(home, "first")+":"+filepath.Join(home, "second"))
				removeWrite(t, home, filepath.Join("second/systemd/user", removeUnit), nil)
			case "requires", "upholds":
				dir := filepath.Join(home, "extra", "default.target."+scenario)
				removeMust(t, os.MkdirAll(dir, 0700))
				removeMust(t, os.Symlink("missing", filepath.Join(dir, removeUnit)))
			case "registered":
				manager.registered = true
			case "record_link":
				removeMust(t, os.Symlink("missing", filepath.Join(r.Root, "service/registered")))
			case "record_directory":
				removeMust(t, os.Mkdir(filepath.Join(r.Root, "service/registered"), 0700))
			}
			want := RemoveManagerUnavailable
			if scenario == "record_link" || scenario == "record_directory" {
				want = RemoveServiceConflict
			}
			removeUnchanged(t.Context(), t, r, want, "account")
			if !slices.Equal(manager.calls, []string{"inspect"}) {
				t.Fatal("offline doubt survived the initial inspection")
			}
		})
	}
}

func TestRemoveOfflineFIFO(t *testing.T) {
	for _, name := range []string{"extra", "extra/a.wants", "extra/a.requires", "extra/a.upholds"} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			r, manager := removeFixture(t)
			home := removeLogin(t, r.Root)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.inspectErr = localcell.ErrServiceManagerUnavailable
			path := filepath.Join(home, name)
			removeMust(t, os.MkdirAll(filepath.Dir(path), 0700))
			removeMust(t, unix.Mkfifo(path, 0600))
			parent := filepath.Dir(r.Root)
			before := removeSnapshot(t, parent)
			// Allow many times the cost of creating and walking this fixture.
			limit := time.Since(start) * 100
			done := make(chan error, 1)
			go func() {
				_, err := Remove(t.Context(), r)
				done <- err
			}()
			select {
			case err := <-done:
				if err != RemoveManagerUnavailable || !maps.Equal(before, removeSnapshot(t, parent)) {
					t.Fatal("FIFO did not preserve the installation and login")
				}
			case <-time.After(limit):
				// Release a blocking reader before cleaning up the fixture.
				f, err := os.OpenFile(path, os.O_RDWR|unix.O_NONBLOCK, 0)
				removeMust(t, err)
				defer func() { _ = f.Close() }()
				select {
				case <-done:
					t.Fatal("removal waited for a FIFO writer")
				case <-time.After(limit):
					t.Fatal("removal still blocked after opening the FIFO")
				}
			}
		})
	}
}

func TestRemoveOfflineGuards(t *testing.T) {
	for _, scenario := range []string{"link", "enabled", "directory", "dangling_parent", "unreadable", "service_unreadable", "host", "missing_lock", "child", "late_unit", "manager_returns"} {
		t.Run(scenario, func(t *testing.T) {
			r, manager := removeFixture(t)
			home := removeLogin(t, r.Root)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.inspectErr = localcell.ErrServiceManagerUnavailable
			want := RemoveManagerUnavailable
			dir := filepath.Join(home, "config/systemd/user")
			switch scenario {
			case "link", "enabled":
				if scenario == "enabled" {
					dir = filepath.Join(dir, "default.target.wants")
				}
				removeMust(t, os.MkdirAll(dir, 0700))
				removeMust(t, os.Symlink("missing", filepath.Join(dir, removeUnit)))
			case "directory":
				removeMust(t, os.MkdirAll(filepath.Join(dir, removeUnit), 0700))
			case "dangling_parent":
				removeMust(t, os.Symlink("missing", filepath.Join(home, "config")))
			case "unreadable", "service_unreadable":
				if scenario == "service_unreadable" {
					dir = filepath.Join(r.Root, "service")
				}
				removeMust(t, os.MkdirAll(dir, 0700))
				parent := filepath.Dir(r.Root)
				before := removeSnapshot(t, parent)
				removeMust(t, os.Chmod(dir, 0100))
				_, err := Remove(t.Context(), r)
				info, statErr := os.Stat(dir)
				removeMust(t, os.Chmod(dir, 0700))
				if err != want || statErr != nil || info.Mode().Perm() != 0100 || !maps.Equal(before, removeSnapshot(t, parent)) {
					t.Fatal("unreadable directory did not preserve the cell and login")
				}
				return
			case "host":
				removeHeld(t, r.Root, ".service-host.lock")
				want = RemoveBusy
				// The final removal lock would also report busy. Require the
				// earlier refusal, before reconciliation or repair can run.
				parent := filepath.Dir(r.Root)
				before := removeSnapshot(t, parent)
				cell, err := localcell.New(localcell.Config{Root: r.Root})
				removeMust(t, err)
				first, err := cell.Inspect(t.Context())
				removeMust(t, err)
				_, err = removeInspectService(t.Context(), r.Root, r.InstallationID, cell, first)
				if err != want || !maps.Equal(before, removeSnapshot(t, parent)) {
					t.Fatal("host contention must stop removal at inspection")
				}
			case "missing_lock":
				want = RemoveBusy
				removeMust(t, os.Remove(filepath.Join(r.Root, ".service-host.lock")))
			case "child":
				want = RemoveBusy
				pid := removeChild(t)
				start, _ := removeChildIdentity(t, pid)
				removeProcess(t, r.Root, "server", pid, start)
			case "late_unit", "manager_returns":
				if scenario == "manager_returns" {
					want = RemoveServiceConflict
				}
				manager.onInspect = func() {
					if len(manager.calls) == 2 {
						if scenario == "manager_returns" {
							manager.inspectErr, manager.registered = nil, true
						} else {
							for _, name := range []string{".owner.lock", ".service-host.lock"} {
								g, err := lockfile.AcquireExisting(t.Context(), r.Root, name)
								_ = g.Close()
								if !errors.Is(err, lockfile.ErrBusy) {
									t.Fatalf("recheck without %s", name)
								}
							}
							t.Setenv("SYSTEMD_UNIT_PATH", filepath.Join(home, "late"))
						}
					}
				}
				removeWrite(t, home, filepath.Join("late", removeUnit), nil)
			}
			removeUnchanged(t.Context(), t, r, want, "account")
			if manager.onInspect != nil && len(manager.calls) != 2 {
				t.Fatal("missed the locked recheck")
			}
		})
	}
}

func TestRemoveOfflineAfterBootCleanup(t *testing.T) {
	r, manager := removeFixture(t)
	home := removeLogin(t, r.Root)
	removeServiceRecord(t, r.Root, "systemd-user")
	removeProcess(t, r.Root, "server", removeChild(t), "linux:previous:1")
	removeWrite(t, home, filepath.Join("late", removeUnit), nil)
	manager.inspectErr = localcell.ErrServiceManagerUnavailable
	manager.onInspect = func() {
		if len(manager.calls) == 2 {
			t.Setenv("SYSTEMD_UNIT_PATH", filepath.Join(home, "late"))
		}
	}
	parent := filepath.Dir(r.Root)
	want := removeSnapshot(t, parent)
	delete(want, filepath.Join(r.Root, "run/server.json"))
	if _, err := Remove(t.Context(), r); err != RemoveFailed || !maps.Equal(want, removeSnapshot(t, parent)) {
		t.Fatal("late unit after old-boot cleanup must report possible deletion")
	}
}
