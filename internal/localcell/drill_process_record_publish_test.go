//go:build linux || windows

package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func drillProcessNames(t *testing.T, root *os.Root) []string {
	t.Helper()
	names, err := drillRootNames(root)
	drillAssert(t, err == nil, "process record fixture names unreadable")
	slices.Sort(names)
	return names
}

type drillProcessCut struct {
	context.Context
	at, checks        int
	bound, read, open bool
	writer            **os.File
}

func (c *drillProcessCut) Err() error {
	var pcs [3]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs[:])])
	caller, _ := frames.Next()
	parent, _ := frames.Next()
	c.bound = c.bound || strings.HasSuffix(caller.Function, ".checkDrillCopyBindings")
	c.read = c.read || strings.HasSuffix(caller.Function, ".drillReadHeldRecord")
	if strings.HasSuffix(caller.Function, ".drillCopyContextResult") && strings.HasSuffix(parent.Function, ".publishDrillProcessRecord") {
		c.checks++
		if c.checks == c.at && *c.writer != nil {
			c.open = (*c.writer).Fd() != ^uintptr(0)
		}
	}
	if c.checks >= c.at {
		return context.Canceled
	}
	return c.Context.Err()
}

func testDrillProcessPublication(t *testing.T, intent, claim drillLaunchEvidence) {
	testDrillProcessFaults(t, intent)
	testDrillProcessCleanup(t, intent)
	testDrillProcessStagedClose(t, intent)
	testDrillProcessPendingCreate(t, intent)
	testDrillProcessRetry(t, intent)
	testDrillProcessCustody(t, intent)
	arm := drillProcessStep{kind: drillProcessArm, evidence: intent}
	launch := drillProcessStep{kind: drillProcessLaunch, evidence: claim}
	stop := drillProcessStep{kind: drillProcessStop, proof: drillStopProof{drillCleanStop, claim}}
	steps := []struct {
		name, state string
		step        drillProcessStep
		evidence    drillLaunchEvidence
	}{
		{"arm", "armed", arm, intent},
		{"launch", "launched", launch, claim},
		{"stop", "stopped", stop, claim},
	}
	for index, row := range steps {
		t.Run("dispatch/"+row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			s := drillPublishAdmitted(t, r)
			for _, prior := range steps[:index] {
				err := r.c.publishDrillProcessRecord(r.ctx, s, prior.step)
				drillAssert(t, err == nil && s.record.State == prior.state, "dispatch fixture missed preparatory "+prior.name)
			}
			want := s.record
			want.State, want.LaunchEvidence = row.state, row.evidence
			err := r.c.publishDrillProcessRecord(r.ctx, s, row.step)
			drillAssert(t, err == nil && s.record == want, "writer did not dispatch the "+row.name+" step")
			disk, err := drillReadHeldRecord(r.ctx, s.recordFile)
			drillAssert(t, err == nil && disk == want, "writer did not retain the "+row.name+" step")
		})
	}
	for _, row := range []struct {
		name, stop string
		cut, steps int
	}{
		{"publish_order", "", 0, 0},
		{"failure_stays_protected/write", "write", 0, 0},
		{"failure_stays_protected/sync", "sync", 0, 0},
		{"failure_stays_protected/rename", "rename", 0, 0},
		{"cancel_entry", "", 1, 0},
		{"cancel_before_create", "", 2, 0},
		{"cancel_before_write", "", 3, 0},
		{"cancel_before_sync", "", 4, 1},
		{"stale_operation", "", 5, 4},
		{"cancel_after_reopen", "", 6, 5},
		{"cancel_after_readback", "", 7, 5},
		{"cancel_before_dirsync", "", 8, 5},
		{"cancel_before_swap", "", 9, 6},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			s := drillPublishAdmitted(t, r)
			before, old := s.record, s.recordFile
			previous := drillCopyFixtureBytes(t, s.drill, drillRootRecordName)
			names := drillProcessNames(t, s.drill)
			var writer *os.File
			var steps []string
			fault := errors.New("process record fixture fault")
			write, sync, rename, dir := drillCopyRecordWrite, drillCopyRecordSync, drillCopyRenameFault, drillRootSync
			t.Cleanup(func() {
				drillCopyRecordWrite, drillCopyRecordSync, drillCopyRenameFault, drillRootSync = write, sync, rename, dir
			})
			drillCopyRecordWrite = func(f *os.File, data []byte) (int, error) {
				writer = f
				steps = append(steps, "write")
				if row.stop == "write" {
					return len(data), fault
				}
				return f.Write(data)
			}
			drillCopyRecordSync = func(f *os.File) error {
				drillAssert(t, f == writer, "process record publish order differed for write/sync")
				steps = append(steps, "sync")
				if row.stop == "sync" {
					return fault
				}
				return sync(f)
			}
			drillCopyRenameFault = func(*os.Root) error {
				steps = append(steps, "rename")
				if row.stop == "rename" {
					return fault
				}
				return nil
			}
			r.on["process_record_staged"] = func() { steps = append(steps, "staged") }
			r.on["process_record_renamed"] = func() {
				steps = append(steps, "renamed")
				drillAssert(t, !bytes.Equal(drillCopyFixtureBytes(t, s.drill, drillRootRecordName), previous), "process record publish order differed for rename/stage")
			}
			drillRootSync = func(root *os.Root) error {
				steps = append(steps, "directory")
				drillAssert(t, s.record == before && s.recordFile == old, "process record publish order differed for directory/swap")
				return dir(root)
			}
			cut := &drillProcessCut{Context: r.ctx, at: row.cut, writer: &writer}
			ctx := r.ctx
			if row.cut != 0 {
				ctx = cut
			}
			err := r.c.publishDrillProcessRecord(ctx, s, arm)
			disk := drillCopyFixtureBytes(t, s.drill, drillRootRecordName)
			gotNames := drillProcessNames(t, s.drill)
			if row.cut != 0 {
				message := "process record cancellation differed for " + row.name
				if row.name == "stale_operation" {
					message = "stale operation did not win final context check"
				}
				if row.cut >= 3 && row.cut <= 5 {
					names = append([]string{drillReservePending}, names...)
				}
				want := before
				if row.cut >= 6 {
					want.State, want.LaunchEvidence = "armed", intent
				}
				drillAssert(t, errors.Is(err, context.Canceled) && len(steps) == row.steps && s.record == before &&
					s.recordFile == old && bytes.Equal(disk, drillJSON(t, want)) && slices.Equal(names, gotNames) &&
					cut.bound == (row.cut >= 2) && cut.read == (row.cut >= 7) && cut.open == (row.cut >= 4 && row.cut <= 7), message)
			} else if row.stop == "" {
				drillAssert(t, err == nil && s.record.State == "armed" && s.recordFile != old &&
					bytes.Equal(disk, drillJSON(t, s.record)) && slices.Equal(names, gotNames), "process record success did not adopt the record")
				drillAssert(t, slices.Equal(steps, []string{"write", "sync", "staged", "rename", "renamed", "directory"}), "process record publish order differed for stages")
				drillAssert(t, errors.Is(old.Close(), os.ErrClosed), "process record predecessor left open")
			} else {
				drillAssert(t, err == (drillCopyError{reason: "record_publish"}), "process record failure reason differed for "+row.name)
				drillAssert(t, bytes.Equal(disk, previous), "process record publication left state mutated")
				names = append([]string{drillReservePending}, names...)
				drillAssert(t, s.record == before && s.recordFile == old && slices.Equal(names, gotNames), "process record publication left state mutated")
			}
			drillAssert(t, (row.cut >= 1 && row.cut <= 3 && writer == nil) || (writer != nil && errors.Is(writer.Close(), os.ErrClosed)), "process record staged writer left open")
		})
	}
	for _, row := range []string{"crash_before_arm", "crash_after_arm", "crash_after_start", "crash_after_stop", "reselect_inert"} {
		t.Run(row, func(t *testing.T) {
			r, _ := drillStartupFixture(t, nil, nil)
			s := drillPublishAdmitted(t, r)
			names := drillProcessNames(t, s.drill)
			recoveryNames := drillProcessNames(t, s.recovery)
			if row != "crash_before_arm" {
				drillAssert(t, r.c.publishDrillProcessRecord(r.ctx, s, arm) == nil, "process record crash fixture arm refused")
			}
			if row == "crash_after_stop" || row == "reselect_inert" {
				drillAssert(t, r.c.publishDrillProcessRecord(r.ctx, s, launch) == nil, "process record crash fixture launch refused")
				if row == "crash_after_stop" {
					fault := drillCopyRenameFault
					drillCopyRenameFault = func(*os.Root) error { return errors.New("process record crash before rename") }
					err := r.c.publishDrillProcessRecord(r.ctx, s, stop)
					drillCopyRenameFault = fault
					pending := drillCopyFixtureBytes(t, s.drill, drillReservePending)
					want := s.record
					want.State = "stopped"
					drillAssert(t, err == (drillCopyError{reason: "record_publish"}) && bytes.Equal(pending, drillJSON(t, want)), "process record stop did not leave pending bytes")
					err = r.c.publishDrillProcessRecord(r.ctx, s, stop)
					drillAssert(t, err != nil && bytes.Equal(pending, drillCopyFixtureBytes(t, s.drill, drillReservePending)), "process record pending stop was reused")
					names = append([]string{drillReservePending}, names...)
				} else {
					drillAssert(t, r.c.publishDrillProcessRecord(r.ctx, s, drillProcessStep{}) == (drillCopyError{reason: "record_state"}), "process record unsupported step accepted")
					drillAssert(t, r.c.publishDrillProcessRecord(r.ctx, s, arm) != nil && r.c.publishDrillProcessRecord(r.ctx, s, launch) != nil &&
						r.c.publishDrillProcessRecord(r.ctx, s, stop) == nil && r.c.publishDrillProcessRecord(r.ctx, s, stop) != nil, "process record reselection repeated an effect")
				}
			}
			id, installation := s.record.DrillID, s.record.Binding.InstallationID
			drillAssert(t, s.close() == nil, "process record crash fixture custody did not close")
			*s = drillCopyState{}
			dir, _ := r.c.drillDir(id)
			drill, err := os.OpenRoot(dir)
			drillAssert(t, err == nil, "process record crash root did not reopen")
			t.Cleanup(func() { _ = drill.Close() })
			kind, disk := drillRootHeld(drill, id, installation)
			gotNames := drillProcessNames(t, drill)
			drillAssert(t, kind == "declared" && disk.Outcome == "" && (row == "reselect_inert" || slices.Equal(names, gotNames)), "process record crash retained wrong footprint")
			action, resumeErr := drillResume(disk, disk.OperationID)
			switch row {
			case "crash_before_arm":
				_, launchErr := drillRecordLaunch(disk, disk.OperationID, claim)
				drillAssert(t, disk.State == "verified" && errors.Is(launchErr, drillError{drillTransitionRefused}), "process record crash before arm allowed launch")
			case "crash_after_arm", "crash_after_start":
				proof := drillStopProof{}
				if row == "crash_after_start" {
					proof.kind = drillNoEffect // A stand-in alone cannot account for a possible child.
				}
				_, stopErr := drillRecordStopped(disk, disk.OperationID, proof)
				drillAssert(t, disk.State == "armed" && disk.LaunchEvidence == intent && action == "stop_child" && resumeErr == nil && stopErr != nil, "process record crash inferred absence for "+row)
				if row == "crash_after_arm" {
					t.Run("rearm", func(t *testing.T) {
						got, err := drillArm(disk, disk.OperationID, intent)
						drillAssert(t, got == (drillRecord{}) && err == (drillError{drillTransitionRefused}), "fresh armed record allowed rearm")
					})
					t.Run("outcome", func(t *testing.T) {
						for _, outcome := range []string{"passed", "failed"} {
							got, err := drillFinish(disk, disk.OperationID, outcome)
							drillAssert(t, got == (drillRecord{}) && err == (drillError{drillStopRequired}), "fresh armed record allowed an outcome")
						}
					})
					t.Run("delete", func(t *testing.T) {
						drillRootRefused(t, r.c, id, "running", "fresh armed record allowed deletion")
					})
					for _, proof := range []struct {
						name string
						kind drillStopKind
					}{{"clean_stop", drillCleanStop}, {"no_effect", drillNoEffect}} {
						t.Run(proof.name, func(t *testing.T) {
							stopped, err := drillRecordStopped(disk, disk.OperationID, drillStopProof{proof.kind, disk.LaunchEvidence})
							drillAssert(t, err == nil && stopped.State == "stopped" && stopped.LaunchEvidence == intent,
								"fresh armed record rejected "+proof.name)
						})
					}
				}
			case "crash_after_stop":
				drillAssert(t, disk.State == "launched" && disk.LaunchEvidence == claim && action == "stop_child" && resumeErr == nil, "process record crash adopted pending stop")
			case "reselect_inert":
				drillAssert(t, disk.State == "stopped" && disk.LaunchEvidence == claim, "process record reselection lost stopped evidence")
				recovery, err := os.OpenRoot(r.c.recoveryDir())
				drillAssert(t, err == nil, "reselection fixture could not reopen recovery")
				t.Cleanup(func() { _ = recovery.Close() })
				t.Run("recovery_names", func(t *testing.T) {
					drillAssert(t, slices.Equal(recoveryNames, drillProcessNames(t, recovery)), "reselection changed recovery names")
				})
				t.Run("drill_names", func(t *testing.T) {
					drillAssert(t, slices.Equal(names, gotNames), "reselection changed drill names")
				})
			}
		})
	}
}
