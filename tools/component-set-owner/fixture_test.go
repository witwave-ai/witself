//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/apppacker"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

const (
	commit   = "0123456789abcdef0123456789abcdef01234567"
	repair   = "abcdef0123456789abcdef0123456789abcdef01"
	pg       = "postgresql-16.17-linux-amd64.zip"
	testRepo = "witwave-ai/witself"
)

var names = []string{"checksums.txt", "checksums.txt.sigstore.json", "component-set-checksums.txt", "component-set-checksums.txt.sigstore.json", "component-set.sbom.json", "component-set-licenses.txt",
	"witself-set-app_0.0.999_linux_amd64.tar.gz", "witself-set-service-host_0.0.999_linux_amd64.zip", "witself-set-server_0.0.999_linux_amd64.zip", "witself-set-worker_0.0.999_linux_amd64.zip", pg}
var epoch = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

type fixture struct {
	t                 *testing.T
	dir, source, tool string
	count             int
	keys              []*rsa.PrivateKey
	release           map[string][]byte
	now               time.Time
	doc               trust.ComponentSet
	uploads, calls    []string
	fail              int
	after             bool
	moved             bool
	metadata          []byte
	pages             []byte
	roots             []trust.PublicKey
	modify            func(*debug.BuildInfo)
	change            func(*fixture)
	download          func(string)
	listingHook       func()
	candidate         string
}

var keysOnce = sync.OnceValues(func() ([]*rsa.PrivateKey, error) {
	var keys []*rsa.PrivateKey
	for range 4 {
		k, _, err := newKey()
		if err != nil {
			return nil, err
		}
		keys = append(keys, k)
	}
	return keys, nil
})

func fixtureFor(t *testing.T, n int) *fixture {
	t.Helper()
	keys, err := keysOnce()
	must(t, err)
	f := &fixture{t: t, candidate: commit, dir: t.TempDir(), source: t.TempDir(), keys: keys, count: n, now: epoch, release: map[string][]byte{}}
	for _, name := range names[:6] {
		f.release[name] = []byte("data " + name)
	}
	f.release["unrelated"] = []byte("other")
	f.makeComponents()
	f.authority(365*day, 365*day, false)
	return f
}

func (f *fixture) clone(t *testing.T) *fixture {
	g := *f
	g.t = t
	g.release = maps.Clone(f.release)
	g.uploads = slices.Clone(f.uploads)
	g.dir = t.TempDir()
	g.calls = nil
	must(t, os.CopyFS(g.dir, os.DirFS(f.dir)))
	must(t, filepath.WalkDir(g.dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			return os.Chmod(path, 0700)
		}
		return err
	}))
	return &g
}

func (f *fixture) buildCeremony() {
	t := f.t
	f.tool = filepath.Join(t.TempDir(), ceremony)
	cmd := exec.CommandContext(t.Context(), "go", "build", "-o", f.tool, "../trust-ceremony")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ceremony build: %v %s", err, b)
	}
}

func (f *fixture) makeComponents() {
	t := f.t
	platform := trust.Platform{OS: "linux", Arch: "amd64", MinOS: "linux", GlibcFloor: "2.35"}
	for i, role := range []string{"app", "service_host", "server", "worker", "postgresql"} {
		name := names[i+6]
		data := []byte("example " + role)
		format := "zip"
		var b []byte
		var err error
		if role == "app" {
			format = "tar.gz"
			b, err = apppacker.Pack(data)
		} else {
			b, err = privatezip.Archive(role, []privatezip.Member{{Name: role + "/program", Mode: 0755, Data: data}})
		}
		must(t, err)
		f.release[name] = b
		path := filepath.Join(f.source, name)
		must(t, write(path, b))
		a, inv, err := trust.InspectArchive(t.Context(), path, format)
		must(t, err)
		c := trust.Component{Role: role, Version: "0.0.999", Archive: a, Inventory: inv, DependsOn: []string{}, RequiredExtensions: []trust.Extension{}, Ownership: trust.Ownership{PackageOwnedPaths: []string{inv[0].Path}, PrivatePayloadPaths: []string{}}}
		if role == "postgresql" {
			c.Version = "16.17"
			c.PostgreSQL = &trust.PostgreSQL{Major: 16, Version: c.Version, Distribution: "test", Build: "test", RuntimeLibraries: []string{}, DataLayoutVersion: 1}
		}
		platform.Components = append(platform.Components, c)
	}
	f.doc = trust.ComponentSet{FormatVersion: 1, Critical: []string{}, Kind: "component_set", RootSequence: uint64(f.count + 1), DelegationSequence: 4, ReleaseSequence: 999, ReleaseTag: testTag, Channel: "stable",
		Source: trust.Source{Repository: "https://github.com/" + testRepo, Commit: commit}, Provenance: trust.Provenance{ChecksumsSHA256: sum(f.release[setChecks]), SigstoreBundle: setChecks + bundle}, License: license, SBOM: sbom, Rollback: trust.Rollback{AllowedTargets: []uint64{}}, Platforms: []trust.Platform{platform}}
}

func (f *fixture) pub(i int) trust.PublicKey {
	p, err := trust.PublicKeyFromRSA(&f.keys[i].PublicKey)
	must(f.t, err)
	return p
}

func (f *fixture) put(name string, b []byte) {
	must(f.t, os.WriteFile(filepath.Join(f.source, name), b, 0600))
}

func (f *fixture) authority(life, rotationLife time.Duration, revoked bool) {
	t := f.t
	f.put(rootFile, keyPEM(t, f.keys[0]))
	f.put(releaseFile, keyPEM(t, f.keys[len(f.keys)-1]))
	start := epoch.Add(-day).Format(time.RFC3339)
	for i := range f.count {
		r := trust.RootRotation{FormatVersion: 1, Critical: []string{}, Kind: "root_rotation", RootSequence: uint64(i + 1), NewSequence: uint64(i + 2), IssuedAt: start, ExpiresAt: epoch.Add(rotationLife).Format(time.RFC3339), NewRoot: f.pub(i + 1)}
		raw := encode(t, r)
		signature, err := trust.SignDocument(raw, r.Kind, f.keys[i], f.keys[i+1])
		must(t, err)
		f.put(rotation(i), raw)
		f.put(rotation(i)+sig, signature)
	}
	d := trust.Delegation{FormatVersion: 1, Critical: []string{}, Kind: "delegation", RootSequence: uint64(f.count + 1), DelegationSequence: 4, IssuedAt: start, ExpiresAt: epoch.Add(life).Format(time.RFC3339), Keys: []trust.PublicKey{f.pub(len(f.keys) - 1)}, RevokedKeyIDs: []string{}}
	if revoked {
		d.RevokedKeyIDs = []string{f.pub(len(f.keys) - 1).KeyID}
	}
	data := encode(t, d)
	signature, err := trust.SignDocument(data, "delegation", f.keys[f.count])
	must(t, err)
	f.put(delegationFile, data)
	f.put(delegationFile+sig, signature)
}

func (f *fixture) path(parts ...string) string {
	return filepath.Join(f.dir, testTag, filepath.Join(parts...))
}

func (f *fixture) args(action string, extra ...string) []string {
	args := []string{action, "--dir", f.dir, "--tag", testTag}
	src := func(name string) string { return filepath.Join(f.source, name) }
	if action == "prepare" {
		args = append(args, "--commit", f.candidate, "--clone", f.source, "--root", src(rootFile), "--release-key", src(releaseFile), "--delegation", src(delegationFile))
		for i := range f.count {
			args = append(args, "--rotation", src(rotation(i)))
		}
	}
	return append(args, extra...)
}

func (f *fixture) record(path string) (*debug.BuildInfo, error) {
	exe, err := os.Executable()
	must(f.t, err)
	name := filepath.Base(path)
	if path == exe {
		name = command
	}
	rev := repair
	if name == builder {
		rev = f.candidate
	}
	b := &debug.BuildInfo{Path: pkg + name, Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: rev}, {Key: "vcs.modified", Value: "false"}}}
	if f.modify != nil {
		f.modify(b)
	}
	return b, nil
}

func (f *fixture) execute(args []string) (string, error) {
	p := programs{f.run, func() time.Time { return f.now }, func() ([]trust.PublicKey, error) { return f.roots, nil }, f.record}
	var out bytes.Buffer
	err := p.execute(f.t.Context(), args, &out)
	return out.String(), err
}

func (f *fixture) invoke(code, action string, extra ...string) string {
	f.t.Helper()
	out, err := f.execute(f.args(action, extra...))
	if code != "" {
		if err == nil || !strings.HasPrefix(err.Error(), code+": ") {
			f.t.Fatalf("%s: expected %s, got %v", action, code, err)
		}
	} else {
		must(f.t, err)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		last := lines[len(lines)-1]
		if !strings.HasPrefix(last, "next: ") && !strings.HasPrefix(last, "complete: ") {
			f.t.Fatal("missing final direction")
		}
	}
	return out
}

func (f *fixture) wantUploads() []string {
	var files []string
	for i := 1; i <= f.count; i++ {
		name := fmt.Sprintf("root-rotation-%d.json", i)
		files = append(files, name, name+".sig.json")
	}
	return append(files, "delegation.json", "delegation.json.sig.json", "component-set.json", "component-set.json.sig.json")
}

func (f *fixture) run(ctx context.Context, dir, name string, args ...string) ([]byte, int) {
	f.t.Helper()
	id := filepath.Base(name) + " " + args[0]
	if name == "gh" {
		id += " " + args[1]
	}
	f.calls = append(f.calls, id)
	fail := len(f.calls) == f.fail
	if fail && !f.after {
		return nil, 7
	}
	b, status := f.effect(ctx, dir, name, args)
	if fail {
		return nil, 7
	}
	return b, status
}

func (f *fixture) effect(ctx context.Context, dir, name string, args []string) ([]byte, int) {
	t := f.t
	t.Helper()
	check := func(wantDir, wantName string, want ...string) {
		t.Helper()
		if dir != wantDir || name != wantName || !slices.Equal(args, want) {
			t.Fatalf("unexpected invocation of %s %s in %s", name, args[0], filepath.Base(dir))
		}
	}
	tmp := func(path string) string {
		t.Helper()
		if filepath.Dir(path) != f.path() || !strings.HasPrefix(filepath.Base(path), ".new-") {
			t.Fatal("expected a fresh work directory")
		}
		return path
	}
	exe, err := os.Executable()
	must(t, err)
	bin := filepath.Dir(exe)
	const ref = "refs/tags/" + testTag
	const apiPath = "repos/" + testRepo
	switch name {
	case "git":
		switch args[2] {
		case "merge-base":
			check(f.path(), "git", "-C", f.source, "merge-base", "--is-ancestor", f.candidate, "refs/remotes/origin/main")
		case "cat-file":
			check(f.path(), "git", "-C", f.source, "cat-file", "blob", f.candidate+":install.sh")
			return []byte("test installer"), 0
		default:
			t.Fatal("unexpected git call")
		}
	case "gh":
		switch args[0] {
		case "api":
			switch args[1] {
			case apiPath + "/commits/" + testTag:
				check(f.path(), "gh", "api", args[1], "--jq", ".sha")
				if f.moved {
					return []byte(repair), 0
				}
				return []byte(commit + "\n"), 0
			case apiPath + "/releases/tags/" + testTag:
				check(f.path(), "gh", "api", args[1])
				if f.metadata != nil {
					return f.metadata, 0
				}
				return []byte(`{"id":8123,"tag_name":"v0.0.999","prerelease":false,"draft":false}`), 0
			case "--paginate":
				check(f.path(), "gh", "api", "--paginate", "--slurp", apiPath+"/releases/8123/assets?per_page=100")
				if f.listingHook != nil {
					f.listingHook()
				}
				if f.pages != nil {
					return f.pages, 0
				}
				var page []asset
				for n, b := range f.release {
					page = append(page, asset{n, int64(len(b)), "sha256:" + sum(b), "uploaded"})
				}
				return encode(t, [][]asset{page[:2], page[2:]}), 0
			default:
				t.Fatal("unexpected API call")
			}
		case "release":
			switch args[1] {
			case "download":
				files := names
				if len(args) == 9 {
					files = []string{docFile}
					if args[8] == docFile+sig {
						files = []string{docFile + sig}
					}
				} else if len(args) > 7+2*len(names) {
					files = append(slices.Clone(names), f.wantUploads()...)
				}
				want := []string{"release", "download", testTag, "--repo", testRepo, "--dir", "."}
				for _, n := range files {
					want = append(want, "--pattern", n)
				}
				check(tmp(dir), "gh", want...)
				for _, n := range files {
					must(t, write(filepath.Join(dir, n), f.release[n]))
				}
				if f.download != nil {
					f.download(dir)
				}
			case "upload":
				n := args[3]
				check(f.path("signed"), "gh", "release", "upload", testTag, n, "--repo", testRepo)
				if _, ok := f.release[n]; ok {
					t.Fatal("duplicate upload")
				}
				f.uploads = append(f.uploads, n)
				f.release[n] = load(t, filepath.Join(dir, n))
				if f.change != nil {
					f.change(f)
				}
			default:
				t.Fatal("unexpected release call")
			}
		case "attestation":
			index := 0
			for j := len(f.calls) - 2; j >= 0 && f.calls[j] == "gh attestation verify"; j-- {
				index++
			}
			if index >= 5 || args[2] != names[6+index] {
				t.Fatal("wrong archive")
			}
			check(tmp(dir), "gh", "attestation", "verify", args[2], "--repo", testRepo, "--signer-workflow", testRepo+"/.github/workflows/component-set.yml", "--signer-digest", commit, "--source-ref", ref, "--source-digest", commit, "--deny-self-hosted-runners")
			if !regular(filepath.Join(dir, args[2]), 1<<20) {
				t.Fatal("attestation outside download")
			}
		default:
			t.Fatal("unexpected gh call")
		}
	case "cosign":
		file, workflow, trigger := "checksums.txt", "release.yml", "push"
		if len(f.calls) > 1 && f.calls[len(f.calls)-2] == "cosign verify-blob" {
			file, workflow, trigger = "component-set-checksums.txt", "component-set.yml", "workflow_dispatch"
		}
		check(tmp(dir), "cosign", "verify-blob", "--bundle", file+".sigstore.json", "--certificate-identity", "https://github.com/"+testRepo+"/.github/workflows/"+workflow+"@"+ref, "--certificate-oidc-issuer", "https://token.actions.githubusercontent.com", "--certificate-github-workflow-repository", testRepo, "--certificate-github-workflow-ref", ref, "--certificate-github-workflow-sha", commit, "--certificate-github-workflow-trigger", trigger, file)
		if !regular(filepath.Join(dir, file), 1<<20) {
			t.Fatal("cosign outside download")
		}
	case filepath.Join(bin, "component-release"):
		dst := filepath.Join(tmp(filepath.Dir(args[28])), docFile)
		file := func(i int) string { return f.path("files", names[i]) }
		check(f.path(), name, "set", "--app", file(6), "--service-host", file(7), "--server", file(8), "--worker", file(9), "--postgresql", file(10), "--checksums", file(2), "--sbom", file(4), "--license", file(5), "--delegation", f.path("inputs", "delegation.json"), "--tag", testTag, "--commit", commit, "--issued-at", args[24], "--expires-at", args[26], "--out", dst)
		doc := f.doc
		doc.IssuedAt, doc.ExpiresAt = args[24], args[26]
		must(t, write(dst, encode(t, doc)))
		must(t, write(dst+".info.json", []byte("{}")))
	case filepath.Join(bin, "trust-ceremony"):
		folder := tmp(filepath.Dir(args[4]))
		doc := filepath.Join(folder, docFile)
		check(f.path(), name, "assemble", "--kind", "component_set", "--in", doc, "--out", doc+".sig.json", "--public-key", f.path("inputs", "release.pem"), "--signature", filepath.Join(f.dir, "signature"), "--delegation", filepath.Join(folder, "delegation.json"))
		return outside(ctx, dir, f.tool, args...)
	default:
		t.Fatalf("unexpected program %s", name)
	}
	return nil, 0
}

func (f *fixture) result(name string) []byte {
	var b strings.Builder
	fmt.Fprintln(&b, "Linux x86_64")
	fmt.Fprintln(&b, f.now.Format(time.RFC3339))
	for _, file := range []string{docFile, docFile + sig, rootFile} {
		fmt.Fprintf(&b, "%s  %s\n", sum(load(f.t, f.path(name, file))), file)
	}
	fmt.Fprintf(&b, "%s  installed/witself\naccepted\nwitself 0.0.999 (commit 0123456, built today)\n", sum([]byte("example app")))
	return []byte(b.String())
}

func (f *fixture) step(i int) []string {
	t := f.t
	switch i {
	case 0:
		return f.args("prepare")
	case 1:
		return f.args("rehearse")
	case 2, 5:
		name, action := "rehearsal", "rehearse"
		if i == 5 {
			name, action = "published", "finish"
		}
		result := filepath.Join(f.dir, "result")
		must(t, os.WriteFile(result, f.result(name), 0600))
		return f.args(action, "--result", result)
	case 3:
		digest := sha256.Sum256(load(t, f.path("document", docFile)))
		raw, err := rsa.SignPKCS1v15(nil, f.keys[len(f.keys)-1], crypto.SHA256, digest[:])
		must(t, err)
		path := filepath.Join(f.dir, "signature")
		must(t, os.WriteFile(path, raw, 0600))
		return f.args("finish", "--signature", path)
	default:
		return f.args("finish", "--publish", testTag+":"+sum(load(t, f.path("document", docFile))))
	}
}
