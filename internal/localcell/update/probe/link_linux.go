package probe

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"slices"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/witwave-ai/witself/internal/localcell/update"
)

const maxLinkPacket = 32 << 10

type linkError string

func (err linkError) Error() string { return string(err) }

const (
	errLinkClosed linkError = "proof_link_closed"
	errLinkPacket linkError = "proof_link_packet"
	errLinkOrder  linkError = "proof_link_order"
	errLinkLimit  linkError = "proof_link_limit"
	errLinkPeer   linkError = "proof_link_peer"
)

type linkGrant struct {
	Binding [32]byte
	Expires time.Time
	Order   *[32]byte `json:",omitempty"`
}

type linkAnswer struct {
	Version                     uint16
	Binding                     [32]byte
	Network                     string
	Address                     string
	BackendPID, PostmasterStart int64
	Core, Sync                  int
	ReadOnly                    bool
}

type linkSample struct {
	Version                     uint16
	Binding                     [32]byte
	Round                       string
	Sequence                    uint64
	BackendPID, PostmasterStart int64
	ReadOnly                    bool
}

type linkPacket[T any] struct {
	Kind string `json:"kind"`
	Data T      `json:"data"`
}

var linkTurns = [...]string{"grant", "answer", "request", "sample"}

type proofLink struct {
	conn      *net.UnixConn
	file      *os.File
	mu        sync.Mutex
	turn      int
	binding   Binding
	migration [32]byte
}

// UpdateLink is the coordinator's end of a single proof attempt.
type UpdateLink struct {
	*proofLink
	dev, ino uint64
	answer   Answer
}

// ProgramLink owns the restricted program's end of a single proof attempt.
type ProgramLink struct{ *proofLink }

// NewLink returns the coordinator endpoint and the file to transfer to the launcher.
func NewLink() (*UpdateLink, *os.File, error) {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_SEQPACKET|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, nil, errLinkPeer
	}
	var stat unix.Stat_t
	if unix.Fstat(fds[1], &stat) != nil {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
		return nil, nil, errLinkPeer
	}
	local, err := OpenProgramLink(os.NewFile(uintptr(fds[0]), "proof endpoint"), Binding{})
	if err != nil {
		_ = unix.Close(fds[1])
		return nil, nil, err
	}
	return &UpdateLink{proofLink: local.proofLink, dev: uint64(stat.Dev), ino: stat.Ino}, os.NewFile(uintptr(fds[1]), "proof endpoint"), nil
}

// OpenProgramLink takes ownership, retaining the original fd for the launch check.
func OpenProgramLink(file *os.File, expected Binding) (*ProgramLink, error) {
	if file == nil {
		return nil, errLinkPeer
	}
	unix.CloseOnExec(int(file.Fd()))
	conn, err := net.FileConn(file)
	if err == nil {
		if socket, ok := conn.(*net.UnixConn); ok && socket.LocalAddr().Network() == "unixpacket" &&
			socket.LocalAddr().String() == "@" && socket.RemoteAddr() != nil && socket.RemoteAddr().String() == "@" {
			return &ProgramLink{&proofLink{conn: socket, file: file, binding: expected}}, nil
		}
		_ = conn.Close()
	}
	_ = file.Close()
	return nil, errLinkPeer
}

// Close ends the attempt and interrupts I/O at both ends.
func (l *proofLink) Close() error {
	_ = l.conn.Close()
	_ = l.file.Close()
	return nil
}

func (l *proofLink) fail(err error) error {
	_ = l.Close()
	return err
}

func (l *proofLink) run(ctx context.Context, operation func() error) error {
	deadline, bounded := ctx.Deadline()
	if !bounded {
		return errLinkLimit
	}
	if !l.mu.TryLock() {
		return l.fail(errLinkOrder)
	}
	defer l.mu.Unlock()
	if ctx.Err() != nil {
		return l.fail(errLinkLimit)
	}
	if l.conn.SetDeadline(deadline) != nil {
		return errLinkClosed
	}
	stop := interruptProbeWire(ctx, l.conn)
	err := operation()
	stop()
	switch {
	case ctx.Err() != nil || errors.Is(err, os.ErrDeadlineExceeded):
		return l.fail(errLinkLimit)
	case err == nil:
		return nil
	}
	if cause, ok := err.(linkError); ok {
		return l.fail(cause)
	}
	return l.fail(errLinkClosed)
}

func linkExchange[T any](ctx context.Context, l *proofLink, turn int, send bool, data *T, verify func() bool) error {
	return l.run(ctx, func() error {
		if l.turn != turn {
			return errLinkOrder
		}
		kind := linkTurns[turn]
		if send {
			if err := l.idle(); err != nil {
				return err
			}
		} else if err := readLinkPacket(l.conn, kind, data); err != nil {
			return err
		}
		if verify != nil && !verify() {
			return errLinkPeer
		}
		request, isRequest := any(*data).(HoldRequest)
		_, isMigration := any(*data).(update.MigrationAnswer)
		switch {
		case isMigration || (isRequest && request.Kind == RequestRelease && request.Round == ""):
			l.turn = len(linkTurns)
		case isRequest && (request.Kind != RequestSample || !validProofFingerprint(request.Round)):
			return errLinkPacket
		case turn == 3:
			l.turn = 2
		default:
			l.turn++
		}
		if send {
			if ctx.Err() != nil {
				return errLinkLimit
			}
			raw, err := json.Marshal(linkPacket[T]{kind, *data})
			if err != nil || len(raw) > maxLinkPacket {
				return errLinkPacket
			}
			_, err = l.conn.Write(raw)
			return err
		}
		return nil
	})
}

func readLinkPacket[T any](conn *net.UnixConn, kind string, data *T) error {
	var buf [maxLinkPacket]byte
	// Linux discards passed rights and sets MSG_CTRUNC with no control buffer.
	n, _, flags, _, err := conn.ReadMsgUnix(buf[:], nil)
	switch {
	case flags&(unix.MSG_TRUNC|unix.MSG_CTRUNC) != 0:
		return errLinkPacket
	case err != nil:
		return err
	case n == 0:
		return errLinkClosed
	}
	var packet linkPacket[T]
	decodeErr := json.Unmarshal(buf[:n], &packet)
	if packet.Kind != kind && slices.Contains(linkTurns[:], packet.Kind) {
		return errLinkOrder
	}
	canonical, err := json.Marshal(packet)
	if decodeErr != nil || err != nil || packet.Kind != kind || !bytes.Equal(buf[:n], canonical) {
		return errLinkPacket
	}
	*data = packet.Data
	return nil
}

func (l *proofLink) idle() error {
	raw, err := l.conn.SyscallConn()
	if err != nil {
		return errLinkClosed
	}
	var result error = errLinkClosed
	if raw.Control(func(fd uintptr) {
		var buf [1]byte
		n, _, flags, _, err := unix.Recvmsg(int(fd), buf[:], nil, unix.MSG_DONTWAIT|unix.MSG_PEEK)
		switch {
		case err == unix.EAGAIN:
			result = nil
		case flags&unix.MSG_CTRUNC != 0:
			result = errLinkPacket
		case n > 0:
			result = errLinkOrder
		}
	}) != nil {
		return errLinkClosed
	}
	return result
}
func bindingDigest(b Binding) [32]byte { return sha256.Sum256(fmt.Appendf(nil, "%#v", b)) }

// VerifyEndpoint checks the peer before a grant without advancing the exchange.
func (l *UpdateLink) VerifyEndpoint(ctx context.Context, verify func(dev, ino uint64) bool) error {
	return l.run(ctx, func() error {
		if l.turn != 0 {
			return errLinkOrder
		}
		if err := l.idle(); err != nil {
			return err
		}
		if !l.verifyEndpoint(verify) {
			return errLinkPeer
		}
		return nil
	})
}

// SendGrant checks the pair creator and then the launched child's ownership
// of the endpoint through the launcher's verifier.
func (l *UpdateLink) SendGrant(ctx context.Context, grant Grant, verify func(dev, ino uint64) bool) error {
	if grant.Binding.Process.Role == MigratorRole {
		return l.fail(errLinkPeer)
	}
	return l.sendGrant(ctx, grant, nil, verify)
}

// SendMigrationGrant commits the authorized attempt to its migration order.
func (l *UpdateLink) SendMigrationGrant(ctx context.Context, grant Grant, order update.MigrationOrder, verify func(dev, ino uint64) bool) error {
	if grant.Binding.Process.Role != MigratorRole || order.Binding == ([32]byte{}) || !order.Valid() {
		return l.fail(errLinkPeer)
	}
	return l.sendGrant(ctx, grant, &order.Binding, verify)
}

func (l *UpdateLink) sendGrant(ctx context.Context, grant Grant, order *[32]byte, verify func(dev, ino uint64) bool) error {
	wire := linkGrant{bindingDigest(grant.Binding), grant.Expires, order}
	return linkExchange(ctx, l.proofLink, 0, true, &wire, func() bool {
		l.binding = grant.Binding
		if order != nil {
			l.migration = *order
		}
		return l.verifyEndpoint(verify)
	})
}

func (l *UpdateLink) verifyEndpoint(verify func(dev, ino uint64) bool) bool {
	raw, err := l.conn.SyscallConn()
	if err != nil || verify == nil {
		return false
	}
	var cred *unix.Ucred
	if raw.Control(func(fd uintptr) { cred, _ = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) }) != nil {
		return false
	}
	return cred != nil && int(cred.Pid) == os.Getpid() && int(cred.Uid) == os.Geteuid() && int(cred.Gid) == os.Getegid() && verify(l.dev, l.ino)
}

// Channel provides the operations used by Run.
func (l *ProgramLink) Channel() Channel {
	return Channel{l.takeGrant, l.checkCurrent, l.sendAnswer, l.nextRequest, l.sendSample}
}

func (l *ProgramLink) takeGrant(ctx context.Context) (Grant, error) {
	return l.takeBoundGrant(ctx, nil)
}

func (l *ProgramLink) takeBoundGrant(ctx context.Context, order *[32]byte) (Grant, error) {
	var wire linkGrant
	err := linkExchange(ctx, l.proofLink, 0, false, &wire, func() bool {
		return wire.Binding == bindingDigest(l.binding) && ((order == nil && wire.Order == nil) ||
			(order != nil && wire.Order != nil && *order == *wire.Order))
	})
	return Grant{l.binding, wire.Expires}, err
}

func (l *ProgramLink) sendMigrationAnswer(ctx context.Context, order update.MigrationOrder, answer update.MigrationAnswer) error {
	return linkExchange(ctx, l.proofLink, 1, true, &answer, func() bool {
		return l.binding.Process.Role == MigratorRole && answer.Binding == order.Binding &&
			answer.MigrationRange == order.MigrationRange && answer.Account == update.MigrationAccountFingerprint(order.Account) &&
			answer.PostmasterStart == order.PostmasterStart
	})
}

// ReceiveMigrationAnswer reads the one response authorized by the grant.
func (l *UpdateLink) ReceiveMigrationAnswer(ctx context.Context) (update.MigrationAnswer, error) {
	var answer update.MigrationAnswer
	err := linkExchange(ctx, l.proofLink, 1, false, &answer, func() bool {
		return l.binding.Process.Role == MigratorRole && answer.Binding == l.migration &&
			answer.Valid() && update.ValidDigest(answer.Account)
	})
	if err != nil {
		return update.MigrationAnswer{}, err
	}
	return answer, nil
}

func (l *ProgramLink) checkCurrent(ctx context.Context, binding Binding) bool {
	current := false
	err := l.run(ctx, func() error {
		current = l.turn == 1 && binding == l.binding
		if current {
			return l.idle()
		}
		return nil
	})
	return current && err == nil
}

// SendRequest requests one sample or releases the program.
func (l *UpdateLink) SendRequest(ctx context.Context, request HoldRequest) error {
	return linkExchange(ctx, l.proofLink, 2, true, &request, nil)
}

func (l *ProgramLink) nextRequest(ctx context.Context) (HoldRequest, error) {
	var request HoldRequest
	err := linkExchange(ctx, l.proofLink, 2, false, &request, nil)
	return request, err
}
func (w linkAnswer) answer(b Binding, address string) Answer {
	c := b.Candidate
	return Answer{w.Version, b, b.Process, Proof{c.Identity, c.Marker, Peer{w.Network, address}, c.Database, c.Role, c.Role,
		w.ReadOnly, w.BackendPID, w.PostmasterStart, w.Core, w.Sync, c.DefaultAccount}}
}

func (w linkSample) sample(b Binding) Sample {
	c := b.Candidate
	return Sample{Version: w.Version, Binding: b, Round: w.Round, Sequence: w.Sequence, BackendPID: w.BackendPID,
		PostmasterStart: w.PostmasterStart, Marker: c.Marker, Database: c.Database, Role: c.Role,
		SessionRole: c.Role, ReadOnly: w.ReadOnly}
}

func linkNetwork(network string) bool {
	return network == "unix" || network == "tcp" || network == "pipe"
}

func (l *ProgramLink) sendAnswer(ctx context.Context, answer Answer) error {
	v, peer := answer.Proof, answer.Proof.Peer
	wire := linkAnswer{answer.Version, bindingDigest(answer.Binding), peer.Network, AddressFingerprint(peer.Address),
		v.BackendPID, v.PostmasterStart, v.Core, v.Sync, v.ReadOnly}
	return linkExchange(ctx, l.proofLink, 1, true, &wire, func() bool {
		return linkNetwork(peer.Network) && answer == wire.answer(l.binding, peer.Address)
	})
}

// ReceiveAnswer preserves the observed address as a base64url SHA-256 fingerprint.
func (l *UpdateLink) ReceiveAnswer(ctx context.Context) (Answer, error) {
	var wire linkAnswer
	var answer Answer
	err := linkExchange(ctx, l.proofLink, 1, false, &wire, func() bool {
		if wire.Binding != bindingDigest(l.binding) || !linkNetwork(wire.Network) || !validProofFingerprint(wire.Address) {
			return false
		}
		answer = wire.answer(l.binding, wire.Address)
		l.answer = answer
		return true
	})
	if err != nil {
		return Answer{}, err
	}
	return answer, nil
}

func (l *UpdateLink) switchReady(answer Answer) bool {
	if l == nil || l.proofLink == nil || !l.mu.TryLock() {
		return false
	}
	defer l.mu.Unlock()
	return l.turn == 2 && l.answer == answer && l.idle() == nil
}

func (l *ProgramLink) sendSample(ctx context.Context, sample Sample) error {
	wire := linkSample{sample.Version, bindingDigest(sample.Binding), sample.Round,
		sample.Sequence, sample.BackendPID, sample.PostmasterStart, sample.ReadOnly}
	return linkExchange(ctx, l.proofLink, 3, true, &wire, func() bool { return sample == wire.sample(l.binding) })
}

// ReceiveSample reads the response to the outstanding sample request.
func (l *UpdateLink) ReceiveSample(ctx context.Context) (Sample, error) {
	var wire linkSample
	err := linkExchange(ctx, l.proofLink, 3, false, &wire, func() bool { return wire.Binding == bindingDigest(l.binding) })
	if err != nil {
		return Sample{}, err
	}
	return wire.sample(l.binding), nil
}
