package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

const (
	syncDPrincipalOpenOtherOp = "12121212121212121212121212121212"
	syncDPrincipalOpenUsedOp  = "34343434343434343434343434343434"
)

type syncDPrincipalOpenFixture struct {
	ctx                          context.Context
	schema                       string
	owner, inbound, source, peer *sql.Conn
	writer                       *sql.DB
	inboundRole, sourceRole      string
	inboundInput, sourceInput    syncDOpenInput
}

type syncDPrincipalOpenRow struct {
	xid         int64
	pid         int
	disposition string
	original    sql.NullString
	candidate   sql.NullInt64
}

type syncDPrincipalOpenQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (f syncDPrincipalOpenFixture) query(conn syncDPrincipalOpenQueryer, input syncDOpenInput) (syncDPrincipalOpenRow, error) {
	query := "SELECT physical_tx, backend_pid, disposition, original::text, candidate_sequence FROM " +
		f.schema + ".sync_d_open($1,decode($2,'hex'),$3,$4,$5,$6::jsonb,$7::jsonb,$8::jsonb)"
	rows, err := conn.QueryContext(f.ctx, query, input.args()...)
	if err != nil {
		return syncDPrincipalOpenRow{}, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return syncDPrincipalOpenRow{}, err
		}
		return syncDPrincipalOpenRow{}, sql.ErrNoRows
	}
	var row syncDPrincipalOpenRow
	if err := rows.Scan(&row.xid, &row.pid, &row.disposition, &row.original, &row.candidate); err != nil {
		return row, err
	}
	if rows.Next() {
		return row, errSyncDPrincipalOpenMultipleRows
	}
	return row, rows.Err()
}

var errSyncDPrincipalOpenMultipleRows = errors.New("protected opening returned multiple rows")

func (f syncDPrincipalOpenFixture) refused(t *testing.T, conn syncDPrincipalOpenQueryer, input syncDOpenInput, state, failure string) {
	t.Helper()
	row, err := f.query(conn, input)
	syncDAssert(t, syncTestSQLState(err) == state && row == (syncDPrincipalOpenRow{}), failure)
}

func (f syncDPrincipalOpenFixture) healthy(t *testing.T, tx *sql.Tx, input syncDOpenInput, candidate int64, failure string) syncDPrincipalOpenRow {
	t.Helper()
	row, err := f.query(tx, input)
	want := syncDPrincipalOpenRow{disposition: "absent"}
	if candidate > 0 {
		want.disposition = "source"
		want.candidate = sql.NullInt64{Int64: candidate, Valid: true}
	}
	physical := tx.QueryRowContext(f.ctx, "SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&want.xid, &want.pid)
	syncDAssert(t, err == nil && physical == nil && want.xid > 0 && want.pid > 0 && row == want, failure)
	return row
}

func (f syncDPrincipalOpenFixture) seed(t *testing.T, tx *sql.Tx) {
	t.Helper()
	syncDExec(t, tx, "bind sql inbound-only capability fixture seed failed", `DELETE FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=$2 AND capability IN ('preferences.put', 'preferences.d.source')`,
		f.inboundInput.account, f.inboundRole)
	syncDExec(t, tx, "bind sql source-only capability fixture seed failed", `DELETE FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=$2 AND capability NOT IN ('preferences.put', 'preferences.d.source')`,
		f.sourceInput.account, f.sourceRole)
	syncDExec(t, tx, "bind sql same-target original writer fixture seed failed", `INSERT INTO sync_writer_capabilities
		(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
		SELECT account_id,$2,'preferences.put',coverage_manifest_version,0,true,capture_epoch
		FROM sync_capture WHERE account_id=$1`, f.inboundInput.account, f.sourceRole)
	// Model the existing callable permission of a source writer before taking
	// the predecessor ACL census. No draft callable includes this privilege.
	syncDExec(t, tx, "bind sql source v3 callable fixture grant failed", "GRANT EXECUTE ON FUNCTION "+
		f.schema+".sync_admit(text,text,text) TO "+pgx.Identifier{f.sourceRole}.Sanitize())
	syncDExec(t, tx, "bind sql source counter fixture seed failed", `INSERT INTO sync_finalized_counter
		(account_id,capture_epoch,last_finalized) VALUES ($1,1,17)`, f.sourceInput.account)
	sourceFixture := syncDBindingFixture{t: t, tx: tx, account: f.sourceInput.account}
	sourceFixture.operation("restricted source retained operation fixture seed failed", syncDPrincipalOpenUsedOp, "admitted", 71)
	inboundFixture := syncDBindingFixture{t: t, tx: tx, account: f.inboundInput.account}
	inboundFixture.operation("restricted inbound retained operation fixture seed failed", syncDPrincipalOpenUsedOp, "admitted", 71)
}

func (f syncDPrincipalOpenFixture) postimage(t *testing.T, failure string) string {
	t.Helper()
	postimage, err := syncDPrincipalPostimage(f.owner)
	syncDAssert(t, err == nil, failure)
	return postimage
}

func (f syncDPrincipalOpenFixture) unchanged(t *testing.T, before, failure string) {
	t.Helper()
	postimage, err := syncDPrincipalPostimage(f.owner)
	syncDAssert(t, err == nil && postimage == before, failure)
}

func (f syncDPrincipalOpenFixture) bind(t *testing.T, tx *sql.Tx, input syncDOpenInput, opened syncDPrincipalOpenRow) syncDBindingFixture {
	return syncDBindingFixture{t: t, tx: tx, account: input.account, realm: input.realm, agent: input.agent, xid: opened.xid, pid: opened.pid}
}

func (f syncDPrincipalOpenFixture) begin(t *testing.T, conn *sql.Conn, failure string) *sql.Tx {
	t.Helper()
	tx, err := conn.BeginTx(f.ctx, nil)
	syncDAssert(t, err == nil, failure)
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func (f syncDPrincipalOpenFixture) rollbackProbe(t *testing.T, tx *sql.Tx, check func()) {
	t.Helper()
	syncDExec(t, tx, "bind sql protected open probe savepoint failed", "SAVEPOINT sync_d_open_probe")
	check()
	syncDExec(t, tx, "bind sql protected open probe rollback to savepoint failed", "ROLLBACK TO SAVEPOINT sync_d_open_probe")
	syncDExec(t, tx, "bind sql protected open probe release savepoint failed", "RELEASE SAVEPOINT sync_d_open_probe")
}

func (f syncDPrincipalOpenFixture) preflight(t *testing.T, conn syncDAdmissionQueryer, input syncDOpenInput, state, failure string) {
	t.Helper()
	var projected int
	err := conn.QueryRowContext(f.ctx, "SELECT 1 FROM "+f.schema+".sync_d_preflight($1,decode($2,'hex'),$3,$4,$5)",
		input.account, input.op, input.mode, input.realm, input.agent).Scan(&projected)
	if state == "" {
		syncDAssert(t, err == nil && projected == 1, failure)
	} else {
		syncDAssert(t, syncTestSQLState(err) == state && projected == 0, failure)
	}
}

func (f syncDPrincipalOpenFixture) privateControl(t *testing.T, require bool) {
	t.Helper()
	before := f.postimage(t, "bind sql real-open private helper preimage lookup failed")
	restricted := f.begin(t, f.inbound, "bind sql restricted real-open helper transaction did not begin")
	header := f.healthy(t, restricted, f.inboundInput, 0, "bind sql restricted real-open helper opening returned wrong header")
	f.rollbackProbe(t, restricted, func() {
		if require {
			control := f.bind(t, restricted, f.inboundInput, header)
			err := control.required(f.inboundInput.op, header.xid, header.pid, "preferences.d.inspect").Scan(new(string))
			syncDAssert(t, syncTestSQLState(err) == "42501", "bind sql restricted real-open private require accepted an exact header")
		} else {
			_, err := restricted.ExecContext(f.ctx, "SELECT "+f.schema+".sync_d_binding_end_fn()")
			syncDAssert(t, syncTestSQLState(err) == "42501", "bind sql restricted real-open cleanup trigger direct execute was not denied")
		}
	})
	syncDAssert(t, restricted.Commit() == nil, "bind sql restricted real-open helper control did not commit")
	tx := f.begin(t, f.owner, "bind sql owner real-open helper control did not begin")
	opened := f.healthy(t, tx, f.inboundInput, 0, "bind sql owner real-open helper control returned wrong row")
	control := f.bind(t, tx, f.inboundInput, opened)
	control.controlCount(1, "owner helper control saw the wrong number of real capsules")
	if require {
		control.phase("initial", "preferences.d.inspect", "owner helper control after real open")
	}
	syncDAssert(t, tx.Commit() == nil, "bind sql owner real-open helper control did not commit")
	f.unchanged(t, before, "bind sql private helper real-open controls persisted state")
}

func (f syncDPrincipalOpenFixture) leaves(run func(string, func(*testing.T))) {
	run("AuthorizedOpen/Inbound", f.authorizedInbound)
	run("AuthorizedOpen/Repeat", f.authorizedRepeat)
	run("AuthorizedOpen/Rollback", f.authorizedRollback)
	run("SourceOnly/Open", f.sourceOpen)
	run("SourceOnly/NoInspect", f.sourceNoInspect)
	run("SourceOnly/UsedID", f.sourceUsedID)
	run("SourceOnly/OriginalWriterUnderD", f.sourceOriginalWriterUnderD)
	run("ForeignAccount/SecondOpenOtherOperation", f.secondOpenOtherOperation)
	run("ForeignAccount/SameAccountOtherOperation", f.sameAccountOtherOperation)
	run("ForeignAccount/AfterImmediate", f.afterImmediate)
	run("StaleTransaction", f.staleTransaction)
	run("WrongBackend", f.wrongBackend)
	run("RevokedCapability/EnabledPredicate", f.revokedEnabled)
	run("RevokedCapability/OriginalCapability", f.revokedOriginal)
	run("RevokedCapability/AfterLastRequire", f.revokedAfterLastRequire)
	run("TempShadow/Proconfig", f.tempShadow)
	run("DirectEvidenceInsert/Insert", f.directEvidenceInsert)
	run("DirectEvidenceInsert/Update", f.directEvidenceUpdate)
	run("DirectEvidenceInsert/Delete", f.directEvidenceDelete)
	run("DirectEvidenceInsert/Copy", f.directEvidenceCopy)
	run("OtherKind/SQLDispatch", f.otherKind)
	run("PrivateHelper/RequireAfterOpen", func(t *testing.T) { f.privateControl(t, true) })
	run("PrivateHelper/TriggerAfterOpen", func(t *testing.T) { f.privateControl(t, false) })
}

func (f syncDPrincipalOpenFixture) authorizedInbound(t *testing.T) {
	before := f.postimage(t, "bind sql authorized inbound preimage lookup failed")
	tx := f.begin(t, f.inbound, "bind sql authorized inbound transaction did not begin")
	f.healthy(t, tx, f.inboundInput, 0, "bind sql authorized inbound open returned wrong header")
	syncDAssert(t, tx.Commit() == nil, "bind sql authorized inbound clean commit failed")
	f.unchanged(t, before, "bind sql authorized inbound clean commit persisted state")
}

func (f syncDPrincipalOpenFixture) authorizedRepeat(t *testing.T) {
	before := f.postimage(t, "bind sql repeated inbound preimage lookup failed")
	tx := f.begin(t, f.inbound, "bind sql repeated inbound transaction did not begin")
	row := f.healthy(t, tx, f.inboundInput, 0, "bind sql repeated inbound initial header differs")
	repeated, err := f.query(tx, f.inboundInput)
	syncDAssert(t, err == nil && repeated == row, "bind sql same transaction repeat changed the five column header")
	syncDAssert(t, tx.Commit() == nil, "bind sql repeated inbound clean commit failed")
	// An independent session cannot read D's uncommitted row. The paired
	// owner transaction verifies the same first-open and reentry row count.
	control := f.begin(t, f.owner, "bind sql repeated inbound owner control did not begin")
	ownerRow := f.healthy(t, control, f.inboundInput, 0, "bind sql repeated inbound owner initial header differs")
	checked, err := f.query(control, f.inboundInput)
	syncDAssert(t, err == nil && checked == ownerRow, "bind sql repeated inbound owner header differs")
	f.bind(t, control, f.inboundInput, ownerRow).controlCount(1, "repeat did not retain exactly one uncommitted capsule")
	syncDAssert(t, control.Commit() == nil, "bind sql repeated inbound owner clean commit failed")
	f.unchanged(t, before, "bind sql repeated inbound clean commits persisted state")
}

func (f syncDPrincipalOpenFixture) authorizedRollback(t *testing.T) {
	before := f.postimage(t, "bind sql authorized rollback preimage lookup failed")
	tx := f.begin(t, f.inbound, "bind sql authorized rollback transaction did not begin")
	first := f.healthy(t, tx, f.inboundInput, 0, "bind sql authorized rollback open returned wrong header")
	f.unchanged(t, before, "bind sql owner observed uncommitted inbound state")
	syncDAssert(t, tx.Rollback() == nil, "bind sql authorized open rollback failed")
	f.unchanged(t, before, "bind sql authorized rollback persisted state")
	next := f.begin(t, f.inbound, "bind sql authorized rollback successor transaction did not begin")
	nextRow := f.healthy(t, next, f.inboundInput, 0, "bind sql authorized rollback successor open returned wrong header")
	syncDAssert(t, nextRow.pid == first.pid && nextRow.xid != first.xid, "bind sql authorized rollback successor reused the first transaction header")
	syncDAssert(t, next.Rollback() == nil, "bind sql authorized rollback successor transaction failed")
	f.unchanged(t, before, "bind sql authorized rollback successor persisted state")
}

func (f syncDPrincipalOpenFixture) sourceCandidate(t *testing.T, failure string) int64 {
	t.Helper()
	var frontier int64
	err := f.owner.QueryRowContext(f.ctx, "SELECT last_finalized FROM sync_finalized_counter WHERE account_id=$1 AND capture_epoch=1",
		f.sourceInput.account).Scan(&frontier)
	syncDAssert(t, err == nil && frontier == 17, failure)
	return frontier + 1
}

func (f syncDPrincipalOpenFixture) sourceOpen(t *testing.T) {
	before := f.postimage(t, "bind sql source-only open preimage lookup failed")
	candidate := f.sourceCandidate(t, "bind sql source-only prior counter lookup failed")
	tx := f.begin(t, f.source, "bind sql source-only open transaction did not begin")
	f.healthy(t, tx, f.sourceInput, candidate, "bind sql source-only open returned wrong header or candidate")
	syncDAssert(t, tx.Commit() == nil, "bind sql source-only open clean commit failed")
	f.unchanged(t, before, "bind sql source-only clean commit advanced durable state")
}

func (f syncDPrincipalOpenFixture) sourceNoInspect(t *testing.T) {
	before := f.postimage(t, "bind sql source-only no-inspect preimage lookup failed")
	candidate := f.sourceCandidate(t, "bind sql source-only no-inspect control counter lookup failed")
	control := f.begin(t, f.source, "bind sql source-only no-inspect control did not begin")
	f.healthy(t, control, f.sourceInput, candidate, "bind sql source-only no-inspect source control failed")
	syncDAssert(t, control.Rollback() == nil, "bind sql source-only no-inspect control rollback failed")
	b := f.sourceInput
	inbound := newSyncDOpenInput(b.account, b.realm, b.agent, b.op, "inbound")
	f.preflight(t, f.source, inbound, "D0001", "bind sql source-only inbound preflight exposed inspect")
	f.refused(t, f.source, inbound, "D0001", "bind sql source-only inbound open exposed inspect")
	f.unchanged(t, before, "bind sql source-only inbound refusals persisted state")
}

func (f syncDPrincipalOpenFixture) sourceUsedID(t *testing.T) {
	before := f.postimage(t, "bind sql used source operation preimage lookup failed")
	b := f.sourceInput
	used := newSyncDOpenInput(b.account, b.realm, b.agent, syncDPrincipalOpenUsedOp, "source")
	f.refused(t, f.source, used, "D0001", "bind sql source open disclosed a retained operation")
	candidate := f.sourceCandidate(t, "bind sql used source operation control counter lookup failed")
	tx := f.begin(t, f.source, "bind sql used source operation control did not begin")
	f.healthy(t, tx, f.sourceInput, candidate, "bind sql unused source operation control could not open")
	syncDAssert(t, tx.Rollback() == nil, "bind sql used source operation control rollback failed")
	f.unchanged(t, before, "bind sql used source operation refusal persisted state")
}

func (f syncDPrincipalOpenFixture) sourceOriginalWriterUnderD(t *testing.T) {
	before := f.postimage(t, "bind sql original writer split preimage lookup failed")
	var allowedD, allowedA bool
	err := f.owner.QueryRowContext(f.ctx, `SELECT has_function_privilege($1::name,$3::text,'EXECUTE'),
		has_function_privilege($2::name,$3::text,'EXECUTE')`,
		f.inboundRole, f.sourceRole, f.schema+".sync_admit(text,text,text)").Scan(&allowedD, &allowedA)
	syncDAssert(t, err == nil && !allowedD && allowedA, "bind sql original writer split effective execute differs")
	tx := f.begin(t, f.inbound, "bind sql original writer split inbound transaction did not begin")
	f.healthy(t, tx, f.inboundInput, 0, "bind sql original writer split could not open inbound")
	f.rollbackProbe(t, tx, func() {
		_, err := tx.ExecContext(f.ctx, "SELECT sync_admit($1,$2,'preferences.put')", f.inboundInput.account, f.inboundRole)
		syncDAssert(t, syncTestSQLState(err) == "42501", "bind sql inbound protected opening allowed legacy original admission")
	})
	syncDAssert(t, tx.Rollback() == nil, "bind sql original writer split inbound rollback failed")
	source := f.begin(t, f.source, "bind sql original writer split source control did not begin")
	_, err = source.ExecContext(f.ctx, "SELECT sync_admit($1,$2,'preferences.put')", f.inboundInput.account, f.sourceRole)
	syncDAssert(t, err == nil, "bind sql source writer could not execute old original admission")
	syncDAssert(t, source.Rollback() == nil, "bind sql original writer split source control rollback failed")
	f.unchanged(t, before, "bind sql original writer split persisted state")
}

func (f syncDPrincipalOpenFixture) secondOpenOtherOperation(t *testing.T) {
	before := f.postimage(t, "bind sql other operation open preimage lookup failed")
	tx := f.begin(t, f.inbound, "bind sql other operation open transaction did not begin")
	first := f.healthy(t, tx, f.inboundInput, 0, "bind sql other operation original open returned wrong header")
	b := f.inboundInput
	other := newSyncDOpenInput(b.account, b.realm, b.agent, syncDPrincipalOpenOtherOp, "inbound")
	f.rollbackProbe(t, tx, func() {
		f.refused(t, tx, other, "D0001", "bind sql active transaction opened a second operation")
	})
	repeat, err := f.query(tx, b)
	syncDAssert(t, err == nil && repeat == first, "bind sql denied second operation changed the original opening")
	syncDAssert(t, tx.Rollback() == nil, "bind sql other operation open rollback failed")
	f.unchanged(t, before, "bind sql denied second open persisted state")
}

func (f syncDPrincipalOpenFixture) sameAccountOtherOperation(t *testing.T) {
	before := f.postimage(t, "bind sql other operation preflight preimage lookup failed")
	tx := f.begin(t, f.inbound, "bind sql other operation preflight transaction did not begin")
	f.healthy(t, tx, f.inboundInput, 0, "bind sql other operation preflight original open returned wrong header")
	b := f.inboundInput
	other := newSyncDOpenInput(b.account, b.realm, b.agent, syncDPrincipalOpenOtherOp, "inbound")
	f.rollbackProbe(t, tx, func() {
		f.preflight(t, tx, other, "D0001", "bind sql bound preflight accepted a second operation")
	})
	f.preflight(t, tx, b, "", "bind sql bound preflight no longer accepts the original operation")
	syncDAssert(t, tx.Rollback() == nil, "bind sql other operation preflight rollback failed")
	f.unchanged(t, before, "bind sql denied second operation preflight persisted state")
}

func (f syncDPrincipalOpenFixture) afterImmediate(t *testing.T) {
	before := f.postimage(t, "bind sql spent sentinel preimage lookup failed")
	tx := f.begin(t, f.inbound, "bind sql spent sentinel transaction did not begin")
	opened := f.healthy(t, tx, f.inboundInput, 0, "bind sql spent sentinel opening returned wrong header")
	syncDExec(t, tx, "bind sql spent sentinel trigger mode could not become immediate", "SET CONSTRAINTS "+f.schema+".sync_d_binding_end IMMEDIATE")
	var held bool
	err := f.owner.QueryRowContext(f.ctx, `SELECT EXISTS(SELECT FROM pg_locks WHERE
		pid=$1 AND locktype='advisory' AND granted AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
		AND classid=130984 AND objid=$1::integer::oid AND objsubid=2)`, opened.pid).Scan(&held)
	syncDAssert(t, err == nil && held, "bind sql spent sentinel no longer holds the transaction advisory lock")
	syncDExec(t, tx, "bind sql spent sentinel trigger mode could not become deferred", "SET CONSTRAINTS "+f.schema+".sync_d_binding_end DEFERRED")
	f.rollbackProbe(t, tx, func() {
		f.refused(t, tx, f.inboundInput, "D0001", "bind sql spent sentinel let a restricted session reopen")
	})
	syncDAssert(t, tx.Commit() == nil, "bind sql spent sentinel clean commit failed")
	owner := f.begin(t, f.owner, "bind sql spent sentinel owner transaction did not begin")
	ownerOpened := f.healthy(t, owner, f.inboundInput, 0, "bind sql spent sentinel owner opening returned wrong header")
	control := f.bind(t, owner, f.inboundInput, ownerOpened)
	control.controlCount(1, "spent sentinel owner control started without its capsule")
	syncDExec(t, owner, "bind sql spent sentinel owner mode could not become immediate", "SET CONSTRAINTS "+f.schema+".sync_d_binding_end IMMEDIATE")
	control.controlCount(0, "spent sentinel owner control retained a capsule after immediate cleanup")
	syncDAssert(t, owner.Commit() == nil, "bind sql spent sentinel owner clean commit failed")
	f.unchanged(t, before, "bind sql spent sentinel clean commit persisted state")
}

func (f syncDPrincipalOpenFixture) staleTransaction(t *testing.T) {
	old := f.begin(t, f.owner, "bind sql stale physical transaction fixture did not begin")
	var stale int64
	err := old.QueryRowContext(f.ctx, "SELECT pg_current_xact_id()::text::bigint").Scan(&stale)
	syncDAssert(t, err == nil && stale > 0, "bind sql stale physical transaction fixture did not acquire an xid")
	syncDAssert(t, old.Commit() == nil, "bind sql stale physical transaction fixture did not commit")
	f.badRequireHeader(t, stale, 0,
		"bind sql stale xid require was not denied to the restricted login",
		"bind sql stale xid owner require did not deny the wrong header")
}

func (f syncDPrincipalOpenFixture) wrongBackend(t *testing.T) {
	var wrongPID int
	err := f.peer.QueryRowContext(f.ctx, "SELECT pg_backend_pid()").Scan(&wrongPID)
	syncDAssert(t, err == nil && wrongPID > 0, "bind sql wrong backend fixture pid lookup failed")
	f.badRequireHeader(t, 0, wrongPID,
		"bind sql wrong pid require was not denied to the restricted login",
		"bind sql wrong pid owner require did not deny the wrong header")
}

func (f syncDPrincipalOpenFixture) badRequireHeader(t *testing.T, xid int64, pid int, restrictedFatal, ownerFatal string) {
	t.Helper()
	b := f.inboundInput
	wrong := func(header syncDPrincipalOpenRow) (int64, int) {
		if xid != 0 {
			return xid, header.pid
		}
		return header.xid, pid
	}
	before := f.postimage(t, "bind sql private wrong header preimage lookup failed")
	restricted := f.begin(t, f.inbound, "bind sql private wrong header restricted transaction did not begin")
	first := f.healthy(t, restricted, b, 0, "bind sql private wrong header restricted opening returned wrong header")
	badXID, badPID := wrong(first)
	syncDAssert(t, badXID != first.xid || badPID != first.pid, "bind sql wrong restricted header equals the real header")
	restrictedControl := f.bind(t, restricted, b, first)
	f.rollbackProbe(t, restricted, func() {
		err := restrictedControl.required(b.op, badXID, badPID, "preferences.d.inspect").Scan(new(string))
		syncDAssert(t, syncTestSQLState(err) == "42501", restrictedFatal)
	})
	syncDAssert(t, restricted.Rollback() == nil, "bind sql private wrong header restricted rollback failed")
	owner := f.begin(t, f.owner, "bind sql private wrong header owner transaction did not begin")
	ownerHeader := f.healthy(t, owner, b, 0, "bind sql private wrong header owner opening returned wrong header")
	badXID, badPID = wrong(ownerHeader)
	syncDAssert(t, badXID != ownerHeader.xid || badPID != ownerHeader.pid, "bind sql wrong owner header equals the real header")
	control := f.bind(t, owner, b, ownerHeader)
	capsule := control.phase("initial", "preferences.d.inspect", "owner capsule before private wrong header")
	control.statement(func() *sql.Row { return control.required(b.op, badXID, badPID, "preferences.d.inspect") }, "D0001", ownerFatal)
	after := control.phase("initial", "preferences.d.inspect", "owner capsule after private wrong header")
	syncDAssert(t, capsule == after, "bind sql wrong private header changed the owner's live capsule")
	syncDAssert(t, owner.Rollback() == nil, "bind sql private wrong header owner rollback failed")
	f.unchanged(t, before, "bind sql private wrong header checks persisted state")
}
