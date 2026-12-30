// Package probe implements the private update proof shared by the server and worker.
package probe

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

// ServerRole and WorkerRole are the permitted program roles. Version identifies
// the private answer format.
const (
	ServerRole           = "server"
	WorkerRole           = "worker"
	Version              = 1
	updateProbeTimeout   = 5 * time.Second
	updateProbeCloseTime = time.Second
)

// Process identifies the role, image and instance of the proving program.
type Process struct {
	Role, Image, Instance string
}

// Marker is the private PostgreSQL cluster name for the candidate attempt.
type Marker string

func (marker Marker) valid() bool {
	suffix, ok := strings.CutPrefix(string(marker), "update-")
	if !ok || len(suffix) != 26 {
		return false
	}
	for _, ch := range suffix {
		if !strings.ContainsRune("ABCDEFGHIJKLMNOPQRSTUVWXYZ234567", ch) {
			return false
		}
	}
	return true
}

// Candidate names the expected database, PostgreSQL login and default account.
type Candidate struct {
	Identity, Database, Role, DefaultAccount string
	Marker                                   Marker
}

// Binding ties a process and candidate to one installation and update attempt.
type Binding struct {
	Installation, Operation, Attempt, Challenge string
	Generation                                  uint64
	Process                                     Process
	Candidate                                   Candidate
}

// Grant authorizes one proof attempt before its expiry.
type Grant struct {
	Binding Binding
	Expires time.Time
}

// Channel owns grant consumption and communication for one bound attempt.
// TakeGrant consumes even rejected grants. All operations honor context
// cancellation. SendAnswer and SendSample decline delivery if the attempt is
// no longer current. NextRequest returns an error if the channel closes.
type Channel struct {
	TakeGrant    func(context.Context) (Grant, error)
	CheckCurrent func(context.Context, Binding) bool
	SendAnswer   func(context.Context, Answer) error
	NextRequest  func(context.Context) (HoldRequest, error)
	SendSample   func(context.Context, Sample) error
}

// Peer records the transport network and address of the PostgreSQL session.
type Peer struct {
	Network, Address string
}

// Retained describes the authorized backend and postmaster at session handoff.
type Retained struct {
	Candidate       string
	Peer            Peer
	BackendPID      int64
	PostmasterStart int64
}

// Session is the owned connection and the evidence that identifies it.
type Session struct {
	// The source transfers exclusive ownership even if it also reports an
	// error. The connection is already at the PostgreSQL ReadyForQuery boundary.
	Conn     net.Conn
	Retained Retained
}

// Proof records the database facts observed over the owned session.
type Proof struct {
	Candidate       string
	Marker          Marker
	Peer            Peer
	Database        string
	Role            string
	SessionRole     string
	ReadOnly        bool
	BackendPID      int64
	PostmasterStart int64
	Core            int
	Sync            int
	DefaultAccount  string
}

// Answer is private protocol evidence of agreement on role,
// read-only state, instance binding, schema coordinates and one active default
// account. It does not establish that ordinary startup will succeed or grant
// release, ordinary start, writer authority, or a persistent result.
type Answer struct {
	Version uint16
	Binding Binding
	Process Process
	Proof   Proof
}

// Outcome records where the proof attempt ended.
type Outcome uint8

// Refused and the other outcomes distinguish each stage of the proof attempt.
const (
	Refused Outcome = iota
	AcquisitionFailed
	SessionMismatch
	EvidenceAbsent
	VersionMismatch
	AccountMismatch
	ProtocolFailed
	CleanupFailed
	Stale
	SendFailed
	Observed
	Released
	ReadDenied
	ChannelLost
	SessionLost
	SampleDisagreed
	HoldExpired
)

// Run observes the candidate through the single session supplied by the caller.
// The calling program supplies its own declared role independently of the request.
func Run(ctx context.Context, declaredRole string, request Request) Outcome {
	expected, process := request.Binding, request.Process
	channel := request.Channel
	if !request.complete() || request.Core <= 0 || request.Sync <= 0 {
		return Refused
	}
	if (declaredRole != ServerRole && declaredRole != WorkerRole) ||
		expected.Process.Role != declaredRole || process.Role != declaredRole {
		return Refused
	}
	if _, bounded := ctx.Deadline(); !bounded {
		return Refused
	}
	delivery, cancelDelivery := context.WithDeadline(ctx, request.Deadline)
	defer cancelDelivery()
	delivery, cancel := context.WithTimeout(delivery, updateProbeTimeout)
	defer cancel()

	grant, err := channel.TakeGrant(delivery)
	if err != nil || delivery.Err() != nil || !time.Now().Before(grant.Expires) ||
		!validUpdateProbeBinding(expected) || grant.Binding != expected || process != expected.Process {
		return Refused
	}
	delivery, cancelGrant := context.WithDeadline(delivery, grant.Expires)
	defer cancelGrant()

	return runUpdateProbe(ctx, delivery, request, grant)
}

func validUpdateProbeBinding(binding Binding) bool {
	return binding.Installation != "" && update.ValidOperationIdentifier(binding.Operation, binding.Generation) &&
		update.ValidAttemptIdentifier(binding.Attempt) && binding.Challenge != "" &&
		binding.Process.Image != "" && binding.Process.Instance != "" &&
		binding.Candidate.Identity != "" && binding.Candidate.Database != "" &&
		binding.Candidate.Role != "" && binding.Candidate.DefaultAccount != "" && binding.Candidate.Marker.valid()
}

func runUpdateProbe(ctx, delivery context.Context, request Request, grant Grant) (outcome Outcome) {
	if delivery.Err() != nil {
		return Refused
	}
	session, err := request.Acquire(delivery)
	if session.Conn == nil {
		return AcquisitionFailed
	}
	defer func() {
		if session.Conn.Close() != nil {
			outcome = CleanupFailed
		}
	}()
	if err != nil {
		return AcquisitionFailed
	}
	remote := session.Conn.RemoteAddr()
	retained := session.Retained
	candidate := request.Binding.Candidate
	if remote == nil {
		return SessionMismatch
	}
	peer := Peer{Network: remote.Network(), Address: remote.String()}
	if peer.Network == "" || peer.Address == "" || peer != retained.Peer ||
		retained.Candidate != candidate.Identity || !update.ValidProcessNumber(retained.BackendPID) || retained.PostmasterStart <= 0 {
		return SessionMismatch
	}
	deadline, _ := delivery.Deadline()
	if session.Conn.SetDeadline(deadline) != nil {
		return ProtocolFailed
	}

	// Use pgx framing directly. The higher-level pgconn error cleanup can
	// open another connection for a PostgreSQL CancelRequest.
	wire := updateProbeWire{frontend: pgproto3.NewFrontend(session.Conn, session.Conn), status: 'I'}
	wire.frontend.SetMaxBodyLen(4096)
	defer func() {
		if !wire.finish(session.Conn) {
			outcome = CleanupFailed
		}
	}()
	stop := interruptProbeWire(delivery, session.Conn)
	proof, outcome := wire.observe(delivery, candidate, retained, peer, request.Core, request.Sync)
	stop()
	if outcome != Observed {
		return outcome
	}
	answer := Answer{Version: Version, Binding: grant.Binding, Process: request.Process, Proof: proof}
	channel := request.Channel
	if delivery.Err() != nil || !channel.CheckCurrent(delivery, grant.Binding) {
		return Stale
	}
	if delivery.Err() != nil || !time.Now().Before(deadline) {
		return Stale
	}
	if err := channel.SendAnswer(delivery, answer); err != nil || delivery.Err() != nil || !time.Now().Before(deadline) {
		return SendFailed
	}
	return wire.hold(ctx, session.Conn, request, answer)
}

func interruptProbeWire(ctx context.Context, conn net.Conn) func() {
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
		close(interrupted)
	})
	return func() {
		if !stop() {
			<-interrupted
		}
	}
}

const updateProbeSessionRead = `SELECT current_user::text, session_user::text, pg_catalog.current_database()::text,
pg_catalog.current_setting('transaction_read_only'), pg_catalog.pg_backend_pid()::text,
(extract(epoch FROM pg_catalog.pg_postmaster_start_time()) * 1000000)::bigint::text,
pg_catalog.current_setting('cluster_name')`

func (wire *updateProbeWire) observe(
	ctx context.Context, candidate Candidate, retained Retained, peer Peer, core, sync int,
) (Proof, Outcome) {
	if ctx.Err() != nil {
		return Proof{}, Refused
	}
	if result := wire.beginReadOnly(); result != Observed {
		return Proof{}, result
	}
	// This is the complete, provisional read list. LC-UPDATE-P1 owns
	// verification of these reads with the actual probe role and database.
	const (
		sessionRead = iota
		coreRead
		syncRead
		accountRead
	)
	reads := [...]struct {
		statement string
		columns   int
	}{
		sessionRead: {updateProbeSessionRead, 7},
		coreRead: {`SELECT max(version_id)::text FROM (
SELECT DISTINCT ON (version_id) version_id, is_applied
FROM public.goose_db_version ORDER BY version_id, id DESC
) AS latest_version WHERE is_applied`, 1},
		syncRead: {`SELECT max(version_id)::text FROM (
SELECT DISTINCT ON (version_id) version_id, is_applied
FROM public.witself_sync_schema_version ORDER BY version_id, id DESC
) AS latest_version WHERE is_applied`, 1},
		accountRead: {`SELECT id::text, status::text, is_default::text
FROM public.accounts WHERE is_default ORDER BY id LIMIT 2`, 3},
	}

	var proof Proof
	for index, read := range reads {
		if ctx.Err() != nil {
			return Proof{}, Refused
		}
		rows, result := wire.exchange(read.statement, "SELECT", 'T', read.columns)
		if result != Observed {
			return Proof{}, result
		}
		if len(rows) == 0 {
			return Proof{}, EvidenceAbsent
		}
		if len(rows) != 1 {
			if index == accountRead {
				return Proof{}, AccountMismatch
			}
			return Proof{}, ProtocolFailed
		}
		row := rows[0]
		for _, value := range row {
			if len(value) == 0 {
				return Proof{}, EvidenceAbsent
			}
		}
		switch index {
		case sessionRead:
			pid, pidErr := strconv.ParseInt(string(row[4]), 10, 64)
			started, startErr := strconv.ParseInt(string(row[5]), 10, 64)
			proof = Proof{
				Candidate: retained.Candidate, Peer: peer, Role: string(row[0]), Marker: Marker(row[6]),
				SessionRole: string(row[1]), Database: string(row[2]), ReadOnly: string(row[3]) == "on",
				BackendPID: pid, PostmasterStart: started,
			}
			if pidErr != nil || startErr != nil || proof.Role != candidate.Role ||
				proof.SessionRole != candidate.Role || proof.Database != candidate.Database || !proof.ReadOnly ||
				proof.BackendPID != retained.BackendPID || proof.PostmasterStart != retained.PostmasterStart ||
				proof.Marker != candidate.Marker {
				return Proof{}, SessionMismatch
			}
		case coreRead:
			version, err := strconv.Atoi(string(row[0]))
			if err != nil {
				return Proof{}, ProtocolFailed
			}
			if version == 0 {
				return Proof{}, EvidenceAbsent
			}
			if version != core {
				return Proof{}, VersionMismatch
			}
			proof.Core = version
		case syncRead:
			version, err := strconv.Atoi(string(row[0]))
			if err != nil {
				return Proof{}, ProtocolFailed
			}
			if version == 0 {
				return Proof{}, EvidenceAbsent
			}
			if version != sync {
				return Proof{}, VersionMismatch
			}
			proof.Sync = version
		case accountRead:
			proof.DefaultAccount = string(row[0])
			if proof.DefaultAccount != candidate.DefaultAccount || string(row[1]) != "active" || string(row[2]) != "true" {
				return Proof{}, AccountMismatch
			}
		}
	}
	if !wire.endReadOnly() {
		return Proof{}, CleanupFailed
	}
	return proof, Observed
}

type updateProbeWire struct {
	frontend *pgproto3.Frontend
	// Zero means the stream is not synchronized at ReadyForQuery.
	status byte
}

func (wire *updateProbeWire) exchange(
	statement, tag string, status byte, columns int,
) ([][][]byte, Outcome) {
	wire.status = 0
	wire.frontend.SendQuery(&pgproto3.Query{String: statement})
	if wire.frontend.Flush() != nil {
		return nil, ProtocolFailed
	}

	var rows [][][]byte
	var described, complete, failed bool
	result := Observed
	for {
		message, err := wire.frontend.Receive()
		if err != nil {
			return nil, ProtocolFailed
		}
		switch msg := message.(type) {
		case *pgproto3.RowDescription:
			if columns == 0 || len(msg.Fields) != columns || described || complete || failed {
				return nil, ProtocolFailed
			}
			for _, field := range msg.Fields {
				if field.Format != 0 {
					return nil, ProtocolFailed
				}
			}
			described = true
		case *pgproto3.DataRow:
			if !described || complete || failed || len(msg.Values) != columns || len(rows) == 2 {
				return nil, ProtocolFailed
			}
			row := make([][]byte, len(msg.Values))
			for index, value := range msg.Values {
				row[index] = bytes.Clone(value)
			}
			rows = append(rows, row)
		case *pgproto3.CommandComplete:
			expected := tag
			if columns != 0 {
				expected += " " + strconv.Itoa(len(rows))
			}
			if complete || failed || described != (columns != 0) || string(msg.CommandTag) != expected {
				return nil, ProtocolFailed
			}
			complete = true
		case *pgproto3.ErrorResponse:
			if complete || failed {
				return nil, ProtocolFailed
			}
			failed = true
			result = ProtocolFailed
			if columns != 0 {
				switch msg.Code {
				case "42P01":
					result = EvidenceAbsent
				case "42501":
					result = ReadDenied
				}
			}
		case *pgproto3.ReadyForQuery:
			wire.status = msg.TxStatus
			if failed && wire.status == 'E' {
				return nil, result
			}
			if !complete || wire.status != status {
				return nil, ProtocolFailed
			}
			return rows, result
		default:
			return nil, ProtocolFailed
		}
	}
}

func (wire *updateProbeWire) finish(conn net.Conn) bool {
	// In-flight or malformed responses leave no safe point for another
	// statement. Closing the owned transport ends that session instead.
	if wire.status == 0 {
		return true
	}
	if conn.SetDeadline(time.Now().Add(updateProbeCloseTime)) != nil {
		return false
	}
	if wire.status == 'T' || wire.status == 'E' {
		if _, result := wire.exchange("ROLLBACK", "ROLLBACK", 'I', 0); result != Observed {
			return false
		}
	}
	if wire.status != 'I' {
		return false
	}
	wire.frontend.Send(&pgproto3.Terminate{})
	return wire.frontend.Flush() == nil
}
