package localcell

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"golang.org/x/sys/unix"
)

func TestUpdatePGStopAnswers(t *testing.T) {
	for _, row := range []struct {
		name, control string
		empty         bool
		want          updateExitState
	}{
		{"clean", "shut down", true, updatePGStopClean},
		{"prepared", "shut down", false, updateExitUnknown},
		{"production", "in production", true, updatePGStopDirty},
		{"crash_recovery", "in crash recovery", true, updatePGStopDirty},
		{"starting", "starting up", true, updatePGStopDirty},
		{"shutting_down", "shutting down", true, updatePGStopDirty},
		{"archive", "in archive recovery", true, updateExitUnknown},
		{"unreadable", "", true, updateExitUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := classifyUpdatePGStop(row.control, row.empty); got != row.want {
				t.Fatalf("control disposition = %v, want %v", got, row.want)
			}
		})
	}
	var store updateStore
	for _, row := range []struct {
		name string
		exit updateExitState
		want updateExitState
	}{
		{"still_running", updateExitStillThere, updateExitStillThere},
		{"final_evidence_due", updateExitNeedsFinalEvidence, updateExitNeedsFinalEvidence},
		{"missing_permit", updateExitMissingPermit, updateExitMissingPermit},
		{"unproved", updateExitUnknown, updateExitUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			got := store.finishUpdatePGStop(t.Context(), updatePermitScope{}, updateExitResult{state: row.exit}, false)
			if got.state != row.want || got.mayBeDirty {
				t.Fatalf("exit disposition = %v, want %v", got.state, row.want)
			}
		})
	}
	t.Run("closed_reasons", func(t *testing.T) {
		for n := range 256 {
			r := updateExitReason(n)
			if validUpdateExitReason(r) != (r == updateExitAbort || r == updateExitCommit) {
				t.Fatalf("reason %d has the wrong validity", n)
			}
		}
	})
}

func TestUpdatePGStopArtifacts(t *testing.T) {
	for _, row := range []struct {
		name, pid, lock          string
		socket, prepared, reused bool
		dirty                    bool
		want                     updateExitState
	}{
		{name: "nothing_left", want: updatePGStopClean},
		{name: "unneeded_wal_segment_size", want: updatePGStopClean},
		{name: "leftover_pid", pid: "own", want: updatePGStopClean},
		{name: "leftover_lock", lock: "own", want: updatePGStopClean},
		{name: "leftover_socket", pid: "own", lock: "own", socket: true, want: updatePGStopClean},
		{name: "reused_pid_from_earlier_boot", pid: "live", lock: "live", socket: true, reused: true, want: updatePGStopClean},
		{name: "unattributed_socket", socket: true},
		{name: "foreign_pid", pid: "live", lock: "own", socket: true},
		{name: "foreign_pid_alone", pid: "live"},
		{name: "foreign_lock", pid: "own", lock: "live", socket: true},
		{name: "empty_pid", pid: "empty", lock: "own", socket: true, want: updatePGStopClean},
		{name: "empty_pid_clean", pid: "empty", want: updatePGStopClean},
		{name: "empty_pid_dirty", pid: "empty", dirty: true, want: updatePGStopDirty},
		{name: "one_line_pid_clean", pid: "one_line", want: updatePGStopClean},
		{name: "one_line_pid_dirty", pid: "one_line", dirty: true, want: updatePGStopDirty},
		{name: "empty_lock_clean", lock: "empty", want: updatePGStopClean},
		{name: "empty_lock_dirty", lock: "empty", dirty: true, want: updatePGStopDirty},
		{name: "one_line_lock_clean", lock: "one_line", want: updatePGStopClean},
		{name: "one_line_lock_dirty", lock: "one_line", dirty: true, want: updatePGStopDirty},
		{name: "empty_pid_beside_own_lock", pid: "empty", lock: "own", want: updatePGStopClean},
		{name: "empty_lock_beside_own_pid", pid: "own", lock: "empty", want: updatePGStopClean},
		{name: "both_empty", pid: "empty", lock: "empty", want: updatePGStopClean},
		{name: "both_empty_with_socket", pid: "empty", lock: "empty", socket: true, want: updatePGStopClean},
		{name: "empty_pid_with_unattributed_socket", pid: "empty", socket: true},
		{name: "two_line_foreign_pid", pid: "two_lines"},
		{name: "empty_pid_wrong_mode", pid: "mode"},
		{name: "empty_pid_second_name", pid: "second_name"},
		{name: "empty_pid_link", pid: "link"},
		{name: "two_line_foreign_lock", lock: "two_lines"},
		{name: "empty_lock_wrong_mode", lock: "mode"},
		{name: "empty_lock_second_name", lock: "second_name"},
		{name: "empty_lock_link", lock: "link"},
		{name: "unreadable_pid", pid: "unreadable", lock: "own", socket: true},
		{name: "foreign_data_directory", pid: "directory"},
		{name: "different_start_epoch", pid: "own", lock: "epoch"},
		{name: "invalid_socket_location", lock: "socketdir", socket: true},
		{name: "prepared_transaction", prepared: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			store := f.store
			scope := f.intent.Scope
			writeUpdateBarrierPG(t, store.cell)
			script := filepath.Join(store.cell.cfg.Binaries.PostgresDir, "pg_controldata")
			control, err := os.ReadFile(script)
			updateHoldCheck(t, err)
			control = []byte(strings.Replace(string(control), "#!/bin/sh\n", "#!/bin/sh\n[ -d pg_twophase ] || exit 16\n", 1))
			control = append(control, "printf '%s\\n' 'max_connections setting: 10' 'max_worker_processes setting: 1' 'max_wal_senders setting: 0' 'max_prepared_xacts setting: 0' 'max_locks_per_xact setting: 64'\n"...)
			if row.dirty {
				control = []byte(strings.Replace(string(control), "state: shut down", "state: in production", 1))
			}
			if row.name == "unneeded_wal_segment_size" {
				control = append(control, "printf '%s\\n' 'Bytes per WAL segment: 3145728'\n"...)
			}
			writeUpdateTargetControl(t, &store, f.intent.Program, control)
			op := store.cell.path("journal", "updates", scope.Operation)
			data := filepath.Join(op, "copy", "pg")
			socket := filepath.Join(op, updatePGConfigDir, updatePGSocketDir)
			endpoint, err := filepath.Rel(store.cell.cfg.Root, socket)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.MkdirAll(filepath.Join(data, "pg_twophase"), 0o700))
			updateHoldCheck(t, os.MkdirAll(socket, 0o700))
			const absentPID = 2147483647
			f.intent.Role, f.intent.Endpoint = updatePGPermitRole(false), endpoint
			permit := updatePermitObservation{State: updatePermitPermitted, Intent: f.intent, Binding: updatePermitBinding{PID: absentPID}}
			lockData := func(kind string) string {
				pid, dir, epoch, endpoint := absentPID, data, 100, updatePGSocketRelative
				switch kind {
				case "live":
					pid = os.Getpid()
				case "empty":
					return ""
				case "one_line":
					return fmt.Sprintf("%d\n%s", pid, data[:len(data)/2])
				case "two_lines":
					return fmt.Sprintf("%d\n%s\n", pid, op)
				case "unreadable":
					return fmt.Sprintf("unknown\n%s\n%d\n%d\n%s\n", dir, epoch, updatePGPort, endpoint)
				case "directory":
					dir = op
				case "epoch":
					epoch++
				case "socketdir":
					endpoint = "elsewhere"
				}
				return fmt.Sprintf("%d\n%s\n%d\n%d\n%s\n", pid, dir, epoch, updatePGPort, endpoint)
			}
			files := map[string]string{}
			if row.pid != "" {
				files[filepath.Join(data, "postmaster.pid")] = row.pid
			}
			if row.lock != "" {
				files[filepath.Join(socket, updatePGSocketName+".lock")] = row.lock
			}
			for path, kind := range files {
				if slices.Contains(unsafeLeftoverForms, kind) {
					plantUnsafeLeftover(t, path, filepath.Join(op, "beside"), kind)
					continue
				}
				updateHoldCheck(t, os.WriteFile(path, []byte(lockData(kind)), 0o600))
			}
			if row.socket {
				dir, err := openUpdatePGDir(unix.AT_FDCWD, socket)
				updateHoldCheck(t, err)
				listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: updatePGSocketPath(dir), Net: "unix"})
				if errors.Is(err, unix.EPERM) {
					updateHoldCheck(t, dir.Close())
					_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: this host refuses Unix sockets\n", t.Name())
					t.Skip("this host refuses Unix sockets")
				}
				updateHoldCheck(t, err)
				listener.SetUnlinkOnClose(false)
				updateHoldCheck(t, listener.Close())
				updateHoldCheck(t, dir.Close())
			}
			if row.prepared {
				updateHoldCheck(t, os.WriteFile(filepath.Join(data, "pg_twophase", "00000001"), nil, 0o600))
			}
			permits := []updatePermitObservation{permit}
			if row.reused {
				intent := f.intent
				intent.Boot, intent.ParentIdentity = updateExitOldBoot, updateExitOldBoot+":1"
				permitUpdateExitChild(t, store, intent, updateExitChild{pid: os.Getpid(), birth: updateExitOldBoot + ":2"})
				fake := newCensusFake()
				fake.namespace = f.intent.Namespace
				survey := &processSurvey{proc: fake, root: op, uid: censusFakeUser, self: censusFakeSelf}
				send := func(int, unix.Signal, *unix.Siginfo, int) error {
					t.Fatal("departure proof tried to signal the unrelated test process")
					return unix.EPERM
				}
				exit := store.proveUpdateExitWithMode(t.Context(), scope, updateExitCommit, nil, nil, survey, send, time.Second, updateExitFast)
				if exit.allGone == nil || len(exit.allGone.postgres) != 1 {
					t.Fatal("prior-boot permit did not produce a departure proof")
				}
				permits = exit.allGone.postgres
			}
			for range 2 {
				if got := store.readStoppedUpdatePostgres(t.Context(), scope, permits); got != row.want {
					t.Fatalf("stopped copy disposition = %v, want %v", got, row.want)
				}
			}
			removed := row.want == updatePGStopClean || row.want == updatePGStopDirty
			for path := range files {
				_, err := os.Lstat(path)
				if removed && !errors.Is(err, os.ErrNotExist) || !removed && err != nil {
					t.Fatal("lock file removal disagrees with attribution")
				}
			}
			if row.socket {
				_, err := os.Lstat(filepath.Join(socket, updatePGSocketName))
				if removed && !errors.Is(err, os.ErrNotExist) || !removed && err != nil {
					t.Fatal("socket removal disagrees with attribution")
				}
			}
		})
	}
}

func TestUpdatePGStopNative(t *testing.T) {
	roles := []updatePGRole{updatePGBootstrap}
	t.Run("committed_with_client", func(t *testing.T) {
		f := newUpdatePGNativeFixture(t, roles)
		scope := f.start.intent.Scope
		expected := []updateExitExpectation{{f.process.Attempt, "postmaster", updatePermitPermitted}}
		if got := f.store.stopUpdatePostgres(f.ctx, scope, updateExitCommit, expected, nil); got.state != updateExitNeedsFinalEvidence {
			t.Fatalf("missing final SQL evidence returned %v", got.state)
		}
		dir, err := openUpdatePGDir(unix.AT_FDCWD, f.socketDir)
		updateHoldCheck(t, err)
		defer func() { _ = dir.Close() }()
		cfg, err := updatePGClientConfig(f.start.password)
		updateHoldCheck(t, err)
		conn, _, err := dialUpdatePG(f.ctx, dir, f.process)
		updateHoldCheck(t, err)
		defer func() { _ = conn.Close() }()
		cfg.DialFunc = func(context.Context, string, string) (net.Conn, error) { return conn, nil }
		client, err := pgconn.ConnectConfig(f.ctx, cfg)
		updateHoldCheck(t, err)
		defer func() { _ = client.Close(f.ctx) }()
		result := f.store.stopUpdatePostgres(f.ctx, scope, updateExitCommit, expected, func(_ context.Context, intent updatePermitIntent, bind updatePermitBinding) bool {
			return intent.Scope == scope && intent.Attempt == f.process.Attempt && bind.PID == f.process.PID && bind.Identity == f.process.Identity
		})
		if result.state != updatePGStopClean || result.allGone == nil || result.mayBeDirty {
			t.Fatalf("stop with connected client returned %v", result.state)
		}
		if _, err := client.Exec(f.ctx, "SELECT 1").ReadAll(); err == nil {
			t.Fatal("client survived the private shutdown")
		}
	})
	t.Run("cut_after_fast_request", func(t *testing.T) {
		f := newUpdatePGNativeFixture(t, roles)
		scope := f.start.intent.Scope
		ctx, cancel := context.WithCancel(f.ctx)
		defer cancel()
		survey := f.store.cell.processSurvey(processCensusProc{})
		survey.root = f.store.cell.path("journal", "updates", scope.Operation)
		sent := false
		old := f.store.proveUpdateExitWithMode(ctx, scope, updateExitAbort, nil, nil, survey, func(fd int, sig unix.Signal, info *unix.Siginfo, flags int) error {
			err := unix.PidfdSendSignal(fd, sig, info, flags)
			sent = err == nil && sig == unix.SIGINT
			cancel()
			return err
		}, time.Second, updateExitFast)
		if !sent || old.allGone != nil {
			t.Fatal("cut failed to interrupt after requesting fast shutdown")
		}
		if got := f.store.stopUpdatePostgres(f.ctx, scope, updateExitAbort, nil, nil); got.state != updatePGStopClean {
			t.Fatalf("fresh stop after an interrupted request returned %v", got.state)
		}
	})
	t.Run("hard_abort_reports_dirty", func(t *testing.T) {
		f := newUpdatePGNativeFixture(t, roles)
		fd := int(f.process.Handle.Fd())
		updateHoldCheck(t, unix.PidfdSendSignal(fd, unix.SIGSTOP, nil, 0))
		defer func() { _ = unix.PidfdSendSignal(fd, unix.SIGCONT, nil, 0) }()
		status := filepath.Join("/proc", strconv.Itoa(f.process.PID), "status")
		for {
			raw, err := os.ReadFile(status)
			updateHoldCheck(t, err)
			if strings.Contains(string(raw), "State:\tT (stopped)") {
				break
			}
			select {
			case <-f.ctx.Done():
				t.Fatal("native postmaster did not pause")
			case <-time.After(10 * time.Millisecond):
			}
		}
		timeout := f.store.cell.cfg.Timeout
		defer func() { f.store.cell.cfg.Timeout = timeout }()
		f.store.cell.cfg.Timeout = 300 * time.Millisecond
		scope := f.start.intent.Scope
		if got := f.store.stopUpdatePostgres(f.ctx, scope, updateExitAbort, nil, nil); got.state != updateExitStillThere || got.mayBeDirty {
			t.Fatalf("bounded fast stop of paused server returned %v", got.state)
		}
		for {
			got := f.store.hardAbortUpdatePostgres(f.ctx, scope, nil)
			if got.allGone != nil {
				if got.state != updatePGStopDirty || !got.mayBeDirty {
					t.Fatalf("hard abort disposition = %v, dirty risk = %t", got.state, got.mayBeDirty)
				}
				break
			}
			select {
			case <-f.ctx.Done():
				t.Fatal("hard abort did not prove the operation departed")
			case <-time.After(25 * time.Millisecond):
			}
		}
	})
}

func TestUpdatePGStopLockAttribution(t *testing.T) {
	const pid = 2147483647
	p := updatePermitObservation{State: updatePermitPermitted, Intent: updatePermitIntent{
		Endpoint: "sock", Boot: updateExitOldBoot, Attempt: "attempt_aaaaaaaaaaaaaaaa"},
		Binding: updatePermitBinding{PID: pid, Identity: updateExitOldBoot + ":1"}}
	earlier := p
	earlier.Intent.Boot = updatePermitFixtureIntent().Boot
	earlier.Intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
	earlier.Binding.Identity = earlier.Intent.Boot + ":2"
	own := strconv.Itoa(pid) + "\n/data\n1\n5432\n" + updatePGSocketRelative + "\n"
	for _, row := range []struct {
		name, body string
		permits    []updatePermitObservation
		want       bool
	}{
		{"exact", own, []updatePermitObservation{p}, true},
		{"no_permit", own, nil, false},
		{"duplicate_pid", own, []updatePermitObservation{p, earlier}, true},
		{"bad_epoch", strings.Replace(own, "\n1\n", "\n0\n", 1), []updatePermitObservation{p}, false},
		{"bad_port", strings.Replace(own, "\n5432\n", "\n5433\n", 1), []updatePermitObservation{p}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			if updatePGStopOwns(&updatePGStopNode{lines: strings.Split(row.body, "\n")}, row.permits, "/data", "sock", true) != row.want {
				t.Fatal("socket lock made the wrong attribution")
			}
		})
	}
}

func TestUpdatePGStopRetainsChangedObjects(t *testing.T) {
	for _, row := range []string{"hold_lost", "directory_rebound", "file_rebound", "wrong_kind", "symlink", "hard_link", "empty_record"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			store := f.store
			path := f.store.cell.path(f.intent.Endpoint)
			dir, err := openUpdatePGDir(unix.AT_FDCWD, path)
			updateHoldCheck(t, err)
			defer func() { _ = dir.Close() }()
			const leaf = "postmaster.pid"
			name := filepath.Join(path, leaf)
			if row == "empty_record" {
				updateHoldCheck(t, os.WriteFile(name, nil, 0o600))
				if node, err := updatePGStopEntry(dir, leaf, unix.S_IFREG); node != nil || err != errUpdatePGForeign {
					t.Fatal("empty lock file did not return a foreign entry error")
				}
				return
			}
			updateHoldCheck(t, os.WriteFile(name, []byte("123\n/data\n1\n"), 0o600))
			if row == "wrong_kind" {
				if _, err := updatePGStopEntry(dir, leaf, unix.S_IFSOCK); err == nil {
					t.Fatal("foreign object passed socket observation")
				}
				return
			}
			if row == "symlink" || row == "hard_link" {
				link := filepath.Join(path, "link")
				if row == "symlink" {
					updateHoldCheck(t, os.Symlink(name, link))
				} else {
					updateHoldCheck(t, os.Link(name, link))
				}
				if _, err := updatePGStopEntry(dir, "link", unix.S_IFREG); err == nil {
					t.Fatal("foreign object passed lock-file observation")
				}
				return
			}
			node, err := updatePGStopEntry(dir, leaf, unix.S_IFREG)
			updateHoldCheck(t, err)
			stopped, cancel := context.WithCancel(t.Context())
			defer cancel()
			checkPath := name
			switch row {
			case "hold_lost":
				cancel()
			case "directory_rebound":
				detached := path + "-detached"
				updateHoldCheck(t, os.Rename(path, detached))
				updateHoldCheck(t, os.Mkdir(path, 0o700))
				checkPath = filepath.Join(detached, leaf)
			case "file_rebound":
				updateHoldCheck(t, os.Rename(name, name+".old"))
				updateHoldCheck(t, os.WriteFile(name, []byte("replacement"), 0o600))
			}
			if store.reapUpdatePGStopEntries(stopped, dir, path, node) {
				t.Fatal("a lock-file effect proceeded without matching held identity")
			}
			if _, err := os.Stat(checkPath); err != nil {
				t.Fatal("a refused removal changed an observed object")
			}
		})
	}
}

func TestUpdatePGStopDepartureOnly(t *testing.T) {
	f := newUpdateProcessFixture(t)
	scope := f.intent.Scope
	for _, row := range []struct {
		name      string
		goneScope updatePermitScope
		want      updateExitState
	}{
		{"never_started", scope, updatePGStopNotStarted},
		{"foreign_scope", updatePermitScope{}, updateExitUnknown},
	} {
		t.Run(row.name, func(t *testing.T) {
			exit := updateExitResult{allGone: &updateAllGone{scope: row.goneScope}}
			if got := f.store.finishUpdatePGStop(t.Context(), scope, exit, false); got.state != row.want {
				t.Fatalf("departure-only disposition = %v, want %v", got.state, row.want)
			}
		})
	}
	if !f.store.finishUpdatePGStop(t.Context(), scope, updateExitResult{}, true).mayBeDirty {
		t.Fatal("an inconclusive hard abort concealed possible dirty data")
	}
}
