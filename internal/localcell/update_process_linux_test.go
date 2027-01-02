package localcell

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"golang.org/x/sys/unix"
)

func init() { DispatchUpdateProcessHelper(context.Background()) }

const (
	updateProcessTestMark    = "LOCALCELL_UPDATE_TEST_MARKER"
	updateProcessTestSecret  = "LOCALCELL_UPDATE_TEST_VALUE=program-environment"
	updateProcessTestArg     = "candidate-private-argument"
	updateProcessTestRelay   = "LOCALCELL_UPDATE_TEST_REEXEC"
	updateProcessTestLog     = "LOCALCELL_UPDATE_TEST_LOG=1"
	updateProcessTestSource  = "launch-test.json"
	updateProcessTestLimit   = 12 * time.Second
	updateProcessTestPacket  = "proof packet"
	updateProcessTestBinding = "LOCALCELL_UPDATE_TEST_BINDING="
)

type updateProcessFixture struct {
	store  updateStore
	intent updatePermitIntent
}

func newUpdateProcessFixture(t *testing.T) updateProcessFixture {
	t.Helper()
	s := newUpdateStoreFixture(t)
	p := updateStorePreparationFixture(t, &s)
	updateHoldCheck(t, s.publishUpdatePreparation(t.Context(), p))
	return updateProcessFixtureForPreparation(t, s, p.updatePreparation)
}

func updateProcessFixtureForPreparation(t *testing.T, s updateStore, p updatePreparation) updateProcessFixture {
	t.Helper()
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	namespace, err := os.Readlink("/proc/self/ns/pid")
	updateHoldCheck(t, err)
	parent := os.Getpid()
	identity, alive, err := processIdentity(parent)
	if err != nil || !alive {
		t.Fatal("could not identify the fixture coordinator")
	}
	f := updateProcessFixture{s, updatePermitIntent{
		Scope: updatePermitScope{Installation: s.scope.InstallationID, Operation: p.OperationID,
			Generation: p.Initial.Counter, Candidate: p.Data},
		Role: "helper", Program: "candidate", Endpoint: "private-endpoint", Boot: boot, Attempt: "attempt_aaaaaaaaaaaaaaaa",
		ParentPID: parent, ParentIdentity: identity, Namespace: namespace,
	}}
	updateHoldCheck(t, os.Mkdir(s.cell.path(f.intent.Endpoint), 0o700))
	f.intent.ProgramDigest = copyUpdateProcessTestImage(t, f.program())
	return f
}

func copyUpdateProcessTestImage(t *testing.T, path string) string {
	t.Helper()
	self, err := os.Executable()
	updateHoldCheck(t, err)
	program, err := os.Open(self)
	updateHoldCheck(t, err)
	defer func() { _ = program.Close() }()
	dst, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o700)
	updateHoldCheck(t, err)
	digest := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(dst, digest), program)
	updateHoldCheck(t, errors.Join(copyErr, dst.Close()))
	return hex.EncodeToString(digest.Sum(nil))
}

func (f updateProcessFixture) program() string { return f.store.cell.path(f.intent.Program) }
func (f updateProcessFixture) marker() string  { return f.store.cell.path("candidate-effect") }
func (f updateProcessFixture) args() []string {
	return []string{f.program(), "-test.run=^TestUpdateProcessCandidate$", "--", updateProcessTestArg}
}
func (f updateProcessFixture) environment() []string {
	return []string{updateProcessTestMark + "=" + f.marker(), updateProcessTestSecret}
}
func (f updateProcessFixture) read(t *testing.T, want updatePermitState) updatePermitObservation {
	t.Helper()
	got := readUpdatePermit(t.Context(), f.store.cell.cfg.Root, f.intent.Scope, f.intent.Attempt)
	if got.State != want {
		t.Fatalf("durable attempt state = %v, want %v", got.State, want)
	}
	return got
}

type updateProcessEffect struct {
	PID            int
	Arguments, Env bool
	Proof          bool
	Program        bool
	Private        map[string]string // Open pipes and files of the cell, by descriptor.
}

// clean leaves out what the test program itself was started with.
func (e updateProcessEffect) clean() bool {
	for name, target := range e.Private {
		if updateProcessTestInherited[name] != target {
			return false
		}
	}
	return true
}

// This is the image that receives the grant. The test waits until it records
// its observation before killing it, so a fast exit cannot disguise a leak.
func TestUpdateProcessCandidate(t *testing.T) {
	marker := os.Getenv(updateProcessTestMark)
	if marker == "" {
		return
	}
	if next := os.Getenv(updateProcessTestRelay); next != "" {
		updateHoldCheck(t, unix.Exec(next, os.Args, []string{updateProcessTestMark + "=" + marker, updateProcessTestSecret}))
	}
	entries, err := os.ReadDir("/proc/self/fd")
	updateHoldCheck(t, err)
	private := map[string]string{}
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name()))
		if errors.Is(err, os.ErrNotExist) {
			continue // ReadDir closed its own descriptor.
		}
		updateHoldCheck(t, err)
		if strings.HasPrefix(target, "pipe:") || strings.HasPrefix(target, filepath.Dir(marker)+"/") {
			private[entry.Name()] = target
		}
	}
	observation := updateProcessEffect{
		PID: os.Getpid(), Arguments: slices.Equal(os.Args[1:], []string{"-test.run=^TestUpdateProcessCandidate$", "--", updateProcessTestArg}),
		Env: len(os.Environ()) == 2 && os.Getenv("LOCALCELL_UPDATE_TEST_VALUE") == "program-environment", Private: private,
		Program: os.Args[0] == filepath.Join(filepath.Dir(marker), "candidate"),
	}
	if len(os.Args) == 5 && os.Args[4] == "read-proof" {
		var packet [32]byte
		n, _, err := unix.Recvfrom(3, packet[:], unix.MSG_DONTWAIT)
		observation.Proof = err == nil && string(packet[:n]) == updateProcessTestPacket
	}
	if os.Getenv("LOCALCELL_UPDATE_TEST_LOG") == "1" {
		_, err := io.WriteString(os.Stdout, "stdout\n")
		updateHoldCheck(t, err)
		_, err = io.WriteString(os.Stderr, "stderr\n"+strings.Repeat("a", 2*updateProcessLogLimit))
		updateHoldCheck(t, err)
	}
	data, err := json.Marshal(observation)
	updateHoldCheck(t, err)
	updateHoldCheck(t, os.WriteFile(marker+".tmp", data, 0o600))
	updateHoldCheck(t, os.Rename(marker+".tmp", marker))
	time.Sleep(updateProcessTestLimit)
}

func waitUpdateProcessEffect(t *testing.T, marker string) updateProcessEffect {
	t.Helper()
	deadline := time.Now().Add(updateProcessTestLimit)
	for {
		data, err := os.ReadFile(marker)
		if !errors.Is(err, os.ErrNotExist) {
			updateHoldCheck(t, err)
			var effect updateProcessEffect
			updateHoldCheck(t, json.Unmarshal(data, &effect))
			return effect
		}
		if time.Now().After(deadline) {
			t.Fatal("candidate program did not execute")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func assertUpdateProcessNoEffect(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("candidate produced an effect without a valid grant")
	}
}

func stopUpdateProcess(t *testing.T, p updateLaunchedProcess) {
	t.Helper()
	if p.Handle != nil {
		t.Cleanup(func() {
			err := unix.PidfdSendSignal(int(p.Handle.Fd()), unix.SIGKILL, nil, 0)
			if err != nil && !errors.Is(err, unix.ESRCH) {
				t.Error("could not stop fixture through its process handle")
			}
			updateHoldCheck(t, p.Handle.Close())
		})
	}
}

func TestUpdateProcessVerified(t *testing.T) {
	f := newUpdateProcessFixture(t)
	var opened updateLaunchedProcess
	p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, func(stage string, child updateLaunchedProcess) {
		if stage != "opened" {
			return
		}
		opened = child
		proc := filepath.Join("/proc", strconv.Itoa(child.PID))
		environment, err := os.ReadFile(filepath.Join(proc, "environ"))
		updateHoldCheck(t, err)
		if len(environment) != 0 {
			t.Error("inert helper has a nonempty environment")
		}
		command, err := os.ReadFile(filepath.Join(proc, "cmdline"))
		updateHoldCheck(t, err)
		if bytes.Contains(command, []byte(updateProcessTestArg)) || bytes.Contains(command, []byte(f.marker())) || bytes.Contains(command, []byte(updateProcessTestSecret)) {
			t.Error("inert helper command line contains grant data")
		}
	})
	stopUpdateProcess(t, p)
	updateHoldCheck(t, err)
	if p.Handle == nil || p.Attempt != f.intent.Attempt || p.PID != opened.PID || p.Identity == "" || p.Identity != opened.Identity {
		t.Fatal("verified result does not carry the original attempt and process handle")
	}
	identity, alive, err := processIdentity(p.PID)
	if err != nil || !alive || identity != p.Identity {
		t.Fatal("candidate replacement does not have the original creation identity")
	}
	if err := unix.PidfdSendSignal(int(p.Handle.Fd()), 0, nil, 0); err != nil {
		t.Fatal("returned handle does not name a live process")
	}
	info, err := os.ReadFile(filepath.Join("/proc/self/fdinfo", strconv.FormatUint(uint64(p.Handle.Fd()), 10)))
	if err != nil || !bytes.Contains(info, []byte("\nPid:\t"+strconv.Itoa(p.PID)+"\n")) {
		t.Fatal("returned pidfd does not bind the observed process number")
	}
	view := f.read(t, updatePermitPermitted)
	if view.Intent.Namespace != f.intent.Namespace {
		t.Fatal("launch intent did not record the active process namespace")
	}
	if view.Binding.PID != p.PID || view.Binding.Identity != p.Identity {
		t.Fatal("durable binding does not name the observed candidate")
	}
	effect := waitUpdateProcessEffect(t, f.marker())
	if effect.PID != p.PID || !effect.Arguments || !effect.Env {
		t.Fatal("candidate did not receive the exact private grant")
	}
	if !effect.clean() {
		t.Fatal("candidate inherited a private pipe or an update lock descriptor")
	}
	for _, name := range []string{"intent", "bound", "permission"} {
		raw, err := os.ReadFile(f.store.cell.path("journal", "updates", f.intent.Scope.Operation, "permits", f.intent.Attempt, name+".json"))
		updateHoldCheck(t, err)
		if bytes.Contains(raw, []byte(updateProcessTestArg)) || bytes.Contains(raw, []byte(updateProcessTestSecret)) || bytes.Contains(raw, []byte(f.store.cell.cfg.Root)) {
			t.Fatalf("%s record carries private launch inputs", name)
		}
	}
}

func TestUpdateProcessProofFile(t *testing.T) {
	t.Run("no_file", func(t *testing.T) {
		f := newUpdateProcessFixture(t)
		p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, nil)
		stopUpdateProcess(t, p)
		updateHoldCheck(t, err)
		waitUpdateProcessEffect(t, f.marker())
		checkUpdateProcessFiles(t, p.PID, "")
	})
	t.Run("file", func(t *testing.T) {
		f := newUpdateProcessFixture(t)
		pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
		updateHoldCheck(t, err)
		t.Cleanup(func() { _ = unix.Close(pair[0]) })
		proof := os.NewFile(uintptr(pair[1]), "candidate proof")
		t.Cleanup(func() { _ = proof.Close() })
		var socket unix.Stat_t
		updateHoldCheck(t, unix.Fstat(pair[1], &socket))
		_, err = unix.Write(pair[0], []byte(updateProcessTestPacket))
		updateHoldCheck(t, err)
		args := append(f.args(), "read-proof")
		var released bool
		p, err := launchUpdateProcess(t.Context(), f.store, f.intent, args, f.environment(), f.proof(proof), func(stage string, _ updateLaunchedProcess) {
			if stage == "started" {
				released = proof.Fd() == ^uintptr(0)
			}
		})
		stopUpdateProcess(t, p)
		updateHoldCheck(t, err)
		effect := waitUpdateProcessEffect(t, f.marker())
		t.Run("descriptor_census", func(t *testing.T) {
			checkUpdateProcessFiles(t, p.PID, fmt.Sprintf("socket:[%d]", socket.Ino))
		})
		t.Run("parent_released_at_start", func(t *testing.T) {
			if !released {
				t.Fatal("coordinator retained proof descriptor after starting the helper")
			}
		})
		t.Run("helper_did_not_read", func(t *testing.T) {
			if !effect.Proof {
				t.Fatal("queued proof packet did not reach the program through descriptor 3")
			}
		})
		checkUpdateProcessProofPeer(t, f.intent, p, uint64(socket.Dev), socket.Ino)
		t.Run("child_ends_line", func(t *testing.T) {
			updateHoldCheck(t, unix.PidfdSendSignal(int(p.Handle.Fd()), unix.SIGKILL, nil, 0))
			if n, err := unix.Poll([]unix.PollFd{{Fd: int32(pair[0]), Events: unix.POLLIN}}, 1000); err != nil || n != 1 {
				t.Fatal("peer did not close after killing the candidate")
			}
			var packet [32]byte
			if n, _, err := unix.Recvfrom(pair[0], packet[:], unix.MSG_DONTWAIT); err != nil || n != 0 {
				t.Fatal("peer did not report EOF after killing the candidate")
			}
			if p.verifyUpdateProofPeer(p.proofBinding, uint64(socket.Dev), socket.Ino) {
				t.Fatal("proof peer accepted a dead candidate")
			}
		})
	})
	t.Run("failed_launch_consumes_file", func(t *testing.T) {
		f := newUpdateProcessFixture(t)
		proof, writer, err := os.Pipe()
		updateHoldCheck(t, err)
		t.Cleanup(func() { _ = proof.Close(); _ = writer.Close() })
		p, err := launchUpdateProcess(t.Context(), f.store, f.intent, nil, nil, f.proof(proof), nil)
		stopUpdateProcess(t, p)
		if !errors.Is(err, errUpdateProcess) || proof.Fd() != ^uintptr(0) {
			t.Fatal("failed launch did not consume the optional file")
		}
	})
	t.Run("wrong_endpoint_type", func(t *testing.T) {
		f := newUpdateProcessFixture(t)
		proof, writer, err := os.Pipe()
		updateHoldCheck(t, err)
		t.Cleanup(func() { _ = proof.Close(); _ = writer.Close() })
		var pipe unix.Stat_t
		updateHoldCheck(t, unix.Fstat(int(proof.Fd()), &pipe))
		p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), f.proof(proof), nil)
		stopUpdateProcess(t, p)
		updateHoldCheck(t, err)
		waitUpdateProcessEffect(t, f.marker())
		if p.verifyUpdateProofPeer(p.proofBinding, uint64(pipe.Dev), pipe.Ino) {
			t.Fatal("proof peer accepted a pipe with a matching descriptor identity")
		}
	})
	for _, row := range []struct {
		name    string
		foreign string
	}{
		{"opened_program_link", ""},
		{"foreign_grant_on_correct_link", "grant"},
		{"endpoint_with_foreign_operation", "binding"},
		{"endpoint_for_another_program", "line"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			line, file, err := probe.NewLink()
			updateHoldCheck(t, err)
			t.Cleanup(func() { _ = line.Close(); _ = file.Close() })
			args := []string{f.program(), "-test.run=^TestUpdateProcessLinkCandidate$"}
			proof := f.proof(file)
			binding := f.intent.updateProofBinding(proof.candidate, proof.challenge)
			raw, err := json.Marshal(binding)
			updateHoldCheck(t, err)
			p, err := launchUpdateProcess(t.Context(), f.store, f.intent, args, append(f.environment(), updateProcessTestBinding+string(raw)), proof, nil)
			stopUpdateProcess(t, p)
			updateHoldCheck(t, err)
			waitUpdateProcessEffect(t, f.marker())
			ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
			defer cancel()
			grant := probe.Grant{Binding: binding, Expires: time.Now().Add(updateProcessTestLimit)}
			switch row.foreign {
			case "grant":
				grant.Binding.Operation += "-foreign"
				if err := p.sendUpdateProofGrant(ctx, line, grant); err == nil {
					t.Fatal("proof line sent a grant for a different operation on the correct descriptor")
				}
				return
			case "binding":
				binding.Operation += "-foreign"
				if err := p.checkUpdateProofEndpoint(ctx, line, binding); err == nil {
					t.Fatal("endpoint check accepted a binding for a different operation")
				}
				return
			case "line":
				other, otherFile, err := probe.NewLink()
				updateHoldCheck(t, err)
				t.Cleanup(func() { _ = other.Close(); _ = otherFile.Close() })
				if err := p.checkUpdateProofEndpoint(ctx, other, binding); err == nil {
					t.Fatal("endpoint check accepted a live line the program does not hold")
				}
				return
			}
			if err := p.checkUpdateProofEndpoint(ctx, line, binding); err != nil {
				t.Fatalf("endpoint check refused the inherited line: %v", err)
			}
			if err := p.sendUpdateProofGrant(ctx, line, grant); err != nil {
				t.Fatal("opened candidate link did not retain the inherited descriptor for grant verification")
			}
			answer, err := line.ReceiveAnswer(ctx)
			if err != nil || answer.Binding != grant.Binding || answer.Version != probe.Version {
				t.Fatal("launched program did not answer on its verified proof line")
			}
		})
	}
}

func (f updateProcessFixture) proof(file *os.File) *updateProcessProof {
	return &updateProcessProof{file: file, challenge: "challenge", candidate: probe.Candidate{
		Identity: f.intent.Scope.Candidate, Database: "copy", Role: "proof_reader", DefaultAccount: "account",
		Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
	}}
}

const updateProcessMigratorPassword = "copied-migrator-fixture-password"

func updateProcessMigrationSocket(t *testing.T, f updateProcessFixture) (*os.File, updatePGIncarnation) {
	t.Helper()
	directory, err := openUpdatePGDir(unix.AT_FDCWD, f.store.cell.path(f.intent.Endpoint))
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, directory.Close()) })
	listenUpdateHealthTestSocket(t, updatePGSocketPath(directory))
	node, ok := updatePGSocket(directory)
	if !ok {
		t.Fatal("migration fixture has no private socket node")
	}
	// The restricted executor in this fixture never dials. Give it a measured
	// identity distinct from the launcher's PID and birth so substitutions show.
	return directory, updatePGIncarnation{PID: 570, Birth: "measured-postmaster:2291", Started: 1730123456001234, Socket: node}
}

func TestUpdateProcessBuildMigrationOrder(t *testing.T) {
	f := newUpdateProcessFixture(t)
	f.intent.Role = probe.MigratorRole
	directory, inc := updateProcessMigrationSocket(t, f)
	deadline := time.Now().UTC().Add(updateProcessTestLimit)
	hold := deadline.Add(time.Minute)
	from := update.Schemas{Core: 51, Sync: 2}
	to := update.Schemas{Core: 52, Sync: 7}
	approval := strings.Repeat("a", 64)
	var previousChallenge string
	for _, row := range []struct {
		name      string
		migration update.MigrationRange
	}{
		{"approved_range", update.MigrationRange{From: from, To: to, Approval: approval}},
		{"approved_equal", update.MigrationRange{From: to, To: to, Approval: approval}},
		{"no_op", update.MigrationRange{From: to, To: to, Approval: "none"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := f.store.cell.cfg.Root
			const account = "fixture-default-account"
			exchange, err := buildUpdateMigrationOrder(f.intent, root, account, updateProcessMigratorPassword, inc, directory, row.migration, deadline, hold)
			updateHoldCheck(t, err)
			t.Cleanup(func() { _ = exchange.line.Close(); _ = exchange.proof.file.Close() })
			if !slices.Equal(exchange.argv, []string{f.program(), "--localcell-update-probe"}) {
				t.Fatal("migration launcher did not receive the selected absolute program and restricted argument")
			}
			if len(exchange.environment) != 3 || !slices.Equal(exchange.environment[:2], []string{"LC_ALL=C", "LANG=C"}) {
				t.Fatal("migration environment contains an entry outside its private order and locale")
			}
			encoded, ok := strings.CutPrefix(exchange.environment[2], "WITSELF_LOCALCELL_UPDATE_ORDER=")
			var order struct {
				Version    int                     `json:"version"`
				Binding    probe.Binding           `json:"binding"`
				Deadline   time.Time               `json:"deadline"`
				Hold       time.Time               `json:"hold_deadline"`
				Connection probe.ProgramConnection `json:"connection"`
				Migration  update.MigrationRange   `json:"migration"`
			}
			if !ok || json.Unmarshal([]byte(encoded), &order) != nil {
				t.Fatal("launcher did not get exactly one decodable migration order")
			}
			if order.Version != 1 || !order.Deadline.Equal(deadline) || !order.Hold.Equal(hold) || !exchange.grant.Expires.Equal(deadline) {
				t.Fatal("the grant and program did not receive the shared migration deadline and later hold")
			}
			candidate := probe.Candidate{Identity: f.intent.Scope.Candidate, Database: "witself", Role: "witself_sync_migrator",
				DefaultAccount: account, Marker: probe.Marker(updateSQLMarker(f.intent.Scope))}
			if order.Binding.Candidate != candidate || exchange.proof.candidate != candidate {
				t.Fatal("order and launcher disagree with the authorized candidate, account, role, database or marker")
			}
			challenge := order.Binding.Challenge
			if challenge == "" || challenge == previousChallenge || exchange.proof.challenge != challenge {
				t.Fatal("order does not share one fresh challenge with the launcher")
			}
			previousChallenge = challenge
			image := sha256.Sum256([]byte(f.intent.Program + "\x00" + f.intent.ProgramDigest))
			want := probe.Binding{Installation: f.intent.Scope.Installation, Operation: f.intent.Scope.Operation,
				Generation: uint64(f.intent.Scope.Generation), Attempt: f.intent.Attempt, Challenge: challenge, Candidate: candidate,
				Process: probe.Process{Role: "migrator", Image: hex.EncodeToString(image[:]), Instance: f.intent.Attempt}}
			if order.Binding != want || exchange.grant.Binding != want {
				t.Fatal("grant or order changed the authorized process image or attempt scope")
			}
			var dir unix.Stat_t
			updateHoldCheck(t, unix.Stat(f.store.cell.path(f.intent.Endpoint), &dir))
			conn := order.Connection
			if conn.Directory != f.store.cell.path(f.intent.Endpoint) || conn.Device != uint64(dir.Dev) || conn.Inode != dir.Ino || conn.Socket != ".s.PGSQL.5432" {
				t.Fatal("order confused the pinned directory and the socket node identities")
			}
			if conn.PostmasterPID != inc.PID || conn.PostmasterCreation != inc.Birth || conn.PostmasterStart != inc.Started {
				t.Fatal("order changed the measured postmaster identity")
			}
			if !bytes.Equal(conn.Password, []byte(updateProcessMigratorPassword)) {
				t.Fatal("order changed the supplied migrator credential")
			}
			if order.Migration != row.migration || exchange.order.MigrationRange != row.migration {
				t.Fatal("order changed the approved migration coordinates or approval")
			}
			order.Connection.Password = nil
			committed, err := json.Marshal(order)
			updateHoldCheck(t, err)
			if exchange.order.Binding != sha256.Sum256(committed) || exchange.order.Account != account ||
				exchange.order.Marker != string(candidate.Marker) || exchange.order.PostmasterStart != inc.Started {
				t.Fatal("returned migration commitment disagrees with the launch order")
			}
		})
	}
}

func TestUpdateProcessBuiltMigrationExchange(t *testing.T) {
	for _, row := range []string{"answer_after_delivery", "mismatched_expiry", "answer_timeout"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			f.intent.Role = probe.MigratorRole
			directory, inc := updateProcessMigrationSocket(t, f)
			ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
			defer cancel()
			deadline, _ := ctx.Deadline()
			version := update.Schemas{Core: 51, Sync: 2}
			migration := update.MigrationRange{From: version, To: version, Approval: "none"}
			exchange, err := buildUpdateMigrationOrder(f.intent, f.store.cell.cfg.Root, "fixture-default-account", updateProcessMigratorPassword,
				inc, directory, migration, deadline, deadline.Add(time.Minute))
			updateHoldCheck(t, err)
			t.Cleanup(func() { _ = exchange.line.Close(); _ = exchange.proof.file.Close() })
			argv := append([]string{exchange.argv[0], "-test.run=^TestUpdateMigrationGrantChild$", "--"}, exchange.argv[1:]...)
			environment := append(slices.Clone(exchange.environment), updateProcessTestMark+"="+f.marker())
			launched, err := launchUpdateProcess(ctx, f.store, f.intent, argv, environment, &exchange.proof, nil)
			stopUpdateProcess(t, launched)
			updateHoldCheck(t, err)
			readMigrateEndMarker(t, f.marker()+".ready")
			if exchange.proof.file.Fd() != ^uintptr(0) {
				t.Fatal("launcher retained the transferred child endpoint")
			}

			grant := exchange.grant
			if row == "mismatched_expiry" {
				grant.Expires = grant.Expires.Add(-time.Second)
				if !time.Now().Before(grant.Expires) {
					t.Fatal("fixture's mismatched grant was already expired")
				}
			}
			delivery, cancelDelivery := context.WithTimeout(ctx, 250*time.Millisecond)
			defer cancelDelivery()
			updateHoldCheck(t, launched.sendUpdateMigrationGrant(delivery, exchange.line, grant, exchange.order))
			if wire := readMigrateEndMarker(t, f.marker()+".wire"); !bytes.Equal(wire, exchange.order.Binding[:]) {
				t.Fatal("child did not receive the original order commitment")
			}
			if row == "mismatched_expiry" {
				writeMigrateEndMarker(t, f.marker()+".release", nil)
				_, err := exchange.receiveUpdateMigrationAnswer(ctx)
				assertMigrateEndNoExecutor(t, f.marker())
				if err == nil || err.Error() != "proof_link_closed" {
					t.Fatal("expiry mismatch did not end the original exchange with EOF")
				}
				checkMigrateEndWaitResult(t, launched, 1, 0)
				return
			}
			if entered := readMigrateEndMarker(t, f.marker()+".executor"); !bytes.Equal(entered, exchange.order.Binding[:]) {
				t.Fatal("executor was entered for a different commitment")
			}
			if row == "answer_timeout" {
				wait, cancelWait := context.WithTimeout(ctx, 40*time.Millisecond)
				defer cancelWait()
				limit, _ := wait.Deadline()
				_, err := exchange.receiveUpdateMigrationAnswer(wait)
				if err == nil || err.Error() != "proof_link_limit" || time.Now().Before(limit) {
					t.Fatal("withheld answer did not end at the caller's earlier answer deadline")
				}
				return
			}
			<-delivery.Done()
			if ctx.Err() != nil {
				t.Fatal("fixture did not leave time for an answer after delivery ended")
			}
			writeMigrateEndMarker(t, f.marker()+".release", nil)
			answer, err := exchange.receiveUpdateMigrationAnswer(ctx)
			updateHoldCheck(t, err)
			if answer.Binding != exchange.order.Binding || answer.MigrationRange != migration || answer.PostmasterStart != inc.Started ||
				answer.BackendPID != 23 || answer.Account != update.MigrationAccountFingerprint("fixture-default-account") {
				t.Fatal("coordinator did not return the answer for the original order")
			}
			checkMigrateEndWaitResult(t, launched, 0, 0)
			permitDir := filepath.Dir(f.permissionPath())
			for _, name := range []string{"intent.json", "bound.json", "permission.json"} {
				raw, err := os.ReadFile(filepath.Join(permitDir, name))
				updateHoldCheck(t, err)
				if bytes.Contains(raw, []byte(updateProcessMigratorPassword)) {
					t.Fatal("migration credential escaped the private launch inputs")
				}
			}
			log, err := os.ReadFile(f.store.cell.path("journal", "updates", f.intent.Scope.Operation, updateProcessLogName))
			if !errors.Is(err, os.ErrNotExist) {
				updateHoldCheck(t, err)
			}
			if bytes.Contains(log, []byte(updateProcessMigratorPassword)) {
				t.Fatal("migration credential escaped to the operation log")
			}
		})
	}
}

func TestUpdateProcessLinkCandidate(t *testing.T) {
	marker := os.Getenv(updateProcessTestMark)
	if marker == "" {
		return
	}
	var binding probe.Binding
	updateHoldCheck(t, json.Unmarshal([]byte(os.Getenv(strings.TrimSuffix(updateProcessTestBinding, "="))), &binding))
	line, err := probe.OpenProgramLink(os.NewFile(3, "candidate proof"), binding)
	updateHoldCheck(t, err)
	defer func() { _ = line.Close() }()
	updateHoldCheck(t, os.WriteFile(marker+".tmp", []byte("{}"), 0o600))
	updateHoldCheck(t, os.Rename(marker+".tmp", marker))
	ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
	defer cancel()
	channel := line.Channel()
	_, err = channel.TakeGrant(ctx)
	updateHoldCheck(t, err)
	c := binding.Candidate
	answer := probe.Answer{Version: probe.Version, Binding: binding, Process: binding.Process, Proof: probe.Proof{
		Candidate: c.Identity, Marker: c.Marker, Database: c.Database, Role: c.Role, SessionRole: c.Role,
		DefaultAccount: c.DefaultAccount, Peer: probe.Peer{Network: "unix"},
	}}
	updateHoldCheck(t, channel.SendAnswer(ctx, answer))
}

// updateProcessTestInherited names the descriptors that this test program got
// from whoever started it. GitHub's runner leaves two pipes open, and every
// child inherits them. The product opens nothing before this is read.
var updateProcessTestInherited = func() map[string]string {
	inherited := map[string]string{}
	entries, _ := os.ReadDir("/proc/self/fd")
	for _, entry := range entries {
		if target, err := os.Readlink(filepath.Join("/proc/self/fd", entry.Name())); err == nil && (len(entry.Name()) > 1 || entry.Name() > "3") {
			inherited[entry.Name()] = target
		}
	}
	return inherited
}()

func checkUpdateProcessFiles(t *testing.T, pid int, socket string) {
	t.Helper()
	dir := filepath.Join("/proc", strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(dir)
	updateHoldCheck(t, err)
	found := false
	for _, entry := range entries {
		target, err := os.Readlink(filepath.Join(dir, entry.Name()))
		updateHoldCheck(t, err)
		switch {
		case target == socket && entry.Name() == "3":
			found = true
		case target == "/dev/null" && len(entry.Name()) == 1 && entry.Name() <= "2":
			// Standard descriptors.
		case target == "anon_inode:[eventpoll]" || target == "anon_inode:[eventfd]" || strings.HasPrefix(target, "/sys/fs/cgroup/"):
			// The Go runtime's own files, the CPU limit of its group among them.
		case updateProcessTestInherited[entry.Name()] == target:
			// Open before the first test began.
		default:
			t.Errorf("candidate inherited an unexpected descriptor at %s: %s", entry.Name(), target)
		}
	}
	if found != (socket != "") {
		t.Fatal("candidate descriptor 3 does not match the optional socket")
	}
}

func checkUpdateProcessProofPeer(t *testing.T, intent updatePermitIntent, p updateLaunchedProcess, dev, ino uint64) {
	t.Helper()
	if !p.verifyUpdateProofPeer(p.proofBinding, dev, ino) {
		t.Fatal("proof peer refused the verified candidate with its inherited socket")
	}
	coordinator, err := unix.PidfdOpen(os.Getpid(), 0)
	updateHoldCheck(t, err)
	other := os.NewFile(uintptr(coordinator), "coordinator handle")
	t.Cleanup(func() { _ = other.Close() })
	duplicate, err := unix.PidfdOpen(p.PID, 0)
	updateHoldCheck(t, err)
	closed := os.NewFile(uintptr(duplicate), "closed candidate handle")
	updateHoldCheck(t, closed.Close())
	missingHandle, foreignHandle, closedHandle, wrongBirth := p, p, p, p
	missingHandle.Handle, foreignHandle.Handle, closedHandle.Handle = nil, other, closed
	wrongBirth.Identity = "wrong-birth"
	for _, row := range []struct {
		name string
		p    updateLaunchedProcess
		dev  uint64
		ino  uint64
	}{
		{"missing_handle", missingHandle, dev, ino},
		{"foreign_handle", foreignHandle, dev, ino},
		{"closed_handle", closedHandle, dev, ino},
		{"wrong_birth", wrongBirth, dev, ino},
		{"wrong_device", p, dev + 1, ino},
		{"wrong_inode", p, dev, ino + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.p.verifyUpdateProofPeer(p.proofBinding, row.dev, row.ino) {
				t.Fatal("proof peer accepted a mismatched process or descriptor identity")
			}
		})
	}
	for _, row := range []struct {
		name   string
		change func(*probe.Binding)
	}{
		{"installation", func(b *probe.Binding) { b.Installation += "x" }},
		{"operation", func(b *probe.Binding) { b.Operation += "x" }},
		{"generation", func(b *probe.Binding) { b.Generation++ }},
		{"attempt", func(b *probe.Binding) { b.Attempt += "x" }},
		{"challenge", func(b *probe.Binding) { b.Challenge += "x" }},
		{"role", func(b *probe.Binding) { b.Process.Role = "worker" }},
		{"program_path", func(b *probe.Binding) {
			moved := intent
			moved.Program += "-other"
			b.Process.Image = moved.updateProofBinding(b.Candidate, b.Challenge).Process.Image
		}},
		{"program_digest", func(b *probe.Binding) {
			changed := intent
			changed.ProgramDigest = strings.Repeat("0", 64)
			b.Process.Image = changed.updateProofBinding(b.Candidate, b.Challenge).Process.Image
		}},
		{"instance", func(b *probe.Binding) { b.Process.Instance += "x" }},
		{"candidate_identity", func(b *probe.Binding) { b.Candidate.Identity += "x" }},
		{"candidate_database", func(b *probe.Binding) { b.Candidate.Database += "x" }},
		{"candidate_role", func(b *probe.Binding) { b.Candidate.Role += "x" }},
		{"candidate_account", func(b *probe.Binding) { b.Candidate.DefaultAccount += "x" }},
		{"candidate_marker", func(b *probe.Binding) { b.Candidate.Marker += "x" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			binding := p.proofBinding
			row.change(&binding)
			if p.verifyUpdateProofPeer(binding, dev, ino) {
				t.Fatal("proof peer accepted a changed grant binding")
			}
		})
	}

}

func TestUpdateProcessPostgresLog(t *testing.T) {
	for _, role := range []string{"postmaster", "recovery"} {
		t.Run(role, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			f.intent.Role, f.intent.Number = role, 1
			path := f.store.cell.path("journal", "updates", f.intent.Scope.Operation, updateProcessLogName)
			if role == "recovery" {
				original := f.intent
				original.Role, original.Attempt = "postmaster", "attempt_bbbbbbbbbbbbbbbb"
				updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), original))
				f.intent.Number = 2
				updateHoldCheck(t, os.WriteFile(path, []byte("prior attempt\n"), 0o600))
			}
			p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), append(f.environment(), updateProcessTestLog), nil, nil)
			stopUpdateProcess(t, p)
			updateHoldCheck(t, err)
			waitUpdateProcessEffect(t, f.marker())
			info, err := os.Lstat(path)
			if err != nil || !privateUpdateLockFile(info) {
				t.Fatal("PostgreSQL output did not go to the private operation log")
			}
			logged, err := os.ReadFile(path)
			updateHoldCheck(t, err)
			if role == "recovery" {
				var kept bool
				logged, kept = bytes.CutPrefix(logged, []byte("prior attempt\n"))
				if !kept {
					t.Fatal("recovery discarded the prior attempt's log")
				}
			}
			if !bytes.HasPrefix(logged, []byte("stdout\nstderr\n")) {
				t.Fatal("PostgreSQL output did not append both streams to the log")
			}
			if info.Size() != updateProcessLogLimit {
				t.Fatal("PostgreSQL output did not stop at the log limit")
			}
		})
	}
}

func TestUpdateProcessUnsafePostgresLog(t *testing.T) {
	for _, row := range []struct {
		name  string
		plant func(t *testing.T, path, other string)
	}{
		{"symlink", func(t *testing.T, path, other string) { updateHoldCheck(t, os.Symlink(other, path)) }},
		{"hardlink", func(t *testing.T, path, other string) { updateHoldCheck(t, os.Link(other, path)) }},
		{"public", func(t *testing.T, path, _ string) {
			updateHoldCheck(t, os.WriteFile(path, nil, 0o600))
			updateHoldCheck(t, os.Chmod(path, 0o644))
		}},
		{"oversized", func(t *testing.T, path, _ string) {
			updateHoldCheck(t, os.WriteFile(path, make([]byte, updateProcessLogLimit+1), 0o600))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			f.intent.Role, f.intent.Number = "postmaster", 1
			path := f.store.cell.path("journal", "updates", f.intent.Scope.Operation, updateProcessLogName)
			other := f.store.cell.path("other-log")
			updateHoldCheck(t, os.WriteFile(other, nil, 0o600))
			row.plant(t, path, other)
			p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, nil)
			stopUpdateProcess(t, p)
			if err != errUpdateProcessLog || p.PID != 0 {
				t.Fatal("unsafe log crossed the child start boundary")
			}
		})
	}
}

func TestUpdatePGNumberAcrossPreflight(t *testing.T) {
	for _, row := range []string{"stable", "changed"} {
		t.Run(row, func(t *testing.T) {
			store, start, operation, _ := newUpdatePGPreflightFixture(t)
			ctx := t.Context()
			config := filepath.Join(operation, updatePGConfigDir)
			profile, err := renderUpdatePGConfig(start.inventory.settings, start.roles)
			updateHoldCheck(t, err)
			updateHoldCheck(t, store.prepareUpdatePGProfile(ctx, config, filepath.Join(config, updatePGSocketDir), profile, false))
			permits := filepath.Join(operation, "permits")
			original := start.intent
			original.Role, original.Number, original.Attempt = "postmaster", 1, "attempt_yyyyyyyyyyyyyyyy"
			writeUpdatePermitTestIntent(t, permits, original)
			prior := start.intent
			prior.Role, prior.Number, prior.Attempt = "recovery", 2, "attempt_zzzzzzzzzzzzzzzz"
			if row == "changed" {
				initial := prior
				initial.Role, initial.Number = "helper", 0
				writeUpdatePermitTestIntent(t, permits, initial)
				sync := syncUpdateJournalDirectory
				t.Cleanup(func() { syncUpdateJournalDirectory = sync })
				changed := false
				syncUpdateJournalDirectory = func(dir string) error {
					if dir == operation && !changed {
						writeUpdatePermitTestIntent(t, permits, prior)
						changed = true
					}
					return sync(dir)
				}
			} else {
				writeUpdatePermitTestIntent(t, permits, prior)
			}
			// The unsafe log stops launch after the durable intent, before starting a child.
			updateHoldCheck(t, os.Symlink("missing", filepath.Join(operation, updateProcessLogName)))
			gone := &updateAllGone{scope: start.intent.Scope, hold: store.hold, reason: updateExitCommit, attempts: []string{original.Attempt, prior.Attempt}}
			p, _, err := store.recoverUpdatePostgres(ctx, start, gone)
			seen := readUpdatePermit(ctx, store.cell.cfg.Root, start.intent.Scope, start.intent.Attempt)
			if row == "changed" {
				if err != errUpdatePGForeign || p.PID != 0 || seen.State != updatePermitNone {
					t.Fatal("startup overlooked the disagreement between its independent readings")
				}
				return
			}
			if err != errUpdateProcessLog || p.PID != 0 || seen.State != updatePermitIntentOnly || seen.Intent.Number != 3 {
				t.Fatal("startup did not pass the independently measured number to the launch intent")
			}
		})
	}
}

func TestUpdateProcessController(t *testing.T) {
	if len(os.Args) != 5 || os.Args[2] != "--" {
		return
	}
	c, err := New(Config{Root: os.Args[3]})
	updateHoldCheck(t, err)
	var intent updatePermitIntent
	raw, err := os.ReadFile(c.path(updateProcessTestSource))
	updateHoldCheck(t, err)
	updateHoldCheck(t, json.Unmarshal(raw, &intent))
	s := openUpdateStoreFixture(t, c)
	f := updateProcessFixture{s, intent}
	p, err := launchUpdateProcess(t.Context(), s, intent, f.args(), f.environment(), nil, func(stage string, child updateLaunchedProcess) {
		if stage == os.Args[4] {
			_, _ = fmt.Fprintln(os.Stdout, child.PID)
			_, _ = io.Copy(io.Discard, os.Stdin)
		}
	})
	stopUpdateProcess(t, p)
	updateHoldCheck(t, err)
	t.Fatal("controller passed the requested cut")
}

func TestUpdateProcessCuts(t *testing.T) {
	// Reap the controller's actual child after killing the controller. The
	// test runner is sequential here and only waits for the reported PID.
	updateHoldCheck(t, unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0))
	t.Cleanup(func() { updateHoldCheck(t, unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0)) })
	for _, row := range []struct {
		stage string
		state updatePermitState
		runs  bool
	}{
		{"intent", updatePermitIntentOnly, false}, {"held", updatePermitIntentOnly, false},
		{"started", updatePermitIntentOnly, false}, {"opened", updatePermitIntentOnly, false},
		{"bound", updatePermitBound, false},
		{"rechecked", updatePermitBound, false}, {"permitted", updatePermitPermitted, false},
		{"released", updatePermitPermitted, true}, {"verified", updatePermitPermitted, true},
	} {
		t.Run(row.stage, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			f.read(t, updatePermitNone)
			raw, err := json.Marshal(f.intent)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(f.store.cell.path(updateProcessTestSource), raw, 0o600))
			updateHoldCheck(t, f.store.hold.Close())
			ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestUpdateProcessController$", "--", f.store.cell.cfg.Root, row.stage)
			cmd.Env = []string{"WITSELF_HOME=" + t.TempDir(), "DSH_HOME=" + t.TempDir()}
			input, err := cmd.StdinPipe()
			updateHoldCheck(t, err)
			defer func() { _ = input.Close() }()
			output, err := cmd.StdoutPipe()
			updateHoldCheck(t, err)
			updateHoldCheck(t, cmd.Start())
			t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
			line, err := bufio.NewReader(output).ReadString('\n')
			if err != nil {
				t.Fatal("controller did not reach the requested cut")
			}
			pid, err := strconv.Atoi(strings.TrimSpace(line))
			updateHoldCheck(t, err)
			if (pid > 0) != (row.stage != "intent" && row.stage != "held") {
				t.Fatal("cut disagreed with the expected start boundary")
			}
			var orphan censusProcess
			if pid > 0 {
				fd, err := unix.PidfdOpen(pid, 0)
				updateHoldCheck(t, err)
				orphan = censusProcess{pid: pid, fd: fd}
				t.Cleanup(func() {
					_ = unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0)
					_ = unix.Close(fd)
					reapUpdateProcess(t, pid, "")
				})
			}
			if row.stage == "opened" {
				// The opened message precedes the binding. Stop the real helper
				// at the barrier so it cannot read EOF before recovery sees it.
				orphan.signal(t, unix.SIGSTOP)
				waitUpdateProcessStopped(t, pid)
				parent, alive, err := processIdentity(cmd.Process.Pid)
				updateHoldCheck(t, err)
				intent := f.read(t, updatePermitIntentOnly).Intent
				if !alive || intent.ParentPID != cmd.Process.Pid || intent.ParentIdentity != parent {
					t.Fatal("unbound attempt did not record the actual barrier owner")
				}
			}
			updateHoldCheck(t, cmd.Process.Kill())
			var exited *exec.ExitError
			if !errors.As(cmd.Wait(), &exited) {
				t.Fatal("controller did not die at the cut")
			}
			view := f.read(t, row.state)
			if (row.state == updatePermitBound || row.state == updatePermitPermitted) && view.Binding.PID != pid {
				t.Fatal("cut did not preserve the identity-bound child")
			}
			if row.stage == "opened" {
				assertUpdateProcessOrphan(t, f, orphan)
			}
			if row.runs {
				if effect := waitUpdateProcessEffect(t, f.marker()); effect.PID != pid {
					t.Fatal("cut allowed a different child to run")
				}
			} else {
				if pid > 0 {
					reapUpdateProcess(t, pid, f.marker())
				}
				assertUpdateProcessNoEffect(t, f.marker())
			}
		})
	}
}

func waitUpdateProcessStopped(t *testing.T, pid int) {
	t.Helper()
	path := filepath.Join("/proc", strconv.Itoa(pid), "status")
	deadline := time.Now().Add(updateProcessTestLimit)
	for time.Now().Before(deadline) {
		status, err := (processCensusProc{}).read(path)
		updateHoldCheck(t, err)
		if state := statusField(status, "State"); len(state) > 0 && state[0] == "T" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("unbound helper did not stop at its barrier")
}

func assertUpdateProcessOrphan(t *testing.T, f updateProcessFixture, orphan censusProcess) {
	t.Helper()
	survey := f.store.cell.processSurvey(processCensusProc{})
	survey.root = f.store.cell.path("journal", "updates", f.intent.Scope.Operation)
	seen, err := survey.runUpdatePass(t.Context())
	updateHoldCheck(t, err)
	if seen.Answer != censusFound || seen.PID != orphan.pid || seen.Fact != censusFactFolder {
		t.Fatalf("operation census did not identify the exact unbound orphan by its working directory: %s / %s", seen.Answer, seen.Fact)
	}
	store := openUpdateStoreFixture(t, f.store.cell)
	noSignal := func(int, unix.Signal, *unix.Siginfo, int) error {
		t.Fatal("departure proof tried to signal the unbound helper")
		return nil
	}
	prove := func() updateExitResult {
		return store.proveUpdateExitWith(t.Context(), f.intent.Scope, updateExitAbort, nil, nil, survey, noSignal, updateProcessTestLimit, true)
	}
	if result := prove(); result.allGone != nil || result.attempt != f.intent.Attempt {
		t.Fatal("departure proof did not name the unbound attempt still waiting at its barrier")
	}
	orphan.signal(t, unix.SIGCONT)
	if !orphan.gone(updateProcessTestLimit) {
		t.Fatal("unbound orphan did not exit after its parent's barrier pipe closed")
	}
	reapUpdateProcess(t, orphan.pid, f.marker())
	result := prove()
	proof := result.allGone
	if proof == nil || proof.scope != f.intent.Scope || len(proof.attempts) != 1 || proof.attempts[0] != f.intent.Attempt {
		t.Fatalf("departure proof did not cover the exact unbound attempt after its orphan exited: %v", result.state)
	}
}

func reapUpdateProcess(t *testing.T, pid int, marker string) {
	t.Helper()
	deadline := time.Now().Add(updateProcessTestLimit)
	for {
		if marker != "" {
			assertUpdateProcessNoEffect(t, marker)
		}
		got, err := unix.Wait4(pid, nil, unix.WNOHANG, nil)
		if got == pid || errors.Is(err, unix.ECHILD) {
			return
		}
		updateHoldCheck(t, err)
		if time.Now().After(deadline) {
			t.Fatal("orphan did not exit at the cut")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestUpdateProcessSwappedProgram(t *testing.T) {
	for _, stage := range []string{"opened", "permitted"} {
		t.Run(stage, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			original, err := os.Stat(f.program())
			updateHoldCheck(t, err)
			swapped := false
			p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, func(at string, _ updateLaunchedProcess) {
				if at == stage {
					updateHoldCheck(t, os.Rename(f.program(), f.program()+".kept"))
					updateHoldCheck(t, os.WriteFile(f.program(), []byte("replacement"), 0o700))
					swapped = true
				}
			})
			stopUpdateProcess(t, p)
			if err != nil || !swapped {
				t.Fatal("kept image was not used across the path replacement")
			}
			if effect := waitUpdateProcessEffect(t, f.marker()); effect.PID != p.PID {
				t.Fatal("the kept image did not run as the bound process")
			}
			running, err := os.Stat(filepath.Join("/proc", strconv.Itoa(p.PID), "exe"))
			if err != nil || !os.SameFile(original, running) {
				t.Fatal("running program was substituted after the helper opened it")
			}
			f.read(t, updatePermitPermitted)
		})
	}
}

func TestUpdateProcessChangedProgramBytes(t *testing.T) {
	f := newUpdateProcessFixture(t)
	changed := false
	p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, func(stage string, _ updateLaunchedProcess) {
		if stage == "permitted" {
			// Appending bytes changes the digest but leaves this ELF executable.
			file, err := os.OpenFile(f.program(), os.O_WRONLY|os.O_APPEND, 0)
			updateHoldCheck(t, err)
			_, err = io.WriteString(file, "changed after admission")
			updateHoldCheck(t, errors.Join(err, file.Close()))
			changed = true
		}
	})
	stopUpdateProcess(t, p)
	if !changed || !errors.Is(err, errUpdateProcessUnverified) {
		t.Fatal("changed opened bytes did not leave a permitted, unverified attempt")
	}
	f.read(t, updatePermitPermitted)
	assertUpdateProcessNoEffect(t, f.marker())
}

func TestUpdateProcessLostHolds(t *testing.T) {
	for _, row := range []struct {
		stage string
		state updatePermitState
		path  string
		child bool
		err   error
	}{
		{"intent", updatePermitIntentOnly, updateHoldOwnerFile, false, errUpdateStoreScope},
		{"held", updatePermitIntentOnly, updateHoldOwnerFile, false, errUpdateStoreScope},
		{"logged", updatePermitIntentOnly, updateHoldRunFile, false, errUpdateStoreScope},
		{"opened", updatePermitIntentOnly, updateHoldRunFile, true, errUpdateStoreRecord},
		{"bound", updatePermitBound, updateHoldRunFile, true, errUpdateStoreScope},
		{"rechecked", updatePermitBound, updateHoldOwnerFile, true, errUpdateProcessUnverified},
		{"permitted", updatePermitPermitted, updateHoldOwnerFile, true, errUpdateStoreScope},
		{"verified", updatePermitPermitted, updateHoldRunFile, true, errUpdateProcessUnverified},
	} {
		t.Run(row.stage, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			f.intent.Role, f.intent.Number = "postmaster", 1
			p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, func(stage string, _ updateLaunchedProcess) {
				if stage == row.stage {
					path := f.store.cell.path(row.path)
					updateHoldCheck(t, os.Rename(path, path+".moved"))
				}
			})
			stopUpdateProcess(t, p)
			if row.stage == "held" {
				path := f.store.cell.path("journal", "updates", f.intent.Scope.Operation, updateProcessLogName)
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatal("private log opened after losing the hold")
				}
			}
			if row.child != (p.PID > 0) {
				t.Fatal("inert child started without the hold or did not reach the cut")
			}
			if err != row.err {
				t.Fatal("lost hold crossed the permission boundary")
			}
			f.read(t, row.state)
			if row.stage == "verified" {
				waitUpdateProcessEffect(t, f.marker())
				return
			}
			if row.child {
				deadline := time.Now().Add(updateProcessTestLimit)
				for {
					_, alive, err := processIdentity(p.PID)
					updateHoldCheck(t, err)
					if !alive {
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("inert child kept running after permission was refused")
					}
					time.Sleep(5 * time.Millisecond)
				}
			}
			assertUpdateProcessNoEffect(t, f.marker())
		})
	}
}

func startRawUpdateProcess(t *testing.T, binary string, f updateProcessFixture) (updateProcessReady, io.WriteCloser, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), updateProcessTestLimit)
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, binary, updateProcessHelperArgument, f.store.cell.cfg.Root, f.intent.Scope.Operation, f.intent.Attempt)
	cmd.Env = []string{}
	input, err := cmd.StdinPipe()
	updateHoldCheck(t, err)
	t.Cleanup(func() { _ = input.Close() })
	ready, writer, err := os.Pipe()
	updateHoldCheck(t, err)
	defer func() { _ = ready.Close() }()
	defer func() { _ = writer.Close() }()
	cmd.ExtraFiles = []*os.File{nil, writer}
	updateHoldCheck(t, cmd.Start())
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		close(done)
	}()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	updateHoldCheck(t, writer.Close())
	updateHoldCheck(t, ready.SetReadDeadline(time.Now().Add(updateProcessTestLimit)))
	var child updateProcessReady
	if !readUpdateProcessMessage(ready, &child, 512) || child.PID != cmd.Process.Pid {
		t.Fatal("inert helper did not open its program")
	}
	return child, input, done
}

func TestUpdateProcessRefusesGrant(t *testing.T) {
	for _, kind := range []string{"foreign_process", "wrong_process_number", "wrong_creation_identity", "wrong_digest", "absent_permission", "short", "extra", "overlong"} {
		t.Run(kind, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), f.intent))
			child, input, done := startRawUpdateProcess(t, os.Args[0], f)
			pid := child.PID
			if kind == "foreign_process" {
				pid = os.Getpid()
			}
			identity, alive, err := processIdentity(pid)
			if err != nil || !alive {
				t.Fatal("grant fixture process was not alive")
			}
			if kind == "wrong_process_number" {
				pid = os.Getpid()
			}
			if kind == "wrong_creation_identity" {
				ticks, alive, err := linuxProcessStartTicks(pid)
				if err != nil || !alive {
					t.Fatal("grant fixture process creation ticks were unavailable")
				}
				identity = f.intent.Boot + ":" + strconv.FormatUint(ticks+1, 10)
			}
			raw, err := json.Marshal(f.intent)
			updateHoldCheck(t, err)
			binding, err := f.store.writeUpdatePermit(t.Context(), f.intent, updatePermitBinding{Intent: updateProgressDigest(raw), PID: pid, Identity: identity})
			updateHoldCheck(t, err)
			permissionRecord := updatePermitPermission{Binding: binding}
			raw, err = json.Marshal(permissionRecord)
			updateHoldCheck(t, err)
			permission := updateProgressDigest(raw)
			state := updatePermitBound
			if kind != "absent_permission" {
				_, err := f.store.writeUpdatePermit(t.Context(), f.intent, permissionRecord)
				updateHoldCheck(t, err)
				state = updatePermitPermitted
			}
			grant := updateProcessGrant{Permission: permission, Args: f.args(), Env: f.environment()}
			switch kind {
			case "wrong_digest":
				grant.Permission = updateProgressDigest([]byte("different permission"))
			case "absent_permission":
				grant.Permission = ""
			}
			if kind == "overlong" {
				grant.Env = append(grant.Env, "EXTRA=")
			}
			raw, err = json.Marshal(grant)
			updateHoldCheck(t, err)
			switch kind {
			case "short":
				raw = raw[:len(raw)-1]
			case "extra":
				raw = append(raw, ' ')
			case "overlong":
				// The packet is otherwise canonical and fits the kernel's exec
				// limits. Only the wire length check can refuse it.
				grant.Env[2] += strings.Repeat("a", updateProcessMaxBytes+1-len(raw))
				raw, err = json.Marshal(grant)
				updateHoldCheck(t, err)
			}
			if _, err := input.Write(raw); err != nil && (kind != "overlong" || !errors.Is(err, unix.EPIPE)) {
				t.Fatal("could not send the test grant")
			}
			updateHoldCheck(t, input.Close())
			waitUpdateProcessGrantRefusal(t, done, f.marker())
			f.read(t, state)
			assertUpdateProcessNoEffect(t, f.marker())
		})
	}
}

func TestUpdateProcessUnverified(t *testing.T) {
	f := newUpdateProcessFixture(t)
	killed := false
	p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, func(stage string, child updateLaunchedProcess) {
		if stage == "released" {
			fd := int(child.Handle.Fd())
			updateHoldCheck(t, unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0))
			if n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 1000); err != nil || n != 1 {
				t.Fatal("fixture process did not exit before the replacement check")
			}
			killed = true
		}
	})
	stopUpdateProcess(t, p)
	if !killed || !errors.Is(err, errUpdateProcessUnverified) || p.PID <= 0 || p.Handle == nil || p.Identity == "" || p.Attempt != f.intent.Attempt {
		t.Fatal("unobserved execution lost its permitted attempt or returned success")
	}
	f.read(t, updatePermitPermitted)
}

func TestUpdateProcessAttemptBudget(t *testing.T) {
	f := newUpdateProcessFixture(t)
	p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, nil)
	stopUpdateProcess(t, p)
	updateHoldCheck(t, err)
	waitUpdateProcessEffect(t, f.marker())
	original := f.read(t, updatePermitPermitted)
	t.Run("reuse", func(t *testing.T) {
		other, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, nil)
		stopUpdateProcess(t, other)
		if err == nil || other.PID != 0 || f.read(t, updatePermitPermitted) != original {
			t.Fatal("reused attempt launched a child or replaced the first binding")
		}
	})

}

func waitUpdateProcessGrantRefusal(t *testing.T, done <-chan error, marker string) {
	t.Helper()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			var exited *exec.ExitError
			if !errors.As(err, &exited) || exited.ExitCode() != 125 {
				t.Fatal("helper did not refuse the invalid grant")
			}
			return
		case <-ticker.C:
			assertUpdateProcessNoEffect(t, marker)
		}
	}
}

func TestUpdateProcessWrongObservedImage(t *testing.T) {
	f := newUpdateProcessFixture(t)
	f.store.cell.cfg.Timeout = 3 * time.Second
	other := f.store.cell.path("same-bytes-other-image")
	copyUpdateProcessTestImage(t, other)
	environment := append(f.environment(), updateProcessTestRelay+"="+other)
	replaced := false
	p, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), environment, nil, func(stage string, child updateLaunchedProcess) {
		if stage == "released" {
			if effect := waitUpdateProcessEffect(t, f.marker()); effect.PID != child.PID {
				t.Fatal("fixture did not replace the original candidate process")
			}
			replaced = true
		}
	})
	stopUpdateProcess(t, p)
	if !replaced || !errors.Is(err, errUpdateProcessUnverified) {
		t.Fatal("replacement observer accepted a different executable inode")
	}
	f.read(t, updatePermitPermitted)
}

func TestUpdateProcessPrivatePGStampCuts(t *testing.T) {
	for _, row := range []string{"postmaster", "recovery", "verification_failed", "publication_failed"} {
		t.Run(row, func(t *testing.T) {
			f := newUpdateProcessFixture(t)
			f.intent.Role, f.intent.Number = "postmaster", 1
			if row == "recovery" {
				original := f.intent
				original.Attempt = "attempt_bbbbbbbbbbbbbbbb"
				updateHoldCheck(t, f.store.beginUpdatePermit(t.Context(), original))
				f.intent.Role, f.intent.Number = "recovery", 2
			}
			syncDirectory := syncUpdateStoreDirectory
			t.Cleanup(func() { syncUpdateStoreDirectory = syncDirectory })
			var intent, bound, permitted, released, syncFailed bool
			_, err := launchUpdateProcess(t.Context(), f.store, f.intent, f.args(), f.environment(), nil, func(stage string, p updateLaunchedProcess) {
				switch stage {
				case "started":
					stopUpdateProcess(t, p)
				case "intent":
					intent = true
					assertUpdatePrivatePGStamp(t, f.store, "", "intent")
				case "bound":
					bound = true
					assertUpdatePrivatePGStamp(t, f.store, "", "binding")
				case "rechecked":
					if row == "publication_failed" {
						syncUpdateStoreDirectory = func(path string) error {
							if path != filepath.Dir(f.permissionPath()) {
								return syncDirectory(path)
							}
							syncFailed = true
							return os.ErrPermission
						}
					}
				case "permitted":
					permitted = true
					assertUpdatePrivatePGStamp(t, f.store, f.read(t, updatePermitPermitted).PermissionDigest, "permitted cut")
					assertUpdateProcessNoEffect(t, f.marker())
				case "released":
					released = true
					assertUpdatePrivatePGStamp(t, f.store, f.read(t, updatePermitPermitted).PermissionDigest, "released cut")
					if row == "verification_failed" {
						endUpdatePrivatePGFixture(t, p)
					}
				}
			})
			if !intent || !bound {
				t.Fatal("launcher did not cross intent and binding")
			}
			want := f.read(t, updatePermitPermitted).PermissionDigest
			switch row {
			case "publication_failed":
				if !syncFailed || permitted || released || err != errUpdateProcessUnverified || updateProcessHolds(t.Context(), f.store) {
					t.Fatal("effected publication failure did not stop before the permission cut and poison the hold")
				}
				want = ""
			case "verification_failed":
				if !permitted || !released || err != errUpdateProcessUnverified {
					t.Fatal("verification failure did not follow a successful permission and release")
				}
			default:
				if !permitted || !released || err != nil {
					t.Fatalf("launcher did not complete permission, release and verification: %v", err)
				}
			}
			assertUpdatePrivatePGStamp(t, f.store, want, "return from launch")
		})
	}
}

func TestUpdateProcessPrivatePGStampPreservation(t *testing.T) {
	f := newUpdateProcessFixture(t)
	f.intent.Role, f.intent.Number = "postmaster", 1
	ctx := t.Context()
	p, err := launchUpdateProcess(ctx, f.store, f.intent, f.args(), f.environment(), nil, nil)
	stopUpdateProcess(t, p)
	updateHoldCheck(t, err)
	prior := f.read(t, updatePermitPermitted).PermissionDigest
	assertUpdatePrivatePGStamp(t, f.store, prior, "first private permission")

	helper := f
	helper.intent.Role, helper.intent.Number, helper.intent.Attempt = "helper", 0, "attempt_bbbbbbbbbbbbbbbb"
	h, err := launchUpdateProcess(ctx, helper.store, helper.intent, helper.args(), helper.environment(), nil, nil)
	stopUpdateProcess(t, h)
	updateHoldCheck(t, err)
	helper.read(t, updatePermitPermitted)
	assertUpdatePrivatePGStamp(t, helper.store, prior, "non-PostgreSQL permission")
	endUpdatePrivatePGFixture(t, h)
	endUpdatePrivatePGFixture(t, p)

	failed := f
	failed.intent.Role, failed.intent.Number, failed.intent.Attempt = "recovery", 2, "attempt_cccccccccccccccc"
	// The bound attempt is valid when the permission writer starts. Introduce
	// the refusing record from inside the writer's hold check.
	var armed, refused, permitted bool
	installation := failed.store.installation
	failed.store.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
		if armed {
			armed, refused = false, true
			updateHoldCheck(t, os.WriteFile(failed.permissionPath(), []byte("permission conflict"), 0o600))
		}
		return installation.RevalidateInstallation(ctx, root)
	})
	rejected, err := launchUpdateProcess(ctx, failed.store, failed.intent, failed.args(), failed.environment(), nil, func(stage string, _ updateLaunchedProcess) {
		switch stage {
		case "bound":
			assertUpdatePrivatePGStamp(t, failed.store, prior, "subsequent private binding")
		case "rechecked":
			armed = true
		case "permitted":
			permitted = true
		}
	})
	stopUpdateProcess(t, rejected)
	if !refused || permitted || err != errUpdateProcessUnverified {
		t.Fatal("subsequent permission did not fail inside the writer before publication")
	}
	updateHoldCheck(t, os.Remove(failed.permissionPath()))
	failed.read(t, updatePermitBound)
	assertUpdatePrivatePGStamp(t, failed.store, prior, "refused private permission")
	if failed.store.hold.PublicationUnproved() || !updateProcessHolds(ctx, failed.store) {
		t.Fatal("permission refused before its first effect consumed the hold")
	}

	recovery := f
	recovery.intent.Role, recovery.intent.Number, recovery.intent.Attempt = "recovery", 3, "attempt_dddddddddddddddd"
	copied := recovery.store
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				if updatePrivatePGFixtureStamp(copied) == "" {
					t.Error("copied store observed an empty stamp during permission replacement")
					return
				}
			}
		}
	}()
	next, err := launchUpdateProcess(ctx, recovery.store, recovery.intent, recovery.args(), recovery.environment(), nil, nil)
	close(stop)
	<-done
	stopUpdateProcess(t, next)
	updateHoldCheck(t, err)
	want := recovery.read(t, updatePermitPermitted).PermissionDigest
	if want == prior {
		t.Fatal("fixture reused the first private permission digest")
	}
	assertUpdatePrivatePGStamp(t, recovery.store, want, "replacement recovery permission")
}

func (f updateProcessFixture) permissionPath() string {
	return f.store.cell.path("journal", "updates", f.intent.Scope.Operation, "permits", f.intent.Attempt, "permission.json")
}

func endUpdatePrivatePGFixture(t *testing.T, p updateLaunchedProcess) {
	t.Helper()
	fd := int(p.Handle.Fd())
	updateHoldCheck(t, unix.PidfdSendSignal(fd, unix.SIGKILL, nil, 0))
	if n, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, 1000); err != nil || n != 1 {
		t.Fatal("fixture process did not exit after its pidfd signal")
	}
}

func assertUpdatePrivatePGStamp(t *testing.T, s updateStore, want string, at string) {
	t.Helper()
	if updatePrivatePGFixtureStamp(s) != want {
		t.Fatalf("acquisition stamp did not match at %s", at)
	}
}

func updatePrivatePGFixtureStamp(s updateStore) string {
	s.hold.mu.Lock()
	defer s.hold.mu.Unlock()
	return s.hold.privatePGPermission
}
