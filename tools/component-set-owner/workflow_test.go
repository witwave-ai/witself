//go:build linux || darwin

package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func (f *fixture) advance(first, last int) {
	f.t.Helper()
	exe, err := os.Executable()
	must(f.t, err)
	for i := first; i <= last; i++ {
		out, err := f.execute(f.step(i))
		must(f.t, err)
		if i == 5 {
			digest := sum(load(f.t, f.path("document", docFile)))
			if !strings.HasSuffix(out, "complete: "+testTag+" "+digest+"\n") || !slices.Equal(f.uploads, f.wantUploads()) {
				f.t.Fatal("completion or upload order")
			}
		} else if !strings.Contains(out, "\nnext: "+quote(exe)+" ") {
			f.t.Fatal("missing next command")
		}
	}
}

func (f *fixture) clean() {
	t := f.t
	must(t, filepath.WalkDir(f.path(), func(path string, e os.DirEntry, err error) error {
		must(t, err)
		if strings.HasPrefix(e.Name(), ".new-") {
			t.Fatal("scratch entry survived")
		}
		if e.IsDir() {
			s, err := e.Info()
			must(t, err)
			if s.Mode().Perm() != 0700 {
				t.Fatal("directory permissions")
			}
		} else if bytes.Contains(load(t, path), []byte("PRIVATE KEY")) {
			t.Fatal("private key persisted")
		}
		return nil
	}))
}

func TestWorkflow(t *testing.T) {
	for _, n := range []int{0, 2} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			f := fixtureFor(t, n)
			f.buildCeremony()
			out := f.invoke("", "prepare")
			if !strings.Contains(out, repair) || !strings.Contains(out, "This build holds no production root.") {
				t.Fatal("revision or root warning")
			}
			want := []string{"git -C", "git -C", "gh api repos/" + testRepo + "/commits/" + testTag, "gh api repos/" + testRepo + "/releases/tags/" + testTag, "gh api --paginate", "gh release download", "cosign verify-blob", "cosign verify-blob"}
			for range 5 {
				want = append(want, "gh attestation verify")
			}
			if !slices.Equal(f.calls, append(want, "component-release set")) {
				t.Fatal("prepare calls")
			}
			f.advance(1, 1)
			f.clean()
			raw := load(t, f.path("document", docFile))
			if !matches(f.path("rehearsal", docFile), raw) || !matches(f.path("rehearsal", names[6]), f.release[names[6]]) {
				t.Fatal("rehearsal changed inputs")
			}
			if _, err := public(f.path("rehearsal", rootFile), testLabel); err != nil {
				t.Fatal("test root label")
			}
			for i := range n {
				r, err := trust.ParseRootRotation(load(t, f.path("rehearsal", rotation(i))))
				must(t, err)
				if r.NewRoot == f.pub(i+1) || r.NewSequence != uint64(i+2) || r.ExpiresAt != epoch.Add(365*day).Format(time.RFC3339) {
					t.Fatal("test rotation")
				}
			}
			first := f.result("rehearsal")
			f.advance(1, 2)
			f.now = f.now.Add(time.Hour)
			sheet, err := f.execute(f.step(2))
			must(t, err)
			for _, s := range []string{testTag, commit, "root sequence:", "delegation sequence: 4", "release sequence: 999", f.pub(0).KeyID, f.pub(3).KeyID, f.path("document", docFile), sum(raw), "issue:", "expiry:", "whole days left: 179", "now:", "RSASSA-PKCS1-v1_5", "384 raw bytes", "--signature"} {
				if !strings.Contains(sheet, s) {
					t.Fatal("missing signing detail")
				}
			}
			for _, file := range names[6:] {
				if !strings.Contains(sheet, fmt.Sprintf("%s %d %s", file, len(f.release[file]), sum(f.release[file]))) {
					t.Fatal("archive omitted from signing sheet")
				}
			}
			if !matches(f.path("rehearsal-result.txt"), first) {
				t.Fatal("first rehearsal result overwritten")
			}
			out, err = f.execute(f.step(3))
			must(t, err)
			if len(f.uploads) != 0 || strings.Count(out, " missing\n") != len(f.wantUploads()) || !strings.Contains(out, "--publish "+testTag+":"+sum(raw)) {
				t.Fatal("unsigned upload or missing confirmation")
			}
			f.calls = nil
			f.advance(4, 5)
			// Initial release and document, one complete refresh per upload,
			// a final refresh, download and the result preflight.
			apiCalls := want[2:5]
			check := append(slices.Clone(apiCalls), "component-release set")
			trace := slices.Clone(check)
			for range f.wantUploads() {
				trace = append(trace, apiCalls...)
				trace = append(trace, "gh release upload")
			}
			trace = append(trace, apiCalls...)
			trace = append(trace, "gh release download")
			trace = append(trace, check...)
			if !slices.Equal(trace, f.calls) {
				t.Fatal("publish and result call order")
			}
			f.calls = nil
			again, err := f.execute(f.step(4))
			must(t, err)
			if len(f.calls) != 7 || strings.Count(again, " present\n") != len(f.wantUploads()) || !slices.Equal(f.uploads, f.wantUploads()) {
				t.Fatal("publish retry")
			}
			for _, name := range append(slices.Clone(names), f.wantUploads()...) {
				if !matches(f.path("published", name), f.release[name]) {
					t.Fatal("changed published copy")
				}
			}
			f.clean()
		})
	}
}

// Each case starts at the previous successful command. Only the failed command
// and its successors run again. Even an upload that returned failure may exist.
func TestInterrupted(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	interruptSteps(t, f, 0, 5)
	// The rotation pairs add four uploads and their release reads.
	rotated := fixtureFor(t, 2)
	rotated.tool = f.tool
	rotated.advance(0, 3)
	interruptSteps(t, rotated, 4, 4)
}

func interruptSteps(t *testing.T, f *fixture, first, last int) {
	for step := first; step <= last; step++ {
		before := f.clone(t)
		f.calls = nil
		f.advance(step, step)
		for index, call := range f.calls {
			for _, after := range []bool{false, true} {
				t.Run(fmt.Sprintf("rotations-%d-step-%d-call-%d-%s-after-%t", f.count, step, index+1, call, after), func(t *testing.T) {
					g := before.clone(t)
					g.fail, g.after = index+1, after
					_, err := g.execute(g.step(step))
					if err == nil || len(g.calls) != index+1 {
						t.Fatal("failed call did not stop immediately")
					}
					g.clean()
					original, _ := os.ReadFile(g.path("document", docFile))
					g.fail = 0
					g.now = g.now.Add(time.Hour)
					g.advance(step, 5)
					if original != nil && !matches(g.path("document", docFile), original) {
						t.Fatal("document changed across retry")
					}
					g.clean()
				})
			}
		}
	}
}

func TestBetweenUploads(t *testing.T) {
	f := fixtureFor(t, 2)
	f.buildCeremony()
	f.advance(0, 3)
	for at := 1; at < len(f.wantUploads()); at++ {
		for _, tc := range []struct {
			name, code string
			change     func(*fixture)
		}{
			{"tag", "tag_moved", func(g *fixture) { g.moved = true }},
			{"draft", "release_state", func(g *fixture) {
				g.metadata = []byte(`{"id":8123,"tag_name":"v0.0.999","prerelease":false,"draft":true}`)
			}},
			{"archive", "release_changed", func(g *fixture) { g.release[pg] = []byte("changed") }},
			{"ours", "release_changed", func(g *fixture) { g.release[g.wantUploads()[at]] = []byte("collision") }},
			{"rotation", "release_changed", func(g *fixture) { g.release["root-rotation-9.json"] = []byte("unexpected") }},
			{"partial", "asset_unfinished", func(g *fixture) { g.release[g.wantUploads()[at]] = nil }},
		} {
			t.Run(fmt.Sprintf("%d-%s", at, tc.name), func(t *testing.T) {
				g := f.clone(t)
				g.change = func(h *fixture) {
					if len(h.uploads) == at {
						tc.change(h)
					}
				}
				_, err := g.execute(g.step(4))
				if err == nil || !strings.HasPrefix(err.Error(), tc.code+":") || len(g.uploads) != at {
					t.Fatalf("late or missing refusal: %v", err)
				}
			})
		}
	}
}

func TestRecoverDocument(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 4)
	old := load(t, f.path("document", docFile))
	f.now = f.now.Add(100 * day)
	f.dir = t.TempDir()
	f.advance(0, 0)
	if !matches(f.path("document", docFile), old) {
		t.Fatal("published dates not recovered")
	}
	f.advance(1, 5)
}

func TestFolderSafety(t *testing.T) {
	f := fixtureFor(t, 0)
	must(t, os.Mkdir(f.path(), 0700))
	abandoned := f.path(".new-abandoned")
	must(t, os.Mkdir(abandoned, 0700))
	must(t, write(filepath.Join(abandoned, docFile), []byte("stale")))
	g := *f
	g.now = epoch.Add(time.Hour)
	done := make(chan error, 2)
	for _, h := range []*fixture{f, &g} {
		go func() { _, err := h.execute(h.step(0)); done <- err }()
	}
	a, b := <-done, <-done
	if a != nil && b != nil {
		t.Fatalf("neither prepare succeeded: %v and %v", a, b)
	}
	if !matches(filepath.Join(abandoned, docFile), []byte("stale")) {
		t.Fatal("removed another call's directory")
	}
	f.now = g.now
	f.invoke("", "prepare")
	must(t, os.Chmod(f.path("files"), 0755))
	f.invoke("file", "rehearse")
	must(t, os.Chmod(f.path("files"), 0700))
	must(t, os.Remove(f.path("document", docFile+".info.json")))
	f.invoke("document", "rehearse")
}

func TestRehearsalVerification(t *testing.T) {
	for _, test := range []string{"tag", "platform", "inventory"} {
		t.Run(test, func(t *testing.T) {
			f := fixtureFor(t, 0)
			want := "signature"
			switch test {
			case "tag":
				f.doc.ReleaseTag = "v0.0.998"
			case "platform":
				f.doc.Platforms[0].Arch = "arm64"
			case "inventory":
				want = "document"
				f.doc.Platforms[0].Components[4].Inventory[0].SHA256 = sum([]byte("other"))
			}
			f.advance(0, 0)
			f.invoke(want, "rehearse")
			if _, err := os.Stat(f.path("rehearsal")); !os.IsNotExist(err) {
				t.Fatal("bad rehearsal preserved")
			}
		})
	}
}

func TestPublishChecks(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 2)
	collision := f.clone(t)
	collision.release[docFile+sig] = []byte("other envelope")
	_, err := collision.execute(collision.step(3))
	if err == nil || !strings.HasPrefix(err.Error(), "release_changed:") {
		t.Fatal("ignored existing envelope")
	}
	f.advance(3, 3)
	for _, name := range []string{delegationFile, docFile + sig} {
		g := f.clone(t)
		must(t, os.WriteFile(g.path("signed", name), []byte("changed"), 0600))
		_, err = g.execute(g.step(4))
		if err == nil || !strings.HasPrefix(err.Error(), "signature:") || len(g.uploads) != 0 {
			t.Fatal("published modified chain")
		}
	}
	g := f.clone(t)
	g.download = func(dir string) { must(t, os.WriteFile(filepath.Join(dir, pg), []byte("bad download"), 0600)) }
	_, err = g.execute(g.step(4))
	if err == nil || !strings.HasPrefix(err.Error(), "release_changed:") {
		t.Fatal("ignored second download")
	}
	g.download = nil
	g.advance(4, 5)
	f.change = func(h *fixture) {
		if len(h.uploads) == 1 {
			delete(h.release, delegationFile)
		}
	}
	_, err = f.execute(f.step(4))
	if err == nil || len(f.uploads) != 1 {
		t.Fatal("uploaded after predecessor disappeared")
	}
}

func TestUploadRace(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 3)
	reads := 0
	f.listingHook = func() {
		reads++
		if reads == 2 {
			f.release[delegationFile] = load(t, f.path("signed", delegationFile))
		}
	}
	_, err := f.execute(f.step(4))
	must(t, err)
	if !slices.Equal(f.uploads, f.wantUploads()[1:]) {
		t.Fatal("overwrote concurrent upload")
	}
}

func TestPostAssemblyVerification(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 2)
	// Simulate a successful external call whose output was subsequently damaged.
	p := programs{f.run, func() time.Time { return f.now }, func() ([]trust.PublicKey, error) { return nil, nil }, f.record}
	p.run = func(ctx context.Context, dir, name string, args ...string) ([]byte, int) {
		data, status := f.run(ctx, dir, name, args...)
		if filepath.Base(name) == ceremony && status == 0 {
			must(t, os.WriteFile(args[6], []byte("corrupt"), 0600))
		}
		return data, status
	}
	err := p.execute(t.Context(), f.step(3), io.Discard)
	if err == nil || !strings.HasPrefix(err.Error(), "signature:") {
		t.Fatal("trusted assembler exit without verifying chain")
	}
	if _, err = os.Stat(f.path("signed")); !os.IsNotExist(err) {
		t.Fatal("committed corrupt envelope")
	}
}

func TestDownloadedChain(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	f.advance(0, 3)
	o, err := parse(f.step(4))
	must(t, err)
	w := owner{options: o, ctx: t.Context(), work: f.path(), inputs: f.path("inputs"), now: f.now, programs: programs{run: f.run},
		files: names, assets: map[string]asset{}, raw: load(t, f.path("document", docFile)), chain: authority{root: f.pub(0), signer: f.pub(3)}}
	for _, name := range f.wantUploads() {
		f.release[name] = load(t, f.path("signed", name))
	}
	// Isolate the second verifier. Even a matching transfer cannot substitute
	// for a signature check on the downloaded bytes.
	f.release[docFile+sig] = []byte("broken")
	for name, b := range f.release {
		w.assets[name] = asset{name, int64(len(b)), "sha256:" + sum(b), "uploaded"}
	}
	if err = w.published(); err == nil || !strings.HasPrefix(err.Error(), "signature:") {
		t.Fatal("downloaded chain not verified")
	}
}
