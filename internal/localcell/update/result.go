package update

// ResultCommand identifies the command whose final observations are being read.
type ResultCommand uint8

// ResultApply through ResultStatus are the commands with a result.
const (
	ResultApply ResultCommand = iota + 1
	ResultDiscard
	ResultStatus
)

// ResultDirection is the operation direction established by an observation.
type ResultDirection uint8

// ResultDirectionRefused records a fixed refusal before any effect. It is
// available only to the journal observation and needs no journal comparison.
const (
	ResultDirectionUnknown ResultDirection = iota
	ResultDirectionAbort
	ResultDirectionHeld
	ResultDirectionForward
	ResultDirectionRefused
)

// ResultPredicate records whether the reader proved a complete predicate.
type ResultPredicate uint8

// An unread or incomplete observation is unknown. Absent means the predicate
// was observed to be false, including when it asserts the absence of a record.
const (
	ResultUnknown ResultPredicate = iota
	ResultAbsent
	ResultPresent
)

// JournalResultObservation is the fresh journal read after the last effect.
// Comparison covers the operation's binding, receipt, revision, predecessor
// and preserved history as applicable to the selected direction.
type JournalResultObservation struct {
	Direction  ResultDirection
	Comparison ResultPredicate
}

// SettlementObservation is the independent final read under the same holds.
// A predicate is present only when every member is proved, including applicable
// projections and the corresponding source and disposal evidence for abort.
type SettlementObservation struct {
	Direction                            ResultDirection
	NoPendingUpdateFenceOrActivatingRow  ResultPredicate
	Selection                            ResultPredicate
	EntryAndApplicableBinding            ResultPredicate
	DatabaseAndManifest                  ResultPredicate
	RetainedReferenceAndTerminalEvidence ResultPredicate
	CandidateDeparture                   ResultPredicate
	Stopped                              ResultPredicate
}

// ResultToken is the public final outcome, without an exit code or advice.
type ResultToken string

// These tokens are the complete outcome vocabulary and the words on the
// command's printed line.
const (
	ResultUpdated            ResultToken = "updated"
	ResultUpdatedNotReady    ResultToken = "updated_not_ready"
	ResultNotUpdated         ResultToken = "not_updated"
	ResultNotUpdatedNotReady ResultToken = "not_updated_not_ready"
	ResultHeld               ResultToken = "held"
	ResultRefused            ResultToken = "refused"
	ResultUnfinished         ResultToken = "unfinished"
)

// ResultReason is a word from the closed result table, the second word on the
// command's printed line. ResultReasonFits is that table.
type ResultReason string

// These are the result reasons used by local source admission.
const (
	ReasonCellNeverStarted    ResultReason = "cell_never_started"
	ReasonCellDiffers         ResultReason = "cell_differs"
	ReasonHistoryMissing      ResultReason = "history_missing"
	ReasonLeftoverUnexplained ResultReason = "leftover_unexplained"
	ReasonProcessesNotVisible ResultReason = "processes_not_visible"
	ReasonBusy                ResultReason = "busy"
	ReasonStopped             ResultReason = "stopped"
	ReasonLockLost            ResultReason = "lock_lost"
	ReasonRecordsNotReadable  ResultReason = "records_not_readable"
	ReasonStateUnclear        ResultReason = "state_unclear"
)

// These are the additional reasons used when admitting a new update.
const (
	ReasonDevelopmentBuild        ResultReason = "development_build"
	ReasonSetNotAccepted          ResultReason = "set_not_accepted"
	ReasonAlreadyInstalled        ResultReason = "already_installed"
	ReasonTargetNotNewer          ResultReason = "target_not_newer"
	ReasonReleasePairNotSupported ResultReason = "release_pair_not_supported"
	ReasonNamesNotOurs            ResultReason = "names_not_ours"
	ReasonNotEnoughSpace          ResultReason = "not_enough_space"
	ReasonFileSystemNotSupported  ResultReason = "file_system_not_supported"
)

// ReasonStepFailed says that a step of an open update failed in a good hold.
const ReasonStepFailed ResultReason = "step_failed"

// These are the remaining reasons: the other answers to a continuation or a
// discard, and the ends of an opened update.
const (
	ReasonNothingPending       ResultReason = "nothing_pending"
	ReasonNothingToDiscard     ResultReason = "nothing_to_discard"
	ReasonOperationMismatch    ResultReason = "operation_mismatch"
	ReasonUpdateCommitted      ResultReason = "update_committed"
	ReasonDiscarded            ResultReason = "discarded"
	ReasonActivationPending    ResultReason = "activation_pending"
	ReasonSettlementUnfinished ResultReason = "settlement_unfinished"
	ReasonDataHeld             ResultReason = "data_held"
	ReasonProcessAlive         ResultReason = "process_alive"
)

// ResultReasonFits reports whether the closed table has this reason for this
// outcome. Only ResultUpdated stands without a reason.
func ResultReasonFits(token ResultToken, reason ResultReason) bool {
	switch token {
	case ResultRefused:
		switch reason {
		case ReasonAlreadyInstalled, ReasonTargetNotNewer, ReasonNothingPending, ReasonNothingToDiscard,
			ReasonOperationMismatch, ReasonUpdateCommitted, ReasonReleasePairNotSupported,
			ReasonDevelopmentBuild, ReasonSetNotAccepted, ReasonCellNeverStarted, ReasonCellDiffers,
			ReasonHistoryMissing, ReasonNamesNotOurs, ReasonLeftoverUnexplained, ReasonNotEnoughSpace,
			ReasonFileSystemNotSupported, ReasonProcessesNotVisible, ReasonBusy, ReasonStopped:
			return true
		}
	case ResultNotUpdated, ResultNotUpdatedNotReady:
		switch reason {
		case ReasonStepFailed, ReasonStopped, ReasonDiscarded:
			return true
		}
	case ResultHeld:
		return reason == ReasonActivationPending
	case ResultUpdated:
		return reason == ""
	case ResultUpdatedNotReady:
		return reason == ReasonSettlementUnfinished || reason == ReasonDataHeld
	case ResultUnfinished:
		switch reason {
		case ReasonBusy, ReasonLockLost, ReasonRecordsNotReadable, ReasonProcessAlive, ReasonStateUnclear:
			return true
		}
	}
	return false
}

// Refusal carries the closed answer and its private cause. Object, when set,
// is a name relative to the installation or, for cell_differs, the ID of the
// checkpoint that stands in the way.
type Refusal struct {
	Token  ResultToken
	Reason ResultReason
	Object string
	Cause  error
}

func (r *Refusal) Error() string { return string(r.Token) + ": " + string(r.Reason) }

func (r *Refusal) Unwrap() error { return r.Cause }

// FinalUpdateResult returns the token and whether it earns a success exit.
// Both observations must be fresh and follow the command's last effect.
func FinalUpdateResult(command ResultCommand, journal JournalResultObservation, settlement SettlementObservation, completedOwnDiscard bool) (ResultToken, bool) {
	if command < ResultApply || command > ResultStatus || settlement.Direction > ResultDirectionForward {
		return ResultUnfinished, false
	}
	if settlement.Direction != ResultDirectionUnknown && settlement.Direction != journal.Direction {
		return ResultUnfinished, false
	}
	if journal.Direction == ResultDirectionRefused {
		return ResultRefused, false
	}
	if journal.Comparison != ResultPresent {
		return ResultUnfinished, false
	}
	settled := settlement.Direction != ResultDirectionUnknown &&
		settlement.NoPendingUpdateFenceOrActivatingRow == ResultPresent &&
		settlement.Selection == ResultPresent &&
		settlement.EntryAndApplicableBinding == ResultPresent &&
		settlement.DatabaseAndManifest == ResultPresent &&
		settlement.RetainedReferenceAndTerminalEvidence == ResultPresent &&
		settlement.CandidateDeparture == ResultPresent &&
		settlement.Stopped == ResultPresent
	switch journal.Direction {
	case ResultDirectionForward:
		if settled {
			return ResultUpdated, command == ResultApply
		}
		return ResultUpdatedNotReady, false
	case ResultDirectionAbort:
		if settled {
			return ResultNotUpdated, command == ResultDiscard && completedOwnDiscard
		}
		return ResultNotUpdatedNotReady, false
	case ResultDirectionHeld:
		return ResultHeld, false
	default:
		return ResultUnfinished, false
	}
}

// StatusAdvice identifies the applicable status-table reason. Adapters
// supply the words and choose the appropriate host or registration variant.
type StatusAdvice uint8

// UpdateAdviceNone also covers a replaced or unreadable installation, where
// recovery advice about the original installation would be misleading.
const (
	UpdateAdviceNone StatusAdvice = iota
	UpdateAdviceRunningOrBusyHost
	UpdateAdviceUncleanSource
	UpdateAdviceUnknownSourceCensus
	UpdateAdviceOldHostPendingUpdate
	UpdateAdviceHeldIntent
	UpdateAdviceForwardSettlement
	UpdateAdviceStoppedSettlement
	UpdateAdviceUnclassifiable
	UpdateAdviceMarkedRemoval
)
