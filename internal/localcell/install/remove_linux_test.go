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
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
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
	// Keep the cell root short even when a subtest name is long.
	temp, err := os.MkdirTemp("", "remove-")
	removeMust(t, err)
	t.Cleanup(func() { removeMust(t, os.RemoveAll(temp)) })
	parent, err := filepath.EvalSymlinks(temp)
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
		{"format_one", RemoveUnreadable, ""},
		{"other_root", RemoveUnreadable, ""},
		{"other_user", RemoveUnreadable, ""},
		{"other_id", RemoveOtherInstallation, ""},
		{"manifest_id", RemoveOtherInstallation, "account"},
		{"unknown", RemoveForeignContent, ""},
		{"nested", RemoveForeignContent, ""},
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
			case "format_one":
				raw := strings.Replace(string(fixtureBytes(t, marker)), `"format":2`, `"format":1`, 1)
				removeWrite(t, root, removeMarker, []byte(raw))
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
			case "nested":
				removeWrite(t, root, "spool/cell/"+removeMarker, []byte("{}"))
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
				removeWrite(t, root, "pg/PG_VERSION", []byte("16\n"))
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
	// A process that ends between the open and the read is ESRCH, not ENOENT.
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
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
	for _, name := range []string{".pending-1", "pg/PG_VERSION", "pg/one", "pg/two", "spool/file", "tmp/file", "logs/file", "home/file", "journal/file"} {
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
		removeDescriptor, "pg/PG_VERSION", "service", "pg", "spool", "tmp", "logs", "home", "recovery", "run", "journal",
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

func TestRemoveSyncsRecordedAbsence(t *testing.T) {
	for _, row := range []struct {
		name              string
		dirs              []string
		fail              string
		offline, noRecord bool
		unreadable        bool
	}{
		{name: "both", dirs: []string{"wants", "unit"}},
		{name: "wants_failure", dirs: []string{"wants", "unit"}, fail: "wants"},
		{name: "unit_failure", dirs: []string{"wants", "unit"}, fail: "unit"},
		{name: "offline_parent", dirs: []string{"unit"}, offline: true},
		{name: "offline_parent_failure", dirs: []string{"unit"}, fail: "unit", offline: true},
		{name: "both_missing"},
		{name: "no_record", dirs: []string{"wants", "unit"}, noRecord: true},
		{name: "unreadable", dirs: []string{"wants", "unit"}, unreadable: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeServiceRecord(t, r.Root, "systemd-user")
			if row.offline {
				manager.inspectErr = localcell.ErrServiceManagerUnavailable
			}
			var unit, link string
			if row.noRecord {
				home := removeLogin(t, r.Root)
				dir := filepath.Join(home, "config", "systemd", "user")
				unit, link = filepath.Join(dir, removeUnit), filepath.Join(dir, "default.target.wants", removeUnit)
			} else {
				unit, link = recordedUnit(t, r)
			}
			unitDir, wantsDir := filepath.Dir(unit), filepath.Dir(link)
			// Resume after the unit and the dependency link were unlinked.
			if slices.Contains(row.dirs, "unit") {
				removeWrite(t, unitDir, filepath.Base(unit), []byte("fixture"))
				removeMust(t, os.Remove(unit))
			}
			if slices.Contains(row.dirs, "wants") {
				removeMust(t, os.Mkdir(wantsDir, 0700))
				removeMust(t, os.Symlink(unit, link))
				removeMust(t, os.Remove(link))
			}
			if row.unreadable {
				for _, dir := range []string{wantsDir, unitDir} {
					t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
					removeMust(t, os.Chmod(dir, 0100))
				}
			}
			before := removeSnapshot(t, r.Root)
			var syncs []string
			original := removeSyncDir
			t.Cleanup(func() { removeSyncDir = original })
			removeSyncDir = func(dir *os.File) error {
				if !slices.Equal(manager.calls, []string{"inspect", "inspect"}) ||
					!maps.Equal(before, removeSnapshot(t, r.Root)) {
					t.Fatal("directory flush did not follow the last inspection with the installation intact")
				}
				name := map[string]string{unitDir: "unit", wantsDir: "wants"}[dir.Name()]
				if name == "" {
					t.Fatalf("unexpected directory flush at %q", dir.Name())
				}
				syncs = append(syncs, name)
				if name == row.fail {
					return errors.New("fixture directory sync failure")
				}
				return original(dir)
			}
			want := row.dirs
			if row.noRecord || row.unreadable {
				want = nil
			}
			if row.fail != "" {
				want = want[:slices.Index(want, row.fail)+1]
				removeUnchanged(t.Context(), t, r, RemoveFailed, "account")
			} else {
				got, err := Remove(t.Context(), r)
				if err != nil || got.AccountID != "account" || got.Offline != row.offline {
					t.Fatalf("removal returned %v and offline=%t", err, got.Offline)
				}
				if _, err := os.Lstat(r.Root); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("installation survived removal")
				}
			}
			if !slices.Equal(syncs, want) {
				t.Fatalf("directory flushes = %v, want %v", syncs, want)
			}
		})
	}
}

// Two installs that start in the same moment can leave one installation inside
// the other. The outer removal refuses, and the inner installation goes first.
func TestRemoveInnerInstallation(t *testing.T) {
	r, manager := removeFixture(t)
	inner := RemoveRequest{Root: filepath.Join(r.Root, "spool"), InstallationID: removeID[:len(removeID)-1] + "z"}
	// The creation refuses a folder below a record, so the outer one is away.
	record, away := filepath.Join(r.Root, removeMarker), r.Root+".record"
	removeMust(t, os.Rename(record, away))
	removeMust(t, trust.CreateInstallation(t.Context(), inner.Root, inner.InstallationID))
	removeMust(t, os.Rename(away, record))
	removeUnchanged(t.Context(), t, r, RemoveForeignContent, "")
	if len(manager.calls) != 0 {
		t.Fatal("the refusal asked the service manager")
	}
	removeGone(t, inner, "")
	removeGone(t, r, "account")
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
			removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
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

// removeLiveServer starts a process that the server's record names.
func removeLiveServer(t *testing.T, root string) int {
	t.Helper()
	pid := removeChild(t)
	start, _ := removeChildIdentity(t, pid)
	removeProcess(t, root, "server", pid, start)
	return pid
}

func removeLives(t *testing.T, pid int) bool {
	t.Helper()
	_, alive := removeChildIdentity(t, pid)
	return alive
}

// removeUnseenPostgres starts a process that only pg/postmaster.pid names, as
// an interrupted start leaves PostgreSQL: the older record of the process names
// a dead one of the same start of the computer, and the operation is open.
func removeUnseenPostgres(t *testing.T, root string) int {
	t.Helper()
	pid := removeChild(t)
	start, alive := removeChildIdentity(t, pid)
	if !alive {
		t.Fatal("child not started")
	}
	removeWrite(t, root, "pg/postmaster.pid", fmt.Appendf(nil, "%d\n%s\n%d\n", pid, filepath.Join(root, "pg"), time.Now().Unix()))
	removeProcess(t, root, "postgres", exitedRemovalPID(t), start[:strings.LastIndexByte(start, ':')]+":1")
	removeOpenStart(t, root, "postgres")
	removeMust(t, os.Mkdir(filepath.Join(root, "logs"), 0700))
	seen := removeFirstLook(t, root)
	if seen.Processes["postgres"].Alive || seen.Interrupted == nil || seen.Interrupted.Operation != "start" || seen.Interrupted.Step != "postgres" {
		t.Fatalf("the fixture's PostgreSQL is not unseen: %+v, %+v", seen.Processes["postgres"], seen.Interrupted)
	}
	return pid
}

// removeOpenStart leaves an operation start open at the named step.
func removeOpenStart(t *testing.T, root, last string) {
	t.Helper()
	var journal []byte
	for _, step := range []string{"operation", last} {
		line, err := json.Marshal(map[string]any{"operation": "start", "step": step, "state": "started", "at": time.Now().UTC()})
		removeMust(t, err)
		journal = append(append(journal, line...), '\n')
	}
	removeWrite(t, root, "journal/operations.jsonl", journal)
}

// removeFirstLook is what a removal that begins now sees of the cell.
func removeFirstLook(t *testing.T, root string) localcell.Inspection {
	t.Helper()
	cell, err := localcell.New(localcell.Config{Root: root})
	removeMust(t, err)
	seen, err := cell.Inspect(t.Context())
	removeMust(t, err)
	return seen
}

// removeUnmatchedPostgres requires that the first look finds PostgreSQL alive
// and does not know it for this installation's.
func removeUnmatchedPostgres(t *testing.T, root string, pid int) {
	t.Helper()
	if state := removeFirstLook(t, root).Processes["postgres"]; state.PID != pid || !state.Alive || state.Matches {
		t.Fatalf("the fixture's PostgreSQL %d is not alive without a match: %+v", pid, state)
	}
}

// No installation of these tests has this generation.
const removeOtherGeneration = "stable-9-0000000000000009"

// removeEntryPayload is a descriptor's payload that names the installation's
// entry and no installed generation.
func removeEntryPayload(root string) localcell.ServicePayload {
	return localcell.ServicePayload{Generation: removeID + "-1", Host: filepath.Join(root, "witself-service-host"), Args: []string{}}
}

// removeOtherPayload names the program of a generation that is not installed.
func removeOtherPayload(root string) localcell.ServicePayload {
	host := filepath.Join(root, "payload", removeOtherGeneration, "service_host", "service_host", "witself-service-host")
	return localcell.ServicePayload{Generation: removeOtherGeneration, Host: host, Args: []string{}}
}

func removeDescribe(t *testing.T, d localcell.ServiceDescriptor, payload localcell.ServicePayload) {
	t.Helper()
	d.Payload = payload
	removeJSON(t, d.Root, removeDescriptor, d)
}

func removeBinding(t *testing.T, root string, raw []byte) {
	t.Helper()
	removeWrite(t, root, filepath.Join("service", servicebinding.FileName), raw)
}

// removeForeign is what no removal may take for the service record.
type removeForeign struct {
	name string
	put  func(t *testing.T, root string)
}

func removeForeignBindings() []removeForeign {
	at := func(put func(t *testing.T, root, path string)) func(*testing.T, string) {
		return func(t *testing.T, root string) {
			t.Helper()
			removeMust(t, os.MkdirAll(filepath.Join(root, "service"), 0700))
			put(t, root, filepath.Join(root, "service", servicebinding.FileName))
		}
	}
	return []removeForeign{
		{"link_to_nothing", at(func(t *testing.T, _, path string) { removeMust(t, os.Symlink("missing", path)) })},
		{"link_to_record", at(func(t *testing.T, root, path string) {
			record := filepath.Join(filepath.Dir(root), "record")
			removeMust(t, os.WriteFile(record, bindingTestRecord(t, bindingTestGeneration), 0600))
			removeMust(t, os.Symlink(record, path))
		})},
		{"folder", at(func(t *testing.T, _, path string) { removeMust(t, os.Mkdir(path, 0700)) })},
		{"pipe", at(func(t *testing.T, _, path string) { removeMust(t, unix.Mkfifo(path, 0600)) })},
		{"mode_0644", at(func(t *testing.T, _, path string) {
			removeMust(t, os.WriteFile(path, bindingTestRecord(t, bindingTestGeneration), 0600))
			removeMust(t, os.Chmod(path, 0644))
		})},
	}
}

// removeKept is a refusal with the whole result, that leaves the whole parent as
// it was.
func removeKept(t *testing.T, r RemoveRequest, reason RemoveReason, want RemoveResult) {
	t.Helper()
	removeKeptContext(t.Context(), t, r, reason, want)
}

func removeKeptContext(ctx context.Context, t *testing.T, r RemoveRequest, reason RemoveReason, want RemoveResult) {
	t.Helper()
	parent := filepath.Dir(r.Root)
	before := removeSnapshot(t, parent)
	got, err := Remove(ctx, r)
	if err != reason || got != want {
		t.Fatalf("the removal gave %v with %+v, want %v with %+v", err, got, reason, want)
	}
	if !maps.Equal(before, removeSnapshot(t, parent)) {
		t.Fatal("the refusal changed the tree")
	}
}

// removeSteps lists the journal's records without their times.
func removeSteps(t *testing.T, journal string) []string {
	t.Helper()
	var steps []string
	for line := range strings.Lines(journal) {
		var entry struct{ Operation, Step, State string }
		removeMust(t, json.Unmarshal([]byte(line), &entry))
		steps = append(steps, entry.Operation+" "+entry.Step+" "+entry.State)
	}
	return steps
}

// removeHalted is a removal without programs for a PostgreSQL that matches its
// record, in a cell with no open operation. It answers busy with nothing beside
// the account. It has written the desired state and has tried to stop the cell,
// and nothing else.
func removeHalted(t *testing.T, r RemoveRequest, pid int) {
	t.Helper()
	const journal = "journal/operations.jsonl"
	before := removeSnapshot(t, filepath.Dir(r.Root))
	stopped := removeDecodeDescriptor(t, before[filepath.Join(r.Root, removeDescriptor)].data)
	got, err := Remove(t.Context(), r)
	if want := (RemoveResult{AccountID: "account"}); err != RemoveBusy || got != want {
		t.Fatalf("the removal gave %v with %+v, want busy with %+v", err, got, want)
	}
	if !removeLives(t, pid) {
		t.Fatal("the removal ended PostgreSQL without its programs")
	}
	after := removeSnapshot(t, filepath.Dir(r.Root))
	stopped.DesiredState = "stopped"
	stopped.Revision++
	if now := removeDecodeDescriptor(t, after[filepath.Join(r.Root, removeDescriptor)].data); !reflect.DeepEqual(now, stopped) {
		t.Fatalf("the service record is %+v, want %+v", now, stopped)
	}
	if steps := removeSteps(t, after[filepath.Join(r.Root, journal)].data); before[filepath.Join(r.Root, journal)] != (removeEntry{}) ||
		!slices.Equal(steps, []string{"stop operation started", "stop stop started", "stop stop failed"}) {
		t.Fatalf("the journal holds %q", steps)
	}
	for _, name := range []string{"spool", "run", "journal", "logs", "tmp", "home"} {
		path := filepath.Join(r.Root, name)
		if _, existed := before[path]; existed {
			continue
		}
		if after[path] != (removeEntry{mode: fs.ModeDir | 0700}) {
			t.Fatalf("the folder %s is missing or not private", name)
		}
		delete(after, path)
	}
	for _, name := range []string{removeDescriptor, journal} {
		delete(before, filepath.Join(r.Root, name))
		delete(after, filepath.Join(r.Root, name))
	}
	if !maps.Equal(before, after) {
		t.Fatal("the refusal changed something else")
	}
}

func removeDecodeDescriptor(t *testing.T, raw string) localcell.ServiceDescriptor {
	t.Helper()
	var d localcell.ServiceDescriptor
	removeMust(t, json.Unmarshal([]byte(raw), &d))
	return d
}

// removeOnlyStopped requires that the descriptor asks for the stopped state now
// and that nothing else in it changed but its revision.
func removeOnlyStopped(t *testing.T, before, after string) {
	t.Helper()
	want, now := removeDecodeDescriptor(t, before), removeDecodeDescriptor(t, after)
	want.DesiredState, want.Revision = "stopped", now.Revision
	if !reflect.DeepEqual(now, want) {
		t.Fatalf("the service record is %+v, want %+v", now, want)
	}
}

// removeOutdate replaces the journal by one of an earlier build.
func removeOutdate(t *testing.T, r RemoveRequest) {
	t.Helper()
	removeWrite(t, r.Root, "payload/handoff.json", []byte("{\"version\":1,\"revision\":3,\"generations\":{}}\n"))
	before := removeSnapshot(t, r.Root)
	if _, err := trust.Republish(t.Context(), r.Root, r.InstallationID, func(context.Context) error { return nil }); err != trust.ReasonInstallationOutdated || !maps.Equal(before, removeSnapshot(t, r.Root)) {
		t.Fatalf("the fixture's installation is not outdated: %v", err)
	}
}

// A removal that finds a live PostgreSQL without its host ends it with the
// selected generation's programs. A missing or damaged binding can still use
// the generation named directly by a legacy descriptor.
func TestRemoveStopsPostgres(t *testing.T) {
	t.Run("activation_pairs", func(t *testing.T) { testRemoveStopPairs(t, removeLivePostgres) })
	t.Run("foreign_activation_installation", testRemoveForeignActivationInstallation)
	good := func(t *testing.T, d localcell.ServiceDescriptor) {
		removeBinding(t, d.Root, bindingTestRecord(t, d.Payload.Generation))
	}
	record := func(raw func(t *testing.T) []byte) func(*testing.T, localcell.ServiceDescriptor) {
		return func(t *testing.T, d localcell.ServiceDescriptor) { removeBinding(t, d.Root, raw(t)) }
	}
	rows := []struct {
		name string
		put  func(*testing.T, localcell.ServiceDescriptor)
	}{
		{"no_record", func(*testing.T, localcell.ServiceDescriptor) {}},
		{"record_before_descriptor", func(t *testing.T, d localcell.ServiceDescriptor) {
			good(t, d)
			removeDescribe(t, d, removeOtherPayload(d.Root))
		}},
		{"empty_record", record(func(*testing.T) []byte { return nil })},
		{"cut_record", record(func(t *testing.T) []byte { return bindingTestRecord(t, bindingTestGeneration)[:40] })},
		{"long_record", record(func(t *testing.T) []byte { return bindingTestPad(t, 4097) })},
		{"entry_and_record", func(t *testing.T, d localcell.ServiceDescriptor) {
			good(t, d)
			removeDescribe(t, d, removeEntryPayload(d.Root))
		}},
		// The first record of an installation has the revision 1, whatever the
		// revision of the activation is.
		{"entry_and_first_record", func(t *testing.T, d localcell.ServiceDescriptor) {
			raw, ok := servicebinding.Encode(servicebinding.Record{Generation: d.Payload.Generation, ActivationRevision: 3, Revision: 1})
			if !ok {
				t.Fatal("the fixture's record is refused")
			}
			removeBinding(t, d.Root, raw)
			removeDescribe(t, d, removeEntryPayload(d.Root))
		}},
		{"outdated_journal", func(t *testing.T, d localcell.ServiceDescriptor) {
			removeOutdate(t, RemoveRequest{Root: d.Root, InstallationID: d.InstallationID})
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			pid := removeLivePostgres(t, r.Root)
			row.put(t, d)
			removeGone(t, r, "account")
			if removeLives(t, pid) || slices.Contains(manager.calls, "remove") {
				t.Fatal("PostgreSQL survived the removal, or a unit was removed")
			}
		})
	}
	// A unit whose host is dead stays registered. The removal ends PostgreSQL in
	// the same way, and only then asks the manager to remove the unit.
	for _, row := range rows[:2] {
		t.Run("registered/"+row.name, func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			manager.registered = true
			pid := removeLivePostgres(t, r.Root)
			row.put(t, d)
			manager.onRemove = func(localcell.ServiceDescriptor) {
				if removeLives(t, pid) {
					t.Error("the unit was removed before PostgreSQL had ended")
				}
			}
			removeGone(t, r, "account")
			if removeLives(t, pid) || !slices.Contains(manager.calls, "remove") {
				t.Fatal("PostgreSQL or the unit survived the removal")
			}
		})
	}
}

// After an interrupted start a live PostgreSQL can be missing from its record.
// The repair finds it and needs the programs then, so the service record counts
// although nothing seems to be alive.
func TestRemoveStopsUnseenPostgres(t *testing.T) {
	t.Run("activation_pairs", func(t *testing.T) { testRemoveStopPairs(t, removeUnseenPostgres) })
	for name, payload := range map[string]func(string) localcell.ServicePayload{
		"entry": removeEntryPayload, "other_generation": removeOtherPayload,
	} {
		t.Run(name, func(t *testing.T) {
			r, _, d := removeStopFixture(t)
			removeBinding(t, r.Root, bindingTestRecord(t, d.Payload.Generation))
			removeDescribe(t, d, payload(r.Root))
			pid := removeUnseenPostgres(t, r.Root)
			removeGone(t, r, "account")
			if removeLives(t, pid) {
				t.Fatal("PostgreSQL survived the removal")
			}
		})
	}
	// Without a reachable manager a removal settles only a cell that seems dead.
	// It needs the programs for the same reason.
	t.Run("without_manager", func(t *testing.T) {
		r, manager, d := removeStopFixture(t)
		removeLogin(t, r.Root)
		manager.inspectErr = localcell.ErrServiceManagerUnavailable
		removeBinding(t, r.Root, bindingTestRecord(t, d.Payload.Generation))
		removeDescribe(t, d, removeOtherPayload(r.Root))
		pid := removeUnseenPostgres(t, r.Root)
		got, err := Remove(t.Context(), r)
		if want := (RemoveResult{AccountID: "account", Offline: true}); err != nil || got != want {
			t.Fatalf("the removal gave %v with %+v, want success with %+v", err, got, want)
		}
		if _, err := os.Lstat(r.Root); !errors.Is(err, os.ErrNotExist) || removeLives(t, pid) {
			t.Fatal("the installation or PostgreSQL survived the removal")
		}
	})
	// An interrupted first start leaves no older record. PostgreSQL is then seen
	// from pg/postmaster.pid alone, and it matches no record until the repair has
	// written one.
	t.Run("never_recorded", func(t *testing.T) {
		r, _, d := removeStopFixture(t)
		removeBinding(t, r.Root, bindingTestRecord(t, d.Payload.Generation))
		removeDescribe(t, d, removeOtherPayload(r.Root))
		pid := removeUnseenPostgres(t, r.Root)
		removeMust(t, os.Remove(filepath.Join(r.Root, "run/postgres.json")))
		removeUnmatchedPostgres(t, r.Root, pid)
		removeGone(t, r, "account")
		if removeLives(t, pid) {
			t.Fatal("PostgreSQL survived the removal")
		}
	})
	// A record of a generation that is not installed gives no programs, and the
	// descriptor's generation is not tried in its place.
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("not_installed/recorded_%t", recorded), func(t *testing.T) {
			r, _, _ := removeStopFixture(t)
			removeBinding(t, r.Root, bindingTestRecord(t, removeOtherGeneration))
			pid := removeUnseenPostgres(t, r.Root)
			if !recorded {
				removeMust(t, os.Remove(filepath.Join(r.Root, "run/postgres.json")))
				removeUnmatchedPostgres(t, r.Root, pid)
			}
			got, err := Remove(t.Context(), r)
			if want := (RemoveResult{AccountID: "account"}); err != RemoveBusy || got != want || !removeLives(t, pid) {
				t.Fatalf("the removal gave %v with %+v, want busy with %+v and a live PostgreSQL", err, got, want)
			}
		})
	}
	// Without the record the first removal has no programs either, but only the
	// next one sees that PostgreSQL runs.
	withoutRecord := func(t *testing.T, installed bool) {
		r, _, d := removeStopFixture(t)
		payload := removeEntryPayload(r.Root)
		if installed {
			payload.Generation = d.Payload.Generation
		}
		removeDescribe(t, d, payload)
		pid := removeUnseenPostgres(t, r.Root)
		start, _ := removeChildIdentity(t, pid)
		before := removeSnapshot(t, filepath.Dir(r.Root))
		got, err := Remove(t.Context(), r)
		if want := (RemoveResult{AccountID: "account"}); err != RemoveBusy || got != want || !removeLives(t, pid) {
			t.Fatalf("the first removal gave %v with %+v, want busy with %+v and a live PostgreSQL", err, got, want)
		}
		var record localcell.ProcessRecord
		removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(r.Root, "run/postgres.json")), &record))
		if record.PID != pid || record.StartTime != start {
			t.Fatal("the repair did not record the PostgreSQL that it found")
		}
		removeOnlyStopped(t, before[filepath.Join(r.Root, removeDescriptor)].data, string(fixtureBytes(t, filepath.Join(r.Root, removeDescriptor))))
		steps := removeSteps(t, string(fixtureBytes(t, filepath.Join(r.Root, "journal/operations.jsonl"))))
		if !slices.Equal(steps, []string{"start operation started", "start postgres started", "start revert_stop started", "start revert_stop failed"}) {
			t.Fatalf("the journal holds %q", steps)
		}
		after := removeSnapshot(t, filepath.Dir(r.Root))
		for _, name := range []string{"run/postgres.json", removeDescriptor, "journal/operations.jsonl"} {
			after[filepath.Join(r.Root, name)] = before[filepath.Join(r.Root, name)]
		}
		if !maps.Equal(before, after) {
			t.Fatal("the first removal changed something else")
		}
		removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account", BindingUnusable: true})
		if !removeLives(t, pid) {
			t.Fatal("the second removal ended PostgreSQL without its programs")
		}
	}
	t.Run("entry_without_record", func(t *testing.T) { withoutRecord(t, false) })
	// So it is, too, if somebody wrote the name of the installed generation into
	// such a descriptor by hand.
	t.Run("entry_and_generation_without_record", func(t *testing.T) { withoutRecord(t, true) })
}

// What stands at the record's name and is not a private file of this user stops
// a removal that has to settle the cell, before anything is written.
func TestRemoveForeignBinding(t *testing.T) {
	type situation struct {
		name string
		put  func(t *testing.T, root string) int
	}
	refused := func(t *testing.T, at situation, foreign removeForeign) {
		t.Helper()
		r, manager, _ := removeStopFixture(t)
		pid := at.put(t, r.Root)
		foreign.put(t, r.Root)
		removeKept(t, r, RemoveBindingUnreadable, RemoveResult{AccountID: "account"})
		if pid != 0 && !removeLives(t, pid) || !slices.Equal(manager.calls, []string{"inspect"}) {
			t.Fatalf("the refusal ended a process, or asked the manager %q", manager.calls)
		}
	}
	for _, at := range []situation{
		{"postgres", removeLivePostgres},
		{"server", removeLiveServer},
		{"operation", func(t *testing.T, root string) int { removeOpenOperation(t, root, "start"); return 0 }},
	} {
		for _, foreign := range removeForeignBindings() {
			t.Run(at.name+"/"+foreign.name, func(t *testing.T) { refused(t, at, foreign) })
		}
	}
	// The reconciliation after a restart of the computer would answer first if
	// the record were read behind it.
	nothing := removeForeignBindings()[0]
	for _, at := range []situation{
		{"postgres_and_previous_boot", func(t *testing.T, root string) int {
			removeProcess(t, root, "server", exitedRemovalPID(t), "linux:previous:1")
			return removeLivePostgres(t, root)
		}},
		{"postgres_and_operation", func(t *testing.T, root string) int {
			removeOpenOperation(t, root, "start")
			return removeLivePostgres(t, root)
		}},
	} {
		t.Run(at.name, func(t *testing.T) { refused(t, at, nothing) })
	}
	// Neither a registered unit, nor a descriptor that names the installation's
	// entry, nor a manager that cannot be reached gives another answer.
	for _, row := range []struct {
		name string
		put  func(*testing.T, *removeManager, localcell.ServiceDescriptor) int
	}{
		{"registered", func(t *testing.T, manager *removeManager, d localcell.ServiceDescriptor) int {
			manager.registered = true
			return removeLivePostgres(t, d.Root)
		}},
		{"entry_descriptor", func(t *testing.T, _ *removeManager, d localcell.ServiceDescriptor) int {
			removeDescribe(t, d, removeEntryPayload(d.Root))
			return removeLivePostgres(t, d.Root)
		}},
		{"entry_descriptor_and_operation", func(t *testing.T, _ *removeManager, d localcell.ServiceDescriptor) int {
			removeDescribe(t, d, removeEntryPayload(d.Root))
			removeOpenOperation(t, d.Root, "start")
			return 0
		}},
		{"operation_without_manager", func(t *testing.T, manager *removeManager, d localcell.ServiceDescriptor) int {
			removeLogin(t, d.Root)
			manager.inspectErr = localcell.ErrServiceManagerUnavailable
			removeOpenOperation(t, d.Root, "start")
			return 0
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			pid := row.put(t, manager, d)
			registered := manager.registered
			nothing.put(t, r.Root)
			removeKept(t, r, RemoveBindingUnreadable, RemoveResult{AccountID: "account"})
			if pid != 0 && !removeLives(t, pid) || !slices.Equal(manager.calls, []string{"inspect"}) || manager.registered != registered {
				t.Fatalf("the refusal ended a process or a registration, or asked the manager %q", manager.calls)
			}
		})
	}
	t.Run("cancelled", func(t *testing.T) {
		for _, foreign := range []removeForeign{nothing, {"none", func(*testing.T, string) {}}} {
			t.Run(foreign.name, func(t *testing.T) {
				r, manager, _ := removeStopFixture(t)
				pid := removeLivePostgres(t, r.Root)
				foreign.put(t, r.Root)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				manager.onInspect = cancel
				removeUnchanged(ctx, t, r, RemoveCancelled, "account")
				if !removeLives(t, pid) || !slices.Equal(manager.calls, []string{"inspect"}) {
					t.Fatal("a cancelled removal went on")
				}
			})
		}
	})
	t.Run("record_lock_precedes_binding", func(t *testing.T) {
		for _, binding := range []removeForeign{nothing, {"missing", func(*testing.T, string) {}}} {
			t.Run(binding.name, func(t *testing.T) {
				r, manager, d := removeStopFixture(t)
				removeDescribe(t, d, removeEntryPayload(r.Root))
				pid := removeLivePostgres(t, r.Root)
				binding.put(t, r.Root)
				removeHeld(t, r.Root, removeMarker)
				removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account"})
				if !removeLives(t, pid) || !slices.Equal(manager.calls, []string{"inspect"}) {
					t.Fatal("a removal without the record lock went on")
				}
			})
		}
	})
}

// A removal that has nothing to settle does not look at the record's name, and
// what stands there goes with the installation.
func TestRemoveIgnoresBinding(t *testing.T) {
	t.Run("settled_record_without_repair", func(t *testing.T) {
		r, _, d := removeStopFixture(t)
		removeDescribe(t, d, removeEntryPayload(r.Root))
		pairs, err := trust.ReadActivationPairs(r.Root, r.InstallationID)
		removeMust(t, err)
		removePairBinding(t, r.Root, pairs.Active)
		checkJournal := watchRemovalJournal(t, r.Root)
		bindingOpens := watchRemovalOpens(t, filepath.Join(r.Root, "service", servicebinding.FileName))
		removeGone(t, r, "account")
		checkJournal(0)
		if got := bindingOpens(); got != 0 {
			t.Fatalf("removal opened the binding %d times, want 0", got)
		}
	})
	rows := append([]removeForeign{{"none", func(*testing.T, string) {}}}, removeForeignBindings()...)
	for _, foreign := range rows {
		t.Run("nothing_runs/"+foreign.name, func(t *testing.T) {
			r, _, _ := removeStopFixture(t)
			foreign.put(t, r.Root)
			removeGone(t, r, "account")
		})
		t.Run("registered_host/"+foreign.name, func(t *testing.T) {
			r, manager, _ := removeStopFixture(t)
			manager.registered = true
			foreign.put(t, r.Root)
			host, err := lockfile.AcquireExisting(t.Context(), r.Root, ".service-host.lock")
			removeMust(t, err)
			defer func() { _ = host.Close() }()
			manager.onRemove = func(localcell.ServiceDescriptor) { removeMust(t, host.Close()) }
			removeGone(t, r, "account")
			if !slices.Equal(manager.calls, []string{"inspect", "remove", "inspect"}) {
				t.Fatalf("the manager was asked %q", manager.calls)
			}
		})
	}
	// While a registered host runs, its programs are alive and it can be in the
	// middle of a start. The manager ends both with the host, so the removal
	// needs no programs and does not look at the name, also beside a descriptor
	// that names the installation's entry.
	for _, foreign := range []removeForeign{rows[0], rows[1]} {
		t.Run("registered_host_and_start/"+foreign.name, func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			manager.registered = true
			removeDescribe(t, d, removeEntryPayload(r.Root))
			removeOpenOperation(t, r.Root, "start")
			pid := removeLivePostgres(t, r.Root)
			foreign.put(t, r.Root)
			host, err := lockfile.AcquireExisting(t.Context(), r.Root, ".service-host.lock")
			removeMust(t, err)
			defer func() { _ = host.Close() }()
			manager.onRemove = func(localcell.ServiceDescriptor) {
				removeMust(t, unix.Kill(pid, unix.SIGKILL))
				removeMust(t, unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil))
				removeMust(t, os.Remove(filepath.Join(r.Root, "journal/operations.jsonl")))
				removeMust(t, host.Close())
			}
			removeGone(t, r, "account")
			if !slices.Equal(manager.calls, []string{"inspect", "remove", "inspect"}) {
				t.Fatalf("the manager was asked %q", manager.calls)
			}
		})
	}
	// The same holds with only a live server or only an open start.
	for _, name := range []string{"live_server", "open_start"} {
		t.Run(name, func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			manager.registered = true
			removeDescribe(t, d, removeEntryPayload(r.Root))
			rows[1].put(t, r.Root) // dangling binding link
			var pid int
			if name == "live_server" {
				pid = removeLiveServer(t, r.Root)
			} else {
				removeOpenOperation(t, r.Root, "start")
			}
			host, err := lockfile.AcquireExisting(t.Context(), r.Root, ".service-host.lock")
			removeMust(t, err)
			defer func() { _ = host.Close() }()
			manager.onRemove = func(localcell.ServiceDescriptor) {
				if pid != 0 {
					removeMust(t, unix.Kill(pid, unix.SIGKILL))
					removeMust(t, unix.Waitid(unix.P_PID, pid, nil, unix.WEXITED|unix.WNOWAIT, nil))
				} else {
					removeMust(t, os.Remove(filepath.Join(r.Root, "journal/operations.jsonl")))
				}
				removeMust(t, host.Close())
			}
			removeGone(t, r, "account")
			if !slices.Equal(manager.calls, []string{"inspect", "remove", "inspect"}) {
				t.Fatalf("the manager was asked %q", manager.calls)
			}
		})
	}
	// A PostgreSQL that somebody started by hand over a stopped cell can be
	// missing from its older record. Nothing is open and nothing seems to be
	// alive, so no repair is due, and the hold refuses the removal.
	for _, foreign := range []removeForeign{rows[0], rows[1]} {
		t.Run("unseen_postgres/"+foreign.name, func(t *testing.T) {
			r, _, _ := removeStopFixture(t)
			pid := removeUnseenPostgres(t, r.Root)
			removeMust(t, os.Remove(filepath.Join(r.Root, "journal/operations.jsonl")))
			foreign.put(t, r.Root)
			removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account"})
			if !removeLives(t, pid) {
				t.Fatal("the refusal ended PostgreSQL")
			}
		})
	}
	// Without a descriptor nothing asks for the record, whatever else is there.
	for _, foreign := range []removeForeign{rows[0], rows[1]} {
		t.Run("open_install/"+foreign.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			removeOpenOperation(t, r.Root, "install")
			foreign.put(t, r.Root)
			removeGone(t, r, "account")
		})
		t.Run("recorded_unit/"+foreign.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			recordedUnit(t, r)
			foreign.put(t, r.Root)
			removeGone(t, r, "account")
		})
		t.Run("recorded_unit_and_server/"+foreign.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			recordedUnit(t, r)
			foreign.put(t, r.Root)
			pid := removeChild(t)
			start, _ := removeChildIdentity(t, pid)
			removeProcess(t, r.Root, "server", pid, start)
			removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account", ProcessRunning: true})
		})
	}
}

func TestRemoveEnrolledService(t *testing.T) {
	for _, mode := range []string{"binding_only", "cut_descriptor", "changed_host"} {
		t.Run(mode, func(t *testing.T) {
			r, _ := removeFixture(t)
			payload := removeStage(t, r.Root)
			if mode != "binding_only" {
				removeServiceRecord(t, r.Root, "systemd-user")
				cell, err := localcell.New(localcell.Config{Root: r.Root})
				removeMust(t, err)
				descriptor, err := cell.ServiceDescriptor()
				removeMust(t, err)
				if mode == "changed_host" {
					descriptor.DesiredState = "stopped"
				}
				removeDescribe(t, descriptor, removeEntryPayload(r.Root))
			}
			j, err := trust.InspectHandoff(t.Context(), r.Root)
			removeMust(t, err)
			record, ok := servicebinding.Encode(servicebinding.Record{
				Generation: payload.Generation, ActivationRevision: j.Generations[payload.Generation].Revision, Revision: 1,
			})
			if !ok {
				t.Fatal("fixture binding did not encode")
			}
			removeBinding(t, r.Root, record)
			if mode == "changed_host" {
				removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
				info, err := os.Stat(payload.Host)
				removeMust(t, err)
				removeMust(t, os.Chmod(payload.Host, 0700))
				removeMust(t, os.WriteFile(payload.Host, []byte("changed"), 0700))
				removeMust(t, os.Chmod(payload.Host, info.Mode().Perm()))
				if err := trust.VerifyPayloadIdentity(payload, *j.Generations[payload.Generation].Receipt); err != trust.ReasonPayloadIdentity {
					t.Fatalf("changed host still verified or gave another reason: %v", err)
				}
				status, err := Status(t.Context(), r.Root)
				if err != nil || status.State != "stopped" {
					t.Fatalf("changed host fixture is not stopped: state %q, error %v", status.State, err)
				}
			}
			removeGone(t, r, "account")
		})
	}
}

// A descriptor that names the installation's entry names no generation. Without
// a usable record the removal cannot stop a live PostgreSQL, and it says so
// before it writes anything.
func TestRemoveEntryDescriptor(t *testing.T) {
	none := func(*testing.T, string) {}
	for name, put := range map[string]func(*testing.T, string){
		"no_record":    none,
		"empty_record": func(t *testing.T, root string) { removeBinding(t, root, nil) },
		"version_2": func(t *testing.T, root string) {
			good := string(bindingTestRecord(t, bindingTestGeneration))
			removeBinding(t, root, []byte(strings.Replace(good, `"version":1`, `"version":2`, 1)))
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			removeDescribe(t, d, removeEntryPayload(r.Root))
			put(t, r.Root)
			pid := removeLivePostgres(t, r.Root)
			removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account", BindingUnusable: true})
			if !removeLives(t, pid) || slices.Contains(manager.calls, "remove") {
				t.Fatal("the refusal ended PostgreSQL or removed a unit")
			}
		})
	}
	t.Run("registered", func(t *testing.T) {
		r, manager, d := removeStopFixture(t)
		manager.registered = true
		removeDescribe(t, d, removeEntryPayload(r.Root))
		pid := removeLivePostgres(t, r.Root)
		removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account", BindingUnusable: true})
		if !removeLives(t, pid) || !slices.Equal(manager.calls, []string{"inspect"}) || !manager.registered {
			t.Fatalf("the refusal ended PostgreSQL or the registration, or asked the manager %q", manager.calls)
		}
	})
	// A live process counts, whether or not it is the recorded one.
	for _, recorded := range []bool{true, false} {
		t.Run(fmt.Sprintf("unmatched/recorded_%t", recorded), func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			removeDescribe(t, d, removeEntryPayload(r.Root))
			pid := removeChild(t)
			if recorded {
				removeProcess(t, r.Root, "postgres", pid, "wrong")
			}
			removeProcess(t, r.Root, "postmaster", pid, "")
			removeUnmatchedPostgres(t, r.Root, pid)
			removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account", BindingUnusable: true})
			if !removeLives(t, pid) || slices.Contains(manager.calls, "remove") {
				t.Fatal("the refusal ended the process or removed a unit")
			}
		})
	}
	// Without a live PostgreSQL no program is needed.
	t.Run("nothing_runs", func(t *testing.T) {
		r, _, d := removeStopFixture(t)
		removeDescribe(t, d, removeEntryPayload(r.Root))
		removeGone(t, r, "account")
	})
	t.Run("server", func(t *testing.T) {
		r, _, d := removeStopFixture(t)
		removeDescribe(t, d, removeEntryPayload(r.Root))
		pid := removeChild(t)
		start, _ := removeChildIdentity(t, pid)
		removeProcess(t, r.Root, "server", pid, start)
		removeGone(t, r, "account")
		if removeLives(t, pid) {
			t.Fatal("the server survived the removal")
		}
	})
	// Neither the adapter alone nor the name of the program alone makes such a
	// descriptor. These two are treated as today.
	t.Run("other_adapter", func(t *testing.T) {
		r, _, d := removeStopFixture(t)
		d.Adapter = "foreground"
		removeDescribe(t, d, removeEntryPayload(r.Root))
		removeHalted(t, r, removeLivePostgres(t, r.Root))
	})
	t.Run("other_root", func(t *testing.T) {
		r, _, d := removeStopFixture(t)
		removeDescribe(t, d, removeEntryPayload(r.Root+".other"))
		removeHalted(t, r, removeLivePostgres(t, r.Root))
	})
}

// A record of a generation that is not installed gives no programs, and the
// descriptor's generation is not tried in its place. The next removal chooses
// again.
func TestRemoveBindingNotInstalled(t *testing.T) {
	r, _, d := removeStopFixture(t)
	removeBinding(t, r.Root, bindingTestRecord(t, removeOtherGeneration))
	pid := removeLivePostgres(t, r.Root)
	removeHalted(t, r, pid)
	removeBinding(t, r.Root, bindingTestRecord(t, d.Payload.Generation))
	removeGone(t, r, "account")
	if removeLives(t, pid) {
		t.Fatal("PostgreSQL survived the second removal")
	}
}

func removeMaintenanceFence(t *testing.T, root string) {
	t.Helper()
	removeJSON(t, root, "journal/maintenance.json", map[string]any{"generation": 1, "operation_id": "update-1", "since": "2026-01-01T00:00:00Z"})
}

// Some cells cannot be settled, whatever programs a removal has. A good record
// changes none of these answers, and the next removal gives the same one.
func TestRemoveUnsettled(t *testing.T) {
	const previous = "linux:previous:1"
	for _, row := range []struct {
		name    string
		put     func(t *testing.T, root string) []int // What has to live on.
		want    RemoveReason
		stopped bool // The requested state was written, and nothing else.
	}{
		{"server_and_previous_boot", func(t *testing.T, root string) []int {
			removeProcess(t, root, "worker", exitedRemovalPID(t), previous)
			return []int{removeLiveServer(t, root)}
		}, RemoveBusy, false},
		{"unseen_postgres_and_previous_boot", func(t *testing.T, root string) []int {
			pid := removeUnseenPostgres(t, root)
			removeProcess(t, root, "postgres", exitedRemovalPID(t), previous)
			return []int{pid}
		}, RemoveBusy, false},
		{"unreadable_postmaster_and_previous_boot", func(t *testing.T, root string) []int {
			removeOpenStart(t, root, "postgres")
			removeProcess(t, root, "postgres", exitedRemovalPID(t), previous)
			removeWrite(t, root, "pg/postmaster.pid", []byte("invalid"))
			return nil
		}, RemoveFailed, false},
		{"maintenance", func(t *testing.T, root string) []int {
			removeMaintenanceFence(t, root)
			return []int{removeLivePostgres(t, root)}
		}, RemoveUnfinished, false},
		{"maintenance_and_nothing_alive", func(t *testing.T, root string) []int {
			removeMaintenanceFence(t, root)
			removeOpenOperation(t, root, "start")
			return nil
		}, RemoveUnfinished, false},
		{"unmatched_server", func(t *testing.T, root string) []int {
			other := removeChild(t)
			removeProcess(t, root, "server", other, "wrong")
			return []int{removeLivePostgres(t, root), other}
		}, RemoveBusy, true},
		{"unseen_postgres_at_another_step", func(t *testing.T, root string) []int {
			pid := removeUnseenPostgres(t, root)
			removeOpenStart(t, root, "server")
			return []int{pid}
		}, RemoveFailed, true},
		{"unseen_postgres_at_another_step_and_server", func(t *testing.T, root string) []int {
			pid := removeUnseenPostgres(t, root)
			removeOpenStart(t, root, "server")
			return []int{pid, removeLiveServer(t, root)}
		}, RemoveBusy, true},
		{"unseen_postgres_without_operation_and_server", func(t *testing.T, root string) []int {
			pid := removeUnseenPostgres(t, root)
			removeMust(t, os.Remove(filepath.Join(root, "journal/operations.jsonl")))
			return []int{pid, removeLiveServer(t, root)}
		}, RemoveBusy, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _, d := removeStopFixture(t)
			removeBinding(t, r.Root, bindingTestRecord(t, d.Payload.Generation))
			pids := row.put(t, r.Root)
			before := removeSnapshot(t, filepath.Dir(r.Root))
			for run := 1; run <= 2; run++ {
				got, err := Remove(t.Context(), r)
				if want := (RemoveResult{AccountID: "account"}); err != row.want || got != want {
					t.Fatalf("removal %d gave %v with %+v, want %v with %+v", run, err, got, row.want, want)
				}
				after := removeSnapshot(t, filepath.Dir(r.Root))
				if name := filepath.Join(r.Root, removeDescriptor); row.stopped {
					removeOnlyStopped(t, before[name].data, after[name].data)
					after[name] = before[name]
				}
				if !maps.Equal(before, after) {
					t.Fatalf("removal %d changed something else", run)
				}
			}
			for _, pid := range pids {
				if !removeLives(t, pid) {
					t.Fatal("a refusal ended a process")
				}
			}
		})
	}
}

// removeStopContext ends at the look that removeStopService takes at it. The
// programs are chosen then, and nothing has been written.
type removeStopContext struct {
	context.Context
	cancel context.CancelFunc
}

func (c removeStopContext) Err() error {
	var pc [1]uintptr
	frame, _ := runtime.CallersFrames(pc[:runtime.Callers(2, pc[:])]).Next()
	if strings.HasSuffix(frame.Function, "/install.removeStopService") {
		c.cancel()
	}
	return c.Context.Err()
}

func TestRemoveCancelledBeforeRepair(t *testing.T) {
	r, manager, d := removeStopFixture(t)
	removeBinding(t, r.Root, bindingTestRecord(t, d.Payload.Generation))
	pid := removeLivePostgres(t, r.Root)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	removeUnchanged(removeStopContext{ctx, cancel}, t, r, RemoveCancelled, "account")
	if !removeLives(t, pid) || !slices.Equal(manager.calls, []string{"inspect"}) {
		t.Fatal("a cancelled removal went on")
	}
}

// removeChosenContext cancels after the selected read in chooseStopGeneration.
type removeChosenContext struct {
	context.Context
	cancel context.CancelFunc
	read   func() bool
}

func (c removeChosenContext) Err() error {
	var pc [1]uintptr
	frame, _ := runtime.CallersFrames(pc[:runtime.Callers(2, pc[:])]).Next()
	if strings.HasSuffix(frame.Function, "/install.(*removeService).chooseStopGeneration") && c.read() {
		c.cancel()
	}
	return c.Context.Err()
}

func removeCancelledSelection(t *testing.T, r RemoveRequest, wantJournal int) {
	t.Helper()
	parent := filepath.Dir(r.Root)
	before := removeSnapshot(t, parent)
	// The snapshots open both records too. Count only the opens during Remove.
	binding := watchRemovalOpens(t, filepath.Join(r.Root, "service", servicebinding.FileName))
	journal := watchRemovalOpens(t, filepath.Join(r.Root, removeHandoffJournal))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cut := removeChosenContext{Context: ctx, cancel: cancel, read: func() bool {
		return binding() >= 1 && journal() >= wantJournal
	}}
	result, err := Remove(cut, r)
	if err != RemoveCancelled || result != (RemoveResult{AccountID: "account"}) {
		t.Fatalf("after selection, the removal gave %v with %+v, want cancelled with the account", err, result)
	}
	if gotBinding, gotJournal := binding(), journal(); gotBinding != 1 || gotJournal != wantJournal {
		t.Fatalf("binding and activation journal opened %d and %d times, want 1 and %d", gotBinding, gotJournal, wantJournal)
	}
	if !maps.Equal(before, removeSnapshot(t, parent)) {
		t.Fatal("the cancelled removal changed the tree")
	}
}

func TestRemoveLateCancel(t *testing.T) {
	for _, row := range []struct {
		name        string
		wantJournal int
		put         func(*testing.T, RemoveRequest)
	}{
		{"foreign_binding", 0, func(t *testing.T, r RemoveRequest) {
			removeBinding(t, r.Root, bindingTestRecord(t, bindingTestGeneration))
			removeMust(t, os.Chmod(filepath.Join(r.Root, "service", servicebinding.FileName), 0644))
		}},
		{"damaged_binding", 0, func(t *testing.T, r RemoveRequest) { removeBinding(t, r.Root, []byte("{")) }},
		{"journal", 1, func(t *testing.T, r RemoveRequest) {
			pairs, err := trust.ReadActivationPairs(r.Root, r.InstallationID)
			removeMust(t, err)
			removePairBinding(t, r.Root, pairs.Active)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, manager, d := removeStopFixture(t)
			removeDescribe(t, d, removeEntryPayload(r.Root))
			pid := removeLivePostgres(t, r.Root)
			row.put(t, r)
			removeCancelledSelection(t, r, row.wantJournal)
			if !removeLives(t, pid) || !slices.Equal(manager.calls, []string{"inspect"}) {
				t.Fatal("the refusal ended PostgreSQL or asked the manager to remove the unit")
			}
		})
	}
}

// The reconciliation after a restart of the computer deletes the records of the
// earlier start. A removal that was cancelled before it leaves them.
func TestRemoveCancelledBeforeReconciliation(t *testing.T) {
	state := func(t *testing.T, entry bool) (RemoveRequest, *removeManager) {
		r, manager, d := removeStopFixture(t)
		if entry {
			removeDescribe(t, d, removeEntryPayload(r.Root))
			removeBinding(t, r.Root, []byte("{"))
		} else {
			removeBinding(t, r.Root, bindingTestRecord(t, d.Payload.Generation))
		}
		removeOpenOperation(t, r.Root, "start")
		pid := exitedRemovalPID(t)
		removeProcess(t, r.Root, "postgres", pid, "linux:previous:1")
		removeProcess(t, r.Root, "postmaster", pid, "")
		removeProcess(t, r.Root, "server", exitedRemovalPID(t), "linux:previous:1")
		return r, manager
	}
	for _, row := range []struct {
		name  string
		entry bool
	}{
		{"cancelled", false},
		{"no_gen", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, manager := state(t, row.entry)
			removeCancelledSelection(t, r, 0)
			if !slices.Equal(manager.calls, []string{"inspect"}) {
				t.Fatalf("a cancelled removal asked the manager %q", manager.calls)
			}
		})
	}
	t.Run("not_cancelled", func(t *testing.T) {
		r, _ := state(t, false)
		removeGone(t, r, "account")
	})
}

// Nothing but a removal can end the programs of an outdated installation, and
// without the user manager not even that. The result says that the manager could.
func TestRemoveOutdatedOffline(t *testing.T) {
	r, manager, _ := removeStopFixture(t)
	removeLogin(t, r.Root)
	pid := removeLivePostgres(t, r.Root)
	removeOutdate(t, r)
	manager.inspectErr = localcell.ErrServiceManagerUnavailable
	removeKept(t, r, RemoveBusy, RemoveResult{AccountID: "account", ProcessRunning: true, ManagerCanStop: true})
	if !removeLives(t, pid) {
		t.Fatal("the refusal ended PostgreSQL")
	}
}
