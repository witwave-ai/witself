//go:build linux

package localcell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"strings"
)

type updateLog struct {
	journalProgress
	journalUpdateEvidence
	nameFile   os.FileInfo
	directory  os.FileInfo
	length     int64
	digest     [sha256.Size]byte
	cleanup    *Interruption
	competing  bool
	tornOpener bool
}

// readUpdateLog observes the complete prefix and the cleanup mark. A holder
// must settle a visible prefix before relying on its durability after a cut.
func (c *Cell) readUpdateLog(ctx context.Context) (updateLog, error) {
	if err := ctx.Err(); err != nil {
		return updateLog{}, err
	}
	invalid := errors.New("invalid local cell journal")
	path := c.path("journal", "operations.jsonl")
	f, err := openRegular(ctx, path, invalid, invalid, errors.New("cannot read local cell journal"))
	if errors.Is(err, os.ErrNotExist) {
		log := updateLog{journalProgress: journalProgress{absent: true}}
		err := c.observeUpdateLogCleanup(ctx, &log)
		dir, dirErr := os.Lstat(c.path("journal"))
		if err == nil && !errors.Is(dirErr, os.ErrNotExist) && (dirErr != nil || !dir.IsDir()) {
			err = errUpdatePartialState
		}
		if _, statErr := os.Lstat(path); err == nil && !errors.Is(statErr, os.ErrNotExist) {
			err = errUpdatePartialState
		}
		return log, err
	}
	if err != nil {
		return updateLog{}, err
	}
	defer func() { _ = f.Close() }()
	return c.observeUpdateLog(ctx, f)
}

func (c *Cell) observeUpdateLog(ctx context.Context, f *os.File) (updateLog, error) {
	var log updateLog
	info, err := f.Stat()
	if err != nil {
		return log, errUpdatePartialState
	}
	log.directory, err = os.Lstat(c.path("journal"))
	if err != nil || !log.directory.IsDir() {
		return log, errUpdatePartialState
	}
	log.length = info.Size()
	body := io.NewSectionReader(f, 0, log.length)
	log.prefix = sha256.New()
	log.ctx = ctx
	log.journalProgress, err = parseJournalFile(body, &log.journalUpdateEvidence)
	log.ctx = nil
	if ctx.Err() != nil {
		return log, ctx.Err()
	}
	if err != nil {
		return log, err
	}
	log.readFile = info
	copy(log.digest[:], log.prefix.Sum(nil))
	log.tornOpener = log.tornTail && log.pending == nil
	if log.length != log.durableBytes+int64(len(log.tail))+log.padding {
		return log, errUpdatePartialState
	}
	if err := c.observeUpdateLogCleanup(ctx, &log); err != nil {
		return log, err
	}
	log.nameFile, err = os.Lstat(f.Name())
	if err != nil || !sameUpdateLogFile(info, log.nameFile) || !c.sameUpdateLogDirectory(log.directory) {
		return log, errUpdatePartialState
	}
	return log, nil
}

func (c *Cell) observeUpdateLogCleanup(ctx context.Context, log *updateLog) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanup, err := c.cleanupInterruption(ctx)
	if err != nil {
		return err
	}
	log.cleanup = cleanup
	log.competing = cleanup != nil || log.pending != nil && log.pending.Operation != "update"
	if cleanup != nil {
		if log.pending == nil {
			log.pending, log.cleanupOnly = cleanup, true
		} else if log.pending.Operation != cleanup.Operation {
			return errors.New("mismatched local cell journal operation")
		}
	}
	return ctx.Err()
}

func sameUpdateLogFile(first, second os.FileInfo) bool {
	return first != nil && second != nil && second.Mode().IsRegular() &&
		os.SameFile(first, second) && first.Size() == second.Size() && first.ModTime().Equal(second.ModTime())
}

func (c *Cell) sameUpdateLogDirectory(expected os.FileInfo) bool {
	info, err := os.Lstat(c.path("journal"))
	return err == nil && info.IsDir() && os.SameFile(expected, info)
}

// The caller authenticates the exact proposed line against the protected
// event or terminal settlement evidence.
type updateLogSuffix struct {
	operationID string
	line        string
}

// updateSettled attests the terminal settlement of one operation. The step
// that settles will be its only maker.
type updateSettled struct{ operationID string }

// The caller supplies this after terminal settlement and durable fence
// removal under the same uninterrupted hold.
type updateLogClosure struct {
	hold    *UpdateHold
	settled updateSettled
}

const errUpdateLogTornOpener fixedCause = "torn local cell journal opener requires whole-cell repair"

func (c *Cell) settleUpdateLog(ctx context.Context, hold *UpdateHold, seen updateLog, suffix updateLogSuffix) (updateLog, error) {
	if seen.tornOpener {
		return updateLog{}, errUpdateLogTornOpener
	}
	if seen.competing || seen.absent {
		return updateLog{}, errUpdatePartialState
	}
	if seen.tornTail {
		entry, id, updateWire := decodeJournalUpdate([]byte(suffix.line))
		if seen.pending == nil || seen.pending.Operation != "update" || seen.updateID != suffix.operationID ||
			strings.IndexByte(suffix.line, '\n') != len(suffix.line)-1 || len(suffix.line) > 64*1024 ||
			!strings.HasPrefix(suffix.line, seen.tail) || !updateWire || entry.Operation != "update" || id != "" ||
			entry.At.IsZero() || !validUpdateJournalStep("update", entry.Step) ||
			entry.State != "started" && entry.State != "done" && entry.State != "failed" {
			return updateLog{}, errUpdatePartialState
		}
	}
	return c.changeUpdateLog(ctx, hold, seen, "", "")
}

func (c *Cell) closeUpdateLog(ctx context.Context, hold *UpdateHold, seen updateLog, proof updateLogClosure) (updateLog, error) {
	if proof.hold == nil || proof.hold != hold || proof.settled.operationID == "" {
		return updateLog{}, errUpdatePartialState
	}
	return c.changeUpdateLog(ctx, hold, seen, proof.settled.operationID, "")
}

func (c *Cell) changeUpdateLog(ctx context.Context, hold *UpdateHold, seen updateLog, endID, appendLine string) (updateLog, error) {
	if hold == nil || hold.root != c.cfg.Root {
		return updateLog{}, errUpdatePartialState
	}
	hold.mu.Lock()
	defer hold.mu.Unlock()
	if hold.failure == nil {
		hold.failure = hold.check(ctx, hold.root)
	}
	if hold.failure != nil {
		return updateLog{}, hold.failure
	}
	f, err := openRegularWriter(ctx, c.path("journal", "operations.jsonl"), os.O_RDWR|os.O_APPEND, 0, errUpdatePartialState, errUpdatePartialState)
	if err != nil {
		return updateLog{}, err
	}
	defer func() { _ = f.Close() }()
	current, err := c.observeUpdateLog(ctx, f)
	if err != nil {
		return updateLog{}, err
	}
	if current.competing || !os.SameFile(seen.nameFile, current.readFile) || !os.SameFile(seen.directory, current.directory) ||
		seen.length != current.length || seen.digest != current.digest || seen.tail != current.tail {
		return updateLog{}, errUpdatePartialState
	}
	if hold.failure = hold.check(ctx, hold.root); hold.failure != nil {
		return updateLog{}, hold.failure
	}
	if named, err := os.Lstat(f.Name()); err != nil ||
		!sameUpdateLogFile(current.nameFile, named) || !c.sameUpdateLogDirectory(current.directory) {
		return updateLog{}, errUpdatePartialState
	}
	if endID != "" {
		data, err := c.writeUpdateJournalEnd(f, current.journalProgress, endID)
		if err != nil {
			return updateLog{}, err
		}
		_, _ = current.prefix.Write(data)
	} else if appendLine != "" {
		if current.tornTail || current.pending == nil || current.pending.Operation != "update" {
			return updateLog{}, errUpdatePartialState
		}
		if err := writeUpdateJournalBytes(f, []byte(appendLine)); err != nil {
			return updateLog{}, err
		}
		_, _ = current.prefix.Write([]byte(appendLine))
	} else if current.tornTail {
		if err := f.Truncate(current.durableBytes); err != nil {
			return updateLog{}, errUpdatePartialState
		}
	}
	if syncFile(f) != nil || syncUpdateJournalDirectory(c.path("journal")) != nil {
		return updateLog{}, errUpdatePartialState
	}
	after, err := c.observeUpdateLog(ctx, f)
	if err != nil {
		return updateLog{}, err
	}
	if !os.SameFile(current.directory, after.directory) || after.competing || after.tornTail ||
		!bytes.Equal(after.digest[:], current.prefix.Sum(nil)) {
		return updateLog{}, errUpdatePartialState
	}
	if hold.failure = hold.check(ctx, hold.root); hold.failure != nil {
		return updateLog{}, hold.failure
	}
	return after, nil
}
