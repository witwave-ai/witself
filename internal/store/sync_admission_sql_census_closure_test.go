package store

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// Closure leaves added by the conjunct census of ruling A33. The two healthy
// source leaves commit with the v3 coverage trigger suspended (sourceClosure),
// so they prove the shape of the closure only and carry Shape in their names
// (A41).

const syncDCensusClosureAdditions = "InboundReceiptOperation InboundOutboxOperation InboundUnknownMode InboundOrdinalOverflow ReuseRefusalAccount ReuseRefusalOperation ReuseOriginalAccount ReuseOriginalOperation ReuseUnknownBranch SourceMemberOtherBundle SourceCounterOtherEpoch SourceSecondBundleShape SourceBoundAdmissionOperationShape"

// Operation identifiers used by exactly one leaf each, so that a mutant that
// drops an account conjunct cannot reach rows committed by healthy leaves.
const (
	syncDRefusalAccountOp  = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	syncDOriginalAccountOp = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
	syncDEarlierBundle     = "66666666666666666666666666666666"
)

// syncDCensusClosure reports whether it ran name and, for a healthy leaf, the
// committed row counts it expects.
func syncDCensusClosure(f syncDBindingFixture, name string) (string, bool) {
	var want, failure string
	switch name {
	case "SourceMemberOtherBundle", "SourceCounterOtherEpoch", "SourceSecondBundleShape", "SourceBoundAdmissionOperationShape":
		want, failure = f.censusSourceClosure(name)
	case "InboundReceiptOperation", "InboundOutboxOperation", "InboundUnknownMode", "InboundOrdinalOverflow":
		failure = f.censusInboundClosure(name)
	case "ReuseRefusalAccount", "ReuseRefusalOperation", "ReuseOriginalAccount", "ReuseOriginalOperation", "ReuseUnknownBranch":
		failure = f.censusReuseClosure(name)
	default:
		return "", false
	}
	err := f.tx.Commit()
	if want == "" {
		syncDAssert(f.t, syncTestSQLState(err) == "D0003", failure)
		return "", true
	}
	syncDAssert(f.t, err == nil, failure)
	f.censusSourcePostimage(name)
	return want, true
}

// operationInput inserts a terminal operation whose input commitment is input.
func (f syncDBindingFixture) operationInput(failure, op string, input []byte) {
	f.t.Helper()
	f.exec(failure, `INSERT INTO sync_operations(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		operation_kind,envelope_version,schema_version,protocol_version,comparison_key_id,input_commitment,admission_state,receipt_ref)
		VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',9,'preferences.put',
		1,1,1,'fixture-comparison',$4,'terminal',decode($2,'hex'))`, f.account, op, syncDMarker, input)
}

// reserve finishes the binding with a reservation of the given branch.
func (f syncDBindingFixture) reserve(failure, branch string, ordinal int64, previous, digest []byte) {
	f.t.Helper()
	field := "conflicting_commitment"
	if branch == "ordinary" {
		field = "input"
	}
	reservation, err := json.Marshal(map[string]string{
		"branch": branch, "stream": "fixture-stream", "ordinal": fmt.Sprint(ordinal), "previous_prefix": hex.EncodeToString(previous),
		"settled_at": syncDClosureTime, "comparison_key_id": "fixture-comparison", field: hex.EncodeToString(digest),
	})
	syncDAssert(f.t, err == nil, f.text(failure+": reservation encoding failed"))
	f.patch(failure, fmt.Sprintf(`{"phase":"done","reservation":%s}`, reservation))
}

// earlierBundle adds a second sealed bundle of the account whose only member
// is op at order 1.
func (f syncDBindingFixture) earlierBundle(op string) {
	f.t.Helper()
	f.exec("earlier bundle insert failed", `INSERT INTO sync_bundles(account_id,bundle_id,tx_id,capture_epoch,lifecycle_epoch,restore_marker,
		finalized,sealed,origin_class,semantic_effects,dependencies)
		VALUES ($1,decode($2,'hex'),$3,1,0,decode($4,'hex'),2,true,'original','[]','[]')`, f.account, syncDEarlierBundle, f.xid+1, syncDMarker)
	f.exec("earlier bundle member insert failed", `INSERT INTO sync_bundle_operations(account_id,bundle_id,member_order,operation_id,atomic_group)
		VALUES ($1,decode($2,'hex'),1,decode($3,'hex'),'preferences')`, f.account, syncDEarlierBundle, op)
}

func (f *syncDBindingFixture) censusSourceClosure(name string) (string, string) {
	f.t.Helper()
	f.bind("source")
	switch name {
	case "SourceMemberOtherBundle":
		// The bound bundle holds another operation; an earlier bundle of the
		// same account holds the bound operation at order 1.
		f.sourceClosure("SourceWrongMember")
		f.earlierBundle(syncDOp)
		return "", "bound operation in another bundle of the account matched instead of returning D0003"
	case "SourceCounterOtherEpoch":
		// The counter of the admission's epoch is not the candidate; the
		// counter of another epoch is.
		f.sourceClosure("SourceWrongCounter")
		f.exec("other epoch counter insert failed", "INSERT INTO sync_finalized_counter(account_id,capture_epoch,last_finalized) VALUES ($1,2,1)", f.account)
		return "", "finalization counter of another capture epoch matched instead of returning D0003"
	case "SourceSecondBundleShape":
		f.sourceClosure("SourceClosureShape")
		f.operation("earlier bundle operation insert failed", syncDPeerOp, "admitted", 2)
		f.earlierBundle(syncDPeerOp)
		return "0/2/1/2/2/1/0/0/0/0", "source closure beside an earlier bundle of the account was refused"
	default: // SourceBoundAdmissionOperationShape, built by the closure variant of that name
		f.sourceClosure("SourceBoundAdmissionOperation")
		return "0/2/1/1/1/1/0/0/0/0", "source admission naming the bound operation was refused"
	}
}

func (f syncDBindingFixture) censusSourcePostimage(name string) {
	f.t.Helper()
	var exact bool
	err := f.db.QueryRowContext(context.Background(), `SELECT EXISTS (
		SELECT FROM sync_tx_admissions a
		JOIN sync_bundles b USING (account_id,tx_id,capture_epoch,lifecycle_epoch,restore_marker)
		JOIN sync_bundle_operations m USING (account_id,bundle_id)
		WHERE a.account_id=$1 AND a.tx_id=$2 AND a.sealed AND b.finalized=1 AND m.member_order=1
			AND m.operation_id=decode($3,'hex')
			AND CASE WHEN $4 THEN a.operation_id=decode($3,'hex') ELSE a.operation_id IS NULL END)
		AND ($4 OR EXISTS (SELECT FROM sync_bundle_operations WHERE account_id=$1
			AND bundle_id=decode($5,'hex') AND operation_id=decode($6,'hex')))`,
		f.account, f.xid, syncDOp, name == "SourceBoundAdmissionOperationShape", syncDEarlierBundle, syncDPeerOp).Scan(&exact)
	syncDAssert(f.t, err == nil, "census source postimage lookup failed")
	syncDAssert(f.t, exact, "census source postimage rows mismatch")
}

func (f syncDBindingFixture) censusInboundClosure(name string) string {
	f.t.Helper()
	input := bytes.Repeat([]byte{0xcc}, 32)
	previous := make([]byte, 32)
	mode := "inbound"
	if name == "InboundUnknownMode" {
		mode = "foreign"
	}
	f.bindWithIssuer(mode, syncDOp, nil)
	switch name {
	case "InboundUnknownMode":
		f.inboundClosure("InboundHealthy", syncDOp)
		return "binding of an unknown mode with a complete inbound closure committed instead of returning D0003"
	case "InboundOrdinalOverflow":
		f.inboundClosure("InboundHealthy", syncDOp)
		f.patchPath("ordinal overflow patch failed", "{reservation,ordinal}", `"9999999999999999999"`)
		return "reservation ordinal beyond bigint did not return D0003"
	}
	// Both operations have receipts. InboundReceiptOperation: the second
	// operation's receipt sits at the reserved ordinal and the bound one at 5.
	// InboundOutboxOperation: the publication at the reserved ordinal names the
	// second operation.
	f.operation("bound operation insert failed", syncDOp, "terminal", 9)
	f.operation("second operation insert failed", syncDPeerOp, "terminal", 9)
	bound := f.codecRecord("bound receipt", syncDOp, "accepted", "applied", input, nil)
	second := f.codecRecord("second receipt", syncDPeerOp, "accepted", "applied", input, nil)
	boundOrdinal, secondOrdinal, wire := 5, 1, second.WireBytes()
	failure := "receipt of another operation at the reserved ordinal matched instead of returning D0003"
	if name == "InboundOutboxOperation" {
		boundOrdinal, secondOrdinal, wire = 1, 2, bound.WireBytes()
		failure = "outbox publication of another operation matched instead of returning D0003"
	}
	f.insertReceipt("bound receipt", syncDOp, "accepted", "applied", "fixture-stream", boundOrdinal, bound)
	f.insertReceipt("second receipt", syncDPeerOp, "accepted", "applied", "fixture-stream", secondOrdinal, second)
	f.outbox("reserved outbox member", syncDOp, input, previous, 1, name, false, wire, f.account)
	f.reserve("ordinary reservation patch failed", "ordinary", 1, previous, input)
	return failure
}

func (f syncDBindingFixture) censusReuseClosure(name string) string {
	f.t.Helper()
	input, conflict := bytes.Repeat([]byte{0xcc}, 32), bytes.Repeat([]byte{0xdd}, 32)
	op := syncDOp
	switch name {
	case "ReuseRefusalAccount":
		op = syncDRefusalAccountOp
	case "ReuseOriginalAccount":
		op = syncDOriginalAccountOp
	}
	f.bindWithIssuer("inbound", op, nil)
	f.operation("bound operation insert failed", op, "terminal", 9)
	record := f.codecRecord("bound receipt", op, "accepted", "applied", input, nil)
	f.insertReceipt("bound receipt", op, "accepted", "applied", "fixture-stream", 1, record)
	first := f.outbox("ordinary outbox member", op, input, make([]byte, 32), 1, name, false, record.WireBytes(), f.account)
	refusal := f.codecRecord("reuse refusal", op, "conflict", "operation_id_reuse", input, conflict)
	refusalAccount, refusalOp, stored, digest, branch := f.account, op, conflict, conflict, "reuse"
	var failure string
	switch name {
	case "ReuseRefusalAccount":
		// Only another account holds the refusal (with its own original).
		peer := f.peer("refusal account peer fixture")
		peer.operation("peer operation insert failed", op, "terminal", 9)
		peer.insertReceipt("peer receipt", op, "accepted", "applied", "fixture-stream", 1,
			peer.codecRecord("peer receipt", op, "accepted", "applied", input, nil))
		refusalAccount = peer.account
		failure = "reuse refusal held only by another account matched instead of returning D0003"
	case "ReuseRefusalOperation":
		// The refusal is for a second operation that has an original receipt.
		f.operation("second operation insert failed", syncDPeerOp, "terminal", 9)
		f.insertReceipt("second receipt", syncDPeerOp, "accepted", "applied", "fixture-stream", 3,
			f.codecRecord("second receipt", syncDPeerOp, "accepted", "applied", input, nil))
		refusalOp = syncDPeerOp
		failure = "reuse refusal of another operation matched instead of returning D0003"
	case "ReuseOriginalAccount":
		// The account's own original equals the conflicting commitment; another
		// account's original of the same operation differs.
		stored, digest = input, input
		peer := f.peer("original account peer fixture")
		peer.operationInput("peer operation insert failed", op, conflict)
		peer.insertReceipt("peer receipt", op, "accepted", "applied", "fixture-stream", 1,
			peer.codecRecord("peer receipt", op, "accepted", "applied", conflict, nil))
		failure = "original receipt of another account satisfied the reuse refusal instead of returning D0003"
	case "ReuseOriginalOperation":
		// The bound original equals the conflicting commitment; a second
		// operation's original in the account differs.
		stored, digest = input, input
		f.operationInput("second operation insert failed", syncDPeerOp, conflict)
		f.insertReceipt("second receipt", syncDPeerOp, "accepted", "applied", "fixture-stream", 3,
			f.codecRecord("second receipt", syncDPeerOp, "accepted", "applied", conflict, nil))
		failure = "original receipt of another operation satisfied the reuse refusal instead of returning D0003"
	case "ReuseUnknownBranch":
		branch = "foreign"
		failure = "reservation of an unknown branch with a complete reuse closure committed instead of returning D0003"
	}
	// A79: the row stores the bound issuer and the reserved coordinate, so
	// that only the leaf's own change refuses.
	f.exec("reuse refusal insert failed", `INSERT INTO sync_reuse_refusals
		(account_id,operation_id,comparison_key_id,conflicting_commitment,canonical_body,signed_bytes,retain_until,
		 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,signing_key_id,
		 acceptance_ordinal)
		VALUES ($1,decode($2,'hex'),'fixture-comparison',$3,$4,$5,'2026-04-01',
			'fixture-issuer',0,decode($6,'hex'),'fixture-stream','{"epoch":"0","scope":"account"}','fixture-key',2)`,
		refusalAccount, refusalOp, stored, refusal.BodyBytes(), refusal.SignatureBytes(), syncDMarker)
	f.outbox("reuse outbox member", op, digest, first.prefix, 2, name, true, refusal.WireBytes(), f.account)
	f.reserve("reuse reservation patch failed", branch, 2, first.prefix, digest)
	return failure
}
