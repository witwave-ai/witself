package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/testenv"
)

func TestSyncPrincipalDProcedureContract(t *testing.T) {
	var unavailable, completed bool
	// The replay runs only BindSQL in its child, so it never recurses.
	t.Run("StoreJobSetting", syncDStoreJobSettingReplay)
	t.Run("BindSQL", func(t *testing.T) {
		const prefix = "TestSyncPrincipalDProcedureContract/BindSQL/"
		expected := strings.Fields(syncDPrincipalLeafPaths)
		draft := testenv.DisposableCluster(t)
		if draft == nil {
			for _, path := range expected {
				t.Run(strings.TrimPrefix(path, prefix), func(t *testing.T) { t.Skip("NOT RUN disposable_cluster_unavailable") })
			}
			unavailable = true
			t.Skip("NOT RUN disposable_cluster_unavailable")
		}
		selected := testenv.DisposableCluster(t)
		if selected == nil {
			t.Fatal("bind sql selected fixture allocation failed")
		}
		unselected := testenv.DisposableCluster(t)
		if unselected == nil {
			t.Fatal("bind sql unselected fixture allocation failed")
		}
		visited := make(map[string]bool)
		run := func(name string, check func(*testing.T)) {
			t.Run(name, func(t *testing.T) {
				check(t)
				syncDAssert(t, !t.Failed() && !visited[t.Name()], "bind sql role leaf failed or completed twice")
				visited[t.Name()] = true
			})
		}

		ctx := context.Background()
		const schema = "witself_admission_roles"
		base, err := sql.Open("pgx", os.Getenv("WITSELF_TEST_DATABASE_URL"))
		if err != nil {
			t.Fatal("bind sql fixture catalog open failed")
		}
		var created []string
		canonical := syncPrincipalRoleNames()
		inbound, source, peer, outsider := draft.Database()+"_d", draft.Database()+"_a", draft.Database()+"_peer", draft.Database()+"_outside"
		roles := append(canonical, inbound, source, peer, outsider)
		shared := make(map[string]bool)
		clean := func() bool {
			ok := true
			for _, fixture := range []*testenv.DisposablePostgresCluster{draft, selected, unselected} {
				ok = fixture.Close() == nil && ok
			}
			pending := created[:0]
			for _, role := range created {
				if shared[role] {
					t.Error("bind sql cleanup refused shared role")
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
				t.Error("bind sql fixture cleanup failed")
			}
			_ = base.Close()
		})
		owner := string(SyncPrincipalOwner)
		// Canonical roles are cluster-wide and may already belong to the package
		// fixture. Keep their attributes intact and record only our own CREATEs.
		for _, role := range canonical {
			var exists bool
			if base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&exists) != nil {
				t.Fatal("bind sql canonical role lookup failed")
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
				t.Fatal("bind sql canonical role creation failed")
			}
			created = append(created, role)
		}
		logins := make(map[string]string)
		for _, role := range roles[len(canonical):] {
			logins[role] = rand.Text()
			if _, err := base.ExecContext(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()+
				" LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS PASSWORD '"+logins[role]+"'"); err != nil {
				t.Fatal("bind sql fixture login role creation failed")
			}
			created = append(created, role)
		}

		run("OrdinarySelectedStartup", func(t *testing.T) {
			st, db := syncDPrincipalFixture(t, selected, schema)
			syncDAssert(t, st.MigrateContext(ctx) == nil, "bind sql selected core migration failed")
			syncDAssert(t, st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) == nil, "bind sql selected capture selection failed")
			syncDAssert(t, st.MigrateSync(ctx) == nil, "bind sql selected v3 migration failed")
			syncDAssert(t, st.VerifySyncPrincipals(ctx) == nil, "bind sql selected v3 principal verification failed")
			syncDAssert(t, assertSyncDAdmissionCatalog(ctx, db, schema, false), "bind sql ordinary selected startup changed the binding catalog")
		})
		run("OrdinaryUnselectedStartup", func(t *testing.T) {
			st, db := syncDPrincipalFixture(t, unselected, schema)
			census := func() string {
				var value string
				syncDAssert(t, db.QueryRowContext(ctx, `SELECT pg_catalog.jsonb_build_array(
					(SELECT pg_catalog.jsonb_agg(c.oid ORDER BY c.oid) FROM pg_catalog.pg_class c
					JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1),
					(SELECT pg_catalog.jsonb_agg(p.oid ORDER BY p.oid) FROM pg_catalog.pg_proc p
					JOIN pg_catalog.pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname=$1),
					(SELECT pg_catalog.jsonb_agg(t.oid ORDER BY t.oid) FROM pg_catalog.pg_trigger t
					JOIN pg_catalog.pg_class c ON c.oid=t.tgrelid
					JOIN pg_catalog.pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname=$1))::text`, schema).Scan(&value) == nil,
					"bind sql unselected startup catalog census failed")
				return value
			}
			// Establish the core schema so the census measures ordinary startup
			// on a store that has never selected sync.
			syncDAssert(t, st.MigrateContext(ctx) == nil, "bind sql unselected initial core migration failed")
			before := census()
			syncDAssert(t, st.MigrateContext(ctx) == nil, "bind sql unselected repeated core migration failed")
			syncDAssert(t, census() == before, "bind sql unselected startup changed the schema catalog")
			syncDAssert(t, !st.syncCaptureSelected.Load(), "bind sql ordinary unselected startup selected sync capture")
			var absent bool
			syncDAssert(t, db.QueryRowContext(ctx, `SELECT pg_catalog.to_regclass('witself_sync_schema_version') IS NULL`).Scan(&absent) == nil,
				"bind sql unselected ledger lookup failed")
			syncDAssert(t, absent, "bind sql unselected startup installed the sync ledger")
		})

		st, admin := syncDPrincipalFixture(t, draft, schema)
		if st.MigrateContext(ctx) != nil {
			t.Fatal("bind sql draft core migration failed")
		}
		if st.SelectSyncCapture(runtimeconfig.Config{Local: true, SyncSchema: true}) != nil {
			t.Fatal("bind sql draft capture selection failed")
		}
		if st.VerifySyncPrincipals(ctx) != nil {
			t.Fatal("bind sql draft principal verification failed")
		}
		if st.MigrateSync(ctx) != nil {
			t.Fatal("bind sql draft sync migration failed")
		}
		_, err = admin.ExecContext(ctx, "ALTER SCHEMA "+schema+" OWNER TO "+owner)
		if err != nil {
			t.Fatal("bind sql draft schema ownership transfer failed")
		}
		_, err = admin.ExecContext(ctx, "GRANT USAGE ON SCHEMA "+schema+" TO "+strings.Join([]string{inbound, source, peer, outsider}, ","))
		if err != nil {
			t.Fatal("bind sql draft schema usage grant failed")
		}
		registerSyncDDisposableFixture(t, admin, draft)
		syncDPrincipalInstallationLeaves(t, admin, schema, outsider, run)
		closeRoles := syncDPrincipalChecks(t, run, draft, schema, roles, logins)
		run("Teardown", func(t *testing.T) {
			syncDAssert(t, closeRoles(), "bind sql teardown did not close the role connections")
			st.Close()
			syncDAssert(t, admin.Close() == nil, "bind sql teardown did not close the administrative connection")
			owned := append([]string(nil), created...)
			syncDAssert(t, clean(), "bind sql teardown did not remove the disposable fixtures")
			var gone bool
			syncDAssert(t, base.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT FROM pg_roles WHERE rolname=ANY($1::text[]))
				AND NOT EXISTS(SELECT FROM pg_database WHERE datname=ANY($2::text[]))`, owned,
				[]string{draft.Database(), selected.Database(), unselected.Database()}).Scan(&gone) == nil && gone,
				"bind sql teardown left a fixture role or database")
			for role := range shared {
				var remains bool
				syncDAssert(t, base.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM pg_roles WHERE rolname=$1)", role).Scan(&remains) == nil && remains,
					"bind sql teardown removed a shared canonical role")
			}
		})
		for _, path := range expected {
			if !visited[path] {
				t.Fatal("bind sql expected leaf did not complete")
			}
		}
		if len(visited) != len(expected) {
			t.Fatal("bind sql completed leaf count mismatch")
		}
		completed = true
	})
	// A32: without the disposable selector the restricted-role proof is NOT RUN,
	// whatever else is set (the ordinary store job sets the package database).
	if unavailable && os.Getenv("WITSELF_TEST_DISPOSABLE_CLUSTER") != "1" {
		t.Skip("NOT RUN disposable_cluster_unavailable")
	}
	if !completed {
		t.Fatal("bind sql procedure contract did not complete")
	}
	t.Run("ReadSQL", syncDReadSQLContextRoleParent)
	t.Run("ReadSQLPrefix", syncDReadSQLPrefixRoleParent)
	t.Run("ReadSQLOrdinary", syncDReadSQLOrdinaryRoleParent)
	t.Run("ReadSQLVerifier", syncDReadSQLVerifierRoleParent)
	t.Run("ReadSQLReuse", syncDReadSQLReuseRoleParent)
	t.Run("ObserveSQL", syncDObserveSQLRoleParent)
	t.Run("ObserveSQL2", syncDObserve2SQLRoleParent)
	t.Run("ObserveSQL3", syncDObserve3SQLRoleParent)
	t.Run("StageSQL", syncDStageSQLRoleParent)
	t.Run("ReserveSQL", syncDReserveSQLRoleParent)
	t.Run("FinishSQL", syncDFinishSQLRoleParent)
}

// syncDPrincipalLeafPaths lists the restricted-role leaves of the BindSQL parent.
const syncDPrincipalLeafPaths = `
TestSyncPrincipalDProcedureContract/BindSQL/OrdinarySelectedStartup
TestSyncPrincipalDProcedureContract/BindSQL/OrdinaryUnselectedStartup
TestSyncPrincipalDProcedureContract/BindSQL/Install/RelationOwner
TestSyncPrincipalDProcedureContract/BindSQL/Install/UnauthorizedOwner
TestSyncPrincipalDProcedureContract/BindSQL/Install/NamespaceOwner
TestSyncPrincipalDProcedureContract/BindSQL/Install/ExtraACL
TestSyncPrincipalDProcedureContract/BindSQL/Install/RoutineOwner
TestSyncPrincipalDProcedureContract/BindSQL/Install/OtherInstaller
TestSyncPrincipalDProcedureContract/BindSQL/Namespace
TestSyncPrincipalDProcedureContract/BindSQL/PublicExecute/EffectiveACL
TestSyncPrincipalDProcedureContract/BindSQL/OrdinaryRuntime/Server
TestSyncPrincipalDProcedureContract/BindSQL/OrdinaryRuntime/Worker
TestSyncPrincipalDProcedureContract/BindSQL/ACL
TestSyncPrincipalDProcedureContract/BindSQL/PeerSession/SessionPredicate
TestSyncPrincipalDProcedureContract/BindSQL/ForeignAccount/AccountPredicate
TestSyncPrincipalDProcedureContract/BindSQL/AuthorizedOpen/Inbound
TestSyncPrincipalDProcedureContract/BindSQL/AuthorizedOpen/Repeat
TestSyncPrincipalDProcedureContract/BindSQL/AuthorizedOpen/Rollback
TestSyncPrincipalDProcedureContract/BindSQL/SourceOnly/Open
TestSyncPrincipalDProcedureContract/BindSQL/SourceOnly/NoInspect
TestSyncPrincipalDProcedureContract/BindSQL/SourceOnly/UsedID
TestSyncPrincipalDProcedureContract/BindSQL/SourceOnly/OriginalWriterUnderD
TestSyncPrincipalDProcedureContract/BindSQL/ForeignAccount/SecondOpenOtherOperation
TestSyncPrincipalDProcedureContract/BindSQL/ForeignAccount/SameAccountOtherOperation
TestSyncPrincipalDProcedureContract/BindSQL/ForeignAccount/AfterImmediate
TestSyncPrincipalDProcedureContract/BindSQL/StaleTransaction
TestSyncPrincipalDProcedureContract/BindSQL/WrongBackend
TestSyncPrincipalDProcedureContract/BindSQL/RevokedCapability/EnabledPredicate
TestSyncPrincipalDProcedureContract/BindSQL/RevokedCapability/OriginalCapability
TestSyncPrincipalDProcedureContract/BindSQL/RevokedCapability/AfterLastRequire
TestSyncPrincipalDProcedureContract/BindSQL/TempShadow/Proconfig
TestSyncPrincipalDProcedureContract/BindSQL/DirectEvidenceInsert/Insert
TestSyncPrincipalDProcedureContract/BindSQL/DirectEvidenceInsert/Update
TestSyncPrincipalDProcedureContract/BindSQL/DirectEvidenceInsert/Delete
TestSyncPrincipalDProcedureContract/BindSQL/DirectEvidenceInsert/Copy
TestSyncPrincipalDProcedureContract/BindSQL/OtherKind/SQLDispatch
TestSyncPrincipalDProcedureContract/BindSQL/PrivateHelper/Require
TestSyncPrincipalDProcedureContract/BindSQL/PrivateHelper/Trigger
TestSyncPrincipalDProcedureContract/BindSQL/PrivateHelper/RequireAfterOpen
TestSyncPrincipalDProcedureContract/BindSQL/PrivateHelper/TriggerAfterOpen
TestSyncPrincipalDProcedureContract/BindSQL/Teardown`

func syncDPrincipalFixture(t *testing.T, fixture *testenv.DisposablePostgresCluster, schema string) (*Store, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	dsn := syncDPrincipalDSN(t, fixture.AdminDSN(), schema, "", "")
	db := syncDPrincipalDB(t, dsn, "")
	if _, err := db.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal("bind sql fixture schema creation failed")
	}
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal("bind sql fixture store open failed")
	}
	t.Cleanup(st.Close)
	return st, db
}

func syncDPrincipalDB(t *testing.T, dsn, assumedRole string) *sql.DB {
	t.Helper()
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("bind sql fixture connection configuration failed")
	}
	db := stdlib.OpenDB(*config, stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
		if assumedRole != "" {
			if _, err := conn.Exec(ctx, "SET SESSION AUTHORIZATION "+pgx.Identifier{assumedRole}.Sanitize()); err != nil {
				return errSyncDSessionAuthorization
			}
		}
		return nil
	}))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func syncDPrincipalDSN(t *testing.T, dsn, schema, role, key string) string {
	t.Helper()
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("bind sql fixture connection url parse failed")
	}
	if role != "" {
		u.User = url.UserPassword(role, key)
	}
	query := u.Query()
	query.Set("search_path", schema+",public")
	u.RawQuery = query.Encode()
	return u.String()
}

var errSyncDSessionAuthorization = errors.New("bind sql canonical session authorization refused")

func syncDPrincipalChecks(t *testing.T, run func(string, func(*testing.T)), fixture *testenv.DisposablePostgresCluster,
	schema string, roles []string, logins map[string]string,
) func() bool {
	t.Helper()
	ctx := context.Background()
	owner, server, worker := string(SyncPrincipalOwner), string(SyncPrincipalServer), string(SyncPrincipalWorker)
	extra := roles[len(roles)-4:]
	inbound, source, peer, outsider := extra[0], extra[1], extra[2], extra[3]
	dbs, conns := make(map[string]*sql.DB), make(map[string]*sql.Conn)
	for _, role := range append([]string{owner, server, worker}, extra...) {
		login, assumedRole := role, ""
		key, freshLogin := logins[role]
		if !freshLogin {
			// Reuse the canonical roles without changing their login settings.
			login, assumedRole = "", role
		}
		db := syncDPrincipalDB(t, syncDPrincipalDSN(t, fixture.AdminDSN(), schema, login, key), assumedRole)
		conn, err := db.Conn(ctx)
		if errors.Is(err, errSyncDSessionAuthorization) {
			t.Fatal("bind sql canonical session authorization failed")
		}
		if err != nil {
			t.Fatal("bind sql restricted connection open failed")
		}
		t.Cleanup(func() { _ = conn.Close() })
		var session, current string
		if conn.QueryRowContext(ctx, "SELECT session_user, current_user").Scan(&session, &current) != nil {
			t.Fatal("bind sql restricted session identity lookup failed")
		}
		if session != role || current != role {
			t.Fatal("bind sql restricted session identity mismatch")
		}
		dbs[role], conns[role] = db, conn
	}
	ownerConn := conns[owner]
	const account, realm, agent = "draft-account", "draft-realm", "draft-agent"
	const otherAccount, otherRealm, otherAgent = "other-account", "other-realm", "other-agent"
	tx, err := ownerConn.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal("bind sql seed transaction begin failed")
	}
	defer func() { _ = tx.Rollback() }()
	syncDSeed(t, tx, "restricted inbound principal fixture", account, realm, agent, inbound)
	syncDSeed(t, tx, "restricted source principal fixture", otherAccount, otherRealm, otherAgent, source)
	openRoles := syncDPrincipalOpenFixture{
		ctx: ctx, schema: schema, owner: ownerConn, writer: dbs[owner],
		inbound: conns[inbound], source: conns[source], peer: conns[peer],
		inboundRole: inbound, sourceRole: source,
		inboundInput: newSyncDOpenInput(account, realm, agent, syncDOp, "inbound"),
		sourceInput:  newSyncDOpenInput(otherAccount, otherRealm, otherAgent, syncDOp, "source"),
	}
	openRoles.seed(t, tx)
	if _, err := tx.ExecContext(ctx, `INSERT INTO sync_writer_capabilities
		(account_id,principal,capability,manifest_version,enabled,capture_epoch)
		SELECT account_id, role, capability, coverage_manifest_version, true, capture_epoch
		FROM sync_capture CROSS JOIN unnest($2::text[]) AS r(role) WHERE account_id=$1`,
		account, []string{owner, server, worker}); err != nil {
		t.Fatal("bind sql runtime capability seeding failed")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO sync_writer_capabilities
		(account_id,principal,capability,manifest_version,enabled,capture_epoch)
		SELECT account_id, session_user, 'preferences.d.inspect', coverage_manifest_version, true, capture_epoch
		FROM sync_capture WHERE account_id=$1`, account); err != nil {
		t.Fatal("bind sql owner capability seeding failed")
	}
	if tx.Commit() != nil {
		t.Fatal("bind sql seed transaction commit failed")
	}
	// A79: the draft's one new relation, the unique index of the refusal
	// row's coordinate, is not a predecessor object, and an index carries no
	// ACL of its own; every predecessor relation stays in the census.
	acl := func() (string, error) {
		var old string
		err := ownerConn.QueryRowContext(ctx, `SELECT jsonb_build_array(n.nspacl,
			(SELECT jsonb_object_agg(c.oid::text,c.relacl) FROM pg_class c WHERE c.relnamespace=n.oid
			 AND c.relname <> 'sync_reuse_refusals_coordinate_key'),
			(SELECT jsonb_object_agg(p.oid::text,p.proacl) FROM pg_proc p
			 WHERE p.pronamespace=n.oid AND left(p.proname,7)<>'sync_d_'))::text
			FROM pg_namespace n WHERE n.nspname=$1`, schema).Scan(&old)
		return old, err
	}
	oldACL, err := acl()
	if err != nil {
		t.Fatal("bind sql initial acl census failed")
	}
	registerSyncDDisposableFixture(t, dbs[owner], fixture)
	loadSyncDAdmissionDraft(t, dbs[owner], schema, true)
	run("Namespace", func(t *testing.T) {
		syncDAssert(t, assertSyncDAdmissionCatalog(ctx, ownerConn, schema, true), "bind sql canonical namespace catalog differs")
	})

	const preflightSignature = "sync_d_preflight(text,bytea,text,text,text)"
	const openSignature = "sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)"
	matrix := func(t *testing.T, armed bool) {
		for _, role := range roles {
			for _, sig := range []string{preflightSignature, openSignature, "sync_d_require(text,bytea,bigint,integer,text)", "sync_d_binding_end_fn()"} {
				var execute, grant bool
				err := ownerConn.QueryRowContext(ctx, `SELECT has_function_privilege($1::name,$2::text,'EXECUTE'),
					has_function_privilege($1::name,$2::text,'EXECUTE WITH GRANT OPTION')`, role, schema+"."+sig).Scan(&execute, &grant)
				callable := sig == preflightSignature || sig == openSignature
				allowed := role == owner || (armed && callable && (role == inbound || role == source || role == peer))
				syncDAssert(t, err == nil, "bind sql function privilege lookup failed")
				syncDAssert(t, execute == allowed, "bind sql effective function execute privilege differs")
				syncDAssert(t, grant == (role == owner), "bind sql effective function execute grant option differs")
			}
		}
		currentACL, err := acl()
		syncDAssert(t, err == nil && currentACL == oldACL, "bind sql role checks changed predecessor ACLs")
	}
	// Each call passes its own fatal text (A34).
	preflight := func(t *testing.T, role, account, realm, agent, state, failure string) {
		var projected int
		err := conns[role].QueryRowContext(ctx, "SELECT 1 FROM "+schema+".sync_d_preflight($1,decode($2,'hex'),'inbound',$3,$4)",
			account, syncDOp, realm, agent).Scan(&projected)
		if state == "" {
			syncDAssert(t, err == nil && projected == 1, failure)
		} else {
			syncDAssert(t, syncTestSQLState(err) == state && projected == 0, failure)
		}
	}
	before, err := syncDPrincipalPostimage(ownerConn)
	if err != nil {
		t.Fatal("bind sql initial state census failed")
	}
	unchanged := func(t *testing.T) {
		after, err := syncDPrincipalPostimage(ownerConn)
		syncDAssert(t, err == nil && after == before, "bind sql restricted call changed persisted evidence")
	}
	run("PublicExecute/EffectiveACL", func(t *testing.T) {
		matrix(t, false)
		preflight(t, outsider, account, realm, agent, "42501", "bind sql outsider preflight was not denied execute")
		openRoles.refused(t, conns[outsider], openRoles.inboundInput, "42501", "bind sql outsider open was not denied execute")
		unchanged(t)
	})
	for name, role := range map[string]string{"Server": server, "Worker": worker} {
		run("OrdinaryRuntime/"+name, func(t *testing.T) {
			preflight(t, role, account, realm, agent, "42501", "bind sql ordinary runtime preflight was not denied execute")
			openRoles.refused(t, conns[role], openRoles.inboundInput, "42501", "bind sql ordinary runtime open was not denied execute")
			tx, err := conns[role].BeginTx(ctx, nil)
			syncDAssert(t, err == nil, "bind sql ordinary runtime transaction did not begin")
			defer func() { _ = tx.Rollback() }()
			_, err = tx.ExecContext(ctx, "SELECT sync_admit($1,$2,'preferences.put')", account, role)
			syncDAssert(t, err == nil, "bind sql ordinary runtime could not execute v3 admit")
			syncDAssert(t, tx.Rollback() == nil, "bind sql ordinary runtime transaction did not roll back")
			unchanged(t)
		})
	}
	_, err = ownerConn.ExecContext(ctx, "GRANT EXECUTE ON FUNCTION "+schema+"."+preflightSignature+
		", "+schema+"."+openSignature+" TO "+strings.Join(extra[:3], ","))
	if err != nil {
		t.Fatal("bind sql public callable execute grants failed")
	}
	run("ACL", func(t *testing.T) { matrix(t, true) })
	run("PeerSession/SessionPredicate", func(t *testing.T) {
		preflight(t, peer, account, realm, agent, "D0001", "bind sql peer session preflight refusal differs")
		openRoles.refused(t, conns[peer], openRoles.inboundInput, "D0001", "bind sql peer session open refusal differs")
		preflight(t, inbound, account, realm, agent, "", "bind sql entitled session could not execute preflight beside the peer")
		unchanged(t)
	})
	run("ForeignAccount/AccountPredicate", func(t *testing.T) {
		preflight(t, inbound, otherAccount, realm, agent, "D0001", "bind sql foreign account with own target refusal differs")
		preflight(t, inbound, otherAccount, otherRealm, otherAgent, "D0001", "bind sql foreign account with its own target refusal differs")
		foreign := newSyncDOpenInput(otherAccount, otherRealm, otherAgent, syncDOp, "inbound")
		openRoles.refused(t, conns[inbound], foreign, "D0001", "bind sql foreign account open refusal differs")
		preflight(t, inbound, account, realm, agent, "", "bind sql entitled session could not execute preflight beside the foreign account")
		unchanged(t)
	})
	for name, call := range map[string]string{
		"Require": "sync_d_require($1,decode($2,'hex'),0,0,'preferences.d.inspect')",
		"Trigger": "sync_d_binding_end_fn()",
	} {
		run("PrivateHelper/"+name, func(t *testing.T) {
			for _, role := range extra[:3] {
				var args []any
				if name == "Require" {
					args = []any{account, syncDOp}
				}
				_, err := conns[role].ExecContext(ctx, "SELECT "+schema+"."+call, args...)
				syncDAssert(t, syncTestSQLState(err) == "42501", "bind sql private helper execute was not denied")
			}
			tx, err := ownerConn.BeginTx(ctx, nil)
			syncDAssert(t, err == nil, "bind sql owner private helper transaction did not begin")
			defer func() { _ = tx.Rollback() }()
			f := syncDBindingFixture{t: t, tx: tx, account: account, realm: realm, agent: agent}
			f.bind("inbound")
			if name == "Require" {
				f.phase("initial", "preferences.d.inspect", "restricted role require")
			}
			syncDAssert(t, tx.Commit() == nil, "bind sql owner private helper transaction did not commit")
			unchanged(t)
		})
	}
	openRoles.leaves(run)
	return func() bool {
		ok := true
		for role, conn := range conns {
			ok = conn.Close() == nil && ok
			ok = dbs[role].Close() == nil && ok
		}
		return ok
	}
}

func syncDPrincipalPostimage(owner *sql.Conn) (string, error) {
	var result string
	err := owner.QueryRowContext(context.Background(), `SELECT jsonb_build_array(
		(SELECT jsonb_agg(w ORDER BY account_id,principal,capability) FROM sync_writer_capabilities w),
		(SELECT jsonb_agg(c ORDER BY account_id) FROM sync_capture c),
		(SELECT jsonb_agg(to_jsonb(p) ORDER BY to_jsonb(p)) FROM agent_dashboard_preferences p),
		(SELECT jsonb_agg(to_jsonb(o) ORDER BY to_jsonb(o)) FROM sync_operations o),
		(SELECT jsonb_agg(to_jsonb(f) ORDER BY to_jsonb(f)) FROM sync_finalized_counter f),
		(SELECT jsonb_agg(to_jsonb(a) ORDER BY to_jsonb(a)) FROM sync_acceptance_counter a),
		(SELECT jsonb_agg(to_jsonb(t) ORDER BY to_jsonb(t)) FROM sync_tx_admissions t),
		(SELECT jsonb_agg(to_jsonb(t) ORDER BY to_jsonb(t)) FROM sync_tx_touches t),
		(SELECT jsonb_agg(to_jsonb(p) ORDER BY to_jsonb(p)) FROM sync_publication_outbox p),
		(SELECT jsonb_agg(to_jsonb(e) ORDER BY to_jsonb(e)) FROM sync_receipts e),
		(SELECT jsonb_agg(to_jsonb(r) ORDER BY to_jsonb(r)) FROM sync_reuse_refusals r))::text`).Scan(&result)
	return result, err
}
