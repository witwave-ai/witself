package localcell

import (
	"context"
	"errors"
	"os"
	"strings"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	errUpdateForwardPG     fixedCause = "update_forward_postgres_unproved"
	errUpdateForwardStarts fixedCause = "update_forward_postgres_starts_exhausted"
)

// After C and settled event 17, release the gate and prove the restricted
// programs gone. This holder removes the proof login and records final SQL
// before stopping its own server. Stop a previous holder's server without
// connecting. Recover a dirty copy or a clean copy missing final SQL. Once
// clean with final SQL, settle custody and seal the ticket, which answers
// subsequent SQL questions.
func (s updateStore) withUpdateForwardPG(ctx context.Context, key updateTxnKey, readSelection func(context.Context) (updateTxnSelection, error),
	step func(*os.File, updatePreparation, updateTxnSubject, updateProgressObservation, updateAttemptFacts, update.SQLEvidence) error) error {
	entered := false
	err := s.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		entered = true
		plan, progress, err := s.readUpdateTicketProgress(ctx, prep)
		// Exclude the abort entrance before asking for the direction.
		if err != nil || progress.progress.head.revision != 17 {
			return errUpdateForwardPG
		}
		log, err := s.cell.readUpdateLog(ctx)
		if err != nil {
			return errUpdateForwardPG
		}
		target, err := s.readUpdateSQL(ctx, key, update.SQLStart{}, false)
		raw, bytesErr := target.Bytes()
		if err != nil || bytesErr != nil {
			return errUpdateForwardPG
		}
		digest := update.Digest(raw)
		intent := plan.updatePlanIntent(prep)
		subject := updateTxnSubject{intent.id, intent.key, prep.updateTxnOwner()}
		attempts, err := s.readUpdateAttempts(ctx, subject, progress, true)
		if err != nil {
			return errUpdateForwardPG
		}
		_, err = s.checkUpdatePGDeparture(ctx, updatePGDepartureInput{
			prep: prep, plan: plan, subject: subject, progress: progress, log: log,
			readSelection: readSelection, observer: updateTxnFresh{}, attempts: attempts,
			source: updateRecoverySource{location: updateRecoveryAtRoot, candidate: updateRecoveryAtCopy},
			target: updatePGDepartureTarget{key: key, candidate: prep.Data, digest: digest},
		})
		if err != nil {
			return err
		}
		return step(parent, prep, subject, progress, attempts, target)
	})
	if !entered {
		return errUpdateForwardPG
	}
	return err
}

func (s updateStore) persistUpdateForwardSQL(ctx context.Context, key updateTxnKey, readSelection func(context.Context) (updateTxnSelection, error),
	start updatePGStart, process updateLaunchedProcess, inc updatePGIncarnation) error {
	return s.withUpdateForwardPG(ctx, key, readSelection, func(_ *os.File, _ updatePreparation, subject updateTxnSubject,
		progress updateProgressObservation, attempts updateAttemptFacts, _ update.SQLEvidence) error {
		if !s.updatePrivatePGLaunchedHere(ctx, subject, progress, attempts, &process) {
			return errUpdateForwardPG
		}
		departed := func() bool {
			current, err := s.readUpdateAttempts(ctx, subject, progress, true)
			return err == nil && current.state == updateAttemptPostgresLive
		}
		{
			loginCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
			err := s.removeUpdateProofRole(loginCtx, start, process, inc, departed)
			cancel()
			if err != nil {
				return err
			}
		}
		recordCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
		defer cancel()
		_, err := s.recordUpdateSQL(recordCtx, start, process, inc, true, departed)
		return err
	})
}

// An error after launch ends this holder's run, and the next holder ends any
// surviving server as a launch of another acquisition.
func (s updateStore) recoverUpdateForwardPG(ctx context.Context, key updateTxnKey, readSelection func(context.Context) (updateTxnSelection, error),
	stop updatePGStopResult) (start updatePGStart, process updateLaunchedProcess, inc updatePGIncarnation, err error) {
	err = s.withUpdateForwardPG(ctx, key, readSelection, func(parent *os.File, prep updatePreparation, _ updateTxnSubject,
		progress updateProgressObservation, _ updateAttemptFacts, target update.SQLEvidence) error {
		gone := stop.allGone
		if gone == nil || stop.state != updatePGStopClean && stop.state != updatePGStopDirty {
			return errUpdateForwardPG
		}
		last := gone.lastPG.Intent
		_, err := s.readUpdateFinalSQL(ctx, key, last.Attempt)
		if err == nil && stop.state == updatePGStopClean || err != nil && !errors.Is(err, os.ErrNotExist) {
			return errUpdateForwardPG
		}
		if !updatePermitBudgetAllows(gone.permits, updatePGPermitRole(true)) {
			return errUpdateForwardStarts
		}
		password, err := s.readUpdateForwardPassword(ctx, key, parent, prep, progress)
		if err != nil {
			return err
		}
		boot, bootErr := serviceBootID()
		attempt, idErr := id.New("attempt")
		if bootErr != nil || idErr != nil {
			return errUpdateForwardPG
		}
		settings := target.Reading.Settings
		start = updatePGStart{
			intent: updatePermitIntent{
				Scope:   updatePermitScope{prep.Initial.Scope.InstallationID, prep.OperationID, prep.Fence.Generation, prep.Data},
				Program: last.Program, ProgramDigest: last.ProgramDigest, Boot: boot, Attempt: attempt,
			},
			inventory: updatePGInventory{system: target.Reading.System, settings: updatePGSettings{
				connections: settings[0], workers: settings[1], walSenders: settings[2], prepared: settings[3], locks: settings[4],
			}},
			roles: []updatePGRole{updatePGBootstrap}, password: password,
		}
		process, inc, err = s.recoverUpdatePostgres(ctx, start, gone)
		return err
	})
	return start, process, inc, err
}

func (s updateStore) readUpdateForwardPassword(ctx context.Context, key updateTxnKey, parent *os.File, prep updatePreparation, progress updateProgressObservation) (string, error) {
	session := updateCopySession{ctx: ctx, store: s, key: key, prep: prep, parent: parent}
	dir, err := session.openDirectory(parent, updateCopyDirectory)
	if err != nil {
		return "", errUpdateForwardPG
	}
	defer func() { _ = dir.Close() }()
	session.dir = dir
	inventory, _, _, err := session.readUpdateTicketInventory(progress)
	if err != nil {
		return "", errUpdateForwardPG
	}
	const name = "run/postgres.password"
	data, err := session.readCopyMember(name, 128, nil)
	if err != nil {
		return "", errUpdateForwardPG
	}
	digest := update.Digest(data)
	for _, entry := range inventory.Entries {
		if entry.Path == name && entry.SHA256 == digest {
			return strings.TrimSpace(string(data)), nil
		}
	}
	return "", errUpdateForwardPG
}
