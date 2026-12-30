package install

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// These rows pin the registration record an installed Linux program reads to
// locate service files. Its byte and path limits can both outlive the writer.
func TestFreezeLimits(t *testing.T) {
	t.Run("15", func(t *testing.T) {
		const id = "fixture"
		root := t.TempDir()
		removeMust(t, os.Mkdir(filepath.Join(root, "service"), 0700))
		path := filepath.Join(root, registrationRecord)

		for _, row := range []struct {
			name           string
			linkSize, size int
			wantErr        error
		}{
			{"last_valid_link", 4095, 8173, nil},
			{"link_one_byte_over", 4096, 8175, ServiceConflict},
		} {
			t.Run(row.name, func(t *testing.T) {
				name := "witself-cell-" + id + ".service"
				base := filepath.Join(root, "d", "systemd", "user", "default.target.wants", name)
				padding := row.linkSize - len(base)
				prefix := strings.Repeat("segment/", padding/8) + strings.Repeat("d", padding%8+1)
				dir := filepath.Join(root, prefix, "systemd", "user")
				paths := unitPaths{unit: filepath.Join(dir, name), link: filepath.Join(dir, "default.target.wants", name)}
				raw := "v1\x00" + paths.unit + "\x00" + paths.link
				if len(raw) != row.size || len(paths.link) != row.linkSize {
					t.Fatal("registration path fixture has the wrong length")
				}
				removeMust(t, os.WriteFile(path, []byte(raw), 0600))
				if row.wantErr != nil {
					paths = unitPaths{}
				}
				if got, err := readRegistration(root, id); got != paths || err != row.wantErr {
					t.Fatalf("read registration accepted paths %t with %v, want paths %t with %v", got != (unitPaths{}), err, paths != (unitPaths{}), row.wantErr)
				}
			})
		}

		for _, row := range []struct {
			name    string
			size    int
			wantErr error
		}{
			{"bytes_8195", 8195, nil},
			{"bytes_8196", 8196, ServiceConflict},
		} {
			t.Run(row.name, func(t *testing.T) {
				raw := strings.Repeat("x", row.size)
				removeMust(t, os.WriteFile(path, []byte(raw), 0600))
				f, err := os.Open(path)
				removeMust(t, err)
				defer func() { removeMust(t, f.Close()) }()
				if row.wantErr != nil {
					raw = ""
				}
				if got, err := registrationBytes(f); got != raw || err != row.wantErr {
					t.Fatalf("read registration bytes gave %d bytes and %v, want %d bytes and %v", len(got), err, len(raw), row.wantErr)
				}
				if got, err := readRegistration(root, id); got != (unitPaths{}) || err != ServiceConflict {
					t.Fatalf("invalid path record gave paths %t and %v, want service conflict", got != (unitPaths{}), err)
				}
			})
		}
	})
}
