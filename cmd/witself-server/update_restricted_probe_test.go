package main

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
)

type (
	updateProbeAnswer    = probe.Answer
	updateProbeBinding   = probe.Binding
	updateProbeCandidate = probe.Candidate
	updateProbeGrant     = probe.Grant
	updateProbeMarker    = probe.Marker
	updateProbeOutcome   = probe.Outcome
	updateProbePeer      = probe.Peer
	updateProbeProcess   = probe.Process
	updateProbeProof     = probe.Proof
	updateProbeRetained  = probe.Retained
	updateProbeSession   = probe.Session
)

const (
	updateProbeRefused         = probe.Refused
	updateProbeSessionMismatch = probe.SessionMismatch
	updateProbeEvidenceAbsent  = probe.EvidenceAbsent
	updateProbeVersionMismatch = probe.VersionMismatch
	updateProbeAccountMismatch = probe.AccountMismatch
	updateProbeProtocolFailed  = probe.ProtocolFailed
	updateProbeCleanupFailed   = probe.CleanupFailed
	updateProbeStale           = probe.Stale
	updateProbeSendFailed      = probe.SendFailed
	updateProbeReleased        = probe.Released
	updateProbeReadDenied      = probe.ReadDenied
)

func runFixtureProbe(
	ctx context.Context, role string, binding updateProbeBinding, process updateProbeProcess,
	channel *fixtureProbeChannel, acquire func(context.Context) (updateProbeSession, error),
) updateProbeOutcome {
	deadline, _ := ctx.Deadline()
	return probe.Run(ctx, role, probe.Request{
		Deadline: deadline, HoldDeadline: deadline.Add(time.Minute),
		Binding: binding, Process: process, Acquire: acquire, Channel: channel.operations(),
		Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion(),
	})
}

const (
	fixtureProbePID        = 412
	fixtureProbePostmaster = 1735100000000000
	fixtureProbeRole       = "fixture_probe_reader"
	fixtureProbeDB         = "fixture_candidate_db"
	fixtureProbeAccount    = "fixture-default-account"

	fixtureProbeMarker      = "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	fixtureOtherProbeMarker = "update-BCDEFGHIJKLMNOPQRSTUVWXYZ2"

	fixtureProbeSessionQuery = `SELECT current_user::text, session_user::text, pg_catalog.current_database()::text,
pg_catalog.current_setting('transaction_read_only'), pg_catalog.pg_backend_pid()::text,
(extract(epoch FROM pg_catalog.pg_postmaster_start_time()) * 1000000)::bigint::text,
pg_catalog.current_setting('cluster_name')`
	fixtureProbeCoreQuery = `SELECT max(version_id)::text FROM (
SELECT DISTINCT ON (version_id) version_id, is_applied
FROM public.goose_db_version ORDER BY version_id, id DESC
) AS latest_version WHERE is_applied`
	fixtureProbeSyncQuery = `SELECT max(version_id)::text FROM (
SELECT DISTINCT ON (version_id) version_id, is_applied
FROM public.witself_sync_schema_version ORDER BY version_id, id DESC
) AS latest_version WHERE is_applied`
	fixtureProbeAccountQuery = `SELECT id::text, status::text, is_default::text
FROM public.accounts WHERE is_default ORDER BY id LIMIT 2`
)

const (
	fixtureProbeBegin = iota
	fixtureProbeSet
	fixtureProbeSessionRead
	fixtureProbeCoreRead
	fixtureProbeSyncRead
	fixtureProbeAccountRead
	fixtureProbeRollback
)

func fixtureProbeBinding(role string) updateProbeBinding {
	return updateProbeBinding{
		Installation: "test-installation", Operation: "test-operation", Generation: 3,
		Attempt: "attempt_abcdefghijklmnop", Challenge: "test-challenge",
		Process: updateProbeProcess{Role: role, Image: "test-image", Instance: "test-process"},
		Candidate: updateProbeCandidate{
			Identity: "test-candidate", Database: fixtureProbeDB, Role: fixtureProbeRole, DefaultAccount: fixtureProbeAccount,
			Marker: fixtureProbeMarker,
		},
	}
}

type fixtureProbeChannel struct {
	grant        updateProbeGrant
	attempt      string
	consumed     bool
	lost         bool
	refuseSend   bool
	onCurrent    func()
	afterCurrent func()
	nextRequest  func(context.Context) (probe.HoldRequest, error)
	sendSample   func(context.Context, probe.Sample) error
	takes        int
	checks       int
	attempts     int
	delivered    []updateProbeAnswer
}

func newFixtureProbeChannel(binding updateProbeBinding) *fixtureProbeChannel {
	return &fixtureProbeChannel{
		grant: updateProbeGrant{Binding: binding, Expires: time.Now().Add(time.Minute)}, attempt: binding.Attempt,
	}
}

func (ch *fixtureProbeChannel) operations() probe.Channel {
	next := ch.nextRequest
	if next == nil {
		next = func(context.Context) (probe.HoldRequest, error) {
			return probe.HoldRequest{Kind: probe.RequestRelease}, nil
		}
	}
	send := ch.sendSample
	if send == nil {
		send = func(context.Context, probe.Sample) error { return errors.New("unexpected fixture sample") }
	}
	return probe.Channel{
		TakeGrant: ch.take, CheckCurrent: ch.current, SendAnswer: ch.send,
		NextRequest: next, SendSample: send,
	}
}

func (ch *fixtureProbeChannel) take(ctx context.Context) (updateProbeGrant, error) {
	ch.takes++
	if ch.consumed {
		return updateProbeGrant{}, errors.New("fixture grant already consumed")
	}
	ch.consumed = true
	if ctx.Err() != nil {
		return updateProbeGrant{}, errors.New("fixture receive canceled")
	}
	return ch.grant, nil
}

func (ch *fixtureProbeChannel) current(ctx context.Context, binding updateProbeBinding) bool {
	ch.checks++
	if ch.onCurrent != nil {
		ch.onCurrent()
	}
	current := ctx.Err() == nil && !ch.lost && ch.grant.Binding == binding && ch.attempt == binding.Attempt
	if ch.afterCurrent != nil {
		ch.afterCurrent()
	}
	return current
}

func (ch *fixtureProbeChannel) send(ctx context.Context, answer updateProbeAnswer) error {
	ch.attempts++
	if ch.refuseSend || ctx.Err() != nil || ch.lost || ch.grant.Binding != answer.Binding ||
		ch.attempt != answer.Binding.Attempt || !time.Now().Before(ch.grant.Expires) {
		return errors.New("fixture delivery refused")
	}
	ch.delivered = append(ch.delivered, answer)
	return nil
}

func assertFixtureProbeChannel(t *testing.T, ch *fixtureProbeChannel, takes, checks, attempts, delivered int) {
	t.Helper()
	if ch.consumed != (takes != 0) || ch.takes != takes || ch.checks != checks || ch.attempts != attempts || len(ch.delivered) != delivered {
		t.Fatalf("channel lifecycle: takes=%d checks=%d send attempts=%d deliveries=%d consumed=%t",
			ch.takes, ch.checks, ch.attempts, len(ch.delivered), ch.consumed)
	}
}

type fixtureProbeStep struct {
	sql          string
	tag          string
	status       byte
	columns      int
	rows         [][][]byte
	errorCode    string
	notice       bool
	noCompletion bool
	cancel       func()
}

func fixtureProbeRows(values ...string) [][][]byte {
	row := make([][]byte, len(values))
	for index, value := range values {
		row[index] = []byte(value)
	}
	return [][][]byte{row}
}

func fixtureProbePlan() []fixtureProbeStep {
	return []fixtureProbeStep{
		fixtureProbeBegin: {sql: "BEGIN READ ONLY", tag: "BEGIN", status: 'T'},
		fixtureProbeSet:   {sql: "SET LOCAL search_path = pg_catalog, pg_temp", tag: "SET", status: 'T'},
		fixtureProbeSessionRead: {sql: fixtureProbeSessionQuery, tag: "SELECT", status: 'T', columns: 7, rows: fixtureProbeRows(
			fixtureProbeRole, fixtureProbeRole, fixtureProbeDB, "on",
			strconv.Itoa(fixtureProbePID), strconv.FormatInt(fixtureProbePostmaster, 10), fixtureProbeMarker,
		)},
		fixtureProbeCoreRead:    {sql: fixtureProbeCoreQuery, tag: "SELECT", status: 'T', columns: 1, rows: fixtureProbeRows(strconv.Itoa(store.SchemaVersion()))},
		fixtureProbeSyncRead:    {sql: fixtureProbeSyncQuery, tag: "SELECT", status: 'T', columns: 1, rows: fixtureProbeRows(strconv.Itoa(store.SyncSchemaVersion()))},
		fixtureProbeAccountRead: {sql: fixtureProbeAccountQuery, tag: "SELECT", status: 'T', columns: 3, rows: fixtureProbeRows(fixtureProbeAccount, "active", "true")},
		fixtureProbeRollback:    {sql: "ROLLBACK", tag: "ROLLBACK", status: 'I'},
	}
}

type fixtureProbeTranscript struct {
	accepts    int
	queries    []string
	terminates int
	closed     bool
	failure    string
}

type fixtureProbeConn struct {
	net.Conn
	closes    int
	failClose bool
}

func (conn *fixtureProbeConn) Close() error {
	conn.closes++
	err := conn.Conn.Close()
	if conn.failClose {
		return errors.New("fixture transport close failed")
	}
	return err
}

type fixtureProbeDBWire struct {
	conn     *fixtureProbeConn
	retained updateProbeRetained
	steps    []fixtureProbeStep
	done     <-chan fixtureProbeTranscript
	acquires int
}

func (fixture *fixtureProbeDBWire) acquire(context.Context) (updateProbeSession, error) {
	fixture.acquires++
	if fixture.acquires != 1 {
		return updateProbeSession{}, errors.New("fixture connection already transferred")
	}
	return updateProbeSession{Conn: fixture.conn, Retained: fixture.retained}, nil
}

func newFixtureProbeDB(ctx context.Context, t *testing.T, steps []fixtureProbeStep) *fixtureProbeDBWire {
	t.Helper()
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal("could not start the IPv4 fixture")
	}
	t.Cleanup(func() { _ = listener.Close() })
	deadline, _ := ctx.Deadline()
	if listener.SetDeadline(deadline) != nil {
		t.Fatal("could not bound fixture acceptance")
	}
	done := make(chan fixtureProbeTranscript, 1)
	stopped := make(chan struct{})
	t.Cleanup(func() {
		_ = listener.Close()
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		select {
		case <-stopped:
		case <-cleanup.Done():
			t.Error("fixture server did not stop")
		}
	})
	go func() {
		defer close(stopped)
		transcript := fixtureProbeTranscript{}
		defer func() { done <- transcript }()
		server, err := listener.AcceptTCP()
		if err != nil {
			transcript.failure = "accept"
			return
		}
		transcript.accepts++
		_ = listener.Close()
		defer func() { _ = server.Close() }()
		if server.SetDeadline(deadline) != nil {
			transcript.failure = "deadline"
			return
		}
		serveFixtureProbe(server, steps, &transcript)
	}()

	dialer := net.Dialer{}
	client, err := dialer.DialContext(ctx, "tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal("could not connect to the fixture")
	}
	fixture := &fixtureProbeDBWire{conn: &fixtureProbeConn{Conn: client}, steps: steps, done: done}
	t.Cleanup(func() {
		if fixture.conn.closes == 0 {
			_ = client.Close()
		}
	})
	if client.SetDeadline(deadline) != nil {
		t.Fatal("could not bound fixture startup")
	}

	frontend := pgproto3.NewFrontend(client, client)
	frontend.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersionNumber,
		Parameters: map[string]string{"user": fixtureProbeRole, "database": fixtureProbeDB}})
	if frontend.Flush() != nil {
		t.Fatal("fixture startup send failed")
	}
	first, firstErr := frontend.Receive()
	second, secondErr := frontend.Receive()
	pid, keyOK := second.(*pgproto3.BackendKeyData)
	_, authOK := first.(*pgproto3.AuthenticationOk)
	third, thirdErr := frontend.Receive()
	ready, readyOK := third.(*pgproto3.ReadyForQuery)
	if firstErr != nil || secondErr != nil || thirdErr != nil || !authOK || !keyOK || !readyOK || ready.TxStatus != 'I' {
		t.Fatal("fixture startup did not establish one idle session")
	}
	remote := client.RemoteAddr()
	fixture.retained = updateProbeRetained{
		Candidate: "test-candidate", Peer: updateProbePeer{Network: remote.Network(), Address: remote.String()},
		BackendPID: int64(pid.ProcessID), PostmasterStart: fixtureProbePostmaster,
	}
	return fixture
}

type fixtureProbeReader struct {
	io.Reader
	bytes int
}

func (reader *fixtureProbeReader) Read(buffer []byte) (int, error) {
	count, err := reader.Reader.Read(buffer)
	reader.bytes += count
	return count, err
}

func serveFixtureProbe(conn net.Conn, steps []fixtureProbeStep, transcript *fixtureProbeTranscript) {
	reader := &fixtureProbeReader{Reader: conn}
	wire := pgproto3.NewBackend(reader, conn)
	wire.SetMaxBodyLen(4096)
	start, err := wire.ReceiveStartupMessage()
	startup, ok := start.(*pgproto3.StartupMessage)
	if err != nil || !ok || startup.Parameters["user"] != fixtureProbeRole || startup.Parameters["database"] != fixtureProbeDB {
		transcript.failure = "startup"
		return
	}
	wire.Send(&pgproto3.AuthenticationOk{})
	wire.Send(&pgproto3.BackendKeyData{ProcessID: fixtureProbePID, SecretKey: make([]byte, 4)})
	wire.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if wire.Flush() != nil {
		transcript.failure = "startup reply"
		return
	}

	completeBytes := reader.bytes
	for {
		message, err := wire.Receive()
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			if reader.bytes != completeBytes {
				transcript.failure = "truncated frontend message"
				return
			}
			transcript.closed = true
			return
		}
		if err != nil {
			transcript.failure = "receive"
			return
		}
		switch msg := message.(type) {
		case *pgproto3.Query:
			completeBytes += 6 + len(msg.String)
			index := len(transcript.queries)
			transcript.queries = append(transcript.queries, msg.String)
			if transcript.terminates != 0 || index >= len(steps) || steps[index].sql != msg.String {
				transcript.failure = "statement allowlist or order"
				return
			}
			step := steps[index]
			if step.cancel != nil {
				// The transaction is active and the next query has arrived.
				// Withhold its response and let the canceled client close.
				step.cancel()
				continue
			}
			writeFixtureProbeStep(wire, step)
			if wire.Flush() != nil {
				transcript.failure = "response"
				return
			}
		case *pgproto3.Terminate:
			completeBytes += 5
			transcript.terminates++
		default:
			transcript.failure = "unexpected frontend message"
			return
		}
	}
}

func writeFixtureProbeStep(wire *pgproto3.Backend, step fixtureProbeStep) {
	if step.errorCode != "" {
		wire.Send(&pgproto3.ErrorResponse{Severity: "ERROR", Code: step.errorCode, Message: "fixture read refused"})
	} else {
		tag := step.tag
		if step.columns != 0 {
			wire.Send(&pgproto3.RowDescription{Fields: make([]pgproto3.FieldDescription, step.columns)})
			for _, row := range step.rows {
				wire.Send(&pgproto3.DataRow{Values: row})
			}
			tag += " " + strconv.Itoa(len(step.rows))
		}
		if !step.noCompletion {
			wire.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)})
		}
	}
	if step.notice {
		wire.Send(&pgproto3.NoticeResponse{Severity: "NOTICE", Message: "fixture notice"})
	}
	wire.Send(&pgproto3.ReadyForQuery{TxStatus: step.status})
}

func (fixture *fixtureProbeDBWire) assertTranscript(t *testing.T, terminates int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	select {
	case transcript := <-fixture.done:
		if transcript.failure != "" {
			t.Fatalf("fixture transcript failed: %s", transcript.failure)
		}
		want := make([]string, 0, len(fixture.steps))
		for _, step := range fixture.steps {
			want = append(want, step.sql)
		}
		if !slices.Equal(transcript.queries, want) {
			t.Fatalf("statement allowlist or order: got %d statements, want %d", len(transcript.queries), len(want))
		}
		if fixture.acquires != 1 || transcript.accepts != 1 || fixture.conn.closes != 1 ||
			!transcript.closed || transcript.terminates != terminates {
			t.Fatalf("connection lifecycle: acquired=%d accepted=%d closes=%d peer closed=%t terminates=%d",
				fixture.acquires, transcript.accepts, fixture.conn.closes, transcript.closed, transcript.terminates)
		}
	case <-ctx.Done():
		t.Fatal("fixture did not finish")
	}
}

func fixtureProbeContext(t *testing.T) (context.Context, context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx, cancel
}

func assertFixtureProbeOutcome(t *testing.T, got, want updateProbeOutcome) {
	t.Helper()
	if got != want {
		t.Fatalf("probe outcome: got %d, want %d", got, want)
	}
}

func assertFixtureProbeAnswer(t *testing.T, ch *fixtureProbeChannel, binding updateProbeBinding, db *fixtureProbeDBWire) {
	t.Helper()
	if len(ch.delivered) != 1 {
		t.Fatalf("want one delivered answer, got %d", len(ch.delivered))
	}
	answer := ch.delivered[0]
	if answer.Version != 1 || answer.Binding != binding || answer.Process != binding.Process {
		t.Fatal("answer differs from the live bound challenge or observed process")
	}
	want := updateProbeProof{
		Candidate: "test-candidate", Peer: db.retained.Peer, Database: fixtureProbeDB, Marker: fixtureProbeMarker,
		Role: fixtureProbeRole, SessionRole: fixtureProbeRole, ReadOnly: true,
		BackendPID: fixtureProbePID, PostmasterStart: fixtureProbePostmaster,
		Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion(), DefaultAccount: fixtureProbeAccount,
	}
	if answer.Proof != want {
		t.Fatal("answer differs from the observed database proof")
	}
}

func TestUpdateRestrictedProbeRequestedSchemas(t *testing.T) {
	ctx, _ := fixtureProbeContext(t)
	binding := fixtureProbeBinding(updateProbeServerRole)
	ch := newFixtureProbeChannel(binding)
	highest := max(store.SchemaVersion(), store.SyncSchemaVersion())
	core, sync := highest+1, highest+2
	plan := fixtureProbePlan()
	plan[fixtureProbeCoreRead].rows = fixtureProbeRows(strconv.Itoa(core))
	plan[fixtureProbeSyncRead].rows = fixtureProbeRows(strconv.Itoa(sync))
	db := newFixtureProbeDB(ctx, t, plan)
	deadline, _ := ctx.Deadline()
	got := probe.Run(ctx, updateProbeServerRole, probe.Request{
		Deadline: deadline, HoldDeadline: deadline.Add(time.Minute),
		Binding: binding, Process: binding.Process, Acquire: db.acquire, Channel: ch.operations(),
		Core: core, Sync: sync,
	})
	if got != probe.Released {
		t.Fatalf("probe outcome with requested schema coordinates: got %d, want release", got)
	}
	assertFixtureProbeChannel(t, ch, 1, 1, 1, 1)
	proof := ch.delivered[0].Proof
	if proof.Core != core || proof.Sync != sync {
		t.Fatalf("proof schema coordinates: got core=%d sync=%d, want core=%d sync=%d", proof.Core, proof.Sync, core, sync)
	}
	db.assertTranscript(t, 1)
}

func TestUpdateRestrictedWorkerProbeProtocol(t *testing.T) {
	for _, group := range []struct {
		name string
		run  func(*testing.T, string)
	}{
		{"binding", testUpdateRestrictedProbeBinding},
		{"database", testUpdateRestrictedProbeDatabase},
		{"lifetime", testUpdateRestrictedProbeLifetime},
		{"no_ordinary_effects", testUpdateRestrictedProbeNoOrdinaryEffects},
	} {
		t.Run(group.name, func(t *testing.T) { group.run(t, probe.WorkerRole) })
	}
}

func TestUpdateRestrictedProbeBinding(t *testing.T) {
	testUpdateRestrictedProbeBinding(t, updateProbeServerRole)
}

func testUpdateRestrictedProbeBinding(t *testing.T, role string) {
	otherRole := probe.WorkerRole
	if role == probe.WorkerRole {
		otherRole = probe.ServerRole
	}
	t.Run("agreement", func(t *testing.T) {
		ctx, _ := fixtureProbeContext(t)
		binding := fixtureProbeBinding(role)
		ch := newFixtureProbeChannel(binding)
		db := newFixtureProbeDB(ctx, t, fixtureProbePlan())
		ch.onCurrent = func() {
			if db.conn.closes != 0 {
				t.Error("delivery authority checked after the held connection closed")
			}
		}
		assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, binding.Process, ch, db.acquire), updateProbeReleased)
		db.assertTranscript(t, 1)
		assertFixtureProbeChannel(t, ch, 1, 1, 1, 1)
		assertFixtureProbeAnswer(t, ch, binding, db)
	})

	for _, row := range []struct {
		name   string
		change func(*updateProbeBinding, *updateProbeProcess, *fixtureProbeChannel)
	}{
		{"challenge", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Challenge = "another-challenge"
		}},
		{"role", func(_ *updateProbeBinding, observation *updateProbeProcess, _ *fixtureProbeChannel) {
			observation.Role = otherRole
		}},
		{"grant_role", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Process.Role = otherRole
		}},
		{"installation", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Installation = "another-installation"
		}},
		{"operation", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Operation = "another-operation"
		}},
		{"generation", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Generation++
		}},
		{"attempt", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Attempt = "attempt_qrstuvwxyz234567"
		}},
		{"image", func(_ *updateProbeBinding, observation *updateProbeProcess, _ *fixtureProbeChannel) {
			observation.Image = "another-image"
		}},
		{"process", func(_ *updateProbeBinding, observation *updateProbeProcess, _ *fixtureProbeChannel) {
			observation.Instance = "another-process"
		}},
		{"candidate", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Candidate.Identity = "another-candidate"
		}},
		{"grant_marker", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Candidate.Marker = fixtureOtherProbeMarker
		}},
		{"invalid_marker_alphabet", func(expected *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			expected.Candidate.Marker = "update-ABCDEFGHIJKLMNOPQRSTUVWXYz"
			ch.grant.Binding.Candidate.Marker = expected.Candidate.Marker
		}},
		{"invalid_marker_length", func(expected *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			expected.Candidate.Marker = "update-ABCDEFGHIJKLMNOPQRSTUVWXY"
			ch.grant.Binding.Candidate.Marker = expected.Candidate.Marker
		}},
		{"invalid_marker_prefix", func(expected *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			expected.Candidate.Marker = "drill-ABCDEFGHIJKLMNOPQRSTUVWXYZ"
			ch.grant.Binding.Candidate.Marker = expected.Candidate.Marker
		}},
		{"missing_marker", func(expected *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			expected.Candidate.Marker = ""
			ch.grant.Binding.Candidate.Marker = ""
		}},
		{"consumed", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.consumed = true
		}},
		{"missing_binding", func(expected *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			expected.Installation = ""
			ch.grant.Binding.Installation = ""
		}},
		{"expired", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Expires = time.Unix(1, 0)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, _ := fixtureProbeContext(t)
			binding := fixtureProbeBinding(role)
			process := binding.Process
			ch := newFixtureProbeChannel(binding)
			row.change(&binding, &process, ch)
			acquire := func(context.Context) (updateProbeSession, error) {
				t.Error("initial binding refusal attempted database acquisition")
				return updateProbeSession{}, errors.New("unexpected fixture acquisition")
			}
			assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, process, ch, acquire), updateProbeRefused)
			wantTakes := 1
			if row.name == "role" {
				wantTakes = 0
			}
			assertFixtureProbeChannel(t, ch, wantTakes, 0, 0, 0)
		})
	}
}

func TestUpdateRestrictedProbeDatabase(t *testing.T) {
	testUpdateRestrictedProbeDatabase(t, updateProbeServerRole)
}

func testUpdateRestrictedProbeDatabase(t *testing.T, role string) {
	for _, row := range []struct {
		name   string
		last   int
		change func([]fixtureProbeStep, *updateProbeRetained)
		want   updateProbeOutcome
	}{
		{"exact_transcript", fixtureProbeAccountRead, nil, updateProbeReleased},
		{"session", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][4] = []byte("413")
		}, updateProbeSessionMismatch},
		{"peer", -1, func(_ []fixtureProbeStep, r *updateProbeRetained) {
			r.Peer.Address = "other-fixture-peer"
		}, updateProbeSessionMismatch},
		{"database", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][2] = []byte("another_database")
		}, updateProbeSessionMismatch},
		{"candidate", -1, func(_ []fixtureProbeStep, r *updateProbeRetained) {
			r.Candidate = "another-candidate"
		}, updateProbeSessionMismatch},
		{"same_database_other_postmaster", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][5] = []byte(strconv.FormatInt(fixtureProbePostmaster+1, 10))
		}, updateProbeSessionMismatch},
		{"wrong_observed_marker", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][6] = []byte(fixtureOtherProbeMarker)
		}, updateProbeSessionMismatch},
		{"null_observed_marker", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][6] = nil
		}, updateProbeEvidenceAbsent},
		{"empty_observed_marker", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][6] = []byte{}
		}, updateProbeEvidenceAbsent},
		{"role", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][0] = []byte("another_role")
		}, updateProbeSessionMismatch},
		{"session_role", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][1] = []byte("another_login")
		}, updateProbeSessionMismatch},
		{"read_only_off", fixtureProbeSessionRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSessionRead].rows[0][3] = []byte("off")
		}, updateProbeSessionMismatch},
		{"core", fixtureProbeCoreRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeCoreRead].rows[0][0] = []byte(strconv.Itoa(store.SchemaVersion() + 1))
		}, updateProbeVersionMismatch},
		{"sync", fixtureProbeSyncRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSyncRead].rows[0][0] = []byte(strconv.Itoa(store.SyncSchemaVersion() + 1))
		}, updateProbeVersionMismatch},
		{"missing_core", fixtureProbeCoreRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeCoreRead].rows[0][0] = nil
		}, updateProbeEvidenceAbsent},
		{"missing_sync", fixtureProbeSyncRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeSyncRead].errorCode, p[fixtureProbeSyncRead].status = "42P01", 'E'
		}, updateProbeEvidenceAbsent},
		{"invalid_coordinate", fixtureProbeCoreRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeCoreRead].rows[0][0] = []byte("invalid")
		}, updateProbeProtocolFailed},
		{"missing_completion", fixtureProbeCoreRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeCoreRead].noCompletion = true
		}, updateProbeProtocolFailed},
		{"missing_account", fixtureProbeAccountRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeAccountRead].rows = nil
		}, updateProbeEvidenceAbsent},
		{"inactive_account", fixtureProbeAccountRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeAccountRead].rows[0][1] = []byte("inactive")
		}, updateProbeAccountMismatch},
		{"duplicate_account", fixtureProbeAccountRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeAccountRead].rows = append(p[fixtureProbeAccountRead].rows, fixtureProbeRows("another-account", "active", "true")[0])
		}, updateProbeAccountMismatch},
		{"wrong_account", fixtureProbeAccountRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeAccountRead].rows[0][0] = []byte("another-account")
		}, updateProbeAccountMismatch},
		{"not_default", fixtureProbeAccountRead, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[fixtureProbeAccountRead].rows[0][2] = []byte("false")
		}, updateProbeAccountMismatch},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, _ := fixtureProbeContext(t)
			plan := fixtureProbePlan()
			retained := updateProbeRetained{Candidate: "test-candidate"}
			if row.change != nil {
				row.change(plan, &retained)
			}
			var steps []fixtureProbeStep
			if row.last >= 0 {
				steps = append(plan[:row.last+1:row.last+1], plan[fixtureProbeRollback])
			}
			binding := fixtureProbeBinding(role)
			ch := newFixtureProbeChannel(binding)
			db := newFixtureProbeDB(ctx, t, steps)
			db.retained.Candidate = retained.Candidate
			if retained.Peer.Address != "" {
				db.retained.Peer.Address = retained.Peer.Address
			}
			assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, binding.Process, ch, db.acquire), row.want)
			if row.last < 0 {
				db.assertTranscript(t, 0)
			} else {
				db.assertTranscript(t, 1)
			}
			if row.want == updateProbeReleased {
				assertFixtureProbeChannel(t, ch, 1, 1, 1, 1)
				assertFixtureProbeAnswer(t, ch, binding, db)
			} else {
				assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
			}
		})
	}

	for _, row := range []struct {
		name string
		read int
	}{
		{"session_read_denied", fixtureProbeSessionRead},
		{"core_read_denied", fixtureProbeCoreRead},
		{"sync_read_denied", fixtureProbeSyncRead},
		{"account_read_denied", fixtureProbeAccountRead},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, _ := fixtureProbeContext(t)
			binding := fixtureProbeBinding(role)
			ch := newFixtureProbeChannel(binding)
			plan := fixtureProbePlan()
			plan[row.read].errorCode, plan[row.read].status = "42501", 'E'
			db := newFixtureProbeDB(ctx, t, append(plan[:row.read+1], plan[fixtureProbeRollback]))
			assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, binding.Process, ch, db.acquire), updateProbeReadDenied)
			assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
			db.assertTranscript(t, 1)
		})
	}

	for _, row := range []struct {
		name       string
		last       int
		change     func(*fixtureProbeStep)
		rollback   bool
		terminates int
	}{
		{"begin_refusal", fixtureProbeBegin, func(step *fixtureProbeStep) {
			step.errorCode, step.status = "42501", 'I'
		}, false, 1},
		{"set_refusal", fixtureProbeSet, func(step *fixtureProbeStep) {
			step.errorCode, step.status = "42501", 'E'
		}, true, 1},
		{"set_missing_completion", fixtureProbeSet, func(step *fixtureProbeStep) {
			step.noCompletion = true
		}, true, 1},
		{"set_wrong_tag", fixtureProbeSet, func(step *fixtureProbeStep) {
			step.tag = "RESET"
		}, false, 0},
		{"set_wrong_state", fixtureProbeSet, func(step *fixtureProbeStep) {
			step.status = 'I'
		}, false, 1},
		{"set_unexpected_columns", fixtureProbeSet, func(step *fixtureProbeStep) {
			step.columns, step.rows = 1, fixtureProbeRows("fixture")
		}, false, 0},
		{"session_wrong_columns", fixtureProbeSessionRead, func(step *fixtureProbeStep) {
			step.columns--
			step.rows[0] = step.rows[0][:step.columns]
		}, false, 0},
		{"denial_wrong_state", fixtureProbeSessionRead, func(step *fixtureProbeStep) {
			step.errorCode = "42501"
		}, true, 1},
		{"denial_interrupted_by_notice", fixtureProbeSessionRead, func(step *fixtureProbeStep) {
			step.errorCode, step.status, step.notice = "42501", 'E', true
		}, false, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, _ := fixtureProbeContext(t)
			binding := fixtureProbeBinding(role)
			ch := newFixtureProbeChannel(binding)
			plan := fixtureProbePlan()
			row.change(&plan[row.last])
			steps := plan[:row.last+1]
			if row.rollback {
				steps = append(steps, plan[fixtureProbeRollback])
			}
			db := newFixtureProbeDB(ctx, t, steps)
			assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, binding.Process, ch, db.acquire), updateProbeProtocolFailed)
			assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
			db.assertTranscript(t, row.terminates)
		})
	}
}

func TestUpdateRestrictedProbeLifetime(t *testing.T) {
	testUpdateRestrictedProbeLifetime(t, updateProbeServerRole)
}

func testUpdateRestrictedProbeLifetime(t *testing.T, role string) {
	t.Run("refusal_before_acquisition", func(t *testing.T) {
		ctx, cancel := fixtureProbeContext(t)
		cancel()
		binding := fixtureProbeBinding(role)
		ch := newFixtureProbeChannel(binding)
		acquire := func(context.Context) (updateProbeSession, error) {
			t.Error("canceled grant attempted database acquisition")
			return updateProbeSession{}, errors.New("unexpected fixture acquisition")
		}
		assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, binding.Process, ch, acquire), updateProbeRefused)
		assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
	})

	for _, row := range []struct {
		name       string
		want       updateProbeOutcome
		terminates int
		checks     int
		attempts   int
		delivered  int
	}{
		{"cancel_during_read", updateProbeProtocolFailed, 0, 0, 0, 0},
		{"cancel_after_observation", updateProbeStale, 1, 1, 0, 0},
		{"failed_finish", updateProbeCleanupFailed, 0, 0, 0, 0},
		{"failed_finish_after_denial", updateProbeCleanupFailed, 0, 0, 0, 0},
		{"failed_close", updateProbeCleanupFailed, 1, 1, 1, 1},
		{"channel_lost", updateProbeStale, 1, 1, 0, 0},
		{"changed_attempt", updateProbeStale, 1, 1, 0, 0},
		{"send_refusal", updateProbeSendFailed, 1, 1, 1, 0},
		{"second_use", updateProbeReleased, 1, 1, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := fixtureProbeContext(t)
			binding := fixtureProbeBinding(role)
			ch := newFixtureProbeChannel(binding)
			plan := fixtureProbePlan()
			switch row.name {
			case "cancel_during_read":
				plan = plan[:fixtureProbeSessionRead+1]
				plan[fixtureProbeSessionRead].cancel = cancel
			case "cancel_after_observation":
				ch.afterCurrent = cancel
			case "failed_finish":
				plan[fixtureProbeRollback].errorCode, plan[fixtureProbeRollback].status = "42501", 'E'
			case "failed_finish_after_denial":
				plan[fixtureProbeSessionRead].errorCode, plan[fixtureProbeSessionRead].status = "42501", 'E'
				plan[fixtureProbeRollback].errorCode, plan[fixtureProbeRollback].status = "42501", 'E'
				plan = append(plan[:fixtureProbeSessionRead+1], plan[fixtureProbeRollback])
			case "channel_lost":
				ch.onCurrent = func() { ch.lost = true }
			case "changed_attempt":
				ch.onCurrent = func() { ch.attempt = "next-attempt" }
			case "send_refusal":
				ch.refuseSend = true
			}
			db := newFixtureProbeDB(ctx, t, plan)
			if row.name == "failed_close" {
				db.conn.failClose = true
			}
			assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, binding.Process, ch, db.acquire), row.want)
			assertFixtureProbeChannel(t, ch, 1, row.checks, row.attempts, row.delivered)
			if row.delivered != 0 {
				assertFixtureProbeAnswer(t, ch, binding, db)
			}
			assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, binding.Process, ch, db.acquire), updateProbeRefused)
			assertFixtureProbeChannel(t, ch, 2, row.checks, row.attempts, row.delivered)
			db.assertTranscript(t, row.terminates)
		})
	}
}

func TestUpdateRestrictedProbeNoOrdinaryEffects(t *testing.T) {
	testUpdateRestrictedProbeNoOrdinaryEffects(t, updateProbeServerRole)
}

func testUpdateRestrictedProbeNoOrdinaryEffects(t *testing.T, role string) {
	// TestUpdateOrdinaryStartupEffects is the positive ordinary control. Its
	// eligible spool basename also serves as this test's sweep sentinel.
	for _, row := range []struct {
		name string
		want updateProbeOutcome
	}{
		{"success", updateProbeReleased},
		{"refusal", updateProbeSessionMismatch},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, _ := fixtureProbeContext(t)
			profile := t.TempDir()
			t.Setenv("WITSELF_HOME", profile)
			spool := filepath.Join(profile, "spool")
			if err := os.Mkdir(spool, 0o700); err != nil {
				t.Fatal("could not create synthetic spool")
			}
			t.Setenv("WITSELF_LOCAL_SPOOL_DIR", spool)
			path := filepath.Join(spool, "witself-backup-validate-17.tar.gz")
			const contents = "untouched fixture"
			if os.WriteFile(path, []byte(contents), 0o600) != nil {
				t.Fatal("could not create spool sentinel")
			}
			original, err := os.Stat(path)
			if err != nil {
				t.Fatal("could not record spool identity")
			}
			binding := fixtureProbeBinding(role)
			ch := newFixtureProbeChannel(binding)
			plan := fixtureProbePlan()
			if row.want == updateProbeSessionMismatch {
				plan[fixtureProbeSessionRead].rows[0][3] = []byte("off")
				plan = append(plan[:fixtureProbeSessionRead+1:fixtureProbeSessionRead+1], plan[fixtureProbeRollback])
			}
			db := newFixtureProbeDB(ctx, t, plan)
			assertFixtureProbeOutcome(t, runFixtureProbe(ctx, role, binding, binding.Process, ch, db.acquire), row.want)
			checkOrdinarySpoolSentinel(t, "after restricted probe", path, contents)
			final, err := os.Stat(path)
			if err != nil || !os.SameFile(original, final) {
				t.Fatal("spool sentinel identity changed")
			}
			entries, err := os.ReadDir(spool)
			if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
				t.Fatal("spool inventory changed")
			}
			db.assertTranscript(t, 1)
			if row.want == updateProbeReleased {
				assertFixtureProbeChannel(t, ch, 1, 1, 1, 1)
				assertFixtureProbeAnswer(t, ch, binding, db)
			} else {
				assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
			}
		})
	}
}
