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
	pairs, _, err := settledActivationPairs(read.id, read.journal)
	return pairs, err
}

// RegistrationActivation is a comparable observation of the settled journal
// and the installation entry. The entry's kind and text stay private.
type RegistrationActivation struct {
	ActivationPairs
	EntryRead bool
	entry     installationEntryFound
	explained bool
}

// EntryMatches reports whether the entry was read and explained by the journal.
func (a RegistrationActivation) EntryMatches() bool {
	return a.EntryRead && a.explained
}

// ReadRegistrationActivation reads the settled journal and entry without
// taking a lock or following the entry. An entry read failure leaves EntryRead
// false. Journal and installation failures are returned as errors.
func ReadRegistrationActivation(root, expectedInstallationID string) (RegistrationActivation, error) {
	return readRegistrationActivation(root, expectedInstallationID, readRunningHostEntry)
}

func readRegistrationActivation(root, expectedInstallationID string, readEntry func(string) (installationEntryFound, error)) (RegistrationActivation, error) {
	var observed RegistrationActivation
	var journalErr error
	err := readInstallation(root, func(id string) error {
		if id != expectedInstallationID {
			return ReasonInstallationInvalid
		}
		entry, entryErr := readEntry(root)
		observed.entry, observed.EntryRead = entry, entryErr == nil
		// Keep the entry in the sample even when the journal cannot explain it.
		journal, err := loadHandoff(root)
		if err != nil {
			journalErr = err
			return nil
		}
		pairs, row, err := settledActivationPairs(id, journal)
		if err != nil {
			journalErr = err
			return nil
		}
		observed.ActivationPairs = pairs
		observed.explained = hostEntryMatches(root, entry, row.Receipt, predecessorReceipt(journal, pairs.Predecessor))
		return nil
	})
	if err != nil {
		return RegistrationActivation{}, reasonOf(err)
	}
	if journalErr != nil {
		return observed, reasonOf(journalErr)
	}
	return observed, nil
}

func settledActivationPairs(id string, journal HandoffJournal) (ActivationPairs, HandoffRecord, error) {
	active, row, err := settledHostActivation(journal)
	if err != nil {
		return ActivationPairs{}, HandoffRecord{}, err
	}
	return ActivationPairs{
		InstallationID: id, JournalRevision: journal.Revision,
		Active: HandoffPredecessor{Generation: active, Revision: row.Revision}, Predecessor: *row.Predecessor,
	}, row, nil
}
