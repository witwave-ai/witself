package install

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/servicebinding"
	"golang.org/x/sys/unix"
)

const bindingTestGeneration = "stable-7-0123456789abcdef"

// bindingTestRecord gives a good record's bytes.
func bindingTestRecord(t *testing.T, generation string) []byte {
	t.Helper()
	raw, ok := servicebinding.Encode(servicebinding.Record{Generation: generation, ActivationRevision: 3, Revision: 4})
	if !ok {
		t.Fatal("the fixture's record is refused")
	}
	return raw
}

// bindingTestPad fills a good record with spaces up to a size.
func bindingTestPad(t *testing.T, size int) []byte {
	t.Helper()
	good := bindingTestRecord(t, bindingTestGeneration)
	return append(good, bytes.Repeat([]byte(" "), size-len(good))...)
}

// A row says what stands below the private parent and what the reader makes of
// it.
type bindingTestRow struct {
	name  string
	put   func(t *testing.T, parent, service, path string)
	state bindingState
	fails bool
}

// bindingTestRead reads what one row puts below a private root, with a limit of
// its own: a pipe must not hold the reader up.
func bindingTestRead(t *testing.T, row bindingTestRow) {
	t.Helper()
	parent := t.TempDir()
	root := filepath.Join(parent, "cell")
	service := filepath.Join(root, "service")
	removeMust(t, os.MkdirAll(service, 0700))
	row.put(t, parent, service, filepath.Join(service, servicebinding.FileName))
	before := removeSnapshot(t, parent)

	type answer struct {
		record servicebinding.Record
		state  bindingState
		err    error
	}
	answers := make(chan answer, 1)
	go func() {
		record, state, err := readServiceBinding(root)
		answers <- answer{record, state, err}
	}()
	var got answer
	select {
	case got = <-answers:
	case <-time.After(20 * time.Second):
		t.Fatal("the reader waits for what stands at the name")
	}
	var want servicebinding.Record
	if row.state == bindingRecord {
		want = servicebinding.Record{Generation: bindingTestGeneration, ActivationRevision: 3, Revision: 4}
	}
	if got.record != want || got.state != row.state || (got.err != nil) != row.fails {
		t.Fatalf("the reader gave %+v, state %d and %v, want %+v, state %d and an error %t", got.record, got.state, got.err, want, row.state, row.fails)
	}
	if !maps.Equal(before, removeSnapshot(t, parent)) {
		t.Fatal("the reader changed the tree")
	}
}

func TestServiceBindingReadObject(t *testing.T) {
	good := func(t *testing.T, path string, mode os.FileMode) {
		t.Helper()
		removeMust(t, os.WriteFile(path, bindingTestRecord(t, bindingTestGeneration), 0600))
		removeMust(t, os.Chmod(path, mode))
	}
	for _, row := range []bindingTestRow{
		{name: "no_folder", put: func(t *testing.T, _, service, _ string) { removeMust(t, os.Remove(service)) }},
		{name: "no_file", put: func(*testing.T, string, string, string) {}},
		{name: "record", state: bindingRecord, put: func(t *testing.T, _, _, path string) { good(t, path, 0600) }},
		{name: "link_to_record", fails: true, put: func(t *testing.T, parent, _, path string) {
			good(t, filepath.Join(parent, "record"), 0600)
			removeMust(t, os.Symlink(filepath.Join(parent, "record"), path))
		}},
		{name: "link_to_nothing", fails: true, put: func(t *testing.T, _, _, path string) { removeMust(t, os.Symlink("missing", path)) }},
		{name: "folder", fails: true, put: func(t *testing.T, _, _, path string) { removeMust(t, os.Mkdir(path, 0700)) }},
		{name: "pipe", fails: true, put: func(t *testing.T, _, _, path string) { removeMust(t, unix.Mkfifo(path, 0600)) }},
		{name: "mode_0644", fails: true, put: func(t *testing.T, _, _, path string) { good(t, path, 0644) }},
		{name: "mode_0400", fails: true, put: func(t *testing.T, _, _, path string) { good(t, path, 0400) }},
		{name: "service_is_a_link", fails: true, put: func(t *testing.T, parent, service, _ string) {
			folder := filepath.Join(parent, "folder")
			removeMust(t, os.Rename(service, folder))
			good(t, filepath.Join(folder, servicebinding.FileName), 0600)
			removeMust(t, os.Symlink(folder, service))
		}},
		{name: "service_is_a_file", fails: true, put: func(t *testing.T, _, service, _ string) {
			removeMust(t, os.Remove(service))
			good(t, service, 0600)
		}},
	} {
		t.Run(row.name, func(t *testing.T) { bindingTestRead(t, row) })
	}
}

func TestServiceBindingReadBytes(t *testing.T) {
	text := func(state bindingState, name string, raw func(t *testing.T) []byte) bindingTestRow {
		return bindingTestRow{name: name, state: state, put: func(t *testing.T, _, _, path string) {
			removeMust(t, os.WriteFile(path, raw(t), 0600))
		}}
	}
	edit := func(from, to string) func(t *testing.T) []byte {
		return func(t *testing.T) []byte {
			good := string(bindingTestRecord(t, bindingTestGeneration))
			if strings.Count(good, from) != 1 {
				t.Fatal("the fixture cannot edit the record")
			}
			return []byte(strings.Replace(good, from, to, 1))
		}
	}
	for _, row := range []bindingTestRow{
		text(bindingDamaged, "empty", func(*testing.T) []byte { return nil }),
		text(bindingDamaged, "cut", edit("}", "")),
		text(bindingDamaged, "version_2", edit(`"version":1`, `"version":2`)),
		text(bindingDamaged, "repeated_member", edit(`"version":1`, `"version":1,"version":1`)),
		text(bindingDamaged, "4097_bytes", func(t *testing.T) []byte { return bindingTestPad(t, 4097) }),
		{name: "sparse_16_mib", state: bindingDamaged, put: func(t *testing.T, _, _, path string) {
			removeMust(t, os.WriteFile(path, bindingTestRecord(t, bindingTestGeneration), 0600))
			removeMust(t, os.Truncate(path, 16<<20))
		}},
		text(bindingRecord, "4096_bytes", func(t *testing.T) []byte { return bindingTestPad(t, 4096) }),
		text(bindingRecord, "final_newline", func(t *testing.T) []byte {
			return append(bindingTestRecord(t, bindingTestGeneration), '\n')
		}),
		{name: "two_links", state: bindingRecord, put: func(t *testing.T, parent, _, path string) {
			removeMust(t, os.WriteFile(path, bindingTestRecord(t, bindingTestGeneration), 0600))
			removeMust(t, os.Link(path, filepath.Join(parent, "second")))
		}},
	} {
		t.Run(row.name, func(t *testing.T) { bindingTestRead(t, row) })
	}
}
