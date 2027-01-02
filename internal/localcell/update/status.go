package update

// StatusPhase names what a passive reading shows of the last update.
type StatusPhase uint8

// StatusUnread through StatusCommitted are the phases of a passive reading. The
// zero phase is the unread one, so a forgotten answer never looks like no update.
const (
	StatusUnread    StatusPhase = iota // A record gave no answer. Record names it.
	StatusNone                         // The installation names no update.
	StatusMoving                       // The records changed while they were read, twice.
	StatusUnclear                      // The records do not fit together.
	StatusRemoval                      // A removal of the installation has begun.
	StatusStopped                      // The earlier release is selected.
	StatusDiscarded                    // The same, and a person discarded the bound update.
	StatusHeld                         // The update stands between its two last steps.
	StatusCommitted                    // The new release is selected.
)

// StatusReading holds no proof. It was read without a hold and nothing was
// synced, so a line that a loss of power can still take back looks like a synced
// one. The direction does not change with that: it comes from the terminal record
// or from the handoff journal.
type StatusReading struct {
	Phase              StatusPhase
	Closed             bool // The closing line stands and the fence is absent.
	Installation       string
	Operation          DiscardOperation
	Installed, Release string // The release tags of the source and of the target.
	Source, Target     string // The names of their generations.
	Member             HostMember
	Record             string // A name relative to the installation's folder.
	Server             bool   // A private database server of this update still runs.
}

// JudgeUpdateStatus chooses the closed words for a passive reading, two empty ones if there is nothing to say.
// entry and binding are the names of a closed update, empty when unread. busy: the operation lock was taken.
func JudgeUpdateStatus(seen StatusReading, entry, binding NextVersion, busy bool) (ResultToken, ResultReason) {
	names := NextFacts{Fence: NextFenceAbsent, Entry: entry, Binding: binding}
	original, _ := names.nextClosed(NextOriginal)
	result, _ := names.nextClosed(NextResult)
	reason := ReasonStepFailed
	switch {
	case seen.Phase == StatusNone, seen.Phase == StatusRemoval:
		return "", ""
	case seen.Phase == StatusMoving, busy && !seen.Closed: // Another word would be about the past.
		return ResultUnfinished, ReasonBusy
	case seen.Phase == StatusUnclear:
		return ResultUnfinished, ReasonStateUnclear
	case seen.Phase == StatusHeld:
		return ResultHeld, ReasonActivationPending
	case seen.Phase == StatusCommitted && seen.Closed && result == NextDone:
		return ResultUpdated, ""
	case seen.Phase == StatusCommitted:
		return ResultUpdatedNotReady, ReasonSettlementUnfinished
	case seen.Phase == StatusDiscarded:
		reason = ReasonDiscarded
	case seen.Phase != StatusStopped:
		return ResultUnfinished, ReasonRecordsNotReadable
	}
	if seen.Closed && original == NextDone {
		return ResultNotUpdated, reason
	}
	return ResultNotUpdatedNotReady, reason
}
