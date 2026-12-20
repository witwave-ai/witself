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

// A release asset name alone proves nothing. Check the two downloads
// against this listing and use only the authority supplied by the owner.
func (w *owner) checkReleaseSignature() error {
	envelope, present := w.assets[docFile+sig]
	if w.signed || !present || w.verifiedRelease != nil {
		return nil
	}
	invalid := fmt.Errorf("release_changed: %s is not a signature of this release owner over the document on the release; remove it from the release by hand, then retry", quote(docFile+sig))
	doc, ok := w.assets[docFile]
	if !ok || doc.Size > trust.MaxComponentSetBytes || envelope.Size > trust.MaxEnvelopeBytes {
		return invalid
	}
	v, _, err := w.verifyAuthority(w.inputs, w.chain.root, len(w.chain.rotations))
	if err != nil {
		return fmt.Errorf("authority: check %w", err)
	}
	raw, err := w.downloadOne(docFile, trust.MaxComponentSetBytes)
	if err != nil {
		return err
	}
	signature, err := w.downloadOne(docFile+sig, trust.MaxEnvelopeBytes)
	if err != nil {
		return err
	}
	out := v.VerifyComponentSet(raw, signature)
	if out.Reason == trust.ReasonNotYetValid && out.KeyID == w.chain.signer.KeyID {
		set, _ := trust.ParseComponentSet(raw)
		return w.futureIssue(set.IssuedAt)
	}
	if !out.Accepted || out.KeyID != w.chain.signer.KeyID {
		return invalid
	}
	w.verifiedRelease = raw
	return nil
}

func (w *owner) downloadOne(name string, limit int64) ([]byte, error) {
	tmp, err := w.scratch()
	if err != nil {
		return nil, err
	}
	defer discard(tmp)
	if err = w.download(tmp, []string{name}); err != nil {
		return nil, err
	}
	return read(filepath.Join(tmp, name), limit)
}

func (w *owner) restart(problem string, removeDocument bool) error {
	// Comparisons can fail before dates has checked the signature.
	if err := w.checkReleaseSignature(); err != nil {
		return err
	}
	if w.signed || w.verifiedRelease != nil {
		return fmt.Errorf("%suse a new release", problem)
	}
	if _, exists := w.assets[docFile]; exists && removeDocument {
		problem += "remove only " + quote(docFile) + " from the release by hand, then "
	}
	return fmt.Errorf("%sremove %s by hand and begin again", problem, quote(w.work))
}

func (w *owner) prepare() error {
	if w.action == "prepare" {
		if err := os.Mkdir(w.work, 0700); err != nil && !os.IsExist(err) {
			return fileError(w.work, err)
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
			if err = w.checkPreparedInputs(names); err != nil {
				return err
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
		if err = checkNames(w.path("document"), "document", []string{docFile, docFile + ".info.json"}, w.restoreDocument); err != nil {
			return nil, err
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
		return nil, w.restart(fmt.Sprintf("too_large: %s on %s exceeds the size limit; ", quote(docFile), w.tag), true)
	}
	w.fromRelease = true
	if w.verifiedRelease != nil {
		return w.verifiedRelease, nil
	}
	return w.downloadOne(docFile, trust.MaxComponentSetBytes)
}

func (w *owner) futureIssue(issue string) error {
	return fmt.Errorf("document: %s was issued at %s, now it is %s; correct the clock or retry after %s", quote(docFile), issue, w.now.Format(time.RFC3339), issue)
}

func (w *owner) dates() ([]byte, string, string, error) {
	if err := w.checkReleaseSignature(); err != nil {
		return nil, "", "", err
	}
	raw, err := w.original()
	if err != nil {
		return nil, "", "", err
	}
	issue := w.now
	var doc trust.ComponentSet
	if raw != nil {
		doc, err = trust.ParseComponentSet(raw)
		if err != nil {
			return nil, "", "", w.restart("document: invalid "+quote(docFile)+"; ", true)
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
	if issue.After(w.now) {
		return nil, "", "", w.futureIssue(doc.IssuedAt)
	}
	if raw != nil && doc.ExpiresAt != expires {
		return nil, "", "", w.restart("document: cannot reproduce the expiry time of "+quote(docFile)+"; ", true)
	}
	if w.fromRelease {
		_, _ = fmt.Fprintf(w.out, "The issue and expiry times come from %s on the release. If you did not publish it, remove that file from the release and %s by hand and begin again.\n", quote(docFile), quote(w.work))
	}
	for i, r := range w.chain.rotations {
		expiry, _ := time.Parse(time.RFC3339, r.ExpiresAt)
		if expiry.Before(end) {
			end = expiry
			earliest = rotation(i)
		}
	}
	if !w.signed && w.verifiedRelease == nil && end.Before(w.now.Add(90*day)) {
		return nil, "", "", w.restart("too_short: renew "+quote(earliest)+" for at least 90 days; ", earliest == docFile)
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
		return onExit(err, fmt.Errorf("document: check component-release set diagnostics for %s and retry with matching inputs", docFile))
	}
	w.raw, err = read(dst, trust.MaxComponentSetBytes)
	if err != nil {
		return fmt.Errorf("document: check %s output and retry (%w)", builder, err)
	}
	if !exactNames(tmp, []string{docFile, docFile + ".info.json"}) {
		return fmt.Errorf("document: check the output files from %s and retry", builder)
	}
	if original != nil && !bytes.Equal(original, w.raw) {
		return w.restart("document: cannot reproduce "+quote(docFile)+"; ", true)
	}
	w.doc, err = trust.ParseComponentSet(w.raw)
	if err != nil || w.doc.Source.Commit != w.commit || len(w.doc.Platforms) != 1 || len(w.doc.Platforms[0].Components) != 5 || w.doc.IssuedAt != issued || w.doc.ExpiresAt != expires {
		return fmt.Errorf("document: check %s output, commit and dates", builder)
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

// A complete rotation pair can be missing from the arguments on a retry.
// Do not instruct the owner to remove a member of the original chain.
func (w *owner) checkPreparedInputs(names []string) error {
	err := checkNames(w.inputs, "folder_differs", names, restore)
	if err != nil && len(w.rotations) < maxRotations {
		next := filepath.Join(w.inputs, rotation(len(w.rotations)))
		if regular(next, trust.MaxAuthorityBytes) && regular(next+sig, trust.MaxEnvelopeBytes) {
			return fmt.Errorf("folder_differs: %s and its envelope are already in inputs; supply the original --rotation arguments and retry", quote(next))
		}
	}
	return err
}
