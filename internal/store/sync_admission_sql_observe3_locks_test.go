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

// Two-session leaves of the purpose `target_only` (A54, A72, A86, A90, A96).
// Locks: every row lock the two new paths take (the absent arm and the
// terminal arm, each on the incarnation orders of the first piece) is asked
// for by a second session in four NOWAIT modes while the caller is open and
// again after it committed (the completion trigger accepts the binding). Race:
// the target changed by a direct write while the call waits for the agent's
// row is refused. Refused: a holder keeps the opened agent's row FOR UPDATE
// (the caller's first lock); under a bounded lock_timeout every refusal this
// piece places before any lock, and the repeat, come without waiting. No leaf
// waits on a sleep: a wait is a bounded poll of pg_locks or a lock_timeout.
// The terminal arm's two shape guards stand before its right (A90, A97): the
// leaves TerminalWithoutReuse* break the binding by a direct write (the
// recorded miss, or the frozen collision bit) and turn the right reuse off, and
// the guard, not the right, decides. Their controls are the siblings
// ReadMissCorrupt and TerminalCollisionTrue (the same break, with the right)
// and TerminalWithoutReuse (the same right off, the binding unbroken). They
// run last, so no earlier census entry's first failing leaf can change.

const (
	syncDObserve3LockNames    = `Absent AbsentOriginalFirst AbsentIssuerFirst Terminal TerminalOriginalFirst TerminalIssuerFirst`
	syncDObserve3RaceNames    = `AbsentAgentDeleted AbsentAgentMoved AbsentRealmDeleted AbsentRealmMoved AbsentUnchanged TerminalAgentDeleted TerminalAgentMoved TerminalRealmDeleted TerminalRealmMoved TerminalUnchanged`
	syncDObserve3RefusedNames = `AbsentWithoutNew AfterOrdinary AfterTargetOnly RecordPairing RepeatAbsent WrongDispositionLegacy WrongDispositionSourceOnly LegacyRecord TerminalUnread TerminalUnreadRecord TerminalWithoutReuse ReadMissCorrupt TerminalCollisionTrue TerminalRecordOrdinary RepeatTerminal AfterTerminalTargetOnly TerminalWithoutReuseReadMissCorrupt TerminalWithoutReuseCollisionTrue`
	// syncDObserve3Stream is the bound issuer's stream of a terminal caller:
	// another row than the receipt's verifier row, which sync_d_read holds
	// FOR SHARE (L3h), so the observe's own verifier lock is seen apart.
	syncDObserve3Stream = "obs3-bound-stream"
)

var syncDObserve3BoundVerifyRow = syncDObserveRow{"bound verifier", "sync_verifier_history",
	"account_id=$1 AND issuer_id='fixture-issuer' AND authority_stream='" + syncDObserve3Stream + "' AND signing_key_id='fixture-key'"}

// syncDObserve3Committed seeds a two-session leaf's account in a committed
// transaction. The absent arm takes the first piece's seed (its preference
// rows, incarnations, verifier rows and competitors). The terminal arm seeds
// the account, a second agent, both preference rows, every incarnation the
// variants name, the reuse fixture's terminal operation with its receipt,
// members, refusals and verifier row, and the bound stream's verifier row.
func syncDObserve3Committed(ctx context.Context, t *testing.T, db *sql.DB, account, site string, terminal bool) {
	t.Helper()
	if !terminal {
		syncDObserveCommitted(ctx, t, db, account, site)
		return
	}
	tx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": seed transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	syncDSeed(t, tx, site+" seed", account, account+".realm", account+".agent", "")
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	f.observeToggleOriginal(false, site+": original right off failed")
	f.exec(site+": second agent insert failed", "INSERT INTO agents (id,realm_id,name) VALUES ($1,$2,$1)", f.agent+".second", f.realm)
	for _, agent := range []string{f.agent, f.agent + ".second"} {
		f.exec(site+": preference insert failed", `INSERT INTO agent_dashboard_preferences (agent_id,account_id,realm_id,prefs)
			VALUES ($1,$2,$3,'{}')`, agent, f.account, f.realm)
	}
	f.observeToggleOriginal(true, site+": original right on failed")
	for _, key := range syncDObserveExtraKeys {
		f.exec(site+": incarnation insert failed", `INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,$2::bigint,decode($3,'hex'),decode(md5($2 || $3),'hex'),decode(md5($3 || $2),'hex'),'fixture','installed')`,
			f.account, key.lifecycle, key.marker)
	}
	f.seedReuse(site+": reuse fixture", syncDReuseSeed{})
	f.verifierSeed(site+": bound verifier seed failed", f.account, "fixture-issuer", syncDObserve3Stream, "fixture-key", syncDVerifierKey, false)
	syncDAssert(t, tx.Commit() == nil, site+": seed commit failed")
}

// syncDObserve3Caller opens the caller's inbound binding on its own connection
// through sync_d_open, on the named variant's incarnations. The absent arm
// opens at the sequence no competitor stands at (no collision); the terminal
// arm binds the issuer of syncDObserve3Stream and then makes the ordinary read
// and the reuse read that records the miss, through sync_d_read. With no arm,
// before seeds the caller's own operation first and the opening is all.
func syncDObserve3Caller(ctx context.Context, t *testing.T, db *sql.DB, account, arm, variant, site string,
	before func(syncDBindingFixture)) (syncDBindingFixture, *sql.Conn) {
	t.Helper()
	conn, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": caller connection unavailable")
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": caller transaction did not begin")
	f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	if before != nil {
		before(f)
	}
	in := f.openInput("inbound")
	keys := syncDObserveVariants[variant]
	in.incoming["original_lifecycle_epoch"] = keys[0].lifecycle
	in.subjectContext()["incarnation"] = syncDOpenObject{"lifecycle_epoch": keys[0].lifecycle, "restore_marker": keys[0].marker}
	in.issuer["issuer_lifecycle_epoch"] = keys[1].lifecycle
	in.issuer["issuer_restore_marker"] = keys[1].marker
	in.issuer["issuer_authority_epoch"] = `{"epoch":"` + keys[1].lifecycle + `","scope":"account"}`
	switch arm {
	case "Absent":
		in.sequence(syncDObserve2Sequence)
	case "Terminal":
		in.issuer["authority_stream"] = syncDObserve3Stream
	}
	got := f.openAccepted(in, site+": caller opening")
	f.xid, f.pid = got.xid, got.pid
	switch arm {
	case "Absent":
		present, exact := f.capsuleKey("collision", "false", site)
		syncDAssert(t, got.disposition == "absent" && present && exact, site+": the caller's opening is not absent without a collision")
	case "Terminal":
		syncDAssert(t, got.disposition == "terminal", site+": the caller's opening did not record the disposition terminal")
		f.ordinaryFirst(site)
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(t, err == nil, site+": the caller's reuse read without a stored refusal failed")
		f.expectReuseMiss(r, site)
		f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, site+" caller reads")
	}
	return f, conn
}

func syncDObserve3LockLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	for _, group := range []struct {
		name, names string
		run         func(*testing.T, *sql.DB, string)
	}{{"Locks", syncDObserve3LockNames, syncDObserve3LockLeaf}, {"Race", syncDObserve3RaceNames, syncDObserve3RaceLeaf},
		{"Refused", syncDObserve3RefusedNames, syncDObserve3RefusedLeaf}} {
		t.Run(group.name, func(t *testing.T) {
			for _, name := range strings.Fields(group.names) {
				leaf(t, name, func(t *testing.T) { group.run(t, db, name) })
			}
		})
	}
}

// syncDObserve3LockLeaf: the caller observes target_only on one arm and one
// incarnation order; a second session asks for every locked row in four modes
// and for the rows the caller must not lock, while the caller is open, and for
// every locked row again after the caller committed.
func syncDObserve3LockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe3 lock " + name
	account := "fixture.Observe3.Locks." + name
	terminal := strings.HasPrefix(name, "Terminal")
	arm := map[bool]string{true: "Terminal", false: "Absent"}[terminal]
	variant := map[string]string{"OriginalFirst": "MarkerOrigFirst", "IssuerFirst": "MarkerIssuerFirst"}[strings.TrimPrefix(name, arm)]
	syncDObserve3Committed(ctx, t, db, account, site, terminal)
	f, conn := syncDObserve3Caller(ctx, t, db, account, arm, variant, site, nil)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	f.observeAnswer(f.observeArgs("target_only"), "target_only", site+": the caller's target_only observation was not answered target_only")
	f.expectRecord("target_only", "target_only", site)
	keys := syncDObserveVariants[variant]
	verifier := map[bool]syncDObserveRow{true: syncDObserve3BoundVerifyRow, false: syncDObserveVerifyRow}[terminal]
	type lockedRow struct {
		row  syncDObserveRow
		held string
	}
	// In the order the caller takes them, so a census kill is the same probe
	// on every run.
	locked := []lockedRow{{syncDObserveAgentRow, "update"}, {syncDObservePrefRow, "update"},
		{syncDObserveIncarnationRow("original incarnation", keys[0]), "key share"}}
	if keys[0] != keys[1] {
		locked = append(locked, lockedRow{syncDObserveIncarnationRow("issuing incarnation", keys[1]), "key share"})
	}
	locked = append(locked, lockedRow{verifier, "share"})
	probe, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": probe connection unavailable")
	defer func() { _ = probe.Close() }()
	for _, l := range locked {
		for i, req := range syncDObserveModes {
			syncDObserveAsk(ctx, t, probe, account, l.row, req, syncDObserveHeld[l.held][i],
				fmt.Sprintf("%s: %s asked %s while the caller was open did not get %q", site, l.row.name, req, syncDObserveHeld[l.held][i]))
		}
	}
	decoys := []syncDObserveRow{syncDObserveDecoys[0], syncDObserveDecoys[1], syncDObserveDecoys[2]}
	for _, key := range append([]syncDObserveKey{{"0", syncDMarker}}, syncDObserveExtraKeys...) {
		if key != keys[0] && key != keys[1] {
			decoys = append(decoys, syncDObserveIncarnationRow("incarnation "+key.lifecycle+"/"+key.marker[:2], key))
		}
	}
	if !terminal {
		decoys = append(decoys, syncDObserveDecoys[3], syncDObserveDecoys[4], syncDObserveDecoys[5])
	}
	for _, row := range decoys {
		syncDObserveAsk(ctx, t, probe, account, row, "FOR UPDATE NOWAIT", "", site+": "+row.name+" was locked by the caller")
	}
	syncDAssert(t, f.tx.Commit() == nil, site+": the caller's binding that observed target_only did not commit")
	var left int
	err = db.QueryRowContext(ctx, "SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'", account).Scan(&left)
	syncDAssert(t, err == nil && left == 0, site+": the completion trigger left the binding's control row")
	for _, l := range locked {
		for _, req := range syncDObserveModes {
			syncDObserveAsk(ctx, t, probe, account, l.row, req, "", site+": "+l.row.name+" asked "+req+" after the caller ended was not granted")
		}
	}
}

// syncDObserve3RaceLeaf (A90 on the new paths): a second session holds the
// opened agent's row; the caller's target_only observation passes
// sync_d_preflight on the committed rows and waits for that session's
// transaction at the agent's lock; only then does the second session write the
// target directly and commit. A target that is no longer the live opened one is
// refused D0001 at the target; an unchanged one is answered and recorded.
func syncDObserve3RaceLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe3 race " + name
	account := "fixture.Observe3.Race." + name
	terminal := strings.HasPrefix(name, "Terminal")
	arm := map[bool]string{true: "Terminal", false: "Absent"}[terminal]
	syncDObserve3Committed(ctx, t, db, account, site, terminal)
	f, conn := syncDObserve3Caller(ctx, t, db, account, arm, "", site, nil)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	changer, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": changer transaction did not begin")
	defer func() { _ = changer.Rollback() }()
	holderPid := 0
	err = changer.QueryRowContext(ctx, "SELECT pg_backend_pid() FROM (SELECT 1 FROM agents WHERE id=$1 FOR UPDATE) AS h", f.agent).Scan(&holderPid)
	syncDAssert(t, err == nil && holderPid != 0, site+": the changer did not hold the agent's row")
	done := make(chan error, 1)
	go func() {
		r, err := f.observeRows(f.observeArgs("target_only"))
		if err == nil && (!r.observed.Valid || r.observed.String != "target_only" || r.priorID != nil || r.priorEnvlpe != nil) {
			err = fmt.Errorf("observe answered %v", r.observed)
		}
		done <- err
	}()
	// The write comes after the caller is seen waiting for the changer's own
	// transaction, the holder of the agent's row (A92's note).
	syncDObserve2Waiting(ctx, t, db, f.pid, holderPid, done, site)
	g := syncDBindingFixture{t: t, tx: changer, account: account, realm: f.realm, agent: f.agent}
	g.observeToggleOriginal(false, site+": changer original right off failed")
	switch strings.TrimPrefix(name, arm) {
	case "AgentDeleted":
		g.exec(site+": agent delete failed", "UPDATE agents SET deleted_at=now() WHERE id=$1", f.agent)
	case "AgentMoved":
		g.exec(site+": other realm insert failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".moved", account)
		g.exec(site+": agent preference delete failed", "DELETE FROM agent_dashboard_preferences WHERE agent_id=$1", f.agent)
		g.exec(site+": agent move failed", "UPDATE agents SET realm_id=$2 WHERE id=$1", f.agent, f.realm+".moved")
	case "RealmDeleted":
		g.exec(site+": second realm insert failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".second", account)
		g.exec(site+": realm delete failed", `UPDATE realms SET deleted_at=now(), email_route_state='retired',
			email_route_generation=2, email_route_operation_id='fixture-delete' WHERE id=$1`, f.realm)
	case "RealmMoved":
		peer := g.peer(site + " peer")
		peer.observeToggleOriginal(false, site+": peer original right off failed")
		g.exec(site+": realm preferences delete failed", "DELETE FROM agent_dashboard_preferences WHERE realm_id=$1", f.realm)
		g.exec(site+": realm move failed", "UPDATE realms SET account_id=$2 WHERE id=$1", f.realm, peer.account)
		peer.observeToggleOriginal(true, site+": peer original right on failed")
	}
	g.observeToggleOriginal(true, site+": changer original right on failed")
	syncDAssert(t, changer.Commit() == nil, site+": the change did not commit")
	var observed error
	select {
	case observed = <-done:
	case <-ctx.Done():
		t.Fatal(site + ": the call did not return after the change committed")
	}
	if strings.HasSuffix(name, "Unchanged") {
		syncDAssert(t, observed == nil, site+": a target still live after the wait was not answered target_only")
		f.expectRecord("target_only", "target_only", site)
		return
	}
	code, text := syncDObserveError(observed)
	syncDAssert(t, code == "D0001" && text == syncDObsNotLive, site+": a target changed while the call waited for it was not refused as not live")
}

// syncDObserve3Before seeds, in the caller's own transaction before its
// opening, an existing operation of the opened id: legacy, source_only, or
// terminal with its receipt (whose verifier row the committed seed holds).
func syncDObserve3Before(kind, site string) func(syncDBindingFixture) {
	return func(g syncDBindingFixture) {
		row := newSyncDOpenRetained(g.openInput("inbound"), syncDOp)
		switch kind {
		case "legacy":
			row.label = "local-capture-v1"
		case "terminal":
			row.state, row.selfRef = "terminal", true
		}
		g.seedOpenRetained(row, site+": "+kind+" operation")
		if kind != "terminal" {
			return
		}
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

// syncDObserve3RefusedLeaf: the refusal named comes before the first lock, or
// the repeat is answered from the record without a lock and without a write.
// A record or a recorded miss a leaf changes is the owner's direct write.
func syncDObserve3RefusedLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe3 refused " + name
	account := "fixture.Observe3.Refused." + name
	terminal := (strings.HasPrefix(name, "Terminal") && !strings.HasPrefix(name, "TerminalUnread")) ||
		name == "ReadMissCorrupt" || name == "RepeatTerminal" || name == "AfterTerminalTargetOnly"
	syncDObserve3Committed(ctx, t, db, account, site, terminal)
	arm, kind := map[bool]string{true: "Terminal", false: "Absent"}[terminal], ""
	switch {
	case strings.HasPrefix(name, "TerminalUnread"):
		arm, kind = "", "terminal"
	case strings.Contains(name, "Legacy"):
		arm, kind = "", "legacy"
	case strings.HasSuffix(name, "SourceOnly"):
		arm, kind = "", "source_only"
	}
	var before func(syncDBindingFixture)
	if kind != "" {
		before = syncDObserve3Before(kind, site)
	}
	f, conn := syncDObserve3Caller(ctx, t, db, account, arm, "", site, before)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	a := f.observeArgs("target_only")
	state, message, answer := "D0001", "", ""
	switch name {
	case "AbsentWithoutNew", "TerminalWithoutReuse":
		f.capability(map[string]string{"AbsentWithoutNew": "preferences.d.new", "TerminalWithoutReuse": "preferences.d.reuse"}[name])
		message = syncDObsDenied
	case "AfterOrdinary":
		f.patch(site+": record patch failed", syncDObserve3RecordOf(f, "ordinary", "absent"))
		message = syncDObsPurposeTaken
	case "AfterTargetOnly":
		f.patch(site+": record patch failed", syncDObserve3RecordOf(f, "target_only", "target_only"))
		a.purpose, message = "ordinary", syncDObsPurposeTaken
	case "AfterTerminalTargetOnly":
		f.patch(site+": record patch failed", syncDObserve3RecordOf(f, "target_only", "target_only"))
		a.purpose, message = "ordinary", syncDObsNotNew
	case "RecordPairing":
		f.patch(site+": record patch failed", syncDObserve3RecordOf(f, "target_only", "absent"))
		state, message = "D0003", syncDObsRecord
	case "RepeatAbsent", "RepeatTerminal":
		f.patch(site+": record patch failed", syncDObserve3RecordOf(f, "target_only", "target_only"))
		answer = "target_only"
	case "WrongDispositionLegacy", "WrongDispositionSourceOnly":
		message = syncDObsWrongDisp
	case "TerminalUnread":
		message = syncDObsNoReuseMiss
	case "LegacyRecord", "TerminalUnreadRecord":
		f.patch(site+": record patch failed", syncDObserve3RecordOf(f, "target_only", "target_only"))
		state, message = "D0003", syncDObsOutsideDisp
	case "ReadMissCorrupt", "TerminalWithoutReuseReadMissCorrupt":
		f.patchPath(site+": recorded miss patch failed", "{read_miss,comparison_key_id}", `""`)
		state, message = "D0003", syncDObsReadMiss
	case "TerminalCollisionTrue", "TerminalWithoutReuseCollisionTrue":
		f.patchPath(site+": collision patch failed", "{collision}", "true")
		state, message = "D0003", syncDObsCollision
	case "TerminalRecordOrdinary":
		f.patch(site+": record patch failed", syncDObserve3RecordOf(f, "ordinary", "unavailable"))
		state, message = "D0003", syncDObsOutsideDisp
	default:
		t.Fatal("unknown observe3 refused leaf: " + name)
	}
	if name == "TerminalWithoutReuseReadMissCorrupt" || name == "TerminalWithoutReuseCollisionTrue" {
		// After the break, the right reuse off the way TerminalWithoutReuse
		// turns it off (capability, sync_admission_sql_test.go:175); the leaf
		// reads that it is off on the account's one grant row and that inspect
		// is on, so it cannot pass for want of a grant.
		f.capability("preferences.d.reuse")
		var reuse, reuseOn, inspectOn int
		err := f.tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE capability='preferences.d.reuse'),
			count(*) FILTER (WHERE capability='preferences.d.reuse' AND enabled),
			count(*) FILTER (WHERE capability='preferences.d.inspect' AND enabled)
			FROM sync_writer_capabilities WHERE account_id=$1`, f.account).Scan(&reuse, &reuseOn, &inspectOn)
		syncDAssert(t, err == nil && reuse == 1 && reuseOn == 0 && inspectOn == 1,
			site+": the right reuse is not off on exactly one grant row beside the right inspect")
	}
	before2 := f.bindingRow(site + " before")
	holder, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holder transaction did not begin")
	defer func() { _ = holder.Rollback() }()
	var locked int
	err = holder.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM agents WHERE id=$1 FOR UPDATE) AS h", f.agent).Scan(&locked)
	syncDAssert(t, err == nil && locked == 1, site+": holder did not lock the agent's row")
	f.exec(site+": lock timeout failed", "SET LOCAL lock_timeout = '1500ms'")
	if answer != "" {
		r, err := f.observeRows(a)
		syncDAssert(t, err == nil && r.observed.String == answer && r.priorID == nil && r.priorEnvlpe == nil,
			site+": the repeated target_only observation waited for a lock or was not answered from the record")
		syncDAssert(t, f.bindingRow(site+" after") == before2, site+": the repeated target_only observation wrote the binding")
		return
	}
	_, err = f.observeRows(a)
	code, text := syncDObserveError(err)
	switch name {
	case "TerminalWithoutReuseReadMissCorrupt":
		syncDAssert(t, code == state && text == message, "observe3 refused TerminalWithoutReuseReadMissCorrupt: a recorded miss "+
			"outside its writer's shape, without the right reuse, was not refused D0003 before the right and the first lock")
	case "TerminalWithoutReuseCollisionTrue":
		syncDAssert(t, code == state && text == message, "observe3 refused TerminalWithoutReuseCollisionTrue: a terminal binding's "+
			"frozen collision true, without the right reuse, was not refused D0003 before the right and the first lock")
	default:
		syncDAssert(t, code == state && text == message, site+": the refusal was not raised before the first lock")
	}
}
