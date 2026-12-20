package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

const (
	setStart         = "2026-01-01T00:00:00Z"
	setEnd           = "2026-02-01T00:00:00Z"
	setVersionSymbol = "github.com/witwave-ai/witself/internal/version.Version="
	setLinkFlags     = "-s -w -X " + setVersionSymbol + "1.2.3 -X github.com/witwave-ai/witself/internal/version.Commit=short"
)

var setCases = []struct {
	flag, role, name, format, member, command, program string
}{
	{"--app", "app", "witself-set-app_1.2.3_linux_amd64.tar.gz", "tar.gz", "witself", "set-app", "witself"},
	{"--service-host", "service_host", "witself-set-service-host_1.2.3_linux_amd64.zip", "zip", "service_host/witself-service-host", "service-host", "witself-service-host"},
	{"--server", "server", "witself-set-server_1.2.3_linux_amd64.zip", "zip", "server/witself-server", "server", "witself-server"},
	{"--worker", "worker", "witself-set-worker_1.2.3_linux_amd64.zip", "zip", "worker/witself-worker", "worker", "witself-worker"},
	{"--postgresql", "postgresql", "postgresql-16.16-linux-amd64.zip", "zip", "", "", ""},
}

type setFiles map[string]string

func (f setFiles) args() []string {
	args := []string{"set"}
	for _, key := range slices.Sorted(maps.Keys(f)) {
		args = append(args, key, f[key])
	}
	return args
}

func (f setFiles) fresh(t *testing.T) setFiles {
	files := maps.Clone(f)
	files["--out"] = filepath.Join(t.TempDir(), "component-set.json")
	return files
}

func (f setFiles) put(t *testing.T, flag, name string, raw []byte) {
	t.Helper()
	f[flag] = filepath.Join(t.TempDir(), name)
	writeFixture(t, f[flag], raw)
}

func (f setFiles) sums(t *testing.T) []string {
	t.Helper()
	var lines []string
	for _, flag := range []string{"--app", "--service-host", "--server", "--worker", "--postgresql", "--sbom", "--license"} {
		lines = append(lines, fixtureSum(readFixture(t, f[flag]))+"  "+filepath.Base(f[flag])+"\n")
	}
	return lines
}

func (f setFiles) rehash(t *testing.T) {
	t.Helper()
	f.put(t, "--checksums", "component-set-checksums.txt", []byte(strings.Join(f.sums(t), "")))
}

func (f setFiles) replace(t *testing.T, flag, name string, raw []byte) {
	t.Helper()
	f.put(t, flag, name, raw)
	f.rehash(t)
}

type setFixture struct {
	files    setFiles
	root     string
	programs map[string][]byte
	postgres []privatezip.Member
	key      *rsa.PrivateKey
}

// Keep the synthetic history and its index independent of any parent Git process.
func (f setFixture) childEnv() []string {
	base := slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "GIT_") })
	return append(base, "GIT_DIR="+filepath.Join(f.root, ".git"), "GIT_WORK_TREE="+f.root,
		"GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1", "XDG_CONFIG_HOME="+filepath.Join(f.root, ".git", "xdg"))
}

func (f setFixture) git(t *testing.T, input string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = f.root
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = f.childEnv()
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal("fixture history failed")
	}
	return strings.TrimSpace(string(raw))
}

func (f setFixture) initRepo(t *testing.T) {
	t.Helper()
	f.git(t, "", "init", "--template=", "--object-format=sha1", "--initial-branch=main")
	files := map[string]string{
		"go.mod":                      "module github.com/witwave-ai/witself\n\ngo 1.27.0\n",
		"internal/version/version.go": "package version\nvar Version, Commit string\n",
	}
	for _, c := range setCases[:4] {
		files["cmd/"+c.program+"/main.go"] = "package main\nimport \"github.com/witwave-ai/witself/internal/version\"\nfunc main() { println(version.Version) }\n"
	}
	var history strings.Builder
	history.WriteString("commit refs/heads/main\ncommitter Fixture <fixture@example.invalid> 1700000000 +0000\ndata 4\nbase\n")
	for name, body := range files {
		path := filepath.Join(f.root, filepath.FromSlash(name))
		commandFileCheck(t, os.MkdirAll(filepath.Dir(path), 0700))
		writeFixture(t, path, []byte(body))
		fmt.Fprintf(&history, "M 100644 inline %s\ndata %d\n%s\n", name, len(body), body)
	}
	f.git(t, history.String()+"\ndone\n", "fast-import", "--quiet")
	f.git(t, "", "read-tree", "HEAD")
	f.files["--commit"] = f.git(t, "", "rev-parse", "HEAD")
	if f.git(t, "", "status", "--porcelain") != "" {
		t.Fatal("fixture tree was not clean")
	}
}

func (f setFixture) build(t *testing.T, program, flags string, vcs bool) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), program)
	cmd := exec.CommandContext(t.Context(), "go", "build", fmt.Sprintf("-buildvcs=%t", vcs), "-ldflags="+flags, "-o", out, "./cmd/"+program)
	cmd.Dir = f.root
	cmd.Env = append(f.childEnv(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOPROXY=off", "GOWORK=off", "GOFLAGS=", "GOENV=off")
	if cmd.Run() != nil {
		t.Fatal("set program build failed")
	}
	return readFixture(t, out)
}

func setZip(t *testing.T, role string, members ...privatezip.Member) []byte {
	t.Helper()
	raw, err := privatezip.Archive(role, members)
	commandFileCheck(t, err)
	return raw
}

// Keep the archive at least as large as its unpacked contents, even for
// deliberately malformed inventories that the product packer would refuse.
func setProgramArchive(t *testing.T, role string, members []privatezip.Member) []byte {
	t.Helper()
	if role != "app" {
		return setZip(t, role, members...)
	}
	var buf bytes.Buffer
	z, err := gzip.NewWriterLevel(&buf, gzip.NoCompression)
	commandFileCheck(t, err)
	w := tar.NewWriter(z)
	for _, m := range members {
		commandFileCheck(t, w.WriteHeader(&tar.Header{
			Name: m.Name, Mode: int64(m.Mode), Size: int64(len(m.Data)), Format: tar.FormatUSTAR,
		}))
		_, err = w.Write(m.Data)
		commandFileCheck(t, err)
	}
	commandFileCheck(t, w.Close())
	commandFileCheck(t, z.Close())
	return buf.Bytes()
}

func setPostgres(t *testing.T) []privatezip.Member {
	t.Helper()
	stage, _ := commandFixture(t)
	var mapping struct {
		Members []struct{ Path, Mode string }
	}
	commandFileCheck(t, json.Unmarshal(readFixture(t, filepath.Join(stage, "stage.json")), &mapping))
	var members []privatezip.Member
	for _, row := range mapping.Members {
		mode := os.FileMode(0644)
		if row.Mode == "0755" {
			mode = 0755
		}
		body := readFixture(t, filepath.Join(stage, "members", filepath.FromSlash(row.Path)))
		members = append(members, privatezip.Member{Name: row.Path, Mode: mode, Data: body})
	}
	return members
}

func newSetFixture(t *testing.T) setFixture {
	t.Helper()
	f := setFixture{
		root: t.TempDir(), programs: make(map[string][]byte),
		files: setFiles{"--tag": "v1.2.3", "--issued-at": setStart, "--expires-at": setEnd},
	}
	f.initRepo(t)
	for _, c := range setCases[:4] {
		program := f.build(t, c.program, setLinkFlags, true)
		f.programs[c.role] = program
		dir := t.TempDir()
		source, out := filepath.Join(dir, c.program), filepath.Join(dir, c.name)
		writeFixture(t, source, program)
		args := []string{c.command, "--program", source, "--out", out}
		if c.role == "app" {
			channel := filepath.Join(dir, "witself_1.2.3_linux_amd64.tar.gz")
			writeFixture(t, channel, compressed(t, tarBody(t, program, nil)))
			args = append(args, "--channel-archive", channel)
		}
		var stderr bytes.Buffer
		if run(args, &stderr) != 0 || stderr.Len() != 0 {
			t.Fatal("program packing failed")
		}
		f.files[c.flag] = out
	}
	f.postgres = setPostgres(t)
	f.files.put(t, "--postgresql", setCases[4].name, setZip(t, "postgresql", f.postgres...))
	f.files.put(t, "--sbom", "release.spdx.json", []byte("sbom\n"))
	f.files.put(t, "--license", "LICENSE", []byte("license\n"))
	f.files.rehash(t)

	key, err := rsa.GenerateKey(rand.Reader, 3072)
	commandFileCheck(t, err)
	f.key = key
	pub, err := trust.PublicKeyFromRSA(&key.PublicKey)
	commandFileCheck(t, err)
	raw, err := json.Marshal(trust.Delegation{
		Kind: "delegation", FormatVersion: 1, Critical: []string{}, RootSequence: 1, DelegationSequence: 17,
		IssuedAt: setStart, ExpiresAt: setEnd, Keys: []trust.PublicKey{pub}, RevokedKeyIDs: []string{},
	})
	commandFileCheck(t, err)
	f.files.put(t, "--delegation", "authority.json", raw)
	return f
}
