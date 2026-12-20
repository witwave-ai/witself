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

func (a asset) matches(path string) (bool, error) {
	size, digest, err := measure(path)
	return size == a.Size && strings.EqualFold("sha256:"+digest, a.Digest), err
}

func (a asset) compare(path string) error {
	match, err := a.matches(path)
	if err != nil {
		return err
	}
	if !match {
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
			return fmt.Errorf("release_changed: unexpected %s on the release; check the root history and supply the matching rotations", quote(name))
		}
	}
	return nil
}

func missingRelease(name string) error {
	return fmt.Errorf("release_incomplete: %s is missing from the release; restore the original file there and retry", quote(name))
}

func (w *owner) repairFiles(string) string {
	return "remove " + quote(w.path("files")) + " by hand and repeat prepare"
}

func (w *owner) restoreDocument(name string) string {
	if w.signed && name == docFile {
		// Either copy could be damaged. Authenticate the proposed source
		// before telling the owner to overwrite the other one.
		source := w.path("signed", docFile)
		check := *w
		raw, err := read(source, trust.MaxComponentSetBytes)
		check.raw = raw
		if err != nil || check.verifySet(w.path("signed"), w.chain.root, false) != nil {
			return "check " + quote(source) + " and its signature against the originals before restoring either copy"
		}
		return "copy " + quote(source) + " back to " + quote(w.path("document", docFile)) + " and retry"
	}
	return restore(name)
}

func (w *owner) compareLocal() error {
	for _, part := range []struct {
		dir   string
		names []string
	}{
		{w.inputs, authorityFiles(len(w.chain.rotations))},
		{w.path("files"), w.files},
		{w.path("document"), []string{docFile}},
		{w.path("signed"), w.uploads()},
	} {
		exists, err := directory(part.dir)
		if err != nil {
			return err
		}
		if !exists {
			continue
		}
		switch part.dir {
		case w.path("files"):
			err = checkNames(part.dir, "release_changed", w.files, w.repairFiles)
		case w.path("document"):
			err = checkNames(part.dir, "document", []string{docFile, docFile + ".info.json"}, w.restoreDocument)
		case w.path("signed"):
			err = checkNames(part.dir, "signature", w.uploads(), restore)
		}
		if err != nil {
			return err
		}
		for _, name := range part.names {
			a, ok := w.assets[name]
			if !ok {
				continue
			}
			path := filepath.Join(part.dir, name)
			match, err := a.matches(path)
			if err != nil {
				return err
			}
			if !match {
				return w.difference(a, part.dir, path)
			}
		}
	}
	if w.signed && regular(w.path("document", docFile), 1<<31) {
		signed, err := read(w.path("signed", docFile), trust.MaxComponentSetBytes)
		if err != nil {
			return err
		}
		if !matches(w.path("document", docFile), signed) {
			return fmt.Errorf("document: %s differs from the signed copy; %s", quote(w.path("document", docFile)), w.restoreDocument(docFile))
		}
	}
	return nil
}

func (w *owner) difference(a asset, dir, path string) error {
	problem := "release_changed: " + quote(knownPath(path)) + " differs from the release; "
	switch dir {
	case w.path("files"):
		problem += "if only the local copy is damaged, " + w.repairFiles(a.Name) + "; if the release changed, "
	case w.path("document"):
		if w.signed && a.compare(w.path("signed", docFile)) == nil {
			return fmt.Errorf("%s%s", problem, w.restoreDocument(docFile))
		}
		if _, hasEnvelope := w.assets[docFile+sig]; !w.signed && !hasEnvelope {
			if a.Size > trust.MaxComponentSetBytes {
				return w.restart(problem, true)
			}
			raw, err := w.downloadOne(docFile, trust.MaxComponentSetBytes)
			if err != nil {
				return err
			}
			_, err = trust.ParseComponentSet(raw)
			return w.restart(problem, err != nil)
		}
	}
	return w.restart(problem, false)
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
