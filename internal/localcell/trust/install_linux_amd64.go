package trust

import (
	"context"
	"os"
	"strconv"
)

// GenerationMetadata projects the selection without creating a root. Staging
// independently authenticates the exact bytes before trusting this metadata.
func (b SetBundle) GenerationMetadata() (Generation, error) {
	return generationMetadata(b.Manifest, b.Platform.Components, digestBytes(b.Set.Document), b.Platform.OS, b.Platform.Arch)
}

// InstallGeneration keeps all four fences through the caller's installation.
// The callback receives the activated selection.
func InstallGeneration(ctx context.Context, root, id string, b SetBundle, install func(Generation) error) error {
	if install == nil || b.State == nil || id == "" {
		return ReasonInstallationInvalid
	}
	g, err := checkStage(b.Verifier, b.State, b.Set, b.Platform.Components, root)
	if err != nil {
		return err
	}
	clock := b.Verifier.options.Clock
	receipt := ChannelReceipt{Channel: "unmanaged", OwnedPaths: []string{}, InstallingIdentity: strconv.Itoa(os.Geteuid()), DeclaredAt: clock.Now.UTC(), Revision: 1,
		ComponentSet: &ComponentSetIdentity{ManifestDigest: g.ManifestDigest, Channel: g.Channel, Sequence: g.Sequence, Tag: g.Tag}}
	if err := checkChannelWrite(root, receipt); err != nil {
		return err
	}
	return withWriterSession(ctx, root, func(s *writerSession) error {
		if s.id != id {
			return ReasonInstallationInvalid
		}
		if err := admitWriterSession(ctx, s); err != nil {
			return err
		}
		if err := writeChannelReceipt(ctx, s, receipt); err != nil {
			return err
		}
		if err := stageAcceptedGeneration(ctx, s, g, b.Archives, clock, DefaultPayloadBudget); err != nil {
			return err
		}
		if _, err := publishInstallationEntry(ctx, s, nil, installationEntryText(g.Name, g.Host)); err != nil {
			return err
		}
		if _, _, err := activate(ctx, s, g.Name, clock); err != nil {
			return err
		}
		if err := s.revalidate(ctx); err != nil {
			return err
		}
		return install(g)
	})
}
