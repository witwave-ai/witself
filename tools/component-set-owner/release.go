package main

import (
	"encoding/json"
	"fmt"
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

func (a asset) compare(path string) error {
	size, digest, err := measure(path)
	if err != nil || size != a.Size || !strings.EqualFold("sha256:"+digest, a.Digest) {
		return fmt.Errorf("release_changed: %q differs from the release, verify the release and local copies before continuing", path)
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
				return nil, fmt.Errorf("asset_unfinished: inspect %q and remove only the interrupted upload before retrying", a.Name)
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
	w.assets, err = listing(raw)
	if err != nil {
		return err
	}
	if err = w.required(); err != nil {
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
	if pg == "" {
		return fmt.Errorf("release_incomplete: wait for the PostgreSQL 16 Linux amd64 archive")
	}
	suffix := "_" + w.tag[1:] + "_linux_amd64"
	w.archives = []string{"witself-set-app" + suffix + ".tar.gz", "witself-set-service-host" + suffix + ".zip", "witself-set-server" + suffix + ".zip", "witself-set-worker" + suffix + ".zip", pg}
	w.files = append([]string{checks, checks + bundle, setChecks, setChecks + bundle, sbom, license}, w.archives...)
	for _, name := range w.files {
		if _, ok := w.assets[name]; !ok {
			return fmt.Errorf("release_incomplete: wait for %s to be uploaded", name)
		}
	}
	auth := authorityFiles(len(w.chain.rotations))
	for name := range w.assets {
		if strings.HasPrefix(name, "root-rotation-") && !slices.Contains(auth, name) {
			return fmt.Errorf("release_changed: unexpected %q, check the root history and use a new release", name)
		}
	}
	return nil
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
		if part.dir == w.path("files") && !exactNames(part.dir, w.files) {
			return fmt.Errorf("release_changed: check filenames in files/ against %s", w.tag)
		}
		for _, name := range part.names {
			if a, ok := w.assets[name]; ok {
				if err = a.compare(filepath.Join(part.dir, name)); err != nil {
					return err
				}
			}
		}
	}
	return nil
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
			return fmt.Errorf("evidence: check the signature and workflow for %s", item.file)
		}
	}
	for _, name := range w.archives {
		_, err := w.call(dir, "gh", "attestation", "verify", name, "--repo", repo, "--signer-workflow", repo+"/.github/workflows/component-set.yml", "--signer-digest", w.commit, "--source-ref", ref, "--source-digest", w.commit, "--deny-self-hosted-runners")
		if err != nil {
			return fmt.Errorf("evidence: check the build attestation for %s", name)
		}
	}
	return nil
}
