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
//
// ReasonServiceBindingInvalid means that what stands at the name of the record
// service/binding.json is no private file of this user, so it is never replaced.
// ReasonServiceBindingWrite means that the record's replacement failed after it
// had begun, so the record may be the old one or the new one. A refusal of the
// session during the replacement keeps the session's own reason.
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
	// ReasonInstallationRegressed means the trust state no longer holds what a
	// journal row recorded at staging: an older trust state has replaced a newer
	// one, and the installation must be removed and installed again. It is
	// neither ReasonInstallationOutdated nor ReasonStateInvalid, because the
	// value of the read that refused is what carries that hint.
	ReasonInstallationRegressed Reason = "installation_regressed"
	ReasonEntryInvalid          Reason = "entry_invalid"
	ReasonServiceBindingInvalid Reason = "service_binding_invalid"
	ReasonServiceBindingWrite   Reason = "service_binding_write_failed"
)

type installationEntryKind int

const (
	installationEntryAbsent    installationEntryKind = iota
	installationEntryValid                           // the owner's link, and its text has the shape
	installationEntryShapeless                       // the owner's link with any other text
	installationEntryForeign                         // anything else at the name
)

// The text is set for the owner's links only. A truncated text never has the shape.
type installationEntryFound struct {
	kind installationEntryKind
	text string
}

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

// admitWriterSession refuses an installation whose trust state no longer covers
// its journal. It is the first step of a session's body, after the body's own
// identity and ownership checks and before any write, in every writer session
// except ReadActivatedGeneration's: removal reads through that one, and removal
// is the way out of the refusal; the start reads through it too and has its own
// acceptance against the live state.
//
// A row is written only after its trust is persisted, and a continuing
// installation never drops an installed record. So every row counts, whatever
// its state: its record must still be there and unchanged, and the live root and
// delegation sequences must not be below that record's.
//
// It reads no generation's directory and runs no verifier. The state is judged
// no further than loading it does, because the verifier's own validation needs a
// root list that most of these sessions do not have; it runs where a set is
// accepted. Trust that advanced without a row has no anchor here, so its loss is
// not noticed.
func admitWriterSession(ctx context.Context, s *writerSession) error {
	if ctx.Err() != nil {
		return ReasonStateIO
	}
	journal, err := loadHandoff(s.root)
	if err != nil {
		return err
	}
	state, err := (sessionState{ctx, s}).Load()
	if err != nil {
		return err
	}
	return admitInstalledRows(journal, state)
}

// admitInstalledRows compares every journal row against the loaded trust state.
func admitInstalledRows(journal HandoffJournal, state StateSnapshot) error {
	for _, row := range journal.Generations {
		installed, ok := state.Installed[row.StagingAnchor.Document]
		if !ok || installedCommitment(installed) != row.StagingAnchor.Installed ||
			state.RootSequence < installed.RootSequence || state.DelegationSequence < installed.DelegationSequence {
			return ReasonInstallationRegressed
		}
	}
	return nil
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
