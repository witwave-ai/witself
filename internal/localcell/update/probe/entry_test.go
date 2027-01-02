package probe

import (
	"testing"
	"time"
)

func TestRestrictedEntryOrdinaryIsLazy(t *testing.T) {
	readVersion := func() int {
		t.Error("ordinary entry read a private schema version")
		return fixtureCore
	}
	calls := 0
	if got := RunEntry(WorkerRole, readVersion, readVersion, nil, func() int {
		calls++
		return 27
	}); got != 27 || calls != 1 {
		t.Errorf("ordinary entry status = %d and calls = %d, want 27 and 1", got, calls)
	}
}

func TestRestrictedEntryIncomplete(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*Request) *Request
	}{
		{"no_request", func(*Request) *Request { return nil }},
		{"no_deadline", func(r *Request) *Request { r.Deadline = time.Time{}; return r }},
		{"no_hold_deadline", func(r *Request) *Request { r.HoldDeadline = time.Time{}; return r }},
		{"equal_hold_deadline", func(r *Request) *Request { r.HoldDeadline = r.Deadline; return r }},
		{"earlier_hold_deadline", func(r *Request) *Request { r.HoldDeadline = r.Deadline.Add(-time.Second); return r }},
		{"no_take", func(r *Request) *Request { r.Channel.TakeGrant = nil; return r }},
		{"no_current", func(r *Request) *Request { r.Channel.CheckCurrent = nil; return r }},
		{"no_send", func(r *Request) *Request { r.Channel.SendAnswer = nil; return r }},
		{"no_next_request", func(r *Request) *Request { r.Channel.NextRequest = nil; return r }},
		{"no_send_sample", func(r *Request) *Request { r.Channel.SendSample = nil; return r }},
		{"no_acquire", func(r *Request) *Request { r.Acquire = nil; return r }},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls probeCalls
			request := fixtureRequest(WorkerRole, &calls)
			readVersion := func() int {
				t.Error("incomplete entry read a private schema version")
				return fixtureCore
			}
			if got := RunEntry(WorkerRole, readVersion, readVersion, func() *Request {
				return row.change(&request)
			}, func() int {
				t.Error("incomplete entry reached ordinary startup")
				return 27
			}); got != 1 {
				t.Errorf("incomplete entry status = %d, want 1", got)
			}
			if calls != (probeCalls{}) {
				t.Errorf("incomplete entry used private operations: %+v", calls)
			}
		})
	}
}

func TestRestrictedEntryUsesProgramSchema(t *testing.T) {
	core := func() int { return fixtureCore }
	sync := func() int { return fixtureSync }
	for _, row := range []struct {
		name    string
		core    func() int
		sync    func() int
		effects probeCalls
	}{
		{"present", core, sync, probeCalls{takes: 1, acquisitions: 1}},
		{"invalid_core", func() int { return -1 }, sync, probeCalls{}},
		{"invalid_sync", core, func() int { return 0 }, probeCalls{}},
		{"missing_core_source", nil, sync, probeCalls{}},
		{"missing_sync_source", core, nil, probeCalls{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			var calls probeCalls
			request := fixtureRequest(WorkerRole, &calls)
			if row.name == "present" {
				request.Core, request.Sync = 0, 0
			}
			beforeCore, beforeSync := request.Core, request.Sync
			if got := RunEntry(WorkerRole, row.core, row.sync, func() *Request {
				return &request
			}, func() int {
				t.Error("private entry reached ordinary startup")
				return 27
			}); got != 1 {
				t.Errorf("entry status = %d, want 1 for an unproven session", got)
			}
			if calls != row.effects {
				t.Errorf("schema entry effects = %+v, want %+v", calls, row.effects)
			}
			if request.Core != beforeCore || request.Sync != beforeSync {
				t.Error("entry changed the caller's request")
			}
		})
	}
}
