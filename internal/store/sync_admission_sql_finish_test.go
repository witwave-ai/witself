package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Piece FIN2 of the FinishSQL cut: sync_d_finish of the class A over the
// binding that sync_d_reserve moved to reserved (SPEC3:708, matrix row 81),
// the first COMMIT of an applied operation. The role-free leaves of
// TestSyncDAdmissionSQL/Finish: what one call writes (the receipt, its
// outbox member, the acceptance counter and the capsule at done, each as a
// literal), its first COMMIT through the completion trigger with a peer
// account's rows identical, every refusal with its SQLSTATE and its exact
// message (through the reserve's wrappers, the statement a parameter), the
// trigger as the gatekeeper of every row and column its done branch reads,
// the two sessions, the verifier at reserved and the prefix helper's exact
// length. SQL authenticates nothing here (A2): no leaf is named or worded as
// if SQL verified a signature. Every leaf owns its fatal text (A34).

// The messages the routine raises; the denial and the shape are shared with
// the other entries (0004:177, :2537).
const (
	syncDFinDenied        = "sync admission denied"
	syncDFinIntegrity     = "sync admission binding integrity"
	syncDFinDisposition   = "sync admission capsule disposition corrupt"
	syncDFinNoBranch      = "sync admission denied: finish operation has no branch"
	syncDFinNoReuse       = "sync admission denied: finish reuse not installed"
	syncDFinNotOpened     = "sync admission denied: finish target not opened"
	syncDFinRepeated      = "sync admission finish repeated"
	syncDFinNotReserved   = "sync admission denied: finish phase not reserved"
	syncDFinReservation   = "sync admission capsule reservation corrupt"
	syncDFinNoRefusal     = "sync admission denied: finish refusal not installed"
	syncDFinShape         = "sync admission shape"
	syncDFinBodyShape     = "sync admission finish body shape"
	syncDFinStream        = "sync admission denied: finish stream not reserved"
	syncDFinOrdinal       = "sync admission denied: finish ordinal not reserved"
	syncDFinIssuer        = "sync admission denied: finish issuer not bound"
	syncDFinSettled       = "sync admission denied: finish settlement not reserved"
	syncDFinOriginal      = "sync admission denied: finish original not reserved"
	syncDFinInput         = "sync admission denied: finish input not reserved"
	syncDFinConflicting   = "sync admission denied: finish conflicting on ordinary"
	syncDFinOutcome       = "sync admission denied: finish outcome not reserved"
	syncDFinResult        = "sync admission denied: finish result not reserved"
	syncDFinCausal        = "sync admission denied: finish causal not reserved"
	syncDFinBody          = "sync admission denied: finish body not reserved"
	syncDFinNotExact      = "sync admission finish stage not exact"
	syncDFinContradiction = "sync admission finish stream contradiction"
	syncDFinPrefix        = "sync admission read contradiction"
	syncDFinCast          = "sync admission capsule cast failure"
)

// The default signature: 64 raw bytes whose base64 holds '+' and '/', two
// padding characters and, in PostgreSQL's encoding, a line feed after 76
// characters (all three removed by the routine and the trigger).
var syncDFinishSignature = bytes.Repeat([]byte{0xfb, 0xef, 0xbe, 0xff, 0xff, 0xff, 0x00, 0x10}, 8)

// syncDFinishResult is the result commitment the finish's reservations
// propose: 32 bytes whose standard base64 holds '+', '/' and one padding
// character, so the body's URL form differs from it in all three.
var syncDFinishResult = append(bytes.Repeat([]byte{0xfb, 0xef, 0xbe, 0xff, 0xff, 0xff}, 5), 0xfb, 0xef)

const syncDFinishStatement = `SELECT sync_d_finish($1,decode($2,'hex'),$3,$4,$5,$6,$7::jsonb,$8::jsonb,$9,$10,$11,$12,$13::timestamptz,$14,$15)::text`

// syncDFinishArgs are the arguments of one call. original and outcome are an
// object (marshalled), raw JSON text, or nil (SQL NULL); settled is a
// timestamptz text or nil.
type syncDFinishArgs struct {
	op                             string
	xid                            int64
	pid                            int
	realm, agent                   any
	original, outcome              any
	input, result, body, signature any
	settled                        any
	causal, conflicting            any
}

// answer makes one finish call (syncDRefusalCall).
func (a syncDFinishArgs) answer(f syncDBindingFixture) error { return f.finishRows(a) }

type syncDFinishQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// syncDFinishQuery makes the call and requires exactly the one empty row a
// void function returns.
func syncDFinishQuery(ctx context.Context, q syncDFinishQueryer, a syncDFinishArgs, account string) error {
	rows, err := q.QueryContext(ctx, syncDFinishStatement, account, a.op, a.xid, a.pid, a.realm, a.agent,
		syncDStageJSON(a.original), syncDStageJSON(a.outcome), a.input, a.result, a.body, a.signature, a.settled,
		a.causal, a.conflicting)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return err
		}
		return sql.ErrNoRows
	}
	var out sql.NullString
	if err := rows.Scan(&out); err != nil {
		return err
	}
	if rows.Next() {
		return errors.New("more than one finish row")
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if out.String != "" {
		return errors.New("the finish returned a value")
	}
	return nil
}

func (f syncDBindingFixture) finishRows(a syncDFinishArgs) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return syncDFinishQuery(ctx, f.tx, a, f.account)
}

// syncDFinishB64 is a commitment as the codec writes it in a body: unpadded
// URL base64 (internal/syncprotocol/wire.go:667-673).
func syncDFinishB64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

// syncDFinishJSON marshals a value of a leaf (map keys sorted, compact).
func syncDFinishJSON(v any) []byte {
	raw, err := json.Marshal(v)
	if err != nil {
		return []byte("not json")
	}
	return raw
}

// syncDFinishTree is a deep copy of a value as plain maps and slices, so a
// leaf can change one member of a nested object.
func syncDFinishTree(v any) map[string]any {
	var m map[string]any
	if json.Unmarshal(syncDFinishJSON(v), &m) != nil {
		return nil
	}
	return m
}

// syncDFinishDrop as a value removes the member.
type syncDFinishDrop struct{}

// syncDFinishSet sets (or with syncDFinishDrop removes) the member at a
// dotted path of a tree; it reports whether the parent object existed.
func syncDFinishSet(m map[string]any, path string, v any) bool {
	keys := strings.Split(path, ".")
	for _, k := range keys[:len(keys)-1] {
		next, ok := m[k].(map[string]any)
		if !ok {
			return false
		}
		m = next
	}
	last := keys[len(keys)-1]
	if _, drop := v.(syncDFinishDrop); drop {
		_, had := m[last]
		delete(m, last)
		return had
	}
	m[last] = v
	return true
}

// finishCausal is the applied causal object of the default stage (the
// codec's preference_revision, wire.go:602-604).
func (f syncDBindingFixture) finishCausal() map[string]any {
	return map[string]any{"kind": "preference_revision", "object_generation": hex.EncodeToString(syncDStgGeneration),
		"operation_id": syncDOp}
}

// finishBody is the receipt body of the leaf's binding as the codec's
// eleven members (wire.go:731-745), at the given ordinal.
func (f syncDBindingFixture) finishBody(in syncDOpenInput, ordinal string) map[string]any {
	return syncDFinishTree(map[string]any{
		"acceptance_ordinal": ordinal,
		"causal_result":      f.finishCausal(),
		"comparison_key_id":  syncDStgKey,
		"input_commitment":   syncDFinishB64(syncDStgInput),
		"issuer": map[string]any{
			"authority_epoch":  map[string]any{"epoch": in.issuer["issuer_lifecycle_epoch"], "scope": "account"},
			"authority_stream": in.issuer["authority_stream"],
			"incarnation": map[string]any{"lifecycle_epoch": in.issuer["issuer_lifecycle_epoch"],
				"restore_marker": in.issuer["issuer_restore_marker"]},
			"issuer_id": in.issuer["issuer_id"], "signing_key_id": in.issuer["signing_key_id"],
		},
		"reason": "applied", "receipt_version": 1, "record_kind": "operation_receipt",
		"result_commitment": syncDFinishB64(syncDFinishResult), "status": "accepted",
		"subject": in.expected["subject"],
	})
}

// finishArgs are the default arguments over the leaf's reservation, and the
// body as a tree the leaf may change (then marshalled into a.body).
func (f syncDBindingFixture) finishArgs(in syncDOpenInput, out syncDReserveOut) (syncDFinishArgs, map[string]any) {
	r := f.reserveArgs(in)
	ordinal := strconv.FormatInt(out.ordinal, 10)
	outcome := syncDOpenObject{"ordinal": ordinal, "status": "accepted", "reason": "applied"}
	for k, v := range in.issuer {
		outcome[k] = v
	}
	body := f.finishBody(in, ordinal)
	return syncDFinishArgs{op: syncDOp, xid: f.xid, pid: f.pid, realm: f.realm, agent: f.agent,
		original: r.original, outcome: outcome, input: syncDStgInput, result: syncDFinishResult,
		body: syncDFinishJSON(body), signature: syncDFinishSignature, settled: out.settled,
		causal: syncDFinishJSON(f.finishCausal())}, body
}

// finishVerifier stores the bound issuer's verifier row (the receipt's
// foreign key, 0001:112); no routine of the draft writes it.
func (f syncDBindingFixture) finishVerifier(site string) {
	f.t.Helper()
	f.verifierSeed(site+": verifier row seed failed", f.account, "fixture-issuer", syncDRsvStream, "fixture-key", syncDVerifierKey, false)
}

// finishReserveArgs are the reserve's default arguments with the finish's
// result commitment and the given first digest.
func (f syncDBindingFixture) finishReserveArgs(in syncDOpenInput, input []byte) syncDReserveArgs {
	a := f.reserveArgs(in)
	d := f.reserveDecision()
	d["result"] = hex.EncodeToString(syncDFinishResult)
	a.decision, a.input = d, input
	return a
}

// finishReady stores the verifier row, then opens, observes `absent`,
// stages and reserves the leaf's binding through the real routines, and
// requires the phase reserved.
func (f *syncDBindingFixture) finishReady(shape func(*syncDOpenInput), site string) (syncDOpenInput, syncDReserveOut) {
	f.t.Helper()
	return f.finishReadyWith(shape, syncDStgInput, site)
}

// finishReadyWith is finishReady with the first digest the stage writes and
// the reserve reserves.
func (f *syncDBindingFixture) finishReadyWith(shape func(*syncDOpenInput), input []byte, site string) (syncDOpenInput, syncDReserveOut) {
	f.t.Helper()
	f.finishVerifier(site)
	in := f.stageReady(shape, site)
	sa := f.stageArgs(in)
	sa.input = input
	f.stageAccepted(sa, site+": the stage before the finish")
	out := f.reserveAccepted(f.finishReserveArgs(in, input), site+": the reserve before the finish")
	syncDAssert(f.t, f.reservePhase(site) == "reserved", f.text(site+": the binding is not reserved before the finish"))
	return in, out
}

// finishAccepted calls the routine and requires it to return.
func (f syncDBindingFixture) finishAccepted(a syncDFinishArgs, fatal string) {
	f.t.Helper()
	err := f.finishRows(a)
	code, text := syncDObserveError(err)
	syncDAssert(f.t, err == nil, f.text(fatal+": the finish was not accepted ("+code+" "+text+")"))
}

// finishCapsuleSet sets one member at a path of the stored capsule
// (valueJSON) or, with an empty valueJSON, removes it.
func (f syncDBindingFixture) finishCapsuleSet(failure string, path []string, valueJSON string) {
	f.t.Helper()
	statement := `UPDATE sync_writer_capabilities SET manifest_version = jsonb_set(manifest_version::jsonb, $2::text[], $3::jsonb)::text
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`
	args := []any{f.account, "{" + strings.Join(path, ",") + "}", valueJSON}
	if valueJSON == "" {
		statement = `UPDATE sync_writer_capabilities SET manifest_version = (manifest_version::jsonb #- $2::text[])::text
			WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`
		args = args[:2]
	}
	f.exec(failure, statement, args...)
}

// syncDFinishWire is the signed wire of a body and a signature as the
// codec writes it (wire.go:814-817) and the routine rebuilds it.
func syncDFinishWire(body, signature []byte) []byte {
	wire := append([]byte(`{"body":`), body...)
	wire = append(wire, `,"signature":"`...)
	wire = append(wire, base64.RawURLEncoding.EncodeToString(signature)...)
	return append(wire, `"}`...)
}

// syncDFinishDescriptor is the 114-byte ordinary descriptor (SPEC3:484),
// computed here apart from the SQL.
func syncDFinishDescriptor(previous, op, input, body, signature []byte) []byte {
	wire := sha256.Sum256(syncDFinishWire(body, signature))
	out := append([]byte{1, 0}, previous...)
	out = append(out, op...)
	out = append(out, input...)
	return append(out, wire[:]...)
}

// syncDFinishReceiptQuery is one account's receipts with every column,
// ordered by the full primary key, the times as UTC text.
const syncDFinishReceiptQuery = `SELECT coalesce(jsonb_agg(to_jsonb(x) || jsonb_build_object(
	'settled_at', to_char(x.settled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
	'retain_until', to_char(x.retain_until AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'))
	ORDER BY x.account_id, x.operation_id), '[]')::text FROM sync_receipts x WHERE x.account_id = $1`

// finishReceiptWant is the receipt the default finish writes, every column
// a literal of the leaf (A69).
func (f syncDBindingFixture) finishReceiptWant(settled, retain string, ordinal int64, body []byte) string {
	row := map[string]any{"account_id": f.account, "operation_id": `\x` + syncDOp, "original_lifecycle_epoch": 0,
		"original_restore_marker": `\x` + syncDMarker, "original_capture_epoch": 1, "original_installation": "installation",
		"original_replica": "replica", "original_write_lineage": "lineage", "original_sequence": 8,
		"issuer_id": "fixture-issuer", "issuer_lifecycle_epoch": 0, "issuer_restore_marker": `\x` + syncDMarker,
		"authority_stream": syncDRsvStream, "issuer_authority_epoch": `{"epoch":"0","scope":"account"}`,
		"acceptance_ordinal": ordinal, "comparison_key_id": syncDStgKey, "input_commitment": `\x` + hex.EncodeToString(syncDStgInput),
		"result_commitment": `\x` + hex.EncodeToString(syncDFinishResult), "status": "accepted", "reason": "applied",
		"causal_result": `\x` + hex.EncodeToString(syncDFinishJSON(f.finishCausal())), "signing_key_id": "fixture-key",
		"canonical_body": `\x` + hex.EncodeToString(body), "signed_bytes": `\x` + hex.EncodeToString(syncDFinishSignature),
		"settled_at": settled, "retired_at": nil, "retain_until": retain}
	return string(syncDFinishJSON([]any{row}))
}

// finishReceipts is the account's receipts as text.
func (f syncDBindingFixture) finishReceipts(fatal string) string {
	f.t.Helper()
	var got string
	syncDAssert(f.t, f.tx.QueryRowContext(context.Background(), syncDFinishReceiptQuery, f.account).Scan(&got) == nil,
		f.text(fatal+": receipts unavailable"))
	return got
}

// syncDFinishPlus is a UTC text moved by a duration.
func syncDFinishPlus(at string, d time.Duration) string {
	t, err := time.Parse("2006-01-02T15:04:05.000000Z", at)
	if err != nil {
		return "unparsed " + at
	}
	return t.Add(d).UTC().Format("2006-01-02T15:04:05.000000Z")
}

// syncDFinishLeaf runs one leaf and records its path for the census.
type syncDFinishLeaf = func(*testing.T, string, func(*testing.T) bool)

// syncDFinishRunGroup runs one role-free group as the reserve's do: each
// leaf on its own connection and READ COMMITTED transaction, seeded, and
// rolled back unless the leaf commits.
func syncDFinishRunGroup(t *testing.T, db *sql.DB, leaf syncDFinishLeaf, group, names string,
	run func(syncDBindingFixture, string) bool) {
	t.Run(group, func(t *testing.T) {
		for _, name := range strings.Fields(names) {
			leaf(t, name, func(t *testing.T) bool {
				ctx := context.Background()
				account := "fixture.Finish." + group + "." + name
				conn, err := db.Conn(ctx)
				syncDAssert(t, err == nil, "finish leaf database connection unavailable")
				defer func() { _ = conn.Close() }()
				tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
				syncDAssert(t, err == nil, "finish leaf transaction did not begin")
				defer func() { _ = tx.Rollback() }()
				f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
				syncDSeed(t, tx, "finish leaf fixture", f.account, f.realm, f.agent, "")
				syncDAssert(t, run(f, name), "finish leaf "+name+" did not run its own entry")
				return true
			})
		}
	})
}

// syncDFinishParent runs TestSyncDAdmissionSQL/Finish.
func syncDFinishParent(t *testing.T) {
	db, schema := newSyncDAdmissionFixture(t)
	visited := map[string]bool{}
	leaf := func(t *testing.T, name string, run func(*testing.T) bool) {
		t.Run(name, func(t *testing.T) {
			syncDAssert(t, run(t), "finish leaf "+name+" did not reach its own entry")
			syncDAssert(t, !visited[t.Name()], "finish leaf visited more than once")
			visited[t.Name()] = true
		})
	}
	loadSyncDAdmissionDraft(t, db, schema, false)
	syncDFinishRunGroup(t, db, leaf, "Written", syncDFinishWrittenNames, syncDFinishWrittenLeaves)
	syncDFinishRunGroup(t, db, leaf, "Retain", syncDFinishRetainNames, syncDFinishRetainLeaves)
	syncDFinishTableGroup(t, db, leaf, "Rights", syncDFinishRightsCases())
	syncDFinishTableGroup(t, db, leaf, "Disposition", syncDFinishDispositionCases())
	syncDFinishTableGroup(t, db, leaf, "Target", syncDFinishTargetCases())
	syncDFinishRunGroup(t, db, leaf, "Phase", syncDFinishPhaseNames, syncDFinishPhaseLeaves)
	syncDFinishTableGroup(t, db, leaf, "Class", syncDFinishClassCases())
	syncDFinishTableGroup(t, db, leaf, "Reservation", syncDFinishReservationCases())
	syncDFinishTableGroup(t, db, leaf, "Shape", syncDFinishShapeCases())
	syncDFinishTableGroup(t, db, leaf, "BodyShape", syncDFinishBodyShapeCases())
	syncDFinishTableGroup(t, db, leaf, "Consistency", syncDFinishConsistencyCases())
	syncDFinishTableGroup(t, db, leaf, "Exact", syncDFinishExactCases())
	syncDFinishTableGroup(t, db, leaf, "Stream", syncDFinishStreamCases())
	syncDFinishRunGroup(t, db, leaf, "Commit", syncDFinishCommitNames, syncDFinishCommitLeaves)
	syncDFinishGateGroup(t, db, leaf, syncDFinishGateCases())
	syncDFinishSessionLeaves(t, db, leaf)
	syncDFinishRunGroup(t, db, leaf, "Verifier", syncDFinishVerifierNames, syncDFinishVerifierLeaves)
	syncDFinishRunGroup(t, db, leaf, "Prefix", syncDFinishPrefixNames, syncDFinishPrefixLeaves)
	syncDFinishRunGroup(t, db, leaf, "Helpers", syncDFinishHelperNames, syncDFinishHelperLeaves)
	var got []string
	for path := range visited {
		got = append(got, path)
	}
	slices.Sort(got)
	want := strings.Fields(syncDFinishPaths)
	slices.Sort(want)
	syncDAssert(t, slices.Equal(got, want), "finish leaf census mismatch")
}

// syncDFinishCase is one table leaf: rows seeded before the binding opens
// (or nil), the change of the default call (or of the stored rows and
// capsule) and the exact refusal, or "" for a call that must be accepted.
type syncDFinishCase struct {
	name           string
	seed           func(f syncDBindingFixture)
	change         func(f syncDBindingFixture, in syncDOpenInput, a *syncDFinishArgs, body map[string]any)
	state, message string
}

// syncDFinishTableGroup runs a table as one group; a case's change sees the
// default arguments and the body tree, and the body is marshalled again
// after it unless the change set a.body itself.
func syncDFinishTableGroup(t *testing.T, db *sql.DB, leaf syncDFinishLeaf, group string, cases []syncDFinishCase) {
	byName := map[string]syncDFinishCase{}
	var names []string
	for _, c := range cases {
		byName[c.name] = c
		names = append(names, c.name)
	}
	syncDFinishRunGroup(t, db, leaf, group, strings.Join(names, " "), func(f syncDBindingFixture, name string) bool {
		c, ok := byName[name]
		syncDAssert(f.t, ok && c.name == name, "finish table has no entry "+name)
		if c.seed != nil {
			c.seed(f)
		}
		in, out := f.finishReady(nil, name)
		a, body := f.finishArgs(in, out)
		before := string(a.body.([]byte))
		c.change(f, in, &a, body)
		if raw, ok := a.body.([]byte); ok && string(raw) == before {
			a.body = syncDFinishJSON(body)
		}
		if c.state == "" {
			f.finishAccepted(a, name)
			syncDAssert(f.t, f.reservePhase(name) == "done", name+": the accepted finish did not move the phase to done")
			return true
		}
		judged := f.finishTableRefused(a, c.state, c.message, name+": the finish was not refused "+c.state+" with its message")
		syncDAssert(f.t, f.reservePhase(name) == "reserved", name+": the refused finish moved the phase")
		return judged
	})
}

const syncDFinishWrittenNames = `Return Receipt Outbox CounterCreated CounterExtends Capsule Images ReuseAndSourceOff
	SettledOtherOffsetSameInstant SettledUTCInFarZone SettledIsTheReservedOne BodyAtBound CausalAtBound
	BodyCanonicalFormNotChecked CausalCanonicalFormNotChecked InputURLAlphabet WritesOwnRowOnly`

func syncDFinishWrittenLeaves(f syncDBindingFixture, name string) bool {
	ctx := context.Background()
	switch name {
	case "Return":
		// The finish returns nothing (void) and moves the phase to done.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		syncDAssert(f.t, f.reservePhase(name) == "done", name+": the finish did not move the phase to done")
	case "Receipt":
		// W1: the ordinary receipt, every column a literal; its settlement
		// the reserved one; retain_until the settlement plus 37 days (in UTC
		// the two floors are one instant).
		in, out := f.finishReady(nil, name)
		f.exec(name+": session zone failed", "SET LOCAL TimeZone = 'UTC'")
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		want := f.finishReceiptWant(out.settled, syncDFinishPlus(out.settled, 37*24*time.Hour), 1, a.body.([]byte))
		syncDAssert(f.t, syncDStageJSONEqual(f.finishReceipts(name), want), name+": the receipt is not exactly the literal")
	case "Outbox":
		// W2: the pending member at ordinal 1, its 114-byte descriptor and
		// its prefix computed here (the zero predecessor).
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		op, _ := hex.DecodeString(syncDOp)
		descriptor := syncDFinishDescriptor(make([]byte, 32), op, syncDStgInput, a.body.([]byte), syncDFinishSignature)
		commitment := prefixCommit(f.account, syncDRsvStream, 1, descriptor)
		var got string
		err := f.tx.QueryRowContext(ctx, `SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.issuer_stream, x.through_ordinal), '[]')::text
			FROM sync_publication_outbox x WHERE x.account_id=$1`, f.account).Scan(&got)
		want := fmt.Sprintf(`[{"account_id":%q,"issuer_stream":%q,"through_ordinal":1,"prefix_commitment":"\\x%s",
			"prefix_members":"\\x%s","operation_id":"\\x%s","proof_kind":"receipt","state":"pending","witness_proof_ref":null}]`,
			f.account, syncDRsvStream, hex.EncodeToString(commitment), hex.EncodeToString(descriptor), syncDOp)
		syncDAssert(f.t, err == nil && len(descriptor) == 114 && syncDStageJSONEqual(got, want), name+": the outbox member is not exactly the literal")
	case "CounterCreated":
		// W3: an absent counter is created at 1 ("Only finish can insert the
		// initial acceptance counter", SPEC3:613).
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		syncDAssert(f.t, f.reserveStreamImage(f.account, name+" before") == "[[], [], []]", name+": the stream held a row before the finish")
		f.finishAccepted(a, name)
		var got string
		err := f.tx.QueryRowContext(ctx, `SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.issuer_stream), '[]')::text
			FROM sync_acceptance_counter x WHERE x.account_id=$1`, f.account).Scan(&got)
		syncDAssert(f.t, err == nil && syncDStageJSONEqual(got, fmt.Sprintf(`[{"account_id":%q,"issuer_stream":%q,"last_accepted":1}]`, f.account, syncDRsvStream)),
			name+": the finish did not create the counter at 1")
	case "CounterExtends":
		// W3 over a counter at 11 and the linked members 1 to 11 (beside them the rows of N22's and W3's reverse census): the
		// counter moves by one to 12 (two digits), the member 12 links to the 11th, and the counters beside it hold.
		peer := f.finishCounterBeside(11, name)
		last := f.reserveChain(syncDRsvStream, 11, name)
		in, out := f.finishReady(nil, name)
		syncDAssert(f.t, out.ordinal == 12, name+": the reserve did not give ordinal 12")
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		op, _ := hex.DecodeString(syncDOp)
		descriptor := syncDFinishDescriptor(last, op, syncDStgInput, a.body.([]byte), syncDFinishSignature)
		var counter int64
		var members, commitment []byte
		err := f.tx.QueryRowContext(ctx, `SELECT n.last_accepted, p.prefix_members, p.prefix_commitment FROM sync_acceptance_counter n
			JOIN sync_publication_outbox p ON p.account_id = n.account_id AND p.issuer_stream = n.issuer_stream AND p.through_ordinal = 12
			WHERE n.account_id=$1 AND n.issuer_stream=$2`, f.account, syncDRsvStream).Scan(&counter, &members, &commitment)
		syncDAssert(f.t, err == nil && counter == 12 && bytes.Equal(members, descriptor) &&
			bytes.Equal(commitment, prefixCommit(f.account, syncDRsvStream, 12, descriptor)) && f.finishCountersBeside(peer, 11),
			name+": the counter did not move by one to 12 with member 12 linked to the 11th commitment, the others held")
	case "Capsule":
		// W4: reserved to done; every other member, the reservation among
		// them, is as before; the binding's row is not deleted.
		in, out := f.finishReady(nil, name)
		before := f.capsule(name + " before")
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		after := f.capsule(name + " after")
		for k, v := range before {
			if k == "phase" {
				continue
			}
			syncDAssert(f.t, string(after[k]) == string(v), name+": the finish changed the capsule member "+k)
		}
		syncDAssert(f.t, len(after) == len(before) && string(after["phase"]) == `"done"`, name+": the finish did not move the phase to done alone")
		f.controlCount(1, name+": the finish deleted the binding's row")
	case "Images":
		// The finish writes exactly the three stream rows: the account's
		// eight stage relations are identical before and after, the stream
		// relations hold one row each, and a peer account planted beside it
		// with rows of every relation and a counter and a member on the same
		// stream is identical before and after.
		peer := f.stagePeer(name)
		pf := syncDBindingFixture{t: f.t, tx: f.tx, account: peer, site: "peer"}
		pf.reserveCounter(syncDRsvStream, 1, name+": peer")
		pf.reserveChain(syncDRsvStream, 1, name+": peer")
		peerBefore := f.reserveImage(peer, name+" peer before")
		in, out := f.finishReady(nil, name)
		stageBefore := syncDStageImageText(f.stageImage(f.account, name+" before"))
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		syncDAssert(f.t, syncDStageImageText(f.stageImage(f.account, name+" after")) == stageBefore, name+": the finish wrote one of the stage's rows")
		var counters, members, receipts int
		err := f.tx.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1),
			(SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1), (SELECT count(*) FROM sync_receipts WHERE account_id=$1)`,
			f.account).Scan(&counters, &members, &receipts)
		syncDAssert(f.t, err == nil && counters == 1 && members == 1 && receipts == 1, name+": the finish did not write exactly one row of each stream relation")
		syncDAssert(f.t, f.reserveImage(peer, name+" peer after") == peerBefore, name+": the finish changed the peer account's rows")
	case "ReuseAndSourceOff":
		// The rights the ordinary class does not use do not gate it.
		in, out := f.finishReady(nil, name)
		f.capability("preferences.d.reuse")
		f.capability("preferences.d.source")
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name+": the finish without the rights reuse and source")
	case "SettledOtherOffsetSameInstant":
		// N16 compares instants: the reserved instant written in another
		// offset is the same settlement.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		at, err := time.Parse("2006-01-02T15:04:05.000000Z", out.settled)
		syncDAssert(f.t, err == nil, name+": the reserved settlement did not parse")
		a.settled = at.In(time.FixedZone("", 5*3600+45*60)).Format("2006-01-02T15:04:05.000000-07:00")
		f.finishAccepted(a, name+": the reserved instant in another offset")
	case "SettledUTCInFarZone":
		// The stored settlement is the reserved instant whatever the
		// session's zone (A115 B5).
		in, out := f.finishReady(nil, name)
		f.exec(name+": session zone failed", "SET LOCAL TimeZone = 'Asia/Kathmandu'")
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		var stored string
		err := f.tx.QueryRowContext(ctx, `SELECT to_char(settled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM sync_receipts WHERE account_id=$1`,
			f.account).Scan(&stored)
		syncDAssert(f.t, err == nil && stored == out.settled, name+": the stored settlement is not the reserved instant")
	case "SettledIsTheReservedOne":
		// M93's sense: the receipt's settlement is the reserved one, never
		// the clock at the finish; a statement waits before it calls.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		_, err := f.tx.ExecContext(ctx, "SELECT pg_sleep(0.05)")
		syncDAssert(f.t, err == nil, name+": the wait failed")
		f.finishAccepted(a, name)
		var stored string
		var later bool
		err = f.tx.QueryRowContext(ctx, `SELECT to_char(settled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), clock_timestamp() > settled_at + interval '50 milliseconds'
			FROM sync_receipts WHERE account_id=$1`, f.account).Scan(&stored, &later)
		syncDAssert(f.t, err == nil && stored == out.settled && later, name+": the stored settlement is not the reserved one before the wait")
	case "BodyAtBound":
		// N11's bound: a body of exactly 65426 bytes (the codec's wire budget
		// less the wrapper) is admitted; here the default body padded with
		// white space, which SQL does not judge (the codec does).
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		raw := a.body.([]byte)
		a.body = append(raw, bytes.Repeat([]byte(" "), 65426-len(raw))...)
		syncDAssert(f.t, len(a.body.([]byte)) == 65426, name+": the body is not at the bound")
		f.finishAccepted(a, name+": the body at the bound")
	case "CausalAtBound":
		// N11's bound for the causal bytes: 65536 admitted.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		raw := a.causal.([]byte)
		a.causal = append(raw, bytes.Repeat([]byte(" "), 65536-len(raw))...)
		syncDAssert(f.t, len(a.causal.([]byte)) == 65536, name+": the causal bytes are not at the bound")
		f.finishAccepted(a, name+": the causal bytes at the bound")
	case "BodyCanonicalFormNotChecked":
		// The limit stated (A2): SQL compares the parsed body's values, not
		// its canonical bytes. A body with its members in another order and
		// white space is admitted by SQL; the codec refuses it (ParseSignedReceipt).
		in, out := f.finishReady(nil, name)
		a, body := f.finishArgs(in, out)
		var spaced bytes.Buffer
		syncDAssert(f.t, json.Indent(&spaced, syncDFinishJSON(body), "", "  ") == nil, name+": the body did not indent")
		a.body = spaced.Bytes()
		f.finishAccepted(a, name+": a body in another layout")
	case "CausalCanonicalFormNotChecked":
		// The same limit for the causal bytes (OC-F4; the canonical form is
		// the codec's): SQL compares the parsed causal object with the
		// decision's, so causal bytes with their members in another order,
		// on lines of their own, are admitted and stored as sent.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		causal := []byte("{\n  \"operation_id\": \"" + syncDOp + "\",\n  \"object_generation\": \"" +
			hex.EncodeToString(syncDStgGeneration) + "\",\n  \"kind\": \"preference_revision\"\n}")
		syncDAssert(f.t, !bytes.Equal(causal, a.causal.([]byte)) && bytes.Contains(causal, []byte("\n")), name+": the causal bytes are in the canonical form")
		a.causal = causal
		f.finishAccepted(a, name+": causal bytes in another layout")
		var stored []byte
		err := f.tx.QueryRowContext(ctx, "SELECT causal_result FROM sync_receipts WHERE account_id=$1", f.account).Scan(&stored)
		syncDAssert(f.t, err == nil && bytes.Equal(stored, causal), name+": the receipt does not hold the causal bytes as sent")
	case "InputURLAlphabet":
		// The first digest staged and reserved here has '+' and '/' in its
		// standard base64; the body carries its URL form (N20), and the
		// receipt and the member hold the raw digest.
		input := append([]byte{}, syncDFinishResult...)
		in, out := f.finishReadyWith(nil, input, name)
		a, body := f.finishArgs(in, out)
		a.input = input
		body["input_commitment"] = syncDFinishB64(input)
		a.body = syncDFinishJSON(body)
		standard := base64.StdEncoding.EncodeToString(input)
		syncDAssert(f.t, strings.ContainsAny(standard, "+/") && syncDFinishB64(input) != strings.TrimRight(standard, "="),
			name+": the digest does not meet the URL alphabet")
		f.finishAccepted(a, name)
		var stored []byte
		err := f.tx.QueryRowContext(ctx, "SELECT input_commitment FROM sync_receipts WHERE account_id=$1", f.account).Scan(&stored)
		syncDAssert(f.t, err == nil && bytes.Equal(stored, input), name+": the receipt does not hold the raw digest")
	case "WritesOwnRowOnly":
		// W4 writes the binding's own row only (B1, A124): after the reserve
		// three sibling rows at reserved, not enabled and unrevoked, each
		// differing from the binding's in one key of W4's filter: a peer
		// account's under the same principal and capability, another
		// principal's, and another capability of this account and principal.
		// Each is byte-identical after the accepted finish. The decoys go
		// before any helper that reads the open capabilities.
		in, out := f.finishReady(nil, name)
		peer := f.peer(name + " peer")
		f.exec(name+": sibling rows insert failed", `INSERT INTO sync_writer_capabilities
			(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			VALUES ($1,session_user,$3,'{"phase":"reserved"}',0,false,1),
			       ($2,'unrelated-login',$3,'{"phase":"reserved"}',0,false,1),
			       ($2,session_user,$3 || '0','{"phase":"reserved"}',0,false,1)`, peer.account, f.account, f.marker())
		const siblings = `SELECT count(*) FILTER (WHERE x.manifest_version = '{"phase":"reserved"}' AND NOT x.enabled AND x.revoked_generation = 0),
			coalesce(jsonb_agg(to_jsonb(x) ORDER BY x.account_id, x.principal, x.capability), '[]')::text
			FROM sync_writer_capabilities x WHERE x.account_id IN ($1, $2) AND x.capability LIKE '$d/open/%'
			AND (x.account_id, x.principal, x.capability) <> ($2, session_user::text, $3)`
		var planted int
		var before string
		err := f.tx.QueryRowContext(ctx, siblings, peer.account, f.account, f.marker()).Scan(&planted, &before)
		syncDAssert(f.t, err == nil && planted == 3, name+": the three sibling rows are not planted at reserved")
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		var still int
		var after string
		err = f.tx.QueryRowContext(ctx, siblings, peer.account, f.account, f.marker()).Scan(&still, &after)
		syncDAssert(f.t, err == nil && still == 3 && after == before, name+": the finish wrote a sibling binding row")
		f.exec(name+": decoy removal failed", `DELETE FROM sync_writer_capabilities WHERE account_id IN ($1, $2)
			AND capability LIKE '$d/open/%' AND (account_id, principal, capability) <> ($2, session_user::text, $3)`, peer.account, f.account, f.marker())
		syncDAssert(f.t, f.reservePhase(name) == "done", name+": the finish did not move its own binding to done")
	default:
		f.t.Fatal("unknown finish written leaf: " + name)
	}
	return true
}

const syncDFinishRetainNames = `UTCBothFloorsOneInstant SpringForwardElapsedFloorWins FallBackCalendarFloorWins`

// syncDFinishRetainLeaves: retain_until = greatest(settlement + 37 days,
// settlement + 888 hours) (SPEC3:480), computed in the session's time zone,
// where the receipts' CHECK (0001:116) is evaluated too. The reservation's
// settlement is set to an instant whose next 37 days hold a DST change of
// America/New_York (a well-formed reservation the reserve writes at that
// instant); the finish is given that settlement.
func syncDFinishRetainLeaves(f syncDBindingFixture, name string) bool {
	ctx := context.Background()
	settled, zone, elapsed := map[string]string{
		"UTCBothFloorsOneInstant":       "2026-02-20T12:00:00.000000Z",
		"SpringForwardElapsedFloorWins": "2026-02-20T12:00:00.000000Z",
		"FallBackCalendarFloorWins":     "2026-10-10T12:00:00.000000Z",
	}[name], map[string]string{
		"UTCBothFloorsOneInstant":       "UTC",
		"SpringForwardElapsedFloorWins": "America/New_York",
		"FallBackCalendarFloorWins":     "America/New_York",
	}[name], map[string]time.Duration{
		// In UTC 37 days are 888 hours; across New York's spring change
		// (2026-03-08) they are 887, so the elapsed floor of 888 wins;
		// across its autumn change (2026-11-01) they are 889, and the
		// calendar floor wins. A routine with only the calendar arm stores
		// 887 hours in the spring; one with only the elapsed arm stores 888
		// in the autumn, which the receipts' CHECK refuses (23514).
		"UTCBothFloorsOneInstant":       888 * time.Hour,
		"SpringForwardElapsedFloorWins": 888 * time.Hour,
		"FallBackCalendarFloorWins":     889 * time.Hour,
	}[name]
	syncDAssert(f.t, settled != "" && zone != "" && elapsed != 0, "unknown finish retain leaf: "+name)
	in, out := f.finishReady(nil, name)
	f.finishCapsuleSet(name+": settlement patch failed", []string{"reservation", "settled_at"}, `"`+settled+`"`)
	f.exec(name+": session zone failed", "SET LOCAL TimeZone = '"+zone+"'")
	var calendar string
	err := f.tx.QueryRowContext(ctx, `SELECT to_char(($1::timestamptz + interval '37 days') AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`,
		settled).Scan(&calendar)
	syncDAssert(f.t, err == nil, name+": the calendar floor is unavailable")
	a, _ := f.finishArgs(in, out)
	a.settled = settled
	f.finishAccepted(a, name)
	var stored string
	err = f.tx.QueryRowContext(ctx, `SELECT to_char(retain_until AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM sync_receipts WHERE account_id=$1`,
		f.account).Scan(&stored)
	syncDAssert(f.t, err == nil && stored == syncDFinishPlus(settled, elapsed), name+": retain_until is not the greater floor")
	wantCalendar := map[string]time.Duration{"UTCBothFloorsOneInstant": 888 * time.Hour, "SpringForwardElapsedFloorWins": 887 * time.Hour,
		"FallBackCalendarFloorWins": 889 * time.Hour}[name]
	syncDAssert(f.t, calendar == syncDFinishPlus(settled, wantCalendar), name+": the session's calendar floor is not the one the leaf states")
	return true
}

const syncDFinishCommitNames = `FirstCommit LaterTransactionReadsIt SecondOperationLinks FinishThenRollback
	RefusedFinishThenCommit ConstraintsImmediate ReservedWithoutFinish`

// syncDFinishCommitLeaves: the first COMMIT of an applied operation, the
// completion trigger's done branch satisfied (0004:632-729).
func syncDFinishCommitLeaves(f syncDBindingFixture, name string) bool {
	ctx := context.Background()
	switch name {
	case "FirstCommit":
		// open → observe → stage → reserve → finish → COMMIT. After the
		// commit a separate backend reads the account's eleven relations,
		// ordered by their full primary keys, as they were before the commit
		// inside the transaction; the binding's row is gone; a peer account
		// with a counter and a member on the same stream, planted beside it,
		// is identical before and after. (The Images leaf's peer holds a
		// terminal operation without its receipt, which no COMMIT admits.)
		pf := f.peer(name + ": peer seed")
		peer := pf.account
		pf.reserveCounter(syncDRsvStream, 1, name+": peer")
		pf.reserveChain(syncDRsvStream, 1, name+": peer")
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		inside := f.reserveImage(f.account, name+" inside")
		peerInside := f.reserveImage(peer, name+" peer inside")
		syncDAssert(f.t, f.tx.Commit() == nil, name+": the finished binding did not commit")
		reader, err := f.db.BeginTx(ctx, nil)
		syncDAssert(f.t, err == nil, name+": the reader did not begin")
		defer func() { _ = reader.Rollback() }()
		r := syncDBindingFixture{t: f.t, tx: reader, account: f.account, site: "reader"}
		syncDAssert(f.t, r.reserveImage(f.account, name+" committed") == inside, name+": the committed rows are not the finished ones")
		syncDAssert(f.t, r.reserveImage(peer, name+" peer committed") == peerInside, name+": the commit changed the peer account's rows")
		var controls, receipts int
		err = reader.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'),
			(SELECT count(*) FROM sync_receipts WHERE account_id=$1 AND operation_id=decode($2,'hex'))`, f.account, syncDOp).Scan(&controls, &receipts)
		syncDAssert(f.t, err == nil && controls == 0 && receipts == 1, name+": the commit kept the binding's row or lost the receipt")
	case "LaterTransactionReadsIt":
		// After the commit the operation is terminal for the entries: a
		// second open of it answers terminal with the retained origin, and
		// the ordinary read returns the committed body and signature at
		// ordinal 1 with its settlement.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		syncDAssert(f.t, f.tx.Commit() == nil, name+": the finished binding did not commit")
		conn, err := f.db.Conn(ctx)
		syncDAssert(f.t, err == nil, name+": second connection unavailable")
		defer func() { _ = conn.Close() }()
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
		syncDAssert(f.t, err == nil, name+": the second transaction did not begin")
		defer func() { _ = tx.Rollback() }()
		g := syncDBindingFixture{t: f.t, tx: tx, db: f.db, account: f.account, realm: f.realm, agent: f.agent, site: "later"}
		again := g.openInput("inbound")
		again.sequence(syncDObserve2Sequence)
		syncDStageOpening(nil)(&again)
		got := g.openAccepted(again, name+": the second open")
		syncDAssert(f.t, got.disposition == "terminal" && got.original.Valid, name+": the second open did not answer terminal with the retained origin")
		var body, signature []byte
		var ordinal int64
		var settled string
		err = tx.QueryRowContext(ctx, `SELECT body, signature, ordinal, to_char(settled_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
			FROM sync_d_read($1,decode($2,'hex'),$3,$4,NULL) WHERE found`, f.account, syncDOp, got.xid, got.pid).Scan(&body, &signature, &ordinal, &settled)
		syncDAssert(f.t, err == nil && bytes.Equal(body, a.body.([]byte)) && bytes.Equal(signature, syncDFinishSignature) &&
			ordinal == 1 && settled == out.settled, name+": the read did not return the committed receipt")
	case "SecondOperationLinks":
		// A second operation on the same stream (another agent of the same
		// account, another origin sequence) committed after the first: the
		// counter at 2 and member 2 linked to member 1's commitment.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		syncDAssert(f.t, f.tx.Commit() == nil, name+": the first operation did not commit")
		var first []byte
		err := f.db.QueryRowContext(ctx, `SELECT prefix_commitment FROM sync_publication_outbox WHERE account_id=$1 AND issuer_stream=$2 AND through_ordinal=1`,
			f.account, syncDRsvStream).Scan(&first)
		syncDAssert(f.t, err == nil && len(first) == 32, name+": the first member is unavailable")
		g, second := syncDFinishSecondCaller(ctx, f, name)
		r := g.reserveAccepted(g.reserveArgsFor(second), name+": the second reserve")
		syncDAssert(f.t, r.ordinal == 2 && r.previous == hex.EncodeToString(first), name+": the second reserve is not ordinal 2 over member 1")
		b, _ := g.finishArgsFor(second, r)
		g.finishAccepted(b, name+": the second finish")
		syncDAssert(f.t, g.tx.Commit() == nil, name+": the second operation did not commit")
		var counter int64
		var members []byte
		err = f.db.QueryRowContext(ctx, `SELECT n.last_accepted, p.prefix_members FROM sync_acceptance_counter n JOIN sync_publication_outbox p
			ON p.account_id=n.account_id AND p.issuer_stream=n.issuer_stream AND p.through_ordinal=2 WHERE n.account_id=$1`, f.account).Scan(&counter, &members)
		syncDAssert(f.t, err == nil && counter == 2 && len(members) == 114 && bytes.Equal(members[2:34], first),
			name+": the second commit did not leave the counter at 2 with member 2 linked to member 1")
		// The second operation is its own (FIN2-F1): staged at its own origin
		// sequence with its own envelope, which no other read of this leaf sees.
		var sequence string
		var payload []byte
		err = f.db.QueryRowContext(ctx, `SELECT o.original_sequence::text, p.canonical_semantic_envelope FROM sync_operations o
			JOIN sync_operation_payloads p ON p.account_id=o.account_id AND p.operation_id=o.operation_id
			WHERE o.account_id=$1 AND o.operation_id=decode($2,'hex')`, f.account, syncDFinishSecondOp).Scan(&sequence, &payload)
		syncDAssert(f.t, err == nil && sequence == syncDFinishSecondSequence &&
			string(payload) == strings.ReplaceAll(syncDStgEnvelope, syncDOp, syncDFinishSecondOp),
			name+": the second operation was not staged with its own origin sequence and envelope")
	case "FinishThenRollback":
		// A finish and then ROLLBACK: a separate backend finds none of the
		// account's rows of the eleven relations and no binding.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		syncDAssert(f.t, f.tx.Rollback() == nil, name+": the rollback failed")
		var rows int
		err := f.db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM sync_receipts WHERE account_id=$1) + (SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1)
			+ (SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1) + (SELECT count(*) FROM sync_operations WHERE account_id=$1)
			+ (SELECT count(*) FROM accounts WHERE id=$1) + (SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1)`, f.account).Scan(&rows)
		syncDAssert(f.t, err == nil && rows == 0, name+": a row of the rolled-back finish remains")
	case "RefusedFinishThenCommit":
		// A refused finish leaves the binding reserved, and the commit is
		// still refused by the completion trigger.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		a.input = bytes.Repeat([]byte{0x01}, 32)
		f.reserveRefused(a, "D0001", syncDFinInput, name+": the finish with another input was not refused")
		code, text := syncDObserveError(f.tx.Commit())
		syncDAssert(f.t, code == "D0003" && text == syncDObsIncomplete, name+": the reserved binding committed after a refused finish")
	case "ConstraintsImmediate":
		// The deferred checks forced at once after the finish pass, the
		// binding's row is removed, and the commit succeeds.
		in, out := f.finishReady(nil, name)
		a, _ := f.finishArgs(in, out)
		f.finishAccepted(a, name)
		_, err := f.tx.ExecContext(ctx, "SET CONSTRAINTS ALL IMMEDIATE")
		syncDAssert(f.t, err == nil, name+": the deferred checks refused the finished binding")
		f.controlCount(0, name+": the completion trigger did not remove the finished binding")
		syncDAssert(f.t, f.tx.Commit() == nil, name+": the finished binding did not commit after the forced checks")
	case "ReservedWithoutFinish":
		// M73's and M102's witness: the reserve wrote no counter, member or
		// receipt of the account, inside its own transaction; a reserved
		// binding is no read-only binding, so its COMMIT is refused; and a
		// separate backend then finds none either.
		f.finishReady(nil, name)
		const streamRows = `SELECT (SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1)
			+ (SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1) + (SELECT count(*) FROM sync_receipts WHERE account_id=$1)`
		var rows int
		err := f.tx.QueryRowContext(ctx, streamRows, f.account).Scan(&rows)
		syncDAssert(f.t, err == nil && rows == 0, name+": the reserve wrote a stream row")
		code, text := syncDObserveError(f.tx.Commit())
		syncDAssert(f.t, code == "D0003" && text == syncDObsIncomplete, name+": the reserved binding committed without its finish")
		err = f.db.QueryRowContext(ctx, streamRows, f.account).Scan(&rows)
		syncDAssert(f.t, err == nil && rows == 0, name+": a stream row of the refused commit remains")
	default:
		f.t.Fatal("unknown finish commit leaf: " + name)
	}
	return true
}

// syncDFinishSecondAgent and syncDFinishSecondOp are the second operation's
// target and identifier; its origin sequence is another one.
const (
	syncDFinishSecondOp       = "20202020202020202020202020202020"
	syncDFinishSecondSequence = "77"
)

// syncDFinishSecondCaller opens, observes and stages a second operation of
// the account on another agent of its realm, on its own connection. The
// connection's close and its transaction's rollback are the leaf's cleanups,
// registered as each is taken: they run on every exit of the leaf, a failure
// inside this helper included, so a failed leaf leaves no open transaction
// behind it (FIN2-F1, as syncDFinishSecondAgent defers its own rollback).
func syncDFinishSecondCaller(ctx context.Context, f syncDBindingFixture, site string) (syncDBindingFixture, syncDOpenInput) {
	f.t.Helper()
	agent := syncDFinishSecondAgent(ctx, f.t, f.db, f.account, site)
	conn, err := f.db.Conn(ctx)
	syncDAssert(f.t, err == nil, site+": second connection unavailable")
	f.t.Cleanup(func() { _ = conn.Close() })
	tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	syncDAssert(f.t, err == nil, site+": second transaction did not begin")
	f.t.Cleanup(func() { _ = tx.Rollback() })
	g := syncDBindingFixture{t: f.t, tx: tx, db: f.db, account: f.account, realm: f.realm, agent: agent, site: "second"}
	in := syncDFinishSecondInput(f.account, f.realm, agent)
	got := g.openAccepted(in, site+": the second open")
	g.xid, g.pid = got.xid, got.pid
	g.finishSecondStage(in, site)
	return g, in
}

// syncDFinishSecondAgent commits a second agent of the account's realm; the
// owner turns the account's original right off around the write (the
// writer guard admits a write of an account without an enabled right).
func syncDFinishSecondAgent(ctx context.Context, t *testing.T, db *sql.DB, account, site string) string {
	t.Helper()
	agent := account + ".agent2"
	tx, err := db.BeginTx(ctx, nil)
	syncDAssert(t, err == nil, site+": second agent transaction did not begin")
	defer func() { _ = tx.Rollback() }()
	syncDExec(t, tx, site+": second agent original right off failed",
		"UPDATE sync_writer_capabilities SET enabled=false WHERE account_id=$1 AND capability='preferences.put'", account)
	syncDExec(t, tx, site+": second agent seed failed", "INSERT INTO agents (id,realm_id,name) VALUES ($1,$2,$1)", agent, account+".realm")
	syncDExec(t, tx, site+": second agent original right on failed",
		"UPDATE sync_writer_capabilities SET enabled=true WHERE account_id=$1 AND capability='preferences.put'", account)
	syncDAssert(t, tx.Commit() == nil, site+": second agent commit failed")
	return agent
}

// syncDFinishSecondInput is the second operation's opening: another agent
// of the account's realm, another origin sequence.
func syncDFinishSecondInput(account, realm, agent string) syncDOpenInput {
	in := newSyncDOpenInput(account, realm, agent, syncDFinishSecondOp, "inbound")
	in.sequence(syncDFinishSecondSequence)
	syncDStageOpening(nil)(&in)
	return in
}

// finishSecondStage observes the opened second operation `absent` and
// stages it.
func (f syncDBindingFixture) finishSecondStage(in syncDOpenInput, site string) {
	f.t.Helper()
	f.observeAnswerFor(in.op, "absent", site+": the second observation")
	sa := f.stageArgs(in)
	sa.op = in.op
	sa.envlpe = []byte(strings.ReplaceAll(syncDStgEnvelope, syncDOp, in.op))
	f.stageAccepted(sa, site+": the second stage")
}

// observeAnswerFor observes an operation other than the default one.
func (f syncDBindingFixture) observeAnswerFor(op, status, fatal string) {
	f.t.Helper()
	var observed string
	var priorID, priorEnvelope []byte
	err := f.tx.QueryRowContext(context.Background(), "SELECT observed, prior_id, prior_envelope FROM sync_d_observe($1,decode($2,'hex'),$3,$4,$5,$6,'ordinary')",
		f.account, op, f.xid, f.pid, f.realm, f.agent).Scan(&observed, &priorID, &priorEnvelope)
	syncDAssert(f.t, err == nil && observed == status, f.text(fatal+": not answered "+status))
}

// reserveArgsFor and finishArgsFor are the default arguments of the second
// operation.
func (f syncDBindingFixture) reserveArgsFor(in syncDOpenInput) syncDReserveArgs {
	a := f.finishReserveArgs(in, syncDStgInput)
	a.op = in.op
	a.decision.(syncDOpenObject)["causal"].(syncDOpenObject)["operation_id"] = in.op
	return a
}

func (f syncDBindingFixture) finishArgsFor(in syncDOpenInput, out syncDReserveOut) (syncDFinishArgs, map[string]any) {
	a, body := f.finishArgs(in, out)
	a.op = in.op
	causal := f.finishCausal()
	causal["operation_id"] = in.op
	a.causal = syncDFinishJSON(causal)
	body["causal_result"] = causal
	a.body = syncDFinishJSON(body)
	return a, body
}

// syncDFinishPaths is every leaf of TestSyncDAdmissionSQL/Finish, written
// out: a leaf that stops running, or one added without its path, is a
// census mismatch.
const syncDFinishPaths = `
TestSyncDAdmissionSQL/Finish/Written/Return
TestSyncDAdmissionSQL/Finish/Written/Receipt
TestSyncDAdmissionSQL/Finish/Written/Outbox
TestSyncDAdmissionSQL/Finish/Written/CounterCreated
TestSyncDAdmissionSQL/Finish/Written/CounterExtends
TestSyncDAdmissionSQL/Finish/Written/Capsule
TestSyncDAdmissionSQL/Finish/Written/Images
TestSyncDAdmissionSQL/Finish/Written/ReuseAndSourceOff
TestSyncDAdmissionSQL/Finish/Written/SettledOtherOffsetSameInstant
TestSyncDAdmissionSQL/Finish/Written/SettledUTCInFarZone
TestSyncDAdmissionSQL/Finish/Written/SettledIsTheReservedOne
TestSyncDAdmissionSQL/Finish/Written/BodyAtBound
TestSyncDAdmissionSQL/Finish/Written/CausalAtBound
TestSyncDAdmissionSQL/Finish/Written/BodyCanonicalFormNotChecked
TestSyncDAdmissionSQL/Finish/Written/CausalCanonicalFormNotChecked
TestSyncDAdmissionSQL/Finish/Written/InputURLAlphabet
TestSyncDAdmissionSQL/Finish/Written/WritesOwnRowOnly
TestSyncDAdmissionSQL/Finish/Retain/UTCBothFloorsOneInstant
TestSyncDAdmissionSQL/Finish/Retain/SpringForwardElapsedFloorWins
TestSyncDAdmissionSQL/Finish/Retain/FallBackCalendarFloorWins
TestSyncDAdmissionSQL/Finish/Rights/InspectOff
TestSyncDAdmissionSQL/Finish/Rights/NewOff
TestSyncDAdmissionSQL/Finish/Disposition/Absent
TestSyncDAdmissionSQL/Finish/Disposition/Null
TestSyncDAdmissionSQL/Finish/Disposition/Number
TestSyncDAdmissionSQL/Finish/Disposition/Unknown
TestSyncDAdmissionSQL/Finish/Disposition/Legacy
TestSyncDAdmissionSQL/Finish/Disposition/SourceOnly
TestSyncDAdmissionSQL/Finish/Disposition/Empty
TestSyncDAdmissionSQL/Finish/Target/RealmOther
TestSyncDAdmissionSQL/Finish/Target/AgentOther
TestSyncDAdmissionSQL/Finish/Target/RealmNull
TestSyncDAdmissionSQL/Finish/Target/AgentNull
TestSyncDAdmissionSQL/Finish/Target/OperationOther
TestSyncDAdmissionSQL/Finish/Target/CapsuleModeAbsent
TestSyncDAdmissionSQL/Finish/Target/CapsuleModeNull
TestSyncDAdmissionSQL/Finish/Target/CapsuleModeEmpty
TestSyncDAdmissionSQL/Finish/Target/CapsuleModeSource
TestSyncDAdmissionSQL/Finish/Target/CapsuleRealmAbsent
TestSyncDAdmissionSQL/Finish/Target/CapsuleRealmNull
TestSyncDAdmissionSQL/Finish/Target/CapsuleRealmEmpty
TestSyncDAdmissionSQL/Finish/Target/CapsuleRealmNumber
TestSyncDAdmissionSQL/Finish/Target/CapsuleAgentAbsent
TestSyncDAdmissionSQL/Finish/Target/CapsuleAgentNull
TestSyncDAdmissionSQL/Finish/Target/CapsuleAgentEmpty
TestSyncDAdmissionSQL/Finish/Target/CapsuleAgentNumber
TestSyncDAdmissionSQL/Finish/Target/CapsuleOpAbsent
TestSyncDAdmissionSQL/Finish/Target/CapsuleOpNull
TestSyncDAdmissionSQL/Finish/Target/CapsuleOpEmpty
TestSyncDAdmissionSQL/Finish/Target/RealmEmpty
TestSyncDAdmissionSQL/Finish/Target/AgentEmpty
TestSyncDAdmissionSQL/Finish/Target/OperationEmpty
TestSyncDAdmissionSQL/Finish/Phase/Initial
TestSyncDAdmissionSQL/Finish/Phase/Observed
TestSyncDAdmissionSQL/Finish/Phase/Staged
TestSyncDAdmissionSQL/Finish/Phase/DoneRepeated
TestSyncDAdmissionSQL/Finish/Phase/PhaseNullRequireFirst
TestSyncDAdmissionSQL/Finish/Class/FStagedFalse
TestSyncDAdmissionSQL/Finish/Class/UTerminal
TestSyncDAdmissionSQL/Finish/Class/UTerminalWithoutReuse
TestSyncDAdmissionSQL/Finish/Class/UTerminalWithoutNew
TestSyncDAdmissionSQL/Finish/Reservation/Absent
TestSyncDAdmissionSQL/Finish/Reservation/Null
TestSyncDAdmissionSQL/Finish/Reservation/String
TestSyncDAdmissionSQL/Finish/Reservation/Array
TestSyncDAdmissionSQL/Finish/Reservation/BranchAbsent
TestSyncDAdmissionSQL/Finish/Reservation/StreamAbsent
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalAbsent
TestSyncDAdmissionSQL/Finish/Reservation/SettledAbsent
TestSyncDAdmissionSQL/Finish/Reservation/PreviousAbsent
TestSyncDAdmissionSQL/Finish/Reservation/KeyAbsent
TestSyncDAdmissionSQL/Finish/Reservation/InputAbsent
TestSyncDAdmissionSQL/Finish/Reservation/ConflictingAbsent
TestSyncDAdmissionSQL/Finish/Reservation/StagedAbsent
TestSyncDAdmissionSQL/Finish/Reservation/DecisionAbsent
TestSyncDAdmissionSQL/Finish/Reservation/ExtraMember
TestSyncDAdmissionSQL/Finish/Reservation/BranchReuse
TestSyncDAdmissionSQL/Finish/Reservation/BranchNumber
TestSyncDAdmissionSQL/Finish/Reservation/StreamOther
TestSyncDAdmissionSQL/Finish/Reservation/StreamNumberAsIssuer
TestSyncDAdmissionSQL/Finish/Reservation/StreamObjectAsIssuer
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalNumber
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalZero
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalLeadingZero
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalTwentyDigits
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalAboveBigint
TestSyncDAdmissionSQL/Finish/Reservation/SettledNumber
TestSyncDAdmissionSQL/Finish/Reservation/SettledNull
TestSyncDAdmissionSQL/Finish/Reservation/SettledHour24
TestSyncDAdmissionSQL/Finish/Reservation/SettledMilliseconds
TestSyncDAdmissionSQL/Finish/Reservation/PreviousDigitsNumber
TestSyncDAdmissionSQL/Finish/Reservation/PreviousUpper
TestSyncDAdmissionSQL/Finish/Reservation/PreviousShort
TestSyncDAdmissionSQL/Finish/Reservation/KeyEmptyAsStaged
TestSyncDAdmissionSQL/Finish/Reservation/KeyNumberAsStaged
TestSyncDAdmissionSQL/Finish/Reservation/KeyNotStaged
TestSyncDAdmissionSQL/Finish/Reservation/InputUpperAsStaged
TestSyncDAdmissionSQL/Finish/Reservation/InputDigitsNumberAsStaged
TestSyncDAdmissionSQL/Finish/Reservation/InputNotStaged
TestSyncDAdmissionSQL/Finish/Reservation/ConflictingString
TestSyncDAdmissionSQL/Finish/Reservation/StagedString
TestSyncDAdmissionSQL/Finish/Reservation/StagedNull
TestSyncDAdmissionSQL/Finish/Reservation/DecisionNull
TestSyncDAdmissionSQL/Finish/Reservation/DecisionString
TestSyncDAdmissionSQL/Finish/Reservation/DecisionArray
TestSyncDAdmissionSQL/Finish/Reservation/DecisionStatusAbsent
TestSyncDAdmissionSQL/Finish/Reservation/DecisionReasonAbsent
TestSyncDAdmissionSQL/Finish/Reservation/DecisionCausalAbsent
TestSyncDAdmissionSQL/Finish/Reservation/DecisionResultAbsent
TestSyncDAdmissionSQL/Finish/Reservation/DecisionExtra
TestSyncDAdmissionSQL/Finish/Reservation/DecisionStatusRejected
TestSyncDAdmissionSQL/Finish/Reservation/DecisionReasonOther
TestSyncDAdmissionSQL/Finish/Reservation/DecisionResultNull
TestSyncDAdmissionSQL/Finish/Reservation/DecisionResultDigitsNumber
TestSyncDAdmissionSQL/Finish/Reservation/DecisionResultUpper
TestSyncDAdmissionSQL/Finish/Reservation/DecisionResultShort
TestSyncDAdmissionSQL/Finish/Reservation/DecisionCausalNull
TestSyncDAdmissionSQL/Finish/Reservation/DecisionCausalOtherGeneration
TestSyncDAdmissionSQL/Finish/Reservation/DecisionCausalOtherOperation
TestSyncDAdmissionSQL/Finish/Reservation/DecisionCausalOtherKind
TestSyncDAdmissionSQL/Finish/Reservation/DecisionCausalExtra
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalAtBigint
TestSyncDAdmissionSQL/Finish/Reservation/SettledNotADate
TestSyncDAdmissionSQL/Finish/Reservation/SettledOffsetForm
TestSyncDAdmissionSQL/Finish/Reservation/Empty
TestSyncDAdmissionSQL/Finish/Reservation/BranchNull
TestSyncDAdmissionSQL/Finish/Reservation/BranchEmpty
TestSyncDAdmissionSQL/Finish/Reservation/StreamNull
TestSyncDAdmissionSQL/Finish/Reservation/StreamEmpty
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalNull
TestSyncDAdmissionSQL/Finish/Reservation/OrdinalEmpty
TestSyncDAdmissionSQL/Finish/Reservation/SettledEmpty
TestSyncDAdmissionSQL/Finish/Reservation/PreviousNull
TestSyncDAdmissionSQL/Finish/Reservation/PreviousEmpty
TestSyncDAdmissionSQL/Finish/Reservation/KeyNull
TestSyncDAdmissionSQL/Finish/Reservation/KeyEmpty
TestSyncDAdmissionSQL/Finish/Reservation/InputNull
TestSyncDAdmissionSQL/Finish/Reservation/InputEmpty
TestSyncDAdmissionSQL/Finish/Reservation/ConflictingEmpty
TestSyncDAdmissionSQL/Finish/Reservation/StagedEmpty
TestSyncDAdmissionSQL/Finish/Reservation/DecisionEmpty
TestSyncDAdmissionSQL/Finish/Reservation/DecisionStatusNull
TestSyncDAdmissionSQL/Finish/Reservation/DecisionStatusEmpty
TestSyncDAdmissionSQL/Finish/Reservation/DecisionStatusNumber
TestSyncDAdmissionSQL/Finish/Reservation/DecisionReasonNull
TestSyncDAdmissionSQL/Finish/Reservation/DecisionReasonEmpty
TestSyncDAdmissionSQL/Finish/Reservation/DecisionResultEmpty
TestSyncDAdmissionSQL/Finish/Reservation/DecisionCausalEmpty
TestSyncDAdmissionSQL/Finish/Reservation/DecisionCausalArray
TestSyncDAdmissionSQL/Finish/Reservation/CapsuleIssuerAbsent
TestSyncDAdmissionSQL/Finish/Reservation/CapsuleIssuerNull
TestSyncDAdmissionSQL/Finish/Reservation/CapsuleIssuerEmpty
TestSyncDAdmissionSQL/Finish/Reservation/CapsuleIssuerStreamAbsent
TestSyncDAdmissionSQL/Finish/Reservation/CapsuleStagedAbsent
TestSyncDAdmissionSQL/Finish/Reservation/CapsuleStagedNull
TestSyncDAdmissionSQL/Finish/Reservation/CapsuleStagedEmpty
TestSyncDAdmissionSQL/Finish/Shape/OriginalNull
TestSyncDAdmissionSQL/Finish/Shape/OriginalArray
TestSyncDAdmissionSQL/Finish/Shape/OriginalString
TestSyncDAdmissionSQL/Finish/Shape/OriginalKeyAbsent
TestSyncDAdmissionSQL/Finish/Shape/OriginalExtra
TestSyncDAdmissionSQL/Finish/Shape/OriginalSequenceNumber
TestSyncDAdmissionSQL/Finish/Shape/OriginalMarkerUpper
TestSyncDAdmissionSQL/Finish/Shape/OriginalMarkerShort
TestSyncDAdmissionSQL/Finish/Shape/OriginalLifecycleLeadingZero
TestSyncDAdmissionSQL/Finish/Shape/OriginalLifecycleAboveSafe
TestSyncDAdmissionSQL/Finish/Shape/OriginalCaptureZero
TestSyncDAdmissionSQL/Finish/Shape/OriginalCaptureLeadingZero
TestSyncDAdmissionSQL/Finish/Shape/OriginalCaptureAboveBigint
TestSyncDAdmissionSQL/Finish/Shape/OriginalSequenceLeadingZero
TestSyncDAdmissionSQL/Finish/Shape/OriginalSequenceAboveBigint
TestSyncDAdmissionSQL/Finish/Shape/OriginalInstallationEmpty
TestSyncDAdmissionSQL/Finish/Shape/OriginalReplicaBad
TestSyncDAdmissionSQL/Finish/Shape/OriginalLineageBad
TestSyncDAdmissionSQL/Finish/Shape/OriginalKeyEmpty
TestSyncDAdmissionSQL/Finish/Shape/OriginalLifecycleAtSafe
TestSyncDAdmissionSQL/Finish/Shape/OriginalCaptureAtBigint
TestSyncDAdmissionSQL/Finish/Shape/OriginalSequenceAtBigint
TestSyncDAdmissionSQL/Finish/Shape/OutcomeNull
TestSyncDAdmissionSQL/Finish/Shape/OutcomeArray
TestSyncDAdmissionSQL/Finish/Shape/OutcomeStatusAbsent
TestSyncDAdmissionSQL/Finish/Shape/OutcomeOrdinalAbsent
TestSyncDAdmissionSQL/Finish/Shape/OutcomeExtra
TestSyncDAdmissionSQL/Finish/Shape/OutcomeIssuerIdNumber
TestSyncDAdmissionSQL/Finish/Shape/OutcomeIssuerIdBad
TestSyncDAdmissionSQL/Finish/Shape/OutcomeStreamBad
TestSyncDAdmissionSQL/Finish/Shape/OutcomeSigningKeyBad
TestSyncDAdmissionSQL/Finish/Shape/OutcomeLifecycleLeadingZero
TestSyncDAdmissionSQL/Finish/Shape/OutcomeMarkerUpper
TestSyncDAdmissionSQL/Finish/Shape/OutcomeOrdinalZero
TestSyncDAdmissionSQL/Finish/Shape/OutcomeOrdinalLeadingZero
TestSyncDAdmissionSQL/Finish/Shape/OutcomeStatusBad
TestSyncDAdmissionSQL/Finish/Shape/OutcomeReasonBad
TestSyncDAdmissionSQL/Finish/Shape/OutcomeLifecycleAboveSafe
TestSyncDAdmissionSQL/Finish/Shape/OutcomeLifecycleLeadingZeroAsEpoch
TestSyncDAdmissionSQL/Finish/Shape/OutcomeOrdinalAboveBigint
TestSyncDAdmissionSQL/Finish/Shape/OutcomeAuthorityEpochOther
TestSyncDAdmissionSQL/Finish/Shape/OutcomeAuthorityEpochSpaced
TestSyncDAdmissionSQL/Finish/Shape/OutcomeAuthorityEpochObject
TestSyncDAdmissionSQL/Finish/Shape/OutcomeLifecycleAtSafe
TestSyncDAdmissionSQL/Finish/Shape/OutcomeOrdinalAtBigint
TestSyncDAdmissionSQL/Finish/Shape/InputNull
TestSyncDAdmissionSQL/Finish/Shape/Input31
TestSyncDAdmissionSQL/Finish/Shape/Input33
TestSyncDAdmissionSQL/Finish/Shape/Result31
TestSyncDAdmissionSQL/Finish/Shape/Result33
TestSyncDAdmissionSQL/Finish/Shape/Conflicting31
TestSyncDAdmissionSQL/Finish/Shape/Conflicting33
TestSyncDAdmissionSQL/Finish/Shape/SignatureNull
TestSyncDAdmissionSQL/Finish/Shape/Signature63
TestSyncDAdmissionSQL/Finish/Shape/Signature65
TestSyncDAdmissionSQL/Finish/Shape/SettledNull
TestSyncDAdmissionSQL/Finish/Shape/BodyNull
TestSyncDAdmissionSQL/Finish/Shape/BodyEmpty
TestSyncDAdmissionSQL/Finish/Shape/BodyAboveBound
TestSyncDAdmissionSQL/Finish/Shape/CausalNull
TestSyncDAdmissionSQL/Finish/Shape/CausalEmpty
TestSyncDAdmissionSQL/Finish/Shape/CausalAboveBound
TestSyncDAdmissionSQL/Finish/Shape/OriginalEmpty
TestSyncDAdmissionSQL/Finish/Shape/OriginalNumber
TestSyncDAdmissionSQL/Finish/Shape/OutcomeEmpty
TestSyncDAdmissionSQL/Finish/Shape/OutcomeString
TestSyncDAdmissionSQL/Finish/Shape/InputEmpty
TestSyncDAdmissionSQL/Finish/Shape/ResultEmpty
TestSyncDAdmissionSQL/Finish/Shape/ConflictingEmpty
TestSyncDAdmissionSQL/Finish/Shape/SignatureEmpty
TestSyncDAdmissionSQL/Finish/BodyShape/BodyNotUTF8
TestSyncDAdmissionSQL/Finish/BodyShape/BodyNotJSON
TestSyncDAdmissionSQL/Finish/BodyShape/BodyScalar
TestSyncDAdmissionSQL/Finish/BodyShape/BodyArray
TestSyncDAdmissionSQL/Finish/BodyShape/BodyNulCharacter
TestSyncDAdmissionSQL/Finish/BodyShape/BodyMemberAbsent
TestSyncDAdmissionSQL/Finish/BodyShape/BodyExtraMember
TestSyncDAdmissionSQL/Finish/BodyShape/BodyRecordKindOther
TestSyncDAdmissionSQL/Finish/BodyShape/BodyVersionTwo
TestSyncDAdmissionSQL/Finish/BodyShape/BodyVersionString
TestSyncDAdmissionSQL/Finish/BodyShape/CausalNotUTF8
TestSyncDAdmissionSQL/Finish/BodyShape/CausalNotJSON
TestSyncDAdmissionSQL/Finish/BodyShape/CausalArray
TestSyncDAdmissionSQL/Finish/BodyShape/CausalScalar
TestSyncDAdmissionSQL/Finish/BodyShape/BodyNestedPastLimit
TestSyncDAdmissionSQL/Finish/BodyShape/CausalNestedPastLimit
TestSyncDAdmissionSQL/Finish/BodyShape/BodyMemberNestedUnderLimit
TestSyncDAdmissionSQL/Finish/BodyShape/BodyMemberNestedPastLimit
TestSyncDAdmissionSQL/Finish/BodyShape/CausalMemberNestedPastLimit
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeStreamOther
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeOrdinalOther
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeAndBodyStreamOther
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeAndBodyOrdinalOther
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeIssuerIdOther
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeMarkerOther
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeSigningKeyOther
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeEpochOther
TestSyncDAdmissionSQL/Finish/Consistency/SettledMicroLater
TestSyncDAdmissionSQL/Finish/Consistency/SettledMicroEarlier
TestSyncDAdmissionSQL/Finish/Consistency/SettledClock
TestSyncDAdmissionSQL/Finish/Consistency/OriginalSequenceOther
TestSyncDAdmissionSQL/Finish/Consistency/OriginalMarkerOther
TestSyncDAdmissionSQL/Finish/Consistency/OriginalKeyOther
TestSyncDAdmissionSQL/Finish/Consistency/InputOther
TestSyncDAdmissionSQL/Finish/Consistency/ConflictingGiven
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeStatusOther
TestSyncDAdmissionSQL/Finish/Consistency/OutcomeReasonOther
TestSyncDAdmissionSQL/Finish/Consistency/ResultOther
TestSyncDAdmissionSQL/Finish/Consistency/ResultNull
TestSyncDAdmissionSQL/Finish/Consistency/CausalOtherGeneration
TestSyncDAdmissionSQL/Finish/Consistency/CausalOtherOperation
TestSyncDAdmissionSQL/Finish/Consistency/CausalExtraMember
TestSyncDAdmissionSQL/Finish/Consistency/BodySubjectOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyIssuerStreamOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyIssuerIdOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyIssuerSigningKeyOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyIssuerEpochOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyIssuerScopeOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyIssuerLifecycleOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyIssuerMarkerOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyIssuerExtra
TestSyncDAdmissionSQL/Finish/Consistency/BodyOrdinalOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyOrdinalNumber
TestSyncDAdmissionSQL/Finish/Consistency/BodyStatusOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyReasonOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyKeyOther
TestSyncDAdmissionSQL/Finish/Consistency/BodyInputPadded
TestSyncDAdmissionSQL/Finish/Consistency/BodyInputHex
TestSyncDAdmissionSQL/Finish/Consistency/BodyResultStandard
TestSyncDAdmissionSQL/Finish/Consistency/BodyResultPadded
TestSyncDAdmissionSQL/Finish/Consistency/BodyResultNull
TestSyncDAdmissionSQL/Finish/Consistency/BodyCausalOther
TestSyncDAdmissionSQL/Finish/Consistency/CapsuleEffectiveAbsent
TestSyncDAdmissionSQL/Finish/Consistency/CapsuleEffectiveNull
TestSyncDAdmissionSQL/Finish/Consistency/CapsuleEffectiveEmpty
TestSyncDAdmissionSQL/Finish/Consistency/CapsuleExpectedAbsent
TestSyncDAdmissionSQL/Finish/Consistency/CapsuleExpectedNull
TestSyncDAdmissionSQL/Finish/Consistency/CapsuleExpectedEmpty
TestSyncDAdmissionSQL/Finish/Consistency/CapsuleExpectedSubjectAbsent
TestSyncDAdmissionSQL/Finish/Exact/NotTerminal
TestSyncDAdmissionSQL/Finish/Exact/KeyOther
TestSyncDAdmissionSQL/Finish/Exact/InputOther
TestSyncDAdmissionSQL/Finish/Stream/CounterPlanted
TestSyncDAdmissionSQL/Finish/Stream/MemberAppended
TestSyncDAdmissionSQL/Finish/Stream/MemberBeyond
TestSyncDAdmissionSQL/Finish/Stream/PreviousPrefixOther
TestSyncDAdmissionSQL/Finish/Stream/CounterAtZeroAccepted
TestSyncDAdmissionSQL/Finish/Stream/ChainCounterMovedUp
TestSyncDAdmissionSQL/Finish/Stream/ChainCounterMovedDown
TestSyncDAdmissionSQL/Finish/Stream/ChainCounterDeleted
TestSyncDAdmissionSQL/Finish/Stream/ChainPreviousIsFirstMember
TestSyncDAdmissionSQL/Finish/Stream/ChainAccepted
TestSyncDAdmissionSQL/Finish/Commit/FirstCommit
TestSyncDAdmissionSQL/Finish/Commit/LaterTransactionReadsIt
TestSyncDAdmissionSQL/Finish/Commit/SecondOperationLinks
TestSyncDAdmissionSQL/Finish/Commit/FinishThenRollback
TestSyncDAdmissionSQL/Finish/Commit/RefusedFinishThenCommit
TestSyncDAdmissionSQL/Finish/Commit/ConstraintsImmediate
TestSyncDAdmissionSQL/Finish/Commit/ReservedWithoutFinish
TestSyncDAdmissionSQL/Finish/Gate/ReceiptSettledEarlier
TestSyncDAdmissionSQL/Finish/Gate/ReceiptOrdinalOther
TestSyncDAdmissionSQL/Finish/Gate/ReceiptAuthorityEpochOther
TestSyncDAdmissionSQL/Finish/Gate/ReceiptBodyOther
TestSyncDAdmissionSQL/Finish/Gate/ReceiptSignatureOther
TestSyncDAdmissionSQL/Finish/Gate/ReceiptIssuerOther
TestSyncDAdmissionSQL/Finish/Gate/ReceiptStreamOther
TestSyncDAdmissionSQL/Finish/Gate/ReceiptSigningKeyOther
TestSyncDAdmissionSQL/Finish/Gate/MemberDescriptorOther
TestSyncDAdmissionSQL/Finish/Gate/MemberCommitmentOther
TestSyncDAdmissionSQL/Finish/Gate/MemberOrdinalOther
TestSyncDAdmissionSQL/Finish/Gate/MemberStreamOther
TestSyncDAdmissionSQL/Finish/Gate/MemberOperationNull
TestSyncDAdmissionSQL/Finish/Gate/MemberProofKindOther
TestSyncDAdmissionSQL/Finish/Gate/MemberPinned
TestSyncDAdmissionSQL/Finish/Gate/MemberGone
TestSyncDAdmissionSQL/Finish/Gate/ReservationStreamOther
TestSyncDAdmissionSQL/Finish/Gate/ReservationOrdinalOther
TestSyncDAdmissionSQL/Finish/Gate/ReservationSettledOther
TestSyncDAdmissionSQL/Finish/Gate/ReservationPreviousOther
TestSyncDAdmissionSQL/Finish/Gate/ReservationKeyOther
TestSyncDAdmissionSQL/Finish/Gate/ReservationInputOther
TestSyncDAdmissionSQL/Finish/Gate/ReservationBranchReuse
TestSyncDAdmissionSQL/Finish/Gate/ReservationAbsent
TestSyncDAdmissionSQL/Finish/Gate/PhaseReserved
TestSyncDAdmissionSQL/Finish/Locks/NewRightTakenBetweenReserveAndFinish
TestSyncDAdmissionSQL/Finish/Locks/NoNewSerializationLock
TestSyncDAdmissionSQL/Finish/Locks/UncommittedInvisible
TestSyncDAdmissionSQL/Finish/Locks/SecondOperationWaitsAtGate
TestSyncDAdmissionSQL/Finish/Locks/CounterCommittedAfterReserve
TestSyncDAdmissionSQL/Finish/Verifier/IssueAtReserved
TestSyncDAdmissionSQL/Finish/Verifier/IssueAtReservedWithoutRow
TestSyncDAdmissionSQL/Finish/Verifier/IssueAtObserved
TestSyncDAdmissionSQL/Finish/Verifier/IssueAtStaged
TestSyncDAdmissionSQL/Finish/Verifier/IssueAtDone
TestSyncDAdmissionSQL/Finish/Verifier/HistoryAtReserved
TestSyncDAdmissionSQL/Finish/Prefix/Members113
TestSyncDAdmissionSQL/Finish/Prefix/Members114
TestSyncDAdmissionSQL/Finish/Prefix/Members115
TestSyncDAdmissionSQL/Finish/Prefix/Members1
TestSyncDAdmissionSQL/Finish/Prefix/Members4096
TestSyncDAdmissionSQL/Finish/Helpers/QueryNeedsOneEmptyRow
TestSyncDAdmissionSQL/Finish/Helpers/DescriptorIsTheMergedOne
TestSyncDAdmissionSQL/Finish/Helpers/WireIsTheTriggers
TestSyncDAdmissionSQL/Finish/Helpers/SignatureMeetsEveryRemoval
TestSyncDAdmissionSQL/Finish/Helpers/ResultMeetsTheURLAlphabet
TestSyncDAdmissionSQL/Finish/Helpers/SetAndDrop
TestSyncDAdmissionSQL/Finish/Helpers/PlusIsUTC
TestSyncDAdmissionSQL/Finish/Helpers/TreeIsACopy
TestSyncDAdmissionSQL/Finish/Helpers/BodyIsTheCodecsMembers
TestSyncDAdmissionSQL/Finish/Helpers/ObjectSetsAndDrops
TestSyncDAdmissionSQL/Finish/Helpers/SetKeepsTheKeys
TestSyncDAdmissionSQL/Finish/Helpers/LockFormIsTheCallersGrant
TestSyncDAdmissionSQL/Finish/Helpers/CapsulePatchKeepsTheCase
TestSyncDAdmissionSQL/Finish/Helpers/CountersBesideSeeEachChange
TestSyncDAdmissionSQL/Finish/Helpers/LockCheckFailsAnotherForm
TestSyncDAdmissionSQL/Finish/Helpers/RowBuildersWriteTheirBytes
TestSyncDAdmissionSQL/Finish/Helpers/NestingsMeetTheServersLimit
`
