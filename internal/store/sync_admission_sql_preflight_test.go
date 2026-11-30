package store

import (
	"context"
	"database/sql"
	"strings"
)

const syncDPreflightAdditions = "SourceRight ClosedAccount SuspendedAccount DeletedRealm CaptureEpoch MinWriter MinWriterCapability ManifestVersion CapabilityManifest UnknownMode MalformedAccount MalformedRealm MalformedAgent OrdinaryCapabilityBesideControl"

func syncDAdditionalPreflight(f syncDBindingFixture, name string) bool {
	ctx := context.Background()
	mode := "inbound"
	var failure string
	switch name {
	case "SourceRight":
		mode = "source"
		f.capability("preferences.d.source")
		failure = "disabled source right did not return D0001"
	case "ClosedAccount":
		f.exec("closed account fixture could not suspend the account writer guard", "ALTER TABLE accounts DISABLE TRIGGER sync_writer_guard")
		f.exec("closed account fixture could not suspend the account writer touch", "ALTER TABLE accounts DISABLE TRIGGER sync_writer_touch")
		f.exec("closed account fixture could not close the account", "UPDATE accounts SET closed_at=now() WHERE id=$1", f.account)
		failure = "closed account did not return D0001"
	case "SuspendedAccount":
		f.exec("suspended account fixture could not suspend the account writer guard", "ALTER TABLE accounts DISABLE TRIGGER sync_writer_guard")
		f.exec("suspended account fixture could not suspend the account writer touch", "ALTER TABLE accounts DISABLE TRIGGER sync_writer_touch")
		f.exec("suspended account fixture could not suspend the account", "UPDATE accounts SET suspended_at=now() WHERE id=$1", f.account)
		failure = "suspended account did not return D0001"
	case "DeletedRealm":
		f.exec("deleted realm fixture could not suspend the realm writer guard", "ALTER TABLE realms DISABLE TRIGGER sync_writer_guard")
		f.exec("deleted realm fixture could not suspend the realm writer touch", "ALTER TABLE realms DISABLE TRIGGER sync_writer_touch")
		f.exec("deleted realm fixture could not delete the realm", "UPDATE realms SET deleted_at=now(),email_route_state='retired',email_route_generation=2,email_route_operation_id='fixture-retirement' WHERE id=$1", f.realm)
		failure = "deleted realm did not return D0001"
	case "CaptureEpoch":
		f.exec("capture epoch fixture could not move the inspect right", "UPDATE sync_writer_capabilities SET capture_epoch=2 WHERE account_id=$1 AND capability='preferences.d.inspect'", f.account)
		failure = "inspect right at another capture epoch did not return D0001"
	case "MinWriter":
		f.exec("minimum writer fixture could not raise the schema", "UPDATE sync_capture SET min_writer_schema=4 WHERE account_id=$1", f.account)
		failure = "higher minimum writer schema did not return D0001"
	case "MinWriterCapability":
		f.exec("minimum writer capability fixture could not change the capability", "UPDATE sync_capture SET min_writer_capability='fixture-alternate' WHERE account_id=$1", f.account)
		failure = "different minimum writer capability did not return D0001"
	case "ManifestVersion":
		f.exec("manifest version fixture could not change the live manifest", "UPDATE sync_capture SET coverage_manifest_version='fixture-alternate' WHERE account_id=$1", f.account)
		f.exec("manifest version fixture could not change the rights manifest", "UPDATE sync_writer_capabilities SET manifest_version='fixture-alternate' WHERE account_id=$1", f.account)
		failure = "unsupported live manifest did not return D0001"
	case "CapabilityManifest":
		f.exec("capability manifest fixture could not change the inspect right manifest", "UPDATE sync_writer_capabilities SET manifest_version='fixture-alternate' WHERE account_id=$1 AND capability='preferences.d.inspect'", f.account)
		failure = "inspect right on another manifest did not return D0001"
	case "UnknownMode":
		mode = "foreign"
		failure = "unknown preflight mode did not return D0001"
	case "MalformedAccount", "MalformedRealm", "MalformedAgent":
		// All joins have live rows, so only the requested identifier grammar
		// can account for the denial.
		f.account += ".peer"
		f.realm += ".peer"
		f.agent += ".peer"
		switch name {
		case "MalformedAccount":
			f.account += "!"
			failure = "malformed live account identifier did not return D0001"
		case "MalformedRealm":
			f.realm += "!"
			failure = "malformed live realm identifier did not return D0001"
		case "MalformedAgent":
			f.agent += "!"
			failure = "malformed live agent identifier did not return D0001"
		}
		syncDSeed(f.t, f.tx, "malformed identifier fixture", f.account, f.realm, f.agent, "")
	case "OrdinaryCapabilityBesideControl":
		f.bind("inbound")
		var ordinary int
		err := f.tx.QueryRowContext(ctx, `SELECT count(*) FROM sync_writer_capabilities
			WHERE account_id=$1 AND capability='preferences.d.inspect' AND manifest_version=$2`, f.account, syncDManifest).Scan(&ordinary)
		syncDAssert(f.t, err == nil && ordinary == 1, "ordinary capability fixture row missing beside control")
		var count int
		err = f.preflight(syncDOp, mode).Scan(&count)
		syncDAssert(f.t, err == nil && count == 1, "preflight failed with ordinary capability beside control")
		// A successful run on one planner strategy cannot establish that the
		// cast is safe on other strategies. Pin the CASE in the installed body.
		var definition string
		err = f.tx.QueryRowContext(ctx, `SELECT pg_get_functiondef('sync_d_preflight(text,bytea,text,text,text)'::regprocedure)`).Scan(&definition)
		syncDAssert(f.t, err == nil, "installed preflight function definition unavailable")
		fields := strings.Join(strings.Fields(definition), " ")
		const guard = "CASE WHEN pg_catalog.left(b.capability, 8) = '$d/open/' THEN b.manifest_version::jsonb END"
		syncDAssert(f.t, strings.Contains(fields, guard), "installed preflight capsule cast lacks the marker CASE guard")
		return true
	default:
		return false
	}
	f.statement(func() *sql.Row { return f.preflight(syncDOp, mode) }, "D0001", failure)
	return true
}

func syncDAdditionalRequire(f syncDBindingFixture, name string) bool {
	var mode, need, failure string
	switch name {
	case "SourceCannotNew":
		mode, need = "source", "preferences.d.new"
		failure = "source binding with new need did not return D0001"
	case "SourceCannotReuse":
		mode, need = "source", "preferences.d.reuse"
		failure = "source binding with reuse need did not return D0001"
	case "DenialBeforeIntegrity":
		mode, need = "inbound", "preferences.d.new"
		failure = "missing new right did not return D0001 before phase integrity"
	default:
		return false
	}
	f.bind(mode)
	if name == "DenialBeforeIntegrity" {
		f.patch("denial before integrity patch failed", `{"phase":"foreign"}`)
		f.capability(need)
	}
	f.statement(func() *sql.Row { return f.required(syncDOp, f.xid, f.pid, need) }, "D0001", failure)
	return true
}
