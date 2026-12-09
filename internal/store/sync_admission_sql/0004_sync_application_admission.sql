-- **A2. What the database guarantees, in exact words (B5).** PostgreSQL verifies no signature and no MAC here, and
-- no extension is added. So the protected functions cannot authenticate an outcome, and the contract must not say
-- they do. The guarantee has two parts, and the proof claims the first only.
-- - *Enforced by SQL, proven under restricted roles:* the account on every statement and join; the capability
--   kind, bound to the session user, the backend and the physical transaction; serialization by account and
--   operation; **one operation per admission transaction**: `open` binds the transaction to one account and
--   operation, a second `open` for another operation in the same transaction is refused, and every later entry
--   (read, observe, stage, reserve, finish, source touch) names that operation and is refused for any other; the
--   target that `observe` locked is the only target `stage` and `finish` accept; terminal evidence is immutable;
--   the deferred links make an applied effect without its receipt, or a reservation without its finish (B11),
--   fail at commit.
-- - *Not enforced by SQL, stated as the limit:* that the verifier in Go ran, and that a signature, a commitment or
--   an issuer's key is authentic. That rests on the store process, which alone holds the restricted login and the
--   providers. A caller holding that login and the capability can write a structurally valid outcome that nothing
--   verified. The proof artifact and the contract say this sentence; no test may be named or worded as if SQL
--   refused it.
-- The same-login, same-account call for an operation other than the opened one is a required denial leaf.
-- This piece installs preflight, require, the opening routine, the context routine, the prefix helper, the ordinary read, the verifier lookup, the observe routine (its collision arm, and the answers absent and unavailable of an inbound ordinary observation), the stage over the observation absent (written and sealed in one call), the reserve of the class A over that stage, the finish of the class A over that reserve, and the completion trigger.
-- After the installation block it adds the refusal row's own issuer locator and coordinate (A79), as plain statements.
-- +goose Up
-- +goose StatementBegin
DO $install$
DECLARE
    version_table regclass := pg_catalog.to_regclass('witself_sync_schema_version');
    app text;
    owner_oid oid;
    namespace_owner oid;
    owner_name name;
    item text;
    object_oid oid;
    good_history boolean;
    ddl text;
    function_oid oid;
BEGIN
    SELECT n.nspname, c.relowner, n.nspowner, r.rolname
      INTO app, owner_oid, namespace_owner, owner_name
      FROM pg_catalog.pg_class AS c
      JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
      JOIN pg_catalog.pg_roles AS r ON r.oid = c.relowner
     WHERE c.oid = version_table AND c.relkind = 'r' AND c.relpersistence = 'p';
    IF app IS NULL OR app = 'information_schema' OR pg_catalog.left(app, 3) = 'pg_'
       OR pg_catalog.strpos(app, '$') <> 0
       OR owner_oid <> namespace_owner
       OR NOT (owner_name = 'witself_sync_owner' OR owner_name = current_user) THEN
        RAISE EXCEPTION 'sync admission installation mismatch' USING ERRCODE = 'D0003';
    END IF;
    EXECUTE pg_catalog.format(
        'SELECT pg_catalog.array_agg(version_id ORDER BY version_id) = ARRAY[0,1,2,3]::bigint[]
                AND pg_catalog.bool_and(is_applied) FROM %I.witself_sync_schema_version', app)
        INTO good_history;
    IF good_history IS DISTINCT FROM true THEN
        RAISE EXCEPTION 'sync admission installation mismatch' USING ERRCODE = 'D0003';
    END IF;
    FOREACH item IN ARRAY ARRAY[
        'accounts', 'realms', 'agents', 'agent_dashboard_preferences', 'sync_incarnations',
        'sync_operations', 'sync_operation_payloads', 'sync_verifier_history', 'sync_receipts',
        'sync_reuse_refusals', 'sync_capture', 'sync_writer_capabilities', 'sync_tx_admissions',
        'sync_tx_touches', 'sync_finalized_counter', 'sync_bundles', 'sync_bundle_operations',
        'sync_publication_outbox', 'sync_acceptance_counter', 'sync_resource_budgets',
        'sync_resource_reservations', 'sync_deletion_knowledge', 'sync_retained_evidence',
        'sync_evidence_pins', 'sync_payload_retirements'
    ] LOOP
        SELECT c.oid INTO object_oid
          FROM pg_catalog.pg_class AS c
          JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
         WHERE n.nspname = app AND c.relname = item AND c.relkind = 'r'
           AND c.relpersistence = 'p' AND c.relowner = owner_oid;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'sync admission installation mismatch' USING ERRCODE = 'D0003';
        END IF;
    END LOOP;
    FOREACH item IN ARRAY ARRAY[
        'capture_lock_key(text)', 'sync_admit(text,text,text)', 'sync_touch(text,bigint,text,text,jsonb,jsonb,bytea,bytea,bytea)',
        'sync_seal(text,bigint,bytea)', 'sync_finalize(text,bigint)',
        'witself_sync_writer_guard()', 'witself_sync_check_coverage()'
    ] LOOP
        object_oid := pg_catalog.to_regprocedure(pg_catalog.format('%I.%s', app, item));
        IF NOT EXISTS (SELECT FROM pg_catalog.pg_proc AS p
                        WHERE p.oid = object_oid AND p.proowner = owner_oid
                          AND (item = 'capture_lock_key(text)' OR p.prosecdef)) THEN
            RAISE EXCEPTION 'sync admission installation mismatch' USING ERRCODE = 'D0003';
        END IF;
    END LOOP;

    FOREACH ddl IN ARRAY ARRAY[
$ddl$
CREATE FUNCTION @app@.sync_d_preflight(account text, op bytea, mode text, realm text, agent text)
RETURNS void LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    actual_pid integer := pg_catalog.pg_backend_pid();
    assigned xid8 := pg_catalog.pg_current_xact_id_if_assigned();
    right_name text;
BEGIN
    IF account IS NULL OR account COLLATE pg_catalog."C" !~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$'
       OR realm IS NULL OR realm COLLATE pg_catalog."C" !~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$'
       OR agent IS NULL OR agent COLLATE pg_catalog."C" !~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$'
       OR pg_catalog.octet_length(op) IS DISTINCT FROM 16
       OR mode IS NULL OR mode NOT IN ('inbound', 'source') THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    right_name := CASE mode WHEN 'source' THEN 'preferences.d.source' ELSE 'preferences.d.inspect' END;
    IF NOT EXISTS (
        SELECT FROM @app@.accounts AS a
        JOIN @app@.sync_capture AS f ON f.account_id = a.id
        JOIN @app@.realms AS r ON r.account_id = a.id AND r.id = realm
        JOIN @app@.agents AS g ON g.realm_id = r.id AND g.id = agent
        JOIN @app@.sync_writer_capabilities AS w ON w.account_id = a.id
         AND w.principal = session_user AND w.capability = right_name
         AND w.enabled AND w.revoked_generation = 0
         AND w.capture_epoch = f.capture_epoch AND w.manifest_version = f.coverage_manifest_version
        WHERE a.id = account AND a.closed_at IS NULL AND a.suspended_at IS NULL
          AND r.deleted_at IS NULL AND g.deleted_at IS NULL
          AND f.protocol_version = 1 AND f.min_writer_schema <= 3
          AND f.min_writer_capability = 'preferences.put'
          AND f.coverage_state IN ('bootstrapping', 'suspended')
          AND f.coverage_manifest_version = 'lc-s6c1-v1'
          AND f.coverage_manifest_commitment = pg_catalog.decode('HYeBxqgQAhimWv8Di02nWzNL1xctjh7UJvw3QogyJMY=', 'base64')
          AND (
              NOT EXISTS (
                  SELECT FROM pg_catalog.pg_locks AS l
                   WHERE l.pid = actual_pid AND l.locktype = 'advisory' AND l.granted
                     AND l.database = (SELECT d.oid FROM pg_catalog.pg_database AS d
                                        WHERE d.datname = pg_catalog.current_database())
                     AND l.classid = 130984 AND l.objid = actual_pid::oid AND l.objsubid = 2
              ) OR EXISTS (
                  SELECT FROM @app@.sync_writer_capabilities AS b
                  CROSS JOIN LATERAL (
                      SELECT CASE WHEN pg_catalog.left(b.capability, 8) = '$d/open/'
                                  THEN b.manifest_version::jsonb END AS c
                  ) AS x
                   WHERE b.account_id = a.id AND b.principal = session_user
                     AND b.capability = '$d/open/' || assigned::text || '/' || actual_pid::text
                     AND NOT b.enabled AND b.revoked_generation = 0 AND b.capture_epoch = f.capture_epoch
                     AND x.c @> pg_catalog.jsonb_build_object(
                         'v', 1, 'account', account, 'op', pg_catalog.encode(op, 'hex'), 'mode', mode,
                         'realm', realm, 'agent', agent, 'principal', session_user::text,
                         'xid', assigned::text, 'pid', actual_pid,
                         'fence', pg_catalog.jsonb_build_object(
                           'capture_epoch', f.capture_epoch::text, 'lifecycle_epoch', f.lifecycle_epoch::text,
                           'restore_marker', pg_catalog.encode(f.restore_marker, 'hex'),
                           'manifest', f.coverage_manifest_version,
                           'commitment', pg_catalog.encode(f.coverage_manifest_commitment, 'hex')))
              )
          )
    ) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_require(account text, op bytea, physical_tx bigint, backend_pid integer, need text)
RETURNS jsonb LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    actual_xid xid8 := pg_catalog.pg_current_xact_id_if_assigned();
    actual_pid integer := pg_catalog.pg_backend_pid();
    marker text := '$d/open/' || actual_xid::text || '/' || actual_pid::text;
    c jsonb;
    extra text;
BEGIN
    IF pg_catalog.current_setting('transaction_isolation') <> 'read committed'
       OR actual_xid IS NULL OR physical_tx IS DISTINCT FROM actual_xid::text::bigint
       OR backend_pid IS DISTINCT FROM actual_pid
       OR need IS NULL OR need NOT IN (
           'preferences.d.inspect', 'preferences.d.new', 'preferences.d.reuse', 'preferences.d.source')
       OR NOT EXISTS (
           SELECT FROM pg_catalog.pg_locks AS l
            WHERE l.pid = actual_pid AND l.locktype = 'advisory' AND l.granted
              AND l.database = (SELECT d.oid FROM pg_catalog.pg_database AS d
                                  WHERE d.datname = pg_catalog.current_database())
              AND l.classid = 130984 AND l.objid = actual_pid::oid AND l.objsubid = 2
       ) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    SELECT b.manifest_version::jsonb INTO c
      FROM @app@.sync_writer_capabilities AS b
     WHERE b.account_id = account AND b.principal = session_user
       AND b.capability = marker AND NOT b.enabled AND b.revoked_generation = 0;
    IF c IS NULL OR NOT c @> pg_catalog.jsonb_build_object(
           'v', 1, 'account', account, 'principal', session_user::text, 'xid', actual_xid::text, 'pid', actual_pid)
       OR c->>'mode' IS DISTINCT FROM (CASE WHEN need = 'preferences.d.source' THEN 'source' ELSE 'inbound' END) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    PERFORM @app@.sync_d_preflight(account, op, c->>'mode', c->>'realm', c->>'agent');
    extra := CASE need WHEN 'preferences.d.inspect' THEN NULL WHEN 'preferences.d.source' THEN 'preferences.put'
                       ELSE need END;
    IF extra IS NOT NULL AND NOT EXISTS (
        SELECT FROM @app@.sync_writer_capabilities AS w
         WHERE w.account_id = account AND w.principal = session_user AND w.capability = extra
           AND w.enabled AND w.revoked_generation = 0
           AND w.capture_epoch::text = c#>>'{fence,capture_epoch}'
           AND w.manifest_version = c#>>'{fence,manifest}'
    ) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    -- Authorization denial takes precedence over capsule phase integrity.
    IF c->>'phase' IS NULL OR c->>'phase' NOT IN ('initial', 'observed', 'staged', 'reserved', 'done') THEN
        RAISE EXCEPTION 'sync admission binding integrity' USING ERRCODE = 'D0003';
    END IF;
    RETURN c;
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_open(account text, op bytea, mode text, realm text, agent text,
                                incoming jsonb, expected jsonb, issuer jsonb)
RETURNS TABLE(physical_tx bigint, backend_pid integer, disposition text, original jsonb, candidate_sequence bigint)
LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    actual_pid integer := pg_catalog.pg_backend_pid();
    actual_xid bigint;
    marker text;
    c jsonb;
    right_name text;
    f @app@.sync_capture%ROWTYPE;
    w @app@.sync_writer_capabilities%ROWTYPE;
    grant_row @app@.sync_writer_capabilities%ROWTYPE;
    source_granted boolean := false;
    indexed record;
    next_sequence bigint;
    effective jsonb := incoming;
    collision boolean := false;
    frame text;
    part text;
    row_xmin bigint;
BEGIN
    IF pg_catalog.current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    IF EXISTS (
        SELECT FROM pg_catalog.pg_locks AS l
         WHERE l.pid = actual_pid AND l.locktype = 'advisory' AND l.granted
           AND l.database = (SELECT d.oid FROM pg_catalog.pg_database AS d
                               WHERE d.datname = pg_catalog.current_database())
           AND l.classid = 130984 AND l.objid = actual_pid::oid AND l.objsubid = 2
    ) THEN
        actual_xid := pg_catalog.pg_current_xact_id_if_assigned()::text::bigint;
        marker := '$d/open/' || actual_xid::text || '/' || actual_pid::text;
        BEGIN
            SELECT CASE WHEN pg_catalog.left(b.capability, 8) = '$d/open/'
                        THEN b.manifest_version::jsonb END INTO c
              FROM @app@.sync_writer_capabilities AS b
             WHERE b.account_id = account AND b.principal = session_user AND b.capability = marker
               AND NOT b.enabled AND b.revoked_generation = 0;
        EXCEPTION WHEN data_exception THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END;
        IF c IS NULL THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001'; -- spent sentinel
        ELSE
            IF c->>'op' IS DISTINCT FROM pg_catalog.encode(op, 'hex')
               OR c->>'mode' IS DISTINCT FROM mode OR c->>'realm' IS DISTINCT FROM realm
               OR c->>'agent' IS DISTINCT FROM agent OR c->'incoming' IS DISTINCT FROM incoming
               OR c->'expected' IS DISTINCT FROM expected
               OR (CASE WHEN c->>'mode' = 'source' THEN NULL::jsonb ELSE c->'issuer' END) IS DISTINCT FROM issuer THEN
                RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
            END IF;
            right_name := CASE mode WHEN 'source' THEN 'preferences.d.source' ELSE 'preferences.d.inspect' END;
            c := @app@.sync_d_require(account, pg_catalog.decode(c->>'op', 'hex'),
                                      actual_xid, actual_pid, right_name);
            RETURN QUERY SELECT actual_xid, actual_pid, c->>'disposition',
                                NULLIF(c->'original', 'null'::jsonb), (c->>'candidate')::bigint;
            RETURN;
        END IF;
    END IF;
    IF account IS NULL OR account COLLATE pg_catalog."C" !~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$'
       OR realm IS NULL OR realm COLLATE pg_catalog."C" !~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$'
       OR agent IS NULL OR agent COLLATE pg_catalog."C" !~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$'
       OR pg_catalog.octet_length(op) IS DISTINCT FROM 16
       OR mode IS NULL OR mode NOT IN ('inbound', 'source') THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    right_name := CASE mode WHEN 'source' THEN 'preferences.d.source' ELSE 'preferences.d.inspect' END;
    PERFORM pg_catalog.pg_advisory_xact_lock(@app@.capture_lock_key(account));
    PERFORM pg_catalog.pg_advisory_xact_lock(130984, actual_pid);

    PERFORM FROM @app@.accounts AS a WHERE a.id = account
         AND a.closed_at IS NULL AND a.suspended_at IS NULL FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    SELECT f0.* INTO f FROM @app@.sync_capture AS f0
     WHERE f0.account_id = account AND f0.protocol_version = 1 AND f0.min_writer_schema <= 3
       AND f0.min_writer_capability = 'preferences.put'
       AND f0.coverage_state IN ('bootstrapping', 'suspended')
       AND f0.coverage_manifest_version = 'lc-s6c1-v1'
       AND f0.coverage_manifest_commitment = pg_catalog.decode('HYeBxqgQAhimWv8Di02nWzNL1xctjh7UJvw3QogyJMY=', 'base64') FOR SHARE;
    IF NOT FOUND OR NOT EXISTS (
        SELECT FROM @app@.realms AS r
        JOIN @app@.agents AS g ON g.realm_id = r.id AND g.id = agent
        WHERE r.account_id = account AND r.id = realm AND r.deleted_at IS NULL AND g.deleted_at IS NULL
    ) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    FOR w IN
        SELECT w0.* FROM @app@.sync_writer_capabilities AS w0
         WHERE w0.account_id = account AND w0.principal = session_user
           AND (w0.capability = right_name OR (mode = 'source' AND w0.capability = 'preferences.put'))
           AND w0.enabled AND w0.revoked_generation = 0
           AND w0.capture_epoch = f.capture_epoch AND w0.manifest_version = f.coverage_manifest_version
         ORDER BY w0.capability COLLATE pg_catalog."C" FOR SHARE
    LOOP
        IF w.capability = right_name THEN grant_row := w; ELSE source_granted := true; END IF;
    END LOOP;
    IF grant_row.account_id IS NULL OR (mode = 'source' AND NOT source_granted) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    -- Validate the first-open projection only. This subtransaction ends before INSERT.
    DECLARE
      s jsonb;
      c jsonb;
      a jsonb;
      x jsonb;
      b jsonb;
      p jsonb;
      d jsonb;
      k text;
      v text;
      matched boolean;
      seen jsonb := '[]';
      label_rx constant text := '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$';
      id_rx constant text := '^[a-f0-9]{32}$';
      decimal_rx constant text := '^(0|[1-9][0-9]{0,18})$';
    BEGIN
      IF jsonb_typeof(incoming) IS DISTINCT FROM 'object' OR
         NOT incoming ?& ARRAY['original_lifecycle_epoch','original_restore_marker','original_capture_epoch',
           'original_installation','original_replica','original_write_lineage','original_sequence'] OR
         incoming - ARRAY['original_lifecycle_epoch','original_restore_marker','original_capture_epoch',
           'original_installation','original_replica','original_write_lineage','original_sequence'] <> '{}' OR
         jsonb_typeof(expected) IS DISTINCT FROM 'object' OR
         jsonb_typeof(expected->'target_generation') IS DISTINCT FROM 'string' OR
         (expected->>'target_generation') COLLATE "C" !~ id_rx THEN
        RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
      END IF;
      FOR k, v IN SELECT key, value #>> '{}' FROM jsonb_each(incoming) LOOP
        IF jsonb_typeof(incoming->k) IS DISTINCT FROM 'string' OR
           (CASE k
             WHEN 'original_restore_marker' THEN v COLLATE "C" !~ id_rx
             WHEN 'original_lifecycle_epoch' THEN v COLLATE "C" !~ decimal_rx OR v::numeric > 9007199254740991
             WHEN 'original_capture_epoch' THEN v COLLATE "C" !~ decimal_rx OR v::numeric NOT BETWEEN 1 AND 9223372036854775807
             WHEN 'original_sequence' THEN v COLLATE "C" !~ decimal_rx OR v::numeric > 9223372036854775807
             ELSE v COLLATE "C" !~ label_rx
           END) THEN
          RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
        END IF;
      END LOOP;
      IF mode = 'source' THEN
        a := expected->'actor';
        IF issuer IS NOT NULL OR incoming->>'original_sequence' <> '0' OR
           expected - ARRAY['kind','actor','target_generation'] <> '{}' OR
           jsonb_typeof(expected->'kind') IS DISTINCT FROM 'string' OR
           (expected->>'kind') COLLATE "C" !~ label_rx THEN
          RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
        END IF;
        IF expected->>'kind' <> 'preferences.put' THEN
          RAISE EXCEPTION USING ERRCODE='D0001', MESSAGE='sync admission denied';
        END IF;
      ELSE
        s := expected->'subject';
        c := s->'context';
        a := c->'actor';
        x := c->'actions'->0;
        b := expected->'basis';
        IF expected - ARRAY['subject','basis','submitted_generation','target_generation'] <> '{}' OR
           NOT expected ?& ARRAY['basis','submitted_generation'] OR
           jsonb_typeof(s) IS DISTINCT FROM 'object' OR
           s - ARRAY['context','envelope_version','family','kind','protocol_version','schema_version'] <> '{}' OR
           (s->'envelope_version')::text IS DISTINCT FROM '1' OR (s->'protocol_version')::text IS DISTINCT FROM '1' OR
           (s->'schema_version')::text IS DISTINCT FROM '1' OR
           jsonb_typeof(s->'family') IS DISTINCT FROM 'string' OR jsonb_typeof(s->'kind') IS DISTINCT FROM 'string' OR
           (s->>'family') COLLATE "C" !~ label_rx OR (s->>'kind') COLLATE "C" !~ label_rx OR
           jsonb_typeof(c) IS DISTINCT FROM 'object' OR
           c - ARRAY['account_id','realm_id','agent_id','operation_id','incarnation','capture_epoch','origin','actor','actions'] <> '{}' OR
           c->'account_id' IS DISTINCT FROM to_jsonb(account) OR c->'realm_id' IS DISTINCT FROM to_jsonb(realm) OR
           c->'agent_id' IS DISTINCT FROM to_jsonb(agent) OR c->'operation_id' IS DISTINCT FROM to_jsonb(encode(op,'hex')) OR
           c->'capture_epoch' IS DISTINCT FROM incoming->'original_capture_epoch' OR
           c->'incarnation' IS DISTINCT FROM jsonb_build_object('lifecycle_epoch',incoming->'original_lifecycle_epoch',
             'restore_marker',incoming->'original_restore_marker') OR
           c->'origin' IS DISTINCT FROM jsonb_build_object('installation_id',incoming->'original_installation',
             'replica_id',incoming->'original_replica','write_lineage_id',incoming->'original_write_lineage',
             'origin_sequence',incoming->'original_sequence') OR
           jsonb_typeof(c->'actions') IS DISTINCT FROM 'array' OR jsonb_array_length(c->'actions') <> 1 OR
           jsonb_typeof(x) IS DISTINCT FROM 'object' OR x - ARRAY['action_id','kind','occurred_at'] <> '{}' OR
           x->'action_id' IS DISTINCT FROM c->'operation_id' OR x->'kind' IS DISTINCT FROM s->'kind' OR
           jsonb_typeof(x->'occurred_at') IS DISTINCT FROM 'string' OR
           (x->>'occurred_at') COLLATE "C" !~ '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9][.][0-9]{9}Z$' OR
           x->>'occurred_at' IN ('0001-01-01T00:00:00.000000000Z') THEN
          RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
        END IF;
        -- Validate the calendar without rounding away nanoseconds in the frozen JSON.
        PERFORM left(x->>'occurred_at',10)::date;
        IF (s->>'family',s->>'kind') <> ('preferences','preferences.put') THEN
          RAISE EXCEPTION USING ERRCODE='D0001', MESSAGE='sync admission denied';
        END IF;
        IF jsonb_typeof(issuer) IS DISTINCT FROM 'object' OR
           NOT issuer ?& ARRAY['issuer_id','issuer_lifecycle_epoch','issuer_restore_marker',
             'authority_stream','issuer_authority_epoch','signing_key_id'] OR
           issuer - ARRAY['issuer_id','issuer_lifecycle_epoch','issuer_restore_marker',
             'authority_stream','issuer_authority_epoch','signing_key_id'] <> '{}' OR
           jsonb_typeof(issuer->'issuer_lifecycle_epoch') IS DISTINCT FROM 'string' OR
           (issuer->>'issuer_lifecycle_epoch') COLLATE "C" !~ decimal_rx OR
           (issuer->>'issuer_lifecycle_epoch')::numeric > 9007199254740991 OR
           jsonb_typeof(issuer->'issuer_restore_marker') IS DISTINCT FROM 'string' OR
           (issuer->>'issuer_restore_marker') COLLATE "C" !~ id_rx OR
           issuer->'issuer_authority_epoch' IS DISTINCT FROM to_jsonb('{"epoch":"' ||
             (issuer->>'issuer_lifecycle_epoch') || '","scope":"account"}') THEN
          RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
        END IF;
        FOREACH k IN ARRAY ARRAY['issuer_id','authority_stream','signing_key_id'] LOOP
          IF jsonb_typeof(issuer->k) IS DISTINCT FROM 'string' OR (issuer->>k) COLLATE "C" !~ label_rx THEN
            RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
          END IF;
        END LOOP;
        IF expected->'submitted_generation' <> 'null'::jsonb AND
           (jsonb_typeof(expected->'submitted_generation') IS DISTINCT FROM 'string' OR
            (expected->>'submitted_generation') COLLATE "C" !~ id_rx) THEN
          RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
        END IF;
        IF b <> 'null'::jsonb THEN
          p := b->'prior';
          IF jsonb_typeof(b) IS DISTINCT FROM 'object' OR
             b - ARRAY['object_generation','prior','dependencies'] <> '{}' OR
             jsonb_typeof(b->'object_generation') IS DISTINCT FROM 'string' OR
             b->'object_generation' IS DISTINCT FROM expected->'submitted_generation' OR
             jsonb_typeof(b->'dependencies') IS DISTINCT FROM 'array' OR
             jsonb_array_length(b->'dependencies') > 1024 OR jsonb_typeof(p) IS DISTINCT FROM 'object' THEN
            RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
          END IF;
          CASE p->>'kind'
            WHEN 'absent' THEN
              IF p <> '{"kind":"absent"}'::jsonb THEN
                RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
              END IF;
            WHEN 'baseline' THEN
              IF p - ARRAY['kind','capture_epoch','legacy_alias','revision_id','snapshot_id'] <> '{}' OR
                 p->'capture_epoch' IS DISTINCT FROM c->'capture_epoch' OR
                 jsonb_typeof(p->'revision_id') IS DISTINCT FROM 'string' OR (p->>'revision_id') COLLATE "C" !~ id_rx OR
                 jsonb_typeof(p->'snapshot_id') IS DISTINCT FROM 'string' OR (p->>'snapshot_id') COLLATE "C" !~ id_rx OR
                 NOT p ? 'legacy_alias' OR (p->'legacy_alias' <> 'null'::jsonb AND
                   (jsonb_typeof(p->'legacy_alias') IS DISTINCT FROM 'string' OR
                    (p->>'legacy_alias') COLLATE "C" !~ '^[A-Za-z0-9_-]{42}[AEIMQUYcgkosw048]$')) THEN
                RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
              END IF;
            WHEN 'operation' THEN
              IF p - ARRAY['kind','operation_id'] <> '{}' OR
                 jsonb_typeof(p->'operation_id') IS DISTINCT FROM 'string' OR (p->>'operation_id') COLLATE "C" !~ id_rx THEN
                RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
              END IF;
            ELSE  -- A deleted prior has no valid v1 basis. D1 sends a JSON null basis.
              RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
          END CASE;
          matched := p->>'kind' = 'absent';
          FOR d IN SELECT value FROM jsonb_array_elements(b->'dependencies') LOOP
            IF jsonb_typeof(d) IS DISTINCT FROM 'object' OR d - ARRAY['id','kind'] <> '{}' OR
               jsonb_typeof(d->'id') IS DISTINCT FROM 'string' OR (d->>'id') COLLATE "C" !~ id_rx OR
               NOT coalesce(d->>'kind' IN ('baseline_revision','operation'),false) OR seen @> jsonb_build_array(d) THEN
              RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
            END IF;
            seen := seen || jsonb_build_array(d);
            IF d->>'kind' = 'baseline_revision' THEN
              IF p->>'kind' <> 'baseline' OR d->'id' <> p->'revision_id' THEN
                RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
              END IF;
              matched := true;
            ELSE
              IF d->'id' = c->'operation_id' THEN
                RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
              END IF;
              matched := matched OR (p->>'kind' = 'operation' AND d->'id' = p->'operation_id');
            END IF;
          END LOOP;
          IF NOT matched THEN
            RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
          END IF;
        END IF;
      END IF;
      IF jsonb_typeof(a) IS DISTINCT FROM 'object' OR
         a - ARRAY['principal_kind','principal_id','agent_id','access_profile','policy_revision_id',
           'enrollment_generation_id','grant_id'] <> '{}' OR
         NOT coalesce(a->>'principal_kind' = 'agent',false) OR
         a->'agent_id' IS DISTINCT FROM to_jsonb(agent) OR a->'access_profile' IS DISTINCT FROM '"full"'::jsonb OR
         (a->>'principal_kind' = 'agent' AND a->'principal_id' IS DISTINCT FROM a->'agent_id') THEN
        RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
      END IF;
      FOREACH k IN ARRAY ARRAY['principal_id','policy_revision_id','enrollment_generation_id','grant_id'] LOOP
        IF jsonb_typeof(a->k) IS DISTINCT FROM 'string' OR (a->>k) COLLATE "C" !~ label_rx THEN
          RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
        END IF;
      END LOOP;
    EXCEPTION WHEN data_exception THEN
      RAISE EXCEPTION USING ERRCODE='D0003', MESSAGE='sync admission shape';
    END;
    IF mode = 'source' AND (
        incoming->>'original_capture_epoch' IS DISTINCT FROM f.capture_epoch::text
        OR incoming->>'original_lifecycle_epoch' IS DISTINCT FROM f.lifecycle_epoch::text
        OR incoming->>'original_restore_marker' IS DISTINCT FROM pg_catalog.encode(f.restore_marker, 'hex')) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    PERFORM pg_catalog.pg_advisory_xact_lock(130981, pg_catalog.hashtext(
        (pg_catalog.octet_length(pg_catalog.convert_to(account, 'UTF8'))::text || ':' ||
         account || pg_catalog.encode(op, 'hex')) COLLATE pg_catalog."C"));

    SELECT o.comparison_key_id, o.admission_state, o.receipt_ref, o.operation_kind,
           o.envelope_version, o.schema_version, o.protocol_version,
           pg_catalog.jsonb_build_object(
             'original_lifecycle_epoch', o.original_lifecycle_epoch::text,
             'original_restore_marker', pg_catalog.encode(o.original_restore_marker, 'hex'),
             'original_capture_epoch', o.original_capture_epoch::text,
             'original_installation', o.original_installation, 'original_replica', o.original_replica,
             'original_write_lineage', o.original_write_lineage, 'original_sequence', o.original_sequence::text) AS origin
      INTO indexed FROM @app@.sync_operations AS o WHERE o.account_id = account AND o.operation_id = op;
    IF FOUND THEN
        IF mode = 'source' THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
        disposition := CASE
            WHEN indexed.comparison_key_id = 'local-capture-v1' THEN 'legacy'
            WHEN indexed.admission_state = 'admitted' AND indexed.receipt_ref IS NULL
                 AND indexed.comparison_key_id COLLATE pg_catalog."C" ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$'
                 AND indexed.operation_kind = 'preferences.put' AND indexed.envelope_version = 1
                 AND indexed.schema_version = 1 AND indexed.protocol_version = 1 THEN 'source_only'
            ELSE 'terminal' END;
        original := indexed.origin;
    ELSE
        disposition := 'absent';
        IF mode = 'source' THEN
            SELECT n.last_finalized INTO next_sequence FROM @app@.sync_finalized_counter AS n
             WHERE n.account_id = account AND n.capture_epoch = f.capture_epoch;
            next_sequence := COALESCE(next_sequence, 0);
            IF next_sequence = 9223372036854775807 THEN
                RAISE EXCEPTION 'sync admission candidate range' USING ERRCODE = 'D0003';
            END IF;
            candidate_sequence := next_sequence + 1;
            disposition := 'source';
            effective := pg_catalog.jsonb_set(incoming, '{original_sequence}', pg_catalog.to_jsonb(candidate_sequence::text));
        END IF;
        frame := '';
        FOREACH part IN ARRAY ARRAY[account, effective->>'original_installation', effective->>'original_replica',
            effective->>'original_write_lineage', effective->>'original_sequence'] LOOP
            frame := frame || pg_catalog.octet_length(pg_catalog.convert_to(part, 'UTF8'))::text || ':' || part;
        END LOOP;
        PERFORM pg_catalog.pg_advisory_xact_lock(130982, pg_catalog.hashtext(frame COLLATE pg_catalog."C"));
        SELECT EXISTS (
            SELECT FROM @app@.sync_operations AS o
             WHERE o.account_id = account AND o.operation_id <> op
               AND o.original_installation = effective->>'original_installation'
               AND o.original_replica = effective->>'original_replica'
               AND o.original_write_lineage = effective->>'original_write_lineage'
               AND o.original_sequence = (effective->>'original_sequence')::bigint
               AND o.comparison_key_id <> 'local-capture-v1' AND o.operation_kind = 'preferences.put'
               AND o.comparison_key_id COLLATE pg_catalog."C" ~ '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$'
               AND o.envelope_version = 1 AND o.schema_version = 1 AND o.protocol_version = 1
               AND ((o.admission_state = 'admitted' AND o.receipt_ref IS NULL)
                 OR (o.admission_state = 'terminal' AND o.receipt_ref = o.operation_id AND EXISTS (
                     SELECT FROM @app@.sync_receipts AS e
                      WHERE e.account_id = o.account_id AND e.operation_id = o.receipt_ref
                        AND e.status = 'accepted' AND e.reason = 'applied')))
        ) INTO collision;
    END IF;

    actual_xid := pg_catalog.pg_current_xact_id()::text::bigint;
    marker := '$d/open/' || actual_xid::text || '/' || actual_pid::text;
    c := pg_catalog.jsonb_build_object(
        'v', 1, 'xid', actual_xid::text, 'pid', actual_pid, 'principal', session_user::text,
        'mode', mode, 'account', account, 'op', pg_catalog.encode(op, 'hex'), 'realm', realm, 'agent', agent,
        'fence', pg_catalog.jsonb_build_object(
            'capture_epoch', f.capture_epoch::text, 'lifecycle_epoch', f.lifecycle_epoch::text,
            'restore_marker', pg_catalog.encode(f.restore_marker, 'hex'), 'manifest', f.coverage_manifest_version,
            'commitment', pg_catalog.encode(f.coverage_manifest_commitment, 'hex')),
        'incoming', incoming, 'expected', expected, 'issuer', issuer, 'effective', effective, 'collision', collision,
        'disposition', disposition, 'original', original, 'candidate', candidate_sequence::text, 'phase', 'initial');
    INSERT INTO @app@.sync_writer_capabilities
        (account_id, principal, capability, manifest_version, revoked_generation, enabled, capture_epoch)
    VALUES (grant_row.account_id, grant_row.principal, marker, c::text, grant_row.revoked_generation, false, grant_row.capture_epoch)
    RETURNING xmin::text::bigint INTO row_xmin;
    IF row_xmin IS DISTINCT FROM actual_xid % 4294967296
       OR NOT EXISTS (
           SELECT FROM @app@.sync_writer_capabilities AS b
            WHERE b.account_id = account AND b.principal = session_user AND b.capability = marker
              AND NOT b.enabled AND b.revoked_generation = 0 AND b.manifest_version = c::text
       ) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    physical_tx := actual_xid;
    backend_pid := actual_pid;
    RETURN NEXT;
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_binding_end_fn()
RETURNS trigger LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    actual_xid text := pg_catalog.pg_current_xact_id_if_assigned()::text;
    c jsonb;
    initial_capsule jsonb;
    res jsonb;
    bound_op bytea;
    candidate bigint;
    stored_body bytea;
    stored_signature bytea;
    descriptor bytea;
    member_digest text;
    branch_byte text;
    closed boolean;
    -- A68: `read_last` (written by sync_d_read in piece 3) and `read_miss`
    -- (written by sync_d_read in piece 4's reuse branch) are in the mutable
    -- keys list so a binding that has read can still end: the completion
    -- trigger's identity guard compares the capsule with its initial form
    -- stripped of these keys, and a changed immutable key is still refused.
    mutable_keys text[] := ARRAY['phase', 'observed', 'history', 'staged', 'reservation', 'read_last', 'read_miss'];
BEGIN
    initial_capsule := NEW.manifest_version::jsonb;
    SELECT b.manifest_version::jsonb INTO c FROM @app@.sync_writer_capabilities AS b
     WHERE b.account_id = NEW.account_id AND b.principal = NEW.principal AND b.capability = NEW.capability
       AND NOT b.enabled AND b.revoked_generation = 0 AND b.capture_epoch = NEW.capture_epoch;
    IF NOT FOUND OR c - mutable_keys IS DISTINCT FROM initial_capsule - mutable_keys
       OR c->>'xid' IS DISTINCT FROM actual_xid OR c->>'pid' IS DISTINCT FROM pg_catalog.pg_backend_pid()::text
       OR c->>'account' IS DISTINCT FROM NEW.account_id OR c->>'principal' IS DISTINCT FROM session_user::text
       OR NEW.capability IS DISTINCT FROM ('$d/open/' || actual_xid || '/' || pg_catalog.pg_backend_pid()::text)
       OR c->>'phase' IS NULL OR c->>'phase' NOT IN ('initial', 'observed', 'done') THEN
        RAISE EXCEPTION 'sync admission incomplete' USING ERRCODE = 'D0003';
    END IF;
    IF c->>'phase' = 'done' THEN
        bound_op := pg_catalog.decode(c->>'op', 'hex');
        IF c->>'mode' = 'source' THEN
            candidate := (c->>'candidate')::bigint;
            SELECT EXISTS (
                SELECT FROM @app@.sync_tx_admissions AS a
                JOIN @app@.sync_bundles AS k ON k.account_id = a.account_id AND k.tx_id = a.tx_id
                 AND k.capture_epoch = a.capture_epoch AND k.lifecycle_epoch = a.lifecycle_epoch
                 AND k.restore_marker = a.restore_marker AND k.sealed AND k.origin_class = 'original'
                JOIN @app@.sync_finalized_counter AS f ON f.account_id = a.account_id AND f.capture_epoch = a.capture_epoch
                WHERE a.account_id = NEW.account_id AND a.tx_id = actual_xid::bigint
                  AND a.database_principal = NEW.principal AND a.backend_pid = pg_catalog.pg_backend_pid()
                  AND a.capability = 'preferences.put' AND a.sealed
                  AND (a.operation_id IS NULL OR a.operation_id = bound_op)
                  AND a.capture_epoch::text = c#>>'{fence,capture_epoch}'
                  AND a.lifecycle_epoch::text = c#>>'{fence,lifecycle_epoch}'
                  AND pg_catalog.encode(a.restore_marker, 'hex') = c#>>'{fence,restore_marker}'
                  AND a.prior_finalized = candidate - 1 AND k.finalized = candidate AND f.last_finalized = candidate
                  AND 1 = (
                      SELECT pg_catalog.count(*) FROM @app@.sync_bundle_operations AS m
                       WHERE m.account_id = k.account_id AND m.bundle_id = k.bundle_id
                  ) AND EXISTS (
                      SELECT FROM @app@.sync_bundle_operations AS m
                       WHERE m.account_id = k.account_id AND m.bundle_id = k.bundle_id
                         AND m.operation_id = bound_op AND m.member_order = 1 AND m.atomic_group = 'preferences'
                  )
            ) INTO closed;
        ELSIF c->>'mode' = 'inbound' THEN
            res := c->'reservation';
            IF res->>'stream' IS DISTINCT FROM c#>>'{issuer,authority_stream}'
               OR COALESCE(res->>'ordinal', '') COLLATE pg_catalog."C" !~ '^[1-9][0-9]{0,18}$'
               OR COALESCE(res->>'previous_prefix', '') COLLATE pg_catalog."C" !~
                    '^[0-9a-f]{64}$' THEN
                RAISE EXCEPTION 'sync admission incomplete' USING ERRCODE = 'D0003';
            END IF;
            IF res->>'branch' = 'ordinary' THEN
                member_digest := res->>'input';
                branch_byte := '00';
                SELECT e.canonical_body, e.signed_bytes INTO stored_body, stored_signature
                  FROM @app@.sync_receipts AS e
                 WHERE e.account_id = NEW.account_id AND e.operation_id = bound_op
                   AND e.authority_stream = res->>'stream' AND e.acceptance_ordinal = (res->>'ordinal')::bigint
                   AND e.settled_at = (res->>'settled_at')::timestamptz
                   AND e.issuer_id = c#>>'{issuer,issuer_id}'
                   AND e.issuer_lifecycle_epoch::text = c#>>'{issuer,issuer_lifecycle_epoch}'
                   AND pg_catalog.encode(e.issuer_restore_marker, 'hex') = c#>>'{issuer,issuer_restore_marker}'
                   AND e.issuer_authority_epoch = c#>>'{issuer,issuer_authority_epoch}'
                   AND e.signing_key_id = c#>>'{issuer,signing_key_id}'
                   AND e.comparison_key_id = res->>'comparison_key_id'
                   AND pg_catalog.encode(e.input_commitment, 'hex') = member_digest;
            ELSIF res->>'branch' = 'reuse' THEN
                member_digest := res->>'conflicting_commitment';
                branch_byte := '01';
                SELECT e.canonical_body, e.signed_bytes INTO stored_body, stored_signature
                  FROM @app@.sync_reuse_refusals AS e
                  JOIN @app@.sync_receipts AS o ON o.account_id = e.account_id AND o.operation_id = e.operation_id
                      AND o.comparison_key_id = e.comparison_key_id AND o.input_commitment <> e.conflicting_commitment
                 WHERE e.account_id = NEW.account_id AND e.operation_id = bound_op
                   AND e.comparison_key_id = res->>'comparison_key_id'
                   AND pg_catalog.encode(e.conflicting_commitment, 'hex') = member_digest
                   -- A79: the refusal row's own coordinate is the reservation's
                   -- and its locator the bound issuer, as for a receipt above.
                   AND e.authority_stream = res->>'stream' AND e.acceptance_ordinal = (res->>'ordinal')::bigint
                   AND e.issuer_id = c#>>'{issuer,issuer_id}'
                   AND e.issuer_lifecycle_epoch::text = c#>>'{issuer,issuer_lifecycle_epoch}'
                   AND pg_catalog.encode(e.issuer_restore_marker, 'hex') = c#>>'{issuer,issuer_restore_marker}'
                   AND e.issuer_authority_epoch = c#>>'{issuer,issuer_authority_epoch}'
                   AND e.signing_key_id = c#>>'{issuer,signing_key_id}';
            ELSE
                RAISE EXCEPTION 'sync admission incomplete' USING ERRCODE = 'D0003';
            END IF;
            IF stored_body IS NULL OR COALESCE(member_digest, '') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$' THEN
                RAISE EXCEPTION 'sync admission incomplete' USING ERRCODE = 'D0003';
            END IF;
            descriptor := pg_catalog.decode('01' || branch_byte || (res->>'previous_prefix'), 'hex')
                || bound_op || pg_catalog.decode(member_digest, 'hex')
                || pg_catalog.sha256(pg_catalog.convert_to('{"body":', 'UTF8') || stored_body
                    || pg_catalog.convert_to(',"signature":"' ||
                       pg_catalog.rtrim(pg_catalog.translate(pg_catalog.encode(stored_signature, 'base64'),
                           E'+/\n', '-_'), '=') || '"}', 'UTF8'));
            SELECT EXISTS (
                SELECT FROM @app@.sync_publication_outbox AS p
                 WHERE p.account_id = NEW.account_id AND p.operation_id = bound_op
                   AND p.issuer_stream = res->>'stream' AND p.through_ordinal = (res->>'ordinal')::bigint
                   AND p.proof_kind = 'receipt' AND p.state = 'pending' AND p.witness_proof_ref IS NULL
                   AND p.prefix_members = descriptor
                   AND p.prefix_commitment = pg_catalog.sha256(
                       pg_catalog.convert_to('witself.sync.receipt-prefix.v1', 'UTF8') || pg_catalog.decode('00', 'hex')
                       || pg_catalog.int8send(pg_catalog.octet_length(pg_catalog.convert_to(NEW.account_id, 'UTF8'))::bigint)
                       || pg_catalog.convert_to(NEW.account_id, 'UTF8')
                       || pg_catalog.int8send(pg_catalog.octet_length(pg_catalog.convert_to(res->>'stream', 'UTF8'))::bigint)
                       || pg_catalog.convert_to(res->>'stream', 'UTF8')
                       || pg_catalog.int8send((res->>'ordinal')::bigint) || descriptor)
            ) INTO closed;
        END IF;
        IF closed IS DISTINCT FROM true THEN
            RAISE EXCEPTION 'sync admission incomplete' USING ERRCODE = 'D0003';
        END IF;
    END IF;
    DELETE FROM @app@.sync_writer_capabilities AS b
     WHERE b.account_id = NEW.account_id AND b.principal = NEW.principal AND b.capability = NEW.capability
       AND NOT b.enabled AND b.revoked_generation = 0 AND b.capture_epoch = NEW.capture_epoch;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission incomplete' USING ERRCODE = 'D0003';
    END IF;
    RETURN NULL;
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission incomplete' USING ERRCODE = 'D0003';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_context(account text, op bytea, physical_tx bigint,
                                     backend_pid integer, realm text, agent text)
RETURNS TABLE(original_present boolean, issuer_present boolean)
LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    c jsonb; need text; mode text;
    original_present_v boolean; issuer_present_v boolean;
    inc_lifecycle bigint; inc_marker bytea;
    iss_lifecycle bigint; iss_marker bytea;
    count_inc bigint; count_iss bigint;
BEGIN
    IF realm IS NULL OR agent IS NULL THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    -- Peek at the capsule's bound mode without calling sync_d_require (which
    -- is scoped to a single mode's right). The row is the only one with the
    -- reserved prefix for this backend; sync_d_require rechecks it for real.
    SELECT (b.manifest_version::jsonb)->>'mode' INTO mode
      FROM @app@.sync_writer_capabilities AS b
     WHERE b.account_id = account AND b.principal = session_user
       AND b.capability = ('$d/open/' || physical_tx::text || '/' || backend_pid::text)
       AND NOT b.enabled AND b.revoked_generation = 0;
    IF mode IS NULL THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    IF mode = 'source' THEN
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.source');
        need := 'preferences.d.source';
    ELSE
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.inspect');
        -- A56(3): sync_d_context reads the capsule's mutable key `read_miss`,
        -- which has no writer until piece 2 (sync_d_read). Refuse a value that
        -- is not of the exact shape the writer will produce (two 32-byte hex
        -- digest strings and a non-empty comparison_key_id string) with the
        -- integrity SQLSTATE of this cut family (D0003). The guard is nested
        -- so the leftmost branch (type = object) runs alone before any
        -- operator that would raise on a scalar (e.g. `jsonb - text[]`): PL/
        -- pgSQL short-circuits OR today, but the nesting makes that true
        -- regardless of planner choice. Each scalar kind (string, number,
        -- boolean, null, array) is explicitly surfaced as D0003 by its own
        -- test leaf.
        IF (c->'read_miss') IS NOT NULL THEN
            IF pg_catalog.jsonb_typeof(c->'read_miss') IS DISTINCT FROM 'object' THEN
                RAISE EXCEPTION 'sync admission read miss corrupt' USING ERRCODE = 'D0003';
            END IF;
            IF NOT ((c->'read_miss') ?& ARRAY['conflict', 'original_input', 'comparison_key_id'])
               OR (c->'read_miss') - ARRAY['conflict', 'original_input', 'comparison_key_id'] <> '{}'::jsonb
               OR pg_catalog.jsonb_typeof(c#>'{read_miss,conflict}') IS DISTINCT FROM 'string'
               OR pg_catalog.jsonb_typeof(c#>'{read_miss,original_input}') IS DISTINCT FROM 'string'
               OR pg_catalog.jsonb_typeof(c#>'{read_miss,comparison_key_id}') IS DISTINCT FROM 'string'
               OR (c#>>'{read_miss,conflict}') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$'
               OR (c#>>'{read_miss,original_input}') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$'
               OR (c#>>'{read_miss,comparison_key_id}') = '' THEN
                RAISE EXCEPTION 'sync admission read miss corrupt' USING ERRCODE = 'D0003';
            END IF;
        END IF;
        IF c->>'disposition' = 'absent' AND c->>'phase' = 'initial' THEN
            need := 'preferences.d.new';
        ELSIF c->>'disposition' = 'terminal' AND c->>'phase' = 'initial'
              AND (c->'read_miss') IS NOT NULL THEN
            need := 'preferences.d.reuse';
        ELSE
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
    END IF;
    IF c->>'realm' IS DISTINCT FROM realm OR c->>'agent' IS DISTINCT FROM agent THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    IF need <> 'preferences.d.source' THEN
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, need);
    END IF;

    -- sync_d_open writes both keys of `incoming.original_*` for inbound AND
    -- source capsules; a null or absent value at read time means the capsule
    -- was tampered with in this transaction (the trigger refuses to commit
    -- such a capsule, but the read happens before commit). Surface it as a
    -- cut-family integrity refusal (D0003) rather than silently answering
    -- `(false, …)` from a count query that finds nothing.
    IF (c#>>'{incoming,original_lifecycle_epoch}') IS NULL
       OR (c#>>'{incoming,original_restore_marker}') IS NULL THEN
        RAISE EXCEPTION 'sync admission capsule incoming corrupt' USING ERRCODE = 'D0003';
    END IF;

    inc_lifecycle := (c#>>'{incoming,original_lifecycle_epoch}')::bigint;
    inc_marker := pg_catalog.decode(c#>>'{incoming,original_restore_marker}', 'hex');

    -- A57: no row lock on sync_incarnations. The rows are immutable evidence:
    -- the table's own triggers refuse UPDATE/DELETE and TRUNCATE (A57 cites
    -- `sync_evidence_immutable` and `sync_evidence_no_truncate` on this table
    -- at sync_migrations/0001_sync_schema.sql:294-297), and the one production
    -- writer only inserts, so a "present" answer stays true for the length of
    -- the binding and an "absent" answer can only become "present" after this
    -- routine has already led to a refusal; the routine errs towards refusal.
    SELECT pg_catalog.count(*) INTO count_inc FROM @app@.sync_incarnations AS i
     WHERE i.account_id = account AND i.lifecycle_epoch = inc_lifecycle
       AND i.restore_marker = inc_marker;
    IF count_inc > 1 THEN
        RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
    END IF;
    original_present_v := (count_inc = 1);

    IF mode = 'source' THEN
        issuer_present_v := true;
    ELSE
        -- sync_d_open requires the issuer sub-object for inbound bindings, so
        -- a null/absent issuer key at read time is the same tampered-capsule
        -- shape handled above; surface it as D0003 rather than counting zero.
        IF (c#>>'{issuer,issuer_lifecycle_epoch}') IS NULL
           OR (c#>>'{issuer,issuer_restore_marker}') IS NULL THEN
            RAISE EXCEPTION 'sync admission capsule issuer corrupt' USING ERRCODE = 'D0003';
        END IF;
        iss_lifecycle := (c#>>'{issuer,issuer_lifecycle_epoch}')::bigint;
        iss_marker := pg_catalog.decode(c#>>'{issuer,issuer_restore_marker}', 'hex');
        SELECT pg_catalog.count(*) INTO count_iss FROM @app@.sync_incarnations AS i
         WHERE i.account_id = account AND i.lifecycle_epoch = iss_lifecycle
           AND i.restore_marker = iss_marker;
        IF count_iss > 1 THEN
            RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
        END IF;
        issuer_present_v := (count_iss = 1);
    END IF;

    original_present := original_present_v;
    issuer_present := issuer_present_v;
    RETURN NEXT;
    RETURN;
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_check_prefix(account text, op bytea, physical_tx bigint,
                                          backend_pid integer, stream text, at_ordinal bigint)
RETURNS bytea LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    c jsonb; cur bigint := 1;
    prev_prefix bytea := pg_catalog.decode(pg_catalog.repeat('00', 32), 'hex');
    member @app@.sync_publication_outbox%ROWTYPE;
    expected_prefix bytea; descriptor_prev bytea; bound_stream text;
BEGIN
    c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.inspect');
    -- A56(3): sync_d_check_prefix reads the capsule's mutable key `read_last`,
    -- which has no writer until piece 3 (sync_d_read). Refuse a value that is
    -- not of the exact shape the writer will produce, with the integrity
    -- SQLSTATE of this cut family (D0003). The guard is nested so the leftmost
    -- branch (type = object) runs alone before any operator that would raise
    -- on a scalar (e.g. `jsonb - text[]`): PL/pgSQL short-circuits OR today,
    -- but the nesting makes that true regardless of planner choice. Each
    -- scalar kind (string, number, boolean, null, array) is explicitly
    -- surfaced as D0003 by its own test leaf.
    IF (c->'read_last') IS NOT NULL THEN
        IF pg_catalog.jsonb_typeof(c->'read_last') IS DISTINCT FROM 'object' THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
        IF NOT ((c->'read_last') ?& ARRAY['branch', 'issuer_id', 'authority_stream', 'signing_key_id',
                                           'issuer_lifecycle_epoch', 'issuer_restore_marker',
                                           'issuer_authority_epoch', 'comparison_key_id', 'ordinal'])
           OR (c->'read_last') - ARRAY['branch', 'issuer_id', 'authority_stream', 'signing_key_id',
                                        'issuer_lifecycle_epoch', 'issuer_restore_marker',
                                        'issuer_authority_epoch', 'comparison_key_id', 'ordinal']
                <> '{}'::jsonb
           OR pg_catalog.jsonb_typeof(c#>'{read_last,branch}') IS DISTINCT FROM 'string'
           OR (c#>>'{read_last,branch}') NOT IN ('ordinary', 'reuse')
           OR pg_catalog.jsonb_typeof(c#>'{read_last,issuer_id}') IS DISTINCT FROM 'string'
           OR (c#>>'{read_last,issuer_id}') = ''
           OR pg_catalog.jsonb_typeof(c#>'{read_last,authority_stream}') IS DISTINCT FROM 'string'
           OR (c#>>'{read_last,authority_stream}') = ''
           OR pg_catalog.jsonb_typeof(c#>'{read_last,signing_key_id}') IS DISTINCT FROM 'string'
           OR (c#>>'{read_last,signing_key_id}') = ''
           OR pg_catalog.jsonb_typeof(c#>'{read_last,issuer_lifecycle_epoch}') IS DISTINCT FROM 'string'
           OR (c#>>'{read_last,issuer_lifecycle_epoch}') COLLATE pg_catalog."C" !~ '^(0|[1-9][0-9]{0,18})$'
           OR pg_catalog.jsonb_typeof(c#>'{read_last,issuer_restore_marker}') IS DISTINCT FROM 'string'
           OR (c#>>'{read_last,issuer_restore_marker}') COLLATE pg_catalog."C" !~ '^[0-9a-f]{32}$'
           OR pg_catalog.jsonb_typeof(c#>'{read_last,issuer_authority_epoch}') IS DISTINCT FROM 'object'
           OR pg_catalog.jsonb_typeof(c#>'{read_last,comparison_key_id}') IS DISTINCT FROM 'string'
           OR (c#>>'{read_last,comparison_key_id}') = ''
           OR pg_catalog.jsonb_typeof(c#>'{read_last,ordinal}') IS DISTINCT FROM 'string'
           OR (c#>>'{read_last,ordinal}') COLLATE pg_catalog."C" !~ '^[1-9][0-9]{0,18}$' THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
        -- A71: the numbers are bounded at what sync_d_read can write, as in
        -- sync_d_verifier's guard: the lifecycle epoch at 9007199254740991
        -- (sync_migrations/0001_sync_schema.sql:85), the ordinal at the bigint
        -- maximum of through_ordinal (:199). The grammar admits only digits.
        IF (c#>>'{read_last,issuer_lifecycle_epoch}')::numeric > 9007199254740991
           OR (c#>>'{read_last,ordinal}')::numeric > 9223372036854775807 THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
    END IF;
    bound_stream := NULL;
    IF (c->'read_last') IS NOT NULL THEN
        bound_stream := c#>>'{read_last,authority_stream}';
    END IF;
    -- A51/A56: stream must be either the open issuer's stream OR the
    -- read_last stream.
    -- A62: no row lock on sync_publication_outbox. The rows are immutable
    -- evidence: witself_sync_publication_transition at
    -- sync_migrations/0001_sync_schema.sql:347-359 refuses DELETE and refuses
    -- UPDATE of every column the helper reads, permitting only one state
    -- transition (pending to pinned, witness_proof_ref set non-null), and
    -- witself_sync_immutable_evidence refuses TRUNCATE on the table at
    -- :363-364. This is a check of locally held links at the statement's
    -- snapshot, never a proof of durability.
    IF stream IS NULL
       OR NOT (stream = (c#>>'{issuer,authority_stream}')
            OR (bound_stream IS NOT NULL AND stream = bound_stream)) THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    IF at_ordinal IS NULL OR at_ordinal < 0 THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    IF at_ordinal = 0 THEN
        RETURN prev_prefix;
    END IF;
    WHILE cur <= at_ordinal LOOP
        SELECT p.* INTO member FROM @app@.sync_publication_outbox AS p
         WHERE p.account_id = account AND p.issuer_stream = stream
           AND p.through_ordinal = cur;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
        END IF;
        -- SPEC3:484 "Descriptor exactly 114 bytes" (A114 OC7, FIN2, the
        -- descriptor's first writer): a shorter or a longer member is refused.
        IF pg_catalog.octet_length(member.prefix_members) <> 2 + 32 + 16 + 32 + 32 THEN
            RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
        END IF;
        descriptor_prev := pg_catalog.substr(member.prefix_members, 3, 32);
        IF descriptor_prev IS DISTINCT FROM prev_prefix THEN
            RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
        END IF;
        expected_prefix := pg_catalog.sha256(
            pg_catalog.convert_to('witself.sync.receipt-prefix.v1', 'UTF8') || pg_catalog.decode('00', 'hex')
            || pg_catalog.int8send(pg_catalog.octet_length(pg_catalog.convert_to(account, 'UTF8'))::bigint)
            || pg_catalog.convert_to(account, 'UTF8')
            || pg_catalog.int8send(pg_catalog.octet_length(pg_catalog.convert_to(stream, 'UTF8'))::bigint)
            || pg_catalog.convert_to(stream, 'UTF8')
            || pg_catalog.int8send(cur) || member.prefix_members);
        IF expected_prefix IS DISTINCT FROM member.prefix_commitment THEN
            RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
        END IF;
        prev_prefix := member.prefix_commitment;
        cur := cur + 1;
    END LOOP;
    RETURN prev_prefix;
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_observe(account text, op bytea, physical_tx bigint,
                                     backend_pid integer, realm text, agent text, purpose text)
RETURNS TABLE(observed text, prior_id bytea, prior_envelope bytea)
LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    c jsonb;
    mode text;
    bound_observed jsonb;
    is_collision boolean;
    status_out text;
    orig_lif bigint;
    orig_mark bytea;
    iss_lif bigint;
    iss_mark bytea;
    basis jsonb;
    pref_found boolean;
    decimal_rx constant text := '^(0|[1-9][0-9]{0,18})$';
    hex32_rx constant text := '^[0-9a-f]{32}$';
    label_rx constant text := '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$';
BEGIN
    -- Pieces OBS1 to OBS3 of the observe cut (A81, A93, A96, A103): the
    -- purposes `source` and `ordinary` answer `collision` for a collision; an
    -- inbound `ordinary` observation that is no collision answers `absent`
    -- when the target's preference row is absent under the locks, whatever
    -- prior the frozen basis declares (A103: the status is a property of the
    -- target, the declared basis is Go's to judge), and `unavailable` when the
    -- row is present, whatever the basis says (the answer `operation`, a
    -- comparison with the latest protected touch, waits for the Stage cut's
    -- second piece, A93: its first piece writes such a touch). The purpose
    -- `target_only` (A96) is made for an inbound binding whose disposition is
    -- `absent`, with the right new, or `terminal` with a recorded miss of the
    -- reuse read, with the right reuse; it answers `target_only`, or
    -- `collision` where the opening froze one. A `source` observation that is
    -- no collision is refused in one statement until a later cut installs it.
    -- Every refusal up to the lock of the live agent takes no row lock (A82,
    -- A86, A87, A96). A collision is the frozen predicate sync_d_open
    -- recorded, and `absent`, `unavailable` and `target_only` say only what
    -- the stored rows show; SQL authenticates nothing here (A2).
    IF purpose IS NULL OR purpose NOT IN ('ordinary', 'target_only', 'source') THEN
        RAISE EXCEPTION 'sync admission denied: observe purpose rejected' USING ERRCODE = 'D0001';
    END IF;
    IF realm IS NULL OR agent IS NULL THEN
        RAISE EXCEPTION 'sync admission denied: observe target missing' USING ERRCODE = 'D0001';
    END IF;
    -- The bound mode, peeked as sync_d_context peeks it; sync_d_require then
    -- checks the row for that mode's own right.
    SELECT (b.manifest_version::jsonb)->>'mode' INTO mode
      FROM @app@.sync_writer_capabilities AS b
     WHERE b.account_id = account AND b.principal = session_user
       AND b.capability = ('$d/open/' || physical_tx::text || '/' || backend_pid::text)
       AND NOT b.enabled AND b.revoked_generation = 0;
    IF mode IS NULL THEN
        RAISE EXCEPTION 'sync admission denied: observe unbound' USING ERRCODE = 'D0001';
    END IF;
    IF mode = 'source' THEN
        IF purpose <> 'source' THEN
            RAISE EXCEPTION 'sync admission denied: observe mode mismatch source' USING ERRCODE = 'D0001';
        END IF;
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.source');
        -- A87: the disposition is read back only as sync_d_open writes it for
        -- a source binding, `source` (0004:541); anything else is D0003.
        IF c->>'disposition' IS DISTINCT FROM 'source' THEN
            RAISE EXCEPTION 'sync admission capsule disposition corrupt' USING ERRCODE = 'D0003';
        END IF;
    ELSIF mode = 'inbound' THEN
        IF purpose = 'source' THEN
            RAISE EXCEPTION 'sync admission denied: observe mode mismatch inbound' USING ERRCODE = 'D0001';
        END IF;
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.inspect');
        -- A87: the disposition is one of the values sync_d_open records for
        -- an inbound binding (legacy, source_only or terminal at
        -- 0004:523-529, absent at 0004:532), else D0003, for both purposes.
        IF (c->>'disposition') IS NULL
           OR (c->>'disposition') NOT IN ('absent', 'terminal', 'legacy', 'source_only') THEN
            RAISE EXCEPTION 'sync admission capsule disposition corrupt' USING ERRCODE = 'D0003';
        END IF;
        IF purpose = 'ordinary' THEN
            -- A87: an ordinary observe is made for a new operation; any
            -- disposition but `absent` is refused.
            IF (c->>'disposition') <> 'absent' THEN
                RAISE EXCEPTION 'sync admission denied: observe operation not new' USING ERRCODE = 'D0001';
            END IF;
            c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.new');
        ELSIF (c->>'disposition') = 'absent' THEN
            -- A96: the purpose target_only of a new operation needs the right new.
            c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.new');
        ELSIF (c->>'disposition') = 'terminal' AND (c->'read_miss') IS NOT NULL THEN
            -- A96, A56(3), A61: of a terminal operation, after a reuse read
            -- that found no refusal. The recorded miss is read back only in
            -- the shape its one writer, the reuse branch of sync_d_read
            -- (0004:1624-1632), writes it: the nine clauses sync_d_context
            -- holds (0004:786-798), one rule in both routines, else D0003. The
            -- object test stands alone, so no operator below meets a scalar.
            IF pg_catalog.jsonb_typeof(c->'read_miss') IS DISTINCT FROM 'object' THEN
                RAISE EXCEPTION 'sync admission read miss corrupt' USING ERRCODE = 'D0003';
            END IF;
            IF NOT ((c->'read_miss') ?& ARRAY['conflict', 'original_input', 'comparison_key_id'])
               OR (c->'read_miss') - ARRAY['conflict', 'original_input', 'comparison_key_id'] <> '{}'::jsonb
               OR pg_catalog.jsonb_typeof(c#>'{read_miss,conflict}') IS DISTINCT FROM 'string'
               OR pg_catalog.jsonb_typeof(c#>'{read_miss,original_input}') IS DISTINCT FROM 'string'
               OR pg_catalog.jsonb_typeof(c#>'{read_miss,comparison_key_id}') IS DISTINCT FROM 'string'
               OR (c#>>'{read_miss,conflict}') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$'
               OR (c#>>'{read_miss,original_input}') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$'
               OR (c#>>'{read_miss,comparison_key_id}') = '' THEN
                RAISE EXCEPTION 'sync admission read miss corrupt' USING ERRCODE = 'D0003';
            END IF;
            -- A83: sync_d_open freezes a collision only for an operation it
            -- did not find (0004:549-565); a terminal binding's bit is false.
            IF c->'collision' IS DISTINCT FROM 'false'::jsonb THEN
                RAISE EXCEPTION 'sync admission capsule collision corrupt' USING ERRCODE = 'D0003';
            END IF;
            c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.reuse');
        END IF;
        -- A96: target_only of any other binding (legacy, source_only, or
        -- terminal without a recorded miss) is refused after the record below
        -- is read against its writer, and before any lock.
    ELSE
        RAISE EXCEPTION 'sync admission denied: observe mode unknown' USING ERRCODE = 'D0001';
    END IF;
    -- The contract's "check exact open target": T is the opened realm and agent.
    IF c->>'realm' IS DISTINCT FROM realm OR c->>'agent' IS DISTINCT FROM agent THEN
        RAISE EXCEPTION 'sync admission denied: observe target not opened' USING ERRCODE = 'D0001';
    END IF;
    IF pg_catalog.jsonb_typeof(c->'phase') IS DISTINCT FROM 'string' THEN
        RAISE EXCEPTION 'sync admission capsule phase corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF c->>'phase' IS DISTINCT FROM 'initial' AND c->>'phase' IS DISTINCT FROM 'observed' THEN
        RAISE EXCEPTION 'sync admission denied: observe phase closed' USING ERRCODE = 'D0001';
    END IF;
    -- A82, A85 (3), A90, A96: T is bound once. The call was checked against
    -- the opening above (its purpose against the bound mode, its target
    -- against the opened one: D0001, before the record is read). The record
    -- is then read back only as this routine writes it, else D0003 whatever
    -- the call asks: beside the phase `observed`, in its exact shape (a status
    -- among `collision`, `absent`, `unavailable` and `target_only`, A93, A96,
    -- `target_only` exactly under the purpose `target_only`, whose other
    -- status is `collision`), of the opened target, of a purpose the binding's
    -- mode admits (a source binding records only `collision`), `collision`
    -- exactly over a capsule that froze a collision, and of a purpose the
    -- binding's disposition admits; no basis is read (A103: `absent`, as
    -- `unavailable`, over every basis the first observation admits). Only then
    -- is it compared with the call (D0001), and the same T and purpose again
    -- is answered from it, with no lock and no write.
    bound_observed := c->'observed';
    IF bound_observed IS NOT NULL THEN
        IF c->>'phase' IS DISTINCT FROM 'observed'
           OR pg_catalog.jsonb_typeof(bound_observed) IS DISTINCT FROM 'object' THEN
            RAISE EXCEPTION 'sync admission capsule observed corrupt' USING ERRCODE = 'D0003';
        END IF;
        IF NOT (bound_observed ?& ARRAY['realm', 'agent', 'purpose', 'status'])
           OR bound_observed - ARRAY['realm', 'agent', 'purpose', 'status'] <> '{}'::jsonb
           OR pg_catalog.jsonb_typeof(bound_observed->'realm') IS DISTINCT FROM 'string'
           OR pg_catalog.jsonb_typeof(bound_observed->'agent') IS DISTINCT FROM 'string'
           OR pg_catalog.jsonb_typeof(bound_observed->'purpose') IS DISTINCT FROM 'string'
           OR pg_catalog.jsonb_typeof(bound_observed->'status') IS DISTINCT FROM 'string'
           OR (bound_observed->>'purpose') NOT IN ('ordinary', 'source', 'target_only')
           OR (bound_observed->>'status') NOT IN ('collision', 'absent', 'unavailable', 'target_only')
           OR ((bound_observed->>'purpose') = 'target_only'
               AND (bound_observed->>'status') NOT IN ('target_only', 'collision'))
           OR ((bound_observed->>'status') = 'target_only'
               AND (bound_observed->>'purpose') <> 'target_only') THEN
            RAISE EXCEPTION 'sync admission capsule observed corrupt' USING ERRCODE = 'D0003';
        END IF;
        -- A90, A96: the record is written only for the opened target and for
        -- a purpose of the binding's mode (`source` for a source binding,
        -- `ordinary` or `target_only` for an inbound one); a source binding
        -- records no status but `collision` (A93). Any other is a record its
        -- writer cannot have written.
        IF (bound_observed->>'realm') IS DISTINCT FROM (c->>'realm')
           OR (bound_observed->>'agent') IS DISTINCT FROM (c->>'agent')
           OR (CASE WHEN mode = 'source' THEN (bound_observed->>'purpose') <> 'source'
                    ELSE (bound_observed->>'purpose') NOT IN ('ordinary', 'target_only') END)
           OR (mode = 'source' AND (bound_observed->>'status') IS DISTINCT FROM 'collision') THEN
            RAISE EXCEPTION 'sync admission capsule observed outside opening' USING ERRCODE = 'D0003';
        END IF;
        -- A90 (the look's N4) and A93, both directions: the record says
        -- collision exactly over a capsule whose frozen bit (top level,
        -- A85 (4)) is the JSON true, and any other status exactly over one
        -- whose bit is the JSON false.
        IF (bound_observed->>'status') = 'collision' THEN
            IF c->'collision' IS DISTINCT FROM 'true'::jsonb THEN
                RAISE EXCEPTION 'sync admission capsule observed without collision' USING ERRCODE = 'D0003';
            END IF;
        ELSIF c->'collision' IS DISTINCT FROM 'false'::jsonb THEN
            RAISE EXCEPTION 'sync admission capsule observed without collision' USING ERRCODE = 'D0003';
        END IF;
        -- A87, A96: `ordinary` is recorded only over the disposition absent,
        -- `target_only` only over absent or over terminal with a recorded miss.
        IF ((bound_observed->>'purpose') = 'ordinary' AND (c->>'disposition') <> 'absent')
           OR ((bound_observed->>'purpose') = 'target_only'
               AND (c->>'disposition') <> 'absent'
               AND ((c->>'disposition') <> 'terminal' OR (c->'read_miss') IS NULL)) THEN
            RAISE EXCEPTION 'sync admission capsule observed outside disposition' USING ERRCODE = 'D0003';
        END IF;
        -- A82, A96: another purpose than the record's is the caller's, one
        -- purpose per binding: an inbound binding that observed with one of
        -- its two purposes refuses the other. Another target cannot reach
        -- this (the check above made the call's target the opened one, and
        -- the record's target is the opened one); it stays (A84).
        IF (bound_observed->>'realm') IS DISTINCT FROM realm
           OR (bound_observed->>'agent') IS DISTINCT FROM agent
           OR (bound_observed->>'purpose') IS DISTINCT FROM purpose THEN
            RAISE EXCEPTION 'sync admission denied: observe target mismatch' USING ERRCODE = 'D0001';
        END IF;
        observed := bound_observed->>'status';
        prior_id := NULL;
        prior_envelope := NULL;
        RETURN NEXT;
        RETURN;
    END IF;
    IF c->>'phase' IS DISTINCT FROM 'initial' THEN
        RAISE EXCEPTION 'sync admission capsule phase corrupt' USING ERRCODE = 'D0003';
    END IF;
    -- A96, A89: the purpose target_only of a binding that cannot be observed
    -- so is the caller's: an existing operation that is not terminal (legacy
    -- or source_only), in one statement, and a terminal one without a
    -- recorded miss. Both before any lock.
    IF purpose = 'target_only' THEN
        IF (c->>'disposition') NOT IN ('absent', 'terminal') THEN
            RAISE EXCEPTION 'sync admission denied: observe target_only against wrong disposition' USING ERRCODE = 'D0001';
        END IF;
        IF (c->>'disposition') = 'terminal' AND (c->'read_miss') IS NULL THEN
            RAISE EXCEPTION 'sync admission denied: observe target_only without reuse miss' USING ERRCODE = 'D0001';
        END IF;
    END IF;
    -- A83: every member this routine reads is guarded at its writer's bounds
    -- (sync_d_open, 0004:332-420) before any cast.
    IF pg_catalog.jsonb_typeof(c->'incoming') IS DISTINCT FROM 'object' THEN
        RAISE EXCEPTION 'sync admission capsule incoming corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF pg_catalog.jsonb_typeof(c->'collision') IS DISTINCT FROM 'boolean' THEN
        RAISE EXCEPTION 'sync admission capsule collision corrupt' USING ERRCODE = 'D0003';
    END IF;
    is_collision := (c->>'collision')::boolean;
    IF pg_catalog.jsonb_typeof(c#>'{incoming,original_lifecycle_epoch}') IS DISTINCT FROM 'string'
       OR (c#>>'{incoming,original_lifecycle_epoch}') COLLATE pg_catalog."C" !~ decimal_rx
       OR (c#>>'{incoming,original_lifecycle_epoch}')::numeric > 9007199254740991 THEN
        RAISE EXCEPTION 'sync admission capsule incoming corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF pg_catalog.jsonb_typeof(c#>'{incoming,original_restore_marker}') IS DISTINCT FROM 'string'
       OR (c#>>'{incoming,original_restore_marker}') COLLATE pg_catalog."C" !~ hex32_rx THEN
        RAISE EXCEPTION 'sync admission capsule incoming corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF mode = 'inbound' THEN
        IF pg_catalog.jsonb_typeof(c->'issuer') IS DISTINCT FROM 'object' THEN
            RAISE EXCEPTION 'sync admission capsule issuer corrupt' USING ERRCODE = 'D0003';
        END IF;
        IF pg_catalog.jsonb_typeof(c#>'{issuer,issuer_lifecycle_epoch}') IS DISTINCT FROM 'string'
           OR (c#>>'{issuer,issuer_lifecycle_epoch}') COLLATE pg_catalog."C" !~ decimal_rx
           OR (c#>>'{issuer,issuer_lifecycle_epoch}')::numeric > 9007199254740991
           OR pg_catalog.jsonb_typeof(c#>'{issuer,issuer_restore_marker}') IS DISTINCT FROM 'string'
           OR (c#>>'{issuer,issuer_restore_marker}') COLLATE pg_catalog."C" !~ hex32_rx
           OR pg_catalog.jsonb_typeof(c#>'{issuer,issuer_id}') IS DISTINCT FROM 'string'
           OR (c#>>'{issuer,issuer_id}') COLLATE pg_catalog."C" !~ label_rx
           OR pg_catalog.jsonb_typeof(c#>'{issuer,authority_stream}') IS DISTINCT FROM 'string'
           OR (c#>>'{issuer,authority_stream}') COLLATE pg_catalog."C" !~ label_rx
           OR pg_catalog.jsonb_typeof(c#>'{issuer,signing_key_id}') IS DISTINCT FROM 'string'
           OR (c#>>'{issuer,signing_key_id}') COLLATE pg_catalog."C" !~ label_rx THEN
            RAISE EXCEPTION 'sync admission capsule issuer corrupt' USING ERRCODE = 'D0003';
        END IF;
        -- A83, A94, A103: the frozen basis of an observation that is no
        -- collision is read back only in its writer's shapes. sync_d_open
        -- freezes for an inbound binding a basis that is the JSON null or an
        -- object whose prior has the kind absent (exactly {"kind":"absent"}),
        -- baseline or operation (0004:421-482); any other is not of its
        -- writer's shape. The answer no longer depends on the declared prior
        -- (A103); the guard stays, so a basis its writer cannot have frozen is
        -- refused before any lock, whatever the preference row. A target_only
        -- observation reads no basis; the guard holds for it as well (A96 took
        -- the sheet's design), and every opening's basis passes it.
        IF NOT is_collision THEN
            basis := c#>'{expected,basis}';
            IF basis IS NULL
               OR (basis <> 'null'::jsonb
                   AND (pg_catalog.jsonb_typeof(basis#>'{prior,kind}') IS DISTINCT FROM 'string'
                        OR (basis#>>'{prior,kind}') NOT IN ('absent', 'baseline', 'operation')
                        OR ((basis#>>'{prior,kind}') = 'absent'
                            AND basis->'prior' <> '{"kind":"absent"}'::jsonb))) THEN
                RAISE EXCEPTION 'sync admission capsule basis corrupt' USING ERRCODE = 'D0003';
            END IF;
        END IF;
    END IF;
    -- L4 (A85 (1)): the live agent, then its preference row, on the collision
    -- path too. The contract's L4 locks the joined live, in-scope agent
    -- "FOR UPDATE OF the agent": the realm's row is joined, not held.
    PERFORM 1 FROM @app@.agents AS g
     JOIN @app@.realms AS r ON r.id = g.realm_id
     WHERE g.id = agent AND g.realm_id = realm AND r.account_id = account
       AND g.deleted_at IS NULL AND r.deleted_at IS NULL
     FOR UPDATE OF g;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission denied: observe target not live' USING ERRCODE = 'D0001';
    END IF;
    -- A90, the contract's section 4 ("All reads following a possibly blocking
    -- lock use a subsequent SQL command ...; never a single lock-and-select
    -- snapshot"; L4: "Recheck account/realm/agent, life/revocation"): the
    -- statement above may have waited for the agent's row, and a wait
    -- re-reads only the locked row; the joined realm stays as it was before
    -- the wait. A statement of its own reads the target again.
    IF NOT EXISTS (
        SELECT FROM @app@.agents AS tg
        JOIN @app@.realms AS tr ON tr.id = tg.realm_id
        WHERE tg.id = agent AND tg.realm_id = realm AND tr.account_id = account
          AND tg.deleted_at IS NULL AND tr.deleted_at IS NULL
    ) THEN
        RAISE EXCEPTION 'sync admission denied: observe target not live' USING ERRCODE = 'D0001';
    END IF;
    -- The preference row FOR UPDATE when it exists. Its absence is fenced by
    -- the agent's row held FOR UPDATE above: an insert of the row checks its
    -- foreign key to the agent FOR KEY SHARE, which waits for this
    -- transaction (A93; the contract's L4: "the agent lock fences absence").
    -- This statement runs after the agent's lock, so it sees a row another
    -- session committed while the call waited.
    PERFORM 1 FROM @app@.agent_dashboard_preferences AS p
     WHERE p.account_id = account AND p.realm_id = realm AND p.agent_id = agent
     FOR UPDATE;
    pref_found := FOUND;
    -- L4b (A85 (1), (2)): the existing original incarnation; for an inbound
    -- binding also the issuing incarnation, the two in the order of their
    -- full primary key and once when they are one row, then the issuing
    -- verifier row.
    IF mode = 'source' THEN
        PERFORM 1 FROM @app@.sync_incarnations AS i
         WHERE i.account_id = account
           AND i.lifecycle_epoch = (c#>>'{incoming,original_lifecycle_epoch}')::bigint
           AND i.restore_marker = pg_catalog.decode(c#>>'{incoming,original_restore_marker}', 'hex')
         FOR KEY SHARE;
    ELSE
        orig_lif := (c#>>'{incoming,original_lifecycle_epoch}')::bigint;
        orig_mark := pg_catalog.decode(c#>>'{incoming,original_restore_marker}', 'hex');
        iss_lif := (c#>>'{issuer,issuer_lifecycle_epoch}')::bigint;
        iss_mark := pg_catalog.decode(c#>>'{issuer,issuer_restore_marker}', 'hex');
        IF orig_lif < iss_lif OR (orig_lif = iss_lif AND orig_mark <= iss_mark) THEN
            PERFORM 1 FROM @app@.sync_incarnations AS i
             WHERE i.account_id = account AND i.lifecycle_epoch = orig_lif
               AND i.restore_marker = orig_mark FOR KEY SHARE;
            IF orig_lif <> iss_lif OR orig_mark <> iss_mark THEN
                PERFORM 1 FROM @app@.sync_incarnations AS i
                 WHERE i.account_id = account AND i.lifecycle_epoch = iss_lif
                   AND i.restore_marker = iss_mark FOR KEY SHARE;
            END IF;
        ELSE
            PERFORM 1 FROM @app@.sync_incarnations AS i
             WHERE i.account_id = account AND i.lifecycle_epoch = iss_lif
               AND i.restore_marker = iss_mark FOR KEY SHARE;
            PERFORM 1 FROM @app@.sync_incarnations AS i
             WHERE i.account_id = account AND i.lifecycle_epoch = orig_lif
               AND i.restore_marker = orig_mark FOR KEY SHARE;
        END IF;
        PERFORM 1 FROM @app@.sync_verifier_history AS v
         WHERE v.account_id = account
           AND v.issuer_id = c#>>'{issuer,issuer_id}'
           AND v.authority_stream = c#>>'{issuer,authority_stream}'
           AND v.signing_key_id = c#>>'{issuer,signing_key_id}'
         FOR SHARE;
    END IF;
    -- A81, A93, A96, A103: the collision arm, for every purpose; a source
    -- observation that is no collision belongs to the Source and Stage cuts;
    -- an inbound target_only one is `target_only` with the two other columns
    -- NULL; an inbound ordinary one is `absent` when the preference row is
    -- absent under the locks, whatever prior the frozen basis declares (the
    -- status is a property of the target; the declared basis is Go's to
    -- judge), and `unavailable` when it is present (an answer, not a refusal,
    -- until the Stage cut's second piece installs `operation`, A93).
    IF is_collision THEN
        status_out := 'collision';
    ELSIF mode = 'source' THEN
        RAISE EXCEPTION 'sync admission denied: observe prior observation not installed'
            USING ERRCODE = 'D0001';
    ELSIF purpose = 'target_only' THEN
        status_out := 'target_only';
    ELSIF NOT pref_found THEN
        status_out := 'absent';
    ELSE
        status_out := 'unavailable';
    END IF;
    UPDATE @app@.sync_writer_capabilities AS b
       SET manifest_version = (c
           || pg_catalog.jsonb_build_object('phase', 'observed',
                'observed', pg_catalog.jsonb_build_object(
                    'realm', realm, 'agent', agent,
                    'purpose', purpose, 'status', status_out))
           )::text
     WHERE b.account_id = account AND b.principal = session_user
       AND b.capability = ('$d/open/' || physical_tx::text || '/' || backend_pid::text)
       AND NOT b.enabled AND b.revoked_generation = 0
       AND (b.manifest_version::jsonb)->>'phase' = 'initial';
    -- A84: nothing else writes this row inside this statement of this
    -- transaction, so the guard below cannot be reached; it stays (A37).
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission capsule gone' USING ERRCODE = 'D0003';
    END IF;
    observed := status_out;
    prior_id := NULL;
    prior_envelope := NULL;
    RETURN NEXT;
    RETURN;
-- A83: a cast that fails after the guards says the stored binding is broken
-- (a capsule that is not JSON fails the mode peek's cast): D0003, never D0001.
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission capsule cast failure' USING ERRCODE = 'D0003';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_read(account text, op bytea, physical_tx bigint,
                                  backend_pid integer, conflict bytea)
RETURNS TABLE(found boolean, op_key text, op_input bytea, body bytea,
              signature bytea, history jsonb, ordinal bigint, settled_at timestamptz,
              retain_until timestamptz, prefix_members bytea, prefix_commitment bytea,
              receipt_status text, receipt_reason text, result_commitment bytea,
              causal_result bytea)
LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    c jsonb;
    op_row @app@.sync_operations%ROWTYPE;
    rec @app@.sync_receipts%ROWTYPE;
    ref @app@.sync_reuse_refusals%ROWTYPE;
    outbox @app@.sync_publication_outbox%ROWTYPE;
    is_reuse boolean := (conflict IS NOT NULL);
    branch text;
    branch_byte text;
    member_digest text;
    expect_prefix bytea;
    descriptor bytea;
    computed_prefix bytea;
    storedbody bytea;
    storedsig bytea;
    storedcompkey text;
    count_outbox bigint;
    rl jsonb;
    rm jsonb;
    -- A79: the issuer locator the read is about: the terminal receipt's for
    -- the ordinary read, the stored refusal row's own for the reuse read.
    loc_issuer_id text;
    loc_authority_stream text;
    loc_signing_key_id text;
    loc_issuer_lifecycle_epoch bigint;
    loc_issuer_restore_marker bytea;
    loc_issuer_authority_epoch text;
BEGIN
    c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.inspect');
    IF c->>'mode' IS DISTINCT FROM 'inbound' THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    -- A70: `sync_d_read` is an entry of phase `initial` only, as the
    -- contract's "Closed phase transitions" names (every read entry's
    -- phases are enumerated and the read of stored evidence is `initial`
    -- only). The check stands directly after the mode check, before any
    -- row is read or locked. NULL-safe via IS DISTINCT FROM: the
    -- capsule's phase is a non-null string on every well-formed
    -- admission (sync_d_binding_end_fn's identity guard requires it);
    -- the matching D0001 is the one sync_d_context on main returns for a
    -- later phase.
    IF c->>'phase' IS DISTINCT FROM 'initial' THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    -- A65: a call with a conflict digest is the reuse read (piece 4): the read
    -- of a stored refusal for a caller whose input differs from the one the
    -- operation was admitted with. It needs the inspect right only, the one
    -- sync_d_require checked above. A conflict digest is exactly 32 bytes; any
    -- other length is the caller's error.
    IF is_reuse AND pg_catalog.octet_length(conflict) IS DISTINCT FROM 32 THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    -- A56(3), A71: this routine reads its own two records from here on (A76),
    -- so it refuses a value that is not of the exact shape it writes with the
    -- integrity SQLSTATE, condition for condition as the other readers do:
    -- `read_last` as sync_d_check_prefix and sync_d_verifier check it,
    -- `read_miss` as sync_d_context checks it. The guards read no row.
    rl := c->'read_last';
    rm := c->'read_miss';
    IF rl IS NOT NULL THEN
        IF pg_catalog.jsonb_typeof(rl) IS DISTINCT FROM 'object' THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
        IF NOT (rl ?& ARRAY['branch', 'issuer_id', 'authority_stream', 'signing_key_id',
                            'issuer_lifecycle_epoch', 'issuer_restore_marker',
                            'issuer_authority_epoch', 'comparison_key_id', 'ordinal'])
           OR rl - ARRAY['branch', 'issuer_id', 'authority_stream', 'signing_key_id',
                         'issuer_lifecycle_epoch', 'issuer_restore_marker',
                         'issuer_authority_epoch', 'comparison_key_id', 'ordinal'] <> '{}'::jsonb
           OR pg_catalog.jsonb_typeof(rl->'branch') IS DISTINCT FROM 'string'
           OR (rl->>'branch') NOT IN ('ordinary', 'reuse')
           OR pg_catalog.jsonb_typeof(rl->'issuer_id') IS DISTINCT FROM 'string'
           OR (rl->>'issuer_id') = ''
           OR pg_catalog.jsonb_typeof(rl->'authority_stream') IS DISTINCT FROM 'string'
           OR (rl->>'authority_stream') = ''
           OR pg_catalog.jsonb_typeof(rl->'signing_key_id') IS DISTINCT FROM 'string'
           OR (rl->>'signing_key_id') = ''
           OR pg_catalog.jsonb_typeof(rl->'issuer_lifecycle_epoch') IS DISTINCT FROM 'string'
           OR (rl->>'issuer_lifecycle_epoch') COLLATE pg_catalog."C" !~ '^(0|[1-9][0-9]{0,18})$'
           OR pg_catalog.jsonb_typeof(rl->'issuer_restore_marker') IS DISTINCT FROM 'string'
           OR (rl->>'issuer_restore_marker') COLLATE pg_catalog."C" !~ '^[0-9a-f]{32}$'
           OR pg_catalog.jsonb_typeof(rl->'issuer_authority_epoch') IS DISTINCT FROM 'object'
           OR pg_catalog.jsonb_typeof(rl->'comparison_key_id') IS DISTINCT FROM 'string'
           OR (rl->>'comparison_key_id') = ''
           OR pg_catalog.jsonb_typeof(rl->'ordinal') IS DISTINCT FROM 'string'
           OR (rl->>'ordinal') COLLATE pg_catalog."C" !~ '^[1-9][0-9]{0,18}$' THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
        -- A71: the bounds of what this routine writes: the lifecycle epoch of
        -- sync_receipts (sync_migrations/0001_sync_schema.sql:85) and the
        -- bigint ordinal of the outbox (:199); the grammar admits digits only.
        IF (rl->>'issuer_lifecycle_epoch')::numeric > 9007199254740991
           OR (rl->>'ordinal')::numeric > 9223372036854775807 THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
    END IF;
    IF rm IS NOT NULL THEN
        IF pg_catalog.jsonb_typeof(rm) IS DISTINCT FROM 'object' THEN
            RAISE EXCEPTION 'sync admission read miss corrupt' USING ERRCODE = 'D0003';
        END IF;
        IF NOT (rm ?& ARRAY['conflict', 'original_input', 'comparison_key_id'])
           OR rm - ARRAY['conflict', 'original_input', 'comparison_key_id'] <> '{}'::jsonb
           OR pg_catalog.jsonb_typeof(rm->'conflict') IS DISTINCT FROM 'string'
           OR pg_catalog.jsonb_typeof(rm->'original_input') IS DISTINCT FROM 'string'
           OR pg_catalog.jsonb_typeof(rm->'comparison_key_id') IS DISTINCT FROM 'string'
           OR (rm->>'conflict') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$'
           OR (rm->>'original_input') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$'
           OR (rm->>'comparison_key_id') = '' THEN
            RAISE EXCEPTION 'sync admission read miss corrupt' USING ERRCODE = 'D0003';
        END IF;
    END IF;
    -- A76: a binding makes its reads in the contract's order: "an inspect read
    -- of the scoped ordinary and then, after verifying that original, the one
    -- distinct reuse digest"; "reads do not authorize ... another distinct
    -- conflict". Each rule refuses with the denial SQLSTATE before the
    -- operation, receipt, refusal or verifier row is read or locked. SQL
    -- records that an ordinary read succeeded, never that the original was
    -- verified between the two reads: that stays with the store process (A2).
    IF is_reuse THEN
        -- (1) `read_last` is written only by a successful ordinary read of the
        -- bound operation or by a reuse hit, which can only follow one.
        IF rl IS NULL THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
        -- (2) One distinct reuse digest per binding: a recorded miss of
        -- another digest refuses, and so does a recorded hit of another
        -- digest. A hit's record names the coordinate of the refusal's own
        -- outbox member, whose descriptor carries the digest at bytes 51 to
        -- 82; that one member is read by its key without a lock, the outbox
        -- rows being immutable evidence (A62) that the hit already read.
        IF rm IS NOT NULL AND (rm->>'conflict') IS DISTINCT FROM pg_catalog.encode(conflict, 'hex') THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
        IF (rl->>'branch') = 'reuse' AND NOT EXISTS (
            SELECT FROM @app@.sync_publication_outbox AS m
             WHERE m.account_id = account
               AND m.issuer_stream = (rl->>'authority_stream')
               AND m.through_ordinal = (rl->>'ordinal')::bigint
               AND pg_catalog.substr(m.prefix_members, 51, 32) = conflict) THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
    ELSIF rm IS NOT NULL OR (rl->>'branch') IS NOT DISTINCT FROM 'reuse' THEN
        -- (3) No ordinary read after a reuse read (a recorded miss or a hit):
        -- a second ordinary read would reopen rule (2). `rl` is NULL before
        -- the binding's first read, so the branch is compared NULL-safely
        -- (A67): no record is not a reuse read.
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    SELECT o.* INTO op_row FROM @app@.sync_operations AS o
     WHERE o.account_id = account AND o.operation_id = op FOR SHARE;
    -- A67: receipt_ref is nullable (sync_migrations/0001_sync_schema.sql:40,47);
    -- `<>` would return NULL for a NULL receipt_ref and IF treats NULL as
    -- false. IS DISTINCT FROM makes the guard NULL-safe so a terminal row
    -- with a NULL receipt_ref is caught by this statement.
    IF NOT FOUND OR op_row.admission_state <> 'terminal'
       OR op_row.receipt_ref IS DISTINCT FROM op THEN
        RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
    END IF;
    SELECT e.* INTO rec FROM @app@.sync_receipts AS e
     WHERE e.account_id = account AND e.operation_id = op FOR SHARE;
    -- The ordinary branch's statements keep piece 3's text and indentation.
    IF NOT is_reuse THEN
    IF NOT FOUND
       OR rec.comparison_key_id IS DISTINCT FROM op_row.comparison_key_id
       OR rec.input_commitment IS DISTINCT FROM op_row.input_commitment
       OR rec.original_lifecycle_epoch IS DISTINCT FROM op_row.original_lifecycle_epoch
       OR rec.original_restore_marker IS DISTINCT FROM op_row.original_restore_marker
       OR rec.original_capture_epoch IS DISTINCT FROM op_row.original_capture_epoch
       OR rec.original_installation IS DISTINCT FROM op_row.original_installation
       OR rec.original_replica IS DISTINCT FROM op_row.original_replica
       OR rec.original_write_lineage IS DISTINCT FROM op_row.original_write_lineage
       OR rec.original_sequence IS DISTINCT FROM op_row.original_sequence
       OR pg_catalog.octet_length(rec.canonical_body) = 0
       OR pg_catalog.octet_length(rec.signed_bytes) <> 64 THEN
        RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
    END IF;
    branch := 'ordinary';
    branch_byte := '00';
    member_digest := pg_catalog.encode(rec.input_commitment, 'hex');
    storedbody := rec.canonical_body;
    storedsig := rec.signed_bytes;
    storedcompkey := rec.comparison_key_id;
    loc_issuer_id := rec.issuer_id;
    loc_authority_stream := rec.authority_stream;
    loc_signing_key_id := rec.signing_key_id;
    loc_issuer_lifecycle_epoch := rec.issuer_lifecycle_epoch;
    loc_issuer_restore_marker := rec.issuer_restore_marker;
    loc_issuer_authority_epoch := rec.issuer_authority_epoch;
    ELSE
        -- The reuse branch (A65, piece 4). The stored refusal is keyed by the
        -- operation's retained comparison key and the caller's conflict
        -- digest; the terminal receipt supplies both the key and the
        -- original input, so it must agree with the operation on them.
        IF NOT FOUND
           OR rec.comparison_key_id IS DISTINCT FROM op_row.comparison_key_id
           OR rec.input_commitment IS DISTINCT FROM op_row.input_commitment THEN
            RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
        END IF;
        -- A conflict equal to the original input is not a reuse: the caller
        -- passes SQL NULL for the ordinary read. `conflict` is non-NULL in
        -- this branch and `rec.input_commitment` is NOT NULL on a found row
        -- (sync_migrations/0001_sync_schema.sql:91), so `=` cannot meet NULL.
        IF conflict = rec.input_commitment THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
        SELECT u.* INTO ref FROM @app@.sync_reuse_refusals AS u
         WHERE u.account_id = account AND u.operation_id = op
           AND u.comparison_key_id = rec.comparison_key_id
           AND u.conflicting_commitment = conflict FOR SHARE;
        IF NOT FOUND THEN
            -- A miss: no refusal is stored for this conflict. Record it for
            -- sync_d_context's reuse dispatch (its read_miss guard accepts
            -- exactly these three keys) and answer found = false with every
            -- other column NULL. A miss takes no verifier lock.
            UPDATE @app@.sync_writer_capabilities AS b SET manifest_version =
                (b.manifest_version::jsonb || pg_catalog.jsonb_build_object(
                    'read_miss', pg_catalog.jsonb_build_object(
                        'conflict', pg_catalog.encode(conflict, 'hex'),
                        'original_input', pg_catalog.encode(rec.input_commitment, 'hex'),
                        'comparison_key_id', rec.comparison_key_id)))::text
             WHERE b.account_id = account AND b.principal = session_user
               AND b.capability = ('$d/open/' || physical_tx::text || '/' || backend_pid::text)
               AND NOT b.enabled AND b.revoked_generation = 0;
            IF NOT FOUND THEN
                RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
            END IF;
            RETURN QUERY SELECT false::boolean, NULL::text, NULL::bytea, NULL::bytea,
                NULL::bytea, NULL::jsonb, NULL::bigint, NULL::timestamptz,
                NULL::timestamptz, NULL::bytea, NULL::bytea, NULL::text, NULL::text,
                NULL::bytea, NULL::bytea;
            RETURN;
        END IF;
        IF pg_catalog.octet_length(ref.canonical_body) = 0
           OR pg_catalog.octet_length(ref.signed_bytes) <> 64 THEN
            RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
        END IF;
        branch := 'reuse';
        branch_byte := '01';
        member_digest := pg_catalog.encode(ref.conflicting_commitment, 'hex');
        storedbody := ref.canonical_body;
        storedsig := ref.signed_bytes;
        storedcompkey := ref.comparison_key_id;
        -- A79: the refusal is read at its own stream with its own issuer, from
        -- its own row: the locator and coordinate its writer stored. That
        -- they agree with what the signed body names is the store process's
        -- check, not this routine's (A2).
        loc_issuer_id := ref.issuer_id;
        loc_authority_stream := ref.authority_stream;
        loc_signing_key_id := ref.signing_key_id;
        loc_issuer_lifecycle_epoch := ref.issuer_lifecycle_epoch;
        loc_issuer_restore_marker := ref.issuer_restore_marker;
        loc_issuer_authority_epoch := ref.issuer_authority_epoch;
    END IF;
    -- A80: the locator's authority epoch is exactly the text sync_d_open
    -- admits for an issuer of the locator's own lifecycle epoch, and the
    -- completion trigger holds every row a binding writes to that text; any
    -- other text is contradictory stored evidence, at every ordinal: one
    -- that is not JSON, JSON that is not an object, the object respelled,
    -- another epoch or another scope. Compared as text; the comparison is
    -- NULL-safe (A67): a NULL on either side is not true, so it refuses.
    -- This is the first statement both branches share, where each has its
    -- locator (the receipt's, or the refusal row's own: A79), and it comes
    -- before any value of the locator is used: the verifier pin, the member,
    -- read_last and the walk. The casts to jsonb below then cannot fail and
    -- always yield an object.
    IF (loc_issuer_authority_epoch = ('{"epoch":"' || loc_issuer_lifecycle_epoch::text || '","scope":"account"}'))
       IS DISTINCT FROM true THEN
        RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
    END IF;
    -- A54: the historical-verifier pin L3h is taken here, before the outbox is
    -- read. The second-session FOR UPDATE NOWAIT test (ReadLocks/VerifierHistory)
    -- proves the row is held for share while the reader's transaction is open
    -- and released after it ends.
    PERFORM FROM @app@.sync_verifier_history AS v
     WHERE v.account_id = account AND v.issuer_id = loc_issuer_id
       AND v.authority_stream = loc_authority_stream
       AND v.signing_key_id = loc_signing_key_id FOR SHARE;
    -- An operation has one ordinary member but may have one reuse member per
    -- distinct stored refusal. A reuse read takes the member at its refusal
    -- row's own coordinate (A79: the row's stream and ordinal), which must be
    -- of the reuse kind and carry the refusal's digest at bytes 51 to 82 of the
    -- descriptor; no member there, or another one, is a contradiction. The
    -- added disjunct `NOT is_reuse` keeps the ordinary read's selection
    -- unchanged.
    SELECT pg_catalog.count(*) INTO count_outbox FROM @app@.sync_publication_outbox AS p
     WHERE p.account_id = account AND p.operation_id = op
       AND p.issuer_stream = loc_authority_stream
       AND p.proof_kind = 'receipt' AND p.state = 'pending' AND p.witness_proof_ref IS NULL
       AND pg_catalog.substr(p.prefix_members, 1, 2) = pg_catalog.decode('01' || branch_byte, 'hex')
       AND (NOT is_reuse OR (p.through_ordinal = ref.acceptance_ordinal
            AND pg_catalog.substr(p.prefix_members, 51, 32) = ref.conflicting_commitment));
    IF count_outbox <> 1 THEN
        RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
    END IF;
    SELECT p.* INTO outbox FROM @app@.sync_publication_outbox AS p
     WHERE p.account_id = account AND p.operation_id = op
       AND p.issuer_stream = loc_authority_stream
       AND p.proof_kind = 'receipt' AND p.state = 'pending' AND p.witness_proof_ref IS NULL
       AND pg_catalog.substr(p.prefix_members, 1, 2) = pg_catalog.decode('01' || branch_byte, 'hex')
       AND (NOT is_reuse OR (p.through_ordinal = ref.acceptance_ordinal
            AND pg_catalog.substr(p.prefix_members, 51, 32) = ref.conflicting_commitment));
    IF outbox.through_ordinal < 1 THEN
        RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
    END IF;
    -- A66: record `read_last` as soon as the routine has the receipt, the
    -- pinned verifier row and the one outbox member — before the chain walk
    -- and the descriptor/commitment comparison. A refusal later in this
    -- statement aborts it (RAISE EXCEPTION rolls back the server-side
    -- statement); what undoes this UPDATE is the caller's rollback — of its
    -- transaction or to a prior SAVEPOINT, which the `RefusedLeavesNoReadLast`
    -- leaf uses — so the recorded locator never outlives a read that failed
    -- from the caller's perspective. Writing read_last before the chain walk
    -- lets a first read of a receipt, or of a refusal, on a stream that is
    -- not the open issuer's succeed: sync_d_check_prefix's own stream guard
    -- then accepts the recorded read_last.authority_stream.
    -- A56(3)/A61: the shape is the exact one sync_d_check_prefix's piece-2
    -- shape guard accepts. A cast to jsonb is applied to the locator's
    -- authority epoch because sync_receipts and sync_reuse_refusals hold it as
    -- text (sync_migrations/0001_sync_schema.sql:88, and A79's column); the
    -- guard requires jsonb_typeof(... issuer_authority_epoch) = 'object', and
    -- the A80 condition above has admitted only the one object text.
    UPDATE @app@.sync_writer_capabilities AS b SET manifest_version =
        (b.manifest_version::jsonb || pg_catalog.jsonb_build_object(
            'read_last', pg_catalog.jsonb_build_object(
                'branch', branch,
                'issuer_id', loc_issuer_id,
                'authority_stream', loc_authority_stream,
                'signing_key_id', loc_signing_key_id,
                'issuer_lifecycle_epoch', loc_issuer_lifecycle_epoch::text,
                'issuer_restore_marker', pg_catalog.encode(loc_issuer_restore_marker, 'hex'),
                'issuer_authority_epoch', loc_issuer_authority_epoch::jsonb,
                'comparison_key_id', storedcompkey,
                'ordinal', outbox.through_ordinal::text)))::text
     WHERE b.account_id = account AND b.principal = session_user
       AND b.capability = ('$d/open/' || physical_tx::text || '/' || backend_pid::text)
       AND NOT b.enabled AND b.revoked_generation = 0;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    IF outbox.through_ordinal = 1 THEN
        expect_prefix := pg_catalog.decode(pg_catalog.repeat('00', 32), 'hex');
    ELSE
        expect_prefix := @app@.sync_d_check_prefix(account, op, physical_tx, backend_pid,
                                                   loc_authority_stream, outbox.through_ordinal - 1);
    END IF;
    descriptor := pg_catalog.decode('01' || branch_byte, 'hex') || expect_prefix
        || op || pg_catalog.decode(member_digest, 'hex')
        || pg_catalog.sha256(pg_catalog.convert_to('{"body":', 'UTF8') || storedbody
            || pg_catalog.convert_to(',"signature":"' ||
               pg_catalog.rtrim(pg_catalog.translate(pg_catalog.encode(storedsig, 'base64'),
                   E'+/\n', '-_'), '=') || '"}', 'UTF8'));
    computed_prefix := pg_catalog.sha256(
        pg_catalog.convert_to('witself.sync.receipt-prefix.v1', 'UTF8') || pg_catalog.decode('00', 'hex')
        || pg_catalog.int8send(pg_catalog.octet_length(pg_catalog.convert_to(account, 'UTF8'))::bigint)
        || pg_catalog.convert_to(account, 'UTF8')
        || pg_catalog.int8send(pg_catalog.octet_length(pg_catalog.convert_to(loc_authority_stream, 'UTF8'))::bigint)
        || pg_catalog.convert_to(loc_authority_stream, 'UTF8')
        || pg_catalog.int8send(outbox.through_ordinal) || descriptor);
    IF outbox.prefix_members IS DISTINCT FROM descriptor
       OR outbox.prefix_commitment IS DISTINCT FROM computed_prefix THEN
        RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
    END IF;
    IF branch = 'ordinary' THEN
    RETURN QUERY SELECT true::boolean, storedcompkey, rec.input_commitment,
        storedbody, storedsig,
        pg_catalog.jsonb_build_object(
            'issuer_id', rec.issuer_id, 'authority_stream', rec.authority_stream,
            'signing_key_id', rec.signing_key_id,
            'issuer_lifecycle_epoch', rec.issuer_lifecycle_epoch::text,
            'issuer_restore_marker', pg_catalog.encode(rec.issuer_restore_marker, 'hex'),
            'issuer_authority_epoch', rec.issuer_authority_epoch::jsonb),
        outbox.through_ordinal, rec.settled_at, rec.retain_until,
        outbox.prefix_members, outbox.prefix_commitment,
        rec.status, rec.reason, rec.result_commitment, rec.causal_result;
    ELSE
        -- The stored refusal: its own key, body, signature and retention;
        -- the original input of the operation; its own issuer locator, from
        -- its row (A79), the one recorded above and whose verifier row is
        -- pinned; the fixed outcome of a reuse refusal,
        -- conflict/operation_id_reuse, with no settlement, result or causal
        -- bytes of its own.
        RETURN QUERY SELECT true::boolean, storedcompkey, rec.input_commitment,
            storedbody, storedsig,
            pg_catalog.jsonb_build_object(
                'issuer_id', ref.issuer_id, 'authority_stream', ref.authority_stream,
                'signing_key_id', ref.signing_key_id,
                'issuer_lifecycle_epoch', ref.issuer_lifecycle_epoch::text,
                'issuer_restore_marker', pg_catalog.encode(ref.issuer_restore_marker, 'hex'),
                'issuer_authority_epoch', ref.issuer_authority_epoch::jsonb),
            outbox.through_ordinal, NULL::timestamptz, ref.retain_until,
            outbox.prefix_members, outbox.prefix_commitment,
            'conflict'::text, 'operation_id_reuse'::text, NULL::bytea, NULL::bytea;
    END IF;
    RETURN;
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_verifier(account text, op bytea, physical_tx bigint,
                                      backend_pid integer, usage text, expected jsonb)
RETURNS TABLE(found boolean, public_key bytea, valid_from timestamptz, retired_at timestamptz)
LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    c jsonb; row_v @app@.sync_verifier_history%ROWTYPE; count_v bigint;
    expect_iss text; expect_stream text; expect_signk text;
    expect_lifecycle bigint; expect_marker bytea;
    bound jsonb; miss_v jsonb; last_v jsonb;
BEGIN
    -- A lookup of stored verifier material for the bound locator. A row found
    -- here is stored material, never proof that a key is authentic (A2).
    IF usage IS NULL OR usage NOT IN ('history', 'issue') THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.inspect');
    -- A70: each entry has closed phases, checked after the mode check and before
    -- any row is read or locked, with the denial SQLSTATE. The historical lookup
    -- is an entry of `initial` only (sync_d_require refused a source binding).
    IF usage = 'history' AND c->>'phase' IS DISTINCT FROM 'initial' THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    IF usage = 'issue' THEN
        IF c->>'mode' = 'source' THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
        -- A70 (correcting A56(1)), widened by the settlement cut (A114, FIN2):
        -- the issuance lookup is an entry of `observed` (pre-stage) and of
        -- `reserved` (the settlement after the reserve, SPEC3:688, matrix rows
        -- 70 to 72); `initial`, `staged` and `done` are refused.
        IF c->>'phase' IS NULL OR c->>'phase' NOT IN ('observed', 'reserved') THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
        -- A56(3): the reuse arm reads `read_miss`, so a value that is not of the
        -- exact shape sync_d_read writes is refused with D0003, as in sync_d_context.
        miss_v := c->'read_miss';
        IF miss_v IS NOT NULL THEN
            IF pg_catalog.jsonb_typeof(miss_v) IS DISTINCT FROM 'object' THEN
                RAISE EXCEPTION 'sync admission read miss corrupt' USING ERRCODE = 'D0003';
            END IF;
            IF NOT (miss_v ?& ARRAY['conflict', 'original_input', 'comparison_key_id'])
               OR miss_v - ARRAY['conflict', 'original_input', 'comparison_key_id'] <> '{}'::jsonb
               OR pg_catalog.jsonb_typeof(miss_v->'conflict') IS DISTINCT FROM 'string'
               OR pg_catalog.jsonb_typeof(miss_v->'original_input') IS DISTINCT FROM 'string'
               OR pg_catalog.jsonb_typeof(miss_v->'comparison_key_id') IS DISTINCT FROM 'string'
               OR (miss_v->>'conflict') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$'
               OR (miss_v->>'original_input') COLLATE pg_catalog."C" !~ '^[0-9a-f]{64}$'
               OR (miss_v->>'comparison_key_id') = '' THEN
                RAISE EXCEPTION 'sync admission read miss corrupt' USING ERRCODE = 'D0003';
            END IF;
        END IF;
        IF c->>'disposition' IS NOT DISTINCT FROM 'absent' THEN
            c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.new');
        ELSIF c->>'disposition' IS NOT DISTINCT FROM 'terminal' AND miss_v IS NOT NULL THEN
            c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.reuse');
        ELSE
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
    END IF;
    IF pg_catalog.jsonb_typeof(expected) IS DISTINCT FROM 'object'
       OR expected - ARRAY['issuer_id', 'authority_stream', 'signing_key_id',
           'issuer_lifecycle_epoch', 'issuer_restore_marker', 'issuer_authority_epoch'] <> '{}'::jsonb
       OR NOT expected ?& ARRAY['issuer_id', 'authority_stream', 'signing_key_id',
           'issuer_lifecycle_epoch', 'issuer_restore_marker', 'issuer_authority_epoch'] THEN
        RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
    END IF;
    IF usage = 'issue' THEN
        IF (c->'issuer') IS DISTINCT FROM expected THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
        bound := c->'issuer';
    ELSE
        last_v := c->'read_last';
        IF last_v IS NULL THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
        -- A56(3): `read_last` must have the exact shape sync_d_read writes; the
        -- guard is sync_d_check_prefix's, condition for condition.
        IF pg_catalog.jsonb_typeof(last_v) IS DISTINCT FROM 'object' THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
        IF NOT (last_v ?& ARRAY['branch', 'issuer_id', 'authority_stream', 'signing_key_id',
                                'issuer_lifecycle_epoch', 'issuer_restore_marker',
                                'issuer_authority_epoch', 'comparison_key_id', 'ordinal'])
           OR last_v - ARRAY['branch', 'issuer_id', 'authority_stream', 'signing_key_id',
                             'issuer_lifecycle_epoch', 'issuer_restore_marker',
                             'issuer_authority_epoch', 'comparison_key_id', 'ordinal'] <> '{}'::jsonb
           OR pg_catalog.jsonb_typeof(last_v->'branch') IS DISTINCT FROM 'string'
           OR (last_v->>'branch') NOT IN ('ordinary', 'reuse')
           OR pg_catalog.jsonb_typeof(last_v->'issuer_id') IS DISTINCT FROM 'string'
           OR (last_v->>'issuer_id') = ''
           OR pg_catalog.jsonb_typeof(last_v->'authority_stream') IS DISTINCT FROM 'string'
           OR (last_v->>'authority_stream') = ''
           OR pg_catalog.jsonb_typeof(last_v->'signing_key_id') IS DISTINCT FROM 'string'
           OR (last_v->>'signing_key_id') = ''
           OR pg_catalog.jsonb_typeof(last_v->'issuer_lifecycle_epoch') IS DISTINCT FROM 'string'
           OR (last_v->>'issuer_lifecycle_epoch') COLLATE pg_catalog."C" !~ '^(0|[1-9][0-9]{0,18})$'
           OR pg_catalog.jsonb_typeof(last_v->'issuer_restore_marker') IS DISTINCT FROM 'string'
           OR (last_v->>'issuer_restore_marker') COLLATE pg_catalog."C" !~ '^[0-9a-f]{32}$'
           OR pg_catalog.jsonb_typeof(last_v->'issuer_authority_epoch') IS DISTINCT FROM 'object'
           OR pg_catalog.jsonb_typeof(last_v->'comparison_key_id') IS DISTINCT FROM 'string'
           OR (last_v->>'comparison_key_id') = ''
           OR pg_catalog.jsonb_typeof(last_v->'ordinal') IS DISTINCT FROM 'string'
           OR (last_v->>'ordinal') COLLATE pg_catalog."C" !~ '^[1-9][0-9]{0,18}$' THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
        -- A71: a number is bounded at what its writer, sync_d_read, can write:
        -- the lifecycle epoch from sync_receipts.issuer_lifecycle_epoch (CHECK
        -- 0..9007199254740991, sync_migrations/0001_sync_schema.sql:85), the
        -- ordinal from sync_publication_outbox.through_ordinal (bigint with
        -- CHECK > 0, :199). The grammar above admits only digits, so on this
        -- arm neither cast here nor the bigint cast below can fail.
        IF (last_v->>'issuer_lifecycle_epoch')::numeric > 9007199254740991
           OR (last_v->>'ordinal')::numeric > 9223372036854775807 THEN
            RAISE EXCEPTION 'sync admission read last corrupt' USING ERRCODE = 'D0003';
        END IF;
        -- The locator keys as JSON values, so the authority epoch stays the
        -- object sync_d_read records and returns.
        bound := pg_catalog.jsonb_build_object(
            'issuer_id', last_v->'issuer_id',
            'authority_stream', last_v->'authority_stream',
            'signing_key_id', last_v->'signing_key_id',
            'issuer_lifecycle_epoch', last_v->'issuer_lifecycle_epoch',
            'issuer_restore_marker', last_v->'issuer_restore_marker',
            'issuer_authority_epoch', last_v->'issuer_authority_epoch');
        IF bound IS DISTINCT FROM expected THEN
            RAISE EXCEPTION 'sync admission denied' USING ERRCODE = 'D0001';
        END IF;
    END IF;
    expect_iss := bound->>'issuer_id';
    expect_stream := bound->>'authority_stream';
    expect_signk := bound->>'signing_key_id';
    expect_lifecycle := (bound->>'issuer_lifecycle_epoch')::bigint;
    expect_marker := pg_catalog.decode(bound->>'issuer_restore_marker', 'hex');
    SELECT pg_catalog.count(*) INTO count_v FROM @app@.sync_verifier_history AS v
     WHERE v.account_id = account AND v.issuer_id = expect_iss
       AND v.authority_stream = expect_stream AND v.signing_key_id = expect_signk;
    IF count_v > 1 THEN
        RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
    END IF;
    IF count_v = 0 THEN
        RETURN QUERY SELECT false::boolean, NULL::bytea, NULL::timestamptz, NULL::timestamptz;
        RETURN;
    END IF;
    SELECT v.* INTO row_v FROM @app@.sync_verifier_history AS v
     WHERE v.account_id = account AND v.issuer_id = expect_iss
       AND v.authority_stream = expect_stream
       AND v.signing_key_id = expect_signk FOR SHARE;
    -- A57: no row lock on sync_incarnations; its rows are immutable evidence (UPDATE, DELETE and
    -- TRUNCATE refused at sync_migrations/0001_sync_schema.sql:294-297), so "present" stays true
    -- for the binding and "absent" can only become "present" after this answered not found.
    PERFORM FROM @app@.sync_incarnations AS i
     WHERE i.account_id = account AND i.lifecycle_epoch = expect_lifecycle
       AND i.restore_marker = expect_marker;
    IF NOT FOUND THEN
        RETURN QUERY SELECT false::boolean, NULL::bytea, NULL::timestamptz, NULL::timestamptz;
        RETURN;
    END IF;
    IF pg_catalog.octet_length(row_v.public_key) IS DISTINCT FROM 32 THEN
        RETURN QUERY SELECT false::boolean, NULL::bytea, NULL::timestamptz, NULL::timestamptz;
        RETURN;
    END IF;
    RETURN QUERY SELECT true::boolean, row_v.public_key, row_v.valid_from, row_v.retired_at;
    RETURN;
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission read contradiction' USING ERRCODE = 'D0002';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_stage(account text, op bytea, physical_tx bigint,
                                   backend_pid integer, realm text, agent text,
                                   original jsonb, input bytea, expected_prior bytea,
                                   generation bytea, envelope bytea,
                                   source_document jsonb, source_time timestamptz, touch jsonb)
RETURNS TABLE(document jsonb, updated_at timestamptz)
LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    c jsonb;
    rec jsonb;
    basis jsonb;
    cap_epoch bigint;
    cap_lifecycle bigint;
    cap_marker bytea;
    prior_count bigint;
    actual_tx bigint;
    previous_setting text;
    written_document jsonb;
    written_time timestamptz;
    k text;
    v text;
    origin_keys constant text[] := ARRAY['original_lifecycle_epoch', 'original_restore_marker',
        'original_capture_epoch', 'original_installation', 'original_replica', 'original_write_lineage',
        'original_sequence', 'comparison_key_id'];
    touch_keys constant text[] := ARRAY['agent_id', 'realm_id', 'updated_at', 'object_generation',
        'prior_operation_id'];
    decimal_rx constant text := '^(0|[1-9][0-9]{0,18})$';
    hex32_rx constant text := '^[0-9a-f]{32}$';
    label_rx constant text := '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$';
    time_rx constant text := '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9][.][0-9]{9}Z$';
BEGIN
    -- Piece STG1 of the Stage cut (A101, A102, A104, A105): an inbound
    -- ordinary observation `absent` over the frozen absent basis is staged in
    -- one call that writes and seals (SPEC3:706, the A row of SPEC3:791 as far
    -- as this cut reaches): one terminal operation whose receipt reference is
    -- itself, its payload, one admission of capability preferences.put in the
    -- group preferences-replay, the preference row with the supplied time, the
    -- journal row, one replay bundle whose identifier is the operation's, its
    -- member, and the finalized counter moved by one. The capsule moves from
    -- observed to staged and keeps references only (SPEC3:686). A staged
    -- binding does not commit until the reserve and finish cuts exist: the
    -- deferred receipt reference and the completion trigger refuse it (A102
    -- G3). SQL authenticates nothing here (A2).
    -- S1: the right inspect (A102 G2, G9; A105). Clause numbers are the
    -- sheet's (LC-S6D-S0B-STG1-SHEET-B, S1 to S28) in A105's order; a letter
    -- marks a clause the sheet did not have.
    c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.inspect');
    -- S2: the mode. sync_d_require with inspect has required the mode
    -- inbound (0004:185), so no input reaches this refusal (A84).
    IF c->>'mode' IS DISTINCT FROM 'inbound' THEN
        RAISE EXCEPTION 'sync admission denied: stage mode not inbound' USING ERRCODE = 'D0001';
    END IF;
    -- S2a (A105): the disposition as sync_d_observe reads it (0004:1068-1077):
    -- one of the four values sync_d_open writes for an inbound binding, else
    -- D0003; a stage is made for a new operation, so any other is D0001.
    IF (c->>'disposition') IS NULL
       OR (c->>'disposition') NOT IN ('absent', 'terminal', 'legacy', 'source_only') THEN
        RAISE EXCEPTION 'sync admission capsule disposition corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF (c->>'disposition') <> 'absent' THEN
        RAISE EXCEPTION 'sync admission denied: stage operation not new' USING ERRCODE = 'D0001';
    END IF;
    -- S4: the right new (A102 G9), before the target and the phase (A105).
    c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.new');
    -- S4a (A105): T is the opened target (the contract's M64).
    IF c->>'realm' IS DISTINCT FROM realm OR c->>'agent' IS DISTINCT FROM agent THEN
        RAISE EXCEPTION 'sync admission denied: stage target not opened' USING ERRCODE = 'D0001';
    END IF;
    -- S3, after S4 and S4a (A105): the phase (A102 G5, A104). A phase that is not one of the
    -- five names is refused by sync_d_require (0004:201) before this point,
    -- so the first test cannot be reached (A84). The phase staged is a
    -- second mutation; there is no repeat path, the capsule keeps no
    -- document to answer one from.
    IF pg_catalog.jsonb_typeof(c->'phase') IS DISTINCT FROM 'string' THEN
        RAISE EXCEPTION 'sync admission capsule phase corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF (c->>'phase') = 'staged' THEN
        RAISE EXCEPTION 'sync admission stage repeated' USING ERRCODE = 'D0003';
    END IF;
    IF (c->>'phase') <> 'observed' THEN
        RAISE EXCEPTION 'sync admission denied: stage phase not observed' USING ERRCODE = 'D0001';
    END IF;
    -- S5 (A105; A82, A85 (3), A90, A96): the record is read back as its one
    -- writer, sync_d_observe, writes it for an inbound binding, with the
    -- clauses that routine applies to its own record (0004:1139-1181): an
    -- object of exactly four strings, a status of the vocabulary of this lane
    -- (no `operation`, A93), target_only exactly under the purpose
    -- target_only, the opened target, a purpose of the inbound mode, and the
    -- status collision exactly over a capsule that froze a collision. A
    -- record its writer cannot have written is D0003 whatever the call asks.
    rec := c->'observed';
    IF pg_catalog.jsonb_typeof(rec) IS DISTINCT FROM 'object' THEN
        RAISE EXCEPTION 'sync admission capsule observed corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF NOT (rec ?& ARRAY['realm', 'agent', 'purpose', 'status'])
       OR rec - ARRAY['realm', 'agent', 'purpose', 'status'] <> '{}'::jsonb
       OR pg_catalog.jsonb_typeof(rec->'realm') IS DISTINCT FROM 'string'
       OR pg_catalog.jsonb_typeof(rec->'agent') IS DISTINCT FROM 'string'
       OR pg_catalog.jsonb_typeof(rec->'purpose') IS DISTINCT FROM 'string'
       OR pg_catalog.jsonb_typeof(rec->'status') IS DISTINCT FROM 'string'
       OR (rec->>'purpose') NOT IN ('ordinary', 'source', 'target_only')
       OR (rec->>'status') NOT IN ('collision', 'absent', 'unavailable', 'target_only')
       OR ((rec->>'purpose') = 'target_only' AND (rec->>'status') NOT IN ('target_only', 'collision'))
       OR ((rec->>'status') = 'target_only' AND (rec->>'purpose') <> 'target_only') THEN
        RAISE EXCEPTION 'sync admission capsule observed corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF (rec->>'realm') IS DISTINCT FROM (c->>'realm') OR (rec->>'agent') IS DISTINCT FROM (c->>'agent')
       OR (rec->>'purpose') NOT IN ('ordinary', 'target_only') THEN
        RAISE EXCEPTION 'sync admission capsule observed outside opening' USING ERRCODE = 'D0003';
    END IF;
    IF (rec->>'status') = 'collision' THEN
        IF c->'collision' IS DISTINCT FROM 'true'::jsonb THEN
            RAISE EXCEPTION 'sync admission capsule observed without collision' USING ERRCODE = 'D0003';
        END IF;
    ELSIF c->'collision' IS DISTINCT FROM 'false'::jsonb THEN
        RAISE EXCEPTION 'sync admission capsule observed without collision' USING ERRCODE = 'D0003';
    END IF;
    -- S5 and S6: only the ordinary `absent` record is staged by this piece; a
    -- well-formed other one (unavailable, collision, target_only) is D0001 in
    -- one statement. The status absent stands over the frozen bit false (S5),
    -- so there is no collision.
    IF (rec->>'status') <> 'absent' OR (rec->>'purpose') <> 'ordinary' THEN
        RAISE EXCEPTION 'sync admission denied: stage observation not absent' USING ERRCODE = 'D0001';
    END IF;
    -- S7 (A83, A94, A102, A104): the frozen basis read back in its writer's
    -- shapes (sync_d_open, 0004:421-482; observe's guard, 0004:1266-1276,
    -- with the dependencies this routine reads), else D0003; then the absent
    -- arm: the absent prior with the empty dependency set, the one supported
    -- absent basis (SPEC3:625). A record `absent` over an operation, a
    -- baseline or a null basis (A103) is D0001.
    basis := c#>'{expected,basis}';
    IF basis IS NULL
       OR (basis <> 'null'::jsonb
           AND (pg_catalog.jsonb_typeof(basis#>'{prior,kind}') IS DISTINCT FROM 'string'
                OR (basis#>>'{prior,kind}') NOT IN ('absent', 'baseline', 'operation')
                OR ((basis#>>'{prior,kind}') = 'absent' AND basis->'prior' <> '{"kind":"absent"}'::jsonb)
                OR pg_catalog.jsonb_typeof(basis->'dependencies') IS DISTINCT FROM 'array')) THEN
        RAISE EXCEPTION 'sync admission capsule basis corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF basis->'prior' IS DISTINCT FROM '{"kind":"absent"}'::jsonb
       OR basis->'dependencies' IS DISTINCT FROM '[]'::jsonb THEN
        RAISE EXCEPTION 'sync admission denied: stage basis not absent' USING ERRCODE = 'D0001';
    END IF;
    -- S7a (A83): the effective I is the supplied one for an inbound binding
    -- (sync_d_open, 0004:228; only a source binding changes it, :542).
    IF pg_catalog.jsonb_typeof(c->'effective') IS DISTINCT FROM 'object'
       OR c->'effective' IS DISTINCT FROM c->'incoming' THEN
        RAISE EXCEPTION 'sync admission capsule effective corrupt' USING ERRCODE = 'D0003';
    END IF;
    -- S8: "expected_prior NULL only for explicit absence" (SPEC3:706).
    IF expected_prior IS NOT NULL THEN
        RAISE EXCEPTION 'sync admission denied: stage expected prior' USING ERRCODE = 'D0001';
    END IF;
    -- S9: the shapes of the ABI dictionary (SPEC3:694, :706), D0003.
    BEGIN
        IF pg_catalog.jsonb_typeof(original) IS DISTINCT FROM 'object'
           OR NOT original ?& origin_keys OR original - origin_keys <> '{}'::jsonb THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        FOR k, v IN SELECT e.key, e.value #>> '{}' FROM pg_catalog.jsonb_each(original) AS e LOOP
            IF pg_catalog.jsonb_typeof(original->k) IS DISTINCT FROM 'string' OR (CASE k
                WHEN 'original_restore_marker' THEN v COLLATE pg_catalog."C" !~ hex32_rx
                WHEN 'original_lifecycle_epoch' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric > 9007199254740991
                WHEN 'original_capture_epoch' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric NOT BETWEEN 1 AND 9223372036854775807
                WHEN 'original_sequence' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric > 9223372036854775807
                ELSE v COLLATE pg_catalog."C" !~ label_rx
            END) THEN
                RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
            END IF;
        END LOOP;
        IF pg_catalog.octet_length(input) IS DISTINCT FROM 32
           OR pg_catalog.octet_length(generation) IS DISTINCT FROM 16
           OR pg_catalog.octet_length(envelope) IS NULL
           OR pg_catalog.octet_length(envelope) NOT BETWEEN 1 AND 65536
           OR pg_catalog.jsonb_typeof(source_document) IS DISTINCT FROM 'object'
           OR source_time IS NULL OR NOT pg_catalog.isfinite(source_time) THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        -- A111 (RA B1, note 6): the supplied time roundtrips with the staged
        -- UTC text (SPEC3:686) only from year 0001 to 9999 AD; a time before
        -- 0001 AD, the zero time (refused as the touch's zero time is) and a
        -- time from year 10000 are invalid timestamps (D0003).
        IF source_time < '0001-01-01 00:00:00+00'::timestamptz
           OR source_time = '0001-01-01 00:00:00+00'::timestamptz
           OR source_time >= '10000-01-01 00:00:00+00'::timestamptz THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        IF pg_catalog.jsonb_typeof(touch) IS DISTINCT FROM 'object'
           OR NOT touch ?& touch_keys OR touch - touch_keys <> '{}'::jsonb
           OR pg_catalog.jsonb_typeof(touch->'agent_id') IS DISTINCT FROM 'string'
           OR (touch->>'agent_id') COLLATE pg_catalog."C" !~ label_rx
           OR pg_catalog.jsonb_typeof(touch->'realm_id') IS DISTINCT FROM 'string'
           OR (touch->>'realm_id') COLLATE pg_catalog."C" !~ label_rx
           OR pg_catalog.jsonb_typeof(touch->'updated_at') IS DISTINCT FROM 'string'
           OR (touch->>'updated_at') COLLATE pg_catalog."C" !~ time_rx
           OR (touch->>'updated_at') = '0001-01-01T00:00:00.000000000Z'
           OR pg_catalog.jsonb_typeof(touch->'object_generation') IS DISTINCT FROM 'string'
           OR (touch->>'object_generation') COLLATE pg_catalog."C" !~ hex32_rx
           OR (touch->'prior_operation_id' <> 'null'::jsonb
               AND (pg_catalog.jsonb_typeof(touch->'prior_operation_id') IS DISTINCT FROM 'string'
                    OR (touch->>'prior_operation_id') COLLATE pg_catalog."C" !~ hex32_rx)) THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        -- The calendar, without rounding the nanoseconds of the text away.
        PERFORM pg_catalog.left(touch->>'updated_at', 10)::date;
    EXCEPTION WHEN data_exception THEN
        RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
    END;
    -- S10 and S11: the projections against the binding (SPEC3:706 "original=O
    -- matches frozen I", "exact O/input/body/touch structural consistency"),
    -- D0001: O without its comparison key is the effective I; the touch names
    -- the target, the supplied generation, and no prior operation (the
    -- absent arm's expected prior is NULL, S8).
    IF c->'effective' IS DISTINCT FROM original - 'comparison_key_id' THEN
        RAISE EXCEPTION 'sync admission denied: stage original not frozen' USING ERRCODE = 'D0001';
    END IF;
    IF touch->'agent_id' IS DISTINCT FROM pg_catalog.to_jsonb(agent)
       OR touch->'realm_id' IS DISTINCT FROM pg_catalog.to_jsonb(realm)
       OR (touch->>'object_generation') IS DISTINCT FROM pg_catalog.encode(generation, 'hex')
       OR touch->'prior_operation_id' IS DISTINCT FROM 'null'::jsonb THEN
        RAISE EXCEPTION 'sync admission denied: stage touch not target' USING ERRCODE = 'D0001';
    END IF;
    -- S11, the generation (A111 (1)): on the absent arm the generation the
    -- stage writes is the validated empty-target generation (SPEC3:706), the
    -- destination generation the opening froze as expected.target_generation
    -- (SPEC3:700), compared as the JSON string the opening stored; else D0001.
    IF c#>'{expected,target_generation}'
       IS DISTINCT FROM pg_catalog.to_jsonb(pg_catalog.encode(generation, 'hex')) THEN
        RAISE EXCEPTION 'sync admission denied: stage generation not target' USING ERRCODE = 'D0001';
    END IF;
    -- S11a (A111 (2)): the absent arm only. Both prior references are absent,
    -- so the incoming generation the opening froze (submitted_generation, the
    -- absent basis's object_generation) must be the assigned target generation:
    -- otherwise the two absent references have no distinct generation-bearing
    -- representation (SPEC3:625, row 62) and the prior evidence is unavailable
    -- (D0004, SPEC3:490). Nothing is written. Go refuses this case locally on
    -- the ordinary path (row 62's 00000); this is the floor under a caller that
    -- skips that comparison.
    IF c#>'{expected,submitted_generation}' IS DISTINCT FROM c#>'{expected,target_generation}' THEN
        RAISE EXCEPTION 'sync admission basis unavailable: stage generations differ' USING ERRCODE = 'D0004';
    END IF;
    -- S12 (L4, A85 (1), A90): the live agent FOR UPDATE, then the target read
    -- again in a statement of its own. After sync_d_observe the binding's
    -- transaction already holds the agent's row, and sync_d_require has
    -- checked the target live (0004:113): no input reaches the two refusals
    -- inside one physical transaction (A84).
    PERFORM 1 FROM @app@.agents AS g
      JOIN @app@.realms AS r ON r.id = g.realm_id
     WHERE g.id = agent AND g.realm_id = realm AND r.account_id = account
       AND g.deleted_at IS NULL AND r.deleted_at IS NULL
     FOR UPDATE OF g;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission denied: stage target not live' USING ERRCODE = 'D0001';
    END IF;
    IF NOT EXISTS (
        SELECT FROM @app@.agents AS tg
          JOIN @app@.realms AS tr ON tr.id = tg.realm_id
         WHERE tg.id = agent AND tg.realm_id = realm AND tr.account_id = account
           AND tg.deleted_at IS NULL AND tr.deleted_at IS NULL
    ) THEN
        RAISE EXCEPTION 'sync admission denied: stage target not live' USING ERRCODE = 'D0001';
    END IF;
    -- S13: the preference row FOR UPDATE, expecting none (the absent arm). A
    -- row found where absence was observed is the observed prior no longer
    -- established: D0004 basis_unavailable (SPEC3:558, row 63; A111).
    PERFORM 1 FROM @app@.agent_dashboard_preferences AS p
     WHERE p.account_id = account AND p.realm_id = realm AND p.agent_id = agent
     FOR UPDATE;
    IF FOUND THEN
        RAISE EXCEPTION 'sync admission basis unavailable: stage target present' USING ERRCODE = 'D0004';
    END IF;
    -- S14: the live capture at the binding's fence FOR SHARE, as sync_admit
    -- reads it (0003:125-130); sync_d_require checked the same predicates
    -- (0004:114-118, :139-143) and sync_d_open holds the row FOR SHARE, so
    -- no input reaches the refusal (A84).
    SELECT f.capture_epoch, f.lifecycle_epoch, f.restore_marker
      INTO cap_epoch, cap_lifecycle, cap_marker
      FROM @app@.sync_capture AS f
     WHERE f.account_id = account AND f.protocol_version = 1 AND f.min_writer_schema <= 3
       AND f.min_writer_capability = 'preferences.put'
       AND f.coverage_state IN ('bootstrapping', 'suspended')
       AND f.coverage_manifest_version = 'lc-s6c1-v1'
       AND f.capture_epoch::text = c#>>'{fence,capture_epoch}'
       AND f.lifecycle_epoch::text = c#>>'{fence,lifecycle_epoch}'
       AND pg_catalog.encode(f.restore_marker, 'hex') = c#>>'{fence,restore_marker}'
     FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission denied: stage capture not live' USING ERRCODE = 'D0001';
    END IF;
    -- S15: the operation's incarnation FOR KEY SHARE (L4b).
    PERFORM 1 FROM @app@.sync_incarnations AS i
     WHERE i.account_id = account
       AND i.lifecycle_epoch = (original->>'original_lifecycle_epoch')::bigint
       AND i.restore_marker = pg_catalog.decode(original->>'original_restore_marker', 'hex')
     FOR KEY SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission denied: stage incarnation missing' USING ERRCODE = 'D0001';
    END IF;
    -- S16 (A102 G8, V3 seal semantics 0003:302-306): the finalized counter
    -- FOR UPDATE; a missing row is refused and never created.
    SELECT n.last_finalized INTO prior_count
      FROM @app@.sync_finalized_counter AS n
     WHERE n.account_id = account AND n.capture_epoch = cap_epoch
     FOR UPDATE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission denied: stage counter missing' USING ERRCODE = 'D0001';
    END IF;
    actual_tx := pg_catalog.txid_current();
    previous_setting := pg_catalog.current_setting('witself.sync_tx', true);
    -- S17 (A101, A102 G4): the operation, terminal with its receipt reference
    -- itself (0001:46-47); its key the member of the supplied O, its
    -- commitment the supplied input. The deferred reference to the receipt
    -- (0001:281-283) is met only by the finish cut.
    INSERT INTO @app@.sync_operations (account_id, operation_id, original_lifecycle_epoch,
        original_restore_marker, original_capture_epoch, original_installation, original_replica,
        original_write_lineage, original_sequence, operation_kind, envelope_version, schema_version,
        protocol_version, comparison_key_id, input_commitment, admission_state, receipt_ref)
    VALUES (account, op, (original->>'original_lifecycle_epoch')::bigint,
        pg_catalog.decode(original->>'original_restore_marker', 'hex'),
        (original->>'original_capture_epoch')::bigint, original->>'original_installation',
        original->>'original_replica', original->>'original_write_lineage',
        (original->>'original_sequence')::bigint, 'preferences.put', 1, 1, 1,
        original->>'comparison_key_id', input, 'terminal', op);
    -- S18: the payload.
    INSERT INTO @app@.sync_operation_payloads (account_id, operation_id, canonical_semantic_envelope)
    VALUES (account, op, envelope);
    -- S19 (A102 G1, G7): the same physical admission, as sync_admit makes it
    -- (0003:230-235), with the operation and the group; the setting admits
    -- the next write through the guard (0003:86-101).
    INSERT INTO @app@.sync_tx_admissions (account_id, tx_id, capability, lifecycle_epoch, restore_marker,
        capture_epoch, database_principal, backend_pid, operation_id, atomic_group)
    VALUES (account, actual_tx, 'preferences.put', cap_lifecycle, cap_marker, cap_epoch,
        session_user, pg_catalog.pg_backend_pid(), op, 'preferences-replay');
    PERFORM pg_catalog.set_config('witself.sync_tx', actual_tx::text, true);
    -- S20 (A102 G7): the preference row with the supplied document and time;
    -- the guard's AFTER event appends one actual touch (0003:99-100).
    INSERT INTO @app@.agent_dashboard_preferences AS p (agent_id, account_id, realm_id, prefs, updated_at)
    VALUES (agent, account, realm, source_document, source_time)
    RETURNING p.prefs, p.updated_at INTO written_document, written_time;
    -- S21: the exact ordered actual coverage. Nothing but the write above
    -- touches a guarded relation inside this admission, so no input reaches
    -- the refusal (A84).
    IF (SELECT a.actual_touches FROM @app@.sync_tx_admissions AS a
         WHERE a.account_id = account AND a.tx_id = actual_tx)
       IS DISTINCT FROM '[{"dml":"INSERT","event_id":1,"table_name":"agent_dashboard_preferences"}]'::jsonb THEN
        RAISE EXCEPTION 'sync admission stage coverage mismatch' USING ERRCODE = 'D0003';
    END IF;
    -- S22 (A102 G10, A104): the journal row of that event: the document as
    -- written and the supplied touch; no dependency on the absent arm (A99).
    INSERT INTO @app@.sync_tx_touches (account_id, tx_id, touch_id, semantic_effect, dependencies,
        operation_id, atomic_group, table_name)
    VALUES (account, actual_tx, 1,
        pg_catalog.jsonb_build_object('document', written_document, 'touch', touch), '[]'::jsonb,
        op, 'preferences-replay', 'agent_dashboard_preferences');
    -- S23 (A102 G6): the replay bundle, its identifier the operation's, at
    -- the next finalized position, its effects and dependencies those of the
    -- journal as sync_seal aggregates them (0003:307-313).
    INSERT INTO @app@.sync_bundles (account_id, bundle_id, tx_id, capture_epoch, lifecycle_epoch,
        restore_marker, finalized, sealed, origin_class, semantic_effects, dependencies)
    SELECT account, op, actual_tx, cap_epoch, cap_lifecycle, cap_marker, prior_count + 1, true, 'replay',
           COALESCE(pg_catalog.jsonb_agg(t.semantic_effect ORDER BY t.touch_id), '[]'::jsonb),
           COALESCE(pg_catalog.jsonb_agg(t.dependencies ORDER BY t.touch_id), '[]'::jsonb)
      FROM @app@.sync_tx_touches AS t
     WHERE t.account_id = account AND t.tx_id = actual_tx;
    -- S24: the member (0003:314-316).
    INSERT INTO @app@.sync_bundle_operations (account_id, bundle_id, member_order, operation_id, atomic_group)
    SELECT t.account_id, op, t.touch_id, t.operation_id, t.atomic_group
      FROM @app@.sync_tx_touches AS t
     WHERE t.account_id = account AND t.tx_id = actual_tx;
    -- S25: the counter moved and the admission sealed (0003:317-320).
    UPDATE @app@.sync_finalized_counter AS n SET last_finalized = prior_count + 1
     WHERE n.account_id = account AND n.capture_epoch = cap_epoch;
    UPDATE @app@.sync_tx_admissions AS a SET sealed = true, prior_finalized = prior_count
     WHERE a.account_id = account AND a.tx_id = actual_tx AND NOT a.sealed;
    -- S26 (A101, SPEC3:686): observed to staged by an UPDATE of the exact
    -- row; the staged record holds references only, never the document.
    UPDATE @app@.sync_writer_capabilities AS b
       SET manifest_version = (c || pg_catalog.jsonb_build_object('phase', 'staged',
           'staged', pg_catalog.jsonb_build_object(
               'realm', realm, 'agent', agent,
               'comparison_key_id', original->>'comparison_key_id',
               'input', pg_catalog.encode(input, 'hex'),
               'generation', pg_catalog.encode(generation, 'hex'),
               'bundle_id', pg_catalog.encode(op, 'hex'),
               'finalized', (prior_count + 1)::text,
               'updated_at', pg_catalog.to_char(written_time AT TIME ZONE 'UTC',
                   'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))))::text
     WHERE b.account_id = account AND b.principal = session_user
       AND b.capability = ('$d/open/' || physical_tx::text || '/' || backend_pid::text)
       AND NOT b.enabled AND b.revoked_generation = 0
       AND (b.manifest_version::jsonb)->>'phase' = 'observed';
    -- A84: nothing else writes this row inside this call; it stays (A37).
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission capsule gone' USING ERRCODE = 'D0003';
    END IF;
    -- S27: the setting as it was before the call (empty if it was absent).
    PERFORM pg_catalog.set_config('witself.sync_tx', COALESCE(previous_setting, ''), true);
    -- S28: the document and the time of the row as written, read from it.
    RETURN QUERY SELECT p.prefs, p.updated_at FROM @app@.agent_dashboard_preferences AS p
     WHERE p.agent_id = agent AND p.account_id = account AND p.realm_id = realm;
    RETURN;
-- A83: a cast that fails after the guards says the stored binding is broken.
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission capsule cast failure' USING ERRCODE = 'D0003';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_reserve(account text, op bytea, physical_tx bigint,
                                     backend_pid integer, realm text, agent text,
                                     branch text, issuer jsonb, original jsonb, input bytea,
                                     conflicting bytea, decision jsonb)
RETURNS TABLE(ordinal bigint, settled_at timestamptz, previous_prefix bytea)
LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    c jsonb;
    st jsonb;
    derived text;
    stream_name text;
    accepted_last bigint;
    previous bytea;
    next_ordinal bigint;
    settled timestamptz;
    touch_time text;
    k text;
    v text;
    origin_keys constant text[] := ARRAY['original_lifecycle_epoch', 'original_restore_marker',
        'original_capture_epoch', 'original_installation', 'original_replica', 'original_write_lineage',
        'original_sequence', 'comparison_key_id'];
    issuer_keys constant text[] := ARRAY['issuer_id', 'issuer_lifecycle_epoch', 'issuer_restore_marker',
        'authority_stream', 'issuer_authority_epoch', 'signing_key_id'];
    staged_keys constant text[] := ARRAY['realm', 'agent', 'comparison_key_id', 'input', 'generation',
        'bundle_id', 'finalized', 'updated_at'];
    decision_keys constant text[] := ARRAY['status', 'reason', 'causal', 'result'];
    decimal_rx constant text := '^(0|[1-9][0-9]{0,18})$';
    hex32_rx constant text := '^[0-9a-f]{32}$';
    hex64_rx constant text := '^[0-9a-f]{64}$';
    label_rx constant text := '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$';
    word_rx constant text := '^[a-z][a-z_]{0,63}$';
    staged_time_rx constant text := '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9][.][0-9]{6}Z$';
    touch_time_rx constant text := '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9][.][0-9]{9}Z$';
BEGIN
    -- Piece FIN1 of the FinishSQL cut: the reserve of the class A, over the
    -- binding that sync_d_stage moved to staged (SPEC3:707, matrix row 81).
    -- It verifies the exact sealed stage, takes the stream lock and the
    -- acceptance counter (L6, SPEC3:479), checks the stream's local prefix,
    -- selects the next ordinal and the settlement time once, and moves the
    -- capsule from staged to reserved with references only (SPEC3:686). It
    -- writes no stream row: an absent counter stays absent until the finish
    -- (SPEC3:707, :613). The classes F and U are refused in one statement
    -- each; a reserved binding does not commit until the finish exists (the
    -- completion trigger, 0004:629). SQL authenticates nothing here (A2).
    -- Clause numbers are the sheet's (LC-S6D-S0B-FIN1-SHEET, R1 to R22).
    -- R1: the right inspect.
    c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.inspect');
    -- R2: the mode. sync_d_require with inspect has required the mode
    -- inbound (0004:185), so no input reaches this refusal (A84).
    IF c->>'mode' IS DISTINCT FROM 'inbound' THEN
        RAISE EXCEPTION 'sync admission denied: reserve mode not inbound' USING ERRCODE = 'D0001';
    END IF;
    -- R3: the disposition read back as sync_d_open writes it (0004:1068-1077).
    IF (c->>'disposition') IS NULL
       OR (c->>'disposition') NOT IN ('absent', 'terminal', 'legacy', 'source_only') THEN
        RAISE EXCEPTION 'sync admission capsule disposition corrupt' USING ERRCODE = 'D0003';
    END IF;
    -- R4 (SPEC3:707 "Derive the prospective class from the capsule"): a new
    -- operation is the ordinary class, a terminal one the reuse class; a
    -- legacy or source-only operation has no reserve.
    derived := CASE c->>'disposition' WHEN 'absent' THEN 'ordinary' WHEN 'terminal' THEN 'reuse' END;
    IF derived IS NULL THEN
        RAISE EXCEPTION 'sync admission denied: reserve operation has no branch' USING ERRCODE = 'D0001';
    END IF;
    -- R5 ("authorize that derived class"): new for the ordinary class, reuse
    -- for the reuse class, before the target and the phase (A105). The reuse
    -- class is the U piece's: refused here in one statement.
    IF derived = 'ordinary' THEN
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.new');
    ELSE
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.reuse');
        RAISE EXCEPTION 'sync admission denied: reserve reuse not installed' USING ERRCODE = 'D0001';
    END IF;
    -- R6 ("Exact observed T"): T is the opened target (M64 at reserve).
    IF c->>'realm' IS DISTINCT FROM realm OR c->>'agent' IS DISTINCT FROM agent THEN
        RAISE EXCEPTION 'sync admission denied: reserve target not opened' USING ERRCODE = 'D0001';
    END IF;
    -- R7: the phase. sync_d_require refuses a phase outside the five names
    -- (0004:201), so the first test cannot be reached (A84). "Allow only one
    -- reservation": reserved is a second mutation, D0003 (SPEC3:688). The
    -- phase observed is the class F (SPEC3:688 "observed->reserved for F"),
    -- the F piece's: refused in one statement. Every other phase is outside
    -- the entry (A89): D0001.
    IF pg_catalog.jsonb_typeof(c->'phase') IS DISTINCT FROM 'string' THEN
        RAISE EXCEPTION 'sync admission capsule phase corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF (c->>'phase') = 'reserved' THEN
        RAISE EXCEPTION 'sync admission reserve repeated' USING ERRCODE = 'D0003';
    END IF;
    IF (c->>'phase') = 'observed' THEN
        RAISE EXCEPTION 'sync admission denied: reserve refusal not installed' USING ERRCODE = 'D0001';
    END IF;
    IF (c->>'phase') <> 'staged' THEN
        RAISE EXCEPTION 'sync admission denied: reserve phase not staged' USING ERRCODE = 'D0001';
    END IF;
    -- R8 (A83, A85 (3)): the observation and the staged record read back as
    -- their writers write them, every member guarded before any cast: the
    -- record of sync_d_observe that sync_d_stage requires (0004:2083), the
    -- frozen collision bit false, and the staged record of exactly the eight
    -- strings sync_d_stage writes (0004:2363-2372). Else D0003.
    IF c->'observed' IS DISTINCT FROM pg_catalog.jsonb_build_object('realm', c->>'realm', 'agent', c->>'agent',
           'purpose', 'ordinary', 'status', 'absent')
       OR c->'collision' IS DISTINCT FROM 'false'::jsonb THEN
        RAISE EXCEPTION 'sync admission capsule staged corrupt' USING ERRCODE = 'D0003';
    END IF;
    st := c->'staged';
    IF pg_catalog.jsonb_typeof(st) IS DISTINCT FROM 'object' THEN
        RAISE EXCEPTION 'sync admission capsule staged corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF NOT st ?& staged_keys OR st - staged_keys <> '{}'::jsonb
       OR EXISTS (SELECT FROM pg_catalog.jsonb_each(st) AS e WHERE pg_catalog.jsonb_typeof(e.value) <> 'string')
       OR st->'realm' IS DISTINCT FROM c->'realm' OR st->'agent' IS DISTINCT FROM c->'agent'
       OR (st->>'comparison_key_id') COLLATE pg_catalog."C" !~ label_rx
       OR (st->>'input') COLLATE pg_catalog."C" !~ hex64_rx
       OR (st->>'generation') COLLATE pg_catalog."C" !~ hex32_rx
       OR st->'bundle_id' IS DISTINCT FROM c->'op'
       OR (st->>'finalized') COLLATE pg_catalog."C" !~ '^[1-9][0-9]{0,18}$'
       OR (st->>'updated_at') COLLATE pg_catalog."C" !~ staged_time_rx THEN
        RAISE EXCEPTION 'sync admission capsule staged corrupt' USING ERRCODE = 'D0003';
    END IF;
    -- A71: the position at the bound of its writer (bigint, 0001:173).
    IF (st->>'finalized')::numeric > 9223372036854775807 THEN
        RAISE EXCEPTION 'sync admission capsule staged corrupt' USING ERRCODE = 'D0003';
    END IF;
    -- R9 (SPEC3:707 "then perform the single check that the supplied branch
    -- equals it, D0003 otherwise", M97): the only predicate that reads the
    -- caller's branch. Everything below uses the derived class.
    IF branch IS DISTINCT FROM derived THEN
        RAISE EXCEPTION 'sync admission reserve branch not derived' USING ERRCODE = 'D0003';
    END IF;
    -- R10: the shapes of the ABI dictionary (SPEC3:694), D0003: H as
    -- sync_d_open validates it (0004:401-416), O as sync_d_stage does
    -- (0004:2135-2153), the input of 32 bytes, the conflicting digest NULL
    -- or of 32 bytes, and the decision of exactly status, reason, causal
    -- (an object) and result (64 lowercase hex or the JSON null).
    BEGIN
        IF pg_catalog.jsonb_typeof(issuer) IS DISTINCT FROM 'object'
           OR NOT issuer ?& issuer_keys OR issuer - issuer_keys <> '{}'::jsonb
           OR EXISTS (SELECT FROM pg_catalog.jsonb_each(issuer) AS e WHERE pg_catalog.jsonb_typeof(e.value) <> 'string')
           OR (issuer->>'issuer_id') COLLATE pg_catalog."C" !~ label_rx
           OR (issuer->>'authority_stream') COLLATE pg_catalog."C" !~ label_rx
           OR (issuer->>'signing_key_id') COLLATE pg_catalog."C" !~ label_rx
           OR (issuer->>'issuer_lifecycle_epoch') COLLATE pg_catalog."C" !~ decimal_rx
           OR (issuer->>'issuer_restore_marker') COLLATE pg_catalog."C" !~ hex32_rx THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        IF (issuer->>'issuer_lifecycle_epoch')::numeric > 9007199254740991
           OR (issuer->>'issuer_authority_epoch') IS DISTINCT FROM
              ('{"epoch":"' || (issuer->>'issuer_lifecycle_epoch') || '","scope":"account"}') THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        IF pg_catalog.jsonb_typeof(original) IS DISTINCT FROM 'object'
           OR NOT original ?& origin_keys OR original - origin_keys <> '{}'::jsonb THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        FOR k, v IN SELECT e.key, e.value #>> '{}' FROM pg_catalog.jsonb_each(original) AS e LOOP
            IF pg_catalog.jsonb_typeof(original->k) IS DISTINCT FROM 'string' OR (CASE k
                WHEN 'original_restore_marker' THEN v COLLATE pg_catalog."C" !~ hex32_rx
                WHEN 'original_lifecycle_epoch' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric > 9007199254740991
                WHEN 'original_capture_epoch' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric NOT BETWEEN 1 AND 9223372036854775807
                WHEN 'original_sequence' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric > 9223372036854775807
                ELSE v COLLATE pg_catalog."C" !~ label_rx
            END) THEN
                RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
            END IF;
        END LOOP;
        IF pg_catalog.octet_length(input) IS DISTINCT FROM 32
           OR (conflicting IS NOT NULL AND pg_catalog.octet_length(conflicting) <> 32) THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        IF pg_catalog.jsonb_typeof(decision) IS DISTINCT FROM 'object'
           OR NOT decision ?& decision_keys OR decision - decision_keys <> '{}'::jsonb
           OR pg_catalog.jsonb_typeof(decision->'status') IS DISTINCT FROM 'string'
           OR (decision->>'status') COLLATE pg_catalog."C" !~ word_rx
           OR pg_catalog.jsonb_typeof(decision->'reason') IS DISTINCT FROM 'string'
           OR (decision->>'reason') COLLATE pg_catalog."C" !~ word_rx
           OR pg_catalog.jsonb_typeof(decision->'causal') IS DISTINCT FROM 'object'
           OR (decision->'result' <> 'null'::jsonb
               AND (pg_catalog.jsonb_typeof(decision->'result') IS DISTINCT FROM 'string'
                    OR (decision->>'result') COLLATE pg_catalog."C" !~ hex64_rx)) THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
    EXCEPTION WHEN data_exception THEN
        RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
    END;
    -- R11 to R15: the projections against the binding, D0001 (SPEC3:707
    -- "issuer=bound H, original=O", "Ordinary input=first digest,
    -- conflicting=NULL", "Verify exact status/reason/variant and staged link
    -- for applied").
    -- R11: H is the issuer the opening froze.
    IF issuer IS DISTINCT FROM c->'issuer' THEN
        RAISE EXCEPTION 'sync admission denied: reserve issuer not bound' USING ERRCODE = 'D0001';
    END IF;
    -- R12: O without its key is the effective I, its key the staged one.
    IF c->'effective' IS DISTINCT FROM original - 'comparison_key_id'
       OR original->'comparison_key_id' IS DISTINCT FROM st->'comparison_key_id' THEN
        RAISE EXCEPTION 'sync admission denied: reserve original not staged' USING ERRCODE = 'D0001';
    END IF;
    -- R13: the first digest is the staged input; the ordinary branch has no
    -- conflicting digest.
    IF pg_catalog.encode(input, 'hex') IS DISTINCT FROM st->>'input' THEN
        RAISE EXCEPTION 'sync admission denied: reserve input not staged' USING ERRCODE = 'D0001';
    END IF;
    IF conflicting IS NOT NULL THEN
        RAISE EXCEPTION 'sync admission denied: reserve conflicting on ordinary' USING ERRCODE = 'D0001';
    END IF;
    -- R14: a staged effect is applied (SPEC3:792 "Applied uses
    -- accepted/applied"), with a result commitment (only applied, :794).
    IF (decision->>'status') IS DISTINCT FROM 'accepted' OR (decision->>'reason') IS DISTINCT FROM 'applied'
       OR decision->'result' = 'null'::jsonb THEN
        RAISE EXCEPTION 'sync admission denied: reserve decision not applied' USING ERRCODE = 'D0001';
    END IF;
    -- R15: the staged link (SPEC3:792 "AppliedResult(generation,op)"): the
    -- causal object is the applied variant over the staged generation and
    -- this operation (the codec's preference_revision, wire.go:602-604).
    IF decision->'causal' IS DISTINCT FROM pg_catalog.jsonb_build_object('kind', 'preference_revision',
           'object_generation', st->>'generation', 'operation_id', c->>'op') THEN
        RAISE EXCEPTION 'sync admission denied: reserve causal not staged' USING ERRCODE = 'D0001';
    END IF;
    -- R16 (SPEC3:707 "For A verify an exact sealed stage"): every row the
    -- stage wrote, by key from the staged references, as sync_d_stage wrote
    -- it (0004:2296-2358): the terminal operation with its receipt reference
    -- itself, its key, its commitment and its origin; its payload; the sealed
    -- admission of this physical transaction with its one actual touch; the
    -- one journal row of the document as the row holds it and the touch of
    -- this target and generation with no prior; the sealed replay bundle at
    -- the staged position with the journal's aggregates and its one member;
    -- the finalized counter at that position; the preference row at the
    -- staged time. All of them are this transaction's own rows or rows it
    -- holds (L4, L5): no lock is taken. Else D0003.
    IF NOT EXISTS (
        SELECT FROM @app@.sync_operations AS o
          JOIN @app@.sync_operation_payloads AS y ON y.account_id = o.account_id AND y.operation_id = o.operation_id
          JOIN @app@.sync_tx_admissions AS a ON a.account_id = o.account_id AND a.operation_id = o.operation_id
          JOIN @app@.sync_tx_touches AS t ON t.account_id = a.account_id AND t.tx_id = a.tx_id
          JOIN @app@.sync_bundles AS b ON b.account_id = o.account_id AND b.bundle_id = o.operation_id
          JOIN @app@.sync_bundle_operations AS m ON m.account_id = b.account_id AND m.bundle_id = b.bundle_id
          JOIN @app@.sync_finalized_counter AS n ON n.account_id = a.account_id AND n.capture_epoch = a.capture_epoch
          JOIN @app@.agent_dashboard_preferences AS p ON p.account_id = o.account_id
         WHERE o.account_id = account AND o.operation_id = op
           AND o.admission_state = 'terminal' AND o.receipt_ref = op AND o.operation_kind = 'preferences.put'
           AND o.envelope_version = 1 AND o.schema_version = 1 AND o.protocol_version = 1
           AND o.comparison_key_id = st->>'comparison_key_id'
           AND pg_catalog.encode(o.input_commitment, 'hex') = st->>'input'
           AND o.original_lifecycle_epoch::text = c#>>'{effective,original_lifecycle_epoch}'
           AND pg_catalog.encode(o.original_restore_marker, 'hex') = c#>>'{effective,original_restore_marker}'
           AND o.original_capture_epoch::text = c#>>'{effective,original_capture_epoch}'
           AND o.original_installation = c#>>'{effective,original_installation}'
           AND o.original_replica = c#>>'{effective,original_replica}'
           AND o.original_write_lineage = c#>>'{effective,original_write_lineage}'
           AND o.original_sequence::text = c#>>'{effective,original_sequence}'
           AND y.governed_retirement IS NULL
           AND a.tx_id = physical_tx AND a.capability = 'preferences.put' AND a.atomic_group = 'preferences-replay'
           AND a.sealed AND a.database_principal = session_user AND a.backend_pid = pg_catalog.pg_backend_pid()
           AND a.capture_epoch::text = c#>>'{fence,capture_epoch}'
           AND a.lifecycle_epoch::text = c#>>'{fence,lifecycle_epoch}'
           AND pg_catalog.encode(a.restore_marker, 'hex') = c#>>'{fence,restore_marker}'
           AND a.prior_finalized = (st->>'finalized')::bigint - 1
           AND a.actual_touches = '[{"dml":"INSERT","event_id":1,"table_name":"agent_dashboard_preferences"}]'::jsonb
           AND t.touch_id = 1 AND t.operation_id = op AND t.atomic_group = 'preferences-replay'
           AND t.table_name = 'agent_dashboard_preferences' AND t.dependencies = '[]'::jsonb
           AND t.semantic_effect ?& ARRAY['document', 'touch'] AND t.semantic_effect - ARRAY['document', 'touch'] = '{}'::jsonb
           AND t.semantic_effect->'document' = p.prefs
           AND (t.semantic_effect->'touch') - 'updated_at' = pg_catalog.jsonb_build_object('agent_id', agent,
               'realm_id', realm, 'object_generation', st->>'generation', 'prior_operation_id', NULL)
           AND b.tx_id = a.tx_id AND b.sealed AND b.origin_class = 'replay'
           AND b.finalized = (st->>'finalized')::bigint AND b.capture_epoch = a.capture_epoch
           AND b.lifecycle_epoch = a.lifecycle_epoch AND b.restore_marker = a.restore_marker
           AND b.semantic_effects = pg_catalog.jsonb_build_array(t.semantic_effect)
           AND b.dependencies = '[[]]'::jsonb
           AND m.member_order = 1 AND m.operation_id = op AND m.atomic_group = 'preferences-replay'
           AND n.last_finalized = (st->>'finalized')::bigint
           AND p.realm_id = realm AND p.agent_id = agent
           AND p.updated_at = (st->>'updated_at')::timestamptz
    ) OR (SELECT pg_catalog.count(*) FROM @app@.sync_tx_touches AS t
           WHERE t.account_id = account AND t.tx_id = physical_tx) <> 1
      OR (SELECT pg_catalog.count(*) FROM @app@.sync_bundle_operations AS m
           WHERE m.account_id = account AND m.bundle_id = op) <> 1 THEN
        RAISE EXCEPTION 'sync admission reserve stage not exact' USING ERRCODE = 'D0003';
    END IF;
    -- R17 (A107): the touch's nine-digit time against the row's
    -- microseconds, by truncation, never by rounding: the first 26
    -- characters of the text are its microseconds. The text is guarded in
    -- its writer's grammar (sync_d_stage's touch, 0004:2178) before the cast.
    SELECT t.semantic_effect#>>'{touch,updated_at}' INTO touch_time FROM @app@.sync_tx_touches AS t
     WHERE t.account_id = account AND t.tx_id = physical_tx AND t.touch_id = 1;
    IF COALESCE(touch_time, '') COLLATE pg_catalog."C" !~ touch_time_rx
       OR (pg_catalog.left(touch_time, 26) || 'Z')::timestamptz IS DISTINCT FROM (st->>'updated_at')::timestamptz THEN
        RAISE EXCEPTION 'sync admission reserve touch time not row time' USING ERRCODE = 'D0003';
    END IF;
    -- R18 (L6, SPEC3:479): the stream advisory lock, class 130983, over the
    -- length framing of the account and the bound stream (as the origin
    -- lock frames its parts, 0004:545-549); then, in a statement of its
    -- own, the acceptance counter FOR UPDATE if present.
    stream_name := c#>>'{issuer,authority_stream}';
    PERFORM pg_catalog.pg_advisory_xact_lock(130983, pg_catalog.hashtext(
        (pg_catalog.octet_length(pg_catalog.convert_to(account, 'UTF8'))::text || ':' || account ||
         pg_catalog.octet_length(pg_catalog.convert_to(stream_name, 'UTF8'))::text || ':' || stream_name)
        COLLATE pg_catalog."C"));
    SELECT n.last_accepted INTO accepted_last FROM @app@.sync_acceptance_counter AS n
     WHERE n.account_id = account AND n.issuer_stream = stream_name
     FOR UPDATE;
    -- "empty means 1 and zero predecessor, with no insert or update of the
    -- stream" (SPEC3:707).
    accepted_last := COALESCE(accepted_last, 0);
    -- R19 ("require no existing outbox member beyond its frontier and no
    -- outbox rows on an absent counter"): D0002, matrix row 68.
    IF EXISTS (SELECT FROM @app@.sync_publication_outbox AS p
                WHERE p.account_id = account AND p.issuer_stream = stream_name
                  AND p.through_ordinal > accepted_last) THEN
        RAISE EXCEPTION 'sync admission reserve stream contradiction' USING ERRCODE = 'D0002';
    END IF;
    -- R20 ("verify preceding member(s) through the local link check"): the
    -- prefix helper through the frontier (D0002 on a broken or missing
    -- member; the zero predecessor at 0).
    previous := @app@.sync_d_check_prefix(account, op, physical_tx, backend_pid, stream_name, accepted_last);
    -- R21: the next ordinal. A counter at the bigint maximum has no chain of
    -- its length, so the helper above has refused it (A84); it stays (A37).
    IF accepted_last >= 9223372036854775807 THEN
        RAISE EXCEPTION 'sync admission reserve counter at maximum' USING ERRCODE = 'D0003';
    END IF;
    next_ordinal := accepted_last + 1;
    -- R22: the settlement read from the clock exactly once; staged to
    -- reserved by an UPDATE of the exact row, the reservation of references
    -- (SPEC3:686: {branch,stream,ordinal,settled_at,previous_prefix}; the
    -- key and the first digest the completion trigger compares, 0004:680-681;
    -- the staged flag and the proposed decision, SPEC3:707).
    settled := pg_catalog.clock_timestamp();
    UPDATE @app@.sync_writer_capabilities AS b
       SET manifest_version = (c || pg_catalog.jsonb_build_object('phase', 'reserved',
           'reservation', pg_catalog.jsonb_build_object(
               'branch', derived, 'stream', stream_name, 'ordinal', next_ordinal::text,
               'settled_at', pg_catalog.to_char(settled AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
               'previous_prefix', pg_catalog.encode(previous, 'hex'),
               'comparison_key_id', st->>'comparison_key_id', 'input', st->>'input',
               'conflicting_commitment', NULL, 'staged', true,
               'decision', decision)))::text
     WHERE b.account_id = account AND b.principal = session_user
       AND b.capability = ('$d/open/' || physical_tx::text || '/' || backend_pid::text)
       AND NOT b.enabled AND b.revoked_generation = 0
       AND (b.manifest_version::jsonb)->>'phase' = 'staged';
    -- A84: nothing else writes this row inside this call; it stays (A37).
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission capsule gone' USING ERRCODE = 'D0003';
    END IF;
    ordinal := next_ordinal;
    settled_at := settled;
    previous_prefix := previous;
    RETURN NEXT;
    RETURN;
-- A83: a cast that fails after the guards says the stored binding is broken.
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission capsule cast failure' USING ERRCODE = 'D0003';
END
$body$;
$ddl$,
$ddl$
CREATE FUNCTION @app@.sync_d_finish(account text, op bytea, physical_tx bigint,
                                    backend_pid integer, realm text, agent text,
                                    original jsonb, outcome jsonb, input bytea, result bytea,
                                    body bytea, signature bytea, settled_at timestamptz,
                                    causal bytea, conflicting bytea)
RETURNS void
LANGUAGE plpgsql VOLATILE PARALLEL UNSAFE SECURITY DEFINER CALLED ON NULL INPUT
AS $body$
DECLARE
    c jsonb;
    res jsonb;
    dec jsonb;
    parsed jsonb;
    causal_parsed jsonb;
    derived text;
    stream_name text;
    ordinal_n bigint;
    settled timestamptz;
    accepted_last bigint;
    counter_found boolean;
    previous bytea;
    wire bytea;
    descriptor bytea;
    commitment bytea;
    k text;
    v text;
    origin_keys constant text[] := ARRAY['original_lifecycle_epoch', 'original_restore_marker',
        'original_capture_epoch', 'original_installation', 'original_replica', 'original_write_lineage',
        'original_sequence', 'comparison_key_id'];
    outcome_keys constant text[] := ARRAY['issuer_id', 'issuer_lifecycle_epoch', 'issuer_restore_marker',
        'authority_stream', 'issuer_authority_epoch', 'signing_key_id', 'ordinal', 'status', 'reason'];
    reservation_keys constant text[] := ARRAY['branch', 'stream', 'ordinal', 'settled_at', 'previous_prefix',
        'comparison_key_id', 'input', 'conflicting_commitment', 'staged', 'decision'];
    decision_keys constant text[] := ARRAY['status', 'reason', 'causal', 'result'];
    body_keys constant text[] := ARRAY['acceptance_ordinal', 'causal_result', 'comparison_key_id',
        'input_commitment', 'issuer', 'reason', 'receipt_version', 'record_kind', 'result_commitment',
        'status', 'subject'];
    decimal_rx constant text := '^(0|[1-9][0-9]{0,18})$';
    ordinal_rx constant text := '^[1-9][0-9]{0,18}$';
    hex32_rx constant text := '^[0-9a-f]{32}$';
    hex64_rx constant text := '^[0-9a-f]{64}$';
    label_rx constant text := '^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$';
    word_rx constant text := '^[a-z][a-z_]{0,63}$';
    settled_rx constant text := '^[0-9]{4}-[0-9]{2}-[0-9]{2}T([01][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9][.][0-9]{6}Z$';
BEGIN
    -- Piece FIN2 of the FinishSQL cut: the finish of the class A, over the
    -- binding that sync_d_reserve moved to reserved (SPEC3:708, matrix row
    -- 81). It compares every supplied projection with the reservation and the
    -- bound capsule, inserts the ordinary receipt, its pending outbox member
    -- and the acceptance counter (created at 1 or moved by one) under the L6
    -- that the reserve took in this transaction, and moves the capsule from
    -- reserved to done; the completion trigger then requires those rows at
    -- COMMIT and removes the binding (SPEC3:692). It takes no lock the reserve
    -- does not already hold. The classes F and U are refused in one statement
    -- each. SQL authenticates nothing here (A2): the body and the signature are
    -- compared with the bound projections, never verified.
    -- Clause numbers are the sheet's (LC-S6D-S0B-FIN2-SHEET, N1 to N22).
    -- N1: the right inspect.
    c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.inspect');
    -- N2: the mode. sync_d_require with inspect has required the mode
    -- inbound (0004:185), so no input reaches this refusal (A84).
    IF c->>'mode' IS DISTINCT FROM 'inbound' THEN
        RAISE EXCEPTION 'sync admission denied: finish mode not inbound' USING ERRCODE = 'D0001';
    END IF;
    -- N3: the disposition read back as sync_d_open writes it.
    IF (c->>'disposition') IS NULL
       OR (c->>'disposition') NOT IN ('absent', 'terminal', 'legacy', 'source_only') THEN
        RAISE EXCEPTION 'sync admission capsule disposition corrupt' USING ERRCODE = 'D0003';
    END IF;
    -- N4 (SPEC3:708 "Derive ordinary vs reuse only from bound branch"): the
    -- class as sync_d_reserve derived it from the capsule; N8 requires the
    -- reservation's branch to be this one.
    derived := CASE c->>'disposition' WHEN 'absent' THEN 'ordinary' WHEN 'terminal' THEN 'reuse' END;
    IF derived IS NULL THEN
        RAISE EXCEPTION 'sync admission denied: finish operation has no branch' USING ERRCODE = 'D0001';
    END IF;
    -- N5 ("Require live rights for bound branch"): new for the ordinary
    -- class, reuse for the reuse class, read again here (A111 RB N1), before
    -- the target and the phase (A105). The reuse class is the U piece's.
    IF derived = 'ordinary' THEN
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.new');
    ELSE
        c := @app@.sync_d_require(account, op, physical_tx, backend_pid, 'preferences.d.reuse');
        RAISE EXCEPTION 'sync admission denied: finish reuse not installed' USING ERRCODE = 'D0001';
    END IF;
    -- N6 ("observed T"): T is the opened target (M64 at /Finish).
    IF c->>'realm' IS DISTINCT FROM realm OR c->>'agent' IS DISTINCT FROM agent THEN
        RAISE EXCEPTION 'sync admission denied: finish target not opened' USING ERRCODE = 'D0001';
    END IF;
    -- N7 ("reserved state"): done is a second mutation, D0003 (SPEC3:688);
    -- every other phase is outside the entry (A89): D0001.
    IF pg_catalog.jsonb_typeof(c->'phase') IS DISTINCT FROM 'string' THEN
        RAISE EXCEPTION 'sync admission capsule phase corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF (c->>'phase') = 'done' THEN
        RAISE EXCEPTION 'sync admission finish repeated' USING ERRCODE = 'D0003';
    END IF;
    IF (c->>'phase') <> 'reserved' THEN
        RAISE EXCEPTION 'sync admission denied: finish phase not reserved' USING ERRCODE = 'D0001';
    END IF;
    -- N8 (A83, A85 (3)): the reservation read back exactly as sync_d_reserve
    -- writes it (0004 R22): the ten members, each of its writer's type and
    -- grammar, its branch the derived class and its stream the bound one.
    res := c->'reservation';
    IF pg_catalog.jsonb_typeof(res) IS DISTINCT FROM 'object' THEN
        RAISE EXCEPTION 'sync admission capsule reservation corrupt' USING ERRCODE = 'D0003';
    END IF;
    IF NOT res ?& reservation_keys
       OR res - reservation_keys <> '{}'::jsonb
       OR res->'branch' IS DISTINCT FROM pg_catalog.to_jsonb(derived)
       OR pg_catalog.jsonb_typeof(res->'stream') IS DISTINCT FROM 'string'
       OR res->'stream' IS DISTINCT FROM c#>'{issuer,authority_stream}'
       OR pg_catalog.jsonb_typeof(res->'ordinal') IS DISTINCT FROM 'string'
       OR (res->>'ordinal') COLLATE pg_catalog."C" !~ ordinal_rx
       OR pg_catalog.jsonb_typeof(res->'settled_at') IS DISTINCT FROM 'string'
       OR (res->>'settled_at') COLLATE pg_catalog."C" !~ settled_rx
       OR pg_catalog.jsonb_typeof(res->'previous_prefix') IS DISTINCT FROM 'string'
       OR (res->>'previous_prefix') COLLATE pg_catalog."C" !~ hex64_rx
       OR pg_catalog.jsonb_typeof(res->'comparison_key_id') IS DISTINCT FROM 'string'
       OR (res->>'comparison_key_id') COLLATE pg_catalog."C" !~ label_rx
       OR pg_catalog.jsonb_typeof(res->'input') IS DISTINCT FROM 'string'
       OR (res->>'input') COLLATE pg_catalog."C" !~ hex64_rx
       OR res->'conflicting_commitment' IS DISTINCT FROM 'null'::jsonb
       OR pg_catalog.jsonb_typeof(res->'staged') IS DISTINCT FROM 'boolean'
       OR pg_catalog.jsonb_typeof(res->'decision') IS DISTINCT FROM 'object' THEN
        RAISE EXCEPTION 'sync admission capsule reservation corrupt' USING ERRCODE = 'D0003';
    END IF;
    -- A71: the ordinal at the bound of its writer (bigint, 0001:199).
    IF (res->>'ordinal')::numeric > 9223372036854775807 THEN
        RAISE EXCEPTION 'sync admission capsule reservation corrupt' USING ERRCODE = 'D0003';
    END IF;
    -- N9: a reservation without a staged effect is the class F (SPEC3:688
    -- "observed->reserved for F"), the F piece's: refused in one statement.
    IF res->'staged' = 'false'::jsonb THEN
        RAISE EXCEPTION 'sync admission denied: finish refusal not installed' USING ERRCODE = 'D0001';
    END IF;
    -- N10 (A115 N4, N5: the finish is the first reader of the staged flag and
    -- the decision): the decision and the staged link read back as
    -- sync_d_reserve checked and wrote them (its R10, R12 to R15): applied,
    -- with a result commitment, the causal object of the staged generation
    -- and this operation, the key and the first digest of the staged record.
    dec := res->'decision';
    IF NOT dec ?& decision_keys
       OR dec - decision_keys <> '{}'::jsonb
       OR dec->'status' IS DISTINCT FROM '"accepted"'::jsonb
       OR dec->'reason' IS DISTINCT FROM '"applied"'::jsonb
       OR pg_catalog.jsonb_typeof(dec->'result') IS DISTINCT FROM 'string'
       OR (dec->>'result') COLLATE pg_catalog."C" !~ hex64_rx
       OR dec->'causal' IS DISTINCT FROM pg_catalog.jsonb_build_object('kind', 'preference_revision',
           'object_generation', c#>'{staged,generation}', 'operation_id', c->'op')
       OR res->'comparison_key_id' IS DISTINCT FROM c#>'{staged,comparison_key_id}'
       OR res->'input' IS DISTINCT FROM c#>'{staged,input}' THEN
        RAISE EXCEPTION 'sync admission capsule reservation corrupt' USING ERRCODE = 'D0003';
    END IF;
    stream_name := res->>'stream';
    ordinal_n := (res->>'ordinal')::bigint;
    settled := (res->>'settled_at')::timestamptz;
    -- N11: the shapes of the ABI dictionary (SPEC3:694), D0003, every length
    -- bounded before any cast (A83): O as sync_d_reserve validates it; Y as
    -- H plus the ordinal, the status and the reason; the input of 32 bytes,
    -- the result and the conflicting digest NULL or of 32; the signature of
    -- exactly 64 bytes ("64-byte signature"); a settlement; the body within
    -- the codec's canonical wire (65536 bytes less the wrapper's 110: the
    -- '{"body":' prefix, the ',"signature":"' infix, 86 characters of
    -- signature and the '"}' suffix); the causal bytes within 65536.
    BEGIN
        IF pg_catalog.jsonb_typeof(original) IS DISTINCT FROM 'object'
           OR NOT original ?& origin_keys OR original - origin_keys <> '{}'::jsonb THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        FOR k, v IN SELECT e.key, e.value #>> '{}' FROM pg_catalog.jsonb_each(original) AS e LOOP
            IF pg_catalog.jsonb_typeof(original->k) IS DISTINCT FROM 'string' OR (CASE k
                WHEN 'original_restore_marker' THEN v COLLATE pg_catalog."C" !~ hex32_rx
                WHEN 'original_lifecycle_epoch' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric > 9007199254740991
                WHEN 'original_capture_epoch' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric NOT BETWEEN 1 AND 9223372036854775807
                WHEN 'original_sequence' THEN v COLLATE pg_catalog."C" !~ decimal_rx
                    OR v::numeric > 9223372036854775807
                ELSE v COLLATE pg_catalog."C" !~ label_rx
            END) THEN
                RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
            END IF;
        END LOOP;
        IF pg_catalog.jsonb_typeof(outcome) IS DISTINCT FROM 'object'
           OR NOT outcome ?& outcome_keys OR outcome - outcome_keys <> '{}'::jsonb
           OR EXISTS (SELECT FROM pg_catalog.jsonb_each(outcome) AS e WHERE pg_catalog.jsonb_typeof(e.value) <> 'string')
           OR (outcome->>'issuer_id') COLLATE pg_catalog."C" !~ label_rx
           OR (outcome->>'authority_stream') COLLATE pg_catalog."C" !~ label_rx
           OR (outcome->>'signing_key_id') COLLATE pg_catalog."C" !~ label_rx
           OR (outcome->>'issuer_lifecycle_epoch') COLLATE pg_catalog."C" !~ decimal_rx
           OR (outcome->>'issuer_restore_marker') COLLATE pg_catalog."C" !~ hex32_rx
           OR (outcome->>'ordinal') COLLATE pg_catalog."C" !~ ordinal_rx
           OR (outcome->>'status') COLLATE pg_catalog."C" !~ word_rx
           OR (outcome->>'reason') COLLATE pg_catalog."C" !~ word_rx THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        IF (outcome->>'issuer_lifecycle_epoch')::numeric > 9007199254740991
           OR (outcome->>'ordinal')::numeric > 9223372036854775807
           OR (outcome->>'issuer_authority_epoch') IS DISTINCT FROM
              ('{"epoch":"' || (outcome->>'issuer_lifecycle_epoch') || '","scope":"account"}') THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
        IF pg_catalog.octet_length(input) IS DISTINCT FROM 32
           OR (result IS NOT NULL AND pg_catalog.octet_length(result) <> 32)
           OR (conflicting IS NOT NULL AND pg_catalog.octet_length(conflicting) <> 32)
           OR pg_catalog.octet_length(signature) IS DISTINCT FROM 64
           OR settled_at IS NULL
           OR body IS NULL OR pg_catalog.octet_length(body) NOT BETWEEN 1 AND 65426
           OR causal IS NULL OR pg_catalog.octet_length(causal) NOT BETWEEN 1 AND 65536 THEN
            RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
        END IF;
    EXCEPTION WHEN data_exception THEN
        RAISE EXCEPTION 'sync admission shape' USING ERRCODE = 'D0003';
    END;
    -- N12 ("require canonical wrapper structure"): the body and the causal
    -- bytes are UTF-8 JSON objects, the body of exactly the eleven members of
    -- the codec's ordinary receipt (internal/syncprotocol/wire.go:731-745), its
    -- kind operation_receipt and its version 1. Canonical byte form is the
    -- codec's to judge (ParseSignedReceipt): SQL compares JSON values (A2).
    BEGIN
        parsed := pg_catalog.convert_from(body, 'UTF8')::jsonb;
        causal_parsed := pg_catalog.convert_from(causal, 'UTF8')::jsonb;
    EXCEPTION WHEN data_exception OR statement_too_complex THEN
        RAISE EXCEPTION 'sync admission finish body shape' USING ERRCODE = 'D0003';
    END;
    IF pg_catalog.jsonb_typeof(parsed) IS DISTINCT FROM 'object'
       OR NOT parsed ?& body_keys OR parsed - body_keys <> '{}'::jsonb
       OR parsed->'record_kind' IS DISTINCT FROM '"operation_receipt"'::jsonb
       OR parsed->'receipt_version' IS DISTINCT FROM '1'::jsonb
       OR pg_catalog.jsonb_typeof(causal_parsed) IS DISTINCT FROM 'object' THEN
        RAISE EXCEPTION 'sync admission finish body shape' USING ERRCODE = 'D0003';
    END IF;
    -- N13 to N21: the supplied projections against the reservation and the
    -- bound capsule, D0001, each predicate isolated (SPEC3:708 "a duplicate
    -- projection-to-body equality must not mask the isolated reserve-to-input
    -- predicates").
    -- N13 (M97 /Stream): Y's stream is the reserved stream.
    IF outcome->'authority_stream' IS DISTINCT FROM res->'stream' THEN
        RAISE EXCEPTION 'sync admission denied: finish stream not reserved' USING ERRCODE = 'D0001';
    END IF;
    -- N14 (M97 /Ordinal): Y's ordinal is the reserved ordinal.
    IF outcome->'ordinal' IS DISTINCT FROM res->'ordinal' THEN
        RAISE EXCEPTION 'sync admission denied: finish ordinal not reserved' USING ERRCODE = 'D0001';
    END IF;
    -- N15: Y's other five issuer members are the bound H.
    IF outcome - ARRAY['authority_stream', 'ordinal', 'status', 'reason'] IS DISTINCT FROM
       (c->'issuer') - 'authority_stream' THEN
        RAISE EXCEPTION 'sync admission denied: finish issuer not bound' USING ERRCODE = 'D0001';
    END IF;
    -- N16 (M93): the supplied settlement is the reserved one, to the
    -- microsecond, never the clock at the finish.
    IF settled_at IS DISTINCT FROM settled THEN
        RAISE EXCEPTION 'sync admission denied: finish settlement not reserved' USING ERRCODE = 'D0001';
    END IF;
    -- N17: O without its key is the effective I, its key the reserved one.
    IF c->'effective' IS DISTINCT FROM original - 'comparison_key_id'
       OR original->'comparison_key_id' IS DISTINCT FROM res->'comparison_key_id' THEN
        RAISE EXCEPTION 'sync admission denied: finish original not reserved' USING ERRCODE = 'D0001';
    END IF;
    -- N18: the first digest is the reserved input; "require conflict argument
    -- agrees": the ordinary branch has no conflicting digest.
    IF pg_catalog.encode(input, 'hex') IS DISTINCT FROM res->>'input' THEN
        RAISE EXCEPTION 'sync admission denied: finish input not reserved' USING ERRCODE = 'D0001';
    END IF;
    IF conflicting IS NOT NULL THEN
        RAISE EXCEPTION 'sync admission denied: finish conflicting on ordinary' USING ERRCODE = 'D0001';
    END IF;
    -- N19: Y's status and reason, the result commitment (the applied variant
    -- has one) and the parsed causal object are the reserved decision's.
    IF outcome->'status' IS DISTINCT FROM dec->'status' OR outcome->'reason' IS DISTINCT FROM dec->'reason' THEN
        RAISE EXCEPTION 'sync admission denied: finish outcome not reserved' USING ERRCODE = 'D0001';
    END IF;
    IF pg_catalog.encode(result, 'hex') IS DISTINCT FROM dec->>'result' THEN
        RAISE EXCEPTION 'sync admission denied: finish result not reserved' USING ERRCODE = 'D0001';
    END IF;
    IF causal_parsed IS DISTINCT FROM dec->'causal' THEN
        RAISE EXCEPTION 'sync admission denied: finish causal not reserved' USING ERRCODE = 'D0001';
    END IF;
    -- N20 ("Check parsed body coordinates independently against the same
    -- stored coordinate"): every member of the parsed body against the bound
    -- data, never against Y: the subject frozen at the opening, the bound
    -- issuer at the reserved stream, the reserved ordinal, the decision, the
    -- reserved key and input; commitments as the codec writes them (unpadded
    -- URL base64 of the 32 bytes, wire.go:667-673).
    IF parsed->'subject' IS DISTINCT FROM c#>'{expected,subject}'
       OR parsed->'issuer' IS DISTINCT FROM pg_catalog.jsonb_build_object(
           'authority_epoch', (c#>>'{issuer,issuer_authority_epoch}')::jsonb,
           'authority_stream', res->'stream',
           'incarnation', pg_catalog.jsonb_build_object('lifecycle_epoch', c#>'{issuer,issuer_lifecycle_epoch}',
               'restore_marker', c#>'{issuer,issuer_restore_marker}'),
           'issuer_id', c#>'{issuer,issuer_id}', 'signing_key_id', c#>'{issuer,signing_key_id}')
       OR parsed->'acceptance_ordinal' IS DISTINCT FROM res->'ordinal'
       OR parsed->'status' IS DISTINCT FROM dec->'status'
       OR parsed->'reason' IS DISTINCT FROM dec->'reason'
       OR parsed->'comparison_key_id' IS DISTINCT FROM res->'comparison_key_id'
       OR parsed->>'input_commitment' IS DISTINCT FROM pg_catalog.rtrim(pg_catalog.translate(
           pg_catalog.encode(pg_catalog.decode(res->>'input', 'hex'), 'base64'), '+/', '-_'), '=')
       OR parsed->>'result_commitment' IS DISTINCT FROM pg_catalog.rtrim(pg_catalog.translate(
           pg_catalog.encode(pg_catalog.decode(dec->>'result', 'hex'), 'base64'), '+/', '-_'), '=')
       OR parsed->'causal_result' IS DISTINCT FROM dec->'causal' THEN
        RAISE EXCEPTION 'sync admission denied: finish body not reserved' USING ERRCODE = 'D0001';
    END IF;
    -- N21 (SPEC3:708 "A must match sealed staged preference op"): the
    -- operation row that sync_d_stage sealed, terminal with its receipt
    -- reference itself, under the reserved key and first digest (the
    -- receipt's foreign key, 0001:107). The rest of the sealed stage is the
    -- reserve's R16 in this same transaction, over rows that are immutable or
    -- held (0001:298-324, L4, L5). Else D0003.
    IF NOT EXISTS (
        SELECT FROM @app@.sync_operations AS o
         WHERE o.account_id = account AND o.operation_id = op
           AND o.admission_state = 'terminal' AND o.receipt_ref = op
           AND o.comparison_key_id = res->>'comparison_key_id'
           AND pg_catalog.encode(o.input_commitment, 'hex') = res->>'input'
    ) THEN
        RAISE EXCEPTION 'sync admission finish stage not exact' USING ERRCODE = 'D0003';
    END IF;
    -- N22 (L6, held since the reserve; SPEC3:470 "Then lock the existing
    -- acceptance-counter row FOR UPDATE if present", :708 "previous prefix and
    -- current counter"): the counter, the frontier and the previous member's
    -- link exactly as reserved. The stream's advisory lock and the counter's
    -- row are this transaction's already; no new lock. Else D0002.
    SELECT n.last_accepted INTO accepted_last FROM @app@.sync_acceptance_counter AS n
     WHERE n.account_id = account AND n.issuer_stream = stream_name
     FOR UPDATE;
    counter_found := FOUND;
    IF COALESCE(accepted_last, 0) IS DISTINCT FROM ordinal_n - 1
       OR EXISTS (SELECT FROM @app@.sync_publication_outbox AS p
                   WHERE p.account_id = account AND p.issuer_stream = stream_name
                     AND p.through_ordinal >= ordinal_n) THEN
        RAISE EXCEPTION 'sync admission finish stream contradiction' USING ERRCODE = 'D0002';
    END IF;
    previous := @app@.sync_d_check_prefix(account, op, physical_tx, backend_pid, stream_name, ordinal_n - 1);
    IF previous IS DISTINCT FROM pg_catalog.decode(res->>'previous_prefix', 'hex') THEN
        RAISE EXCEPTION 'sync admission finish stream contradiction' USING ERRCODE = 'D0002';
    END IF;
    -- The writes, each exactly once (SPEC3:708 "Insert corresponding §4 rows
    -- and update/insert counter exactly once").
    -- W1 (SPEC3:480): the ordinary receipt, its columns from O, the bound H at
    -- the reserved stream and ordinal, the reserved key, input and decision,
    -- the body and the raw signature, the reserved settlement, no retirement,
    -- retain_until the greater of the calendar and the elapsed floor in the
    -- session's time zone (the receipts' CHECK is evaluated in that zone).
    INSERT INTO @app@.sync_receipts (account_id, operation_id, original_lifecycle_epoch, original_restore_marker,
        original_capture_epoch, original_installation, original_replica, original_write_lineage, original_sequence,
        issuer_id, issuer_lifecycle_epoch, issuer_restore_marker, authority_stream, issuer_authority_epoch,
        acceptance_ordinal, comparison_key_id, input_commitment, result_commitment, status, reason, causal_result,
        signing_key_id, canonical_body, signed_bytes, settled_at, retired_at, retain_until)
    VALUES (account, op, (original->>'original_lifecycle_epoch')::bigint,
        pg_catalog.decode(original->>'original_restore_marker', 'hex'), (original->>'original_capture_epoch')::bigint,
        original->>'original_installation', original->>'original_replica', original->>'original_write_lineage',
        (original->>'original_sequence')::bigint,
        c#>>'{issuer,issuer_id}', (c#>>'{issuer,issuer_lifecycle_epoch}')::bigint,
        pg_catalog.decode(c#>>'{issuer,issuer_restore_marker}', 'hex'), stream_name, c#>>'{issuer,issuer_authority_epoch}',
        ordinal_n, res->>'comparison_key_id', input, result, dec->>'status', dec->>'reason', causal,
        c#>>'{issuer,signing_key_id}', body, signature, settled, NULL,
        GREATEST(settled + interval '37 days', settled + interval '888 hours'));
    -- W2 (SPEC3:484): the pending outbox member. The wire is the existing body
    -- inside the codec's wrapper with the unpadded URL base64 of the raw
    -- signature (PostgreSQL's line feeds and padding removed), as the
    -- completion trigger rebuilds it; the descriptor of 114 bytes is
    -- [01, 00 ordinary], the reserved previous prefix, the operation, the
    -- first digest and SHA-256 of the wire; the commitment is the prefix.
    wire := pg_catalog.convert_to('{"body":', 'UTF8') || body
        || pg_catalog.convert_to(',"signature":"' ||
           pg_catalog.rtrim(pg_catalog.translate(pg_catalog.encode(signature, 'base64'), E'+/\n', '-_'), '=')
           || '"}', 'UTF8');
    descriptor := pg_catalog.decode('0100' || (res->>'previous_prefix'), 'hex') || op || input || pg_catalog.sha256(wire);
    commitment := pg_catalog.sha256(
        pg_catalog.convert_to('witself.sync.receipt-prefix.v1', 'UTF8') || pg_catalog.decode('00', 'hex')
        || pg_catalog.int8send(pg_catalog.octet_length(pg_catalog.convert_to(account, 'UTF8'))::bigint)
        || pg_catalog.convert_to(account, 'UTF8')
        || pg_catalog.int8send(pg_catalog.octet_length(pg_catalog.convert_to(stream_name, 'UTF8'))::bigint)
        || pg_catalog.convert_to(stream_name, 'UTF8')
        || pg_catalog.int8send(ordinal_n) || descriptor);
    INSERT INTO @app@.sync_publication_outbox (account_id, issuer_stream, through_ordinal, prefix_commitment,
        prefix_members, operation_id, proof_kind, state, witness_proof_ref)
    VALUES (account, stream_name, ordinal_n, commitment, descriptor, op, 'receipt', 'pending', NULL);
    -- W3 (SPEC3:470, :613 "Only finish can insert the initial acceptance
    -- counter"): created at the first ordinal or moved by one, the increment
    -- checked against the bigint maximum. N22 has fixed the counter at the
    -- ordinal less one, so neither guard below is reached (A84); they stay.
    IF counter_found THEN
        IF accepted_last >= 9223372036854775807 THEN
            RAISE EXCEPTION 'sync admission finish counter at maximum' USING ERRCODE = 'D0003';
        END IF;
        UPDATE @app@.sync_acceptance_counter AS n SET last_accepted = n.last_accepted + 1
         WHERE n.account_id = account AND n.issuer_stream = stream_name AND n.last_accepted = ordinal_n - 1;
    ELSE
        INSERT INTO @app@.sync_acceptance_counter (account_id, issuer_stream, last_accepted)
        VALUES (account, stream_name, ordinal_n);
    END IF;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission finish counter gone' USING ERRCODE = 'D0003';
    END IF;
    -- W4: reserved to done by an UPDATE of the exact row; the reservation
    -- stays, the completion trigger reads it (0004:660). The binding's row is
    -- not deleted here: the deferred trigger deletes it at COMMIT (SPEC3:708).
    UPDATE @app@.sync_writer_capabilities AS b
       SET manifest_version = (c || pg_catalog.jsonb_build_object('phase', 'done'))::text
     WHERE b.account_id = account AND b.principal = session_user
       AND b.capability = ('$d/open/' || physical_tx::text || '/' || backend_pid::text)
       AND NOT b.enabled AND b.revoked_generation = 0
       AND (b.manifest_version::jsonb)->>'phase' = 'reserved';
    -- A84: nothing else writes this row inside this call; it stays (A37).
    IF NOT FOUND THEN
        RAISE EXCEPTION 'sync admission capsule gone' USING ERRCODE = 'D0003';
    END IF;
    RETURN;
-- A83: a cast that fails after the guards says the stored binding is broken.
EXCEPTION WHEN data_exception THEN
    RAISE EXCEPTION 'sync admission capsule cast failure' USING ERRCODE = 'D0003';
END
$body$;
$ddl$
    ] LOOP
        EXECUTE pg_catalog.replace(ddl, '@app@', pg_catalog.quote_ident(app));
    END LOOP;
    FOREACH item IN ARRAY ARRAY[
        'sync_d_preflight(text,bytea,text,text,text)',
        'sync_d_require(text,bytea,bigint,integer,text)',
        'sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)',
        'sync_d_context(text,bytea,bigint,integer,text,text)',
        'sync_d_check_prefix(text,bytea,bigint,integer,text,bigint)',
        'sync_d_read(text,bytea,bigint,integer,bytea)',
        'sync_d_verifier(text,bytea,bigint,integer,text,jsonb)',
        'sync_d_observe(text,bytea,bigint,integer,text,text,text)',
        'sync_d_stage(text,bytea,bigint,integer,text,text,jsonb,bytea,bytea,bytea,bytea,jsonb,timestamptz,jsonb)',
        'sync_d_reserve(text,bytea,bigint,integer,text,text,text,jsonb,jsonb,bytea,bytea,jsonb)',
        'sync_d_finish(text,bytea,bigint,integer,text,text,jsonb,jsonb,bytea,bytea,bytea,bytea,timestamptz,bytea,bytea)',
        'sync_d_binding_end_fn()'
    ] LOOP
        ddl := pg_catalog.format('%I.%s', app, item);
        IF owner_name <> current_user THEN
            EXECUTE pg_catalog.format('ALTER FUNCTION %s OWNER TO %I', ddl, owner_name);
        END IF;
        EXECUTE pg_catalog.format('ALTER FUNCTION %s SET search_path TO pg_catalog, %I, pg_temp', ddl, app);
        EXECUTE pg_catalog.format('REVOKE ALL ON FUNCTION %s FROM PUBLIC', ddl);
        function_oid := pg_catalog.to_regprocedure(ddl);
        IF EXISTS (
            SELECT FROM pg_catalog.pg_proc AS p
            JOIN LATERAL pg_catalog.aclexplode(COALESCE(p.proacl, pg_catalog.acldefault('f', p.proowner))) AS acl ON true
             WHERE p.oid = function_oid AND (p.proowner <> owner_oid OR acl.grantee <> owner_oid)
        ) THEN
            RAISE EXCEPTION 'sync admission installation mismatch' USING ERRCODE = 'D0003';
        END IF;
    END LOOP;
    EXECUTE pg_catalog.format($trigger$
        CREATE CONSTRAINT TRIGGER sync_d_binding_end AFTER INSERT ON %1$I.sync_writer_capabilities
        DEFERRABLE INITIALLY DEFERRED FOR EACH ROW
        WHEN (NOT NEW.enabled AND pg_catalog.left(NEW.capability, 8) = '$d/open/')
        EXECUTE FUNCTION %1$I.sync_d_binding_end_fn()
    $trigger$, app);
END
$install$;
-- +goose StatementEnd

-- A79: a stored refusal carries its own issuer locator and coordinate, the
-- seven columns sync_receipts has for its issuer
-- (sync_migrations/0001_sync_schema.sql:84-89 and :96), with the receipts'
-- checks, the receipts' two foreign keys (incarnation, verifier history) and the
-- receipts' uniqueness of the coordinate (:103, :110-113). They stand here as
-- plain statements, after the installation checks above, because this file is
-- what becomes the next sync migration. The table is empty wherever the sync
-- schema is applied: no migrated routine writes it, and every role but its
-- owner may only read it (0003_sync_principals.sql:743-744). On a table that
-- holds a row the first statement fails (NOT NULL without a default) and the
-- whole installation with it; nothing is guessed or backfilled. The columns
-- record what the writer stored, the bound issuer and the reserved coordinate
-- of the binding that wrote the row (the completion trigger compares them);
-- they do not prove what the signed body names (A2).
ALTER TABLE sync_reuse_refusals ADD COLUMN issuer_id text NOT NULL;
ALTER TABLE sync_reuse_refusals ADD COLUMN issuer_lifecycle_epoch bigint NOT NULL CHECK (issuer_lifecycle_epoch BETWEEN 0 AND 9007199254740991);
ALTER TABLE sync_reuse_refusals ADD COLUMN issuer_restore_marker bytea NOT NULL CHECK (octet_length(issuer_restore_marker) = 16);
ALTER TABLE sync_reuse_refusals ADD COLUMN authority_stream text NOT NULL;
ALTER TABLE sync_reuse_refusals ADD COLUMN issuer_authority_epoch text NOT NULL;
ALTER TABLE sync_reuse_refusals ADD COLUMN signing_key_id text NOT NULL;
ALTER TABLE sync_reuse_refusals ADD COLUMN acceptance_ordinal bigint NOT NULL CHECK (acceptance_ordinal >= 0);
ALTER TABLE sync_reuse_refusals ADD CONSTRAINT sync_reuse_refusals_coordinate_key
    UNIQUE (account_id,issuer_id,authority_stream,issuer_authority_epoch,acceptance_ordinal);
ALTER TABLE sync_reuse_refusals ADD CONSTRAINT sync_reuse_refusals_incarnation_fkey
    FOREIGN KEY (account_id,issuer_lifecycle_epoch,issuer_restore_marker)
    REFERENCES sync_incarnations(account_id,lifecycle_epoch,restore_marker);
ALTER TABLE sync_reuse_refusals ADD CONSTRAINT sync_reuse_refusals_verifier_fkey
    FOREIGN KEY (account_id,issuer_id,authority_stream,signing_key_id)
    REFERENCES sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id);

-- +goose Down
-- +goose StatementBegin
DO $down$
BEGIN
    RAISE EXCEPTION 'sync admission downgrade refused' USING ERRCODE = '23514';
END
$down$;
-- +goose StatementEnd
