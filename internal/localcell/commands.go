package localcell

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

func (p Ports) all() []int {
	return []int{p.Postgres, p.ServerAPI, p.ServerHealth, p.ServerMetrics, p.WorkerHealth, p.WorkerMetrics}
}

func addr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }

func (c *Cell) password(ctx context.Context) (string, error) {
	path := c.path("run", "postgres.password")
	unavailable, invalid := errors.New("local cell password file is unavailable or not private"), errors.New("local cell password file is invalid")
	data, err := readRegular(ctx, openPrivateReader, func(info os.FileInfo) bool { return info.Size() <= 128 && privatePassword(path, info) },
		path, unavailable, unavailable, invalid)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", unavailable
	case err != nil:
		return "", err
	case len(bytes.TrimSpace(data)) < 24:
		return "", invalid
	}
	return strings.TrimSpace(string(data)), nil
}

func (c *Cell) makePassword() error {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return errors.New("cannot generate local cell password")
	}
	return writeAtomicBytes(c.path("run", "postgres.password"), []byte(base64.RawURLEncoding.EncodeToString(data)+"\n"), nil)
}

func (c *Cell) childEnvironment(ctx context.Context, m *Manifest, component string) ([]string, error) {
	if err := validatePrincipalLayout(m); err != nil {
		return nil, err
	}
	var databaseURL string
	if m.PrincipalLayoutVersion != 0 {
		if err := c.validatePrincipalPasswords(ctx, m); err != nil {
			return nil, err
		}
		var purpose credentialPurpose
		switch component {
		case "server":
			purpose = credentialServer
		case "worker":
			purpose = credentialWorker
		case "migration":
			purpose = credentialMigrator
		default:
			return nil, ErrLocalPrincipalCredentialsRefused
		}
		var err error
		databaseURL, err = c.principalDSN(ctx, m, purpose)
		if err != nil {
			return nil, err
		}
	} else {
		password, err := c.password(ctx)
		if err != nil {
			return nil, err
		}
		databaseURL = localDatabaseURL(m.Ports.Postgres, localDatabaseName, m.Role, password, false)
	}
	health, metrics := m.Ports.ServerHealth, m.Ports.ServerMetrics
	if component == "worker" {
		health, metrics = m.Ports.WorkerHealth, m.Ports.WorkerMetrics
	}
	environment, err := c.baseEnvironment()
	if err != nil {
		return nil, err
	}
	wait, policy := c.runtimeSettings(m)
	environment = appendEnvironment(environment,
		"WITSELF_RUNTIME=local",
		"WITSELF_DATABASE_URL="+databaseURL,
		"WITSELF_API_ADDR="+addr(m.Ports.ServerAPI),
		"WITSELF_HEALTH_ADDR="+addr(health),
		"WITSELF_METRICS_ADDR="+addr(metrics),
		"WITSELF_LOCAL_SPOOL_DIR="+c.path("spool"),
		"WITSELF_LOCAL_JOBS="+strings.Join(c.cfg.Jobs, ","),
		"WITSELF_LOCAL_MIGRATION_WAIT="+wait.String(),
		"WITSELF_LOCAL_JOB_RESTART_POLICY="+policy,
	)
	if m.AccountID != "" {
		environment = appendEnvironment(environment, "WITSELF_LOCAL_ACCOUNT_ID="+m.AccountID)
	}
	if m.PrincipalLayoutVersion != 0 {
		environment = appendEnvironment(environment, "WITSELF_LOCAL_SYNC_SCHEMA=1", "WITSELF_LOCAL_MANAGED_PRINCIPALS=1")
		if component == "migration" {
			environment = appendEnvironment(environment, "WITSELF_LOCAL_MIGRATION_PHASE=1")
		}
	}
	return environment, nil
}

func (c *Cell) command(ctx context.Context, binary string, args ...string) (*exec.Cmd, error) {
	environment, err := c.baseEnvironment()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = environment
	cmd.Dir = c.cfg.Root
	return cmd, nil
}

// logFile refuses non-regular targets before opening. openRegularWriter can
// wait out a conflicting lease on a regular file and returns a blocking handle
// for the child to inherit as its output.
func (c *Cell) logFile(ctx context.Context, component string) (*os.File, error) {
	path := c.path("logs", component+".log")
	irregular := errors.New("local cell log must be a regular file")
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return nil, irregular
	}
	return openRegularWriter(ctx, path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600, irregular, errors.New("cannot open local cell log"))
}

func (c *Cell) pgCommand(ctx context.Context, tool string, args ...string) error {
	if !filepath.IsAbs(c.cfg.Binaries.PostgresDir) {
		return errors.New("explicit PostgreSQL binary directory is required")
	}
	log, err := c.logFile(context.Background(), "postgres")
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	cmd, err := c.command(ctx, filepath.Join(c.cfg.Binaries.PostgresDir, executable(tool)), args...)
	if err != nil {
		return err
	}
	cmd.Env, err = c.postgresEnvironment()
	if err != nil {
		return err
	}
	// PostgreSQL tools need a valid locale; on macOS a postmaster started without
	// one aborts ("became multithreaded during startup"). The server and worker
	// children keep the exact allowlist and do not receive these.
	cmd.Env = appendEnvironment(cmd.Env, "LC_ALL=C", "LANG=C")
	cmd.Stdout, cmd.Stderr = log, log
	release, err := configurePostgresCommand(cmd)
	if err != nil {
		return err
	}
	defer release()
	var waitGroup func() error
	if tool == "initdb" {
		waitGroup = c.prepareInitDB(cmd)
	}
	if err := cmd.Run(); err != nil {
		if waitGroup != nil {
			if waitErr := waitGroup(); waitErr != nil {
				return waitErr
			}
		}
		switch ctx.Err() {
		case context.Canceled:
			return fixedCause("PostgreSQL command cancelled")
		case context.DeadlineExceeded:
			return fixedCause("PostgreSQL command timed out")
		}
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return fixedCause("PostgreSQL command exited with failure")
		}
		return fixedCause("PostgreSQL command could not start")
	}
	return nil
}

func executable(name string) string {
	if runtime.GOOS == "windows" {
		return name + ".exe"
	}
	return name
}

func (c *Cell) reportedVersion(ctx context.Context, binary string) (string, error) {
	if !filepath.IsAbs(binary) {
		return "", errors.New("component binary is required")
	}
	cmd, err := c.command(ctx, binary, "--version")
	if err != nil {
		return "", err
	}
	release, err := configurePostgresVersionCommand(cmd, c.cfg.Binaries.PostgresDir)
	if err != nil {
		return "", err
	}
	defer release()
	var output bytes.Buffer
	cmd.Stdout = &output
	if cmd.Run() != nil || output.Len() > 1024 {
		return "", errors.New("cannot read component version")
	}
	v := strings.TrimSpace(output.String())
	if v == "" || strings.ContainsAny(v, "\r\n") {
		return "", errors.New("invalid component version")
	}
	return v, nil
}

func (c *Cell) configurePostgres(m *Manifest) error {
	c.sweepPostgresPending()
	// Loopback TCP only: every connection the lifecycle makes uses 127.0.0.1,
	// and a Unix socket under a long root would exceed macOS's 104-byte limit.
	socketDir := ""
	quote := func(value string) string {
		return "'" + strings.ReplaceAll(strings.ReplaceAll(value, "\\", "\\\\"), "'", "''") + "'"
	}
	config := fmt.Sprintf("listen_addresses = '127.0.0.1'\nport = %d\nunix_socket_directories = %s\npassword_encryption = 'scram-sha-256'\nlogging_collector = off\nlog_destination = 'stderr'\n", m.Ports.Postgres, quote(socketDir))
	if m.PrincipalLayoutVersion != 0 {
		// The logical replication launcher retains initdb's bootstrap identity
		// even with no subscriptions. Selected cells use application-level sync,
		// so disable this unused privileged worker and keep the session fence
		// strict for every bootstrap and migrator backend.
		config += "max_logical_replication_workers = 0\n"
	}
	return c.writePostgresConfig([]byte(config))
}

func (c *Cell) databaseCommand(ctx context.Context, m *Manifest, tool string, args ...string) (string, error) {
	purpose := credentialBootstrap
	if m.PrincipalLayoutVersion != 0 {
		switch tool {
		case "createdb":
			// Bootstrap is confined to creation of this fresh owned database.
		case "psql":
			purpose = credentialMaintenance
		default:
			return "", ErrLocalPrincipalCredentialsRefused
		}
	}
	if !filepath.IsAbs(c.cfg.Binaries.PostgresDir) {
		return "", errors.New("explicit PostgreSQL binary directory is required")
	}
	password, err := c.credentialPassword(context.Background(), m, purpose)
	if err != nil {
		return "", err
	}
	cmd, err := c.command(ctx, filepath.Join(c.cfg.Binaries.PostgresDir, executable(tool)), args...)
	if err != nil {
		return "", err
	}
	cmd.Env, err = c.postgresEnvironment()
	if err != nil {
		return "", err
	}
	cmd.Env = appendEnvironment(cmd.Env, "PGPASSWORD="+password, "PGREQUIREAUTH="+localDatabaseAuth, "PGCONNECT_TIMEOUT=3", "LC_ALL=C", "LANG=C")
	release, err := configurePostgresCommand(cmd)
	if err != nil {
		return "", err
	}
	defer release()
	var output bytes.Buffer
	cmd.Stdout = &output
	// Do not propagate database errors, SQL, or connection strings to callers.
	if cmd.Run() != nil || output.Len() > 4096 {
		return "", errors.New("local cell database command failed")
	}
	return strings.TrimSpace(output.String()), nil
}

func (c *Cell) psql(ctx context.Context, m *Manifest, query string) (string, error) {
	role := m.Role
	if m.PrincipalLayoutVersion != 0 {
		role, _ = credentialRole(credentialMaintenance)
	}
	return c.databaseCommand(ctx, m, "psql", "--no-psqlrc", "--no-password", "-h", "127.0.0.1", "-p", strconv.Itoa(m.Ports.Postgres), "-U", role, "-d", localDatabaseName, "-At", "-v", "ON_ERROR_STOP=1", "-c", query)
}

func (c *Cell) startChild(m *Manifest, component string) error {
	return c.startChildContext(context.Background(), m, component)
}

func (c *Cell) startChildContext(ctx context.Context, m *Manifest, component string) error {
	return c.startChildPrepared(ctx, m, component, nil)
}

func (c *Cell) startChildPrepared(ctx context.Context, m *Manifest, component string, prepare func() error) error {
	if m.PrincipalLayoutVersion != 0 && component != "server" && component != "worker" {
		return ErrLocalPrincipalCredentialsRefused
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	state, err := c.processState(context.Background(), component)
	if err != nil {
		return err
	}
	if state.Alive {
		if !state.Matches {
			return errors.New("local cell process identity mismatch")
		}
		return nil
	}
	// Decide whether this step launches before preflighting. An entry snapshot
	// can be stale if a previously running component exits during Start.
	if prepare != nil {
		if err := prepare(); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	binary := c.cfg.Binaries.Server
	if component == "worker" {
		binary = c.cfg.Binaries.Worker
	}
	if binary == "" {
		return errors.New("component binary is required")
	}
	environment, err := c.childEnvironment(context.Background(), m, component)
	if err != nil {
		return err
	}
	log, err := c.logFile(context.Background(), component)
	if err != nil {
		return err
	}
	defer func() { _ = log.Close() }()
	info, err := log.Stat()
	if err != nil {
		return errors.New("cannot inspect local cell component log")
	}
	c.beginChildObservation(component, info.Size())
	if err := c.launchChild(ctx, binary, component, environment, log); err != nil {
		return err
	}
	return c.bindServiceProcessBoot(bindOperation(ctx), component)
}

// processIDHeader is the name under which the server and the worker of a local
// cell send their own process ID with every readiness answer.
const processIDHeader = "X-Witself-Process-ID"

// ready accepts an answer only from the program that the caller's record names.
// Another cell's program can hold the port while this cell's own one is alive
// and has not failed on it yet. This is no proof against a hostile program, and
// the number counts within one PID namespace: two cells in different ones that
// share loopback, the port and the number are not told apart.
func ready(ctx context.Context, client *http.Client, port, pid int) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr(port)+"/readyz", nil)
	if err != nil {
		return false
	}
	res, err := client.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 128))
	named := res.Header.Values(processIDHeader)
	return res.StatusCode == http.StatusOK && len(named) == 1 && named[0] == strconv.Itoa(pid)
}

// readinessError retains the observation made before Start rolls back its
// children and removes their records. Its text is deliberately restricted to
// fixed messages; no component path, process identity, or underlying error is
// included in the public error.
type readinessError struct {
	component         string
	deadlineExceeded  bool
	state             ProcessState
	observationFailed bool
}

func (e *readinessError) Error() string {
	switch e.component {
	case "server":
		if e.deadlineExceeded {
			return "local cell server readiness deadline exceeded"
		}
		return "local cell server exited before readiness"
	case "worker":
		if e.deadlineExceeded {
			return "local cell worker readiness deadline exceeded"
		}
		return "local cell worker exited before readiness"
	default:
		return "local cell readiness failed"
	}
}

func (c *Cell) waitReady(ctx context.Context, component string, port int) error {
	client := localHTTPClient()
	defer client.CloseIdleConnections()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		state, record, err := c.processStateWithRecord(context.Background(), component)
		if err != nil || !state.Alive || !state.Matches {
			if err == nil && !state.Alive {
				return c.childReadinessExit(ctx, component, record)
			}
			return &readinessError{component: component, state: state, observationFailed: err != nil}
		}
		if ready(ctx, client, port, record.PID) {
			// A ready response must not outlive the process fence that owns it.
			current, err := c.processState(context.Background(), component)
			if err == nil && current.Alive && current.Matches && current.PID == state.PID {
				return nil
			}
			continue
		}
		select {
		case <-ctx.Done():
			return &readinessError{component: component, deadlineExceeded: true, state: state}
		case <-ticker.C:
		}
	}
}

var postgresVersionPattern = regexp.MustCompile(`\b([0-9]+\.[0-9]+)(?:\.[0-9]+)?\b`)
var accountPattern = regexp.MustCompile(`^acc_[a-z2-7]+$`)
