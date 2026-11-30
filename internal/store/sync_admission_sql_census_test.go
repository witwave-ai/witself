package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// Leaves added by the conjunct census of ruling A33. Each one holds a conjunct
// of the draft that no earlier leaf held; the census table of
// LC-S6D-S0B-BIND1-F3C names the conjunct, its mutant and the leaf.

const syncDCensusPreflightAdditions = "ForeignRealm ForeignAgent UnknownRealm UnknownAgent AccountParameter ForeignCapture NullMode MalformedCapsule OneKeySentinel OtherClassSentinel OtherObjectSentinel OtherBackendSentinel OtherAccountMarkerRow OtherPrincipalMarkerRow OtherMarkerRow EnabledMarkerRow RevokedMarkerRow MarkerRowEpoch CapsuleVersion CapsuleAccount CapsuleMode CapsuleRealm CapsuleAgent CapsulePrincipal CapsuleXid CapsulePid CapsuleCaptureEpoch CapsuleLifecycleEpoch CapsuleRestoreMarker CapsuleManifest CapsuleCommitment"

const syncDCensusRequireAdditions = "OneKeySentinel OtherClassSentinel OtherObjectSentinel OtherBackendSentinel NewOtherAccount NewOtherEpoch NewOtherManifest NewOtherPrincipal MalformedCapsule MissingPhase RepeatableRead"

const syncDCensusCleanupAdditions = "DisabledRightKept CapsuleXid CapsulePid CapsuleAccount CapsulePrincipal OtherMarker MissingPhase"

// syncDCensusPaths lists the role-free leaves the census added (68).
const syncDCensusPaths = `
TestSyncDAdmissionSQL/Bind/Preflight/ForeignRealm
TestSyncDAdmissionSQL/Bind/Preflight/ForeignAgent
TestSyncDAdmissionSQL/Bind/Preflight/UnknownRealm
TestSyncDAdmissionSQL/Bind/Preflight/UnknownAgent
TestSyncDAdmissionSQL/Bind/Preflight/AccountParameter
TestSyncDAdmissionSQL/Bind/Preflight/ForeignCapture
TestSyncDAdmissionSQL/Bind/Preflight/NullMode
TestSyncDAdmissionSQL/Bind/Preflight/MalformedCapsule
TestSyncDAdmissionSQL/Bind/Preflight/OneKeySentinel
TestSyncDAdmissionSQL/Bind/Preflight/OtherClassSentinel
TestSyncDAdmissionSQL/Bind/Preflight/OtherObjectSentinel
TestSyncDAdmissionSQL/Bind/Preflight/OtherBackendSentinel
TestSyncDAdmissionSQL/Bind/Preflight/OtherAccountMarkerRow
TestSyncDAdmissionSQL/Bind/Preflight/OtherPrincipalMarkerRow
TestSyncDAdmissionSQL/Bind/Preflight/OtherMarkerRow
TestSyncDAdmissionSQL/Bind/Preflight/EnabledMarkerRow
TestSyncDAdmissionSQL/Bind/Preflight/RevokedMarkerRow
TestSyncDAdmissionSQL/Bind/Preflight/MarkerRowEpoch
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleVersion
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleAccount
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleMode
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleRealm
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleAgent
TestSyncDAdmissionSQL/Bind/Preflight/CapsulePrincipal
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleXid
TestSyncDAdmissionSQL/Bind/Preflight/CapsulePid
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleCaptureEpoch
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleLifecycleEpoch
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleRestoreMarker
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleManifest
TestSyncDAdmissionSQL/Bind/Preflight/CapsuleCommitment
TestSyncDAdmissionSQL/Bind/Require/OneKeySentinel
TestSyncDAdmissionSQL/Bind/Require/OtherClassSentinel
TestSyncDAdmissionSQL/Bind/Require/OtherObjectSentinel
TestSyncDAdmissionSQL/Bind/Require/OtherBackendSentinel
TestSyncDAdmissionSQL/Bind/Require/NewOtherAccount
TestSyncDAdmissionSQL/Bind/Require/NewOtherEpoch
TestSyncDAdmissionSQL/Bind/Require/NewOtherManifest
TestSyncDAdmissionSQL/Bind/Require/NewOtherPrincipal
TestSyncDAdmissionSQL/Bind/Require/MalformedCapsule
TestSyncDAdmissionSQL/Bind/Require/MissingPhase
TestSyncDAdmissionSQL/Bind/Require/RepeatableRead
TestSyncDAdmissionSQL/Bind/Cleanup/DisabledRightKept
TestSyncDAdmissionSQL/Bind/Cleanup/CapsuleXid
TestSyncDAdmissionSQL/Bind/Cleanup/CapsulePid
TestSyncDAdmissionSQL/Bind/Cleanup/CapsuleAccount
TestSyncDAdmissionSQL/Bind/Cleanup/CapsulePrincipal
TestSyncDAdmissionSQL/Bind/Cleanup/OtherMarker
TestSyncDAdmissionSQL/Bind/Cleanup/MissingPhase
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptOperation
TestSyncDAdmissionSQL/Bind/Closure/InboundOutboxOperation
TestSyncDAdmissionSQL/Bind/Closure/InboundUnknownMode
TestSyncDAdmissionSQL/Bind/Closure/InboundOrdinalOverflow
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalAccount
TestSyncDAdmissionSQL/Bind/Closure/ReuseRefusalOperation
TestSyncDAdmissionSQL/Bind/Closure/ReuseOriginalAccount
TestSyncDAdmissionSQL/Bind/Closure/ReuseOriginalOperation
TestSyncDAdmissionSQL/Bind/Closure/ReuseUnknownBranch
TestSyncDAdmissionSQL/Bind/Closure/SourceMemberOtherBundle
TestSyncDAdmissionSQL/Bind/Closure/SourceCounterOtherEpoch
TestSyncDAdmissionSQL/Bind/Closure/SourceSecondBundleShape
TestSyncDAdmissionSQL/Bind/Closure/SourceBoundAdmissionOperationShape
TestSyncDAdmissionSQL/Bind/Install/RelationElsewhere
TestSyncDAdmissionSQL/Bind/Install/RelationKind
TestSyncDAdmissionSQL/Bind/Install/MissingRoutine
TestSyncDAdmissionSQL/Bind/Install/LedgerView
TestSyncDAdmissionSQL/Bind/Install/InformationSchema
TestSyncDAdmissionSQL/Bind/Install/SystemPrefix
`

// peer seeds a second account, realm and agent in the leaf's transaction.
func (f syncDBindingFixture) peer(site string) syncDBindingFixture {
	f.t.Helper()
	p := f
	p.account, p.realm, p.agent, p.site = f.account+".peer", f.realm+".peer", f.agent+".peer", "peer"
	syncDSeed(f.t, f.tx, site, p.account, p.realm, p.agent, "")
	return p
}

// patchPath sets one nested capsule field of the leaf's control rows.
func (f syncDBindingFixture) patchPath(failure, path, value string) {
	f.t.Helper()
	f.exec(failure, `UPDATE sync_writer_capabilities SET manifest_version=jsonb_set(manifest_version::jsonb,$2::text[],$3::jsonb)::text
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account, path, value)
}

// marker is the control-row capability of the leaf's transaction.
func (f syncDBindingFixture) marker() string {
	return fmt.Sprintf("$d/open/%d/%d", f.xid, f.pid)
}

// sentinelVariant takes an advisory lock that differs from the binding
// sentinel (130984, pid) in exactly one lock column. It returns a release
// function for the lock another backend holds.
func (f syncDBindingFixture) sentinelVariant(name string) func() {
	f.t.Helper()
	switch name {
	case "OneKeySentinel":
		f.exec("one-key sentinel lock failed", "SELECT pg_advisory_xact_lock((130984::bigint << 32) | pg_backend_pid())")
	case "OtherClassSentinel":
		f.exec("other class sentinel lock failed", "SELECT pg_advisory_xact_lock(130985, pg_backend_pid())")
	case "OtherObjectSentinel":
		f.exec("other object sentinel lock failed", "SELECT pg_advisory_xact_lock(130984, pg_backend_pid()+1)")
	case "OtherBackendSentinel":
		ctx := context.Background()
		conn, err := f.db.Conn(ctx)
		syncDAssert(f.t, err == nil, "other backend sentinel connection unavailable")
		tx, err := conn.BeginTx(ctx, nil)
		syncDAssert(f.t, err == nil, "other backend sentinel transaction did not begin")
		var other int
		syncDAssert(f.t, tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&other) == nil && other != f.pid,
			"other backend sentinel shares the transaction backend")
		_, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(130984, $1::integer)", f.pid)
		syncDAssert(f.t, err == nil, "other backend could not take the sentinel of the transaction backend")
		return func() {
			_ = tx.Rollback()
			_ = conn.Close()
		}
	}
	return func() {}
}

func syncDCensusPreflight(f syncDBindingFixture, name string) bool {
	ctx := context.Background()
	healthy := func(failure string) {
		var count int
		syncDAssert(f.t, f.preflight(syncDOp, "inbound").Scan(&count) == nil && count == 1, failure)
	}
	denied := func(g syncDBindingFixture, mode, failure string) {
		g.statement(func() *sql.Row { return g.preflight(syncDOp, mode) }, "D0001", failure)
	}
	g := f
	switch name {
	case "ForeignRealm":
		peer := f.peer("foreign realm peer fixture")
		g.realm, g.agent = peer.realm, peer.agent
		denied(g, "inbound", "realm and agent of another account did not return D0001")
	case "ForeignAgent":
		f.exec("foreign agent fixture could not suspend the realm writer guard", "ALTER TABLE realms DISABLE TRIGGER sync_writer_guard")
		f.exec("foreign agent fixture could not suspend the realm writer touch", "ALTER TABLE realms DISABLE TRIGGER sync_writer_touch")
		f.exec("foreign agent fixture could not suspend the agent writer guard", "ALTER TABLE agents DISABLE TRIGGER sync_writer_guard")
		f.exec("foreign agent fixture could not suspend the agent writer touch", "ALTER TABLE agents DISABLE TRIGGER sync_writer_touch")
		f.exec("foreign agent fixture second realm insert failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".second", f.account)
		f.exec("foreign agent fixture second agent insert failed", "INSERT INTO agents (id,realm_id,name) VALUES ($1,$2,$1)", f.agent+".second", f.realm+".second")
		g.agent = f.agent + ".second"
		denied(g, "inbound", "agent of another realm of the account did not return D0001")
	case "UnknownRealm":
		g.realm = f.realm + ".absent"
		denied(g, "inbound", "unknown realm beside a live agent did not return D0001")
	case "UnknownAgent":
		g.agent = f.agent + ".absent"
		denied(g, "inbound", "unknown agent in a live realm did not return D0001")
	case "AccountParameter":
		g.account = f.account + ".absent"
		denied(g, "inbound", "unknown account with a live realm and agent did not return D0001")
	case "ForeignCapture":
		f.peer("foreign capture peer fixture")
		f.exec("foreign capture fixture could not change the live commitment",
			"UPDATE sync_capture SET coverage_manifest_commitment=decode(repeat('99',32),'hex') WHERE account_id=$1", f.account)
		denied(f, "inbound", "capture state of another account satisfied preflight instead of returning D0001")
	case "NullMode":
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(ctx, "SELECT count(*) FROM sync_d_preflight($1,decode($2,'hex'),NULL,$3,$4)", f.account, syncDOp, f.realm, f.agent)
		}, "D0001", "null preflight mode did not return D0001")
	case "MalformedCapsule":
		f.bind("inbound")
		f.exec("malformed capsule fixture could not replace the capsule",
			"UPDATE sync_writer_capabilities SET manifest_version='not json' WHERE account_id=$1 AND capability LIKE '$d/open/%'", f.account)
		denied(f, "inbound", "malformed preflight capsule did not return D0001")
	case "OneKeySentinel", "OtherClassSentinel", "OtherObjectSentinel", "OtherBackendSentinel":
		f.physical()
		release := f.sentinelVariant(name)
		defer release()
		healthy(map[string]string{
			"OneKeySentinel":       "preflight beside a one-key lock on the sentinel class did not return one row",
			"OtherClassSentinel":   "preflight beside a two-key lock of another class did not return one row",
			"OtherObjectSentinel":  "preflight beside a sentinel-class lock on another object did not return one row",
			"OtherBackendSentinel": "preflight while another backend holds this backend's sentinel did not return one row",
		}[name])
	case "OtherAccountMarkerRow", "OtherPrincipalMarkerRow", "OtherMarkerRow":
		// The bound row is made ineligible; a copy that differs only in the
		// named key column is eligible in every other respect.
		f.bind("inbound")
		account, principal, capability := f.account, "", f.marker()
		switch name {
		case "OtherAccountMarkerRow":
			account = f.peer("other account marker peer fixture").account
		case "OtherPrincipalMarkerRow":
			principal = "fixture-other"
		case "OtherMarkerRow":
			capability = "$d/open/decoy"
		}
		f.exec("marker row copy insert failed", `INSERT INTO sync_writer_capabilities
			(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			SELECT $3,coalesce(nullif($4::text,''),principal),$5,manifest_version,revoked_generation,enabled,capture_epoch
			FROM sync_writer_capabilities WHERE account_id=$1 AND principal=session_user AND capability=$2`,
			f.account, f.marker(), account, principal, capability)
		f.exec("bound marker row could not be made ineligible", `UPDATE sync_writer_capabilities
			SET manifest_version=(manifest_version::jsonb || '{"v":2}')::text
			WHERE account_id=$1 AND principal=session_user AND capability=$2`, f.account, f.marker())
		denied(f, "inbound", map[string]string{
			"OtherAccountMarkerRow":   "control row of another account satisfied preflight instead of returning D0001",
			"OtherPrincipalMarkerRow": "control row of another principal satisfied preflight instead of returning D0001",
			"OtherMarkerRow":          "control row of another marker satisfied preflight instead of returning D0001",
		}[name])
	case "EnabledMarkerRow", "RevokedMarkerRow", "MarkerRowEpoch":
		f.bind("inbound")
		set := map[string]string{"EnabledMarkerRow": "enabled=true", "RevokedMarkerRow": "revoked_generation=1", "MarkerRowEpoch": "capture_epoch=2"}[name]
		f.exec("bound marker row column could not be changed", "UPDATE sync_writer_capabilities SET "+set+
			" WHERE account_id=$1 AND principal=session_user AND capability=$2", f.account, f.marker())
		denied(f, "inbound", map[string]string{
			"EnabledMarkerRow": "enabled control row satisfied preflight instead of returning D0001",
			"RevokedMarkerRow": "revoked control row satisfied preflight instead of returning D0001",
			"MarkerRowEpoch":   "control row at another capture epoch satisfied preflight instead of returning D0001",
		}[name])
	case "CapsuleMode":
		f.bind("inbound")
		denied(f, "source", "source preflight on an inbound binding did not return D0001")
	case "CapsuleVersion", "CapsuleAccount", "CapsuleRealm", "CapsuleAgent", "CapsulePrincipal", "CapsuleXid", "CapsulePid":
		f.bind("inbound")
		patch := map[string]string{
			"CapsuleVersion": `{"v":2}`, "CapsuleAccount": `{"account":"fixture.other"}`,
			"CapsuleRealm": `{"realm":"fixture.other.realm"}`, "CapsuleAgent": `{"agent":"fixture.other.agent"}`,
			"CapsulePrincipal": `{"principal":"fixture-other"}`, "CapsuleXid": `{"xid":"1"}`,
			"CapsulePid": fmt.Sprintf(`{"pid":%d}`, f.pid+1),
		}[name]
		f.patch("capsule key patch failed", patch)
		denied(f, "inbound", "preflight accepted a capsule whose "+strings.ToLower(strings.TrimPrefix(name, "Capsule"))+" differs instead of returning D0001")
	case "CapsuleCaptureEpoch", "CapsuleLifecycleEpoch", "CapsuleRestoreMarker", "CapsuleManifest", "CapsuleCommitment":
		f.bind("inbound")
		fence := map[string][2]string{
			"CapsuleCaptureEpoch":   {"{fence,capture_epoch}", `"2"`},
			"CapsuleLifecycleEpoch": {"{fence,lifecycle_epoch}", `"1"`},
			"CapsuleRestoreMarker":  {"{fence,restore_marker}", `"` + strings.Repeat("55", 16) + `"`},
			"CapsuleManifest":       {"{fence,manifest}", `"fixture-alternate"`},
			"CapsuleCommitment":     {"{fence,commitment}", `"` + strings.Repeat("99", 32) + `"`},
		}[name]
		f.patchPath("capsule fence patch failed", fence[0], fence[1])
		denied(f, "inbound", "preflight accepted a capsule fence whose "+strings.ToLower(strings.TrimPrefix(name, "Capsule"))+" differs instead of returning D0001")
	default:
		return false
	}
	return true
}

func syncDCensusRequire(f syncDBindingFixture, name string) bool {
	const inspect, fresh = "preferences.d.inspect", "preferences.d.new"
	denied := func(g syncDBindingFixture, need, failure string) {
		g.statement(func() *sql.Row { return g.required(syncDOp, g.xid, g.pid, need) }, "D0001", failure)
	}
	switch name {
	case "OneKeySentinel", "OtherClassSentinel", "OtherObjectSentinel", "OtherBackendSentinel":
		// The control row exists, but only a lock that differs from the
		// sentinel in one column is held.
		f.physical()
		release := f.sentinelVariant(name)
		defer release()
		f.insertControl("inbound", syncDOp, nil, "", "{}")
		denied(f, inspect, map[string]string{
			"OneKeySentinel":       "require with a one-key lock on the sentinel class did not return D0001",
			"OtherClassSentinel":   "require with a two-key lock of another class did not return D0001",
			"OtherObjectSentinel":  "require with a sentinel-class lock on another object did not return D0001",
			"OtherBackendSentinel": "require while only another backend holds the sentinel did not return D0001",
		}[name])
	case "NewOtherAccount":
		f.bind("inbound")
		f.capability(fresh)
		f.peer("new right peer fixture")
		denied(f, fresh, "new right held only by another account did not return D0001")
	case "NewOtherEpoch", "NewOtherManifest":
		f.bind("inbound")
		set := map[string]string{"NewOtherEpoch": "capture_epoch=2", "NewOtherManifest": "manifest_version='fixture-alternate'"}[name]
		f.exec("new right fence fixture could not move the right", "UPDATE sync_writer_capabilities SET "+set+
			" WHERE account_id=$1 AND principal=session_user AND capability=$2", f.account, fresh)
		denied(f, fresh, map[string]string{
			"NewOtherEpoch":    "new right at another capture epoch did not return D0001",
			"NewOtherManifest": "new right on another manifest did not return D0001",
		}[name])
	case "NewOtherPrincipal":
		f.bind("inbound")
		f.capability(fresh)
		f.exec("new right of another principal insert failed", `INSERT INTO sync_writer_capabilities
			(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			VALUES ($1,'fixture-other',$2,$3,0,true,1)`, f.account, fresh, syncDManifest)
		denied(f, fresh, "new right held only by another principal did not return D0001")
	case "MalformedCapsule":
		f.bind("inbound")
		f.exec("malformed require capsule fixture could not replace the capsule",
			"UPDATE sync_writer_capabilities SET manifest_version='not json' WHERE account_id=$1 AND capability LIKE '$d/open/%'", f.account)
		denied(f, inspect, "malformed require capsule did not return D0001")
	case "MissingPhase":
		f.bind("inbound")
		f.exec("missing phase fixture could not remove the phase", `UPDATE sync_writer_capabilities
			SET manifest_version=(manifest_version::jsonb - 'phase')::text WHERE account_id=$1 AND capability LIKE '$d/open/%'`, f.account)
		f.statement(func() *sql.Row { return f.required(syncDOp, f.xid, f.pid, inspect) }, "D0003", "capsule without a phase did not return D0003")
	case "RepeatableRead":
		ctx := context.Background()
		conn, err := f.db.Conn(ctx)
		syncDAssert(f.t, err == nil, "repeatable read connection unavailable")
		defer func() { _ = conn.Close() }()
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
		syncDAssert(f.t, err == nil, "repeatable read transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		g := syncDBindingFixture{t: f.t, tx: tx, db: f.db, account: f.account + ".rr", realm: f.realm + ".rr", agent: f.agent + ".rr", site: "repeatable read"}
		syncDSeed(f.t, tx, "repeatable read fixture", g.account, g.realm, g.agent, "")
		g.bind("inbound")
		denied(g, inspect, "require under repeatable read did not return D0001")
	default:
		return false
	}
	return true
}

func syncDCensusCleanup(f syncDBindingFixture, name string) bool {
	ctx := context.Background()
	switch name {
	case "DisabledRightKept":
		f.bind("inbound")
		f.capability("preferences.d.reuse")
		syncDAssert(f.t, f.tx.Commit() == nil, "binding commit beside a disabled right failed")
		var kept bool
		err := f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM sync_writer_capabilities WHERE account_id=$1
			AND principal=session_user AND capability='preferences.d.reuse' AND NOT enabled)`, f.account).Scan(&kept)
		syncDAssert(f.t, err == nil, "disabled right lookup after the binding commit failed")
		syncDAssert(f.t, kept, "binding cleanup removed a disabled ordinary right")
		return true
	case "CapsuleXid", "CapsulePid", "CapsuleAccount", "CapsulePrincipal", "OtherMarker":
		f.physical()
		f.exec("census binding sentinel lock failed", "SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
		marker, override := "", map[string]string{
			"CapsuleXid": `{"xid":"1"}`, "CapsulePid": fmt.Sprintf(`{"pid":%d}`, f.pid+1),
			"CapsuleAccount": `{"account":"fixture.other"}`, "CapsulePrincipal": `{"principal":"fixture-other"}`,
			"OtherMarker": "{}",
		}[name]
		if name == "OtherMarker" {
			marker = fmt.Sprintf("$d/open/%d/%d", f.xid+1, f.pid)
		}
		f.insertControl("inbound", syncDOp, nil, marker, override)
	case "MissingPhase":
		f.bind("inbound")
		f.exec("missing phase commit fixture could not remove the phase", `UPDATE sync_writer_capabilities
			SET manifest_version=(manifest_version::jsonb - 'phase')::text WHERE account_id=$1 AND capability LIKE '$d/open/%'`, f.account)
	default:
		return false
	}
	syncDAssert(f.t, syncTestSQLState(f.tx.Commit()) == "D0003", map[string]string{
		"CapsuleXid":       "control row whose capsule names another transaction committed instead of returning D0003",
		"CapsulePid":       "control row whose capsule names another backend committed instead of returning D0003",
		"CapsuleAccount":   "control row whose capsule names another account committed instead of returning D0003",
		"CapsulePrincipal": "control row whose capsule names another principal committed instead of returning D0003",
		"OtherMarker":      "control row under another marker committed instead of returning D0003",
		"MissingPhase":     "control row without a phase committed instead of returning D0003",
	}[name])
	return true
}
