package localcell

import (
	"math"
	"strings"
	"testing"
)

func testDrillProcessRelations(t *testing.T, verified, armed, launched drillRecord) {
	t.Run("epoch_order", func(t *testing.T) {
		for _, bounds := range [][2]int64{{10, 9}, {10, 10}, {10, 11}, {0, 0}, {0, 1},
			{-1, 1}, {math.MinInt64, 1}, {math.MaxInt64, math.MaxInt64 - 1}, {math.MaxInt64, math.MaxInt64}} {
			e := armed.LaunchEvidence
			e.CreatedLow, e.CreatedHigh = bounds[0], bounds[1]
			got, err := drillArm(verified, verified.OperationID, e)
			if bounds[0] >= 0 && bounds[1] > 0 && bounds[1] >= bounds[0] {
				drillAssert(t, err == nil && got.LaunchEvidence == e, "epoch order boundary differed")
			} else {
				drillAssert(t, got == (drillRecord{}) && err == (drillError{drillLaunchEvidenceInvalid}), "epoch order boundary differed")
			}
		}
	})
	const maxPID = 4294967295
	for _, row := range []struct {
		name string
		pids []int64
	}{
		{"lower", []int64{math.MinInt64, -1, 0, 1, 2, 10}},
		{"upper", []int64{10, maxPID - 1, maxPID, maxPID + 1, math.MaxInt64}},
	} {
		t.Run("pid_width/"+row.name, func(t *testing.T) {
			for _, pid := range row.pids {
				e := launched.LaunchEvidence
				e.PID = pid
				got, err := drillRecordLaunch(armed, armed.OperationID, e)
				if pid > 0 && pid <= maxPID {
					drillAssert(t, err == nil && got.LaunchEvidence == e, "pid "+row.name+" bound differed")
				} else {
					drillAssert(t, got == (drillRecord{}) && err == (drillError{drillLaunchEvidenceInvalid}), "pid "+row.name+" bound differed")
				}
			}
		})
	}
	for _, row := range []struct {
		name string
		edit func(*drillLaunchEvidence)
	}{
		{"port", func(e *drillLaunchEvidence) { e.Port++ }},
		{"marker", func(e *drillLaunchEvidence) { e.Marker = strings.Replace(e.Marker, "a", "b", 1) }},
		{"image_generation", func(e *drillLaunchEvidence) { e.ImageGeneration = "b" + e.ImageGeneration[1:] }},
		{"platform", func(e *drillLaunchEvidence) {
			e.Platform = "windows"
			e.Incarnation, _, _ = strings.Cut(e.Incarnation, ":")
		}},
		{"boot", func(e *drillLaunchEvidence) { e.BootID += "a" }},
		{"created_low", func(e *drillLaunchEvidence) { e.CreatedLow++ }},
		{"created_high", func(e *drillLaunchEvidence) { e.CreatedHigh-- }},
	} {
		t.Run("claim_equality/"+row.name, func(t *testing.T) {
			claim := launched.LaunchEvidence
			row.edit(&claim)
			candidate := launched
			candidate.LaunchEvidence = claim
			drillAssert(t, candidate != launched && drillValidate(candidate) == nil,
				"claim equality fixture did not produce a different valid record")
			got, err := drillRecordLaunch(armed, armed.OperationID, claim)
			drillAssert(t, got == (drillRecord{}) && err == (drillError{drillLaunchEvidenceInvalid}), "changed claim accepted for "+row.name)
		})
	}
	testDrillProcessNumericEquality(t, armed, launched)
	testDrillProcessDecisionGuards(t, verified, armed, launched)
	t.Run("stale_arm", func(t *testing.T) {
		got, err := drillArm(verified, verified.OperationID+"-other", armed.LaunchEvidence)
		drillAssert(t, got == (drillRecord{}) && err == (drillError{drillStaleResume}), "foreign operation armed a record")
	})
	t.Run("stale_launch", func(t *testing.T) {
		got, err := drillRecordLaunch(armed, armed.OperationID+"-other", launched.LaunchEvidence)
		drillAssert(t, got == (drillRecord{}) && err == (drillError{drillStaleResume}), "foreign operation recorded a launch")
	})
	for _, row := range []struct {
		name, state string
		kind        drillStopKind
		change      bool
	}{
		{"stop_unproved/empty_kind", "armed", 0, false},
		{"stop_unproved/unknown_kind", "armed", 255, false},
		{"stop_unproved/other_tuple", "armed", drillCleanStop, true},
		{"no_effect_unproved/launched", "launched", drillNoEffect, false},
		{"no_effect_unproved/probed", "probed", drillNoEffect, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := launched
			if row.state == "armed" {
				r = armed
			}
			r.State = row.state
			proof := drillStopProof{drillCleanStop, r.LaunchEvidence}
			control, err := drillRecordStopped(r, r.OperationID, proof)
			drillAssert(t, err == nil && control.State == "stopped", "stop proof fixture could not stop the record")
			proof.kind = row.kind
			if row.change {
				proof.evidence.Port++
			}
			got, err := drillRecordStopped(r, r.OperationID, proof)
			drillAssert(t, got == (drillRecord{}) && err == (drillError{drillTransitionRefused}), "unproved stop accepted for "+row.name)
		})
	}
	for _, row := range []struct {
		name        string
		previous    drillRecord
		replacement drillLaunchEvidence
		copyField   func(dst *drillLaunchEvidence, src drillLaunchEvidence)
	}{
		{"marker", armed, drillLaunchEvidence{Marker: "drill-" + strings.Repeat("b", 26)},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.Marker = src.Marker }},
		{"image_generation", armed, drillLaunchEvidence{ImageGeneration: strings.Repeat("b", 64)},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.ImageGeneration = src.ImageGeneration }},
		{"platform", armed, drillLaunchEvidence{Platform: "windows"},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.Platform = src.Platform }},
		{"boot_id", armed, drillLaunchEvidence{BootID: "boot-2"},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.BootID = src.BootID }},
		{"created_low", armed, drillLaunchEvidence{CreatedLow: 1},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.CreatedLow = src.CreatedLow }},
		{"created_high", armed, drillLaunchEvidence{CreatedHigh: 12},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.CreatedHigh = src.CreatedHigh }},
		{"pid", launched, drillLaunchEvidence{PID: 5},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.PID = src.PID }},
		{"incarnation", launched, drillLaunchEvidence{Incarnation: "0123456789abcdef:12345679"},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.Incarnation = src.Incarnation }},
		{"port_lower", armed, drillLaunchEvidence{Port: 1023},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.Port = src.Port }},
		{"port_far", armed, drillLaunchEvidence{Port: 65535},
			func(dst *drillLaunchEvidence, src drillLaunchEvidence) { dst.Port = src.Port }},
	} {
		t.Run("stop_unproved/"+row.name, func(t *testing.T) {
			previous := row.previous
			candidate := previous
			row.copyField(&candidate.LaunchEvidence, row.replacement)
			restored := candidate
			row.copyField(&restored.LaunchEvidence, previous.LaunchEvidence)
			drillAssert(t, candidate != previous && restored == previous && drillValidate(candidate) == nil,
				"single-field stop proof fixture differed for "+row.name)

			want := previous
			want.State = "stopped"
			control, err := drillRecordStopped(previous, previous.OperationID, drillStopProof{drillCleanStop, restored.LaunchEvidence})
			drillAssert(t, err == nil && control == want, "same-proof stop control differed for "+row.name)

			got, err := drillRecordStopped(previous, previous.OperationID, drillStopProof{drillCleanStop, candidate.LaunchEvidence})
			drillAssert(t, got == (drillRecord{}) && err == (drillError{drillTransitionRefused}),
				"single-field stop proof accepted for "+row.name)
		})
	}
	for _, state := range []string{"armed", "launched", "probed"} {
		for _, outcome := range []string{"passed", "failed"} {
			t.Run("stop_with_outcome/"+state+"/"+outcome, func(t *testing.T) {
				r := launched
				if state == "armed" {
					r = armed
				}
				r.State, r.Outcome = state, outcome
				proof := drillStopProof{drillCleanStop, r.LaunchEvidence}
				want := drillStopRequired
				if outcome == "passed" && state != "armed" {
					want = drillOutcomeBeforeStop
				}
				got, err := drillRecordStopped(r, r.OperationID, proof)
				drillAssert(t, got == (drillRecord{}) && err == (drillError{want}), "outcome preceded stop for "+state+"/"+outcome)
			})
		}
	}
}

func testDrillProcessDecisionGuards(t *testing.T, verified, armed, launched drillRecord) {
	t.Run("arm_caller_identity", func(t *testing.T) {
		got, err := drillArm(verified, "?", armed.LaunchEvidence)
		drillAssert(t, got == (drillRecord{}) && err == (drillError{drillIdentityInvalid}),
			"arm did not reject caller identity before operation comparison")
	})
	t.Run("arm_verified_outcome", func(t *testing.T) {
		previous := verified
		previous.Outcome = "failed"
		drillAssert(t, drillValidate(previous) == nil, "verified outcome fixture is not an admitted predecessor")
		got, err := drillArm(previous, previous.OperationID, armed.LaunchEvidence)
		drillAssert(t, got == (drillRecord{}) && err == (drillError{drillTransitionRefused}),
			"verified outcome did not refuse arm at its predecessor guard")
	})
	t.Run("launch_caller_identity", func(t *testing.T) {
		got, err := drillRecordLaunch(armed, "?", launched.LaunchEvidence)
		drillAssert(t, got == (drillRecord{}) && err == (drillError{drillIdentityInvalid}),
			"launch did not reject caller identity before operation comparison")
	})
	t.Run("validate_partial_claim", func(t *testing.T) {
		partial := launched
		partial.LaunchEvidence.Incarnation = ""
		err := drillValidate(partial)
		drillAssert(t, err == (drillError{drillLaunchEvidenceInvalid}), "validation admitted a partial nonzero claim")
	})
	for _, state := range []string{"launched", "probed"} {
		t.Run("resume_stop_only/"+state, func(t *testing.T) {
			r := launched
			r.State = state
			for _, op := range []string{r.OperationID, r.OperationID + "-other"} {
				got, err := drillResume(r, op)
				drillAssert(t, err == nil && got == "stop_child", "resume stopped requiring reconciliation for "+state)
			}
		})
	}
}

func testDrillProcessNumericEquality(t *testing.T, armed, launched drillRecord) {
	setPort := func(e *drillLaunchEvidence, v int64) { e.Port = uint16(v) }
	setLow := func(e *drillLaunchEvidence, v int64) { e.CreatedLow = v }
	setHigh := func(e *drillLaunchEvidence, v int64) { e.CreatedHigh = v }
	for _, row := range []struct {
		name       string
		set        func(*drillLaunchEvidence, int64)
		base, want int64
		high       int64
	}{
		{"port_lower", setPort, 1024, 1023, 11},
		{"port_far_lower", setPort, 1024, 1, 11},
		{"port_far_higher", setPort, 1024, math.MaxUint16, 11},
		{"port_equal", setPort, 1024, 1024, 11},
		{"created_low_lower", setLow, 5, 4, 11},
		{"created_low_far_lower", setLow, 5, 0, 11},
		{"created_low_far_higher", setLow, 0, math.MaxInt64, math.MaxInt64},
		{"created_low_equal", setLow, 5, 5, 11},
		{"created_high_higher", setHigh, 11, 12, 11},
		{"created_high_far_lower", setHigh, 11, 1, 11},
		{"created_high_far_higher", setHigh, 11, math.MaxInt64, 11},
		{"created_high_equal", setHigh, 11, 11, 11},
	} {
		t.Run("claim_numeric/"+row.name, func(t *testing.T) {
			predecessor := armed
			predecessor.LaunchEvidence.CreatedHigh = row.high
			row.set(&predecessor.LaunchEvidence, row.base)
			equal := launched
			equal.LaunchEvidence = predecessor.LaunchEvidence
			equal.LaunchEvidence.PID = launched.LaunchEvidence.PID
			equal.LaunchEvidence.Incarnation = launched.LaunchEvidence.Incarnation
			candidate := equal
			row.set(&candidate.LaunchEvidence, row.want)
			restored := candidate
			row.set(&restored.LaunchEvidence, row.base)
			drillAssert(t, restored == equal && (candidate == equal) == (row.base == row.want) &&
				drillValidate(predecessor) == nil && drillValidate(equal) == nil && drillValidate(candidate) == nil,
				"numeric equality fixture differed outside its admitted field: "+row.name)
			got, err := drillRecordLaunch(predecessor, predecessor.OperationID, candidate.LaunchEvidence)
			if row.base == row.want {
				drillAssert(t, err == nil && got == equal, "equal numeric claim was refused: "+row.name)
			} else {
				drillAssert(t, got == (drillRecord{}) && err == (drillError{drillLaunchEvidenceInvalid}),
					"unequal numeric claim was accepted or misclassified: "+row.name)
			}
		})
	}
}
