//go:build linux || darwin

package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestArguments(t *testing.T) {
	dir := t.TempDir()
	f := fixture{dir: dir, source: dir, count: 1}
	bad := func(args []string) {
		t.Helper()
		if _, err := parse(args); err == nil || !strings.HasPrefix(err.Error(), "arguments:") {
			t.Fatal("invalid arguments accepted")
		}
	}
	for _, a := range [][]string{nil, {"bogus"}, f.args("finish"), f.args("finish", "--publish", "x", "--signature", dir), f.args("rehearse", "--root", dir), f.args("prepare", "--extra", dir), f.args("prepare", "--root"), {"rehearse", "--tag", testTag, "--dir", dir + "/missing"}} {
		bad(a)
	}
	for _, args := range [][]string{f.args("prepare"), f.args("finish", "--result", dir), f.args("finish", "--signature", dir), f.args("finish", "--publish", "x"), f.args("rehearse", "--result", dir)} {
		for i := 1; i < len(args); i += 2 {
			flag := args[i]
			if flag != "--rotation" {
				bad(append(slices.Clone(args), args[i:i+2]...))
				if args[0] != "rehearse" || flag != "--result" {
					bad(slices.Delete(slices.Clone(args), i, i+2))
				}
			}
			values := []string{""}
			switch flag {
			case "--tag":
				values = append(values, "1.2.3", "v01.2.3", "v1.00.3", "v1.2.03", "v1.2", "v1.2.3-pre")
			case "--commit":
				values = append(values, strings.ToUpper(commit), commit[1:], commit+"0", strings.Repeat("g", 40))
			case "--publish": // Nonempty values need the checked document.
			default:
				values = append(values, "relative", dir+"/../x", dir+"/", dir+"\n")
			}
			for _, v := range values {
				a := slices.Clone(args)
				a[i+1] = v
				bad(a)
			}
		}
	}
}

func TestPrograms(t *testing.T) {
	f := fixtureFor(t, 0)
	for _, name := range []string{command, ceremony, builder} {
		for _, kind := range []string{"path", "missing", "malformed", "dirty", "unspecified", "mismatch"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				g := f.clone(t)
				g.modify = func(b *debug.BuildInfo) {
					if b.Path != pkg+name {
						return
					}
					switch kind {
					case "path":
						b.Path = "example.org/wrong"
					case "missing":
						b.Settings = b.Settings[1:]
					case "malformed":
						b.Settings[0].Value = "short"
					case "dirty":
						b.Settings[1].Value = "true"
					case "unspecified":
						b.Settings = b.Settings[:1]
					case "mismatch":
						b.Settings[0].Value = strings.Repeat("f", 40)
					}
				}
				g.invoke("tools", "prepare")
				if len(g.calls) != 0 {
					t.Fatal("program validation too late")
				}
			})
		}
	}
}

func TestProgramsTogether(t *testing.T) {
	for _, rev := range []string{"", "short"} {
		f := fixtureFor(t, 0)
		f.modify = func(info *debug.BuildInfo) {
			if info.Path != pkg+builder {
				info.Settings[0].Value = rev
			}
		}
		f.invoke("tools", "prepare")
	}
}

func TestAuthority(t *testing.T) {
	for _, tc := range []struct {
		name string
		bad  func(*fixture)
	}{
		{"root note", func(f *fixture) { f.put(rootFile, append([]byte("note\n"), keyPEM(t, f.keys[0])...)) }},
		{"release note", func(f *fixture) { f.put(releaseFile, append(keyPEM(t, f.keys[3]), '\n')) }},
		{"two blocks", func(f *fixture) { f.put(rootFile, bytes.Repeat(keyPEM(t, f.keys[0]), 2)) }},
		{"label", func(f *fixture) {
			f.put(rootFile, bytes.ReplaceAll(keyPEM(t, f.keys[0]), []byte("PUBLIC KEY"), []byte(testLabel)))
		}},
		{"wrong root", func(f *fixture) { f.put(rootFile, keyPEM(t, f.keys[1])) }},
		{"missing pair", func(f *fixture) { must(t, os.Remove(filepath.Join(f.source, delegationFile+sig))) }},
		{"revoked", func(f *fixture) { f.authority(365*day, 365*day, true) }},
		{"absent signer", func(f *fixture) { f.put(releaseFile, keyPEM(t, f.keys[2])) }},
		{"expired delegation", func(f *fixture) { f.authority(0, 365*day, false) }},
		{"expired rotation", func(f *fixture) { f.authority(365*day, 0, false) }},
		{"rotation envelope", func(f *fixture) { f.put(rotation(1)+sig, []byte("bad")) }},
		{"delegation envelope", func(f *fixture) { f.put(delegationFile+sig, []byte("bad")) }},
		{"untrusted root", func(f *fixture) { f.roots = []trust.PublicKey{f.pub(2)} }},
		{"excess rotations", func(f *fixture) { f.count = 33 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := fixtureFor(t, 2)
			tc.bad(f)
			f.invoke("authority", "prepare")
			if len(f.calls) > 2 {
				t.Fatal("GitHub contacted before authority passed")
			}
		})
	}
	f := fixtureFor(t, 0)
	f.roots = []trust.PublicKey{f.pub(0)}
	if !strings.Contains(f.invoke("", "prepare"), "This key is a production root of this build.") {
		t.Fatal("production root message")
	}
	f.put(releaseFile, keyPEM(t, f.keys[1]))
	f.invoke("folder_differs", "prepare")
	f = fixtureFor(t, 0)
	f.fail = 1
	f.invoke("commit_not_on_main", "prepare")
	f = fixtureFor(t, 0)
	f.count = 32
	for i := range 32 {
		f.put(rotation(i), []byte("{}"))
		f.put(rotation(i)+sig, []byte("{}"))
	}
	args, err := parse(f.args("prepare"))
	must(t, err)
	w := owner{options: args, work: f.path(), programs: programs{run: f.run}, ctx: t.Context()}
	must(t, w.copyInputs(t.TempDir()))
	f.calls = nil
	w.rotations = append(w.rotations, w.rotations[0])
	if err = w.copyInputs(t.TempDir()); err == nil || len(f.calls) != 0 {
		t.Fatal("rotation limit must precede copying")
	}
}

func TestRetryPrepare(t *testing.T) {
	for _, reason := range []string{"tag_moved", "too_short"} {
		f := fixtureFor(t, 0)
		if reason == "tag_moved" {
			f.candidate = repair
		} else {
			f.authority(90*day-time.Second, 365*day, false)
		}
		f.invoke(reason, "prepare")
		if _, err := os.Stat(f.path("inputs")); !os.IsNotExist(err) {
			t.Fatal("pinned rejected inputs")
		}
		f.candidate = commit
		f.authority(365*day, 365*day, false)
		f.invoke("", "prepare")
	}
}

func TestRelease(t *testing.T) {
	f := fixtureFor(t, 0)
	for _, field := range []string{`"id":0`, `"id":-1`, `"id":1.5`, `"id":"2"`, `"tag_name":"v1.0.0"`, `"draft":true`, `"prerelease":true`, `"draft":null`, `"prerelease":null`, `"immutable":true`} {
		g := f.clone(t)
		g.metadata = []byte(`{"id":8123,"tag_name":"v0.0.999","draft":false,"prerelease":false,` + field + "}")
		g.invoke("release_state", "prepare")
	}
	for _, name := range names {
		g := f.clone(t)
		delete(g.release, name)
		g.invoke("release_incomplete", "prepare")
	}
	g := f.clone(t)
	g.release["postgresql-16.16-linux-amd64.zip"] = []byte("extra")
	g.invoke("release_incomplete", "prepare")
	if len(g.calls) != 5 {
		t.Fatal("ambiguous archive reached download")
	}
	for _, pages := range []string{"{}", "[]", "[null]", "[[null]]", "[[]] garbage"} {
		g = f.clone(t)
		g.pages = []byte(pages)
		g.invoke("asset_unfinished", "prepare")
	}
	valid := asset{"file", 4, "sha256:" + sum([]byte("data")), "uploaded"}
	for _, a := range []asset{{"", 4, valid.Digest, "uploaded"}, {"other", 0, valid.Digest, "uploaded"}, {"other", -1, valid.Digest, "uploaded"}, {"other", 4, valid.Digest, "starter"}, {"other", 4, "bad", "uploaded"}, {"other", 4, valid.Digest[1:], "uploaded"}, {"other", 4, valid.Digest + "1", "uploaded"}, {"other", 4, "sha256:" + strings.Repeat("z", 64), "uploaded"}, valid} {
		g = f.clone(t)
		g.pages = encode(t, [][]asset{{valid}, {a}})
		g.invoke("asset_unfinished", "prepare")
	}
	for _, kind := range []string{"extra", "missing", "size", "digest"} {
		g = f.clone(t)
		g.download = func(dir string) {
			path := filepath.Join(dir, checks)
			switch kind {
			case "extra":
				must(t, write(filepath.Join(dir, "surprise"), []byte("bad")))
			case "missing":
				must(t, os.Remove(path))
			case "size":
				must(t, os.WriteFile(path, []byte("extra"), 0600))
			case "digest":
				must(t, os.WriteFile(path, bytes.Repeat([]byte("x"), len(f.release[checks])), 0600))
			}
		}
		g.invoke("release_changed", "prepare")
	}
	for fail := 7; fail <= 13; fail++ {
		g = f.clone(t)
		g.fail = fail
		g.invoke("evidence", "prepare")
		if _, err := os.Stat(g.path("files")); !os.IsNotExist(err) {
			t.Fatal("unverified files committed")
		}
	}
	f.invoke("", "prepare")
	for _, name := range append(slices.Clone(names), delegationFile, delegationFile+sig, docFile) {
		g = f.clone(t)
		g.release[name] = []byte("mismatch")
		g.invoke("release_changed", "rehearse")
	}
}

func TestLimits(t *testing.T) {
	for i, name := range names[:7] {
		limit := int64(1 << 20)
		if i >= 4 {
			limit = 64 << 20
		}
		if i == 6 {
			limit = trust.MaxArchiveBytes - 10
		}
		w := owner{files: names, assets: map[string]asset{}}
		for _, n := range names {
			w.assets[n] = asset{Size: 1}
		}
		w.assets[name] = asset{Size: limit}
		must(t, w.limits())
		w.assets[name] = asset{Size: limit + 1}
		if err := w.limits(); err == nil || !strings.HasPrefix(err.Error(), "too_large:") {
			t.Fatalf("limit ignored for %s", name)
		}
	}
	for _, delta := range []int{0, 1} {
		f := fixtureFor(t, 0)
		f.release[docFile] = bytes.Repeat([]byte{'x'}, trust.MaxComponentSetBytes+delta)
		if delta == 0 {
			f.invoke("document", "prepare")
		} else {
			f.invoke("too_large", "prepare")
			if len(f.calls) != 5 {
				t.Fatal("oversized download")
			}
		}
	}
}

func TestDates(t *testing.T) {
	for _, life := range []time.Duration{180 * day, 365 * day, 90 * day, 90*day - time.Second} {
		f := fixtureFor(t, 0)
		f.authority(life, 365*day, false)
		if life < 90*day {
			f.invoke("too_short", "prepare")
			continue
		}
		f.invoke("", "prepare")
		d, err := trust.ParseComponentSet(load(t, f.path("document", docFile)))
		must(t, err)
		if d.IssuedAt != epoch.Format(time.RFC3339) || d.ExpiresAt != epoch.Add(min(life, 180*day)).Format(time.RFC3339) {
			t.Fatal("wrong validity interval")
		}
	}
	for _, delta := range []time.Duration{0, time.Second} {
		want := ""
		if delta > 0 {
			want = "too_short"
		}
		f := fixtureFor(t, 1)
		f.authority(365*day, 90*day-delta, false)
		f.invoke(want, "prepare")
		f = fixtureFor(t, 0)
		f.invoke("", "prepare")
		f.now = epoch.Add(90*day + delta)
		f.invoke(want, "prepare")
	}
	for _, bad := range []string{"expiry", "future", "bytes", "local"} {
		f := fixtureFor(t, 0)
		d := f.doc
		issue := epoch
		if bad == "future" {
			issue = issue.Add(time.Second)
		}
		end := issue.Add(180 * day)
		if bad == "expiry" {
			end = end.Add(-time.Second)
		}
		d.IssuedAt, d.ExpiresAt = issue.Format(time.RFC3339), end.Format(time.RFC3339)
		data := encode(t, d)
		if bad == "bytes" || bad == "local" {
			data = append(data, '\n')
		}
		if bad == "local" {
			f.invoke("", "prepare")
			must(t, os.WriteFile(f.path("document", docFile), data, 0600))
		} else {
			f.release[docFile] = data
		}
		f.invoke("document", "prepare")
	}
}

func TestResultsAndModes(t *testing.T) {
	f := fixtureFor(t, 0)
	f.buildCeremony()
	result := filepath.Join(f.dir, "result")
	signature := filepath.Join(f.dir, "signature")
	f.invoke("not_prepared", "rehearse")
	f.advance(0, 0)
	f.invoke("not_rehearsed", "rehearse", "--result", result)
	f.invoke("not_rehearsed", "finish", "--signature", signature)
	f.invoke("not_signed", "finish", "--publish", "wrong")
	f.invoke("not_published", "finish", "--result", result)
	f.advance(1, 1)
	b := f.result("rehearsal")
	lines := strings.Split(string(b), "\n")
	for i, v := range []string{"Darwin x86_64", epoch.Add(-time.Second).Format(time.RFC3339), "bad set", "bad signature", "bad root", "bad app", "refused", "witself 0.0.998 (commit 0123456, built today)", "extra"} {
		t.Run(fmt.Sprintf("line-%d", i+1), func(t *testing.T) {
			g := f.clone(t)
			bad := slices.Clone(lines)
			bad[i] = v
			must(t, os.WriteFile(result, []byte(strings.Join(bad, "\n")), 0600))
			g.invoke("result", "rehearse", "--result", result)
		})
	}
	for _, v := range []string{"012345", "0123457", "xyz", "0123456x"} {
		must(t, os.WriteFile(result, bytes.Replace(b, []byte("0123456,"), []byte(v+","), 1), 0600))
		f.invoke("result", "rehearse", "--result", result)
	}
	for _, delta := range []time.Duration{5*time.Minute + time.Second, 5 * time.Minute} {
		lines[1] = epoch.Add(delta).Format(time.RFC3339)
		must(t, os.WriteFile(result, []byte(strings.Join(lines, "\n")), 0600))
		want := "result"
		if delta == 5*time.Minute {
			want = ""
		}
		f.invoke(want, "rehearse", "--result", result)
	}
	for _, n := range []int{383, 384, 385} {
		must(t, os.WriteFile(signature, make([]byte, n), 0600))
		f.invoke("signature", "finish", "--signature", signature)
	}
	f.advance(3, 3)
	f.invoke("already_signed", "finish", "--signature", signature)
	for _, value := range []string{"broken", testTag + ":" + sum(b), "v0.0.998:" + sum(load(t, f.path("document", docFile)))} {
		f.invoke("publish_value", "finish", "--publish", value)
	}
	if len(f.uploads) > 0 {
		t.Fatal("uploaded before confirmation")
	}
	f.advance(4, 4)
	must(t, os.WriteFile(result, b, 0600))
	f.invoke("result", "finish", "--result", result)
	for _, name := range f.wantUploads() {
		g := f.clone(t)
		delete(g.release, name)
		_, err := g.execute(g.step(5))
		if err == nil || !strings.HasPrefix(err.Error(), "release_incomplete:") {
			t.Fatal("accepted missing upload")
		}
	}
}

func TestRotationFailureSource(t *testing.T) {
	f := fixtureFor(t, 2)
	f.put(rotation(0)+sig, []byte("invalid"))
	_, err := f.execute(f.args("prepare"))
	if err == nil || !strings.Contains(err.Error(), "root-rotation-1.json") {
		t.Fatal("did not identify first failed rotation")
	}
}

func TestAssetSize(t *testing.T) {
	f := fixtureFor(t, 0)
	var page []asset
	for name, b := range f.release {
		a := asset{name, int64(len(b)), "sha256:" + sum(b), "uploaded"}
		if name == pg {
			a.Size++
		}
		page = append(page, a)
	}
	f.pages = encode(t, [][]asset{page})
	f.invoke("release_changed", "prepare")
}

func TestPostgreSQLMissing(t *testing.T) {
	f := fixtureFor(t, 0)
	delete(f.release, pg)
	_, err := f.execute(f.args("prepare"))
	if err == nil || !strings.Contains(err.Error(), "PostgreSQL") {
		t.Fatal("missing PostgreSQL archive not identified")
	}
}

func TestPublishedExpiryBeforeInputs(t *testing.T) {
	f := fixtureFor(t, 0)
	f.doc.IssuedAt = epoch.Format(time.RFC3339)
	f.doc.ExpiresAt = epoch.Add(181 * day).Format(time.RFC3339)
	f.release[docFile] = encode(t, f.doc)
	f.invoke("document", "prepare")
	if _, err := os.Stat(f.path("inputs")); !os.IsNotExist(err) {
		t.Fatal("committed inputs before checking published expiry")
	}
}

func TestFullRotationLimit(t *testing.T) {
	f := fixtureFor(t, 0)
	f.keys = slices.Clone(f.keys)
	for len(f.keys) < 34 {
		key, _, err := newKey()
		must(t, err)
		f.keys = append(f.keys, key)
	}
	f.count = 32
	f.doc.RootSequence = 33
	f.authority(365*day, 365*day, false)
	f.invoke("", "prepare")
	if !regular(f.path("inputs", "root-rotation-32.json.sig.json"), trust.MaxEnvelopeBytes) {
		t.Fatal("lost last rotation")
	}
}

func TestLimitBeforeDownload(t *testing.T) {
	f := fixtureFor(t, 0)
	var page []asset
	for name, b := range f.release {
		a := asset{name, int64(len(b)), "sha256:" + sum(b), "uploaded"}
		if name == sbom {
			a.Size = (64 << 20) + 1
		}
		page = append(page, a)
	}
	f.pages = encode(t, [][]asset{page})
	f.invoke("too_large", "prepare")
	if len(f.calls) != 5 {
		t.Fatal("downloaded oversized release")
	}
}
