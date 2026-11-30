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
-- This piece installs only preflight, require and the completion trigger.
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
    mutable_keys text[] := ARRAY['phase', 'observed', 'history', 'staged', 'reservation'];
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
                   AND pg_catalog.encode(e.conflicting_commitment, 'hex') = member_digest;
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
$ddl$
    ] LOOP
        EXECUTE pg_catalog.replace(ddl, '@app@', pg_catalog.quote_ident(app));
    END LOOP;
    FOREACH item IN ARRAY ARRAY[
        'sync_d_preflight(text,bytea,text,text,text)',
        'sync_d_require(text,bytea,bigint,integer,text)',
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

-- +goose Down
-- +goose StatementBegin
DO $down$
BEGIN
    RAISE EXCEPTION 'sync admission downgrade refused' USING ERRCODE = '23514';
END
$down$;
-- +goose StatementEnd
