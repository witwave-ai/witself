package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
)

func writeMigrateEndMarker(t *testing.T, path string, data []byte) {
	t.Helper()
	updateHoldCheck(t, os.WriteFile(path+".tmp", data, 0o600))
	updateHoldCheck(t, os.Rename(path+".tmp", path))
}

func readMigrateEndMarker(t *testing.T, path string) []byte {
	t.Helper()
	deadline := time.Now().Add(updateProcessTestLimit)
	for {
		data, err := os.ReadFile(path)
		if !errors.Is(err, os.ErrNotExist) {
			updateHoldCheck(t, err)
			return data
		}
		if time.Now().After(deadline) {
			t.Fatalf("child did not publish %s", filepath.Ext(path))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// The child observes the actual delivery before handing descriptor 3 to the
// production order reader. The executor records entry and never opens SQL.
func TestUpdateMigrationGrantChild(t *testing.T) {
	marker := os.Getenv(updateProcessTestMark)
	if marker == "" {
		return
	}
	if len(os.Args) != 4 || os.Args[2] != "--" {
		t.Fatal("migration child did not receive the restricted argument")
	}
	read := probe.ServerProgramOrderReader(os.Args[3:])
	if read == nil {
		t.Fatal("migration child could not select its restricted reader")
	}
	writeMigrateEndMarker(t, marker+".ready", nil)
	var packet [2048]byte
	peekDeadline := time.Now().Add(updateProcessTestLimit)
	for {
		n, _, err := unix.Recvfrom(3, packet[:], unix.MSG_PEEK|unix.MSG_DONTWAIT)
		if err == nil {
			var wire struct {
				Kind string
				Data struct{ Order *[32]byte }
			}
			if n == 0 {
				writeMigrateEndMarker(t, marker+".wire", nil)
			} else {
				updateHoldCheck(t, json.Unmarshal(packet[:n], &wire))
				if wire.Kind != "grant" || wire.Data.Order == nil {
					t.Fatal("migration child received a packet without an order")
				}
				writeMigrateEndMarker(t, marker+".wire", wire.Data.Order[:])
			}
			break
		}
		if !errors.Is(err, unix.EAGAIN) || time.Now().After(peekDeadline) {
			t.Fatal("could not examine migration delivery at the inherited endpoint")
		}
		time.Sleep(5 * time.Millisecond)
	}
	proof, migration := read()
	if proof != nil || migration == nil {
		t.Fatal("child did not open its original migration order")
	}
	code := migration.Run(func(_ context.Context, _ *pgx.ConnConfig, order update.MigrationOrder, send func(update.MigrationAnswer) error) error {
		writeMigrateEndMarker(t, marker+".executor", order.Binding[:])
		command := readMigrateEndMarker(t, marker+".release")
		if string(command) == "count" {
			n, _, err := unix.Recvfrom(3, packet[:], unix.MSG_DONTWAIT)
			if err != nil || n != 0 {
				t.Fatal("second send did not close the line without delivering another grant")
			}
			writeMigrateEndMarker(t, marker+".count", []byte("1"))
			return errors.New("fixture withheld the answer")
		}
		return send(update.MigrationAnswer{
			MigrationRange: order.MigrationRange, Account: update.MigrationAccountFingerprint(order.Account),
			BackendPID: 23, PostmasterStart: order.PostmasterStart, Binding: order.Binding,
		})
	})
	os.Exit(code)
}

func newMigrateEndLine(t *testing.T) (*probe.UpdateLink, *os.File, unix.Stat_t) {
	t.Helper()
	line, file, err := probe.NewLink()
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = line.Close(); _ = file.Close() })
	var stat unix.Stat_t
	updateHoldCheck(t, unix.Fstat(int(file.Fd()), &stat))
	return line, file, stat
}

func buildMigrateEndOrder(t *testing.T, f updateProcessFixture, grant probe.Grant, version int) ([]string, []string, update.MigrationOrder) {
	t.Helper()
	dir := f.store.cell.path(f.intent.Endpoint)
	var stat unix.Stat_t
	updateHoldCheck(t, unix.Stat(dir, &stat))
	connection := probe.ProgramConnection{
		Directory: dir, Device: uint64(stat.Dev), Inode: stat.Ino,
		Socket: ".s.PGSQL.5432", Password: []byte("fixture-password"),
		PostmasterPID: f.intent.ParentPID, PostmasterCreation: f.intent.ParentIdentity, PostmasterStart: 17,
	}
	versions := update.Schemas{Core: version, Sync: 1}
	args, environment, order, err := probe.BuildMigrationOrder(grant, grant.Expires.Add(time.Minute), connection,
		update.MigrationRange{From: versions, To: versions, Approval: update.MigrationNone},
		[]string{updateProcessTestMark + "=" + f.marker()})
	updateHoldCheck(t, err)
	return append([]string{f.program(), "-test.run=^TestUpdateMigrationGrantChild$", "--"}, args...), environment, order
}

func awaitMigrateEndCompletion(t *testing.T, p updateLaunchedProcess) {
	t.Helper()
	if p.completion == nil || p.completion.done == nil {
		t.Fatal("started child has no wait result")
	}
	select {
	case <-p.completion.done:
	case <-time.After(updateProcessTestLimit):
		t.Fatal("child completion was never recorded")
	}
}

func checkMigrateEndWaitResult(t *testing.T, p updateLaunchedProcess, code int, sig unix.Signal) {
	t.Helper()
	awaitMigrateEndCompletion(t, p)
	if code == 0 && sig == 0 {
		if p.completion.err != nil {
			t.Fatal("exit zero did not record a successful Wait")
		}
	} else {
		var failure *exec.ExitError
		if !errors.As(p.completion.err, &failure) || failure.ExitCode() != code {
			t.Fatalf("Wait did not record exit code %d", code)
		}
		status, ok := failure.Sys().(syscall.WaitStatus)
		if !ok || status.Signaled() != (sig != 0) || sig != 0 && status.Signal() != sig {
			t.Fatalf("Wait did not record signal %v", sig)
		}
	}
	var status unix.WaitStatus
	if _, err := unix.Wait4(p.PID, &status, unix.WNOHANG, nil); !errors.Is(err, unix.ECHILD) {
		t.Fatal("recorded completion left a child to reap")
	}
}

func assertMigrateEndNoExecutor(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Lstat(marker + ".executor"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("child entered the executor without the authorized commitment")
	}
}

func TestUpdateMigrationGrantLaunch(t *testing.T) {
	for _, row := range []string{"intended", "second_grant", "wrong_order", "wrong_expiry", "wrong_launch", "wrong_endpoint", "old_sender_migrator"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			f.intent.Role = probe.MigratorRole
			line, file, endpoint := newMigrateEndLine(t)
			proof := f.proof(file)
			proof.candidate.Role = "witself_sync_migrator"
			ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
			defer cancel()
			deadline, _ := ctx.Deadline()
			grant := probe.Grant{Binding: f.intent.updateProofBinding(proof.candidate, proof.challenge), Expires: deadline}
			args, environment, order := buildMigrateEndOrder(t, f, grant, 51)
			p, err := launchUpdateProcess(ctx, f.store, f.intent, args, environment, proof, nil)
			stopUpdateProcess(t, p)
			updateHoldCheck(t, err)
			readMigrateEndMarker(t, f.marker()+".ready")
			if !p.verifyUpdateProofPeer(grant.Binding, uint64(endpoint.Dev), endpoint.Ino) {
				t.Fatal("original binding and endpoint did not identify the live launched child")
			}

			sentGrant, sentOrder, sentLine := grant, order, line
			switch row {
			case "wrong_order":
				_, _, sentOrder = buildMigrateEndOrder(t, f, grant, 52)
				if sentOrder.Binding == order.Binding {
					t.Fatal("test order did not change the commitment")
				}
			case "wrong_expiry":
				sentGrant.Expires = sentGrant.Expires.Add(-time.Second)
			case "wrong_launch":
				sentGrant.Binding.Operation += "-different"
			case "wrong_endpoint":
				sentLine, _, _ = newMigrateEndLine(t)
			}
			if row == "wrong_order" || row == "wrong_expiry" {
				// If the child incorrectly enters the executor, let it finish
				// so the executor assertion detects the error directly.
				writeMigrateEndMarker(t, f.marker()+".release", nil)
			}

			if row == "old_sender_migrator" {
				err = p.sendUpdateProofGrant(ctx, sentLine, sentGrant)
			} else {
				err = p.sendUpdateMigrationGrant(ctx, sentLine, sentGrant, sentOrder)
			}
			switch row {
			case "wrong_launch", "wrong_endpoint", "old_sender_migrator":
				if err == nil || err.Error() != "proof_link_peer" {
					t.Fatalf("sender did not refuse at the peer check: %v", err)
				}
				updateHoldCheck(t, line.Close())
				if len(readMigrateEndMarker(t, f.marker()+".wire")) != 0 {
					t.Fatal("refused sender delivered a grant to the child")
				}
				awaitMigrateEndCompletion(t, p)
				assertMigrateEndNoExecutor(t, f.marker())
				checkMigrateEndWaitResult(t, p, 1, 0)
				return
			default:
				updateHoldCheck(t, err)
			}
			if got := readMigrateEndMarker(t, f.marker()+".wire"); !bytes.Equal(got, sentOrder.Binding[:]) {
				t.Fatal("inherited line carried a commitment different from the forwarded order")
			}
			if row == "wrong_order" || row == "wrong_expiry" {
				awaitMigrateEndCompletion(t, p)
				assertMigrateEndNoExecutor(t, f.marker())
				checkMigrateEndWaitResult(t, p, 1, 0)
				return
			}

			if got := readMigrateEndMarker(t, f.marker()+".executor"); !bytes.Equal(got, order.Binding[:]) {
				t.Fatal("executor received a commitment different from the builder's value")
			}
			if row == "second_grant" {
				err = p.sendUpdateMigrationGrant(ctx, line, grant, order)
				if err == nil || err.Error() != "proof_link_order" {
					t.Fatalf("second grant did not refuse at the turn check: %v", err)
				}
				writeMigrateEndMarker(t, f.marker()+".release", []byte("count"))
				if got := readMigrateEndMarker(t, f.marker()+".count"); string(got) != "1" {
					t.Fatal("child did not record exactly one delivery")
				}
				checkMigrateEndWaitResult(t, p, 1, 0)
				return
			}
			writeMigrateEndMarker(t, f.marker()+".release", nil)
			answer, err := line.ReceiveMigrationAnswer(ctx)
			if err != nil || answer.Binding != order.Binding {
				t.Fatal("verified child did not answer for the builder's commitment")
			}
			checkMigrateEndWaitResult(t, p, 0, 0)
		})
	}
}

func TestUpdateMigrationGrantRefusesServer(t *testing.T) {
	f := newUpdateProcessFixture(t)
	f.intent.Role = probe.ServerRole
	line, file, endpoint := newMigrateEndLine(t)
	proof := f.proof(file)
	binding := f.intent.updateProofBinding(proof.candidate, proof.challenge)
	raw, err := json.Marshal(binding)
	updateHoldCheck(t, err)
	p, err := launchUpdateProcess(t.Context(), f.store, f.intent, []string{f.program(), "-test.run=^TestUpdateProcessLinkCandidate$"},
		append(f.environment(), updateProcessTestBinding+string(raw)), proof, nil)
	stopUpdateProcess(t, p)
	updateHoldCheck(t, err)
	waitUpdateProcessEffect(t, f.marker())
	if !p.verifyUpdateProofPeer(binding, uint64(endpoint.Dev), endpoint.Ino) {
		t.Fatal("server fixture did not identify as the verified peer")
	}
	ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
	defer cancel()
	deadline, _ := ctx.Deadline()
	grant := probe.Grant{Binding: binding, Expires: deadline}
	migrator := grant
	migrator.Binding.Process.Role, migrator.Binding.Candidate.Role = probe.MigratorRole, "witself_sync_migrator"
	_, _, order := buildMigrateEndOrder(t, f, migrator, 51)
	if err := p.sendUpdateMigrationGrant(ctx, line, grant, order); err == nil || err.Error() != "proof_link_peer" {
		t.Fatalf("migration sender did not refuse the server role at the peer check: %v", err)
	}
	checkMigrateEndWaitResult(t, p, 1, 0)
}

func TestUpdateNaturalExitChild(t *testing.T) {
	marker := os.Getenv(updateProcessTestMark)
	if marker == "" {
		return
	}
	signals := make(chan os.Signal, 16)
	signal.Notify(signals, unix.SIGTERM, unix.SIGINT, unix.SIGHUP, unix.SIGQUIT)
	defer signal.Stop(signals)
	_, err := fmt.Fprintln(os.Stdout, "before natural exit")
	updateHoldCheck(t, err)
	writeMigrateEndMarker(t, marker+".ready", nil)
	command := readMigrateEndMarker(t, marker+".release")
	_, err = fmt.Fprintln(os.Stderr, "finishing natural exit")
	updateHoldCheck(t, err)
	writeMigrateEndMarker(t, marker+".signals", []byte(strconv.Itoa(len(signals))))
	if string(command) == "exit 1" {
		os.Exit(1)
	}
}

func launchMigrateEndWaitChild(t *testing.T) (updateProcessFixture, updateLaunchedProcess) {
	t.Helper()
	f := newUpdateProcessFixture(t)
	f.intent.Role, f.intent.Number = "postmaster", 1
	p, err := launchUpdateProcess(t.Context(), f.store, f.intent, []string{f.program(), "-test.run=^TestUpdateNaturalExitChild$"},
		f.environment(), nil, nil)
	stopUpdateProcess(t, p)
	updateHoldCheck(t, err)
	readMigrateEndMarker(t, f.marker()+".ready")
	return f, p
}

func checkMigrateEndLogClosed(t *testing.T, f updateProcessFixture) {
	t.Helper()
	log := f.store.cell.path("journal", "updates", f.intent.Scope.Operation, updateProcessLogName)
	logged, err := os.ReadFile(log)
	updateHoldCheck(t, err)
	if !bytes.Contains(logged, []byte("finishing natural exit\n")) {
		t.Fatal("completion was published before the final log output")
	}
	entries, err := os.ReadDir("/proc/self/fd")
	updateHoldCheck(t, err)
	for _, entry := range entries {
		if got, _ := os.Readlink(filepath.Join("/proc/self/fd", entry.Name())); got == log {
			t.Fatal("completion was published before the waiter's log closed")
		}
	}
}

func TestUpdateNaturalExitResult(t *testing.T) {
	for _, row := range []struct {
		name string
		code int
		sig  unix.Signal
	}{
		{"zero", 0, 0},
		{"nonzero", 1, 0},
		{"signaled", -1, unix.SIGKILL},
	} {
		t.Run(row.name, func(t *testing.T) {
			f, p := launchMigrateEndWaitChild(t)
			if row.sig != 0 {
				updateHoldCheck(t, unix.PidfdSendSignal(int(p.Handle.Fd()), row.sig, nil, 0))
			} else {
				writeMigrateEndMarker(t, f.marker()+".release", []byte(fmt.Sprintf("exit %d", row.code)))
			}
			checkMigrateEndWaitResult(t, p, row.code, row.sig)
			if row.sig == 0 {
				checkMigrateEndLogClosed(t, f)
				if got := readMigrateEndMarker(t, f.marker()+".signals"); string(got) != "0" {
					t.Fatal("natural exit fixture received a signal")
				}
			}
			var want error = errUpdateProcessNaturalExit
			if row.code == 0 {
				want = nil
			}
			if err := p.waitUpdateNaturalExit(t.Context()); err != want {
				t.Fatalf("wait returned %v, want %v", err, want)
			}
		})
	}
}

func TestUpdateNaturalExitBounds(t *testing.T) {
	t.Run("missing_object", func(t *testing.T) {
		if err := (updateLaunchedProcess{}).waitUpdateNaturalExit(t.Context()); err != errUpdateProcessNaturalExit {
			t.Fatal("missing completion object did not refuse the wait")
		}
	})
	t.Run("missing_channel", func(t *testing.T) {
		p := updateLaunchedProcess{completion: &updateProcessCompletion{}}
		if err := p.waitUpdateNaturalExit(t.Context()); err != errUpdateProcessNaturalExit {
			t.Fatal("missing completion channel did not refuse the wait")
		}
	})
	for _, row := range []string{"timeout", "canceled", "already_complete_canceled"} {
		t.Run(row, func(t *testing.T) {
			f, p := launchMigrateEndWaitChild(t)
			work, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row == "already_complete_canceled" {
				writeMigrateEndMarker(t, f.marker()+".release", nil)
				checkMigrateEndWaitResult(t, p, 0, 0)
			}
			want := context.Canceled
			if row == "timeout" {
				p.timeout = 30 * time.Millisecond
				want = context.DeadlineExceeded
				bounded, stop := context.WithTimeout(work, time.Second)
				defer stop()
				work = bounded
			} else {
				// WORK's cancellation must be honored even with a healthy OPERATION.
				work = WithUpdateOperation(work, t.Context())
				cancel()
			}
			if err := p.waitUpdateNaturalExit(work); err != want {
				t.Fatalf("wait returned %v, want %v", err, want)
			}
			if row == "already_complete_canceled" {
				return
			}
			if work.Err() != nil && row == "timeout" {
				t.Fatal("wait reached the caller's deadline instead of its own bound")
			}
			select {
			case <-p.completion.done:
				t.Fatal("wait signaled the child or published completion while it was alive")
			default:
			}
			if err := unix.PidfdSendSignal(int(p.Handle.Fd()), 0, nil, 0); err != nil {
				t.Fatal("child did not survive the unsuccessful wait")
			}
			writeMigrateEndMarker(t, f.marker()+".release", nil)
			checkMigrateEndWaitResult(t, p, 0, 0)
			checkMigrateEndLogClosed(t, f)
			if got := readMigrateEndMarker(t, f.marker()+".signals"); string(got) != "0" {
				t.Fatal("unsuccessful wait signaled the child")
			}
		})
	}
}

func TestUpdateNaturalExitCopies(t *testing.T) {
	f, p := launchMigrateEndWaitChild(t)
	copyOfLaunch := p
	got := make(chan error, 2)
	// Both waiters must see the same completed result even though their
	// launch values were copied before the goroutine recorded it.
	for _, launch := range []updateLaunchedProcess{p, copyOfLaunch} {
		go func() { got <- launch.waitUpdateNaturalExit(t.Context()) }()
	}
	writeMigrateEndMarker(t, f.marker()+".release", []byte("exit 1"))
	for range 2 {
		select {
		case err := <-got:
			if err != errUpdateProcessNaturalExit {
				t.Fatalf("launch copy lost the unsuccessful wait: %v", err)
			}
		case <-time.After(updateProcessTestLimit):
			t.Fatal("launch copy did not share the completion")
		}
	}
	checkMigrateEndWaitResult(t, p, 1, 0)
}

func TestUpdateNaturalExitStartCut(t *testing.T) {
	f := newUpdateProcessFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var started updateLaunchedProcess
	p, err := launchUpdateProcess(ctx, f.store, f.intent, f.args(), f.environment(), nil, func(stage string, child updateLaunchedProcess) {
		if stage == "started" {
			started = child
			cancel()
		}
	})
	if err == nil || p.PID == 0 || p.Handle == nil || p.Handle != started.Handle || p.completion != started.completion {
		t.Fatal("post-start cut did not return the child's completion and caller-owned handle")
	}
	if _, err := unix.FcntlInt(p.Handle.Fd(), unix.F_GETFD, 0); err != nil {
		t.Fatal("launcher closed the caller's returned pidfd on error")
	}
	stopUpdateProcess(t, p)
	checkMigrateEndWaitResult(t, p, 125, 0)
	if err := started.waitUpdateNaturalExit(t.Context()); err != errUpdateProcessNaturalExit {
		t.Fatal("launch copy from the start cut did not observe the helper's refusal")
	}
	assertUpdateProcessNoEffect(t, f.marker())
}
