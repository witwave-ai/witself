package install

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/lockfile"
	"github.com/witwave-ai/witself/internal/localcell/trust"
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

func recoverUpdate(work context.Context, root, expectedID string) (entered bool, result run.Reconciled, err error) {
	entered, err = withHeldUpdate(work, root, expectedID, run.ReplacedRelease, func(_, operation context.Context, local port.Local, session trust.UpdateSession) (callErr error) {
		result, callErr = run.Reconcile(operation, local, session)
		return callErr
	})
	return entered, result, err
}

func discardUpdate(work context.Context, root, operationID, confirmation string) (entered bool, result run.DiscardResult, reconciled run.Reconciled, err error) {
	entered, err = withHeldUpdate(work, root, "", run.ReplacedRelease, func(work, operation context.Context, local port.Local, session trust.UpdateSession) (callErr error) {
		result, reconciled, callErr = run.DiscardAndAbort(work, operation, local, session, run.DiscardRequest{Operation: operationID, Confirmation: confirmation})
		return callErr
	})
	return entered, result, reconciled, err
}

func applyUpdate(work context.Context, root string, request run.ApplyRequest) (entered bool, result run.ApplyResult, err error) {
	entered, err = withHeldUpdate(work, root, "", run.ReplacedRelease, func(work, operation context.Context, local port.Local, session trust.UpdateSession) (callErr error) {
		request.ReadRegistration = sessionRegistration(session)
		result, callErr = run.Apply(work, operation, local, session, request)
		return callErr
	})
	return entered, result, err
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
