package run

import "github.com/witwave-ai/witself/internal/localcell/update"

// EndingOf says what a run knows after its last step. Recovery and apply hand in the zero DiscardResult.
// started is the ID of an update that this very run has tried to open, or empty.
//
// Opening was read before the last step, so an update that this run has closed still has its ID there, and one
// that was closed before has none. Settlement can be older than Forwarded, but one that holds ends the loop.
// A run that only moved the names of a closed update answers nothing_pending, with a set too,
// and so does a closed update whose journal an ordinary installation has changed since.
func EndingOf(command update.ResultCommand, started string, discard DiscardResult, result Reconciled, canceled bool, cause error) Ending {
	ending := Ending{
		Command: command, Operation: started, Canceled: canceled, Cause: cause,
		Discarded: discard.Read == update.DiscardReadHappened,
		Held:      result.Forwarded.Held || result.Forwarded.Step == update.NextHold || result.Settlement.Step == update.NextHold,
	}
	switch update.NextOpen {
	case result.Opening.Operation:
		ending.Operation = result.Opening.Subject.ID
	case discard.Opening.Operation:
		ending.Operation = discard.Opening.Subject.ID
	}
	if cause != nil || ending.Operation != "" {
		return ending
	}
	// Every other mark leaves the cause empty, and the answer is state_unclear.
	switch result.Opening.Mark {
	case update.NextAbsent:
		ending.Cause = &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonNothingPending}
	case update.NextExact:
		ending.Cause = &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonCellDiffers}
	}
	return ending
}
