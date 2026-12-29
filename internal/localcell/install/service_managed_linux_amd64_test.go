package install

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/id"
	"github.com/witwave-ai/witself/internal/local"
	"github.com/witwave-ai/witself/internal/localcell"
	"github.com/witwave-ai/witself/internal/localcell/trust"
	"golang.org/x/sys/unix"
)

// This test-only overlay exposes just a fixed aggregate through the existing
// maintenance command. No password, bearer or token hash enters the test.
func buildServiceRows(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	replace := map[string]string{}
	for path, extra := range map[string]string{
		"../commands.go": `
func (c *Cell) ServiceTestRows(ctx context.Context, m *Manifest) (string,error) {
 return c.psql(ctx,m,"SELECT string_agg(id, ',' ORDER BY id) FROM tokens HAVING count(*)=3 AND count(*) FILTER (WHERE kind='operator' AND display_name='owner')=1 AND count(*) FILTER (WHERE kind='agent')=1 AND count(*) FILTER (WHERE kind='operator' AND display_name='local service health')=1")
}
`,
		"service_managed_linux_amd64_test.go": `
func TestServiceTokenRows(t *testing.T) {
 ctx,cancel:=context.WithTimeout(t.Context(),time.Minute)
 defer cancel()
 root:=os.Getenv("LC_ROW_ROOT")
 d:=serviceDescriptor(t,root)
 g,err:=trust.LoadGeneration(root,os.Getenv("LC_ROW_GENERATION"))
 removeMust(t,err)
 cfg,err:=configuration(root,g)
 removeMust(t,err)
 cell,err:=localcell.New(cfg)
 removeMust(t,err)
 i,err:=cell.Inspect(ctx)
 if err!=nil || i.Manifest==nil || i.Manifest.InstallationID!=d.InstallationID { t.Fatal("manifest unavailable") }
 rows,err:=cell.ServiceTestRows(ctx,i.Manifest)
 if err!=nil || len(strings.Split(rows,","))!=3 { t.Fatal("unexpected service token rows") }
 fixtureWrite(t,os.Getenv("LC_ROW_RESULT"),[]byte(rows))
}
`,
	} {
		original, err := filepath.Abs(path)
		removeMust(t, err)
		out := filepath.Join(dir, filepath.Base(path))
		fixtureWrite(t, out, append(fixtureBytes(t, path), extra...))
		replace[original] = out
	}
	data, err := json.Marshal(map[string]any{"Replace": replace})
	removeMust(t, err)
	overlay := filepath.Join(dir, "overlay.json")
	fixtureWrite(t, overlay, data)
	program := filepath.Join(dir, "rows")
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if exec.CommandContext(ctx, "go", "test", "-c", "-overlay="+overlay, "-o", program, ".").Run() != nil {
		t.Fatal("cannot build row proof")
	}
	return program
}

type managedReceipt struct {
	Operation, Outcome, Reason, Message, State, Endpoint string
	InstallationID                                       string `json:"installation_id"`
	SignIn                                               string `json:"sign_in"`
	Ready                                                bool
}

type managedService struct {
	t                               *testing.T
	cli, rows, root, id, unit, link string
	cell                            *localcell.Cell
	activation                      trust.ActivationReceipt
	descriptor                      localcell.ServiceDescriptor
	control                         os.FileInfo
	ids                             []byte
	children                        []int
	removed                         bool
}

func (s *managedService) command(code int, args ...string) []byte {
	s.t.Helper()
	ctx, cancel := context.WithTimeout(s.t.Context(), 8*time.Minute)
	defer cancel()
	if len(args) >= 2 && args[0] == "local" && args[1] == "status" {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeout(ctx, 30*time.Second)
		defer stop()
	}
	cmd := exec.CommandContext(ctx, s.cli, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if ctx.Err() != nil || cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || (err == nil) != (code == 0) || args[0] == "local" && stderr.Len() != 0 {
		s.t.Fatalf("%s %s command failed or returned unexpected exit", args[0], args[1])
	}
	return raw
}

func (s *managedService) local(code int, verb string, args ...string) managedReceipt {
	s.t.Helper()
	raw := s.command(code, append([]string{"local", verb, "--root", s.root}, args...)...)
	id := s.id
	if verb == "remove" {
		id = "" // its caller already named the installation
	}
	var r managedReceipt
	if bytes.Count(raw, []byte("\n")) != 1 || json.Unmarshal(raw, &r) != nil || r.Operation != verb || r.InstallationID != id || (code == 0) != (r.Outcome == "succeeded") {
		s.t.Fatalf("invalid %s receipt", verb)
	}
	return r
}

func managedAbsent(t *testing.T, paths ...string) {
	t.Helper()
	for _, path := range paths {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unexpected root, unit or enable link")
		}
	}
}

func (s *managedService) cleanup() {
	t := s.t
	if !s.removed {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		if s.id == "" {
			if state, err := Status(ctx, s.root); err == nil {
				s.id = state.InstallationID
			}
		}
		if s.id != "" {
			cmd := exec.CommandContext(ctx, s.cli, "local", "remove", "--root", s.root, "--installation-id", s.id, "--account", "test")
			if cmd.Run() != nil {
				t.Error("managed cleanup failed")
			}
		}
	}
	for _, fd := range s.children {
		if managedAlive(t, fd) {
			t.Error("recorded child survived cleanup")
		}
		_ = unix.Close(fd)
	}
	for _, path := range []string{s.root, s.unit, s.link} {
		if path == "" {
			continue
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Error("managed installation residue")
		}
	}
	managedPaths(t, s.root)
}

func managedPaths(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	removeMust(t, err)
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		dir := filepath.Join("/proc", entry.Name())
		i, err := os.Stat(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		removeMust(t, err)
		if i.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			continue
		}
		for _, name := range []string{"exe", "cwd"} {
			target, err := os.Readlink(filepath.Join(dir, name))
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
				continue
			}
			if errors.Is(err, os.ErrPermission) {
				// The login's own helpers hide their links, never their arguments.
				raw, err := os.ReadFile(filepath.Join(dir, "cmdline"))
				if err == nil && bytes.Contains(raw, []byte(root)) {
					t.Error("process still uses removed installation")
				}
				continue
			}
			if err != nil {
				t.Fatal("cannot check same-user process path")
			}
			target = strings.TrimSuffix(target, " (deleted)")
			if target == root || strings.HasPrefix(target, root+"/") {
				t.Error("process still uses removed installation")
			}
		}
	}
}

func managedAlive(t *testing.T, fd int) bool {
	t.Helper()
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	n, err := unix.Poll(poll, 0)
	if err != nil || n > 0 && poll[0].Revents&unix.POLLIN == 0 {
		t.Fatal("cannot prove recorded process identity")
	}
	return n == 0
}

func (s *managedService) childrenLive(want bool) {
	s.t.Helper()
	if len(s.children) < 3 {
		s.t.Fatal("missing process identities")
	}
	for _, fd := range s.children[len(s.children)-3:] {
		if managedAlive(s.t, fd) != want {
			s.t.Fatalf("recorded child liveness, want %t", want)
		}
	}
}

func (s *managedService) recordChildren(ctx context.Context) {
	t := s.t
	i, err := s.cell.Inspect(ctx)
	removeMust(t, err)
	for _, name := range []string{"postgres", "server", "worker"} {
		p := i.Processes[name]
		if p.PID <= 1 || !p.Alive || !p.Matches {
			t.Fatal("missing live recorded " + name)
		}
		fd, err := unix.PidfdOpen(p.PID, 0)
		removeMust(t, err)
		s.children = append(s.children, fd)
		current, err := s.cell.Inspect(ctx)
		if err != nil || current.Processes[name] != p {
			t.Fatal("recorded process changed during proof")
		}
	}
	s.childrenLive(true)
}

func (s *managedService) host(pid int, repeat bool) {
	t := s.t
	serviceLease(t, s.root, pid, s.id)
	if socketPeer(t.Context(), s.root) != pid {
		t.Fatal("wrong live host")
	}
	path := filepath.Join("/proc", strconv.Itoa(pid), "exe")
	target, err := os.Readlink(path)
	if err != nil || target != s.activation.Host {
		t.Fatal("wrong host executable")
	}
	f, err := os.Open(path)
	removeMust(t, err)
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	removeMust(t, err)
	stat := info.Sys().(*syscall.Stat_t)
	sum := sha256.New()
	n, err := io.Copy(sum, f)
	removeMust(t, err)
	if (trust.HostIdentity{Device: stat.Dev, Inode: stat.Ino, Size: n, Digest: hex.EncodeToString(sum.Sum(nil))}) != s.activation.Identity {
		t.Fatal("running image differs from activation")
	}
	d := serviceDescriptor(t, s.root)
	secret, err := os.Lstat(filepath.Join(s.root, "service/control.secret"))
	removeMust(t, err)
	entry := filepath.Join(s.root, "witself-service-host")
	if !secret.Mode().IsRegular() || d.InstallationID != s.id || d.Adapter != "systemd-user" || d.Payload.Args == nil || len(d.Payload.Args) != 0 || d.Payload.Host != entry || d.Payload.Generation != s.id+"-1" || d.DesiredState != "running" || d.Faulted {
		t.Fatal("wrong service descriptor")
	}
	if string(fixtureBytes(t, filepath.Join(filepath.Dir(path), "cmdline"))) != entry+"\x00" {
		t.Fatal("systemd did not start the host through the installation entry")
	}
	if s.control != nil {
		want := s.descriptor
		if !repeat {
			want.Revision++
		}
		if !reflect.DeepEqual(d, want) || !os.SameFile(secret, s.control) {
			t.Fatal("descriptor revision, identity or control file changed")
		}
	}
	s.descriptor, s.control = d, secret
}

func (s *managedService) route() string {
	var route local.Route
	if json.Unmarshal(s.command(0, "account", "route", "show", "test"), &route) != nil || route.Kind != "local" {
		s.t.Fatal("invalid saved route")
	}
	return route.Endpoint
}

func (s *managedService) running() managedReceipt {
	ctx, cancel := context.WithTimeout(s.t.Context(), time.Minute)
	defer cancel()
	var state managedReceipt
	serviceWait(ctx, s.t, "current endpoint", func() bool {
		state = s.local(0, "status")
		return state.State != "busy"
	})
	if state.State != "running" || !state.Ready || state.Endpoint == "" {
		s.t.Fatal("current endpoint unavailable")
	}
	return state
}

func (s *managedService) use(previous, value string) {
	t := s.t
	current := s.running()
	if s.route() != current.Endpoint {
		t.Fatal("refusing to exercise stale route")
	}
	if !bytes.Contains(s.command(0, "realm", "list", "--account", "test", "--json"), []byte("default")) {
		t.Fatal("operator realm unavailable")
	}
	flags := []string{"--account", "test", "--realm", "default", "--agent", "default", "--json", "test/service"}
	get := func(want string) {
		if !bytes.Contains(s.command(0, append([]string{"fact", "get"}, flags...)...), []byte(want)) {
			t.Fatal("agent fact not persisted")
		}
	}
	if previous != "" {
		get(previous)
	}
	s.command(0, append(append([]string{"fact", "set"}, flags...), value)...)
	get(value)
	path := filepath.Join(t.TempDir(), "ids")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.rows, "-test.run=^TestServiceTokenRows$")
	cmd.Env = append(os.Environ(), "LC_ROW_ROOT="+s.root, "LC_ROW_GENERATION="+s.activation.Generation, "LC_ROW_RESULT="+path)
	if cmd.Run() != nil {
		t.Fatal("row proof failed")
	}
	rows := fixtureBytes(t, path)
	if len(rows) == 0 || s.ids != nil && !bytes.Equal(s.ids, rows) {
		t.Fatal("credential rows changed")
	}
	s.ids = rows
}

// launched starts the foreground host in its own process group.
func (s *managedService) launched() *exec.Cmd {
	t := s.t
	cmd := exec.Command(s.cli, "local", "start", "--root", s.root)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	t.Cleanup(func() {
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Signal(syscall.SIGINT)
			timer := time.AfterFunc(45*time.Second, func() { _ = cmd.Process.Kill() })
			_ = cmd.Wait()
			timer.Stop()
		}
	})
	removeMust(t, cmd.Start())
	return cmd
}

func (s *managedService) foreground() *exec.Cmd {
	t := s.t
	cmd := s.launched()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	serviceWait(ctx, t, "authenticated foreground health", func() bool {
		h, err := s.cell.Control(ctx, "health")
		return err == nil && h.Healthy && !h.WorkInFlight && h.State == "running" && h.DesiredState == "running" && h.Generation == s.activation.Generation
	})
	s.host(cmd.Process.Pid, false)
	return cmd
}

func (s *managedService) reap(cmd *exec.Cmd, kill bool) {
	t := s.t
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if kill {
		removeMust(t, cmd.Process.Signal(syscall.SIGKILL))
	} else {
		serviceWait(ctx, t, "idle host", func() bool {
			h, err := s.cell.Control(ctx, "observe")
			return err == nil && !h.WorkInFlight
		})
		removeMust(t, syscall.Kill(-cmd.Process.Pid, syscall.SIGINT))
	}
	timer := time.AfterFunc(45*time.Second, func() { _ = cmd.Process.Kill() })
	err := cmd.Wait()
	timer.Stop()
	if kill {
		if err == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatal("host was not killed")
		}
	} else if err != nil {
		t.Fatal("group interrupt was not clean")
	}
	serviceGuards(t, s.root, false, false)
	s.childrenLive(kill)
}

func managedJournal(t *testing.T, path string, before []byte) {
	t.Helper()
	after := fixtureBytes(t, path)
	if !bytes.HasPrefix(after, before) {
		t.Fatal("journal prefix changed")
	}
	stopping, stopped := false, false
	for line := range bytes.SplitSeq(bytes.TrimSpace(after[len(before):]), []byte("\n")) {
		var event struct{ Operation, Step, State string }
		removeMust(t, json.Unmarshal(line, &event))
		if event.Step != "operation" {
			continue
		}
		switch event.Operation + " " + event.State {
		case "stop started":
			stopping = true
		case "stop done":
			stopped = stopping
		case "start started":
			if !stopped {
				t.Fatal("start preceded survivor stop")
			}
			return
		}
	}
	t.Fatal("missing recovery order proof")
}

func (s *managedService) registered(repeat bool) (int, os.FileInfo, os.FileInfo) {
	t := s.t
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	pid := unitPID(ctx, s.id)
	if pid <= 1 {
		t.Fatal("unit is not active")
	}
	s.host(pid, repeat)
	unit, err := os.Lstat(s.unit)
	removeMust(t, err)
	link, err := os.Lstat(s.link)
	removeMust(t, err)
	want, err := localcell.RenderSystemdUserUnit(s.descriptor)
	removeMust(t, err)
	if !unit.Mode().IsRegular() || !bytes.Equal(want, fixtureBytes(t, s.unit)) || link.Mode()&os.ModeSymlink == 0 {
		t.Fatal("unit or link differs")
	}
	target, err := filepath.EvalSymlinks(s.link)
	if err != nil || target != s.unit {
		t.Fatal("wrong enable link target")
	}
	// With LoadState=loaded, Inspect checks the actual bus ExecStart path and
	// full argv against our descriptor (which has an empty argument array).
	show := unitShow(ctx, s.id, "LoadState")
	if show == nil {
		t.Fatal("no manager tool")
	}
	raw, err := show.Output()
	if err != nil || string(raw) != "LoadState=loaded\n" {
		t.Fatal("missing loaded unit")
	}
	obs, err := localcell.NewServiceAdapter().Inspect(ctx, s.descriptor)
	if err != nil || !obs.Available || !obs.Owned || !obs.Registered || unitPID(ctx, s.id) != pid {
		t.Fatal("loaded ExecStart proof failed")
	}
	return pid, unit, link
}

func (s *managedService) exercise() {
	t := s.t
	ctx := t.Context()
	first := s.foreground()
	s.recordChildren(ctx)
	s.use("", "first-service")
	busy := s.local(1, "register")
	if busy.Outcome != "refused" || busy.Reason != "busy" {
		t.Fatal("registration beside foreground was not refused")
	}
	managedAbsent(t, s.unit, s.link)
	s.reap(first, true)
	journal := filepath.Join(s.root, "journal/operations.jsonl")
	before := fixtureBytes(t, journal)
	second := s.foreground()
	managedJournal(t, journal, before)
	s.childrenLive(false)
	s.recordChildren(ctx)
	s.use("first-service", "second-service")
	s.reap(second, false)
	stopped := s.local(0, "status")
	if stopped.State != "stopped" || stopped.Endpoint != s.route() {
		t.Fatal("wrong stopped endpoint")
	}
	listener, err := net.Listen("tcp4", strings.TrimPrefix(stopped.Endpoint, "http://"))
	removeMust(t, err)
	var data atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			_ = c.SetReadDeadline(time.Now().Add(time.Second))
			var b [1]byte
			if n, _ := c.Read(b[:]); n != 0 {
				data.Store(true)
			}
			_ = c.Close()
		}
	}()
	defer func() {
		_ = listener.Close()
		<-done
		if data.Load() {
			t.Error("traffic sent to stale route")
		}
	}()
	r := s.local(0, "register")
	const warning = " The saved route was not changed. Before using this account, compare witself account route show NAME with this endpoint. If different, run witself account route set --local-endpoint URL NAME with this endpoint."
	if r.State != "running" || !r.Ready || r.Endpoint == "" || r.Endpoint == stopped.Endpoint || r.Message != "The unit is registered and healthy."+warning || s.route() != stopped.Endpoint || data.Load() {
		t.Fatal("registration changed route or failed to report moved endpoint")
	}
	pid, unit, link := s.registered(false)
	s.recordChildren(ctx)
	if s.running().Endpoint != r.Endpoint {
		t.Fatal("endpoint not confirmed")
	}
	s.command(0, "account", "route", "set", "--local-endpoint", r.Endpoint, "test")
	s.use("second-service", "registered-service")
	again := s.local(0, "register")
	if again.Message != "The unit was already registered and healthy."+warning || again.Endpoint != r.Endpoint || !again.Ready || again.State != "running" {
		t.Fatal("repeat registration not confirmed")
	}
	next, newUnit, newLink := s.registered(true)
	if next != pid || !os.SameFile(unit, newUnit) || !os.SameFile(link, newLink) || unit.ModTime() != newUnit.ModTime() || link.ModTime() != newLink.ModTime() {
		t.Fatal("repeat changed host or unit")
	}
	s.childrenLive(true)
	s.use("registered-service", "repeat-service")
	// The manager can stop the unit. It stays enabled, and register starts it.
	s.manager(ctx, "stop")
	if unitPID(ctx, s.id) != 0 {
		t.Fatal("stopped unit still active")
	}
	s.childrenLive(false)
	if link, err := os.Readlink(s.link); err != nil || link == "" {
		t.Fatal("stopping disabled the unit")
	}
	if resumed := s.local(0, "register"); resumed.Message != "The unit is registered and healthy."+warning || !resumed.Ready {
		t.Fatal("stopped unit not started again")
	}
	if next, _, _ := s.registered(false); next == pid {
		t.Fatal("stopped host came back")
	}
	s.recordChildren(ctx)
}

// manager starts or stops the unit as the manager itself would.
func (s *managedService) manager(ctx context.Context, verb string) {
	s.t.Helper()
	show := unitShow(ctx, s.id, "LoadState")
	if show == nil {
		s.t.Fatal("no manager tool")
	}
	cmd := exec.CommandContext(ctx, show.Path, "--user", verb, filepath.Base(s.unit))
	cmd.Env = show.Env
	removeMust(s.t, cmd.Run())
}

func (s *managedService) blocked() {
	t := s.t
	path := filepath.Join(s.root, "service", "lease.json")
	removeMust(t, os.MkdirAll(path, 0700))
	defer func() { removeMust(t, os.Remove(path)) }()
	began := time.Now()
	r := s.local(1, "register")
	if time.Since(began) > 5*time.Minute/2 {
		t.Fatal("waited for a host that had already failed")
	}
	if r.Outcome != "failed" || r.Reason != "registered_unhealthy" && r.Reason != "registration_failed" {
		t.Fatal("manager success or unrelated failure accepted for blocked lease")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	serviceWait(ctx, t, "failed host exit", func() bool {
		cmd := unitShow(ctx, s.id, "ExecMainStatus")
		if cmd == nil {
			return false
		}
		out, err := cmd.Output()
		return err == nil && string(out) == "ExecMainStatus=8\n" && unitPID(ctx, s.id) == unitFailed
	})
	serviceGuards(t, s.root, false, false)
}

func (s *managedService) remove() managedReceipt {
	s.t.Helper()
	r := s.local(0, "remove", "--installation-id", s.id, "--account", "test")
	s.removed = true
	managedAbsent(s.t, s.root, s.unit, s.link)
	return r
}

func (s *managedService) removeBeforeStart(account local.Account, got Result) {
	t := s.t
	state, err := s.cell.Inspect(t.Context())
	if err != nil {
		t.Fatal("cannot inspect the installation before removal")
	}
	if state.Manifest == nil {
		t.Fatal("missing manifest before removal")
	}
	if state.Manifest.InstallationID != s.id {
		t.Fatal("manifest belongs to another installation")
	}
	if state.Manifest.AccountID != "" {
		t.Fatal("blocked start recorded a manifest account ID")
	}

	_, before, err := local.ResolveAccount("test")
	if err != nil || !reflect.DeepEqual(before, account) {
		t.Fatal("missing or incorrect binding before removal")
	}
	operator, err := local.TokenPath("test")
	if err != nil {
		t.Fatal("cannot locate the test operator file")
	}
	agent, err := local.AgentTokenPath("test", "default", "default")
	if err != nil {
		t.Fatal("cannot locate the test agent file")
	}
	// Check the two canonical fixture files directly. The sign-in readers
	// trim whitespace and can fall back to legacy paths.
	files := []struct {
		kind, path string
		token      Token
		info       os.FileInfo
		data       []byte
	}{
		{kind: "operator", path: operator, token: got.OperatorToken},
		{kind: "agent", path: agent, token: got.AgentToken},
	}
	for i := range files {
		f := &files[i]
		f.info, err = os.Lstat(f.path)
		if err != nil || f.info.Mode() != 0600 {
			t.Fatalf("missing or unsafe %s file before removal", f.kind)
		}
		f.data = fixtureBytes(t, f.path)
		if !bytes.Equal(f.data, []byte(f.token.Reveal()+"\n")) {
			t.Fatalf("incorrect %s file before removal", f.kind)
		}
	}

	r := s.remove()
	if r.SignIn != "kept" {
		t.Fatal("pre-start removal did not report a kept sign-in")
	}
	if r.Message != "The cell could no longer name its account, so the sign-in was kept. If it was this installation's, delete it with witself account forget." {
		t.Fatal("pre-start removal omitted the missing account ID explanation or forget advice")
	}
	_, after, err := local.ResolveAccount("test")
	if err != nil || !reflect.DeepEqual(after, before) {
		t.Fatal("pre-start removal changed the saved binding")
	}
	for _, f := range files {
		info, err := os.Lstat(f.path)
		if err != nil || !os.SameFile(info, f.info) || info.Mode() != f.info.Mode() || !bytes.Equal(fixtureBytes(t, f.path), f.data) {
			t.Fatalf("pre-start removal changed the %s file", f.kind)
		}
	}

	s.command(0, "account", "forget", "--account", "test", "--yes")
	for _, f := range files {
		if _, err := os.Lstat(f.path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("cannot confirm forget removed the %s file", f.kind)
		}
	}
	if local.LocalSignInFree("test") != nil {
		t.Fatal("forget did not free the saved sign-in name")
	}
}

// managedPreflight proves that this host can run a real service, or skips.
func managedPreflight(t *testing.T) string {
	t.Helper()
	pg := os.Getenv("WITSELF_LOCALCELL_PGBIN")
	if pg == "" {
		_, _ = fmt.Fprintln(os.Stderr, "NOT RUN "+t.Name()+": no PostgreSQL binaries")
		t.Skip("no PostgreSQL binaries")
	}
	if !filepath.IsAbs(pg) {
		t.Fatal("absolute PostgreSQL directory required")
	}
	for _, name := range []string{"postgres", "pg_ctl", "psql", "initdb", "pg_controldata", "createdb"} {
		info, err := os.Stat(filepath.Join(pg, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			t.Fatal("missing PostgreSQL program")
		}
	}
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	t.Setenv("WITSELF_RUNTIME", "local")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	version, err := exec.CommandContext(ctx, filepath.Join(pg, "postgres"), "--version").Output()
	if err != nil || !bytes.Contains(version, []byte("PostgreSQL) 16.")) {
		t.Fatal("PostgreSQL 16 required")
	}
	prospective, err := id.New("lc")
	removeMust(t, err)
	temp := t.TempDir()
	generation := "stable-1-0000000000000001"
	d := localcell.ServiceDescriptor{Version: 1, InstallationID: prospective, UID: strconv.Itoa(os.Getuid()), Root: temp, Scope: "user", Adapter: "systemd-user", Runtime: "local", DesiredState: "running", ResourceProfile: "unconfigured", Revision: 1,
		Payload: localcell.ServicePayload{Generation: generation, Host: filepath.Join(temp, "payload", generation, "service_host/service_host/witself-service-host"), Args: []string{}}}
	plan, err := localcell.NewServiceAdapter().Plan(ctx, d)
	if errors.Is(err, localcell.ErrServiceManagerUnavailable) && ctx.Err() == nil {
		_, _ = fmt.Fprintln(os.Stderr, "NOT RUN "+t.Name()+": no user manager")
		t.Skip("no user manager")
	}
	if err != nil || !plan.Observation.Available || plan.Observation.Registered || plan.RequiredPrivilege != "user" || !reflect.DeepEqual(plan.Spec, d) {
		if advice := localcell.ServiceDirectoryFailure(err).Message(); advice != "" {
			t.Fatal("user manager preflight failed:", advice)
		}
		t.Fatal("user manager preflight failed")
	}
	return pg
}

// managedInstallation installs one cell below a private root and saves its
// sign-in. The cell is stopped and has no unit.
func managedInstallation(t *testing.T, req Request, cli, rows, config string) (s *managedService, account local.Account, got Result) {
	t.Helper()
	home := t.TempDir()
	removeMust(t, os.Chmod(home, 0700))
	t.Setenv("WITSELF_HOME", home)
	t.Setenv("DSH_HOME", t.TempDir())
	root, err := os.MkdirTemp("", "lc-svc-")
	removeMust(t, err)
	t.Cleanup(func() {
		if err := os.Remove(root); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Error("root cleanup incomplete")
		}
	})
	s = &managedService{t: t, root: root, cli: cli, rows: rows}
	t.Cleanup(s.cleanup)
	installReq := req
	installReq.Root = root
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	got, err = Install(ctx, installReq)
	if err != nil {
		t.Fatal("managed installation failed")
	}
	s.id = got.InstallationID
	label := "witself-cell-" + s.id + ".service"
	s.unit = filepath.Join(config, "systemd/user", label)
	s.link = filepath.Join(config, "systemd/user/default.target.wants", label)
	managedAbsent(t, s.unit, s.link)
	state := s.local(0, "status")
	if state.State != "stopped" || state.Endpoint == "" {
		t.Fatal("installation did not finish stopped")
	}
	account = local.Account{ID: got.AccountID, Route: &local.Route{Kind: "local", Endpoint: state.Endpoint}}
	removeMust(t, local.SaveLocalSignIn("test", account, got.OperatorToken.Reveal(), got.AgentToken.Reveal()))
	j, err := trust.InspectHandoff(ctx, root)
	if err != nil || len(j.Generations) != 1 {
		t.Fatal("activation not found")
	}
	for gen, record := range j.Generations {
		if record.State != "activated" || record.Receipt == nil || record.Receipt.Generation != gen || len(record.Receipt.Args) != 0 {
			t.Fatal("activation evidence missing")
		}
		s.activation = *record.Receipt
		g, err := trust.LoadGeneration(root, gen)
		removeMust(t, err)
		cfg, err := configuration(root, g)
		removeMust(t, err)
		s.cell, err = localcell.New(cfg)
		removeMust(t, err)
	}
	return s, account, got
}

func TestManagedService(t *testing.T) {
	pg := managedPreflight(t)
	cli, rows := buildServiceBinary(t, "witself"), buildServiceRows(t)
	config, err := os.UserConfigDir()
	removeMust(t, err)
	req, set := fixture(t, pg)
	for _, name := range []string{"exec-start", "lifecycle", "immediate-exit", "lost-binding", "stale-entry", "lost-entry-cut", "lost-entry-new"} {
		t.Run(name, func(t *testing.T) {
			s, account, got := managedInstallation(t, req, cli, rows, config)
			switch name {
			case "exec-start":
				s.checkNativeEntryStart()
			case "lifecycle":
				s.exercise()
				if s.remove().SignIn != "cleared" {
					t.Fatal("lifecycle removal did not report a cleared sign-in")
				}
				if local.LocalSignInFree("test") != nil {
					t.Fatal("lifecycle removal did not free the saved sign-in name")
				}
			case "immediate-exit":
				s.blocked()
				s.removeBeforeStart(account, got)
			case "lost-binding":
				s.local(0, "register")
				s.manager(t.Context(), "stop")
				repairEntryGone(t, s.root, repairBinding)
				s.expectUnitRefusal("service_mismatch")
				s.local(0, "repair")
				s.local(0, "register")
				s.registered(false)
			case "stale-entry":
				s.checkNativeStaleEntry(req, set)
			case "lost-entry-cut", "lost-entry-new":
				if name == "lost-entry-cut" {
					removeMust(t, serviceDefaults().prepare(t.Context(), s.root, s.id))
				}
				repairEntryGone(t, s.root, repairEntryName)
				refusal := s.local(1, "register")
				want := "registered_unhealthy"
				if name == "lost-entry-new" {
					want = "service_conflict"
					managedAbsent(t, s.unit, s.link)
					if !strings.HasSuffix(refusal.Message, managedRepairHint+managedEarlierInstallHint) {
						t.Fatal("first registration did not give both repair and earlier-build guidance")
					}
				} else if unitPID(t.Context(), s.id) != unitFailed || !strings.HasSuffix(refusal.Message, managedRepairHint) {
					t.Fatal("missing entry did not leave a failed unit and repair guidance")
				}
				if refusal.Reason != want {
					t.Fatalf("missing entry registration gave %s, want %s", refusal.Reason, want)
				}
				s.local(0, "repair")
				s.local(0, "register")
				s.registered(false)
			}
		})
	}
}

const (
	managedRepairHint         = " If the cell is stopped, witself local repair with the same --root may fix this. Then run this command again."
	managedEarlierInstallHint = " If this cell was installed by an earlier build and has never been started, and the same refusal comes again after the repair, remove the installation with witself local remove, and then install again. The removal deletes the database and every checkpoint below recovery/."
	managedPreCutMessage      = "An earlier build prepared the service of this installation, and this build cannot start it. Remove the installation with witself local remove, and then install again. The removal deletes the database and every checkpoint below recovery/."
)

func (s *managedService) checkNativeEntryStart() {
	t := s.t
	s.local(0, "register")
	pid, unit, link := s.registered(false)
	show := unitShow(t.Context(), s.id, "ExecStart")
	if show == nil {
		t.Fatal("cannot ask systemd about ExecStart")
	}
	raw, err := show.Output()
	entry := filepath.Join(s.root, repairEntryName)
	if err != nil || !bytes.Contains(raw, []byte("path="+entry+" ;")) || !bytes.Contains(raw, []byte("argv[]="+entry+" ;")) {
		t.Fatal("systemd did not report the enrolled entry as its program and first argument")
	}
	adapter := localcell.NewServiceAdapter()
	plan, err := adapter.Plan(t.Context(), s.descriptor)
	removeMust(t, err)
	removeMust(t, adapter.Apply(t.Context(), plan))
	after, afterUnit, afterLink := s.registered(true)
	if after != pid || !os.SameFile(unit, afterUnit) || !os.SameFile(link, afterLink) ||
		unit.ModTime() != afterUnit.ModTime() || link.ModTime() != afterLink.ModTime() {
		t.Fatal("second Apply changed the registered host or unit")
	}
	s.remove()
}

func (s *managedService) expectUnitRefusal(word string) {
	t := s.t
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	show := unitShow(ctx, s.id, "ExecMainStatus")
	if show == nil {
		t.Fatal("cannot ask systemd about the failed host")
	}
	start := exec.CommandContext(ctx, show.Path, "--user", "start", filepath.Base(s.unit))
	start.Env = show.Env
	before, err := unitShow(ctx, s.id, "ExecMainStartTimestampMonotonic").Output()
	removeMust(t, err)
	_ = start.Run()
	serviceWait(ctx, t, "unit admission refusal", func() bool {
		raw, err := unitShow(ctx, s.id, "ExecMainStatus").Output()
		if err != nil || string(raw) != "ExecMainStatus=6\n" || unitPID(ctx, s.id) != unitFailed {
			return false
		}
		current, err := unitShow(ctx, s.id, "ExecMainStartTimestampMonotonic").Output()
		return err == nil && !bytes.Equal(before, current)
	})
	restarts, err := unitShow(ctx, s.id, "NRestarts").Output()
	if err != nil || string(restarts) != "NRestarts=0\n" {
		t.Fatal("systemd restarted the refused host")
	}
	log := exec.CommandContext(ctx, "journalctl", "--user-unit", filepath.Base(s.unit), "--no-pager", "-n", "25", "-o", "cat")
	log.Env = show.Env
	raw, err := log.Output()
	if err != nil || !bytes.Contains(raw, []byte("witself-service-host: start refused: "+word+"\n")) {
		t.Fatal("unit journal did not carry the host's admission refusal")
	}
}

func requireNativeForegroundRefusal(t *testing.T, cli, root, word string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, cli, "local", "start", "--root", root)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	var failure *exec.ExitError
	if !errors.As(err, &failure) || failure.ExitCode() != 6 || len(raw) != 0 ||
		stderr.String() != "witself-service-host: start refused: "+word+"\n" {
		t.Fatal("foreground host did not return its admission refusal")
	}
}

func (s *managedService) checkNativeStaleEntry(req Request, set trust.ComponentSet) {
	t := s.t
	s.local(0, "register")
	s.manager(t.Context(), "stop")
	old := serviceActiveRecord(t, s.root)
	before, err := os.Readlink(filepath.Join(s.root, repairEntryName))
	removeMust(t, err)
	for _, leaf := range []string{"component-set.json", "component-set.json.sig.json"} {
		path := filepath.Join(req.SetDir, leaf)
		raw := fixtureBytes(t, path)
		t.Cleanup(func() { fixtureWrite(t, path, raw) })
	}
	set.ReleaseSequence++
	set.ReleaseTag = "v1.2.4"
	writeSet(t, req.SetDir, set)
	bundle, err := trust.ReadSetDirectory(req.SetDir, s.root, req.Roots, req.Clock, "", "linux", "amd64", true)
	removeMust(t, err)
	g, err := trust.StageGeneration(t.Context(), bundle.Verifier, bundle.State, bundle.Set, bundle.Platform.Components, bundle.Archives, s.root)
	removeMust(t, err)
	_, s.activation, err = trust.Activate(t.Context(), s.root, g.Name, req.Clock)
	removeMust(t, err)
	s.local(0, "repair")
	entry := filepath.Join(s.root, repairEntryName)
	repairEntryGone(t, s.root, repairEntryName)
	removeMust(t, os.Symlink(before, entry))
	s.expectUnitRefusal("handoff_transition_invalid")
	requireNativeForegroundRefusal(t, s.cli, s.root, "handoff_transition_invalid")
	serviceWriteBinding(t, s.root, old)
	s.expectUnitRefusal("handoff_transition_invalid")
	// With the stale pair the CLI refuses before exec. The unit still starts
	// the predecessor image directly, as shown by the refusal above.
	if got := s.local(1, "start"); got.Reason != "service_conflict" {
		t.Fatal("foreground launch accepted the predecessor binding")
	}
	s.local(0, "repair")
	s.local(0, "register")
	s.registered(false)
}

func TestManagedPreCutHosts(t *testing.T) {
	pg := managedPreflight(t)
	oldCLI, oldHost := os.Getenv("WITSELF_ENROLL1_PREDECESSOR_CLI"), os.Getenv("WITSELF_ENROLL1_PREDECESSOR_HOST")
	if !filepath.IsAbs(oldCLI) || !filepath.IsAbs(oldHost) {
		_, _ = fmt.Fprintln(os.Stderr, "NOT RUN TestManagedPreCutHosts: predecessor binaries are required")
		t.Skip("predecessor binaries are required")
	}
	config, err := os.UserConfigDir()
	removeMust(t, err)
	cli := buildServiceBinary(t, "witself")
	req, set := fixture(t, pg)
	for i := range set.Platforms[0].Components {
		component := &set.Platforms[0].Components[i]
		if component.Role != "service_host" {
			continue
		}
		path := filepath.Join(req.SetDir, "service_host.zip")
		archive, err := os.Create(path)
		removeMust(t, err)
		writer := zip.NewWriter(archive)
		header := zip.FileHeader{Name: "service_host/witself-service-host", Method: zip.Store}
		header.SetMode(0755)
		member, err := writer.CreateHeader(&header)
		removeMust(t, err)
		_, err = member.Write(fixtureBytes(t, oldHost))
		removeMust(t, err)
		removeMust(t, writer.Close())
		removeMust(t, archive.Close())
		component.Archive, component.Inventory, err = trust.InspectArchive(t.Context(), path, "zip")
		removeMust(t, err)
	}
	writeSet(t, req.SetDir, set)
	for _, name := range []string{"first_start", "first_register", "registered"} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := managedInstallation(t, req, cli, "", config)
			switch name {
			case "first_start":
				requireNativeForegroundRefusal(t, cli, s.root, "service_mismatch")
			case "first_register":
				got := s.local(1, "register")
				if got.Reason != "registered_unhealthy" || !strings.HasSuffix(got.Message, managedRepairHint+managedEarlierInstallHint) {
					t.Fatal("first register without a descriptor lost the earlier-build guidance")
				}
				got = s.local(1, "register")
				if got.Reason != "registered_unhealthy" || !strings.HasSuffix(got.Message, managedRepairHint) {
					t.Fatal("second register did not give only the repair hint")
				}
			case "registered":
				earlier := *s
				earlier.cli = oldCLI
				earlier.local(0, "register")
				pid := unitPID(t.Context(), s.id)
				tree := serviceTree(t, s.root)
				for _, verb := range []string{"register", "start"} {
					got := s.local(1, verb)
					if got.Reason != "service_conflict" || got.Outcome != "refused" || got.Message != managedPreCutMessage ||
						pid <= 1 || unitPID(t.Context(), s.id) != pid || !maps.Equal(tree, serviceTree(t, s.root)) {
						t.Fatal("pre-cut refusal changed the running unit or failed to give its own guidance")
					}
				}
			}
			if name != "registered" && s.local(0, "repair").Reason != "none" {
				t.Fatal("repair did not leave the earlier host unchanged")
			}
			s.remove()
		})
	}
}
