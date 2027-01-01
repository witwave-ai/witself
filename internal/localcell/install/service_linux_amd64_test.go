package install

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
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

// A finished installation has its database directory, and in it the version
// file that a removal deletes before any other data.
func serviceFixture(t *testing.T) (RemoveRequest, *removeManager) {
	t.Helper()
	shortRootParent(t)
	r, manager := removeFixture(t)
	removeWrite(t, r.Root, "pg/PG_VERSION", []byte("16\n"))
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
		if i.Mode()&os.ModeSymlink != 0 {
			v.data, err = os.Readlink(path)
			if err != nil {
				return err
			}
		} else if i.Mode().IsRegular() {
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

func serviceActiveRecord(t *testing.T, root string) servicebinding.Record {
	t.Helper()
	var journal struct {
		Generations map[string]struct {
			State    string `json:"state"`
			Revision uint64 `json:"activation_revision"`
		} `json:"generations"`
	}
	removeMust(t, json.Unmarshal(fixtureBytes(t, filepath.Join(root, "payload/handoff.json")), &journal))
	for name, row := range journal.Generations {
		if row.State == "activated" {
			return servicebinding.Record{Generation: name, ActivationRevision: row.Revision, Revision: 1}
		}
	}
	t.Fatal("fixture has no activated generation")
	return servicebinding.Record{}
}

func serviceWriteBinding(t *testing.T, root string, record servicebinding.Record) {
	t.Helper()
	raw, ok := servicebinding.Encode(record)
	if !ok {
		t.Fatal("fixture binding did not encode")
	}
	removeBinding(t, root, raw)
}

func serviceUseGenerationMember(t *testing.T, root string) {
	t.Helper()
	d := serviceDescriptor(t, root)
	name := serviceActiveRecord(t, root).Generation
	d.Payload.Host, d.Payload.Generation = fixtureServiceMember(root, name), name
	removeJSON(t, root, removeDescriptor, d)
}

func fixtureServiceMember(root, generation string) string {
	return filepath.Join(root, "payload", generation, "service_host", "service_host", "witself-service-host")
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
		{"no-data", ServiceUnfinished}, {"no-mark", ServiceUnfinished}, {"no-mark-interrupted", ServiceUnfinished},
		{"cancel-start", ServiceCancelled}, {"cancel-status", ServiceCancelled},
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
				removeMust(t, os.RemoveAll(filepath.Join(root, "pg")))
			case "no-mark", "no-mark-interrupted":
				removeMust(t, os.Remove(filepath.Join(root, "pg", "PG_VERSION")))
				if tc.name == "no-mark-interrupted" {
					removeOpenOperation(t, root, "start")
				}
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
	if original.Payload.Host != filepath.Join(root, repairEntryName) || original.Payload.Args == nil || original.Revision != 1 {
		t.Fatal("initial preparation")
	}
	for _, tc := range []struct {
		name    string
		want    ServiceReason
		changed bool
	}{
		{"adapter", ServiceConflict, false}, {"args", ServiceConflict, false}, {"null", ServiceConflict, false},
		{"generation", ServiceConflict, true}, {"maintenance", ServiceStateRefused, true},
		{"maintenance-fence", ServiceStateRefused, true}, {"fault", ServiceStateRefused, true},
		{"host", ServiceBusy, false}, {"handoff", ServiceBusy, false},
		{"cancel-prepare", ServiceCancelled, true}, {"late-open", ServiceUnfinished, true},
		{"transition", ServiceExecFailed, true}, {"interrupted", ServiceExecFailed, true},
		{"changed", ServiceConflict, true}, {"after-prepare", ServiceConflict, true},
		{"switched", ServiceConflict, true}, {"trust-fence", ServiceConflict, true},
		{"entry", ServiceExecFailed, true}, {"other-generation", ServiceConflict, false},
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
				if tc.name == "switched" {
					serviceWriteBinding(t, root, serviceActiveRecord(t, root))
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
						record := serviceActiveRecord(t, root)
						record.Generation = removeOtherGeneration
						serviceWriteBinding(t, root, record)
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
			if tc.name == "other-generation" && got.DescriptorKind != ServiceDescriptorUnknown {
				t.Fatal("refused generation-member descriptor did not get the unknown kind")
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

// The health check binds the reported generation to the activated pair and
// the launch's saved pair. The descriptor still has its stable placeholder.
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
	if d.Payload.Generation != r.InstallationID+"-1" || payload.Generation == other ||
		d.Payload.Generation == payload.Generation || d.Payload.Generation == other {
		t.Fatal("the fixture cannot tell the two generations apart")
	}
	active := serviceActiveRecord(t, r.Root)
	for _, row := range []struct {
		name, expected, reported, endpoint string
		want                               error
	}{
		{"admitted", payload.Generation, payload.Generation, "ready", nil},
		{"descriptor", d.Payload.Generation, payload.Generation, "", ServiceRegisteredUnhealthy},
		{"descriptor_reported", payload.Generation, d.Payload.Generation, "", nil},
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
			want := localcell.ServiceBindingPair{Generation: row.expected, ActivationRevision: active.ActivationRevision}
			if retry, err := s.observe(ctx, d, &want); retry || err != row.want || s.result.Endpoint != row.endpoint {
				t.Fatalf("the health check gave %t, %v and the endpoint %q, want the endpoint %q", retry, err, s.result.Endpoint, row.endpoint)
			}
		})
	}
}

func TestServiceStartBinding(t *testing.T) {
	for _, launch := range []string{"start", "register", "owned"} {
		for _, name := range []string{"right", "predecessor", "pred_rev", "absent", "revision", "generation", "damaged", "empty", "oversized", "link", "dir", "mode"} {
			t.Run(launch+"/"+name, func(t *testing.T) { testServiceStartBinding(t, launch, name) })
		}
	}
	t.Run("owned_record/right", func(t *testing.T) { testServiceStartBinding(t, "owned_record", "right") })
}

func changeServiceBinding(t *testing.T, root, name string) {
	t.Helper()
	path := filepath.Join(root, "service", servicebinding.FileName)
	switch name {
	case "absent":
		removeMust(t, os.Remove(path))
	case "revision", "generation":
		record := serviceActiveRecord(t, root)
		if name == "revision" {
			record.ActivationRevision++
		} else {
			record.Generation = removeOtherGeneration
		}
		serviceWriteBinding(t, root, record)
	case "damaged":
		removeMust(t, os.WriteFile(path, []byte("{"), 0600))
	case "empty":
		removeMust(t, os.WriteFile(path, nil, 0600))
	case "oversized":
		removeMust(t, os.WriteFile(path, make([]byte, servicebinding.MaxBytes+1), 0600))
	case "link":
		removeMust(t, os.Remove(path))
		removeMust(t, os.Symlink("missing", path))
	case "dir":
		removeMust(t, os.Remove(path))
		removeMust(t, os.Mkdir(path, 0700))
	case "mode":
		removeMust(t, os.Chmod(path, 0644))
	}
}

func testServiceStartBinding(t *testing.T, launch, name string) {
	t.Helper()
	r, _ := serviceFixture(t)
	payload, activateNext := removeStageWithSuccessor(t, r.Root, nil)
	removeLogin(t, r.Root)
	c := serviceDefaults()
	removeMust(t, c.prepare(t.Context(), r.Root, r.InstallationID))
	accepted := name == "right" || name == "predecessor"
	switch name {
	case "predecessor", "pred_rev":
		previous := serviceActiveRecord(t, r.Root)
		payload = activateNext()
		if name == "pred_rev" {
			previous.ActivationRevision++
			serviceWriteBinding(t, r.Root, previous)
		}
	default:
		changeServiceBinding(t, r.Root, name)
	}
	owned := launch == "owned" || launch == "owned_record"
	regPath := filepath.Join(r.Root, registrationRecord)
	var recorded []byte
	switch launch {
	case "owned_record":
		paths := plannedPaths(testServiceManager{}, serviceDescriptor(t, r.Root))
		recorded = []byte("v1\x00" + paths.unit + "\x00" + paths.link)
		removeWrite(t, r.Root, registrationRecord, recorded)
	case "owned":
		repairEntryAbsent(t, r.Root, registrationRecord)
	}
	binding := filepath.Join(r.Root, repairBinding)
	var bindingInfo os.FileInfo
	var bindingBytes []byte
	if accepted {
		var err error
		bindingInfo, err = os.Lstat(binding)
		removeMust(t, err)
		bindingBytes = fixtureBytes(t, binding)
	}
	checkBinding := func() {
		t.Helper()
		info, err := os.Lstat(binding)
		if err != nil || !os.SameFile(bindingInfo, info) || !bytes.Equal(bindingBytes, fixtureBytes(t, binding)) {
			t.Fatal("launch replaced or rewrote the binding")
		}
	}
	before := serviceTree(t, r.Root)
	var execs, plans, applies int
	entry := filepath.Join(r.Root, repairEntryName)
	entryInfo, err := os.Lstat(entry)
	removeMust(t, err)
	entryText, err := os.Readlink(entry)
	removeMust(t, err)
	c.exec = func(host string, argv, _ []string) error {
		execs++
		if host != entry || len(argv) != 1 || argv[0] != entry || !accepted || launch != "start" {
			t.Fatal("unexpected execution before binding admission")
		}
		checkBinding()
		return unix.ENOEXEC
	}
	c.manager = func() localcell.ServiceAdapter {
		return testServiceManager{
			inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
				present := applies > 0 || owned
				return localcell.ServiceObservation{Available: true, Registered: present, Owned: present}, nil
			},
			plan: func(d localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
				plans++
				if !accepted || d.Payload.Host != entry || d.Payload.Generation != r.InstallationID+"-1" {
					t.Fatal("manager planned a unit without binding admission and the cut payload")
				}
				return localcell.ServicePlan{Spec: d, RequiredPrivilege: "user", Observation: localcell.ServiceObservation{Available: true, Registered: owned, Owned: owned}}, nil
			},
			apply: func(localcell.ServicePlan) error {
				applies++
				if !accepted || plans != 1 {
					t.Fatal("manager applied a unit without binding admission")
				}
				return nil
			},
		}
	}
	status := c.status
	c.status = func(ctx context.Context, root string) (StatusResult, error) {
		if applies != 0 {
			return StatusResult{InstallationID: r.InstallationID, State: "running", Ready: true, Endpoint: "ready"}, nil
		}
		return status(ctx, root)
	}
	c.mainPID = func(context.Context, string) int { return 42 }
	c.peer = c.mainPID
	c.control = func(*localcell.Cell, context.Context, string) (localcell.ServiceStatus, error) {
		return localcell.ServiceStatus{Healthy: true, State: "running", DesiredState: "running", Generation: payload.Generation}, nil
	}
	got, err := c.run(t.Context(), r.Root, launch != "start")
	if !got.MayHaveChanged || got.DescriptorKind != ServiceDescriptorCut {
		t.Fatal("launch lost the cut descriptor kind or preparation effects")
	}
	switch {
	case !accepted:
		if d := serviceDescriptor(t, r.Root); d.DesiredState != "stopped" || d.Revision != 1 {
			t.Fatal("refused binding changed the stopped descriptor revision")
		}
		if err != ServiceConflict || execs+plans+applies != 0 || !maps.Equal(before, serviceTree(t, r.Root)) {
			t.Fatalf("bad binding reached a launch effect, result %v", err)
		}
	case launch == "start":
		checkBinding()
		if err != ServiceExecFailed || execs != 1 {
			t.Fatal("right binding did not reach foreground execution")
		}
	default:
		if err != nil || plans != 1 || applies != 1 {
			t.Fatalf("right binding did not reach healthy registration: %v", err)
		}
		paths, err := readRegistration(r.Root, r.InstallationID)
		if err != nil || paths == (unitPaths{}) {
			t.Fatal("registration did not record the unit")
		}
		if recorded != nil && !bytes.Equal(recorded, fixtureBytes(t, regPath)) {
			t.Fatal("owned unit registration changed the existing record bytes")
		}
	}
	if accepted {
		checkBinding()
		info, err := os.Lstat(entry)
		removeMust(t, err)
		text, err := os.Readlink(entry)
		removeMust(t, err)
		if !os.SameFile(entryInfo, info) || text != entryText {
			t.Fatal("launch replaced the entry or changed its text")
		}
	}
	serviceGuards(t, r.Root, false, false)
}

func TestServiceStartFirstPreparation(t *testing.T) {
	r, _ := serviceFixture(t)
	removeStage(t, r.Root)
	c := serviceDefaults()
	called := 0
	entry := filepath.Join(r.Root, repairEntryName)
	c.exec = func(program string, argv, _ []string) error {
		called++
		if program != entry || len(argv) != 1 || argv[0] != entry {
			t.Fatal("first start did not execute the entry")
		}
		return unix.ENOEXEC
	}
	got, err := c.run(t.Context(), r.Root, false)
	if err != ServiceExecFailed || got.DescriptorKind != ServiceDescriptorNone || !got.MayHaveChanged || called != 1 {
		t.Fatal("first start lost its prepared state or descriptor kind")
	}
	d := serviceDescriptor(t, r.Root)
	want := serviceActiveRecord(t, r.Root)
	record, kind, err := readServiceBinding(r.Root)
	if err != nil || kind != bindingRecord || record != want ||
		d.Payload.Host != entry || d.Payload.Generation != r.InstallationID+"-1" || d.Revision != 2 || d.DesiredState != "running" {
		t.Fatal("first start did not enroll the observed pair and request running")
	}
	if _, err := os.Stat(filepath.Join(r.Root, "service", "control.secret")); err != nil {
		t.Fatal("first start did not publish a control secret")
	}
}

func TestMemberRefusal(t *testing.T) {
	for _, row := range []struct {
		name     string
		register bool
		want     ServiceReason
	}{
		{"stopped", false, ServiceConflict},
		{"host_held", false, ServiceConflict},
		{"faulted", false, ServiceConflict},
		{"maintenance", false, ServiceConflict},
		{"legacy_args", false, ServiceConflict},
		{"empty_gen", false, ServiceConflict},
		{"owner_held", false, ServiceBusy},
		{"register", true, ServiceConflict},
		{"registered", true, ServiceConflict},
		{"other_login", true, ServiceConflict},
	} {
		for _, binding := range []string{"right", "absent"} {
			t.Run(row.name+"/"+binding, func(t *testing.T) {
				r, _ := serviceFixture(t)
				removeStage(t, r.Root)
				removeLogin(t, r.Root)
				c := serviceDefaults()
				removeMust(t, c.prepare(t.Context(), r.Root, r.InstallationID))
				serviceUseGenerationMember(t, r.Root)
				changeServiceBinding(t, r.Root, binding)
				d := serviceDescriptor(t, r.Root)
				var registrationPaths []string
				switch row.name {
				case "host_held":
					removeHeld(t, r.Root, ".service-host.lock")
				case "faulted":
					d.Faulted = true
				case "maintenance":
					d.DesiredState = "maintenance"
				case "legacy_args":
					d.Payload.Args = []string{"legacy"}
				case "empty_gen":
					d.Payload.Generation = ""
				case "owner_held":
					removeHeld(t, r.Root, ".owner.lock")
				case "registered":
					d.DesiredState = "running"
					d.Revision = 2
					paths := plannedPaths(testServiceManager{}, d)
					removeWrite(t, r.Root, registrationRecord, []byte(paths.encode()))
					rendered, err := localcell.RenderSystemdUserUnit(d)
					removeMust(t, err)
					removeMust(t, os.MkdirAll(filepath.Dir(paths.link), 0700))
					fixtureWrite(t, paths.unit, rendered)
					removeMust(t, os.Symlink(paths.unit, paths.link))
					registrationPaths = []string{paths.unit, paths.link, filepath.Join(r.Root, removeDescriptor),
						filepath.Join(r.Root, registrationRecord), filepath.Join(r.Root, "manifest.json"),
						filepath.Join(r.Root, repairEntryName), filepath.Join(r.Root, repairBinding)}
					removeHeld(t, r.Root, ".service-host.lock")
					c.status = func(context.Context, string) (StatusResult, error) {
						return StatusResult{InstallationID: r.InstallationID, Ready: true, State: "running", Endpoint: "ready"}, nil
					}
				case "other_login":
					repairRecorded(t, r.Root)
				}
				if row.name != "owner_held" {
					removeJSON(t, r.Root, removeDescriptor, d)
				}
				registration := managedSnapshot(t, registrationPaths)
				before := serviceTree(t, r.Root)
				c.pause = func(context.Context, time.Duration) {}
				c.manager = func() localcell.ServiceAdapter {
					return testServiceManager{inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
						t.Fatal("generation-member descriptor reached manager inspection")
						return localcell.ServiceObservation{}, nil
					}}
				}
				c.mainPID = func(context.Context, string) int {
					t.Fatal("generation-member descriptor queried the unit's main process")
					return 0
				}
				c.prepare = func(context.Context, string, string) error {
					t.Fatal("generation-member descriptor reached preparation")
					return nil
				}
				got, err := c.run(t.Context(), r.Root, row.register)
				if err != row.want || got.MayHaveChanged || got.DescriptorKind != ServiceDescriptorUnknown || !maps.Equal(before, serviceTree(t, r.Root)) {
					t.Fatalf("generation-member refusal got %+v, %v", got, err)
				}
				managedUnchanged(t, registration, "generation-member descriptor refusal")
			})
		}
	}
}

func TestServiceBindingRefusalOrder(t *testing.T) {
	for _, row := range []struct {
		name           string
		want           ServiceReason
		faulted, first bool
	}{
		{"fault_missing", ServiceStateRefused, true, false},
		{"fault_right", ServiceStateRefused, true, false},
		{"maintenance", ServiceStateRefused, false, false},
		{"fence_missing", ServiceConflict, false, false},
		{"changed_host", ServiceConflict, false, false},
		{"start_fenced", ServiceStateRefused, false, true},
		{"register_fenced", ServiceStateRefused, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			payload := removeStage(t, r.Root)
			c := serviceDefaults()
			kind := ServiceDescriptorNone
			if !row.first {
				kind = ServiceDescriptorCut
				removeMust(t, c.prepare(t.Context(), r.Root, r.InstallationID))
				d := serviceDescriptor(t, r.Root)
				d.Faulted = row.faulted
				if row.name == "maintenance" {
					d.DesiredState = "maintenance"
				}
				removeJSON(t, r.Root, removeDescriptor, d)
				if row.name != "fault_right" && row.name != "changed_host" {
					repairEntryGone(t, r.Root, repairBinding)
				}
				if row.name == "changed_host" {
					serviceChangeMember(t, payload.Host)
				}
			}
			if row.first || row.name == "fence_missing" {
				repairEntryFenced(t, r.Root)
			}
			before := serviceTree(t, r.Root)
			c.exec = func(string, []string, []string) error {
				t.Fatal("refused binding or state reached execution")
				return nil
			}
			got, err := c.run(t.Context(), r.Root, row.name == "register_fenced")
			if err != row.want || got.Faulted != row.faulted || !got.MayHaveChanged || got.DescriptorKind != kind ||
				!maps.Equal(before, serviceTree(t, r.Root)) {
				t.Fatalf("refusal order got %+v, %v", got, err)
			}
		})
	}
}

func TestServiceMissingEntry(t *testing.T) {
	for _, name := range []string{"start", "reg", "start_record", "record", "retry"} {
		t.Run(name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			removeLogin(t, r.Root)
			removeStage(t, r.Root)
			root := r.Root
			c := serviceDefaults()
			if name == "start_record" || name == "record" {
				d := localcell.ServiceDescriptor{InstallationID: r.InstallationID}
				paths := plannedPaths(testServiceManager{}, d)
				removeWrite(t, root, registrationRecord, []byte("v1\x00"+paths.unit+"\x00"+paths.link))
			}
			if name != "retry" {
				repairEntryGone(t, root, repairEntryName)
			}
			c.manager = func() localcell.ServiceAdapter {
				return testServiceManager{
					inspect: func(localcell.ServiceDescriptor) (localcell.ServiceObservation, error) {
						t.Fatal("unprepared installation asked the manager to inspect a descriptor")
						return localcell.ServiceObservation{}, nil
					},
					plan: func(localcell.ServiceDescriptor) (localcell.ServicePlan, error) {
						t.Fatal("prepared a unit without the entry")
						return localcell.ServicePlan{}, nil
					},
					apply: func(localcell.ServicePlan) error {
						t.Fatal("applied a unit without the entry")
						return nil
					},
				}
			}
			c.exec = func(string, []string, []string) error {
				t.Fatal("executed without the entry")
				return nil
			}
			before := serviceTree(t, root)
			var prepares, pauses int
			if name == "retry" {
				var held *lockfile.Guard
				t.Cleanup(func() {
					if held != nil {
						removeMust(t, held.Close())
					}
				})
				prepare := c.prepare
				c.prepare = func(ctx context.Context, path, id string) error {
					prepares++
					if prepares == 1 {
						held = retryOperation(t, root)
					}
					return prepare(ctx, path, id)
				}
				c.pause = func(context.Context, time.Duration) {
					pauses++
					if prepares != 1 || pauses != 1 || held == nil {
						t.Fatal("removal must occur in the pause after the first preparation")
					}
					serviceGuard(t, filepath.Join(root, "run"), "operation.lock", true)
					repairEntryAbsent(t, root, removeDescriptor)
					if _, err := os.Stat(filepath.Join(root, repairBinding)); err != nil {
						t.Fatal("first preparation did not leave a binding")
					}
					repairEntryGone(t, root, repairEntryName, "service")
					removeMust(t, held.Close())
					held = nil
					before = serviceTree(t, root)
				}
			}
			got, err := c.run(t.Context(), root, name == "reg" || name == "record")
			if err != ServiceConflict || !got.MayHaveChanged || got.DescriptorKind != ServiceDescriptorNone ||
				!maps.Equal(before, serviceTree(t, root)) {
				t.Fatalf("missing entry refusal got %+v, %v", got, err)
			}
			if name == "retry" && (prepares != 2 || pauses != 1) {
				t.Fatalf("removal during preparation took %d preparations and %d pauses, want two and one", prepares, pauses)
			}
			serviceGuards(t, root, false, false)
		})
	}
}

func TestServiceDescriptorRefusals(t *testing.T) {
	for _, name := range []string{"adapter", "entry_elsewhere", "member_elsewhere", "member_root", "member_id", "member_adapter", "argument", "null", "installation", "damaged", "damaged_member", "link", "mode", "service_file", "binding_foreign"} {
		t.Run(name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			removeStage(t, r.Root)
			c := serviceDefaults()
			removeMust(t, c.prepare(t.Context(), r.Root, r.InstallationID))
			d := serviceDescriptor(t, r.Root)
			root := r.Root
			path := filepath.Join(root, removeDescriptor)
			switch name {
			case "adapter":
				d.Adapter = "foreground"
			case "entry_elsewhere":
				d.Payload.Host = filepath.Join(root+".other", repairEntryName)
			case "member_elsewhere":
				d.Payload.Host = fixtureServiceMember(root+".other", serviceActiveRecord(t, root).Generation)
			case "member_root", "member_id", "member_adapter":
				serviceUseGenerationMember(t, root)
				d = serviceDescriptor(t, root)
				switch name {
				case "member_root":
					d.Root = root + ".other"
				case "member_id":
					d.InstallationID = "lc_bbcdefghijklmnop"
				case "member_adapter":
					d.Adapter = "foreground"
				}
			case "argument":
				d.Payload.Args = []string{"unexpected"}
			case "null":
				d.Payload.Args = nil
			case "installation":
				d.InstallationID = "lc_bbcdefghijklmnop"
			}
			switch name {
			case "damaged":
				removeMust(t, os.WriteFile(path, []byte("{"), 0600))
			case "damaged_member":
				serviceUseGenerationMember(t, root)
				raw := append(fixtureBytes(t, path), []byte("{}")...)
				removeMust(t, os.WriteFile(path, raw, 0600))
			case "link":
				removeMust(t, os.Rename(path, path+".good"))
				removeMust(t, os.Symlink(path+".good", path))
			case "mode":
				removeMust(t, os.Chmod(path, 0644))
			case "service_file":
				repairEntryGone(t, root, "service")
				removeWrite(t, root, "service", []byte("fixture"))
			case "binding_foreign":
				repairEntryGone(t, root, removeDescriptor, repairBinding)
				removeMust(t, os.Symlink("missing", filepath.Join(root, repairBinding)))
			default:
				removeJSON(t, root, removeDescriptor, d)
			}
			before := serviceTree(t, root)
			c.exec = func(string, []string, []string) error {
				t.Fatal("unexpected execution after a descriptor refusal")
				return nil
			}
			for _, register := range []bool{false, true} {
				got, err := c.run(t.Context(), root, register)
				kind := ServiceDescriptorUnknown
				if name == "binding_foreign" {
					kind = ServiceDescriptorNone
				}
				if err != ServiceConflict || got.DescriptorKind != kind || got.MayHaveChanged != (kind == ServiceDescriptorNone) ||
					!maps.Equal(before, serviceTree(t, root)) {
					t.Fatalf("%s with register=%t got %+v, %v", name, register, got, err)
				}
			}
		})
	}
}

func TestServicePartialPreparation(t *testing.T) {
	for _, name := range []string{"busy", "cancel", "remove"} {
		t.Run(name, func(t *testing.T) {
			r, _ := serviceFixture(t)
			removeStage(t, r.Root)
			before, err := Status(t.Context(), r.Root)
			removeMust(t, err)
			c := serviceDefaults()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			prepare := c.prepare
			var prepares, pauses, execs int
			c.prepare = func(ctx context.Context, root, id string) error {
				prepares++
				lock := retryOperation(t, root)
				defer func() { removeMust(t, lock.Close()) }()
				err := prepare(ctx, root, id)
				if !errors.Is(err, localcell.ErrLocked) {
					t.Fatalf("first preparation did not reach the held owner lock: %v", err)
				}
				if name == "cancel" {
					cancel()
				}
				return err
			}
			c.pause = func(context.Context, time.Duration) { pauses++ }
			got, err := c.run(ctx, r.Root, false)
			want := ServiceBusy
			wantPrepares, wantPauses := 21, 20
			if name == "cancel" {
				want = ServiceCancelled
				wantPrepares, wantPauses = 1, 0
			}
			if prepares != wantPrepares || pauses != wantPauses {
				t.Fatalf("partial preparation got %d attempts and %d pauses, want %d and %d", prepares, pauses, wantPrepares, wantPauses)
			}
			if err != want || got.DescriptorKind != ServiceDescriptorNone || !got.MayHaveChanged {
				t.Fatalf("partially prepared service got %+v, %v", got, err)
			}
			repairEntryAbsent(t, r.Root, removeDescriptor, "service/control.secret")
			record, kind, err := readServiceBinding(r.Root)
			if err != nil || kind != bindingRecord || record != serviceActiveRecord(t, r.Root) {
				t.Fatal("partial preparation did not preserve the binding")
			}
			after, err := Status(t.Context(), r.Root)
			if err != nil || !reflect.DeepEqual(before, after) {
				t.Fatal("binding changed the status without a descriptor")
			}
			if name == "remove" {
				removeGone(t, r, "account")
				return
			}
			path := filepath.Join(r.Root, repairBinding)
			oldInfo, err := os.Stat(path)
			removeMust(t, err)
			c.prepare = prepare
			c.exec = func(string, []string, []string) error { execs++; return unix.ENOEXEC }
			if got, err := c.run(t.Context(), r.Root, false); err != ServiceExecFailed || got.DescriptorKind != ServiceDescriptorNone {
				t.Fatal("next start did not accept the partial preparation")
			}
			if execs != 1 {
				t.Fatalf("next start executed %d times, want once", execs)
			}
			info, err := os.Stat(path)
			if err != nil || oldInfo.Sys().(*syscall.Stat_t).Ino != info.Sys().(*syscall.Stat_t).Ino {
				t.Fatal("next start replaced a right binding")
			}
			after, err = Status(t.Context(), r.Root)
			removeMust(t, err)
			repairEntryGone(t, r.Root, repairBinding)
			without, err := Status(t.Context(), r.Root)
			if err != nil || !reflect.DeepEqual(after, without) {
				t.Fatal("status selected from the binding beside a cut descriptor")
			}
		})
	}
}

func TestServiceBindingAfterActivationSwitch(t *testing.T) {
	r, _ := serviceFixture(t)
	first, activateNext := removeStageWithSuccessor(t, r.Root, nil)
	c := serviceDefaults()
	removeMust(t, c.prepare(t.Context(), r.Root, r.InstallationID))
	before := serviceDescriptor(t, r.Root)
	entry := filepath.Join(r.Root, repairEntryName)
	entryText, err := os.Readlink(entry)
	removeMust(t, err)
	oldName, err := trust.ReadActivatedGeneration(t.Context(), r.Root)
	removeMust(t, err)
	prepare := c.prepare
	var second localcell.ServicePayload
	c.prepare = func(ctx context.Context, root, id string) error {
		if err := prepare(ctx, root, id); err != nil {
			return err
		}
		second = activateNext()
		return nil
	}
	execs := 0
	c.exec = func(path string, args, _ []string) error {
		execs++
		if path != entry || len(args) != 1 || args[0] != entry {
			t.Fatal("launch bypassed the entry after the activation switch")
		}
		return unix.ENOEXEC
	}
	got, err := c.run(t.Context(), r.Root, false)
	binding, kind, readErr := readServiceBinding(r.Root)
	before.DesiredState, before.Revision = "running", before.Revision+1
	if err != ServiceExecFailed || execs != 1 || !got.MayHaveChanged || got.DescriptorKind != ServiceDescriptorCut ||
		readErr != nil || kind != bindingRecord || binding.Generation != first.Generation ||
		second.Generation != serviceActiveRecord(t, r.Root).Generation || second.Generation == first.Generation ||
		!reflect.DeepEqual(serviceDescriptor(t, r.Root), before) {
		t.Fatalf("launch did not admit the predecessor binding after preparation: %+v, %v", got, err)
	}
	if text, err := os.Readlink(entry); err != nil || text != entryText {
		t.Fatal("launch moved the entry")
	}
	// Exercise the same named observation under the launch's two locks with a
	// name captured before the switch. This models the cut after the lookup.
	removeHeld(t, filepath.Join(r.Root, "payload"), ".handoff.lock")
	removeHeld(t, r.Root, ".service-host.lock")
	if _, err := trust.ObserveHostStart(t.Context(), r.Root, oldName, first.Host); !errors.Is(err, trust.ReasonHandoffTransition) {
		t.Fatalf("obsolete named admission got %v", err)
	}
}
