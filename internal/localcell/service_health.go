package localcell

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"time"

	"github.com/witwave-ai/witself/internal/runtimeconfig"
	"github.com/witwave-ai/witself/internal/store"
)

var errServiceHealth = errors.New("service_authenticated_health_failed")

type serviceHealthProgress struct{ site string }
type serviceHealthProgressKey struct{}

// The progress pointer belongs to the synchronous supervisor hook invocation.
// It retains the last sub-step when cancellation interrupts that invocation.
func withServiceHealthProgress(ctx context.Context, progress *serviceHealthProgress) context.Context {
	return context.WithValue(ctx, serviceHealthProgressKey{}, progress)
}

func serviceHealthSite(site string) string {
	switch site {
	case "health_lock", "health_tree", "health_database", "health_credential", "health_probe", "health_ready":
		return site
	default:
		return "unknown"
	}
}

func serviceHealthStep(ctx context.Context, site string) string {
	site = serviceHealthSite(site)
	if progress, ok := ctx.Value(serviceHealthProgressKey{}).(*serviceHealthProgress); ok {
		progress.site = site
	}
	return site
}

type serviceHealthCredential struct {
	InstallationID string `json:"installation_id"`
	AccountID      string `json:"account_id"`
	OperatorID     string `json:"operator_id"`
	Bearer         string `json:"bearer"`
}

// ServiceHealth requires the existing native process fences, exact database
// schema/account readiness, and an authenticated loopback API identity response.
// No credential or underlying connection error is returned to the caller.
func (c *Cell) ServiceHealth(parent context.Context) (result error) {
	ctx, cancel := c.deadline(parent)
	defer cancel()
	site := serviceHealthStep(ctx, "health_lock")
	defer func() { result = serviceFailureAt(result, site) }()
	lock, err := c.own(ctx, false)
	if errors.Is(err, ErrLocked) {
		return err
	}
	if err != nil {
		return serviceContextReadFailure(ctx, err, errServiceHealth)
	}
	defer func() { _ = lock.Close() }()
	site = serviceHealthStep(ctx, "health_tree")
	d, err := c.serviceDescriptor(ctx)
	if err != nil || d.DesiredState != "running" || d.Faulted {
		return serviceContextReadFailure(ctx, err, errServiceHealth)
	}
	if err := c.serviceStartFence(ctx); err != nil {
		return serviceContextReadFailure(ctx, err, errServiceHealth)
	}
	live, err := c.serviceLiveTree(ctx)
	if err != nil {
		return err
	}
	m, err := readManifest(ctx, c.cfg.Root)
	if err != nil || m.AccountID == "" {
		return serviceContextReadFailure(ctx, err, errServiceHealth)
	}
	if err := c.maintenanceFenceAllows(ctx, 0); err != nil {
		return err
	}
	role, password, err := c.healthPrincipal(ctx, m)
	if err != nil {
		return serviceContextReadFailure(ctx, err, errServiceHealth)
	}
	site = serviceHealthStep(ctx, "health_database")
	dsn := localDatabaseURL(m.Ports.Postgres, m.Database, role, password, false)
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return errServiceHealth
	}
	defer st.Close()
	if m.PrincipalLayoutVersion != 0 && st.VerifyManagedRuntimePrincipal(ctx, store.SyncPrincipalMaintenance) != nil {
		return ErrLocalRuntimeLoginOwnsTables
	}
	if err := runtimeconfig.CheckReady(ctx, st, store.SchemaVersion(), m.AccountID); err != nil {
		return errServiceHealth
	}
	site = serviceHealthStep(ctx, "health_credential")
	credential, err := c.serviceAPICredential(ctx, st, m)
	if err != nil {
		return err
	}
	site = serviceHealthStep(ctx, "health_probe")
	client := localHTTPClient()
	defer client.CloseIdleConnections()
	if err := serviceAuthenticatedProbe(ctx, client, "http://"+addr(m.Ports.ServerAPI), credential); err != nil {
		return err
	}
	site = serviceHealthStep(ctx, "health_ready")
	if !ready(ctx, client, m.Ports.ServerHealth, live["server"]) || !ready(ctx, client, m.Ports.WorkerHealth, live["worker"]) {
		return errServiceHealth
	}
	site = serviceHealthStep(ctx, "health_tree")
	last, err := c.serviceLiveTree(ctx)
	if err == nil && !maps.Equal(live, last) {
		// A record that changed in between names a program that did not answer.
		return errServiceHealth
	}
	return err
}

func (c *Cell) healthDSN(ctx context.Context, m *Manifest) (string, error) {
	role, password, err := c.healthPrincipal(ctx, m)
	if err != nil {
		return "", err
	}
	return localDatabaseURL(m.Ports.Postgres, m.Database, role, password, false), nil
}

func (c *Cell) healthPrincipal(ctx context.Context, m *Manifest) (string, string, error) {
	purpose := credentialBootstrap
	if m.PrincipalLayoutVersion != 0 {
		purpose = credentialMaintenance
	}
	password, err := c.credentialPassword(ctx, m, purpose)
	if err != nil {
		return "", "", err
	}
	role, err := credentialRole(purpose)
	return role, password, err
}

func (c *Cell) healthStore(ctx context.Context, m *Manifest) (*store.Store, error) {
	dsn, err := c.healthDSN(ctx, m)
	if err != nil {
		return nil, serviceContextReadFailure(ctx, err, errServiceHealth)
	}
	st, err := store.Open(ctx, dsn)
	if err != nil {
		return nil, errServiceHealth
	}
	if m.PrincipalLayoutVersion != 0 && st.VerifyManagedRuntimePrincipal(ctx, store.SyncPrincipalMaintenance) != nil {
		st.Close()
		return nil, ErrLocalRuntimeLoginOwnsTables
	}
	return st, nil
}

// serviceLiveTree returns the process ID of every component, each of which it
// found alive under its own record.
func (c *Cell) serviceLiveTree(ctx context.Context) (map[string]int, error) {
	if err := c.verifyAll(ctx); err != nil {
		return nil, serviceContextReadFailure(ctx, err, errServiceHealth)
	}
	live := make(map[string]int, 3)
	for _, component := range []string{"postgres", "server", "worker"} {
		s, err := c.processState(ctx, component)
		if err != nil || !s.Alive || !s.Matches {
			return nil, serviceContextReadFailure(ctx, err, errServiceHealth)
		}
		live[component] = s.PID
	}
	return live, nil
}

// The current API has no health-only token profile. Use the existing operator
// credential contract, keep the dedicated credential private, and only issue
// read-only whoami requests. Scope reduction belongs to the future role split.
type serviceHealthCredentialStore interface {
	EnsureRootOperator(context.Context, string) (string, error)
	CreateOperatorToken(context.Context, string, string, string, *time.Duration) (string, string, *time.Time, error)
	RevokeToken(context.Context, string, string, string) error
}

func (c *Cell) serviceAPICredential(ctx context.Context, st serviceHealthCredentialStore, m *Manifest) (serviceHealthCredential, error) {
	var credential serviceHealthCredential
	path := c.path("service", "api.secret")
	err := servicePrivateRecord(path)
	if err == nil {
		if err := readJSON(ctx, path, &credential); err != nil {
			return credential, serviceContextReadFailure(ctx, err, errServiceHealth)
		}
		if credential.InstallationID != m.InstallationID || credential.AccountID != m.AccountID || credential.OperatorID == "" || credential.Bearer == "" {
			return credential, errServiceHealth
		}
		return credential, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return credential, errServiceHealth
	}
	owner, err := st.EnsureRootOperator(ctx, m.AccountID)
	if err != nil {
		return credential, errServiceHealth
	}
	bearer, tokenID, _, err := st.CreateOperatorToken(ctx, m.AccountID, owner, "local service health", nil)
	if err != nil {
		return credential, errServiceHealth
	}
	credential = serviceHealthCredential{m.InstallationID, m.AccountID, owner, bearer}
	if err := writeAtomic(path, credential, nil); err != nil {
		_ = st.RevokeToken(ctx, m.AccountID, owner, tokenID)
		return serviceHealthCredential{}, errServiceHealth
	}
	return credential, nil
}

func serviceAuthenticatedProbe(ctx context.Context, client *http.Client, endpoint string, credential serviceHealthCredential) error {
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return errServiceHealth
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/v1/auth/whoami?challenge="+base64.RawURLEncoding.EncodeToString(nonce[:]), nil)
	if err != nil {
		return errServiceHealth
	}
	req.Header.Set("Authorization", "Bearer "+credential.Bearer)
	req.Header.Set("Cache-Control", "no-store")
	res, err := client.Do(req)
	if err != nil {
		return errServiceHealth
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return errServiceHealth
	}
	var result struct {
		Principal struct {
			Kind       string `json:"kind"`
			AccountID  string `json:"account_id"`
			OperatorID string `json:"operator_id"`
		} `json:"principal"`
	}
	decoder := json.NewDecoder(io.LimitReader(res.Body, 8192))
	if decoder.Decode(&result) != nil || decoder.Decode(new(any)) != io.EOF || result.Principal.Kind != "operator" || result.Principal.AccountID != credential.AccountID || result.Principal.OperatorID != credential.OperatorID {
		return errServiceHealth
	}
	return nil
}
