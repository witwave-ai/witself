package main

import (
	"bytes"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

// Each invocation gets its own output path even when cases reuse the same
// external signature over the positive-base bytes.
func componentAssemblyArgs(t *testing.T, public, signature string) (string, []string) {
	t.Helper()
	doc := copyVectorDocument(t, "positive-base")
	return doc, assembleArgs(kindComponent, doc, []string{public}, []string{signature})
}

func TestComponentDelegation(t *testing.T) {
	openssl := requireOpenSSL(t)
	base := copyVectorDocument(t, "positive-base")
	_, other := syntheticProductionKey(t, 2)

	// Keep the signed set fixed. Vary just the parent, including a one-second
	// step to either side of each endpoint of the set's validity interval.
	check := func(t *testing.T, public, signature string, signer trust.PublicKey) {
		t.Helper()
		for _, tc := range []struct {
			name   string
			change func(*trust.Delegation)
			reason string
		}{
			{"equal", func(*trust.Delegation) {}, ""},
			{"issued_inside", func(d *trust.Delegation) { d.IssuedAt = "2025-12-31T23:59:59Z" }, ""},
			{"issued_early", func(d *trust.Delegation) { d.IssuedAt = "2026-01-01T00:00:01Z" }, "invalid_document"},
			{"expires_inside", func(d *trust.Delegation) { d.ExpiresAt = "2030-01-01T00:00:01Z" }, ""},
			{"expires_late", func(d *trust.Delegation) { d.ExpiresAt = "2029-12-31T23:59:59Z" }, "invalid_document"},
			{"root_sequence", func(d *trust.Delegation) { d.RootSequence++ }, "sequence_invalid"},
			{"delegation_sequence", func(d *trust.Delegation) { d.DelegationSequence++ }, "sequence_invalid"},
			{"unknown", func(d *trust.Delegation) { d.Keys = d.Keys[:1] }, "unknown_key"},
			{"revoked", func(d *trust.Delegation) { d.RevokedKeyIDs = []string{signer.KeyID} }, "revoked_key"},
			{"strict", func(d *trust.Delegation) { d.Critical = []string{"unsupported"} }, "unknown_critical"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				d := testDelegation(t, 1, 1)
				d.Keys = []trust.PublicKey{other, signer}
				d.RevokedKeyIDs = []string{other.KeyID}
				tc.change(&d)
				raw := marshalTestDoc(t, d)
				dir := t.TempDir()
				parent := writeTestFile(t, dir, "unsigned delegation.json", raw)
				doc, args := componentAssemblyArgs(t, public, signature)
				args = append(args, "--delegation", parent)
				before := snapshotRegularFile(t, parent, "missing delegation input")
				if tc.reason == "" {
					mustRunQuiet(t, args)
					assertPrivateFile(t, doc+envelopeSuffix)
				} else {
					refuseFile(t, args, doc+envelopeSuffix, tc.reason)
					// A refusal must also leave an existing envelope alone.
					sentinel := []byte("previous envelope")
					out := writeTestFile(t, filepath.Dir(doc), filepath.Base(doc)+envelopeSuffix, sentinel)
					prior := snapshotRegularFile(t, out, "missing sentinel")
					verifyNoOutput(t, args, tc.reason)
					assertPreserved(t, out, sentinel, prior)
				}
				assertPreserved(t, parent, raw, before)
				assertAbsent(t, parent+envelopeSuffix)
			})
		}
	}

	t.Run("test", func(t *testing.T) {
		check(t, publicFixture("release-1"), openssl.sign(base, "release-1"), fixturePublicKey(t, "release-1"))
	})
	t.Run("public", func(t *testing.T) {
		signer := generateProductionSigner(t)
		check(t, signer.public, openssl.signWithKey(base, signer.private), signer.key)
	})
}

func TestComponentProductionAssembly(t *testing.T) {
	openssl := requireOpenSSL(t)
	signer := generateProductionSigner(t)
	base := copyVectorDocument(t, "positive-base")
	sig := openssl.signWithKey(base, signer.private)
	parent := writeDelegationDoc(t, signer.key)

	t.Run("required", func(t *testing.T) {
		doc, args := componentAssemblyArgs(t, signer.public, sig)
		refuseFile(t, args, doc+envelopeSuffix, "invalid_arguments")
	})
	t.Run("corrupt_signature", func(t *testing.T) {
		doc, bad := componentAssemblyArgs(t, signer.public, corruptTestSignature(t, sig))
		refuseFile(t, append(bad, "--delegation", parent), doc+envelopeSuffix, "signature_invalid")
	})
	t.Run("fixture_signer", func(t *testing.T) {
		key := relabelPublic(t, "release-1", publicLabel)
		d := writeDelegationDoc(t, fixturePublicKey(t, "release-1"))
		doc, fixture := componentAssemblyArgs(t, key, openssl.sign(base, "release-1"))
		refuseFile(t, append(fixture, "--delegation", d), doc+envelopeSuffix, "fixture_key_forbidden")
	})
	t.Run("fixture_other_key", func(t *testing.T) {
		doc, args := componentAssemblyArgs(t, signer.public, sig)
		d := writeDelegationDoc(t, signer.key, fixturePublicKey(t, "root-b"))
		refuseFile(t, append(args, "--delegation", d), doc+envelopeSuffix, "fixture_key_forbidden")
	})
	t.Run("verify", func(t *testing.T) {
		// Assembly must work before the parent envelope is available.
		doc, args := componentAssemblyArgs(t, signer.public, sig)
		command := append(args, "--delegation", parent)
		mustRunQuiet(t, command)
		assertPrivateFile(t, doc+envelopeSuffix)
		root := generateProductionSigner(t)
		rootSig := openssl.signWithKey(parent, root.private)
		mustRunQuiet(t, assembleArgs(kindDelegation, parent, []string{root.public}, []string{rootSig}))
		v := trust.NewVerifier(trust.Options{
			Roots: []trust.PublicKey{root.key}, State: trust.NewMemoryState(),
			Clock: trust.Clock{Now: time.Date(2026, 10, 27, 12, 0, 0, 0, time.UTC), Trusted: true},
		})
		requireTrustOutcome(t, applyTrust(t, v.VerifyDelegation, parent), true, trust.ReasonAccepted, trust.Fresh)
		requireTrustOutcome(t, applyTrust(t, v.VerifyComponentSet, doc), true, trust.ReasonAccepted, trust.Fresh)

		out := doc + envelopeSuffix
		before := snapshotRegularFile(t, out, "missing assembled envelope")
		raw := readTestFile(t, out)
		verifyNoOutput(t, command, "output_exists_or_unavailable")
		assertPreserved(t, out, raw, before)
	})
}

func TestComponentDelegationFlag(t *testing.T) {
	openssl := requireOpenSSL(t)
	dir := t.TempDir()
	sig := openssl.sign(copyVectorDocument(t, "positive-base"), "release-1")
	key := publicFixture("release-1")
	raw := marshalTestDoc(t, testDelegation(t, 1, 1, "release-1"))
	padded := append(raw, bytes.Repeat([]byte(" "), trust.MaxAuthorityBytes-len(raw))...)
	parent := writeTestFile(t, dir, "exact.json", padded)
	oversize := writeTestFile(t, dir, "large.json", append(padded, ' '))
	empty := writeTestFile(t, dir, "empty.json", nil)
	duplicate := writeTestFile(t, dir, "duplicate.json", bytes.Replace(raw, []byte("{"), []byte(`{"kind":"delegation",`), 1))
	for _, tc := range []struct {
		name, reason string
		tail         []string
	}{
		{"twice", "invalid_arguments", []string{"--delegation", parent, "--delegation", parent}},
		{"missing_value", "invalid_arguments", []string{"--delegation"}},
		{"empty_value", "invalid_arguments", []string{"--delegation", ""}},
		{"missing_file", "input_unavailable", []string{"--delegation", filepath.Join(dir, "absent")}},
		{"directory", "input_unavailable", []string{"--delegation", dir}},
		{"empty_file", "invalid_json", []string{"--delegation", empty}},
		{"oversize", "document_too_large", []string{"--delegation", oversize}},
		{"duplicate_key", "duplicate_key", []string{"--delegation", duplicate}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, args := componentAssemblyArgs(t, key, sig)
			refuseFile(t, append(args, tc.tail...), doc+envelopeSuffix, tc.reason)
		})
	}
	if runtime.GOOS != "windows" {
		t.Run("link", func(t *testing.T) {
			doc, args := componentAssemblyArgs(t, key, sig)
			link := filepath.Join(dir, "link")
			makeLink(t, parent, link)
			refuseFile(t, append(args, "--delegation", link), doc+envelopeSuffix, "input_unavailable")
		})
	}
	for _, tc := range []struct {
		kind, vector string
		names        []string
	}{
		{kindDelegation, "positive-delegation", []string{"root-a"}},
		{kindRotation, "positive-rotation", []string{"root-a", "root-b"}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			authority := copyVectorDocument(t, tc.vector)
			cmd := assembleArgs(tc.kind, authority, publicFixtures(tc.names...), openssl.signAll(authority, tc.names...))
			refuseFile(t, append(cmd, "--delegation", parent), authority+envelopeSuffix, "invalid_arguments")
		})
	}
	t.Run("exact_limit", func(t *testing.T) {
		doc, args := componentAssemblyArgs(t, key, sig)
		mustRunQuiet(t, append(args, "--delegation", parent))
		assertNewFile(t, doc+envelopeSuffix, adjacentFixture(t, "positive-base"))
	})
}
