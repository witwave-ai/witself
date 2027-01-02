package localcell

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/localcell/update"
	"github.com/witwave-ai/witself/internal/localcell/update/port"
	"github.com/witwave-ai/witself/internal/localcell/update/probe"
	"github.com/witwave-ai/witself/internal/store"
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

func TestUpdateHealthBindingFromSettledRecord(t *testing.T) {
	for _, row := range []struct {
		name                string
		head, extra         int
		event, torn, change bool
	}{
		{name: "complete_health", head: 16},
		{name: "before_health", head: 15},
		{name: "orphan_health", head: 15, extra: 16},
		{name: "proposed_health", head: 15, extra: 16, event: true},
		{name: "past_health", head: 17},
		{name: "orphan_commit", head: 16, extra: 17},
		{name: "proposed_commit", head: 16, extra: 17, event: true},
		{name: "foreign_torn_tail", head: 16, torn: true},
		{name: "changed_live_byte", head: 16, change: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateEvidenceFixture(t, false)
			f.appendThrough(t, row.head)
			before, err := f.observe(t)
			updateHoldCheck(t, err)
			if row.extra != 0 {
				event := f.events[row.extra-1]
				f.seed(t, event, progressTestLine(event), row.event)
			}
			if row.torn {
				prefix := updateLogContents(t, f.cell.path(repairLog))
				repairSeed(t, f.cell, prefix+`{"operation":"foreign"`)
			}
			if row.change {
				path := f.path("proof", 16)
				var proof updateProgressProof
				_, err := readUpdateProgressRecord(t.Context(), path, &proof)
				updateHoldCheck(t, err)
				proof.Body = bytes.Replace(proof.Body, []byte(`"AP8B"`), []byte(`"AP8C"`), 1)
				if _, ok := update.DecodeProgressEvidence(16, proof.Kind, proof.Body); !ok {
					t.Fatal("changed live byte made the body invalid before envelope verification")
				}
				updateHoldCheck(t, os.WriteFile(path, updateEvidenceTestJSON(t, proof), 0o600))
			}
			got, err := f.readUpdateHealthBinding(t.Context(), f.preparation, f.plan, f.events[0].subject)
			if row.name == "complete_health" {
				updateHoldCheck(t, err)
				if !got.ValidHealth() || got != f.referenceBinding(before.progress.entries[15]) {
					t.Fatal("binding differs from the complete event read from disk")
				}
			} else if err == nil || got != (update.Binding{}) {
				t.Fatal("binding accepted a prefix or proof outside the settled event 16")
			}
		})
	}
}

func TestUpdateHealthProgressRequiresLiveEvidence(t *testing.T) {
	_, _, _, sql := updateSQLStoreFixture(t)
	input := updateHealthTestInput(t)
	moment := updateHealthTestMoment()
	proof, err := buildUpdateHealth(input, moment, updateHealthTestLimits(), updateHealthTestEntropy(), nil)
	updateHoldCheck(t, err)
	t.Cleanup(proof.closeUpdateHealth)
	for i, grant := range [...]probe.Grant{proof.server.grant, proof.worker.grant} {
		binding := grant.Binding
		candidate := binding.Candidate
		answer := probe.Answer{Version: probe.Version, Binding: binding, Process: binding.Process,
			Proof: probe.Proof{Candidate: candidate.Identity, Marker: candidate.Marker, Database: candidate.Database,
				Role: candidate.Role, SessionRole: candidate.Role, DefaultAccount: candidate.DefaultAccount,
				Peer: probe.Peer{Network: "unix", Address: probe.AddressFingerprint(updatePGSocketRelative + "/" + updatePGSocketName)},
				Core: input.schemas.Core, Sync: input.schemas.Sync, PostmasterStart: input.incarnation.Started,
				BackendPID: int64(100 + i), ReadOnly: true}}
		if proof.judge.AcceptAnswer(binding.Process.Role, answer, moment) != probe.LiveOK {
			t.Fatal("fixture answer was refused")
		}
	}
	live := proof.judge.Evidence().Bytes()
	raw, err := sql.Bytes()
	updateHoldCheck(t, err)
	kind, body, err := updateHealthProgress(sql, live)
	updateHoldCheck(t, err)
	decoded, ok := update.DecodeProgressEvidence(16, kind, body)
	if !ok || decoded.Health == nil || !bytes.Equal(decoded.Health.Live, live) || decoded.Health.SQLTarget != update.Digest(raw) {
		t.Fatal("builder changed the SQL digest or live evidence bytes")
	}
	invalid := bytes.Replace(live, []byte(`"installation"`), []byte(`"foreign_name"`), 1)
	kind, body, err = update.HealthProgress(update.Digest(raw), invalid)
	updateHoldCheck(t, err)
	if _, ok := update.DecodeProgressEvidence(16, kind, body); !ok || bytes.Equal(live, invalid) {
		t.Fatal("fixture does not distinguish outer body form from inner live evidence")
	}
	if kind, body, err = updateHealthProgress(sql, invalid); err == nil || kind != "" || body != nil {
		t.Fatal("builder accepted invalid live evidence in a valid health body")
	}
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

func TestUpdateSwitchRoundMapping(t *testing.T) {
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	updateHoldCheck(t, err)
	handle := os.NewFile(uintptr(fd), "switch test process")
	t.Cleanup(func() { updateHoldCheck(t, handle.Close()) })
	processes := [3]*os.File{handle, handle, handle}
	binding := update.Binding{
		Installation: "installation", Operation: "op_switch", Generation: 18, CandidateData: "copied-data",
		Intent: "intent", HealthLink: "event-16", HealthRevision: 16, HealthProof: "health-proof",
	}
	commitment := update.BindingCommitment(binding)
	for _, moment := range []struct {
		name string
		kind update.SwitchMoment
	}{
		{"intent", update.SwitchIntent}, {"commit", update.SwitchCommit}, {"zero", 0}, {"unknown", 255},
	} {
		t.Run(moment.name, func(t *testing.T) {
			for _, row := range []struct {
				name           string
				published      port.Published
				intent, commit port.Direction
			}{
				{"replaced", port.Published{Replaced: true}, port.Direction{Commit: true}, port.Direction{Forward: true}},
				{"not_replaced", port.Published{NotReplaced: true}, port.Direction{GiveUp: true}, port.Direction{Hold: true}},
				{"both", port.Published{Replaced: true, NotReplaced: true}, port.Direction{}, port.Direction{}},
				{"neither", port.Published{}, port.Direction{}, port.Direction{}},
			} {
				t.Run(row.name, func(t *testing.T) {
					gate, _, _ := newCommandSwitchTestGate(t.Context(), t, binding, processes, defaultCommandSwitchTestLimits(), func(context.Context) error { return nil })
					round := newUpdateSwitchRound(gate, nil)
					var want port.Direction
					switch moment.kind {
					case update.SwitchIntent:
						want = row.intent
						requireCommandSwitchRoundProof(t, round.Proof(moment.kind), commitment, moment.kind)
					case update.SwitchCommit:
						want = row.commit
						updateHealthNativeRound(t, gate, binding, probe.BeforeIntent, update.SwitchIntent, probe.SwitchCommit)
						requireCommandSwitchRoundProof(t, round.Proof(moment.kind), commitment, moment.kind)
					default:
						proof := round.Proof(moment.kind)
						for _, valid := range []update.SwitchMoment{update.SwitchIntent, update.SwitchCommit} {
							if full, final := proof.SwitchChecks(commitment, valid); full != nil || final != nil {
								t.Fatal("unknown moment produced a usable switch proof")
							}
						}
					}
					if got := round.Resolve(moment.kind, row.published); got != want {
						t.Fatalf("resolved switch direction = %+v, want %+v", got, want)
					}
					if moment.kind != update.SwitchIntent && moment.kind != update.SwitchCommit &&
						round.Abandon() != (port.Direction{GiveUp: true}) {
						t.Fatal("unknown moment consumed the live gate")
					}
				})
			}
		})
	}
}

func requireCommandSwitchRoundProof(t *testing.T, proof update.SwitchProof, binding string, moment update.SwitchMoment) {
	t.Helper()
	full, final := proof.SwitchChecks(binding, moment)
	if full == nil || final == nil || full() != nil || final() != nil {
		t.Fatal("mapped switch proof did not complete its round and final check")
	}
}

func TestCommandSwitchSettlesBeforeHealth(t *testing.T) {
	f := newUpdateProgressFixture(t)
	for _, event := range f.events[:12] {
		updateHoldCheck(t, f.append(t, event, progressTestLine(event)))
	}
	scope := updateCommandScope{store: &f.updateStore, ctx: t.Context()}
	err := scope.proveCommandCandidate(t.Context(), port.Programs{}, func(port.Round) error {
		t.Fatal("proof called back without a candidate")
		return nil
	})
	if err != errUpdateStoreRecord {
		t.Fatalf("proof stopped before checking for the candidate's launch permits: %v", err)
	}
	if log := updateLogObserve(t, f.cell); len(log.lines) != 12 || log.tornTail {
		t.Fatal("refusing the missing candidate changed the twelve complete events")
	}
}

func TestCommandSwitchReleaseContext(t *testing.T) {
	fd, err := unix.PidfdOpen(os.Getpid(), 0)
	updateHoldCheck(t, err)
	handle := os.NewFile(uintptr(fd), "switch release process")
	t.Cleanup(func() { updateHoldCheck(t, handle.Close()) })
	binding := update.Binding{
		Installation: "installation", Operation: "op_switch", Generation: 18, CandidateData: "copied-data",
		Intent: "intent", HealthLink: "event-16", HealthRevision: 16, HealthProof: "health-proof",
	}
	gate, _, _ := newCommandSwitchTestGate(t.Context(), t, binding, [3]*os.File{handle, handle, handle},
		defaultCommandSwitchTestLimits(), func(context.Context) error { return nil })
	type markKey struct{}
	deadline := time.Now().Add(time.Minute)
	release, cancel := context.WithDeadline(context.WithValue(t.Context(), markKey{}, "settlement"), deadline)
	defer cancel()
	called := 0
	refused := errors.New("fixture did not prove durable release permission")
	round := newUpdateSwitchRound(gate, func(ctx context.Context) error {
		called++
		end, ok := ctx.Deadline()
		if ctx.Value(markKey{}) != "settlement" || !ok || !end.Equal(deadline) || ctx.Done() != release.Done() {
			t.Error("permission did not receive the release context's mark and end")
		}
		return refused
	})
	scope := updateCommandScope{}
	err = scope.completeCommandSwitchRound(round, binding, updateTxnSubject{}, func(scoped port.Round) error {
		if scoped.Abandon() != (port.Direction{GiveUp: true}) {
			t.Fatal("release fixture could not surrender the gate")
		}
		return scoped.Release(release)
	})
	if called != 1 || err != refused {
		t.Fatalf("release asked for permission %d times, want one with its refusal, got %v", called, err)
	}
}

// newCommandSwitchTestGate gives each program a real line and lends the caller's process handles.
func newCommandSwitchTestGate(ctx context.Context, t *testing.T, binding update.Binding, processes [3]*os.File,
	limits updateHealthLimits, checkProcesses func(context.Context) error,
) (*probe.SwitchGate, [2]<-chan bool, func()) {
	t.Helper()
	now := time.Now()
	peer := probe.Peer{Network: "unix", Address: "/candidate/socket"}
	role := probe.LiveRole{Image: "program", Instance: "server-instance", Attempt: "attempt_abcdefghijklmnop",
		Peer: probe.Peer{Network: peer.Network, Address: probe.AddressFingerprint(peer.Address)}}
	plan := probe.LivePlan{
		Installation: binding.Installation, Operation: binding.Operation, Generation: binding.Generation,
		Candidate: probe.Candidate{Identity: binding.CandidateData, Database: "private_db", Role: "proof_reader",
			DefaultAccount: "default-fixture", Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ"},
		Core: 18, Sync: 9, PostmasterStart: 1730000000000000, Server: role, Worker: role,
		DeliveryDeadline: now.Add(limits.delivery), HoldDeadline: now.Add(limits.hold), SampleLimit: limits.exchange,
	}
	plan.Worker.Instance, plan.Worker.Attempt = "worker-instance", "attempt_bcdefghijklmnopq"
	ctx, cancel := context.WithDeadline(ctx, plan.HoldDeadline)
	t.Cleanup(cancel)
	judge, reason := probe.NewLiveJudge(plan, updateHealthTestEntropy())
	if reason != probe.LiveOK {
		t.Fatalf("switch fixture launch plan refused: %v", reason)
	}
	var lines [2]*probe.UpdateLink
	var released [2]<-chan bool
	for i, name := range [...]string{probe.ServerRole, probe.WorkerRole} {
		grant, _ := judge.Grant(name)
		line, file, err := probe.NewLink()
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, line.Close()) })
		program, err := probe.OpenProgramLink(file, grant.Binding)
		updateHoldCheck(t, err)
		t.Cleanup(func() { updateHoldCheck(t, program.Close()) })
		channel := program.Channel()
		updateHoldCheck(t, line.SendGrant(ctx, grant, func(_, _ uint64) bool { return true }))
		_, err = channel.TakeGrant(ctx)
		updateHoldCheck(t, err)
		proof := probe.Proof{Candidate: plan.Candidate.Identity, Marker: plan.Candidate.Marker, Peer: peer,
			Database: plan.Candidate.Database, Role: plan.Candidate.Role, SessionRole: plan.Candidate.Role, ReadOnly: true,
			BackendPID: 123 + int64(i), PostmasterStart: plan.PostmasterStart, Core: plan.Core, Sync: plan.Sync,
			DefaultAccount: plan.Candidate.DefaultAccount}
		answer := probe.Answer{Version: probe.Version, Binding: grant.Binding, Process: grant.Binding.Process, Proof: proof}
		updateHoldCheck(t, channel.SendAnswer(ctx, answer))
		accepted, err := line.ReceiveAnswer(ctx)
		updateHoldCheck(t, err)
		if reason := judge.AcceptAnswer(name, accepted, time.Now()); reason != probe.LiveOK {
			t.Fatalf("switch fixture answer refused: %v", reason)
		}
		finished := make(chan bool, 1)
		go func() { finished <- answerCommandSwitchRequests(ctx, channel, answer) }()
		lines[i], released[i] = line, finished
	}
	gate, err := probe.NewSwitchGate(ctx, judge, binding, lines[0], lines[1], processes, checkProcesses)
	updateHoldCheck(t, err)
	return gate, released, func() {
		for _, line := range lines {
			_ = line.Close()
		}
	}
}

func defaultCommandSwitchTestLimits() updateHealthLimits {
	return updateHealthLimits{delivery: 4 * time.Second, hold: 10 * time.Second, exchange: time.Second}
}

func answerCommandSwitchRequests(ctx context.Context, channel probe.Channel, answer probe.Answer) bool {
	proof := answer.Proof
	for sequence := uint64(1); ; sequence++ {
		request, err := channel.NextRequest(ctx)
		if err != nil || request.Kind != probe.RequestSample {
			return err == nil && request.Kind == probe.RequestRelease
		}
		sample := probe.Sample{Version: answer.Version, Binding: answer.Binding, Round: request.Round, Sequence: sequence,
			BackendPID: proof.BackendPID, PostmasterStart: proof.PostmasterStart, Marker: proof.Marker, Database: proof.Database,
			Role: proof.Role, SessionRole: proof.SessionRole, ReadOnly: proof.ReadOnly}
		if channel.SendSample(ctx, sample) != nil {
			return false
		}
	}
}

type updateHealthNativePrograms struct {
	programs [2]updateHealthProgram
	images   [2][]byte
}

func buildUpdateHealthNativePrograms(t *testing.T) updateHealthNativePrograms {
	t.Helper()
	if os.Getenv("WITSELF_LOCALCELL_PGBIN") == "" {
		t.Skip("NOT RUN: no owner-selected PostgreSQL distribution")
	}
	out := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "build", "-p=2", "-o", out+string(os.PathSeparator),
		"./cmd/witself-server", "./cmd/witself-worker")
	cmd.Dir = "../.."
	if cmd.Run() != nil {
		t.Fatal("could not build the two real proving programs")
	}
	var programs updateHealthNativePrograms
	for i, name := range [...]string{"witself-server", "witself-worker"} {
		image, err := os.ReadFile(filepath.Join(out, name))
		updateHoldCheck(t, err)
		programs.images[i] = image
		programs.programs[i] = updateHealthProgram{path: name, digest: update.Digest(image)}
	}
	return programs
}

type updateHealthNativeFixture struct {
	updatePGNativeFixture
	updateProgressFixture
	input updateHealthRunInput
}

func newUpdateHealthNativeFixture(t *testing.T, programs updateHealthNativePrograms, head int, needsLogin bool) updateHealthNativeFixture {
	t.Helper()
	schemas := update.Schemas{Core: store.SchemaVersion(), Sync: store.SyncSchemaVersion()}
	pg := newUpdatePGNativeFixture(t, []updatePGRole{updatePGBootstrap, updatePGMigrator, updatePGProof}, schemas)
	for i, program := range programs.programs {
		updateHoldCheck(t, os.WriteFile(pg.store.cell.path(program.path), programs.images[i], 0o700))
	}
	scope := pg.start.intent.Scope
	dir := pg.store.cell.path("journal", "updates", scope.Operation)
	prep, plan, err := pg.store.readUpdatePreparationSet(pg.ctx, dir)
	updateHoldCheck(t, err)
	progress := updateProgressFixture{updateStore: pg.store, open: journalUpdateTestOpen(scope.Operation), dir: dir,
		events: updateTxnFixture(updateTxnEventLimit).progress.entries, preparation: prep}
	subject := updateTxnSubject{plan.IntentID, updateTxnKey{scope.Installation, scope.Operation, scope.Generation}, prep.updateTxnOwner()}
	for i := range progress.events {
		progress.events[i].subject = subject
		progress.events[i].proof = ""
	}
	updateHoldCheck(t, os.WriteFile(pg.store.cell.path("journal", "maintenance.json"), updateMaintenanceBytes(prep.Fence), 0o600))
	prefix := progress.open
	for _, event := range progress.events[:11] {
		line := progressTestLine(event)
		progress.seed(t, event, line, true)
		prefix += line
	}
	f := updateHealthNativeFixture{updatePGNativeFixture: pg, updateProgressFixture: progress}
	login := updateMigrationProofLogin{password: "unused-early-health-fixture", expires: time.Now().Add(time.Minute)}
	if needsLogin {
		setupUpdateProofNativeSchema(t, pg)
		login.expires = time.Now().UTC().Add(updateMigrationProofLoginLifetime).Truncate(time.Microsecond)
		login.password, err = pg.store.createUpdateProofRole(pg.ctx, pg.start, pg.process, pg.inc, login.expires)
		updateHoldCheck(t, err)
	}
	if head == 12 {
		migrator := f.seedDepartedPermit(t, probe.MigratorRole, programs.programs[0])
		event := progress.events[11]
		kind, body, err := update.MigratedProgress(pg.process.Attempt, migrator, []byte("fixture migration answer"))
		updateHoldCheck(t, err)
		proof := progressTestProof(event)
		proof.Kind, proof.Body = kind, body
		line := progressTestLine(event)
		progress.seedProof(t, event, line, true, proof)
		prefix += line
	}
	repairSeed(t, pg.store.cell, prefix)
	seen := settleMigrationAttemptFixture(t, progress, subject)
	if seen.progress.head.revision != uint64(head) || seen.progress.tail != updateTxnCleanTail {
		t.Fatal("fixture did not settle the requested head on its native preparation")
	}
	f.input = updateHealthRunInput{prep: prep, plan: plan, subject: subject, progress: seen,
		start: pg.start, postmaster: pg.process, incarnation: pg.inc, login: login,
		server: programs.programs[0], worker: programs.programs[1]}
	return f
}

func (f updateHealthNativeFixture) seedDepartedPermit(t *testing.T, role string, program updateHealthProgram) string {
	t.Helper()
	intent := f.process.intent
	intent.Role, intent.Number = role, 0
	intent.Program, intent.ProgramDigest = program.path, program.digest
	// There is at most one seeded record per role.
	intent.Attempt = "attempt_bbbbbbbbbbbbbbbb"
	if role == probe.ServerRole {
		intent.Attempt = "attempt_cccccccccccccccc"
	}
	cmd := exec.CommandContext(f.ctx, "/bin/sleep", "10")
	cmd.Env = []string{}
	updateHoldCheck(t, cmd.Start())
	birth, alive, err := processIdentity(cmd.Process.Pid)
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	if err != nil || !alive {
		t.Fatal("fixture could not measure the departed launcher")
	}
	intent.ParentPID, intent.ParentIdentity = cmd.Process.Pid, birth
	updateHoldCheck(t, f.store.beginUpdatePermit(f.ctx, intent))
	body := updateEvidenceTestJSON(t, intent)
	binding, err := f.store.writeUpdatePermit(f.ctx, intent, updatePermitBinding{
		Intent: update.Digest(body), PID: cmd.Process.Pid, Identity: birth,
	})
	updateHoldCheck(t, err)
	_, err = f.store.writeUpdatePermit(f.ctx, intent, updatePermitPermission{Binding: binding})
	updateHoldCheck(t, err)
	return intent.Attempt
}

func (f updateHealthNativeFixture) permitFor(t *testing.T, role string) updatePermitObservation {
	t.Helper()
	permits, err := readUpdatePermits(f.ctx, f.store.scope.Root, f.start.intent.Scope)
	updateHoldCheck(t, err)
	found := updatePermitObservation{State: updatePermitNone}
	for _, p := range permits {
		if p.Intent.Role == role {
			if found.State != updatePermitNone {
				t.Fatal("more than one launch record for a role")
			}
			found = p
		}
	}
	return found
}

func (f updateHealthNativeFixture) assertHead(t *testing.T, want int) {
	t.Helper()
	log := updateLogObserve(t, f.cell)
	if len(log.lines) != want || log.tornTail {
		t.Fatalf("journal has %d complete lines, torn %t, want %d complete lines", len(log.lines), log.tornTail, want)
	}
}

func (f updateHealthNativeFixture) assertNoSQL(t *testing.T) {
	t.Helper()
	for _, path := range [...]string{filepath.Join(f.dir, updateSQLTargetName), f.path("proof", 16)} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("failed exchange left a SQL record or body 16")
		}
	}
}

func updateHealthNativeLimits() updateHealthLimits {
	return updateHealthLimits{delivery: 8 * time.Second, hold: 12 * time.Second, exchange: 2 * time.Second}
}

func updateHealthAssertFDs(ctx context.Context, t *testing.T, want int) {
	t.Helper()
	// A launched child has a separate Go waiter that may still be reaping it.
	for {
		if got := updateHealthTestFDCount(t); got <= want {
			if got < want {
				t.Fatalf("health call closed a borrowed descriptor: got %d, want %d", got, want)
			}
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("health call leaked descriptors: got %d, want %d", updateHealthTestFDCount(t), want)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func updateHealthAwait(ctx context.Context, t *testing.T, limit time.Duration) {
	t.Helper()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal("fixture ended while waiting for a private health deadline")
	}
}

func updateHealthNativeRound(t *testing.T, gate *probe.SwitchGate, binding update.Binding, moment probe.LiveMoment,
	publication update.SwitchMoment, want probe.SwitchNext,
) {
	t.Helper()
	full, final := gate.SwitchProof(moment).SwitchChecks(update.BindingCommitment(binding), publication)
	if full == nil || final == nil || full() != nil || final() != nil {
		t.Fatal("live switch round or its last check refused")
	}
	if gate.Resolve(moment, probe.SwitchReplaced) != want {
		t.Fatal("switch did not resolve the completed round")
	}
}

func (f updateHealthNativeFixture) assertEvidence(t *testing.T, server, worker updateLaunchedProcess) {
	t.Helper()
	seen, err := f.observe(t)
	updateHoldCheck(t, err)
	programs := seen.evidence[13].Programs
	health := seen.evidence[15].Health
	if programs == nil || health == nil || programs.Server != server.Attempt || programs.Worker != worker.Attempt {
		t.Fatal("completed events did not name both launched attempts")
	}
	sql, err := os.ReadFile(filepath.Join(f.dir, updateSQLTargetName))
	updateHoldCheck(t, err)
	if update.Digest(sql) != health.SQLTarget {
		t.Fatal("event 16 does not digest the exact durable SQL record")
	}
	var live struct {
		Roles [2]struct {
			Role       string `json:"role"`
			Attempt    string `json:"attempt"`
			BackendPID int    `json:"backend_pid"`
		} `json:"roles"`
	}
	updateHoldCheck(t, json.Unmarshal(health.Live, &live))
	if live.Roles[0].BackendPID == live.Roles[1].BackendPID {
		t.Fatal("health evidence did not record two different sessions")
	}
	for i, role := range live.Roles {
		launch := [...]updateLaunchedProcess{server, worker}[i]
		wantRole := [...]string{probe.ServerRole, probe.WorkerRole}[i]
		record := f.permitFor(t, wantRole)
		if role.Role != wantRole || role.Attempt != launch.Attempt || record.State != updatePermitPermitted ||
			record.Intent.Attempt != launch.Attempt || !checkUpdatePGBackend(role.BackendPID, f.process.PID) {
			t.Fatal("live role disagrees with its permit, launch or PostgreSQL backend")
		}
	}
	for _, index := range [...]int{13, 15} {
		var proof updateProgressProof
		_, err := readUpdateProgressRecord(f.ctx, f.path("proof", index), &proof)
		updateHoldCheck(t, err)
		if proof.Body != nil {
			t.Fatal("started event carried a body")
		}
	}
}

func (f updateHealthNativeFixture) assertPrivate(t *testing.T, err error, challenges ...string) {
	t.Helper()
	password := f.input.login.password
	needles := append(challenges, password, base64.StdEncoding.EncodeToString([]byte(password)))
	check := func(data []byte) {
		for _, needle := range needles {
			if needle != "" && bytes.Contains(data, []byte(needle)) {
				t.Fatal("health operation disclosed private material")
			}
		}
	}
	if err != nil {
		check([]byte(err.Error()))
	}
	check([]byte(updateLogContents(t, f.cell.path(repairLog))))
	updateHoldCheck(t, filepath.WalkDir(f.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && path == filepath.Dir(f.copyDir) {
			return filepath.SkipDir
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err == nil {
			check(data)
		}
		return err
	}))
}

func TestUpdateHealthNative(t *testing.T) {
	programs := buildUpdateHealthNativePrograms(t)
	t.Run("callback", func(t *testing.T) { testUpdateHealthNativeCallback(t, programs) })
	t.Run("command_round", func(t *testing.T) { testUpdateHealthCommandRound(t, programs) })
	t.Run("admission", func(t *testing.T) { testUpdateHealthNativeAdmission(t, programs) })
	t.Run("exchange", func(t *testing.T) { testUpdateHealthNativeExchange(t, programs) })
	t.Run("deadlines", func(t *testing.T) { testUpdateHealthNativeDeadlines(t, programs) })
	t.Run("cancel", func(t *testing.T) { testUpdateHealthNativeCancel(t, programs) })
}

func testUpdateHealthCommandRound(t *testing.T, programs updateHealthNativePrograms) {
	t.Helper()
	f := newUpdateHealthNativeFixture(t, programs, 12, true)
	input := f.input
	scope := updateCommandScope{ctx: f.ctx, store: &f.store, candidate: updateCommandCandidate{
		start: input.start, process: input.postmaster, incarnation: input.incarnation, login: input.login,
	}}
	local := port.Local{Recovery: port.Recovery{ReadPrefix: scope.readCommandPrefix}, ProveCandidate: scope.proveCommandCandidate}
	images := port.Programs{Server: port.Program{Path: input.server.path, Digest: input.server.digest},
		Worker: port.Program{Path: input.worker.path, Digest: input.worker.digest}}
	called := 0
	updateHoldCheck(t, local.ProveCandidate(f.ctx, images, func(round port.Round) error {
		called++
		if _, err := local.ReadPrefix(f.ctx); err != errUpdateCommandUnavailable {
			t.Fatal("the live round admitted another member of the same port")
		}
		log, err := f.store.cell.readUpdateLog(f.ctx)
		updateHoldCheck(t, err)
		seen, _, err := f.store.cell.settleUpdateProgress(f.ctx, f.store.hold, log, input.subject, &f.store)
		updateHoldCheck(t, err)
		health := seen.progress.entries[15]
		if seen.progress.head != health.link || health.link.revision != 16 {
			t.Fatal("the callback did not receive a settled event 16")
		}
		binding := update.Binding{Intent: input.plan.IntentID, Installation: input.subject.key.installation,
			Operation: input.prep.OperationID, Generation: uint64(input.prep.Initial.Counter), CandidateData: input.prep.Data,
			HealthLink: health.link.id, HealthRevision: health.link.revision, HealthProof: health.proof}
		if round.Binding != update.BindingCommitment(binding) {
			t.Fatal("command round binding does not commit to the settled record")
		}
		requireCommandSwitchRoundProof(t, round.Proof(update.SwitchIntent), round.Binding, update.SwitchIntent)
		if round.Resolve(update.SwitchIntent, port.Published{Replaced: true}) != (port.Direction{Commit: true}) {
			t.Fatal("the command round did not authorize commit after intent")
		}
		requireCommandSwitchRoundProof(t, round.Proof(update.SwitchCommit), round.Binding, update.SwitchCommit)
		if round.Resolve(update.SwitchCommit, port.Published{Replaced: true}) != (port.Direction{Forward: true}) {
			t.Fatal("the command round did not authorize forward after commit")
		}
		if err := round.Release(f.ctx); err != errUpdateProgress {
			t.Fatalf("release without complete event 17 = %v, want the progress refusal", err)
		}
		if seen.evidence[15].Health == nil {
			t.Fatal("settled event 16 did not name the proving sessions")
		}
		var live struct {
			Roles [2]struct {
				BackendPID int `json:"backend_pid"`
			} `json:"roles"`
		}
		updateHoldCheck(t, json.Unmarshal(seen.evidence[15].Health.Live, &live))
		for _, role := range live.Roles {
			if !checkUpdatePGBackend(role.BackendPID, f.process.PID) {
				t.Fatal("refused release did not leave the proving session live")
			}
		}
		return nil
	}))
	if called != 1 {
		t.Fatalf("command round callback called %d times, want once", called)
	}
	f.assertHead(t, 16)
}

func testUpdateHealthNativeCallback(t *testing.T, programs updateHealthNativePrograms) {
	t.Helper()
	for _, name := range []string{"release", "close_only", "callback_error"} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateHealthNativeFixture(t, programs, 12, true)
			limits := updateHealthNativeLimits()
			wantErr := error(nil)
			if name == "callback_error" {
				wantErr = errors.New("callback fixture")
			}
			wantCuts := []struct {
				name string
				head int
			}{
				{"after_13", 13}, {"before_server_launch", 13}, {"before_worker_launch", 13}, {"after_launches", 13},
				{"before_server_endpoint", 13}, {"before_worker_endpoint", 13}, {"after_14", 14}, {"after_15", 15},
				{"before_server_grant", 15}, {"before_server_send", 15}, {"before_worker_grant", 15}, {"before_worker_send", 15},
				{"before_sql", 15}, {"after_16", 16}, {"before_reread", 16},
			}
			var used bool
			var launches [2]updateLaunchedProcess
			var retained *probe.SwitchGate
			var binding update.Binding
			before := updateHealthTestFDCount(t)
			err := f.store.withUpdateHealth(f.ctx, f.input, limits,
				func(gate *probe.SwitchGate, record update.Binding, server, worker updateLaunchedProcess) error {
					if used {
						t.Fatal("callback called again")
					}
					used, launches, retained, binding = true, [2]updateLaunchedProcess{server, worker}, gate, record
					f.assertHead(t, 16)
					f.assertEvidence(t, server, worker)
					if wantErr != nil {
						return wantErr
					}
					updateHealthNativeRound(t, gate, record, probe.BeforeIntent, update.SwitchIntent, probe.SwitchCommit)
					updateHealthNativeRound(t, gate, record, probe.BeforeCommit, update.SwitchCommit, probe.SwitchForward)
					if name == "release" {
						return gate.Release(f.ctx, func(context.Context) error { return nil })
					}
					return nil
				}, func(cut string) {
					if len(wantCuts) == 0 || wantCuts[0].name != cut {
						t.Fatalf("unexpected cut %s", cut)
					}
					f.assertHead(t, wantCuts[0].head)
					wantCuts = wantCuts[1:]
				})
			if err != wantErr || !used || len(wantCuts) != 0 {
				t.Fatal("callback or complete cut sequence differed")
			}
			var waitErrors error
			for _, launch := range launches {
				err := launch.waitUpdateNaturalExit(f.ctx)
				waitErrors = errors.Join(waitErrors, err)
				if name == "release" {
					if err != nil {
						t.Fatal("released program did not exit successfully")
					}
				} else {
					var exit *exec.ExitError
					if err != errUpdateProcessNaturalExit || !errors.As(launch.completion.err, &exit) || exit.ExitCode() != 1 {
						t.Fatal("program did not exit 1 on line closure")
					}
				}
			}
			f.assertPrivate(t, errors.Join(err, waitErrors), launches[0].proofBinding.Challenge, launches[1].proofBinding.Challenge)
			if name == "callback_error" {
				full, _ := retained.SwitchProof(probe.BeforeIntent).SwitchChecks(update.BindingCommitment(binding), update.SwitchIntent)
				if full == nil || full() == nil {
					t.Fatal("retained gate proved a round after the callback")
				}
			}
			wait, cancel := context.WithTimeout(f.ctx, limits.exchange*2)
			defer cancel()
			updateHealthAssertFDs(wait, t, before)
			if retry := f.store.withUpdateHealth(f.ctx, f.input, limits, failUpdateHealthCallback(t), failUpdateHealthCut(t)); retry == nil {
				t.Fatal("completed health operation ran again")
			} else {
				f.assertPrivate(t, retry, launches[0].proofBinding.Challenge, launches[1].proofBinding.Challenge)
			}
		})
	}
	t.Run("changed_proof_before_reread", func(t *testing.T) {
		f := newUpdateHealthNativeFixture(t, programs, 12, true)
		limits := updateHealthNativeLimits()
		before := updateHealthTestFDCount(t)
		var changed bool
		err := f.store.withUpdateHealth(f.ctx, f.input, limits, failUpdateHealthCallback(t), func(cut string) {
			if cut != "before_reread" {
				return
			}
			path := f.path("proof", 16)
			var proof updateProgressProof
			_, err := readUpdateProgressRecord(f.ctx, path, &proof)
			updateHoldCheck(t, err)
			old, ok := update.DecodeProgressEvidence(16, proof.Kind, proof.Body)
			if !ok || old.Health == nil {
				t.Fatal("new event 16 did not have valid body bytes")
			}
			live := old.Health.Live
			member := []byte(`"challenge_sha256":"`)
			index := bytes.Index(live, member)
			if index < 0 {
				t.Fatal("live body did not have the expected challenge digest")
			}
			index += len(member)
			if live[index] == 'A' {
				live[index] = 'B'
			} else {
				live[index] = 'A'
			}
			if _, reason := probe.ReadLiveEvidence(live); reason != probe.LiveOK {
				t.Fatal("changed challenge digest made the live bytes invalid")
			}
			proof.Kind, proof.Body, err = update.HealthProgress(old.Health.SQLTarget, live)
			updateHoldCheck(t, err)
			updateHoldCheck(t, os.WriteFile(path, updateEvidenceTestJSON(t, proof), 0o600))
			changed = true
		})
		if !changed || err == nil {
			t.Fatal("health run accepted a changed proof on disk")
		}
		f.assertHead(t, 16)
		f.assertPrivate(t, err)
		wait, cancel := context.WithTimeout(f.ctx, limits.exchange*2)
		defer cancel()
		updateHealthAssertFDs(wait, t, before)
	})
}

func failUpdateHealthCallback(t *testing.T) func(*probe.SwitchGate, update.Binding, updateLaunchedProcess, updateLaunchedProcess) error {
	t.Helper()
	return func(*probe.SwitchGate, update.Binding, updateLaunchedProcess, updateLaunchedProcess) error {
		t.Fatal("unexpected health callback")
		return nil
	}
}

func failUpdateHealthCut(t *testing.T) func(string) {
	t.Helper()
	return func(cut string) { t.Fatalf("unexpected health cut %s", cut) }
}

func testUpdateHealthNativeAdmission(t *testing.T, programs updateHealthNativePrograms) {
	t.Helper()
	for _, row := range []struct {
		name string
		head int
	}{
		{"head_11", 11}, {"fresh_store", 12}, {"early_server_permit", 12},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateHealthNativeFixture(t, programs, row.head, false)
			writingStore := f.store
			switch row.name {
			case "fresh_store":
				var err error
				writingStore, err = newUpdateStore(f.ctx, f.cell, f.hold)
				updateHoldCheck(t, err)
				writingStore.installation = f.store.installation
				writingStore, err = writingStore.underUpdateColdSource(*f.store.cold)
				updateHoldCheck(t, err)
			case "early_server_permit":
				f.seedDepartedPermit(t, probe.ServerRole, f.input.server)
			}
			err := writingStore.withUpdateHealth(f.ctx, f.input, updateHealthNativeLimits(), failUpdateHealthCallback(t), failUpdateHealthCut(t))
			if err == nil {
				t.Fatal("unauthorized acquisition or prefix published event 13")
			}
			f.assertPrivate(t, err)
			f.assertHead(t, row.head)
		})
	}
}

func (f updateHealthNativeFixture) signal(t *testing.T, role string, signal unix.Signal) func() {
	t.Helper()
	permit := f.permitFor(t, role)
	if permit.State != updatePermitPermitted {
		t.Fatal("injecting a process failure requires a permitted launch")
	}
	pid := permit.Binding.PID
	fd, err := unix.PidfdOpen(pid, 0)
	updateHoldCheck(t, err)
	restore := func() {
		if fd < 0 {
			return
		}
		if signal == unix.SIGSTOP {
			_ = unix.PidfdSendSignal(fd, unix.SIGCONT, nil, 0)
		}
		_ = unix.Close(fd)
		fd = -1
	}
	t.Cleanup(restore)
	birth, alive, err := processIdentity(pid)
	if err != nil || !alive || birth != permit.Binding.Identity {
		t.Fatal("process no longer matches the permitted birth")
	}
	updateHoldCheck(t, unix.PidfdSendSignal(fd, signal, nil, 0))
	for {
		if signal == unix.SIGSTOP {
			status, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
			updateHoldCheck(t, err)
			if bytes.Contains(status, []byte("\nState:\tT")) {
				return restore
			}
		} else {
			fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
			ready, err := unix.Poll(fds, 0)
			if err != unix.EINTR {
				updateHoldCheck(t, err)
			}
			if ready == 1 {
				restore()
				return restore
			}
		}
		updateHealthAwait(f.ctx, t, 5*time.Millisecond)
	}
}

func testUpdateHealthNativeExchange(t *testing.T, programs updateHealthNativePrograms) {
	t.Helper()
	for _, row := range []struct {
		name, cut, role string
		signal          unix.Signal
		head            int
		login           bool
	}{
		{"server_killed_before_endpoint", "after_launches", probe.ServerRole, unix.SIGKILL, 13, false},
		{"worker_killed_before_endpoint", "after_launches", probe.WorkerRole, unix.SIGKILL, 13, false},
		{"server_timeout", "before_server_grant", probe.ServerRole, unix.SIGSTOP, 15, false},
		{"worker_killed_before_grant", "before_worker_grant", probe.WorkerRole, unix.SIGKILL, 15, true},
		{"worker_incorrect_digest", "before_worker_launch", "", 0, 13, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateHealthNativeFixture(t, programs, 12, row.login)
			limits := updateHealthNativeLimits()
			if row.name == "worker_incorrect_digest" {
				f.input.worker.digest = update.Digest([]byte("a different worker binary"))
			}
			before := updateHealthTestFDCount(t)
			var injected, deliveryStart time.Time
			var restore func()
			var cuts []string
			err := f.store.withUpdateHealth(f.ctx, f.input, limits, failUpdateHealthCallback(t), func(cut string) {
				cuts = append(cuts, cut)
				if cut == "before_server_launch" {
					deliveryStart = time.Now()
				}
				if cut == row.cut {
					if row.signal != 0 {
						restore = f.signal(t, row.role, row.signal)
					}
					injected = time.Now()
				}
			})
			elapsed := time.Since(injected)
			if restore != nil {
				restore()
			}
			if err == nil || injected.IsZero() {
				t.Fatal("exchange did not refuse the injected failure")
			}
			f.assertPrivate(t, err)
			f.assertHead(t, row.head)
			f.assertNoSQL(t)
			if slices.Contains(cuts, "before_sql") {
				t.Fatal("failed exchange reached the SQL action")
			}
			if row.name == "server_timeout" {
				midpoint := limits.exchange + (limits.delivery-limits.exchange)/2
				if elapsed < limits.exchange || time.Since(deliveryStart) >= midpoint ||
					!slices.Contains(cuts, "before_server_send") || slices.Contains(cuts, "before_worker_send") {
					t.Fatal("server did not consume only its exchange window before any worker grant")
				}
			}
			if row.name == "worker_incorrect_digest" && f.permitFor(t, probe.WorkerRole).State != updatePermitPermitted {
				t.Fatal("incorrect worker digest did not fail after durable permission")
			}
			wait, cancel := context.WithTimeout(f.ctx, limits.exchange*2)
			defer cancel()
			updateHealthAssertFDs(wait, t, before)
		})
	}
}

func testUpdateHealthNativeDeadlines(t *testing.T, programs updateHealthNativePrograms) {
	t.Helper()
	for _, row := range []struct {
		name, cut             string
		head                  int
		workerPermit, hasGate bool
	}{
		{"login_expires_first", "after_13", 13, false, false},
		{"delivery_between_launches", "before_worker_launch", 13, false, false},
		{"delivery_before_grant", "after_15", 15, true, false},
		{"gate_uses_hold_deadline", "before_reread", 16, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newUpdateHealthNativeFixture(t, programs, 12, row.hasGate)
			limits := updateHealthNativeLimits()
			if row.name == "login_expires_first" {
				f.input.login.expires = time.Now().Add(limits.hold / 2)
			}
			before := updateHealthTestFDCount(t)
			var reached bool
			var proofStart time.Time
			var seen []string
			use := failUpdateHealthCallback(t)
			if row.hasGate {
				use = func(gate *probe.SwitchGate, binding update.Binding, _, _ updateLaunchedProcess) error {
					updateHealthAwait(f.ctx, t, time.Until(proofStart.Add(limits.delivery)))
					updateHealthNativeRound(t, gate, binding, probe.BeforeIntent, update.SwitchIntent, probe.SwitchCommit)
					updateHealthAwait(f.ctx, t, time.Until(proofStart.Add(limits.hold)))
					full, _ := gate.SwitchProof(probe.BeforeCommit).SwitchChecks(update.BindingCommitment(binding), update.SwitchCommit)
					if full == nil || full() == nil {
						t.Fatal("gate accepted a round after the hold deadline")
					}
					return nil
				}
			}
			err := f.store.withUpdateHealth(f.ctx, f.input, limits, use, func(cut string) {
				seen = append(seen, cut)
				if cut == "before_server_launch" {
					proofStart = time.Now()
				}
				if cut == row.cut {
					reached = true
					if row.name == "delivery_between_launches" || row.name == "delivery_before_grant" {
						updateHealthAwait(f.ctx, t, time.Until(proofStart.Add(limits.delivery)))
					}
				}
			})
			if !reached || (err == nil) != row.hasGate {
				t.Fatal("health deadline did not produce the expected result")
			}
			f.assertPrivate(t, err)
			f.assertHead(t, row.head)
			if present := f.permitFor(t, probe.WorkerRole).State != updatePermitNone; present != row.workerPermit {
				t.Fatal("worker permit does not match the delivery deadline")
			}
			if row.name == "login_expires_first" && (len(seen) != 1 || f.permitFor(t, probe.ServerRole).State != updatePermitNone) {
				t.Fatal("short login proceeded past event 13")
			}
			if !row.hasGate {
				if slices.Contains(seen, "before_server_send") {
					t.Fatal("expired delivery reached the grant send")
				}
				f.assertNoSQL(t)
			}
			wait, cancel := context.WithTimeout(f.ctx, limits.exchange*2)
			defer cancel()
			updateHealthAssertFDs(wait, t, before)
		})
	}
}

func (f updateHealthNativeFixture) abortUnderSameHold(t *testing.T, head int) {
	t.Helper()
	prep, plan := f.input.prep, f.input.plan
	intent := plan.updatePlanIntent(prep)
	old := intent.handoff.old
	staged := old
	staged.revision++
	staged.rows.target = updateTxnRow{id: intent.handoff.target, state: updateTxnRowStaged}
	selection := updateTxnSelection{journal: staged, bridge: &updateTxnBridgeEvidence{
		current: staged, previous: old, old: old, count: uint64(head),
	}}
	abort := updateAbortDecision{Operation: prep.OperationID, Generation: prep.Fence.Generation, Events: uint64(head),
		Selected: plan.SourceGeneration, Revision: staged.revision, Reason: updateAbortFailedStep}
	if err := f.store.recordUpdateAbort(f.ctx, f.input.subject.key, abort, func() (updateTxnSelection, error) {
		return selection, nil
	}); err != nil {
		t.Fatal("same hold could not record abort after WORK ended")
	}
}

func testUpdateHealthNativeCancel(t *testing.T, programs updateHealthNativePrograms) {
	t.Helper()
	for _, row := range []struct {
		cut      string
		head     int
		inWriter bool
	}{
		{"after_13", 13, false}, {"before_server_launch", 13, false}, {"before_worker_launch", 13, false},
		{"after_launches", 13, false}, {"before_server_endpoint", 13, false}, {"before_worker_endpoint", 13, false},
		{"after_14", 14, false}, {"after_15", 15, false},
		{"before_server_grant", 15, false}, {"before_server_send", 15, false},
		{"before_worker_grant", 15, false}, {"before_worker_send", 15, false},
		{"before_sql", 15, false}, {"after_16", 16, false},
		{"event13_in_progress", 13, true}, {"event14_in_progress", 14, true},
		{"event15_in_progress", 15, true}, {"event16_in_progress", 16, true},
	} {
		t.Run(row.cut, func(t *testing.T) {
			needLogin := row.cut == "before_worker_grant" || row.cut == "before_worker_send" ||
				row.cut == "before_sql" || row.head == 16
			f := newUpdateHealthNativeFixture(t, programs, 12, needLogin)
			limits := updateHealthNativeLimits()
			work, cancel := context.WithCancel(f.ctx)
			defer cancel()
			var ended, used bool
			if row.inWriter {
				original := syncUpdateStoreDirectory
				defer func() { syncUpdateStoreDirectory = original }()
				syncUpdateStoreDirectory = func(dir string) error {
					if !ended && dir == f.dir {
						if _, err := os.Stat(f.path("proof", row.head)); err == nil {
							cancel()
							ended = true
						}
					}
					return original(dir)
				}
			}
			before := updateHealthTestFDCount(t)
			err := f.store.withUpdateHealth(WithUpdateOperation(work, f.ctx), f.input, limits,
				func(gate *probe.SwitchGate, binding update.Binding, _, _ updateLaunchedProcess) error {
					if row.head != 16 || !ended {
						t.Fatal("callback admitted a canceled prefix before complete health")
					}
					used = true
					updateHealthNativeRound(t, gate, binding, probe.BeforeIntent, update.SwitchIntent, probe.SwitchCommit)
					return nil
				}, func(cut string) {
					if !row.inWriter && cut == row.cut {
						cancel()
						ended = true
					}
					if ended && row.head < 16 && cut != row.cut &&
						(strings.HasSuffix(cut, "_send") || cut == "before_sql" || cut == "before_reread") {
						t.Fatal("WORK cancellation admitted a later effect")
					}
				})
			if !ended || used != (row.head == 16) || (err == nil) != used {
				t.Fatal("WORK cancellation did not stop at the expected boundary")
			}
			f.assertPrivate(t, err)
			f.assertHead(t, row.head)
			switch row.cut {
			case "after_13", "event13_in_progress", "before_server_launch":
				if f.permitFor(t, probe.ServerRole).State != updatePermitNone {
					t.Fatal("canceled WORK wrote a server permit")
				}
				fallthrough
			case "before_worker_launch":
				if f.permitFor(t, probe.WorkerRole).State != updatePermitNone {
					t.Fatal("canceled WORK wrote a worker permit")
				}
			}
			seen, err := f.observe(t)
			updateHoldCheck(t, err)
			if seen.replay != (updateProgressReplay{}) || seen.proposed != (updateTxnEvent{}) {
				t.Fatal("canceled WORK left an unfinished event or proof")
			}
			if row.head < 16 {
				f.assertNoSQL(t)
			}
			wait, stop := context.WithTimeout(f.ctx, limits.exchange*2)
			defer stop()
			updateHealthAssertFDs(wait, t, before)
			if !used {
				f.abortUnderSameHold(t, row.head)
			}
		})
	}
	for _, source := range []string{"host", "installation"} {
		for _, role := range []string{probe.ServerRole, probe.WorkerRole} {
			t.Run(source+"_lost_before_"+role+"_grant", func(t *testing.T) {
				testUpdateHealthNativeLostHold(t, programs, source, role)
			})
		}
	}
}

func testUpdateHealthNativeLostHold(t *testing.T, programs updateHealthNativePrograms, source, role string) {
	t.Helper()
	f := newUpdateHealthNativeFixture(t, programs, 12, role == probe.WorkerRole)
	limits := updateHealthNativeLimits()
	writingStore := f.store
	lost := false
	if source == "host" {
		cold := *writingStore.cold
		previous := cold.hostSession
		cold.hostSession = updateColdTestHost(func(ctx context.Context, root string) error {
			if lost {
				return errUpdateColdHold
			}
			return previous.RevalidateHostSession(ctx, root)
		})
		writingStore.cold = &cold
	} else {
		previous := writingStore.installation
		writingStore.installation = updateStoreTestInstallation(func(ctx context.Context, root string) error {
			if lost {
				return errUpdateStoreScope
			}
			return previous.RevalidateInstallation(ctx, root)
		})
	}
	before := updateHealthTestFDCount(t)
	err := writingStore.withUpdateHealth(f.ctx, f.input, limits, failUpdateHealthCallback(t), func(cut string) {
		if cut == "before_"+role+"_grant" {
			lost = true
		}
		if lost && strings.HasSuffix(cut, "_send") {
			t.Fatal("grant reached send after loss of hold")
		}
	})
	if err == nil || !lost || updateProcessHolds(f.ctx, f.store) {
		t.Fatal("lost hold did not close the grant path")
	}
	f.assertPrivate(t, err)
	f.assertHead(t, 15)
	f.assertNoSQL(t)
	wait, cancel := context.WithTimeout(f.ctx, limits.exchange*2)
	defer cancel()
	updateHealthAssertFDs(wait, t, before)
}
