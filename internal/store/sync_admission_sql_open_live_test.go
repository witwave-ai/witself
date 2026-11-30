package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

const syncDOpenLiveNames = "NullAccount NullRealm NullAgent NullOperation MalformedOperation NullMode UnknownMode " +
	"MalformedAccount MalformedRealm MalformedAgent ClosedAccount SuspendedAccount MinWriterSchema MinWriterCapability " +
	"CaptureManifest CaptureCommitment DeletedRealm DeletedAgent ForeignRealm WrongRealm ForeignAgent UnknownAgent " +
	"RightRevoked RightWrongEpoch RightWrongManifest RightWrongPrincipal RightForeignAccount RightWrongKind " +
	"SourceRightDisabled SourcePutOtherPrincipal SourceCaptureEpoch SourceLifecycleEpoch SourceRestoreMarker CounterForeignEpoch CounterForeignAccount " +
	"CaptureSuspended CaptureForeignAccount ClosedAccountDecoy OrdinaryRowBesideBinding InvalidCapsuleJson OneKeySentinel " +
	"WrongSentinelClass WrongSentinelObject OtherBackendSentinel IndexedMalformedLabel OccupiedMalformedLabel OccupiedWrongKind " +
	"OccupiedStaged OccupiedAdmittedWithReference OccupiedTerminalWithoutReceipt"

const syncDOpenLivePaths = `
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/NullAccount
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/NullRealm
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/NullAgent
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/NullOperation
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/MalformedOperation
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/NullMode
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/UnknownMode
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/MalformedAccount
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/MalformedRealm
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/MalformedAgent
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/ClosedAccount
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/SuspendedAccount
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/MinWriterSchema
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/MinWriterCapability
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/CaptureManifest
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/CaptureCommitment
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/DeletedRealm
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/DeletedAgent
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/ForeignRealm
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/WrongRealm
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/ForeignAgent
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/UnknownAgent
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/RightRevoked
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/RightWrongEpoch
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/RightWrongManifest
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/RightWrongPrincipal
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/RightForeignAccount
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/RightWrongKind
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/SourceRightDisabled
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/SourcePutOtherPrincipal
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/SourceCaptureEpoch
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/SourceLifecycleEpoch
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/SourceRestoreMarker
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/CounterForeignEpoch
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/CounterForeignAccount
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/CaptureSuspended
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/CaptureForeignAccount
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/ClosedAccountDecoy
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/OrdinaryRowBesideBinding
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/InvalidCapsuleJson
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/OneKeySentinel
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/WrongSentinelClass
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/WrongSentinelObject
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/OtherBackendSentinel
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/IndexedMalformedLabel
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/OccupiedMalformedLabel
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/OccupiedWrongKind
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/OccupiedStaged
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/OccupiedAdmittedWithReference
TestSyncDAdmissionSQL/Bind/OpenLiveCensus/OccupiedTerminalWithoutReceipt
`

func syncDOpenLiveLeaves(f syncDBindingFixture, name string) string {
	site := "opening live predicate " + name
	in := f.openInput("inbound")
	if syncDOpenAddressLeaf(f, in, name, site) || syncDOpenAuthLeaf(f, in, name, site) ||
		syncDOpenSourceLiveLeaf(f, name, site) || syncDOpenSentinelLeaf(f, in, name, site) ||
		syncDOpenIndexLiveLeaf(f, in, name, site) {
		return ""
	}
	return "unknown opening live predicate leaf"
}

func syncDOpenAddressLeaf(f syncDBindingFixture, in syncDOpenInput, name, site string) bool {
	args := in.args()
	switch name {
	case "NullAccount":
		args[0] = nil
	case "NullOperation":
		args[1] = nil
	case "MalformedOperation":
		args[1] = "01"
	case "NullMode":
		args[2] = nil
	case "UnknownMode":
		args[2] = "other"
	case "NullRealm":
		args[3] = nil
	case "NullAgent":
		args[4] = nil
	case "MalformedAccount", "MalformedRealm", "MalformedAgent":
		account, realm, agent := f.account+".address", f.realm+".address", f.agent+".address"
		switch name {
		case "MalformedAccount":
			account += "!"
		case "MalformedRealm":
			realm += "!"
		case "MalformedAgent":
			agent += "!"
		}
		syncDSeed(f.t, f.tx, "opening address fixture", account, realm, agent, "")
		args = newSyncDOpenInput(account, realm, agent, in.op, in.mode).args()
	default:
		return false
	}
	f.openRejectedTopLevel(args, "D0001", site)
	return true
}

func syncDOpenAuthLeaf(f syncDBindingFixture, in syncDOpenInput, name, site string) bool {
	switch name {
	case "ClosedAccount", "SuspendedAccount", "ClosedAccountDecoy":
		if name == "ClosedAccountDecoy" {
			f.peer("opening closed account decoy")
		}
		f.exec("opening account status fixture could not disable the writer guard", "ALTER TABLE accounts DISABLE TRIGGER sync_writer_guard")
		f.exec("opening account status fixture could not disable the writer touch", "ALTER TABLE accounts DISABLE TRIGGER sync_writer_touch")
		if name != "SuspendedAccount" {
			f.exec("opening account status fixture could not close the account", "UPDATE accounts SET closed_at=now() WHERE id=$1", f.account)
		} else {
			f.exec("opening account status fixture could not suspend the account", "UPDATE accounts SET suspended_at=now() WHERE id=$1", f.account)
		}
	case "MinWriterSchema":
		f.exec("opening minimum schema fixture update failed", "UPDATE sync_capture SET min_writer_schema=4 WHERE account_id=$1", f.account)
	case "MinWriterCapability":
		f.exec("opening minimum capability fixture update failed", "UPDATE sync_capture SET min_writer_capability='other' WHERE account_id=$1", f.account)
	case "CaptureManifest":
		f.exec("opening capture manifest fixture update failed", "UPDATE sync_capture SET coverage_manifest_version='other' WHERE account_id=$1", f.account)
		f.exec("opening rights manifest fixture update failed", "UPDATE sync_writer_capabilities SET manifest_version='other' WHERE account_id=$1", f.account)
	case "CaptureCommitment", "CaptureForeignAccount":
		if name == "CaptureForeignAccount" {
			f.peer("opening foreign capture fixture")
		}
		f.exec("opening commitment fixture update failed", "UPDATE sync_capture SET coverage_manifest_commitment=decode(repeat('99',32),'hex') WHERE account_id=$1", f.account)
	case "DeletedRealm":
		f.exec("opening deleted realm fixture could not disable the writer guard", "ALTER TABLE realms DISABLE TRIGGER sync_writer_guard")
		f.exec("opening deleted realm fixture could not disable the writer touch", "ALTER TABLE realms DISABLE TRIGGER sync_writer_touch")
		f.exec("opening realm fixture soft delete failed", `UPDATE realms SET deleted_at=now(),
			email_route_state='retired',email_route_generation=2,email_route_operation_id='fixture-retirement' WHERE id=$1`, f.realm)
	case "DeletedAgent":
		f.exec("opening deleted agent fixture could not disable the writer guard", "ALTER TABLE agents DISABLE TRIGGER sync_writer_guard")
		f.exec("opening deleted agent fixture could not disable the writer touch", "ALTER TABLE agents DISABLE TRIGGER sync_writer_touch")
		f.exec("opening agent fixture soft delete failed", "UPDATE agents SET deleted_at=now() WHERE id=$1", f.agent)
	case "ForeignRealm":
		peer := f.peer("opening foreign-realm witness")
		in = newSyncDOpenInput(f.account, peer.realm, peer.agent, in.op, in.mode)
	case "WrongRealm":
		in = newSyncDOpenInput(f.account, f.realm+".absent", f.agent, in.op, in.mode)
	case "ForeignAgent":
		f.exec("opening other realm fixture could not disable the realm writer guard", "ALTER TABLE realms DISABLE TRIGGER sync_writer_guard")
		f.exec("opening other realm fixture could not disable the realm writer touch", "ALTER TABLE realms DISABLE TRIGGER sync_writer_touch")
		f.exec("opening other realm fixture could not disable the agent writer guard", "ALTER TABLE agents DISABLE TRIGGER sync_writer_guard")
		f.exec("opening other realm fixture could not disable the agent writer touch", "ALTER TABLE agents DISABLE TRIGGER sync_writer_touch")
		f.exec("opening other realm fixture insert failed", "INSERT INTO realms(id,account_id,name) VALUES ($1,$2,$1)", f.realm+".other", f.account)
		f.exec("opening other agent fixture insert failed", "INSERT INTO agents(id,realm_id,name) VALUES ($1,$2,$1)", f.agent+".other", f.realm+".other")
		in = newSyncDOpenInput(f.account, f.realm, f.agent+".other", in.op, in.mode)
	case "UnknownAgent":
		in = newSyncDOpenInput(f.account, f.realm, f.agent+".absent", in.op, in.mode)
	case "RightRevoked":
		f.statement(func() *sql.Row {
			return f.tx.QueryRowContext(context.Background(), `UPDATE sync_writer_capabilities SET revoked_generation=1
				WHERE account_id=$1 AND principal=session_user AND capability='preferences.d.inspect' RETURNING 1`, f.account)
		}, "23514", "version 3 accepted an enabled right with a nonzero revoked generation")
		f.exec("opening revoked-right fixture update failed", `UPDATE sync_writer_capabilities SET enabled=false,revoked_generation=1
			WHERE account_id=$1 AND principal=session_user AND capability='preferences.d.inspect'`, f.account)
	case "RightWrongEpoch":
		f.exec("opening wrong-right epoch fixture update failed", `UPDATE sync_writer_capabilities SET capture_epoch=2
			WHERE account_id=$1 AND principal=session_user AND capability='preferences.d.inspect'`, f.account)
	case "RightWrongManifest":
		f.exec("opening wrong-right manifest fixture update failed", `UPDATE sync_writer_capabilities SET manifest_version='other'
			WHERE account_id=$1 AND principal=session_user AND capability='preferences.d.inspect'`, f.account)
	case "RightWrongPrincipal":
		f.exec("opening wrong-right principal fixture update failed", `UPDATE sync_writer_capabilities SET principal='fixture-peer'
			WHERE account_id=$1 AND principal=session_user AND capability='preferences.d.inspect'`, f.account)
	case "RightForeignAccount":
		f.peer("opening foreign right fixture")
		f.capability("preferences.d.inspect")
	case "RightWrongKind":
		f.exec("opening wrong-kind right fixture delete failed", `DELETE FROM sync_writer_capabilities
			WHERE account_id=$1 AND principal=session_user AND capability='preferences.d.inspect'`, f.account)
	case "SourceRightDisabled":
		f.capability("preferences.d.source")
		in = f.openInput("source")
	default:
		return false
	}
	f.openRejectedTopLevel(in.args(), "D0001", site)
	return true
}

func syncDOpenSourceLiveLeaf(f syncDBindingFixture, name, site string) bool {
	in := f.openInput("source")
	switch name {
	case "SourcePutOtherPrincipal":
		// A44 (M2): the session keeps only the source right, and another
		// principal holds the original writer right at the same fence.
		f.exec("opening source put of another principal could not drop the other rights", `DELETE FROM sync_writer_capabilities
			WHERE account_id=$1 AND principal=session_user
			AND capability IN ('preferences.d.inspect','preferences.d.new','preferences.d.reuse')`, f.account)
		f.exec("opening source put of another principal could not move the writer right", `UPDATE sync_writer_capabilities SET principal='fixture-peer'
			WHERE account_id=$1 AND principal=session_user AND capability='preferences.put'`, f.account)
		// Not inside a savepoint: there the opening is refused after its
		// insert for another reason (the row belongs to the subtransaction),
		// and this leaf would pass with the principal condition removed.
		f.openRejectedTopLevel(in.args(), "D0001", site)
		return true
	case "SourceCaptureEpoch":
		in.incoming["original_capture_epoch"] = "2"
	case "SourceLifecycleEpoch":
		in.incoming["original_lifecycle_epoch"] = "1"
	case "SourceRestoreMarker":
		in.incoming["original_restore_marker"] = strings.Repeat("44", 16)
	case "CounterForeignEpoch":
		f.exec("opening other epoch frontier insert failed", `INSERT INTO sync_finalized_counter
			(account_id,capture_epoch,last_finalized) VALUES ($1,2,50)`, f.account)
		got := f.openAccepted(in, site)
		f.assertOpenProjection(got, "source", nil, 1, site)
		return true
	case "CounterForeignAccount":
		peer := f.peer("opening foreign frontier fixture")
		f.exec("opening foreign frontier insert failed", `INSERT INTO sync_finalized_counter
			(account_id,capture_epoch,last_finalized) VALUES ($1,1,50)`, peer.account)
		got := f.openAccepted(in, site)
		f.assertOpenProjection(got, "source", nil, 1, site)
		return true
	case "CaptureSuspended":
		f.exec("opening suspended capture fixture update failed", "UPDATE sync_capture SET coverage_state='suspended' WHERE account_id=$1", f.account)
		got := f.openAccepted(in, site)
		f.assertOpenProjection(got, "source", nil, 1, site)
		return true
	default:
		return false
	}
	f.openRejectedTopLevel(in.args(), "D0001", site)
	return true
}

func syncDOpenIndexLiveLeaf(f syncDBindingFixture, in syncDOpenInput, name, site string) bool {
	row := newSyncDOpenRetained(in, syncDPeerOp)
	switch name {
	case "IndexedMalformedLabel":
		row.op = in.op
		row.label = "invalid comparison label"
		f.seedOpenRetained(row, "opening index with malformed comparison label")
		got := f.openAccepted(in, site)
		f.assertOpenProjection(got, "terminal", row.origin, 0, site)
		return true
	case "OccupiedMalformedLabel":
		row.label = "invalid comparison label"
	case "OccupiedWrongKind":
		row.kind = "work.put"
	case "OccupiedStaged":
		row.state = "staged"
	case "OccupiedAdmittedWithReference":
		f.dropOpenStateReferenceCheck()
		row.selfRef = true
	case "OccupiedTerminalWithoutReceipt":
		row.state, row.selfRef = "terminal", true
	default:
		return false
	}
	f.seedOpenRetained(row, "opening occupancy decoy")
	got := f.openAccepted(in, site)
	f.assertOpenProjection(got, "absent", nil, 0, site)
	f.assertOpenCapsule(in, got, false, site)
	return true
}

func syncDOpenSentinelLeaf(f syncDBindingFixture, in syncDOpenInput, name, site string) bool {
	switch name {
	case "OrdinaryRowBesideBinding":
		first := f.openAccepted(in, "opening guard initial control")
		repeat := f.openAccepted(in, "opening guard beside an ordinary grant")
		syncDAssert(f.t, repeat == first, "opening guard changed the projection beside an ordinary grant")
		var ordinary int
		err := f.tx.QueryRowContext(context.Background(), `SELECT count(*) FROM sync_writer_capabilities
			WHERE account_id=$1 AND capability='preferences.d.inspect' AND manifest_version=$2`, f.account, syncDManifest).Scan(&ordinary)
		syncDAssert(f.t, err == nil && ordinary == 1, "opening guard fixture lacks an ordinary grant beside the control")
		var definition string
		err = f.tx.QueryRowContext(context.Background(), `SELECT pg_get_functiondef(
			'sync_d_open(text,bytea,text,text,text,jsonb,jsonb,jsonb)'::regprocedure)`).Scan(&definition)
		syncDAssert(f.t, err == nil, "opening guard could not read the installed function")
		const guard = "CASE WHEN pg_catalog.left(b.capability, 8) = '$d/open/' THEN b.manifest_version::jsonb END"
		syncDAssert(f.t, strings.Contains(strings.Join(strings.Fields(definition), " "), guard), "opening capsule cast lacks the control-row CASE guard")
	case "InvalidCapsuleJson":
		got := f.openAccepted(in, "invalid capsule initial opening")
		f.exec("invalid capsule fixture replacement failed", `UPDATE sync_writer_capabilities SET manifest_version='not json'
			WHERE account_id=$1 AND principal=session_user AND capability=$2`, f.account, fmt.Sprintf("$d/open/%d/%d", got.xid, got.pid))
		f.openRejectedTopLevel(in.args(), "D0001", site)
	case "OneKeySentinel", "WrongSentinelClass", "WrongSentinelObject":
		f.physical()
		variant := map[string]string{
			"OneKeySentinel": "OneKeySentinel", "WrongSentinelClass": "OtherClassSentinel",
			"WrongSentinelObject": "OtherObjectSentinel",
		}[name]
		defer f.sentinelVariant(variant)()
		got := f.openAccepted(in, site)
		f.assertOpenProjection(got, "absent", nil, 0, site)
	case "OtherBackendSentinel":
		syncDOpenOtherBackendSentinel(f, in)
	default:
		return false
	}
	return true
}

func syncDOpenOtherBackendSentinel(f syncDBindingFixture, in syncDOpenInput) {
	f.physical()
	release := f.sentinelVariant("OtherBackendSentinel")
	defer release()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	type opened struct {
		result syncDOpenResult
		err    error
	}
	results := make(chan opened, 1)
	go func() {
		result, err := scanSyncDOpen(ctx, f.tx, in.args())
		results <- opened{result: result, err: err}
	}()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		err := f.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks
			WHERE pid=$1 AND locktype='advisory' AND NOT granted
			  AND classid=130984 AND objid=$1::oid AND objsubid=2)`, f.pid).Scan(&waiting)
		syncDAssert(f.t, err == nil, "opening could not inspect the blocked sentinel key")
		if waiting {
			break
		}
		select {
		case <-results:
			f.t.Fatal("opening treated the other backend's sentinel as its own")
		case <-ctx.Done():
			f.t.Fatal("opening did not wait for the other backend's exact sentinel")
		case <-ticker.C:
		}
	}
	release()
	got := <-results
	syncDAssert(f.t, got.err == nil, "opening did not succeed after the other backend released its sentinel")
	f.openHeader(got.result, "opening after other backend sentinel release")
	f.assertOpenProjection(got.result, "absent", nil, 0, "opening after other backend sentinel release")
}
