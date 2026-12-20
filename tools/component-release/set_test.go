package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/tools/internal/privatezip"
)

func TestSet(t *testing.T) {
	f := newSetFixture(t)
	t.Run("streams", f.streams)
	t.Run("complete", f.complete)
	if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
		t.Run("postgres_packer", f.postgresPacker)
	}
	t.Run("arguments", f.arguments)
	t.Run("tool", f.toolBuild)
	t.Run("authority", f.authority)
	t.Run("inputs", f.inputs)
	t.Run("archives", f.archives)
	t.Run("postgres", f.postgresRefused)
	t.Run("checksums", f.checksums)
	t.Run("changes", f.changes)
	t.Run("output", f.output)
	t.Run("programs", f.programsRefused)
}

func setSuccess(t *testing.T, args []string, out string) []byte {
	t.Helper()
	var stderr bytes.Buffer
	if run(args, &stderr) != 0 || stderr.Len() != 0 {
		t.Fatal("set did not succeed silently")
	}
	files, err := os.ReadDir(filepath.Dir(out))
	if err != nil || len(files) != 2 {
		t.Fatal("unexpected output files")
	}
	return readFixture(t, out)
}

func migrationTarget(t *testing.T) uint64 {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join("..", "..", "internal", "store", "migrations", "*.sql"))
	commandFileCheck(t, err)
	var highest uint64
	for _, path := range paths {
		prefix, _, _ := strings.Cut(filepath.Base(path), "_")
		number, err := strconv.ParseUint(prefix, 10, 64)
		commandFileCheck(t, err)
		highest = max(highest, number)
	}
	if highest == 0 {
		t.Fatal("missing migration fixtures")
	}
	return highest
}

func (f setFixture) expected(t *testing.T, files setFiles) (trust.ComponentSet, setInfo) {
	t.Helper()
	target := migrationTarget(t)
	sums := readFixture(t, files["--checksums"])
	commit := f.git(t, "", "rev-parse", "HEAD")
	info := setInfo{
		ReleaseTag: "v1.2.3", Commit: commit, GoVersion: runtime.Version(), SchemaTarget: target,
		ChecksumsSize: len(sums), ChecksumsSHA256: fixtureSum(sums),
		DelegationSHA256: fixtureSum(readFixture(t, files["--delegation"])),
	}
	platform := trust.Platform{OS: "linux", Arch: "amd64", MinOS: "linux", GlibcFloor: "2.35"}
	for _, c := range setCases {
		raw := readFixture(t, files[c.flag])
		archive := trust.Archive{Name: c.name, Format: c.format, Size: uint64(len(raw)), SHA256: fixtureSum(raw)}
		component := trust.Component{
			Role: c.role, Version: "1.2.3", Archive: archive, DependsOn: []string{}, RequiredExtensions: []trust.Extension{},
			Schema:    trust.Schema{Target: target, AcceptedMin: target, AcceptedMax: target},
			Ownership: trust.Ownership{PackageOwnedPaths: []string{}, PrivatePayloadPaths: []string{}},
		}
		members := []privatezip.Member{{Name: c.member, Data: f.programs[c.role]}}
		if c.role == "postgresql" {
			component.Version = "16.16"
			component.PostgreSQL = &trust.PostgreSQL{
				Major: 16, Version: "16.16", Distribution: "postgresql-source", DataLayoutVersion: 1,
				Build: fixtureSum(raw)[:12], RuntimeLibraries: []string{
					"postgresql/lib/libpq.so.5", "postgresql/lib/libpq.so.5.16", "postgresql/lib/libpqwalreceiver.so",
				},
			}
			members = slices.Clone(f.postgres)
			slices.SortFunc(members, func(a, b privatezip.Member) int { return strings.Compare(a.Name, b.Name) })
			if len(members) != 69 {
				t.Fatal("unexpected PostgreSQL member count")
			}
		}
		row := archiveInfo{Role: c.role, Name: c.name, Size: uint64(len(raw)), SHA256: fixtureSum(raw), Files: len(members)}
		for _, m := range members {
			mode := "0755"
			if strings.HasPrefix(m.Name, "postgresql/share/") {
				mode = "0644"
			}
			component.Inventory = append(component.Inventory, trust.InventoryEntry{
				Path: m.Name, Mode: mode, Executable: mode == "0755", Size: uint64(len(m.Data)), SHA256: fixtureSum(m.Data),
			})
			row.UnpackedBytes += uint64(len(m.Data))
			if c.role == "app" {
				component.Ownership.PackageOwnedPaths = []string{"witself"}
			} else {
				component.Ownership.PrivatePayloadPaths = append(component.Ownership.PrivatePayloadPaths, m.Name)
			}
		}
		platform.Components = append(platform.Components, component)
		info.Archives = append(info.Archives, row)
		info.UnpackedBytes += row.UnpackedBytes
	}
	return trust.ComponentSet{
		FormatVersion: 1, Critical: []string{}, Kind: "component_set", Channel: "stable",
		RootSequence: 1, DelegationSequence: 17, ReleaseSequence: 1_000_002_000_003, ReleaseTag: "v1.2.3",
		IssuedAt: setStart, ExpiresAt: setEnd, License: "LICENSE", SBOM: "release.spdx.json",
		Source:     trust.Source{Repository: "https://github.com/witwave-ai/witself", Commit: commit},
		Provenance: trust.Provenance{ChecksumsSHA256: fixtureSum(sums), SigstoreBundle: "component-set-checksums.txt.sigstore.json"},
		Rollback:   trust.Rollback{AllowedTargets: []uint64{}}, Platforms: []trust.Platform{platform},
	}, info
}

func (f setFixture) checkOutput(t *testing.T, files setFiles, raw []byte) {
	t.Helper()
	want, info := f.expected(t, files)
	encoded, err := json.Marshal(want)
	if err != nil || !bytes.Equal(raw, encoded) {
		t.Fatal("set fields or encoding differ from the input files")
	}
	info.Size, info.SHA256 = len(raw), fixtureSum(raw)
	info.RemainingBytes = 262144 - len(raw)
	info.TwoGenerationRemainingBytes = 2147483648 - 2*info.UnpackedBytes
	record, err := json.MarshalIndent(info, "", "  ")
	if err != nil || !bytes.Equal(readFixture(t, files["--out"]+".info.json"), append(record, '\n')) {
		t.Fatal("set record differs from independent measurements")
	}
}

func (f setFixture) complete(t *testing.T) {
	files := f.files.fresh(t)
	raw := setSuccess(t, files.args(), files["--out"])
	f.checkOutput(t, files, raw)
	if _, err := trust.ParseComponentSet(raw); err != nil {
		t.Fatal("parser rejected set")
	}

	root, err := rsa.GenerateKey(rand.Reader, 3072)
	commandFileCheck(t, err)
	pub, err := trust.PublicKeyFromRSA(&root.PublicKey)
	commandFileCheck(t, err)
	verifier := trust.NewVerifier(trust.Options{
		Roots: []trust.PublicKey{pub}, ExpectedTag: "v1.2.3", OS: "linux", Arch: "amd64",
		Clock: trust.Clock{Now: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Trusted: true},
	})
	delegation := readFixture(t, files["--delegation"])
	envelope, err := trust.SignDocument(delegation, "delegation", root)
	if err != nil || !verifier.VerifyDelegation(delegation, envelope).Accepted {
		t.Fatal("test delegation failed")
	}
	envelope, err = trust.SignDocument(raw, "component_set", f.key)
	if err != nil || !verifier.VerifyComponentSet(raw, envelope).Accepted {
		t.Fatal("test acquisition failed")
	}

	other := files.fresh(t)
	for flag, path := range f.files {
		if filepath.IsAbs(path) {
			other.put(t, flag, filepath.Base(path), readFixture(t, path))
		}
	}
	args := other.args()
	reversed := []string{"set"}
	for i := len(args) - 2; i > 0; i -= 2 {
		reversed = append(reversed, args[i:i+2]...)
	}
	if !bytes.Equal(raw, setSuccess(t, reversed, other["--out"])) {
		t.Fatal("directory or argument order affected the set")
	}
}

func (f setFixture) postgresPacker(t *testing.T) {
	stage, out := commandFixture(t)
	var stderr bytes.Buffer
	if run([]string{"postgresql", "--stage", stage, "--out", out}, &stderr) != 0 || stderr.Len() != 0 {
		t.Fatal("PostgreSQL packing failed")
	}
	files := f.files.fresh(t)
	files["--postgresql"] = out
	files.rehash(t)
	f.checkOutput(t, files, setSuccess(t, files.args(), files["--out"]))
}
