package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
)

const (
	syncDOp          = "10101010101010101010101010101010"
	syncDPeerOp      = "11111111111111111111111111111111"
	syncDMarker      = "22222222222222222222222222222222"
	syncDManifest    = "lc-s6c1-v1"
	syncDClosureTime = "2026-02-01T01:00:00+01:00"
	syncDStoredTime  = "2026-02-01T00:00:00Z"
)

func syncDAssert(t *testing.T, ok bool, message string) {
	t.Helper()
	if !ok {
		t.Fatal(message)
	}
}

// syncDSeed seeds one account. The site names the caller, so every seed
// statement of every call site has its own fatal text (A34).
func syncDSeed(t *testing.T, tx *sql.Tx, site, account, realm, agent, principal string) {
	t.Helper()
	syncDExec(t, tx, site+": account seed failed", "INSERT INTO accounts (id) VALUES ($1)", account)
	syncDExec(t, tx, site+": realm seed failed", "INSERT INTO realms (id,account_id,name) VALUES ($1,$2,$1)", realm, account)
	syncDExec(t, tx, site+": agent seed failed", "INSERT INTO agents (id,realm_id,name) VALUES ($1,$2,$1)", agent, realm)
	syncDExec(t, tx, site+": incarnation seed failed", `INSERT INTO sync_incarnations
		(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
		VALUES ($1,0,decode($2,'hex'),decode(repeat('33',16),'hex'),decode(repeat('44',16),'hex'),'fixture','installed')`,
		account, syncDMarker)
	commitment := SyncWriterCoverageCommitment()
	syncDExec(t, tx, site+": capture seed failed", `INSERT INTO sync_capture
		(account_id,capture_epoch,lifecycle_epoch,restore_marker,capability,coverage_state,
		 protocol_version,min_writer_schema,min_writer_capability,coverage_manifest_version,coverage_manifest_commitment)
		VALUES ($1,1,0,decode($2,'hex'),'preferences.put','bootstrapping',1,3,'preferences.put',$3,$4)`,
		account, syncDMarker, syncDManifest, commitment[:])
	syncDExec(t, tx, site+": rights seed failed", `INSERT INTO sync_writer_capabilities
		(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
		SELECT $1,coalesce(nullif($3::text,''),session_user),need,$2,0,true,1 FROM unnest(ARRAY[
		'preferences.d.inspect','preferences.d.new','preferences.d.reuse','preferences.d.source','preferences.put']) AS need`,
		account, syncDManifest, principal)
}

func syncDExec(t *testing.T, tx *sql.Tx, failure, statement string, args ...any) {
	t.Helper()
	_, err := tx.ExecContext(context.Background(), statement, args...)
	syncDAssert(t, err == nil, failure)
}

type syncDBindingFixture struct {
	db                    *sql.DB
	t                     *testing.T
	tx                    *sql.Tx
	account, realm, agent string
	// site labels a peer fixture, so a helper reached from the main fixture
	// and from its peer in one leaf reports distinct fatal texts (A34).
	site     string
	realOpen bool
	xid      int64
	pid      int
	// refusalLog, when set, receives a refusal leaf's failure text in place
	// of the test (A116): Helpers/RefusedFailsItsLeaf drives the wrapper
	// reserveRefused itself with it.
	refusalLog *[]string
}

func (f syncDBindingFixture) text(failure string) string {
	if f.site == "" {
		return failure
	}
	return f.site + ": " + failure
}

func (f syncDBindingFixture) exec(failure, statement string, args ...any) {
	f.t.Helper()
	syncDExec(f.t, f.tx, f.text(failure), statement, args...)
}

func (f syncDBindingFixture) controlCount(want int, failure string) {
	f.t.Helper()
	var got int
	err := f.tx.QueryRowContext(context.Background(), `SELECT count(*) FROM sync_writer_capabilities
		WHERE account_id = $1 AND principal = session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&got)
	syncDAssert(f.t, err == nil && got == want, f.text(failure))
}

func (f *syncDBindingFixture) physical() {
	f.t.Helper()
	err := f.tx.QueryRowContext(context.Background(), "SELECT pg_current_xact_id()::text::bigint, pg_backend_pid()").Scan(&f.xid, &f.pid)
	syncDAssert(f.t, err == nil, f.text("transaction XID or backend PID unavailable"))
}

func (f *syncDBindingFixture) bind(mode string) {
	f.t.Helper()
	f.bindWithIssuer(mode, syncDOp, nil)
}

func (f *syncDBindingFixture) bindWithIssuer(mode, op string, issuer any) {
	f.t.Helper()
	if f.realOpen {
		f.bindThroughOpen(mode, op, issuer)
		return
	}
	f.physical()
	f.exec("binding sentinel lock failed", "SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
	f.insertControl(mode, op, issuer, "", "{}")
}

// insertControl writes the control row the way the binding does, without the
// sentinel; leaves that hold only a near-sentinel lock call it directly. A
// non-empty marker replaces the capability and override is merged into the
// capsule as inserted, so census leaves can seed one wrong immutable field.
func (f *syncDBindingFixture) insertControl(mode, op string, issuer any, marker, override string) {
	f.t.Helper()
	f.exec("binding control row insert failed", `INSERT INTO sync_writer_capabilities
		(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
		SELECT $1,session_user,coalesce(nullif($9::text,''),'$d/open/' || $2::bigint::text || '/' || $3::integer::text),
			(jsonb_build_object('v',1,'account',$1::text,'xid',$2::bigint::text,'pid',$3::integer,
				'principal',session_user::text,'mode',$4::text,'op',$5::text,'realm',$6::text,'agent',$7::text,
				'fence',jsonb_build_object('capture_epoch',capture_epoch::text,'lifecycle_epoch',lifecycle_epoch::text,
					'restore_marker',encode(restore_marker,'hex'),'manifest',coverage_manifest_version,
					'commitment',encode(coverage_manifest_commitment,'hex')),
				'incoming','{}'::jsonb,'expected','{}'::jsonb,'effective','{}'::jsonb,'collision',false,
				'issuer',CASE WHEN $4 <> 'source' THEN coalesce($8::jsonb,jsonb_build_object('issuer_id','fixture-issuer',
					'issuer_lifecycle_epoch','0','issuer_restore_marker',encode(restore_marker,'hex'),
					'authority_stream','fixture-stream','issuer_authority_epoch','{"epoch":"0","scope":"account"}',
					'signing_key_id','fixture-key')) END,
				'disposition',CASE WHEN $4 = 'source' THEN 'source' ELSE 'absent' END,
				'candidate',CASE WHEN $4 = 'source' THEN '1' END,'original',NULL,'phase','initial') || $10::jsonb)::text,0,false,1
		FROM sync_capture WHERE account_id = $1`, f.account, f.xid, f.pid, mode, op, f.realm, f.agent, issuer, marker, override)
	f.controlCount(1, "binding control row was not created")
}

func (f syncDBindingFixture) patch(failure, patch string) {
	f.t.Helper()
	f.exec(failure, `UPDATE sync_writer_capabilities SET manifest_version=(manifest_version::jsonb || $2::jsonb)::text
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account, patch)
}

func (f syncDBindingFixture) preflight(op, mode string) *sql.Row {
	return f.tx.QueryRowContext(context.Background(),
		"SELECT count(*) FROM sync_d_preflight($1,decode($2,'hex'),$3,$4,$5)", f.account, op, mode, f.realm, f.agent)
}

func (f syncDBindingFixture) required(op string, xid int64, pid int, need any) *sql.Row {
	return f.tx.QueryRowContext(context.Background(),
		"SELECT sync_d_require($1,decode($2,'hex'),$3,$4,$5)::text", f.account, op, xid, pid, need)
}

func (f syncDBindingFixture) statement(row func() *sql.Row, state, message string) {
	f.t.Helper()
	f.exec(message+": probe savepoint failed", "SAVEPOINT sync_d_probe")
	syncDAssert(f.t, syncTestSQLState(row().Scan(new(string))) == state, f.text(message))
	f.exec(message+": probe savepoint rollback failed", "ROLLBACK TO SAVEPOINT sync_d_probe")
	f.exec(message+": probe savepoint release failed", "RELEASE SAVEPOINT sync_d_probe")
}

func (f syncDBindingFixture) phase(want, need, failure string) string {
	f.t.Helper()
	var got, stored string
	ctx := context.Background()
	err := f.required(syncDOp, f.xid, f.pid, need).Scan(&got)
	syncDAssert(f.t, err == nil, f.text(failure+": require did not return a capsule"))
	err = f.tx.QueryRowContext(ctx, `SELECT manifest_version FROM sync_writer_capabilities
		WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`, f.account).Scan(&stored)
	syncDAssert(f.t, err == nil, f.text(failure+": stored capsule unavailable"))
	syncDAssert(f.t, got == stored && strings.Contains(got, `"phase": "`+want+`"`), f.text(failure+": require returned the wrong phase or capsule"))
	return got
}

func (f syncDBindingFixture) capability(need string) {
	f.t.Helper()
	f.exec("fixture right "+need+" could not be disabled", "UPDATE sync_writer_capabilities SET enabled=false WHERE account_id=$1 AND capability=$2", f.account, need)
}

func (f syncDBindingFixture) operation(failure, op, state string, seq int) {
	f.t.Helper()
	f.exec(failure, `INSERT INTO sync_operations(account_id,operation_id,original_lifecycle_epoch,original_restore_marker,
		original_capture_epoch,original_installation,original_replica,original_write_lineage,original_sequence,
		operation_kind,envelope_version,schema_version,protocol_version,comparison_key_id,input_commitment,admission_state,receipt_ref)
		VALUES ($1,decode($2,'hex'),0,decode($3,'hex'),1,'installation','replica','lineage',$4,'preferences.put',
		1,1,1,'fixture-comparison',decode(repeat('cc',32),'hex'),$5,CASE WHEN $5 = 'terminal' THEN decode($2,'hex') END)`,
		f.account, op, syncDMarker, seq, state)
}

func TestSyncDAdmissionSQL(t *testing.T) {
	t.Run("Bind", func(t *testing.T) {
		db, schema := newSyncDAdmissionFixture(t)
		ctx := context.Background()
		visited := map[string]bool{}
		leaf := func(t *testing.T, name string, run func(*testing.T)) {
			t.Run(name, func(t *testing.T) {
				run(t)
				syncDAssert(t, !visited[t.Name()], "leaf visited more than once")
				visited[t.Name()] = true
			})
		}
		leaf(t, "OrdinaryV3", func(t *testing.T) {
			syncDAssert(t, assertSyncDAdmissionCatalog(ctx, db, schema, false), "ordinary v3 unexpectedly has admission draft objects")
		})
		syncDInstallationLeaves(t, db, schema, leaf)
		loadSyncDAdmissionDraft(t, db, schema, false)
		leaf(t, "DraftNamespace", func(t *testing.T) {
			syncDAssert(t, assertSyncDAdmissionCatalog(ctx, db, schema, true), "draft namespace catalog mismatch")
			syncDAssert(t, assertSyncDAdmissionTriggerWhen(ctx, db, schema), "draft namespace trigger WHEN predicate mismatch")
		})
		runGroup := func(group, names string, run func(syncDBindingFixture, string) string) {
			t.Run(group, func(t *testing.T) {
				for _, name := range strings.Fields(names) {
					leaf(t, name, func(t *testing.T) {
						account := "fixture." + strings.ReplaceAll(group, "/", ".") + "." + name
						conn, err := db.Conn(ctx)
						syncDAssert(t, err == nil, "fixture database connection unavailable")
						defer func() { _ = conn.Close() }()
						tx, err := conn.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
						syncDAssert(t, err == nil, "fixture transaction did not begin")
						defer func() { _ = tx.Rollback() }()
						f := syncDBindingFixture{t: t, tx: tx, db: db, account: account, realm: account + ".realm", agent: account + ".agent"}
						syncDSeed(t, tx, "leaf fixture", f.account, f.realm, f.agent, "")
						want := run(f, name)
						if want == "" {
							want = "0/0/0/0/0/0/0/0/0/0"
						}
						// Separate backend observes the committed postimage.
						_ = tx.Rollback()
						var got string
						err = db.QueryRowContext(ctx, `SELECT concat_ws('/',
							(SELECT count(*) FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'),
							(SELECT count(*) FROM sync_operations WHERE account_id=$1),
							(SELECT count(*) FROM sync_tx_admissions WHERE account_id=$1),
							(SELECT count(*) FROM sync_bundles WHERE account_id=$1),
							(SELECT count(*) FROM sync_bundle_operations WHERE account_id=$1),
							(SELECT count(*) FROM sync_finalized_counter WHERE account_id=$1),
							(SELECT count(*) FROM sync_receipts WHERE account_id=$1),
							(SELECT count(*) FROM sync_publication_outbox WHERE account_id=$1),
							(SELECT count(*) FROM sync_reuse_refusals WHERE account_id=$1),
							(SELECT count(*) FROM sync_acceptance_counter WHERE account_id=$1))`, f.account).Scan(&got)
						syncDAssert(t, err == nil && got == want, "committed fixture row counts mismatch")
					})
				}
			})
		}
		runGroup("Preflight", "Authorized Denied WrongManifest MalformedAddress UnderOtherBinding "+syncDPreflightAdditions+" "+syncDCensusPreflightAdditions, syncDPreflightLeaves)
		runGroup("Require", "BeforeOpen QualifiedInspect QualifiedNew QualifiedReuse QualifiedSource Unknown Null NeitherModeSource SourceCannotInspect NewNeedsInspect ReuseNeedsInspect MissingNew MissingReuse SourceNeedsOriginal MissingInspect LostTarget ChangedFence SourceCannotNew SourceCannotReuse DenialBeforeIntegrity "+syncDCensusRequireAdditions, syncDRequireLeaves)
		runGroup("StaleHeader", "Xid PID Operation", syncDStaleHeaderLeaf)
		runGroup("Phase", "Initial Unknown ObservedClean StagedCommit ReservedCommit UnknownCommit ExactRepeat "+syncDElementPhaseAdditions, func(f syncDBindingFixture, name string) string {
			if name == "ExactRepeat" {
				return syncDOpenPhaseLeaves(f, name)
			}
			return syncDPhaseLeaves(f, name)
		})
		runGroup("Cleanup", "Commit Rollback Immediate Missing Tampered PreheldSentinel ImmediateAfterDone TwoControlRows LaterSavepoint InitiallyImmediate "+syncDCensusCleanupAdditions+" "+syncDElementCleanupAdditions, func(f syncDBindingFixture, name string) string {
			if name == "LaterSavepoint" || name == "InitiallyImmediate" {
				return syncDOpenCleanupLeaves(f, name)
			}
			return syncDCleanupLeaves(f, name)
		})
		runGroup("Ledger", "CapsulePhysicalDiscriminator ExactBackendKey", func(f syncDBindingFixture, name string) string {
			if name == "ExactBackendKey" {
				return syncDOpenLedgerLeaves(f, name)
			}
			f.bind("inbound")
			f.patch("capsule physical discriminator patch failed", fmt.Sprintf(`{"pid":%d}`, f.pid+1))
			f.statement(func() *sql.Row { return f.required(syncDOp, f.xid, f.pid, "preferences.d.inspect") }, "D0001", "capsule physical discriminator mismatch did not return D0001")
			return ""
		})
		runGroup("Closure", "SourceClosureShape SourceUnsealed SourceWrongMember SourceWrongPosition SourceExtraMember SourceWrongBackend SourceReplay SourceMissingAdmission SourceWrongOrder InboundHealthy InboundRefusalHealthy InboundMissingReceipt InboundMissingOutbox InboundWrongOrdinal InboundWrongDescriptor InboundWrongPrefix InboundWrongReceipt ReuseHealthy ReuseMissingRefusal ReuseWrongPrefix ReuseMissingOutbox "+syncDClosureAdditions+" "+syncDCensusClosureAdditions+" "+syncDRefusalClosureAdditions, syncDClosureLeaves)
		syncDOpenLeaves(runGroup, t, db, leaf)
		var got []string
		for path := range visited {
			got = append(got, path)
		}
		slices.Sort(got)
		want := strings.Fields(syncDFoundationPaths + syncDCensusPaths + syncDElementPaths + syncDOpenPaths + syncDOpenShapeCensusPaths + syncDOpenLivePaths +
			syncDOpenCensusPaths + syncDRefusalLocatorBindPaths)
		slices.Sort(want)
		syncDAssert(t, slices.Equal(got, want), "binding leaf census mismatch")
	})
	t.Run("Read", syncDReadParent)
	t.Run("Observe", syncDObserveParent)
	t.Run("Observe2", syncDObserve2Parent)
	t.Run("Observe3", syncDObserve3Parent)
	t.Run("Stage", syncDStageParent)
	t.Run("Reserve", syncDReserveParent)
	t.Run("Finish", syncDFinishParent)
}

func syncDPreflightLeaves(f syncDBindingFixture, name string) string {
	if syncDCensusPreflight(f, name) || syncDAdditionalPreflight(f, name) {
		return ""
	}
	assertPreflight := func(op, mode, failure string) {
		var count int
		syncDAssert(f.t, f.preflight(op, mode).Scan(&count) == nil && count == 1, failure)
	}
	switch name {
	case "Authorized":
		assertPreflight(syncDOp, "inbound", "eligible inbound preflight did not return one row")
		f.operation("authorized fixture operation insert failed", syncDOp, "admitted", 3)
		assertPreflight(syncDOp, "inbound", "eligible inbound preflight with an operation did not return one row")
		f.capability("preferences.put")
		assertPreflight(syncDOp, "source", "eligible source preflight did not return one row without the original write right")
		var noAdvisory bool
		err := f.tx.QueryRowContext(context.Background(), `SELECT NOT EXISTS
			(SELECT FROM pg_locks WHERE pid=pg_backend_pid() AND locktype='advisory')`).Scan(&noAdvisory)
		syncDAssert(f.t, err == nil && noAdvisory, "preflight unexpectedly acquired an advisory lock")
	case "Denied":
		f.capability("preferences.d.inspect")
	case "WrongManifest":
		f.exec("wrong manifest fixture could not change the live commitment", "UPDATE sync_capture SET coverage_manifest_commitment=decode(repeat('99',32),'hex') WHERE account_id=$1", f.account)
	case "UnderOtherBinding":
		f.bind("inbound")
		f.statement(func() *sql.Row { return f.preflight(syncDPeerOp, "inbound") }, "D0001", "different operation on the same binding did not return D0001")
		assertPreflight(syncDOp, "inbound", "bound operation preflight did not return one row after stale operation denial")
		f.phase("initial", "preferences.d.inspect", "bound operation binding after the stale operation denial")
		return ""
	}
	if name != "Authorized" {
		op := syncDOp
		if name == "MalformedAddress" {
			op = "01"
		}
		f.statement(func() *sql.Row { return f.preflight(op, "inbound") }, "D0001", "ineligible preflight did not return D0001")
	}
	f.controlCount(0, "preflight leaf left a control row")
	return ""
}

func syncDRequireLeaves(f syncDBindingFixture, name string) string {
	if syncDCensusRequire(f, name) || syncDAdditionalRequire(f, name) {
		return ""
	}
	const inspect = "preferences.d.inspect"
	mode := "inbound"
	needs := map[string]string{"QualifiedNew": "preferences.d.new", "QualifiedReuse": "preferences.d.reuse",
		"QualifiedSource": "preferences.d.source", "NeitherModeSource": "preferences.d.source",
		"NewNeedsInspect": "preferences.d.new", "ReuseNeedsInspect": "preferences.d.reuse",
		"MissingNew": "preferences.d.new", "MissingReuse": "preferences.d.reuse", "SourceNeedsOriginal": "preferences.d.source",
		"Unknown": "inspect"}
	if name == "QualifiedSource" || name == "SourceCannotInspect" || name == "SourceNeedsOriginal" {
		mode = "source"
	}
	need := needs[name]
	if need == "" {
		need = inspect
	}
	if name == "BeforeOpen" {
		f.physical()
	} else {
		f.bind(mode)
	}
	switch name {
	case "QualifiedInspect", "QualifiedNew", "QualifiedReuse", "QualifiedSource":
		f.phase("initial", need, "qualified require")
		return ""
	case "NewNeedsInspect", "ReuseNeedsInspect", "MissingInspect":
		f.capability(inspect)
	case "MissingNew", "MissingReuse":
		f.capability(need)
	case "SourceNeedsOriginal":
		f.capability("preferences.put")
	case "Unknown":
		f.exec("unknown need fixture could not insert the same-named right", `INSERT INTO sync_writer_capabilities(account_id,principal,capability,manifest_version,revoked_generation,enabled,capture_epoch)
			VALUES ($1,session_user,'inspect',$2,0,true,1)`, f.account, syncDManifest)
	case "LostTarget":
		// This owner fixture changes only the live target seen by require.
		f.exec("lost target fixture could not suspend the agent writer guard", "ALTER TABLE agents DISABLE TRIGGER sync_writer_guard")
		f.exec("lost target fixture could not suspend the agent writer touch", "ALTER TABLE agents DISABLE TRIGGER sync_writer_touch")
		f.exec("lost target fixture could not delete the agent", "UPDATE agents SET deleted_at=now() WHERE id=$1", f.agent)
	case "ChangedFence":
		f.exec("changed fence fixture could not move the live lifecycle epoch", "UPDATE sync_capture SET lifecycle_epoch=lifecycle_epoch+1 WHERE account_id=$1", f.account)
	}
	var requested any = need
	if name == "Null" {
		requested = nil
	}
	f.statement(func() *sql.Row { return f.required(syncDOp, f.xid, f.pid, requested) }, "D0001", "ineligible require did not return D0001")
	if name == "BeforeOpen" {
		f.controlCount(0, "require before open created a control row")
	} else {
		f.controlCount(1, "require probe removed the control row")
	}
	return ""
}

func syncDPhaseLeaves(f syncDBindingFixture, name string) string {
	if syncDElementPhase(f, name) {
		return ""
	}
	if name == "UnknownCommit" {
		f.bind("inbound")
		f.patch("unknown phase commit patch failed", `{"phase":"foreign"}`)
		syncDAssert(f.t, syncTestSQLState(f.tx.Commit()) == "D0003", "unknown phase commit did not return D0003")
		return ""
	}
	f.bind("inbound")
	phase := map[string]string{"Initial": "initial", "Unknown": "foreign", "ObservedClean": "observed", "StagedCommit": "staged", "ReservedCommit": "reserved"}[name]
	f.patch("phase patch failed", fmt.Sprintf(`{"phase":%q}`, phase))
	if name == "Unknown" {
		f.statement(func() *sql.Row { return f.required(syncDOp, f.xid, f.pid, "preferences.d.inspect") }, "D0003", "unknown phase on an authorized binding did not return D0003")
		return ""
	}
	f.phase(phase, "preferences.d.inspect", "patched phase require")
	err := f.tx.Commit()
	if name == "StagedCommit" || name == "ReservedCommit" {
		syncDAssert(f.t, syncTestSQLState(err) == "D0003", "incomplete phase commit did not return D0003")
	} else {
		syncDAssert(f.t, err == nil, "initial or observed phase commit failed")
	}
	return ""
}

func syncDCleanupLeaves(f syncDBindingFixture, name string) string {
	if syncDCensusCleanup(f, name) || syncDElementCleanup(f, name) {
		return ""
	}
	if name == "PreheldSentinel" {
		f.physical()
		f.exec("preheld sentinel fixture could not take the sentinel", "SELECT pg_advisory_xact_lock(130984,pg_backend_pid())")
		f.statement(func() *sql.Row { return f.preflight(syncDOp, "inbound") }, "D0001", "preheld sentinel without a binding did not return D0001")
		f.controlCount(0, "preheld sentinel probe created a control row")
		return ""
	}
	f.bind("inbound")
	switch name {
	case "ImmediateAfterDone":
		f.inboundClosure("InboundHealthy", syncDOp)
		_, err := f.tx.ExecContext(context.Background(), "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		syncDAssert(f.t, err == nil, "forcing immediate on a complete binding failed")
		f.controlCount(0, "immediate cleanup after done left the control row")
	case "TwoControlRows":
		// The fixture owner can seed two distinct accounts. Each deferred firing
		// must clean up its own row. The future open entry controls admission.
		peer := syncDBindingFixture{t: f.t, tx: f.tx, account: f.account + ".peer", realm: f.realm + ".peer", agent: f.agent + ".peer", site: "peer"}
		syncDSeed(f.t, f.tx, "two control rows peer fixture", peer.account, peer.realm, peer.agent, "")
		peer.bind("inbound")
		_, err := f.tx.ExecContext(context.Background(), "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		syncDAssert(f.t, err == nil, "forcing two deferred binding cleanups failed")
		var remaining int
		err = f.tx.QueryRowContext(context.Background(), `SELECT count(*) FROM sync_writer_capabilities
			WHERE account_id IN ($1,$2) AND capability LIKE '$d/open/%'`, f.account, peer.account).Scan(&remaining)
		syncDAssert(f.t, err == nil && remaining == 0, "a control row remained after both deferred cleanups")
	case "Rollback":
		syncDAssert(f.t, f.tx.Rollback() == nil, "binding rollback failed")
	case "Immediate":
		f.exec("forcing immediate cleanup before done failed", "SET CONSTRAINTS sync_d_binding_end IMMEDIATE")
		f.controlCount(0, "immediate cleanup before done left the control row")
		var held bool
		err := f.tx.QueryRowContext(context.Background(), `SELECT EXISTS (SELECT FROM pg_locks WHERE pid=pg_backend_pid()
			AND locktype='advisory' AND classid=130984 AND objid=pg_backend_pid()::oid AND objsubid=2 AND granted)`).Scan(&held)
		syncDAssert(f.t, err == nil && held, "immediate cleanup released the transaction advisory lock")
		f.statement(func() *sql.Row { return f.required(syncDOp, f.xid, f.pid, "preferences.d.inspect") }, "D0001", "require after immediate cleanup did not return D0001")
		syncDAssert(f.t, f.tx.Commit() == nil, "commit after immediate cleanup failed")
	case "Commit":
		syncDAssert(f.t, f.tx.Commit() == nil, "binding cleanup commit failed")
	case "Missing":
		f.exec("missing control row fixture could not delete the row", "DELETE FROM sync_writer_capabilities WHERE account_id=$1 AND capability LIKE '$d/open/%'", f.account)
		syncDAssert(f.t, syncTestSQLState(f.tx.Commit()) == "D0003", "missing control row commit did not return D0003")
	case "Tampered":
		f.patch("tampered capsule patch failed", fmt.Sprintf(`{"op":%q}`, syncDPeerOp))
		syncDAssert(f.t, syncTestSQLState(f.tx.Commit()) == "D0003", "changed immutable capsule commit did not return D0003")
	}
	return ""
}

const syncDFoundationPaths = `
TestSyncDAdmissionSQL/Bind/Closure/SourceOtherTx
TestSyncDAdmissionSQL/Bind/Closure/SourceOtherPrincipal
TestSyncDAdmissionSQL/Bind/Closure/SourceOtherCapability
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongAdmissionOperation
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongFence
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongLifecycleFence
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongRestoreFence
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongBundleTx
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongBundleCapture
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongBundleLifecycle
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongBundleRestore
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongCounter
TestSyncDAdmissionSQL/Bind/Closure/SourcePriorMismatch
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongGroup
TestSyncDAdmissionSQL/Bind/Closure/SourceAdmissionAccount
TestSyncDAdmissionSQL/Bind/Closure/SourceBundleAccount
TestSyncDAdmissionSQL/Bind/Closure/SourceCounterAccount
TestSyncDAdmissionSQL/Bind/Closure/SourceMemberCountAccount
TestSyncDAdmissionSQL/Bind/Closure/SourceMemberLookupAccount
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptStream
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptOrdinal
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptSettledAt
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptIssuerID
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptIssuerLifecycle
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptIssuerRestore
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptIssuerAuthorityEpoch
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptSigningKey
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptComparisonKey
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptInputCommitment
TestSyncDAdmissionSQL/Bind/Closure/InboundReceiptAccount
TestSyncDAdmissionSQL/Bind/Closure/InboundOutboxAccount
TestSyncDAdmissionSQL/Bind/Closure/InboundOutboxStream
TestSyncDAdmissionSQL/Bind/Closure/InboundOutboxProofKind
TestSyncDAdmissionSQL/Bind/Closure/InboundReservationStream
TestSyncDAdmissionSQL/Bind/Closure/InboundReservationOrdinal
TestSyncDAdmissionSQL/Bind/Closure/InboundReservationPreviousPrefix
TestSyncDAdmissionSQL/Bind/Closure/ReuseWrongCommitment
TestSyncDAdmissionSQL/Bind/Closure/ReuseWrongComparisonKey
TestSyncDAdmissionSQL/Bind/Closure/ReuseEqualCommitment
TestSyncDAdmissionSQL/Bind/Install/History
TestSyncDAdmissionSQL/Bind/Install/Unapplied
TestSyncDAdmissionSQL/Bind/Install/TempShadow
TestSyncDAdmissionSQL/Bind/Install/UnloggedVersion
TestSyncDAdmissionSQL/Bind/Install/UnloggedRelation
TestSyncDAdmissionSQL/Bind/Install/PredecessorDefiner
TestSyncDAdmissionSQL/Bind/Install/SchemaWithDollar
TestSyncDAdmissionSQL/Bind/Install/Repeat
TestSyncDAdmissionSQL/Bind/Cleanup/ImmediateAfterDone
TestSyncDAdmissionSQL/Bind/Cleanup/TwoControlRows
TestSyncDAdmissionSQL/Bind/Phase/UnknownCommit
TestSyncDAdmissionSQL/Bind/Require/SourceCannotNew
TestSyncDAdmissionSQL/Bind/Require/SourceCannotReuse
TestSyncDAdmissionSQL/Bind/Require/DenialBeforeIntegrity
TestSyncDAdmissionSQL/Bind/Preflight/SourceRight
TestSyncDAdmissionSQL/Bind/Preflight/ClosedAccount
TestSyncDAdmissionSQL/Bind/Preflight/SuspendedAccount
TestSyncDAdmissionSQL/Bind/Preflight/DeletedRealm
TestSyncDAdmissionSQL/Bind/Preflight/CaptureEpoch
TestSyncDAdmissionSQL/Bind/Preflight/MinWriter
TestSyncDAdmissionSQL/Bind/Preflight/MinWriterCapability
TestSyncDAdmissionSQL/Bind/Preflight/ManifestVersion
TestSyncDAdmissionSQL/Bind/Preflight/CapabilityManifest
TestSyncDAdmissionSQL/Bind/Preflight/UnknownMode
TestSyncDAdmissionSQL/Bind/Preflight/MalformedAccount
TestSyncDAdmissionSQL/Bind/Preflight/MalformedRealm
TestSyncDAdmissionSQL/Bind/Preflight/MalformedAgent
TestSyncDAdmissionSQL/Bind/Preflight/OrdinaryCapabilityBesideControl
TestSyncDAdmissionSQL/Bind/OrdinaryV3 TestSyncDAdmissionSQL/Bind/DraftNamespace
TestSyncDAdmissionSQL/Bind/Preflight/Authorized TestSyncDAdmissionSQL/Bind/Preflight/Denied
TestSyncDAdmissionSQL/Bind/Preflight/WrongManifest TestSyncDAdmissionSQL/Bind/Preflight/MalformedAddress
TestSyncDAdmissionSQL/Bind/Preflight/UnderOtherBinding
TestSyncDAdmissionSQL/Bind/Require/BeforeOpen TestSyncDAdmissionSQL/Bind/Require/QualifiedInspect
TestSyncDAdmissionSQL/Bind/Require/QualifiedNew TestSyncDAdmissionSQL/Bind/Require/QualifiedReuse
TestSyncDAdmissionSQL/Bind/Require/QualifiedSource TestSyncDAdmissionSQL/Bind/Require/Unknown TestSyncDAdmissionSQL/Bind/Require/Null
TestSyncDAdmissionSQL/Bind/Require/NeitherModeSource TestSyncDAdmissionSQL/Bind/Require/SourceCannotInspect
TestSyncDAdmissionSQL/Bind/Require/NewNeedsInspect TestSyncDAdmissionSQL/Bind/Require/ReuseNeedsInspect
TestSyncDAdmissionSQL/Bind/Require/MissingNew TestSyncDAdmissionSQL/Bind/Require/MissingReuse
TestSyncDAdmissionSQL/Bind/Require/SourceNeedsOriginal TestSyncDAdmissionSQL/Bind/Require/MissingInspect
TestSyncDAdmissionSQL/Bind/Require/LostTarget TestSyncDAdmissionSQL/Bind/Require/ChangedFence
TestSyncDAdmissionSQL/Bind/StaleHeader/Xid TestSyncDAdmissionSQL/Bind/StaleHeader/PID TestSyncDAdmissionSQL/Bind/StaleHeader/Operation
TestSyncDAdmissionSQL/Bind/Phase/Initial TestSyncDAdmissionSQL/Bind/Phase/Unknown TestSyncDAdmissionSQL/Bind/Phase/ObservedClean
TestSyncDAdmissionSQL/Bind/Phase/StagedCommit TestSyncDAdmissionSQL/Bind/Phase/ReservedCommit
TestSyncDAdmissionSQL/Bind/Cleanup/Commit TestSyncDAdmissionSQL/Bind/Cleanup/Rollback TestSyncDAdmissionSQL/Bind/Cleanup/Immediate
TestSyncDAdmissionSQL/Bind/Cleanup/Missing TestSyncDAdmissionSQL/Bind/Cleanup/Tampered TestSyncDAdmissionSQL/Bind/Cleanup/PreheldSentinel
TestSyncDAdmissionSQL/Bind/Ledger/CapsulePhysicalDiscriminator
TestSyncDAdmissionSQL/Bind/Closure/SourceClosureShape TestSyncDAdmissionSQL/Bind/Closure/SourceUnsealed
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongMember TestSyncDAdmissionSQL/Bind/Closure/SourceWrongPosition
TestSyncDAdmissionSQL/Bind/Closure/SourceExtraMember TestSyncDAdmissionSQL/Bind/Closure/SourceWrongBackend
TestSyncDAdmissionSQL/Bind/Closure/SourceReplay TestSyncDAdmissionSQL/Bind/Closure/SourceMissingAdmission
TestSyncDAdmissionSQL/Bind/Closure/SourceWrongOrder
TestSyncDAdmissionSQL/Bind/Closure/InboundHealthy TestSyncDAdmissionSQL/Bind/Closure/InboundRefusalHealthy
TestSyncDAdmissionSQL/Bind/Closure/InboundMissingReceipt TestSyncDAdmissionSQL/Bind/Closure/InboundMissingOutbox
TestSyncDAdmissionSQL/Bind/Closure/InboundWrongOrdinal TestSyncDAdmissionSQL/Bind/Closure/InboundWrongDescriptor
TestSyncDAdmissionSQL/Bind/Closure/InboundWrongPrefix TestSyncDAdmissionSQL/Bind/Closure/InboundWrongReceipt
TestSyncDAdmissionSQL/Bind/Closure/ReuseHealthy TestSyncDAdmissionSQL/Bind/Closure/ReuseMissingRefusal
TestSyncDAdmissionSQL/Bind/Closure/ReuseWrongPrefix TestSyncDAdmissionSQL/Bind/Closure/ReuseMissingOutbox
`
