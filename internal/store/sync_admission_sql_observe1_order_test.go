package store

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Order leaves of sync_d_observe (A82, A85, A86 (3), A87). A holder session
// keeps a row FOR UPDATE. In the Refused group it holds the row of the
// caller's first lock, and the caller, under a bounded lock_timeout, is
// refused at once with the check's own SQLSTATE and message: a refusal placed
// after that lock would wait and end in 55P03. In the Sequence group the
// caller waits at the held row; a probe then finds every row the sheet orders
// before it held by the caller and every row after it free; when the holder
// ends, the caller answers collision.

const syncDObserveOrderPaths = `
TestSyncDAdmissionSQL/Observe/Refused/Purpose
TestSyncDAdmissionSQL/Observe/Refused/TargetMissing
TestSyncDAdmissionSQL/Observe/Refused/ModeMismatch
TestSyncDAdmissionSQL/Observe/Refused/TargetOnly
TestSyncDAdmissionSQL/Observe/Refused/Terminal
TestSyncDAdmissionSQL/Observe/Refused/DispositionCorrupt
TestSyncDAdmissionSQL/Observe/Refused/OtherTarget
TestSyncDAdmissionSQL/Observe/Refused/PhaseClosed
TestSyncDAdmissionSQL/Observe/Refused/RecordOutsideOpening
TestSyncDAdmissionSQL/Observe/Refused/RecordWithoutCollision
TestSyncDAdmissionSQL/Observe/Refused/AfterObserveOtherTarget
TestSyncDAdmissionSQL/Observe/Refused/AfterObserveOtherPurpose
TestSyncDAdmissionSQL/Observe/Refused/RecordCorrupt
TestSyncDAdmissionSQL/Observe/Refused/IncomingCorrupt
TestSyncDAdmissionSQL/Observe/Refused/CollisionCorrupt
TestSyncDAdmissionSQL/Observe/Refused/IssuerCorrupt
TestSyncDAdmissionSQL/Observe/Refused/ReentryTakesNoLock
TestSyncDAdmissionSQL/Observe/Refused/Unbound
TestSyncDAdmissionSQL/Observe/Refused/ModeUnknown
TestSyncDAdmissionSQL/Observe/Refused/InboundSourcePurpose
TestSyncDAdmissionSQL/Observe/Refused/NoNewRight
TestSyncDAdmissionSQL/Observe/Refused/NoInspectRight
TestSyncDAdmissionSQL/Observe/Refused/NotJSON
TestSyncDAdmissionSQL/Observe/Refused/RecordInInitialPhase
TestSyncDAdmissionSQL/Observe/Refused/ObservedWithoutRecord
TestSyncDAdmissionSQL/Observe/Refused/SourceDispositionCorrupt
TestSyncDAdmissionSQL/Observe/Sequence/HoldAgent
TestSyncDAdmissionSQL/Observe/Sequence/HoldPreference
TestSyncDAdmissionSQL/Observe/Sequence/HoldSourceIncarnation
TestSyncDAdmissionSQL/Observe/Sequence/HoldVerifier
TestSyncDAdmissionSQL/Observe/Sequence/MarkerOrigFirst
TestSyncDAdmissionSQL/Observe/Sequence/MarkerIssuerFirst
TestSyncDAdmissionSQL/Observe/Sequence/LifecycleOrigFirst
TestSyncDAdmissionSQL/Observe/Sequence/LifecycleIssuerFirst`

const syncDObserveRefusedNames = `Purpose TargetMissing ModeMismatch TargetOnly Terminal DispositionCorrupt OtherTarget PhaseClosed RecordOutsideOpening RecordWithoutCollision AfterObserveOtherTarget AfterObserveOtherPurpose RecordCorrupt IncomingCorrupt CollisionCorrupt IssuerCorrupt ReentryTakesNoLock Unbound ModeUnknown InboundSourcePurpose NoNewRight NoInspectRight NotJSON RecordInInitialPhase ObservedWithoutRecord SourceDispositionCorrupt`

// syncDObserveRecordOf is a well-formed record of the leaf's opened target.
func syncDObserveRecordOf(f syncDBindingFixture, realm, purpose string) string {
	return fmt.Sprintf(`{"phase":"observed","observed":{"realm":%q,"agent":%q,"purpose":%q,"status":"collision"}}`,
		realm, f.agent, purpose)
}

func syncDObserveOrderLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("Refused", func(t *testing.T) {
		for _, name := range strings.Fields(syncDObserveRefusedNames) {
			leaf(t, name, func(t *testing.T) { syncDObserveRefusedLeaf(t, db, name) })
		}
	})
	t.Run("Sequence", func(t *testing.T) {
		for _, name := range []string{"HoldAgent", "HoldPreference", "HoldSourceIncarnation", "HoldVerifier",
			"MarkerOrigFirst", "MarkerIssuerFirst", "LifecycleOrigFirst", "LifecycleIssuerFirst"} {
			leaf(t, name, func(t *testing.T) { syncDObserveSequenceLeaf(t, db, name) })
		}
	})
}

// syncDObserveRefusedLeaf: the refusal named comes before the first lock.
func syncDObserveRefusedLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe refused " + name
	account := "fixture.Observe.Refused." + name
	syncDObserveCommitted(ctx, t, db, account, site)
	held := syncDObserveAgentRow
	if name == "OtherTarget" || name == "AfterObserveOtherTarget" {
		held = syncDObserveRow{"second agent", "agents", "id=$1 || '.agent.second'"}
	}
	mode, purpose := "inbound", "ordinary"
	if name == "ModeMismatch" || name == "SourceDispositionCorrupt" {
		mode = "source"
	}
	if name == "SourceDispositionCorrupt" {
		purpose = "source"
	}
	var before func(syncDBindingFixture)
	if name == "Terminal" {
		// A87: an existing terminal operation in the caller's own
		// transaction, so the opening records the disposition terminal.
		before = func(g syncDBindingFixture) {
			row := newSyncDOpenRetained(g.openInput("inbound"), syncDOp)
			row.state, row.selfRef = "terminal", true
			g.seedOpenRetained(row, site+": terminal operation")
			record := g.codecRecordWithOrigin(site, row.op, "accepted", "applied", bytes.Repeat([]byte{0xcc}, 32), nil, row.origin)
			g.exec(site+": terminal receipt insert failed", `INSERT INTO sync_receipts(account_id,operation_id,original_lifecycle_epoch,
				original_restore_marker,original_capture_epoch,original_installation,original_replica,original_write_lineage,
				original_sequence,issuer_id,issuer_lifecycle_epoch,issuer_restore_marker,authority_stream,issuer_authority_epoch,
				acceptance_ordinal,comparison_key_id,input_commitment,status,reason,causal_result,signing_key_id,canonical_body,
				signed_bytes,settled_at,retain_until)
				SELECT account_id,operation_id,original_lifecycle_epoch,original_restore_marker,original_capture_epoch,
				original_installation,original_replica,original_write_lineage,original_sequence,
				'fixture-issuer',0,decode($6,'hex'),'fixture-stream','{"epoch":"0","scope":"account"}',1,comparison_key_id,
				input_commitment,'accepted','applied',$3,'fixture-key',$4,$5,$7::timestamptz,$7::timestamptz+interval '37 days'
				FROM sync_operations WHERE account_id=$1 AND operation_id=decode($2,'hex')`, g.account, syncDOp,
				record.causal, record.BodyBytes(), record.SignatureBytes(), syncDMarker, syncDStoredTime)
		}
	}
	f, conn := syncDObserveCaller(ctx, t, db, account, mode, "", site, before)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	if name == "Terminal" {
		present, exact := f.capsuleKey("disposition", `"terminal"`, site)
		syncDAssert(t, present && exact, site+": the opening did not record the disposition terminal")
	}
	a := f.observeArgs(purpose)
	state, message := "D0001", ""
	switch name {
	case "Purpose":
		a.purpose, message = "weird", syncDObsPurpose
	case "TargetMissing":
		a.agent, message = nil, syncDObsTargetNull
	case "ModeMismatch":
		message = syncDObsMismatchSrc
	case "TargetOnly":
		// Piece OBS3 (A82, A96): target_only after an ordinary observation
		// (the record is well formed) is the binding's other purpose.
		f.patch(site+": record patch failed", syncDObserveRecordOf(f, f.realm, "ordinary"))
		a.purpose, message = "target_only", syncDObsPurposeTaken
	case "Terminal":
		message = syncDObsNotNew
	case "DispositionCorrupt":
		f.patchPath(site+": disposition patch failed", "{disposition}", `"foreign"`)
		state, message = "D0003", syncDObsDisposition
	case "OtherTarget":
		a.agent, message = f.agent+".second", syncDObsNotOpened
	case "PhaseClosed":
		f.patch(site+": phase patch failed", `{"phase":"staged"}`)
		message = syncDObsPhaseClosed
	case "RecordOutsideOpening":
		// A90: a record of another realm than the opened one is D0003.
		f.patch(site+": record patch failed", syncDObserveRecordOf(f, "other-realm", "ordinary"))
		state, message = "D0003", syncDObsOutside
	case "RecordWithoutCollision":
		f.patch(site+": record patch failed", syncDObserveRecordOf(f, f.realm, "ordinary"))
		f.patchPath(site+": collision patch failed", "{collision}", "false")
		state, message = "D0003", syncDObsNoCollision
	case "AfterObserveOtherTarget":
		// A82: another target after an observe (the record is well formed).
		f.patch(site+": record patch failed", syncDObserveRecordOf(f, f.realm, "ordinary"))
		a.agent, message = f.agent+".second", syncDObsNotOpened
	case "AfterObserveOtherPurpose":
		f.patch(site+": record patch failed", syncDObserveRecordOf(f, f.realm, "ordinary"))
		a.purpose, message = "source", syncDObsMismatchIn
	case "RecordCorrupt":
		f.patch(site+": record patch failed", `{"phase":"observed","observed":{"realm":5}}`)
		state, message = "D0003", syncDObsRecord
	case "IncomingCorrupt":
		f.patchPath(site+": incoming patch failed", "{incoming,original_lifecycle_epoch}", `"x"`)
		state, message = "D0003", syncDObsIncoming
	case "CollisionCorrupt":
		f.patchPath(site+": collision patch failed", "{collision}", `"true"`)
		state, message = "D0003", syncDObsCollision
	case "IssuerCorrupt":
		f.patchPath(site+": issuer patch failed", "{issuer,issuer_id}", `""`)
		state, message = "D0003", syncDObsIssuer
	case "Unbound":
		a.xid, message = a.xid+1, syncDObsUnbound
	case "ModeUnknown":
		f.patch(site+": mode patch failed", `{"mode":"foreign"}`)
		message = syncDObsModeUnknown
	case "InboundSourcePurpose":
		a.purpose, message = "source", syncDObsMismatchIn
	case "NoNewRight":
		f.capability("preferences.d.new")
		message = syncDObsDenied
	case "NoInspectRight":
		f.capability("preferences.d.inspect")
		message = syncDObsDenied
	case "NotJSON":
		f.exec(site+": capsule overwrite failed", `UPDATE sync_writer_capabilities SET manifest_version='not json'
			WHERE account_id=$1 AND capability LIKE '$d/open/%'`, account)
		state, message = "D0003", syncDObsCast
	case "RecordInInitialPhase":
		f.patch(site+": record patch failed", syncDObserveRecordOf(f, f.realm, "ordinary"))
		f.patch(site+": phase patch failed", `{"phase":"initial"}`)
		state, message = "D0003", syncDObsRecord
	case "ObservedWithoutRecord":
		f.patch(site+": phase patch failed", `{"phase":"observed"}`)
		state, message = "D0003", syncDObsPhaseCorrupt
	case "SourceDispositionCorrupt":
		f.patchPath(site+": disposition patch failed", "{disposition}", `"absent"`)
		state, message = "D0003", syncDObsDisposition
	case "ReentryTakesNoLock":
		// A82: the same call again is answered from the record without a
		// lock; the record is the owner's, in the shape the routine writes.
		f.patch(site+": record patch failed", syncDObserveRecordOf(f, f.realm, "ordinary"))
	}
	holder, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holder transaction did not begin")
	defer func() { _ = holder.Rollback() }()
	var locked int
	err = holder.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM "+held.relation+" WHERE "+held.where+" FOR UPDATE) AS h", account).Scan(&locked)
	syncDAssert(t, err == nil && locked == 1, site+": holder did not lock the row")
	f.exec(site+": lock timeout failed", "SET LOCAL lock_timeout = '1500ms'")
	r, err := f.observeRows(a)
	if message == "" {
		syncDAssert(t, err == nil && r.observed.String == "collision", site+": the repeated observe waited for a lock or did not answer from the record")
		return
	}
	code, text := syncDObserveError(err)
	syncDAssert(t, code == state && text == message, site+": the refusal was not raised before the first lock")
}

// syncDObserveSequenceCase: the row the holder keeps, and the rows the
// caller must already hold or must not yet hold while it waits there.
type syncDObserveSequenceCase struct {
	mode, variant string
	hold          syncDObserveRow
	held, free    []syncDObserveRow
}

func syncDObserveSequenceCaseOf(name string) syncDObserveSequenceCase {
	inc := func(variant string, i int) syncDObserveRow {
		label := map[int]string{0: "original incarnation", 1: "issuing incarnation"}[i]
		return syncDObserveIncarnationRow(label, syncDObserveVariants[variant][i])
	}
	agent, pref, verifier := syncDObserveAgentRow, syncDObservePrefRow, syncDObserveVerifyRow
	switch name {
	case "HoldAgent":
		return syncDObserveSequenceCase{"inbound", "", agent, nil, []syncDObserveRow{pref, inc("", 0), verifier}}
	case "HoldPreference":
		return syncDObserveSequenceCase{"inbound", "", pref, []syncDObserveRow{agent}, []syncDObserveRow{inc("", 0), verifier}}
	case "HoldSourceIncarnation":
		return syncDObserveSequenceCase{"source", "", inc("", 0), []syncDObserveRow{agent, pref}, nil}
	case "HoldVerifier":
		return syncDObserveSequenceCase{"inbound", "", verifier, []syncDObserveRow{agent, pref, inc("", 0)}, nil}
	case "MarkerOrigFirst", "LifecycleOrigFirst":
		return syncDObserveSequenceCase{"inbound", name, inc(name, 1), []syncDObserveRow{agent, pref, inc(name, 0)}, []syncDObserveRow{verifier}}
	default: // MarkerIssuerFirst, LifecycleIssuerFirst
		return syncDObserveSequenceCase{"inbound", name, inc(name, 0), []syncDObserveRow{agent, pref, inc(name, 1)}, []syncDObserveRow{verifier}}
	}
}

// syncDObserveSequenceLeaf: the locks are taken in the sheet's order.
func syncDObserveSequenceLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe sequence " + name
	account := "fixture.Observe.Sequence." + name
	syncDObserveCommitted(ctx, t, db, account, site)
	tc := syncDObserveSequenceCaseOf(name)
	purpose := "ordinary"
	if tc.mode == "source" {
		purpose = "source"
	}
	f, conn := syncDObserveCaller(ctx, t, db, account, tc.mode, tc.variant, site, nil)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	holder, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holder transaction did not begin")
	defer func() { _ = holder.Rollback() }()
	var locked int
	err = holder.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM "+tc.hold.relation+" WHERE "+tc.hold.where+" FOR UPDATE) AS h", account).Scan(&locked)
	syncDAssert(t, err == nil && locked == 1, site+": holder did not lock "+tc.hold.name)
	done := syncDObserveCall(f, f.observeArgs(purpose))
	syncDObserveWaiting(ctx, t, db, f.pid, done, site)
	probe, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": probe connection unavailable")
	defer func() { _ = probe.Close() }()
	for _, row := range tc.held {
		syncDObserveAsk(ctx, t, probe, account, row, "FOR UPDATE NOWAIT", "55P03",
			site+": "+row.name+" was not held while the caller waited at "+tc.hold.name)
	}
	for _, row := range tc.free {
		syncDObserveAsk(ctx, t, probe, account, row, "FOR UPDATE NOWAIT", "",
			site+": "+row.name+" was locked before "+tc.hold.name)
	}
	syncDAssert(t, holder.Rollback() == nil, site+": holder did not end")
	select {
	case err := <-done:
		syncDAssert(t, err == nil, site+": the caller did not answer collision after the holder ended")
	case <-ctx.Done():
		t.Fatal(site + ": the caller did not return after the holder ended")
	}
}
