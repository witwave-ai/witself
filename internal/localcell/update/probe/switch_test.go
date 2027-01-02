package probe

import "testing"

func TestSwitchNext(t *testing.T) {
	for _, row := range []struct {
		name   string
		moment LiveMoment
		want   [4]SwitchNext
	}{
		{"before_intent", BeforeIntent, [4]SwitchNext{SwitchStopHere, SwitchGiveUp, SwitchCommit, SwitchStopHere}},
		{"before_commit", BeforeCommit, [4]SwitchNext{SwitchStopHere, SwitchHold, SwitchForward, SwitchStopHere}},
		{"missing_moment", 0, [4]SwitchNext{SwitchStopHere, SwitchStopHere, SwitchStopHere, SwitchStopHere}},
		{"unknown_moment", 255, [4]SwitchNext{SwitchStopHere, SwitchStopHere, SwitchStopHere, SwitchStopHere}},
	} {
		t.Run(row.name, func(t *testing.T) {
			for i, publication := range []struct {
				name   string
				status SwitchPublication
			}{
				{"unproved", SwitchUnproved}, {"not_replaced", SwitchNotReplaced}, {"replaced", SwitchReplaced}, {"unknown", 255},
			} {
				t.Run(publication.name, func(t *testing.T) {
					if got := nextSwitch(row.moment, publication.status); got != row.want[i] {
						t.Fatalf("next step = %v, want %v", got, row.want[i])
					}
				})
			}
		})
	}
}
