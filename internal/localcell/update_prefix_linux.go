package localcell

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

type updateOpeningReceipts struct {
	log     updateLog
	fence   os.FileInfo
	removal updateTerminalRemoval
}

type updateOpeningObservation struct {
	port.Opening
	log     updateLog
	prep    updatePreparation
	subject updateTxnSubject
}

func (c *Cell) readUpdateOpening(ctx context.Context, s *updateStore, receipts updateOpeningReceipts) (updateOpeningObservation, error) {
	var seen updateOpeningObservation
	mark, err := c.readUpdateMark(ctx)
	if err != nil {
		return seen, err
	}
	seen.Mark = mark
	if mark != update.NextAbsent {
		return seen, nil
	}
	log, err := c.readUpdateLog(ctx)
	if err != nil || log.absent {
		return seen, err
	}
	raw, info, err := readUpdateStoreFile(ctx, c.path("journal", "maintenance.json"))
	switch {
	case errors.Is(err, os.ErrNotExist):
		seen.Fence = update.NextFenceAbsent
	case err != nil:
		return seen, err
	default:
		seen.Fence = update.NextFenceForeign
	}
	seen.log = log
	switch {
	case log.competing:
		seen.Operation = update.NextForeign
	case log.tornOpener:
		seen.Operation = update.NextTornOpener
	case log.pending != nil:
		seen.Operation = update.NextOpen
	case log.updateComplete:
		seen.Closed = true
		seen.Subject.ID = log.updateID
	default:
		seen.Operation = update.NextNoOperation
	}
	if seen.Operation != update.NextOpen && !seen.Closed {
		return seen, nil
	}
	seen.Prefix = update.NextPending
	if c.sameUpdateEvidenceLog(receipts.log, log) {
		seen.Prefix = update.NextExact
	}
	if seen.Closed {
		return seen, nil
	}

	dir := c.path("journal", "updates", log.updateID)
	prep, plan, err := s.readUpdatePreparationSet(ctx, dir)
	if err != nil || prep.Owner.Evidence() != s.owner {
		return seen, errUpdatePartialState
	}
	seen.prep = prep
	seen.subject = updateTxnSubject{plan.IntentID, updateTxnKey{s.scope.InstallationID, prep.OperationID, prep.Initial.Counter}, prep.updateTxnOwner()}
	seen.Subject = port.Subject{ID: prep.OperationID, Generation: prep.Initial.Counter}

	exactFence := bytes.Equal(raw, updateMaintenanceBytes(prep.Fence))
	terminalPath := c.path("journal", "updates", log.updateID, "terminal.json")
	_, terminalErr := os.Lstat(terminalPath)
	terminal := !errors.Is(terminalErr, os.ErrNotExist)
	prefix := log
	if terminal {
		prefix.tornTail = false
	}
	// Read only complete lines before replay. With zero lines and a foreign
	// fence, keep the progress reader's check of the fence beside event 1.
	completeOnly := terminal || !log.tornTail && !exactFence &&
		(seen.Fence == update.NextFenceAbsent || len(log.lines) != 0)
	progress, err := c.observeUpdateProgressPrefix(ctx, prefix, seen.subject, completeOnly)
	if err != nil {
		return seen, err
	}
	if terminal {
		record, _, err := readUpdateTerminal(ctx, terminalPath, prep, progress.progress.head, "")
		if err != nil {
			return seen, err
		}
		if log.tornTail && (seen.Fence != update.NextFenceAbsent || !strings.HasPrefix(record.logSuffix().line, log.tail)) {
			return seen, errUpdatePartialState
		}
		if seen.Fence == update.NextFenceAbsent && receipts.removal == (updateTerminalRemoval{s.hold, s.cold, record}) {
			seen.Fence = update.NextUnlinked
		}
	}
	seen.Suffix = update.NextAbsent
	if log.tornTail {
		seen.Suffix = update.NextExact
	}
	seen.Events = update.NextCount(len(log.lines) + 1)
	if exactFence {
		seen.Fence = update.NextFenceUnsynced
		if sameUpdateLogFile(receipts.fence, info) {
			seen.Fence = update.NextFenceExact
		}
	}
	return seen, nil
}

func (s *updateCommandScope) normalizeCommandOpening(ctx context.Context, subject port.Subject) (port.Opening, error) {
	var opening port.Opening
	err := s.withCommandRead(ctx, func() error {
		seen, err := s.store.cell.readUpdateOpening(ctx, s.store, s.opening)
		if err != nil {
			return err
		}
		opening = seen.Opening
		if subject == (port.Subject{}) {
			return nil
		}
		if subject != opening.Subject {
			return errUpdatePartialState
		}
		changed, err := s.settleCommandOpening(ctx, seen)
		if changed {
			opening = port.Opening{Subject: subject, Changed: true}
		}
		return err
	})
	if err != nil {
		return port.Opening{}, err
	}
	return opening, nil
}

func (s *updateCommandScope) settleCommandOpening(ctx context.Context, seen updateOpeningObservation) (bool, error) {
	c, hold := s.store.cell, s.store.hold
	step, _ := update.NextUpdateStep(update.NextFacts{
		Mark: seen.Mark, Operation: seen.Operation, Prefix: seen.Prefix, Suffix: seen.Suffix, Fence: seen.Fence,
	})
	var err error
	switch {
	case seen.Closed && seen.Fence == update.NextFenceAbsent && seen.Prefix == update.NextPending,
		step == update.NextSyncPrefix && seen.log.tornTail:
		_, s.opening.log, err = c.settleUpdateProgress(ctx, hold, seen.log, seen.subject, s.store)
	case step == update.NextSyncPrefix:
		s.opening.log, err = c.settleUpdateLog(ctx, hold, seen.log, updateLogSuffix{}, s.store)
	case step == update.NextReplayFence || step == update.NextSyncFence:
		if err = s.store.publishUpdateMaintenance(ctx, seen.prep, seen.log); err != nil {
			return false, err
		}
		raw, info, err := readUpdateStoreFile(ctx, c.path("journal", "maintenance.json"))
		if err != nil || !bytes.Equal(raw, updateMaintenanceBytes(seen.prep.Fence)) {
			hold.failUpdatePublication(errUpdatePartialState)
			return false, errUpdatePartialState
		}
		s.opening.fence = info
	default:
		return false, nil
	}
	return err == nil, err
}
