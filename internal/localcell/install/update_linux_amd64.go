package install

import (
	"cmp"
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/run"
)

const updateSettlementTimeout = 5 * time.Minute

var errUpdateSourcePrograms = errors.New("local cell update: source programs unavailable")

func updateContexts(work context.Context) (context.Context, context.Context, func()) {
	operation, cancel := context.WithCancel(context.WithoutCancel(work))
	done := make(chan struct{})
	stop := context.AfterFunc(work, func() {
		defer close(done)
		settlement, finish := context.WithTimeout(operation, updateSettlementTimeout)
		defer finish()
		<-settlement.Done()
		cancel()
	})
	return localcell.WithUpdateOperation(work, operation), localcell.WithUpdateOperation(operation, operation), func() {
		cancel()
		if !stop() {
			<-done
		}
	}
}

// withHeldUpdate tries each lock once. The update command asks the service
// after a busy result, and start uses its own pause.
func withHeldUpdate(work context.Context, root, expectedID string,
	replaced func(context.Context, port.Local) (string, bool, error),
	use func(context.Context, context.Context, port.Local, trust.UpdateSession) error) (entered bool, err error) {
	root, err = lockfile.InstallationPhysicalPath(root)
	if err != nil {
		return false, err
	}
	// End OPERATION after the scope, writer session and outer holds are free.
	endOperation := func() {}
	defer func() { endOperation() }()
	record, err := trust.HoldInstallation(work, root)
	if err != nil {
		return false, cmp.Or(work.Err(), err)
	}
	defer func() { err = cmp.Or(err, record.Close()) }()
	id := record.ID()
	if expectedID != "" && id != expectedID {
		return false, trust.ReasonInstallationInvalid
	}
	cell, err := localcell.New(localcell.Config{Root: root, Timeout: removeTimeout})
	if err != nil {
		return false, err
	}
	pair, err := cell.HoldUpdate(work)
	if errors.Is(err, localcell.ErrLocked) || errors.Is(err, lockfile.ErrBusy) {
		return false, trust.ReasonInstallationBusy
	}
	if err != nil {
		return false, err
	}
	defer func() { err = cmp.Or(err, pair.Close()) }()
	var operation context.Context
	work, operation, endOperation = updateContexts(work)
	err = trust.WithUpdateSession(operation, record, pair, id, func(session trust.UpdateSession, _ trust.TrustState) error {
		var source string
		var open bool
		if err := cell.WithCommandUpdate(operation, pair, record, session.HostSession, func(local port.Local) (err error) {
			source, open, err = replaced(operation, local)
			return err
		}); err != nil {
			return err
		}
		cfg, err := updateGenerationConfig(root, session, source, open)
		if err != nil {
			return err
		}
		configuredCell, err := localcell.New(cfg)
		if err != nil {
			return err
		}
		return configuredCell.WithCommandUpdate(operation, pair, record, session.HostSession, func(local port.Local) error {
			if err := work.Err(); err != nil {
				return err
			}
			entered = true
			return use(work, operation, local, session)
		})
	})
	return entered, err
}

func updateGenerationConfig(root string, session trust.UpdateSession, source string, open bool) (localcell.Config, error) {
	if !open {
		observation, err := session.Observe()
		if err != nil {
			return localcell.Config{}, err
		}
		source = observation.Activated
	}
	cfg := removeGenerationConfig(root, source)
	if open && cfg.Binaries.PostgresDir == "" {
		return localcell.Config{}, errUpdateSourcePrograms
	}
	return cfg, nil
}

// answerUpdate runs one step and takes its one answer inside the same holds.
// The answer carries an error of the step, so an error beside entered means
// that the holds could not be let go in order.
func answerUpdate(work context.Context, root, expectedID string,
	finish func(context.Context, port.Local, trust.UpdateSession, run.Ending) run.Answer,
	step func(context.Context, context.Context, port.Local, trust.UpdateSession) run.Ending) (entered bool, answer run.Answer, err error) {
	entered, err = withHeldUpdate(work, root, expectedID, run.ReplacedRelease, func(work, operation context.Context, local port.Local, session trust.UpdateSession) error {
		answer = finish(operation, local, session, step(work, operation, local, session))
		if answer.Token == update.ResultRefused && answer.Installed == "" {
			answer.Installed = sessionInstalledTag(session)
		}
		return nil
	})
	switch {
	case !entered:
		answer = unheldAnswer(work, err)
	case err != nil:
		answer.Token, answer.Reason, answer.Success, answer.Object = update.ResultUnfinished, update.ReasonLockLost, false, ""
	}
	return entered, answer, err
}

// unheldAnswer is for a run that read nothing under its holds. It does not say
// refused, because that would say that no update is open.
func unheldAnswer(work context.Context, err error) run.Answer {
	var refusal *update.Refusal
	answer := run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable}
	switch {
	case errors.Is(err, trust.ReasonInstallationBusy):
		answer.Reason = update.ReasonBusy
	case work.Err() != nil && errors.Is(err, work.Err()):
		answer.Reason = update.ReasonStateUnclear
	case errors.As(err, &refusal):
		answer.Token, answer.Reason, answer.Object = refusal.Token, refusal.Reason, refusal.Object
	case errors.Is(err, errUpdateSourcePrograms):
		answer.Reason = update.ReasonStateUnclear
	}
	return answer
}

// sessionInstalledTag gives the activated generation's tag, or nothing. A
// failed observation ends the session, and letting go then says so.
func sessionInstalledTag(session trust.UpdateSession) string {
	observation, err := session.Observe()
	if err != nil {
		return ""
	}
	generation, _ := trust.LoadGeneration(observation.Root, observation.Activated)
	return generation.Tag
}

func recoverUpdate(work context.Context, root, expectedID string) (entered bool, result run.Reconciled, answer run.Answer, err error) {
	var stepErr error
	entered, answer, err = answerUpdate(work, root, expectedID, run.Finish, func(work, operation context.Context, local port.Local, session trust.UpdateSession) run.Ending {
		result, stepErr = run.Reconcile(operation, local, session)
		return run.EndingOf(update.ResultApply, "", run.DiscardResult{}, result, work.Err() != nil, stepErr)
	})
	return entered, result, answer, cmp.Or(stepErr, err)
}

func discardUpdate(work context.Context, root, expectedID, operationID, confirmation string) (entered bool, result run.DiscardResult, reconciled run.Reconciled, answer run.Answer, err error) {
	var stepErr error
	entered, answer, err = answerUpdate(work, root, expectedID, run.Finish, func(work, operation context.Context, local port.Local, session trust.UpdateSession) run.Ending {
		result, reconciled, stepErr = run.DiscardAndAbort(work, operation, local, session, run.DiscardRequest{Operation: operationID, Confirmation: confirmation})
		return run.EndingOf(update.ResultDiscard, "", result, reconciled, work.Err() != nil, stepErr)
	})
	return entered, result, reconciled, answer, cmp.Or(stepErr, err)
}

func applyUpdate(work context.Context, root, expectedID string, request run.ApplyRequest) (entered bool, result run.ApplyResult, answer run.Answer, err error) {
	var stepErr error
	entered, answer, err = answerUpdate(work, root, expectedID, run.Finish, func(work, operation context.Context, local port.Local, session trust.UpdateSession) run.Ending {
		request.ReadRegistration = sessionRegistration(session)
		result, stepErr = run.Apply(work, operation, local, session, request)
		return run.EndingOf(update.ResultApply, result.Operation, run.DiscardResult{}, result.Reconciled, work.Err() != nil, stepErr)
	})
	return entered, result, answer, cmp.Or(stepErr, err)
}

// Update runs the update command once. A settlement can outlive ctx by five minutes.
func Update(ctx context.Context, r UpdateRequest) UpdateResult {
	return runUpdate(ctx, r, (*localcell.Cell).ServiceHostAnswers)
}

// runUpdate alone asks the host, because a start or a registration uses
// recoverUpdate and must not ask.
func runUpdate(ctx context.Context, r UpdateRequest, hostAnswers func(*localcell.Cell, context.Context) bool) UpdateResult {
	unreadable := UpdateResult{Token: update.ResultUnfinished, Reason: update.ReasonRecordsNotReadable}
	root, err := lockfile.InstallationPhysicalPath(r.Root)
	if err != nil {
		return unreadable
	}
	record, err := trust.OpenRemoval(root)
	if errors.Is(err, os.ErrNotExist) {
		// Nobody has asked for an open update here: only the record is proved absent.
		return UpdateResult{Token: update.ResultRefused, Reason: update.ReasonNotInstalled}
	}
	if err != nil {
		return unreadable
	}
	id := record.ID()
	if record.Close() != nil {
		return unreadable
	}
	cell, err := localcell.New(localcell.Config{Root: root, Timeout: repairTimeout})
	if err != nil {
		return unreadable
	}
	var result run.ApplyResult
	answer := run.Answer{Token: update.ResultUnfinished, Reason: update.ReasonStateUnclear}
	switch {
	case r.Command == update.ResultDiscard:
		_, _, result.Reconciled, answer, _ = discardUpdate(ctx, root, id, r.Operation, r.Confirmation)
	case r.Command == update.ResultApply && r.SetDir != "":
		_, result, answer, _ = applyUpdate(ctx, root, id, run.ApplyRequest{Directory: r.SetDir, Tag: r.ReleaseTag, Roots: r.Roots, Clock: r.Clock})
	case r.Command == update.ResultApply:
		_, result.Reconciled, answer, _ = recoverUpdate(ctx, root, id)
	}
	value := updateValue(r, id, result, answer, ctx.Err() != nil)
	// Every lock is free now. The records only select the advice.
	value.Registration, value.Unit, value.DesiredState = updateAdvice(ctx, cell, root, id)
	if value.Reason == update.ReasonBusy {
		value.HostRunning = hostAnswers(cell, ctx)
	}
	return value
}

func updateValue(r UpdateRequest, id string, result run.ApplyResult, answer run.Answer, stopped bool) UpdateResult {
	forwarded := result.Reconciled.Forwarded
	value := UpdateResult{
		Token: answer.Token, Reason: answer.Reason, Success: answer.Success,
		InstallationID: id, Operation: answer.Operation, Installed: answer.Installed, Target: answer.Target, Object: answer.Object,
		Stopped: stopped, SetUnused: result.Kind == run.ApplyUpdateOpen,
		NoSpace: forwarded.Held && forwarded.Shortage != (port.Shortage{}),
	}
	// Beside unfinished this tag would name the program that has just run as
	// the one that can read the records.
	if value.Target == "" && value.Token == update.ResultRefused && r.Command == update.ResultApply && r.SetDir != "" && !value.SetUnused {
		value.Target = r.ReleaseTag
	}
	return value
}

// updateAdvice leaves all three empty for a recorded unit without a readable
// state: the advice would otherwise say that the cell stays stopped.
func updateAdvice(ctx context.Context, cell *localcell.Cell, root, id string) (registration RepairRegistration, unit, desired string) {
	descriptor, stateErr := cell.ServiceDescriptor()
	if stateErr == nil && (descriptor.DesiredState == "running" || descriptor.DesiredState == "stopped") {
		desired = descriptor.DesiredState
	}
	// An ended work would make a good record unreadable.
	path, link, err := updateRegistration(root, id)(context.WithoutCancel(ctx))
	switch {
	case err != nil:
		return RepairRegistrationUnreadable, "", desired
	case path == "" && link == "":
		return RepairUnregistered, "", desired
	case desired == "":
		return "", "", ""
	}
	return RepairRegistered, filepath.Base(path), desired
}

// sessionRegistration reads the registration of the installation that the
// session holds.
func sessionRegistration(session trust.UpdateSession) func(context.Context) (string, string, error) {
	return func(ctx context.Context) (string, string, error) {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		observation, err := session.Observe()
		if err != nil {
			return "", "", err
		}
		return updateRegistration(observation.Root, observation.InstallationID)(ctx)
	}
}

func updateRegistration(root, id string) func(context.Context) (string, string, error) {
	return func(ctx context.Context) (string, string, error) {
		if err := ctx.Err(); err != nil {
			return "", "", err
		}
		paths, err := readRegistration(root, id)
		return paths.unit, paths.link, err
	}
}
