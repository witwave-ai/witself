package lockfile_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// These rows pin the installation marker rules an installed program keeps across
// updates. A record written by a later release can still be read by that program.
func TestFreezeLimits(t *testing.T) {
	t.Run("01", func(t *testing.T) {
		t.Run("codec", func(t *testing.T) {
			const uid = "1234"
			root := t.TempDir()
			freezeInstallationRecordRows(t, root, uid, func(t *testing.T, path, want string) {
				t.Helper()
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				id, err := lockfile.DecodeInstallationRecord(raw, root, uid)
				if want == "" {
					if id != "" || err == nil || err.Error() != "installation record refused" {
						t.Fatalf("installation decoder refusal gave ID length %d and %v", len(id), err)
					}
				} else if id != want || err != nil {
					t.Fatalf("installation decoder gave ID length %d and %v, want the supplied ID of length %d", len(id), err, len(want))
				}
			})
		})
		t.Run("installed", func(t *testing.T) {
			if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
				t.Skip("handoff inspection opens installation markers only on Linux and macOS")
			}
			if os.Geteuid() == 0 {
				t.Skip("installation markers refuse owner UID zero")
			}
			parent, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(parent, "cell")
			if err := trust.CreateInstallation(t.Context(), root, "fixture"); err != nil {
				t.Fatalf("create installation fixture: %v", err)
			}
			freezeInstallationRecordRows(t, root, strconv.Itoa(os.Geteuid()), func(t *testing.T, _, want string) {
				t.Helper()
				var wantErr error
				if want == "" {
					wantErr = trust.ReasonInstallationInvalid
				}
				if _, err := trust.InspectHandoff(t.Context(), root); err != wantErr {
					t.Fatalf("inspect handoff: got %v, want %v", err, wantErr)
				}
			})
		})
	})
}

func freezeInstallationRecordRows(t *testing.T, root, uid string, check func(*testing.T, string, string)) {
	t.Helper()
	rootJSON, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".witself-installation.json")
	for _, row := range []struct {
		name   string
		id     string
		extra  string
		size   int
		refuse bool
	}{
		{name: "four_members_id_1", id: "a"},
		{name: "id_64", id: strings.Repeat("Aa0-", 16)},
		{name: "id_0", refuse: true},
		{name: "id_65", id: strings.Repeat("Aa0-", 16) + "x", refuse: true},
		{name: "fifth_member", id: "a", extra: `,"other":true`, refuse: true},
		{name: "repeated_member", id: "a", extra: `,"installation_id":"a"`, refuse: true},
		{name: "bytes_65536", id: "a", size: 65536},
		{name: "bytes_65537", id: "a", size: 65537, refuse: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			raw := fmt.Sprintf(`{"format":2,"root":%s,"uid":%q,"installation_id":%q%s}`, rootJSON, uid, row.id, row.extra)
			if row.size != 0 {
				raw += strings.Repeat(" ", row.size-len(raw))
			}
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			want := row.id
			if row.refuse {
				want = ""
			}
			check(t, path, want)
		})
	}
}
