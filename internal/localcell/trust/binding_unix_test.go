//go:build linux || darwin

package trust

import (
	"bytes"
	"context"
	"errors"
	"go/ast"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
)

const (
	bindingTestDescriptorName = "descriptor.json"
	bindingTestStaleRevision  = 4
	bindingTestStale          = `{"version":1,"generation":"stable-9-0123456789abcdef","activation_revision":7,"record_revision":4}`
)

var bindingTestSteps = recordSteps(servicebinding.FileName)

// bindingTestPut writes one private file of the service folder and makes the
// folder when it is missing.
func bindingTestPut(t *testing.T, root, name, content string) {
	t.Helper()
	dir := filepath.Join(root, "service")
	requireInstallationPublishFixture(t, os.MkdirAll(dir, 0700))
	requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0600))
}

func bindingTestPath(root string) string {
	return filepath.Join(root, "service", servicebinding.FileName)
}

func bindingTestRaw(t *testing.T, root string) string {
	t.Helper()
	raw, err := os.ReadFile(bindingTestPath(root))
	requireInstallationPublishFixture(t, err)
	return string(raw)
}

func bindingTestSetSticky(t *testing.T, path string) {
	t.Helper()
	const mode = 0600 | os.ModeSticky
	requireInstallationPublishFixture(t, os.Chmod(path, mode))
	info, err := os.Lstat(path)
	requireInstallationPublishFixture(t, err)
	if info.Mode() != mode {
		t.Fatalf("sticky binding fixture has mode %v after chmod, want %v", info.Mode(), mode)
	}
}

func bindingTestEncode(t *testing.T, record servicebinding.Record) string {
	t.Helper()
	raw, ok := servicebinding.Encode(record)
	if !ok {
		t.Fatal("the fixture's record cannot be written")
	}
	return string(raw)
}

// bindingTestIs requires a private file with exactly this record.
func bindingTestIs(t *testing.T, root string, want servicebinding.Record) {
	t.Helper()
	info, err := os.Lstat(bindingTestPath(root))
	requireInstallationPublishFixture(t, err)
	if info.Mode() != 0600 {
		t.Fatalf("the record has the mode %v", info.Mode())
	}
	if raw := bindingTestRaw(t, root); raw != bindingTestEncode(t, want) {
		t.Fatalf("the record is %q, want %+v", raw, want)
	}
}

// bindingTestPair is the record that a new one for the activated generation is.
func bindingTestPair(t *testing.T, root string) servicebinding.Record {
	t.Helper()
	for name, row := range claimJournal(t, root).Generations {
		if row.State == "activated" {
			return servicebinding.Record{Generation: name, ActivationRevision: row.Revision, Revision: 1}
		}
	}
	t.Fatal("the fixture has no activated generation")
	return servicebinding.Record{}
}

// bindingTestCell is an activated root. A row gives the entry and the service
// folder their state with reset, so rows that share a root begin alike.
type bindingTestCell struct {
	root, text string
	pair       servicebinding.Record
}

func newBindingTestCell(t *testing.T) bindingTestCell {
	t.Helper()
	root, text := entryTestActivated(t)
	return bindingTestCell{root, text, bindingTestPair(t, root)}
}

// The three states of the entry that a row chooses from.
const (
	entryRight   = "right"
	entryMissing = "missing"
	entryStale   = "stale"
)

// reset makes the service folder new with a record and a descriptor. An empty
// content leaves the file out.
func (c bindingTestCell) reset(t *testing.T, entry, record, descriptor string) {
	t.Helper()
	dir := filepath.Join(c.root, "service")
	if err := os.Chmod(dir, 0700); err != nil && !errors.Is(err, os.ErrNotExist) {
		requireInstallationPublishFixture(t, err)
	}
	for _, path := range []string{dir, filepath.Join(c.root, installationEntryName), filepath.Join(c.root, installationEntryTemporary)} {
		requireInstallationPublishFixture(t, os.RemoveAll(path))
	}
	requireInstallationPublishFixture(t, os.Mkdir(dir, 0700))
	switch entry {
	case entryRight:
		entryTestLink(t, c.root, installationEntryName, c.text)
	case entryStale:
		entryTestLink(t, c.root, installationEntryName, entryTestLeftover)
	}
	if record != "" {
		bindingTestPut(t, c.root, servicebinding.FileName, record)
	}
	if descriptor != "" {
		bindingTestPut(t, c.root, bindingTestDescriptorName, descriptor)
	}
}

// chmod gives a name below the root another mode until the row ends.
func (c bindingTestCell) chmod(t *testing.T, name string, mode os.FileMode) {
	t.Helper()
	path := filepath.Join(c.root, name)
	info, err := os.Lstat(path)
	requireInstallationPublishFixture(t, err)
	requireInstallationPublishFixture(t, os.Chmod(path, mode))
	t.Cleanup(func() { _ = os.Chmod(path, info.Mode()) })
}

func (c bindingTestCell) advanced() servicebinding.Record {
	record := c.pair
	record.Revision = bindingTestStaleRevision + 1
	return record
}

func bindingTestDescriptor(adapter, generation, host string) string {
	return `{` + adapter + `"payload":{"generation":` + strconv.Quote(generation) + `,"host":` + strconv.Quote(host) + `,"args":[]}}`
}

const bindingTestSystemd = `"adapter":"systemd-user",`

// cut is the entry descriptor with the placeholder that this build writes at
// first preparation.
func (c bindingTestCell) cut() string {
	return bindingTestDescriptor(bindingTestSystemd, testInstallationID+"-1", filepath.Join(c.root, installationEntryName))
}

// member is the descriptor that the preceding build writes with the staged
// member's path and generation.
func (c bindingTestCell) member() string {
	return bindingTestDescriptor(bindingTestSystemd, c.pair.Generation, filepath.Join(c.root, filepath.FromSlash(c.text)))
}

// plain lists the descriptors that do not name the entry as systemd's host.
func (c bindingTestCell) plain() map[string]string {
	entry := filepath.Join(c.root, installationEntryName)
	descriptor := func(adapter, host string) string { return bindingTestDescriptor(adapter, c.pair.Generation, host) }
	return map[string]string{
		"none":                "",
		"member":              c.member(),
		"foreground":          descriptor(`"adapter":"foreground",`, entry),
		"launchd":             descriptor(`"adapter":"launchd-agent",`, entry),
		"windows":             descriptor(`"adapter":"windows-logon-task",`, entry),
		"unknown_adapter":     descriptor(`"adapter":"systemd",`, entry),
		"no_adapter":          descriptor("", entry),
		"adapter_number":      descriptor(`"adapter":7,`, entry),
		"host_trailing_slash": descriptor(bindingTestSystemd, entry+"/"),
		"host_relative":       descriptor(bindingTestSystemd, installationEntryName),
		"host_other_root":     descriptor(bindingTestSystemd, filepath.Join(c.root+"-other", installationEntryName)),
		"host_not_clean":      descriptor(bindingTestSystemd, c.root+"/./"+installationEntryName),
		"no_json":             "{",
		"payload_list":        `{"adapter":"systemd-user","payload":["` + entry + `"]}`,
		"blank_generation":    `{"adapter":"systemd-user","payload":{"generation":" ","host":` + strconv.Quote(entry) + `}}`,
	}
}

// bindingTestRun runs the step of Republish in a session of its own and gives
// both answers to the function that Republish ends with.
func bindingTestRun(ctx context.Context, t *testing.T, root string, at func(string)) (steps []string, got RepublishResult, err error) {
	t.Helper()
	steps, err = entryTestSteps(t, root, at, func(s *writerSession) (err error) {
		got, err = republishInstallationEntry(ctx, s)
		return err
	})
	return steps, republishOutcome(got, err), err
}

func bindingTestRequire(t *testing.T, got RepublishResult, err error, want RepublishResult, reason error) {
	t.Helper()
	if err != reason {
		t.Fatalf("the republication gave %v, want %v", err, reason)
	}
	if got != want {
		t.Fatalf("the result is %+v, want %+v", got, want)
	}
}

// bindingTestOnly requires a tree that differs from the snapshot in exactly the
// given names. Some file systems count a folder's names as its links.
func bindingTestOnly(t *testing.T, root string, before map[string]installationEntry, want ...string) {
	t.Helper()
	after := installationSnapshot(t, root)
	for _, tree := range []map[string]installationEntry{before, after} {
		for name, entry := range tree {
			if entry.mode.IsDir() {
				entry.links = 0
				tree[name] = entry
			}
		}
	}
	names := maps.Clone(before)
	maps.Copy(names, after)
	var changed []string
	for name := range names {
		if before[name] != after[name] {
			changed = append(changed, name)
		}
	}
	slices.Sort(changed)
	slices.Sort(want)
	if !slices.Equal(changed, want) {
		t.Fatalf("the republication changed %q, want %q", changed, want)
	}
}

// bindingTestLeftover says whether a name below the root is a temporary file of
// a write in the service folder.
func bindingTestLeftover(name string) bool {
	return strings.HasPrefix(name, "service/.handoff-tmp-")
}

// bindingTestTimes is every name below the root with its identity and its times.
func bindingTestTimes(t *testing.T, root string) map[string][3]any {
	t.Helper()
	found := map[string][3]any{}
	requireInstallationPublishFixture(t, filepath.WalkDir(root, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name, err := filepath.Rel(root, path)
		stat := entryTestStat(t, root, name)
		found[name] = [3]any{stat.Ino, stat.Mtim, stat.Ctim}
		return err
	}))
	return found
}

// bindingTestContext makes one change at the first look at it after a row has
// given it one. It is never cancelled.
type bindingTestContext struct {
	context.Context
	change func()
}

func (c *bindingTestContext) Err() error {
	if change := c.change; change != nil {
		c.change = nil
		change()
	}
	return nil
}

func TestServiceBindingRepublish(t *testing.T) {
	const entry, record = "witself-service-host", "service/binding.json"
	entrySteps := []string{"entry link", "entry rename", "entry sync"}
	bound := func(result RepublishResult) RepublishResult {
		result.BindingWritten, result.BindingMayHaveWritten, result.BindingDue = true, true, true
		return result
	}
	refused := func(result RepublishResult) RepublishResult {
		result.BindingRefused = true
		return result
	}
	right := RepublishResult{Right: true}
	// What the entry's own step answers and changes, by the entry before it.
	entries := []struct {
		name    string
		result  RepublishResult
		steps   []string
		changed []string
	}{
		{entryRight, right, nil, nil},
		{entryMissing, RepublishResult{Written: true, MayHaveWritten: true}, entrySteps, []string{entry}},
		{entryStale, RepublishResult{Written: true, MayHaveWritten: true}, entrySteps, []string{entry}},
	}
	c := newBindingTestCell(t)
	run := func(t *testing.T, want RepublishResult, reason error, steps []string, changed ...string) {
		t.Helper()
		before := installationSnapshot(t, c.root)
		got, result, err := bindingTestRun(t.Context(), t, c.root, nil)
		bindingTestRequire(t, result, err, want, reason)
		if !slices.Equal(got, steps) {
			t.Fatalf("the republication announced %q, want %q", got, steps)
		}
		bindingTestOnly(t, c.root, before, changed...)
	}

	for _, e := range entries[:2] {
		t.Run("B1/"+e.name, func(t *testing.T) {
			c.reset(t, e.name, "", "")
			requireInstallationPublishFixture(t, os.Remove(filepath.Join(c.root, "service")))
			run(t, e.result, nil, e.steps, e.changed...)
			if _, err := os.Lstat(filepath.Join(c.root, "service")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("the republication made the service folder")
			}
		})
	}
	for row, damaged := range map[string]string{"B2": "", "B3": "{"} {
		for name, descriptor := range c.plain() {
			for _, e := range entries[:2] {
				t.Run(row+"/"+name+"/"+e.name, func(t *testing.T) {
					c.reset(t, e.name, damaged, descriptor)
					run(t, e.result, nil, e.steps, e.changed...)
				})
			}
		}
	}
	t.Run("B4", func(t *testing.T) {
		c.reset(t, entryRight, "", c.cut())
		if enrolled, err := serviceNamesEntry(c.root); err != nil || !enrolled {
			t.Fatalf("the first-preparation placeholder did not identify the entry descriptor: %v", err)
		}
		run(t, bound(right), nil, bindingTestSteps, record)
		bindingTestIs(t, c.root, c.pair)
	})
	good := bindingTestEncode(t, c.pair)
	for name, damaged := range map[string]string{
		"empty": "", "cut": good[:len(good)-1], "version": strings.Replace(good, `"version":1`, `"version":2`, 1),
		"unknown_member": strings.Replace(good, "{", `{"other":1,`, 1),
		"over_the_limit": good + strings.Repeat(" ", servicebinding.MaxBytes+1-len(good)),
		"sparse":         "sparse",
	} {
		t.Run("B5/"+name, func(t *testing.T) {
			c.reset(t, entryRight, "", c.cut())
			bindingTestPut(t, c.root, servicebinding.FileName, damaged)
			if name == "sparse" {
				requireInstallationPublishFixture(t, os.Truncate(bindingTestPath(c.root), maxStateBytes+1))
			}
			run(t, bound(right), nil, bindingTestSteps, record)
			bindingTestIs(t, c.root, c.pair)
		})
	}

	greatest := func(record servicebinding.Record) string {
		record.Revision = ^uint64(0)
		return bindingTestEncode(t, record)
	}
	other := servicebinding.Record{Generation: "stable-9-0123456789abcdef", ActivationRevision: 7}
	t.Run("B5b/cut", func(t *testing.T) {
		c.reset(t, entryRight, greatest(other), c.cut())
		run(t, bound(right), nil, bindingTestSteps, record)
		bindingTestIs(t, c.root, c.pair)
	})
	for name, descriptor := range map[string]string{"member": c.member(), "none": ""} {
		t.Run("B5b/"+name, func(t *testing.T) {
			c.reset(t, entryRight, greatest(other), descriptor)
			run(t, right, nil, nil)
		})
	}
	t.Run("B5b/right", func(t *testing.T) {
		c.reset(t, entryRight, greatest(c.pair), c.cut())
		run(t, RepublishResult{Right: true, BindingRight: true}, nil, nil)
	})

	descriptors := map[string]string{"none": "", "member": c.member(), "cut": c.cut()}
	again := c.pair
	again.ActivationRevision, again.Revision = c.pair.ActivationRevision+1, bindingTestStaleRevision
	for row, stale := range map[string]string{"B6": bindingTestStale, "B7": bindingTestEncode(t, again)} {
		for name, descriptor := range descriptors {
			t.Run(row+"/"+name, func(t *testing.T) {
				c.reset(t, entryRight, stale, descriptor)
				run(t, bound(right), nil, bindingTestSteps, record)
				bindingTestIs(t, c.root, c.advanced())
			})
		}
	}
	for name, descriptor := range descriptors {
		t.Run("B8/"+name, func(t *testing.T) {
			c.reset(t, entryRight, bindingTestEncode(t, c.advanced()), descriptor)
			before := bindingTestTimes(t, c.root)
			run(t, RepublishResult{Right: true, BindingRight: true}, nil, nil)
			if !maps.Equal(before, bindingTestTimes(t, c.root)) {
				t.Fatal("a settled installation was written")
			}
		})
	}
	// The greatest size of a record is no damage: 4096 bytes, one less than the
	// file of B5 that is over the limit.
	t.Run("B8b", func(t *testing.T) {
		c.reset(t, entryRight, good+strings.Repeat(" ", 4096-len(good)), c.cut())
		run(t, RepublishResult{Right: true, BindingRight: true}, nil, nil)
	})
	for _, e := range entries[1:] {
		t.Run("B9/"+e.name, func(t *testing.T) {
			c.reset(t, e.name, bindingTestStale, "")
			run(t, bound(e.result), nil, slices.Concat(entrySteps, bindingTestSteps), entry, record)
			bindingTestIs(t, c.root, c.advanced())
			if text, _ := entryTestLeaf(t, c.root, entry); text != c.text {
				t.Fatal("the entry does not name the activated generation")
			}
		})
	}
	t.Run("B10", func(t *testing.T) {
		f, a, _ := claimFixture(t)
		journal := claimJournal(t, f.root)
		pair := bindingTestPair(t, f.root)
		if pair.Generation != a.Name || journal.Revision <= pair.ActivationRevision {
			t.Fatal("the fixture's journal is not ahead of the activated row")
		}
		bindingTestPut(t, f.root, servicebinding.FileName, bindingTestStale)
		before := installationSnapshot(t, f.root)
		steps, got, err := bindingTestRun(t.Context(), t, f.root, nil)
		bindingTestRequire(t, got, err, bound(entries[1].result), nil)
		if !slices.Equal(steps, slices.Concat(entrySteps, bindingTestSteps)) {
			t.Fatalf("the republication announced %q", steps)
		}
		bindingTestOnly(t, f.root, before, entry, record)
		pair.Revision = bindingTestStaleRevision + 1
		bindingTestIs(t, f.root, pair)
		if text, _ := entryTestLeaf(t, f.root, entry); text != installationEntryText(a.Name, a.Host) {
			t.Fatal("the entry does not name the activated generation")
		}
	})
	t.Run("B11", func(t *testing.T) {
		f := payloadInput(t)
		var first servicebinding.Record
		for sequence := uint64(1); sequence <= 3; sequence++ {
			if sequence != 1 {
				f = payloadNext(t, f, sequence)
			}
			g, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, f.root)
			requireInstallationPublishFixture(t, err)
			_, _, err = Activate(t.Context(), f.root, g.Name, f.clock)
			requireInstallationPublishFixture(t, err)
			if sequence == 1 {
				first = bindingTestPair(t, f.root)
			}
		}
		pair := bindingTestPair(t, f.root)
		if pair.ActivationRevision <= first.ActivationRevision+2 || len(claimJournal(t, f.root).Generations) != 3 {
			t.Fatal("the fixture is not two switches ahead")
		}
		bindingTestPut(t, f.root, servicebinding.FileName, bindingTestEncode(t, first))
		before := installationSnapshot(t, f.root)
		steps, got, err := bindingTestRun(t.Context(), t, f.root, nil)
		bindingTestRequire(t, got, err, bound(entries[1].result), nil)
		if !slices.Equal(steps, slices.Concat(entrySteps, bindingTestSteps)) {
			t.Fatalf("the republication announced %q", steps)
		}
		bindingTestOnly(t, f.root, before, entry, record)
		pair.Revision = 2
		bindingTestIs(t, f.root, pair)
	})

	// What is not this user's private file. The good record stands beside the
	// name, so a link to it that was followed would be right.
	path := bindingTestPath(c.root)
	foreign := map[string]func(*testing.T){
		"link": func(t *testing.T) {
			bindingTestPut(t, c.root, "other.json", good)
			requireInstallationPublishFixture(t, os.Symlink("other.json", path))
		},
		"link_to_nothing": func(t *testing.T) { requireInstallationPublishFixture(t, os.Symlink("absent.json", path)) },
		"folder":          func(t *testing.T) { requireInstallationPublishFixture(t, os.Mkdir(path, 0700)) },
		"pipe":            func(t *testing.T) { requireInstallationPublishFixture(t, unix.Mkfifo(path, 0600)) },
		"mode_0644": func(t *testing.T) {
			bindingTestPut(t, c.root, servicebinding.FileName, good)
			requireInstallationPublishFixture(t, os.Chmod(path, 0644))
		},
		"mode_0400": func(t *testing.T) {
			bindingTestPut(t, c.root, servicebinding.FileName, good)
			requireInstallationPublishFixture(t, os.Chmod(path, 0400))
		},
	}
	blocked := RepublishResult{Leaf: "binding.json"}
	for kind, put := range foreign {
		for _, e := range entries {
			t.Run("B12/"+kind+"/"+e.name, func(t *testing.T) {
				c.reset(t, e.name, "", c.cut())
				put(t)
				run(t, blocked, ReasonServiceBindingInvalid, nil)
			})
		}
	}
	for name, raw := range map[string]string{"right": good, "damaged": "{"} {
		t.Run("B12/sticky/"+name, func(t *testing.T) {
			c.reset(t, entryRight, raw, c.cut())
			bindingTestSetSticky(t, path)
			// The unchanged tree includes the binding's bytes, mode, and inode.
			run(t, blocked, ReasonServiceBindingInvalid, nil)
		})
	}
	t.Run("B13/entry_first", func(t *testing.T) {
		c.reset(t, entryMissing, "", "")
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(c.root, installationEntryName), nil, 0600))
		foreign["folder"](t)
		run(t, RepublishResult{Leaf: entryTestLeafEntry}, ReasonEntryInvalid, nil)
	})
	t.Run("B13/temporary_last", func(t *testing.T) {
		c.reset(t, entryMissing, "", "")
		requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(c.root, installationEntryTemporary), nil, 0600))
		foreign["folder"](t)
		run(t, blocked, ReasonServiceBindingInvalid, nil)
	})

	// A failed read is not repeated and is never an absence. The entry is not
	// restored then, and one that was right is still said to be right. The folder
	// is judged before the name in it, so a link there is not what refuses.
	for _, row := range []struct {
		name, record, descriptor, path string
		mode                           os.FileMode
		put                            func(*testing.T)
	}{
		{"B14/descriptor", "", c.cut(), "service/" + bindingTestDescriptorName, 0644, nil},
		{"B14/descriptor_damaged", "{", c.cut(), "service/" + bindingTestDescriptorName, 0644, nil},
		{"B14/descriptor_greatest", greatest(other), c.cut(), "service/" + bindingTestDescriptorName, 0644, nil},
		{"B14/folder_absent", "", "", "service", 0755, nil},
		{"B14/folder_stale", bindingTestStale, "", "service", 0755, nil},
		{"B14b/stale", bindingTestStale, "", "service", 0500, nil},
		{"B14b/absent", "", c.cut(), "service", 0500, nil},
		{"B14b/link", "", c.cut(), "service", 0500, foreign["link"]},
	} {
		for i, want := range []RepublishResult{refused(right), refused(RepublishResult{})} {
			t.Run(row.name+"/"+entries[i].name, func(t *testing.T) {
				c.reset(t, entries[i].name, row.record, row.descriptor)
				if row.put != nil {
					row.put(t)
				}
				c.chmod(t, row.path, row.mode)
				run(t, want, ReasonStateIO, nil)
			})
		}
	}
	t.Run("B15/right", func(t *testing.T) {
		c.reset(t, entryRight, good, c.cut())
		c.chmod(t, "service/"+bindingTestDescriptorName, 0644)
		run(t, RepublishResult{Right: true, BindingRight: true}, nil, nil)
	})
	t.Run("B15/stale", func(t *testing.T) {
		c.reset(t, entryRight, bindingTestStale, c.cut())
		c.chmod(t, "service/"+bindingTestDescriptorName, 0644)
		run(t, bound(right), nil, bindingTestSteps, record)
		bindingTestIs(t, c.root, c.advanced())
	})

	t.Run("B22", func(t *testing.T) {
		c.reset(t, entryMissing, bindingTestStale, "")
		before := installationSnapshot(t, c.root)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		steps, got, err := bindingTestRun(ctx, t, c.root, func(step string) {
			if step == "entry sync" {
				cancel()
			}
		})
		want := refused(entries[1].result)
		want.BindingDue = true
		bindingTestRequire(t, got, err, want, ReasonStateIO)
		if !slices.Equal(steps, entrySteps) {
			t.Fatalf("the cancelled republication announced %q", steps)
		}
		bindingTestOnly(t, c.root, before, entry)
		run(t, bound(right), nil, bindingTestSteps, record)
		bindingTestIs(t, c.root, c.advanced())
	})
	due := refused(right)
	due.BindingDue = true
	for _, row := range []struct {
		name, record string
		want         RepublishResult
		reason       error
	}{
		{"stale", bindingTestStale, due, ReasonStateIO},
		{"right", good, RepublishResult{Right: true, BindingRight: true}, nil},
		{"absent", "", right, nil},
	} {
		t.Run("B23/"+row.name, func(t *testing.T) {
			c.reset(t, entryRight, row.record, "")
			before := installationSnapshot(t, c.root)
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			steps, got, err := bindingTestRun(ctx, t, c.root, nil)
			bindingTestRequire(t, got, err, row.want, row.reason)
			if len(steps) != 0 {
				t.Fatalf("the cancelled republication announced %q", steps)
			}
			requireUnchangedInstallation(t, c.root, before)
		})
	}
	for _, at := range bindingTestSteps[:2] {
		t.Run("B24/"+at, func(t *testing.T) {
			c.reset(t, entryRight, bindingTestStale, "")
			before := installationSnapshot(t, c.root)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			steps, got, err := bindingTestRun(ctx, t, c.root, func(step string) {
				if step == at {
					cancel()
				}
			})
			bindingTestRequire(t, got, err, bound(right), nil)
			if ctx.Err() == nil || !slices.Equal(steps, bindingTestSteps) {
				t.Fatalf("the cancellation at %q left the steps %q", at, steps)
			}
			bindingTestOnly(t, c.root, before, record)
			bindingTestIs(t, c.root, c.advanced())
		})
	}
	for _, e := range entries[:2] {
		t.Run("B25/"+e.name, func(t *testing.T) {
			c.reset(t, e.name, bindingTestStale, "")
			before := installationSnapshot(t, c.root)
			var got RepublishResult
			err := withWriterSession(t.Context(), c.root, func(s *writerSession) error {
				var err error
				got, err = republishInstallationEntry(t.Context(), s)
				bindingTestRequire(t, got, err, bound(e.result), nil)
				requireInstallationPublishFixture(t, s.fences.guards[0].Close())
				return nil
			})
			want := RepublishResult{MayHaveWritten: e.result.MayHaveWritten, BindingMayHaveWritten: true, BindingDue: true}
			bindingTestRequire(t, republishOutcome(got, err), err, want, ReasonInstallationInvalid)
			bindingTestOnly(t, c.root, before, slices.Concat(e.changed, []string{record})...)
			bindingTestIs(t, c.root, c.advanced())
		})
	}
	t.Run("B28", func(t *testing.T) {
		c.reset(t, entryRight, bindingTestStale, "")
		bindingTestPut(t, c.root, ".handoff-tmp-1", "left")
		run(t, bound(right), nil, bindingTestSteps, record)
		bindingTestIs(t, c.root, c.advanced())
	})
}

// Every failure of the record's own step after the first look, and every refusal
// of the session during it.
func TestServiceBindingFailures(t *testing.T) {
	c := newBindingTestCell(t)
	path, dir := bindingTestPath(c.root), filepath.Join(c.root, "service")
	good := bindingTestEncode(t, c.pair)
	link := func(t *testing.T) {
		bindingTestPut(t, c.root, "other.json", good)
		requireInstallationPublishFixture(t, os.RemoveAll(path))
		requireInstallationPublishFixture(t, os.Symlink("other.json", path))
	}
	folder := func(t *testing.T) {
		requireInstallationPublishFixture(t, os.RemoveAll(path))
		requireInstallationPublishFixture(t, os.Mkdir(path, 0700))
	}
	// Both files exist until the rename, so they cannot share an inode.
	exchange := func(t *testing.T) {
		bindingTestPut(t, c.root, "other.json", good)
		requireInstallationPublishFixture(t, os.Rename(filepath.Join(dir, "other.json"), path))
	}
	mode := func(mode os.FileMode) func(*testing.T) {
		return func(t *testing.T) { requireInstallationPublishFixture(t, os.Chmod(dir, mode)) }
	}
	// The place of a change: a step, or one of these. The first is before the
	// second look, the other after it, at the step's one look at its context.
	const second, begun = "second look", "look at the context"
	type failure struct {
		name, at string
		change   func(*testing.T)
		reason   Reason
		want     RepublishResult // without the entry's half
	}
	blocked := RepublishResult{Leaf: "binding.json", BindingRefused: true}
	broken := RepublishResult{BindingDue: true, BindingMayHaveWritten: true, BindingRefused: true}
	failing := failure{"B19/fails", bindingTestSteps[0], mode(0500), ReasonServiceBindingWrite, broken}
	failures := []failure{
		{"B16/link", second, link, ReasonServiceBindingInvalid, blocked},
		{"B16/folder", second, folder, ReasonServiceBindingInvalid, blocked},
		{"B17", second, mode(0755), ReasonStateIO, RepublishResult{BindingRefused: true}},
		{"B18/temporary", bindingTestSteps[0], link, ReasonServiceBindingWrite, broken},
		{"B18/rename", bindingTestSteps[1], exchange, ReasonServiceBindingWrite, broken},
		failing,
		{"B19/refused", begun, mode(0500), ReasonStateIO, RepublishResult{BindingDue: true, BindingRefused: true}},
	}
	// attempt gives the answer, the announced steps, and the whole root as the
	// change left it.
	attempt := func(t *testing.T, f failure, entry string) (got RepublishResult, steps []string, changed map[string]installationEntry, err error) {
		t.Helper()
		c.reset(t, entry, bindingTestStale, "")
		t.Cleanup(func() { _ = os.Chmod(dir, 0700) })
		change := func() {
			f.change(t)
			changed = installationSnapshot(t, c.root)
		}
		ctx := &bindingTestContext{Context: t.Context()}
		if f.at == second && entry == entryRight {
			// Nothing announces itself between the looks over a right entry, so
			// the step gets the entry's answer from here.
			steps, err = entryTestSteps(t, c.root, nil, func(s *writerSession) (err error) {
				change()
				got, err = republishServiceBinding(ctx, s, c.pair.Generation, c.pair.ActivationRevision, RepublishResult{Right: true})
				return err
			})
			return republishOutcome(got, err), steps, changed, err
		}
		if f.at == begun && entry == entryRight {
			ctx.change = change
		}
		steps, got, err = bindingTestRun(ctx, t, c.root, func(step string) {
			switch {
			case f.at == step, f.at == second && step == "entry sync":
				change()
			case f.at == begun && step == "entry sync":
				ctx.change = change
			}
		})
		return got, steps, changed, err
	}
	for _, f := range failures {
		for _, entry := range []string{entryRight, entryMissing} {
			t.Run(f.name+"/"+entry, func(t *testing.T) {
				got, steps, changed, err := attempt(t, f, entry)
				want, announced := f.want, []string(nil)
				if entry == entryRight {
					want.Right = true
				} else {
					want.Written, want.MayHaveWritten = true, true
					announced = []string{"entry link", "entry rename", "entry sync"}
				}
				bindingTestRequire(t, got, err, want, f.reason)
				announced = append(announced, bindingTestSteps[:slices.Index(bindingTestSteps, f.at)+1]...)
				if !slices.Equal(steps, announced) {
					t.Fatalf("the republication announced %q, want %q", steps, announced)
				}
				// The step leaves the root as the change made it, without a temporary
				// file of its own.
				if len(changed) == 0 {
					t.Fatal("the row made no change")
				}
				maps.DeleteFunc(changed, func(name string, _ installationEntry) bool { return bindingTestLeftover(name) })
				bindingTestOnly(t, c.root, changed)
				if text, _ := entryTestLeaf(t, c.root, installationEntryName); text != c.text {
					t.Fatal("the entry is not right after the failed republication")
				}
			})
		}
	}
	// A moved root makes the session refuse at the step, as in T8. The writer has
	// made its temporary file by the rename, and it cannot remove the file while
	// the root is away: exactly that one stays.
	for i, step := range bindingTestSteps[:2] {
		for _, entry := range []string{entryRight, entryMissing} {
			t.Run("B19/"+step+"/"+entry, func(t *testing.T) {
				c.reset(t, entry, bindingTestStale, "")
				before := installationSnapshot(t, c.root)
				aside := c.root + ".aside"
				_, got, err := bindingTestRun(t.Context(), t, c.root, func(current string) {
					if current == step {
						requireInstallationPublishFixture(t, os.Rename(c.root, aside))
					}
				})
				requireInstallationPublishFixture(t, os.Rename(aside, c.root))
				want := RepublishResult{MayHaveWritten: entry == entryMissing, BindingDue: true, BindingMayHaveWritten: i == 1}
				bindingTestRequire(t, got, err, want, ReasonInstallationInvalid)
				if raw := bindingTestRaw(t, c.root); raw != bindingTestStale {
					t.Fatalf("the refused republication left the record %q", raw)
				}
				var changed []string
				for name := range installationSnapshot(t, c.root) {
					if bindingTestLeftover(name) {
						changed = append(changed, name)
					}
				}
				if len(changed) != i {
					t.Fatalf("the refused republication left the temporary files %q, want %d", changed, i)
				}
				if entry == entryMissing {
					changed = append(changed, installationEntryName)
				}
				bindingTestOnly(t, c.root, before, changed...)
				if text, _ := entryTestLeaf(t, c.root, installationEntryName); text != c.text {
					t.Fatal("the entry is not right after the refused republication")
				}
			})
		}
	}
	t.Run("B20", func(t *testing.T) {
		if _, _, _, err := attempt(t, failing, entryRight); err == nil {
			t.Fatal("the write did not fail")
		}
		requireInstallationPublishFixture(t, os.Chmod(dir, 0700))
		got, err := Republish(t.Context(), c.root, testInstallationID, allowRepublish)
		bindingTestRequire(t, got, err, RepublishResult{Right: true, BindingWritten: true, BindingMayHaveWritten: true, BindingDue: true}, nil)
		bindingTestIs(t, c.root, c.advanced())
		before := installationSnapshot(t, c.root)
		got, err = Republish(t.Context(), c.root, testInstallationID, allowRepublish)
		bindingTestRequire(t, got, err, RepublishResult{Right: true, BindingRight: true}, nil)
		requireUnchangedInstallation(t, c.root, before)
	})
	// A start reads the first two reasons as "nothing was changed". state_io is a
	// failed read, never a write that had begun.
	t.Run("B21", func(t *testing.T) {
		for _, f := range failures {
			got, _, _, err := attempt(t, f, entryRight)
			requireInstallationPublishFixture(t, os.Chmod(dir, 0700))
			if err == nil || err == ReasonInstallationBusy || err == ReasonInstallationInvalid || err == ReasonStateIO && got.BindingMayHaveWritten {
				t.Errorf("%s answers %v", f.name, err)
			}
		}
	})
}

func TestServiceBindingOutcome(t *testing.T) {
	all := RepublishResult{
		Right: true, Written: true, MayHaveWritten: true, Leaf: "leaf",
		BindingRight: true, BindingWritten: true, BindingMayHaveWritten: true, BindingDue: true,
	}
	kept := RepublishResult{MayHaveWritten: true, Leaf: "leaf", BindingMayHaveWritten: true, BindingDue: true}
	own, ownKept := all, kept
	own.BindingRefused = true
	ownKept.BindingRefused, ownKept.Right, ownKept.Written = true, true, true
	for name, row := range map[string]struct {
		result RepublishResult
		err    error
		want   RepublishResult
	}{
		"no_error": {all, nil, all}, "error": {all, ReasonInstallationInvalid, kept}, "own_error": {own, ReasonServiceBindingWrite, ownKept},
		"nothing": {RepublishResult{}, ReasonStateIO, RepublishResult{}},
	} {
		t.Run("B26/"+name, func(t *testing.T) {
			if got := republishOutcome(row.result, row.err); got != row.want {
				t.Fatalf("the outcome is %+v, want %+v", got, row.want)
			}
		})
	}
}

// Nothing of the record is looked at before the activated generation is known.
func TestServiceBindingRefusedBefore(t *testing.T) {
	const other = "lc_ponmlkjihgfedcba"
	for _, row := range []struct {
		name    string
		id      string
		prepare func(*testing.T) string
		reason  Reason
	}{
		{"other_installation", other, func(t *testing.T) string { root, _ := entryTestActivated(t); return root }, ReasonInstallationInvalid},
		{"version_1", testInstallationID, func(t *testing.T) string {
			root, _ := entryTestActivated(t)
			requireInstallationPublishFixture(t, os.WriteFile(filepath.Join(root, "payload", "handoff.json"), []byte(`{"version":1,"revision":3,"generations":{}}`+"\n"), 0600))
			return root
		}, ReasonInstallationOutdated},
		{"regressed", testInstallationID, func(t *testing.T) string {
			root, _ := entryTestActivated(t)
			editHandoffRow(t, root, bindingTestPair(t, root).Generation, func(r *HandoffRecord) { r.StagingAnchor.Installed = strings.Repeat("0", 64) })
			return root
		}, ReasonInstallationRegressed},
		{"pending", testInstallationID, func(t *testing.T) string { f, _, _, _ := discardFixture(t); return f.root }, ReasonHandoffTransition},
		{"no_activated", testInstallationID, func(t *testing.T) string { root, _, _ := payloadFixture(t); return root }, ReasonHandoffTransition},
	} {
		t.Run("B27/"+row.name, func(t *testing.T) {
			root := row.prepare(t)
			for _, foreign := range []bool{false, true} {
				if foreign {
					requireInstallationPublishFixture(t, os.Remove(bindingTestPath(root)))
					requireInstallationPublishFixture(t, os.Mkdir(bindingTestPath(root), 0700))
				} else {
					bindingTestPut(t, root, servicebinding.FileName, bindingTestStale)
				}
				before := installationSnapshot(t, root)
				got, err := Republish(t.Context(), root, row.id, allowRepublish)
				bindingTestRequire(t, got, err, RepublishResult{}, row.reason)
				requireUnchangedInstallation(t, root, before)
			}
		})
	}
}

func TestServiceBindingRemoval(t *testing.T) {
	root := installedRoot(t)
	bindingTestPut(t, root, servicebinding.FileName, bindingTestStale)
	bindingTestPut(t, root, ".handoff-tmp-1", "left")
	bindingTestPut(t, root, bindingTestDescriptorName, "{}")
	r := openTestRemoval(t, root)
	if err := r.Check(); err != nil {
		t.Fatalf("B29 removal refuses the record: %v", err)
	}
	requireInstallationPublishFixture(t, r.Lock(t.Context()))
	if err := r.Delete(); err != nil {
		t.Fatalf("B29 the removal failed: %v", err)
	}
	if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("B29 the removal left the root")
	}
}

// The form of a generation's name is held here and in the record's package.
func TestServiceBindingGenerationName(t *testing.T) {
	const digest = "0123456789abcdef"
	valid := 0
	for _, name := range []string{
		"stable-1-" + digest, "stable-9-" + digest, "stable-10-ffffffffffffffff", "stable-12345678901234567890-" + digest,
		"stable-0-" + digest, "stable-01-" + digest, "stable--" + digest, "stable-123456789012345678901-" + digest, "stable-1a-" + digest,
		"stable-1-" + digest[:15], "stable-1-" + digest + "0", "stable-1-" + digest[:15] + "g", "stable-1-0123456789ABCDEF", "stable-1", "stable-1-",
		"Stable-1-" + digest, "beta-1-" + digest, "-1-" + digest, "1-" + digest, "stable-1-" + digest + "\n", "\nstable-1-" + digest,
		"stable-1-" + digest + "-" + digest, "stable-1/" + digest, "stable-1-01234567/9abcdef", "..", "../stable-1-" + digest, "",
	} {
		if servicebinding.ValidGeneration(name) != validGenerationName(name) {
			t.Errorf("the two forms judge %q differently", name)
		}
		if validGenerationName(name) {
			valid++
		}
	}
	if valid != 4 {
		t.Fatalf("%d names are valid, want 4", valid)
	}
}

// bindingSourceUsers names every declaration that mentions a name, with its
// file and receiver, so a function value cannot hide a caller. The package
// function with that name is left out.
func bindingSourceUsers(files map[string]*ast.File, mentioned string) []string {
	var users []string
	for file, source := range files {
		for _, declaration := range source.Decls {
			user := "a declaration outside functions"
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				user = fn.Name.Name
				if fn.Recv != nil {
					receiver := fn.Recv.List[0].Type
					if pointer, ok := receiver.(*ast.StarExpr); ok {
						receiver = pointer.X
					}
					user = entrySourceName(receiver) + "." + user
				} else if user == mentioned {
					continue
				}
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				if name, ok := node.(*ast.Ident); ok && name.Name == mentioned {
					users = append(users, file+" "+user)
				}
				return true
			})
		}
	}
	slices.Sort(users)
	return users
}

// bindingSourceNames says which files spell the record's name as a whole string,
// and which packages import the record's package.
func bindingSourceNames(files map[string]*ast.File) (spelled, importers []string) {
	for file, source := range files {
		ast.Inspect(source, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok {
				return true
			}
			value, err := strconv.Unquote(literal.Value)
			if err == nil && value == servicebinding.FileName {
				spelled = append(spelled, file)
			}
			return true
		})
		for _, spec := range source.Imports {
			if value, err := strconv.Unquote(spec.Path.Value); err == nil && strings.HasSuffix(value, "/internal/localcell/servicebinding") {
				importers = append(importers, filepath.ToSlash(filepath.Dir(file)))
			}
		}
	}
	slices.Sort(spelled)
	slices.Sort(importers)
	return slices.Compact(spelled), slices.Compact(importers)
}

// One function in trust writes the record for both repair and projection.
// Host preparation has its own writer. The codec serves each private reader.
func TestServiceBindingSource(t *testing.T) {
	files := entrySourceFiles(t)
	writer := []string{"binding_unix.go writeServiceBindingRecord"}
	users := func(files map[string]*ast.File) []string {
		writers := append(bindingSourceUsers(files, "writePrivateRecord"), bindingSourceUsers(files, "writeJSONBytesRecord")...)
		return slices.DeleteFunc(writers, func(user string) bool { return !strings.HasPrefix(user, "binding_unix.go ") })
	}
	if got := users(files); !slices.Equal(got, writer) {
		t.Fatalf("B32 the record's write is used by %q", got)
	}
	if got := bindingSourceUsers(files, "writeGuardedPrivateRecord"); !slices.Equal(got, writer) {
		t.Fatalf("B32 the guarded record's write is used by %q", got)
	}
	engineUsers := []string{"private_record.go writeGuardedPrivateRecord", "private_record.go writePrivateRecord"}
	if got := bindingSourceUsers(files, "writePrivateRecordWithCheck"); !slices.Equal(got, engineUsers) {
		t.Fatalf("B32 the private writer's shared implementation is used by %q", got)
	}
	caller := []string{"entry_unix.go republishInstallationEntry"}
	if got := bindingSourceUsers(files, "republishServiceBinding"); !slices.Equal(got, caller) {
		t.Fatalf("B32 the record's step is used by %q", got)
	}
	shared := []string{"binding_unix.go republishServiceBinding", "update_idle_names_linux.go updateSession.restoreIdleNames", "update_project_linux.go updateSession.projectServiceBinding"}
	if got := bindingSourceUsers(files, "publishServiceBinding"); !slices.Equal(got, shared) {
		t.Fatalf("B32 the shared writer is used by %q", got)
	}
	if got := bindingSourceUsers(files, "writeServiceBindingRecord"); !slices.Equal(got, []string{"binding_unix.go publishServiceBinding"}) {
		t.Fatalf("B32 the record's private writer is used by %q", got)
	}
	extra := func(file, source string) map[string]*ast.File {
		with := maps.Clone(files)
		with[file] = entrySourceParse(t, file, "package trust\n"+source)
		return with
	}
	if got := bindingSourceUsers(extra("other.go", "var step = republishServiceBinding"), "republishServiceBinding"); slices.Equal(got, caller) {
		t.Fatal("B32 the check misses a second caller")
	}
	if got := bindingSourceUsers(extra("other.go", "var step = publishServiceBinding"), "publishServiceBinding"); slices.Equal(got, shared) {
		t.Fatal("B32 the check misses an additional user of the shared writer")
	}
	if got := bindingSourceUsers(extra("other.go", "var step = writeGuardedPrivateRecord"), "writeGuardedPrivateRecord"); slices.Equal(got, writer) {
		t.Fatal("B32 the check misses a caller of the guarded writer")
	}
	if got := users(extra("binding_unix.go", "func writeServiceBindingRecord() { writePrivateRecord() }\nfunc other() { writeJSONBytesRecord() }")); slices.Equal(got, writer) {
		t.Fatal("B32 the check misses a second writer")
	}

	// Every non-test Go file of the repository. A dot directory can hold another
	// checkout.
	root := filepath.Join("..", "..", "..")
	repository := map[string]*ast.File{}
	requireInstallationPublishFixture(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil || !bytes.Contains(source, []byte(servicebinding.FileName)) && !bytes.Contains(source, []byte("servicebinding")) {
			return err
		}
		name, err := filepath.Rel(root, path)
		repository[filepath.ToSlash(name)] = entrySourceParse(t, path, source)
		return err
	}))
	wantSpelled := []string{"internal/localcell/servicebinding/binding.go"}
	wantImporters := []string{"internal/localcell", "internal/localcell/hostentry", "internal/localcell/install", "internal/localcell/trust"}
	if spelled, importers := bindingSourceNames(repository); !slices.Equal(spelled, wantSpelled) || !slices.Equal(importers, wantImporters) {
		t.Fatalf("B32 the record's name is spelled in %q, and its package is imported by %q", spelled, importers)
	}
	for name, source := range map[string]string{
		"spelling": "package hostentry\nconst leaf = `binding.json`",
		"importer": "package hostentry\nimport record \"github.com/witwave-ai/witself/internal/localcell/servicebinding\"\nvar decode = record.Decode",
	} {
		with := maps.Clone(repository)
		with["internal/localcell/other/other.go"] = entrySourceParse(t, "other.go", source)
		if spelled, importers := bindingSourceNames(with); slices.Equal(spelled, wantSpelled) && slices.Equal(importers, wantImporters) {
			t.Fatalf("B32 the check misses a second %s", name)
		}
	}
}

func TestServiceBindingProjectionReaders(t *testing.T) {
	files := entrySourceFiles(t)
	for reader, want := range map[string][]string{
		"expectInstallationEntry": {
			"entry_unix.go writeInstallationEntry", "update_idle_names_linux.go updateSession.restoreIdleNames",
			"update_project_linux.go updateSession.projectUpdateName",
		},
		"readInstallationEntry": {
			"entry_unix.go expectInstallationEntry", "entry_unix.go installationEntryReferences", "entry_unix.go readRunningHostEntry",
			"entry_unix.go republishInstallationEntry", "entry_unix.go writeInstallationEntry", "removal_unix.go Removal.checkEntries",
			"update_idle_names_linux.go updateSession.readIdleNames", "update_names_linux.go readUpdateNames",
			"update_project_linux.go updateSession.projectUpdateName",
		},
		"readServiceBinding": {
			"binding_unix.go judgeServiceBinding", "binding_unix.go serviceBindingReferences",
			"update_idle_names_linux.go expectIdleServiceBinding", "update_idle_names_linux.go readIdleServiceBinding",
			"update_project_linux.go projectionBindingState",
		},
		"readRunningHostEntry": {"activation_pairs.go ReadRegistrationActivation", "host_start.go readHostStartRecords"},
	} {
		if got := slices.Compact(bindingSourceUsers(files, reader)); !slices.Equal(got, want) {
			t.Fatalf("%s users %q, want %q", reader, got, want)
		}
		with := maps.Clone(files)
		with["extra.go"] = entrySourceParse(t, "extra.go", "package trust\nfunc unexpected() { "+reader+"() }")
		if got := slices.Compact(bindingSourceUsers(with, reader)); slices.Equal(got, want) {
			t.Fatalf("%s inventory accepted an additional reader", reader)
		}
	}
	for _, row := range []struct{ name, file, reader, method, user string }{
		{"other_receiver", "removal_unix.go", "readInstallationEntry", "func (other) checkEntries() { readInstallationEntry() }", "other.checkEntries"},
		{"reader_name", "binding_unix.go", "readServiceBinding", "func (other) readServiceBinding() {}", "other.readServiceBinding"},
	} {
		t.Run("S8/"+row.name, func(t *testing.T) {
			source, err := os.ReadFile(row.file)
			requireInstallationPublishFixture(t, err)
			with := maps.Clone(files)
			with[row.file] = entrySourceParse(t, row.file, string(source)+"\n"+row.method)
			want := append(slices.Compact(bindingSourceUsers(files, row.reader)), row.file+" "+row.user)
			slices.Sort(want)
			if got := slices.Compact(bindingSourceUsers(with, row.reader)); !slices.Equal(got, want) {
				t.Fatalf("%s inventory did not distinguish %s: %q", row.reader, row.user, got)
			}
		})
	}
}

func retireFixtureBinding(t *testing.T, root, generation string) {
	t.Helper()
	raw, ok := servicebinding.Encode(servicebinding.Record{Generation: generation, ActivationRevision: 7, Revision: 5})
	if !ok {
		t.Fatal("could not encode retirement fixture binding")
	}
	bindingTestPut(t, root, servicebinding.FileName, string(raw))
}

func retireFixtureEntry(t *testing.T, root, leaf string, g Generation) {
	t.Helper()
	requireInstallationPublishFixture(t, os.Symlink(installationEntryText(g.Name, g.Host), filepath.Join(root, leaf)))
}

func TestRetireBindingAndEntryReferences(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"binding_only", ReasonGenerationReferenced},
		{"binding_cut", ReasonGenerationReferenced},
		{"binding_other", nil},
		{"binding_last_digit", nil},
		{"binding_invalid", ReasonStateInvalid},
		{"binding_empty", ReasonStateInvalid},
		{"binding_large", ReasonStateInvalid},
		{"binding_dir", ReasonServiceBindingInvalid},
		{"binding_link", ReasonServiceBindingInvalid},
		{"binding_mode", ReasonServiceBindingInvalid},
		{"binding_sticky", ReasonServiceBindingInvalid},
		{"service_public", ReasonStateIO},
		{"service_readonly", ReasonStateIO},
		{"TT", ReasonGenerationReferenced},
		{"TS", ReasonGenerationReferenced},
		{"ST", ReasonGenerationReferenced},
		{"SS", nil},
		{"entry_only", ReasonGenerationReferenced},
		{"entry_with_service", ReasonGenerationReferenced},
		{"entry_wrong_member", ReasonGenerationReferenced},
		{"entry_other", nil},
		{"entry_absent", nil},
		{"entry_bad_shape", ReasonEntryInvalid},
		{"entry_file", ReasonEntryInvalid},
		{"entry_dir", ReasonEntryInvalid},
		{"entry_temporary_ignored", nil},
		{"cut_other", nil},
		{"retired_referenced", ReasonGenerationReferenced},
		{"descriptor_first", ReasonGenerationReferenced},
	} {
		t.Run(row.name, func(t *testing.T) {
			root, first, next := handoffSupersededFixture(t)
			dir := filepath.Join(root, "service")
			binding := filepath.Join(dir, servicebinding.FileName)
			entry := filepath.Join(root, installationEntryName)
			switch row.name {
			case "TT", "TS", "ST", "SS":
				pair := bindingTestPair(t, root)
				if row.name[0] == 'T' {
					pair.Generation = first.Name
					pair.ActivationRevision = claimJournal(t, root).Generations[first.Name].Revision
				}
				bindingTestPut(t, root, servicebinding.FileName, bindingTestEncode(t, pair))
				generation := next
				if row.name[1] == 'T' {
					generation = first
				}
				retireFixtureEntry(t, root, installationEntryName, generation)
			case "binding_only", "binding_cut":
				retireFixtureBinding(t, root, first.Name)
				retireFixtureEntry(t, root, installationEntryName, next)
			case "binding_other", "service_public", "service_readonly", "entry_temporary_ignored", "cut_other", "descriptor_first":
				retireFixtureBinding(t, root, next.Name)
			case "binding_sticky":
				pair := bindingTestPair(t, root)
				if pair.Generation != next.Name {
					t.Fatal("sticky binding fixture lacks the next activation")
				}
				bindingTestPut(t, root, servicebinding.FileName, bindingTestEncode(t, pair))
				bindingTestSetSticky(t, binding)
			case "retired_referenced":
				j := claimJournal(t, root)
				requireInstallationPublishFixture(t, handoffTransition(&j, first.Name, "retired"))
				requireInstallationPublishFixture(t, fixtureSaveHandoff(t, root, &j))
				retireFixtureBinding(t, root, first.Name)
			case "binding_last_digit":
				digit := "0"
				if strings.HasSuffix(first.Name, digit) {
					digit = "1"
				}
				retireFixtureBinding(t, root, first.Name[:len(first.Name)-1]+digit)
			case "binding_invalid":
				bindingTestPut(t, root, servicebinding.FileName, "{")
			case "binding_empty":
				bindingTestPut(t, root, servicebinding.FileName, "")
			case "binding_large":
				bindingTestPut(t, root, servicebinding.FileName, strings.Repeat(" ", servicebinding.MaxBytes+1))
			case "binding_dir", "binding_link", "binding_mode":
				retireFixtureBinding(t, root, next.Name)
				switch row.name {
				case "binding_dir":
					requireInstallationPublishFixture(t, os.Remove(binding))
					requireInstallationPublishFixture(t, os.Mkdir(binding, 0700))
				case "binding_link":
					requireInstallationPublishFixture(t, os.Rename(binding, binding+".right"))
					requireInstallationPublishFixture(t, os.Symlink(binding+".right", binding))
				case "binding_mode":
					requireInstallationPublishFixture(t, os.Chmod(binding, 0644))
				}
			}
			switch row.name {
			case "binding_cut", "cut_other":
				bindingTestPut(t, root, bindingTestDescriptorName, `{"adapter":"systemd-user","payload":{"generation":"lc_abcdefghijklmnop-1","host":`+strconv.Quote(filepath.Join(root, installationEntryName))+`,"args":[]}}`)
				if row.name == "cut_other" {
					retireFixtureEntry(t, root, installationEntryName, next)
				}
			case "entry_only", "entry_with_service":
				if row.name == "entry_with_service" {
					requireInstallationPublishFixture(t, os.Mkdir(dir, 0700))
				}
				retireFixtureEntry(t, root, installationEntryName, first)
			case "entry_other", "entry_temporary_ignored":
				retireFixtureEntry(t, root, installationEntryName, next)
				if row.name == "entry_temporary_ignored" {
					retireFixtureEntry(t, root, installationEntryTemporary, first)
				}
			case "entry_bad_shape":
				requireInstallationPublishFixture(t, os.Symlink("unknown", entry))
			case "entry_wrong_member":
				entryTestLink(t, root, installationEntryName, installationEntryText(first.Name, first.Host)+".other")
			case "entry_file":
				requireInstallationPublishFixture(t, os.WriteFile(entry, nil, 0600))
			case "entry_dir":
				requireInstallationPublishFixture(t, os.Mkdir(entry, 0700))
			case "descriptor_first":
				bindingTestPut(t, root, bindingTestDescriptorName, `{"payload":{"generation":"`+first.Name+`"}}`)
				requireInstallationPublishFixture(t, os.WriteFile(binding, []byte("{"), 0600))
			}
			if row.name == "service_public" || row.name == "service_readonly" {
				mode := os.FileMode(0755)
				if row.name == "service_readonly" {
					mode = 0500
				}
				requireInstallationPublishFixture(t, os.Remove(binding))
				requireInstallationPublishFixture(t, os.Chmod(dir, mode))
				defer func() { requireInstallationPublishFixture(t, os.Chmod(dir, 0700)) }()
				if serviceBindingReferences(root, first.Name) != ReasonStateIO {
					t.Fatal("binding guard accepted an unusable service folder")
				}
			}
			before := installationSnapshot(t, root)
			probes := 0
			noProcess := func(context.Context, string) (bool, error) { probes++; return false, nil }
			if err := fixtureRetire(t.Context(), root, first.Name, noProcess); err != row.want {
				t.Fatalf("retire gave %v, want %v", err, row.want)
			}
			if row.want != nil {
				if probes != 0 || !maps.Equal(before, installationSnapshot(t, root)) {
					t.Fatal("refused retirement reached the process probe or changed the tree")
				}
				if row.name != "retired_referenced" {
					return
				}
				retireFixtureBinding(t, root, next.Name)
				requireInstallationPublishFixture(t, fixtureRetire(t.Context(), root, first.Name, noProcess))
			}
			if _, err := os.Stat(filepath.Join(root, "payload", first.Name)); !errors.Is(err, os.ErrNotExist) || probes != 1 {
				t.Fatal("retirement did not complete after checking processes")
			}
			if state := claimJournal(t, root).Generations[first.Name].State; state != "retired" {
				t.Fatalf("retirement recorded state %q, want retired", state)
			}
		})
	}
	t.Run("entry_root_mode", func(t *testing.T) {
		root, first, _ := handoffSupersededFixture(t)
		dir, err := os.Open(root)
		requireInstallationPublishFixture(t, err)
		defer func() { _ = dir.Close() }()
		requireInstallationPublishFixture(t, os.Chmod(root, 0755))
		defer func() { requireInstallationPublishFixture(t, os.Chmod(root, 0700)) }()
		if err := installationEntryReferences(&writerSession{installationView: &installationView{dir: dir}}, first.Name); err != ReasonEntryInvalid {
			t.Fatal("entry guard lost the root mode refusal")
		}
	})
}

func TestRetireSettlesBeforeProjectionReferences(t *testing.T) {
	op := newPendingPair(t)
	root := op.input.root
	pending := op.generation.Name
	var first Generation
	j := claimJournal(t, root)
	for name, state := range j.Generations {
		if state.State == "activated" {
			var err error
			first, err = LoadGeneration(root, name)
			requireInstallationPublishFixture(t, err)
		}
	}
	if first.Name == "" {
		t.Fatal("pending fixture lacks an activated generation")
	}
	retireFixtureBinding(t, root, first.Name)
	retireFixtureEntry(t, root, installationEntryName, first)
	noProcess := func(context.Context, string) (bool, error) { return false, nil }
	if err := fixtureRetire(t.Context(), root, first.Name, noProcess); err != ReasonGenerationReferenced {
		t.Fatalf("old projections allowed retirement after settlement: %v", err)
	}
	j = claimJournal(t, root)
	if j.Generations[pending].State != "activated" || j.Generations[first.Name].State != "superseded" {
		t.Fatal("retirement refused before settling the pending activation")
	}
	if err := RecheckGeneration(root, first); err != nil {
		t.Fatalf("refused retirement did not preserve the complete payload: %v", err)
	}
	result, err := Republish(t.Context(), root, "lc_abcdefghijklmnop", allowRepublish)
	if err != nil || !result.Written || !result.BindingWritten {
		t.Fatalf("could not move the entry and binding after settlement: %v", err)
	}
	text, err := os.Readlink(filepath.Join(root, installationEntryName))
	requireInstallationPublishFixture(t, err)
	if want := "payload/" + pending + "/" + op.generation.Host; text != want {
		t.Fatalf("republished entry names %q, want %q", text, want)
	}
	binding, ok := servicebinding.Decode([]byte(bindingTestRaw(t, root)))
	if want := (servicebinding.Record{Generation: pending, ActivationRevision: j.Generations[pending].Revision, Revision: 6}); !ok || binding != want {
		t.Fatalf("republished binding is %+v (decoded=%t), want %+v", binding, ok, want)
	}
	requireInstallationPublishFixture(t, fixtureRetire(t.Context(), root, first.Name, noProcess))
	if state := claimJournal(t, root).Generations[first.Name].State; state != "retired" {
		t.Fatalf("final retirement recorded state %q, want retired", state)
	}
	if _, err := os.Lstat(filepath.Join(root, "payload", first.Name)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("final retirement left the payload folder: %v", err)
	}
}

// The retirement's answers about a service descriptor. The descriptor's adapter
// changes none of them.
func TestDescriptorReferences(t *testing.T) {
	const generation, other = "stable-1-0123456789abcdef", "stable-2-0123456789abcdef"
	payload := func(generation string) string {
		return `"payload":{"generation":"` + generation + `","host":"/somewhere/host","args":["run"]}`
	}
	root := installationParent(t)
	require := func(t *testing.T, want error) {
		t.Helper()
		if err := descriptorReferences(root, generation); err != want {
			t.Fatalf("the answer is %v, want %v", err, want)
		}
	}
	t.Run("no_folder", func(t *testing.T) { require(t, nil) })
	requireInstallationPublishFixture(t, os.Mkdir(filepath.Join(root, "service"), 0700))
	t.Run("no_file", func(t *testing.T) { require(t, nil) })
	for adapter, member := range map[string]string{"no_adapter": "", "adapter": `"adapter":"systemd-user",`, "adapter_number": `"adapter":7,`} {
		for _, row := range []struct {
			name, content string
			mode          os.FileMode
			want          error
		}{
			{"equal", "{" + member + payload(generation) + "}", 0600, ReasonGenerationReferenced},
			{"another", "{" + member + payload(other) + "}", 0600, nil},
			{"only_generation", "{" + member + `"payload":{"generation":"` + generation + `"}}`, 0600, ReasonGenerationReferenced},
			{"mode", "{" + member + payload(generation) + "}", 0644, ReasonStateIO},
			{"no_json", "{" + member, 0600, ReasonStateInvalid},
			{"repeated_member", "{" + member + payload(other) + "," + payload(other) + "}", 0600, ReasonStateInvalid},
			{"no_payload", "{" + member + `"version":1}`, 0600, ReasonStateInvalid},
			{"payload_list", "{" + member + `"payload":["` + generation + `"]}`, 0600, ReasonStateInvalid},
			{"payload_null", "{" + member + `"payload":null}`, 0600, ReasonStateInvalid},
			{"host_number", "{" + member + `"payload":{"generation":"` + other + `","host":7}}`, 0600, ReasonStateInvalid},
			{"args_text", "{" + member + `"payload":{"generation":"` + other + `","args":"run"}}`, 0600, ReasonStateInvalid},
			{"blank_generation", "{" + member + payload(" ") + "}", 0600, ReasonStateInvalid},
			{"no_generation", "{" + member + `"payload":{"host":"/somewhere/host"}}`, 0600, ReasonStateInvalid},
		} {
			t.Run(row.name+"/"+adapter, func(t *testing.T) {
				bindingTestPut(t, root, bindingTestDescriptorName, row.content)
				requireInstallationPublishFixture(t, os.Chmod(filepath.Join(root, "service", bindingTestDescriptorName), row.mode))
				defer func() {
					requireInstallationPublishFixture(t, os.Remove(filepath.Join(root, "service", bindingTestDescriptorName)))
				}()
				require(t, row.want)
			})
		}
	}
}
