package install

import (
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"golang.org/x/sys/unix"
)

func writeStartUpdateCut(t *testing.T, root, state string) {
	t.Helper()
	switch state {
	case "line":
		removeOpenOperation(t, root, "update")
	case "fence":
		removeWrite(t, root, "journal/maintenance.json", []byte(`{"generation":1,"operation_id":"update-1","since":"2026-01-01T00:00:00Z"}`+"\n"))
	case "torn":
		removeWrite(t, root, "journal/operations.jsonl", []byte(`{"operation":"update"`))
	default:
		t.Fatal("unknown start cut")
	}
}

func TestRegistrationRecordUpdateAdmission(t *testing.T) {
	for _, site := range []string{"publish", "sync"} {
		for _, state := range []string{"line", "fence"} {
			t.Run(site+"/"+state, func(t *testing.T) {
				r, _ := removeFixture(t)
				removeLogin(t, r.Root)
				removeServiceRecord(t, r.Root, "systemd-user")
				adapter := localcell.NewServiceAdapter()
				d := localcell.ServiceDescriptor{InstallationID: removeID, Root: r.Root}
				watch := -1
				if site == "sync" {
					removeWrite(t, r.Root, registrationRecord, []byte(plannedPaths(adapter, d).encode()))
				}
				var before map[string]removeEntry
				ctx := &removeCutContext{Context: t.Context(), at: "/install.recordRegistration", afterFlock: true, cut: func() {
					owner, err := lockfile.AcquireExisting(t.Context(), r.Root, ".owner.lock")
					if owner != nil {
						removeMust(t, owner.Close())
					}
					if !errors.Is(err, lockfile.ErrBusy) {
						t.Fatal("registration cut ran before the owner lock")
					}
					writeStartUpdateCut(t, r.Root, state)
					before = removeSnapshot(t, filepath.Dir(r.Root))
					if site == "sync" {
						watch, err = unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
						removeMust(t, err)
						t.Cleanup(func() { removeMust(t, unix.Close(watch)) })
						_, err = unix.InotifyAddWatch(watch, filepath.Join(r.Root, registrationRecord), unix.IN_OPEN)
						removeMust(t, err)
					}
				}}
				changed, err := recordRegistration(ctx, d, adapter, nil, func() error {
					t.Fatal("registration reached its publication callback")
					return nil
				})
				if before == nil || changed || state == "line" && !errors.Is(err, localcell.ErrUpdateOpen) ||
					state == "fence" && localcell.ClassifyCheckpointFailure(err).Class != "local_maintenance_fence_active" {
					t.Fatalf("registration admitted the %s at %s: %v", state, site, err)
				}
				if watch >= 0 {
					var events [256]byte
					if _, err := unix.Read(watch, events[:]); !errors.Is(err, unix.EAGAIN) {
						t.Fatal("registration opened the existing record for sync")
					}
				}
				if !maps.Equal(before, removeSnapshot(t, filepath.Dir(r.Root))) {
					t.Fatal("refused registration changed durable state")
				}
			})
		}
	}
}

// A record is either absent or whole. A cut write leaves no record, a stray
// private file is ignored by readers and removal and replaced by the next
// publication, and publication never replaces a record that appeared meanwhile.
func TestRegistrationPublishedWhole(t *testing.T) {
	for _, row := range []string{"short", "stray", "stray_removed", "occupied"} {
		t.Run(row, func(t *testing.T) {
			r, _ := removeFixture(t)
			removeLogin(t, r.Root)
			removeServiceRecord(t, r.Root, "systemd-user")
			adapter := localcell.NewServiceAdapter()
			d := localcell.ServiceDescriptor{InstallationID: removeID, Root: r.Root}
			paths := plannedPaths(adapter, d)
			if !paths.valid(removeID) {
				t.Fatal("fixture planned invalid paths")
			}
			record := filepath.Join(r.Root, registrationRecord)
			pending := filepath.Join(r.Root, "service", registrationPending)
			publish := func() (bool, error) {
				return recordRegistration(t.Context(), d, adapter, nil, func() error { return nil })
			}
			gone := func(path string) bool {
				_, err := os.Lstat(path)
				return errors.Is(err, os.ErrNotExist)
			}
			replaceWrite := func(write func(*os.File, string) error) {
				old := registrationWrite
				registrationWrite = write
				t.Cleanup(func() { registrationWrite = old })
			}
			switch row {
			case "short":
				replaceWrite(func(f *os.File, data string) error {
					_, _ = f.WriteString(data[:len(data)/2])
					return io.ErrShortWrite
				})
				created, err := publish()
				if !created || err != ServiceRegistrationFailed || !gone(record) || !gone(pending) {
					t.Fatal("a cut write left a record or its private file")
				}
				registrationWrite = func(f *os.File, data string) error {
					_, err := f.WriteString(data)
					return err
				}
			case "stray", "stray_removed":
				removeWrite(t, r.Root, "service/"+registrationPending, []byte("v1\x00partial"))
			case "occupied":
				other := "v1\x00" + paths.unit + ".other\x00" + paths.link
				replaceWrite(func(f *os.File, data string) error {
					removeWrite(t, r.Root, registrationRecord, []byte(other))
					_, err := f.WriteString(data)
					return err
				})
				created, err := publish()
				if !created || err != ServiceConflict || string(fixtureBytes(t, record)) != other || !gone(pending) {
					t.Fatal("publication replaced a record that appeared meanwhile")
				}
				return
			}
			if got, err := readRegistration(r.Root, removeID); err != nil || got != (unitPaths{}) {
				t.Fatal("a reader saw a record that was never published")
			}
			if row == "stray_removed" {
				removeGone(t, r, "account")
				return
			}
			created, err := publish()
			info, statErr := os.Lstat(record)
			if !created || err != nil || statErr != nil || !validRegistration(info, os.Geteuid()) ||
				info.Sys().(*syscall.Stat_t).Nlink != 1 || string(fixtureBytes(t, record)) != paths.encode() || !gone(pending) {
				t.Fatal("the next publication did not leave one whole record")
			}
			if got, err := readRegistration(r.Root, removeID); err != nil || got != paths {
				t.Fatal("published record does not name the planned paths")
			}
		})
	}
}
