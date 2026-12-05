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

// Two sessions around sync_d_stage. The caller's binding and a second
// session's holder run on their own connections over a committed seed; every
// wait is shown by a bounded poll of pg_locks, never by a sleep.
//
// After a real sync_d_observe the caller already holds the opened agent's
// row FOR UPDATE (0004:1280-1285, L4): a second session can then neither hold
// that row nor insert the absent preference row (its foreign-key check takes
// the agent's row FOR KEY SHARE), so those cases are impossible inside one
// physical transaction (Locks/AgentHeldByObserve, Locks/PreferenceFencedByObserve).
// They are shown against a binding the owner marks observed without the
// routine (Locks/Patched*), where the stage's own locks are the first: the
// agent FOR UPDATE (S12), then the preference row (S13).

// syncDStageCommitted seeds the account and its finalized counter in a
// committed transaction.
func syncDStageCommitted(ctx context.Context, t *testing.T, db *sql.DB, account, site string) {
	t.Helper()
	tx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": seed transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	syncDSeed(t, tx, site+" seed", account, account+".realm", account+".agent", "")
	syncDExec(t, tx, site+": counter seed failed",
		"INSERT INTO sync_finalized_counter (account_id,capture_epoch,last_finalized) VALUES ($1,1,$2)", account, syncDStgPriorCount)
	syncDAssert(t, tx.Commit() == nil, site+": seed commit failed")
}

// syncDStageCaller opens the caller's inbound binding on its own connection
// and observes it `absent` through sync_d_observe, or, with patched, has the
// owner write the record `absent` and the phase observed (no lock held).
// After the opening it requires the frozen basis's prior to be of kind (as
// syncDObserve2Caller does; A111, RB N8): the caller states the kind apart
// from the table its set comes from.
func syncDStageCaller(ctx context.Context, t *testing.T, db *sql.DB, account, site string, patched bool,
	set func(*syncDOpenInput), kind string) (syncDBindingFixture, syncDOpenInput, *sql.Conn) {
	t.Helper()
	conn, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": caller connection unavailable")
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": caller transaction did not begin")
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	in := f.observe2Open(syncDStageOpening(set), site)
	syncDAssert(t, f.stageBasisFrozen(site).kind == kind, site+": the opening did not freeze the prior the leaf declares")
	if patched {
		f.patch(site+": record patch failed", syncDObserve2RecordOf(f, "ordinary", "absent"))
	} else {
		f.observeAnswer(f.observeArgs("ordinary"), "absent", site+": the caller's observation was not answered absent")
	}
	return f, in, conn
}

type syncDStageOut struct {
	document, at string
	err          error
}

// syncDStageWaiting polls until the caller waits for the holder's
// transaction; the call must not have returned.
func syncDStageWaiting(ctx context.Context, t *testing.T, db *sql.DB, pid, holderPid int, out chan syncDStageOut, fatal string) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case r := <-out:
			code, _ := syncDObserveError(r.err)
			t.Fatalf("%s: the call returned before it waited (%s)", fatal, code)
		case <-ctx.Done():
			t.Fatal(fatal + ": the call did not wait before the deadline")
		case <-tick.C:
			var waits bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks AS w JOIN pg_locks AS h
				ON h.locktype = 'transactionid' AND h.transactionid = w.transactionid AND h.granted AND h.pid = $2
				WHERE w.pid = $1 AND w.locktype = 'transactionid' AND NOT w.granted)`, pid, holderPid).Scan(&waits)
			syncDAssert(t, err == nil, fatal+": lock lookup failed")
			if waits {
				return
			}
		}
	}
}

const syncDStageLockNames = `CounterHeldCommitted CounterHeldRolledBack AgentHeldByObserve PreferenceFencedByObserve
	PatchedPreferenceInsertCommitted PatchedPreferenceInsertRolledBack PatchedAgentHeldUnchanged
	PatchedAgentHeldAgentDeleted PatchedAgentHeldRealmDeleted`

func syncDStageSessionLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("Corrupt", func(t *testing.T) {
		for _, name := range strings.Fields(syncDStageCorruptNames()) {
			leaf(t, name, func(t *testing.T) { syncDStageCorruptLeaf(t, db, name) })
		}
	})
	t.Run("Locks", func(t *testing.T) {
		for _, name := range strings.Fields(syncDStageLockNames) {
			leaf(t, name, func(t *testing.T) { syncDStageLockLeaf(t, db, name) })
		}
	})
}

// syncDStageLockLeaf: the holder takes its row in its own transaction, the
// caller's stage waits for that transaction, the holder commits or rolls
// back, and the stage answers the world it then reads.
func syncDStageLockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "stage lock " + name
	account := "fixture.Stage.Locks." + name
	syncDStageCommitted(ctx, t, db, account, site)
	patched := strings.HasPrefix(name, "Patched")
	f, in, conn := syncDStageCaller(ctx, t, db, account, site, patched, nil, "absent")
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	probe, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": probe connection unavailable")
	defer func() { _ = probe.Close() }()
	switch name {
	case "AgentHeldByObserve":
		// The case "a second session holds the agent's row while the stage
		// runs" cannot follow a real observation: the caller holds it.
		_, err := probe.ExecContext(ctx, "SELECT 1 FROM agents WHERE id=$1 FOR UPDATE NOWAIT", f.agent)
		syncDAssert(t, syncTestSQLState(err) == "55P03", site+": a second session took the agent's row after the caller's observation")
		f.stageAccepted(f.stageArgs(in), site)
		return
	case "PreferenceFencedByObserve":
		// The case "the preference row appears while the stage runs" cannot
		// follow a real observation: the insert's foreign-key check waits for
		// the caller's agent lock.
		syncDAssert(t, syncDObserve2Fenced(syncDObserve2Insert(ctx, probe, account, f.agent)),
			site+": a second session's insert of the absent preference row did not wait for the caller's agent lock")
		f.stageAccepted(f.stageArgs(in), site)
		return
	}
	holder, err := probe.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holder transaction did not begin")
	defer func() { _ = holder.Rollback() }()
	var holderPid int
	syncDAssert(t, holder.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&holderPid) == nil, site+": holder backend unavailable")
	g := syncDBindingFixture{t: t, tx: holder, account: account, realm: f.realm, agent: f.agent, site: "holder"}
	switch name {
	case "CounterHeldCommitted", "CounterHeldRolledBack":
		g.exec(site+": counter hold failed", "UPDATE sync_finalized_counter SET last_finalized=9 WHERE account_id=$1 AND capture_epoch=1", account)
	case "PatchedPreferenceInsertCommitted", "PatchedPreferenceInsertRolledBack":
		g.preferenceRow(f.agent, site)
	default:
		var locked int
		err = holder.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM agents WHERE id=$1 FOR UPDATE) AS h", f.agent).Scan(&locked)
		syncDAssert(t, err == nil && locked == 1, site+": holder did not lock the agent's row")
	}
	f.exec(site+": caller savepoint failed", "SAVEPOINT sync_d_stage_wait")
	out := make(chan syncDStageOut, 1)
	a := f.stageArgs(in)
	go func() {
		document, at, err := syncDStageQuery(ctx, f.tx, a, account)
		out <- syncDStageOut{document, at, err}
	}()
	syncDStageWaiting(ctx, t, db, f.pid, holderPid, out, site)
	switch name {
	case "PatchedAgentHeldAgentDeleted":
		g.observeToggleOriginal(false, site+": holder original right off failed")
		g.exec(site+": agent removal failed", "UPDATE agents SET deleted_at=now() WHERE id=$1", f.agent)
		g.observeToggleOriginal(true, site+": holder original right on failed")
	case "PatchedAgentHeldRealmDeleted":
		g.observeToggleOriginal(false, site+": holder original right off failed")
		g.exec(site+": realm removal failed", "UPDATE realms SET deleted_at=now(), email_route_state='retired', email_route_generation=2, email_route_operation_id='fixture-retire' WHERE id=$1", f.realm)
		g.observeToggleOriginal(true, site+": holder original right on failed")
	}
	if strings.HasSuffix(name, "RolledBack") {
		syncDAssert(t, holder.Rollback() == nil, site+": the holder did not roll back")
	} else {
		syncDAssert(t, holder.Commit() == nil, site+": the holder did not commit")
	}
	var r syncDStageOut
	select {
	case r = <-out:
	case <-ctx.Done():
		t.Fatal(site + ": the call did not return after the holder ended")
	}
	code, text := syncDObserveError(r.err)
	switch name {
	case "CounterHeldCommitted", "CounterHeldRolledBack":
		// S16 reads the counter after the wait: the next position is the
		// committed last one plus one.
		syncDAssert(t, r.err == nil, site+": the stage was refused after the counter's holder ended")
		want := map[string]int{"CounterHeldCommitted": 10, "CounterHeldRolledBack": syncDStgPriorCount + 1}[name]
		var finalized, counter, prior int
		err := f.tx.QueryRowContext(ctx, `SELECT b.finalized, n.last_finalized, a.prior_finalized FROM sync_bundles b
			JOIN sync_finalized_counter n ON n.account_id=b.account_id AND n.capture_epoch=b.capture_epoch
			JOIN sync_tx_admissions a ON a.account_id=b.account_id AND a.tx_id=b.tx_id WHERE b.account_id=$1`, account).Scan(&finalized, &counter, &prior)
		syncDAssert(t, err == nil, site+": the staged bundle, counter and admission are unavailable")
		syncDAssert(t, finalized == want && counter == want && prior == want-1,
			fmt.Sprintf("%s: the stage did not take the position after the counter it read after the wait", site))
		c := f.capsule(site)
		syncDAssert(t, syncDStageJSONEqual(string(c["staged"]), fmt.Sprintf(`{"agent":%q,"bundle_id":%q,"comparison_key_id":%q,"finalized":"%d","generation":"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1","input":%q,"realm":%q,"updated_at":%q}`,
			f.agent, syncDOp, syncDStgKey, want, strings.Repeat("ab", 32), f.realm, syncDStgTime)), site+": the staged record does not name the position taken")
	case "PatchedPreferenceInsertCommitted":
		// S13 reads the row after the wait at S12: the observed absence is
		// no longer established, D0004 (row 63, A111).
		syncDAssert(t, code == "D0004" && text == syncDStgPresent, site+": the stage did not refuse the preference row committed while it waited")
		f.exec(site+": caller savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_stage_wait")
		f.stageNoEvidence(site)
	case "PatchedPreferenceInsertRolledBack", "PatchedAgentHeldUnchanged":
		syncDAssert(t, r.err == nil && syncDStageJSONEqual(r.document, syncDStgDocument) && r.at == syncDStgTime,
			site+": the stage was not accepted after the holder ended without a change")
	case "PatchedAgentHeldAgentDeleted":
		// The locking read re-reads the agent's new version (EvalPlanQual).
		syncDAssert(t, code == "D0001" && text == "sync admission denied: stage target not live",
			site+": the stage did not refuse the agent deleted while it waited")
	case "PatchedAgentHeldRealmDeleted":
		// The realm is joined, not held: the locking read keeps the realm's
		// version it read before the wait, and the read again of S12 in a
		// statement of its own sees the committed deletion.
		syncDAssert(t, code == "D0001" && text == "sync admission denied: stage target not live",
			site+": the stage did not refuse the realm deleted while it waited")
	default:
		t.Fatal("unknown stage lock leaf: " + name)
	}
}

// syncDStageCorruptNames: every refusal before the first lock, against a
// binding whose agent's row a second session holds FOR UPDATE; a valid call
// waits there (ValidCallWaits, the control).
func syncDStageCorruptNames() string {
	return strings.Join([]string{"ValidCallWaits", "DispositionCorrupt", "DispositionNotNew", "TargetNotOpened", "PhaseStaged",
		"PhaseInitial", "RecordNotObject", "RecordStatusOperation", "RecordPurposeSource", "RecordOtherAgent",
		"RecordAbsentOverCollision", "RecordUnavailable", "BasisCorrupt", "BasisNotAbsent", "EffectiveCorrupt",
		"ExpectedPrior", "Shape", "OriginalNotFrozen", "TouchNotTarget", "GenerationNotTarget", "GenerationsDiffer"}, " ")
}

func syncDStageCorruptLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "stage corrupt " + name
	account := "fixture.Stage.Corrupt." + name
	syncDStageCommitted(ctx, t, db, account, site)
	var set func(*syncDOpenInput)
	kind := "absent"
	switch name {
	case "BasisNotAbsent":
		// The leaf declares the operation prior (A111, RB N8 and H2): the
		// kind syncDObserve2Prior derives by name and the kind the opening
		// froze are both required to be the operation's, written here.
		var derived string
		_, set, derived = syncDObserve2Prior(t, "Operation")
		syncDAssert(t, derived == "operation", site+": the declared prior is not the operation's")
		kind = "operation"
	case "GenerationsDiffer":
		set = func(in *syncDOpenInput) { in.expected["target_generation"] = syncDOpenTarget }
	}
	f, in, conn := syncDStageCaller(ctx, t, db, account, site, true, set, kind)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	a := f.stageArgs(in)
	state, message := "D0003", ""
	switch name {
	case "ValidCallWaits":
		state = "55P03"
	case "DispositionCorrupt":
		f.patch(site+": patch failed", `{"disposition":"new"}`)
		message = syncDStgCorrupt
	case "DispositionNotNew":
		f.patch(site+": patch failed", `{"disposition":"terminal"}`)
		state, message = "D0001", syncDStgNotNew
	case "TargetNotOpened":
		a.agent = f.agent + ".other"
		state, message = "D0001", syncDStgNotOpened
	case "PhaseStaged":
		f.patch(site+": patch failed", `{"phase":"staged"}`)
		message = syncDStgRepeated
	case "PhaseInitial":
		f.patch(site+": patch failed", `{"phase":"initial"}`)
		state, message = "D0001", syncDStgNotObserved
	case "RecordNotObject":
		f.patch(site+": patch failed", `{"observed":["absent"]}`)
		message = syncDStgRecord
	case "RecordStatusOperation":
		f.patch(site+": patch failed", syncDObserve2RecordOf(f, "ordinary", "operation"))
		message = syncDStgRecord
	case "RecordPurposeSource":
		f.patch(site+": patch failed", syncDObserve2RecordOf(f, "source", "absent"))
		message = syncDStgOutside
	case "RecordOtherAgent":
		f.patchPath(site+": patch failed", "{observed,agent}", `"`+f.agent+`.other"`)
		message = syncDStgOutside
	case "RecordAbsentOverCollision":
		f.patchPath(site+": patch failed", "{collision}", "true")
		message = syncDStgCollision
	case "RecordUnavailable":
		f.patch(site+": patch failed", syncDObserve2RecordOf(f, "ordinary", "unavailable"))
		state, message = "D0001", syncDStgNotAbsent
	case "BasisCorrupt":
		f.patchPath(site+": patch failed", "{expected,basis,prior,kind}", `"deleted"`)
		message = syncDStgBasisBad
	case "BasisNotAbsent":
		state, message = "D0001", syncDStgBasis
	case "EffectiveCorrupt":
		f.patchPath(site+": patch failed", "{effective}", `{}`)
		message = syncDStgEffective
	case "ExpectedPrior":
		a.expectedPrior = []byte("0123456789abcdef")
		state, message = "D0001", syncDStgPrior
	case "Shape":
		a.input = nil
		message = syncDStgShape
	case "OriginalNotFrozen":
		syncDStageOriginal("original_sequence", "9")(f, &a)
		state, message = "D0001", syncDStgOriginal
	case "TouchNotTarget":
		syncDStageTouch("object_generation", strings.Repeat("c4", 16))(f, &a)
		state, message = "D0001", syncDStgTouch
	case "GenerationNotTarget":
		a.generation = bytes.Repeat([]byte{0xc3}, 16)
		syncDStageTouch("object_generation", strings.Repeat("c3", 16))(f, &a)
		state, message = "D0001", syncDStgNotTarget
	case "GenerationsDiffer":
		submitted, target := f.stageGenerations(site)
		syncDAssert(t, submitted == `"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"` && target == `"b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"`,
			site+": the opening did not freeze the two generations the leaf declares")
		a.generation = bytes.Repeat([]byte{0xb2}, 16)
		syncDStageTouch("object_generation", syncDOpenTarget)(f, &a)
		state, message = "D0004", syncDStgDiffer
	default:
		t.Fatal("unknown stage corrupt leaf: " + name)
	}
	holder, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holder transaction did not begin")
	defer func() { _ = holder.Rollback() }()
	var locked int
	err = holder.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM agents WHERE id=$1 FOR UPDATE) AS h", f.agent).Scan(&locked)
	syncDAssert(t, err == nil && locked == 1, site+": holder did not lock the agent's row")
	f.exec(site+": lock timeout failed", "SET LOCAL lock_timeout = '1500ms'")
	_, _, err = f.stageRows(a)
	code, text := syncDObserveError(err)
	if state == "55P03" {
		syncDAssert(t, code == state, site+": a valid call did not wait for the agent's row the holder keeps")
		return
	}
	syncDAssert(t, code == state && text == message, site+": the refusal was not raised before the first lock")
}
