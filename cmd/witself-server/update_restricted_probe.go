package main

import (
	"bytes"
	"context"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/witwave-ai/witself/internal/store"
)

const (
	updateProbeServerRole = "server"
	updateProbeVersion    = 1
	updateProbeTimeout    = 5 * time.Second
	updateProbeCloseTime  = time.Second
)

type updateProbeProcess struct {
	Role, Image, Instance string
}

type updateProbeMarker string

func (marker updateProbeMarker) valid() bool {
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

type updateProbeCandidate struct {
	Identity, Database, Role, DefaultAccount string
	Marker                                   updateProbeMarker
}

type updateProbeBinding struct {
	Installation, Operation, Attempt, Challenge string
	Generation                                  uint64
	Process                                     updateProbeProcess
	Candidate                                   updateProbeCandidate
}

type updateProbeGrant struct {
	Binding updateProbeBinding
	Expires time.Time
}

// updateProbeChannel owns consumption and final delivery. take consumes even
// rejected grants. send must decline delivery if the bound attempt is no longer
// current. These seams do not provide OS identity or durable replay protection.
type updateProbeChannel interface {
	take(context.Context) (updateProbeGrant, error)
	current(context.Context, updateProbeBinding) bool
	send(context.Context, updateProbeAnswer) error
}

type updateProbePeer struct {
	Network, Address string
}

type updateProbeRetained struct {
	Candidate       string
	Peer            updateProbePeer
	BackendPID      int64
	PostmasterStart int64
}

type updateProbeSession struct {
	// The source transfers exclusive ownership even if it also reports an
	// error. The connection is already at the PostgreSQL ReadyForQuery boundary.
	conn     net.Conn
	retained updateProbeRetained
}

type updateProbeProof struct {
	Candidate       string
	Marker          updateProbeMarker
	Peer            updateProbePeer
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

// updateProbeAnswer is private protocol evidence of agreement on role,
// read-only state, instance binding, schema coordinates and one active default
// account. It does not establish that ordinary startup will succeed or grant
// release, ordinary start, writer authority, or a persistent result.
type updateProbeAnswer struct {
	Version uint16
	Binding updateProbeBinding
	Process updateProbeProcess
	Proof   updateProbeProof
}

type updateProbeOutcome uint8

const (
	updateProbeRefused updateProbeOutcome = iota
	updateProbeAcquisitionFailed
	updateProbeSessionMismatch
	updateProbeEvidenceAbsent
	updateProbeVersionMismatch
	updateProbeAccountMismatch
	updateProbeProtocolFailed
	updateProbeCleanupFailed
	updateProbeStale
	updateProbeSendFailed
	updateProbeObserved
	updateProbeDelivered
	updateProbeReadDenied
)

// runUpdateRestrictedProbe has no entry from ordinary command dispatch.
func runUpdateRestrictedProbe(
	ctx context.Context,
	expected updateProbeBinding,
	process updateProbeProcess,
	channel updateProbeChannel,
	acquire func(context.Context) (updateProbeSession, error),
) updateProbeOutcome {
	if _, bounded := ctx.Deadline(); !bounded {
		return updateProbeRefused
	}
	ctx, cancel := context.WithTimeout(ctx, updateProbeTimeout)
	defer cancel()

	grant, err := channel.take(ctx)
	if err != nil || ctx.Err() != nil || !time.Now().Before(grant.Expires) ||
		!validUpdateProbeBinding(expected) || grant.Binding != expected ||
		process.Role != updateProbeServerRole || process != expected.Process {
		return updateProbeRefused
	}
	ctx, cancelGrant := context.WithDeadline(ctx, grant.Expires)
	defer cancelGrant()

	proof, outcome := observeUpdateProbe(ctx, expected.Candidate, acquire)
	if outcome != updateProbeObserved {
		return outcome
	}
	answer := updateProbeAnswer{
		Version: updateProbeVersion, Binding: grant.Binding, Process: process, Proof: proof,
	}
	if ctx.Err() != nil || !channel.current(ctx, grant.Binding) {
		return updateProbeStale
	}
	if ctx.Err() != nil || !time.Now().Before(grant.Expires) {
		return updateProbeStale
	}
	if err := channel.send(ctx, answer); err != nil {
		return updateProbeSendFailed
	}
	return updateProbeDelivered
}

func validUpdateProbeBinding(binding updateProbeBinding) bool {
	return binding.Installation != "" && binding.Operation != "" &&
		binding.Attempt != "" && binding.Challenge != "" && binding.Generation != 0 &&
		binding.Process.Role == updateProbeServerRole &&
		binding.Process.Image != "" && binding.Process.Instance != "" &&
		binding.Candidate.Identity != "" && binding.Candidate.Database != "" &&
		binding.Candidate.Role != "" && binding.Candidate.DefaultAccount != "" && binding.Candidate.Marker.valid()
}

func observeUpdateProbe(
	ctx context.Context,
	candidate updateProbeCandidate,
	acquire func(context.Context) (updateProbeSession, error),
) (proof updateProbeProof, outcome updateProbeOutcome) {
	if ctx.Err() != nil {
		return proof, updateProbeRefused
	}
	session, err := acquire(ctx)
	if session.conn == nil {
		return proof, updateProbeAcquisitionFailed
	}
	defer func() {
		if session.conn.Close() != nil {
			proof, outcome = updateProbeProof{}, updateProbeCleanupFailed
		}
	}()
	if err != nil {
		return proof, updateProbeAcquisitionFailed
	}
	remote := session.conn.RemoteAddr()
	retained := session.retained
	if remote == nil {
		return proof, updateProbeSessionMismatch
	}
	peer := updateProbePeer{Network: remote.Network(), Address: remote.String()}
	if peer.Network == "" || peer.Address == "" || peer != retained.Peer ||
		retained.Candidate != candidate.Identity || retained.BackendPID <= 0 || retained.PostmasterStart <= 0 {
		return proof, updateProbeSessionMismatch
	}
	deadline, _ := ctx.Deadline()
	if session.conn.SetDeadline(deadline) != nil {
		return proof, updateProbeProtocolFailed
	}

	// Use pgx framing directly. The higher-level pgconn error cleanup can
	// open another connection for a PostgreSQL CancelRequest.
	wire := updateProbeWire{frontend: pgproto3.NewFrontend(session.conn, session.conn), status: 'I'}
	wire.frontend.SetMaxBodyLen(4096)
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		_ = session.conn.SetDeadline(time.Now())
		close(interrupted)
	})
	defer func() {
		if !stop() {
			<-interrupted
		}
		if !wire.finish(session.conn) {
			proof, outcome = updateProbeProof{}, updateProbeCleanupFailed
		}
	}()
	if ctx.Err() != nil {
		return proof, updateProbeRefused
	}
	if _, result := wire.exchange("BEGIN READ ONLY", "BEGIN", 'T', 0); result != updateProbeObserved {
		return proof, result
	}
	if _, result := wire.exchange("SET LOCAL search_path = pg_catalog, pg_temp", "SET", 'T', 0); result != updateProbeObserved {
		return proof, result
	}
	return wire.observe(ctx, candidate, retained, peer)
}

func (wire *updateProbeWire) observe(
	ctx context.Context, candidate updateProbeCandidate, retained updateProbeRetained, peer updateProbePeer,
) (updateProbeProof, updateProbeOutcome) {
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
		sessionRead: {`SELECT current_user::text, session_user::text, pg_catalog.current_database()::text,
pg_catalog.current_setting('transaction_read_only'), pg_catalog.pg_backend_pid()::text,
(extract(epoch FROM pg_catalog.pg_postmaster_start_time()) * 1000000)::bigint::text,
pg_catalog.current_setting('cluster_name')`, 7},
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

	var proof updateProbeProof
	for index, read := range reads {
		if ctx.Err() != nil {
			return updateProbeProof{}, updateProbeRefused
		}
		rows, result := wire.exchange(read.statement, "SELECT", 'T', read.columns)
		if result != updateProbeObserved {
			return updateProbeProof{}, result
		}
		if len(rows) == 0 {
			return updateProbeProof{}, updateProbeEvidenceAbsent
		}
		if len(rows) != 1 {
			if index == accountRead {
				return updateProbeProof{}, updateProbeAccountMismatch
			}
			return updateProbeProof{}, updateProbeProtocolFailed
		}
		row := rows[0]
		for _, value := range row {
			if len(value) == 0 {
				return updateProbeProof{}, updateProbeEvidenceAbsent
			}
		}
		switch index {
		case sessionRead:
			pid, pidErr := strconv.ParseInt(string(row[4]), 10, 32)
			started, startErr := strconv.ParseInt(string(row[5]), 10, 64)
			proof = updateProbeProof{
				Candidate: retained.Candidate, Peer: peer, Role: string(row[0]), Marker: updateProbeMarker(row[6]),
				SessionRole: string(row[1]), Database: string(row[2]), ReadOnly: string(row[3]) == "on",
				BackendPID: pid, PostmasterStart: started,
			}
			if pidErr != nil || startErr != nil || proof.Role != candidate.Role ||
				proof.SessionRole != candidate.Role || proof.Database != candidate.Database || !proof.ReadOnly ||
				proof.BackendPID != retained.BackendPID || proof.PostmasterStart != retained.PostmasterStart ||
				proof.Marker != candidate.Marker {
				return updateProbeProof{}, updateProbeSessionMismatch
			}
		case coreRead:
			version, err := strconv.Atoi(string(row[0]))
			if err != nil {
				return updateProbeProof{}, updateProbeProtocolFailed
			}
			if version == 0 {
				return updateProbeProof{}, updateProbeEvidenceAbsent
			}
			if version != store.SchemaVersion() {
				return updateProbeProof{}, updateProbeVersionMismatch
			}
			proof.Core = version
		case syncRead:
			version, err := strconv.Atoi(string(row[0]))
			if err != nil {
				return updateProbeProof{}, updateProbeProtocolFailed
			}
			if version == 0 {
				return updateProbeProof{}, updateProbeEvidenceAbsent
			}
			if version != store.SyncSchemaVersion() {
				return updateProbeProof{}, updateProbeVersionMismatch
			}
			proof.Sync = version
		case accountRead:
			proof.DefaultAccount = string(row[0])
			if proof.DefaultAccount != candidate.DefaultAccount || string(row[1]) != "active" || string(row[2]) != "true" {
				return updateProbeProof{}, updateProbeAccountMismatch
			}
		}
	}
	return proof, updateProbeObserved
}

type updateProbeWire struct {
	frontend *pgproto3.Frontend
	// Zero means the stream is not synchronized at ReadyForQuery.
	status byte
}

func (wire *updateProbeWire) exchange(
	statement, tag string, status byte, columns int,
) ([][][]byte, updateProbeOutcome) {
	wire.status = 0
	wire.frontend.SendQuery(&pgproto3.Query{String: statement})
	if wire.frontend.Flush() != nil {
		return nil, updateProbeProtocolFailed
	}

	var rows [][][]byte
	var described, complete, failed bool
	result := updateProbeObserved
	for {
		message, err := wire.frontend.Receive()
		if err != nil {
			return nil, updateProbeProtocolFailed
		}
		switch msg := message.(type) {
		case *pgproto3.RowDescription:
			if columns == 0 || len(msg.Fields) != columns || described || complete || failed {
				return nil, updateProbeProtocolFailed
			}
			for _, field := range msg.Fields {
				if field.Format != 0 {
					return nil, updateProbeProtocolFailed
				}
			}
			described = true
		case *pgproto3.DataRow:
			if !described || complete || failed || len(msg.Values) != columns || len(rows) == 2 {
				return nil, updateProbeProtocolFailed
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
				return nil, updateProbeProtocolFailed
			}
			complete = true
		case *pgproto3.ErrorResponse:
			if complete || failed {
				return nil, updateProbeProtocolFailed
			}
			failed = true
			result = updateProbeProtocolFailed
			if columns != 0 {
				switch msg.Code {
				case "42P01":
					result = updateProbeEvidenceAbsent
				case "42501":
					result = updateProbeReadDenied
				}
			}
		case *pgproto3.ReadyForQuery:
			wire.status = msg.TxStatus
			if failed && wire.status == 'E' {
				return nil, result
			}
			if !complete || wire.status != status {
				return nil, updateProbeProtocolFailed
			}
			return rows, result
		default:
			return nil, updateProbeProtocolFailed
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
		if _, result := wire.exchange("ROLLBACK", "ROLLBACK", 'I', 0); result != updateProbeObserved {
			return false
		}
	}
	if wire.status != 'I' {
		return false
	}
	wire.frontend.Send(&pgproto3.Terminate{})
	return wire.frontend.Flush() == nil
}
