//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

var (
	removeUpdateReap       = os.Remove
	syncUpdateReap         = syncDirectory
	beforeUpdateReapRemove func(string)
)

type updateReapFolder struct {
	name    string
	dir     os.FileInfo
	members []updateReapMember
	opened  bool
}

type updateReapMember struct {
	name string
	file os.FileInfo
}

type updateReapInventory struct {
	parent, counter, tickets os.FileInfo
	reference                updateReferenceRecord
	log                      updateLog
	folders                  []updateReapFolder
	pending                  string
	pendingFile              os.FileInfo
	historyMissing           bool
}

const updateHistoryLimit = 65_536

func readUpdateHistoryNames(ctx context.Context, dir string, want os.FileInfo) ([]string, error) {
	f, err := os.Open(dir + "/.")
	if err != nil {
		return nil, errUpdateStoreRecord
	}
	defer func() { _ = f.Close() }()
	if opened, err := f.Stat(); err != nil || !os.SameFile(want, opened) {
		return nil, errUpdateStoreRecord
	}
	var names []string
	for ctx.Err() == nil {
		page, err := f.Readdirnames(256)
		if len(names)+len(page) > updateHistoryLimit || err != nil && !errors.Is(err, io.EOF) {
			return nil, errUpdateStoreRecord
		}
		names = append(names, page...)
		if errors.Is(err, io.EOF) && sameUpdateReapDir(dir, want) {
			slices.Sort(names)
			return names, nil
		}
		if err != nil {
			break
		}
	}
	return nil, errUpdateStoreRecord
}

func (s updateStore) readUpdateReapInventory(ctx context.Context) (view updateReapInventory, err error) {
	if s.heldByStartingHost() {
		return view, errUpdateStartingHost
	}
	if !s.checkReadUpdateStore(ctx) {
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
	names, err := readUpdateHistoryNames(ctx, parent, view.parent)
	if err != nil {
		return view, errUpdateStoreRecord
	}
	if view.log.absent {
		for _, name := range names {
			if updateReapFolderName(name) {
				if _, err := updateLockDirectory(filepath.Join(parent, name)); err == nil {
					view.historyMissing = true
					break
				}
			}
		}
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
	view.historyMissing = view.historyMissing || view.log.absent && counter.Value > 1
	for _, name := range names {
		if name == "high-water.json" && view.counter != nil {
			continue
		}
		if name == updateReferenceName && view.counter != nil {
			var found bool
			view.reference, found, err = s.readUpdateReference(ctx)
			if err != nil || !found || view.reference.Generation > counter.Value {
				return view, errUpdateStoreRecord
			}
			continue
		}
		dir := filepath.Join(parent, name)
		if name == "tickets" {
			view.tickets, err = updateLockDirectory(dir)
			if err != nil {
				return view, errUpdateStoreRecord
			}
			continue
		}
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
	if _, err := s.readUpdateStageMembers(ctx, parent, names); err != nil ||
		!s.checkReadUpdateStore(ctx) || !sameUpdateReapDir(parent, view.parent) ||
		view.tickets != nil && !sameUpdateReapDir(filepath.Join(parent, "tickets"), view.tickets) {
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

func updateReapFolderName(name string) bool {
	// An unopened name must be one spendUpdateGeneration could have issued.
	suffix, ok := strings.CutPrefix(name, "update_")
	return ok && len(suffix) == 16 && strings.Trim(suffix, "abcdefghijklmnopqrstuvwxyz234567") == ""
}

func (s updateStore) readUpdateReapFolder(ctx context.Context, dir string, counter int, folder *updateReapFolder) bool {
	if !updateReapFolderName(folder.name) {
		return false
	}
	names, err := os.ReadDir(dir)
	if err != nil || len(names) > len(updatePreparationNames) || !sameUpdateReapDir(dir, folder.dir) {
		return false
	}
	// ReadDir sorts the final names in publication order, after any temporary.
	var pending string
	if len(names) > 0 && updateCounterPendingName(names[0].Name()) {
		pending, names = names[0].Name(), names[1:]
	}
	var records [len(updatePreparationNames)][]byte
	for i, entry := range names {
		name := entry.Name()
		if name != updatePreparationNames[i] {
			return false
		}
		raw, file, err := readUpdateStoreFile(ctx, filepath.Join(dir, name))
		if err != nil || len(raw) == 0 {
			return false
		}
		records[i] = raw
		folder.members = append(folder.members, updateReapMember{name, file})
	}
	var plan updatePlan
	operationDigest := updatePlanOperationDigest(s.scope, folder.name)
	if len(names) >= 2 {
		plan, err = decodeUpdatePlan(records[1], records[0])
		if err != nil || plan.OperationDigest != operationDigest {
			return false
		}
	}
	validPreparation := func(raw []byte) bool {
		p, err := s.decodeUpdatePreparation(raw)
		return err == nil && p.OperationID == folder.name && p.Initial.Counter <= counter && p.Owner.Evidence() == s.owner &&
			p.BindingPlan == update.Digest(records[1]) && plan.matchesUpdatePreparation(p)
	}
	if len(names) == 3 && !validPreparation(records[2]) {
		return false
	}
	if pending != "" {
		raw, file, err := readUpdateStoreFileLimited(ctx, filepath.Join(dir, pending), updateStoreRecordLimit(updatePreparationNames[len(names)]))
		if err != nil {
			return false
		}
		raw = bytes.TrimRight(raw, "\x00")
		switch len(names) {
		case 1:
			prefix := []byte(`{"version":` + strconv.Itoa(updatePlanVersion) + `,"journal_digest":"` + update.Digest(records[0]) +
				`","operation_digest":"` + operationDigest + `",`)
			pendingPlan, err := decodeUpdatePlan(raw, records[0])
			if (err != nil || pendingPlan.OperationDigest != operationDigest) && !updateReapPendingPrefix(raw, prefix) {
				return false
			}
		case 2:
			scope, _ := json.Marshal(s.scope)
			prefix := []byte(`{"Initial":{"Scope":` + string(scope) + `,`)
			if !validPreparation(raw) && (!updateReapPendingPrefix(raw, prefix) ||
				!updateReapPendingCounter(raw, counter) ||
				!updateReapPendingOwner(raw, s.owner) ||
				!updateReapPendingString(raw, "OperationID", folder.name) ||
				!updateReapPendingString(raw, "BindingPlan", update.Digest(records[1]))) {
				return false
			}
		}
		folder.members = append(folder.members, updateReapMember{pending, file})
	}
	return sameUpdateReapDir(dir, folder.dir)
}

func updateReapPendingPrefix(raw, prefix []byte) bool {
	var doc json.RawMessage
	return bytes.HasPrefix(prefix, raw) || bytes.HasPrefix(raw, prefix) &&
		errors.Is(json.NewDecoder(bytes.NewReader(raw)).Decode(&doc), io.ErrUnexpectedEOF)
}

func updateReapPendingString(raw []byte, name, value string) bool {
	_, after, found := bytes.Cut(raw, []byte(`,"`+name+`":`))
	want := []byte(`"` + value + `",`)
	return !found || bytes.HasPrefix(after, want) || bytes.HasPrefix(want, after)
}

func updateReapPendingCounter(raw []byte, counter int) bool {
	_, after, _ := bytes.Cut(raw, []byte(`,"Counter":`))
	var value json.RawMessage
	decoder := json.NewDecoder(bytes.NewReader(after))
	err := decoder.Decode(&value)
	// A number at the cut can still gain another digit.
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		err == nil && decoder.InputOffset() == int64(len(after)) {
		return true
	}
	if err != nil {
		return false
	}
	issued, err := strconv.Atoi(string(value))
	return err == nil && issued >= 2 && issued <= counter
}

func updateReapPendingOwner(raw []byte, want update.OwnerEvidence) bool {
	_, after, found := bytes.Cut(raw, []byte(`,"Owner":`))
	if !found {
		return true
	}
	var owner update.StableOwner
	err := json.NewDecoder(bytes.NewReader(after)).Decode(&owner)
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || err == nil && owner.Evidence() == want
}

func sameUpdateReapDir(path string, want os.FileInfo) bool {
	info, err := updateLockDirectory(path)
	return err == nil && os.SameFile(want, info)
}

// reapUpdatePreparations clears the reaping prerequisite for the next spend.
func (s updateStore) reapUpdatePreparations(ctx context.Context) error {
	if s.heldByStartingHost() {
		return errUpdateStartingHost
	}
	if !s.checkUpdateStore(ctx) {
		return errUpdateStoreRecord
	}
	view, err := s.readUpdateReapInventory(ctx)
	if view.historyMissing {
		return errUpdateHistoryMissing
	}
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
		if len(folder.members) == 0 && !s.syncUpdateReapDirectory(ctx, dir, folder.dir) {
			return errUpdateStoreRecord
		}
		for len(folder.members) > 0 {
			last := len(folder.members) - 1
			if !s.removeUpdateReapMember(ctx, view, folder, filepath.Join(dir, folder.members[last].name)) {
				return errUpdateStoreRecord
			}
			folder.members = folder.members[:last]
		}
		if !s.removeUpdateReapMember(ctx, view, folder, dir) {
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
	return sameUpdateReapDir(path, want) && s.checkUpdateStore(ctx) && syncUpdateReap(path) == nil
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
	if err != nil || !sameUpdateLogFile(view.pendingFile, named) || !s.checkUpdateStore(ctx) || ctx.Err() != nil {
		return false
	}
	ctx = updateOperation(ctx)
	if removeUpdateReap(path) != nil || !s.syncUpdateReapDirectory(ctx, parent, view.parent) {
		return false
	}
	_, err = os.Lstat(path)
	return errors.Is(err, os.ErrNotExist)
}

func (view updateReapInventory) sameUpdateReapInventory(now updateReapInventory) bool {
	return now.log.updateReapIdle() && view.historyMissing == now.historyMissing &&
		view.log.absent == now.log.absent && view.log.digest == now.log.digest && view.reference == now.reference &&
		(view.log.absent || sameUpdateLogFile(view.log.nameFile, now.log.nameFile) && os.SameFile(view.log.directory, now.log.directory)) &&
		(view.parent == nil && now.parent == nil || now.parent != nil && os.SameFile(view.parent, now.parent)) &&
		(view.tickets == nil && now.tickets == nil || view.tickets != nil && now.tickets != nil && os.SameFile(view.tickets, now.tickets)) &&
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
		if got.name != want.name || got.opened || len(got.members) != len(want.members) {
			continue
		}
		parent := s.cell.path("journal", "updates")
		if !sameUpdateReapDir(parent, view.parent) ||
			!sameUpdateReapDir(filepath.Join(parent, want.name), want.dir) || !os.SameFile(want.dir, got.dir) {
			return false
		}
		for i, member := range want.members {
			named, err := updateLockNamedFile(filepath.Join(parent, want.name, member.name))
			if got.members[i].name != member.name || err != nil || !sameUpdateLogFile(member.file, got.members[i].file) ||
				!sameUpdateLogFile(member.file, named) {
				return false
			}
		}
		if !s.checkUpdateStore(ctx) || ctx.Err() != nil {
			return false
		}
		ctx = updateOperation(ctx)
		dir, info := filepath.Dir(path), want.dir
		if dir == parent {
			info = view.parent
		}
		if removeUpdateReap(path) != nil || !s.syncUpdateReapDirectory(ctx, dir, info) {
			return false
		}
		_, err := os.Lstat(path)
		return errors.Is(err, os.ErrNotExist)
	}
	return false
}
