package install

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// Use the native plan, file creation, enablement checks and unregister path.
// Stand in for the manager commands and the running host only.
func TestRegistrationLifecycle(t *testing.T) {
	for _, scenario := range []string{"cancel", "lost", "unregister", "other_login", "healthy", "late_record", "changed_descriptor", "changed_installation"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r, manager := serviceFixture(t)
			home := removeLogin(t, r.Root)
			removeMust(t, os.Mkdir(filepath.Join(home, "runtime"), 0700))
			payload := removeStage(t, r.Root)
			dir := filepath.Join(home, "config", "systemd", "user")
			unit := filepath.Join(dir, removeUnit)
			link := filepath.Join(dir, "default.target.wants", removeUnit)
			record := filepath.Join(r.Root, registrationRecord)
			check := func() {
				t.Helper()
				info, err := os.Lstat(record)
				if err != nil || info.Mode() != 0600 || string(fixtureBytes(t, record)) != "v1\x00"+unit+"\x00"+link {
					t.Fatal("missing private record with the planned unit and link")
				}
			}
			adapter := localcell.NewServiceAdapter()
			inspections, commands := 0, 0
			removeReplaceCallback(t, adapter, "command", func(_ context.Context, _ string, args ...string) ([]byte, error) {
				commands++
				switch {
				case slices.Contains(args, "--property=Version"), slices.Contains(args, "Version"), slices.Contains(args, "daemon-reload"):
					return nil, nil
				case slices.Contains(args, "show"):
					inspections++
					if inspections == 2 { // Apply re-inspects before creating anything.
						check()
						if scenario == "cancel" {
							cancel()
							return nil, context.Canceled
						}
						if scenario == "lost" {
							return nil, errors.New("manager lost")
						}
					}
					return []byte("Id=" + removeUnit + "\nLoadState=not-found\nFragmentPath=\nDropInPaths=\n"), nil
				case slices.Contains(args, "enable"):
					removeMust(t, os.MkdirAll(filepath.Dir(link), 0700))
					return nil, os.Symlink(unit, link)
				case slices.Contains(args, "disable"):
					return nil, os.Remove(link)
				case slices.Equal(args, []string{"--user", "reset-failed", removeUnit}):
					return nil, errors.New("unit is not loaded")
				default:
					t.Fatal("unexpected manager command")
					return nil, nil
				}
			})
			c := serviceDefaults()
			c.manager = func() localcell.ServiceAdapter { return adapter }
			c.mainPID = func(context.Context, string) int { return 42 }
			c.peer = c.mainPID
			c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
				return localcell.ServiceStatus{Healthy: true, State: "running", DesiredState: "running", Generation: payload.Generation}, nil
			}
			c.status = func(context.Context, string) (StatusResult, error) {
				return StatusResult{InstallationID: r.InstallationID, Ready: true, State: "running", Endpoint: "http://127.0.0.1:29991"}, nil
			}
			var observed map[string]removeEntry
			if scenario == "late_record" {
				// Another login records its paths after the first look,
				// while this registration prepares.
				prepare := c.prepare
				c.prepare = func(ctx context.Context, root, installationID string) error {
					err := prepare(ctx, root, installationID)
					previous := filepath.Join(home, "previous", "systemd", "user")
					removeWrite(t, r.Root, registrationRecord, []byte("v1\x00"+filepath.Join(previous, removeUnit)+"\x00"+filepath.Join(previous, "default.target.wants", removeUnit)))
					observed = removeSnapshot(t, filepath.Dir(r.Root))
					return err
				}
			}
			// The registration must use the adapter's captured folder.
			t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "other"))
			got, err := c.run(ctx, r.Root, true)
			if scenario == "late_record" {
				d := serviceDescriptor(t, r.Root)
				if err != ServiceConflict || !got.MayHaveChanged || observed == nil || d.DesiredState != "stopped" || d.Revision != 1 ||
					!maps.Equal(observed, removeSnapshot(t, filepath.Dir(r.Root))) {
					t.Fatal("a conflicting record did not stop registration before its intent changed")
				}
				return
			}
			check()
			switch scenario {
			case "cancel", "lost":
				want := ServiceManagerUnavailable
				if scenario == "cancel" {
					want = ServiceCancelled
				}
				if inspections != 2 || err != want {
					t.Fatalf("registration stopped at inspection %d with %v", inspections, err)
				}
			case "unregister":
				removeMust(t, err)
				d := serviceDescriptor(t, r.Root)
				removeMust(t, adapter.Remove(ctx, d))
				check()
			case "other_login":
				removeMust(t, err)
				before := removeSnapshot(t, filepath.Dir(r.Root))
				c.manager = localcell.NewServiceAdapter
				got, err = c.run(ctx, r.Root, true)
				if err != ServiceConflict || got.MayHaveChanged || !maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
					t.Fatal("registration accepted different paths or changed the cell or login")
				}
				removeUnchanged(ctx, t, r, RemoveServiceConflict, "account")
				if !slices.Equal(manager.calls, []string{"inspect"}) {
					t.Fatal("missed first online inspection")
				}
				return
			case "changed_descriptor", "changed_installation":
				removeMust(t, err)
				removeMust(t, os.Remove(record))
				status, calls := c.status, 0
				c.status = func(ctx context.Context, root string) (StatusResult, error) {
					// The confirmation reads status after its descriptor check.
					if calls++; calls == 2 {
						changeInstallation(t, r.Root, scenario)
						observed = removeSnapshot(t, filepath.Dir(r.Root))
					}
					return status(ctx, root)
				}
				got, err := c.run(ctx, r.Root, true)
				if err != ServiceConflict || got.MayHaveChanged || got.AlreadyHealthy || observed == nil || !maps.Equal(observed, removeSnapshot(t, filepath.Dir(r.Root))) {
					t.Fatal("a healthy repeat recorded paths for a changed installation")
				}
				return
			case "healthy":
				removeMust(t, err)
				removeMust(t, os.Remove(record))
				before := removeSnapshot(t, filepath.Dir(r.Root))
				commands = 0
				got, err = c.run(ctx, r.Root, true)
				if err != nil || !got.AlreadyHealthy || !got.MayHaveChanged {
					t.Fatal("healthy repeat did not backfill")
				}
				if commands != 6 {
					t.Fatalf("healthy backfill ran %d manager commands, want 6 for the two health inspections", commands)
				}
				check()
				after := removeSnapshot(t, filepath.Dir(r.Root))
				delete(after, record)
				if !maps.Equal(before, after) {
					t.Fatal("healthy backfill changed other files")
				}
				old, err := os.Lstat(record)
				removeMust(t, err)
				commands = 0
				got, err = c.run(ctx, r.Root, true)
				next, statErr := os.Lstat(record)
				if err != nil || !got.AlreadyHealthy || got.MayHaveChanged || statErr != nil || !os.SameFile(old, next) || !old.ModTime().Equal(next.ModTime()) {
					t.Fatal("healthy repeat rewrote the record")
				}
				if commands != 6 {
					t.Fatalf("healthy repeat ran %d manager commands, want 6 for the two health inspections", commands)
				}
				return
			}
			for _, path := range []string{unit, link} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("manager left an entry behind")
				}
			}
			manager.inspectErr = localcell.ErrServiceManagerUnavailable
			before := removeSnapshot(t, home)
			removeGone(t, r, "account")
			if !maps.Equal(before, removeSnapshot(t, home)) || !slices.Equal(manager.calls, []string{"inspect", "inspect"}) {
				t.Fatal("offline removal changed the login or missed an inspection")
			}
		})
	}
}

func TestRepairAdmission(t *testing.T) {
	for _, name := range []string{"empty_root", "missing_owner", "missing_operation", "held_operation", "replaced_unit", "replaced_link"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			r, _ := serviceFixture(t)
			home := removeLogin(t, r.Root)
			removeMust(t, os.Mkdir(filepath.Join(home, "runtime"), 0700))
			removeStage(t, r.Root)
			removeMust(t, serviceDefaults().prepare(ctx, r.Root, r.InstallationID))
			cell, err := localcell.New(localcell.Config{Root: r.Root})
			removeMust(t, err)
			removeMust(t, cell.SetServiceDesiredState(ctx, "running"))
			d := serviceDescriptor(t, r.Root)
			adapter := localcell.NewServiceAdapter()
			paths := plannedPaths(adapter, d)
			unit, link := paths.unit, paths.link
			want, err := localcell.RenderSystemdUserUnit(d)
			removeMust(t, err)
			removeWrite(t, filepath.Dir(unit), filepath.Base(unit), want)
			removeMust(t, os.Mkdir(filepath.Dir(link), 0700))
			removeMust(t, os.Symlink(unit, link))
			commands := 0
			removeReplaceCallback(t, adapter, "command", func(_ context.Context, _ string, args ...string) ([]byte, error) {
				commands++
				switch {
				case slices.Contains(args, "--property=Version"), slices.Contains(args, "Version"):
					return nil, nil
				case slices.Contains(args, "show"):
					return []byte("Id=" + removeUnit + "\nLoadState=not-found\nFragmentPath=\nDropInPaths=\n"), nil
				default:
					t.Fatal("unexpected manager command")
					return nil, nil
				}
			})
			observation, err := adapter.Inspect(ctx, d)
			if err != nil || !observation.Owned || !observation.Registered {
				t.Fatalf("initial inspection = %+v, %v", observation, err)
			}

			var removed, replaced string
			step := "enablement_repair:root"
			wantErr := localcell.ErrServiceOwnershipConflict
			run := filepath.Join(r.Root, "run")
			switch name {
			case "empty_root":
				// Leave behind the directory with no installation or locks in it.
				moved := r.Root + "-old"
				removeMust(t, os.Rename(r.Root, moved))
				t.Cleanup(func() {
					removeMust(t, os.RemoveAll(r.Root))
					removeMust(t, os.Rename(moved, r.Root))
				})
				removeMust(t, os.Mkdir(r.Root, 0700))
			case "missing_owner":
				removed = filepath.Join(r.Root, ".owner.lock")
			case "missing_operation":
				removed = filepath.Join(run, "operation.lock")
			case "held_operation":
				removeHeld(t, run, "operation.lock")
				serviceGuard(t, r.Root, ".owner.lock", false)
				step, wantErr = "", localcell.ErrLocked
			case "replaced_unit":
				removeMust(t, os.Remove(unit))
				removeMust(t, os.WriteFile(unit, []byte("foreign unit"), 0600))
				replaced, step = unit, "unit_file:content"
			case "replaced_link":
				removeMust(t, os.Remove(link))
				removeMust(t, os.Symlink(unit+".foreign", link))
				replaced, step = link, "enablement_link:target"
			}
			if removed != "" {
				removeMust(t, os.Remove(removed))
			}
			if replaced != "" {
				removeReplaceCallback(t, adapter, "inspectFile", func(path string) (os.FileInfo, error) {
					if path == replaced {
						serviceGuard(t, r.Root, ".owner.lock", true)
					}
					return os.Lstat(path)
				})
			}
			before := removeSnapshot(t, filepath.Dir(unit))
			commands = 0
			changed, err := adapter.(systemdEnablementRepairer).RepairEnablement(ctx, d)
			switch name {
			case "missing_owner":
				serviceGuard(t, run, "operation.lock", false)
			case "missing_operation", "held_operation":
				serviceGuard(t, r.Root, ".owner.lock", false)
			}
			if name == "empty_root" {
				entries, readErr := os.ReadDir(r.Root)
				if readErr != nil || len(entries) != 0 {
					t.Fatalf("repair repopulated the empty installation directory: %v, %v", entries, readErr)
				}
			}
			if removed != "" {
				if _, statErr := os.Lstat(removed); !errors.Is(statErr, os.ErrNotExist) {
					t.Fatalf("repair recreated a missing lock: %v", statErr)
				}
			}
			if changed || !errors.Is(err, wantErr) || !strings.Contains(err.Error(), step) || commands != 0 {
				t.Fatalf("repair returned changed=%t, err=%v after %d manager commands", changed, err, commands)
			}
			if !maps.Equal(before, removeSnapshot(t, filepath.Dir(unit))) {
				t.Fatal("refused repair changed user units")
			}
		})
	}
}

// changeInstallation changes what a confirmed healthy registration observed:
// the descriptor's intent, or the installation at the same root.
func changeInstallation(t *testing.T, root, how string) {
	t.Helper()
	if how == "changed_descriptor" {
		cell, err := localcell.New(localcell.Config{Root: root})
		removeMust(t, err)
		removeMust(t, cell.SetServiceDesiredState(t.Context(), "stopped"))
		return
	}
	moved := root + "-moved"
	removeMust(t, os.Rename(root, moved))
	t.Cleanup(func() { // Let the temporary folder remove read-only payloads.
		_ = filepath.WalkDir(moved, func(name string, entry fs.DirEntry, err error) error {
			if err == nil && entry.IsDir() {
				_ = os.Chmod(name, 0700)
			}
			return nil
		})
	})
	removeMust(t, trust.CreateInstallation(t.Context(), root, "lc_abcdefghijklmnoq"))
	removeWrite(t, root, ".owner.lock", nil)
	removeMust(t, os.Mkdir(filepath.Join(root, "service"), 0700))
}

func TestRegistrationReplacedBeforePreparation(t *testing.T) {
	const nextID = "lc_abcdefghijklmnoq"
	r, _ := serviceFixture(t)
	removeLogin(t, r.Root)
	removeStage(t, r.Root)
	c := serviceDefaults()
	prepare := c.prepare
	var before map[string]removeEntry
	c.prepare = func(ctx context.Context, root, installationID string) error {
		// Complete an independent removal and install a different stopped
		// cell at the same path after the finished check.
		_, err := Remove(ctx, r)
		removeMust(t, err)
		if _, err := os.Stat(r.Root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("first installation still present")
		}
		removeMust(t, trust.CreateInstallation(ctx, r.Root, nextID))
		removeManifest(t, r.Root, nextID)
		removeWrite(t, r.Root, ".owner.lock", nil)
		removeWrite(t, r.Root, "run/operation.lock", nil)
		removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
		removeStage(t, r.Root)
		s, err := Status(ctx, r.Root)
		if err != nil || s.InstallationID != nextID || s.State != "stopped" {
			t.Fatalf("replacement fixture invalid: %v state=%s", err, s.State)
		}
		before = serviceTree(t, r.Root)
		if installationID != r.InstallationID {
			t.Fatal("preparation did not receive the confirmed installation")
		}
		return prepare(ctx, root, installationID)
	}
	result, err := c.run(t.Context(), r.Root, true)
	if before == nil || result.InstallationID != r.InstallationID || err != ServiceConflict {
		t.Fatalf("wrong preparation boundary or refusal: %v", err)
	}
	if !maps.Equal(before, serviceTree(t, r.Root)) {
		d := serviceDescriptor(t, r.Root)
		if d.InstallationID != nextID {
			t.Fatal("wrong descriptor")
		}
		t.Fatalf("stale registration created the replacement's descriptor (revision %d) before returning %v", d.Revision, err)
	}
	if result.MayHaveChanged {
		t.Fatal("reported possible writes despite rejecting the installation before preparation")
	}
}
