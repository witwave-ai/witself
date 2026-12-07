package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"slices"
	"strings"
)

// admitDrillLaunchLocked transfers verified state only under the caller’s held source lock.
func (c *Cell) admitDrillLaunchLocked(stepCtx context.Context, lock *operationLock, drillID, checkpointID, op string, allowance uint64) (_ *drillCopyState, err error) {
	if !drillCopySupported {
		return nil, drillStartupError{reason: "unsupported_fs"}
	}
	if !c.drillSourceLockHeld(lock) {
		return nil, drillStartupError{reason: "lock_required"}
	}
	ctx := bindOperation(stepCtx)
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	if err := c.drillSourceIntent(ctx); err != nil {
		return nil, err
	}
	s, err := c.admitDrillTree(ctx, drillID, checkpointID, op, allowance, true)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = s.close()
		}
	}()
	if s.witness.Control.State != "shut down" {
		return nil, drillStartupRefusal(ctx, "source_not_cold")
	}
	if !drillSourcePortsValid(s.livePorts) || !drillSourcePortsValid(s.keptPorts) {
		return nil, drillStartupRefusal(ctx, "source_ports")
	}
	if err := c.verifyClone(ctx, s); err != nil {
		return nil, err
	}
	if err := c.drillSourceCold(ctx); err != nil {
		return nil, err
	}
	if err := drillReadStartup(ctx, s); err != nil {
		return nil, err
	}
	if err := c.checkCopyRecord(ctx, s); err != nil {
		if refusal, ok := err.(drillCopyError); ok && refusal.reason == "record_publish" {
			return nil, drillStartupRefusal(ctx, "record_binding")
		}
		return nil, err
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

func (c *Cell) drillSourceLockHeld(lock *operationLock) bool {
	if lock != nil {
		if len(lock.files) != 2 {
			return false
		}
		names := [2]string{c.path(".owner.lock"), c.path("run", "operation.lock")}
		for i, file := range lock.files {
			if file == nil || file.Name() != names[i] {
				return false
			}
		}
		return true
	}
	return false
}

// drillMaintenanceAdmission is the drill's ordinary maintenance admission.
// Its caller holds the source's operation lock for the whole startup admission.
func (c *Cell) drillMaintenanceAdmission(ctx context.Context) error {
	if err := c.maintenanceFenceAllows(ctx, 0); err != nil {
		return err
	}
	return nil
}

func (c *Cell) drillSourceIntent(ctx context.Context) error {
	if err := c.drillMaintenanceAdmission(ctx); err != nil {
		return drillStartupRefusal(ctx, "source_intent")
	}
	if err := privateDir(c.cfg.Root, false); err != nil {
		return drillStartupRefusal(ctx, "source_intent")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	root, err := os.ReadDir(c.cfg.Root)
	if err != nil {
		return drillStartupRefusal(ctx, "source_intent")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	present := false
	for _, entry := range root {
		if drillSourceNameMatches(entry.Name(), "service") {
			if entry.Name() != "service" || !entry.IsDir() {
				return drillStartupRefusal(ctx, "source_intent")
			}
			present = true
		}
	}
	if !present {
		return nil
	}
	if err := privateDir(c.path("service"), false); err != nil {
		return drillStartupRefusal(ctx, "source_intent")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	service, err := os.ReadDir(c.path("service"))
	if err != nil {
		return drillStartupRefusal(ctx, "source_intent")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	descriptor := false
	for _, entry := range service {
		if drillSourceNameMatches(entry.Name(), "transition.json") {
			return drillStartupRefusal(ctx, "source_intent")
		}
		if drillSourceNameMatches(entry.Name(), "descriptor.json") {
			if entry.Name() != "descriptor.json" || !entry.Type().IsRegular() {
				return drillStartupRefusal(ctx, "source_intent")
			}
			descriptor = true
		}
	}
	if !descriptor {
		return drillStartupRefusal(ctx, "source_intent")
	}
	d, err := c.serviceDescriptor(ctx)
	if err != nil || d.DesiredState != "stopped" {
		return drillStartupRefusal(ctx, "source_intent")
	}
	return drillCopyContextResult(ctx)
}

func drillSourceNameMatches(name, canonical string) bool {
	return strings.EqualFold(strings.TrimRight(name, " ."), canonical)
}

func drillSourcePortsValid(ports Ports) bool {
	if ports.Postgres <= 0 {
		return false
	}
	for _, port := range [...]int{ports.Postgres, ports.ServerAPI, ports.ServerHealth, ports.ServerMetrics, ports.WorkerHealth, ports.WorkerMetrics} {
		if port < 0 || port > 65535 {
			return false
		}
	}
	return true
}

func (c *Cell) drillSourceCold(ctx context.Context) error {
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if err := c.checkpointCold(ctx); err != nil {
		return drillStartupRefusal(ctx, "source_not_cold")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if err := c.validatePostgresDirectory(); err != nil {
		return drillStartupRefusal(ctx, "source_not_cold")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	entries, err := os.ReadDir(c.path("pg"))
	if err != nil {
		return drillStartupRefusal(ctx, "source_not_cold")
	}
	for _, entry := range entries {
		if drillSourceNameMatches(entry.Name(), "postmaster.pid") {
			return drillStartupRefusal(ctx, "source_not_cold")
		}
	}
	return drillCopyContextResult(ctx)
}

func drillReadStartup(ctx context.Context, s *drillCopyState) error {
	names := s.planned["pg"]
	for _, name := range names {
		if reason := drillStartupLeaf(name); reason != "" {
			return drillStartupRefusal(ctx, reason)
		}
	}
	var automatic, main []byte
	for i, name := range [...]string{"postgresql.auto.conf", "postgresql.conf"} {
		if !slices.Contains(names, name) {
			continue
		}
		entries := s.inventory.Entries
		index, found := slices.BinarySearchFunc(entries, "pg/"+name, func(entry checkpointInventoryEntry, path string) int {
			return strings.Compare(entry.Path, path)
		})
		if !found {
			return drillStartupRefusal(ctx, "config_unreadable")
		}
		data, err := drillReadStartupFile(ctx, s, entries[index])
		if err != nil {
			return err
		}
		if i == 0 {
			automatic = data
		} else {
			main = data
		}
	}
	return drillStartupPolicy(nil, main, automatic)
}

func drillReadStartupFile(ctx context.Context, s *drillCopyState, entry checkpointInventoryEntry) ([]byte, error) {
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	if entry.Type != "file" {
		return nil, drillStartupRefusal(ctx, "config_unreadable")
	}
	if entry.Size != nil && (*entry.Size < 0 || *entry.Size > drillConfigMax) {
		return nil, drillStartupRefusal(ctx, "config_unreadable")
	}
	f, err := drillCopyOpenRetry(ctx, s.clone, entry.Path, false, s.budget, s.ops)
	if err != nil {
		return nil, drillStartupRefusal(ctx, "config_unreadable")
	}
	if err := drillCopyCheckFile(ctx, f, *entry.Size, true); err != nil {
		_ = f.Close()
		return nil, drillStartupRefusal(ctx, "config_unreadable")
	}
	data, err := io.ReadAll(io.LimitReader(checkpointContextReader{ctx, f}, drillConfigMax+1))
	if f.Close() != nil || err != nil || int64(len(data)) != *entry.Size {
		return nil, drillStartupRefusal(ctx, "config_unreadable")
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != entry.SHA256 {
		return nil, drillStartupRefusal(ctx, "config_unreadable")
	}
	return data, drillCopyContextResult(ctx)
}

func drillStartupRefusal(ctx context.Context, reason string) error {
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	return drillStartupError{reason: reason}
}
