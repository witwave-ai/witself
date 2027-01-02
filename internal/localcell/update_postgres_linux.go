package localcell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sys/unix"
)

const (
	updatePGRecoveryReadyLimit = 5 * time.Minute

	errUpdatePGDirty    fixedCause = "update_postgres_dirty"
	errUpdatePGForeign  fixedCause = "update_postgres_foreign_postmaster"
	errUpdatePGReadyPID fixedCause = "update_postgres_pid_file_mismatch"
	errUpdatePGSecond   fixedCause = "update_postgres_already_started"
	errUpdatePGReady    fixedCause = "update_postgres_readiness_timeout"
	errUpdatePGPeer     fixedCause = "update_postgres_listener_mismatch"
	errUpdatePGBackend  fixedCause = "update_postgres_backend_mismatch"
	errUpdatePGLogin    fixedCause = "update_postgres_login_unproved"
	errUpdatePGSystem   fixedCause = "update_postgres_system_mismatch"

	errUpdatePGRecoveryLayout fixedCause = "update_postgres_recovery_layout"
)

type updatePGInventory struct {
	system          string
	settings        updatePGSettings
	walSegmentBytes uint64
}

type updatePGSocketID struct{ device, inode uint64 }

type updatePGIncarnation struct {
	PID     int
	Birth   string
	Started int64
	Socket  updatePGSocketID
}

type updatePGStart struct {
	intent    updatePermitIntent
	inventory updatePGInventory
	roles     []updatePGRole
	password  string // retained bootstrap password, for private observations
}

func (s updateStore) startUpdatePostgres(ctx context.Context, start updatePGStart) (updateLaunchedProcess, updatePGIncarnation, error) {
	return s.runUpdatePostgres(ctx, start, nil)
}

func (s updateStore) recoverUpdatePostgres(ctx context.Context, start updatePGStart, gone *updateAllGone) (updateLaunchedProcess, updatePGIncarnation, error) {
	if gone == nil || gone.scope != start.intent.Scope || gone.hold != s.hold || gone.reason != updateExitCommit {
		return updateLaunchedProcess{}, updatePGIncarnation{}, errUpdatePGForeign
	}
	return s.runUpdatePostgres(ctx, start, gone)
}

func (s updateStore) runUpdatePostgres(ctx context.Context, start updatePGStart, gone *updateAllGone) (p updateLaunchedProcess, ready updatePGIncarnation, err error) {
	if gone == nil && s.heldByStartingHost() {
		return p, ready, errUpdateStartingHost
	}
	if s.cell == nil || s.cold == nil || !updateProcessHolds(ctx, s) {
		return p, ready, errUpdateStoreScope
	}
	recovering := gone != nil
	limit := s.cell.cfg.Timeout
	if recovering {
		limit = updatePGRecoveryReadyLimit
	}
	startCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	intent := start.intent
	intent.Role = updatePGPermitRole(recovering)
	var departed []string
	if gone != nil {
		departed = gone.attempts
	}
	permitDir := updatePermitDir(s.cell.cfg.Root, intent.Scope.Operation)
	if permitDir == "" {
		return p, ready, errUpdateStoreRecord
	}
	op := filepath.Dir(permitDir)
	config := filepath.Join(op, updatePGConfigDir)
	endpoint := filepath.Join(config, updatePGSocketDir)
	intent.Endpoint, _ = filepath.Rel(s.cell.cfg.Root, endpoint)
	boot, bootErr := serviceBootID()
	intent.Namespace, err = os.Readlink("/proc/self/ns/pid")
	start.intent = intent
	if err != nil || bootErr != nil || boot != intent.Boot || !s.checkUpdatePermitScope(startCtx, op, intent.Scope) ||
		!validUpdatePermitPath(intent.Program) || filepath.Base(intent.Program) != "postgres" {
		return p, ready, errUpdateStoreRecord
	}
	opDir, err := openUpdatePGDir(unix.AT_FDCWD, op)
	if err != nil {
		return p, ready, err
	}
	defer func() { _ = opDir.Close() }()
	copyDir, err := openUpdatePGDir(int(opDir.Fd()), "copy/pg")
	if err != nil {
		return p, ready, err
	}
	defer func() { _ = copyDir.Close() }()
	dir := filepath.Join(op, "copy", "pg")
	first, err := s.checkUpdatePGCopy(startCtx, start, departed, dir)
	if err != nil {
		return p, ready, err
	}
	profile, err := renderUpdatePGConfig(start.inventory.settings, start.roles)
	if err != nil {
		return p, ready, err
	}
	cfg, err := updatePGClientConfig(start.password)
	if err != nil {
		return p, ready, err
	}
	if !updatePGStartRoles(start.roles, recovering) {
		return p, ready, errUpdatePGProfile
	}
	if err := s.prepareUpdatePGProfile(startCtx, config, endpoint, profile, recovering); err != nil {
		return p, ready, err
	}
	socketDir, err := openUpdatePGDir(int(opDir.Fd()), updatePGConfigDir+"/"+updatePGSocketDir)
	if err != nil {
		return p, ready, err
	}
	defer func() { _ = socketDir.Close() }()
	left, err := s.checkUpdatePGCopy(startCtx, start, departed, dir)
	if err != nil {
		return p, ready, err
	}
	if first.number != left.number {
		return p, ready, errUpdatePGForeign
	}
	if !sameUpdatePGDir(opDir, op) || !sameUpdatePGDir(copyDir, dir) || !sameUpdatePGDir(socketDir, endpoint) {
		return p, ready, errUpdatePGLayout
	}
	intent.Number = left.number
	args := s.updatePGCommand(intent, dir, config)
	p, err = launchUpdateProcess(startCtx, s, intent, args, []string{"LC_ALL=C", "LANG=C"}, nil, nil)
	if err != nil {
		return p, ready, err
	}
	ready, err = s.waitUpdatePG(startCtx, p, dir, left.pidFile, socketDir, cfg, start.inventory.system, recovering)
	if err == nil {
		working, workErr := processWorksIn(p.PID, dir)
		if workErr != nil || !working || !sameUpdatePGDir(copyDir, dir) || !sameUpdatePGDir(socketDir, endpoint) {
			return p, updatePGIncarnation{}, errUpdatePGLayout
		}
	}
	return p, ready, err
}

func (s updateStore) prepareUpdatePGProfile(ctx context.Context, config, endpoint string, profile updatePGConfig, recovering bool) error {
	for _, name := range []string{config, endpoint} {
		if !updateProcessHolds(ctx, s) {
			return errUpdateStoreScope
		}
		dirCtx := ctx
		if !recovering {
			if err := ctx.Err(); err != nil {
				return err
			}
			dirCtx = updateOperation(ctx)
			if err := os.Mkdir(name, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return errUpdatePGProfile
			}
		}
		if privateDir(name, false) != nil {
			return errUpdatePGProfile
		}
		if !updateProcessHolds(dirCtx, s) {
			return errUpdateStoreScope
		}
		if syncUpdateJournalDirectory(filepath.Dir(name)) != nil {
			return errUpdatePGProfile
		}
	}
	bootstrap, _ := updatePGRoleName(updatePGBootstrap)
	initialHBA, recoveryHBA := profile.hba, []byte(updatePGAccessLine(bootstrap))
	if recovering {
		// The initial profile may have had additional roles. Settle its
		// surviving bytes, but only use the bootstrap-only profile to start.
		var err error
		initialHBA, err = readUpdateStoreBytes(ctx, filepath.Join(config, updatePGHBA))
		if err != nil || !bytes.Equal(profile.hba, recoveryHBA) {
			return errUpdatePGProfile
		}
	}
	files := []struct {
		name string
		data []byte
	}{
		{updatePGMain, profile.main}, {updatePGHBA, initialHBA}, {updatePGIdent, profile.ident},
		{updatePGRecoveryHBA, recoveryHBA},
	}
	if recovering {
		compare := func() bool {
			for _, file := range files {
				got, err := readUpdateStoreBytes(ctx, filepath.Join(config, file.name))
				if err != nil || !bytes.Equal(got, file.data) {
					return false
				}
			}
			return updateProcessHolds(ctx, s)
		}
		if !compare() || syncUpdateJournalDirectory(config) != nil || !compare() {
			return errUpdatePGProfile
		}
		return nil
	}
	for _, file := range files {
		if err := s.ensureUpdateStoreRecord(ctx, filepath.Join(config, file.name), file.data); err != nil {
			return err
		}
	}
	return nil
}

func (s updateStore) updatePGCommand(intent updatePermitIntent, dir, config string) []string {
	args := append([]string{s.cell.path(intent.Program)}, updatePGArgs(dir, config, intent.Role == updatePGPermitRole(true))...)
	return append(args, "-c", "cluster_name="+updateSQLMarker(intent.Scope))
}

func updatePGInventoryMatches(inventory checkpointInventory, name string, data []byte) bool {
	index, found := slices.BinarySearchFunc(inventory.Entries, "pg/"+name, func(e checkpointInventoryEntry, p string) int { return strings.Compare(e.Path, p) })
	if !found {
		return data == nil && name == "postgresql.auto.conf"
	}
	entry := inventory.Entries[index]
	return data != nil && entry.Type == "file" && entry.Size != nil && *entry.Size == int64(len(data)) && entry.SHA256 == updateProgressDigest(data)
}

func (s updateStore) removeUpdatePGSettings(ctx context.Context, scope updatePermitScope, result updatePGStopResult, inventory checkpointInventory) error {
	gone := result.allGone
	if result.state != updatePGStopClean || gone == nil || gone.scope != scope || gone.hold != s.hold || gone.reason != updateExitCommit {
		return errUpdatePGProfile
	}
	return s.withUpdateOperation(ctx, updateTxnKey{scope.Installation, scope.Operation, scope.Generation}, func(op *os.File, prep updatePreparation) error {
		if prep.Data != scope.Candidate || inventory.Format != 1 || inventory.CheckpointID != scope.Operation {
			return errUpdatePGProfile
		}
		dir := s.cell.path("journal", "updates", scope.Operation)
		return removeUpdatePGProfile(ctx, op, inventory, func() bool {
			return updateProcessHolds(ctx, s) && sameUpdatePGDir(op, dir)
		}, func(raw []byte) bool {
			return slices.ContainsFunc(gone.postgres, func(permit updatePermitObservation) bool {
				args := s.updatePGCommand(permit.Intent, filepath.Join(dir, "copy", "pg"), filepath.Join(dir, updatePGConfigDir))
				return string(raw) == args[0]+" \""+strings.Join(args[1:], "\" \"")+"\"\n"
			})
		})
	})
}

func removeUpdatePGProfile(ctx context.Context, op *os.File, inventory checkpointInventory, held func() bool, ownOptions func([]byte) bool) error {
	pg, err := openUpdatePGDir(int(op.Fd()), "copy/pg")
	if err != nil {
		return errUpdatePGProfile
	}
	defer func() { _ = pg.Close() }()
	read := func(dir *os.File, name string) ([]byte, error) {
		data, _, err := readUpdateStoreFileLimited(ctx, "/proc/self/fd/"+strconv.FormatUint(uint64(dir.Fd()), 10)+"/"+name, drillConfigMax)
		return data, err
	}
	for _, name := range []string{updatePGMain, "postgresql.auto.conf", updatePGHBA, updatePGIdent} {
		data, err := read(pg, name)
		if err != nil && !errors.Is(err, os.ErrNotExist) || !updatePGInventoryMatches(inventory, name, data) {
			return errUpdatePGProfile
		}
	}
	for _, name := range []string{"postmaster.pid", updatePGRecoveryHBA, updatePGConfigDir, updatePGSocketDir, updatePGSocketName, updatePGSocketName + ".lock"} {
		var st unix.Stat_t
		if unix.Fstatat(int(pg.Fd()), name, &st, unix.AT_SYMLINK_NOFOLLOW) != unix.ENOENT {
			return errUpdatePGProfile
		}
	}
	options, err := read(pg, "postmaster.opts")
	removeOptions := err == nil && !updatePGInventoryMatches(inventory, "postmaster.opts", options)
	if err != nil && !errors.Is(err, os.ErrNotExist) || removeOptions && !ownOptions(options) {
		return errUpdatePGProfile
	}
	config, err := openUpdatePGDir(int(op.Fd()), updatePGConfigDir)
	if err != nil && !errors.Is(err, unix.ENOENT) {
		return errUpdatePGProfile
	}
	var names []string
	if config != nil {
		defer func(dir *os.File) { _ = dir.Close() }(config)
		names, err = config.Readdirnames(6)
		if err != nil && err != io.EOF {
			return errUpdatePGProfile
		}
		bootstrap, _ := updatePGRoleName(updatePGBootstrap)
		for _, name := range names {
			switch name {
			case updatePGSocketDir:
				if socket, err := openUpdatePGDir(int(config.Fd()), name); err == nil {
					_, err = socket.Readdirnames(1)
					_ = socket.Close()
					if err == io.EOF {
						continue
					}
				}
			case updatePGMain, updatePGHBA, updatePGIdent, updatePGRecoveryHBA:
				data, err := read(config, name)
				if err == nil && (name != updatePGRecoveryHBA || string(data) == updatePGAccessLine(bootstrap)) {
					continue
				}
			}
			return errUpdatePGProfile
		}
	}
	current := func() bool {
		return held() && updateCopyNamed(op, "copy/pg", pg, true) &&
			(config == nil || updateCopyNamed(op, updatePGConfigDir, config, true))
	}
	remove := func(dir *os.File, name string) bool {
		flags := 0
		if name == updatePGSocketDir || name == updatePGConfigDir {
			flags = unix.AT_REMOVEDIR
		}
		return current() && unix.Unlinkat(int(dir.Fd()), name, flags) == nil
	}
	sync := func(dir *os.File) bool { return current() && dir.Sync() == nil }
	if removeOptions && !remove(pg, "postmaster.opts") || !sync(pg) {
		return errUpdatePGProfile
	}
	if config != nil {
		for _, name := range names {
			if !remove(config, name) {
				return errUpdatePGProfile
			}
		}
		if !sync(config) || !remove(op, updatePGConfigDir) {
			return errUpdatePGProfile
		}
		config = nil
	}
	if !sync(op) {
		return errUpdatePGProfile
	}
	return nil
}

func sameUpdatePGDir(held *os.File, path string) bool {
	old, oldErr := held.Stat()
	named, err := openUpdatePGDir(unix.AT_FDCWD, path)
	if err != nil {
		return false
	}
	defer func() { _ = named.Close() }()
	current, err := named.Stat()
	return oldErr == nil && err == nil && os.SameFile(old, current)
}

func openUpdatePGDir(base int, name string) (*os.File, error) {
	resolve := uint64(unix.RESOLVE_NO_SYMLINKS)
	if base != unix.AT_FDCWD {
		resolve |= unix.RESOLVE_BENEATH | unix.RESOLVE_NO_XDEV
	}
	fd, err := unix.Openat2(base, name, &unix.OpenHow{
		Flags: unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: resolve,
	})
	if err != nil {
		return nil, err
	}
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode != unix.S_IFDIR|0o700 || st.Uid != uint32(os.Geteuid()) {
		_ = unix.Close(fd)
		return nil, errUpdatePGLayout
	}
	return os.NewFile(uintptr(fd), "update PostgreSQL directory"), nil
}

type updatePGCopyCheck struct {
	pidFile []byte
	number  int
}

func (s updateStore) checkUpdatePGCopy(ctx context.Context, start updatePGStart, departed []string, dir string) (check updatePGCopyCheck, err error) {
	for _, leaf := range []string{"standby.signal", "recovery.signal", "recovery.conf", "backup_label", "tablespace_map"} {
		if _, err := os.Lstat(filepath.Join(dir, leaf)); !errors.Is(err, os.ErrNotExist) {
			return check, errUpdatePGLayout
		}
	}
	version, err := readUpdateStoreBytes(ctx, filepath.Join(dir, "PG_VERSION"))
	if err != nil || strings.TrimSuffix(string(version), "\n") != "16" {
		return check, errUpdatePGVersion
	}
	auto, err := readUpdateStoreBytes(ctx, filepath.Join(dir, "postgresql.auto.conf"))
	if err != nil && !errors.Is(err, os.ErrNotExist) || !updatePGAutomaticAllowed(auto) {
		return check, errUpdatePGConfig
	}
	pidFile, err := readUpdateStoreBytes(ctx, filepath.Join(dir, "postmaster.pid"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return check, errUpdatePGForeign
	}
	attempts, err := readUpdatePermits(ctx, s.cell.cfg.Root, start.intent.Scope)
	if err != nil {
		return check, errUpdatePGForeign
	}
	if err := checkUpdatePGPrevious(start.intent, departed, dir, pidFile, attempts); err != nil {
		return check, err
	}
	if err := walkUpdateColdPG(ctx, filepath.Dir(dir), syscall.Fstat, func(*os.File, *syscall.Stat_t) error {
		return nil
	}, nil); err != nil {
		if start.intent.Role == updatePGPermitRole(true) {
			return check, errUpdatePGRecoveryLayout
		}
		return check, errUpdatePGLayout
	}
	var control pgControlData
	var observed updatePGInventory
	if err := s.withUpdateTargetPostgres(ctx, start.intent, false, func(target *Cell) error {
		var err error
		control, observed, err = target.readUpdatePGControl(ctx, dir)
		return err
	}); err != nil {
		return check, err
	}
	number, _ := updatePermitNextNumber(attempts) // readUpdatePermits already proved the sequence.
	return updatePGCopyCheck{pidFile, number}, checkUpdatePGControl(control, observed, start.inventory, start.intent.Role, attempts)
}

func checkUpdatePGControl(control pgControlData, observed, inventory updatePGInventory, role string, attempts map[string]updatePermitObservation) error {
	if control.SystemIdentifier != inventory.system || observed.settings != inventory.settings {
		return errUpdatePGSystem
	}
	switch control.State {
	case "shut down":
		if role == updatePGPermitRole(false) {
			if observed.walSegmentBytes == 0 || observed.walSegmentBytes != inventory.walSegmentBytes {
				return errUpdatePGSystem
			}
			for _, previous := range attempts {
				if isUpdatePGPermitRole(previous.Intent.Role) {
					return errUpdatePGSecond
				}
			}
		}
	case "in production", "in crash recovery", "starting up", "shutting down":
		if role != updatePGPermitRole(true) {
			return errUpdatePGDirty
		}
	default:
		return errUpdatePGControl
	}
	return nil
}

func checkUpdatePGPrevious(intent updatePermitIntent, departed []string, dir string, file []byte, attempts map[string]updatePermitObservation) error {
	recorded := 0
	if file != nil {
		lines := strings.SplitN(string(file), "\n", 4)
		pid, err := strconv.Atoi(lines[0])
		if err != nil || len(lines) < 3 || pid <= 1 || lines[1] != dir {
			return errUpdatePGForeign
		}
		recorded = pid
	}
	if _, exists := attempts[intent.Attempt]; exists {
		return errUpdatePGSecond
	}
	if intent.Role == updatePGPermitRole(true) && len(attempts) != len(departed) {
		return errUpdatePGForeign
	}
	matched := recorded == 0
	for name, prior := range attempts {
		if prior.State == updatePermitInvalid || (intent.Role == updatePGPermitRole(true) && !slices.Contains(departed, name)) {
			return errUpdatePGForeign
		}
		if !isUpdatePGPermitRole(prior.Intent.Role) {
			continue
		}
		if prior.Intent.Boot == intent.Boot && prior.Intent.Namespace != intent.Namespace {
			return errUpdatePGForeign
		}
		if prior.State < updatePermitBound {
			// An exact recovery departure proof already established that
			// an interrupted and unbound attempt never gained permission.
			if intent.Role == updatePGPermitRole(true) {
				continue
			}
			return errUpdatePGSecond
		}
		state, fd := openUpdateExitProcess(prior.Intent.Boot, intent.Boot, prior.Binding.PID, prior.Binding.Identity, processIdentity)
		if fd >= 0 {
			_ = unix.Close(fd)
		}
		if state != updateExitDeparted {
			return errUpdatePGSecond
		}
		matched = matched || prior.State == updatePermitPermitted && prior.Binding.PID == recorded
	}
	if !matched {
		return errUpdatePGForeign
	}
	return nil
}

// updatePGReadPID reads the file of the server that was just started. Until that
// server replaces it, the file can be the one that a killed server left; left
// holds those bytes, whose server checkUpdatePGCopy has proved to be gone.
func updatePGReadPID(raw, left []byte, dir string, pid int) (int64, error) {
	if left != nil && bytes.Equal(raw, left) {
		return 0, nil
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) > 1 && lines[0] != strconv.Itoa(pid) || len(lines) > 2 && lines[1] != dir {
		return 0, errUpdatePGReadyPID
	}
	if len(lines) < 9 || strings.TrimRight(lines[7], " ") != "ready" {
		return 0, nil
	}
	epoch, err := strconv.ParseInt(lines[2], 10, 64)
	if err != nil || epoch <= 0 || lines[3] != strconv.Itoa(updatePGPort) ||
		lines[4] != updatePGSocketRelative || lines[5] != "" {
		return 0, errUpdatePGReadyPID
	}
	return epoch, nil
}

// updatePGUnreadLimit is how many failed readings of postmaster.pid in a row
// end the wait for readiness.
const updatePGUnreadLimit = 20

func (s updateStore) waitUpdatePG(ctx context.Context, process updateLaunchedProcess, dir string, left []byte, socket *os.File, config *pgconn.Config, system string, recovering bool) (updatePGIncarnation, error) {
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	unread := 0
	for ctx.Err() == nil {
		if !updateProcessHolds(ctx, s) {
			if ctx.Err() != nil {
				return updatePGIncarnation{}, errUpdatePGReady
			}
			return updatePGIncarnation{}, errUpdateStoreScope
		}
		// A server that has ended never becomes ready. An unreadable identity proves no end.
		if birth, alive, err := processIdentity(process.PID); err == nil && (!alive || birth != process.Identity) {
			return updatePGIncarnation{}, errUpdatePGReady
		}
		name := filepath.Join(dir, "postmaster.pid")
		raw, err := readUpdateStoreBytes(ctx, name)
		if ctx.Err() != nil {
			return updatePGIncarnation{}, errUpdatePGReady
		}
		// A starting server removes, creates and rewrites this file. A reading it
		// cut across proves nothing; only a file that stays unreadable refuses.
		if err == nil || errors.Is(err, os.ErrNotExist) {
			unread = 0
		} else if unread++; unread == updatePGUnreadLimit {
			return updatePGIncarnation{}, errUpdatePGReadyPID
		}
		started := int64(0)
		if unread == 0 {
			if started, err = updatePGReadPID(raw, left, dir, process.PID); err != nil {
				return updatePGIncarnation{}, err
			}
		}
		if started != 0 {
			connectCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
			id, sqlStart, err := connectUpdatePG(connectCtx, socket, config, process, filepath.Join(filepath.Dir(filepath.Dir(dir)), updatePGConfigDir), system, recovering)
			cancel()
			if err == nil {
				next, nextErr := readUpdateStoreBytes(ctx, name)
				epoch, pidErr := updatePGReadPID(next, left, dir, process.PID)
				if nextErr != nil || pidErr != nil || epoch != started {
					return updatePGIncarnation{}, errUpdatePGReadyPID
				}
				if !updateProcessHolds(ctx, s) {
					return updatePGIncarnation{}, errUpdateStoreScope
				}
				return updatePGIncarnation{PID: process.PID, Birth: process.Identity, Started: sqlStart, Socket: id}, nil
			}
			if ctx.Err() == nil {
				return updatePGIncarnation{}, err
			}
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
		}
	}
	return updatePGIncarnation{}, errUpdatePGReady
}

func updatePGClientConfig(password string) (*pgconn.Config, error) {
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PG") {
			return nil, errUpdatePGLogin
		}
	}
	user, ok := updatePGRoleName(updatePGBootstrap)
	if !ok || password == "" {
		return nil, errUpdatePGLogin
	}
	// Supply a nonempty placeholder to prevent pgpass lookup. The private
	// credential is installed only into the parsed in-memory configuration.
	config, err := pgconn.ParseConfig("host=/private port=5432 user=" + user + " dbname=" + localDatabaseName +
		" password=placeholder sslmode=disable sslrootcert=''")
	if err != nil || config.Host != "/private" || config.Port != updatePGPort || config.User != user ||
		config.Database != localDatabaseName || config.TLSConfig != nil || len(config.Fallbacks) != 0 ||
		len(config.RuntimeParams) != 0 {
		return nil, errUpdatePGLogin
	}
	config.Password = password
	config.MaxProtocolMessageBodyLen = 16 << 10
	return config, nil
}

func updatePGSocketPath(dir *os.File) string {
	return "/proc/self/fd/" + strconv.FormatUint(uint64(dir.Fd()), 10) + "/" + updatePGSocketName
}

func updatePGSocket(dir *os.File) (updatePGSocketID, bool) {
	var st unix.Stat_t
	if unix.Fstatat(int(dir.Fd()), updatePGSocketName, &st, unix.AT_SYMLINK_NOFOLLOW) != nil ||
		st.Mode != unix.S_IFSOCK|0o700 || st.Uid != uint32(os.Geteuid()) {
		return updatePGSocketID{}, false
	}
	return updatePGSocketID{uint64(st.Dev), st.Ino}, true
}

func dialUpdatePG(ctx context.Context, dir *os.File, process updateLaunchedProcess) (net.Conn, updatePGSocketID, error) {
	id, ok := updatePGSocket(dir)
	if !ok {
		return nil, id, errUpdatePGPeer
	}
	dialer := net.Dialer{}
	if err := ctx.Err(); err != nil {
		return nil, id, err
	}
	conn, err := dialer.DialContext(ctx, "unix", updatePGSocketPath(dir))
	if err != nil {
		return nil, id, errUpdatePGPeer
	}
	raw, err := conn.(*net.UnixConn).SyscallConn()
	var cred *unix.Ucred
	if err == nil {
		err = raw.Control(func(fd uintptr) { cred, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) })
	}
	current, still := updatePGSocket(dir)
	birth, alive, birthErr := processIdentity(process.PID)
	if err != nil || cred == nil || int(cred.Pid) != process.PID || cred.Uid != uint32(os.Geteuid()) ||
		!still || id != current || birthErr != nil || !alive || birth != process.Identity {
		_ = conn.Close()
		return nil, id, errUpdatePGPeer
	}
	return conn, id, nil
}

func checkUpdatePGBackend(pid, postmaster int) bool {
	if pid <= 1 || pid == postmaster {
		return false
	}
	birth, alive, err := processIdentity(pid)
	status, readErr := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	uid := strconv.Itoa(os.Geteuid())
	uids, parent := statusField(status, "Uid"), statusField(status, "PPid")
	after, still, afterErr := processIdentity(pid)
	return err == nil && readErr == nil && afterErr == nil && alive && still && birth == after &&
		len(uids) == 4 && uids[0] == uid && uids[1] == uid && len(parent) == 1 && parent[0] == strconv.Itoa(postmaster)
}

func connectUpdatePG(ctx context.Context, dir *os.File, config *pgconn.Config, process updateLaunchedProcess, profile, system string, recovering bool) (updatePGSocketID, int64, error) {
	var started int64
	id, err := withUpdatePGSession(ctx, dir, config, process, func(session *pgconn.PgConn) error {
		results, err := session.Exec(ctx, `SELECT system_identifier::pg_catalog.text, pg_catalog.current_setting('config_file'),
		pg_catalog.current_setting('hba_file'), pg_catalog.current_setting('ident_file'),
		(NOT EXISTS (SELECT FROM pg_catalog.pg_settings WHERE sourcefile IS NOT NULL AND sourcefile <> pg_catalog.current_setting('config_file')))::pg_catalog.text,
		(extract(epoch FROM pg_catalog.pg_postmaster_start_time()) * 1000000)::bigint::text
		FROM pg_catalog.pg_control_system()`).ReadAll()
		if err != nil || len(results) != 1 || len(results[0].Rows) != 1 {
			return errUpdatePGSystem
		}
		started, err = checkUpdatePGStartup(results[0].Rows[0], profile, system, recovering)
		return err
	})
	return id, started, err
}

func checkUpdatePGStartup(row [][]byte, profile, system string, recovering bool) (int64, error) {
	if len(row) != 6 || string(row[0]) != system {
		return 0, errUpdatePGSystem
	}
	if string(row[1]) != filepath.Join(profile, updatePGMain) || string(row[2]) != filepath.Join(profile, updatePGHBAName(recovering)) ||
		string(row[3]) != filepath.Join(profile, updatePGIdent) || string(row[4]) != "true" {
		return 0, errUpdatePGConfig
	}
	started, err := strconv.ParseInt(string(row[5]), 10, 64)
	if err != nil || started <= 0 {
		return 0, errUpdatePGReadyPID
	}
	return started, nil
}

func withUpdatePGSession(ctx context.Context, dir *os.File, config *pgconn.Config, process updateLaunchedProcess, use func(*pgconn.PgConn) error) (updatePGSocketID, error) {
	conn, id, err := dialUpdatePG(ctx, dir, process)
	if err != nil {
		return id, err
	}
	defer func() { _ = conn.Close() }()
	config = config.Copy()
	var used atomic.Bool
	config.DialFunc = func(context.Context, string, string) (net.Conn, error) {
		if used.Swap(true) || ctx.Err() != nil {
			return nil, errUpdatePGLogin
		}
		return conn, nil
	}
	session, err := pgconn.ConnectConfig(ctx, config)
	if err != nil {
		return id, errUpdatePGLogin
	}
	defer func() { _ = session.Close(ctx) }()
	if !checkUpdatePGBackend(int(session.PID()), process.PID) {
		return id, errUpdatePGBackend
	}
	if err := use(session); err != nil {
		return id, err
	}
	current, still := updatePGSocket(dir)
	birth, alive, err := processIdentity(process.PID)
	if !still || id != current || err != nil || !alive || birth != process.Identity ||
		!checkUpdatePGBackend(int(session.PID()), process.PID) {
		return id, errUpdatePGBackend
	}
	return id, nil
}
