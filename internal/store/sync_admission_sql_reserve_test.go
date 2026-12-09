package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Piece FIN1 of the FinishSQL cut: sync_d_reserve of the class A over the
// binding that sync_d_stage moved to staged (SPEC3:707 "For A verify an exact
// sealed stage", matrix row 81). The role-free leaves of
// TestSyncDAdmissionSQL/Reserve: what one call writes (the capsule only, as
// an image before and after, beside a peer account's rows that stay
// identical), its return, every refusal with its SQLSTATE and its exact
// message after which nothing is written and the binding is as it was, the
// stream's frontier and prefix, and the commit of a reserved binding, which
// the completion trigger refuses until the finish exists. SQL authenticates
// nothing here (A2). Every leaf owns its fatal text (A34).

// The messages the routine raises, one per check; the denial of
// sync_d_require, the shape, the disposition and the capsule's cast are
// shared with the other entries (0004:177, :2081).
const (
	syncDRsvDenied      = "sync admission denied"
	syncDRsvDisposition = "sync admission capsule disposition corrupt"
	syncDRsvNoBranch    = "sync admission denied: reserve operation has no branch"
	syncDRsvNoReuse     = "sync admission denied: reserve reuse not installed"
	syncDRsvNotOpened   = "sync admission denied: reserve target not opened"
	syncDRsvRepeated    = "sync admission reserve repeated"
	syncDRsvNoRefusal   = "sync admission denied: reserve refusal not installed"
	syncDRsvNotStaged   = "sync admission denied: reserve phase not staged"
	syncDRsvStagedBad   = "sync admission capsule staged corrupt"
	syncDRsvBranch      = "sync admission reserve branch not derived"
	syncDRsvShape       = "sync admission shape"
	syncDRsvIssuer      = "sync admission denied: reserve issuer not bound"
	syncDRsvOriginal    = "sync admission denied: reserve original not staged"
	syncDRsvInput       = "sync admission denied: reserve input not staged"
	syncDRsvConflicting = "sync admission denied: reserve conflicting on ordinary"
	syncDRsvDecision    = "sync admission denied: reserve decision not applied"
	syncDRsvCausal      = "sync admission denied: reserve causal not staged"
	syncDRsvNotExact    = "sync admission reserve stage not exact"
	syncDRsvTouchTime   = "sync admission reserve touch time not row time"
	syncDRsvFrontier    = "sync admission reserve stream contradiction"
	syncDRsvPrefix      = "sync admission read contradiction"
	syncDRsvCast        = "sync admission capsule cast failure"
)

// The default opening's issuer stream (newSyncDOpenInput) and the result
// commitment the default decision proposes.
const (
	syncDRsvStream    = "fixture-stream"
	syncDRsvResultHex = "cdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd"
	syncDRsvZeroHex   = "0000000000000000000000000000000000000000000000000000000000000000"
)

const syncDReserveStatement = `SELECT r.ordinal, encode(r.previous_prefix, 'hex'),
	to_char(r.settled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
	FROM sync_d_reserve($1,decode($2,'hex'),$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb,$10,$11,$12::jsonb) AS r`

// syncDReserveArgs are the arguments of one call. issuer, original and
// decision are an object (marshalled), raw JSON text, or nil (SQL NULL).
type syncDReserveArgs struct {
	op                         string
	xid                        int64
	pid                        int
	realm, agent, branch       any
	issuer, original, decision any
	input, conflicting         any
}

// syncDReserveOut is one returned row: the ordinal, the previous prefix
// (hex) and the settlement (UTC text, microseconds).
type syncDReserveOut struct {
	ordinal           int64
	previous, settled string
	err               error
}

// reserveDecision is the applied decision of the default stage: the codec's
// preference_revision over the staged generation and this operation
// (internal/syncprotocol/wire.go:602-604), with a result commitment.
func (f syncDBindingFixture) reserveDecision() syncDOpenObject {
	return syncDOpenObject{"status": "accepted", "reason": "applied", "result": syncDRsvResultHex,
		"causal": syncDOpenObject{"kind": "preference_revision",
			"object_generation": hex.EncodeToString(syncDStgGeneration), "operation_id": syncDOp}}
}

// reserveArgs are the default arguments for the leaf's staged binding: H is
// the opening's issuer, O the stage's original, the first digest the staged
// input, no conflicting digest.
func (f syncDBindingFixture) reserveArgs(in syncDOpenInput) syncDReserveArgs {
	original := syncDOpenObject{"comparison_key_id": syncDStgKey}
	for k, v := range in.incoming {
		original[k] = v
	}
	issuer := syncDOpenObject{}
	for k, v := range in.issuer {
		issuer[k] = v
	}
	return syncDReserveArgs{op: syncDOp, xid: f.xid, pid: f.pid, realm: f.realm, agent: f.agent, branch: "ordinary",
		issuer: issuer, original: original, decision: f.reserveDecision(), input: syncDStgInput}
}

type syncDReserveQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func syncDReserveQuery(ctx context.Context, q syncDReserveQueryer, a syncDReserveArgs, account string) syncDReserveOut {
	rows, err := q.QueryContext(ctx, syncDReserveStatement, account, a.op, a.xid, a.pid, a.realm, a.agent, a.branch,
		syncDStageJSON(a.issuer), syncDStageJSON(a.original), a.input, a.conflicting, syncDStageJSON(a.decision))
	if err != nil {
		return syncDReserveOut{err: err}
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return syncDReserveOut{err: err}
		}
		return syncDReserveOut{err: sql.ErrNoRows}
	}
	var out syncDReserveOut
	if err := rows.Scan(&out.ordinal, &out.previous, &out.settled); err != nil {
		return syncDReserveOut{err: err}
	}
	if rows.Next() {
		return syncDReserveOut{err: errors.New("more than one reserve row")}
	}
	out.err = rows.Err()
	return out
}

func (f syncDBindingFixture) reserveRows(a syncDReserveArgs) syncDReserveOut {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return syncDReserveQuery(ctx, f.tx, a, f.account)
}

// reserveReady opens, observes `absent` and stages the leaf's binding
// through the real routines (shape changes the default input), and requires
// the phase staged.
func (f *syncDBindingFixture) reserveReady(shape func(*syncDOpenInput), site string) syncDOpenInput {
	f.t.Helper()
	in := f.stageReady(shape, site)
	f.stageAccepted(f.stageArgs(in), site+": the stage before the reserve")
	present, exact := f.capsuleKey("phase", `"staged"`, site)
	syncDAssert(f.t, present && exact, f.text(site+": the binding is not staged before the reserve"))
	return in
}

// reserveAccepted calls the routine and requires one row.
func (f syncDBindingFixture) reserveAccepted(a syncDReserveArgs, fatal string) syncDReserveOut {
	f.t.Helper()
	out := f.reserveRows(a)
	syncDAssert(f.t, out.err == nil, f.text(fatal+": the reserve was not accepted"))
	return out
}

// syncDReserveStreamQuery is the image of one account's rows of the three
// stream relations the reserve must not write (the acceptance counter, the
// outbox, the receipts), each ordered by its full primary key.
const syncDReserveStreamQuery = `SELECT jsonb_build_array(
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.issuer_stream), '[]') FROM sync_acceptance_counter x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.issuer_stream, x.through_ordinal), '[]') FROM sync_publication_outbox x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.operation_id), '[]') FROM sync_receipts x WHERE x.account_id = $1))::text`

// reserveImage is the account's image: the eight relations of the stage and
// the three stream relations, as one text. Both parts are read here and each
// must hold its relations (A115 B7: an image that is empty or holds one
// part only compares two wrong images); Helpers/ImageSeesPeerWrites shows
// that a write of either part changes it.
func (f syncDBindingFixture) reserveImage(account, fatal string) string {
	f.t.Helper()
	stage := f.stageImage(account, fatal)
	stream := f.reserveStreamImage(account, fatal)
	syncDAssert(f.t, len(stage) == len(syncDStageRelations), f.text(fatal+": the image has no stage part"))
	return syncDStageImageText(stage) + " " + stream
}

// reserveStreamImage is the account's three stream relations as text.
func (f syncDBindingFixture) reserveStreamImage(account, fatal string) string {
	f.t.Helper()
	var stream string
	err := f.tx.QueryRowContext(context.Background(), syncDReserveStreamQuery, account).Scan(&stream)
	syncDAssert(f.t, err == nil, f.text(fatal+": stream image unavailable"))
	var parts []json.RawMessage
	syncDAssert(f.t, json.Unmarshal([]byte(stream), &parts) == nil && len(parts) == 3, f.text(fatal+": the stream image does not hold its three relations"))
	return stream
}

// reservePhase is the binding's stored phase.
func (f syncDBindingFixture) reservePhase(fatal string) string {
	f.t.Helper()
	var phase string
	syncDAssert(f.t, json.Unmarshal(f.capsule(fatal)["phase"], &phase) == nil, f.text(fatal+": the phase is not a string"))
	return phase
}

// reserveRefused runs the call inside a savepoint and requires the exact
// SQLSTATE and message, the leaf's literals. A refusal is an error: the
// statement keeps nothing of its own (A88), and the only call that writes is
// one that returns, which this check fails. (A115 N16: the comparisons of the
// account's image, the binding's row and its phase after ROLLBACK TO
// SAVEPOINT could not fail and are gone; Helpers/RefusalIsTheLiteral shows
// that another message of the same SQLSTATE fails this check.) Every
// refusal leaf asserts through this wrapper, so the wrapper has a control
// of its own (A116): Helpers/RefusedFailsItsLeaf calls it with a record in
// place of the test and requires a failure, with the leaf's own text,
// exactly when the call was not refused as the leaf states.
func (f syncDBindingFixture) reserveRefused(a syncDRefusalCall, state, message, fatal string) {
	f.t.Helper()
	f.reserveRefusedTo(a, state, message, fatal, func(refused bool) {
		if !refused {
			f.reserveFailed(f.text(fatal))
		}
	})
}

// reserveFailed delivers a refusal leaf's failure: to the control's record
// when the fixture carries one, to the test otherwise.
func (f syncDBindingFixture) reserveFailed(text string) {
	f.t.Helper()
	if f.refusalLog != nil {
		*f.refusalLog = append(*f.refusalLog, text)
		return
	}
	f.t.Fatal(text)
}

// syncDReserveAsStated is the refusal check's whole decision: the SQLSTATE
// and the message observed in the call's answer are the stated ones,
// character for character. The observation is made here, so that no wrapper
// holds an observed text (A119). A routine gives only its own texts, so
// Helpers/RefusalIsTheLiteral also drives the decision by itself, over
// answers no call gives (A118).
func syncDReserveAsStated(answer error, state, message string) bool {
	code, text := syncDObserveError(answer)
	return code == state && text == message
}

// syncDRefusalCall is one call of an entry under test, the statement a
// parameter of the refusal wrappers (piece FIN2: the finish's leaves assert
// through reserveRefused and reserveRefusedTo as the reserve's do). Its
// answer is the call's error, nil when the entry accepted it.
type syncDRefusalCall interface {
	answer(f syncDBindingFixture) error
}

// answer makes one reserve call.
func (a syncDReserveArgs) answer(f syncDBindingFixture) error { return f.reserveRows(a).err }

// reserveRefusedTo makes the call inside a savepoint and reports whether it
// was refused with exactly state and message; the savepoint is then undone.
func (f syncDBindingFixture) reserveRefusedTo(a syncDRefusalCall, state, message, fatal string, report func(bool)) {
	f.t.Helper()
	f.exec(fatal+": probe savepoint failed", "SAVEPOINT sync_d_reserve_probe")
	answer := a.answer(f)
	report(syncDReserveAsStated(answer, state, message))
	f.exec(fatal+": probe savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_reserve_probe")
	f.exec(fatal+": probe savepoint release failed", "RELEASE SAVEPOINT sync_d_reserve_probe")
}

// reserveCounter seeds the account's acceptance counter of a stream.
func (f syncDBindingFixture) reserveCounter(stream string, last int64, site string) {
	f.t.Helper()
	f.exec(site+": acceptance counter seed failed",
		"INSERT INTO sync_acceptance_counter (account_id,issuer_stream,last_accepted) VALUES ($1,$2,$3)", f.account, stream, last)
}

// reserveMember seeds one outbox member of a stream without a receipt (the
// operation reference is NULL, 0001:202) and returns its prefix commitment;
// the descriptor and the commitment are computed here (prefixDescriptor,
// prefixCommit), apart from the SQL.
func (f syncDBindingFixture) reserveMember(stream string, ordinal int64, previous []byte, site string) []byte {
	f.t.Helper()
	op, err := hex.DecodeString(syncDPeerOp)
	syncDAssert(f.t, err == nil, f.text(site+": member operation decode failed"))
	descriptor := prefixDescriptor(previous, op, bytes.Repeat([]byte{0xcc}, 32), bytes.Repeat([]byte{byte(ordinal)}, 32), false)
	commitment := prefixCommit(f.account, stream, ordinal, descriptor)
	f.exec(site+": outbox member seed failed", `INSERT INTO sync_publication_outbox
		(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members) VALUES ($1,$2,$3,$4,$5)`,
		f.account, stream, ordinal, commitment, descriptor)
	return commitment
}

// reserveChain seeds the outbox members 1..n of a stream, linked, and
// returns the last commitment (the zero predecessor for n = 0).
func (f syncDBindingFixture) reserveChain(stream string, n int64, site string) []byte {
	f.t.Helper()
	previous := make([]byte, 32)
	for i := int64(1); i <= n; i++ {
		previous = f.reserveMember(stream, i, previous, fmt.Sprintf("%s member %d", site, i))
	}
	return previous
}

// syncDReserveRunGroup runs one role-free group: each leaf on its own
// connection and READ COMMITTED transaction, seeded, and rolled back. (A115
// N16: the check that a separate backend finds nothing of the leaf's
// accounts committed ran after this rollback, where nothing can be
// committed; a leaf that commits asserts the refusal of COMMIT itself.)
func syncDReserveRunGroup(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T)), group, names string,
	run func(syncDBindingFixture, string)) {
	t.Run(group, func(t *testing.T) {
		for _, name := range strings.Fields(names) {
			leaf(t, name, func(t *testing.T) {
				ctx := context.Background()
				account := "fixture.Reserve." + group + "." + name
				conn, err := db.Conn(ctx)
				syncDAssert(t, err == nil, "reserve leaf database connection unavailable")
				defer func() { _ = conn.Close() }()
				tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
				syncDAssert(t, err == nil, "reserve leaf transaction did not begin")
				defer func() { _ = tx.Rollback() }()
				f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
				syncDSeed(t, tx, "reserve leaf fixture", f.account, f.realm, f.agent, "")
				run(f, name)
			})
		}
	})
}

// syncDReserveParent runs TestSyncDAdmissionSQL/Reserve.
func syncDReserveParent(t *testing.T) {
	db, schema := newSyncDAdmissionFixture(t)
	visited := map[string]bool{}
	leaf := func(t *testing.T, name string, run func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			run(t)
			syncDAssert(t, !visited[t.Name()], "reserve leaf visited more than once")
			visited[t.Name()] = true
		})
	}
	loadSyncDAdmissionDraft(t, db, schema, false)
	syncDReserveRunGroup(t, db, leaf, "Written", syncDReserveWrittenNames, syncDReserveWrittenLeaves)
	syncDReserveRunGroup(t, db, leaf, "Rights", syncDReserveRightsNames, syncDReserveRightsLeaves)
	syncDReserveRunGroup(t, db, leaf, "Disposition", syncDReserveDispositionNames, syncDReserveDispositionLeaves)
	syncDReserveRunGroup(t, db, leaf, "Target", syncDReserveTargetNames, syncDReserveTargetLeaves)
	syncDReserveRunGroup(t, db, leaf, "Phase", syncDReservePhaseNames, syncDReservePhaseLeaves)
	syncDReserveRunGroup(t, db, leaf, "Staged", syncDReserveStagedNames, syncDReserveStagedLeaves)
	syncDReserveRunGroup(t, db, leaf, "Branch", syncDReserveBranchNames, syncDReserveBranchLeaves)
	syncDReserveRunGroup(t, db, leaf, "Shape", syncDReserveShapeNames, syncDReserveShapeLeaves)
	syncDReserveRunGroup(t, db, leaf, "Consistency", syncDReserveConsistencyNames, syncDReserveConsistencyLeaves)
	syncDReserveRunGroup(t, db, leaf, "Exact", syncDReserveExactNames, syncDReserveExactLeaves)
	syncDReserveConditionLeaves(t, db, leaf)
	syncDReserveRunGroup(t, db, leaf, "TouchText", syncDReserveTouchTextNames, syncDReserveTouchTextLeaves)
	syncDReserveRunGroup(t, db, leaf, "Capsule", syncDReserveCapsuleNames, syncDReserveCapsuleLeaves)
	syncDReserveRunGroup(t, db, leaf, "Stream", syncDReserveStreamNames, syncDReserveStreamLeaves)
	syncDReserveRunGroup(t, db, leaf, "Commit", syncDReserveCommitNames, syncDReserveCommitLeaves)
	syncDReserveSessionLeaves(t, db, leaf)
	syncDReserveRunGroup(t, db, leaf, "Helpers", syncDReserveHelperNames, syncDReserveHelperLeaves)
	var got []string
	for path := range visited {
		got = append(got, path)
	}
	slices.Sort(got)
	want := strings.Fields(syncDReservePaths)
	slices.Sort(want)
	syncDAssert(t, slices.Equal(got, want), "reserve leaf census mismatch")
	// The Shape, Consistency and Condition tables against the census's
	// names, apart (A106, A111 RA note 7): an entry no census name runs is an
	// entry no leaf proves, and a census name without an entry runs nothing.
	// Helpers/TableNamesTwoSources shows that each list is read from its own
	// source.
	tables := syncDReserveTableNames(syncDReserveShapes, syncDReserveConsistency, syncDReserveConditions)
	census := syncDReserveCensusTableNames(syncDReservePaths)
	syncDAssert(t, len(tables) == syncDReserveTableCount && slices.Equal(tables, census), "reserve table entries are not the census's names")
}

// syncDReserveTableCount is the number of table-run leaves, written out:
// 41 shapes, 18 consistency checks, 77 conditions of R16.
const syncDReserveTableCount = 41 + 18 + 77

// syncDReserveTableNames is the names of the given tables' entries.
func syncDReserveTableNames(shapes, consistency []syncDReserveCase, conditions []syncDReserveCondition) []string {
	var names []string
	for _, s := range shapes {
		names = append(names, "Shape/"+s.name)
	}
	for _, s := range consistency {
		names = append(names, "Consistency/"+s.name)
	}
	for _, c := range conditions {
		names = append(names, "Condition/"+c.name)
	}
	slices.Sort(names)
	return names
}

// syncDReserveCensusTableNames is the table-run leaves of the given census.
func syncDReserveCensusTableNames(paths string) []string {
	var names []string
	for _, path := range strings.Fields(paths) {
		rest := strings.TrimPrefix(path, "TestSyncDAdmissionSQL/Reserve/")
		if strings.HasPrefix(rest, "Shape/") || strings.HasPrefix(rest, "Consistency/") || strings.HasPrefix(rest, "Condition/") {
			names = append(names, rest)
		}
	}
	slices.Sort(names)
	return names
}

const syncDReserveWrittenNames = `Images Return Capsule StagedUnchanged CounterZero ChainExtends OtherStreamIgnored
	TouchNanosecondsTruncated ReuseAndSourceOff SettledUTCInFarZone SettledAfterStatementWait`

func syncDReserveWrittenLeaves(f syncDBindingFixture, name string) {
	ctx := context.Background()
	switch name {
	case "Images":
		// The reserve writes no row: the account's eight relations of the
		// stage and its three stream relations are identical before and
		// after, the counter stays absent (SPEC3:707 "with no insert or
		// update of the stream", M73), and a peer account planted beside it
		// with rows of every relation and a counter and a member on the same
		// stream is identical before and after.
		peer := f.stagePeer(name)
		pf := syncDBindingFixture{t: f.t, tx: f.tx, account: peer, site: "peer"}
		pf.reserveCounter(syncDRsvStream, 1, name+": peer")
		pf.reserveChain(syncDRsvStream, 1, name+": peer")
		peerBefore := f.reserveImage(peer, name+" peer before")
		in := f.reserveReady(nil, name)
		before := f.reserveImage(f.account, name+" before")
		syncDAssert(f.t, f.reserveStreamImage(f.account, name+" before") == "[[], [], []]", name+": the account held a stream row before the reserve")
		f.reserveAccepted(f.reserveArgs(in), name)
		syncDAssert(f.t, f.reserveImage(f.account, name+" after") == before, name+": the reserve wrote one of the account's rows")
		syncDAssert(f.t, f.reserveStreamImage(f.account, name+" after") == "[[], [], []]", name+": the reserve wrote a stream row")
		syncDAssert(f.t, f.reserveImage(peer, name+" peer after") == peerBefore, name+": the reserve changed the peer account's rows")
	case "Return":
		// The empty stream: ordinal 1 and the zero predecessor (SPEC3:707);
		// the settlement is the database's clock, read once inside the call.
		in := f.reserveReady(nil, name)
		var from, to time.Time
		syncDAssert(f.t, f.tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&from) == nil, name+": clock before unavailable")
		out := f.reserveAccepted(f.reserveArgs(in), name)
		syncDAssert(f.t, f.tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&to) == nil, name+": clock after unavailable")
		syncDAssert(f.t, out.ordinal == 1 && out.previous == syncDRsvZeroHex, name+": the empty stream's reserve did not return ordinal 1 and the zero predecessor")
		settled, err := time.Parse("2006-01-02T15:04:05.000000Z", out.settled)
		syncDAssert(f.t, err == nil && !settled.Before(from.Truncate(time.Microsecond)) && !settled.After(to), name+": the settlement is not the clock inside the call")
	case "Capsule":
		// staged to reserved: every member but the phase and the new
		// reservation is as before; the reservation is exactly the literal,
		// its settlement the returned one (the clock read once).
		in := f.reserveReady(nil, name)
		before := f.capsule(name + " before")
		out := f.reserveAccepted(f.reserveArgs(in), name)
		after := f.capsule(name + " after")
		for k, v := range before {
			if k == "phase" {
				continue
			}
			syncDAssert(f.t, string(after[k]) == string(v), name+": the reserve changed the capsule member "+k)
		}
		syncDAssert(f.t, len(after) == len(before)+1 && string(after["phase"]) == `"reserved"`, name+": the reserve did not move the phase to reserved with one new member")
		want := fmt.Sprintf(`{"branch":"ordinary","stream":%q,"ordinal":"1","settled_at":%q,"previous_prefix":%q,
			"comparison_key_id":%q,"input":%q,"conflicting_commitment":null,"staged":true,
			"decision":{"status":"accepted","reason":"applied","result":%q,
			"causal":{"kind":"preference_revision","object_generation":%q,"operation_id":%q}}}`,
			syncDRsvStream, out.settled, syncDRsvZeroHex, syncDStgKey, hex.EncodeToString(syncDStgInput), syncDRsvResultHex,
			hex.EncodeToString(syncDStgGeneration), syncDOp)
		syncDAssert(f.t, syncDStageJSONEqual(string(after["reservation"]), want), name+": the reservation is not exactly the literal")
	case "StagedUnchanged":
		// The staged record survives the reserve as the stage wrote it: the
		// completion trigger and the finish read it.
		in := f.reserveReady(nil, name)
		staged := string(f.capsule(name + " before")["staged"])
		f.reserveAccepted(f.reserveArgs(in), name)
		syncDAssert(f.t, string(f.capsule(name + " after")["staged"]) == staged, name+": the reserve changed the staged record")
	case "CounterZero":
		// A counter at 0 with no member: ordinal 1, the zero predecessor;
		// the counter is not moved.
		f.reserveCounter(syncDRsvStream, 0, name)
		in := f.reserveReady(nil, name)
		stream := f.reserveStreamImage(f.account, name+" before")
		out := f.reserveAccepted(f.reserveArgs(in), name)
		syncDAssert(f.t, out.ordinal == 1 && out.previous == syncDRsvZeroHex, name+": the counter at zero did not give ordinal 1 and the zero predecessor")
		syncDAssert(f.t, f.reserveStreamImage(f.account, name+" after") == stream, name+": the reserve moved the counter at zero")
	case "ChainExtends":
		// A counter at 2 over the linked members 1 and 2: ordinal 3, the
		// previous prefix the second member's commitment (computed here).
		f.reserveCounter(syncDRsvStream, 2, name)
		last := f.reserveChain(syncDRsvStream, 2, name)
		in := f.reserveReady(nil, name)
		stream := f.reserveStreamImage(f.account, name+" before")
		out := f.reserveAccepted(f.reserveArgs(in), name)
		syncDAssert(f.t, out.ordinal == 3 && out.previous == hex.EncodeToString(last), name+": the chain of two did not give ordinal 3 and the second commitment")
		syncDAssert(f.t, f.reserveStreamImage(f.account, name+" after") == stream, name+": the reserve moved the stream rows")
		var ordinal, previous string
		err := f.tx.QueryRowContext(ctx, `SELECT (manifest_version::jsonb)#>>'{reservation,ordinal}', (manifest_version::jsonb)#>>'{reservation,previous_prefix}'
			FROM sync_writer_capabilities WHERE account_id=$1 AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&ordinal, &previous)
		syncDAssert(f.t, err == nil && ordinal == "3" && previous == hex.EncodeToString(last), name+": the reservation does not hold ordinal 3 and the second commitment")
	case "OtherStreamIgnored":
		// The counter and the members of another stream of the same account
		// are not this stream's: ordinal 1.
		f.reserveCounter("other-stream", 1, name)
		f.reserveChain("other-stream", 2, name)
		in := f.reserveReady(nil, name)
		out := f.reserveAccepted(f.reserveArgs(in), name)
		syncDAssert(f.t, out.ordinal == 1 && out.previous == syncDRsvZeroHex, name+": another stream's rows changed this stream's ordinal")
	case "TouchNanosecondsTruncated":
		// The touch's nine digits truncated to the row's microseconds (A107):
		// .123456999 is the row's .123456; rounding would give .123457.
		in := f.stageReady(nil, name)
		a := f.stageArgs(in)
		touch := f.stageTouch()
		touch["updated_at"] = "2026-03-04T05:06:07.123456999Z"
		a.touch = touch
		f.stageAccepted(a, name+": the stage with nine digits")
		f.reserveAccepted(f.reserveArgs(in), name+": the touch's time truncated to the row's")
	case "ReuseAndSourceOff":
		// The rights the ordinary class does not use do not gate it.
		in := f.reserveReady(nil, name)
		f.capability("preferences.d.reuse")
		f.capability("preferences.d.source")
		f.reserveAccepted(f.reserveArgs(in), name+": the reserve without the rights reuse and source")
	case "SettledUTCInFarZone":
		// The stored settlement is UTC text whatever the session's zone
		// (A115 B5): a session a quarter-hour zone away from UTC stores the
		// returned instant, read back as UTC text.
		in := f.reserveReady(nil, name)
		f.exec(name+": session zone failed", "SET LOCAL TimeZone = 'Asia/Kathmandu'")
		var zone string
		syncDAssert(f.t, f.tx.QueryRowContext(ctx, "SELECT current_setting('TimeZone')").Scan(&zone) == nil && zone == "Asia/Kathmandu", name+": the session is not in the far zone")
		out := f.reserveAccepted(f.reserveArgs(in), name)
		var stored string
		err := f.tx.QueryRowContext(ctx, `SELECT (manifest_version::jsonb)#>>'{reservation,settled_at}' FROM sync_writer_capabilities
			WHERE account_id=$1 AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&stored)
		syncDAssert(f.t, err == nil && stored == out.settled, name+": the stored settlement is not the returned instant as UTC text")
	case "SettledAfterStatementWait":
		// The settlement is the clock inside the call (A115 B5): one
		// statement waits a fixed time before it calls, and the stored
		// settlement is not earlier than that statement's own start plus the
		// wait. The wait is the only bound.
		in := f.reserveReady(nil, name)
		a := f.reserveArgs(in)
		var started, settled string
		err := f.tx.QueryRowContext(ctx, `SELECT to_char(statement_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
			to_char(r.settled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
			FROM sync_d_reserve($1 || (SELECT '' FROM pg_sleep(0.25)),decode($2,'hex'),$3,$4,$5,$6,$7,$8::jsonb,$9::jsonb,$10,$11,$12::jsonb) AS r`,
			f.account, a.op, a.xid, a.pid, a.realm, a.agent, a.branch, syncDStageJSON(a.issuer), syncDStageJSON(a.original),
			a.input, a.conflicting, syncDStageJSON(a.decision)).Scan(&started, &settled)
		syncDAssert(f.t, err == nil, name+": the reserve after the wait was not accepted")
		var stored string
		err = f.tx.QueryRowContext(ctx, `SELECT (manifest_version::jsonb)#>>'{reservation,settled_at}' FROM sync_writer_capabilities
			WHERE account_id=$1 AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&stored)
		syncDAssert(f.t, err == nil && stored == settled, name+": the stored settlement is not the returned one")
		from, errFrom := time.Parse("2006-01-02T15:04:05.000000Z", started)
		at, errAt := time.Parse("2006-01-02T15:04:05.000000Z", stored)
		syncDAssert(f.t, errFrom == nil && errAt == nil && !at.Before(from.Add(250*time.Millisecond)),
			name+": the settlement is earlier than the statement's start plus its wait")
	default:
		f.t.Fatal("unknown reserve written leaf: " + name)
	}
}

const syncDReserveCommitNames = `CommitRefused CounterAbsentBeforeCommit ReceiptImmediate BindingEndImmediate CoverageImmediate`

// syncDReserveCommitLeaves: a reserved binding does not commit until the
// finish exists ("No reserve-only commit survives", SPEC3:613; "an
// uncompleted reserve or stage fails normal COMMIT with D0003", :611). The
// gatekeeper at COMMIT is the completion trigger sync_d_binding_end
// (0004:629, it accepts initial, observed and done); the staged operation's
// deferred receipt reference sync_operation_receipt_ref (0001:281-283) is the
// second, forced alone it raises 23503.
func syncDReserveCommitLeaves(f syncDBindingFixture, name string) {
	ctx := context.Background()
	in := f.reserveReady(nil, name)
	f.reserveAccepted(f.reserveArgs(in), name)
	switch name {
	case "CommitRefused":
		code, text := syncDObserveError(f.tx.Commit())
		syncDAssert(f.t, code == "D0003" && text == syncDObsIncomplete, name+": the reserved binding's commit was not refused by the completion trigger")
	case "CounterAbsentBeforeCommit":
		// M73: the stream's counter is absent at the commit; the commit is
		// the decisive refusal (M102), not a cleanup that looks like one.
		var counters int
		err := f.tx.QueryRowContext(ctx, "SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1", f.account).Scan(&counters)
		syncDAssert(f.t, err == nil && counters == 0, name+": the reserve created the stream's counter")
		code, text := syncDObserveError(f.tx.Commit())
		syncDAssert(f.t, code == "D0003" && text == syncDObsIncomplete, name+": the reserve-only commit was not refused D0003")
	case "ReceiptImmediate":
		_, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS sync_operation_receipt_ref IMMEDIATE")
		syncDAssert(f.t, syncTestSQLState(err) == "23503", name+": the receipt reference of the reserved operation was not refused")
	case "BindingEndImmediate":
		_, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		code, text := syncDObserveError(err)
		syncDAssert(f.t, code == "D0003" && text == syncDObsIncomplete, name+": the completion trigger did not refuse the reserved binding")
	case "CoverageImmediate":
		_, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS sync_tx_coverage IMMEDIATE")
		syncDAssert(f.t, err == nil, name+": the coverage check refused the reserved admission")
	default:
		f.t.Fatal("unknown reserve commit leaf: " + name)
	}
}

// syncDReservePaths is the leaf census of the parent, every path written out
// apart from the name lists the groups run (A106): a leaf that a group drops
// or adds fails the census.
const syncDReservePaths = `
TestSyncDAdmissionSQL/Reserve/Written/Images
TestSyncDAdmissionSQL/Reserve/Written/Return
TestSyncDAdmissionSQL/Reserve/Written/Capsule
TestSyncDAdmissionSQL/Reserve/Written/StagedUnchanged
TestSyncDAdmissionSQL/Reserve/Written/CounterZero
TestSyncDAdmissionSQL/Reserve/Written/ChainExtends
TestSyncDAdmissionSQL/Reserve/Written/OtherStreamIgnored
TestSyncDAdmissionSQL/Reserve/Written/TouchNanosecondsTruncated
TestSyncDAdmissionSQL/Reserve/Written/ReuseAndSourceOff
TestSyncDAdmissionSQL/Reserve/Written/SettledUTCInFarZone
TestSyncDAdmissionSQL/Reserve/Written/SettledAfterStatementWait
TestSyncDAdmissionSQL/Reserve/Rights/InspectOff
TestSyncDAdmissionSQL/Reserve/Rights/NewOff
TestSyncDAdmissionSQL/Reserve/Rights/NewOffBeforeTarget
TestSyncDAdmissionSQL/Reserve/Rights/NewOffBeforePhase
TestSyncDAdmissionSQL/Reserve/Rights/InspectOffBeforeDisposition
TestSyncDAdmissionSQL/Reserve/Rights/OtherOperation
TestSyncDAdmissionSQL/Reserve/Rights/StaleTransaction
TestSyncDAdmissionSQL/Reserve/Rights/StaleBackend
TestSyncDAdmissionSQL/Reserve/Disposition/Corrupt
TestSyncDAdmissionSQL/Reserve/Disposition/NotString
TestSyncDAdmissionSQL/Reserve/Disposition/Missing
TestSyncDAdmissionSQL/Reserve/Disposition/Legacy
TestSyncDAdmissionSQL/Reserve/Disposition/SourceOnly
TestSyncDAdmissionSQL/Reserve/Disposition/TerminalReuseNotInstalled
TestSyncDAdmissionSQL/Reserve/Disposition/TerminalWithoutReuse
TestSyncDAdmissionSQL/Reserve/Disposition/LegacyBeforeNew
TestSyncDAdmissionSQL/Reserve/Target/OtherAgent
TestSyncDAdmissionSQL/Reserve/Target/OtherRealm
TestSyncDAdmissionSQL/Reserve/Target/NullAgent
TestSyncDAdmissionSQL/Reserve/Target/NullRealm
TestSyncDAdmissionSQL/Reserve/Target/TargetBeforePhase
TestSyncDAdmissionSQL/Reserve/Phase/Initial
TestSyncDAdmissionSQL/Reserve/Phase/Observed
TestSyncDAdmissionSQL/Reserve/Phase/Reserved
TestSyncDAdmissionSQL/Reserve/Phase/ReservedOtherArguments
TestSyncDAdmissionSQL/Reserve/Phase/Done
TestSyncDAdmissionSQL/Reserve/Phase/PhaseUnknown
TestSyncDAdmissionSQL/Reserve/Staged/RecordUnavailable
TestSyncDAdmissionSQL/Reserve/Staged/RecordTargetOnly
TestSyncDAdmissionSQL/Reserve/Staged/RecordOtherAgent
TestSyncDAdmissionSQL/Reserve/Staged/CollisionTrue
TestSyncDAdmissionSQL/Reserve/Staged/CollisionMissing
TestSyncDAdmissionSQL/Reserve/Staged/StagedMissing
TestSyncDAdmissionSQL/Reserve/Staged/StagedNotObject
TestSyncDAdmissionSQL/Reserve/Staged/StagedKeyMissing
TestSyncDAdmissionSQL/Reserve/Staged/StagedKeyMissingInput
TestSyncDAdmissionSQL/Reserve/Staged/StagedKeyExtra
TestSyncDAdmissionSQL/Reserve/Staged/StagedNumber
TestSyncDAdmissionSQL/Reserve/Staged/StagedRealmOther
TestSyncDAdmissionSQL/Reserve/Staged/StagedAgentOther
TestSyncDAdmissionSQL/Reserve/Staged/StagedKeyGrammar
TestSyncDAdmissionSQL/Reserve/Staged/StagedInputShort
TestSyncDAdmissionSQL/Reserve/Staged/StagedInputUpper
TestSyncDAdmissionSQL/Reserve/Staged/StagedGenerationShort
TestSyncDAdmissionSQL/Reserve/Staged/StagedBundleOther
TestSyncDAdmissionSQL/Reserve/Staged/StagedFinalizedZero
TestSyncDAdmissionSQL/Reserve/Staged/StagedFinalizedLeadingZero
TestSyncDAdmissionSQL/Reserve/Staged/StagedFinalizedOverBigint
TestSyncDAdmissionSQL/Reserve/Staged/StagedTimeNanoseconds
TestSyncDAdmissionSQL/Reserve/Staged/StagedTimeNoZone
TestSyncDAdmissionSQL/Reserve/Staged/StagedTimeCalendar
TestSyncDAdmissionSQL/Reserve/Branch/Reuse
TestSyncDAdmissionSQL/Reserve/Branch/Null
TestSyncDAdmissionSQL/Reserve/Branch/Empty
TestSyncDAdmissionSQL/Reserve/Branch/Upper
TestSyncDAdmissionSQL/Reserve/Branch/BranchBeforeShape
TestSyncDAdmissionSQL/Reserve/Shape/IssuerNull
TestSyncDAdmissionSQL/Reserve/Shape/IssuerJSONNull
TestSyncDAdmissionSQL/Reserve/Shape/IssuerArray
TestSyncDAdmissionSQL/Reserve/Shape/IssuerKeyMissing
TestSyncDAdmissionSQL/Reserve/Shape/IssuerKeyExtra
TestSyncDAdmissionSQL/Reserve/Shape/IssuerEpochNumber
TestSyncDAdmissionSQL/Reserve/Shape/IssuerEpochLeadingZero
TestSyncDAdmissionSQL/Reserve/Shape/IssuerEpochOverBound
TestSyncDAdmissionSQL/Reserve/Shape/IssuerMarkerUpper
TestSyncDAdmissionSQL/Reserve/Shape/IssuerAuthorityEpochOther
TestSyncDAdmissionSQL/Reserve/Shape/IssuerAuthorityEpochObject
TestSyncDAdmissionSQL/Reserve/Shape/IssuerStreamGrammar
TestSyncDAdmissionSQL/Reserve/Shape/IssuerIDNull
TestSyncDAdmissionSQL/Reserve/Shape/IssuerIDGrammar
TestSyncDAdmissionSQL/Reserve/Shape/IssuerKeyGrammar
TestSyncDAdmissionSQL/Reserve/Shape/OriginalNull
TestSyncDAdmissionSQL/Reserve/Shape/OriginalKeyMissing
TestSyncDAdmissionSQL/Reserve/Shape/OriginalKeyExtra
TestSyncDAdmissionSQL/Reserve/Shape/OriginalSequenceNumber
TestSyncDAdmissionSQL/Reserve/Shape/OriginalSequenceOverBigint
TestSyncDAdmissionSQL/Reserve/Shape/OriginalMarkerShort
TestSyncDAdmissionSQL/Reserve/Shape/OriginalCaptureZero
TestSyncDAdmissionSQL/Reserve/Shape/OriginalEpochOverBound
TestSyncDAdmissionSQL/Reserve/Shape/OriginalKeyGrammar
TestSyncDAdmissionSQL/Reserve/Shape/InputShort
TestSyncDAdmissionSQL/Reserve/Shape/InputNull
TestSyncDAdmissionSQL/Reserve/Shape/ConflictingShort
TestSyncDAdmissionSQL/Reserve/Shape/DecisionNull
TestSyncDAdmissionSQL/Reserve/Shape/DecisionArray
TestSyncDAdmissionSQL/Reserve/Shape/DecisionKeyMissing
TestSyncDAdmissionSQL/Reserve/Shape/DecisionKeyExtra
TestSyncDAdmissionSQL/Reserve/Shape/DecisionStatusNumber
TestSyncDAdmissionSQL/Reserve/Shape/DecisionStatusGrammar
TestSyncDAdmissionSQL/Reserve/Shape/DecisionStatusBoolean
TestSyncDAdmissionSQL/Reserve/Shape/DecisionReasonNull
TestSyncDAdmissionSQL/Reserve/Shape/DecisionReasonGrammar
TestSyncDAdmissionSQL/Reserve/Shape/DecisionCausalString
TestSyncDAdmissionSQL/Reserve/Shape/DecisionResultShort
TestSyncDAdmissionSQL/Reserve/Shape/DecisionResultUpper
TestSyncDAdmissionSQL/Reserve/Shape/DecisionResultNumber
TestSyncDAdmissionSQL/Reserve/Shape/DecisionResultDigits
TestSyncDAdmissionSQL/Reserve/Consistency/IssuerOtherStream
TestSyncDAdmissionSQL/Reserve/Consistency/IssuerOtherKey
TestSyncDAdmissionSQL/Reserve/Consistency/IssuerOtherEpoch
TestSyncDAdmissionSQL/Reserve/Consistency/OriginalOtherSequence
TestSyncDAdmissionSQL/Reserve/Consistency/OriginalOtherKey
TestSyncDAdmissionSQL/Reserve/Consistency/OriginalOtherReplica
TestSyncDAdmissionSQL/Reserve/Consistency/InputOther
TestSyncDAdmissionSQL/Reserve/Consistency/ConflictingPresent
TestSyncDAdmissionSQL/Reserve/Consistency/ConflictingIsInput
TestSyncDAdmissionSQL/Reserve/Consistency/DecisionRejected
TestSyncDAdmissionSQL/Reserve/Consistency/DecisionAcceptedOtherReason
TestSyncDAdmissionSQL/Reserve/Consistency/DecisionConflictApplied
TestSyncDAdmissionSQL/Reserve/Consistency/DecisionResultNull
TestSyncDAdmissionSQL/Reserve/Consistency/CausalOtherGeneration
TestSyncDAdmissionSQL/Reserve/Consistency/CausalOtherOperation
TestSyncDAdmissionSQL/Reserve/Consistency/CausalOtherKind
TestSyncDAdmissionSQL/Reserve/Consistency/CausalExtraMember
TestSyncDAdmissionSQL/Reserve/Consistency/CausalMemberMissing
TestSyncDAdmissionSQL/Reserve/Exact/StagedInputNotOperation
TestSyncDAdmissionSQL/Reserve/Exact/StagedKeyNotOperation
TestSyncDAdmissionSQL/Reserve/Exact/StagedFinalizedNotBundle
TestSyncDAdmissionSQL/Reserve/Exact/StagedTimeNotRow
TestSyncDAdmissionSQL/Reserve/Exact/StagedGenerationNotJournal
TestSyncDAdmissionSQL/Reserve/Exact/AdmissionUnsealed
TestSyncDAdmissionSQL/Reserve/Exact/AdmissionPriorMoved
TestSyncDAdmissionSQL/Reserve/Exact/AdmissionSecondTouch
TestSyncDAdmissionSQL/Reserve/Exact/JournalDocumentNotRow
TestSyncDAdmissionSQL/Reserve/Exact/JournalSecondRow
TestSyncDAdmissionSQL/Reserve/Exact/JournalDependency
TestSyncDAdmissionSQL/Reserve/Exact/JournalNotBundle
TestSyncDAdmissionSQL/Reserve/Exact/BundleOriginal
TestSyncDAdmissionSQL/Reserve/Exact/BundleFinalizedMoved
TestSyncDAdmissionSQL/Reserve/Exact/BundleSecondMember
TestSyncDAdmissionSQL/Reserve/Exact/CounterMoved
TestSyncDAdmissionSQL/Reserve/Exact/PreferenceDocumentChanged
TestSyncDAdmissionSQL/Reserve/Exact/PreferenceTimeMoved
TestSyncDAdmissionSQL/Reserve/Exact/TouchTimeAhead
TestSyncDAdmissionSQL/Reserve/Exact/TouchTimeBehind
TestSyncDAdmissionSQL/Reserve/Condition/y.account_id=o.account_id
TestSyncDAdmissionSQL/Reserve/Condition/y.operation_id=o.operation_id
TestSyncDAdmissionSQL/Reserve/Condition/a.account_id=o.account_id
TestSyncDAdmissionSQL/Reserve/Condition/a.operation_id=o.operation_id
TestSyncDAdmissionSQL/Reserve/Condition/t.account_id=a.account_id
TestSyncDAdmissionSQL/Reserve/Condition/t.tx_id=a.tx_id
TestSyncDAdmissionSQL/Reserve/Condition/b.account_id=o.account_id
TestSyncDAdmissionSQL/Reserve/Condition/b.bundle_id=o.operation_id
TestSyncDAdmissionSQL/Reserve/Condition/m.account_id=b.account_id
TestSyncDAdmissionSQL/Reserve/Condition/m.bundle_id=b.bundle_id
TestSyncDAdmissionSQL/Reserve/Condition/n.account_id=a.account_id
TestSyncDAdmissionSQL/Reserve/Condition/n.capture_epoch=a.capture_epoch
TestSyncDAdmissionSQL/Reserve/Condition/p.account_id=o.account_id
TestSyncDAdmissionSQL/Reserve/Condition/o.account_id=account
TestSyncDAdmissionSQL/Reserve/Condition/o.operation_id=op
TestSyncDAdmissionSQL/Reserve/Condition/o.admission_state='terminal'
TestSyncDAdmissionSQL/Reserve/Condition/o.receipt_ref=op
TestSyncDAdmissionSQL/Reserve/Condition/o.operation_kind='preferences.put'
TestSyncDAdmissionSQL/Reserve/Condition/o.envelope_version=1
TestSyncDAdmissionSQL/Reserve/Condition/o.schema_version=1
TestSyncDAdmissionSQL/Reserve/Condition/o.protocol_version=1
TestSyncDAdmissionSQL/Reserve/Condition/o.comparison_key_id=st->>'comparison_key_id'
TestSyncDAdmissionSQL/Reserve/Condition/pg_catalog.encode(o.input_commitment,'hex')=st->>'input'
TestSyncDAdmissionSQL/Reserve/Condition/o.original_lifecycle_epoch::text=c#>>'{effective,original_lifecycle_epoch}'
TestSyncDAdmissionSQL/Reserve/Condition/pg_catalog.encode(o.original_restore_marker,'hex')=c#>>'{effective,original_restore_marker}'
TestSyncDAdmissionSQL/Reserve/Condition/o.original_capture_epoch::text=c#>>'{effective,original_capture_epoch}'
TestSyncDAdmissionSQL/Reserve/Condition/o.original_installation=c#>>'{effective,original_installation}'
TestSyncDAdmissionSQL/Reserve/Condition/o.original_replica=c#>>'{effective,original_replica}'
TestSyncDAdmissionSQL/Reserve/Condition/o.original_write_lineage=c#>>'{effective,original_write_lineage}'
TestSyncDAdmissionSQL/Reserve/Condition/o.original_sequence::text=c#>>'{effective,original_sequence}'
TestSyncDAdmissionSQL/Reserve/Condition/y.governed_retirementISNULL
TestSyncDAdmissionSQL/Reserve/Condition/a.tx_id=physical_tx
TestSyncDAdmissionSQL/Reserve/Condition/a.capability='preferences.put'
TestSyncDAdmissionSQL/Reserve/Condition/a.atomic_group='preferences-replay'
TestSyncDAdmissionSQL/Reserve/Condition/a.sealed
TestSyncDAdmissionSQL/Reserve/Condition/a.database_principal=session_user
TestSyncDAdmissionSQL/Reserve/Condition/a.backend_pid=pg_catalog.pg_backend_pid()
TestSyncDAdmissionSQL/Reserve/Condition/a.capture_epoch::text=c#>>'{fence,capture_epoch}'
TestSyncDAdmissionSQL/Reserve/Condition/a.lifecycle_epoch::text=c#>>'{fence,lifecycle_epoch}'
TestSyncDAdmissionSQL/Reserve/Condition/pg_catalog.encode(a.restore_marker,'hex')=c#>>'{fence,restore_marker}'
TestSyncDAdmissionSQL/Reserve/Condition/a.prior_finalized=(st->>'finalized')::bigint-1
TestSyncDAdmissionSQL/Reserve/Condition/a.actual_touches='[{"dml":"INSERT","event_id":1,"table_name":"agent_dashboard_preferences"}]'::jsonb
TestSyncDAdmissionSQL/Reserve/Condition/t.touch_id=1
TestSyncDAdmissionSQL/Reserve/Condition/t.operation_id=op
TestSyncDAdmissionSQL/Reserve/Condition/t.atomic_group='preferences-replay'
TestSyncDAdmissionSQL/Reserve/Condition/t.table_name='agent_dashboard_preferences'
TestSyncDAdmissionSQL/Reserve/Condition/t.dependencies='[]'::jsonb
TestSyncDAdmissionSQL/Reserve/Condition/t.semantic_effect?&ARRAY['document','touch']
TestSyncDAdmissionSQL/Reserve/Condition/t.semantic_effect-ARRAY['document','touch']='{}'::jsonb
TestSyncDAdmissionSQL/Reserve/Condition/t.semantic_effect->'document'=p.prefs
TestSyncDAdmissionSQL/Reserve/Condition/(t.semantic_effect->'touch')-'updated_at'=pg_catalog.jsonb_build_object('agent_id',agent,'realm_id',realm,'object_generation',st->>'generation','prior_operation_id',NULL)
TestSyncDAdmissionSQL/Reserve/Condition/b.tx_id=a.tx_id
TestSyncDAdmissionSQL/Reserve/Condition/b.sealed
TestSyncDAdmissionSQL/Reserve/Condition/b.origin_class='replay'
TestSyncDAdmissionSQL/Reserve/Condition/b.finalized=(st->>'finalized')::bigint
TestSyncDAdmissionSQL/Reserve/Condition/b.capture_epoch=a.capture_epoch
TestSyncDAdmissionSQL/Reserve/Condition/b.lifecycle_epoch=a.lifecycle_epoch
TestSyncDAdmissionSQL/Reserve/Condition/b.restore_marker=a.restore_marker
TestSyncDAdmissionSQL/Reserve/Condition/b.semantic_effects=pg_catalog.jsonb_build_array(t.semantic_effect)
TestSyncDAdmissionSQL/Reserve/Condition/b.dependencies='[[]]'::jsonb
TestSyncDAdmissionSQL/Reserve/Condition/m.member_order=1
TestSyncDAdmissionSQL/Reserve/Condition/m.operation_id=op
TestSyncDAdmissionSQL/Reserve/Condition/m.atomic_group='preferences-replay'
TestSyncDAdmissionSQL/Reserve/Condition/n.last_finalized=(st->>'finalized')::bigint
TestSyncDAdmissionSQL/Reserve/Condition/p.realm_id=realm
TestSyncDAdmissionSQL/Reserve/Condition/p.agent_id=agent
TestSyncDAdmissionSQL/Reserve/Condition/p.updated_at=(st->>'updated_at')::timestamptz
TestSyncDAdmissionSQL/Reserve/Condition/'agent_id',agent
TestSyncDAdmissionSQL/Reserve/Condition/'realm_id',realm
TestSyncDAdmissionSQL/Reserve/Condition/'object_generation',st->>'generation'
TestSyncDAdmissionSQL/Reserve/Condition/'prior_operation_id',NULL
TestSyncDAdmissionSQL/Reserve/Condition/(SELECTpg_catalog.count(*)FROM@app@.sync_tx_touchesAStWHEREt.account_id=accountANDt.tx_id=physical_tx)<>1
TestSyncDAdmissionSQL/Reserve/Condition/(SELECTpg_catalog.count(*)FROM@app@.sync_bundle_operationsASmWHEREm.account_id=accountANDm.bundle_id=op)<>1
TestSyncDAdmissionSQL/Reserve/Condition/t.account_id=account
TestSyncDAdmissionSQL/Reserve/Condition/t.tx_id=physical_tx
TestSyncDAdmissionSQL/Reserve/Condition/m.account_id=account
TestSyncDAdmissionSQL/Reserve/Condition/m.bundle_id=op
TestSyncDAdmissionSQL/Reserve/TouchText/SixDigits
TestSyncDAdmissionSQL/Reserve/TouchText/NineDigitsNoZone
TestSyncDAdmissionSQL/Reserve/TouchText/NineDigitsPlusZero
TestSyncDAdmissionSQL/Reserve/TouchText/SpaceForT
TestSyncDAdmissionSQL/Reserve/TouchText/TenDigits
TestSyncDAdmissionSQL/Reserve/TouchText/TrailingText
TestSyncDAdmissionSQL/Reserve/TouchText/OtherZoneSameInstant
TestSyncDAdmissionSQL/Reserve/Capsule/ObservedMissing
TestSyncDAdmissionSQL/Reserve/Capsule/IssuerMissing
TestSyncDAdmissionSQL/Reserve/Capsule/EffectiveMissing
TestSyncDAdmissionSQL/Reserve/Stream/FrontierBeyond
TestSyncDAdmissionSQL/Reserve/Stream/OutboxOnAbsentCounter
TestSyncDAdmissionSQL/Reserve/Stream/PrefixBroken
TestSyncDAdmissionSQL/Reserve/Stream/PrefixMissing
TestSyncDAdmissionSQL/Reserve/Stream/CounterAtMaximum
TestSyncDAdmissionSQL/Reserve/Stream/PeerStreamIgnored
TestSyncDAdmissionSQL/Reserve/Stream/FrontierBeyondPrefixMissing
TestSyncDAdmissionSQL/Reserve/Stream/FrontierAtMaximumBeyond
TestSyncDAdmissionSQL/Reserve/Commit/CommitRefused
TestSyncDAdmissionSQL/Reserve/Commit/CounterAbsentBeforeCommit
TestSyncDAdmissionSQL/Reserve/Commit/ReceiptImmediate
TestSyncDAdmissionSQL/Reserve/Commit/BindingEndImmediate
TestSyncDAdmissionSQL/Reserve/Commit/CoverageImmediate
TestSyncDAdmissionSQL/Reserve/Locks/StreamLockHeldCommitted
TestSyncDAdmissionSQL/Reserve/Locks/StreamLockHeldRolledBack
TestSyncDAdmissionSQL/Reserve/Locks/CounterHeldCommitted
TestSyncDAdmissionSQL/Reserve/Locks/CounterHeldRolledBack
TestSyncDAdmissionSQL/Reserve/Locks/RefusedIssuerWhileHeld
TestSyncDAdmissionSQL/Reserve/Locks/RefusedBranchWhileHeld
TestSyncDAdmissionSQL/Reserve/Locks/RefusedNotExactWhileHeld
TestSyncDAdmissionSQL/Reserve/Locks/NewRightTakenBetweenEntries
TestSyncDAdmissionSQL/Reserve/Locks/StreamLockEndsWithTransaction
TestSyncDAdmissionSQL/Reserve/Helpers/RefusalIsTheLiteral
TestSyncDAdmissionSQL/Reserve/Helpers/RefusedFailsItsLeaf
TestSyncDAdmissionSQL/Reserve/Helpers/ImageSeesPeerWrites
TestSyncDAdmissionSQL/Reserve/Helpers/TableNamesTwoSources
TestSyncDAdmissionSQL/Reserve/Helpers/FindIsExact
TestSyncDAdmissionSQL/Reserve/Helpers/ConditionTableIsR16
`
