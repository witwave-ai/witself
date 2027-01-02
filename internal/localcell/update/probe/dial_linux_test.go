//go:build linux

package probe

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"golang.org/x/sys/unix"
)

const (
	dialTestPassword = "private-fixture-password"
	dialTestError    = "private fixture server diagnostic"
	dialTestSocket   = ".s.PGSQL.5432"
)

func TestProbeDialEnvironment(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WITSELF_HOME", home)
	for _, name := range []string{"PGHOST", "PGSERVICE", "PGPASSFILE", "PGSSLMODE", "PGOPTIONS", "PGREQUIREPEER", "PGUNKNOWN_FIXTURE"} {
		t.Run(name, func(t *testing.T) {
			input, listener := newDialTestListener(t, false)
			t.Setenv(name, "private-fixture-environment-value")
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			err := refuseDialTest(ctx, t, Dial(input))
			if strings.Contains(err.Error(), name) || strings.Contains(err.Error(), "private-fixture-environment-value") {
				t.Fatal("refusal exposed a PostgreSQL environment setting")
			}
			if err.Error() != "update probe: PostgreSQL environment is not isolated" {
				t.Fatal("PostgreSQL environment did not trigger the early refusal")
			}
			noDialTestConnection(t, listener)
		})
	}
	t.Run("empty", func(t *testing.T) {
		input, listener := newDialTestListener(t, false)
		t.Setenv("PGUNKNOWN_FIXTURE", "")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if err := refuseDialTest(ctx, t, Dial(input)); err.Error() != "update probe: PostgreSQL environment is not isolated" {
			t.Fatal("empty PostgreSQL environment setting did not trigger the early refusal")
		}
		noDialTestConnection(t, listener)
	})
}

func TestProbeDialSocketChecks(t *testing.T) {
	for _, name := range []string{"separator", "nul", "symlink", "not_socket", "shared_directory"} {
		t.Run(name, func(t *testing.T) {
			input, listener := newDialTestListener(t, false)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			switch name {
			case "separator":
				parent, err := os.Open(filepath.Dir(input.Directory.Name()))
				if err != nil {
					t.Fatal("could not open socket directory's parent")
				}
				t.Cleanup(func() { _ = parent.Close() })
				if err := parent.Chmod(0o700); err != nil {
					t.Fatal("could not make the fixture parent private")
				}
				input.Socket = filepath.Base(input.Directory.Name()) + "/" + input.Socket
				input.Directory = parent
			case "nul":
				input.Socket += "\x00"
			case "symlink":
				actual := filepath.Join(input.Directory.Name(), input.Socket)
				if err := os.Rename(actual, actual+".relocated"); err != nil {
					t.Fatal("could not move fixture socket")
				}
				if err := os.Symlink(input.Socket+".relocated", actual); err != nil {
					t.Fatal("could not link to the same fixture socket")
				}
			case "not_socket":
				actual := filepath.Join(input.Directory.Name(), input.Socket)
				if err := os.Remove(actual); err != nil {
					t.Fatal("could not remove fixture socket name")
				}
				if err := os.WriteFile(actual, nil, 0o600); err != nil {
					t.Fatal("could not put a regular file at fixture socket name")
				}
			case "shared_directory":
				if err := os.Chmod(input.Directory.Name(), 0o710); err != nil {
					t.Fatal("could not grant a group search permission")
				}
			}
			if name == "symlink" || name == "not_socket" || name == "shared_directory" {
				if fd := probeSocket(input.Directory, input.Socket, uint32(os.Geteuid())); fd >= 0 {
					_ = unix.Close(fd)
					t.Fatal("unsafe socket entry acquired an inode handle")
				}
			}
			_ = refuseDialTest(ctx, t, Dial(input))
			noDialTestConnection(t, listener)
		})
	}
}

func TestProbeDialSocketOwner(t *testing.T) {
	input, _ := newDialTestListener(t, false)
	uid := uint32(os.Geteuid())
	fd := probeSocket(input.Directory, input.Socket, uid)
	if fd < 0 {
		t.Fatal("could not acquire a handle to the owned socket")
	}
	defer func() { _ = unix.Close(fd) }()
	if _, ok := probeNode(fd, unix.S_IFSOCK, uid^1); ok {
		t.Fatal("socket accepted under an unexpected owner")
	}
}

func TestProbeDialForeignPeer(t *testing.T) {
	for _, name := range []string{"wrong_recorded_process", "wrong_creation_identity"} {
		t.Run(name, func(t *testing.T) {
			input, listener := newDialTestListener(t, false)
			if name == "wrong_recorded_process" {
				input.PostmasterPID = startDialTestChild(t, "wait")
				input.PostmasterCreation = dialTestCreation(t, input.PostmasterPID)
			} else {
				start := strings.LastIndexByte(input.PostmasterCreation, ':') + 1
				ticks, err := strconv.ParseUint(input.PostmasterCreation[start:], 10, 64)
				if err != nil {
					t.Fatal("fixture process creation tick is invalid")
				}
				input.PostmasterCreation = input.PostmasterCreation[:start] + strconv.FormatUint(ticks+1, 10)
			}
			served := serveDialTest(t, listener, requireDialTestEOF)
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_ = refuseDialTest(ctx, t, Dial(input))
			finishDialTest(t, served, listener)
		})
	}
}

func TestMigrationDialScope(t *testing.T) {
	for _, once := range []bool{true, false} {
		t.Run(fmt.Sprintf("single_connection_%t", once), func(t *testing.T) {
			input, listener := newDialTestListener(t, true)
			input.User = migrationLogin
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			config, err := migrationConfig(ctx, input, once)
			if err != nil || config.User != migrationLogin || config.RuntimeParams["role"] != migrationOwner {
				t.Fatal("migration connector did not select the owner under the closed login")
			}
			if config.RuntimeParams["search_path"] != "public" {
				t.Fatal("migration connector did not pin the local schema")
			}
			network, address := pgconn.NetworkAddress(config.Host, config.Port)
			served := serveDialTest(t, listener, requireDialTestEOF)
			conn, err := config.DialFunc(ctx, network, address)
			if err != nil || conn.Close() != nil {
				t.Fatal("migration connector did not reach the private long-path socket")
			}
			finishDialTest(t, served, listener)
			if once {
				conn, err := config.DialFunc(ctx, network, address)
				if conn != nil || err != errProbeDial {
					t.Fatal("no-migration connector permitted a second physical connection")
				}
				noDialTestConnection(t, listener)
				return
			}
			if err := os.Rename(input.Directory.Name(), input.Directory.Name()+".held"); err != nil {
				t.Fatal("could not relocate the held private folder")
			}
			served = serveDialTest(t, listener, requireDialTestEOF)
			conn, err = config.DialFunc(ctx, network, address)
			if err != nil || conn.Close() != nil {
				t.Fatal("later migration connection lost the held folder")
			}
			finishDialTest(t, served, listener)
		})
	}
}

func TestMigrationDialRefusesForeignListenerBeforeStartup(t *testing.T) {
	input, listener := newDialTestListener(t, false)
	input.User = migrationLogin
	input.PostmasterPID = startDialTestChild(t, "wait")
	input.PostmasterCreation = dialTestCreation(t, input.PostmasterPID)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	config, err := migrationConfig(ctx, input, false)
	if err != nil {
		t.Fatal("could not prepare the checked migration connector")
	}
	served := serveDialTest(t, listener, requireDialTestEOF)
	if conn, err := pgx.ConnectConfig(ctx, config); conn != nil || err == nil {
		t.Fatal("migration connector admitted a foreign listener")
	}
	finishDialTest(t, served, listener)
}

func TestMigrationDialRefusesForeignBackend(t *testing.T) {
	input, listener := newDialTestListener(t, false)
	input.User = migrationLogin
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	config, err := migrationConfig(ctx, input, true)
	if err != nil {
		t.Fatal("could not prepare the checked migration connector")
	}
	served := serveDialTest(t, listener, func(conn *net.UnixConn) error {
		wire, err := authenticateDialTest(conn, input)
		if err != nil {
			return err
		}
		if err := sendDialTestReady(wire, input.PostmasterPID, 'I', false); err != nil {
			return err
		}
		return requireDialTestEOF(conn)
	})
	conn, err := pgx.ConnectConfig(ctx, config)
	if conn != nil || err == nil {
		if conn != nil {
			_ = conn.Close(ctx)
		}
		t.Fatal("migration connector admitted a backend outside the postmaster's children")
	}
	finishDialTest(t, served, listener)
}

func TestMigrationStartupBoundWithDetachedContext(t *testing.T) {
	input, listener := newDialTestListener(t, false)
	input.User = migrationLogin
	attempt, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	config, err := migrationConfig(attempt, input, false)
	if err != nil {
		t.Fatal("could not prepare the checked migration connector")
	}
	served := serveDialTest(t, listener, func(conn *net.UnixConn) error {
		wire := pgproto3.NewBackend(conn, conn)
		if _, err := wire.ReceiveStartupMessage(); err != nil {
			return errors.New("fixture did not receive startup before the bound")
		}
		return requireDialTestEOF(conn)
	})
	detached, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	conn, err := pgx.ConnectConfig(detached, config)
	deadline, _ := attempt.Deadline()
	if conn != nil || err == nil || time.Now().Before(deadline) || detached.Err() != nil {
		if conn != nil {
			_ = conn.Close(detached)
		}
		t.Fatal("authentication exceeded the private migration deadline")
	}
	finishDialTest(t, served, listener)
}

func TestProbeDialPeerOwner(t *testing.T) {
	_, listener := newDialTestListener(t, false)
	conn, err := net.DialUnix("unix", nil, listener.Addr().(*net.UnixAddr))
	if err != nil {
		t.Fatal("could not connect to the private listener")
	}
	defer func() { _ = conn.Close() }()
	uid := uint32(os.Geteuid())
	if !probePeer(conn, os.Getpid(), uid) || probePeer(conn, os.Getpid(), uid^1) {
		t.Fatal("listener did not verify against the exact peer user")
	}
}

func TestProbeDialStartupFailure(t *testing.T) {
	for _, row := range []struct{ name, sqlstate string }{
		{"refused_password", "28P01"},
		{"role_cannot_log_in", "28000"},
		{"starting_or_stopping", "57P03"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input, listener := newDialTestListener(t, false)
			served := serveDialTest(t, listener, func(conn *net.UnixConn) error {
				wire, err := authenticateDialTest(conn, input)
				if err != nil {
					return err
				}
				wire.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: row.sqlstate, Message: dialTestError})
				if err := wire.Flush(); err != nil {
					return errors.New("could not reject fixture startup")
				}
				return requireDialTestEOF(conn)
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			acquire := Dial(input)
			_ = refuseDialTest(ctx, t, acquire)
			_ = refuseDialTest(ctx, t, acquire)
			finishDialTest(t, served, listener)
		})
	}
}

func TestProbeDialCancellation(t *testing.T) {
	t.Run("already_interrupted", func(t *testing.T) {
		input, listener := newDialTestListener(t, false)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_ = refuseDialTest(ctx, t, Dial(input))
		noDialTestConnection(t, listener)
	})
	t.Run("during_startup", func(t *testing.T) {
		input, listener := newDialTestListener(t, false)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		served := serveDialTest(t, listener, func(conn *net.UnixConn) error {
			if _, err := authenticateDialTest(conn, input); err != nil {
				return err
			}
			cancel()
			return requireDialTestEOF(conn)
		})
		_ = refuseDialTest(ctx, t, Dial(input))
		finishDialTest(t, served, listener)
	})
}

func TestProbeDialBackend(t *testing.T) {
	for _, name := range []string{"not_child", "no_process", "dead_child", "not_idle"} {
		t.Run(name, func(t *testing.T) {
			input, listener := newDialTestListener(t, false)
			var pid int
			status := byte('I')
			switch name {
			case "not_child":
				pid = input.PostmasterPID
			case "no_process":
				pid = 0
			case "dead_child":
				pid = startDialTestChild(t, "exit")
				waitDialTestZombie(t, pid)
			case "not_idle":
				pid = startDialTestChild(t, "wait")
				status = 'T'
			}
			served := serveDialTest(t, listener, func(conn *net.UnixConn) error {
				wire, err := authenticateDialTest(conn, input)
				if err != nil {
					return err
				}
				if err := sendDialTestReady(wire, pid, status, false); err != nil {
					return err
				}
				return requireDialTestEOF(conn)
			})
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			_ = refuseDialTest(ctx, t, Dial(input))
			finishDialTest(t, served, listener)
		})
	}
}

func TestProbeDialProcessOwner(t *testing.T) {
	pid, uid := os.Getpid(), uint32(os.Geteuid())
	if _, start := probeProcess(pid, uid); start == "" {
		t.Fatal("fixture could not read its own process identity")
	}
	if parent, start := probeProcess(pid, uid^1); parent != 0 || start != "" {
		t.Fatal("process identified under an unexpected owner")
	}
}

func TestProbeDialHandoff(t *testing.T) {
	input, listener := newDialTestListener(t, true)
	if err := os.Rename(input.Directory.Name(), input.Directory.Name()+".moved"); err != nil {
		t.Fatal("could not rename the already opened socket directory")
	}
	input.Database = "copy host='fixture' \\ +"
	input.User = "proof reader' \\ +"
	pid := startDialTestChild(t, "wait")
	watch := watchDialTestHome(t)
	served := serveDialTest(t, listener, func(conn *net.UnixConn) error {
		wire, err := authenticateDialTest(conn, input)
		if err != nil {
			return err
		}
		if err := sendDialTestReady(wire, pid, 'I', true); err != nil {
			return err
		}
		return requireDialTestEOF(conn)
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	acquire := Dial(input)
	session, err := acquire(ctx)
	if err != nil || session.Conn == nil {
		t.Fatal("verified child session was not handed off")
	}
	t.Cleanup(func() { _ = session.Conn.Close() })
	cancel()
	remote := session.Conn.RemoteAddr()
	want := Retained{
		Candidate:  input.Candidate,
		Peer:       Peer{Network: "unix", Address: remote.String()},
		BackendPID: int64(pid), PostmasterStart: input.PostmasterStart,
	}
	if remote.Network() != "unix" || session.Retained != want {
		t.Fatal("handoff did not retain the exact candidate, peer, process and supplied start")
	}
	frontend := pgproto3.NewFrontend(session.Conn, session.Conn)
	if err := session.Conn.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal("could not bound post-handoff read")
	}
	message, err := frontend.Receive()
	if notice, ok := message.(*pgproto3.NoticeResponse); err != nil || !ok || notice.Message != "fixture tail" {
		t.Fatal("handoff lost bytes received together with ReadyForQuery")
	}
	ctx2, cancel2 := context.WithTimeout(t.Context(), time.Second)
	defer cancel2()
	_ = refuseDialTest(ctx2, t, acquire)
	if err := session.Conn.Close(); err != nil {
		t.Fatal("could not close retained session")
	}
	finishDialTest(t, served, listener)
	var events [4096]byte
	if n, err := unix.Read(watch, events[:]); n > 0 || !errors.Is(err, unix.EAGAIN) {
		t.Fatal("configuration opened a hostile home file")
	}
}

func TestProbeDialRelativePeerThroughJudge(t *testing.T) {
	clearDialTestEnvironment(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WITSELF_HOME", home)
	directory := filepath.Join(t.TempDir(), "s")
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal("could not make the relative listener directory private")
	}
	t.Chdir(directory)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: dialTestSocket, Net: "unix"})
	if err != nil {
		t.Fatal("could not make relative fixture listener")
	}
	t.Cleanup(func() { _ = listener.Close() })

	input := dialTestInput(t, directory, os.Getpid(), 123456789)
	plan, _ := liveFixturePlan()
	plan.Candidate = Candidate{Identity: input.Candidate, Database: input.Database, Role: input.User,
		DefaultAccount: "fixture-account", Marker: input.Marker}
	plan.Core, plan.Sync, plan.PostmasterStart = fixtureCore, fixtureSync, input.PostmasterStart
	peer := Peer{Network: "unix", Address: AddressFingerprint(dialTestSocket)}
	plan.Server.Peer, plan.Worker.Peer = peer, peer
	ctx := proofLinkContext(t)
	now := time.Now()
	plan.DeliveryDeadline, plan.HoldDeadline = now.Add(4*time.Second), now.Add(6*time.Second)
	random := append(liveFixtureRandom(), bytes.Repeat([]byte{'i'}, 32)...)
	judge, reason := NewLiveJudge(plan, bytes.NewReader(random))
	if reason != LiveOK {
		t.Fatalf("judge refused relative peer fixture: %d", reason)
	}
	delivery, cancel := context.WithDeadline(ctx, plan.DeliveryDeadline)
	defer cancel()
	links := make(map[string]*UpdateLink, 2)
	outcomes := make(map[string]chan Outcome, 2)
	listeners := make(map[string]<-chan error, 2)
	roles := [...]string{ServerRole, WorkerRole}
	for _, role := range roles {
		grant, ok := judge.Grant(role)
		if !ok {
			t.Fatalf("judge did not grant the %s binding", role)
		}
		link, file := proofLinkUpdater(t)
		identity := proofLinkIdentity(t, file)
		program := proofLinkProgram(t, file, grant.Binding)
		links[role] = link
		pid := startDialTestChild(t, "wait")
		row := holdRow(strconv.Itoa(pid), strconv.FormatInt(input.PostmasterStart, 10))
		listeners[role] = serveDialTest(t, listener, func(conn *net.UnixConn) error {
			wire, err := authenticateDialTest(conn, input)
			if err != nil {
				return err
			}
			if err := sendDialTestReady(wire, pid, 'I', false); err != nil {
				return err
			}
			var fixture holdFixture
			return fixture.serve(conn, append(holdProof(row), holdTransaction(holdSessionStep(row))...))
		})
		request := Request{
			Binding: grant.Binding, Process: grant.Binding.Process, Deadline: grant.Expires, HoldDeadline: plan.HoldDeadline,
			Core: plan.Core, Sync: plan.Sync, Acquire: Dial(input), Channel: program.Channel(),
		}
		outcome := make(chan Outcome, 1)
		outcomes[role] = outcome
		go func() {
			defer func() { _ = program.Close() }()
			outcome <- Run(ctx, role, request)
		}()
		proofLinkErr(t, link.SendGrant(delivery, grant, identity), nil)
		answer, err := link.ReceiveAnswer(delivery)
		if err != nil {
			select {
			case completed := <-outcome:
				t.Fatalf("%s could not deliver its answer: %v (program outcome %d)", role, err, completed)
			default:
				t.Fatalf("%s could not deliver its answer: %v", role, err)
			}
		}
		if answer.Proof.Peer != peer {
			t.Fatalf("%s answer did not carry the expected relative peer fingerprint", role)
		}
		if reason := judge.AcceptAnswer(role, answer, time.Now()); reason != LiveOK {
			t.Fatalf("judge refused the %s linked answer: %d", role, reason)
		}
	}
	request, reason := judge.Ask(BeforeIntent, time.Now())
	if reason != LiveOK {
		t.Fatalf("judge refused linked round: %d", reason)
	}
	for _, role := range roles {
		link := links[role]
		proofLinkErr(t, link.SendRequest(ctx, request), nil)
		sample, err := link.ReceiveSample(ctx)
		proofLinkErr(t, err, nil)
		if reason := judge.AcceptSample(role, sample, time.Now()); reason != LiveOK {
			t.Fatalf("judge refused the %s linked sample: %d", role, reason)
		}
	}
	if status := judge.Status(time.Now()); !status.Held || status.Moment != BeforeIntent {
		t.Fatal("judge never held the round on the relative Unix peer")
	}
	for _, role := range roles {
		proofLinkErr(t, links[role].SendRequest(ctx, HoldRequest{Kind: RequestRelease}), nil)
		select {
		case outcome := <-outcomes[role]:
			if outcome != Released {
				t.Fatalf("%s linked program did not release: %d", role, outcome)
			}
		case <-ctx.Done():
			t.Fatalf("%s linked program waited past the fixture deadline", role)
		}
		finishDialTest(t, listeners[role], listener)
	}
}

func newDialTestListener(t *testing.T, long bool) (DialInput, *net.UnixListener) {
	t.Helper()
	clearDialTestEnvironment(t)
	root := t.TempDir()
	base := "s"
	if long {
		base = strings.Repeat("s", 111)
	}
	directory := filepath.Join(root, base)
	if err := os.Mkdir(directory, 0o700); err != nil {
		t.Fatal("could not make private fixture socket directory")
	}
	input := dialTestInput(t, directory, os.Getpid(), 123456789)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{
		Name: fmt.Sprintf("/proc/self/fd/%d/%s", input.Directory.Fd(), input.Socket), Net: "unix",
	})
	if err != nil {
		t.Fatal("could not listen on private fixture socket")
	}
	t.Cleanup(func() { _ = listener.Close() })
	return input, listener
}

func dialTestInput(t *testing.T, directory string, pid int, started int64) DialInput {
	t.Helper()
	fd, err := os.Open(directory)
	if err != nil {
		t.Fatal("could not open fixture socket directory")
	}
	t.Cleanup(func() { _ = fd.Close() })
	return DialInput{
		Directory: fd, Socket: dialTestSocket, Candidate: "candidate",
		Database: "copy", User: "proof_reader", Password: []byte(dialTestPassword),
		Marker:        "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
		PostmasterPID: pid, PostmasterCreation: dialTestCreation(t, pid), PostmasterStart: started,
	}
}

func clearDialTestEnvironment(t *testing.T) {
	t.Helper()
	for _, item := range os.Environ() {
		name, value, _ := strings.Cut(item, "=")
		if strings.HasPrefix(name, "PG") {
			t.Setenv(name, value)
			if err := os.Unsetenv(name); err != nil {
				t.Fatal("could not clear inherited PostgreSQL setting")
			}
		}
	}
}

func dialTestProcFields(pid int) []string {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return nil
	}
	_, fields, ok := strings.Cut(string(stat), ")")
	if last := strings.LastIndexByte(fields, ')'); last >= 0 {
		fields = fields[last+1:]
	}
	if !ok {
		return nil
	}
	return strings.Fields(fields)
}

func dialTestCreation(t *testing.T, pid int) string {
	t.Helper()
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	fields := dialTestProcFields(pid)
	if err != nil || len(fields) < 20 {
		t.Fatal("could not establish the test process creation identity")
	}
	return "linux:" + strings.TrimSpace(string(boot)) + ":" + fields[19]
}

func TestProbeDialChild(t *testing.T) {
	args := flag.Args()
	if len(args) == 1 && args[0] == "probe-dial-wait" {
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal("fixture process could not wait on its fixture parent")
		}
	}
}

func startDialTestChild(t *testing.T, action string) int {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal("could not create fixture process control pipe")
	}
	defer func() { _ = read.Close() }()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestProbeDialChild$", "--", "probe-dial-"+action)
	cmd.Env = []string{"LC_ALL=C", "GORACE=atexit_sleep_ms=0"}
	cmd.Stdin = read
	if err := cmd.Start(); err != nil {
		_ = write.Close()
		t.Fatal("could not start fixture backend process")
	}
	t.Cleanup(func() {
		_ = write.Close()
		_ = cmd.Wait()
	})
	return cmd.Process.Pid
}

func waitDialTestZombie(t *testing.T, pid int) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if fields := dialTestProcFields(pid); len(fields) > 0 && fields[0] == "Z" {
			return
		}
		select {
		case <-timer.C:
			t.Fatal("fixture child did not exit without being reaped")
		case <-tick.C:
		}
	}
}

func serveDialTest(t *testing.T, listener *net.UnixListener, serve func(*net.UnixConn) error) <-chan error {
	t.Helper()
	if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal("could not bound fixture listener")
	}
	done := make(chan error, 1)
	go func() {
		conn, err := listener.AcceptUnix()
		if err != nil {
			done <- errors.New("fixture listener did not receive the expected single connection")
			return
		}
		defer func() { _ = conn.Close() }()
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			done <- errors.New("could not bound fixture connection")
			return
		}
		done <- serve(conn)
	}()
	return done
}

func finishDialTest(t *testing.T, served <-chan error, listener *net.UnixListener) {
	t.Helper()
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("fixture listener did not finish")
	}
	noDialTestConnection(t, listener)
}

func noDialTestConnection(t *testing.T, listener *net.UnixListener) {
	t.Helper()
	if err := listener.SetDeadline(time.Now().Add(30 * time.Millisecond)); err != nil {
		t.Fatal("could not bound extra connection check")
	}
	conn, err := listener.AcceptUnix()
	if err == nil {
		_ = conn.Close()
		t.Fatal("fixture listener received an unexpected connection")
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal("extra connection check did not reach its deadline")
	}
}

func requireDialTestEOF(conn *net.UnixConn) error {
	var firstByte [1]byte
	n, err := conn.Read(firstByte[:])
	if n != 0 {
		return errors.New("fixture listener received bytes after refusal or close")
	}
	if !errors.Is(err, io.EOF) {
		return errors.New("client did not close the fixture connection")
	}
	return nil
}

func authenticateDialTest(conn *net.UnixConn, input DialInput) (*pgproto3.Backend, error) {
	wire := pgproto3.NewBackend(conn, conn)
	first, err := wire.ReceiveStartupMessage()
	startup, ok := first.(*pgproto3.StartupMessage)
	if err != nil || !ok || startup.ProtocolVersion != pgproto3.ProtocolVersion30 {
		return nil, errors.New("expected PostgreSQL 3.0 startup as the first packet")
	}
	if startup.Parameters["user"] != input.User || startup.Parameters["database"] != input.Database ||
		startup.Parameters["options"] != "" {
		return nil, errors.New("startup sent a different login, database or options")
	}
	if err := wire.SetAuthType(pgproto3.AuthTypeCleartextPassword); err != nil {
		return nil, errors.New("fixture could not set password authentication")
	}
	wire.Send(&pgproto3.AuthenticationCleartextPassword{})
	if err := wire.Flush(); err != nil {
		return nil, errors.New("fixture could not request a password")
	}
	message, err := wire.Receive()
	password, ok := message.(*pgproto3.PasswordMessage)
	if err != nil || !ok || password.Password != string(input.Password) {
		return nil, errors.New("startup did not use the explicit fixture password")
	}
	return wire, nil
}

func sendDialTestReady(wire *pgproto3.Backend, pid int, status byte, tail bool) error {
	wire.Send(&pgproto3.AuthenticationOk{})
	wire.Send(&pgproto3.BackendKeyData{ProcessID: uint32(pid), SecretKey: []byte{1, 2, 3, 4}})
	wire.Send(&pgproto3.ReadyForQuery{TxStatus: status})
	if tail {
		wire.Send(&pgproto3.NoticeResponse{Message: "fixture tail"})
	}
	if err := wire.Flush(); err != nil {
		return errors.New("fixture could not send startup frames")
	}
	return nil
}

func refuseDialTest(ctx context.Context, t *testing.T, acquire func(context.Context) (Session, error)) error {
	t.Helper()
	session, err := acquire(ctx)
	if session.Conn != nil {
		_ = session.Conn.Close()
		t.Fatal("refused acquisition handed off a session")
	}
	if session.Retained != (Retained{}) || err == nil {
		t.Fatal("refused acquisition did not return zero evidence and an error")
	}
	for _, private := range []string{dialTestPassword, dialTestError, "/proc/self/fd", dialTestSocket, "proof_reader"} {
		if strings.Contains(err.Error(), private) {
			t.Fatal("refusal disclosed fixture information")
		}
	}
	return err
}

func watchDialTestHome(t *testing.T) int {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WITSELF_HOME", home)
	certs := filepath.Join(home, ".postgresql")
	if err := os.Mkdir(certs, 0o700); err != nil {
		t.Fatal("could not make mock PostgreSQL certificate directory")
	}
	for path, contents := range map[string]string{
		".pg_service.conf":           "[hostile]\nhost=127.0.0.1\nsslmode=require\noptions=-c statement_timeout=1\n",
		".pgpass":                    "*:*:*:*:fixture-home-password\n",
		".postgresql/postgresql.crt": "fixture invalid certificate",
		".postgresql/postgresql.key": "fixture invalid private key",
		".postgresql/root.crt":       "fixture invalid root certificate",
	} {
		if err := os.WriteFile(filepath.Join(home, path), []byte(contents), 0o600); err != nil {
			t.Fatal("could not create mock PostgreSQL home file")
		}
	}
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		t.Fatal("could not observe PostgreSQL home reads")
	}
	t.Cleanup(func() { _ = unix.Close(fd) })
	for _, directory := range []string{home, certs} {
		if _, err := unix.InotifyAddWatch(fd, directory, unix.IN_OPEN); err != nil {
			t.Fatal("could not watch PostgreSQL home files")
		}
	}
	return fd
}

func TestProbeDialPostgres16(t *testing.T) {
	pgbin := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pgbin == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}
	pg := newDialPostgres(t, pgbin)
	postmaster, start := pg.start(t)
	input := dialTestInput(t, pg.socket, postmaster, start)
	admin := pg.connect(t, "postgres")
	pg.exec(t, admin, "CREATE ROLE proof_reader LOGIN PASSWORD '"+dialTestPassword+"'")
	pg.exec(t, admin, "CREATE ROLE cannot_log_in NOLOGIN PASSWORD '"+dialTestPassword+"'")
	pg.exec(t, admin, "CREATE DATABASE copy")
	schema := pg.connect(t, "copy")
	pg.exec(t, schema, `CREATE TABLE goose_db_version (id int, version_id int, is_applied bool);
		INSERT INTO goose_db_version VALUES (1, 37, true);
		CREATE TABLE witself_sync_schema_version (id int, version_id int, is_applied bool);
		INSERT INTO witself_sync_schema_version VALUES (1, 11, true);
		CREATE TABLE accounts (id text, status text, is_default bool);
		INSERT INTO accounts VALUES ('fixture-account', 'active', true);
		GRANT SELECT ON ALL TABLES IN SCHEMA public TO proof_reader`)
	closeDialPostgres(t, schema)

	t.Run("restricted_proof_releases", func(t *testing.T) {
		runDialPostgresProof(t, input, Released)
		waitDialPostgresBackends(t, admin)
	})
	t.Run("wrong_supplied_start", func(t *testing.T) {
		wrong := input
		wrong.PostmasterStart++
		runDialPostgresProof(t, wrong, SessionMismatch)
		waitDialPostgresBackends(t, admin)
	})
	t.Run("wrong_password", func(t *testing.T) {
		wrong := input
		wrong.Password = []byte("wrong-fixture-password")
		refuseDialPostgres(t, wrong)
		waitDialPostgresBackends(t, admin)
	})
	t.Run("no_login", func(t *testing.T) {
		wrong := input
		wrong.User = "cannot_log_in"
		refuseDialPostgres(t, wrong)
		waitDialPostgresBackends(t, admin)
	})
	t.Run("restarted_same_socket", func(t *testing.T) {
		closeDialPostgres(t, admin)
		pg.stop(t)
		newPID, newStart := pg.start(t)
		if newStart <= start {
			t.Fatal("fixture did not establish a new postmaster start")
		}
		refuseDialPostgres(t, input)
		replacement := input
		replacement.PostmasterPID = newPID
		replacement.PostmasterCreation = dialTestCreation(t, newPID)
		replacement.PostmasterStart = newStart
		runDialPostgresProof(t, replacement, Released)
	})
}

type dialPostgresFixture struct {
	bin, root, data, socket string
	processEnv              []string
	process                 *os.Process
	exited                  <-chan error
}

func newDialPostgres(t *testing.T, pgbin string) *dialPostgresFixture {
	t.Helper()
	clearDialTestEnvironment(t)
	if !filepath.IsAbs(pgbin) {
		t.Fatal("PostgreSQL binary directory must be absolute")
	}
	root, err := os.MkdirTemp("", "pd")
	if err != nil {
		t.Fatal("could not create private PostgreSQL workspace")
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Error("could not remove private PostgreSQL workspace")
		}
	})
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WITSELF_HOME", home)
	pg := &dialPostgresFixture{
		bin: pgbin, root: root, data: filepath.Join(root, "d"), socket: filepath.Join(root, "s"),
		processEnv: []string{"HOME=" + home, "TMPDIR=" + root, "LC_ALL=C", "TZ=UTC"},
	}
	t.Cleanup(func() { pg.stop(t) })
	if len(filepath.Join(pg.socket, dialTestSocket)) > 107 || os.Mkdir(pg.socket, 0o700) != nil {
		t.Fatal("fixture needs a short private PostgreSQL socket directory")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	for _, bin := range []string{"initdb", "postgres"} {
		command := pg.command(ctx, bin, "--version")
		output, err := command.Output()
		if err != nil || !strings.HasPrefix(string(output), bin+" (PostgreSQL) 16.") {
			t.Fatal("required PostgreSQL 16 executable is unavailable")
		}
	}
	command := pg.command(ctx, "initdb", "-D", pg.data, "--username", "probe_fixture_admin",
		"--auth=trust", "--no-locale", "--encoding=UTF8", "--no-sync")
	if err := command.Run(); err != nil {
		t.Fatal("private PostgreSQL initialization failed")
	}
	hba := "local all probe_fixture_admin trust\nlocal all all scram-sha-256\n"
	if err := os.WriteFile(filepath.Join(pg.data, "pg_hba.conf"), []byte(hba), 0o600); err != nil {
		t.Fatal("could not configure private PostgreSQL authentication")
	}
	return pg
}

func (pg *dialPostgresFixture) command(ctx context.Context, name string, args ...string) *exec.Cmd {
	command := exec.CommandContext(ctx, filepath.Join(pg.bin, name), args...)
	command.Dir, command.Env = pg.root, pg.processEnv
	return command
}

func (pg *dialPostgresFixture) start(t *testing.T) (int, int64) {
	t.Helper()
	cmd := pg.command(context.Background(), "postgres", "-D", pg.data, "-h", "", "-p", "5432", "-k", pg.socket,
		"-c", "cluster_name=update-ABCDEFGHIJKLMNOPQRSTUVWXYZ", "-c", "unix_socket_permissions=0700",
		"-c", "password_encryption=scram-sha-256")
	cmd.SysProcAttr = &unix.SysProcAttr{Pdeathsig: unix.SIGTERM}
	if err := cmd.Start(); err != nil {
		t.Fatal("could not launch private PostgreSQL")
	}
	exited := make(chan error, 1)
	pg.process, pg.exited = cmd.Process, exited
	go func() { exited <- cmd.Wait() }()
	admin := pg.connect(t, "postgres")
	defer closeDialPostgres(t, admin)
	var started time.Time
	if err := admin.QueryRow(t.Context(), "SELECT pg_catalog.pg_postmaster_start_time()").Scan(&started); err != nil {
		t.Fatal("could not establish private PostgreSQL start time")
	}
	return cmd.Process.Pid, started.UnixMicro()
}

func (pg *dialPostgresFixture) stop(t *testing.T) {
	t.Helper()
	if pg.process == nil {
		return
	}
	defer func() { pg.process = nil }()
	if err := pg.process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Error("could not signal private PostgreSQL")
	}
	select {
	case err := <-pg.exited:
		if err != nil {
			t.Error("private PostgreSQL exited abnormally")
		}
	case <-time.After(10 * time.Second):
		_ = pg.process.Kill()
		<-pg.exited
		t.Error("private PostgreSQL did not stop before its deadline")
	}
	for _, name := range []string{filepath.Join(pg.data, "postmaster.pid"), filepath.Join(pg.socket, dialTestSocket)} {
		if _, err := os.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			t.Error("private PostgreSQL left runtime files")
		}
	}
}

func (pg *dialPostgresFixture) connect(t *testing.T, database string) *pgx.Conn {
	t.Helper()
	settings := url.Values{"host": {pg.socket}, "sslmode": {"disable"}, "passfile": {filepath.Join(pg.root, "absent")}}
	dsn := url.URL{Scheme: "postgresql", User: url.User("probe_fixture_admin"), Path: "/" + database, RawQuery: settings.Encode()}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		dial, cancel := context.WithTimeout(ctx, time.Second)
		conn, err := pgx.Connect(dial, dsn.String())
		cancel()
		if err == nil {
			t.Cleanup(func() { closeDialPostgres(t, conn) })
			return conn
		}
		select {
		case <-ctx.Done():
			t.Fatal("private PostgreSQL did not become available")
		case <-tick.C:
		}
	}
}

func (pg *dialPostgresFixture) exec(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatal("private PostgreSQL fixture setup failed")
	}
}

func closeDialPostgres(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := conn.Close(ctx); err != nil {
		t.Error("private PostgreSQL harness session did not close")
	}
}

func waitDialPostgresBackends(t *testing.T, admin *pgx.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var count int
		err := admin.QueryRow(ctx, `SELECT count(*) FROM pg_catalog.pg_stat_activity
			WHERE usename IN ('proof_reader', 'cannot_log_in')`).Scan(&count)
		if err == nil && count == 0 {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("restricted role left a PostgreSQL backend")
		case <-tick.C:
		}
	}
}

func runDialPostgresProof(t *testing.T, input DialInput, want Outcome) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var calls probeCalls
	request := fixtureRequest(ServerRole, &calls)
	request.Acquire = Dial(input)
	if got := Run(ctx, ServerRole, request); got != want {
		t.Fatalf("restricted proof outcome = %d, want %d", got, want)
	}
	if (calls.sends == 1) != (want == Released) {
		t.Fatal("restricted proof delivered an answer in the wrong outcome")
	}
}

func refuseDialPostgres(t *testing.T, input DialInput) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_ = refuseDialTest(ctx, t, Dial(input))
}
