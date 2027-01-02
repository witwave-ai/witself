package hostentry

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const fixtureInstallation = "lc_abcdefghijklmnop"

func startFixture(t *testing.T) (string, localcell.ServiceHostAdmission) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_RUNTIME", "local")
	root, g := stageMappingFixture(t, exampleGeneration())
	if len(root) > 86 {
		t.Fatal("fixture root too long for control socket")
	}
	return root, localcell.ServiceHostAdmission{
		InstallationID: fixtureInstallation, Generation: g.Name,
		Host: filepath.Join(root, "payload", g.Name, g.Host),
	}
}

func TestOpenHost(t *testing.T) {
	root, want := startFixture(t)
	journal, err := trust.InspectHandoff(t.Context(), root)
	if err != nil {
		t.Fatal("could not read activated row")
	}
	wantPair := localcell.ServiceBindingPair{Generation: want.Generation, ActivationRevision: journal.Generations[want.Generation].Revision}
	open := func() (*Start, error) {
		return Open(t.Context(), root, want.Generation, want.Host)
	}
	start, err := open()
	if err != nil || start.Config.Root != root || start.Config.Timeout != 60*time.Second || start.Admission != want ||
		start.Entry != EntryPath(root) || start.Pair != wantPair || start.Predecessor != (localcell.ServiceBindingPair{}) {
		t.Fatal("open did not return the verified host and timeout")
	}
	defer func() { _ = start.Close() }()
	binaries := localcell.Binaries{
		PostgresDir: filepath.Join(root, "payload", want.Generation, "postgresql", "postgresql", "bin"),
		Server:      ComponentBinary(root, want.Generation, serverRole),
		Worker:      ComponentBinary(root, want.Generation, workerRole),
	}
	if start.Config.Binaries != binaries {
		t.Fatal("open did not return the verified component paths")
	}
	if other, err := open(); other != nil || !errors.Is(err, lockfile.ErrBusy) {
		t.Fatal("second open did not refuse a held lock")
	}
	if start.Close() != nil {
		t.Fatal("host lock did not close")
	}
	next, err := open()
	if err != nil {
		t.Fatal("could not reopen after close")
	}
	defer func() { _ = next.Close() }()
	server := ComponentBinary(root, want.Generation, serverRole)
	if os.WriteFile(server, []byte("changed"), 0700) != nil {
		t.Fatal("could not change staged member")
	}
	if other, err := open(); other != nil || !errors.Is(err, lockfile.ErrBusy) {
		t.Fatal("changed member was checked before the held lock")
	}
	if next.Close() != nil {
		t.Fatal("could not release second host lock")
	}
	if refused, err := open(); refused != nil || !errors.Is(err, trust.ExtractEntrySize) {
		t.Fatalf("O4 changed server: expected %s with no start, got %v", trust.ExtractEntrySize, err)
	}
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	if err != nil || guard.Close() != nil {
		t.Fatal("refused open retained the host lock")
	}
}

func TestOpenRunning(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"busy", lockfile.ErrBusy},
		{"foreign", trust.ReasonPayloadIdentity},
		{"journal", trust.ReasonStateInvalid},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, admission := startFixture(t)
			if row.name == "journal" && os.WriteFile(filepath.Join(root, "payload", "handoff.json"), []byte("{"), 0600) != nil {
				t.Fatal("O3 could not damage the journal")
			}
			var held *lockfile.Guard
			if row.name == "busy" {
				var err error
				held, err = lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
				if err != nil {
					t.Fatal("O1 could not hold the host lock")
				}
				defer func() { _ = held.Close() }()
			}
			before := startTree(t, root)
			start, err := OpenRunning(t.Context(), root, admission.Generation, admission.Host, false)
			if start != nil {
				_ = start.Close()
				t.Fatalf("TestOpenRunning/%s returned a usable start", row.name)
			}
			if !errors.Is(err, row.want) {
				t.Fatalf("TestOpenRunning/%s did not refuse with %v", row.name, row.want)
			}
			if !maps.Equal(before, startTree(t, root)) {
				t.Fatalf("TestOpenRunning/%s changed the installation tree", row.name)
			}
			if held != nil && held.Close() != nil {
				t.Fatal("O1 could not close the fixture lock")
			}
			free, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
			if err != nil || free.Close() != nil {
				t.Fatalf("TestOpenRunning/%s left the host lock unavailable", row.name)
			}
		})
	}
}

func TestOpenRunningHandover(t *testing.T) {
	for _, name := range []string{"handover", "refusal"} {
		t.Run(name, func(t *testing.T) {
			root, admission := startFixture(t)
			target := filepath.Join(root, "next")
			busy := func() {
				t.Helper()
				guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
				if guard != nil {
					_ = guard.Close()
				}
				if !errors.Is(err, lockfile.ErrBusy) {
					t.Fatal("observation or handover did not hold the lifetime lock")
				}
			}
			start, err := openObserved(t.Context(), root, admission.Generation, admission.Host,
				func(context.Context, string, string, string) (trust.HostStart, error) {
					busy()
					if name == "refusal" {
						return trust.HostStart{}, trust.ReasonHandoverFailed
					}
					return trust.HostStart{Handover: target}, nil
				})
			if start != nil {
				defer func() { _ = start.Close() }()
			}
			if name == "refusal" {
				if start != nil || err != trust.ReasonHandoverFailed {
					t.Fatal("observation refusal did not propagate")
				}
			} else {
				if err != nil || start == nil || start.Guard == nil || !reflect.DeepEqual(start, &Start{Handover: target, Guard: start.Guard}) {
					t.Fatal("open did not return only the handover and its guard")
				}
				busy()
				if start.Close() != nil {
					t.Fatal("could not release the handover guard")
				}
			}
			free, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
			if err != nil || free.Close() != nil {
				t.Fatal("guard was unavailable after handover close or refusal")
			}
		})
	}
}

func TestOpenHostRowRevision(t *testing.T) {
	root, a := startFixture(t)
	path := filepath.Join(root, "payload", "handoff.json")
	raw, err := os.ReadFile(path)
	var journal struct {
		Revision    uint64                     `json:"revision"`
		Generations map[string]json.RawMessage `json:"generations"`
		Version     int                        `json:"version"`
	}
	if err != nil || json.Unmarshal(raw, &journal) != nil {
		t.Fatal("could not read fixture journal")
	}
	var row map[string]json.RawMessage
	if json.Unmarshal(journal.Generations[a.Generation], &row) != nil {
		t.Fatal("could not read activated row")
	}
	journal.Revision += 10
	row["activation_revision"] = json.RawMessage("7")
	journal.Generations[a.Generation], err = json.Marshal(row)
	if err != nil {
		t.Fatal("could not encode activated row")
	}
	raw, err = json.Marshal(journal)
	if err != nil || os.WriteFile(path, raw, 0600) != nil {
		t.Fatal("could not write fixture journal")
	}
	start, err := Open(t.Context(), root, a.Generation, a.Host)
	if err != nil {
		t.Fatal("open refused the fixture")
	}
	defer func() { _ = start.Close() }()
	if start.Pair != (localcell.ServiceBindingPair{Generation: a.Generation, ActivationRevision: 7}) ||
		start.Predecessor != (localcell.ServiceBindingPair{}) {
		t.Fatal("open did not report the activation revision of its own row")
	}
}

func writeStartManifest(t *testing.T, root, id string) {
	t.Helper()
	m := localcell.Manifest{
		LayoutVersion: localcell.LayoutVersion, InstallationID: id, Installed: true,
		Database: "witself", Role: "localcell",
		PostgreSQLVersion: "16.1", ServerVersion: "1.2.3", WorkerVersion: "1.2.3",
		Ports: localcell.Ports{Postgres: 16001, ServerAPI: 16002, ServerHealth: 16003, ServerMetrics: 16004, WorkerHealth: 16005, WorkerMetrics: 16006},
	}
	raw, err := json.Marshal(m)
	if err != nil || os.WriteFile(filepath.Join(root, "manifest.json"), raw, 0600) != nil {
		t.Fatal("could not write installed manifest")
	}
}

type startEntry struct {
	mode fs.FileMode
	sum  [sha256.Size]byte
	link string
}

func startTree(t *testing.T, root string) map[string]startEntry {
	t.Helper()
	tree := make(map[string]startEntry)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		item := startEntry{mode: info.Mode()}
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			item.link, err = os.Readlink(path)
			if err != nil {
				return err
			}
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			item.sum = sha256.Sum256(data)
		}
		tree[path] = item
		return nil
	})
	if err != nil {
		t.Fatal("could not snapshot preparation fixture")
	}
	return tree
}

func publishStartEntry(t *testing.T, root, member string) {
	t.Helper()
	if _, err := trust.Republish(t.Context(), root, fixtureInstallation, func(context.Context) error { return nil }); err != nil {
		t.Fatal("could not publish the fixture entry")
	}
	want, err := filepath.Rel(root, member)
	requireFixtureOK(t, err)
	got, err := os.Readlink(EntryPath(root))
	if err != nil || got != want {
		t.Fatal("fixture entry link does not name the staged member")
	}
}

func preparedHost(t *testing.T) (string, localcell.ServiceHostAdmission, *localcell.Cell) {
	t.Helper()
	root, want := startFixture(t)
	writeStartManifest(t, root, want.InstallationID)
	publishStartEntry(t, root, want.Host)
	cell, err := localcell.New(localcell.Config{Root: root})
	if err != nil || Prepare(t.Context(), root, want.InstallationID) != nil {
		t.Fatal("initial preparation failed")
	}
	return root, want, cell
}

type prepareLockProbe struct {
	context.Context
	root     string
	lastBusy atomic.Bool
}

func (p *prepareLockProbe) Err() error {
	guard, err := lockfile.AcquireExisting(p.Context, p.root, ".service-host.lock")
	p.lastBusy.Store(errors.Is(err, lockfile.ErrBusy))
	if guard != nil {
		_ = guard.Close()
	}
	return p.Context.Err()
}

func TestPrepareHoldsHostLock(t *testing.T) {
	root, want := startFixture(t)
	writeStartManifest(t, root, want.InstallationID)
	publishStartEntry(t, root, want.Host)
	ctx := &prepareLockProbe{Context: t.Context(), root: root}
	if Prepare(ctx, root, want.InstallationID) != nil {
		t.Fatal("could not prepare the service while checking the host lock")
	}
	if !ctx.lastBusy.Load() {
		t.Fatal("host lock was not busy at the last preparation check")
	}
}

func requireStoppedPreparation(t *testing.T, root, installation string, revision uint64, binding servicebinding.Record) {
	t.Helper()
	cell, err := localcell.New(localcell.Config{Root: root})
	if err != nil {
		t.Fatal("could not open prepared cell")
	}
	d, err := cell.ServiceDescriptor()
	if err != nil || d.Adapter != "systemd-user" || d.DesiredState != "stopped" || d.InstallationID != installation ||
		d.Payload.Generation != installation+"-1" || d.Payload.Host != EntryPath(root) || d.Payload.Args == nil || len(d.Payload.Args) != 0 || d.Revision != revision {
		t.Fatal("prepared descriptor differs from the activated host")
	}
	dir := filepath.Join(root, "service")
	descriptor := filepath.Join(dir, "descriptor.json")
	raw, err := os.ReadFile(descriptor)
	if err != nil || !bytes.Contains(raw, []byte(`"args": []`)) {
		t.Fatal("stored payload arguments are not an empty array")
	}
	secret := filepath.Join(dir, "control.secret")
	info, err := os.Lstat(secret)
	if err != nil || info.Mode() != 0600 {
		t.Fatal("prepared control secret is absent or has the wrong mode")
	}
	encoded, err := os.ReadFile(secret)
	if err != nil || len(encoded) != 43 {
		t.Fatal("prepared control secret must contain 43 encoded bytes")
	}
	if decoded, err := base64.RawURLEncoding.DecodeString(string(encoded)); err != nil || len(decoded) != 32 {
		t.Fatal("prepared control secret must decode to 32 bytes")
	}
	if got := bindingAt(t, dir); got != binding {
		t.Fatal("preparation did not preserve or replace the binding at the expected revision")
	}
	if _, err := os.Lstat(filepath.Join(dir, "transition.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("preparation left a pending transition")
	}
}

func TestPrepareHost(t *testing.T) {
	root, want := startFixture(t)
	writeStartManifest(t, root, want.InstallationID)
	publishStartEntry(t, root, want.Host)
	initial := startTree(t, root)
	pair := preparationPair(t, root, want.Generation)
	if Prepare(t.Context(), root, want.InstallationID) != nil {
		t.Fatal("initial preparation failed")
	}
	requireStoppedPreparation(t, root, want.InstallationID, 1, pair)
	cell, err := localcell.New(localcell.Config{Root: root})
	requireFixtureOK(t, err)
	binding := filepath.Join(root, "service", servicebinding.FileName)
	wantBytes, ok := servicebinding.Encode(pair)
	gotBytes, err := os.ReadFile(binding)
	if err != nil || !ok || !bytes.Equal(gotBytes, wantBytes) {
		t.Fatal("first preparation did not publish the observed pair")
	}
	before := startTree(t, root)
	delta := maps.Clone(before)
	for name, old := range initial {
		if before[name] != old {
			t.Fatal("first preparation changed a preexisting name")
		}
		delete(delta, name)
	}
	for name, mode := range map[string]fs.FileMode{
		".owner.lock": 0600, "run": os.ModeDir | 0700, "run/operation.lock": 0600,
		"service": os.ModeDir | 0700, "service/binding.json": 0600, "service/control.secret": 0600, "service/descriptor.json": 0600,
	} {
		path := filepath.Join(root, name)
		if entry, ok := delta[path]; !ok || entry.mode != mode {
			t.Fatalf("first preparation did not create %s with its expected mode", name)
		}
		delete(delta, path)
	}
	if len(delta) != 0 {
		t.Fatal("first preparation created unexpected names")
	}
	inode, err := os.Stat(binding)
	if err != nil || Prepare(t.Context(), root, want.InstallationID) != nil || !maps.Equal(before, startTree(t, root)) {
		t.Fatal("repeated preparation changed the installation")
	}
	again, err := os.Stat(binding)
	if err != nil || statInode(inode) != statInode(again) {
		t.Fatal("repeated preparation replaced the binding")
	}
	if cell.SetServiceDesiredState(t.Context(), "running") != nil || Prepare(t.Context(), root, want.InstallationID) != nil {
		t.Fatal("could not prepare a running descriptor")
	}
	if d, err := cell.ServiceDescriptor(); err != nil || d.DesiredState != "running" {
		t.Fatal("preparation reset confirmed running state")
	}

	for _, state := range []string{"stopped", "running", "maintenance"} {
		t.Run(state, func(t *testing.T) {
			root, want, cell := preparedHost(t)
			pair := preparationPair(t, root, want.Generation)
			if cell.SetServiceDesiredState(t.Context(), state) != nil {
				t.Fatal("could not set desired state")
			}
			transition := filepath.Join(root, "service", "transition.json")
			raw, err := os.ReadFile(filepath.Join(root, "service", "descriptor.json"))
			if err != nil || os.WriteFile(transition, raw, 0600) != nil {
				t.Fatal("could not simulate interrupted publication")
			}
			before := startTree(t, root)
			err = Prepare(t.Context(), root, want.InstallationID)
			if state == "maintenance" {
				if !errors.Is(err, localcell.ErrServiceDesiredState) || !maps.Equal(before, startTree(t, root)) {
					t.Fatal("preparation did not preserve pending maintenance")
				}
				return
			}
			if err != nil {
				t.Fatal("could not settle interrupted publication")
			}
			if _, err := os.Lstat(transition); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("preparation left a pending transition")
			}
			if d, err := cell.ServiceDescriptor(); err != nil || d.DesiredState != "stopped" {
				t.Fatal("unconfirmed transition did not settle as stopped")
			}
			requireStoppedPreparation(t, root, want.InstallationID, 3, pair)
			if cell.SetServiceDesiredState(t.Context(), "running") != nil {
				t.Fatal("settled descriptor still refused running")
			}
		})
	}
}

func TestPrepareUpdateAdmission(t *testing.T) {
	for _, state := range []string{"line", "fence"} {
		for _, site := range []string{"early", "binding", "descriptor"} {
			t.Run(site+"/"+state, func(t *testing.T) {
				root, want := startFixture(t)
				writeStartManifest(t, root, want.InstallationID)
				if site != "early" {
					publishStartEntry(t, root, want.Host)
				}
				if site == "descriptor" {
					// Retain the existing owner and operation holds while replaying
					// only initial binding and descriptor publication.
					requireFixtureOK(t, Prepare(t.Context(), root, want.InstallationID))
					requireFixtureOK(t, os.RemoveAll(filepath.Join(root, "service")))
				}
				var before map[string]startEntry
				cut := func() {
					if before != nil {
						t.Fatal("repeated the preparation cut")
					}
					writePrepareUpdate(t, root, state)
					before = startTree(t, root)
				}
				var err error
				switch site {
				case "early":
					cut()
					err = Prepare(t.Context(), root, want.InstallationID)
				case "binding":
					ctx := cutPreparationContext{Context: t.Context(), cut: cut}
					err = Prepare(&ctx, root, want.InstallationID)
				case "descriptor":
					err = prepareObservedGeneration(t.Context(), root, want.InstallationID, want.Generation, func(step string) error {
						if step == "published" {
							cut()
						}
						return nil
					})
				}
				if before == nil {
					t.Fatal("did not reach selected preparation cut")
				}
				if state == "line" && !errors.Is(err, localcell.ErrUpdateOpen) ||
					state == "fence" && localcell.ClassifyCheckpointFailure(err).Class != "local_maintenance_fence_active" {
					t.Fatalf("preparation admitted the %s at %s: %v", state, site, err)
				}
				if !maps.Equal(before, startTree(t, root)) {
					t.Fatal("preparation changed the installation after the cut")
				}
			})
		}
	}
	t.Run("existing/open", func(t *testing.T) {
		root, want, cell := preparedHost(t)
		requireFixtureOK(t, cell.SetServiceDesiredState(t.Context(), "running"))
		raw, err := os.ReadFile(filepath.Join(root, "service", "descriptor.json"))
		requireFixtureOK(t, err)
		requireFixtureOK(t, os.WriteFile(filepath.Join(root, "service", "transition.json"), raw, 0o600))
		writePrepareUpdate(t, root, "line")
		before := startTree(t, root)
		if err := Prepare(t.Context(), root, want.InstallationID); !errors.Is(err, localcell.ErrUpdateOpen) {
			t.Fatalf("existing preparation admitted an open update: %v", err)
		}
		if !maps.Equal(before, startTree(t, root)) {
			t.Fatal("existing preparation retired a transition during an update")
		}
	})
	t.Run("torn", func(t *testing.T) {
		root, want := startFixture(t)
		writeStartManifest(t, root, want.InstallationID)
		publishStartEntry(t, root, want.Host)
		writePrepareUpdate(t, root, "torn")
		before := startTree(t, root)
		requireFixtureOK(t, Prepare(t.Context(), root, want.InstallationID))
		requireStoppedPreparation(t, root, want.InstallationID, 1, preparationPair(t, root, want.Generation))
		journal := filepath.Join(root, "journal", "operations.jsonl")
		if before[journal] != startTree(t, root)[journal] {
			t.Fatal("preparation changed the torn journal")
		}
	})
}

// The direct context check in the first-publication branch runs after early
// admission and before the last admission under the lifetime lock.
type cutPreparationContext struct {
	context.Context
	cut func()
}

func (ctx *cutPreparationContext) Err() error {
	if ctx.cut != nil {
		var pc [1]uintptr
		frame, _ := runtime.CallersFrames(pc[:runtime.Callers(2, pc[:])]).Next()
		if strings.HasSuffix(frame.Function, "/hostentry.prepareObservedGeneration") {
			ctx.cut()
			ctx.cut = nil
		}
	}
	return ctx.Context.Err()
}

func writePrepareUpdate(t *testing.T, root, state string) {
	t.Helper()
	dir := filepath.Join(root, "journal")
	requireFixtureOK(t, os.MkdirAll(dir, 0700))
	name := "operations.jsonl"
	var data string
	switch state {
	case "line":
		data = `{"operation":"update","step":"operation","state":"started","at":"2026-01-01T00:00:00Z","update_id":"update-1"}` + "\n"
	case "fence":
		name = "maintenance.json"
		data = `{"generation":1,"operation_id":"update-1","since":"2026-01-01T00:00:00Z"}` + "\n"
	case "torn":
		data = `{"operation":"update"`
	}
	requireFixtureOK(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0600))
}

func TestPrepareRefuses(t *testing.T) {
	for _, row := range []struct{ name, want string }{
		{"busy", "installation_busy"},
		{"staged", "handoff_transition_invalid"},
		{"activating", "handoff_transition_invalid"},
		{"outdated", "installation_outdated"},
		{"missing", "localcell: installation identity differs"},
		{"other", "localcell: installation identity differs"},
		{"runtime", "service_local_runtime_required"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, a := startFixture(t)
			switch row.name {
			case "busy":
				guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
				if err != nil {
					t.Fatal("could not hold host lock")
				}
				defer func() { _ = guard.Close() }()
			case "staged", "activating":
				// SWAP1: write the version 2 bytes directly as a map so the
				// loader accepts them and the host entry refuses at its own
				// handoff-transition rule, as it did under version 1.
				anchor := map[string]any{
					"document":  "000000000000000000000000000000000000000000000000000000000000abcd",
					"installed": "000000000000000000000000000000000000000000000000000000000000ef01",
				}
				rowBytes := map[string]any{
					"state":               row.name,
					"receipt":             nil,
					"activation_revision": uint64(0),
					"predecessor":         map[string]any{"generation": "", "activation_revision": uint64(0)},
					"update_binding":      nil,
					"staging_anchor":      anchor,
				}
				if row.name == "staged" {
					rowBytes["predecessor"] = nil
				}
				journal := map[string]any{
					"version":  uint64(2),
					"revision": uint64(1),
					"generations": map[string]any{
						a.Generation: rowBytes,
					},
				}
				raw, err := json.Marshal(journal)
				if err != nil || os.WriteFile(filepath.Join(root, "payload", "handoff.json"), raw, 0600) != nil {
					t.Fatal("could not write incomplete activation")
				}
			case "outdated":
				// A version 1 journal must be refused with
				// installation_outdated after the switch.
				journal := map[string]any{
					"version":     uint64(1),
					"revision":    uint64(1),
					"generations": map[string]any{a.Generation: map[string]any{"state": "staged"}},
				}
				raw, err := json.Marshal(journal)
				if err != nil || os.WriteFile(filepath.Join(root, "payload", "handoff.json"), raw, 0600) != nil {
					t.Fatal("could not write legacy handoff")
				}
			case "other":
				a.InstallationID = "lc_abcdefghijklmnox"
			case "runtime":
				if os.Unsetenv("WITSELF_RUNTIME") != nil {
					t.Fatal("could not clear fixture runtime")
				}
			}
			if row.name != "missing" {
				writeStartManifest(t, root, a.InstallationID)
			}
			before := startTree(t, root)
			if err := Prepare(t.Context(), root, fixtureInstallation); err == nil || err.Error() != row.want {
				t.Fatal("preparation did not give the expected refusal")
			}
			if !maps.Equal(before, startTree(t, root)) {
				t.Fatal("refused preparation changed the installation")
			}
		})
	}
}

func TestPrepareSocket(t *testing.T) {
	base := shortMappingTempDir(t)
	if len(base) >= 85 {
		t.Fatal("temporary directory too long for socket boundary")
	}
	root := filepath.Join(base, strings.Repeat("x", 85-len(base)))
	if err := Prepare(t.Context(), root, fixtureInstallation); err != trust.ReasonStateIO {
		t.Fatal("86-byte root did not reach installation inspection")
	}
	if err := Prepare(t.Context(), root+"x", fixtureInstallation); err == nil || err.Error() != "localcell: control socket path is too long" {
		t.Fatal("87-byte root did not fail the socket length check")
	}
}

func TestOpenHostLayout(t *testing.T) {
	example := exampleGeneration()
	server := mappingComponent(&example, serverRole)
	server.Inventory = append(server.Inventory, trust.InventoryEntry{
		Path: "server/zz-other", Mode: "0755", Executable: true,
	})
	root, g := stageMappingFixture(t, example)
	host := filepath.Join(root, "payload", g.Name, g.Host)
	if start, err := Open(t.Context(), root, g.Name, host); start != nil || !errors.Is(err, errInvalidLayout) {
		t.Fatal("ambiguous server inventory did not refuse mapping")
	}
	guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
	if err != nil || guard.Close() != nil {
		t.Fatal("mapping refusal retained the host lock")
	}
}
