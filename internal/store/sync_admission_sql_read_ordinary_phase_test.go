package store

import (
	"database/sql"
)

// syncDReadOrdinaryPhasePaths registers the A70 leaves for `Read/OrdinaryPhase`
// under the Read parent's visited-set assertion.
const syncDReadOrdinaryPhasePaths = `
TestSyncDAdmissionSQL/Read/OrdinaryPhase/PhaseObservedRefused
TestSyncDAdmissionSQL/Read/OrdinaryPhase/PhaseStagedRefused
TestSyncDAdmissionSQL/Read/OrdinaryPhase/PhaseReservedRefused
TestSyncDAdmissionSQL/Read/OrdinaryPhase/PhaseDoneRefused
TestSyncDAdmissionSQL/Read/OrdinaryPhase/PhaseMissingRefused`

const syncDReadOrdinaryPhaseNames = `PhaseObservedRefused PhaseStagedRefused PhaseReservedRefused PhaseDoneRefused PhaseMissingRefused`

// syncDReadOrdinaryPhaseLeaves runs the A70 leaves. `sync_d_read` is an
// entry of phase `initial` only. On the full terminal fixture (where the
// read succeeds when the capsule's phase is `initial`), the owner's change
// of the capsule's phase to `observed`, `staged`, `reserved` or `done` is
// each refused D0001 by the routine's own phase statement. A capsule
// without a phase never reaches that statement: sync_d_require refuses it
// first with D0003 (the binding's integrity SQLSTATE), and the fifth leaf
// pins that. In every case the changed phase is the owner's patch via
// f.patch or a direct update, NOT a test of a routine that moves a phase
// (no such routine exists yet).
func syncDReadOrdinaryPhaseLeaves(f syncDBindingFixture, name string) string {
	phase := map[string]string{
		"PhaseObservedRefused": "observed",
		"PhaseStagedRefused":   "staged",
		"PhaseReservedRefused": "reserved",
		"PhaseDoneRefused":     "done",
	}[name]
	f.bind("inbound")
	f.seedTerminalOrdinary(name, 1, syncDReadOrdinal1Previous)
	if name == "PhaseMissingRefused" {
		// The owner removes the phase key from the capsule. sync_d_require's
		// well-formedness check of the phase answers D0003 before
		// sync_d_read's own phase statement is reached.
		f.exec("PhaseMissingRefused: phase removal failed",
			`UPDATE sync_writer_capabilities SET manifest_version=(manifest_version::jsonb - 'phase')::text
			 WHERE account_id=$1 AND principal=session_user AND NOT enabled AND capability LIKE '$d/open/%'`,
			f.account)
		var got string
		err := f.syncDReadCall(nil).Scan(new(bool), new(sql.NullString), new([]byte), new([]byte),
			new([]byte), new([]byte), new(sql.NullInt64), new(interface{}), new(interface{}),
			new([]byte), new([]byte), new(sql.NullString), new(sql.NullString), new([]byte), new([]byte))
		got = syncTestSQLState(err)
		syncDAssert(f.t, got == "D0003",
			"PhaseMissingRefused: capsule without phase was not refused D0003")
		return ""
	}
	// Owner's patch: move the capsule's phase to a later value that
	// sync_d_require accepts (its well-formedness list includes
	// 'initial', 'observed', 'staged', 'reserved', 'done'), then the A70
	// guard in sync_d_read catches the later phase with D0001.
	f.patch(name+": phase patch failed", `{"phase":"`+phase+`"}`)
	f.statement(func() *sql.Row { return f.syncDReadCall(nil) }, "D0001",
		name+": later phase "+phase+" was not refused D0001")
	return ""
}
