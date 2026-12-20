package trust

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/lockfile"
)

func TestInstallGenerationSession(t *testing.T) {
	f := payloadInput(t)
	parsed, err := ParseComponentSet(f.set.Document)
	if err != nil {
		t.Fatal("fixture parse")
	}
	b := SetBundle{Verifier: f.v, State: f.state, Set: f.set, Manifest: parsed, Platform: parsed.Platforms[0], Archives: f.archives}
	projected, err := b.GenerationMetadata()
	if err != nil {
		t.Fatal("projection failed")
	}
	before := installationSnapshot(t, f.root)
	if err := InstallGeneration(t.Context(), f.root, "other", b, func(Generation) error {
		t.Fatal("wrong installation reached callback")
		return nil
	}); !errors.Is(err, ReasonInstallationInvalid) {
		t.Fatal("wrong installation accepted")
	}
	requireUnchangedInstallation(t, f.root, before)
	called := false
	if err := InstallGeneration(t.Context(), f.root, testInstallationID, b, func(g Generation) error {
		if called || g.Name != projected.Name {
			t.Fatal("unexpected activation binding")
		}
		called = true
		for _, name := range sessionFenceTestNames() {
			guard, err := lockfile.AcquireExisting(t.Context(), filepath.Join(f.root, filepath.Dir(name)), filepath.Base(name))
			if guard != nil {
				_ = guard.Close()
			}
			if !errors.Is(err, lockfile.ErrBusy) {
				t.Fatal("missing installation fence")
			}
		}
		j, err := loadHandoff(f.root)
		if err != nil || j.Generations[g.Name].State != "activated" {
			t.Fatal("callback preceded activation")
		}
		state, err := ReadInstallationTrust(f.root)
		if err != nil || state.Installed[g.ManifestDigest].OS != "linux" {
			t.Fatal("accepted set not persisted")
		}
		return nil
	}); err != nil || !called {
		t.Fatal("installation callback failed")
	}
	requireWriterRoundTrip(t, f.root)
}
