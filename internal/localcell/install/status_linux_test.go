package install

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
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
				removeWrite(t, root, "pg/PG_VERSION", []byte("16\n"))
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
						w.Header().Set("X-Witself-Process-ID", strconv.Itoa(os.Getpid()))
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

// statusLease is the record a service host publishes, with the member names of
// serviceLeaseRecord. The boot is the process identity without its start ticks.
func statusLease(t *testing.T, pid int) map[string]any {
	t.Helper()
	start, alive := removeChildIdentity(t, pid)
	if !alive {
		t.Fatal("the fixture host is not running")
	}
	return map[string]any{
		"version": 1, "boot_id": start[:strings.LastIndexByte(start, ':')], "start_identity": start,
		"pid": pid, "owner": strconv.Itoa(os.Geteuid()), "installation_id": removeID,
	}
}

// The recorded children stay alive in every row, and answer their probes as
// ready unless the row says otherwise.
func TestStatusServiceHost(t *testing.T) {
	testStatusServiceHost(t, false)
}

func TestStatusWithPredecessorProjections(t *testing.T) {
	testStatusServiceHost(t, true)
}

func testStatusServiceHost(t *testing.T, predecessor bool) {
	t.Helper()
	const lease = "service/lease.json"
	for _, tc := range []struct {
		name, state string
		ready       bool
		reason      StatusReason
	}{
		{"unconfigured", "running", true, ""}, {"no_descriptor", "running", true, ""},
		{"live", "running", true, ""}, {"live_busy", "busy", true, ""},
		{"live_faulted", "faulted", true, ""},
		{"dead", "running", false, ""}, {"reused_pid", "running", false, ""}, {"old_boot", "running", false, ""},
		{"wrong_owner", "running", false, ""}, {"wrong_installation", "running", false, ""},
		{"no_lease", "running", false, ""}, {"no_lease_busy", "busy", false, ""},
		{"bad_lease", "running", false, ""}, {"extra_lease_field", "running", false, ""}, {"open_lease", "running", false, ""},
		{"bad_descriptor", "running", false, ""}, {"foreign_descriptor", "running", false, ""},
		{"open_descriptor", "running", false, ""}, {"open_directory", "running", false, ""},
		{"replaced", "running", false, ""}, {"died_during", "running", false, ""}, {"configured_during", "running", false, ""},
		{"unready_server", "running", false, ""}, {"unready_worker", "running", false, ""},
		{"missing_manifest", "unfinished", false, ""}, {"unfinished", "unfinished", true, ""},
		{"bad_manifest", "", false, StatusUnreadable}, {"wrong_id", "", false, StatusUnreadable},
		{"cancelled", "", false, StatusCancelled}, {"cancelled_during", "", false, StatusCancelled},
	} {
		if predecessor && !slices.Contains([]string{"live", "live_busy", "live_faulted", "dead"}, tc.name) {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			root, parent := r.Root, filepath.Dir(r.Root)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cell, err := localcell.New(localcell.Config{Root: root})
			removeMust(t, err)
			removeMust(t, os.Mkdir(filepath.Join(root, "pg"), 0700))
			// The server's probe runs this between the two host observations.
			var during atomic.Pointer[func() error]
			setDuring := func(change func() error) { during.Store(&change) }
			var answered atomic.Int32
			health := func(component string) int {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("X-Witself-Process-ID", strconv.Itoa(os.Getpid()))
					if component == "server" {
						if change := during.Load(); change != nil && (*change)() != nil {
							t.Error("the change during the probe failed")
						}
					}
					if tc.name == "unready_"+component {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					answered.Add(1)
				}))
				t.Cleanup(server.Close)
				return server.Listener.Addr().(*net.TCPAddr).Port
			}
			var m localcell.Manifest
			raw, err := os.ReadFile(filepath.Join(root, "manifest.json"))
			removeMust(t, err)
			removeMust(t, json.Unmarshal(raw, &m))
			m.Ports.ServerHealth, m.Ports.WorkerHealth = health("server"), health("worker")
			removeJSON(t, root, "manifest.json", m)
			start, _ := removeChildIdentity(t, os.Getpid())
			for _, component := range []string{"server", "worker", "postgres", "postmaster"} {
				removeProcess(t, root, component, os.Getpid(), start)
			}
			host := removeChild(t)
			record := statusLease(t, host)
			if tc.name != "unconfigured" {
				removeServiceRecord(t, root, "systemd-user")
				removeJSON(t, root, lease, record)
			}
			if predecessor {
				d, err := cell.ServiceDescriptor()
				removeMust(t, err)
				removeDescribe(t, d, localcell.ServicePayload{Host: filepath.Join(root, "witself-service-host"),
					Generation: removeID + "-1", Args: []string{}})
				prepareStatusPredecessor(t, root)
			}
			// A staged change replaces one record by rename, as the host does.
			stages, changed := t.TempDir(), map[string]removeEntry{}
			stage := func(name string, value any) {
				removeJSON(t, stages, "next", value)
				next := filepath.Join(stages, "next")
				changed[filepath.Join(root, name)] = removeEntry{mode: 0600, data: string(fixtureBytes(t, next))}
				setDuring(func() error { return os.Rename(next, filepath.Join(root, name)) })
			}
			want := StatusResult{InstallationID: removeID, AccountID: "account", State: tc.state, Ready: tc.ready, Endpoint: "http://127.0.0.1:16002"}
			probes := int32(2)
			switch tc.name {
			case "live_faulted":
				d, err := cell.ServiceDescriptor()
				removeMust(t, err)
				d.Faulted = true
				removeJSON(t, root, removeDescriptor, d)
			case "no_descriptor":
				removeMust(t, os.Remove(filepath.Join(root, removeDescriptor)))
			case "live_busy", "no_lease_busy":
				removeHeld(t, root, ".owner.lock")
				removeWrite(t, root, ".service-host.lock", nil)
				removeHeld(t, root, ".service-host.lock")
				if tc.name == "no_lease_busy" {
					removeMust(t, os.Remove(filepath.Join(root, lease)))
				}
			case "dead", "died_during":
				child := exec.Command("/bin/sleep", "120")
				child.Env = []string{}
				removeMust(t, child.Start())
				end := sync.OnceFunc(func() {
					if err := child.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
						t.Error("could not stop the fixture host")
					}
					var exit *exec.ExitError
					if err := child.Wait(); err != nil && !errors.As(err, &exit) {
						t.Error("could not wait for the fixture host")
					}
				})
				t.Cleanup(end)
				removeJSON(t, root, lease, statusLease(t, child.Process.Pid))
				if tc.name == "dead" {
					end()
				} else {
					setDuring(func() error { end(); return nil })
				}
			case "reused_pid":
				record["start_identity"] = record["start_identity"].(string) + "0"
				removeJSON(t, root, lease, record)
			case "old_boot":
				record["boot_id"] = "linux:earlier"
				removeJSON(t, root, lease, record)
			case "wrong_owner":
				record["owner"] = strconv.Itoa(os.Geteuid() + 1)
				removeJSON(t, root, lease, record)
			case "wrong_installation":
				record["installation_id"] = "lc_bbcdefghijklmnop"
				removeJSON(t, root, lease, record)
			case "no_lease":
				removeMust(t, os.Remove(filepath.Join(root, lease)))
			case "bad_lease":
				removeWrite(t, root, lease, []byte("{"))
			case "extra_lease_field":
				record["generation"] = "fixture"
				removeJSON(t, root, lease, record)
			case "open_lease":
				removeMust(t, os.Chmod(filepath.Join(root, lease), 0644))
			case "bad_descriptor":
				removeWrite(t, root, removeDescriptor, []byte("{"))
			case "foreign_descriptor", "configured_during":
				d, err := cell.ServiceDescriptor()
				removeMust(t, err)
				if tc.name == "foreign_descriptor" {
					d.InstallationID = "lc_bbcdefghijklmnop"
					removeJSON(t, root, removeDescriptor, d)
				} else {
					removeMust(t, os.Remove(filepath.Join(root, removeDescriptor)))
					stage(removeDescriptor, d)
				}
			case "open_descriptor":
				removeMust(t, os.Chmod(filepath.Join(root, removeDescriptor), 0644))
			case "open_directory":
				// A directory that fails the checks cannot prove absence.
				removeMust(t, os.Remove(filepath.Join(root, removeDescriptor)))
				removeMust(t, os.Chmod(filepath.Join(root, "service"), 0755))
			case "replaced":
				stage(lease, statusLease(t, os.Getpid()))
			case "unready_server", "unready_worker":
				probes = 1
			case "missing_manifest":
				verified := cell.ObserveServiceHost(ctx)
				if verified == (localcell.ServiceHostObservation{}) {
					t.Fatal("a live host was not verified")
				}
				removeMust(t, os.Remove(filepath.Join(root, "manifest.json")))
				if cell.ObserveServiceHost(ctx) != (localcell.ServiceHostObservation{}) {
					t.Fatal("a descriptor without a manifest must be not verified")
				}
				want.AccountID, want.Endpoint, probes = "", "", 0
			case "unfinished":
				removeOpenOperation(t, root, "install")
			case "bad_manifest":
				removeWrite(t, root, "manifest.json", []byte("{"))
			case "wrong_id":
				removeManifest(t, root, "lc_bbcdefghijklmnop")
			case "cancelled":
				cancel()
			case "cancelled_during":
				setDuring(func() error { cancel(); return nil })
			}
			tree := removeSnapshot(t, parent)
			maps.Copy(tree, changed)
			got, err := Status(ctx, root)
			if !maps.Equal(tree, removeSnapshot(t, parent)) {
				t.Fatal("status changed the root")
			}
			if tc.reason != "" {
				if err != tc.reason || got != (StatusResult{}) {
					t.Fatalf("expected refusal %s, got %v", tc.reason, err)
				}
				return
			}
			if answered.Load() != probes {
				t.Fatalf("expected %d ready answers from the children, got %d", probes, answered.Load())
			}
			if err != nil || got != want {
				t.Fatalf("expected %s ready=%t, got %s ready=%t error=%v", want.State, want.Ready, got.State, got.Ready, err)
			}
			if len(changed) != 0 {
				// The new record is good: without another change it is ready.
				during.Store(nil)
				want.Ready = true
				if got, err := Status(ctx, root); err != nil || got != want {
					t.Fatalf("the staged record alone gave %s ready=%t error=%v", got.State, got.Ready, err)
				}
			}
		})
	}
}

func prepareStatusPredecessor(t *testing.T, root string) {
	t.Helper()
	prior, activateNext := removeStageWithSuccessor(t, root, nil)
	journal, err := trust.InspectHandoff(t.Context(), root)
	removeMust(t, err)
	raw, ok := servicebinding.Encode(servicebinding.Record{Generation: prior.Generation,
		ActivationRevision: journal.Generations[prior.Generation].Revision, Revision: 1})
	if !ok {
		t.Fatal("could not encode predecessor binding")
	}
	removeBinding(t, root, raw)
	activateNext()
}

// A removal deletes pg/PG_VERSION before any other data. A stopped or
// interrupted cell without that file is unfinished, whatever its service record says.
func TestStatusMark(t *testing.T) {
	for _, tc := range []struct{ name, state string }{
		{"whole", "stopped"}, {"marked", "unfinished"}, {"faulted", "unfinished"},
		{"running", "running"}, {"partial", "partial"}, {"busy", "busy"},
		{"interrupted", "interrupted"}, {"interrupted_marked", "unfinished"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			removeMust(t, os.Mkdir(filepath.Join(r.Root, "pg"), 0700))
			switch tc.name {
			case "whole":
				removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
			case "faulted":
				removeServiceRecord(t, r.Root, "systemd-user")
				var d localcell.ServiceDescriptor
				removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(r.Root, removeDescriptor)), &d))
				d.Faulted, d.RepairRevision = true, 4
				removeJSON(t, r.Root, removeDescriptor, d)
			case "running":
				start, _ := removeChildIdentity(t, os.Getpid())
				for _, component := range []string{"server", "worker", "postgres", "postmaster"} {
					removeProcess(t, r.Root, component, os.Getpid(), start)
				}
			case "partial":
				removeProcess(t, r.Root, "server", os.Getpid(), "wrong")
			case "interrupted":
				removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
				fallthrough
			case "interrupted_marked":
				removeOpenOperation(t, r.Root, "start")
			case "busy":
				removeHeld(t, r.Root, ".owner.lock")
			}
			if s, err := Status(t.Context(), r.Root); err != nil || s.State != tc.state {
				t.Fatalf("state = %q, want %q, error %v", s.State, tc.state, err)
			}
		})
	}
	// The command cannot meet another error than absence, because it has already
	// read the folder. So this asks the look itself, below a file in place of R.
	file := filepath.Join(t.TempDir(), "file")
	removeMust(t, os.WriteFile(file, nil, 0600))
	if got := statusMark(file, "stopped"); got != "stopped" {
		t.Fatalf("a look that fails gives %q", got)
	}
}

// A fault comes after busy and unfinished and before every other state.
func TestStatusFaulted(t *testing.T) {
	const revision = 4
	for _, tc := range []struct {
		name, state string
		marked      bool
		failures    int
		recorded    uint64
	}{
		{"mark", "faulted", true, 0, 0},
		{"failures", "faulted", false, 5, revision},
		{"open_start", "faulted", true, 0, 0},
		{"open_start_failures", "faulted", false, 5, revision},
		{"live", "faulted", true, 0, 0},
		{"four_failures", "stopped", false, 4, revision},
		{"earlier_failures", "stopped", false, 5, revision - 1},
		{"earlier_failures_start", "interrupted", false, 5, revision - 1},
		{"six_failures", "stopped", false, 6, revision},
		{"busy", "busy", true, 0, 0},
		{"no_data", "unfinished", true, 0, 0},
		{"open_install", "unfinished", true, 0, 0},
		{"open_update", "unfinished", true, 0, 0},
		{"retained", "unfinished", true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _ := removeFixture(t)
			removeServiceRecord(t, r.Root, "systemd-user")
			var d localcell.ServiceDescriptor
			path := filepath.Join(r.Root, removeDescriptor)
			removeMust(t, json.Unmarshal(fixtureBytes(t, path), &d))
			d.Faulted, d.RepairRevision = tc.marked, revision
			removeJSON(t, r.Root, removeDescriptor, d)
			if tc.failures != 0 {
				at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
				removeJSON(t, r.Root, "service/supervisor.json", map[string]any{
					"version": 1, "repair_revision": tc.recorded, "attempts": tc.failures, "next_start": at, "failures": slices.Repeat([]time.Time{at}, tc.failures),
				})
			}
			if tc.name != "no_data" {
				removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
			}
			switch tc.name {
			case "open_start", "open_start_failures", "earlier_failures_start":
				removeOpenOperation(t, r.Root, "start")
			case "open_install":
				removeOpenOperation(t, r.Root, "install")
			case "open_update":
				removeOpenOperation(t, r.Root, "update")
			case "busy":
				removeHeld(t, r.Root, ".owner.lock")
			case "live":
				start, _ := removeChildIdentity(t, os.Getpid())
				for _, component := range []string{"server", "worker", "postgres", "postmaster"} {
					removeProcess(t, r.Root, component, os.Getpid(), start)
				}
			case "retained":
				var m localcell.Manifest
				removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(r.Root, "manifest.json")), &m))
				m.RemovalRetained = true
				removeJSON(t, r.Root, "manifest.json", m)
			}
			parent := filepath.Dir(r.Root)
			before := removeSnapshot(t, parent)
			got, err := Status(t.Context(), r.Root)
			if !maps.Equal(before, removeSnapshot(t, parent)) {
				t.Fatal("status changed the root")
			}
			want := StatusResult{InstallationID: removeID, AccountID: "account", State: tc.state, Endpoint: "http://127.0.0.1:16002"}
			if err != nil || got != want {
				t.Fatalf("state = %s ready=%t error=%v, want %s", got.State, got.Ready, err, tc.state)
			}
		})
	}
}
