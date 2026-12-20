package pgstage

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const productionPins = "../../../scripts/build-postgres16-linux.json"

func TestBuildTables(t *testing.T) {
	p, err := readPins(productionPins)
	if err != nil || p.Source.Name != sourceName || p.Source.SHA256 != sourceSHA256 || p.Epoch != sourceEpoch || p.CurrentMinor != fixtureBuild().CurrentMinor {
		t.Fatal("source pins disagree")
	}
	b := fixtureBuild()
	b.SourceDateEpoch = p.Epoch
	b.SourceSHA256 = p.Source.SHA256
	b.SourceName = p.Source.Name
	b.CurrentMinor = p.CurrentMinor
	b.Builder, b.Glibc, b.SystemLibPQ = floor, floorGlibc, absent
	b.ImageDigest, b.PackageSnapshot = strings.TrimPrefix(p.Image, "ubuntu@"), p.Snapshot
	if err := b.validate(); err != nil {
		t.Fatal(err)
	}
	rows, err := notices()
	if err != nil || len(rows) != len(approvedStageNotices) {
		t.Fatal("notice count")
	}
	for i, n := range rows {
		if n.Path != approvedStageNotices[i] || !validMapping(mappedNotice(licenseRoot+n.Path, n.Source)) || n.Size == 0 || !digestPattern.MatchString(n.SHA256) || n.Reason == "" {
			t.Fatalf("notice mismatch %d", i)
		}
	}
	roles, err := installRoles()
	if err != nil {
		t.Fatal(err)
	}
	counts := map[string]int{}
	for _, role := range roles {
		counts[role]++
	}
	if !maps.Equal(counts, map[string]int{programRole: 6, libraryRole: 30, catalogRole: 9, dataRole: 44, excluded: 931}) || timezoneCount != 598 {
		t.Fatal("install census")
	}
	var plan, pkg bytes.Buffer
	if WritePlan(productionPins, &plan) != nil || WritePackages(productionPins, &pkg) != nil ||
		bytes.Count(plan.Bytes(), []byte("\n")) != 38 || bytes.Count(pkg.Bytes(), []byte("\n")) != 33 {
		t.Fatal("incomplete host plan")
	}
}

func TestBuildPinRefusals(t *testing.T) {
	raw, err := os.ReadFile(productionPins)
	if err != nil {
		t.Fatal(err)
	}
	var p buildPins
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	compact, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []struct{ name, from, to string }{
		{"unknown", `"source":`, `"other":1,"source":`},
		{"case", `"architecture":`, `"Architecture":`},
		{"missing", `"current_minor":16,`, ""},
		{"duplicate", `"current_minor":16`, `"current_minor":16,"current_minor":16`},
		{"nested duplicate", `"name":"binutils"`, `"name":"binutils","name":"binutils"`},
		{"http", "https://ftp.", "http://ftp."},
		{"host", "raw.githubusercontent.com", "example.org"},
		{"repeated package", `"binutils-common"`, `"binutils"`},
		{"repeated license", p.Licenses[1].Name, p.Licenses[0].Name},
		{"short digest", p.Packages[0].SHA256, "abcd"},
		{"uppercase digest", p.Packages[0].SHA256, strings.ToUpper(p.Packages[0].SHA256)},
		{"snapshot", "/" + p.Snapshot + "/", "/20261218T000000Z/"},
		{"snapshot traversal", "/pool/main/", "/pool/%2e%2e/"},
		{"image", p.Image, "ubuntu:22.04"},
		{"new minor", `"current_minor":16`, `"current_minor":17`},
		{"date", p.CheckedOn, "2026-02-30"},
		{"wrong epoch", `"source_date_epoch":1794256078`, `"source_date_epoch":1`},
		{"zero size", `"size":3192`, `"size":0`},
		{"architecture", `"architecture":"amd64"`, `"architecture":"arm64"`},
		{"source digest", sourceSHA256, strings.Repeat("0", 64)},
		{"license digest", p.Licenses[0].SHA256, strings.Repeat("0", 64)},
	} {
		t.Run(r.name, func(t *testing.T) {
			bad := strings.Replace(string(compact), r.from, r.to, 1)
			if bad == string(compact) {
				t.Fatal("mutation missed")
			}
			file := filepath.Join(t.TempDir(), "pins")
			mustArchiveFS(t, os.WriteFile(file, []byte(bad), 0600))
			if _, err := readPins(file); err == nil {
				t.Fatal("accepted invalid pins")
			}
		})
	}
}

func TestOutsideNoticePairs(t *testing.T) {
	names := slices.Sorted(maps.Keys(outsideNotices))
	if len(names) != 3 {
		t.Fatal("outside notice count")
	}
	for i, name := range names {
		good := outsideNotices[name]
		m, err := deriveStageMember(stageMember{Path: name, Source: "members/" + name, Mode: "0644"})
		if err != nil || m.Source != good || !validMapping(m) {
			t.Fatal("outside source lost")
		}
		for _, wrong := range []string{outsideNotices[names[(i+1)%len(names)]], "source/" + strings.TrimPrefix(name, licenseRoot), "notice/unknown"} {
			m.Source = wrong
			if validMapping(m) {
				t.Fatal("wrong outside notice source accepted")
			}
		}
	}
}
