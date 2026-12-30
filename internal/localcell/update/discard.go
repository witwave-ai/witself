package update

// DiscardOperation identifies an operation from a fresh, complete observation.
// The zero value supplies no operation evidence.
type DiscardOperation struct {
	ID         string
	Generation int
}

// DiscardConsent authorizes exactly the observed operation and generation. The
// caller asks for consent and admission before it repairs or normalizes anything.
type DiscardConsent struct{ operation DiscardOperation }

// OperationForDiscard returns the operation authorized by this consent.
func (c DiscardConsent) OperationForDiscard() DiscardOperation { return c.operation }

// DiscardConsentReason is the value-free outcome of checking the person's words.
type DiscardConsentReason uint8

// DiscardConsentGranted through DiscardOperationRequired are consent outcomes.
const (
	DiscardConsentGranted DiscardConsentReason = iota + 1
	DiscardConfirmRequired
	DiscardOperationRequired
)

// ConsentToDiscard compares the person's exact words with the observed operation.
func ConsentToDiscard(operation, confirmation string, observed DiscardOperation) (DiscardConsent, DiscardConsentReason) {
	switch {
	case confirmation != "discard-pending-update":
		return DiscardConsent{}, DiscardConfirmRequired
	case operation != observed.ID, !ValidOperationIdentifier(operation, uint64(observed.Generation)):
		return DiscardConsent{}, DiscardOperationRequired
	default:
		return DiscardConsent{operation: observed}, DiscardConsentGranted
	}
}

// DiscardImage classifies the operation's journal image after complete comparison.
type DiscardImage uint8

// DiscardImageUnknown through DiscardImageCommitted are the journal classes.
const (
	DiscardImageUnknown DiscardImage = iota
	DiscardImageNone
	DiscardImagePrepared
	DiscardImageBound
	DiscardImageFaulted
	DiscardImageCommitted
)

// DiscardJournal carries the classified image, observed operation, row binding
// and binding independently recomputed for the operation.
type DiscardJournal struct {
	Image                       DiscardImage
	Operation                   DiscardOperation
	RowBinding, ExpectedBinding string
}

// DiscardAdmission answers whether a caller may attempt the one replacement.
type DiscardAdmission uint8

// DiscardAdmissionUnknown through DiscardAlreadyCommitted are admission outcomes.
const (
	DiscardAdmissionUnknown DiscardAdmission = iota
	DiscardAdmissionGranted
	DiscardAdmissionNoConsent
	DiscardNothingToDiscard
	DiscardAlreadyCommitted
)

// AdmitDiscard grants one replacement of the exact bound image.
func AdmitDiscard(consent DiscardConsent, journal DiscardJournal) DiscardAdmission {
	switch {
	case consent == (DiscardConsent{}):
		return DiscardAdmissionNoConsent
	case journal.Image == DiscardImageNone, journal.Image == DiscardImagePrepared, journal.Image == DiscardImageFaulted:
		// Old, staged and faulted images can all occur during abort settlement.
		return DiscardNothingToDiscard
	case journal.Image == DiscardImageCommitted:
		return DiscardAlreadyCommitted
	case journal.Image == DiscardImageBound && journal.matchesDiscard(consent):
		return DiscardAdmissionGranted
	default:
		return DiscardAdmissionUnknown
	}
}

// DiscardReadback describes the surviving image after the attempted replacement.
type DiscardReadback uint8

// DiscardReadUnknown through DiscardReadStillBound are readback outcomes.
const (
	DiscardReadUnknown DiscardReadback = iota
	DiscardReadHappened
	DiscardReadStillBound
)

// ReadDiscard classifies the exact operation from a definitive fresh observation.
// After an inconclusive publication only an independent holder who synchronizes
// and rereads can supply a definitive observation. Readback grants no retry.
func ReadDiscard(consent DiscardConsent, journal DiscardJournal, definitive bool) DiscardReadback {
	if !definitive || consent == (DiscardConsent{}) || !journal.matchesDiscard(consent) {
		return DiscardReadUnknown
	}
	switch journal.Image {
	case DiscardImageFaulted:
		return DiscardReadHappened
	case DiscardImageBound:
		return DiscardReadStillBound
	default:
		return DiscardReadUnknown
	}
}

func (j DiscardJournal) matchesDiscard(consent DiscardConsent) bool {
	return j.Operation == consent.operation && j.RowBinding == j.ExpectedBinding && ValidDigest(j.RowBinding)
}
