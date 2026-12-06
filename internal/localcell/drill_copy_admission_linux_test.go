package localcell

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestDrillCopyAdmissionSourceSpecial(t *testing.T) {
	t.Run("source_special", func(t *testing.T) {
		r := drillCopyAdmissionStart(t)
		name := filepath.Join(r.dir, drillCopyAdmissionPayload)
		drillAssert(t, os.Remove(name) == nil, "admission fixture could not remove regular source leaf")
		drillAssert(t, unix.Mkfifo(name, 0o600) == nil, "admission fixture could not create source FIFO")
		r.checkReadOnly(func() {
			root, err := os.OpenRoot(r.dir)
			drillAssert(t, err == nil, "admission fixture could not open source root")
			defer func() { drillAssert(t, root.Close() == nil, "admission fixture could not close source root") }()
			f, err := drillCopyOpen(r.ctx, root, drillCopyAdmissionPayload, false)
			if f != nil {
				drillAssert(t, f.Close() == nil, "admission fixture could not close returned source leaf")
			}
			drillAssert(t, errors.Is(err, unix.EINVAL), "admission source open did not reject a FIFO")
			drillAssert(t, f == nil, "admission source open returned a FIFO handle")
		})
	})
}
