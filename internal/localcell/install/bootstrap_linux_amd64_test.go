package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"golang.org/x/sys/unix"
)

// Find only descendants of this fixture's initdb. Depending on the shell,
// postgres can be its direct child or a child of the shell.
func bootstrapChild(parent int) int {
	children, _ := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/children", parent, parent))
	for _, field := range strings.Fields(string(children)) {
		pid, err := strconv.Atoi(field)
		if err != nil || pid <= 1 {
			continue
		}
		args, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
		if bytes.Contains(args, []byte("\x00--boot\x00")) {
			return pid
		}
		if child := bootstrapChild(pid); child != 0 {
			return child
		}
	}
	return 0
}

const (
	// The install allows its whole initdb one minute.
	bootstrapStopLimit = 10 * time.Second

	bootstrapTableHeader = "key shmid perms size cpid lpid nattch uid gid cuid cgid atime dtime ctime rss swap"
)

// bootstrapKernel is every read and action that segment custody uses.
// TestBootstrapSegmentCustody supplies all of them from memory.
type bootstrapKernel struct {
	process func(pid int) ([]byte, error)
	table   func() ([]byte, error)
	holds   func() bool
	gone    func(group int) bool
	remove  func(id int64) error
}

// bootstrapProcess is one reading of /proc/PID/stat. The start time tells a
// process from a later one with the same PID.
type bootstrapProcess struct {
	pid, group int
	birth      uint64
	state      string
}

// bootstrapSegment is one row of /proc/sysvipc/shm without its memory use.
type bootstrapSegment struct {
	key, id, mode, size, creator, last, attached int64
	uid, gid, cuid, cgid, atime, dtime, ctime    int64
}

// bootstrapCustody holds the segments recorded from one stopped child.
type bootstrapCustody struct {
	child    bootstrapProcess
	segments []bootstrapSegment
}

func (k bootstrapKernel) readProcess(pid int) (bootstrapProcess, error) {
	raw, err := k.process(pid)
	if err != nil {
		return bootstrapProcess{}, errors.New("cannot read the bootstrap process")
	}
	malformed := errors.New("malformed bootstrap process")
	// The name is in parentheses and can itself contain them.
	text := string(raw)
	name, end := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if name < 0 || end < name || strings.TrimSpace(text[:name]) != strconv.Itoa(pid) {
		return bootstrapProcess{}, malformed
	}
	fields := strings.Fields(text[end+1:])
	if len(fields) < 20 {
		return bootstrapProcess{}, malformed
	}
	group, groupErr := strconv.Atoi(fields[2])
	birth, birthErr := strconv.ParseUint(fields[19], 10, 64)
	if groupErr != nil || birthErr != nil {
		return bootstrapProcess{}, malformed
	}
	return bootstrapProcess{pid: pid, group: group, birth: birth, state: fields[0]}, nil
}

// stopped refuses a process that ended or is not the one first read.
func (k bootstrapKernel) stopped(child bootstrapProcess) (bool, error) {
	now, err := k.readProcess(child.pid)
	if err != nil {
		return false, err
	}
	if now.birth != child.birth || now.group != child.group {
		return false, errors.New("the bootstrap process changed")
	}
	switch now.state {
	case "T":
		return true, nil
	case "Z", "X":
		return false, errors.New("the bootstrap ended before it stopped")
	}
	return false, nil
}

// readTable accepts only a complete table with the expected columns. Its
// errors never quote the table, which also lists other processes' segments.
func (k bootstrapKernel) readTable() ([]bootstrapSegment, error) {
	raw, err := k.table()
	if err != nil {
		return nil, errors.New("cannot read the segment table")
	}
	malformed := errors.New("malformed segment table")
	columns := strings.Fields(bootstrapTableHeader)
	header, body, found := strings.Cut(string(raw), "\n")
	if !found || !slices.Equal(strings.Fields(header), columns) || body != "" && !strings.HasSuffix(body, "\n") {
		return nil, malformed
	}
	var rows []bootstrapSegment
	for line := range strings.Lines(body) {
		fields := strings.Fields(line)
		if len(fields) != len(columns) {
			return nil, malformed
		}
		values := make([]int64, len(fields))
		for i, field := range fields {
			base := 10
			if columns[i] == "perms" {
				base = 8
			}
			value, err := strconv.ParseInt(field, base, 64)
			// The kernel prints only the key as a signed number.
			if err != nil || value < 0 && columns[i] != "key" {
				return nil, malformed
			}
			values[i] = value
		}
		row := bootstrapSegment{
			key: values[0], id: values[1], mode: values[2], size: values[3],
			creator: values[4], last: values[5], attached: values[6],
			uid: values[7], gid: values[8], cuid: values[9], cgid: values[10],
			atime: values[11], dtime: values[12], ctime: values[13],
		}
		if slices.ContainsFunc(rows, func(s bootstrapSegment) bool { return s.id == row.id }) {
			return nil, malformed
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// holdSegments waits for this exact child to stop, then records the segments
// that it created and is still attached to. It records nothing when it refuses.
func (k bootstrapKernel) holdSegments(child bootstrapProcess, user int64) (bootstrapCustody, error) {
	limit := time.Now().Add(bootstrapStopLimit)
	for {
		stopped, err := k.stopped(child)
		if err != nil {
			return bootstrapCustody{}, err
		}
		if stopped {
			break
		}
		if !time.Now().Before(limit) {
			return bootstrapCustody{}, errors.New("the bootstrap did not stop in time")
		}
		time.Sleep(time.Millisecond)
	}
	if !k.holds() {
		return bootstrapCustody{}, errors.New("the stopped process is not the bootstrap with the lock")
	}
	rows, err := k.readTable()
	if err != nil {
		return bootstrapCustody{}, err
	}
	// The PIDs in the table mean this child only if it was stopped throughout.
	if stopped, err := k.stopped(child); err != nil || !stopped {
		return bootstrapCustody{}, errors.New("the bootstrap did not stay stopped")
	}
	custody := bootstrapCustody{child: child}
	for _, s := range rows {
		if s.creator != int64(child.pid) {
			continue
		}
		if s.uid != user || s.cuid != user {
			return bootstrapCustody{}, errors.New("a bootstrap segment has another owner")
		}
		if s.attached == 0 {
			return bootstrapCustody{}, errors.New("a bootstrap segment is not attached")
		}
		if s.attached != 1 || s.last != int64(child.pid) {
			return bootstrapCustody{}, errors.New("a bootstrap segment is shared")
		}
		custody.segments = append(custody.segments, s)
	}
	return custody, nil
}

// release removes the recorded segments after their process group is gone. It
// takes no ID, so nothing outside the record can be named.
//
// Linux cannot remove a segment on condition that it is unchanged. The table is
// read again directly before each removal, but another process of this user can
// still attach in between. The segment then stays until that process detaches,
// and the last table read reports it. An ID contains a sequence number, so its
// reuse within that interval is not a practical risk.
func (c bootstrapCustody) release(k bootstrapKernel) ([]bootstrapSegment, error) {
	if !k.gone(c.child.group) {
		return nil, errors.New("the initdb group still exists")
	}
	var removed []bootstrapSegment
	var refusal error
	for _, recorded := range c.segments {
		rows, err := k.readTable()
		if err != nil {
			return removed, errors.Join(refusal, err)
		}
		i := slices.IndexFunc(rows, func(s bootstrapSegment) bool { return s.id == recorded.id })
		if i < 0 {
			continue
		}
		// The child's exit detaches the segment and sets its detach time.
		// Everything else must be as recorded. The last process to attach or
		// detach must therefore still be the child.
		now, want := rows[i], recorded
		want.attached, want.dtime = 0, now.dtime
		if now.attached != 0 {
			refusal = errors.Join(refusal, errors.New("a recorded segment is attached"))
			continue
		}
		if now != want {
			refusal = errors.Join(refusal, errors.New("a recorded segment changed"))
			continue
		}
		if k.remove(recorded.id) != nil {
			refusal = errors.Join(refusal, errors.New("cannot remove a recorded segment"))
			continue
		}
		removed = append(removed, recorded)
	}
	rows, err := k.readTable()
	if err != nil {
		return removed, errors.Join(refusal, err)
	}
	for _, s := range rows {
		recorded := slices.ContainsFunc(c.segments, func(r bootstrapSegment) bool { return r.id == s.id })
		if recorded || s.creator == int64(c.child.pid) {
			return removed, errors.Join(refusal, errors.New("a segment remained after the bootstrap"))
		}
	}
	return removed, refusal
}

func segmentLabel(segments []bootstrapSegment) string {
	if len(segments) == 0 {
		return "none"
	}
	var ids []string
	for _, s := range segments {
		ids = append(ids, strconv.FormatInt(s.id, 10))
	}
	return strings.Join(ids, " ")
}

func testSuspendedBootstrap(t *testing.T, r Request, install func(context.Context, Request) (Result, error)) {
	var leader, child int
	var custody bootstrapCustody
	var refusal error
	pidFile := filepath.Join(r.Root, "pg", "postmaster.pid")
	ownsLock := func(pid int) bool {
		data, err := os.ReadFile(pidFile)
		return err == nil && bytes.HasPrefix(data, fmt.Appendf(nil, "-%d\n", pid))
	}
	kernel := bootstrapKernel{
		process: func(pid int) ([]byte, error) { return os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)) },
		table:   func() ([]byte, error) { return os.ReadFile("/proc/sysvipc/shm") },
		holds:   func() bool { return bootstrapChild(leader) == child && ownsLock(child) },
		gone:    func(group int) bool { return errors.Is(syscall.Kill(-group, 0), syscall.ESRCH) },
		remove: func(id int64) error {
			_, err := unix.SysvShmCtl(int(id), unix.IPC_RMID, nil)
			return err
		},
	}
	attachObserver(func(step string) error {
		if text, ok := strings.CutPrefix(step, "initdb_pid "); ok && leader == 0 {
			var err error
			leader, err = strconv.Atoi(text)
			removeMust(t, err)
			pgid, err := syscall.Getpgid(leader)
			if err != nil || pgid != leader {
				t.Error("initdb has no private process group")
				return nil
			}
			// Let the install's own deadline, rather than a test timer,
			// end the suspended bootstrap.
			for {
				child = bootstrapChild(leader)
				if child != 0 && ownsLock(child) {
					if group, err := syscall.Getpgid(child); err != nil || group != leader {
						t.Fatal("bootstrap outside initdb group")
					}
					proofBootstrap(t, r.Root, leader, child)
					// A refusal returns to Install, which still ends the group at
					// its own deadline. The test fails after that.
					var before bootstrapProcess
					before, refusal = kernel.readProcess(child)
					if refusal == nil && before.group != leader {
						refusal = errors.New("the bootstrap process changed")
					}
					if refusal != nil {
						break
					}
					removeMust(t, syscall.Kill(child, syscall.SIGSTOP))
					custody, refusal = kernel.holdSegments(before, int64(os.Geteuid()))
					if refusal == nil {
						// This process runs without -test.v, which hides t.Log.
						fmt.Println("bootstrap segments attributed:", segmentLabel(custody.segments))
					}
					break
				}
				if _, alive := removeChildIdentity(t, leader); !alive {
					t.Fatal("missed bootstrap")
				}
				time.Sleep(time.Millisecond)
			}
		}
		return nil
	}, checkOwnerRows)
	returned := proofAttempt(t, r.Root)
	result, err := install(t.Context(), r)
	returned()
	if child == 0 {
		t.Fatal("bootstrap was not suspended")
	}
	if !errors.Is(syscall.Kill(-leader, 0), syscall.ESRCH) {
		t.Fatal("installation returned with an initdb group member")
	}
	removeMust(t, refusal)
	removed, refusal := custody.release(kernel)
	fmt.Println("bootstrap segments removed:", segmentLabel(removed))
	removeMust(t, refusal)
	requireRefusal(t, result, err, Failed, "")
	if !ownsLock(child) {
		t.Fatal("suspended bootstrap did not leave its standalone lock file")
	}
	s, err := Status(t.Context(), r.Root)
	if err != nil || s.State != "unfinished" {
		t.Fatal("bootstrap deadline lost unfinished installation")
	}
	returned = proofAttempt(t, r.Root)
	removeGone(t, RemoveRequest{Root: r.Root, InstallationID: s.InstallationID}, "")
	returned()
	returned = proofAttempt(t, r.Root)
	next, err := Install(t.Context(), r)
	returned()
	removeMust(t, err)
	s, err = Status(t.Context(), r.Root)
	if err != nil || s.State != "stopped" || s.InstallationID != next.InstallationID {
		t.Fatal("new installation did not complete")
	}
	returned = proofAttempt(t, r.Root)
	removeGone(t, RemoveRequest{Root: r.Root, InstallationID: s.InstallationID}, s.AccountID)
	returned()
}

const bootstrapUnreadable = "unreadable"

// bootstrapFake answers custody from text in memory and records every call in
// order. The last process record and the last table repeat.
type bootstrapFake struct {
	processes, tables []string
	unlocked, alive   bool
	removeErr         error
	calls             []string
}

func (f *bootstrapFake) read(from *[]string, call string) ([]byte, error) {
	f.calls = append(f.calls, call)
	text := (*from)[0]
	if len(*from) > 1 {
		*from = (*from)[1:]
	}
	// A full wait needs about 10,000 reads. One without a limit ends here.
	if text == bootstrapUnreadable || len(f.calls) > 20000 {
		return nil, os.ErrNotExist
	}
	return []byte(text), nil
}

func (f *bootstrapFake) kernel() bootstrapKernel {
	return bootstrapKernel{
		process: func(pid int) ([]byte, error) { return f.read(&f.processes, fmt.Sprint("process ", pid)) },
		table:   func() ([]byte, error) { return f.read(&f.tables, "table") },
		holds: func() bool {
			f.calls = append(f.calls, "holds")
			return !f.unlocked
		},
		gone: func(group int) bool {
			f.calls = append(f.calls, fmt.Sprint("gone ", group))
			return !f.alive
		},
		remove: func(id int64) error {
			f.calls = append(f.calls, fmt.Sprint("remove ", id))
			return f.removeErr
		},
	}
}

// Every process, segment and removal here is synthetic.
func TestBootstrapSegmentCustody(t *testing.T) {
	const (
		user   = 1000
		header = "       key      shmid perms                  size  cpid  lpid nattch   uid   gid  cuid  cgid      atime      dtime      ctime                   rss                  swap\n"
	)
	child := bootstrapProcess{pid: 4242, group: 4100, birth: 900}
	process := func(state string, pid, group, birth int) string {
		return fmt.Sprintf("%d (postgres) %s 4200 %d 4100 0 -1 4194560 100 0 0 0 1 1 0 0 20 0 1 0 %d 1000 10\n", pid, state, group, birth)
	}
	running, stopped := process("S", 4242, 4100, 900), process("T", 4242, 4100, 900)
	table := func(rows ...bootstrapSegment) string {
		text := header
		for _, s := range rows {
			text += fmt.Sprintf("%10d %10d  %4o %21d %5d %5d  %5d %5d %5d %5d %5d %10d %10d %10d %21d %21d\n",
				s.key, s.id, s.mode, s.size, s.creator, s.last, s.attached, s.uid, s.gid, s.cuid, s.cgid, s.atime, s.dtime, s.ctime, 4096, 0)
		}
		return text
	}
	with := func(s bootstrapSegment, edit func(*bootstrapSegment)) bootstrapSegment {
		edit(&s)
		return s
	}
	detached := func(s bootstrapSegment) bootstrapSegment {
		s.attached, s.dtime = 0, 1700000050
		return s
	}
	first := bootstrapSegment{
		key: 81, id: 7, mode: 0600, size: 56, creator: 4242, last: 4242, attached: 1,
		uid: user, gid: user, cuid: user, cgid: user, atime: 1700000000, ctime: 1700000000,
	}
	second := with(first, func(s *bootstrapSegment) { s.key, s.id = 82, 8 })
	// PostgreSQL can briefly attach to a segment that another server created.
	foreign := with(first, func(s *bootstrapSegment) { s.key, s.id, s.creator = -83, 3, 77 })
	one := table(first)
	// The same two rows as the kernel prints them, without this test's builder.
	kernelText := header +
		"       -83          3   600                    56    77  4242      1  1000  1000  1000  1000 1700000000          0 1700000000                  4096                     0\n" +
		"        81          7   600                    56  4242  4242      1  1000  1000  1000  1000 1700000000          0 1700000000                  4096                     0\n"
	checkRefusal := func(t *testing.T, err error, want string) {
		t.Helper()
		if want == "" && err != nil || want != "" && (err == nil || err.Error() != want) {
			t.Errorf("got refusal %v, want %q", err, want)
		}
	}

	const (
		watched = "process 4242"
		held    = watched + ",holds"
		read    = held + ",table"
		whole   = read + "," + watched

		unreadableProcess = "cannot read the bootstrap process"
		malformedProcess  = "malformed bootstrap process"
		changedProcess    = "the bootstrap process changed"
		neverStopped      = "the bootstrap did not stop in time"
		notStopped        = "the bootstrap did not stay stopped"
		unreadableTable   = "cannot read the segment table"
		malformedTable    = "malformed segment table"
		otherOwner        = "a bootstrap segment has another owner"
		notAttached       = "a bootstrap segment is not attached"
		shared            = "a bootstrap segment is shared"
	)
	for _, test := range []struct {
		name, refusal, calls string
		processes            []string
		table                string
		unlocked             bool
		want                 []bootstrapSegment
	}{
		{name: "one", calls: whole, processes: []string{stopped}, table: one, want: []bootstrapSegment{first}},
		{name: "kernel_text", calls: whole, processes: []string{stopped}, table: kernelText, want: []bootstrapSegment{first}},
		{name: "waits", calls: whole, processes: []string{running, process("D", 4242, 4100, 900), stopped}, table: one, want: []bootstrapSegment{first}},
		{name: "name_with_parentheses", calls: whole, processes: []string{strings.Replace(stopped, "(postgres)", "(a) S (b)", 1)}, table: one, want: []bootstrapSegment{first}},
		{name: "none", calls: whole, processes: []string{stopped}, table: table()},
		{name: "foreign_creator", calls: whole, processes: []string{stopped}, table: table(foreign)},
		{name: "several", calls: whole, processes: []string{stopped}, table: table(first, foreign, second), want: []bootstrapSegment{first, second}},

		{name: "changed_birth", refusal: changedProcess, calls: watched, processes: []string{running, process("T", 4242, 4100, 901)}, table: one},
		{name: "changed_group", refusal: changedProcess, calls: watched, processes: []string{running, process("T", 4242, 4101, 900)}, table: one},
		{name: "ended", refusal: "the bootstrap ended before it stopped", calls: watched, processes: []string{running, process("Z", 4242, 4100, 900)}, table: one},
		{name: "disappeared", refusal: unreadableProcess, calls: watched, processes: []string{running, bootstrapUnreadable}, table: one},
		{name: "never_stops", refusal: neverStopped, calls: watched, processes: []string{running}, table: one},
		{name: "traced", refusal: neverStopped, calls: watched, processes: []string{process("t", 4242, 4100, 900)}, table: one},
		{name: "without_lock", refusal: "the stopped process is not the bootstrap with the lock", calls: held, processes: []string{stopped}, table: one, unlocked: true},
		{name: "continued", refusal: notStopped, calls: whole, processes: []string{stopped, running}, table: one},
		{name: "replaced_after_table", refusal: notStopped, calls: whole, processes: []string{stopped, process("T", 4242, 4100, 901)}, table: one},
		{name: "other_pid", refusal: malformedProcess, calls: watched, processes: []string{process("T", 4243, 4100, 900)}, table: one},
		{name: "short_process", refusal: malformedProcess, calls: watched, processes: []string{"4242 (postgres) T 4200 4100\n"}, table: one},
		{name: "open_name", refusal: malformedProcess, calls: watched, processes: []string{strings.Replace(stopped, ")", "", 1)}, table: one},
		{name: "group_not_number", refusal: malformedProcess, calls: watched, processes: []string{strings.Replace(stopped, " 4200 4100 ", " 4200 x ", 1)}, table: one},
		{name: "birth_not_number", refusal: malformedProcess, calls: watched, processes: []string{strings.Replace(stopped, " 900 ", " x ", 1)}, table: one},

		{name: "other_owner", refusal: otherOwner, calls: whole, processes: []string{stopped}, table: table(with(first, func(s *bootstrapSegment) { s.uid++ }))},
		{name: "other_creating_user", refusal: otherOwner, calls: whole, processes: []string{stopped}, table: table(with(first, func(s *bootstrapSegment) { s.cuid++ }))},
		{name: "detached", refusal: notAttached, calls: whole, processes: []string{stopped}, table: table(detached(first))},
		{name: "second_detached", refusal: notAttached, calls: whole, processes: []string{stopped}, table: table(first, detached(second))},
		{name: "two_attachments", refusal: shared, calls: whole, processes: []string{stopped}, table: table(with(first, func(s *bootstrapSegment) { s.attached++ }))},
		{name: "last_used_by_another", refusal: shared, calls: whole, processes: []string{stopped}, table: table(with(first, func(s *bootstrapSegment) { s.last = 77 }))},

		{name: "unreadable_table", refusal: unreadableTable, calls: read, processes: []string{stopped}, table: bootstrapUnreadable},
		{name: "empty_table", refusal: malformedTable, calls: read, processes: []string{stopped}},
		{name: "other_columns", refusal: malformedTable, calls: read, processes: []string{stopped}, table: strings.Replace(one, " rss ", " pss ", 1)},
		{name: "short_row", refusal: malformedTable, calls: read, processes: []string{stopped}, table: one + "82 8 600 56\n"},
		{name: "long_row", refusal: malformedTable, calls: read, processes: []string{stopped}, table: strings.TrimSuffix(one, "\n") + " 1\n"},
		{name: "cut_table", refusal: malformedTable, calls: read, processes: []string{stopped}, table: strings.TrimSuffix(one, "\n")},
		{name: "mode_not_octal", refusal: malformedTable, calls: read, processes: []string{stopped}, table: strings.Replace(one, " 600 ", " 689 ", 1)},
		{name: "not_number", refusal: malformedTable, calls: read, processes: []string{stopped}, table: strings.Replace(one, " 4242 ", " x ", 1)},
		{name: "negative", refusal: malformedTable, calls: read, processes: []string{stopped}, table: strings.Replace(one, " 4242 ", " -4242 ", 1)},
		{name: "repeated_id", refusal: malformedTable, calls: read, processes: []string{stopped}, table: table(first, with(second, func(s *bootstrapSegment) { s.id = 7 }))},
	} {
		t.Run("hold_"+test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake := &bootstrapFake{processes: test.processes, tables: []string{test.table}, unlocked: test.unlocked}
				start := time.Now()
				got, err := fake.kernel().holdSegments(child, user)
				checkRefusal(t, err, test.refusal)
				if !slices.Equal(got.segments, test.want) {
					t.Errorf("recorded segments %s, want exactly %s", segmentLabel(got.segments), segmentLabel(test.want))
				}
				if calls := strings.Join(slices.Compact(fake.calls), ","); calls != test.calls {
					t.Errorf("calls %s, want %s", calls, test.calls)
				}
				if time.Since(start) > bootstrapStopLimit {
					t.Error("waited past the limit")
				}
			})
		})
	}

	const (
		attached = "a recorded segment is attached"
		changed  = "a recorded segment changed"
		failed   = "cannot remove a recorded segment"
		remained = "a segment remained after the bootstrap"
	)
	type releaseCase struct {
		name, refusal, calls string
		segments, removed    []bootstrapSegment
		tables               []string
		alive                bool
		removeErr            error
	}
	releases := []releaseCase{
		{name: "one", calls: "gone 4100,table,remove 7,table", segments: []bootstrapSegment{first}, removed: []bootstrapSegment{first}, tables: []string{table(foreign, detached(first)), table(foreign)}},
		{name: "several", calls: "gone 4100,table,remove 7,table,remove 8,table", segments: []bootstrapSegment{first, second}, removed: []bootstrapSegment{first, second}, tables: []string{table(detached(first), detached(second)), table(detached(second)), table()}},
		{name: "none", calls: "gone 4100,table", tables: []string{table(detached(foreign))}},
		{name: "missing", calls: "gone 4100,table,table", segments: []bootstrapSegment{first}, tables: []string{table(foreign)}},
		{name: "first_missing", calls: "gone 4100,table,table,remove 8,table", segments: []bootstrapSegment{first, second}, removed: []bootstrapSegment{second}, tables: []string{table(detached(second)), table(detached(second)), table()}},

		{name: "group_alive", refusal: "the initdb group still exists", calls: "gone 4100", segments: []bootstrapSegment{first}, tables: []string{table(detached(first))}, alive: true},
		{name: "attached", refusal: attached + "\n" + remained, calls: "gone 4100,table,table", segments: []bootstrapSegment{first}, tables: []string{one}},
		{name: "attached_after_first_removal", refusal: attached + "\n" + remained, calls: "gone 4100,table,remove 7,table,table", segments: []bootstrapSegment{first, second}, removed: []bootstrapSegment{first}, tables: []string{table(detached(first), detached(second)), table(second)}},
		{name: "attached_then_detached_by_another", refusal: changed + "\n" + remained, calls: "gone 4100,table,table", segments: []bootstrapSegment{first}, tables: []string{table(with(detached(first), func(s *bootstrapSegment) { s.last, s.atime = 77, s.atime+20 }))}},
		{name: "id_reused", refusal: changed + "\n" + remained, calls: "gone 4100,table,table", segments: []bootstrapSegment{first}, tables: []string{table(with(first, func(s *bootstrapSegment) { s.creator, s.last, s.attached = 77, 0, 0 }))}},
		{name: "first_changed", refusal: changed + "\n" + remained, calls: "gone 4100,table,table,remove 8,table", segments: []bootstrapSegment{first, second}, removed: []bootstrapSegment{second}, tables: []string{table(with(detached(first), func(s *bootstrapSegment) { s.ctime++ }), detached(second))}},
		{name: "unreadable", refusal: unreadableTable, calls: "gone 4100,table", segments: []bootstrapSegment{first}, tables: []string{bootstrapUnreadable}},
		{name: "malformed", refusal: malformedTable, calls: "gone 4100,table", segments: []bootstrapSegment{first}, tables: []string{table(detached(first)) + "x\n"}},
		{name: "unreadable_after_removal", refusal: unreadableTable, calls: "gone 4100,table,remove 7,table", segments: []bootstrapSegment{first}, removed: []bootstrapSegment{first}, tables: []string{table(detached(first)), bootstrapUnreadable}},
		{name: "failed_removal", refusal: failed + "\n" + remained, calls: "gone 4100,table,remove 7,table", segments: []bootstrapSegment{first}, tables: []string{table(detached(first))}, removeErr: syscall.EPERM},
		{name: "failed_removal_then_missing", refusal: failed, calls: "gone 4100,table,remove 7,table", segments: []bootstrapSegment{first}, tables: []string{table(detached(first)), table()}, removeErr: syscall.EINVAL},
		{name: "remained", refusal: remained, calls: "gone 4100,table,remove 7,table", segments: []bootstrapSegment{first}, removed: []bootstrapSegment{first}, tables: []string{table(detached(first))}},
		{name: "unrecorded", refusal: remained, calls: "gone 4100,table,remove 7,table", segments: []bootstrapSegment{first}, removed: []bootstrapSegment{first}, tables: []string{table(detached(first)), table(detached(second))}},
		{name: "unrecorded_after_none", refusal: remained, calls: "gone 4100,table", tables: []string{table(detached(first))}},
	}
	for name, edit := range map[string]func(*bootstrapSegment){
		"key":     func(s *bootstrapSegment) { s.key++ },
		"mode":    func(s *bootstrapSegment) { s.mode |= 01000 },
		"size":    func(s *bootstrapSegment) { s.size++ },
		"creator": func(s *bootstrapSegment) { s.creator++ },
		"last":    func(s *bootstrapSegment) { s.last++ },
		"uid":     func(s *bootstrapSegment) { s.uid++ },
		"gid":     func(s *bootstrapSegment) { s.gid++ },
		"cuid":    func(s *bootstrapSegment) { s.cuid++ },
		"cgid":    func(s *bootstrapSegment) { s.cgid++ },
		"atime":   func(s *bootstrapSegment) { s.atime++ },
		"ctime":   func(s *bootstrapSegment) { s.ctime++ },
	} {
		releases = append(releases, releaseCase{name: "changed_" + name, refusal: changed + "\n" + remained, calls: "gone 4100,table,table",
			segments: []bootstrapSegment{first}, tables: []string{table(with(detached(first), edit))}})
	}
	for _, test := range releases {
		t.Run("release_"+test.name, func(t *testing.T) {
			fake := &bootstrapFake{tables: test.tables, alive: test.alive, removeErr: test.removeErr}
			removed, err := bootstrapCustody{child: child, segments: test.segments}.release(fake.kernel())
			checkRefusal(t, err, test.refusal)
			if !slices.Equal(removed, test.removed) {
				t.Errorf("removed segments %s, want exactly %s", segmentLabel(removed), segmentLabel(test.removed))
			}
			if calls := strings.Join(fake.calls, ","); calls != test.calls {
				t.Errorf("calls %s, want %s", calls, test.calls)
			}
		})
	}

	t.Run("hold_then_release", func(t *testing.T) {
		fake := &bootstrapFake{processes: []string{stopped}, tables: []string{
			table(first, foreign, second), table(detached(first), foreign, detached(second)), table(foreign, detached(second)), table(foreign),
		}}
		custody, err := fake.kernel().holdSegments(child, user)
		checkRefusal(t, err, "")
		removed, err := custody.release(fake.kernel())
		checkRefusal(t, err, "")
		if segmentLabel(removed) != "7 8" || segmentLabel(nil) != "none" {
			t.Errorf("removed segments %s, want 7 8", segmentLabel(removed))
		}
		if calls, want := strings.Join(fake.calls, ","), whole+",gone 4100,table,remove 7,table,remove 8,table"; calls != want {
			t.Errorf("calls %s, want %s", calls, want)
		}
	})
}
