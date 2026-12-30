package worker

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestHealthHandlerSeparatesLivenessStartupAndReadiness(t *testing.T) {
	dependencyErr := errors.New("database secret details")
	state := &healthState{
		ready: func(context.Context) error { return dependencyErr },
	}
	handler := healthHandler(state)

	if status, _ := requestHealth(t, handler, "/livez"); status != http.StatusOK {
		t.Fatalf("/livez before startup = %d, want 200", status)
	}
	if status, _ := requestHealth(t, handler, "/startupz"); status != http.StatusServiceUnavailable {
		t.Fatalf("/startupz before startup = %d, want 503", status)
	}
	if status, body := requestHealth(t, handler, "/readyz"); status != http.StatusServiceUnavailable ||
		strings.Contains(body, dependencyErr.Error()) {
		t.Fatalf("/readyz before startup = %d %q", status, body)
	}

	state.started.Store(true)
	if status, _ := requestHealth(t, handler, "/startupz"); status != http.StatusOK {
		t.Fatalf("/startupz after startup = %d, want 200", status)
	}
	if status, body := requestHealth(t, handler, "/readyz"); status != http.StatusServiceUnavailable ||
		strings.Contains(body, dependencyErr.Error()) {
		t.Fatalf("/readyz with failed dependency = %d %q", status, body)
	}
	state.ready = func(context.Context) error { return nil }
	if status, _ := requestHealth(t, handler, "/readyz"); status != http.StatusOK {
		t.Fatalf("/readyz with healthy dependency = %d, want 200", status)
	}
}

var readinessRuntimeRows = []struct {
	name    string
	local   bool
	runtime string
}{
	{name: "hosted/runtime_empty"},
	{name: "hosted/runtime_local", runtime: "local"},
	{name: "local/runtime_empty", local: true},
	{name: "local/runtime_local", local: true, runtime: "local"},
}

// The local cell that started this program reads its process ID from the
// readiness answer, ready or not. Hosted answers stay without it, also when the
// program inherits the local cell's selection in its environment.
func TestReadinessNamesTheProcessOnlyInTheLocalRuntime(t *testing.T) {
	for _, row := range readinessRuntimeRows {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("WITSELF_RUNTIME", row.runtime)
			var dependency error
			state := &healthState{local: row.local, ready: func(context.Context) error { return dependency }}
			handler := healthHandler(state)
			answer := func(path string, status int, named bool) {
				t.Helper()
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
				var want []string
				if named && row.local {
					want = []string{strconv.Itoa(os.Getpid())}
				}
				if w.Code != status || !slices.Equal(w.Header().Values("X-Witself-Process-ID"), want) {
					t.Fatalf("%s with status %d names the wrong process, or names one where it must not", path, w.Code)
				}
			}
			answer("/readyz", http.StatusServiceUnavailable, true) // before startup
			state.started.Store(true)
			answer("/readyz", http.StatusOK, true)
			dependency = errors.New("database secret details")
			answer("/readyz", http.StatusServiceUnavailable, true)
			for _, path := range []string{"/livez", "/startupz", "/healthz"} {
				answer(path, http.StatusOK, false)
			}
		})
	}
}

// The configuration alone selects the process ID in a running worker.
func TestRegistryNamesTheProcessOnlyForALocalCell(t *testing.T) {
	for _, row := range readinessRuntimeRows {
		t.Run(row.name, func(t *testing.T) {
			t.Setenv("WITSELF_RUNTIME", row.runtime)
			var want []string
			if row.local {
				want = []string{strconv.Itoa(os.Getpid())}
			}
			healthAddr, metricsAddr := unusedWorkerAddresses(t)
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() {
				done <- NewRegistry().Run(ctx, Config{HealthAddr: healthAddr, MetricsAddr: metricsAddr, ShutdownTimeout: time.Second, LocalRuntime: row.local})
			}()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("Run after cancellation = %v", err)
				}
			}()
			client := &http.Client{Timeout: time.Second}
			defer client.CloseIdleConnections()
			waitWorkerStarted(t, client, healthAddr, 10*time.Second)
			response, err := client.Get("http://" + healthAddr + "/readyz")
			if err != nil {
				t.Fatal("the running worker did not answer")
			}
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK || !slices.Equal(response.Header.Values("X-Witself-Process-ID"), want) {
				t.Fatal("the running worker names its process against its configuration")
			}
		})
	}
}

func TestLocalRuntimeSyncReadinessDoesNotChangeCore(t *testing.T) {
	state := &healthState{}
	state.started.Store(true)
	before := healthHandler(state)
	status, body := requestHealth(t, before, "/readyz")
	if status != http.StatusOK || body != "ok\n" {
		t.Fatal("core readiness baseline changed")
	}
	if status, _ := requestHealth(t, before, "/sync-readyz"); status != http.StatusNotFound {
		t.Fatal("unselected worker registered sync readiness")
	}
	state.syncReady = func(context.Context) error { return errors.New("private sync diagnostic") }
	after := healthHandler(state)
	if gotStatus, gotBody := requestHealth(t, after, "/readyz"); gotStatus != status || gotBody != body {
		t.Fatal("sync selection changed core readiness bytes")
	}
	if status, body := requestHealth(t, after, "/sync-readyz"); status != http.StatusServiceUnavailable || body != "local sync schema is not ready\n" {
		t.Fatal("sync refusal did not use a fixed value-free response")
	}
	state.syncReady = func(context.Context) error { return nil }
	if status, body := requestHealth(t, after, "/sync-readyz"); status != http.StatusOK || body != "ok\n" {
		t.Fatal("installed sync schema did not become ready")
	}
	state.started.Store(false)
	if status, _ := requestHealth(t, after, "/sync-readyz"); status != http.StatusServiceUnavailable {
		t.Fatal("sync readiness bypassed worker startup")
	}
}

func TestMetricsAreBoundedAndContainRetentionCounts(t *testing.T) {
	registry := NewRegistry()
	if err := registry.Register(Job{Name: "transcript_retention", Run: blockingJob}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(Job{Name: "message_rate_bucket_cleanup", Run: blockingJob}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(Job{Name: "agent_email_rate_bucket_cleanup", Run: blockingJob}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(Job{Name: "agent_email_outbound", Run: blockingJob}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(Job{Name: "account_purge", Run: blockingJob}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(Job{Name: "tenant/id", Run: blockingJob}); err == nil {
		t.Fatal("registered an unsafe, unbounded job label")
	}

	metrics := registry.Metrics()
	metrics.now = func() time.Time { return time.Unix(1234, 0) }
	metrics.setJobRunning("transcript_retention", true)
	metrics.setJobRunning("message_rate_bucket_cleanup", true)
	metrics.setJobRunning("agent_email_rate_bucket_cleanup", true)
	metrics.setJobRunning("agent_email_outbound", true)
	metrics.setJobRunning("account_purge", true)
	metrics.RecordJobFailure("transcript_retention")
	metrics.RecordJobFailure("message_rate_bucket_cleanup")
	metrics.RecordJobFailure("agent_email_rate_bucket_cleanup")
	metrics.RecordJobFailure("agent_email_outbound")
	metrics.RecordJobFailure("account_purge")
	metrics.RecordJobFailure("tenant_secret")
	metrics.ObserveRetentionBatch("enforce", RetentionResultSuccess, RetentionCounts{
		Scanned:                7,
		SkippedLocked:          1,
		Eligible:               5,
		Deleted:                4,
		DeferredEvidence:       1,
		ReleasedCurationInputs: 2,
		ScanCapped:             true,
	})
	metrics.ObserveRetentionBatch("account_private", RetentionResultSuccess, RetentionCounts{Deleted: 99})
	metrics.ObserveMessageRetentionBatch("enforce", RetentionResultSuccess, MessageRetentionCounts{
		Scanned:          5,
		EligibleThreads:  4,
		DeletedThreads:   3,
		DeletedMessages:  8,
		DeferredEvidence: 1,
		DeferredActive:   1,
		DeferredLocked:   2,
		DeferredOversize: 3,
		DeferredBudget:   4,
		RepairedActivity: 5,
		ScanCapped:       true,
	})
	metrics.ObserveMessageRetentionBatch(
		"account_private",
		RetentionResultSuccess,
		MessageRetentionCounts{DeletedMessages: 99},
	)
	metrics.ObserveAgentEmailRetentionBatch(
		"enforce",
		RetentionResultSuccess,
		AgentEmailRetentionCounts{
			Scanned:               9,
			Eligible:              7,
			Deleted:               6,
			DeletedRawBytes:       4096,
			DeferredActive:        1,
			DeferredLocked:        2,
			DeferredOversize:      3,
			DeferredBudget:        4,
			ClearedDuplicateLinks: 5,
			DeletedCanaryProofs:   1,
			ScannedOutbound:       8,
			EligibleOutbound:      7,
			DeletedOutbound:       6,
			DeletedOutboundBytes:  3072,
			ScannedProviderEvents: 5,
			DeletedProviderEvents: 4,
			ScannedSuppressions:   3,
			EligibleSuppressions:  2,
			DeletedSuppressions:   1,
			ScanCapped:            true,
		},
	)
	metrics.ObserveAgentEmailRetentionBatch(
		"account_private",
		RetentionResultSuccess,
		AgentEmailRetentionCounts{Deleted: 99},
	)
	metrics.ObserveAccountPurgeBatch("enforce", RetentionResultSuccess, AccountPurgeCounts{
		Scanned:                     7,
		SkippedLocked:               1,
		Eligible:                    5,
		PurgedAccounts:              4,
		DeletedRows:                 12,
		DeferredVaultLifecycle:      1,
		AttachmentInvariantFailures: 2,
		ProvisionReceiptScrubs:      3,
	})
	metrics.ObserveAccountPurgeBatch(
		"account_private",
		RetentionResultSuccess,
		AccountPurgeCounts{DeletedRows: 99},
	)
	metrics.ObserveAccountPurgeBatch(
		"enforce",
		RetentionResult("account_private"),
		AccountPurgeCounts{DeletedRows: 99},
	)
	metrics.ObserveMessageRateBucketCleanupBatch(RetentionResultSuccess, 7)
	metrics.ObserveMessageRateBucketCleanupBatch(RetentionResultNoWork, 0)
	metrics.ObserveMessageRateBucketCleanupBatch(RetentionResultError, 0)
	metrics.ObserveMessageRateBucketCleanupBatch(RetentionResult("account_private"), 99)
	metrics.ObserveMessageRateBucketCleanupBatch(RetentionResultSuccess, 0)
	metrics.ObserveAgentEmailRateBucketCleanupBatch(RetentionResultSuccess, 11)
	metrics.ObserveAgentEmailRateBucketCleanupBatch(RetentionResultNoWork, 0)
	metrics.ObserveAgentEmailRateBucketCleanupBatch(RetentionResultError, 0)
	metrics.ObserveAgentEmailRateBucketCleanupBatch(RetentionResult("account_private"), 99)
	metrics.ObserveAgentEmailRateBucketCleanupBatch(RetentionResultSuccess, 0)
	metrics.ObserveAgentEmailOutboundBatch(RetentionResultSuccess, AgentEmailOutboundCounts{
		Claimed:           8,
		Accepted:          4,
		Delivered:         1,
		Retried:           1,
		Bounced:           1,
		Rejected:          1,
		Ambiguous:         1,
		Canceled:          1,
		ExpiredReconciled: 2,
	})
	metrics.ObserveAgentEmailOutboundBatch(RetentionResultNoWork, AgentEmailOutboundCounts{})
	metrics.ObserveAgentEmailOutboundBatch(RetentionResultError, AgentEmailOutboundCounts{})
	metrics.ObserveAgentEmailOutboundBatch(
		RetentionResult("account_private"),
		AgentEmailOutboundCounts{Claimed: 99},
	)
	metrics.ObserveAgentEmailOutboundBatch(
		RetentionResultNoWork,
		AgentEmailOutboundCounts{Claimed: 99},
	)

	var output strings.Builder
	metrics.writePrometheus(&output)
	text := output.String()
	for _, want := range []string{
		`witself_worker_up 1`,
		`witself_worker_job_running{job="transcript_retention"} 1`,
		`witself_worker_job_failures_total{job="transcript_retention"} 1`,
		`witself_worker_job_running{job="message_rate_bucket_cleanup"} 1`,
		`witself_worker_job_failures_total{job="message_rate_bucket_cleanup"} 1`,
		`witself_worker_job_running{job="agent_email_rate_bucket_cleanup"} 1`,
		`witself_worker_job_failures_total{job="agent_email_rate_bucket_cleanup"} 1`,
		`witself_worker_job_running{job="agent_email_outbound"} 1`,
		`witself_worker_job_failures_total{job="agent_email_outbound"} 1`,
		`witself_worker_job_running{job="account_purge"} 1`,
		`witself_worker_job_failures_total{job="account_purge"} 1`,
		`witself_worker_retention_batches_total{mode="enforce",result="success"} 1`,
		`witself_worker_retention_items_total{mode="enforce",kind="deleted"} 4`,
		`witself_worker_retention_items_total{mode="enforce",kind="scan_capped_batches"} 1`,
		`witself_worker_retention_last_success_timestamp_seconds{mode="enforce"} 1234`,
		`witself_worker_message_retention_batches_total{mode="enforce",result="success"} 1`,
		`witself_worker_message_retention_items_total{mode="enforce",kind="deleted_threads"} 3`,
		`witself_worker_message_retention_items_total{mode="enforce",kind="deleted_messages"} 8`,
		`witself_worker_message_retention_items_total{mode="enforce",kind="deferred_locked"} 2`,
		`witself_worker_message_retention_items_total{mode="enforce",kind="deferred_oversize"} 3`,
		`witself_worker_message_retention_items_total{mode="enforce",kind="deferred_budget"} 4`,
		`witself_worker_message_retention_items_total{mode="enforce",kind="repaired_activity"} 5`,
		`witself_worker_message_retention_items_total{mode="enforce",kind="scan_capped_batches"} 1`,
		`witself_worker_message_retention_last_success_timestamp_seconds{mode="enforce"} 1234`,
		`witself_worker_agent_email_retention_batches_total{mode="enforce",result="success"} 1`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="deleted"} 6`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="deleted_raw_bytes"} 4096`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="deferred_active"} 1`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="cleared_duplicate_links"} 5`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="deleted_canary_proofs"} 1`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="scanned_outbound"} 8`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="eligible_outbound"} 7`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="deleted_outbound"} 6`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="deleted_outbound_bytes"} 3072`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="scanned_provider_events"} 5`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="deleted_provider_events"} 4`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="scanned_suppressions"} 3`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="eligible_suppressions"} 2`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="deleted_suppressions"} 1`,
		`witself_worker_agent_email_retention_items_total{mode="enforce",kind="scan_capped_batches"} 1`,
		`witself_worker_agent_email_retention_last_success_timestamp_seconds{mode="enforce"} 1234`,
		`witself_worker_account_purge_batches_total{mode="enforce",result="success"} 1`,
		`witself_worker_account_purge_items_total{mode="enforce",kind="purged_accounts"} 4`,
		`witself_worker_account_purge_items_total{mode="enforce",kind="deleted_rows"} 12`,
		`witself_worker_account_purge_items_total{mode="enforce",kind="deferred_vault_lifecycle"} 1`,
		`witself_worker_account_purge_items_total{mode="enforce",kind="attachment_invariant_failures"} 2`,
		`witself_worker_account_purge_items_total{mode="enforce",kind="provision_receipt_scrubs"} 3`,
		`witself_worker_account_purge_last_success_timestamp_seconds{mode="enforce"} 1234`,
		`witself_worker_message_rate_bucket_cleanup_batches_total{result="success"} 1`,
		`witself_worker_message_rate_bucket_cleanup_batches_total{result="no_work"} 1`,
		`witself_worker_message_rate_bucket_cleanup_batches_total{result="error"} 1`,
		`witself_worker_message_rate_bucket_cleanup_deleted_rows_total 7`,
		`witself_worker_message_rate_bucket_cleanup_last_success_timestamp_seconds 1234`,
		`witself_worker_agent_email_rate_bucket_cleanup_batches_total{result="success"} 1`,
		`witself_worker_agent_email_rate_bucket_cleanup_batches_total{result="no_work"} 1`,
		`witself_worker_agent_email_rate_bucket_cleanup_batches_total{result="error"} 1`,
		`witself_worker_agent_email_rate_bucket_cleanup_deleted_rows_total 11`,
		`witself_worker_agent_email_rate_bucket_cleanup_last_success_timestamp_seconds 1234`,
		`witself_worker_agent_email_outbound_batches_total{result="success"} 1`,
		`witself_worker_agent_email_outbound_batches_total{result="no_work"} 1`,
		`witself_worker_agent_email_outbound_batches_total{result="error"} 1`,
		`witself_worker_agent_email_outbound_items_total{kind="claimed"} 8`,
		`witself_worker_agent_email_outbound_items_total{kind="accepted"} 4`,
		`witself_worker_agent_email_outbound_items_total{kind="expired_reconciled"} 2`,
		`witself_worker_agent_email_outbound_last_success_timestamp_seconds 1234`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("metrics missing %q:\n%s", want, text)
		}
	}
	for _, forbidden := range []string{"tenant/id", "tenant_secret", "account_private", "99"} {
		if strings.Contains(text, forbidden) {
			t.Errorf("metrics exposed unregistered or unbounded value %q:\n%s", forbidden, text)
		}
	}
}

func TestRegistryRunsJobsSeparatelyAndStopsGracefully(t *testing.T) {
	registry := NewRegistry()
	started := make(chan string, 2)
	for _, name := range []string{
		"avatar_style_rollout",
		"message_rate_bucket_cleanup",
		"agent_email_rate_bucket_cleanup",
		"agent_email_outbound",
		"transcript_retention",
		"message_retention",
		"agent_email_retention",
		"account_purge",
	} {
		if err := registry.Register(Job{
			Name: name,
			Run: func(ctx context.Context) error {
				started <- name
				<-ctx.Done()
				return nil
			},
		}); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- registry.Run(ctx, Config{
			HealthAddr:      "127.0.0.1:0",
			MetricsAddr:     "127.0.0.1:0",
			ShutdownTimeout: time.Second,
		})
	}()
	seen := map[string]bool{}
	for range 8 {
		select {
		case name := <-started:
			seen[name] = true
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for separate job loops")
		}
	}
	if !seen["avatar_style_rollout"] ||
		!seen["message_rate_bucket_cleanup"] ||
		!seen["agent_email_rate_bucket_cleanup"] ||
		!seen["agent_email_outbound"] ||
		!seen["transcript_retention"] ||
		!seen["message_retention"] ||
		!seen["agent_email_retention"] ||
		!seen["account_purge"] {
		t.Fatalf("started jobs = %#v", seen)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("graceful runtime stop: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runtime did not stop after cancellation")
	}
}

func TestRegistryCancelsSiblingWhenJobStopsUnexpectedly(t *testing.T) {
	registry := NewRegistry()
	siblingCanceled := make(chan struct{})
	if err := registry.Register(Job{
		Name: "unexpected",
		Run:  func(context.Context) error { return errors.New("boom") },
	}); err != nil {
		t.Fatal(err)
	}
	if err := registry.Register(Job{
		Name: "sibling",
		Run: func(ctx context.Context) error {
			<-ctx.Done()
			close(siblingCanceled)
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	err := registry.Run(context.Background(), Config{
		HealthAddr:      "127.0.0.1:0",
		MetricsAddr:     "127.0.0.1:0",
		ShutdownTimeout: time.Second,
	})
	if err == nil || !strings.Contains(err.Error(), "unexpected") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("unexpected exit error = %v", err)
	}
	select {
	case <-siblingCanceled:
	default:
		t.Fatal("sibling job was not canceled")
	}
}

func requestHealth(t *testing.T, handler http.Handler, path string) (int, string) {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	return response.Code, response.Body.String()
}

func blockingJob(ctx context.Context) error {
	<-ctx.Done()
	return nil
}

func TestValidLabelName(t *testing.T) {
	for _, valid := range []string{"a", "avatar_style_rollout", "worker2"} {
		if !validLabelName(valid) {
			t.Errorf("validLabelName(%q) = false", valid)
		}
	}
	if validLabelName("a" + strings.Repeat("b", 63)) {
		t.Error("validLabelName accepted a 64-byte label")
	}
	for _, invalid := range []string{"", "2worker", "UPPER", "tenant/id", "with-dash"} {
		if validLabelName(invalid) {
			t.Errorf("validLabelName(%q) = true", invalid)
		}
	}
}
