package trust_test

import (
	"bytes"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/trust"
)

func setDirectoryFixtureRoot(t *testing.T) trust.PublicKey {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "keys", "TEST-ONLY-root-a.public.pem"))
	if err != nil {
		t.Fatal("public fixture unavailable")
	}
	block, rest := pem.Decode(raw)
	if block == nil || block.Type != "TEST-ONLY PUBLIC KEY" || len(rest) != 0 {
		t.Fatal("public fixture PEM invalid")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		t.Fatal("public fixture DER invalid")
	}
	rsaKey, ok := key.(*rsa.PublicKey)
	if !ok {
		t.Fatal("public fixture is not RSA")
	}
	root, err := trust.PublicKeyFromRSA(rsaKey)
	if err != nil {
		t.Fatal("public fixture invalid")
	}
	return root
}

func directoryVector(name string) vectorRef {
	return vectorRef{Document: name + ".json", Envelope: name + ".json.sig.json"}
}

func writeDirectoryVector(t *testing.T, dir, name string, ref vectorRef) trust.VerifiedSet {
	t.Helper()
	set := trust.VerifiedSet{Document: vectorBytes(t, ref.Document), Envelope: vectorBytes(t, ref.Envelope)}
	if os.WriteFile(filepath.Join(dir, name), set.Document, 0600) != nil ||
		os.WriteFile(filepath.Join(dir, name+".sig.json"), set.Envelope, 0600) != nil {
		t.Fatal("cannot write vector directory")
	}
	return set
}

// directoryCase writes the frozen fixtures under their release-directory names.
// A fresh directory can represent one delegation and a chain of rotations.
func directoryCase(t *testing.T, dir string, c vectorCase) trust.VerifiedSet {
	t.Helper()
	component := directoryVector("positive-base")
	delegation := directoryVector("setup-delegation")
	var rotation vectorRef
	for _, setup := range c.Setup {
		switch setup.Kind {
		case "delegation":
			delegation = setup
		case "root_rotation":
			rotation = setup
		}
	}
	switch c.Kind {
	case "component_set":
		component = c.vectorRef
	case "delegation":
		delegation = c.vectorRef
	case "root_rotation":
		rotation = c.vectorRef
		delegation = directoryVector("positive-delegation-after-rotation")
	default:
		t.Fatal("unknown directory vector kind")
	}
	if rotation.Document != "" {
		writeDirectoryVector(t, dir, "root-rotation-1.json", rotation)
	}
	writeDirectoryVector(t, dir, "delegation.json", delegation)
	return writeDirectoryVector(t, dir, "component-set.json", component)
}

// directoryCaseReason pins the public directory reader's fresh-state results.
// Its file bounds and authority walk also run before some verifier checks.
func directoryCaseReason(c vectorCase) error {
	switch c.Name {
	case "oversized-document", "oversized-envelope":
		return errors.New("input_unavailable")
	case "release-replay", "rollback-denied", "positive-allowed-rollback":
		return nil
	case "release-signs-delegation":
		return trust.ReasonUnknownKey
	case "positive-delegation-two", "positive-rotation", "positive-rotation-reversed",
		"delegation-after-rotation-lower", "delegation-after-rotation-equal", "positive-delegation-after-rotation":
		return trust.ReasonSequence
	}
	if c.Expected == trust.ReasonAccepted {
		return nil
	}
	return c.Expected
}

func checkDirectoryResult(t *testing.T, dir string, result trust.SetBundle, set trust.VerifiedSet, manifest trust.ComponentSet, platform trust.Platform, acquire bool) {
	t.Helper()
	if result.Verifier == nil || result.State == nil ||
		!bytes.Equal(result.Set.Document, set.Document) || !bytes.Equal(result.Set.Envelope, set.Envelope) ||
		!reflect.DeepEqual(result.Manifest, manifest) || !reflect.DeepEqual(result.Platform, platform) {
		t.Fatal("directory result lost the exact signed set, manifest, platform or verifier")
	}
	archives := make(map[string]string)
	for _, component := range platform.Components {
		archives[component.Role] = filepath.Join(dir, component.Archive.Name)
	}
	if !reflect.DeepEqual(result.Archives, archives) {
		t.Fatal("directory result changed selected archive paths")
	}
	state, err := result.State.Load()
	if err != nil || state.RootSequence != manifest.RootSequence || state.DelegationSequence != manifest.DelegationSequence {
		t.Fatal("directory result changed accepted authorities")
	}
	if (len(state.Installed) != 0) != acquire || (len(state.Releases) != 0) != acquire {
		t.Fatal("directory result changed acquisition state")
	}
	if accepted := result.Verifier.AcceptForOfflineStart(set.Document, set.Envelope).Accepted; accepted != acquire {
		t.Fatal("directory verifier changed offline eligibility")
	}
}

func TestReadSetDirectoryFrozenVectors(t *testing.T) {
	root := setDirectoryFixtureRoot(t)
	for _, c := range frozenIndex(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			dir := t.TempDir()
			set := directoryCase(t, dir, c)
			manifest, parseErr := trust.ParseComponentSet(set.Document)
			system, arch := c.OS, c.Arch
			if system == "" && arch == "" {
				system, arch = "linux", "amd64"
				if len(manifest.Platforms) > 0 {
					system, arch = manifest.Platforms[0].OS, manifest.Platforms[0].Arch
				}
			}
			var platform trust.Platform
			for _, p := range manifest.Platforms {
				if p.OS == system && p.Arch == arch {
					platform = p
				}
			}
			for _, acquire := range []bool{true, false} {
				result, err := trust.ReadSetDirectory(dir, "", []trust.PublicKey{root}, vectorClock(c), c.ExpectedTag, system, arch, acquire)
				want := directoryCaseReason(c)
				if want != nil {
					if err == nil || err.Error() != want.Error() || reflect.TypeOf(err) != reflect.TypeOf(want) {
						t.Fatalf("acquire %t reason = %v (%T), want %v (%T)", acquire, err, err, want, want)
					}
					if result.Verifier != nil || result.State != nil || result.Archives != nil || result.Set.Document != nil || result.Set.Envelope != nil {
						t.Fatal("refused directory returned accepted fields")
					}
					wantPlatform := platform
					if parseErr != nil || want.Error() == "input_unavailable" {
						wantPlatform = trust.Platform{}
					}
					if !reflect.DeepEqual(result.Manifest, trust.ComponentSet{}) || !reflect.DeepEqual(result.Platform, wantPlatform) {
						t.Fatal("refused directory changed its partial selection")
					}
					continue
				}
				if err != nil {
					t.Fatalf("acquire %t refused: %v", acquire, err)
				}
				checkDirectoryResult(t, dir, result, set, manifest, platform, acquire)
			}
		})
	}
}

func TestReadSetDirectoryRefusalOrder(t *testing.T) {
	root := setDirectoryFixtureRoot(t)
	clock := vectorClock(vectorCase{})
	missingInstallation := filepath.Join(t.TempDir(), "missing")
	_, installationErr := trust.ReadInstallationTrust(missingInstallation)
	if installationErr == nil {
		t.Fatal("missing installation fixture was readable")
	}
	for _, row := range []struct {
		name, arch, rotation, installation string
		set                                vectorRef
		want                               error
	}{
		{"missing_set", "amd64", "", missingInstallation, vectorRef{}, errors.New("input_unavailable")},
		{"invalid_set", "amd64", "", missingInstallation, directoryVector("duplicate-top-level"), trust.ReasonDuplicateKey},
		{"wrong_platform", "arm64", "", missingInstallation, directoryVector("positive-base"), trust.ReasonWrongPlatform},
		{"missing_installation", "amd64", "", missingInstallation, directoryVector("positive-base"), installationErr},
		{"invalid_rotation_name", "amd64", "root-rotation-01.json", "", directoryVector("positive-base"), trust.ReasonInvalidDocument},
		{"incomplete_rotation_pair", "amd64", "root-rotation-1.json", "", directoryVector("positive-base"), errors.New("invalid_document")},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := t.TempDir()
			if row.set.Document != "" {
				writeDirectoryVector(t, dir, "component-set.json", row.set)
			}
			if row.rotation != "" && os.WriteFile(filepath.Join(dir, row.rotation), []byte("incomplete"), 0600) != nil {
				t.Fatal("cannot write rotation fixture")
			}
			_, err := trust.ReadSetDirectory(dir, row.installation, []trust.PublicKey{root}, clock, "", "linux", row.arch, true)
			if err == nil || err.Error() != row.want.Error() || reflect.TypeOf(err) != reflect.TypeOf(row.want) {
				t.Fatalf("reason = %v (%T), want %v (%T)", err, err, row.want, row.want)
			}
		})
	}
}

func TestReadSetDirectoryInstalledSnapshot(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("installation snapshots require Linux or Darwin")
	}
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("cannot resolve installation fixture parent")
	}
	installation := filepath.Join(parent, "installation")
	if trust.CreateInstallation(t.Context(), installation, "lc_abcdefghijklmnop") != nil {
		t.Fatal("cannot create installation fixture")
	}
	dir := t.TempDir()
	set := writeDirectoryVector(t, dir, "component-set.json", directoryVector("positive-base"))
	writeDirectoryVector(t, dir, "delegation.json", directoryVector("setup-delegation"))
	roots := []trust.PublicKey{setDirectoryFixtureRoot(t)}
	clock := vectorClock(vectorCase{})
	acquired, err := trust.ReadSetDirectory(dir, "", roots, clock, "v1.2.3", "linux", "amd64", true)
	if err != nil {
		t.Fatalf("cannot acquire installation fixture: %v", err)
	}
	snapshot, err := acquired.State.Load()
	if err != nil {
		t.Fatal("cannot load acquired fixture state")
	}
	stateFile := filepath.Join(installation, "trust", "trust-state.json")
	encoded, err := json.Marshal(snapshot)
	if err != nil || os.WriteFile(stateFile, encoded, 0600) != nil {
		t.Fatal("cannot seed installation fixture state")
	}
	if os.Remove(filepath.Join(dir, "delegation.json")) != nil {
		t.Fatal("cannot remove fixture authority")
	}
	clock.Trusted = false
	result, err := trust.ReadSetDirectory(dir, installation, roots, clock, "v1.2.3", "linux", "amd64", false)
	if err != nil {
		t.Fatalf("installed snapshot refused: %v", err)
	}
	if result.State == nil || result.Verifier == nil {
		t.Fatal("installed snapshot lost its state or verifier")
	}
	observed, err := result.State.Load()
	if err != nil || !reflect.DeepEqual(observed, snapshot) || result.Archives != nil ||
		!bytes.Equal(result.Set.Document, set.Document) || !bytes.Equal(result.Set.Envelope, set.Envelope) ||
		!reflect.DeepEqual(result.Platform, acquired.Platform) || !reflect.DeepEqual(result.Manifest, acquired.Manifest) ||
		!result.Verifier.AcceptForOfflineStart(set.Document, set.Envelope).Accepted {
		t.Fatal("installed snapshot returned a different offline result")
	}
	if _, err = trust.ReadSetDirectory(dir, installation, roots, clock, "v1.2.4", "linux", "amd64", false); err != trust.ReasonWrongTag {
		t.Fatalf("installed snapshot with wrong tag: %v", err)
	}
	current, err := os.ReadFile(stateFile)
	if err != nil || !bytes.Equal(current, encoded) {
		t.Fatal("directory read changed installation trust bytes")
	}
}
