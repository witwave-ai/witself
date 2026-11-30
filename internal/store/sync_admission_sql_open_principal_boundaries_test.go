package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/stdlib"
)

func (f syncDPrincipalOpenFixture) setRight(principal, account, right string, enabled bool) bool {
	result, err := f.owner.ExecContext(f.ctx, `UPDATE sync_writer_capabilities SET enabled=$4
		WHERE principal=$1 AND account_id=$2 AND capability=$3 AND revoked_generation=0
		AND capture_epoch=1 AND manifest_version=$5`, principal, account, right, enabled, syncDManifest)
	if err != nil {
		return false
	}
	count, err := result.RowsAffected()
	return err == nil && count == 1
}

func (f syncDPrincipalOpenFixture) revokedEnabled(t *testing.T) {
	before := f.postimage(t, "bind sql enabled predicate preimage lookup failed")
	b := f.inboundInput
	f.preflight(t, f.inbound, b, "", "bind sql enabled predicate healthy preflight failed")
	syncDAssert(t, f.setRight(f.inboundRole, b.account, "preferences.d.inspect", false), "bind sql enabled predicate fixture revocation failed")
	t.Cleanup(func() {
		if !f.setRight(f.inboundRole, b.account, "preferences.d.inspect", true) {
			t.Error("bind sql enabled predicate fixture restoration failed")
		}
	})
	disabled := f.postimage(t, "bind sql enabled predicate disabled preimage lookup failed")
	f.preflight(t, f.inbound, b, "D0001", "bind sql disabled right preflight did not deny")
	f.unchanged(t, disabled, "bind sql disabled right preflight persisted state")

	syncDAssert(t, f.setRight(f.inboundRole, b.account, "preferences.d.inspect", true), "bind sql prior preflight schedule could not reenable inspect")
	retained := newSyncDOpenInput(b.account, b.realm, b.agent, syncDPrincipalOpenUsedOp, "inbound")
	f.preflight(t, f.inbound, retained, "", "bind sql preflight before revocation did not authorize the retained operation")
	syncDAssert(t, f.setRight(f.inboundRole, b.account, "preferences.d.inspect", false), "bind sql revocation after successful preflight failed")
	f.refused(t, f.inbound, retained, "D0001", "bind sql revoked open exposed operation classification")
	f.unchanged(t, disabled, "bind sql revoked open denial persisted state")
	syncDAssert(t, f.setRight(f.inboundRole, b.account, "preferences.d.inspect", true), "bind sql enabled predicate could not restore the initial fixture")
	f.unchanged(t, before, "bind sql enabled predicate fixture changed permanently")
}

func (f syncDPrincipalOpenFixture) revokedOriginal(t *testing.T) {
	before := f.postimage(t, "bind sql revoked original capability preimage lookup failed")
	b := f.sourceInput
	syncDAssert(t, f.setRight(f.sourceRole, b.account, "preferences.put", false), "bind sql original capability fixture revocation failed")
	t.Cleanup(func() {
		if !f.setRight(f.sourceRole, b.account, "preferences.put", true) {
			t.Error("bind sql original capability fixture restoration failed")
		}
	})
	disabled := f.postimage(t, "bind sql revoked original capability disabled preimage lookup failed")
	f.refused(t, f.source, b, "D0001", "bind sql source open without original capability produced a candidate")
	f.unchanged(t, disabled, "bind sql source open without original capability persisted state")
	syncDAssert(t, f.setRight(f.sourceRole, b.account, "preferences.put", true), "bind sql original capability fixture could not be reenabled")
	candidate := f.sourceCandidate(t, "bind sql original capability control counter lookup failed")
	control := f.begin(t, f.source, "bind sql original capability control transaction did not begin")
	f.healthy(t, control, b, candidate, "bind sql restored original capability source control returned wrong candidate")
	syncDAssert(t, control.Rollback() == nil, "bind sql original capability control rollback failed")
	f.unchanged(t, before, "bind sql revoked original capability fixture changed permanently")
}

func (f syncDPrincipalOpenFixture) revokedAfterLastRequire(t *testing.T) {
	b := f.inboundInput
	principal := string(SyncPrincipalOwner)
	before := f.postimage(t, "bind sql after-last-require preimage lookup failed")
	t.Cleanup(func() {
		if !f.setRight(principal, b.account, "preferences.d.inspect", true) {
			t.Error("bind sql after-last-require fixture restoration failed")
		}
	})
	open := f.begin(t, f.owner, "bind sql after-last-require opener transaction did not begin")
	opened := f.healthy(t, open, b, 0, "bind sql after-last-require open returned wrong header")
	f.bind(t, open, b, opened).phase("initial", "preferences.d.inspect", "last require before independent revocation")

	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	revoker, err := f.writer.Conn(ctx)
	syncDAssert(t, err == nil, "bind sql after-last-require revoker connection unavailable")
	defer func() { _ = revoker.Close() }()
	var pid int
	err = revoker.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid)
	syncDAssert(t, err == nil && pid > 0 && pid != opened.pid, "bind sql after-last-require revoker is not a separate backend")
	type revocation struct {
		count int64
		err   error
	}
	result := make(chan revocation, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		changed, err := revoker.ExecContext(ctx, `UPDATE sync_writer_capabilities SET enabled=false
			WHERE account_id=$1 AND principal=$2 AND capability='preferences.d.inspect'`, b.account, principal)
		if err != nil {
			result <- revocation{err: err}
			return
		}
		count, err := changed.RowsAffected()
		result <- revocation{count: count, err: err}
	}()
	defer func() {
		cancel()
		_ = open.Rollback()
		<-finished
	}()
	syncDAssert(t, syncDPrincipalOpenWaitsForRevocation(ctx, open, pid, opened.pid, finished),
		"bind sql after-last-require revocation did not wait for the opener's capability row lock")
	syncDAssert(t, open.Commit() == nil, "bind sql after-last-require opener did not cleanly commit")
	select {
	case outcome := <-result:
		syncDAssert(t, outcome.err == nil && outcome.count == 1, "bind sql after-last-require revocation did not update exactly one row")
	case <-ctx.Done():
		t.Fatal("bind sql after-last-require revocation did not finish after lock release")
	}
	f.refused(t, f.owner, b, "D0001", "bind sql after-last-require revoked owner right reopened")
	syncDAssert(t, f.setRight(principal, b.account, "preferences.d.inspect", true), "bind sql after-last-require fixture could not restore inspect")
	f.unchanged(t, before, "bind sql after-last-require proof left persisted changes")
}

func syncDPrincipalOpenWaitsForRevocation(ctx context.Context, opener *sql.Tx, revokerPID, openerPID int, finished <-chan struct{}) bool {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var blocked bool
		err := opener.QueryRowContext(ctx, "SELECT $2::integer = ANY(pg_blocking_pids($1))", revokerPID, openerPID).Scan(&blocked)
		if err != nil || blocked {
			return err == nil && blocked
		}
		select {
		case <-ctx.Done():
			return false
		case <-finished:
			return false
		case <-tick.C:
		}
	}
}

func (f syncDPrincipalOpenFixture) tempShadow(t *testing.T) {
	before := f.postimage(t, "bind sql temp shadow preimage lookup failed")
	_, err := f.inbound.ExecContext(f.ctx, "CREATE TEMP TABLE sync_writer_capabilities (decoy text NOT NULL)")
	syncDAssert(t, err == nil, "bind sql temp shadow capability decoy creation failed")
	t.Cleanup(func() { _, _ = f.inbound.ExecContext(f.ctx, "DROP TABLE IF EXISTS pg_temp.sync_writer_capabilities") })
	_, err = f.inbound.ExecContext(f.ctx, "INSERT INTO pg_temp.sync_writer_capabilities VALUES ('decoy')")
	syncDAssert(t, err == nil, "bind sql temp shadow capability decoy seed failed")
	tx := f.begin(t, f.inbound, "bind sql temp shadow open transaction did not begin")
	f.healthy(t, tx, f.inboundInput, 0, "bind sql real authorized open did not survive a temp capability decoy")
	f.preflight(t, tx, f.inboundInput, "", "bind sql temp shadow live capability control failed")
	var untouched bool
	err = tx.QueryRowContext(f.ctx, "SELECT count(*)=1 AND min(decoy)='decoy' FROM pg_temp.sync_writer_capabilities").Scan(&untouched)
	syncDAssert(t, err == nil && untouched, "bind sql temp shadow capability decoy changed")
	syncDAssert(t, tx.Commit() == nil, "bind sql temp shadow clean commit failed")
	var configs int
	err = f.owner.QueryRowContext(f.ctx, `SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace
		WHERE n.nspname=$1 AND p.proname IN ('sync_d_preflight','sync_d_open','sync_d_require','sync_d_binding_end_fn')
		AND p.proconfig=ARRAY['search_path=pg_catalog, ' || quote_ident(n.nspname) || ', pg_temp']`, f.schema).Scan(&configs)
	syncDAssert(t, err == nil && configs == 4, "bind sql temp shadow routine configuration paths differ")
	_, err = f.inbound.ExecContext(f.ctx, "DROP TABLE pg_temp.sync_writer_capabilities")
	syncDAssert(t, err == nil, "bind sql temp shadow capability decoy removal failed")
	f.unchanged(t, before, "bind sql temp shadow proof left persisted state")
}

func (f syncDPrincipalOpenFixture) otherKind(t *testing.T) {
	before := f.postimage(t, "bind sql other kind preimage lookup failed")
	b := f.inboundInput
	var entitled int
	err := f.owner.QueryRowContext(f.ctx, `SELECT count(*) FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=$2 AND capability IN ('preferences.d.inspect','preferences.d.new')
		 AND enabled AND revoked_generation=0 AND capture_epoch=1 AND manifest_version=$3`,
		b.account, f.inboundRole, syncDManifest).Scan(&entitled)
	syncDAssert(t, err == nil && entitled == 2, "bind sql other kind fixture lacks either established right")
	unsupported := newSyncDOpenInput(b.account, b.realm, b.agent, b.op, "inbound")
	unsupported.subject()["family"] = "unsupported"
	unsupported.subject()["kind"] = "unsupported.put"
	unsupported.action()["kind"] = "unsupported.put"
	f.refused(t, f.inbound, unsupported, "D0001", "bind sql restricted opening dispatched an unsupported family and kind")
	control := f.begin(t, f.inbound, "bind sql other kind matching preference control did not begin")
	f.healthy(t, control, b, 0, "bind sql other kind matching preference control returned wrong header")
	syncDAssert(t, control.Rollback() == nil, "bind sql other kind matching preference control rollback failed")
	f.unchanged(t, before, "bind sql other kind dispatch persisted state")
}

func (f syncDPrincipalOpenFixture) directEvidence(t *testing.T, beforeFatal, beginFatal, openFatal, repeatFatal, rollbackFatal, afterFatal string,
	probe func(*sql.Tx),
) {
	t.Helper()
	before := f.postimage(t, beforeFatal)
	tx := f.begin(t, f.inbound, beginFatal)
	open := f.healthy(t, tx, f.inboundInput, 0, openFatal)
	probe(tx)
	repeat, err := f.query(tx, f.inboundInput)
	syncDAssert(t, err == nil && repeat == open, repeatFatal)
	syncDAssert(t, tx.Rollback() == nil, rollbackFatal)
	f.unchanged(t, before, afterFatal)
}

func (f syncDPrincipalOpenFixture) evidenceExecDenied(t *testing.T, tx *sql.Tx, failure, query string, args ...any) {
	t.Helper()
	f.rollbackProbe(t, tx, func() {
		rows, err := tx.ExecContext(f.ctx, query, args...)
		syncDAssert(t, syncTestSQLState(err) == "42501" && rows == nil, failure)
	})
}

func (f syncDPrincipalOpenFixture) directEvidenceInsert(t *testing.T) {
	b := f.inboundInput
	f.directEvidence(t,
		"bind sql direct insert preimage lookup failed", "bind sql direct insert transaction did not begin",
		"bind sql direct insert protected open returned wrong header", "bind sql direct insert changed the live binding",
		"bind sql direct insert transaction rollback failed", "bind sql direct insert refusals changed exact owner postimages",
		func(tx *sql.Tx) {
			f.evidenceExecDenied(t, tx, "bind sql restricted login directly inserted a synthetic binding",
				`INSERT INTO sync_writer_capabilities(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
				VALUES ($1,session_user,'$d/open/1/1','{}',0,false,1)`, b.account)
			f.evidenceExecDenied(t, tx, "bind sql restricted login directly inserted an operation row",
				`INSERT INTO sync_operations(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
				original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
				operation_kind,envelope_version,schema_version,protocol_version,comparison_key_id,input_commitment,admission_state)
				VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'fixture-install','fixture-replica','fixture-lineage',11,
				'preferences.put',1,1,1,'fixture-comparison',decode(repeat('12',32),'hex'),'admitted')`,
				b.account, syncDPrincipalOpenOtherOp, syncDMarker)
		})
	var admit, protected bool
	err := f.owner.QueryRowContext(f.ctx, `SELECT has_function_privilege($1::name,$2::text,'EXECUTE'),
		has_function_privilege($1::name,$3::text,'EXECUTE')`, f.inboundRole, f.schema+".sync_admit(text,text,text)",
		f.schema+".sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)").Scan(&admit, &protected)
	syncDAssert(t, err == nil && !admit && protected, "bind sql direct insert proof changed old callable privileges")
}

func (f syncDPrincipalOpenFixture) directEvidenceUpdate(t *testing.T) {
	b := f.inboundInput
	f.directEvidence(t,
		"bind sql direct update preimage lookup failed", "bind sql direct update transaction did not begin",
		"bind sql direct update protected open returned wrong header", "bind sql direct update changed the live binding",
		"bind sql direct update transaction rollback failed", "bind sql direct update refusals changed exact owner postimages",
		func(tx *sql.Tx) {
			f.evidenceExecDenied(t, tx, "bind sql restricted login directly updated its owner-owned binding",
				`UPDATE sync_writer_capabilities SET manifest_version='{}'
				WHERE account_id=$1 AND principal=session_user AND capability LIKE '$d/open/%'`, b.account)
			f.evidenceExecDenied(t, tx, "bind sql restricted login directly updated a retained operation",
				"UPDATE sync_operations SET original_sequence=8 WHERE account_id=$1 AND operation_id=decode($2,'hex')",
				b.account, syncDPrincipalOpenUsedOp)
		})
}

func (f syncDPrincipalOpenFixture) directEvidenceDelete(t *testing.T) {
	b := f.inboundInput
	f.directEvidence(t,
		"bind sql direct delete preimage lookup failed", "bind sql direct delete transaction did not begin",
		"bind sql direct delete protected open returned wrong header", "bind sql direct delete changed the live binding",
		"bind sql direct delete transaction rollback failed", "bind sql direct delete refusals changed exact owner postimages",
		func(tx *sql.Tx) {
			f.evidenceExecDenied(t, tx, "bind sql restricted login directly deleted its owner-owned binding",
				`DELETE FROM sync_writer_capabilities WHERE account_id=$1 AND principal=session_user AND capability LIKE '$d/open/%'`,
				b.account)
			f.evidenceExecDenied(t, tx, "bind sql restricted login directly deleted a retained operation",
				"DELETE FROM sync_operations WHERE account_id=$1 AND operation_id=decode($2,'hex')", b.account, syncDPrincipalOpenUsedOp)
		})
}

var errSyncDPrincipalOpenCopyDriver = errors.New("protected opening SQL connection has the wrong driver")

func (f syncDPrincipalOpenFixture) evidenceCopyDenied(t *testing.T, tx *sql.Tx, failure, query, csv string) {
	t.Helper()
	f.rollbackProbe(t, tx, func() {
		err := f.inbound.Raw(func(driver any) error {
			pgxConn, ok := driver.(*stdlib.Conn)
			if !ok {
				return errSyncDPrincipalOpenCopyDriver
			}
			tag, err := pgxConn.Conn().PgConn().CopyFrom(f.ctx, strings.NewReader(csv), query)
			if tag.RowsAffected() != 0 {
				return errSyncDPrincipalOpenMultipleRows
			}
			return err
		})
		syncDAssert(t, syncTestSQLState(err) == "42501", failure)
	})
}

func (f syncDPrincipalOpenFixture) directEvidenceCopy(t *testing.T) {
	b := f.inboundInput
	f.directEvidence(t,
		"bind sql direct copy preimage lookup failed", "bind sql direct copy transaction did not begin",
		"bind sql direct copy protected open returned wrong header", "bind sql direct copy did not recover the original live binding",
		"bind sql direct copy transaction rollback failed", "bind sql direct copy refusals leaked partial rows to owner",
		func(tx *sql.Tx) {
			f.evidenceCopyDenied(t, tx, "bind sql restricted COPY inserted a synthetic binding",
				"COPY "+f.schema+`.sync_writer_capabilities
				(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch) FROM STDIN WITH (FORMAT csv)`,
				b.account+","+f.inboundRole+",$d/open/1/1,{},0,false,1\n")
			f.evidenceCopyDenied(t, tx, "bind sql restricted COPY inserted an operation row",
				"COPY "+f.schema+`.sync_operations(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
				original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
				operation_kind,envelope_version,schema_version,protocol_version,comparison_key_id,input_commitment,admission_state)
				FROM STDIN WITH (FORMAT csv)`, strings.Join([]string{
					b.account, `\x` + syncDPrincipalOpenOtherOp, "0", `\x` + syncDMarker, "1",
					"fixture-install", "fixture-replica", "fixture-lineage", "11", "preferences.put",
					"1", "1", "1", "fixture-comparison", `\x` + strings.Repeat("12", 32), "admitted",
				}, ",")+"\n")
		})
}
