package install

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

// The control socket must fit in 107 bytes below the root. A long TMPDIR (a
// gate's private one, for example) or a long test name leaves no room below
// the limit, so a root that gets a socket starts from this short parent.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "lcs-")
	removeMust(t, err)
	t.Cleanup(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Error("could not remove the short temporary folder")
		}
	})
	return dir
}

// A finished installation has its database directory.
func serviceFixture(t *testing.T) (RemoveRequest, *removeManager) {
	t.Helper()
	shortRootParent(t)
	r, manager := removeFixture(t)
	removeMust(t, os.Mkdir(filepath.Join(r.Root, "pg"), 0700))
	return r, manager
}

func serviceTree(t *testing.T, root string) map[string]removeEntry {
	t.Helper()
	tree := map[string]removeEntry{}
	removeMust(t, filepath.WalkDir(root, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		i, err := e.Info()
		if err != nil {
			return err
		}
		v := removeEntry{mode: i.Mode()}
		if i.Mode().IsRegular() {
			if e.Name() == "control.secret" {
				v.data = fmt.Sprint(i.Sys().(*syscall.Stat_t).Ino, i.ModTime(), i.Size())
			} else {
				v.data = string(fixtureBytes(t, path))
			}
		}
		tree[path] = v
		return nil
	}))
	return tree
}

func serviceDescriptor(t *testing.T, root string) localcell.ServiceDescriptor {
	t.Helper()
	cell, err := localcell.New(localcell.Config{Root: root})
	removeMust(t, err)
	d, err := cell.ServiceDescriptor()
	removeMust(t, err)
	return d
}

func serviceGuard(t *testing.T, root, name string, busy bool) {
	t.Helper()
	guard, err := lockfile.AcquireExisting(t.Context(), root, name)
	if guard != nil {
		removeMust(t, guard.Close())
	}
	if busy && !errors.Is(err, lockfile.ErrBusy) || !busy && err != nil {
		t.Fatalf("guard %s contention differs, want busy=%t", name, busy)
	}
}

func serviceGuards(t *testing.T, root string, host, handoff bool) {
	t.Helper()
	serviceGuard(t, root, ".service-host.lock", host)
	serviceGuard(t, filepath.Join(root, "payload"), ".handoff.lock", handoff)
}

func serviceChangeMember(t *testing.T, host string) {
	t.Helper()
	i, err := os.Stat(host)
	removeMust(t, err)
	removeMust(t, os.Chmod(host, 0700))
	removeMust(t, os.WriteFile(host, []byte("changed"), 0700))
	removeMust(t, os.Chmod(host, i.Mode()))
}

func TestServiceAdmission(t *testing.T) {
	for _, tc := range []struct {
		name string
		want ServiceReason
	}{
		{"socket-107", ServiceNotInstalled}, {"socket-108", ServiceRequestInvalid},
		{"leaf", ServiceRequestInvalid}, {"long", ServiceRequestInvalid}, {"missing", ServiceNotInstalled},
		{"mismatch", ServiceUnreadable}, {"install", ServiceUnfinished}, {"update", ServiceUnfinished},
		{"incomplete", ServiceUnfinished}, {"retained", ServiceUnfinished}, {"busy", ServiceBusy},
		{"late-install", ServiceUnfinished}, {"late-update", ServiceUnfinished}, {"late-id", ServiceConflict},
		{"late-busy", ServiceBusy}, {"late-incomplete", ServiceUnfinished}, {"late-retained", ServiceUnfinished},
		{"no-data", ServiceUnfinished}, {"cancel-start", ServiceCancelled}, {"cancel-status", ServiceCancelled},
	} {
		check := func(t *testing.T, register bool) {
			r, _ := serviceFixture(t)
			root := r.Root
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			c := serviceDefaults()
			var pauses int
			c.pause = func(wait context.Context, d time.Duration) {
				if wait != ctx || d != launchWaitTick || pauses >= 20 {
					t.Fatal("unexpected admission wait")
				}
				pauses++
			}
			c.prepare = func(context.Context, string, string) error {
				t.Fatal("preparation entered before finished inspection")
				return nil
			}
			changeManifest := func(state string) {
				var m localcell.Manifest
				removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(root, "manifest.json")), &m))
				m.RemovalRetained = state == "retained"
				m.Installed = m.RemovalRetained
				removeJSON(t, root, "manifest.json", m)
			}
			switch tc.name {
			case "socket-107", "socket-108":
				// A missing root reaches Status only when the socket fits.
				size := 107
				if tc.name == "socket-108" {
					size++
				}
				// A long TMPDIR leaves no room below the limit: use a short parent.
				if len(filepath.Join(root, "service", "control.sock")) >= size {
					short, err := os.MkdirTemp("/tmp", "lc-socket-")
					removeMust(t, err)
					t.Cleanup(func() { _ = os.RemoveAll(short) })
					root = filepath.Join(short, "r")
				}
				root += strings.Repeat("z", size-len(filepath.Join(root, "service", "control.sock")))
				if len(filepath.Join(root, "service", "control.sock")) != size {
					t.Fatal("socket path has the wrong length")
				}
			case "leaf":
				root += "link"
				removeMust(t, os.Symlink(r.Root, root))
			case "long":
				root += strings.Repeat("z", 108)
			case "missing":
				root += "missing"
			case "mismatch":
				removeManifest(t, root, "lc_bbcdefghijklmnop")
			case "install", "update":
				removeOpenOperation(t, root, tc.name)
			case "incomplete", "retained":
				changeManifest(tc.name)
			case "no-data":
				removeMust(t, os.Remove(filepath.Join(root, "pg")))
			case "busy":
				removeHeld(t, root, ".owner.lock")
			case "cancel-start":
				cancel()
			}
			before := serviceTree(t, r.Root)
			c.status = func(ctx context.Context, path string) (StatusResult, error) {
				result, err := Status(ctx, path)
				switch tc.name {
				case "late-install", "late-update":
					removeOpenOperation(t, path, strings.TrimPrefix(tc.name, "late-"))
				case "late-busy":
					removeHeld(t, path, ".owner.lock")
				case "late-incomplete", "late-retained":
					changeManifest(strings.TrimPrefix(tc.name, "late-"))
				case "late-id":
					removeManifest(t, path, "lc_bbcdefghijklmnop")
				case "cancel-status":
					cancel()
				}
				if strings.HasPrefix(tc.name, "late-") {
					before = serviceTree(t, r.Root)
				}
				return result, err
			}
			got, err := c.run(ctx, root, register)
			wantPauses := 0
			if tc.name == "busy" || tc.name == "late-busy" {
				wantPauses = 20
			}
			if pauses != wantPauses {
				t.Fatalf("admission pauses=%d want %d", pauses, wantPauses)
			}
			if err != tc.want || got.MayHaveChanged || !maps.Equal(before, serviceTree(t, r.Root)) {
				t.Fatalf("want %s without changes, got %v, MayHaveChanged=%t", tc.want, err, got.MayHaveChanged)
			}
		}
		t.Run(tc.name+"/start", func(t *testing.T) { check(t, false) })
		t.Run(tc.name+"/register", func(t *testing.T) { check(t, true) })
	}
	r, _ := serviceFixture(t)
	root := r.Root
	payload := removeStage(t, root)
	ctx := t.Context()
	base := serviceDefaults()
	removeMust(t, base.prepare(ctx, root, r.InstallationID))
	original := serviceDescriptor(t, root)
	if original.Payload.Host != payload.Host || original.Payload.Args == nil || original.Revision != 1 {
		t.Fatal("initial preparation")
	}
	for _, tc := range []struct {
		name    string
		want    ServiceReason
		changed bool
	}{
		{"adapter", ServiceConflict, false}, {"args", ServiceConflict, false}, {"null", ServiceConflict, false},
		{"generation", ServiceConflict, false}, {"maintenance", ServiceStateRefused, true},
		{"maintenance-fence", ServiceStateRefused, true}, {"fault", ServiceStateRefused, true},
		{"host", ServiceBusy, false}, {"handoff", ServiceBusy, false},
		{"cancel-prepare", ServiceCancelled, true}, {"late-open", ServiceUnfinished, true},
		{"transition", ServiceExecFailed, true}, {"interrupted", ServiceExecFailed, true},
		{"changed", ServiceConflict, true}, {"after-prepare", ServiceConflict, true},
		{"switched", ServiceConflict, true}, {"trust-fence", ServiceConflict, true},
		{"entry", ServiceConflict, false}, {"other-generation", ServiceConflict, true},
		{"late-activation", ServiceConflict, true}, {"late-host", ServiceBusy, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			c := base
			c.manager = func() localcell.ServiceAdapter { t.Fatal("foreground queried manager"); return nil }
			d := original
			switch tc.name {
			case "adapter":
				d.Adapter = "foreground"
			case "args":
				d.Payload.Args = []string{"extra"}
			case "null":
				d.Payload.Args = nil
			case "generation":
				d.Payload.Generation = "wrong"
			case "entry":
				d.Payload = removeEntryPayload(root)
			case "other-generation":
				d.Payload = removeOtherPayload(root)
			case "maintenance-fence":
				removeJSON(t, root, "journal/maintenance.json", map[string]any{"generation": 1, "operation_id": "update-1", "since": "2026-01-01T00:00:00Z"})
			case "maintenance":
				d.DesiredState = "maintenance"
			case "fault":
				d.Faulted = true
			case "host":
				removeHeld(t, root, ".service-host.lock")
			case "handoff":
				removeHeld(t, filepath.Join(root, "payload"), ".handoff.lock")
			case "transition":
				removeJSON(t, root, "service/transition.json", d)
			case "interrupted":
				removeOpenOperation(t, root, "start")
			case "changed":
				serviceChangeMember(t, payload.Host)
			}
			removeJSON(t, root, removeDescriptor, d)
			defer func() {
				for _, name := range []string{"service/transition.json", "journal/operations.jsonl", "journal/maintenance.json"} {
					_ = os.Remove(filepath.Join(root, name))
				}
				if tc.name == "changed" || tc.name == "after-prepare" {
					info, err := os.Stat(payload.Host)
					removeMust(t, err)
					removeMust(t, os.Chmod(payload.Host, 0700))
					removeMust(t, os.WriteFile(payload.Host, []byte("fixture"), 0700))
					removeMust(t, os.Chmod(payload.Host, info.Mode()))
				}
			}()
			alias := filepath.Join(t.TempDir(), "alias")
			removeMust(t, os.Symlink(filepath.Dir(root), alias))
			before := serviceTree(t, root)
			prepared, executed := false, false
			c.prepare = func(ctx context.Context, path, installationID string) error {
				if path != root || !maps.Equal(before, serviceTree(t, root)) {
					t.Fatal("intent changed before Prepare or physical path lost")
				}
				err := base.prepare(ctx, path, installationID)
				if err == nil {
					prepared = true
					switch tc.name {
					case "cancel-prepare":
						cancel()
					case "late-open":
						removeOpenOperation(t, root, "install")
					case "after-prepare":
						serviceChangeMember(t, payload.Host)
					case "switched", "trust-fence":
						fresh := serviceDescriptor(t, root)
						if fresh.DesiredState != "stopped" || fresh.Revision != 1 {
							t.Fatal("unexpected prepared descriptor")
						}
						if tc.name == "trust-fence" {
							// The question for the activated generation meets
							// this first. Open looks at the lock too, so a start
							// that did not ask would give the same answer.
							const fence = "trust/.trust-state.lock"
							removeMust(t, os.Remove(filepath.Join(root, fence)))
							t.Cleanup(func() { removeWrite(t, root, fence, nil) })
							break
						}
						// The descriptor agrees with itself, but not with the
						// activated generation.
						fresh.Payload = removeOtherPayload(root)
						removeJSON(t, root, removeDescriptor, fresh)
					case "late-activation":
						const name = "payload/handoff.json"
						journal := fixtureBytes(t, filepath.Join(root, name))
						t.Cleanup(func() { removeWrite(t, root, name, journal) })
						repairEntryActivating(t, root)
					case "late-host":
						removeHeld(t, root, ".service-host.lock")
					}
					before = serviceTree(t, root)
				}
				return err
			}
			c.exec = func(string, []string, []string) error {
				if !prepared || tc.want != ServiceExecFailed {
					t.Fatal("unverified launch")
				}
				executed = true
				fresh := serviceDescriptor(t, root)
				revision := uint64(2)
				if tc.name == "transition" {
					revision++
				}
				if fresh.Revision != revision || fresh.DesiredState != "running" {
					t.Fatal("running revision after recovery")
				}
				return unix.ENOEXEC
			}
			got, err := c.run(ctx, filepath.Join(alias, "cell"), false)
			if err != tc.want || got.InstallationID != removeID || executed != (tc.want == ServiceExecFailed) {
				t.Fatalf("admission outcome %v, prepared=%v executed=%v", err, prepared, executed)
			}
			if got.MayHaveChanged != tc.changed {
				t.Fatalf("MayHaveChanged=%t, want %t", got.MayHaveChanged, tc.changed)
			}
			if !executed && !maps.Equal(before, serviceTree(t, root)) {
				t.Fatal("refusal changed tree")
			}
		})
		serviceGuards(t, root, false, false)
	}
	for err, want := range map[error]ServiceReason{
		localcell.ErrLocked: ServiceBusy, lockfile.ErrBusy: ServiceBusy, trust.ReasonInstallationBusy: ServiceBusy,
		lockfile.ErrUnsafe: ServiceConflict, lockfile.ErrAbsent: ServiceConflict,
		localcell.ErrServiceOwnershipConflict:  ServiceConflict,
		localcell.ErrServiceManagerUnavailable: ServiceManagerUnavailable,
		localcell.ErrServiceDesiredState:       ServiceStateRefused,
		localcell.ErrServiceRegistrationFailed: ServiceRegistrationFailed,
		StatusNotInstalled:                     ServiceNotInstalled, errors.New("opaque"): ServiceFailed,
	} {
		if got := serviceFailure(fmt.Errorf("wrapped: %w", err)); got != want {
			t.Fatalf("wrapped %v gave %s, want %s", err, got, want)
		}
	}
}

// The health check compares the host's generation with the one its caller
// expects, not with the descriptor's. A host of another generation is not taken
// for the expected one, whatever the descriptor names.
func TestServiceObserveGeneration(t *testing.T) {
	r, _ := serviceFixture(t)
	payload := removeStage(t, r.Root)
	ctx := t.Context()
	removeMust(t, serviceDefaults().prepare(ctx, r.Root, r.InstallationID))
	cell, err := localcell.New(localcell.Config{Root: r.Root})
	removeMust(t, err)
	removeMust(t, cell.SetServiceDesiredState(ctx, "running"))
	d := serviceDescriptor(t, r.Root)
	const other = "stable-7-0123456789abcdef"
	if d.Payload.Generation != payload.Generation || payload.Generation == other {
		t.Fatal("the fixture cannot tell the two generations apart")
	}
	for _, row := range []struct{ name, expected, reported, endpoint string }{
		{"admitted", other, other, "ready"},
		{"descriptor", d.Payload.Generation, other, ""},
		{"descriptor_reported", other, d.Payload.Generation, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := serviceDefaults()
			c.mainPID = func(context.Context, string) int { return 42 }
			c.peer = c.mainPID
			c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
				return localcell.ServiceStatus{Healthy: true, State: "running", DesiredState: "running", Generation: row.reported}, nil
			}
			c.status = func(context.Context, string) (StatusResult, error) {
				return StatusResult{InstallationID: d.InstallationID, State: "running", Ready: true, Endpoint: "ready"}, nil
			}
			s := serviceLaunch{serviceCalls: c, root: r.Root, cell: cell, applied: true, result: ServiceResult{InstallationID: r.InstallationID}}
			s.adapter = testServiceManager{inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
				return localcell.ServiceObservation{Available: true, Registered: true, Owned: true}, nil
			}}
			if retry, err := s.observe(ctx, d, row.expected); retry || err != nil || s.result.Endpoint != row.endpoint {
				t.Fatalf("the health check gave %t, %v and the endpoint %q, want the endpoint %q", retry, err, s.result.Endpoint, row.endpoint)
			}
		})
	}
}

// Nothing in a start reads the service record binding.json, whatever it says or
// is. The record of another generation does not hold a start up.
func TestServiceStartBinding(t *testing.T) {
	r, _ := serviceFixture(t)
	payload := removeStage(t, r.Root)
	record := func(generation string) []byte {
		raw, ok := servicebinding.Encode(servicebinding.Record{Generation: generation, ActivationRevision: 1, Revision: 1})
		if !ok {
			t.Fatal("fixture record refused")
		}
		return raw
	}
	binding := filepath.Join(r.Root, "service", servicebinding.FileName)
	for _, row := range []struct {
		name string
		put  func(*testing.T)
	}{
		{"absent", func(*testing.T) {}},
		{"activated", func(t *testing.T) {
			removeWrite(t, r.Root, "service/"+servicebinding.FileName, record(payload.Generation))
		}},
		{"other", func(t *testing.T) {
			removeWrite(t, r.Root, "service/"+servicebinding.FileName, record(removeOtherGeneration))
		}},
		{"damaged", func(t *testing.T) { removeWrite(t, r.Root, "service/"+servicebinding.FileName, []byte("{")) }},
		{"link", func(t *testing.T) { removeMust(t, os.Symlink("missing", binding)) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := os.Remove(binding); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			row.put(t)
			look := func() removeEntry {
				info, err := os.Lstat(binding)
				if errors.Is(err, fs.ErrNotExist) {
					return removeEntry{}
				}
				removeMust(t, err)
				if info.Mode()&os.ModeSymlink != 0 {
					target, err := os.Readlink(binding)
					removeMust(t, err)
					return removeEntry{mode: info.Mode(), data: target}
				}
				return removeEntry{mode: info.Mode(), data: string(fixtureBytes(t, binding))}
			}
			before := look()
			c := serviceDefaults()
			var started []string
			c.exec = func(host string, _, _ []string) error {
				started = append(started, host)
				return unix.ENOEXEC
			}
			if _, err := c.run(t.Context(), r.Root, false); err != ServiceExecFailed || !slices.Equal(started, []string{payload.Host}) {
				t.Fatalf("the start gave %v and ran %q, want one run of the activated generation's host", err, started)
			}
			if before != look() {
				t.Fatal("the start changed what stands at the record's name")
			}
		})
	}
}
