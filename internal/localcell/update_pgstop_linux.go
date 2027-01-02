package localcell

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

const (
	updatePGStopNotStarted updateExitState = updateExitNeedsFinalEvidence + 1 + iota
	updatePGStopDirty
	updatePGStopClean
)

type updatePGStopResult struct {
	updateExitResult
	mayBeDirty bool
}

func (s updateStore) stopUpdatePostgres(ctx context.Context, scope updatePermitScope, reason updateExitReason,
	expected []updateExitExpectation, final updateExitFinalCheck) updatePGStopResult {
	if s.cold == nil {
		return updatePGStopResult{}
	}
	return s.finishUpdatePGStop(ctx, scope, s.proveUpdateExit(ctx, scope, reason, expected, final), false)
}

func (s updateStore) hardAbortUpdatePostgres(ctx context.Context, scope updatePermitScope, expected []updateExitExpectation) updatePGStopResult {
	if s.cold == nil {
		return updatePGStopResult{}
	}
	return s.finishUpdatePGStop(ctx, scope, s.proveUpdateDeparture(ctx, scope, updateExitAbort, expected, nil, updateExitHardAbort), true)
}

func (s updateStore) finishUpdatePGStop(ctx context.Context, scope updatePermitScope, exit updateExitResult, hard bool) updatePGStopResult {
	if exit.allGone != nil && exit.allGone.scope == scope && updateProcessHolds(ctx, s) {
		exit.state = updatePGStopNotStarted
		if permits := exit.allGone.postgres; len(permits) != 0 {
			exit.state = s.readStoppedUpdatePostgres(ctx, scope, permits)
		}
	}
	return updatePGStopResult{updateExitResult: exit, mayBeDirty: hard}
}

func (s updateStore) readStoppedUpdatePostgres(ctx context.Context, scope updatePermitScope, permits []updatePermitObservation) updateExitState {
	op := s.cell.path("journal", "updates", scope.Operation)
	operation, err := openUpdatePGDir(unix.AT_FDCWD, op)
	if err != nil {
		return updateExitUnknown
	}
	defer func() { _ = operation.Close() }()
	data, err := openUpdatePGDir(int(operation.Fd()), "copy/pg")
	if err != nil {
		return updateExitUnknown
	}
	defer func() { _ = data.Close() }()
	dataPath := filepath.Join(op, "copy", "pg")
	socketPath := filepath.Join(op, updatePGConfigDir, updatePGSocketDir)
	endpoint, _ := filepath.Rel(s.cell.cfg.Root, socketPath)
	// The caller has proved every permitted process gone. PostgreSQL creates a
	// lock file before it writes it, so a cut can leave one that names nobody.
	owns := func(node *updatePGStopNode, socket bool) bool {
		return node != nil && len(node.lines) == 0 || updatePGStopOwns(node, permits, dataPath, endpoint, socket)
	}
	pid, err := readUpdatePGLeftover(data, "postmaster.pid", unix.S_IFREG|0o600)
	if err != nil || !owns(pid, false) {
		return updateExitUnknown
	}
	socket, err := openUpdatePGDir(int(operation.Fd()), updatePGConfigDir+"/"+updatePGSocketDir)
	switch {
	case err == nil:
		defer func() { _ = socket.Close() }()
		lock, lockErr := readUpdatePGLeftover(socket, updatePGSocketName+".lock", unix.S_IFREG|0o600)
		node, nodeErr := updatePGStopEntry(socket, updatePGSocketName, unix.S_IFSOCK)
		if lockErr != nil || nodeErr != nil || !owns(lock, true) ||
			node != nil && lock == nil ||
			pid != nil && lock != nil && len(pid.lines) != 0 && len(lock.lines) != 0 && !slices.Equal(pid.lines[:3], lock.lines[:3]) ||
			!s.reapUpdatePGStopEntries(ctx, socket, socketPath, node, lock) {
			return updateExitUnknown
		}
	case !errors.Is(err, unix.ENOENT):
		return updateExitUnknown
	}
	if !s.reapUpdatePGStopEntries(ctx, data, dataPath, pid) {
		return updateExitUnknown
	}
	return s.readUpdatePostgresStopState(ctx, permits[len(permits)-1].Intent, data, dataPath)
}

func (s updateStore) readUpdatePostgresStopState(ctx context.Context, intent updatePermitIntent, data *os.File, dataPath string) updateExitState {
	var state string
	err := s.withUpdateTargetPostgres(ctx, intent, false, func(target *Cell) error {
		control, _, err := target.readUpdatePGControl(ctx, "/proc/"+strconv.Itoa(os.Getpid())+"/fd/"+strconv.Itoa(int(data.Fd())))
		state = control.State
		return err
	})
	if err != nil || !sameUpdatePGDir(data, dataPath) || !updateProcessHolds(ctx, s) {
		return updateExitUnknown
	}
	if state != "shut down" {
		return classifyUpdatePGStop(state, false)
	}
	twoPhase, err := openUpdatePGDir(int(data.Fd()), "pg_twophase")
	if err != nil {
		return updateExitUnknown
	}
	defer func() { _ = twoPhase.Close() }()
	names, err := twoPhase.Readdirnames(1)
	return classifyUpdatePGStop(state, len(names) == 0 && errors.Is(err, io.EOF))
}

func classifyUpdatePGStop(control string, noPrepared bool) updateExitState {
	switch {
	case control == "shut down" && noPrepared:
		return updatePGStopClean
	case slices.Contains([]string{"in production", "in crash recovery", "starting up", "shutting down"}, control):
		return updatePGStopDirty
	}
	return updateExitUnknown
}

type updatePGStopNode struct {
	name  string
	stat  unix.Stat_t
	lines []string
}

func updatePGStopEntry(dir *os.File, name string, kind uint32) (*updatePGStopNode, error) {
	node := &updatePGStopNode{name: name}
	fd := int(dir.Fd())
	err := unix.Fstatat(fd, name, &node.stat, unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.ENOENT) {
		return nil, nil
	}
	if err != nil || node.stat.Mode&unix.S_IFMT != kind || node.stat.Nlink != 1 || node.stat.Uid != uint32(os.Geteuid()) {
		return nil, errUpdatePGForeign
	}
	if kind == unix.S_IFREG {
		leaf, err := unix.Openat(fd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NOATIME|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
		if err != nil {
			return nil, errUpdatePGForeign
		}
		defer func() { _ = unix.Close(leaf) }()
		var st unix.Stat_t
		var body [4097]byte
		n, err := unix.Pread(leaf, body[:], 0)
		if unix.Fstat(leaf, &st) != nil || st != node.stat || err != nil || int64(n) != st.Size || n == len(body) {
			return nil, errUpdatePGForeign
		}
		node.lines = strings.Split(string(body[:n]), "\n")
		if len(node.lines) < 4 {
			return nil, errUpdatePGForeign
		}
	}
	return node, nil
}

func updatePGStopOwns(node *updatePGStopNode, permits []updatePermitObservation, data, endpoint string, socket bool) bool {
	if node == nil {
		return true
	}
	lines := node.lines
	if lines[1] != data ||
		socket && (len(lines) < 6 || lines[3] != strconv.Itoa(updatePGPort) || lines[4] != updatePGSocketRelative) {
		return false
	}
	if started, err := strconv.ParseInt(lines[2], 10, 64); err != nil || started <= 0 {
		return false
	}
	for _, permit := range permits {
		if permit.Intent.Endpoint == endpoint && lines[0] == strconv.Itoa(permit.Binding.PID) {
			return true
		}
	}
	return false
}

func (s updateStore) reapUpdatePGStopEntries(ctx context.Context, dir *os.File, path string, nodes ...*updatePGStopNode) bool {
	fd := int(dir.Fd())
	// Settle an earlier unlink before removing its surviving identifying name.
	sync := func() bool {
		return sameUpdatePGDir(dir, path) && updateProcessHolds(ctx, s) && unix.Fsync(fd) == nil
	}
	if !sync() {
		return false
	}
	for _, node := range nodes {
		if node == nil {
			continue
		}
		var st unix.Stat_t
		if unix.Fstatat(fd, node.name, &st, unix.AT_SYMLINK_NOFOLLOW) != nil || st != node.stat ||
			!sameUpdatePGDir(dir, path) || !updateProcessHolds(ctx, s) || unix.Unlinkat(fd, node.name, 0) != nil || !sync() {
			return false
		}
	}
	return true
}
