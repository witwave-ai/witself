package run

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

var errDriverDirection = errors.New("update switch gave no direction")

// driverSteps are the steps of one update in their order. The last one reads
// the facts after an error and lets them decide.
type driverSteps struct {
	open     func(work context.Context, answer admissionAnswer) (port.Prepared, error)
	settle   func(trust.UpdateObservation) trust.UpdateHandoffSettlement
	quiesce  func(work context.Context, journal trust.HandoffJournal) error
	copyCold func(work context.Context, demand func(context.Context, uint64, bool) (uint64, uint64, error)) error
	migrate  func(work context.Context, request MigrateTargetRequest) (MigrateTargetResult, error)
	commit   func(work, operation context.Context, target string, programs port.Programs) (CommitTargetResult, error)
	complete func(operation context.Context, lines ProgramLines) (ForwardResult, error)
	recovery func(operation context.Context) (Reconciled, error)
}

func sessionSteps(local port.Local, session trust.UpdateSession) driverSteps {
	return driverSteps{
		open: func(work context.Context, answer admissionAnswer) (port.Prepared, error) {
			return prepareUpdate(work, local, answer)
		},
		settle: session.SettleHandoff,
		quiesce: func(work context.Context, journal trust.HandoffJournal) error {
			return quiesceUpdate(work, local, session.Revalidate, journal)
		},
		copyCold: func(work context.Context, demand func(context.Context, uint64, bool) (uint64, uint64, error)) error {
			return CopySource(work, local, demand)
		},
		migrate: func(work context.Context, request MigrateTargetRequest) (MigrateTargetResult, error) {
			return MigrateTarget(work, session, local, request)
		},
		commit: func(work, operation context.Context, target string, programs port.Programs) (CommitTargetResult, error) {
			return CommitTarget(work, operation, session, local, target, programs)
		},
		complete: func(operation context.Context, lines ProgramLines) (ForwardResult, error) {
			return FinishCommitted(operation, local, session, lines)
		},
		recovery: func(operation context.Context) (Reconciled, error) {
			return Reconcile(operation, local, session)
		},
	}
}

// driveUpdate carries an admitted update from the opening line to the closing
// line, inside the callbacks of WithUpdateSession and WithCommandUpdate. Each
// step is called once at most. After an error only the facts decide:
//
//	What came back                      What follows
//	Archives not opened                 The error. No number is spent and no update is open.
//	open: refused                       The error. No update is open.
//	migrate or commit: an error, and a  The error and no more calls. The session has closed itself
//	publication that is not proved      for writing, and the next command reads for itself.
//	commit: Forward without an error    complete, also when event 17 is missing or room is short.
//	Every other error, and commit       recovery, once, on OPERATION and in the same session.
//	without an error and a direction
//
// A trust record that is not proved marks the pair, so recovery refuses before
// any effect. The first error stays the error of the call. Nothing follows an
// error of complete or recovery, because each has its one recovery start.
func driveUpdate(work, operation context.Context, request ApplyRequest, answer admissionAnswer, steps driverSteps) (ApplyResult, error) {
	result := ApplyResult{Kind: answer.kind}
	archives, err := openSetArchives(request.Directory, answer.set.Platform.Components)
	defer func() {
		for _, file := range archives {
			_ = file.Close()
		}
	}()
	if err != nil {
		return result, err
	}
	prepared, err := steps.open(work, answer)
	var refusal *update.Refusal
	if errors.As(err, &refusal) && refusal.Token == update.ResultRefused {
		return result, err
	}
	result.Operation = prepared.UpdateID

	migration := MigrateTargetRequest{Pair: answer.pair, Stage: StageTargetRequest{
		First: answer.observation,
		Stage: trust.UpdateStageRequest{
			Operation: prepared.UpdateID, Maintenance: prepared.Generation,
			Set: answer.set.Set, Components: answer.set.Platform.Components, Verifier: answer.set.Verifier,
			Archives: archives, Budget: trust.DefaultPayloadBudget,
		},
	}}
	var migrated MigrateTargetResult
	var committed CommitTargetResult
	for _, step := range []func() error{
		// The trust record inside migrate is the session's first publication.
		// After it only the record that is settled here can be settled again.
		func() error {
			migration.Stage.Settled = steps.settle(answer.observation)
			return migration.Stage.Settled.FirstError
		},
		func() error { return steps.quiesce(work, answer.observation.Journal) },
		func() error { return steps.copyCold(work, copyDemand(answer.room)) },
		func() (err error) {
			migrated, err = steps.migrate(work, migration)
			return err
		},
		func() (err error) {
			committed, err = steps.commit(work, operation, answer.target.Name, migrated.Programs)
			return err
		},
	} {
		// WORK is not asked behind commit: from a proved I on the run belongs to OPERATION.
		if err == nil {
			err = work.Err()
		}
		if err != nil {
			break
		}
		err = step()
	}

	switch {
	case err == nil && committed.Direction.Forward:
		result.Reconciled.ForwardResult, err = steps.complete(operation, ProgramLines(migrated.Versions))
		return result, err
	case err == nil:
		err = errDriverDirection
	case publicationUnproved(migrated.Stage.Publication), publicationUnproved(committed.Intent), publicationUnproved(committed.Commit):
		return result, err
	}
	reconciled, recoveryErr := steps.recovery(operation)
	result.Reconciled = reconciled
	if recoveryErr != nil {
		err = errors.Join(err, recoveryErr)
	}
	return result, err
}

// publicationUnproved needs the record too: unproved is the zero outcome, and a
// step that never reached a publisher has it as well.
func publicationUnproved(result trust.UpdateSwitchResult) bool {
	return result.Publication.Record != 0 && result.Outcome == trust.UpdateSwitchUnproved
}

// openSetArchives opens the accepted archives by role. The caller closes what
// it gets, also beside an error. The unpacking proves kind, size and digest on
// the open file. Without O_NONBLOCK a name that became a pipe would stop a run
// that holds every lock.
func openSetArchives(directory string, components []trust.Component) (map[string]*os.File, error) {
	archives := make(map[string]*os.File, len(components))
	for _, component := range components {
		file, err := os.OpenFile(filepath.Join(directory, component.Archive.Name), os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return archives, &update.Refusal{Token: update.ResultRefused, Reason: update.ReasonSetNotAccepted, Cause: err}
		}
		archives[component.Role] = file
	}
	return archives, nil
}

// copyDemand answers both room questions of the copy from the admission's
// numbers. It runs inside a command reading, which admits no second one. The
// first question adds the whole reserve itself, and the copy takes its blocks
// from there. Records that stand already get no credit, so the demand is a
// little too high. That can refuse only a volume whose spare room was smaller
// than these few files, and it refuses before the copy.
func copyDemand(room port.Room) func(context.Context, uint64, bool) (uint64, uint64, error) {
	return func(_ context.Context, _ uint64, beforeAllocation bool) (uint64, uint64, error) {
		if beforeAllocation {
			return room.DueBlocks, room.DueNames + room.CopyNames, nil
		}
		return room.DueBlocks, room.DueNames, nil
	}
}
