package store

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
)

// The control leaves of the reserve's test helpers (A115 B7, A106's class):
// each shows that a helper the other leaves trust can fail, so that a wrong
// helper fails a leaf of its own here.

const syncDReserveHelperNames = `RefusalIsTheLiteral RefusedFailsItsLeaf ImageSeesPeerWrites TableNamesTwoSources FindIsExact ConditionTableIsR16`

// syncDReserveRefusalMessages are the messages the reserve's leaves state:
// the reserve's own and the one of sync_d_require that a phase leaf states.
var syncDReserveRefusalMessages = []string{
	syncDRsvDenied, syncDRsvDisposition, syncDRsvNoBranch, syncDRsvNoReuse, syncDRsvNotOpened, syncDRsvRepeated,
	syncDRsvNoRefusal, syncDRsvNotStaged, syncDRsvStagedBad, syncDRsvBranch, syncDRsvShape, syncDRsvIssuer,
	syncDRsvOriginal, syncDRsvInput, syncDRsvConflicting, syncDRsvDecision, syncDRsvCausal, syncDRsvNotExact,
	syncDRsvTouchTime, syncDRsvFrontier, syncDRsvPrefix, syncDRsvCast, syncDStgIntegrity,
}

// syncDReserveRefusalRow is one call of the refusal matrix: the arguments,
// the stated SQLSTATE and message, and whether the routine refuses the call
// exactly as stated.
type syncDReserveRefusalRow struct {
	id, state, message string
	args               syncDReserveArgs
	stated             bool
}

// syncDReserveStated are the messages the matrix states over an observed
// one: the message itself; seventeen texts in a named relation to it (its
// prefix and its suffix one character shorter, an extension at the end and
// at the front, the last and the first character changed, upper case, a
// space on each side, the empty text; then, A118, its prefix and its suffix
// two characters shorter, an inner part, a space at the front only and at
// the end only, a changed middle character, the first letter in upper case,
// lower case); then every message the reserve's leaves state.
func syncDReserveStated(m string) []string {
	n, h := len(m)-1, len(m)/2
	return append([]string{m, m[:n], m[1:], m + "x", "x" + m, m[:n] + "#", "#" + m[1:], strings.ToUpper(m), " " + m + " ", "",
		m[:n-1], m[2:], m[1:n], " " + m, m + " ", m[:h] + "#" + m[h+1:], strings.ToUpper(m[:1]) + m[1:], strings.ToLower(m)},
		syncDReserveRefusalMessages...)
}

// syncDReserveStatedStates are the SQLSTATEs the matrix states (A119): the
// four of the observed side, then eight texts in a named relation to them
// (lower case; a space at the front, at the end, on each side), with which
// no call is refused.
var syncDReserveStatedStates = []string{"D0001", "D0002", "D0003", "22023",
	"d0001", "d0002", "d0003", " D0001", "D0002 ", " D0003 ", " 22023", "22023 "}

// syncDReserveStatedRows are the rows of the matrix that are refused as
// stated, by name (A118): the group, the SQLSTATE and the place of each.
// A lower-case message is stated three times (itself, its lower case, the
// leaves' own constant); the fourth group's message holds an upper-case
// letter and is no constant of the leaves.
var syncDReserveStatedRows = []string{
	"target/D0001/00", "target/D0001/17", "target/D0001/22",
	"branch/D0003/00", "branch/D0003/17", "branch/D0003/27",
	"stream/D0002/00", "stream/D0002/17", "stream/D0002/37",
	"digit/22023/00",
}

// reserveRefusalMatrix makes every call of the refusal matrix (A117, A118)
// in order and returns the number of rows and the names of the rows refused
// as stated. The observed side is the accepted call and four refusals: R6
// (the target, D0001), R9 (the branch, D0003), R19 (a member on a stream
// without a counter, D0002) and an operation id that is not hexadecimal
// (22023, the one observed text with an upper-case letter; the matrix reads
// it by an observation of its own). Each is stated under each SQLSTATE of
// syncDReserveStatedStates with each message of syncDReserveStated. A row is
// refused as stated only when its SQLSTATE and its whole message are the
// observed refusal's own. Each group first reads its own call's answer and
// requires the one the group says (A119): a matrix whose accepted call is
// refused, or whose refusal is another one, fails here.
func (f syncDBindingFixture) reserveRefusalMatrix(name string, call func(syncDReserveRefusalRow)) (int, []string) {
	f.t.Helper()
	syncDAssert(f.t, slices.Equal(syncDReserveStated("aBcd")[:18], []string{"aBcd", "aBc", "Bcd", "aBcdx", "xaBcd", "aBc#", "#Bcd", "ABCD", " aBcd ", "",
		"aB", "cd", "Bc", " aBcd", "aBcd ", "aB#d", "ABcd", "abcd"}) && len(syncDReserveStated("aBcd")) == 41 &&
		len(slices.Compact(slices.Sorted(slices.Values(syncDReserveStatedStates)))) == 12,
		name+": the matrix does not state the eighteen relations, the leaves' 23 messages and twelve different SQLSTATEs")
	healthy := f.reserveArgs(f.reserveReady(nil, name))
	target, branch, digit := healthy, healthy, healthy
	target.realm = f.realm + ".other"
	branch.branch = "reuse"
	digit.op = "ZZ"
	observe := func(a syncDReserveArgs) (string, string) {
		f.exec(name+": matrix savepoint failed", "SAVEPOINT sync_d_reserve_matrix")
		code, text := syncDObserveError(f.reserveRows(a).err)
		f.exec(name+": matrix savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_reserve_matrix")
		f.exec(name+": matrix savepoint release failed", "RELEASE SAVEPOINT sync_d_reserve_matrix")
		return code, text
	}
	rows, stated := 0, []string(nil)
	group := func(kind string, a syncDReserveArgs, state, message string, messages []string) {
		code, text := observe(a)
		syncDAssert(f.t, code == state && text == message, name+": the matrix's "+kind+" call is not answered as its group says")
		for _, s := range syncDReserveStatedStates {
			for i, m := range messages {
				r := syncDReserveRefusalRow{id: fmt.Sprintf("%s/%s/%02d", kind, s, i), state: s, message: m, args: a,
					stated: s == state && m == message}
				rows++
				if r.stated {
					stated = append(stated, r.id)
				}
				call(r)
			}
		}
	}
	// The healthy call is accepted: its answer is no server error, which the
	// observation names "unclassified" with an empty text, and which no row
	// states.
	group("accepted", healthy, "unclassified", "", append([]string{""}, syncDReserveRefusalMessages...))
	// A member on a stream without a counter: from here on the healthy call
	// is R19's refusal; R6 and R9 refuse before the stream is read.
	f.reserveChain(syncDRsvStream, 1, name)
	group("target", target, "D0001", syncDRsvNotOpened, syncDReserveStated(syncDRsvNotOpened))
	group("branch", branch, "D0003", syncDRsvBranch, syncDReserveStated(syncDRsvBranch))
	group("stream", healthy, "D0002", syncDRsvFrontier, syncDReserveStated(syncDRsvFrontier))
	// The fourth refusal's text is the server's own: read it once here.
	code, text := observe(digit)
	syncDAssert(f.t, code == "22023" && len(text) > 4 && text != strings.ToLower(text) && text[:1] != strings.ToUpper(text[:1]),
		name+": the matrix's fourth refusal is not a 22023 whose text holds an upper-case letter after a lower-case first one")
	group("digit", digit, "22023", text, syncDReserveStated(text))
	return rows, stated
}

// syncDReserveFirstWrong names, for a control's failure text, the first
// wanted record of the matrix that the wrapper did not give.
func syncDReserveFirstWrong(got, want []string) string {
	for i, w := range want {
		if i >= len(got) || got[i] != w {
			return "first wrong row " + w
		}
	}
	if len(got) > len(want) {
		return "a record too many"
	}
	return "the rows or the rows refused as stated are not the matrix's own"
}

// syncDReserveDecisionWrong drives the refusal check's decision by itself
// (A118): over twelve SQLSTATE texts and the eighteen message texts of the
// matrix's relations, each list pairwise different, observed and stated in
// every combination, the decision must answer true exactly where the
// observed SQLSTATE and the observed message are the stated ones. The
// observed side is a server error made here (A119); an answer that is no
// server error (none, or another error) is as stated only under the
// observation's own name for it and the empty text. It returns the first
// case that is wrong, or the empty text.
func syncDReserveDecisionWrong() string {
	states := []string{"D0001", "D0002", "D0003", "22023", "d0001", "D000", "0001", "D00011", "", " D0001", "D0001 ", "unclassified"}
	texts := syncDReserveStated("aBcd")[:18]
	for _, list := range [][]string{states, texts} {
		if len(slices.Compact(slices.Sorted(slices.Values(list)))) != len(list) {
			return "the cases are not pairwise different"
		}
	}
	for i, code := range states {
		for j, text := range texts {
			answer := &pgconn.PgError{Code: code, Message: text}
			for k, state := range states {
				for l, message := range texts {
					if syncDReserveAsStated(answer, state, message) != (i == k && j == l) {
						return fmt.Sprintf("observed %d/%d stated %d/%d", i, j, k, l)
					}
				}
			}
		}
	}
	for i, answer := range []error{nil, errors.New("D0001")} {
		for k, state := range states {
			for l, message := range texts {
				if syncDReserveAsStated(answer, state, message) != (state == "unclassified" && message == "") {
					return fmt.Sprintf("no server error %d stated %d/%d", i, k, l)
				}
			}
		}
	}
	return ""
}

func syncDReserveHelperLeaves(f syncDBindingFixture, name string) {
	switch name {
	case "RefusalIsTheLiteral":
		// The refusal check compares the observed SQLSTATE and message with
		// the leaf's literals. Driven over the refusal matrix (A117, A118), it
		// answers "refused as stated" for exactly the rows whose SQLSTATE
		// and whole message are the observed refusal's own, and every row is
		// called. The decision is then driven by itself, over observations
		// no call makes.
		var got, want []string
		rows, stated := f.reserveRefusalMatrix(name, func(r syncDReserveRefusalRow) {
			f.reserveRefusedTo(r.args, r.state, r.message, name, func(refused bool) {
				got = append(got, fmt.Sprintf("%s=%t", r.id, refused))
			})
			want = append(want, fmt.Sprintf("%s=%t", r.id, r.stated))
		})
		syncDAssert(f.t, rows == 2256 && len(want) == rows && slices.Equal(stated, syncDReserveStatedRows) && slices.Equal(got, want),
			name+": the refusal check passed another message, another SQLSTATE or an accepted call: "+syncDReserveFirstWrong(got, want))
		wrong := syncDReserveDecisionWrong()
		syncDAssert(f.t, wrong == "", name+": the refusal decision is not the equality of both SQLSTATEs and both whole messages: "+wrong)
	case "RefusedFailsItsLeaf":
		// The wrapper every refusal leaf asserts through, driven itself over
		// the same matrix: a fixture that records the failure in place of
		// the test makes every call. A call refused as stated records
		// nothing; every other call records its own row's text, with the
		// fixture's site, in order; every row is called. The site begins
		// and the row's text ends with a space: a trimmed failure text is
		// another text (A119).
		var got, want []string
		g := f
		g.site, g.refusalLog = " wrapper", &got
		rows, stated := f.reserveRefusalMatrix(name, func(r syncDReserveRefusalRow) {
			g.reserveRefused(r.args, r.state, r.message, r.id+" ")
			if !r.stated {
				want = append(want, " wrapper: "+r.id+" ")
			}
		})
		syncDAssert(f.t, rows == 2256 && len(want) == rows-len(stated) && slices.Equal(stated, syncDReserveStatedRows) && slices.Equal(got, want),
			name+": the refusal wrapper did not fail exactly the calls that were not refused as stated, each with its own text: "+syncDReserveFirstWrong(got, want))
	case "ImageSeesPeerWrites":
		// The account image holds the stage's part and the stream's part: a
		// write of the peer's finalized counter (stage part) and then of its
		// acceptance counter (stream part) each change the peer's image.
		peer := f.stagePeer(name)
		pf := syncDBindingFixture{t: f.t, tx: f.tx, account: peer, site: "peer"}
		pf.reserveCounter(syncDRsvStream, 1, name+": peer")
		first := f.reserveImage(peer, name+" first")
		f.exec(name+": peer finalized counter write failed", "UPDATE sync_finalized_counter SET last_finalized=last_finalized+1 WHERE account_id=$1", peer)
		second := f.reserveImage(peer, name+" second")
		syncDAssert(f.t, second != first, name+": a write of the peer's finalized counter left the peer's image unchanged")
		f.exec(name+": peer acceptance counter write failed", "UPDATE sync_acceptance_counter SET last_accepted=last_accepted+1 WHERE account_id=$1", peer)
		third := f.reserveImage(peer, name+" third")
		syncDAssert(f.t, third != second, name+": a write of the peer's acceptance counter left the peer's image unchanged")
	case "TableNamesTwoSources":
		// The two lists come from two sources, neither derived from the
		// other: the tables and the census. Both hold the written count; one
		// entry fewer in a table changes the tables' list alone, one path
		// fewer in the census changes the census's list alone.
		tables := syncDReserveTableNames(syncDReserveShapes, syncDReserveConsistency, syncDReserveConditions)
		census := syncDReserveCensusTableNames(syncDReservePaths)
		syncDAssert(f.t, len(tables) == syncDReserveTableCount && len(census) == syncDReserveTableCount && slices.Equal(tables, census),
			name+": the table names and the census names are not the written count of the same names")
		fewer := syncDReserveTableNames(syncDReserveShapes[1:], syncDReserveConsistency, syncDReserveConditions)
		syncDAssert(f.t, len(fewer) == syncDReserveTableCount-1 && !slices.Equal(fewer, census),
			name+": the table names are not read from the tables")
		var paths []string
		dropped := false
		for _, path := range strings.Fields(syncDReservePaths) {
			if !dropped && strings.HasPrefix(path, "TestSyncDAdmissionSQL/Reserve/Shape/") {
				dropped = true
				continue
			}
			paths = append(paths, path)
		}
		fewer = syncDReserveCensusTableNames(strings.Join(paths, "\n"))
		syncDAssert(f.t, dropped && len(fewer) == syncDReserveTableCount-1 && !slices.Equal(fewer, tables),
			name+": the census names are not read from the census")
	case "FindIsExact":
		// The lookup answers the entry of exactly the name: the first shape
		// shares six leading characters with IssuerKeyExtra, and every entry
		// of each table is found under its own name.
		syncDAssert(f.t, syncDReserveFind(f.t, syncDReserveShapes, "IssuerKeyExtra").name == "IssuerKeyExtra",
			name+": the lookup answered another entry of the same prefix")
		for _, table := range [][]syncDReserveCase{syncDReserveShapes, syncDReserveConsistency} {
			for _, c := range table {
				syncDAssert(f.t, syncDReserveFind(f.t, table, c.name).name == c.name, name+": the lookup of "+c.name+" answered another entry")
			}
		}
		for _, c := range syncDReserveConditions {
			syncDAssert(f.t, syncDReserveConditionFind(f.t, c.name).name == c.name, name+": the condition lookup of "+c.name+" answered another entry")
		}
	case "ConditionTableIsR16":
		// The Condition table is R16 as the draft writes it: as many entries
		// as the statement has single conditions (written out), each entry's
		// name exactly once in the statement, each entry either a forge or a
		// refused forge with its constraint, and as many names in the
		// group's list.
		r16, count := syncDReserveR16(f.t)
		syncDAssert(f.t, count == syncDReserveConditionCount && len(syncDReserveConditions) == syncDReserveConditionCount,
			name+": R16's single conditions are not the table's entries")
		// The count again, from the text the helper returns and apart from
		// its own count: a helper that took its count from the table fails
		// here once the draft's R16 has a condition more.
		build := "(t.semantic_effect->'touch')-'updated_at'=pg_catalog.jsonb_build_object("
		at := strings.Index(r16, build)
		syncDAssert(f.t, at >= 0, name+": the condition text builds no touch")
		members := r16[at+len(build):]
		members = members[:strings.Index(members, ")")]
		recount := strings.Count(r16, "AND") + strings.Count(r16, "ON") + strings.Count(r16, "WHERE") +
			strings.Count(r16, ")<>1") + (strings.Count(members, ",")+1)/2
		syncDAssert(f.t, recount == count, name+": the count of R16's conditions is not the count of its text")
		syncDAssert(f.t, len(strings.Fields(syncDReserveConditionNames)) == syncDReserveConditionCount, name+": the Condition list is not the written count")
		for _, c := range syncDReserveConditions {
			syncDAssert(f.t, strings.Count(r16, c.name) == 1, name+": "+c.name+" is not one condition of R16")
			syncDAssert(f.t, (c.forge != nil) != (c.refused != nil) && (c.refused == nil || (c.state != "" && c.constraint != "")),
				name+": "+c.name+" has neither one forge nor one refused forge with its constraint")
		}
	default:
		f.t.Fatal("unknown reserve helper leaf: " + name)
	}
}
