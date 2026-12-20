package main

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	kindRotation   = "root_rotation"
	kindDelegation = "delegation"
	kindComponent  = "component_set"

	publicLabel     = "PUBLIC KEY"
	testPublicLabel = "TEST-ONLY PUBLIC KEY"
	envelopeSuffix  = ".sig.json"
	pemLimit        = 16 << 10
	signatureSize   = 384
)

type labeledKey struct {
	key   trust.PublicKey
	label string
}

func readInput(path string, limit int, overflow error) (raw []byte, resultErr error) {
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return nil, errInputUnavailable
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, errInputUnavailable
	}
	defer func() {
		if err := file.Close(); err != nil && resultErr == nil {
			raw, resultErr = nil, errInputUnavailable
		}
	}()
	opened, err := file.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		return nil, errInputUnavailable
	}
	after, err := os.Lstat(path)
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(opened, after) {
		return nil, errInputUnavailable
	}
	raw, err = io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, errInputUnavailable
	}
	if len(raw) > limit {
		return nil, overflow
	}
	return raw, nil
}

func writeNew(path string, raw []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errOutputExists
	}
	n, writeErr := file.Write(raw)
	closeErr := file.Close()
	if writeErr != nil || n != len(raw) || closeErr != nil {
		return errOutputUnavailable
	}
	return nil
}

func readPublicKey(path string) (labeledKey, error) {
	raw, err := readInput(path, pemLimit, errInputBound)
	if err != nil {
		return labeledKey{}, err
	}
	raw = bytes.TrimSpace(raw)
	firstLine, body, _ := bytes.Cut(raw, []byte("\n"))
	switch string(bytes.TrimRight(firstLine, " \t\r")) {
	case "-----BEGIN PUBLIC KEY-----", "-----BEGIN TEST-ONLY PUBLIC KEY-----":
	default:
		return labeledKey{}, trust.ReasonInvalidKey
	}
	// pem.Decode may skip a malformed block and find another BEGIN line.
	if bytes.HasPrefix(body, []byte("-----BEGIN ")) || bytes.Contains(body, []byte("\n-----BEGIN ")) {
		return labeledKey{}, trust.ReasonInvalidKey
	}
	block, rest := pem.Decode(raw)
	if block == nil || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return labeledKey{}, trust.ReasonInvalidKey
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	key, ok := parsed.(*rsa.PublicKey)
	if err != nil || !ok {
		return labeledKey{}, trust.ReasonInvalidKey
	}
	canonical, err := x509.MarshalPKIXPublicKey(key)
	if err != nil || !bytes.Equal(block.Bytes, canonical) {
		return labeledKey{}, trust.ReasonInvalidKey
	}
	trusted, err := trust.PublicKeyFromRSA(key)
	if err != nil {
		return labeledKey{}, err
	}
	return labeledKey{key: trusted, label: block.Type}, nil
}

func readPublicKeys(paths []string) ([]labeledKey, error) {
	keys := make([]labeledKey, 0, len(paths))
	for _, path := range paths {
		key, err := readPublicKey(path)
		if err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, nil
}

func indexKeys(keys []labeledKey) (map[string]trust.PublicKey, bool) {
	index := make(map[string]trust.PublicKey, len(keys))
	for _, key := range keys {
		if _, exists := index[key.key.KeyID]; exists {
			return nil, false
		}
		index[key.key.KeyID] = key.key
	}
	return index, true
}

func labelsMatch(keys []labeledKey, label string) bool {
	return !slices.ContainsFunc(keys, func(key labeledKey) bool { return key.label != label })
}

func sequence(value string) (uint64, error) {
	n, err := strconv.ParseUint(value, 10, 64)
	if err != nil || n == 0 || strconv.FormatUint(n, 10) != value {
		return 0, trust.ReasonSequence
	}
	return n, nil
}

func buildDocument(args []string, kind string) error {
	single := []string{"out", "root-sequence", "issued-at", "expires-at"}
	repeated := []string{"root", "critical"}
	required := []string{"out", "root-sequence", "issued-at", "expires-at", "root"}
	if kind == kindRotation {
		single = append(single, "new-root")
		required = append(required, "new-root")
	} else {
		single = append(single, "delegation-sequence")
		repeated = append(repeated, "release-key", "revoked-key-id")
		required = append(required, "delegation-sequence", "release-key")
	}
	o, err := parseFlags(kind, args, single, repeated, required)
	if err != nil {
		return err
	}
	roots, err := readPublicKeys(o["root"])
	if err != nil {
		return err
	}
	keyPaths := o["release-key"]
	if kind == kindRotation {
		keyPaths = o["new-root"]
	}
	keys, err := readPublicKeys(keyPaths)
	if err != nil {
		return err
	}
	rootIndex, distinctRoots := indexKeys(roots)
	if _, distinctKeys := indexKeys(keys); !distinctRoots || !distinctKeys {
		return trust.ReasonInvalidKey
	}
	label := roots[0].label
	if !labelsMatch(roots, label) || !labelsMatch(keys, label) {
		return errLabelMismatch
	}
	var raw []byte
	if kind == kindRotation {
		if roots[0].key.KeyID == keys[0].key.KeyID {
			return trust.ReasonSequence
		}
		raw, err = rotationDocument(o, keys[0].key)
	} else {
		for _, key := range keys {
			if _, isRoot := rootIndex[key.key.KeyID]; isRoot {
				return trust.ReasonWrongSigner
			}
		}
		// Fixture release keys keep their refusal ahead of the sequence checks.
		if label == publicLabel {
			for _, key := range keys {
				if isFixtureKey(key.key) {
					return errFixtureKey
				}
			}
		}
		raw, err = delegationDocument(o, keys)
	}
	if err != nil {
		return err
	}
	if err := refuseProductionFixture(label, publicKeys(roots), publicKeys(keys)); err != nil {
		return err
	}
	return writeNew(o.one("out"), raw)
}

// refuseProductionFixture refuses a production-labelled document when any key
// it was given or names is a committed rehearsal fixture. Callers run it after
// every other check, immediately before the document is written, so a command
// refused for another reason keeps that reason.
func refuseProductionFixture(label string, keySets ...[]trust.PublicKey) error {
	if label != publicLabel {
		return nil
	}
	for _, keys := range keySets {
		if slices.ContainsFunc(keys, isFixtureKey) {
			return errFixtureKey
		}
	}
	return nil
}

func rotationDocument(o options, key trust.PublicKey) ([]byte, error) {
	n, err := sequence(o.one("root-sequence"))
	if err != nil || n == math.MaxUint64 {
		return nil, trust.ReasonSequence
	}
	doc := trust.RootRotation{
		FormatVersion: 1, Critical: append([]string{}, o["critical"]...), Kind: kindRotation,
		RootSequence: n, NewSequence: n + 1,
		IssuedAt: o.one("issued-at"), ExpiresAt: o.one("expires-at"), NewRoot: key,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, trust.ReasonInvalidDocument
	}
	if _, err := trust.ParseRootRotation(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func delegationDocument(o options, keys []labeledKey) ([]byte, error) {
	root, err := sequence(o.one("root-sequence"))
	if err != nil {
		return nil, err
	}
	delegation, err := sequence(o.one("delegation-sequence"))
	if err != nil {
		return nil, err
	}
	doc := trust.Delegation{
		FormatVersion: 1, Critical: append([]string{}, o["critical"]...), Kind: kindDelegation,
		RootSequence: root, DelegationSequence: delegation,
		IssuedAt: o.one("issued-at"), ExpiresAt: o.one("expires-at"),
		Keys: publicKeys(keys), RevokedKeyIDs: append([]string{}, o["revoked-key-id"]...),
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, trust.ReasonInvalidDocument
	}
	if _, err := trust.ParseDelegation(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func publicKeys(keys []labeledKey) []trust.PublicKey {
	public := make([]trust.PublicKey, 0, len(keys))
	for _, key := range keys {
		public = append(public, key.key)
	}
	return public
}

func isFixtureKey(key trust.PublicKey) bool {
	var digest [32]byte
	n, err := hex.Decode(digest[:], []byte(key.KeyID))
	if err != nil || n != len(digest) {
		return false
	}
	_, found := fixtureKeyIDs[digest]
	return found
}

// These public SPKI digests identify the committed rehearsal fixtures.
var fixtureKeyIDs = map[[32]byte]struct{}{
	{0x67, 0xfb, 0x19, 0x6d, 0x0f, 0x7b, 0x25, 0xad, 0x22, 0xd9, 0x01, 0x63, 0x30, 0xbc, 0xaf, 0x53, 0x8f, 0xa8, 0xc3, 0x4d, 0xff, 0x29, 0x22, 0x08, 0xce, 0x7c, 0x7a, 0x03, 0xba, 0x43, 0x73, 0x5c}: {},
	{0xe6, 0xed, 0xbb, 0x23, 0x41, 0x7b, 0xe7, 0xfa, 0x0a, 0xcb, 0x20, 0x6b, 0x07, 0x43, 0xe9, 0x20, 0xce, 0x39, 0xeb, 0x93, 0x4d, 0x43, 0x8b, 0x49, 0x96, 0xe6, 0x86, 0xe8, 0xba, 0x5a, 0x80, 0x3d}: {},
	{0x57, 0xb9, 0x7d, 0xaf, 0xb8, 0x0a, 0x61, 0xbd, 0xcb, 0x15, 0x31, 0x51, 0xf8, 0x65, 0xb4, 0x0e, 0x5a, 0xb8, 0xb8, 0xd2, 0x27, 0xd3, 0xb0, 0x82, 0x93, 0x6c, 0xc9, 0xe1, 0x01, 0x89, 0x10, 0xdf}: {},
	{0x78, 0xf0, 0xb6, 0x82, 0x01, 0x0a, 0x64, 0x73, 0x8b, 0x5e, 0xa4, 0x52, 0xb4, 0xc2, 0x31, 0x7b, 0x58, 0x9e, 0x97, 0xfb, 0x1f, 0xdf, 0xb9, 0x67, 0xa4, 0x3f, 0xa7, 0xb0, 0x54, 0xa4, 0x4c, 0x84}: {},
	{0x15, 0x9f, 0xa7, 0x08, 0xa0, 0xd0, 0xa2, 0x3d, 0xc9, 0x47, 0xcf, 0x9e, 0xe8, 0xe0, 0xe8, 0x0e, 0xfa, 0x05, 0x16, 0xc4, 0xdd, 0xfe, 0xaa, 0xa9, 0x83, 0x9e, 0x7b, 0x43, 0x8a, 0x95, 0x05, 0x66}: {},
}

func assemble(args []string) error {
	o, err := parseFlags("assemble", args,
		[]string{"kind", "in", "out", "delegation"}, []string{"public-key", "signature"},
		[]string{"kind", "in", "out"})
	if err != nil {
		return err
	}
	kind := o.one("kind")
	delegationPath := o.one("delegation")
	if kind != kindComponent && delegationPath != "" {
		return errInvalidArguments
	}
	limit, count := trust.MaxAuthorityBytes, 1
	switch kind {
	case kindComponent:
		limit = trust.MaxComponentSetBytes
	case kindDelegation:
	case kindRotation:
		count = 2
	default:
		return trust.ReasonWrongKind
	}
	if o.one("out") != o.one("in")+envelopeSuffix {
		return errInvalidArguments
	}
	if len(o["public-key"]) != count || len(o["signature"]) != count {
		return trust.ReasonSignatureCount
	}
	keys, err := readPublicKeys(o["public-key"])
	if err != nil {
		return err
	}
	if _, distinct := indexKeys(keys); !distinct {
		return trust.ReasonSignatureCount
	}
	if !labelsMatch(keys, keys[0].label) {
		return errLabelMismatch
	}
	if kind == kindComponent && keys[0].label == publicLabel && delegationPath == "" {
		return errInvalidArguments
	}
	doc, err := readInput(o.one("in"), limit, trust.ReasonDocumentTooLarge)
	if err != nil {
		return err
	}
	envelope, err := assembleEnvelope(doc, kind, keys, o["signature"])
	if err != nil {
		return err
	}
	named, err := checkSignedDocument(doc, kind, keys, delegationPath)
	if err != nil {
		return err
	}
	if err := refuseProductionFixture(keys[0].label, publicKeys(keys), named); err != nil {
		return err
	}
	return writeNew(o.one("out"), envelope)
}

func assembleEnvelope(doc []byte, kind string, keys []labeledKey, paths []string) ([]byte, error) {
	signatures := make([]trust.Signature, 0, len(keys))
	for i, path := range paths {
		raw, err := readInput(path, signatureSize, trust.ReasonSignatureLength)
		if err != nil {
			return nil, err
		}
		if len(raw) != signatureSize {
			return nil, trust.ReasonSignatureLength
		}
		signatures = append(signatures, trust.Signature{
			KeyID: keys[i].key.KeyID, Signature: base64.StdEncoding.EncodeToString(raw),
		})
	}
	raw, err := json.Marshal(trust.Envelope{
		FormatVersion: 1, Kind: kind, Algorithm: trust.Algorithm, Signatures: signatures,
	})
	if err != nil {
		return nil, trust.ReasonInvalidDocument
	}
	envelope, err := trust.ParseEnvelope(raw)
	if err != nil {
		return nil, err
	}
	for i, signature := range envelope.Signatures {
		if err := trust.VerifySignature(doc, keys[i].key, signature); err != nil {
			return nil, err
		}
	}
	return raw, nil
}

// checkSignedDocument returns all named keys for the production fixture check,
// including keys in a component set's supplied delegation.
func checkSignedDocument(doc []byte, kind string, keys []labeledKey, delegationPath string) ([]trust.PublicKey, error) {
	if err := trust.StrictProfile(doc); err != nil {
		return nil, err
	}
	// A different document kind can have a different schema. Check only the
	// exact kind member here, then apply the parser selected by the caller.
	var members map[string]json.RawMessage
	if err := json.Unmarshal(doc, &members); err != nil {
		return nil, trust.ReasonInvalidJSON
	}
	var declared string
	if err := json.Unmarshal(members["kind"], &declared); err == nil && declared != "" && declared != kind {
		return nil, trust.ReasonWrongKind
	}
	switch kind {
	case kindRotation:
		rotation, err := trust.ParseRootRotation(doc)
		if err != nil {
			return nil, err
		}
		if rotation.NewRoot != keys[0].key && rotation.NewRoot != keys[1].key {
			return nil, trust.ReasonWrongSigner
		}
		return []trust.PublicKey{rotation.NewRoot}, nil
	case kindDelegation:
		delegation, err := trust.ParseDelegation(doc)
		if err != nil {
			return nil, err
		}
		if slices.Contains(delegation.Keys, keys[0].key) {
			return nil, trust.ReasonWrongSigner
		}
		return delegation.Keys, nil
	case kindComponent:
		set, err := trust.ParseComponentSet(doc)
		if err != nil || delegationPath == "" {
			return nil, err
		}
		return checkComponentDelegation(delegationPath, set, keys[0].key)
	}
	return nil, nil
}

// This operator check does not authenticate the delegation. The verifier
// must still check its envelope against the trusted root.
func checkComponentDelegation(path string, set trust.ComponentSet, signer trust.PublicKey) ([]trust.PublicKey, error) {
	raw, err := readInput(path, trust.MaxAuthorityBytes, trust.ReasonDocumentTooLarge)
	if err != nil {
		return nil, err
	}
	d, err := trust.ParseDelegation(raw)
	if err != nil {
		return nil, err
	}
	if slices.Contains(d.RevokedKeyIDs, signer.KeyID) {
		return nil, trust.ReasonRevokedKey
	}
	if !slices.Contains(d.Keys, signer) {
		return nil, trust.ReasonUnknownKey
	}
	if set.RootSequence != d.RootSequence || set.DelegationSequence != d.DelegationSequence {
		return nil, trust.ReasonSequence
	}
	// Both strict parsers require UTC timestamps at whole-second precision.
	if set.IssuedAt < d.IssuedAt || set.ExpiresAt > d.ExpiresAt {
		return nil, trust.ReasonInvalidDocument
	}
	return d.Keys, nil
}

func verifyRootDocument(args []string, out io.Writer) error {
	o, err := parseFlags("verify-root-document", args,
		[]string{"kind", "in", "now", "expect-new-root"}, []string{"root", "rotation", "expect-key"},
		[]string{"kind", "in", "now", "root"})
	if err != nil {
		return err
	}
	kind := o.one("kind")
	expectPaths := o["expect-key"]
	switch kind {
	case kindDelegation:
		if len(expectPaths) == 0 || o.one("expect-new-root") != "" {
			return errInvalidArguments
		}
	case kindRotation:
		if len(expectPaths) != 0 || o.one("expect-new-root") == "" {
			return errInvalidArguments
		}
		expectPaths = o["expect-new-root"]
	default:
		return trust.ReasonWrongKind
	}
	if len(o["rotation"]) > 32 {
		return errInvalidArguments
	}
	now, err := time.Parse(time.RFC3339, o.one("now"))
	if err != nil || now.UTC().Format("2006-01-02T15:04:05Z") != o.one("now") {
		return errInvalidClock
	}
	roots, err := readPublicKeys(o["root"])
	if err != nil {
		return err
	}
	expected, err := readPublicKeys(expectPaths)
	if err != nil {
		return err
	}
	_, distinctRoots := indexKeys(roots)
	expectIndex, distinctExpected := indexKeys(expected)
	if !distinctRoots || !distinctExpected {
		return trust.ReasonInvalidKey
	}

	// The verifier starts empty and uses root sequence 1 until it authenticates
	// a starting root. Starting roots remain candidates until that selection.
	verifier := trust.NewVerifier(trust.Options{
		Roots: publicKeys(roots), State: trust.NewMemoryState(),
		Clock: trust.Clock{Now: now, Trusted: true},
	})
	for _, path := range o["rotation"] {
		doc, envelope, err := readAuthorityDocument(path)
		if err != nil {
			return err
		}
		prior := verifier.VerifyRotation(doc, envelope)
		if !prior.Accepted {
			return writeOutcome(out, prior)
		}
	}
	doc, envelope, err := readAuthorityDocument(o.one("in"))
	if err != nil {
		return err
	}
	var outcome trust.Outcome
	if kind == kindRotation {
		outcome = verifier.VerifyRotation(doc, envelope)
	} else {
		outcome = verifier.VerifyDelegation(doc, envelope)
	}
	if outcome.Accepted {
		if err := checkExpectation(doc, kind, expectIndex); err != nil {
			outcome.Accepted = false
			outcome.Reason = trust.Reason(err.Error())
		}
	}
	return writeOutcome(out, outcome)
}

func readAuthorityDocument(path string) ([]byte, []byte, error) {
	doc, err := readInput(path, trust.MaxAuthorityBytes, trust.ReasonDocumentTooLarge)
	if err != nil {
		return nil, nil, err
	}
	envelope, err := readInput(path+envelopeSuffix, trust.MaxEnvelopeBytes, trust.ReasonEnvelopeTooLarge)
	if err != nil {
		return nil, nil, err
	}
	return doc, envelope, nil
}

func checkExpectation(doc []byte, kind string, expected map[string]trust.PublicKey) error {
	var actual []trust.PublicKey
	if kind == kindRotation {
		rotation, err := trust.ParseRootRotation(doc)
		if err != nil {
			return err
		}
		actual = []trust.PublicKey{rotation.NewRoot}
	} else {
		delegation, err := trust.ParseDelegation(doc)
		if err != nil {
			return err
		}
		actual = delegation.Keys
	}
	if len(actual) != len(expected) {
		return errExpectation
	}
	for _, key := range actual {
		if expected[key.KeyID] != key {
			return errExpectation
		}
	}
	return nil
}

func writeOutcome(w io.Writer, outcome trust.Outcome) error {
	projection := struct {
		Accepted  bool            `json:"accepted"`
		Reason    trust.Reason    `json:"reason"`
		Freshness trust.Freshness `json:"freshness"`
	}{outcome.Accepted, outcome.Reason, outcome.Freshness}
	raw, err := json.Marshal(projection)
	if err != nil {
		return errOutputUnavailable
	}
	raw = append(raw, '\n')
	if n, err := w.Write(raw); err != nil || n != len(raw) {
		return errOutputUnavailable
	}
	if !outcome.Accepted {
		return outcome.Reason
	}
	return nil
}
