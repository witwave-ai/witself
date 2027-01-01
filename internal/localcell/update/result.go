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

// These tokens are the complete outcome vocabulary.
const (
	ResultUpdated            ResultToken = "updated"
	ResultUpdatedNotReady    ResultToken = "updated, not ready"
	ResultNotUpdated         ResultToken = "not updated"
	ResultNotUpdatedNotReady ResultToken = "not updated, not ready"
	ResultHeld               ResultToken = "held"
	ResultRefused            ResultToken = "refused"
	ResultUnfinished         ResultToken = "unfinished"
)

// ResultReason is a word from the closed result table. ADMITUPDATE2 adds the
// remaining admission words. Order 35b adds the rest of the table, sentences
// and advice.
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

// Refusal carries the closed answer and its private cause. Object, when set,
// is a name relative to the installation.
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
