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

// syncDReserveSQLRoleLeafPaths is the role-dependent leaf set of
// sync_d_reserve (piece FIN1): real logins on the disposable server, the
// real chain open, observe, stage and reserve as the restricted inbound
// login, the owner as the only writer of rights and seeds (A86), and A112's
// rows N2, N6 and N7.
const syncDReserveSQLRoleLeafPaths = `
TestSyncPrincipalDProcedureContract/ReserveSQL/Catalog/Attributes
TestSyncPrincipalDProcedureContract/ReserveSQL/Catalog/Privileges
TestSyncPrincipalDProcedureContract/ReserveSQL/Authorized/InboundReserve
TestSyncPrincipalDProcedureContract/ReserveSQL/WithoutExecute/Source
TestSyncPrincipalDProcedureContract/ReserveSQL/WithoutExecute/Application
TestSyncPrincipalDProcedureContract/ReserveSQL/InspectWithoutNew/Reserve
TestSyncPrincipalDProcedureContract/ReserveSQL/DirectWrite/AcceptanceCounter
TestSyncPrincipalDProcedureContract/ReserveSQL/DirectWrite/Outbox
TestSyncPrincipalDProcedureContract/ReserveSQL/DirectWrite/Receipt
TestSyncPrincipalDProcedureContract/ReserveSQL/DirectWrite/CapturedPreference
TestSyncPrincipalDProcedureContract/ReserveSQL/Memberships/NoWriteByRoleChange
TestSyncPrincipalDProcedureContract/ReserveSQL/Teardown`

// syncDReserveSQLRoleParent drives TestSyncPrincipalDProcedureContract/ReserveSQL
// on the pattern of the StageSQL parent: NOT RUN with no fatal when the
// disposable selector is unset (A32).
func syncDReserveSQLRoleParent(t *testing.T) {
	var unavailable, completed bool
	const prefix = "TestSyncPrincipalDProcedureContract/ReserveSQL/"
	expected := strings.Fields(syncDReserveSQLRoleLeafPaths)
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
			syncDAssert(t, !t.Failed() && !visited[t.Name()], "reserve sql role leaf failed or completed twice")
			visited[t.Name()] = true
		})
	}

	ctx := context.Background()
	const schema = "witself_admission_roles_reserve"
	base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal("reserve sql fixture catalog open failed")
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
				t.Error("reserve sql cleanup refused shared role")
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
			t.Error("reserve sql fixture cleanup failed")
		}
		_ = base.Close()
	})
	owner := string(SyncPrincipalOwner)
	for _, role := range canonical {
		var exists bool
		if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
			t.Fatal("reserve sql canonical role lookup failed")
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
			t.Fatal("reserve sql canonical role creation failed")
		}
		created = append(created, role)
	}
	logins := make(map[string]string)
	for _, role := range roles[len(canonical):] {
		logins[role] = rand.Text()
		if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
			" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
			t.Fatal("reserve sql fixture login role creation failed")
		}
		created = append(created, role)
	}

	st, admin := syncDPrincipalFixture(t, draft, schema)
	if st.MigrateContext(ctx) != nil {
		t.Fatal("reserve sql draft core migration failed")
	}
	if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
		t.Fatal("reserve sql draft capture selection failed")
	}
	if st.VerifySyncPrincipals(ctx) != nil {
		t.Fatal("reserve sql draft principal verification failed")
	}
	if st.MigrateSync(ctx) != nil {
		t.Fatal("reserve sql draft sync migration failed")
	}
	if _, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner); err != nil {
		t.Fatal("reserve sql draft schema ownership transfer failed")
	}
	if _, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source}, ",")); err != nil {
		t.Fatal("reserve sql draft schema usage grant failed")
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
			t.Fatal("reserve sql restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]

	const (
		reserveSig = "sync_d_reserve(text,bytea,bigint,integer,text,text,text,jsonb,jsonb,bytea,bytea,jsonb)"
		stageSig   = "sync_d_stage(text,bytea,bigint,integer,text,text,jsonb,bytea,bytea,bytea,bytea,jsonb,timestamptz,jsonb)"
		observeSig = "sync_d_observe(text,bytea,bigint,integer,text,text,text)"
		openSig    = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
		probeSig   = "reserve_image_probe(text)"
		account    = "draft-reserve-account"
		realm      = "draft-reserve-realm"
		agent      = "draft-reserve-agent"
		captured   = "draft-reserve-captured"
	)
	seedTx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("reserve sql owner seed transaction did not begin")
	}
	syncDSeed(t, seedTx, "reserve sql inbound principal fixture", account, realm, agent, inbound)
	syncDExec(t, seedTx, "reserve sql owner counter seed failed",
		"INSERT INTO sync_finalized_counter (account_id,capture_epoch,last_finalized) VALUES ($1,1,$2)", account, syncDStgPriorCount)
	// A112 N2: a second captured account with an existing preference row,
	// written by the owner while the account's original right is off.
	syncDSeed(t, seedTx, "reserve sql captured account fixture", captured, captured+"-realm", captured+"-agent", inbound)
	syncDExec(t, seedTx, "reserve sql captured right off failed",
		"UPDATE sync_writer_capabilities SET enabled=false WHERE account_id=$1 AND capability='preferences.put'", captured)
	syncDExec(t, seedTx, "reserve sql captured preference seed failed", `INSERT INTO agent_dashboard_preferences (agent_id,account_id,realm_id,prefs)
		VALUES ($1,$2,$3,'{"schema":"captured"}')`, captured+"-agent", captured, captured+"-realm")
	syncDExec(t, seedTx, "reserve sql captured right on failed",
		"UPDATE sync_writer_capabilities SET enabled=true WHERE account_id=$1 AND capability='preferences.put'", captured)
	syncDAssert(t, seedTx.Commit() == nil, "reserve sql owner seed transaction did not commit")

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
	// staged opens, observes `absent` and stages the inbound login's binding
	// through the real routines.
	staged := func(t *testing.T, tx *sql.Tx, site string) (syncDBindingFixture, syncDOpenInput) {
		t.Helper()
		in := newSyncDOpenInput(account, realm, agent, syncDOp, "inbound")
		in.sequence(syncDObserve2Sequence)
		syncDStageOpening(nil)(&in)
		xid, pid, err := open(tx, in)
		syncDAssert(t, err == nil, site+": open failed")
		var observed string
		var priorID, priorEnvelope []byte
		err = tx.QueryRowContext(ctx, "SELECT observed, prior_id, prior_envelope FROM "+schema+
			".sync_d_observe($1,decode($2,'hex'),$3,$4,$5,$6,'ordinary')", account, syncDOp, xid, pid, realm, agent).Scan(&observed, &priorID, &priorEnvelope)
		syncDAssert(t, err == nil && observed == "absent" && priorID == nil && priorEnvelope == nil, site+": the observation was not answered absent")
		f := syncDBindingFixture{t: t, tx: tx, account: account, realm: realm, agent: agent, xid: xid, pid: pid}
		statement := strings.Replace(syncDStageStatement, "FROM sync_d_stage(", "FROM "+schema+".sync_d_stage(", 1)
		a := f.stageArgs(in)
		var document, at string
		err = tx.QueryRowContext(ctx, statement, account, a.op, a.xid, a.pid, a.realm, a.agent,
			syncDStageJSON(a.original), a.input, a.expectedPrior, a.generation, a.envlpe, syncDStageJSON(a.document), a.sourceTime,
			syncDStageJSON(a.touch)).Scan(&document, &at)
		syncDAssert(t, err == nil && at == syncDStgTime, site+": the stage was not accepted")
		return f, in
	}
	reserve := func(f syncDBindingFixture, in syncDOpenInput, conn syncDReserveQueryer) syncDReserveOut {
		a := f.reserveArgs(in)
		statement := strings.Replace(syncDReserveStatement, "FROM sync_d_reserve(", "FROM "+schema+".sync_d_reserve(", 1)
		rows, err := conn.QueryContext(ctx, statement, account, a.op, a.xid, a.pid, a.realm, a.agent, a.branch,
			syncDStageJSON(a.issuer), syncDStageJSON(a.original), a.input, a.conflicting, syncDStageJSON(a.decision))
		if err != nil {
			return syncDReserveOut{err: err}
		}
		defer func() { _ = rows.Close() }()
		var out syncDReserveOut
		if !rows.Next() {
			return syncDReserveOut{err: rows.Err()}
		}
		out.err = rows.Scan(&out.ordinal, &out.previous, &out.settled)
		return out
	}
	refused := func(err error, state, message string) bool {
		code, text := syncDObserveError(err)
		return code == state && text == message
	}

	run("Catalog/Attributes", func(t *testing.T) {
		// The owner, the security, the search path and the other attributes
		// of the reserve are the stage's, read from the catalog.
		const attributes = `SELECT concat_ws('/', pg_get_userbyid(p.proowner), p.prosecdef, p.proconfig::text, p.provolatile,
			p.proparallel, p.proleakproof, p.proisstrict, l.lanname) FROM pg_proc p JOIN pg_language l ON l.oid = p.prolang
			WHERE p.oid = $1::regprocedure`
		var reserveAttrs, stageAttrs string
		syncDAssert(t, ownerConn.QueryRowContext(ctx, attributes, schema+"."+reserveSig).Scan(&reserveAttrs) == nil &&
			ownerConn.QueryRowContext(ctx, attributes, schema+"."+stageSig).Scan(&stageAttrs) == nil,
			"reserve sql routine attributes unavailable")
		syncDAssert(t, reserveAttrs == stageAttrs && reserveAttrs == owner+"/t/{\"search_path=pg_catalog, "+schema+", pg_temp\"}/v/u/f/f/plpgsql",
			"reserve sql routine attributes are not the stage's")
	})

	run("Catalog/Privileges", func(t *testing.T) {
		// As installed the reserve's ACL is the stage's (owner only). The
		// owner then grants the inbound entries to the inbound login only
		// (SPEC3:682: the source login has no reserve), and every role holds
		// EXECUTE exactly as granted.
		const acl = "SELECT coalesce(proacl::text, '') FROM pg_proc WHERE oid = $1::regprocedure"
		var reserveACL, stageACL string
		syncDAssert(t, ownerConn.QueryRowContext(ctx, acl, schema+"."+reserveSig).Scan(&reserveACL) == nil &&
			ownerConn.QueryRowContext(ctx, acl, schema+"."+stageSig).Scan(&stageACL) == nil, "reserve sql routine ACL unavailable")
		syncDAssert(t, reserveACL == stageACL && reserveACL == "{"+owner+"="+"X/"+owner+"}", "reserve sql installed ACL is not the stage's")
		for _, sig := range []string{reserveSig, stageSig, observeSig, openSig} {
			_, err := ownerConn.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION "+schema+"."+sig+" TO "+inbound)
			syncDAssert(t, err == nil, "reserve sql execute grant to inbound failed")
		}
		for _, role := range []string{owner, server, worker, inbound, source} {
			var has bool
			err := ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1, $2::regprocedure, 'EXECUTE')`,
				role, schema+"."+reserveSig).Scan(&has)
			syncDAssert(t, err == nil && has == (role == owner || role == inbound), "reserve sql EXECUTE of "+role+" is not the granted one")
		}
	})

	run("Authorized/InboundReserve", func(t *testing.T) {
		// The inbound login's real chain: open, observe `absent`, stage,
		// reserve. The images are read inside the login's transaction by a
		// routine the owner creates for this leaf (SECURITY DEFINER,
		// executable by the login only): the stage's relations and the three
		// stream relations are unchanged by the reserve, the capsule moves to
		// reserved with ordinal 1 and the zero predecessor, and the commit is
		// refused by the completion trigger.
		_, err := ownerConn.ExecContext(ctx, "CREATE FUNCTION "+schema+"."+probeSig+
			" RETURNS text LANGUAGE sql STABLE SECURITY DEFINER SET search_path TO pg_catalog, "+schema+", pg_temp AS $probe$ SELECT "+
			strings.TrimPrefix(syncDStageImageQuery, "SELECT ")+" || ' ' || ("+syncDReserveStreamQuery+
			") || ' ' || (SELECT string_agg(manifest_version::jsonb->>'phase' || ' ' || coalesce((manifest_version::jsonb->'reservation')::text, 'null'), ',')"+
			" FROM sync_writer_capabilities WHERE account_id = $1 AND NOT enabled AND capability LIKE '$d/open/%') $probe$")
		syncDAssert(t, err == nil, "reserve sql owner could not create the image probe")
		defer func() { _, _ = ownerConn.ExecContext(ctx, "DROP FUNCTION "+schema+"."+probeSig) }()
		_, err = ownerConn.ExecContext(ctx, "REVOKE ALL ON FUNCTION "+schema+"."+probeSig+" FROM PUBLIC")
		syncDAssert(t, err == nil, "reserve sql owner could not revoke the image probe from PUBLIC")
		_, err = ownerConn.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION "+schema+"."+probeSig+" TO "+inbound)
		syncDAssert(t, err == nil, "reserve sql owner could not grant the image probe")
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "reserve sql inbound reserve transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f, in := staged(t, tx, "reserve sql inbound reserve")
		image := func(site string) (string, string) {
			var raw string
			syncDAssert(t, tx.QueryRowContext(ctx, "SELECT "+schema+".reserve_image_probe($1)", account).Scan(&raw) == nil, site+": image unavailable")
			cut := strings.LastIndex(raw, "] ")
			syncDAssert(t, cut > 0, site+": image malformed")
			return raw[:cut+1], raw[cut+2:]
		}
		rowsBefore, capsuleBefore := image("reserve sql inbound reserve before")
		syncDAssert(t, strings.HasPrefix(capsuleBefore, "staged "), "reserve sql the binding was not staged before the reserve")
		out := reserve(f, in, tx)
		syncDAssert(t, out.err == nil && out.ordinal == 1 && out.previous == syncDRsvZeroHex,
			"reserve sql inbound login's reserve did not return ordinal 1 and the zero predecessor")
		rowsAfter, capsuleAfter := image("reserve sql inbound reserve after")
		syncDAssert(t, rowsAfter == rowsBefore && strings.HasSuffix(rowsAfter, "[[], [], []]"),
			"reserve sql the inbound login's reserve wrote a row")
		var reservation map[string]any
		syncDAssert(t, strings.HasPrefix(capsuleAfter, "reserved ") &&
			json.Unmarshal([]byte(strings.TrimPrefix(capsuleAfter, "reserved ")), &reservation) == nil &&
			reservation["ordinal"] == "1" && reservation["settled_at"] == out.settled && reservation["stream"] == syncDRsvStream &&
			reservation["previous_prefix"] == syncDRsvZeroHex && reservation["branch"] == "ordinary",
			"reserve sql the inbound login's reservation is not the returned coordinate")
		code, text := syncDObserveError(tx.Commit())
		syncDAssert(t, code == "D0003" && text == syncDObsIncomplete, "reserve sql inbound login's reserved binding was not refused at commit")
	})

	for _, who := range []struct{ name, role string }{{"Source", source}, {"Application", server}} {
		run("WithoutExecute/"+who.name, func(t *testing.T) {
			// A login without EXECUTE on the reserve is refused before the
			// routine runs: 42501, and its transaction holds no binding.
			tx, err := conns[who.role].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
			syncDAssert(t, err == nil, "reserve sql "+who.name+" transaction did not begin")
			defer func() { _ = tx.Rollback() }()
			f := syncDBindingFixture{t: t, tx: tx, account: account, realm: realm, agent: agent, xid: 1, pid: 1}
			out := reserve(f, newSyncDOpenInput(account, realm, agent, syncDOp, "inbound"), tx)
			syncDAssert(t, syncTestSQLState(out.err) == "42501", "reserve sql "+who.name+" login's reserve was not refused 42501")
		})
	}

	run("InspectWithoutNew/Reserve", func(t *testing.T) {
		// The owner disables the login's new right after the stage; the
		// reserve of the ordinary class needs it (R5).
		const toggle = `UPDATE sync_writer_capabilities SET enabled=$3 WHERE account_id=$1 AND principal=$2
			AND capability='preferences.d.new'`
		tx, err := conns[inbound].BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, "reserve sql inspect-only transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f, in := staged(t, tx, "reserve sql inspect-only")
		_, err = ownerConn.ExecContext(ctx, toggle, account, inbound, false)
		syncDAssert(t, err == nil, "reserve sql owner could not disable the new right")
		defer func() { _, _ = ownerConn.ExecContext(ctx, toggle, account, inbound, true) }()
		out := reserve(f, in, tx)
		syncDAssert(t, refused(out.err, "D0001", syncDRsvDenied), "reserve sql reserve without the new right was not refused D0001")
	})

	// A111 (RB B1, N11), A112 (N6): the application role and the inbound
	// login write none of the three stream relations directly. From the
	// catalog each role holds none of INSERT, UPDATE, DELETE and TRUNCATE
	// (for INSERT and UPDATE on no column either), and each of the four
	// statements is refused 42501; the assertions are counted, roles times
	// privileges times the two kinds.
	for _, rel := range []struct{ name, table, insert string }{
		{"AcceptanceCounter", "sync_acceptance_counter", "INSERT INTO %s (account_id,issuer_stream,last_accepted) VALUES ($1,'s',0)"},
		{"Outbox", "sync_publication_outbox", "INSERT INTO %s (account_id) VALUES ($1)"},
		{"Receipt", "sync_receipts", "INSERT INTO %s (account_id) VALUES ($1)"},
	} {
		run("DirectWrite/"+rel.name, func(t *testing.T) {
			table := schema + "." + rel.table
			statements := [][2]string{
				{"INSERT", fmt.Sprintf(rel.insert, table)},
				{"UPDATE", "UPDATE " + table + " SET account_id = $1 WHERE account_id = $1"},
				{"DELETE", "DELETE FROM " + table + " WHERE account_id = $1"},
				{"TRUNCATE", "TRUNCATE " + table},
			}
			asserted := 0
			for _, role := range []string{inbound, server} {
				who := map[string]string{inbound: "inbound login", server: "application role"}[role]
				for _, statement := range statements {
					var held bool
					err := ownerConn.QueryRowContext(ctx, "SELECT has_table_privilege($1, $2::regclass, $3)", role, table, statement[0]).Scan(&held)
					if err == nil && !held && (statement[0] == "INSERT" || statement[0] == "UPDATE") {
						err = ownerConn.QueryRowContext(ctx, "SELECT has_any_column_privilege($1, $2::regclass, $3)", role, table, statement[0]).Scan(&held)
					}
					syncDAssert(t, err == nil && !held, "reserve sql "+who+" holds "+statement[0]+" on the "+rel.name+" relation")
					asserted++
				}
				for _, statement := range statements {
					args := []any{account}
					if statement[0] == "TRUNCATE" {
						args = nil
					}
					_, err := conns[role].ExecContext(ctx, statement[1], args...)
					syncDAssert(t, syncTestSQLState(err) == "42501", "reserve sql "+who+"'s "+statement[0]+" of the "+rel.name+" relation was not refused 42501")
					asserted++
				}
			}
			syncDAssert(t, asserted == 2*4*2, "reserve sql the direct-write assertions of the "+rel.name+" relation are not two roles times four privileges times two")
		})
	}

	run("DirectWrite/CapturedPreference", func(t *testing.T) {
		// A112 N2: the application role holds the four rights on its own
		// preference relation (V3:509); over an existing row of a captured
		// account its UPDATE, DELETE and TRUNCATE are refused by the writer
		// guard (0003:24-40, :86-96), and the row is unchanged after each.
		table := schema + ".agent_dashboard_preferences"
		var rowBefore string
		syncDAssert(t, ownerConn.QueryRowContext(ctx, "SELECT to_jsonb(p)::text FROM "+table+" p WHERE account_id=$1", captured).Scan(&rowBefore) == nil,
			"reserve sql the captured preference row is unavailable")
		asserted := 0
		for _, statement := range [][2]string{
			{"UPDATE", "UPDATE " + table + " SET prefs='{\"schema\":\"changed\"}' WHERE account_id = $1"},
			{"DELETE", "DELETE FROM " + table + " WHERE account_id = $1"},
			{"TRUNCATE", "TRUNCATE " + table},
		} {
			var held bool
			err := ownerConn.QueryRowContext(ctx, "SELECT has_table_privilege($1, $2::regclass, $3)", server, table, statement[0]).Scan(&held)
			syncDAssert(t, err == nil && held, "reserve sql the application role does not hold "+statement[0]+" on its preference relation")
			args := []any{captured}
			if statement[0] == "TRUNCATE" {
				args = nil
			}
			_, err = conns[server].ExecContext(ctx, statement[1], args...)
			syncDAssert(t, refused(err, "P0001", syncDStgGuard), "reserve sql the application role's "+statement[0]+" of a captured preference row was not refused by the writer guard")
			var rowAfter string
			syncDAssert(t, ownerConn.QueryRowContext(ctx, "SELECT to_jsonb(p)::text FROM "+table+" p WHERE account_id=$1", captured).Scan(&rowAfter) == nil &&
				rowAfter == rowBefore, "reserve sql the captured preference row changed after the application role's "+statement[0])
			asserted++
		}
		syncDAssert(t, asserted == 3, "reserve sql the captured preference assertions are not three")
	})

	run("Memberships/NoWriteByRoleChange", func(t *testing.T) {
		// A112 N7: a write right the login could reach only by a role change
		// (SET ROLE to a role it is a member of, inherited or not). The leaf
		// walks the memberships of the inbound login and of the application
		// role from the catalog, every role reachable at any depth, and
		// requires that none holds INSERT, UPDATE, DELETE or TRUNCATE on the
		// three stream relations or the seven relations of the stage.
		const reach = `WITH RECURSIVE r(oid) AS (SELECT oid FROM pg_roles WHERE rolname = $1
			UNION SELECT m.roleid FROM pg_auth_members m JOIN r ON m.member = r.oid)
			SELECT array_agg(pg_get_userbyid(oid) ORDER BY pg_get_userbyid(oid)) FROM r`
		relations := []string{"sync_acceptance_counter", "sync_publication_outbox", "sync_receipts", "sync_operations",
			"sync_operation_payloads", "sync_tx_admissions", "sync_tx_touches", "sync_bundles", "sync_bundle_operations",
			"sync_finalized_counter"}
		checked := 0
		for _, start := range []string{inbound, server} {
			var reached []string
			var raw string
			err := ownerConn.QueryRowContext(ctx, "SELECT ("+reach+")::text", start).Scan(&raw)
			syncDAssert(t, err == nil, "reserve sql the memberships of "+start+" could not be walked")
			reached = strings.Split(strings.Trim(raw, "{}"), ",")
			syncDAssert(t, len(reached) >= 1 && strings.Contains(raw, start), "reserve sql the walk did not start at the role itself")
			for _, role := range reached {
				for _, rel := range relations {
					for _, privilege := range []string{"INSERT", "UPDATE", "DELETE", "TRUNCATE"} {
						var held bool
						err := ownerConn.QueryRowContext(ctx, "SELECT has_table_privilege($1, $2::regclass, $3)",
							strings.Trim(role, `"`), schema+"."+rel, privilege).Scan(&held)
						syncDAssert(t, err == nil && !held, "reserve sql a role reachable from "+start+" holds "+privilege+" on "+rel)
						checked++
					}
				}
			}
			// The login cannot change to the owner, the one role that writes.
			_, err = conns[start].ExecContext(ctx, "SET ROLE "+pgx.Identifier{owner}.Sanitize())
			syncDAssert(t, syncTestSQLState(err) == "42501", "reserve sql "+start+" could change to the owner role")
		}
		syncDAssert(t, checked >= 2*len(relations)*4, "reserve sql the membership walk checked fewer than two roles' privileges")
	})

	run("Teardown", func(t *testing.T) {
		for role, conn := range conns {
			syncDAssert(t, conn.Close() == nil, "reserve sql teardown did not close connection for "+role)
			syncDAssert(t, dbs[role].Close() == nil, "reserve sql teardown did not close database for "+role)
		}
		st.Close()
		syncDAssert(t, admin.Close() == nil, "reserve sql teardown did not close the administrative connection")
	})

	for _, path := range expected {
		if !visited[path] {
			t.Fatal("reserve sql expected leaf did not complete: " + path)
		}
	}
	if len(visited) != len(expected) {
		t.Fatal("reserve sql completed leaf count mismatch")
	}
	completed = true
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("reserve sql procedure contract did not complete")
	}
}
