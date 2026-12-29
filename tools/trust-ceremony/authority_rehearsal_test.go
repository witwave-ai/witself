package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/asn1"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

const (
	fixtureIssued  = "2026-01-01T00:00:00Z"
	fixtureExpires = "2030-01-01T00:00:00Z"
	fixtureNow     = "2026-10-27T12:00:00Z"
	fixtureBase    = "../../internal/localcell/trust/testdata/"
)

func TestAuthorityRehearsal(t *testing.T) {
	t.Run("continuous", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Log("NOT_RUN file_state_unavailable")
			return
		}
		openssl := requireOpenSSL(t)
		initial, oldSet, rotation, next, newSet := rehearsalChain(t, openssl)
		stateDir := privateTestDir(t)
		state := fileState(t, stateDir)
		v := rehearsalVerifier(t, state)
		requireTrustOutcome(t, applyTrust(t, v.VerifyDelegation, initial), true, trust.ReasonAccepted, trust.Fresh)
		requireTrustOutcome(t, applyTrust(t, v.AcceptForAcquisition, oldSet), true, trust.ReasonAccepted, trust.Fresh)

		v = rehearsalVerifier(t, fileState(t, stateDir))
		requireTrustOutcome(t, applyTrust(t, v.VerifyRotation, rotation), true, trust.ReasonAccepted, trust.Fresh)
		statePath := filepath.Join(stateDir, "trust-state.json")
		requireRefusal := func(apply func([]byte, []byte) trust.Outcome, path string, reason trust.Reason) {
			t.Helper()
			before := snapshotRegularFile(t, statePath, "could not inspect the persisted trust state")
			raw := readTestFile(t, statePath)
			requireTrustOutcome(t, applyTrust(t, apply, path), false, reason, trust.UnknownClock)
			assertPreserved(t, statePath, raw, before)
		}
		requireRefusal(v.VerifyDelegation, initial, trust.ReasonUnknownKey)
		requireRefusal(v.AcceptForAcquisition, oldSet, trust.ReasonUnknownKey)
		replayed := builtDelegation(t, openssl, "2", "1", fixtureExpires, "root-b", "root-a", "release-2")
		requireRefusal(v.VerifyDelegation, replayed, trust.ReasonReplay)
		requireTrustOutcome(t, applyTrust(t, v.VerifyDelegation, next), true, trust.ReasonAccepted, trust.Fresh)
		accepted := applyTrust(t, v.AcceptForAcquisition, newSet)
		requireTrustOutcome(t, accepted, true, trust.ReasonAccepted, trust.Fresh)
		if accepted.RootSequence != 2 || accepted.DelegationSequence != 2 || accepted.ReleaseSequence != 2 {
			t.Fatal("persisted Go rehearsal did not reach release 2/2/2")
		}
		assertNoRehearsalAuthority(t)
	})

	t.Run("fresh", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		_, _, rotation, next, newSet := rehearsalChain(t, openssl)
		v := rehearsalVerifier(t, trust.NewMemoryState())
		requireTrustOutcome(t, applyTrust(t, v.VerifyRotation, rotation), true, trust.ReasonAccepted, trust.Fresh)
		requireTrustOutcome(t, applyTrust(t, v.VerifyDelegation, next), true, trust.ReasonAccepted, trust.Fresh)
		accepted := applyTrust(t, v.AcceptForAcquisition, newSet)
		requireTrustOutcome(t, accepted, true, trust.ReasonAccepted, trust.Fresh)
		if accepted.RootSequence != 2 || accepted.DelegationSequence != 2 || accepted.ReleaseSequence != 2 {
			t.Fatal("fresh Go rehearsal did not reach release 2/2/2")
		}
		assertNoRehearsalAuthority(t)
	})

	t.Run("refusal_atomicity", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		a, b := publicFixture("root-a"), publicFixture("root-b")
		rotation := filepath.Join(t.TempDir(), "rotation.json")
		refuseFile(t, rotationArgs(rotation, relabelPublic(t, "root-b", publicLabel), a, b), rotation, "key_label_mismatch")
		mustRunQuiet(t, rotationArgs(rotation, b, a, b))
		names := []string{"root-a", "root-b"}
		signatures := openssl.signAll(rotation, names...)
		bad := []string{signatures[0], corruptTestSignature(t, signatures[1])}
		refuseFile(t, assembleArgs(kindRotation, rotation, publicFixtures(names...), bad), rotation+envelopeSuffix, "signature_invalid")
		mustRunQuiet(t, assembleArgs(kindRotation, rotation, publicFixtures(names...), signatures))

		state := trust.NewMemoryState()
		v := rehearsalVerifier(t, state)
		initial := builtDelegation(t, openssl, "1", "1", fixtureExpires, "root-a", "root-b", "release-1")
		requireTrustOutcome(t, applyTrust(t, v.VerifyDelegation, initial), true, trust.ReasonAccepted, trust.Fresh)
		before, err := state.Load()
		if err != nil {
			t.Fatal("could not snapshot the prepared trust state")
		}
		badRotation := copyWithCorruptEnvelope(t, rotation, 1)
		requireTrustOutcome(t, applyTrust(t, v.VerifyRotation, badRotation), false, trust.ReasonSignatureInvalid, trust.UnknownClock)
		after, err := state.Load()
		if err != nil || !reflect.DeepEqual(after, before) {
			t.Fatal("corrupt second signature changed the prepared trust state")
		}
		requireTrustOutcome(t, applyTrust(t, v.VerifyRotation, rotation), true, trust.ReasonAccepted, trust.Fresh)
		after, err = state.Load()
		if err != nil || after.RootSequence != 2 || after.Root != fixturePublicKey(t, "root-b") {
			t.Fatal("valid rotation did not advance the state after an atomic refusal")
		}
		assertNoRehearsalAuthority(t)
	})

	t.Run("bootstrap", func(t *testing.T) {
		openssl := requireOpenSSL(t)
		dir := t.TempDir()
		a, b := publicFixture("root-a"), publicFixture("root-b")
		initial := builtDelegation(t, openssl, "1", "1", "2027-02-01T00:00:00Z", "root-a", "root-b", "release-1")
		rotation := filepath.Join(dir, "rotation.json")
		args := replaceFlag(rotationArgs(rotation, b, a, b), "--expires-at", "2046-01-01T00:00:00Z")
		mustRunQuiet(t, args)
		assembleWithFixtures(t, openssl, kindRotation, rotation, "root-a", "root-b")
		next := builtDelegation(t, openssl, "2", "2", "2027-02-01T00:00:00Z", "root-b", "root-a", "release-2")
		v := rehearsalVerifier(t, trust.NewMemoryState())
		requireTrustOutcome(t, applyTrust(t, v.VerifyDelegation, initial), true, trust.ReasonAccepted, trust.Fresh)
		requireTrustOutcome(t, applyTrust(t, v.VerifyRotation, rotation), true, trust.ReasonAccepted, trust.Fresh)
		requireTrustOutcome(t, applyTrust(t, v.VerifyDelegation, next), true, trust.ReasonAccepted, trust.Fresh)
		assertNoRehearsalAuthority(t)
		if runtime.GOOS == "windows" {
			t.Log("NOT_RUN bash_bootstrap_unavailable")
			return
		}
		bashRehearsal(t, initial, rotation, next)
	})
}

func rehearsalChain(t *testing.T, openssl testOpenSSL) (initial, oldSet, rotation, next, newSet string) {
	t.Helper()
	initial = builtDelegation(t, openssl, "1", "1", fixtureExpires, "root-a", "root-b", "release-1")
	oldSet = builtComponent(t, openssl, 1, "v1.2.3", "release-1")
	rotation = filepath.Join(t.TempDir(), "rotation.json")
	a, b := publicFixture("root-a"), publicFixture("root-b")
	mustRunQuiet(t, rotationArgs(rotation, b, a, b))
	assembleWithFixtures(t, openssl, kindRotation, rotation, "root-a", "root-b")
	next = builtDelegation(t, openssl, "2", "2", fixtureExpires, "root-b", "root-a", "release-2")
	newSet = builtComponent(t, openssl, 2, "v1.2.4", "release-2")
	verify := verifyArgs(kindDelegation, next, a, publicFixture("release-2"))
	assertVerify(t, append(verify, "--rotation", rotation), true, "accepted", "fresh")
	return initial, oldSet, rotation, next, newSet
}

func builtComponent(t *testing.T, openssl testOpenSSL, sequence uint64, tag, signer string) string {
	t.Helper()
	doc, err := trust.ParseComponentSet(fixtureBytes(t, "positive-base"))
	if err != nil {
		t.Fatal("could not parse the base component fixture")
	}
	doc.RootSequence = sequence
	doc.DelegationSequence = sequence
	doc.ReleaseSequence = sequence
	doc.ReleaseTag = tag
	doc.IssuedAt = "2026-10-01T00:00:00Z"
	doc.ExpiresAt = "2027-01-01T00:00:00Z"
	path := writeTestFile(t, t.TempDir(), "component set.json", marshalTestDoc(t, doc))
	assembleWithFixtures(t, openssl, kindComponent, path, signer)
	return path
}

func builtDelegation(t *testing.T, openssl testOpenSSL, rootSequence, delegationSequence, expires, root, otherRoot, release string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "delegation.json")
	args := delegationArgs(path, publicFixtures(root, otherRoot), publicFixtures(release))
	args = replaceFlag(args, "--root-sequence", rootSequence)
	args = replaceFlag(args, "--delegation-sequence", delegationSequence)
	args = replaceFlag(args, "--expires-at", expires)
	mustRunQuiet(t, args)
	assembleWithFixtures(t, openssl, kindDelegation, path, root)
	return path
}

func privateTestDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal("could not create the private test directory")
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal("could not chmod the private test directory")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("expected a real test directory")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Fatal("private test directory did not have mode 0700")
	}
	return dir
}

func fileState(t *testing.T, dir string) *trust.FileState {
	t.Helper()
	info, err := os.Stat(dir)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("file-state directory was not private mode 0700")
	}
	state, err := trust.NewFileState(dir)
	if err != nil {
		t.Fatal("could not open a private file trust state")
	}
	return state
}

func rehearsalVerifier(t *testing.T, state trust.TrustState) *trust.Verifier {
	t.Helper()
	now, err := time.Parse(time.RFC3339, fixtureNow)
	if err != nil {
		t.Fatal("invalid fixed rehearsal clock")
	}
	return trust.NewVerifier(trust.Options{
		Roots: []trust.PublicKey{fixturePublicKey(t, "root-a")}, State: state,
		Clock: trust.Clock{Now: now, Trusted: true},
	})
}

func applyTrust(t *testing.T, apply func([]byte, []byte) trust.Outcome, path string) trust.Outcome {
	t.Helper()
	return apply(readTestFile(t, path), readTestFile(t, path+envelopeSuffix))
}

func requireTrustOutcome(t *testing.T, out trust.Outcome, accepted bool, reason trust.Reason, freshness trust.Freshness) {
	t.Helper()
	if out.Accepted != accepted || out.Reason != reason || out.Freshness != freshness {
		t.Fatalf("Go rehearsal outcome did not match accepted=%t reason=%s freshness=%s", accepted, reason, freshness)
	}
}

func assertNoRehearsalAuthority(t *testing.T) {
	t.Helper()
	roots := trust.ProductionRoots()
	if len(roots) != 1 {
		t.Fatal("this build must hold exactly one production root")
	}
	for _, name := range []string{"root-a", "root-b", "release-1", "release-2", "revoked-1"} {
		if roots[0].KeyID == fixturePublicKey(t, name).KeyID {
			t.Fatal("a rehearsal key has production authority")
		}
	}
}

func bashRehearsal(t *testing.T, initial, rotation, next string) {
	t.Helper()
	bash, err := exec.LookPath("bash")
	if err != nil {
		if runtime.GOOS == "linux" || os.Getenv("WITSELF_TEST_REQUIRE_BOOTSTRAP_PARITY") == "1" {
			t.Fatal("bash_required_unavailable")
		}
		t.Log("NOT_RUN bash_unavailable")
		t.SkipNow()
	}
	install, err := filepath.Abs("../../install.sh")
	if err != nil {
		t.Fatal("could not resolve the checkout bootstrap library")
	}
	root, err := filepath.Abs(publicFixture("root-a"))
	if err != nil {
		t.Fatal("could not resolve the explicit bootstrap root fixture")
	}
	work := t.TempDir()
	stateDir := privateTestDir(t)
	info, err := os.Stat(stateDir)
	if err != nil || info.Mode().Perm() != 0700 {
		t.Fatal("bootstrap state directory was not private mode 0700")
	}
	const script = `
umask 077
WS_BOOTSTRAP_LIBRARY=1 source "$1" || exit 20
WS_CS_NOW=$2
WS_UNTRUSTED_CLOCK=0
WS_CS_ALLOW_ROLLBACK=0
WS_CS_TAG=
WS_CS_OS=
WS_CS_ARCH=
ws_cs_init "$3" "$4" >init.out || exit 21
ws_cs_apply "$3" delegation "$5" "$5.sig.json" >initial.out || exit 22
ws_cs_apply "$3" root_rotation "$6" "$6.sig.json" >rotation.out || exit 23
ws_cs_apply "$3" delegation "$7" "$7.sig.json" >next.out || exit 24
`
	cmd := exec.Command(bash, "--noprofile", "--norc", "-c", script, "trust-rehearsal",
		install, fixtureNow, stateDir, root, initial, rotation, next)
	cmd.Dir = work
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + work, "TMPDIR=" + work}
	if err := cmd.Run(); err != nil {
		var status *exec.ExitError
		if errors.As(err, &status) {
			t.Fatalf("bootstrap child failed with exit %d", status.ExitCode())
		}
		t.Fatal("bootstrap child could not start")
	}
	if len(readTestFile(t, filepath.Join(work, "init.out"))) != 0 {
		t.Fatal("bootstrap init produced stdout")
	}
	for _, name := range []string{"initial.out", "rotation.out", "next.out"} {
		if !bytes.Equal(readTestFile(t, filepath.Join(work, name)), []byte("accepted\n")) {
			t.Fatal("bootstrap apply did not emit exactly accepted and one LF")
		}
	}
	t.Log("bootstrap: init and all three applies exited 0; each apply emitted accepted LF")
}

type testOpenSSL struct {
	t    *testing.T
	bin  string
	work string
	conf string
}

func requireOpenSSL(t *testing.T) testOpenSSL {
	t.Helper()
	bin, err := exec.LookPath("openssl")
	if err != nil {
		if os.Getenv("WITSELF_TEST_REQUIRE_OPENSSL") == "1" {
			t.Fatal("openssl_required_unavailable")
		}
		t.Log("NOT_RUN openssl_unavailable")
		t.SkipNow()
	}
	work := t.TempDir()
	conf := writeTestFile(t, work, "empty openssl.cnf", nil)
	return testOpenSSL{t: t, bin: bin, work: work, conf: conf}
}

func (o testOpenSSL) run(args ...string) {
	o.t.Helper()
	cmd := exec.Command(o.bin, args...)
	cmd.Dir = o.work
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + o.work,
		"TMPDIR=" + o.work, "TMP=" + o.work, "TEMP=" + o.work, "OPENSSL_CONF=" + o.conf}
	if runtime.GOOS == "windows" {
		cmd.Env = append(cmd.Env, "SYSTEMROOT="+os.Getenv("SYSTEMROOT"))
	}
	if err := cmd.Run(); err != nil {
		o.t.Fatal("OpenSSL fixture operation failed")
	}
}

func (o testOpenSSL) fixtureSigningCopy(name string) string {
	o.t.Helper()
	path := filepath.Join(fixtureBase, "keys", "TEST-ONLY-"+name+".private.pem")
	raw := readTestFile(o.t, path)
	begin := []byte("-----BEGIN TEST-ONLY PRIVATE KEY-----")
	end := []byte("-----END TEST-ONLY PRIVATE KEY-----")
	if !bytes.HasPrefix(raw, begin) || !bytes.HasSuffix(bytes.TrimSpace(raw), end) {
		o.t.Fatal("signing fixture did not have the committed test-only label")
	}
	raw = bytes.Replace(raw, begin, []byte("-----BEGIN PRIVATE KEY-----"), 1)
	raw = bytes.Replace(raw, end, []byte("-----END PRIVATE KEY-----"), 1)
	path = writeTestFile(o.t, privateTestDir(o.t), "software fixture.pem", raw)
	assertPrivateFile(o.t, path)
	o.t.Cleanup(func() {
		if err := os.Remove(path); err != nil {
			o.t.Error("could not remove the temporary signing fixture")
		}
	})
	return path
}

func (o testOpenSSL) sign(doc, name string) string {
	o.t.Helper()
	return o.signWithKey(doc, o.fixtureSigningCopy(name))
}

// signWithKey signs with a private key file that the test wrote below its
// temporary directory, as sign does with a committed fixture.
func (o testOpenSSL) signWithKey(doc, key string) string {
	o.t.Helper()
	path := filepath.Join(o.t.TempDir(), "external signature.raw")
	o.run("dgst", "-sha256", "-sign", key, "-out", path, doc)
	if len(readTestFile(o.t, path)) != 384 {
		o.t.Fatal("OpenSSL did not produce a full-size ordinary signature")
	}
	return path
}

func (o testOpenSSL) bareDigest(doc, name string) string {
	o.t.Helper()
	dir := o.t.TempDir()
	digest := sha256.Sum256(readTestFile(o.t, doc))
	input := writeTestFile(o.t, dir, "bare digest.raw", digest[:])
	key := o.fixtureSigningCopy(name)
	path := filepath.Join(dir, "bare signature.raw")
	o.run("pkeyutl", "-sign", "-inkey", key, "-pkeyopt", "rsa_padding_mode:pkcs1", "-in", input, "-out", path)
	if len(readTestFile(o.t, path)) != 384 {
		o.t.Fatal("OpenSSL did not produce a full-size bare digest signature")
	}
	return path
}

func (o testOpenSSL) signAll(doc string, names ...string) []string {
	o.t.Helper()
	paths := make([]string, 0, len(names))
	for _, name := range names {
		paths = append(paths, o.sign(doc, name))
	}
	return paths
}

func (o testOpenSSL) writeEnvelope(doc, kind string, names ...string) {
	o.t.Helper()
	signatures := make([]trust.Signature, 0, len(names))
	for _, name := range names {
		raw := readTestFile(o.t, o.sign(doc, name))
		signatures = append(signatures, trust.Signature{
			KeyID: fixturePublicKey(o.t, name).KeyID, Signature: base64.StdEncoding.EncodeToString(raw),
		})
	}
	envelope := trust.Envelope{FormatVersion: 1, Kind: kind, Algorithm: trust.Algorithm, Signatures: signatures}
	writeTestFile(o.t, filepath.Dir(doc), filepath.Base(doc)+envelopeSuffix, marshalEnvelope(o.t, envelope))
}

func corruptTestSignature(t *testing.T, valid string) string {
	t.Helper()
	raw := readTestFile(t, valid)
	if len(raw) != 384 {
		t.Fatal("corruption control did not start with a full-size signature")
	}
	raw[len(raw)-1] ^= 1
	return writeTestFile(t, t.TempDir(), "corrupt signature.raw", raw)
}

func copyWithCorruptEnvelope(t *testing.T, path string, ordinal int) string {
	t.Helper()
	raw := readTestFile(t, path)
	envelope, err := trust.ParseEnvelope(readTestFile(t, path+envelopeSuffix))
	if err != nil || ordinal >= len(envelope.Signatures) {
		t.Fatal("could not read the signature corruption control envelope")
	}
	signature, err := base64.StdEncoding.DecodeString(envelope.Signatures[ordinal].Signature)
	if err != nil || len(signature) != 384 {
		t.Fatal("corruption control did not start with a full-size signature")
	}
	signature[len(signature)-1] ^= 1
	envelope.Signatures[ordinal].Signature = base64.StdEncoding.EncodeToString(signature)
	dir := t.TempDir()
	path = writeTestFile(t, dir, "document.json", raw)
	writeTestFile(t, dir, "document.json"+envelopeSuffix, marshalEnvelope(t, envelope))
	return path
}

func marshalEnvelope(t *testing.T, envelope trust.Envelope) []byte {
	t.Helper()
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal("could not represent the test envelope")
	}
	return raw
}

func assertCorruptAssembly(t *testing.T, openssl testOpenSSL, ordinal int) {
	t.Helper()
	path := copyVectorDocument(t, "positive-rotation")
	names := []string{"root-a", "root-b"}
	signatures := openssl.signAll(path, names...)
	signatures[ordinal] = corruptTestSignature(t, signatures[ordinal])
	args := assembleArgs(kindRotation, path, publicFixtures(names...), signatures)
	refuseFile(t, args, path+envelopeSuffix, "signature_invalid")
}

func assertAssembledGolden(t *testing.T, openssl testOpenSSL, kind, fixture string, names ...string) {
	t.Helper()
	testDoc := copyVectorDocument(t, fixture)
	signatures := openssl.signAll(testDoc, names...)
	mustRunQuiet(t, assembleArgs(kind, testDoc, publicFixtures(names...), signatures))
	want := adjacentFixture(t, fixture)
	assertNewFile(t, testDoc+envelopeSuffix, want)
	publicDoc := copyVectorDocument(t, fixture)
	keys := make([]string, 0, len(names))
	for _, name := range names {
		keys = append(keys, relabelPublic(t, name, publicLabel))
	}
	// The same fixture signers under the production label are refused.
	refuseFile(t, assembleArgs(kind, publicDoc, keys, signatures), publicDoc+envelopeSuffix, "fixture_key_forbidden")
}

func signedVector(t *testing.T, openssl testOpenSSL, kind, vector string, names ...string) string {
	t.Helper()
	path := copyVectorDocument(t, vector)
	assembleWithFixtures(t, openssl, kind, path, names...)
	return path
}

func assembleWithFixtures(t *testing.T, openssl testOpenSSL, kind, path string, names ...string) {
	t.Helper()
	mustRunQuiet(t, assembleArgs(kind, path, publicFixtures(names...), openssl.signAll(path, names...)))
}

func publicFixture(name string) string {
	return filepath.Join(fixtureBase, "keys", "TEST-ONLY-"+name+".public.pem")
}

func publicFixtures(names ...string) []string {
	paths := make([]string, 0, len(names))
	for _, name := range names {
		paths = append(paths, publicFixture(name))
	}
	return paths
}

func fixturePublicKey(t *testing.T, name string) trust.PublicKey {
	t.Helper()
	dir := filepath.Join(fixtureBase, "keys")
	path := filepath.Join(dir, "TEST-ONLY-"+name+".public.pem")
	block, rest := pem.Decode(readTestFile(t, path))
	if block == nil || block.Type != testPublicLabel || len(rest) != 0 {
		t.Fatal("could not decode the committed public fixture")
	}
	digest := sha256.Sum256(block.Bytes)
	return trust.PublicKey{KeyID: fmt.Sprintf("%x", digest), SPKI: base64.StdEncoding.EncodeToString(block.Bytes)}
}

func relabelPublic(t *testing.T, name, label string) string {
	t.Helper()
	block, rest := pem.Decode(readTestFile(t, publicFixture(name)))
	if block == nil || block.Type != testPublicLabel || len(rest) != 0 {
		t.Fatal("could not relabel the committed public fixture")
	}
	block.Type = label
	return writeTestFile(t, t.TempDir(), "relabelled public key.pem", pem.EncodeToMemory(block))
}

func fixtureBytes(t *testing.T, name string) []byte {
	t.Helper()
	return readTestFile(t, filepath.Join(fixtureBase, "vectors", name+".json"))
}

func adjacentFixture(t *testing.T, name string) []byte {
	t.Helper()
	return readTestFile(t, filepath.Join(fixtureBase, "vectors", name+".json"+envelopeSuffix))
}

func copyVectorDocument(t *testing.T, name string) string {
	t.Helper()
	return writeTestFile(t, t.TempDir(), name+".json", fixtureBytes(t, name))
}

func replaceFixtureText(t *testing.T, raw []byte, old, replacement string) []byte {
	t.Helper()
	if bytes.Count(raw, []byte(old)) != 1 {
		t.Fatal("expected one exact match when deriving fixed document bytes")
	}
	return bytes.Replace(raw, []byte(old), []byte(replacement), 1)
}

func noncanonicalPEM(t *testing.T, fixture string) string {
	t.Helper()
	block, _ := pem.Decode(readTestFile(t, publicFixture(fixture)))
	if block == nil {
		t.Fatal("public fixture was not PEM")
	}
	var spki struct {
		Algorithm asn1.RawValue
		PublicKey asn1.BitString
	}
	rest, err := asn1.Unmarshal(block.Bytes, &spki)
	if err != nil || len(rest) != 0 {
		t.Fatal("public fixture could not be read as SPKI")
	}
	var inner asn1.RawValue
	rest, err = asn1.Unmarshal(spki.PublicKey.Bytes, &inner)
	if err != nil || len(rest) != 0 {
		t.Fatal("public fixture could not be read as RSA")
	}
	inner.FullBytes = nil
	inner.Bytes = append(inner.Bytes, 5, 0)
	encoded, err := asn1.Marshal(inner)
	if err != nil {
		t.Fatal("could not prepare noncanonical RSA sequence")
	}
	spki.PublicKey = asn1.BitString{Bytes: encoded, BitLength: len(encoded) * 8}
	wrong, err := asn1.Marshal(spki)
	if err != nil {
		t.Fatal("could not prepare noncanonical SPKI")
	}
	parsed, err := x509.ParsePKIXPublicKey(wrong)
	if err != nil {
		t.Fatal("noncanonical SPKI did not reach the canonical comparison boundary")
	}
	roundTrip, err := x509.MarshalPKIXPublicKey(parsed)
	if err != nil || !bytes.Equal(roundTrip, block.Bytes) || bytes.Equal(roundTrip, wrong) {
		t.Fatal("noncanonical SPKI did not round-trip to the fixture public DER")
	}
	return writeTestFile(t, t.TempDir(), "noncanonical.pem", pem.EncodeToMemory(&pem.Block{Type: block.Type, Bytes: wrong}))
}

func revocationIDs(count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = fmt.Sprintf("%064x", i+1)
	}
	return ids
}

func withRevocations(args, ids []string) []string {
	for _, id := range ids {
		args = append(args, "--revoked-key-id", id)
	}
	return args
}

func testDelegation(t *testing.T, root, delegation uint64, releases ...string) trust.Delegation {
	t.Helper()
	keys := make([]trust.PublicKey, 0, len(releases))
	for _, r := range releases {
		keys = append(keys, fixturePublicKey(t, r))
	}
	return trust.Delegation{
		FormatVersion: 1, Kind: kindDelegation, Critical: []string{},
		RootSequence: root, DelegationSequence: delegation, IssuedAt: fixtureIssued, ExpiresAt: fixtureExpires,
		Keys: keys, RevokedKeyIDs: []string{},
	}
}

func marshalTestDoc(t *testing.T, doc any) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal("could not represent test document")
	}
	return raw
}

func rotationArgs(out, newRoot string, roots ...string) []string {
	args := []string{"build-rotation", "--out", out, "--new-root", newRoot,
		"--root-sequence", "1", "--issued-at", fixtureIssued, "--expires-at", fixtureExpires}
	for _, root := range roots {
		args = append(args, "--root", root)
	}
	return args
}

func delegationArgs(out string, roots, releases []string) []string {
	args := []string{"build-delegation", "--out", out, "--root-sequence", "1",
		"--delegation-sequence", "1", "--issued-at", fixtureIssued, "--expires-at", fixtureExpires}
	for _, root := range roots {
		args = append(args, "--root", root)
	}
	for _, release := range releases {
		args = append(args, "--release-key", release)
	}
	return args
}

func assembleArgs(kind, doc string, keys, signatures []string) []string {
	args := []string{"assemble", "--kind", kind, "--in", doc, "--out", doc + envelopeSuffix}
	for _, key := range keys {
		args = append(args, "--public-key", key)
	}
	for _, path := range signatures {
		args = append(args, "--signature", path)
	}
	return args
}

func verifyArgs(kind, doc, root string, expected ...string) []string {
	args := []string{"verify-root-document", "--kind", kind, "--in", doc, "--root", root, "--now", fixtureNow}
	flag := "--expect-key"
	if kind == kindRotation {
		flag = "--expect-new-root"
	}
	for _, key := range expected {
		args = append(args, flag, key)
	}
	return args
}

func replaceFlag(args []string, flag, value string) []string {
	copyArgs := slices.Clone(args)
	for i := 1; i+1 < len(copyArgs); i += 2 {
		if copyArgs[i] == flag {
			copyArgs[i+1] = value
			return copyArgs
		}
	}
	panic("test argument to replace was missing")
}

func readTestFile(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal("could not read the requested test file")
	}
	return raw
}

func writeTestFile(t *testing.T, dir, name string, raw []byte) string {
	t.Helper()
	path := filepath.Join(dir, name)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal("could not exclusively create a test file")
	}
	n, writeErr := f.Write(raw)
	closeErr := f.Close()
	if writeErr != nil || n != len(raw) || closeErr != nil {
		t.Fatal("could not completely write a test file")
	}
	return path
}

func makeLink(t *testing.T, target, path string) {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal("could not create the test symlink")
	}
}

func assertPrivateFile(t *testing.T, path string) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatal("expected a regular output file")
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal("expected output file mode 0600")
	}
}

func assertNewFile(t *testing.T, path string, want []byte) []byte {
	t.Helper()
	assertPrivateFile(t, path)
	raw := readTestFile(t, path)
	if !bytes.Equal(raw, want) {
		t.Fatal("output file differed from the exact expected bytes")
	}
	if bytes.HasSuffix(raw, []byte("\n")) {
		t.Fatal("output file ended in LF")
	}
	return raw
}

func snapshotRegularFile(t *testing.T, path, message string) os.FileInfo {
	t.Helper()
	info, err := os.Lstat(path)
	// Resolve the file ID before the invocation because Windows loads it lazily.
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, info) {
		t.Fatal(message)
	}
	return info
}

func assertPreserved(t *testing.T, path string, sentinel []byte, before os.FileInfo) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode() != before.Mode() || !bytes.Equal(readTestFile(t, path), sentinel) {
		t.Fatal("existing file bytes or mode changed")
	}
	if !os.SameFile(before, info) {
		t.Fatal("existing file identity changed")
	}
}

func assertAbsent(t *testing.T, path string) {
	t.Helper()
	assertAbsentWithMessage(t, path, "refusal left an unexpected output path")
}

func assertAbsentWithMessage(t *testing.T, path, message string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(message)
	}
}

func runWithOutput(t *testing.T, args []string, out io.Writer) error {
	t.Helper()
	before := slices.Clone(args)
	err := run(args, out)
	if !slices.Equal(args, before) {
		t.Fatal("command changed the supplied arguments")
	}
	return err
}

func quietRun(t *testing.T, args []string) error {
	t.Helper()
	var out bytes.Buffer
	err := runWithOutput(t, args, &out)
	if out.Len() != 0 {
		t.Fatal("expected no command stdout")
	}
	return err
}

func mustRunQuiet(t *testing.T, args []string) {
	t.Helper()
	if err := quietRun(t, args); err != nil {
		t.Fatal("expected command to succeed without stdout")
	}
}

func assertReason(t *testing.T, err error, reason string) {
	t.Helper()
	if err == nil || err.Error() != reason {
		t.Fatalf("expected refusal %s", reason)
	}
}

func refuseFile(t *testing.T, args []string, out, reason string) {
	t.Helper()
	verifyNoOutput(t, args, reason)
	assertAbsent(t, out)
}

// verifyNoOutput checks the refusal and quiet stdout. Callers check file paths.
func verifyNoOutput(t *testing.T, args []string, reason string) {
	t.Helper()
	assertReason(t, quietRun(t, args), reason)
}

func assertVerify(t *testing.T, args []string, accepted bool, reason, freshness string) {
	t.Helper()
	type snapshot struct {
		path   string
		raw    []byte
		before os.FileInfo
	}
	var existing []snapshot
	var absent []string
	for i := 1; i+1 < len(args); i += 2 {
		if args[i] != "--in" && args[i] != "--rotation" {
			continue
		}
		for _, path := range []string{args[i+1], args[i+1] + envelopeSuffix} {
			info, err := os.Lstat(path)
			if errors.Is(err, os.ErrNotExist) {
				absent = append(absent, path)
			} else if err != nil || !info.Mode().IsRegular() || !os.SameFile(info, info) {
				t.Fatal("could not snapshot a verifier fixture")
			} else {
				existing = append(existing, snapshot{path, readTestFile(t, path), info})
			}
		}
	}
	var out bytes.Buffer
	err := runWithOutput(t, args, &out)
	if accepted {
		if err != nil {
			t.Fatal("expected verification acceptance")
		}
	} else {
		assertReason(t, err, reason)
	}
	want := fmt.Sprintf("{\"accepted\":%t,\"reason\":%q,\"freshness\":%q}\n", accepted, reason, freshness)
	if out.String() != want {
		t.Fatalf("expected exact outcome projection accepted=%t reason=%s freshness=%s", accepted, reason, freshness)
	}
	for _, file := range existing {
		assertPreserved(t, file.path, file.raw, file.before)
	}
	for _, path := range absent {
		assertAbsent(t, path)
	}
}
