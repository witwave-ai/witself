package localcell

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
)

func TestReadinessTimeoutUsesPersistedRuntimeSettings(t *testing.T) {
	c, m := unitCell(t)
	if got := c.readinessTimeout("server", m); got != c.cfg.Timeout+runtimeconfig.DefaultMigrationWait {
		t.Fatal("legacy manifest did not receive the local migration default")
	}
	m.MigrationWait, m.JobRestartPolicy = 3*time.Second, runtimeconfig.JobRestartOnFailure
	if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(Config{Root: c.cfg.Root, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := readManifest(t.Context(), c.cfg.Root)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.readinessTimeout("server", stored); got != 4*time.Second {
		t.Fatal("server readiness omitted the persisted migration wait")
	}
	if got := reopened.readinessTimeout("worker", stored); got != time.Second {
		t.Fatal("migration wait extended worker readiness")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	bounded, release := context.WithTimeout(ctx, reopened.readinessTimeout("server", stored))
	defer release()
	wantDeadline, _ := ctx.Deadline()
	gotDeadline, _ := bounded.Deadline()
	if !gotDeadline.Equal(wantDeadline) {
		t.Fatal("composed readiness ignored the caller's earlier deadline")
	}
	reopened.cfg.MigrationWait = time.Duration(1<<63 - 1)
	if reopened.readinessTimeout("server", stored) <= 0 {
		t.Fatal("large migration wait overflowed the readiness deadline")
	}
}

func TestRuntimeSettingsValidationAndChildEnvironment(t *testing.T) {
	c, m := unitCell(t)
	for _, cfg := range []Config{{Root: c.cfg.Root, MigrationWait: -time.Second}, {Root: c.cfg.Root, JobRestartPolicy: "unknown"}} {
		if _, err := New(cfg); err == nil {
			t.Fatal("invalid lifecycle runtime settings were accepted")
		}
	}
	for _, invalid := range []Manifest{{MigrationWait: -time.Second}, {JobRestartPolicy: "unknown"}} {
		candidate := *m
		candidate.MigrationWait, candidate.JobRestartPolicy = invalid.MigrationWait, invalid.JobRestartPolicy
		if err := writeAtomic(c.path("manifest.json"), &candidate, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := readManifest(t.Context(), c.cfg.Root); err == nil {
			t.Fatal("invalid persisted runtime settings were accepted")
		}
	}
	if err := c.makePassword(); err != nil {
		t.Fatal(err)
	}
	m.MigrationWait, m.JobRestartPolicy = 7*time.Second, runtimeconfig.JobRestartOnFailure
	for _, component := range []string{"server", "worker"} {
		environment, err := c.childEnvironment(context.Background(), m, component)
		if err != nil {
			t.Fatal(err)
		}
		lookup := func(key string) (string, bool) {
			for _, entry := range environment {
				name, value, _ := strings.Cut(entry, "=")
				if name == key {
					return value, true
				}
			}
			return "", false
		}
		config, err := runtimeconfig.FromEnv(component, lookup, environment)
		if err != nil || config.MigrationWait != m.MigrationWait || config.JobRestartPolicy != m.JobRestartPolicy {
			t.Fatal("child did not receive the persisted runtime settings")
		}
	}
}

func TestReadinessDiagnosticOnlyAcceptsValueFreeLines(t *testing.T) {
	const safe = "witself-server: migration wait exceeded 2m0s during advisory lock"
	for _, line := range []string{
		"postgres://synthetic-private-value@invalid/fixture",
		"prefix " + safe,
		safe + " synthetic-private-value",
		"witself-server: migration wait exceeded synthetic-private-value during verify",
		"witself-server: migration wait exceeded 1s during synthetic-private-value",
		"witself-server: migration wait exceeded 0s during verify",
		"witself-worker: worker job restart limit exceeded: synthetic-private-value",
	} {
		if valueFreeDiagnostic("server", line) != "" || valueFreeDiagnostic("worker", line) != "" {
			t.Fatal("untrusted component output crossed the diagnostic allowlist")
		}
	}
	for _, line := range []string{safe, "2026/10/25 12:00:00 " + safe} {
		if valueFreeDiagnostic("server", line) != safe {
			t.Fatal("value-free migration diagnostic was lost")
		}
	}
	const worker = "witself-worker: worker job restart limit exceeded: avatar_style_rollout"
	if valueFreeDiagnostic("worker", worker) != worker {
		t.Fatal("value-free worker restart diagnostic was lost")
	}
	for _, component := range []string{"server", "worker"} {
		for _, category := range []string{"address in use", "other"} {
			diagnostic := "witself-" + component + ": listener bind failed: " + category
			for _, line := range []string{diagnostic, "2026/10/25 12:00:00 " + diagnostic} {
				if valueFreeDiagnostic(component, line) != diagnostic {
					t.Fatal("value-free listener bind diagnostic was lost")
				}
			}
			for _, line := range []string{
				diagnostic + " 127.0.0.1:12345",
				diagnostic + ": 127.0.0.1:12345",
				diagnostic + " synthetic-private-value",
				"prefix " + diagnostic,
				diagnostic + " ",
			} {
				if valueFreeDiagnostic("server", line) != "" || valueFreeDiagnostic("worker", line) != "" {
					t.Fatal("address-bearing or extended bind diagnostic crossed the allowlist")
				}
			}
			for _, otherComponent := range []string{"postgres", "synthetic-private-value", "server", "worker"} {
				if otherComponent != component && valueFreeDiagnostic(otherComponent, diagnostic) != "" {
					t.Fatal("listener bind diagnostic crossed its component boundary")
				}
			}
			c, _ := unitCell(t)
			if err := writeAtomicBytes(c.path("logs", component+".log"), []byte(diagnostic+"\n"), nil); err != nil {
				t.Fatal(err)
			}
			if c.lastValueFreeDiagnostic(context.Background(), component, 0) != diagnostic {
				t.Fatal("readiness log lost the exact listener bind diagnostic")
			}
		}
	}
	c, _ := unitCell(t)
	log := c.path("logs", "server.log")
	stale := safe + "\n"
	if err := writeAtomicBytes(log, []byte(stale+"untrusted-current-output\n"), nil); err != nil {
		t.Fatal(err)
	}
	if c.lastValueFreeDiagnostic(context.Background(), "server", int64(len(stale))) != "" {
		t.Fatal("readiness cause included a previous launch's diagnostic")
	}
	if err := writeAtomicBytes(log, []byte(strings.Repeat("private-output", 4096)+"\n"+safe+"\n"), nil); err != nil {
		t.Fatal(err)
	}
	if got := c.lastValueFreeDiagnostic(context.Background(), "server", 0); got != safe || len(got) > maxReadinessDiagnostic {
		t.Fatal("bounded tail did not retain exactly the safe diagnostic")
	}
}

func TestStatusRechecksProcessAfterReadyProbe(t *testing.T) {
	c, m := unitCell(t)
	identity, alive, err := processIdentity(os.Getpid())
	if err != nil || !alive {
		t.Fatal("cannot identify test process")
	}
	record := ProcessRecord{PID: os.Getpid(), StartTime: identity, Root: c.cfg.Root, Component: "server"}
	if err := writeAtomic(c.path("run", "server.json"), &record, nil); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Invalidate the fence while the probe is in flight. No PID is signaled.
		if err := removePrivateFile(c.path("run", "server.json")); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Witself-Process-ID", strconv.Itoa(os.Getpid()))
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	_, port, _ := strings.Cut(strings.TrimPrefix(server.URL, "http://"), ":")
	m.Ports.ServerHealth, err = strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
		t.Fatal(err)
	}
	status, err := c.Status(t.Context())
	if err != nil || status.ServerReady {
		t.Fatal("readiness survived its process fence disappearing during the probe")
	}
}

// One answer counts: 200 with exactly one ID, the decimal number of the program
// that the caller asked for.
func TestReadyCountsOnlyTheExpectedProgramsAnswer(t *testing.T) {
	const pid = 4711
	for _, tc := range []struct {
		name   string
		status int
		named  []string
		want   bool
	}{
		{"own", http.StatusOK, []string{"4711"}, true},
		{"own_unready", http.StatusServiceUnavailable, []string{"4711"}, false},
		{"own_redirect", http.StatusFound, []string{"4711"}, false},
		{"unnamed", http.StatusOK, nil, false},
		{"empty", http.StatusOK, []string{""}, false},
		{"foreign", http.StatusOK, []string{"4712"}, false},
		{"twice", http.StatusOK, []string{"4711", "4711"}, false},
		{"own_then_foreign", http.StatusOK, []string{"4711", "4712"}, false},
		{"foreign_then_own", http.StatusOK, []string{"4712", "4711"}, false},
		{"list", http.StatusOK, []string{"4711, 4711"}, false},
		{"sign", http.StatusOK, []string{"+4711"}, false},
		{"leading_zero", http.StatusOK, []string{"04711"}, false},
		{"hexadecimal", http.StatusOK, []string{"0x1267"}, false},
		{"prefix", http.StatusOK, []string{"47110"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/readyz" {
					t.Error("readiness asked another path")
				}
				for _, value := range tc.named {
					w.Header().Add("X-Witself-Process-ID", value)
				}
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			client := localHTTPClient()
			defer client.CloseIdleConnections()
			if ready(t.Context(), client, server.Listener.Addr().(*net.TCPAddr).Port, pid) != tc.want {
				t.Fatal("readiness counted a wrong answer or refused the right one")
			}
		})
	}
}

// The programs and the starter write the header's name in their own packages,
// and the stand-in in a third one. A difference would stop every local start.
func TestProcessIDHeaderHasOneName(t *testing.T) {
	for _, path := range []string{"../server/server.go", "../worker/runtime.go", "testdata/lifecyclefixture/main.go"} {
		source, err := os.ReadFile(filepath.FromSlash(path))
		if err != nil || strings.Count(string(source), strconv.Quote(processIDHeader)) != 1 {
			t.Errorf("%s does not name the process ID header of this package once", path)
		}
	}
}

// Status asks at the saved port. Another program can answer there while this
// cell's own one is alive and has not bound it: only the recorded ID counts.
func TestStatusCountsOnlyTheRecordedProgramsAnswer(t *testing.T) {
	c, m := unitCell(t)
	identity, alive, err := processIdentity(os.Getpid())
	if err != nil || !alive {
		t.Fatal("cannot identify test process")
	}
	for _, component := range []string{"server", "worker"} {
		record := ProcessRecord{PID: os.Getpid(), StartTime: identity, Root: c.cfg.Root, Component: component}
		if err := writeAtomic(c.path("run", component+".json"), &record, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Each row has its own listeners, whose answers never change.
	health := func(t *testing.T, named string) int {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if named != "" {
				w.Header().Set("X-Witself-Process-ID", named)
			}
		}))
		t.Cleanup(server.Close)
		return server.Listener.Addr().(*net.TCPAddr).Port
	}
	own, foreign := strconv.Itoa(os.Getpid()), strconv.Itoa(os.Getpid()+1)
	for _, tc := range []struct{ name, server, worker string }{
		{"own", own, own}, {"foreign_server", foreign, own}, {"foreign_worker", own, foreign},
		{"unnamed_server", "", own}, {"unnamed_worker", own, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m.Ports.ServerHealth, m.Ports.WorkerHealth = health(t, tc.server), health(t, tc.worker)
			if err := writeAtomic(c.path("manifest.json"), m, nil); err != nil {
				t.Fatal(err)
			}
			status, err := c.Status(t.Context())
			if err != nil || status.ServerReady != (tc.server == own) || status.WorkerReady != (tc.worker == own) {
				t.Fatal("status took another program's ready answer for its own, or lost its own one")
			}
		})
	}
}

func TestReadinessExitRetainsCompletedStatusAfterCancellation(t *testing.T) {
	c, _ := unitCell(t)
	c.beginChildObservation("server", 0)
	observation := c.children["server"]
	observation.pid = 42
	observation.status = &os.ProcessState{}
	close(observation.done)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for range 100 {
		err := c.childReadinessExit(ctx, "server", ProcessRecord{PID: observation.pid})
		if strings.Contains(err.Error(), "exit status unavailable") {
			t.Fatal("cancellation discarded an already-published exit status")
		}
	}
}
