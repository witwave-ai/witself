package install

import (
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell"
)

func TestStatus(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		reason      StatusReason
	}{
		{"bad-path", "", StatusRequestInvalid}, {"missing", "", StatusNotInstalled},
		{"bad-record", "", StatusUnreadable}, {"bad-manifest", "", StatusUnreadable},
		{"wrong-id", "", StatusUnreadable}, {"cancelled", "", StatusCancelled},
		{"record", "unfinished", ""}, {"install", "unfinished", ""}, {"update", "unfinished", ""},
		{"incomplete", "unfinished", ""}, {"no-data", "unfinished", ""}, {"retained", "unfinished", ""}, {"busy", "busy", ""},
		{"start", "interrupted", ""}, {"stopped", "stopped", ""}, {"running", "running", ""},
		{"unready", "running", ""}, {"mismatch", "partial", ""}, {"partial", "partial", ""},
		{"server-down", "running", ""}, {"no-worker", "partial", ""}, {"worker-only", "partial", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			root := r.Root
			ctx := t.Context()
			var m localcell.Manifest
			raw, err := os.ReadFile(filepath.Join(root, "manifest.json"))
			removeMust(t, err)
			removeMust(t, json.Unmarshal(raw, &m))
			if tc.name != "no-data" {
				removeMust(t, os.Mkdir(filepath.Join(root, "pg"), 0700))
			}
			want := StatusResult{InstallationID: removeID, AccountID: "account", State: tc.state, Endpoint: "http://127.0.0.1:16002"}
			switch tc.name {
			case "bad-path":
				root = "relative"
			case "missing":
				root = filepath.Join(filepath.Dir(root), "missing")
			case "bad-record":
				removeWrite(t, root, removeMarker, []byte("{}"))
			case "bad-manifest":
				removeWrite(t, root, "manifest.json", []byte("{"))
			case "wrong-id":
				removeManifest(t, root, "lc_bbcdefghijklmnop")
			case "cancelled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "record":
				entries, err := os.ReadDir(root)
				removeMust(t, err)
				for _, entry := range entries {
					if entry.Name() != removeMarker {
						removeMust(t, os.RemoveAll(filepath.Join(root, entry.Name())))
					}
				}
				want.Endpoint, want.AccountID = "", ""
			case "install", "update", "start":
				removeOpenOperation(t, root, tc.name)
			case "incomplete", "retained":
				m.Installed = tc.name == "retained"
				m.RemovalRetained = tc.name == "retained"
				removeJSON(t, root, "manifest.json", m)
			case "busy":
				removeOpenOperation(t, root, "install")
				removeHeld(t, root, ".owner.lock")
			case "partial":
				removeProcess(t, root, "server", os.Getpid(), "wrong")
			case "running", "unready", "server-down", "mismatch":
				health := func(ready bool) int {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						if !ready {
							w.WriteHeader(http.StatusServiceUnavailable)
						}
					}))
					t.Cleanup(server.Close)
					return server.Listener.Addr().(*net.TCPAddr).Port
				}
				m.Ports.ServerHealth = health(tc.name != "server-down")
				m.Ports.WorkerHealth = health(tc.name != "unready")
				removeJSON(t, root, "manifest.json", m)
				pid := os.Getpid()
				start, _ := removeChildIdentity(t, pid)
				for _, component := range []string{"server", "worker", "postgres", "postmaster"} {
					if component == "postgres" && tc.name == "mismatch" {
						start = "wrong"
					}
					removeProcess(t, root, component, pid, start)
				}
				want.Ready = tc.name != "unready" && tc.name != "server-down"
			case "no-worker", "worker-only":
				start, _ := removeChildIdentity(t, os.Getpid())
				for _, component := range []string{"server", "worker", "postgres", "postmaster"} {
					if (component == "worker") == (tc.name == "worker-only") {
						removeProcess(t, root, component, os.Getpid(), start)
					}
				}
			}
			parent := filepath.Dir(r.Root)
			before := removeSnapshot(t, parent)
			got, err := Status(ctx, root)
			if !maps.Equal(before, removeSnapshot(t, parent)) {
				t.Fatal("status changed the root")
			}
			if tc.reason != "" {
				if err != tc.reason || err.Error() != "status: "+string(tc.reason) || got != (StatusResult{}) {
					t.Fatalf("expected refusal %s, got %v", tc.reason, err)
				}
			} else if err != nil || got != want {
				t.Fatalf("expected %s ready=%t, got %s ready=%t error=%v", want.State, want.Ready, got.State, got.Ready, err)
			}
		})
	}
}
