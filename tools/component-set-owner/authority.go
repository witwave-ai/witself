package main

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	rootFile       = "root.pem"
	releaseFile    = "release.pem"
	installer      = "install.sh"
	delegationFile = "delegation.json"
	docFile        = "component-set.json"
	sig            = ".sig.json"
	maxRotations   = 32
)

type authority struct {
	root, signer trust.PublicKey
	rotations    []trust.RootRotation
	delegation   trust.Delegation
}

func rotation(i int) string { return fmt.Sprintf("root-rotation-%d.json", i+1) }

func authorityFiles(n int) []string {
	var names []string
	for i := range n {
		name := rotation(i)
		names = append(names, name, name+sig)
	}
	return append(names, delegationFile, delegationFile+sig)
}

func (w *owner) uploads() []string {
	return append(authorityFiles(len(w.chain.rotations)), docFile, docFile+sig)
}

func public(path, label string) (trust.PublicKey, error) {
	raw, err := read(path, 8192)
	if err != nil {
		return trust.PublicKey{}, fmt.Errorf("authority: %w", err)
	}
	return publicBytes(path, label, raw)
}

func publicBytes(path, label string, raw []byte) (trust.PublicKey, error) {
	block, _ := pem.Decode(raw)
	if block != nil && block.Type == label && len(block.Headers) == 0 && bytes.Equal(raw, pem.EncodeToMemory(block)) {
		parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
		if key, ok := parsed.(*rsa.PublicKey); err == nil && ok {
			pub, err := trust.PublicKeyFromRSA(key)
			if err == nil && pub.KeyID == sum(block.Bytes) {
				return pub, nil
			}
		}
	}
	return trust.PublicKey{}, fmt.Errorf("authority: supply %s as one canonical RSA-3072 %s block", quote(knownPath(path)), label)
}

func (w *owner) inputPaths() map[string]string {
	paths := map[string]string{rootFile: w.root, releaseFile: w.release, delegationFile: w.delegation, delegationFile + sig: w.delegation + sig}
	for i, path := range w.rotations {
		paths[rotation(i)] = path
		paths[rotation(i)+sig] = path + sig
	}
	return paths
}

func (w *owner) copyInputs(dst string) error {
	if len(w.rotations) > maxRotations {
		return fmt.Errorf("authority: supply at most %d rotations", maxRotations)
	}
	if _, err := w.call(w.work, "git", "-C", w.clone, "merge-base", "--is-ancestor", w.commit, "refs/remotes/origin/main"); err != nil {
		return onExit(err, fmt.Errorf("commit_not_on_main: check %s and update origin/main in %s", w.commit, quote(w.clone)))
	}
	script, err := w.call(w.work, "git", "-C", w.clone, "cat-file", "blob", w.commit+":install.sh")
	if err != nil {
		return err
	}
	if len(script) == 0 {
		return fmt.Errorf("authority: choose a commit with a nonempty install.sh")
	}
	if err = write(filepath.Join(dst, installer), script); err != nil {
		return err
	}
	if err = write(filepath.Join(dst, "commit"), []byte(w.commit)); err != nil {
		return err
	}
	for name, path := range w.inputPaths() {
		data, err := read(path, trust.MaxAuthorityBytes)
		if err != nil {
			return fmt.Errorf("authority: check the public input %s and its adjacent envelope (%w)", quote(path), err)
		}
		if name == rootFile || name == releaseFile {
			if _, err = publicBytes(path, "PUBLIC KEY", data); err != nil {
				return err
			}
		} else if !json.Valid(data) {
			return fmt.Errorf("authority: supply valid JSON in %s", quote(path))
		}
		if err = write(filepath.Join(dst, name), data); err != nil {
			return err
		}
	}
	return nil
}

func (w *owner) loadInputs() error {
	entries, err := os.ReadDir(w.inputs)
	if err != nil {
		return fileError(w.inputs, err)
	}
	count := 0
	for _, e := range entries {
		for i := range maxRotations {
			if strings.TrimSuffix(e.Name(), sig) == rotation(i) {
				count = max(count, i+1)
				break
			}
		}
	}
	if err = checkNames(w.inputs, "authority", append(authorityFiles(count), "commit", installer, rootFile, releaseFile), restore); err != nil {
		return err
	}
	a := &w.chain
	if a.root, err = public(filepath.Join(w.inputs, rootFile), "PUBLIC KEY"); err != nil {
		return err
	}
	roots, err := w.roots()
	if err != nil {
		// A refused embedded root is not an absent one: never fall back to
		// the owner's file, and never repeat what the provider reported.
		return fmt.Errorf("authority: the production root in this build is not valid; use a corrected build")
	}
	_, _ = fmt.Fprintln(w.out, "root key ID:", a.root.KeyID)
	switch {
	case len(roots) == 0:
		_, _ = fmt.Fprintln(w.out, "This build holds no production root. The key came only from the owner's file.")
	case slices.Contains(roots, a.root):
		_, _ = fmt.Fprintln(w.out, "This key is a production root of this build.")
	default:
		return fmt.Errorf("authority: supply the production root of this build in root.pem")
	}
	if a.signer, err = public(filepath.Join(w.inputs, releaseFile), "PUBLIC KEY"); err != nil {
		return err
	}
	_, chain, err := w.verifyAuthority(w.inputs, a.root, count)
	if err != nil {
		return fmt.Errorf("authority: check %w", err)
	}
	a.rotations, a.delegation = chain.rotations, chain.delegation
	if !slices.Contains(a.delegation.Keys, a.signer) || slices.Contains(a.delegation.RevokedKeyIDs, a.signer.KeyID) {
		return fmt.Errorf("authority: supply an unrevoked release.pem listed in delegation.json")
	}
	return nil
}

func pair(dir, name string, limit int) ([]byte, []byte, error) {
	data, err := read(filepath.Join(dir, name), int64(limit))
	if err != nil {
		return nil, nil, err
	}
	envelope, err := read(filepath.Join(dir, name+sig), trust.MaxEnvelopeBytes)
	return data, envelope, err
}

func (w *owner) verifyAuthority(dir string, root trust.PublicKey, count int) (*trust.Verifier, authority, error) {
	a := authority{root: root}
	v := trust.NewVerifier(trust.Options{Roots: []trust.PublicKey{root}, Clock: trust.Clock{Trusted: true, Now: w.now}, ExpectedTag: w.tag, OS: "linux", Arch: "amd64"})
	for i := range count {
		name := rotation(i)
		data, envelope, err := pair(dir, name, trust.MaxAuthorityBytes)
		if err != nil {
			return nil, a, err
		}
		if out := v.VerifyRotation(data, envelope); !out.Accepted {
			return nil, a, fmt.Errorf("%s and its signatures (%s)", name, out.Reason)
		}
		r, _ := trust.ParseRootRotation(data)
		a.rotations = append(a.rotations, r)
	}
	data, envelope, err := pair(dir, delegationFile, trust.MaxAuthorityBytes)
	if err != nil {
		return nil, a, err
	}
	if out := v.VerifyDelegation(data, envelope); !out.Accepted {
		return nil, a, fmt.Errorf("delegation.json and its signature (%s)", out.Reason)
	}
	a.delegation, _ = trust.ParseDelegation(data)
	return v, a, nil
}

func (w *owner) verifySet(dir string, root trust.PublicKey, test bool) error {
	v, _, err := w.verifyAuthority(dir, root, len(w.chain.rotations))
	if err != nil {
		return err
	}
	doc, envelope, err := pair(dir, docFile, trust.MaxComponentSetBytes)
	if err != nil {
		return err
	}
	out := v.VerifyComponentSet(doc, envelope)
	if !out.Accepted || !bytes.Equal(doc, w.raw) || (!test && out.KeyID != w.chain.signer.KeyID) {
		return fmt.Errorf("check %s and its signer (%s)", docFile, out.Reason)
	}
	return nil
}
