package localcell

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"golang.org/x/sys/unix"
)

const (
	updateProcessHelperArgument            = "--localcell-update-exec"
	updateMigratorPermitRole               = probe.MigratorRole
	updateProcessMaxBytes                  = 64 << 10
	updateProcessLogName                   = "postgres.log"
	updateProcessLogLimit                  = 1 << 20
	errUpdateProcess            fixedCause = "update_process_launch"
	errUpdateProcessUnverified  fixedCause = "update_process_permitted_not_verified"
	errUpdateProcessLog         fixedCause = "update_process_log"
	errUpdateProcessNaturalExit fixedCause = "update_process_natural_exit"
)

type updateLaunchedProcess struct {
	Handle            *os.File
	PID               int
	Identity, Attempt string
	proofBinding      probe.Binding
	intent            updatePermitIntent
	timeout           time.Duration
	completion        *updateProcessCompletion
}

// The sole waiter publishes err by closing done after finishing the log.
type updateProcessCompletion struct {
	done chan struct{}
	err  error
}

type updateProcessProof struct {
	file      *os.File
	candidate probe.Candidate
	challenge string
}

func (i updatePermitIntent) updateProofBinding(candidate probe.Candidate, challenge string) probe.Binding {
	// The immutable, single-use attempt names the instance before exec. The
	// verifier joins it to the live PID and birth in the durable binding.
	return probe.Binding{Installation: i.Scope.Installation, Operation: i.Scope.Operation, Generation: uint64(i.Scope.Generation),
		Attempt: i.Attempt, Challenge: challenge, Candidate: candidate,
		Process: probe.Process{Role: i.Role, Image: updateProgressDigest([]byte(i.Program + "\x00" + i.ProgramDigest)), Instance: i.Attempt}}
}

type updateProcessReady struct {
	PID      int
	Identity string
	Dev, Ino uint64
}

type updateProcessGrant struct {
	Permission string
	Args, Env  []string
}

type updateProcessLog struct {
	file *os.File
	left int
}

func openUpdateProcessLog(dir string) (*updateProcessLog, error) {
	operation, err := unix.Openat2(unix.AT_FDCWD, dir, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return nil, errUpdateProcessLog
	}
	defer func() { _ = unix.Close(operation) }()
	fd, err := unix.Openat(operation, updateProcessLogName,
		unix.O_WRONLY|unix.O_CREAT|unix.O_APPEND|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0o600)
	if err != nil {
		return nil, errUpdateProcessLog
	}
	file := os.NewFile(uintptr(fd), updateProcessLogName)
	info, err := file.Stat()
	if err != nil || !privateUpdateLockFile(info) || info.Size() > updateProcessLogLimit {
		_ = file.Close()
		return nil, errUpdateProcessLog
	}
	return &updateProcessLog{file: file, left: updateProcessLogLimit - int(info.Size())}, nil
}

// Both streams share a single exec copier. Keep draining after the cap so a
// long diagnostic cannot block the postmaster or close its output pipe.
func (log *updateProcessLog) Write(p []byte) (int, error) {
	if n := min(log.left, len(p)); n > 0 {
		written, err := log.file.Write(p[:n])
		log.left -= written
		if err != nil {
			return written, err
		}
	}
	return len(p), nil
}

func readUpdateProcessMessage(r io.Reader, message any, limit int64) bool {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	return err == nil && int64(len(raw)) <= limit && decodeUpdatePermit(raw, message)
}

func updateProcessHolds(ctx context.Context, s updateStore) bool {
	op := updateOperation(ctx)
	return s.checkUpdateStore(op) && s.hold.RevalidatePair(op, s.cell.cfg.Root) == nil && ctx.Err() == nil
}

func validUpdateProcessPath(program string) bool {
	return filepath.IsAbs(program) && filepath.Clean(program) == program
}

func buildUpdateProcessArgv(program string, args []string) ([]string, error) {
	if !validUpdateProcessPath(program) {
		return nil, errUpdateProcess
	}
	return append([]string{program}, args...), nil
}

// Launch consumes proof. The caller owns any pidfd returned, even on error.
func launchUpdateProcess(ctx context.Context, s updateStore, intent updatePermitIntent, args, environment []string, proof *updateProcessProof, cut func(string, updateLaunchedProcess)) (updateLaunchedProcess, error) {
	p := updateLaunchedProcess{Attempt: intent.Attempt}
	var proofFile *os.File
	var proofBinding probe.Binding
	if proof != nil {
		proofFile = proof.file
		defer func() { _ = proofFile.Close() }()
		if proofFile == nil || proof.candidate.Identity != intent.Scope.Candidate || proof.challenge == "" {
			return p, errUpdateProcess
		}
		proofBinding = intent.updateProofBinding(proof.candidate, proof.challenge)
	}
	if len(args) == 0 || !validUpdateProcessPath(args[0]) {
		return p, errUpdateProcess
	}
	step := func(name string) {
		if cut != nil {
			cut(name, p)
		}
	}
	grant := updateProcessGrant{Permission: intent.ProgramDigest, Args: args, Env: environment}
	var size int
	for _, values := range [][]string{args, environment} {
		for _, value := range values {
			if len(value) >= updateProcessMaxBytes-size || !utf8.ValidString(value) || strings.ContainsRune(value, 0) {
				return p, errUpdateProcess
			}
			size += len(value) + 1
		}
	}
	packet, err := json.Marshal(grant)
	if err != nil || len(packet) > updateProcessMaxBytes {
		return p, errUpdateProcess
	}
	intent.ParentPID = os.Getpid()
	identity, alive, err := processIdentity(intent.ParentPID)
	if err != nil || !alive {
		return p, errUpdateProcess
	}
	intent.ParentIdentity = identity
	intent.Namespace, err = os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return p, errUpdateProcess
	}
	if err := s.beginUpdatePermit(ctx, intent); err != nil {
		return p, err
	}
	step("intent")
	if !updateProcessHolds(ctx, s) {
		return p, errUpdateStoreScope
	}
	step("held")
	launchCtx, cancel := context.WithTimeout(ctx, s.cell.cfg.Timeout)
	defer cancel()
	deadline, _ := launchCtx.Deadline()
	input, permit, err := os.Pipe()
	if err != nil {
		return p, errUpdateProcess
	}
	defer func() { _ = input.Close(); _ = permit.Close() }()
	ready, output, err := os.Pipe()
	if err != nil {
		return p, errUpdateProcess
	}
	defer func() { _ = ready.Close(); _ = output.Close() }()
	if ready.SetReadDeadline(deadline) != nil || permit.SetWriteDeadline(deadline) != nil {
		return p, errUpdateProcess
	}
	pidfd := -1
	cmd := exec.Command("/proc/self/exe", updateProcessHelperArgument, s.cell.cfg.Root, intent.Scope.Operation, intent.Attempt)
	// A nil proof leaves descriptor 3 closed. The helper's ready pipe uses 4.
	cmd.Env, cmd.Stdin, cmd.ExtraFiles = []string{}, input, []*os.File{proofFile, output}
	cmd.Dir = s.cell.path("journal", "updates", intent.Scope.Operation)
	cmd.SysProcAttr = &syscall.SysProcAttr{PidFD: &pidfd, Setpgid: true}
	var log *updateProcessLog
	if isUpdatePGPermitRole(intent.Role) {
		if !updateProcessHolds(launchCtx, s) {
			return p, errUpdateStoreScope
		}
		log, err = openUpdateProcessLog(cmd.Dir)
		if err != nil {
			return p, err
		}
		cmd.Stdout, cmd.Stderr = log, log
		step("logged")
	}
	closeLog := func() {
		if log != nil {
			_ = log.file.Close()
		}
	}
	if !updateProcessHolds(launchCtx, s) {
		closeLog()
		return p, errUpdateStoreScope
	}
	if cmd.Start() != nil {
		closeLog()
		return p, errUpdateProcess
	}
	completion := &updateProcessCompletion{done: make(chan struct{})}
	p.completion = completion
	p.timeout = s.cell.cfg.Timeout
	p.PID = cmd.Process.Pid
	go func() {
		completion.err = cmd.Wait()
		closeLog()
		close(completion.done)
	}()
	_ = proofFile.Close()
	_ = input.Close()
	_ = output.Close()
	if pidfd < 0 {
		return p, errUpdateProcess
	}
	p.Handle = os.NewFile(uintptr(pidfd), "update process")
	step("started")
	var child updateProcessReady
	if !readUpdateProcessMessage(ready, &child, 512) || child.PID != p.PID {
		return p, errUpdateProcess
	}
	p.Identity = child.Identity
	step("opened")
	intentBytes, _ := json.Marshal(intent)
	binding, err := s.writeUpdatePermit(launchCtx, intent, updatePermitBinding{Intent: updateProgressDigest(intentBytes), PID: p.PID, Identity: p.Identity})
	if err != nil {
		return p, err
	}
	step("bound")
	if !updateProcessHolds(launchCtx, s) {
		return p, errUpdateStoreScope
	}
	step("rechecked")
	if launchCtx.Err() != nil {
		return p, errUpdateProcessUnverified
	}
	grant.Permission, err = s.writeUpdatePermit(launchCtx, intent, updatePermitPermission{Binding: binding})
	if err != nil {
		return p, errUpdateProcessUnverified
	}
	if isUpdatePGPermitRole(intent.Role) {
		s.hold.mu.Lock()
		s.hold.privatePGPermission = grant.Permission
		s.hold.mu.Unlock()
	}
	step("permitted")
	packet, _ = json.Marshal(grant)
	if !updateProcessHolds(launchCtx, s) {
		return p, errUpdateStoreScope
	}
	if n, err := permit.Write(packet); err != nil || n != len(packet) || permit.Close() != nil {
		return p, errUpdateProcessUnverified
	}
	step("released")
	if !observeUpdateProcess(launchCtx, p, child) {
		return p, errUpdateProcessUnverified
	}
	step("verified")
	if !updateProcessHolds(launchCtx, s) {
		return p, errUpdateProcessUnverified
	}
	p.proofBinding = proofBinding
	p.intent = intent
	return p, nil
}

func (p updateLaunchedProcess) waitUpdateNaturalExit(ctx context.Context) error {
	if p.completion == nil || p.completion.done == nil {
		return errUpdateProcessNaturalExit
	}
	waitCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	select {
	case <-waitCtx.Done():
	case <-p.completion.done:
	}
	if err := waitCtx.Err(); err != nil {
		return err
	}
	if p.completion.err != nil {
		return errUpdateProcessNaturalExit
	}
	return nil
}

func observeUpdateProcess(ctx context.Context, p updateLaunchedProcess, child updateProcessReady) bool {
	exe := "/proc/" + strconv.Itoa(p.PID) + "/exe"
	fds := []unix.PollFd{{Fd: int32(p.Handle.Fd()), Events: unix.POLLIN}}
	for ctx.Err() == nil {
		identity, alive, err := processIdentity(p.PID)
		var image unix.Stat_t
		matches := err == nil && alive && identity == p.Identity && unix.Stat(exe, &image) == nil &&
			uint64(image.Dev) == child.Dev && image.Ino == child.Ino
		n, err := unix.Poll(fds, 5)
		if err == unix.EINTR {
			continue // A signal to this program says nothing about the child.
		}
		if matches || err != nil || n != 0 {
			return matches && err == nil && n == 0
		}
	}
	return false
}

// Send only the grant whose binding the launch verifier receives.
func (p updateLaunchedProcess) sendUpdateProofGrant(ctx context.Context, line *probe.UpdateLink, grant probe.Grant) error {
	return line.SendGrant(ctx, grant, func(dev, ino uint64) bool {
		return p.verifyUpdateProofPeer(grant.Binding, dev, ino)
	})
}

func (p updateLaunchedProcess) checkUpdateProofEndpoint(ctx context.Context, line *probe.UpdateLink, binding probe.Binding) error {
	return line.VerifyEndpoint(ctx, func(dev, ino uint64) bool {
		return p.verifyUpdateProofPeer(binding, dev, ino)
	})
}

func (p updateLaunchedProcess) sendUpdateMigrationGrant(ctx context.Context, line *probe.UpdateLink, grant probe.Grant, order update.MigrationOrder) error {
	return line.SendMigrationGrant(ctx, grant, order, func(dev, ino uint64) bool {
		return p.verifyUpdateProofPeer(grant.Binding, dev, ino)
	})
}

type updateMigrationLine struct{ line *probe.UpdateLink }

func (l updateMigrationLine) receiveUpdateMigrationAnswer(ctx context.Context) (update.MigrationAnswer, error) {
	return l.line.ReceiveMigrationAnswer(ctx)
}

func (l updateMigrationLine) closeUpdateMigrationLine() {
	_ = l.line.Close()
}

type updateMigrationExchange struct {
	updateMigrationLine
	grant             probe.Grant
	order             update.MigrationOrder
	proof             updateProcessProof
	argv, environment []string
}

func buildUpdateMigrationOrder(intent updatePermitIntent, root, account, password string, inc updatePGIncarnation, directory *os.File,
	migration update.MigrationRange, deadline, hold time.Time) (updateMigrationExchange, error) {
	var dir unix.Stat_t
	if directory == nil || unix.Fstat(int(directory.Fd()), &dir) != nil {
		return updateMigrationExchange{}, errUpdateMigration
	}
	challenge, err := id.New("challenge")
	if err != nil {
		return updateMigrationExchange{}, errUpdateMigration
	}
	role, _ := updatePGRoleName(updatePGMigrator)
	candidate := probe.Candidate{Identity: intent.Scope.Candidate, Database: localDatabaseName, Role: role,
		DefaultAccount: account, Marker: probe.Marker(updateSQLMarker(intent.Scope))}
	grant := probe.Grant{Binding: intent.updateProofBinding(candidate, challenge), Expires: deadline.UTC()}
	connection := probe.ProgramConnection{Directory: filepath.Join(root, intent.Endpoint), Device: uint64(dir.Dev), Inode: dir.Ino,
		Socket: updatePGSocketName, Password: []byte(password), PostmasterPID: inc.PID, PostmasterCreation: inc.Birth, PostmasterStart: inc.Started}
	args, environment, order, err := probe.BuildMigrationOrder(grant, hold, connection, migration, []string{"LC_ALL=C", "LANG=C"})
	if err != nil {
		return updateMigrationExchange{}, errUpdateMigration
	}
	argv, err := buildUpdateProcessArgv(filepath.Join(root, intent.Program), args)
	if err != nil {
		return updateMigrationExchange{}, errUpdateMigration
	}
	line, child, err := probe.NewLink()
	if err != nil {
		return updateMigrationExchange{}, errUpdateMigration
	}
	return updateMigrationExchange{updateMigrationLine{line}, grant, order, updateProcessProof{child, candidate, challenge}, argv, environment}, nil
}

// This checks the order, the live launch handle and the inherited endpoint after exec.
func (p updateLaunchedProcess) verifyUpdateProofPeer(binding probe.Binding, dev, ino uint64) bool {
	if p.proofBinding == (probe.Binding{}) || binding != p.proofBinding {
		return false
	}
	control, err := p.Handle.SyscallConn()
	if err != nil {
		return false
	}
	var verified bool
	return control.Control(func(fd uintptr) {
		pid := strconv.Itoa(p.PID)
		info, err := os.ReadFile("/proc/self/fdinfo/" + strconv.FormatUint(uint64(fd), 10))
		if err != nil || !strings.Contains(string(info), "\nPid:\t"+pid+"\n") {
			return
		}
		identity, alive, err := processIdentity(p.PID)
		var endpoint unix.Stat_t
		if err != nil || !alive || identity != p.Identity || unix.Stat("/proc/"+pid+"/fd/3", &endpoint) != nil ||
			endpoint.Mode&unix.S_IFMT != unix.S_IFSOCK || uint64(endpoint.Dev) != dev || endpoint.Ino != ino {
			return
		}
		n, err := pollUpdateNow([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}})
		verified = err == nil && n == 0
	}) == nil && verified
}

func runUpdateProcessHelper(ctx context.Context, root, operation, attempt string) {
	for _, fd := range []int{int(os.Stdin.Fd()), 4} {
		var pipe unix.Stat_t
		if unix.Fstat(fd, &pipe) != nil || pipe.Mode&unix.S_IFMT != unix.S_IFIFO {
			return
		}
	}
	seen := readUpdatePermit(ctx, root, updatePermitScope{Operation: operation}, attempt)
	if seen.State != updatePermitIntentOnly {
		return
	}
	tree, err := unix.Openat2(unix.AT_FDCWD, root, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return
	}
	fd, err := unix.Openat2(tree, seen.Intent.Program, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOCTTY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_XDEV,
	})
	_ = unix.Close(tree)
	if err != nil {
		return
	}
	image := os.NewFile(uintptr(fd), "update executable")
	defer func() { _ = image.Close() }()
	var file, self unix.Stat_t
	if unix.Fstat(int(image.Fd()), &file) != nil || file.Mode&unix.S_IFMT != unix.S_IFREG ||
		unix.Stat("/proc/self/exe", &self) != nil || (file.Dev == self.Dev && file.Ino == self.Ino) {
		return
	}
	pid := os.Getpid()
	identity, alive, err := processIdentity(pid)
	if err != nil || !alive {
		return
	}
	ready := os.NewFile(4, "update identity")
	raw, _ := json.Marshal(updateProcessReady{pid, identity, uint64(file.Dev), file.Ino})
	_, err = ready.Write(raw)
	if ready.Close() != nil || err != nil {
		return
	}
	var grant updateProcessGrant
	if !readUpdateProcessMessage(os.Stdin, &grant, updateProcessMaxBytes) || os.Stdin.Close() != nil {
		return
	}
	permit := readUpdatePermit(ctx, root, seen.Intent.Scope, attempt)
	if permit.State != updatePermitPermitted || permit.Intent != seen.Intent ||
		permit.PermissionDigest != grant.Permission || permit.Binding.PID != pid || permit.Binding.Identity != identity {
		return
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, image); err == nil && hex.EncodeToString(hash.Sum(nil)) == seen.Intent.ProgramDigest {
		execUpdateProcess(image, grant)
	}
}

func execUpdateProcess(image *os.File, grant updateProcessGrant) {
	if len(grant.Args) != 0 {
		// Procfs resolves this name through the live close-on-exec descriptor.
		_ = syscall.Exec("/proc/self/fd/"+strconv.FormatUint(uint64(image.Fd()), 10), grant.Args, grant.Env)
		runtime.KeepAlive(image)
	}
}
