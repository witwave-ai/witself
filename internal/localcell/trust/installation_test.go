package trust

import (
	"maps"
	"testing"
)

func TestAdmitInstalledRows(t *testing.T) {
	activeDocument := digestBytes([]byte("active"))
	historyDocument := digestBytes([]byte("history"))
	for _, tc := range []struct {
		name string
		edit func(HandoffJournal, *StateSnapshot)
		want error
	}{
		{name: "covered"},
		{name: "missing_history_record", edit: func(j HandoffJournal, s *StateSnapshot) {
			row := j.Generations["history"]
			row.StagingAnchor.Installed = installedCommitment(InstalledRecord{})
			j.Generations["history"] = row
			delete(s.Installed, historyDocument)
		}, want: ReasonInstallationRegressed},
		{name: "changed_history_record", edit: func(_ HandoffJournal, s *StateSnapshot) {
			record := s.Installed[historyDocument]
			record.Arch = "arm64"
			s.Installed[historyDocument] = record
		}, want: ReasonInstallationRegressed},
		{name: "root_below_history", edit: func(_ HandoffJournal, s *StateSnapshot) {
			s.RootSequence--
		}, want: ReasonInstallationRegressed},
		{name: "delegation_below_active", edit: func(_ HandoffJournal, s *StateSnapshot) {
			s.DelegationSequence--
		}, want: ReasonInstallationRegressed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			active := InstalledRecord{RootSequence: 1, DelegationSequence: 3}
			history := InstalledRecord{RootSequence: 2, DelegationSequence: 1, Arch: "amd64"}
			journal := HandoffJournal{Generations: map[string]HandoffRecord{
				"active":  {State: "activated", StagingAnchor: HandoffAnchor{Document: activeDocument, Installed: installedCommitment(active)}},
				"history": {State: "superseded", StagingAnchor: HandoffAnchor{Document: historyDocument, Installed: installedCommitment(history)}},
			}}
			state := StateSnapshot{RootSequence: 2, DelegationSequence: 3, Installed: map[string]InstalledRecord{
				activeDocument:  active,
				historyDocument: history,
			}}
			if tc.edit != nil {
				tc.edit(journal, &state)
			}
			rows := maps.Clone(journal.Generations)
			installed := maps.Clone(state.Installed)
			if err := admitInstalledRows(journal, state); err != tc.want {
				t.Fatalf("admitInstalledRows = %v, want %v", err, tc.want)
			}
			if !maps.Equal(journal.Generations, rows) || !maps.Equal(state.Installed, installed) {
				t.Fatal("admitInstalledRows changed its inputs")
			}
		})
	}
}
