package run

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var forwardTestShortage = port.Shortage{Bytes: 2, Inodes: 1}

type forwardTestCell struct {
	*settleTestCell
	trace        []string
	effects      []update.NextStep
	rounds       int
	cutCall      int
	callLimit    int
	cutStep      update.NextStep
	observedAt   int
	opening      port.Opening
	forwarded    port.Forwarded
	parts        int
	short        map[update.NextStep]int
	requested    update.NextStep
	forced       *port.Forwarded
	dirtyEnd     bool
	shortNextSQL bool
	alwaysChange bool
	roomBack     bool
}

func newForwardTestCell(t *testing.T) *forwardTestCell {
	state := settleTestForward(t)
	state.subject = port.Subject{ID: "operation", Generation: 7}
	state.facts.Events = 17
	state.facts.Candidate = update.NextClean
	state.facts.Layout = update.NextSourceLayout
	state.facts.Manifest, state.facts.Reference = update.NextOriginal, update.NextOriginal
	state.facts.Settings, state.facts.Ticket = update.NextPending, update.NextAbsent
	return &forwardTestCell{settleTestCell: state, parts: 7}
}

func longestForwardTestCell(t *testing.T) *forwardTestCell {
	cell := newForwardTestCell(t)
	cell.facts.Programs, cell.facts.PGLaunchedHere = update.NextRestricted, update.NextExact
	cell.facts.Candidate, cell.facts.SQL = update.NextDirty, update.NextAbsent
	cell.dirtyEnd = true
	return cell
}

func (c *forwardTestCell) record(ctx context.Context, name string) error {
	c.t.Helper()
	c.trace = append(c.trace, name)
	if len(c.trace) == c.callLimit {
		c.t.Fatal("recovery reached its eightieth call")
	}
	if ctx != c.ctx {
		c.t.Errorf("%s did not receive the original operation context", name)
	}
	if len(c.trace) == c.cutCall {
		return errSettleTestCut
	}
	return nil
}

func (c *forwardTestCell) normalizeStep(ctx context.Context, subject port.Subject) (port.Opening, error) {
	name := "read"
	opening := port.Opening{Operation: c.facts.Operation, Fence: c.facts.Fence, Mark: c.facts.Mark,
		Events: c.facts.Events, Prefix: c.facts.Prefix, Suffix: c.facts.Suffix,
		Closed: c.facts.Operation == update.NextClosedForward || c.facts.Operation == update.NextClosedAbort}
	if opening.Operation == update.NextOpen || opening.Closed {
		opening.Subject = c.subject
		if opening.Closed {
			opening.Subject.Generation = 0
		}
	}
	if subject != (port.Subject{}) {
		if subject != opening.Subject {
			c.t.Fatalf("normalizing subject %+v, want %+v", subject, opening.Subject)
		}
		name = "normalized"
		if c.facts.Prefix == update.NextPending {
			name, c.facts.Prefix, opening.Changed = "prefix", update.NextExact, true
		}
	}
	c.opening = opening
	return opening, c.record(ctx, name)
}

// Keep the existing settlement fake's effects and refusal rules, and put all
// their calls in the same trace as the forward steps.
func (c *forwardTestCell) takeSettlementCall(ctx context.Context) error {
	name := c.calls[0]
	c.calls = nil
	return c.record(ctx, name)
}

func (c *forwardTestCell) observe(ctx context.Context) (update.NextFacts, error) {
	shown, err := c.settleTestCell.observe(ctx)
	if err != nil {
		return shown, err
	}
	err = c.takeSettlementCall(ctx)
	c.observedAt = len(c.trace)
	return shown, err
}

func (c *forwardTestCell) settleStep(ctx context.Context, subject port.Subject, given update.NextFacts) (port.Settlement, error) {
	answer, err := c.settle(ctx, subject, given)
	if err != nil {
		return answer, err
	}
	return answer, c.takeSettlementCall(ctx)
}

func (c *forwardTestCell) project(ctx context.Context, side update.ProjectionSide, write func(context.Context, update.ProjectionSide) error) error {
	err := write(ctx, side)
	if callErr := c.takeSettlementCall(ctx); callErr != nil {
		return callErr
	}
	return err
}

func (c *forwardTestCell) forwardStep(ctx context.Context, subject port.Subject, shown update.NextFacts, shortage port.Shortage,
	imageJudge func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
	c.rounds++
	if c.rounds == 40 {
		c.t.Fatal("Forward reached its fortieth call")
	}
	if c.observedAt == 0 || c.observedAt != len(c.trace) {
		c.t.Fatal("Forward did not receive a fresh observation")
	}
	c.observedAt = 0
	if subject != c.subject || shown != c.shown {
		c.t.Fatalf("Forward received subject %+v and facts %+v, want %+v and %+v", subject, shown, c.subject, c.shown)
	}
	if c.facts.Prefix != update.NextExact {
		c.t.Fatal("Forward read a prefix that had not been normalized")
	}
	facts := c.facts
	facts.Selection, facts.Admission, facts.Entry, facts.Binding, facts.Asker = shown.Selection, shown.Admission, shown.Entry, shown.Binding, shown.Asker
	if facts.Selection == "" || facts.Admission == 0 || facts.Entry == "" || facts.Binding == "" || facts.Asker == "" {
		c.t.Fatal("Forward did not receive all five facts")
	}
	if imageJudge == nil {
		c.t.Fatal("Forward did not receive the image judge")
	}
	_, err := imageJudge(port.Switch{Subject: subject, Count: uint64(facts.Events) - 1})
	if err != nil {
		c.forwarded = port.Forwarded{}
		return c.forwarded, err
	}
	if shortage != (port.Shortage{}) {
		if shortage != forwardTestShortage || c.short[c.requested] == 0 {
			c.t.Fatalf("Forward received an unexpected shortage %+v", shortage)
		}
		facts.Reserve = update.NextPending
	}
	step, reason := update.NextUpdateStep(facts)
	answer := port.Forwarded{Step: step, Reason: reason}
	name := "pass"
	switch {
	case c.forced != nil:
		answer = *c.forced
	case c.alwaysChange:
		answer.Changed = true
	case c.short[step] > 0:
		name, c.requested = "short:"+forwardTestStep(step), step
		answer.Shortage, answer.Held = forwardTestShortage, c.parts == 0
	default:
		name = c.effect(step)
		answer.Changed = name != "pass" && name != "enough"
	}
	c.forwarded = answer
	if err := c.record(ctx, name); err != nil {
		return answer, err
	}
	if c.cutStep != 0 && step == c.cutStep && answer.Changed {
		return answer, errSettleTestCut
	}
	return answer, nil
}

func forwardTestStep(step update.NextStep) string {
	switch step {
	case update.NextAppendCommit:
		return "commit"
	case update.NextPersistSQL:
		return "record"
	case update.NextRecoverCandidate:
		return "recover"
	case update.NextRestoreSettings:
		return "settings"
	case update.NextPublishTicket:
		return "ticket"
	case update.NextMoveSource:
		return "land"
	case update.NextAppendLanding:
		return "event18"
	default:
		return strconv.Itoa(int(step))
	}
}

func (c *forwardTestCell) effect(step update.NextStep) string {
	facts, name := &c.facts, forwardTestStep(step)
	switch step {
	case update.NextAppendCommit, update.NextAppendLanding:
		facts.Events++
		facts.Prefix = update.NextPending
	case update.NextEndRestricted:
		name, facts.Programs = "restricted", update.NextPrivatePG
	case update.NextPersistSQL:
		facts.SQL = update.NextExact
	case update.NextEndPrivatePG:
		name, facts.Programs, facts.PGLaunchedHere = "end", update.NextDeparted, update.NextAbsent
		if !c.dirtyEnd {
			facts.Candidate = update.NextClean
		}
		c.dirtyEnd = false
	case update.NextRecoverCandidate:
		if c.shortNextSQL {
			c.short[update.NextPersistSQL] = 1
		}
		facts.Programs, facts.PGLaunchedHere, facts.SQL = update.NextPrivatePG, update.NextExact, update.NextAbsent
	case update.NextRestoreSettings:
		facts.Settings = update.NextExact
	case update.NextPublishTicket:
		facts.Ticket = update.NextExact
	case update.NextMoveSource, update.NextSyncCandidate:
		name = "land"
		facts.Layout, facts.LayoutDurable = update.NextSecondMove, update.NextExact
		facts.Candidate = update.NextNoCandidate
		facts.Manifest, facts.Reference, facts.ReferenceDurable = update.NextResult, update.NextResult, update.NextExact
	case update.NextReleaseReserve:
		name = "release"
		c.short[c.requested]--
		if c.roomBack {
			return "enough"
		}
		c.parts--
	default:
		return "pass"
	}
	c.effects = append(c.effects, step)
	return name
}

func (c *forwardTestCell) run(asker update.NextAsker) (ForwardResult, error) {
	c.trace, c.rounds, c.observedAt = nil, 0, 0
	c.opening, c.forwarded, c.answer = port.Opening{}, port.Forwarded{}, port.Settlement{}
	c.facts.Asker = asker
	calls := forwardCalls{
		Normalize: c.normalizeStep,
		Forward:   c.forwardStep,
		Judge: func(image port.Switch) (update.HandoffSelection, error) {
			if image.Subject != c.subject || image.Count+1 != uint64(c.facts.Events) {
				c.t.Fatalf("unexpected switch at image judgment: %+v", image)
			}
			return update.HandoffSelection{}, c.record(c.ctx, "image")
		},
		settleCalls: settleCalls{Observe: c.observe, Settle: c.settleStep},
	}
	if asker == update.NextCommand {
		calls.Entry = func(ctx context.Context, side update.ProjectionSide) error {
			return c.project(ctx, side, c.entry)
		}
		calls.Binding = func(ctx context.Context, side update.ProjectionSide) error {
			return c.project(ctx, side, c.binding)
		}
	}
	return forward(c.ctx, calls)
}

func (c *forwardTestCell) wantTrace(want string) {
	c.t.Helper()
	if got := strings.Join(c.trace, " "); got != want {
		c.t.Errorf("forward calls\n got %s\nwant %s", got, want)
	}
}

func (c *forwardTestCell) wantClosed(got ForwardResult, err error) {
	c.t.Helper()
	if err != nil || !got.Settlement.Closed || c.facts.Operation != update.NextClosedForward {
		c.t.Fatalf("forward ended with %+v and %v, want closed", got, err)
	}
}

const (
	forwardFirst = "read normalized observe image "
	forwardAgain = " read normalized observe image "
	forwardSync  = " read prefix normalized observe image "
	forwardNames = " observe judge entry:target:write observe judge binding:target:write"
	forwardClose = " observe reserve observe terminal observe close"

	forwardFromSettings = "settings" + forwardAgain + "ticket" + forwardAgain + "land" + forwardAgain + "event18" + forwardSync + "pass"
	forwardLongest      = forwardFirst + "commit" + forwardSync + "restricted" + forwardAgain + "record" + forwardAgain + "end" +
		forwardAgain + "recover" + forwardAgain + "record" + forwardAgain + "end" + forwardAgain + forwardFromSettings + forwardNames + forwardClose
)

func TestForwardWholeWay(t *testing.T) {
	for _, row := range []struct {
		name string
		have func(*forwardTestCell)
		path string
	}{
		{"own_live", func(c *forwardTestCell) {
			c.facts.Programs, c.facts.PGLaunchedHere, c.facts.SQL = update.NextPrivatePG, update.NextExact, update.NextAbsent
		}, "record" + forwardAgain + "end" + forwardAgain},
		{"survivor", func(c *forwardTestCell) {
			c.facts.Programs, c.facts.PGLaunchedHere, c.facts.SQL = update.NextPrivatePG, update.NextAbsent, update.NextAbsent
		}, "end" + forwardAgain + "recover" + forwardAgain + "record" + forwardAgain + "end" + forwardAgain},
		{"departed_with_record", func(*forwardTestCell) {}, ""},
		{"dirty_copy", func(c *forwardTestCell) {
			c.facts.Candidate = update.NextDirty
		}, "recover" + forwardAgain + "record" + forwardAgain + "end" + forwardAgain},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := newForwardTestCell(t)
			row.have(cell)
			result, err := cell.run(update.NextCommand)
			cell.wantTrace(forwardFirst + "commit" + forwardSync + row.path + forwardFromSettings + forwardNames + forwardClose)
			cell.wantClosed(result, err)
			if result.Opening != cell.opening || result.Forwarded != cell.forwarded || result.Settlement != cell.answer {
				t.Errorf("forward result lost a final answer: %+v", result)
			}
		})
	}
}

func TestForwardEveryState(t *testing.T) {
	want := []update.NextStep{
		update.NextAppendCommit, update.NextEndRestricted, update.NextPersistSQL, update.NextEndPrivatePG,
		update.NextRecoverCandidate, update.NextPersistSQL, update.NextEndPrivatePG, update.NextRestoreSettings,
		update.NextPublishTicket, update.NextMoveSource, update.NextAppendLanding,
	}
	cell := longestForwardTestCell(t)
	result, err := cell.run(update.NextCommand)
	cell.wantTrace(forwardLongest)
	cell.wantClosed(result, err)

	// Every effect may have completed when its answer is lost. A new holder
	// starts with the facts that stand there, with a new receipt for the landing.
	trace := strings.Fields(forwardLongest)
	effect := 0
	for index, call := range trace {
		switch call {
		case "commit", "restricted", "record", "end", "recover", "settings", "ticket", "land", "event18":
		default:
			continue
		}
		effect++
		t.Run(fmt.Sprintf("%02d_%s", effect, call), func(t *testing.T) {
			cell := longestForwardTestCell(t)
			cell.cutCall = index + 1
			result, err := cell.run(update.NextCommand)
			if err != errSettleTestCut || result.Settlement != (port.Settlement{}) {
				t.Fatalf("old holder got %+v and %v, want the cut before settlement", result, err)
			}
			cell.wantTrace(strings.Join(trace[:index+1], " "))
			cell.cutCall = 0
			expected := want
			if call == "land" {
				cell.facts.LayoutDurable, cell.facts.ReferenceDurable = update.NextPending, update.NextPending
				expected = slices.Insert(slices.Clone(want), effect, update.NextSyncCandidate)
			}
			result, err = cell.run(update.NextCommand)
			cell.wantClosed(result, err)
			if !slices.Equal(cell.effects, expected) {
				t.Errorf("effects across holders %v, want %v", cell.effects, expected)
			}
		})
	}
}

func TestForwardRoom(t *testing.T) {
	const closePath = forwardAgain + "event18" + forwardSync + "pass" + forwardNames + forwardClose
	for _, row := range []struct {
		name       string
		pieces     int
		ticket     int
		landing    int
		back       bool
		held       bool
		expectStep update.NextStep
		trace      string
	}{
		{"covered", 1, 1, 0, false, false, update.NextWriteEntry,
			"short:ticket" + forwardAgain + "release" + forwardAgain + "ticket" + forwardAgain + "land" + closePath},
		{"room_came_back", 1, 1, 0, true, false, update.NextWriteEntry,
			"short:ticket" + forwardAgain + "enough" + forwardAgain + "ticket" + forwardAgain + "land" + closePath},
		{"short_again_after_it_came_back", 1, 2, 0, true, true, update.NextPublishTicket,
			"short:ticket" + forwardAgain + "enough" + forwardAgain + "short:ticket"},
		{"short_again", 2, 2, 0, false, true, update.NextPublishTicket,
			"short:ticket" + forwardAgain + "release" + forwardAgain + "short:ticket"},
		{"short_at_two_steps", 2, 1, 1, false, false, update.NextWriteEntry,
			"short:ticket" + forwardAgain + "release" + forwardAgain + "ticket" + forwardAgain +
				"short:land" + forwardAgain + "release" + forwardAgain + "land" + closePath},
		{"uncovered", 0, 1, 0, false, true, update.NextPublishTicket, "short:ticket"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := newForwardTestCell(t)
			cell.facts.Events, cell.facts.Settings = 18, update.NextExact
			cell.parts, cell.roomBack = row.pieces, row.back
			cell.short = map[update.NextStep]int{update.NextPublishTicket: row.ticket, update.NextMoveSource: row.landing}
			result, err := cell.run(update.NextCommand)
			cell.wantTrace(forwardFirst + row.trace)
			if err != nil || result.Forwarded.Held != row.held || result.Forwarded.Step != row.expectStep {
				t.Fatalf("forward ended with %+v and %v, want step %d and held %t", result, err, row.expectStep, row.held)
			}
			if row.held {
				if result.Forwarded.Shortage != forwardTestShortage || result.Settlement != (port.Settlement{}) {
					t.Errorf("held result lost the shortage or called settlement: %+v", result)
				}
			} else {
				cell.wantClosed(result, err)
			}
		})
	}
}

func TestForwardLimit(t *testing.T) {
	t.Run("longest_path", func(t *testing.T) {
		cell := longestForwardTestCell(t)
		cell.short = map[update.NextStep]int{
			update.NextAppendCommit: 1, update.NextPersistSQL: 1, update.NextRecoverCandidate: 1,
			update.NextPublishTicket: 1, update.NextMoveSource: 1, update.NextAppendLanding: 1,
		}
		cell.shortNextSQL = true
		result, err := cell.run(update.NextCommand)
		cell.wantClosed(result, err)
		if cell.rounds != 26 || cell.parts != 0 {
			t.Errorf("took %d rounds and left %d pieces, want 26 rounds and no pieces", cell.rounds, cell.parts)
		}
	})
	t.Run("does_not_end", func(t *testing.T) {
		cell := newForwardTestCell(t)
		cell.alwaysChange = true
		result, err := cell.run(update.NextCommand)
		if err == nil || err.Error() != "update forward did not end" || cell.rounds != 26 {
			t.Fatalf("after %d rounds got %v, want the fixed error at 26", cell.rounds, err)
		}
		if result.Opening != cell.opening || result.Forwarded != cell.forwarded || result.Settlement != (port.Settlement{}) {
			t.Errorf("limit result lost a last answer or called settlement: %+v", result)
		}
	})
}

func TestForwardStepsOfOthers(t *testing.T) {
	for _, row := range []struct {
		name      string
		selection update.NextSelection
		step      update.NextStep
	}{
		{"hold", update.NextCommit, update.NextHold},
		{"unfinished", update.NextCommit, update.NextUnfinished},
		{"removal_begun", update.NextCommit, update.NextNotOurs},
		{"record_abort", update.NextUntouched, update.NextRecordAbort},
		{"end_private_pg_abort", update.NextUntouched, update.NextEndPrivatePG},
		{"recovery_unchanged", update.NextCommit, update.NextRecoverCandidate},
		{"entry_abort", update.NextUntouched, update.NextWriteEntry},
		{"fence_abort", update.NextUntouched, update.NextRemoveFence},
		{"prefix", update.NextCommit, update.NextSyncPrefix},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := newForwardTestCell(t)
			cell.facts.Selection = row.selection
			cell.forced = &port.Forwarded{Step: row.step, Reason: "one held reading", Cause: errSettleTestCause}
			result, err := cell.run(update.NextCommand)
			cell.wantTrace(forwardFirst + "pass")
			if err != nil || cell.rounds != 1 || result.Forwarded != *cell.forced || result.Settlement != (port.Settlement{}) {
				t.Errorf("forward returned %+v and %v after %d rounds, want the one unchanged answer %+v", result, err, cell.rounds, cell.forced)
			}
		})
	}
}

func TestForwardNoOpenUpdate(t *testing.T) {
	for _, row := range []struct {
		name      string
		operation update.NextOperation
		mark      update.NextProof
		trace     string
	}{
		{"nothing_opened", update.NextNoOperation, update.NextAbsent, "read"},
		{"torn_opener", update.NextTornOpener, update.NextAbsent, "read"},
		{"closed_update", update.NextClosedForward, update.NextAbsent, "read normalized"},
		{"removal_mark", "", update.NextExact, "read"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := newForwardTestCell(t)
			cell.facts.Operation, cell.facts.Mark = row.operation, row.mark
			result, err := cell.run(update.NextCommand)
			cell.wantTrace(row.trace)
			if err != nil || result != (ForwardResult{Opening: cell.opening}) {
				t.Errorf("forward returned %+v and %v, want only the opening %+v", result, err, cell.opening)
			}
		})
	}
}

func TestForwardHostAndCommand(t *testing.T) {
	t.Run("host_closes_with_lagging_names", func(t *testing.T) {
		cell := newForwardTestCell(t)
		result, err := cell.run(update.NextHost)
		cell.wantTrace(forwardFirst + "commit" + forwardSync + forwardFromSettings + forwardClose)
		cell.wantClosed(result, err)
		if cell.facts.Entry != update.NextOriginal || cell.facts.Binding != update.NextOriginal {
			t.Error("host changed a name")
		}
	})
	t.Run("command_after_host_written_18", func(t *testing.T) {
		cell := newForwardTestCell(t)
		cell.cutStep = update.NextAppendLanding
		result, err := cell.run(update.NextHost)
		if err != errSettleTestCut || result.Forwarded.Step != update.NextAppendLanding || cell.facts.Events != 19 {
			t.Fatalf("host returned %+v and %v, want the cut after event 18", result, err)
		}
		cell.cutStep = 0
		result, err = cell.run(update.NextCommand)
		cell.wantTrace("read prefix normalized observe image pass" + forwardNames + forwardClose)
		cell.wantClosed(result, err)
		if cell.facts.Entry != update.NextResult || cell.facts.Binding != update.NextResult {
			t.Error("command failed to write both target names")
		}
	})
	t.Run("host_after_command_written_ticket", func(t *testing.T) {
		cell := newForwardTestCell(t)
		cell.cutStep = update.NextPublishTicket
		result, err := cell.run(update.NextCommand)
		if err != errSettleTestCut || result.Forwarded.Step != update.NextPublishTicket || cell.facts.Ticket != update.NextExact {
			t.Fatalf("command returned %+v and %v, want the cut after the ticket", result, err)
		}
		cell.cutStep = 0
		result, err = cell.run(update.NextHost)
		cell.wantTrace(forwardFirst + "land" + forwardAgain + "event18" + forwardSync + "pass" + forwardClose)
		cell.wantClosed(result, err)
	})
}

func TestForwardErrors(t *testing.T) {
	trace := strings.Fields(forwardLongest)
	for index, call := range trace {
		t.Run(fmt.Sprintf("%02d_%s", index+1, strings.ReplaceAll(call, ":", "_")), func(t *testing.T) {
			cell := longestForwardTestCell(t)
			cell.cutCall = index + 1
			result, err := cell.run(update.NextCommand)
			if err != errSettleTestCut {
				t.Errorf("cut at %s returned %v, want the original error", call, err)
			}
			cell.wantTrace(strings.Join(trace[:index+1], " "))
			if result.Opening != cell.opening || result.Forwarded != cell.forwarded || result.Settlement != (port.Settlement{}) {
				t.Errorf("cut at %s lost a last answer or continued to settlement: %+v", call, result)
			}
		})
	}
}

func TestForwardOperationContext(t *testing.T) {
	cell := newForwardTestCell(t)
	work, cancelWork := context.WithCancel(cell.ctx)
	operation, cancelOperation := context.WithCancel(context.WithoutCancel(work))
	t.Cleanup(cancelOperation)
	cell.ctx = operation
	cancelWork()
	if work.Err() != context.Canceled {
		t.Fatal("the work context did not end")
	}
	result, err := cell.run(update.NextCommand)
	cell.wantClosed(result, err)
}

func TestForwardSettlementHandoff(t *testing.T) {
	const exactNames = " observe entry:target:sync binding:target:sync "
	for _, row := range []struct {
		name    string
		want    update.NextStep
		arrange func(*update.NextFacts)
		after   string
	}{
		{"write_entry", update.NextWriteEntry, func(*update.NextFacts) {}, forwardNames + forwardClose},
		{"write_binding", update.NextWriteBinding, func(f *update.NextFacts) {
			f.Entry = update.NextResult
		}, " observe entry:target:sync judge binding:target:write" + forwardClose},
		{"dispose_reserve", update.NextDisposeReserve, func(f *update.NextFacts) {
			f.Entry, f.Binding = update.NextResult, update.NextResult
		}, exactNames + "reserve observe terminal observe close"},
		{"publish_terminal", update.NextPublishForwardTerminal, func(f *update.NextFacts) {
			f.Entry, f.Binding, f.Reserve = update.NextResult, update.NextResult, update.NextAbsent
		}, exactNames + "terminal observe close"},
		{"remove_fence", update.NextRemoveFence, func(f *update.NextFacts) {
			f.Entry, f.Binding, f.Reserve, f.TerminalForward = update.NextResult, update.NextResult, update.NextAbsent, update.NextExact
		}, exactNames + "close"},
	} {
		t.Run(row.name, func(t *testing.T) {
			cell := newForwardTestCell(t)
			state := settleTestForward(t).facts
			row.arrange(&state)
			cell.facts = state
			result, err := cell.run(update.NextCommand)
			cell.wantTrace(forwardFirst + "pass" + row.after)
			cell.wantClosed(result, err)
			if result.Forwarded.Step != row.want {
				t.Errorf("Forward returned step %d, want %d", result.Forwarded.Step, row.want)
			}
		})
	}
}
