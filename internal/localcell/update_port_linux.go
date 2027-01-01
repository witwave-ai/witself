//go:build linux

package localcell

import (
	"context"
	"sync"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

const errUpdateCommandUnavailable fixedCause = "localcell: update command scope unavailable"

type updateCommandScope struct {
	store *updateStore
	ctx   context.Context

	mu                sync.Mutex
	closed            bool
	failed            bool
	reader            chan struct{}
	target            port.Target
	sourceRead        uint64
	sourceAdmission   *updateSourceAdmission
	coldAdmitting     bool
	opening           updateOpeningReceipts
	copyWitnessDigest string
	prepareAttempted  bool
	preparation       *updatePreparationInput
	eventHead         updateTxnLink
	quietProfile      *updatePGConfig
	candidate         updateCommandCandidate
	recoveryStarted   bool
	landing           *updateLandingPublicationReceipt
}

// WithCommandUpdate borrows the caller's installation, operation and writer
// holds. Its port methods are callable only within use and one at a time.
func (c *Cell) WithCommandUpdate(
	ctx context.Context,
	hold *UpdateHold,
	installation port.Installation,
	host port.HostSession,
	use func(port.Local) error,
) error {
	if hold == nil || hold.starting || use == nil ||
		missingUpdateColdHold(installation) || missingUpdateColdHold(host) {
		return errUpdateStoreScope
	}
	return c.withUpdateStore(ctx, hold, installation, host, "", func(scope *updateCommandScope) error {
		// The abort members record the decision and take back only the effects
		// it covers. Staging, activation and name projection have their own members.
		return use(port.Local{
			Recovery: port.Recovery{
				ReadPrefix:         scope.readCommandPrefix,
				Normalize:          scope.normalizeCommandOpening,
				ReadPhysical:       scope.readCommandPhysical,
				Settle:             scope.settleCommandUpdate,
				Forward:            scope.forwardCommandUpdate,
				ReadTargetVersions: scope.readCommandTargetVersions,
				UseTarget:          scope.useCommandTarget,

				DecideAbort:         scope.decideCommandAbort,
				BackOut:             scope.backOutCommandAbort,
				DisposeAbortReserve: scope.releaseCommandAbort,
				// ReadSwitch makes no effect and gives the host the image that distinguishes C from X.
				ReadSwitch: scope.readCommandSwitch,
			},
			ReadFinal:          scope.readCommandFinal,
			ReadClaims:         scope.readCommandClaims,
			ReadVolume:         scope.readCommandVolume,
			ReadSource:         scope.readUpdateSource,
			WriteStageClaim:    scope.writeCommandStageClaim,
			IssueStageTicket:   scope.issueCommandStageTicket,
			SettleStageTicket:  scope.settleCommandStageTicket,
			SweepStageRecord:   scope.sweepCommandStageRecord,
			ConsumeStageClaim:  scope.consumeCommandStageClaim,
			AdvanceStageTicket: scope.advanceCommandStageTicket,
			StartCopy:          scope.startCommandCopy,
			CheckCopyRoom:      scope.checkCommandCopyRoom,
			CopyCold:           scope.copyCommandCold,
			CheckStageRoom:     scope.checkCommandStageRoom,
			CheckSweptRoom:     scope.checkCommandSweptRoom,
			FinishCopy:         scope.finishCommandCopy,
			CheckMigrationRoom: scope.checkCommandMigrationRoom,
			CheckColdSource:    scope.recheckCommandSource,
			Room:               scope.readCommandRoom,
			MeasureTarget:      scope.measureCommandTarget,
			StartCandidate:     scope.startCommandCandidate,
			MigrateCandidate:   scope.migrateCommandCandidate,
			ProveCandidate:     scope.proveCommandCandidate,
			Reap:               scope.reapCommandPreparations,
			Prepare:            scope.prepareCommandUpdate,
			Open:               scope.openCommandUpdate,
			Begin:              scope.beginCommandUpdate,
			Quiesce:            scope.quiesceCommandUpdate,
			AdmitCold: func(work context.Context, registration func(context.Context) (string, string, error)) error {
				adapter, _ := NewServiceAdapter().(*systemdUserAdapter)
				return scope.admitUpdateCold(work, adapter, registration)
			},
		})
	})
}

func (c *Cell) withUpdateStore(ctx context.Context, hold *UpdateHold, installation updateInstallationHold,
	host updateColdHostSession, expectedID string, use func(*updateCommandScope) error) (result error) {
	if c == nil || missingUpdateColdHold(ctx) {
		return errUpdateStoreScope
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if !hold.mu.TryLock() {
		return errUpdateCommandUnavailable
	}
	if hold.commandReserved {
		hold.mu.Unlock()
		return errUpdateCommandUnavailable
	}
	hold.commandReserved = true
	hold.mu.Unlock()
	defer func() {
		hold.mu.Lock()
		hold.commandReserved = false
		hold.mu.Unlock()
	}()

	s, err := newUpdateStore(ctx, c, hold)
	if err != nil {
		return err
	}
	if expectedID != "" && expectedID != s.scope.InstallationID {
		return errUpdateStoreScope
	}
	s.installation = installation
	s, err = s.underUpdateColdSource(updateColdSource{cell: c, hold: hold, installationID: s.scope.InstallationID, hostSession: host})
	if err != nil {
		return err
	}
	scope := &updateCommandScope{store: &s, ctx: ctx}
	if err := scope.checkCommandScope(ctx); err != nil {
		return err
	}
	defer func() {
		scope.mu.Lock()
		scope.closed = true
		scope.sourceAdmission = nil
		scope.preparation = nil
		scope.quietProfile = nil
		scope.landing = nil
		reader := scope.reader
		scope.mu.Unlock()
		if reader != nil {
			<-reader
		}
		scope.closeCommandCandidate()
		// Closing admission and joining the reader makes its failure state final.
		if err := scope.checkCommandScope(updateOperation(ctx)); result == nil {
			result = err
			if result == nil && scope.failed {
				result = errUpdateStoreScope
			}
		}
	}()
	return use(scope)
}

func (s *updateCommandScope) checkCommandScope(ctx context.Context) error {
	if s.store.hold.PublicationUnproved() || s.store.cold == nil {
		return errUpdateStoreScope
	}
	operation := updateOperation(ctx)
	if s.store.hold.starting {
		operation = updateOperation(s.ctx)
	} else if err := s.ctx.Err(); err != nil {
		// An uncarried command retains its scope-level cancellation check.
		parent := &struct{ context.Context }{s.ctx}
		if updateOperation(parent) == parent {
			return err
		}
	}
	if !s.store.checkUpdateStore(operation) {
		return errUpdateStoreScope
	}
	return ctx.Err()
}

func (s *updateCommandScope) withCommandRead(ctx context.Context, read func() error) (result error) {
	if missingUpdateColdHold(ctx) {
		return errUpdateStoreScope
	}
	s.mu.Lock()
	if s.closed || s.failed || s.reader != nil {
		s.mu.Unlock()
		return errUpdateCommandUnavailable
	}
	reader := make(chan struct{})
	s.reader = reader
	s.mu.Unlock()
	checked := false
	defer func() {
		s.mu.Lock()
		s.failed = !checked
		if s.closed && result == nil {
			result = errUpdateCommandUnavailable
		}
		s.reader = nil
		close(reader)
		s.mu.Unlock()
	}()
	if err := s.checkCommandScope(ctx); err != nil {
		checked = err != errUpdateStoreScope
		return err
	}
	defer func() {
		if err := s.checkCommandScope(ctx); err != nil {
			checked = err != errUpdateStoreScope
			result = err
			return
		}
		checked = true
	}()
	return read()
}

// landedUpdateTicket returns the digest of the ticket for which this very hold
// has landed, or the empty word.
func (s *updateCommandScope) landedUpdateTicket() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.landing == nil || s.landing.hold != s.store.hold {
		return ""
	}
	return s.landing.ticket
}

func (s *updateCommandScope) readCommandPrefix(ctx context.Context) (port.Prefix, error) {
	var prefix port.Prefix
	err := s.withCommandRead(ctx, func() error {
		log, err := s.store.cell.readUpdateLog(ctx)
		if err != nil {
			return err
		}
		fence, err := s.store.cell.readMaintenanceFence(ctx)
		if err != nil {
			return err
		}
		prefix = port.Prefix{
			InstallationID: s.store.scope.InstallationID, Owner: s.store.owner,
			Absent: log.absent, Competing: log.competing, CleanupOnly: log.cleanupOnly,
			TornOpener: log.tornOpener, TornTail: log.tornTail, UpdateComplete: log.updateComplete,
			UpdateID: log.updateID, ClosureID: log.closureID, ClosureLine: log.closureLine, Tail: log.tail,
			CompleteBytes: log.durableBytes, Length: log.length, Padding: log.padding, Digest: log.digest, Lines: log.lines,
		}
		if log.pending != nil {
			prefix.Operation, prefix.Step = log.pending.Operation, log.pending.Step
		}
		if fence != nil {
			prefix.Fence = &port.Fence{Generation: fence.Generation, OperationID: fence.OperationID, Since: fence.Since}
		}
		return nil
	})
	if err != nil {
		return port.Prefix{}, err
	}
	return prefix, nil
}

func (s *updateCommandScope) readCommandTargetVersions(ctx context.Context) (port.Versions, error) {
	var versions port.Versions
	err := s.withCommandRead(ctx, func() error {
		lines, err := s.store.readUpdateTargetVersions(ctx)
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

func (s *updateCommandScope) readCommandClaims(ctx context.Context) (map[string]update.StageMember, error) {
	var members map[string]update.StageMember
	err := s.withCommandRead(ctx, func() error {
		var err error
		members, err = s.store.readUpdateStageClaims(ctx)
		return err
	})
	if err != nil {
		return nil, err
	}
	return members, nil
}

func (s *updateCommandScope) readCommandVolume(ctx context.Context) (port.Volume, error) {
	var volume port.Volume
	err := s.withCommandRead(ctx, func() error {
		hold := s.store.hold
		hold.mu.Lock()
		root := hold.directories[0]
		hold.mu.Unlock()
		observation, err := observeUpdateCapacityVolume(root)
		if err != nil {
			return err
		}
		volume = port.Volume{
			BlockSize: observation.blockSize, AvailableBlocks: observation.availableBlocks, FreeInodes: observation.freeInodes,
		}
		return nil
	})
	if err != nil {
		return port.Volume{}, err
	}
	return volume, nil
}
