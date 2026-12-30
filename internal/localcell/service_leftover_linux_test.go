package localcell

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	serviceLeftoverOld     = "linux:leftover-old"
	serviceLeftoverOlder   = "linux:leftover-older"
	serviceLeftoverPIDFile = "pg/postmaster.pid"
)

func serviceLeftoverCell(t *testing.T, stored string) (*Cell, string) {
	t.Helper()
	c, d := serviceMaintenanceCell(t, true)
	if err := privateDir(c.path("pg"), true); err != nil {
		t.Fatal("cannot prepare leftover data directory")
	}
	if stored != "" {
		repairFaultJSON(t, c, "service/boot.json", serviceBootRecord{d.InstallationID, stored})
	}
	return c, serviceMaintenanceNativeBoot(t)
}

func serviceLeftoverRecord(c *Cell, component, boot string, pid int) ProcessRecord {
	return ProcessRecord{Root: c.cfg.Root, Component: component, StartTime: boot + ":7", PID: pid}
}

func serviceLeftoverBoot(t *testing.T, c *Cell, boot string) {
	t.Helper()
	d, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("leftover descriptor unreadable")
	}
	var saved serviceBootRecord
	if err := readJSON(t.Context(), c.path("service", "boot.json"), &saved); err != nil || saved != (serviceBootRecord{d.InstallationID, boot}) {
		t.Fatal("current boot and installation were not published")
	}
}

func serviceLeftoverSettled(t *testing.T, c *Cell, boot string) {
	t.Helper()
	for _, name := range []string{serviceLeftoverPIDFile, "run/postgres.json", "run/server.json", "run/worker.json"} {
		repairFaultPresent(t, c, name, false)
	}
	serviceLeftoverBoot(t, c, boot)
}

func serviceLeftoverStartChild(t *testing.T, dir string, hidden bool) (int, func()) {
	t.Helper()
	program, err := os.Executable()
	if err != nil {
		t.Fatal("cannot locate leftover child executable")
	}
	cmd := exec.Command(program, "-test.run=^TestServiceLeftoverHelperProcess$", "--", "leftover-child", strconv.FormatBool(hidden))
	cmd.Dir, cmd.Env = dir, []string{}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal("cannot open leftover child input")
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		_ = input.Close()
		t.Fatal("cannot open leftover child output")
	}
	if err := cmd.Start(); err != nil {
		_ = input.Close()
		_ = output.Close()
		t.Fatal("cannot start leftover child")
	}
	finish := sync.OnceFunc(func() {
		_ = input.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	t.Cleanup(finish)
	stuck := time.AfterFunc(time.Minute, func() { _ = cmd.Process.Kill() })
	defer stuck.Stop()
	if line, err := bufio.NewReader(output).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatal("leftover child failed its ready handshake")
	}
	return cmd.Process.Pid, finish
}

func serviceLeftoverChild(t *testing.T, dir string, hidden bool) int {
	t.Helper()
	if hidden && os.Geteuid() == 0 {
		t.Skip("NOT RUN: hidden procfs links need a non-root caller")
	}
	pid, _ := serviceLeftoverStartChild(t, dir, hidden)
	before, alive, err := processIdentity(pid)
	if err != nil || !alive {
		t.Fatal("ready leftover child was not observable")
	}
	t.Cleanup(func() {
		if after, alive, err := processIdentity(pid); err != nil || !alive || after != before {
			t.Error("leftover child was disturbed")
		}
	})
	return pid
}

func serviceLeftoverGone(t *testing.T) int {
	t.Helper()
	pid, finish := serviceLeftoverStartChild(t, t.TempDir(), false)
	finish()
	if _, alive, err := processIdentity(pid); err != nil || alive {
		t.Fatal("leftover child PID did not become vacant")
	}
	return pid
}

func TestServiceLeftoverHelperProcess(t *testing.T) {
	args := os.Args
	if len(args) < 4 || args[len(args)-3] != "--" || args[len(args)-2] != "leftover-child" {
		return
	}
	if args[len(args)-1] == "true" && unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil {
		t.Fatal("cannot hide leftover child links")
	}
	fmt.Println("ready")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal("cannot read leftover child input")
	}
}

func serviceLeftoverEpoch(t *testing.T, pid int) int64 {
	t.Helper()
	start, err := processStartedAt(pid)
	if err != nil {
		t.Fatal("cannot observe leftover child start time")
	}
	return start.Unix()
}

func serviceLeftoverStartup(ctx context.Context, c *Cell) error {
	s := newSupervisor(c, SupervisorPolicy{})
	s.pendingStartup = serviceStartupReconcile
	return s.resumeServiceStartup(ctx)
}

func serviceLeftoverSite(t *testing.T, err error, site string) {
	t.Helper()
	var failure *serviceFailure
	if !errors.As(err, &failure) || failure.site != site {
		t.Fatalf("leftover startup did not fail at %s", site)
	}
}

func TestServiceLeftoverNumber(t *testing.T) {
	for _, process := range []string{"gone", "elsewhere", "hidden", "in_pg"} {
		for _, record := range []string{"unnamed", "named", "other"} {
			t.Run(process+"/"+record, func(t *testing.T) {
				c, boot := serviceLeftoverCell(t, serviceLeftoverOld)
				var pid int
				epoch := int64(1)
				switch process {
				case "gone":
					pid = serviceLeftoverGone(t)
				case "elsewhere":
					pid = serviceLeftoverChild(t, t.TempDir(), false)
					epoch = serviceLeftoverEpoch(t, pid)
				case "hidden", "in_pg":
					pid = serviceLeftoverChild(t, c.path("pg"), process == "hidden")
					if process == "hidden" {
						epoch = serviceLeftoverEpoch(t, pid)
					}
				}
				repairFaultPostmaster(t, c, pid, epoch)
				if record != "unnamed" {
					recorded := pid
					if record == "other" {
						recorded = serviceLeftoverGone(t)
					}
					repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", serviceLeftoverOld, recorded))
				}
				if process == "in_pg" {
					before := serviceMaintenanceSnapshot(t, c)
					serviceMaintenanceExactError(t, c.reconcileServiceBoot(t.Context()), ErrServiceOwnershipConflict, "")
					serviceMaintenanceUnchanged(t, c, before)
					startupErr := serviceLeftoverStartup(t.Context(), c)
					serviceLeftoverSite(t, startupErr, "startup_reconcile")
					if !errors.Is(startupErr, ErrServiceOwnershipConflict) {
						t.Fatal("startup reconciliation lost the ownership conflict")
					}
					serviceMaintenanceUnchanged(t, c, before)
					return
				}
				if c.reconcileServiceBoot(t.Context()) != nil {
					t.Fatal("old boot rejected a vacant or foreign postmaster number")
				}
				serviceLeftoverSettled(t, c, boot)
			})
		}
	}
}

func TestServiceLeftoverTorn(t *testing.T) {
	for _, name := range []string{"empty", "zeros", "number", "number_line", "cut_path", "same_boot"} {
		t.Run(name, func(t *testing.T) {
			if name == "same_boot" {
				boot := serviceMaintenanceNativeBoot(t)
				c, _ := serviceLeftoverCell(t, boot)
				repairFaultWrite(t, c, serviceLeftoverPIDFile, nil)
				err := serviceLeftoverStartup(t.Context(), c)
				serviceMaintenanceExactError(t, err, nil, "PostgreSQL data directory identity mismatch")
				serviceLeftoverSite(t, err, "startup_stop")
				serviceMaintenanceParityFile(t, c, serviceLeftoverPIDFile, nil)
				return
			}
			c, boot := serviceLeftoverCell(t, serviceLeftoverOld)
			var data []byte
			switch name {
			case "zeros":
				data = make([]byte, 64)
			case "number", "number_line", "cut_path":
				pid := serviceLeftoverChild(t, c.path("pg"), false)
				data = strconv.AppendInt(data, int64(pid), 10)
				if name != "number" {
					data = append(data, '\n')
				}
				if name == "cut_path" {
					pg := c.path("pg")
					data = append(data, pg[:len(pg)/2]...)
				}
			}
			repairFaultWrite(t, c, serviceLeftoverPIDFile, data)
			repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", serviceLeftoverOld, serviceLeftoverGone(t)))
			if c.reconcileServiceBoot(t.Context()) != nil {
				t.Fatal("old boot refused a torn process file")
			}
			serviceLeftoverSettled(t, c, boot)
		})
	}
}

func TestServiceLeftoverRefuses(t *testing.T) {
	for _, name := range []string{"other_folder", "no_number", "zero", "one", "minus_one", "standalone", "too_large", "standalone_gone", "no_start_in_pg", "no_start_elsewhere"} {
		t.Run(name, func(t *testing.T) {
			c, boot := serviceLeftoverCell(t, serviceLeftoverOld)
			pid := serviceLeftoverGone(t)
			repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", serviceLeftoverOld, pid))
			number, dir := strconv.Itoa(pid), c.path("pg")
			want := "invalid PostgreSQL process identity"
			switch name {
			case "other_folder":
				dir, want = t.TempDir(), "PostgreSQL data directory identity mismatch"
			case "no_number":
				number = "x"
			case "zero":
				number = "0"
			case "one":
				number = "1"
			case "minus_one":
				number = "-1"
			case "standalone":
				number = strconv.Itoa(-serviceLeftoverChild(t, t.TempDir(), false))
			case "standalone_gone":
				number = "-" + number
			}
			data := fmt.Appendf(nil, "%s\n%s\n1\n", number, dir)
			switch name {
			case "too_large":
				data, want = make([]byte, 8193), "invalid PostgreSQL process record"
			case "no_start_in_pg":
				pid := serviceLeftoverChild(t, dir, false)
				data = fmt.Appendf(nil, "%d\n%s\n", pid, dir)
				// Name the child so the old start reached the epoch check.
				repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", serviceLeftoverOld, pid))
			case "no_start_elsewhere":
				pid := serviceLeftoverChild(t, t.TempDir(), false)
				data = fmt.Appendf(nil, "%d\n%s\n", pid, dir)
			}
			repairFaultWrite(t, c, serviceLeftoverPIDFile, data)
			before := serviceMaintenanceSnapshot(t, c)
			err := c.reconcileServiceBoot(t.Context())
			switch name {
			case "standalone_gone":
				if err != nil {
					t.Fatal("old boot refused an exited standalone backend")
				}
				serviceMaintenanceParityFile(t, c, serviceLeftoverPIDFile, data)
				repairFaultPresent(t, c, "run/postgres.json", false)
				serviceLeftoverBoot(t, c, boot)
			case "no_start_elsewhere":
				if err != nil {
					t.Fatal("old boot required an epoch for a foreign process")
				}
				serviceLeftoverSettled(t, c, boot)
			case "no_start_in_pg":
				serviceMaintenanceExactError(t, err, ErrServiceOwnershipConflict, "")
				serviceMaintenanceUnchanged(t, c, before)
			default:
				serviceMaintenanceExactError(t, err, nil, want)
				serviceMaintenanceUnchanged(t, c, before)
			}
		})
	}
}

func TestServiceLeftoverRecord(t *testing.T) {
	for _, name := range []string{"older", "older_with_number", "two_boots", "current", "foreign_root", "foreign_component", "number_one", "pending", "no_boot", "damaged"} {
		t.Run(name, func(t *testing.T) {
			c, boot := serviceLeftoverCell(t, serviceLeftoverOld)
			pid := serviceLeftoverGone(t)
			repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", serviceLeftoverOlder, pid))
			if name != "older" && name != "two_boots" {
				// The epoch would allow the old time check if the PID were named.
				repairFaultPostmaster(t, c, serviceLeftoverChild(t, t.TempDir(), false), 1)
			}
			switch name {
			case "older", "older_with_number", "two_boots":
				if name == "two_boots" {
					for _, component := range []string{"server", "worker"} {
						repairFaultJSON(t, c, "run/"+component+".json", serviceLeftoverRecord(c, component, serviceLeftoverOld, pid))
					}
				}
				if c.reconcileServiceBoot(t.Context()) != nil {
					t.Fatal("start refused a record from an older boot")
				}
				serviceLeftoverSettled(t, c, boot)
				return
			}
			record := serviceLeftoverRecord(c, "server", serviceLeftoverOld, pid)
			switch name {
			case "current":
				record.StartTime = boot + ":7"
			case "foreign_root":
				record.Root = t.TempDir()
			case "foreign_component":
				record.Component = "worker"
			case "number_one":
				record.PID = 1
			case "pending":
				record.LaunchPending = true
			case "no_boot":
				record.StartTime = "x"
			}
			if name == "damaged" {
				repairFaultWrite(t, c, "run/server.json", []byte("{"))
			} else {
				repairFaultJSON(t, c, "run/server.json", record)
			}
			before := serviceMaintenanceSnapshot(t, c)
			serviceMaintenanceExactError(t, c.reconcileServiceBoot(t.Context()), ErrServiceOwnershipConflict, "")
			serviceMaintenanceUnchanged(t, c, before)
		})
	}
}

func TestServiceLeftoverFirstStart(t *testing.T) {
	for _, name := range []string{"older", "beside_current", "beside_damaged", "torn_file", "cut", "current_alone", "current_foreign"} {
		t.Run(name, func(t *testing.T) {
			c, boot := serviceLeftoverCell(t, "")
			recorded := serviceLeftoverOld
			if name == "current_alone" || name == "current_foreign" {
				recorded = boot
			}
			switch name {
			case "torn_file":
				repairFaultWrite(t, c, serviceLeftoverPIDFile, nil)
			case "current_alone":
				repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", recorded, serviceLeftoverGone(t)))
			default:
				pid := serviceLeftoverChild(t, t.TempDir(), false)
				repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", recorded, pid))
			}
			switch name {
			case "beside_current":
				repairFaultJSON(t, c, "run/server.json", serviceLeftoverRecord(c, "server", boot, serviceLeftoverGone(t)))
			case "beside_damaged":
				repairFaultWrite(t, c, "run/server.json", []byte("{"))
			case "cut":
				repairFaultJSON(t, c, "run/server.json", serviceLeftoverRecord(c, "server", serviceLeftoverOld, serviceLeftoverGone(t)))
			}
			before := serviceMaintenanceSnapshot(t, c)
			switch name {
			case "cut":
				serviceLeftoverFirstStartCut(t, c)
				serviceMaintenanceUnchanged(t, c, before)
				return
			case "beside_damaged", "torn_file":
				if c.reconcileServiceBoot(t.Context()) != nil {
					t.Fatal("first reconciliation refused preexisting evidence")
				}
				serviceMaintenanceParityUnchanged(t, c, before, "service/boot.json")
			case "beside_current", "current_foreign":
				err := serviceLeftoverStartup(t.Context(), c)
				serviceMaintenanceExactError(t, err, nil, "local cell process identity mismatch; refusing to signal")
				serviceLeftoverSite(t, err, "startup_stop")
				serviceMaintenanceParityUnchanged(t, c, before, "service/boot.json")
			case "older", "current_alone":
				if serviceLeftoverStartup(t.Context(), c) != nil {
					t.Fatal("first startup did not pass reconciliation, repair and stop")
				}
				repairFaultPresent(t, c, "run/postgres.json", name == "current_alone")
			}
			serviceLeftoverBoot(t, c, boot)
		})
	}
}

func serviceLeftoverFirstStartCut(t *testing.T, c *Cell) {
	t.Helper()
	l := leaseHolder(t, "kept", unix.F_WRLCK)
	leaseWait.ceiling = 2 * time.Second
	leaseTaken(t, l, c.path("run", "server.json"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cancelAtServiceLeaseBreak(t, l, cancel)
	err := c.reconcileServiceBoot(ctx)
	l.close()
	if !serviceLeaseCut(err) {
		t.Fatal("first reconciliation lost the lease cut")
	}
	if !errors.Is(err, context.Canceled) {
		t.Fatal("first reconciliation lost cancellation of the lease wait")
	}
}

func TestServiceLeftoverLink(t *testing.T) {
	dir := t.TempDir()
	pid := serviceLeftoverChild(t, dir, false)
	for _, name := range []string{"cwd", "symlink", "elsewhere", "gone", "hidden", "other_user", "missing"} {
		t.Run(name, func(t *testing.T) {
			target, number := dir, pid
			switch name {
			case "symlink":
				target = filepath.Join(t.TempDir(), "alias")
				if os.Symlink(dir, target) != nil {
					t.Fatal("cannot prepare the working directory alias")
				}
			case "elsewhere":
				target = t.TempDir()
			case "gone":
				number = serviceLeftoverGone(t)
			case "hidden":
				number = serviceLeftoverChild(t, dir, true)
			case "other_user":
				info, err := os.Lstat("/proc/1/cwd")
				if err != nil || info.Sys().(*syscall.Stat_t).Uid == uint32(os.Geteuid()) {
					t.Skip("NOT RUN: PID 1 working-directory link is absent or has this user as owner")
				}
				number = 1
			case "missing":
				target = filepath.Join(t.TempDir(), "absent")
			}
			got, err := processWorksIn(number, target)
			if name == "missing" {
				serviceMaintenanceExactError(t, err, nil, "localcell: cannot verify process working directory")
				if got {
					t.Fatal("working-directory check matched an absent directory")
				}
				return
			}
			if err != nil {
				t.Fatalf("working-directory check could not judge %s", name)
			}
			want := name == "cwd" || name == "symlink"
			if got != want {
				t.Fatalf("working-directory identity for %s = %t, want %t", name, got, want)
			}
		})
	}
}

func serviceLeftoverRemoval(ctx context.Context, c *Cell) error {
	observed, err := c.Inspect(ctx)
	if err != nil {
		return err
	}
	if err := c.ReconcileRemovalBoot(ctx, observed); err != nil {
		return err
	}
	hold, err := c.HoldForRemoval(ctx)
	if err != nil {
		return err
	}
	return hold.Close()
}

func TestServiceLeftoverRemoval(t *testing.T) {
	for _, name := range []string{"unnamed", "other_record", "torn", "torn_record"} {
		t.Run(name, func(t *testing.T) {
			c, boot := serviceLeftoverCell(t, serviceLeftoverOld)
			pid := serviceLeftoverChild(t, t.TempDir(), false)
			if name == "torn" || name == "torn_record" {
				repairFaultWrite(t, c, serviceLeftoverPIDFile, nil)
			} else {
				repairFaultPostmaster(t, c, pid, serviceLeftoverEpoch(t, pid))
			}
			if name == "other_record" || name == "torn_record" {
				repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", serviceLeftoverOld, serviceLeftoverGone(t)))
			}
			before := serviceMaintenanceSnapshot(t, c)
			err := serviceLeftoverRemoval(t.Context(), c)
			if name == "torn_record" {
				serviceMaintenanceExactError(t, err, nil, "PostgreSQL data directory identity mismatch")
				if errors.Is(err, ErrCellNotStopped) {
					t.Fatal("torn file with a removal boot record was classified as busy")
				}
			} else {
				serviceMaintenanceExactError(t, err, ErrCellNotStopped, "")
			}
			serviceMaintenanceUnchanged(t, c, before)
			if c.reconcileServiceBoot(t.Context()) != nil {
				t.Fatal("startup could not settle state that removal refused")
			}
			serviceLeftoverSettled(t, c, boot)
			if serviceLeftoverRemoval(t.Context(), c) != nil {
				t.Fatal("removal still refused after startup settled the state")
			}
		})
	}
}

func TestServiceLeftoverRepair(t *testing.T) {
	c, d := repairFaultCell(t, "running", true)
	repairFaultJSON(t, c, "service/boot.json", serviceBootRecord{"lc_test", serviceLeftoverOld})
	repairFaultJSON(t, c, "run/postgres.json", serviceLeftoverRecord(c, "postgres", serviceLeftoverOld, serviceLeftoverGone(t)))
	repairFaultPostmaster(t, c, serviceLeftoverChild(t, t.TempDir(), false), 1)
	call := repairFaultPrograms(t, false)
	got := call.run(t, c)
	repairFaultWant(t, got, FaultRepaired, "")
	if !got.StaleBootRecordsRemoved {
		t.Fatal("fault repair did not report stale boot records removed")
	}
	if call.asked != 0 {
		t.Fatal("fault repair asked for programs for a foreign process")
	}
	repairFaultPresent(t, c, "pg/called", false)
	repairFaultPresent(t, c, serviceLeftoverPIDFile, false)
	repairFaultPresent(t, c, "run/postgres.json", false)
	repairFaultCleared(t, c, d)
}

func TestServiceLeftoverRepairTorn(t *testing.T) {
	for _, name := range []string{"older_boot", "same_boot"} {
		t.Run(name, func(t *testing.T) {
			c, d := repairFaultCell(t, "running", true)
			boot := serviceLeftoverOld
			if name == "same_boot" {
				boot = serviceMaintenanceNativeBoot(t)
			}
			repairFaultJSON(t, c, "service/boot.json", serviceBootRecord{"lc_test", boot})
			repairFaultWrite(t, c, serviceLeftoverPIDFile, nil)
			call := repairFaultPrograms(t, true)
			got := call.run(t, c)
			if name == "older_boot" {
				repairFaultWant(t, got, FaultRepaired, "")
				if !got.StaleBootRecordsRemoved {
					t.Fatal("fault repair did not report the torn file removed")
				}
				repairFaultPresent(t, c, serviceLeftoverPIDFile, false)
				repairFaultCleared(t, c, d)
			} else {
				repairFaultWant(t, got, FaultNotStopped, "")
				serviceMaintenanceParityFile(t, c, serviceLeftoverPIDFile, nil)
				if faulted, err := c.ServiceFaulted(); err != nil || !faulted {
					t.Fatal("same-boot repair cleared the fault for a torn file")
				}
			}
			if call.asked != 1 {
				t.Fatal("fault repair did not ask exactly once for programs beside a torn file")
			}
			repairFaultPresent(t, c, "pg/called", false)
		})
	}
}

func TestServiceLeftoverCutInstall(t *testing.T) {
	for _, name := range []string{"no_start", "other_operation"} {
		t.Run(name, func(t *testing.T) {
			c, _ := unitCell(t)
			repairFaultWrite(t, c, ".owner.lock", nil)
			repairFaultWrite(t, c, ".witself-installation.json", []byte("record"))
			operation := "install"
			if name == "other_operation" {
				operation = "stop"
			}
			if c.begin(t.Context(), operation) != nil {
				t.Fatal("cannot begin the cut install fixture operation")
			}
			if privateDir(c.path("pg"), true) != nil {
				t.Fatal("cannot prepare the cut install data directory")
			}
			pid := serviceLeftoverChild(t, t.TempDir(), false)
			data := fmt.Appendf(nil, "%d\n%s\n", pid, c.path("pg"))
			repairFaultWrite(t, c, serviceLeftoverPIDFile, data)
			err := c.StopInterruptedInstall(t.Context())
			if name == "other_operation" {
				serviceMaintenanceExactError(t, err, errRecordedInstall, "")
				serviceMaintenanceParityFile(t, c, serviceLeftoverPIDFile, data)
				return
			}
			if err != nil {
				t.Fatal("interrupted install refused a process file without a whole start line")
			}
			repairFaultPresent(t, c, serviceLeftoverPIDFile, false)
		})
	}
}
