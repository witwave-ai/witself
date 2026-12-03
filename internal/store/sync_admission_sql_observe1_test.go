package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// Piece OBS1 of the observe cut: sync_d_observe installed for the collision
// arm of the purposes `source` and `ordinary` (rulings A81 to A87). Every
// refusal is asserted by its SQLSTATE and its exact message, so a leaf passes
// only for the check its name gives; every leaf owns its fatal text (A34).
// The answer `collision` reports the predicate sync_d_open recorded; nothing
// here authenticates an outcome (A2).

const syncDObserveStatement = "SELECT observed, prior_id, prior_envelope FROM sync_d_observe($1,decode($2,'hex'),$3,$4,$5,$6,$7)"

// The messages the routine raises, one per check.
const (
	syncDObsPurpose      = "sync admission denied: observe purpose rejected"
	syncDObsTargetNull   = "sync admission denied: observe target missing"
	syncDObsUnbound      = "sync admission denied: observe unbound"
	syncDObsMismatchSrc  = "sync admission denied: observe mode mismatch source"
	syncDObsMismatchIn   = "sync admission denied: observe mode mismatch inbound"
	syncDObsDisposition  = "sync admission capsule disposition corrupt"
	syncDObsNotNew       = "sync admission denied: observe operation not new"
	syncDObsModeUnknown  = "sync admission denied: observe mode unknown"
	syncDObsNotOpened    = "sync admission denied: observe target not opened"
	syncDObsPhaseCorrupt = "sync admission capsule phase corrupt"
	syncDObsPhaseClosed  = "sync admission denied: observe phase closed"
	syncDObsRecord       = "sync admission capsule observed corrupt"
	syncDObsOutside      = "sync admission capsule observed outside opening"
	syncDObsNoCollision  = "sync admission capsule observed without collision"
	syncDObsIncoming     = "sync admission capsule incoming corrupt"
	syncDObsCollision    = "sync admission capsule collision corrupt"
	syncDObsIssuer       = "sync admission capsule issuer corrupt"
	syncDObsNotLive      = "sync admission denied: observe target not live"
	syncDObsNoPrior      = "sync admission denied: observe prior observation not installed"
	syncDObsCast         = "sync admission capsule cast failure"
	syncDObsDenied       = "sync admission denied"
)

type syncDObserveArgs struct {
	realm, agent, purpose any
	xid                   int64
	pid                   int
}

type syncDObserveResult struct {
	observed             sql.NullString
	priorID, priorEnvlpe []byte
}

func (f syncDBindingFixture) observeArgs(purpose any) syncDObserveArgs {
	return syncDObserveArgs{realm: f.realm, agent: f.agent, purpose: purpose, xid: f.xid, pid: f.pid}
}

// observeRows calls the routine on the leaf's transaction and requires
// exactly one result row.
func (f syncDBindingFixture) observeRows(a syncDObserveArgs) (syncDObserveResult, error) {
	var r syncDObserveResult
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	rows, err := f.tx.QueryContext(ctx, syncDObserveStatement, f.account, syncDOp, a.xid, a.pid, a.realm, a.agent, a.purpose)
	if err != nil {
		return r, err
	}
	defer func() { _ = rows.Close() }()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return r, err
		}
		return r, sql.ErrNoRows
	}
	if err := rows.Scan(&r.observed, &r.priorID, &r.priorEnvlpe); err != nil {
		return r, err
	}
	if rows.Next() {
		return r, errors.New("more than one observe row")
	}
	return r, rows.Err()
}

// syncDObserveError reports the SQLSTATE and message of a refusal.
func syncDObserveError(err error) (string, string) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code, pgErr.Message
	}
	return "unclassified", ""
}

// observeCollision requires the answer (collision, NULL, NULL).
func (f syncDBindingFixture) observeCollision(a syncDObserveArgs, fatal string) {
	f.t.Helper()
	r, err := f.observeRows(a)
	syncDAssert(f.t, err == nil && r.observed.Valid && r.observed.String == "collision" && r.priorID == nil && r.priorEnvlpe == nil,
		f.text(fatal))
}

// observeRefused runs the call inside a savepoint and requires the exact
// SQLSTATE and message; the binding after it is the binding before it. A
// refused statement leaves nothing of its own, so no read of the binding after
// the rollback is asserted: it could not fail (A88; A90 on the look's N1).
func (f syncDBindingFixture) observeRefused(a syncDObserveArgs, state, message, fatal string) {
	f.t.Helper()
	f.exec(fatal+": probe savepoint failed", "SAVEPOINT sync_d_observe_probe")
	_, err := f.observeRows(a)
	code, text := syncDObserveError(err)
	syncDAssert(f.t, code == state && text == message, f.text(fatal))
	f.exec(fatal+": probe savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_observe_probe")
	f.exec(fatal+": probe savepoint release failed", "RELEASE SAVEPOINT sync_d_observe_probe")
}

// observeOpen opens the leaf's binding through sync_d_open. With collision,
// a competitor that sync_d_open's frozen predicate counts is seeded first at
// the opening's origin: for inbound the incoming sequence, for source the
// derived candidate 1 (the account has no finalized counter).
func (f *syncDBindingFixture) observeOpen(mode string, collision bool, site string) syncDOpenInput {
	f.t.Helper()
	in := f.openInput(mode)
	if collision {
		row := newSyncDOpenRetained(in, syncDPeerOp)
		if mode == "source" {
			row.origin["original_sequence"] = "1"
		}
		f.seedOpenRetained(row, f.text(site+": collision competitor"))
	}
	got := f.openAccepted(in, f.text(site+": opening"))
	f.xid, f.pid = got.xid, got.pid
	return in
}

// capsuleRest is the stored capsule without the two keys an observe writes.
func (f syncDBindingFixture) capsuleRest(fatal string) string {
	f.t.Helper()
	var rest string
	err := f.tx.QueryRowContext(context.Background(), `SELECT (manifest_version::jsonb - 'observed' - 'phase')::text
		FROM sync_writer_capabilities WHERE account_id=$1 AND principal=session_user AND NOT enabled
		AND capability LIKE '$d/open/%'`, f.account).Scan(&rest)
	syncDAssert(f.t, err == nil && rest != "", f.text(fatal+": capsule unavailable"))
	return rest
}

// expectObserved compares the record and the phase with literals (A69).
func (f syncDBindingFixture) expectObserved(purpose, fatal string) {
	f.t.Helper()
	want := fmt.Sprintf(`{"realm":%q,"agent":%q,"purpose":%q,"status":"collision"}`, f.realm, f.agent, purpose)
	present, exact := f.capsuleKey("observed", want, fatal)
	syncDAssert(f.t, present && exact, f.text(fatal+": the observed record is not exactly the expected literal"))
	present, exact = f.capsuleKey("phase", `"observed"`, fatal)
	syncDAssert(f.t, present && exact, f.text(fatal+": the phase is not observed"))
}

// patchRemove removes one capsule member by path.
func (f syncDBindingFixture) patchRemove(failure, path string) {
	f.t.Helper()
	f.exec(failure, `UPDATE sync_writer_capabilities SET manifest_version=(manifest_version::jsonb #- $2::text[])::text
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account, path)
}

// observeToggleOriginal turns the account's original write right off or on,
// so that the owner may change a captured row of the leaf's own account
// (the writer guard admits writes of an account without an enabled right).
func (f syncDBindingFixture) observeToggleOriginal(enabled bool, failure string) {
	f.t.Helper()
	f.exec(failure, "UPDATE sync_writer_capabilities SET enabled=$2 WHERE account_id=$1 AND capability='preferences.put'", f.account, enabled)
}

// syncDObserveParent runs TestSyncDAdmissionSQL/Observe.
func syncDObserveParent(t *testing.T) {
	db, schema := newSyncDAdmissionFixture(t)
	ctx := context.Background()
	visited := map[string]bool{}
	leaf := func(t *testing.T, name string, run func(*testing.T)) {
		t.Run(name, func(t *testing.T) {
			run(t)
			syncDAssert(t, !visited[t.Name()], "observe leaf visited more than once")
			visited[t.Name()] = true
		})
	}
	loadSyncDAdmissionDraft(t, db, schema, false)
	leaf(t, "DraftNamespace", func(t *testing.T) {
		syncDAssert(t, assertSyncDAdmissionCatalog(ctx, db, schema, true), "observe draft namespace catalog mismatch")
	})
	runGroup := func(group, names string, run func(syncDBindingFixture, string)) {
		t.Run(group, func(t *testing.T) {
			for _, name := range strings.Fields(names) {
				leaf(t, name, func(t *testing.T) {
					account := "fixture.Observe." + group + "." + name
					conn, err := db.Conn(ctx)
					syncDAssert(t, err == nil, "observe leaf database connection unavailable")
					defer func() { _ = conn.Close() }()
					tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
					syncDAssert(t, err == nil, "observe leaf transaction did not begin")
					defer func() { _ = tx.Rollback() }()
					f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
					syncDSeed(t, tx, "observe leaf fixture", f.account, f.realm, f.agent, "")
					run(f, name)
					_ = tx.Rollback()
					var got string
					err = db.QueryRowContext(ctx, `SELECT concat_ws('/',
						(SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1),
						(SELECT count(*) FROM sync_operations WHERE account_id=$1),
						(SELECT count(*) FROM agents WHERE id LIKE $1 || '%'))`, f.account).Scan(&got)
					syncDAssert(t, err == nil && got == "0/0/0", "observe leaf committed fixture row counts mismatch")
				})
			}
		})
	}
	runGroup("Base", syncDObserveBaseNames, syncDObserveBaseLeaves)
	runGroup("Disposition", syncDObserveDispositionNames, syncDObserveDispositionLeaves)
	runGroup("Record", syncDObserveRecordNames, syncDObserveRecordLeaves)
	runGroup("Capsule", syncDObserveCapsuleNames(), syncDObserveCapsuleLeaves)
	syncDObserveLockLeaves(t, db, leaf)
	syncDObserveOrderLeaves(t, db, leaf)
	var got []string
	for path := range visited {
		got = append(got, path)
	}
	slices.Sort(got)
	want := strings.Fields(syncDObserveBasePaths + syncDObserveDispositionPaths + syncDObserveRecordPaths +
		syncDObserveCapsulePaths + syncDObserveLockPaths + syncDObserveOrderPaths)
	slices.Sort(want)
	syncDAssert(t, slices.Equal(got, want), "observe leaf census mismatch")
}

const syncDObserveBaseNames = `PurposeUnknown PurposeEmpty PurposeNull NullRealm NullAgent Unbound PeekOtherAccount PeekEnabled PeekRevoked PeekOtherPrincipal PeekOtherTx PeekOtherPid NotJSON ModeUnknown SourceOrdinaryPurpose SourceTargetOnlyPurpose InboundSourcePurpose TargetOnlyCollision TargetOnlyNoCollision InboundNoInspect InboundNoNew SourceNoSource SourceNoOriginalRight OtherRealmNotOpened OtherAgentNotOpened PhaseStaged PhaseReserved PhaseDone SourceCollision InboundCollision SourceNonCollision InboundNonCollision RealmDeletedPreflight AgentDeletedPreflight RealmMovedPreflight WritesOwnRowOnly`

const syncDObserveBasePaths = `
TestSyncDAdmissionSQL/Observe/DraftNamespace
TestSyncDAdmissionSQL/Observe/Base/PurposeUnknown
TestSyncDAdmissionSQL/Observe/Base/PurposeEmpty
TestSyncDAdmissionSQL/Observe/Base/PurposeNull
TestSyncDAdmissionSQL/Observe/Base/NullRealm
TestSyncDAdmissionSQL/Observe/Base/NullAgent
TestSyncDAdmissionSQL/Observe/Base/Unbound
TestSyncDAdmissionSQL/Observe/Base/PeekOtherAccount
TestSyncDAdmissionSQL/Observe/Base/PeekEnabled
TestSyncDAdmissionSQL/Observe/Base/PeekRevoked
TestSyncDAdmissionSQL/Observe/Base/PeekOtherPrincipal
TestSyncDAdmissionSQL/Observe/Base/PeekOtherTx
TestSyncDAdmissionSQL/Observe/Base/PeekOtherPid
TestSyncDAdmissionSQL/Observe/Base/NotJSON
TestSyncDAdmissionSQL/Observe/Base/ModeUnknown
TestSyncDAdmissionSQL/Observe/Base/SourceOrdinaryPurpose
TestSyncDAdmissionSQL/Observe/Base/SourceTargetOnlyPurpose
TestSyncDAdmissionSQL/Observe/Base/InboundSourcePurpose
TestSyncDAdmissionSQL/Observe/Base/TargetOnlyCollision
TestSyncDAdmissionSQL/Observe/Base/TargetOnlyNoCollision
TestSyncDAdmissionSQL/Observe/Base/InboundNoInspect
TestSyncDAdmissionSQL/Observe/Base/InboundNoNew
TestSyncDAdmissionSQL/Observe/Base/SourceNoSource
TestSyncDAdmissionSQL/Observe/Base/SourceNoOriginalRight
TestSyncDAdmissionSQL/Observe/Base/OtherRealmNotOpened
TestSyncDAdmissionSQL/Observe/Base/OtherAgentNotOpened
TestSyncDAdmissionSQL/Observe/Base/PhaseStaged
TestSyncDAdmissionSQL/Observe/Base/PhaseReserved
TestSyncDAdmissionSQL/Observe/Base/PhaseDone
TestSyncDAdmissionSQL/Observe/Base/SourceCollision
TestSyncDAdmissionSQL/Observe/Base/InboundCollision
TestSyncDAdmissionSQL/Observe/Base/SourceNonCollision
TestSyncDAdmissionSQL/Observe/Base/InboundNonCollision
TestSyncDAdmissionSQL/Observe/Base/RealmDeletedPreflight
TestSyncDAdmissionSQL/Observe/Base/AgentDeletedPreflight
TestSyncDAdmissionSQL/Observe/Base/RealmMovedPreflight
TestSyncDAdmissionSQL/Observe/Base/WritesOwnRowOnly`

// syncDObserveBaseLeaves: the call's vocabulary, the mode peek, the rights,
// the opened target, the closed phases, and the two collision answers.
func syncDObserveBaseLeaves(f syncDBindingFixture, name string) {
	ordinary := func() { f.observeOpen("inbound", true, name) }
	switch name {
	case "PurposeUnknown", "PurposeEmpty", "PurposeNull":
		ordinary()
		purpose := map[string]any{"PurposeUnknown": "weird", "PurposeEmpty": "", "PurposeNull": nil}[name]
		f.observeRefused(f.observeArgs(purpose), "D0001", syncDObsPurpose, name+": a purpose outside the vocabulary was not refused")
	case "NullRealm", "NullAgent":
		ordinary()
		a := f.observeArgs("ordinary")
		if name == "NullRealm" {
			a.realm = nil
		} else {
			a.agent = nil
		}
		f.observeRefused(a, "D0001", syncDObsTargetNull, name+": a target with a NULL half was not refused")
	case "Unbound":
		f.physical()
		f.exec("Unbound: sentinel lock failed", "SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
		f.observeRefused(f.observeArgs("ordinary"), "D0001", syncDObsUnbound, "Unbound: an observe without a binding was not refused")
	case "PeekOtherAccount":
		// Another account holds a control row under the same physical name;
		// the peek is by account, so this account is unbound.
		peer := f.peer("PeekOtherAccount peer")
		peer.observeOpen("inbound", true, name+" peer")
		f.xid, f.pid = peer.xid, peer.pid
		f.observeRefused(f.observeArgs("ordinary"), "D0001", syncDObsUnbound, "PeekOtherAccount: another account's binding answered the peek")
	case "PeekEnabled", "PeekRevoked", "PeekOtherPrincipal":
		ordinary()
		change := map[string]string{"PeekEnabled": "enabled=true", "PeekRevoked": "revoked_generation=1",
			"PeekOtherPrincipal": "principal='unrelated-login'"}[name]
		f.exec(name+": control row change failed", "UPDATE sync_writer_capabilities SET "+change+
			" WHERE account_id=$1 AND capability LIKE '$d/open/%'", f.account)
		f.observeRefused(f.observeArgs("ordinary"), "D0001", syncDObsUnbound, name+": a control row outside the peek's filter answered it")
	case "PeekOtherTx", "PeekOtherPid":
		ordinary()
		a := f.observeArgs("ordinary")
		if name == "PeekOtherTx" {
			a.xid++
		} else {
			a.pid++
		}
		f.observeRefused(a, "D0001", syncDObsUnbound, name+": another physical header answered the peek")
	case "NotJSON":
		// A83: the stored binding is broken; the peek's cast fails first.
		ordinary()
		f.exec("NotJSON: capsule overwrite failed", `UPDATE sync_writer_capabilities SET manifest_version='not json'
			WHERE account_id=$1 AND capability LIKE '$d/open/%'`, f.account)
		f.observeRefused(f.observeArgs("ordinary"), "D0003", syncDObsCast, "NotJSON: a capsule that is not JSON was not refused D0003")
	case "ModeUnknown":
		ordinary()
		f.patch("ModeUnknown: mode patch failed", `{"mode":"foreign"}`)
		f.observeRefused(f.observeArgs("ordinary"), "D0001", syncDObsModeUnknown, "ModeUnknown: an unknown bound mode was not refused")
	case "SourceOrdinaryPurpose", "SourceTargetOnlyPurpose":
		f.observeOpen("source", true, name)
		purpose := map[string]string{"SourceOrdinaryPurpose": "ordinary", "SourceTargetOnlyPurpose": "target_only"}[name]
		f.observeRefused(f.observeArgs(purpose), "D0001", syncDObsMismatchSrc, name+": a source binding accepted another purpose")
	case "InboundSourcePurpose":
		ordinary()
		f.observeRefused(f.observeArgs("source"), "D0001", syncDObsMismatchIn, "InboundSourcePurpose: an inbound binding accepted the source purpose")
	case "TargetOnlyCollision", "TargetOnlyNoCollision":
		// Piece OBS3 (A96): the purpose target_only of an absent binding is
		// answered; the frozen collision bit wins over target_only.
		collision := name == "TargetOnlyCollision"
		f.observeOpen("inbound", collision, name)
		want := map[bool]string{true: "collision", false: "target_only"}[collision]
		f.observeAnswer(f.observeArgs("target_only"), want, name+": the purpose target_only of an absent binding was not answered "+want)
		f.expectRecord("target_only", want, name)
	case "InboundNoInspect", "InboundNoNew":
		ordinary()
		f.capability(map[string]string{"InboundNoInspect": "preferences.d.inspect", "InboundNoNew": "preferences.d.new"}[name])
		f.observeRefused(f.observeArgs("ordinary"), "D0001", syncDObsDenied, name+": an ordinary observe without its right was not refused")
	case "SourceNoSource", "SourceNoOriginalRight":
		f.observeOpen("source", true, name)
		f.capability(map[string]string{"SourceNoSource": "preferences.d.source", "SourceNoOriginalRight": "preferences.put"}[name])
		f.observeRefused(f.observeArgs("source"), "D0001", syncDObsDenied, name+": a source observe without its right was not refused")
	case "OtherRealmNotOpened", "OtherAgentNotOpened":
		// The contract's exact open target: a live target of the same
		// account that was not opened is refused before any lock.
		ordinary()
		other := f.agent + ".other"
		a := f.observeArgs("ordinary")
		if name == "OtherRealmNotOpened" {
			// Only the realm half differs: the opened agent under another
			// live realm of the account.
			other = f.realm + ".other"
			a.realm = other
			f.observeToggleOriginal(false, name+": original right off failed")
			f.exec(name+": other realm insert failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", other, f.account)
			f.observeToggleOriginal(true, name+": original right on failed")
		} else {
			a.agent = other
			f.observeToggleOriginal(false, name+": original right off failed")
			f.exec(name+": other agent insert failed", "INSERT INTO agents (id,realm_id,name) VALUES ($1,$2,$1)", other, f.realm)
			f.observeToggleOriginal(true, name+": original right on failed")
		}
		f.observeRefused(a, "D0001", syncDObsNotOpened, name+": a target other than the opened one was not refused")
	case "PhaseStaged", "PhaseReserved", "PhaseDone":
		ordinary()
		phase := strings.ToLower(strings.TrimPrefix(name, "Phase"))
		f.patch(name+": phase patch failed", fmt.Sprintf(`{"phase":%q}`, phase))
		f.observeRefused(f.observeArgs("ordinary"), "D0001", syncDObsPhaseClosed, name+": an observe in a closed phase was not refused")
	case "SourceCollision", "InboundCollision":
		mode, purpose := "inbound", "ordinary"
		if name == "SourceCollision" {
			mode, purpose = "source", "source"
		}
		f.observeOpen(mode, true, name)
		before := f.capsuleRest(name + " before")
		f.observeCollision(f.observeArgs(purpose), name+": a collision was not answered (collision, NULL, NULL)")
		f.expectObserved(purpose, name)
		syncDAssert(f.t, f.capsuleRest(name+" after") == before, name+": the observe changed a capsule key other than phase and observed")
	case "SourceNonCollision":
		f.observeOpen("source", false, name)
		f.observeRefused(f.observeArgs("source"), "D0001", syncDObsNoPrior, name+": a non-collision was answered by this piece")
	case "InboundNonCollision":
		// Piece OBS2 (A93): an ordinary observation that is no collision is
		// answered; here no preference row and the absent prior: absent.
		f.observeOpen("inbound", false, name)
		f.observeAnswer(f.observeArgs("ordinary"), "absent", name+": a non-collision of an absent target was not answered absent")
		f.expectRecord("ordinary", "absent", name)
	case "RealmDeletedPreflight", "AgentDeletedPreflight", "RealmMovedPreflight":
		// The opened target stops being live (or of this account) inside the
		// binding: sync_d_preflight, called by sync_d_require, refuses it
		// before the routine's own lock. A second live realm of the account
		// stays, so only the target's own realm decides.
		ordinary()
		f.observeToggleOriginal(false, name+": original right off failed")
		f.exec(name+": second realm insert failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", f.realm+".second", f.account)
		switch name {
		case "RealmDeletedPreflight":
			f.exec(name+": realm delete failed", `UPDATE realms SET deleted_at=now(), email_route_state='retired',
				email_route_generation=2, email_route_operation_id='fixture-delete' WHERE id=$1`, f.realm)
		case "AgentDeletedPreflight":
			f.exec(name+": agent delete failed", "UPDATE agents SET deleted_at=now() WHERE id=$1", f.agent)
		case "RealmMovedPreflight":
			peer := f.peer(name + " peer")
			peer.observeToggleOriginal(false, name+": peer original right off failed")
			f.exec(name+": realm move failed", "UPDATE realms SET account_id=$2 WHERE id=$1", f.realm, peer.account)
			peer.observeToggleOriginal(true, name+": peer original right on failed")
		}
		f.observeToggleOriginal(true, name+": original right on failed")
		f.observeRefused(f.observeArgs("ordinary"), "D0001", syncDObsDenied, name+": a target that stopped being live was not refused")
	case "WritesOwnRowOnly":
		// Control rows that differ from the binding's in one key of its
		// primary key, each in phase initial: another account's under the
		// same physical name, another principal's, and another physical
		// name of this principal. The observe writes its own row only.
		ordinary()
		peer := f.peer(name + " peer")
		peer.xid, peer.pid = f.xid, f.pid
		peer.insertControl("inbound", syncDOp, nil, "", "{}")
		f.exec(name+": other principal row insert failed", `INSERT INTO sync_writer_capabilities
			(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			VALUES ($1,'unrelated-login',$2,'{"phase":"initial"}',0,false,1),
			       ($1,session_user,$2 || '0','{"phase":"initial"}',0,false,1)`, f.account, f.marker())
		f.observeCollision(f.observeArgs("ordinary"), name+": the collision was not answered beside the other control rows")
		var written int
		err := f.tx.QueryRowContext(context.Background(), `SELECT count(*) FROM sync_writer_capabilities
			WHERE account_id IN ($1, $1 || '.peer') AND capability LIKE '$d/open/%' AND manifest_version::jsonb ? 'observed'`,
			f.account).Scan(&written)
		syncDAssert(f.t, err == nil && written == 1, name+": the observe wrote a control row other than its own")
		// The two decoys of this account share the lookup of expectObserved;
		// they go before the binding's own record is compared.
		f.exec(name+": decoy removal failed", `DELETE FROM sync_writer_capabilities WHERE account_id=$1
			AND capability LIKE '$d/open/%' AND (principal <> session_user OR capability <> $2)`, f.account, f.marker())
		f.expectObserved("ordinary", name)
	default:
		f.t.Fatal("unknown observe base leaf: " + name)
	}
}
