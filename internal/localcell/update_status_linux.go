package localcell

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
)

// ReadUpdateStatus says which update stands in the cell and how far its records
// came. It changes nothing and syncs nothing. judge says what the handoff journal
// shows for this update. A nonnil record means the reading failed, with an empty
// name when the file is unknown. A zero selection with nil means no image of the
// update. revision reads the journal once more.
//
// It takes no lock, opens no lock file and does not ask whether one is held. It
// needs none: it never says what may be done, only what it has seen. The ordinary
// status before it makes one try for the operation lock that neither waits nor
// creates, and lets it go before this call. A starting host repeats its own try each
// 100 ms, so that one does not stop it, and this reading adds nothing to it. A command
// that begins behind the ordinary status can be seen in its last complete state. That
// is harmless: every command that follows an advice reads for itself under its holds.
func (c *Cell) ReadUpdateStatus(ctx context.Context,
	judge func(context.Context, port.Switch) (update.HandoffSelection, *string),
	revision func(context.Context) (uint64, bool)) (update.StatusReading, error) {
	var seen update.StatusReading
	// A line that a running host adds makes the first look fail. The second stands.
	for range 2 {
		seen = c.readUpdateStatusOnce(ctx, judge, revision)
		if err := ctx.Err(); err != nil {
			return update.StatusReading{}, err
		}
		if seen.Phase != update.StatusUnread && seen.Phase != update.StatusMoving {
			break
		}
	}
	return seen, nil
}

func (c *Cell) readUpdateStatusOnce(ctx context.Context, judge func(context.Context, port.Switch) (update.HandoffSelection, *string),
	revision func(context.Context) (uint64, bool)) update.StatusReading {
	log, err := c.readUpdateLog(ctx)
	seen := update.StatusReading{Operation: update.DiscardOperation{ID: log.updateID}}
	if err != nil {
		if _, err := os.Lstat(c.path("journal", "updates")); errors.Is(err, os.ErrNotExist) && c.updateFenceAbsent() {
			return update.StatusReading{Phase: update.StatusNone}
		}
		seen.Record = "journal/operations.jsonl"
		if _, err := c.cleanupInterruption(ctx); err != nil {
			seen.Record = "manifest.json"
		}
		return seen
	}
	fence, err := c.readMaintenanceFence(ctx)
	if err != nil {
		seen.Record = "journal/maintenance.json"
		return seen
	}
	if log.updateID == "" {
		if fence != nil {
			return update.StatusReading{Phase: update.StatusUnclear}
		}
		return update.StatusReading{Phase: update.StatusNone}
	}
	// Only behind an update: a fresh cell without a database is no begun removal.
	mark, err := c.readUpdateMark(ctx)
	if err != nil {
		return seen
	}
	if mark != update.NextAbsent {
		seen.Phase = update.StatusUnclear
		if mark == update.NextExact {
			seen.Phase = update.StatusRemoval
		}
		return seen
	}
	if log.updateComplete && fence != nil {
		seen.Phase = update.StatusUnclear
	} else {
		seen.Phase, seen.Record = c.readUpdateStatusRecords(ctx, log, fence, &seen, judge, revision)
	}
	if last, err := c.readUpdateLog(ctx); err != nil || !c.sameUpdateEvidenceLog(log, last) {
		seen.Phase, seen.Record, seen.Server = update.StatusMoving, "", false
	} else {
		seen.Closed = log.updateComplete && fence == nil
	}
	return seen
}

// readUpdateStatusRecords fills what the preparation says and returns the phase
// with the name of a record that gave no answer.
func (c *Cell) readUpdateStatusRecords(ctx context.Context, log updateLog, fence *maintenanceFence, seen *update.StatusReading,
	judge func(context.Context, port.Switch) (update.HandoffSelection, *string), revision func(context.Context) (uint64, bool)) (update.StatusPhase, string) {
	scope, err := c.readUpdateEvidenceScope(ctx)
	if err != nil {
		return update.StatusUnread, ".witself-installation.json"
	}
	folder := "journal/updates/" + log.updateID
	dir := c.path("journal", "updates", log.updateID)
	input, err := updateStore{cell: c, scope: scope}.readCommandSwitchPreparation(ctx, dir)
	if err != nil {
		return update.StatusUnread, folder
	}
	prep, plan := input.updatePreparation, input.plan
	seen.Installation, seen.Operation.Generation = scope.InstallationID, prep.Initial.Counter
	seen.Installed, seen.Release = plan.Source.Tag, prep.Target.Tag
	seen.Source, seen.Target, seen.Member = plan.SourceGeneration, prep.Generation, plan.TargetMember

	subject := updateTxnSubject{plan.IntentID, updateTxnKey{scope.InstallationID, prep.OperationID, prep.Initial.Counter}, prep.updateTxnOwner()}
	var shown port.Switch
	var selection update.HandoffSelection
	var unread *string
	ask := func(ctx context.Context, _ int, input updatePreparationInput, progress updateProgressObservation) update.HandoffSelection {
		scan, _ := updateTxnScanPrefix(subject, progress.progress) // The observation already passed this scan.
		shown = commandSwitch(port.Subject(seen.Operation), input, scan)
		shown.Later = updateSwitchLater(dir)
		if selection, unread = judge(ctx, shown); unread != nil {
			selection = update.HandoffSelection{}
		}
		return selection
	}
	terminal := filepath.Join(dir, "terminal.json")
	if _, err := os.Lstat(terminal); log.updateComplete || !errors.Is(err, os.ErrNotExist) {
		prefix := log
		prefix.tornTail = false
		if log.updateComplete {
			prefix.pending, prefix.competing = &Interruption{Operation: "update"}, false
		}
		progress, err := c.observeUpdateProgressPrefix(ctx, prefix, subject, true)
		if err != nil {
			return update.StatusUnread, folder
		}
		// Ordinary work may have changed the owner since, so it is not compared.
		record, _, err := readUpdateTerminal(ctx, terminal, prep, progress.progress.head, "")
		closing := record.logSuffix()
		switch {
		case err != nil || log.updateComplete && (updateLogSuffix{log.closureID, log.closureLine}) != closing:
			return update.StatusUnread, folder + "/terminal.json"
		case log.updateComplete: // Its end may be torn by later ordinary work.
		case fence != nil && *fence != prep.Fence:
			return update.StatusUnread, "journal/maintenance.json"
		case log.tornTail && (fence != nil || !strings.HasPrefix(closing.line, log.tail)):
			return update.StatusUnread, "journal/operations.jsonl"
		}
		ask(ctx, prep.Initial.Counter, input, progress)
		if unread != nil {
			return update.StatusUnread, *unread
		}
		if now, confirmed := revision(ctx); !confirmed || selection != (update.HandoffSelection{}) && selection.Revision != now {
			return update.StatusMoving, ""
		}
		return updateStatusPhase(record.Direction, selection.Meaning, shown.Later), ""
	}

	switch reason := c.observeUpdateEvidence(ctx, updateEvidenceReader{selection: ask, revision: revision}).reason; reason {
	case updateEvidenceComplete:
		phase := updateStatusPhase("", selection.Meaning, shown.Later)
		seen.Server = phase == update.StatusHeld && c.updateStatusServer(ctx, prep)
		return phase, ""
	case updateEvidenceChanged:
		return update.StatusMoving, ""
	case updateEvidenceFence:
		return update.StatusUnread, "journal/maintenance.json"
	case updateEvidencePreparation, updateEvidenceProgress:
		return update.StatusUnread, folder
	case updateEvidenceStableOwner:
		return update.StatusUnread, "manifest.json"
	case updateEvidenceReference: // The counter or the reference; the reason does not say which.
		return update.StatusUnread, "journal/updates"
	case updateEvidenceReferenceImage, updateEvidenceSelection:
		if reason == updateEvidenceSelection && unread != nil {
			return update.StatusUnread, *unread
		}
		return update.StatusUnclear, ""
	default:
		return update.StatusUnread, "journal/operations.jsonl"
	}
}

// updateStatusPhase joins the terminal direction, empty without a record, with
// what the handoff journal shows.
func updateStatusPhase(direction string, meaning update.HandoffMeaning, later bool) update.StatusPhase {
	switch {
	case meaning == update.HandoffCommitted && direction != updateTerminalAborted:
		return update.StatusCommitted
	case direction == updateTerminalCommitted:
	case meaning == update.HandoffOld, meaning == update.HandoffPreStaged, meaning == update.HandoffOwnStaged:
		return update.StatusStopped
	case meaning == update.HandoffFaulted:
		return update.StatusDiscarded
	case meaning == update.HandoffActivating && direction == "" && !later:
		return update.StatusHeld
	}
	return update.StatusUnclear
}

// updateStatusServer reports a private server that one launch record proves to
// run. False does not say that none runs.
func (c *Cell) updateStatusServer(ctx context.Context, prep updatePreparation) bool {
	boot, bootErr := serviceBootID()
	permits, err := readUpdatePermits(ctx, c.cfg.Root, updatePermitScope{prep.Initial.Scope.InstallationID, prep.OperationID, prep.Initial.Counter, prep.Data})
	if bootErr != nil || err != nil {
		return false
	}
	for _, permit := range permits {
		if permit.State == updatePermitPermitted && isUpdatePGPermitRole(permit.Intent.Role) && permit.Intent.Boot == boot {
			if birth, alive, err := processIdentity(permit.Binding.PID); err == nil && alive && birth == permit.Binding.Identity {
				return true
			}
		}
	}
	return false
}
