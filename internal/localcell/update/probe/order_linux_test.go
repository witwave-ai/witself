//go:build linux

package probe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/witwave-ai/witself/internal/store"
	"golang.org/x/sys/unix"
)

func programTestConnection(t *testing.T, input DialInput) ProgramConnection {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Fstat(int(input.Directory.Fd()), &stat); err != nil {
		t.Fatal("could not identify the socket directory")
	}
	return ProgramConnection{
		Directory: input.Directory.Name(), Device: uint64(stat.Dev), Inode: stat.Ino,
		Socket: input.Socket, Password: input.Password, PostmasterPID: input.PostmasterPID,
		PostmasterCreation: input.PostmasterCreation, PostmasterStart: input.PostmasterStart,
	}
}

func TestProgramOrderPostgres16(t *testing.T) {
	pgbin := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pgbin == "" {
		_, _ = fmt.Fprintf(os.Stderr, "NOT RUN %s: no PostgreSQL binaries\n", t.Name())
		t.Skip("no PostgreSQL binaries")
	}

	out := t.TempDir()
	build, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	command := exec.CommandContext(build, "go", "build", "-p=2", "-o", out+string(os.PathSeparator),
		"./cmd/witself-server", "./cmd/witself-worker")
	command.Dir = "../../../.."
	if err := command.Run(); err != nil {
		t.Fatal("could not build the two proving programs")
	}

	pg := newDialPostgres(t, pgbin)
	home := t.TempDir()
	inherited := append(pg.processEnv, "WITSELF_HOME="+home, "DSH_HOME="+home)
	postmaster, start := pg.start(t)
	input := dialTestInput(t, pg.socket, postmaster, start)
	connection := programTestConnection(t, input)
	plan, _ := liveFixturePlan()
	plan.Core, plan.Sync = store.SchemaVersion(), store.SyncSchemaVersion()
	plan.Candidate.Identity, plan.Candidate.Database, plan.Candidate.Role, plan.Candidate.Marker =
		input.Candidate, input.Database, input.User, input.Marker
	plan.PostmasterStart = input.PostmasterStart
	peer := Peer{Network: "unix", Address: AddressFingerprint(filepath.Join(pg.socket, input.Socket))}
	plan.Server.Peer, plan.Worker.Peer = peer, peer

	admin := pg.connect(t, "postgres")
	pg.exec(t, admin, "CREATE ROLE proof_reader LOGIN PASSWORD '"+dialTestPassword+"'")
	pg.exec(t, admin, "CREATE DATABASE copy")
	schema := pg.connect(t, "copy")
	pg.exec(t, schema, fmt.Sprintf(`CREATE TABLE goose_db_version (id int, version_id int, is_applied bool);
		INSERT INTO goose_db_version VALUES (1, %d, true);
		CREATE TABLE witself_sync_schema_version (id int, version_id int, is_applied bool);
		INSERT INTO witself_sync_schema_version VALUES (1, %d, true);
		CREATE TABLE accounts (id text, status text, is_default bool);
		INSERT INTO accounts VALUES ('%s', 'active', true);
		GRANT SELECT ON ALL TABLES IN SCHEMA public TO proof_reader`,
		plan.Core, plan.Sync, plan.Candidate.DefaultAccount))
	closeDialPostgres(t, schema)

	t.Run("release", func(t *testing.T) {
		proof := newProgramProcessProof(t, out, plan, connection, inherited)
		proof.checkBackends(t, admin)
		proof.sample(t, BeforeCommit)
		proof.checkBackends(t, admin)
		proof.release(t, proof.server)
		proof.release(t, proof.worker)
		waitDialPostgresBackends(t, admin)
	})
	t.Run("program_killed_between_rounds", func(t *testing.T) {
		proof := newProgramProcessProof(t, out, plan, connection, inherited)
		if err := proof.worker.cmd.Process.Kill(); err != nil {
			t.Fatal("could not kill the held worker")
		}
		proof.worker.wait(t, -1, syscall.SIGKILL)
		request := proof.ask(t, BeforeCommit)
		if err := proof.worker.link.SendRequest(proof.ctx, request); !errors.Is(err, errLinkClosed) {
			t.Fatal("second sample did not observe the killed worker")
		}
		proof.lose(t)
		proof.release(t, proof.server)
		waitDialPostgresBackends(t, admin)
	})
	t.Run("coordinator_closes_line", func(t *testing.T) {
		proof := newProgramProcessProof(t, out, plan, connection, inherited)
		for _, program := range []*programOrderProcess{proof.server, proof.worker} {
			if err := program.link.Close(); err != nil {
				t.Fatal("could not close the coordinator's line")
			}
			program.wait(t, 1, 0)
		}
		if !time.Now().Before(proof.holdDeadline) {
			t.Fatal("programs did not respond to line loss before their hold deadline")
		}
		proof.lose(t)
		waitDialPostgresBackends(t, admin)
	})
	t.Run("hold_deadline_passes", func(t *testing.T) {
		proof := newProgramProcessProof(t, out, plan, connection, inherited)
		proof.server.wait(t, 1, 0)
		proof.worker.wait(t, 1, 0)
		if status := proof.judge.Status(time.Now()); status.Held || status.Reason != LiveHoldExpired {
			t.Fatal("judge retained authority after the hold deadline")
		}
		waitDialPostgresBackends(t, admin)
	})
}

type programOrderProcess struct {
	role string
	link *UpdateLink
	cmd  *exec.Cmd
	out  bytes.Buffer
	pid  int64
}

func startProgramOrderProcess(ctx context.Context, t *testing.T, out string, connection ProgramConnection,
	hold time.Time, grant Grant, inherited []string,
) *programOrderProcess {
	t.Helper()
	link, peer := proofLinkUpdater(t)
	identity := proofLinkIdentity(t, peer)
	args, environment, err := BuildProgramOrder(grant, hold, connection, inherited)
	if err != nil {
		t.Fatal("could not build a proving program order")
	}
	role := grant.Binding.Process.Role
	cmd := exec.CommandContext(ctx, filepath.Join(out, "witself-"+role), args...)
	cmd.Dir, cmd.Env, cmd.ExtraFiles = connection.Directory, environment, []*os.File{peer}
	process := &programOrderProcess{role: role, cmd: cmd, link: link}
	cmd.Stdout, cmd.Stderr = &process.out, &process.out
	if err := cmd.Start(); err != nil {
		t.Fatal("could not start the proving program")
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	if err := peer.Close(); err != nil {
		t.Fatal("could not transfer the child endpoint")
	}
	fd3 := "/proc/" + strconv.Itoa(cmd.Process.Pid) + "/fd/3"
	verify := func(dev, ino uint64) bool {
		var stat unix.Stat_t
		return identity(dev, ino) && unix.Stat(fd3, &stat) == nil && dev == uint64(stat.Dev) && ino == stat.Ino
	}
	delivery, cancel := context.WithDeadline(ctx, grant.Expires)
	defer cancel()
	if err := link.SendGrant(delivery, grant, verify); err != nil {
		t.Fatal("could not grant the child holding descriptor 3")
	}
	return process
}

func (p *programOrderProcess) wait(t *testing.T, code int, signal syscall.Signal) {
	t.Helper()
	err := p.cmd.Wait()
	if code == 0 {
		if err != nil {
			t.Fatalf("%s did not release successfully", p.role)
		}
	} else {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != code || signal != 0 && exit.Sys().(syscall.WaitStatus).Signal() != signal {
			t.Fatalf("%s did not exit with the required failure status", p.role)
		}
	}
	if p.out.Len() != 0 {
		t.Fatalf("%s wrote to a standard stream", p.role)
	}
}

type programProcessProof struct {
	ctx            context.Context
	judge          *LiveJudge
	holdDeadline   time.Time
	server, worker *programOrderProcess
}

func newProgramProcessProof(t *testing.T, out string, plan LivePlan, connection ProgramConnection, inherited []string) *programProcessProof {
	t.Helper()
	now := time.Now()
	plan.DeliveryDeadline, plan.HoldDeadline = now.Add(5*time.Second), now.Add(7*time.Second)
	random := append(liveFixtureRandom(), bytes.Repeat([]byte{'i'}, 32)...)
	random = append(random, bytes.Repeat([]byte{'c'}, 32)...)
	judge, reason := NewLiveJudge(plan, bytes.NewReader(random))
	if reason != LiveOK {
		t.Fatalf("judge rejected fixture plan with reason %d", reason)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
	t.Cleanup(cancel)
	proof := &programProcessProof{ctx: ctx, judge: judge, holdDeadline: plan.HoldDeadline}
	server, _ := judge.Grant(ServerRole)
	worker, _ := judge.Grant(WorkerRole)
	delivery, cancelDelivery := context.WithDeadline(ctx, server.Expires)
	defer cancelDelivery()
	proof.server = startProgramOrderProcess(ctx, t, out, connection, plan.HoldDeadline, server, inherited)
	proof.worker = startProgramOrderProcess(ctx, t, out, connection, plan.HoldDeadline, worker, inherited)
	for _, program := range []*programOrderProcess{proof.server, proof.worker} {
		answer, err := program.link.ReceiveAnswer(delivery)
		if err != nil {
			t.Fatalf("could not receive the %s answer", program.role)
		}
		if reason := judge.AcceptAnswer(program.role, answer, time.Now()); reason != LiveOK {
			t.Fatalf("judge rejected the %s answer with reason %d", program.role, reason)
		}
		program.pid = answer.Proof.BackendPID
	}
	proof.sample(t, BeforeIntent)
	return proof
}

func (p *programProcessProof) ask(t *testing.T, moment LiveMoment) HoldRequest {
	t.Helper()
	request, reason := p.judge.Ask(moment, time.Now())
	if reason != LiveOK || request.Kind != RequestSample {
		t.Fatalf("judge refused sample round %d with reason %d", moment, reason)
	}
	return request
}

func (p *programProcessProof) sample(t *testing.T, moment LiveMoment) {
	t.Helper()
	request := p.ask(t, moment)
	for _, program := range []*programOrderProcess{p.server, p.worker} {
		if err := program.link.SendRequest(p.ctx, request); err != nil {
			t.Fatalf("could not request %s sample in round %d", program.role, moment)
		}
		sample, err := program.link.ReceiveSample(p.ctx)
		if err != nil {
			t.Fatalf("could not receive %s sample in round %d", program.role, moment)
		}
		if reason := p.judge.AcceptSample(program.role, sample, time.Now()); reason != LiveOK {
			t.Fatalf("judge rejected %s sample with reason %d in round %d", program.role, reason, moment)
		}
	}
	if status := p.judge.Status(time.Now()); !status.Held || status.Moment != moment || status.Reason != LiveOK {
		t.Fatalf("judge did not observe both retained sessions in round %d", moment)
	}
}

func (p *programProcessProof) lose(t *testing.T) {
	t.Helper()
	if reason := p.judge.Lose(time.Now()); reason != LiveLostSample || p.judge.Status(time.Now()).Held {
		t.Fatal("judge retained authority after the proof line was lost")
	}
}

func (p *programProcessProof) release(t *testing.T, program *programOrderProcess) {
	t.Helper()
	if err := program.link.SendRequest(p.ctx, HoldRequest{Kind: RequestRelease}); err != nil {
		t.Fatalf("could not release %s", program.role)
	}
	program.wait(t, 0, 0)
}

func (p *programProcessProof) checkBackends(t *testing.T, admin *pgx.Conn) {
	t.Helper()
	var count int
	err := admin.QueryRow(p.ctx, `SELECT count(*) FROM pg_catalog.pg_stat_activity
		WHERE usename = 'proof_reader' AND pid IN ($1, $2) AND state = 'idle'`, p.server.pid, p.worker.pid).Scan(&count)
	if err != nil || count != 2 {
		t.Fatal("did not observe both exact retained backends idle between samples")
	}
}

const orderChildDirectory = "WITSELF_TEST_ORDER_DIRECTORY"

func TestReadProgramOrderLinux(t *testing.T) {
	dial, listener := newDialTestListener(t, false)
	base := programTestConnection(t, dial)
	home := t.TempDir()
	fixture := t.TempDir()
	inherited := []string{
		"HOME=" + home, "WITSELF_HOME=" + home, "DSH_HOME=" + home, "GORACE=atexit_sleep_ms=0",
		"WITSELF_RUNTIME=local", "WITSELF_LOCAL_SYNC_SCHEMA=1", "WITSELF_LOCAL_MANAGED_PRINCIPALS=1",
		"WITSELF_LOCAL_SPOOL_DIR=" + filepath.Join(fixture, "spool"), "WITSELF_LOCAL_SHUTDOWN_DESCRIPTOR=4",
		"WITSELF_DATABASE_URL=postgres://fixture@127.0.0.1:1/copy?sslmode=disable",
		"WITSELF_HEALTH_ADDR=127.0.0.1:0", orderChildDirectory + "=" + base.Directory,
	}
	finalLink := filepath.Join(fixture, "final-link")
	parentLink := filepath.Join(fixture, "parent-link")
	if os.Symlink(base.Directory, finalLink) != nil || os.Symlink(filepath.Dir(base.Directory), parentLink) != nil {
		t.Fatal("could not make directory path controls")
	}
	stream, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal("could not make wrong socket type control")
	}
	streamFD := os.NewFile(uintptr(stream[0]), "wrong socket type")
	t.Cleanup(func() { _ = streamFD.Close(); _ = unix.Close(stream[1]) })
	regular, err := os.CreateTemp(fixture, "regular")
	if err != nil {
		t.Fatal("could not make non-socket descriptor control")
	}
	t.Cleanup(func() { _ = regular.Close() })

	const accept, refuse, refuseClose, ordinary = "accept", "refuse", "refuse_close", "ordinary"
	for _, row := range []struct {
		name, want string
	}{
		{"valid", accept},
		{"no_word", ordinary},
		{"extra_word", ordinary},
		{"foreign_word", ordinary},
		{"missing_order", refuse},
		{"empty_order", refuse},
		{"malformed_order", refuse},
		{"postgres_variable", refuse},
		{"empty_postgres_variable", refuse},
		{"migration_worker", refuse},
		{"missing_directory", refuseClose},
		{"wrong_device", refuseClose},
		{"wrong_inode", refuseClose},
		{"final_symlink", refuseClose},
		{"ancestor_symlink", refuseClose},
		{"missing_descriptor", refuse},
		{"wrong_descriptor_number", refuseClose},
		{"regular_descriptor", refuseClose},
		{"stream_descriptor", refuseClose},
	} {
		t.Run(row.name, func(t *testing.T) {
			connection := base
			_, peer := proofLinkUpdater(t)
			files := []*os.File{peer}
			switch row.name {
			case "missing_directory":
				connection.Directory = filepath.Join(fixture, "absent")
			case "wrong_device":
				connection.Device++
			case "wrong_inode":
				connection.Inode++
			case "final_symlink":
				connection.Directory = finalLink
			case "ancestor_symlink":
				connection.Directory = filepath.Join(parentLink, filepath.Base(base.Directory))
			case "missing_descriptor":
				files = nil
			case "wrong_descriptor_number":
				files = []*os.File{regular, peer}
			case "regular_descriptor":
				files = []*os.File{regular}
			case "stream_descriptor":
				files = []*os.File{streamFD}
			}
			var calls probeCalls
			binding := fixtureRequest(ServerRole, &calls).Binding
			deadline := time.Now().Add(5 * time.Second)
			grant := Grant{binding, deadline}
			args, environment, err := BuildProgramOrder(grant, deadline.Add(time.Second), connection, inherited)
			if row.name == "migration_worker" {
				grant.Binding.Process.Role, grant.Binding.Candidate.Role = MigratorRole, migrationLogin
				args, environment, _, err = BuildMigrationOrder(grant, deadline.Add(time.Second), connection, *fixtureMigrationOrder().Migration, inherited)
			}
			if err != nil {
				t.Fatal("could not build the Linux reader fixture")
			}
			switch row.name {
			case "no_word":
				args = nil
			case "extra_word":
				args = append(args, "extra")
			case "foreign_word":
				args = []string{"ordinary"}
			case "missing_order", "empty_order", "malformed_order":
				for i, item := range environment {
					if !strings.HasPrefix(item, orderEnv+"=") {
						continue
					}
					switch row.name {
					case "missing_order":
						environment = append(environment[:i], environment[i+1:]...)
					case "empty_order":
						environment[i] = orderEnv + "="
					case "malformed_order":
						environment[i] = orderEnv + "={"
					}
					break
				}
			case "postgres_variable":
				environment = append(environment, "PGUNKNOWN_FIXTURE=private-fixture-value")
			case "empty_postgres_variable":
				environment = append(environment, "PG=")
			}
			self, err := os.Executable()
			if err != nil {
				t.Fatal("could not locate Linux reader test binary")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			command := exec.CommandContext(ctx, self, append([]string{"-test.run=^TestReadProgramOrderLinuxChild$", "--", row.want}, args...)...)
			command.Env = environment
			command.ExtraFiles = files
			output, err := command.CombinedOutput()
			if err != nil {
				// Cross the subprocess boundary with only a value-free reason.
				t.Fatalf("Linux reader child failed: %s", readProgramOrderChildFailure(output))
			}
		})
	}
	noDialTestConnection(t, listener)
}

func TestReadProgramOrderLinuxChild(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" || os.Args[1] != "-test.run=^TestReadProgramOrderLinuxChild$" {
		return
	}
	want := os.Args[3]
	_, presentBefore := os.LookupEnv(orderEnv)
	supply := ProgramOrderReader(os.Args[4:])
	if want == "ordinary" {
		_, presentAfter := os.LookupEnv(orderEnv)
		if supply != nil || !presentBefore || !presentAfter {
			t.Fatal("ordinary_selection")
		}
		return
	}
	if supply == nil {
		t.Fatal("restricted_selection")
	}
	request := supply()
	if _, present := os.LookupEnv(orderEnv); present {
		t.Fatal("order_not_removed")
	}
	if want == "accept" {
		if request == nil || !request.complete() || request.Process.Role != ServerRole ||
			request.Process != request.Binding.Process || request.close == nil {
			t.Fatal("incomplete_request")
		}
		if !programOrderFolderOpen(t) {
			t.Fatal("request_lost_folder")
		}
		grantCalled := false
		request.Channel.TakeGrant = func(context.Context) (Grant, error) {
			grantCalled = true
			return Grant{}, errLinkClosed
		}
		if status := RunEntry(WorkerRole, func() int { return 1 }, func() int { return 1 },
			func() *Request { return request }, func() int { return 3 }); status != 1 || grantCalled {
			t.Fatal("foreign_program_role")
		}
	} else if request != nil {
		if request.close != nil {
			request.close()
		}
		t.Fatal("bad_input_accepted")
	}
	if want == "accept" || want == "refuse_close" {
		if _, err := unix.FcntlInt(3, unix.F_GETFD, 0); !errors.Is(err, unix.EBADF) {
			t.Fatal("line_left_open")
		}
	}
	if programOrderFolderOpen(t) {
		t.Fatal("folder_left_open")
	}
}

func programOrderFolderOpen(t *testing.T) bool {
	t.Helper()
	expected := os.Getenv(orderChildDirectory)
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil || expected == "" {
		t.Fatal("descriptor_fixture_failed")
	}
	for _, entry := range entries {
		path, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if err == nil && path == expected {
			return true
		}
	}
	return false
}

func readProgramOrderChildFailure(output []byte) string {
	for _, reason := range []string{"ordinary_selection", "restricted_selection", "order_not_removed", "incomplete_request",
		"request_lost_folder", "foreign_program_role", "line_left_open", "bad_input_accepted", "folder_left_open", "descriptor_fixture_failed"} {
		if bytes.Contains(output, []byte(": "+reason+"\n")) {
			return reason
		}
	}
	return "unexpected test subprocess exit"
}
