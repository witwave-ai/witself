package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"golang.org/x/sys/unix"
)

func updateHealthTestRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "hj")
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, os.RemoveAll(root)) })
	return root
}

func listenUpdateHealthTestSocket(t *testing.T, path string) {
	t.Helper()
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	updateHoldCheck(t, err)
	listener.SetUnlinkOnClose(false)
	t.Cleanup(func() { updateHoldCheck(t, listener.Close()) })
	updateHoldCheck(t, os.Chmod(path, 0o700))
}

func startUpdateHealthTestChild(t *testing.T, dir string) updateLaunchedProcess {
	t.Helper()
	self, err := os.Executable()
	updateHoldCheck(t, err)
	cmd := exec.CommandContext(t.Context(), self, "-test.run=^TestUpdatePGIdleChild$")
	cmd.Dir = dir
	cmd.Env = []string{"WITSELF_UPDATE_PG_IDLE_TEST=1"}
	updateHoldCheck(t, cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	birth, alive, err := processIdentity(cmd.Process.Pid)
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("kernel fixture child is gone")
	}
	return updateLaunchedProcess{PID: cmd.Process.Pid, Identity: birth}
}

type updateHealthEndingContext struct {
	context.Context
	checks, allowed int
}

func (c *updateHealthEndingContext) Err() error {
	c.checks++
	if c.checks > c.allowed {
		return context.DeadlineExceeded
	}
	return nil
}

func TestCheckUpdateHealthProcesses(t *testing.T) {
	for _, row := range []struct {
		name string
		want error
	}{
		{"live", nil},
		{"server_birth", errUpdateHealth},
		{"worker_birth", errUpdateHealth},
		{"postmaster_birth", errUpdateHealth},
		{"socket_replaced", errUpdateHealth},
		{"folder_replaced", errUpdateHealth},
		{"wrong_working_folder", errUpdateHealth},
		{"ended_before", context.DeadlineExceeded},
		{"ended_after", context.DeadlineExceeded},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := updateHealthTestRoot(t)
			data, endpoint := filepath.Join(root, "data"), filepath.Join(root, "socket")
			updateHoldCheck(t, os.Mkdir(data, 0o700))
			updateHoldCheck(t, os.Mkdir(endpoint, 0o700))
			leaf := filepath.Join(endpoint, updatePGSocketName)
			listenUpdateHealthTestSocket(t, leaf)
			held, err := openUpdatePGDir(unix.AT_FDCWD, endpoint)
			updateHoldCheck(t, err)
			t.Cleanup(func() { updateHoldCheck(t, held.Close()) })
			id, ok := updatePGSocket(held)
			if !ok {
				t.Fatal("kernel fixture socket is not usable")
			}
			server, worker := startUpdateHealthTestChild(t, root), startUpdateHealthTestChild(t, root)
			working := data
			if row.name == "wrong_working_folder" {
				working = root
			}
			pg := startUpdateHealthTestChild(t, working)
			inc := updatePGIncarnation{PID: pg.PID, Birth: pg.Identity, Socket: id}
			ctx := t.Context()
			switch row.name {
			case "server_birth":
				server.Identity += "0"
			case "worker_birth":
				worker.Identity += "0"
			case "postmaster_birth":
				pg.Identity += "0"
				inc.Birth = pg.Identity
			case "socket_replaced":
				second := filepath.Join(endpoint, "second")
				listenUpdateHealthTestSocket(t, second)
				updateHoldCheck(t, os.Rename(second, leaf))
			case "folder_replaced":
				renamed := filepath.Join(root, "old-socket")
				updateHoldCheck(t, os.Rename(endpoint, renamed))
				updateHoldCheck(t, os.Mkdir(endpoint, 0o700))
				updateHoldCheck(t, os.Link(filepath.Join(renamed, updatePGSocketName), leaf))
			case "ended_before":
				server.Identity += "0"
				ctx = &updateHealthEndingContext{Context: ctx}
			case "ended_after":
				ctx = &updateHealthEndingContext{Context: ctx, allowed: 1}
			}
			if got := checkUpdateHealthProcesses(ctx, server, worker, pg, inc, held, endpoint, data); got != row.want {
				t.Fatalf("kernel check returned %v, want %v", got, row.want)
			}
		})
	}
}

func updateHealthTestInput(t *testing.T) updateHealthInput {
	t.Helper()
	root := updateHealthTestRoot(t)
	endpoint := filepath.Join(root, "private-socket")
	updateHoldCheck(t, os.Mkdir(endpoint, 0o700))
	listenUpdateHealthTestSocket(t, filepath.Join(endpoint, ".s.PGSQL.5432"))
	socket, err := openUpdatePGDir(unix.AT_FDCWD, endpoint)
	updateHoldCheck(t, err)
	t.Cleanup(func() { updateHoldCheck(t, socket.Close()) })
	id, ok := updatePGSocket(socket)
	if !ok {
		t.Fatal("builder fixture socket is not usable")
	}
	boot, err := serviceBootID()
	updateHoldCheck(t, err)
	parent := os.Getpid()
	birth, alive, err := processIdentity(parent)
	updateHoldCheck(t, err)
	if !alive {
		t.Fatal("builder fixture parent is gone")
	}
	namespace, err := os.Readlink("/proc/self/ns/pid")
	updateHoldCheck(t, err)
	return updateHealthInput{
		start: updatePGStart{password: "bootstrap-fixture", intent: updatePermitIntent{
			Scope: updatePermitScope{Installation: "installation", Operation: "op_health", Generation: 18, Candidate: "copied-data"},
			Role:  updatePGPermitRole(false), Program: "bin/postgres", ProgramDigest: strings.Repeat("b", 64),
			Endpoint: "stale-socket", Boot: boot, Namespace: namespace, Attempt: "attempt_aaaaaaaaaaaaaaaa",
			Number: 1, ParentPID: parent, ParentIdentity: birth,
		}},
		postmaster:  updateLaunchedProcess{PID: 570, Identity: "launch-fixture"},
		incarnation: updatePGIncarnation{PID: 570, Birth: "birth-fixture", Started: 1790000123000111, Socket: id},
		socket:      socket, root: root, endpoint: endpoint, password: "proof-fixture",
		expiry:  updateHealthTestMoment().Add(10 * time.Minute),
		server:  updateHealthProgram{path: "bin/server", digest: strings.Repeat("c", 64)},
		worker:  updateHealthProgram{path: "bin/worker", digest: strings.Repeat("d", 64)},
		account: "default-fixture", schemas: update.Schemas{Core: 70, Sync: 30},
	}
}

func updateHealthTestMoment() time.Time { return time.Unix(1790000123, 0).UTC() }

func updateHealthTestLimits() updateHealthLimits {
	return updateHealthLimits{delivery: time.Second, hold: 2 * time.Second, exchange: 50 * time.Millisecond}
}

func updateHealthTestEntropy() *bytes.Reader {
	return bytes.NewReader(append(bytes.Repeat([]byte{3}, 32), bytes.Repeat([]byte{4}, 32)...))
}

func updateHealthTestFDCount(t *testing.T) int {
	t.Helper()
	entries, err := os.ReadDir("/proc/self/fd")
	updateHoldCheck(t, err)
	return len(entries)
}

func TestBuildUpdateHealthExpiry(t *testing.T) {
	input := updateHealthTestInput(t)
	limits, moment := updateHealthTestLimits(), updateHealthTestMoment()
	for _, row := range []struct {
		name           string
		moment, expiry time.Time
		accepted       bool
	}{
		{"equal", moment, moment.Add(limits.hold), true},
		{"early", moment, moment.Add(limits.hold - time.Microsecond), false},
		{"truncated", moment.Add(300 * time.Nanosecond), moment.Add(limits.hold + 500*time.Nanosecond), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			input.expiry = row.expiry
			random := updateHealthTestEntropy()
			before := updateHealthTestFDCount(t)
			proof, err := buildUpdateHealth(input, row.moment, limits, random, nil)
			if proof != nil {
				defer proof.closeUpdateHealth()
			}
			if row.accepted {
				if err != nil || proof == nil || random.Len() != 0 {
					t.Fatalf("exact expiry refused: %v", err)
				}
				return
			}
			if err != errUpdateHealth || proof != nil || random.Len() != 64 || updateHealthTestFDCount(t) != before {
				t.Fatal("early expiry did not refuse before entropy and descriptor acquisition")
			}
		})
	}
}

func TestPrepareUpdateHealthLimits(t *testing.T) {
	input := updateHealthTestInput(t)
	moment := updateHealthTestMoment()
	input.expiry = moment.Add(5 * time.Minute)
	proof, err := prepareUpdateHealth(input, moment)
	updateHoldCheck(t, err)
	t.Cleanup(proof.closeUpdateHealth)
	if !proof.delivery.Equal(moment.Add(3*time.Minute)) || !proof.hold.Equal(input.expiry) {
		t.Fatal("production health deadlines differ")
	}
}

func TestBuildUpdateHealthOrders(t *testing.T) {
	input := updateHealthTestInput(t)
	moment, limits := updateHealthTestMoment(), updateHealthTestLimits()
	proof, err := buildUpdateHealth(input, moment, limits, updateHealthTestEntropy(), nil)
	updateHoldCheck(t, err)
	t.Cleanup(proof.closeUpdateHealth)
	delivery, hold := moment.Add(time.Second), moment.Add(2*time.Second)
	if !proof.delivery.Equal(delivery) || !proof.hold.Equal(hold) {
		t.Fatal("result health deadlines differ")
	}
	if proof.server.intent.Attempt == proof.worker.intent.Attempt {
		t.Fatal("roles share the same attempt")
	}
	info, err := os.Stat(input.endpoint)
	updateHoldCheck(t, err)
	folder := info.Sys().(*syscall.Stat_t)
	for _, row := range []struct {
		name, program, digest string
		role                  *updateHealthRole
	}{
		{"server", "bin/server", input.server.digest, &proof.server},
		{"worker", "bin/worker", input.worker.digest, &proof.worker},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := row.role
			if r.intent.updateProofBinding(r.proof.candidate, r.proof.challenge) != r.grant.Binding {
				t.Fatal("launch proof binding differs from the judge's binding")
			}
			if r.intent.Role != row.name || r.intent.Program != row.program || r.intent.ProgramDigest != row.digest ||
				r.intent.Scope != input.start.intent.Scope || r.intent.Boot != input.start.intent.Boot || r.intent.Number != 0 ||
				r.intent.ParentPID != 0 || r.intent.ParentIdentity != "" || r.intent.Namespace != "" ||
				r.intent.Attempt == input.start.intent.Attempt {
				t.Fatal("wrong private launch intent")
			}
			intent := r.intent
			intent.ParentPID, intent.ParentIdentity, intent.Namespace = input.start.intent.ParentPID, input.start.intent.ParentIdentity, input.start.intent.Namespace
			raw, err := json.Marshal(intent)
			updateHoldCheck(t, err)
			if classifyUpdatePermit(input.start.intent.Scope, intent.Attempt, [3][]byte{raw}).State != updatePermitIntentOnly {
				t.Fatal("intent is not admissible to the permit reader")
			}
			if intent.Endpoint != "private-socket" {
				t.Fatal("permit did not name the relative socket folder")
			}
			if !slices.Equal(r.argv, []string{filepath.Join(input.root, row.program), "--localcell-update-probe"}) {
				t.Fatal("launch argv did not name the selected program and its one order argument")
			}
			if len(r.env) != 3 || !slices.Equal(r.env[:2], []string{"LC_ALL=C", "LANG=C"}) {
				t.Fatal("launch did not use the private environment")
			}
			value, ok := strings.CutPrefix(r.env[2], "WITSELF_LOCALCELL_UPDATE_ORDER=")
			if !ok {
				t.Fatal("launch order is missing")
			}
			var order struct {
				Version    int                     `json:"version"`
				Binding    probe.Binding           `json:"binding"`
				Deadline   time.Time               `json:"deadline"`
				Hold       time.Time               `json:"hold_deadline"`
				Connection probe.ProgramConnection `json:"connection"`
			}
			if json.Unmarshal([]byte(value), &order) != nil {
				t.Fatal("launch order cannot be decoded")
			}
			if order.Version != 1 || order.Binding != r.grant.Binding || !order.Deadline.Equal(delivery) ||
				!order.Hold.Equal(hold) || !r.grant.Expires.Equal(delivery) {
				t.Fatal("order and grant disagree with the shared deadlines or binding")
			}
			c := order.Connection
			if c.Directory != input.endpoint || c.Device != uint64(folder.Dev) || c.Inode != folder.Ino || c.Socket != ".s.PGSQL.5432" ||
				!bytes.Equal(c.Password, []byte("proof-fixture")) || c.PostmasterPID != 570 || c.PostmasterCreation != "birth-fixture" ||
				c.PostmasterStart != 1790000123000111 {
				t.Fatal("order did not encode the held folder and live postmaster connection")
			}
			judgeGrant, ok := proof.judge.Grant(row.name)
			if !ok || !judgeGrant.Expires.Equal(delivery) {
				t.Fatal("judge delivery deadline differs")
			}
		})
	}

	t.Run("judge_answers", func(t *testing.T) {
		for i, role := range []*updateHealthRole{&proof.server, &proof.worker} {
			// The proof values come from the fixture, independently of the order.
			binding := role.grant.Binding
			marker := probe.Marker(updateSQLMarker(input.start.intent.Scope))
			binding.Candidate = probe.Candidate{Identity: "copied-data", Database: "witself", Role: "witself_update_proof",
				DefaultAccount: "default-fixture", Marker: marker}
			answer := probe.Answer{Version: probe.Version, Binding: binding, Process: binding.Process,
				Proof: probe.Proof{Candidate: "copied-data", Marker: marker, Database: "witself", Role: "witself_update_proof", SessionRole: "witself_update_proof",
					Peer:            probe.Peer{Network: "unix", Address: probe.AddressFingerprint("../../postgres/socket/.s.PGSQL.5432")},
					PostmasterStart: 1790000123000111, DefaultAccount: "default-fixture", Core: 70, Sync: 30, ReadOnly: true, BackendPID: int64(100 + i)}}
			if reason := proof.judge.AcceptAnswer(role.intent.Role, answer, moment); reason != probe.LiveOK {
				t.Fatalf("judge refused independent answer for %s: %d", role.intent.Role, reason)
			}
		}
		if status := proof.judge.Status(hold.Add(-time.Nanosecond)); status.Reason != probe.LivePending {
			t.Fatalf("judge ended before the hold deadline: %d", status.Reason)
		}
		if status := proof.judge.Status(hold); status.Reason != probe.LiveHoldExpired {
			t.Fatalf("judge did not end at the hold deadline: %d", status.Reason)
		}
	})
}

func TestBuildUpdateHealthCuts(t *testing.T) {
	input := updateHealthTestInput(t)
	moment, limits := updateHealthTestMoment(), updateHealthTestLimits()
	for _, step := range []string{"judge", "server_line", "server_order", "worker_line"} {
		t.Run(step, func(t *testing.T) {
			before := updateHealthTestFDCount(t)
			var reached bool
			proof, err := buildUpdateHealth(input, moment, limits, updateHealthTestEntropy(), func(at string) bool {
				reached = at == step
				return reached
			})
			if proof != nil {
				defer proof.closeUpdateHealth()
			}
			if !reached || err != errUpdateHealth || proof != nil {
				t.Fatal("builder did not refuse at the requested cut")
			}
			if after := updateHealthTestFDCount(t); after != before {
				t.Fatalf("descriptor count changed across cut: %d -> %d", before, after)
			}
		})
	}
}

func TestBuildUpdateHealthEntropy(t *testing.T) {
	input := updateHealthTestInput(t)
	for _, row := range []struct {
		name string
		raw  []byte
	}{
		{"short", bytes.Repeat([]byte{1}, 63)},
		{"equal_challenges", bytes.Repeat([]byte{1}, 64)},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := updateHealthTestFDCount(t)
			proof, err := buildUpdateHealth(input, updateHealthTestMoment(), updateHealthTestLimits(), bytes.NewReader(row.raw), nil)
			if proof != nil {
				defer proof.closeUpdateHealth()
			}
			if err != errUpdateHealth || proof != nil || updateHealthTestFDCount(t) != before {
				t.Fatal("invalid challenge entropy did not refuse without a line")
			}
		})
	}
}

func TestBuildUpdateHealthCloseAfterTransfer(t *testing.T) {
	input := updateHealthTestInput(t)
	before := updateHealthTestFDCount(t)
	proof, err := buildUpdateHealth(input, updateHealthTestMoment(), updateHealthTestLimits(), updateHealthTestEntropy(), nil)
	updateHoldCheck(t, err)
	updateHoldCheck(t, proof.server.proof.file.Close())
	proof.closeUpdateHealth()
	if after := updateHealthTestFDCount(t); after != before {
		t.Fatalf("descriptor count changed after transfer and close: %d -> %d", before, after)
	}
}
