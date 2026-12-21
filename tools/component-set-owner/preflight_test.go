//go:build linux || darwin

package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func containsAll(t *testing.T, got string, parts ...string) {
	t.Helper()
	for i, part := range parts {
		if !strings.Contains(got, part) {
			t.Fatalf("missing expected detail %d", i+1)
		}
	}
}

func refusal(t *testing.T, err error, code string, parts ...string) string {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s refusal", code)
	}
	got := err.Error()
	if !strings.HasPrefix(got, code+": ") || strings.ContainsAny(got, "\r\n") || strings.Contains(got, ".new-") {
		t.Fatalf("expected one %s refusal without temporary paths", code)
	}
	containsAll(t, got, parts...)
	return got
}

func (f *fixture) refuse(code string, args []string, parts ...string) string {
	f.t.Helper()
	_, err := f.execute(args)
	return refusal(f.t, err, code, parts...)
}

func documentAt(f *fixture, issue time.Time, life time.Duration) []byte {
	doc := f.doc
	doc.IssuedAt, doc.ExpiresAt = issue.Format(time.RFC3339), issue.Add(life).Format(time.RFC3339)
	return encode(f.t, doc)
}

func signRelease(f *fixture, key int) {
	f.t.Helper()
	b, err := trust.SignDocument(f.release[docFile], "component_set", f.keys[key])
	must(f.t, err)
	f.release[docFile+sig] = b
}

func TestReleaseSignature(t *testing.T) {
	for _, test := range []string{"alone", "garbage", "different-document", "wrong-key", "other-delegate", "wrong-sequence", "two-days", "short-unsigned", "oversize", "oversize-document"} {
		t.Run(test, func(t *testing.T) {
			f := fixtureFor(t, 1)
			life := 180 * day
			if test == "two-days" || test == "short-unsigned" {
				life = 2 * day
				f.authority(life, 365*day, false)
			}
			f.release[docFile] = documentAt(f, epoch, life)
			f.release[docFile+sig] = []byte("garbage")
			switch test {
			case "alone":
				delete(f.release, docFile)
			case "oversize-document":
				f.release[docFile] = make([]byte, trust.MaxComponentSetBytes+1)
			case "oversize":
				f.release[docFile+sig] = make([]byte, trust.MaxEnvelopeBytes+1)
			case "different-document":
				signRelease(f, 3)
				f.release[docFile] = append(f.release[docFile], '\n')
			case "wrong-key":
				signRelease(f, 2)
			case "other-delegate":
				d, err := trust.ParseDelegation(load(t, filepath.Join(f.source, delegationFile)))
				must(t, err)
				d.Keys = append(d.Keys, f.pub(2))
				data := encode(t, d)
				s, err := trust.SignDocument(data, "delegation", f.keys[1])
				must(t, err)
				f.put(delegationFile, data)
				f.put(delegationFile+sig, s)
				signRelease(f, 2)
			case "wrong-sequence":
				f.doc.DelegationSequence++
				f.release[docFile] = documentAt(f, epoch, life)
				signRelease(f, 3)
			case "short-unsigned":
				delete(f.release, docFile+sig)
			}
			switch test {
			case "short-unsigned":
				f.refuse("too_short", f.step(0), delegationFile, "90 days")
			case "other-delegate":
				f.refuse("release_changed", f.step(0), f.pub(2).KeyID, "supply the matching --release-key")
			case "wrong-sequence":
				f.refuse("release_changed", f.step(0), f.pub(3).KeyID, string(trust.ReasonSequence), "leave it there")
			case "alone":
				f.refuse("release_changed", f.step(0), quote(docFile+sig)+" is on the release without "+quote(docFile), "remove only "+quote(docFile+sig)+" from the release by hand and retry")
			default:
				f.refuse("release_changed", f.step(0), quote(docFile+sig), "not signed by a key in the supplied delegation", "remove only "+quote(docFile+sig)+" from the release by hand and retry", "supply the inputs")
			}
			if _, err := os.Lstat(f.path("signed")); !os.IsNotExist(err) || len(f.uploads) != 0 {
				t.Fatal("unexpected signature or upload")
			}
			if (strings.HasPrefix(test, "oversize") || test == "alone") && strings.Contains(strings.Join(f.calls, " "), "download") {
				t.Fatal("downloaded an incomplete or oversized pair")
			}
			if test == "garbage" {
				delete(f.release, docFile+sig)
				f.advance(0, 0)
			}
		})
	}
}

func TestSignatureAtEveryStep(t *testing.T) {
	f := fixtureFor(t, 1)
	f.buildCeremony()
	f.advance(0, 2)
	f.release[docFile] = load(t, f.path("document", docFile))
	f.release[docFile+sig] = []byte("garbage")
	for _, step := range []int{0, 1, 2, 3} {
		f.refuse("release_changed", f.step(step), quote(docFile+sig), "not signed by a key in the supplied delegation")
	}
	delete(f.release, docFile+sig)
	f.advance(3, 3)
	f.now = epoch.Add(100 * day)
	// Signing also waives the 90 days before an envelope has been uploaded.
	f.advance(0, 0)
	f.release[docFile+sig] = load(t, f.path("signed", docFile+sig))
	f.calls = nil
	f.advance(0, 0)
	if strings.Contains(strings.Join(f.calls, "\n"), "download") {
		t.Fatal("fetched an already compared signed pair")
	}
	f.dir = t.TempDir()
	f.calls = nil
	f.advance(0, 0)
	if strings.Count(strings.Join(f.calls, "\n"), "gh release download") != 3 || !matches(f.path("document", docFile), f.release[docFile]) {
		t.Fatal("lost directory recovery did not verify and reuse the published document")
	}
}

func TestDateNotices(t *testing.T) {
	f := fixtureFor(t, 0)
	const source = "The issue and expiry times come from"
	const age = "The document was issued"
	if strings.Contains(f.invoke("", "prepare"), source) {
		t.Fatal("unexpected date source")
	}
	f.advance(1, 1)
	for _, delta := range []time.Duration{day, day + time.Second} {
		f.now = epoch.Add(delta)
		sheet, err := f.execute(f.step(2))
		must(t, err)
		if delta == day && strings.Contains(sheet, age) {
			t.Fatal("age warning at exactly 24 hours")
		}
		if delta > day {
			containsAll(t, sheet, age+" 24 hours ago", quote(f.path()), "before signing", "new issue time")
		}
	}
	f.release[docFile] = load(t, f.path("document", docFile))
	sheet, err := f.execute(f.step(2))
	must(t, err)
	if strings.Contains(sheet, age) || strings.Contains(sheet, source) {
		t.Fatal("suggested replacing the published issue time")
	}
	f.dir = t.TempDir()
	out := f.invoke("", "prepare")
	containsAll(t, out, source+" "+quote(docFile), "If you did not publish it", "remove that file from the release by hand, move "+quote(f.path())+" away and begin again")
	if strings.Contains(f.invoke("", "prepare"), source) {
		t.Fatal("dates came from the local copy on retry")
	}
}

func TestCheckedCopies(t *testing.T) {
	for _, name := range []string{rootFile, releaseFile, delegationFile, delegationFile + sig, rotation(0), rotation(0) + sig} {
		t.Run(name, func(t *testing.T) {
			f := fixtureFor(t, 1)
			secret := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(f.keys[2])})
			f.put(name, secret)
			o, err := parse(f.args("prepare"))
			must(t, err)
			w := owner{options: o, work: f.path(), programs: programs{run: f.run}, ctx: t.Context()}
			dir := t.TempDir()
			err = w.copyInputs(dir)
			entries, readErr := os.ReadDir(dir)
			must(t, readErr)
			for _, entry := range entries {
				if bytes.Contains(load(t, filepath.Join(dir, entry.Name())), secret) {
					t.Fatal("unchecked private key reached the copy directory")
				}
			}
			refusal(t, err, "authority", quote(filepath.Join(f.source, name)))
			f.refuse("authority", f.step(0), quote(filepath.Join(f.source, name)))
		})
	}
}

func TestBuilderCommit(t *testing.T) {
	f := fixtureFor(t, 0)
	f.doc.Source.Commit = repair
	f.refuse("document", f.step(0), "commit")
	f.doc.Source.Commit = commit
	f.advance(0, 0)
}
