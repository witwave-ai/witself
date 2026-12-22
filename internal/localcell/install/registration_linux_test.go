package install

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"golang.org/x/sys/unix"
)

// Keep both paths outside the current login's search directories.
func recordedUnit(t *testing.T, r RemoveRequest) (string, string) {
	t.Helper()
	home := removeLogin(t, r.Root)
	dir := filepath.Join(home, "previous", "systemd", "user")
	unit, link := filepath.Join(dir, removeUnit), filepath.Join(dir, "default.target.wants", removeUnit)
	removeWrite(t, r.Root, registrationRecord, []byte("v1\x00"+unit+"\x00"+link))
	return unit, link
}

func TestRemoveRecordedPaths(t *testing.T) {
	for _, session := range []string{"online", "offline"} {
		for _, descriptor := range []string{"managed", "missing"} {
			for _, entry := range []string{"unit", "link", "gone", "late_unit", "late_link", "late_invalid"} {
				t.Run(session+"/"+descriptor+"/"+entry, func(t *testing.T) {
					r, manager := removeFixture(t)
					unit, link := recordedUnit(t, r)
					if descriptor == "managed" {
						removeServiceRecord(t, r.Root, "systemd-user")
					}
					want := RemoveServiceConflict
					if session == "offline" {
						manager.inspectErr = localcell.ErrServiceManagerUnavailable
						want = RemoveManagerUnavailable
					}
					plant := func() {
						switch entry {
						case "unit", "late_unit":
							removeMust(t, os.MkdirAll(unit, 0700))
						case "link", "late_link":
							removeMust(t, os.MkdirAll(filepath.Dir(link), 0700))
							removeMust(t, os.Symlink("missing", link))
						case "late_invalid":
							removeMust(t, os.Chmod(filepath.Join(r.Root, registrationRecord), 0644))
						}
					}
					parent := filepath.Dir(r.Root)
					switch {
					case entry == "gone":
						home := filepath.Join(parent, "login")
						before := removeSnapshot(t, home)
						removeGone(t, r, "account")
						if len(manager.calls) != 2 || !maps.Equal(before, removeSnapshot(t, home)) {
							t.Fatal("missing a manager check or changed the login")
						}
					case strings.HasPrefix(entry, "late_"):
						if entry == "late_invalid" {
							want = RemoveServiceConflict
						}
						var before map[string]removeEntry
						manager.onInspect = func() {
							if len(manager.calls) == 2 {
								plant()
								before = removeSnapshot(t, parent)
							}
						}
						if _, err := Remove(t.Context(), r); err != want || before == nil || !maps.Equal(before, removeSnapshot(t, parent)) {
							t.Fatalf("locked inspection returned %v or changed files, want %v", err, want)
						}
					default:
						plant()
						removeUnchanged(t.Context(), t, r, want, "account")
						if len(manager.calls) != 1 {
							t.Fatal("first inspection missed recorded entry")
						}
					}
				})
			}
		}
	}
}

func TestRemoveInvalidRegistration(t *testing.T) {
	for _, kind := range []string{"link", "directory", "mode", "hardlink", "fifo", "empty", "version", "relative", "different_id", "missing_link", "other_link", "trailing", "oversized"} {
		t.Run(kind, func(t *testing.T) {
			r, manager := removeFixture(t)
			unit, link := recordedUnit(t, r)
			removeServiceRecord(t, r.Root, "systemd-user")
			path := filepath.Join(r.Root, registrationRecord)
			switch kind {
			case "link", "directory", "fifo":
				removeMust(t, os.Rename(path, path+".original"))
				switch kind {
				case "link":
					removeMust(t, os.Symlink(path+".original", path))
				case "directory":
					removeMust(t, os.Mkdir(path, 0700))
				case "fifo":
					removeMust(t, unix.Mkfifo(path, 0600))
				}
			case "hardlink":
				removeMust(t, os.Link(path, path+".second"))
			case "mode":
				removeMust(t, os.Chmod(path, 0644))
			default:
				data := "v1\x00" + unit + "\x00" + link
				bad := map[string]string{
					"empty": "", "version": "v2" + data[2:], "relative": "v1\x00" + strings.TrimPrefix(unit, "/") + "\x00" + strings.TrimPrefix(link, "/"),
					"different_id": strings.ReplaceAll(data, removeID, "other"),
					"missing_link": "v1\x00" + unit, "other_link": data + ".other",
					"trailing": data + "\x00", "oversized": strings.Repeat("x", 9000),
				}
				removeWrite(t, r.Root, registrationRecord, []byte(bad[kind]))
			}
			removeUnchanged(t.Context(), t, r, RemoveServiceConflict, "account")
			manager.inspectErr = localcell.ErrServiceManagerUnavailable
			removeUnchanged(t.Context(), t, r, RemoveServiceConflict, "account")
		})
	}
}

func TestRegistrationIdentity(t *testing.T) {
	r, _ := removeFixture(t)
	recordedUnit(t, r)
	before := removeSnapshot(t, filepath.Dir(r.Root))
	info, err := os.Lstat(filepath.Join(r.Root, registrationRecord))
	removeMust(t, err)
	// Supply the other identity to the same metadata check without chown.
	if !validRegistration(info, os.Geteuid()) || validRegistration(info, os.Geteuid()+1) {
		t.Fatal("registration owner check")
	}
	if removeUnitDirectoriesFor(os.Getuid(), os.Getuid()+1) != nil {
		t.Fatal("different real and effective users admitted a directory search")
	}
	if !maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
		t.Fatal("identity checks changed the cell or login")
	}
}

func TestRemoveRegisteredWithError(t *testing.T) {
	for _, scenario := range []string{"online", "manager_returns", "after_remove"} {
		t.Run(scenario, func(t *testing.T) {
			r, manager := removeFixture(t)
			removeLogin(t, r.Root)
			removeServiceRecord(t, r.Root, "systemd-user")
			want := RemoveServiceConflict
			manager.registered = scenario == "after_remove"
			if manager.registered {
				want = RemoveFailed
			}
			if scenario == "manager_returns" {
				manager.inspectErr = localcell.ErrServiceManagerUnavailable
			}
			manager.onInspect = func() {
				if len(manager.calls) > 1 {
					manager.registered = true
					manager.inspectErr = errors.New("registration changed")
				}
			}
			removeUnchanged(t.Context(), t, r, want, "account")
			if len(manager.calls) < 2 {
				t.Fatal("missed registered observation at recheck")
			}
		})
	}
}
