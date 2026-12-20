//go:build linux || darwin || windows

package trust

import (
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
	"time"
)

func TestStageGenerationPlatformBoundary(t *testing.T) {
	t.Run("missing_root", func(t *testing.T) {
		parent, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal("fixture parent resolution failed")
		}
		if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
			if err := os.Chmod(parent, 0700); err != nil {
				t.Fatal("fixture parent permission setup failed")
			}
		}
		parentInfo, err := os.Lstat(parent)
		if err != nil || !parentInfo.IsDir() || (runtime.GOOS != "windows" && parentInfo.Mode().Perm() != 0700) {
			t.Fatal("fixture parent is not a private directory")
		}
		if runtime.GOOS != "windows" {
			t.Cleanup(func() {
				err := filepath.WalkDir(parent, func(path string, entry os.DirEntry, err error) error {
					if err != nil || !entry.IsDir() {
						return err
					}
					info, err := entry.Info()
					if err == nil && info.Mode().Perm()&0200 == 0 {
						return os.Chmod(path, 0700)
					}
					return err
				})
				if err != nil {
					t.Error("fixture directory cleanup preparation failed")
				}
			})
		}
		root := filepath.Join(parent, "cell")
		f := stagePlatformInput(t, root)
		before, err := f.state.Load()
		if err != nil {
			t.Fatal("committed fixture state did not load")
		}

		want := stagePlatformReady(t, f, before)
		if ready, err := f.state.Load(); err != nil || !reflect.DeepEqual(ready, before) {
			t.Fatal("readiness checks changed caller trust state")
		}
		if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("fixture root must be absent before staging")
		}
		if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
			t.Fatal("fixture parent must be empty before staging")
		}

		if runtime.GOOS != "windows" {
			if _, err := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, root); err != ReasonStateIO {
				t.Fatal("staging accepted missing root")
			}
			createTestInstallation(t, root)
		}
		got, stageErr := StageGeneration(t.Context(), f.v, f.state, f.set, f.components, f.archives, root)
		if after, err := f.state.Load(); err != nil || !reflect.DeepEqual(after, before) {
			t.Fatal("public staging changed caller trust state")
		}
		if runtime.GOOS == "windows" {
			if stageErr != ReasonStateIO || !reflect.DeepEqual(got, Generation{}) {
				t.Fatal("Windows staging did not return the exact refusal and zero generation")
			}
			if _, err := os.Lstat(root); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("Windows staging did not leave the root absent")
			}
			afterParent, err := os.Lstat(parent)
			if err != nil || !afterParent.IsDir() || !os.SameFile(parentInfo, afterParent) {
				t.Fatal("Windows staging changed the fixture parent")
			}
			if entries, err := os.ReadDir(parent); err != nil || len(entries) != 0 {
				t.Fatal("Windows staging did not leave the fixture parent empty")
			}
			return
		}

		if stageErr != nil || !reflect.DeepEqual(got, want) {
			t.Fatal("Unix staging did not return the exact authenticated generation")
		}
		if info, err := os.Lstat(root); err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
			t.Fatal("Unix staging did not preserve the private root")
		}
		loaded, err := LoadGeneration(root, want.Name)
		if err != nil || !reflect.DeepEqual(loaded, want) {
			t.Fatal("persisted generation differs from authenticated metadata")
		}
		if RecheckGeneration(root, loaded) != nil {
			t.Fatal("persisted generation did not pass inventory recheck")
		}
		for _, component := range want.Components {
			path := filepath.Join(root, "payload", want.Name, component.Directory, filepath.FromSlash(component.Component.Inventory[0].Path))
			if data, err := os.ReadFile(path); err != nil || string(data) != "data" {
				t.Fatal("staged component bytes differ from the committed vector")
			}
		}
	})
}

func stagePlatformInput(t *testing.T, root string) payloadFixtureInput {
	t.Helper()
	read := func(parts ...string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(parts...))
		if err != nil {
			t.Fatal("vector fixture read failed")
		}
		return data
	}
	block, rest := pem.Decode(read("testdata", "keys", "TEST-ONLY-root-a.public.pem"))
	if block == nil || block.Type != "TEST-ONLY PUBLIC KEY" || len(rest) != 0 {
		t.Fatal("vector fixture public key PEM is invalid")
	}
	key, err := x509.ParsePKIXPublicKey(block.Bytes)
	publicRSA, ok := key.(*rsa.PublicKey)
	if err != nil || !ok {
		t.Fatal("vector fixture public key is not RSA")
	}
	public, err := PublicKeyFromRSA(publicRSA)
	if err != nil {
		t.Fatal("vector fixture public key conversion failed")
	}
	state := NewMemoryState()
	clock := Clock{Now: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC), Trusted: true}
	v := NewVerifier(Options{Roots: []PublicKey{public}, State: state, Clock: clock, OS: "linux", Arch: "amd64"})
	delegation := read("testdata", "vectors", "setup-delegation.json")
	delegationEnvelope := read("testdata", "vectors", "setup-delegation.json.sig.json")
	if out := v.VerifyDelegation(delegation, delegationEnvelope); !out.Accepted {
		t.Fatal("vector fixture delegation was refused")
	}
	set := VerifiedSet{
		Document: read("testdata", "vectors", "positive-built-dist.json"),
		Envelope: read("testdata", "vectors", "positive-built-dist.json.sig.json"),
	}
	parsed, err := ParseComponentSet(set.Document)
	if err != nil || len(parsed.Platforms) != 1 || parsed.Platforms[0].OS != "linux" || parsed.Platforms[0].Arch != "amd64" {
		t.Fatal("vector fixture platform differs from the signed selection")
	}
	components := parsed.Platforms[0].Components
	if out := v.AcceptSet(set.Document, set.Envelope, components); !out.Accepted {
		t.Fatal("vector fixture set was refused")
	}
	archiveRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal("archive fixture directory resolution failed")
	}
	unix := runtime.GOOS == "linux" || runtime.GOOS == "darwin"
	if unix {
		if err := os.Chmod(archiveRoot, 0700); err != nil {
			t.Fatal("archive fixture directory permission setup failed")
		}
	}
	archiveInfo, err := os.Lstat(archiveRoot)
	if err != nil || !archiveInfo.IsDir() || (unix && archiveInfo.Mode().Perm() != 0700) {
		t.Fatal("archive fixture is not a private directory")
	}
	archives := make(map[string]string, len(components))
	for _, component := range components {
		if len(component.Inventory) != 1 {
			t.Fatal("fixture component inventory is not a single fixture file")
		}
		archive := payloadArchive(t, component.Inventory[0].Path, []byte("data"))
		if uint64(len(archive)) != component.Archive.Size || digestBytes(archive) != component.Archive.SHA256 {
			t.Fatal("fixture archive differs from the signed archive")
		}
		path := filepath.Join(archiveRoot, component.Archive.Name)
		if os.WriteFile(path, archive, 0600) != nil {
			t.Fatal("vector fixture archive write failed")
		}
		archives[component.Role] = path
	}
	return payloadFixtureInput{root: root, v: v, state: state, set: set, components: components, archives: archives, clock: clock}
}

func stagePlatformReady(t *testing.T, f payloadFixtureInput, snapshot StateSnapshot) Generation {
	t.Helper()
	options := f.v.options
	options.State = &MemoryState{state: cloneState(snapshot)}
	verifier := NewVerifier(options)
	if out := verifier.AcceptForOfflineStart(f.set.Document, f.set.Envelope); !out.Accepted {
		t.Fatal("committed fixture is not ready for offline verification")
	}
	if out := verifier.VerifyComponentSet(f.set.Document, f.set.Envelope); !out.Accepted {
		t.Fatal("committed fixture failed signed set revalidation")
	}
	parsed, err := ParseComponentSet(f.set.Document)
	if err != nil {
		t.Fatal("committed fixture did not parse")
	}
	digest := digestBytes(f.set.Document)
	selectedOS, selectedArch, ok := verifier.componentsMatch(parsed, f.components, digest)
	installed, committed := snapshot.Installed[digest]
	if !ok || selectedOS != "linux" || selectedArch != "amd64" || !committed ||
		installed.OS != selectedOS || installed.Arch != selectedArch || installed.EnvelopeDigest != digestBytes(f.set.Envelope) {
		t.Fatal("fixture selection does not match the committed installed identity")
	}
	want, err := generationMetadata(parsed, f.components, digest, selectedOS, selectedArch)
	if err != nil || want.Name != "stable-1-"+digest[:16] || want.InventoryBytes != 20 || len(want.Components) != 5 {
		t.Fatal("generation metadata differs from the fixture")
	}
	want.Document, want.Envelope = f.set.Document, f.set.Envelope
	want.Roots, want.Trust, want.StagedAt = options.Roots, snapshot, f.clock.Now.UTC()
	if validateGeneration(want) != nil {
		t.Fatal("complete generation metadata did not validate")
	}
	if payloadLocation(f.root) != nil {
		t.Fatal("missing fixture root did not pass the payload location check")
	}
	return want
}
