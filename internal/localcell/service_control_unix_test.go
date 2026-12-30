//go:build darwin || linux

package localcell

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func shortServiceTestCell(t *testing.T) *Cell {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "lcs7-")
	if err != nil {
		t.Fatal("cannot create private socket fixture")
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	_, m := unitCell(t)
	c, err := New(Config{Root: root, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.layout(); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
		t.Fatal(err)
	}
	prepareSupervisorTest(t, c)
	return c
}

func TestServiceHostLeaseIndependentOfOperationLock(t *testing.T) {
	c := shortServiceTestCell(t)
	d, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal(err)
	}
	boot := func() (string, error) { return "synthetic-boot", nil }
	lease, err := c.acquireServiceLeaseWithBoot(t.Context(), d, boot)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lease.Close() }()
	second, err := c.acquireServiceLeaseWithBoot(t.Context(), d, boot)
	if second != nil || !errors.Is(err, ErrServiceHostActive) {
		t.Fatal("second host acquired same-root lifetime lease")
	}
	if err := c.Stop(t.Context()); err != nil {
		t.Fatalf("public Stop blocked behind lifetime lease: %v", err)
	}
	var record serviceLeaseRecord
	if err := readJSON(t.Context(), c.path("service", "lease.json"), &record); err != nil {
		t.Fatal(err)
	}
	if record.PID != os.Getpid() || record.BootID == "" || record.StartIdentity == "" || record.Owner != d.UID || record.InstallationID != d.InstallationID {
		t.Fatal("lifetime lease omitted process or installation fence")
	}
	if err := lease.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := c.acquireServiceLeaseWithBoot(t.Context(), d, boot)
	if err != nil {
		t.Fatal("released host lease did not permit successor")
	}
	_ = after.Close()
}

func TestServiceControlAuthenticationPermissionsAndActions(t *testing.T) {
	c := shortServiceTestCell(t)
	commands := make(chan serviceCommand)
	closeControl, err := c.serveServiceControl(commands)
	if err != nil {
		t.Fatal(err)
	}
	defer closeControl()
	for _, item := range []struct {
		name string
		mode os.FileMode
	}{{"", 0o700}, {"control.secret", 0o600}, {"control.sock", 0o600}} {
		info, err := os.Lstat(c.path("service", item.name))
		if err != nil || info.Mode().Perm() != item.mode {
			t.Fatal("control object is not owner-private")
		}
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", c.path("service", "control.sock"))
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: time.Second}
	for _, probe := range []struct{ action, token string }{{"status", ""}, {"status", "wrong"}, {"observe", ""}, {"observe", "wrong"}} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://localcell/"+probe.action, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", probe.token)
		response, err := client.Do(req)
		if err != nil {
			t.Fatal("cannot probe synthetic control socket")
		}
		body, readErr := io.ReadAll(io.LimitReader(response.Body, 256))
		_ = response.Body.Close()
		if readErr != nil || response.StatusCode != http.StatusUnauthorized || string(body) != "service_control_refused\n" {
			t.Fatal("wrong or missing token did not produce fixed refusal")
		}
		select {
		case <-commands:
			t.Fatal("unauthenticated request reached supervisor")
		default:
		}
	}
	descriptor, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("cannot read synthetic service descriptor")
	}
	known := ServiceProcessIdentity{Component: "server", PID: 123, StartTime: "fixture-start"}
	if err := writeAtomic(c.path("run", "server.json"), ProcessRecord{Component: known.Component, PID: known.PID, StartTime: known.StartTime, Root: descriptor.Root}, nil); err != nil {
		t.Fatal("cannot prepare known process identity")
	}
	hooks, _, starts, _, _ := supervisorTestHooks()
	supervisor := newSupervisor(c, SupervisorPolicy{hooks: &hooks})
	if err := supervisor.load(t.Context(), descriptor); err != nil {
		t.Fatal("cannot load synthetic supervisor")
	}
	type controlOutcome struct {
		action string
		starts int
	}
	outcomes := make(chan controlOutcome, 3)
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		for {
			select {
			case command := <-commands:
				status, err := supervisor.command(command.ctx, command.action)
				command.reply <- serviceReply{status: status, err: err}
				outcomes <- controlOutcome{action: command.action, starts: *starts}
			case <-ctx.Done():
				return
			}
		}
	}()
	defer func() { cancel(); <-finished }()
	for _, expected := range []struct {
		action, lastStep string
		healthy          bool
		starts           int
	}{{"observe", "not_run", false, 0}, {"status", "ok", true, 1}, {"health", "ok", true, 1}} {
		status, err := c.Control(t.Context(), expected.action)
		if err != nil || status.Healthy != expected.healthy || status.DesiredState != "running" || status.Generation != descriptor.Payload.Generation || status.LastStepOutcome != expected.lastStep || len(status.Processes) != 1 || status.Processes[0] != known {
			t.Fatal("authenticated private socket request failed")
		}
		outcome := <-outcomes
		if outcome.action != expected.action || outcome.starts != expected.starts {
			t.Fatal("authenticated control changed the selected action or its start behavior")
		}
	}
	if _, err := c.Control(t.Context(), "unknown"); !errors.Is(err, ErrServiceControlRefused) {
		t.Fatal("unknown action accepted")
	}
	if err := os.Chmod(c.path("service", "control.sock"), 0o660); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Control(t.Context(), "status"); !errors.Is(err, ErrServiceControlRefused) {
		t.Fatal("non-private socket accepted")
	}
	if err := os.Chmod(c.path("service", "control.sock"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestServiceRunExplicitForegroundLeaseAndGracefulStop(t *testing.T) {
	c := shortServiceTestCell(t)
	manager, _, _ := systemdFixture(t)
	if err := manager.inspectDirectories(true); err != nil {
		t.Fatal("cannot prepare isolated manager directory")
	}
	// Observe the same private user-unit directory as the adapter fixtures.
	// The harness regression separately injects a recording adapter into dispatch.
	rootBefore := foregroundInventory(t, c.cfg.Root)
	managerBefore := foregroundInventory(t, manager.unitDir)
	assertUnregistered := func() {
		t.Helper()
		assertForegroundInventory(t, rootBefore, foregroundInventory(t, c.cfg.Root), map[string]bool{
			".service-host.lock":      true,
			"service/descriptor.json": true,
			"service/lease.json":      true,
			"service/supervisor.json": true,
			"service/control.sock":    true,
		})
		assertForegroundInventory(t, managerBefore, foregroundInventory(t, manager.unitDir), nil)
	}
	started := make(chan struct{})
	var starts, stops atomic.Int32
	h := supervisorHooks{start: func(context.Context) error {
		if starts.Add(1) == 1 {
			close(started)
		}
		return nil
	}, stop: func(context.Context) error { stops.Add(1); return nil }, repair: func(context.Context) error { return nil }, health: func(context.Context) error { return nil }, reconcile: func(context.Context) error { return nil }, now: time.Now, ticks: make(chan time.Time), initialBackoff: time.Second, maxBackoff: time.Minute, failureWindow: 10 * time.Minute}
	h.boot = func() (string, error) { return "synthetic-boot", nil }
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx, SupervisorPolicy{hooks: &h}) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("foreground supervisor did not exit")
		}
	})
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("foreground supervisor did not start")
	}
	readyCtx, readyCancel := context.WithTimeout(ctx, 2*time.Second)
	defer readyCancel()
	if err := serviceHealthyAfterStartup(readyCtx, c); err != nil {
		t.Fatal(err)
	}
	assertUnregistered()
	if err := c.Run(t.Context(), SupervisorPolicy{hooks: &h}); !errors.Is(err, ErrServiceHostActive) {
		t.Fatal("second foreground host was not refused")
	}
	status, err := c.Control(t.Context(), "stop")
	if err != nil || status.DesiredState != "stopped" || status.Healthy {
		t.Fatal("authenticated stop did not establish fence")
	}
	status, err = c.Control(t.Context(), "start")
	if err != nil || !status.Healthy || starts.Load() != 2 {
		t.Fatal("authenticated start did not launch single tree")
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		done <- nil
	case <-time.After(2 * time.Second):
		t.Fatal("graceful shutdown exceeded fixture deadline")
	}
	d, err := c.ServiceDescriptor()
	if err != nil || d.DesiredState != "running" || stops.Load() != 3 {
		t.Fatal("host shutdown did not stop children while preserving running intent")
	}
	if _, err := os.Lstat(c.path("service", "control.sock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("foreground host left control socket behind")
	}
	assertUnregistered()
	// The stable lock inode intentionally remains; cleanup means releasing its
	// OS lock so a successor can acquire the same lifetime lease.
	lease, err := c.acquireServiceLeaseWithBoot(t.Context(), d, h.boot)
	if err != nil {
		t.Fatal("foreground shutdown retained the lifetime lease")
	}
	if err := lease.Close(); err != nil {
		t.Fatal("cannot close successor fixture lease")
	}
}

type foregroundFile struct {
	mode   os.FileMode
	digest [sha256.Size]byte
}

func serviceControlLeftover(t *testing.T, c *Cell, mode os.FileMode) {
	t.Helper()
	path := c.path("service", "control.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal("cannot bind leftover socket fixture")
	}
	listener.SetUnlinkOnClose(false)
	if listener.Close() != nil {
		t.Fatal("cannot close leftover socket fixture")
	}
	if os.Chmod(path, mode) != nil {
		t.Fatal("cannot set leftover socket fixture mode")
	}
}

func serviceControlLeftoverMode(t *testing.T, path string, want os.FileMode, failure string) {
	t.Helper()
	if info, err := os.Lstat(path); err != nil || info.Mode() != want {
		t.Fatal(failure)
	}
}

func TestServiceControlLeftoverSocket(t *testing.T) {
	for _, mode := range []os.FileMode{0o755, 0o700, 0o000, 0o600} {
		t.Run(fmt.Sprintf("%04o", mode), func(t *testing.T) {
			c := shortServiceTestCell(t)
			serviceControlLeftover(t, c, mode)
			listener, err := c.listenServiceControl(t.Context())
			if err != nil {
				t.Fatal("host refused its own leftover socket")
			}
			defer func() { _ = listener.Close() }()
			serviceControlLeftoverMode(t, c.path("service", "control.sock"), os.ModeSocket|0o600, "new control socket did not get mode 0600")
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			client, err := c.dialServiceControl(ctx)
			if err != nil {
				t.Fatal("dial did not reach the replacement listener")
			}
			defer func() { _ = client.Close() }()
			if listener.(*net.UnixListener).SetDeadline(time.Now().Add(10*time.Second)) != nil {
				t.Fatal("cannot bound replacement listener accept")
			}
			accepted, err := listener.Accept()
			if err != nil {
				t.Fatal("replacement listener did not accept the dial")
			}
			if accepted.Close() != nil {
				t.Fatal("cannot close the accepted replacement connection")
			}
		})
	}
}

func TestServiceControlLeftoverRefused(t *testing.T) {
	for _, name := range []string{"file", "link", "folder"} {
		t.Run(name, func(t *testing.T) {
			c := shortServiceTestCell(t)
			path := c.path("service", "control.sock")
			target := c.path("service", "target.sock")
			var setErr error
			switch name {
			case "file":
				setErr = os.WriteFile(path, []byte("other object"), 0o600)
			case "link":
				serviceControlLeftover(t, c, 0o600)
				if os.Rename(path, target) != nil {
					t.Fatal("cannot move the socket fixture beside the link")
				}
				setErr = os.Symlink(target, path)
			case "folder":
				setErr = os.Mkdir(path, 0o700)
			}
			before, err := os.Lstat(path)
			if setErr != nil || err != nil {
				t.Fatal("cannot prepare refused endpoint fixture")
			}
			listener, err := c.listenServiceControl(t.Context())
			if listener != nil {
				_ = listener.Close()
				t.Fatal("host listened over a non-socket endpoint")
			}
			if err != ErrServiceControlRefused {
				t.Fatal("non-socket endpoint did not return exact refusal")
			}
			serviceControlLeftoverMode(t, path, before.Mode(), "refused endpoint object or mode changed")
			if name == "link" {
				if link, err := os.Readlink(path); err != nil || link != target {
					t.Fatal("refused endpoint link changed its target")
				}
				serviceControlLeftoverMode(t, target, os.ModeSocket|0o600, "refused endpoint changed the target socket")
			}
		})
	}
}

func TestServiceControlSocketOwner(t *testing.T) {
	c := shortServiceTestCell(t)
	serviceControlLeftover(t, c, 0o600)
	info, err := os.Lstat(c.path("service", "control.sock"))
	if err != nil {
		t.Fatal("cannot inspect the socket owner fixture")
	}
	if !ownServiceControlSocket(info) {
		t.Fatal("socket predicate rejected the current owner")
	}
	stat := *info.Sys().(*syscall.Stat_t)
	stat.Uid++
	if ownServiceControlSocket(testOwnedDirectoryInfo{info, stat}) {
		t.Fatal("socket predicate accepted another owner")
	}
	path := c.path("service", "other-file")
	if os.WriteFile(path, nil, 0o600) != nil {
		t.Fatal("cannot write the regular file owner fixture")
	}
	file, err := os.Lstat(path)
	if err != nil {
		t.Fatal("cannot inspect the regular file owner fixture")
	}
	if ownServiceControlSocket(file) {
		t.Fatal("socket predicate accepted a regular file")
	}
}

func TestServiceControlClientsKeepMode(t *testing.T) {
	c := shortServiceTestCell(t)
	serviceControlLeftover(t, c, 0o755)
	if c.validateServiceControlEndpoint(t.Context()) != ErrServiceControlRefused {
		t.Fatal("endpoint validator accepted an incorrectly moded socket")
	}
	if c.validateHostExitEndpoint(t.Context(), serviceHostExitBinding{}) != ErrServiceControlRefused {
		t.Fatal("host exit accepted an incorrectly moded socket")
	}
	if c.removeServiceControlEndpoint(t.Context()) != ErrServiceControlRefused {
		t.Fatal("endpoint cleanup accepted an incorrectly moded socket")
	}
	if _, err := c.Control(t.Context(), "status"); !errors.Is(err, ErrServiceControlRefused) {
		t.Fatal("control client accepted an incorrectly moded socket")
	}
	serviceControlLeftoverMode(t, c.path("service", "control.sock"), os.ModeSocket|0o755, "client, exit or cleanup changed the leftover socket")
}

func TestServiceRunLeftoverSocket(t *testing.T) {
	c := shortServiceTestCell(t)
	serviceControlLeftover(t, c, 0o755)
	started := make(chan struct{})
	noop := func(context.Context) error { return nil }
	hooks := supervisorHooks{
		start: func(context.Context) error { close(started); return nil },
		stop:  noop, repair: noop, health: noop, reconcile: noop,
		boot: func() (string, error) { return "synthetic-boot", nil },
		now:  time.Now, ticks: make(chan time.Time),
		initialBackoff: time.Second, maxBackoff: time.Minute, failureWindow: 10 * time.Minute,
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = c.Run(ctx, SupervisorPolicy{hooks: &hooks})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("leftover socket host did not exit during cleanup")
		}
	})
	select {
	case <-started:
	case <-done:
		if errors.Is(runErr, ErrServiceControlRefused) {
			t.Fatal("host rejected its own 0755 leftover socket")
		}
		t.Fatal("leftover socket host exited before startup")
	case <-time.After(10 * time.Second):
		t.Fatal("leftover socket host did not start")
	}
	ready, stopReady := context.WithTimeout(ctx, 10*time.Second)
	defer stopReady()
	if serviceHealthyAfterStartup(ready, c) != nil {
		t.Fatal("replacement socket host did not report healthy startup")
	}
	path := c.path("service", "control.sock")
	serviceControlLeftoverMode(t, path, os.ModeSocket|0o600, "running replacement socket has the wrong mode")
	cancel()
	select {
	case <-done:
		if runErr != nil {
			t.Fatal("replacement socket host failed during shutdown")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("replacement socket host did not stop")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("replacement socket host left the socket behind")
	}
}

// Only synthetic fixture trees are inspected. Digests and contents are never
// included in diagnostics, including the synthetic private control credential.
func foregroundInventory(t *testing.T, root string) map[string]foregroundFile {
	t.Helper()
	files := make(map[string]foregroundFile)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if strings.HasSuffix(name, ".service") || info.Mode()&os.ModeSymlink != 0 {
			t.Error("foreground host created a service unit or enablement link")
		}
		file := foregroundFile{mode: info.Mode()}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			file.digest = sha256.Sum256(data)
		}
		files[filepath.ToSlash(name)] = file
		return nil
	})
	if err != nil {
		t.Fatal("cannot inventory synthetic foreground fixture")
	}
	return files
}

func assertForegroundInventory(t *testing.T, before, after map[string]foregroundFile, mutable map[string]bool) {
	t.Helper()
	for name, file := range after {
		if mutable[name] {
			wantMode := os.FileMode(0o600)
			if name == "service/control.sock" {
				wantMode |= os.ModeSocket
			}
			if file.mode != wantMode {
				t.Error("foreground state has an unexpected type or mode")
			}
			continue
		}
		if old, exists := before[name]; !exists || old != file {
			t.Error("foreground host changed a file outside expected service state")
		}
	}
	for name := range before {
		if _, exists := after[name]; !exists {
			t.Error("foreground host removed a pre-existing fixture object")
		}
	}
}

func TestServiceRunRejectsHostedRuntime(t *testing.T) {
	c := shortServiceTestCell(t)
	t.Setenv("WITSELF_RUNTIME", "")
	if err := c.Run(t.Context(), SupervisorPolicy{}); err == nil {
		t.Fatal("empty hosted runtime started supervisor")
	}
	if _, err := os.Lstat(c.path(".service-host.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("hosted runtime created lifetime lease")
	}
}

func TestServiceRunRejectsDifferentImmutableHost(t *testing.T) {
	c := shortServiceTestCell(t)
	d, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal(err)
	}
	d.Payload.Host = c.path("different-host")
	if err := testWriteFile(d.Payload.Host, nil, 0o700); err != nil {
		t.Fatal("cannot create host ownership fixture")
	}
	if err := c.writeServiceDescriptor(d); err != nil {
		t.Fatal(err)
	}
	if err := c.Run(t.Context(), SupervisorPolicy{}); !errors.Is(err, ErrServiceOwnershipConflict) {
		t.Fatal("different immutable host acquired service ownership")
	}
	if _, err := os.Lstat(c.path(".service-host.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("foreign host created lifetime lease")
	}
}
