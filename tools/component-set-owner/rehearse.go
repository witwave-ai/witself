package main

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

//go:embed install-check.sh
var installCheck []byte

const testLabel = "TEST-ONLY PUBLIC KEY"

func newKey() (*rsa.PrivateKey, trust.PublicKey, error) {
	key, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		return nil, trust.PublicKey{}, fmt.Errorf("file: cannot create a rehearsal key, check system randomness")
	}
	pub, err := trust.PublicKeyFromRSA(&key.PublicKey)
	return key, pub, err
}

func testPair(dir, name, kind string, data []byte, keys ...*rsa.PrivateKey) error {
	envelope, err := trust.SignDocument(data, kind, keys...)
	if err != nil {
		return fmt.Errorf("signature: check rehearsal keys for %s", name)
	}
	path := filepath.Join(dir, name)
	if err = write(path, data); err != nil {
		return err
	}
	return write(path+sig, envelope)
}

// Only public keys and signatures leave memory. Keep all authority dates and sequences.
func (w *owner) testChain(dir string) error {
	key, root, err := newKey()
	if err != nil {
		return err
	}
	der, _ := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err = write(filepath.Join(dir, rootFile), pem.EncodeToMemory(&pem.Block{Type: testLabel, Bytes: der})); err != nil {
		return err
	}
	for i, r := range w.chain.rotations {
		next, pub, err := newKey()
		if err != nil {
			return err
		}
		r.NewRoot = pub
		data, _ := json.Marshal(r)
		if err = testPair(dir, rotation(i), "root_rotation", data, key, next); err != nil {
			return err
		}
		key = next
	}
	release, pub, err := newKey()
	if err != nil {
		return err
	}
	d := w.chain.delegation
	d.Keys = []trust.PublicKey{pub}
	d.RevokedKeyIDs = []string{}
	data, _ := json.Marshal(d)
	if err = testPair(dir, delegationFile, "delegation", data, key); err != nil {
		return err
	}
	if err = testPair(dir, docFile, "component_set", w.raw, release); err != nil {
		return err
	}
	if err = w.verifySet(dir, root, true); err != nil {
		return fmt.Errorf("signature: %w", err)
	}
	return nil
}

func (w *owner) extract() error {
	tmp, err := w.scratch()
	if err != nil {
		return err
	}
	defer discard(tmp)
	for _, c := range w.doc.Platforms[0].Components {
		dir := filepath.Join(tmp, c.Role)
		if err = trust.ExtractVerified(w.ctx, w.path("files", c.Archive.Name), c, dir); err != nil {
			if errors.Is(err, trust.ExtractCancelled) || w.ctx.Err() != nil {
				return stoppedError("extraction")
			}
			return fmt.Errorf("document: could not extract %s (%w); check for free disk space and retry", quote(c.Archive.Name), err)
		}
		if err = trust.RecheckInventory(dir, c); err != nil {
			return fmt.Errorf("document: check %s inventory (%w)", c.Archive.Name, err)
		}
	}
	return nil
}

func (w *owner) installFolder(tmp, name string) error {
	if err := copyFiles(tmp, w.inputs, installer); err != nil {
		return err
	}
	if err := write(filepath.Join(tmp, "install-check.sh"), installCheck); err != nil {
		return err
	}
	return rename(tmp, w.path(name))
}

func (w *owner) request(name, action string) {
	for _, entry := range []string{"installed", "result.txt"} {
		path := w.path(name, entry)
		if _, err := os.Lstat(path); err == nil {
			_, _ = fmt.Fprintf(w.out, "Remove %s first.\n", quote(path))
		}
	}
	_, _ = fmt.Fprintf(w.out, "Copy %s to a Linux amd64 host, run sh install-check.sh %s there and bring back result.txt.\n", quote(w.path(name)), w.tag)
	w.next(action, " --result "+quote("/absolute/path/to/result.txt"))
}

func (w *owner) rehearse() error {
	exists, err := directory(w.path("rehearsal"))
	if err != nil {
		return err
	}
	if exists && !matches(w.path("rehearsal", docFile), w.raw) {
		return fmt.Errorf("result: %s does not match the current document; remove %s and %s and repeat rehearse", quote(w.path("rehearsal", docFile)), quote(w.path("rehearsal")), quote(w.path("rehearsal-result.txt")))
	}
	if exists {
		if err = w.checkFolder("rehearsal", "rehearse"); err != nil {
			return err
		}
	}
	if w.result != "" {
		if !exists {
			return fmt.Errorf("not_rehearsed: run rehearse for %s first", w.tag)
		}
		if err = w.acceptResult("rehearsal"); err != nil {
			return err
		}
		if w.signed {
			w.nextPublish()
		} else {
			w.sheet()
		}
		return nil
	}
	if !exists {
		tmp, err := w.scratch()
		if err != nil {
			return err
		}
		defer discard(tmp)
		if err = w.testChain(tmp); err != nil {
			return err
		}
		if err = w.extract(); err != nil {
			return err
		}
		if err = copyFiles(tmp, w.path("files"), w.archives[0]); err != nil {
			return err
		}
		if err = w.installFolder(tmp, "rehearsal"); err != nil {
			return err
		}
	}
	w.request("rehearsal", "rehearse")
	return nil
}

// checkFolder keeps a damaged folder from looking like a wrong result: another
// copy of the same folder to the Linux host would never help.
func (w *owner) checkFolder(name, step string) error {
	root, err := w.folderRoot(name)
	ok := err == nil && w.verifySet(w.path(name), root, name == "rehearsal") == nil
	for file, want := range map[string]string{installer: w.path("inputs", installer), w.archives[0]: w.path("files", w.archives[0])} {
		_, digest, err := measure(w.path(name, file))
		_, original, originalErr := measure(want)
		if originalErr != nil {
			return originalErr
		}
		ok = ok && err == nil && digest == original
	}
	if !ok || !matches(w.path(name, "install-check.sh"), installCheck) {
		return fmt.Errorf("result: %s is damaged; %s and repeat %s", quote(w.path(name)), w.move(name), step)
	}
	return nil
}

func (w *owner) folderRoot(name string) (trust.PublicKey, error) {
	label := "PUBLIC KEY"
	if name == "rehearsal" {
		label = testLabel
	}
	root, err := public(w.path(name, rootFile), label)
	if err == nil && name != "rehearsal" && root != w.chain.root {
		err = fmt.Errorf("another root")
	}
	return root, err
}

var versionLine = regexp.MustCompile(`^witself ([0-9]+\.[0-9]+\.[0-9]+) \(commit ([a-f0-9]{7,40}), built (.+)\)$`)

func (w *owner) checkResult(name string, b []byte) error {
	bad := func(field string) error {
		return fmt.Errorf("result: check %s in result.txt from a fresh Linux amd64 copy of %s", field, quote(w.path(name)))
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) != 9 || lines[8] != "" || strings.ContainsAny(string(b), "\r\ufeff") {
		return fmt.Errorf("result: result.txt is not the eight lines that install-check.sh wrote; copy the original file again without opening or converting it")
	}
	if lines[0] != "Linux x86_64" {
		return fmt.Errorf("result: the platform line in result.txt must be Linux x86_64; run install-check.sh on Linux amd64 and copy the result again")
	}
	stamp, err := time.Parse(time.RFC3339, lines[1])
	if err != nil || stamp.UTC().Format(time.RFC3339) != lines[1] || lines[1] < w.doc.IssuedAt || stamp.After(w.now.Add(5*time.Minute)) {
		return bad("UTC time")
	}
	for i, file := range []string{docFile, docFile + sig, rootFile} {
		_, digest, err := measure(w.path(name, file))
		if err != nil || lines[i+2] != digest+"  "+file {
			return bad(file)
		}
	}
	// The result must describe the chain made for this step. In particular,
	// a copied rehearsal must never satisfy the post-publication check.
	root, err := w.folderRoot(name)
	if err != nil || w.verifySet(w.path(name), root, name == "rehearsal") != nil {
		return bad("signed component set")
	}
	var app string
	for _, c := range w.doc.Platforms[0].Components {
		if c.Role == "app" && len(c.Inventory) == 1 {
			app = c.Inventory[0].SHA256
		}
	}
	if app == "" || lines[5] != app+"  installed/witself" {
		return bad("installed/witself")
	}
	if lines[6] != "accepted" {
		return bad("installer response")
	}
	m := versionLine.FindStringSubmatch(lines[7])
	if m == nil || m[1] != w.tag[1:] || !strings.HasPrefix(w.commit, m[2]) {
		return bad("witself version and commit")
	}
	return nil
}

func (w *owner) acceptResult(name string) error {
	b, err := read(w.result, 8192)
	if err != nil {
		return fmt.Errorf("result: supply the eight-line result.txt from %s (%w)", quote(w.path(name)), err)
	}
	if err = w.checkResult(name, b); err != nil {
		return err
	}
	if err = w.keepResult(name, b); err != nil {
		return err
	}
	path := w.path(name + "-result.txt")
	kept, err := read(path, 8192)
	if err != nil || w.checkResult(name, kept) != nil {
		return fmt.Errorf("result: %s was kept from an earlier check and does not fit; remove it and retry", quote(path))
	}
	return nil
}

func (w *owner) sheet() {
	d := w.doc
	_, _ = fmt.Fprintf(w.out, "tag: %s\ncommit: %s\nroot sequence: %d\ndelegation sequence: %d\nrelease sequence: %d\nroot ID: %s\nsigner ID: %s\n",
		w.tag, w.commit, d.RootSequence, d.DelegationSequence, d.ReleaseSequence, w.chain.root.KeyID, w.chain.signer.KeyID)
	_, _ = fmt.Fprintf(w.out, "file / bytes / SHA-256\n%s %d %s\n", quote(w.path("document", docFile)), len(w.raw), sum(w.raw))
	for _, c := range d.Platforms[0].Components {
		a := c.Archive
		_, _ = fmt.Fprintln(w.out, a.Name, a.Size, a.SHA256)
	}
	expiry, _ := time.Parse(time.RFC3339, d.ExpiresAt)
	_, _ = fmt.Fprintf(w.out, "issue: %s\nexpiry: %s\nwhole days left: %d\nnow: %s\n", d.IssuedAt, d.ExpiresAt, expiry.Sub(w.now)/day, w.now.Format(time.RFC3339))
	issued, _ := time.Parse(time.RFC3339, d.IssuedAt)
	if _, published := w.assets[docFile]; !published && w.now.Sub(issued) > day {
		_, _ = fmt.Fprintf(w.out, "The document was issued %d hours ago. Moving %s away before signing and repeating prepare gives a new issue time.\n", w.now.Sub(issued)/time.Hour, quote(w.work))
	}
	_, _ = fmt.Fprintln(w.out, "Sign exactly that file's bytes using RSASSA-PKCS1-v1_5 with SHA-256. Compute their SHA-256 again where they are signed and compare with this sheet. The signature file must hold exactly 384 raw bytes.")
	w.next("finish", " --signature "+quote("/absolute/path/to/signature"))
}
