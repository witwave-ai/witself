//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	updateTerminalCommitted = "committed"
	updateTerminalAborted   = "aborted"
)

type updateTerminalRecord struct {
	Version    int                       `json:"version"`
	Operation  string                    `json:"operation_id"`
	Direction  string                    `json:"direction"`
	Events     uint64                    `json:"events"`
	Last       string                    `json:"last"`
	Generation int                       `json:"generation"`
	Data       string                    `json:"data"`
	Writer     update.PreparationWitness `json:"writer"`
	At         time.Time                 `json:"at"`
}

type updateTerminalStep uint8

const (
	updateTerminalWritten updateTerminalStep = iota + 1
	updateTerminalFenceReplayed
	updateTerminalFenceRemoved
	updateTerminalClosed
)

// The removal receipt is valid only under the uninterrupted hold that made it.
type updateTerminalRemoval struct {
	hold   *UpdateHold
	cold   *updateColdSource
	record updateTerminalRecord
}

func updateTerminalLine(at time.Time) string {
	line, _ := json.Marshal(updateJournalEntry{Operation: "update", Step: "operation", State: "done", At: at})
	return string(line) + "\n"
}

// advanceUpdateTerminal makes one settlement effect. A successor with an open
// operation and no receipt must replay an absent fence before proceeding.
func (s updateStore) advanceUpdateTerminal(ctx context.Context, prep updatePreparation, subject updateTxnSubject,
	settled updateSettled, direction string, removal *updateTerminalRemoval) (step updateTerminalStep, err error) {
	if removal == nil || settled.operationID != prep.OperationID ||
		subject.key != (updateTxnKey{installation: s.scope.InstallationID, operation: prep.OperationID, generation: prep.Fence.Generation}) ||
		subject.owner.fence != prep.Fence || s.checkUpdateMaintenancePreparation(ctx, prep) != nil {
		return 0, errUpdatePartialState
	}
	log, err := s.cell.readUpdateLog(ctx)
	if err != nil || log.competing || log.updateID != prep.OperationID {
		return 0, errUpdatePartialState
	}
	closed := log.updateComplete && log.pending == nil
	// Authenticate the complete progress independently of any outer done suffix.
	prefix := log
	prefix.tornTail = false
	if closed {
		prefix.pending = &Interruption{Operation: "update"}
	}
	seen, err := s.cell.observeUpdateProgress(ctx, prefix, subject)
	if err != nil {
		return 0, err
	}
	head := seen.progress.head
	if head.revision >= 5 && s.cold == nil {
		return 0, errUpdatePartialState
	}
	data := prep.Initial.Data
	switch {
	case direction == updateTerminalCommitted && head.revision == updateTxnEventLimit:
		data = prep.Data
	case direction == updateTerminalAborted && head.revision <= updateTxnEventLimit-2:
	default:
		return 0, errUpdatePartialState
	}

	path := s.cell.path("journal", "updates", prep.OperationID, "terminal.json")
	var record updateTerminalRecord
	raw, readErr := readUpdateProgressRecord(ctx, path, &record)
	want := updateTerminalRecord{Version: 1, Operation: prep.OperationID, Direction: direction, Events: head.revision,
		Last: head.id, Generation: prep.Fence.Generation, Data: data, Writer: record.Writer, At: record.At}
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) || raw != nil && (record != want ||
		!record.Writer.Valid() || record.At.IsZero() || record.At.Location() != time.UTC) {
		return 0, errUpdatePartialState
	}
	line := updateTerminalLine(record.At)
	suffix := seen.suffix
	if raw != nil && log.tornTail {
		suffix = updateLogSuffix{operationID: prep.OperationID, line: line}
	}
	fencePath := s.cell.path("journal", "maintenance.json")
	fence, fenceErr := readUpdateStoreBytes(ctx, fencePath)
	absent := errors.Is(fenceErr, os.ErrNotExist)
	expected := updateMaintenanceBytes(prep.Fence)
	if !absent && (fenceErr != nil || !bytes.Equal(fence, expected)) ||
		closed && (!absent || raw == nil || log.closureLine != line) {
		return 0, errUpdatePartialState
	}

	defer func() {
		if err != nil {
			step = 0
			s.hold.failUpdatePublication(err)
		}
	}()
	log, err = s.cell.settleUpdateLog(ctx, s.hold, log, suffix, &s)
	if err != nil {
		return 0, err
	}
	if raw != nil && s.settleUpdateStoreRecord(ctx, path, raw) != nil {
		return 0, errUpdatePartialState
	}
	switch {
	case closed:
		return updateTerminalClosed, nil
	case absent && (raw == nil || *removal != (updateTerminalRemoval{s.hold, s.cold, record})):
		return updateTerminalFenceReplayed, s.publishUpdateMaintenance(ctx, prep, log)
	case raw == nil:
		if fence, err := readUpdateStoreBytes(ctx, fencePath); err != nil || !bytes.Equal(fence, expected) {
			return 0, errUpdatePartialState
		}
		writer, err := currentUpdateEvaluator()
		if err != nil {
			return 0, err
		}
		want.Writer, want.At = update.PreparationWitness(writer), time.Now().UTC()
		body, err := json.Marshal(want)
		if err != nil {
			return 0, errUpdatePartialState
		}
		return updateTerminalWritten, s.writeUpdateStoreRecord(ctx, path, nil, body)
	case absent:
		_, err := s.cell.closeUpdateLog(ctx, s.hold, log, updateLogClosure{hold: s.hold, settled: settled, line: line}, &s)
		return updateTerminalClosed, err
	default:
		fence, err := readUpdateStoreBytes(ctx, fencePath)
		if err != nil || !bytes.Equal(fence, expected) || !s.checkUpdateStore(ctx) ||
			removePrivateFile(fencePath) != nil || !s.checkUpdateStore(ctx) || syncUpdateJournalDirectory(s.cell.path("journal")) != nil ||
			!s.cell.updateFenceAbsent() || !s.checkUpdateStore(ctx) {
			return 0, errUpdatePartialState
		}
		*removal = updateTerminalRemoval{s.hold, s.cold, record}
		return updateTerminalFenceRemoved, nil
	}
}
