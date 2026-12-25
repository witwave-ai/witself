//go:build unix

package trust

import "testing"

// funnelJournal builds an unsaved version 2 journal from a table that maps each
// generation name to its state. LC-JOURNAL-FUNNEL1 introduced it so that tests
// which need a whole journal choose its version in one place; LC-JOURNAL-SWAP1
// moved it to version 2. Callers that then save must set Revision themselves
// (the codec refuses revision 0 with any rows).
func funnelJournal(rows map[string]string) HandoffJournal {
	j := HandoffJournal{Version: 2, Generations: make(map[string]HandoffRecord, len(rows))}
	for name, state := range rows {
		funnelSetHandoffRow(&j, name, state)
	}
	return j
}

// funnelHandoffAt reports whether the journal has a row for the generation that
// is in the given state and has no activation receipt. LC-JOURNAL-FUNNEL1
// introduced it to replace comparisons of a loaded row with a record literal
// that sets only the state. It judges these two members alone: a test that
// means the claim, the own revision, the binding or the anchor of a version 2
// row asserts that member itself.
func funnelHandoffAt(j HandoffJournal, name, state string) bool {
	r, ok := j.Generations[name]
	return ok && r.State == state && r.Receipt == nil
}

func TestFunnelHandoffAt(t *testing.T) {
	t.Run("right-state-no-receipt", func(t *testing.T) {
		var j HandoffJournal
		funnelSetHandoffRow(&j, "g", "staged")
		if !funnelHandoffAt(j, "g", "staged") {
			t.Fatal("right-state-no-receipt: the matching row was refused")
		}
	})
	t.Run("right-state-with-receipt", func(t *testing.T) {
		var j HandoffJournal
		funnelSetHandoffRow(&j, "g", "staged")
		r := j.Generations["g"]
		r.Receipt = &ActivationReceipt{Version: 1}
		j.Generations["g"] = r
		if funnelHandoffAt(j, "g", "staged") {
			t.Fatal("right-state-with-receipt: a row with a receipt was accepted")
		}
	})
	t.Run("wrong-state", func(t *testing.T) {
		var j HandoffJournal
		funnelSetHandoffRow(&j, "g", "faulted")
		if funnelHandoffAt(j, "g", "staged") {
			t.Fatal("wrong-state: a row in another state was accepted")
		}
	})
	t.Run("missing-row", func(t *testing.T) {
		var j HandoffJournal
		if funnelHandoffAt(j, "g", "staged") {
			t.Fatal("missing-row: an absent generation was accepted")
		}
	})
}
