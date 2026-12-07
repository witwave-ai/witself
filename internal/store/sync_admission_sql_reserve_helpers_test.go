package store

import (
	"fmt"
	"slices"
	"strings"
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
// one: the message itself, nine texts in a named relation to it (its proper
// prefix, its proper suffix, an extension at the end and at the front, the
// last and the first character changed, upper case, a space on each side,
// the empty text), then every message the reserve's leaves state.
func syncDReserveStated(m string) []string {
	n := len(m) - 1
	return append([]string{m, m[:n], m[1:], m + "x", "x" + m, m[:n] + "#", "#" + m[1:], strings.ToUpper(m), " " + m + " ", ""},
		syncDReserveRefusalMessages...)
}

// reserveRefusalMatrix makes every call of the refusal matrix (A117) in
// order and returns the number of rows and of rows refused as stated. The
// observed side is the accepted call and three refusals of the routine, one
// for each SQLSTATE the leaves state: R6 (the target, D0001), R9 (the
// branch, D0003) and R19 (a member on a stream without a counter, D0002).
// Each is stated under each of the three SQLSTATEs with each message of
// syncDReserveStated. A row is refused as stated only when its SQLSTATE and
// its whole message are the observed refusal's own.
func (f syncDBindingFixture) reserveRefusalMatrix(name string, call func(syncDReserveRefusalRow)) (int, int) {
	f.t.Helper()
	syncDAssert(f.t, slices.Equal(syncDReserveStated("abc")[:10], []string{"abc", "ab", "bc", "abcx", "xabc", "ab#", "#bc", "ABC", " abc ", ""}) &&
		len(syncDReserveStated("abc")) == 33, name+": the matrix does not state the ten relations and the leaves' 23 messages")
	healthy := f.reserveArgs(f.reserveReady(nil, name))
	target, branch := healthy, healthy
	target.realm = f.realm + ".other"
	branch.branch = "reuse"
	rows, stated := 0, 0
	group := func(kind string, a syncDReserveArgs, state, message string, messages []string) {
		for _, s := range []string{"D0001", "D0002", "D0003"} {
			for i, m := range messages {
				r := syncDReserveRefusalRow{id: fmt.Sprintf("%s/%s/%02d", kind, s, i), state: s, message: m, args: a,
					stated: s == state && m == message}
				rows++
				if r.stated {
					stated++
				}
				call(r)
			}
		}
	}
	// The healthy call is accepted: it is refused as nothing.
	group("accepted", healthy, "", "", append([]string{""}, syncDReserveRefusalMessages...))
	// A member on a stream without a counter: from here on the healthy call
	// is R19's refusal; R6 and R9 refuse before the stream is read.
	f.reserveChain(syncDRsvStream, 1, name)
	group("target", target, "D0001", syncDRsvNotOpened, syncDReserveStated(syncDRsvNotOpened))
	group("branch", branch, "D0003", syncDRsvBranch, syncDReserveStated(syncDRsvBranch))
	group("stream", healthy, "D0002", syncDRsvFrontier, syncDReserveStated(syncDRsvFrontier))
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
	return "a record too many"
}

func syncDReserveHelperLeaves(f syncDBindingFixture, name string) {
	switch name {
	case "RefusalIsTheLiteral":
		// The refusal check compares the observed SQLSTATE and message with
		// the leaf's literals. Driven over the refusal matrix (A117), it
		// answers "refused as stated" for exactly the rows whose SQLSTATE
		// and whole message are the observed refusal's own.
		var got, want []string
		rows, stated := f.reserveRefusalMatrix(name, func(r syncDReserveRefusalRow) {
			f.reserveRefusedTo(r.args, r.state, r.message, name, func(refused bool) {
				got = append(got, fmt.Sprintf("%s=%t", r.id, refused))
			})
			want = append(want, fmt.Sprintf("%s=%t", r.id, r.stated))
		})
		syncDAssert(f.t, rows == 369 && stated == 6 && slices.Equal(got, want),
			name+": the refusal check passed another message, another SQLSTATE or an accepted call: "+syncDReserveFirstWrong(got, want))
	case "RefusedFailsItsLeaf":
		// The wrapper every refusal leaf asserts through, driven itself over
		// the same matrix: a fixture that records the failure in place of
		// the test makes every call. A call refused as stated records
		// nothing; every other call records its own row's text, with the
		// fixture's site, in order.
		var got, want []string
		g := f
		g.site, g.refusalLog = "wrapper", &got
		rows, stated := f.reserveRefusalMatrix(name, func(r syncDReserveRefusalRow) {
			g.reserveRefused(r.args, r.state, r.message, r.id)
			if !r.stated {
				want = append(want, "wrapper: "+r.id)
			}
		})
		syncDAssert(f.t, rows == 369 && stated == 6 && slices.Equal(got, want),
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
