package hostentry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const otherBindingGeneration = "stable-9-0000000000000009"

func bindingFixture(t *testing.T, publish bool) (string, localcell.ServiceHostAdmission, servicebinding.Record) {
	t.Helper()
	root, a := startFixture(t)
	writeStartManifest(t, root, a.InstallationID)
	if publish {
		publishStartEntry(t, root, a.Host)
	}
	return root, a, preparationPair(t, root, a.Generation)
}

func preparationPair(t *testing.T, root, generation string) servicebinding.Record {
	t.Helper()
	journal, err := trust.InspectHandoff(t.Context(), root)
	row := journal.Generations[generation]
	if err != nil || row.State != "activated" || row.Revision == 0 {
		t.Fatal("could not read the fixture activation")
	}
	return servicebinding.Record{Generation: generation, ActivationRevision: row.Revision, Revision: 1}
}

func requireFixtureOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func statInode(info os.FileInfo) uint64 {
	return info.Sys().(*syscall.Stat_t).Ino
}

func writePreparationFixture(t *testing.T, path string, record servicebinding.Record) {
	t.Helper()
	raw, ok := servicebinding.Encode(record)
	if !ok {
		t.Fatal("fixture binding did not encode")
	}
	requireFixtureOK(t, os.WriteFile(path, raw, 0600))
}

func bindingAt(t *testing.T, dir string) servicebinding.Record {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, servicebinding.FileName))
	requireFixtureOK(t, err)
	record, ok := servicebinding.Decode(raw)
	if !ok {
		t.Fatal("binding does not decode after preparation")
	}
	return record
}

func TestPrepareBinding(t *testing.T) {
	for _, row := range []struct {
		name     string
		revision uint64
	}{
		{"missing_dir", 1}, {"empty_dir", 1}, {"other_generation", 8}, {"other_activation", 8}, {"max_revision", 1},
		{"damaged", 1}, {"empty", 1}, {"oversized", 1}, {"right", 5}, {"pending", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, a, want := bindingFixture(t, true)
			dir := filepath.Join(root, "service")
			path := filepath.Join(dir, servicebinding.FileName)
			if row.name != "missing_dir" {
				requireFixtureOK(t, os.Mkdir(dir, 0700))
			}
			var saved os.FileInfo
			var savedBytes []byte
			record := want
			record.Revision = 7
			switch row.name {
			case "other_generation", "max_revision":
				record.Generation = otherBindingGeneration
				if row.name == "max_revision" {
					record.Revision = ^uint64(0)
				}
				writePreparationFixture(t, path, record)
			case "other_activation":
				record.ActivationRevision++
				writePreparationFixture(t, path, record)
			case "damaged":
				requireFixtureOK(t, os.WriteFile(path, []byte("{"), 0600))
			case "empty":
				requireFixtureOK(t, os.WriteFile(path, nil, 0600))
			case "oversized":
				requireFixtureOK(t, os.WriteFile(path, make([]byte, servicebinding.MaxBytes+1), 0600))
			case "right":
				record.Revision = row.revision
				raw, ok := servicebinding.Encode(record)
				if !ok {
					t.Fatal("right fixture binding did not encode")
				}
				requireFixtureOK(t, os.WriteFile(path, append(raw, '\n'), 0600))
				var err error
				saved, err = os.Lstat(path)
				requireFixtureOK(t, err)
				savedBytes, err = os.ReadFile(path)
				requireFixtureOK(t, err)
			case "pending":
				requireFixtureOK(t, os.WriteFile(filepath.Join(dir, ".pending-0123"), []byte("interrupted"), 0600))
			}
			requireFixtureOK(t, Prepare(t.Context(), root, a.InstallationID))
			want.Revision = row.revision
			if got := bindingAt(t, dir); got != want {
				t.Fatal("preparation did not preserve or replace the binding at the expected revision")
			}
			if saved != nil {
				info, err := os.Lstat(path)
				requireFixtureOK(t, err)
				if !os.SameFile(saved, info) || info.Mode() != saved.Mode() {
					t.Fatal("preparation rewrote the right binding")
				}
				raw, err := os.ReadFile(path)
				if err != nil || !bytes.Equal(savedBytes, raw) {
					t.Fatal("preparation changed the right binding bytes")
				}
			}
			if row.name == "pending" {
				raw, err := os.ReadFile(filepath.Join(dir, ".pending-0123"))
				requireFixtureOK(t, err)
				if string(raw) != "interrupted" {
					t.Fatal("preparation touched a prior temporary record")
				}
			}
			requireStoppedPreparation(t, root, a.InstallationID, 1, want)
		})
	}
}

func TestPrepareBindingSyncsRoot(t *testing.T) {
	failedSync := errors.New("fixture root sync failure")
	for _, row := range []struct {
		name    string
		planted bool
		wantErr error
	}{
		{name: "new"},
		{name: "retry", planted: true},
		{name: "sync_failure", planted: true, wantErr: failedSync},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, a, want := bindingFixture(t, true)
			dir := filepath.Join(root, "service")
			if row.planted {
				requireFixtureOK(t, os.Mkdir(dir, 0700))
			}
			syncs := 0
			original := syncBindingRoot
			t.Cleanup(func() { syncBindingRoot = original })
			syncBindingRoot = func(path string) error {
				syncs++
				if path != root {
					t.Fatal("preparation synced a directory other than the root")
				}
				entries, err := os.ReadDir(dir)
				if err != nil || len(entries) != 0 {
					t.Fatal("root sync did not come after service directory creation and before binding publication")
				}
				if row.wantErr != nil {
					return row.wantErr
				}
				return original(path)
			}
			err := Prepare(t.Context(), root, a.InstallationID)
			if syncs != 1 {
				t.Fatalf("preparation synced the installation root %d times, want 1", syncs)
			}
			if !errors.Is(err, row.wantErr) {
				t.Fatalf("preparation returned %v, want %v", err, row.wantErr)
			}
			if row.wantErr != nil {
				if _, err := os.Lstat(filepath.Join(dir, servicebinding.FileName)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("preparation published a binding after the root sync failed")
				}
				return
			}
			if bindingAt(t, dir) != want {
				t.Fatal("preparation did not publish the expected binding after the root sync")
			}
		})
	}
}

func TestPrepareBindingSyncsRootBeforeReadingBinding(t *testing.T) {
	failedSync := errors.New("fixture root sync failure")
	for _, name := range []string{"matching", "invalid_record", "invalid_folder"} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, "service")
			path := filepath.Join(dir, servicebinding.FileName)
			requireFixtureOK(t, os.Mkdir(dir, 0700))
			pair := localcell.ServiceBindingPair{Generation: otherBindingGeneration, ActivationRevision: 1}
			want := servicebinding.Record{Generation: pair.Generation, ActivationRevision: pair.ActivationRevision, Revision: 7}
			switch name {
			case "matching":
				writePreparationFixture(t, path, want)
			case "invalid_record":
				requireFixtureOK(t, os.WriteFile(path, []byte("{"), 0600))
			case "invalid_folder":
				requireFixtureOK(t, os.Mkdir(path, 0700))
			}
			before := startTree(t, root)
			original := syncBindingRoot
			t.Cleanup(func() { syncBindingRoot = original })
			syncBindingRoot = func(p string) error {
				if p != root {
					t.Fatal("preparation synced a directory other than the root")
				}
				if name == "invalid_record" {
					// A read before the flush would use the damaged record and lose revision 7.
					writePreparationFixture(t, path, want)
					return original(p)
				}
				return failedSync
			}
			err := prepareBinding(root, pair, nil)
			if name == "invalid_record" {
				requireFixtureOK(t, err)
				if got := bindingAt(t, dir); got != want {
					t.Fatalf("preparation read the binding before syncing the root: revision %d, want %d", got.Revision, want.Revision)
				}
				return
			}
			if !errors.Is(err, failedSync) {
				t.Fatalf("preparation bypassed the root sync: got %v, want %v", err, failedSync)
			}
			if !maps.Equal(before, startTree(t, root)) {
				t.Fatal("preparation changed the tree after the root sync failed")
			}
		})
	}
}

func TestPrepareBindingForeign(t *testing.T) {
	for _, name := range []string{"folder", "link", "dangling", "fifo", "mode", "public_dir", "service_file", "service_link"} {
		t.Run(name, func(t *testing.T) {
			root, a, record := bindingFixture(t, true)
			dir := filepath.Join(root, "service")
			path := filepath.Join(dir, servicebinding.FileName)
			foreign := name != "public_dir" && name != "service_file" && name != "service_link"
			if foreign {
				requireFixtureOK(t, os.Mkdir(dir, 0700))
			}
			switch name {
			case "folder":
				requireFixtureOK(t, os.Mkdir(path, 0700))
			case "link":
				writePreparationFixture(t, path+".good", record)
				requireFixtureOK(t, os.Symlink(path+".good", path))
			case "dangling":
				requireFixtureOK(t, os.Symlink("missing", path))
			case "fifo":
				requireFixtureOK(t, syscall.Mkfifo(path, 0600))
			case "mode":
				writePreparationFixture(t, path, record)
				requireFixtureOK(t, os.Chmod(path, 0644))
			case "public_dir":
				requireFixtureOK(t, os.Mkdir(dir, 0755))
				requireFixtureOK(t, os.Chmod(dir, 0755))
				info, err := os.Lstat(dir)
				if err != nil || info.Mode() != os.ModeDir|0755 {
					t.Fatal("public service directory fixture did not retain mode 0755")
				}
			case "service_file":
				requireFixtureOK(t, os.WriteFile(dir, nil, 0600))
			case "service_link":
				target := filepath.Join(root, "service-target")
				requireFixtureOK(t, os.Mkdir(target, 0700))
				requireFixtureOK(t, os.Symlink(target, dir))
			}
			before := startTree(t, root)
			err := Prepare(t.Context(), root, a.InstallationID)
			if err == nil || (err == localcell.ErrServiceOwnershipConflict) != foreign ||
				errors.Is(err, trust.ReasonInstallationBusy) || errors.Is(err, trust.ReasonInstallationInvalid) ||
				!maps.Equal(before, startTree(t, root)) {
				t.Fatalf("unexpected refusal or tree change: %v", err)
			}
			if !foreign && (errors.Is(err, localcell.ErrServiceOwnershipConflict) || errors.Is(err, localcell.ErrLocked)) {
				t.Fatalf("unusable service directory was classified as ownership conflict or lock: %v", err)
			}
		})
	}
}

type preparationCountContext struct {
	context.Context
	onErr func()
}

func (ctx preparationCountContext) Err() error {
	ctx.onErr()
	return ctx.Context.Err()
}

func TestPrepareBindingRevalidates(t *testing.T) {
	root, a, _ := bindingFixture(t, true)
	dir := filepath.Join(root, "service")
	count := 0
	countBeforeDir := func() {
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			count++
		}
	}
	requireFixtureOK(t, Prepare(preparationCountContext{t.Context(), countBeforeDir}, root, a.InstallationID))
	root, a, _ = bindingFixture(t, true)
	at := count - 2
	calls := 0
	lock := filepath.Join(root, ".service-host.lock")
	before := startTree(t, root)
	replace := func() {
		calls++
		if calls == at {
			requireFixtureOK(t, os.Rename(lock, lock+".old"))
			requireFixtureOK(t, os.WriteFile(lock, nil, 0600))
		}
	}
	if err := Prepare(preparationCountContext{t.Context(), replace}, root, a.InstallationID); err != lockfile.ErrUnsafe {
		t.Fatalf("preparation did not revalidate the host lock: %v", err)
	}
	delete(before, lock)
	after := startTree(t, root)
	delete(after, lock)
	delete(after, lock+".old")
	if !maps.Equal(before, after) {
		t.Fatal("unsafe lock reached the binding write")
	}
}

func TestPrepareBindingDescribed(t *testing.T) {
	for _, name := range []string{"missing", "other", "damaged", "link", "precut_missing", "precut_other", "descriptor_damaged", "descriptor_link", "entry_missing", "precut_no_entry", "fenced"} {
		t.Run(name, func(t *testing.T) {
			root, a, cell := preparedHost(t)
			d, err := cell.ServiceDescriptor()
			requireFixtureOK(t, err)
			path := filepath.Join(root, "service", servicebinding.FileName)
			descriptor := filepath.Join(root, "service", "descriptor.json")
			switch name {
			case "missing", "precut_missing", "descriptor_link", "precut_no_entry":
				requireFixtureOK(t, os.Remove(path))
			case "other", "precut_other":
				record := bindingAt(t, filepath.Dir(path))
				record.Generation = otherBindingGeneration
				writePreparationFixture(t, path, record)
			case "damaged":
				requireFixtureOK(t, os.WriteFile(path, []byte("{"), 0600))
			case "link":
				requireFixtureOK(t, os.Remove(path))
				requireFixtureOK(t, os.Symlink("missing", path))
			case "entry_missing":
				requireFixtureOK(t, os.Remove(EntryPath(root)))
			case "fenced":
				writePreparationFence(t, root, "valid")
			case "descriptor_damaged":
				requireFixtureOK(t, os.WriteFile(descriptor, []byte("{"), 0600))
			}
			var want error
			switch name {
			case "precut_missing", "precut_other", "precut_no_entry":
				if name == "precut_no_entry" {
					requireFixtureOK(t, os.Remove(EntryPath(root)))
				}
				d.Payload.Host, d.Payload.Generation = a.Host, a.Generation
				raw, err := json.Marshal(d)
				requireFixtureOK(t, err)
				requireFixtureOK(t, os.WriteFile(descriptor, raw, 0600))
				want = localcell.ErrServiceOwnershipConflict
			case "descriptor_link":
				requireFixtureOK(t, os.Remove(descriptor))
				requireFixtureOK(t, os.Symlink("missing", descriptor))
			}
			before := startTree(t, root)
			err = Prepare(t.Context(), root, a.InstallationID)
			switch name {
			case "descriptor_link", "descriptor_damaged":
				if err == nil {
					t.Fatal("unusable descriptor allowed preparation")
				}
			default:
				if err != want {
					t.Fatalf("descriptor preparation gave %v, want %v", err, want)
				}
			}
			if !maps.Equal(before, startTree(t, root)) {
				t.Fatal("preparation touched an existing descriptor or its binding")
			}
		})
	}
}

func writePreparationFence(t *testing.T, root, kind string) {
	t.Helper()
	dir := filepath.Join(root, "journal")
	requireFixtureOK(t, os.MkdirAll(dir, 0700))
	path := filepath.Join(dir, "maintenance.json")
	raw := []byte(`{"generation":1,"operation_id":"update-test","since":"2026-11-10T00:00:00Z"}`)
	if kind == "damaged" {
		raw = []byte("{")
	}
	requireFixtureOK(t, os.WriteFile(path, raw, 0600))
	if kind == "mode" {
		requireFixtureOK(t, os.Chmod(path, 0644))
	}
}

func TestPrepareBindingFence(t *testing.T) {
	for _, entry := range []bool{true, false} {
		for _, kind := range []string{"valid", "damaged", "mode", "runtime"} {
			t.Run(map[bool]string{true: "entry", false: "no_entry"}[entry]+"/"+kind, func(t *testing.T) {
				root, a, _ := bindingFixture(t, entry)
				writePreparationFence(t, root, kind)
				if kind == "runtime" {
					t.Setenv("WITSELF_RUNTIME", "hosted")
				}
				before := startTree(t, root)
				err := Prepare(t.Context(), root, a.InstallationID)
				if kind == "runtime" {
					if err == nil || err.Error() != "service_local_runtime_required" {
						t.Fatal("preparation did not check the runtime first")
					}
				} else if localcell.ClassifyCheckpointFailure(err).Class != "local_maintenance_fence_active" {
					t.Fatalf("preparation did not check the fence first: %v", err)
				}
				if !maps.Equal(before, startTree(t, root)) {
					t.Fatal("fence refusal changed the tree")
				}
			})
		}
	}
}

func TestPrepareBindingRequiresEntry(t *testing.T) {
	for _, name := range []string{"missing_dir", "empty_dir", "right", "foreign", "temporary"} {
		t.Run(name, func(t *testing.T) {
			root, a, record := bindingFixture(t, false)
			dir := filepath.Join(root, "service")
			path := filepath.Join(dir, servicebinding.FileName)
			switch name {
			case "empty_dir", "right", "foreign":
				requireFixtureOK(t, os.Mkdir(dir, 0700))
			case "temporary":
				requireFixtureOK(t, os.Symlink("payload/"+a.Generation+"/service_host/service_host/witself-service-host", filepath.Join(root, ".witself-service-host.next")))
			}
			switch name {
			case "right":
				writePreparationFixture(t, path, record)
			case "foreign":
				requireFixtureOK(t, os.Symlink("missing", path))
			}
			before := startTree(t, root)
			if err := Prepare(t.Context(), root, a.InstallationID); err != localcell.ErrServiceOwnershipConflict {
				t.Fatalf("missing entry gave %v, want service conflict", err)
			}
			if !maps.Equal(before, startTree(t, root)) {
				t.Fatal("missing entry did not prevent writes, including the owner lock")
			}
			guard, err := lockfile.AcquireExisting(t.Context(), root, ".service-host.lock")
			requireFixtureOK(t, err)
			requireFixtureOK(t, guard.Close())
		})
	}
}

func TestPrepareBindingEntryExistence(t *testing.T) {
	for _, name := range []string{"dangling", "stale", "folder", "file"} {
		t.Run(name, func(t *testing.T) {
			root, a, want := bindingFixture(t, false)
			entry := EntryPath(root)
			switch name {
			case "dangling":
				requireFixtureOK(t, os.Symlink("missing", entry))
			case "stale":
				requireFixtureOK(t, os.Symlink("payload/"+otherBindingGeneration+"/service_host/service_host/witself-service-host", entry))
			case "folder":
				requireFixtureOK(t, os.Mkdir(entry, 0700))
			case "file":
				requireFixtureOK(t, os.WriteFile(entry, []byte("fixture"), 0600))
			}
			before := startTree(t, root)[entry]
			requireFixtureOK(t, Prepare(t.Context(), root, a.InstallationID))
			if startTree(t, root)[entry] != before || bindingAt(t, filepath.Join(root, "service")) != want {
				t.Fatal("preparation changed the entry or selected from it")
			}
			requireStoppedPreparation(t, root, a.InstallationID, 1, want)
		})
	}
}

func TestPrepareBindingInterrupted(t *testing.T) {
	for _, point := range []string{"write", "rename", "sync", "published"} {
		t.Run(point, func(t *testing.T) {
			root, a, want := bindingFixture(t, true)
			dir := filepath.Join(root, "service")
			path := filepath.Join(dir, servicebinding.FileName)
			before := startTree(t, root)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			stop := errors.New("binding writer interruption")
			err := prepareObservedGeneration(ctx, root, a.InstallationID, a.Generation, func(step string) error {
				if step != point {
					return nil
				}
				if step == "published" {
					cancel()
					return nil
				}
				return stop
			})
			if point == "published" {
				stop = context.Canceled
			}
			if !errors.Is(err, stop) {
				t.Fatalf("could not interrupt publication: %v", err)
			}
			var names []string
			for name := range startTree(t, root) {
				if _, existed := before[name]; !existed {
					relative, err := filepath.Rel(root, name)
					requireFixtureOK(t, err)
					names = append(names, relative)
				}
			}
			slices.Sort(names)
			wantNames := []string{"service"}
			if point == "sync" || point == "published" {
				wantNames = append(wantNames, filepath.Join("service", servicebinding.FileName))
			}
			if !slices.Equal(names, wantNames) {
				t.Fatalf("interrupted publication left new names %v, want %v", names, wantNames)
			}
			for _, name := range []string{"descriptor.json", "control.secret"} {
				if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("preparation wrote the secret or descriptor ahead of the binding")
				}
			}
			old, err := os.Stat(path)
			if point == "write" || point == "rename" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("binding became visible before rename")
				}
			} else if err != nil || bindingAt(t, dir) != want {
				t.Fatal("binding was missing after rename")
			}
			if files, err := os.ReadDir(dir); err != nil || len(files) > 1 {
				t.Fatal("interrupted write left unexpected files")
			}
			requireFixtureOK(t, Prepare(t.Context(), root, a.InstallationID))
			if bindingAt(t, dir) != want {
				t.Fatal("second preparation did not settle the record")
			}
			requireStoppedPreparation(t, root, a.InstallationID, 1, want)
			if old != nil {
				info, err := os.Stat(path)
				requireFixtureOK(t, err)
				if statInode(old) != statInode(info) {
					t.Fatal("second preparation replaced the settled record")
				}
			}
		})
	}
	t.Run("owner_lock", func(t *testing.T) {
		root, a, _ := preparedHost(t)
		want := preparationPair(t, root, a.Generation)
		dir := filepath.Join(root, "service")
		requireFixtureOK(t, os.RemoveAll(dir))
		lock, err := lockfile.AcquireExisting(t.Context(), root, ".owner.lock")
		requireFixtureOK(t, err)
		defer func() { _ = lock.Close() }()
		if err := Prepare(t.Context(), root, a.InstallationID); !errors.Is(err, localcell.ErrLocked) {
			t.Fatalf("owner lock did not refuse the descriptor: %v", err)
		}
		for _, name := range []string{"descriptor.json", "control.secret"} {
			if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("held owner lock did not prevent publication of %s", name)
			}
		}
		path := filepath.Join(dir, servicebinding.FileName)
		old, err := os.Stat(path)
		requireFixtureOK(t, err)
		requireFixtureOK(t, lock.Close())
		requireFixtureOK(t, Prepare(t.Context(), root, a.InstallationID))
		requireStoppedPreparation(t, root, a.InstallationID, 1, want)
		next, err := os.Stat(path)
		requireFixtureOK(t, err)
		if statInode(old) != statInode(next) {
			t.Fatal("second preparation replaced the settled record")
		}
	})
	for _, name := range []string{"cut_transition", "old_transition"} {
		t.Run(name, func(t *testing.T) {
			root, a, cell := preparedHost(t)
			d, err := cell.ServiceDescriptor()
			requireFixtureOK(t, err)
			dir := filepath.Join(root, "service")
			descriptor := filepath.Join(dir, "descriptor.json")
			path := filepath.Join(dir, servicebinding.FileName)
			want := preparationPair(t, root, a.Generation)
			before, err := os.ReadFile(path)
			requireFixtureOK(t, err)
			if name == "old_transition" {
				d.Payload.Host, d.Payload.Generation = a.Host, a.Generation
				requireFixtureOK(t, os.Remove(path))
			}
			transition := filepath.Join(dir, "transition.json")
			raw, err := json.Marshal(d)
			requireFixtureOK(t, err)
			requireFixtureOK(t, os.WriteFile(transition, raw, 0600))
			requireFixtureOK(t, os.Remove(descriptor))
			requireFixtureOK(t, Prepare(t.Context(), root, a.InstallationID))
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) || bindingAt(t, dir) != want {
				t.Fatal("interrupted descriptor publication lost the binding")
			}
			fresh, err := cell.ServiceDescriptor()
			if err != nil || fresh.Payload.Host != EntryPath(root) {
				t.Fatal("interrupted preparation did not produce a cut descriptor")
			}
			if _, err := os.Lstat(transition); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("interrupted preparation left the transition")
			}
			requireStoppedPreparation(t, root, a.InstallationID, 1, want)
		})
	}
}

func TestPrepareBindingTwoSwitches(t *testing.T) {
	root, a, cell := preparedHost(t)
	oldPair := preparationPair(t, root, a.Generation)
	dir := filepath.Join(root, "service")
	descriptor := filepath.Join(dir, "descriptor.json")
	before := startTree(t, root)
	first, err := trust.LoadGeneration(root, a.Generation)
	requireFixtureOK(t, err)
	set, err := trust.ParseComponentSet(first.Document)
	requireFixtureOK(t, err)
	snapshot, err := trust.ReadInstallationTrust(root)
	requireFixtureOK(t, err)
	state := trust.NewMemoryState()
	requireFixtureOK(t, state.Update(func(value *trust.StateSnapshot) error { *value = snapshot; return nil }))
	clock := trust.Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	verifier := trust.NewVerifier(trust.Options{Roots: first.Roots, State: state, OS: first.OS, Arch: first.Arch, Clock: clock})
	platform := &set.Platforms[0]
	archives := make(map[string]string)
	for i := range platform.Components {
		component := &platform.Components[i]
		path := filepath.Join(t.TempDir(), component.Role+".zip")
		writeMappingArchive(t, path, component.Inventory)
		component.Archive, component.Inventory, err = trust.InspectArchive(t.Context(), path, "zip")
		requireFixtureOK(t, err)
		archives[component.Role] = path
	}
	active := first.Name
	activePair := localcell.ServiceBindingPair{Generation: oldPair.Generation, ActivationRevision: oldPair.ActivationRevision}
	for i := range 2 {
		set.ReleaseSequence++
		set.ReleaseTag = fmt.Sprintf("v1.3.%d", set.ReleaseSequence)
		document, err := json.Marshal(set)
		requireFixtureOK(t, err)
		signed, err := trust.ParseComponentSet(document)
		requireFixtureOK(t, err)
		components := signed.Platforms[0].Components
		envelope, err := trust.SignDocument(document, set.Kind, mappingKey(t, "release-1"))
		requireFixtureOK(t, err)
		if out := verifier.AcceptSet(document, envelope, components); !out.Accepted {
			t.Fatalf("fixture successor acceptance was refused: %s", out.Reason)
		}
		generation, err := trust.StageGeneration(t.Context(), verifier, state, trust.VerifiedSet{Document: document, Envelope: envelope}, components, archives, root)
		requireFixtureOK(t, err)
		_, _, err = trust.Activate(t.Context(), root, generation.Name, clock)
		requireFixtureOK(t, err)
		active = generation.Name
		journal, err := trust.InspectHandoff(t.Context(), root)
		requireFixtureOK(t, err)
		if i == 1 {
			// Refresh the receipt to separate the journal revision from either pair.
			_, _, err := trust.Activate(t.Context(), root, active, clock)
			requireFixtureOK(t, err)
		}
		start, err := Open(t.Context(), root, active, HostExecutable(root, active))
		requireFixtureOK(t, err)
		t.Cleanup(func() { _ = start.Close() })
		want := localcell.ServiceBindingPair{Generation: active, ActivationRevision: journal.Generations[active].Revision}
		if start.Pair != want || start.Predecessor != activePair {
			t.Fatal("host open lost either activation row revision after the switch")
		}
		activePair = start.Pair
		if i == 1 {
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			admitted, err := cell.RunAdmitted(ctx, start.Guard, start.Admission, start.Entry, start.Pair, start.Predecessor)
			cancel()
			if admitted || !errors.Is(err, localcell.ErrServiceOwnershipConflict) {
				t.Fatal("the second switch still accepted a binding two generations behind")
			}
		}
		requireFixtureOK(t, start.Close())
	}
	requireFixtureOK(t, Prepare(t.Context(), root, a.InstallationID))
	path := filepath.Join(dir, servicebinding.FileName)
	after := startTree(t, root)
	if after[descriptor] != before[descriptor] || after[path] != before[path] || after[EntryPath(root)] != before[EntryPath(root)] {
		t.Fatal("host open or preparation rewrote the descriptor, entry or binding after the switches")
	}
	if d, err := cell.ServiceDescriptor(); err != nil || d.Payload.Host != EntryPath(root) {
		t.Fatal("cut descriptor did not survive the switches")
	}
	requireStoppedPreparation(t, root, a.InstallationID, 1, oldPair)
	stale := bindingAt(t, dir)
	republished, err := trust.Republish(t.Context(), root, a.InstallationID, func(context.Context) error { return nil })
	requireFixtureOK(t, err)
	settled := bindingAt(t, dir)
	entry, err := os.Readlink(EntryPath(root))
	requireFixtureOK(t, err)
	wantEntry, err := filepath.Rel(root, HostExecutable(root, active))
	requireFixtureOK(t, err)
	if !republished.Written || !republished.BindingWritten || entry != wantEntry ||
		settled.Generation != activePair.Generation || settled.ActivationRevision != activePair.ActivationRevision {
		t.Fatal("stopped republication did not advance both projections after the switches")
	}

	requireFixtureOK(t, os.Remove(descriptor))
	stale.Revision = 7
	writePreparationFixture(t, path, stale)
	journal, err := trust.InspectHandoff(t.Context(), root)
	requireFixtureOK(t, err)
	requireFixtureOK(t, Prepare(t.Context(), root, a.InstallationID))
	want := servicebinding.Record{Generation: active, ActivationRevision: journal.Generations[active].Revision, Revision: 8}
	if bindingAt(t, dir) != want {
		t.Fatal("preparation without a descriptor did not replace the stale pair")
	}
	requireStoppedPreparation(t, root, a.InstallationID, 1, want)
}
