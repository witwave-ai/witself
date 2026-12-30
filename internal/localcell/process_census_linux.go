//go:build linux

package localcell

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const (
	// processCensusPasses is how many passes in a row must find nothing. A
	// process that lives through a whole pass is read, so a pass misses only an
	// installation whose last process starts a successor and ends meanwhile. Under
	// the locks the longest such row is pg_ctl, postgres (the same process as the
	// shell before it) and a child of postgres: two successions, which can hide
	// from two passes and not from three.
	processCensusPasses = 3
	// processCensusLimit is above the 6 MiB that the kernel admits as arguments.
	processCensusLimit = 8 << 20
	// processInitialNamespace is the kernel's fixed name (PID_NS_INIT_INO) of the
	// process namespace that contains every other one.
	processInitialNamespace = "pid:[4026531836]"
)

type censusAnswer string

const (
	censusEmpty   censusAnswer = "empty"
	censusFound   censusAnswer = "found"
	censusUnknown censusAnswer = "unknown"

	censusFactInside   = "inside"   // the command itself was started from a folder of the installation
	censusFactFolder   = "folder"   // works in a folder of the installation
	censusFactProgram  = "program"  // runs a program of the installation
	censusFactArgument = "argument" // names the installation on its command line

	censusReasonProc       = "proc_unavailable"
	censusReasonNamespace  = "process_namespace"
	censusReasonRestricted = "proc_restricted"
	censusReasonProcess    = "process_unreadable"
	censusReasonPrivileged = "process_privileged" // it may do more than the command, which can be so in another kind of session
)

// censusResult never carries a path or a command line. Found has PID, Identity
// and Fact; unknown has Reason, and PID if one process could not be judged.
type censusResult struct {
	Answer                 censusAnswer
	PID                    int
	Identity, Fact, Reason string
}

// processCensusReader is all that the census asks of the system.
type processCensusReader interface {
	processes() ([]os.DirEntry, error)
	read(path string) ([]byte, error) // at most one byte past the limit
	link(path string) (string, error)
	linkOwner(path string) (uint32, error)
	identity(pid int) (string, bool, error)
}

type processSurvey struct {
	proc   processCensusReader
	root   string
	uid    uint32
	self   int
	owned  Binaries       // the programs of the cell, which may lie outside the root
	family map[int]string // the command and its callers, by identity

	updatePostgres map[int]updatePermitObservation // scoped restricted departure only
}

// processCensus says whether a program of this installation still runs or is
// being started: a process of this user that works in the root, runs a program
// from it or names it on its command line. It only reads. The caller holds the
// host lock and both operation locks, and this function does not check that:
// without them a host, a command or a repair can start a program behind the
// answer. The locks also exclude a child between its fork and its exec, which
// still holds copies of them.
func (c *Cell) processCensus(ctx context.Context) (censusResult, error) {
	return c.processSurvey(processCensusProc{}).run(ctx)
}

func (c *Cell) processSurvey(proc processCensusReader) *processSurvey {
	return &processSurvey{proc: proc, root: c.cfg.Root, uid: uint32(os.Geteuid()), self: os.Getpid(), owned: c.cfg.Binaries}
}

func (s *processSurvey) run(ctx context.Context) (censusResult, error) {
	return s.runWithHold(ctx, nil)
}

func (s *processSurvey) runWithHold(ctx context.Context, checkHold func(context.Context) error) (censusResult, error) {
	if checkHold != nil {
		if err := checkHold(ctx); err != nil {
			return censusResult{}, err
		}
	}
	if reason := s.blind(); reason != "" {
		return censusResult{Answer: censusUnknown, Reason: reason}, nil
	}
	result, err := s.excludeFamily(ctx)
	for pass := 0; pass < processCensusPasses && err == nil && result.Answer == censusEmpty; pass++ {
		if checkHold != nil {
			if err := checkHold(ctx); err != nil {
				return censusResult{}, err
			}
		}
		result, err = s.pass(ctx)
	}
	if checkHold != nil {
		err = errors.Join(err, checkHold(ctx))
	}
	return result, err
}

// runUpdatePass checks the operation's private root after the permit
// observations, with as many complete passes as the source's own census: one
// list can miss a program that another one starts while it is read. Only this
// coordinator may be excluded, even if another process that names the operation
// is its parent or child.
func (s *processSurvey) runUpdatePass(ctx context.Context) (result censusResult, err error) {
	if _, reason := s.updateNamespace(); reason != "" {
		return censusResult{Answer: censusUnknown, Reason: reason}, nil
	}
	identity, alive, err := s.proc.identity(s.self)
	if err != nil || !alive || identity == "" {
		return censusResult{Answer: censusUnknown, PID: s.self, Reason: censusReasonProcess}, nil
	}
	s.family = map[int]string{s.self: identity}
	for range processCensusPasses {
		if result, err = s.pass(ctx); err != nil || result.Answer != censusEmpty {
			break
		}
	}
	return result, err
}

func (s *processSurvey) updateNamespace() (string, string) {
	namespace, err := s.proc.link("/proc/self/ns/pid")
	if err != nil || !validUpdatePermitNamespace(namespace) {
		return "", censusReasonProc
	}
	status, err := s.proc.read("/proc/self/status")
	if err != nil || !slices.Equal(statusField(status, "NSpid"), []string{strconv.Itoa(s.self)}) {
		return "", censusReasonNamespace // the mount must name PIDs in this namespace
	}
	if _, err := s.proc.read("/proc/1/status"); err != nil || !s.unrestrictedUpdateProc() {
		return "", censusReasonRestricted
	}
	return namespace, ""
}

func (s *processSurvey) unrestrictedUpdateProc() bool {
	info, err := s.proc.read("/proc/self/mountinfo")
	if err != nil || len(info) > processCensusLimit {
		return false
	}
	found := false
	for line := range bytes.Lines(info) {
		left, right, _ := bytes.Cut(line, []byte(" - "))
		mount, fs := bytes.Fields(left), bytes.Fields(right)
		if len(mount) < 5 || string(mount[4]) != "/proc" {
			continue
		}
		if len(fs) != 3 || string(fs[0]) != "proc" || string(mount[3]) != "/" {
			return false
		}
		for option := range strings.SplitSeq(string(fs[2]), ",") {
			if value, ok := strings.CutPrefix(option, "hidepid="); ok && value != "off" && value != "0" {
				return false
			}
		}
		found = true
	}
	return found
}

// blind names the reason why /proc cannot show every process of this user. A
// nested process namespace shows only its own. hidepid hides or closes the
// processes of other users, and with them those of this user that are not
// dumpable. Process 1 always exists and is root's, so it shows that.
func (s *processSurvey) blind() string {
	if namespace, err := s.proc.link("/proc/self/ns/pid"); err != nil {
		return censusReasonProc
	} else if namespace != processInitialNamespace {
		return censusReasonNamespace
	}
	if _, err := s.proc.read("/proc/1/status"); err != nil {
		return censusReasonRestricted
	}
	return ""
}

// excludeFamily keeps the command and its callers out of the count, up to the
// first caller that is foreign: the program may come from the installation, and a
// script around it may name the root. One that works inside the root is answered.
func (s *processSurvey) excludeFamily(ctx context.Context) (censusResult, error) {
	s.family = map[int]string{}
	for pid := s.self; pid > 0; {
		seen, parent, err := s.look(ctx, pid)
		switch {
		case err != nil:
			return seen, err
		case seen.Fact == censusFactFolder:
			seen.Fact = censusFactInside
			return seen, nil
		case seen.Answer != censusFound && pid != s.self:
			parent = 0
		}
		s.family[pid], pid = seen.Identity, parent
	}
	return censusResult{Answer: censusEmpty}, nil
}

// pass reads every process once. A process that belongs here outweighs one that
// cannot be judged. A list without the command itself is not the whole list.
func (s *processSurvey) pass(ctx context.Context) (censusResult, error) {
	entries, listErr := s.proc.processes()
	result, complete := censusResult{Answer: censusEmpty}, false
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		seen, parent, err := s.look(ctx, pid)
		switch {
		case err != nil || seen.Answer == censusFound && s.family[pid] != seen.Identity && !s.isUpdatePostgres(seen, parent):
			return seen, err
		case pid == s.self:
			complete = true
		case seen.Answer == censusUnknown && result.Answer == censusEmpty:
			result = seen
		}
	}
	if listErr != nil || !complete {
		return censusResult{Answer: censusUnknown, Reason: censusReasonProc}, nil
	}
	return result, nil
}

func (s *processSurvey) isUpdatePostgres(seen censusResult, parent int) bool {
	if pg, ok := s.updatePostgres[seen.PID]; ok && pg.Binding.Identity == seen.Identity {
		return true
	}
	pg, ok := s.updatePostgres[parent]
	if !ok {
		return false
	}
	exe, err := s.proc.link("/proc/" + strconv.Itoa(seen.PID) + "/exe")
	parentExe, parentErr := s.proc.link("/proc/" + strconv.Itoa(parent) + "/exe")
	birth, live, birthErr := s.proc.identity(parent)
	childBirth, childLive, childErr := s.proc.identity(seen.PID)
	return err == nil && exe != "" && parentErr == nil && exe == parentExe &&
		birthErr == nil && live && birth == pg.Binding.Identity && childErr == nil && childLive && childBirth == seen.Identity
}

// look judges the process with this number and names its parent. It is empty for
// a foreign process and for one that has ended. A fact and the identity must be of
// one process, so a number that has a new owner after the reads is read again.
func (s *processSurvey) look(ctx context.Context, pid int) (censusResult, int, error) {
	dir, unknown := "/proc/"+strconv.Itoa(pid), censusResult{Answer: censusUnknown, PID: pid, Reason: censusReasonProcess}
	for {
		if err := ctx.Err(); err != nil {
			return censusResult{}, 0, err
		}
		status, err := s.proc.read(dir + "/status")
		ours, parent, ok := s.owner(status)
		if processGone(err) || err == nil && ok && !ours {
			return censusResult{Answer: censusEmpty}, 0, nil
		}
		identity, alive, identityErr := s.proc.identity(pid)
		if err != nil || !ok || identityErr != nil {
			return unknown, 0, nil
		}
		fact, reason := s.facts(dir, status)
		after, still, err := s.proc.identity(pid)
		switch {
		case err != nil:
			return unknown, 0, nil
		case still && after != identity:
		case alive && fact != "":
			return censusResult{Answer: censusFound, PID: pid, Identity: identity, Fact: fact}, parent, nil
		case still && reason != "":
			unknown.Reason = reason
			return unknown, 0, nil
		default:
			return censusResult{Answer: censusEmpty}, parent, nil
		}
	}
}

// owner reads from a status file whether its real or effective user is this one.
func (s *processSurvey) owner(status []byte) (ours bool, parent int, ok bool) {
	uids, parents, uid := statusField(status, "Uid"), statusField(status, "PPid"), strconv.FormatUint(uint64(s.uid), 10)
	if len(uids) != 4 || len(parents) != 1 {
		return false, 0, false
	}
	parent, err := strconv.Atoi(parents[0])
	return uids[0] == uid || uids[1] == uid, parent, err == nil
}

// statusField reads a line; the kernel escapes a line end in a program's name.
func statusField(status []byte, key string) []string {
	_, rest, _ := bytes.Cut(status, []byte("\n"+key+":"))
	line, _, _ := bytes.Cut(rest, []byte("\n"))
	return strings.Fields(string(line))
}

// privileged proves why links of this user are refused: nobody may look into a
// process whose permitted capabilities are not all his own. The manager of a login
// session is one, systemd --user with CAP_WAKE_ALARM; what it starts is not.
func (s *processSurvey) privileged(status []byte) bool {
	own, err := s.proc.read("/proc/" + strconv.Itoa(s.self) + "/status")
	theirs, known := permittedCapabilities(status)
	ours, ownKnown := permittedCapabilities(own)
	return err == nil && known && ownKnown && theirs&^ours != 0
}

func permittedCapabilities(status []byte) (uint64, bool) {
	set, err := strconv.ParseUint(strings.Join(statusField(status, "CapPrm"), " "), 16, 64)
	return set, err == nil
}

// facts judges a process of this user. The working folder names all that the
// installation starts, also through an exec and after postgres has replaced its
// command line. The program names what was started from elsewhere, and the
// arguments a postgres that has not entered its folder yet. Open files, mapped
// files and the root folder cost more and name nothing that these leave out.
func (s *processSurvey) facts(dir string, status []byte) (fact, reason string) {
	closed := false
	for _, link := range []struct{ name, fact string }{{"/cwd", censusFactFolder}, {"/exe", censusFactProgram}} {
		// The kernel marks a deleted name at its end, which leaves it in the root.
		text, judged := s.link(dir + link.name)
		if s.inside(text) {
			return link.fact, ""
		}
		closed = closed || !judged
	}
	// Every user can read a command line, so it also judges hidden links.
	command, err := s.proc.read(dir + "/cmdline")
	complete := err == nil && len(command) <= processCensusLimit
	switch {
	case s.named(command):
		return censusFactArgument, ""
	case closed && !s.privileged(status):
		return "", censusReasonProcess
	case closed && (!complete || !s.foreign(command)):
		return "", censusReasonPrivileged
	case !complete && !processGone(err):
		return "", censusReasonProcess
	}
	return "", ""
}

// foreign excludes a privileged process by its command line, which names nothing
// of the cell. All that a cell starts names the root in an argument or has the
// absolute path of one of its programs as the first, until postgres puts a title
// in its place. So a title, a relative name and an empty line exclude nothing.
func (s *processSurvey) foreign(command []byte) bool {
	argument, _, _ := bytes.Cut(command, []byte{0})
	first := string(argument)
	return bytes.HasSuffix(command, []byte{0}) && filepath.IsAbs(first) &&
		filepath.Dir(first) != filepath.Clean(s.owned.PostgresDir) && first != s.owned.Server && first != s.owned.Worker
}

// link reads a link of a process of this user, or nothing when it ends or is not
// dumpable, like (sd-pam), an sshd session or ssh-agent. The kernel refuses those
// links and shows them as root's. That excludes the process: the exec of a readable
// program without set-ID bits makes it dumpable, and no program of an installation
// turns that off. A refused link of this user stays open; an exec can come between.
func (s *processSurvey) link(path string) (text string, judged bool) {
	for range 3 {
		text, err := s.proc.link(path)
		if err == nil || processGone(err) {
			return text, true
		}
		if uid, err := s.proc.linkOwner(path); err == nil && uid != s.uid {
			return "", true
		}
	}
	return "", false
}

// named says whether an argument is a path in the root or carries one, quoted as
// in the shell command of pg_ctl or behind an option.
func (s *processSurvey) named(command []byte) bool {
	for argument := range bytes.SplitSeq(command, []byte{0}) {
		// The root of an installation may contain the first two marks, not the last.
		parts := bytes.FieldsFunc(argument, func(r rune) bool { return r == '\'' || r == '=' })
		for _, part := range append(parts, bytes.Split(argument, []byte(`"`))...) {
			if bytes.HasPrefix(part, []byte("-")) {
				part = part[max(0, bytes.IndexByte(part, '/')):]
			}
			if s.inside(filepath.Clean(string(part))) {
				return true
			}
		}
	}
	return false
}

// inside compares by folder parts; the root is a physical, clean path.
func (s *processSurvey) inside(path string) bool {
	return path == s.root || strings.HasPrefix(path, s.root+"/")
}

// processGone is how /proc says that a process ended before or during a read.
func processGone(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

// processCensusProc reads the /proc of this system.
type processCensusProc struct{}

func (processCensusProc) processes() ([]os.DirEntry, error) { return os.ReadDir("/proc") }

func (processCensusProc) read(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(io.LimitReader(f, processCensusLimit+1))
}

func (processCensusProc) link(path string) (string, error) { return os.Readlink(path) }

func (processCensusProc) linkOwner(path string) (uint32, error) {
	var file syscall.Stat_t
	err := syscall.Lstat(path, &file)
	return file.Uid, err
}

func (processCensusProc) identity(pid int) (string, bool, error) { return processIdentity(pid) }
