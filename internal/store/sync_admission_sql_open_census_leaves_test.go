package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// syncDOpenCensusNames are the leaves the census of sync_d_open added
// (LC-S6D-S0B-OPEN1-CC, rulings A33 and A40; TimestampStringsOff by A45).
// Each passes on the draft and fails when one conjunct, list element or row
// lock of the opening routine is removed or reverted; the census table names
// the mutant each one holds.
const syncDOpenCensusNames = "SourceNullIncoming InboundForeignOrigin ContextIncarnationLifecycle " +
	"ContextIncarnationRestore ContextOriginInstallation ContextOriginReplica ContextOriginLineage " +
	"ContextOriginSequence RepeatRetained ReentryCapabilityDecoy ReentryPrincipalDecoy ReentryAccountDecoy " +
	"IndexForeignAccount CollisionForeignReceipt CollisionOtherReceipt RowLocks TimestampStringsOff"

const syncDOpenCensusPaths = `
TestSyncDAdmissionSQL/Bind/OpenCensus/SourceNullIncoming
TestSyncDAdmissionSQL/Bind/OpenCensus/InboundForeignOrigin
TestSyncDAdmissionSQL/Bind/OpenCensus/ContextIncarnationLifecycle
TestSyncDAdmissionSQL/Bind/OpenCensus/ContextIncarnationRestore
TestSyncDAdmissionSQL/Bind/OpenCensus/ContextOriginInstallation
TestSyncDAdmissionSQL/Bind/OpenCensus/ContextOriginReplica
TestSyncDAdmissionSQL/Bind/OpenCensus/ContextOriginLineage
TestSyncDAdmissionSQL/Bind/OpenCensus/ContextOriginSequence
TestSyncDAdmissionSQL/Bind/OpenCensus/RepeatRetained
TestSyncDAdmissionSQL/Bind/OpenCensus/ReentryCapabilityDecoy
TestSyncDAdmissionSQL/Bind/OpenCensus/ReentryPrincipalDecoy
TestSyncDAdmissionSQL/Bind/OpenCensus/ReentryAccountDecoy
TestSyncDAdmissionSQL/Bind/OpenCensus/IndexForeignAccount
TestSyncDAdmissionSQL/Bind/OpenCensus/CollisionForeignReceipt
TestSyncDAdmissionSQL/Bind/OpenCensus/CollisionOtherReceipt
TestSyncDAdmissionSQL/Bind/OpenCensus/RowLocks
TestSyncDAdmissionSQL/Bind/OpenCensus/TimestampStringsOff
`

// syncDOpenCensusContext changes exactly one member of the inbound subject's
// incarnation or origin, so the comparison with the same incoming field is
// the only check that refuses it.
var syncDOpenCensusContext = map[string]struct {
	object, key, value, failure string
}{
	"ContextIncarnationLifecycle": {"incarnation", "lifecycle_epoch", "1", "opening census subject lifecycle epoch differing from the incoming epoch"},
	"ContextIncarnationRestore":   {"incarnation", "restore_marker", syncDOpenShapeOtherID, "opening census subject restore marker differing from the incoming marker"},
	"ContextOriginInstallation":   {"origin", "installation_id", "other-installation", "opening census subject installation differing from the incoming installation"},
	"ContextOriginReplica":        {"origin", "replica_id", "other-replica", "opening census subject replica differing from the incoming replica"},
	"ContextOriginLineage":        {"origin", "write_lineage_id", "other-lineage", "opening census subject lineage differing from the incoming lineage"},
	"ContextOriginSequence":       {"origin", "origin_sequence", "10", "opening census subject sequence differing from the incoming sequence"},
}

func syncDOpenCensusLeaves(f syncDBindingFixture, name string) string {
	if member, ok := syncDOpenCensusContext[name]; ok {
		in := f.openInput("inbound")
		in.subjectContext()[member.object].(syncDOpenObject)[member.key] = member.value
		f.openRefused(in, "D0003", member.failure)
		f.controlCount(0, member.failure+" left a control row")
		return ""
	}
	switch name {
	case "SourceNullIncoming":
		in := f.openInput("source")
		in.incoming = nil
		f.openRefused(in, "D0003", "opening census source opening with an SQL null incoming origin")
		f.controlCount(0, "opening census source opening with an SQL null incoming origin left a control row")
	case "InboundForeignOrigin":
		in := f.openInput("inbound")
		in.incoming["original_capture_epoch"], in.incoming["original_lifecycle_epoch"] = "7", "3"
		in.incoming["original_restore_marker"] = syncDOpenShapeOtherID
		subject := in.subjectContext()
		subject["capture_epoch"] = "7"
		subject["incarnation"] = syncDOpenObject{"lifecycle_epoch": "3", "restore_marker": syncDOpenShapeOtherID}
		got := f.openAccepted(in, "opening census inbound origin of another incarnation")
		f.assertOpenProjection(got, "absent", nil, 0, "opening census inbound origin of another incarnation")
		f.assertOpenCapsule(in, got, false, "opening census inbound origin of another incarnation capsule")
	case "RepeatRetained":
		in := f.openInput("inbound")
		row := newSyncDOpenRetained(in, syncDOp)
		row.origin["original_sequence"] = "79"
		f.seedOpenRetained(row, "opening census retained operation before a repeat")
		first := f.openAccepted(in, "opening census first opening of a retained operation")
		f.assertOpenProjection(first, "source_only", row.origin, 0, "opening census first opening of a retained operation")
		second := f.openAccepted(in, "opening census repeated opening of a retained operation")
		syncDAssert(f.t, second == first, "opening census repeated opening changed the retained projection")
	case "ReentryCapabilityDecoy":
		f.exec("opening census capability decoy insert failed", `INSERT INTO sync_writer_capabilities
			(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			VALUES ($1,session_user,'!a','{}',0,false,1)`, f.account)
		f.openCensusRepeat("opening census first opening beside a capability decoy",
			"opening census repeat beside a capability decoy", "opening census repeat beside a capability decoy changed the projection")
	case "ReentryPrincipalDecoy":
		f.physical()
		f.exec("opening census principal decoy insert failed", `INSERT INTO sync_writer_capabilities
			(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			VALUES ($1,'!a',$2,'{"op":"00"}',0,false,1)`, f.account, f.marker())
		f.openCensusRepeat("opening census first opening beside a principal decoy",
			"opening census repeat beside a principal decoy", "opening census repeat beside a principal decoy changed the projection")
	case "ReentryAccountDecoy":
		f.physical()
		const decoy = "fixture.!0"
		syncDSeed(f.t, f.tx, "opening census account decoy", decoy, decoy+".realm", decoy+".agent", "")
		f.exec("opening census account decoy control insert failed", `INSERT INTO sync_writer_capabilities
			(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			VALUES ($1,session_user,$2,'{"op":"00"}',0,false,1)`, decoy, f.marker())
		f.openCensusRepeat("opening census first opening beside an account decoy",
			"opening census repeat beside an account decoy", "opening census repeat beside an account decoy changed the projection")
	case "IndexForeignAccount":
		in := f.openInput("inbound")
		peer := f.peer("opening census operation retained by another account")
		peer.seedOpenRetained(newSyncDOpenRetained(in, syncDOp), "opening census operation retained by another account")
		got := f.openAccepted(in, "opening census operation retained only by another account")
		f.assertOpenProjection(got, "absent", nil, 0, "opening census operation retained only by another account")
	case "CollisionForeignReceipt", "CollisionOtherReceipt":
		syncDOpenCensusReceiptCollision(f, name)
	case "RowLocks":
		syncDOpenCensusRowLocks(f)
	case "TimestampStringsOff":
		syncDOpenCensusStringsOff(f)
	default:
		return "unknown opening census leaf"
	}
	return ""
}

// openCensusRepeat opens the leaf's inbound input twice in one transaction
// and requires the repeat to return the first projection.
func (f syncDBindingFixture) openCensusRepeat(firstSite, secondSite, changed string) {
	f.t.Helper()
	in := f.openInput("inbound")
	first := f.openAccepted(in, firstSite)
	second := f.openAccepted(in, secondSite)
	syncDAssert(f.t, second == first, changed)
}

// seedOpenCensusReceipt stores a terminal receipt like seedOpenReceipt, but
// with its own acceptance ordinal and a shared verifier row, so one account
// can hold two receipts.
func (f syncDBindingFixture) seedOpenCensusReceipt(row syncDOpenRetained, status, reason string, ordinal int, site string) {
	f.t.Helper()
	record := f.codecRecordWithOrigin(site, row.op, status, reason, bytes.Repeat([]byte{0xcc}, 32), nil, row.origin)
	f.exec(site+": census receipt verifier insert failed", `INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		VALUES ($1,'fixture-issuer','fixture-stream','fixture-key',decode(repeat('55',32),'hex'),'2026-01-01') ON CONFLICT DO NOTHING`, f.account)
	f.exec(site+": census terminal receipt insert failed", `INSERT INTO sync_receipts(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,acceptance_ordinal,
		comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,canonical_body,signed_bytes,settled_at,retain_until)
		SELECT account_id,operation_id,original_lifecycle_epoch,original_restore_marker,original_capture_epoch,
		original_installation,original_replica,original_write_lineage,original_sequence,
		'fixture-issuer',0,decode($7,'hex'),'fixture-stream','{"epoch":"0","scope":"account"}',$10,comparison_key_id,input_commitment,
		$3,$4,$5,'fixture-key',$6,$8,$9::timestamptz,$9::timestamptz+interval '37 days'
		FROM sync_operations WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, row.op, status, reason,
		record.causal, record.BodyBytes(), syncDMarker, record.SignatureBytes(), syncDStoredTime, ordinal)
}

// syncDOpenCensusReceiptCollision seeds a refused competitor at the opening's
// exact origin coordinates and an accepted, applied receipt that belongs to
// another row: another account's receipt of the competitor's operation, or
// this account's receipt of an operation at other coordinates. Neither makes
// the competitor an applied occupant, so the capsule records no collision.
func syncDOpenCensusReceiptCollision(f syncDBindingFixture, name string) {
	in := f.openInput("inbound")
	competitor := newSyncDOpenRetained(in, syncDPeerOp)
	competitor.state, competitor.selfRef = "terminal", true
	f.seedOpenRetained(competitor, "opening census refused origin competitor")
	f.seedOpenCensusReceipt(competitor, "rejected", "invalid_envelope", 1, "opening census refused origin competitor")
	site, failure := "opening census refused competitor beside another account's applied receipt",
		"opening census counted another account's applied receipt as an origin collision"
	if name == "CollisionForeignReceipt" {
		peer := f.peer("opening census applied receipt of another account")
		peer.seedOpenRetained(competitor, "opening census applied receipt of another account")
		peer.seedOpenCensusReceipt(competitor, "accepted", "applied", 1, "opening census applied receipt of another account")
	} else {
		other := newSyncDOpenRetained(in, syncDOpenShapeOtherID)
		other.origin["original_sequence"] = "50"
		other.state, other.selfRef = "terminal", true
		f.seedOpenRetained(other, "opening census applied operation at other coordinates")
		f.seedOpenCensusReceipt(other, "accepted", "applied", 2, "opening census applied operation at other coordinates")
		site, failure = "opening census refused competitor beside an applied operation at other coordinates",
			"opening census counted another operation's applied receipt as an origin collision"
	}
	got := f.openAccepted(in, site)
	f.assertOpenProjection(got, "absent", nil, 0, site)
	capsule := f.openCapsule(in, got, site)
	syncDAssert(f.t, capsule["collision"] == false, failure)
}

// syncDOpenCensusRowLocks commits the seed, opens on one backend and probes
// the rows the opening share-locks from another backend without waiting: the
// account, the capture state and the inspect right are locked, the original
// writer right of an inbound opening is not.
func syncDOpenCensusRowLocks(f syncDBindingFixture) {
	syncDAssert(f.t, f.tx.Commit() == nil, "opening census row-lock seed did not commit")
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	opener, err := f.db.BeginTx(ctx, nil)
	syncDAssert(f.t, err == nil, "opening census row-lock opener transaction did not begin")
	defer func() { _ = opener.Rollback() }()
	f.tx = opener
	f.openAccepted(f.openInput("inbound"), "opening census row-lock opening")
	probes := []struct {
		statement, failure string
		locked             bool
	}{
		{`SELECT 1 FROM sync_writer_capabilities WHERE account_id=$1 AND principal=session_user
			AND capability='preferences.d.inspect' FOR NO KEY UPDATE NOWAIT`, "opening census inspect right was not share-locked by the opening", true},
		{`SELECT 1 FROM sync_writer_capabilities WHERE account_id=$1 AND principal=session_user
			AND capability='preferences.put' FOR NO KEY UPDATE NOWAIT`, "opening census inbound opening locked the original writer right", false},
		{`SELECT 1 FROM accounts WHERE id=$1 FOR NO KEY UPDATE NOWAIT`, "opening census account row was not share-locked by the opening", true},
		{`SELECT 1 FROM sync_capture WHERE account_id=$1 FOR NO KEY UPDATE NOWAIT`, "opening census capture row was not share-locked by the opening", true},
	}
	for _, probe := range probes {
		var one int
		err := f.db.QueryRowContext(ctx, probe.statement, f.account).Scan(&one)
		syncDAssert(f.t, (probe.locked && syncTestSQLState(err) == "55P03") || (!probe.locked && err == nil && one == 1), probe.failure)
	}
}

var errSyncDOpenCensusDriver = errors.New("opening census connection has the wrong driver")

// syncDOpenCensusStringsOff holds the timestamp grammar's dot (A45, n2). A
// PL/pgSQL expression is parsed when a backend first runs it, under that
// session's standard_conforming_strings, and the plan is kept for the life of
// the backend. So the leaf opens a new pool, whose first connection is a backend
// that has never run sync_d_open, and turns the setting off before the first
// call. With the dot written as a backslash escape, that parse reads it as any
// character; written as a bracket expression it stays a literal dot.
func syncDOpenCensusStringsOff(f syncDBindingFixture) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	conn, err := f.db.Conn(ctx)
	syncDAssert(f.t, err == nil, "opening census strings-off configuration connection unavailable")
	var config *pgx.ConnConfig
	err = conn.Raw(func(driverConn any) error {
		pgxConn, ok := driverConn.(*stdlib.Conn)
		if !ok {
			return errSyncDOpenCensusDriver
		}
		config = pgxConn.Conn().Config()
		return nil
	})
	_ = conn.Close()
	syncDAssert(f.t, err == nil && config != nil, "opening census strings-off connection configuration unavailable")
	fresh := stdlib.OpenDB(*config)
	defer func() { _ = fresh.Close() }()
	fresh.SetMaxOpenConns(1)
	tx, err := fresh.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(f.t, err == nil, "opening census strings-off transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	account := f.account + ".fresh"
	g := syncDBindingFixture{t: f.t, tx: tx, db: fresh, account: account, realm: account + ".realm", agent: account + ".agent"}
	// The seed runs first, so only sync_d_open and what it calls are parsed
	// with the setting off.
	syncDSeed(f.t, tx, "opening census strings-off", g.account, g.realm, g.agent, "")
	g.exec("opening census strings-off setting failed", "SET LOCAL standard_conforming_strings = off")
	var setting string
	var freshPID, leafPID int
	err = tx.QueryRowContext(ctx, "SELECT current_setting('standard_conforming_strings'), pg_backend_pid()").Scan(&setting, &freshPID)
	syncDAssert(f.t, err == nil && setting == "off", "opening census strings-off session did not turn the setting off")
	err = f.tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&leafPID)
	syncDAssert(f.t, err == nil && leafPID != freshPID, "opening census strings-off session reused the leaf's backend")
	in := g.openInput("inbound")
	in.action()["occurred_at"] = "2026-01-01T00:00:00X000000000Z"
	g.openRefused(in, "D0003", "opening census strings-off character in place of the timestamp dot")
	g.controlCount(0, "opening census strings-off character in place of the timestamp dot left a control row")
	in.action()["occurred_at"] = "2026-01-01T00:00:00.000000000Z"
	got := g.openAccepted(in, "opening census strings-off valid timestamp")
	g.assertOpenProjection(got, "absent", nil, 0, "opening census strings-off valid timestamp")
	g.assertOpenCapsule(in, got, false, "opening census strings-off valid timestamp capsule")
}
