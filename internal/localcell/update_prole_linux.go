package localcell

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"path/filepath"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const errUpdateProofRole fixedCause = "update_proof_role_unproved"

var updateProofGrants = [...]string{
	"GRANT CONNECT ON DATABASE witself TO " + updateProofRole,
	"GRANT USAGE ON SCHEMA public TO " + updateProofRole,
	"GRANT SELECT (id, version_id, is_applied) ON public.goose_db_version, public.witself_sync_schema_version TO " + updateProofRole,
	"GRANT SELECT (id, status, is_default) ON public.accounts TO " + updateProofRole,
}

func updateProofCreate(password string, deadline time.Time) string {
	return "CREATE ROLE " + updateProofRole + " LOGIN NOINHERIT NOSUPERUSER NOCREATEROLE NOCREATEDB NOREPLICATION NOBYPASSRLS CONNECTION LIMIT 2 PASSWORD '" +
		password + "' VALID UNTIL '" + deadline.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano) + "'"
}

// PostgreSQL's privilege predicates accept OID zero for PUBLIC. Ask the same
// predicate for each actor, including grant options and table-level rights
// that also apply to a column.
const updateProofRights = `WITH namespaces AS (
 SELECT oid, nspname FROM pg_namespace WHERE left(nspname,3)<>'pg_' AND nspname<>'information_schema'
), relations AS (
 SELECT c.oid, c.relname, c.relkind, n.nspname FROM pg_class c JOIN namespaces n ON n.oid=c.relnamespace
), rights(kind, object, col, priv, wanted, dangerous) AS (
 SELECT 'database', oid, 0::smallint, p, p='CONNECT', false
 FROM pg_database, unnest(ARRAY['CONNECT','CREATE','TEMPORARY']) p WHERE datname=current_database()
 UNION ALL SELECT 'schema', oid, 0, p, nspname='public' AND p='USAGE', p='CREATE'
 FROM namespaces, unnest(ARRAY['USAGE','CREATE']) p
 UNION ALL SELECT 'table', oid, 0, p, false, false
 FROM relations, unnest(ARRAY['SELECT','INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER']) p
 WHERE relkind IN ('r','p','v','m','f')
 UNION ALL SELECT 'column', r.oid, a.attnum, p, r.nspname='public' AND p='SELECT' AND (
   r.relname IN ('goose_db_version','witself_sync_schema_version') AND a.attname IN ('id','version_id','is_applied')
   OR r.relname='accounts' AND a.attname IN ('id','status','is_default')), false
 FROM relations r JOIN pg_attribute a ON a.attrelid=r.oid, unnest(ARRAY['SELECT','INSERT','UPDATE','REFERENCES']) p
 WHERE r.relkind IN ('r','p','v','m','f') AND a.attnum>0 AND NOT a.attisdropped
 UNION ALL SELECT 'sequence', oid, 0, p, false, false
 FROM relations, unnest(ARRAY['USAGE','SELECT','UPDATE']) p WHERE relkind='S'
 UNION ALL SELECT 'function', p.oid, 0, 'EXECUTE', false, p.prosecdef
 FROM pg_proc p JOIN namespaces n ON n.oid=p.pronamespace
 UNION ALL SELECT 'type', t.oid, 0, 'USAGE', false, false
 FROM pg_type t JOIN namespaces n ON n.oid=t.typnamespace
)
SELECT NOT EXISTS (
 SELECT FROM rights r
 CROSS JOIN LATERAL (VALUES (r.priv,r.wanted),(r.priv||' WITH GRANT OPTION',false)) right_to_check(priv,wanted)
 CROSS JOIN LATERAL (
   SELECT bool_or(allowed) FILTER (WHERE actor=proof.oid) AS actual,
          bool_or(allowed) FILTER (WHERE actor=0) AS shared
   FROM (VALUES (proof.oid),(0::oid)) actors(actor)
   CROSS JOIN LATERAL (SELECT CASE r.kind
     WHEN 'database' THEN has_database_privilege(actor,r.object,right_to_check.priv)
     WHEN 'schema' THEN has_schema_privilege(actor,r.object,right_to_check.priv)
     WHEN 'table' THEN has_table_privilege(actor,r.object,right_to_check.priv)
     WHEN 'column' THEN has_column_privilege(actor,r.object,r.col::smallint,right_to_check.priv)
     WHEN 'sequence' THEN has_sequence_privilege(actor,r.object,right_to_check.priv)
     WHEN 'function' THEN has_function_privilege(actor,r.object,right_to_check.priv)
     WHEN 'type' THEN has_type_privilege(actor,r.object,right_to_check.priv)
   END AS allowed) measured
 ) effective
 WHERE effective.actual IS NULL OR effective.shared IS NULL
    OR effective.actual<>(effective.shared OR right_to_check.wanted) OR (r.dangerous AND effective.shared)
) FROM pg_roles proof WHERE proof.rolname='` + updateProofRole + `'`

func updateProofBool(ctx context.Context, session *pgconn.PgConn, query string, args ...[]byte) bool {
	row := session.ExecParams(ctx, query, args, nil, nil, nil).Read()
	return row.Err == nil && len(row.Rows) == 1 && len(row.Rows[0]) == 1 && string(row.Rows[0][0]) == "t"
}

func validateUpdateProofRights(ctx context.Context, session *pgconn.PgConn) bool {
	return updateProofBool(ctx, session, updateProofRights)
}

type updateProofLogExec struct{ session *pgconn.PgConn }

func (e updateProofLogExec) Exec(ctx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	_, err := e.session.Exec(ctx, sql).ReadAll()
	return pgconn.CommandTag{}, err
}

const updateProofIdentity = `SELECT current_user=$1::name AND session_user=$1::name AND pg_catalog.current_database()=$2::name
 AND pg_catalog.current_setting('cluster_name')=$3 AND pg_catalog.current_setting('data_directory')=$4
 AND (extract(epoch FROM pg_catalog.pg_postmaster_start_time())*1000000)::bigint=$5::bigint
 AND pg_catalog.current_setting('hba_file')=$6 AND pg_catalog.inet_server_addr() IS NULL
 AND system_identifier::text=$7 FROM pg_catalog.pg_control_system()`

func (s updateStore) withUpdateProofAdmin(ctx context.Context, start updatePGStart, p updateLaunchedProcess, inc updatePGIncarnation, creating bool, use func(*pgconn.PgConn, func() bool) error) error {
	scope := start.intent.Scope
	if s.cold == nil || !updateProcessHolds(ctx, s) || start.intent.Attempt != p.Attempt || inc.Started <= 0 {
		return errUpdateProofRole
	}
	permit := readUpdatePermit(ctx, s.scope.Root, scope, p.Attempt)
	role := permit.Intent.Role
	if permit.State != updatePermitPermitted || permit.Binding.PID != p.PID || permit.Binding.Identity != p.Identity ||
		!isUpdatePGPermitRole(role) || creating && role != updatePGPermitRole(false) {
		return errUpdateProofRole
	}
	op := filepath.Dir(updatePermitDir(s.scope.Root, scope.Operation))
	profile := filepath.Join(op, updatePGConfigDir)
	endpoint := filepath.Join(profile, updatePGSocketDir)
	data := filepath.Join(op, "copy", "pg")
	socket, err := openUpdatePGDir(unix.AT_FDCWD, endpoint)
	if err != nil {
		return errUpdateProofRole
	}
	defer func() { _ = socket.Close() }()
	live := func() bool {
		working, err := processWorksIn(p.PID, data)
		return err == nil && working && updateSQLLive(p, inc, socket, endpoint) && updateProcessHolds(ctx, s)
	}
	config, err := updatePGClientConfig(start.password)
	if err != nil || !live() {
		return errUpdateProofRole
	}
	id, err := withUpdatePGSession(ctx, socket, config, p, func(session *pgconn.PgConn) error {
		if !updateProofBool(ctx, session, updateProofIdentity, []byte(config.User), []byte(config.Database),
			[]byte(updateSQLMarker(scope)), []byte(data), strconv.AppendInt(nil, inc.Started, 10),
			[]byte(filepath.Join(profile, updatePGHBAName(role == updatePGPermitRole(true)))), []byte(start.inventory.system)) || !live() {
			return errUpdateProofRole
		}
		if _, err := session.Exec(ctx, "SET search_path TO pg_catalog").ReadAll(); err != nil {
			return errUpdateProofRole
		}
		return use(session, func() bool { return live() && checkUpdatePGBackend(int(session.PID()), p.PID) })
	})
	if err != nil || id != inc.Socket || !live() {
		return errUpdateProofRole
	}
	return nil
}

const updateMigrationSessionsClear = `SELECT NOT EXISTS (
 SELECT FROM pg_catalog.pg_stat_activity WHERE pid<>pg_catalog.pg_backend_pid()
 AND (datid IS NOT NULL OR usesysid IS NOT NULL OR backend_type IN ('client backend','walsender')))`

func (s updateStore) waitUpdateMigrationSessions(ctx context.Context, start updatePGStart, p updateLaunchedProcess, inc updatePGIncarnation) error {
	return s.withUpdateProofAdmin(ctx, start, p, inc, true, func(session *pgconn.PgConn, live func() bool) error {
		return pollUpdateMigrationSessions(ctx, live, func(ctx context.Context) *pgconn.Result {
			// Autocommit gives each inquiry its own pg_stat_activity snapshot.
			return session.ExecParams(ctx, updateMigrationSessionsClear, nil, nil, nil, nil).Read()
		})
	})
}

func pollUpdateMigrationSessions(ctx context.Context, live func() bool, inquire func(context.Context) *pgconn.Result) error {
	for {
		if ctx.Err() != nil || !live() {
			return errUpdateProofRole
		}
		row := inquire(ctx)
		if !live() || ctx.Err() != nil || row.Err != nil || len(row.Rows) != 1 || len(row.Rows[0]) != 1 {
			return errUpdateProofRole
		}
		switch string(row.Rows[0][0]) {
		case "t":
			return nil
		case "f":
		default:
			return errUpdateProofRole
		}
		select {
		case <-ctx.Done():
			return errUpdateProofRole
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (s updateStore) createUpdateProofRole(ctx context.Context, start updatePGStart, p updateLaunchedProcess, inc updatePGIncarnation, deadline time.Time) (string, error) {
	if s.heldByStartingHost() {
		return "", errUpdateStartingHost
	}
	if !time.Now().Before(deadline) {
		return "", errUpdateProofRole
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", errUpdateProofRole
	}
	password := base64.RawURLEncoding.EncodeToString(random[:])
	err := s.withUpdateProofAdmin(ctx, start, p, inc, true, func(session *pgconn.PgConn, live func() bool) error {
		if _, err := session.Exec(ctx, "BEGIN").ReadAll(); err != nil || session.TxStatus() != 'T' {
			return errUpdateProofRole
		}
		exec := func(query string) error {
			if !live() {
				return errUpdateProofRole
			}
			_, err := session.Exec(ctx, query).ReadAll()
			return err
		}
		if err := withInstallerCredentialLogging(ctx, updateProofLogExec{session}, func() error {
			return exec(updateProofCreate(password, deadline))
		}); err != nil {
			return errUpdateProofRole
		}
		for _, grant := range updateProofGrants {
			if err := exec(grant); err != nil {
				return errUpdateProofRole
			}
		}
		if !validateUpdateProofRights(ctx, session) || !time.Now().Before(deadline) {
			return errUpdateProofRole
		}
		if err := exec("COMMIT"); err != nil || session.TxStatus() != 'I' {
			return errUpdateProofRole
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	return password, nil
}

const (
	updateProofExact  = `SELECT EXISTS (SELECT FROM pg_roles WHERE oid=$1::oid AND rolname='` + updateProofRole + `')`
	updateProofAbsent = `SELECT NOT EXISTS (SELECT FROM pg_roles WHERE oid=$1::oid OR rolname='` + updateProofRole + `')
 AND NOT EXISTS (SELECT FROM pg_db_role_setting WHERE setrole=$1::oid OR strpos(array_to_string(setconfig,','),'` + updateProofRole + `')>0)
 AND NOT EXISTS (SELECT FROM pg_auth_members WHERE $1::oid IN (roleid,member,grantor))
 AND NOT EXISTS (SELECT FROM pg_shdepend WHERE refclassid='pg_authid'::regclass AND refobjid=$1::oid)
 AND NOT EXISTS (SELECT FROM pg_default_acl WHERE defaclrole=$1::oid)`
	updateProofTerminate  = `SELECT COALESCE(bool_and(pg_terminate_backend(pid,1000)),true) FROM pg_stat_activity WHERE usesysid=$1::oid`
	updateProofNoSessions = `SELECT NOT EXISTS (SELECT FROM pg_stat_activity WHERE usesysid=$1::oid)`
	updateProofDropOwned  = "DROP OWNED BY " + updateProofRole
	updateProofDropRole   = "DROP ROLE " + updateProofRole
)

func removeUpdateProofSQL(ctx context.Context, session *pgconn.PgConn, oid uint32, live func() bool) error {
	arg := strconv.AppendUint(nil, uint64(oid), 10)
	if oid == 0 {
		return errUpdateProofRole
	}
	absent := updateProofBool(ctx, session, updateProofAbsent, arg)
	if !absent && !updateProofBool(ctx, session, updateProofExact, arg) || !live() || !updateProofBool(ctx, session, updateProofTerminate, arg) ||
		!updateProofBool(ctx, session, updateProofNoSessions, arg) {
		return errUpdateProofRole
	}
	if absent {
		return nil
	}
	for _, statement := range []string{updateProofDropOwned, updateProofDropRole} {
		if !live() {
			return errUpdateProofRole
		}
		if _, err := session.Exec(ctx, statement).ReadAll(); err != nil {
			return errUpdateProofRole
		}
	}
	if !updateProofBool(ctx, session, updateProofAbsent, arg) || !updateProofBool(ctx, session, updateProofNoSessions, arg) {
		return errUpdateProofRole
	}
	return nil
}

func (s updateStore) removeUpdateProofRole(ctx context.Context, start updatePGStart, p updateLaunchedProcess, inc updatePGIncarnation, departed func() bool) error {
	if s.cold == nil || !updateProcessHolds(ctx, s) || departed == nil || !departed() {
		return errUpdateProofRole
	}
	scope := start.intent.Scope
	target, err := s.readUpdateSQL(ctx, updateTxnKey{scope.Installation, scope.Operation, scope.Generation}, update.SQLStart{}, false)
	if err != nil || target.Candidate != scope.Candidate {
		return errUpdateProofRole
	}
	return s.withUpdateProofAdmin(ctx, start, p, inc, false, func(session *pgconn.PgConn, live func() bool) error {
		return removeUpdateProofSQL(ctx, session, target.Reading.ProofOID, func() bool { return departed() && live() })
	})
}
