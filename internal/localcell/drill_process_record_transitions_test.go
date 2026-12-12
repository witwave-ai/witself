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
			drillAssert(t, claim != launched.LaunchEvidence && drillValidLaunchEvidence(claim),
				"claim equality fixture did not change one admitted intent field")
			got, err := drillRecordLaunch(armed, armed.OperationID, claim)
			drillAssert(t, got == (drillRecord{}) && err == (drillError{drillLaunchEvidenceInvalid}), "changed claim accepted for "+row.name)
		})
	}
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
