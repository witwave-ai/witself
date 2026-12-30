//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

var (
	removeUpdateReap       = os.Remove
	syncUpdateReap         = syncDirectory
	beforeUpdateReapRemove func(string)
)

type updateReapFolder struct {
	name, member string
	dir, file    os.FileInfo
	opened       bool
}

type updateReapInventory struct {
	parent, counter os.FileInfo
	log             updateLog
	folders         []updateReapFolder
	pending         string
	pendingFile     os.FileInfo
}

func (s updateStore) readUpdateReapInventory(ctx context.Context) (view updateReapInventory, err error) {
	if !s.checkUpdateStore(ctx) {
		return view, errUpdateStoreScope
	}
	view.log, err = s.cell.readUpdateLog(ctx)
	if err != nil {
		return view, errUpdatePartialState
	}
	parent := s.cell.path("journal", "updates")
	view.parent, err = updateLockDirectory(parent)
	if errors.Is(err, os.ErrNotExist) {
		return view, nil
	}
	if err != nil {
		return view, errUpdateStoreRecord
	}
	names, err := os.ReadDir(parent)
	if err != nil {
		return view, errUpdateStoreRecord
	}
	raw, file, err := readUpdateStoreFile(ctx, filepath.Join(parent, "high-water.json"))
	var counter updateCounter
	if !errors.Is(err, os.ErrNotExist) {
		if err != nil || json.Unmarshal(raw, &counter) != nil || counter.Scope != s.scope || counter.Value < 1 {
			return view, errUpdateStoreRecord
		}
		canonical, _ := json.Marshal(counter)
		if !bytes.Equal(raw, canonical) {
			return view, errUpdateStoreRecord
		}
	}
	view.counter = file
	for _, entry := range names {
		name := entry.Name()
		if name == "high-water.json" && view.counter != nil {
			continue
		}
		dir := filepath.Join(parent, name)
		if updateCounterPendingName(name) {
			if view.pending != "" || !view.log.updateReapIdle() ||
				view.counter == nil && (len(names) != 1 || len(view.log.history) != 0 || !s.canInitializeUpdateJournalNames()) {
				return view, errUpdateStoreRecord
			}
			view.pendingFile, err = updateLockNamedFile(dir)
			if err != nil {
				return view, errUpdateStoreRecord
			}
			view.pending = name
			continue
		}
		folder := updateReapFolder{name: name}
		folder.dir, err = updateLockDirectory(dir)
		if err != nil {
			return view, errUpdateStoreRecord
		}
		_, folder.opened = view.log.history[name]
		if !folder.opened && (!view.log.updateReapIdle() || counter.Value < 2 ||
			!s.readUpdateReapFolder(ctx, dir, counter.Value, &folder)) {
			return view, errUpdateStoreRecord
		}
		view.folders = append(view.folders, folder)
	}
	if !s.checkUpdateStore(ctx) || !sameUpdateReapDir(parent, view.parent) {
		return view, errUpdateStoreRecord
	}
	return view, nil
}

func updateCounterPendingName(name string) bool {
	// The Linux shared writer's os.CreateTemp suffix is a decimal uint32.
	suffix, ok := strings.CutPrefix(name, ".pending-")
	number, err := strconv.ParseUint(suffix, 10, 32)
	return ok && err == nil && suffix == strconv.FormatUint(number, 10)
}

func (log updateLog) updateReapIdle() bool {
	return log.pending == nil && !log.competing && !log.tornOpener
}

func (s updateStore) readUpdateReapFolder(ctx context.Context, dir string, counter int, folder *updateReapFolder) bool {
	// An unopened name must be one spendUpdateGeneration could have issued.
	suffix, ok := strings.CutPrefix(folder.name, "update_")
	if !ok || len(suffix) != 16 || strings.Trim(suffix, "abcdefghijklmnopqrstuvwxyz234567") != "" {
		return false
	}
	names, err := os.ReadDir(dir)
	if err != nil || len(names) > 1 || !sameUpdateReapDir(dir, folder.dir) {
		return false
	}
	if len(names) == 0 {
		return true
	}
	folder.member = names[0].Name()
	if folder.member != "preparation.json" && !privateTempName(folder.member) {
		return false
	}
	raw, file, err := readUpdateStoreFile(ctx, filepath.Join(dir, folder.member))
	if err != nil || !sameUpdateReapDir(dir, folder.dir) {
		return false
	}
	folder.file = file
	if folder.member != "preparation.json" {
		return true
	}
	var p updatePreparation
	if json.Unmarshal(raw, &p) != nil || p.OperationID != folder.name || p.Initial.Counter > counter || p.Owner.Evidence() != s.owner {
		return false
	}
	canonical, err := s.updatePreparationBytes(p)
	return err == nil && bytes.Equal(raw, canonical)
}

func sameUpdateReapDir(path string, want os.FileInfo) bool {
	info, err := updateLockDirectory(path)
	return err == nil && os.SameFile(want, info)
}

// reapUpdatePreparations clears the reaping prerequisite for the next spend.
func (s updateStore) reapUpdatePreparations(ctx context.Context) error {
	view, err := s.readUpdateReapInventory(ctx)
	if err != nil || !view.log.updateReapIdle() {
		return errUpdateStoreRecord
	}
	if view.counter == nil && view.pending == "" && !s.canInitializeUpdateCounter(ctx, 0) {
		return errUpdateHistoryMissing
	}
	if !view.log.absent { // A visible end line must survive a cut before the next spend.
		if _, err := s.cell.settleUpdateLog(ctx, s.hold, view.log, updateLogSuffix{}, &s); err != nil {
			return errUpdatePartialState
		}
	}
	parent := s.cell.path("journal", "updates")
	synced := false
	if view.pending != "" {
		if !s.removeUpdateCounterPending(ctx, view, parent) {
			return errUpdateStoreRecord
		}
		synced = true
	}
	for _, folder := range view.folders {
		if folder.opened {
			continue
		}
		dir := filepath.Join(parent, folder.name)
		if folder.member != "" && !s.removeUpdateReapMember(ctx, view, folder, filepath.Join(dir, folder.member)) {
			return errUpdateStoreRecord
		}
		dirSynced := s.syncUpdateReapDirectory(ctx, dir, folder.dir)
		folder.member, folder.file = "", nil
		if !dirSynced || !s.removeUpdateReapMember(ctx, view, folder, dir) ||
			!s.syncUpdateReapDirectory(ctx, parent, view.parent) {
			return errUpdateStoreRecord
		}
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			return errUpdateStoreRecord
		}
		synced = true
	}
	if !synced && view.parent != nil && !s.syncUpdateReapDirectory(ctx, parent, view.parent) {
		return errUpdateStoreRecord
	}
	after, err := s.readUpdateReapInventory(ctx)
	if err != nil || after.pending != "" || !view.sameUpdateReapInventory(after) {
		return errUpdateStoreRecord
	}
	for _, folder := range after.folders {
		if !folder.opened {
			return errUpdateStoreRecord
		}
	}
	return nil
}

func (s updateStore) syncUpdateReapDirectory(ctx context.Context, path string, want os.FileInfo) bool {
	return s.checkUpdateStore(ctx) && sameUpdateReapDir(path, want) && syncUpdateReap(path) == nil
}

func (s updateStore) removeUpdateCounterPending(ctx context.Context, view updateReapInventory, parent string) bool {
	path := filepath.Join(parent, view.pending)
	if beforeUpdateReapRemove != nil {
		beforeUpdateReapRemove(path)
	}
	now, err := s.readUpdateReapInventory(ctx)
	if err != nil || !view.sameUpdateReapInventory(now) || view.pending != now.pending ||
		!sameUpdateReapDir(parent, view.parent) {
		return false
	}
	named, err := updateLockNamedFile(path)
	if err != nil || !sameUpdateLogFile(view.pendingFile, named) || removeUpdateReap(path) != nil ||
		!s.syncUpdateReapDirectory(ctx, parent, view.parent) {
		return false
	}
	_, err = os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func (view updateReapInventory) sameUpdateReapInventory(now updateReapInventory) bool {
	return now.log.updateReapIdle() && view.log.absent == now.log.absent && view.log.digest == now.log.digest &&
		(view.log.absent || sameUpdateLogFile(view.log.nameFile, now.log.nameFile) && os.SameFile(view.log.directory, now.log.directory)) &&
		(view.parent == nil && now.parent == nil || now.parent != nil && os.SameFile(view.parent, now.parent)) &&
		(view.counter == nil && now.counter == nil || sameUpdateLogFile(view.counter, now.counter))
}

func (s updateStore) removeUpdateReapMember(ctx context.Context, view updateReapInventory, want updateReapFolder, path string) bool {
	if beforeUpdateReapRemove != nil {
		beforeUpdateReapRemove(path)
	}
	now, err := s.readUpdateReapInventory(ctx)
	if err != nil || !view.sameUpdateReapInventory(now) {
		return false
	}
	for _, got := range now.folders {
		if got.name != want.name || got.opened || got.member != want.member {
			continue
		}
		parent := s.cell.path("journal", "updates")
		if !sameUpdateReapDir(parent, view.parent) ||
			!sameUpdateReapDir(filepath.Join(parent, want.name), want.dir) || !os.SameFile(want.dir, got.dir) {
			return false
		}
		if want.file != nil {
			named, err := updateLockNamedFile(path)
			return err == nil && sameUpdateLogFile(want.file, got.file) && sameUpdateLogFile(want.file, named) && removeUpdateReap(path) == nil
		}
		return removeUpdateReap(path) == nil
	}
	return false
}
