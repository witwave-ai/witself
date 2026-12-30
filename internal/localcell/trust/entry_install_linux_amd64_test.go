//go:build linux && amd64

package trust

import (
	"errors"
	"os"
	"strconv"
	"testing"
)

func entryTestBundle(t *testing.T) (payloadFixtureInput, SetBundle) {
	t.Helper()
	f := payloadInput(t)
	parsed, err := ParseComponentSet(f.set.Document)
	requireInstallationPublishFixture(t, err)
	return f, SetBundle{Verifier: f.v, State: f.state, Set: f.set, Manifest: parsed, Platform: parsed.Platforms[0], Archives: f.archives}
}

func TestInstallationEntryCreation(t *testing.T) {
	t.Run("I1", func(t *testing.T) {
		f, b := entryTestBundle(t)
		var installed Generation
		if err := InstallGeneration(t.Context(), f.root, testInstallationID, b, func(g Generation) error {
			installed = g
			return nil
		}); err != nil {
			t.Fatalf("I1 the install failed: %v", err)
		}
		found, err := entryTestRead(t, f.root, installationEntryName)
		if err != nil || found.kind != installationEntryValid {
			t.Fatal("I1 the install left no valid entry")
		}
		if found.text != "payload/"+installed.Name+"/"+installed.Host {
			t.Fatal("I1 the entry does not name the installed generation's host")
		}
		if _, exists := entryTestLeaf(t, f.root, installationEntryTemporary); exists {
			t.Fatal("I1 the install left the temporary name")
		}
		if active, err := ReadActivatedGeneration(t.Context(), f.root); err != nil || active != installed.Name {
			t.Fatal("I1 the journal's activated generation is not the installed one")
		}
	})
	t.Run("I2", func(t *testing.T) {
		f, b := entryTestBundle(t)
		g, err := checkStage(b.Verifier, b.State, b.Set, b.Platform.Components, f.root)
		requireInstallationPublishFixture(t, err)
		clock := b.Verifier.options.Clock
		receipt := ChannelReceipt{Channel: "unmanaged", OwnedPaths: []string{}, InstallingIdentity: strconv.Itoa(os.Geteuid()), DeclaredAt: clock.Now.UTC(), Revision: 1,
			ComponentSet: &ComponentSetIdentity{ManifestDigest: g.ManifestDigest, Channel: g.Channel, Sequence: g.Sequence, Tag: g.Tag}}
		// The install's own steps up to the activation, and nothing after them.
		requireInstallationPublishFixture(t, withWriterSession(t.Context(), f.root, func(s *writerSession) error {
			if err := writeChannelReceipt(t.Context(), s, receipt); err != nil {
				return err
			}
			if err := stageAcceptedGeneration(t.Context(), s, g, b.Archives, clock, DefaultPayloadBudget); err != nil {
				return err
			}
			_, err := publishInstallationEntry(t.Context(), s, nil, installationEntryText(g.Name, g.Host))
			return err
		}))
		j, err := loadHandoff(f.root)
		requireInstallationPublishFixture(t, err)
		if len(j.Generations) != 1 || j.Generations[g.Name].State != "staged" {
			t.Fatal("I2 the cut does not leave exactly one staged generation")
		}
		if text, _ := entryTestLeaf(t, f.root, installationEntryName); text != "payload/"+g.Name+"/"+g.Host {
			t.Fatal("I2 the entry does not name the staged generation's host")
		}
		before := installationSnapshot(t, f.root)
		if _, err := ReadActivatedGeneration(t.Context(), f.root); err != ReasonHandoffTransition {
			t.Fatalf("I2 reading the activated generation gave %v, want handoff_transition_invalid", err)
		}
		if _, err := Republish(t.Context(), f.root, testInstallationID, allowRepublish); err != ReasonHandoffTransition {
			t.Fatalf("I2 republishing gave %v, want handoff_transition_invalid", err)
		}
		requireUnchangedInstallation(t, f.root, before)
		r := openTestRemoval(t, f.root)
		if err := r.Check(); err != nil {
			t.Fatalf("I2 removal refuses the half-made root: %v", err)
		}
		requireInstallationPublishFixture(t, r.Lock(t.Context()))
		if err := r.Delete(); err != nil {
			t.Fatalf("I2 removal did not finish: %v", err)
		}
		if _, err := os.Lstat(f.root); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("I2 removal left the root")
		}
	})
}
