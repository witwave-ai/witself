package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/witwave-ai/witself/internal/syncprotocol"
)

func syncDClosureLeaves(f syncDBindingFixture, name string) string {
	if want, ok := syncDCensusClosure(f, name); ok {
		return want
	}
	var want string
	var members []syncDOutboxMember
	if strings.HasPrefix(name, "Source") {
		f.bind("source")
		f.sourceClosure(name)
		if name == "SourceClosureShape" || name == "SourceMemberCountAccount" {
			want = "0/1/1/1/1/1/0/0/0/0"
		}
	} else {
		op := syncDOp
		if name == "InboundReceiptAccount" {
			// Keep the coordinate unique to the two accounts in this leaf.
			// Earlier healthy leaves have already committed their receipts.
			op = "77777777777777777777777777777777"
		}
		f.bindWithIssuer("inbound", op, f.closureIssuerOverride(name))
		members = f.inboundClosure(name, op)
		switch name {
		case "InboundHealthy", "InboundRefusalHealthy":
			want = "0/1/0/0/0/0/1/1/0/0"
		case "ReuseHealthy":
			want = "0/1/0/0/0/0/1/2/1/0"
		}
	}
	err := f.tx.Commit()
	if want == "" {
		failure := syncDClosureFailures[name]
		if failure == "" {
			failure = "incomplete closure commit did not return D0003"
		}
		syncDAssert(f.t, syncTestSQLState(err) == "D0003", failure)
	} else {
		failure := "complete closure commit failed"
		if name == "SourceMemberCountAccount" {
			failure = "source closure counted the other account's member"
		}
		syncDAssert(f.t, err == nil, failure)
		f.assertClosurePostimage(name, members)
	}
	return want
}

func (f syncDBindingFixture) sourceClosure(name string) {
	f.t.Helper()
	// The v3 coverage trigger verifies a real domain write. This owner fixture
	// seeds later source transition rows without scheduling that predecessor trigger.
	f.exec("source closure fixture could not suspend the coverage trigger", "ALTER TABLE sync_tx_admissions DISABLE TRIGGER sync_tx_coverage")
	member, class, backend, position, order := syncDOp, "original", f.pid, 1, 1
	admissionTx, bundleTx := f.xid, f.xid
	admissionCapture, bundleCapture := 1, 1
	admissionLifecycle, bundleLifecycle := 0, 0
	admissionMarker, bundleMarker := syncDMarker, syncDMarker
	const peerMarker = "55555555555555555555555555555555"
	principal, capability, prior, counter, group := "", "preferences.put", 0, 1, "preferences"
	var admissionOp, admissionGroup any
	admissionAccount, bundleAccount, counterAccount := f.account, f.account, f.account
	needsPeer := strings.HasSuffix(name, "Account")
	peer := f
	if needsPeer {
		peer.account, peer.realm, peer.agent, peer.site = f.account+".peer", f.realm+".peer", f.agent+".peer", "peer"
		syncDSeed(f.t, f.tx, "source peer fixture", peer.account, peer.realm, peer.agent, "")
	}
	switch name {
	case "SourceWrongMember":
		member = syncDPeerOp
	case "SourceWrongPosition":
		position = 2
	case "SourceWrongBackend":
		backend++
	case "SourceReplay":
		class = "replay"
	case "SourceWrongOrder":
		order = 2
	case "SourceOtherTx":
		admissionTx, bundleTx = f.xid+1, f.xid+1
	case "SourceOtherPrincipal":
		principal = "fixture-other"
	case "SourceOtherCapability":
		capability = "fixture-alternate"
	case "SourceWrongAdmissionOperation":
		admissionOp, admissionGroup = syncDPeerOp, "preferences"
	case "SourceBoundAdmissionOperation":
		admissionOp, admissionGroup = syncDOp, "preferences"
	case "SourceWrongFence":
		admissionCapture, bundleCapture = 2, 2
	case "SourceWrongLifecycleFence":
		admissionLifecycle, bundleLifecycle = 1, 1
	case "SourceWrongRestoreFence":
		admissionMarker, bundleMarker = peerMarker, peerMarker
	case "SourceWrongBundleTx":
		bundleTx++
	case "SourceWrongBundleCapture":
		bundleCapture++
	case "SourceWrongBundleLifecycle":
		bundleLifecycle++
	case "SourceWrongBundleRestore":
		bundleMarker = peerMarker
	case "SourceWrongCounter":
		counter++
	case "SourcePriorMismatch":
		prior++
	case "SourceWrongGroup":
		group = "fixture-alternate"
	case "SourceAdmissionAccount":
		admissionAccount, bundleAccount, counterAccount = peer.account, peer.account, peer.account
	case "SourceBundleAccount":
		bundleAccount = peer.account
	case "SourceCounterAccount":
		counterAccount = peer.account
	case "SourceMemberLookupAccount":
		member = syncDPeerOp
	}
	f.operation("source bound operation insert failed", syncDOp, "admitted", 1)
	if member == syncDPeerOp || name == "SourceExtraMember" || admissionOp != nil {
		f.operation("source second operation insert failed", syncDPeerOp, "admitted", 2)
	}
	if needsPeer {
		peer.operation("source peer operation insert failed", syncDOp, "admitted", 1)
	}
	if name != "SourceMissingAdmission" {
		f.exec("source closure fixture admission insert failed", `INSERT INTO sync_tx_admissions(account_id,tx_id,capability,lifecycle_epoch,restore_marker,capture_epoch,
			sealed,prior_finalized,database_principal,backend_pid,operation_id,atomic_group)
			VALUES ($1,$2,$3,$4,decode($5,'hex'),$6,$7,$8,coalesce(nullif($9,''),session_user),$10,decode($11,'hex'),$12)`,
			admissionAccount, admissionTx, capability, admissionLifecycle, admissionMarker, admissionCapture,
			name != "SourceUnsealed", prior, principal, backend, admissionOp, admissionGroup)
	}
	f.exec("source closure fixture could not restore the coverage trigger", "ALTER TABLE sync_tx_admissions ENABLE TRIGGER sync_tx_coverage")
	insertBundle := func(account, failure string) {
		f.exec(failure, `INSERT INTO sync_bundles(account_id,bundle_id,tx_id,capture_epoch,lifecycle_epoch,restore_marker,
			finalized,sealed,origin_class,semantic_effects,dependencies)
			VALUES ($1,decode($2,'hex'),$3,$4,$5,decode($6,'hex'),$7,true,$8,'[]','[]')`,
			account, syncDMarker, bundleTx, bundleCapture, bundleLifecycle, bundleMarker, position, class)
	}
	insertBundle(bundleAccount, "source closure bundle insert failed")
	insertMember := func(account, op string, ord int, failure string) {
		f.exec(failure, `INSERT INTO sync_bundle_operations(account_id,bundle_id,member_order,operation_id,atomic_group)
			VALUES ($1,decode($2,'hex'),$3,decode($4,'hex'),$5)`, account, syncDMarker, ord, op, group)
	}
	insertMember(bundleAccount, member, order, "source closure member insert failed")
	if name == "SourceExtraMember" {
		insertMember(bundleAccount, syncDPeerOp, 2, "source closure extra member insert failed")
	}
	if name == "SourceMemberCountAccount" || name == "SourceMemberLookupAccount" {
		insertBundle(peer.account, "source closure peer bundle insert failed")
		insertMember(peer.account, syncDOp, 1, "source closure peer member insert failed")
	}
	f.exec("source closure fixture counter insert failed", "INSERT INTO sync_finalized_counter(account_id,capture_epoch,last_finalized) VALUES ($1,$2,$3)", counterAccount, admissionCapture, counter)
	f.patch("source closure done patch failed", `{"phase":"done"}`)
}

func (f syncDBindingFixture) inboundClosure(name, op string) []syncDOutboxMember {
	f.t.Helper()
	if name == "InboundWrongReceipt" {
		op = syncDPeerOp
	}
	existingReceipt := f.realOpen && strings.HasPrefix(name, "Reuse")
	if !existingReceipt {
		f.operation("inbound bound operation insert failed", op, "terminal", 9)
	}
	status, reason := "accepted", "applied"
	if name == "InboundRefusalHealthy" {
		status, reason = "rejected", "invalid_envelope"
	}
	input := bytes.Repeat([]byte{0xcc}, 32)
	conflict := bytes.Repeat([]byte{0xdd}, 32)
	ordinary := f.codecRecord("ordinary receipt", op, status, reason, input, nil)
	receiptStream, receiptOrdinal := "fixture-stream", 1
	if name == "InboundReceiptStream" {
		receiptStream = "fixture-other-stream"
	}
	if name == "InboundReceiptOrdinal" || name == "InboundReceiptAccount" {
		receiptOrdinal = 2
	}
	if name != "InboundMissingReceipt" && !existingReceipt {
		epoch := `{"epoch":"0","scope":"account"}`
		if name == "InboundReceiptIssuerAuthorityEpochRespelled" {
			// A80 (N-trigger-json): the bound issuer's object with its keys in
			// the other order; equal as JSON, not as text.
			epoch = `{"scope":"account","epoch":"0"}`
		}
		f.insertReceiptEpoch("ordinary receipt", op, status, reason, receiptStream, receiptOrdinal, ordinary, epoch)
	}
	storageAccount := f.account
	if name == "InboundReceiptAccount" || name == "InboundOutboxAccount" {
		peer := f
		peer.account, peer.realm, peer.agent, peer.site = f.account+".peer", f.realm+".peer", f.agent+".peer", "peer"
		syncDSeed(f.t, f.tx, "inbound peer fixture", peer.account, peer.realm, peer.agent, "")
		peer.operation("inbound peer operation insert failed", op, "terminal", 9)
		peerRecord := peer.codecRecord("peer receipt", op, status, reason, input, nil)
		peer.insertReceipt("peer receipt", op, status, reason, "fixture-stream", 1, peerRecord)
		if name == "InboundReceiptAccount" {
			ordinary = peerRecord
		} else {
			storageAccount = peer.account
		}
	}
	previous := make([]byte, 32)
	if name == "InboundReservationPreviousPrefix" {
		previous[0] = 0xab
	}
	digest := input
	if name == "InboundReceiptInputCommitment" {
		digest = conflict
	}
	branch, field, ordinal := "ordinary", "input", int64(1)
	var members []syncDOutboxMember
	switch name {
	case "InboundMissingReceipt", "InboundMissingOutbox":
	default:
		member := f.outbox("ordinary outbox member", op, digest, previous, ordinal, name, false, ordinary.WireBytes(), storageAccount)
		members = append(members, member)
		if strings.HasPrefix(name, "Reuse") {
			previous, digest, ordinal = member.prefix, conflict, 2
			branch, field = "reuse", "conflicting_commitment"
			refusal := f.codecRecord("reuse refusal", op, "conflict", "operation_id_reuse", input, conflict)
			storedDigest := conflict
			switch name {
			case "ReuseWrongCommitment":
				storedDigest = bytes.Repeat([]byte{0xee}, 32)
			case "ReuseEqualCommitment":
				storedDigest, digest = input, input
			}
			if name != "ReuseMissingRefusal" {
				// A79: the row stores the bound issuer and the reserved
				// coordinate (fixture-stream, 2), unless the leaf changes one.
				at := f.closureRefusalAt(name)
				f.exec("reuse refusal fixture insert failed", `INSERT INTO sync_reuse_refusals
					(account_id,operation_id,comparison_key_id,conflicting_commitment,canonical_body,signed_bytes,retain_until,
					 issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,signing_key_id,
					 acceptance_ordinal)
					VALUES ($1,decode($2,'hex'),'fixture-comparison',$3,$4,$5,'2026-04-01',$6,$7,decode($8,'hex'),$9,$10,$11,$12)`,
					f.account, op, storedDigest, refusal.BodyBytes(), refusal.SignatureBytes(),
					at.issuer, at.lifecycle, at.marker, at.stream, at.epoch, at.key, at.ordinal)
			}
			if name != "ReuseMissingOutbox" {
				members = append(members, f.outbox("reuse outbox member", op, digest, previous, ordinal, name, true, refusal.WireBytes(), f.account))
			}
		}
	}
	stream, settledAt, comparison := "fixture-stream", syncDClosureTime, "fixture-comparison"
	ordinalText, previousText := fmt.Sprint(ordinal), hex.EncodeToString(previous)
	switch name {
	case "InboundReceiptSettledAt":
		settledAt = "2030-01-01T00:00:00Z"
	case "InboundReceiptComparisonKey", "ReuseWrongComparisonKey":
		comparison = "fixture-other-comparison"
	case "InboundReservationOrdinal":
		ordinalText = "01"
	case "InboundReservationPreviousPrefix":
		previousText = strings.ToUpper(previousText)
	}

	reservation, err := json.Marshal(map[string]string{
		"branch": branch, "stream": stream, "ordinal": ordinalText, "previous_prefix": previousText,
		"settled_at": settledAt, "comparison_key_id": comparison, field: hex.EncodeToString(digest),
	})
	syncDAssert(f.t, err == nil, "closure reservation fixture encoding failed")
	f.patch("inbound closure reservation patch failed", fmt.Sprintf(`{"phase":"done","reservation":%s}`, reservation))
	return members
}

func (f syncDBindingFixture) insertReceipt(site, op, status, reason, stream string, ordinal int, record syncDCodecRecord) {
	f.t.Helper()
	f.insertReceiptEpoch(site, op, status, reason, stream, ordinal, record, `{"epoch":"0","scope":"account"}`)
}

// insertReceiptEpoch is insertReceipt with the receipt's stored authority-epoch
// text given (A80: the completion trigger compares it with the bound issuer's
// as text).
func (f syncDBindingFixture) insertReceiptEpoch(site, op, status, reason, stream string, ordinal int, record syncDCodecRecord,
	epoch string) {
	f.t.Helper()
	// A second receipt of the same account and stream shares its verifier row.
	f.exec(site+": verifier history insert failed", `INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		VALUES ($1,'fixture-issuer',$2,'fixture-key',decode(repeat('55',32),'hex'),'2026-01-01') ON CONFLICT DO NOTHING`, f.account, stream)
	f.exec(site+": receipt insert failed", `INSERT INTO sync_receipts(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,acceptance_ordinal,
		comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,canonical_body,signed_bytes,settled_at,retain_until)
		SELECT account_id,operation_id,0,original_restore_marker,1,'installation','replica','lineage',9,
		'fixture-issuer',0,original_restore_marker,$2,$11,$3,
		comparison_key_id,input_commitment,$4,$5,$6,'fixture-key',$7,$8,
		$9::timestamptz,$9::timestamptz+interval '37 days'
		FROM sync_operations WHERE account_id=$1 AND operation_id=decode($10,'hex')`, f.account, stream, ordinal,
		status, reason, record.causal, record.BodyBytes(), record.SignatureBytes(), syncDStoredTime, op, epoch)
}

type syncDOutboxMember struct {
	ordinal            int64
	prefix, descriptor []byte
}

func (f syncDBindingFixture) outbox(site, op string, digest, previous []byte, ordinal int64, variation string, reuse bool, wire []byte, storageAccount string) syncDOutboxMember {
	f.t.Helper()
	opBytes, err := hex.DecodeString(op)
	syncDAssert(f.t, err == nil, f.text(site+": outbox operation identifier is invalid"))
	wireHash := sha256.Sum256(wire)
	descriptor := []byte{1, 0}
	if reuse {
		descriptor[1] = 1
	}
	for _, part := range [][]byte{previous, opBytes, digest, wireHash[:]} {
		descriptor = append(descriptor, part...)
	}
	payload := []byte("witself.sync.receipt-prefix.v1\x00")
	for _, field := range []string{f.account, "fixture-stream"} {
		payload = binary.BigEndian.AppendUint64(payload, uint64(len(field)))
		payload = append(payload, field...)
	}
	payload = append(binary.BigEndian.AppendUint64(payload, uint64(ordinal)), descriptor...)
	prefix := sha256.Sum256(payload)
	stream, proof, storedOp := "fixture-stream", "receipt", op
	switch variation {
	case "InboundOutboxOperation":
		// The publication at the reserved ordinal names a second operation.
		storedOp = syncDPeerOp
	case "InboundOutboxStream":
		stream = "fixture-other-stream"
	case "InboundOutboxProofKind":
		proof = "control"
	case "InboundWrongOrdinal":
		ordinal++
	case "InboundWrongDescriptor":
		descriptor[len(descriptor)-1] ^= 1
	case "InboundWrongPrefix":
		prefix[0] ^= 1
	case "ReuseWrongPrefix":
		if reuse {
			prefix[0] ^= 1
		}
	}
	f.exec(site+": outbox insert failed", `INSERT INTO sync_publication_outbox
		(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members,operation_id,proof_kind,state)
		VALUES ($1,$2,$3,$4,$5,decode($6,'hex'),$7,'pending')`, storageAccount, stream, ordinal, prefix[:], descriptor, storedOp, proof)
	return syncDOutboxMember{ordinal: ordinal, prefix: prefix[:], descriptor: descriptor}
}

func (f syncDBindingFixture) assertClosurePostimage(name string, members []syncDOutboxMember) {
	f.t.Helper()
	ctx := context.Background()
	var exact bool
	if name == "SourceClosureShape" || name == "SourceMemberCountAccount" {
		err := f.db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT FROM sync_tx_admissions a
			JOIN sync_bundles b USING (account_id,tx_id,capture_epoch,lifecycle_epoch,restore_marker)
			JOIN sync_bundle_operations m USING (account_id,bundle_id)
			JOIN sync_finalized_counter n USING (account_id,capture_epoch)
			WHERE a.account_id=$1 AND a.tx_id=$2 AND a.backend_pid=$3 AND a.database_principal=session_user
				AND a.capability='preferences.put' AND a.sealed AND a.prior_finalized=0 AND a.operation_id IS NULL
				AND a.lifecycle_epoch=0 AND a.restore_marker=decode($4,'hex') AND a.capture_epoch=1
				AND b.bundle_id=decode($4,'hex') AND b.origin_class='original' AND b.sealed
				AND b.finalized=1 AND n.last_finalized=1 AND m.atomic_group='preferences'
				AND m.member_order=1 AND m.operation_id=decode($5,'hex'))`,
			f.account, f.xid, f.pid, syncDMarker, syncDOp).Scan(&exact)
		syncDAssert(f.t, err == nil && exact, "committed source closure rows mismatch")
		return
	}
	status, reason := "accepted", "applied"
	if name == "InboundRefusalHealthy" {
		status, reason = "rejected", "invalid_envelope"
	}
	err := f.db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT FROM sync_receipts WHERE account_id=$1 AND operation_id=decode($2,'hex')
			AND authority_stream='fixture-stream' AND acceptance_ordinal=1 AND settled_at=$3::timestamptz
			AND issuer_id='fixture-issuer' AND issuer_lifecycle_epoch=0 AND issuer_restore_marker=decode($4,'hex')
			AND issuer_authority_epoch='{"epoch":"0","scope":"account"}' AND signing_key_id='fixture-key'
			AND comparison_key_id='fixture-comparison' AND input_commitment=decode(repeat('cc',32),'hex')
			AND status=$5 AND reason=$6)`, f.account, syncDOp, syncDClosureTime, syncDMarker, status, reason).Scan(&exact)
	syncDAssert(f.t, err == nil && exact, "committed receipt fields mismatch")
	for _, member := range members {
		err := f.db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT FROM sync_publication_outbox WHERE account_id=$1 AND operation_id=decode($2,'hex')
				AND issuer_stream='fixture-stream' AND through_ordinal=$3 AND proof_kind='receipt'
				AND state='pending' AND witness_proof_ref IS NULL AND prefix_commitment=$4 AND prefix_members=$5)`,
			f.account, syncDOp, member.ordinal, member.prefix, member.descriptor).Scan(&exact)
		syncDAssert(f.t, err == nil && exact, "committed outbox prefix or descriptor mismatch")
	}
	if name == "ReuseHealthy" {
		err := f.db.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT FROM sync_reuse_refusals WHERE account_id=$1 AND operation_id=decode($2,'hex')
				AND comparison_key_id='fixture-comparison' AND conflicting_commitment=decode(repeat('dd',32),'hex'))`,
			f.account, syncDOp).Scan(&exact)
		syncDAssert(f.t, err == nil && exact, "committed reuse refusal fields mismatch")
	}
}

type syncDWireRecord interface {
	BodyBytes() []byte
	SignatureBytes() []byte
	WireBytes() []byte
}

type syncDCodecRecord struct {
	syncDWireRecord
	causal []byte
}

func (f syncDBindingFixture) codecRecord(site, op, status, reason string, input, conflict []byte) syncDCodecRecord {
	f.t.Helper()
	return f.codecRecordWithOrigin(site, op, status, reason, input, conflict, f.openInput("inbound").incoming)
}

func (f syncDBindingFixture) codecRecordWithOrigin(site, op, status, reason string, input, conflict []byte, origin syncDOpenObject) syncDCodecRecord {
	f.t.Helper()
	opID, restore := op, syncDMarker
	const actionTime = "2026-01-01T00:00:00.000000000Z"
	subject := map[string]any{
		"envelope_version": 1, "schema_version": 1, "protocol_version": 1,
		"family": "preferences", "kind": "preferences.put",
		"context": map[string]any{
			"account_id": f.account, "realm_id": f.realm, "agent_id": f.agent,
			"operation_id": opID, "capture_epoch": origin["original_capture_epoch"],
			"incarnation": map[string]any{"lifecycle_epoch": origin["original_lifecycle_epoch"], "restore_marker": origin["original_restore_marker"]},
			"origin": map[string]any{
				"installation_id": origin["original_installation"], "replica_id": origin["original_replica"],
				"write_lineage_id": origin["original_write_lineage"], "origin_sequence": origin["original_sequence"],
			},
			"actor": map[string]string{
				"principal_kind": "agent", "principal_id": f.agent, "agent_id": f.agent,
				"access_profile": "full", "policy_revision_id": "fixture-policy",
				"enrollment_generation_id": "fixture-enrollment", "grant_id": "fixture-grant",
			},
			"actions": []map[string]string{{
				"action_id": opID, "kind": "preferences.put", "occurred_at": actionTime,
			}},
		},
	}
	body := map[string]any{
		"receipt_version": 1, "subject": subject, "comparison_key_id": "fixture-comparison",
		"issuer": map[string]any{
			"authority_epoch":  map[string]string{"epoch": "0", "scope": "account"},
			"authority_stream": "fixture-stream", "issuer_id": "fixture-issuer", "signing_key_id": "fixture-key",
			"incarnation": map[string]string{"lifecycle_epoch": "0", "restore_marker": restore},
		},
		"status": status, "reason": reason,
	}
	var causal map[string]any
	commitment := base64.RawURLEncoding.EncodeToString(input)
	switch {
	case conflict != nil:
		causal = map[string]any{"kind": reason}
		body["original_input_commitment"] = commitment
		body["conflicting_commitment"] = base64.RawURLEncoding.EncodeToString(conflict)
		body["record_kind"], body["acceptance_ordinal"] = "operation_reuse_refusal", "2"
	default:
		body["record_kind"], body["acceptance_ordinal"] = "operation_receipt", "1"
		body["input_commitment"] = commitment
		if status == "accepted" {
			causal = map[string]any{"kind": "preference_revision", "object_generation": restore, "operation_id": opID}
			body["result_commitment"] = commitment
		} else {
			causal = map[string]any{"kind": "refusal", "expected": nil, "observed": nil, "dependencies": []any{}}
			body["result_commitment"] = nil
		}
	}
	body["causal_result"] = causal
	raw, err := json.Marshal(body)
	syncDAssert(f.t, err == nil, f.text(site+": codec fixture body encoding failed"))
	causalBytes, err := json.Marshal(causal)
	syncDAssert(f.t, err == nil, f.text(site+": codec fixture causal result encoding failed"))
	signature := bytes.Repeat([]byte{0xfb, 0xff, 0xbf}, 22)[:64]
	str := base64.StdEncoding.EncodeToString(signature)
	syncDAssert(f.t, strings.Contains(str, "+") && strings.Contains(str, "/"), f.text(site+": fixture signature does not exercise both URL alphabet substitutions"))
	limits := syncprotocol.Limits{
		MaxInputBytes: 8192, MaxCanonicalBytes: 8192, MaxDepth: 16, MaxNodes: 512,
		MaxContainerMembers: 64, MaxStringBytes: 512, MaxNumberBytes: 32,
		MaxCoefficientDigits: 32, MaxAbsExponent: 32,
	}
	if conflict != nil {
		record, err := syncprotocol.ParseSignedReuseRefusal(raw, signature, limits)
		syncDAssert(f.t, err == nil, f.text(site+": reuse fixture body did not round-trip through the codec"))
		return syncDCodecRecord{record, causalBytes}
	}
	record, err := syncprotocol.ParseSignedReceipt(raw, signature, limits)
	syncDAssert(f.t, err == nil, f.text(site+": receipt fixture body did not round-trip through the codec"))
	return syncDCodecRecord{record, causalBytes}
}

func (f syncDBindingFixture) closureIssuerOverride(name string) any {
	issuer := map[string]string{
		"issuer_id": "fixture-issuer", "issuer_lifecycle_epoch": "0",
		"issuer_restore_marker": syncDMarker, "authority_stream": "fixture-stream",
		"issuer_authority_epoch": `{"epoch":"0","scope":"account"}`, "signing_key_id": "fixture-key",
	}
	switch name {
	case "InboundReceiptIssuerID", "ReuseRefusalIssuerID":
		issuer["issuer_id"] = "fixture-other-issuer"
	case "InboundReceiptIssuerLifecycle", "ReuseRefusalIssuerLifecycle":
		issuer["issuer_lifecycle_epoch"] = "1"
	case "InboundReceiptIssuerRestore", "ReuseRefusalIssuerRestore":
		issuer["issuer_restore_marker"] = strings.Repeat("55", 16)
	case "InboundReceiptIssuerAuthorityEpoch", "ReuseRefusalIssuerAuthorityEpoch":
		issuer["issuer_authority_epoch"] = `{"epoch":"1","scope":"account"}`
	case "InboundReceiptSigningKey", "ReuseRefusalSigningKey":
		issuer["signing_key_id"] = "fixture-other-key"
	case "InboundReservationStream":
		// Keep receipt and outbox matching the reservation itself.
		issuer["authority_stream"] = "fixture-other-stream"
	default:
		return nil
	}
	issuerBytes, err := json.Marshal(issuer)
	syncDAssert(f.t, err == nil, "closure issuer fixture encoding failed")
	return string(issuerBytes)
}

const syncDClosureAdditions = "SourceOtherTx SourceOtherPrincipal SourceOtherCapability SourceWrongAdmissionOperation SourceWrongFence SourceWrongLifecycleFence SourceWrongRestoreFence SourceWrongBundleTx SourceWrongBundleCapture SourceWrongBundleLifecycle SourceWrongBundleRestore SourceWrongCounter SourcePriorMismatch SourceWrongGroup SourceAdmissionAccount SourceBundleAccount SourceCounterAccount SourceMemberCountAccount SourceMemberLookupAccount InboundReceiptStream InboundReceiptOrdinal InboundReceiptSettledAt InboundReceiptIssuerID InboundReceiptIssuerLifecycle InboundReceiptIssuerRestore InboundReceiptIssuerAuthorityEpoch InboundReceiptSigningKey InboundReceiptComparisonKey InboundReceiptInputCommitment InboundReceiptAccount InboundOutboxAccount InboundOutboxStream InboundOutboxProofKind InboundReservationStream InboundReservationOrdinal InboundReservationPreviousPrefix ReuseWrongCommitment ReuseWrongComparisonKey ReuseEqualCommitment"

var syncDClosureFailures = map[string]string{
	// A79: the refusal row written in the binding against the binding.
	"ReuseRefusalStream":                 "reuse refusal stored on another stream than the reservation's matched instead of returning D0003",
	"ReuseRefusalOrdinal":                "reuse refusal stored at another ordinal than the reservation's matched instead of returning D0003",
	"ReuseRefusalIssuerID":               "reuse refusal of another issuer identity than the bound issuer matched instead of returning D0003",
	"ReuseRefusalIssuerLifecycle":        "reuse refusal of another issuer lifecycle epoch than the bound issuer matched instead of returning D0003",
	"ReuseRefusalIssuerRestore":          "reuse refusal of another issuer restore marker than the bound issuer matched instead of returning D0003",
	"ReuseRefusalIssuerAuthorityEpoch":   "reuse refusal of another issuer authority epoch than the bound issuer matched instead of returning D0003",
	"ReuseRefusalSigningKey":             "reuse refusal under another signing key than the bound issuer's matched instead of returning D0003",
	"SourceOtherTx":                      "another source transaction matched the binding instead of returning D0003",
	"SourceOtherPrincipal":               "another source principal matched the binding instead of returning D0003",
	"SourceOtherCapability":              "another source capability matched the binding instead of returning D0003",
	"SourceWrongAdmissionOperation":      "another admitted operation matched the source binding instead of returning D0003",
	"SourceWrongFence":                   "source admission at another capture epoch matched instead of returning D0003",
	"SourceWrongLifecycleFence":          "source admission at another lifecycle epoch matched instead of returning D0003",
	"SourceWrongRestoreFence":            "source admission at another restore marker matched instead of returning D0003",
	"SourceWrongBundleTx":                "source bundle in another transaction matched instead of returning D0003",
	"SourceWrongBundleCapture":           "source bundle at another capture epoch matched instead of returning D0003",
	"SourceWrongBundleLifecycle":         "source bundle at another lifecycle epoch matched instead of returning D0003",
	"SourceWrongBundleRestore":           "source bundle at another restore marker matched instead of returning D0003",
	"SourceWrongCounter":                 "source counter at the wrong finalization matched instead of returning D0003",
	"SourcePriorMismatch":                "source admission with the wrong prior finalization matched instead of returning D0003",
	"SourceWrongGroup":                   "source bundle member in another atomic group matched instead of returning D0003",
	"SourceAdmissionAccount":             "source admission for another account matched instead of returning D0003",
	"SourceBundleAccount":                "source bundle for another account matched instead of returning D0003",
	"SourceCounterAccount":               "source finalization counter for another account matched instead of returning D0003",
	"SourceMemberLookupAccount":          "source member lookup accepted another account instead of returning D0003",
	"InboundReceiptStream":               "ordinary receipt at another authority stream matched instead of returning D0003",
	"InboundReceiptOrdinal":              "ordinary receipt at another acceptance ordinal matched instead of returning D0003",
	"InboundReceiptSettledAt":            "ordinary receipt with another settlement time matched instead of returning D0003",
	"InboundReceiptIssuerID":             "ordinary receipt with another issuer identifier matched instead of returning D0003",
	"InboundReceiptIssuerLifecycle":      "ordinary receipt with another issuer lifecycle matched instead of returning D0003",
	"InboundReceiptIssuerRestore":        "ordinary receipt with another issuer restore marker matched instead of returning D0003",
	"InboundReceiptIssuerAuthorityEpoch": "ordinary receipt with another authority epoch matched instead of returning D0003",
	"InboundReceiptSigningKey":           "ordinary receipt with another signing key matched instead of returning D0003",
	"InboundReceiptComparisonKey":        "ordinary receipt with another comparison key matched instead of returning D0003",
	"InboundReceiptInputCommitment":      "ordinary receipt with another input commitment matched instead of returning D0003",
	"InboundReceiptAccount":              "ordinary receipt for another account matched instead of returning D0003",
	"InboundOutboxAccount":               "outbox publication for another account matched instead of returning D0003",
	"InboundOutboxStream":                "outbox publication at another authority stream matched instead of returning D0003",
	"InboundOutboxProofKind":             "outbox publication with another proof kind matched instead of returning D0003",
	"InboundReservationStream":           "reservation stream different from its issuer matched instead of returning D0003",
	"InboundReservationOrdinal":          "reservation with noncanonical acceptance ordinal matched instead of returning D0003",
	"InboundReservationPreviousPrefix":   "reservation with noncanonical previous prefix matched instead of returning D0003",
	"ReuseWrongCommitment":               "reuse refusal at another conflicting commitment matched instead of returning D0003",
	"ReuseWrongComparisonKey":            "reuse refusal under another comparison key matched instead of returning D0003",
	"ReuseEqualCommitment":               "reuse refusal with an equal commitment matched instead of returning D0003",
	// A80 (N-trigger-json): the authority epoch is compared as text.
	"ReuseRefusalIssuerAuthorityEpochRespelled":   "reuse refusal whose authority epoch is the bound issuer's object respelled matched instead of returning D0003",
	"InboundReceiptIssuerAuthorityEpochRespelled": "ordinary receipt whose authority epoch is the bound issuer's object respelled matched instead of returning D0003",
}
