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

	"github.com/witwave-ai/witself/internal/store"
)

const (
	fixtureProbePID        = 412
	fixtureProbePostmaster = 1735100000000000
	fixtureProbeRole       = "fixture_probe_reader"
	fixtureProbeDB         = "fixture_candidate_db"
	fixtureProbeAccount    = "fixture-default-account"

	fixtureProbeSessionQuery = `SELECT current_user::text, session_user::text, pg_catalog.current_database()::text,
pg_catalog.current_setting('transaction_read_only'), pg_catalog.pg_backend_pid()::text,
(extract(epoch FROM pg_catalog.pg_postmaster_start_time()) * 1000000)::bigint::text`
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

func fixtureProbeBinding() updateProbeBinding {
	return updateProbeBinding{
		Installation: "test-installation", Operation: "test-operation", Generation: 3,
		Attempt: "test-attempt", Challenge: "test-challenge",
		Process: updateProbeProcess{Role: "server", Image: "test-image", Instance: "test-process"},
		Candidate: updateProbeCandidate{
			Identity: "test-candidate", Database: fixtureProbeDB, Role: fixtureProbeRole, DefaultAccount: fixtureProbeAccount,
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
	if !ch.consumed || ch.takes != takes || ch.checks != checks || ch.attempts != attempts || len(ch.delivered) != delivered {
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
		{sql: "BEGIN READ ONLY", tag: "BEGIN", status: 'T'},
		{sql: fixtureProbeSessionQuery, tag: "SELECT", status: 'T', columns: 6, rows: fixtureProbeRows(
			fixtureProbeRole, fixtureProbeRole, fixtureProbeDB, "on",
			strconv.Itoa(fixtureProbePID), strconv.FormatInt(fixtureProbePostmaster, 10),
		)},
		{sql: fixtureProbeCoreQuery, tag: "SELECT", status: 'T', columns: 1, rows: fixtureProbeRows(strconv.Itoa(store.SchemaVersion()))},
		{sql: fixtureProbeSyncQuery, tag: "SELECT", status: 'T', columns: 1, rows: fixtureProbeRows(strconv.Itoa(store.SyncSchemaVersion()))},
		{sql: fixtureProbeAccountQuery, tag: "SELECT", status: 'T', columns: 3, rows: fixtureProbeRows(fixtureProbeAccount, "active", "true")},
		{sql: "ROLLBACK", tag: "ROLLBACK", status: 'I'},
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
	closes     int
	afterClose func()
	failClose  bool
}

func (conn *fixtureProbeConn) Close() error {
	conn.closes++
	err := conn.Conn.Close()
	if conn.afterClose != nil {
		conn.afterClose()
	}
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
	return updateProbeSession{conn: fixture.conn, retained: fixture.retained}, nil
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
		Candidate: "test-candidate", Peer: db.retained.Peer, Database: fixtureProbeDB,
		Role: fixtureProbeRole, SessionRole: fixtureProbeRole, ReadOnly: true,
		BackendPID: fixtureProbePID, PostmasterStart: fixtureProbePostmaster,
		Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion(), DefaultAccount: fixtureProbeAccount,
	}
	if answer.Proof != want {
		t.Fatal("answer differs from the observed database proof")
	}
}

func TestUpdateRestrictedProbeBinding(t *testing.T) {
	t.Run("agreement", func(t *testing.T) {
		ctx, _ := fixtureProbeContext(t)
		binding := fixtureProbeBinding()
		ch := newFixtureProbeChannel(binding)
		db := newFixtureProbeDB(ctx, t, fixtureProbePlan())
		ch.onCurrent = func() {
			if db.conn.closes != 1 {
				t.Error("delivery authority checked before the connection closed")
			}
		}
		assertFixtureProbeOutcome(t, runUpdateRestrictedProbe(ctx, binding, binding.Process, ch, db.acquire), updateProbeDelivered)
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
			observation.Role = "worker"
		}},
		{"grant_role", func(_ *updateProbeBinding, _ *updateProbeProcess, ch *fixtureProbeChannel) {
			ch.grant.Binding.Process.Role = "worker"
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
			ch.grant.Binding.Attempt = "another-attempt"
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
			binding := fixtureProbeBinding()
			process := binding.Process
			ch := newFixtureProbeChannel(binding)
			row.change(&binding, &process, ch)
			acquire := func(context.Context) (updateProbeSession, error) {
				t.Error("initial binding refusal attempted database acquisition")
				return updateProbeSession{}, errors.New("unexpected fixture acquisition")
			}
			assertFixtureProbeOutcome(t, runUpdateRestrictedProbe(ctx, binding, process, ch, acquire), updateProbeRefused)
			assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
		})
	}
}

func TestUpdateRestrictedProbeDatabase(t *testing.T) {
	for _, row := range []struct {
		name   string
		last   int
		change func([]fixtureProbeStep, *updateProbeRetained)
		want   updateProbeOutcome
	}{
		{"exact_transcript", 4, nil, updateProbeDelivered},
		{"session", 1, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[1].rows[0][4] = []byte("413")
		}, updateProbeSessionMismatch},
		{"peer", -1, func(_ []fixtureProbeStep, r *updateProbeRetained) {
			r.Peer.Address = "other-fixture-peer"
		}, updateProbeSessionMismatch},
		{"database", 1, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[1].rows[0][2] = []byte("another_database")
		}, updateProbeSessionMismatch},
		{"candidate", -1, func(_ []fixtureProbeStep, r *updateProbeRetained) {
			r.Candidate = "another-candidate"
		}, updateProbeSessionMismatch},
		{"same_database_other_postmaster", 1, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[1].rows[0][5] = []byte(strconv.FormatInt(fixtureProbePostmaster+1, 10))
		}, updateProbeSessionMismatch},
		{"role", 1, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[1].rows[0][0] = []byte("another_role")
		}, updateProbeSessionMismatch},
		{"session_role", 1, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[1].rows[0][1] = []byte("another_login")
		}, updateProbeSessionMismatch},
		{"read_only_off", 1, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[1].rows[0][3] = []byte("off")
		}, updateProbeSessionMismatch},
		{"core", 2, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[2].rows[0][0] = []byte(strconv.Itoa(store.SchemaVersion() + 1))
		}, updateProbeVersionMismatch},
		{"sync", 3, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[3].rows[0][0] = []byte(strconv.Itoa(store.SyncSchemaVersion() + 1))
		}, updateProbeVersionMismatch},
		{"missing_core", 2, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[2].rows[0][0] = nil
		}, updateProbeEvidenceAbsent},
		{"missing_sync", 3, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[3].errorCode, p[3].status = "42P01", 'E'
		}, updateProbeEvidenceAbsent},
		{"read_denied", 3, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[3].errorCode, p[3].status = "42501", 'E'
		}, updateProbeProtocolFailed},
		{"invalid_coordinate", 2, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[2].rows[0][0] = []byte("invalid")
		}, updateProbeProtocolFailed},
		{"missing_completion", 2, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[2].noCompletion = true
		}, updateProbeProtocolFailed},
		{"missing_account", 4, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[4].rows = nil
		}, updateProbeEvidenceAbsent},
		{"inactive_account", 4, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[4].rows[0][1] = []byte("inactive")
		}, updateProbeAccountMismatch},
		{"duplicate_account", 4, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[4].rows = append(p[4].rows, fixtureProbeRows("another-account", "active", "true")[0])
		}, updateProbeAccountMismatch},
		{"wrong_account", 4, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[4].rows[0][0] = []byte("another-account")
		}, updateProbeAccountMismatch},
		{"not_default", 4, func(p []fixtureProbeStep, _ *updateProbeRetained) {
			p[4].rows[0][2] = []byte("false")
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
				steps = append(plan[:row.last+1:row.last+1], plan[5])
			}
			binding := fixtureProbeBinding()
			ch := newFixtureProbeChannel(binding)
			db := newFixtureProbeDB(ctx, t, steps)
			db.retained.Candidate = retained.Candidate
			if retained.Peer.Address != "" {
				db.retained.Peer.Address = retained.Peer.Address
			}
			assertFixtureProbeOutcome(t, runUpdateRestrictedProbe(ctx, binding, binding.Process, ch, db.acquire), row.want)
			if row.last < 0 {
				db.assertTranscript(t, 0)
			} else {
				db.assertTranscript(t, 1)
			}
			if row.want == updateProbeDelivered {
				assertFixtureProbeChannel(t, ch, 1, 1, 1, 1)
				assertFixtureProbeAnswer(t, ch, binding, db)
			} else {
				assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
			}
		})
	}
}

func TestUpdateRestrictedProbeLifetime(t *testing.T) {
	t.Run("refusal_before_acquisition", func(t *testing.T) {
		ctx, cancel := fixtureProbeContext(t)
		cancel()
		binding := fixtureProbeBinding()
		ch := newFixtureProbeChannel(binding)
		acquire := func(context.Context) (updateProbeSession, error) {
			t.Error("canceled grant attempted database acquisition")
			return updateProbeSession{}, errors.New("unexpected fixture acquisition")
		}
		assertFixtureProbeOutcome(t, runUpdateRestrictedProbe(ctx, binding, binding.Process, ch, acquire), updateProbeRefused)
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
		{"failed_close", updateProbeCleanupFailed, 1, 0, 0, 0},
		{"channel_lost", updateProbeStale, 1, 1, 0, 0},
		{"changed_attempt", updateProbeStale, 1, 1, 0, 0},
		{"send_refusal", updateProbeSendFailed, 1, 1, 1, 0},
		{"second_use", updateProbeDelivered, 1, 1, 1, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := fixtureProbeContext(t)
			binding := fixtureProbeBinding()
			ch := newFixtureProbeChannel(binding)
			plan := fixtureProbePlan()
			switch row.name {
			case "cancel_during_read":
				plan = plan[:2]
				plan[1].cancel = cancel
			case "cancel_after_observation":
				ch.afterCurrent = cancel
			case "failed_finish":
				plan[5].errorCode, plan[5].status = "XX000", 'E'
			case "changed_attempt":
				ch.onCurrent = func() { ch.attempt = "next-attempt" }
			case "send_refusal":
				ch.refuseSend = true
			}
			db := newFixtureProbeDB(ctx, t, plan)
			switch row.name {
			case "channel_lost":
				db.conn.afterClose = func() { ch.lost = true }
			case "failed_close":
				db.conn.failClose = true
			}
			assertFixtureProbeOutcome(t, runUpdateRestrictedProbe(ctx, binding, binding.Process, ch, db.acquire), row.want)
			assertFixtureProbeChannel(t, ch, 1, row.checks, row.attempts, row.delivered)
			if row.delivered != 0 {
				assertFixtureProbeAnswer(t, ch, binding, db)
			}
			assertFixtureProbeOutcome(t, runUpdateRestrictedProbe(ctx, binding, binding.Process, ch, db.acquire), updateProbeRefused)
			assertFixtureProbeChannel(t, ch, 2, row.checks, row.attempts, row.delivered)
			db.assertTranscript(t, row.terminates)
		})
	}
}

func TestUpdateRestrictedProbeNoOrdinaryEffects(t *testing.T) {
	// TestUpdateOrdinaryStartupEffects is the positive ordinary control. Its
	// eligible spool basename also serves as this test's sweep sentinel.
	for _, row := range []struct {
		name string
		want updateProbeOutcome
	}{
		{"success", updateProbeDelivered},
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
			binding := fixtureProbeBinding()
			ch := newFixtureProbeChannel(binding)
			plan := fixtureProbePlan()
			if row.want == updateProbeSessionMismatch {
				plan[1].rows[0][3] = []byte("off")
				plan = append(plan[:2:2], plan[5])
			}
			db := newFixtureProbeDB(ctx, t, plan)
			assertFixtureProbeOutcome(t, runUpdateRestrictedProbe(ctx, binding, binding.Process, ch, db.acquire), row.want)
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
			if row.want == updateProbeDelivered {
				assertFixtureProbeChannel(t, ch, 1, 1, 1, 1)
				assertFixtureProbeAnswer(t, ch, binding, db)
			} else {
				assertFixtureProbeChannel(t, ch, 1, 0, 0, 0)
			}
		})
	}
}
