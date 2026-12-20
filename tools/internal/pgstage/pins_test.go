package pgstage

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
	if err != nil || len(approvedStageNotices) != 72 || len(rows) != len(approvedStageNotices) {
		t.Fatal("notice count")
	}
	fingerprint := sha256.New()
	for i, n := range rows {
		_, _ = fmt.Fprintf(fingerprint, "%s %s\n", n.Path, n.SHA256)
		if n.Path != approvedStageNotices[i] || !validMapping(mappedNotice(licenseRoot+n.Path, n.Source)) || n.Size == 0 || !digestPattern.MatchString(n.SHA256) || n.Reason == "" {
			t.Fatalf("notice mismatch %d", i)
		}
	}
	if fmt.Sprintf("%x", fingerprint.Sum(nil)) != "9829e8e8fbf2be2cc8e74357ad817a664ffaa4e34763511409a8b89004ba2253" {
		t.Fatal("notice content fingerprint changed")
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
	var wantPlan, wantPackages strings.Builder
	fmt.Fprintf(&wantPlan, "1794256078\tpostgresql-16.16.tar.bz2\tpostgresql-16.16-linux-amd64.zip\t%s\n", p.Image)
	fmt.Fprintf(&wantPlan, "%s\t%s\t%d\t%s\n", p.Source.Name, p.Source.URL, p.Source.Size, p.Source.SHA256)
	for _, d := range p.Licenses {
		fmt.Fprintf(&wantPlan, "%s\t%s\t%d\t%s\n", d.Name, d.URL, d.Size, d.SHA256)
	}
	for _, d := range p.Packages {
		fmt.Fprintf(&wantPlan, "%s.deb\t%s\t%d\t%s\n", d.Name, d.URL, d.Size, d.SHA256)
		fmt.Fprintf(&wantPackages, "%s\t%s\t%s\n", d.Name, d.Architecture, d.Version)
	}
	var plan, pkg bytes.Buffer
	if WritePlan(productionPins, &plan) != nil || plan.String() != wantPlan.String() {
		t.Fatal("host plan mismatch")
	}
	if WritePackages(productionPins, &pkg) != nil || pkg.String() != wantPackages.String() {
		t.Fatal("package list mismatch")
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
	encode := func(v any) string {
		t.Helper()
		b, err := json.Marshal(v)
		mustArchiveFS(t, err)
		return string(b)
	}
	compact := encode(p)
	deb := p.Packages[0]
	for _, r := range []struct{ name, from, to string }{
		{"unknown", `"source":`, `"other":1,"source":`},
		{"source key", `"source":{`, `"source":{"other":1,`},
		{"license key", `"licenses":[{`, `"licenses":[{"other":1,`},
		{"source name", encode(p.Source.Name), `"wrong.tar.bz2"`},
		{"source size", `"size":` + encode(p.Source.Size), `"size":0`},
		{"version page", p.VersionPage, "https://example.org/"},
		{"two licenses", encode(p.Licenses), encode(p.Licenses[:2])},
		{"32 packages", encode(p.Packages), encode(p.Packages[:32])},
		{"copied license", encode(p.Licenses[1]), encode(p.Licenses[0])},
		{"license size", `"size":` + encode(p.Licenses[0].Size), `"size":1`},
		{"package suffix", deb.URL, strings.TrimSuffix(deb.URL, ".deb")},
		{"package name", encode(deb.Name), `"BadName"`},
		{"package version", encode(deb.Version), `"bad"`},
		{"image length", p.Image, p.Image[:len(p.Image)-1]},
		{"snapshot format", p.Snapshot, "20261319T000000Z"},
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
			count := 1
			if r.name == "snapshot format" {
				count = -1 // Keep every package URL consistent with the snapshot.
			}
			bad := strings.Replace(compact, r.from, r.to, count)
			if bad == compact {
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
