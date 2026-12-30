package update

import (
	"encoding/json"
	"slices"
)

// MigrationNone expressly approves measuring equal schema coordinates without writes.
const MigrationNone = "none"

// MigrationRange binds both schema coordinates to the exact approved transformation.
type MigrationRange struct {
	From, To Schemas
	Approval string
}

// Valid checks the range direction and its approval form.
func (r MigrationRange) Valid() bool {
	return r.From.Core >= 0 && r.From.Sync >= 0 && r.To.Core >= r.From.Core && r.To.Sync >= r.From.Sync &&
		(ValidDigest(r.Approval) || r.Approval == MigrationNone && r.From == r.To)
}

// MigrationOrder is the expected measurement and the bound private candidate.
type MigrationOrder struct {
	MigrationRange
	Account, Marker string
	PostmasterStart int64
	Binding         [32]byte
}

// MigrationAnswer carries the measured range and an account fingerprint.
type MigrationAnswer struct {
	MigrationRange
	Account                               string
	Repaired, BackendPID, PostmasterStart int64
	Binding                               [32]byte
}

// MigrationAccountFingerprint identifies the measured account on the private line.
func MigrationAccountFingerprint(account string) string {
	return commitMembers("witself.localcell.update.migration.account.v1", account)
}

// MigrationProgress is the coordinator's independent event 11 and departure observation.
type MigrationProgress uint8

// These dispositions distinguish the successful original attempt from a cut or repetition.
const (
	MigrationFirstAttemptDeparted MigrationProgress = iota + 1
	MigrationInterruptedOrRepeated
)

// MigrationReason identifies a value-free disposition of the evidence.
type MigrationReason string

// MeasureMigration returns event 12 evidence only for the original, departed attempt.
// After interruption the coordinator disposes of the copy, including for a no-op.
func MeasureMigration(pair Pair, order MigrationOrder, answer MigrationAnswer, progress MigrationProgress) ([]byte, MigrationReason) {
	approved := pair.MigrationDigest
	if approved == "" {
		approved = MigrationNone
	}
	switch {
	case progress != MigrationFirstAttemptDeparted:
		return nil, "migration_progress"
	case !sound(pair) || !slices.Contains(pair.EligibleSourceSchemas, order.From) || order.To != pair.TargetSchemas || order.Approval != approved:
		return nil, "migration_approval"
	case order.Binding == ([32]byte{}) || answer.Binding != order.Binding:
		return nil, "migration_binding"
	case answer.MigrationRange != order.MigrationRange:
		return nil, "migration_range"
	case order.Account == "" || answer.Account != MigrationAccountFingerprint(order.Account):
		return nil, "migration_account"
	case !ValidProcessNumber(answer.BackendPID) || order.PostmasterStart <= 0 || answer.PostmasterStart != order.PostmasterStart:
		return nil, "migration_backend"
	case answer.Repaired < 0 || order.Approval == MigrationNone && answer.Repaired != 0:
		return nil, "migration_repair"
	default:
		evidence, _ := json.Marshal(struct {
			Version int `json:"version"`
			MigrationAnswer
		}{1, answer})
		return evidence, "measured_as_approved"
	}
}
