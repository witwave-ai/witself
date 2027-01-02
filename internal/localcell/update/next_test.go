package update

import (
	"fmt"
	"reflect"
	"testing"
)

// The cut ID is the row in CUTBOOK2 §1.4. Multiple rows may have the same
// classified facts when the difference concerns the interrupted coordinator.
type nextCut struct {
	id    string
	facts NextFacts
	step  NextStep
}

func nextCuts() []nextCut {
	var rows []nextCut
	rows = append(rows, nextAdmissionCuts()...)
	rows = append(rows, nextForwardCuts()...)
	rows = append(rows, nextAbortCuts()...)
	return append(rows, nextExceptionCuts()...)
}

func TestNextUpdateCuts(t *testing.T) {
	for _, row := range nextCuts() {
		t.Run(row.id, func(t *testing.T) {
			if got, reason := NextUpdateStep(row.facts); got != row.step {
				t.Fatalf("step = %v (%v), want %v", got, reason, row.step)
			}
		})
	}
}

func TestNextUpdateOtherSelection(t *testing.T) {
	facts := nextOldInput()
	facts.Selection = NextOtherSelection
	for _, count := range []NextCount{facts.Events, 0} {
		facts.Events = count
		if step, reason := NextUpdateStep(facts); step != NextHold || reason != nextSelection {
			t.Fatalf("selection refusal with %d encoded events gave %v (%q), want hold (%q)", count, step, reason, nextSelection)
		}
	}
}

func TestNextUpdateMissingEntry(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*NextFacts)
		step   NextStep
		reason NextReason
	}{
		{"host", func(f *NextFacts) { f.Asker = NextHost }, NextHold, nextEntry},
		{"direct", func(f *NextFacts) { f.Asker = NextDirect }, NextHold, nextEntry},
		{"unread asker", func(f *NextFacts) { f.Asker = "" }, NextUnfinished, nextAsker},
		{"foreign entry", func(f *NextFacts) { f.Entry = NextOtherVersion }, NextHold, nextEntry},
		{"missing binding", func(f *NextFacts) { f.Binding = NextMissingVersion }, NextHold, nextBinding},
		{"closed", func(f *NextFacts) {
			f.Operation, f.Fence = NextClosedAbort, NextFenceAbsent
		}, NextHold, nextEntry},
		{"abort decision due", func(f *NextFacts) {
			f.Abort, f.Disposal = NextAbsent, NextNoDisposal
		}, NextRecordAbort, nextAbort},
	} {
		t.Run(row.name, func(t *testing.T) {
			facts := nextOldInput()
			facts.Entry, facts.Abort, facts.Disposal = NextMissingVersion, NextExact, NextDisposalComplete
			row.change(&facts)
			if step, reason := NextUpdateStep(facts); step != row.step || reason != row.reason {
				t.Fatalf("step = %v (%v), want %v (%v)", step, reason, row.step, row.reason)
			}
		})
	}
}

func TestNextUpdateClosedFacts(t *testing.T) {
	for _, row := range []struct {
		operation NextOperation
		want      NextVersion
		other     NextVersion
	}{
		{NextClosedAbort, NextOriginal, NextResult},
		{NextClosedForward, NextResult, NextOriginal},
	} {
		t.Run(string(row.operation), func(t *testing.T) {
			for _, projection := range []struct {
				name           string
				entry, binding NextVersion
				step           NextStep
				reason         NextReason
			}{
				{"settled", row.want, row.want, NextDone, nextSettled},
				{"no binding needed", row.want, NextNotApplicable, NextDone, nextSettled},
				{"entry due before binding", row.other, row.other, NextWriteEntry, nextEntry},
				{"binding due", row.want, row.other, NextWriteBinding, nextBinding},
				{"entry unread", "", row.want, NextUnfinished, nextEntry},
				{"binding unread", row.want, "", NextUnfinished, nextEntry},
				{"entry missing", NextMissingVersion, row.want, NextHold, nextEntry},
				{"binding foreign", row.other, NextOtherVersion, NextHold, nextBinding},
			} {
				t.Run(projection.name, func(t *testing.T) {
					base := NextFacts{Mark: NextAbsent, Fence: NextFenceAbsent, Operation: row.operation, Entry: projection.entry, Binding: projection.binding}
					check := func(facts NextFacts, field string, value any) {
						t.Helper()
						if step, reason := NextUpdateStep(facts); step != projection.step || reason != projection.reason {
							t.Fatalf("%s = %v: step = %v (%v), want %v (%v)", field, value, step, reason, projection.step, projection.reason)
						}
					}
					check(base, "other facts", "all unread")
					typ := reflect.TypeFor[NextFacts]()
					for i := range typ.NumField() {
						field := typ.Field(i)
						switch field.Name {
						case "Mark", "Fence", "Operation", "Entry", "Binding":
							continue
						}
						for _, value := range nextClosedOtherValues(t, field.Type) {
							facts := base
							reflect.ValueOf(&facts).Elem().Field(i).Set(value)
							check(facts, field.Name, value.Interface())
						}
					}
				})
			}
		})
	}
}

func nextClosedOtherValues(t *testing.T, typ reflect.Type) []reflect.Value {
	t.Helper()
	if typ.Kind() == reflect.Uint8 {
		values := make([]reflect.Value, 256)
		for i := range values {
			values[i] = reflect.ValueOf(uint8(i)).Convert(typ)
		}
		return values
	}
	values := map[reflect.Type][]any{
		reflect.TypeFor[NextFence]():     {NextFenceAbsent, NextFenceExact, NextFenceForeign, NextFenceUnsynced, NextUnlinkUnsynced, NextUnlinked},
		reflect.TypeFor[NextSelection](): {NextUntouched, NextPrestaged, NextStaged, NextIntent, NextCommit, NextDiscarded, NextOtherSelection},
		reflect.TypeFor[NextPrograms]():  {NextNever, NextRestricted, NextPrivatePG, NextDeparted, NextRecoveryPending, NextDepartureUnproved},
		reflect.TypeFor[NextCandidate](): {NextNoCandidate, NextPartial, NextWhole, NextClean, NextDirty},
		reflect.TypeFor[NextLayout]():    {NextSourceLayout, NextFirstMove, NextSecondMove, NextOtherLayout},
		reflect.TypeFor[NextVersion]():   {NextOriginal, NextResult, NextEqual, NextNotApplicable, NextMissingVersion, NextOtherVersion},
		reflect.TypeFor[NextDisposal]():  {NextNoDisposal, NextDisposalTicket, NextDisposalRemoved, NextDisposalDurable, NextDisposalRemainder, NextDisposalComplete, NextDisposalOther},
		reflect.TypeFor[NextAsker]():     {NextCommand, NextHost, NextDirect},
	}[typ]
	if len(values) == 0 {
		t.Fatalf("no alternate observations for %v", typ)
	}
	result := []reflect.Value{reflect.Zero(typ), reflect.ValueOf("unrelated observation").Convert(typ)}
	for _, value := range values {
		result = append(result, reflect.ValueOf(value))
	}
	return result
}

func TestNextUpdateCleanRecovery(t *testing.T) {
	facts := nextCommitInput()
	facts.Events, facts.Programs, facts.Candidate = 18, NextDeparted, NextClean
	for _, row := range []struct {
		name   string
		change func(*NextFacts)
		step   NextStep
		reason NextReason
	}{
		{"proof unread", func(f *NextFacts) { f.SQL = 0 }, NextUnfinished, nextSQL},
		{"proof foreign", func(f *NextFacts) { f.SQL = NextOther }, NextHold, nextSQL},
		{"exact evidence", func(f *NextFacts) { f.SQL = NextExact }, NextRestoreSettings, nextSettings},
		{"exact evidence with pending permit", func(f *NextFacts) {
			f.Programs, f.SQL = NextRecoveryPending, NextExact
		}, NextHold, nextPrograms},
		{"unread evidence with pending permit", func(f *NextFacts) {
			f.Programs, f.SQL = NextRecoveryPending, 0
		}, NextUnfinished, nextSQL},
		{"departure unproved", func(f *NextFacts) { f.Programs = NextDepartureUnproved }, NextUnfinished, nextPrograms},
		{"live private server launched here", func(f *NextFacts) {
			f.Programs, f.PGLaunchedHere = NextPrivatePG, NextExact
		}, NextPersistSQL, nextSQL},
		{"surviving private server", func(f *NextFacts) {
			f.Programs, f.PGLaunchedHere = NextPrivatePG, NextAbsent
		}, NextEndPrivatePG, nextPrograms},
		{"source already moved", func(f *NextFacts) { f.Layout = NextFirstMove }, NextHold, nextSQL},
		{"before commit event", func(f *NextFacts) { f.Events = 17 }, NextAppendCommit, nextProgress},
		{"whole copy", func(f *NextFacts) { f.Candidate = NextWhole }, NextHold, nextSQL},
		{"abort direction", func(f *NextFacts) {
			f.Selection, f.Events, f.Abort = NextDiscarded, 17, NextExact
		}, NextPublishDisposal, nextDisposal},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := facts
			row.change(&input)
			if step, reason := NextUpdateStep(input); step != row.step || reason != row.reason {
				t.Fatalf("step = %v (%v), want %v (%v)", step, reason, row.step, row.reason)
			}
		})
	}
}

func TestNextUpdatePrivatePGOrigin(t *testing.T) {
	facts := nextCommitInput()
	facts.Events, facts.Programs = 18, NextPrivatePG
	for _, row := range []struct {
		name   string
		origin NextProof
		step   NextStep
		reason NextReason
	}{
		{"owned", NextExact, NextPersistSQL, nextSQL},
		{"survivor", NextAbsent, NextEndPrivatePG, nextPrograms},
		{"unread", 0, NextUnfinished, nextPrograms},
		{"pending", NextPending, NextHold, nextPrograms},
		{"other", NextOther, NextHold, nextPrograms},
		{"foreign", NextProof(255), NextHold, nextPrograms},
	} {
		for _, asker := range []NextAsker{NextCommand, NextHost, NextDirect} {
			t.Run(row.name+"/"+string(asker), func(t *testing.T) {
				input := facts
				input.PGLaunchedHere, input.Asker = row.origin, asker
				if step, reason := NextUpdateStep(input); step != row.step || reason != row.reason {
					t.Fatalf("origin %v: step = %v (%v), want %v (%v)", row.origin, step, reason, row.step, row.reason)
				}
			})
		}
	}
}

func TestNextUpdateSQLBeforePrivatePGOrigin(t *testing.T) {
	facts := nextCommitInput()
	facts.Events, facts.Programs = 18, NextPrivatePG
	for _, row := range []struct {
		name        string
		sql, origin NextProof
		step        NextStep
		reason      NextReason
	}{
		{"unread SQL", 0, NextExact, NextUnfinished, nextSQL},
		{"exact SQL", NextExact, NextOther, NextEndPrivatePG, nextPrograms},
		{"pending SQL", NextPending, NextExact, NextHold, nextSQL},
		{"other SQL", NextOther, NextAbsent, NextHold, nextSQL},
		{"foreign SQL", NextProof(255), 0, NextHold, nextSQL},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := facts
			input.SQL, input.PGLaunchedHere = row.sql, row.origin
			if step, reason := NextUpdateStep(input); step != row.step || reason != row.reason {
				t.Fatalf("SQL %v: step = %v (%v), want %v (%v)", row.sql, step, reason, row.step, row.reason)
			}
		})
	}
}

func TestNextUpdateDirtyRecovery(t *testing.T) {
	for _, program := range []struct {
		state  NextPrograms
		reason NextReason
	}{
		{NextDeparted, nextCandidate},
		{NextRecoveryPending, nextPrograms},
	} {
		for _, row := range []struct {
			name string
			sql  NextProof
			step NextStep
		}{
			{"exact SQL", NextExact, NextRecoverCandidate},
			{"absent SQL", NextAbsent, NextRecoverCandidate},
			{"unread SQL", 0, NextUnfinished},
			{"pending SQL", NextPending, NextHold},
			{"other SQL", NextOther, NextHold},
			{"foreign SQL", NextProof(255), NextHold},
		} {
			t.Run(string(program.state)+"/"+row.name, func(t *testing.T) {
				facts := nextCommitInput()
				facts.Events, facts.Programs, facts.SQL, facts.PGLaunchedHere = 18, program.state, row.sql, 0
				why := nextSQL
				if row.step == NextRecoverCandidate {
					why = program.reason
				}
				if step, reason := NextUpdateStep(facts); step != row.step || reason != why {
					t.Fatalf("dirty recovery with SQL %v: step = %v (%v), want %v (%v)", row.sql, step, reason, row.step, why)
				}
			})
		}
	}
}

func TestNextUpdateUnobservedFacts(t *testing.T) {
	for _, row := range nextCuts() {
		t.Run(row.id, func(t *testing.T) {
			wantStep, wantReason := NextUpdateStep(row.facts)
			known := reflect.TypeOf(row.facts)
			for i := range known.NumField() {
				facts := row.facts
				reflect.ValueOf(&facts).Elem().Field(i).SetZero()
				gotStep, gotReason := NextUpdateStep(facts)
				if gotStep != NextUnfinished && (gotStep != wantStep || gotReason != wantReason) {
					t.Errorf("missing %s gave %v (%v), want %v (%v) or unfinished", known.Field(i).Name, gotStep, gotReason, wantStep, wantReason)
				}
			}
		})
	}
}

// nextWalk records the input before each effect. Comparing inputs also catches
// loops that alternate between different effects.
func nextWalk(t *testing.T, input NextFacts) ([]NextFacts, NextFacts, NextStep) {
	t.Helper()
	var path []NextFacts
	seen := make(map[NextFacts]bool)
	for {
		step, reason := NextUpdateStep(input)
		if input.Selection == NextCommit && input.Programs == NextPrivatePG && input.SQL == NextAbsent {
			if step == NextPersistSQL && input.PGLaunchedHere != NextExact {
				t.Fatalf("walk requested SQL without a launch on this acquisition: %+v", input)
			}
			if step == NextEndPrivatePG && input.PGLaunchedHere != NextAbsent {
				t.Fatalf("walk requested departure with missing SQL without a proved survivor: %+v", input)
			}
		}
		if seen[input] {
			t.Fatalf("walk repeated %+v at %v (%v)", input, step, reason)
		}
		seen[input] = true
		switch step {
		case NextDone, NextHold, NextUnfinished, NextNotOurs:
			return path, input, step
		}
		path = append(path, input)
		after := nextEffect(t, input, step)
		assertNextEffectOrigin(t, input, after, step)
		input = after
	}
}

func appendNextCuts(rows []nextCut, facts NextFacts, step NextStep, ids ...string) []nextCut {
	for _, id := range ids {
		rows = append(rows, nextCut{id, facts, step})
	}
	return rows
}

// 04a, 12d–12f, 13a, 23a, 24a and 24c belong to a continuous command.
// 24b belongs to exact discard consent, which the classifier cannot grant.
func nextAdmissionCuts() []nextCut {
	idle := nextOldInput()
	idle.Operation, idle.Fence = NextNoOperation, NextFenceAbsent
	tornOpener := idle
	tornOpener.Operation = NextTornOpener
	rows := []nextCut{{"00", idle, NextDone}, {"05", tornOpener, NextHold}}

	open := nextOldInput()
	unsynced := open
	unsynced.Prefix, unsynced.Fence = NextPending, NextFenceAbsent
	rows = append(rows, nextCut{"05a", unsynced, NextSyncPrefix})
	unfenced := open
	unfenced.Fence = NextFenceAbsent
	rows = append(rows, nextCut{"06", unfenced, NextReplayFence}, nextCut{"07", open, NextRecordAbort})

	open.Events = 2 // One complete event.
	rows = appendNextCuts(rows, open, NextRecordAbort, "08", "08a", "08b")
	open.Events = 10
	rows = append(rows, nextCut{"09/absent", open, NextRecordAbort})
	open.Candidate, open.Reserve = NextPartial, NextExact
	rows = appendNextCuts(rows, open, NextRecordAbort, "09/partial", "09a")
	open.Candidate = NextWhole
	rows = appendNextCuts(rows, open, NextRecordAbort,
		"10", "11", "12", "12a", "12b", "12c", "13", "14", "15", "16", "17", "17a", "18", "18a")

	open.Selection = NextStaged
	rows = appendNextCuts(rows, open, NextRecordAbort, "19", "19a")
	open.Events = 11
	rows = append(rows, nextCut{"20", open, NextRecordAbort})
	open.Events = 12
	rows = append(rows, nextCut{"20a", open, NextRecordAbort})
	open.Candidate, open.Programs = NextDirty, NextRestricted
	rows = appendNextCuts(rows, open, NextRecordAbort, "21", "21a", "21b", "21c")
	open.Events = 13
	rows = appendNextCuts(rows, open, NextRecordAbort, "22", "22a")
	open.Events = 17
	rows = append(rows, nextCut{"23", open, NextRecordAbort})
	open.Selection = NextIntent
	rows = append(rows, nextCut{"24", open, NextHold})
	open.Selection = NextDiscarded
	return appendNextCuts(rows, open, NextRecordAbort, "25", "25a")
}

func nextOldInput() NextFacts {
	return NextFacts{
		Mark: NextAbsent, Operation: NextOpen, Prefix: NextExact, Suffix: NextAbsent,
		Fence: NextFenceExact, Selection: NextUntouched, Events: 1,
		Admission: NextExact, Reserve: NextAbsent, Abort: NextAbsent,
		TerminalAbort: NextAbsent, TerminalForward: NextAbsent,
		Programs: NextNever, Candidate: NextNoCandidate, SQL: NextAbsent,
		Settings: NextPending, Ticket: NextAbsent, Layout: NextSourceLayout,
		LayoutDurable: NextExact, Manifest: NextOriginal, Reference: NextOriginal,
		ReferenceDurable: NextExact, Disposal: NextNoDisposal,
		Entry: NextOriginal, Binding: NextOriginal, Asker: NextCommand,
	}
}

func nextCommitInput() NextFacts {
	facts := nextOldInput()
	facts.Selection, facts.Events = NextCommit, 17
	facts.Programs, facts.Candidate, facts.Reserve = NextRestricted, NextDirty, NextExact
	return facts
}

func nextForwardCuts() []nextCut {
	facts := nextCommitInput()
	facts.PGLaunchedHere = NextExact
	rows := appendNextCuts(nil, facts, NextAppendCommit, "26", "26a/proposed")
	tornCommit := facts
	tornCommit.Suffix = NextExact
	rows = append(rows, nextCut{"26a/torn", tornCommit, NextTrimSuffix})

	facts.Events = 18
	rows = appendNextCuts(rows, facts, NextEndRestricted, "27", "28")
	facts.Programs = NextPrivatePG
	rows = append(rows, nextCut{"28a", facts, NextPersistSQL})
	survivor := facts
	survivor.PGLaunchedHere = NextAbsent
	rows = append(rows, nextCut{"28a survivor", survivor, NextEndPrivatePG})
	facts.SQL = NextExact
	rows = appendNextCuts(rows, facts, NextEndPrivatePG, "28b", "28c")
	facts.Programs, facts.PGLaunchedHere = NextDeparted, 0
	rows = append(rows, nextCut{"28d", facts, NextRecoverCandidate})
	absentFinal := facts
	absentFinal.SQL = NextAbsent
	rows = append(rows, nextCut{"28d missing SQL", absentFinal, NextRecoverCandidate})
	facts.Programs = NextRecoveryPending
	rows = append(rows, nextCut{"28e", facts, NextRecoverCandidate})
	absentFinal.Programs = NextRecoveryPending
	rows = append(rows, nextCut{"28e missing SQL", absentFinal, NextRecoverCandidate})
	facts.Programs, facts.Candidate = NextDeparted, NextClean
	rows = append(rows, nextCut{"28f", facts, NextRestoreSettings})
	missingSQL := facts
	missingSQL.SQL = NextAbsent
	rows = append(rows, nextCut{"28g", missingSQL, NextRecoverCandidate})
	missingSQL.Programs = NextRecoveryPending
	rows = append(rows, nextCut{"28g pending permit", missingSQL, NextRecoverCandidate})
	facts.Settings = NextExact
	rows = append(rows, nextCut{"28h", facts, NextPublishTicket})

	facts.Ticket = NextExact
	rows = appendNextCuts(rows, facts, NextMoveSource, "29", "29a")
	facts.Layout, facts.LayoutDurable = NextFirstMove, NextPending
	rows = appendNextCuts(rows, facts, NextSyncSource, "30", "30a")
	facts.LayoutDurable = NextExact
	rows = append(rows, nextCut{"30b", facts, NextMoveCandidate})
	facts.Layout, facts.LayoutDurable = NextSecondMove, NextPending
	facts.Candidate = NextNoCandidate
	rows = appendNextCuts(rows, facts, NextSyncCandidate, "31", "31a")
	equal := facts
	equal.Manifest = NextEqual
	rows = append(rows, nextCut{"31/equal", equal, NextSyncCandidate})
	facts.LayoutDurable = NextExact
	rows = append(rows, nextCut{"31b", facts, NextPublishManifest})
	equal.LayoutDurable = NextExact
	rows = append(rows, nextCut{"31b/equal", equal, NextAdvanceReference})
	facts.Manifest = NextResult
	rows = appendNextCuts(rows, facts, NextAdvanceReference, "32", "32a")
	facts.Reference, facts.ReferenceDurable = NextResult, NextPending
	rows = append(rows, nextCut{"32b", facts, NextSyncReference})
	facts.ReferenceDurable = NextExact
	rows = append(rows, nextCut{"32c", facts, NextAppendLanding})
	facts.Events = 19
	return append(rows, nextForwardTerminalCuts(facts)...)
}

func nextForwardTerminalCuts(facts NextFacts) []nextCut {
	rows := []nextCut{{"33", facts, NextWriteEntry}}
	missing := facts
	missing.Entry = NextMissingVersion
	rows = append(rows, nextCut{"38b-forward", missing, NextWriteEntry})
	host := facts
	host.Asker = NextHost
	rows = appendNextCuts(rows, host, NextDisposeReserve, "33a/reserve", "35a/reserve")
	host.Reserve = NextAbsent
	rows = appendNextCuts(rows, host, NextPublishForwardTerminal, "33a", "35a")
	facts.Entry = NextResult
	rows = append(rows, nextCut{"34", facts, NextWriteBinding})
	facts.Binding = NextResult
	rows = append(rows, nextCut{"35/reserve", facts, NextDisposeReserve})
	facts.Reserve = NextAbsent
	rows = append(rows, nextCut{"35", facts, NextPublishForwardTerminal})
	optional := facts
	optional.Binding = NextNotApplicable
	rows = append(rows, nextCut{"35/no-binding", optional, NextPublishForwardTerminal})

	host.TerminalForward = NextExact
	rows = append(rows, nextCut{"36c", host, NextRemoveFence})
	command := host
	command.Asker = NextCommand
	rows = append(rows, nextCut{"36", command, NextWriteEntry})
	command.Entry = NextResult
	rows = append(rows, nextCut{"36a", command, NextWriteBinding})
	command.Binding = NextResult
	rows = append(rows, nextCut{"36b", command, NextRemoveFence})

	command.Fence = NextFenceAbsent
	rows = append(rows, nextCut{"37", command, NextReplayFence})
	command.Fence = NextUnlinkUnsynced
	rows = append(rows, nextCut{"37a", command, NextSyncFenceRemoval})
	command.Fence = NextUnlinked
	rows = append(rows, nextCut{"37b", command, NextCloseOperation})
	command.Operation, command.Fence = NextClosedForward, NextFenceAbsent
	rows = append(rows, nextCut{"38", command, NextDone})
	host.Operation, host.Fence = NextClosedForward, NextFenceAbsent
	rows = append(rows, nextCut{"38/host projections", host, NextWriteEntry})
	host.Asker = NextCommand
	rows = append(rows, nextCut{"38/command-after-host", host, NextWriteEntry})
	command.Operation, command.Prefix = NextOpen, NextPending
	return append(rows, nextCut{"38a", command, NextSyncPrefix})
}

func nextAbortCuts() []nextCut {
	facts := nextOldInput()
	facts.Selection, facts.Events, facts.Abort = NextDiscarded, 17, NextExact
	facts.Programs, facts.Candidate = NextRestricted, NextDirty
	facts.Reserve = NextExact
	rows := appendNextCuts(nil, facts, NextEndRestricted, "39", "39a", "39b")
	facts.Programs = NextPrivatePG
	rows = append(rows, nextCut{"39b/private", facts, NextEndPrivatePG})
	facts.Programs = NextDeparted
	rows = append(rows, nextCut{"39c", facts, NextPublishDisposal})
	empty := nextOldInput()
	empty.Abort = NextExact
	rows = append(rows, nextCut{"39d", empty, NextPublishDisposal})
	empty.Disposal = NextDisposalRemoved
	rows = append(rows, nextCut{"39d/ticket", empty, NextSyncDisposal})

	facts.Disposal = NextDisposalTicket
	rows = append(rows, nextCut{"40", facts, NextRemoveCandidate})
	facts.Disposal, facts.Candidate = NextDisposalRemoved, NextNoCandidate
	rows = append(rows, nextCut{"40a", facts, NextSyncDisposal})
	facts.Disposal = NextDisposalDurable
	rows = append(rows, nextCut{"40b", facts, NextCompleteDisposal})
	facts.Disposal = NextDisposalRemainder
	rows = append(rows, nextCut{"40c", facts, NextSettleRemainder})
	facts.Disposal = NextDisposalComplete
	rows = append(rows, nextCut{"40c/disposed", facts, NextDisposeReserve})
	facts.Entry, facts.Binding = NextResult, NextResult
	return append(rows, nextAbortTerminalCuts(facts)...)
}

func nextAbortTerminalCuts(facts NextFacts) []nextCut {
	rows := []nextCut{{"41b", facts, NextWriteEntry}}
	host := facts
	host.Asker = NextHost
	rows = appendNextCuts(rows, host, NextDisposeReserve, "41c/reserve", "43a/reserve")
	host.Reserve = NextAbsent
	rows = appendNextCuts(rows, host, NextPublishAbortTerminal, "41c", "43a")
	facts.Entry = NextOriginal
	rows = append(rows, nextCut{"42", facts, NextWriteBinding})
	facts.Binding = NextOriginal
	rows = append(rows, nextCut{"43/reserve", facts, NextDisposeReserve})
	facts.Reserve = NextAbsent
	rows = append(rows, nextCut{"43", facts, NextPublishAbortTerminal})

	host.TerminalAbort = NextExact
	rows = append(rows, nextCut{"44c", host, NextRemoveFence})
	command := host
	command.Asker = NextCommand
	rows = append(rows, nextCut{"44", command, NextWriteEntry})
	command.Entry = NextOriginal
	rows = append(rows, nextCut{"44a", command, NextWriteBinding})
	command.Binding = NextOriginal
	rows = append(rows, nextCut{"44b", command, NextRemoveFence})

	command.Fence = NextFenceAbsent
	rows = append(rows, nextCut{"45", command, NextReplayFence})
	command.Fence = NextUnlinkUnsynced
	rows = append(rows, nextCut{"45a", command, NextSyncFenceRemoval})
	command.Fence = NextUnlinked
	rows = append(rows, nextCut{"45b", command, NextCloseOperation})
	command.Operation, command.Fence = NextClosedAbort, NextFenceAbsent
	rows = append(rows, nextCut{"46", command, NextDone})
	host.Operation, host.Fence = NextClosedAbort, NextFenceAbsent
	rows = append(rows, nextCut{"46/host projections", host, NextWriteEntry})
	host.Asker = NextCommand
	rows = append(rows, nextCut{"46/command-after-host", host, NextWriteEntry})
	command.Operation, command.Prefix = NextOpen, NextPending
	return append(rows, nextCut{"46a", command, NextSyncPrefix})
}

func nextExceptionCuts() []nextCut {
	facts := nextOldInput()
	marked := NextFacts{Mark: NextExact, Operation: NextForeign}
	rows := appendNextCuts(nil, marked, NextNotOurs, "38c", "38d", "38e", "38f")
	preMark := facts
	preMark.Abort, preMark.TerminalAbort = NextExact, NextExact
	preMark.Entry, preMark.Disposal = NextMissingVersion, NextDisposalComplete
	rows = append(rows, nextCut{"38b", preMark, NextWriteEntry})

	facts.Suffix = NextExact
	rows = append(rows, nextCut{"47", facts, NextTrimSuffix})
	facts.Prefix = NextPending
	rows = append(rows, nextCut{"47a/still-torn", facts, NextSyncPrefix})
	facts.Suffix = NextAbsent
	rows = appendNextCuts(rows, facts, NextSyncPrefix, "47a/shortened", "47b")
	facts = preMark
	facts.Entry, facts.Suffix, facts.Fence = NextOriginal, NextExact, NextFenceAbsent
	rows = append(rows, nextCut{"47c", facts, NextTrimSuffix})

	facts = nextOldInput()
	facts.Fence = NextFenceAbsent
	rows = append(rows, nextCut{"48", facts, NextReplayFence})
	facts.Fence = NextFenceUnsynced
	rows = append(rows, nextCut{"48a", facts, NextSyncFence})
	facts.Fence = NextFenceExact
	rows = append(rows, nextCut{"48b", facts, NextRecordAbort})

	lost := facts
	lost.Admission = NextOther
	rows = append(rows, nextCut{"49", lost, NextHold})
	lost = facts
	lost.Layout = NextOtherLayout
	rows = append(rows, nextCut{"49a", lost, NextHold})
	lost.Selection, lost.Events, lost.Layout = NextStaged, 11, NextSourceLayout
	rows = append(rows, nextCut{"49b", lost, NextRecordAbort})
	lost.Selection, lost.Events = NextIntent, 17
	rows = append(rows, nextCut{"49c", lost, NextHold})
	lost = nextCommitInput()
	lost.Events, lost.Layout = 18, NextOtherLayout
	rows = append(rows, nextCut{"49d", lost, NextHold})
	unread := lost
	unread.Candidate = ""
	rows = append(rows, nextCut{"49d/unread", unread, NextHold})
	lost.Layout, lost.Programs = NextSourceLayout, NextDepartureUnproved
	rows = append(rows, nextCut{"49e", lost, NextUnfinished})
	facts.Reserve = NextPending
	rows = append(rows, nextCut{"49f", facts, NextReleaseReserve})
	facts.Operation = NextNoOperation
	rows = append(rows, nextCut{"50", facts, NextUnfinished})
	facts = nextOldInput()
	facts.Selection = ""
	return append(rows, nextCut{"51", facts, NextUnfinished})
}

func TestNextUpdateProgressProduct(t *testing.T) {
	windows := []struct {
		selection NextSelection
		first     int
		last      int
	}{
		{NextUntouched, 0, 9}, {NextPrestaged, 0, 16}, {NextStaged, 9, 16},
		{NextIntent, 16, 16}, {NextDiscarded, 16, 16}, {NextCommit, 16, 18},
	}
	suffixes := []struct {
		name  string
		proof NextProof
	}{
		{"unread", 0}, {"observed absent", NextAbsent}, {"admissible", NextExact}, {"foreign", NextOther},
	}
	admitted := 0
	for _, window := range windows {
		for count := range 19 {
			valid := count >= window.first && count <= window.last
			if valid {
				admitted++
			}
			for _, suffix := range suffixes {
				name := fmt.Sprintf("%s/%02d/%s", window.selection, count, suffix.name)
				t.Run(name, func(t *testing.T) {
					facts, want, reason := nextProgressFixture(window.selection, count, valid)
					facts.Suffix = suffix.proof
					switch suffix.proof {
					case 0:
						want, reason = NextUnfinished, nextSuffix
					case NextExact:
						// An independently authenticated suffix is normalized before the image is compared.
						want, reason = NextTrimSuffix, nextSuffix
					case NextOther:
						want, reason = NextHold, nextSuffix
					}
					if got, why := NextUpdateStep(facts); got != want || why != reason {
						t.Fatalf("step = %v (%v), want %v (%v)", got, why, want, reason)
					}
				})
			}
		}
	}
	if admitted != 40 {
		t.Fatalf("progress table admits %d pairs, want 40", admitted)
	}
}

func nextProgressFixture(selection NextSelection, count int, valid bool) (NextFacts, NextStep, NextReason) {
	facts := nextOldInput()
	if selection == NextCommit {
		facts = nextCommitInput()
	}
	facts.Selection, facts.Events = selection, NextCount(count+1)
	switch {
	case !valid:
		return facts, NextHold, nextProgress
	case selection == NextIntent:
		return facts, NextHold, nextSelection
	case selection != NextCommit:
		return facts, NextRecordAbort, nextAbort
	case count == 16:
		return facts, NextAppendCommit, nextProgress
	case count == 17:
		return facts, NextEndRestricted, nextPrograms
	default:
		facts.Programs, facts.Candidate = NextDeparted, NextNoCandidate
		facts.SQL, facts.Settings, facts.Ticket = NextExact, NextExact, NextExact
		facts.Layout, facts.Manifest, facts.Reference = NextSecondMove, NextResult, NextResult
		return facts, NextWriteEntry, nextEntry
	}
}

func nextEffect(t *testing.T, facts NextFacts, step NextStep) NextFacts {
	t.Helper()
	switch step {
	case NextSyncPrefix:
		facts.Prefix = NextExact
	case NextTrimSuffix:
		facts.Suffix = NextAbsent
	case NextReplayFence, NextSyncFence:
		facts.Fence = NextFenceExact
	case NextReleaseReserve:
		facts.Reserve = NextExact // Some of its pieces are left.
	case NextDisposeReserve:
		facts.Reserve = NextAbsent
	case NextRecordAbort:
		facts.Abort = NextExact
	case NextEndRestricted:
		facts.Programs = NextPrivatePG
	case NextEndPrivatePG:
		facts.Programs, facts.PGLaunchedHere = NextDeparted, 0
		if facts.Selection == NextCommit {
			facts.Candidate = NextClean
		}
	case NextPersistSQL:
		facts.SQL = NextExact
	case NextRecoverCandidate:
		facts.Programs, facts.SQL, facts.PGLaunchedHere = NextPrivatePG, NextAbsent, NextExact
	case NextRestoreSettings:
		facts.Settings = NextExact
	case NextPublishTicket:
		facts.Ticket = NextExact
	case NextMoveSource:
		facts.Layout, facts.LayoutDurable = NextFirstMove, NextPending
	case NextSyncSource, NextSyncCandidate:
		facts.LayoutDurable = NextExact
	case NextMoveCandidate:
		facts.Layout, facts.LayoutDurable = NextSecondMove, NextPending
		facts.Candidate = NextNoCandidate
	case NextPublishManifest:
		facts.Manifest = NextResult
	case NextAdvanceReference:
		facts.Reference, facts.ReferenceDurable = NextResult, NextPending
	case NextSyncReference:
		facts.ReferenceDurable = NextExact
	case NextAppendCommit, NextAppendLanding:
		facts.Events++
	case NextPublishDisposal:
		facts.Disposal = NextDisposalTicket
		if facts.Candidate == NextNoCandidate {
			facts.Disposal = NextDisposalRemoved
		}
	case NextRemoveCandidate:
		facts.Candidate, facts.Disposal = NextNoCandidate, NextDisposalRemoved
	case NextSyncDisposal:
		facts.Disposal = NextDisposalDurable
	case NextCompleteDisposal, NextSettleRemainder:
		facts.Disposal = NextDisposalComplete
	case NextWriteEntry:
		facts.Entry = nextSelectedVersion(facts.Selection)
	case NextWriteBinding:
		facts.Binding = nextSelectedVersion(facts.Selection)
	case NextPublishAbortTerminal:
		facts.TerminalAbort = NextExact
	case NextPublishForwardTerminal:
		facts.TerminalForward = NextExact
	case NextRemoveFence:
		facts.Fence = NextUnlinkUnsynced
	case NextSyncFenceRemoval:
		facts.Fence = NextUnlinked
	case NextCloseOperation:
		facts.Operation = NextClosedAbort
		if facts.Selection == NextCommit {
			facts.Operation = NextClosedForward
		}
		facts.Fence = NextFenceAbsent
	default:
		t.Fatalf("effect model does not cover step %v", step)
	}
	return facts
}

func assertNextEffectOrigin(t *testing.T, before, after NextFacts, step NextStep) {
	t.Helper()
	var want NextProof
	switch step {
	case NextEndRestricted:
		want = before.PGLaunchedHere
	case NextEndPrivatePG:
		want = 0
	case NextRecoverCandidate:
		want = NextExact
	default:
		return
	}
	if after.PGLaunchedHere != want {
		t.Fatalf("origin immediately after %v = %v, want %v", step, after.PGLaunchedHere, want)
	}
}

func nextSelectedVersion(selection NextSelection) NextVersion {
	if selection == NextCommit {
		return NextResult
	}
	return NextOriginal
}

func TestNextUpdateWalk(t *testing.T) {
	for _, row := range nextCuts() {
		t.Run(row.id, func(t *testing.T) {
			path, end, endStep := nextWalk(t, row.facts)
			if len(path) == 0 {
				if endStep != row.step {
					t.Fatalf("walk ended at %v, want %v", endStep, row.step)
				}
				if row.step == NextDone && row.facts.Operation == NextClosedAbort {
					assertNextClosedAbort(t, row.facts, path, end, endStep)
				}
				return
			}
			if row.facts.Selection == NextCommit {
				assertNextClosedForward(t, end, endStep)
			} else {
				assertNextClosedAbort(t, row.facts, path, end, endStep)
			}
			assertNextWalkRestarts(t, path, end)
		})
	}
}

func assertNextClosedForward(t *testing.T, end NextFacts, endStep NextStep) {
	t.Helper()
	if endStep != NextDone || end.Selection != NextCommit || end.Operation != NextClosedForward || end.Fence != NextFenceAbsent {
		t.Fatalf("forward walk failed to close at %v with %+v", endStep, end)
	}
}

func assertNextClosedAbort(t *testing.T, input NextFacts, path []NextFacts, end NextFacts, endStep NextStep) {
	t.Helper()
	if endStep != NextDone || end.Selection != input.Selection || end.Operation != NextClosedAbort || end.Fence != NextFenceAbsent {
		t.Fatalf("abort walk changed direction or failed to close at %v with %+v", endStep, end)
	}
	for _, state := range append(path, end) {
		if state.Layout != NextSourceLayout || state.Manifest != NextOriginal || state.Reference != NextOriginal {
			t.Fatalf("abort changed source data: %+v", state)
		}
	}
}

func assertNextWalkRestarts(t *testing.T, path []NextFacts, end NextFacts) {
	t.Helper()
	for _, before := range path {
		step, _ := NextUpdateStep(before)
		after := nextEffect(t, before, step)
		cuts := nextInterruptions(before, after, step)
		if step == NextRecoverCandidate {
			if len(cuts) != 3 {
				t.Fatalf("recovery has %d cut snapshots, want before, after, and before permission", len(cuts))
			}
			pending := cuts[2]
			if pending.Programs != NextRecoveryPending || pending.SQL != before.SQL || pending.PGLaunchedHere != 0 {
				t.Fatalf("before recovery permission: programs %q, SQL %v, origin %v, want pending permit, SQL %v, unread origin", pending.Programs, pending.SQL, pending.PGLaunchedHere, before.SQL)
			}
		}
		for i, cut := range cuts {
			if (i == 0 && before.PGLaunchedHere == NextExact || i == 1 && after.PGLaunchedHere == NextExact) && cut.PGLaunchedHere != NextAbsent {
				t.Fatalf("successor at %v with programs %q: origin = %v, want survivor", step, cut.Programs, cut.PGLaunchedHere)
			}
			restartPath, restarted, restartStep := nextWalk(t, cut)
			if restarted != end || restartStep != NextDone {
				t.Fatalf("second cut at %v with %+v ended at %v with %+v, want %+v", step, cut, restartStep, restarted, end)
			}
			if end.Operation == NextClosedAbort {
				assertNextClosedAbort(t, cut, restartPath, restarted, restartStep)
			}
			if end.Asker != NextCommand {
				assertNextCarrierNames(t, cut, restartPath, restarted)
			}
		}
	}
}

// The before and after snapshots include a successor holder. In particular,
// a cut loses a same-holder receipt for the maintenance-fence unlink.
func nextInterruptions(before, after NextFacts, step NextStep) []NextFacts {
	cuts := []NextFacts{before, after}
	visible := after
	switch step {
	case NextTrimSuffix:
		visible.Prefix = NextPending
		cuts = append(cuts, visible)
	case NextReplayFence:
		visible.Fence = NextFenceUnsynced
		cuts = append(cuts, visible)
	case NextAppendCommit, NextAppendLanding, NextCloseOperation:
		visible.Operation = before.Operation // A visible done line is not yet a classified closure.
		visible.Prefix = NextPending
		torn := before
		torn.Suffix = NextExact
		cuts = append(cuts, visible, torn)
	case NextRecoverCandidate:
		visible.Programs, visible.SQL, visible.PGLaunchedHere = NextRecoveryPending, before.SQL, 0
		cuts = append(cuts, visible)
	}
	for i := range cuts {
		if cuts[i].PGLaunchedHere == NextExact {
			cuts[i].PGLaunchedHere = NextAbsent
		}
		if cuts[i].Disposal == NextDisposalDurable {
			cuts[i].Disposal = NextDisposalRemoved
		}
		switch cuts[i].Fence {
		case NextUnlinkUnsynced, NextUnlinked:
			cuts[i].Fence = NextFenceAbsent
		}
	}
	return cuts
}

func TestNextUpdateStartingCarriers(t *testing.T) {
	for _, row := range nextCuts() {
		for _, asker := range []NextAsker{NextHost, NextDirect} {
			t.Run(row.id+"/"+string(asker), func(t *testing.T) {
				facts := row.facts
				facts.Asker = asker
				path, end, endStep := nextWalk(t, facts)
				assertNextCarrierNames(t, facts, path, end)
				want := row.step
				if facts.Entry == NextMissingVersion && want == NextWriteEntry {
					want = NextHold
				}
				switch want {
				case NextHold, NextUnfinished, NextNotOurs:
					if endStep != want {
						t.Fatalf("starting carrier ended at %v, want %v", endStep, want)
					}
					return
				}
				if facts.Selection == NextCommit {
					assertNextClosedForward(t, end, endStep)
					assertNextWalkRestarts(t, path, end)
				} else if facts.Operation == NextOpen || facts.Operation == NextClosedAbort {
					assertNextClosedAbort(t, facts, path, end, endStep)
					assertNextWalkRestarts(t, path, end)
				}
			})
		}
	}
}

func assertNextCarrierNames(t *testing.T, input NextFacts, path []NextFacts, end NextFacts) {
	t.Helper()
	for _, state := range append(path, end) {
		if state.Operation == NextClosedAbort || state.Operation == NextClosedForward {
			return // After closure the names are due for any asker.
		}
		step, _ := NextUpdateStep(state)
		if step == NextWriteEntry || step == NextWriteBinding || state.Entry != input.Entry || state.Binding != input.Binding {
			t.Fatalf("starting carrier could change a projection at %v with %+v", step, state)
		}
	}
}

func TestNextUpdateRuleOrder(t *testing.T) {
	cases := []struct {
		name   string
		change func(*NextFacts)
		step   NextStep
		reason NextReason
	}{
		{"mark first", func(f *NextFacts) {
			f.Mark, f.Operation, f.Prefix = NextExact, NextForeign, NextPending
		}, NextNotOurs, nextMark},
		{"unclassifiable removal mark", func(f *NextFacts) {
			f.Mark = NextOther
		}, NextHold, nextMark},
		{"foreign operation before sync", func(f *NextFacts) {
			f.Operation, f.Prefix, f.Suffix = NextForeign, NextPending, NextExact
		}, NextHold, nextOperation},
		{"prefix before truncation", func(f *NextFacts) {
			f.Prefix, f.Suffix, f.Fence = NextPending, NextExact, NextFenceAbsent
		}, NextSyncPrefix, nextPrefix},
		{"bad observed prefix", func(f *NextFacts) {
			f.Prefix = NextOther
		}, NextHold, nextPrefix},
		{"truncation before fence", func(f *NextFacts) {
			f.Suffix, f.Fence, f.Selection = NextExact, NextFenceAbsent, NextIntent
		}, NextTrimSuffix, nextSuffix},
		{"foreign suffix before fence", func(f *NextFacts) {
			f.Suffix, f.Fence = NextOther, NextFenceAbsent
		}, NextHold, nextSuffix},
		{"fence before selection", func(f *NextFacts) {
			f.Fence, f.Selection = NextFenceAbsent, NextIntent
		}, NextReplayFence, nextFence},
		{"foreign fence before selection", func(f *NextFacts) {
			f.Fence, f.Selection = NextFenceForeign, NextCommit
		}, NextHold, nextFence},
		{"selection before reserve", func(f *NextFacts) {
			f.Selection, f.Events, f.Reserve = NextIntent, 17, NextPending
		}, NextHold, nextSelection},
		{"intent before live private departure", func(f *NextFacts) {
			f.Selection, f.Events = NextIntent, 17
			f.Programs, f.PGLaunchedHere = NextPrivatePG, NextAbsent
		}, NextHold, nextSelection},
		{"commit event before live private origin", func(f *NextFacts) {
			*f = nextCommitInput()
			f.Programs, f.PGLaunchedHere = NextPrivatePG, NextOther
		}, NextAppendCommit, nextProgress},
		{"restricted departure before live private origin", func(f *NextFacts) {
			*f = nextCommitInput()
			f.Events, f.PGLaunchedHere = 18, NextOther
		}, NextEndRestricted, nextPrograms},
		{"live private server after landing", func(f *NextFacts) {
			*f = nextCommitInput()
			f.Events, f.Programs = 19, NextPrivatePG
		}, NextHold, nextSQL},
		{"abort decision before live private departure", func(f *NextFacts) {
			f.Selection, f.Events = NextDiscarded, 17
			f.Programs, f.PGLaunchedHere = NextPrivatePG, NextAbsent
		}, NextRecordAbort, nextAbort},
		{"unowned reserve", func(f *NextFacts) {
			f.Reserve = NextOther
		}, NextHold, nextReserve},
		{"reserve asked last", func(f *NextFacts) {
			f.Reserve = NextExact
		}, NextRecordAbort, nextAbort},
		{"closed journal ignores a reserve", func(f *NextFacts) {
			f.Operation, f.Fence, f.Reserve = NextClosedAbort, NextFenceAbsent, NextExact
			f.Abort, f.TerminalAbort, f.Disposal = NextExact, NextExact, NextDisposalComplete
		}, NextDone, nextSettled},
		{"closed journal ignores private origin", func(f *NextFacts) {
			f.Operation, f.Fence, f.Entry, f.Binding = NextClosedForward, NextFenceAbsent, NextResult, NextResult
			f.Programs, f.PGLaunchedHere = NextPrivatePG, NextOther
		}, NextDone, nextSettled},
		{"closed journal with orphan fence", func(f *NextFacts) {
			f.Operation = NextClosedAbort
		}, NextUnfinished, nextFence},
		{"closed journal with unread fence", func(f *NextFacts) {
			f.Operation, f.Fence, f.Entry = NextClosedForward, "", NextOriginal
		}, NextUnfinished, nextFence},
		{"closed journal beside a removal", func(f *NextFacts) {
			f.Mark, f.Operation, f.Fence, f.Entry = NextExact, NextClosedForward, NextFenceAbsent, NextOriginal
		}, NextNotOurs, nextMark},
		{"closed journal with unread mark", func(f *NextFacts) {
			f.Mark, f.Operation, f.Fence, f.Entry = 0, NextClosedForward, NextFenceAbsent, NextOriginal
		}, NextUnfinished, nextMark},
		{"closed journal with unclassifiable mark", func(f *NextFacts) {
			f.Mark, f.Operation, f.Fence, f.Entry = NextOther, NextClosedForward, NextFenceAbsent, NextOriginal
		}, NextHold, nextMark},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts := nextOldInput()
			tc.change(&facts)
			if got, why := NextUpdateStep(facts); got != tc.step || why != tc.reason {
				t.Fatalf("step = %v (%v), want %v (%v)", got, why, tc.step, tc.reason)
			}
		})
	}
}

func TestNextUpdateDirectionConflicts(t *testing.T) {
	cases := []struct {
		name   string
		base   NextFacts
		change func(*NextFacts)
		reason NextReason
	}{
		{"forward terminal beside source", nextOldInput(), func(f *NextFacts) {
			f.TerminalForward = NextExact
		}, nextDirection},
		{"abort terminal beside commitment", nextCommitInput(), func(f *NextFacts) {
			f.TerminalAbort = NextExact
		}, nextDirection},
		{"abort decision beside commitment", nextCommitInput(), func(f *NextFacts) {
			f.Abort = NextExact
		}, nextDirection},
		{"disposal beside commitment", nextCommitInput(), func(f *NextFacts) {
			f.Disposal = NextDisposalTicket
		}, nextDirection},
		{"abort terminal without decision", nextOldInput(), func(f *NextFacts) {
			f.TerminalAbort = NextExact
		}, nextDirection},
		{"abort disposal without decision", nextOldInput(), func(f *NextFacts) {
			f.Disposal = NextDisposalTicket
		}, nextDirection},
		{"forward terminal before landing event", nextCommitInput(), func(f *NextFacts) {
			f.TerminalForward = NextExact
		}, nextTerminal},
		{"commitment with nineteen events", nextCommitInput(), func(f *NextFacts) {
			f.Events = 20 // Event counts are encoded plus one.
		}, nextProgress},
		{"unlinked fence without terminal", nextOldInput(), func(f *NextFacts) {
			f.Fence = NextUnlinked
		}, nextTerminal},
		{"unknown carrier at terminal", nextOldInput(), func(f *NextFacts) {
			f.Abort, f.TerminalAbort, f.Disposal = NextExact, NextExact, NextDisposalComplete
			f.Asker = NextAsker("unknown carrier")
		}, nextAsker},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts := tc.base
			tc.change(&facts)
			if got, why := NextUpdateStep(facts); got != NextHold || why != tc.reason {
				t.Fatalf("step = %v (%v), want hold (%v)", got, why, tc.reason)
			}
		})
	}
}

func TestNextUpdateDataConflicts(t *testing.T) {
	abort := nextOldInput()
	abort.Abort, abort.Programs = NextExact, NextDeparted
	private := nextCommitInput()
	settling := private
	settling.Events, settling.Programs, settling.Candidate = 18, NextDeparted, NextClean
	settling.SQL, settling.Settings, settling.Ticket = NextExact, NextExact, NextExact
	landed := settling
	landed.Layout, landed.Candidate = NextSecondMove, NextNoCandidate
	cases := []struct {
		name   string
		base   NextFacts
		change func(*NextFacts)
		reason NextReason
	}{
		{"abort with changed manifest", abort, func(f *NextFacts) {
			f.Manifest = NextResult
		}, nextLayout},
		{"abort with successor reference", abort, func(f *NextFacts) {
			f.Reference = NextResult
		}, nextReference},
		{"never launched after restricted execution", abort, func(f *NextFacts) {
			f.Selection, f.Events, f.Programs = NextStaged, 13, NextNever
		}, nextPrograms},
		{"candidate present despite durable disposal", abort, func(f *NextFacts) {
			f.Disposal, f.Candidate = NextDisposalDurable, NextDirty
		}, nextCandidate},
		{"abort with foreign candidate", abort, func(f *NextFacts) {
			f.Candidate = NextCandidate("foreign")
		}, nextCandidate},
		{"abort with foreign disposal", abort, func(f *NextFacts) {
			f.Disposal = NextDisposal("foreign")
		}, nextDisposal},
		{"damaged disposal before reserve release", abort, func(f *NextFacts) {
			f.Disposal, f.Reserve = NextDisposalOther, NextPending
		}, nextDisposal},
		{"committed candidate lost before event 17", private, func(f *NextFacts) {
			f.Candidate = NextNoCandidate
		}, nextCandidate},
		{"committed layout changed before event 17", private, func(f *NextFacts) {
			f.Layout = NextFirstMove
		}, nextLayout},
		{"committed candidate partial", private, func(f *NextFacts) {
			f.Candidate = NextPartial
		}, nextCandidate},
		{"committed layout foreign", settling, func(f *NextFacts) {
			f.Layout = NextLayout("foreign")
		}, nextLayout},
		{"candidate still private after both moves", landed, func(f *NextFacts) {
			f.Candidate = NextClean
		}, nextCandidate},
		{"live private PostgreSQL after rename", settling, func(f *NextFacts) {
			f.Layout, f.Programs = NextFirstMove, NextPrivatePG
		}, nextPrograms},
		{"no permits after commitment", settling, func(f *NextFacts) {
			f.Programs = NextNever
		}, nextPrograms},
		{"foreign final SQL evidence", settling, func(f *NextFacts) {
			f.SQL = NextOther
		}, nextSQL},
		{"foreign settings", settling, func(f *NextFacts) {
			f.Settings = NextOther
		}, nextSettings},
		{"move ticket missing after rename", settling, func(f *NextFacts) {
			f.Layout, f.Ticket = NextFirstMove, NextAbsent
		}, nextTicket},
		{"unexplained manifest", settling, func(f *NextFacts) {
			f.Manifest = NextOtherVersion
		}, nextManifest},
		{"early result manifest", settling, func(f *NextFacts) {
			f.Manifest = NextResult
		}, nextLayout},
		{"early original reference loses durability", settling, func(f *NextFacts) {
			f.ReferenceDurable = NextPending
		}, nextReference},
		{"contradictory rename durability", settling, func(f *NextFacts) {
			f.Layout, f.LayoutDurable = NextFirstMove, NextOther
		}, nextLayout},
		{"reference advanced ahead of manifest", landed, func(f *NextFacts) {
			f.Reference = NextResult
		}, nextReference},
		{"unexplained retained reference", landed, func(f *NextFacts) {
			f.Manifest, f.Reference = NextResult, NextOtherVersion
		}, nextReference},
		{"landing event without manifest publication", landed, func(f *NextFacts) {
			f.Events = 19
		}, nextManifest},
		{"terminal abort with candidate still present", abort, func(f *NextFacts) {
			f.TerminalAbort, f.Candidate = NextExact, NextDirty
		}, nextDisposal},
		{"foreign binding despite correct entry", abort, func(f *NextFacts) {
			f.Binding = NextOtherVersion
		}, nextBinding},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts := tc.base
			tc.change(&facts)
			if got, why := NextUpdateStep(facts); got != NextHold || why != tc.reason {
				t.Fatalf("step = %v (%v), want hold (%v)", got, why, tc.reason)
			}
		})
	}
}
