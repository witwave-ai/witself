//go:build linux

package localcell

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// updateCommandCandidate is the first private PostgreSQL that this command
// started. The login of the proof lives in memory only and dies with the scope.
type updateCommandCandidate struct {
	start       updatePGStart
	process     updateLaunchedProcess
	incarnation updatePGIncarnation
	login       updateMigrationProofLogin
}

// keptCommandCold returns the admission that measured the source of this store.
func (s *updateCommandScope) keptCommandCold() (*updateColdAdmission, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sourceAdmission == nil || s.sourceAdmission.cold == nil || s.sourceAdmission.cold.source != s.store.cold {
		return nil, errUpdateColdChanged
	}
	return s.sourceAdmission.cold, nil
}

// measureCommandTarget runs the target's programs for their version lines
// before any permit names them, so the caller gives path and digest. Only the
// move ticket reads these lines later. The SQL record before event 16 compares
// the running server with the plan.
func (s *updateCommandScope) measureCommandTarget(ctx context.Context, programs port.Programs) (port.Versions, error) {
	var versions port.Versions
	err := s.withCommandRead(ctx, func() error {
		lines, err := s.store.measureTargetVersions(ctx, [3]updateVersionProgram{
			{programs.PostgreSQL.Path, programs.PostgreSQL.Digest},
			{programs.Server.Path, programs.Server.Digest},
			{programs.Worker.Path, programs.Worker.Digest},
		})
		if err != nil {
			return err
		}
		versions = port.Versions{PostgreSQL: lines[0], Server: lines[1], Worker: lines[2]}
		return nil
	})
	if err != nil {
		return port.Versions{}, err
	}
	return versions, nil
}

// startCommandCandidate writes event 11 and then starts the private PostgreSQL
// on the copy. The event is the one turn of this start, which is never repeated.
func (s *updateCommandScope) startCommandCandidate(ctx context.Context, program port.Program) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		const number = 11
		cold, err := s.keptCommandCold()
		if err != nil {
			return err
		}
		_, prep, subject, seen, err := s.readCommandCopyEvent(ctx, number)
		if err != nil {
			return err
		}
		boot, bootErr := serviceBootID()
		attempt, attemptErr := id.New("attempt")
		identity, identityErr := id.New("event")
		if bootErr != nil || attemptErr != nil || identityErr != nil {
			return errUpdateProgress
		}
		start := updatePGStart{
			intent: updatePermitIntent{
				Scope:   updatePermitScope{subject.key.installation, subject.key.operation, subject.key.generation, prep.Data},
				Program: program.Path, ProgramDigest: program.Digest, Boot: boot, Attempt: attempt,
			},
			inventory: updatePGInventory{system: cold.sourceSystem, settings: cold.settings, walSegmentBytes: cold.walSegmentBytes},
			roles:     []updatePGRole{updatePGBootstrap, updatePGMigrator, updatePGProof},
			password:  cold.bootstrap,
		}
		event, line, err := newUpdateEventLine(subject, seen.progress.head, identity, updateMigrating, number)
		if err != nil {
			return err
		}
		if err := s.store.appendUpdateProgress(ctx, event, line, update.ProgressEvidenceKind(number), nil, updateFenceAcknowledgment{}); err != nil {
			return err
		}
		process, incarnation, err := s.store.startUpdatePostgres(ctx, start)
		// The start can return an open process handle beside its error.
		s.mu.Lock()
		s.candidate = updateCommandCandidate{start: start, process: process, incarnation: incarnation}
		s.mu.Unlock()
		return err
	})
}

// closeCommandCandidate gives the process handle back and forgets the login.
// It ends no server: an abort proves the departure from the permits.
func (s *updateCommandScope) closeCommandCandidate() {
	s.mu.Lock()
	handle := s.candidate.process.Handle
	s.candidate = updateCommandCandidate{}
	s.mu.Unlock()
	_ = handle.Close()
}

// migrateCommandCandidate carries out the one migration up to the durable
// event 12 and keeps the login of the proof beside the running server.
func (s *updateCommandScope) migrateCommandCandidate(ctx context.Context, pair update.Pair, server port.Program) error {
	if s.store.heldByStartingHost() {
		return errUpdateStartingHost
	}
	return s.withCommandRead(ctx, func() error {
		plan, prep, subject, _, err := s.readCommandCopyEvent(ctx, 12)
		if err != nil {
			return err
		}
		// The reading above only observes. The migration asks for a settled log.
		log, err := s.store.cell.readUpdateLog(ctx)
		if err != nil {
			return err
		}
		seen, _, err := s.store.cell.settleUpdateProgress(ctx, s.store.hold, log, subject, s.store)
		if err != nil {
			return err
		}
		password, wait, err := s.readCommandMigrationCopy(ctx, subject.key)
		if err != nil {
			return err
		}
		s.mu.Lock()
		candidate := s.candidate
		s.mu.Unlock()
		login, err := s.store.runUpdateMigration(ctx, updateMigrationInput{
			prep: prep, plan: plan, subject: subject, progress: seen, pair: pair,
			start: candidate.start, postmaster: candidate.process, incarnation: candidate.incarnation,
			server: updateHealthProgram{path: server.Path, digest: server.Digest}, password: password, wait: wait,
		})
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.candidate.login = login
		s.mu.Unlock()
		return nil
	})
}

// readCommandMigrationCopy reads the migrator's password and the migration
// wait from the witnessed copy. The live files can have changed since.
func (s *updateCommandScope) readCommandMigrationCopy(ctx context.Context, key updateTxnKey) (password string, wait time.Duration, err error) {
	cold, err := s.keptCommandCold()
	if err != nil {
		return "", 0, err
	}
	err = s.store.withUpdateOperation(ctx, key, func(parent *os.File, prep updatePreparation) error {
		copied := updateCopySession{ctx: ctx, key: key, prep: prep,
			witness: updateColdWitness{initial: cold.witness.initial, barrier: cold.witness.barrier}}
		dir, err := copied.openDirectory(parent, updateCopyDirectory)
		if err != nil {
			return err
		}
		defer func() { _ = dir.Close() }()
		copied.dir = dir
		inventory, err := copied.readWitnessedCopy()
		if err != nil {
			return err
		}
		raw, err := copied.readCopyManifest(inventory)
		var manifest Manifest
		if err != nil || json.Unmarshal(raw, &manifest) != nil {
			return errUpdateCopyInvalid
		}
		const name = "run/credentials/" + installerMigratorRole
		for _, entry := range inventory.Entries {
			if entry.Path != name || entry.Type != "file" {
				continue
			}
			secret, err := copied.readCopyMember(name, min(*entry.Size, updateStoreMaxBytes), nil)
			if err != nil || update.Digest(secret) != entry.SHA256 {
				return errUpdateCopyInvalid
			}
			password = strings.TrimSuffix(string(secret), "\n")
			wait, _ = s.store.cell.runtimeSettings(&manifest)
			return nil
		}
		return errUpdateCopyInvalid
	})
	if err != nil {
		return "", 0, err
	}
	return password, wait, nil
}
