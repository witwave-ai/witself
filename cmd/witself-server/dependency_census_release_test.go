package main

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const censusReleaseServerID = "witself-server"

type censusReleaseFile struct {
	Version  int
	Builds   []censusReleaseBuild
	Build    yaml.Node
	Env      yaml.Node
	Includes yaml.Node
}

type censusReleaseBuild struct {
	ID, Main     string
	GOOS, GOARCH []string
	Env, Flags   []string
	Tags         yaml.Node
	Ignore       []censusReleaseIgnore
	Other        map[string]yaml.Node `yaml:",inline"`
}

func (build *censusReleaseBuild) UnmarshalYAML(node *yaml.Node) error {
	var identity struct{ ID string }
	if err := node.Decode(&identity); err != nil {
		return err
	}
	build.ID = identity.ID
	if build.ID != censusReleaseServerID {
		return nil
	}
	type buildFields censusReleaseBuild
	return node.Decode((*buildFields)(build))
}

type censusReleaseIgnore struct {
	GOOS, GOARCH string
	Other        map[string]yaml.Node `yaml:",inline"`
}

func (release censusReleaseFile) server() (int, error) {
	index := -1
	for i := range release.Builds {
		id := release.Builds[i].ID
		if id == "" {
			return -1, censusFailure("release build identity unclear")
		}
		if id == censusReleaseServerID {
			if index >= 0 {
				return -1, censusFailure("release server build ambiguous")
			}
			index = i
		}
	}
	if index < 0 {
		return -1, censusFailure("release server build missing")
	}
	return index, nil
}

func (release censusReleaseFile) compare() error {
	if release.Version != 2 || release.Build.Kind != 0 || release.Env.Kind != 0 || release.Includes.Kind != 0 {
		return censusFailure("release configuration override unsupported")
	}
	index, err := release.server()
	if err != nil {
		return err
	}
	build := &release.Builds[index]
	if build.Main != "./cmd/witself-server" {
		return censusFailure("release server main differs")
	}
	for key := range build.Other {
		if key != "binary" && key != "ldflags" {
			return censusFailure("release server build override unsupported")
		}
	}
	if !slices.Contains(build.Env, "CGO_ENABLED="+censusReleaseSettings.cgo) {
		return censusFailure("release server cgo setting differs")
	}
	if len(build.Env) != 1 {
		return censusFailure("release server environment override unsupported")
	}
	if build.Tags.Kind != 0 || censusReleaseSettings.tags != "" {
		return censusFailure("release server build tags present")
	}
	for _, flag := range build.Flags {
		for _, field := range strings.Fields(flag) {
			name, _, _ := strings.Cut(field, "=")
			if name == "-tags" || name == "--tags" {
				return censusFailure("release server build tags present")
			}
		}
	}
	if len(build.Flags) != 0 {
		return censusFailure("release server build flags unsupported")
	}
	return build.compareTargets()
}

var censusReleaseAxis = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

func (build *censusReleaseBuild) compareTargets() error {
	if len(build.GOOS) == 0 || len(build.GOARCH) == 0 {
		return censusFailure("release server target axes missing")
	}
	ignored := make(map[string]bool, len(build.Ignore))
	for _, target := range build.Ignore {
		if len(target.Other) != 0 || !censusReleaseAxis.MatchString(target.GOOS) || !censusReleaseAxis.MatchString(target.GOARCH) {
			return censusFailure("release server target exclusion unsupported")
		}
		ignored[target.GOOS+"/"+target.GOARCH] = true
	}
	actual := make(map[string]bool)
	for _, goos := range build.GOOS {
		for _, goarch := range build.GOARCH {
			if !censusReleaseAxis.MatchString(goos) || !censusReleaseAxis.MatchString(goarch) {
				return censusFailure("release server target label invalid")
			}
			target := goos + "/" + goarch
			if ignored[target] {
				continue
			}
			if !slices.Contains(censusReleaseSettings.targets, target) {
				return censusFailure("release server extra target " + target)
			}
			actual[target] = true
		}
	}
	for _, target := range censusReleaseSettings.targets {
		if !actual[target] {
			return censusFailure("release server missing target " + target)
		}
	}
	return nil
}

func TestUpdateInitializerCensusRelease(t *testing.T) {
	repo, err := censusCheckoutRoot("../..")
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(repo, ".goreleaser.yaml"))
	if err != nil {
		t.Fatal("release configuration unreadable")
	}
	var release censusReleaseFile
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	if decoder.Decode(&release) != nil || decoder.Decode(&yaml.Node{}) != io.EOF {
		t.Fatal("release configuration must be one readable YAML document")
	}
	if err := release.compare(); err != nil {
		t.Fatal(err)
	}
	server, err := release.server()
	if err != nil {
		t.Fatal(err)
	}
	control := func(name string, want censusFailure, change func(*testing.T, *censusReleaseFile, *censusReleaseBuild)) {
		t.Run(name, func(t *testing.T) {
			variant := release
			variant.Builds = slices.Clone(release.Builds)
			change(t, &variant, &variant.Builds[server])
			if got := variant.compare(); got != want {
				t.Fatalf("got %v, want %v", got, want)
			}
		})
	}
	control("target_added", "release server extra target linux/386", func(t *testing.T, variant *censusReleaseFile, build *censusReleaseBuild) {
		extra := censusReleaseIgnore{GOOS: "linux", GOARCH: "386"}
		build.GOARCH = slices.Concat(build.GOARCH, []string{extra.GOARCH})
		build.Ignore = slices.Clone(build.Ignore)
		for _, goos := range build.GOOS {
			if goos != extra.GOOS {
				build.Ignore = append(build.Ignore, censusReleaseIgnore{GOOS: goos, GOARCH: extra.GOARCH})
			}
		}
		build.Ignore = append(build.Ignore, extra)
		if err := variant.compare(); err != nil {
			t.Fatalf("excluded target baseline: %v", err)
		}
		build.Ignore = build.Ignore[:len(build.Ignore)-1]
	})
	control("target_removed", "release server missing target darwin/arm64", func(_ *testing.T, _ *censusReleaseFile, build *censusReleaseBuild) {
		build.Ignore = slices.Concat(build.Ignore, []censusReleaseIgnore{{GOOS: "darwin", GOARCH: "arm64"}})
	})
	control("cgo_on", "release server cgo setting differs", func(_ *testing.T, _ *censusReleaseFile, build *censusReleaseBuild) {
		build.Env = []string{"CGO_ENABLED=1"}
	})
	control("tag_present", "release server build tags present", func(_ *testing.T, _ *censusReleaseFile, build *censusReleaseBuild) {
		build.Flags = []string{"-tags=census_release_control"}
	})
	control("server_absent", "release server build missing", func(_ *testing.T, variant *censusReleaseFile, _ *censusReleaseBuild) {
		variant.Builds = slices.Delete(variant.Builds, server, server+1)
	})
}
