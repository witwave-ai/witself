# Witself Observability And Operations

Status: draft. This document defines the observability and Kubernetes
operations requirements for `witself-server` and `witself-worker`.

The canonical [Feature Status](feature-status.md) scorecard applies this
operational bar to every feature. Instrumentation alone does not pass its
observability gate without continuous collection, alert routing, and a tested
external receiver.

Implementation status (2026-07-16): the server now exports `witself_up`,
bounded route-template HTTP request/in-flight/latency metrics, narrative-memory
domain-operation and recall counters/histograms, vector coverage/fallback
counters, and curation domain-call counters. The curation counter records
completed API-backed calls, including successful idempotent replays; it does
not claim that every call caused a state transition or lease event. Durable run
transitions, lease claim/renew/release/fence/expiry events, queue-age gauges,
and the other families in the larger table remain pending. Labels are restricted to server-controlled enums,
principal kinds, and route templates. Tenant identifiers, concrete URL paths,
memory or message content, vector/profile values, database metadata, and error
text are never collected. Families not named in this implementation note are
still pending rather than silently implied by the document.

Server memory instrumentation (2026-10-09): `/metrics` samples the Go runtime
at scrape time. All six series are unlabelled:

| Metric | Type | Meaning |
|---|---|---|
| `witself_go_heap_live_bytes` | gauge | Live heap after the most recent GC. |
| `witself_go_heap_goal_bytes` | gauge | Current GC heap goal. |
| `witself_go_memory_total_bytes` | gauge | Go total memory minus heap pages released to the OS. |
| `witself_go_memory_limit_bytes` | gauge | Go soft limit; 9223372036854775807 means unlimited. |
| `witself_go_gc_cycles_total` | counter | Completed GC cycles. |
| `witself_container_memory_limit_bytes` | gauge | Finite cgroup limit found at startup, or 0 when none. |

The server and worker detect cgroup v2, then v1, before opening the store or
starting listeners or jobs. A finite limit sets the Go soft limit to 75% using
`L/4*3`: 201326592 bytes for a 256Mi server and 402653184 for a 512Mi worker.
The reserve allows for GC overshoot, non-Go resident memory, and dirty spool
page cache. A present `GOMEMLIMIT`, including `off` or an empty value, preserves
the operator's setting; its value is never logged. On the server, detection
also supplies the container gauge and import sampler. Startup emits exactly
one memory line:

```text
<prefix>: memory limit applied source="cgroup-v2" cgroup_limit=<L> soft_limit=<limit> factor_percent=75
<prefix>: memory limit unchanged source="env" cgroup_source="cgroup-v2" cgroup_limit=<L> soft_limit=<limit>
<prefix>: memory limit unchanged source="none" reason="no_cgroup_file"
```

The applied and detected source can also be `cgroup-v1`; an env override can
have `cgroup_source="none"` with limit 0. No-limit reasons are `no_cgroup_file`,
`unlimited`, `unreadable`, or `unparseable`. The prefix is `witself-server` or
`witself-worker`. Detection failures do not prevent startup.

Before serving, the server removes direct regular files matching
`^witself-(backup-validate|account-import|self-export)-[0-9]{1,10}\.tar\.gz$`
from `os.TempDir()`, then emits:

```text
witself-server: stale archive spool sweep dir=%q removed=%d bytes=%d failed=%d
```

Symlinks, directories, nested files, and near-matching names survive. Removal
failures are counted and are not fatal. This assumes one witself-server per
temp directory. The chart uses a per-pod `/tmp` emptyDir; self-hosters running
multiple servers on one host must give each server its own `TMPDIR`. The worker
does not sweep.

Every call that reaches the importer, after request-ID validation, uses a fresh
tracker and emits value-free telemetry, including backup validation and
evacuation leases: counts, sizes, runtime memory, canonical table names, and IDs
from the request. Row content, archive
column names, manifest IDs, and error text never enter these lines. Purpose is
`backup_validation`, `evacuation_import`, or `import`; `<ref>` is `backup_id=%q`
for validation, `evacuation_id=%q` for evacuation, and absent for plain import.
A row of at least 4 MiB is logged immediately before decoding, even if decoding
fails. Rows of at least 1 MiB are sampled after processing. Each completed chunk
emits an entry line, and every call that reaches the importer, after request-ID
validation, emits one deferred summary:

```text
<prefix>: account import large row purpose=%q account_id=%q <ref> table=%q chunk=%d row_bytes=%d go_live=%d go_total=%d go_limit=%d anon=%d rss=%d
<prefix>: account import entry purpose=%q account_id=%q <ref> table=%q chunk=%d entry_bytes=%d rows=%d largest_row_bytes=%d large_rows=%d go_live=%d go_goal=%d go_total=%d go_limit=%d anon=%d file=%d rss=%d rss_hwm=%d
<prefix>: account import memory purpose=%q account_id=%q <ref> outcome=%q entries=%d rows=%d largest_row_bytes=%d largest_row_table=%q max_go_total=%d max_go_total_table=%q max_go_total_chunk=%d max_anon=%d max_anon_table=%q max_anon_chunk=%d max_go_live=%d max_rss=%d rss_hwm=%d memory_peak=%d file=%d go_limit=%d duration=%s
```

Numbers are base-10 integers; -1 means unavailable. Outcomes are `ok`, `canceled`
(including deadline expiry), or `error`. Tables are canonical names or `unknown`;
unset summary table maxima are `none`, with chunk -1. An import with no completed
entries has largest row size 0 and largest-row table `none`. Entry row sizes are
archived bytes before upgrade; large-row lines use bytes after upgrade. Entry
`go_total`, `anon`, and `rss` are maxima across that entry's samples. Summary
maxima include samples from unfinished entries. `rss` is current process RSS;
`rss_hwm` is its high-water mark. Both exclude spool page cache. `memory_peak`
and `file` are informational: spool page cache is charged to the container,
so neither cgroup `memory.peak` nor `memory.current` isolates Go heap pressure.
Use Go total, anonymous memory, and the row/entry sequence to investigate pressure.
These samples are observations, not continuous peak guarantees.

Worker implementation status (2026-07-23): `witself-worker` has private health
and Prometheus listeners, process/job-loop gauges and counters, and value-free
transcript-retention batch and item counters. It runs in a distinct Deployment
with its own metrics Service and optional ServiceMonitor or PodMonitor. Worker
labels are limited to process-defined job names, retention mode, and bounded
result/count classes; tenant identifiers and stored content are never labels.

Control-plane realm-alias guard status (2026-08-02): the authoritative Durable
Object maintains exact value-free open-request counters per realm and account,
plus per-realm allocated-customer counts. Authenticated request-list responses
surface only readiness, configured maxima, used, remaining, and at-limit state
for the caller's scoped realm/account. A bounded legacy rebuild failure emits
one fixed Cloudflare log message with no account, realm, alias, request, or claim
identifier and no error text; count-changing requests remain fail-closed while
rebuilding. Technical-ceiling refusal emits exactly the low-cardinality
Cloudflare JSON event `realm_email_alias_pending_limit_refused` with only
`scope=realm|account` and numeric `limit`; it includes no tenant identifier and
does not append per-refusal durable audit history. Administrative counter
recovery does append one value-free request audit event, then uses bounded
clear, canonical scan, and verification phases before reopening writes. These
counters are admission state, not billable usage and not tenant labels in the
Prometheus plane.

Canonical realm-email and authority-recovery status (2026-08-02): canonical
inventory, control-plane delivery, and edge delivery are independent
exact-`true` gates and are all default-off. Inventory responses report only
bounded progress (`complete`, cycle, accounts/routes scanned, and account-page
completion); failures use the fixed log messages
`realm-email-canonical: inventory configuration is incomplete` or
`realm-email-canonical: inventory tick failed`, with no tenant or route
identifier. Realm-close status exposes only account/realm ids and one closed
phase label; durable alarms retry the fenced operation.

The realm-email-alias authority journal status is deliberately value-free:
enabled/required, exact sequence/hash/epoch fences, pending/fork flags, bounded
scan counts, recovery phase, authority/derived key counts, and state digest.
Neither journal entries nor operator errors are copied into Prometheus labels.
Bootstrap/checkpoint leave an observable write freeze until they complete or an
operator abandons them; a hash fork leaves a permanent local fence. Empty-target recovery exposes bounded
`replay`, `replayed`, `rebuild`, `sealed`, or `failed` state. A sealed target is
not evidence of cutover: no runtime or administrative route automatically
changes the active Durable Object name.

Narrative-memory contract (accepted 2026-07-14): memory observability covers
deterministic search, client-supplied vectors, curation queues/leases/conflicts,
and archive rebuilds. `witself-server` never calls a model, so there are no
backend embedding-provider metrics, credentials, egress checks, or health
probes. See
[narrative-memory-and-curation.md](narrative-memory-and-curation.md).

Sealed-plane custody amendment (accepted 2026-07-18):
[ADR 0003](decisions/0003-client-custodied-agent-vault.md) and the
[client-custodied vault contract](client-custodied-agent-vault.md) define
client-side custody for agent secrets. The backend holds no AVK key material,
calls no KMS for agent secrets, and never decrypts secret values.
Ordinary infrastructure KMS and
storage-encryption references are unaffected.

## Decision

`witself-server` must be instrumented from the beginning. Prometheus-compatible
metrics, Kubernetes health probes, structured logs, and Helm chart support are
part of the server contract, not post-launch extras.

The initial operational surface should include:

- A public API listener, default `:8080`.
- A separate health listener, default `:8081`.
- A separate metrics listener, default `:9090`.
- `GET /livez` on the health listener for Kubernetes liveness probes.
- `GET /readyz` on the health listener for Kubernetes readiness
  probes.
- `GET /startupz` on the health listener for Kubernetes startup
  probes.
- `GET /metrics` on the metrics listener for Prometheus scrape output.
- Structured JSON logs with request IDs and strict redaction.
- Helm values for probes, metrics, ServiceMonitor, PodMonitor, resources,
  autoscaling, disruption budgets, security context, and network policy.

Witself's telemetry spans both planes. The **open plane** (memories and facts)
is instrumented for memory operations, deterministic recall, optional vector
validation/search, curation state, fact operations, policy decisions,
cross-agent access, groups, and inter-agent
messaging; its threat focus is the **integrity and authenticity** of identity
data. The **sealed plane** (secrets and TOTP) is instrumented for encrypted material
delivery, vault lifecycle calls, secret-limit refusals, and cell-wide posture;
these server observations cannot attest to client reveal or TOTP success. Its
threat focus is the
**confidentiality** of credential material. The privacy rules tighten across
both: metrics and logs must never carry memory content, fact values, message
bodies, or embedding vectors, and must never carry secret values, TOTP seeds,
generated TOTP codes, KMS key material, or private keys. The sealed plane keeps
its carve-outs everywhere, including telemetry — secret material is never
embedded, recalled, placed in the self-digest, or plaintext-exported, and is
revealed only through the audited reveal ceremony (see
[secret-model.md](secret-model.md) and [encryption-model.md](encryption-model.md)).

## Listener Model

`witself-server` should use separate listener surfaces for API traffic, health
probes, and metrics.

Default listeners:

| Listener | Default | Purpose | Public exposure |
|---|---:|---|---|
| API | `:8080` | Product API traffic. | May be exposed through ingress or load balancer. |
| Health | `:8081` | Kubernetes and service-manager probes. | Cluster-local only by default. |
| Metrics | `:9090` | Prometheus scraping. | Restricted to monitoring systems by default. |

Health endpoints should not share the public API listener by default. Metrics
should not share either the public API listener or the health listener. This
keeps unauthenticated probes and operational scrape traffic out of the public
serving path and gives Kubernetes, network policy, and service monitors clean
targets.

Metrics must be configurable through server config, environment variables, CLI
flags, and Helm values. The canonical environment variable should be
`WITSELF_METRICS_ENABLED=true|false`. When metrics are disabled, the metrics
listener should not be started and the Helm chart should not render metrics
ServiceMonitor or PodMonitor resources unless explicitly requested in a
development profile.

## Health Probes

Health endpoints must never expose memory content, fact values, message bodies
or payloads, vector values, secret values, TOTP seeds, generated TOTP codes,
raw tokens, database URLs, client model credentials, object-store
credentials, KMS credentials or key material, private keys, passphrases, raw
payment details, wallet credentials, or provider secrets.

Health probes should be served from the dedicated health listener, default
`:8081`. The Helm chart should wire Kubernetes probes directly to this port.

Probe semantics:

| Endpoint | Purpose | Dependency checks |
|---|---|---|
| `/livez` | Process is alive and should not be restarted. | Minimal process-local checks only. |
| `/readyz` | Server can safely receive traffic. | Storage, migrations, and read-only maintenance state; agent-secret custody adds no KMS dependency. |
| `/startupz` | Server completed boot and initial dependency validation. | Startup config, migrations state, and required dependency availability. |
| `/healthz` | Alias for the liveness probe. | Minimal process-local checks only. |

Liveness should be conservative. A transient database, object-store, or KMS
failure should normally make readiness fail, not
force Kubernetes to restart a healthy process. This applies to required
infrastructure dependencies; agent-secret encryption and reveal add no backend
KMS dependency.

Readiness should fail when:

- Required storage is unavailable.
- Required migrations are missing or incompatible.
- PostgreSQL full-text facilities required for universal recall are unavailable.
- Migration-0032 vector tables are missing or invalid. This gates vector
  operations, not lexical memory traffic; no extension is required.
- The server is intentionally in a mode that should not accept ordinary
  traffic.
- The server is draining or shutting down.

There is no embedding provider in server readiness. Missing, stale, or
incompatible client vectors use the PostgreSQL full-text path and are reported
as vector coverage, not dependency health. A deployment with optional vector
support disabled remains ready for all universal memory operations.

Startup should cover slow boot paths such as config validation, first database
connection, migration status checks, full-text index availability,
and migration-0032 vector-table validation. Agent vault keys stay with clients;
startup does not initialize an agent-secret KMS provider.

## Prometheus Metrics

The server should expose Prometheus text-format metrics on `/metrics` from the
dedicated metrics listener, default `:9090`. Managed and self-hosted
deployments should restrict access through network policy, service annotations,
or Prometheus Operator resources.

Metrics should be enabled by default for all server deployments (including
self-hosted Kubernetes), and off only for local/`--dev` mode or when the
operator explicitly disables them. This is the same rule stated in
[server-command-surface.md](server-command-surface.md) and
[helm-chart.md](helm-chart.md).

Initial metric families should include:

| Metric family | Purpose |
|---|---|
| `go_*` and `process_*` | Standard Go runtime and process metrics. |
| `witself_http_requests_total` | HTTP request counts by route template, method, status class, and result. |
| `witself_http_request_duration_seconds` | HTTP request latency histogram by route template and method. |
| `witself_http_in_flight_requests` | In-flight HTTP requests. |
| `witself_auth_attempts_total` | Authentication attempts by principal kind, result, and reason class. |
| `witself_token_operations_total` | Token create, rotate, revoke, and verification operations. |
| `witself_secret_material_deliveries_total` | Implemented ciphertext-material delivery calls by bounded `field_kind` and `result`. Success means the server authorized and returned encrypted material, not that a client decrypted it. |
| `witself_secret_limit_rejections_total` | Implemented non-retryable stored-secret create refusals. Its bounded labels are exactly `limit_dimension="stored_secret"` and `operation="create"`; it never carries an account, realm, agent, secret id, name, value, or error text. |
| `witself_fact_limit_rejections_total` | Implemented non-retryable current-fact capacity refusals. Its bounded labels are exactly `limit_dimension="stored_fact"` and operation from the closed set `create` or `confirm`; it never carries account, realm, agent, subject, predicate, fact/candidate id, usage, maximum, value, or error text. Phase B activates finite defaults only after migration 0078 reconciles every target cell. |
| `witself_memory_limit_rejections_total` | Implemented non-retryable active-memory capacity refusals. Its bounded labels are exactly `limit_dimension="stored_memory"` and operation from the closed set `create`, `supersede`, `restore`, `reactivate`, or `curation_apply`; it never carries account, realm, agent, memory, plan, usage, maximum, content, or error-text labels. |
| `witself_plan_limit_rejections_total` | Implemented non-retryable realm and agent create refusals. Its bounded labels are `limit_dimension="realms"`, legacy `"agents"`, or `"agents_per_realm"`, plus `operation="create"`; it never carries an account, realm, agent, resource name, or error text. |
| `witself_vault_lifecycle_operations_total` | Implemented vault registration, enrollment, and rotation calls by bounded `flow`, `operation`, and `result`, including fence conflicts and successful idempotent replays. |
| `witself_sealed_plane_posture_metrics_up` | Implemented cell-wide posture reader health: 1 for a valid snapshot, 0 on read failure or invalid values; other posture gauges are omitted on failure. |
| `witself_vault_open_rotations`, `witself_vault_oldest_open_rotation_seconds` | Implemented count and oldest age of open rotations, with no tenant labels. |
| `witself_vault_pending_enrollments`, `witself_vault_oldest_pending_enrollment_seconds`, `witself_secret_material_max_agent_deliveries_15m` | Implemented unexpired pending/approved enrollment count and oldest age, plus the largest per-account/agent count of best-effort `secret_read` usage events in the preceding 15 minutes. Only aggregate values leave the store. |
| `witself_support_slo_metrics_up`, `witself_support_unanswered_tickets`, `witself_support_oldest_unanswered_seconds`, `witself_support_newest_unanswered_seconds`, `witself_support_unanswered_urgent_tickets` | Cell-wide, label-free first-response posture, read from `support_tickets` once per scrape. Covers tickets in `open` or `awaiting_admin` with no first response. `_up 0` with no gauges means the read failed or was inconsistent. |
| `witself_memory_operations_total` | Memory domain operations by operation (`add`, `read`, `list`, `history`, `adjust`, `supersede`, `forget`, `restore`, `reactivate`, `evidence_resolve`, `delete`), authenticated principal kind, and result. Authentication or request-decoding failures remain visible in the HTTP family rather than being misreported as completed domain calls. |
| `witself_memory_recalls_total` | Recall requests by mode (`lexical`, `hybrid`), authenticated principal kind, and result. |
| `witself_memory_recall_duration_seconds` | Recall latency histogram by mode and authenticated principal kind. |
| `witself_memory_recall_hits` | Histogram of result counts returned per recall, by mode. |
| `witself_memory_vector_validations_total` | Optional client-vector submissions by operation (`memory`, `query`), validation result, and bounded reason class. |
| `witself_memory_vector_searches_total` | Optional bounded hybrid searches by coverage class (`full`, `partial`, `none`, or `unknown` when the domain call fails before coverage is known) and result. No profile id, model name, or vector value is a label. |
| `witself_memory_vector_search_duration_seconds` | Deterministic JSONB-vector comparison latency by coverage class. |
| `witself_memory_vector_fallbacks_total` | Hybrid requests that used lexical-only ranking because vectors were missing, stale, or incompatible. This is coverage, not provider health. |
| `witself_fact_operations_total` | Fact operations by operation (`set`, `get`, `list`, `delete`, `primary_change`), owner kind, and result. |
| `witself_remember_total` | Deferred metric for a future explicit Witself `remember` action, by `routed_kind` (`fact`, `memory`), owner kind, and result. It never carries captured text. |
| `witself_self_digest_reads_total` | Completed `GET /v1/self` reads, including failures, by closed `surface` (`session_hook`, `prompt_hook`, `other`), `elided` (`true`, `false`), and `result` (`success`, `error`). |
| `witself_self_digest_read_duration_seconds` | Server-side self-digest request latency histogram by the same closed `surface`. The digest path performs no model call. |
| `witself_self_digest_elided_entries` | Histogram of known omitted fact and memory entries per self read, by the same closed `surface`. Includes encoded byte-budget trimming and, only with `include_counts=true`, exact store selection omissions. With counts disabled, pagination overflow is unknown and excluded from this histogram; it still sets `elided=true` on `witself_self_digest_reads_total`. A zero observation therefore does not imply a complete digest. |
| `witself_memory_curation_operations_total` | Completed curation domain calls by operation (`start`, `renew`, `plan`, `apply`, `cancel`, `abandon`, `rollback`) and result. Successful idempotent replays count as calls, not as proven state transitions. |
| `witself_memory_curation_run_transitions_total` | Committed run state transitions, with only closed `from` and `to` labels. Run states are `open`, `planned`, `applied`, `rolled_back`, `abandoned`, `interrupted`, and `conflict`; `from="none"` marks creation, cancellation (including transcript redaction cancellation) becomes `abandoned`, and lease expiry becomes `interrupted`. Successful idempotent replays do not count again. |
| `witself_memory_curation_queue_age_seconds` | Histogram of the oldest due, unclaimed request's age at observation time, aggregated across the cell. This measures queue observations, not the distribution of individual request wait times. No tenant labels; only the standard histogram bucket label `le`. |
| `witself_memory_curation_requests_pending` | Unlabeled cell-wide gauge of unclaimed `queued` and `retry_wait` requests, including requests not yet due, from the same read-only queue snapshot. |
| `witself_memory_curation_queue_metrics_up` | Unlabeled queue reader health: 1 for a valid snapshot, 0 on failure or invalid values. Failed reads omit the queue histogram and pending gauge; committed transition and lease counters remain available. |
| `witself_memory_curation_actions_total` | Caller-authored plan actions by primitive (`create`, `replace`, `supersede`, `relate`, `propose_fact`), mode (`preview`, `apply`, `rollback`), and result. |
| `witself_memory_curation_lease_events_total` | Committed lease events with only the closed `event` label: `start`, `renew`, `expire`, or `reconcile`. Successful idempotent replays do not count again. |
| `witself_session_operations_total` | Session lifecycle operations by `phase` (`start`, `end`), owner kind, and result. |
| `witself_ingest_operations_total` | Ingest runs (CLAUDE.md/AGENTS.md/GEMINI.md import) by `mode` (`dry_run`, `apply`) and result. Source labels are never raw file paths. |
| `witself_ingest_records_total` | Records produced by ingest by `outcome` (`fact_added`, `memory_added`, `duplicate_skipped`). |
| `witself_policy_decisions_total` | Policy evaluations by permission verb, decision (`allow`, `deny`), scope, and owner kind. |
| `witself_crossagent_accesses_total` | Cross-agent identity accesses by permission verb, scope, owner kind, and result. |
| `witself_group_operations_total` | Group operations by operation (`create`, `delete`, `member_add`, `member_remove`) and result. |
| `witself_messages_total` | Messaging events by stage (`sent`, `delivered`, `read`), recipient kind, and result. |
| `witself_message_rate_limit_rejections_total` | Implemented shared message-write budget refusals, including both retryable exhaustion and non-retryable zero/oversized-debit cases. Labels are the closed sets `limit_dimension` (`message_sent`, `message_delivered`, or `unknown`), `scope` (`agent`, `realm`, `recipient`, or `unknown`), and `operation` (`send`, `reply`, `complete`, `request_open`, `request_offer`, `request_complete`, or `unknown`). It never carries account, realm, agent, recipient, request, or message ids; plan/source names; limit/usage/retry values; content; or error text. |
| `witself_account_request_budget_rejections_total` | Optional per-account, per-replica request-budget refusal counter with the closed `class` set `read` and `write`, both exported at zero when enabled. `write` refusals can include the read-only secret field `:access` and `retry-canary:status` POSTs. No tenant id or other identity is a label; no refusal log is written. Absent when disabled. Refusals also count in `witself_http_requests_total` under their real route with `status_class="4xx"`. |
| `witself_account_request_budget_tracked_accounts` | Unlabeled gauge of accounts currently tracked in this replica's bounded request-budget map. No tenant id appears. Absent when the budget is disabled. |
| `witself_account_request_budget_capacity_evictions_total` | Unlabeled counter of request-budget entries evicted for capacity on this replica; idle full-bucket cleanup is excluded. An evicted account starts with full buckets on its next request. No tenant id appears. Starts at zero when enabled and is absent when disabled. |
| `witself_message_processing_operations_total` | Implemented completed processing callback calls, including successful idempotent replays, with only `operation` (`claim`, `renew`, `release`, `request_claim`, `request_renew`, `request_release`, `unknown`) and `result` (`success`, `feature_disabled`, `rate_limited`, `bad_input`, `not_found`, `forbidden`, `plan_limited`, `busy`, `conflict`, `error`). All 70 series start at zero per server process and reset on restart. `busy` is claim contention; `conflict` includes stale fences. Unclassified errors, including cancellation/deadline errors, are `error`; this is not a paging policy. Calls rejected before reaching a configured callback remain in generic HTTP metrics only. These counters do not measure unique messages, durable transitions, active leases or expiry events. No identity, retry key, lease/failure/limit value, plan name, content or error text is collected; scraping invokes no messaging callback. |
| `witself_agent_email_ingests_total` | Signed inbound agent-email deliveries by the single bounded `outcome` label: `retained`, `omitted_capacity`, `over_size`, `storage_full`, `feature_disabled`, `receive_disabled`, `rate_limited`, `unknown_recipient`, `cohort_deferred`, `retry_canary_temporary`, `retry_canary_rejected`, or `error`. `retained` means the accepted message kept its raw MIME, including ordinary text-only mail, while `omitted_capacity` means bounded text and metadata were retained without the attachment-bearing raw payload. `storage_full` is the independent schema-91 cell-ledger refusal; it is not an account-plan limit. `cohort_deferred` counts deliveries that were deferred because the recipient's account is resident in the cell and missing from its receive cohort; the series is exported at 0 from process start wherever ingest is configured. A failed read of the recipient account's status while classifying a deferral is counted as `error`, not `cohort_deferred`, is answered with HTTP 503 `temporary`, and writes no deferral log line. The metric never carries account, realm, agent, address, sender, message id, plan, byte count, limit value, content, or error text. |
| `witself_agent_email_cell_storage_metrics_up`, `witself_agent_email_cell_storage_retained_bytes`, `witself_agent_email_cell_storage_admission_bytes`, `witself_agent_email_cell_storage_hard_bytes`, `witself_agent_email_cell_storage_root_rows`, `witself_agent_email_cell_storage_admission_root_rows`, `witself_agent_email_cell_storage_counted_rows`, `witself_agent_email_cell_storage_hard_counted_rows` | Implemented unlabeled, value-free schema-91 cell-ledger gauges. The server performs one read-only singleton query per scrape under a fixed two-second deadline. A read/query/invariant failure emits only `metrics_up 0` and omits the seven values; it never exports database error text or account/message identity. These are logical charges and thresholds, not PostgreSQL relation size, PVC usage, or billable account allowance. |
| `witself_agent_email_rate_limit_rejections_total` | Signed inbound safety refusals with only closed `limit_dimension`, `scope`, and `source` labels. Account scope is explicit and bounded; no tenant, sender, address, limit value, or arbitrary key becomes a label. |
| `witself_worker_agent_email_outbound_batches_total`, `witself_worker_agent_email_outbound_items_total`, `witself_worker_agent_email_outbound_last_success_timestamp_seconds` | Durable outbound worker health and value-free closed outcomes. No sender, recipient, message, provider id, or error text is a label. |
| `witself_worker_agent_email_retention_batches_total`, `witself_worker_agent_email_retention_items_total`, `witself_worker_agent_email_retention_last_success_timestamp_seconds` | Preview/enforce batch results, bounded inbound/outbound/provider-event/suppression item kinds, and last successful attempt. An errored multi-pass attempt records one error batch with any already-committed counts and does not refresh last-success. |
| `witself_worker_agent_email_rate_bucket_cleanup_batches_total`, `witself_worker_agent_email_rate_bucket_cleanup_deleted_rows_total`, `witself_worker_agent_email_rate_bucket_cleanup_last_success_timestamp_seconds` | Cooperative cleanup across the three physical inbound/outbound limiter tables with bounded result labels and no tenant-derived labels. |
| `witself_worker_transcript_storage_reconcile_units_total{result}`, `witself_worker_transcript_storage_reconcile_entries_total` | Registered, default-off counter reconciliation: bounded corrected/confirmed/raced/busy/anomaly/timeout/error/skipped outcomes and entries measured. No account or transcript labels. |
| `witself_worker_transcript_storage_unverified_shards{state}`, `witself_worker_transcript_storage_reconcile_stuck_units` | Eligible/deferred non-exact shards and runner-local units with three consecutive timeouts. Unverified samples begin only after a successful status read, including lease-held passes. Read per-replica status with `max by (state)`; it lags at most one pass. |
| `witself_message_delivery_duration_seconds` | Send-to-delivery latency histogram by recipient kind. |
| `witself_conversations_total` | Cross-realm conversation/task lifecycle transitions by `conversation_state` (`submitted`, `working`, `input_required`, `auth_required`, `completed`, `failed`, `canceled`) and result. Counts state transitions only; it never carries the `conversation_id`, participant handles, or message content (see [agent-collaboration.md](agent-collaboration.md)). |
| `witself_relay_envelopes_total` | Blind-relay envelope throughput by `direction` (`inbound`, `outbound`), `relay_action` (`routed`, `dropped`, `quarantined`), and `result`. The relay sees only routing metadata, so this metric carries no envelope body, signature, or peer realm handle. |
| `witself_relay_envelope_duration_seconds` | Relay route/forward latency histogram by `direction`. |
| `witself_loop_suspended_total` | Loop-safety suspensions by `suspend_reason` (`turn_budget`, `hop_limit`, `ttl_expired`, `repeat_hash`, `flood`). Mirrors the `loop.suspended` audit event; carries no conversation id or message content. |
| `witself_budget_exhausted_total` | Per-conversation budget exhaustions by `budget_kind` (`turn`, `cost`) and `enforcement` (`warn`, `fail`). Mirrors the `budget.exhausted` audit event; carries no spend amount that identifies a tenant and no conversation id. |
| `witself_federation_decisions_total` | Deny-by-default federation decisions by `federation_stage` (`peer_check`, `consent`), `decision` (`allow`, `deny`), and result. Mirrors the `federation.peer_allowed` / `federation.peer_denied` / `federation.consent_accepted` audit events; it never carries a peer realm handle, key, or card. |
| `witself_cell_placements_total` | Tenant placement decisions by `placement_reason` (`residency`, `capacity`, `wave`, `manual`) and result. Mirrors the `tenant.placed` audit event; it never carries a realm/account id or a cell id (see [deployment-cells.md](deployment-cells.md)). |
| `witself_cell_migrations_total` | Tenant migrations between cells by `migration_phase` (`started`, `completed`, `failed`) and `plane` (`open`, `sealed`). Mirrors the `tenant.migration_started` / `tenant.migration_completed` / `tenant.migration_failed` audit events; it never carries a realm/account id or a source/destination cell id. |
| `witself_cell_migration_duration_seconds` | Tenant migration latency histogram by `plane` (`open`, `sealed`). |
| `witself_identity_capacity_accounts_measured` | Value-free per-cell count of live accounts with a finite limit, by the closed `dimension` set `realms`, `agents_per_realm`, `operator_seats`. |
| `witself_identity_capacity_accounts_near_limit` | Value-free per-cell count of live accounts with usage at least 80% of an elective limit (a finite cap above the account's structural minimum: the root operator seat, the first realm), by the same closed `dimension` set. |
| `witself_identity_capacity_accounts_at_limit` | Value-free per-cell count of live accounts with usage at or above an elective limit, by the same closed `dimension` set; accounts sitting on a structural-minimum cap are measured but never near or at limit. |
| `witself_identity_capacity_accounts_unlimited` | Value-free per-cell count of live accounts with an unlimited or absent limit, by the same closed `dimension` set; these accounts are excluded from finite-limit counts and ratios. |
| `witself_identity_capacity_min_headroom_ratio` | Value-free per-cell minimum `(limit - used) / limit` over elective limits only, clamped to `[0,1]`, by the same closed `dimension` set; 1 when no elective limit account exists. For `agents_per_realm`, each account contributes its worst live realm. |
| `witself_identity_capacity_metrics_up` | Unlabeled value-free collector health: 1 after a successful read-only capacity snapshot, 0 on failure with all capacity values omitted. |
| `witself_audit_append_total` | Value-free standalone audit append calls, with only `result` (`success`, `error`) and `reason` (`none`, `not_found`, `bad_input`, `error`). Counter is per-process and resets on restart. |
| `witself_audit_append_tx_failures_total` | Unlabeled value-free count of audit database-insert failures inside transactions, exported separately by the server and worker from each process's Store; caller-input validation failures do not increment it. Counter is per-process and resets on restart. |
| `witself_audit_append_metrics_up` | Unlabeled value-free collector health: 1 after a successful transaction-failure counter read. The server emits 0 on reader failure with the counter omitted; the worker omits both series when its in-memory reader is not configured. |
| `witself_audit_events_total` | Audit events emitted by type, result, and backend. |
| `witself_audit_write_failures_total` | Audit sink write failures. |
| `witself_audit_queue_depth` | Buffered audit events waiting to be written when a queue exists. |
| `witself_usage_events_total` | Usage metering events by dimension and result. |
| `witself_limit_decisions_total` | Rate limit, quota, and plan-limit decisions by dimension and action. |
| `witself_storage_operations_total` | Storage operations by backend, operation, and result. |
| `witself_storage_operation_duration_seconds` | Storage operation latency histogram. |
| `witself_vector_storage_bytes` | Approximate client-vector JSONB storage size when known. |
| `witself_object_store_operations_total` | Object/blob storage operations when configured. |
| `witself_migration_version` | Applied migration version. |
| `witself_migration_pending` | Pending migration count when known. |

The identity-capacity and audit-append collectors export no
account, realm, agent, operator, or plan identifiers in labels or values and
never export database error text. Each server reader has a two-second timeout; the
two run sequentially in the server scrape flow, adding at most four seconds
of reader deadlines. The worker reads its own in-memory audit failure counter
on each scrape, including failures followed by a successful job in the same
batch. Identity capacity uses one read-only transaction with a
statement timeout and the same live-identity predicates as plan enforcement.
Audit counters measure append attempts: a standalone database failure can
contribute to both audit counters, so their sum is not a unique failure count.
Use counter increases to detect failures across process restarts. Known limitation: a container that restarts inside the same pod and fails an audit insert before its first scrape presents the same labels and an equal counter value as the previous process, so that single failure is not distinguishable from the old series and is not alerted; a process-start signal is the tracked follow-up.

The four identity-capacity and audit-append rules form the `witself-collectors`
group. It renders only where `platform.monitoring.collectorAlerts.enabled` is
true. That value defaults to false and is generated from the cell catalog
switch `collector_alerts`; see [.gitops/cells/catalog.yaml](../.gitops/cells/catalog.yaml)
for which cells enable it. Three rules page at critical:
`WitselfIdentityCapacityMetricsUnavailable` after 3 minutes,
`WitselfAuditAppendMetricsUnavailable` after 3 minutes, and
`WitselfAuditAppendFailures` at once.

`WitselfIdentityCapacityAtLimit` is informational: severity `info` and no
`witself_alert`, so Alertmanager sends it to the `null` receiver and it never
reaches PagerDuty. It fires after 30 minutes of elective saturation only; see
the `accounts_near_limit` and `accounts_at_limit` rows in the
[metric definitions above](#prometheus-metrics). Enabling the group on a cell
is a founder-approved GitOps change after the
[pre-flip reads in the runbook](runbooks.md#collector-alert-enablement).
Audit collector availability requires both the server and worker collectors
to be present and healthy; identity capacity is collected only by the server.

The production Cloudflare inbound-email Worker also writes one best-effort
Analytics Engine point per final SMTP-facing disposition to
`witself_agent_email_edge`. This is an edge dataset, not a Prometheus family.
Its fixed schema marker is `witself.agent-email.edge.v1`; `outcome` is one of
`accepted`, `discarded_feature_disabled`, `rejected_cell_capacity`,
`rejected_invalid_recipient`,
`rejected_unknown_recipient`, `rejected_inactive_route`, `rejected_over_size`,
`rejected_cell_permanent`, `rejected_retry_canary`,
`tempfail_configuration`, `tempfail_disabled`, `tempfail_directory`,
`tempfail_alias_gate`, `tempfail_canonical_gate`, `tempfail_suspended_route`,
`tempfail_route_lookup`, `tempfail_content`,
`tempfail_signing`, `tempfail_transport`, `tempfail_rate_limited`,
`tempfail_cell_response`, or `tempfail_internal`; and `phase` is one of
`configuration`, `recipient`, `directory`, `route`, `content`, `signing`,
`fetch`, `response`, or `internal`. Numeric fields are limited to count,
duration milliseconds, raw byte count, and response status. No address,
account, realm, agent, sender, subject, message identifier, route label,
digest, signature, token, content, or error text is recorded. Analytics
failure never changes the SMTP disposition. When the renderer-issued release
version, full commit, and commit date are all valid, they are appended as
deployment-attribution blobs. They are never sampling indexes or summary group
dimensions, and a missing or malformed triple is omitted in full.

`rejected_cell_capacity` is the receive Worker's sanitized permanent SMTP
response to an exact HTTP 507 `storage_full` cell verdict. Alert on it as a cell
capacity incident; do not reinterpret it as a sender fault, plan downgrade, or
retryable provider error. The unlabeled
`witself_agent_email_cell_storage_*` gauges expose schema 91's one-row ledger
without account or message identity. Alert if the collector is absent/down,
charged bytes or roots reach 80% of admission, or charged bytes/counts reach 80%
of hard reserve. Confirm an alert through the authenticated read-only ledger
query in the runbook before changing gates or capacity.

The v0.0.253/schema-91 rollout verified a point-in-time scrape with
`witself_agent_email_cell_storage_metrics_up 1` and all seven usage/threshold
gauges. The serving cell has since moved to continuous monitoring: at
v0.0.258/schema 93 it runs kube-prometheus-stack scraping with PVC metrics
collection, Alertmanager routing, and a canary-tested PagerDuty `witself-prod`
receiver plus dead-man heartbeat, with the logical-ledger and PVC capacity
alerts among its 14 alerting rules (alert canary and dead-man lapse/restore
proofs passed 2026-08-26). Database triggers enforce the
logical boundary independently.
Any additional accepting cell must meet the same continuous logical-ledger and
physical-PVC alerting bar before joining the email cohort.

The ledger is logical: deletion releases its charge transactionally but does
not make PostgreSQL relation files or a persistent volume shrink. Monitor PVC
available bytes and database/relation growth independently, alert before 80%
physical utilization, and keep backup/restore evidence current. A healthy
logical ledger is not proof of physical disk headroom, and physical file size
must never replace the transactionally enforced admission decision.

The same dataset carries a second fixed schema marker,
`witself.agent-email.route-lookup.v1`, for dependency shielding and route-cache
convergence. Its `result` is one of `kv_fresh`, `legacy`, `cp_found`,
`cp_not_found`, `miss_suppressed`, `cold_limited`, `known_limited`, `kv_error`,
or `cp_error`; `evidence` is `none`, `known`, or `uncertain`; and `route_kind`
is `canonical`, `alias`, `custom_domain`, `pilot`, or `unknown`. Numeric fields
are limited to count, duration milliseconds, and response status. The same
optional release-attribution triple is appended only as metadata, after the
fixed route fields. The event never contains an address, domain, realm label,
account, realm, agent, route digest, limiter key, or error text. Each recipient
lookup emits exactly one terminal route event. If a failed or corrupt KV read
continues to the control plane,
`evidence=uncertain` carries that context on the terminal control-plane result;
there is no second early `kv_error` event. Strict fixed in-isolate windows admit
at most 10 cold and 100 known-or-uncertain leader lookups per 10 seconds before
the fixed-key, per-location Cloudflare shield. Singleflight followers consume
no additional admission. Cloudflare's shared rate counters are permissive and
eventually consistent, so neither layer is exact account-level accounting or a
customer quota.

The outbound adapter's lifecycle Queue consumer emits exactly one privacy-safe
`witself.agent-email-provider-event-consume-log.v1` record per attempt. Its only
fields are the fixed schema/component, a closed outcome, and disposition (`ack`
or `retry`); it never
logs provider event ids, accounts, cells, recipients, provider message ids, or
error text. Exhausted retries move the original Queue item to the configured
DLQ for operator inspection. See [cell-worker.md](cell-worker.md) for worker
metrics and the
[sending-adapter README](../infra/cloudflare/agent-email-send/README.md) for the
Queue/DLQ boundary.

The deployed hardened outbound adapter enables Cloudflare Workers Observability
and a Rate Limiter binding. Its request order is source-IP lane,
Ed25519 header verification, bounded 2-MiB body/digest and account authorization,
then aggregate and signer lanes. Namespace `2301` is configured for 1,000
requests per 60 seconds with version preview URLs disabled
(`preview_urls=false`). Treat sustained 429
`frontdoor_rate_limited` or 503 `frontdoor_unavailable` responses as edge
capacity/configuration signals. Cloudflare counters are point-of-presence-local
and eventually consistent, so their absence is not proof of a global exact
budget. Verify account-wide namespace uniqueness before deployment and keep
request/signature/source values out of logs. The v0.0.253 deployment completed
the account-wide inventory and proved namespace `2301` was unused by every
other Worker before binding it; repeat that audit before future changes.

From `infra/cloudflare/agent-email`, `npm run metrics -- summary [minutes]`
queries both schemas for the same bounded window. The additive v2 CLI envelope
keeps the final-verdict response in `result` and returns the value-free route
breakdown in `route_lookup_result`, grouped only by `result`, `evidence`, and
`route_kind`. This makes `cp_error` on `custom_domain` routes directly visible
without exposing a customer domain or tenant identifier.
The implemented sealed-plane families are
`witself_secret_material_deliveries_total`,
`witself_vault_lifecycle_operations_total`, `witself_secret_limit_rejections_total`,
and the cell-wide posture gauges listed above. They carry no account, realm,
agent, secret, field id, name, value, ciphertext, wrapped DEK, TOTP seed, code,
key material, or error text. The server does not emit reveal, TOTP-generation,
or agent-secret KMS counters. Decryption and TOTP generation are client-local under
[ADR 0003](decisions/0003-client-custodied-agent-vault.md).

Delivery `field_kind` is `password`, `api_key`, `token`, or `totp`, with `other`
for any remaining field kind on success and `unknown` when the call fails.
Delivery and lifecycle `result` is `success`, `conflict`, `forbidden`,
`not_found`, `invalid`, or `error`. Conflicts include state/idempotency fences
and vault-key mismatch/unavailability; they are not unexpected server errors.
Lifecycle flow/operation pairs are `registration/register`,
`enrollment/{create,approve,receive,consume,cancel}`, and
`rotation/{start,stage,commit,cancel}`. Calls rejected before the domain
callback (authentication, routing, decoding) appear only in the HTTP family.
Counters appear after their first observation and reset on process restart.
The posture reader runs one database query per scrape with a two-second timeout.
Its per-account 15-minute usage aggregation uses the existing
`usage_events_by_account_dimension_time` index; account/agent grouping remains
inside SQL and only the maximum count leaves the store. No schema migration is
needed. Combine cell aggregates with `max`, not a sum across replicas.

The cross-realm collaboration families
(`witself_conversations_total`, `witself_relay_envelopes_total`,
`witself_relay_envelope_duration_seconds`, `witself_loop_suspended_total`,
`witself_budget_exhausted_total`, `witself_federation_decisions_total`) and the
multi-cell families (`witself_cell_placements_total`,
`witself_cell_migrations_total`, `witself_cell_migration_duration_seconds`)
follow the same discipline: they count events and carry no envelope body,
participant handle, conversation id, peer realm handle, signing key, card,
realm/account id, or cell id. They mirror the conversation, federation, loop,
budget, and cell audit events registered in
[audit-retention.md](audit-retention.md), and their counts and latencies are
the operational face of the collaboration substrate in
[agent-collaboration.md](agent-collaboration.md) and the cell fleet in
[deployment-cells.md](deployment-cells.md). The relay and cell families exist
only where those surfaces are deployed: relay/federation/conversation metrics on
realms that participate in cross-realm collaboration, and placement/migration
metrics on the thin global control plane that owns those decisions (a separate
surface from any per-cell `/v1` route).

### Receive cohort deferral signals

A rising `cohort_deferred` count means that a cell's receive cohort leaves out
an account that lives in that cell. Mail for that account is deferred and is
not delivered until the cohort is corrected. Mail to a recipient that a route
check refuses is still rejected permanently, as it is for an account in the
cohort.

- Prometheus, on a cell whose server ServiceMonitor is enabled:

  ```promql
  sum(increase(witself_agent_email_ingests_total{outcome="cohort_deferred"}[30m])) > 0
  ```

  Any result means a wrong cohort. The counter is per process and resets on
  restart. No alert rule uses it. A cell without receive exports no series of
  this family.
- Pod log, on every cell with receive, including a cell whose ServiceMonitors
  are still off:

  ```text
  witself-server: agent-email production receive cohort deferral count=N
  ```

  Each server process writes the line at its first deferral and then at most
  once per minute. `N` is the number of deferrals since its previous line.
  Deferrals after the last line are written with the next deferral, not on a
  timer; the counter is exact. The line carries no account, address, sender
  or digest.
- Edge: the deferral appears as outcome `tempfail_cell_response`, phase
  `response`, status 503, like every other `temporary` cell answer. The edge
  cannot tell them apart.

A cohort deferral is answered with HTTP 503, so it counts toward
`WitselfServerHighErrorRatio`; sustained deferrals on a scraped cell are a
possible cause of that alert. While a cohort is wrong, the retry canary's edge
proof sequence (`tempfail_cell_response` / `response` / `503`, then
`accepted`) cannot be told apart from cohort deferrals at the edge; read the
cell's `retry_canary_temporary` count instead.

## Label And Privacy Rules

Self-digest instrumentation maps the request header `X-Witself-Hydration`
values `session` and `prompt` to `session_hook` and `prompt_hook`; absent or
unrecognized values map to `other`. This hint is not authenticated runtime
provenance. The raw header, account/agent ids, tokens, content, byte counts,
and error text never become labels. Numeric elision counts are histogram
observations. Errors still contribute latency and an elided-entry observation
(zero when no digest could be assembled); optional checkpoint unavailability
remains a successful read under the existing HTTP 200 contract. Server metrics cannot observe client DNS/TLS/deadline failures,
renderer envelope elision, or Claude Code hook-output rejection.

Metrics are operational metadata, not an escape hatch around the security
model. They must never expose identity material, secret material, or
high-cardinality customer metadata. Witself protects the integrity and
authenticity of open-plane identity data and the confidentiality of
sealed-plane credential data, so the content of memories, facts, and messages
and the values of secrets and TOTP material are equally off-limits in
telemetry.

Forbidden metric labels and values include:

- Memory content, memory titles, fact names that carry user data, fact values,
  tags, descriptions, sources, links, or arbitrary user input.
- Message subjects, message bodies, or structured message payloads.
- Cross-realm envelope bodies, conversation ids, participant agent handles, peer
  realm handles, realm signing keys, realm cards, or per-conversation spend
  amounts that identify a tenant.
- Realm/account ids, cell ids, cell endpoints, or home-cell routing data on the
  placement and migration families.
- Embedding vectors or any vector component.
- Secret names, secret field names, field values, secret tags, descriptions,
  URLs, or account labels.
- TOTP seeds, generated TOTP codes, or recovery codes.
- KMS key material, data keys, ciphertext blobs, private keys, or passphrases.
- Token IDs, raw tokens, or token prefixes.
- Email addresses, customer names, support ticket text, invoice IDs, payment
  method IDs, wallet addresses, database URLs, client model credentials,
  object-store credentials, or provider secrets.
- Raw HTTP paths, query strings, request bodies, user agents, IP addresses, or
  error messages.
- Remembered, ingested, or digest-rendered content; raw ingest file paths or
  source labels; per-record memory or fact ids in consolidation, ingest, or
  remember metrics. Routing and outcome are recorded only as the normalized
  `routed_kind`, `action`, and `outcome` labels.

Allowed labels should be low cardinality and pre-normalized, such as:

- `route` as a route template, such as `/v1/memories/{memory_id}:recall`.
- `method`.
- `status_class`, such as `2xx`, `4xx`, or `5xx`.
- `operation`, such as `add`, `adjust`, `recall`, `set`, `forget`, `delete`,
  and the sealed-plane operations `create`, `show`, `reveal`, `rename`, `copy`,
  `archive`, `restore`, `grant`, `revoke`, `enroll`, and `code`.
- `result`, such as `success`, `error`, `denied`, `rate_limited`, or
  `unsupported`.
- `decision`, such as `allow` or `deny`, for policy evaluations.
- `permission`, the policy verb: `read`, `contribute`, `curate`, or `forget`.
- `scope`, such as `memory`, `fact`, or `both`.
- `mode`, such as `lexical` or `hybrid`, for recall, and `preview`, `apply`, or
  `rollback` for curation.
- `routed_kind`, such as `fact` or `memory`, reserved for a future explicit
  Witself `remember` action; it never carries the captured text.
- `phase`, such as `start` or `end`, for session lifecycle operations.
- `action`, such as `create`, `replace`, `supersede`, `relate`, or
  `propose_fact`, for client-authored curation plans.
- `outcome`, such as `fact_added`, `memory_added`, or `duplicate_skipped`, for
  ingest records.
- `elided`, `true` or `false`, for self-digest renders.
- `stage`, such as `sent`, `delivered`, or `read`, for messaging.
- `conversation_state`, the A2A-style state of a cross-realm conversation/task,
  exactly one of `submitted`, `working`, `input_required`, `auth_required`,
  `completed`, `failed`, or `canceled`. It never carries the `conversation_id`.
- `direction`, `inbound` or `outbound`, for relay throughput.
- `relay_action`, `routed`, `dropped`, or `quarantined`, for relay envelopes. It
  never carries a peer realm handle or envelope content.
- `suspend_reason`, a small normalized set — `turn_budget`, `hop_limit`,
  `ttl_expired`, `repeat_hash`, or `flood` — for loop suspensions.
- `budget_kind`, `turn` or `cost`, and `enforcement`, `warn` or `fail`, for
  budget-exhaustion events. Neither carries a spend amount or conversation id.
- `federation_stage`, `peer_check` or `consent`, for federation decisions. It
  pairs with `decision` (`allow`/`deny`) and never carries a peer realm handle,
  key, or card.
- `placement_reason`, a small normalized set — `residency`, `capacity`, `wave`,
  or `manual` — for tenant placement. It never carries a realm/account id or a
  cell id.
- `migration_phase`, `started`, `completed`, or `failed`, and `plane`, `open` or
  `sealed`, for tenant migration. Neither carries a realm/account id or a
  source/destination cell id.
- `principal_kind`, such as `agent`, `operator`, `admin`, or `service`.
- `owner_kind`. On open-plane access metrics it records the access perspective
  as `self`, `other_agent`, or `group`. On sealed-plane metrics (and anywhere
  it records data ownership rather than access perspective) it records the
  owning principal kind as exactly `agent` or `group` — the unified ownership
  model for memories, facts, and secrets. In every case it must never carry an
  agent name, group name, or realm id.
- `recipient_kind`, such as `agent` or `group`.
- `vector_coverage`, one of `full`, `partial`, or `none`; it never carries a
  profile id, model name, dimensions, or vector value.
- `backend_kind`, such as `managed`, `self_hosted`, or `local`.
- `store_backend`, `object_store_provider`.
- Sealed delivery `field_kind`, and vault lifecycle `flow`, `operation`, and
  `result`, restricted to the closed sets above. No decrypt-path or KMS labels
  apply to client-custodied agent secrets.
- `reason_class`, a small normalized set such as `missing`, `stale`,
  `incompatible`, `non_finite`, `wrong_dimension`, or `unauthorized`, for
  optional-vector validation and fallback events.
- `limit_dimension`, using the canonical metered-dimension names from
  [billing-and-limits.md](billing-and-limits.md): `active_agent`,
  `stored_memory`, `stored_fact`, `memory_recall`, `memory_write`,
  `vector_write`, `vector_storage_byte`, `crossagent_access`,
  `security_group`, `message_sent`, `message_delivered`, `audit_event`,
  `api_request`, and the sealed-plane dimensions `stored_secret`,
  `secret_read`, `totp_code`, `runtime_injection`, or
  `encrypted_storage_byte`.

The `owner_kind` label is the load-bearing dimension for distinguishing
self-access from cross-agent and group access on the open plane, and for
distinguishing agent-owned from group-owned data across both planes. It must be
normalized to exactly `self`, `other_agent`, or `group` when recording access
perspective, or to exactly `agent` or `group` when recording data ownership; it
must never carry an agent name, group name, or realm id.

There is no backend model-provider label. Model and recipe identity live in
immutable vector profiles and are too high-cardinality for metrics. Vector
dimensions, profile ids, query text, and vector values must not become labels.

Route metrics must use route templates rather than raw request paths.

## Structured Logs

Server logs should be structured JSON in production-shaped deployments.

Expected log fields:

- Timestamp.
- Level.
- Message.
- Request ID or trace ID when available.
- Route template.
- HTTP method.
- Status code.
- Duration.
- Principal kind when authenticated.
- Owner kind (`self`, `other_agent`, or `group`) for identity operations.
- Permission verb and decision for policy-gated operations.
- Recall mode and bounded vector coverage class for recall operations.
- Bounded operation and result classes for sealed material delivery and vault
  lifecycle operations; server logs cannot report local decrypt or TOTP outcomes.
- Backend kind.
- Stable error code when an operation fails.

Logs may carry non-sensitive correlation context such as record ids
(`mem_…`, `fact_…`, `grp_…`, `pol_…`, `msg_…`, and the sealed-plane ids
`sec_…`, `fld_…`, `grt_…`, `totp_…`, `kek_…`, `dek_…`, `att_…`), memory kind,
recipient kind, policy id, and decision outcome. They must follow the same
redaction rules as API errors, CLI output, audit events, and support data.

Forbidden log fields mirror the audit and metric rules: no memory content, no
fact values, no message bodies or payloads, no embedding vectors, no secret
values, no secret or field names that carry user data, no TOTP seeds or
generated codes, no KMS key material or data keys, no private keys or
passphrases, no raw tokens, no PII (email addresses, customer names, wallet
addresses, raw payment details), no database URLs, no provider credentials, and
no raw request paths, query strings, request bodies, or arbitrary user input.
Sensitive request bodies and `sensitive`-marked records must be redacted before
logging. Sealed-plane values are never logged at all, even at debug level.

## Helm Chart Integration

The `charts/witself-server` chart should expose observability and operational controls
through values.

Illustrative values. [helm-chart.md](helm-chart.md) holds the authoritative
chart values schema; this block must stay consistent with it:

```yaml
server:
  listen: ":8080"

health:
  listen: ":8081"
  port: 8081
  service:
    enabled: false
    annotations: {}

metrics:
  enabled: true
  listen: ":9090"
  path: /metrics
  port: 9090
  service:
    enabled: true
    annotations: {}
  serviceMonitor:
    enabled: false
    interval: 30s
    scrapeTimeout: 10s
    labels: {}
    relabelings: []
    metricRelabelings: []
  podMonitor:
    enabled: false
    interval: 30s
    scrapeTimeout: 10s
    labels: {}

probes:
  liveness:
    enabled: true
    path: /livez
    port: health
    initialDelaySeconds: 10
    periodSeconds: 10
    timeoutSeconds: 2
    failureThreshold: 3
  readiness:
    enabled: true
    path: /readyz
    port: health
    initialDelaySeconds: 5
    periodSeconds: 10
    timeoutSeconds: 2
    failureThreshold: 3
  startup:
    enabled: true
    path: /startupz
    port: health
    periodSeconds: 5
    timeoutSeconds: 2
    failureThreshold: 120

resources:
  requests:
    cpu: 100m
    memory: 128Mi
  limits:
    memory: 512Mi

autoscaling:
  enabled: false
  minReplicas: 2
  maxReplicas: 10
  targetCPUUtilizationPercentage: 70

podDisruptionBudget:
  enabled: true
  minAvailable: 1
```

The chart should support Prometheus Operator `ServiceMonitor` and `PodMonitor`
resources when those CRDs are installed and the corresponding values are
enabled. The worker has a separate metrics Service and separate optional
monitors so API and worker scrape selectors never overlap. The chart should not
require those CRDs for a basic install.

## Sealed-plane SLOs

These objectives cover server-observable ciphertext delivery and vault lifecycle
state under [ADR 0003](decisions/0003-client-custodied-agent-vault.md).
`AccessSecretField` authorizes a request and returns ciphertext plus its wrapped
DEK. Its successful audit event, `secret.material.delivered`, does not prove
client decryption, TOTP generation, or receipt at a plaintext sink. Local
integrity failures never reach these server counters.

| Objective | Measurement and operational threshold |
| --- | --- |
| Delivery availability | At least 99.9% non-`error` domain calls over a rolling 30 days: `1 - (sum(increase(witself_secret_material_deliveries_total{result="error"}[30d])) or vector(0)) / sum(increase(witself_secret_material_deliveries_total[30d]))`. With no calls the SLI is undefined, not evidence of success. A missing sparse error series means zero observed errors only when delivery observations exist. Expected conflicts, denials, missing fields, and invalid input remain non-`error` outcomes; this is server availability, not an authorized-reveal success rate. |
| Delivery error alert | More than 5% `error` calls over 10 minutes, above 0.01 calls/second, sustained for 10 minutes. This shorter operational threshold is distinct from the 30-day objective. |
| Rotation conflict budget | At most five `flow="rotation",result="conflict"` calls per 15 minutes, combining reset-adjusted observed increases across all series with any new-series count not already included in those increases across rotation operations. More than five combined conflicts sustained for five minutes warns about fences, stale state, or retry contention; successful idempotent replays are `success`. |
| Rotation completion | No open rotation older than 24 hours. An age above 86,400 seconds for 15 minutes warns. Committed/cancelled rotations are excluded; this measures outstanding work, not historical completion latency. |
| Pending enrollment age | Monitor the count and oldest age of unexpired `pending`/`approved` enrollments. Complete or cancel before the request's expiry. Expired requests are excluded even before lazy cleanup; no pending-enrollment page or global TTL is introduced. |
| Delivery volume ceiling | Provisional warning when all delivery calls exceed one/second over 15 minutes, or one account/agent has more than 120 recorded `secret_read` usage events in 15 minutes, sustained for 15 minutes. The SQL projection exposes only the maximum count. Usage recording is best effort, so this gauge can undercount successful deliveries. |
| KMS latency and local decrypt | Not applicable to the server SLO: the backend calls no agent-secret KMS and receives no client decrypt outcome. There is no emitted KMS latency series or claimed client-success objective. Any future client telemetry needs its own value-free contract and measured baseline. |

The platform defaults configure seven-day Prometheus retention, also capped at
4 GB, and the serving-cell values do not override them. A `[30d]` query against
this shorter history
cannot establish 30-day compliance. The availability objective requires a full
30 days of retained aggregate evidence before reporting attainment; the query
above defines the SLI but does not prove that the required history exists.
This implementation does not change retention or provision another collector.

The volume ceiling is a provisional fixed threshold, not a learned baseline.
Production sealed-plane volume has no established baseline; tune it using
sanitized aggregate observations after certification. Fence, age, volume, and
delivery-error alerts are warnings. Only posture-reader unavailability is
critical: `witself_sealed_plane_posture_metrics_up` absent or below one for
three minutes. A failed reader emits `_up 0` and omits every posture gauge, so
missing data cannot masquerade as zero outstanding work. A nil reader omits
the entire family and the enabled absence alert fails closed.

The five rules live in the `witself-sealed-plane` group and require monitoring,
alerting, and the default-off
`platform.monitoring.sealedPlaneAlerts.enabled` values switch. All use
`service="sealed-plane"`, `witself_alert="true"`, and the existing incident
receiver. Cell values are unchanged by this implementation. Release the server
metrics first through the release train, verify the new families on each
serving replica's `/metrics` (exercise synthetic delivery/lifecycle calls for
sparse counters), then merge/enable rules through the serving-cell values flip.
GitOps tracks `main` with automated sync; an absent-series rule enabled before
the server release would page. Source tests and the feature-catalog gate are
implementation evidence, not evidence that production has been rolled or that
these objectives have been met. See [Sealed-plane alerts](runbooks.md#sealed-plane-alerts)
for response actions and rollout acceptance.

## Memory And Curation Instrumentation

The curation transition and lease counters observe committed store mutations
within each server process and reset on restart. They are not a historical
database census. Events become visible only after the outer SQL transaction
commits; rolled-back transactions and idempotent replays do not add events.
Committed expiry reconciliation and apply conflicts still count when the API
returns their existing domain error. The existing
`witself_memory_curation_operations_total`
instead measures completed domain calls, including idempotent replays and
failures that leave run state unchanged. Use the operation counter to identify
repeated malformed plans; a run transition alone cannot observe that failure.
Request state `cancelled` is not a run state: cancel and abandon transition the
run to `abandoned`. Expired leases transition the run to `interrupted` when the
existing store reconciliation executes; scraping never reconciles work.
Exhausted retries can move a request to `dead_letter`; that is also a request
state, not an additional run state.
The nine exported transition pairs are `none` to `open`, `open` to `planned`,
`planned` to `applied`, `applied` to `rolled_back`, `open` or `planned` to
`abandoned`, `open` or `planned` to `interrupted`, and `planned` to `conflict`.
A successful fresh claim emits `start`; a fresh heartbeat emits `renew`.
Durable expiry interruption and its retry/dead-letter reconciliation emit both
`expire` and `reconcile`.

The queue reader has a two-second deadline and runs concurrently with the
existing collectors, so its deadline does not add to their sequential scrape
budget. It returns only cell-wide aggregate observations, without account,
realm, agent, request, or run labels. Each successful queue read during a scrape
adds one histogram observation of the oldest due, unclaimed
request's age, or zero when no request is due. Bucket boundaries are 0, 30, 60,
300, 900, 1,800, 3,600, 21,600, and 86,400 seconds, plus `+Inf`. The pending
gauge includes unclaimed `queued` and `retry_wait` requests even when their due
time is still in the future. Both queue projections cover active accounts and
undeleted realms/agents, and queue age uses the database clock. A failed or
invalid read emits
`witself_memory_curation_queue_metrics_up 0` and omits the histogram and pending
gauge rather than reporting zero outstanding work; committed counters remain
available independently. The histogram does not measure every request's waiting
time or the time an active client spends reviewing a plan. Closed state and
event labels exclude identifiers, content, and error text.

The `witself-memory` rule group contains three provisional warnings:

| Rule | Threshold |
| --- | --- |
| `WitselfMemoryCurationBacklogAgeHigh` | More than 10% of oldest-due-unclaimed queue-age observations exceed 900 seconds over 15 minutes, with pending requests still present, sustained for 15 minutes. |
| `WitselfMemoryCurationLeaseExpiryRatioHigh` | Lease `expire` events exceed 20% of `start` events over 15 minutes, with at least five starts, sustained for 10 minutes. This compares observed events, not a matched cohort of runs. |
| `WitselfMemoryCurationRunFailureRatioHigh` | `plan` and `apply` calls with `result="error"` exceed 20% of all `plan` and `apply` calls over 15 minutes, with at least five calls, sustained for 10 minutes. This is an operation-failure proxy, not the fraction of unique failed runs. |

Classic-histogram `le` labels are normalized to float form by Prometheus 3 (`900` is stored as `900.0`), so rules match both forms.

All three use `severity="warning"`, `service="memory-curation"`, and
`witself_alert="true"`. Inspect backlog trends and foreground-client activity
for backlog warnings; compare renewals and expiry with client completion time
for lease warnings; inspect value-free plan/apply outcomes and existing
validation behavior for failure warnings. An `abandoned` or `interrupted` run
alone does not establish a malformed plan or server failure.

The group requires monitoring, alerting, and its own default-off
`platform.monitoring.memoryAlerts.enabled` switch, generated from the catalog's
`memory_alerts` switch. Every cell keeps it off: the `civo-prod-use1-serving`,
`civo-sandbox-use1-backup`, and `civo-sandbox-use1-serving` values set it to
`false`, and the other cells inherit the chart default `false`. It uses the
existing incident receiver configuration without changing routes or credentials.

Issue #46 item 1's instrumentation half is implemented in source; activation
remains pending. Release compatible server metrics, verify aggregate scrapes
from every serving replica, establish a measured baseline for these provisional
thresholds, then enable the group and retain firing and resolved receiver
evidence through the deployment owner's rollout. Source, chart, and Prometheus
rule tests do not establish production activation or narrative-memory
readiness. The existing serving-cell monitoring phase 3 remains independent of
this disabled group.

## Alerts And Dashboards

The repository now contains a default-off Founder/open-plane monitoring
capability in the GitOps platform chart. It pins a trimmed
`kube-prometheus-stack` package, disables Grafana, and enables Prometheus
Operator, one bounded Prometheus, one bounded Alertmanager, kubelet/PVC
collection, and kube-state-metrics. Serving-cell extensions below add gated
node and platform scrapes and a curated subset of upstream rules. The application
chart can label the existing server and worker ServiceMonitors for exact
selection and restrict both metrics ports to the `monitoring` namespace.

The receiver contract accepts only the name and key of an immutable Kubernetes
Secret. Alertmanager mounts that Secret and reads the value from the mounted
file, so it never enters Git, Helm values, Argo Application state, or the
retained canary artifact. Two receivers are configured independently:

- The **incident receiver** is selected by `platform.monitoring.receiver.kind`.
  `pagerduty` configures Alertmanager's native PagerDuty Events API v2 client
  and reads only the integration (routing) key through `routing_key_file`, so
  firing maps to trigger, resolved maps to resolve, and the alert `severity`
  label is carried through. The default `webhook` keeps the provider-neutral
  HTTPS receiver, reading a full URL through `url_file`.
- The **dead-man receiver** (`platform.monitoring.receiverDeadman`) is a
  deliberately provider-agnostic heartbeat webhook. The always-firing
  `WitselfWatchdog` rule routes there and nowhere else, and carries no
  `witself_alert` label so it never opens an incident. An outside monitor pages
  when the heartbeat stops, which is the only signal that survives losing the
  alerting plane itself. Omitting its Secret omits the route, receiver, and
  mount.

Only `witself_alert="true"` selects the incident route. The `severity` label
selects no route: in PagerDuty mode it becomes the event severity, and the
PagerDuty service picks the urgency from it. Alertmanager also groups and
inhibits by `severity`. An alert without the incident label stays in Alertmanager on the
`null` receiver unless it selects the dead-man route. Two rules carry no
`witself_alert`: `WitselfWatchdog` (dead-man route only) and
`WitselfIdentityCapacityAtLimit` (informational; it renders only where the
collector group is enabled).

The Witself product rules aggregate away pod, instance, route, account, realm,
and agent identity. They expose only fixed service/severity labels and the
worker's existing closed-set job label. PostgreSQL rules additionally retain
the namespace, scrape job, and instance needed to identify the failing exporter
target, while removing database, user, application, and wait-event labels.
Synthetic uptime rules additionally retain the public directory cell name in a
`target` label.

The capability's 2026-08-26 acceptance on the former serving cell proved
sustained scrapes, bounded storage and resource headroom, rule health, and
firing and resolved delivery at the external PagerDuty receiver. After the
serving-cell loss on 2026-09-19, monitoring re-establishment on
`civo-sandbox-use1-serving` is staged in three GitOps changes: install the
stack with null-routed Alertmanager and no application discovery; enable the
PostgreSQL, server, and worker ServiceMonitors plus the restricted metrics
peers after the stack and CRDs are Healthy; then enable alerting and the
immutable receiver Secret references after verifying the targets and required
metrics. The healthchecks.io dead-man check and PagerDuty `witself-prod`
service are unchanged external resources. Shared chart defaults remain
disabled. These staged changes do not establish live recovery acceptance:
fresh firing/resolved delivery and dead-man lapse/restore evidence are required
on the replacement cell under the [monitoring rollout runbook](runbooks.md#founder-open-plane-monitoring).

The target-cell ServiceMonitors must be enabled only after the monitoring child
Application and CRDs are Healthy; Argo sync waves in separate parent
Applications do not establish that ordering.

The self-digest rules in `founder-open-plane.rules.yaml` add recurring
server evidence with promtool-tested firing, quiet, threshold, and recovery
cases:

- `WitselfSelfDigestErrorRatioHigh`: more than 5% errored reads over five
  minutes, with more than 0.05 reads/second, sustained for ten minutes.
- `WitselfSelfDigestSlow`: five-minute histogram p95 above 1.5 seconds,
  sustained for ten minutes.

Both are warnings with only `severity`, `service=witself-server`, and
`witself_alert=true` rule labels. Thresholds are provisional; low traffic can
keep the error-ratio alert quiet. No hydration metric-absence rule is added.
The server/client release must reach the cell before the separate cell-GitOps
rule rollout. Live hydration alert delivery and recovery acceptance remain
pending; the prior monitoring acceptance above does not cover these rules.
See the [Founder runbook](runbooks.md#founder-open-plane-monitoring).

The dashboard recording rule `witself:self_digest_elision_ratio:rate5m` is
`sum(rate(witself_self_digest_reads_total{elided="true"}[5m])) / sum(rate(witself_self_digest_reads_total[5m]))`.
It tracks the elided read share across all surfaces and results, including
errors. When both sums are present and the total read rate is zero, the ratio
is NaN; absent series can leave it without a sample. Elision is
expected when a digest exceeds the hydration byte budget, so this share has
no alert. The `witself_self_digest_elided_entries` histogram counts known byte
trimming and, with `include_counts=true`, exact store-selection omissions.
Count-disabled pagination overflow still sets `elided=true` but has unknown
omitted-entry counts; a zero histogram observation does not prove completeness.

Client observations stay in the local value-free hydration ledger and are
not scraped. `witself integration status --runtime codex` (or `claude-code`)
reports the last 24 hours' attempts, injections, failures, p95 latency, and
elision count; absent history reports `no recent hydration`. Runtime acceptance
can add run-window counts and maximum latency to its optional `hydration`
evidence block. These observations do not prove model-visible delivery or
create a recurring authenticated runtime job. Scheduling the existing local
Claude Code/Codex acceptance legs remains operator work; Cursor/Grok remain
Scott-operated runtimes. Client freshness/staleness alerts and signed-in
provider regression acceptance are still open.

<a id="container-oom-alerts"></a>

The `witself-container-oom` group in `founder-open-plane.rules.yaml` renders
wherever monitoring alerting is enabled. Its kube-state-metrics v2.19.1 series
join `kube_pod_container_status_last_terminated_reason{reason="OOMKilled"} == 1`
with an increase in `kube_pod_container_status_restarts_total` over 30 minutes.
The three rules aggregate away pod identity and raise a warning alert on the existing
incident route. Today they cover only `civo-sandbox-use1-serving`: production
has monitoring disabled and the backup cell runs no Prometheus, so a drill OOM
on the backup cell raises no alert. Enabling monitoring elsewhere is a separate
decision.

| Alert | Condition | Severity |
| --- | --- | --- |
| `WitselfServerOOMKilled` | A `witself-server` container in `witself` last terminated with `OOMKilled`, and its restart count increased within 30 minutes. | warning |
| `WitselfWorkerOOMKilled` | A `witself-worker` container in `witself` last terminated with `OOMKilled`, and its restart count increased within 30 minutes. | warning |
| `WitselfArgoCDControllerOOMKilled` | The `application-controller` container in `argocd` last terminated with `OOMKilled`, and its restart count increased within 30 minutes. | warning |

The alert fires at the first evaluation that sees the restart and normally stays
active until about five minutes after the 30-minute increase window stops
containing a pre-kill sample, about 35 minutes after the kill. If the pod is
deleted (by an operator, a release roll or Argo sync replacing pods, or a node
drain), or the container restarts for another reason, the alert resolves about
five minutes later; a resolve does not mean the memory problem is fixed.
`keep_firing_for: 5m` prevents a scrape gap or kube-state-metrics replacement
shorter than five minutes from resolving it. Known gaps:

- A kill is missed if its restart is already in the series' first sample
  (within about one scrape interval of pod creation), if kube-state-metrics was
  replaced across the kill so its new series start at the post-kill count, or
  if monitoring was down for longer than the 30-minute window. A shorter outage
  with unchanged series identity does not cause a miss: Prometheus retains its
  TSDB on a PVC and the alert fires on recovery.
- A pod deleted soon after the kill can disappear before the alert observes it.
- A node-wide OOM kill also reports `OOMKilled`; the alert cannot distinguish
  it from a container-limit kill.
- A monitoring outage longer than five minutes inside the window resolves an
  active alert, and the next good scrape can trigger it again.

See the [Founder runbook](runbooks.md#founder-open-plane-monitoring) for diagnosis.

<a id="postgresql-alerts"></a>

The database rules in
[`postgresql.rules.yaml`](../.gitops/charts/platform/files/postgresql.rules.yaml)
cover the serving cell, now `civo-sandbox-use1-serving`. They require monitoring,
alerting, the default-off `platform.monitoring.postgresql.enabled` switch, and
an enabled Civo PostgreSQL
exporter. The original `witself-postgresql` group selects the
`witself-postgresql-metrics` service in the `witself` namespace. The
`witself-postgresql-capacity` group uses kube-state-metrics and kubelet volume
stats. `WitselfPostgreSQLMemoryNearLimit` instead lives in
[`platform.rules.yaml`](../.gitops/charts/platform/files/platform.rules.yaml),
group `platform-container-memory`; it requires monitoring, alerting,
`defaultRules.enabled`, `kubelet.cadvisor`, and `postgresql.enabled` under
`platform.monitoring`. These alerts carry `service: witself-postgresql`, except
the volume forecast's `service: postgres-storage`; severity and
`witself_alert: "true"` use the existing PagerDuty incident route. The
PrometheusRules carry `release: witself-monitoring` for discovery.

| Alert | Condition | Severity |
| --- | --- | --- |
| `WitselfPostgreSQLConnectionsHigh` | Sum of [`pg_stat_activity_count`](https://github.com/prometheus-community/postgres_exporter/blob/v0.20.1/collector/pg_stat_activity.go#L37-L57) across connection states, divided by [`pg_settings_max_connections`](https://github.com/prometheus-community/postgres_exporter/blob/v0.20.1/collector/pg_setting.go#L90-L118), exceeds 0.8 for 10 minutes. | warning |
| `WitselfPostgreSQLTransactionAgeHigh` | Oldest transaction age, [`pg_stat_activity_max_tx_duration`](https://github.com/prometheus-community/postgres_exporter/blob/v0.20.1/collector/pg_stat_activity.go#L37-L57), excluding `application_name` matching `witself-export-(account\|backup\|evacuation\|self)` or `witself-import-(account\|evacuation\|validation)`, exceeds 300 seconds for 5 minutes. | warning |
| `WitselfPostgreSQLExportTransactionAgeHigh` | Oldest account export transaction age, for `application_name` matching `witself-export-(account\|backup\|evacuation\|self)`, exceeds 2700 seconds for 5 minutes. | warning |
| `WitselfPostgreSQLImportTransactionAgeHigh` | Oldest account import or backup validation transaction age, for `application_name` matching `witself-import-(account\|evacuation\|validation)`, exceeds 2700 seconds for 5 minutes. | warning |
| `WitselfPostgreSQLDeadlocks` | [`pg_stat_database_deadlocks`](https://github.com/prometheus-community/postgres_exporter/blob/v0.20.1/collector/pg_stat_database.go#L172-L181) increases over 10 minutes. | warning |
| `WitselfPostgreSQLExporterUnavailable` | [`pg_up`](https://github.com/prometheus-community/postgres_exporter/blob/v0.20.1/exporter/postgres_exporter.go#L474-L479) is absent or zero for 10 minutes. | critical |
| `WitselfPostgreSQLDown` | [`pg_up`](https://github.com/prometheus-community/postgres_exporter/blob/v0.20.1/exporter/postgres_exporter.go#L474-L479) is zero for 5 minutes. | critical |
| `WitselfPostgreSQLOOMKilled` | The PostgreSQL container's last termination reason is `OOMKilled` and its restart counter increased within 30 minutes, per pod. | critical |
| `WitselfPostgreSQLRestarted` | The PostgreSQL container's restart counter increased within 30 minutes, per pod. A last-known `OOMKilled` reason within that window suppresses it unless a non-OOM termination reason is current. | critical |
| `WitselfPostgreSQLMemoryNearLimit` | PostgreSQL container non-file memory, usage minus active and inactive file cache, exceeds 80% of its memory limit for 15 minutes, with a 30-minute firing hold after recovery. | warning |
| `WitselfPostgreSQLVolumeFillingUp` | A 24-hour available-space trend predicts the PostgreSQL PVC will fill within 7 days, for 1 hour. | warning |

Connection counts and limits are matched per scrape target before comparison.
Account exports label their transaction `witself-export-<kind>` (account, backup,
evacuation, self). Such a transaction pages under
`WitselfPostgreSQLExportTransactionAgeHigh` once it has been open about 50 minutes
(2700 seconds for 5 minutes). The control plane aborts backup and evacuation
pulls after 120 seconds without bytes and at 60 minutes overall, and each alarm
invocation is capped at 15 minutes. A transaction that outlives these caps keeps
its alert firing until it ends.

Imports label their transaction `witself-import-<kind>` (account, evacuation,
validation) and page after about 50 minutes. The async import job allows 3 hours,
so a legitimately slow import can page. A lock waiter behind an open account or
evacuation export pages under the general rule like any other transaction,
including a blocked schema migration and transactions queued behind it. A waiter
whose client context is cancelled ends within about 100 ms in the local
PostgreSQL 16.14 test: pgx v5.11.0 sends a PostgreSQL cancel request during
asynchronous connection cleanup. Only a client that dies or is partitioned so
that no cancel request reaches PostgreSQL can leave an orphaned lock waiter.
`client_connection_check_interval` would reap that orphan; enabling it for cell
databases is follow-up FU115-2 and is not enabled by this change. The export itself
still pages after about 50 minutes. Every other transaction, including pg_dump,
keeps the 5-minute threshold. This classification uses client-chosen
`application_name`: a session can select an import or export name to enter the
longer-threshold rule.
PostgreSQL rejects non-zero `client_connection_check_interval` through a check hook rather than a maximum on platforms whose wait-event implementation cannot report a closed socket (Windows), so migration 0101 and transcript storage reconciliation each attempt the setting and continue without it when the server answers SQLSTATE `22023`.
`WitselfPostgreSQLDown` and `WitselfPostgreSQLExporterUnavailable` deliberately
overlap for a database that remains down for 10 minutes; only exporter
unavailability covers a missing `pg_up` series. The metric links above identify the
upstream postgres_exporter 0.20.1 definitions declared by Bitnami PostgreSQL chart
18.8.0. Its exporter image tag is mutable; verify the resolved version and all
five metric families in a live scrape during activation. Batch B prepares these
rules; serving-cell scrape and alert delivery acceptance follows deployment.

The OOM and restart alerts use a 30-minute counter-increase window and
`keep_firing_for: 5m`, with no pending hold. A StatefulSet pod replacement whose
new counter starts at zero does not create a restart incident. A last-known OOM
reason within the same 30-minute window suppresses the non-OOM restart alert,
including across a pod replacement or kube-state-metrics gap. A current
non-OOM termination reason lifts that suppression, so a genuine newer Error
restart fires without waiting for the OOM lookback to expire. A backend-only
OOM kill that leaves the postmaster running is not a container restart; among
these new alerts, only the memory-near-limit alert can warn of that pressure.
The memory alert divides cAdvisor `container_memory_usage_bytes` minus
`container_memory_total_active_file_bytes` and
`container_memory_total_inactive_file_bytes` by the kube-state-metrics memory
limit. File cache is left out because the kernel drops it under pressure; process
memory, shared buffers and kernel memory remain. Each input uses its last sample
within five minutes to bridge brief scrape gaps; the alert requires `for: 15m`
above 80% and retains `keep_firing_for: 30m` after recovery, so a dip below the
threshold for under 30 minutes does not resolve and re-page it.

Earlier versions of this alert divided working set by the limit, above 90% for
10 minutes with a 5-minute hold. Working set still counts active file cache, and a
database larger than its limit fills the container with cache. Measured on the
serving cell on 2026-11-20, that rule had raised 125 of the 154 incidents of the
previous 120 days without any OOM risk; before the 2026-11-10 OOM kill at the old
384Mi limit, non-file memory sat at 82 to 86% of that limit for days while the
working-set rule fired only intermittently.

The volume forecast has a 24-hour trend window, a 7-day horizon and a 1-hour
pending hold. It complements the existing critical
`WitselfPostgresPVCApproachingCapacity` rule at 80% used and
`WitselfPostgresPVCMetricsUnavailable` absence rule in
[`founder-open-plane.rules.yaml`](../.gitops/charts/platform/files/founder-open-plane.rules.yaml),
using their exact PostgreSQL PVC selector. There is no fill-level or
minimum-history guard: a bulk load or account import can fire the forecast for
most of a day. Its conservative `max by (namespace, persistentvolumeclaim)`
aggregation can let an old series mask a new forecast for up to 24 hours after
a node move.

The OOM, restart, memory-near-limit and node working-set alerts stay silent when
their required kube-state-metrics, cAdvisor or node-exporter series stop
reporting, after any retained samples or firing hold expire. The memory-near-limit
alert also stays silent when either cAdvisor file-cache series is missing. No
absence guard covers those series yet.

| Alert | First diagnostic step |
| --- | --- |
| `WitselfPostgreSQLOOMKilled` | Read the PostgreSQL container's restart count and last termination: `kubectl -n witself get pod witself-postgresql-0 -o jsonpath='{range .status.containerStatuses[?(@.name=="postgresql")]}{.restartCount}{"\t"}{.lastState.terminated.reason}{"\t"}{.lastState.terminated.finishedAt}{"\n"}{end}'`. |
| `WitselfPostgreSQLRestarted` | Read the previous container's termination lines: `kubectl -n witself logs witself-postgresql-0 -c postgresql --previous --tail=100`. |
| `WitselfPostgreSQLMemoryNearLimit` | Read the alert's inputs for `container="postgresql"` in Prometheus: `container_memory_usage_bytes` minus `container_memory_total_active_file_bytes` and `container_memory_total_inactive_file_bytes`, against `kube_pod_container_resource_limits{resource="memory"}`; `container_memory_rss` shows how much of it is process memory rather than shared buffers. `kubectl top` reports working set, which still counts active file cache. |
| `WitselfPostgreSQLVolumeFillingUp` | Read filesystem capacity: `kubectl -n witself exec witself-postgresql-0 -c postgresql -- df -h /bitnami/postgresql`. |

Database logs may contain customer values. Do not paste them into incidents or
tickets; quote only the termination lines.

Raising `apps.civoPostgres.resourcesPreset` or expanding the PVC is a separate
reviewed change. A preset change restarts PostgreSQL once; both server replicas
lose the database during that restart.

<a id="serving-cell-monitoring-extensions"></a>

The monitoring extensions are enabled in desired state only for
`civo-sandbox-use1-serving`. Shared defaults keep
`platform.monitoring.nodeExporter.enabled`, `.kubelet.cadvisor`,
`.defaultRules.enabled`, `.certManager.enabled`, and `.argocd.enabled` false.
The stack's `enabled` switch gates every extension; alert rules additionally
require `alerting.enabled`. The backup cell keeps monitoring disabled.

| New scrape | Target | Discovery |
| --- | --- | --- |
| Node exporter | One existing node per DaemonSet pod, port 9100 | Upstream node-exporter ServiceMonitor; requests 20m CPU/32Mi and limits 100m CPU/64Mi per node. |
| Kubelet cAdvisor | `/metrics/cadvisor` on each kubelet | Existing kubelet ServiceMonitor with cAdvisor enabled; probes/resource endpoints retain upstream defaults. |
| cert-manager | Controller in `cert-manager`, `http-metrics` port 9402 | `witself-cert-manager` PodMonitor. |
| Argo CD application controller | `argocd-application-controller` in `argocd`, `metrics` port 8082 | `witself-argocd-application-controller` PodMonitor. |
| Argo CD repo-server | `argocd-repo-server` in `argocd`, `metrics` port 8084 | `witself-argocd-repo-server` PodMonitor. |
| Argo CD server | `argocd-server` in `argocd`, `metrics` port 8083 | `witself-argocd-server` PodMonitor. |

The four platform PodMonitors live in `monitoring` with
`release: witself-monitoring`; their own namespace selectors target
`cert-manager` or `argocd`. Prometheus's existing monitor namespace admission
therefore remains narrow. The pinned cert-manager and Argo CD charts already
expose these pod metrics ports, so no extra exporter or metrics Service is
needed. Argo CD 10.0.1's controller/repo-server NetworkPolicies allow their
metrics port from all namespaces, and its server policy permits ingress.
cert-manager v1.20.3's NetworkPolicies are disabled; no existing platform policy
blocks these scrapes or Prometheus egress.

<a id="platform-alerts"></a>

The exact added alert inventory is below. Every alert carries
`witself_alert: "true"` and warning severity, so it uses the existing PagerDuty
incident route. Platform rules retain the infrastructure labels needed to
identify the node, workload, PVC, certificate, or Argo application.

| Source | Enabled alert | Condition |
| --- | --- | --- |
| Upstream `node-exporter` | `NodeMemoryHighUtilization` | Host memory utilization exceeds 90% for 15 minutes. |
| Upstream `node-exporter` | `NodeMemoryMajorPagesFaults` | Major page faults exceed 500/second for 15 minutes. |
| Upstream `node-exporter` | `NodeClockSkewDetected` | Absolute clock offset exceeds 0.05 seconds and is not converging for 10 minutes. |
| Upstream `node-exporter` | `NodeClockNotSynchronising` | Clock is unsynchronized with maximum error at least 16 seconds for 10 minutes. |
| Upstream `kubernetes-apps` | `KubePodCrashLooping` | The five-minute window continues to contain `CrashLoopBackOff` observations for 15 minutes. |
| Upstream `kubernetes-apps` | `KubeDeploymentReplicasMismatch` | Available replicas remain below desired replicas with no updated-replica changes in the ten-minute window, for 15 minutes. |
| Upstream `kubernetes-apps` | `KubeStatefulSetReplicasMismatch` | Ready replicas differ from desired replicas with no updated-replica changes in the ten-minute window, for 15 minutes. |
| Upstream `kubernetes-apps` | `KubeContainerWaiting` | Container remains waiting for a reason other than `CrashLoopBackOff` for 1 hour. |
| Upstream `kubernetes-apps` | `KubePodNotReady` | Non-Job pod remains Pending, Unknown, or Running but not Ready for 15 minutes. |
| Upstream `kubernetes-resources` | `KubeMemoryOvercommit` | Pod memory requests exceed the upstream cluster availability threshold. |
| Upstream `kubernetes-resources` | `KubeCPUOvercommit` | Pod CPU requests exceed the upstream cluster availability threshold. |
| Local `platform-node` | `NodeFilesystemSpaceFillingUp` | Writable filesystem is over 80% used and its six-hour trend predicts exhaustion within 24 hours, for 1 hour. |
| Local `platform-node` | `WitselfNodeMemoryWorkingSetHigh` | Node working-set estimate exceeds 90% of allocatable memory for 15 minutes, with a 5-minute firing hold after recovery. |
| Local `platform-container-memory` | `WitselfPostgreSQLMemoryNearLimit` | PostgreSQL container non-file memory (usage minus active and inactive file cache) exceeds 80% of its memory limit for 15 minutes, with a 30-minute firing hold after recovery. |
| Local `platform-storage` | `WitselfPrometheusPVCUsageHigh` | Prometheus PVC usage in `monitoring` exceeds 80% for 15 minutes. |
| Local `platform-certificates` | `WitselfCertificateExpiringSoon` | Certificate expiration is less than 14 days away for 1 hour. |
| Local `platform-argocd` | `WitselfArgoApplicationUnhealthy` | `argocd_app_info` reports health other than Healthy or sync other than Synced for 15 minutes. |

[`platform.rules.yaml`](../.gitops/charts/platform/files/platform.rules.yaml)
supplies the six local alerts. The two upstream
`NodeFilesystemSpaceFillingUp` variants are disabled and replaced by the local
rule with the same name because their 85%/90% thresholds cannot be selected as
80%. Two local recording rules supply only the prerequisites for overcommit:
`namespace_cpu:kube_pod_container_resource_requests:sum` and
`namespace_memory:kube_pod_container_resource_requests:sum`. They retain only
Pending/Running pod requests, deduplicate kube-state-metrics series, and also
carry `witself_alert: "true"`. This avoids enabling the unrelated upstream
recording groups.

`WitselfNodeMemoryWorkingSetHigh` estimates node working set as
`MemTotal - MemFree - Buffers - (Cached - Shmem) - SReclaimable` from
node-exporter and divides by kube-state-metrics allocatable memory. Subtracting
buffers, cache excluding shared memory, and reclaimable slab avoids counting
reclaimable memory as working set. Each input uses its last sample within five
minutes. The upstream cAdvisor metric relabeling drops the root cgroup, and
MemAvailable is not the eviction signal. In the dispatcher's 2026-10-10 serving
cell dry run, this estimate matched the kubelet's own
`node_memory_working_set_bytes` from `/metrics/resource` within about 1.7% across three
samples on each node; the resulting ratio of about 83% was consistent with
`kubectl top node`. The comparison validates the approximation within a few
percent on the measured nodes. The alert overlaps the upstream
`NodeMemoryHighUtilization`, which
remains enabled. Both new local memory alerts require monitoring, alerting and
`defaultRules.enabled`; the node alert additionally needs
`nodeExporter.enabled`, while the PostgreSQL alert needs `kubelet.cadvisor`
and `postgresql.enabled`. All these switches are under `platform.monitoring`.

Only the `defaultRules.rules` keys `nodeExporterAlerting`, `kubernetesApps`, and
`kubernetesResources` are enabled. The following keys are explicitly false:
`alertmanager`, `etcd`, `configReloaders`, `general`,
`k8sContainerCpuUsageSecondsTotal`, `k8sContainerMemoryCache`,
`k8sContainerMemoryRss`, `k8sContainerMemorySwap`, `k8sContainerResource`,
`k8sContainerMemoryWorkingSetBytes`, `k8sPodOwner`,
`kubeApiserverAvailability`, `kubeApiserverBurnrate`, `kubeApiserverHistogram`,
`kubeApiserverSlos`, `kubeControllerManager`, `kubelet`, `kubeProxy`,
`kubePrometheusGeneral`, `kubePrometheusNodeRecording`, `kubernetesStorage`,
`kubernetesSystem`, `kubeSchedulerAlerting`, `kubeSchedulerRecording`,
`kubeStateMetrics`, `network`, `node`, `nodeExporterRecording`, `prometheus`,
`prometheusOperator`, and `windows`.

Within those three selected groups, `defaultRules.disabled` explicitly removes:

- Node rules: upstream `NodeFilesystemSpaceFillingUp`,
  `NodeFilesystemAlmostOutOfSpace`, `NodeFilesystemFilesFillingUp`,
  `NodeFilesystemAlmostOutOfFiles`, `NodeNetworkReceiveErrs`,
  `NodeNetworkTransmitErrs`, `NodeHighNumberConntrackEntriesUsed`,
  `NodeTextFileCollectorScrapeError`, `NodeRAIDDegraded`, `NodeRAIDDiskFailure`,
  `NodeFileDescriptorLimit`, `NodeCPUHighUsage`, `NodeSystemSaturation`,
  `NodeDiskIOSaturation`, `NodeSystemdServiceFailed`,
  `NodeSystemdServiceCrashlooping`, and `NodeBondingDegraded`.
- App rules: `KubeDeploymentGenerationMismatch`, `KubeDeploymentRolloutStuck`,
  `KubeStatefulSetGenerationMismatch`, `KubeStatefulSetUpdateNotRolledOut`,
  `KubeDaemonSetRolloutStuck`, `KubeDaemonSetNotScheduled`,
  `KubeDaemonSetMisScheduled`, `KubeJobNotCompleted`, `KubeJobFailed`,
  `KubeHpaReplicasMismatch`, `KubeHpaMaxedOut`, and `KubePdbNotEnoughHealthyPods`.
- Resource rules: `KubeCPUQuotaOvercommit`, `KubeMemoryQuotaOvercommit`,
  `KubeQuotaAlmostFull`, `KubeQuotaFullyUsed`, `KubeQuotaExceeded`, and
  `CPUThrottlingHigh`.

The disabled system group additionally pins `KubeVersionMismatch`,
`KubeClientErrors`, `KubeAPIDown`, `KubeletDown`, `KubeControllerManagerDown`,
and `KubeSchedulerDown` as disabled. The two-node single-zone k3s cell does not
expose the upstream etcd/controller-manager/scheduler scrape endpoints; those
scrapes and rule groups remain explicitly off. This curated set does not turn
on any API server, DNS, kube-proxy, Windows, RAID, bonding, or systemd monitoring.

The ACME contact in both Civo cell values is
`apps.witselfServer.civoIngress.acme.email: support@witwave.ai`, the operator support mailbox
that routes to the founder. This is a configuration change: cert-manager
updates/re-registers the ACME account contact on the next issuance. It does not
force certificate issuance or replace an account key. Verify the configured
contact and normal certificate renewal after the values reconcile.

Only the node-exporter DaemonSet adds workloads: two pods add requests of
40m CPU/64Mi and limits of 200m CPU/128Mi in total. Per node, the added request
is 20m CPU/32Mi (about 1.06% of 1880m CPU and 1.39% of 2308Mi memory), with a
100m CPU/64Mi limit. Against the supplied approximate node-2 baseline of 97%
declared memory limits, 3% of 2308Mi leaves about 69Mi; adding 64Mi fits with
about 5Mi remaining, approximately 99.77% committed. This is a narrow arithmetic
fit from the supplied capacity snapshot, not live scheduling or runtime
acceptance. Extra Prometheus scrape/ingestion cost has not been measured;
cert-manager, Argo CD, cAdvisor, and rules add no resource requests or limits.

Initial alert candidates:

- High 5xx rate.
- Readiness failures.
- Audit write failures.
- PostgreSQL full-text search failures or latency above a baseline.
- Optional vector validation failures or sustained low coverage above a
  baseline. These indicate client/profile drift, not backend provider health.
- Curation request backlog, lease expiry, fencing conflict, or failed plan
  application above a baseline.
- Storage operation failures.
- Sealed-plane ciphertext-storage or vault-lifecycle call failures.
- Encrypted material-delivery spikes (possible credential-exfiltration signal).
- Future value-free client TOTP reports, if separately specified; the server
  cannot observe local code generation.
- Cross-agent access denials above a baseline (possible policy or abuse signal).
- Cross-agent curate/forget spikes (possible memory-poisoning or write abuse).
- Sustained active-memory capacity refusals by bounded operation (capacity or
  consolidation-health signal; investigate through authenticated status rather
  than adding tenant labels).
- Message send or delivery failure rate above a baseline.
- Sustained inbound-email edge `tempfail_route_lookup` or
  `tempfail_suspended_route` outcomes (control-plane/directory convergence or
  managed-route lifecycle problems). Keep alerts aggregate and do not add a
  domain, realm label, account, or recipient dimension.
- Sustained inbound-email route-lookup `cold_limited`, `known_limited`,
  `miss_suppressed`, `kv_error`, or `cp_error` results. These distinguish
  probing pressure from directory/control-plane convergence without exposing
  the probed domain or label; alerts remain aggregate because the protective
  limiter is approximate and per location.
- Any inbound-email `rejected_cell_capacity` edge outcome or cell ingest
  `storage_full` outcome; absent/down
  `witself_agent_email_cell_storage_metrics_up`; logical email-ledger bytes or
  roots at 80% of admission; or logical bytes/counts at 80% of the hard
  boundary. The 3-GiB/25,000-root admission boundary is the operating ceiling;
  the 4-GiB/100,000-row hard boundary is emergency lifecycle reserve, not a
  normal target. Alert separately when the PostgreSQL PVC or database reaches
  80% physical utilization because logical deletion does not shrink files.
- Sustained outbound-dispatch `frontdoor_rate_limited` or
  `frontdoor_unavailable` responses from the live hardened adapter.
  Distinguish hostile-source pressure from a missing/unavailable Rate Limiter
  binding without adding source IP, signer, account, or request labels.
- Relay envelope drop or quarantine rate above a baseline (cross-realm routing or
  flood signal).
- Loop-suspension or budget-exhaustion spikes (possible cross-realm loop, flood,
  or runaway auto-reply).
- Federation deny rate above a baseline (possible misconfigured trust or probing).
- Tenant migration failures (`migration_phase="failed"`).
- Sustained rate limiting or limit blocking.
- Pending migrations.
- Token authentication failures above a baseline.

Alerting rules should avoid customer-specific labels and must not include memory
content, fact values, message bodies, embedding vectors, fact names, secret
names, field names, TOTP material, KMS key material, raw paths, user input, or
payment details.

These email alerts are now live operating controls on the serving cell. The
default-off, resource-bounded Prometheus/Alertmanager capability was enabled
there by the staged 3-phase GitOps rollout — null-routed stack first,
application targets second, rules plus external receiver third — so expected
pre-activation absence never created false production evidence. Continuous
scraping, PVC metrics collection, Alertmanager routing, and the canary-tested
PagerDuty `witself-prod` receiver with a dead-man heartbeat were accepted
2026-08-26, with both Civo cells running v0.0.258 at schema 93.

The first rollout is intentionally limited to the cell-local open-plane and
Founder email storage path. Cloudflare email edge/Queue outcomes live in
Analytics Engine rather than Prometheus and require a separate bounded bridge
or alerting path. One monitored cell also does not close fleet-wide placement,
restore, or capacity gates for any unmonitored accepting cell.

## Synthetic uptime probes

The control-plane Worker probes from Cloudflare every five minutes using a
dedicated `1,6,11,16,21,26,31,36,41,46,51,56 * * * *` Cron Trigger (minutes 1, 6, through 56 UTC).
Maintenance retains `*/5 * * * *`. The scheduled handler dispatches by the cron
expression: the probe trigger runs only the probe scheduler, and the maintenance
trigger runs only maintenance. Each trigger starts a separate invocation with
its own six-connection budget, even if cron timings overlap, so slow maintenance
requests cannot occupy probe connection slots. The probe scheduler reads the
`cell:` registry in the existing `DIRECTORY` KV binding, the cell directory used
by `/v1/directory`, and requests each registered cell's `<api endpoint>/v1/version`.
The fixed `control_plane` target at `https://self.witwave.ai/v1/version` is probed only
when `CP_UPTIME_PROBES_CONTROL_PLANE_ENABLED` is exactly `"true"`; its reviewed
deployment value is `"false"` so ordinary deployment preserves container idle
shutdown. While disabled, this target is omitted from results and metrics.
Probes use a pool of four workers, leaving connection headroom for KV reads and
writes. Each request's full ten-second timeout starts when its worker dispatches
the fetch. The 25-second total budget covers directory
reads, probes, and persistence, with the final five seconds reserved for one KV
write. A worker dispatches only when all ten seconds fit within the remaining
probe budget; otherwise the target is recorded as `skipped`. Waiting for a pool
slot never shortens the request timeout. The optional control-plane self-probe
runs first, followed by cells skipped on the previous run, then targets whose
last completed observation was `ok`, then the remaining targets. Skipped cells
are ordered never-checked first, then oldest completed check; target-name order
breaks ties and orders the other groups. This gives skipped cells a turn on later
runs even when earlier cells keep timing out.

The scheduled probe handler contains failures; a directory read failure sets
`directory_ok` to false while preserving previous valid cell results and their
original check times. Cell targets retire only after successful discovery, so
an intermittent directory failure cannot reset an ongoing cell-outage alert.
If reading the previous snapshot fails or times out, the handler preserves the entire
run document when discovery fails or any target is skipped. Previous
observations and the scheduler timestamp remain unchanged and continue aging
toward staleness. A malformed stored run document is replaced on the next run; only a readable one is preserved across skipped targets.

Each run persists one JSON document at `DIRECTORY` key `config:uptime_probe_run`
with shape `{ "scheduler": { "last_run_at": "...", "duration_ms": 0,
"target_count": 0, "directory_ok": true }, "targets": [...] }` in a single
KV put without a TTL. The heartbeat can advance only together with the results;
a failed write leaves both unchanged, so scheduler-stale alerts can fire even
when no target results have ever been saved. For one release, reads fall back to
the legacy `config:uptime_probes` target snapshot and
`config:uptime_probe_scheduler` record only when the new key is absent. New runs
write only `config:uptime_probe_run`; a present but invalid document never falls
back to legacy records. A replacement run records `recovered_from_malformed: true`
without retaining any malformed values; subsequent normal runs omit the flag.

Target rows store only names, state (`ok`, `down`, or `skipped`), HTTP status class, latency in
milliseconds, and check time. A skipped target's optional `last_observation`
retains the most recent completed check's state, HTTP status class, latency, and
check time. Only a completed check refreshes that observation; repeated skips
preserve it so an existing outage or stale-check alert can continue. A target
skipped before its first check has no observation. The same document's
`scheduler` includes runs with an empty directory or a directory read failure
when the prior snapshot is valid, absent, or malformed and KV reads succeed. The scheduler target count counts discovered cells, excluding
the optional control-plane target; a directory failure retains the previous
cell count, or records zero when that count is unknown.

Cell target names come from directory cell keys; the document and metrics
contain no endpoints, account data, tokens, response bodies, or error text.
Probes send no authentication or cell credentials. Public, unauthenticated
`GET https://self.witwave.ai/metrics/probes` reads the persisted run without entering
account/auth paths and returns Prometheus text with `Cache-Control: no-store`
and the Worker's normal security headers. A missing or malformed run document
(including unparseable JSON) produces zero-valued scheduler and snapshot gauges
and no target series when KV reads succeed; the scrape still succeeds so
scheduler-stale alerts can fire. Legacy reads preserve a valid scheduler without
a snapshot, or valid target rows without a scheduler, but expose
`witself_probe_last_write_ok 0` for either incomplete pair. KV read failures or
timeouts return HTTP 503 so a failed scrape can alert.

Every successful scrape includes six scheduler and snapshot gauges:

| Metric | Meaning |
| --- | --- |
| `witself_probe_scheduler_last_run_timestamp_seconds` | Last scheduler run as Unix seconds; `0` before any recorded run. |
| `witself_probe_scheduler_target_count` | Discovered cell count, excluding the optional control-plane target; retained count on directory failure, or `0` when unknown. |
| `witself_probe_directory_ok` | `1` when the last run read the directory successfully, otherwise `0`, including before any recorded run. |
| `witself_probe_snapshot_target_count` | Number of target rows in persisted results, including skipped targets and the optional control-plane target; `0` when absent or invalid. |
| `witself_probe_last_write_ok` | `1` if a structurally valid run document (or complete legacy pair) was read; `0` if missing or invalid while KV is readable. This checks stored structure, not the latest write attempt or freshness: a failed write that leaves an older valid document still exposes `1`, while its scheduler timestamp ages. |
| `witself_probe_document_was_malformed` | `1` when the last persisted run replaced malformed stored data; `0` otherwise, including before any recorded run. |

Per-target gauges distinguish failed requests from skipped work. For skipped
targets with a previous observation, the four measured gauges retain that
observation and its original timestamp alongside `witself_probe_skipped 1`.
Targets skipped before their first check emit only `witself_probe_skipped 1`:

| Metric | Meaning |
| --- | --- |
| `witself_probe_up{target="<name>"}` | Last completed check: `1` for `ok` (a successful 2xx response), `0` for `down`; omitted without an observation. |
| `witself_probe_skipped{target="<name>"}` | `1` when the run could not dispatch a full ten-second check; omitted for `ok` and `down`. |
| `witself_probe_latency_seconds{target="<name>"}` | Last completed probe's elapsed time in seconds; omitted without an observation. |
| `witself_probe_last_check_timestamp_seconds{target="<name>"}` | Last completed check time as Unix seconds; unchanged by skips and omitted without an observation. |
| `witself_probe_http_status{target="<name>"}` | Last completed probe's HTTP status **class** (`1`–`5`); `0` when no HTTP response was available; omitted without an observation. |

The same endpoint also exports Stripe and billing observations from the
control-plane Go container, where webhook verification and reconciliation run.
The existing authenticated lifecycle cron acknowledgement carries an optional
`stripe_observation` snapshot. The Worker stores it with the existing private
lifecycle cursor checkpoint in one KV write, then projects only fixed fields
through `/metrics/probes`. Scraping does not call or wake the container. This
uses the existing five-minute maintenance trigger and authentication; it adds
no trigger, token, or namespace. Failure to store optional metadata falls back
to the original cursor envelope, preserving the existing reconciliation flow.

| Metric | Meaning |
| --- | --- |
| `witself_cp_stripe_webhook_events_total{outcome="verified"\|"rejected"\|"replayed"\|"processing_failed"}` | Process-lifetime webhook observations. `verified` and `rejected` count verification attempts; verified requests include duplicates, zero-event deliveries, and requests whose later processing fails. `replayed` counts normalized deliveries whose durable receipt was already processed. `processing_failed` counts verified deliveries whose fold returned an error. Both are subsets of verified observations; do not sum the four outcomes as unique events. |
| `witself_cp_billing_reconciliation_lag_seconds` | Age of the oldest observed pending billing-mutation receipt from the bounded pre-reconciliation batch scan. An older observation survives incomplete or failed scans; a complete empty scan clears it to `0`. Omitted when no valid observation establishes either pending work or an empty scan. |
| `witself_cp_billing_reconciliation_failures_total` | Process-lifetime account and billing-mutation reconciliation failures, including failed scans that produce no item-level failure. |
| `witself_cp_billing_mutation_batch_failures_total` | Process-lifetime billing-mutation recovery batches that returned an error from a list failure, item failure or deadline. |
| `witself_cp_entitlement_apply_blocked_total` | Process-lifetime account visits whose snapshot the cell's atomic fit check refused while the account stays pending: a downgrade, or a restore-recovery reapply. Repeated visits count again. Exists only when a Stripe provider is configured. |

A refused downgrade that is still pending counts as pending and is counted as
blocked, not failed. A refusal on an account that is not pending still counts
as failed, including a restore-recovery reapply behind an acknowledged record.

`outcome` is the only application label in these five families, with exactly
the four values above; the other series have no application labels.
A control plane before this release sends schema 1 without the three new series.
Account, customer, subscription, event, receipt, and cursor identifiers never
appear in their names or labels. Counters are sampled by the lifecycle cron,
reset when the container process restarts, and can lose increments between
the last persisted sample and a restart. They are operational observations,
not a durable accounting ledger. The lag measures observed mutation receipts,
not the global oldest unreconciled item, all Stripe events, or fleet-wide
backlog completeness; bounded selection can miss older work. A retained
timestamp continues ageing at scrape time until a later valid scan replaces
it, even when that receipt was repaired during the previous batch.

Disabled lifecycle scheduling, manual/fake acknowledgements, and malformed or
missing snapshots do not manufacture a fresh observation or zero-valued Stripe
series. Inspect the existing `witself_entitlement_delivery_metrics_up`,
`snapshot_state`, and `last_ack_timestamp_seconds` families for checkpoint
availability and freshness. When separately enabled, the
`WitselfEntitlementDeliveryMetricsUnavailable` and
`WitselfEntitlementDeliverySchedulerStale` alerts cover missing/invalid
checkpoints and stale acknowledgements; see
[entitlement delivery monitoring](billing-and-limits.md#entitlement-delivery-monitoring).
A fresh, valid entitlement checkpoint can still lack its optional Stripe
snapshot, so these checkpoint alerts do not detect Stripe-only absence.

The same acknowledgement carries a second optional snapshot,
`storage_observation`, beside `stripe_observation` and never inside it. It
counts the decisions of the control plane's registry storage client and is sent
with or without a payment provider. The counts are process-wide, not per tick:
the one client serves every control-plane request that reads or writes the
registry (the lifecycle tick, account plan and billing reads and changes,
operator overrides and payment-provider webhooks), and the tick only carries
the totals. The Worker validates it on its own (exact
keys, non-negative safe integers, the Stripe snapshot's timestamp rules), keeps
it in the same checkpoint and projects these series:

| Metric | Meaning |
| --- | --- |
| `witself_cp_storage_requests_total` | Process-lifetime requests the storage client started, one per object request or listing page. A request that got a response of any status counts only here. |
| `witself_cp_storage_attempt_retries_total{reason="not_sent"\|"no_response"}` | Attempts followed by another attempt. `not_sent`: no connection was obtained. `no_response`: any other read that got no response, normally one that had a connection. |
| `witself_cp_storage_request_failures_total{reason="exhausted"\|"write_unknown"\|"caller_ended"\|"other"}` | Requests that returned no response, each under exactly one reason. `exhausted`: every attempt failed in a retried way. `write_unknown`: a write that may have been sent, not sent again. `caller_ended`: the deadline or cancellation of the request's own caller, the tick or any other control-plane request that used the registry. `other`: a response that came with an error, or a request that could not be built. |

`reason` is the only label, with exactly the six values above. No key, address,
account or error text appears. An invalid or missing snapshot renders none of
these lines and changes nothing else on the page or in the tick. A Worker or
container of an earlier release leaves the three families absent; either side
may roll first. No alert uses them yet. The
[entitlement monitoring runbook](runbooks.md#entitlement-delivery-monitoring)
explains how to read them.

The platform chart gates the `witself-probes` scrape job and its rules behind
`platform.monitoring.uptimeProbes.enabled`, which defaults to `false`. The
serving-cell rollout target is `civo-sandbox-use1-serving`; its generated
values (`.gitops/cells/civo-sandbox-use1-serving/values.yaml`) enable
monitoring, this gate, `platform.monitoring.entitlementDelivery.enabled` and
incident alerting. The serving cell's Prometheus scrapes the HTTPS endpoint
every 60 seconds. The rules in
[uptime-probes.rules.yaml](../.gitops/charts/platform/files/uptime-probes.rules.yaml)
cover target failures, the scheduler, and the Stripe observations:

- `WitselfProbeTargetDown`: `last_over_time(witself_probe_up[5m]) == 0` for ten
  minutes, critical. The five-minute lookback bridges brief scrape failures;
  a healthy observation clears the condition immediately.
- `WitselfProbeStale`: a last-check age above 900 seconds for ten minutes,
  warning, evaluated over a five-minute `last_over_time` lookback so a frozen
  timestamp keeps ageing through brief scrape failures instead of resetting the
  pending alert. Investigate a stopped cron or failed result persistence.
- `WitselfProbeScrapeDown`: `up{job="witself-probes"} == 0` for 15 minutes,
  critical. Investigate control-plane reachability from the cell or unavailable
  probe results.
- `WitselfProbeSchedulerStale`:
  `time() - last_over_time(witself_probe_scheduler_last_run_timestamp_seconds[5m]) > 900`
  for ten minutes, critical; the same bounded lookback means intermittent scrape
  failures cannot hide a stopped scheduler. This also detects a scheduler that never ran, even without
  any per-target series, a malformed document, or failed document writes.
- `WitselfProbeResultsMissing`: a positive scheduler target count with zero
  persisted target rows or no `witself_probe_up` samples for 15 minutes, critical.
  The scheduler reports registered targets but no probe results are exposed
  (persistence failure or stalled writes). The `absent()` branch explicitly
  matches without labels so Prometheus's `job` and `instance` labels cannot hide
  missing samples.
- `WitselfProbeDirectoryUnavailable`: `witself_probe_directory_ok == 0` for
  15 minutes, warning. Investigate registry reads and the scheduler's access to
  `DIRECTORY`.
- `WitselfProbeNoTargets`: `witself_probe_scheduler_target_count == 0` for
  30 minutes, warning. The production directory should never be empty; check
  cell registration and discovery.
- `WitselfProbeBudgetExhausted`: `sum(witself_probe_skipped) > 0` for 15 minutes,
  warning. Investigate slow targets and the number of targets sharing the run
  budget. Skips retain previous observations without creating a new failure or
  resetting an existing target-down or stale-check alert. A successful completed
  check replaces the observation and clears the target's skipped metric.
- `WitselfStripeWebhookRejections`: the summed rejected webhook rate over
  15 minutes exceeds `0.01` per second (more than nine per 15 minutes), sustained
  for five minutes, critical. Investigate Stripe endpoint/signing configuration
  and rejected traffic. This observes verification rejection; a verified request
  that later returns a processing error does not increase the rejected counter.
  The `processing_failed` outcome now counts those requests.
- `WitselfBillingReconciliationStalled`: observed lag exceeds 900 seconds and
  reconciliation failures increased within the preceding 15 minutes, with both
  conditions sustained for five minutes, critical. Investigate failed lifecycle
  or billing-mutation reconciliation and its pending receipts. Old work alone
  and failures without old observed work do not fire this alert. Catching up or
  having no failures within the 15-minute window clears the condition.
- `WitselfStripeWebhookProcessingFailures`: at least three verified Stripe
  deliveries failed to fold into billing state within the trailing six hours,
  sustained for five minutes, warning. Read the public `processing_failed`
  counter, then the authenticated lifecycle status and Stripe dashboard's
  failed deliveries. A first event for a customer not yet linked to an account
  is repaired only by Stripe's redelivery. It clears once fewer than three
  failures remain in the window: six hours after the earliest of three if no
  more arrive, subject to scrape and evaluation timing.
- `WitselfBillingMutationRecoveryFailing`: at least ten billing-mutation
  recovery batches failed in the trailing hour while no backlog older than
  900 seconds is known, sustained for five minutes, critical. The batch counter
  must still be currently scraped; stale lag alone cannot open this alert.
  Read the public batch-failure counter and lag, then the authenticated lifecycle
  status; investigate list failures, item failures and batch deadlines. Missing
  lag means unknown backlog coverage. It clears when fewer than ten failures
  remain in the hour, the batch series becomes stale, or observed lag exceeds
  900 seconds. As a young backlog ages past 900 seconds, it can hand over to
  `WitselfBillingReconciliationStalled`, opening a second critical incident for
  the same fault; treat both as one incident. See the
  [billing failure runbook](runbooks.md#billing-failure-alerts).

Absent series never start a Stripe-family alert. The range-based rules can
still stay pending or firing on samples retained from before the series
disappeared: `WitselfStripeWebhookRejections` for up to its 15-minute window and
`WitselfStripeWebhookProcessingFailures` for up to six hours. Only
`WitselfBillingMutationRecoveryFailing` requires a currently scraped series, and
`WitselfBillingReconciliationStalled` requires a current lag sample. Their
counter snapshots and lag sample do not establish complete coverage of missing
webhook deliveries, all webhook HTTP 5xx responses, or a stopped lifecycle cron.
Use checkpoint freshness alerts and probe availability alerts alongside them;
absence of a Stripe alert is not proof of healthy billing.

If the Worker rolls back to a schema-1-only version before the container,
every `witself_cp_*` Stripe series stays absent until the container roll
completes and a lifecycle tick supplies schema 1. This gap is not limited to
one tick. A control plane below 130a counts refused downgrades as failed again,
so `WitselfEntitlementDeliveryStuck` can page during that rollback; see the
[rollback acceptance check](runbooks.md#entitlement-delivery-monitoring).

These alerts use the existing Alertmanager incident route and PagerDuty
receiver. No PagerDuty key is copied into the control plane; alerting stays in
Alertmanager. The existing external dead-man heartbeat covers loss of
Prometheus/Alertmanager itself. For a target failure, check its public version
endpoint; for staleness, check the control-plane cron and KV write outcomes;
for scrape failure, check reachability and the metrics response from the
serving cell.

A five-minute GitHub Actions schedule with a one-minute job would consume about
8,600 Actions minutes per 30-day month where billed minutes apply; standard
public-repository runners have no billable minutes. The chosen design reuses
the CP's existing Workers plan with a separate probe trigger: roughly 17,000
additional monthly probe cron and optional self-probe invocations as a
conservative estimate, plus about 43,000 requests for the 60-second scrape,
are small against the plan's included requests. Cron
uses the existing Workers allowance, and no monitor subscription, KV namespace,
or secret is added. See [GitHub's minute accounting](https://docs.github.com/en/actions/how-tos/monitor-workflows/view-job-execution-time)
and [Cloudflare Workers pricing](https://developers.cloudflare.com/workers/platform/pricing/).

CP `/v1/version` currently reaches the backend container, whose
`sleepAfter` is ten minutes. A successful check every five minutes resets that
idle timer and can keep an otherwise sleeping container running. Container
memory, disk, and active CPU have separate usage allowances and charges, so the
Workers request allowance alone does not prove zero additional cost. The
container-reaching probe therefore defaults off; cell probes and the public
metrics endpoint remain active. Enabling it requires a reviewed resolution of
that cost conflict, then a coordinated source change setting the template's
plain `CP_UPTIME_PROBES_CONTROL_PLANE_ENABLED` variable and both generated-config
and deployed-version verifier pins to `"true"`, followed by the normal CP deploy.
Do not activate it with a secret or an out-of-band dashboard edit. See
[Container inactivity](https://developers.cloudflare.com/containers/faq/)
and [Container pricing](https://developers.cloudflare.com/containers/platform/pricing/).

The normal control-plane deployment installs the cell probe handler and metrics
endpoint with the CP target disabled. After deploy, verify that the Worker has
exactly two Cron Triggers: `*/5 * * * *` for maintenance and `1,6,11,16,21,26,31,36,41,46,51,56 * * * *` for
probes. The normal GitOps sync applies the serving cell's scrape job and rules;
enable its monitoring values before that sync. A CP deployment alone
does not update the cell's monitoring chart. This source change does not claim
that either deployment has occurred.

## CI And Release Checks

Required checks once the server and chart exist:

- Unit tests for metric registration and label normalization.
- Tests proving raw paths and user input do not become metric labels.
- Tests proving `owner_kind` only ever takes `self`, `other_agent`, or `group`
  for access-perspective metrics, and only `agent` or `group` for
  data-ownership metrics, and never an agent name, group name, or realm id.
- Tests proving sealed delivery and lifecycle labels use only their closed sets,
  and posture read failures omit gauges without exposing error text.
- Tests proving memory content, fact values, message bodies, and embedding
  vectors never appear in metrics, logs, or health responses.
- Tests proving active-memory refusal labels are restricted to
  `limit_dimension="stored_memory"` and the five closed operation values, with
  no tenant ids, usage values, maximums, memory ids, or plan content.
- Tests proving current-fact refusal labels are restricted to
  `limit_dimension="stored_fact"` and operation `create` or `confirm`, with no
  tenant ids, subjects, predicates, fact/candidate ids, usage values, maximums,
  values, or error text.
- Tests proving secret values, secret/field names, TOTP seeds, generated TOTP
  codes, KMS key material, data keys, and private keys never appear in metrics,
  logs, or health responses.
- Tests proving sealed-plane telemetry does not register agent-secret KMS
  operation metrics or provider labels; all value cryptography remains client-side.
- Tests proving no backend model-provider label/config/health path is
  registered, and vector metrics never carry a profile id, model name,
  dimensions, query text, endpoint, credential, or vector value.
- Health endpoint tests for live, ready, and startup behavior.
- Readiness tests proving lexical recall requires PostgreSQL FTS but does not
  require pgvector or model connectivity; migration-0032 table failures gate
  only vector operations and are reflected in capabilities/metrics.
- Server smoke test that `/metrics` returns Prometheus text format.
- Server smoke test that API, health, and metrics listeners bind separately.
- Server smoke test that metrics can be disabled and the metrics listener is
  not started.
- Helm template tests for probes and metrics values.
- Helm template tests for ServiceMonitor and PodMonitor enabled and disabled
  paths.
- Default-off platform render tests, exact child-chart package checksum
  verification, Prometheus rule syntax/unit tests, receiver Secret validation,
  private-service checks, and monitoring-only metrics ingress checks.
- A synthetic `PrometheusRule` canary that observes local firing and resolution
  without causing an outage. Retain separate external receiver receipts for
  both states; local Alertmanager evidence alone is insufficient.
- Kubernetes schema validation for rendered probe, service, and monitor
  resources.
- Release smoke tests for `witself-server healthcheck --live`,
  `witself-server healthcheck --ready`, and the published backend image.

## Related Docs

- [requirements.md](requirements.md)
- [backend-architecture.md](backend-architecture.md)
- [server-command-surface.md](server-command-surface.md)
- [memory-model.md](memory-model.md)
- [facts-model.md](facts-model.md)
- [secret-model.md](secret-model.md)
- [totp-2fa.md](totp-2fa.md)
- [encryption-model.md](encryption-model.md)
- [key-hierarchy.md](key-hierarchy.md)
- [authorization-and-roles.md](authorization-and-roles.md)
- [access-policy.md](access-policy.md)
- [security-groups.md](security-groups.md)
- [inter-agent-messaging.md](inter-agent-messaging.md)
- [agent-collaboration.md](agent-collaboration.md)
- [deployment-cells.md](deployment-cells.md)
- [api-contract.md](api-contract.md)
- [api-routes.md](api-routes.md)
- [storage.md](storage.md)
- [audit-retention.md](audit-retention.md)
- [billing-and-limits.md](billing-and-limits.md)
- [helm-chart.md](helm-chart.md)
- [self-hosting.md](self-hosting.md)
- [release-and-build.md](release-and-build.md)
- [implementation-plan.md](implementation-plan.md)
- [threat-model.md](threat-model.md)

## Entitlement delivery observations

The existing public CP `/metrics/probes` response includes value-free
`witself_entitlement_delivery_*` gauges. This is a projection of the private
Worker reconciliation checkpoint, not a scrape of account data or a call to a
cell. The additional KV read is independently bounded to five seconds; its
failure emits unavailable entitlement observations without changing healthy
probe HTTP 200. Existing probe read failures retain HTTP 503. Non-GET requests
still receive HTTP 405 before any read.

| Suffix | Meaning |
|---|---|
| `enabled` | Current normalized CP lifecycle enablement flag. |
| `metrics_up` | Valid checkpoint metadata is readable; independent of freshness. |
| `snapshot_state{state}` | One closed state: disabled, missing, invalid, unavailable or valid. |
| `last_ack_timestamp_seconds` | Completion time of the last fully accounted CP page, including pages with account failures. |
| `last_page_accounts{outcome}` | Last page's scanned, seeded, apply_pending and failed observations; outcomes overlap. |
| `cycle_in_progress` | A private continuation cursor exists, including an unmeasured chain. |
| `cycle_started_timestamp_seconds` | Current measured traversal's start, or zero when no current chain is measured. |
| `cycle_coverage_complete` | A retained complete measured traversal exists; not instantaneous fleet coverage. |
| `last_cycle_completed_timestamp_seconds` | Last complete traversal's time, or zero before one is established. |
| `last_cycle_accounts{outcome}` | Entire last measured traversal; omitted when no complete traversal exists. |

Only the three state families (`enabled`, `metrics_up`,
`snapshot_state`) are emitted when data is disabled or unreadable. No account,
plan, cursor, provider, endpoint, token or raw error value is a metric label.
Count and timestamp HELP text distinguishes unavailable, partial and stale
observations. Pending and failed must be viewed separately, not added as a
unique count. A successful acknowledgement after reconciliation can include a
change repaired during that page; the gauges do not reconstruct earlier
failure history or measure per-account unapplied age.

See [billing and limits](billing-and-limits.md#entitlement-delivery-monitoring)
for traversal/KV consistency limits and the alert gate. The gate is off by
default; the checked-in values for `civo-sandbox-use1-serving` enable it, so
these rules are active there.

## Signup funnel and verification email observations

The public, unauthenticated CP `/metrics/probes` response includes aggregate
`witself_signup_*` observations. A singleton named `signup-observation` in the
existing `ACCOUNT_SIGNUP` namespace stores twelve lifetime counters under
`observation:counts`, and a thirteenth (`signup_closed`) once the first closure
refusal has been counted. Signup, verification and resend record one closed outcome
at each transition through a best-effort one-second deadline. No cell or Go
container is called to collect these observations.

Every five-minute maintenance tick reads that singleton, scans pending accounts
sequentially, and writes one value-free `config:signup_observation` KV document.
The document contains only schema version, observation time, the counts
and the pending scan's aggregate count, oldest window start and completeness.
The public scrape reads only that document, with its own five-second deadline.
A missing, invalid or unreadable document emits only `witself_signup_metrics_up
0`; it does not turn healthy probe HTTP 200 into 503. A failed singleton read
preserves the previous document and lets its timestamp age.

After that write the same tick reads the legal documents exactly as a signup
does, with the same 15-second limit, and writes the answer and its time to
`config:signup_legal_observation`. No open signup passes while this read fails,
and the counters above cannot show it. The answer has its own document, so a
hanging legal service neither delays nor suppresses the counts. The scrape
reads this second document beside the first, with its own five-second deadline.
It publishes 1 only for an answer of 1 that is at most 15 minutes old, 0 for any
other stored answer, and no series before the first check. While
`CP_SIGNUP_LEGAL_ENFORCEMENT` is not `true`, signup does not need the documents
and the answer is 1 without a read.

| Series | Meaning |
|---|---|
| `witself_signup_metrics_up` | A strictly valid document is readable; independent of its age or scan completeness. |
| `witself_signup_legal_up` | The last check read usable legal documents and is at most 15 minutes old. Absent until the first check. |
| `witself_signup_observed_timestamp_seconds` | Publication time of the last successful maintenance observation, as Unix seconds. |
| `witself_signup_events_total{event="started"}` | New-provision attempts admitted to the runtime's identity and fingerprint checks. |
| `witself_signup_events_total{event="provisioned"}` | Transitions to completed provisioning. |
| `witself_signup_events_total{event="provision_failed"}` | Failed provisioning attempts before completion, including placement failures. |
| `witself_signup_events_total{event="verified"}` | Verification responses with an explicit `activated: true`. |
| `witself_signup_denials_total{reason="quota_per_ip"}` | Daily per-IP quota denials inside the signup runtime. |
| `witself_signup_denials_total{reason="quota_global"}` | Daily global quota denials. |
| `witself_signup_denials_total{reason="turnstile_invalid"}` | Turnstile challenges rejected as invalid. |
| `witself_signup_denials_total{reason="turnstile_unavailable"}` | Turnstile verification unavailable. |
| `witself_signup_denials_total{reason="signup_closed"}` | New hosted signups refused while `CP_SIGNUP_NEW_ACCOUNTS_CLOSED` is `true`; present once the first such refusal is counted. |
| `witself_signup_verification_email_total{context="signup",outcome="sent"}` | Signup email sends whose final send result is true. |
| `witself_signup_verification_email_total{context="signup",outcome="failed"}` | Signup email attempts whose final send result is false or unavailable. |
| `witself_signup_verification_email_total{context="resend",outcome="sent"}` | Successful verification-email resends. |
| `witself_signup_verification_email_total{context="resend",outcome="failed"}` | Failed verification-email resends. |
| `witself_signup_pending_scan_complete` | All listed pending keys fit within the scan's bounds and the listing ended. |
| `witself_signup_pending_accounts` | Non-null pending values observed; omitted if the first list failed. |
| `witself_signup_pending_oldest_age_seconds` | Age at scrape time of the earliest parseable window start observed, clamped to zero; omitted when the count is unknown. The window to verify begins with the first verification email, or with the account while a signup has stopped before that email. It is the time the reaper compares with its TTL. |

Counters are totals since the singleton was created. Record calls are
best-effort: increments can be lost when a record times out, and a timed-out
request that was already dispatched may still finish. These values are
observations, not a ledger. `started` counts new-provision attempts, so a
provision denied before state is saved and then retried counts again. A
re-consent successor is not a new start. `provision_failed` counts failing
attempts; invite, consent, legal and quota refusals are separate outcomes.
Completed replay adds no provisioning or email count. A successful email send
followed by a pending-record or audit-log failure remains `sent`.

Pending scans use one list and at most 500 sequential reads, with a ten-second
total deadline. The scan stops starting reads after eight seconds and publishes
one partial document with `scan_complete` at zero. Partial pages, the read cap
or a settled read failure also publish partial coverage; the reported count and
oldest age then cover only observed rows. An unknown count omits both pending
count and age. Age zero means
"no pending account with a parseable time", including an empty scan. KV is
eventually consistent, so even a complete scan is an observation rather than
an exact simultaneous census. Only a KV call still stuck at the outer ten-second
guard suppresses publication from the scan and leaves the old document unchanged,
preventing a subsequent write from overlapping that unabortable operation.

The KV cost is at most one list, 500 reads and two writes per five-minute tick:
about 4.3 million KV reads per 30-day month at the cap, and fewer while there
are fewer pending accounts. Snapshot and document-write deadlines are each
five seconds. The task never holds more than one KV, Durable Object or legal
service call at a time.

The closed label vocabulary is `event` (`started`, `provisioned`,
`provision_failed`, `verified`), `reason` (`quota_per_ip`, `quota_global`,
`turnstile_invalid`, `turnstile_unavailable`, `signup_closed`), `context` (`signup`, `resend`), and
`outcome` (`sent`, `failed`). No email, IP, IP hash, account id, provision id or
invite code appears anywhere in the observation document, singleton counter
storage or metrics. Edge `SIGNUP_IP_LIMITER` rejections are deliberately
uncounted to avoid waking the singleton for each rejected edge request.

### Transcript storage counter operations

The reconcile backend is identifiable by application name
`witself-transcript-storage-reconcile`; the independent operator/test verifier
uses `witself-transcript-storage-verify`. Enable or pause the default-off worker
with `worker.transcriptStorageReconcile.enabled`. For a stuck unit, increase
`dutyCycle` toward `1.0` and `unitTimeout` up to `280s`; a larger query needs a
follow-up design and remains non-exact, with A2 failing open. See
[cell-worker.md](cell-worker.md#transcript-storage-reconciliation) for all bounds,
the eligible/deferred operator SQL status query, and tuning. Run that query before
any A2 enforcement flip, even when all replicas report zero eligible shards.
