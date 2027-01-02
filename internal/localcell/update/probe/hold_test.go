package probe

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

const holdSessionSQL = `SELECT current_user::text, session_user::text, pg_catalog.current_database()::text,
pg_catalog.current_setting('transaction_read_only'), pg_catalog.pg_backend_pid()::text,
(extract(epoch FROM pg_catalog.pg_postmaster_start_time()) * 1000000)::bigint::text,
pg_catalog.current_setting('cluster_name')`

type holdStep struct {
	sql, tag string
	status   byte
	row      []string
	repeat   bool
	drop     bool
}

func holdRow(pid, started string) []string {
	return []string{"proof_reader", "proof_reader", "copy", "on", pid, started, "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ"}
}

func holdTransaction(reads ...holdStep) []holdStep {
	steps := []holdStep{
		{sql: "BEGIN READ ONLY", tag: "BEGIN", status: 'T'},
		{sql: "SET LOCAL search_path = pg_catalog, pg_temp", tag: "SET", status: 'T'},
	}
	return append(append(steps, reads...), holdStep{sql: "ROLLBACK", tag: "ROLLBACK", status: 'I'})
}

func holdSessionStep(row []string) holdStep {
	return holdStep{sql: holdSessionSQL, tag: "SELECT 1", status: 'T', row: row}
}

func holdProof(row []string) []holdStep {
	return holdTransaction(
		holdSessionStep(row),
		holdStep{sql: `SELECT max(version_id)::text FROM (
SELECT DISTINCT ON (version_id) version_id, is_applied
FROM public.goose_db_version ORDER BY version_id, id DESC
) AS latest_version WHERE is_applied`, tag: "SELECT 1", status: 'T', row: []string{"37"}},
		holdStep{sql: `SELECT max(version_id)::text FROM (
SELECT DISTINCT ON (version_id) version_id, is_applied
FROM public.witself_sync_schema_version ORDER BY version_id, id DESC
) AS latest_version WHERE is_applied`, tag: "SELECT 1", status: 'T', row: []string{"11"}},
		holdStep{sql: `SELECT id::text, status::text, is_default::text
FROM public.accounts WHERE is_default ORDER BY id LIMIT 2`, tag: "SELECT 1", status: 'T', row: []string{"fixture-account", "active", "true"}},
	)
}

type holdConn struct {
	net.Conn
	closes   int
	closeErr error
}

func (conn *holdConn) Close() error {
	conn.closes++
	return errors.Join(conn.Conn.Close(), conn.closeErr)
}

type holdFixture struct {
	request Request
	conn    *holdConn
	calls   probeCalls
	queries atomic.Int32
	done    chan error
}

func newHoldFixture(t *testing.T, first []string, afterProof ...holdStep) *holdFixture {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close() })
	t.Cleanup(func() { _ = server.Close() })
	if err := server.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	f := &holdFixture{conn: &holdConn{Conn: client}, done: make(chan error, 1)}
	f.request = fixtureRequest(ServerRole, &f.calls)
	pid, _ := strconv.ParseInt(first[4], 10, 64)
	started, _ := strconv.ParseInt(first[5], 10, 64)
	f.request.Acquire = func(context.Context) (Session, error) {
		f.calls.acquisitions++
		if f.calls.acquisitions != 1 {
			return Session{}, errors.New("second acquisition")
		}
		return Session{Conn: f.conn, Retained: Retained{
			Candidate: f.request.Binding.Candidate.Identity, Peer: Peer{Network: "pipe", Address: "pipe"},
			BackendPID: pid, PostmasterStart: started,
		}}, nil
	}
	go func() {
		defer func() { _ = server.Close() }()
		f.done <- f.serve(server, append(holdProof(first), afterProof...))
	}()
	return f
}

func (f *holdFixture) serve(conn net.Conn, steps []holdStep) error {
	wire := pgproto3.NewBackend(conn, conn)
	for index, step := range steps {
		message, err := wire.Receive()
		if err != nil {
			return fmt.Errorf("statement %d: %w", index+1, err)
		}
		query, ok := message.(*pgproto3.Query)
		if !ok || query.String != step.sql {
			return fmt.Errorf("statement %d: got %T, wanted query %q", index+1, message, step.sql)
		}
		f.queries.Add(1)
		if step.drop {
			return nil
		}
		if step.row != nil {
			fields := make([]pgproto3.FieldDescription, len(step.row))
			values := make([][]byte, len(step.row))
			for i, value := range step.row {
				values[i] = []byte(value)
			}
			wire.Send(&pgproto3.RowDescription{Fields: fields})
			wire.Send(&pgproto3.DataRow{Values: values})
			if step.repeat {
				wire.Send(&pgproto3.DataRow{Values: values})
			}
		}
		wire.Send(&pgproto3.CommandComplete{CommandTag: []byte(step.tag)})
		wire.Send(&pgproto3.ReadyForQuery{TxStatus: step.status})
		if err := wire.Flush(); err != nil {
			return err
		}
	}
	message, err := wire.Receive()
	if err != nil {
		return err
	}
	if _, ok := message.(*pgproto3.Terminate); !ok {
		return fmt.Errorf("expected Terminate after transaction, got %T", message)
	}
	if _, err := wire.Receive(); !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("expected transport closure after Terminate, got %v", err)
	}
	return nil
}

func (f *holdFixture) checkCleanup(t *testing.T) {
	t.Helper()
	if f.calls.acquisitions != 1 || f.conn.closes != 1 {
		t.Errorf("owned session acquired %d times and closed %d times", f.calls.acquisitions, f.conn.closes)
	}
	if err := <-f.done; err != nil {
		t.Errorf("hold wire: %v", err)
	}
}

func TestRestrictedProbeHoldSamples(t *testing.T) {
	row := holdRow("42", "137")
	steps := holdTransaction(holdSessionStep(row))
	f := newHoldFixture(t, row, append(steps, steps...)...)
	var delivery context.Context
	f.request.Channel.TakeGrant = func(ctx context.Context) (Grant, error) {
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(f.request.Deadline) {
			t.Error("waiting for the grant did not use the request deadline")
		}
		return Grant{Binding: f.request.Binding, Expires: time.Now().Add(400 * time.Millisecond)}, nil
	}
	f.request.Channel.SendAnswer = func(ctx context.Context, _ Answer) error {
		delivery = ctx
		if f.conn.closes != 0 || f.queries.Load() != 7 {
			t.Error("answer was sent without retaining a transaction-free connection")
		}
		return nil
	}
	requests, samples := 0, 0
	f.request.Channel.NextRequest = func(ctx context.Context) (HoldRequest, error) {
		deadline, ok := ctx.Deadline()
		if !ok || !deadline.Equal(f.request.HoldDeadline) {
			t.Error("waiting did not use the separate hold deadline")
		}
		if f.queries.Load() != int32(7+4*samples) {
			t.Error("sample read began before its request")
		}
		requests++
		if requests == 1 {
			select {
			case <-delivery.Done():
			case <-ctx.Done():
				return HoldRequest{}, ctx.Err()
			}
		}
		if requests > 2 {
			return HoldRequest{Kind: RequestRelease}, nil
		}
		return HoldRequest{Kind: RequestSample, Round: AddressFingerprint(strconv.Itoa(requests))}, nil
	}
	f.request.Channel.SendSample = func(ctx context.Context, got Sample) error {
		samples++
		checkFiveSecondBudget(ctx, t)
		if got.Round != AddressFingerprint(strconv.Itoa(samples)) {
			t.Fatalf("sample %d did not echo its request round", samples)
		}
		want := Sample{Version: Version, Binding: f.request.Binding, Sequence: uint64(samples), Round: got.Round,
			BackendPID: 42, PostmasterStart: 137, Marker: Marker(row[6]), Database: row[2],
			Role: row[0], SessionRole: row[1], ReadOnly: true}
		if got != want {
			t.Errorf("sample %d did not match the fresh session evidence and binding", samples)
		}
		if f.conn.closes != 0 || f.queries.Load() != int32(7+4*samples) {
			t.Errorf("sample %d was sent without retaining a transaction-free connection", samples)
		}
		return nil
	}
	if status := runHoldEntry(f); status != 0 {
		t.Errorf("released entry status = %d, want 0", status)
	}
	if requests != 3 || samples != 2 {
		t.Errorf("received %d requests and sent %d samples, want 3 and 2", requests, samples)
	}
	f.checkCleanup(t)
}

func checkFiveSecondBudget(ctx context.Context, t *testing.T) {
	t.Helper()
	deadline, ok := ctx.Deadline()
	if remaining := time.Until(deadline); !ok || remaining > 5*time.Second || remaining < 4*time.Second {
		t.Errorf("wire operation budget remaining = %v, want five-second cap", remaining)
	}
}

func runHoldEntry(f *holdFixture) int {
	return RunEntry(ServerRole, func() int { return fixtureCore }, func() int { return fixtureSync },
		func() *Request { return &f.request }, func() int { return 27 })
}

func TestRestrictedProbeHoldDisagreement(t *testing.T) {
	for _, row := range []struct {
		name, change string
		column       int
	}{
		{"role", "other_role", 0}, {"session_role", "other_role", 1}, {"database", "other_copy", 2},
		{"read_only", "off", 3}, {"pid", "43", 4}, {"postmaster", "138", 5},
		{"marker", "update-ZYXWVUTSRQPONMLKJIHGFEDCBA", 6},
		{"pid_overflow", "2147483648", 4}, {"postmaster_overflow", "9223372036854775808", 5},
		{"multiple_rows", "", -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			first := holdRow("42", "137")
			switch row.name {
			case "pid_overflow":
				first[4] = "2147483647"
			case "postmaster_overflow":
				first[5] = "9223372036854775807"
			}
			changed := append([]string(nil), first...)
			if row.column >= 0 {
				changed[row.column] = row.change
			}
			read := holdSessionStep(changed)
			if row.name == "multiple_rows" {
				read.repeat, read.tag = true, "SELECT 2"
			}
			f := newHoldFixture(t, first, holdTransaction(read)...)
			f.request.Channel.NextRequest = func(context.Context) (HoldRequest, error) {
				return HoldRequest{Kind: RequestSample, Round: AddressFingerprint("sample")}, nil
			}
			f.request.Channel.SendSample = func(context.Context, Sample) error {
				t.Error("disagreeing session evidence was sent")
				return io.ErrClosedPipe
			}
			if got := f.run(t); got != SampleDisagreed {
				t.Errorf("disagreement outcome = %d, want SampleDisagreed", got)
			}
			f.checkCleanup(t)
		})
	}
}

func (f *holdFixture) run(t *testing.T) Outcome {
	t.Helper()
	ctx, cancel := context.WithDeadline(t.Context(), f.request.HoldDeadline)
	defer cancel()
	return Run(ctx, ServerRole, f.request)
}

func TestRestrictedProbeBackendPIDBounds(t *testing.T) {
	for _, row := range []struct {
		name string
		pid  int64
		want Outcome
	}{
		{"below_minimum", 0, SessionMismatch},
		{"minimum", 1, Released},
		{"maximum", 2147483647, Released},
		{"above_maximum", 2147483648, SessionMismatch},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newHoldFixture(t, holdRow(strconv.FormatInt(row.pid, 10), "137"))
			if got := f.run(t); got != row.want {
				t.Fatalf("backend PID outcome = %d, want %d", got, row.want)
			}
			if row.want == Released {
				f.checkCleanup(t)
				return
			}
			if f.queries.Load() != 0 || f.calls.sends != 0 || f.conn.closes != 1 {
				t.Fatal("invalid backend PID reached SQL or delivery, or leaked the connection")
			}
		})
	}
}

func TestRestrictedProbeHoldEnds(t *testing.T) {
	for _, row := range []struct {
		name string
		want Outcome
	}{
		{"closed_channel", ChannelLost},
		{"unknown_request", ChannelLost},
		{"cancelled_wait", ChannelLost},
		{"hold_expired", HoldExpired},
		{"sample_delivery_failed", ChannelLost},
		{"session_lost", SessionLost},
		{"sample_rollback_failed", CleanupFailed},
		{"cleanup_failed", CleanupFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			first := holdRow("42", "137")
			var steps []holdStep
			wantSamples := 0
			switch row.name {
			case "sample_delivery_failed", "session_lost":
				steps = holdTransaction(holdSessionStep(first))
				wantSamples = 1
			case "sample_rollback_failed":
				steps = holdTransaction(holdSessionStep(first))
				steps[len(steps)-1].drop = true
			}
			if row.name == "session_lost" {
				steps = append(steps, holdStep{sql: "BEGIN READ ONLY", drop: true})
			}
			f := newHoldFixture(t, first, steps...)
			parent, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.name == "hold_expired" {
				f.request.Deadline = time.Now().Add(400 * time.Millisecond)
				f.request.HoldDeadline = f.request.Deadline.Add(100 * time.Millisecond)
			}
			if row.name == "cleanup_failed" {
				f.conn.closeErr = io.ErrClosedPipe
			}
			requests, samples := 0, 0
			f.request.Channel.NextRequest = func(ctx context.Context) (HoldRequest, error) {
				requests++
				switch row.name {
				case "closed_channel":
					return HoldRequest{Kind: RequestRelease}, io.EOF
				case "unknown_request":
					return HoldRequest{Kind: 3}, nil
				case "cancelled_wait":
					cancel()
					return HoldRequest{Kind: RequestRelease}, nil
				case "hold_expired":
					<-ctx.Done()
					return HoldRequest{Kind: RequestRelease}, nil
				case "sample_delivery_failed", "session_lost", "sample_rollback_failed":
					if requests <= 2 {
						return HoldRequest{Kind: RequestSample, Round: AddressFingerprint("sample")}, nil
					}
				}
				return HoldRequest{Kind: RequestRelease}, nil
			}
			f.request.Channel.SendSample = func(context.Context, Sample) error {
				samples++
				if row.name == "sample_delivery_failed" {
					return io.ErrClosedPipe
				}
				return nil
			}
			ctx, stop := context.WithDeadline(parent, f.request.HoldDeadline.Add(time.Second))
			defer stop()
			if got := Run(ctx, ServerRole, f.request); got != row.want {
				t.Errorf("hold outcome = %d, want %d", got, row.want)
			}
			if f.calls.sends != 1 || samples != wantSamples || requests == 0 {
				t.Errorf("sent %d answers and %d samples across %d requests, want 1 answer and %d samples",
					f.calls.sends, samples, requests, wantSamples)
			}
			f.checkCleanup(t)
		})
	}
}

func TestRestrictedProbeHoldEntryFailsAfterAnswer(t *testing.T) {
	f := newHoldFixture(t, holdRow("42", "137"))
	f.request.Channel.NextRequest = func(context.Context) (HoldRequest, error) { return HoldRequest{}, io.EOF }
	if status := runHoldEntry(f); status != 1 || f.calls.sends != 1 {
		t.Errorf("closed-channel entry status = %d after %d answers, want 1 after one answer", status, f.calls.sends)
	}
	f.checkCleanup(t)
}

func TestRestrictedProbeHoldDeliveryDeadline(t *testing.T) {
	for _, name := range []string{"request", "grant"} {
		t.Run(name, func(t *testing.T) {
			f := newHoldFixture(t, holdRow("42", "137"))
			deliveryDeadline := time.Now().Add(500 * time.Millisecond)
			if name == "request" {
				f.request.Deadline = deliveryDeadline
			} else {
				f.request.Channel.TakeGrant = func(context.Context) (Grant, error) {
					return Grant{Binding: f.request.Binding, Expires: deliveryDeadline}, nil
				}
			}
			f.request.Channel.SendAnswer = func(ctx context.Context, _ Answer) error {
				if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(deliveryDeadline) {
					t.Fatal("answer did not use the shorter delivery deadline")
				}
				<-ctx.Done()
				return nil
			}
			f.request.Channel.NextRequest = func(context.Context) (HoldRequest, error) {
				t.Error("hold began after the answer delivery deadline")
				return HoldRequest{Kind: RequestRelease}, nil
			}
			if got := f.run(t); got != SendFailed {
				t.Errorf("late delivery outcome = %d, want SendFailed", got)
			}
			f.checkCleanup(t)
		})
	}
}
