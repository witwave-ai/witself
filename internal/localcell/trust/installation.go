package trust

import "context"

const installationMarker = ".witself-installation.json"

// Installation failures distinguish contention and the two sides of publication.
//
// ReasonInstallationManaged means a standalone writer targeted a directory
// at or below an installation, where writes require an installation session.
//
// ReasonInstallationIncomplete means that this call did not finish. Another
// creator may have taken over a root that was still empty, so the result gives
// no right to remove the directory.
//
// ReasonEntryInvalid means that the root's entry, or the name its publication
// uses, is not what this package would have written.
const (
	ReasonInstallationManaged     Reason = "installation_managed"
	ReasonInstallationInvalid     Reason = "installation_invalid"
	ReasonInstallationBusy        Reason = "installation_busy"
	ReasonInstallationIncomplete  Reason = "installation_incomplete"
	ReasonInstallationUnconfirmed Reason = "installation_unconfirmed"
	// ReasonInstallationOutdated means the journal was written by an earlier
	// build: the installation must be removed and installed again. It is the
	// value loadHandoff returns when its probe reports version 1, and travels
	// through every trust entry unchanged.
	ReasonInstallationOutdated Reason = "installation_outdated"
	ReasonEntryInvalid         Reason = "entry_invalid"
)

func withWriterSession(ctx context.Context, root string, work func(*writerSession) error) (result error) {
	if err := privateDirectory(root, false); err != nil {
		return err
	}
	session, err := openWriterSession(ctx, root)
	if err != nil {
		return err
	}
	defer func() {
		if err := session.close(); result == nil {
			result = err
		}
	}()
	return work(session)
}

// Losing the installation also disallows deferred cleanup. Cancellation is
// handled by the operation, independently of the ownership checks.
// Remember the first refusal even if the original root returns. A partially
// built generation then stays in place and blocks later staging.
func (s *writerSession) before(ctx context.Context, step string) error {
	if s.failed != nil {
		return s.failed
	}
	if s.observe != nil {
		s.observe(step)
	}
	s.failed = s.revalidate(context.WithoutCancel(ctx))
	return s.failed
}
