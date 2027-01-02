//go:build !linux || !amd64

package install

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"testing"
)

// The refusal comes before every look at the path and the tag, and nobody is
// told that a recovery begins.
func TestRecoveringLaunchUnsupported(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "cell")
	for name, content := range map[string]string{
		".service-host.lock": "", ".owner.lock": "", "run/operation.lock": "", "manifest.json": `{"installed":true}`,
		"journal/operations.jsonl": `{"operation":"update","step":"st`,
	} {
		path := filepath.Join(root, filepath.FromSlash(name))
		if os.MkdirAll(filepath.Dir(path), 0o700) != nil || os.WriteFile(path, []byte(content), 0o600) != nil {
			t.Fatal("cannot write the fixture")
		}
	}
	before := repairOtherTree(t, parent)
	if len(before) != 9 { // the parent, the root, two directories and five files
		t.Fatalf("the fixture has %d entries", len(before))
	}
	recovering := func() (done func()) {
		t.Error("a platform without the service host said that a recovery begins")
		return func() {}
	}
	for name, launch := range map[string]func(context.Context, string, string, func() func()) (ServiceResult, error){
		"start": StartAndRecover, "register": RegisterAndRecover,
	} {
		t.Run(name, func(t *testing.T) {
			for _, path := range []string{root, filepath.Join(parent, "missing"), "relative", ""} {
				for _, tag := range []string{"", "v0.0.1"} {
					if got, err := launch(t.Context(), path, tag, recovering); got != (ServiceResult{}) || err != ServiceUnsupported {
						t.Fatalf("launch gives %+v and %v, want unsupported", got, err)
					}
				}
				if !maps.Equal(before, repairOtherTree(t, parent)) {
					t.Fatal("the refusal changed the tree")
				}
			}
		})
	}
	if _, err := os.Lstat("relative"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the refusal created a path")
	}
}
