package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const day = 24 * time.Hour

// Only a verified signature on a parsed document carries a key ID.
// A later policy refusal does not make that signature disposable.
func (w *owner) checkReleaseSignature(conflict bool) error {
	envelope, present := w.assets[docFile+sig]
	if !present || w.signed && !conflict {
		return nil
	}
	var invalid error
	if !conflict { // A conflict has its own refusal even when the pair is unusable.
		invalid = fmt.Errorf("release_changed: %s is not signed by a key in the supplied delegation; %s", quote(docFile+sig), unpublished(docFile+sig, "supply the inputs it was made with"))
	}
	doc, ok := w.assets[docFile]
	if !ok && !conflict {
		return fmt.Errorf("release_changed: %s is on the release without %s; put the original %s back on the release by hand and retry; if you did not publish the signature, remove only %s from the release by hand and retry", quote(docFile+sig), quote(docFile), quote(docFile), quote(docFile+sig))
	}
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
	switch {
	case out.KeyID == "":
		return invalid
	case out.KeyID != w.chain.signer.KeyID:
		return fmt.Errorf("release_changed: %s is a signature by key ID %s; supply the matching --release-key", quote(docFile+sig), out.KeyID)
	case out.Accepted:
		w.verifiedRelease = raw
		return nil
	case out.Reason == trust.ReasonNotYetValid:
		set, _ := trust.ParseComponentSet(raw)
		return w.futureIssue(set.IssuedAt)
	case out.Reason == trust.ReasonExpired:
		set, _ := trust.ParseComponentSet(raw)
		return fmt.Errorf("release_changed: %s on the release expired at %s; leave it there and use a new release for a new set", quote(docFile), set.ExpiresAt)
	default:
		return fmt.Errorf("release_changed: %s is a genuine signature by key ID %s (%s); leave it there and supply the inputs it was made with", quote(docFile+sig), out.KeyID, out.Reason)
	}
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
	if w.signed || w.verifiedRelease != nil {
		return fmt.Errorf("%suse a new release", problem)
	}
	if _, exists := w.assets[docFile]; exists && removeDocument {
		problem += "remove only " + quote(docFile) + " from the release by hand, then "
	}
	// The raw signature may be kept in this folder. Never advise to delete it.
	return fmt.Errorf("%smove %s away and begin again", problem, quote(w.work))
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
					if src := w.inputPaths()[name]; src != "" {
						dst := quote(filepath.Join(w.inputs, name))
						return fmt.Errorf("folder_differs: %s and %s differ; if the supplied file is the original, copy it to %s and retry; otherwise supply the original", dst, quote(src), dst)
					}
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
		for name, digest := range archiveDigests(w.doc) {
			if !strings.EqualFold(w.assets[name].Digest, "sha256:"+digest) {
				return changedArchive(name)
			}
		}
		if err = w.evidence(tmp); err != nil {
			return err
		}
		if err = rename(tmp, w.path("files")); err != nil {
			return err
		}
	}
	err = w.buildDocument(original, issued, expires)
	if err == nil && w.signed && w.signedRaw == nil {
		return w.damagedSigned()
	}
	return err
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
	if w.signedRaw != nil {
		return w.signedRaw, nil
	}
	a, found := w.assets[docFile]
	if !found {
		if w.signed {
			// Recover the original dates for a second assembly, never authority.
			check := *w
			check.raw, _ = read(w.path("rehearsal", docFile), trust.MaxComponentSetBytes)
			root, err := public(w.path("rehearsal", rootFile), testLabel)
			if err == nil && check.verifySet(w.path("rehearsal"), root, true) == nil {
				return check.raw, nil
			}
		}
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
	if err := w.checkReleaseSignature(false); err != nil {
		return nil, "", "", err
	}
	raw, err := w.original()
	if err != nil {
		return nil, "", "", err
	}
	issue := w.now
	if raw != nil {
		w.doc, err = trust.ParseComponentSet(raw)
		if err != nil {
			return nil, "", "", w.restart("document: invalid "+quote(docFile)+"; ", true)
		}
		issue, _ = time.Parse(time.RFC3339, w.doc.IssuedAt)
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
		return nil, "", "", w.futureIssue(w.doc.IssuedAt)
	}
	if raw != nil && w.doc.ExpiresAt != expires {
		return nil, "", "", w.restart("document: cannot reproduce the expiry time of "+quote(docFile)+"; ", true)
	}
	if w.fromRelease && w.verifiedRelease == nil && !w.signed {
		_, _ = fmt.Fprintf(w.out, "The issue and expiry times come from %s on the release. If you did not publish it, remove that file from the release by hand, move %s away and begin again.\n", quote(docFile), quote(w.work))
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

// The arguments on a retry can lack a complete rotation pair or have one too
// many. Do not instruct the owner to remove a member of the original chain, or
// to restore one that never belonged to it.
func (w *owner) checkPreparedInputs(names []string) error {
	err := checkNames(w.inputs, "folder_differs", names, restore)
	if n := len(w.rotations); err != nil && n > 0 {
		last := filepath.Join(w.inputs, rotation(n-1))
		_, file := os.Lstat(last)
		_, envelope := os.Lstat(last + sig)
		if os.IsNotExist(file) && os.IsNotExist(envelope) {
			return fmt.Errorf("folder_differs: %s and its envelope are not in inputs; supply only the original --rotation arguments and retry", quote(last))
		}
	}
	if err != nil && len(w.rotations) < maxRotations {
		next := filepath.Join(w.inputs, rotation(len(w.rotations)))
		if regular(next, trust.MaxAuthorityBytes) && regular(next+sig, trust.MaxEnvelopeBytes) {
			return fmt.Errorf("folder_differs: %s and its envelope are already in inputs; supply the original --rotation arguments and retry", quote(next))
		}
	}
	return err
}
