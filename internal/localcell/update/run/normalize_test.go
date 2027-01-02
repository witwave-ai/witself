package run

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const normalizeTestConfirmation = "discard-pending-update"

type normalizeReply struct {
	opening port.Opening
	err     error
}

type normalizeScript struct {
	t        *testing.T
	ctx      context.Context
	replies  []normalizeReply
	subjects []port.Subject
}

func (s *normalizeScript) call(ctx context.Context, subject port.Subject) (port.Opening, error) {
	s.t.Helper()
	if ctx != s.ctx {
		s.t.Error("Normalize used a different context")
	}
	s.subjects = append(s.subjects, subject)
	if len(s.subjects) == 10 {
		return port.Opening{}, errors.New("tenth normalization call")
	}
	reply := s.replies[min(len(s.subjects), len(s.replies))-1]
	return reply.opening, reply.err
}

func (s *normalizeScript) wantSubjects(want ...port.Subject) {
	s.t.Helper()
	if !slices.Equal(s.subjects, want) {
		s.t.Fatalf("Normalize subjects = %+v, want %+v", s.subjects, want)
	}
}

func TestNormalize(t *testing.T) {
	subject := port.Subject{ID: "Op-42", Generation: 7}
	initial := port.Opening{
		Subject: subject, Mark: update.NextAbsent, Operation: update.NextOpen,
		Prefix: update.NextPending, Suffix: update.NextAbsent, Fence: update.NextFenceAbsent, Events: 1,
	}
	changed := port.Opening{Subject: subject, Changed: true}
	quiet := initial
	quiet.Prefix, quiet.Fence = update.NextExact, update.NextFenceExact
	idle := port.Opening{Mark: update.NextAbsent, Operation: update.NextNoOperation, Fence: update.NextFenceAbsent}
	wantFour := []port.Subject{{}, subject, subject, subject}

	t.Run("two_changes_then_quiet", func(t *testing.T) {
		script := normalizeScript{t: t, ctx: t.Context(), replies: []normalizeReply{{opening: initial},
			{opening: changed}, {opening: changed}, {opening: quiet}}}
		opening, consent, err := normalize(script.ctx, script.call, nil)
		script.wantSubjects(wantFour...)
		if err != nil || opening != quiet || consent != (update.DiscardConsent{}) {
			t.Fatalf("normalize = (%+v, %v, %v), want the quiet opening and no consent", opening, consent, err)
		}
	})
	t.Run("changed_reply_cannot_retarget", func(t *testing.T) {
		otherChange := changed
		otherChange.Subject.Generation++
		script := normalizeScript{t: t, ctx: t.Context(), replies: []normalizeReply{{opening: initial},
			{opening: otherChange}, {opening: quiet}}}
		opening, _, err := normalize(script.ctx, script.call, nil)
		script.wantSubjects(port.Subject{}, subject, subject)
		if err != nil || opening != quiet {
			t.Fatalf("normalize = (%+v, %v), want the quiet opening", opening, err)
		}
	})
	t.Run("closed_subject_has_no_generation", func(t *testing.T) {
		closedSubject := port.Subject{ID: subject.ID}
		closed := port.Opening{Subject: closedSubject, Mark: update.NextAbsent,
			Prefix: update.NextPending, Fence: update.NextFenceAbsent, Closed: true}
		settled := closed
		settled.Prefix = update.NextExact
		script := normalizeScript{t: t, ctx: t.Context(), replies: []normalizeReply{{opening: closed},
			{opening: port.Opening{Subject: closedSubject, Changed: true}}, {opening: settled}}}
		opening, _, err := normalize(script.ctx, script.call, nil)
		script.wantSubjects(port.Subject{}, closedSubject, closedSubject)
		if err != nil || opening != settled {
			t.Fatalf("normalize = (%+v, %v), want the settled closed opening", opening, err)
		}
	})
	t.Run("no_subject", func(t *testing.T) {
		script := normalizeScript{t: t, ctx: t.Context(), replies: []normalizeReply{{opening: idle}}}
		opening, consent, err := normalize(script.ctx, script.call, nil)
		script.wantSubjects(port.Subject{})
		if err != nil || opening != idle || consent != (update.DiscardConsent{}) {
			t.Fatalf("normalize = (%+v, %v, %v), want the initial idle opening and no consent", opening, consent, err)
		}
	})
	t.Run("third_change_exhausts_limit", func(t *testing.T) {
		script := normalizeScript{t: t, ctx: t.Context(), replies: []normalizeReply{{opening: initial}, {opening: changed}}}
		opening, consent, err := normalize(script.ctx, script.call, nil)
		script.wantSubjects(wantFour...)
		if err == nil || opening != changed || consent != (update.DiscardConsent{}) {
			t.Fatalf("normalize = (%+v, %v, %v), want the final change and a limit error", opening, consent, err)
		}
	})
	for index, name := range []string{"read_error", "prefix_error", "fence_error", "quiet_read_error"} {
		t.Run(name, func(t *testing.T) {
			failure := errors.New("normalization port failed")
			replies := []normalizeReply{{opening: initial}, {opening: changed}, {opening: changed}, {opening: quiet}}
			failedOpening := changed
			if index == 0 {
				failedOpening = port.Opening{}
			}
			replies[index] = normalizeReply{opening: failedOpening, err: failure}
			script := normalizeScript{t: t, ctx: t.Context(), replies: replies}
			opening, consent, err := normalize(script.ctx, script.call, nil)
			script.wantSubjects(wantFour[:index+1]...)
			if err != failure || opening != failedOpening || consent != (update.DiscardConsent{}) {
				t.Fatalf("normalize = (%+v, %v, %v), want the last reply, zero consent and the port error", opening, consent, err)
			}
		})
	}
}

func TestNormalizeDiscardRefusal(t *testing.T) {
	subject := port.Subject{ID: "Op-42", Generation: 7}
	open := port.Opening{
		Subject: subject, Mark: update.NextAbsent, Operation: update.NextOpen,
		Prefix: update.NextPending, Suffix: update.NextExact, Fence: update.NextFenceAbsent, Events: 1,
	}
	idle := port.Opening{Mark: update.NextAbsent, Operation: update.NextNoOperation, Fence: update.NextFenceAbsent}
	closed := port.Opening{Subject: port.Subject{ID: subject.ID}, Mark: update.NextAbsent,
		Prefix: update.NextPending, Fence: update.NextFenceAbsent, Closed: true}
	closedWithFence := closed
	closedWithFence.Fence = update.NextFenceForeign
	markWithIdle := idle
	markWithIdle.Mark = update.NextExact
	binding := strings.Repeat("a", 64)
	bound := update.DiscardJournal{Image: update.DiscardImageBound, Operation: update.DiscardOperation(subject),
		RowBinding: binding, ExpectedBinding: binding}
	otherBinding := bound
	otherBinding.ExpectedBinding = strings.Repeat("b", 64)
	otherGeneration := bound
	otherGeneration.Operation.Generation++
	readerError := errors.New("discard journal reader failed")
	for _, row := range []struct {
		name, operation, confirmation string
		opening                       port.Opening
		journal                       update.DiscardJournal
		readErr                       error
		readCalls                     int
		wantRefusal                   discardRefusal
	}{
		{name: "wrong_operation", operation: "Op-43", opening: open, journal: bound,
			wantRefusal: discardRefusal{reason: update.DiscardOperationRequired, admission: update.DiscardAdmissionNoConsent}},
		{name: "wrong_literal", confirmation: normalizeTestConfirmation + " ", opening: open, journal: bound,
			wantRefusal: discardRefusal{reason: update.DiscardConfirmRequired, admission: update.DiscardAdmissionNoConsent}},
		{name: "none", opening: open, journal: update.DiscardJournal{Image: update.DiscardImageNone}, readCalls: 1,
			wantRefusal: discardRefusal{reason: update.DiscardConsentGranted, admission: update.DiscardNothingToDiscard}},
		{name: "prepared", opening: open, journal: update.DiscardJournal{Image: update.DiscardImagePrepared}, readCalls: 1,
			wantRefusal: discardRefusal{reason: update.DiscardConsentGranted, admission: update.DiscardNothingToDiscard}},
		{name: "faulted", opening: open, journal: update.DiscardJournal{Image: update.DiscardImageFaulted}, readCalls: 1,
			wantRefusal: discardRefusal{reason: update.DiscardConsentGranted, admission: update.DiscardNothingToDiscard}},
		{name: "committed", opening: open, journal: update.DiscardJournal{Image: update.DiscardImageCommitted}, readCalls: 1,
			wantRefusal: discardRefusal{reason: update.DiscardConsentGranted, admission: update.DiscardAlreadyCommitted}},
		{name: "unknown", opening: open, journal: update.DiscardJournal{Image: update.DiscardImageUnknown}, readCalls: 1,
			wantRefusal: discardRefusal{reason: update.DiscardConsentGranted, admission: update.DiscardAdmissionUnknown}},
		{name: "different_binding", opening: open, journal: otherBinding, readCalls: 1,
			wantRefusal: discardRefusal{reason: update.DiscardConsentGranted, admission: update.DiscardAdmissionUnknown}},
		{name: "different_generation", opening: open, journal: otherGeneration, readCalls: 1,
			wantRefusal: discardRefusal{reason: update.DiscardConsentGranted, admission: update.DiscardAdmissionUnknown}},
		{name: "reader_error", opening: open, journal: bound, readErr: readerError, readCalls: 1,
			wantRefusal: discardRefusal{reason: update.DiscardConsentGranted, admission: update.DiscardAdmissionUnknown}},
		{name: "idle", opening: idle,
			wantRefusal: discardRefusal{reason: update.DiscardOperationRequired, admission: update.DiscardNothingToDiscard}},
		{name: "closed", opening: closed,
			wantRefusal: discardRefusal{reason: update.DiscardOperationRequired, admission: update.DiscardNothingToDiscard}},
		{name: "closed_with_fence", opening: closedWithFence,
			wantRefusal: discardRefusal{reason: update.DiscardOperationRequired, admission: update.DiscardAdmissionUnknown}},
		{name: "torn_opener", opening: port.Opening{Mark: update.NextAbsent, Operation: update.NextTornOpener, Fence: update.NextFenceAbsent},
			wantRefusal: discardRefusal{reason: update.DiscardOperationRequired, admission: update.DiscardAdmissionUnknown}},
		{name: "mark", opening: port.Opening{Mark: update.NextExact},
			wantRefusal: discardRefusal{reason: update.DiscardOperationRequired, admission: update.DiscardAdmissionUnknown}},
		// Even if idle fields are populated, a removal mark precludes a clean idle answer.
		{name: "mark_with_idle_fields", opening: markWithIdle,
			wantRefusal: discardRefusal{reason: update.DiscardOperationRequired, admission: update.DiscardAdmissionUnknown}},
		{name: "journal_unread", opening: port.Opening{Mark: update.NextAbsent},
			wantRefusal: discardRefusal{reason: update.DiscardOperationRequired, admission: update.DiscardAdmissionUnknown}},
		{name: "idle_wrong_literal", opening: idle, confirmation: normalizeTestConfirmation + " ",
			wantRefusal: discardRefusal{reason: update.DiscardConfirmRequired, admission: update.DiscardAdmissionNoConsent}},
	} {
		t.Run(row.name, func(t *testing.T) {
			script := normalizeScript{t: t, ctx: t.Context(), replies: []normalizeReply{{opening: row.opening}}}
			operation, confirmation := row.operation, row.confirmation
			if operation == "" {
				operation = subject.ID
			}
			if confirmation == "" {
				confirmation = normalizeTestConfirmation
			}
			readCalls := 0
			request := discardRequest{operation: operation, confirmation: confirmation, readJournal: func(ctx context.Context) (update.DiscardJournal, error) {
				readCalls++
				if ctx != script.ctx {
					t.Error("journal reader received a different context")
				}
				script.wantSubjects(port.Subject{})
				return row.journal, row.readErr
			}}
			opening, consent, err := normalize(script.ctx, script.call, &request)
			script.wantSubjects(port.Subject{})
			if readCalls != row.readCalls {
				t.Fatalf("journal reads = %d, want %d", readCalls, row.readCalls)
			}
			if opening != row.opening || consent != (update.DiscardConsent{}) {
				t.Fatalf("opening and consent = (%+v, %v), want the first reading and zero consent", opening, consent)
			}
			if got, ok := err.(discardRefusal); !ok || got != row.wantRefusal {
				t.Fatalf("refusal = %#v, want %#v", err, row.wantRefusal)
			}
			if err.Error() != "update discard refused" {
				t.Fatal("discard refusal text differed from the fixed message")
			}
		})
	}
}

func TestNormalizeDiscardBound(t *testing.T) {
	subject := port.Subject{ID: "Op-42", Generation: 7}
	initial := port.Opening{Subject: subject, Mark: update.NextAbsent, Operation: update.NextOpen,
		Prefix: update.NextPending, Suffix: update.NextAbsent, Fence: update.NextFenceAbsent, Events: 1}
	changed := port.Opening{Subject: subject, Changed: true}
	quiet := initial
	quiet.Prefix, quiet.Fence = update.NextExact, update.NextFenceExact
	script := normalizeScript{t: t, ctx: t.Context(), replies: []normalizeReply{{opening: initial},
		{opening: changed}, {opening: changed}, {opening: quiet}}}
	binding := strings.Repeat("a", 64)
	readCalls := 0
	request := discardRequest{operation: subject.ID, confirmation: normalizeTestConfirmation, readJournal: func(ctx context.Context) (update.DiscardJournal, error) {
		readCalls++
		if ctx != script.ctx {
			t.Error("journal reader received a different context")
		}
		script.wantSubjects(port.Subject{})
		return update.DiscardJournal{Image: update.DiscardImageBound, Operation: update.DiscardOperation(subject),
			RowBinding: binding, ExpectedBinding: binding}, nil
	}}
	opening, consent, err := normalize(script.ctx, script.call, &request)
	script.wantSubjects(port.Subject{}, subject, subject, subject)
	if readCalls != 1 {
		t.Fatalf("journal reads = %d, want 1", readCalls)
	}
	if err != nil || opening != quiet {
		t.Fatalf("normalize = (%+v, %v), want the quiet reading", opening, err)
	}
	if consent.OperationForDiscard() != update.DiscardOperation(subject) {
		t.Fatalf("normalized consent names %+v, want %+v", consent.OperationForDiscard(), subject)
	}
}
