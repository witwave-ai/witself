package lockfile

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

func TestLockStandardLibraryDependencyBoundary(t *testing.T) {
	for _, target := range []string{"linux", "darwin", "windows"} {
		t.Run(target, func(t *testing.T) {
			cmd := exec.Command("go", "list", "-deps", "-json", ".")
			for _, entry := range cmd.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				if !strings.EqualFold(key, "GOOS") && !strings.EqualFold(key, "GOARCH") && !strings.EqualFold(key, "CGO_ENABLED") {
					cmd.Env = append(cmd.Env, entry)
				}
			}
			cmd.Env = append(cmd.Env, "GOOS="+target, "GOARCH=amd64", "CGO_ENABLED=0")
			raw, err := cmd.Output()
			if err != nil {
				t.Fatalf("go list failed for %s/amd64: %v", target, err)
			}
			const leaf = "github.com/witwave-ai/witself/internal/localcell/lockfile"
			dec := json.NewDecoder(bytes.NewReader(raw))
			foundLeaf := false
			for dec.More() {
				var dependency struct {
					ImportPath string
					Standard   bool
				}
				if err := dec.Decode(&dependency); err != nil {
					t.Fatalf("invalid dependency listing for %s/amd64: %v", target, err)
				}
				if !dependency.Standard && dependency.ImportPath != leaf {
					t.Errorf("nonstandard dependency on %s/amd64: %q", target, dependency.ImportPath)
				}
				foundLeaf = foundLeaf || dependency.ImportPath == leaf
			}
			if !foundLeaf {
				t.Fatal("dependency listing omitted the lockfile package")
			}
		})
	}
}
