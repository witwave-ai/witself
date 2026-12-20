package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func TestAuthorityBuilders(t *testing.T) {
	t.Run("rotation_fixture", func(t *testing.T) {
		dir := t.TempDir()
		want := fixtureBytes(t, "positive-rotation")
		for _, label := range []string{testPublicLabel, publicLabel} {
			a := relabelPublic(t, "root-a", label)
			b := relabelPublic(t, "root-b", label)
			out := filepath.Join(dir, label+".json")
			args := append(rotationArgs(out, b, a, b), "--critical", "kind", "--critical", "new_root")
			if label == publicLabel {
				// The committed fixtures may not appear in a production-labelled document.
				refuseFile(t, args, out, "fixture_key_forbidden")
				continue
			}
			mustRunQuiet(t, args)
			raw := assertNewFile(t, out, want)
			if _, err := trust.ParseRootRotation(raw); err != nil {
				t.Fatal("exact rotation bytes did not pass the strict parser")
			}
		}
	})

	t.Run("delegation_fixture", func(t *testing.T) {
		roots := []string{publicFixture("root-a"), publicFixture("root-b")}
		releases := []string{publicFixture("release-1"), publicFixture("release-2"), publicFixture("revoked-1")}
		out := filepath.Join(t.TempDir(), "delegation.json")
		args := append(delegationArgs(out, roots, releases), "--critical", "kind", "--critical", "keys")
		mustRunQuiet(t, args)
		raw := assertNewFile(t, out, fixtureBytes(t, "positive-delegation"))
		if _, err := trust.ParseDelegation(raw); err != nil {
			t.Fatal("exact delegation bytes did not pass the strict parser")
		}

		// Reverse the critical order and revoke both a listed key and an absent key.
		releases = []string{publicFixture("release-2"), publicFixture("release-1")}
		out = filepath.Join(t.TempDir(), "revocations.json")
		absent := fixturePublicKey(t, "revoked-1")
		listed := fixturePublicKey(t, "release-2")
		args = append(delegationArgs(out, roots, releases), "--critical", "keys", "--critical", "kind",
			"--revoked-key-id", absent.KeyID, "--revoked-key-id", listed.KeyID)
		mustRunQuiet(t, args)
		d, err := trust.ParseDelegation(readTestFile(t, out))
		if err != nil || !slices.Equal(d.Critical, []string{"keys", "kind"}) ||
			!slices.Equal(d.RevokedKeyIDs, []string{absent.KeyID, listed.KeyID}) ||
			!slices.Equal(d.Keys, []trust.PublicKey{listed, fixturePublicKey(t, "release-1")}) {
			t.Fatal("delegation did not preserve the supplied critical, public key and revocation order")
		}
	})

	t.Run("empty_arrays", func(t *testing.T) {
		a, b := publicFixture("root-a"), publicFixture("root-b")
		out := filepath.Join(t.TempDir(), "rotation.json")
		mustRunQuiet(t, rotationArgs(out, b, a))
		rotation := fixtureBytes(t, "positive-rotation")
		rotation = replaceFixtureText(t, rotation, "\"critical\": [\n    \"kind\",\n    \"new_root\"\n  ]", "\"critical\": []")
		raw := assertNewFile(t, out, rotation)
		if d, err := trust.ParseRootRotation(raw); err != nil || d.Critical == nil || len(d.Critical) != 0 {
			t.Fatal("strict rotation parser did not see an empty critical array")
		}

		out = filepath.Join(t.TempDir(), "delegation.json")
		releases := []string{publicFixture("release-1"), publicFixture("release-2"), publicFixture("revoked-1")}
		mustRunQuiet(t, delegationArgs(out, []string{a}, releases))
		delegation := fixtureBytes(t, "positive-delegation")
		delegation = replaceFixtureText(t, delegation, "\"critical\": [\n    \"kind\",\n    \"keys\"\n  ]", "\"critical\": []")
		raw = assertNewFile(t, out, delegation)
		d, err := trust.ParseDelegation(raw)
		if err != nil || d.Critical == nil || len(d.Critical) != 0 ||
			d.RevokedKeyIDs == nil || len(d.RevokedKeyIDs) != 0 {
			t.Fatal("strict delegation parser did not see empty critical and revocation arrays")
		}
	})

	t.Run("invalid_sequence", func(t *testing.T) {
		a, b, r := publicFixture("root-a"), publicFixture("root-b"), publicFixture("release-1")
		out := filepath.Join(t.TempDir(), "authority.json")
		rotation := rotationArgs(out, b, a)
		delegation := delegationArgs(out, []string{a}, []string{r})
		for _, value := range []string{"0", "-1", "+1", "01", "1.0", "0x10", "1e1", " 1", "１", "18446744073709551616"} {
			refuseFile(t, replaceFlag(rotation, "--root-sequence", value), out, "sequence_invalid")
			refuseFile(t, replaceFlag(delegation, "--root-sequence", value), out, "sequence_invalid")
			refuseFile(t, replaceFlag(delegation, "--delegation-sequence", value), out, "sequence_invalid")
		}
		const maxSequence = "18446744073709551615"
		refuseFile(t, replaceFlag(rotation, "--root-sequence", maxSequence), out, "sequence_invalid")
		mustRunQuiet(t, replaceFlag(rotation, "--root-sequence", "18446744073709551614"))
		d, err := trust.ParseRootRotation(readTestFile(t, out))
		if err != nil || d.RootSequence != ^uint64(0)-1 || d.NewSequence != ^uint64(0) {
			t.Fatal("rotation did not accept the largest incrementable sequence")
		}
		delegationOut := filepath.Join(t.TempDir(), "max.json")
		delegation = replaceFlag(delegation, "--out", delegationOut)
		mustRunQuiet(t, replaceFlag(replaceFlag(delegation, "--root-sequence", maxSequence), "--delegation-sequence", maxSequence))
		dd, err := trust.ParseDelegation(readTestFile(t, delegationOut))
		if err != nil || dd.RootSequence != ^uint64(0) || dd.DelegationSequence != ^uint64(0) {
			t.Fatal("delegation did not accept the maximum uint64 sequences")
		}
	})

	t.Run("invalid_time", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "authority.json")
		for _, args := range [][]string{
			rotationArgs(out, publicFixture("root-b"), publicFixture("root-a")),
			delegationArgs(out, []string{publicFixture("root-a")}, []string{publicFixture("release-1")}),
		} {
			for _, value := range []string{"2026-01-01", "2026-01-01T00:00:00+00:00", "2026-01-01T00:00:00.0Z", "2026-02-30T00:00:00Z", "2026-01-01T00:00:60Z", "2026-01-01t00:00:00z"} {
				refuseFile(t, replaceFlag(args, "--issued-at", value), out, "invalid_document")
				refuseFile(t, replaceFlag(args, "--expires-at", value), out, "invalid_document")
			}
			for _, expiry := range []string{fixtureIssued, "2025-12-31T23:59:59Z"} {
				refuseFile(t, replaceFlag(args, "--expires-at", expiry), out, "invalid_document")
			}
		}
	})

	t.Run("invalid_critical", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "authority.json")
		for _, args := range [][]string{
			rotationArgs(out, publicFixture("root-b"), publicFixture("root-a")),
			delegationArgs(out, []string{publicFixture("root-a")}, []string{publicFixture("release-1")}),
		} {
			refuseFile(t, append(slices.Clone(args), "--critical", "unsupported"), out, "unknown_critical")
			refuseFile(t, append(slices.Clone(args), "--critical", "kind", "--critical", "kind"), out, "invalid_document")
		}
	})

	t.Run("invalid_revocation", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "delegation.json")
		args := delegationArgs(out, []string{publicFixture("root-a")}, []string{publicFixture("release-1")})
		for _, id := range []string{"abc", strings.Repeat("z", 64), strings.Repeat("A", 64), strings.Repeat("0", 65)} {
			refuseFile(t, append(slices.Clone(args), "--revoked-key-id", id), out, "invalid_key")
		}
		id := fixturePublicKey(t, "revoked-1").KeyID
		refuseFile(t, append(args, "--revoked-key-id", id, "--revoked-key-id", id), out, "invalid_key")
	})

	t.Run("duplicate_release", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "delegation.json")
		a, r := publicFixture("root-a"), publicFixture("release-1")
		copyR := relabelPublic(t, "release-1", testPublicLabel)
		args := delegationArgs(out, []string{a}, []string{r, copyR})
		refuseFile(t, args, out, "invalid_key")
		d := testDelegation(t, 1, 1, "release-1", "release-1")
		d.RevokedKeyIDs = revocationIDs(256)
		raw := marshalTestDoc(t, d)
		if _, err := trust.ParseDelegation(raw); err != trust.ReasonDocumentTooLarge {
			t.Fatal("oversized repeated-key control did not reach the parser's size check first")
		}
		refuseFile(t, withRevocations(args, d.RevokedKeyIDs), out, "invalid_key")
	})

	t.Run("same_root", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "rotation.json")
		a, b := publicFixture("root-a"), publicFixture("root-b")
		aCopy := relabelPublic(t, "root-a", testPublicLabel)
		refuseFile(t, rotationArgs(out, aCopy, a), out, "sequence_invalid")
		refuseFile(t, rotationArgs(out, b, a, aCopy), out, "invalid_key")
	})

	t.Run("root_as_release", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "delegation.json")
		refuseFile(t, delegationArgs(out, []string{publicFixture("root-a")},
			[]string{relabelPublic(t, "root-a", testPublicLabel)}), out, "wrong_signer")
	})

	t.Run("mixed_labels", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "authority.json")
		a, b, r := publicFixture("root-a"), publicFixture("root-b"), publicFixture("release-1")
		publicA := relabelPublic(t, "root-a", publicLabel)
		publicB := relabelPublic(t, "root-b", publicLabel)
		publicR := relabelPublic(t, "release-1", publicLabel)
		refuseFile(t, delegationArgs(out, []string{publicA}, []string{r}), out, "key_label_mismatch")
		refuseFile(t, delegationArgs(out, []string{a}, []string{publicR}), out, "key_label_mismatch")
		refuseFile(t, rotationArgs(out, publicB, a), out, "key_label_mismatch")
		refuseFile(t, rotationArgs(out, b, a, publicB), out, "key_label_mismatch")
	})

	t.Run("fixture_id", func(t *testing.T) {
		names := []string{"root-a", "root-b", "release-1", "release-2", "revoked-1"}
		if len(fixtureKeyIDs) != len(names) {
			t.Fatal("fixture ID table did not contain exactly the five public fixture digests")
		}
		out := filepath.Join(t.TempDir(), "delegation.json")
		for _, name := range names {
			block, _ := pem.Decode(readTestFile(t, publicFixture(name)))
			if block == nil {
				t.Fatal("independent public fixture decode failed")
			}
			if _, found := fixtureKeyIDs[sha256.Sum256(block.Bytes)]; !found {
				t.Fatal("fixture ID table omitted an independently derived public digest")
			}
			root := "root-a"
			if name == root {
				root = "root-b"
			}
			a := relabelPublic(t, root, publicLabel)
			r := relabelPublic(t, name, publicLabel)
			refuseFile(t, delegationArgs(out, []string{a}, []string{r}), out, "fixture_key_forbidden")
		}

		release, err := trust.ParsePublicKey(fixturePublicKey(t, "release-1"))
		if err != nil {
			t.Fatal("could not interpret the fixture public key")
		}
		synthetic := &rsa.PublicKey{N: new(big.Int).Add(release.N, big.NewInt(2)), E: 65537}
		der, err := x509.MarshalPKIXPublicKey(synthetic)
		if err != nil {
			t.Fatal("could not encode the synthetic public-only SPKI")
		}
		path := writeTestFile(t, t.TempDir(), "synthetic.pem", pem.EncodeToMemory(&pem.Block{Type: publicLabel, Bytes: der}))
		a := relabelPublic(t, "root-a", publicLabel)
		// A non-fixture release key does not admit a fixture root.
		refuseFile(t, delegationArgs(out, []string{a}, []string{path}), out, "fixture_key_forbidden")
	})

	t.Run("second_root", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "authority.json")
		a, b := publicFixture("root-a"), publicFixture("root-b")
		roots := []string{a, b}
		refuseFile(t, delegationArgs(out, roots, []string{b}), out, "wrong_signer")
		mustRunQuiet(t, rotationArgs(out, b, roots...))
		d, err := trust.ParseRootRotation(readTestFile(t, out))
		if err != nil || d.NewRoot != fixturePublicKey(t, "root-b") {
			t.Fatal("rotation did not accept a new root already in the second slot")
		}
	})

	t.Run("authority_bound", func(t *testing.T) {
		d := testDelegation(t, 1, 1, "release-1")
		for len(marshalTestDoc(t, d)) <= trust.MaxAuthorityBytes {
			d.RevokedKeyIDs = revocationIDs(len(d.RevokedKeyIDs) + 1)
		}
		if _, err := trust.ParseDelegation(marshalTestDoc(t, d)); err != trust.ReasonDocumentTooLarge {
			t.Fatal("strict parser did not report the document size boundary")
		}
		out := filepath.Join(t.TempDir(), "authority.json")
		args := delegationArgs(out, []string{publicFixture("root-a")}, []string{publicFixture("release-1")})
		refuseFile(t, withRevocations(slices.Clone(args), d.RevokedKeyIDs), out, "document_too_large")
		d.RevokedKeyIDs = d.RevokedKeyIDs[:len(d.RevokedKeyIDs)-1]
		want := marshalTestDoc(t, d)
		mustRunQuiet(t, withRevocations(args, d.RevokedKeyIDs))
		if _, err := trust.ParseDelegation(assertNewFile(t, out, want)); err != nil {
			t.Fatal("strict parser did not accept the adjacent in-bound authority document")
		}
	})
}

func TestAuthorityAssembly(t *testing.T) {
	t.Run("component", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		base := fixtureBytes(t, "positive-base")
		dir := t.TempDir()
		doc := writeTestFile(t, dir, "component set.json", base)
		key := publicFixture("release-1")
		sig := openssl.sign(doc, "release-1")
		args := assembleArgs(kindComponent, doc, []string{key}, []string{sig})
		mustRunQuiet(t, args)
		want := adjacentFixture(t, "positive-base")
		assertNewFile(t, doc+envelopeSuffix, want)
		for _, changed := range [][]byte{
			bytes.Replace(base, []byte("{\n"), []byte("{  \n"), 1),
			append(slices.Clone(base), '\n'),
		} {
			changedDoc := writeTestFile(t, t.TempDir(), "whitespace.json", changed)
			changedSig := openssl.sign(changedDoc, "release-1")
			args := assembleArgs(kindComponent, changedDoc, []string{key}, []string{sig})
			refuseFile(t, args, changedDoc+envelopeSuffix, "signature_invalid")
			mustRunQuiet(t, assembleArgs(kindComponent, changedDoc, []string{key}, []string{changedSig}))
			raw := readTestFile(t, changedDoc+envelopeSuffix)
			if bytes.Equal(raw, want) {
				t.Fatal("different signed whitespace yielded the original detached envelope")
			}
			if envelope, err := trust.ParseEnvelope(raw); err != nil || len(envelope.Signatures) != 1 ||
				envelope.Signatures[0].Signature != base64.StdEncoding.EncodeToString(readTestFile(t, changedSig)) {
				t.Fatal("envelope did not preserve the signature over the supplied whitespace")
			}
		}
	})

	t.Run("delegation", func(t *testing.T) {
		assertAssembledGolden(t, requireOpenSSL(t), kindDelegation, "positive-delegation", "root-a")
	})

	t.Run("rotation", func(t *testing.T) {
		assertAssembledGolden(t, requireOpenSSL(t), kindRotation, "positive-rotation", "root-a", "root-b")
	})

	t.Run("reversed", func(t *testing.T) {
		assertAssembledGolden(t, requireOpenSSL(t), kindRotation, "positive-rotation-reversed", "root-b", "root-a")
	})

	t.Run("counts", func(t *testing.T) {
		doc := filepath.Join(t.TempDir(), "absent.json")
		p := publicFixture("root-a")
		for _, tc := range []struct {
			kind       string
			keys, sigs int
		}{
			{kindDelegation, 0, 0}, {kindDelegation, 0, 1}, {kindDelegation, 1, 0},
			{kindDelegation, 2, 2}, {kindComponent, 0, 0}, {kindComponent, 1, 2},
			{kindRotation, 0, 0}, {kindRotation, 1, 1}, {kindRotation, 2, 1},
			{kindRotation, 1, 2}, {kindRotation, 3, 3},
		} {
			keys := slices.Repeat([]string{p}, tc.keys)
			sigs := slices.Repeat([]string{"absent.raw"}, tc.sigs)
			refuseFile(t, assembleArgs(tc.kind, doc, keys, sigs), doc+envelopeSuffix, "signature_count")
		}
	})

	t.Run("duplicate_signer", func(t *testing.T) {
		doc := filepath.Join(t.TempDir(), "absent.json")
		keys := []string{publicFixture("root-a"), relabelPublic(t, "root-a", testPublicLabel)}
		args := assembleArgs(kindRotation, doc, keys, []string{"absent.raw", "also absent.raw"})
		refuseFile(t, args, doc+envelopeSuffix, "signature_count")
	})

	t.Run("pair_order", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := copyVectorDocument(t, "positive-rotation")
		signatures := openssl.signAll(doc, "root-a", "root-b")
		keys := []string{publicFixture("root-b"), publicFixture("root-a")}
		refuseFile(t, assembleArgs(kindRotation, doc, keys, signatures), doc+envelopeSuffix, "signature_invalid")
	})

	t.Run("signer_labels", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := copyVectorDocument(t, "positive-rotation")
		keys := []string{publicFixture("root-a"), relabelPublic(t, "root-b", publicLabel)}
		args := assembleArgs(kindRotation, doc, keys, openssl.signAll(doc, "root-a", "root-b"))
		refuseFile(t, args, doc+envelopeSuffix, "key_label_mismatch")

		testDoc := copyVectorDocument(t, "positive-base")
		publicDoc := copyVectorDocument(t, "positive-base")
		signatures := openssl.signAll(testDoc, "release-1")
		publicKey := relabelPublic(t, "release-1", publicLabel)
		args = assembleArgs(kindComponent, publicDoc, []string{publicKey}, signatures)
		refuseFile(t, args, publicDoc+envelopeSuffix, "invalid_arguments")
		mustRunQuiet(t, assembleArgs(kindComponent, testDoc, []string{publicFixture("release-1")}, signatures))
		assertNewFile(t, testDoc+envelopeSuffix, adjacentFixture(t, "positive-base"))

		// A missing delegation is refused before the document is read.
		absent := filepath.Join(t.TempDir(), "absent component set.json")
		err := quietRun(t, assembleArgs(kindComponent, absent, []string{publicKey}, signatures))
		if err == nil || err.Error() != "invalid_arguments" {
			t.Fatal("production-labelled component set without a delegation did not refuse invalid_arguments")
		}
		assertAbsentWithMessage(t, absent+envelopeSuffix, "missing delegation refusal left an envelope beside an absent document")
	})

	t.Run("lengths", func(t *testing.T) {
		doc := copyVectorDocument(t, "positive-delegation")
		key := []string{publicFixture("root-a")}
		text := base64.StdEncoding.EncodeToString(make([]byte, 384))
		for _, raw := range [][]byte{make([]byte, 383), make([]byte, 385), []byte(text)} {
			sig := writeTestFile(t, t.TempDir(), "wrong-length.raw", raw)
			refuseFile(t, assembleArgs(kindDelegation, doc, key, []string{sig}), doc+envelopeSuffix, "signature_length")
		}
	})

	t.Run("bare_digest", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := copyVectorDocument(t, "positive-delegation")
		sig := openssl.bareDigest(doc, "root-a")
		args := assembleArgs(kindDelegation, doc, []string{publicFixture("root-a")}, []string{sig})
		refuseFile(t, args, doc+envelopeSuffix, "signature_invalid")
	})

	t.Run("corrupt_first", func(t *testing.T) {
		assertCorruptAssembly(t, requireOpenSSL(t), 0)
	})

	t.Run("corrupt_second", func(t *testing.T) {
		assertCorruptAssembly(t, requireOpenSSL(t), 1)
	})

	t.Run("altered_document", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := copyVectorDocument(t, "positive-delegation")
		sig := openssl.sign(doc, "root-a")
		mutated := append(readTestFile(t, doc), '\n')
		changed := writeTestFile(t, t.TempDir(), "changed.json", mutated)
		args := assembleArgs(kindDelegation, changed, []string{publicFixture("root-a")}, []string{sig})
		refuseFile(t, args, changed+envelopeSuffix, "signature_invalid")
	})

	t.Run("wrong_kind", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		for _, tc := range []struct {
			vector, kind string
			signers      []string
		}{
			{"positive-delegation", kindRotation, []string{"root-a", "root-b"}},
			{"positive-rotation", kindDelegation, []string{"root-a"}},
			{"positive-base", kindDelegation, []string{"release-1"}},
		} {
			doc := copyVectorDocument(t, tc.vector)
			args := assembleArgs(tc.kind, doc, publicFixtures(tc.signers...), openssl.signAll(doc, tc.signers...))
			refuseFile(t, args, doc+envelopeSuffix, "wrong_kind")
		}
	})

	t.Run("missing_new_root", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := copyVectorDocument(t, "positive-rotation")
		names := []string{"root-a", "release-1"}
		args := assembleArgs(kindRotation, doc, publicFixtures(names...), openssl.signAll(doc, names...))
		refuseFile(t, args, doc+envelopeSuffix, "wrong_signer")
	})

	t.Run("signer_as_release", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := copyVectorDocument(t, "positive-delegation")
		names := []string{"release-1"}
		args := assembleArgs(kindDelegation, doc, publicFixtures(names...), openssl.signAll(doc, names...))
		refuseFile(t, args, doc+envelopeSuffix, "wrong_signer")
	})

	t.Run("malformed_signed", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := writeTestFile(t, t.TempDir(), "malformed.json", []byte("{"))
		key := []string{publicFixture("root-a")}
		good := openssl.sign(doc, "root-a")
		bad := corruptTestSignature(t, good)
		refuseFile(t, assembleArgs(kindDelegation, doc, key, []string{bad}), doc+envelopeSuffix, "signature_invalid")
		refuseFile(t, assembleArgs(kindDelegation, doc, key, []string{good}), doc+envelopeSuffix, "invalid_json")
		duplicate := writeTestFile(t, t.TempDir(), "duplicate.json", []byte(`{"kind":"root_rotation","kind":"delegation"}`))
		args := assembleArgs(kindDelegation, duplicate, key, openssl.signAll(duplicate, "root-a"))
		refuseFile(t, args, duplicate+envelopeSuffix, "duplicate_key")
	})
}

func TestAuthorityVerify(t *testing.T) {
	t.Run("initial", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindDelegation, "positive-delegation", "root-a")
		for _, label := range []string{testPublicLabel, publicLabel} {
			root := relabelPublic(t, "root-a", label)
			args := verifyArgs(kindDelegation, doc, root, publicFixtures("release-1", "release-2", "revoked-1")...)
			assertVerify(t, args, true, "accepted", "fresh")
		}
	})

	t.Run("rotation", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindRotation, "positive-rotation", "root-a", "root-b")
		assertVerify(t, verifyArgs(kindRotation, doc, publicFixture("root-a"), publicFixture("root-b")), true, "accepted", "fresh")
	})

	t.Run("reversed", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindRotation, "positive-rotation-reversed", "root-b", "root-a")
		args := verifyArgs(kindRotation, doc, publicFixture("root-a"), publicFixture("root-b"))
		assertVerify(t, args, true, "accepted", "fresh")
		assertVerify(t, append(args, "--root", publicFixture("root-b")), true, "accepted", "fresh")
	})

	t.Run("history", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		prior := signedVector(t, openssl, kindRotation, "positive-rotation", "root-a", "root-b")
		doc := builtDelegation(t, openssl, "2", "2", fixtureExpires, "root-b", "root-a", "release-2")
		args := verifyArgs(kindDelegation, doc, publicFixture("root-a"), publicFixture("release-2"))
		assertVerify(t, append(args, "--rotation", prior), true, "accepted", "fresh")
	})

	t.Run("bare_second", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := builtDelegation(t, openssl, "2", "2", fixtureExpires, "root-b", "root-a", "release-2")
		assertVerify(t, verifyArgs(kindDelegation, doc, publicFixture("root-b"), publicFixture("release-2")), false, "sequence_invalid", "unknown_clock")
	})

	t.Run("bad_history", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		prior := signedVector(t, openssl, kindRotation, "positive-rotation", "root-a", "root-b")
		bad := copyWithCorruptEnvelope(t, prior, 1)
		target := filepath.Join(t.TempDir(), "unread target.json")
		args := verifyArgs(kindDelegation, target, publicFixture("root-a"), publicFixture("release-2"))
		assertVerify(t, append(args, "--rotation", bad, "--rotation", target), false, "signature_invalid", "unknown_clock")
		assertAbsent(t, target)
		assertAbsent(t, target+envelopeSuffix)
	})

	t.Run("wrong_root", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindDelegation, "positive-delegation", "root-a")
		assertVerify(t, verifyArgs(kindDelegation, doc, publicFixture("root-b"), publicFixture("release-1")), false, "unknown_key", "unknown_clock")
	})

	t.Run("bad_second", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindRotation, "positive-rotation", "root-a", "root-b")
		bad := copyWithCorruptEnvelope(t, doc, 1)
		args := verifyArgs(kindRotation, bad, publicFixture("root-a"), publicFixture("root-b"))
		assertVerify(t, args, false, "signature_invalid", "unknown_clock")
	})

	t.Run("no_envelope", func(t *testing.T) {
		doc := copyVectorDocument(t, "positive-delegation")
		args := verifyArgs(kindDelegation, doc, publicFixture("root-a"), publicFixture("release-1"))
		refuseFile(t, args, doc+envelopeSuffix, "input_unavailable")
	})

	t.Run("malformed_envelope", func(t *testing.T) {
		doc := copyVectorDocument(t, "positive-delegation")
		adjacent := doc + envelopeSuffix
		writeTestFile(t, filepath.Dir(doc), filepath.Base(adjacent), []byte("{"))
		before := snapshotRegularFile(t, adjacent, "could not inspect the malformed adjacent envelope sentinel")
		args := verifyArgs(kindDelegation, doc, publicFixture("root-a"), publicFixture("release-1"))
		assertVerify(t, args, false, "invalid_json", "unknown_clock")
		assertPreserved(t, adjacent, []byte("{"), before)
	})

	t.Run("invalid_clock", func(t *testing.T) {
		doc := filepath.Join(t.TempDir(), "absent.json")
		args := verifyArgs(kindDelegation, doc, publicFixture("root-a"), publicFixture("release-1"))
		for _, clock := range []string{"yesterday", "2026-10-27T12:00:00+00:00", "2026-10-27T12:00:00.5Z", "2026-02-29T12:00:00Z", "2026-10-27T12:00:60Z", "2026-10-27t12:00:00z"} {
			refuseFile(t, replaceFlag(args, "--now", clock), doc+envelopeSuffix, "invalid_clock")
		}
	})

	t.Run("validity", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindDelegation, "positive-delegation", "root-a")
		args := verifyArgs(kindDelegation, doc, publicFixture("root-a"), publicFixtures("release-1", "release-2", "revoked-1")...)
		assertVerify(t, replaceFlag(args, "--now", "2025-12-31T23:59:59Z"), false, "not_yet_valid", "not_yet_valid")
		assertVerify(t, replaceFlag(args, "--now", fixtureIssued), true, "accepted", "fresh")
		assertVerify(t, replaceFlag(args, "--now", "2029-12-31T23:59:59Z"), true, "accepted", "fresh")
		assertVerify(t, replaceFlag(args, "--now", fixtureExpires), false, "expired", "expired")
	})

	t.Run("wrong_target", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		a, b := publicFixture("root-a"), publicFixture("root-b")
		doc := signedVector(t, openssl, kindDelegation, "positive-delegation", "root-a")
		assertVerify(t, verifyArgs(kindRotation, doc, a, b), false, "wrong_kind", "unknown_clock")

		// Shape the signed body for the selected parser so it reaches the kind
		// check after authenticating the exact bytes against the starting root.
		raw := replaceFixtureText(t, fixtureBytes(t, "positive-delegation"), "\"kind\": \"delegation\"", "\"kind\": \"root_rotation\"")
		wrong := writeTestFile(t, t.TempDir(), "wrong kind.json", raw)
		openssl.writeEnvelope(wrong, kindDelegation, "root-a")
		assertVerify(t, verifyArgs(kindDelegation, wrong, a, publicFixture("release-1")), false, "wrong_kind", "unknown_clock")
	})

	t.Run("expected_root", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindRotation, "positive-rotation", "root-a", "root-b")
		a, b := publicFixture("root-a"), publicFixture("root-b")
		args := verifyArgs(kindRotation, doc, a, relabelPublic(t, "root-b", publicLabel))
		assertVerify(t, args, true, "accepted", "fresh")
		assertVerify(t, verifyArgs(kindRotation, doc, a, a), false, "expectation_mismatch", "fresh")
		verifyNoOutput(t, append(slices.Clone(args), "--expect-key", b), "invalid_arguments")
		verifyNoOutput(t, args[:len(args)-2], "invalid_arguments")
	})

	t.Run("expected_keys", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindDelegation, "positive-delegation", "root-a")
		a, b := publicFixture("root-a"), publicFixture("root-b")
		r1, r2, r3 := publicFixture("release-1"), publicFixture("release-2"), publicFixture("revoked-1")
		args := verifyArgs(kindDelegation, doc, a, r3, relabelPublic(t, "release-2", publicLabel), r1)
		assertVerify(t, args, true, "accepted", "fresh")
		for _, keys := range [][]string{{r1, r2}, {r1, r2, r3, b}, {r1, r2, b}} {
			assertVerify(t, verifyArgs(kindDelegation, doc, a, keys...), false, "expectation_mismatch", "fresh")
		}
		verifyNoOutput(t, verifyArgs(kindDelegation, doc, a, r1, r2, relabelPublic(t, "release-1", publicLabel)), "invalid_key")
		verifyNoOutput(t, verifyArgs(kindDelegation, doc, a), "invalid_arguments")
		verifyNoOutput(t, append(slices.Clone(args), "--expect-new-root", b), "invalid_arguments")
		verifyNoOutput(t, append(slices.Clone(args), "--root", relabelPublic(t, "root-a", publicLabel)), "invalid_key")
	})

	t.Run("json_projection", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindDelegation, "positive-delegation", "root-a")
		keys := publicFixtures("release-1", "release-2", "revoked-1")
		assertVerify(t, verifyArgs(kindDelegation, doc, publicFixture("root-a"), keys...), true, "accepted", "fresh")
		assertVerify(t, verifyArgs(kindDelegation, doc, publicFixture("root-b"), keys...), false, "unknown_key", "unknown_clock")
		assertVerify(t, verifyArgs(kindDelegation, doc, publicFixture("root-a"), keys[0]), false, "expectation_mismatch", "fresh")
	})

	t.Run("broken_writer", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		doc := signedVector(t, openssl, kindRotation, "positive-rotation", "root-a", "root-b")
		a, b := publicFixture("root-a"), publicFixture("root-b")
		for _, args := range [][]string{verifyArgs(kindRotation, doc, a, b), verifyArgs(kindRotation, doc, a, a)} {
			for _, fakeErr := range []error{nil, io.ErrClosedPipe} {
				w := &brokenOutput{err: fakeErr}
				err := run(args, w)
				if err == nil || err.Error() != "output_unavailable" || w.calls != 1 {
					t.Fatal("failed or short outcome write did not return output_unavailable after one attempt")
				}
			}
			// A writer may report every byte written and still fail.
			w := &brokenOutput{err: io.ErrClosedPipe, full: true}
			err := run(args, w)
			if err == nil || err.Error() != "output_unavailable" || w.calls != 1 {
				t.Fatal("full-count outcome write with an error did not return output_unavailable after one attempt")
			}
		}
	})
}

type brokenOutput struct {
	calls int
	err   error
	full  bool
}

func (w *brokenOutput) Write(p []byte) (int, error) {
	w.calls++
	if w.full {
		return len(p), w.err
	}
	return len(p) - 1, w.err
}

func TestAuthorityBoundaries(t *testing.T) {
	t.Run("arguments", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "absent.json")
		a, b, r := publicFixture("root-a"), publicFixture("root-b"), publicFixture("release-1")
		refuseFile(t, nil, out, "subcommand_required")
		refuseFile(t, []string{"sign"}, out, "unknown_subcommand")
		rotation := rotationArgs(out, b, a)
		delegation := delegationArgs(out, []string{a}, []string{r})
		assembly := assembleArgs(kindDelegation, out, []string{a}, []string{"absent.raw"})
		verification := verifyArgs(kindDelegation, out, a, r)
		adjacent := out + envelopeSuffix
		for _, tc := range []struct {
			cmd            []string
			assemblyOutput string
		}{
			{rotation, ""}, {delegation, ""}, {assembly, adjacent}, {verification, ""},
		} {
			cmd := tc.cmd
			checkMalformed := func(args []string) {
				t.Helper()
				refuseFile(t, args, out, "invalid_arguments")
				if tc.assemblyOutput != "" {
					assertAbsent(t, tc.assemblyOutput)
				}
			}
			for _, tail := range [][]string{
				{"--"}, {"--", "positional"}, {"trailing"}, {"-foo", "value"}, {"--unknown=value"},
				{"---kind=value"}, {"--help"}, {"-h"}, {"--", "--extra", "arg"},
				{cmd[1], cmd[2]}, {cmd[1] + "="}, {cmd[1]},
			} {
				checkMalformed(append(slices.Clone(cmd), tail...))
			}
			checkMalformed(append(slices.Clone(cmd[:1]), cmd[3:]...))
			checkMalformed(replaceFlag(cmd, cmd[1], ""))
		}
		refuseFile(t, append(delegation, "--release-key="), out, "invalid_arguments")
		refuseFile(t, rotation[:len(rotation)-2], out, "invalid_arguments")
		refuseFile(t, delegation[:len(delegation)-2], out, "invalid_arguments")
		refuseFile(t, replaceFlag(assembly, "--kind", "other"), out, "wrong_kind")
		assertAbsentWithMessage(t, adjacent, "refused assembly left its adjacent envelope")
		refuseFile(t, replaceFlag(verification, "--kind", kindComponent), out, "wrong_kind")
		explicit := filepath.Join(t.TempDir(), "nonadjacent.json")
		verifyNoOutput(t, replaceFlag(assembly, "--out", explicit), "invalid_arguments")
		assertAbsentWithMessage(t, explicit, "refused assembly left its explicit output")
		assertAbsent(t, out)
		assertAbsent(t, adjacent)
		refuseFile(t, replaceFlag(assembly, "--out", out), out, "invalid_arguments")
		assertAbsent(t, adjacent)
		refuseFile(t, append(verification, slices.Repeat([]string{"--rotation", out}, 33)...), out, "invalid_arguments")
		acceptedStyle := []string{"build-rotation", "-out=" + out, "-root", a, "--root=" + b,
			"-new-root=" + b, "-root-sequence", "1", "--issued-at=" + fixtureIssued, "-expires-at", fixtureExpires}
		mustRunQuiet(t, acceptedStyle)
		assertNewFile(t, out, replaceFixtureText(t, fixtureBytes(t, "positive-rotation"),
			"\"critical\": [\n    \"kind\",\n    \"new_root\"\n  ]", "\"critical\": []"))

		doc := writeTestFile(t, t.TempDir(), "separate terminator value.json", []byte("{}"))
		args := assembleArgs(kindDelegation, doc, []string{"--"}, []string{"absent.raw"})
		refuseFile(t, args, doc+envelopeSuffix, "input_unavailable")
	})

	t.Run("production", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "absent.json")
		for _, production := range []string{"-production", "--production", "-production=true", "--production=", "-production=false", "--production=false"} {
			for _, before := range [][]string{
				nil, {"unknown", "bad"}, {"build-rotation", "--", "--unknown"},
				{"build-delegation", "--root"}, {"assemble", "extra"}, {"verify-root-document", "--kind=invalid"},
			} {
				refuseFile(t, append(slices.Clone(before), production), out, "production key generation is not authorized before S7-F2")
			}
		}
	})

	t.Run("public_pem", func(t *testing.T) {
		dir := t.TempDir()
		out := filepath.Join(dir, "output with spaces.json")
		a, b := publicFixture("root-a"), publicFixture("root-b")
		args := rotationArgs(out, b, a)
		key := readTestFile(t, b)
		block, _ := pem.Decode(key)
		if block == nil {
			t.Fatal("could not check public PEM fixtures")
		}
		header := pem.EncodeToMemory(&pem.Block{Type: testPublicLabel, Headers: map[string]string{"Example": "header"}, Bytes: block.Bytes})
		dummy := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("dummy")})
		wrongLabel := pem.EncodeToMemory(&pem.Block{Type: "RSA PUBLIC KEY", Bytes: block.Bytes})
		badDER := pem.EncodeToMemory(&pem.Block{Type: publicLabel, Bytes: []byte("not DER")})
		damaged := []byte("-----BEGIN PUBLIC KEY-----\ninvalid\n")
		for _, invalid := range [][]byte{
			dummy, wrongLabel, badDER, header, damaged, []byte("public key unavailable"),
			append(slices.Clone(key), key...), append(slices.Clone(key), []byte("junk")...),
			append([]byte("unrelated preamble\n"), key...), append(slices.Clone(damaged), key...),
		} {
			path := writeTestFile(t, t.TempDir(), "invalid public.pem", invalid)
			refuseFile(t, replaceFlag(args, "--new-root", path), out, "invalid_key")
		}
		valid := append(append([]byte(" \t\n"), key...), []byte("\n\t ")...)
		path := writeTestFile(t, dir, "public key with spaces.pem", valid)
		mustRunQuiet(t, replaceFlag(args, "--new-root", path))
		if _, err := trust.ParseRootRotation(readTestFile(t, out)); err != nil {
			t.Fatal("public PEM at a path with spaces and outer whitespace was refused")
		}
	})

	t.Run("noncanonical_der", func(t *testing.T) {
		dir := t.TempDir()
		out := filepath.Join(dir, "absent.json")
		a, b, r := publicFixture("root-a"), publicFixture("root-b"), publicFixture("release-1")
		// Add a trailing ASN.1 value inside the RSA public key sequence. The
		// x509 parser permits it, but canonical re-encoding removes it.
		for _, tc := range []struct {
			fixture, flag string
			args          []string
		}{
			{"root-a", "--root", rotationArgs(out, b, a)},
			{"root-b", "--new-root", rotationArgs(out, b, a)},
			{"root-a", "--root", delegationArgs(out, []string{a}, []string{r})},
			{"release-1", "--release-key", delegationArgs(out, []string{a}, []string{r})},
			{"root-a", "--public-key", assembleArgs(kindDelegation, out, []string{a}, []string{"absent.raw"})},
			{"root-a", "--root", verifyArgs(kindRotation, out, a, b)},
			{"root-b", "--expect-new-root", verifyArgs(kindRotation, out, a, b)},
			{"release-1", "--expect-key", verifyArgs(kindDelegation, out, a, r)},
		} {
			path := noncanonicalPEM(t, tc.fixture)
			refuseFile(t, replaceFlag(tc.args, tc.flag, path), out, "invalid_key")
			assertAbsent(t, out+envelopeSuffix)
		}
	})

	t.Run("input_bounds", func(t *testing.T) {
		dir := t.TempDir()
		out := filepath.Join(dir, "absent.json")
		a, b, r := publicFixture("root-a"), publicFixture("root-b"), publicFixture("release-1")
		paddedKey := append(readTestFile(t, b), bytes.Repeat([]byte(" "), 16<<10)...)
		pemPath := writeTestFile(t, dir, "oversize.pem", paddedKey)
		refuseFile(t, rotationArgs(out, pemPath, a), out, "input_bound")
		refuseFile(t, delegationArgs(out, []string{pemPath}, []string{r}), out, "input_bound")
		refuseFile(t, verifyArgs(kindRotation, out, a, pemPath), out, "input_bound")
		for _, tc := range []struct {
			kind, key string
			size      int
		}{{kindDelegation, a, 16 << 10}, {kindComponent, r, 256 << 10}} {
			doc := writeTestFile(t, t.TempDir(), "oversize.json", bytes.Repeat([]byte(" "), tc.size+1))
			args := assembleArgs(tc.kind, doc, []string{tc.key}, []string{"absent.raw"})
			refuseFile(t, args, doc+envelopeSuffix, "document_too_large")
		}
		doc := writeTestFile(t, dir, "large authority.json", bytes.Repeat([]byte(" "), (16<<10)+1))
		verifyNoOutput(t, verifyArgs(kindRotation, doc, a, b), "document_too_large")
		verifyNoOutput(t, append(verifyArgs(kindDelegation, out, a, r), "--rotation", doc), "document_too_large")

		doc = copyVectorDocument(t, "positive-rotation")
		raw := bytes.Repeat([]byte(" "), (8<<10)+1)
		adjacent := writeTestFile(t, filepath.Dir(doc), filepath.Base(doc)+envelopeSuffix, raw)
		before := snapshotRegularFile(t, adjacent, "could not inspect the oversized envelope sentinel")
		verifyNoOutput(t, verifyArgs(kindRotation, doc, a, b), "envelope_too_large")
		assertPreserved(t, adjacent, raw, before)
		before = snapshotRegularFile(t, adjacent, "could not inspect the oversized envelope sentinel")
		verifyNoOutput(t, append(verifyArgs(kindDelegation, out, a, r), "--rotation", doc), "envelope_too_large")
		assertPreserved(t, adjacent, raw, before)

		exact := readTestFile(t, b)
		exact = append(exact, bytes.Repeat([]byte(" "), (16<<10)-len(exact))...)
		pemPath = writeTestFile(t, dir, "exact-cap.pem", exact)
		mustRunQuiet(t, rotationArgs(out, pemPath, a))
		if _, err := trust.ParseRootRotation(readTestFile(t, out)); err != nil {
			t.Fatal("PEM of exactly the size limit did not produce a valid rotation")
		}
	})

	t.Run("occupied", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		dir := t.TempDir()
		sentinel := []byte("existing output sentinel\n")
		out := writeTestFile(t, dir, "occupied.json", sentinel)
		if runtime.GOOS != "windows" {
			if err := os.Chmod(out, 0640); err != nil {
				t.Fatal("could not set the sentinel mode")
			}
		}
		a, b, r := publicFixture("root-a"), publicFixture("root-b"), publicFixture("release-1")
		for _, args := range [][]string{
			rotationArgs(out, b, a), delegationArgs(out, []string{a}, []string{r}),
		} {
			before := snapshotRegularFile(t, out, "could not inspect the sentinel mode")
			err := quietRun(t, args)
			assertPreserved(t, out, sentinel, before)
			assertReason(t, err, "output_exists_or_unavailable")
		}

		doc := copyVectorDocument(t, "positive-delegation")
		adjacent := writeTestFile(t, filepath.Dir(doc), filepath.Base(doc)+envelopeSuffix, sentinel)
		before := snapshotRegularFile(t, adjacent, "could not inspect the adjacent sentinel mode")
		err := quietRun(t, assembleArgs(kindDelegation, doc, []string{a}, openssl.signAll(doc, "root-a")))
		assertPreserved(t, adjacent, sentinel, before)
		assertReason(t, err, "output_exists_or_unavailable")
	})

	t.Run("final_link", func(t *testing.T) {
		dir := t.TempDir()
		a, b := publicFixture("root-a"), publicFixture("root-b")
		parent := filepath.Join(dir, "missing")
		out := filepath.Join(parent, "doc.json")
		refuseFile(t, rotationArgs(out, b, a), out, "output_exists_or_unavailable")
		assertAbsent(t, parent)
		if runtime.GOOS != "windows" {
			sentinel := []byte("symlink destination sentinel")
			existing := writeTestFile(t, dir, "existing.json", sentinel)
			absent := filepath.Join(dir, "absent.json")
			for _, target := range []string{existing, absent} {
				link := filepath.Join(t.TempDir(), "output link")
				makeLink(t, target, link)
				before, err := os.Lstat(link)
				if err != nil || before.Mode()&os.ModeSymlink == 0 {
					t.Fatal("could not inspect the output symlink")
				}
				var targetBefore os.FileInfo
				if target == existing {
					targetBefore = snapshotRegularFile(t, target, "could not inspect the symlink destination sentinel")
				}
				verifyNoOutput(t, rotationArgs(link, b, a), "output_exists_or_unavailable")
				after, err := os.Lstat(link)
				if err != nil || after.Mode() != before.Mode() || !os.SameFile(before, after) {
					t.Fatal("refused output symlink was replaced or its mode changed")
				}
				if dest, err := os.Readlink(link); err != nil || dest != target {
					t.Fatal("refused output symlink was changed")
				}
				if target == existing {
					assertPreserved(t, target, sentinel, targetBefore)
				} else {
					assertAbsent(t, target)
				}
			}
		}
	})

	t.Run("private_mode", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		dir := t.TempDir()
		a, b, r := publicFixture("root-a"), publicFixture("root-b"), publicFixture("release-1")
		rotation := filepath.Join(dir, "rotation.json")
		delegation := filepath.Join(dir, "delegation.json")
		mustRunQuiet(t, rotationArgs(rotation, b, a))
		mustRunQuiet(t, delegationArgs(delegation, []string{a}, []string{r}))
		mustRunQuiet(t, assembleArgs(kindDelegation, delegation, []string{a}, openssl.signAll(delegation, "root-a")))
		for _, path := range []string{rotation, delegation, delegation + envelopeSuffix} {
			assertPrivateFile(t, path)
		}
	})

	t.Run("unavailable", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "directory input and output")
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal("could not create the directory fixture")
		}
		before, err := os.Lstat(dir)
		if err != nil || !before.IsDir() || !os.SameFile(before, before) {
			t.Fatal("could not inspect the directory fixture")
		}
		doc := copyVectorDocument(t, "positive-delegation")
		out := filepath.Join(t.TempDir(), "absent.json")
		a, b, r := publicFixture("root-a"), publicFixture("root-b"), publicFixture("release-1")
		badPaths := []string{dir, filepath.Join(dir, "missing")}
		if runtime.GOOS != "windows" {
			for _, target := range []string{a, doc, filepath.Join(dir, "missing")} {
				link := filepath.Join(t.TempDir(), "input link")
				makeLink(t, target, link)
				badPaths = append(badPaths, link)
			}
		}
		for _, bad := range badPaths {
			refuseFile(t, rotationArgs(out, b, bad), out, "input_unavailable")
			refuseFile(t, rotationArgs(out, bad, a), out, "input_unavailable")
			refuseFile(t, delegationArgs(out, []string{a}, []string{bad}), out, "input_unavailable")
			refuseFile(t, assembleArgs(kindDelegation, doc, []string{a}, []string{bad}), doc+envelopeSuffix, "input_unavailable")
			refuseFile(t, assembleArgs(kindDelegation, bad, []string{a}, []string{"absent.raw"}), bad+envelopeSuffix, "input_unavailable")
			verifyNoOutput(t, verifyArgs(kindDelegation, bad, a, r), "input_unavailable")
			refuseFile(t, verifyArgs(kindDelegation, doc, bad, r), doc+envelopeSuffix, "input_unavailable")
		}
		refuseFile(t, assembleArgs(kindDelegation, doc, []string{a}, []string{dir}), doc+envelopeSuffix, "input_unavailable")
		verifyNoOutput(t, rotationArgs(dir, b, a), "output_exists_or_unavailable")
		after, err := os.Lstat(dir)
		if err != nil || after.Mode() != before.Mode() || !os.SameFile(before, after) {
			t.Fatal("refused output directory was replaced or its mode changed")
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatal("refused output directory did not stay empty")
		}
	})
}

// TestAuthorityProductionFixtures covers each position where a committed
// fixture key can reach a production-labelled document the tool creates.
func TestAuthorityProductionFixtures(t *testing.T) {
	s1, s1Key := syntheticProductionKey(t, 2)
	s2, s2Key := syntheticProductionKey(t, 4)
	s3, s3Key := syntheticProductionKey(t, 6)
	fa := relabelPublic(t, "root-a", publicLabel)
	faCopy := relabelPublic(t, "root-a", publicLabel)
	fb := relabelPublic(t, "root-b", publicLabel)
	fr := relabelPublic(t, "release-1", publicLabel)
	g1 := generateProductionSigner(t)
	g2 := generateProductionSigner(t)

	t.Run("builder_positions", func(t *testing.T) {
		for _, tc := range []struct {
			row  string
			args func(out string) []string
		}{
			{"rotation_root", func(out string) []string { return rotationArgs(out, s2, fa) }},
			{"rotation_second_root", func(out string) []string { return rotationArgs(out, s2, s1, fa) }},
			{"rotation_new_root", func(out string) []string { return rotationArgs(out, fb, s1) }},
			{"delegation_root", func(out string) []string { return delegationArgs(out, []string{fa}, []string{s2, s3}) }},
			{"delegation_second_root", func(out string) []string { return delegationArgs(out, []string{s1, fa}, []string{s2, s3}) }},
		} {
			t.Run(tc.row, func(t *testing.T) {
				out := filepath.Join(t.TempDir(), "authority.json")
				refuseNamed(t, tc.row, tc.args(out), out, "fixture_key_forbidden")
			})
		}
	})

	t.Run("assembly_positions", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		row := func(name, kind, doc string, keys, signatures []string) {
			t.Run(name, func(t *testing.T) {
				refuseNamed(t, name, assembleArgs(kind, doc, keys, signatures), doc+envelopeSuffix, "fixture_key_forbidden")
			})
		}
		doc := writeRotationDoc(t, g1.key)
		row("rotation_signer", kindRotation, doc, []string{fa, g1.public},
			[]string{openssl.sign(doc, "root-a"), openssl.signWithKey(doc, g1.private)})
		// A rotation's new root must also sign it, so this fixture is a signer too.
		doc = writeRotationDoc(t, fixturePublicKey(t, "root-b"))
		row("rotation_new_root", kindRotation, doc, []string{g1.public, fb},
			[]string{openssl.signWithKey(doc, g1.private), openssl.sign(doc, "root-b")})
		doc = writeDelegationDoc(t, s1Key, s2Key)
		row("delegation_signer", kindDelegation, doc, []string{fa}, []string{openssl.sign(doc, "root-a")})
		doc = writeDelegationDoc(t, s1Key, fixturePublicKey(t, "release-1"))
		row("delegation_named_key", kindDelegation, doc, []string{g1.public},
			[]string{openssl.signWithKey(doc, g1.private)})
	})

	t.Run("builder_positives", func(t *testing.T) {
		dir := t.TempDir()
		rotation := filepath.Join(dir, "rotation.json")
		mustRunNamed(t, "builder_rotation", rotationArgs(rotation, s2, s1))
		assertExactOutput(t, "builder_rotation", rotation, marshalTestDoc(t, trust.RootRotation{
			FormatVersion: 1, Critical: []string{}, Kind: kindRotation, RootSequence: 1, NewSequence: 2,
			IssuedAt: fixtureIssued, ExpiresAt: fixtureExpires, NewRoot: s2Key,
		}))
		delegation := filepath.Join(dir, "delegation.json")
		mustRunNamed(t, "builder_delegation", delegationArgs(delegation, []string{s1}, []string{s2, s3}))
		want := testDelegation(t, 1, 1)
		want.Keys = []trust.PublicKey{s2Key, s3Key}
		assertExactOutput(t, "builder_delegation", delegation, marshalTestDoc(t, want))
	})

	t.Run("assembly_positives", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		dir := t.TempDir()
		delegation := filepath.Join(dir, "delegation.json")
		mustRunNamed(t, "ceremony_delegation_build", delegationArgs(delegation, []string{g1.public}, []string{s1, s2}))
		sig := openssl.signWithKey(delegation, g1.private)
		mustRunNamed(t, "ceremony_delegation_assemble", assembleArgs(kindDelegation, delegation, []string{g1.public}, []string{sig}))
		assertPrivateFile(t, delegation+envelopeSuffix)
		envelope, err := trust.ParseEnvelope(readTestFile(t, delegation+envelopeSuffix))
		if err != nil || len(envelope.Signatures) != 1 || envelope.Signatures[0].KeyID != g1.key.KeyID ||
			envelope.Signatures[0].Signature != base64.StdEncoding.EncodeToString(readTestFile(t, sig)) {
			t.Fatal("ceremony_delegation_assemble: envelope did not carry the generated signer's signature")
		}
		assertVerify(t, verifyArgs(kindDelegation, delegation, g1.public, s1, s2), true, "accepted", "fresh")

		rotation := filepath.Join(dir, "rotation.json")
		mustRunNamed(t, "ceremony_rotation_build", rotationArgs(rotation, g2.public, g1.public))
		sigs := []string{openssl.signWithKey(rotation, g1.private), openssl.signWithKey(rotation, g2.private)}
		mustRunNamed(t, "ceremony_rotation_assemble", assembleArgs(kindRotation, rotation, []string{g1.public, g2.public}, sigs))
		assertPrivateFile(t, rotation+envelopeSuffix)
		assertVerify(t, verifyArgs(kindRotation, rotation, g1.public, g2.public), true, "accepted", "fresh")
	})

	t.Run("builder_precedence", func(t *testing.T) {
		for _, tc := range []struct {
			row, reason string
			args        func(out string) []string
		}{
			{"rotation_sequence", "sequence_invalid", func(out string) []string {
				return replaceFlag(rotationArgs(out, s1, fa), "--root-sequence", "0")
			}},
			{"rotation_expiry", "invalid_document", func(out string) []string {
				return replaceFlag(rotationArgs(out, s1, fa), "--expires-at", fixtureIssued)
			}},
			{"rotation_unchanged_root", "sequence_invalid", func(out string) []string { return rotationArgs(out, faCopy, fa) }},
			{"delegation_root_as_release", "wrong_signer", func(out string) []string {
				return delegationArgs(out, []string{fa}, []string{faCopy})
			}},
			{"delegation_sequence", "sequence_invalid", func(out string) []string {
				return replaceFlag(delegationArgs(out, []string{fa}, []string{s1}), "--delegation-sequence", "0")
			}},
			// A fixture release key was refused before the sequences before this change.
			{"delegation_release_before_sequence", "fixture_key_forbidden", func(out string) []string {
				return replaceFlag(delegationArgs(out, []string{s1}, []string{fr}), "--delegation-sequence", "0")
			}},
		} {
			t.Run(tc.row, func(t *testing.T) {
				out := filepath.Join(t.TempDir(), "authority.json")
				refuseNamed(t, tc.row, tc.args(out), out, tc.reason)
			})
		}
	})

	t.Run("assembly_precedence", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		row := func(name, reason, kind, doc string, keys, signatures []string) {
			t.Run(name, func(t *testing.T) {
				refuseNamed(t, name, assembleArgs(kind, doc, keys, signatures), doc+envelopeSuffix, reason)
			})
		}
		doc := writeDelegationDoc(t, s1Key)
		bad := corruptTestSignature(t, openssl.sign(doc, "root-a"))
		row("delegation_signature", "signature_invalid", kindDelegation, doc, []string{fa}, []string{bad})
		doc = writeRotationDoc(t, s1Key)
		row("rotation_new_root_unsigned", "wrong_signer", kindRotation, doc, []string{fa, g1.public},
			[]string{openssl.sign(doc, "root-a"), openssl.signWithKey(doc, g1.private)})
		doc = writeDelegationDoc(t, g1.key, fixturePublicKey(t, "release-1"))
		row("delegation_signer_named", "wrong_signer", kindDelegation, doc, []string{g1.public},
			[]string{openssl.signWithKey(doc, g1.private)})
	})
}

type productionSigner struct {
	public, private string
	key             trust.PublicKey
}

// generateProductionSigner creates an RSA-3072 key pair below the test's
// temporary directory: a production-labelled public key for the tool and a
// private key for the OpenSSL helper.
func generateProductionSigner(t *testing.T) productionSigner {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 3072)
	if err != nil {
		t.Fatal("could not generate a test signing key")
	}
	key, err := trust.PublicKeyFromRSA(&private.PublicKey)
	if err != nil {
		t.Fatal("generated test signing key was not an accepted public key")
	}
	assertNotFixture(t, key)
	der, err := x509.MarshalPKIXPublicKey(&private.PublicKey)
	if err != nil {
		t.Fatal("could not encode the generated public key")
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal("could not encode the generated signing key")
	}
	privatePath := writeTestFile(t, privateTestDir(t), "generated signing key.pem",
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}))
	assertPrivateFile(t, privatePath)
	publicPath := writeTestFile(t, t.TempDir(), "generated public key.pem",
		pem.EncodeToMemory(&pem.Block{Type: publicLabel, Bytes: der}))
	return productionSigner{public: publicPath, private: privatePath, key: key}
}

// syntheticProductionKey writes a production-labelled public key that has no
// private half and is not a committed fixture.
func syntheticProductionKey(t *testing.T, offset int64) (string, trust.PublicKey) {
	t.Helper()
	release, err := trust.ParsePublicKey(fixturePublicKey(t, "release-1"))
	if err != nil {
		t.Fatal("could not interpret the fixture public key")
	}
	synthetic := &rsa.PublicKey{N: new(big.Int).Add(release.N, big.NewInt(offset)), E: 65537}
	key, err := trust.PublicKeyFromRSA(synthetic)
	if err != nil {
		t.Fatal("synthetic public key was not an accepted public key")
	}
	assertNotFixture(t, key)
	der, err := x509.MarshalPKIXPublicKey(synthetic)
	if err != nil {
		t.Fatal("could not encode the synthetic public-only SPKI")
	}
	path := writeTestFile(t, t.TempDir(), "synthetic public key.pem", pem.EncodeToMemory(&pem.Block{Type: publicLabel, Bytes: der}))
	return path, key
}

func assertNotFixture(t *testing.T, key trust.PublicKey) {
	t.Helper()
	for _, name := range []string{"root-a", "root-b", "release-1", "release-2", "revoked-1"} {
		if fixturePublicKey(t, name).KeyID == key.KeyID {
			t.Fatal("test key unexpectedly matched a committed fixture")
		}
	}
}

// writeRotationDoc writes an unsigned rotation from root sequence 1 to newRoot.
func writeRotationDoc(t *testing.T, newRoot trust.PublicKey) string {
	t.Helper()
	doc := trust.RootRotation{
		FormatVersion: 1, Critical: []string{}, Kind: kindRotation, RootSequence: 1, NewSequence: 2,
		IssuedAt: fixtureIssued, ExpiresAt: fixtureExpires, NewRoot: newRoot,
	}
	return writeTestFile(t, t.TempDir(), "rotation.json", marshalTestDoc(t, doc))
}

// writeDelegationDoc writes an unsigned delegation at sequences 1/1 that names keys.
func writeDelegationDoc(t *testing.T, keys ...trust.PublicKey) string {
	t.Helper()
	doc := testDelegation(t, 1, 1)
	doc.Keys = keys
	return writeTestFile(t, t.TempDir(), "delegation.json", marshalTestDoc(t, doc))
}

// refuseNamed is refuseFile with the row named in its fatal text.
func refuseNamed(t *testing.T, row string, args []string, out, reason string) {
	t.Helper()
	if err := quietRun(t, args); err == nil || err.Error() != reason {
		t.Fatalf("%s: expected refusal %s", row, reason)
	}
	assertAbsentWithMessage(t, out, row+": refusal left its output path")
}

func mustRunNamed(t *testing.T, row string, args []string) {
	t.Helper()
	if err := quietRun(t, args); err != nil {
		t.Fatalf("%s: expected success, got refusal %s", row, err)
	}
}

func assertExactOutput(t *testing.T, row, path string, want []byte) {
	t.Helper()
	assertPrivateFile(t, path)
	if !bytes.Equal(readTestFile(t, path), want) {
		t.Fatalf("%s: output differed from the exact expected bytes", row)
	}
}
