package store

import (
	"slices"
	"strings"
)

// The control leaves of the reserve's test helpers (A115 B7, A106's class):
// each shows that a helper the other leaves trust can fail, so that a wrong
// helper fails a leaf of its own here.

const syncDReserveHelperNames = `RefusalIsTheLiteral RefusedFailsItsLeaf ImageSeesPeerWrites TableNamesTwoSources FindIsExact ConditionTableIsR16`

func syncDReserveHelperLeaves(f syncDBindingFixture, name string) {
	switch name {
	case "RefusalIsTheLiteral":
		// The refusal check compares the observed SQLSTATE and message with
		// the leaf's literals: the right pair passes it; another message of
		// the same SQLSTATE, the same message under another SQLSTATE and an
		// accepted call fail it.
		in := f.reserveReady(nil, name)
		other := f.reserveArgs(in)
		other.realm = f.realm + ".other"
		var got []bool
		record := func(refused bool) { got = append(got, refused) }
		f.reserveRefusedTo(other, "D0001", syncDRsvNotOpened, name, record)
		f.reserveRefusedTo(other, "D0001", syncDRsvIssuer, name, record)
		f.reserveRefusedTo(other, "D0003", syncDRsvNotOpened, name, record)
		f.reserveRefusedTo(f.reserveArgs(in), "D0001", syncDRsvNotOpened, name, record)
		syncDAssert(f.t, slices.Equal(got, []bool{true, false, false, false}),
			name+": the refusal check passed another message, another SQLSTATE or an accepted call")
	case "RefusedFailsItsLeaf":
		// The wrapper every refusal leaf asserts through, driven itself: a
		// fixture that records the failure in place of the test makes the
		// same four calls. The call refused as stated records nothing; the
		// other message, the other SQLSTATE and the accepted call each
		// record their own leaf's text, with the fixture's site.
		in := f.reserveReady(nil, name)
		other := f.reserveArgs(in)
		other.realm = f.realm + ".other"
		var got []string
		g := f
		g.site, g.refusalLog = "wrapper", &got
		g.reserveRefused(other, "D0001", syncDRsvNotOpened, "as stated")
		g.reserveRefused(other, "D0001", syncDRsvIssuer, "other message")
		g.reserveRefused(other, "D0003", syncDRsvNotOpened, "other state")
		g.reserveRefused(f.reserveArgs(in), "D0001", syncDRsvNotOpened, "accepted")
		syncDAssert(f.t, slices.Equal(got, []string{"wrapper: other message", "wrapper: other state", "wrapper: accepted"}),
			name+": the refusal wrapper did not fail exactly the calls that were not refused as stated, each with its own text")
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
