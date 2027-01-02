//go:build linux

package localcell

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// The made-up /proc of these rows: the command is process 100 of user 1000, was
// started by the login shell 90, and the installation is /home/u/cell.
const (
	censusFakeUser  = 1000
	censusFakeShell = 90
	censusFakeSelf  = 100
	censusFakeRoot  = "/home/u/cell"
)

type censusFakeProcess struct {
	real, effective, parent int
	start, cwd, exe         string
	command                 string // with NUL bytes between the arguments
	hidden                  bool   // the links are refused and belong to root
	refused                 int    // so many times links are refused although they are the user's
	capabilities            string // the permitted ones; without a text there are none
	zombie                  bool
	status                  string // in place of the ordinary status file
	fail                    map[string]error
}

type censusFake struct {
	processesByID map[int]*censusFakeProcess
	root          string
	owned         Binaries
	namespace     string
	namespacePIDs string
	procOptions   string
	listErr       error
	hideSelf      bool
	// before runs ahead of every question, so that a row can change the system
	// under the reading. Lists are counted from one.
	before func(question string, lists int)
	lists  int
}

func newCensusFake() *censusFake {
	return &censusFake{root: censusFakeRoot, namespace: processInitialNamespace, before: func(string, int) {}, processesByID: map[int]*censusFakeProcess{
		1:               {start: "s1", cwd: "/", exe: "/usr/lib/systemd/systemd", command: "/sbin/init\x00"},
		censusFakeShell: censusFakeOwn("/home/u", "/usr/bin/bash", "-bash"),
		censusFakeSelf:  {real: censusFakeUser, effective: censusFakeUser, parent: censusFakeShell, start: "self", cwd: "/home/u", exe: "/usr/bin/witself", command: "witself\x00local\x00update\x00"},
	}}
}

func censusFakeOwn(cwd, exe string, command ...string) *censusFakeProcess {
	return &censusFakeProcess{real: censusFakeUser, effective: censusFakeUser, parent: 1, start: "s", cwd: cwd, exe: exe, command: strings.Join(command, "\x00") + "\x00"}
}

// censusFakeEntry is a name in /proc.
type censusFakeEntry struct {
	os.DirEntry
	name string
}

func (e censusFakeEntry) Name() string { return e.name }

func (f *censusFake) processes() ([]os.DirEntry, error) {
	f.lists++
	f.before("list", f.lists)
	names := []os.DirEntry{censusFakeEntry{name: "self"}, censusFakeEntry{name: "uptime"}}
	for _, pid := range slices.Sorted(maps.Keys(f.processesByID)) {
		if pid != censusFakeSelf || !f.hideSelf {
			names = append(names, censusFakeEntry{name: strconv.Itoa(pid)})
		}
	}
	return names, f.listErr
}

// ask finds the process that a path below /proc speaks of, and the file.
func (f *censusFake) ask(path string) (*censusFakeProcess, string, error) {
	f.before(path, f.lists)
	number, name, _ := strings.Cut(strings.TrimPrefix(path, "/proc/"), "/")
	pid, err := strconv.Atoi(number)
	process := f.processesByID[pid]
	if err != nil || process == nil {
		return nil, "", os.ErrNotExist
	}
	return process, name, process.fail[name]
}

func (f *censusFake) read(path string) ([]byte, error) {
	switch path {
	case "/proc/self/status":
		self := censusFakeSelf
		if f.namespace == "nested" {
			// The cold-source fixtures use Cell.processSurvey to supply the coordinator PID.
			self = os.Getpid()
		}
		return []byte("Name:\ttest\nNSpid:\t" + cmp.Or(f.namespacePIDs, strconv.Itoa(self)) + "\n"), nil
	case "/proc/self/mountinfo":
		return []byte("5 1 0:5 / /proc rw - proc proc " + cmp.Or(f.procOptions, "rw") + "\n"), nil
	}
	process, name, err := f.ask(path)
	if process == nil {
		return nil, err
	}
	text := process.command
	if name == "status" {
		if text = process.status; text == "" {
			text = fmt.Sprintf("Name:\tx\nState:\tS (sleeping)\nPid:\t1\nPPid:\t%d\nUid:\t%d\t%d\t7\t7\nGid:\t1\t1\t1\t1\nCapInh:\t00000000000000ff\nCapPrm:\t%s\nCapEff:\t0000000000000000\n",
				process.parent, process.real, process.effective, cmp.Or(process.capabilities, "0000000000000000"))
		}
	}
	return []byte(text[:min(len(text), processCensusLimit+1)]), err // a read can fail after its data
}

func (f *censusFake) link(path string) (string, error) {
	if path == "/proc/self/ns/pid" {
		if f.namespace == "nested" {
			return "pid:[42]", nil
		}
		if f.namespace == "" {
			return "", os.ErrNotExist
		}
		return f.namespace, nil
	}
	process, name, err := f.ask(path)
	switch {
	case err != nil:
		return "", err
	case process.refused > 0:
		process.refused--
		return "", syscall.EACCES
	case process.hidden:
		return "", syscall.EACCES
	case process.zombie:
		return "", os.ErrNotExist
	case name == "cwd":
		return process.cwd, nil
	}
	return process.exe, nil
}

func (f *censusFake) linkOwner(path string) (uint32, error) {
	process, _, err := f.ask(path)
	if err != nil || process.hidden {
		return 0, err
	}
	return uint32(process.effective), nil
}

func (f *censusFake) identity(pid int) (string, bool, error) {
	process, _, err := f.ask("/proc/" + strconv.Itoa(pid) + "/identity")
	if errors.Is(err, os.ErrNotExist) || err == nil && process.zombie {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return process.start, true, nil
}

func (f *censusFake) run(ctx context.Context) (censusResult, error) {
	return (&processSurvey{proc: f, root: f.root, uid: censusFakeUser, self: censusFakeSelf, owned: f.owned}).run(ctx)
}

func TestProcessSurveyUpdatePass(t *testing.T) {
	const operation = censusFakeRoot + "/journal/updates/operation"
	for _, row := range []struct {
		name  string
		setup func(*censusFake)
		want  censusResult
		lists int
	}{
		{"empty_every_pass", func(*censusFake) {}, censusResult{Answer: censusEmpty}, processCensusPasses},
		{"seen_only_in_the_last_pass", func(f *censusFake) {
			f.before = func(path string, lists int) {
				if path == "list" && lists == processCensusPasses {
					f.processesByID[200] = censusFakeOwn(operation, "/bin/other", "/bin/other")
				}
			}
		}, censusResult{Answer: censusFound, PID: 200, Identity: "s", Fact: censusFactFolder}, processCensusPasses},
		{"operation_root", func(f *censusFake) {
			f.processesByID[200] = censusFakeOwn(operation+"-other/data", "/bin/other", "/bin/other")
		}, censusResult{Answer: censusEmpty}, -1},
		{"coordinator_excluded", func(f *censusFake) {
			f.processesByID[censusFakeSelf].command += operation + "\x00"
		}, censusResult{Answer: censusEmpty}, -1},
		{"caller_included", func(f *censusFake) {
			f.processesByID[censusFakeShell].command += operation + "\x00"
		}, censusResult{Answer: censusFound, PID: censusFakeShell, Identity: "s", Fact: censusFactArgument}, -1},
		{"unbound_child_included", func(f *censusFake) {
			child := censusFakeOwn(operation, "/usr/bin/witself", "/proc/self/exe", updateProcessHelperArgument, censusFakeRoot)
			child.parent = censusFakeSelf
			f.processesByID[200] = child
		}, censusResult{Answer: censusFound, PID: 200, Identity: "s", Fact: censusFactFolder}, -1},
		{"nested_namespace", func(f *censusFake) {
			f.namespace = "pid:[4026532705]"
		}, censusResult{Answer: censusEmpty}, processCensusPasses},
		{"ancestor_proc_mount", func(f *censusFake) {
			f.namespacePIDs = "300\t100"
		}, censusResult{Answer: censusUnknown, Reason: censusReasonNamespace}, 0},
		{"restricted_mount_with_visible_init", func(f *censusFake) {
			f.procOptions = "rw,hidepid=ptraceable"
		}, censusResult{Answer: censusUnknown, Reason: censusReasonRestricted}, 0},
		{"missing_init", func(f *censusFake) {
			delete(f.processesByID, 1)
		}, censusResult{Answer: censusUnknown, Reason: censusReasonRestricted}, 0},
		{"coordinator_identity_unreadable", func(f *censusFake) {
			f.processesByID[censusFakeSelf].fail = map[string]error{"identity": syscall.EIO}
		}, censusResult{Answer: censusUnknown, PID: censusFakeSelf, Reason: censusReasonProcess}, 0},
		{"unreadable_process", func(f *censusFake) {
			other := censusFakeOwn("/home/u", "/bin/other", "/bin/other")
			other.fail = map[string]error{"status": syscall.EIO}
			f.processesByID[200] = other
		}, censusResult{Answer: censusUnknown, PID: 200, Reason: censusReasonProcess}, -1},
		{"incomplete_list", func(f *censusFake) {
			f.hideSelf = true
		}, censusResult{Answer: censusUnknown, Reason: censusReasonProc}, -1},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCensusFake()
			row.setup(f)
			s := processSurvey{proc: f, root: operation, uid: censusFakeUser, self: censusFakeSelf}
			got, err := s.runUpdatePass(t.Context())
			if err != nil || got != row.want {
				t.Fatalf("operation census said %+v (%v), want %+v", got, err, row.want)
			}
			if row.lists >= 0 && f.lists != row.lists {
				t.Fatalf("operation census ran %d passes, want %d", f.lists, row.lists)
			}
		})
	}
}

func TestProcessCensusAnswers(t *testing.T) {
	const pg = censusFakeRoot + "/pg"
	found := func(pid int, identity, fact string) censusResult {
		return censusResult{Answer: censusFound, PID: pid, Identity: identity, Fact: fact}
	}
	unknown := func(pid int, reason string) censusResult {
		return censusResult{Answer: censusUnknown, PID: pid, Reason: reason}
	}
	empty := censusResult{Answer: censusEmpty}
	// one puts a process 200 beside the ordinary ones.
	one := func(p *censusFakeProcess) func(*censusFake) {
		return func(f *censusFake) { f.processesByID[200] = p }
	}
	with := func(p *censusFakeProcess, change func(*censusFakeProcess)) func(*censusFake) {
		change(p)
		return one(p)
	}
	argument := func(command ...string) func(*censusFake) {
		return one(censusFakeOwn("/", "/usr/bin/x", command...))
	}
	elsewhere := func() *censusFakeProcess { return censusFakeOwn("/", "/usr/bin/x", "x") }
	member := func() *censusFakeProcess { return censusFakeOwn(pg, "/usr/bin/postgres", "postgres: checkpointer ") }
	refuse := func(name string, err error) func(*censusFakeProcess) {
		return func(p *censusFakeProcess) { p.fail = map[string]error{name: err} }
	}
	for _, row := range []struct {
		name string
		set  func(*censusFake)
		want censusResult
	}{
		{"nothing", func(*censusFake) {}, empty},

		// Who a process belongs to.
		{"other_user", with(member(), func(p *censusFakeProcess) { p.real, p.effective = 7, 7 }), empty},
		{"real_user_only", with(member(), func(p *censusFakeProcess) { p.effective = 0 }), found(200, "s", censusFactFolder)},
		{"effective_user_only", with(member(), func(p *censusFakeProcess) { p.real = 7 }), found(200, "s", censusFactFolder)},

		// The three facts, by folder parts.
		{"folder", one(member()), found(200, "s", censusFactFolder)},
		{"folder_is_root", one(censusFakeOwn(censusFakeRoot, "/bin/sh", "sh")), found(200, "s", censusFactFolder)},
		{"folder_beside", one(censusFakeOwn(censusFakeRoot+"2/pg", "/bin/sh", "sh")), empty},
		{"folder_above", one(censusFakeOwn("/home/u", "/bin/sh", "sh")), empty},
		{"program", one(censusFakeOwn("/", censusFakeRoot+"/g/bin/host", "host")), found(200, "s", censusFactProgram)},
		{"program_deleted", one(censusFakeOwn("/", censusFakeRoot+"/g/bin/host (deleted)", "host")), found(200, "s", censusFactProgram)},
		{"program_beside", one(censusFakeOwn("/", censusFakeRoot+"-old/bin/host", "host")), empty},
		{"argument", argument("postgres", "-D", pg), found(200, "s", censusFactArgument)},
		{"argument_unclean", argument("postgres", "-D", "/home/u/other/..//cell/./pg/"), found(200, "s", censusFactArgument)},
		{"argument_behind_option", argument("postgres", "-D"+pg), found(200, "s", censusFactArgument)},
		{"argument_behind_long_option", argument("x", "--pgdata="+censusFakeRoot), found(200, "s", censusFactArgument)},
		{"argument_behind_equals", argument("env", "PGDATA="+censusFakeRoot, "postgres"), found(200, "s", censusFactArgument)},
		{"argument_in_shell_text", argument("sh", "-c", `exec "/usr/bin/postgres" -D "`+pg+`" < "/dev/null" >> "/x" 2>&1`), found(200, "s", censusFactArgument)},
		{"argument_in_single_quotes", argument("sh", "-c", "exec postgres -D '"+pg+"'"), found(200, "s", censusFactArgument)},
		{"argument_with_marks", func(f *censusFake) {
			f.root = "/home/u/it's=mine"
			argument("postgres", "-D", f.root+"/pg")(f)
		}, found(200, "s", censusFactArgument)},
		{"argument_with_marks_in_shell_text", func(f *censusFake) {
			f.root = "/home/u/it's=mine"
			argument("/bin/sh", "-c", `exec "/usr/bin/postgres" -D "`+f.root+`/pg" < "/dev/null" >> "/x" 2>&1`)(f)
		}, found(200, "s", censusFactArgument)},
		{"argument_beside", argument("postgres", "-D", censusFakeRoot+" (copy)/pg", "-D"+censusFakeRoot+"2", `"`+censusFakeRoot+`-old"`), empty},
		{"argument_below_another", argument("x", "/mnt"+pg, "-I/mnt"+pg), empty},
		{"argument_not_a_path", argument("x", "", "-", "-x", "cell", "=", "home/u/cell"), empty},
		{"argument_no_text", argument("x\xff\xfe", "\xff"+pg, "\xc3="+pg), found(200, "s", censusFactArgument)},
		{"argument_no_text_beside", argument("x\xff\xfe", censusFakeRoot+"\xff", censusFakeRoot+"\x01"), empty},

		// The kernel's mark for a deleted name.
		{"folder_deleted", one(censusFakeOwn(pg+" (deleted)", "/bin/sh", "sh")), found(200, "s", censusFactFolder)},
		{"neighbour_called_deleted", one(censusFakeOwn(censusFakeRoot+" (deleted)", "/bin/sh", "sh")), empty},

		// What cannot be read.
		{"hidden_links", with(elsewhere(), func(p *censusFakeProcess) { p.hidden = true }), empty},
		{"hidden_links_named", with(censusFakeOwn("/", "/x", "x", pg), func(p *censusFakeProcess) { p.hidden = true }), found(200, "s", censusFactArgument)},
		{"refused_links", with(elsewhere(), func(p *censusFakeProcess) { p.refused = 100 }), unknown(200, censusReasonProcess)},
		{"refused_during_an_exec", with(member(), func(p *censusFakeProcess) { p.refused = 1 }), found(200, "s", censusFactFolder)},
		{"found_outweighs_unknown", func(f *censusFake) {
			with(elsewhere(), func(p *censusFakeProcess) { p.refused = 100 })(f)
			f.processesByID[300] = member()
		}, found(300, "s", censusFactFolder)},
		{"unreadable_status", with(elsewhere(), refuse("status", syscall.EACCES)), unknown(200, censusReasonProcess)},
		{"unreadable_identity", func(f *censusFake) {
			with(elsewhere(), refuse("identity", syscall.EIO))(f)
			censusFakeAtIdentity(f, 2, func() { f.processesByID[200].fail = nil })
		}, unknown(200, censusReasonProcess)},
		{"unreadable_identity_after_the_facts", func(f *censusFake) {
			f.processesByID[200] = member()
			censusFakeAtIdentity(f, 2, func() { refuse("identity", syscall.EIO)(f.processesByID[200]) })
		}, unknown(200, censusReasonProcess)},
		{"unreadable_folder", with(elsewhere(), refuse("cwd", syscall.EIO)), unknown(200, censusReasonProcess)},
		{"unreadable_folder_readable_program", with(censusFakeOwn("/", censusFakeRoot+"/g/bin/host", "host"), refuse("cwd", syscall.EACCES)),
			found(200, "s", censusFactProgram)},
		{"unreadable_links_readable_argument", with(censusFakeOwn("/", "/usr/bin/postgres", "postgres", "-D", pg), func(p *censusFakeProcess) {
			p.refused = 100
		}), found(200, "s", censusFactArgument)},
		{"unreadable_command", with(elsewhere(), refuse("cmdline", syscall.EIO)), unknown(200, censusReasonProcess)},
		{"status_without_user", with(elsewhere(), func(p *censusFakeProcess) { p.status = "Name:\tx\nPPid:\t1\n" }), unknown(200, censusReasonProcess)},
		{"status_name_escaped", with(member(), func(p *censusFakeProcess) {
			p.status = "Name:\t\xff\\nUid:\\t7\\t7\\t7\\t7\nPPid:\t1\nUid:\t1000\t1000\t1000\t1000\n"
		}), found(200, "s", censusFactFolder)},

		// A command line at and past the limit.
		{"command_at_limit", argument(strings.Repeat("x", processCensusLimit-1)), empty},
		{"command_past_limit", argument(strings.Repeat("x", processCensusLimit)), unknown(200, censusReasonProcess)},
		{"command_past_limit_named", argument(pg, strings.Repeat("x", processCensusLimit)), found(200, "s", censusFactArgument)},
		{"command_long_named_last", argument(strings.Repeat("x\x00", processCensusLimit/2-100), pg), found(200, "s", censusFactArgument)},

		// Processes that end while they are read.
		{"ended_before_status", with(member(), refuse("status", syscall.ESRCH)), empty},
		{"ended_before_identity", with(member(), refuse("identity", os.ErrNotExist)), empty},
		{"ended_before_folder", with(elsewhere(), refuse("cwd", os.ErrNotExist)), empty},
		{"ended_before_command", with(elsewhere(), refuse("cmdline", syscall.ESRCH)), empty},
		{"refused_and_ended", func(f *censusFake) {
			with(elsewhere(), func(p *censusFakeProcess) { p.refused = 100 })(f)
			censusFakeAtIdentity(f, 2, func() { delete(f.processesByID, 200) })
		}, empty},
		{"zombie", with(member(), func(p *censusFakeProcess) { p.zombie = true }), empty},
		{"ended_after_the_fact", func(f *censusFake) {
			f.processesByID[200] = member()
			censusFakeAtIdentity(f, 2, func() { delete(f.processesByID, 200) })
		}, found(200, "s", censusFactFolder)},

		// A number with a new owner between the fact and the second identity.
		{"number_used_again_by_foreign", censusFakeReuse(member(), elsewhere()), empty},
		{"number_used_again_by_member", censusFakeReuse(member(), member()), found(200, "new", censusFactFolder)},

		// The command and its callers.
		{"family", func(f *censusFake) {
			self := f.processesByID[censusFakeSelf]
			self.exe, self.parent = censusFakeRoot+"/g/bin/witself", 95
			f.processesByID[95] = censusFakeOwn("/", "/bin/sh", "sh", "update.sh", censusFakeRoot)
			f.processesByID[95].parent = censusFakeShell
		}, empty},
		{"family_ends_at_the_first_foreign", func(f *censusFake) {
			f.processesByID[censusFakeShell].parent = 80
			f.processesByID[80] = censusFakeOwn("/", "/usr/bin/tmux", "tmux", "-c", censusFakeRoot)
		}, found(80, "s", censusFactArgument)},
		{"command_inside", func(f *censusFake) { f.processesByID[censusFakeSelf].cwd = pg }, found(censusFakeSelf, "self", censusFactInside)},
		{"caller_inside", func(f *censusFake) {
			f.processesByID[censusFakeSelf].exe = censusFakeRoot + "/g/bin/witself"
			f.processesByID[censusFakeShell].cwd = censusFakeRoot
		}, found(censusFakeShell, "s", censusFactInside)},
		{"caller_number_used_again", func(f *censusFake) {
			f.processesByID[censusFakeShell].command = "sh\x00" + censusFakeRoot
			f.before = func(question string, lists int) {
				if question == "list" && lists == 2 {
					f.processesByID[censusFakeShell] = member()
				}
			}
		}, found(censusFakeShell, "s", censusFactFolder)},

		// What /proc does not show.
		{"no_proc", func(f *censusFake) { f.namespace = "" }, unknown(0, censusReasonProc)},
		{"nested_namespace", func(f *censusFake) { f.namespace = "pid:[4026532705]" }, unknown(0, censusReasonNamespace)},
		{"hidepid_invisible", func(f *censusFake) { delete(f.processesByID, 1) }, unknown(0, censusReasonRestricted)},
		{"hidepid_noaccess", func(f *censusFake) { refuse("status", syscall.EPERM)(f.processesByID[1]) }, unknown(0, censusReasonRestricted)},
		{"list_cut", func(f *censusFake) { f.listErr = syscall.EIO }, unknown(0, censusReasonProc)},
		{"list_without_the_command", func(f *censusFake) { f.hideSelf = true }, unknown(0, censusReasonProc)},
		{"list_cut_after_a_member", func(f *censusFake) { f.listErr = syscall.EIO; f.processesByID[200] = member() }, found(200, "s", censusFactFolder)},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCensusFake()
			row.set(f)
			if row.name == "caller_number_used_again" {
				f.processesByID[censusFakeShell].start = "shell"
			}
			got, err := f.run(t.Context())
			if err != nil || got != row.want {
				t.Fatalf("the census said %+v (%v), want %+v", got, err, row.want)
			}
			if strings.Contains(fmt.Sprintf("%+v", got), "/") {
				t.Fatal("the result carries a path")
			}
			if got.Answer == censusEmpty && f.lists != processCensusPasses {
				t.Fatalf("empty after %d passes, want %d", f.lists, processCensusPasses)
			}
			if got.Answer == censusFound && f.lists > 1 && row.name != "caller_number_used_again" {
				t.Fatalf("found only in pass %d", f.lists)
			}
		})
	}
}

// A process whose links are refused although they are this user's: only when its
// capabilities prove the reason does its command line judge it.
func TestProcessCensusPrivileged(t *testing.T) {
	const wake, manager = "0000000800000000", "/usr/lib/systemd/systemd\x00--user\x00"
	const pg, programs = censusFakeRoot + "/pg", "/opt/pg/bin"
	unknown := func(reason string) censusResult {
		return censusResult{Answer: censusUnknown, PID: 200, Reason: reason}
	}
	empty, found := censusResult{Answer: censusEmpty}, censusResult{Answer: censusFound, PID: 200, Identity: "s", Fact: censusFactArgument}
	status := func(line string) string { return "Name:\tx\nPPid:\t1\nUid:\t1000\t1000\t1000\t1000\n" + line }
	for _, row := range []struct {
		name, theirs, ours, command string
		set                         func(f *censusFake, self, other *censusFakeProcess)
		want                        censusResult
	}{
		// Whether the capabilities are the reason.
		{"not_contained", wake, "", manager, nil, empty},
		{"not_contained_in_others", wake, "0000000000003000", manager, nil, empty},
		{"partly_contained", "0000000800003000", "0000000000003000", manager, nil, empty},
		{"contained", wake, "0000000800003000", manager, nil, unknown(censusReasonProcess)},
		{"equal", wake, wake, manager, nil, unknown(censusReasonProcess)},
		{"none", "", "", manager, nil, unknown(censusReasonProcess)},
		{"missing", "", "", manager, func(_ *censusFake, _, other *censusFakeProcess) { other.status = status("CapEff:\t" + wake + "\n") }, unknown(censusReasonProcess)},
		{"empty_line", "", "", manager, func(_ *censusFake, _, other *censusFakeProcess) { other.status = status("CapPrm:\t\n") }, unknown(censusReasonProcess)},
		{"damaged", "000000080000000g", "", manager, nil, unknown(censusReasonProcess)},
		{"damaged_two_numbers", wake + " 0", "", manager, nil, unknown(censusReasonProcess)},
		{"damaged_too_long", "1" + wake, "", manager, nil, unknown(censusReasonProcess)},
		{"own_missing", wake, "", manager, func(_ *censusFake, self, _ *censusFakeProcess) { self.status = status("") }, unknown(censusReasonProcess)},
		{"own_unreadable", wake, "", manager, func(_ *censusFake, self, _ *censusFakeProcess) {
			self.fail = map[string]error{"status": syscall.EIO}
		}, unknown(censusReasonProcess)},
		{"own_damaged", wake, "-", manager, nil, unknown(censusReasonProcess)},
		{"readable_member", wake, "", "postgres: checkpointer ", func(_ *censusFake, _, other *censusFakeProcess) { other.refused, other.cwd = 0, pg },
			censusResult{Answer: censusFound, PID: 200, Identity: "s", Fact: censusFactFolder}},

		// The command line of a process with that proof.
		{"names_the_root", wake, "", "/usr/bin/postgres\x00-D\x00" + pg + "\x00", nil, found},
		{"program_of_the_root", wake, "", censusFakeRoot + "/payload/g/server\x00serve\x00", nil, found},
		{"shell_text", wake, "", "/bin/sh\x00-c\x00exec \"/usr/bin/postgres\" -D \"" + pg + "\"\x00", nil, found},
		{"beside", wake, "", censusFakeRoot + "2/payload/g/server\x00serve\x00", nil, empty},
		{"title", wake, "", "postgres: checkpointer \x00\x00\x00", nil, unknown(censusReasonPrivileged)},
		{"empty", wake, "", "", nil, unknown(censusReasonPrivileged)},
		{"empty_first", wake, "", "\x00/usr/bin/x\x00", nil, unknown(censusReasonPrivileged)},
		{"relative", wake, "", "bin/x\x00/usr/bin/x\x00", nil, unknown(censusReasonPrivileged)},
		{"login_shell", wake, "", "-bash\x00", nil, unknown(censusReasonPrivileged)},
		{"open_end", wake, "", "/usr/bin/x\x00--long", nil, unknown(censusReasonPrivileged)},
		{"past_limit", wake, "", "/usr/bin/x\x00" + strings.Repeat("x", processCensusLimit-11) + "\x00" + pg + "\x00", nil, unknown(censusReasonPrivileged)}, // cut after a NUL
		{"unreadable", wake, "", manager, func(_ *censusFake, _, other *censusFakeProcess) {
			other.fail = map[string]error{"cmdline": syscall.EIO}
		}, unknown(censusReasonPrivileged)},
		{"ended", wake, "", manager, func(f *censusFake, _, other *censusFakeProcess) {
			other.fail = map[string]error{"cmdline": syscall.ESRCH}
			censusFakeAtIdentity(f, 2, func() { delete(f.processesByID, 200) })
		}, empty},

		// A cell whose programs lie outside its root starts them without naming it.
		{"own_postgres_program", wake, "", programs + "/psql\x00-c\x00SELECT 1\x00", nil, unknown(censusReasonPrivileged)},
		{"own_postgres_folder_unclean", wake, "", programs + "/psql\x00", func(f *censusFake, _, _ *censusFakeProcess) { f.owned.PostgresDir = "/opt//pg/bin/" }, unknown(censusReasonPrivileged)},
		{"own_server", wake, "", "/opt/server\x00serve\x00", nil, unknown(censusReasonPrivileged)},
		{"own_worker", wake, "", "/opt/worker\x00serve\x00", nil, unknown(censusReasonPrivileged)},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newCensusFake()
			f.owned = Binaries{PostgresDir: programs, Server: "/opt/server", Worker: "/opt/worker"}
			self, other := f.processesByID[censusFakeSelf], censusFakeOwn("/", "/usr/bin/x")
			self.capabilities, other.capabilities, other.command, other.refused = row.ours, row.theirs, row.command, 1000
			f.processesByID[200] = other
			if row.set != nil {
				row.set(f, self, other)
			}
			if got, err := f.run(t.Context()); err != nil || got != row.want {
				t.Fatalf("the census said %+v (%v), want %+v", got, err, row.want)
			}
		})
	}
}

// censusFakeAtIdentity changes the system before the given question for the
// identity of process 200: a look asks for it before and after the facts.
func censusFakeAtIdentity(f *censusFake, question int, change func()) {
	asked := 0
	f.before = func(path string, _ int) {
		if path == "/proc/200/identity" {
			if asked++; asked == question {
				change()
			}
		}
	}
}

// censusFakeReuse gives process 200 to second when the facts of first were read.
func censusFakeReuse(first, second *censusFakeProcess) func(*censusFake) {
	return func(f *censusFake) {
		second.start, f.processesByID[200] = "new", first
		censusFakeAtIdentity(f, 2, func() { f.processesByID[200] = second })
	}
}

// A start that moves on under the reading: at the worst moment of a pass, after
// the list and before its number is read, the last process starts a successor and
// ends. One and two such successions cannot hide from three passes; two of them
// do hide from two. A row without an end hides from any number.
func TestProcessCensusSuccession(t *testing.T) {
	for successions, want := range []censusAnswer{censusFound, censusFound, censusFound, censusEmpty} {
		t.Run(strconv.Itoa(successions), func(t *testing.T) {
			f := newCensusFake()
			last, done := 200, 0
			f.processesByID[last] = censusFakeOwn(censusFakeRoot, "/usr/bin/pg_ctl", "pg_ctl")
			f.before = func(question string, lists int) {
				if done < successions && lists == done+1 && question == "/proc/"+strconv.Itoa(last)+"/status" {
					f.processesByID[last+1] = f.processesByID[last]
					delete(f.processesByID, last)
					last, done = last+1, done+1
				}
			}
			got, err := f.run(t.Context())
			if err != nil || got.Answer != want || want == censusFound && (got.PID != last || f.lists != successions+1) {
				t.Fatalf("after %d successions the census said %+v (%v) in %d passes, want %s", successions, got, err, f.lists, want)
			}
		})
	}
}

// The context is asked before every process, also while the callers are read.
func TestProcessCensusContext(t *testing.T) {
	for _, row := range []struct {
		name, question string
		lists          int
	}{{"before", "/proc/1/status", 0}, {"caller", "/proc/100/status", 0}, {"list", "list", 1}, {"process", "/proc/200/cwd", 1}, {"later_pass", "/proc/1/status", 2}} {
		t.Run(row.name, func(t *testing.T) {
			f := newCensusFake()
			f.processesByID[200] = censusFakeOwn("/", "/usr/bin/x", "x")
			f.processesByID[300] = censusFakeOwn("/", "/usr/bin/x", "x")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			asked := 0
			f.before = func(question string, lists int) {
				if ctx.Err() != nil && strings.HasSuffix(question, "/status") {
					asked++
				}
				if question == row.question && lists == row.lists {
					cancel()
				}
			}
			if got, err := f.run(ctx); !errors.Is(err, context.Canceled) || got != (censusResult{}) || asked != 0 {
				t.Fatalf("a cut census said %+v (%v) and asked for %d more processes", got, err, asked)
			}
		})
	}
}
