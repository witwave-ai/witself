//go:build linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"golang.org/x/sys/unix"
)

const (
	updatePermitLimit         = 64
	updateRecoveryPermitLimit = 256
	updatePermitRecordMax     = 4096
)

// The PostgreSQL role vocabulary is shared by permit validation and launch.
const updatePGPermitRoles = "postmaster recovery"

func updatePGPermitRole(recovering bool) string {
	postmaster, recovery, _ := strings.Cut(updatePGPermitRoles, " ")
	if recovering {
		return recovery
	}
	return postmaster
}

func isUpdatePGPermitRole(role string) bool {
	return role == updatePGPermitRole(false) || role == updatePGPermitRole(true)
}

type updatePermitScope struct {
	Installation, Operation string
	Generation              int
	Candidate               string
}

type updatePermitIntent struct {
	Scope                                                            updatePermitScope
	Role, Program, ProgramDigest, Endpoint, Boot, Namespace, Attempt string
	Number                                                           int    `json:",omitempty"`
	ParentPID                                                        int    `json:",omitempty"`
	ParentIdentity                                                   string `json:",omitempty"`
}

type updatePermitBinding struct {
	Intent   string
	PID      int
	Identity string
}

type updatePermitPermission struct{ Binding string }

type updatePermitState uint8

const (
	updatePermitInvalid updatePermitState = iota
	updatePermitNone
	updatePermitIntentOnly
	updatePermitBound
	updatePermitPermitted
)

type updatePermitObservation struct {
	State            updatePermitState
	Intent           updatePermitIntent
	Binding          updatePermitBinding
	PermissionDigest string
	temporary        string
}

func decodeUpdatePermit(raw []byte, record any) bool {
	if json.Unmarshal(raw, record) != nil {
		return false
	}
	canonical, err := json.Marshal(record)
	return err == nil && bytes.Equal(raw, canonical)
}

func validUpdatePermitAttempt(name string) bool {
	return update.ValidAttemptIdentifier(name)
}

func validUpdatePermitPath(path string) bool {
	return len(path) <= 1024 && path != "." && fs.ValidPath(path) && !strings.ContainsAny(path, "\\:\x00")
}

func validUpdatePermitNamespace(namespace string) bool {
	text, prefix := strings.CutPrefix(namespace, "pid:[")
	text, suffix := strings.CutSuffix(text, "]")
	inode, err := strconv.ParseUint(text, 10, 64)
	return prefix && suffix && err == nil && inode != 0 && strconv.FormatUint(inode, 10) == text
}

func classifyUpdatePermit(scope updatePermitScope, attempt string, raw [3][]byte) (seen updatePermitObservation) {
	if !validUpdateOperationID(scope.Operation) || !validUpdatePermitAttempt(attempt) ||
		max(len(raw[0]), len(raw[1]), len(raw[2])) > updatePermitRecordMax {
		return seen
	}
	if raw[0] == nil && raw[1] == nil && raw[2] == nil {
		return updatePermitObservation{State: updatePermitNone}
	}
	i := &seen.Intent
	if !decodeUpdatePermit(raw[0], i) || i.Scope.Operation != scope.Operation || i.Attempt != attempt ||
		scope != (updatePermitScope{Operation: scope.Operation}) && i.Scope != scope ||
		i.Scope.Generation < 2 || !updateTxnIDs(i.Scope.Installation, i.Scope.Candidate) ||
		!validUpdatePermitPath(i.Program) || !validUpdatePermitPath(i.Endpoint) || !validUpdateBarrierBoot(i.Boot) || !validUpdatePermitNamespace(i.Namespace) ||
		!slices.Contains(strings.Fields("helper migrator server worker "+updatePGPermitRoles), i.Role) ||
		len(i.ProgramDigest) != 64 || strings.Trim(i.ProgramDigest, "0123456789abcdef") != "" {
		return updatePermitObservation{}
	}
	switch i.Role {
	case updatePGPermitRole(false):
		if i.Number != 1 {
			return updatePermitObservation{}
		}
	case updatePGPermitRole(true):
		if i.Number < 2 {
			return updatePermitObservation{}
		}
	default:
		if i.Number != 0 {
			return updatePermitObservation{}
		}
	}
	if i.ParentPID != 0 || i.ParentIdentity != "" {
		if _, ok := update.PreparationWitnessFromLinuxLease(i.Boot, i.ParentIdentity, i.ParentPID); !ok {
			return updatePermitObservation{}
		}
	}
	if raw[1] == nil && raw[2] == nil {
		seen.State = updatePermitIntentOnly
		return seen
	}
	b := &seen.Binding
	decoded := decodeUpdatePermit(raw[1], b)
	if _, ok := update.PreparationWitnessFromLinuxLease(i.Boot, b.Identity, b.PID); !ok || !decoded || b.Intent != updateProgressDigest(raw[0]) {
		return updatePermitObservation{}
	}
	if raw[2] == nil {
		seen.State = updatePermitBound
		return seen
	}
	var p updatePermitPermission
	if !decodeUpdatePermit(raw[2], &p) || p.Binding != updateProgressDigest(raw[1]) {
		return updatePermitObservation{}
	}
	seen.State, seen.PermissionDigest = updatePermitPermitted, updateProgressDigest(raw[2])
	return seen
}

func updatePermitDir(root, operation string) string {
	if !validUpdateOperationID(operation) {
		return ""
	}
	for _, name := range []string{".", "journal", "updates", operation} {
		root = filepath.Join(root, name)
		if privateDir(root, false) != nil {
			return ""
		}
	}
	return filepath.Join(root, "permits")
}

func updatePermitNames(dir string, limit int) ([]string, error) {
	if _, err := updateLockDirectory(dir); err != nil {
		return nil, err
	}
	f, err := os.Open(dir + "/.")
	if err != nil {
		return nil, errUpdateStoreRecord
	}
	defer func() { _ = f.Close() }()
	names, err := f.Readdirnames(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(names) > limit {
		return nil, errUpdateStoreRecord
	}
	return names, nil
}

var updatePermitFiles = [3]string{"intent.json", "bound.json", "permission.json"}

func observeUpdatePermit(ctx context.Context, dir string, scope updatePermitScope, attempt string, allowMissing bool) updatePermitObservation {
	if !validUpdatePermitAttempt(attempt) || ctx.Err() != nil {
		return updatePermitObservation{}
	}
	dir = filepath.Join(dir, attempt)
	names, err := updatePermitNames(dir, 4)
	if allowMissing && errors.Is(err, os.ErrNotExist) {
		return updatePermitObservation{State: updatePermitNone}
	}
	if err != nil {
		return updatePermitObservation{}
	}
	var records [3][]byte
	var temporary string
	for _, name := range names {
		data, err := readUpdateStoreBytes(ctx, filepath.Join(dir, name))
		switch index := slices.Index(updatePermitFiles[:], name); {
		case err != nil || len(data) > updatePermitRecordMax:
			return updatePermitObservation{}
		case index >= 0:
			records[index] = data
		case privateTempName(name) && temporary == "":
			temporary = name
		default:
			return updatePermitObservation{}
		}
	}
	if temporary != "" && records[2] != nil {
		return updatePermitObservation{}
	}
	seen := classifyUpdatePermit(scope, attempt, records)
	if seen.State == updatePermitNone {
		seen.temporary = temporary
	}
	return seen
}

// The helper supplies only the operation and attempt before reading its intent.
func readUpdatePermit(ctx context.Context, root string, scope updatePermitScope, attempt string) updatePermitObservation {
	dir := updatePermitDir(root, scope.Operation)
	if _, err := updateLockDirectory(dir); dir == "" || err != nil && !errors.Is(err, os.ErrNotExist) {
		return updatePermitObservation{}
	}
	return observeUpdatePermit(ctx, dir, scope, attempt, true)
}

func readUpdatePermits(ctx context.Context, root string, scope updatePermitScope) (map[string]updatePermitObservation, error) {
	dir := updatePermitDir(root, scope.Operation)
	if dir == "" || ctx.Err() != nil {
		return nil, errUpdateStoreRecord
	}
	names, err := updatePermitNames(dir, updatePermitLimit+updateRecoveryPermitLimit)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, errUpdateStoreRecord
	}
	seen := make(map[string]updatePermitObservation, len(names))
	for _, attempt := range names {
		seen[attempt] = observeUpdatePermit(ctx, dir, scope, attempt, false)
	}
	if _, exact := updatePermitNextNumber(seen); !exact || !updatePermitBudgetAllows(seen, "") {
		return nil, errUpdateStoreRecord
	}
	return seen, nil
}

func updatePermitNextNumber(permits map[string]updatePermitObservation) (int, bool) {
	var numbered [updatePermitLimit + updateRecoveryPermitLimit + 1]bool
	var count, highest int
	for _, permit := range permits {
		number := permit.Intent.Number
		if number == 0 {
			continue
		}
		if number < 1 || number >= len(numbered) || numbered[number] {
			return 0, false
		}
		numbered[number] = true
		count++
		highest = max(highest, number)
	}
	return count + 1, count == highest
}

func updatePermitBudgetAllows(permits map[string]updatePermitObservation, next string) bool {
	var run, recovery int
	for _, permit := range permits {
		switch permit.Intent.Role {
		case "":
		case updatePGPermitRole(true):
			recovery++
		default:
			run++
		}
	}
	switch next {
	case "":
	case updatePGPermitRole(true):
		recovery++
	default:
		run++
	}
	return run <= updatePermitLimit && recovery <= updateRecoveryPermitLimit
}

func (s updateStore) reapUpdatePermit(ctx context.Context, dir, attempt, temporary string) bool {
	fd, err := unix.Openat2(unix.AT_FDCWD, dir, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return false
	}
	parent := os.NewFile(uintptr(fd), dir)
	defer func() { _ = parent.Close() }()
	if temporary != "" {
		child, err := unix.Openat(fd, attempt, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return false
		}
		removed := updateProcessHolds(ctx, s) && unix.Unlinkat(child, temporary, 0) == nil
		_ = unix.Close(child)
		if !removed {
			return false
		}
	}
	return updateProcessHolds(ctx, s) && unix.Unlinkat(fd, attempt, unix.AT_REMOVEDIR) == nil &&
		updateProcessHolds(ctx, s) && syncFile(parent) == nil
}

func (s updateStore) beginUpdatePermit(ctx context.Context, intent updatePermitIntent) error {
	if intent.Role != updatePGPermitRole(true) && s.heldByStartingHost() {
		return errUpdateStartingHost
	}
	raw, _ := json.Marshal(intent)
	scope := intent.Scope
	dir := updatePermitDir(s.cell.cfg.Root, scope.Operation)
	if dir == "" || intent.ParentPID <= 0 || classifyUpdatePermit(scope, intent.Attempt, [3][]byte{raw}).State != updatePermitIntentOnly {
		return errUpdateStoreRecord
	}
	operation := filepath.Dir(dir)
	if !s.checkUpdatePermitScope(ctx, operation, scope) {
		return errUpdateStoreRecord
	}
	permits, err := readUpdatePermits(ctx, s.cell.cfg.Root, scope)
	if err != nil || !updatePermitBudgetAllows(permits, intent.Role) {
		return errUpdateStoreRecord
	}
	number, _ := updatePermitNextNumber(permits) // readUpdatePermits already proved the sequence.
	if isUpdatePGPermitRole(intent.Role) && intent.Number != number {
		return errUpdateStoreRecord
	}
	for _, seen := range permits {
		if seen.State == updatePermitInvalid {
			return errUpdateStoreRecord
		}
	}
	if !updateProcessHolds(ctx, s) || ctx.Err() != nil {
		return errUpdateStoreRecord
	}
	ctx = updateOperation(ctx)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return errUpdateStoreRecord
	}
	if privateDir(dir, false) != nil || !updateProcessHolds(ctx, s) || syncUpdateJournalDirectory(operation) != nil {
		return errUpdateStoreRecord
	}
	for attempt, seen := range permits {
		if seen.State == updatePermitNone && !s.reapUpdatePermit(ctx, dir, attempt, seen.temporary) {
			return errUpdateStoreRecord
		}
	}
	attemptDir := filepath.Join(dir, intent.Attempt)
	if privateDir(dir, false) != nil ||
		!updateProcessHolds(ctx, s) || os.Mkdir(attemptDir, 0o700) != nil ||
		!updateProcessHolds(ctx, s) || syncUpdateJournalDirectory(dir) != nil {
		return errUpdateStoreRecord
	}
	return s.ensureUpdateStoreRecord(ctx, filepath.Join(attemptDir, updatePermitFiles[0]), raw)
}

func (s updateStore) checkUpdatePermitScope(ctx context.Context, operation string, scope updatePermitScope) bool {
	prepared, err := readUpdateStoreBytes(ctx, filepath.Join(operation, "preparation.json"))
	p, decodeErr := s.decodeUpdatePreparation(prepared)
	return err == nil && decodeErr == nil && scope == (updatePermitScope{p.Initial.Scope.InstallationID, p.OperationID, p.Initial.Counter, p.Data})
}

func (s updateStore) writeUpdatePermit(ctx context.Context, intent updatePermitIntent, record any) (string, error) {
	scope, attempt := intent.Scope, intent.Attempt
	seen := readUpdatePermit(ctx, s.cell.cfg.Root, scope, attempt)
	first, _ := json.Marshal(intent)
	next, err := json.Marshal(record)
	slot, raw := 1, [3][]byte{first, next}
	if seen.State == updatePermitBound {
		raw[1], _ = json.Marshal(seen.Binding)
		slot, raw[2] = 2, next
	}
	if err != nil || seen.Intent != intent || classifyUpdatePermit(scope, attempt, raw).State != seen.State+1 ||
		seen.State != updatePermitIntentOnly && seen.State != updatePermitBound {
		return "", errUpdateStoreRecord
	}
	path := s.cell.path("journal", "updates", scope.Operation, "permits", attempt, updatePermitFiles[slot])
	if err := s.ensureUpdateStoreRecord(ctx, path, next); err != nil {
		return "", err
	}
	return updateProgressDigest(next), nil
}
