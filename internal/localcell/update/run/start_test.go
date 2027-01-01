package run

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

func TestRecoveryWhileWorking(t *testing.T) {
	subject := port.Subject{ID: "update", Generation: 3}
	facts := update.NextFacts{Asker: update.NextHost, Selection: update.NextCommit}
	shortage := port.Shortage{Bytes: 20, Inodes: 1}
	judge := func(given port.Switch) (update.HandoffSelection, error) {
		return update.HandoffSelection{Revision: uint64(given.Subject.Generation)}, nil
	}
	t.Run("Normalize", func(t *testing.T) {
		want := port.Opening{Closed: true}
		checkRecoveryStop(t, want, func(work, operation context.Context, called func(context.Context) error) func() (port.Opening, error) {
			checked := recoveryWhileWorking(work, port.Recovery{Normalize: func(ctx context.Context, given port.Subject) (port.Opening, error) {
				if given != subject {
					t.Fatalf("Normalize subject = %#v", given)
				}
				return want, called(ctx)
			}})
			return func() (port.Opening, error) { return checked.Normalize(operation, subject) }
		})
	})
	t.Run("Forward", func(t *testing.T) {
		want := port.Forwarded{Changed: true}
		checkRecoveryStop(t, want, func(work, operation context.Context, called func(context.Context) error) func() (port.Forwarded, error) {
			checked := recoveryWhileWorking(work, port.Recovery{Forward: func(ctx context.Context, given port.Subject, seen update.NextFacts, short port.Shortage, supplied func(port.Switch) (update.HandoffSelection, error)) (port.Forwarded, error) {
				if given != subject || seen != facts || short != shortage {
					t.Fatalf("Forward arguments = %#v, %#v, %#v", given, seen, short)
				}
				checkStartJudge(t, supplied, subject)
				return want, called(ctx)
			}})
			return func() (port.Forwarded, error) { return checked.Forward(operation, subject, facts, shortage, judge) }
		})
	})
	t.Run("Settle", func(t *testing.T) {
		want := port.Settlement{Closed: true}
		checkRecoveryStop(t, want, func(work, operation context.Context, called func(context.Context) error) func() (port.Settlement, error) {
			checked := recoveryWhileWorking(work, port.Recovery{Settle: func(ctx context.Context, given port.Subject, seen update.NextFacts) (port.Settlement, error) {
				if given != subject || seen != facts {
					t.Fatalf("Settle arguments = %#v, %#v", given, seen)
				}
				return want, called(ctx)
			}})
			return func() (port.Settlement, error) { return checked.Settle(operation, subject, facts) }
		})
	})
	t.Run("ReadTargetVersions", func(t *testing.T) {
		want := port.Versions{PostgreSQL: "PostgreSQL 1", Server: "server 2", Worker: "worker 3"}
		checkRecoveryStop(t, want, func(work, operation context.Context, called func(context.Context) error) func() (port.Versions, error) {
			checked := recoveryWhileWorking(work, port.Recovery{ReadTargetVersions: func(ctx context.Context) (port.Versions, error) {
				return want, called(ctx)
			}})
			return func() (port.Versions, error) { return checked.ReadTargetVersions(operation) }
		})
	})

	type abortStep = func(context.Context, port.Subject, func(port.Switch) (update.HandoffSelection, error)) error
	for _, row := range []struct {
		name  string
		field func(*port.Recovery) *abortStep
	}{
		{"DecideAbort", func(p *port.Recovery) *abortStep { return &p.DecideAbort }},
		{"BackOut", func(p *port.Recovery) *abortStep { return &p.BackOut }},
		{"DisposeAbortReserve", func(p *port.Recovery) *abortStep { return &p.DisposeAbortReserve }},
	} {
		t.Run(row.name, func(t *testing.T) {
			checkRecoveryStop(t, struct{}{}, func(work, operation context.Context, called func(context.Context) error) func() (struct{}, error) {
				var original port.Recovery
				*row.field(&original) = func(ctx context.Context, given port.Subject, supplied func(port.Switch) (update.HandoffSelection, error)) error {
					if given != subject {
						t.Fatalf("abort subject = %#v", given)
					}
					checkStartJudge(t, supplied, subject)
					return called(ctx)
				}
				checked := recoveryWhileWorking(work, original)
				return func() (struct{}, error) { return struct{}{}, (*row.field(&checked))(operation, subject, judge) }
			})
		})
	}
}

func checkStartJudge(t *testing.T, judge func(port.Switch) (update.HandoffSelection, error), subject port.Subject) {
	t.Helper()
	if judge == nil {
		t.Fatal("step did not receive the judge")
	}
	got, err := judge(port.Switch{Subject: subject})
	if got != (update.HandoffSelection{Revision: uint64(subject.Generation)}) || err != nil {
		t.Fatalf("judge returned %#v, %v", got, err)
	}
}

func checkRecoveryStop[T comparable](t *testing.T, want T, wrap func(work, operation context.Context, called func(context.Context) error) func() (T, error)) {
	t.Helper()
	operation := t.Context()
	work, stop := context.WithCancel(operation)
	defer stop()
	marked := errors.New("step result")
	calls := 0
	call := wrap(work, operation, func(ctx context.Context) error {
		if ctx != operation {
			t.Fatal("step did not receive the operation context")
		}
		calls++
		return marked
	})
	if got, err := call(); got != want || err != marked || calls != 1 {
		t.Fatalf("live step returned %#v, %v after %d calls, want %#v and marked error", got, err, calls, want)
	}
	stop()
	var zero T
	if got, err := call(); got != zero || err != context.Canceled || calls != 1 {
		t.Fatalf("stopped step returned %#v, %v after %d calls, want zero and context.Canceled with no new call", got, err, calls)
	}
}

func TestRecoveryWhileWorkingMembers(t *testing.T) {
	asks := []string{"Normalize", "Forward", "Settle", "DecideAbort", "BackOut", "DisposeAbortReserve", "ReadTargetVersions"}
	handedThrough := []string{"ReadPrefix", "ReadPhysical", "UseTarget", "ReadSwitch"}
	var original port.Recovery
	fields := reflect.ValueOf(&original).Elem()
	nilCopy := reflect.ValueOf(recoveryWhileWorking(t.Context(), original))
	check := make(map[string]bool, fields.NumField())
	for _, name := range asks {
		check[name] = true
	}
	for _, name := range handedThrough {
		if _, exists := check[name]; exists {
			t.Fatalf("recovery member %s is listed twice", name)
		}
		check[name] = false
	}
	for i := range fields.NumField() {
		field := fields.Field(i)
		name := fields.Type().Field(i).Name
		guarded, found := check[name]
		if !found {
			t.Fatalf("recovery member %s has no classification", name)
		}
		delete(check, name)
		if !guarded {
			if !nilCopy.Field(i).IsNil() {
				t.Fatalf("nil recovery member %s was changed", name)
			}
		}
		field.Set(reflect.MakeFunc(field.Type(), func([]reflect.Value) []reflect.Value {
			t.Fatalf("recovery member %s was called", name)
			return nil
		}))
	}
	if len(check) != 0 {
		t.Fatalf("classifications for missing recovery members: %v", check)
	}
	work, stop := context.WithCancel(t.Context())
	stop()
	copied := reflect.ValueOf(recoveryWhileWorking(work, original))
	for _, name := range handedThrough {
		if copied.FieldByName(name).IsNil() {
			t.Fatalf("non-nil recovery member %s was cleared", name)
		}
	}
	for _, name := range asks {
		member := copied.FieldByName(name)
		arguments := make([]reflect.Value, member.Type().NumIn())
		for i := range arguments {
			arguments[i] = reflect.Zero(member.Type().In(i))
		}
		results := member.Call(arguments)
		if got := results[len(results)-1].Interface(); got != context.Canceled {
			t.Fatalf("stopped recovery member %s returned %v, want context.Canceled", name, got)
		}
	}
}

func TestCanContinueStart(t *testing.T) {
	noOperation := port.Opening{Mark: update.NextAbsent, Fence: update.NextFenceAbsent, Operation: update.NextNoOperation}
	closed := port.Opening{Closed: true, Prefix: update.NextExact, Operation: update.NextClosedForward}
	withFence := func(fence update.NextFence) port.Opening {
		opening := noOperation
		opening.Fence = fence
		return opening
	}
	withMark := func(mark update.NextProof) port.Opening {
		opening := noOperation
		opening.Mark = mark
		return opening
	}
	withOperation := func(operation update.NextOperation) port.Opening {
		opening := noOperation
		opening.Operation = operation
		return opening
	}
	pending := closed
	pending.Prefix = update.NextPending
	unclosed := closed
	unclosed.Closed = false

	for _, row := range []struct {
		name       string
		opening    port.Opening
		forwarded  port.Forwarded
		settlement port.Settlement
		selection  update.NextSelection
		want       bool
	}{
		{name: "settlement_closed", settlement: port.Settlement{Closed: true}, want: true},
		{name: "opening_closed_exact", opening: closed, want: true},
		{name: "no_operation", opening: noOperation, want: true},
		{name: "torn_opener", opening: withOperation(update.NextTornOpener), want: true},
		{name: "closed_lagging_names", opening: closed, selection: update.NextOtherSelection, settlement: port.Settlement{Step: update.NextWriteEntry}, want: true},
		{name: "closed_pending_prefix", opening: pending},
		{name: "unclosed_exact_prefix", opening: unclosed},
		{name: "fence_unread", opening: withFence("")},
		{name: "fence_exact", opening: withFence(update.NextFenceExact)},
		{name: "fence_foreign", opening: withFence(update.NextFenceForeign)},
		{name: "fence_unsynced", opening: withFence(update.NextFenceUnsynced)},
		{name: "fence_unlink_unsynced", opening: withFence(update.NextUnlinkUnsynced)},
		{name: "fence_unlinked", opening: withFence(update.NextUnlinked)},
		{name: "mark_unread", opening: withMark(0)},
		{name: "mark_exact", opening: withMark(update.NextExact)},
		{name: "mark_pending", opening: withMark(update.NextPending)},
		{name: "mark_other", opening: withMark(update.NextOther)},
		{name: "operation_open", opening: withOperation(update.NextOpen)},
		{name: "operation_foreign", opening: withOperation(update.NextForeign)},
		{name: "unread"},
		{name: "held", opening: withOperation(update.NextOpen), forwarded: port.Forwarded{Held: true}},
		{name: "step_due", opening: withOperation(update.NextOpen), forwarded: port.Forwarded{Step: update.NextWriteEntry}},
	} {
		t.Run(row.name, func(t *testing.T) {
			result := Reconciled{
				ForwardResult: ForwardResult{Opening: row.opening, Forwarded: row.forwarded, Settlement: row.settlement},
				Selection:     row.selection,
			}
			if got := canContinueStart(result); got != row.want {
				t.Fatalf("canContinueStart = %t, want %t", got, row.want)
			}
		})
	}
}
