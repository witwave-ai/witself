package probe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const proofLinkTestLimit = 32 * 1024

func proofLinkSampleRequest(round uint64) HoldRequest {
	return HoldRequest{Kind: RequestSample, Round: AddressFingerprint(strconv.FormatUint(round, 10))}
}

func proofLinkContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func proofLinkGrant(role string) Grant {
	var calls probeCalls
	request := fixtureRequest(role, &calls)
	return Grant{Binding: request.Binding, Expires: request.Deadline.UTC()}
}

func proofLinkSocketFiles(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	left := os.NewFile(uintptr(pair[0]), "test left")
	right := os.NewFile(uintptr(pair[1]), "test right")
	t.Cleanup(func() { _ = left.Close(); _ = right.Close() })
	return left, right
}

func proofLinkUpdater(t *testing.T) (*UpdateLink, *os.File) {
	t.Helper()
	link, file, err := NewLink()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = link.Close(); _ = file.Close() })
	return link, file
}

func proofLinkProgram(t *testing.T, file *os.File, binding Binding) *ProgramLink {
	t.Helper()
	link, err := OpenProgramLink(file, binding)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = link.Close() })
	return link
}

func proofLinkIdentity(t *testing.T, file *os.File) func(uint64, uint64) bool {
	t.Helper()
	var stat unix.Stat_t
	if err := unix.Fstat(int(file.Fd()), &stat); err != nil {
		t.Fatal(err)
	}
	return func(dev, ino uint64) bool { return dev == stat.Dev && ino == stat.Ino }
}

func proofLinkWrite(t *testing.T, file *os.File, data, rights []byte) {
	t.Helper()
	n, err := unix.SendmsgN(int(file.Fd()), data, rights, nil, unix.MSG_NOSIGNAL)
	if err != nil || n != len(data) {
		t.Fatalf("raw packet write = %d/%d, %v", n, len(data), err)
	}
}

func proofLinkPeerClosed(t *testing.T, file *os.File) {
	t.Helper()
	poll := []unix.PollFd{{Fd: int32(file.Fd()), Events: unix.POLLRDHUP}}
	_, err := unix.Poll(poll, 1500)
	if err != nil || poll[0].Revents&(unix.POLLHUP|unix.POLLRDHUP) == 0 {
		t.Fatalf("peer stayed open after rejection: events %d, error %v", poll[0].Revents, err)
	}
}

func proofLinkErr(t *testing.T, err, want error) {
	t.Helper()
	if err != want {
		t.Fatalf("link error = %v, want %v", err, want)
	}
}

func TestProofLinkUnaddressedPacketPair(t *testing.T) {
	_, peer := proofLinkUpdater(t)
	fd := int(peer.Fd())
	kind, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_TYPE)
	if err != nil || kind != unix.SOCK_SEQPACKET {
		t.Fatalf("socket type = %d, %v, want SOCK_SEQPACKET", kind, err)
	}
	for name, address := range map[string]func(int) (unix.Sockaddr, error){
		"local": unix.Getsockname, "peer": unix.Getpeername,
	} {
		raw, err := address(fd)
		addr, ok := raw.(*unix.SockaddrUnix)
		if err != nil || !ok || addr.Name != "@" {
			t.Fatalf("%s socket has a name or is unavailable: %T, %v", name, raw, err)
		}
	}
}

func startProofLinkProcess(t *testing.T, mode string, peer *os.File) (*exec.Cmd, *os.File) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ready, signal, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ready.Close(); _ = signal.Close() })
	if err := ready.SetReadDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestProofLinkProcess$", "--", mode)
	cmd.Env = []string{"GORACE=atexit_sleep_ms=0"}
	cmd.ExtraFiles = []*os.File{peer, signal}
	cmd.Stdout, cmd.Stderr = &output, &output
	if strings.HasPrefix(mode, "park-") {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = read.Close(); _ = write.Close() })
		cmd.Stdin = read
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
		if t.Failed() && output.Len() > 0 {
			t.Logf("proof child output:\n%s", output.String())
		}
	})
	_ = peer.Close()
	_ = signal.Close()
	return cmd, ready
}

func TestProofLinkProcess(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	mode := os.Args[len(os.Args)-1]
	file := os.NewFile(3, "proof link")
	t.Cleanup(func() { _ = file.Close() })
	signal := os.NewFile(4, "proof readiness")
	t.Cleanup(func() { _ = signal.Close() })
	if strings.HasPrefix(mode, "park-") {
		if path, connect := strings.CutPrefix(mode, "park-connect:"); connect {
			addr := &net.UnixAddr{Name: path, Net: "unixpacket"}
			conn, err := net.DialUnix(addr.Net, nil, addr)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
		}
		if mode == "park-program" {
			ch := proofLinkProgram(t, file, proofLinkGrant(ServerRole).Binding).Channel()
			if _, err := ch.TakeGrant(proofLinkContext(t)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := signal.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
		return
	}

	row := holdRow("42", "137")
	sample := holdTransaction(holdSessionStep(row))
	f := newHoldFixture(t, row, append(sample, sample...)...)
	f.request.Binding.Process.Role, f.request.Process.Role = mode, mode
	f.request.Channel = proofLinkProgram(t, file, f.request.Binding).Channel()
	if _, err := signal.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithDeadline(t.Context(), f.request.HoldDeadline)
	defer cancel()
	if got := Run(ctx, mode, f.request); got != Released {
		t.Fatalf("proof Run outcome = %d, want %d", got, Released)
	}
	if got := f.queries.Load(); got != 15 {
		t.Errorf("scripted database received %d queries, want 15", got)
	}
	f.checkCleanup(t)
}

func TestProofLinkRunAcrossProcesses(t *testing.T) {
	for _, role := range []string{ServerRole, WorkerRole} {
		t.Run(role, func(t *testing.T) {
			ctx := proofLinkContext(t)
			link, peer := proofLinkUpdater(t)
			identity := proofLinkIdentity(t, peer)
			cmd, ready := startProofLinkProcess(t, role, peer)
			proofLinkReady(t, ready)
			verify := func(dev, ino uint64) bool {
				var stat unix.Stat_t
				process := "/proc/" + strconv.Itoa(cmd.Process.Pid)
				return identity(dev, ino) && unix.Stat(process+"/fd/3", &stat) == nil &&
					dev == stat.Dev && ino == stat.Ino && proofLinkCloseOnExec(process+"/fdinfo/3")
			}
			grant := proofLinkGrant(role)
			if err := link.SendGrant(ctx, grant, verify); err != nil {
				t.Fatal(err)
			}
			answer, err := link.ReceiveAnswer(ctx)
			address := sha256.Sum256([]byte("pipe"))
			wantProof := Proof{
				Candidate: "candidate", Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ",
				Peer: Peer{Network: "pipe", Address: base64.RawURLEncoding.EncodeToString(address[:])}, Database: "copy", Role: "proof_reader",
				SessionRole: "proof_reader", ReadOnly: true, BackendPID: 42, PostmasterStart: 137,
				Core: fixtureCore, Sync: fixtureSync, DefaultAccount: "fixture-account",
			}
			wantAnswer := Answer{Version: Version, Binding: grant.Binding, Process: grant.Binding.Process, Proof: wantProof}
			if err != nil || answer != wantAnswer {
				t.Fatalf("answer mismatch: %v", err)
			}
			for seq := uint64(1); seq <= 2; seq++ {
				request := proofLinkSampleRequest(seq)
				if err := link.SendRequest(ctx, request); err != nil {
					t.Fatal(err)
				}
				sample, err := link.ReceiveSample(ctx)
				wantSample := Sample{
					Version: Version, Binding: grant.Binding, Sequence: seq, Round: request.Round, BackendPID: 42, PostmasterStart: 137,
					Marker: "update-ABCDEFGHIJKLMNOPQRSTUVWXYZ", Database: "copy", Role: "proof_reader",
					SessionRole: "proof_reader", ReadOnly: true,
				}
				if err != nil || sample != wantSample {
					t.Fatalf("sample %d mismatch: %v", seq, err)
				}
			}
			if err := link.SendRequest(ctx, HoldRequest{Kind: RequestRelease}); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func proofLinkCloseOnExec(path string) bool {
	info, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(info), "\n") {
		if raw, ok := strings.CutPrefix(line, "flags:"); ok {
			flags, err := strconv.ParseUint(strings.TrimSpace(raw), 8, 64)
			return err == nil && flags&uint64(unix.O_CLOEXEC) != 0
		}
	}
	return false
}

func TestProofLinkLostProcess(t *testing.T) {
	for _, side := range []string{"program", "updater"} {
		t.Run(side, func(t *testing.T) {
			ctx := proofLinkContext(t)
			var cmd *exec.Cmd
			var ready *os.File
			var observe func() error
			if side == "program" {
				link, peer := proofLinkUpdater(t)
				identity := proofLinkIdentity(t, peer)
				cmd, ready = startProofLinkProcess(t, "park-program", peer)
				if err := link.SendGrant(ctx, proofLinkGrant(ServerRole), identity); err != nil {
					t.Fatal(err)
				}
				observe = func() error { _, err := link.ReceiveAnswer(ctx); return err }
			} else {
				p := newProofLinkPair(t)
				p.reach(t, 2)
				updaterFD, err := p.update.conn.File()
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = updaterFD.Close() })
				cmd, ready = startProofLinkProcess(t, "park-updater", updaterFD)
				proofLinkErr(t, p.update.Close(), nil)
				observe = func() error { _, err := p.ch.NextRequest(ctx); return err }
			}
			proofLinkReady(t, ready)
			result := make(chan error, 1)
			go func() { result <- observe() }()
			waitForProofLinkRead(t)
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-result:
				proofLinkErr(t, err, errLinkClosed)
			case <-time.After(2 * time.Second):
				t.Fatal("killed peer left the link waiting")
			}
			var exited *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &exited) || exited.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("child did not die from SIGKILL: %v", err)
			}
		})
	}
}

type proofLinkPair struct {
	ctx     context.Context
	update  *UpdateLink
	program *ProgramLink
	ch      Channel
	grant   Grant
	verify  func(uint64, uint64) bool
	answer  Answer
	sample  Sample
}

func newProofLinkPair(t *testing.T) proofLinkPair {
	t.Helper()
	link, peer := proofLinkUpdater(t)
	g := proofLinkGrant(ServerRole)
	identity := proofLinkIdentity(t, peer)
	program := proofLinkProgram(t, peer, g.Binding)
	return proofLinkPair{
		ctx: proofLinkContext(t), update: link, program: program, ch: program.Channel(), grant: g, verify: identity,
		answer: Answer{
			Version: Version, Binding: g.Binding, Process: g.Binding.Process,
			Proof: Proof{
				Candidate: g.Binding.Candidate.Identity, Marker: g.Binding.Candidate.Marker,
				Peer:     Peer{Network: "unix", Address: "/private/proof-db/socket"},
				Database: g.Binding.Candidate.Database, Role: g.Binding.Candidate.Role,
				SessionRole: g.Binding.Candidate.Role, ReadOnly: true, BackendPID: 42, PostmasterStart: 137,
				Core: fixtureCore, Sync: fixtureSync, DefaultAccount: g.Binding.Candidate.DefaultAccount,
			},
		},
		sample: Sample{
			Version: Version, Binding: g.Binding, Sequence: 1, Round: proofLinkSampleRequest(1).Round, BackendPID: 42, PostmasterStart: 137,
			Marker: g.Binding.Candidate.Marker, Database: g.Binding.Candidate.Database,
			Role: g.Binding.Candidate.Role, SessionRole: g.Binding.Candidate.Role, ReadOnly: true,
		},
	}
}

func (p proofLinkPair) reach(t *testing.T, stage int) {
	t.Helper()
	if stage < 1 {
		return
	}
	proofLinkErr(t, p.update.SendGrant(p.ctx, p.grant, p.verify), nil)
	if got, err := p.ch.TakeGrant(p.ctx); err != nil || got != p.grant {
		t.Fatalf("take grant mismatch: %v", err)
	}
	if stage < 2 {
		return
	}
	proofLinkErr(t, p.ch.SendAnswer(p.ctx, p.answer), nil)
	_, err := p.update.ReceiveAnswer(p.ctx)
	proofLinkErr(t, err, nil)
	if stage < 3 {
		return
	}
	next := proofLinkSampleRequest(1)
	if stage == 4 {
		next = HoldRequest{Kind: RequestRelease}
	}
	proofLinkErr(t, p.update.SendRequest(p.ctx, next), nil)
	if req, err := p.ch.NextRequest(p.ctx); err != nil || req != next {
		t.Fatalf("next request = %v, %v, want %v", req, err, next)
	}
}

func TestProofLinkVerifyEndpoint(t *testing.T) {
	t.Run("preserves_grant_turn", func(t *testing.T) {
		p := newProofLinkPair(t)
		accept := func(uint64, uint64) bool { return true }
		proofLinkErr(t, p.update.VerifyEndpoint(p.ctx, accept), nil)
		if p.update.binding != (Binding{}) || p.update.migration != ([32]byte{}) {
			t.Fatal("checking the endpoint wrote grant state")
		}
		proofLinkPeerIdle(t, p.program.file)
		p.reach(t, 1)
	})
	t.Run("passes_measured_identity", func(t *testing.T) {
		p := newProofLinkPair(t)
		called := false
		err := p.update.VerifyEndpoint(p.ctx, func(dev, ino uint64) bool {
			called = true
			if !p.verify(dev, ino) {
				t.Error("verifier received the wrong endpoint identity")
			}
			return true
		})
		proofLinkErr(t, err, nil)
		if !called {
			t.Fatal("endpoint did not reach the verifier")
		}
	})
	for _, row := range []struct {
		name   string
		verify func(uint64, uint64) bool
	}{
		{"missing_verifier", nil},
		{"refusing_verifier", func(uint64, uint64) bool { return false }},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newProofLinkPair(t)
			proofLinkErr(t, p.update.VerifyEndpoint(p.ctx, row.verify), errLinkPeer)
			proofLinkPeerClosed(t, p.program.file)
		})
	}
	t.Run("early_packet", func(t *testing.T) {
		p := newProofLinkPair(t)
		proofLinkWrite(t, p.program.file, []byte("early packet"), nil)
		calls := 0
		err := p.update.VerifyEndpoint(p.ctx, func(uint64, uint64) bool {
			calls++
			return true
		})
		proofLinkErr(t, err, errLinkOrder)
		if calls != 0 {
			t.Fatal("early packet reached the verifier")
		}
		proofLinkPeerClosed(t, p.program.file)
	})
	t.Run("grant_already_sent", func(t *testing.T) {
		p := newProofLinkPair(t)
		p.reach(t, 1)
		proofLinkErr(t, p.update.VerifyEndpoint(p.ctx, p.verify), errLinkOrder)
		proofLinkPeerClosed(t, p.program.file)
	})
}

func TestProofLinkOutOfTurnOperations(t *testing.T) {
	for _, row := range []struct {
		name  string
		stage int
		act   func(proofLinkPair) error
	}{
		{"early_answer_send", 0, func(p proofLinkPair) error { return p.ch.SendAnswer(p.ctx, p.answer) }},
		{"early_request_read", 1, func(p proofLinkPair) error { _, err := p.ch.NextRequest(p.ctx); return err }},
		{"early_sample_send", 2, func(p proofLinkPair) error { return p.ch.SendSample(p.ctx, p.sample) }},
		{"repeat_grant_take", 1, func(p proofLinkPair) error { _, err := p.ch.TakeGrant(p.ctx); return err }},
		{"repeat_answer_send", 2, func(p proofLinkPair) error { return p.ch.SendAnswer(p.ctx, p.answer) }},
		{"repeat_grant_send", 1, func(p proofLinkPair) error { return p.update.SendGrant(p.ctx, p.grant, p.verify) }},
		{"early_answer_read", 0, func(p proofLinkPair) error { _, err := p.update.ReceiveAnswer(p.ctx); return err }},
		{"repeat_answer_read", 2, func(p proofLinkPair) error { _, err := p.update.ReceiveAnswer(p.ctx); return err }},
		{"early_request_send", 1, func(p proofLinkPair) error { return p.update.SendRequest(p.ctx, proofLinkSampleRequest(1)) }},
		{"early_sample_read", 2, func(p proofLinkPair) error { _, err := p.update.ReceiveSample(p.ctx); return err }},
		{"request_while_sample_owed", 3, func(p proofLinkPair) error { _, err := p.ch.NextRequest(p.ctx); return err }},
		{"request_while_sample_pending", 3, func(p proofLinkPair) error { return p.update.SendRequest(p.ctx, proofLinkSampleRequest(1)) }},
		{"repeat_sample_send", 3, func(p proofLinkPair) error {
			if err := p.ch.SendSample(p.ctx, p.sample); err != nil {
				return err
			}
			return p.ch.SendSample(p.ctx, p.sample)
		}},
		{"sample_after_release", 4, func(p proofLinkPair) error { return p.ch.SendSample(p.ctx, p.sample) }},
		{"request_after_release", 4, func(p proofLinkPair) error { return p.update.SendRequest(p.ctx, proofLinkSampleRequest(1)) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newProofLinkPair(t)
			p.reach(t, row.stage)
			proofLinkErr(t, row.act(p), errLinkOrder)
		})
	}
}

func TestProofLinkCurrent(t *testing.T) {
	t.Run("before_grant", func(t *testing.T) {
		p := newProofLinkPair(t)
		if p.ch.CheckCurrent(p.ctx, p.grant.Binding) {
			t.Fatal("unconsumed grant became current")
		}
	})
	t.Run("binding", func(t *testing.T) {
		p := newProofLinkPair(t)
		p.reach(t, 1)
		if !p.ch.CheckCurrent(p.ctx, p.grant.Binding) {
			t.Fatal("live grant did not become current")
		}
		wrong := p.grant.Binding
		wrong.Challenge = "wrong challenge"
		if p.ch.CheckCurrent(p.ctx, wrong) {
			t.Fatal("foreign binding became current")
		}
	})
	t.Run("peer_closed", func(t *testing.T) {
		p := newProofLinkPair(t)
		p.reach(t, 1)
		proofLinkErr(t, p.update.Close(), nil)
		if p.ch.CheckCurrent(p.ctx, p.grant.Binding) {
			t.Fatal("dead peer stayed current")
		}
	})
	t.Run("context_canceled", func(t *testing.T) {
		p := newProofLinkPair(t)
		p.reach(t, 1)
		ctx, cancel := context.WithCancel(p.ctx)
		cancel()
		if p.ch.CheckCurrent(ctx, p.grant.Binding) {
			t.Fatal("canceled check became current")
		}
	})
}

func TestProofLinkRefusedGrantIsConsumed(t *testing.T) {
	ctx := proofLinkContext(t)
	g := proofLinkGrant(ServerRole)
	binding := g.Binding
	binding.Attempt = "wrong attempt"
	updater, peer := proofLinkUpdater(t)
	identity := proofLinkIdentity(t, peer)
	ch := proofLinkProgram(t, peer, binding).Channel()
	proofLinkErr(t, updater.SendGrant(ctx, g, identity), nil)
	if _, err := ch.TakeGrant(ctx); err == nil {
		t.Fatal("accepted foreign grant")
	}
	if ch.CheckCurrent(ctx, binding) {
		t.Fatal("refused grant became current")
	}
	if _, err := ch.TakeGrant(ctx); err == nil {
		t.Fatal("refused grant remained available")
	}
}

func TestProofLinkPeerRefusal(t *testing.T) {
	link, peer := proofLinkUpdater(t)
	called := false
	err := link.SendGrant(proofLinkContext(t), proofLinkGrant(ServerRole), func(uint64, uint64) bool {
		called = true
		return false
	})
	proofLinkErr(t, err, errLinkPeer)
	if !called {
		t.Fatal("process verifier was not called")
	}
	proofLinkPeerClosed(t, peer)
}

func marshalProofLinkPacket[T any](t *testing.T, packet linkPacket[T]) []byte {
	t.Helper()
	data, err := json.Marshal(packet)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestProofLinkRefusesNonFingerprintAddress(t *testing.T) {
	valid := AddressFingerprint("/private/proof-db/socket")
	for _, row := range []struct{ name, address string }{
		{"raw_address", "/private/proof-db/socket"},
		{"short_digest", base64.RawURLEncoding.EncodeToString([]byte("short"))},
		{"alternate_spelling", valid + "\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := proofLinkContext(t)
			link, peer := proofLinkUpdater(t)
			proofLinkErr(t, link.SendGrant(ctx, proofLinkGrant(ServerRole), proofLinkIdentity(t, peer)), nil)
			packet := linkPacket[linkAnswer]{Kind: "answer", Data: linkAnswer{Version: Version, Binding: bindingDigest(link.binding), Network: "unix", Address: row.address}}
			proofLinkWrite(t, peer, marshalProofLinkPacket(t, packet), nil)
			answer, err := link.ReceiveAnswer(ctx)
			proofLinkErr(t, err, errLinkPeer)
			if answer != (Answer{}) {
				t.Fatal("invalid fingerprint returned proof evidence")
			}
		})
	}
}

func TestProofLinkRefusesCrossedBinding(t *testing.T) {
	for _, role := range []string{ServerRole, WorkerRole} {
		for _, reply := range []string{"answer", "sample"} {
			t.Run(role+"/"+reply, func(t *testing.T) {
				ctx := proofLinkContext(t)
				link, peer := proofLinkUpdater(t)
				grant := proofLinkGrant(role)
				proofLinkErr(t, link.SendGrant(ctx, grant, proofLinkIdentity(t, peer)), nil)
				foreign := grant.Binding
				foreign.Challenge += "-other"
				answer := linkAnswer{Version: Version, Binding: bindingDigest(grant.Binding), Network: "unix",
					Address: AddressFingerprint("/private/proof-db/socket"), BackendPID: 42, PostmasterStart: 137,
					Core: fixtureCore, Sync: fixtureSync, ReadOnly: true}
				if reply == "answer" {
					answer.Binding = bindingDigest(foreign)
				}
				proofLinkWrite(t, peer, marshalProofLinkPacket(t, linkPacket[linkAnswer]{Kind: "answer", Data: answer}), nil)
				gotAnswer, err := link.ReceiveAnswer(ctx)
				if reply == "answer" {
					if err != errLinkPeer || gotAnswer != (Answer{}) {
						t.Fatal("crossed answer binding did not refuse the line before returning evidence")
					}
				} else {
					proofLinkErr(t, err, nil)
					_ = proofLinkReadRaw(t, peer) // Consume grant before issuing the request.
					request := proofLinkSampleRequest(1)
					proofLinkErr(t, link.SendRequest(ctx, request), nil)
					sample := linkSample{Version: Version, Binding: bindingDigest(foreign), Round: request.Round,
						Sequence: 1, BackendPID: 42, PostmasterStart: 137, ReadOnly: true}
					proofLinkWrite(t, peer, marshalProofLinkPacket(t, linkPacket[linkSample]{Kind: "sample", Data: sample}), nil)
					gotSample, err := link.ReceiveSample(ctx)
					if err != errLinkPeer || gotSample != (Sample{}) {
						t.Fatal("crossed sample binding did not refuse the line before returning evidence")
					}
				}
				proofLinkPeerClosed(t, peer)
			})
		}
	}
}

func TestProofLinkRefusesMalformedPackets(t *testing.T) {
	for _, side := range []string{"program", "updater"} {
		t.Run(side, func(t *testing.T) {
			for _, row := range []struct {
				name string
				edit func([]byte) []byte
				want error
			}{
				{"unknown_kind", func(data []byte) []byte {
					return bytes.ReplaceAll(bytes.Replace(data, []byte(`"kind":"grant"`), []byte(`"kind":"foreign"`), 1), []byte(`"kind":"answer"`), []byte(`"kind":"foreign"`))
				}, errLinkPacket},
				{"unknown_field", func(data []byte) []byte {
					return append(data[:len(data)-1], []byte(`,"path":"/private/proof-db/socket"}`)...)
				}, errLinkPacket},
				{"unknown_nested_field", func(data []byte) []byte {
					return append(data[:len(data)-2], []byte(`,"password":"private-fixture"}}`)...)
				}, errLinkPacket},
				{"duplicate_field", func(data []byte) []byte {
					return append([]byte(`{"kind":"foreign",`), data[1:]...)
				}, errLinkPacket},
				{"second_document", func(data []byte) []byte { return append(data, '{', '}') }, errLinkPacket},
				{"truncated_document", func(data []byte) []byte { return data[:len(data)-1] }, errLinkPacket},
				{"truncated_packet", func(data []byte) []byte {
					return append(data, bytes.Repeat([]byte{' '}, proofLinkTestLimit-len(data)+1)...)
				}, errLinkPacket},
				{"missing_payload", func(data []byte) []byte {
					return append(data[:bytes.IndexByte(data, ',')], '}')
				}, errLinkPacket},
				{"other_payload_present", func(data []byte) []byte {
					return append(data[:len(data)-1], []byte(`,"request":1}`)...)
				}, errLinkPacket},
				{"out_of_turn", func([]byte) []byte { return []byte(`{"kind":"request","data":1}`) }, errLinkOrder},
				{"passed_descriptor", nil, errLinkPacket},
			} {
				t.Run(row.name, func(t *testing.T) {
					ctx := proofLinkContext(t)
					g := proofLinkGrant(ServerRole)
					var peer *os.File
					var packet []byte
					var receive func() error
					if side == "program" {
						program, raw := proofLinkSocketFiles(t)
						peer = raw
						ch := proofLinkProgram(t, program, g.Binding).Channel()
						packet = marshalProofLinkPacket(t, linkPacket[linkGrant]{
							Kind: "grant", Data: linkGrant{Binding: bindingDigest(g.Binding), Expires: g.Expires},
						})
						receive = func() error { _, err := ch.TakeGrant(ctx); return err }
					} else {
						link, raw := proofLinkUpdater(t)
						peer = raw
						proofLinkErr(t, link.SendGrant(ctx, g, proofLinkIdentity(t, peer)), nil)
						packet = marshalProofLinkPacket(t, linkPacket[linkAnswer]{Kind: "answer", Data: linkAnswer{
							Version: Version, Binding: bindingDigest(g.Binding), Network: "unix", Address: AddressFingerprint("/scripted/peer"),
							BackendPID: 42, PostmasterStart: 137, Core: fixtureCore, Sync: fixtureSync, ReadOnly: true,
						}})
						receive = func() error { _, err := link.ReceiveAnswer(ctx); return err }
					}

					var rights []byte
					var descriptorRead, descriptorWrite *os.File
					if row.edit == nil {
						var err error
						descriptorRead, descriptorWrite, err = os.Pipe()
						if err != nil {
							t.Fatal(err)
						}
						t.Cleanup(func() { _ = descriptorRead.Close(); _ = descriptorWrite.Close() })
						rights = unix.UnixRights(int(descriptorWrite.Fd()))
					} else {
						packet = row.edit(packet)
					}
					proofLinkWrite(t, peer, packet, rights)
					proofLinkErr(t, receive(), row.want)
					proofLinkPeerClosed(t, peer)
					proofLinkErr(t, receive(), errLinkClosed)
					if descriptorRead != nil {
						_ = descriptorWrite.Close()
						if err := descriptorRead.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
							t.Fatal(err)
						}
						var byteRead [1]byte
						if _, err := descriptorRead.Read(byteRead[:]); err != io.EOF {
							t.Fatalf("received descriptor leaked, read error = %v", err)
						}
					}
				})
			}
		})
	}
}

func TestProofLinkPacketBounds(t *testing.T) {
	for _, row := range []struct {
		name   string
		excess int
		suffix string
		want   error
	}{
		{"exact_cap", 0, "", nil},
		{"over_cap_complete_prefix", 0, " ", errLinkPacket},
		{"over_cap_document", 1, "", errLinkPacket},
	} {
		t.Run(row.name, func(t *testing.T) {
			program, raw := proofLinkSocketFiles(t)
			link := proofLinkProgram(t, program, proofLinkGrant(ServerRole).Binding)
			packet := linkPacket[string]{Kind: "answer"}
			framing := len(marshalProofLinkPacket(t, packet))
			packet.Data = strings.Repeat("x", proofLinkTestLimit+row.excess-framing)
			proofLinkWrite(t, raw, append(marshalProofLinkPacket(t, packet), row.suffix...), nil)
			var got string
			proofLinkErr(t, readLinkPacket(link.conn, packet.Kind, &got), row.want)
			if row.want == nil && got != packet.Data {
				t.Fatal("packet at the cap was shortened")
			}
		})
	}
}

func TestProofLinkContextLimits(t *testing.T) {
	for _, row := range []struct {
		name  string
		stage int
		act   func(proofLinkPair, context.Context) error
	}{
		{"take_grant", 0, func(p proofLinkPair, ctx context.Context) error { _, err := p.ch.TakeGrant(ctx); return err }},
		{"receive_answer", 1, func(p proofLinkPair, ctx context.Context) error { _, err := p.update.ReceiveAnswer(ctx); return err }},
		{"next_request", 2, func(p proofLinkPair, ctx context.Context) error { _, err := p.ch.NextRequest(ctx); return err }},
		{"receive_sample", 3, func(p proofLinkPair, ctx context.Context) error { _, err := p.update.ReceiveSample(ctx); return err }},
		{"verify_endpoint", 0, func(p proofLinkPair, ctx context.Context) error { return p.update.VerifyEndpoint(ctx, p.verify) }},
		{"send_grant", 0, func(p proofLinkPair, ctx context.Context) error { return p.update.SendGrant(ctx, p.grant, p.verify) }},
		{"send_answer", 1, func(p proofLinkPair, ctx context.Context) error { return p.ch.SendAnswer(ctx, p.answer) }},
		{"send_request", 2, func(p proofLinkPair, ctx context.Context) error {
			return p.update.SendRequest(ctx, proofLinkSampleRequest(1))
		}},
		{"send_sample", 3, func(p proofLinkPair, ctx context.Context) error { return p.ch.SendSample(ctx, p.sample) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newProofLinkPair(t)
			p.reach(t, row.stage)
			ctx, cancel := context.WithCancel(p.ctx)
			cancel()
			proofLinkErr(t, row.act(p, ctx), errLinkLimit)
			proofLinkErr(t, row.act(p, p.ctx), errLinkClosed)
		})
	}
	t.Run("deadline_during_send", func(t *testing.T) {
		p := newProofLinkPair(t)
		control, err := p.update.conn.SyscallConn()
		if err != nil {
			t.Fatal(err)
		}
		var fillErr error
		err = control.Control(func(fd uintptr) {
			if fillErr = unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_SNDBUF, 4096); fillErr != nil {
				return
			}
			for range 64 {
				fillErr = unix.Send(int(fd), []byte("fill"), unix.MSG_DONTWAIT|unix.MSG_NOSIGNAL)
				if fillErr != nil {
					break
				}
			}
		})
		if err != nil || fillErr != unix.EAGAIN {
			t.Fatalf("could not fill socket send queue: %v, %v", err, fillErr)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()
		result := make(chan error, 1)
		go func() { result <- p.update.SendGrant(ctx, p.grant, p.verify) }()
		select {
		case err := <-result:
			proofLinkErr(t, err, errLinkLimit)
		case <-time.After(2 * time.Second):
			t.Fatal("deadline left the send waiting")
		}
	})
	t.Run("deadline_during_receive", func(t *testing.T) {
		p := newProofLinkPair(t)
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := p.ch.TakeGrant(ctx); result <- err }()
		select {
		case err := <-result:
			proofLinkErr(t, err, errLinkLimit)
		case <-time.After(2 * time.Second):
			t.Fatal("deadline left the receive waiting")
		}
		if deadline, _ := ctx.Deadline(); time.Now().Before(deadline) {
			t.Fatal("receive limit fired before its deadline")
		}
	})
	t.Run("cancel_during_receive", func(t *testing.T) {
		p := newProofLinkPair(t)
		ctx, cancel := context.WithCancel(p.ctx)
		defer cancel()
		result := make(chan error, 1)
		go func() { _, err := p.ch.TakeGrant(ctx); result <- err }()
		waitForProofLinkRead(t)
		cancel()
		select {
		case err := <-result:
			proofLinkErr(t, err, errLinkLimit)
		case <-time.After(2 * time.Second):
			t.Fatal("cancel left the link waiting")
		}
	})
}

func TestProofLinkDeadlineRequiredBeforeRead(t *testing.T) {
	p := newProofLinkPair(t)
	p.reach(t, 1)
	proofLinkErr(t, p.ch.SendAnswer(p.ctx, p.answer), nil)
	answer, err := p.update.ReceiveAnswer(context.Background())
	if err != errLinkLimit || answer != (Answer{}) {
		t.Fatal("unbounded receive touched the queued answer")
	}
	if _, err := p.update.ReceiveAnswer(p.ctx); err != nil {
		t.Fatal("unbounded receive changed the socket before rejecting its context")
	}
}

func TestProofLinkQueuedAnswerPastDelivery(t *testing.T) {
	const address = "/private/candidate/.s.PGSQL.5432"
	for _, row := range []struct {
		name   string
		offset time.Duration
		want   LiveReason
	}{
		{"before", -time.Nanosecond, LiveOK},
		{"after", time.Nanosecond, LiveLateAnswer},
	} {
		t.Run(row.name, func(t *testing.T) {
			plan, _ := liveFixturePlan()
			plan.Server.Peer = Peer{Network: "unix", Address: AddressFingerprint(address)}
			judge, reason := NewLiveJudge(plan, bytes.NewReader(liveFixtureRandom()))
			if reason != LiveOK {
				t.Fatalf("judge refused the linked fixture: %d", reason)
			}
			grant, ok := judge.Grant(ServerRole)
			if !ok {
				t.Fatal("judge did not issue the server grant")
			}
			ctx := proofLinkContext(t)
			link, peer := proofLinkUpdater(t)
			identity := proofLinkIdentity(t, peer)
			ch := proofLinkProgram(t, peer, grant.Binding).Channel()
			proofLinkErr(t, link.SendGrant(ctx, grant, identity), nil)
			if supplied, err := ch.TakeGrant(ctx); err != nil || supplied != grant {
				t.Fatalf("program received a different grant: %v", err)
			}
			answer := Answer{Version: Version, Binding: grant.Binding, Process: grant.Binding.Process, Proof: Proof{
				Candidate: plan.Candidate.Identity, Marker: plan.Candidate.Marker,
				Peer: Peer{Network: "unix", Address: address}, Database: plan.Candidate.Database,
				Role: plan.Candidate.Role, SessionRole: plan.Candidate.Role, ReadOnly: true,
				BackendPID: 42, PostmasterStart: plan.PostmasterStart, Core: plan.Core, Sync: plan.Sync,
				DefaultAccount: plan.Candidate.DefaultAccount,
			}}
			proofLinkErr(t, ch.SendAnswer(ctx, answer), nil)
			queued, err := link.ReceiveAnswer(ctx)
			proofLinkErr(t, err, nil)
			// Model the time the coordinator reads an answer that was already queued.
			if reason := judge.AcceptAnswer(ServerRole, queued, grant.Expires.Add(row.offset)); reason != row.want {
				t.Fatalf("queued answer judged as %d, want %d", reason, row.want)
			}
		})
	}
}

func TestProofLinkSilentOpenPeer(t *testing.T) {
	for _, reply := range []string{"answer", "sample"} {
		t.Run(reply, func(t *testing.T) {
			p := newProofLinkPair(t)
			receive := func(ctx context.Context) error { _, err := p.update.ReceiveAnswer(ctx); return err }
			if reply == "answer" {
				p.reach(t, 1)
			} else {
				p.reach(t, 3)
				receive = func(ctx context.Context) error { _, err := p.update.ReceiveSample(ctx); return err }
			}
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
			defer cancel()
			deadline, _ := ctx.Deadline()
			done := make(chan error, 1)
			go func() { done <- receive(ctx) }()
			select {
			case err := <-done:
				if err != errLinkLimit || time.Now().Before(deadline) {
					t.Fatal("open silent peer did not wait until the receive deadline")
				}
			case <-time.After(2 * time.Second):
				t.Fatal("open silent peer kept the coordinator waiting after its deadline")
			}
		})
	}
}

func proofLinkReady(t *testing.T, ready *os.File) {
	t.Helper()
	var signal [1]byte
	if _, err := io.ReadFull(ready, signal[:]); err != nil || signal[0] != 1 {
		t.Fatalf("peer readiness = %v, %v", signal, err)
	}
}

// waitForProofLinkRead returns once one goroutine waits for a packet. It only
// looks: a link refuses a second caller instead of waiting for its lock, so a
// test that takes the lock to see who holds it can turn the receive away.
func waitForProofLinkRead(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	stacks := make([]byte, 1<<20)
	for {
		waiting := 0
		for stack := range bytes.SplitSeq(stacks[:runtime.Stack(stacks, true)], []byte("\n\n")) {
			state, _, _ := bytes.Cut(stack, []byte("\n"))
			if bytes.Contains(state, []byte("[IO wait")) && bytes.Contains(stack, []byte("/probe.readLinkPacket[")) {
				waiting++
			}
		}
		if waiting == 1 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("receive did not enter the link: %d goroutines wait for a packet", waiting)
		}
		time.Sleep(time.Millisecond)
	}
}

func proofLinkReadRaw(t *testing.T, file *os.File) []byte {
	t.Helper()
	fd := int(file.Fd())
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	if n, err := unix.Poll(poll, 1500); err != nil || n != 1 {
		t.Fatalf("packet was not available: %d, %v", n, err)
	}
	data := make([]byte, proofLinkTestLimit)
	n, err := unix.Read(fd, data)
	if err != nil || n == 0 {
		t.Fatalf("read raw packet: size %d, error %v", n, err)
	}
	return data[:n]
}

func TestProofLinkWirePrivacy(t *testing.T) {
	p := newProofLinkPair(t)
	updater, updateRaw := proofLinkUpdater(t)
	programFile, programRaw := proofLinkSocketFiles(t)
	program := proofLinkProgram(t, programFile, p.grant.Binding).Channel()
	proofLinkErr(t, updater.SendGrant(p.ctx, p.grant, proofLinkIdentity(t, updateRaw)), nil)

	grantPacket := proofLinkReadRaw(t, updateRaw)
	proofLinkWrite(t, programRaw, grantPacket, nil)
	grant, err := program.TakeGrant(p.ctx)
	if err != nil || grant != p.grant {
		t.Fatalf("projected grant differs: %v", err)
	}
	proofLinkErr(t, program.SendAnswer(p.ctx, p.answer), nil)
	answerPacket := proofLinkReadRaw(t, programRaw)
	if bytes.Contains(answerPacket, []byte(p.answer.Proof.Peer.Address)) {
		t.Fatal("answer carried private peer path")
	}
	proofLinkWrite(t, updateRaw, answerPacket, nil)
	_, err = updater.ReceiveAnswer(p.ctx)
	proofLinkErr(t, err, nil)

	proofLinkErr(t, updater.SendRequest(p.ctx, proofLinkSampleRequest(1)), nil)
	proofLinkWrite(t, programRaw, proofLinkReadRaw(t, updateRaw), nil)
	request, err := program.NextRequest(p.ctx)
	if err != nil || request != proofLinkSampleRequest(1) {
		t.Fatalf("sample request = %v, %v", request, err)
	}
	proofLinkErr(t, program.SendSample(p.ctx, p.sample), nil)
	samplePacket := proofLinkReadRaw(t, programRaw)
	proofLinkWrite(t, updateRaw, samplePacket, nil)
	_, err = updater.ReceiveSample(p.ctx)
	proofLinkErr(t, err, nil)

	release := HoldRequest{Kind: RequestRelease}
	proofLinkErr(t, updater.SendRequest(p.ctx, release), nil)
	releasePacket := proofLinkReadRaw(t, updateRaw)
	if bytes.Contains(releasePacket, []byte(`"round"`)) {
		t.Fatal("release carried a round value")
	}
	proofLinkWrite(t, programRaw, releasePacket, nil)
	if next, err := program.NextRequest(p.ctx); err != nil || next != release {
		t.Fatalf("release did not round-trip: %v", err)
	}

	for kind, packet := range map[string][]byte{"grant": grantPacket, "answer": answerPacket, "sample": samplePacket} {
		for field, value := range map[string]string{
			"account":       p.grant.Binding.Candidate.DefaultAccount,
			"database role": p.grant.Binding.Candidate.Role, "process instance": p.grant.Binding.Process.Instance,
			"challenge": p.grant.Binding.Challenge, "marker": string(p.grant.Binding.Candidate.Marker),
		} {
			if bytes.Contains(packet, []byte(value)) {
				t.Errorf("%s carried private %s", kind, field)
			}
		}
	}
}

func TestProofLinkInvalidHoldRequest(t *testing.T) {
	granted := proofLinkGrant(ServerRole)
	for _, row := range []struct {
		name string
		data string
		want error
	}{
		{"unknown_request", `{"kind":"request","data":{"kind":3}}`, errLinkPacket},
		{"zero_request", `{"kind":"request","data":{"kind":0}}`, errLinkPacket},
		{"sample_without_round", `{"kind":"request","data":{"kind":1}}`, errLinkPacket},
		{"sample_malformed_round", `{"kind":"request","data":{"kind":1,"round":"invalid"}}`, errLinkPacket},
		{"release_with_round", `{"kind":"request","data":{"kind":2,"round":"invalid"}}`, errLinkPacket},
		{"sample_out_of_turn", `{"kind":"sample","data":1}`, errLinkOrder},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newProofLinkPair(t)
			program, raw := proofLinkSocketFiles(t)
			ch := proofLinkProgram(t, program, granted.Binding).Channel()
			proofLinkWrite(t, raw, marshalProofLinkPacket(t, linkPacket[linkGrant]{
				Kind: "grant", Data: linkGrant{Binding: bindingDigest(granted.Binding), Expires: granted.Expires},
			}), nil)
			_, err := ch.TakeGrant(p.ctx)
			proofLinkErr(t, err, nil)
			proofLinkErr(t, ch.SendAnswer(p.ctx, p.answer), nil)
			proofLinkWrite(t, raw, []byte(row.data), nil)
			_, err = ch.NextRequest(p.ctx)
			proofLinkErr(t, err, row.want)
			proofLinkPeerClosed(t, raw)
		})
	}
}

func TestMigrationGrantAndAnswer(t *testing.T) {
	ctx := proofLinkContext(t)
	order := fixtureMigrationOrder()
	order.Deadline, _ = ctx.Deadline()
	order.Hold = order.Deadline.Add(time.Second)
	grant, migration := Grant{order.Binding, order.Deadline.UTC()}, order.migrationOrder()
	updater, updateRaw := proofLinkUpdater(t)
	programFile, programRaw := proofLinkSocketFiles(t)
	program := proofLinkProgram(t, programFile, grant.Binding)
	proofLinkErr(t, updater.SendMigrationGrant(ctx, grant, migration, proofLinkIdentity(t, updateRaw)), nil)
	grantPacket := proofLinkReadRaw(t, updateRaw)
	proofLinkWrite(t, programRaw, grantPacket, nil)
	gotGrant, err := program.takeBoundGrant(ctx, &migration.Binding)
	if err != nil || gotGrant.Binding != grant.Binding || !gotGrant.Expires.Equal(grant.Expires) {
		t.Fatal("migration grant did not commit the launch order")
	}
	answer := update.MigrationAnswer{MigrationRange: migration.MigrationRange, Account: update.MigrationAccountFingerprint(migration.Account),
		BackendPID: 23, PostmasterStart: migration.PostmasterStart, Binding: migration.Binding}
	proofLinkErr(t, program.sendMigrationAnswer(ctx, migration, answer), nil)
	answerPacket := proofLinkReadRaw(t, programRaw)
	for _, packet := range [][]byte{grantPacket, answerPacket} {
		for _, private := range []string{migration.Account, migration.Marker, order.Connection.Directory, migrationLogin, string(order.Connection.Password)} {
			if bytes.Contains(packet, []byte(private)) {
				t.Fatal("migration exchange disclosed private order data")
			}
		}
	}
	proofLinkWrite(t, updateRaw, answerPacket, nil)
	gotAnswer, err := updater.ReceiveMigrationAnswer(ctx)
	if err != nil || gotAnswer != answer {
		t.Fatal("coordinator did not receive the measured migration")
	}
	if program.turn != len(linkTurns) || updater.turn != len(linkTurns) {
		t.Fatal("migration exchange did not end after its sole answer")
	}
	proofLinkErr(t, program.sendMigrationAnswer(ctx, migration, answer), errLinkOrder)
	_, err = updater.ReceiveMigrationAnswer(ctx)
	proofLinkErr(t, err, errLinkOrder)
}

func TestMigrationLinkRefusesUnapprovedAnswer(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*update.MigrationAnswer, update.MigrationOrder)
	}{
		{"binding", func(a *update.MigrationAnswer, _ update.MigrationOrder) { a.Binding[0] ^= 1 }},
		{"range", func(a *update.MigrationAnswer, _ update.MigrationOrder) { a.From.Core++; a.To.Core++ }},
		{"raw_account", func(a *update.MigrationAnswer, o update.MigrationOrder) { a.Account = o.Account }},
		{"postmaster", func(a *update.MigrationAnswer, _ update.MigrationOrder) { a.PostmasterStart++ }},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := proofLinkContext(t)
			order := fixtureMigrationOrder()
			order.Deadline, _ = ctx.Deadline()
			order.Hold = order.Deadline.Add(time.Second)
			grant, migration := Grant{order.Binding, order.Deadline.UTC()}, order.migrationOrder()
			updater, file := proofLinkUpdater(t)
			identity := proofLinkIdentity(t, file)
			program := proofLinkProgram(t, file, order.Binding)
			proofLinkErr(t, updater.SendMigrationGrant(ctx, grant, migration, identity), nil)
			_, err := program.takeBoundGrant(ctx, &migration.Binding)
			proofLinkErr(t, err, nil)
			answer := update.MigrationAnswer{MigrationRange: migration.MigrationRange, Account: update.MigrationAccountFingerprint(migration.Account),
				BackendPID: 23, PostmasterStart: migration.PostmasterStart, Binding: migration.Binding}
			row.change(&answer, migration)
			proofLinkErr(t, program.sendMigrationAnswer(ctx, migration, answer), errLinkPeer)
		})
	}
}

func TestMigrationGrantRefusesChangedOrder(t *testing.T) {
	for _, row := range []struct {
		name   string
		change func(*programOrder, *Grant)
	}{
		{"versions", func(order *programOrder, _ *Grant) { order.Migration.From.Core++; order.Migration.To.Core++ }},
		{"approval", func(order *programOrder, _ *Grant) {
			order.Migration.Approval = strings.Repeat("f", 64)
			order.Migration.To.Sync++
		}},
		{"account", func(order *programOrder, _ *Grant) { order.Binding.Candidate.DefaultAccount += "-foreign" }},
		{"socket_directory", func(order *programOrder, _ *Grant) { order.Connection.Inode++ }},
		{"postmaster_start", func(order *programOrder, _ *Grant) { order.Connection.PostmasterStart++ }},
		{"crossed_grant", func(_ *programOrder, grant *Grant) { grant.Binding.Process.Instance += "-foreign" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := proofLinkContext(t)
			order := fixtureMigrationOrder()
			order.Deadline, _ = ctx.Deadline()
			order.Hold = order.Deadline.Add(time.Second)
			grant, migration := Grant{order.Binding, order.Deadline.UTC()}, order.migrationOrder()
			updater, file := proofLinkUpdater(t)
			identity := proofLinkIdentity(t, file)
			row.change(&order, &grant)
			program := proofLinkProgram(t, file, order.Binding)
			proofLinkErr(t, updater.SendMigrationGrant(ctx, grant, migration, identity), nil)
			changed := order.migrationOrder()
			_, err := program.takeBoundGrant(ctx, &changed.Binding)
			proofLinkErr(t, err, errLinkPeer)
		})
	}
}

func TestProofLinkRejectsForeignEvidence(t *testing.T) {
	for _, row := range []struct {
		name  string
		stage int
		send  func(proofLinkPair) error
	}{
		{"answer_binding", 1, func(p proofLinkPair) error {
			p.answer.Binding.Attempt = "foreign-attempt"
			return p.ch.SendAnswer(p.ctx, p.answer)
		}},
		{"answer_proof", 1, func(p proofLinkPair) error {
			p.answer.Proof.SessionRole = "foreign-role"
			return p.ch.SendAnswer(p.ctx, p.answer)
		}},
		{"answer_network", 1, func(p proofLinkPair) error {
			p.answer.Proof.Peer.Network = "/private/invalid-network"
			return p.ch.SendAnswer(p.ctx, p.answer)
		}},
		{"sample_binding", 3, func(p proofLinkPair) error {
			p.sample.Binding.Attempt = "foreign-attempt"
			return p.ch.SendSample(p.ctx, p.sample)
		}},
		{"sample_proof", 3, func(p proofLinkPair) error {
			p.sample.Marker = "update-ZYXWVUTSRQPONMLKJIHGFEDCBA"
			return p.ch.SendSample(p.ctx, p.sample)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := newProofLinkPair(t)
			p.reach(t, row.stage)
			proofLinkErr(t, row.send(p), errLinkPeer)
			var err error
			if row.stage == 1 {
				_, err = p.update.ReceiveAnswer(p.ctx)
			} else {
				_, err = p.update.ReceiveSample(p.ctx)
			}
			proofLinkErr(t, err, errLinkClosed)
		})
	}
}

func TestProofLinkRejectsForeignSocketCreator(t *testing.T) {
	for _, row := range []struct {
		name string
		call func(*UpdateLink, context.Context, func(uint64, uint64) bool) error
	}{
		{"send_grant", func(line *UpdateLink, ctx context.Context, verify func(uint64, uint64) bool) error {
			return line.SendGrant(ctx, proofLinkGrant(ServerRole), verify)
		}},
		{"verify_endpoint", (*UpdateLink).VerifyEndpoint},
	} {
		t.Run(row.name, func(t *testing.T) { checkProofLinkForeignSocketCreator(t, row.call) })
	}
}

func checkProofLinkForeignSocketCreator(t *testing.T, call func(*UpdateLink, context.Context, func(uint64, uint64) bool) error) {
	t.Helper()
	address := &net.UnixAddr{Name: filepath.Join(t.TempDir(), "listener"), Net: "unixpacket"}
	listener, err := net.ListenUnix(address.Net, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	proofLinkErr(t, listener.SetDeadline(time.Now().Add(8*time.Second)), nil)
	_, unused := proofLinkSocketFiles(t)
	_, ready := startProofLinkProcess(t, "park-connect:"+address.Name, unused)
	proofLinkReady(t, ready)
	socket, err := listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	link := &UpdateLink{proofLink: &proofLink{conn: socket}}
	verified := false
	err = call(link, proofLinkContext(t), func(uint64, uint64) bool {
		verified = true
		return true
	})
	proofLinkErr(t, err, errLinkPeer)
	if verified {
		t.Fatal("foreign credentials reached the process verifier")
	}
}

func TestProofLinkClosedWhileWaitingForGrant(t *testing.T) {
	p := newProofLinkPair(t)
	var calls probeCalls
	request := fixtureRequest(ServerRole, &calls)
	request.Channel = p.ch
	ctx, cancel := context.WithDeadline(t.Context(), request.HoldDeadline)
	defer cancel()
	result := make(chan Outcome, 1)
	go func() { result <- Run(ctx, ServerRole, request) }()
	waitForProofLinkRead(t)
	proofLinkErr(t, p.update.Close(), nil)
	select {
	case got := <-result:
		if got != Refused || calls.acquisitions != 0 {
			t.Fatal("closed proof line did not refuse before acquisition")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("proof program kept waiting for a grant after the line closed")
	}
}

func TestProofLinkExplicitClose(t *testing.T) {
	for _, side := range []string{"program", "updater"} {
		t.Run(side, func(t *testing.T) {
			p := newProofLinkPair(t)
			var peer *proofLink
			var observe func() error
			if side == "program" {
				p.reach(t, 1)
				peer = p.program.proofLink
				observe = func() error { _, err := p.update.ReceiveAnswer(p.ctx); return err }
			} else {
				p.reach(t, 2)
				peer = p.update.proofLink
				observe = func() error { _, err := p.ch.NextRequest(p.ctx); return err }
			}
			result := make(chan error, 1)
			go func() { result <- observe() }()
			waitForProofLinkRead(t)
			proofLinkErr(t, peer.Close(), nil)
			select {
			case err := <-result:
				proofLinkErr(t, err, errLinkClosed)
			case <-time.After(2 * time.Second):
				t.Fatal("closed peer left the link waiting")
			}
		})
	}
}
