package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
)

// Leaves added by ruling A40 (LC-S6D-S0B-BIND1-F4C). The census of A33
// enumerated the draft's conjuncts. These leaves hold the elements it did not
// enumerate: each member of the installer's two predecessor lists, the
// leading-dollar boundary of the schema name, each immutable and each mutable
// key of the capsule at commit, sync_d_require at phase done, and a healthy
// binding beside a disabled ordinary right that every lookup reads first. The
// census table of LC-S6D-S0B-BIND1-F4C names each element, its mutant and the
// leaf.

// syncDElementPaths lists the role-free leaves A40 added (58).
const syncDElementPaths = `
TestSyncDAdmissionSQL/Bind/Install/SchemaLeadingDollar
TestSyncDAdmissionSQL/Bind/Install/EachRelation/accounts
TestSyncDAdmissionSQL/Bind/Install/EachRelation/realms
TestSyncDAdmissionSQL/Bind/Install/EachRelation/agents
TestSyncDAdmissionSQL/Bind/Install/EachRelation/agent_dashboard_preferences
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_incarnations
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_operations
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_operation_payloads
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_verifier_history
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_receipts
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_reuse_refusals
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_capture
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_writer_capabilities
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_tx_admissions
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_tx_touches
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_finalized_counter
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_bundles
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_bundle_operations
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_publication_outbox
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_acceptance_counter
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_resource_budgets
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_resource_reservations
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_deletion_knowledge
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_retained_evidence
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_evidence_pins
TestSyncDAdmissionSQL/Bind/Install/EachRelation/sync_payload_retirements
TestSyncDAdmissionSQL/Bind/Install/EachRoutine/capture_lock_key
TestSyncDAdmissionSQL/Bind/Install/EachRoutine/sync_admit
TestSyncDAdmissionSQL/Bind/Install/EachRoutine/sync_touch
TestSyncDAdmissionSQL/Bind/Install/EachRoutine/sync_seal
TestSyncDAdmissionSQL/Bind/Install/EachRoutine/sync_finalize
TestSyncDAdmissionSQL/Bind/Install/EachRoutine/witself_sync_writer_guard
TestSyncDAdmissionSQL/Bind/Install/EachRoutine/witself_sync_check_coverage
TestSyncDAdmissionSQL/Bind/Phase/DoneRequire
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedV
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedAccount
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedXid
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedPid
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedPrincipal
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedMode
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedOp
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedRealm
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedAgent
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedFence
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedIncoming
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedExpected
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedEffective
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedCollision
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedIssuer
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedDisposition
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedCandidate
TestSyncDAdmissionSQL/Bind/Cleanup/TamperedOriginal
TestSyncDAdmissionSQL/Bind/Cleanup/MutablePhase
TestSyncDAdmissionSQL/Bind/Cleanup/MutableObserved
TestSyncDAdmissionSQL/Bind/Cleanup/MutableHistory
TestSyncDAdmissionSQL/Bind/Cleanup/MutableStaged
TestSyncDAdmissionSQL/Bind/Cleanup/MutableReservation
TestSyncDAdmissionSQL/Bind/Cleanup/DisabledRightFirst
`

// syncDInstallElement is one member of an installer list: the leaf name, the
// list item as the draft spells it, and the leaf's own setup and refusal texts.
type syncDInstallElement struct {
	leaf, item, setup, refusal string
}

// syncDInstallRelations holds the installer's required relations (sql:53-61),
// in the draft's order.
var syncDInstallRelations = []syncDInstallElement{
	{"accounts", "accounts", "binding installation unlogged accounts setup failed", "binding installation accepted an unlogged accounts relation"},
	{"realms", "realms", "binding installation unlogged realms setup failed", "binding installation accepted an unlogged realms relation"},
	{"agents", "agents", "binding installation unlogged agents setup failed", "binding installation accepted an unlogged agents relation"},
	{"agent_dashboard_preferences", "agent_dashboard_preferences", "binding installation unlogged agent_dashboard_preferences setup failed", "binding installation accepted an unlogged agent_dashboard_preferences relation"},
	{"sync_incarnations", "sync_incarnations", "binding installation unlogged sync_incarnations setup failed", "binding installation accepted an unlogged sync_incarnations relation"},
	{"sync_operations", "sync_operations", "binding installation unlogged sync_operations setup failed", "binding installation accepted an unlogged sync_operations relation"},
	{"sync_operation_payloads", "sync_operation_payloads", "binding installation unlogged sync_operation_payloads setup failed", "binding installation accepted an unlogged sync_operation_payloads relation"},
	{"sync_verifier_history", "sync_verifier_history", "binding installation unlogged sync_verifier_history setup failed", "binding installation accepted an unlogged sync_verifier_history relation"},
	{"sync_receipts", "sync_receipts", "binding installation unlogged sync_receipts setup failed", "binding installation accepted an unlogged sync_receipts relation"},
	{"sync_reuse_refusals", "sync_reuse_refusals", "binding installation unlogged sync_reuse_refusals setup failed", "binding installation accepted an unlogged sync_reuse_refusals relation"},
	{"sync_capture", "sync_capture", "binding installation unlogged sync_capture setup failed", "binding installation accepted an unlogged sync_capture relation"},
	{"sync_writer_capabilities", "sync_writer_capabilities", "binding installation unlogged sync_writer_capabilities setup failed", "binding installation accepted an unlogged sync_writer_capabilities relation"},
	{"sync_tx_admissions", "sync_tx_admissions", "binding installation unlogged sync_tx_admissions setup failed", "binding installation accepted an unlogged sync_tx_admissions relation"},
	{"sync_tx_touches", "sync_tx_touches", "binding installation unlogged sync_tx_touches setup failed", "binding installation accepted an unlogged sync_tx_touches relation"},
	{"sync_finalized_counter", "sync_finalized_counter", "binding installation unlogged sync_finalized_counter setup failed", "binding installation accepted an unlogged sync_finalized_counter relation"},
	{"sync_bundles", "sync_bundles", "binding installation unlogged sync_bundles setup failed", "binding installation accepted an unlogged sync_bundles relation"},
	{"sync_bundle_operations", "sync_bundle_operations", "binding installation unlogged sync_bundle_operations setup failed", "binding installation accepted an unlogged sync_bundle_operations relation"},
	{"sync_publication_outbox", "sync_publication_outbox", "binding installation unlogged sync_publication_outbox setup failed", "binding installation accepted an unlogged sync_publication_outbox relation"},
	{"sync_acceptance_counter", "sync_acceptance_counter", "binding installation unlogged sync_acceptance_counter setup failed", "binding installation accepted an unlogged sync_acceptance_counter relation"},
	{"sync_resource_budgets", "sync_resource_budgets", "binding installation unlogged sync_resource_budgets setup failed", "binding installation accepted an unlogged sync_resource_budgets relation"},
	{"sync_resource_reservations", "sync_resource_reservations", "binding installation unlogged sync_resource_reservations setup failed", "binding installation accepted an unlogged sync_resource_reservations relation"},
	{"sync_deletion_knowledge", "sync_deletion_knowledge", "binding installation unlogged sync_deletion_knowledge setup failed", "binding installation accepted an unlogged sync_deletion_knowledge relation"},
	{"sync_retained_evidence", "sync_retained_evidence", "binding installation unlogged sync_retained_evidence setup failed", "binding installation accepted an unlogged sync_retained_evidence relation"},
	{"sync_evidence_pins", "sync_evidence_pins", "binding installation unlogged sync_evidence_pins setup failed", "binding installation accepted an unlogged sync_evidence_pins relation"},
	{"sync_payload_retirements", "sync_payload_retirements", "binding installation unlogged sync_payload_retirements setup failed", "binding installation accepted an unlogged sync_payload_retirements relation"},
}

// syncDInstallRoutines holds the installer's required predecessor routines
// (sql:71-75), in the draft's order.
var syncDInstallRoutines = []syncDInstallElement{
	{"capture_lock_key", "capture_lock_key(text)", "binding installation renamed capture_lock_key setup failed", "binding installation accepted a missing capture_lock_key routine"},
	{"sync_admit", "sync_admit(text,text,text)", "binding installation renamed sync_admit setup failed", "binding installation accepted a missing sync_admit routine"},
	{"sync_touch", "sync_touch(text,bigint,text,text,jsonb,jsonb,bytea,bytea,bytea)", "binding installation renamed sync_touch setup failed", "binding installation accepted a missing sync_touch routine"},
	{"sync_seal", "sync_seal(text,bigint,bytea)", "binding installation renamed sync_seal setup failed", "binding installation accepted a missing sync_seal routine"},
	{"sync_finalize", "sync_finalize(text,bigint)", "binding installation renamed sync_finalize setup failed", "binding installation accepted a missing sync_finalize routine"},
	{"witself_sync_writer_guard", "witself_sync_writer_guard()", "binding installation renamed witself_sync_writer_guard setup failed", "binding installation accepted a missing witself_sync_writer_guard routine"},
	{"witself_sync_check_coverage", "witself_sync_check_coverage()", "binding installation renamed witself_sync_check_coverage setup failed", "binding installation accepted a missing witself_sync_check_coverage routine"},
}

// syncDUnloggedRelation makes one relation of the fixture schema unlogged.
// PostgreSQL refuses SET UNLOGGED while a permanent table references the
// relation, so the foreign keys of other tables that reference it are dropped
// first; every other relation of the list stays permanent, so only this element
// can refuse. The leaf's transaction is rolled back.
func syncDUnloggedRelation(relation string) string {
	return `DO $unlogged$
DECLARE
    fk record;
BEGIN
    FOR fk IN SELECT c.conrelid::regclass::text AS referencing, c.conname
                FROM pg_catalog.pg_constraint AS c
               WHERE c.contype = 'f' AND c.conparentid = 0 AND c.conrelid <> c.confrelid
                 AND c.confrelid = '` + relation + `'::regclass
    LOOP
        EXECUTE pg_catalog.format('ALTER TABLE %s DROP CONSTRAINT %I', fk.referencing, fk.conname);
    END LOOP;
    ALTER TABLE ` + relation + ` SET UNLOGGED;
END
$unlogged$`
}

// syncDInstallElementLeaves runs one leaf per element of the installer's two
// lists: the relation made unlogged, or the routine renamed. Each must refuse
// with D0003 and install nothing.
func syncDInstallElementLeaves(t *testing.T, db *sql.DB, schema, draft string, run func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	groups := []struct {
		name     string
		elements []syncDInstallElement
		setup    func(syncDInstallElement) string
	}{
		{"EachRelation", syncDInstallRelations, func(e syncDInstallElement) string { return syncDUnloggedRelation(e.item) }},
		{"EachRoutine", syncDInstallRoutines, func(e syncDInstallElement) string {
			return "ALTER FUNCTION " + e.item + " RENAME TO " + e.leaf + "_moved"
		}},
	}
	for _, group := range groups {
		t.Run(group.name, func(t *testing.T) {
			for _, element := range group.elements {
				run(t, element.leaf, func(t *testing.T) {
					tx := syncDInstallTx(t, db, schema)
					_, err := tx.ExecContext(t.Context(), group.setup(element))
					syncDAssert(t, err == nil, element.setup)
					syncDInstallRefusal(t, tx, schema, draft, "D0003", "[[], []]", element.refusal)
				})
			}
		})
	}
}

// syncDElementPhaseAdditions are the Phase leaves A40 added.
const syncDElementPhaseAdditions = "DoneRequire"

// syncDElementPhase holds sync_d_require at phase done (sql:200): a bound
// capsule at done is returned, not refused.
func syncDElementPhase(f syncDBindingFixture, name string) bool {
	if name != "DoneRequire" {
		return false
	}
	f.bind("inbound")
	f.patch("done phase patch failed", `{"phase":"done"}`)
	f.phase("done", "preferences.d.inspect", "require at phase done")
	return true
}

// syncDCapsuleKey is one top-level key of the capsule. A tampering leaf
// inserts the control row with insert merged into the capsule and then writes
// value at path; the comparison of sql:232 is then the only check that tells
// the stored capsule from the inserted one. For the keys that sql:233-234 also
// check (xid, pid, account, principal), the row is inserted with a wrong value
// and patched to the right one, so only the comparison refuses.
type syncDCapsuleKey struct {
	leaf, path    string
	insert, value func(f syncDBindingFixture, user string) string
	setup, fatal  string
}

func syncDJSON(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

func syncDConstant(value string) func(syncDBindingFixture, string) string {
	return func(syncDBindingFixture, string) string { return value }
}

// syncDImmutableKeys holds every capsule key outside mutable_keys (sql:226).
var syncDImmutableKeys = []syncDCapsuleKey{
	{"TamperedV", "{v}", syncDConstant("{}"), syncDConstant("2"),
		"tampering of capsule key v failed", "capsule whose immutable key v changed committed instead of returning D0003"},
	{"TamperedAccount", "{account}", syncDConstant(`{"account":"fixture.other"}`),
		func(f syncDBindingFixture, _ string) string { return syncDJSON(f.account) },
		"tampering of capsule key account failed", "capsule whose immutable key account changed committed instead of returning D0003"},
	{"TamperedXid", "{xid}", syncDConstant(`{"xid":"1"}`),
		func(f syncDBindingFixture, _ string) string { return syncDJSON(strconv.FormatInt(f.xid, 10)) },
		"tampering of capsule key xid failed", "capsule whose immutable key xid changed committed instead of returning D0003"},
	{"TamperedPid", "{pid}", func(f syncDBindingFixture, _ string) string { return fmt.Sprintf(`{"pid":%d}`, f.pid+1) },
		func(f syncDBindingFixture, _ string) string { return strconv.Itoa(f.pid) },
		"tampering of capsule key pid failed", "capsule whose immutable key pid changed committed instead of returning D0003"},
	{"TamperedPrincipal", "{principal}", syncDConstant(`{"principal":"fixture-other"}`),
		func(_ syncDBindingFixture, user string) string { return syncDJSON(user) },
		"tampering of capsule key principal failed", "capsule whose immutable key principal changed committed instead of returning D0003"},
	{"TamperedMode", "{mode}", syncDConstant("{}"), syncDConstant(`"source"`),
		"tampering of capsule key mode failed", "capsule whose immutable key mode changed committed instead of returning D0003"},
	{"TamperedOp", "{op}", syncDConstant("{}"), syncDConstant(syncDJSON(syncDPeerOp)),
		"tampering of capsule key op failed", "capsule whose immutable key op changed committed instead of returning D0003"},
	{"TamperedRealm", "{realm}", syncDConstant("{}"),
		func(f syncDBindingFixture, _ string) string { return syncDJSON(f.realm + ".other") },
		"tampering of capsule key realm failed", "capsule whose immutable key realm changed committed instead of returning D0003"},
	{"TamperedAgent", "{agent}", syncDConstant("{}"),
		func(f syncDBindingFixture, _ string) string { return syncDJSON(f.agent + ".other") },
		"tampering of capsule key agent failed", "capsule whose immutable key agent changed committed instead of returning D0003"},
	{"TamperedFence", "{fence,capture_epoch}", syncDConstant("{}"), syncDConstant(`"2"`),
		"tampering of capsule key fence failed", "capsule whose immutable key fence changed committed instead of returning D0003"},
	{"TamperedIncoming", "{incoming}", syncDConstant("{}"), syncDConstant(`{"fixture":"tampered"}`),
		"tampering of capsule key incoming failed", "capsule whose immutable key incoming changed committed instead of returning D0003"},
	{"TamperedExpected", "{expected}", syncDConstant("{}"), syncDConstant(`{"fixture":"tampered"}`),
		"tampering of capsule key expected failed", "capsule whose immutable key expected changed committed instead of returning D0003"},
	{"TamperedEffective", "{effective}", syncDConstant("{}"), syncDConstant(`{"fixture":"tampered"}`),
		"tampering of capsule key effective failed", "capsule whose immutable key effective changed committed instead of returning D0003"},
	{"TamperedCollision", "{collision}", syncDConstant("{}"), syncDConstant("true"),
		"tampering of capsule key collision failed", "capsule whose immutable key collision changed committed instead of returning D0003"},
	{"TamperedIssuer", "{issuer,issuer_id}", syncDConstant("{}"), syncDConstant(`"fixture-other-issuer"`),
		"tampering of capsule key issuer failed", "capsule whose immutable key issuer changed committed instead of returning D0003"},
	{"TamperedDisposition", "{disposition}", syncDConstant("{}"), syncDConstant(`"fixture-tampered"`),
		"tampering of capsule key disposition failed", "capsule whose immutable key disposition changed committed instead of returning D0003"},
	{"TamperedCandidate", "{candidate}", syncDConstant("{}"), syncDConstant(`"2"`),
		"tampering of capsule key candidate failed", "capsule whose immutable key candidate changed committed instead of returning D0003"},
	{"TamperedOriginal", "{original}", syncDConstant("{}"), syncDConstant(`"fixture-tampered"`),
		"tampering of capsule key original failed", "capsule whose immutable key original changed committed instead of returning D0003"},
}

// syncDMutableKeys holds every element of mutable_keys (sql:226). Each is
// written while the phase stays at initial (or, for phase, moves to observed),
// and the binding must then commit.
var syncDMutableKeys = []syncDCapsuleKey{
	{"MutablePhase", "{phase}", nil, syncDConstant(`"observed"`),
		"patch of capsule key phase failed", "binding commit after the mutable key phase changed failed"},
	{"MutableObserved", "{observed}", nil, syncDConstant(`{"fixture":"observed"}`),
		"patch of capsule key observed failed", "binding commit after the mutable key observed changed failed"},
	{"MutableHistory", "{history}", nil, syncDConstant(`[{"fixture":"history"}]`),
		"patch of capsule key history failed", "binding commit after the mutable key history changed failed"},
	{"MutableStaged", "{staged}", nil, syncDConstant(`{"fixture":"staged"}`),
		"patch of capsule key staged failed", "binding commit after the mutable key staged changed failed"},
	{"MutableReservation", "{reservation}", nil, syncDConstant(`{"fixture":"reservation"}`),
		"patch of capsule key reservation failed", "binding commit after the mutable key reservation changed failed"},
}

// syncDElementCleanupAdditions are the Cleanup leaves A40 added.
var syncDElementCleanupAdditions = func() string {
	var names []string
	for _, key := range append(append([]syncDCapsuleKey{}, syncDImmutableKeys...), syncDMutableKeys...) {
		names = append(names, key.leaf)
	}
	return strings.Join(append(names, "DisabledRightFirst"), " ")
}()

func syncDElementCleanup(f syncDBindingFixture, name string) bool {
	if name == "DisabledRightFirst" {
		f.disabledRightFirst()
		return true
	}
	for _, key := range syncDImmutableKeys {
		if key.leaf == name {
			var user string
			err := f.tx.QueryRowContext(context.Background(), "SELECT session_user::text").Scan(&user)
			syncDAssert(f.t, err == nil, "tampering fixture session user unavailable")
			f.physical()
			f.exec("tampering fixture could not take the sentinel", "SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
			f.insertControl("inbound", syncDOp, nil, "", key.insert(f, user))
			f.patchPath(key.setup, key.path, key.value(f, user))
			syncDAssert(f.t, syncTestSQLState(f.tx.Commit()) == "D0003", key.fatal)
			return true
		}
	}
	for _, key := range syncDMutableKeys {
		if key.leaf == name {
			f.bind("inbound")
			f.patchPath(key.setup, key.path, key.value(f, ""))
			syncDAssert(f.t, f.tx.Commit() == nil, key.fatal)
			return true
		}
	}
	return false
}

// disabledRightFirst binds beside a disabled, unrevoked right '$a' of the same
// account, principal and capture epoch whose manifest is not JSON. '$a' sorts
// before every '$d/open/' marker in C, glibc and ICU collations, and the
// transaction plans every statement afresh with the primary key read in order,
// so a lookup that lost its capability conjunct (sql:181, sql:230) reads '$a'
// first and fails its cast. The binding itself must succeed and keep '$a'.
func (f syncDBindingFixture) disabledRightFirst() {
	f.t.Helper()
	f.exec("disabled right first could not force custom plans", "SET LOCAL plan_cache_mode = force_custom_plan")
	f.exec("disabled right first could not disable sequential scans", "SET LOCAL enable_seqscan = off")
	f.exec("disabled right first could not disable bitmap scans", "SET LOCAL enable_bitmapscan = off")
	f.exec("disabled right first could not seed the disabled right", `INSERT INTO sync_writer_capabilities
		(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
		VALUES ($1,session_user,'$a',$2,0,false,1)`, f.account, syncDManifest)
	f.bind("inbound")
	f.phase("initial", "preferences.d.inspect", "require with a disabled right read first")
	syncDAssert(f.t, f.tx.Commit() == nil, "binding commit with a disabled right read first failed")
	var kept bool
	err := f.db.QueryRowContext(context.Background(), `SELECT EXISTS (SELECT FROM sync_writer_capabilities WHERE account_id=$1
		AND principal=session_user AND capability='$a' AND NOT enabled)`, f.account).Scan(&kept)
	syncDAssert(f.t, err == nil, "disabled right first lookup after the binding commit failed")
	syncDAssert(f.t, kept, "binding cleanup removed the disabled right read first")
}
