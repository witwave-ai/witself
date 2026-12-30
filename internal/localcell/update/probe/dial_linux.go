//go:build linux

package probe

import (
	"bufio"
	"context"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"
	"golang.org/x/sys/unix"
)

// DialInput binds acquisition to the independently recorded candidate and
// postmaster. Directory is borrowed. PostmasterStart is in Unix microseconds.
type DialInput struct {
	Directory          *os.File
	Socket             string
	Candidate          string
	Database, User     string
	Password           []byte
	Marker             Marker
	PostmasterPID      int
	PostmasterCreation string
	PostmasterStart    int64
}

type probeDialError string

func (e probeDialError) Error() string { return string(e) }

const errProbeDial = probeDialError("update probe: candidate session unavailable")
const migrationOwner = "witself_sync_owner"

// Dial supplies one acquisition attempt, including an attempt that fails.
// The restricted program's environment must remain fixed during acquisition.
func Dial(in DialInput) func(context.Context) (Session, error) {
	var remaining atomic.Pointer[string]
	password := string(in.Password)
	remaining.Store(&password)
	in.Password = nil
	return func(ctx context.Context) (Session, error) {
		password := remaining.Swap(nil)
		if password == nil {
			return Session{}, errProbeDial
		}
		return dialProbe(ctx, in, *password)
	}
}

func dialProbe(ctx context.Context, in DialInput, password string) (Session, error) {
	if ctx.Err() != nil {
		return Session{}, errProbeDial
	}
	config, err := probeConfig(in, password)
	if err != nil {
		return Session{}, err
	}
	config.MaxProtocolMessageBodyLen = 4096
	var attempted atomic.Bool
	var conn net.Conn
	var reader *bufio.Reader
	defer func() {
		if conn != nil {
			_ = conn.Close()
		}
	}()
	dial := config.DialFunc
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if !attempted.CompareAndSwap(false, true) {
			return nil, errProbeDial
		}
		socket, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		conn = socket
		reader = bufio.NewReader(socket)
		return probeStartupConn{socket}, nil
	}
	config.BuildFrontend = func(_ io.Reader, writer io.Writer) *pgproto3.Frontend {
		return pgproto3.NewFrontend(probeStartupReader{reader}, writer)
	}
	pg, err := pgconn.ConnectConfig(ctx, &config.Config)
	if err != nil || ctx.Err() != nil || !probeBackend(in, pg) {
		return Session{}, errProbeDial
	}
	// SyncConn can query and cancel. Our startup reader leaves any tail in reader.
	handoff, err := pg.Hijack()
	if err != nil || handoff.Frontend.ReadBufferLen() != 0 || ctx.Err() != nil {
		return Session{}, errProbeDial
	}
	remote := handoff.Conn.RemoteAddr()
	session := Session{
		Conn: probeBufferedConn{conn, reader},
		Retained: Retained{
			Candidate: in.Candidate, Peer: Peer{Network: remote.Network(), Address: remote.String()},
			BackendPID: int64(pg.PID()), PostmasterStart: in.PostmasterStart,
		},
	}
	conn = nil
	return session, nil
}

func probeConfig(in DialInput, password string) (*pgx.ConnConfig, error) {
	for _, entry := range os.Environ() {
		if strings.HasPrefix(entry, "PG") {
			return nil, probeDialError("update probe: PostgreSQL environment is not isolated")
		}
	}
	if in.Directory == nil || in.Candidate == "" || !in.Marker.valid() ||
		in.Database == "" || in.User == "" || password == "" || strings.ContainsRune(password, 0) ||
		strings.ContainsRune(in.Database, 0) || strings.ContainsRune(in.User, 0) ||
		in.PostmasterPID <= 0 || in.PostmasterCreation == "" || in.PostmasterStart <= 0 {
		return nil, errProbeDial
	}
	portText, ok := strings.CutPrefix(in.Socket, ".s.PGSQL.")
	port, err := strconv.ParseUint(portText, 10, 16)
	if !ok || err != nil || port == 0 || strconv.FormatUint(port, 10) != portText {
		return nil, errProbeDial
	}
	const host = "/proc/self/fd"
	config, err := pgx.ParseConfig(probeConnString(in, host, portText))
	const placeholder = "unused"
	const auth = "password,md5,scram-sha-256"
	if err != nil || config.Host != host || uint64(config.Port) != port ||
		config.User != in.User || config.Database != in.Database || config.Password != placeholder ||
		config.TLSConfig != nil || len(config.Fallbacks) != 0 || config.SSLCertMode != "disable" ||
		config.SSLNegotiation != "postgres" || config.ChannelBinding != "disable" || config.RequireAuth != auth ||
		config.MinProtocolVersion != "3.0" || config.MaxProtocolVersion != "3.0" ||
		config.ConnectTimeout != 0 || len(config.RuntimeParams) != 0 ||
		config.KerberosSrvName != "" || config.KerberosSpn != "" || config.OAuthTokenProvider != nil ||
		config.ValidateConnect != nil || config.AfterConnect != nil || config.AfterNetConnect != nil ||
		config.OnNotice != nil || config.OnNotification != nil {
		return nil, errProbeDial
	}
	config.Password = password
	config.LookupFunc = nil // Absolute Unix host; no name lookup is available.
	_, target := pgconn.NetworkAddress(host, uint16(port))
	config.DialFunc = func(ctx context.Context, n, a string) (net.Conn, error) {
		if n != "unix" || a != target || ctx.Err() != nil {
			return nil, errProbeDial
		}
		uid := uint32(os.Geteuid())
		fd := probeSocket(in.Directory, in.Socket, uid)
		if fd < 0 {
			return nil, errProbeDial
		}
		defer func() { _ = unix.Close(fd) }()
		var dialer net.Dialer
		socket, err := dialer.DialContext(ctx, "unix", "/proc/self/fd/"+strconv.Itoa(fd))
		if err != nil {
			return nil, errProbeDial
		}
		if !probePeer(socket.(*net.UnixConn), in.PostmasterPID, uid) || !probePostmaster(in, uid) {
			_ = socket.Close()
			return nil, errProbeDial
		}
		return socket, nil
	}
	return config, nil
}

func probeBackend(in DialInput, pg *pgconn.PgConn) bool {
	uid := uint32(os.Geteuid())
	parent, _ := probeProcess(int(pg.PID()), uid)
	return parent == in.PostmasterPID && probePostmaster(in, uid) && pg.TxStatus() == 'I'
}

func migrationConfig(attempt context.Context, in DialInput, once bool) (*pgx.ConnConfig, error) {
	if in.User != migrationLogin {
		return nil, errProbeDial
	}
	config, err := probeConfig(in, string(in.Password))
	if err != nil {
		return nil, err
	}
	config.RuntimeParams["role"] = migrationOwner
	config.RuntimeParams["search_path"] = "public"
	deadline, bounded := attempt.Deadline()
	var dialed atomic.Bool
	dial := config.DialFunc
	config.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if !bounded || attempt.Err() != nil || (once && !dialed.CompareAndSwap(false, true)) {
			return nil, errProbeDial
		}
		ctx, cancel := context.WithDeadline(ctx, deadline)
		defer cancel()
		socket, err := dial(ctx, network, address)
		if err == nil && socket.SetDeadline(deadline) != nil {
			_ = socket.Close()
			return nil, errProbeDial
		}
		return socket, err
	}
	config.ValidateConnect = func(_ context.Context, pg *pgconn.PgConn) error {
		if attempt.Err() != nil || !probeBackend(in, pg) || pg.Conn().SetDeadline(time.Time{}) != nil {
			return errProbeDial
		}
		return nil
	}
	return config, nil
}

func probeConnString(in DialInput, host, port string) string {
	quote := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	// ParseConfig treats even an empty service key as a service file lookup.
	// A nonempty placeholder keeps it from opening any password file.
	return "host=" + host + " port=" + port + " user='" + quote.Replace(in.User) +
		"' dbname='" + quote.Replace(in.Database) + "' password=unused passfile='' servicefile=''" +
		" sslmode=disable sslcertmode=disable sslnegotiation=postgres sslrootcert='' sslcert='' sslkey='' sslpassword=''" +
		" target_session_attrs=any connect_timeout=0 min_protocol_version=3.0 max_protocol_version=3.0" +
		" channel_binding=disable require_auth=password,md5,scram-sha-256 krbsrvname='' krbspn=''"
}

func probeSocket(directory *os.File, name string, uid uint32) int {
	raw, err := directory.SyscallConn()
	if err != nil {
		return -1
	}
	fd := -1
	err = raw.Control(func(dir uintptr) {
		stat, ok := probeNode(int(dir), unix.S_IFDIR, uid)
		if !ok || stat.Mode&0o077 != 0 {
			return
		}
		socket, err := unix.Openat(int(dir), name, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if err != nil {
			return
		}
		if _, ok := probeNode(socket, unix.S_IFSOCK, uid); !ok {
			_ = unix.Close(socket)
			return
		}
		fd = socket
	})
	if err != nil {
		return -1
	}
	return fd
}

func probeNode(fd int, kind, uid uint32) (stat unix.Stat_t, ok bool) {
	err := unix.Fstat(fd, &stat)
	return stat, err == nil && stat.Mode&unix.S_IFMT == kind && stat.Uid == uid
}

func probePeer(socket *net.UnixConn, pid int, uid uint32) bool {
	rc, err := socket.SyscallConn()
	if err != nil {
		return false
	}
	var peer *unix.Ucred
	var peerErr error
	err = rc.Control(func(fd uintptr) { peer, peerErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED) })
	return err == nil && peerErr == nil && peer != nil && peer.Uid == uid && int(peer.Pid) == pid
}

func probePostmaster(in DialInput, uid uint32) bool {
	_, start := probeProcess(in.PostmasterPID, uid)
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	bootID := strings.TrimSpace(string(boot))
	return start != "" && err == nil && bootID != "" && in.PostmasterCreation == "linux:"+bootID+":"+start
}

func probeProcess(pid int, uid uint32) (parent int, start string) {
	if pid <= 0 {
		return 0, ""
	}
	proc, err := os.OpenRoot("/proc/" + strconv.Itoa(pid))
	if err != nil {
		return 0, ""
	}
	defer func() { _ = proc.Close() }()
	info, err := proc.Stat(".")
	if err != nil || info.Sys().(*syscall.Stat_t).Uid != uid {
		return 0, ""
	}
	data, err := proc.ReadFile("stat")
	end := strings.LastIndexByte(string(data), ')')
	if err != nil || end < 0 {
		return 0, ""
	}
	// After the command name: state (3), parent (4) and start ticks (22).
	fields := strings.Fields(string(data[end+1:]))
	if len(fields) < 20 || fields[0] == "Z" || fields[0] == "X" {
		return 0, ""
	}
	parent, err = strconv.Atoi(fields[1])
	ticks, tickErr := strconv.ParseUint(fields[19], 10, 64)
	if err != nil || tickErr != nil || ticks == 0 {
		return 0, ""
	}
	return parent, fields[19]
}

type probeStartupConn struct{ net.Conn }

func (probeStartupConn) Read([]byte) (int, error) { return 0, os.ErrDeadlineExceeded }

type probeStartupReader struct{ io.Reader }

func (r probeStartupReader) Read(p []byte) (int, error) {
	return r.Reader.Read(p[:min(1, len(p))])
}

type probeBufferedConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c probeBufferedConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
