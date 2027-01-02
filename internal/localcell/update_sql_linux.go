package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/store"
	"golang.org/x/sys/unix"
)

const errUpdateSQL fixedCause = "update_sql_unproved"

func updateSQLMarker(scope updatePermitScope) string {
	raw, _ := json.Marshal(scope)
	digest := sha256.Sum256(raw)
	return "update-" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(digest[:16])
}

func updateSQLPrincipals() [8]int {
	return [8]int{127, 0, 1, 1, 1, 1, 1, 1}
}

const updateSQLRead = `WITH principals AS (
 SELECT array_agg(COALESCE(rolcanlogin::int + 2*rolsuper::int + 4*rolinherit::int + 8*rolcreaterole::int
  + 16*rolcreatedb::int + 32*rolreplication::int + 64*rolbypassrls::int,-1) ORDER BY n) AS attributes
 FROM unnest(ARRAY['localcell','witself_sync_owner','witself_sync_server','witself_sync_worker',
  'witself_sync_maintenance','witself_sync_snapshot','witself_sync_legacy','witself_sync_migrator']) WITH ORDINALITY p(name,n)
 LEFT JOIN pg_roles r ON r.rolname=p.name
), proof AS (SELECT * FROM pg_roles WHERE rolname='witself_update_proof')
SELECT json_build_object('Version',current_setting('server_version_num')::int,'System',system_identifier::text,
 'Marker',current_setting('cluster_name'),'Directory',current_setting('data_directory'),'Backend',pg_backend_pid(),
 'Started',(extract(epoch FROM pg_postmaster_start_time())*1000000)::bigint,
 'Account',(SELECT CASE WHEN count(*)=1 THEN min(id::text) FILTER (WHERE status='active') END FROM public.accounts WHERE is_default),
 'Schemas',json_build_object('Core',(SELECT max(version_id) FROM (SELECT DISTINCT ON (version_id) version_id,is_applied
  FROM public.goose_db_version ORDER BY version_id,id DESC) v WHERE is_applied),
 'Sync',(SELECT max(version_id) FROM (SELECT DISTINCT ON (version_id) version_id,is_applied
  FROM public.witself_sync_schema_version ORDER BY version_id,id DESC) v WHERE is_applied)),
 'Principals',attributes,'Settings',ARRAY[current_setting('max_connections')::int,current_setting('max_worker_processes')::int,
  current_setting('max_wal_senders')::int,current_setting('max_prepared_transactions')::int,current_setting('max_locks_per_transaction')::int],
 'ProofOID',COALESCE((SELECT oid::bigint FROM proof),0),
 'OtherSessions',(SELECT count(*) FROM pg_stat_activity WHERE pid<>pg_backend_pid()
  AND (datid IS NOT NULL OR usesysid IS NOT NULL OR backend_type IN ('client backend','walsender'))))
FROM pg_control_system(), principals WHERE current_user='localcell' AND session_user='localcell' AND current_database()='witself'
 AND NOT EXISTS (SELECT FROM pg_prepared_xacts)
 AND NOT EXISTS (SELECT FROM pg_roles WHERE oid=$1::oid)
 AND NOT EXISTS (SELECT FROM proof WHERE NOT rolcanlogin OR rolsuper OR rolinherit OR rolcreaterole OR rolcreatedb OR rolreplication OR rolbypassrls)
 AND NOT EXISTS (SELECT FROM pg_db_role_setting WHERE setrole=(SELECT oid FROM proof)
   OR $1::oid<>0 AND (setrole=$1::oid OR strpos(array_to_string(setconfig,','),'witself_update_proof')>0))
 AND NOT EXISTS (SELECT FROM pg_auth_members WHERE $1::oid IN (roleid,member,grantor)
   OR (SELECT oid FROM proof) IN (roleid,member,grantor))
 AND NOT EXISTS (SELECT FROM pg_shdepend WHERE refclassid='pg_authid'::regclass AND refobjid=(SELECT oid FROM proof)
   AND (deptype='o' OR classid='pg_default_acl'::regclass))
 AND NOT EXISTS (SELECT FROM pg_shdepend WHERE $1::oid<>0 AND refclassid='pg_authid'::regclass AND refobjid=$1::oid)`

const updateSQLTargetLogged = ` AND NOT EXISTS (SELECT FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace
 WHERE n.nspname='public' AND c.relpersistence='u')`

func observeUpdateSQL(ctx context.Context, session *pgconn.PgConn, oldProof uint32) (update.SQLReading, int64, error) {
	var result struct {
		update.SQLReading
		Started int64
	}
	const begin = "BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY; SET LOCAL search_path TO pg_catalog"
	if _, err := session.Exec(ctx, begin).ReadAll(); err != nil || session.TxStatus() != 'T' {
		return update.SQLReading{}, 0, errUpdateSQL
	}
	defer func() {
		if session.TxStatus() != 'I' {
			_, _ = session.Exec(ctx, "ROLLBACK").ReadAll()
		}
	}()
	query := updateSQLRead
	// A final reading always carries the target's nonzero proof-role OID.
	if oldProof == 0 {
		query += updateSQLTargetLogged
	}
	row := session.ExecParams(ctx, query, [][]byte{strconv.AppendUint(nil, uint64(oldProof), 10)}, nil, nil, nil).Read()
	if row.Err != nil || len(row.Rows) != 1 || len(row.Rows[0]) != 1 || json.Unmarshal(row.Rows[0][0], &result) != nil ||
		result.Backend != int(session.PID()) || result.Account == "" || result.Schemas.Core <= 0 || result.Schemas.Sync <= 0 ||
		result.Principals != updateSQLPrincipals() {
		return update.SQLReading{}, 0, errUpdateSQL
	}
	if oldProof == 0 && !verifyUpdateSQLCatalog(ctx, session) {
		return update.SQLReading{}, 0, errUpdateSQL
	}
	if _, err := session.Exec(ctx, "COMMIT").ReadAll(); err != nil || session.TxStatus() != 'I' {
		return update.SQLReading{}, 0, errUpdateSQL
	}
	return result.SQLReading, result.Started, nil
}

func verifyUpdateSQLCatalog(ctx context.Context, session *pgconn.PgConn) bool {
	// The main reading uses pg_catalog alone. These checks resolve application
	// tables and current_schema(), with pg_catalog still implicitly searched first.
	if _, err := session.Exec(ctx, "SET LOCAL search_path TO public").ReadAll(); err != nil {
		return false
	}
	types := pgtype.NewMap()
	var params pgx.ExtendedQueryBuilder
	read := func(query string, args ...any) bool {
		return params.Build(types, nil, args) == nil && updateProofBool(ctx, session, query, params.ParamValues...)
	}
	return store.VerifySyncPrincipalCatalog(read) == nil &&
		read(installerOwnerCatalogSQL) &&
		read(installerMigratorCatalogSQL) &&
		read(installerStartupGrantsSQL, store.SyncPrincipalRoleNames()[1:])
}

func updateSQLLive(p updateLaunchedProcess, inc updatePGIncarnation, socket *os.File, endpoint string) bool {
	id, ok := updatePGSocket(socket)
	birth, alive, err := processIdentity(p.PID)
	return err == nil && alive && birth == p.Identity && p.Identity == inc.Birth && p.PID == inc.PID &&
		ok && id == inc.Socket && sameUpdatePGDir(socket, endpoint)
}

func (s updateStore) recordUpdateSQL(ctx context.Context, start updatePGStart, p updateLaunchedProcess, inc updatePGIncarnation, final bool, departed func() bool) (update.SQLEvidence, error) {
	if !final && s.heldByStartingHost() {
		return update.SQLEvidence{}, errUpdateStartingHost
	}
	scope := start.intent.Scope
	key := updateTxnKey{scope.Installation, scope.Operation, scope.Generation}
	op := filepath.Dir(updatePermitDir(s.scope.Root, scope.Operation))
	data := filepath.Join(op, "copy", "pg")
	endpoint := filepath.Join(op, updatePGConfigDir, updatePGSocketDir)
	if s.cold == nil || !updateProcessHolds(ctx, s) || start.intent.Attempt != p.Attempt || final && (departed == nil || !departed()) {
		return update.SQLEvidence{}, errUpdateSQL
	}
	socket, err := openUpdatePGDir(unix.AT_FDCWD, endpoint)
	if err != nil {
		return update.SQLEvidence{}, errUpdateSQL
	}
	defer func() { _ = socket.Close() }()
	live := func() bool {
		working, err := processWorksIn(p.PID, data)
		return err == nil && working && updateSQLLive(p, inc, socket, endpoint) && (!final || departed())
	}
	identity := update.SQLStart{Attempt: p.Attempt, Birth: inc.Birth, PID: inc.PID, Started: inc.Started}
	if recorded, err := s.readUpdateSQL(ctx, key, identity, final); err == nil && recorded.Candidate == scope.Candidate && live() {
		return recorded, nil
	} else if !errors.Is(err, os.ErrNotExist) || !live() {
		return update.SQLEvidence{}, errUpdateSQL
	}
	prep, plan, err := s.readUpdatePreparationSet(ctx, op)
	if err != nil || prep.Data != scope.Candidate {
		return update.SQLEvidence{}, errUpdateSQL
	}
	prior, oldProof := prep.BindingPlan, uint32(0)
	if final {
		target, err := s.readUpdateSQL(ctx, key, update.SQLStart{}, false)
		if err != nil {
			return update.SQLEvidence{}, errUpdateSQL
		}
		raw, _ := target.Bytes()
		prior, oldProof = update.Digest(raw), target.Reading.ProofOID
	}
	config, err := updatePGClientConfig(start.password)
	if err != nil || !live() {
		return update.SQLEvidence{}, errUpdateSQL
	}
	e := update.SQLEvidence{Version: 1, Operation: scope.Operation, Generation: uint64(scope.Generation), Candidate: scope.Candidate,
		Start:     identity,
		Migration: plan.Migration.Digest, From: plan.SchemaFrom, Previous: prior, Final: final}
	id, err := withUpdatePGSession(ctx, socket, config, p, func(session *pgconn.PgConn) error {
		reading, started, err := observeUpdateSQL(ctx, session, oldProof)
		settings := start.inventory.settings
		if err != nil || started != inc.Started || reading.System != start.inventory.system || reading.Marker != updateSQLMarker(scope) ||
			reading.Directory != data || reading.Settings != ([5]int{settings.connections, settings.workers, settings.walSenders, settings.prepared, settings.locks}) {
			return errUpdateSQL
		}
		e.Reading = reading
		return s.publishUpdateSQL(ctx, key, e, func() bool { return live() && checkUpdatePGBackend(reading.Backend, p.PID) })
	})
	if err != nil || id != inc.Socket {
		return update.SQLEvidence{}, errUpdateSQL
	}
	return e, nil
}

func (s updateStore) updateSQLVersions(ctx context.Context, scope updatePermitScope, start update.SQLStart) (update.Schemas, error) {
	final, err := s.readUpdateSQL(ctx, updateTxnKey{scope.Installation, scope.Operation, scope.Generation}, start, true)
	if err != nil || final.Candidate != scope.Candidate {
		return update.Schemas{}, errUpdateSQL
	}
	return final.Reading.Schemas, nil
}

func (s updateStore) checkUpdateSQLShutdown(ctx context.Context, scope updatePermitScope, p updateLaunchedProcess, inc updatePGIncarnation) error {
	start := update.SQLStart{Attempt: p.Attempt, Birth: inc.Birth, PID: inc.PID, Started: inc.Started}
	_, err := s.updateSQLVersions(ctx, scope, start)
	birth, alive, inspectErr := processIdentity(p.PID)
	if err != nil || s.cold == nil || !updateProcessHolds(ctx, s) || inspectErr != nil || !alive || p.PID != inc.PID || p.Identity != inc.Birth || birth != inc.Birth {
		return errUpdateSQL
	}
	return nil
}
