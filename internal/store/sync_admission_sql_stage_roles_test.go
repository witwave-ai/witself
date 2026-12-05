package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/testenv"
)

// syncDStageSQLRoleLeafPaths is the role-dependent leaf set of sync_d_stage
// (piece STG1): real logins, the real chain open, observe and stage, the
// owner as the only writer of rights and seeds (A86: run on the disposable
// server).
const syncDStageSQLRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/StageSQL/Catalog/Attributes
TestSyncPrincipalDProcedureContract/StageSQL/Catalog/Privileges
TestSyncPrincipalDProcedureContract/StageSQL/Authorized/InboundStage
TestSyncPrincipalDProcedureContract/StageSQL/InspectWithoutNew/Stage
TestSyncPrincipalDProcedureContract/StageSQL/DirectWrite/Operation
TestSyncPrincipalDProcedureContract/StageSQL/DirectWrite/Payload
TestSyncPrincipalDProcedureContract/StageSQL/DirectWrite/Admission
TestSyncPrincipalDProcedureContract/StageSQL/DirectWrite/Preference
TestSyncPrincipalDProcedureContract/StageSQL/DirectWrite/Journal
TestSyncPrincipalDProcedureContract/StageSQL/DirectWrite/Bundle
TestSyncPrincipalDProcedureContract/StageSQL/DirectWrite/Member
TestSyncPrincipalDProcedureContract/StageSQL/Teardown`

// syncDStageSQLRoleParent drives TestSyncPrincipalDProcedureContract/StageSQL,
// on the pattern of the ObserveSQL2 parent: NOT RUN with no fatal when the
// disposable selector is unset (A32).
func syncDStageSQLRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/StageSQL/"
	expected := strings.Fields(syncDStageSQLRoleLeafPaths)
	draft := testenv.DisposableCluster(t)
	if draft == nil {
		for _, path := range expected {
			t.Run(strings.TrimPrefix(path, prefix), func(t *testing.T) { t.Skip("NOT RUN disposable_cluster_unavailable") })
		}
		unavailable = true
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	visited := make(map[string]bool)
	run := func(name string, check func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			check(t)
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "stage sql role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_stage"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("stage sql fixture catalog open failed")
	}
	var created []string
	canonical := syncPrincipalRoleNames()
	inbound, source := draft.Database()+"_d", draft.Database()+"_a"
	roles := append(canonical, inbound, source)
	shared := make(map[string]bool)
	clean := func() bool {
		ok := draft.Close() == nil
		pending := created[:0]
		for _, role := range created {
			if shared[role] {
				t.Error("stage sql cleanup refused shared role")
				ok = false
				continue
			}
			if _, err := base.ExecContext(ctx, "DROP ROLE IF EXISTS "+pgx.Identifier{role}.Sanitize()); err != nil {
				pending = append(pending, role)
				ok = false
			}
		}
		created = pending
		return ok
	}
	t.Cleanup(func() {
		if !clean() {
			t.Error("stage sql fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("stage sql canonical role lookup failed")
		}
		if exists {
			shared[role] = true
			continue
		}
		login := " LOGIN"
		if role == owner {
			login = " NOLOGIN"
		}
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+login+
			" NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS"); err != nil {
			t.Fatal("stage sql canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("stage sql fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("stage sql draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("stage sql draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("stage sql draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("stage sql draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("stage sql draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source}, ",")); err != nil {
		t.Fatal("stage sql draft schema usage grant failed")
	}
	registerSyncDDisposableFixture(t, admin, draft)
	loadSyncDAdmissionDraft(t, admin, schema, true)

	dbs, conns := make(map[string]*sql.DB), make(map[string]*sql.Conn)
	server, worker := string(SyncPrincipalServer), string(SyncPrincipalWorker)
	for _, role := range append([]string{owner, server, worker}, inbound, source) {
		login, assumedRole := role, ""
		key, freshLogin := logins[role]
		if !freshLogin {
			login, assumedRole = "", role
		}
		db := syncDPrincipalDB(t, syncDPrincipalDSN(t, draft.AdminDSN(), schema, login, key), assumedRole)
		conn, err := db.Conn(ctx)
		if err != nil {
			t.Fatal("stage sql restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	const (
		stageSig   = "sync_d_stage(text,bytea,bigint,integer,text,text,jsonb,bytea,bytea,bytea,bytea,jsonb,timestamptz,jsonb)"
		observeSig = "sync_d_observe(text,bytea,bigint,integer,text,text,text)"
		openSig    = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
		probeSig   = "stage_image_probe(text)"
		account    = "draft-stage-account"
		realm      = "draft-stage-realm"
		agent      = "draft-stage-agent"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("stage sql owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "stage sql inbound principal fixture", account, realm, agent, inbound)
	syncDExec(t, seedTx, "stage sql owner counter seed failed",
		"INSERT INTO sync_finalized_counter (account_id,capture_epoch,last_finalized) VALUES ($1,1,$2)", account, syncDStgPriorCount)
	syncDAssert(t, seedTx.Commit() == nil, "stage sql owner seed transaction did not commit")

	open := func(tx *sql.Tx, in syncDOpenInput) (int64, int, error) {
		incomingBytes, _ := marshalSyncDOpen(in.incoming)
		expectedBytes, _ := marshalSyncDOpen(in.expected)
		issuerBytes, _ := marshalSyncDOpen(in.issuer)
		var xid int64
		var pid int
		err := tx.QueryRowContext(ctx,
			"SELECT physical_tx, backend_pid FROM "+schema+".sync_d_open($1,decode($2,'hex'),$3,$4,$5,$6::jsonb,$7::jsonb,$8::jsonb)",
			in.account, syncDOp, in.mode, in.realm, in.agent, incomingBytes, expectedBytes, string(issuerBytes)).Scan(&xid, &pid)
		return xid, pid, err
	}
	observe := func(tx *sql.Tx, xid int64, pid int) (string, error) {
		var observed string
		var priorID, priorEnvelope []byte
		err := tx.QueryRowContext(ctx, "SELECT observed, prior_id, prior_envelope FROM "+schema+
			".sync_d_observe($1,decode($2,'hex'),$3,$4,$5,$6,'ordinary')", account, syncDOp, xid, pid, realm, agent).Scan(&observed, &priorID, &priorEnvelope)
		if err == nil && (priorID != nil || priorEnvelope != nil) {
			observed = "prior columns not NULL"
		}
		return observed, err
	}
	// bound opens and observes the inbound login's binding `absent`.
	bound := func(t *testing.T, tx *sql.Tx, site string) syncDBindingFixture {
		t.Helper()
		in := newSyncDOpenInput(account, realm, agent, syncDOp, "inbound")
		in.sequence(syncDObserve2Sequence)
		syncDStageOpening(nil)(&in)
		xid, pid, err := open(tx, in)
		syncDAssert(t, err == nil, site+": open failed")
		observed, err := observe(tx, xid, pid)
		syncDAssert(t, err == nil && observed == "absent", site+": the observation was not answered absent")
		return syncDBindingFixture{t: t, tx: tx, account: account, realm: realm, agent: agent, xid: xid, pid: pid}
	}
	stage := func(f syncDBindingFixture) (string, string, error) {
		statement := strings.Replace(syncDStageStatement, "FROM sync_d_stage(", "FROM "+schema+".sync_d_stage(", 1)
		a := f.stageArgs(newSyncDOpenInput(account, realm, agent, syncDOp, "inbound"))
		a.original.(syncDOpenObject)["original_sequence"] = syncDObserve2Sequence
		rows, err := f.tx.QueryContext(ctx, statement, account, a.op, a.xid, a.pid, a.realm, a.agent,
			syncDStageJSON(a.original), a.input, a.expectedPrior, a.generation, a.envlpe, syncDStageJSON(a.document), a.sourceTime,
			syncDStageJSON(a.touch))
		if err != nil {
			return "", "", err
		}
		defer func() { _ = rows.Close() }()
		var document, at string
		if !rows.Next() {
			return "", "", rows.Err()
		}
		if err := rows.Scan(&document, &at); err != nil {
			return "", "", err
		}
		return document, at, rows.Err()
	}
	refused := func(err error, state, message string) bool {
		code, text := syncDObserveError(err)
		return code == state && text == message
	}

	run("Catalog/Attributes", func(t *testing.T) {
		// The owner, the security, the search path and the other
		// attributes of the stage are the observe's, read from the catalog.
		const attributes = `SELECT concat_ws('/', pg_get_userbyid(p.proowner), p.prosecdef, p.proconfig::text, p.provolatile,
			p.proparallel, p.proleakproof, p.proisstrict, l.lanname) FROM pg_proc p JOIN pg_language l ON l.oid = p.prolang
			WHERE p.oid = $1::regprocedure`
		var stageAttrs, observeAttrs string
		syncDAssert(t, ownerConn.QueryRowContext(ctx, attributes, schema+"."+stageSig).Scan(&stageAttrs) == nil &&
			ownerConn.QueryRowContext(ctx, attributes, schema+"."+observeSig).Scan(&observeAttrs) == nil,
			"stage sql routine attributes unavailable")
		syncDAssert(t, stageAttrs == observeAttrs && stageAttrs == owner+"/t/{\"search_path=pg_catalog, "+schema+", pg_temp\"}/v/u/f/f/plpgsql",
			"stage sql routine attributes are not the observe's")
	})

	run("Catalog/Privileges", func(t *testing.T) {
		// As installed the stage's ACL is the observe's (owner only); after
		// the owner grants both alike, every role holds the same EXECUTE.
		const acl = "SELECT coalesce(proacl::text, '') FROM pg_proc WHERE oid = $1::regprocedure"
		var stageACL, observeACL string
		syncDAssert(t, ownerConn.QueryRowContext(ctx, acl, schema+"."+stageSig).Scan(&stageACL) == nil &&
			ownerConn.QueryRowContext(ctx, acl, schema+"."+observeSig).Scan(&observeACL) == nil, "stage sql routine ACL unavailable")
		syncDAssert(t, stageACL == observeACL && stageACL == "{"+owner+"="+"X/"+owner+"}", "stage sql installed ACL is not the observe's")
		for _, sig := range []string{stageSig, observeSig, openSig} {
			_, err := ownerConn.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION "+schema+"."+sig+" TO "+strings.Join([]string{inbound, source}, ","))
			syncDAssert(t, err == nil, "stage sql execute grant to inbound/source failed")
		}
		for _, role := range []string{owner, server, worker, inbound, source} {
			var same, has bool
			err := ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1, $2::regprocedure, 'EXECUTE'),
				has_function_privilege($1, $2::regprocedure, 'EXECUTE') = has_function_privilege($1, $3::regprocedure, 'EXECUTE')`,
				role, schema+"."+stageSig, schema+"."+observeSig).Scan(&has, &same)
			syncDAssert(t, err == nil && same, "stage sql EXECUTE of "+role+" differs from the observe's")
			syncDAssert(t, has == (role != server && role != worker), "stage sql EXECUTE of "+role+" is not the granted one")
		}
	})

	run("Authorized/InboundStage", func(t *testing.T) {
		// The inbound login's real chain: open, observe `absent`, stage. The
		// images are read inside the login's transaction by a routine the
		// owner creates for this leaf (SECURITY DEFINER, executable by the
		// login only), since no other session sees the uncommitted rows.
		_, err := ownerConn.ExecContext(ctx, "CREATE FUNCTION "+schema+"."+probeSig+
			" RETURNS text LANGUAGE sql STABLE SECURITY DEFINER SET search_path TO pg_catalog, "+schema+", pg_temp AS $probe$ "+
			syncDStageImageQuery+" $probe$")
		syncDAssert(t, err == nil, "stage sql owner could not create the image probe")
		defer func() { _, _ = ownerConn.ExecContext(ctx, "DROP FUNCTION "+schema+"."+probeSig) }()
		_, err = ownerConn.ExecContext(ctx, "REVOKE ALL ON FUNCTION "+schema+"."+probeSig+" FROM PUBLIC")
		syncDAssert(t, err == nil, "stage sql owner could not revoke the image probe from PUBLIC")
		_, err = ownerConn.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION "+schema+"."+probeSig+" TO "+inbound)
		syncDAssert(t, err == nil, "stage sql owner could not grant the image probe")
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "stage sql inbound stage transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f := bound(t, tx, "stage sql inbound stage")
		image := func(site string) []json.RawMessage {
			var raw string
			syncDAssert(t, tx.QueryRowContext(ctx, "SELECT "+schema+".stage_image_probe($1)", account).Scan(&raw) == nil, site+": image unavailable")
			var out []json.RawMessage
			syncDAssert(t, json.Unmarshal([]byte(raw), &out) == nil && len(out) == len(syncDStageRelations), site+": image malformed")
			return out
		}
		before := image("stage sql inbound stage before")
		for i, rel := range syncDStageRelations[:7] {
			syncDAssert(t, string(before[i]) == "[]", "stage sql the account held a "+rel+" row before the stage")
		}
		document, at, err := stage(f)
		syncDAssert(t, err == nil && syncDStageJSONEqual(document, syncDStgDocument) && at == syncDStgTime,
			"stage sql inbound login's stage did not return the written document and time")
		after := image("stage sql inbound stage after")
		want := f.stageExpected(inbound)
		for i, rel := range syncDStageRelations {
			syncDAssert(t, syncDStageJSONEqual(string(after[i]), want[i]), "stage sql the "+rel+" image after the inbound login's stage is not the expected literal")
		}
		code, text := syncDObserveError(tx.Commit())
		syncDAssert(t, code == "D0003" && text == syncDObsIncomplete, "stage sql inbound login's staged binding was not refused at commit")
	})

	run("InspectWithoutNew/Stage", func(t *testing.T) {
		// The owner disables the login's new right after the observation;
		// the stage needs it (A102 G9) before the target and the phase.
		const toggle = `UPDATE sync_writer_capabilities SET enabled=$3 WHERE account_id=$1 AND principal=$2
			AND capability='preferences.d.new'`
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "stage sql inspect-only transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f := bound(t, tx, "stage sql inspect-only")
		_, err = ownerConn.ExecContext(ctx, toggle, account, inbound, false)
		syncDAssert(t, err == nil, "stage sql owner could not disable the new right")
		defer func() { _, _ = ownerConn.ExecContext(ctx, toggle, account, inbound, true) }()
		_, _, err = stage(f)
		syncDAssert(t, refused(err, "D0001", syncDStgDenied), "stage sql stage without the new right was not refused D0001")
	})

	// The application role (the server principal) and the inbound login
	// write none of the seven relations directly (A111, RB B1 and N11): from
	// the catalog the role holds none of INSERT, UPDATE, DELETE and TRUNCATE
	// on the relation (for INSERT and UPDATE, on no column either), one
	// assertion each, and each of the four statements is refused 42501. The
	// preference relation is the exception for the application role, whose
	// own relation it is (V3:509 grants it the four): its direct write of a
	// captured account's row is refused by the writer guard (0003:86-96).
	for _, rel := range []struct{ name, table, insert string }{
		{"Operation", "sync_operations", "INSERT INTO %s (account_id) VALUES ($1)"},
		{"Payload", "sync_operation_payloads", "INSERT INTO %s (account_id) VALUES ($1)"},
		{"Admission", "sync_tx_admissions", "INSERT INTO %s (account_id) VALUES ($1)"},
		{"Preference", "agent_dashboard_preferences", "INSERT INTO %s (agent_id,account_id,realm_id,prefs) VALUES ('" + agent + "',$1,'" + realm + "','{}')"},
		{"Journal", "sync_tx_touches", "INSERT INTO %s (account_id) VALUES ($1)"},
		{"Bundle", "sync_bundles", "INSERT INTO %s (account_id) VALUES ($1)"},
		{"Member", "sync_bundle_operations", "INSERT INTO %s (account_id) VALUES ($1)"},
	} {
		run("DirectWrite/"+rel.name, func(t *testing.T) {
			table := schema + "." + rel.table
			statements := [][2]string{
				{"INSERT", fmt.Sprintf(rel.insert, table)},
				{"UPDATE", "UPDATE " + table + " SET account_id = $1 WHERE account_id = $1"},
				{"DELETE", "DELETE FROM " + table + " WHERE account_id = $1"},
				{"TRUNCATE", "TRUNCATE " + table},
			}
			for _, role := range []string{inbound, server} {
				who := map[string]string{inbound: "inbound login", server: "application role"}[role]
				if role == server && rel.name == "Preference" {
					_, err := conns[server].ExecContext(ctx, statements[0][1], account)
					syncDAssert(t, refused(err, "P0001", syncDStgGuard), "stage sql application role's direct preference write was not refused by the writer guard")
					continue
				}
				for _, statement := range statements {
					var held bool
					err := ownerConn.QueryRowContext(ctx, "SELECT has_table_privilege($1, $2::regclass, $3)", role, table, statement[0]).Scan(&held)
					if err == nil && !held && (statement[0] == "INSERT" || statement[0] == "UPDATE") {
						err = ownerConn.QueryRowContext(ctx, "SELECT has_any_column_privilege($1, $2::regclass, $3)", role, table, statement[0]).Scan(&held)
					}
					syncDAssert(t, err == nil && !held, "stage sql "+who+" holds "+statement[0]+" on the "+rel.name+" relation")
				}
				for _, statement := range statements {
					args := []any{account}
					if statement[0] == "TRUNCATE" {
						args = nil
					}
					_, err := conns[role].ExecContext(ctx, statement[1], args...)
					syncDAssert(t, syncTestSQLState(err) == "42501", "stage sql "+who+"'s "+statement[0]+" of the "+rel.name+" relation was not refused 42501")
				}
			}
		})
	}

	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "stage sql teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "stage sql teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "stage sql teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("stage sql expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("stage sql completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("stage sql procedure contract did not complete")
	}
}
