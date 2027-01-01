package update

import "testing"

// Each phase has the words for a taken operation lock beside an open update, for
// an end that is not reached and for one that is. Only a closed update whose two
// names are the wanted ones has reached its end.
func TestJudgeUpdateStatus(t *testing.T) {
	type words struct {
		token  ResultToken
		reason ResultReason
	}
	nothing, busyWords := words{}, words{"unfinished", "busy"}
	unread, unclear := words{"unfinished", "records_not_readable"}, words{"unfinished", "state_unclear"}
	held := words{"held", "activation_pending"}
	names := []NextVersion{"", NextOriginal, NextResult, NextEqual, NextNotApplicable, NextMissingVersion, NextOtherVersion}
	rows, asked := []struct {
		name                 string
		phase                StatusPhase
		taken, before, ended words
		want                 NextVersion
	}{
		{"unread", StatusUnread, busyWords, unread, unread, ""},
		{"none", StatusNone, nothing, nothing, nothing, ""},
		{"moving", StatusMoving, busyWords, busyWords, busyWords, ""},
		{"unclear", StatusUnclear, busyWords, unclear, unclear, ""},
		{"removal", StatusRemoval, nothing, nothing, nothing, ""},
		{"stopped", StatusStopped, busyWords, words{"not_updated_not_ready", "step_failed"}, words{"not_updated", "step_failed"}, "original"},
		{"discarded", StatusDiscarded, busyWords, words{"not_updated_not_ready", "discarded"}, words{"not_updated", "discarded"}, "original"},
		{"held", StatusHeld, busyWords, held, held, ""},
		{"committed", StatusCommitted, busyWords, words{"updated_not_ready", "settlement_unfinished"}, words{"updated", ""}, "result"},
	}, 0
	if len(rows) != int(StatusCommitted)+1 {
		t.Fatalf("%d rows for %d phases", len(rows), StatusCommitted+1)
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			ends := 0
			for _, closed := range []bool{false, true} {
				for _, busy := range []bool{false, true} {
					for _, entry := range names {
						for _, binding := range names {
							want := row.before
							switch {
							case busy && !closed:
								want = row.taken
							case closed && row.want != "" && entry == row.want && (binding == row.want || binding == "not applicable"):
								want = row.ended
								ends++
							}
							var got words
							got.token, got.reason = JudgeUpdateStatus(StatusReading{Phase: row.phase, Closed: closed}, entry, binding, busy)
							if got != want {
								t.Errorf("closed %t, busy %t, entry %q, binding %q: %v, want %v", closed, busy, entry, binding, got, want)
							}
							if got != nothing && !ResultReasonFits(got.token, got.reason) {
								t.Errorf("%v is not in the closed table", got)
							}
							asked++
						}
					}
				}
			}
			if wantEnds := map[bool]int{true: 4}[row.want != ""]; ends != wantEnds {
				t.Errorf("%d ends are reached, want %d", ends, wantEnds)
			}
		})
	}
	if !t.Failed() && asked != 9*2*2*7*7 {
		t.Errorf("%d questions, want the whole product", asked)
	}
	t.Run("without_descriptor", func(t *testing.T) {
		if token, reason := JudgeUpdateStatus(StatusReading{Phase: StatusCommitted, Closed: true}, NextResult, NextNotApplicable, false); token != "updated" || reason != "" {
			t.Errorf("a binding that is not applicable gives %q, %q", token, reason)
		}
	})
	t.Run("unknown_phase", func(t *testing.T) {
		if token, reason := JudgeUpdateStatus(StatusReading{Phase: StatusCommitted + 1, Closed: true}, NextResult, NextResult, false); token != "unfinished" || reason != "records_not_readable" {
			t.Errorf("an unknown phase gives %q, %q", token, reason)
		}
	})
}
