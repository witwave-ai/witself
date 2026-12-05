package store

import (
	"context"
	"math"
	"strconv"
	"strings"
)

// The accepted calls at each bound of S9's counters and labels (A111, RA B2):
// a value the ABI dictionary admits (SPEC3:694) at the edge of its grammar or
// its V1 bound is staged, and the operation row holds it. A grammar or bound
// moved inward refuses the call with D0003 and fails the leaf at its own
// acceptance.

const syncDStageBoundsNames = `SequenceMax CaptureMax LifecycleMax DecimalNineteenDigits KeyLongest LabelDigitFirst
	LabelUnderscoreColon`

// syncDStageBoundLabel is a 128-character label (the identifier grammar's
// longest), its first character a letter.
var syncDStageBoundLabel = "K" + strings.Repeat("k", 127)

func syncDStageBoundsLeaves(f syncDBindingFixture, name string) {
	origin := func(key, value string) func(*syncDOpenInput) {
		return func(in *syncDOpenInput) {
			in.incoming[key] = value
			subject := in.subjectContext()
			switch key {
			case "original_sequence":
				in.sequence(value)
			case "original_capture_epoch":
				subject["capture_epoch"] = value
			case "original_lifecycle_epoch":
				subject["incarnation"].(syncDOpenObject)["lifecycle_epoch"] = value
			case "original_installation":
				subject["origin"].(syncDOpenObject)["installation_id"] = value
			case "original_replica":
				subject["origin"].(syncDOpenObject)["replica_id"] = value
			case "original_write_lineage":
				subject["origin"].(syncDOpenObject)["write_lineage_id"] = value
			}
		}
	}
	var shape func(*syncDOpenInput)
	column, want := "", ""
	key := syncDStgKey
	switch name {
	case "SequenceMax":
		shape, column, want = origin("original_sequence", "9223372036854775807"), "original_sequence::text", "9223372036854775807"
	case "CaptureMax":
		shape, column, want = origin("original_capture_epoch", "9223372036854775807"), "original_capture_epoch::text", "9223372036854775807"
	case "LifecycleMax":
		shape, column, want = origin("original_lifecycle_epoch", "9007199254740991"), "original_lifecycle_epoch::text", "9007199254740991"
	case "DecimalNineteenDigits":
		shape, column, want = origin("original_sequence", "1000000000000000000"), "original_sequence::text", "1000000000000000000"
	case "KeyLongest":
		column, want, key = "comparison_key_id", syncDStageBoundLabel, syncDStageBoundLabel
	case "LabelDigitFirst":
		shape, column, want = origin("original_installation", "0installation"), "original_installation", "0installation"
	case "LabelUnderscoreColon":
		shape = func(in *syncDOpenInput) {
			origin("original_replica", "r_e:p")(in)
			origin("original_write_lineage", "l_i:n")(in)
		}
		column, want = "original_replica || '/' || original_write_lineage", "r_e:p/l_i:n"
	default:
		f.t.Fatal("unknown stage bounds leaf: " + name)
	}
	if name == "LifecycleMax" {
		// S15: O's incarnation is a row; the fixture seeds lifecycle 0 only.
		f.exec(name+": incarnation at the bound failed", `INSERT INTO sync_incarnations
			(account_id,lifecycle_epoch,restore_marker,allocation_id,transition_id,authority_installation,state)
			VALUES ($1,9007199254740991,decode($2,'hex'),decode(md5('max' || $2),'hex'),decode(md5($2 || 'max'),'hex'),'fixture','installed')`,
			f.account, syncDMarker)
	}
	syncDAssert(f.t, syncDStageBoundDeclared(name, want), name+": the leaf's value is not the bound its name declares")
	in := f.stageReady(shape, name)
	a := f.stageArgs(in)
	a.original.(syncDOpenObject)["comparison_key_id"] = key
	f.stageAccepted(a, name)
	var got string
	err := f.tx.QueryRowContext(context.Background(), "SELECT "+column+" FROM sync_operations WHERE account_id=$1", f.account).Scan(&got)
	syncDAssert(f.t, err == nil && got == want, name+": the staged operation does not hold the value at the bound")
}

// syncDStageBoundDeclared reports whether value is the edge a Bounds leaf's
// NAME declares, computed here apart from the leaf's own literals (A111,
// A106's class): the V1 bounds from the integer limits, the label edges from
// the identifier grammar's length and alphabet.
func syncDStageBoundDeclared(name, value string) bool {
	switch name {
	case "SequenceMax", "CaptureMax":
		return value == strconv.FormatInt(math.MaxInt64, 10)
	case "LifecycleMax":
		return value == strconv.FormatInt(1<<53-1, 10)
	case "DecimalNineteenDigits":
		return len(value) == 19 && strings.Trim(value, "0123456789") == "" && value[0] != '0'
	case "KeyLongest":
		return len(value) == 128
	case "LabelDigitFirst":
		return value != "" && value[0] >= '0' && value[0] <= '9'
	case "LabelUnderscoreColon":
		return strings.Contains(value, "_") && strings.Contains(value, ":")
	}
	return false
}
