package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	repo      = "witwave-ai/witself"
	api       = "repos/" + repo
	checks    = "checksums.txt"
	setChecks = "component-set-checksums.txt"
	bundle    = ".sigstore.json"
	sbom      = "component-set.sbom.json"
	license   = "component-set-licenses.txt"
)

var (
	pgPattern     = regexp.MustCompile(`^postgresql-16\.[0-9]+-linux-amd64\.zip$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-fA-F]{64}$`)
)

type asset struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	Digest string `json:"digest"`
	State  string `json:"state"`
}

func (a asset) matches(size int64, digest string) bool {
	return size == a.Size && strings.EqualFold("sha256:"+digest, a.Digest)
}

func (a asset) compare(path string) error {
	size, digest, err := measure(path)
	if err != nil {
		return err
	}
	if !a.matches(size, digest) {
		return fmt.Errorf("release_changed: %s differs from the release; check the release and retry", quote(knownPath(path)))
	}
	return nil
}

func listing(data []byte) (map[string]asset, error) {
	var pages [][]asset
	if json.Unmarshal(data, &pages) != nil || len(pages) == 0 {
		return nil, fmt.Errorf("asset_unfinished: check the release asset listing and retry")
	}
	assets := map[string]asset{}
	for _, page := range pages {
		if page == nil {
			return nil, fmt.Errorf("asset_unfinished: check the missing asset page and retry")
		}
		for _, a := range page {
			if a.Name == "" || assets[a.Name].Name != "" || a.Size <= 0 || !digestPattern.MatchString(a.Digest) || a.State != "uploaded" {
				return nil, fmt.Errorf("asset_unfinished: inspect %s and remove only the interrupted upload before retrying", quote(a.Name))
			}
			assets[a.Name] = a
		}
	}
	return assets, nil
}

func (w *owner) refresh() error {
	sha, err := w.call(w.work, "gh", "api", api+"/commits/"+w.tag, "--jq", ".sha")
	if err != nil {
		return err
	}
	if strings.TrimSuffix(string(sha), "\n") != w.commit {
		return fmt.Errorf("tag_moved: verify %s against %s in the owner's clone", w.tag, w.commit)
	}
	raw, err := w.call(w.work, "gh", "api", api+"/releases/tags/"+w.tag)
	if err != nil {
		return err
	}
	var r struct {
		ID                int64
		Tag               string `json:"tag_name"`
		Draft, Prerelease *bool
		Immutable         bool
	}
	if json.Unmarshal(raw, &r) != nil || r.ID <= 0 || r.Tag != w.tag || r.Draft == nil || *r.Draft || r.Prerelease == nil || *r.Prerelease || r.Immutable {
		return fmt.Errorf("release_state: check that %s is a mutable, published stable release with a valid ID", w.tag)
	}
	raw, err = w.call(w.work, "gh", "api", "--paginate", "--slurp", api+"/releases/"+strconv.FormatInt(r.ID, 10)+"/assets?per_page=100")
	if err != nil {
		return err
	}
	w.verifiedRelease = nil
	w.assets, err = listing(raw)
	if err != nil {
		return err
	}
	if err = w.required(); err != nil {
		return err
	}
	w.signed, err = directory(w.path("signed"))
	if err != nil {
		return err
	}
	return w.compareLocal()
}

func (w *owner) required() error {
	var pg string
	for name := range w.assets {
		if pgPattern.MatchString(name) {
			if pg != "" {
				return fmt.Errorf("release_incomplete: provide exactly one PostgreSQL 16 Linux amd64 archive")
			}
			pg = name
		}
	}
	files, err := directory(w.path("files"))
	if err != nil {
		return err
	}
	if files {
		entries, err := os.ReadDir(w.path("files"))
		if err != nil {
			return fileError(w.path("files"), err)
		}
		for _, e := range entries {
			if pgPattern.MatchString(e.Name()) && e.Name() != pg && (pg == "" || !regular(w.path("files", pg), 1<<31)) {
				return missingRelease(e.Name())
			}
		}
	}
	if pg == "" {
		if files {
			return fmt.Errorf("release_incomplete: the PostgreSQL 16 Linux amd64 archive is missing from the release; restore the original file there and retry")
		}
		return fmt.Errorf("release_incomplete: wait for the PostgreSQL 16 Linux amd64 archive")
	}
	suffix := "_" + w.tag[1:] + "_linux_amd64"
	w.archives = []string{"witself-set-app" + suffix + ".tar.gz", "witself-set-service-host" + suffix + ".zip", "witself-set-server" + suffix + ".zip", "witself-set-worker" + suffix + ".zip", pg}
	w.files = append([]string{checks, checks + bundle, setChecks, setChecks + bundle, sbom, license}, w.archives...)
	for _, name := range w.files {
		if _, ok := w.assets[name]; !ok {
			if files {
				return missingRelease(name)
			}
			return fmt.Errorf("release_incomplete: %s is missing from the release; wait for its upload and retry", quote(name))
		}
	}
	auth := authorityFiles(len(w.chain.rotations))
	for name := range w.assets {
		if strings.HasPrefix(name, "root-rotation-") && !slices.Contains(auth, name) {
			return fmt.Errorf("release_changed: unexpected %s on the release; %s", quote(name), unpublished(name, "supply the matching rotations"))
		}
	}
	return nil
}

func missingRelease(name string) error {
	return fmt.Errorf("release_incomplete: %s is missing from the release; restore the original file there and retry", quote(name))
}

func unpublished(name, published string) string {
	return "if you did not publish it, remove only " + quote(name) + " from the release by hand and retry; if you did, " + published
}

func (w *owner) move(dir string) string {
	return "move " + quote(w.path(dir)) + " out of " + quote(w.work)
}

func (w *owner) repairFiles(string) string { return w.move("files") + " and repeat prepare" }

func archiveDigests(doc trust.ComponentSet) map[string]string {
	digests := make(map[string]string)
	for _, platform := range doc.Platforms {
		if platform.OS == "linux" && platform.Arch == "amd64" {
			for _, c := range platform.Components {
				digests[c.Archive.Name] = c.Archive.SHA256
			}
		}
	}
	return digests
}

func changedArchive(original string) error {
	return fmt.Errorf("release_changed: %s on the release differs from %s; put the original %s back on the release by hand and retry, or use a new release", quote(filepath.Base(original)), quote(docFile), quote(original))
}

func (w *owner) restoreDocument(name string) string {
	if w.signedRaw != nil && name == docFile {
		return "copy " + quote(w.path("signed", docFile)) + " back to " + quote(w.path("document", docFile)) + " and retry"
	}
	return restore(name)
}

func (w *owner) repairSigned(name string) string {
	return w.repairCopy(w.path("signed", name))
}

func (w *owner) repairCopy(path string) string {
	if _, ok := w.assets[filepath.Base(path)]; ok && w.verifiedRelease != nil {
		return "restore " + quote(path) + " from the file of that name on the release and retry"
	}
	return w.reassemble()
}

func (w *owner) reassemble() string {
	return w.move("signed") + " and give the same signature again with finish --signature"
}

func (w *owner) damagedSigned() error {
	return fmt.Errorf("signature: %s does not verify; %s", quote(w.path("signed")), w.reassemble())
}

func (w *owner) compareLocal() error {
	if _, err := directory(w.inputs); err != nil {
		return err
	}
	if err := w.compareFolder(w.inputs, authorityFiles(len(w.chain.rotations))); err != nil {
		return err
	}
	document, err := directory(w.path("document"))
	if err != nil {
		return err
	}
	if files, err := directory(w.path("files")); err != nil {
		return err
	} else if files {
		if err = checkNames(w.path("files"), "release_changed", w.files, w.repairFiles); err != nil {
			return err
		}
		if err = w.compareFolder(w.path("files"), w.files); err != nil {
			return err
		}
	}
	w.signedRaw = nil
	check := *w
	if w.signed {
		check.raw, _ = read(w.path("signed", docFile), trust.MaxComponentSetBytes)
		if check.validSigned() {
			w.signedRaw = check.raw
		} else if err = w.checkReleaseSignature(true); err != nil {
			return err
		} else if !document && w.action == "prepare" && w.verifiedRelease == nil {
			return nil // Rebuild document/ before asking for the signature again.
		}
		if err = checkNames(w.path("signed"), "signature", w.uploads(), w.repairSigned); err != nil {
			return err
		}
	}
	if document {
		if err = checkNames(w.path("document"), "document", []string{docFile, docFile + ".info.json"}, w.restoreDocument); err != nil {
			return err
		}
		if err = w.compareFolder(w.path("document"), []string{docFile}); err != nil {
			return err
		}
	}
	if !w.signed {
		return nil
	}
	if err = w.compareFolder(w.path("signed"), w.uploads()); err != nil {
		return err
	}
	if path := w.path("document", docFile); document && check.raw != nil && !matches(path, check.raw) {
		step := w.reassemble()
		if w.signedRaw != nil {
			step = w.restoreDocument(docFile)
		}
		return fmt.Errorf("document: %s differs from the signed copy; %s", quote(path), step)
	}
	if w.signedRaw == nil {
		return w.damagedSigned()
	}
	return nil
}

func (w *owner) compareFolder(dir string, names []string) error {
	for _, name := range names {
		if a, ok := w.assets[name]; ok {
			path := filepath.Join(dir, name)
			size, digest, err := measure(path)
			if err != nil {
				return err
			}
			if !a.matches(size, digest) {
				return w.difference(a, dir, path, digest)
			}
		}
	}
	return nil
}

func (w *owner) difference(a asset, dir, path, local string) error {
	problem := "release_changed: " + quote(knownPath(path)) + " differs from the release; "
	switch dir {
	case w.inputs:
		if w.inputs == w.path("inputs") {
			// finish --publish uploads the original of this folder again.
			return fmt.Errorf("%sif another work folder published it, continue there; otherwise remove only %s from the release by hand and retry", problem, quote(a.Name))
		}
		return fmt.Errorf("%s%s", problem, unpublished(a.Name, "supply the original "+quote(a.Name)))
	case w.path("files"):
		raw, _ := read(w.path("document", docFile), trust.MaxComponentSetBytes)
		doc, err := trust.ParseComponentSet(raw)
		if digest := archiveDigests(doc)[a.Name]; err == nil && digest != "" {
			if strings.EqualFold(a.Digest, "sha256:"+digest) {
				problem = "release_changed: " + quote(path) + " is damaged; "
			} else if local == digest {
				return changedArchive(path)
			}
		}
		return fmt.Errorf("%s%s", problem, w.repairFiles(a.Name))
	case w.path("document"):
		if w.signedRaw != nil && a.compare(w.path("signed", docFile)) == nil {
			return fmt.Errorf("%s%s", problem, w.restoreDocument(docFile))
		}
	}
	if !w.signed || w.signedRaw != nil {
		if err := w.checkReleaseSignature(true); err != nil {
			return err
		}
	}
	switch {
	case !w.signed && w.verifiedRelease != nil:
		return fmt.Errorf("%sthe set is already signed and published; move %s away and repeat prepare", problem, quote(w.work))
	case !w.signed:
		return fmt.Errorf("%sif another work folder is publishing this release, continue there; otherwise remove only %s from the release by hand and retry", problem, quote(docFile))
	case w.signedRaw == nil:
		return fmt.Errorf("%s%s", problem, w.repairCopy(path))
	case w.verifiedRelease != nil:
		return fmt.Errorf("%sthe release contains another signed set; use a new release", problem)
	default:
		return fmt.Errorf("%s%s", problem, unpublished(a.Name, "use a new release"))
	}
}

func (w *owner) limits() error {
	left := int64(trust.MaxArchiveBytes)
	for _, name := range w.files {
		size := w.assets[name].Size
		limit := left
		switch name {
		case checks, checks + bundle, setChecks, setChecks + bundle:
			limit = min(limit, 1<<20)
		case sbom, license:
			limit = min(limit, 64<<20)
		}
		if size > limit {
			return fmt.Errorf("too_large: check the size of %s and the total release size", name)
		}
		left -= size
	}
	return nil
}

func (w *owner) download(dir string, names []string) error {
	args := []string{"release", "download", w.tag, "--repo", repo, "--dir", "."}
	for _, name := range names {
		args = append(args, "--pattern", name)
	}
	if _, err := w.call(dir, "gh", args...); err != nil {
		return err
	}
	if !exactNames(dir, names) {
		return fmt.Errorf("release_changed: check downloaded filenames against %s", w.tag)
	}
	for _, name := range names {
		if err := w.assets[name].compare(filepath.Join(dir, name)); err != nil {
			return err
		}
	}
	return nil
}

func (w *owner) evidence(dir string) error {
	ref := "refs/tags/" + w.tag
	for _, item := range []struct{ file, workflow, trigger string }{
		{checks, "release.yml", "push"}, {setChecks, "component-set.yml", "workflow_dispatch"},
	} {
		_, err := w.call(dir, "cosign", "verify-blob", "--bundle", item.file+bundle,
			"--certificate-identity", "https://github.com/"+repo+"/.github/workflows/"+item.workflow+"@"+ref,
			"--certificate-oidc-issuer", "https://token.actions.githubusercontent.com",
			"--certificate-github-workflow-repository", repo, "--certificate-github-workflow-ref", ref,
			"--certificate-github-workflow-sha", w.commit, "--certificate-github-workflow-trigger", item.trigger, item.file)
		if err != nil {
			return onExit(err, fmt.Errorf("evidence: check the signature and workflow for %s", item.file))
		}
	}
	for _, name := range w.archives {
		_, err := w.call(dir, "gh", "attestation", "verify", name, "--repo", repo, "--signer-workflow", repo+"/.github/workflows/component-set.yml", "--signer-digest", w.commit, "--source-ref", ref, "--source-digest", w.commit, "--deny-self-hosted-runners")
		if err != nil {
			return onExit(err, fmt.Errorf("evidence: check the build attestation for %s", name))
		}
	}
	return nil
}
