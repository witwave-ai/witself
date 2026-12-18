package trust

import "encoding/json"

// InstallationRecords holds the encoded initial journal, state, and channel receipt.
type InstallationRecords struct {
	Journal []byte
	State   []byte
	Receipt []byte
}

// InitialInstallationRecords encodes the initial private records as three
// independently owned byte slices.
func InitialInstallationRecords() (InstallationRecords, error) {
	journal, err := json.Marshal(HandoffJournal{
		Version:     1,
		Generations: map[string]HandoffRecord{},
	})
	if err != nil || len(journal) > maxStateBytes {
		return InstallationRecords{}, ReasonStateInvalid
	}

	state, err := json.Marshal(emptyState())
	if err != nil || len(state) > maxStateBytes || len(undeclaredChannelReceipt) > maxStateBytes {
		return InstallationRecords{}, ReasonStateInvalid
	}

	return InstallationRecords{
		Journal: journal,
		State:   state,
		Receipt: []byte(undeclaredChannelReceipt),
	}, nil
}
