package trust

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

func TestInitialInstallationRecords(t *testing.T) {
	const wantJournal = `{"generations":{},"revision":0,"version":2}`
	const wantReceipt = `{"channel":"unmanaged","revision":0}`
	wantState := StateSnapshot{
		FormatVersion: 1,
		Releases:      map[string]ReleaseRecord{},
		Installed:     map[string]InstalledRecord{},
	}
	wantStateBytes, err := json.Marshal(wantState)
	if err != nil {
		t.Fatal("could not encode expected state")
	}

	initial := func(t *testing.T) InstallationRecords {
		t.Helper()
		records, err := InitialInstallationRecords()
		if err != nil {
			t.Fatal("could not encode initial installation records")
		}
		return records
	}

	t.Run("journal", func(t *testing.T) {
		if !bytes.Equal(initial(t).Journal, []byte(wantJournal)) {
			t.Fatal("initial journal differs from the expected compact encoding")
		}
	})

	t.Run("state", func(t *testing.T) {
		raw := initial(t).State
		if !bytes.Equal(raw, wantStateBytes) {
			t.Fatal("initial state differs from the expected compact encoding")
		}
		var decoded StateSnapshot
		if err := json.Unmarshal(raw, &decoded); err != nil {
			t.Fatal("could not decode initial state")
		}
		if !reflect.DeepEqual(decoded, wantState) {
			t.Fatal("decoded initial state differs from the explicit format-1 state")
		}
		if !reflect.DeepEqual(decoded, emptyState()) {
			t.Fatal("decoded initial state differs from the existing empty state")
		}
	})

	t.Run("receipt", func(t *testing.T) {
		if !bytes.Equal(initial(t).Receipt, []byte(wantReceipt)) {
			t.Fatal("initial receipt differs from the exact undeclared encoding")
		}
	})

	t.Run("independent", func(t *testing.T) {
		check := func(records InstallationRecords, want [3][]byte) {
			t.Helper()
			if !bytes.Equal(records.Journal, want[0]) {
				t.Fatal("journal bytes differ from expectation")
			}
			if !bytes.Equal(records.State, want[1]) {
				t.Fatal("state bytes differ from expectation")
			}
			if !bytes.Equal(records.Receipt, want[2]) {
				t.Fatal("receipt bytes differ from expectation")
			}
		}

		want := [3][]byte{[]byte(wantJournal), wantStateBytes, []byte(wantReceipt)}
		first, second := initial(t), initial(t)
		check(first, want)
		check(second, want)

		changed := want
		for i, record := range [3][]byte{first.Journal, first.State, first.Receipt} {
			changed[i] = bytes.Clone(want[i])
			for j := range record {
				record[j] ^= 0xff
				changed[i][j] ^= 0xff
			}
			check(first, changed)
			check(second, want)
			check(initial(t), want)
		}
	})
}
