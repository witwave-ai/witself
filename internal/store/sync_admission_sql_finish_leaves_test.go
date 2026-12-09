package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"
	"time"
)

const syncDFinishPhaseNames = `Initial Observed Staged DoneRepeated PhaseNullRequireFirst`

// syncDFinishPhaseLeaves: N7 over bindings the real routines moved to each
// phase (no phase here is the owner's patch but the last leaf's).
func syncDFinishPhaseLeaves(f syncDBindingFixture, name string) bool {
	// unreserved stands in for a reservation the binding does not hold.
	unreserved := syncDReserveOut{ordinal: 1, settled: "2026-01-01T00:00:00.000000Z"}
	switch name {
	case "Initial":
		f.finishVerifier(name)
		in := f.observe2Open(syncDStageOpening(nil), name)
		a, _ := f.finishArgs(in, unreserved)
		f.reserveRefused(a, "D0001", syncDFinNotReserved, name+": the finish of an opened binding was not refused")
		syncDAssert(f.t, f.reservePhase(name) == "initial", name+": the refused finish moved the phase")
	case "Observed":
		f.finishVerifier(name)
		in := f.observe2Open(syncDStageOpening(nil), name)
		f.observeAnswer(f.observeArgs("ordinary"), "absent", name+": the observation was not answered absent")
		a, _ := f.finishArgs(in, unreserved)
		f.reserveRefused(a, "D0001", syncDFinNotReserved, name+": the finish of an observed binding was not refused")
		syncDAssert(f.t, f.reservePhase(name) == "observed", name+": the refused finish moved the phase")
	case "Staged":
		f.finishVerifier(name)
		in := f.reserveReady(nil, name)
		a, _ := f.finishArgs(in, unreserved)
		f.reserveRefused(a, "D0001", syncDFinNotReserved, name+": the finish of a staged binding was not refused")
		syncDAssert(f.t, f.reservePhase(name) == "staged", name+": the refused finish moved the phase")
	case "DoneRepeated":
		// SPEC3:688: a second finish is a second mutation, D0003.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name+": the first finish")
		receipts := f.finishReceipts(name + " after the first finish")
		f.reserveRefused(a, "D0003", syncDFinRepeated, name+": the second finish was not refused")
		syncDAssert(f.t, f.reservePhase(name) == "done" && f.finishReceipts(name+" after the second finish") == receipts,
			name+": the refused second finish changed the phase or the receipt")
	case "PhaseNullRequireFirst":
		// sync_d_require refuses a capsule without a phase (D0003) before
		// the finish reads it; N7's type check is not reached (A84).
		in, out := f.finishReady(nil, name)
		f.patch(name+": phase patch failed", `{"phase":null}`)
		a, _ := f.finishArgs(in, out)
		f.reserveRefused(a, "D0003", syncDFinIntegrity, name+": the finish of a capsule without a phase was not refused by require")
	default:
		f.t.Fatal("unknown finish phase leaf: " + name)
	}
	return true
}

const syncDFinishVerifierNames = `IssueAtReserved IssueAtReservedWithoutRow IssueAtObserved IssueAtStaged IssueAtDone HistoryAtReserved`

// syncDFinishVerifierLeaves: OC10 (A114) widens the issuance lookup to the
// phase reserved, where the finish needs the key the client verified the
// body with; the history lookup stays at initial. Each binding is moved by
// the real routines. "Found" means a stored row was returned (A2).
func syncDFinishVerifierLeaves(f syncDBindingFixture, name string) bool {
	issuer := syncDVerifierJSON(syncDVerifierIssuer())
	switch name {
	case "IssueAtReserved":
		f.finishReady(nil, name)
		f.verifierExpect("issue", issuer, syncDVerifierFound, name+": the issuance lookup at reserved did not return the stored row")
	case "IssueAtReservedWithoutRow":
		in := f.reserveReady(nil, name)
		f.reserveAccepted(f.finishReserveArgs(in, syncDStgInput), name+": the reserve")
		f.verifierExpect("issue", issuer, syncDVerifierAbsent, name+": the issuance lookup at reserved without a row did not answer not found")
	case "IssueAtObserved":
		f.finishVerifier(name)
		f.stageReady(nil, name)
		f.verifierExpect("issue", issuer, syncDVerifierFound, name+": the issuance lookup at observed did not return the stored row")
	case "IssueAtStaged":
		f.finishVerifier(name)
		f.reserveReady(nil, name)
		f.verifierRefused("issue", issuer, "D0001", name+": the issuance lookup at staged was not refused D0001")
	case "IssueAtDone":
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		f.verifierRefused("issue", issuer, "D0001", name+": the issuance lookup at done was not refused D0001")
	case "HistoryAtReserved":
		f.finishReady(nil, name)
		f.verifierRefused("history", syncDVerifierJSON(syncDVerifierLocator()), "D0001", name+": the history lookup at reserved was not refused D0001")
	default:
		f.t.Fatal("unknown finish verifier leaf: " + name)
	}
	return true
}

const syncDFinishPrefixNames = `Members113 Members114 Members115 Members1 Members4096`

// syncDFinishPrefixCall is one call of sync_d_check_prefix
// (syncDRefusalCall).
type syncDFinishPrefixCall struct {
	stream  string
	ordinal int64
}

func (c syncDFinishPrefixCall) answer(f syncDBindingFixture) error {
	var prefix []byte
	return f.syncDCheckPrefixCall(c.stream, c.ordinal).Scan(&prefix)
}

// syncDFinishPrefixLeaves: OC7 (A114): a member is exactly 114 bytes
// (SPEC3:484). Each member has the zero link and the commitment of its own
// bytes, so only the length can refuse it.
func syncDFinishPrefixLeaves(f syncDBindingFixture, name string) bool {
	size := map[string]int{"Members113": 113, "Members114": 114, "Members115": 115, "Members1": 1, "Members4096": 4096}[name]
	syncDAssert(f.t, size != 0, "unknown finish prefix leaf: "+name)
	f.bind("inbound")
	members := make([]byte, size)
	members[0] = 1
	commitment := prefixCommit(f.account, "fixture-stream", 1, members)
	f.exec(name+": member seed failed", `INSERT INTO sync_publication_outbox
		(account_id,issuer_stream,through_ordinal,prefix_commitment,prefix_members) VALUES ($1,'fixture-stream',1,$2,$3)`,
		f.account, commitment, members)
	if size == 114 {
		f.syncDCheckPrefixExpect("fixture-stream", 1, commitment, name+": a member of 114 bytes did not return its commitment")
		return true
	}
	f.reserveRefused(syncDFinishPrefixCall{stream: "fixture-stream", ordinal: 1}, "D0002", syncDFinPrefix,
		name+": a member of another length was not refused")
	return true
}

const syncDFinishHelperNames = `QueryNeedsOneEmptyRow DescriptorIsTheMergedOne WireIsTheTriggers SignatureMeetsEveryRemoval
	ResultMeetsTheURLAlphabet SetAndDrop PlusIsUTC TreeIsACopy BodyIsTheCodecsMembers ObjectSetsAndDrops SetKeepsTheKeys LockFormIsTheCallersGrant CapsulePatchKeepsTheCase CountersBesideSeeEachChange
	LockCheckFailsAnotherForm RowBuildersWriteTheirBytes NestingsMeetTheServersLimit`

// syncDFinishSwap runs a statement of the leaf's choosing in place of the
// finish (its arguments dropped), so the row check of syncDFinishQuery can
// be shown on answers the routine never gives.
type syncDFinishSwap struct {
	tx        *sql.Tx
	statement string
}

func (s syncDFinishSwap) QueryContext(ctx context.Context, _ string, _ ...any) (*sql.Rows, error) {
	return s.tx.QueryContext(ctx, s.statement)
}

// syncDFinishHelperLeaves are the controls of the finish's own helpers.
func syncDFinishHelperLeaves(f syncDBindingFixture, name string) bool {
	ctx := context.Background()
	op, err := hex.DecodeString(syncDOp)
	syncDAssert(f.t, err == nil, name+": operation decode failed")
	switch name {
	case "QueryNeedsOneEmptyRow":
		// The void call's answer is one row with an empty value; any other
		// row set is an error, and so is a row that does not scan; a server
		// error before the first row or after it is returned as the server's
		// own (each statement in its own savepoint).
		for _, c := range []struct {
			statement, want string
		}{
			{"SELECT ''::text", "accepted"}, {"SELECT NULL::text", "accepted"}, {"SELECT 'x'::text", "unclassified"},
			{"SELECT ''::text FROM generate_series(1,2)", "unclassified"}, {"SELECT ''::text WHERE false", "unclassified"},
			{"SELECT ''::text, ''::text", "unclassified"}, {"SELECT ' '::text", "unclassified"},
			{"SELECT (1/(x-1))::text FROM generate_series(1,1) x", "22012"},
			{"SELECT CASE WHEN x = 1 THEN ''::text ELSE (1/(x-2))::text END FROM generate_series(1,2) x", "22012"},
		} {
			f.exec(name+": savepoint failed", "SAVEPOINT finish_row_check")
			err := syncDFinishQuery(ctx, syncDFinishSwap{tx: f.tx, statement: c.statement}, syncDFinishArgs{}, f.account)
			got, _ := syncDObserveError(err)
			if err == nil {
				got = "accepted"
			}
			syncDAssert(f.t, got == c.want, name+": the row check misjudged "+c.statement+" as "+got)
			f.exec(name+": rollback to savepoint failed", "ROLLBACK TO SAVEPOINT finish_row_check")
		}
	case "DescriptorIsTheMergedOne":
		// The descriptor computed here is the merged helper's layout
		// (prefixDescriptor) over SHA-256 of the wire: 114 bytes.
		previous, body := bytes.Repeat([]byte{0x5a}, 32), []byte(`{"x":1}`)
		wire := sha256.Sum256(syncDFinishWire(body, syncDFinishSignature))
		got := syncDFinishDescriptor(previous, op, syncDStgInput, body, syncDFinishSignature)
		syncDAssert(f.t, len(got) == 114 && bytes.Equal(got, prefixDescriptor(previous, op, syncDStgInput, wire[:], false)),
			name+": the descriptor is not the merged helper's")
	case "WireIsTheTriggers":
		// The wire computed here is the one the completion trigger rebuilds
		// from the stored body and signature (0004:705-709).
		body := []byte(`{"body":"x"}`)
		var wire []byte
		err := f.tx.QueryRowContext(ctx, `SELECT convert_to('{"body":', 'UTF8') || $1::bytea || convert_to(',"signature":"' ||
			rtrim(translate(encode($2::bytea, 'base64'), E'+/\n', '-_'), '=') || '"}', 'UTF8')`, body, syncDFinishSignature).Scan(&wire)
		syncDAssert(f.t, err == nil && bytes.Equal(wire, syncDFinishWire(body, syncDFinishSignature)), name+": the wire is not the trigger's")
	case "SignatureMeetsEveryRemoval":
		// The signature's PostgreSQL base64 holds every character the routine
		// and the trigger remove or translate; its text is pinned whole.
		var encoded string
		err := f.tx.QueryRowContext(ctx, "SELECT encode($1::bytea, 'base64')", syncDFinishSignature).Scan(&encoded)
		syncDAssert(f.t, err == nil && strings.Contains(encoded, "+") && strings.Contains(encoded, "/") && strings.Contains(encoded, "\n") &&
			strings.HasSuffix(encoded, "==") && encoded == strings.Repeat("++++////ABD7777///8AEPvvvv///wAQ", 2)+"++++////ABD7\n777///8AEA==", name+": the signature misses a removed character or is not the pinned one")
	case "ResultMeetsTheURLAlphabet":
		standard, url := base64.StdEncoding.EncodeToString(syncDFinishResult), syncDFinishB64(syncDFinishResult)
		syncDAssert(f.t, len(syncDFinishResult) == 32 && strings.Contains(standard, "+") && strings.Contains(standard, "/") &&
			strings.HasSuffix(standard, "=") && standard == strings.Repeat("++++////", 5)+"++8=" && len(url) == 43 && !strings.ContainsAny(url, "+/="),
			name+": the result does not meet the URL alphabet or is not the pinned one")
	case "SetAndDrop":
		m := map[string]any{"a": map[string]any{"b": 1.0}}
		syncDAssert(f.t, syncDFinishSet(m, "a.b", 2.0) && m["a"].(map[string]any)["b"] == 2.0, name+": a nested set failed")
		syncDAssert(f.t, !syncDFinishSet(m, "a.c", syncDFinishDrop{}) && !syncDFinishSet(m, "x.y", 1.0), name+": a missing member was reported")
		syncDAssert(f.t, syncDFinishSet(m, "a.b", syncDFinishDrop{}) && len(m["a"].(map[string]any)) == 0, name+": a drop failed")
	case "PlusIsUTC":
		syncDAssert(f.t, syncDFinishPlus("2026-02-20T12:00:00.000000Z", 888*time.Hour) == "2026-03-29T12:00:00.000000Z" &&
			syncDFinishPlus("2026-02-20T12:00:00", time.Hour) == "unparsed 2026-02-20T12:00:00", name+": the UTC arithmetic is wrong")
	case "TreeIsACopy":
		src := syncDOpenObject{"a": syncDOpenObject{"b": "c"}}
		tree := syncDFinishTree(src)
		tree["a"].(map[string]any)["b"] = "d"
		syncDAssert(f.t, src["a"].(syncDOpenObject)["b"] == "c" && syncDFinishTree(func() {}) == nil && string(syncDFinishJSON(func() {})) == "not json", name+": the tree is not a copy")
	case "BodyIsTheCodecsMembers":
		// The body's members are the codec's receipt (wire.go:731-745) and
		// its issuer's (wire.go:504-513), written out.
		in := newSyncDOpenInput(f.account, f.realm, f.agent, syncDOp, "inbound")
		body := f.finishBody(in, "1")
		var keys, issuer []string
		for k := range body {
			keys = append(keys, k)
		}
		for k := range body["issuer"].(map[string]any) {
			issuer = append(issuer, k)
		}
		slices.Sort(keys)
		slices.Sort(issuer)
		syncDAssert(f.t, strings.Join(keys, " ") == "acceptance_ordinal causal_result comparison_key_id input_commitment issuer reason receipt_version record_kind result_commitment status subject" &&
			strings.Join(issuer, " ") == "authority_epoch authority_stream incarnation issuer_id signing_key_id", name+": the body's members are not the codec's")
	case "ObjectSetsAndDrops":
		// syncDFinishObject sets a member of its own object (O or Y) and,
		// with syncDFinishDrop, removes one, each by its name as written;
		// the other object is unchanged.
		for _, outcome := range []bool{false, true} {
			a := syncDFinishArgs{original: syncDOpenObject{"K": "o", " X ": "o"}, outcome: syncDOpenObject{"K": "y", " X ": "y"}}
			syncDFinishObject("set", outcome, "K", "v", "", "").change(f, syncDOpenInput{}, &a, nil)
			syncDFinishObject("drop", outcome, " X ", syncDFinishDrop{}, "", "").change(f, syncDOpenInput{}, &a, nil)
			changed, kept := a.original.(syncDOpenObject), a.outcome.(syncDOpenObject)
			if outcome {
				changed, kept = kept, changed
			}
			_, dropped := changed[" X "]
			syncDAssert(f.t, len(changed) == 1 && changed["K"] == "v" && !dropped && len(kept) == 2 && kept["K"] == kept[" X "],
				name+": the object change is not the set and the drop of its own object")
		}
	case "SetKeepsTheKeys":
		// A member's name is used as written, to set it and to drop it: its
		// case and its edge spaces name another member.
		m := map[string]any{"A": map[string]any{" B ": 1.0, " b ": 1.0, "B": 1.0}, "a": map[string]any{" B ": 1.0}}
		inner := m["A"].(map[string]any)
		syncDAssert(f.t, syncDFinishSet(m, "A. B ", 2.0) && inner[" B "] == 2.0 && inner[" b "] == 1.0 && inner["B"] == 1.0 &&
			m["a"].(map[string]any)[" B "] == 1.0 && syncDFinishSet(m, "A. B ", syncDFinishDrop{}) && inner[" B "] == nil && len(inner) == 2, name+": a member was found by another name")
	case "LockFormIsTheCallersGrant":
		// The lock image's element: a granted lock of the caller; never its
		// own transaction ids, a NULL, a brace of the array's text or empty.
		for _, c := range []struct {
			lock string
			ok   bool
		}{
			{"relation/sync_receipts/RowExclusiveLock", true}, {"advisory/130983:1:2/ExclusiveLock", true},
			{"virtualxid/3/1/ExclusiveLock", false}, {"transactionid/700/ExclusiveLock", false}, {"NULL", false},
			{"{relation/sync_receipts/RowExclusiveLock", false}, {"relation/sync_receipts/RowExclusiveLock}", false}, {"", false},
		} {
			syncDAssert(f.t, syncDFinishLockForm.MatchString(c.lock) == c.ok, name+": the lock form misjudged "+c.lock)
		}
	case "CapsulePatchKeepsTheCase":
		// syncDFinishCapsule patches the stored capsule at the path as
		// written, and removes the member for an empty value.
		f.finishReady(nil, name)
		syncDFinishCapsule("patch", "reservation.Upper", `"x"`, "", "").change(f, syncDOpenInput{}, nil, nil)
		syncDFinishCapsule("drop", "reservation.stream", "", "", "").change(f, syncDOpenInput{}, nil, nil)
		res := string(f.capsule(name)["reservation"])
		syncDAssert(f.t, strings.Contains(res, `"Upper": "x"`) && !strings.Contains(res, `"upper"`) && !strings.Contains(res, `"stream"`),
			name+": the capsule patch is not the one written")
	case "CountersBesideSeeEachChange":
		// finishCountersBeside sees the rows finishCounterBeside planted, and
		// sees each of them changed, gone or joined by a member (each change
		// in its own savepoint, undone after it).
		peer := f.finishCounterBeside(11, name)
		syncDAssert(f.t, f.finishCountersBeside(peer, 11), name+": the planted rows were not seen as planted")
		for _, c := range []struct {
			statement, account string
		}{
			{`UPDATE sync_acceptance_counter SET last_accepted = 6 WHERE account_id = $1 AND issuer_stream = 'a-other-stream'`, f.account},
			{`DELETE FROM sync_acceptance_counter WHERE account_id = $1 AND issuer_stream = 'a-other-stream'`, f.account},
			{`UPDATE sync_acceptance_counter SET last_accepted = 12 WHERE account_id = $1 AND issuer_stream = 'z-other-stream'`, f.account},
			{`DELETE FROM sync_acceptance_counter WHERE account_id = $1 AND issuer_stream = 'z-other-stream'`, f.account},
			{`UPDATE sync_acceptance_counter SET last_accepted = 12 WHERE account_id = $1 AND issuer_stream = 'fixture-stream'`, peer},
			{`DELETE FROM sync_acceptance_counter WHERE account_id = $1 AND issuer_stream = 'fixture-stream'`, peer},
			{"", f.account},
		} {
			f.exec(name+": savepoint failed", "SAVEPOINT beside")
			if c.statement == "" {
				f.reserveMember("a-other-stream", 13, make([]byte, 32), name+": member 13")
			} else {
				f.exec(name+": change failed", c.statement, c.account)
			}
			syncDAssert(f.t, !f.finishCountersBeside(peer, 11), name+": a change of a planted row was not seen: "+c.statement)
			f.exec(name+": rollback failed", "ROLLBACK TO SAVEPOINT beside")
		}
		syncDAssert(f.t, f.finishCountersBeside(peer, 11), name+": the planted rows were not seen as planted after the changes were undone")
	case "LockCheckFailsAnotherForm":
		// The lock image's form check, driven itself with a record in place
		// of the test (as Helpers/RefusedFailsItsLeaf drives the refusal
		// wrapper): an image of the caller's granted locks records nothing,
		// and each element of another form records its own text, with the
		// image's site, in order; the image is returned as it was given. The
		// site begins and an element ends with a space: a trimmed text is
		// another text.
		var got []string
		g := f
		g.refusalLog = &got
		granted := []string{"relation/sync_receipts/RowExclusiveLock", "advisory/130983:1:2/ExclusiveLock"}
		back := g.finishLocksOfTheForm(granted, " Image")
		syncDAssert(f.t, len(got) == 0 && slices.Equal(back, granted), name+": the form check failed a granted lock of the caller or changed the image")
		other := []string{"relation/sync_receipts/RowExclusiveLock", "transactionid/700/ExclusiveLock", "", "NULL",
			"advisory/130983:1:2/ExclusiveLock ", "{relation/sync_receipts/RowExclusiveLock"}
		back = g.finishLocksOfTheForm(other, " Image")
		want := []string{" Image: the lock image holds transactionid/700/ExclusiveLock, not a granted lock of the caller",
			" Image: the lock image holds , not a granted lock of the caller", " Image: the lock image holds NULL, not a granted lock of the caller",
			" Image: the lock image holds advisory/130983:1:2/ExclusiveLock , not a granted lock of the caller",
			" Image: the lock image holds {relation/sync_receipts/RowExclusiveLock, not a granted lock of the caller"}
		syncDAssert(f.t, slices.Equal(got, want) && slices.Equal(back, other),
			name+": the form check did not fail exactly the locks of another form, each with its own text, or changed the image")
	case "RowBuildersWriteTheirBytes":
		// The rows whose bytes two clauses of the shape refuse with one text
		// carry the bytes they name (FIN2-F1): the bound rows pad the body or
		// the causal object with spaces to one byte past its bound, and the
		// raw rows of the body shape set the body or the causal object to
		// their own bytes, whichever clause refuses them.
		body, causal := []byte(`{"body":1}`), []byte(`{"causal":2}`)
		// The nesting rows (B3, A124): the whole value 31000 deep, or the
		// member "extra" at 31000 or 15000 added to the given object.
		nested := func(n int) string { return strings.Repeat("[", n) + strings.Repeat("]", n) }
		want := map[string][2][]byte{
			"BodyAboveBound":   {append(append([]byte{}, body...), bytes.Repeat([]byte(" "), 65427-len(body))...), causal},
			"CausalAboveBound": {body, append(append([]byte{}, causal...), bytes.Repeat([]byte(" "), 65537-len(causal))...)},
			"BodyNotUTF8":      {[]byte("\xff\xfe"), causal}, "BodyNotJSON": {[]byte("{"), causal}, "BodyScalar": {[]byte("1"), causal},
			"BodyArray": {[]byte("[]"), causal}, "BodyNulCharacter": {[]byte(`{"x":"\u0000"}`), causal},
			"CausalNotUTF8": {body, []byte("\xff\xfe")}, "CausalNotJSON": {body, []byte("{")}, "CausalArray": {body, []byte("[]")},
			"CausalScalar":                {body, []byte("1")},
			"BodyNestedPastLimit":         {[]byte(nested(31000)), causal},
			"CausalNestedPastLimit":       {body, []byte(nested(31000))},
			"BodyMemberNestedUnderLimit":  {[]byte(`{"body":1,"extra":` + nested(15000) + `}`), causal},
			"BodyMemberNestedPastLimit":   {[]byte(`{"body":1,"extra":` + nested(31000) + `}`), causal},
			"CausalMemberNestedPastLimit": {body, []byte(`{"causal":2,"extra":` + nested(31000) + `}`)},
		}
		seen := 0
		for _, c := range append(syncDFinishShapeCases(), syncDFinishBodyShapeCases()...) {
			w, ok := want[c.name]
			if !ok {
				continue
			}
			a := syncDFinishArgs{body: body, causal: causal}
			c.change(f, syncDOpenInput{}, &a, nil)
			gotBody, _ := a.body.([]byte)
			gotCausal, _ := a.causal.([]byte)
			syncDAssert(f.t, bytes.Equal(gotBody, w[0]) && bytes.Equal(gotCausal, w[1]), name+": the row "+c.name+" does not carry the bytes it names")
			seen++
		}
		syncDAssert(f.t, seen == len(want), name+": a bound or raw row of the shape tables is missing")
	case "NestingsMeetTheServersLimit":
		// B3's control (A124): on this server a bare parse of each value the
		// nesting rows send, built from a reserved binding's own default
		// bytes, raises 54001 (statement_too_complex) where the row is past
		// the limit and parses where it is under it, within the value's byte
		// bound; so the rows past the limit reach the parse block's new
		// condition. The server's stack limit is logged.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		var depth string
		syncDAssert(f.t, f.db.QueryRowContext(ctx, "SHOW max_stack_depth").Scan(&depth) == nil, name+": the server's max_stack_depth is unavailable")
		f.t.Logf("%s: the server's max_stack_depth is %s", name, depth)
		past := 0
		for _, n := range syncDFinishNestings() {
			raw, bound := a.body.([]byte), 65426
			if n.causal {
				raw, bound = a.causal.([]byte), 65536
			}
			value := n.build(raw)
			var parsed bool
			code, _ := syncDObserveError(f.db.QueryRowContext(ctx, "SELECT convert_from($1, 'UTF8')::jsonb IS NOT NULL", value).Scan(&parsed))
			if n.past {
				syncDAssert(f.t, len(value) <= bound && code == "54001", name+": the bare parse of "+n.name+" did not raise 54001 within its bound ("+code+")")
				past++
				continue
			}
			syncDAssert(f.t, len(value) <= bound && code == "unclassified" && parsed, name+": the bare parse of "+n.name+" did not parse ("+code+")")
		}
		syncDAssert(f.t, past == 4, name+": the nestings past the limit are not four")
	default:
		f.t.Fatal("unknown finish helper leaf: " + name)
	}
	return true
}
