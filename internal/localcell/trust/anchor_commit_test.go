package trust

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type installedCommitmentTestVector struct {
	Name       string          `json:"name"`
	Record     json.RawMessage `json:"record"`
	Preimage   string          `json:"preimage_hex"`
	Commitment string          `json:"commitment"`
}

type installedCommitmentTestFile struct {
	Format  int                             `json:"format"`
	Domain  string                          `json:"domain"`
	Vectors []installedCommitmentTestVector `json:"vectors"`
}

func installedCommitmentTestDecode(raw []byte, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("data after the document")
	}
	return nil
}

func installedCommitmentTestLoad(t *testing.T) installedCommitmentTestFile {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "anchor-commit", "vectors.json"))
	if err != nil {
		t.Fatalf("vectors.json is unavailable: %v", err)
	}
	var file installedCommitmentTestFile
	if err := installedCommitmentTestDecode(raw, &file); err != nil {
		t.Fatalf("vectors.json does not decode: %v", err)
	}
	return file
}

// The expected values were computed outside Go before the function existed.
// Never replace one with a value that this package computed.
func TestInstalledCommitmentVectors(t *testing.T) {
	literals := map[string]string{
		"typical-linux-amd64": "429341f30299e70c0825f28113567ee0ddf1fa3993409012b572615acffce5fe",
		"all-empty-and-zero":  "1d79846711a71b078173e8cd66708a1df0ef2525aeb8aac9a6a83ce76b4f9dd4",
		"largest-numbers":     "56f62e231e469d6a08d4fba3d95a72e4054a2b12e2d9d9b300d261c575224a95",
	}

	file := installedCommitmentTestLoad(t)
	if file.Format != 1 {
		t.Fatalf("vectors.json has format %d, want 1", file.Format)
	}
	if file.Domain != installedCommitmentDomain {
		t.Fatalf("vectors.json has domain %q, the constant is %q", file.Domain, installedCommitmentDomain)
	}
	if len(file.Vectors) != 16 {
		t.Fatalf("vectors.json has %d vectors, want 16", len(file.Vectors))
	}
	commitments := make(map[string]string)
	for _, vector := range file.Vectors {
		if _, found := commitments[vector.Name]; found {
			t.Fatalf("vector %s: the name is not distinct", vector.Name)
		}
		commitments[vector.Name] = vector.Commitment
	}
	for name, want := range literals {
		if commitments[name] != want {
			t.Fatalf("vector %s: the file's commitment differs from this test's literal", name)
		}
	}

	for _, vector := range file.Vectors {
		t.Run(vector.Name, func(t *testing.T) {
			var record InstalledRecord
			if err := installedCommitmentTestDecode(vector.Record, &record); err != nil {
				t.Fatalf("vector %s: the record does not decode: %v", vector.Name, err)
			}
			if hex.EncodeToString(installedCommitmentPreimage(record)) != vector.Preimage {
				t.Fatalf("vector %s: the pre-image differs from preimage_hex", vector.Name)
			}
			got := installedCommitment(record)
			if len(got) != 64 || strings.ContainsFunc(got, func(c rune) bool {
				return (c < '0' || c > '9') && (c < 'a' || c > 'f')
			}) {
				t.Fatalf("vector %s: the commitment is not 64 lowercase hexadecimal characters", vector.Name)
			}
			if got != vector.Commitment {
				t.Fatalf("vector %s: the commitment differs from the file", vector.Name)
			}
			if want, found := literals[vector.Name]; found && got != want {
				t.Fatalf("vector %s: the commitment differs from this test's literal", vector.Name)
			}
		})
	}
}

func TestInstalledCommitmentRecordShape(t *testing.T) {
	want := [10]struct {
		member string
		kind   reflect.Kind
		json   string
	}{
		{"EnvelopeDigest", reflect.String, "envelope_digest"},
		{"KeyID", reflect.String, "key_id"},
		{"RootSequence", reflect.Uint64, "root_sequence"},
		{"DelegationSequence", reflect.Uint64, "delegation_sequence"},
		{"ReleaseSequence", reflect.Uint64, "release_sequence"},
		{"ReleaseTag", reflect.String, "release_tag"},
		{"OS", reflect.String, "os"},
		{"Arch", reflect.String, "arch"},
		{"IssuedAt", reflect.String, "issued_at"},
		{"ExpiresAt", reflect.String, "expires_at"},
	}

	record := reflect.TypeFor[InstalledRecord]()
	for i := range record.NumField() {
		field := record.Field(i)
		if i >= len(want) {
			t.Fatalf("InstalledRecord has the unexpected member %s: a change of the record needs a new domain version and new vectors", field.Name)
		}
		if field.Name != want[i].member || field.Type.Kind() != want[i].kind || field.Tag.Get("json") != want[i].json {
			t.Fatalf("InstalledRecord member %d is %s (%s, %q), want %s (%s, %q): a change of the record needs a new domain version and new vectors",
				i+1, field.Name, field.Type.Kind(), field.Tag.Get("json"), want[i].member, want[i].kind, want[i].json)
		}
	}
	if count := record.NumField(); count < len(want) {
		t.Fatalf("InstalledRecord has no member %s: a change of the record needs a new domain version and new vectors", want[count].member)
	}
}

func TestInstalledCommitmentSensitivity(t *testing.T) {
	var base InstalledRecord
	found := false
	for _, vector := range installedCommitmentTestLoad(t).Vectors {
		if vector.Name != "typical-linux-amd64" {
			continue
		}
		found = true
		if err := installedCommitmentTestDecode(vector.Record, &base); err != nil {
			t.Fatalf("vector typical-linux-amd64: the record does not decode: %v", err)
		}
	}
	if !found {
		t.Fatal("vector typical-linux-amd64: missing from vectors.json")
	}

	preimage := installedCommitmentPreimage(base)
	prefix := append([]byte{0, 0, 0, 0, 0, 0, 0, 0x2d}, "witself.localcell.staging_anchor.installed.v1"...)
	if !bytes.HasPrefix(preimage, prefix) {
		t.Fatal("vector typical-linux-amd64: the pre-image does not begin with the domain's length and its 45 bytes")
	}
	size := 8 + 45 + 7*8 + 3*8 + len(base.EnvelopeDigest) + len(base.KeyID) + len(base.ReleaseTag) +
		len(base.OS) + len(base.Arch) + len(base.IssuedAt) + len(base.ExpiresAt)
	if len(preimage) != size {
		t.Fatalf("vector typical-linux-amd64: the pre-image has %d bytes, want %d", len(preimage), size)
	}

	commitment := installedCommitment(base)
	for _, member := range []string{
		"EnvelopeDigest", "KeyID", "RootSequence", "DelegationSequence", "ReleaseSequence",
		"ReleaseTag", "OS", "Arch", "IssuedAt", "ExpiresAt",
	} {
		t.Run(member, func(t *testing.T) {
			changed := base
			field := reflect.ValueOf(&changed).Elem().FieldByName(member)
			switch field.Kind() {
			case reflect.String:
				field.SetString(field.String() + "x")
			case reflect.Uint64:
				field.SetUint(field.Uint() + 1)
			default:
				t.Fatalf("member %s: neither a string nor a 64-bit number", member)
			}
			if installedCommitment(changed) == commitment {
				t.Fatalf("member %s: changing it alone does not change the commitment", member)
			}
		})
	}
}

// TestInstalledCommitmentExclusivity refuses any non-test source file that
// names the installed-record commitment's internals outside the small closed
// set of production files that may call them. SWAP1's stageHandoff, which
// records the value, was the first caller; admitInstalledRows, which
// compares it, is the second.
func TestInstalledCommitmentExclusivity(t *testing.T) {
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal("package sources are unavailable")
	}
	allowed := map[string]bool{
		"anchor_commit.go":  true,
		"handoff.go":        true,
		"handoff_bridge.go": true, // HandoffAnchorAdmitted checks the loaded value
		"installation.go":   true, // admitInstalledRows compares every row with it
	}
	preimageAllowed := map[string]bool{"anchor_commit.go": true}
	scanned := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatalf("source parse failed in %s", name)
		}
		if name == "anchor_commit.go" {
			scanned = true
		}
		ast.Inspect(file, func(node ast.Node) bool {
			id, ok := node.(*ast.Ident)
			if !ok {
				return true
			}
			switch id.Name {
			case "installedCommitment":
				if !allowed[name] {
					t.Errorf("%s names %s: only anchor_commit.go, handoff.go and installation.go may", name, id.Name)
				}
			case "installedCommitmentPreimage", "installedCommitmentDomain":
				if !preimageAllowed[name] {
					t.Errorf("%s names %s: only anchor_commit.go may", name, id.Name)
				}
			}
			return true
		})
	}
	if !scanned {
		t.Fatal("anchor_commit.go was not among the package sources")
	}
}
