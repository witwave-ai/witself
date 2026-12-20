package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const day = 24 * time.Hour

func (w *owner) restart() string {
	_, published := w.assets[docFile]
	if signed, err := directory(w.path("signed")); err == nil && !signed && !published {
		return fmt.Sprintf("while there is no signed/ or published component-set.json, remove %q by hand and start again", w.work)
	}
	return "use a new release"
}

func (w *owner) prepare() error {
	if w.action == "prepare" {
		if err := os.Mkdir(w.work, 0700); err != nil && !os.IsExist(err) {
			return fileError(w.work)
		}
	}
	if ok, err := directory(w.work); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("not_prepared: run prepare for %s", w.tag)
	}
	w.inputs = w.path("inputs")
	ready, err := directory(w.inputs)
	if err != nil {
		return err
	}
	if w.action == "prepare" {
		tmp, err := w.scratch()
		if err != nil {
			return err
		}
		defer discard(tmp)
		if err = w.copyInputs(tmp); err != nil {
			return err
		}
		if ready {
			names := append(authorityFiles(len(w.rotations)), "commit", rootFile, releaseFile, installer)
			if !exactNames(w.inputs, names) {
				return fmt.Errorf("folder_differs: supply the original files for %s", w.tag)
			}
			for _, name := range names {
				data, err := read(filepath.Join(tmp, name), maxOutput)
				if err != nil || !matches(filepath.Join(w.inputs, name), data) {
					return fmt.Errorf("folder_differs: supply the original %s for %s", name, w.tag)
				}
			}
		} else {
			w.inputs = tmp
		}
	} else if !ready {
		return fmt.Errorf("not_prepared: run prepare to create inputs/ for %s", w.tag)
	}
	if err = w.loadInputs(); err != nil {
		return err
	}
	if err = w.refresh(); err != nil {
		return err
	}
	if err = w.limits(); err != nil {
		return err
	}
	original, issued, expires, err := w.dates()
	if err != nil {
		return err
	}
	if !ready {
		if err = rename(w.inputs, w.path("inputs")); err != nil {
			return err
		}
		w.inputs = w.path("inputs")
	}
	files, err := directory(w.path("files"))
	if err != nil {
		return err
	}
	if !files {
		if w.action != "prepare" {
			return fmt.Errorf("not_prepared: run prepare to create files/ for %s", w.tag)
		}
		tmp, err := w.scratch()
		if err != nil {
			return err
		}
		defer discard(tmp)
		if err = w.download(tmp, w.files); err != nil {
			return err
		}
		if err = w.evidence(tmp); err != nil {
			return err
		}
		if err = rename(tmp, w.path("files")); err != nil {
			return err
		}
	}
	return w.buildDocument(original, issued, expires)
}

func (w *owner) original() ([]byte, error) {
	exists, err := directory(w.path("document"))
	if err != nil {
		return nil, err
	}
	if exists {
		if !exactNames(w.path("document"), []string{docFile, docFile + ".info.json"}) {
			return nil, fmt.Errorf("document: check document/ and its measurement record, %s", w.restart())
		}
		return read(w.path("document", docFile), trust.MaxComponentSetBytes)
	}
	if w.action != "prepare" {
		return nil, fmt.Errorf("not_prepared: run prepare to create document/ for %s", w.tag)
	}
	a, found := w.assets[docFile]
	if !found {
		return nil, nil
	}
	if a.Size > trust.MaxComponentSetBytes {
		return nil, fmt.Errorf("too_large: check the size of %s on %s", docFile, w.tag)
	}
	tmp, err := w.scratch()
	if err != nil {
		return nil, err
	}
	defer discard(tmp)
	if err = w.download(tmp, []string{docFile}); err != nil {
		return nil, err
	}
	return read(filepath.Join(tmp, docFile), trust.MaxComponentSetBytes)
}

func (w *owner) dates() ([]byte, string, string, error) {
	raw, err := w.original()
	if err != nil {
		return nil, "", "", err
	}
	issue := w.now
	var doc trust.ComponentSet
	if raw != nil {
		doc, err = trust.ParseComponentSet(raw)
		if err != nil {
			return nil, "", "", fmt.Errorf("document: invalid %s, %s", docFile, w.restart())
		}
		issue, _ = time.Parse(time.RFC3339, doc.IssuedAt)
	}
	end := issue.Add(180 * day)
	earliest := docFile
	delegationEnd, _ := time.Parse(time.RFC3339, w.chain.delegation.ExpiresAt)
	if !delegationEnd.After(end) {
		end = delegationEnd
		earliest = delegationFile
	}
	expires := end.Format(time.RFC3339)
	if issue.After(w.now) || raw != nil && doc.ExpiresAt != expires {
		return nil, "", "", fmt.Errorf("document: check the clock and dates of %s, %s", docFile, w.restart())
	}
	for i, r := range w.chain.rotations {
		expiry, _ := time.Parse(time.RFC3339, r.ExpiresAt)
		if expiry.Before(end) {
			end = expiry
			earliest = rotation(i)
		}
	}
	if _, done := w.assets[docFile+sig]; !done && end.Before(w.now.Add(90*day)) {
		return nil, "", "", fmt.Errorf("too_short: renew %s for at least 90 days, %s", earliest, w.restart())
	}
	return raw, issue.Format(time.RFC3339), expires, nil
}

func (w *owner) buildDocument(original []byte, issued, expires string) error {
	tmp, err := w.scratch()
	if err != nil {
		return err
	}
	defer discard(tmp)
	dst := filepath.Join(tmp, docFile)
	args := []string{"set"}
	for i, role := range []string{"app", "service-host", "server", "worker", "postgresql"} {
		args = append(args, "--"+role, w.path("files", w.archives[i]))
	}
	args = append(args, "--checksums", w.path("files", setChecks), "--sbom", w.path("files", sbom), "--license", w.path("files", license),
		"--delegation", w.path("inputs", delegationFile), "--tag", w.tag, "--commit", w.commit, "--issued-at", issued, "--expires-at", expires, "--out", dst)
	if _, err = w.call(w.work, filepath.Join(w.bin, builder), args...); err != nil {
		return fmt.Errorf("document: check component-release set diagnostics for %s and retry with matching inputs", docFile)
	}
	w.raw, err = read(dst, trust.MaxComponentSetBytes)
	if err != nil || !exactNames(tmp, []string{docFile, docFile + ".info.json"}) || original != nil && !bytes.Equal(original, w.raw) {
		return fmt.Errorf("document: cannot reproduce %s, %s", docFile, w.restart())
	}
	w.doc, err = trust.ParseComponentSet(w.raw)
	if err != nil || len(w.doc.Platforms) != 1 || len(w.doc.Platforms[0].Components) != 5 || w.doc.IssuedAt != issued || w.doc.ExpiresAt != expires {
		return fmt.Errorf("document: check %s output and dates", builder)
	}
	exists, err := directory(w.path("document"))
	if err != nil {
		return err
	}
	if !exists {
		return rename(tmp, w.path("document"))
	}
	// Another prepare may have completed while this one was building.
	if !matches(w.path("document", docFile), w.raw) {
		return fmt.Errorf("document: concurrent preparation of %s, retry with the completed folder", docFile)
	}
	return nil
}
