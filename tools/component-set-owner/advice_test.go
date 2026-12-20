//go:build linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// The owner follows the printed step. Keep moved files under dir, outside
// the tag directory, so the final inventory can find saved originals.
type advice struct {
	*fixture
	originals map[string]bool
}

func (a *advice) inventory() map[string]bool {
	found := map[string]bool{}
	keep := func(name string, data []byte) {
		// Include every fixture envelope (even unknown or expired signers),
		// every raw signature and the exact original bytes of each archive.
		switch {
		case name == "signature" || name == "signature.saved":
		case strings.HasSuffix(name, sig) && json.Valid(data):
		case slices.Contains(names[6:], name) && bytes.Equal(data, load(a.t, filepath.Join(a.source, name))):
		default:
			return
		}
		found[string(data)] = true
	}
	for name, data := range a.release {
		keep(name, data)
	}
	must(a.t, filepath.WalkDir(a.dir, func(path string, e os.DirEntry, err error) error {
		if err == nil && e.Type().IsRegular() && filepath.Dir(path) != a.path("rehearsal") {
			keep(e.Name(), load(a.t, path))
		}
		return err
	}))
	return found
}

func (a *advice) command(step int, want string) string {
	a.t.Helper()
	if a.originals == nil {
		a.originals = a.inventory()
	}
	before := make(map[string][]byte)
	for name, data := range a.release {
		before[name] = bytes.Clone(data)
	}
	raw := filepath.Join(a.dir, "signature")
	if regular(a.path("document", "signature"), 384) {
		raw = a.path("document", "signature")
	}
	args := a.args("finish", "--signature", raw)
	if step != 3 {
		args = a.step(step)
	}
	out, err := a.execute(args)
	if want == "" {
		must(a.t, err)
		if !strings.Contains(out, "\nnext: ") {
			a.t.Fatal("missing next command")
		}
	} else {
		want = strings.NewReplacer("D/T", a.path(), "SOURCE", a.source, "RAW", filepath.Join(a.dir, "signature")).Replace(want)
		if err == nil || err.Error() != want {
			a.t.Fatalf("step %d did not give the exact repair sentence", step)
		}
		if !maps.EqualFunc(before, a.release, bytes.Equal) {
			a.t.Fatal("refusal changed the release")
		}
	}
	return out
}

func (a *advice) move(path string) {
	a.t.Helper()
	dir, err := os.MkdirTemp(a.dir, "saved-")
	must(a.t, err)
	must(a.t, os.Rename(path, filepath.Join(dir, filepath.Base(path))))
}

func (a *advice) copyTo(path string, data []byte) {
	a.t.Helper()
	must(a.t, os.WriteFile(path, data, 0600))
}

func (a *advice) removeAsset(name string) { delete(a.release, name) }

func (a *advice) supplyDelegation(d trust.Delegation) {
	a.t.Helper()
	data := encode(a.t, d)
	envelope, err := trust.SignDocument(data, "delegation", a.keys[0])
	must(a.t, err)
	a.put(delegationFile, data)
	a.put(delegationFile+sig, envelope)
}

func (a *advice) publishAt(issue time.Time, signer int) {
	a.release[docFile] = documentAt(a.fixture, issue, 180*day)
	if signer >= 0 {
		signRelease(a.fixture, signer)
	}
}

func TestAdviceLeadsOut(t *testing.T) {
	fresh := fixtureFor(t, 0)
	fresh.buildCeremony()
	ready := fresh.clone(t)
	ready.advance(0, 2)
	ready.step(3) // Keep the raw signature. All retries reuse these bytes.
	signed := ready.clone(t)
	signed.invoke("", "finish", "--signature", filepath.Join(signed.dir, "signature"))
	published := signed.clone(t)
	published.advance(4, 4)
	delegation, err := trust.ParseDelegation(load(t, filepath.Join(fresh.source, delegationFile)))
	must(t, err)
	later := epoch.Add(time.Hour)
	const (
		envelope    = docFile + sig
		invalid     = "release_changed: 'component-set.json.sig.json' is not signed by a key in the supplied delegation; if you did not publish it, remove only 'component-set.json.sig.json' from the release by hand and retry; if you did, supply the inputs it was made with"
		alone       = "release_changed: 'component-set.json.sig.json' is on the release without 'component-set.json'; put the original 'component-set.json' back on the release by hand and retry; if you did not publish the signature, remove only 'component-set.json.sig.json' from the release by hand and retry"
		files       = "move 'D/T/files' out of 'D/T' and repeat prepare"
		archive     = "release_changed: 'D/T/files/postgresql-16.17-linux-amd64.zip' "
		changed     = "release_changed: 'postgresql-16.17-linux-amd64.zip' on the release differs from 'component-set.json'; put the original "
		back        = " back on the release by hand and retry, or use a new release"
		foreign     = "release_changed: 'D/T/document/component-set.json' differs from the release; "
		unsigned    = foreign + "if another work folder is publishing this release, continue there; otherwise remove only 'component-set.json' from the release by hand and retry"
		reassemble  = "move 'D/T/signed' out of 'D/T' and give the same signature again with finish --signature"
		damaged     = "signature: 'D/T/signed' does not verify; " + reassemble
		stale       = "result: 'D/T/rehearsal/component-set.json' does not match the current document; remove 'D/T/rehearsal' and 'D/T/rehearsal-result.txt' and repeat rehearse"
		input       = "folder_differs: 'D/T/inputs/release.pem' and 'SOURCE/release.pem' differ; if the supplied file is the original, copy it to 'D/T/inputs/release.pem' and retry; otherwise supply the original"
		regularFile = "signature: file: 'RAW' (expected a regular file); correct this and retry"
	)
	bad := []byte("damage")
	for _, row := range []struct {
		name  string
		start *fixture
		run   func(*advice)
	}{
		{"other-delegate", fresh, func(a *advice) {
			d := delegation
			d.Keys = append(slices.Clone(d.Keys), a.pub(2))
			a.supplyDelegation(d)
			a.publishAt(epoch, 2)
			a.command(0, "release_changed: 'component-set.json.sig.json' is a signature by key ID "+a.pub(2).KeyID+"; supply the matching --release-key")
			a.put(releaseFile, keyPEM(a.t, a.keys[2]))
			a.command(0, "")
		}},
		{"expired", fresh, func(a *advice) {
			a.publishAt(epoch, 3)
			a.now = epoch.Add(181 * day)
			a.command(0, "release_changed: 'component-set.json' on the release expired at 2026-06-30T12:00:00Z; leave it there and use a new release for a new set")
		}},
		{"wrong-sequence", fresh, func(a *advice) {
			a.doc.DelegationSequence++
			a.publishAt(epoch, 3)
			a.command(0, "release_changed: 'component-set.json.sig.json' is a genuine signature by key ID "+a.pub(3).KeyID+" (sequence_invalid); leave it there and supply the inputs it was made with")
			d := delegation
			d.DelegationSequence++
			a.supplyDelegation(d)
			a.command(0, "")
		}},
		{"future", fresh, func(a *advice) {
			a.publishAt(later, 3)
			a.command(0, "document: 'component-set.json' was issued at 2026-01-01T13:00:00Z, now it is 2026-01-01T12:00:00Z; correct the clock or retry after 2026-01-01T13:00:00Z")
			a.now = later
			a.command(0, "")
		}},
		{"unknown-delegation", fresh, func(a *advice) {
			a.publishAt(epoch, 2)
			a.command(0, invalid)
			d := delegation
			d.Keys = []trust.PublicKey{a.pub(2)}
			a.supplyDelegation(d)
			a.put(releaseFile, keyPEM(a.t, a.keys[2]))
			a.command(0, "")
		}},
		{"stray-envelope", fresh, func(a *advice) {
			a.release[envelope] = bad
			a.command(0, alone)
			a.removeAsset(envelope)
			a.command(0, "")
		}},
		{"lost-document", published, func(a *advice) {
			document := a.release[docFile]
			a.removeAsset(docFile)
			a.move(a.path("signed"))
			a.command(0, alone)
			a.release[docFile] = document
			a.command(0, "")
			a.command(3, "")
			a.command(4, "")
		}},
		{"oversize-envelope", fresh, func(a *advice) {
			a.publishAt(epoch, -1)
			a.release[envelope] = make([]byte, trust.MaxEnvelopeBytes+1)
			a.command(0, invalid)
			a.removeAsset(envelope)
			a.command(0, "")
		}},
		{"oversize-document", fresh, func(a *advice) {
			a.release[docFile] = make([]byte, trust.MaxComponentSetBytes+1)
			a.release[envelope] = bad
			a.command(0, invalid)
			a.removeAsset(envelope)
			a.command(0, "too_large: 'component-set.json' on "+testTag+" exceeds the size limit; remove only 'component-set.json' from the release by hand, then move 'D/T' away and begin again")
			a.removeAsset(docFile)
			must(a.t, os.Remove(a.path()))
			a.command(0, "")
		}},
		{"first-input", fresh, func(a *advice) {
			a.publishAt(epoch, 3)
			a.release[delegationFile] = load(a.t, filepath.Join(a.source, delegationFile))
			d := delegation
			d.DelegationSequence++
			a.supplyDelegation(d)
			a.command(0, "release_changed: 'delegation.json' differs from the release; if you did not publish it, remove only 'delegation.json' from the release by hand and retry; if you did, supply the original 'delegation.json'")
			a.supplyDelegation(delegation)
			a.command(0, "")
		}},
		{"prepared-input", ready, func(a *advice) {
			a.release[delegationFile+sig] = bad
			a.publishAt(epoch, 3)
			a.command(1, "release_changed: 'D/T/inputs/delegation.json.sig.json' differs from the release; if another work folder published it, continue there; otherwise remove only 'delegation.json.sig.json' from the release by hand and retry")
			a.removeAsset(delegationFile + sig)
			a.command(1, "")
		}},
		{"continue-publishing", ready, func(a *advice) {
			other := fresh.clone(a.t)
			other.dir = filepath.Join(a.dir, "publisher")
			must(a.t, os.Mkdir(other.dir, 0700))
			other.source = a.t.TempDir()
			must(a.t, os.CopyFS(other.source, os.DirFS(fresh.source)))
			d := delegation
			d.DelegationSequence++
			publisher := &advice{fixture: other}
			publisher.supplyDelegation(d)
			publisher.doc.DelegationSequence++
			publisher.advance(0, 4)
			a.release = publisher.release
			a.command(0, "release_changed: 'D/T/inputs/delegation.json' differs from the release; if another work folder published it, continue there; otherwise remove only 'delegation.json' from the release by hand and retry")
			publisher.command(4, "")
		}},
		{"rotation", ready, func(a *advice) {
			a.release[rotation(0)] = bad
			a.command(0, "release_changed: unexpected 'root-rotation-1.json' on the release; if you did not publish it, remove only 'root-rotation-1.json' from the release by hand and retry; if you did, supply the matching rotations")
			a.removeAsset(rotation(0))
			a.command(0, "")
		}},
		{"extra-rotation", ready, func(a *advice) {
			_, err := a.execute(a.args("prepare", "--rotation", filepath.Join(a.source, delegationFile)))
			want := "folder_differs: " + quote(a.path("inputs", rotation(0))) + " and its envelope are not in inputs; supply only the original --rotation arguments and retry"
			if err == nil || err.Error() != want {
				a.t.Fatal("an extra rotation was not named as one")
			}
			a.command(0, "")
		}},
		{"local-original", signed, func(a *advice) {
			a.release[pg] = bad
			a.command(4, changed+"'D/T/files/postgresql-16.17-linux-amd64.zip'"+back)
			a.release[pg] = load(a.t, a.path("files", pg))
			a.command(4, "")
		}},
		{"release-original", published, func(a *advice) {
			a.copyTo(a.path("files", pg), bad)
			a.command(0, archive+"is damaged; "+files)
			a.move(a.path("files"))
			a.command(0, "")
		}},
		{"neither-original", signed, func(a *advice) {
			a.copyTo(a.path("files", pg), bad)
			a.release[pg] = []byte("different")
			a.command(0, archive+"differs from the release; "+files)
			a.move(a.path("files"))
			a.command(0, changed+"'postgresql-16.17-linux-amd64.zip'"+back)
			a.release[pg] = load(a.t, filepath.Join(a.source, pg))
			a.command(0, "")
		}},
		{"no-document", ready, func(a *advice) {
			a.move(a.path("document"))
			a.copyTo(a.path("files", pg), bad)
			a.command(0, archive+"differs from the release; "+files)
			a.move(a.path("files"))
			a.command(0, "")
		}},
		{"not-archive", signed, func(a *advice) {
			a.copyTo(a.path("files", checks), bad)
			a.command(0, "release_changed: 'D/T/files/checksums.txt' differs from the release; "+files)
			a.move(a.path("files"))
			a.command(0, "")
		}},
		{"copy-signed", published, func(a *advice) {
			path := a.path("document", docFile)
			a.copyTo(path, bad)
			a.command(0, foreign+"copy 'D/T/signed/component-set.json' back to 'D/T/document/component-set.json' and retry")
			a.copyTo(path, load(a.t, a.path("signed", docFile)))
			a.command(0, "")
		}},
		{"signed-collision", signed, func(a *advice) {
			a.publishAt(later, -1)
			a.command(4, foreign+"if you did not publish it, remove only 'component-set.json' from the release by hand and retry; if you did, use a new release")
			a.removeAsset(docFile)
			a.command(4, "")
		}},
		{"already-published", ready, func(a *advice) {
			a.now = later
			a.publishAt(later, 3)
			a.command(0, foreign+"the set is already signed and published; move 'D/T' away and repeat prepare")
			a.move(a.path())
			if strings.Contains(a.command(0, ""), "remove") || !matches(a.path("document", docFile), a.release[docFile]) {
				a.t.Fatal("did not preserve the published document")
			}
		}},
		{"other-document", ready, func(a *advice) {
			a.publishAt(later, -1)
			a.command(0, unsigned)
			a.removeAsset(docFile)
			a.command(0, "")
		}},
		{"invalid-document", ready, func(a *advice) {
			a.release[docFile] = bad
			a.command(0, unsigned)
			a.removeAsset(docFile)
			a.command(0, "")
		}},
		{"signed-document-collision", signed, func(a *advice) {
			a.publishAt(later, -1)
			a.copyTo(a.path("document", docFile), a.release[docFile])
			a.command(0, "release_changed: 'D/T/signed/component-set.json' differs from the release; if you did not publish it, remove only 'component-set.json' from the release by hand and retry; if you did, use a new release")
			a.removeAsset(docFile)
			a.command(0, "document: 'D/T/document/component-set.json' differs from the signed copy; copy 'D/T/signed/component-set.json' back to 'D/T/document/component-set.json' and retry")
			a.copyTo(a.path("document", docFile), load(a.t, a.path("signed", docFile)))
			a.command(0, "")
		}},
		{"signature-collision", signed, func(a *advice) {
			a.publishAt(epoch, -1)
			a.release[envelope] = bad
			a.command(4, "release_changed: 'D/T/signed/component-set.json.sig.json' differs from the release; if you did not publish it, remove only 'component-set.json.sig.json' from the release by hand and retry; if you did, use a new release")
			a.removeAsset(envelope)
			a.command(4, "")
		}},
		{"both-genuine", signed, func(a *advice) {
			a.now = later
			a.publishAt(later, 3)
			a.command(4, foreign+"the release contains another signed set; use a new release")
		}},
		{"restore-signature", published, func(a *advice) {
			path := a.path("signed", envelope)
			a.copyTo(path, bad)
			a.command(4, "release_changed: 'D/T/signed/component-set.json.sig.json' differs from the release; restore 'D/T/signed/component-set.json.sig.json' from the file of that name on the release and retry")
			a.copyTo(path, a.release[envelope])
			a.command(4, "")
		}},
		{"restore-missing", published, func(a *advice) {
			path := a.path("signed", envelope)
			must(a.t, os.Remove(path))
			a.command(4, "signature: 'D/T/signed/component-set.json.sig.json' is missing; restore 'D/T/signed/component-set.json.sig.json' from the file of that name on the release and retry")
			a.copyTo(path, a.release[envelope])
			a.command(4, "")
		}},
		{"neither-verifies", signed, func(a *advice) {
			a.copyTo(a.path("signed", envelope), bad)
			a.release[envelope] = []byte("other")
			a.publishAt(epoch, -1)
			a.command(4, "release_changed: 'D/T/signed/component-set.json.sig.json' differs from the release; "+reassemble)
			a.move(a.path("signed"))
			a.command(3, invalid)
			a.removeAsset(envelope)
			a.command(3, "")
		}},
		{"damaged-release", published, func(a *advice) {
			a.release[delegationFile] = bad
			a.command(4, "release_changed: 'D/T/inputs/delegation.json' differs from the release; if another work folder published it, continue there; otherwise remove only 'delegation.json' from the release by hand and retry")
			a.removeAsset(delegationFile)
			a.command(4, "")
			if !matches(a.path("inputs", delegationFile), a.release[delegationFile]) {
				a.t.Fatal("did not upload the original again")
			}
		}},
		{"linked-document", signed, func(a *advice) {
			path, raw := a.path("document", docFile), filepath.Join(a.dir, "signature")
			must(a.t, os.Remove(path))
			must(a.t, os.Symlink(raw, path))
			a.command(0, "document: move only 'D/T/document/component-set.json' out of this folder, then retry")
			a.move(path)
			a.command(0, "document: 'D/T/document/component-set.json' is missing; copy 'D/T/signed/component-set.json' back to 'D/T/document/component-set.json' and retry")
			a.copyTo(path, load(a.t, a.path("signed", docFile)))
			a.command(4, "")
		}},
		{"damaged-rehearsal", ready, func(a *advice) {
			for _, name := range []string{delegationFile, rootFile, installer, "install-check.sh", names[6]} {
				const damaged = "result: 'D/T/rehearsal' is damaged; move 'D/T/rehearsal' out of 'D/T' and repeat rehearse"
				a.copyTo(a.path("rehearsal", name), bad)
				a.command(1, damaged)
				a.command(2, damaged)
				a.move(a.path("rehearsal"))
				a.command(1, "")
				a.command(2, "result: 'D/T/rehearsal-result.txt' was kept from an earlier check and does not fit; remove it and retry")
				a.move(a.path("rehearsal-result.txt"))
				a.command(2, "")
			}
			a.command(3, "")
		}},
		{"damaged-published", published, func(a *advice) {
			for _, name := range []string{delegationFile, docFile + sig, rootFile, installer, "install-check.sh", names[6]} {
				damaged := "result: 'D/T/published' is damaged; move 'D/T/published' out of 'D/T' and repeat finish --publish " + a.step(4)[len(a.step(4))-1]
				a.copyTo(a.path("published", name), bad)
				a.command(4, damaged)
				a.command(5, damaged)
				a.move(a.path("published"))
				a.command(4, "")
			}
			out, err := a.execute(a.step(5))
			must(a.t, err)
			if !strings.Contains(out, "complete: "+testTag) {
				a.t.Fatal("the new folder did not complete the release")
			}
		}},
		{"damaged-local-only", signed, func(a *advice) {
			a.copyTo(a.path("signed", docFile), bad)
			a.command(0, "document: 'D/T/document/component-set.json' differs from the signed copy; "+reassemble)
			a.move(a.path("signed"))
			a.command(3, "")
		}},
		{"damaged-publish", signed, func(a *advice) {
			a.copyTo(a.path("signed", envelope), bad)
			a.command(4, damaged)
			a.move(a.path("signed"))
			a.command(3, "")
		}},
		{"damaged-signature", signed, func(a *advice) {
			a.copyTo(a.path("signed", delegationFile), bad)
			a.command(3, damaged)
			a.move(a.path("signed"))
			a.command(3, "")
		}},
		{"signer-output", ready, func(a *advice) {
			path := a.path("document", "signature")
			raw := filepath.Join(a.dir, "signature")
			must(a.t, os.Rename(raw, path))
			a.command(3, "document: move only 'D/T/document/signature' out of this folder, then retry")
			must(a.t, os.Rename(path, raw))
			a.command(3, "")
		}},
		{"recover-signed", signed, func(a *advice) {
			a.move(a.path("document"))
			a.move(a.path("rehearsal"))
			a.now = epoch.Add(100 * day)
			raw := load(a.t, a.path("signed", docFile))
			if !strings.HasSuffix(a.command(0, ""), "--publish "+testTag+":"+sum(raw)+"\n") || !matches(a.path("document", docFile), raw) {
				a.t.Fatal("signed bytes or confirmation changed")
			}
		}},
		{"recover-damaged", signed, func(a *advice) {
			a.move(a.path("document"))
			a.now = later
			a.copyTo(a.path("signed", docFile), bad)
			a.command(0, damaged)
			a.move(a.path("signed"))
			a.command(3, "")
		}},
		{"recover-missing", signed, func(a *advice) {
			a.move(a.path("document"))
			a.now = later
			must(a.t, os.Remove(a.path("signed", envelope)))
			a.command(0, damaged)
			a.move(a.path("signed"))
			a.command(3, "")
		}},
		{"damaged-input", signed, func(a *advice) {
			path := a.path("inputs", releaseFile)
			a.copyTo(path, bad)
			a.command(0, input)
			a.copyTo(path, load(a.t, filepath.Join(a.source, releaseFile)))
			a.command(0, "")
		}},
		{"other-input", ready, func(a *advice) {
			a.put(releaseFile, keyPEM(a.t, a.keys[2]))
			a.command(0, input)
			a.put(releaseFile, keyPEM(a.t, a.keys[3]))
			a.command(0, "")
		}},
		{"other-rehearsal", ready, func(a *advice) {
			a.now = later
			a.copyTo(a.path("document", docFile), documentAt(a.fixture, later, 180*day))
			a.command(1, stale)
			a.command(2, stale)
			must(a.t, os.RemoveAll(a.path("rehearsal")))
			must(a.t, os.Remove(a.path("rehearsal-result.txt")))
			a.command(1, "")
			a.command(2, "")
		}},
		{"nonregular", ready, func(a *advice) {
			raw := filepath.Join(a.dir, "signature")
			must(a.t, os.Rename(raw, raw+".saved"))
			must(a.t, os.Symlink(raw+".saved", raw))
			a.command(3, regularFile)
			must(a.t, os.Remove(raw))
			must(a.t, os.Mkdir(raw, 0700))
			a.command(3, regularFile)
			must(a.t, os.Remove(raw))
			must(a.t, os.Rename(raw+".saved", raw))
			a.command(3, "")
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := row.start.clone(t)
			f.source = t.TempDir()
			must(t, os.CopyFS(f.source, os.DirFS(row.start.source)))
			a := &advice{fixture: f}
			row.run(a)
			after := a.inventory()
			for b := range a.originals {
				if !after[b] {
					t.Fatal("lost an original archive or signature")
				}
			}
		})
	}
}
