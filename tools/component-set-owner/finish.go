package main

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func (w *owner) finish() error {
	signed, err := directory(w.path("signed"))
	if err != nil {
		return err
	}
	if signed {
		if err = checkNames(w.path("signed"), "signature", w.uploads(), w.repairSigned); err != nil {
			return err
		}
		if !w.validSigned() {
			return w.damagedSigned()
		}
	}
	if w.signature != "" {
		if signed {
			return fmt.Errorf("already_signed: run %s", w.publishCommand())
		}
		return w.assemble()
	}
	if w.result != "" {
		exists, err := directory(w.path("published"))
		if err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("not_published: run finish --publish for %s first", w.tag)
		}
		if err = w.checkFolder("published", "finish --publish "+w.confirmation()); err != nil {
			return err
		}
	}
	if !signed {
		return fmt.Errorf("not_signed: run finish --signature for %s first", w.tag)
	}
	if w.result != "" {
		if err = w.complete(); err != nil {
			return err
		}
		if err = w.acceptResult("published"); err != nil {
			return err
		}
		_, _ = fmt.Fprintln(w.out, "complete:", w.tag, sum(w.raw))
		return nil
	}
	if w.publish != w.confirmation() {
		return fmt.Errorf("publish_value: compare the signing sheet and supply --publish %s", w.confirmation())
	}
	if err = w.printList(); err != nil {
		return err
	}
	if err = w.upload(); err != nil {
		return err
	}
	if err = w.published(); err != nil {
		return err
	}
	w.request("published", "finish")
	return nil
}

func (w *owner) validSigned() bool {
	for _, name := range authorityFiles(len(w.chain.rotations)) {
		b, err := read(filepath.Join(w.inputs, name), trust.MaxAuthorityBytes)
		if err != nil || !matches(w.path("signed", name), b) {
			return false
		}
	}
	return w.verifySet(w.path("signed"), w.chain.root, false) == nil
}

func (w *owner) confirmation() string { return w.tag + ":" + sum(w.raw) }

func (w *owner) publishCommand() string {
	return w.invocation("finish", " --publish "+w.confirmation())
}

func (w *owner) nextPublish() {
	_, _ = fmt.Fprintln(w.out, "next:", w.publishCommand())
}

func (w *owner) readSignature() ([]byte, error) {
	info, err := os.Lstat(w.signature)
	if os.IsNotExist(err) {
		return nil, fmt.Errorf("signature: %s is missing; supply a file of exactly 384 raw bytes", quote(w.signature))
	}
	if err != nil {
		return nil, fmt.Errorf("signature: %w", fileError(w.signature, err))
	}
	if info.Mode().IsRegular() && info.Size() != 384 {
		return nil, fmt.Errorf("signature: %s is %d bytes; supply exactly 384 raw bytes", quote(w.signature), info.Size())
	}
	b, err := read(w.signature, 384)
	if err != nil {
		return nil, fmt.Errorf("signature: %w", err)
	}
	if len(b) != 384 {
		return nil, fmt.Errorf("signature: %s changed while being read; supply exactly 384 raw bytes", quote(w.signature))
	}
	return b, nil
}

func (w *owner) assemble() error {
	result, err := read(w.path("rehearsal-result.txt"), 8192)
	if err != nil || w.checkResult("rehearsal", result) != nil {
		return fmt.Errorf("not_rehearsed: run rehearse --result for %s before signing", w.tag)
	}
	signature, err := w.readSignature()
	if err != nil {
		return err
	}
	tmp, err := w.scratch()
	if err != nil {
		return err
	}
	defer discard(tmp)
	if err = copyFiles(tmp, w.inputs, authorityFiles(len(w.chain.rotations))...); err != nil {
		return err
	}
	doc := filepath.Join(tmp, docFile)
	if err = write(doc, w.raw); err != nil {
		return err
	}
	_, err = w.call(w.work, filepath.Join(w.bin, ceremony), "assemble", "--kind", "component_set", "--in", doc, "--out", doc+sig,
		"--public-key", w.path("inputs", releaseFile), "--signature", w.signature, "--delegation", filepath.Join(tmp, delegationFile))
	if err != nil {
		if _, exited := err.(exitError); !exited {
			return err
		}
		key := w.chain.signer
		if trust.VerifySignature(w.raw, key, trust.Signature{KeyID: key.KeyID, Signature: base64.StdEncoding.EncodeToString(signature)}) != nil {
			return fmt.Errorf("signature: %s is not a signature by the key in %s (key ID %s) over %s (SHA-256 %s); compare the signing sheet and supply the matching signature", quote(w.signature), quote(w.path("inputs", releaseFile)), key.KeyID, quote(w.path("document", docFile)), sum(w.raw))
		}
		return fmt.Errorf("signature: check trust-ceremony diagnostics and retry with the same signature")
	}
	if err = w.verifySet(tmp, w.chain.root, false); err != nil {
		return fmt.Errorf("signature: %w", err)
	}
	if a, ok := w.assets[docFile+sig]; ok {
		if err = a.compare(doc + sig); err != nil {
			return err
		}
	}
	if err = rename(tmp, w.path("signed")); err != nil {
		return err
	}
	if err = w.printList(); err != nil {
		return err
	}
	w.nextPublish()
	return nil
}

func (w *owner) printList() error {
	for _, name := range w.uploads() {
		size, digest, err := measure(w.path("signed", name))
		if err != nil {
			return err
		}
		status := "missing"
		if _, ok := w.assets[name]; ok {
			status = "present"
		}
		_, _ = fmt.Fprintln(w.out, name, size, digest, status)
	}
	return nil
}

func (w *owner) complete() error {
	for _, name := range w.uploads() {
		if _, ok := w.assets[name]; !ok {
			return fmt.Errorf("release_incomplete: %s is missing, retry finish --publish", name)
		}
	}
	return nil
}

func (w *owner) upload() error {
	for i, name := range w.uploads() {
		if _, ok := w.assets[name]; ok {
			continue
		}
		if err := w.refresh(); err != nil {
			return err
		}
		// Never add a successor after a predecessor disappeared.
		for _, prior := range w.uploads()[:i] {
			if _, ok := w.assets[prior]; !ok {
				return fmt.Errorf("release_incomplete: check missing %s before retrying finish --publish", prior)
			}
		}
		if _, ok := w.assets[name]; ok {
			continue
		}
		if _, err := w.call(w.path("signed"), "gh", "release", "upload", w.tag, name, "--repo", repo); err != nil {
			return err
		}
	}
	if err := w.refresh(); err != nil {
		return err
	}
	return w.complete()
}

func (w *owner) published() error {
	exists, err := directory(w.path("published"))
	if err != nil {
		return err
	}
	if exists {
		return w.checkFolder("published", "finish --publish "+w.confirmation())
	}
	tmp, err := w.scratch()
	if err != nil {
		return err
	}
	defer discard(tmp)
	// refresh compared the listing with the local originals. Compare every new
	// download with the same sizes and SHA-256 values before trusting this copy.
	if err = w.download(tmp, append(w.files, w.uploads()...)); err != nil {
		return err
	}
	if err = w.verifySet(tmp, w.chain.root, false); err != nil {
		return fmt.Errorf("signature: %w", err)
	}
	if err = copyFiles(tmp, w.inputs, rootFile); err != nil {
		return err
	}
	return w.installFolder(tmp, "published")
}
