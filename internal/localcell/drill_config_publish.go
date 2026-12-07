package localcell

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
)

var (
	drillConfigWrite       = (*os.File).Write
	drillConfigSync        = (*os.File).Sync
	drillConfigClose       = (*os.File).Close
	drillConfigRenameFault func(*os.Root) error
	drillConfigReopenFault func(*os.Root) error
)

// drillStartupHandoff owns the source lock, admitted state and selected endpoint.
type drillStartupHandoff struct {
	ctx     context.Context
	lock    *operationLock
	state   *drillCopyState
	profile drillProfile
	args    []string
	guard   *drillPortGuard
}

func (h *drillStartupHandoff) close() error {
	if h == nil || h.state == nil {
		return drillStartupError{reason: "profile_io"}
	}
	var result error
	if h.guard != nil && h.guard.listener != nil {
		result = h.guard.release()
	}
	if err := h.state.close(); err != nil && result == nil {
		result = drillStartupError{reason: "profile_io"}
	}
	if h.lock != nil {
		if err := h.lock.Close(); err != nil && result == nil {
			result = drillStartupError{reason: "profile_io"}
		}
	}
	*h = drillStartupHandoff{}
	return result
}

func (c *Cell) prepareDrillStartupLocked(stepCtx context.Context, lock *operationLock, drillID, checkpointID, op string, allowance uint64) (*drillStartupHandoff, error) {
	return c.prepareDrillStartupWithSource(stepCtx, lock, drillID, checkpointID, op, allowance, listenDrillCandidate)
}

func (c *Cell) prepareDrillStartupWithSource(stepCtx context.Context, lock *operationLock, drillID, checkpointID, op string, allowance uint64, source func(context.Context) (net.Listener, error)) (handoff *drillStartupHandoff, err error) {
	s, err := c.admitDrillLaunchLocked(stepCtx, lock, drillID, checkpointID, op, allowance)
	if err != nil {
		if refusal, ok := err.(drillCopyError); ok && refusal.cut == nil {
			return nil, drillStartupError{reason: refusal.reason}
		}
		return nil, err
	}
	ctx := bindOperation(stepCtx)
	h := &drillStartupHandoff{ctx: ctx, state: s}
	defer func() {
		if handoff == nil {
			_ = h.close()
		}
	}()
	profileDir := filepath.Join(c.recoveryDir(), s.record.DrillID)
	pgDir := filepath.Join(profileDir, drillReserveClone, "pg")
	if runtime.GOOS == "windows" && !drillProfilePathsFit(profileDir, pgDir) {
		return nil, drillStartupRefusal(ctx, "path_too_long")
	}
	h.guard, err = allocateDrillPort(ctx, s.livePorts, s.keptPorts, source)
	if err != nil {
		return nil, err
	}
	var nonce [16]byte
	rand.Read(nonce[:])
	marker, ok := parseDrillMarker("drill-" + base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(nonce[:]))
	if !ok {
		return nil, drillStartupRefusal(ctx, "profile_io")
	}
	profile, ok := renderDrillProfile(h.guard.endpoint.Port(), marker)
	if !ok {
		return nil, drillStartupRefusal(ctx, "profile_io")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	names, err := drillRootNames(s.drill)
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{drillReserveAllowance, drillReserveClone, drillRootRecordName}) {
		return nil, drillStartupRefusal(ctx, "target_exists")
	}
	if err := c.publishDrillConfig(ctx, s, profile); err != nil {
		return nil, err
	}
	h.args = drillLaunchArgs(profileDir, pgDir)
	h.profile = profile
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	h.lock = lock
	return h, nil
}

func drillProfilePathsFit(profileDir, pgDir string) bool {
	for _, name := range [...]string{drillLaunchHBA, drillLaunchIdent, drillLaunchPending, drillLaunchConfig} {
		if !drillProfileLeafFits(profileDir, name) {
			return false
		}
	}
	return checkpointPathFits(pgDir, true)
}

func drillProfileLeafFits(profileDir, name string) bool {
	return checkpointPathFits(filepath.Join(profileDir, name), false)
}

func (c *Cell) stageDrillConfig(ctx context.Context, s *drillCopyState, name string, data []byte) (staged *os.File, _ error) {
	switch name {
	case drillLaunchHBA, drillLaunchIdent, drillLaunchPending:
	default:
		return nil, drillStartupRefusal(ctx, "profile_io")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	writer, err := drillPlatformCreate(c, s.recovery, s.drill, s.record.DrillID, name)
	if err != nil {
		return nil, drillStartupRefusal(ctx, "profile_io")
	}
	defer func() {
		if staged == nil {
			_ = drillConfigClose(writer)
		}
	}()
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	n, err := drillConfigWrite(writer, data)
	if err != nil || n != len(data) {
		return nil, drillStartupRefusal(ctx, "profile_io")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	if drillConfigSync(writer) != nil {
		return nil, drillStartupRefusal(ctx, "profile_io")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return nil, err
	}
	if !drillCopySameName(ctx, s.drill, name, writer) {
		return nil, drillStartupRefusal(ctx, "profile_rebound")
	}
	read, err := drillCopyOpen(ctx, s.drill, name, false)
	if err != nil {
		return nil, drillStartupRefusal(ctx, "profile_rebound")
	}
	info, err := read.Stat()
	proved := drillReserveSame(writer, info, err) && drillCopySingleLink(read) && drillProfileBytesMatch(ctx, read, data)
	if read.Close() != nil {
		return nil, drillStartupRefusal(ctx, "profile_io")
	}
	if !proved {
		return nil, drillStartupRefusal(ctx, "profile_rebound")
	}
	return writer, nil
}

func drillProfileBytesMatch(ctx context.Context, f *os.File, expected []byte) bool {
	reader := io.NewSectionReader(f, 0, int64(len(expected))+1)
	data, err := io.ReadAll(checkpointContextReader{ctx, reader})
	return err == nil && slices.Equal(data, expected)
}

// publishDrillConfig leaves ordinary residue on any failure after creation.
func (c *Cell) publishDrillConfig(ctx context.Context, s *drillCopyState, profile drillProfile) (result error) {
	var hba, ident, staged, published *os.File
	defer func() {
		for _, f := range [...]*os.File{published, staged, ident, hba} {
			if f != nil {
				if err := drillConfigClose(f); err != nil && result == nil {
					result = drillStartupRefusal(ctx, "profile_io")
				}
			}
		}
		if err := drillCopyContextResult(ctx); err != nil {
			result = err
		}
	}()
	var err error
	if hba, err = c.stageDrillConfig(ctx, s, drillLaunchHBA, profile.hba); err != nil {
		return err
	}
	if ident, err = c.stageDrillConfig(ctx, s, drillLaunchIdent, profile.ident); err != nil {
		return err
	}
	if staged, err = c.stageDrillConfig(ctx, s, drillLaunchPending, profile.main); err != nil {
		return err
	}
	if err := c.checkDrillProfileRecord(ctx, s); err != nil {
		return err
	}
	names, err := drillRootNames(s.drill)
	slices.Sort(names)
	if err != nil || !slices.Equal(names, []string{drillLaunchPending, drillReserveAllowance, drillReserveClone, drillRootRecordName, drillLaunchHBA, drillLaunchIdent}) {
		return drillStartupRefusal(ctx, "profile_rebound")
	}
	if !drillProfileNamesMatch(ctx, s, hba, ident, staged) {
		return drillStartupRefusal(ctx, "profile_rebound")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if drillRootSync(s.drill) != nil {
		return drillStartupRefusal(ctx, "profile_io")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if drillConfigRenameFault != nil && drillConfigRenameFault(s.drill) != nil {
		return drillStartupRefusal(ctx, "profile_io")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if s.drill.Rename(drillLaunchPending, drillLaunchConfig) != nil {
		return drillStartupRefusal(ctx, "profile_io")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if drillConfigReopenFault != nil && drillConfigReopenFault(s.drill) != nil {
		return drillStartupRefusal(ctx, "profile_io")
	}
	published, err = drillCopyOpen(ctx, s.drill, drillLaunchConfig, false)
	if err != nil {
		return drillStartupRefusal(ctx, "profile_rebound")
	}
	info, err := published.Stat()
	if !drillReserveSame(staged, info, err) || !drillCopySingleLink(published) || !drillProfileBytesMatch(ctx, published, profile.main) {
		return drillStartupRefusal(ctx, "profile_rebound")
	}
	if err := c.checkDrillProfileRecord(ctx, s); err != nil {
		return err
	}
	if !drillProfileNamesMatch(ctx, s, hba, ident) {
		return drillStartupRefusal(ctx, "profile_rebound")
	}
	if err := drillCopyContextResult(ctx); err != nil {
		return err
	}
	if drillRootSync(s.drill) != nil {
		return drillStartupRefusal(ctx, "profile_io")
	}
	return drillCopyContextResult(ctx)
}

func drillProfileNamesMatch(ctx context.Context, s *drillCopyState, writers ...*os.File) bool {
	for i, name := range []string{drillLaunchHBA, drillLaunchIdent, drillLaunchPending}[:len(writers)] {
		if !drillCopySameName(ctx, s.drill, name, writers[i]) {
			return false
		}
	}
	return true
}

func (c *Cell) checkDrillProfileRecord(ctx context.Context, s *drillCopyState) error {
	if err := c.checkCopyRecord(ctx, s); err != nil {
		return drillStartupRefusal(ctx, "profile_rebound")
	}
	record, err := drillReadHeldRecord(ctx, s.recordFile)
	if err != nil || record != s.record {
		return drillStartupRefusal(ctx, "profile_rebound")
	}
	return drillCopyContextResult(ctx)
}
