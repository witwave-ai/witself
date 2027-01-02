package update

// NextProof describes an observation of a single predicate. Zero is unread.
type NextProof uint8

// These are the observed proof states.
const (
	NextAbsent NextProof = iota + 1
	NextExact
	NextPending
	NextOther
)

type (
	// NextOperation describes the authenticated outer operation.
	NextOperation string
	// NextFence describes maintenance and same-holder unlink evidence.
	NextFence string
	// NextSelection describes the definitive handoff image.
	NextSelection string
	// NextPrograms describes the remaining departure phase.
	NextPrograms string
	// NextCandidate describes the private copy.
	NextCandidate string
	// NextLayout describes the proved inventory locations.
	NextLayout string
	// NextVersion describes a comparison with the planned values.
	NextVersion string
	// NextDisposal describes the durable private-disposal boundary.
	NextDisposal string
	// NextAsker describes the recovery carrier.
	NextAsker string
)

// These are the admitted values for each classified observation.
const (
	NextNoOperation       NextOperation = "none"
	NextOpen              NextOperation = "open"
	NextTornOpener        NextOperation = "torn opener"
	NextForeign           NextOperation = "foreign"
	NextClosedAbort       NextOperation = "closed abort"
	NextClosedForward     NextOperation = "closed forward"
	NextFenceAbsent       NextFence     = "absent"
	NextFenceExact        NextFence     = "exact"
	NextFenceForeign      NextFence     = "foreign"
	NextFenceUnsynced     NextFence     = "visible"
	NextUnlinkUnsynced    NextFence     = "unlinked"
	NextUnlinked          NextFence     = "durably unlinked"
	NextUntouched         NextSelection = "untouched"
	NextPrestaged         NextSelection = "previously staged"
	NextStaged            NextSelection = "staged"
	NextIntent            NextSelection = "intent"
	NextCommit            NextSelection = "commit"
	NextDiscarded         NextSelection = "explicit discard"
	NextOtherSelection    NextSelection = "other"
	NextNever             NextPrograms  = "never launched"
	NextRestricted        NextPrograms  = "restricted departure due"
	NextPrivatePG         NextPrograms  = "private departure due"
	NextDeparted          NextPrograms  = "departed"
	NextRecoveryPending   NextPrograms  = "recovery permit pending"
	NextDepartureUnproved NextPrograms  = "departure unproved"
	NextNoCandidate       NextCandidate = "absent"
	NextPartial           NextCandidate = "reserved or partial"
	NextWhole             NextCandidate = "whole copy"
	NextClean             NextCandidate = "clean"
	NextDirty             NextCandidate = "dirty"
	NextSourceLayout      NextLayout    = "source at root"
	NextFirstMove         NextLayout    = "source retained and candidate private"
	NextSecondMove        NextLayout    = "source retained and candidate at root"
	NextOtherLayout       NextLayout    = "other layout"
	NextOriginal          NextVersion   = "original"
	NextResult            NextVersion   = "result"
	NextEqual             NextVersion   = "equal"
	NextNotApplicable     NextVersion   = "not applicable"
	NextMissingVersion    NextVersion   = "missing"
	NextOtherVersion      NextVersion   = "other"
	NextNoDisposal        NextDisposal  = "no ticket"
	NextDisposalTicket    NextDisposal  = "ticket"
	NextDisposalRemoved   NextDisposal  = "visible absence"
	NextDisposalDurable   NextDisposal  = "durable absence"
	NextDisposalRemainder NextDisposal  = "completion with remainder"
	NextDisposalComplete  NextDisposal  = "complete"
	NextDisposalOther     NextDisposal  = "other"
	NextCommand           NextAsker     = "command with session"
	NextHost              NextAsker     = "starting host"
	NextDirect            NextAsker     = "direct start"
)

// NextCount encodes the complete event count plus one. Zero is unread.
type NextCount uint8

// NextFacts contains observations for one installation and operation. Zero
// fields are unread. A closed operation must already be authenticated under
// the holds and durable. An authenticated open operation can still require
// prefix normalization. Selection requires definitive readback. Admission
// covers fresh exclusion and barrier checks.
// An exact reserve is this operation's own disk space, whole or partly released.
// Reserve pending means an exact release has been authorized after exhaustion.
// PGLaunchedHere is exact for the current acquisition's own live permission and
// absent for a proved surviving private server from another acquisition.
// On abort, the ticket precedes durable absence, even if no candidate existed.
// An implicit first reference can count as a durable original reference.
type NextFacts struct {
	Mark, Prefix, Suffix, Admission, Reserve NextProof
	Operation                                NextOperation
	Fence                                    NextFence
	Selection                                NextSelection
	Events                                   NextCount
	Abort, TerminalAbort, TerminalForward    NextProof
	Programs                                 NextPrograms
	PGLaunchedHere                           NextProof
	Candidate                                NextCandidate
	SQL, Settings, Ticket                    NextProof
	Layout                                   NextLayout
	LayoutDurable                            NextProof
	Manifest, Reference                      NextVersion
	ReferenceDurable                         NextProof
	Disposal                                 NextDisposal
	Entry, Binding                           NextVersion
	Asker                                    NextAsker
}

// NextStep contains no operands. Executors revalidate their held observations.
type NextStep uint8

// These are the possible classifier outcomes.
const (
	NextUnfinished NextStep = iota
	NextHold
	NextNotOurs
	NextDone
	NextSyncPrefix
	NextTrimSuffix
	NextReplayFence
	NextSyncFence
	NextReleaseReserve
	NextDisposeReserve
	NextRecordAbort
	NextEndRestricted
	NextEndPrivatePG
	NextPersistSQL
	NextRecoverCandidate
	NextRestoreSettings
	NextPublishTicket
	NextMoveSource
	NextSyncSource
	NextMoveCandidate
	NextSyncCandidate
	NextPublishManifest
	NextAdvanceReference
	NextSyncReference
	NextAppendCommit
	NextAppendLanding
	NextPublishDisposal
	NextRemoveCandidate
	NextSyncDisposal
	NextCompleteDisposal
	NextSettleRemainder
	NextWriteEntry
	NextWriteBinding
	NextPublishAbortTerminal
	NextPublishForwardTerminal
	NextRemoveFence
	NextSyncFenceRemoval
	NextCloseOperation
)

// NextReason describes the deciding observation with fixed words.
type NextReason string

const (
	nextMark      NextReason = "removal mark"
	nextOperation NextReason = "operation prefix"
	nextPrefix    NextReason = "prefix durability"
	nextSuffix    NextReason = "incomplete suffix"
	nextFence     NextReason = "maintenance fence"
	nextSelection NextReason = "handoff selection"
	nextAdmission NextReason = "recovery admission"
	nextReserve   NextReason = "settlement reserve"
	nextDirection NextReason = "settlement direction"
	nextAbort     NextReason = "abort decision"
	nextProgress  NextReason = "progress events"
	nextPrograms  NextReason = "permitted programs"
	nextCandidate NextReason = "candidate data"
	nextSQL       NextReason = "final SQL evidence"
	nextSettings  NextReason = "private settings"
	nextTicket    NextReason = "move ticket"
	nextLayout    NextReason = "data placement"
	nextManifest  NextReason = "manifest versions"
	nextReference NextReason = "retained reference"
	nextDisposal  NextReason = "candidate disposal"
	nextEntry     NextReason = "service entry"
	nextBinding   NextReason = "service binding"
	nextAsker     NextReason = "recovery carrier"
	nextTerminal  NextReason = "terminal record"
	nextSettled   NextReason = "settlement complete"
)

// NextUpdateStep classifies one held snapshot. Reobserve after each effect.
func NextUpdateStep(f NextFacts) (NextStep, NextReason) {
	step, reason := nextFirst(
		nextRule{f.Mark == NextExact, NextNotOurs, nextMark}, // 38c–38f
		nextRule{f.Mark == 0, NextUnfinished, nextMark},
		nextRule{f.Mark != NextAbsent, NextHold, nextMark},
	)
	if step != NextDone {
		return step, reason
	}
	switch f.Operation {
	case NextClosedAbort:
		return f.nextClosed(NextOriginal)
	case NextClosedForward:
		return f.nextClosed(NextResult)
	}
	open := f.Operation == NextOpen
	step, reason = nextFirst(
		nextRule{f.Operation == "", NextUnfinished, nextOperation}, // 49, 51
		nextRule{!open && f.Operation != NextNoOperation && f.Operation != NextTornOpener, NextHold, nextOperation},
		nextRule{open && f.Prefix == 0, NextUnfinished, nextPrefix}, // 05a, 38a, 46a, 47a–47b
		nextRule{open && f.Prefix == NextPending, NextSyncPrefix, nextPrefix},
		nextRule{open && f.Prefix != NextExact, NextHold, nextPrefix},
		nextRule{open && f.Suffix == 0, NextUnfinished, nextSuffix}, // 47–47c
		nextRule{open && f.Suffix == NextExact, NextTrimSuffix, nextSuffix},
		nextRule{open && f.Suffix != NextAbsent, NextHold, nextSuffix},
		nextRule{f.Fence == "", NextUnfinished, nextFence}, // 06, 37, 45, 48–48b, 50
		nextRule{!open && f.Fence != NextFenceAbsent, NextUnfinished, nextFence},
		nextRule{f.Operation == NextTornOpener, NextHold, nextOperation}, // 05
		nextRule{open && f.Fence == NextFenceAbsent, NextReplayFence, nextFence},
		nextRule{open && f.Fence == NextFenceUnsynced, NextSyncFence, nextFence},
		nextRule{open && f.Fence != NextFenceExact && f.Fence != NextUnlinkUnsynced && f.Fence != NextUnlinked, NextHold, nextFence},
	)
	if step != NextDone || !open {
		return step, reason
	}
	// Exact classification constraints, including 24 and 49c. The handoff
	// selects the direction before any settlement record is considered.
	count := int(f.Events) - 1
	forward := f.Selection == NextCommit
	allowed := f.Selection == NextUntouched && count <= 9 ||
		f.Selection == NextPrestaged && count <= 16 ||
		f.Selection == NextStaged && count >= 9 && count <= 16 ||
		f.Selection == NextDiscarded && count == 16 ||
		forward && count >= 16 && count <= 18
	switch {
	case f.Selection == NextOtherSelection:
		return NextHold, nextSelection
	case f.Selection == "" || count < 0:
		return NextUnfinished, nextSelection
	case f.Selection == NextIntent && count == 16:
		return NextHold, nextSelection
	case !allowed:
		return NextHold, nextProgress
	}
	return f.nextSettlement(count, forward)
}

type nextRule struct {
	when   bool
	step   NextStep
	reason NextReason
}

func nextFirst(rules ...nextRule) (NextStep, NextReason) {
	for _, rule := range rules {
		if rule.when {
			return rule.step, rule.reason
		}
	}
	return NextDone, nextSettled
}

func (f NextFacts) nextProjectionValidity() (NextStep, NextReason) {
	return nextFirst(
		nextRule{f.Entry == "" || f.Binding == "", NextUnfinished, nextEntry}, // 38b, 49, 51
		nextRule{f.Entry != NextOriginal && f.Entry != NextResult, NextHold, nextEntry},
		nextRule{f.Binding != NextOriginal && f.Binding != NextResult && f.Binding != NextNotApplicable, NextHold, nextBinding},
	)
}

// nextClosed asks nothing about the ended update's data, which ordinary work
// may have changed since. A removal mark and a standing fence are today's state.
func (f NextFacts) nextClosed(want NextVersion) (NextStep, NextReason) {
	step, reason := f.nextProjectionValidity()
	return nextFirst(
		nextRule{f.Fence != NextFenceAbsent, NextUnfinished, nextFence}, // 50
		nextRule{step != NextDone, step, reason},
		nextRule{f.Entry != want, NextWriteEntry, nextEntry},
		nextRule{f.Binding != want && f.Binding != NextNotApplicable, NextWriteBinding, nextBinding},
	)
}

func (f NextFacts) nextSettlement(count int, forward bool) (NextStep, NextReason) {
	terminal, opposite := f.TerminalAbort, f.TerminalForward
	want, publish := NextOriginal, NextPublishAbortTerminal
	if forward {
		terminal, opposite = opposite, terminal
		want, publish = NextResult, NextPublishForwardTerminal
	}
	closing := f.Fence == NextUnlinkUnsynced || f.Fence == NextUnlinked
	names := f
	if f.Entry == NextMissingVersion && f.Asker == NextCommand {
		names.Entry = want // 38b: the command writes it in the last stage.
	}
	projection, projectionReason := names.nextProjectionValidity()
	step, reason := nextFirst(
		nextRule{f.Admission == 0, NextUnfinished, nextAdmission}, // 49, 51
		nextRule{f.Admission != NextExact, NextHold, nextAdmission},
		nextRule{f.Abort == 0 || terminal == 0 || opposite == 0 || f.Disposal == "", NextUnfinished, nextDirection},
		nextRule{opposite != NextAbsent || terminal != NextAbsent && terminal != NextExact, NextHold, nextDirection},
		nextRule{forward && (f.Abort != NextAbsent || f.Disposal != NextNoDisposal), NextHold, nextDirection},
		nextRule{!forward && f.Abort != NextExact && (f.Abort != NextAbsent || terminal == NextExact || f.Disposal != NextNoDisposal), NextHold, nextDirection},
		nextRule{f.Disposal == NextDisposalOther, NextHold, nextDisposal},
		nextRule{closing && terminal != NextExact || forward && terminal == NextExact && count != 18, NextHold, nextTerminal},
		nextRule{f.Entry == NextMissingVersion && f.Asker == "", NextUnfinished, nextAsker},
		nextRule{projection != NextDone, projection, projectionReason},
		nextRule{f.Reserve == 0, NextUnfinished, nextReserve}, // 49f
		nextRule{f.Reserve == NextPending, NextReleaseReserve, nextReserve},
		nextRule{f.Reserve != NextAbsent && f.Reserve != NextExact, NextHold, nextReserve},
	)
	if step != NextDone {
		return step, reason
	}
	if forward {
		step, reason = f.nextForward(count)
	} else {
		step, reason = f.nextAbort(count)
	}
	if step != NextDone {
		if step > NextDone && (terminal == NextExact || forward && count == 18) {
			return NextHold, reason
		}
		return step, reason
	}
	// 33–37, 41b–45. A host or direct start verifies explained projections.
	return nextFirst(
		nextRule{f.Asker == "", NextUnfinished, nextAsker},
		nextRule{f.Asker != NextCommand && f.Asker != NextHost && f.Asker != NextDirect, NextHold, nextAsker},
		nextRule{f.Asker == NextCommand && f.Entry != want, NextWriteEntry, nextEntry},
		nextRule{f.Asker == NextCommand && f.Binding != want && f.Binding != NextNotApplicable, NextWriteBinding, nextBinding},
		nextRule{f.Reserve == NextExact, NextDisposeReserve, nextReserve}, // the reserve goes before the closing line
		nextRule{terminal == NextAbsent, publish, nextTerminal},
		nextRule{f.Fence == NextFenceExact, NextRemoveFence, nextFence},
		nextRule{f.Fence == NextUnlinkUnsynced, NextSyncFenceRemoval, nextFence},
		nextRule{true, NextCloseOperation, nextTerminal},
	)
}

func (f NextFacts) nextAbort(count int) (NextStep, NextReason) {
	return nextFirst(
		nextRule{f.Layout == "" || f.Manifest == "" || f.Reference == "" || f.ReferenceDurable == 0, NextUnfinished, nextLayout}, // 39, 49a
		nextRule{f.Layout != NextSourceLayout || f.Manifest != NextOriginal && f.Manifest != NextEqual, NextHold, nextLayout},
		nextRule{f.Reference != NextOriginal || f.ReferenceDurable != NextExact, NextHold, nextReference},
		nextRule{f.Abort == NextAbsent, NextRecordAbort, nextAbort},                                     // 07–25a, 39, 49b
		nextRule{f.Programs == "" || f.Programs == NextDepartureUnproved, NextUnfinished, nextPrograms}, // 39a–39b, 49e
		nextRule{f.Programs == NextRestricted, NextEndRestricted, nextPrograms},
		nextRule{f.Programs == NextPrivatePG, NextEndPrivatePG, nextPrograms},
		nextRule{f.Programs != NextDeparted && (f.Programs != NextNever || count >= 12), NextHold, nextPrograms},
		nextRule{f.Candidate == "", NextUnfinished, nextCandidate}, // 39c–40c
		nextRule{f.Candidate != NextNoCandidate && f.Candidate != NextPartial && f.Candidate != NextWhole && f.Candidate != NextClean && f.Candidate != NextDirty, NextHold, nextCandidate},
		nextRule{f.Disposal == NextNoDisposal, NextPublishDisposal, nextDisposal}, // 39c, 39d
		nextRule{f.Disposal == NextDisposalTicket && f.Candidate != NextNoCandidate, NextRemoveCandidate, nextDisposal},
		nextRule{f.Candidate != NextNoCandidate, NextHold, nextCandidate},
		nextRule{f.Disposal == NextDisposalTicket || f.Disposal == NextDisposalRemoved, NextSyncDisposal, nextDisposal},
		nextRule{f.Disposal == NextDisposalDurable, NextCompleteDisposal, nextDisposal},
		nextRule{f.Disposal == NextDisposalRemainder, NextSettleRemainder, nextDisposal},
		nextRule{f.Disposal != NextDisposalComplete, NextHold, nextDisposal},
	)
}

func (f NextFacts) nextForward(count int) (NextStep, NextReason) {
	cleanWithoutSQL := f.Candidate == NextClean && f.SQL == NextAbsent
	liveWithoutSQL := f.Programs == NextPrivatePG && f.SQL == NextAbsent
	dirtyRecovery := f.Candidate == NextDirty && (f.Programs == NextRecoveryPending || f.Programs == NextDeparted && f.Layout == NextSourceLayout)
	return nextFirst(
		nextRule{f.Layout == "", NextUnfinished, nextLayout}, // 27–32c, 49d
		// A refused layout can also leave the candidate unreadable, so it holds first.
		nextRule{f.Layout != NextSourceLayout && f.Layout != NextFirstMove && f.Layout != NextSecondMove, NextHold, nextLayout},
		nextRule{f.Candidate == "", NextUnfinished, nextCandidate},
		nextRule{f.Layout == NextSourceLayout && f.Candidate != NextWhole && f.Candidate != NextDirty && f.Candidate != NextClean, NextHold, nextCandidate},
		nextRule{count == 16 && f.Layout != NextSourceLayout, NextHold, nextLayout},
		nextRule{count == 16, NextAppendCommit, nextProgress},                                           // 26–26a
		nextRule{f.Programs == "" || f.Programs == NextDepartureUnproved, NextUnfinished, nextPrograms}, // 27–28e, 49e
		nextRule{f.Layout != NextSourceLayout && f.Programs != NextDeparted, NextHold, nextPrograms},
		nextRule{f.Programs == NextRestricted, NextEndRestricted, nextPrograms},
		nextRule{dirtyRecovery && f.SQL == 0, NextUnfinished, nextSQL},
		nextRule{dirtyRecovery && f.SQL != 0 && f.SQL != NextAbsent && f.SQL != NextExact, NextHold, nextSQL},
		nextRule{f.Programs == NextRecoveryPending && f.Candidate == NextClean && f.SQL == 0, NextUnfinished, nextSQL},
		nextRule{f.Programs == NextRecoveryPending && (f.Candidate != NextClean || cleanWithoutSQL), NextRecoverCandidate, nextPrograms},
		nextRule{f.Programs != NextPrivatePG && f.Programs != NextDeparted, NextHold, nextPrograms},
		nextRule{f.Programs == NextDeparted && f.Layout == NextSourceLayout && (f.Candidate == NextDirty || cleanWithoutSQL), NextRecoverCandidate, nextCandidate},
		nextRule{f.SQL == 0, NextUnfinished, nextSQL},
		nextRule{liveWithoutSQL && count != 17, NextHold, nextSQL},
		nextRule{liveWithoutSQL && f.PGLaunchedHere == NextExact, NextPersistSQL, nextSQL},
		nextRule{liveWithoutSQL && f.PGLaunchedHere == NextAbsent, NextEndPrivatePG, nextPrograms},
		nextRule{liveWithoutSQL && f.PGLaunchedHere == 0, NextUnfinished, nextPrograms},
		nextRule{liveWithoutSQL, NextHold, nextPrograms},
		nextRule{f.SQL != NextExact, NextHold, nextSQL},
		nextRule{f.Programs == NextPrivatePG, NextEndPrivatePG, nextPrograms},
		nextRule{f.Layout != NextSecondMove && f.Candidate != NextClean || f.Layout == NextSecondMove && f.Candidate != NextNoCandidate, NextHold, nextCandidate}, // 28f–28h
		nextRule{f.Settings == 0, NextUnfinished, nextSettings},
		nextRule{f.Layout == NextSourceLayout && f.Settings == NextPending, NextRestoreSettings, nextSettings},
		nextRule{f.Settings != NextExact, NextHold, nextSettings},
		nextRule{f.Ticket == 0, NextUnfinished, nextTicket},
		nextRule{f.Layout == NextSourceLayout && f.Ticket == NextAbsent, NextPublishTicket, nextTicket},
		nextRule{f.Ticket != NextExact, NextHold, nextTicket},
		nextRule{f.Manifest == "" || f.Reference == "", NextUnfinished, nextManifest}, // 29–32c
		nextRule{f.Manifest != NextOriginal && f.Manifest != NextResult && f.Manifest != NextEqual, NextHold, nextManifest},
		nextRule{f.Layout != NextSecondMove && (f.Manifest == NextResult || f.Reference != NextOriginal), NextHold, nextLayout},
		nextRule{f.ReferenceDurable == 0, NextUnfinished, nextReference},
		nextRule{f.Layout != NextSecondMove && f.ReferenceDurable != NextExact, NextHold, nextReference},
		nextRule{f.Layout == NextSourceLayout, NextMoveSource, nextLayout},
		nextRule{f.LayoutDurable == 0, NextUnfinished, nextLayout},
		nextRule{f.Layout == NextFirstMove && f.LayoutDurable == NextPending, NextSyncSource, nextLayout},
		nextRule{f.Layout == NextSecondMove && f.LayoutDurable == NextPending, NextSyncCandidate, nextLayout},
		nextRule{f.LayoutDurable != NextExact, NextHold, nextLayout},
		nextRule{f.Layout == NextFirstMove, NextMoveCandidate, nextLayout},
		nextRule{f.Manifest == NextOriginal && (f.Reference != NextOriginal || f.ReferenceDurable != NextExact), NextHold, nextReference},
		nextRule{f.Manifest == NextOriginal, NextPublishManifest, nextManifest},
		nextRule{f.Reference == NextOriginal && f.ReferenceDurable == NextExact, NextAdvanceReference, nextReference},
		nextRule{f.Reference == NextResult && f.ReferenceDurable == NextPending, NextSyncReference, nextReference},
		nextRule{f.Reference != NextResult || f.ReferenceDurable != NextExact, NextHold, nextReference},
		nextRule{count == 17, NextAppendLanding, nextProgress},
	)
}
