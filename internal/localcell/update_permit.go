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
	"strings"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const (
	updatePermitLimit     = 64
	updatePermitRecordMax = 4096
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
	Scope                                                 updatePermitScope
	Role, Program, ProgramDigest, Endpoint, Boot, Attempt string
	ParentPID                                             int    `json:",omitempty"`
	ParentIdentity                                        string `json:",omitempty"`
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
}

func decodeUpdatePermit(raw []byte, record any) bool {
	if json.Unmarshal(raw, record) != nil {
		return false
	}
	canonical, err := json.Marshal(record)
	return err == nil && bytes.Equal(raw, canonical)
}

func validUpdatePermitAttempt(name string) bool {
	suffix, ok := strings.CutPrefix(name, "attempt_")
	return ok && len(suffix) == 16 && strings.Trim(suffix, "abcdefghijklmnopqrstuvwxyz234567") == ""
}

func validUpdatePermitPath(path string) bool {
	return len(path) <= 1024 && path != "." && fs.ValidPath(path) && !strings.ContainsAny(path, "\\:\x00")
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
		!validUpdatePermitPath(i.Program) || !validUpdatePermitPath(i.Endpoint) || !validUpdateBarrierBoot(i.Boot) ||
		!slices.Contains(strings.Fields("helper migrator server worker "+updatePGPermitRoles), i.Role) ||
		len(i.ProgramDigest) != 64 || strings.Trim(i.ProgramDigest, "0123456789abcdef") != "" {
		return updatePermitObservation{}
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
	var temporary int
	for _, name := range names {
		data, err := readUpdateStoreBytes(ctx, filepath.Join(dir, name))
		switch index := slices.Index(updatePermitFiles[:], name); {
		case err != nil || len(data) > updatePermitRecordMax:
			return updatePermitObservation{}
		case index >= 0:
			records[index] = data
		case privateTempName(name):
			temporary++
		default:
			return updatePermitObservation{}
		}
	}
	if temporary > 1 || temporary != 0 && records[2] != nil {
		return updatePermitObservation{}
	}
	return classifyUpdatePermit(scope, attempt, records)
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
	names, err := updatePermitNames(dir, updatePermitLimit)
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
	return seen, nil
}

func (s updateStore) beginUpdatePermit(ctx context.Context, intent updatePermitIntent) error {
	raw, _ := json.Marshal(intent)
	scope := intent.Scope
	dir := updatePermitDir(s.cell.cfg.Root, scope.Operation)
	if dir == "" || intent.ParentPID <= 0 || classifyUpdatePermit(scope, intent.Attempt, [3][]byte{raw}).State != updatePermitIntentOnly {
		return errUpdateStoreRecord
	}
	operation := filepath.Dir(dir)
	if !s.checkUpdatePermitScope(ctx, operation, scope) || !s.checkUpdateStore(ctx) {
		return errUpdateStoreRecord
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return errUpdateStoreRecord
	}
	if privateDir(dir, false) != nil || !s.checkUpdateStore(ctx) || syncUpdateJournalDirectory(operation) != nil {
		return errUpdateStoreRecord
	}
	names, err := updatePermitNames(dir, updatePermitLimit)
	attemptDir := filepath.Join(dir, intent.Attempt)
	if err != nil || len(names) >= updatePermitLimit || !s.checkUpdateStore(ctx) || os.Mkdir(attemptDir, 0o700) != nil ||
		!s.checkUpdateStore(ctx) || syncUpdateJournalDirectory(dir) != nil {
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
