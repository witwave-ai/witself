//go:build !linux || !amd64

package install

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// The refusal comes before every look at the path, the set and the context.
func TestUpdateUnsupported(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "cell")
	for name, content := range map[string]string{
		".service-host.lock": "", ".owner.lock": "", "run/operation.lock": "", "manifest.json": `{"installed":true}`,
		"journal/operations.jsonl": `{"operation":"update","step":"st`, "set/component-set.json": "{",
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if os.MkdirAll(filepath.Dir(path), 0o700) != nil || os.WriteFile(path, []byte(content), 0o600) != nil {
			t.Fatal("cannot write the fixture")
		}
	}
	before := repairOtherTree(t, parent)
	if len(before) != 11 { // the parent, the root, three directories and six files
		t.Fatalf("the fixture has %d entries", len(before))
	}
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	want := UpdateResult{Token: update.ResultRefused, Reason: update.ReasonPlatformNotSupported}
	for _, command := range []update.ResultCommand{0, update.ResultApply, update.ResultDiscard, update.ResultStatus} {
		for _, path := range []string{root, filepath.Join(parent, "missing"), "relative", ""} {
			for _, set := range []string{"", filepath.Join(root, "set")} {
				for _, ctx := range []context.Context{t.Context(), ended} {
					request := UpdateRequest{Command: command, Root: path, SetDir: set, Operation: "op", Confirmation: "word", ReleaseTag: "v0.0.1"}
					if got := Update(ctx, request); got != want {
						t.Fatalf("command %d was not refused for this platform alone: %+v", command, got)
					}
				}
			}
			if !maps.Equal(before, repairOtherTree(t, parent)) {
				t.Fatal("the refusal changed the tree")
			}
		}
	}
	if _, err := os.Lstat("relative"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the refusal created a path")
	}
}
