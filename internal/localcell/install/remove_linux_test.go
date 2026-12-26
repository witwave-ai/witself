package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	removeID         = "lc_abcdefghijklmnop"
	removeMarker     = ".witself-installation.json"
	removeDescriptor = "service/descriptor.json"
)

type removeManager struct {
	localcell.ServiceAdapter
	calls                      []string
	registered, foreign, stays bool
	inspectErr, removeErr      error
	onRemove                   func(localcell.ServiceDescriptor)
	onInspect                  func()
}

func (m *removeManager) Inspect(context.Context, localcell.ServiceIdentity) (localcell.ServiceObservation, error) {
	m.calls = append(m.calls, "inspect")
	if m.onInspect != nil {
		m.onInspect()
	}
	return localcell.ServiceObservation{Available: true, Registered: m.registered, Owned: !m.foreign}, m.inspectErr
}

func (m *removeManager) Remove(_ context.Context, d localcell.ServiceIdentity) error {
	m.calls = append(m.calls, "remove")
	if m.onRemove != nil {
		m.onRemove(d)
	}
	m.registered = m.stays
	return m.removeErr
}

func removeMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// fixtureBytes is here, not in the amd64 fixtures, because tests for every
// Linux architecture read files with it.
func fixtureBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("fixture input unavailable")
	}
	return data
}

func removeWrite(t *testing.T, root, name string, data []byte) {
	t.Helper()
	path := filepath.Join(root, name)
	removeMust(t, os.MkdirAll(filepath.Dir(path), 0700))
	removeMust(t, os.WriteFile(path, data, 0600))
}

func removeJSON(t *testing.T, root, name string, value any) {
	t.Helper()
	raw, err := json.Marshal(value)
	removeMust(t, err)
	removeWrite(t, root, name, append(raw, '\n'))
}

func removeManifest(t *testing.T, root, id string) {
	t.Helper()
	removeJSON(t, root, "manifest.json", localcell.Manifest{
		LayoutVersion: localcell.LayoutVersion, InstallationID: id, AccountID: "account",
		Database: "witself", Role: "localcell", Installed: true,
		PostgreSQLVersion: "16.1", ServerVersion: "1.2.3", WorkerVersion: "1.2.3",
		Ports: localcell.Ports{Postgres: 16001, ServerAPI: 16002, ServerHealth: 16003, ServerMetrics: 16004, WorkerHealth: 16005, WorkerMetrics: 16006},
	})
}

func removeServiceRecord(t *testing.T, root, adapter string) {
	t.Helper()
	removeJSON(t, root, removeDescriptor, localcell.ServiceDescriptor{
		Version: 1, InstallationID: removeID, UID: strconv.Itoa(os.Geteuid()),
		Root: root, Scope: "user", Runtime: "local", Adapter: adapter,
		DesiredState: "running", ResourceProfile: "unconfigured", Revision: 1,
		Payload: localcell.ServicePayload{Generation: "fixture", Host: filepath.Join(root, "payload", "host")},
	})
}

func removeFixture(t *testing.T) (RemoveRequest, *removeManager) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_RUNTIME", "local")
	manager := &removeManager{}
	old := removeAdapter
	removeAdapter = func() localcell.ServiceAdapter { return manager }
	t.Cleanup(func() { removeAdapter = old })
	parent, err := filepath.EvalSymlinks(t.TempDir())
	removeMust(t, err)
	root := filepath.Join(parent, "cell")
	removeMust(t, trust.CreateInstallation(t.Context(), root, removeID))
	removeManifest(t, root, removeID)
	removeWrite(t, root, ".owner.lock", nil)
	removeWrite(t, root, "run/operation.lock", nil)
	return RemoveRequest{Root: root, InstallationID: removeID}, manager
}

type removeEntry struct {
	mode fs.FileMode
	data string
}

func removeSnapshot(t *testing.T, parent string) map[string]removeEntry {
	t.Helper()
	tree := map[string]removeEntry{}
	removeMust(t, filepath.WalkDir(parent, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := removeEntry{mode: info.Mode()}
		switch {
		case info.Mode().IsRegular():
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			item.data = string(raw)
		case info.Mode()&os.ModeSymlink != 0:
			item.data, err = os.Readlink(path)
		}
		tree[path] = item
		return err
	}))
	return tree
}

func removeHeld(t *testing.T, dir, name string) {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), dir, name)
	removeMust(t, err)
	t.Cleanup(func() { removeMust(t, guard.Close()) })
}

func removeOpenOperation(t *testing.T, root, op string) {
	t.Helper()
	entry := map[string]any{
		"operation": op, "step": "operation", "state": "started", "at": time.Now().UTC(),
	}
	if op == "update" {
		entry["update_id"] = "update-1"
	}
	removeJSON(t, root, "journal/operations.jsonl", entry)
}

func removeUnchanged(ctx context.Context, t *testing.T, r RemoveRequest, want RemoveReason, account string) {
	t.Helper()
	parent := filepath.Dir(r.Root)
	before := removeSnapshot(t, parent)
	got, err := Remove(ctx, r)
	if err != want || err.Error() != "remove: "+string(want) || got.AccountID != account {
		t.Fatalf("got %v (account present %t), want %v (account present %t)", err, got.AccountID != "", want, account != "")
	}
	if !maps.Equal(before, removeSnapshot(t, parent)) {
		t.Fatal("refusal changed the tree")
	}
}

func TestRemoveRefusals(t *testing.T) {
	for _, tc := range []struct {
		name    string
		want    RemoveReason
		account string
	}{
		{"absent", RemoveNotInstalled, ""},
		{"no_record", RemoveNotInstalled, ""},
		{"empty_id", RemoveRequestInvalid, ""},
		{"root_link", RemoveRequestInvalid, ""},
		{"record_link", RemoveUnreadable, ""},
		{"damaged", RemoveUnreadable, ""},
		{"other_root", RemoveUnreadable, ""},
		{"other_user", RemoveUnreadable, ""},
		{"other_id", RemoveOtherInstallation, ""},
		{"manifest_id", RemoveOtherInstallation, "account"},
		{"unknown", RemoveForeignContent, ""},
		{"empty_pending", RemoveForeignContent, ""},
		{"bad_pending", RemoveForeignContent, ""},
		{"link", RemoveForeignContent, ""},
		{"file_link", RemoveForeignContent, ""},
		{"wrong_kind", RemoveForeignContent, ""},
		{"install_descriptor", RemoveUnfinished, "account"},
		{"install_locked", RemoveBusy, "account"},
		{"update", RemoveUnfinished, "account"},
		{"start_no_service", RemoveUnfinished, "account"},
		{"service_no_manifest", RemoveServiceConflict, ""},
		{"damaged_service", RemoveServiceConflict, "account"},
		{"damaged_recovery", RemoveUnreadable, "account"},
		{"process", RemoveUnreadable, "account"},
		{"host", RemoveBusy, "account"},
		{"foreign_unit", RemoveServiceConflict, "account"},
		{"manager_error", RemoveServiceConflict, "account"},
		{"runtime", RemoveRequestInvalid, "account"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, manager := removeFixture(t)
			root := r.Root
			marker := filepath.Join(root, removeMarker)
			switch tc.name {
			case "absent":
				removeMust(t, os.RemoveAll(root))
			case "no_record":
				removeMust(t, os.Remove(marker))
			case "empty_id":
				r.InstallationID = ""
			case "root_link":
				removeMust(t, os.Rename(root, root+".real"))
				removeMust(t, os.Symlink(root+".real", root))
			case "record_link":
				removeMust(t, os.Rename(marker, marker+".real"))
				removeMust(t, os.Symlink(marker+".real", marker))
			case "damaged_recovery":
				removeWrite(t, root, "recovery/file", nil)
				removeMust(t, os.Chmod(filepath.Join(root, "recovery/file"), 0644))
			case "damaged_service":
				removeWrite(t, root, removeDescriptor, []byte("{"))
			case "damaged":
				removeWrite(t, root, removeMarker, []byte("{"))
			case "other_root", "other_user":
				path, uid := root, os.Geteuid()
				if tc.name == "other_root" {
					path += ".other"
				} else {
					uid++
				}
				raw, err := lockfile.EncodeInstallationRecord(path, strconv.Itoa(uid), removeID)
				removeMust(t, err)
				removeWrite(t, root, removeMarker, raw)
			case "other_id":
				r.InstallationID = "different"
				removeManifest(t, root, r.InstallationID)
			case "manifest_id":
				removeManifest(t, root, "different")
			case "unknown":
				removeWrite(t, root, "unknown", nil)
			case "empty_pending":
				removeWrite(t, root, ".pending-", nil)
			case "bad_pending":
				removeWrite(t, root, ".pending-3a", nil)
			case "link":
				removeMust(t, os.Symlink("run", filepath.Join(root, "logs")))
			case "file_link":
				removeMust(t, os.Symlink("manifest.json", filepath.Join(root, ".pending-3")))
			case "wrong_kind":
				removeWrite(t, root, "logs", nil)
			case "install_descriptor", "install_locked":
				removeOpenOperation(t, root, "install")
				removeServiceRecord(t, root, "foreground")
				if tc.name == "install_locked" {
					removeHeld(t, root, ".owner.lock")
				}
			case "update":
				removeOpenOperation(t, root, "update")
				removeServiceRecord(t, root, "systemd-user")
			case "start_no_service":
				removeOpenOperation(t, root, "start")
			case "process":
				removeWrite(t, root, "run/server.json", []byte("{"))
			default:
				removeServiceRecord(t, root, "systemd-user")
				switch tc.name {
				case "service_no_manifest":
					removeMust(t, os.Remove(filepath.Join(root, "manifest.json")))
				case "host":
					removeHeld(t, root, ".service-host.lock")
				case "foreign_unit":
					manager.registered, manager.foreign = true, true
				case "manager_error":
					manager.inspectErr = errors.New("manager detail")
				case "runtime":
					removeMust(t, os.Unsetenv("WITSELF_RUNTIME"))
				}
			}
			removeUnchanged(t.Context(), t, r, tc.want, tc.account)
			if slices.Contains(manager.calls, "remove") {
				t.Fatal("adapter removal on first-look refusal")
			}
		})
	}
}

func removeProcess(t *testing.T, root, component string, pid int, start string) {
	t.Helper()
	if component == "postmaster" {
		removeWrite(t, root, "pg/postmaster.pid", fmt.Appendf(nil, "%d\n%s\n1\n", pid, filepath.Join(root, "pg")))
		return
	}
	removeJSON(t, root, "run/"+component+".json", localcell.ProcessRecord{
		Root: root, Component: component, PID: pid, StartTime: start,
	})
}

func removeChild(t *testing.T) int {
	t.Helper()
	child := exec.Command("/bin/sleep", "120")
	child.Env = []string{}
	removeMust(t, child.Start())
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
	})
	return child.Process.Pid
}

func removeChildIdentity(t *testing.T, pid int) (string, bool) {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	removeMust(t, err)
	fields := strings.Fields(string(raw)[strings.LastIndexByte(string(raw), ')')+1:])
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	removeMust(t, err)
	return "linux:" + strings.TrimSpace(string(boot)) + ":" + fields[19], fields[0] != "Z" && fields[0] != "X"
}

func TestRemoveBusy(t *testing.T) {
	for _, source := range []string{"server", "worker", "postgres", "postmaster", "invalid_postmaster", "owner", "operation"} {
		t.Run(source, func(t *testing.T) {
			r, _ := removeFixture(t)
			switch source {
			case "invalid_postmaster":
				removeWrite(t, r.Root, "pg/postmaster.pid", []byte("invalid"))
			case "owner":
				removeHeld(t, r.Root, ".owner.lock")
			case "operation":
				removeHeld(t, filepath.Join(r.Root, "run"), "operation.lock")
			default:
				removeProcess(t, r.Root, source, os.Getpid(), "wrong")
			}
			removeUnchanged(t.Context(), t, r, RemoveBusy, "account")
		})
	}
	for i := range trust.InstallationFenceLocations("") {
		t.Run(fmt.Sprintf("session_%d", i), func(t *testing.T) {
			r, _ := removeFixture(t)
			lock := trust.InstallationFenceLocations(r.Root)[i]
			removeHeld(t, lock.Dir, lock.Name)
			removeUnchanged(t.Context(), t, r, RemoveBusy, "account")
		})
	}
	for _, component := range []string{"server", "postmaster"} {
		t.Run("service_"+component, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.registered = true
			pid := removeChild(t)
			removeProcess(t, r.Root, component, pid, "wrong")
			before := removeSnapshot(t, r.Root)
			cell, err := localcell.New(localcell.Config{Root: r.Root})
			removeMust(t, err)
			for attempt := range 2 {
				result, err := Remove(t.Context(), r)
				if err != RemoveBusy || result.AccountID != "account" {
					t.Fatalf("refused repair gave %v, want busy", err)
				}
				if _, alive := removeChildIdentity(t, pid); !alive || slices.Contains(manager.calls, "remove") {
					t.Fatal("foreign child or registration disturbed")
				}
				d, err := cell.ServiceDescriptor()
				if err != nil || d.DesiredState != "stopped" || d.Revision <= uint64(attempt+1) {
					t.Fatal("refusal skipped service repair")
				}
				after := removeSnapshot(t, r.Root)
				for name, item := range before {
					if current, ok := after[name]; !ok || name != filepath.Join(r.Root, removeDescriptor) && current != item {
						t.Fatal("refused repair deleted or changed unrelated content")
					}
				}
			}
		})
	}
}

func removeDataTree(t *testing.T) RemoveRequest {
	t.Helper()
	r, _ := removeFixture(t)
	removeServiceRecord(t, r.Root, "foreground")
	for _, name := range []string{".pending-1", "pg/one", "pg/two", "spool/file", "tmp/file", "logs/file", "home/file", "journal/file"} {
		removeWrite(t, r.Root, name, []byte("fixture"))
	}
	removeMust(t, os.Mkdir(filepath.Join(r.Root, "recovery"), 0700))
	return r
}

func removeFullTree(t *testing.T) RemoveRequest {
	t.Helper()
	r := removeDataTree(t)
	removeWrite(t, r.Root, "payload/generation/program", []byte("fixture"))
	generation := filepath.Join(r.Root, "payload/generation")
	removeMust(t, os.Chmod(generation, 0500))
	t.Cleanup(func() { _ = os.Chmod(generation, 0700) })
	return r
}

func removeGone(t *testing.T, r RemoveRequest, account string) {
	t.Helper()
	got, err := Remove(t.Context(), r)
	if err != nil || got.AccountID != account {
		t.Fatalf("expected completed removal with matching account, got %v", err)
	}
	if _, err := os.Lstat(r.Root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("installation survived removal")
	}
}

func TestRemoveComplete(t *testing.T) {
	r := removeDataTree(t)
	payload := removeStage(t, r.Root)
	cell, err := localcell.New(localcell.Config{Root: r.Root})
	removeMust(t, err)
	d, err := cell.ServiceDescriptor()
	removeMust(t, err)
	d.Payload = payload
	removeJSON(t, r.Root, removeDescriptor, d)
	parent := filepath.Dir(r.Root)
	removeWrite(t, parent, "outside/file", []byte("preserve"))
	removeMust(t, os.Chmod(filepath.Join(parent, "outside"), 0750))
	for _, dir := range []string{"pg", "payload"} {
		for link, target := range map[string]string{"file-link": "outside/file", "dir-link": "outside"} {
			removeMust(t, os.Symlink(filepath.Join(parent, target), filepath.Join(r.Root, dir, link)))
		}
	}
	before := removeSnapshot(t, parent)
	maps.DeleteFunc(before, func(name string, _ removeEntry) bool {
		return name == r.Root || strings.HasPrefix(name, r.Root+"/")
	})
	removeGone(t, r, "account")
	if !maps.Equal(before, removeSnapshot(t, parent)) {
		t.Fatal("removal changed parent or link target")
	}
	if _, err := Remove(t.Context(), r); err != RemoveNotInstalled {
		t.Fatal("missing root did not give not_installed")
	}
}

func TestRemoveContinues(t *testing.T) {
	order := []string{
		removeDescriptor, "service", "pg", "spool", "tmp", "logs", "home", "recovery", "run", "journal",
		".pending-1", "manifest.json", "payload", "trust", "channel", ".owner.lock", ".service-host.lock",
	}
	for count := 0; count <= len(order); count++ {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			r := removeFullTree(t)
			account := "account"
			for _, name := range order[:count] {
				switch name {
				case "manifest.json":
					account = ""
				case "payload":
					removeMust(t, os.Chmod(filepath.Join(r.Root, "payload/generation"), 0700))
				}
				removeMust(t, os.RemoveAll(filepath.Join(r.Root, name)))
			}
			removeGone(t, r, account)
		})
	}
	t.Run("physical_parent", func(t *testing.T) {
		r := removeFullTree(t)
		alias := filepath.Join(t.TempDir(), "alias")
		removeMust(t, os.Symlink(filepath.Dir(r.Root), alias))
		r.Root = filepath.Join(alias, filepath.Base(r.Root))
		removeGone(t, r, "account")
		if _, err := os.Readlink(alias); err != nil {
			t.Fatal("removed parent alias")
		}
	})
	t.Run("partial_pg", func(t *testing.T) {
		r := removeFullTree(t)
		removeMust(t, os.Remove(filepath.Join(r.Root, "pg/one")))
		removeGone(t, r, "account")
	})
	t.Run("unsealed", func(t *testing.T) {
		r := removeFullTree(t)
		removeMust(t, os.Chmod(filepath.Join(r.Root, "payload/generation"), 0700))
		removeGone(t, r, "account")
	})
}

func TestRemoveRegistered(t *testing.T) {
	for _, scenario := range []string{"success", "failed", "reregistered"} {
		t.Run(scenario, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.registered = true
			before := removeSnapshot(t, r.Root)
			check := func() {
				if !maps.Equal(before, removeSnapshot(t, r.Root)) {
					t.Fatal("deletion preceded service removal and reinspection")
				}
			}
			manager.onRemove = func(localcell.ServiceDescriptor) { check() }
			manager.onInspect = check
			want := []string{"inspect", "remove", "inspect"}
			switch scenario {
			case "success":
				removeGone(t, r, "account")
				manager.calls = append(manager.calls, "gone")
				want = append(want, "gone")
			case "failed":
				manager.removeErr = errors.New("adapter detail")
				removeUnchanged(t.Context(), t, r, RemoveFailed, "account")
				want = want[:2]
			case "reregistered":
				manager.stays = true
				removeUnchanged(t.Context(), t, r, RemoveFailed, "account")
			}
			if !slices.Equal(manager.calls, want) {
				t.Fatalf("service and deletion sequence %v, want %v", manager.calls, want)
			}
		})
	}
}

func TestRemoveServiceChanges(t *testing.T) {
	for _, change := range []string{"registration_identity", "manifest", "operation", "name", "cancel"} {
		t.Run(change, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.registered = true
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			want := RemoveFailed
			var before map[string]removeEntry
			switch change {
			case "registration_identity":
				manager.onInspect = func() {
					removeServiceRecord(t, r.Root, "foreground")
					before = removeSnapshot(t, r.Root)
				}
			case "cancel":
				want = RemoveCancelled
				manager.onInspect = func() {
					if len(manager.calls) == 3 {
						cancel()
						before = removeSnapshot(t, r.Root)
					}
				}
			default:
				manager.onRemove = func(localcell.ServiceDescriptor) {
					switch change {
					case "manifest":
						removeManifest(t, r.Root, "other")
					case "operation":
						removeOpenOperation(t, r.Root, "start")
					case "name":
						removeWrite(t, r.Root, "unexpected", nil)
					}
					before = removeSnapshot(t, r.Root)
				}
			}
			if _, err := Remove(ctx, r); err != want || !maps.Equal(before, removeSnapshot(t, r.Root)) {
				t.Fatalf("changed installation or cancellation admitted deletion, got %v", err)
			}
			if change == "registration_identity" && slices.Contains(manager.calls, "remove") {
				t.Fatal("removed a different service")
			}
		})
	}
}

func TestRemoveCrashedHost(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprintf("registered_%t", registered), func(t *testing.T) {
			r, manager := removeFixture(t)
			manager.registered = registered
			removeServiceRecord(t, r.Root, "systemd-user")
			pid := removeChild(t)
			start, alive := removeChildIdentity(t, pid)
			if !alive {
				t.Fatal("child not started")
			}
			removeProcess(t, r.Root, "server", pid, start)
			manager.onRemove = func(d localcell.ServiceDescriptor) {
				if _, alive := removeChildIdentity(t, pid); alive || d.RepairRevision == 0 || d.DesiredState != "stopped" {
					t.Fatal("adapter removal preceded repair or used stale descriptor")
				}
			}
			removeGone(t, r, "account")
			if _, alive := removeChildIdentity(t, pid); alive || registered != slices.Contains(manager.calls, "remove") {
				t.Fatal("child or registration survived")
			}
		})
	}
	t.Run("open_start", func(t *testing.T) {
		r, _ := removeFixture(t)
		removeServiceRecord(t, r.Root, "foreground")
		removeOpenOperation(t, r.Root, "start")
		removeGone(t, r, "account")
	})
}

func TestRemoveCancelled(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during_remove_%t", during), func(t *testing.T) {
			r, manager := removeFixture(t)
			removeServiceRecord(t, r.Root, "systemd-user")
			manager.registered = true
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			account := ""
			if during {
				manager.onRemove = func(localcell.ServiceDescriptor) { cancel() }
				account = "account"
			} else {
				cancel()
			}
			removeUnchanged(ctx, t, r, RemoveCancelled, account)
			if during != slices.Contains(manager.calls, "remove") {
				t.Fatal("wrong cancellation boundary")
			}
		})
	}
}

func TestRemoveInterruptedInstall(t *testing.T) {
	for _, name := range []string{"install_no_manifest", "install_installed", "cell_locked", "session_locked"} {
		t.Run(name, func(t *testing.T) {
			r, _ := removeFixture(t)
			removeOpenOperation(t, r.Root, "install")
			switch name {
			case "install_no_manifest":
				removeMust(t, os.Remove(filepath.Join(r.Root, "manifest.json")))
				removeGone(t, r, "")
			case "install_installed":
				removeGone(t, r, "account")
			case "cell_locked", "session_locked":
				lock := ".owner.lock"
				if name == "session_locked" {
					lock = ".service-host.lock"
				}
				removeHeld(t, r.Root, lock)
				removeUnchanged(t.Context(), t, r, RemoveBusy, "account")
			}
		})
	}
}

func TestRemoveBootIdentity(t *testing.T) {
	for _, name := range []string{"server", "worker", "postgres", "postmaster", "interrupted", "registered", "mixed", "current", "pending", "held"} {
		t.Run(name, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeMust(t, os.Mkdir(filepath.Join(r.Root, "pg"), 0700))
			pid := removeChild(t)
			start, _ := removeChildIdentity(t, pid)
			defer func() {
				if after, alive := removeChildIdentity(t, pid); !alive || after != start {
					t.Error("foreign process disturbed")
				}
			}()
			const previous = "linux:previous:1"
			want := "stopped"
			busy := false
			switch name {
			case "server", "worker", "postgres":
				removeProcess(t, r.Root, name, pid, previous)
			case "postmaster", "interrupted", "registered":
				removeProcess(t, r.Root, "postgres", pid, previous)
				removeProcess(t, r.Root, "postmaster", pid, "")
				if name == "interrupted" {
					removeOpenOperation(t, r.Root, "install")
					want = "unfinished"
				}
				if name == "registered" {
					removeServiceRecord(t, r.Root, "systemd-user")
					manager.registered = true
					manager.onRemove = func(localcell.ServiceDescriptor) {
						for _, path := range []string{"run/postgres.json", "pg/postmaster.pid"} {
							if _, err := os.Lstat(filepath.Join(r.Root, path)); !errors.Is(err, os.ErrNotExist) {
								t.Error("service stop preceded reconciliation")
							}
						}
					}
				}
			case "mixed":
				removeProcess(t, r.Root, "server", pid, previous)
				removeProcess(t, r.Root, "worker", pid, "linux:another:1")
				busy = true
			case "current":
				removeProcess(t, r.Root, "server", pid, start+"0")
				want, busy = "partial", true
			case "pending":
				removeJSON(t, r.Root, "run/worker.json", localcell.ProcessRecord{Root: r.Root, Component: "worker", PID: pid, StartTime: previous, LaunchPending: true})
				busy = true
			case "held":
				removeProcess(t, r.Root, "server", pid, previous)
				removeHeld(t, r.Root, ".owner.lock")
				want, busy = "busy", true
			}
			before := removeSnapshot(t, r.Root)
			s, err := Status(t.Context(), r.Root)
			if err != nil || s.State != want || s.Ready || !maps.Equal(before, removeSnapshot(t, r.Root)) {
				t.Fatalf("status changed files or gave %q, want %q", s.State, want)
			}
			if busy {
				removeUnchanged(t.Context(), t, r, RemoveBusy, "account")
			} else {
				removeGone(t, r, "account")
			}
		})
	}
}

// removeStopFixture is an installation whose activated generation has a pg_ctl
// that ends the process of pg/postmaster.pid. Its descriptor names that
// generation, as an installation of today does, and its manager is reachable
// and has no unit.
func removeStopFixture(t *testing.T) (RemoveRequest, *removeManager, localcell.ServiceDescriptor) {
	t.Helper()
	r, manager := removeFixture(t)
	removeServiceRecord(t, r.Root, "systemd-user")
	cell, err := localcell.New(localcell.Config{Root: r.Root})
	removeMust(t, err)
	d, err := cell.ServiceDescriptor()
	removeMust(t, err)
	// The program's environment has no folder of the system in its PATH, so it
	// uses nothing but the shell itself: pg_ctl stop -D ROOT/pg ...
	d.Payload = removeStageImages(t, r.Root, map[string][]byte{
		"postgresql/bin/pg_ctl": []byte("#!/bin/sh\nread -r pid < \"$3/postmaster.pid\" && kill \"$pid\"\n"),
	})
	removeJSON(t, r.Root, removeDescriptor, d)
	return r, manager, d
}

// removeLivePostgres starts a process that both records of PostgreSQL name.
func removeLivePostgres(t *testing.T, root string) int {
	t.Helper()
	pid := removeChild(t)
	start, alive := removeChildIdentity(t, pid)
	if !alive {
		t.Fatal("child not started")
	}
	removeProcess(t, root, "postgres", pid, start)
	removeProcess(t, root, "postmaster", pid, "")
	return pid
}

func removeLives(t *testing.T, pid int) bool {
	t.Helper()
	_, alive := removeChildIdentity(t, pid)
	return alive
}

// A removal that finds a live PostgreSQL without its host ends it with the
// programs of the generation that the descriptor names.
func TestRemoveStopsPostgres(t *testing.T) {
	r, manager, _ := removeStopFixture(t)
	pid := removeLivePostgres(t, r.Root)
	removeGone(t, r, "account")
	if removeLives(t, pid) || slices.Contains(manager.calls, "remove") {
		t.Fatal("PostgreSQL survived the removal, or a unit was removed")
	}
}

// No installation of these tests has this generation.
const removeOtherGeneration = "stable-9-0000000000000009"

// removeOtherPayload names the program of a generation that is not installed.
func removeOtherPayload(root string) localcell.ServicePayload {
	host := filepath.Join(root, "payload", removeOtherGeneration, "service_host", "service_host", "witself-service-host")
	return localcell.ServicePayload{Generation: removeOtherGeneration, Host: host, Args: []string{}}
}
