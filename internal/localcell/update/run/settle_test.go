package run

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var (
	errSettleTestCut     = errors.New("the run died here")
	errSettleTestRefused = errors.New("the writer refused this name")
	errSettleTestCause   = errors.New("one fact could not be read")
)

type settleTestKey struct{}

// settleTestCell stands for the held cell. Settle asks the real judge and makes
// the effects of the real step. The two writers refuse what the real ones refuse.
// Every call goes into one list.
type settleTestCell struct {
	t       *testing.T
	ctx     context.Context
	subject port.Subject
	facts   update.NextFacts // What stands. Observe shows five members of it.
	shown   update.NextFacts
	answer  port.Settlement
	calls   []string
	cut     int  // The run dies after the effect of this call. Zero is never.
	stuck   bool // Writing the entry changes nothing.
	changed bool // Settle always reports an effect.
}

// settleTestForward stands after event 18 with the reserve, settleTestAbort after
// the disposal without it. Both names lag, and a command asks.
func settleTestForward(t *testing.T) *settleTestCell {
	return settleTestOpen(t, update.NextFacts{
		Selection: update.NextCommit, Events: 19, Abort: update.NextAbsent, Reserve: update.NextExact,
		SQL: update.NextExact, Settings: update.NextExact, Ticket: update.NextExact,
		Layout: update.NextSecondMove, LayoutDurable: update.NextExact,
		Manifest: update.NextResult, Reference: update.NextResult, Disposal: update.NextNoDisposal,
		Entry: update.NextOriginal, Binding: update.NextOriginal,
	})
}

func settleTestAbort(t *testing.T) *settleTestCell {
	return settleTestOpen(t, update.NextFacts{
		Selection: update.NextStaged, Events: 17, Abort: update.NextExact, Reserve: update.NextAbsent,
		Layout: update.NextSourceLayout, Manifest: update.NextOriginal, Reference: update.NextOriginal,
		Disposal: update.NextDisposalComplete, Entry: update.NextResult, Binding: update.NextResult,
	})
}

func settleTestOpen(t *testing.T, facts update.NextFacts) *settleTestCell {
	facts.Mark, facts.Prefix, facts.Suffix = update.NextAbsent, update.NextExact, update.NextAbsent
	facts.Operation, facts.Fence, facts.Admission = update.NextOpen, update.NextFenceExact, update.NextExact
	facts.TerminalAbort, facts.TerminalForward = update.NextAbsent, update.NextAbsent
	facts.Programs, facts.Candidate = update.NextDeparted, update.NextNoCandidate
	facts.ReferenceDurable, facts.Asker = update.NextExact, update.NextCommand
	return &settleTestCell{t: t, ctx: context.WithValue(t.Context(), settleTestKey{}, t.Name()), facts: facts}
}

// closed turns the cell into one whose update ended in the given direction.
func (c *settleTestCell) closed(operation update.NextOperation) *settleTestCell {
	c.facts.Operation, c.facts.Fence = operation, update.NextFenceAbsent
	return c
}

func (c *settleTestCell) names(entry, binding update.NextVersion) *settleTestCell {
	c.facts.Entry, c.facts.Binding = entry, binding
	return c
}

func (c *settleTestCell) call(ctx context.Context, name string) error {
	c.t.Helper()
	c.calls = append(c.calls, name)
	if len(c.calls) == 20 {
		c.t.Fatalf("the run made a twentieth call: %v", c.calls)
	}
	if ctx != c.ctx || ctx.Value(settleTestKey{}) != c.t.Name() {
		c.t.Errorf("call %d did not get the caller's context", len(c.calls))
	}
	if len(c.calls) == c.cut {
		return errSettleTestCut
	}
	return nil
}

func (c *settleTestCell) observe(ctx context.Context) (update.NextFacts, error) {
	c.shown = update.NextFacts{Selection: c.facts.Selection, Admission: c.facts.Admission,
		Entry: c.facts.Entry, Binding: c.facts.Binding, Asker: c.facts.Asker}
	return c.shown, c.call(ctx, "observe")
}

func (c *settleTestCell) settle(ctx context.Context, subject port.Subject, given update.NextFacts) (port.Settlement, error) {
	if subject != c.subject || given != c.shown {
		c.t.Errorf("call %d did not get the caller's subject and the facts of this round", len(c.calls)+1)
	}
	facts := c.facts
	facts.Selection, facts.Admission = given.Selection, given.Admission
	facts.Entry, facts.Binding, facts.Asker = given.Entry, given.Binding, given.Asker
	c.answer = port.Settlement{Cause: errSettleTestCause, Changed: c.changed}
	c.answer.Step, c.answer.Reason = update.NextUpdateStep(facts)
	terminal, operation := &c.facts.TerminalAbort, update.NextClosedAbort
	if given.Selection == update.NextCommit {
		terminal, operation = &c.facts.TerminalForward, update.NextClosedForward
	}
	name := "judge"
	switch c.answer.Step {
	case update.NextDisposeReserve:
		if given.Selection == update.NextCommit {
			name, c.facts.Reserve = "reserve", update.NextAbsent
		}
	case update.NextPublishAbortTerminal, update.NextPublishForwardTerminal:
		name, *terminal = "terminal", update.NextExact
	case update.NextRemoveFence:
		name, c.answer.Closed = "close", true
		c.closed(operation)
	}
	c.answer.Changed = c.answer.Changed || name != "judge"
	return c.answer, c.call(ctx, name)
}

func (c *settleTestCell) entry(ctx context.Context, side update.ProjectionSide) error {
	return c.project(ctx, "entry", &c.facts.Entry, side)
}

func (c *settleTestCell) binding(ctx context.Context, side update.ProjectionSide) error {
	return c.project(ctx, "binding", &c.facts.Binding, side)
}

func (c *settleTestCell) project(ctx context.Context, name string, version *update.NextVersion, side update.ProjectionSide) error {
	selected, right := update.ProjectionSource, update.NextOriginal
	if c.facts.Selection == update.NextCommit {
		selected, right = update.ProjectionTarget, update.NextResult
	}
	action := "write"
	refused := side != selected || c.facts.Selection == "" || c.facts.Selection == update.NextIntent ||
		c.facts.Selection == update.NextOtherSelection || name == "binding" && c.facts.Entry != right
	switch {
	case refused:
		action = "refused"
	case *version == right:
		action = "sync"
	case !c.stuck:
		*version = right
	}
	word := map[update.ProjectionSide]string{update.ProjectionSource: "source", update.ProjectionTarget: "target"}[side]
	if err := c.call(ctx, name+":"+word+":"+action); err != nil {
		return err
	}
	if refused {
		return errSettleTestRefused
	}
	return nil
}

// run is one holder from its first reading to its end.
func (c *settleTestCell) run() (port.Settlement, error) {
	c.calls, c.subject = nil, port.Subject{ID: "operation", Generation: 7}
	if c.facts.Operation != update.NextOpen {
		c.subject.Generation = 0
	}
	calls := settleCalls{Settle: c.settle, Observe: c.observe, Entry: c.entry, Binding: c.binding}
	if c.facts.Asker != update.NextCommand {
		forbidden := func(context.Context, update.ProjectionSide) error {
			c.t.Error("a holder without a session was asked for a name")
			return errSettleTestRefused
		}
		calls.Entry, calls.Binding = forbidden, forbidden
	}
	return settle(c.ctx, calls, c.subject)
}

// ends runs one holder and wants this list of calls and the last answer.
func (c *settleTestCell) ends(asker update.NextAsker, step update.NextStep, closed bool, calls string) {
	c.t.Helper()
	c.facts.Asker = asker
	got, err := c.run()
	if list := strings.Join(c.calls, " "); list != calls {
		c.t.Errorf("calls of %s\n got %s\nwant %s", asker, list, calls)
	}
	if err != nil || got != c.answer || got.Step != step || got.Changed != closed || got.Closed != closed {
		c.t.Errorf("%s ended with %+v and error %v, want step %d and closed %v", asker, got, err, step, closed)
	}
}

// dies runs one holder that is lost after the effect of its last listed call.
func (c *settleTestCell) dies(asker update.NextAsker, calls string) {
	c.t.Helper()
	c.facts.Asker, c.cut = asker, len(strings.Fields(calls))
	got, err := c.run()
	c.cut = 0
	if list := strings.Join(c.calls, " "); list != calls || err != errSettleTestCut || got != (port.Settlement{}) {
		c.t.Errorf("%s ended with %+v and error %v after\n got %s\nwant %s", asker, got, err, list, calls)
	}
}

var settleTestDirections = []struct {
	name, side, tail string
	cell             func(*testing.T) *settleTestCell
	lags, right      update.NextVersion
}{
	{"forward", "target", "reserve observe terminal observe close", settleTestForward, update.NextOriginal, update.NextResult},
	{"abort", "source", "terminal observe close", settleTestAbort, update.NextResult, update.NextOriginal},
}

func TestSettleByCommand(t *testing.T) {
	for _, way := range settleTestDirections {
		for _, row := range []struct {
			name           string
			entry, binding update.NextVersion
			calls          string
		}{
			{"both_lag", way.lags, way.lags, "observe judge entry:SIDE:write observe judge binding:SIDE:write observe "},
			{"entry_lags", way.lags, way.right, "observe judge entry:SIDE:write observe binding:SIDE:sync "},
			{"binding_lags", way.right, way.lags, "observe entry:SIDE:sync judge binding:SIDE:write observe "},
			{"none_lags", way.right, way.right, "observe entry:SIDE:sync binding:SIDE:sync "},
			{"no_binding", way.lags, update.NextNotApplicable, "observe judge entry:SIDE:write observe "},
			// 38b: the judge's answer and the write stand side by side.
			{"entry_missing", update.NextMissingVersion, way.lags, "observe judge entry:SIDE:write observe judge binding:SIDE:write observe "},
		} {
			t.Run(way.name+"/"+row.name, func(t *testing.T) {
				cell := way.cell(t).names(row.entry, row.binding)
				cell.ends(update.NextCommand, update.NextRemoveFence, true, strings.ReplaceAll(row.calls, "SIDE", way.side)+way.tail)
			})
		}
	}
}

func TestSettleWithoutSession(t *testing.T) {
	for _, way := range settleTestDirections {
		closed := update.NextClosedAbort
		if way.name == "forward" {
			closed = update.NextClosedForward
		}
		for asker, name := range map[update.NextAsker]string{update.NextHost: "host", update.NextDirect: "direct"} {
			for version, names := range map[update.NextVersion]string{way.lags: "lagging", way.right: "right"} {
				t.Run(way.name+"/"+name+"/"+names, func(t *testing.T) {
					way.cell(t).names(version, version).ends(asker, update.NextRemoveFence, true, "observe "+way.tail)
				})
			}
			t.Run(way.name+"/"+name+"/entry_missing", func(t *testing.T) {
				way.cell(t).names(update.NextMissingVersion, way.right).ends(asker, update.NextHold, false, "observe judge")
			})
			t.Run(way.name+"/"+name+"/closed_entry_lags", func(t *testing.T) {
				way.cell(t).closed(closed).ends(asker, update.NextWriteEntry, false, "observe judge")
			})
			t.Run(way.name+"/"+name+"/closed_binding_lags", func(t *testing.T) {
				way.cell(t).closed(closed).names(way.right, way.lags).ends(asker, update.NextWriteBinding, false, "observe judge")
			})
		}
	}
}

func TestSettleAfterAnotherHolder(t *testing.T) {
	const bothNames = "observe judge entry:target:write observe judge binding:target:write observe "
	t.Run("host_wrote_the_terminal_record", func(t *testing.T) {
		cell := settleTestForward(t)
		cell.dies(update.NextHost, "observe reserve observe terminal")
		cell.ends(update.NextCommand, update.NextRemoveFence, true, bothNames+"close")
	})
	t.Run("host_closed_the_update", func(t *testing.T) {
		cell := settleTestForward(t)
		cell.ends(update.NextHost, update.NextRemoveFence, true, "observe reserve observe terminal observe close")
		cell.ends(update.NextCommand, update.NextDone, false, bothNames+"judge")
	})
	t.Run("command_wrote_the_terminal_record", func(t *testing.T) {
		cell := settleTestForward(t).names(update.NextResult, update.NextResult)
		cell.dies(update.NextCommand, "observe entry:target:sync binding:target:sync reserve observe terminal")
		cell.ends(update.NextHost, update.NextRemoveFence, true, "observe close")
	})
	t.Run("command_wrote_the_entry", func(t *testing.T) {
		cell := settleTestForward(t)
		cell.dies(update.NextCommand, "observe judge entry:target:write")
		cell.ends(update.NextCommand, update.NextRemoveFence, true,
			"observe entry:target:sync judge binding:target:write observe reserve observe terminal observe close")
	})
	t.Run("fence_gone_without_receipt", func(t *testing.T) {
		cell := settleTestForward(t)
		cell.facts.Reserve, cell.facts.TerminalForward, cell.facts.Fence = update.NextAbsent, update.NextExact, update.NextFenceAbsent
		cell.ends(update.NextCommand, update.NextReplayFence, false, "observe judge")
		cell.facts.Fence = update.NextFenceExact
		cell.ends(update.NextCommand, update.NextRemoveFence, true, bothNames+"close")
	})
}

func TestSettleClosedUpdate(t *testing.T) {
	const original, result = update.NextOriginal, update.NextResult
	for _, row := range []struct {
		name           string
		cell           func(*testing.T) *settleTestCell
		operation      update.NextOperation
		entry, binding update.NextVersion
		step           update.NextStep
		calls          string
	}{
		{"forward_right", settleTestForward, update.NextClosedForward, result, result, update.NextDone,
			"observe entry:target:sync binding:target:sync judge"},
		{"abort_right", settleTestAbort, update.NextClosedAbort, original, original, update.NextDone,
			"observe entry:source:sync binding:source:sync judge"},
		{"forward_entry_missing", settleTestForward, update.NextClosedForward, update.NextMissingVersion, result, update.NextHold, "observe judge"},
		{"abort_entry_missing", settleTestAbort, update.NextClosedAbort, update.NextMissingVersion, original, update.NextHold, "observe judge"},
		// The direction contradicts the selection: a due name already reads the
		// version of the selection, and nobody writes.
		{"commit_beside_abort_entry", settleTestForward, update.NextClosedAbort, result, original, update.NextWriteEntry,
			"observe entry:target:sync judge"},
		{"commit_beside_abort_binding", settleTestForward, update.NextClosedAbort, original, result, update.NextWriteBinding, "observe judge"},
		{"staged_beside_forward_entry", settleTestAbort, update.NextClosedForward, original, result, update.NextWriteEntry,
			"observe entry:source:sync judge"},
		{"staged_beside_forward_binding", settleTestAbort, update.NextClosedForward, result, original, update.NextWriteBinding, "observe judge"},
	} {
		t.Run(row.name, func(t *testing.T) {
			row.cell(t).closed(row.operation).names(row.entry, row.binding).ends(update.NextCommand, row.step, false, row.calls)
		})
	}
	// Nobody writes a name for a selection that was refused, also if the judge asks for it.
	for _, row := range []struct {
		name           string
		entry, binding update.NextVersion
		step           update.NextStep
	}{
		{"refused_selection_entry", result, original, update.NextWriteEntry},
		{"refused_selection_binding", original, result, update.NextWriteBinding},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := settleTestAbort(t).closed(update.NextClosedAbort).names(row.entry, row.binding)
			cell.facts.Selection = update.NextOtherSelection
			cell.ends(update.NextCommand, row.step, false, "observe judge")
		})
	}
}

func TestSettleReturnsOtherSteps(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*update.NextFacts)
		step   update.NextStep
	}{
		{"data", func(f *update.NextFacts) { f.Events = 18 }, update.NextAppendLanding},
		{"prefix", func(f *update.NextFacts) { f.Prefix = update.NextPending }, update.NextSyncPrefix},
		{"fence", func(f *update.NextFacts) { f.Fence = update.NextFenceUnsynced }, update.NextSyncFence},
		{"begun_removal", func(f *update.NextFacts) { f.Mark = update.NextExact }, update.NextNotOurs},
		{"unfinished", func(f *update.NextFacts) { f.Reserve = 0 }, update.NextUnfinished},
		{"activation_pending", func(f *update.NextFacts) { f.Selection, f.Events, f.Entry, f.Binding = update.NextIntent, 17, "", "" }, update.NextHold},
		// Both names read the version of the source, whose side the writer refuses.
		{"other_selection", func(f *update.NextFacts) { f.Selection = update.NextOtherSelection }, update.NextHold},
		{"selection_unread", func(f *update.NextFacts) { f.Selection = "" }, update.NextUnfinished},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := settleTestForward(t)
			row.change(&cell.facts)
			cell.ends(update.NextCommand, row.step, false, "observe judge")
		})
	}
	t.Run("reserve_of_an_abort", func(t *testing.T) {
		cell := settleTestAbort(t).names(update.NextOriginal, update.NextOriginal)
		cell.facts.Reserve = update.NextExact
		cell.ends(update.NextCommand, update.NextDisposeReserve, false, "observe entry:source:sync binding:source:sync judge")
	})
}

func TestSettleLimit(t *testing.T) {
	for _, row := range []struct {
		name, round string
		change      func(*settleTestCell)
	}{
		{"always_changed", "observe judge", func(c *settleTestCell) { c.changed, c.facts.Mark = true, update.NextExact }},
		{"entry_never_right", "observe judge entry:target:write", func(c *settleTestCell) { c.stuck = true }},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := settleTestForward(t)
			row.change(cell)
			got, err := cell.run()
			if list, want := strings.Join(cell.calls, " "), strings.TrimSpace(strings.Repeat(row.round+" ", 5)); list != want {
				t.Errorf("calls\n got %s\nwant %s", list, want)
			}
			if err == nil || err.Error() != "update settlement did not end" || got != (port.Settlement{}) {
				t.Errorf("the run ended with %+v and error %v, want the fixed error alone", got, err)
			}
		})
	}
}

func TestSettleErrors(t *testing.T) {
	for _, row := range []struct {
		name    string
		version update.NextVersion
		calls   string
	}{
		{"both_lag", update.NextOriginal,
			"observe judge entry:target:write observe judge binding:target:write observe reserve observe terminal observe close"},
		{"none_lags", update.NextResult, "observe entry:target:sync binding:target:sync reserve observe terminal observe close"},
	} {
		calls := strings.Fields(row.calls)
		for i, last := range calls {
			t.Run(row.name+"/"+strconv.Itoa(i+1)+"_"+last, func(t *testing.T) {
				settleTestForward(t).names(row.version, row.version).dies(update.NextCommand, strings.Join(calls[:i+1], " "))
			})
		}
	}
}
