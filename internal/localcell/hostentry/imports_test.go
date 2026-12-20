package hostentry

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestHostEntryImporters(t *testing.T) {
	const module = "github.com/witwave-ai/witself/"
	const adapter = module + "internal/localcell/hostentry"
	const command = module + "cmd/witself-service-host"
	for _, target := range []string{"linux", "darwin", "windows"} {
		t.Run(target, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "go", "list", "-json=ImportPath,Imports,TestImports,XTestImports", "./...")
			cmd.Dir = "../../.."
			cmd.Env = importerEnvironment(t, target)
			raw, err := cmd.Output()
			if err != nil {
				t.Fatal("could not list adapter imports for target")
			}
			decoder := json.NewDecoder(strings.NewReader(string(raw)))
			var importers []string
			for {
				var pkg struct {
					ImportPath   string
					Imports      []string
					TestImports  []string
					XTestImports []string
				}
				err := decoder.Decode(&pkg)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal("could not decode package imports")
				}
				if slices.Contains(pkg.Imports, adapter) {
					importers = append(importers, pkg.ImportPath)
				}
				if pkg.ImportPath != adapter && (slices.Contains(pkg.TestImports, adapter) || slices.Contains(pkg.XTestImports, adapter)) {
					t.Fatal("unexpected test importer of the service host adapter")
				}
				if pkg.ImportPath == module+"internal/localcell" && slices.Contains(pkg.Imports, module+"internal/localcell/trust") {
					t.Fatal("local cell imports its trust adapter dependency")
				}
			}
			want := []string{command}
			if target == "linux" {
				want = append(want, module+"internal/localcell/install")
			}
			if !slices.Equal(importers, want) {
				t.Fatal("unexpected service host adapter importers")
			}
		})
	}
}

func importerEnvironment(t *testing.T, target string) []string {
	t.Helper()
	home := t.TempDir()
	keep := []string{"PATH", "SYSTEMROOT", "WINDIR", "SYSTEMDRIVE", "PATHEXT", "GOMODCACHE", "GOCACHE", "GOSUMDB"}
	var environment []string
	for _, variable := range os.Environ() {
		name, _, _ := strings.Cut(variable, "=")
		if slices.Contains(keep, strings.ToUpper(name)) {
			environment = append(environment, variable)
		}
	}
	if os.Getenv("GOMODCACHE") == "" {
		original, err := os.UserHomeDir()
		if err != nil {
			t.Fatal("could not resolve the installed module cache")
		}
		gopath := filepath.SplitList(os.Getenv("GOPATH"))
		if len(gopath) > 0 && gopath[0] != "" {
			original = gopath[0]
		} else {
			original = filepath.Join(original, "go")
		}
		environment = append(environment, "GOMODCACHE="+filepath.Join(original, "pkg", "mod"))
	}
	if os.Getenv("GOCACHE") == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal("could not resolve the installed build cache")
		}
		environment = append(environment, "GOCACHE="+filepath.Join(cache, "go-build"))
	}
	return append(environment,
		"HOME="+home, "USERPROFILE="+home, "WITSELF_HOME="+t.TempDir(),
		"XDG_CONFIG_HOME="+t.TempDir(), "APPDATA="+home, "LOCALAPPDATA="+home,
		"TMPDIR="+t.TempDir(), "TEMP="+home, "TMP="+home,
		"GOOS="+target, "GOARCH=amd64", "CGO_ENABLED=0",
		"GOTOOLCHAIN=local", "GOPROXY=off", "GOFLAGS=-mod=readonly",
	)
}
