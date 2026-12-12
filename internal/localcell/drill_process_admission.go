package localcell

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
)

// drillStartEvidence carries independent offline approval and measurement.
type drillStartEvidence struct {
	approved, measured *drillStartMeasurement
}

type drillStartMeasurement struct {
	image, dependencies, abi       [32]byte
	major, minor                   string
	inventoryDigest                string
	control                        pgControlData
	controlDigest                  string
	operation                      string
	marker                         drillMarker
	profileVersion                 int
	platform                       string
	startupAllowed, catalogAllowed bool
}

const drillProcessProfileVersion = 1

// drillProcessPlan owns transferred custody. Only the original plan can close
// it, even if a future caller copies the value. The operation lock is lent.
type drillProcessPlan struct {
	owner        *drillProcessPlan
	ctx          context.Context
	lock         *operationLock
	state        *drillCopyState
	guardLive    func() bool
	releaseGuard func() error
	profile      drillProfile
	measurement  drillStartMeasurement
	args         []string
	files        [4]*os.File
}

func (p *drillProcessPlan) close() error {
	if p == nil || p.owner != p {
		return drillStartupError{reason: "handoff_invalid"}
	}
	p.owner = nil
	result := p.closeFiles()
	if p.guardLive() {
		if err := p.releaseGuard(); result == nil {
			result = err
		}
	}
	if err := p.state.close(); err != nil && result == nil {
		result = drillStartupError{reason: "profile_io"}
	}
	*p = drillProcessPlan{}
	return result
}

func (p *drillProcessPlan) closeFiles() error {
	var result error
	for _, f := range p.files {
		if f != nil && f.Close() != nil {
			result = drillStartupError{reason: "profile_io"}
		}
	}
	return result
}

func (c *Cell) admitDrillProcess(h *drillStartupHandoff, lock *operationLock, evidence drillStartEvidence) (plan *drillProcessPlan, _ error) {
	if !drillCopySupported {
		return nil, drillStartupError{reason: "unsupported_fs"}
	}
	if h == nil || h.ctx == nil || h.state == nil {
		return nil, drillStartupError{reason: "handoff_invalid"}
	}
	copyState := *h.state
	if h.guard == nil || h.guard.listener == nil || copyState.budget == nil {
		return nil, drillStartupError{reason: "handoff_invalid"}
	}
	ctx := h.ctx
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	if lock == nil || lock != h.lock || !c.drillSourceLockHeld(lock) {
		return nil, drillStartupError{reason: "lock_required"}
	}
	// Retry accounting belongs to this read pass. A failed admission must
	// leave the handoff, including its predecessor's retry state, intact.
	budget := *copyState.budget
	copyState.budget = &budget
	s := &copyState
	names, err := drillRootNames(s.drill)
	slices.Sort(names)
	want := []string{drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchConfig, drillLaunchHBA, drillLaunchIdent}
	if err != nil || len(names) != len(want) || !slices.Equal(names[:min(len(names), len(want))], want) {
		return nil, drillStartupRefusal(ctx, "profile_rebound")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	if err := c.checkDrillCopyBindings(ctx, s); err != nil {
		return nil, drillStartupRefusal(ctx, "profile_rebound")
	}
	if err := c.drillSourceIntent(ctx); err != nil {
		return nil, err
	}
	if err := c.drillSourceCold(ctx); err != nil {
		return nil, err
	}

	p := &drillProcessPlan{}
	defer func() {
		if plan == nil {
			_ = p.closeFiles()
		}
	}()
	for i, name := range [...]string{drillLaunchConfig, drillLaunchHBA, drillLaunchIdent} {
		expected := [...][]byte{h.profile.main, h.profile.hba, h.profile.ident}[i]
		if len(expected) > drillConfigMax {
			return nil, drillStartupRefusal(ctx, "profile_rebound")
		}
		if err := drillCopyContextResult(ctx); err != nil {
			return nil, err
		}
		err := retryCheckpointStep(ctx, s.budget, s.ops, func() error {
			f, openErr := drillCopyOpen(ctx, s.drill, name, false)
			p.files[i] = f
			return openErr
		})
		if err != nil {
			return nil, drillStartupRefusal(ctx, "profile_rebound")
		}
		if err := drillCopyContextResult(ctx); err != nil {
			return nil, err
		}
		f := p.files[i]
		if !drillCopySingleLink(f) || !drillProfileBytesMatch(ctx, f, expected) || !drillCopySameName(ctx, s.drill, name, f) {
			return nil, drillStartupRefusal(ctx, "profile_rebound")
		}
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	if err := c.checkDrillProfileRecord(ctx, s); err != nil {
		return nil, drillStartupRefusal(ctx, "record_binding")
	}
	if err := c.verifyClone(ctx, s); err != nil {
		return nil, err
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	profileDir := filepath.Join(c.recoveryDir(), s.record.DrillID)
	pgDir := filepath.Join(profileDir, drillReserveClone, "pg")
	p.files[3], err = drillPlatformProcessPath(ctx, c.cfg.Root, pgDir, s.clone)
	if err != nil {
		return nil, drillStartupRefusal(ctx, "profile_rebound")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	args := drillLaunchArgs(profileDir, pgDir)
	if !slices.Equal(h.args, args) {
		return nil, drillStartupRefusal(ctx, "profile_rebound")
	}
	marker, ok := drillProcessMarker(h.profile, h.guard.endpoint.Port())
	if !ok {
		return nil, drillStartupRefusal(ctx, "profile_rebound")
	}
	if !evidence.binds(s, marker) {
		return nil, drillStartupRefusal(ctx, "start_evidence")
	}
	p.args = append(args, "-c", "cluster_name="+string(marker))
	p.measurement = *evidence.measured
	guard := h.guard
	p.guardLive = func() bool { return guard.listener != nil }
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}

	p.owner, p.ctx, p.lock = p, ctx, lock
	p.state, p.releaseGuard, p.profile, h.state.budget = h.state, guard.release, h.profile, s.budget
	h.state, h.guard, h.profile.main, h.profile.hba, h.profile.ident, h.args = nil, nil, nil, nil, nil, nil
	return p, nil
}

func drillProcessMarker(profile drillProfile, port uint16) (drillMarker, bool) {
	_, rest, found := strings.Cut(string(profile.main), "\ncluster_name='")
	value, _, ended := strings.Cut(rest, "'\n")
	marker, valid := parseDrillMarker(value)
	canonical, rendered := renderDrillProfile(port, marker)
	return marker, found && ended && valid && rendered &&
		slices.Equal(profile.main, canonical.main) && slices.Equal(profile.hba, canonical.hba) && slices.Equal(profile.ident, canonical.ident)
}

func (e drillStartEvidence) binds(s *drillCopyState, marker drillMarker) bool {
	a, m := e.approved, e.measured
	if a == nil || m == nil || a == m {
		return false
	}
	if m.image == ([32]byte{}) || m.image != a.image || m.dependencies == ([32]byte{}) || m.dependencies != a.dependencies ||
		m.abi == ([32]byte{}) || m.abi != a.abi || m.minor == "" || m.minor != a.minor {
		return false
	}
	if m.major == "" || m.major != a.major || m.major != s.record.Binding.PostgresMajor ||
		m.inventoryDigest == "" || m.inventoryDigest != a.inventoryDigest || m.inventoryDigest != s.record.Binding.InventorySHA256 || m.control != a.control || m.control != s.witness.Control ||
		m.operation == "" || m.operation != a.operation || m.operation != s.op || m.operation != s.record.OperationID ||
		m.marker != a.marker || m.marker != marker || m.profileVersion != a.profileVersion || m.profileVersion != drillProcessProfileVersion ||
		m.platform != a.platform || m.platform != runtime.GOOS ||
		!m.startupAllowed || !a.startupAllowed || !m.catalogAllowed || !a.catalogAllowed ||
		m.controlDigest == "" || m.controlDigest != a.controlDigest {
		return false
	}
	for _, entry := range s.inventory.Entries {
		if entry.Path == "pg/global/pg_control" {
			return entry.Type == "file" && entry.SHA256 == m.controlDigest
		}
	}
	return false
}
