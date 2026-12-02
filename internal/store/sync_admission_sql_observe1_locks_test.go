package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Two-session leaves of sync_d_observe (A54, A72, A85): every row lock the
// collision path takes is asked for by a second session with FOR UPDATE
// NOWAIT, FOR NO KEY UPDATE NOWAIT, FOR SHARE NOWAIT and FOR KEY SHARE NOWAIT
// while the caller's transaction is open, which pins the lock's mode, and
// again after the caller committed, when every request is granted; rows that
// differ from a locked one in a single key are granted throughout. The race
// leaves change the target by a direct write while the call waits for the
// agent's row, and show the target read again after the lock (A90). No leaf
// waits on a sleep: a wait is a bounded poll of pg_locks.

const syncDObserveLockPaths = `
TestSyncDAdmissionSQL/Observe/Locks/Source
TestSyncDAdmissionSQL/Observe/Locks/Inbound
TestSyncDAdmissionSQL/Observe/Locks/InboundOriginalFirst
TestSyncDAdmissionSQL/Observe/Locks/InboundIssuerFirst
TestSyncDAdmissionSQL/Observe/Locks/InboundSameMarker
TestSyncDAdmissionSQL/Observe/Race/AgentDeleted
TestSyncDAdmissionSQL/Observe/Race/AgentMoved
TestSyncDAdmissionSQL/Observe/Race/RealmDeleted
TestSyncDAdmissionSQL/Observe/Race/RealmDeletedPreferenceHeld
TestSyncDAdmissionSQL/Observe/Race/RealmMoved
TestSyncDAdmissionSQL/Observe/Race/Unchanged
TestSyncDAdmissionSQL/Observe/Race/Touched`

const (
	syncDObserveSourceOp = "12121212121212121212121212121212"
	syncDObserveLowMark  = "11111111111111111111111111111111"
)

// syncDObserveKey is an incarnation's full primary key below the account.
type syncDObserveKey struct{ lifecycle, marker string }

// syncDObserveVariants are the openings' original and issuing incarnations.
var syncDObserveVariants = map[string][2]syncDObserveKey{
	"":                     {{"0", syncDMarker}, {"0", syncDMarker}},
	"MarkerOrigFirst":      {{"0", syncDMarker}, {"0", syncDOpenTarget}},
	"MarkerIssuerFirst":    {{"0", syncDMarker}, {"0", syncDObserveLowMark}},
	"LifecycleOrigFirst":   {{"0", syncDMarker}, {"1", syncDObserveLowMark}},
	"LifecycleIssuerFirst": {{"1", syncDMarker}, {"0", syncDOpenTarget}},
	"LifecycleSameMarker":  {{"0", syncDMarker}, {"1", syncDMarker}},
}

// syncDObserveExtraKeys are the incarnations seeded beside the fixture's own
// (0, syncDMarker), in this account and in its peer.
var syncDObserveExtraKeys = []syncDObserveKey{{"0", syncDOpenTarget}, {"0", syncDObserveLowMark}, {"1", syncDObserveLowMark},
	{"1", syncDMarker}, {"1", syncDOpenTarget}}

// syncDObserveCommitted seeds the account of a two-session leaf in a
// committed transaction: the target's preference row, a second agent of the
// realm with its own preference, every incarnation the variants name, the
// issuer's verifier row and three that differ from it in one key, and the
// two collision competitors (inbound sequence 9, source candidate 1).
func syncDObserveCommitted(ctx context.Context, t *testing.T, db *sql.DB, account, site string) {
	t.Helper()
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
	for _, v := range [][3]string{{"fixture-issuer", "fixture-stream", "fixture-key"}, {"other-issuer", "fixture-stream", "fixture-key"},
		{"fixture-issuer", "other-stream", "fixture-key"}, {"fixture-issuer", "fixture-stream", "other-key"}} {
		f.exec(site+": verifier insert failed", `INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
			VALUES ($1,$2,$3,$4,decode(repeat('55',32),'hex'),'2026-01-01')`, f.account, v[0], v[1], v[2])
	}
	in := f.openInput("inbound")
	f.seedOpenRetained(newSyncDOpenRetained(in, syncDPeerOp), site+": inbound competitor")
	src := newSyncDOpenRetained(f.openInput("source"), syncDObserveSourceOp)
	src.origin["original_sequence"] = "1"
	f.seedOpenRetained(src, site+": source competitor")
	syncDAssert(t, tx.Commit() == nil, site+": seed commit failed")
}

// syncDObserveRow names a row a second session asks for; $1 is the account.
type syncDObserveRow struct{ name, relation, where string }

func syncDObserveIncarnationRow(name string, key syncDObserveKey) syncDObserveRow {
	return syncDObserveRow{name, "sync_incarnations", "account_id=$1 AND lifecycle_epoch=" + key.lifecycle +
		" AND restore_marker=decode('" + key.marker + "','hex')"}
}

var (
	syncDObserveAgentRow  = syncDObserveRow{"agent", "agents", "id=$1 || '.agent'"}
	syncDObservePrefRow   = syncDObserveRow{"preference", "agent_dashboard_preferences", "agent_id=$1 || '.agent'"}
	syncDObserveVerifyRow = syncDObserveRow{"verifier", "sync_verifier_history",
		"account_id=$1 AND issuer_id='fixture-issuer' AND authority_stream='fixture-stream' AND signing_key_id='fixture-key'"}
	// Rows that differ from a locked one in one key, and the target's realm,
	// which L4 joins but does not lock ("FOR UPDATE OF the agent"); none may be
	// locked.
	syncDObserveDecoys = []syncDObserveRow{
		{"realm", "realms", "id=$1 || '.realm'"},
		{"second agent", "agents", "id=$1 || '.agent.second'"},
		{"second preference", "agent_dashboard_preferences", "agent_id=$1 || '.agent.second'"},
		{"other-issuer verifier", "sync_verifier_history", "account_id=$1 AND issuer_id='other-issuer'"},
		{"other-stream verifier", "sync_verifier_history", "account_id=$1 AND authority_stream='other-stream'"},
		{"other-key verifier", "sync_verifier_history", "account_id=$1 AND signing_key_id='other-key'"},
		{"other-account verifier", "sync_verifier_history",
			"account_id=$1 || '.peer' AND issuer_id='fixture-issuer' AND authority_stream='fixture-stream' AND signing_key_id='fixture-key'"},
	}
)

// syncDObserveModes are a second session's requests, in the order of the
// expectations below.
var syncDObserveModes = []string{"FOR UPDATE NOWAIT", "FOR NO KEY UPDATE NOWAIT", "FOR SHARE NOWAIT", "FOR KEY SHARE NOWAIT"}

// syncDObserveHeld is what a second session gets from each request while the
// caller holds the row in the named mode: 55P03 or granted ("").
var syncDObserveHeld = map[string][4]string{
	"update":    {"55P03", "55P03", "55P03", "55P03"},
	"share":     {"55P03", "55P03", "", ""},
	"key share": {"55P03", "", "", ""},
}

// syncDObserveCaller opens the caller's binding (inbound or source, on the
// named variant's incarnations) on its own connection.
func syncDObserveCaller(ctx context.Context, t *testing.T, db *sql.DB, account, mode, variant, site string,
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
	in := f.openInput(mode)
	keys := syncDObserveVariants[variant]
	if mode == "inbound" {
		in.incoming["original_lifecycle_epoch"] = keys[0].lifecycle
		in.subjectContext()["incarnation"] = syncDOpenObject{"lifecycle_epoch": keys[0].lifecycle, "restore_marker": keys[0].marker}
		in.issuer["issuer_lifecycle_epoch"] = keys[1].lifecycle
		in.issuer["issuer_restore_marker"] = keys[1].marker
		in.issuer["issuer_authority_epoch"] = `{"epoch":"` + keys[1].lifecycle + `","scope":"account"}`
	}
	got := f.openAccepted(in, site+": caller opening")
	f.xid, f.pid = got.xid, got.pid
	return f, conn
}

// syncDObserveAsk asks for a row and requires the expected answer.
func syncDObserveAsk(ctx context.Context, t *testing.T, probe *sql.Conn, account string, row syncDObserveRow, mode, want, fatal string) {
	t.Helper()
	state, matched := syncDReuseAsk(ctx, probe, row.relation, row.where, mode, account)
	syncDAssert(t, matched && state == want, fatal)
}

// syncDObserveLockLeaves registers the lock and race leaves.
func syncDObserveLockLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("Locks", func(t *testing.T) {
		for _, name := range []string{"Source", "Inbound", "InboundOriginalFirst", "InboundIssuerFirst", "InboundSameMarker"} {
			leaf(t, name, func(t *testing.T) { syncDObserveLockLeaf(t, db, name) })
		}
	})
	t.Run("Race", func(t *testing.T) {
		for _, name := range []string{"AgentDeleted", "AgentMoved", "RealmDeleted", "RealmDeletedPreferenceHeld", "RealmMoved",
			"Unchanged", "Touched"} {
			leaf(t, name, func(t *testing.T) { syncDObserveRaceLeaf(t, db, name) })
		}
	})
}

// syncDObserveLockLeaf: the caller observes a collision; a second session
// asks for every locked row in four modes, and for the decoys, while the
// caller is open and after it committed (the completion trigger accepts a
// binding that observed).
func syncDObserveLockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe lock " + name
	account := "fixture.Observe.Locks." + name
	syncDObserveCommitted(ctx, t, db, account, site)
	peerTx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": peer seed did not begin")
	syncDSeed(t, peerTx, site+" peer seed", account+".peer", account+".peer.realm", account+".peer.agent", "")
	peer := syncDBindingFixture{t: t, tx: peerTx, account: account + ".peer"}
	for _, key := range syncDObserveExtraKeys {
		peer.exec(site+": peer incarnation insert failed", `INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,$2::bigint,decode($3,'hex'),decode(md5($2 || $3),'hex'),decode(md5($3 || $2),'hex'),'fixture','installed')`,
			peer.account, key.lifecycle, key.marker)
	}
	peer.exec(site+": peer verifier insert failed", `INSERT INTO sync_verifier_history(account_id,issuer_id,authority_stream,signing_key_id,public_key,valid_from)
		VALUES ($1,'fixture-issuer','fixture-stream','fixture-key',decode(repeat('55',32),'hex'),'2026-01-01')`, peer.account)
	syncDAssert(t, peerTx.Commit() == nil, site+": peer seed commit failed")
	mode, purpose, variant := "inbound", "ordinary", map[string]string{"InboundOriginalFirst": "MarkerOrigFirst",
		"InboundIssuerFirst": "MarkerIssuerFirst", "InboundSameMarker": "LifecycleSameMarker"}[name]
	if name == "Source" {
		mode, purpose = "source", "source"
	}
	f, conn := syncDObserveCaller(ctx, t, db, account, mode, variant, site, nil)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	f.observeCollision(f.observeArgs(purpose), site+": the caller's collision observe failed")
	keys := syncDObserveVariants[variant]
	// In the order the caller takes them, so a census kill is the same
	// probe on every run.
	type lockedRow struct {
		row  syncDObserveRow
		held string
	}
	locked := []lockedRow{{syncDObserveAgentRow, "update"}, {syncDObservePrefRow, "update"},
		{syncDObserveIncarnationRow("original incarnation", keys[0]), "key share"}}
	if mode == "inbound" {
		locked = append(locked, lockedRow{syncDObserveIncarnationRow("issuing incarnation", keys[1]), "key share"},
			lockedRow{syncDObserveVerifyRow, "share"})
	}
	probe, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": probe connection unavailable")
	defer func() { _ = probe.Close() }()
	for _, l := range locked {
		row, held := l.row, l.held
		for i, req := range syncDObserveModes {
			syncDObserveAsk(ctx, t, probe, account, row, req, syncDObserveHeld[held][i],
				fmt.Sprintf("%s: %s asked %s while the caller was open did not get %q", site, row.name, req, syncDObserveHeld[held][i]))
		}
	}
	decoys := syncDObserveDecoys
	for _, key := range append([]syncDObserveKey{{"0", syncDMarker}}, syncDObserveExtraKeys...) {
		lockedKey := key == keys[0] || (mode == "inbound" && key == keys[1])
		if !lockedKey {
			decoys = append(decoys, syncDObserveIncarnationRow("incarnation "+key.lifecycle+"/"+key.marker[:2], key))
		} else {
			decoys = append(decoys, syncDObserveIncarnationRow("other-account incarnation "+key.lifecycle+"/"+key.marker[:2], key))
		}
	}
	if mode == "source" {
		decoys = append(decoys, syncDObserveVerifyRow)
	}
	for _, row := range decoys {
		where := row.where
		if strings.HasPrefix(row.name, "other-account incarnation") {
			where = strings.Replace(where, "account_id=$1", "account_id=$1 || '.peer'", 1)
		}
		syncDObserveAsk(ctx, t, probe, account, syncDObserveRow{row.name, row.relation, where}, "FOR UPDATE NOWAIT", "",
			site+": "+row.name+" was locked by the caller")
	}
	syncDAssert(t, f.tx.Commit() == nil, site+": the caller's binding that observed did not commit")
	for _, l := range locked {
		for _, req := range syncDObserveModes {
			syncDObserveAsk(ctx, t, probe, account, l.row, req, "", site+": "+l.row.name+" asked "+req+" after the caller ended was not granted")
		}
	}
}

// syncDObserveCall runs an observe on the caller's transaction in the
// background.
func syncDObserveCall(f syncDBindingFixture, a syncDObserveArgs) <-chan error {
	done := make(chan error, 1)
	go func() {
		r, err := f.observeRows(a)
		if err == nil && (!r.observed.Valid || r.observed.String != "collision" || r.priorID != nil || r.priorEnvlpe != nil) {
			err = fmt.Errorf("observe answered %v", r.observed)
		}
		done <- err
	}()
	return done
}

// syncDObserveWaiting polls until the caller's backend waits for a lock,
// failing if the call returns first or the context ends.
func syncDObserveWaiting(ctx context.Context, t *testing.T, db *sql.DB, pid int, done <-chan error, fatal string) {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			t.Fatalf("%s: the call returned before it waited (%v)", fatal, err != nil)
		case <-ctx.Done():
			t.Fatal(fatal + ": the call did not wait before the deadline")
		case <-tick.C:
			var waiting bool
			err := db.QueryRowContext(ctx, "SELECT EXISTS (SELECT FROM pg_locks WHERE pid=$1 AND NOT granted)", pid).Scan(&waiting)
			syncDAssert(t, err == nil, fatal+": lock lookup failed")
			if waiting {
				return
			}
		}
	}
}

// syncDObserveRaceLeaf (A90): a second session holds the opened agent's row;
// the caller's observe passes sync_d_preflight on the committed rows and waits
// at the agent's lock; while it waits, the second session writes the target
// directly and commits. A target that is no longer the live opened one is
// refused D0001 at the target; in RealmDeletedPreferenceHeld a third session
// holds the preference row (the lock after the agent's) and the refused call
// must never wait for it, which pins the recheck before that lock. A target
// that is still live is answered and recorded. The realm's change is the case
// a single lock-and-select statement cannot see: a wait re-reads only the
// locked row. (No row is probed after a refusal: the routine's exception block
// is a subtransaction, so a refusal releases every row it locked.)
func syncDObserveRaceLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	site := "observe race " + name
	account := "fixture.Observe.Race." + name
	syncDObserveCommitted(ctx, t, db, account, site)
	f, conn := syncDObserveCaller(ctx, t, db, account, "inbound", "", site, nil)
	defer func() { _ = conn.Close() }()
	defer func() { _ = f.tx.Rollback() }()
	changer, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": changer transaction did not begin")
	defer func() { _ = changer.Rollback() }()
	var locked int
	err = changer.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM agents WHERE id=$1 FOR UPDATE) AS h", f.agent).Scan(&locked)
	syncDAssert(t, err == nil && locked == 1, site+": the changer did not hold the agent's row")
	holderPid := 0
	if name == "RealmDeletedPreferenceHeld" {
		prefHolder, err := db.BeginTx(ctx, nil)
		syncDAssert(t, err == nil, site+": preference holder transaction did not begin")
		defer func() { _ = prefHolder.Rollback() }()
		err = prefHolder.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM (SELECT 1 FROM agent_dashboard_preferences
			WHERE agent_id=$1 FOR UPDATE) AS h`, f.agent).Scan(&holderPid)
		syncDAssert(t, err == nil && holderPid != 0, site+": the preference holder did not hold the preference row")
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.observeRows(f.observeArgs("ordinary"))
		done <- err
	}()
	syncDObserveWaiting(ctx, t, db, f.pid, done, site)
	g := syncDBindingFixture{t: t, tx: changer, account: account, realm: f.realm, agent: f.agent}
	g.observeToggleOriginal(false, site+": changer original right off failed")
	switch name {
	case "AgentDeleted":
		g.exec(site+": agent delete failed", "UPDATE agents SET deleted_at=now() WHERE id=$1", f.agent)
	case "AgentMoved":
		g.exec(site+": other realm insert failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".moved", account)
		g.exec(site+": agent preference delete failed", "DELETE FROM agent_dashboard_preferences WHERE agent_id=$1", f.agent)
		g.exec(site+": agent move failed", "UPDATE agents SET realm_id=$2 WHERE id=$1", f.agent, f.realm+".moved")
	case "RealmDeleted", "RealmDeletedPreferenceHeld":
		// A second live realm of the account stays, so only the target's own
		// realm decides.
		g.exec(site+": second realm insert failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".second", account)
		g.exec(site+": realm delete failed", `UPDATE realms SET deleted_at=now(), email_route_state='retired',
			email_route_generation=2, email_route_operation_id='fixture-delete' WHERE id=$1`, f.realm)
	case "RealmMoved":
		// The realm goes to another account; its preference rows reference
		// it by (account, realm), so they go first.
		peer := g.peer(site + " peer")
		peer.observeToggleOriginal(false, site+": peer original right off failed")
		g.exec(site+": realm preferences delete failed", "DELETE FROM agent_dashboard_preferences WHERE realm_id=$1", f.realm)
		g.exec(site+": realm move failed", "UPDATE realms SET account_id=$2 WHERE id=$1", f.realm, peer.account)
		peer.observeToggleOriginal(true, site+": peer original right on failed")
	case "Touched":
		// Both rows get a new version that is still the live opened target.
		g.exec(site+": agent touch failed", "UPDATE agents SET name=name || '.touched' WHERE id=$1", f.agent)
		g.exec(site+": realm touch failed", "UPDATE realms SET name=name || '.touched' WHERE id=$1", f.realm)
	}
	g.observeToggleOriginal(true, site+": changer original right on failed")
	syncDAssert(t, changer.Commit() == nil, site+": the change did not commit")
	observed := syncDObserveRaceOutcome(ctx, t, db, f.pid, holderPid, done, site)
	if name == "Unchanged" || name == "Touched" {
		syncDAssert(t, observed == nil, site+": a target still live after the wait was not answered collision")
		f.expectObserved("ordinary", site)
		return
	}
	code, text := syncDObserveError(observed)
	syncDAssert(t, code == "D0001" && text == syncDObsNotLive, site+": a target changed while the call waited for it was not refused as not live")
}

// syncDObserveRaceOutcome returns the caller's answer once the change has
// committed. With a holder's backend, it fails as soon as the caller waits for
// a lock that backend holds (a row lock's wait is on the holder's transaction).
func syncDObserveRaceOutcome(ctx context.Context, t *testing.T, db *sql.DB, pid, holderPid int, done <-chan error, site string) error {
	t.Helper()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			t.Fatal(site + ": the call did not return after the change committed")
		case <-tick.C:
			if holderPid == 0 {
				continue
			}
			var waits bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks AS w JOIN pg_locks AS h
				ON h.locktype = 'transactionid' AND h.transactionid = w.transactionid AND h.granted AND h.pid = $2
				WHERE w.pid = $1 AND w.locktype = 'transactionid' AND NOT w.granted)`, pid, holderPid).Scan(&waits)
			syncDAssert(t, err == nil, site+": lock lookup failed")
			syncDAssert(t, !waits, site+": an observe refused at its target waited for the preference row")
		}
	}
}
