package trust

// UpdatePublicationRecord identifies one protected update record.
type UpdatePublicationRecord uint8

// Protected records that the update session may replace.
const (
	UpdatePublicationHandoff UpdatePublicationRecord = iota + 1
	UpdatePublicationTrustState
)

// UpdatePublicationCheck compares the exact images. Zero means no comparison.
type UpdatePublicationCheck uint8

// Results of comparing the named record to the expected images.
const (
	UpdatePublicationOld UpdatePublicationCheck = iota + 1
	UpdatePublicationNew
	UpdatePublicationOther
	UpdatePublicationUnreadable
)

// UpdatePublicationStages records entry into the pending operation and completed stages.
type UpdatePublicationStages struct {
	Attempted, PartialWrite, FullWrite, FileSynced, Closed bool
	RenameTried                                            bool
	Renamed, ParentOpened, ParentSynced, Reopened          bool
	Check                                                  UpdatePublicationCheck
}

// UpdateSwitchOutcome classifies an independent readback of a switch step.
type UpdateSwitchOutcome uint8

// A switch without proof does not confer authority to continue.
const (
	UpdateSwitchUnproved UpdateSwitchOutcome = iota
	UpdateSwitchNotReplaced
	UpdateSwitchReplaced
)

// UpdatePublicationEvidence is detached. Only the author has a nonzero Attempt.
// Holds certifies both session checks. Absent priors have a zero digest.
type UpdatePublicationEvidence struct {
	Record       UpdatePublicationRecord
	Prior, Next  [32]byte
	PriorPresent bool
	Attempt      uint64
	Holds        bool
	Stages       UpdatePublicationStages
	FirstError   error
}
