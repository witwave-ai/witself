package trust

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const embeddedRootLabel = "PUBLIC KEY"

// productionRootKeyID is the SHA-256 of the production root's public key, as the
// owner recorded it when the key was made. The owner compares it by eye.
const productionRootKeyID = "1d208e3ccc1c25118e645abfc59b622b87e85b095171f70e5a04f85f70ca6a22"

func embeddedRootPEM(label string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: label, Bytes: der})
}

// embeddedRootFixture returns a committed public fixture file and its SPKI.
func embeddedRootFixture(t *testing.T, name string) (raw, der []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "keys", "TEST-ONLY-"+name+".public.pem"))
	if err != nil {
		t.Fatal("public fixture missing")
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "TEST-ONLY PUBLIC KEY" || len(rest) != 0 {
		t.Fatal("public fixture malformed")
	}
	return raw, block.Bytes
}

// embeddedRootSynthetic encodes public numbers of the given size. No private key
// is generated or read, and the result is used only in memory.
func embeddedRootSynthetic(t *testing.T, bits, exponent int) []byte {
	t.Helper()
	n := new(big.Int).Lsh(big.NewInt(1), uint(bits-1))
	der, err := x509.MarshalPKIXPublicKey(&rsa.PublicKey{N: n.Add(n, big.NewInt(1)), E: exponent})
	if err != nil {
		t.Fatal("synthetic public key could not be encoded")
	}
	return der
}

func embeddedRootRefused(t *testing.T, purpose rootPurpose, raw []byte) {
	t.Helper()
	roots, err := parseEmbeddedRoot(purpose, raw)
	if err != ReasonInvalidKey {
		t.Fatalf("purpose %d: refusal expected, got error %t", purpose, err != nil)
	}
	if roots != nil {
		t.Fatalf("purpose %d: refusal returned %d roots", purpose, len(roots))
	}
}

func embeddedRootAccepted(t *testing.T, purpose rootPurpose, raw, der []byte) []PublicKey {
	t.Helper()
	parsed, err := x509.ParsePKIXPublicKey(der)
	key, ok := parsed.(*rsa.PublicKey)
	if err != nil || !ok {
		t.Fatal("expected key could not be read")
	}
	want, err := PublicKeyFromRSA(key)
	if err != nil {
		t.Fatal("expected key is outside the profile")
	}
	roots, err := parseEmbeddedRoot(purpose, raw)
	if err != nil || len(roots) != 1 || roots[0] != want {
		t.Fatalf("purpose %d: valid key refused or changed: error %t, %d roots", purpose, err != nil, len(roots))
	}
	return roots
}

// This pins the one production root. Another key needs a deliberate change here.
func TestEmbeddedProductionRoot(t *testing.T) {
	const input, source, symbol = "production_root.txt", "production_root.go", "embeddedProductionRoot"
	info, err := os.Lstat(input)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("the production root input is not a regular file")
	}
	raw, err := os.ReadFile(input)
	if err != nil || string(raw) != embeddedProductionRoot {
		t.Fatal("the embedded production root is not the checked-in file")
	}
	// The digest is taken from the decoded key here, not from the parser.
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != embeddedRootLabel || len(rest) != 0 {
		t.Fatal("the production root input is not exactly one public key block")
	}
	if digest := sha256.Sum256(block.Bytes); hex.EncodeToString(digest[:]) != productionRootKeyID {
		t.Fatal("the production root is not the key that the owner recorded")
	}
	roots := embeddedRootAccepted(t, rootPurposeProduction, raw, block.Bytes)
	if roots[0].KeyID != productionRootKeyID {
		t.Fatal("the parser gives the production root another key ID")
	}
	if got, err := CheckedProductionRoots(); err != nil || !slices.Equal(got, roots) {
		t.Fatal("the checked provider does not return exactly the production root")
	}
	if !slices.Equal(ProductionRoots(), roots) {
		t.Fatal("the command line provider does not return exactly the production root")
	}

	// The bytes above do not show which file supplied them. Pin the exact
	// directive, the symbol it fills and that symbol's only reader.
	names, err := filepath.Glob("*.go")
	if err != nil || len(names) == 0 {
		t.Fatal("package sources unavailable")
	}
	directives, bound, uses := 0, 0, 0
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatal("package source could not be parsed")
		}
		for _, group := range file.Comments {
			for _, comment := range group.List {
				if strings.HasPrefix(comment.Text, "//go:embed") {
					directives++
					if name != source || comment.Text != "//go:embed "+input {
						t.Fatal("the embed directive does not name exactly the one input")
					}
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && ident.Name == symbol {
				uses++
			}
			return true
		})
		for _, decl := range file.Decls {
			d, ok := decl.(*ast.GenDecl)
			if !ok || d.Tok != token.VAR || d.Doc == nil || len(d.Specs) != 1 ||
				!slices.ContainsFunc(d.Doc.List, func(c *ast.Comment) bool { return c.Text == "//go:embed "+input }) {
				continue
			}
			spec, ok := d.Specs[0].(*ast.ValueSpec)
			if !ok || len(spec.Names) != 1 || spec.Names[0].Name != symbol || len(spec.Values) != 0 {
				t.Fatal("the embed directive fills another symbol")
			}
			if kind, ok := spec.Type.(*ast.Ident); !ok || kind.Name != "string" {
				t.Fatal("the embedded input is not held as a string")
			}
			bound++
		}
	}
	if directives != 1 || bound != 1 || uses != 2 {
		t.Fatalf("expected one directive, one binding and one reader; got %d, %d and %d", directives, bound, uses-1)
	}
}

func TestEmbeddedRootParser(t *testing.T) {
	purposes := []rootPurpose{rootPurposeProduction, rootPurposeRehearsal}
	der := embeddedRootSynthetic(t, 3072, 65537)
	valid := embeddedRootPEM(embeddedRootLabel, der)
	fixture, fixtureDER := embeddedRootFixture(t, "root-a")
	key, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		t.Fatal("synthetic public key could not be read")
	}
	other, err := x509.MarshalPKIXPublicKey(ed25519.PublicKey(make([]byte, ed25519.PublicKeySize)))
	if err != nil {
		t.Fatal("other key type could not be encoded")
	}
	oversized := embeddedRootPEM(embeddedRootLabel, make([]byte, 6100))
	if len(oversized) <= maxEmbeddedRootBytes {
		t.Fatal("oversized input is within the limit")
	}
	with := func(prefix, suffix string) []byte { return slices.Concat([]byte(prefix), valid, []byte(suffix)) }

	t.Run("zero", func(t *testing.T) {
		for _, purpose := range purposes {
			for _, raw := range [][]byte{nil, {}} {
				if roots, err := parseEmbeddedRoot(purpose, raw); roots != nil || err != nil {
					t.Fatalf("purpose %d: zero bytes did not give nil roots and no error", purpose)
				}
			}
		}
	})
	t.Run("valid", func(t *testing.T) {
		for _, purpose := range purposes {
			roots := embeddedRootAccepted(t, purpose, valid, der)
			if v := NewVerifier(Options{Roots: roots}); v.rootError != "" {
				t.Fatal("the verifier refused a parsed root")
			}
		}
	})
	for _, row := range []struct {
		name string
		raw  []byte
	}{
		{"whitespace/space", []byte(" ")},
		{"whitespace/newline", []byte("\n")},
		{"whitespace/crlf", []byte("\r\n")},
		{"whitespace/mixed", []byte(" \t\r\n\v\f")},
		{"malformed/nul", []byte{0}},
		{"malformed/byte_order_mark", []byte("\ufeff")},
		{"malformed/text", []byte("no production root\n")},
		{"malformed/truncated", valid[:len(valid)/2]},
		{"malformed/base64", bytes.Replace(valid, []byte("\nM"), []byte("\n*"), 1)},
		{"malformed/no_final_newline", valid[:len(valid)-1]},
		{"malformed/crlf_lines", bytes.ReplaceAll(valid, []byte("\n"), []byte("\r\n"))},
		{"malformed/rewrapped", bytes.Replace(valid, []byte("\nM"), []byte("\nM\n"), 1)},
		{"headers", pem.EncodeToMemory(&pem.Block{Type: embeddedRootLabel, Headers: map[string]string{"Purpose": "production"}, Bytes: der})},
		{"prefix/note", with("note\n", "")},
		{"prefix/newline", with("\n", "")},
		{"prefix/byte_order_mark", with("\ufeff", "")},
		{"suffix/note", with("", "note\n")},
		{"suffix/newline", with("", "\n")},
		{"suffix/nul", with("", "\x00")},
		{"extra_block/same", with("", string(valid))},
		{"extra_block/other", with("", string(embeddedRootPEM(embeddedRootLabel, fixtureDER)))},
		{"oversized", oversized},
		{"type/fixture_file", fixture},
		{"type/fixture_label", embeddedRootPEM("TEST-ONLY PUBLIC KEY", der)},
		{"type/pkcs1_label", embeddedRootPEM("RSA PUBLIC KEY", der)},
		{"type/certificate", embeddedRootPEM("CERTIFICATE", der)},
		{"encoding/empty", embeddedRootPEM(embeddedRootLabel, nil)},
		{"encoding/not_der", embeddedRootPEM(embeddedRootLabel, []byte("not DER"))},
		{"encoding/trailing_byte", embeddedRootPEM(embeddedRootLabel, append(slices.Clone(der), 0))},
		{"encoding/pkcs1", embeddedRootPEM(embeddedRootLabel, x509.MarshalPKCS1PublicKey(key.(*rsa.PublicKey)))},
		{"encoding/other_key_type", embeddedRootPEM(embeddedRootLabel, other)},
		{"encoding/rsa_2048", embeddedRootPEM(embeddedRootLabel, embeddedRootSynthetic(t, 2048, 65537))},
		{"encoding/rsa_4096", embeddedRootPEM(embeddedRootLabel, embeddedRootSynthetic(t, 4096, 65537))},
		{"encoding/exponent", embeddedRootPEM(embeddedRootLabel, embeddedRootSynthetic(t, 3072, 3))},
	} {
		t.Run(row.name, func(t *testing.T) {
			if bytes.Equal(row.raw, valid) {
				t.Fatal("the damaged input is still the valid one")
			}
			for _, purpose := range purposes {
				embeddedRootRefused(t, purpose, row.raw)
			}
		})
	}
	t.Run("purpose", func(t *testing.T) {
		for _, purpose := range []rootPurpose{0, rootPurposeRehearsal + 1, 255} {
			for _, raw := range [][]byte{nil, valid, embeddedRootPEM(embeddedRootLabel, fixtureDER), []byte("text")} {
				embeddedRootRefused(t, purpose, raw)
			}
		}
	})
	t.Run("independent", func(t *testing.T) {
		raw := slices.Clone(valid)
		first := embeddedRootAccepted(t, rootPurposeProduction, raw, der)
		second := embeddedRootAccepted(t, rootPurposeProduction, raw, der)
		clear(raw)
		first[0] = PublicKey{}
		if second[0] == (PublicKey{}) {
			t.Fatal("two results share one array")
		}
		embeddedRootAccepted(t, rootPurposeProduction, valid, der)
	})
}

func TestEmbeddedRootPurposes(t *testing.T) {
	names := []string{"release-1", "release-2", "revoked-1", "root-a", "root-b"}
	files, err := filepath.Glob(filepath.Join("testdata", "keys", "*.pem"))
	if err != nil || len(files) != 2*len(names) {
		t.Fatal("the committed fixtures are not exactly five key pairs")
	}
	ids := rehearsalKeyIDs()
	if len(ids) != len(names) {
		t.Fatal("the refused list does not hold exactly five digests")
	}
	seen := map[[sha256.Size]byte]bool{}
	for _, name := range names {
		t.Run(name, func(t *testing.T) {
			committed, der := embeddedRootFixture(t, name)
			digest := sha256.Sum256(der)
			if seen[digest] || !slices.Contains(ids[:], digest) {
				t.Fatal("the refused list does not match the committed fixtures")
			}
			seen[digest] = true
			// The label alone must not decide: the same key is refused for
			// production under the production label too.
			relabelled := embeddedRootPEM(embeddedRootLabel, der)
			embeddedRootAccepted(t, rootPurposeRehearsal, relabelled, der)
			embeddedRootRefused(t, rootPurposeProduction, relabelled)
			embeddedRootRefused(t, rootPurposeProduction, committed)
		})
	}
	if len(seen) != len(ids) {
		t.Fatal("the refused list names a key that is not a committed fixture")
	}

	// Only refused contents stand in for the embedded input here, so neither
	// provider ever returns a root.
	t.Run("providers", func(t *testing.T) {
		original := embeddedProductionRoot
		t.Cleanup(func() { embeddedProductionRoot = original })
		refused := []string{" ", "\n", "text"}
		for _, name := range names {
			committed, der := embeddedRootFixture(t, name)
			refused = append(refused, string(committed), string(embeddedRootPEM(embeddedRootLabel, der)))
		}
		for i, contents := range refused {
			embeddedProductionRoot = contents
			if roots, err := CheckedProductionRoots(); roots != nil || err != ReasonInvalidKey {
				t.Fatalf("contents %d: the checked provider did not refuse", i)
			}
			if ProductionRoots() != nil {
				t.Fatalf("contents %d: the command line provider returned roots", i)
			}
		}
	})
}
