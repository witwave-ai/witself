//go:build !linux || !amd64

package install

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// repairOtherTree has every name below the parent with its mode, its time and
// its bytes. It uses nothing that only one platform has. Each entry is asked
// itself: the listing of an NTFS directory can still give an entry's earlier
// time, and it catches up when the entry is opened, which this inventory does.
func repairOtherTree(t *testing.T, parent string) map[string]string {
	t.Helper()
	tree := map[string]string{}
	err := filepath.WalkDir(parent, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		content := ""
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			content = string(data)
		}
		name, err := filepath.Rel(parent, path)
		tree[filepath.ToSlash(name)] = fmt.Sprint(info.Mode(), info.ModTime().UnixNano(), " ", content)
		return err
	})
	if err != nil {
		t.Fatal("cannot inventory the fixture")
	}
	return tree
}

// The refusal comes before every look at the path: the records that a faulted
// cell has, its lock files and a torn journal stay as they are, and a path
// without an installation is not created.
func TestRepairUnsupported(t *testing.T) {
	if RepairSupported {
		t.Fatal("this platform has no service host")
	}
	parent := t.TempDir()
	root := filepath.Join(parent, "cell")
	for name, content := range map[string]string{
		".service-host.lock": "", ".owner.lock": "", "run/operation.lock": "", "manifest.json": `{"installed":true}`,
		"service/descriptor.json": `{"faulted":true}`, "service/transition.json": `{"faulted":true}`, "service/supervisor.json": "{",
		"journal/operations.jsonl": `{"operation":"stop","step":"st`, "pg/postmaster.pid": "1\n",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if os.MkdirAll(filepath.Dir(path), 0o700) != nil || os.WriteFile(path, []byte(content), 0o600) != nil {
			t.Fatal("cannot write the fixture")
		}
	}
	before := repairOtherTree(t, parent)
	if len(before) != 15 { // the parent, the root, four directories and nine files
		t.Fatalf("the fixture has %d entries", len(before))
	}
	for _, path := range []string{root, filepath.Join(parent, "missing"), "relative", ""} {
		if got := Repair(t.Context(), path); got != (RepairResult{Reason: RepairUnsupported}) {
			t.Fatal("a platform without the service host did not refuse the repair")
		}
		after := repairOtherTree(t, parent)
		for name, was := range before {
			if is, ok := after[name]; !ok || is != was {
				t.Errorf("the refusal changed %s", name)
			}
		}
		if !maps.Equal(before, after) {
			t.Fatal("the refusal changed the tree")
		}
	}
	if _, err := os.Lstat("relative"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the refusal created a path")
	}
}
