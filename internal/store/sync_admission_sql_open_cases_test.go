package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type syncDOpenRetained struct {
	op, state, kind, label string
	origin                 syncDOpenObject
	selfRef                bool
}

func newSyncDOpenRetained(in syncDOpenInput, op string) syncDOpenRetained {
	row := syncDOpenRetained{op: op, state: "admitted", kind: "preferences.put", label: "fixture-comparison", origin: make(syncDOpenObject)}
	for key, val := range in.incoming {
		row.origin[key] = val
	}
	return row
}

func (f syncDBindingFixture) seedOpenRetained(row syncDOpenRetained, site string) {
	f.t.Helper()
	var ref any
	if row.selfRef {
		ref = row.op
	}
	f.exec(site+": retained operation insert failed", `INSERT INTO sync_operations(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		operation_kind,envelope_version,schema_version,protocol_version,comparison_key_id,input_commitment,admission_state,receipt_ref)
		VALUES ($1,decode($2,'hex'),$3::text::bigint,decode($4,'hex'),$5::text::bigint,$6,$7,$8,$9::text::bigint,$10,
		1,1,1,$11,decode(repeat('cc',32),'hex'),$12,decode($13,'hex'))`,
		f.account, row.op, row.origin["original_lifecycle_epoch"], row.origin["original_restore_marker"],
		row.origin["original_capture_epoch"], row.origin["original_installation"], row.origin["original_replica"],
		row.origin["original_write_lineage"], row.origin["original_sequence"], row.kind, row.label, row.state, ref)
}

func (f syncDBindingFixture) seedOpenReceipt(row syncDOpenRetained, status, reason, site string) {
	f.t.Helper()
	record := f.codecRecordWithOrigin(site, row.op, status, reason, bytes.Repeat([]byte{0xcc}, 32), nil, row.origin)
	f.exec(site+": receipt verifier insert failed", `INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		VALUES ($1,'fixture-issuer','fixture-stream','fixture-key',decode(repeat('55',32),'hex'),'2026-01-01')`, f.account)
	f.exec(site+": terminal receipt insert failed", `INSERT INTO sync_receipts(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,acceptance_ordinal,
		comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,canonical_body,signed_bytes,settled_at,retain_until)
		SELECT account_id,operation_id,original_lifecycle_epoch,original_restore_marker,original_capture_epoch,
		original_installation,original_replica,original_write_lineage,original_sequence,
		'fixture-issuer',0,decode($7,'hex'),'fixture-stream','{"epoch":"0","scope":"account"}',1,comparison_key_id,input_commitment,
		$3,$4,$5,'fixture-key',$6,$8,$9::timestamptz,$9::timestamptz+interval '37 days'
		FROM sync_operations WHERE account_id=$1 AND operation_id=decode($2,'hex')`, f.account, row.op, status, reason,
		record.causal, record.BodyBytes(), syncDMarker, record.SignatureBytes(), syncDStoredTime)
}

func (f syncDBindingFixture) addForeignOpenIncarnation(site string) {
	f.t.Helper()
	f.exec(site+": foreign incarnation fixture insert failed", `INSERT INTO sync_incarnations
		(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
		VALUES ($1,0,decode($2,'hex'),decode(repeat('56',16),'hex'),decode(repeat('65',16),'hex'),'fixture','installed')`,
		f.account, syncDOpenTarget)
}

func (f syncDBindingFixture) dropOpenStateReferenceCheck() {
	f.t.Helper()
	var constraint string
	err := f.tx.QueryRowContext(context.Background(), `SELECT conname FROM pg_constraint
		WHERE conrelid='sync_operations'::regclass AND contype='c' AND pg_get_constraintdef(oid) LIKE '%admission_state%receipt_ref%'`).Scan(&constraint)
	syncDAssert(f.t, err == nil, "index contradiction fixture consistency CHECK missing")
	f.exec("index contradiction fixture could not drop the consistency CHECK",
		"ALTER TABLE sync_operations DROP CONSTRAINT "+pgx.Identifier{constraint}.Sanitize())
}

func syncDOpenInboundLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("inbound")
	if name == "InboundAbsent" {
		got := f.openAccepted(in, "unused inbound operation")
		f.assertOpenProjection(got, "absent", nil, 0, "unused inbound operation")
		f.assertOpenCapsule(in, got, false, "unused inbound capsule")
		return ""
	}
	return syncDOpenIndexLeaves(f, name)
}

func syncDOpenIndexLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("inbound")
	row := newSyncDOpenRetained(in, syncDOp)
	row.origin["original_sequence"] = "79"
	disposition := "terminal"
	switch name {
	case "InboundLegacy":
		row.label, disposition = "local-capture-v1", "legacy"
	case "InboundSourceOnly":
		disposition = "source_only"
	case "InboundTerminal":
		row.state, row.selfRef = "terminal", true
	case "ContradictoryNarrow":
		row.state, row.selfRef = "terminal", true
	case "InconsistentStateReference":
		f.dropOpenStateReferenceCheck()
		row.selfRef = true
	case "StagedClassifiedTerminal":
		row.state = "staged"
	case "WrongKindClassifiedTerminal":
		row.kind = "fixture.alternate"
	}
	if name == "ContradictoryNarrow" || name == "InconsistentStateReference" {
		f.addForeignOpenIncarnation("retained abnormal index")
		row.origin["original_restore_marker"] = syncDOpenTarget
		row.origin["original_installation"] = "foreign-installation"
	}
	f.seedOpenRetained(row, "retained inbound index")
	if name == "InboundTerminal" {
		f.seedOpenReceipt(row, "accepted", "applied", "terminal inbound index")
	}
	if name == "ContradictoryNarrow" || name == "InconsistentStateReference" {
		var count int
		err := f.tx.QueryRowContext(context.Background(), "SELECT count(*) FROM sync_receipts WHERE account_id=$1", f.account).Scan(&count)
		syncDAssert(f.t, err == nil && count == 0, "abnormal retained index fixture unexpectedly has a receipt")
	}
	got := f.openAccepted(in, "retained inbound operation")
	f.assertOpenProjection(got, disposition, row.origin, 0, "retained inbound operation")
	f.assertOpenCapsule(in, got, false, "retained inbound capsule")
	return ""
}

func syncDOpenMalformedLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("inbound")
	switch name {
	case "NoBasis":
		in.expected["submitted_generation"], in.expected["basis"] = nil, nil
	case "KnownGeneration":
		in.expected["basis"] = nil
	case "DeletedPriorPlaceholder":
		// Preserve the independent subject and generation across serialization,
		// then discard the placeholder basis for the SQL projection.
		raw, err := json.Marshal(in.expected)
		syncDAssert(f.t, err == nil, "deleted-prior placeholder projection did not serialize")
		var projected syncDOpenObject
		syncDAssert(f.t, json.Unmarshal(raw, &projected) == nil, "deleted-prior placeholder projection did not decode")
		projected["basis"] = nil
		in.expected = projected
	case "MissingBasisKey":
		delete(in.expected, "basis")
		f.openRefused(in, "D0003", "missing basis key")
		f.controlCount(0, "missing basis key left a control row")
		return ""
	case "NullExpected":
		in.expected = nil
		f.openRefused(in, "D0003", "SQL null expected object")
		f.controlCount(0, "SQL null expected object left a control row")
		return ""
	}
	got := f.openAccepted(in, "independent subject without basis")
	f.assertOpenProjection(got, "absent", nil, 0, "independent subject without basis")
	f.assertOpenCapsule(in, got, false, "capsule of independently supplied null basis")
	return ""
}

func syncDOpenGenerationLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("inbound")
	switch name {
	case "Mismatch":
		in.expected["submitted_generation"] = syncDOpenTarget
		f.openRefused(in, "D0003", "submitted generation contradicts its basis")
		f.controlCount(0, "mismatched submitted generation left a control row")
		return ""
	case "ZeroSequence":
		in.sequence("0")
	}
	got := f.openAccepted(in, "inbound independent generations")
	f.assertOpenProjection(got, "absent", nil, 0, "inbound independent generations")
	f.assertOpenCapsule(in, got, false, "independent-generation capsule")
	if name == "ZeroSequence" {
		f.assertOpenAdvisory(got.pid, "origin", in, "0", true, "explicit inbound zero did not lock the zero origin key")
	}
	return ""
}

func syncDOpenSourceLeaves(f syncDBindingFixture, name string) string {
	in := f.openInput("source")
	switch name {
	case "AlreadyUsed", "AlreadyUsedLegacy":
		row := newSyncDOpenRetained(in, syncDOp)
		if name == "AlreadyUsedLegacy" {
			row.label = "local-capture-v1"
		}
		f.seedOpenRetained(row, "already used source operation")
		f.openRejectedTopLevel(in.args(), "D0001", "source reusing an indexed operation")
		return ""
	case "DeniedOriginalGrant":
		f.capability("preferences.put")
		f.openRejectedTopLevel(in.args(), "D0001", "source without the original capability")
		return ""
	case "JsonNullIssuer":
		args := in.args()
		args[7] = "null"
		f.openRefusedArgs(args, "D0003", "source first open with a JSON-null issuer")
		f.controlCount(0, "JSON-null source issuer left a control row")
		return ""
	}
	var frontier sql.NullInt64
	if name == "Present" {
		frontier = sql.NullInt64{Int64: 7, Valid: true}
	}
	if name == "Overflow" {
		frontier = sql.NullInt64{Int64: 9223372036854775807, Valid: true}
	}
	if frontier.Valid {
		f.exec("source candidate fixture frontier insert failed", "INSERT INTO sync_finalized_counter VALUES ($1,1,$2)", f.account, frontier.Int64)
	}
	if name == "Overflow" {
		f.openRefused(in, "D0003", "source candidate overflow")
		f.controlCount(0, "source candidate overflow left a control row")
	} else {
		got := f.openAccepted(in, "source frontier opening")
		f.assertOpenProjection(got, "source", nil, frontier.Int64+1, "source frontier opening")
		f.assertOpenCapsule(in, got, false, "source frontier capsule")
	}
	var after sql.NullInt64
	err := f.tx.QueryRowContext(context.Background(), `SELECT
		(SELECT last_finalized FROM sync_finalized_counter WHERE account_id=$1 AND capture_epoch=1)`, f.account).Scan(&after)
	syncDAssert(f.t, err == nil && after == frontier, "opening changed the source frontier")
	return ""
}

func syncDOpenShapeLeaves(f syncDBindingFixture, name string) string {
	mode := "inbound"
	if strings.HasPrefix(name, "Source") {
		mode = "source"
	}
	in := f.openInput(mode)
	switch name {
	case "WrongBinding":
		peer := f.peer("alternate open shape")
		f.openAccepted(in, "initial account binding before alternate")
		alternate := newSyncDOpenInput(peer.account, peer.realm, peer.agent, syncDPeerOp, "inbound")
		f.openRefused(alternate, "D0001", "valid but alternate account and operation binding")
		f.controlCount(1, "alternate account and operation damaged the existing binding")
		return ""
	case "Isolation":
		syncDAssert(f.t, f.tx.Commit() == nil, "repeatable-read fixture commit failed")
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		tx, err := f.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		syncDAssert(f.t, err == nil, "repeatable-read fixture transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f.tx = tx
		f.openRejectedTopLevel(in.args(), "D0001", "otherwise healthy opening at repeatable read")
		return ""
	case "OpenDeniedOverShape":
		f.capability("preferences.d.inspect")
		in.expected["extra"] = true
		f.openRejectedTopLevel(in.args(), "D0001", "opening without live inspect and with malformed input")
		return ""
	case "SourceUnsupportedKind":
		in.expected["kind"] = "fixture.alternate"
		f.openRejectedTopLevel(in.args(), "D0001", "well-shaped unsupported source kind")
		return ""
	case "InboundExtra", "SourceExtra":
		in.expected["extra"] = true
	case "SourceMissingActor":
		delete(in.expected, "actor")
	case "InboundMissingIssuer":
		in.issuer = nil
	case "MarkerWidth":
		in.incoming["original_restore_marker"] = "01"
	case "EpochRange":
		in.incoming["original_lifecycle_epoch"] = "9007199254740992"
	case "CounterSyntax":
		in.sequence("09")
	case "CrossedSubjectOperation":
		in.subjectContext()["operation_id"] = syncDPeerOp
	case "ActionOperation":
		in.action()["action_id"] = syncDPeerOp
	case "ActionKind":
		in.action()["kind"] = "fixture.alternate"
	case "ActorAgent":
		in.actor()["agent_id"] = "fixture-other-agent"
	case "Timestamp":
		in.action()["occurred_at"] = "2026-02-31T00:00:00.000000000Z"
	case "IssuerAuthority":
		in.issuer["issuer_authority_epoch"] = `{"epoch":"00","scope":"account"}`
	case "SourceActorKind":
		in.actor()["principal_kind"] = "other"
	case "SourceSequence":
		in.sequence("1")
	}
	f.openRefused(in, "D0003", "malformed "+name+" opening")
	f.controlCount(0, "malformed "+name+" opening left a control row")
	return ""
}

func syncDOpenPreferenceDispatch(f syncDBindingFixture, _ string) string {
	in := f.openInput("inbound")
	got := f.openAccepted(in, "supported inventory opening")
	f.assertOpenProjection(got, "absent", nil, 0, "supported inventory opening")
	syncDAssert(f.t, f.tx.Commit() == nil, "supported preference dispatch transaction did not commit")
	tx, err := f.db.BeginTx(context.Background(), nil)
	syncDAssert(f.t, err == nil, "unsupported preference dispatch fixture transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	f.tx = tx
	in.subject()["family"], in.subject()["kind"] = "other", "other.put"
	in.action()["kind"] = "other.put"
	f.openRejectedTopLevel(in.args(), "D0001", "well-shaped inventory dispatch outside preferences")
	return ""
}

func syncDOpenInventoryLeaf(t *testing.T) {
	t.Helper()
	db, schema := newSyncDAdmissionFixture(t)
	loadSyncDAdmissionDraft(t, db, schema, false)
	tx, err := db.BeginTx(context.Background(), nil)
	syncDAssert(t, err == nil, "inventory dispatch fixture transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: "open.inventory", realm: "open.inventory.realm", agent: "open.inventory.agent"}
	syncDSeed(t, tx, "inventory dispatch fixture", f.account, f.realm, f.agent, "")
	syncDOpenPreferenceDispatch(f, "SQL")
}
