package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Piece OBS2 of the observe cut: sync_d_observe answers an inbound `ordinary`
// observation that is no collision (rulings A93, A103). The preference row of
// the target absent under the locks is `absent`, whatever prior the frozen
// basis declares (A103 widened A93's `absent`, which also asked for the absent
// prior, and withdrew A94's record rule); a present target is `unavailable`
// until the Stage cut's second piece installs `operation` (A93): an answer
// with SQLSTATE 00000, not a refusal. Both are recorded (four keys) and
// answered again from the record. The answers say what the stored rows show;
// nothing here authenticates an outcome (A2). Every leaf owns its fatal text
// (A34).

// The message this piece adds: the frozen basis read back outside its
// writer's shapes (A83, A94).
const syncDObsBasis = "sync admission capsule basis corrupt"

// The leaf's sequence of a non-collision opening: no competitor is seeded at
// it, so sync_d_open freezes collision false.
const syncDObserve2Sequence = "8"

// observeAnswer requires the answer (status, NULL, NULL).
func (f syncDBindingFixture) observeAnswer(a syncDObserveArgs, status, fatal string) {
	f.t.Helper()
	r, err := f.observeRows(a)
	syncDAssert(f.t, err == nil && r.observed.Valid && r.observed.String == status && r.priorID == nil && r.priorEnvlpe == nil,
		f.text(fatal))
}

// observe2Repeat requires the answer (status, NULL, NULL) of a call made again
// after the record, and no write: the binding's row keeps its place and its
// text (A82).
func (f syncDBindingFixture) observe2Repeat(a syncDObserveArgs, status, fatal string) {
	f.t.Helper()
	before := f.bindingRow(fatal + " before")
	f.observeAnswer(a, status, fatal)
	syncDAssert(f.t, f.bindingRow(fatal+" after") == before, f.text(fatal+": the repeated observation wrote the binding"))
}

// syncDObsIncomplete is the completion trigger's refusal at the end; a capsule
// changed after the open meets it at the comparison with its initial form
// (0004:625).
const syncDObsIncomplete = "sync admission incomplete"

// observe2CommitRefused commits the leaf's transaction and requires the
// completion trigger's refusal, D0003 with its exact message. The parent's
// count of committed rows then shows that nothing of the leaf was kept.
func (f syncDBindingFixture) observe2CommitRefused(fatal string) {
	f.t.Helper()
	code, text := syncDObserveError(f.tx.Commit())
	syncDAssert(f.t, code == "D0003" && text == syncDObsIncomplete, f.text(fatal))
}

// expectRecord compares the whole record and the phase with literals (A69).
func (f syncDBindingFixture) expectRecord(purpose, status, fatal string) {
	f.t.Helper()
	want := fmt.Sprintf(`{"realm":%q,"agent":%q,"purpose":%q,"status":%q}`, f.realm, f.agent, purpose, status)
	present, exact := f.capsuleKey("observed", want, fatal)
	syncDAssert(f.t, present && exact, f.text(fatal+": the observed record is not exactly the expected literal"))
	present, exact = f.capsuleKey("phase", `"observed"`, fatal)
	syncDAssert(f.t, present && exact, f.text(fatal+": the phase is not observed"))
}

// bindingRow is the binding's control row as stored: its physical place and
// its text. A write of the row, even of the same value, gives it a new place.
func (f syncDBindingFixture) bindingRow(fatal string) string {
	f.t.Helper()
	var got string
	err := f.tx.QueryRowContext(context.Background(), `SELECT ctid::text || ' ' || manifest_version FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&got)
	syncDAssert(f.t, err == nil && got != "", f.text(fatal+": binding row unavailable"))
	return got
}

// preferenceRow inserts the target's preference row; the owner turns the
// account's original right off around the write (the writer guard admits a
// write of an account without an enabled right).
func (f syncDBindingFixture) preferenceRow(agent, site string) {
	f.t.Helper()
	f.observeToggleOriginal(false, site+": original right off failed")
	f.exec(site+": preference insert failed", `INSERT INTO agent_dashboard_preferences (agent_id,account_id,realm_id,prefs)
		VALUES ($1,$2,$3,'{"schema":"fixture"}')`, agent, f.account, f.realm)
	f.observeToggleOriginal(true, site+": original right on failed")
}

// observe2Open opens an inbound binding that froze no collision, with the
// input changed by shape, and requires the capsule to hold that input.
func (f *syncDBindingFixture) observe2Open(shape func(*syncDOpenInput), site string) syncDOpenInput {
	f.t.Helper()
	in := f.openInput("inbound")
	in.sequence(syncDObserve2Sequence)
	if shape != nil {
		shape(&in)
	}
	got := f.openAccepted(in, site+": opening")
	f.xid, f.pid = got.xid, got.pid
	expected, err := marshalSyncDOpen(in.expected)
	syncDAssert(f.t, err == nil, site+": expected input did not marshal")
	present, exact := f.capsuleKey("expected", string(expected), site)
	syncDAssert(f.t, present && exact, site+": the opening did not freeze the leaf's expected input")
	present, exact = f.capsuleKey("collision", "false", site)
	syncDAssert(f.t, present && exact, site+": the opening froze a collision")
	return in
}

// syncDObserve2Shape is one basis sync_d_open freezes for an inbound binding
// (0004:421-482): its name, the answer without a preference row and with one,
// and the change of the default input (whose basis is the absent prior). A103:
// without the row every kind is `absent` (the status is a property of the
// target); with it every kind stays `unavailable` until the Stage cut's
// second piece installs `operation` (A93).
type syncDObserve2Shape struct {
	name, noRow, row string
	set              func(*syncDOpenInput)
}

var syncDObserve2Shapes = []syncDObserve2Shape{
	// 0004:426: a JSON null basis is not validated further; the submitted
	// generation stays a string or is the JSON null (0004:421-425).
	{"NullBasis", "absent", "unavailable", func(in *syncDOpenInput) { in.expected["basis"] = nil }},
	{"NullBasisNullSubmitted", "absent", "unavailable", func(in *syncDOpenInput) {
		in.expected["basis"], in.expected["submitted_generation"] = nil, nil
	}},
	// 0004:437-440 and 0004:459: the absent prior, without and with an
	// operation dependency (0004:472-476).
	{"Absent", "absent", "unavailable", nil},
	{"AbsentWithDependency", "absent", "unavailable", func(in *syncDOpenInput) { syncDOpenShapeBasis(in, "optional") }},
	// 0004:441-450 with its revision dependency (0004:467-471), the legacy
	// alias the JSON null or a string.
	{"Baseline", "absent", "unavailable", func(in *syncDOpenInput) { syncDOpenShapeBasis(in, "baseline") }},
	{"BaselineAlias", "absent", "unavailable", func(in *syncDOpenInput) {
		_, prior, _ := syncDOpenShapeBasis(in, "baseline")
		prior["legacy_alias"] = strings.Repeat("A", 43)
	}},
	// 0004:451-455 with its operation dependency (0004:476).
	{"Operation", "absent", "unavailable", func(in *syncDOpenInput) { syncDOpenShapeBasis(in, "operation") }},
}

func syncDObserve2BasisNames() string {
	var names []string
	for _, s := range syncDObserve2Shapes {
		names = append(names, s.name+"NoRow", s.name+"Row")
	}
	return strings.Join(names, " ")
}

// syncDObserve2BasisLeaves: every basis kind against the preference row absent
// and present: the answer, the three columns, the whole record, and the rest
// of the capsule unchanged.
func syncDObserve2BasisLeaves(f syncDBindingFixture, name string) {
	var shape syncDObserve2Shape
	row := strings.HasSuffix(name, "Row") && !strings.HasSuffix(name, "NoRow")
	for _, s := range syncDObserve2Shapes {
		if name == s.name+"Row" || name == s.name+"NoRow" {
			shape = s
		}
	}
	syncDAssert(f.t, shape.name != "", "unknown observe2 basis leaf: "+name)
	f.observe2Open(shape.set, name)
	want := shape.noRow
	if row {
		f.preferenceRow(f.agent, name)
		want = shape.row
	}
	before := f.capsuleRest(name + " before")
	f.observeAnswer(f.observeArgs("ordinary"), want, fmt.Sprintf("%s: the observation was not answered (%s, NULL, NULL)", name, want))
	f.expectRecord("ordinary", want, name)
	syncDAssert(f.t, f.capsuleRest(name+" after") == before, name+": the observe changed a capsule key other than phase and observed")
}

const syncDObserve2EntryNames = `ContextAfterAbsent ContextAfterUnavailable ReadAfterAbsent ReadAfterUnavailable ReuseReadAfterAbsent ReuseReadAfterUnavailable HistoryAfterAbsent HistoryAfterUnavailable IssueAfterAbsent IssueAfterUnavailable`

// syncDObserve2EntryLeaves (A70): after an observation of `absent` or
// `unavailable` the binding is in phase observed; the context, both reads and
// the historical verifier lookup are entries of the first phase and refuse it
// D0001; the issuance lookup is the entry of phase observed and answers.
func syncDObserve2EntryLeaves(f syncDBindingFixture, name string) {
	f.observe2Open(nil, name)
	status := "absent"
	if strings.HasSuffix(name, "Unavailable") {
		status = "unavailable"
		f.preferenceRow(f.agent, name)
	}
	f.verifierSeed(name+": verifier row seed failed", f.account, "fixture-issuer", "fixture-stream", "fixture-key", syncDVerifierKey, false)
	f.observeAnswer(f.observeArgs("ordinary"), status, name+": the observation before the entry was not answered "+status)
	var issuer string
	err := f.tx.QueryRowContext(context.Background(), `SELECT (manifest_version::jsonb->'issuer')::text FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&issuer)
	syncDAssert(f.t, err == nil && issuer != "", name+": the bound issuer could not be read")
	entry := strings.TrimSuffix(strings.TrimSuffix(name, "Absent"), "Unavailable")
	fatal := name + ": the entry after an observation was not answered as its phase says"
	switch entry {
	case "ContextAfter":
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_context($1,decode($2,'hex'),$3,$4,$5,$6)",
			f.account, syncDOp, f.xid, f.pid, f.realm, f.agent)
	case "ReadAfter":
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL)",
			f.account, syncDOp, f.xid, f.pid)
	case "ReuseReadAfter":
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_read($1,decode($2,'hex'),$3,$4,decode(repeat('ab',32),'hex'))",
			f.account, syncDOp, f.xid, f.pid)
	case "HistoryAfter":
		f.observe2Refused(fatal, "SELECT count(*)::text FROM sync_d_verifier($1,decode($2,'hex'),$3,$4,'history',$5::jsonb)",
			f.account, syncDOp, f.xid, f.pid, issuer)
	case "IssueAfter":
		f.verifierExpect("issue", issuer, "1:true/"+syncDVerifierKey+"/2026-01-01 00:00:00/-", fatal)
	default:
		f.t.Fatal("unknown observe2 entry leaf: " + name)
	}
	f.expectRecord("ordinary", status, name+" after the entry")
}

// observe2Refused runs a statement in a savepoint and requires the denial
// D0001 with its exact message.
func (f syncDBindingFixture) observe2Refused(fatal, query string, args ...any) {
	f.t.Helper()
	f.exec(fatal+": probe savepoint failed", "SAVEPOINT sync_d_observe2_probe")
	var got string
	err := f.tx.QueryRowContext(context.Background(), query, args...).Scan(&got)
	code, text := syncDObserveError(err)
	syncDAssert(f.t, code == "D0001" && text == syncDObsDenied, f.text(fatal))
	f.exec(fatal+": probe savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_observe2_probe")
	f.exec(fatal+": probe savepoint release failed", "RELEASE SAVEPOINT sync_d_observe2_probe")
}

// syncDObserve2Parent runs TestSyncDAdmissionSQL/Observe2.
func syncDObserve2Parent(t *testing.T) {
	db, schema := newSyncDAdmissionFixture(t)
	ctx := context.Background()
	visited := map[string]bool{}
	leaf := func(t *testing.T, name string, run func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			run(t)
			syncDAssert(t, !visited[t.Name()], "observe2 leaf visited more than once")
			visited[t.Name()] = true
		})
	}
	loadSyncDAdmissionDraft(t, db, schema, false)
	runGroup := func(group, names string, run func(syncDBindingFixture, string)) {
		t.Run(group, func(t *testing.T) {
			for _, name := range strings.Fields(names) {
				leaf(t, name, func(t *testing.T) {
					account := "fixture.Observe2." + group + "." + name
					conn, err := db.Conn(ctx)
					syncDAssert(t, err == nil, "observe2 leaf database connection unavailable")
					defer func() { _ = conn.Close() }()
					tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
					syncDAssert(t, err == nil, "observe2 leaf transaction did not begin")
					defer func() { _ = tx.Rollback() }()
					f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
					syncDSeed(t, tx, "observe2 leaf fixture", f.account, f.realm, f.agent, "")
					run(f, name)
					_ = tx.Rollback()
					var got string
					err = db.QueryRowContext(ctx, `SELECT concat_ws('/',
						(SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1),
						(SELECT count(*) FROM agent_dashboard_preferences WHERE account_id=$1),
						(SELECT count(*) FROM agents WHERE id LIKE $1 || '%'))`, f.account).Scan(&got)
					syncDAssert(t, err == nil && got == "0/0/0", "observe2 leaf committed fixture row counts mismatch")
				})
			}
		})
	}
	runGroup("Basis", syncDObserve2BasisNames(), syncDObserve2BasisLeaves)
	runGroup("Entry", syncDObserve2EntryNames, syncDObserve2EntryLeaves)
	runGroup("Record", syncDObserve2RecordNames, syncDObserve2RecordLeaves)
	runGroup("BasisShape", syncDObserve2BasisShapeNames(), syncDObserve2BasisShapeLeaves)
	syncDObserve2LockLeaves(t, db, leaf)
	var got []string
	for path := range visited {
		got = append(got, path)
	}
	slices.Sort(got)
	want := syncDObserve2Paths()
	slices.Sort(want)
	syncDAssert(t, slices.Equal(got, want), "observe2 leaf census mismatch")
}

// syncDObserve2Paths is the leaf census of the parent, written out by group.
func syncDObserve2Paths() []string {
	var paths []string
	add := func(group, names string) {
		for _, name := range strings.Fields(names) {
			paths = append(paths, "TestSyncDAdmissionSQL/Observe2/"+group+"/"+name)
		}
	}
	add("Basis", syncDObserve2BasisNames())
	add("Entry", syncDObserve2EntryNames)
	add("Record", syncDObserve2RecordNames)
	add("BasisShape", syncDObserve2BasisShapeNames())
	add("Locks", syncDObserve2LockNames)
	add("Race", syncDObserve2RaceNames)
	add("Refused", syncDObserve2RefusedNames)
	return paths
}
