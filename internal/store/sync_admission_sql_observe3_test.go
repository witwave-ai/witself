package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// Piece OBS3 of the observe cut: the purpose `target_only` of sync_d_observe
// (ruling A96). An inbound binding whose disposition is `absent`, with the
// right new, or `terminal` with a recorded miss of the reuse read, with the
// right reuse, answers `target_only` with the two other columns NULL, or
// `collision` where the opening froze one; both are recorded (four keys) and
// answered again from the record. Every other binding refuses the purpose.
// Bindings are opened by sync_d_open and read by sync_d_read; a leaf that
// changes a binding by a direct write says so. The answers say what the stored
// rows show; nothing here authenticates an outcome (A2). Every leaf owns its
// fatal text (A34).

// The messages this piece adds or first reaches.
const (
	syncDObsPurposeTaken = "sync admission denied: observe target mismatch"
	syncDObsWrongDisp    = "sync admission denied: observe target_only against wrong disposition"
	syncDObsNoReuseMiss  = "sync admission denied: observe target_only without reuse miss"
	syncDObsReadMiss     = "sync admission read miss corrupt"
	syncDObsOutsideDisp  = "sync admission capsule observed outside disposition"
)

// observe3Terminal opens an inbound binding through sync_d_open over the reuse
// fixture's terminal operation (seedReuse) and makes the binding's reads
// through sync_d_read: none (""), the ordinary read ("ordinary"), the ordinary
// read and a hit ("hit"), or the ordinary read and a miss ("miss"), whose
// recorded miss is written by its one writer, the reuse branch of sync_d_read.
func (f *syncDBindingFixture) observe3Terminal(reads, site string) {
	f.t.Helper()
	f.seedReuse(site, syncDReuseSeed{})
	got := f.openAccepted(f.openInput("inbound"), site+": opening")
	f.xid, f.pid = got.xid, got.pid
	syncDAssert(f.t, got.disposition == "terminal", site+": the opening did not record the disposition terminal")
	present, exact := f.capsuleKey("collision", "false", site)
	syncDAssert(f.t, present && exact, site+": the terminal opening froze a collision")
	if reads == "" {
		f.expectRecords("", "", site+" unread")
		return
	}
	f.ordinaryFirst(site)
	switch reads {
	case "hit":
		r, err := f.syncDReadScan(syncDReuseConflict)
		syncDAssert(f.t, err == nil && r.found, site+": the reuse read of a stored refusal did not answer found")
		f.expectRecords(syncDReuseReadLast, "", site+" hit")
	case "miss":
		r, err := f.syncDReadScan(syncDReuseMissing)
		syncDAssert(f.t, err == nil, site+": the reuse read without a stored refusal failed")
		f.expectReuseMiss(r, site)
		f.expectRecords(syncDReuseOrdinaryReadLast, syncDReuseReadMiss, site+" miss")
	default:
		f.expectRecords(syncDReuseOrdinaryReadLast, "", site+" ordinary")
	}
}

// observe3Existing opens an inbound binding through sync_d_open over an
// existing operation that is not terminal: `legacy` (0004:524) or
// `source_only` (0004:525-528).
func (f *syncDBindingFixture) observe3Existing(disposition, site string) {
	f.t.Helper()
	in := f.openInput("inbound")
	row := newSyncDOpenRetained(in, syncDOp)
	if disposition == "legacy" {
		row.label = "local-capture-v1"
	}
	f.seedOpenRetained(row, site+": existing operation")
	got := f.openAccepted(in, site+": opening")
	f.xid, f.pid = got.xid, got.pid
	syncDAssert(f.t, got.disposition == disposition, site+": the opening did not record the disposition "+disposition)
}

// observe3Open opens the binding of one row of the table: every disposition
// sync_d_open records for an inbound binding (0004:523-532), the terminal one
// with each state of its reads, and the source binding's one (0004:541), with
// and without a frozen collision.
func (f *syncDBindingFixture) observe3Open(row, site string) {
	f.t.Helper()
	disposition := map[string]string{"Absent": "absent", "Collision": "absent", "Legacy": "legacy", "SourceOnly": "source_only",
		"SourceCollision": "source", "SourceNoCollision": "source"}[row]
	switch row {
	case "Absent":
		f.observe2Open(nil, site)
	case "Collision":
		f.observeOpen("inbound", true, site)
		present, exact := f.capsuleKey("collision", "true", site)
		syncDAssert(f.t, present && exact, site+": the opening did not freeze the collision")
	case "TerminalUnread", "TerminalRead", "TerminalHit", "TerminalMiss":
		f.observe3Terminal(map[string]string{"TerminalUnread": "", "TerminalRead": "ordinary", "TerminalHit": "hit",
			"TerminalMiss": "miss"}[row], site)
		disposition = "terminal"
	case "Legacy", "SourceOnly":
		f.observe3Existing(disposition, site)
	case "SourceCollision", "SourceNoCollision":
		f.observeOpen("source", row == "SourceCollision", site)
	default:
		f.t.Fatal("unknown observe3 opening: " + row)
	}
	present, exact := f.capsuleKey("disposition", fmt.Sprintf("%q", disposition), site)
	syncDAssert(f.t, present && exact, site+": the opening did not record the disposition "+disposition)
}

const syncDObserve3TableRows = `Absent Collision TerminalUnread TerminalRead TerminalHit TerminalMiss Legacy SourceOnly SourceCollision SourceNoCollision`

var syncDObserve3TablePurposes = []string{"Ordinary", "TargetOnly", "Source"}

func syncDObserve3TableNames() string {
	var names []string
	for _, row := range strings.Fields(syncDObserve3TableRows) {
		for _, purpose := range syncDObserve3TablePurposes {
			names = append(names, row+purpose)
		}
	}
	return strings.Join(names, " ")
}

// syncDObserve3Cell is what one purpose of one row answers: a status, or a
// refusal's SQLSTATE and message.
func syncDObserve3Cell(row, purpose string) (answer, state, message string) {
	source := strings.HasPrefix(row, "Source") && row != "SourceOnly"
	switch {
	case source && purpose != "Source":
		return "", "D0001", syncDObsMismatchSrc
	case source && row == "SourceCollision":
		return "collision", "", ""
	case source:
		return "", "D0001", syncDObsNoPrior
	case purpose == "Source":
		return "", "D0001", syncDObsMismatchIn
	case row == "Collision":
		return "collision", "", ""
	case row == "Absent" && purpose == "Ordinary":
		return "absent", "", ""
	case row == "Absent" || (row == "TerminalMiss" && purpose == "TargetOnly"):
		return "target_only", "", ""
	case purpose == "Ordinary":
		return "", "D0001", syncDObsNotNew
	case row == "Legacy" || row == "SourceOnly":
		return "", "D0001", syncDObsWrongDisp
	default:
		return "", "D0001", syncDObsNoReuseMiss
	}
}

// syncDObserve3TableLeaves: every disposition sync_d_open records, crossed with
// the three purposes. An answer is the status with the two other columns NULL,
// the whole record compared with a literal (A69), the phase observed, and the
// rest of the capsule unchanged; a refusal is its SQLSTATE and its message.
func syncDObserve3TableLeaves(f syncDBindingFixture, name string) {
	var row, purpose string
	for _, r := range strings.Fields(syncDObserve3TableRows) {
		for _, p := range syncDObserve3TablePurposes {
			if r+p == name {
				row, purpose = r, p
			}
		}
	}
	syncDAssert(f.t, row != "", "unknown observe3 table leaf: "+name)
	f.observe3Open(row, name)
	call := map[string]string{"Ordinary": "ordinary", "TargetOnly": "target_only", "Source": "source"}[purpose]
	answer, state, message := syncDObserve3Cell(row, purpose)
	if answer == "" {
		f.observeRefused(f.observeArgs(call), state, message, fmt.Sprintf("%s: the purpose %s of this binding was not refused %s with its message", name, call, state))
		return
	}
	before := f.capsuleRest(name + " before")
	f.observeAnswer(f.observeArgs(call), answer, fmt.Sprintf("%s: the purpose %s of this binding was not answered (%s, NULL, NULL)", name, call, answer))
	f.expectRecord(call, answer, name)
	syncDAssert(f.t, f.capsuleRest(name+" after") == before, name+": the observation changed a capsule key other than phase and observed")
}

const syncDObserve3RightsNames = `AbsentWithoutNew AbsentWithoutInspect AbsentWithoutReuse TerminalWithoutReuse TerminalWithoutInspect TerminalWithoutNew`

// syncDObserve3RightsLeaves (A96): the absent arm needs the right new, the
// terminal arm the right reuse, both the right inspect; each arm with the
// other's right off is answered. A right is turned off after the binding's
// reads, which need inspect only (A65).
func syncDObserve3RightsLeaves(f syncDBindingFixture, name string) {
	if strings.HasPrefix(name, "Absent") {
		f.observe3Open("Absent", name)
	} else {
		f.observe3Open("TerminalMiss", name)
	}
	right := "preferences.d." + strings.ToLower(name[strings.Index(name, "Without")+len("Without"):])
	f.capability(right)
	switch name {
	case "AbsentWithoutReuse", "TerminalWithoutNew":
		f.observeAnswer(f.observeArgs("target_only"), "target_only", name+": an arm with its own right was not answered target_only")
		f.expectRecord("target_only", "target_only", name)
	default:
		f.observeRefused(f.observeArgs("target_only"), "D0001", syncDObsDenied, name+": target_only without the right its arm needs was not refused D0001")
	}
}

// syncDObserve3Number64 is a JSON number whose text is sixty-four digits: every
// digit is a lowercase hex character, so only a type test refuses it.
const syncDObserve3Number64 = "12345678901234567890123456789012" + "34567890123456789012345678901234"

// syncDObserve3ReadMissCase is one change of the recorded miss, by a direct
// write on a binding whose miss sync_d_read recorded. An empty value removes
// the member; an empty answer means D0003 with the read-miss message.
type syncDObserve3ReadMissCase struct {
	name, path, value, answer string
}

var syncDObserve3ReadMissCases = []syncDObserve3ReadMissCase{
	// The nine clauses of sync_d_context (0004:786-798), each broken alone.
	{name: "NotObject", path: "{read_miss}", value: `"x"`},
	{name: "ConflictMissing", path: "{read_miss,conflict}"},
	{name: "ExtraKey", path: "{read_miss,extra}", value: `"x"`},
	{name: "ConflictNumber", path: "{read_miss,conflict}", value: syncDObserve3Number64},
	{name: "OriginalInputNumber", path: "{read_miss,original_input}", value: syncDObserve3Number64},
	{name: "ComparisonKeyNumber", path: "{read_miss,comparison_key_id}", value: "5"},
	{name: "ConflictNotHex", path: "{read_miss,conflict}", value: `"` + strings.Repeat("g", 64) + `"`},
	{name: "OriginalInputNotHex", path: "{read_miss,original_input}", value: `"` + strings.Repeat("g", 64) + `"`},
	{name: "ComparisonKeyEmpty", path: "{read_miss,comparison_key_id}", value: `""`},
	// The other members' presence, the other scalar kinds, and the grammar.
	{name: "OriginalInputMissing", path: "{read_miss,original_input}"},
	{name: "ComparisonKeyMissing", path: "{read_miss,comparison_key_id}"},
	{name: "Array", path: "{read_miss}", value: `[]`},
	{name: "JSONNull", path: "{read_miss}", value: `null`},
	{name: "ConflictUpper", path: "{read_miss,conflict}", value: `"` + strings.Repeat("E", 64) + `"`},
	{name: "ConflictShort", path: "{read_miss,conflict}", value: `"` + strings.Repeat("e", 63) + `"`},
	{name: "ConflictLong", path: "{read_miss,conflict}", value: `"` + strings.Repeat("e", 65) + `"`},
	{name: "ConflictLeadingJunk", path: "{read_miss,conflict}", value: `"x` + strings.Repeat("e", 64) + `"`},
	{name: "ConflictTrailingJunk", path: "{read_miss,conflict}", value: `"` + strings.Repeat("e", 64) + `x"`},
	{name: "OriginalInputUpper", path: "{read_miss,original_input}", value: `"` + strings.Repeat("C", 64) + `"`},
	{name: "OriginalInputShort", path: "{read_miss,original_input}", value: `"` + strings.Repeat("c", 63) + `"`},
	{name: "OriginalInputLong", path: "{read_miss,original_input}", value: `"` + strings.Repeat("c", 65) + `"`},
	{name: "OriginalInputLeadingJunk", path: "{read_miss,original_input}", value: `"x` + strings.Repeat("c", 64) + `"`},
	{name: "OriginalInputTrailingJunk", path: "{read_miss,original_input}", value: `"` + strings.Repeat("c", 64) + `x"`},
	// Values its writer can write: any digests and a non-empty key.
	{name: "OtherDigestsAndKey", path: "{read_miss}", answer: "target_only",
		value: `{"conflict":"` + strings.Repeat("0", 64) + `","original_input":"` + strings.Repeat("f", 64) + `","comparison_key_id":"k"}`},
}

func syncDObserve3ReadMissNames() string {
	names := make([]string, 0, len(syncDObserve3ReadMissCases))
	for _, c := range syncDObserve3ReadMissCases {
		names = append(names, c.name)
	}
	return strings.Join(names, " ")
}

// syncDObserve3ReadMissLeaves (A96, A56(3), A61): the recorded miss the
// terminal arm reads is refused D0003 in any shape sync_d_read does not write,
// clause by clause, before any right and lock; a shape it writes is answered.
func syncDObserve3ReadMissLeaves(f syncDBindingFixture, name string) {
	var tc syncDObserve3ReadMissCase
	for _, c := range syncDObserve3ReadMissCases {
		if c.name == name {
			tc = c
		}
	}
	syncDAssert(f.t, tc.name == name, "unknown observe3 read miss leaf: "+name)
	f.observe3Open("TerminalMiss", name)
	if tc.value == "" {
		f.patchRemove(name+": recorded miss member removal failed", tc.path)
	} else {
		f.patchPath(name+": recorded miss patch failed", tc.path, tc.value)
	}
	if tc.answer != "" {
		f.observeAnswer(f.observeArgs("target_only"), tc.answer, name+": a recorded miss of its writer's shape was not answered target_only")
		f.expectRecord("target_only", tc.answer, name)
		return
	}
	f.observeRefused(f.observeArgs("target_only"), "D0003", syncDObsReadMiss, name+": a recorded miss outside its writer's shape was not refused D0003")
}

// syncDObserve3Parent runs TestSyncDAdmissionSQL/Observe3.
func syncDObserve3Parent(t *testing.T) {
	db, schema := newSyncDAdmissionFixture(t)
	ctx := context.Background()
	visited := map[string]bool{}
	leaf := func(t *testing.T, name string, run func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			run(t)
			syncDAssert(t, !visited[t.Name()], "observe3 leaf visited more than once")
			visited[t.Name()] = true
		})
	}
	loadSyncDAdmissionDraft(t, db, schema, false)
	runGroup := func(group, names string, run func(syncDBindingFixture, string)) {
		t.Run(group, func(t *testing.T) {
			for _, name := range strings.Fields(names) {
				leaf(t, name, func(t *testing.T) {
					account := "fixture.Observe3." + group + "." + name
					conn, err := db.Conn(ctx)
					syncDAssert(t, err == nil, "observe3 leaf database connection unavailable")
					defer func() { _ = conn.Close() }()
					tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
					syncDAssert(t, err == nil, "observe3 leaf transaction did not begin")
					defer func() { _ = tx.Rollback() }()
					f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
					syncDSeed(t, tx, "observe3 leaf fixture", f.account, f.realm, f.agent, "")
					run(f, name)
					_ = tx.Rollback()
					var got string
					err = db.QueryRowContext(ctx, `SELECT concat_ws('/',
						(SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1),
						(SELECT count(*) FROM sync_operations WHERE account_id=$1),
						(SELECT count(*) FROM agents WHERE id LIKE $1 || '%'))`, f.account).Scan(&got)
					syncDAssert(t, err == nil && got == "0/0/0", "observe3 leaf committed fixture row counts mismatch")
				})
			}
		})
	}
	runGroup("Table", syncDObserve3TableNames(), syncDObserve3TableLeaves)
	runGroup("Rights", syncDObserve3RightsNames, syncDObserve3RightsLeaves)
	runGroup("ReadMiss", syncDObserve3ReadMissNames(), syncDObserve3ReadMissLeaves)
	runGroup("Repeat", syncDObserve3RepeatNames, syncDObserve3RepeatLeaves)
	runGroup("Record", syncDObserve3RecordNames, syncDObserve3RecordLeaves)
	runGroup("Purpose", syncDObserve3PurposeNames, syncDObserve3PurposeLeaves)
	runGroup("Entry", syncDObserve3EntryNames, syncDObserve3EntryLeaves)
	syncDObserve3LockLeaves(t, db, leaf)
	var got []string
	for path := range visited {
		got = append(got, path)
	}
	slices.Sort(got)
	want := syncDObserve3Paths()
	slices.Sort(want)
	syncDAssert(t, slices.Equal(got, want), "observe3 leaf census mismatch")
}

// syncDObserve3Paths is the leaf census of the parent, written out by group.
func syncDObserve3Paths() []string {
	var paths []string
	add := func(group, names string) {
		for _, name := range strings.Fields(names) {
			paths = append(paths, "TestSyncDAdmissionSQL/Observe3/"+group+"/"+name)
		}
	}
	add("Table", syncDObserve3TableNames())
	add("Rights", syncDObserve3RightsNames)
	add("ReadMiss", syncDObserve3ReadMissNames())
	add("Repeat", syncDObserve3RepeatNames)
	add("Record", syncDObserve3RecordNames)
	add("Purpose", syncDObserve3PurposeNames)
	add("Entry", syncDObserve3EntryNames)
	add("Locks", syncDObserve3LockNames)
	add("Race", syncDObserve3RaceNames)
	add("Refused", syncDObserve3RefusedNames)
	return paths
}
