package install

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
)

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
