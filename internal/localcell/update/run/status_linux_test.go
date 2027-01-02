package run

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const statusTestInstallation = "lc_abcdefghijklmnop"

// statusTestCell stands for the cell. It looks the given number of times, asks
// both questions in each look, and takes the phase from the last meaning alone.
type statusTestCell struct {
	at        port.Switch
	closed    bool
	looks     int
	selection update.HandoffSelection
	read      bool
	revision  uint64
	confirmed bool
}

func (c *statusTestCell) reading(ctx context.Context, judge func(context.Context, port.Switch) (update.HandoffSelection, *string),
	revision func(context.Context) (uint64, bool)) (update.StatusReading, error) {
	seen := update.StatusReading{Closed: c.closed, Installation: statusTestInstallation, Operation: update.DiscardOperation(c.at.Subject),
		Source: c.at.Source, Target: c.at.Target, Member: c.at.Member}
	var unread *string
	for range max(c.looks, 1) {
		c.selection, unread = judge(ctx, c.at)
		c.revision, c.confirmed = revision(ctx)
	}
	c.read = unread == nil
	switch {
	case !c.read:
		seen.Record = *unread
	case c.selection.Meaning == update.HandoffActivating:
		seen.Phase = update.StatusHeld
	case c.selection.Meaning == update.HandoffCommitted:
		seen.Phase = update.StatusCommitted
	case c.selection.Meaning == update.HandoffFaulted:
		seen.Phase = update.StatusDiscarded
	case c.selection == (update.HandoffSelection{}):
		seen.Phase = update.StatusUnclear
	default:
		seen.Phase = update.StatusStopped
	}
	return seen, ctx.Err()
}

func statusTestObserve(observed trust.UpdateObservation) func(context.Context) (trust.UpdateObservation, error) {
	return func(context.Context) (trust.UpdateObservation, error) { return observed, nil }
}

func TestReadStatusImages(t *testing.T) {
	for _, row := range []struct {
		name, state   string
		count         uint64
		change        bool
		meaning       update.HandoffMeaning
		token, reason string
	}{
		{"old", "", 9, false, update.HandoffOld, "not_updated_not_ready", "step_failed"},
		{"staged", "staged", 9, false, update.HandoffOwnStaged, "not_updated_not_ready", "step_failed"},
		{"bound", "activating", 16, false, update.HandoffActivating, "held", "activation_pending"},
		{"committed", "activated", 18, false, update.HandoffCommitted, "updated_not_ready", "settlement_unfinished"},
		{"discarded", "faulted", 16, false, update.HandoffFaulted, "not_updated_not_ready", "discarded"},
		{"foreign_row_changed", "activating", 16, true, 0, "unfinished", "state_unclear"},
	} {
		t.Run(row.name, func(t *testing.T) {
			at, observed, member := discardJournalFixture(t, row.state, false, row.count)
			if row.change {
				receipt := observed.Journal.Generations[discardTestForeign].Receipt
				receipt.ActivatedAt = receipt.ActivatedAt.Add(time.Second)
			}
			cell := statusTestCell{at: at}
			got, err := readStatus(t.Context(), statusTestInstallation, false, cell.reading, statusTestObserve(observed),
				func(root, source string) (trust.HandoffHostMember, error) {
					if root != observed.Root || source != discardTestSource {
						t.Errorf("the member of %q below %q was asked", source, root)
					}
					return member, nil
				},
				func(trust.UpdateObservation, string, string, update.HostMember) (update.NextVersion, update.NextVersion, error) {
					t.Error("the names of an open update were asked")
					return "", "", nil
				})
			if err != nil || string(got.Token) != row.token || string(got.Reason) != row.reason {
				t.Errorf("words = %q, %q, error %v, want %q, %q", got.Token, got.Reason, err, row.token, row.reason)
			}
			if !cell.read || cell.selection.Meaning != row.meaning || row.change != (cell.selection == (update.HandoffSelection{})) {
				t.Errorf("meaning = %d, read %t, want %d", cell.selection.Meaning, cell.read, row.meaning)
			}
			if !cell.confirmed || cell.revision != observed.Journal.Revision || !row.change && cell.selection.Revision != cell.revision {
				t.Errorf("revision = %d, confirmed %t, want %d", cell.revision, cell.confirmed, observed.Journal.Revision)
			}
			if got.Reading.Operation != update.DiscardOperation(at.Subject) || got.Reading.Source != at.Source {
				t.Error("the answer lost the cell's reading")
			}
			busy, err := readStatus(t.Context(), statusTestInstallation, true, cell.reading, statusTestObserve(observed),
				func(string, string) (trust.HandoffHostMember, error) { return member, nil }, trust.UpdateObservation.ObserveNames)
			if err != nil || busy.Token != update.ResultUnfinished || busy.Reason != update.ReasonBusy {
				t.Errorf("beside a taken lock: %q, %q, error %v", busy.Token, busy.Reason, err)
			}
		})
	}
}

func TestReadStatusUnreadTrust(t *testing.T) {
	at, observed, _ := discardJournalFixture(t, "activating", false, 16)
	observed.Root = t.TempDir() // It holds no records of a generation.
	for _, row := range []struct {
		name, record string
		observe      func(context.Context) (trust.UpdateObservation, error)
		confirmed    bool
	}{
		// The value beside an error is no observation.
		{"observation", "", func(context.Context) (trust.UpdateObservation, error) { return observed, errors.New("trust records") }, false},
		{"source", "payload/" + discardTestSource + "/generation.json", statusTestObserve(observed), true},
		{"invalid_source_path", "", statusTestObserve(observed), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := statusTestCell{at: at}
			if row.name == "invalid_source_path" {
				cell.at.Source = "../outside"
			}
			got, err := ReadStatus(t.Context(), statusTestInstallation, false, cell.reading, row.observe)
			if err != nil || got.Token != update.ResultUnfinished || got.Reason != update.ReasonRecordsNotReadable || got.Reading.Record != row.record {
				t.Errorf("words = %q, %q with record %q, error %v, want unread record %q", got.Token, got.Reason, got.Reading.Record, err, row.record)
			}
			if cell.read || cell.selection != (update.HandoffSelection{}) || cell.confirmed != row.confirmed {
				t.Errorf("selection read %t, revision confirmed %t, want %t", cell.read, cell.confirmed, row.confirmed)
			}
		})
	}
}

func TestReadStatusDamagedObservationRecord(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("an installation marker requires a nonroot user")
	}
	at, _, _ := discardJournalFixture(t, "activating", false, 16)
	for _, record := range []string{"payload/handoff.json", "trust/trust-state.json", "channel/receipt.json"} {
		t.Run(filepath.Base(record), func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "cell")
			if err := trust.CreateInstallation(t.Context(), root, statusTestInstallation); err != nil {
				t.Fatal("create installation fixture:", err)
			}
			if err := os.WriteFile(filepath.Join(root, record), []byte("damaged"), 0o600); err != nil {
				t.Fatal("damage observation record:", err)
			}
			cell := statusTestCell{at: at}
			got, err := ReadStatus(t.Context(), statusTestInstallation, false, cell.reading, func(ctx context.Context) (trust.UpdateObservation, error) {
				return trust.ObserveUpdateStatus(ctx, root, statusTestInstallation)
			})
			if err != nil || got.Token != update.ResultUnfinished || got.Reason != update.ReasonRecordsNotReadable || got.Reading.Record != record {
				t.Errorf("words = %q, %q with record %q, error %v, want unread record %q", got.Token, got.Reason, got.Reading.Record, err, record)
			}
		})
	}
}

func TestReadStatusNames(t *testing.T) {
	failed := errors.New("one name")
	for _, row := range []struct {
		name           string
		state          string
		count          uint64
		closed         bool
		looks          int
		entry, binding update.NextVersion
		err            error
		asked          int
		token, reason  string
	}{
		{"committed", "activated", 18, true, 1, update.NextResult, update.NextResult, nil, 1, "updated", ""},
		{"stopped", "", 9, true, 1, update.NextOriginal, update.NextNotApplicable, nil, 1, "not_updated", "step_failed"},
		{"discarded", "faulted", 16, true, 1, update.NextOriginal, update.NextOriginal, nil, 1, "not_updated", "discarded"},
		{"lagging", "activated", 18, true, 1, update.NextOriginal, update.NextResult, nil, 1, "updated_not_ready", "settlement_unfinished"},
		{"binding_unread", "activated", 18, true, 1, update.NextResult, "", failed, 1, "updated_not_ready", "settlement_unfinished"},
		{"entry_unread", "faulted", 16, true, 1, "", update.NextOriginal, failed, 1, "not_updated_not_ready", "discarded"},
		{"second_look", "activated", 18, true, 2, update.NextResult, update.NextResult, nil, 1, "updated", ""},
		{"open", "activated", 18, false, 2, update.NextResult, update.NextResult, nil, 0, "updated_not_ready", "settlement_unfinished"},
	} {
		t.Run(row.name, func(t *testing.T) {
			at, observed, member := discardJournalFixture(t, row.state, false, row.count)
			cell := statusTestCell{at: at, closed: row.closed, looks: row.looks}
			observations, asked := 0, 0
			got, err := readStatus(t.Context(), statusTestInstallation, false, cell.reading,
				func(context.Context) (trust.UpdateObservation, error) {
					observations++
					next := observed
					next.UID = observations
					return next, nil
				},
				func(string, string) (trust.HandoffHostMember, error) { return member, nil },
				func(seen trust.UpdateObservation, source, target string, host update.HostMember) (update.NextVersion, update.NextVersion, error) {
					asked++
					// Each look makes one observation for the meaning and one for the revision.
					if want := 2*row.looks - 1; seen.UID != want {
						t.Errorf("the names were asked of observation %d, want %d", seen.UID, want)
					}
					if source != at.Source || target != at.Target || host != at.Member {
						t.Error("the names were asked about other generations")
					}
					return row.entry, row.binding, row.err
				})
			if err != nil || string(got.Token) != row.token || string(got.Reason) != row.reason {
				t.Errorf("words = %q, %q, error %v, want %q, %q", got.Token, got.Reason, err, row.token, row.reason)
			}
			if asked != row.asked {
				t.Errorf("the names were asked %d times, want %d", asked, row.asked)
			}
		})
	}
	t.Run("of_the_observation", func(t *testing.T) {
		// An observation by hand carries no reader of names.
		_, observed, _ := discardJournalFixture(t, "activated", false, 18)
		seen := update.StatusReading{Phase: update.StatusCommitted, Closed: true}
		got, err := ReadStatus(t.Context(), statusTestInstallation, false, func(context.Context, func(context.Context, port.Switch) (update.HandoffSelection, *string),
			func(context.Context) (uint64, bool)) (update.StatusReading, error) {
			return seen, nil
		}, statusTestObserve(observed))
		if err != nil || got != (Status{seen, update.ResultUpdatedNotReady, update.ReasonSettlementUnfinished}) {
			t.Errorf("words = %q, %q, error %v", got.Token, got.Reason, err)
		}
	})
}

func TestReadStatusWithoutAnswer(t *testing.T) {
	at, observed, member := discardJournalFixture(t, "activated", false, 18)
	source := func(string, string) (trust.HandoffHostMember, error) { return member, nil }
	for _, row := range []struct {
		name, installation string
		ended              string
		want               error
	}{
		{"another_installation", "lc_ponmlkjihgfedcba", "", nil},
		{"ended_in_cell", statusTestInstallation, "cell", context.Canceled},
		{"ended_in_names", statusTestInstallation, "names", context.Canceled},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			cell, asked := statusTestCell{at: at, closed: true}, 0
			got, err := readStatus(ctx, row.installation, false, cell.reading, func(context.Context) (trust.UpdateObservation, error) {
				if row.ended == "cell" {
					cancel()
				}
				return observed, nil
			}, source, func(trust.UpdateObservation, string, string, update.HostMember) (update.NextVersion, update.NextVersion, error) {
				asked++
				cancel()
				return update.NextResult, update.NextResult, nil
			})
			if got != (Status{}) || err != row.want {
				t.Errorf("answer = %q, %q, error %v, want none with error %v", got.Token, got.Reason, err, row.want)
			}
			if want := map[bool]int{true: 1}[row.ended == "names"]; asked != want {
				t.Errorf("the names were asked %d times, want %d", asked, want)
			}
		})
	}
	t.Run("unnamed_installation", func(t *testing.T) {
		// A record that gave no answer can stand before the one that names it.
		seen := update.StatusReading{Record: "manifest.json"}
		got, err := readStatus(t.Context(), statusTestInstallation, false, func(context.Context, func(context.Context, port.Switch) (update.HandoffSelection, *string),
			func(context.Context) (uint64, bool)) (update.StatusReading, error) {
			return seen, nil
		}, statusTestObserve(observed), source, trust.UpdateObservation.ObserveNames)
		if err != nil || got != (Status{seen, update.ResultUnfinished, update.ReasonRecordsNotReadable}) {
			t.Errorf("words = %q, %q, error %v", got.Token, got.Reason, err)
		}
	})
}
