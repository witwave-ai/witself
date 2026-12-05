package store

import (
	"bytes"
	"context"
	"database/sql"
	"strings"
	"testing"
)

// The rows sync_d_stage locks and requires (S12 to S16), the writer guard
// around it, and the end of a staged binding: it does not commit (A102 G3).

// stageNoEvidence requires that the account holds no operation, payload,
// admission, journal row, bundle or member (the preference row and the
// counter are the leaf's own).
func (f syncDBindingFixture) stageNoEvidence(fatal string) {
	f.t.Helper()
	image := f.stageImage(f.account, fatal)
	for _, i := range []int{0, 1, 2, 4, 5, 6} {
		syncDAssert(f.t, string(image[i]) == "[]", f.text(fatal+": the refused stage left a "+syncDStageRelations[i]+" row"))
	}
}

const syncDStageRowsNames = `PreferencePresent CounterMissing CounterOtherEpoch CounterAtMaximum IncarnationMissing CaptureGone
	AgentDeleted RealmDeleted IncarnationOtherMarker`

func syncDStageRowsLeaves(f syncDBindingFixture, name string) {
	switch name {
	case "PreferencePresent":
		// S13: the row written after the observation, in the binding's own
		// transaction (a second session cannot: Locks/PreferenceFencedByObserve).
		// The observed absence is no longer established: D0004 (row 63, A111).
		in := f.stageReady(nil, name)
		f.preferenceRow(f.agent, name)
		f.stageRefused(f.stageArgs(in), "D0004", syncDStgPresent, name+": a present preference row was not refused")
		f.stageNoEvidence(name)
	case "CounterMissing", "CounterOtherEpoch":
		// S16 (A102 G8): the counter of the capture epoch is required and
		// never created.
		in := f.observe2Open(syncDStageOpening(nil), name)
		f.observeAnswer(f.observeArgs("ordinary"), "absent", name+": the observation was not answered absent")
		if name == "CounterOtherEpoch" {
			f.exec(name+": other epoch counter failed",
				"INSERT INTO sync_finalized_counter (account_id,capture_epoch,last_finalized) VALUES ($1,2,5)", f.account)
		}
		f.stageRefused(f.stageArgs(in), "D0001", syncDStgCounter, name+": a missing counter was not refused")
		f.stageNoEvidence(name)
		var rows int
		err := f.tx.QueryRowContext(context.Background(), "SELECT count(*) FROM sync_finalized_counter WHERE account_id=$1 AND capture_epoch=1", f.account).Scan(&rows)
		syncDAssert(f.t, err == nil && rows == 0, name+": the refused stage created the counter")
	case "CounterAtMaximum":
		// A83: the next position does not fit a bigint; the cast that fails
		// after the guards is refused by the routine's handler, D0003, and
		// nothing is written.
		in := f.observe2Open(syncDStageOpening(nil), name)
		f.observeAnswer(f.observeArgs("ordinary"), "absent", name+": the observation was not answered absent")
		f.exec(name+": counter seed failed",
			"INSERT INTO sync_finalized_counter (account_id,capture_epoch,last_finalized) VALUES ($1,1,9223372036854775807)", f.account)
		f.stageRefused(f.stageArgs(in), "D0003", syncDObsCast, name+": a counter at the maximum was not refused by the cast handler")
		f.stageNoEvidence(name)
	case "IncarnationMissing":
		// S15: O's incarnation is not a row; sync_d_open does not read it and
		// sync_d_observe locks it FOR KEY SHARE without requiring it
		// (0004:1323-1343), so the real chain reaches the refusal.
		in := f.stageReady(func(in *syncDOpenInput) {
			in.incoming["original_lifecycle_epoch"] = "7"
			in.subjectContext()["incarnation"].(syncDOpenObject)["lifecycle_epoch"] = "7"
		}, name)
		f.stageRefusedObserved(f.stageArgs(in), "D0001", syncDStgIncarnation, name+": a missing incarnation was not refused")
	case "IncarnationOtherMarker":
		// A111 (RA B4): an incarnation of O's lifecycle under another marker
		// is not O's incarnation; S15 reads both members and refuses it with
		// its own answer, never the operation's raw foreign-key 23503.
		in := f.stageReady(func(in *syncDOpenInput) {
			in.incoming["original_lifecycle_epoch"] = "7"
			in.subjectContext()["incarnation"].(syncDOpenObject)["lifecycle_epoch"] = "7"
		}, name)
		f.exec(name+": other marker incarnation failed", `INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,7,decode($2,'hex'),decode(md5('7' || $2),'hex'),decode(md5($2 || '7'),'hex'),'fixture','installed')`,
			f.account, strings.Repeat("7c", 16))
		var held int
		err := f.tx.QueryRowContext(context.Background(), `SELECT count(*) FROM sync_incarnations WHERE account_id=$1 AND lifecycle_epoch=7
			AND restore_marker <> decode($2,'hex')`, f.account, syncDMarker).Scan(&held)
		syncDAssert(f.t, err == nil && held == 1, name+": the lifecycle of O has no incarnation under another marker")
		f.stageRefusedObserved(f.stageArgs(in), "D0001", syncDStgIncarnation, name+": an incarnation under another marker was not refused as missing")
	case "CaptureGone", "AgentDeleted", "RealmDeleted":
		// A84: S12 and S14 cannot refuse inside one physical transaction;
		// sync_d_require's preflight (0004:103-118) refuses first, with the
		// denial of S1.
		in := f.stageReady(nil, name)
		f.observeToggleOriginal(false, name+": original right off failed")
		switch name {
		case "CaptureGone":
			f.exec(name+": capture removal failed", "DELETE FROM sync_capture WHERE account_id=$1", f.account)
		case "AgentDeleted":
			f.exec(name+": agent removal failed", "UPDATE agents SET deleted_at=now() WHERE id=$1", f.agent)
		case "RealmDeleted":
			f.exec(name+": realm removal failed", "UPDATE realms SET deleted_at=now(), email_route_state='retired', email_route_generation=2, email_route_operation_id='fixture-retire' WHERE id=$1", f.realm)
		}
		f.observeToggleOriginal(true, name+": original right on failed")
		f.stageRefusedClean(f.stageArgs(in), true, "D0001", syncDStgDenied, name+": the stage was not refused by sync_d_require")
	default:
		f.t.Fatal("unknown stage rows leaf: " + name)
	}
}

const syncDStageGuardNames = `DirectInsertBefore DirectInsertWithSetting SecondWriteAfterStage SecondWriteWithoutSetting`

// syncDStageGuardLeaves: the writer guard (0003:86-101) is what it was; the
// stage admits exactly its one write.
func syncDStageGuardLeaves(f syncDBindingFixture, name string) {
	ctx := context.Background()
	in := f.stageReady(nil, name)
	write := func(statement, fatal string, args ...any) {
		f.t.Helper()
		f.exec(fatal+": savepoint failed", "SAVEPOINT sync_d_stage_guard")
		_, err := f.tx.ExecContext(ctx, statement, args...)
		code, text := syncDObserveError(err)
		syncDAssert(f.t, code == "P0001" && text == syncDStgGuard, f.text(fatal))
		f.exec(fatal+": savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_stage_guard")
	}
	insert := `INSERT INTO agent_dashboard_preferences (agent_id,account_id,realm_id,prefs) VALUES ($1,$2,$3,'{"direct":true}')`
	switch name {
	case "DirectInsertBefore":
		// 0003:87: no setting, no write.
		write(insert, name+": a direct insert without the setting was not refused by the guard", f.agent, f.account, f.realm)
		f.stageAccepted(f.stageArgs(in), name+": the stage after the refused direct insert")
	case "DirectInsertWithSetting":
		// 0003:91-96: the setting without an admission row.
		f.exec(name+": setting failed", "SELECT set_config('witself.sync_tx', txid_current()::text, true)")
		write(insert, name+": a direct insert with the setting and no admission was not refused by the guard", f.agent, f.account, f.realm)
		f.exec(name+": setting reset failed", "SELECT set_config('witself.sync_tx', '', true)")
		f.stageAccepted(f.stageArgs(in), name+": the stage after the refused direct insert")
	case "SecondWriteAfterStage", "SecondWriteWithoutSetting":
		f.stageAccepted(f.stageArgs(in), name)
		image := syncDStageImageText(f.stageImage(f.account, name+" before"))
		if name == "SecondWriteAfterStage" {
			// 0003:91-96: the admission is sealed (S25).
			f.exec(name+": setting failed", "SELECT set_config('witself.sync_tx', txid_current()::text, true)")
		}
		write("UPDATE agent_dashboard_preferences SET prefs='{\"second\":true}' WHERE agent_id=$1", name+": a second write after the stage was not refused by the guard", f.agent)
		syncDAssert(f.t, syncDStageImageText(f.stageImage(f.account, name+" after")) == image, name+": the refused second write changed the account's rows")
	default:
		f.t.Fatal("unknown stage guard leaf: " + name)
	}
}

const syncDStageCommitNames = `CommitRefused ReceiptImmediate BindingEndImmediate CoverageImmediate`

// syncDStageCommitLeaves (A102 G3): a staged binding does not commit. Two
// deferred gatekeepers refuse it: the receipt reference of the terminal
// operation (0001:281-283, 23503, the contract's M42 leaf
// DApply/StageWithoutFinish/DeferredReceipt) and the completion trigger
// sync_d_binding_end (0004:620-631, D0003), which accepts only the phases
// initial, observed and done. At COMMIT the completion trigger, queued at the
// opening, fires first; SET CONSTRAINTS ... IMMEDIATE separates the two. The
// coverage check (0002:131-191) accepts the sealed admission.
func syncDStageCommitLeaves(f syncDBindingFixture, name string) {
	ctx := context.Background()
	in := f.stageReady(nil, name)
	f.stageAccepted(f.stageArgs(in), name)
	switch name {
	case "CommitRefused":
		f.observe2CommitRefused(name + ": the staged binding's commit was not refused by the completion trigger")
	case "ReceiptImmediate":
		_, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS sync_operation_receipt_ref IMMEDIATE")
		syncDAssert(f.t, syncTestSQLState(err) == "23503", name+": the receipt reference of the staged operation was not refused")
	case "BindingEndImmediate":
		_, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		code, text := syncDObserveError(err)
		syncDAssert(f.t, code == "D0003" && text == syncDObsIncomplete, name+": the completion trigger did not refuse the staged binding")
	case "CoverageImmediate":
		_, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS sync_tx_coverage IMMEDIATE")
		syncDAssert(f.t, err == nil, name+": the coverage check refused the staged admission")
	default:
		f.t.Fatal("unknown stage commit leaf: " + name)
	}
}

// syncDStageInventoryLeaf runs
// TestSyncWriterInventoryGuardAndLockContract/PreferenceOnlyDispatch/StagedEnvelope:
// after a supported opening and its observation `absent`, the stage of the
// actual staged envelope, then of the same envelope with only its kind
// changed, each in a transaction of its own against the draft. SQL does not
// read the envelope (A2): it keeps it byte for byte as the payload, and the
// dispatch stays the preference one whatever the envelope names: the
// operation's kind and the admission's capability preferences.put, one
// actual touch of agent_dashboard_preferences, one journal row of that table.
func syncDStageInventoryLeaf(t *testing.T) {
	t.Helper()
	db, schema := newSyncDAdmissionFixture(t)
	loadSyncDAdmissionDraft(t, db, schema, false)
	staged := []byte(syncDStgEnvelope)
	other := bytes.Replace(staged, []byte(`"kind":"preferences.put"`), []byte(`"kind":"other.put"`), 1)
	syncDAssert(t, !bytes.Equal(other, staged) && len(other) == len(staged)-len("preferences")+len("other"),
		"inventory staged envelope kind was not the only change")
	for _, c := range []struct {
		site     string
		envelope []byte
	}{{"inventory staged envelope", staged}, {"inventory staged envelope of another kind", other}} {
		ctx := context.Background()
		tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(t, err == nil, c.site+": transaction did not begin")
		// A failing assertion must not leave the transaction open: the
		// schema's cleanup, registered before it, would wait on its locks.
		t.Cleanup(func() { _ = tx.Rollback() })
		f := syncDBindingFixture{t: t, tx: tx, db: db, account: "stage.inventory", realm: "stage.inventory.realm", agent: "stage.inventory.agent"}
		syncDSeed(t, tx, c.site+" fixture", f.account, f.realm, f.agent, "")
		in := f.stageReady(nil, c.site)
		a := f.stageArgs(in)
		a.envlpe = c.envelope
		f.stageAccepted(a, c.site)
		var payload []byte
		var kind, capability, touches, journal string
		err = tx.QueryRowContext(ctx, `SELECT p.canonical_semantic_envelope, o.operation_kind, a.capability, a.actual_touches::text,
			(SELECT string_agg(j.table_name, ',' ORDER BY j.touch_id) FROM sync_tx_touches j WHERE j.account_id = o.account_id)
			FROM sync_operations o JOIN sync_operation_payloads p ON p.account_id = o.account_id AND p.operation_id = o.operation_id
			JOIN sync_tx_admissions a ON a.account_id = o.account_id AND a.operation_id = o.operation_id
			WHERE o.account_id = $1`, f.account).Scan(&payload, &kind, &capability, &touches, &journal)
		syncDAssert(t, err == nil, c.site+": staged rows unavailable")
		syncDAssert(t, bytes.Equal(payload, c.envelope), c.site+": the payload is not the supplied envelope byte for byte")
		syncDAssert(t, kind == "preferences.put" && capability == "preferences.put", c.site+": the dispatch followed the envelope's kind")
		syncDAssert(t, syncDStageJSONEqual(touches, `[{"dml":"INSERT","event_id":1,"table_name":"agent_dashboard_preferences"}]`) &&
			journal == "agent_dashboard_preferences", c.site+": the stage touched a relation other than the preference row")
		_ = tx.Rollback()
	}
}
