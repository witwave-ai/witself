package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"time"
)

const (
	syncDOpenSubmitted = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	syncDOpenTarget    = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	syncDOpenStatement = "SELECT * FROM sync_d_open($1,decode($2,'hex'),$3,$4,$5,$6::jsonb,$7::jsonb,$8::jsonb)"
)

type syncDOpenObject map[string]any

type syncDOpenInput struct {
	account, realm, agent, op, mode string
	incoming, expected, issuer      syncDOpenObject
}

func newSyncDOpenInput(account, realm, agent, op, mode string) syncDOpenInput {
	actor := syncDOpenObject{
		"principal_kind": "agent", "principal_id": agent, "agent_id": agent, "access_profile": "full",
		"policy_revision_id": "fixture-policy", "enrollment_generation_id": "fixture-enrollment", "grant_id": "fixture-grant",
	}
	in := syncDOpenInput{
		account: account, realm: realm, agent: agent, op: op, mode: mode,
		incoming: syncDOpenObject{
			"original_lifecycle_epoch": "0", "original_restore_marker": syncDMarker, "original_capture_epoch": "1",
			"original_installation": "installation", "original_replica": "replica", "original_write_lineage": "lineage",
			"original_sequence": "9",
		},
	}
	if mode == "source" {
		in.expected = syncDOpenObject{"kind": "preferences.put", "actor": actor, "target_generation": syncDOpenTarget}
		in.incoming["original_sequence"] = "0"
		return in
	}
	in.expected = syncDOpenObject{
		"subject": syncDOpenObject{
			"envelope_version": 1, "protocol_version": 1, "schema_version": 1, "family": "preferences", "kind": "preferences.put",
			"context": syncDOpenObject{
				"account_id": account, "realm_id": realm, "agent_id": agent, "operation_id": op, "capture_epoch": "1",
				"incarnation": syncDOpenObject{"lifecycle_epoch": "0", "restore_marker": syncDMarker},
				"origin": syncDOpenObject{
					"installation_id": "installation", "replica_id": "replica",
					"write_lineage_id": "lineage", "origin_sequence": "9",
				},
				"actor": actor,
				"actions": []syncDOpenObject{{
					"action_id": op, "kind": "preferences.put", "occurred_at": "2026-01-01T00:00:00.000000000Z",
				}},
			},
		},
		"basis": syncDOpenObject{
			"object_generation": syncDOpenSubmitted, "prior": syncDOpenObject{"kind": "absent"}, "dependencies": []any{},
		},
		"submitted_generation": syncDOpenSubmitted, "target_generation": syncDOpenTarget,
	}
	in.issuer = syncDOpenObject{
		"issuer_id": "fixture-issuer", "issuer_lifecycle_epoch": "0", "issuer_restore_marker": syncDMarker,
		"authority_stream": "fixture-stream", "issuer_authority_epoch": `{"epoch":"0","scope":"account"}`,
		"signing_key_id": "fixture-key",
	}
	return in
}

func (in syncDOpenInput) subject() syncDOpenObject {
	return in.expected["subject"].(syncDOpenObject)
}

func (in syncDOpenInput) subjectContext() syncDOpenObject {
	return in.subject()["context"].(syncDOpenObject)
}

func (in syncDOpenInput) action() syncDOpenObject {
	return in.subjectContext()["actions"].([]syncDOpenObject)[0]
}

func (in syncDOpenInput) actor() syncDOpenObject {
	if in.mode == "source" {
		return in.expected["actor"].(syncDOpenObject)
	}
	return in.subjectContext()["actor"].(syncDOpenObject)
}

func (in syncDOpenInput) args() []any {
	var incoming, expected, issuer any
	if in.incoming != nil {
		incoming = in.incoming
	}
	if in.expected != nil {
		expected = in.expected
	}
	if in.issuer != nil {
		issuer = in.issuer
	}
	return []any{in.account, in.op, in.mode, in.realm, in.agent, incoming, expected, issuer}
}

func (in syncDOpenInput) sequence(value string) {
	in.incoming["original_sequence"] = value
	if in.mode == "inbound" {
		in.subjectContext()["origin"].(syncDOpenObject)["origin_sequence"] = value
	}
}

func (f syncDBindingFixture) openInput(mode string) syncDOpenInput {
	return newSyncDOpenInput(f.account, f.realm, f.agent, syncDOp, mode)
}

type syncDOpenResult struct {
	xid         int64
	pid         int
	disposition string
	original    sql.NullString
	candidate   sql.NullInt64
}

func scanSyncDOpen(ctx context.Context, tx *sql.Tx, args []any) (syncDOpenResult, error) {
	var result syncDOpenResult
	rows, err := tx.QueryContext(ctx, syncDOpenStatement, args...)
	if err != nil {
		return result, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return result, err
		}
		return result, sql.ErrNoRows
	}
	if err := rows.Scan(&result.xid, &result.pid, &result.disposition, &result.original, &result.candidate); err != nil {
		return result, err
	}
	if rows.Next() {
		return result, errors.New("more than one opening row")
	}
	return result, rows.Err()
}

func (f syncDBindingFixture) openAccepted(in syncDOpenInput, site string) syncDOpenResult {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := scanSyncDOpen(ctx, f.tx, in.args())
	syncDAssert(f.t, err == nil, site+": open did not return one row")
	f.openHeader(got, site)
	f.controlCount(1, site+": open did not leave one disabled control row")
	return got
}

func (f syncDBindingFixture) openHeader(got syncDOpenResult, site string) {
	f.t.Helper()
	var xid int64
	var pid int
	err := f.tx.QueryRowContext(context.Background(),
		"SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&xid, &pid)
	syncDAssert(f.t, err == nil && xid == got.xid && pid == got.pid, site+": open returned a different physical header")
}

func (f syncDBindingFixture) openRefused(in syncDOpenInput, state, site string) {
	f.t.Helper()
	f.openRefusedArgs(in.args(), state, site)
}

func (f syncDBindingFixture) openRefusedArgs(args []any, state, site string) {
	f.t.Helper()
	f.exec(site+": open refusal savepoint failed", "SAVEPOINT sync_d_open_probe")
	f.openRejectedTopLevel(args, state, site)
	f.exec(site+": open refusal savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_open_probe")
	f.exec(site+": open refusal savepoint release failed", "RELEASE SAVEPOINT sync_d_open_probe")
}

func (f syncDBindingFixture) openRejectedTopLevel(args []any, state, site string) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	got, err := scanSyncDOpen(ctx, f.tx, args)
	syncDAssert(f.t, syncTestSQLState(err) == state && got == (syncDOpenResult{}),
		site+": open returned a projection or unexpected SQLSTATE")
}

func (f syncDBindingFixture) openCapsule(in syncDOpenInput, got syncDOpenResult, site string) syncDOpenObject {
	f.t.Helper()
	need := "preferences.d.inspect"
	if in.mode == "source" {
		need = "preferences.d.source"
	}
	var raw []byte
	err := f.required(in.op, got.xid, got.pid, need).Scan(&raw)
	syncDAssert(f.t, err == nil, site+": require did not return the opened capsule")
	var capsule syncDOpenObject
	syncDAssert(f.t, json.Unmarshal(raw, &capsule) == nil && capsule != nil, site+": opened capsule was unavailable")
	return capsule
}

func (f syncDBindingFixture) assertOpenProjection(got syncDOpenResult, disposition string, origin syncDOpenObject, candidate int64, site string) {
	f.t.Helper()
	wantCandidate := sql.NullInt64{}
	if candidate != 0 {
		wantCandidate = sql.NullInt64{Int64: candidate, Valid: true}
	}
	syncDAssert(f.t, got.disposition == disposition && got.candidate == wantCandidate,
		site+": opening disposition or candidate differs")
	if origin == nil {
		syncDAssert(f.t, !got.original.Valid, site+": opening disclosed an unwanted origin")
		return
	}
	var decoded syncDOpenObject
	syncDAssert(f.t, got.original.Valid && json.Unmarshal([]byte(got.original.String), &decoded) == nil && reflect.DeepEqual(decoded, origin),
		site+": opening did not return the exact narrow retained origin")
}

func syncDOpenJSONEqual(a, b any) bool {
	left, err := json.Marshal(a)
	if err != nil {
		return false
	}
	right, err := json.Marshal(b)
	return err == nil && string(left) == string(right)
}

func (f syncDBindingFixture) assertOpenCapsule(in syncDOpenInput, got syncDOpenResult, collision bool, site string) {
	f.t.Helper()
	capsule := f.openCapsule(in, got, site)
	var principal, manifest string
	var commitment []byte
	var enabled bool
	var revoked, capture int
	err := f.tx.QueryRowContext(context.Background(), `SELECT session_user, w.enabled,w.revoked_generation,w.capture_epoch,
		c.coverage_manifest_version,c.coverage_manifest_commitment
		FROM sync_writer_capabilities AS w JOIN sync_capture AS c USING(account_id)
		WHERE w.account_id=$1 AND w.principal=session_user AND w.capability=$2`, in.account,
		fmt.Sprintf("$d/open/%d/%d", got.xid, got.pid)).Scan(&principal, &enabled, &revoked, &capture, &manifest, &commitment)
	syncDAssert(f.t, err == nil && !enabled && revoked == 0 && capture == 1, site+": opening did not write the exact scoped control row")
	fence := syncDOpenObject{
		"capture_epoch": "1", "lifecycle_epoch": "0", "restore_marker": syncDMarker,
		"manifest": manifest, "commitment": fmt.Sprintf("%x", commitment),
	}
	effective := make(syncDOpenObject, len(in.incoming))
	for key, value := range in.incoming {
		effective[key] = value
	}
	var candidate, issuer, original any
	if got.candidate.Valid {
		candidate = fmt.Sprint(got.candidate.Int64)
		effective["original_sequence"] = candidate
	}
	if in.issuer != nil {
		issuer = in.issuer
	}
	if got.original.Valid {
		syncDAssert(f.t, json.Unmarshal([]byte(got.original.String), &original) == nil, site+": returned retained origin is not JSON")
	}
	want := syncDOpenObject{
		"v": 1, "xid": fmt.Sprint(got.xid), "pid": got.pid, "principal": principal,
		"mode": in.mode, "account": in.account, "op": in.op, "realm": in.realm, "agent": in.agent,
		"fence": fence, "incoming": in.incoming, "expected": in.expected, "issuer": issuer,
		"effective": effective, "collision": collision, "disposition": got.disposition, "original": original,
		"candidate": candidate, "phase": "initial",
	}
	for _, key := range syncDOpenCapsuleKeys {
		_, present := capsule[key]
		syncDAssert(f.t, present && syncDOpenJSONEqual(capsule[key], want[key]), syncDOpenCapsuleFatal[key])
	}
	syncDAssert(f.t, len(capsule) == len(want), site+": opened capsule key count differs")
}
