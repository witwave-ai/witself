package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const serviceHostBuildID = "witself-service-host"

var (
	errHostBuildOverride    = errors.New("unexpected top-level release key")
	errHostBuildIdentity    = errors.New("service host or server build identity is missing or ambiguous")
	errHostBuildStamps      = errors.New("service host or server linker flags changed")
	errHostBuildSettings    = errors.New("service host or server build settings changed")
	errHostBuildArchiveIDs  = errors.New("archive requires explicit build IDs")
	errHostBuildArchiveLeak = errors.New("archive selects the service host")
	errHostBuildDockerIDs   = errors.New("release Docker image requires explicit build IDs")
	errHostBuildDockerLeak  = errors.New("release Docker image selects the service host")
	errHostBuildBackupIDs   = errors.New("PostgreSQL backup image requires the none selection")
	errHostBuildSBOM        = errors.New("release SBOMs must select archives")
)

func TestServiceHostBuildOnly(t *testing.T) {
	if err := checkServiceHostBuild(readServiceHostRelease(t)); err != nil {
		t.Fatal(err)
	}
}

func TestServiceHostBuildOnlyControls(t *testing.T) {
	for _, row := range []struct {
		name string
		edit func(map[string]any)
		want error
	}{
		{"missing_stamp", func(config map[string]any) {
			for _, entry := range config["builds"].([]any) {
				build := entry.(map[string]any)
				if build["id"] == "witself-server" || build["id"] == serviceHostBuildID {
					flags := build["ldflags"].([]any)
					build["ldflags"] = flags[:len(flags)-1]
				}
			}
		}, errHostBuildStamps},
		{"host_archive", func(config map[string]any) {
			first := config["archives"].([]any)[0].(map[string]any)
			first["ids"] = append(first["ids"].([]any), serviceHostBuildID)
		}, errHostBuildArchiveLeak},
		{"missing_archive_ids", func(config map[string]any) {
			delete(config["archives"].([]any)[0].(map[string]any), "ids")
		}, errHostBuildArchiveIDs},
		{"host_docker_selector", func(config map[string]any) {
			first := config["dockers_v2"].([]any)[0].(map[string]any)
			first["ids"] = append(first["ids"].([]any), serviceHostBuildID)
		}, errHostBuildDockerLeak},
		{"new_top_level_key", func(config map[string]any) {
			config["includes"] = []string{"additional.yaml"}
		}, errHostBuildOverride},
	} {
		t.Run(row.name, func(t *testing.T) {
			config := readServiceHostRelease(t)
			row.edit(config)
			if checkServiceHostBuild(config) != row.want {
				t.Fatal("release control did not receive its specific refusal")
			}
		})
	}
}

func readServiceHostRelease(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("../../.goreleaser.yaml")
	if err != nil {
		t.Fatal("could not read release configuration")
	}
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	var config map[string]any
	if decoder.Decode(&config) != nil {
		t.Fatal("could not decode release configuration")
	}
	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) {
		t.Fatal("release configuration must contain one document")
	}
	return config
}

func checkServiceHostBuild(config map[string]any) error {
	top := []string{"version", "project_name", "before", "builds", "archives", "checksum", "release", "sboms", "signs", "dockers_v2", "docker_signs"}
	if len(config) != len(top) {
		return errHostBuildOverride
	}
	for _, key := range top {
		if _, ok := config[key]; !ok {
			return errHostBuildOverride
		}
	}
	builds, err := serviceHostBuilds(config["builds"])
	if err != nil {
		return err
	}
	if err := checkHostBuildSelectors(config["archives"], builds, false); err != nil {
		return err
	}
	if err := checkHostBuildSelectors(config["dockers_v2"], builds, true); err != nil {
		return err
	}
	sboms, ok := config["sboms"].([]any)
	if !ok || len(sboms) == 0 {
		return errHostBuildSBOM
	}
	for _, entry := range sboms {
		sbom, ok := entry.(map[string]any)
		if !ok || sbom["artifacts"] != "archive" {
			return errHostBuildSBOM
		}
	}
	return nil
}

func serviceHostBuilds(value any) (map[string]bool, error) {
	entries, ok := value.([]any)
	if !ok {
		return nil, errHostBuildIdentity
	}
	ids := make(map[string]bool)
	matching := make(map[string]map[string]any)
	for _, entry := range entries {
		build, ok := entry.(map[string]any)
		if !ok {
			return nil, errHostBuildIdentity
		}
		id, ok := build["id"].(string)
		if !ok || id == "" || ids[id] {
			return nil, errHostBuildIdentity
		}
		ids[id] = true
		for _, binary := range []string{"witself-server", serviceHostBuildID} {
			mainPath := "./cmd/" + binary
			matches := build["id"] == binary || build["binary"] == binary || build["main"] == mainPath
			if !matches {
				continue
			}
			if id != binary || build["binary"] != binary || build["main"] != mainPath {
				return nil, errHostBuildIdentity
			}
			matching[binary] = build
		}
	}
	if !ids[serviceHostBuildID] || !ids["witself-server"] || ids["none"] {
		return nil, errHostBuildIdentity
	}
	if err := checkHostBuildSettings(matching["witself-server"], matching[serviceHostBuildID]); err != nil {
		return nil, err
	}
	return ids, nil
}

func checkHostBuildSettings(server, host map[string]any) error {
	flags := []any{
		"-s -w",
		"-X github.com/witwave-ai/witself/internal/version.Version={{ .Version }}",
		"-X github.com/witwave-ai/witself/internal/version.Commit={{ .ShortCommit }}",
		"-X github.com/witwave-ai/witself/internal/version.Date={{ .Date }}",
	}
	if !reflect.DeepEqual(server["ldflags"], flags) || !reflect.DeepEqual(host["ldflags"], server["ldflags"]) {
		return errHostBuildStamps
	}
	if len(server) != 7 || len(host) != 7 ||
		!reflect.DeepEqual(server["env"], []any{"CGO_ENABLED=0"}) ||
		!reflect.DeepEqual(server["goos"], []any{"linux", "darwin"}) ||
		!reflect.DeepEqual(server["goarch"], []any{"amd64", "arm64"}) {
		return errHostBuildSettings
	}
	for _, key := range []string{"env", "goos", "goarch"} {
		if !reflect.DeepEqual(host[key], server[key]) {
			return errHostBuildSettings
		}
	}
	return nil
}

func checkHostBuildSelectors(value any, builds map[string]bool, docker bool) error {
	invalid, leak := errHostBuildArchiveIDs, errHostBuildArchiveLeak
	if docker {
		invalid, leak = errHostBuildDockerIDs, errHostBuildDockerLeak
	}
	entries, ok := value.([]any)
	if !ok || len(entries) == 0 {
		return invalid
	}
	var backup int
	for _, entry := range entries {
		selector, ok := entry.(map[string]any)
		if !ok {
			return invalid
		}
		ids, ok := selector["ids"].([]any)
		if !ok || len(ids) == 0 {
			return invalid
		}
		if slices.Contains(ids, serviceHostBuildID) {
			return leak
		}
		if docker && selector["id"] == "witself-postgres-backup" {
			if !slices.Equal(ids, []any{"none"}) {
				return errHostBuildBackupIDs
			}
			backup++
			continue
		}
		for _, id := range ids {
			name, ok := id.(string)
			if !ok || strings.TrimSpace(name) != name || !builds[name] {
				return invalid
			}
		}
	}
	if docker && backup != 1 {
		return errHostBuildBackupIDs
	}
	return nil
}
