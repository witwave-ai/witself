package install

import (
	"archive/zip"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func init() { localcell.DispatchProcessHelper() }

func fixtureBytes(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("fixture input unavailable")
	}
	return data
}
func fixtureWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if os.WriteFile(path, data, 0600) != nil {
		t.Fatal("cannot write fixture")
	}
}

func fixtureKey(t *testing.T, name string) *rsa.PrivateKey {
	t.Helper()
	data := fixtureBytes(t, filepath.Join("..", "trust", "testdata", "keys", "TEST-ONLY-"+name+".private.pem"))
	block, rest := pem.Decode(data)
	if block == nil || len(rest) != 0 || !strings.Contains(block.Type, "TEST-ONLY") {
		t.Fatal("test signing fixture missing")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	key, ok := parsed.(*rsa.PrivateKey)
	if err != nil || !ok {
		t.Fatal("unexpected test signing fixture")
	}
	return key
}

func writeSet(t *testing.T, dir string, set trust.ComponentSet) {
	t.Helper()
	doc, err := json.Marshal(set)
	if err != nil || len(doc) > trust.MaxComponentSetBytes {
		t.Fatal("invalid set size")
	}
	sig, err := trust.SignDocument(doc, set.Kind, fixtureKey(t, "release-1"))
	if err != nil {
		t.Fatal("cannot sign fixture")
	}
	fixtureWrite(t, filepath.Join(dir, "component-set.json"), doc)
	fixtureWrite(t, filepath.Join(dir, "component-set.json.sig.json"), sig)
}

func fixtureArchive(t *testing.T, dir, pgbin, build string, c *trust.Component) {
	t.Helper()
	path := filepath.Join(dir, c.Role+".zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal("cannot create archive")
	}
	z := zip.NewWriter(f)
	add := func(name, source string, mode fs.FileMode) {
		h := zip.FileHeader{Name: c.Role + "/" + name, Method: zip.Store}
		h.SetMode(mode)
		w, err := z.CreateHeader(&h)
		if err != nil {
			t.Fatal("cannot add member")
		}
		if source == "" {
			_, err = io.WriteString(w, "fixture")
		} else {
			in, openErr := os.Open(source)
			if openErr != nil {
				t.Fatal("missing fixture program")
			}
			_, err = io.Copy(w, in)
			_ = in.Close()
		}
		if err != nil {
			t.Fatal("cannot pack member")
		}
	}
	switch c.Role {
	case "postgresql":
		for _, program := range []string{"postgres", "pg_ctl", "initdb", "createdb", "psql", "pg_controldata"} {
			source := ""
			if pgbin != "" {
				source = filepath.Join(pgbin, program)
			}
			add("bin/"+program, source, 0755)
		}
		base := filepath.Dir(pgbin)
		if pgbin != "" {
			for _, sub := range []string{"lib", "share"} {
				tree := filepath.Join(base, sub)
				if _, err := os.Stat(tree); os.IsNotExist(err) {
					continue
				}
				err := filepath.WalkDir(tree, func(path string, entry fs.DirEntry, err error) error {
					if err != nil {
						return err
					}
					// LLVM development bitcode is not needed by the runtime.
					if entry.IsDir() && entry.Name() == "bitcode" {
						return fs.SkipDir
					}
					if !entry.Type().IsRegular() {
						return nil
					}
					rel, err := filepath.Rel(base, path)
					if err == nil {
						add(rel, path, 0644)
					}
					return err
				})
				if err != nil {
					t.Fatal("cannot enumerate postgres runtime")
				}
			}
		}
	case "app":
		add("witself", "", 0755)
	default:
		name := "witself-" + strings.ReplaceAll(c.Role, "_", "-")
		source := ""
		if pgbin != "" {
			source = filepath.Join(build, name)
			cmd := exec.CommandContext(t.Context(), "go", "build", "-o", source, "./cmd/"+name)
			cmd.Dir = "../../.."
			cmd.Env = append(os.Environ(), "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local")
			if cmd.Run() != nil {
				t.Fatal("cannot build " + name)
			}
		}
		add(name, source, 0755)
	}
	if z.Close() != nil || f.Close() != nil {
		t.Fatal("cannot finalize archive")
	}
	c.Archive, c.Inventory, err = trust.InspectArchive(t.Context(), path, "zip")
	if err != nil {
		t.Fatal("cannot inventory " + c.Role)
	}
	c.Ownership.PrivatePayloadPaths = nil
	for _, entry := range c.Inventory {
		c.Ownership.PrivatePayloadPaths = append(c.Ownership.PrivatePayloadPaths, entry.Path)
	}
}

func fixture(t *testing.T, pgbin string) (Request, trust.ComponentSet) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	dir, build := t.TempDir(), t.TempDir()
	vectors := filepath.Join("..", "trust", "testdata", "vectors")
	for _, name := range []string{"delegation.json", "delegation.json.sig.json"} {
		fixtureWrite(t, filepath.Join(dir, name), fixtureBytes(t, filepath.Join(vectors, "setup-"+name)))
	}
	set, err := trust.ParseComponentSet(fixtureBytes(t, filepath.Join(vectors, "positive-built-dist.json")))
	if err != nil {
		t.Fatal("cannot parse template")
	}
	for i := range set.Platforms[0].Components {
		fixtureArchive(t, dir, pgbin, build, &set.Platforms[0].Components[i])
	}
	now := time.Now().UTC().Truncate(time.Second)
	set.IssuedAt = now.Add(-time.Minute).Format(time.RFC3339)
	set.ExpiresAt = now.Add(time.Hour).Format(time.RFC3339)
	set.Platforms[0].GlibcFloor = "2.17"
	writeSet(t, dir, set)
	key, err := trust.PublicKeyFromRSA(&fixtureKey(t, "root-a").PublicKey)
	if err != nil {
		t.Fatal("cannot prepare test root")
	}
	root := filepath.Join(t.TempDir(), "cell")
	cleanupGeneration(t, root)
	return Request{Root: root, SetDir: dir, Roots: []trust.PublicKey{key}, Clock: trust.Clock{Trusted: true, Now: now}, Expiry: now.Add(48 * time.Hour)}, set
}

func cleanupGeneration(t *testing.T, root string) {
	t.Helper()
	t.Cleanup(func() {
		_ = filepath.WalkDir(filepath.Join(root, "payload"), func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0700)
			}
			return err
		})
	})
}
