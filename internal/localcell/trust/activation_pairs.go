package trust

// ActivationPairs is a read-only observation of an installation's selection.
// JournalRevision counts journal writes. The two pairs carry row revisions.
type ActivationPairs struct {
	InstallationID  string
	JournalRevision uint64
	Active          HandoffPredecessor
	Predecessor     HandoffPredecessor
}

// ReadActivationPairs observes the settled journal for an installation without
// taking its lifetime lock or validating any generation's payload.
func ReadActivationPairs(root, expectedInstallationID string) (ActivationPairs, error) {
	read, err := readHostJournal(root)
	if err != nil {
		return ActivationPairs{}, err
	}
	if read.id != expectedInstallationID {
		return ActivationPairs{}, ReasonInstallationInvalid
	}
	active, row, err := settledHostActivation(read.journal)
	if err != nil {
		return ActivationPairs{}, err
	}
	return ActivationPairs{
		InstallationID: read.id, JournalRevision: read.journal.Revision,
		Active: HandoffPredecessor{Generation: active, Revision: row.Revision}, Predecessor: *row.Predecessor,
	}, nil
}
