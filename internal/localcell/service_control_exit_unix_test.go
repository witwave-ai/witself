//go:build darwin || linux

package localcell

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestServiceEndpointValidationWithoutSocket(t *testing.T) {
	c, _ := descriptorTestCell(t)
	for _, row := range []struct {
		name     string
		validate func(context.Context) error
	}{
		{"endpoint", c.validateServiceControlEndpoint},
		{"host_exit", func(ctx context.Context) error { return c.validateHostExitEndpoint(ctx, serviceHostExitBinding{}) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			live := row.validate(t.Context())
			if live != ErrServiceControlRefused {
				t.Fatal("live validation of a missing control socket lost the plain refusal")
			}
			if live.Error() != "localcell: service_control_refused" {
				t.Fatal("live validation of a missing control socket changed the refusal text")
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if row.validate(ctx) != live {
				t.Fatal("cancellation changed validation of a missing control socket")
			}
		})
	}
}

func hostExitSocketFixture(t *testing.T, bounds ...time.Duration) (*Cell, chan serviceCommand) {
	t.Helper()
	return hostExitSocketFixtureWithDescriptor(t, false, bounds...)
}

func hostExitSocketFixtureWithDescriptor(t *testing.T, cut bool, bounds ...time.Duration) (*Cell, chan serviceCommand) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c := shortServiceTestCell(t)
	if len(bounds) > 0 {
		c.cfg.Timeout = bounds[0]
	}
	d, err := c.ServiceDescriptor()
	if err != nil {
		t.Fatal("descriptor unavailable")
	}
	if cut {
		d.Adapter, d.Payload.Host, d.Payload.Args = "systemd-user", c.path("witself-service-host"), []string{}
		if c.writeServiceDescriptor(d) != nil {
			t.Fatal("could not write cut descriptor fixture")
		}
	}
	lease, err := c.acquireServiceLease(t.Context(), d)
	if err != nil {
		t.Fatal("lease unavailable")
	}
	t.Cleanup(func() { _ = lease.Close() })
	commands := make(chan serviceCommand)
	closeControl, err := c.serveServiceControl(commands)
	if err != nil {
		t.Fatal("socket unavailable")
	}
	t.Cleanup(closeControl)
	return c, commands
}

func hostExitRawRequest(t *testing.T, c *Cell, body []byte) (int, serviceHostExitResponse, string) {
	t.Helper()
	secret, err := c.readServiceControlSecret(t.Context())
	if err != nil {
		t.Fatal("fixture authentication unavailable")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return c.dialServiceControl(ctx) }}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: serviceControlBudget(c.cfg.Timeout, 4)}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://localcell/exit-host", bytes.NewReader(body))
	if err != nil {
		t.Fatal("cannot create fixture request")
	}
	request.Header.Set("Authorization", "Bearer "+string(secret))
	response, err := client.Do(request)
	if err != nil {
		t.Fatal("fixture request failed")
	}
	defer func() { _ = response.Body.Close() }()
	var receipt serviceHostExitResponse
	var detail string
	if response.StatusCode == http.StatusOK {
		if json.NewDecoder(response.Body).Decode(&receipt) != nil {
			t.Fatal("fixture response malformed")
		}
	} else {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
		detail = strings.TrimSpace(string(body))
	}
	return response.StatusCode, receipt, detail
}

// Keep the healthy command path available for both accepted and rejected requests.
// The atomic count is observed after the HTTP response, which follows delivery.
func hostExitHealthyResponder(t *testing.T, commands <-chan serviceCommand) *atomic.Int32 {
	t.Helper()
	var deliveries atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case command := <-commands:
				deliveries.Add(1)
				command.reply <- serviceReply{}
				select {
				case <-command.delivered:
				case <-ctx.Done():
					return
				}
				command.completed <- "drained"
			case <-ctx.Done():
				return
			}
		}
	}()
	t.Cleanup(func() { cancel(); <-done })
	return &deliveries
}

func TestRemovalHostRequestAdmissionUnix(t *testing.T) {
	for _, row := range []struct {
		name       string
		priorStops int
		deferFirst bool
	}{
		{name: "stop"},
		{name: "retry", priorStops: 1, deferFirst: true},
		{name: "exit", priorStops: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, blocker := range []string{"line", "fence"} {
				t.Run(blocker, func(t *testing.T) {
					c, commands := hostExitSocketFixture(t)
					ctx, cancel := context.WithTimeout(t.Context(), c.cfg.Timeout)
					var issued []string
					finished := make(chan struct{})
					go func() {
						defer close(finished)
						for {
							select {
							case cmd := <-commands:
								issued = append(issued, cmd.action)
								switch {
								case cmd.action == "exit-host":
									cmd.reply <- serviceReply{err: ErrServiceControlRefused}
								case row.deferFirst && len(issued) == 1:
									cmd.reply <- serviceReply{err: errServiceControlDeferred}
								default:
									cmd.reply <- serviceReply{}
								}
							case <-ctx.Done():
								return
							}
						}
					}()
					defer func() { cancel(); <-finished }()
					var want error
					arrivals := 0
					guarded := removalAdmissionTestContext{Context: WithGuardedRemoval(ctx), beforeLook: func() {
						arrivals++
						if arrivals == row.priorStops+1 {
							want = placeRemovalHostBlocker(t, c, blocker)
						}
					}}
					err := c.exitServiceHostForRemoval(guarded)
					cancel()
					<-finished
					expected := slices.Repeat([]string{"stop"}, row.priorStops)
					if !slices.Equal(issued, expected) {
						t.Fatalf("host request crossed the %s admission: got %v, want %v", row.name, issued, expected)
					}
					if want == nil || !errors.Is(err, want) || !errors.Is(err, ErrRemovalBlocked) {
						t.Fatalf("host %s admission returned %v, want %v", row.name, err, want)
					}
					if errors.Is(err, ErrServiceRemovalFailed) != (row.priorStops != 0) {
						t.Fatalf("host %s admission misclassified an earlier stop request", row.name)
					}
				})
			}
		})
	}
}

func TestServiceHostExitEnvelopeUnix(t *testing.T) {
	t.Run("cut", func(t *testing.T) {
		c, commands := hostExitSocketFixtureWithDescriptor(t, true)
		deliveries := hostExitHealthyResponder(t, commands)
		envelope, _, err := c.newHostExitEnvelope(t.Context())
		if err != nil || envelope.Generation != envelope.InstallationID+"-1" {
			t.Fatal("exit client did not use the descriptor placeholder")
		}
		stale := envelope
		stale.Generation = admittedFixtureGeneration
		body, _ := json.Marshal(stale)
		code, _, detail := hostExitRawRequest(t, c, body)
		if code != http.StatusConflict || detail != "service_control_refused: host_exit:envelope" || deliveries.Load() != 0 {
			t.Fatal("the exit host accepted a generation instead of the placeholder")
		}
		body, _ = json.Marshal(envelope)
		code, receipt, _ := hostExitRawRequest(t, c, body)
		if code != http.StatusOK || receipt.Disposition != "accepted" || deliveries.Load() != 1 {
			t.Fatal("the exit host did not accept matching placeholders")
		}
	})
	for _, site := range []string{"installation", "generation", "pid", "boot", "challenge", "oversize", "unknown", "trailing"} {
		t.Run(site, func(t *testing.T) {
			c, commands := hostExitSocketFixture(t)
			deliveries := hostExitHealthyResponder(t, commands)
			envelope, _, err := c.newHostExitEnvelope(t.Context())
			if err != nil {
				t.Fatal("cannot prepare envelope")
			}
			bad := envelope
			switch site {
			case "installation":
				bad.InstallationID += "-other"
			case "generation":
				bad.Generation += "-other"
			case "pid":
				bad.HostPID++
			case "boot":
				bad.BootID += "-other"
			case "challenge":
				bad.Challenge = "invalid"
			}
			body, _ := json.Marshal(bad)
			switch site {
			case "oversize":
				body = append(body, []byte(strings.Repeat(" ", 4097))...)
			case "unknown":
				body = append(body[:len(body)-1], []byte(`,"other":true}`)...)
			case "trailing":
				body = append(body, []byte(` {}`)...)
			}
			code, _, detail := hostExitRawRequest(t, c, body)
			if code != http.StatusConflict || detail != "service_control_refused: host_exit:envelope" {
				t.Fatal("invalid exit envelope was not refused at envelope boundary")
			}
			if deliveries.Load() != 0 {
				t.Fatal("envelope bypass reached downstream supervisor")
			}
			// The responder was healthy before the refusal, so a bypass fails
			// the envelope assertion rather than timing out downstream.
			body, _ = json.Marshal(envelope)
			code, receipt, _ := hostExitRawRequest(t, c, body)
			if deliveries.Load() != 1 || code != http.StatusOK || receipt.Disposition != "accepted" || receipt.Challenge != envelope.Challenge {
				t.Fatal("clean envelope did not reach acknowledged command")
			}
		})
	}
}

func TestServiceHostExitReplayedNonceUnix(t *testing.T) {
	c, commands := hostExitSocketFixture(t)
	envelope, _, err := c.newHostExitEnvelope(t.Context())
	if err != nil {
		t.Fatal("cannot prepare envelope")
	}
	deliveries := hostExitHealthyResponder(t, commands)
	body, _ := json.Marshal(envelope)
	code, _, _ := hostExitRawRequest(t, c, body)
	if code != http.StatusOK || deliveries.Load() != 1 {
		t.Fatal("clean exit envelope refused")
	}
	code, _, detail := hostExitRawRequest(t, c, body)
	if code != http.StatusConflict || detail != "service_control_refused: host_exit:envelope" {
		t.Fatal("replayed exit challenge accepted")
	}
	if deliveries.Load() != 1 {
		t.Fatal("replay reached supervisor")
	}
}

func hostExitRunFixture(t *testing.T, stop func(context.Context) error) (*Cell, <-chan error, context.CancelFunc) {
	t.Helper()
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c := shortServiceTestCell(t)
	h, _, _, _, _ := supervisorTestHooks()
	h.ticks = make(chan time.Time)
	var stops atomic.Int32
	h.stop = func(ctx context.Context) error {
		if stops.Add(1) > 1 {
			return stop(ctx)
		}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := StartJoinedTestRunForTest(t, cancel, serviceControlBudget(c.cfg.Timeout, 4), func() error {
		return c.Run(ctx, SupervisorPolicy{hooks: &h, ShutdownTimeout: c.cfg.Timeout})
	})
	readyCtx, readyCancel := context.WithTimeout(t.Context(), serviceControlBudget(c.cfg.Timeout, 3))
	defer readyCancel()
	for {
		status, err := c.Control(readyCtx, "observe")
		if err == nil && status.State == "running" {
			break
		}
		select {
		case <-readyCtx.Done():
			cancel()
			t.Fatal("host did not become ready")
		case <-time.After(time.Millisecond):
		}
	}
	return c, done, cancel
}

func TestServiceHostExitAcceptedThenExitedUnix(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	probe, phase := make(chan struct{}), make(chan bool, 1)
	c, done, cancel := hostExitRunFixture(t, func(ctx context.Context) error {
		close(entered)
		select {
		case <-probe:
			// The test and active drain rendezvous after the ACK. A detached
			// drain must not discard the accepted request's cancellation bound.
			_, bounded := ctx.Deadline()
			phase <- bounded && ctx.Done() != nil && ctx.Err() == nil
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	defer cancel()
	envelope, lease, err := c.newHostExitEnvelope(t.Context())
	if err != nil {
		t.Fatal("cannot prepare exit envelope")
	}
	observer, err := retainServiceExitHost(lease)
	if err != nil {
		t.Fatal("cannot retain host")
	}
	defer observer.close()
	if err := c.hostExitRequest(t.Context(), envelope); err != nil {
		t.Fatal("valid request did not ACK")
	}
	<-entered
	close(probe)
	if !<-phase {
		t.Fatal("active drain lost the accepted request cancellation bound")
	}
	select {
	case <-done:
		t.Fatal("ACK was confused with exited")
	default:
	}
	held, err := c.serviceHostLeaseHeld(t.Context())
	if err != nil || !held {
		t.Fatal("lease released before child drain")
	}
	close(release)
	if err := c.waitServiceHostExit(t.Context(), lease, observer); err != nil {
		t.Fatal("completed exit not observed")
	}
	if err := <-done; err != nil {
		t.Fatal("graceful host exit failed")
	}
	descriptor, err := c.ServiceDescriptor()
	if err != nil || descriptor.DesiredState != "running" {
		t.Fatal("host restart changed running intent")
	}
	// Same-boot successor acquires the same stable lease, retaining running intent.
	h, _, _, _, _ := supervisorTestHooks()
	h.ticks = make(chan time.Time)
	restartCtx, restartCancel := context.WithCancel(t.Context())
	restartDone := StartJoinedTestRunForTest(t, restartCancel, serviceControlBudget(c.cfg.Timeout, 4), func() error {
		return c.Run(restartCtx, SupervisorPolicy{hooks: &h, ShutdownTimeout: c.cfg.Timeout})
	})
	for {
		status, err := c.Control(t.Context(), "observe")
		if err == nil && status.State == "running" {
			break
		}
		select {
		case err := <-restartDone:
			t.Fatalf("same-boot successor failed: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	restartCancel()
	if err := <-restartDone; err != nil {
		t.Fatal("same-boot successor stop failed")
	}
}

func TestServiceHostExitRefusedDrainRetainsRecordsUnix(t *testing.T) {
	c, done, cancel := hostExitRunFixture(t, func(context.Context) error { return errors.New("synthetic unknown stop") })
	defer cancel()
	before, err := os.ReadFile(c.path("manifest.json"))
	if err != nil {
		t.Fatal("cannot snapshot manifest")
	}
	if _, err := c.ExitServiceHost(t.Context()); !errors.Is(err, ErrServiceControlRefused) {
		t.Fatal("unknown drain was not refused")
	}
	select {
	case <-done:
		t.Fatal("refused drain exited host")
	default:
	}
	after, err := os.ReadFile(c.path("manifest.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("refused drain deleted or rewrote records")
	}
}

func TestServiceRemoveWaitsForObservedHostExitUnix(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var drains atomic.Int32
	c, done, cancel := hostExitRunFixture(t, func(ctx context.Context) error {
		if drains.Add(1) != 1 {
			return nil
		}
		close(entered)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	defer cancel()
	marker := c.path("logs", "keep")
	if os.WriteFile(marker, []byte("fixture"), 0o600) != nil {
		t.Fatal("cannot create disposable fixture")
	}
	removed := make(chan error, 1)
	go func() { removed <- c.Remove(t.Context(), RemoveOptions{}) }()
	<-entered
	descriptor, err := c.ServiceDescriptor()
	if err != nil || descriptor.DesiredState != "stopped" {
		t.Fatal("removal did not persist stopped before drain")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("removal deleted records before host exit")
	}
	select {
	case <-removed:
		t.Fatal("removal completed before host exit")
	default:
	}
	close(release)
	if err := <-removed; err != nil {
		t.Fatalf("removal failed after observed host exit: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal("host failed graceful removal")
	}
	// Ordinary removal retains cell data; completion is a settled retained manifest.
	m, manifestErr := readManifest(t.Context(), c.cfg.Root)
	if _, statErr := os.Stat(marker); manifestErr != nil || statErr != nil || m.Cleanup != nil || !m.RemovalRetained {
		t.Fatal("removal did not settle retained data")
	}
}

func TestServiceHostExitCallerCancellationAfterACKUnix(t *testing.T) {
	entered, canceled := make(chan struct{}), make(chan struct{})
	release := make(chan struct{})
	var attempts atomic.Int32
	c, done, stopHost := hostExitRunFixture(t, func(ctx context.Context) error {
		if attempts.Add(1) != 1 {
			return nil
		}
		close(entered)
		select {
		case <-ctx.Done():
			close(canceled)
			return ctx.Err()
		case <-release:
			// Cleanup can release a detached drain without satisfying canceled.
			return context.Canceled
		}
	})
	defer func() { close(release); stopHost() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	status, err := c.Control(ctx, "exit-host")
	if err != nil || status.HostExit != "accepted" {
		cancel()
		t.Fatal("request did not reach ACK")
	}
	<-entered
	cancel()
	// Use the fixture's readiness budget (three configured cell timeouts),
	// well before the independent whole-tree shutdown deadline can fire.
	watchdog := time.NewTimer(serviceControlBudget(c.cfg.Timeout, 3))
	defer watchdog.Stop()
	select {
	case <-canceled:
	case <-watchdog.C:
		t.Fatal("accepted drain did not inherit caller cancellation")
	}
	select {
	case <-done:
		t.Fatal("caller cancellation authorized host exit")
	default:
	}
	// A successful fault write is the synchronization boundary after cancellation.
	for {
		d, err := c.ServiceDescriptor()
		if err == nil && d.Faulted {
			break
		}
		select {
		case <-t.Context().Done():
			t.Fatal("canceled drain did not fault")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestServiceHostExitForcedObservedUnix(t *testing.T) {
	c, done, cancel := hostExitRunFixture(t, func(context.Context) error { return ErrServiceShutdownForced })
	defer cancel()
	status, err := c.ExitServiceHost(t.Context())
	if status.HostExit != "exited" || !errors.Is(err, ErrServiceShutdownForced) {
		t.Fatal("observed forced drain earned a graceful exit receipt")
	}
	if err := <-done; !errors.Is(err, ErrServiceShutdownForced) {
		t.Fatal("host discarded aggregate forced failure")
	}
}

func TestServiceRemoveForcedDrainRetainsRecordsUnix(t *testing.T) {
	c, done, cancel := hostExitRunFixture(t, func(context.Context) error { return ErrServiceShutdownForced })
	defer cancel()
	marker := c.path("logs", "retain")
	if os.WriteFile(marker, []byte("fixture"), 0o600) != nil {
		t.Fatal("cannot create retained fixture")
	}
	if err := c.Remove(t.Context(), RemoveOptions{}); !errors.Is(err, ErrServiceControlRefused) {
		t.Fatal("forced stop did not refuse removal")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("forced stop deleted retained records")
	}
	select {
	case <-done:
		t.Fatal("forced stop failure unexpectedly exited host during removal")
	default:
	}
}

func TestServiceSupervisorWindowsStopFaultSuppressesDeferredDrain(t *testing.T) {
	for _, scenario := range []string{"stop", "caller-canceled", "health"} {
		t.Run(scenario, func(t *testing.T) {
			callerCanceled := scenario == "caller-canceled"
			t.Setenv("WITSELF_HOME", t.TempDir())
			t.Setenv("DSH_HOME", t.TempDir())
			c := shortServiceTestCell(t)
			h, _, _, _, _ := supervisorTestHooks()
			h.windowsShutdownPolicy = true
			ticks := make(chan time.Time)
			h.ticks = ticks
			var stops, starts, healths atomic.Int32
			h.start = func(context.Context) error { starts.Add(1); return nil }
			h.health = func(context.Context) error {
				if healths.Add(1) > 1 && scenario == "health" {
					return errors.New("synthetic unhealthy")
				}
				return nil
			}
			entered := make(chan struct{})
			h.stop = func(ctx context.Context) error {
				if stops.Add(1) == 1 {
					return nil
				}
				if callerCanceled {
					close(entered)
					<-ctx.Done()
					return ctx.Err()
				}
				return errors.New("synthetic unknown child")
			}
			hostCtx, stopHost := context.WithCancel(t.Context())
			defer stopHost()
			done := StartJoinedTestRunForTest(t, stopHost, serviceControlBudget(c.cfg.Timeout, 4), func() error {
				return c.Run(hostCtx, SupervisorPolicy{hooks: &h, ShutdownTimeout: c.cfg.Timeout})
			})
			for {
				status, err := c.Control(t.Context(), "observe")
				if err == nil && status.State == "running" {
					break
				}
				select {
				case <-done:
					t.Fatal("host failed before stop")
				case <-time.After(time.Millisecond):
				}
			}
			if scenario == "health" {
				ticks <- time.Now()
			} else {
				requestCtx, cancelRequest := context.WithCancel(t.Context())
				requestDone := make(chan error, 1)
				go func() { _, err := c.Control(requestCtx, "stop"); requestDone <- err }()
				if callerCanceled {
					<-entered
					cancelRequest()
				}
				if err := <-requestDone; err == nil {
					cancelRequest()
					t.Fatal("unsafe stop was acknowledged graceful")
				}
				cancelRequest()
			}
			// Polling the durable descriptor synchronizes the asynchronous cancellation.
			for {
				d, err := c.ServiceDescriptor()
				if err == nil && d.Faulted {
					break
				}
				select {
				case <-done:
					t.Fatal("host exited instead of faulting")
				case <-time.After(time.Millisecond):
				}
			}
			ticks <- time.Now()
			status, err := c.Control(t.Context(), "observe")
			if err != nil || status.State != "faulted" {
				t.Fatal("refused stop did not remain observable as faulted")
			}
			stopHost()
			if err := <-done; err != nil {
				t.Fatal("faulted host could not exit without another stop")
			}
			if stops.Load() != 2 || starts.Load() != 1 {
				t.Fatal("fresh tick or deferred context retried unsafe shutdown")
			}
		})
	}
}

// Exercise the real Run command queue while health is still live. The hold is
// three quarters of H: beyond the old native ACK/H ratio of one half, without a
// thirty-second sleep. The source contract separately kills a literal fixed ACK
// timer, which is more permissive than this scaled fixture's admission budget.
func TestServiceHostExitQueuedHealthKeepsDrainAllocationUnix(t *testing.T) {
	t.Setenv("WITSELF_HOME", t.TempDir())
	t.Setenv("DSH_HOME", t.TempDir())
	c := shortServiceTestCell(t)
	h, _, _, _, _ := supervisorTestHooks()
	ticks := make(chan time.Time)
	h.ticks = ticks
	entered, release := make(chan struct{}), make(chan struct{})
	var healths, stops atomic.Int32
	h.health = func(ctx context.Context) error {
		if healths.Add(1) == 1 {
			return nil
		}
		close(entered)
		select {
		case <-release:
			return ctx.Err()
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	drainAllowance := make(chan time.Duration, 1)
	h.stop = func(ctx context.Context) error {
		if stops.Add(1) != 2 {
			return nil
		}
		deadline, ok := ctx.Deadline()
		if !ok {
			drainAllowance <- 0
		} else {
			drainAllowance <- time.Until(deadline)
		}
		return nil
	}
	hostCtx, stopHost := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- c.Run(hostCtx, SupervisorPolicy{hooks: &h}) }()
	hostDone := false
	defer func() {
		stopHost()
		if !hostDone {
			<-done
		}
	}()
	readyCtx, readyCancel := context.WithTimeout(t.Context(), 3*c.cfg.Timeout)
	defer readyCancel()
	for {
		status, err := c.Control(readyCtx, "observe")
		if err == nil && status.State == "running" {
			break
		}
		select {
		case <-readyCtx.Done():
			t.Fatal("queued host fixture did not become ready")
		case <-time.After(time.Millisecond):
		}
	}
	ticks <- time.Now()
	<-entered
	type exitResult struct {
		status ServiceStatus
		err    error
	}
	exited := make(chan exitResult, 1)
	go func() {
		status, err := c.ExitServiceHost(t.Context())
		exited <- exitResult{status, err}
	}()
	timer := time.NewTimer(3 * c.cfg.Timeout / 4)
	defer timer.Stop()
	select {
	case result := <-exited:
		_ = result
		close(release)
		t.Fatal("exit request completed while live health still owned the supervisor queue")
	case <-timer.C:
	}
	close(release)
	result := <-exited
	if result.err != nil || result.status.HostExit != "exited" {
		t.Fatal("queued exit request did not complete ACK, drain and terminal observation")
	}
	if allowance := <-drainAllowance; allowance < ServiceShutdownTimeout-c.cfg.Timeout/4 || allowance > ServiceShutdownTimeout {
		t.Fatal("queued admission consumed the reserved tree-drain allocation")
	}
	hostErr := <-done
	hostDone = true
	if hostErr != nil {
		t.Fatal("queued host did not exit gracefully")
	}
}

func TestServiceHostExitAdmissionDeadlineUnix(t *testing.T) {
	bound := serviceHealthMeasuredBound(t, 50*time.Millisecond)
	for _, preCanceled := range []bool{false, true} {
		name := "admission_deadline"
		if preCanceled {
			name = "caller_canceled"
		}
		t.Run(name, func(t *testing.T) {
			// An unconsumed command queue models a busy supervisor without a sleep.
			c, _ := hostExitSocketFixture(t, bound)
			envelope, _, err := c.newHostExitEnvelope(t.Context())
			if err != nil {
				t.Fatal("cannot prepare admission-deadline envelope")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*bound)
			defer cancel()
			want, wantCause := error(context.DeadlineExceeded), "deadline"
			if preCanceled {
				cancel()
				want, wantCause = context.Canceled, "canceled"
			}
			session, err := c.startHostExitRequest(ctx, envelope)
			if session != nil {
				session.cancel()
			}
			if !errors.Is(err, want) {
				t.Fatal("admission lost the original deadline or caller cancellation")
			}
			if !preCanceled && (ctx.Err() != nil || errors.Is(err, context.Canceled)) {
				t.Fatal("admission timeout was confused with caller cancellation or its later deadline")
			}
			var diagnostic *serviceHostExitError
			if !errors.As(err, &diagnostic) {
				t.Fatal("admission failure omitted its safe recorded cause")
			}
			phase, cause, ackSeen := diagnostic.ServiceHostExitDiagnostic()
			if phase != "admission" || cause != wantCause || ackSeen {
				t.Fatal("admission failure recorded the wrong phase, cause or acceptance")
			}
		})
	}
}

func TestServiceHostExitAdmissionTimeoutResponseUnix(t *testing.T) {
	bound := serviceHealthMeasuredBound(t, 50*time.Millisecond)
	for _, awaitingReply := range []bool{false, true} {
		name := "queue"
		serverBound := time.Duration(0)
		if awaitingReply {
			name, serverBound = "reply", bound
		}
		t.Run(name, func(t *testing.T) {
			serverCell, commands := hostExitSocketFixture(t, serverBound)
			// A distinct client allowance proves the wire result is sufficient
			// before the client's own admission deadline can expire.
			clientCell := &Cell{cfg: serverCell.cfg}
			clientCell.cfg.Timeout = 20 * bound
			var deliveries atomic.Int32
			if awaitingReply {
				go func() {
					for range 2 {
						select {
						case <-commands:
							deliveries.Add(1)
						case <-t.Context().Done():
							return
						}
					}
				}()
			}
			envelope, _, err := clientCell.newHostExitEnvelope(t.Context())
			if err != nil {
				t.Fatal("cannot prepare timeout response envelope")
			}
			body, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal("cannot encode timeout response envelope")
			}
			status, _, detail := hostExitRawRequest(t, clientCell, body)
			if status != http.StatusRequestTimeout || detail != serviceHostExitAdmissionTimeout {
				t.Fatal("server admission timeout omitted its explicit closed result")
			}
			envelope, _, err = clientCell.newHostExitEnvelope(t.Context())
			if err != nil {
				t.Fatal("cannot prepare timeout round-trip envelope")
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*clientCell.cfg.Timeout)
			defer cancel()
			deadline := time.Now().Add(serviceHostExitBudgets(clientCell.cfg.Timeout).admission)
			session, err := clientCell.startHostExitRequest(ctx, envelope)
			if session != nil {
				session.cancel()
			}
			var diagnostic *serviceHostExitError
			if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || !errors.As(err, &diagnostic) || diagnostic.phase != "admission" || diagnostic.cause != "deadline" || diagnostic.accepted {
				t.Fatal("explicit server timeout did not round-trip as an admission deadline")
			}
			if ctx.Err() != nil || !time.Now().Before(deadline) {
				t.Fatal("wire timeout oracle exhausted the client allowance")
			}
			if awaitingReply && deliveries.Load() != 2 {
				t.Fatal("reply-timeout oracle did not reach both reply waits")
			}
		})
	}
}

func TestServiceHostExitAdmissionEarlyRefusalUnix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"eof", http.StatusOK, ""},
		{"malformed", http.StatusOK, "{}\n"},
		{"permanent", http.StatusConflict, serviceHostExitAdmissionTimeout + "\n"},
		{"timeout_wrong_body", http.StatusRequestTimeout, "{}\n"},
		{"timeout_trailing_body", http.StatusRequestTimeout, serviceHostExitAdmissionTimeout + "\n{}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("WITSELF_HOME", t.TempDir())
			t.Setenv("DSH_HOME", t.TempDir())
			c := shortServiceTestCell(t)
			c.cfg.Timeout = serviceHealthMeasuredBound(t, 50*time.Millisecond) * 20
			d, err := c.ServiceDescriptor()
			if err != nil {
				t.Fatal("refusal fixture descriptor unavailable")
			}
			lease, err := c.acquireServiceLease(t.Context(), d)
			if err != nil {
				t.Fatal("refusal fixture lease unavailable")
			}
			t.Cleanup(func() { _ = lease.Close() })
			listener, err := c.listenServiceControl(t.Context())
			if err != nil {
				t.Fatal("refusal fixture listener unavailable")
			}
			server := &http.Server{ReadHeaderTimeout: c.cfg.Timeout, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})}
			done := make(chan struct{})
			go func() { defer close(done); _ = server.Serve(listener) }()
			t.Cleanup(func() { _ = server.Close(); <-done })
			envelope, _, err := c.newHostExitEnvelope(t.Context())
			if err != nil {
				t.Fatal("refusal fixture envelope unavailable")
			}
			session, err := c.startHostExitRequest(t.Context(), envelope)
			if session != nil {
				session.cancel()
			}
			var diagnostic *serviceHostExitError
			if !errors.Is(err, ErrServiceControlRefused) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || !errors.As(err, &diagnostic) || diagnostic.phase != "admission" || diagnostic.cause != "refused" || diagnostic.accepted {
				t.Fatal("early EOF, malformed result or permanent refusal became a deadline")
			}
		})
	}
}
