package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Ruling A80: sync_d_read refuses a locator whose authority-epoch text is not
// exactly the text sync_d_open admits for an issuer of the locator's own
// lifecycle epoch, `{"epoch":"<lifecycle>","scope":"account"}`, compared as
// text and NULL-safe, with D0002, in the statement both branches share, before
// read_last is recorded and whatever the ordinal. The locator is the receipt's
// for the ordinary read and the stored refusal row's own for the reuse read
// (A79). Every leaf builds the state as the tables' owner, after seeding, the
// way every D0002 leaf of this cut builds contradictory stored evidence; a
// binding's own writes are held to the exact text by sync_d_open and the
// completion trigger (the Closure leaves ...AuthorityEpochRespelled).
//
// Each fixture has its own lifecycle epoch, so that an epoch taken from
// anywhere but the row's own lifecycle is seen: Ordinary1 is a receipt at
// ordinal 1 of the historical stream with lifecycle 0; Ordinary2 the same at
// ordinal 2 with lifecycle 1; Reuse1 a refusal of another issuer at ordinal 1
// of its own stream with lifecycle 1; Reuse2 a refusal of the receipt's issuer
// at ordinal 2 of the receipt's stream with lifecycle 0. Every refused leaf
// compares the binding's records whole before and after the refused read
// (probed inside a savepoint); a refused read returns no row.

// syncDReadEpochKinds are the stored texts of A80's list, and the writer's
// own text (Canonical).
var syncDReadEpochKinds = []string{"Canonical", "NotJSON", "JSONArray", "JSONString", "JSONNumber", "JSONNull",
	"Spaced", "Reordered", "OtherEpoch", "OtherScope", "SQLNull", "SQLNullLifecycle"}

// syncDReadEpochFixtures are the four locators, each with its branch, ordinal
// and lifecycle epoch.
var syncDReadEpochFixtures = []string{"Ordinary1", "Ordinary2", "Reuse1", "Reuse2"}

// syncDReadEpochNames lists the leaves of TestSyncDAdmissionSQL/Read/ReadEpoch.
var syncDReadEpochNames = func() string {
	var names []string
	for _, fixture := range syncDReadEpochFixtures {
		for _, kind := range syncDReadEpochKinds {
			names = append(names, fixture+kind)
		}
	}
	return strings.Join(append(names, "OrdinaryRefusedBeforeRecord", "ReuseRefusedBeforeRecord"), " ")
}()

// syncDReadEpochPaths lists the leaves of syncDReadEpochNames under the parent
// and the two-session leaves of EpochLocks.
var syncDReadEpochPaths = func() string {
	var b strings.Builder
	for _, name := range strings.Fields(syncDReadEpochNames) {
		b.WriteString("\nTestSyncDAdmissionSQL/Read/ReadEpoch/" + name)
	}
	b.WriteString("\nTestSyncDAdmissionSQL/Read/EpochLocks/OrdinaryBeforePin")
	b.WriteString("\nTestSyncDAdmissionSQL/Read/EpochLocks/ReuseBeforePin")
	return b.String()
}()

// syncDEpochText is the stored authority-epoch text of a kind for a locator of
// the given lifecycle epoch; ok is false for SQL NULL.
func syncDEpochText(kind string, lifecycle int64) (string, bool) {
	own := strconv.FormatInt(lifecycle, 10)
	other := strconv.FormatInt(1-lifecycle, 10)
	switch kind {
	case "Canonical":
		return `{"epoch":"` + own + `","scope":"account"}`, true
	case "NotJSON":
		return `not json`, true
	case "JSONArray":
		return `[1]`, true
	case "JSONString":
		// The writer's object text as a JSON string, the way the capsule's
		// issuer carries it.
		return `"{\"epoch\":\"` + own + `\",\"scope\":\"account\"}"`, true
	case "JSONNumber":
		return `5`, true
	case "JSONNull":
		return `null`, true
	case "Spaced":
		return `{ "epoch" : "` + own + `", "scope" : "account" }`, true
	case "Reordered":
		return `{"scope":"account","epoch":"` + own + `"}`, true
	case "OtherEpoch":
		return `{"epoch":"` + other + `","scope":"account"}`, true
	case "OtherScope":
		return `{"epoch":"` + own + `","scope":"realm"}`, true
	}
	return "", false
}

// syncDEpochMarker is the restore marker of the lifecycle-1 incarnation the
// Ordinary2 fixture moves its receipt to (syncDOtherIssuerAt's).
var syncDEpochMarker = strings.Repeat("66", 16)

// storeEpoch writes, as the table's owner, the kind's text into the stored
// locator of the bound operation's receipt (table sync_receipts) or of its
// refusal of syncDReuseConflict (sync_reuse_refusals); SQL NULL drops the
// column's NOT NULL first, and SQLNullLifecycle stores NULL as the lifecycle
// epoch too. The immutability trigger is enabled again afterwards, so the
// helper can serve a committed seed.
func (f syncDBindingFixture) storeEpoch(failure, table, kind string, lifecycle int64) {
	f.t.Helper()
	where := "account_id=$1 AND operation_id=decode('" + syncDOp + "','hex')"
	if table == "sync_reuse_refusals" {
		where += " AND conflicting_commitment=decode('" + syncDReuseConflict + "','hex')"
	}
	f.exec(failure+": evidence trigger disable failed", "ALTER TABLE "+table+" DISABLE TRIGGER sync_evidence_immutable")
	text, ok := syncDEpochText(kind, lifecycle)
	var value any = text
	if !ok {
		value = nil
		f.exec(failure+": epoch NOT NULL drop failed", "ALTER TABLE "+table+" ALTER COLUMN issuer_authority_epoch DROP NOT NULL")
	}
	f.exec(failure+": epoch update failed", "UPDATE "+table+" SET issuer_authority_epoch=$2 WHERE "+where, f.account, value)
	if kind == "SQLNullLifecycle" {
		f.exec(failure+": lifecycle NOT NULL drop failed", "ALTER TABLE "+table+" ALTER COLUMN issuer_lifecycle_epoch DROP NOT NULL")
		f.exec(failure+": lifecycle update failed", "UPDATE "+table+" SET issuer_lifecycle_epoch=NULL WHERE "+where, f.account)
	}
	f.exec(failure+": evidence trigger enable failed", "ALTER TABLE "+table+" ENABLE TRIGGER sync_evidence_immutable")
}

// seedEpochOrdinary seeds the Ordinary1 (ordinal 1, lifecycle 0) or Ordinary2
// (ordinal 2, lifecycle 1) fixture: the A66 chain on the historical stream,
// the receipt of the bound operation at its last ordinal. It returns the
// receipt's locator.
func (f syncDBindingFixture) seedEpochOrdinary(failure string, ordinal int64) syncDRefusalAt {
	f.t.Helper()
	f.seedHistoricalChain(failure, ordinal)
	at := syncDRefusalAt{issuer: "fixture-issuer", stream: syncDReadHistoricalStream, key: "fixture-key", marker: syncDMarker,
		epoch: `{"epoch":"0","scope":"account"}`, ordinal: ordinal}
	if ordinal == 2 {
		at.lifecycle, at.marker, at.epoch = 1, syncDEpochMarker, `{"epoch":"1","scope":"account"}`
		f.exec(failure+": lifecycle-1 incarnation seed failed", `INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,1,decode($2,'hex'),decode(repeat('67',16),'hex'),decode(repeat('68',16),'hex'),'fixture','installed')`,
			f.account, at.marker)
		f.exec(failure+": receipt trigger disable failed", "ALTER TABLE sync_receipts DISABLE TRIGGER sync_evidence_immutable")
		f.exec(failure+": receipt incarnation move failed", `UPDATE sync_receipts SET issuer_lifecycle_epoch=1,
			issuer_restore_marker=decode($2,'hex'),issuer_authority_epoch=$3
			WHERE account_id=$1 AND operation_id=decode('`+syncDOp+`','hex')`, f.account, at.marker, at.epoch)
		f.exec(failure+": receipt trigger enable failed", "ALTER TABLE sync_receipts ENABLE TRIGGER sync_evidence_immutable")
	}
	return at
}

// seedEpochReuse seeds the Reuse1 (another issuer's stream, ordinal 1,
// lifecycle 1) or Reuse2 (the receipt's issuer and stream, ordinal 2,
// lifecycle 0) fixture and returns the refusal's locator and member.
func (f syncDBindingFixture) seedEpochReuse(failure string, ordinal int64) (syncDRefusalAt, []byte, []byte) {
	f.t.Helper()
	at := syncDRefusalAtReceipt(syncDReadFixtureStream, 2)
	if ordinal == 1 {
		at = syncDOtherIssuerAt(1)
		f.seedOtherIssuer(failure, at)
	}
	members, commit := f.seedReuse(failure, syncDReuseSeed{refusal: at})
	return at, members, commit
}

// ordinaryReadLast is the read_last an ordinary hit of this locator records.
func (at syncDRefusalAt) ordinaryReadLast() string {
	return strings.Replace(at.readLast(), `{"branch":"reuse",`, `{"branch":"ordinary",`, 1)
}

// syncDReadEpochLeaves runs TestSyncDAdmissionSQL/Read/ReadEpoch. Each call
// site owns its fatal text (A34); the parent rolls every leaf back.
func syncDReadEpochLeaves(f syncDBindingFixture, name string) string {
	f.bind("inbound")
	switch name {
	case "OrdinaryRefusedBeforeRecord", "ReuseRefusedBeforeRecord":
		f.epochRefusedBeforeRecord(name)
		return ""
	}
	cut := len("Reuse1")
	if strings.HasPrefix(name, "Ordinary") {
		cut = len("Ordinary1")
	}
	ordinal, kind := int64(name[cut-1]-'0'), name[cut:]
	if strings.HasPrefix(name, "Ordinary") {
		at := f.seedEpochOrdinary(name, ordinal)
		if kind == "Canonical" {
			r, err := f.syncDReadScan("")
			syncDAssert(f.t, err == nil && r.found, name+": the ordinary read of the writer's own epoch text did not answer found")
			var history map[string]any
			syncDAssert(f.t, json.Unmarshal(r.history, &history) == nil && reflect.DeepEqual(history, at.history()),
				name+": the ordinary read returned another locator than the receipt's")
			syncDAssert(f.t, r.ordinal.Valid && r.ordinal.Int64 == ordinal, name+": the ordinary read returned another ordinal")
			f.expectRecords(at.ordinaryReadLast(), "", name+" after the hit")
			return ""
		}
		f.storeEpoch(name, "sync_receipts", kind, at.lifecycle)
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			name+": an ordinary read of a receipt whose authority epoch is not its writer's text was not refused D0002")
		f.expectRecords("", "", name+" after the refused read")
		return ""
	}
	at, members, commit := f.seedEpochReuse(name, ordinal)
	if kind == "Canonical" {
		f.expectLocatorHit(name, at, members, commit)
		return ""
	}
	f.ordinaryFirst(name)
	f.expectRecords(syncDReuseOrdinaryReadLast, "", name+" after the ordinary read")
	f.storeEpoch(name, "sync_reuse_refusals", kind, at.lifecycle)
	f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
		name+": a reuse read of a refusal whose authority epoch is not its writer's text was not refused D0002")
	f.expectRecords(syncDReuseOrdinaryReadLast, "", name+" after the refused read")
	return ""
}

// epochRefusedBeforeRecord: for each branch, a locator whose epoch is a JSON
// array, which a read that recorded first would record and, at ordinal 1,
// answer found. The binding's whole capsule after the refused read is the one
// before it; the same read of the writer's own text afterwards records exactly
// its locator, so the record is the read's own.
func (f syncDBindingFixture) epochRefusedBeforeRecord(name string) {
	f.t.Helper()
	capsule := func(stage string) string {
		var text string
		err := f.tx.QueryRowContext(context.Background(), `SELECT manifest_version FROM sync_writer_capabilities
			WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&text)
		syncDAssert(f.t, err == nil, name+": the binding's capsule could not be read "+stage)
		return text
	}
	if name == "OrdinaryRefusedBeforeRecord" {
		at := f.seedEpochOrdinary(name, 1)
		f.storeEpoch(name, "sync_receipts", "JSONArray", at.lifecycle)
		before := capsule("before the refused read")
		f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0002",
			"OrdinaryRefusedBeforeRecord: an ordinary read of a receipt with an array epoch was not refused D0002")
		syncDAssert(f.t, capsule("after the refused read") == before,
			"OrdinaryRefusedBeforeRecord: the refused ordinary read left the binding's capsule changed")
		f.storeEpoch(name+" restored", "sync_receipts", "Canonical", at.lifecycle)
		r, err := f.syncDReadScan("")
		syncDAssert(f.t, err == nil && r.found, "OrdinaryRefusedBeforeRecord: the ordinary read of the restored receipt did not answer found")
		f.expectRecords(at.ordinaryReadLast(), "", name+" after the read of the restored receipt")
		return
	}
	at, members, commit := f.seedEpochReuse(name, 1)
	f.ordinaryFirst(name)
	f.storeEpoch(name, "sync_reuse_refusals", "JSONArray", at.lifecycle)
	before := capsule("before the refused read")
	f.statement(func() *sql.Row { return f.syncDReadProbe(syncDReuseConflict) }, "D0002",
		"ReuseRefusedBeforeRecord: a reuse read of a refusal with an array epoch was not refused D0002")
	syncDAssert(f.t, capsule("after the refused read") == before,
		"ReuseRefusedBeforeRecord: the refused reuse read left the binding's capsule changed")
	f.storeEpoch(name+" restored", "sync_reuse_refusals", "Canonical", at.lifecycle)
	r, err := f.syncDReadScan(syncDReuseConflict)
	syncDAssert(f.t, err == nil, "ReuseRefusedBeforeRecord: the reuse read of the restored refusal returned an error")
	f.expectReuseHitAt(r, at, syncDReuseBody, syncDReuseSig, members, commit, name+" restored")
	f.expectRecords(at.readLast(), "", name+" after the read of the restored refusal")
}

// syncDReadEpochLockLeaves registers TestSyncDAdmissionSQL/Read/EpochLocks: the
// A80 refusal comes before the first value of the locator is used. A second
// session holds the locator's verifier row FOR UPDATE; the read of a locator
// whose epoch is a JSON array is refused D0002 at once. A read that pinned the
// verifier row first would wait for it and end at the reader's lock timeout
// with 55P03; the timeout bounds the wait, and the SQLSTATE, not a sleep, is
// the proof. The reuse leaf's refusal has its own issuer, so the receipt
// issuer's row the ordinary read before it pins is another row.
func syncDReadEpochLockLeaves(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T))) {
	t.Helper()
	t.Run("EpochLocks", func(t *testing.T) {
		for _, name := range []string{"OrdinaryBeforePin", "ReuseBeforePin"} {
			leaf(t, name, func(t *testing.T) { syncDReadEpochLockLeaf(t, db, name) })
		}
	})
}

func syncDReadEpochLockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	site := "epoch lock " + name
	account := "fixture.Read.EpochLocks." + name
	at := syncDOtherIssuerAt(1)
	seed, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": seed transaction did not begin")
	defer func() { _ = seed.Rollback() }()
	syncDSeed(t, seed, site+" seed", account, account+".realm", account+".agent", "")
	sf := syncDBindingFixture{t: t, tx: seed, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	held := syncDReuseLockRows["VerifierHistory"].where
	if name == "OrdinaryBeforePin" {
		sf.seedReuse(site, syncDReuseSeed{receiptEpoch: `[1]`})
	} else {
		at.epoch = `[1]`
		sf.seedOtherIssuer(site, at)
		sf.seedReuse(site, syncDReuseSeed{refusal: at})
		held = `account_id=$1 AND issuer_id='fixture-other-issuer' AND authority_stream='fixture-other-stream'
			AND signing_key_id='fixture-other-key'`
	}
	syncDAssert(t, seed.Commit() == nil, site+": seed commit failed")
	reader, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": reader connection unavailable")
	defer func() { _ = reader.Close() }()
	readerTx, err := reader.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": reader transaction did not begin")
	defer func() { _ = readerTx.Rollback() }()
	rf := syncDBindingFixture{t: t, tx: readerTx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	rf.bind("inbound")
	if name == "ReuseBeforePin" {
		rf.ordinaryFirst(site)
	}
	holder, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": holding connection unavailable")
	defer func() { _ = holder.Close() }()
	holdTx, err := holder.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holding transaction did not begin")
	defer func() { _ = holdTx.Rollback() }()
	var locked int
	err = holdTx.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM sync_verifier_history WHERE "+held+" FOR UPDATE) AS held",
		account).Scan(&locked)
	syncDAssert(t, err == nil && locked == 1, site+": the second session could not hold the locator's verifier row")
	rf.exec(site+": lock timeout failed", "SET LOCAL lock_timeout = '2s'")
	if name == "OrdinaryBeforePin" {
		rf.statement(func() *sql.Row { return rf.syncDReadCall(nil) }, "D0002",
			site+": an ordinary read of a receipt with an array epoch was not refused D0002 before the verifier pin")
		return
	}
	rf.statement(func() *sql.Row { return rf.syncDReadProbe(syncDReuseConflict) }, "D0002",
		site+": a reuse read of a refusal with an array epoch was not refused D0002 before the verifier pin")
}

// syncDReuseOrderLockCases are the A76/A80 order leaves of the look's
// N-order: rules (2) and (3) refuse before the first lock. Each names the
// records the binding carries, written by the test as owner exactly as the
// real reads write them (the literals ReuseOrder compares whole with real
// reads), and the read it then makes. They cannot come from real reads in
// the reader's transaction: the ordinary read before them holds the
// operation row for share, so no second session could hold it.
var syncDReuseOrderLockCases = map[string]struct{ records, conflict, refusal string }{
	"Rule2MissRefusedBeforeLocks": {`{"read_last":` + syncDReuseOrdinaryReadLast + `,"read_miss":` + syncDReuseReadMissFirst + `}`,
		syncDReuseConflict, "a reuse read after a recorded miss of another digest"},
	"Rule2HitRefusedBeforeLocks": {`{"read_last":` + syncDReuseReadLast + `}`,
		syncDReuseMissing, "a reuse read after a recorded hit of another digest"},
	"Rule3AfterMissRefusedBeforeLocks": {`{"read_last":` + syncDReuseOrdinaryReadLast + `,"read_miss":` + syncDReuseReadMiss + `}`,
		"", "an ordinary read after a recorded miss"},
	"Rule3AfterHitRefusedBeforeLocks": {`{"read_last":` + syncDReuseReadLast + `}`,
		"", "an ordinary read after a recorded hit"},
}

// syncDReadReuseOrderRuleLockLeaf: a second session holds the operation row
// FOR UPDATE. First, as the control, an ordinary read of the binding with no
// record reaches that row and ends at a short lock timeout with 55P03; then,
// with the case's records, the case's read is refused D0001 at once.
func syncDReadReuseOrderRuleLockLeaf(t *testing.T, db *sql.DB, name string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	c := syncDReuseOrderLockCases[name]
	site := "reuse order lock " + name
	account := "fixture.Read.ReuseLocks." + name
	syncDReuseCommitted(ctx, t, db, account, site)
	holder, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": holding connection unavailable")
	defer func() { _ = holder.Close() }()
	holdTx, err := holder.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": holding transaction did not begin")
	defer func() { _ = holdTx.Rollback() }()
	row := syncDReuseLockRows["Operation"]
	var held int
	err = holdTx.QueryRowContext(ctx, "SELECT count(*) FROM (SELECT 1 FROM "+row.relation+" WHERE "+row.where+" FOR UPDATE) AS held",
		account).Scan(&held)
	syncDAssert(t, err == nil && held == 1, site+": the second session could not hold the operation row")
	reader, err := db.Conn(ctx)
	syncDAssert(t, err == nil, site+": reader connection unavailable")
	defer func() { _ = reader.Close() }()
	readerTx, err := reader.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(t, err == nil, site+": reader transaction did not begin")
	defer func() { _ = readerTx.Rollback() }()
	rf := syncDBindingFixture{t: t, tx: readerTx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
	rf.bind("inbound")
	rf.exec(site+": control lock timeout failed", "SET LOCAL lock_timeout = '100ms'")
	rf.statement(func() *sql.Row { return rf.syncDReadCall(nil) }, "55P03",
		site+": an ordinary read with no record did not wait for the held operation row")
	rf.exec(site+": lock timeout failed", "SET LOCAL lock_timeout = '2s'")
	rf.patch(site+": records patch failed", c.records)
	rf.statement(func() *sql.Row {
		if c.conflict == "" {
			return rf.syncDReadCall(nil)
		}
		return rf.syncDReadProbe(c.conflict)
	}, "D0001", site+": "+c.refusal+" was not refused D0001 before the operation lock")
}
