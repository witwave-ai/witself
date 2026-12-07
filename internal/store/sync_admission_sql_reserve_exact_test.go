package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// R16 of sync_d_reserve condition by condition (A115 B2): the exact-stage
// check is one statement of single conditions, and every one of them has a
// row here. After a real stage the owner changes the one fact that the
// condition compares (for a join condition: the same row under another
// account, operation, bundle, epoch or transaction, and the joined one
// broken), the call is made with the stage's own arguments, and the routine
// must answer D0003 with R16's message. The filters of the two counts get the
// reverse row: rows of another key beside the stage's, which the routine
// accepts. A condition whose removal is equal has a row too: the forge that
// would tell it apart is refused by a constraint (named) before the routine
// is called, and the healthy call is then accepted.

// syncDReserveCondition is one condition of R16, named by its own words in
// the routine with the whitespace removed (the source check below finds
// every name in the routine's R16 exactly once).
type syncDReserveCondition struct {
	name string
	// forge changes the one fact the condition compares; accept marks a
	// count filter's reverse row (the routine accepts the call).
	forge  func(f syncDBindingFixture)
	accept bool
	// refused is the forge a constraint refuses, with its SQLSTATE and the
	// constraint's name; then is an earlier clause's own refusal, if any.
	refused           func(f syncDBindingFixture) error
	state, constraint string
	then              func(f syncDBindingFixture, a syncDReserveArgs)
}

// syncDReserveConditionCount is the number of R16's single conditions,
// written out: 71 led by AND, ON or WHERE, the two counts compared with 1,
// and the four members of the touch the routine builds.
const syncDReserveConditionCount = 77

// The stage's other operation, transaction and epoch the forges use.
const (
	syncDRsvOtherOp = syncDPeerOp
	syncDRsvOtherTx = 1
)

func (f syncDBindingFixture) rsvExec(failure, statement string, args ...any) {
	f.t.Helper()
	f.exec("condition forge: "+failure, statement, args...)
}

// rsvEvidence runs one write of an immutable evidence relation with its
// guard set aside inside the leaf's transaction (as Exact/BundleOriginal).
// The staged operation holds a pending deferred event (its receipt
// reference), which refuses ALTER TABLE on sync_operations: there the owner
// sets the session's triggers aside for the one write instead (CHECK
// constraints still hold).
func (f syncDBindingFixture) rsvEvidence(relation, failure, statement string, args ...any) {
	f.t.Helper()
	off, on := "ALTER TABLE "+relation+" DISABLE TRIGGER sync_evidence_immutable", "ALTER TABLE "+relation+" ENABLE TRIGGER sync_evidence_immutable"
	if relation == "sync_operations" {
		off, on = "SET LOCAL session_replication_role = replica", "SET LOCAL session_replication_role = origin"
	}
	f.rsvExec(failure+": guard off failed", off)
	f.rsvExec(failure, statement, args...)
	f.rsvExec(failure+": guard on failed", on)
}

// rsvCopy inserts copies of the rows of relation chosen by where (over the
// alias x), each with the members of the jsonb expression change replaced.
func (f syncDBindingFixture) rsvCopy(failure, relation, where, change string, args ...any) {
	f.t.Helper()
	f.rsvExec(failure, fmt.Sprintf(`INSERT INTO %[1]s SELECT (jsonb_populate_record(NULL::%[1]s, to_jsonb(x) || %[3]s)).*
		FROM %[1]s AS x WHERE %[2]s`, relation, where, change), args...)
}

// rsvTouch rewrites the stage's journal effect by the jsonb expression set
// (over semantic_effect) and writes the same effect into the bundle's copy,
// so that only the fact the leaf names differs.
func (f syncDBindingFixture) rsvTouch(failure, set string) {
	f.t.Helper()
	f.rsvExec(failure, "UPDATE sync_tx_touches SET semantic_effect="+set+" WHERE account_id=$1 AND tx_id=$2 AND touch_id=1", f.account, f.xid)
	f.rsvEvidence("sync_bundles", failure+": bundle copy", `UPDATE sync_bundles AS b SET semantic_effects=jsonb_build_array(t.semantic_effect)
		FROM sync_tx_touches AS t WHERE b.account_id=$1 AND b.bundle_id=decode($2,'hex') AND t.account_id=$1 AND t.tx_id=$3 AND t.touch_id=1`,
		f.account, syncDOp, f.xid)
}

// rsvPreference writes the preference relation with the account's original
// right off (the writer guard admits it then), and turns it on again.
func (f syncDBindingFixture) rsvPreference(failure, statement string, args ...any) {
	f.t.Helper()
	f.observeToggleOriginal(false, "condition forge: "+failure+": original right off failed")
	f.rsvExec(failure, statement, args...)
	f.observeToggleOriginal(true, "condition forge: "+failure+": original right on failed")
}

// rsvPeer seeds the peer account and copies the stage's operation to it.
func (f syncDBindingFixture) rsvPeer(failure string) syncDBindingFixture {
	f.t.Helper()
	p := f.peer("condition forge: " + failure + ": peer seed")
	f.rsvCopy(failure+": peer operation", "sync_operations", "x.account_id=$2 AND x.operation_id=decode($3,'hex')",
		"jsonb_build_object('account_id',$1::text)", p.account, f.account, syncDOp)
	return p
}

// rsvOtherOperation copies the stage's operation to the other operation id
// of the same account (its own receipt reference).
func (f syncDBindingFixture) rsvOtherOperation(failure string) {
	f.t.Helper()
	f.rsvCopy(failure+": other operation", "sync_operations", "x.account_id=$2 AND x.operation_id=decode($3,'hex')",
		`jsonb_build_object('operation_id','\x'||$1::text,'receipt_ref','\x'||$1::text)`, syncDRsvOtherOp, f.account, syncDOp)
}

const (
	syncDRsvWhereAdmission = "x.account_id=$2 AND x.tx_id=$3"
	syncDRsvWhereTouch     = "x.account_id=$2 AND x.tx_id=$3 AND x.touch_id=1"
	syncDRsvWhereBundle    = "x.account_id=$2 AND x.bundle_id=decode($3,'hex')"
	syncDRsvWhereMember    = "x.account_id=$2 AND x.bundle_id=decode($3,'hex') AND x.member_order=1"
	syncDRsvWhereCounter   = "x.account_id=$2 AND x.capture_epoch=1"
	syncDRsvToAccount      = "jsonb_build_object('account_id',$1::text)"
)

// rsvOperationSet rewrites one column of the stage's operation.
func rsvOperationSet(set string) func(f syncDBindingFixture) {
	return func(f syncDBindingFixture) {
		f.rsvEvidence("sync_operations", "operation "+set, "UPDATE sync_operations SET "+set+" WHERE account_id=$1 AND operation_id=decode($2,'hex')", f.account, syncDOp)
	}
}

// rsvAdmissionSet rewrites the stage's admission.
func rsvAdmissionSet(set string) func(f syncDBindingFixture) {
	return func(f syncDBindingFixture) {
		f.rsvExec("admission "+set, "UPDATE sync_tx_admissions SET "+set+" WHERE account_id=$1 AND tx_id=$2", f.account, f.xid)
	}
}

// rsvJournalSet rewrites a column of the stage's journal row.
func rsvJournalSet(set string) func(f syncDBindingFixture) {
	return func(f syncDBindingFixture) {
		f.rsvExec("journal "+set, "UPDATE sync_tx_touches SET "+set+" WHERE account_id=$1 AND tx_id=$2 AND touch_id=1", f.account, f.xid)
	}
}

// rsvBundleSet rewrites the stage's bundle.
func rsvBundleSet(set string) func(f syncDBindingFixture) {
	return func(f syncDBindingFixture) {
		f.rsvEvidence("sync_bundles", "bundle "+set, "UPDATE sync_bundles SET "+set+" WHERE account_id=$1 AND bundle_id=decode($2,'hex')", f.account, syncDOp)
	}
}

// rsvMemberSet rewrites the stage's bundle member.
func rsvMemberSet(set string) func(f syncDBindingFixture) {
	return func(f syncDBindingFixture) {
		f.rsvEvidence("sync_bundle_operations", "member "+set, "UPDATE sync_bundle_operations SET "+set+" WHERE account_id=$1 AND bundle_id=decode($2,'hex') AND member_order=1", f.account, syncDOp)
	}
}

// rsvCounterSet rewrites the stage's finalized counter.
func rsvCounterSet(set string) func(f syncDBindingFixture) {
	return func(f syncDBindingFixture) {
		f.rsvExec("counter "+set, "UPDATE sync_finalized_counter SET "+set+" WHERE account_id=$1 AND capture_epoch=1", f.account)
	}
}

// rsvPreferenceSet rewrites the stage's preference row.
func rsvPreferenceSet(set string) func(f syncDBindingFixture) {
	return func(f syncDBindingFixture) {
		f.rsvPreference("preference "+set, "UPDATE agent_dashboard_preferences SET "+set+" WHERE account_id=$1 AND agent_id=$2", f.account, f.agent)
	}
}

// rsvIncarnation adds an incarnation of the account under another epoch or
// marker (the operation's origin references one), then moves the origin.
func rsvIncarnation(change, set string) func(f syncDBindingFixture) {
	return func(f syncDBindingFixture) {
		f.rsvCopy("other incarnation", "sync_incarnations", "x.account_id=$2 AND x.lifecycle_epoch=0",
			"jsonb_build_object('allocation_id','\\x'||$1::text,'state','retired') || "+change, strings.Repeat("7a", 16), f.account)
		rsvOperationSet(set)(f)
	}
}

// rsvEvidenceRefused is a forge of an immutable relation with its guard set
// aside, whose own error is returned (a constraint refuses it).
func rsvEvidenceRefused(relation, statement string) func(f syncDBindingFixture) error {
	return func(f syncDBindingFixture) error {
		off := "ALTER TABLE " + relation + " DISABLE TRIGGER sync_evidence_immutable"
		if relation == "sync_operations" {
			off = "SET LOCAL session_replication_role = replica"
		}
		f.rsvExec("refused forge guard off failed", off)
		_, err := f.tx.ExecContext(context.Background(), statement, f.account, syncDOp, syncDRsvOtherOp)
		return err
	}
}

// rsvPreferenceAccountRefused moves the target's preference row to the peer
// account: the forge that would put the stage under another account.
func rsvPreferenceAccountRefused(f syncDBindingFixture) error {
	p := f.peer("condition forge: preference account: peer seed")
	f.observeToggleOriginal(false, "condition forge: preference account: original right off failed")
	p.observeToggleOriginal(false, "condition forge: preference account: peer original right off failed")
	_, err := f.tx.ExecContext(context.Background(), "UPDATE agent_dashboard_preferences SET account_id=$2 WHERE account_id=$1 AND agent_id=$3",
		f.account, p.account, f.agent)
	return err
}

const (
	syncDRsvConstraintPreferenceRealm = "agent_dashboard_preferences_account_id_realm_id_fkey"
	syncDRsvConstraintPreferenceAgent = "agent_dashboard_preferences_realm_id_agent_id_fkey"
)

// syncDReserveConditions is R16, one entry per condition, in the routine's
// order: the thirteen join conditions, the conjuncts of the WHERE, the four
// members of the touch, the two counts and their four filters.
var syncDReserveConditions = []syncDReserveCondition{
	{name: "y.account_id=o.account_id", forge: func(f syncDBindingFixture) {
		p := f.rsvPeer("payload account")
		f.rsvCopy("peer payload", "sync_operation_payloads", "x.account_id=$2 AND x.operation_id=decode($3,'hex')", syncDRsvToAccount, p.account, f.account, syncDOp)
		f.rsvEvidence("sync_operation_payloads", "payload retired", "UPDATE sync_operation_payloads SET governed_retirement=clock_timestamp() WHERE account_id=$1", f.account)
	}},
	{name: "y.operation_id=o.operation_id", forge: func(f syncDBindingFixture) {
		f.rsvOtherOperation("payload operation")
		f.rsvCopy("other payload", "sync_operation_payloads", "x.account_id=$2 AND x.operation_id=decode($3,'hex')",
			`jsonb_build_object('operation_id','\x'||$1::text)`, syncDRsvOtherOp, f.account, syncDOp)
		f.rsvEvidence("sync_operation_payloads", "payload retired", "UPDATE sync_operation_payloads SET governed_retirement=clock_timestamp() WHERE account_id=$1 AND operation_id=decode($2,'hex')", f.account, syncDOp)
	}},
	{name: "a.account_id=o.account_id", forge: func(f syncDBindingFixture) {
		p := f.rsvPeer("admission account")
		f.rsvCopy("peer admission", "sync_tx_admissions", syncDRsvWhereAdmission, syncDRsvToAccount, p.account, f.account, f.xid)
		f.rsvCopy("peer journal", "sync_tx_touches", syncDRsvWhereTouch, syncDRsvToAccount, p.account, f.account, f.xid)
		f.rsvCopy("peer counter", "sync_finalized_counter", syncDRsvWhereCounter, syncDRsvToAccount, p.account, f.account)
		rsvAdmissionSet("sealed=false")(f)
	}},
	{name: "a.operation_id=o.operation_id", forge: func(f syncDBindingFixture) {
		f.rsvOtherOperation("admission operation")
		rsvAdmissionSet("operation_id=decode('" + syncDRsvOtherOp + "','hex')")(f)
	}},
	{name: "t.account_id=a.account_id", forge: func(f syncDBindingFixture) {
		p := f.rsvPeer("journal account")
		f.rsvCopy("peer admission", "sync_tx_admissions", syncDRsvWhereAdmission, syncDRsvToAccount, p.account, f.account, f.xid)
		f.rsvCopy("peer journal", "sync_tx_touches", syncDRsvWhereTouch, syncDRsvToAccount, p.account, f.account, f.xid)
		rsvJournalSet("atomic_group='other-group'")(f)
	}},
	{name: "t.tx_id=a.tx_id", forge: func(f syncDBindingFixture) {
		f.rsvCopy("other admission", "sync_tx_admissions", syncDRsvWhereAdmission, "jsonb_build_object('tx_id',$1::bigint)", syncDRsvOtherTx, f.account, f.xid)
		f.rsvCopy("other journal", "sync_tx_touches", syncDRsvWhereTouch, "jsonb_build_object('tx_id',$1::bigint)", syncDRsvOtherTx, f.account, f.xid)
		rsvJournalSet("atomic_group='other-group'")(f)
	}},
	{name: "b.account_id=o.account_id", forge: func(f syncDBindingFixture) {
		p := f.rsvPeer("bundle account")
		f.rsvCopy("peer bundle", "sync_bundles", syncDRsvWhereBundle, syncDRsvToAccount, p.account, f.account, syncDOp)
		f.rsvCopy("peer member", "sync_bundle_operations", syncDRsvWhereMember, syncDRsvToAccount, p.account, f.account, syncDOp)
		rsvBundleSet("origin_class='original'")(f)
	}},
	{name: "b.bundle_id=o.operation_id", forge: func(f syncDBindingFixture) {
		// The bundle's transaction and position are unique per account: the
		// stage's bundle leaves them to the other bundle, which takes them.
		rsvBundleSet("tx_id=tx_id+1000000, finalized=finalized+1000")(f)
		f.rsvCopy("other bundle", "sync_bundles", syncDRsvWhereBundle,
			`jsonb_build_object('bundle_id','\x'||$1::text,'tx_id',x.tx_id-1000000,'finalized',x.finalized-1000)`, syncDRsvOtherOp, f.account, syncDOp)
		f.rsvCopy("other member", "sync_bundle_operations", syncDRsvWhereMember, `jsonb_build_object('bundle_id','\x'||$1::text)`, syncDRsvOtherOp, f.account, syncDOp)
	}},
	{name: "m.account_id=b.account_id", forge: func(f syncDBindingFixture) {
		p := f.rsvPeer("member account")
		f.rsvCopy("peer bundle", "sync_bundles", syncDRsvWhereBundle, syncDRsvToAccount, p.account, f.account, syncDOp)
		f.rsvCopy("peer member", "sync_bundle_operations", syncDRsvWhereMember, syncDRsvToAccount, p.account, f.account, syncDOp)
		rsvMemberSet("atomic_group='other-group'")(f)
	}},
	{name: "m.bundle_id=b.bundle_id", forge: func(f syncDBindingFixture) {
		f.rsvCopy("other bundle", "sync_bundles", syncDRsvWhereBundle,
			`jsonb_build_object('bundle_id','\x'||$1::text,'tx_id',x.tx_id+1000000,'finalized',x.finalized+1000)`, syncDRsvOtherOp, f.account, syncDOp)
		f.rsvCopy("other member", "sync_bundle_operations", syncDRsvWhereMember, `jsonb_build_object('bundle_id','\x'||$1::text)`, syncDRsvOtherOp, f.account, syncDOp)
		rsvMemberSet("atomic_group='other-group'")(f)
	}},
	{name: "n.account_id=a.account_id", forge: func(f syncDBindingFixture) {
		p := f.peer("condition forge: counter account: peer seed")
		f.rsvCopy("peer counter", "sync_finalized_counter", syncDRsvWhereCounter, syncDRsvToAccount, p.account, f.account)
		rsvCounterSet("last_finalized=last_finalized+1")(f)
	}},
	{name: "n.capture_epoch=a.capture_epoch", forge: func(f syncDBindingFixture) {
		f.rsvCopy("other counter", "sync_finalized_counter", syncDRsvWhereCounter, "jsonb_build_object('capture_epoch',$1::bigint)", 2, f.account)
		rsvCounterSet("last_finalized=last_finalized+1")(f)
	}},
	// The target's preference row is the only one of its agent (primary key
	// agent_id) and belongs to its realm's account (the foreign key
	// (account_id, realm_id) to realms): a stage under another account would
	// need that row under the other account, which the key refuses.
	{name: "p.account_id=o.account_id", refused: rsvPreferenceAccountRefused, state: "23503", constraint: syncDRsvConstraintPreferenceRealm},
	{name: "o.account_id=account", refused: rsvPreferenceAccountRefused, state: "23503", constraint: syncDRsvConstraintPreferenceRealm},
	// The receipt reference is the operation id itself (0001:47) and is
	// present exactly when the operation is terminal (0001:46): each of
	// these three conditions is implied by the other two.
	{name: "o.operation_id=op", refused: func(f syncDBindingFixture) error {
		_, err := f.tx.ExecContext(context.Background(), `INSERT INTO sync_operations
			SELECT (jsonb_populate_record(NULL::sync_operations, to_jsonb(x) || jsonb_build_object('operation_id','\x'||$3::text))).*
			FROM sync_operations AS x WHERE x.account_id=$1 AND x.operation_id=decode($2,'hex')`, f.account, syncDOp, syncDRsvOtherOp)
		return err
	}, state: "23514", constraint: "sync_operations_check1"},
	{name: "o.admission_state='terminal'", refused: rsvEvidenceRefused("sync_operations",
		"UPDATE sync_operations SET admission_state='staged' WHERE account_id=$1 AND operation_id=decode($2,'hex') AND $3::text IS NOT NULL"),
		state: "23514", constraint: "sync_operations_check"},
	{name: "o.receipt_ref=op", refused: rsvEvidenceRefused("sync_operations",
		"UPDATE sync_operations SET receipt_ref=decode($3,'hex') WHERE account_id=$1 AND operation_id=decode($2,'hex')"),
		state: "23514", constraint: "sync_operations_check1"},
	{name: "o.operation_kind='preferences.put'", forge: rsvOperationSet("operation_kind='preferences.other'")},
	// The three versions are pinned to 1 by their CHECKs (0001:34-36).
	{name: "o.envelope_version=1", refused: rsvEvidenceRefused("sync_operations",
		"UPDATE sync_operations SET envelope_version=2 WHERE account_id=$1 AND operation_id=decode($2,'hex') AND $3::text IS NOT NULL"),
		state: "23514", constraint: "sync_operations_envelope_version_check"},
	{name: "o.schema_version=1", refused: rsvEvidenceRefused("sync_operations",
		"UPDATE sync_operations SET schema_version=2 WHERE account_id=$1 AND operation_id=decode($2,'hex') AND $3::text IS NOT NULL"),
		state: "23514", constraint: "sync_operations_schema_version_check"},
	{name: "o.protocol_version=1", refused: rsvEvidenceRefused("sync_operations",
		"UPDATE sync_operations SET protocol_version=2 WHERE account_id=$1 AND operation_id=decode($2,'hex') AND $3::text IS NOT NULL"),
		state: "23514", constraint: "sync_operations_protocol_version_check"},
	{name: "o.comparison_key_id=st->>'comparison_key_id'", forge: rsvOperationSet("comparison_key_id='fixture-other-key'")},
	{name: "pg_catalog.encode(o.input_commitment,'hex')=st->>'input'", forge: rsvOperationSet("input_commitment=decode(repeat('ad',32),'hex')")},
	{name: "o.original_lifecycle_epoch::text=c#>>'{effective,original_lifecycle_epoch}'",
		forge: rsvIncarnation("jsonb_build_object('lifecycle_epoch',x.lifecycle_epoch+7)", "original_lifecycle_epoch=original_lifecycle_epoch+7")},
	{name: "pg_catalog.encode(o.original_restore_marker,'hex')=c#>>'{effective,original_restore_marker}'",
		forge: rsvIncarnation(`jsonb_build_object('restore_marker','\x'||repeat('7b',16))`, "original_restore_marker=decode(repeat('7b',16),'hex')")},
	{name: "o.original_capture_epoch::text=c#>>'{effective,original_capture_epoch}'", forge: rsvOperationSet("original_capture_epoch=original_capture_epoch+1")},
	{name: "o.original_installation=c#>>'{effective,original_installation}'", forge: rsvOperationSet("original_installation=original_installation||'-other'")},
	{name: "o.original_replica=c#>>'{effective,original_replica}'", forge: rsvOperationSet("original_replica=original_replica||'-other'")},
	{name: "o.original_write_lineage=c#>>'{effective,original_write_lineage}'", forge: rsvOperationSet("original_write_lineage=original_write_lineage||'-other'")},
	{name: "o.original_sequence::text=c#>>'{effective,original_sequence}'", forge: rsvOperationSet("original_sequence=original_sequence+1")},
	{name: "y.governed_retirementISNULL", forge: func(f syncDBindingFixture) {
		f.rsvEvidence("sync_operation_payloads", "payload retired", "UPDATE sync_operation_payloads SET governed_retirement=clock_timestamp() WHERE account_id=$1", f.account)
	}},
	{name: "a.tx_id=physical_tx", forge: func(f syncDBindingFixture) {
		// The stage's rows under another transaction: its admission and
		// journal copied there and the bundle moved to it.
		f.rsvCopy("other admission", "sync_tx_admissions", syncDRsvWhereAdmission, "jsonb_build_object('tx_id',$1::bigint)", syncDRsvOtherTx, f.account, f.xid)
		f.rsvCopy("other journal", "sync_tx_touches", syncDRsvWhereTouch, "jsonb_build_object('tx_id',$1::bigint)", syncDRsvOtherTx, f.account, f.xid)
		rsvBundleSet(fmt.Sprintf("tx_id=%d", syncDRsvOtherTx))(f)
	}},
	{name: "a.capability='preferences.put'", forge: rsvAdmissionSet("capability='preferences.other'")},
	{name: "a.atomic_group='preferences-replay'", forge: rsvAdmissionSet("atomic_group='other-group'")},
	{name: "a.sealed", forge: rsvAdmissionSet("sealed=false")},
	{name: "a.database_principal=session_user", forge: rsvAdmissionSet("database_principal='fixture-other-principal'")},
	{name: "a.backend_pid=pg_catalog.pg_backend_pid()", forge: rsvAdmissionSet("backend_pid=backend_pid+1")},
	{name: "a.capture_epoch::text=c#>>'{fence,capture_epoch}'", forge: func(f syncDBindingFixture) {
		rsvAdmissionSet("capture_epoch=capture_epoch+1")(f)
		rsvBundleSet("capture_epoch=capture_epoch+1")(f)
		f.rsvCopy("counter of the other epoch", "sync_finalized_counter", syncDRsvWhereCounter, "jsonb_build_object('capture_epoch',$1::bigint)", 2, f.account)
	}},
	{name: "a.lifecycle_epoch::text=c#>>'{fence,lifecycle_epoch}'", forge: func(f syncDBindingFixture) {
		rsvAdmissionSet("lifecycle_epoch=lifecycle_epoch+1")(f)
		rsvBundleSet("lifecycle_epoch=lifecycle_epoch+1")(f)
	}},
	{name: "pg_catalog.encode(a.restore_marker,'hex')=c#>>'{fence,restore_marker}'", forge: func(f syncDBindingFixture) {
		rsvAdmissionSet("restore_marker=decode(repeat('7b',16),'hex')")(f)
		rsvBundleSet("restore_marker=decode(repeat('7b',16),'hex')")(f)
	}},
	{name: "a.prior_finalized=(st->>'finalized')::bigint-1", forge: rsvAdmissionSet("prior_finalized=prior_finalized-1")},
	{name: `a.actual_touches='[{"dml":"INSERT","event_id":1,"table_name":"agent_dashboard_preferences"}]'::jsonb`,
		forge: rsvAdmissionSet(`actual_touches=actual_touches||'[{"dml":"UPDATE","event_id":2,"table_name":"agent_dashboard_preferences"}]'::jsonb`)},
	// The journal row moved to touch 2: R17 reads touch 1 and would answer
	// its own message; R16 answers first.
	{name: "t.touch_id=1", forge: rsvJournalSet("touch_id=2")},
	{name: "t.operation_id=op", forge: func(f syncDBindingFixture) {
		f.rsvOtherOperation("journal operation")
		rsvJournalSet("operation_id=decode('" + syncDRsvOtherOp + "','hex')")(f)
	}},
	{name: "t.atomic_group='preferences-replay'", forge: rsvJournalSet("atomic_group='other-group'")},
	{name: "t.table_name='agent_dashboard_preferences'", forge: rsvJournalSet("table_name='agent_other'")},
	{name: "t.dependencies='[]'::jsonb", forge: rsvJournalSet(`dependencies='[{"kind":"operation"}]'`)},
	// A JSON scalar effect holds neither key; deleting keys from it is an
	// error, so the key test alone keeps the answer R16's.
	{name: "t.semantic_effect?&ARRAY['document','touch']", forge: func(f syncDBindingFixture) {
		f.rsvTouch("scalar effect", `'"stage-effect"'::jsonb`)
	}},
	{name: "t.semantic_effect-ARRAY['document','touch']='{}'::jsonb", forge: func(f syncDBindingFixture) {
		f.rsvTouch("extra effect member", `semantic_effect||'{"extra":"other"}'::jsonb`)
	}},
	{name: "t.semantic_effect->'document'=p.prefs", forge: rsvPreferenceSet(`prefs='{"marker":"other"}'`)},
	{name: "(t.semantic_effect->'touch')-'updated_at'=pg_catalog.jsonb_build_object('agent_id',agent,'realm_id',realm,'object_generation',st->>'generation','prior_operation_id',NULL)",
		forge: func(f syncDBindingFixture) {
			f.rsvTouch("extra touch member", `jsonb_set(semantic_effect,'{touch,extra}','"other"')`)
		}},
	{name: "b.tx_id=a.tx_id", forge: rsvBundleSet(fmt.Sprintf("tx_id=%d", syncDRsvOtherTx))},
	// CHECK(sealed) (0001:181).
	{name: "b.sealed", refused: rsvEvidenceRefused("sync_bundles",
		"UPDATE sync_bundles SET sealed=false WHERE account_id=$1 AND bundle_id=decode($2,'hex') AND $3::text IS NOT NULL"),
		state: "23514", constraint: "sync_bundles_sealed_check"},
	{name: "b.origin_class='replay'", forge: rsvBundleSet("origin_class='original'")},
	{name: "b.finalized=(st->>'finalized')::bigint", forge: rsvBundleSet("finalized=finalized+1")},
	{name: "b.capture_epoch=a.capture_epoch", forge: rsvBundleSet("capture_epoch=capture_epoch+1")},
	{name: "b.lifecycle_epoch=a.lifecycle_epoch", forge: rsvBundleSet("lifecycle_epoch=lifecycle_epoch+1")},
	{name: "b.restore_marker=a.restore_marker", forge: rsvBundleSet("restore_marker=decode(repeat('7b',16),'hex')")},
	{name: "b.semantic_effects=pg_catalog.jsonb_build_array(t.semantic_effect)", forge: rsvBundleSet("semantic_effects='[]'")},
	{name: "b.dependencies='[[]]'::jsonb", forge: rsvBundleSet("dependencies='[]'")},
	{name: "m.member_order=1", forge: rsvMemberSet("member_order=2")},
	{name: "m.operation_id=op", forge: func(f syncDBindingFixture) {
		f.rsvOtherOperation("member operation")
		rsvMemberSet("operation_id=decode('" + syncDRsvOtherOp + "','hex')")(f)
	}},
	{name: "m.atomic_group='preferences-replay'", forge: rsvMemberSet("atomic_group='other-group'")},
	{name: "n.last_finalized=(st->>'finalized')::bigint", forge: rsvCounterSet("last_finalized=last_finalized+1")},
	// The preference row's realm is its agent's (the foreign key (realm_id,
	// agent_id) to agents), and R1's preflight requires the opened agent in
	// the opened realm, which R6 requires the argument to be: another realm
	// is refused before the routine compares it.
	{name: "p.realm_id=realm", refused: func(f syncDBindingFixture) error {
		f.observeToggleOriginal(false, "condition forge: preference realm: original right off failed")
		f.rsvExec("other realm", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".other", f.account)
		_, err := f.tx.ExecContext(context.Background(), "UPDATE agent_dashboard_preferences SET realm_id=$2 WHERE account_id=$1 AND agent_id=$3",
			f.account, f.realm+".other", f.agent)
		return err
	}, state: "23503", constraint: syncDRsvConstraintPreferenceAgent, then: func(f syncDBindingFixture, a syncDReserveArgs) {
		f.rsvExec("other realm savepoint failed", "SAVEPOINT sync_d_reserve_realm")
		f.observeToggleOriginal(false, "condition forge: other realm: original right off failed")
		f.rsvExec("other realm", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".other", f.account)
		f.observeToggleOriginal(true, "condition forge: other realm: original right on failed")
		other := f.realm + ".other"
		f.patch("condition forge: capsule realm patch failed", fmt.Sprintf(`{"realm":%q,"observed":{"realm":%q,"agent":%q,"purpose":"ordinary","status":"absent"}}`, other, other, f.agent))
		f.patchPath("condition forge: staged realm patch failed", "{staged,realm}", fmt.Sprintf("%q", other))
		a.realm = other
		f.reserveRefused(a, "D0001", syncDRsvDenied, "p.realm_id=realm: the opened realm without the agent was not refused by sync_d_require")
		f.rsvExec("other realm rollback failed", "ROLLBACK TO SAVEPOINT sync_d_reserve_realm")
		f.rsvExec("other realm release failed", "RELEASE SAVEPOINT sync_d_reserve_realm")
	}},
	{name: "p.agent_id=agent", forge: func(f syncDBindingFixture) {
		// Another agent of the realm with the same row; the target's row
		// holds another document.
		other := f.agent + ".other"
		f.observeToggleOriginal(false, "condition forge: other agent: original right off failed")
		f.rsvExec("other agent", "INSERT INTO agents (id,realm_id,name) VALUES ($1,$2,$1)", other, f.realm)
		f.rsvCopy("other agent's row", "agent_dashboard_preferences", "x.account_id=$2 AND x.agent_id=$3", "jsonb_build_object('agent_id',$1::text)", other, f.account, f.agent)
		f.rsvExec("target row document", `UPDATE agent_dashboard_preferences SET prefs='{"marker":"other"}' WHERE account_id=$1 AND agent_id=$2`, f.account, f.agent)
		f.observeToggleOriginal(true, "condition forge: other agent: original right on failed")
	}},
	{name: "p.updated_at=(st->>'updated_at')::timestamptz", forge: rsvPreferenceSet("updated_at=updated_at+interval '1 microsecond'")},
	// The touch the routine builds, member by member (journal and bundle).
	{name: "'agent_id',agent", forge: func(f syncDBindingFixture) {
		f.rsvTouch("touch agent", `jsonb_set(semantic_effect,'{touch,agent_id}',to_jsonb((semantic_effect#>>'{touch,agent_id}')||'.other'))`)
	}},
	{name: "'realm_id',realm", forge: func(f syncDBindingFixture) {
		f.rsvTouch("touch realm", `jsonb_set(semantic_effect,'{touch,realm_id}',to_jsonb((semantic_effect#>>'{touch,realm_id}')||'.other'))`)
	}},
	{name: "'object_generation',st->>'generation'", forge: func(f syncDBindingFixture) {
		f.rsvTouch("touch generation", `jsonb_set(semantic_effect,'{touch,object_generation}',to_jsonb(repeat('a2',16)))`)
	}},
	{name: "'prior_operation_id',NULL", forge: func(f syncDBindingFixture) {
		f.rsvTouch("touch prior", `jsonb_set(semantic_effect,'{touch,prior_operation_id}',to_jsonb(repeat('11',16)))`)
	}},
	// The two counts: a second row under the stage's own key.
	{name: "(SELECTpg_catalog.count(*)FROM@app@.sync_tx_touchesAStWHEREt.account_id=accountANDt.tx_id=physical_tx)<>1", forge: func(f syncDBindingFixture) {
		f.rsvCopy("second journal row", "sync_tx_touches", syncDRsvWhereTouch, "jsonb_build_object('touch_id',$1::bigint)", 2, f.account, f.xid)
	}},
	{name: "(SELECTpg_catalog.count(*)FROM@app@.sync_bundle_operationsASmWHEREm.account_id=accountANDm.bundle_id=op)<>1", forge: func(f syncDBindingFixture) {
		f.rsvCopy("second member", "sync_bundle_operations", syncDRsvWhereMember, "jsonb_build_object('member_order',$1::bigint)", 2, f.account, syncDOp)
	}},
	// Their filters, the reverse rows: rows of another account or another
	// key beside the stage's are not the stage's, and the call is accepted.
	{name: "t.account_id=account", accept: true, forge: func(f syncDBindingFixture) {
		p := f.rsvPeer("count journal account")
		f.rsvCopy("peer admission", "sync_tx_admissions", syncDRsvWhereAdmission, syncDRsvToAccount, p.account, f.account, f.xid)
		f.rsvCopy("peer journal", "sync_tx_touches", syncDRsvWhereTouch, syncDRsvToAccount, p.account, f.account, f.xid)
	}},
	{name: "t.tx_id=physical_tx", accept: true, forge: func(f syncDBindingFixture) {
		f.rsvCopy("other admission", "sync_tx_admissions", syncDRsvWhereAdmission, "jsonb_build_object('tx_id',$1::bigint)", syncDRsvOtherTx, f.account, f.xid)
		f.rsvCopy("other journal", "sync_tx_touches", syncDRsvWhereTouch, "jsonb_build_object('tx_id',$1::bigint)", syncDRsvOtherTx, f.account, f.xid)
	}},
	{name: "m.account_id=account", accept: true, forge: func(f syncDBindingFixture) {
		p := f.rsvPeer("count member account")
		f.rsvCopy("peer bundle", "sync_bundles", syncDRsvWhereBundle, syncDRsvToAccount, p.account, f.account, syncDOp)
		f.rsvCopy("peer member", "sync_bundle_operations", syncDRsvWhereMember, syncDRsvToAccount, p.account, f.account, syncDOp)
	}},
	{name: "m.bundle_id=op", accept: true, forge: func(f syncDBindingFixture) {
		f.rsvCopy("other bundle", "sync_bundles", syncDRsvWhereBundle,
			`jsonb_build_object('bundle_id','\x'||$1::text,'tx_id',x.tx_id+1000000,'finalized',x.finalized+1000)`, syncDRsvOtherOp, f.account, syncDOp)
		f.rsvCopy("other member", "sync_bundle_operations", syncDRsvWhereMember, `jsonb_build_object('bundle_id','\x'||$1::text)`, syncDRsvOtherOp, f.account, syncDOp)
	}},
}

// syncDReserveConditionNames is the Condition group's leaf list, written out
// apart from the table: a name without an entry fails its leaf, an entry
// without a name fails the table check (syncDReserveTableNames).
const syncDReserveConditionNames = `
y.account_id=o.account_id
y.operation_id=o.operation_id
a.account_id=o.account_id
a.operation_id=o.operation_id
t.account_id=a.account_id
t.tx_id=a.tx_id
b.account_id=o.account_id
b.bundle_id=o.operation_id
m.account_id=b.account_id
m.bundle_id=b.bundle_id
n.account_id=a.account_id
n.capture_epoch=a.capture_epoch
p.account_id=o.account_id
o.account_id=account
o.operation_id=op
o.admission_state='terminal'
o.receipt_ref=op
o.operation_kind='preferences.put'
o.envelope_version=1
o.schema_version=1
o.protocol_version=1
o.comparison_key_id=st->>'comparison_key_id'
pg_catalog.encode(o.input_commitment,'hex')=st->>'input'
o.original_lifecycle_epoch::text=c#>>'{effective,original_lifecycle_epoch}'
pg_catalog.encode(o.original_restore_marker,'hex')=c#>>'{effective,original_restore_marker}'
o.original_capture_epoch::text=c#>>'{effective,original_capture_epoch}'
o.original_installation=c#>>'{effective,original_installation}'
o.original_replica=c#>>'{effective,original_replica}'
o.original_write_lineage=c#>>'{effective,original_write_lineage}'
o.original_sequence::text=c#>>'{effective,original_sequence}'
y.governed_retirementISNULL
a.tx_id=physical_tx
a.capability='preferences.put'
a.atomic_group='preferences-replay'
a.sealed
a.database_principal=session_user
a.backend_pid=pg_catalog.pg_backend_pid()
a.capture_epoch::text=c#>>'{fence,capture_epoch}'
a.lifecycle_epoch::text=c#>>'{fence,lifecycle_epoch}'
pg_catalog.encode(a.restore_marker,'hex')=c#>>'{fence,restore_marker}'
a.prior_finalized=(st->>'finalized')::bigint-1
a.actual_touches='[{"dml":"INSERT","event_id":1,"table_name":"agent_dashboard_preferences"}]'::jsonb
t.touch_id=1
t.operation_id=op
t.atomic_group='preferences-replay'
t.table_name='agent_dashboard_preferences'
t.dependencies='[]'::jsonb
t.semantic_effect?&ARRAY['document','touch']
t.semantic_effect-ARRAY['document','touch']='{}'::jsonb
t.semantic_effect->'document'=p.prefs
(t.semantic_effect->'touch')-'updated_at'=pg_catalog.jsonb_build_object('agent_id',agent,'realm_id',realm,'object_generation',st->>'generation','prior_operation_id',NULL)
b.tx_id=a.tx_id
b.sealed
b.origin_class='replay'
b.finalized=(st->>'finalized')::bigint
b.capture_epoch=a.capture_epoch
b.lifecycle_epoch=a.lifecycle_epoch
b.restore_marker=a.restore_marker
b.semantic_effects=pg_catalog.jsonb_build_array(t.semantic_effect)
b.dependencies='[[]]'::jsonb
m.member_order=1
m.operation_id=op
m.atomic_group='preferences-replay'
n.last_finalized=(st->>'finalized')::bigint
p.realm_id=realm
p.agent_id=agent
p.updated_at=(st->>'updated_at')::timestamptz
'agent_id',agent
'realm_id',realm
'object_generation',st->>'generation'
'prior_operation_id',NULL
(SELECTpg_catalog.count(*)FROM@app@.sync_tx_touchesAStWHEREt.account_id=accountANDt.tx_id=physical_tx)<>1
(SELECTpg_catalog.count(*)FROM@app@.sync_bundle_operationsASmWHEREm.account_id=accountANDm.bundle_id=op)<>1
t.account_id=account
t.tx_id=physical_tx
m.account_id=account
m.bundle_id=op
`

// syncDReserveConditionLeaves runs the Condition group: each leaf on its own
// connection and READ COMMITTED transaction, rolled back. The account is
// named by the leaf's place in the list (a condition's words are not a
// realm's or an agent's grammar).
func syncDReserveConditionLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("Condition", func(t *testing.T) {
		for i, name := range strings.Fields(syncDReserveConditionNames) {
			leaf(t, name, func(t *testing.T) {
				ctx := context.Background()
				account := fmt.Sprintf("fixture.Reserve.Condition.c%02d", i+1)
				conn, err := db.Conn(ctx)
				syncDAssert(t, err == nil, "reserve condition leaf database connection unavailable")
				defer func() { _ = conn.Close() }()
				tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
				syncDAssert(t, err == nil, "reserve condition leaf transaction did not begin")
				defer func() { _ = tx.Rollback() }()
				f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
				syncDSeed(t, tx, "reserve condition leaf fixture", f.account, f.realm, f.agent, "")
				syncDReserveConditionLeaf(f, name)
			})
		}
	})
}

// syncDReserveConditionFind is the exact lookup of one condition; a name the
// table does not hold is fatal.
func syncDReserveConditionFind(t *testing.T, name string) syncDReserveCondition {
	t.Helper()
	for _, c := range syncDReserveConditions {
		if c.name == name {
			return c
		}
	}
	t.Fatal("unknown reserve condition leaf: " + name)
	return syncDReserveCondition{}
}

func syncDReserveConditionLeaf(f syncDBindingFixture, name string) {
	c := syncDReserveConditionFind(f.t, name)
	// The leaf runs its own entry (A106, A115 B7).
	syncDAssert(f.t, c.name == name, name+": the condition leaf ran another entry")
	in := f.reserveReady(nil, name)
	a := f.reserveArgs(in)
	switch {
	case c.refused != nil:
		// Equal: the forge that would tell the removal apart is refused by
		// the named constraint; the healthy call is then accepted.
		f.rsvExec("refused forge savepoint failed", "SAVEPOINT sync_d_reserve_forge")
		var pgErr *pgconn.PgError
		err := c.refused(f)
		ok := errors.As(err, &pgErr) && pgErr.Code == c.state && pgErr.ConstraintName == c.constraint
		f.rsvExec("refused forge rollback failed", "ROLLBACK TO SAVEPOINT sync_d_reserve_forge")
		f.rsvExec("refused forge release failed", "RELEASE SAVEPOINT sync_d_reserve_forge")
		got := "no error"
		if pgErr != nil {
			got = pgErr.Code + " " + pgErr.ConstraintName
		}
		syncDAssert(f.t, ok, name+": the forge was not refused by "+c.state+" "+c.constraint+" (got "+got+")")
		if c.then != nil {
			c.then(f, a)
		}
		out := f.reserveAccepted(a, name+": the healthy call after the refused forge")
		syncDAssert(f.t, out.ordinal == 1 && f.reservePhase(name) == "reserved", name+": the healthy call after the refused forge did not reserve ordinal 1")
	case c.accept:
		c.forge(f)
		out := f.reserveAccepted(a, name+": rows of another key beside the stage's")
		syncDAssert(f.t, out.ordinal == 1 && f.reservePhase(name) == "reserved", name+": rows of another key beside the stage's did not leave ordinal 1 reserved")
	default:
		c.forge(f)
		f.reserveRefused(a, "D0003", syncDRsvNotExact, name+": the stage that this condition does not hold was not refused D0003")
	}
}

// syncDReserveR16 is R16's statement in the draft as one text without
// whitespace (CRLF and every other layout removed), and its count of
// single conditions: those led by AND, ON or WHERE, the counts compared with
// 1, and the four members of the built touch.
func syncDReserveR16(t *testing.T) (string, int) {
	t.Helper()
	raw, err := os.ReadFile("sync_admission_sql/0004_sync_application_admission.sql")
	syncDAssert(t, err == nil, "the draft is not readable for the condition table")
	src := string(raw)
	start := strings.Index(src, "-- R16 (SPEC3:707")
	syncDAssert(t, start >= 0, "the draft holds no R16")
	from := strings.Index(src[start:], "IF NOT EXISTS (")
	to := strings.Index(src[start:], "RAISE EXCEPTION 'sync admission reserve stage not exact'")
	syncDAssert(t, from >= 0 && to > from, "the draft's R16 statement is not where its comment is")
	text := strings.Join(strings.Fields(src[start+from:start+to]), " ")
	touch := strings.Index(text, "(t.semantic_effect->'touch') - 'updated_at' = pg_catalog.jsonb_build_object(")
	syncDAssert(t, touch >= 0, "the draft's R16 builds no touch")
	members := text[touch+len("(t.semantic_effect->'touch') - 'updated_at' = pg_catalog.jsonb_build_object("):]
	members = members[:strings.Index(members, ")")]
	conditions := strings.Count(text, " AND ") + strings.Count(text, " ON ") + strings.Count(text, " WHERE ") +
		strings.Count(text, ") <> 1") + (strings.Count(members, ",")+1)/2
	return strings.Join(strings.Fields(text), ""), conditions
}
