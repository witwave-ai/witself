package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// Ending is what a run knows when it has taken its last step. The admission gives already_installed as Cause.
// The caller gives nothing_pending, without a set and an open update, also after it corrected a closed update's names.
type Ending struct {
	Command   update.ResultCommand
	Operation string // Set once the run has tried the opening line, or has found an open update that it may continue.
	Canceled  bool   // The work was stopped.
	Discarded bool   // DiscardResult.Read says that this run's discard happened.
	Held      bool   // Forwarded.Held, or the last step of Forwarded or of Settlement is NextHold.
	Cause     error  // The refusal or the first error of the run.
}

// Answer is the one outcome of a run.
type Answer struct {
	Token             update.ResultToken
	Reason            update.ResultReason
	Success           bool
	Operation         string // The ID that was read; empty for a refusal before any update.
	Installed, Target string // Release tags; empty if not read.
	Object            string
}

// finalReadings are the last questions. journal, settled and activating observe anew; tags and hold use the last observation.
type finalReadings struct {
	final      func(context.Context) (port.Final, error)
	readSwitch func(context.Context, port.Subject) (port.Switch, error)
	journal    func(context.Context, port.Switch) (update.DiscardImage, error)
	settled    func(context.Context, port.Switch, update.NextOperation) (update.SettlementObservation, error)
	activating func(context.Context) (bool, error)
	tags       func(context.Context, port.Switch) (installed, target string)
	hold       func(context.Context) error
}

var (
	// errFinalObservation marks an observation that failed and so ended the session.
	errFinalObservation = errors.New("update final observation failed")

	finalPresent    = map[bool]update.ResultPredicate{true: update.ResultPresent}
	finalDirections = map[update.DiscardImage]update.ResultDirection{
		update.DiscardImageNone: update.ResultDirectionAbort, update.DiscardImagePrepared: update.ResultDirectionAbort,
		update.DiscardImageFaulted: update.ResultDirectionAbort, update.DiscardImageBound: update.ResultDirectionHeld,
		update.DiscardImageCommitted: update.ResultDirectionForward,
	}
	finalReasons = map[update.ResultToken]update.ResultReason{
		update.ResultUpdatedNotReady: update.ReasonSettlementUnfinished, update.ResultNotUpdated: update.ReasonStepFailed,
		update.ResultNotUpdatedNotReady: update.ReasonStepFailed, update.ResultHeld: update.ReasonActivationPending,
		update.ResultUnfinished: update.ReasonStateUnclear,
	}
)

// finish takes the word from what is read now, never from what the run remembers.
func finish(ctx context.Context, read finalReadings, ending Ending) Answer {
	final, err := read.final(ctx)
	opening, seen := final.Opening, final.Switch
	stands, fenced := opening.Closed || opening.Operation == update.NextOpen, opening.Fence != update.NextFenceAbsent
	own := stands && opening.Subject.ID == ending.Operation
	switch {
	case err != nil || !stands:
	case !opening.Closed:
		seen, err = read.readSwitch(ctx, opening.Subject)
	case fenced:
		err = &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	case final.Direction == "":
		err = &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable}
	}
	answer := Answer{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear, Operation: opening.Subject.ID}
	var image update.DiscardImage
	var settlement update.SettlementObservation
	var activating bool
	if err == nil { // A failed reading of the cell has asked the holds itself.
		if !own {
			activating, err = read.activating(ctx)
		} else if image, err = read.journal(ctx, seen); err == nil && opening.Closed {
			settlement, err = read.settled(ctx, seen, final.Direction)
			settlement.CandidateDeparture, settlement.Stopped = update.ResultPresent, finalPresent[final.Stopped == nil]
		}
		if !errors.Is(err, errFinalObservation) {
			if stands {
				answer.Installed, answer.Target = read.tags(ctx, seen)
			}
			if read.hold(ctx) != nil {
				err = &update.Refusal{Token: update.ResultUnfinished, Reason: update.ReasonLockLost}
			}
		}
	}
	var discard discardRefusal
	var refusal *update.Refusal
	discarding := errors.As(ending.Cause, &discard)
	switch {
	case err != nil:
		answer.Reason = update.ReasonRecordsNotReadable
		if errors.As(err, &refusal) {
			answer.Reason = refusal.Reason
		}
	// Beside an idle log no typed ID can match, so the admission speaks before the consent.
	case discard.admission == update.DiscardNothingToDiscard:
		answer.Token, answer.Reason = update.ResultRefused, update.ReasonNothingToDiscard
	case discard.admission == update.DiscardAlreadyCommitted:
		answer.Token, answer.Reason = update.ResultRefused, update.ReasonUpdateCommitted
	case discard == discardRefusal{update.DiscardOperationRequired, update.DiscardAdmissionNoConsent}:
		answer.Token, answer.Reason = update.ResultRefused, update.ReasonOperationMismatch
	case discarding:
	case own:
		journal := update.JournalResultObservation{Direction: finalDirections[image], Comparison: finalPresent[image != update.DiscardImageUnknown]}
		faulted := image == update.DiscardImageFaulted
		answer.Token, answer.Success = update.FinalUpdateResult(ending.Command, journal, settlement, ending.Discarded && faulted)
		answer.Reason = finalReasons[answer.Token]
		switch {
		case answer.Token == update.ResultUpdatedNotReady && ending.Held:
			answer.Reason = update.ReasonDataHeld
		case answer.Reason == update.ReasonStepFailed && faulted: // Also when another run has discarded the update.
			answer.Reason = update.ReasonDiscarded
		case answer.Reason == update.ReasonStepFailed && ending.Canceled:
			answer.Reason = update.ReasonStopped
		case image == update.DiscardImageUnknown && errors.As(final.Stopped, &refusal) && refusal.Reason == update.ReasonProcessAlive:
			answer.Reason = update.ReasonProcessAlive
		}
	case ending.Operation == "" && !activating && opening.Operation != update.NextOpen && (opening.Operation == "" || !fenced) && errors.As(ending.Cause, &refusal):
		return Answer{Token: refusal.Token, Reason: refusal.Reason, Object: refusal.Object}
	}
	return answer
}
