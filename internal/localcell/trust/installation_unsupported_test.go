//go:build !linux && !darwin

package trust

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func TestInstallationUnsupported(t *testing.T) {
	parent := t.TempDir()
	for _, exists := range []bool{false, true} {
		root := filepath.Join(parent, "cell")
		if exists {
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		for _, resolve := range []func(string) (string, error){lockfile.InstallationPhysicalPath, lockfile.PhysicalPathOutsideInstallation} {
			if path, err := resolve(root); path != "" || err != lockfile.ErrUnsafe {
				t.Fatal("unsupported path accepted")
			}
		}
		if err := CreateInstallation(t.Context(), root, "lc_abcdefghijklmnop"); err != ReasonInstallationInvalid {
			t.Fatal("unsupported creation did not refuse")
		}
		session, err := openWriterSession(t.Context(), root)
		if session != nil || err != ReasonInstallationInvalid || session.revalidate(t.Context()) != ReasonInstallationInvalid || session.close() != ReasonInstallationInvalid {
			t.Fatal("unsupported session did not refuse")
		}
		check := parent
		if exists {
			check = root
		}
		if entries, err := os.ReadDir(check); err != nil || len(entries) != 0 {
			t.Fatal("unsupported operation changed the tree")
		}
	}
}
