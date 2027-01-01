package run

import (
	"context"
	"errors"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

type discardRequest struct {
	operation    string
	confirmation string
	readJournal  func(context.Context) (update.DiscardJournal, error)
}

type discardRefusal struct {
	reason    update.DiscardConsentReason
	admission update.DiscardAdmission
}

func (discardRefusal) Error() string { return "update discard refused" }

func normalize(ctx context.Context, settle func(context.Context, port.Subject) (port.Opening, error), discard *discardRequest) (port.Opening, update.DiscardConsent, error) {
	opening, err := settle(ctx, port.Subject{})
	var consent update.DiscardConsent
	if err != nil {
		return opening, consent, err
	}
	if discard != nil {
		consent, err = checkDiscard(ctx, opening, discard)
		if err != nil {
			return opening, consent, err
		}
	}
	subject := opening.Subject
	if subject == (port.Subject{}) {
		return opening, consent, nil
	}
	// Allow the prefix settlement, the fence settlement and the quiet reading.
	for range 3 {
		opening, err = settle(ctx, subject)
		if err != nil || !opening.Changed {
			return opening, consent, err
		}
	}
	return opening, consent, errors.New("update normalization did not settle")
}

func checkDiscard(ctx context.Context, opening port.Opening, request *discardRequest) (update.DiscardConsent, error) {
	consent, reason := update.ConsentToDiscard(request.operation, request.confirmation, update.DiscardOperation(opening.Subject))
	switch {
	case reason == update.DiscardConfirmRequired:
		return update.DiscardConsent{}, discardRefusal{reason, update.DiscardAdmissionNoConsent}
	case opening.Mark == update.NextAbsent && opening.Fence == update.NextFenceAbsent &&
		(opening.Closed || opening.Operation == update.NextNoOperation):
		return update.DiscardConsent{}, discardRefusal{reason, update.DiscardNothingToDiscard}
	case opening.Operation != update.NextOpen:
		return update.DiscardConsent{}, discardRefusal{reason, update.DiscardAdmissionUnknown}
	case reason != update.DiscardConsentGranted:
		return update.DiscardConsent{}, discardRefusal{reason, update.DiscardAdmissionNoConsent}
	}
	journal, err := request.readJournal(ctx)
	if err != nil {
		return update.DiscardConsent{}, discardRefusal{reason, update.DiscardAdmissionUnknown}
	}
	admission := update.AdmitDiscard(consent, journal)
	if admission != update.DiscardAdmissionGranted {
		return update.DiscardConsent{}, discardRefusal{reason, admission}
	}
	return consent, nil
}
