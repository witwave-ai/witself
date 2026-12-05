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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

// Piece STG1 of the Stage cut: sync_d_stage over the observation `absent`,
// written and sealed inside one routine (rulings A101, A102, A104, A105). The
// role-free leaves of TestSyncDAdmissionSQL/Stage: what one call writes, as
// images of every row, and every refusal with its SQLSTATE and its exact
// message, after which nothing of the seven relations is written, the counter
// is unchanged and the binding is as it was. A staged binding does not commit
// until the reserve and finish cuts exist (A102 G3); every leaf rolls back.
// SQL authenticates nothing here (A2). Every leaf owns its fatal text (A34).

// The messages the routine raises, one per check; the denial and the binding
// integrity of sync_d_require (0004:177, :186, :198, :202) and the shape are
// shared with the other entries.
const (
	syncDStgDenied      = "sync admission denied"
	syncDStgIntegrity   = "sync admission binding integrity"
	syncDStgNotNew      = "sync admission denied: stage operation not new"
	syncDStgNotOpened   = "sync admission denied: stage target not opened"
	syncDStgRepeated    = "sync admission stage repeated"
	syncDStgNotObserved = "sync admission denied: stage phase not observed"
	syncDStgNotAbsent   = "sync admission denied: stage observation not absent"
	syncDStgBasis       = "sync admission denied: stage basis not absent"
	syncDStgEffective   = "sync admission capsule effective corrupt"
	syncDStgPrior       = "sync admission denied: stage expected prior"
	syncDStgShape       = "sync admission shape"
	syncDStgOriginal    = "sync admission denied: stage original not frozen"
	syncDStgTouch       = "sync admission denied: stage touch not target"
	syncDStgPresent     = "sync admission basis unavailable: stage target present"
	syncDStgNotTarget   = "sync admission denied: stage generation not target"
	syncDStgDiffer      = "sync admission basis unavailable: stage generations differ"
	syncDStgIncarnation = "sync admission denied: stage incarnation missing"
	syncDStgCounter     = "sync admission denied: stage counter missing"
	syncDStgGuard       = "sync writer not admitted"
)

// The supplied projections of the default stage: the comparison key and the
// first digest of O, a generation, a canonical envelope, a document with a
// marker no capsule member may hold, and an original time with microseconds.
const (
	syncDStgKey      = "fixture-stage-key"
	syncDStgDocument = `{"marker":"stage-document-only","schema":"stage-fixture"}`
	syncDStgMarker   = "stage-document-only"
	syncDStgTime     = "2026-03-04T05:06:07.123456Z"
	syncDStgTouchAt  = "2026-03-04T05:06:07.123456000Z"
	syncDStgEnvelope = `{"document":{"marker":"stage-document-only","schema":"stage-fixture"},"kind":"preferences.put","operation_id":"` + syncDOp + `"}`
	// syncDStgPrior is the counter's last finalized position the leaves seed.
	syncDStgPriorCount = 5
)

// syncDStgGeneration is the generation every default stage writes (A111 (1)):
// the validated empty-target generation, equal to the incoming generation
// the default opening submits (syncDOpenSubmitted), which syncDStageOpening
// freezes as the target generation too (A111 (2)).
var (
	syncDStgInput      = bytes.Repeat([]byte{0xab}, 32)
	syncDStgGeneration = bytes.Repeat([]byte{0xa1}, 16)
)

// syncDStageOpening is the change every stage leaf's opening makes before its
// own shape: the frozen target generation is the stage's generation. The
// shared default opening (newSyncDOpenInput) submits syncDOpenSubmitted and
// names syncDOpenTarget as the destination's; the stage's accepted path needs
// the two equal (S11a) and equal to the generation it writes (S11). A shape
// may name another target after it.
func syncDStageOpening(shape func(*syncDOpenInput)) func(*syncDOpenInput) {
	return func(in *syncDOpenInput) {
		in.expected["target_generation"] = hex.EncodeToString(syncDStgGeneration)
		if shape != nil {
			shape(in)
		}
	}
}

const syncDStageStatement = `SELECT s.document::text, to_char(s.updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
	FROM sync_d_stage($1,decode($2,'hex'),$3,$4,$5,$6,$7::jsonb,$8,$9,$10,$11,$12::jsonb,$13::timestamptz,$14::jsonb) AS s`

// syncDStageArgs are the arguments of one call. original and touch are an
// object (marshalled), raw JSON text, or nil (SQL NULL).
type syncDStageArgs struct {
	op                                       string
	xid                                      int64
	pid                                      int
	realm, agent                             any
	original, touch                          any
	input, expectedPrior, generation, envlpe any
	document, sourceTime                     any
}

func syncDStageJSON(v any) any {
	switch v := v.(type) {
	case nil:
		return nil
	case string:
		return v
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return "not json"
		}
		return string(raw)
	}
}

// stageArgs are the default arguments for the leaf's opened binding: O is the
// opening's incoming I with the comparison key.
func (f syncDBindingFixture) stageArgs(in syncDOpenInput) syncDStageArgs {
	original := syncDOpenObject{"comparison_key_id": syncDStgKey}
	for k, v := range in.incoming {
		original[k] = v
	}
	return syncDStageArgs{op: syncDOp, xid: f.xid, pid: f.pid, realm: f.realm, agent: f.agent,
		original: original, input: syncDStgInput, generation: syncDStgGeneration, envlpe: []byte(syncDStgEnvelope),
		document: syncDStgDocument, sourceTime: syncDStgTime, touch: f.stageTouch()}
}

// stageTouch is the dictionary's touch of the default stage.
func (f syncDBindingFixture) stageTouch() syncDOpenObject {
	return syncDOpenObject{"agent_id": f.agent, "realm_id": f.realm, "updated_at": syncDStgTouchAt,
		"object_generation": hex.EncodeToString(syncDStgGeneration), "prior_operation_id": nil}
}

// stageRows calls the routine on the leaf's transaction and requires exactly
// one row: the document and the time (UTC, microseconds) as text.
func (f syncDBindingFixture) stageRows(a syncDStageArgs) (string, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return syncDStageQuery(ctx, f.tx, a, f.account)
}

type syncDStageQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func syncDStageQuery(ctx context.Context, q syncDStageQueryer, a syncDStageArgs, account string) (string, string, error) {
	rows, err := q.QueryContext(ctx, syncDStageStatement, account, a.op, a.xid, a.pid, a.realm, a.agent,
		syncDStageJSON(a.original), a.input, a.expectedPrior, a.generation, a.envlpe, syncDStageJSON(a.document), a.sourceTime,
		syncDStageJSON(a.touch))
	if err != nil {
		return "", "", err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return "", "", err
		}
		return "", "", sql.ErrNoRows
	}
	var document, at string
	if err := rows.Scan(&document, &at); err != nil {
		return "", "", err
	}
	if rows.Next() {
		return "", "", errors.New("more than one stage row")
	}
	return document, at, rows.Err()
}

// stageCounter seeds the account's finalized counter at the last position.
func (f syncDBindingFixture) stageCounter(last int, site string) {
	f.t.Helper()
	f.exec(site+": finalized counter seed failed",
		"INSERT INTO sync_finalized_counter (account_id,capture_epoch,last_finalized) VALUES ($1,1,$2)", f.account, last)
}

// stageReady opens the leaf's binding through sync_d_open (shape changes the
// default input, nil: the absent basis with no dependency), observes it
// through sync_d_observe (`absent`), and seeds the counter.
func (f *syncDBindingFixture) stageReady(shape func(*syncDOpenInput), site string) syncDOpenInput {
	f.t.Helper()
	in := f.observe2Open(syncDStageOpening(shape), site)
	f.observeAnswer(f.observeArgs("ordinary"), "absent", site+": the observation before the stage was not answered absent")
	f.stageCounter(syncDStgPriorCount, site)
	return in
}

// stageAccepted calls the routine and requires the written document and time;
// then, as a standing assertion (A111, RA B1 and P5 #95), the staged record's
// time text read back as a timestamptz is the written row's time.
func (f syncDBindingFixture) stageAccepted(a syncDStageArgs, fatal string) (string, string) {
	f.t.Helper()
	document, at, err := f.stageRows(a)
	syncDAssert(f.t, err == nil, f.text(fatal+": the stage was not accepted"))
	syncDAssert(f.t, f.stageTimeReadsBack(), f.text(fatal+": the staged time text does not read back as the written row's time"))
	return document, at
}

// stageGenerations is the frozen submitted and target generations of the
// leaf's binding, as JSON.
func (f syncDBindingFixture) stageGenerations(fatal string) (string, string) {
	f.t.Helper()
	var expected map[string]json.RawMessage
	syncDAssert(f.t, json.Unmarshal(f.capsule(fatal)["expected"], &expected) == nil, f.text(fatal+": the frozen expected member is not an object"))
	return string(expected["submitted_generation"]), string(expected["target_generation"])
}

// stageTimeReadsBack reports whether the staged record's updated_at, read back
// as a timestamptz, is the written preference row's time.
func (f syncDBindingFixture) stageTimeReadsBack() bool {
	f.t.Helper()
	var same bool
	err := f.tx.QueryRowContext(context.Background(), `SELECT ((b.manifest_version::jsonb) #>> '{staged,updated_at}')::timestamptz = p.updated_at
		FROM sync_writer_capabilities b JOIN agent_dashboard_preferences p ON p.account_id = b.account_id
		WHERE b.account_id=$1 AND b.principal=session_user AND NOT b.enabled AND b.capability LIKE '$d/open/%'
		AND p.realm_id=$2 AND p.agent_id=$3`, f.account, f.realm, f.agent).Scan(&same)
	return err == nil && same
}

// syncDStageImageQuery is the image of one account's rows of the seven
// relations the stage writes and of its finalized counter, each ordered by its
// full primary key; the preference row's time is UTC text with microseconds.
const syncDStageImageQuery = `SELECT jsonb_build_array(
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.operation_id), '[]') FROM sync_operations x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.operation_id), '[]') FROM sync_operation_payloads x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.tx_id), '[]') FROM sync_tx_admissions x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) || jsonb_build_object('updated_at',
		to_char(x.updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')) ORDER BY x.agent_id), '[]')
		FROM agent_dashboard_preferences x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.tx_id, x.touch_id), '[]') FROM sync_tx_touches x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.bundle_id), '[]') FROM sync_bundles x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.bundle_id, x.member_order), '[]') FROM sync_bundle_operations x WHERE x.account_id = $1),
	(SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.capture_epoch), '[]') FROM sync_finalized_counter x WHERE x.account_id = $1))::text`

// syncDStageRelations names the image's members, in its order.
var syncDStageRelations = []string{"operation", "payload", "admission", "preference", "journal", "bundle", "member", "counter"}

// stageImage reads the account's image on the leaf's transaction.
func (f syncDBindingFixture) stageImage(account, fatal string) []json.RawMessage {
	f.t.Helper()
	var raw string
	err := f.tx.QueryRowContext(context.Background(), syncDStageImageQuery, account).Scan(&raw)
	syncDAssert(f.t, err == nil, f.text(fatal+": image unavailable"))
	var image []json.RawMessage
	syncDAssert(f.t, json.Unmarshal([]byte(raw), &image) == nil && len(image) == len(syncDStageRelations), f.text(fatal+": image malformed"))
	return image
}

func syncDStageImageText(image []json.RawMessage) string {
	raw, _ := json.Marshal(image)
	return string(raw)
}

// stageUnwritten requires that the account holds no row of the seven
// relations and that its counter is the seeded one (or none).
func (f syncDBindingFixture) stageUnwritten(counter bool, fatal string) {
	f.t.Helper()
	image := f.stageImage(f.account, fatal)
	for i, name := range syncDStageRelations[:7] {
		syncDAssert(f.t, string(image[i]) == "[]", f.text(fatal+": the refused stage left a "+name+" row"))
	}
	want := "[]"
	if counter {
		want = fmt.Sprintf(`[{"account_id": %q, "capture_epoch": 1, "last_finalized": %d}]`, f.account, syncDStgPriorCount)
	}
	syncDAssert(f.t, syncDStageJSONEqual(string(image[7]), want), f.text(fatal+": the refused stage moved the counter"))
}

func syncDStageJSONEqual(a, b string) bool {
	var left, right any
	if json.Unmarshal([]byte(a), &left) != nil || json.Unmarshal([]byte(b), &right) != nil {
		return false
	}
	return syncDOpenJSONEqual(left, right)
}

// stageRefused runs the call inside a savepoint and requires the exact
// SQLSTATE and message; then the account's image and the binding's row are
// what they were before the call. A refused statement keeps nothing of its
// own (A88), so these hold by the statement's atomicity: they fail when a
// refusal becomes an acceptance that the code check missed.
func (f syncDBindingFixture) stageRefused(a syncDStageArgs, state, message, fatal string) {
	f.t.Helper()
	image := syncDStageImageText(f.stageImage(f.account, fatal+" before"))
	binding := f.bindingRow(fatal + " before")
	f.exec(fatal+": probe savepoint failed", "SAVEPOINT sync_d_stage_probe")
	_, _, err := f.stageRows(a)
	code, text := syncDObserveError(err)
	syncDAssert(f.t, code == state && text == message, f.text(fatal))
	f.exec(fatal+": probe savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_stage_probe")
	f.exec(fatal+": probe savepoint release failed", "RELEASE SAVEPOINT sync_d_stage_probe")
	syncDAssert(f.t, syncDStageImageText(f.stageImage(f.account, fatal+" after")) == image, f.text(fatal+": the refused stage changed the account's rows"))
	syncDAssert(f.t, f.bindingRow(fatal+" after") == binding, f.text(fatal+": the refused stage changed the binding"))
}

// stageRefusedClean is stageRefused on a binding that never staged: nothing
// of the seven relations exists and the counter is the seeded one.
func (f syncDBindingFixture) stageRefusedClean(a syncDStageArgs, counter bool, state, message, fatal string) {
	f.t.Helper()
	f.stageRefused(a, state, message, fatal)
	f.stageUnwritten(counter, fatal)
}

// capsule is the stored capsule as an object.
func (f syncDBindingFixture) capsule(fatal string) map[string]json.RawMessage {
	f.t.Helper()
	var raw string
	err := f.tx.QueryRowContext(context.Background(), `SELECT manifest_version FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&raw)
	syncDAssert(f.t, err == nil, f.text(fatal+": capsule unavailable"))
	var c map[string]json.RawMessage
	syncDAssert(f.t, json.Unmarshal([]byte(raw), &c) == nil, f.text(fatal+": capsule is not an object"))
	return c
}

// syncDStageRunGroup runs one role-free group: each leaf on its own
// connection and READ COMMITTED transaction, seeded, and rolled back; then a
// separate backend finds nothing of the leaf's accounts committed.
func syncDStageRunGroup(t *testing.T, db *sql.DB, leaf func(*testing.T, string, func(*testing.T)), group, names string,
	run func(syncDBindingFixture, string)) {
	t.Run(group, func(t *testing.T) {
		for _, name := range strings.Fields(names) {
			leaf(t, name, func(t *testing.T) {
				ctx := context.Background()
				account := "fixture.Stage." + group + "." + name
				conn, err := db.Conn(ctx)
				syncDAssert(t, err == nil, "stage leaf database connection unavailable")
				defer func() { _ = conn.Close() }()
				tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
				syncDAssert(t, err == nil, "stage leaf transaction did not begin")
				defer func() { _ = tx.Rollback() }()
				f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
				syncDSeed(t, tx, "stage leaf fixture", f.account, f.realm, f.agent, "")
				run(f, name)
				_ = tx.Rollback()
				syncDStageNothingCommitted(ctx, t, db, account, "stage leaf")
			})
		}
	})
}

// syncDStageNothingCommitted requires that no row of the account (and of its
// peers, whose names extend it) was kept by the leaf.
func syncDStageNothingCommitted(ctx context.Context, t *testing.T, db *sql.DB, account, site string) {
	t.Helper()
	var got string
	err := db.QueryRowContext(ctx, `SELECT concat_ws('/',
		(SELECT count(*) FROM sync_writer_capabilities WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM sync_operations WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM sync_operation_payloads WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM sync_tx_admissions WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM agent_dashboard_preferences WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM sync_tx_touches WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM sync_bundles WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM sync_bundle_operations WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM sync_finalized_counter WHERE account_id LIKE $1 || '%'),
		(SELECT count(*) FROM agents WHERE id LIKE $1 || '%'))`, account).Scan(&got)
	syncDAssert(t, err == nil && got == "0/0/0/0/0/0/0/0/0/0", site+": committed fixture row counts mismatch")
}

// syncDStageParent runs TestSyncDAdmissionSQL/Stage.
func syncDStageParent(t *testing.T) {
	db, schema := newSyncDAdmissionFixture(t)
	visited := map[string]bool{}
	leaf := func(t *testing.T, name string, run func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			run(t)
			syncDAssert(t, !visited[t.Name()], "stage leaf visited more than once")
			visited[t.Name()] = true
		})
	}
	loadSyncDAdmissionDraft(t, db, schema, false)
	syncDStageRunGroup(t, db, leaf, "Written", syncDStageWrittenNames, syncDStageWrittenLeaves)
	syncDStageRunGroup(t, db, leaf, "Rights", syncDStageRightsNames, syncDStageRightsLeaves)
	syncDStageRunGroup(t, db, leaf, "Disposition", syncDStageDispositionNames, syncDStageDispositionLeaves)
	syncDStageRunGroup(t, db, leaf, "Target", syncDStageTargetNames, syncDStageTargetLeaves)
	syncDStageRunGroup(t, db, leaf, "Phase", syncDStagePhaseNames, syncDStagePhaseLeaves)
	syncDStageRunGroup(t, db, leaf, "Observation", syncDStageObservationNames, syncDStageObservationLeaves)
	syncDStageRunGroup(t, db, leaf, "Basis", syncDStageBasisNames, syncDStageBasisLeaves)
	syncDStageRunGroup(t, db, leaf, "Shape", syncDStageShapeNames, syncDStageShapeLeaves)
	syncDStageRunGroup(t, db, leaf, "Consistency", syncDStageConsistencyNames, syncDStageConsistencyLeaves)
	syncDStageRunGroup(t, db, leaf, "Bounds", syncDStageBoundsNames, syncDStageBoundsLeaves)
	syncDStageRunGroup(t, db, leaf, "Rows", syncDStageRowsNames, syncDStageRowsLeaves)
	syncDStageRunGroup(t, db, leaf, "Guard", syncDStageGuardNames, syncDStageGuardLeaves)
	syncDStageRunGroup(t, db, leaf, "Commit", syncDStageCommitNames, syncDStageCommitLeaves)
	syncDStageSessionLeaves(t, db, leaf)
	var got []string
	for path := range visited {
		got = append(got, path)
	}
	slices.Sort(got)
	want := syncDStagePaths()
	slices.Sort(want)
	syncDAssert(t, slices.Equal(got, want), "stage leaf census mismatch")
	// The census of Shape, Basis and Consistency is written out apart from the
	// tables its leaves read (A111, RA note 7): a table entry that no census
	// name runs is an entry no leaf proves.
	syncDAssert(t, slices.Equal(syncDStageTableNames(), syncDStageCensusTableNames()), "stage table entries are not the census's names")
}

// syncDStageTableNames are the names the Shape, Consistency and Basis tables
// hold, sorted; syncDStageCensusTableNames are the census's names that read a
// table entry, sorted.
func syncDStageTableNames() []string {
	var names []string
	for _, s := range syncDStageShapes {
		names = append(names, "Shape/"+s.name)
	}
	for _, s := range syncDStageConsistency {
		names = append(names, "Consistency/"+s.name)
	}
	for _, s := range syncDObserve2Shapes {
		if s.name != "Absent" {
			names = append(names, "Basis/Absent"+s.name)
		}
	}
	slices.Sort(names)
	return names
}

func syncDStageCensusTableNames() []string {
	var names []string
	for _, name := range strings.Fields(syncDStageShapeNames) {
		names = append(names, "Shape/"+name)
	}
	for _, name := range strings.Fields(syncDStageConsistencyNames) {
		if _, special := syncDStageConsistencySpecial[name]; !special {
			names = append(names, "Consistency/"+name)
		}
	}
	for _, name := range strings.Fields(syncDStageBasisNames) {
		if _, ok := syncDStageBasisDeclared(name); ok {
			names = append(names, "Basis/"+name)
		}
	}
	slices.Sort(names)
	return names
}

// syncDStagePaths is the leaf census of the parent, written out by group.
func syncDStagePaths() []string {
	var paths []string
	add := func(group, names string) {
		for _, name := range strings.Fields(names) {
			paths = append(paths, "TestSyncDAdmissionSQL/Stage/"+group+"/"+name)
		}
	}
	add("Written", syncDStageWrittenNames)
	add("Rights", syncDStageRightsNames)
	add("Disposition", syncDStageDispositionNames)
	add("Target", syncDStageTargetNames)
	add("Phase", syncDStagePhaseNames)
	add("Observation", syncDStageObservationNames)
	add("Basis", syncDStageBasisNames)
	add("Shape", syncDStageShapeNames)
	add("Consistency", syncDStageConsistencyNames)
	add("Bounds", syncDStageBoundsNames)
	add("Rows", syncDStageRowsNames)
	add("Guard", syncDStageGuardNames)
	add("Commit", syncDStageCommitNames)
	add("Corrupt", syncDStageCorruptNames())
	add("Locks", syncDStageLockNames)
	return paths
}

const syncDStageWrittenNames = `Images Return Capsule SettingUnset SettingHeld BundleIsOperation ReceiptReferenceCheck EnvelopeAtLimit
	TimeFirst TimeLast GenerationIsTarget`

// syncDStagePeer plants a second account beside the leaf's, with one row of
// each relation the stage writes and its counter, as the owner writes them
// (an inert historical admission, tx 1, which the deferred coverage check
// skips, 0002:137). Its image must be identical before and after the stage.
func (f syncDBindingFixture) stagePeer(site string) string {
	f.t.Helper()
	p := f.peer(site + ": peer seed")
	in := newSyncDOpenInput(p.account, p.realm, p.agent, syncDPeerOp, "inbound")
	row := newSyncDOpenRetained(in, syncDPeerOp)
	row.state, row.selfRef = "terminal", true
	p.seedOpenRetained(row, site+": peer operation")
	p.exec(site+": peer payload failed", `INSERT INTO sync_operation_payloads (account_id,operation_id,canonical_semantic_envelope)
		VALUES ($1,decode($2,'hex'),convert_to('{"peer":true}','UTF8'))`, p.account, syncDPeerOp)
	p.exec(site+": peer admission failed", `INSERT INTO sync_tx_admissions (account_id,tx_id,capability,lifecycle_epoch,restore_marker,
		capture_epoch,sealed,operation_id,atomic_group,actual_touches,prior_finalized)
		VALUES ($1,1,'preferences.put',0,decode($2,'hex'),1,true,decode($3,'hex'),'preferences-replay',
		'[{"dml":"INSERT","event_id":1,"table_name":"agent_dashboard_preferences"}]',0)`, p.account, syncDMarker, syncDPeerOp)
	p.observeToggleOriginal(false, site+": peer original right off failed")
	p.exec(site+": peer preference failed", `INSERT INTO agent_dashboard_preferences (agent_id,account_id,realm_id,prefs,updated_at)
		VALUES ($1,$2,$3,'{"peer":true}','2026-01-02T03:04:05.678901Z')`, p.agent, p.account, p.realm)
	p.observeToggleOriginal(true, site+": peer original right on failed")
	p.exec(site+": peer journal failed", `INSERT INTO sync_tx_touches (account_id,tx_id,touch_id,semantic_effect,dependencies,operation_id,atomic_group,table_name)
		VALUES ($1,1,1,'{"peer":true}','[]',decode($2,'hex'),'preferences-replay','agent_dashboard_preferences')`, p.account, syncDPeerOp)
	p.exec(site+": peer bundle failed", `INSERT INTO sync_bundles (account_id,bundle_id,tx_id,capture_epoch,lifecycle_epoch,restore_marker,
		finalized,sealed,origin_class,semantic_effects,dependencies)
		VALUES ($1,decode($2,'hex'),1,1,0,decode($3,'hex'),1,true,'replay','[{"peer":true}]','[[]]')`, p.account, syncDPeerOp, syncDMarker)
	p.exec(site+": peer member failed", `INSERT INTO sync_bundle_operations (account_id,bundle_id,member_order,operation_id,atomic_group)
		VALUES ($1,decode($2,'hex'),1,decode($2,'hex'),'preferences-replay')`, p.account, syncDPeerOp)
	p.exec(site+": peer counter failed", "INSERT INTO sync_finalized_counter (account_id,capture_epoch,last_finalized) VALUES ($1,1,1)", p.account)
	image := f.stageImage(p.account, site+": peer")
	for i, name := range syncDStageRelations {
		syncDAssert(f.t, string(image[i]) != "[]", site+": the peer has no "+name+" row")
	}
	return p.account
}

// syncDStageExpected is the account's image after the default stage, each
// relation as a literal (A69): every column of every row.
func (f syncDBindingFixture) stageExpected(principal string) []string {
	op, marker := `\x`+syncDOp, `\x`+syncDMarker
	effect := map[string]any{"document": json.RawMessage(syncDStgDocument), "touch": f.stageTouch()}
	rows := []any{
		[]any{map[string]any{"account_id": f.account, "operation_id": op, "original_lifecycle_epoch": 0,
			"original_restore_marker": marker, "original_capture_epoch": 1, "original_installation": "installation",
			"original_replica": "replica", "original_write_lineage": "lineage", "original_sequence": 8,
			"operation_kind": "preferences.put", "envelope_version": 1, "schema_version": 1, "protocol_version": 1,
			"comparison_key_id": syncDStgKey, "input_commitment": `\x` + hex.EncodeToString(syncDStgInput),
			"admission_state": "terminal", "receipt_ref": op}},
		[]any{map[string]any{"account_id": f.account, "operation_id": op,
			"canonical_semantic_envelope": `\x` + hex.EncodeToString([]byte(syncDStgEnvelope)), "governed_retirement": nil}},
		[]any{map[string]any{"account_id": f.account, "tx_id": f.xid, "capability": "preferences.put", "lifecycle_epoch": 0,
			"restore_marker": marker, "capture_epoch": 1, "sealed": true, "operation_id": op, "atomic_group": "preferences-replay",
			"actual_touches":  []any{map[string]any{"dml": "INSERT", "event_id": 1, "table_name": "agent_dashboard_preferences"}},
			"prior_finalized": syncDStgPriorCount, "database_principal": principal, "backend_pid": f.pid}},
		[]any{map[string]any{"agent_id": f.agent, "account_id": f.account, "realm_id": f.realm,
			"prefs": json.RawMessage(syncDStgDocument), "updated_at": "2026-03-04T05:06:07.123456Z"}},
		[]any{map[string]any{"account_id": f.account, "tx_id": f.xid, "touch_id": 1, "semantic_effect": effect,
			"dependencies": []any{}, "operation_id": op, "atomic_group": "preferences-replay", "table_name": "agent_dashboard_preferences"}},
		[]any{map[string]any{"account_id": f.account, "bundle_id": op, "tx_id": f.xid, "capture_epoch": 1, "lifecycle_epoch": 0,
			"restore_marker": marker, "finalized": syncDStgPriorCount + 1, "sealed": true, "origin_class": "replay",
			"semantic_effects": []any{effect}, "dependencies": []any{[]any{}}}},
		[]any{map[string]any{"account_id": f.account, "bundle_id": op, "member_order": 1, "operation_id": op,
			"atomic_group": "preferences-replay"}},
		[]any{map[string]any{"account_id": f.account, "capture_epoch": 1, "last_finalized": syncDStgPriorCount + 1}},
	}
	var out []string
	for _, r := range rows {
		raw, err := json.Marshal(r)
		syncDAssert(f.t, err == nil, "stage expected image did not marshal")
		out = append(out, string(raw))
	}
	return out
}

// syncDStageCapsuleKeys are the staged record's keys, by name.
var syncDStageCapsuleKeys = []string{"agent", "bundle_id", "comparison_key_id", "finalized", "generation", "input", "realm", "updated_at"}

func syncDStageWrittenLeaves(f syncDBindingFixture, name string) {
	ctx := context.Background()
	switch name {
	case "Images":
		peer := f.stagePeer(name)
		in := f.stageReady(nil, name)
		before := f.stageImage(f.account, name+" before")
		for i, rel := range syncDStageRelations[:7] {
			syncDAssert(f.t, string(before[i]) == "[]", name+": the account held a "+rel+" row before the stage")
		}
		peerBefore := syncDStageImageText(f.stageImage(peer, name+" peer before"))
		f.stageAccepted(f.stageArgs(in), name)
		var principal string
		syncDAssert(f.t, f.tx.QueryRowContext(ctx, "SELECT session_user::text").Scan(&principal) == nil, name+": session user unavailable")
		after := f.stageImage(f.account, name+" after")
		want := f.stageExpected(principal)
		for i, rel := range syncDStageRelations {
			syncDAssert(f.t, syncDStageJSONEqual(string(after[i]), want[i]), name+": the "+rel+" image after the stage is not the expected literal")
		}
		syncDAssert(f.t, syncDStageImageText(f.stageImage(peer, name+" peer after")) == peerBefore, name+": the stage changed the peer account's rows")
	case "Return":
		in := f.stageReady(nil, name)
		document, at := f.stageAccepted(f.stageArgs(in), name)
		var rowDocument, rowAt string
		err := f.tx.QueryRowContext(ctx, `SELECT prefs::text, to_char(updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
			FROM agent_dashboard_preferences WHERE agent_id=$1`, f.agent).Scan(&rowDocument, &rowAt)
		syncDAssert(f.t, err == nil, name+": the written preference row is unavailable")
		syncDAssert(f.t, document == rowDocument && at == rowAt, name+": the return is not the written row's document and time")
		syncDAssert(f.t, syncDStageJSONEqual(document, syncDStgDocument), name+": the returned document is not the supplied one")
		syncDAssert(f.t, at == syncDStgTime, name+": the returned time is not the supplied time to the microsecond")
	case "Capsule":
		in := f.stageReady(nil, name)
		before := f.capsule(name + " before")
		f.stageAccepted(f.stageArgs(in), name)
		after := f.capsule(name + " after")
		syncDAssert(f.t, string(after["phase"]) == `"staged"`, name+": the phase after the stage is not staged")
		for key, value := range before {
			if key != "phase" {
				syncDAssert(f.t, syncDStageJSONEqual(string(after[key]), string(value)), name+": the stage changed the capsule key "+key)
			}
		}
		syncDAssert(f.t, len(after) == len(before)+1, name+": the stage added a capsule key other than staged")
		var staged map[string]json.RawMessage
		syncDAssert(f.t, json.Unmarshal(after["staged"], &staged) == nil, name+": the staged record is not an object")
		var keys []string
		for key := range staged {
			keys = append(keys, key)
		}
		slices.Sort(keys)
		syncDAssert(f.t, slices.Equal(keys, syncDStageCapsuleKeys), name+": the staged record's keys are not the references by name")
		want := fmt.Sprintf(`{"agent":%q,"bundle_id":%q,"comparison_key_id":%q,"finalized":"%d","generation":%q,"input":%q,"realm":%q,"updated_at":%q}`,
			f.agent, syncDOp, syncDStgKey, syncDStgPriorCount+1, hex.EncodeToString(syncDStgGeneration), hex.EncodeToString(syncDStgInput),
			f.realm, syncDStgTime)
		syncDAssert(f.t, syncDStageJSONEqual(string(after["staged"]), want), name+": the staged record's references differ")
		// No member equals the document or contains it, at any depth, and the
		// capsule's text does not hold the document's marker.
		var holders int
		err := f.tx.QueryRowContext(ctx, `WITH RECURSIVE n(v) AS (
				SELECT manifest_version::jsonb FROM sync_writer_capabilities
				 WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'
				UNION ALL
				SELECT e.value FROM n, LATERAL (
					SELECT value FROM jsonb_each(CASE WHEN jsonb_typeof(n.v) = 'object' THEN n.v ELSE '{}' END)
					UNION ALL SELECT value FROM jsonb_array_elements(CASE WHEN jsonb_typeof(n.v) = 'array' THEN n.v ELSE '[]' END)) AS e)
			SELECT count(*) FROM n WHERE n.v = $2::jsonb OR (jsonb_typeof(n.v) = 'object' AND n.v @> $2::jsonb)
				OR (jsonb_typeof(n.v) = 'string' AND strpos(n.v #>> '{}', $3) > 0)`, f.account, syncDStgDocument, syncDStgMarker).Scan(&holders)
		syncDAssert(f.t, err == nil && holders == 0, name+": a capsule member equals or contains the document")
	case "SettingUnset":
		syncDStageSettingLeaf(f, name, nil)
	case "SettingHeld":
		held := "held-before-stage"
		syncDStageSettingLeaf(f, name, &held)
	case "BundleIsOperation":
		// The sheet's M43 (A102 G6) and the contract's M46: the replay
		// bundle's identifier is the operation's, its class replay, and its
		// one member is the operation at the journal's event.
		in := f.stageReady(nil, name)
		f.stageAccepted(f.stageArgs(in), name)
		var bundle, class, member string
		err := f.tx.QueryRowContext(ctx, `SELECT encode(b.bundle_id,'hex'), b.origin_class, encode(m.operation_id,'hex')
			FROM sync_bundles b JOIN sync_bundle_operations m ON m.account_id=b.account_id AND m.bundle_id=b.bundle_id
			WHERE b.account_id=$1`, f.account).Scan(&bundle, &class, &member)
		syncDAssert(f.t, err == nil, name+": the replay bundle and its member are unavailable")
		syncDAssert(f.t, bundle == syncDOp, name+": the replay bundle's identifier is not the operation's")
		syncDAssert(f.t, class == "replay", name+": the replay bundle's class is not replay")
		syncDAssert(f.t, member == syncDOp, name+": the replay bundle's member is not the operation")
	case "ReceiptReferenceCheck":
		// A104: a terminal operation whose receipt reference is not the
		// operation is refused by the schema's own CHECK (0001:47), 23514,
		// before any routine could write one: the sheet's M46 is held equal.
		f.exec(name+": savepoint failed", "SAVEPOINT sync_d_stage_check")
		_, err := f.tx.ExecContext(ctx, `INSERT INTO sync_operations(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
			original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
			operation_kind,envelope_version,schema_version,protocol_version,comparison_key_id,input_commitment,admission_state,receipt_ref)
			VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',8,'preferences.put',
			1,1,1,'fixture-stage-key',decode(repeat('ab',32),'hex'),'terminal',decode($4,'hex'))`, f.account, syncDOp, syncDMarker, syncDPeerOp)
		syncDAssert(f.t, syncTestSQLState(err) == "23514", name+": a terminal operation with another receipt reference was not refused by the CHECK")
		f.exec(name+": savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_stage_check")
	case "EnvelopeAtLimit":
		// The envelope's upper bound is inclusive (0001:55, SPEC3:706).
		in := f.stageReady(nil, name)
		a := f.stageArgs(in)
		a.envlpe = bytes.Repeat([]byte{'x'}, 65536)
		f.stageAccepted(a, name)
		var size int
		err := f.tx.QueryRowContext(ctx, "SELECT octet_length(canonical_semantic_envelope) FROM sync_operation_payloads WHERE account_id=$1", f.account).Scan(&size)
		syncDAssert(f.t, err == nil && size == 65536, name+": the payload does not hold the envelope of the maximum length")
	case "TimeFirst", "TimeLast":
		// A111 (RA B1): the two ends of the supplied times the stage accepts,
		// the first microsecond after the zero time and the last microsecond
		// of year 9999. The row holds the time, the return is it, and the
		// staged text reads back as it.
		at := map[string]string{"TimeFirst": "0001-01-01T00:00:00.000001Z", "TimeLast": "9999-12-31T23:59:59.999999Z"}[name]
		in := f.stageReady(nil, name)
		a := f.stageArgs(in)
		a.sourceTime = at
		_, returned := f.stageAccepted(a, name)
		syncDAssert(f.t, returned == at, name+": the returned time is not the supplied end time")
		var row, staged string
		var readsBack bool
		err := f.tx.QueryRowContext(ctx, `SELECT to_char(p.updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
			(b.manifest_version::jsonb) #>> '{staged,updated_at}',
			((b.manifest_version::jsonb) #>> '{staged,updated_at}')::timestamptz = p.updated_at
			FROM agent_dashboard_preferences p JOIN sync_writer_capabilities b ON b.account_id = p.account_id
			WHERE p.account_id=$1 AND p.agent_id=$2 AND b.principal=session_user AND NOT b.enabled AND b.capability LIKE '$d/open/%'`,
			f.account, f.agent).Scan(&row, &staged, &readsBack)
		syncDAssert(f.t, err == nil && row == at, name+": the written row's time is not the supplied end time")
		syncDAssert(f.t, staged == at, name+": the staged time text is not the supplied end time")
		syncDAssert(f.t, readsBack, name+": the staged time text does not read back as the row's time")
	case "GenerationIsTarget":
		// A111 (1) and (2): the accepted stage writes the generation the
		// opening froze as the target, which equals the submitted one; the
		// three values are stated, and the staged record and the journal's
		// touch hold the same one.
		in := f.stageReady(nil, name)
		c := f.capsule(name + " before")
		var expected map[string]json.RawMessage
		syncDAssert(f.t, json.Unmarshal(c["expected"], &expected) == nil, name+": the frozen expected member is not an object")
		const want = `"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"`
		syncDAssert(f.t, string(expected["target_generation"]) == want, name+": the frozen target generation is not the leaf's")
		syncDAssert(f.t, string(expected["submitted_generation"]) == want, name+": the frozen submitted generation is not the leaf's")
		a := f.stageArgs(in)
		syncDAssert(f.t, `"`+hex.EncodeToString(a.generation.([]byte))+`"` == want, name+": the supplied generation is not the leaf's")
		f.stageAccepted(a, name)
		var staged, touched string
		err := f.tx.QueryRowContext(ctx, `SELECT (b.manifest_version::jsonb) #>> '{staged,generation}', j.semantic_effect #>> '{touch,object_generation}'
			FROM sync_writer_capabilities b JOIN sync_tx_touches j ON j.account_id = b.account_id
			WHERE b.account_id=$1 AND b.principal=session_user AND NOT b.enabled AND b.capability LIKE '$d/open/%'`, f.account).Scan(&staged, &touched)
		syncDAssert(f.t, err == nil && `"`+staged+`"` == want && `"`+touched+`"` == want, name+": the staged generation is not the frozen target")
	default:
		f.t.Fatal("unknown stage written leaf: " + name)
	}
}

// syncDStageSettingLeaf (SPEC3:706 "reestablish previous GUC (empty if
// previously absent)"): the transaction-local setting after the call is what
// it was before, or empty when it was absent. With held nil the leaf runs on
// a backend that has never defined the setting: a pool of its own with one
// connection (a backend of the parent's pool may have defined it in an
// earlier transaction, after which it reads empty, never NULL).
func syncDStageSettingLeaf(f syncDBindingFixture, name string, held *string) {
	ctx := context.Background()
	if held == nil {
		conn, err := f.db.Conn(ctx)
		syncDAssert(f.t, err == nil, name+": configuration connection unavailable")
		var config *pgx.ConnConfig
		err = conn.Raw(func(driverConn any) error {
			pgxConn, ok := driverConn.(*stdlib.Conn)
			if !ok {
				return errSyncDOpenCensusDriver
			}
			config = pgxConn.Conn().Config()
			return nil
		})
		_ = conn.Close()
		syncDAssert(f.t, err == nil && config != nil, name+": connection configuration unavailable")
		fresh := stdlib.OpenDB(*config)
		defer func() { _ = fresh.Close() }()
		fresh.SetMaxOpenConns(1)
		tx, err := fresh.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(f.t, err == nil, name+": fresh transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		f.tx, f.db = tx, fresh
		f.account = f.account + ".fresh"
		f.realm, f.agent = f.account+".realm", f.account+".agent"
		syncDSeed(f.t, tx, name+" fresh fixture", f.account, f.realm, f.agent, "")
	}
	in := f.stageReady(nil, name)
	if held != nil {
		f.exec(name+": setting the held value failed", "SELECT set_config('witself.sync_tx',$1,true)", *held)
	}
	var before sql.NullString
	syncDAssert(f.t, f.tx.QueryRowContext(ctx, "SELECT current_setting('witself.sync_tx', true)").Scan(&before) == nil, name+": setting before unavailable")
	syncDAssert(f.t, before.Valid == (held != nil), name+": the setting before the stage is not the leaf's case")
	f.stageAccepted(f.stageArgs(in), name)
	var after sql.NullString
	syncDAssert(f.t, f.tx.QueryRowContext(ctx, "SELECT current_setting('witself.sync_tx', true)").Scan(&after) == nil, name+": setting after unavailable")
	want := ""
	if held != nil {
		want = *held
	}
	syncDAssert(f.t, after.Valid && after.String == want, name+": the setting after the stage is not the one before (empty if absent)")
}
