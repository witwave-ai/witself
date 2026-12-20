package main

import (
	"fmt"
	"path/filepath"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func (w *owner) finish() error {
	signed, err := directory(w.path("signed"))
	if err != nil {
		return err
	}
	if w.signature != "" {
		if signed {
			return fmt.Errorf("already_signed: use finish --publish for the existing signed/ in %s", w.tag)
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
	}
	if !signed {
		return fmt.Errorf("not_signed: run finish --signature for %s first", w.tag)
	}
	if !exactNames(w.path("signed"), w.uploads()) {
		return fmt.Errorf("signature: check the complete contents of signed/ for %s", w.tag)
	}
	for _, name := range authorityFiles(len(w.chain.rotations)) {
		b, err := read(filepath.Join(w.inputs, name), trust.MaxAuthorityBytes)
		if err != nil || !matches(w.path("signed", name), b) {
			return fmt.Errorf("signature: restore the original signed/%s before publishing", name)
		}
	}
	if err = w.verifySet(w.path("signed"), w.chain.root, false); err != nil {
		return fmt.Errorf("signature: %w", err)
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

func (w *owner) confirmation() string { return w.tag + ":" + sum(w.raw) }

func (w *owner) assemble() error {
	result, err := read(w.path("rehearsal-result.txt"), 8192)
	if err != nil || w.checkResult("rehearsal", result) != nil {
		return fmt.Errorf("not_rehearsed: run rehearse --result for %s before signing", w.tag)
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
		return fmt.Errorf("signature: supply the 384 raw signature bytes for %s", docFile)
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
	w.next("finish", " --publish "+w.confirmation())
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
	if err != nil || exists {
		return err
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
