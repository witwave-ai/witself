package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// ApplyRequest describes the release set and the installation's registration reader.
type ApplyRequest struct {
	Directory, Tag   string
	Roots            []trust.PublicKey
	Clock            trust.Clock
	ReadRegistration func(context.Context) (string, string, error)
}

// ApplyMayStart, ApplyUpdateOpen and ApplyNamesDue describe what admission authorized.
const (
	ApplyMayStart   = admissionMayStart
	ApplyUpdateOpen = admissionUpdateOpen
	ApplyNamesDue   = admissionNamesDue
)

// ApplyResult keeps the admission outcome and any answer from reconciliation.
type ApplyResult struct {
	Kind       admissionKind
	Reconciled Reconciled
}

// Apply admits a set and reconciles existing work under the caller's holds.
func Apply(work, operation context.Context, local port.Local, session trust.UpdateSession, request ApplyRequest) (ApplyResult, error) {
	return apply(work, operation, local, session, request, admitUpdate, Reconcile)
}

func apply(work, operation context.Context, local port.Local, session trust.UpdateSession, request ApplyRequest,
	admit func(context.Context, port.Local, trust.UpdateSession, admissionRequest) (admissionAnswer, error),
	reconcileStep func(context.Context, port.Local, trust.UpdateSession) (Reconciled, error)) (ApplyResult, error) {
	answer, err := admit(work, local, session, admissionRequest{
		directory: request.Directory, tag: request.Tag, roots: request.Roots, clock: request.Clock,
		readRegistration: request.ReadRegistration,
	})
	if err != nil {
		return ApplyResult{}, err
	}
	result := ApplyResult{Kind: answer.kind}
	if answer.kind == admissionUpdateOpen || answer.kind == admissionNamesDue {
		result.Reconciled, err = reconcileStep(operation, local, session)
	}
	return result, err
}

// DiscardAndAbort asks once for discard and reconciles a proved abort under the same holds.
func DiscardAndAbort(work, operation context.Context, local port.Local, session trust.UpdateSession, request DiscardRequest) (DiscardResult, Reconciled, error) {
	return discardAndAbort(work, operation, local, session, request, Discard, Reconcile)
}

func discardAndAbort(work, operation context.Context, local port.Local, session trust.UpdateSession, request DiscardRequest,
	discard func(context.Context, context.Context, port.Local, trust.UpdateSession, DiscardRequest) (DiscardResult, error),
	reconcileStep func(context.Context, port.Local, trust.UpdateSession) (Reconciled, error)) (DiscardResult, Reconciled, error) {
	discarded, err := discard(work, operation, local, session, request)
	if err != nil {
		var refusal discardRefusal
		if !errors.As(err, &refusal) || refusal.admission != update.DiscardNothingToDiscard || discarded.Opening.Operation != update.NextOpen {
			return discarded, Reconciled{}, err
		}
	} else if discarded.Read != update.DiscardReadHappened {
		return discarded, Reconciled{}, errDiscardUnproved
	}
	reconciled, reconcileErr := reconcileStep(operation, local, session)
	if err == nil {
		err = reconcileErr
	} else if reconcileErr != nil {
		err = errors.Join(err, reconcileErr)
	}
	return discarded, reconciled, err
}
