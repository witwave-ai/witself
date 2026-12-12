package localcell

import (
	"errors"
	"reflect"
	"strings"
	"testing"
)

func drillProcessIntent() drillLaunchEvidence {
	return drillLaunchEvidence{
		Port: 1024, Marker: "drill-" + strings.Repeat("a", 26), ImageGeneration: strings.Repeat("a", 64),
		Platform: "linux", BootID: "boot-1", CreatedHigh: 11,
	}
}

func TestDrillProcessRecord(t *testing.T) {
	intent := drillProcessIntent()
	claim := intent
	claim.PID, claim.Incarnation = 4, "0123456789abcdef:12345678"
	verified := drillFixture()
	verified.State = "verified"
	op := verified.OperationID
	armed, err := drillArm(verified, op, intent)
	drillAssert(t, err == nil && armed.State == "armed" && armed.LaunchEvidence == intent, "process record arm control refused")
	launched, err := drillRecordLaunch(armed, op, claim)
	drillAssert(t, err == nil && launched.State == "launched" && launched.LaunchEvidence == claim, "process record launch control refused")
	t.Run("absent_custody", func(t *testing.T) {
		defer func() { drillAssert(t, recover() == nil, "process record nil custody panicked") }()
		c, ctx := &Cell{}, t.Context()
		want := drillCopyError{reason: "record_publish"}
		drillAssert(t, c.publishDrillProcessRecord(ctx, nil, drillProcessStep{}) == want, "process record nil custody accepted")
	})
	t.Run("arm_outcome", func(t *testing.T) {
		for _, outcome := range []string{"passed", "failed"} {
			_, err := drillFinish(armed, op, outcome)
			drillAssert(t, errors.Is(err, drillError{drillStopRequired}), "process record stop-required differed for arm_outcome")
		}
	})
	t.Run("armed_delete", func(t *testing.T) {
		for _, r := range []drillRecord{armed, launched} {
			c, base := drillRootFixture(t)
			r.Binding = base.Binding
			drillRootPlant(t, c, r.DrillID, r)
			drillRootRefused(t, c, r.DrillID, "running", "armed deletion authorised without stop proof")
		}
	})
	t.Run("attempt_once", func(t *testing.T) {
		other := intent
		other.Port++
		for _, candidate := range []drillLaunchEvidence{intent, other} {
			got, err := drillArm(armed, op, candidate)
			drillAssert(t, got == (drillRecord{}) && errors.Is(err, drillError{drillTransitionRefused}), "process record attempt_once accepted re-arm")
		}
	})
	t.Run("arm_evidence", func(t *testing.T) {
		_, emptyErr := drillArm(verified, op, drillLaunchEvidence{})
		_, childErr := drillArm(verified, op, claim)
		drillAssert(t, errors.Is(emptyErr, drillError{drillLaunchEvidenceInvalid}) && errors.Is(childErr, drillError{drillLaunchEvidenceInvalid}), "armed arming did not require evidence for tuple shape")
		for field := range reflect.TypeOf(intent).Fields() {
			e := intent
			v := reflect.ValueOf(&e).Elem().FieldByIndex(field.Index)
			switch field.Name {
			case "Marker":
				v.SetString(strings.TrimPrefix(intent.Marker, "drill-"))
			case "CreatedLow":
				v.SetInt(-1)
			case "PID", "Incarnation":
				v.Set(reflect.ValueOf(claim).FieldByIndex(field.Index))
			default:
				v.SetZero()
			}
			_, err := drillArm(verified, op, e)
			drillAssert(t, errors.Is(err, drillError{drillLaunchEvidenceInvalid}), "armed arming did not require evidence for "+field.Name)
		}
	})
	t.Run("missing_identity_resume", func(t *testing.T) {
		for _, operation := range []string{op, "other_run"} {
			action, err := drillResume(armed, operation)
			drillAssert(t, err == nil && action == "stop_child", "armed resume returned continue")
		}
	})
	testDrillProcessWire(t, armed, launched)
	testDrillProcessRelations(t, verified, armed, launched)
	testDrillProcessShape(t, armed, launched)
	testDrillProcessScanner(t, armed, launched)
	testDrillProcessDecode(t, armed)
	testDrillProcessPublication(t, intent, claim)
	t.Run("state_relation", func(t *testing.T) {
		states := []string{"reserved", "copied", "verified", "armed", "launched", "probed", "stopped"}
		evidence := map[string]drillLaunchEvidence{"armed": intent, "launched": claim, "probed": claim}
		for i, from := range states {
			r := verified
			r.State, r.LaunchEvidence = from, evidence[from]
			drillAssert(t, drillStateIndex(from) == i, "process record state index differed for "+from)
			for _, to := range states {
				t.Run(from+"/"+to, func(t *testing.T) {
					when := func(got drillRecord, err error, allowed bool, name string) {
						t.Helper()
						drillAssert(t, allowed && err == nil && got.State == to || !allowed && err != nil && got == (drillRecord{}), "process record state relation differed for "+name)
					}
					got, err := drillAdvance(r, op, to)
					when(got, err, (to == "copied" && from == "reserved") || (to == "verified" && from == "copied"), "advance "+to)
					if to == "armed" {
						got, err = drillArm(r, op, intent)
						when(got, err, from == "verified", "arm")
					}
					if to == "launched" {
						got, err = drillRecordLaunch(r, op, claim)
						when(got, err, from == "armed", "launch")
					}
					if to == "stopped" {
						got, err = drillRecordStopped(r, "other_run", drillStopProof{drillCleanStop, r.LaunchEvidence})
						when(got, err, from == "armed" || from == "launched" || from == "probed", "stop")
					}
				})
			}
		}
	})
}
