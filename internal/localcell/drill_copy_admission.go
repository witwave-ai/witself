package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path"
	"slices"
	"strings"
)

type drillCopyError struct {
	reason string
	cut    *leaseWaitCut
}

func (drillCopyError) Error() string { return "drill copy refused" }

func (e drillCopyError) Unwrap() error {
	if e.cut == nil {
		return nil
	}
	return e.cut
}

func drillCopyCancelled(err error) drillCopyError {
	cause := context.Canceled
	if errors.Is(err, context.DeadlineExceeded) {
		cause = context.DeadlineExceeded
	}
	return drillCopyError{reason: "cancelled", cut: &leaseWaitCut{cause: cause}}
}

func drillCopyContextResult(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return drillCopyCancelled(err)
	}
	return nil
}

func drillCopyFailure(ctx context.Context, err error, reason string) drillCopyError {
	switch cut := ctx.Err(); {
	case cut != nil:
		return drillCopyCancelled(cut)
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return drillCopyCancelled(err)
	case drillReserveReason(err, reason) == "storage_exhausted":
		reason = "storage_exhausted"
	}
	return drillCopyError{reason: reason}
}

type drillCopyState struct {
	recovery, drill, source, clone *os.Root
	held, recordFile               *os.File
	record                         drillRecord
	witness                        checkpointWitness
	inventory                      checkpointInventory
	planned                        map[string][]string
	livePorts, keptPorts           Ports
	op                             string
	allowance                      uint64
	budget                         *checkpointRetryBudget
	ops                            checkpointOperations
	stage                          func(string)
}

func (s *drillCopyState) close() error {
	var result error
	for _, handle := range []io.Closer{s.recordFile, s.clone, s.source, s.drill, s.held, s.recovery} {
		switch f := handle.(type) {
		case *os.File:
			if f != nil {
				result = errors.Join(result, f.Close())
			}
		case *os.Root:
			if f != nil {
				result = errors.Join(result, f.Close())
			}
		}
	}
	if result != nil {
		return drillCopyError{reason: "copy_io"}
	}
	return nil
}

// admitDrillCopy does the read-only preflight under the caller's operation lock.
func (c *Cell) admitDrillCopy(ctx context.Context, drillID, checkpointID, op string, allowance uint64) (*drillCopyState, error) {
	return c.admitDrillTree(ctx, drillID, checkpointID, op, allowance, false)
}

func (c *Cell) admitDrillTree(ctx context.Context, drillID, checkpointID, op string, allowance uint64, verified bool) (_ *drillCopyState, err error) {
	if !drillCopySupported {
		return nil, drillCopyError{reason: "unsupported_fs"}
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	if !drillValidID(drillID) || !drillValidCheckpointID(checkpointID) || !drillValidOperationID(op) || c.validateRecovery() != nil {
		return nil, drillCopyFailure(ctx, nil, "boundary_refused")
	}
	current, err := readManifest(ctx, c.cfg.Root)
	if err != nil {
		return nil, drillCopyFailure(ctx, err, "boundary_refused")
	}
	recovery, held, err := c.openDrillCopyRecovery()
	if err != nil {
		return nil, drillCopyFailure(ctx, err, "boundary_refused")
	}
	budget := &checkpointRetryBudget{limit: checkpointRetryFloor}
	ops := c.checkpointOps(ctx)
	s := &drillCopyState{recovery: recovery, held: held, budget: budget, ops: ops, op: op, allowance: allowance, stage: c.drillRootStage}
	defer func() {
		if err != nil {
			_ = s.close()
		}
	}()
	names, err := drillRootNames(recovery)
	if err != nil || !slices.Contains(names, drillID) {
		return nil, drillCopyFailure(ctx, err, "boundary_refused")
	}
	for _, name := range names {
		if name != checkpointID && strings.EqualFold(name, checkpointID) {
			return nil, drillCopyError{reason: "source_unverified"}
		}
		if name != drillID && (strings.EqualFold(name, drillID) || drillValidID(strings.ToLower(name))) {
			return nil, drillCopyError{reason: "drill_outstanding"}
		}
	}
	if !slices.Contains(names, checkpointID) {
		return nil, drillCopyFailure(ctx, nil, "boundary_refused")
	}
	if ops.beforeStep != nil {
		ops.beforeStep("copy_source", "")
	}
	source, err := drillReserveRoot(recovery, checkpointID)
	if err != nil {
		return nil, drillCopyFailure(ctx, err, "source_unverified")
	}
	s.source = source
	drill, err := drillReserveRoot(recovery, drillID)
	if err != nil {
		return nil, drillCopyFailure(ctx, err, "target_shape")
	}
	s.drill = drill
	s.recordFile, err = drillCopyOpenRetry(ctx, drill, drillRootRecordName, false, budget, ops)
	if err != nil || !drillCopySingleLink(s.recordFile) {
		return nil, drillCopyFailure(ctx, err, "record_unreadable")
	}
	record, err := drillReadHeldRecord(ctx, s.recordFile)
	if err != nil {
		return nil, err
	}
	if record.DrillID != drillID || record.Binding.InstallationID != current.InstallationID ||
		record.Binding.CheckpointID != checkpointID || record.OperationID != op {
		return nil, drillCopyError{reason: "record_binding"}
	}
	state := "reserved"
	if verified {
		state = "verified"
	}
	if record.State != state || record.Outcome != "" || record.CleanupDue {
		return nil, drillCopyError{reason: "record_state"}
	}
	names, err = drillRootNames(drill)
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{drillReserveAllowance, drillReserveClone, drillRootRecordName}) {
		return nil, drillCopyFailure(ctx, err, "target_exists")
	}
	clone, err := drillReserveRoot(drill, drillReserveClone)
	if err != nil {
		return nil, drillCopyFailure(ctx, err, "target_shape")
	}
	s.clone = clone
	read := drillCopyNamedReader(ctx, source, budget, ops)
	witness, inventory, err := verifyCheckpointDocumentsFrom(ctx, checkpointID, read)
	if err != nil || checkpointVerifyShape(inventory, witness, budget) != nil {
		return nil, drillCopyFailure(ctx, err, "source_unverified")
	}
	manifestEntry, found := slices.BinarySearchFunc(inventory.Entries, "manifest.json", func(entry checkpointInventoryEntry, name string) int {
		return strings.Compare(entry.Path, name)
	})
	if !found || inventory.Entries[manifestEntry].Type != "file" {
		return nil, drillCopyError{reason: "source_unverified"}
	}
	manifest, err := drillCopyReadManifest(ctx, read, inventory.Entries[manifestEntry], witness)
	if err != nil {
		return nil, err
	}
	if record.Binding != (drillBinding{InstallationID: witness.InstallationID, CheckpointID: witness.CheckpointID,
		InventorySHA256: witness.InventorySHA256, LayoutVersion: witness.LayoutVersion, PrincipalLayoutVersion: witness.PrincipalLayoutVersion,
		SchemaVersion: witness.SchemaVersion, PostgresMajor: witness.PostgresMajor}) {
		return nil, drillCopyError{reason: "record_binding"}
	}
	planned, err := drillCopyInventoryTree(inventory, manifest)
	if err != nil {
		return nil, err
	}
	if err := drillCopyCheckTree(ctx, source, planned, true); err != nil {
		return nil, drillCopyFailure(ctx, err, "source_unverified")
	}
	for _, entry := range inventory.Entries {
		if entry.Type != "file" {
			continue
		}
		if err := read(entry.Path, func(f *os.File) error {
			if err := drillCopyCheckFile(ctx, f, *entry.Size, false); err != nil {
				return drillCopyFailure(ctx, err, "source_unverified")
			}
			return drillCopyDigest(ctx, f, entry)
		}); err != nil {
			if refused, ok := err.(drillCopyError); ok {
				return nil, refused
			}
			return nil, drillCopyFailure(ctx, err, "source_unverified")
		}
	}
	if err := drillCopyCheckTree(ctx, clone, planned, false); err != nil {
		return nil, err
	}
	for _, entry := range inventory.Entries {
		if entry.Type == "file" {
			if err := drillCopyCheckAllocation(ctx, clone, entry.Path, *entry.Size, budget, ops); err != nil {
				return nil, err
			}
		}
	}
	slot, err := drillCopyOpenRetry(ctx, drill, drillReserveAllowance, false, budget, ops)
	if err != nil {
		return nil, drillCopyFailure(ctx, err, "target_shape")
	}
	if err := drillCopyCloseChecked(slot, drillCopyCheckFile(ctx, slot, int64(allowance), true)); err != nil {
		return nil, err
	}
	s.record, s.witness, s.inventory, s.planned = record, witness, inventory, planned
	s.livePorts, s.keptPorts = current.Ports, manifest.Ports
	if err := c.checkDrillCopyBindings(ctx, s); err != nil {
		return nil, err
	}
	return s, nil
}

func drillReadHeldRecord(ctx context.Context, f *os.File) (drillRecord, error) {
	reader := io.NewSectionReader(f, 0, drillMaxBytes+1)
	data, err := io.ReadAll(checkpointContextReader{ctx, reader})
	if err != nil || ctx.Err() != nil {
		return drillRecord{}, drillCopyFailure(ctx, err, "record_unreadable")
	}
	record, err := drillParseRecord(data)
	if err != nil {
		return drillRecord{}, drillCopyError{reason: "record_unreadable"}
	}
	return record, nil
}

func (c *Cell) openDrillCopyRecovery() (*os.Root, *os.File, error) {
	recovery, err := os.OpenRoot(c.recoveryDir() + drillRootHere)
	if err != nil {
		return nil, nil, drillCopyError{reason: "boundary_refused"}
	}
	held, err := recovery.Open(".")
	if err == nil && c.drillCopyRecoveryStill(held) {
		return recovery, held, nil
	}
	if held != nil {
		_ = held.Close()
	}
	_ = recovery.Close()
	return nil, nil, drillCopyError{reason: "boundary_refused"}
}

func (c *Cell) drillCopyRecoveryStill(held *os.File) bool {
	named, err := os.Lstat(c.recoveryDir())
	return drillReserveSame(held, named, err)
}

func (c *Cell) checkDrillCopyBindings(ctx context.Context, s *drillCopyState) error {
	if ctx.Err() != nil || !c.drillCopyRecoveryStill(s.held) {
		return drillCopyFailure(ctx, nil, "boundary_refused")
	}
	if !drillCopyRootStill(ctx, s.recovery, s.record.DrillID, s.drill) ||
		!drillCopyRootStill(ctx, s.recovery, s.record.Binding.CheckpointID, s.source) ||
		!drillCopyRootStill(ctx, s.drill, drillReserveClone, s.clone) {
		return drillCopyFailure(ctx, nil, "target_moved")
	}
	return drillCopyContextResult(ctx)
}

func drillCopyNamedReader(ctx context.Context, source *os.Root, budget *checkpointRetryBudget, ops checkpointOperations) checkpointNamedReader {
	ops.open = func(name string) (*os.File, error) { return drillCopyOpen(ctx, source, name, false) }
	return func(name string, consume func(*os.File) error) error {
		return checkpointVerifyRead(ctx, budget, ops, name, consume)
	}
}

func drillCopyOpenRetry(ctx context.Context, root *os.Root, name string, write bool, budget *checkpointRetryBudget, ops checkpointOperations, opened ...func(*os.File) error) (*os.File, error) {
	var file *os.File
	err := retryCheckpointStep(ctx, budget, ops, func() (err error) {
		file, err = drillCopyOpen(ctx, root, name, write)
		if err == nil && len(opened) != 0 && opened[0] != nil {
			err = opened[0](file)
			if err != nil {
				_ = file.Close()
				file = nil
			}
		}
		return err
	})
	if err != nil || ctx.Err() != nil {
		if file != nil {
			_ = file.Close()
		}
		return nil, drillCopyFailure(ctx, err, "copy_io")
	}
	return file, nil
}

func drillCopyReadManifest(ctx context.Context, read checkpointNamedReader, entry checkpointInventoryEntry, witness checkpointWitness) (Manifest, error) {
	var manifest Manifest
	consume := func(f *os.File) error {
		reader := checkpointContextReader{ctx, f}
		limited := &io.LimitedReader{R: reader, N: *entry.Size}
		hash := sha256.New()
		value, malformed, err := checkpointDecodeManifest(io.TeeReader(limited, hash))
		if err != nil {
			return err
		}
		manifest = value
		if malformed || limited.N != 0 || hex.EncodeToString(hash.Sum(nil)) != entry.SHA256 ||
			!checkpointManifestMatches(manifest, witness) {
			return drillCopyError{reason: "source_unverified"}
		}
		return drillCopyEOF(reader)
	}
	if err := read("manifest.json", consume); err != nil {
		return Manifest{}, drillCopyFailure(ctx, err, "source_unverified")
	}
	return manifest, drillCopyContextResult(ctx)
}

func drillCopyInventoryTree(inventory checkpointInventory, manifest Manifest) (map[string][]string, error) {
	if validatePrincipalLayout(&manifest) != nil {
		return nil, drillCopyError{reason: "source_unverified"}
	}
	required := map[string]bool{"pg": true, "run": true, "manifest.json": false}
	purposes := []credentialPurpose{credentialBootstrap}
	if manifest.PrincipalLayoutVersion != 0 {
		purposes = append(purposes, principalCredentialPurposes[:]...)
	}
	for _, purpose := range purposes {
		parts, err := credentialPathParts(purpose)
		if err != nil {
			return nil, drillCopyError{reason: "missing_custody"}
		}
		if len(parts) > 2 {
			required[path.Join(parts[:len(parts)-1]...)] = true
		}
		required[path.Join(parts...)] = false
	}
	planned := map[string][]string{".": nil}
	for _, entry := range inventory.Entries {
		name, dir := entry.Path, entry.Type == "dir"
		wantDir, requiredEntry := required[name]
		if requiredEntry {
			if dir != wantDir || (!dir && strings.HasPrefix(name, "run/") && *entry.Size == 0) {
				return nil, drillCopyError{reason: "missing_custody"}
			}
			delete(required, name)
		} else if !strings.HasPrefix(name, "pg/") || strings.HasPrefix(name, "pg/pg_tblspc/") ||
			(name == "pg/pg_tblspc" && !dir) || !checkpointNameSupported(name) {
			return nil, drillCopyError{reason: "source_unverified"}
		}
		parent := path.Dir(name)
		if _, ok := planned[parent]; !ok {
			return nil, drillCopyError{reason: "source_unverified"}
		}
		planned[parent] = append(planned[parent], path.Base(name))
		if dir {
			planned[name] = nil
		}
	}
	if _, pgMissing := required["pg"]; pgMissing {
		return nil, drillCopyError{reason: "source_unverified"}
	}
	if len(required) != 0 {
		return nil, drillCopyError{reason: "missing_custody"}
	}
	return planned, nil
}
func drillCopyCheckTree(ctx context.Context, root *os.Root, planned map[string][]string, controls bool) error {
	for name, expected := range planned {
		if err := drillCopyContextResult(ctx); err != nil {
			return err
		}
		dir := root
		if name == "." && controls {
			expected = append(slices.Clone(expected), checkpointWitnessName, checkpointInventoryName)
			slices.Sort(expected)
		}
		if name != "." {
			var err error
			dir, err = drillReserveRoot(root, name)
			if err != nil {
				return drillCopyFailure(ctx, err, "target_shape")
			}
		}
		names, err := drillRootNames(dir)
		if dir != root {
			err = errors.Join(err, dir.Close())
		}
		slices.Sort(names)
		if err != nil || !slices.Equal(names, expected) {
			return drillCopyFailure(ctx, err, "target_shape")
		}
	}
	return drillCopyContextResult(ctx)
}

func drillCopyCheckAllocation(ctx context.Context, root *os.Root, name string, size int64, budget *checkpointRetryBudget, ops checkpointOperations) error {
	f, err := drillCopyOpenRetry(ctx, root, name, false, budget, ops)
	if err != nil {
		return drillCopyFailure(ctx, err, "target_shape")
	}
	return drillCopyCloseChecked(f, drillCopyCheckFile(ctx, f, size, true))
}

func drillCopyCloseChecked(f *os.File, checked error) error {
	if err := f.Close(); checked == nil && err != nil {
		return drillCopyError{reason: "copy_io"}
	}
	return checked
}

func drillCopyEOF(reader io.Reader) error {
	var tail [1]byte
	n, err := reader.Read(tail[:])
	if n == 0 && err == io.EOF {
		return nil
	}
	if err != nil && err != io.EOF {
		return err
	}
	return io.ErrUnexpectedEOF
}

func drillCopyDigest(ctx context.Context, f *os.File, entry checkpointInventoryEntry) error {
	stream := checkpointContextReader{ctx, f}
	reader := io.LimitReader(stream, *entry.Size)
	digest, size, err := checkpointHash(reader)
	if err != nil || size != *entry.Size || drillCopyEOF(stream) != nil || hex.EncodeToString(digest[:]) != entry.SHA256 {
		return drillCopyFailure(ctx, err, "source_changed")
	}
	return drillCopyContextResult(ctx)
}

func drillCopyCheckFile(ctx context.Context, f *os.File, size int64, allocation bool) error {
	if err := ctx.Err(); err != nil {
		return drillCopyCancelled(err)
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return drillCopyError{reason: "target_shape"}
	}
	if allocation && !drillCopySingleLink(f) {
		return drillCopyError{reason: "target_alias"}
	}
	if allocation && drillPlatformVerify(f, uint64(size)) != nil {
		return drillCopyError{reason: "allocation_unproved"}
	}
	return drillCopyContextResult(ctx)
}

func drillCopyRootStill(ctx context.Context, parent *os.Root, name string, root *os.Root) bool {
	if ctx.Err() != nil {
		return false
	}
	named, err := drillPlatformOpen(parent, name, true)
	if err != nil {
		return false
	}
	info, err := root.Stat(".")
	matched := drillReserveSame(named, info, err)
	return named.Close() == nil && matched && ctx.Err() == nil
}
