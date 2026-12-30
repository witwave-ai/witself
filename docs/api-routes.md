# Witself API Routes

## Periodic account backup status (control plane)

`GET /v1/backups/status[?account_id=ACCOUNT_ID]` uses the fleet bearer.
It returns `schema_version: "witself.v0"`, the existing `schedule` configuration,
and the persisted `scan` (or null). Additive fields:

| Scope | Field | Meaning |
| --- | --- | --- |
| Fleet (no account selector) | `stale_accounts` | Live routed accounts whose newest commit is strictly older than 2 × interval, or which have never committed and whose earliest known job is strictly older than 2 × interval. Pending/archived accounts are excluded. Null when live health is unavailable. |
| Fleet | `oldest_committed_age_seconds` | Nonnegative integer maximum age of each live account's newest commit; null when no account has a commit or live health is unavailable. |
| Fleet | `never_committed_accounts` | All live accounts without a commit, including overdue ones also counted as stale. Null when live health is unavailable. |
| Fleet | `health_available` | True after a complete live health read; false on any health-read failure, including the page cap. |
| Fleet | `restore_drill_schedule` | Present only when `CP_RESTORE_DRILLS_ENABLED` is true. The stored weekly drill schedule record, or null when absent, unparsable, or unavailable. Includes its window, state, reason, rotation and selected account/backup/drill ids, timestamps, and up to eight prior windows. This operational record requires fleet authentication; it is not a public freshness metric. |
| Per account | `account.last_committed_at` | Newest catalog commit timestamp, or null. Legacy entries fall back to `verified_at`. Catalog entries may include optional `committed_at`; backup jobs retain their existing fields plus the optional stage and attempt fields described below. |
| Per account | `account.restore_drill` | Latest drill record: `drill_id`, `account_id`, `backup_id`, `target_cell` (strings), `state` (`running`, `validated`, or `failed`), `started_at` and `deadline_at` (ISO timestamps), `finished_at` and `validated_at` (ISO timestamps or null), and `error` (printable string of at most 300 characters on failure, otherwise null), plus `driver: "alarm"` for an alarm-driven drill (absent for a request-driven one). For `/restore-drill:finish`, an empty sanitized failure reason is recorded as `backup failed`. Null when no drill has ever started on this control plane or the stored record is invalid. The deadline is 90 minutes after start for an alarm drill and 30 minutes for a request-driven one; an unreported running drill is read as failed at that deadline without rewriting storage. `state: "failed"` with `finished_at: null` means this deadline rule applied, not a reported failure. A late completion can still report its outcome unless a new drill has superseded it. |
| Scan | `slot` | Scheduled interval of the most recent tick that wrote the record. |
| Scan | `pass_started_slot` | Scheduled interval in which this directory pass read its first page; legacy records fall back to `slot`. |
| Scan | `last_account_id` | Last account id on the most recent nonempty live-account page in this pass, or null; authenticated status only, never a public metric. |
| Scan | `overrun_counted_slot` | Interval of the last unreached-entry count in this pass, or null. |
| Scan | `unreached_entries` | Directory entries after `last_account_id` at the latest overrun count, at least one after an overrun count while incomplete, and zero before overrun or on completion. An upper bound on unreached live accounts when the bounded count finishes; see the cap below. |
| Scan | `previous_slot` | Immediately preceding scheduled interval's timestamp. |
| Scan | `previous_slot_terminal_failures` | Accounts with a terminal failed job for that slot on pages read since the current slot began; deduplicated between current job and failure history. |
| Scan | `previous_slot_status_unavailable` | Accounts on pages read since the current slot began whose previous-slot state could not be read; never interpreted as success. |
| Scan | `health_available`, `stale_accounts`, `oldest_committed_age_seconds`, `never_committed_accounts`, `computed_at` | Validated persisted health projection shared with Prometheus, including immediately after a Worker deploy. Malformed snapshots report unavailable; `scan` is null only when no snapshot exists. |
| Scan | `health` | Persisted fleet health snapshot used by Prometheus: `stale_accounts`, `oldest_committed_age_seconds`, `never_committed_accounts`, `health_available`, and `computed_at`. |
| Scan | `health_progress` | Internal aggregate progress for the current pass; used for overrun snapshots and published as complete health when the pass finishes. |

Each pass traverses the directory in order, carrying its cursor across scheduled
intervals until `complete` marks full traversal. `scanned`, `accepted`, `failed`
and `failure_sample` accumulate per pass and reset when a new pass starts;
`accepted` and `failed` retain dispatch semantics. A completed pass starts again
when the tick's slot differs from `pass_started_slot`. Pre-dispatch account-status
reads supply health. Completion publishes `scan.health`; until then the prior
snapshot remains visible unless the pass overruns its starting interval.
At most once per later slot, before loading the next page, the scheduler persists
an overrun snapshot adding unreached entries to progress `stale_accounts`, with
`computed_at` set to that tick's time. It counts only `acct:` keys, without reading
their values, from the directory start through at most 100 lists of 1,000 keys.
The upper bound includes pending, archived and unrouted keys, and filtered keys
already read after `last_account_id`. At the cap, `unreached_capped=true` is logged
and the partial count is retained; it is no longer a guaranteed upper bound.
An overrunning incomplete pass contributes at least one unreached entry. The snapshot survives
a failed page load. Later non-completing ticks keep it until another overrun count.
Completed health uses the first page's observation time for `computed_at`, ages
and age-based staleness. Accounts first reached after the pass's starting slot
are also stale, once each, so completion preserves their overdue evidence until
a later pass completes without it. An unreadable account makes progress and
completed health unavailable with null aggregate counts. Legacy records retain
their cursor and snapshot; missing progress after scanned accounts makes an
overrun snapshot unavailable until a new full pass supplies health.

Authenticated fleet health reads current catalogs with bounded concurrency and
a maximum of 100 directory pages. Any health failure returns HTTP 200 with the
existing `schedule` and `scan`, `health_available: false`, and all three live
aggregate fields null. This preserves operational status during an account
outage; null must not be interpreted as zero. The persisted `scan.health` can
differ from these live fields because it describes completed or overrun pass health.
No account values are included in the new aggregate health fields.

The optional `restore_drill_schedule` read has its own five-second bound and
runs in parallel with the existing status read. A failed or hung schedule read
returns null for that field without failing the route. With scheduled drills
disabled, this key is not read and the status response is unchanged. Per-account
status does not include the fleet schedule field. A schedule state of `started`
confirms the start only; follow that drill's `account.restore_drill` and catalog
`validations` for its result.

For an account with no committed backup, the earliest known job is the minimum
of `backups.current_job.scheduled_at` and all `backups.failures[].scheduled_at`.
With no known job, or a job at most two intervals old, the account contributes
only to `never_committed_accounts`, which has no critical alert. An overdue
never-committed account contributes to both counts.
During an overrun, persisted `stale_accounts` also includes directory entries the
pass has not reached in its starting slot, an upper bound on unreached live
accounts unless the count reaches its cap; live fleet health is unchanged.

Public `/metrics/probes` reads the persisted scan once, without listing accounts
or reading account Durable Objects. Aggregate gauges use the prefix
`witself_control_plane_account_backup_`: `enabled`, `interval_seconds`,
`health_available`, `health_age_seconds`, `stale_accounts`,
`never_committed_accounts`, and `oldest_committed_age_seconds`. Valid pass records
also expose `pass_started_timestamp_seconds` (Unix seconds),
`pass_scanned_accounts`, `pass_failed_accounts`, `pass_complete` (0 or 1), and
`unreached_entries`. These five gauges are absent when disabled or the record
fails its shape check, and never include `last_account_id`. Snapshot age is
time since `computed_at`; commit age is the age recorded at computation, or zero
when no commits exist. Disabled schedules expose only enabled/availability.
Missing, legacy, malformed or unavailable snapshots expose availability zero
and omit aggregate counts; snapshot age is omitted without a valid timestamp.
The single snapshot read has a five-second budget; a read failure returns a
value-free HTTP 503, not a newly computed health failure. The health alert fires
when enabled and snapshot availability is zero or snapshot age exceeds three
configured intervals, sustained for five minutes. Existing scrape availability
alerts cover HTTP failures.

When backups are enabled, the scrape also exposes value-free drill gauges with
that same prefix: `restore_drill_freshness_available`,
`restore_drill_last_started_timestamp_seconds`,
`restore_drill_last_finished_timestamp_seconds`,
`restore_drill_last_validated_timestamp_seconds`, `restore_drill_last_result`,
and `restore_drill_running`. Their separate five-second KV read runs in parallel
with the scan read and is failure-isolated: a failed, timed-out, unparsable or
invalid freshness read sets `restore_drill_freshness_available` to 0 and omits
the other five gauges; it never causes HTTP 503. With a valid summary,
availability is 1, non-null timestamps are Unix seconds, the last result is 1
for validated or 0 for failed (omitted until a drill finishes), and running counts
drills whose deadlines plus the two-minute final-report grace have not expired.
Null timestamps are omitted. These six gauges exist only with backups enabled;
when disabled, the freshness key is not read. They identify no account or drill.

`account.backups.current_job` may include `stage` (`stream` or `verify`),
`attempt_object`, `streamed_at`, `streamed_size`, `verify_attempts` (at most two
per streamed object), and `verify_cleanup_attempts` (at most two cleanup-only invocations
after verification is exhausted). Streaming and verification use separate
alarms with 13-minute and 10-minute deadlines. `attempts` counts stream attempts
and failed recovery HEAD probes. Successful probes consume nothing, whether the
object is present or absent. A failed probe records
`backup_recovery_probe_failed`; exhausting the budget sets terminal
`last_error` to `backup retry budget exhausted` while preserving the probe
reason in `attempt_errors`. A failed probe at an already exhausted budget
fails immediately without incrementing the count.

`attempt_object` is persisted before each fresh upload and inserts `.a<attempt>`
before the scheduler's `object` suffix `.tar.gz` (or appends it if absent).
Verification and cleanup use this exact key; legacy jobs without the field use
`object`. Failed probes preserve this key, whose attempt suffix can therefore
be lower than `attempts`. The scheduler's `object` and `/start` input are unchanged. Committed
catalog entries expose the exact committed key in their existing `object`
field, which consumers must use rather than derive from `backup_id`. A lost
catalog-write acknowledgement is resolved by reloading durable state; a catalog
entry for that `backup_id` remains committed and its recovery alarm is cleared.

Optional `attempt_errors` holds at most eight
`{attempt, stage, at, error}` entries, newest last, and is retained in terminal
`failures` records. Reasons are bounded and value-free; unknown upstream errors
become `backup failed`. Object keys are not included in these error records.
Jobs without these fields remain valid.

A non-OK cell export records `last_error` as `backup export <status>` without
the cell's response body text. See
[periodic account backup operations](runbooks.md#operate-periodic-account-backups)
for watchdog error codes and ambiguous manual-run acknowledgements.

Cell `POST /v1/accounts/{id}:export-backup` requires the dedicated backup bearer
and `X-Witself-Backup-ID`. The control plane also sends `X-Witself-Backup-Cell`
with the registered source cell name to stamp into the archive manifest. If
present, the cell-name header must be a single value matching the control
plane's registration grammar `^[a-z0-9-]{1,64}$`; invalid values return HTTP 400 with
`a valid backup cell name is required` before export starts. If absent, the cell
uses `WITSELF_CELL_NAME` for compatibility with older control planes. The cell
echoes both headers before streaming. A missing or different cell echo makes
the control plane cancel the body and retry with
`backup export did not acknowledge the exact source cell`.
`GET /v1/backups:archive?account_id=<id>&backup_id=<id>` is a control-plane
capability route, independent of fleet authentication. It accepts only
`Authorization: Bearer cap_<64 lowercase hex>`, consumes the capability once,
and streams the committed R2 object conditioned on its catalog ETag. Success
includes `Content-Type: application/gzip`, exact `Content-Length`,
`Cache-Control: no-store`, `X-Witself-Backup-ID`, and `X-Witself-Backup-Cell`
(the source cell). Unavailable, expired, used, invalid, or mismatched capabilities
all return 404 `{"error":"backup archive is not available"}` below the rate limit.
Before capability storage access, the route uses the shared `PUBLIC_IP_LIMITER`
bucket keyed by `CF-Connecting-IP` (300 requests per 60 seconds per IP).
Over-limit requests return 429 with `Retry-After: 60` and do not consume a
capability. A missing or failed limiter fails closed with the same uniform 404.

**`POST /v1/backups:restore-drill`** uses the fleet bearer and a JSON body
`{ account_id, backup_id, target_cell, heartbeat?, wait? }`. `heartbeat?` and
`wait?` are optional booleans. The selected backup must be committed, and the
target must be an isolated validation cell. Only one drill may run per account
at a time, even for different backups or target cells. A concurrent request
returns HTTP 409 `{ schema_version: "witself.v0",
error: "restore drill already running", restore_drill }` with the current
record. The control plane selects the alarm driver when the target's
`/v1/version` attests `backup_validation_protocol >= 2`; otherwise, including
a failed probe, it uses the request driver. Every answer after the drill is
recorded carries `X-Witself-Restore-Drill-ID` and
`X-Witself-Restore-Drill-Driver` (`alarm` or `request`). Pre-flight failures
carry no drill-id header.

| Case | Default framing (`heartbeat` absent or false) | `heartbeat: true` |
| --- | --- | --- |
| Success | HTTP 200 after completion with `{ schema_version, validated: true, account_id, backup_id, target_cell, validated_at, status, archive_schema_version, drill_id }`. | HTTP 200 after pre-flight, a newline every 10 seconds, then the same success object and a final newline. |
| Pre-flight failure | `{ schema_version: "witself.v0", error }` with HTTP 400 for invalid input (including a non-boolean `heartbeat` or `wait`), 401 for authentication, 405 for method, 409 for the target fence, or 502 for other failures including an uncommitted backup. No drill is recorded. | Identical status and body; no stream. |
| Concurrent drill | HTTP 409 with the busy body and current `restore_drill` above. | Identical status and body; no stream. |
| Failure after recording the drill | HTTP 409 or 502 with `{ schema_version: "witself.v0", error }` and both drill headers. | HTTP 200 stream ending in the same error object and a final newline, with both drill headers. |
| `wait: false` | HTTP 202 with `{ schema_version: "witself.v0", account_id, restore_drill }` and both drill headers for an alarm drill. HTTP 409 `asynchronous restore drill requires a target cell with backup validation protocol 2` with no drill recorded if the cell does not attest protocol 2 or the control plane could not reach its `/v1/version`. | HTTP 400 `heartbeat requires a waiting request`; no drill is recorded. |

One recording error also carries both drill headers without a confirmed record:
HTTP 502 `restore drill could not be recorded` with
`X-Witself-Restore-Drill-ID` means the drill may still have been recorded under
that id. Wait one minute, then read the record and compare its `drill_id` to
that header before following its outcome.

Heartbeat responses use `Content-Type: application/json` and
`Cache-Control: no-store, no-transform`. The complete body is one JSON document
with leading whitespace; clients must inspect `validated: true`, not just the
HTTP status. Send the drill request without `Accept-Encoding` so the heartbeat
bytes are not held by edge compression. The heartbeat keeps an intermediary
that drops idle connections from closing a silent request.

A drill whose record carries `driver: "alarm"` is driven by the control plane
in short alarm steps and continues to a recorded outcome whatever the client
does. The request only waits on the record; a dropped client cancels only its
wait. Use `wait: false` to receive the record immediately and poll it.

A drill whose record has no `driver` field runs inside the request that started
it. An active client disconnect (the client closes the connection, is
interrupted, or its own timeout fires) cancels that drill in either framing.
Cloudflare ends the request's remaining work, any import already running on
the drill cell is cancelled and rolled back, and the record stays `running`
until its 30-minute deadline and then reads `failed` with `finished_at: null`.
Keep the client connected for the whole request-driven drill, with a client
timeout of 30 minutes. A heartbeat does not make that disconnect safe. A client
that waits longer can keep a drill running after its record reads `failed`;
do not start another drill until the earlier request has ended.
Do not rely on an undetected connection loss for a request-driven drill.

After a lost or unclear answer, do not re-POST while
`account.restore_drill.state` is `running` (the answer is HTTP 409 with the
record); read `account.restore_drill` and the catalog `validations` entry
through the per-account status route. First confirm that the record belongs
to the request: its `drill_id` equals the `X-Witself-Restore-Drill-ID` header
when the answer carried one; otherwise its `backup_id` and `target_cell` match
the request and its `started_at` is not earlier than the time the request was
sent. An error answer without the drill-id header recorded no drill, and a
record that fails both tests is not the request's: fix the cause and send the
request again. For the request's own record, a `validations` entry for that
backup and target cell with `validated_at >= restore_drill.started_at` means
the drill succeeded regardless of the record's state. Poll for at most 90
minutes from `started_at` for an alarm drill, plus two minutes for the driver's
final report: a deadline-projected `failed` record with `finished_at: null`
can still be followed by that report. The bound for a request-driven drill is
30 minutes; also wait for its earlier request to end before retrying.

`POST /v1/accounts/{id}:validate-backup` keeps the dedicated cell backup bearer,
`X-Witself-Backup-ID`, and `X-Witself-Backup-Validation: true`. New control planes
send an empty body and three headers: `X-Witself-Backup-Archive-URL`,
`X-Witself-Backup-Archive-Token`, and `X-Witself-Backup-Archive-Size`.
The URL must use HTTPS and exactly match the cell's configured
`WITSELF_BACKUP_VALIDATION_ARCHIVE_ORIGIN`. A nonempty origin is validated
at startup even when backup validation is disabled: HTTPS with a host, no userinfo,
path, query, or fragment; one trailing slash is normalized away. Invalid values
stop startup with a value-free error. An empty setting leaves pull validation
unconfigured while preserving legacy body validation. Startup logs only whether
archive pulls are configured. The token must match
`^cap_[0-9a-f]{64}$` and size must be a positive integer at most 8 GiB.
Invalid sources return 400 `a valid backup archive source is required` before
network access, and a download that cannot start (non-200, response length
mismatch) returns 502 `backup archive download failed`. Once the download
starts, the cell answers 200 immediately and writes a newline heartbeat every
ten seconds while it downloads and imports, because the control plane's fetch
would otherwise time out waiting for the first byte of a multi-minute
validation. The cell spools the archive to its writable temporary storage at
network speed and proves the exact advertised size before it validates from
that spool, so the control plane's stream is never paced by the import; the
spool is removed when the request ends. The body ends with either the exact acknowledgement object or a
value-free `{"schema_version":"witself.v0","error":…}` object (short body,
mismatched or too-new archive, target conflict, internal failure); the control
plane accepts only the exact acknowledgement, so every failure stays closed.
The cell follows no redirects, allows 15 minutes overall for the download and
two minutes of idle read time, and forwards only the capability as a bearer.
Without the URL header, legacy body validation remains available.
Validation continues to ignore the cell-name header.
Deploy cells before the control plane; see
[periodic logical account snapshots](backup-and-recovery.md#periodic-logical-account-snapshots).

**`POST /v1/accounts/{id}:start-validate-backup` and `:validate-backup-status`**
add asynchronous rollback-only validation under backup validation protocol 2.
Both actions require the dedicated backup token, refuse the provision token,
and return 404 `unknown backup action` before authentication when disabled.
Both use an empty body; status needs no archive capability headers.

| Header | Rule | Refusal |
|---|---|---|
| `Authorization: Bearer <backup token>` | Dedicated backup-token authority | 401 `invalid backup token` |
| `X-Witself-Backup-ID` | Valid backup id, as for synchronous validation | 400 `a valid backup id is required` |
| `X-Witself-Validation-ID` | 1–128 characters from `[A-Za-z0-9_-]`; the control plane sends the drill id | 400 `a valid validation id is required` |
| `X-Witself-Backup-Archive-URL`, `-Token`, `-Size` | START only: the same archive source rules as synchronous validation | 400 `a valid backup archive source is required` |
| `X-Witself-Validation-Wait` | START only: optional, exactly one value matching `^(0\|[1-9][0-9]{0,2})$`, at most 300 seconds; default 0 | 400 `a valid validation wait is required` |

A 200 response has one of four shapes (identity and status values below are examples):

```json
{"schema_version":"witself.v0","account_id":"acc_example","status":"active","archive_schema_version":98,"purpose":"backup","backup_id":"backup_example","validated":true}
{"schema_version":"witself.v0","error":"could not validate backup"}
{"schema_version":"witself.v0","account_id":"acc_example","backup_id":"backup_example","validation_id":"drill_example","validation_job":{"state":"running"}}
{"schema_version":"witself.v0","account_id":"acc_example","backup_id":"backup_example","validation_id":"drill_example","validation_job":{"state":"absent"}}
```

The acknowledgement has exactly those seven keys. The error is exactly one of
`backup archive download failed`, `backup validation target already contains the account`,
`backup schema is newer than this cell — upgrade the cell first`,
`invalid or mismatched backup archive`, or `could not validate backup`.
START uses the first three shapes; its `running` object additionally has
`started:true` when this replica started or already runs that validation id,
or `started:false` when another session holds the account's lock or START
superseded another running validation id. Status uses all four shapes without
`started`, never starts, cancels or evicts work, and never downloads an archive.
A START wait above zero for an unfinished job streams newline heartbeats every
ten seconds until one terminal object; disconnecting the caller does not cancel the job.
START returns 409 `validation id is bound to a different backup` on a binding
conflict, or 503 `validation capacity exhausted` with `Retry-After: 60` for
capacity, shutdown, undelivered retained results, or a transient lease failure.
Other lease failures and status lock-read failures return 500 `could not validate backup`.

`running` means a validation or retained result exists for the account and is
not known to belong to a different id; another replica answers conservatively.
`absent` definitively means that validation id is neither running nor retained
on the cell. The owner answers the exact retained acknowledgement or error.
The caller keeps the first such result and restarts only on `absent`, never on
`running`. There is one validation per account per cell and one running
validation per replica by default. The job bounds download plus validation to
60 minutes and removes the archive spool as soon as the import ends.
A finished result is retained in memory for at most 30 minutes, with one pinned
database connection and the account's advisory lock per retained result.
With the default of one running validation per replica, a replica holds at most
one asynchronous validation database session at a time, running or retained;
a delivered result may be dropped when another account starts; the synchronous
`:validate-backup` is outside this bound. Another account cannot evict an
undelivered result. A new validation id for the same account supersedes its
running validation or evicts its retained result.

A job whose database session ended (for example a PostgreSQL restart), or that
was cancelled by server shutdown, keeps no result; after its lock is released,
status answers `absent` and the caller may start it again. A job that reaches
the cell's 60-minute deadline also reads `absent`; the control plane decides
whether another START can still finish within its own deadline. An archive
that kills PostgreSQL can be started up to three times per drill (two retries);
if the drill ends without a result, operators should check PostgreSQL and the
`witself-server` container for restarts or `OOMKilled`. On a cell that runs
monitoring, `WitselfServerOOMKilled` raises a warning alert; the backup cell runs
none. There is no cell cancel action: a validation whose
caller has given up runs to its 60-minute bound and its result is kept as above.
On a single-replica cell this can make other accounts' starts answer 503 for
up to about 90 minutes; restarting the server clears it. The synchronous
`:validate-backup` is unchanged.

> **Sealed-plane implementation amendment (accepted 2026-07-23):** schema 67
> extends the current agent-owned ciphertext API through multi-installation AVK
> enrollment, crash-resumable AVK rotation, retained-secret status/enforcement,
> and guarded tombstone deletion. The exact implemented routes are listed in
> [Implemented sealed-plane routes](#implemented-sealed-plane-routes). They
> return public metadata, ciphertext, and wrapped DEKs only; the server never
> receives an AVK, pairing secret, enrollment private key, recovery artifact or
> passphrase, plaintext secret value, TOTP seed/code, or AI/model inference.
> Secret update, irreversible purge, grants, group ownership, runtime
> injection, and other deferred operations remain unregistered. Reveal and
> TOTP calculation are active-client operations under
> [ADR 0003](decisions/0003-client-custodied-agent-vault.md).

Status: draft. Decision: Witself uses resource-oriented `/v1` routes with
explicit action subroutes for sensitive, integrity-impacting, or workflow
operations.

Narrative-memory amendment (accepted 2026-07-14): direct capture, history,
lexical and optional client-vector hybrid recall, atomic supersede, lifecycle,
evidence resolution, permanent deletion, migration-0032 vector profiles/rows,
and the 15-endpoint client-curation protocol (including authenticated effective
preflight) are implemented below. The
curation routes manage a deterministic queue, fenced snapshots, exact
client-authored plans, transactional apply, and guarded compensation; they do
not run inference. Older server-classification/consolidation routes are
superseded. See
[narrative-memory-and-curation.md](narrative-memory-and-curation.md).

Messaging amendment (implemented in the current checkout): direct, bounded
explicit-list, and whole-realm sends share one immutable message plus
per-recipient delivery snapshots. Direct message actions include `:claim`,
`:renew`, `:release`, and atomic `:complete`. `/v1/message-requests` adds
message-backed open jobs, client-ranked selection, and separate exact claim
fences. This is not a deployment or release statement.

Realm-email-alias amendment (implemented in the current checkout): customer
requests and the platform-admin global namespace live in the control plane;
cells hold fenced routing projections and immutable delivery provenance. The
edge KV directory is a rebuildable projection, not claim authority. Activation
is separately default-off until a full-coverage SMTP route reaches the Email
Worker.

Custom inbound-domain amendment (dark foundation, implemented in the current
checkout): account operators may eventually request an organization-owned
domain through a separate control-plane authority. The current implementation
issues a stable TXT ownership challenge and contains separately gated manual
and scheduled DNS observation, ownership/lifecycle state, an append-only
authority journal, sealed empty-target recovery, and the schema-88 derived
cell/KV routing foundation. Request, verification, control-plane routing, and
Email Worker delivery each have independent exact-`true` gates; every one is
absent from release configuration. DNS is read only after the verification
gate passes. This slice performs no DNS/provider mutation, MX or Email Routing
change, or live mail delivery.

Billing-read amendment (implemented and generally available since 2026-08-31):
the control plane exposes account-scoped provider-neutral billing status,
bounded invoice/payment history, and hosted setup/portal actions. Reads never
create provider objects; setup is the explicit first-contact path. Its guarded
mutation route durably replays both provider-customer establishment and the
hosted setup action under one operation identity.
Strict pending-change cancellation distinguishes a successful cancel from a
race it did not win: the latter returns `kind: "resolved"` and omits
`cancelled`, plan, URL, and effective time. Exact pending retries remain valid
after an authorized actor, role, or account-email change; the initiating audit
attribution remains immutable on the receipt.
An expired account-lane reservation with no receipt can be safely replaced;
every late receipt creator must revalidate the original generation and claim
before it can reach a provider.
Outbound billing receipts now join a fixed-shard global recovery queue before
provider work. The hosted plan-lifecycle clock resumes bounded windows under
the same account and receipt fences, stops provider retries before the assumed
idempotency horizon, and exposes only value-free nested status. Private
`GET /v1/plan-lifecycle/metrics` uses the internal bridge bearer and closed
Prometheus labels; `/healthz` remains liveness-only. Receipt schema 2 pins the
approved effect and monetary terms so catalog drift cannot reinterpret queued
work. The live service has general availability enabled, an empty cohort
allowlist, and no test clock; startup rejects contradictory combinations.
No provider/customer identifiers or raw payment data cross the API.
Every billing response uses `Cache-Control: no-store`; optional document links
that fail hosted-HTTPS validation are omitted, while an unsafe required action
fails closed. Clients first authenticate the operator against the selected
account cell with `GET /v1/whoami`, verify that principal's account id, and use
its authenticated `account_role` to enforce distinct `billing:read` and
`billing:manage` permissions. Older cells without the role fail closed. They then
read the same cell's public, value-free `GET /v1/capabilities` billing block
without a bearer and use only its validated endpoint. This supports managed
cells with many accounts without treating a deployment account as tenant
identity. Credential-bearing API requests never follow redirects; a changed
origin must be rediscovered and revalidated explicitly. Billing-disabled cells
never fall back to a public control plane.

## Account lifecycle status (control plane)

`GET /v1/placement/accounts/{account_id}/lifecycle` requires the fleet bearer.
Account IDs contain 1–128 ASCII letters, digits, underscores or hyphens. The
Worker terminates the entire `/v1/placement/accounts/` prefix, including malformed
paths. No query parameters are accepted.

The fourteen response keys are `schema_version` (`witself.v0`), `account_id`,
`observed_at`, `initialized`, `revision`, `epoch`, `location`, `driver_active`,
`alarm_at`, `operation`, `projections`, `last_completed`, `restore_quarantine`,
and `directory`. Nullable fields are always present. Timestamps are canonical
UTC RFC3339 instants, bounded to years 1970–9999; unsafe stored text becomes null.

- `location`: `{kind, cell}`, with kind `live`, `archived`, `closed_archived` or
  `closed`; an archived cell is the source cell, a closed cell is null.
- `operation`: `{operation_id, evacuation_id, kind, phase, epoch, request_epoch,
  source_cell, target_cell, source_registration_id, target_registration_id,
  target_protocol, has_archive, has_archive_origin, next_step, imported_status,
  restored_status, source_finalization, target_reservation_expires_at, retryable,
  last_error, export_job, import_job}`. Kinds are `evacuate`, `move`, `restore`, `close`;
  close has null evacuation and target. Protocol is 1–99 or null. Statuses are
  `active`, `suspended`, `closed` or null. Finalization modes are `same_cell_target`,
  `legacy_unfenced_source`, `source_cell_unregistered`, `source_cell_replaced`,
  `cell_receipt`, or null.
- `next_step`: null or `{type, action, target}`; safe lowercase symbolic names
  only. Unknown phases yield an unavailable next step.
- `export_job`: null or `{stream_attempts, verify_attempts, stream_started_at,
  streamed, streamed_at, stream_ms}`. `streamed` indicates a stored stream result
  object; counters and timestamps are null when malformed or absent. Archive
  identity, size and placement policy are excluded.
- `import_job`: null or `{attempts, first_started_at, started_at, last_polled_at,
  retry_at, validated, manifest_schema_version, next_alarm_action}`. The next
  zero-budget alarm action is `start` for a due numeric retry, `wait` for a
  future numeric retry, and `poll` otherwise, including null retry times.
- `projections`: null when uninitialized; otherwise `{route, archive, cleanup}`,
  each null or `{action, status}` (`put`/`delete`, `pending`/`applied`).
- `last_completed`: null or `{operation_id, evacuation_id, kind, outcome, epoch,
  source_cell, target_cell, completed_revision, final_location}`. Outcomes are
  `completed`, `aborted`, `reaped`, `cancelled`, `quarantined`. Final location
  uses the same `{kind, cell}` projection.
- `restore_quarantine`: null or `{reason, quarantined_at, matches_operation,
  matches_location}`; reason is `archive_integrity` or `unreadable`. Location
  comparison remains meaningful after the quarantined operation retires.
- `directory`: `{live_cell, archived_cell}` or null. This is an eventually
  consistent projection; `location` is authority. Null means the directory
  could not be read, rather than that both entries are absent. Signup residents
  may have a directory entry and `initialized:false` with no lifecycle state.

`last_error` is recorded for the import step only. It is null, one of the eleven
fixed strings below, or `unrecognized lifecycle error` for an unknown stored
string. Other phase failures remain visible only in control-plane diagnostics.

- `archive import above 90 MiB requires target account evacuation protocol 2`
- `target cell schema is older than the archive; upgrade the target cell first`
- `archive import failed; retry required`
- `target cell attests protocol 2 while an import job is in flight; waiting for the roll`
- `import job ended without a receipt; retry required`
- `import job exhausted its attempts; operator attention required`
- `import capacity exhausted; retry scheduled`
- `import job exceeded its age limit; operator attention required`
- `account exists under a different evacuation`
- `archive schema is newer than this cell — upgrade the cell first`
- `invalid or corrupt archive`

A target `witself-server` restart during an evacuation import, such as an OOM
kill, makes a failing or non-OK POLL fetch record `archive import failed; retry required`
while the server is restarting; once it returns, the job reads `absent` and
records `import job ended without a receipt; retry required`, or
`import job exhausted its attempts; operator attention required` after
`IMPORT_MAX_ATTEMPTS = 6`.

All responses have `Cache-Control: no-store`, including errors and the shared
public-IP limiter's 429. Status errors use fixed text:

| Status | Error |
|---|---|
| 401 | `unauthorized` |
| 404 | `account lifecycle route not found` or `unknown account` |
| 405 | `method not allowed` |
| 400 | `query parameters are not allowed` |
| 429 | `too many requests — try again later` |
| 503 | `account lifecycle status is unavailable` |

The shared limit is 300 requests per minute per IP. Poll no faster than every
five seconds. Reads do not claim the lifecycle fence, arm or delete an alarm,
write state or KV, access R2, mint or consume capabilities, or contact cells.
They are safe while an operation is running. Reading an uninitialized object
creates no durable state. A directory read failure on an uninitialized account
returns 503, never a false unknown-account response.

Operation and evacuation IDs identify the archive: for move/evacuate they are
the archive UUID, and restore retains the original evacuation ID. Together with
the account ID this permits deriving the archive object key. These IDs and cell
registration IDs are operator-internal identifiers, not secrets. Fleet-token
access is required; an object key grants no access without R2 credentials or a
single-use capability. The route never returns an object key, etag, size,
capability, credential, cell endpoint, archive origin, or receipt body.

Roll out the control plane first, then upgrade `witself-admin`. Worker and
Durable Object ship together; no cell, protocol, schema, variable, binding,
class or migration changes are needed. A new CLI against an older control plane
falls through to the Go container and prints a fixed failure diagnostic; this
route cannot prevent that older-server behavior. Older binaries are unaffected.

## Implemented sealed-plane routes

```text
POST /v1/vault/key-epochs
GET  /v1/vault/key-epochs/current

POST /v1/vault/enrollments
GET  /v1/vault/enrollments
GET  /v1/vault/enrollments/{enrollment}
POST /v1/vault/enrollments/{enrollment}:approve
POST /v1/vault/enrollments/{enrollment}:receive
POST /v1/vault/enrollments/{enrollment}:consume
POST /v1/vault/enrollments/{enrollment}:cancel

POST /v1/vault/rotations
GET  /v1/vault/rotations/open
GET  /v1/vault/rotations/{rotation}
GET  /v1/vault/rotations/{rotation}/items
POST /v1/vault/rotations/{rotation}:stage
POST /v1/vault/rotations/{rotation}:commit
POST /v1/vault/rotations/{rotation}:cancel

GET  /v1/secrets
GET  /v1/secrets:status
POST /v1/secrets
GET  /v1/secrets/{secret_id}
POST /v1/secrets/{secret_id}:archive
POST /v1/secrets/{secret_id}:restore
POST /v1/secrets/{secret_id}:delete
POST /v1/secrets/{secret_id}/fields/{field_id}:access
```

Every route derives account, realm, and owner agent from the full bearer token;
there is no caller-supplied agent scope. Mutations require `Idempotency-Key`
and exact optimistic guards. `:access` returns one ciphertext/wrapped-DEK
package with `Cache-Control: no-store`, never plaintext. Enrollment transfer
data is recipient-bound, short-lived, and purged at a terminal transition.
Rotation stages replacement wrappers away from live `secret_deks`, exposes one
open run for crash recovery, and commits the fully verified plan atomically.
Sensitive secret create is rejected while a rotation is open. When an account
is suspended, value-free enrollment list/exact reads and rotation open/exact
reads remain available, as do the safety-only enrollment and rotation cancel
operations. Enrollment receive and rotation item pages can expose opaque sealed
material and remain active-only; all other lifecycle mutations also require an
active account. Account export,
irreversible account close, and deletion of the affected agent return conflict
while pending/approved enrollment or open rotation work exists; cancel first.

Offline recovery has no HTTP route. Export, inspect, and import operate on a
client-owned artifact; passphrases and AVKs never cross the API. Enrollment,
recovery, and rotation likewise have no MCP tools because their credentials and
ceremonies are intentionally confined to the CLI and controlling TTY.

## Decision

The public HTTP API should be REST-ish and resource-oriented under `/v1`.

Use plural resources for ordinary collection and item routes:

- `/v1/accounts`
- `/v1/realms`
- `/v1/agents`
- `/v1/memories`
- `/v1/memory-evidence`
- `/v1/memory-vector-profiles`
- `/v1/memory-vectors`
- `/v1/memory-curation-requests`
- `/v1/memory-curation-runs`
- `/v1/memory-curation-status`
- `/v1/facts`
- `/v1/secrets`
- `/v1/totp`
- `/v1/policies`
- `/v1/groups`
- `/v1/messages`
- `/v1/email` (account-policy-gated production inbound agent email)
- `/v1/message-requests`
- `/v1/transcripts`
- `/v1/usage`
- `/v1/activity`
- `/v1/conversations`
- `/v1/federation`
- `/v1/tokens`
- `/v1/audit`
- `/v1/auth`
- `/v1/bootstrap`
- `/v1/billing`
- `/v1/support`

Use explicit action subroutes for operations that are not plain CRUD,
especially when the operation is sensitive, audited, destructive,
integrity-impacting, or workflow-oriented.

Action routes should use a colon suffix:

```text
POST /v1/memories:recall
POST /v1/memories/{memory_id}/supersede
POST /v1/memories/{memory_id}:forget
POST /v1/memories/{memory_id}:restore
POST /v1/memory-evidence/{evidence_id}/resolution
POST /v1/facts/{fact_id}:primary
POST /v1/secrets/{secret_id}:reveal
POST /v1/secrets/{secret_id}:rotate
POST /v1/secrets/{secret_id}:grant
POST /v1/totp/{secret_id}:code
POST /v1/policies:test
POST /v1/messages:listen
POST /v1/messages/{message_id}:reply
POST /v1/messages/{message_id}:read
GET  /v1/messages/{message_id}:peek
POST /v1/messages/{message_id}:ack
POST /v1/messages/{message_id}:claim
POST /v1/messages/{message_id}:renew
POST /v1/messages/{message_id}:release
POST /v1/messages/{message_id}:complete
GET  /v1/email/address
GET  /v1/email:status
GET  /v1/email
POST /v1/email:listen
GET  /v1/email/checkpoint
POST /v1/email/{message_id}:read
POST /v1/email/{message_id}:code-consumed
POST /v1/email/{message_id}:ack
POST /v1/email/{message_id}:claim
POST /v1/email/{message_id}:renew
POST /v1/email/{message_id}:release
POST /v1/email/{message_id}:complete
GET  /v1/agents/{agent_id}/email-receive
PATCH /v1/agents/{agent_id}/email-receive
GET  /v1/realms/{realm_id}/email-receive
PATCH /v1/realms/{realm_id}/email-receive
POST /v1/email/retry-canary:arm
POST /v1/email/retry-canary:status

# Control-plane customer request surface; account-operator bearer token.
GET  /v1/accounts/{account_id}/billing
GET  /v1/accounts/{account_id}/billing/invoices
GET  /v1/accounts/{account_id}/billing/payments
POST /v1/accounts/{account_id}/billing:preview
POST /v1/accounts/{account_id}/billing:setup
POST /v1/accounts/{account_id}/billing:portal
GET  /v1/accounts/{account_id}/plan
POST /v1/accounts/{account_id}/plan:upgrade
POST /v1/accounts/{account_id}/plan:downgrade
POST /v1/accounts/{account_id}/plan:cancel
GET  /v1/accounts/{account_id}/realms/{realm_id}/email-alias-requests
POST /v1/accounts/{account_id}/realms/{realm_id}/email-alias-requests
GET  /v1/accounts/{account_id}/email-domain-requests
POST /v1/accounts/{account_id}/email-domain-requests
POST /v1/accounts/{account_id}/realms/{realm_id}:close

# Control-plane platform-administrator namespace surface.
GET  /v1/admin/realm-email-alias-requests
POST /v1/admin/realm-email-alias-requests/{request_id}:approve
POST /v1/admin/realm-email-alias-requests/{request_id}:reject
GET  /v1/admin/realm-email-aliases
POST /v1/admin/realm-email-aliases/{alias}:suspend
POST /v1/admin/realm-email-aliases/{alias}:reactivate
POST /v1/admin/realm-email-aliases/{alias}:retire
POST /v1/admin/realm-email-aliases/{alias}:abort-provisioning
POST /v1/admin/realm-email-aliases:assign-internal
GET  /v1/admin/realm-email-reserved-names
POST /v1/admin/realm-email-reserved-names
GET  /v1/admin/realm-email-reserved-names/{name}
PATCH /v1/admin/realm-email-reserved-names/{name}
DELETE /v1/admin/realm-email-reserved-names/{name}
GET  /v1/admin/realm-email-alias-audit
POST /v1/admin/realm-email-alias-counters:rebuild
POST /v1/admin/accounts/{account_id}/realms/{realm_id}:close
GET  /v1/admin/realm-email-alias-journal
POST /v1/admin/realm-email-alias-journal:bootstrap
POST /v1/admin/realm-email-alias-journal:checkpoint
POST /v1/admin/realm-email-alias-journal:abandon
POST /v1/admin/realm-email-alias-recoveries
GET  /v1/admin/realm-email-alias-recoveries/{recovery_id}
POST /v1/admin/realm-email-alias-recoveries/{recovery_id}:advance
POST /v1/admin/realm-email-alias-recoveries/{recovery_id}:verify
GET  /v1/admin/agent-email-domain-requests
GET  /v1/admin/agent-email-domain-requests/{request_id}
POST /v1/admin/agent-email-domain-requests/{request_id}:verify
POST /v1/admin/agent-email-domain-requests/{request_id}:reject
POST /v1/admin/agent-email-domain-requests/{request_id}:retire
GET  /v1/admin/agent-email-domain-audit
GET  /v1/admin/agent-email-domain-journal
POST /v1/admin/agent-email-domain-journal:bootstrap
POST /v1/admin/agent-email-domain-journal:checkpoint
POST /v1/admin/agent-email-domain-recoveries
GET  /v1/admin/agent-email-domain-recoveries/{recovery_id}
POST /v1/admin/agent-email-domain-recoveries/{recovery_id}:advance
POST /v1/admin/agent-email-domain-recoveries/{recovery_id}:verify

# Edge-to-control-plane authenticated fallback; not a customer route.
GET  /v1/email/realm-routes/{domain}/{realm_label}

# Control-plane-to-cell preflight; cell provision token, not a customer route.
GET  /v1/accounts/{account_id}:email-realm-alias-target?realm_id={realm_id}
GET  /v1/accounts/{account_id}:email-realm-route?realm_id={realm_id}
GET  /v1/accounts/{account_id}:email-realm-routes?limit={1..100}&cursor={opaque}
POST /v1/accounts/{account_id}:prepare-email-realm-route-retirement
POST /v1/accounts/{account_id}:commit-email-realm-route-retirement
GET  /v1/accounts/{account_id}:email-custom-domain-route?domain_request_id={request_id}&realm_alias_claim_id={claim_id}
POST /v1/accounts/{account_id}:email-custom-domain-route

GET  /v1/message-requests
POST /v1/message-requests
GET  /v1/message-requests/{request_id}
POST /v1/message-requests/{request_id}:offer
POST /v1/message-requests/{request_id}:decline
POST /v1/message-requests/{request_id}:select
POST /v1/message-requests/{request_id}:cancel
POST /v1/message-requests/{request_id}:claim
POST /v1/message-requests/{request_id}:renew
POST /v1/message-requests/{request_id}:release
POST /v1/message-requests/{request_id}:complete
POST /v1/tokens/{token_id}:rotate
```

All five realm-email-alias list surfaces use bounded opaque-cursor pagination.
The customer request route accepts `cursor`. Administrator request and
assignment routes accept `status`, `account_id`, `realm_id`, and `cursor`;
reserved-name list accepts `category`, `enabled=true|false`, and `cursor`; the
audit route accepts `action`, `limit=1..500`, and `cursor`. Each response
returns `truncated` plus `next_cursor` (a string when more storage rows remain,
otherwise `null`). Callers must reuse the same filters and follow every
non-null cursor, including after an empty filtered result. Filtering is bounded
to the current storage page; the server does not perform an unbounded hidden
scan to fill a page with matches.

Custom-domain customer/admin request lists and the custom-domain audit list
also use bounded opaque cursors. Their filters are `state`, `account_id`, and
`domain` for administrator requests and `action`, `account_id`, `domain`, and
`limit` for audit. The request registry is deliberately not a DNS/provider
mutation or mail-delivery control surface. The v0.0.238 request registry has no
routing side effect. The schema-88 dark route foundation is a
separate derived path behind the absent
`CP_AGENT_EMAIL_CUSTOM_DOMAIN_ROUTING_ENABLED` gate and exact
`CP_AGENT_EMAIL_CUSTOM_DOMAIN_ROUTING_ACCOUNT_ALLOWLIST`; it does not change the
request or verification contract.

Custom-domain journal and recovery administration requires both the ordinary
platform-admin bearer token and the distinct
`X-Witself-Agent-Email-Domain-Recovery` credential. Bootstrap and checkpoint
freeze authority writes and advance one bounded page per byte-equivalent
retry. Recovery creation requires an `aedrec_` id, an `aedj_` stream, and the
exact journal-head sequence/hash; replay to that head must cross a complete
checkpoint. It can target only the derived empty Durable Object
`recovery:<recovery_id>`. Advance and verify require the exact current
64-lowercase-hex action fence and an idempotency key. A verified target is
permanently sealed. These routes have no active-object selector, DNS mutation,
route publication, delivery action, or gate activation.

Sensitive/action routes must use `POST`, never `GET`.

The implemented supersede action is the existing slash subresource
`POST /v1/memories/{memory_id}/supersede`; clients must not translate it to a
colon route.

Witself's action verbs span both planes. The open-plane verbs (`:recall`,
`:forget`, `:restore`, `:primary`, `:test`, `:ack`) protect the integrity and
authenticity of identity data. The sealed-plane verbs (`:reveal`, `:rotate`,
`:grant`, `:revoke`, `:archive`, `:restore`, plus `/v1/totp/{secret_id}:code`)
protect the confidentiality of secret material and are the only routes that
return plaintext secret values — and only through the explicit, audited reveal
ceremony described in [secret-model.md](secret-model.md). Sealed-plane material
is never embedded, never returned by semantic recall, never in the self-digest,
and never in the plaintext export; see the carve-outs in
[requirements.md](requirements.md).

## Route Style Rules

- Use `/v1` as the first HTTP route contract version.
- Use plural resource names.
- Use nested routes when ownership matters.
- Use action suffixes for non-CRUD workflows.
- Keep memory content, fact values, message bodies and payloads, embedding
  vectors, secret values, field values, TOTP seeds, TOTP codes, generated
  passwords, raw tokens, audit reasons, payment credentials, and wallet
  credentials out of URL paths and query strings.
- Use request bodies for sensitive inputs such as recall queries, memory and
  fact content, secret field names, TOTP enrollment material, password
  generation policy, audit reasons, policy definitions, message bodies, token
  rotation options, and payment workflow inputs.
- Generate OpenAPI from Go route/schema definitions or from one equivalent
  source of truth.

## Core Route Sketch

Initial route sketch:

```text
# Metrics listener, default :9090.
GET  /metrics

# Health listener, default :8081.
GET  /livez
GET  /readyz
GET  /startupz
GET  /healthz                # alias

# Signed realm card, served at the well-known path (not under /v1).
GET  /.well-known/witself-card.json

# Public browser challenge page, dark unless Turnstile is enabled.
GET  /signup/challenge

# API listener, default :8080.
GET  /v1/version
GET  /v1/whoami
GET  /v1/auth/whoami         # compatibility alias for authenticated whoami
GET  /v1/capabilities

GET  /v1/self                # implemented JSON digest; target ?format= renderer is not implemented
POST /v1/remember            # deferred explicit Witself-only capture action

POST /v1/auth/sessions
GET  /v1/auth/sessions/{session_id}
POST /v1/auth/sessions/{session_id}:complete

POST /v1/bootstrap/operator

GET  /v1/operators
POST /v1/operators
DELETE /v1/operators/{operator_id}
POST /v1/operators/self/tokens
POST /v1/agents/{agent_id}/tokens
POST /v1/agents/{agent_id}/curator-tokens

GET  /v1/accounts
POST /v1/accounts
GET  /v1/accounts/{account_id}
PATCH /v1/accounts/{account_id}
GET  /v1/accounts/{account_id}/members
POST /v1/accounts/{account_id}/members:invite
DELETE /v1/accounts/{account_id}/members/{principal}
POST /v1/accounts/{account_id}/members/{principal}:set-role
POST /v1/accounts/{account_id}:close

GET  /v1/realms
POST /v1/realms
GET  /v1/realms/{realm_id}
PATCH /v1/realms/{realm_id}
DELETE /v1/realms/{realm_id}

GET  /v1/agents
POST /v1/agents
GET  /v1/agents/{agent_id}
PATCH /v1/agents/{agent_id}
POST /v1/agents/{agent_id}:disable
POST /v1/agents/{agent_id}:enable
POST /v1/agents/{agent_id}:copy
DELETE /v1/agents/{agent_id}

GET  /v1/memories            # ?all_agents=true is operator/admin-only (realm-wide scan)
GET  /v1/memories:status     # token-bound value-free active-memory capacity
POST /v1/memories
GET  /v1/memories/{memory_id}
GET  /v1/memories/{memory_id}/history
PATCH /v1/memories/{memory_id}
POST /v1/memories:recall
POST /v1/memories/{memory_id}/supersede
POST /v1/memories:consolidate              # superseded target; not implemented
POST /v1/memories/{memory_id}:forget
POST /v1/memories/{memory_id}:restore
POST /v1/memories/{memory_id}:reactivate
POST /v1/memory-evidence/{evidence_id}/resolution
DELETE /v1/memories/{memory_id}
POST /v1/memory-vector-profiles
GET  /v1/memory-vector-profiles
POST /v1/memory-vectors

# Client-side narrative-memory curation. These slash action subresources are
# the implemented workflow contract; every mutating route requires an
# Idempotency-Key header.
GET  /v1/memory-curation-preflight
POST /v1/memory-curation-requests
GET  /v1/memory-curation-requests # ?exclude_sensitive=true omits explicitly sensitive scopes
GET  /v1/memory-curation-requests/{request_id}
POST /v1/memory-curation-requests/{request_id}/start
GET  /v1/memory-curation-runs/{run_id}
GET  /v1/memory-curation-runs/{run_id}/inputs # ?fencing_generation=N; cursor, limit 1-200, max_bytes 8192-65536
POST /v1/memory-curation-runs/{run_id}/renew
POST /v1/memory-curation-runs/{run_id}/plan
GET  /v1/memory-curation-runs/{run_id}/plan # ?fencing_generation=N; verified accepted-plan review
POST /v1/memory-curation-runs/{run_id}/apply
POST /v1/memory-curation-runs/{run_id}/cancel
POST /v1/memory-curation-runs/{run_id}/abandon
POST /v1/memory-curation-runs/{run_id}/rollback
GET  /v1/memory-curation-status

The curation-request list also accepts `state`, `limit`, `cursor`, and boolean
`exclude_sensitive`. For a full agent credential, `exclude_sensitive=true`
omits scopes whose `include_sensitive` field is explicitly true; it does not
omit a transcript scope merely because transcripts are conservatively treated
as sensitive for restricted curator profiles. `curator-preview` and
`curator-apply` credentials always omit both explicit-sensitive and
transcript-bearing scopes, regardless of the query flag.

GET  /v1/agents/{agent_id}/memories
POST /v1/agents/{agent_id}/memories
GET  /v1/groups/{group_id}/memories
POST /v1/groups/{group_id}/memories

GET  /v1/facts               # ?all_agents=true is operator/admin-only (realm-wide scan)
GET  /v1/facts:status        # token-bound owner agent, value-free current-fact capacity
POST /v1/facts
GET  /v1/facts/{fact_id}
PATCH /v1/facts/{fact_id}
POST /v1/facts/{fact_id}:primary
DELETE /v1/facts/{fact_id}

GET  /v1/agents/{agent_id}/facts
POST /v1/agents/{agent_id}/facts
GET  /v1/groups/{group_id}/facts
POST /v1/groups/{group_id}/facts

# Implemented sealed plane: agent-owned, ciphertext-only API.
# See the authoritative route list above for key enrollment and rotation.
GET  /v1/secrets
GET  /v1/secrets:status
POST /v1/secrets
GET  /v1/secrets/{secret_id}
POST /v1/secrets/{secret_id}:archive
POST /v1/secrets/{secret_id}:restore
POST /v1/secrets/{secret_id}:delete
POST /v1/secrets/{secret_id}/fields/{field_id}:access

# Target-only sealed routes; not registered in schema 67.
PATCH  /v1/secrets/{secret_id}
DELETE /v1/secrets/{secret_id}  # irreversible purge, not tombstone delete
POST   /v1/secrets/{secret_id}:copy
POST   /v1/secrets/{secret_id}:grant
POST   /v1/secrets/{secret_id}:revoke
GET    /v1/agents/{agent_id}/secrets
POST   /v1/agents/{agent_id}/secrets
GET    /v1/groups/{group_id}/secrets
POST   /v1/groups/{group_id}/secrets
POST   /v1/totp/{secret_id}:enroll
GET    /v1/totp/{secret_id}
DELETE /v1/totp/{secret_id}

POST /v1/sessions:start      # target; not implemented
POST /v1/sessions:end        # target; not implemented

GET  /v1/policies
POST /v1/policies
GET  /v1/policies/{policy_id}
DELETE /v1/policies/{policy_id}
POST /v1/policies:test

GET  /v1/groups
POST /v1/groups
GET  /v1/groups/{group_id}
PATCH /v1/groups/{group_id}
DELETE /v1/groups/{group_id}
GET  /v1/groups/{group_id}/members
POST /v1/groups/{group_id}/members
DELETE /v1/groups/{group_id}/members/{principal}

GET  /v1/messages
POST /v1/messages
POST /v1/messages:listen        # metadata-only, oldest-unacked long poll
POST /v1/messages/{message_id}:reply
POST /v1/messages/{message_id}:read
GET  /v1/messages/{message_id}:peek
POST /v1/messages/{message_id}:ack
POST /v1/messages/{message_id}:claim
POST /v1/messages/{message_id}:renew
POST /v1/messages/{message_id}:release
POST /v1/messages/{message_id}:complete

# Account-policy-gated, owner-agent-only inbound agent email.
GET  /v1/email/address
GET  /v1/email:status
GET  /v1/email
POST /v1/email:listen
GET  /v1/email/checkpoint
POST /v1/email/{message_id}:read
POST /v1/email/{message_id}:code-consumed
POST /v1/email/{message_id}:ack
POST /v1/email/{message_id}:claim
POST /v1/email/{message_id}:renew
POST /v1/email/{message_id}:release
POST /v1/email/{message_id}:complete

# Independently account-policy-gated outbound agent email.
POST /v1/email:send
POST /v1/email/{inbound_message_id}:reply
GET  /v1/email/sent
GET  /v1/email/sent/{send_id}

# Operator-only, value-free receive and send lifecycle controls.
GET   /v1/agents/{agent_id}/email-receive
PATCH /v1/agents/{agent_id}/email-receive
GET   /v1/realms/{realm_id}/email-receive
PATCH /v1/realms/{realm_id}/email-receive
GET   /v1/agents/{agent_id}/email-send
PATCH /v1/agents/{agent_id}/email-send
GET   /v1/realms/{realm_id}/email-send
PATCH /v1/realms/{realm_id}/email-send

# Exact configured canary agent only; opaque challenge is POST-body-only.
POST /v1/email/retry-canary:arm
POST /v1/email/retry-canary:status

# Cell-local signed relay endpoint; no agent/operator bearer token.
POST /v1/internal/agent-email:ingest

# Bearer-protected, content-free provider lifecycle callback.
POST /v1/internal/agent-email-send:provider-event

# Control-plane-to-cell system projection; provision-token authenticated.
POST /v1/accounts/{account_id}:email-realm-alias
GET  /v1/accounts/{account_id}:email-realm-alias?claim_id={claim_id}
GET  /v1/accounts/{account_id}:email-realm-aliases

GET  /v1/message-requests
POST /v1/message-requests
GET  /v1/message-requests/{request_id}
POST /v1/message-requests/{request_id}:offer
POST /v1/message-requests/{request_id}:decline
POST /v1/message-requests/{request_id}:select
POST /v1/message-requests/{request_id}:cancel
POST /v1/message-requests/{request_id}:claim
POST /v1/message-requests/{request_id}:renew
POST /v1/message-requests/{request_id}:release
POST /v1/message-requests/{request_id}:complete

# Append-only visible conversation ledger, except owner-authorized redaction.
# Agents write their own; account operators read all; owner operators redact.
GET  /v1/transcripts
POST /v1/transcripts
GET  /v1/transcripts/{transcript_id}
POST /v1/transcripts/{transcript_id}/entries
POST /v1/transcripts/{transcript_id}/entries:batch
POST /v1/transcripts/{transcript_id}/entries:redact

# Token-derived product usage. V0 is deliberately agent-self only.
GET  /v1/usage

# Value-free core-record operations and memory changes. Agent-self only.
GET  /v1/activity

# Cross-realm conversation/task resource (post-v0 collaboration).
GET  /v1/conversations
GET  /v1/conversations/{conversation_id}

# Realm federation allow-list (accepted peers). federation:manage scope.
GET    /v1/federation/peers
POST   /v1/federation/peers
DELETE /v1/federation/peers/{peer}

GET  /v1/tokens
POST /v1/tokens
GET  /v1/tokens/{token_id}
POST /v1/tokens/{token_id}:rotate
POST /v1/tokens/{token_id}:revoke

GET  /v1/audit
GET  /v1/audit/{event_id}

# Account-scoped customer self export.
GET  /v1/export

# Provision-token-authorized account-move primitives; not customer routes.
POST /v1/accounts/{account_id}:export-evacuation
POST /v1/accounts/{account_id}:import-evacuation
POST /v1/accounts/{account_id}:start-import-evacuation
POST /v1/accounts/{account_id}:import-evacuation-status

# Target account-token billing surface; the implemented control-plane routes
# are account-scoped and listed above.
GET  /v1/billing
GET  /v1/billing/usage
GET  /v1/billing/limits
GET  /v1/billing/plans
POST /v1/billing/subscription
POST /v1/billing/payment-methods
GET  /v1/billing/sessions/{session_id}
POST /v1/billing/crypto:quote
POST /v1/billing/crypto:checkout

GET  /v1/support/tickets
POST /v1/support/tickets
GET  /v1/support/tickets/{ticket_id}
POST /v1/support/tickets/{ticket_id}:comment
POST /v1/support/tickets/{ticket_id}:close
PATCH /v1/admin/accounts/{account_id}/tickets/{ticket_id}/retriage
```

This sketch is allowed to evolve during implementation, but the style should
remain stable.

`GET /v1/capabilities` reports registered route families, including
`features.facts.supported: true` when the fact service is wired. Discovery is
public and value-free; supported routes still enforce authentication,
authorization, and operation-specific policy gates.
`features.transcript_redaction.supported` independently reports the owner
redaction route when principal authentication and its callback are configured.

`GET /v1/transcripts/{transcript_id}` accepts either forward paging with
`after_sequence` and `limit` or a bounded newest-page read with `tail=true` and
`limit`. Results remain ordered oldest-first and return `next_after_sequence`
when another forward page exists. `limit` defaults to 100 and is capped at 500.

The batch append accepts 1-100 ordered entries. Transcript creation and entry
append are retry-safe when the caller supplies external ids. Reusing an entry
external id with different content is a conflict; `reply_to_external_id` may
refer to an earlier entry in the same transcript, including an earlier entry in
the same batch.

`GET /v1/usage` accepts only an active agent token; account operators cannot
expand it into another agent's view. `since` and `until` are RFC3339, repeated
`dimension` parameters filter dimensions, and `group_by` is `hour` or `day`
(default `day`). The default window is 30 days. Hourly windows are capped at 90
days and daily windows at 1,830 days (five 366-day years). Unknown dimensions
and activity dimensions (`operation_*`, `memory_*`, and the activation marker)
are rejected with HTTP 400; the closed vocabulary is listed in
[Usage Report](json-contracts.md#usage-report).
Results contain at most 10,000 time-bucket `points`, ordered by bucket start,
dimension, and unit, and at most 10,000 `totals` grouped from those points.
Both arrays include `quantity`, `unit`, and source `event_count`. The always
present boolean `truncated` is true when additional points were omitted; totals
then describe only the returned points. Partial results require explicit
`allow_truncation=1` (CLI `--allow-truncation`); otherwise exceeding the cap
returns HTTP 422 with `code: usage_query_too_large`, an `error` message stating
the cap and remedies, and `max_rows: 10000`, without a usage report. The matched
row count is omitted because only cap+1 rows are read. There is no cursor.
Narrow `--since`/`--until`, choose a coarser `--group-by`, or opt in explicitly.

`GET /v1/activity` is a passive, agent-only report of recorded core data
operations and memory changes. It accepts RFC3339 `since` and `until` and
`group_by=hour`; the default covers 24 UTC hour buckets, including the current
partial hour. Windows are limited to 31 days after rounding the start down.
Unknown or duplicate parameters are rejected. The response wraps
`witself.agent-activity.v1` in `activity`, with canonical identity, hourly
points, totals, a nullable persistent `tracking_since`, and `truncated: false`.
See [Agent Activity Report](json-contracts.md#agent-activity-report) and the
[activity guide](agent-activity.md) for units, coverage, and retry semantics.
Read-meter failures do not fail the domain response and increment
`witself_activity_metering_failures_total`; write metering stays transactional.
Malformed/duplicated activity-intent headers are ignored, including on self and
auth routes. This does not relax domain `Idempotency-Key` validation.
Automatic hydration recall and curator bookkeeping reads carry observation
intent and no activity ID; explicit memory recall remains deliberate.
Activity events retire after 35 days in bounded maintenance batches; markers
and rollups survive and archives preserve their authoritative activity totals.

`POST /v1/support/tickets` admits at most 10 new tickets per account in a
rolling 60-second window by default, shared across the account's operators and
API/CLI calls. `WITSELF_SUPPORT_TICKET_RATE_LIMIT` (1–1,000) and
`WITSELF_SUPPORT_TICKET_RATE_WINDOW` (whole seconds, 1 second–24 hours) configure
this bound.
The defaults match the parked support-email channel's 10-per-60-second shape.
Refusal returns HTTP 429 with `code: rate_limited`, `retryable: true`,
`retry_after` in seconds, and a `Retry-After` header. The `details` object
contains `scope: account`, `limit`, `window_seconds`, and `retry_after`. Reads
and customer replies do not consume this new-ticket allowance.

The optional `witself-worker` support age-out job defaults off. When enabled,
it resolves stale `awaiting_customer` tickets on active accounts only after a
human administrator has replied. Threads are retained and a customer reply
can reopen a resolved ticket. See the [Helm configuration](helm-chart.md) for
bounded age and batch controls. This does not change the published promise of
a human first response within 1 business day.

`/metrics` is intentionally outside `/v1` because it is an operational
Prometheus scrape endpoint, not a product API resource. It should be served on
the dedicated metrics listener, default `:9090`, and must not expose memory
content, fact values, message bodies or payloads, embedding vectors, secret
values, field values, TOTP seeds or codes, raw paths, query strings, user
input, or high-cardinality customer metadata.

Health routes should be served on the dedicated health listener, default
`:8081`, at the short `/livez`, `/readyz`, `/startupz` (plus `/healthz` alias)
paths rather than under `/v1`.

`WITSELF_RUNTIME=local` explicitly selects the local runtime configuration for
`witself-server` and `witself-worker`. Unset or empty retains hosted behavior;
any other value refuses startup. The local configuration requires an explicit
`WITSELF_DATABASE_URL` (`DATABASE_URL` does not provide a fallback), numeric
loopback listeners, and a private
owned `WITSELF_LOCAL_SPOOL_DIR` (Windows: directory ownership (SID) check only;
DACL privacy is pending). Server defaults are `127.0.0.1:8080` for API,
`127.0.0.1:8081` for health, and `127.0.0.1:9090` for metrics; worker defaults
are `127.0.0.1:8082` for health and `127.0.0.1:9091` for metrics. These binaries
do not own or bind PostgreSQL. This configuration is inactive by default and
does not install or activate a local cell.

`WITSELF_LOCAL_MIGRATION_WAIT` is a positive duration (default `120s`) bounding
server migration waits; shutdown signals cancel those waits, while an in-flight
migration file finishes before cancellation is reported.
`WITSELF_LOCAL_JOB_RESTART_POLICY` selects `never` (default) or `on-failure` for
worker jobs. The latter restarts unexpected error or nil returns after exponential
backoff from 1s to 30s, allows five consecutive restarts, and resets after a job
runs for 10 minutes. Both settings apply only with `WITSELF_RUNTIME=local`.

Under the local runtime configuration, `GET /readyz` returns HTTP 200 with
`ok\n` only when the store pings, the attached database's applied Goose schema
version equals the compiled store schema version, and the bootstrap account
exists and is active. A failed check returns HTTP 503. Both answers, of the
server and of the worker, carry the header `X-Witself-Process-ID` with the
decimal process ID of the answering program: a local cell counts only the answer
of the program that it started itself, because another cell's program can hold
the same port. The header is no proof against a hostile local program. When
`WITSELF_LOCAL_ACCOUNT_ID` is set, startup also requires the bootstrap account
id to match it; a refusal names the variable without exposing its value.
The worker requires an already-created active default account; start the server
first. The account check runs after migration, so it is not a guard against
writes to a wrongly configured database. Installation identity is deferred to a
later slice.
The unauthenticated `GET /v1/version` keeps its JSON shape and reports the
attached database's applied schema in `store_schema_version`, including when
that version differs from the compiled version and readiness fails. If the
applied schema cannot be read, the local version endpoint returns HTTP 503
with a value-free error instead of substituting the compiled version.

Hosted server health and version behavior remains unchanged: `/readyz` does not
name its process and uses the existing readiness callback (a store ping when a
database is configured and unconditional readiness otherwise), and
`/v1/version` reports the compiled store schema version. `/livez`, `/startupz`, and `/healthz` remain independent
of database readiness in both configurations.

Auth session routes are for CLI-initiated browser/device-code login when
Witself owns the session flow. Self-hosted first-operator bootstrap should use
a one-time bootstrap token and `POST /v1/bootstrap/operator`; it must not rely
on a default admin password.

## Action Route Notes

The action routes carry Witself's integrity-sensitive verbs. They are
`POST`-only. Implemented memory mutations use idempotency keys and metadata-only
audit events; read-only recall does neither:

- `GET /v1/facts:status` is a read-only status exception to the action-route
  convention. It returns the authenticated owner agent's value-free
  `fact_capacity` projection. `used` counts resolved, non-deleted current facts
  across all subjects; assertions, candidates, aliases, history, evidence, and
  tombstones do not consume another slot. For a finite maximum, `near_limit`
  starts at 90 percent. The route returns no ids, subjects, predicates, values,
  or history.
- `GET /v1/memories:status` returns the authenticated owner agent's value-free
  `memory_capacity` projection: `used`, nullable `max` and `remaining`,
  `unlimited`, `near_limit`, `at_limit`, and `over_limit`. For a finite maximum,
  `near_limit` begins at 90 percent and remains true at or beyond the cap.
  `used == max` sets `at_limit`, is not over-limit, and refuses another
  net-growing write.
  This read returns no memory ids, content, evidence, or plan data.
- `POST /v1/memories:recall` is implemented for the token-bound agent's active
  current heads. The body accepts literal query text plus kind, tags, links,
  origin, capture reason, occurrence/capture ranges, sensitivity, limit, and an
  opaque filter-bound cursor. The optional body input `query_fallback` accepts
  only an absent/empty value or `any_terms`; other values return HTTP 400.
  Clients that omit it or send an empty value get strict matching.
  `query_fallback=any_terms` opts in to the lexical retry described below; the
  CLI and MCP recall handler send it automatically. It is ignored when
  `vector_profile_id` is set, and hybrid recall never retries with any-word
  matching or sets the response's `query_fallback`. Older servers ignore this
  body input and continue strict matching. PostgreSQL full-text, salience, and
  recency produce explicit score components and stable ordering; the backend
  makes no model or embedding call. Supplying both `vector_profile_id` and a
  compatible `query_vector` enables deterministic hybrid scoring over the
  bounded candidate universe. Responses expose similarity, per-hit vector use,
  profile, coverage, candidate counts/limit, truncation, retrieval mode,
  degradation reason, and `query_fallback`. With no profile, or zero compatible
  rows, lexical recall remains the baseline.
  Cross-agent/group recall remains future work.
  Without a vector profile, every query word must appear in the memory content
  in exactly that form (PostgreSQL `websearch_to_tsquery`, `simple`
  configuration); use two to four distinctive keywords or join alternatives
  with `OR`.
  Without a vector profile, if no memory contains every word of a plain query
  of two or more words, recall retries once with any-word matching (common
  words dropped) and reports query_fallback=any_terms; queries with double
  quotes, a leading minus, OR, a single word, or only common words are not
  retried. For example, `the a` and `migration` are not retried.
- `POST /v1/memory-vector-profiles` creates or exactly replays one immutable
  agent-owned profile declaring provider/model/recipe identity, dimensions,
  distance metric, and normalization. `GET /v1/memory-vector-profiles` returns
  the caller's bounded profile set. These identifiers describe a client recipe;
  they are not backend provider configuration or credentials.
- `POST /v1/memory-vectors` stores or exactly replays one finite vector bound to
  a profile, exact memory id/version, and content hash. The response is a
  value-free receipt and never returns vector components. Migration `0032`
  stores vectors as portable JSONB; no pgvector extension is required.
- `POST /v1/memories/{memory_id}/supersede` atomically supersedes one exact
  active version with a nonempty caller-authored replacement set. It requires
  an operation `Idempotency-Key` header, positive `expected_version`, and one
  body `idempotency_key` plus exact, pending, or explicitly unavailable evidence
  for every replacement. HTTP 201 returns the full authorized source and
  replacements plus a value-free receipt containing the supersession set,
  exact version references, replacement count and SHA-256 membership digest,
  actor, request hash, and retry key. The current HTTP, Go client, CLI, and MCP
  surfaces are agent-self only.
- Capture, restore, reactivate, supersede, and curation apply share the
  per-agent `stored_memory` gate. The server evaluates their net active-memory
  effect under the owner-agent concurrency fence after resolving exact
  idempotent replay. A positive delta that would exceed a finite maximum returns
  HTTP 403 with `code: "stored_memory_limit_reached"`, `retryable: false`, and a
  value-free `limit` object. Reads and zero- or negative-delta correction and
  consolidation remain available at or above the maximum.
- Current-memory and history outputs preserve the immutable source-version
  receipt fields (`supersession_set_id`, `supersession_set_revision`,
  `supersession_replacement_count`, `supersession_replacement_digest`) and
  separately project the currently unreverted relation set as
  `active_supersession_set_id` and `active_supersession_set_revision`.
  Reactivation clears only the active projection; it does not rewrite the
  historical receipt. These fields are value-free and survive broad-response
  redaction.
- `content_encoding` is `plain` by default and may be `base64` for canonical
  binary-safe content. Capture and supersede replacements use that field;
  adjust uses `set_content_encoding`; current and historical outputs include
  the effective value. JSON body ceilings account for worst-case escaping of
  store-legal inputs: 8 MiB for capture, 16 MiB for adjust, and 257 MiB for a
  32-replacement supersede. Exceeding a ceiling returns HTTP 413.
- `POST /v1/memories:consolidate` is not implemented and must not make semantic
  decisions in the backend. Deeper merge/split work uses an exact,
  caller-authored plan submitted through the implemented curation run; direct
  one-to-many supersede already uses the exact caller-authored route above. See
  [narrative-memory-and-curation.md](narrative-memory-and-curation.md).
- The 15 curation endpoints, including preflight, are deliberately
  resource/action slash routes because
  they operate on durable queue requests and fenced run resources. Request
  creation coalesces equivalent open work. Request listing uses stable,
  filter-bound cursor pagination; an empty state filter lists claimable due
  work, while an explicit state lists that lifecycle state. `start` claims one
  due request and freezes bounded, authorized memory/evidence/transcript/cursor
  inputs under one lease and fencing generation. `GET .../inputs` requires that
  fence and pages the immutable snapshot. `renew`, `plan`, `apply`, `cancel`,
  and `abandon` also require the fence; `plan` accepts strict
  `witself.memory-plan.v1`, and `apply` additionally binds its accepted revision
  and lowercase SHA-256 hash. `rollback` instead binds the apply receipt and the
  complete expected produced-head set. It refuses downstream consumers, never
  cascades, never rewinds source cursors, and queues a read-only replay. All
  responses are `private, no-store`; the input content is untrusted data. The
  backend provides concurrency, validation, persistence, and compensation only
  and never launches or calls an AI model.
- `POST /v1/agents/{agent_id}/curator-tokens` is operator-authorized and returns
  one short-lived agent credential once. Its required immutable
  `access_profile` is `curator-preview` or `curator-apply`, its audit display
  name is mandatory, and its TTL must be greater than zero and no more than
  24 hours. Existing and ordinary tokens have profile `full`. Curator profiles
  fail closed on every ordinary domain route. Preview may list/get/start/page/
  renew/plan/get-plan/abandon/status curation; apply adds only apply. Neither profile may
  create/cancel/rollback work, include sensitive inputs, write facts/messages/
  direct memories, or permanently delete anything. The credential response is
  `private, no-store`, and normal token revocation applies.
- `GET /v1/memory-curation-preflight` is authenticated and reports the effective
  principal, token id/profile/expiry, exact allowed operations, plan schema,
  inference boundary, server limits, and the same value-free
  `memory_capacity` projection for the presented credential. Clients must use
  it instead of treating deployment-wide `/v1/capabilities` as an
  authorization decision. Its `limits` object includes `min_page_bytes` (8192)
  and `max_page_bytes` (65536). Plan acceptance reports count-only
  `active_memory_delta` and `projected_active_memories`; apply recomputes the
  projection from locked live heads and refuses a net-growing over-cap plan
  atomically.
- `POST /v1/memories/{memory_id}:forget` appends a reversible `forgotten`
  version. `DELETE /v1/memories/{memory_id}` is the guarded physical purge.
- `POST /v1/memories/{memory_id}:restore` appends an active version from a valid
  forgotten state.
- `POST /v1/memory-evidence/{evidence_id}/resolution` appends one terminal
  resolution to a pending evidence row. The body selects exactly one exact
  transcript range, source memory/version, realm message, import-artifact
  locator, or explicit unresolvable reason; `Idempotency-Key` is required. The
  pending row is immutable.
- `DELETE /v1/memories/{memory_id}?dry_run=true` is the implemented value-free
  permanent-deletion preview. It accepts the memory id only: mutation guards,
  authorization assertion, and idempotency key are rejected, and no preview
  resource/id/expiry is created. Apply omits `dry_run`, supplies
  `expected_version` and `scrub_set_revision` query parameters, and requires
  both `Idempotency-Key` and `X-Witself-Direct-User-Authorized: true`. The latter
  is valid only for this turn's direct current-user request for that exact
  memory. `reason_code` is server-owned (`direct_user_request`) and a supplied
  query value is rejected. Apply conflicts on stale guards or live incoming
  dependencies and returns an exact replay for the same apply key and guards.
- `POST /v1/transcripts/{transcript_id}/entries:redact?dry_run=true` previews
  an inclusive `from_sequence`/`until_sequence` body range of 1–100 entries.
  Only a live root or `account_owner` operator with a full-profile token may
  redact any transcript in its account, including a deleted agent's transcript.
  Active and suspended accounts are accepted; pending and closed accounts are
  refused. Preview rejects a revision or `Idempotency-Key`; apply omits
  `dry_run`, supplies `expected_redaction_set_revision` and requires
  `Idempotency-Key`. There is no direct-user header. Unknown fields, including
  `reason_code`, are rejected; the server fixes the reason to `owner_request`.
  A stale revision or different-key retry returns 409, account movement returns
  409 `account move in progress`, and a fresh apply over an already-redacted
  range returns 410. A missing or foreign-account transcript returns 404;
  agents and non-owner operators get 403 before transcript lookup. Both
  responses use `Cache-Control: private, no-store` and expose only value-free
  descriptors, counts, and guards. Apply cancels covering open/planned curation
  work in the same transaction and writes one operator audit event, with no
  usage or activity write. See [transcript-ledger.md#redaction](transcript-ledger.md#redaction).
- `GET /v1/facts/{fact_id}/history` returns HTTP 200 with `assertions` (newest
  first, at most 1,000) and `truncated`. A true flag means older assertions remain.
  There is no cursor; traversal remains capped. This successful bounded response
  replaces the former client error for histories beyond 1,000 assertions.
- `POST /v1/facts/{fact_id}:primary` is the atomic primary promotion. It demotes
  any prior primary of the same logical kind for the same owner.
- `DELETE /v1/facts?dry_run=true&subject={subject}&predicate={predicate}`
  resolves an exact canonical address and returns a value-free permanent-
  deletion preview without recording retrieval usage. A fact-id preview is
  also available at `DELETE /v1/facts/{fact_id}?dry_run=true`. Apply uses the
  fact-id route without `dry_run`, requires
  `Idempotency-Key`, `expected_resolved_assertion_id`, and the preview's
  `expected_candidate_revision`, and returns HTTP 409 when either the resolved
  assertion or address-matching candidate set changed after preview. It permanently removes
  assertions and address-matching candidates, retains a value-free fact
  tombstone plus immutable usage events, and returns HTTP 410 for a deleted
  target that is not an idempotent replay. Ordinary fact reads exclude the
  tombstone. A new fact at that address requires explicit recreation.
- `POST /v1/policies:test` evaluates whether a given subject, permission,
  target, and scope would be allowed under current policy, returning the
  deciding policy id or a deny reason. It is the canonical dry-run for access
  decisions and does not mutate state.
- `POST /v1/messages:listen` performs a stateless metadata-only long poll for
  the caller's oldest unacknowledged inbound messages. The body accepts
  `wait_seconds` (0–20, default 20), `from_agent`, `thread_id`, `kind`, and
  `limit`; the response contains `messages` and `timed_out`. It has no cursor
  and changes no read/ack state. Each server process bounds concurrent listen
  admission; saturation returns HTTP 429 with `Retry-After` so callers can retry
  without losing durable mailbox state. On list and listen, a lowercase
  `agent_` `from_agent` selector matches only that exact sender ID and never a
  same-text name; ordinary selectors use exact ID-or-name matching with ID
  precedence.
- `POST /v1/messages` normalizes an omitted `kind` to actionable `request`.
  Clients use explicit `kind=note` for FYI-only delivery with no implied reply
  or provider-inference requirement; an active client acknowledges it only after
  handling it. `to.kind` is `agent`, `agents`, or `realm`. Direct input uses one
  `id`; explicit-list input uses 1-64 `ids`;
  realm input supplies neither. Every selector resolves exactly and
  case-sensitively inside the token-derived realm, the whole operation is
  all-or-none, and a realm snapshot excludes the sender. A selector beginning
  with lowercase `agent_` is an ID-only reference and never falls back to an
  agent name; other selectors use exact ID-or-name resolution with ID
  precedence.
- `POST /v1/messages/{message_id}:reply` is recipient-only. It verifies that the
  caller received the parent, then derives the recipient from the parent sender
  and derives the thread, `reply_to_message_id`, and `causal_depth` (parent plus
  one). Caller-supplied routing, identity, or depth fields are rejected.
- `GET /v1/messages/{message_id}:peek` returns the existing
  `{schema_version, message}` envelope with body and payload for the
  authenticated recipient. It preserves delivery, processing, read/ack state,
  audit events, and usage. A sender without a recipient delivery cannot read
  through this route. Messaging entitlement and live account/realm/agent
  checks are the same as `:read`; claim ids and lease expiry are redacted.
  The endpoint requires GET (HEAD is refused) and uses
  `Cache-Control: private, no-store`. Console body display remains separate.
- `POST /v1/messages/{message_id}:read` returns content and records only the
  recipient read transition; `POST /v1/messages/{message_id}:ack` separately
  records per-recipient acknowledgement and returns metadata only, never the
  message body or payload.
- `POST /v1/messages/{message_id}:claim` acquires or idempotently replays a
  30–900 second direct-delivery processing lease for the token-bound recipient.
  Taking an available or expired delivery advances a monotonic generation;
  claiming does not read or acknowledge. Generation is solely the stale-writer
  fence; it is not a failure-attempt counter.
- `POST /v1/messages/{message_id}:renew` and `:release` require the exact live
  `claim_id` and generation. Renewal replaces the database-time expiry; release
  makes processing available and invalidates the old fence without acking.
  Release accepts optional `deterministic_failure` (default false); only true on
  an exact-fence release atomically increments migration-0036 `failure_count`.
  Installed foreground policy directs a client not to mark provider-wide,
  configuration, cancellation, timeout, or lease-maintenance failures
  deterministic and to complete the fifth deterministic attempt as a durable
  escalation. The backend stores the count but cannot force model compliance.
- `POST /v1/messages/{message_id}:complete` validates the exact unexpired fence
  and required `Idempotency-Key`, then in one transaction creates a
  server-routed result reply at parent `causal_depth + 1`, links it to the
  delivery, and marks processing completed. It returns HTTP 201 with
  `processing` and `message`; it does not ack. Active conflicts and stale fences
  return HTTP 409.
  The message sender is always derived server-side from the token, never from
  the request body; sender forgery is structurally impossible.
- Inbound and outbound `/v1/email` routes are independently registered and
  gated. Inbound owner routes require a valid process-lifetime receive mode;
  production receive uses an exact account cohort, while the retired
  compatibility mode remains limited to one realm plus 5–10 agents. Every
  inbound owner route rechecks that scope and requires a full agent token;
  operator, non-full credential-profile, and unenrolled-agent access is denied.
  `GET /v1/email/address` returns the caller's one provisioned address. Startup
  reconciliation provisions exactly the configured agents and fails closed on
  a missing agent, wrong realm, name collision, or ownership mismatch.
- Outbound owner routes are separate from process-local receive configuration.
  `POST /v1/email:send`, `POST /v1/email/{inbound_message_id}:reply`, and the
  metadata-only sent list/show routes require effective `agent_email_send` plus
  the current agent and realm send controls. A disabled direction returns the
  stable, non-retryable `feature_not_enabled` refusal before an outbox row or
  rate debit is created. Plan and account-policy changes take effect from the
  resolved snapshot without reinstalling a client or restarting the server.
  Send and reply accept one recipient and plain UTF-8 text only; sender,
  Reply-To, and reply provenance are server-derived. Admission always retains
  platform-only account-minute, account-day, and normalized-recipient-day
  breakers in addition to the agent and realm minute limits.
- `GET /v1/email` is metadata-only and cursor-paginated (`unread`, `unacked`,
  `limit` 1–100, `cursor`). `POST /v1/email:listen` is a stateless metadata-only
  long poll (`wait_seconds` 0–20, default 20; `limit` 1–100) over oldest
  unacknowledged mail. Neither operation marks read/acknowledged, exposes body
  text, raw MIME, attachment names/media types/content, or returns an active
  claim capability. The metadata projection includes attachment count,
  attachment-storage byte counts, and payload-retention state. Listen admission
  is bounded per process and per agent.
- `GET /v1/email:status` is value-free and reports the effective per-message
  raw-MIME maximum plus account-wide attachment-storage capacity (`used`,
  nullable `max`/`remaining`, `unlimited`, `near_limit`, `at_limit`, and
  `over_limit`). It never exposes message, sender, or attachment content.
- `POST /v1/email/{message_id}:read` marks read and returns bounded decoded text
  with the sender explicitly unverified. Raw MIME, HTML markup, attachment
  names/media types/bytes, trusted auth results, and provider identifiers are
  unavailable. `:code-consumed` records only a one-time timestamp after a
  client successfully uses a low-risk expected code; it never stores or returns
  the code. `:ack` remains a separate metadata-only durable handling marker.
- `:claim`, `:renew`, `:release`, and `:complete` mirror the ordinary mailbox's
  30–900 second exact-fence lifecycle. Claim and complete require an
  `Idempotency-Key`; renew/release/complete require the live claim id and
  generation. Email completion creates no reply/result artifact and does not
  acknowledge the message.
- `GET|PATCH /v1/agents/{agent_id}/email-receive` and
  `GET|PATCH /v1/realms/{realm_id}/email-receive` are operator-only,
  path-bound, value-free lifecycle controls; they never expose an address or
  message metadata. Effective receive is enabled only when both independent
  layers are enabled. A suspended account may inspect or disable either layer,
  but cannot re-enable one until resume. Pending and closed accounts are
  denied.
- The retry-canary arm/status routes exist only when one exact enrolled canary
  agent is configured and accept only that agent's full token. They return
  cumulative value-free state and never echo the opaque challenge.
- `GET /v1/email/checkpoint` and the enrolled caller's `email_checkpoint` in
  `GET /v1/self` are value-free pending-mail hints. They contain no address,
  message id, sender, subject, body, attachment, or processing fence.
- `POST /v1/internal/agent-email:ingest` accepts only the byte-identical raw body
  with the receive service's Ed25519 relay headers. It verifies key id, signature, body
  digest/size, audience, and a bounded timestamp window before calling the
  scoped store. The endpoint is capped at the 25 MiB transport ceiling; the
  owning cell enforces any lower resolved account limit and returns the exact
  content-free `over_size` verdict. Successful `accepted` is emitted only after
  the owning cell commit. It is not a public bearer-token route. Schema 88 adds
  no route-provenance relay header: the route-projection signature is verified
  at the edge and is not forwarded. The cell derives canonical, managed-alias,
  or custom-domain receipt provenance from the existing signed envelope
  recipient and its local route rows.
- `POST /v1/internal/agent-email-send:provider-event` is the independent,
  content-free lifecycle callback used by the sending adapter's Queue consumer.
  It requires the dedicated provider-event bearer, derives the target account
  and cell from the adapter's bounded route map, validates the exact event and
  dispatch provenance, and folds one closed `delivered`, `deferred`, `bounced`,
  `failed`, `rejected`, or `complained` outcome idempotently into the durable
  outbox. It accepts no sender, recipient,
  subject, body, or arbitrary target selector. Cloudflare retries every non-204
  response and moves exhausted work to the configured DLQ; the cell never asks
  the adapter to resend a logical message.
- `GET|PATCH /v1/agents/{agent_id}/email-send` and
  `GET|PATCH /v1/realms/{realm_id}/email-send` are operator-only, path-bound,
  value-free kill switches. Effective send requires an active account, effective
  account send entitlement, a live agent, and both layers enabled. A suspended
  account may inspect or disable a layer but cannot enable one.
- Canonical Realm-ID routes have an independent bounded inventory. The
  control-plane schedule does nothing unless
  `CP_REALM_EMAIL_CANONICAL_INVENTORY_ENABLED` is exactly `true`. Its controller
  writes applied destinations only when
  `CP_REALM_EMAIL_CANONICAL_DELIVERY_ENABLED` is also exactly `true`; otherwise
  it can still converge retry-suspended and retired authority. The Email Worker
  independently requires `REALM_EMAIL_CANONICAL_DELIVERY_ENABLED=true` before
  relaying a canonical route. All three gates are default-off.
- `POST /v1/accounts/{account_id}/realms/{realm_id}:close` authenticates the
  account operator against the current cell. Its platform-admin counterpart is
  `POST /v1/admin/accounts/{account_id}/realms/{realm_id}:close`. Both accept an
  `idempotency_key` and drive the same durable operation. The controller rejects
  any live or pending realm alias or non-retired custom-domain route, prepares
  the cell's exact route generation, publishes a retired canonical route, and
  commits the cell tombstone. It
  returns 202 with the current phase while converging and 200 when complete;
  retry the same request and idempotency key. It stores the operation only for a
  realm of that account, and a 404 or 409 refusal before the cell is fenced ends
  the operation, so a later close needs a new request, for which the same
  idempotency key may be used. Direct deletion on a managed cell
  fails closed so it cannot bypass this ordering.
- The provision-token cell routes expose only portable, value-free lifecycle
  state. `GET ...:email-realm-route` reads one realm; bounded
  `GET ...:email-realm-routes` includes live, closing, and retired rows.
  Prepare requires the live generation and changes it once to `closing`;
  commit requires that prepared generation and atomically records `retired`
  with the realm soft-delete. Exact replays are idempotent. A stale generation,
  different operation id, nonempty realm, or applied alias returns conflict.
- Realm alias claims are globally authoritative in one control-plane Durable
  Object, while account, realm, and skeleton mutation lanes are independently
  serialized so unrelated work does not share a global head-of-line lock.
  Customer creation rechecks the account operator against its live cell
  and requires both `agent_email_realm_alias` and a positive or explicitly
  unlimited `agent_email_realm_aliases_per_realm` limit. Platform-admin
  approval rechecks the current plan, applies and reads back the exact cell projection, then
  publishes isolated edge-directory rows before exposing the assignment as
  active. Every mutation is idempotent and audited.
- Realm alias request lists also report `pending_counter_state`, the configured
  `technical_pending_limits`, and realm/account `pending_capacity` when the
  request is scoped to one realm. The technical maxima are eight open requests
  per realm and 64 per account, independent of plan capacity. Open means both
  `pending_review` and `provisioning`; a failed projection therefore keeps its
  slot. Counter rebuild is paginated and customer creation returns 503 until it
  is ready or whenever durable counter state is corrupt. A technical-ceiling
  refusal is a stable 409 with
  `code=technical_pending_limit_reached`, `scope=realm|account`, and the
  effective numeric `limit`.
- An authenticated platform administrator can recover operator-detected
  derived-counter corruption with
  `POST /v1/admin/realm-email-alias-counters:rebuild`. The bounded JSON body
  requires `reason` and `idempotency_key`. The request durably audits one
  recovery intent, fences all count-changing writes, clears only the derived
  usage keyspaces in bounded pages, rebuilds them from canonical claims, and
  performs a second bounded verification pass before reporting `ready`.
  The accepted response is returned only after the recovery alarm is armed. If
  that initial alarm write fails, the durable fence and idempotency record stay
  intact but the request returns retryable 503; replaying the same key attempts
  to re-arm and then returns the original 202 without another audit event. A
  different rebuild while one is active returns 409. A re-arm failure during
  an alarm turn propagates so the platform retries that turn. This maintenance
  route remains available while realm-alias activation is off.
- Portable alias-authority maintenance uses a second administrative boundary.
  Every journal and recovery route requires both the normal platform-admin
  bearer token and `X-Witself-Realm-Alias-Recovery` matching the distinct
  `CP_REALM_EMAIL_ALIAS_RECOVERY_TOKEN`. Bootstrap/checkpoint requests require
  a bounded reason and idempotency key, freeze authority writes, and advance one
  bounded scan step per replayed call. Recovery creation additionally requires
  a caller-minted `rear_` id, source `reaj_` stream, and exact expected
  sequence/hash. It can target only the empty named object
  `recovery:<recovery_id>`. `:advance` replays one journal entry per call;
  repeated `:verify` calls rebuild derived state in bounded pages and finally
  seal the verified target. Recovery status exposes an opaque 64-lowercase-hex
  `action_fence`; every action body requires that value as
  `expected_action_fence` with an idempotency key. Persisted actions rotate the
  fence. Calls must be serial, and only a byte-equivalent retry of the immediate
  last action replays after a lost acknowledgement. Stale fences return 409
  without mutation; an idempotency-key label is fence-scoped rather than
  globally reserved forever. Legacy v1 targets remain status-readable with a
  null fence but refuse actions. These routes never select the active object or
  perform cutover.
- The managed-alias cell projection endpoint accepts only the account cell's
  provision token and an exact `era_` claim fence, domain, label, state, and
  monotonically increasing controller revision. Equal replay is idempotent;
  stale or conflicting projections fail closed.
- The schema-88 provision-token-only
  `POST /v1/accounts/{account_id}:email-custom-domain-route` applies one exact
  join of verified domain request/allocation, realm-alias claim, realm, and
  account. Its `GET` form requires both `domain_request_id` and
  `realm_alias_claim_id` and provides the controller's exact readback fence.
  The cell stores domain-allocation, domain-state, alias, and controller
  revisions; equal-revision exact replay is idempotent, while lower revisions,
  a same-revision mismatch, a wrong binding, or retired-row resurrection fail
  closed. An applied row additionally requires the local alias at the advertised
  revision and a live realm-email route. Received messages preserve
  `canonical`, `realm_alias`, or `custom_domain` provenance; the custom variant
  stores both source ids.
- The cell's provision-token
  `GET /v1/accounts/{account_id}:email-realm-alias-target?realm_id={realm_id}`
  preflight proves only that the exact account owns that live (not soft-deleted)
  realm. Its response is content-minimal and exposes no realm name or account
  metadata.
- `GET /v1/email/realm-routes/{domain}/{realm_label}` requires the dedicated
  edge token. The route-kind `canonical | realm_alias | custom_domain` union is
  a strict unsigned schema-v1 scalar inner route, but neither this response nor
  the dynamic-route KV value exposes that inner value directly. The control
  plane signs the exact projection and returns or publishes a flat schema-v2
  object containing the same union fields plus `route_signing_key_id` and
  `route_signature`. A
  missing or unusable signer, invalid key configuration, import failure, or
  signature failure returns retryable HTTP 503 with code
  `agent_email_route_signing_unavailable`; it never emits or publishes an
  unsigned fallback. Managed-domain cache misses keep the existing bounded
  durable refresh behavior; their response path does no cell or KV repair I/O.
  A non-managed domain returns 404 without touching custom authority unless
  `CP_AGENT_EMAIL_CUSTOM_DOMAIN_ROUTING_ENABLED=true`. The custom registry then
  independently requires the owning account in
  `CP_AGENT_EMAIL_CUSTOM_DOMAIN_ROUTING_ACCOUNT_ALLOWLIST`, stages a durable
  derived intent, applies and reads back the exact cell projection, re-proves
  both authorities, and publishes the same KV key only after all fences match.
  It never writes the general account/cell directory namespace.
- The Email Worker accepts a schema-v2 route only after verifying its Ed25519
  signature with the configured key id, reconstructing and strictly validating
  the schema-v1 union, and matching the requested domain, label, and expected
  route-kind variant. It performs those checks before trusting
  `cell_audience` or `ingest_url` and before reading `message.raw`. Unsigned v1,
  malformed v2, an unknown signing key, or a mutation of any signed scalar is
  not route authority: bad KV evidence triggers the authenticated bounded
  control-plane fallback, while a bad control-plane response or failed fallback
  is a temporary SMTP failure.
- `CP_REALM_EMAIL_ALIAS_ACTIVATION_ENABLED` is an exact-`true`, default-off
  operational gate. While disabled, create, approve, internal assignment, and
  reactivation return conflict; listing, audit, reservation management,
  suspension, retirement, and terminal customer/internal-provisioning abort remain
  usable. The gate must stay off until the
  managed domain's catch-all or equivalent full-coverage route is verified.
- `REALM_EMAIL_ALIAS_DELIVERY_ENABLED` is a second exact-`true`, default-off
  Email Worker gate checked on every `realm_alias` delivery. Any other value
  tempfails the alias before content read or cell relay. Canonical Realm ID and
  legacy literal-pilot routes are unaffected.
- `AGENT_EMAIL_CUSTOM_DOMAIN_DELIVERY_ENABLED` is an independent exact-`true`,
  default-off Email Worker gate for any domain outside the configured managed
  primary/legacy set. Any other value tempfails before KV, control-plane
  fallback, either lookup limiter, or raw-MIME access. It does not affect
  managed canonical, alias, or legacy routes. The edge projection uses
  `route_kind=custom_domain` and the existing
  `email:realm-route:v1:<domain>:<realm_label>` key, with exact domain
  request/allocation and alias claim/revision fences. This gate and both
  control-plane routing controls are absent; this slice authorizes only fake,
  offline acceptance and performs no provider, DNS, MX, Email Routing, or live
  delivery change.
- `POST /v1/message-requests` requires an agent token and `Idempotency-Key` and
  creates one realm `kind=open_request` message plus an immutable candidate
  snapshot in the same transaction. `selection_policy` is omitted or
  `client_ranked`; `max_assignees` is 1-8 (default 1),
  `offer_window_seconds` is 1-900 (default 30), and `expires_in_seconds` must be
  greater than the offer window and at most 604800 (default 3600). Sender,
  realm, coordinator, thread, parent, and causal depth are derived.
- `GET /v1/message-requests` returns metadata visible to the coordinator or one
  immutable candidate, with optional `state`, `phase`, `role`, `limit`, and
  `cursor`. `GET /v1/message-requests/{request_id}` returns authorized detail:
  the coordinator sees the candidate/offer/selection/claim graph, while a
  candidate sees only its own response, offer, selected ID, selections, and
  claims; co-selected agent IDs are not exposed. Request and offer content is
  untrusted input.
- `:offer` and `:decline` are candidate-only during the bounded offer window.
  An offer atomically creates one ordinary direct `kind=offer` reply; it reserves
  no capacity. Each candidate has one idempotent response. `:select` is
  coordinator-only, accepts 1-8 offered agent IDs plus a 30-900 second
  reservation, and atomically enforces `max_assignees`. Selection is allowed
  only after the offer deadline or once no candidate remains pending; the
  backend validates but never ranks or chooses candidates. An offline
  coordinator leaves the durable request in `awaiting_selection` rather than
  falling back to first claimant. Deleting that coordinator system-cancels its
  open requests and live claims.
- `:claim` converts the selected agent's current live reservation into a claim
  and returns an opaque `mrc_` claim ID plus generation. `:renew`, `:release`,
  and `:complete` require that exact live fence. Completion atomically creates a
  server-routed direct `kind=result` reply, links it, and closes the work slot.
  `max_assignees` is a ceiling: selecting fewer is valid, and the request closes
  after a completion once that selected batch has no other live reservation or
  claim, even when the ceiling was larger.
  Cancellation is coordinator-only and invalidates every live reservation and
  claim. Deleting a candidate declines a pending response and cancels that
  agent's live claims while preserving historical offers. Stored deadlines make
  expiry and phase recoverable without a backend inference or scheduling worker.
- `POST /v1/tokens/{token_id}:rotate` issues a replacement token. The raw token
  value is returned once.
- `POST /v1/tokens/{token_id}:revoke` immediately invalidates a live operator
  or agent token by token ID. It never requires or returns the raw token value.
- `POST /v1/secrets/{secret_id}/fields/{field_id}:access` is the implemented
  explicit material-delivery route. It returns exactly one client-decryptable
  ciphertext and wrapped-DEK package with `Cache-Control: no-store`; local CLI
  or MCP code performs the reveal. The backend never decrypts the package or returns sensitive
  plaintext.
- `GET /v1/secrets:status` returns the authenticated owner agent's value-free
  retained capacity: `used`, nullable `max`, nullable `remaining`, `unlimited`,
  and `over_limit`. Active and archived bundles count; tombstones do not.
  Missing `stored_secret` means unlimited and zero is a real cap.
- `POST /v1/secrets` returns HTTP 403 with
  `code: "stored_secret_limit_reached"`, `retryable: false`, and a `limit`
  object when an ordinary create would exceed the owner-agent cap. Exact
  idempotent replay is resolved before the gate. Same-owner create/delete
  capacity changes serialize across replicas.
- `POST /v1/secrets/{secret_id}:archive` is the reversible soft-retire path and
  `POST /v1/secrets/{secret_id}:restore` reverses it within the retention
  window.
- `POST /v1/secrets/{secret_id}:delete` accepts
  `{"expected_row_version": N}` plus `Idempotency-Key` and performs a guarded
  tombstone delete of an active or archived secret. It increments the row
  version, returns a redacted tombstone and value-free receipt, and releases
  retained capacity. The same transaction scrubs identifying/public secret
  metadata and deletes all field and wrapped-DEK rows. Ordinary get/list/access
  routes exclude the remaining minimal value-free tombstone. Permanent
  `DELETE` purge of that tombstone, `PATCH` update, copy, grants/group
  ownership are target-only and are not registered in schema 67. TOTP
  calculation takes place in the active client, with no backend code route.
- `/v1/vault/enrollments` implements the five-state, short-lived transfer
  lifecycle. `:receive` is an opaque target read; `:consume` proves durable
  local receipt before terminal capsule purge. Collection/exact lifecycle reads
  remain available while suspended, but `:receive` and non-cancel mutations are
  active-only; `:cancel` is the suspended-account safety path.
- `/v1/vault/rotations` implements an `open|committed|cancelled` wrapper
  lifecycle. `GET .../open` is the crash-resume discovery route, item pages are
  deterministic, and `:commit` atomically flips a fully staged plan. Commit
  requires a value-free `recovery_disposition`: either
  `{"mode":"recovery_artifact","artifact_sha256":"<64 lowercase hex>"}` or
  `{"mode":"risk_accepted"}`. The disposition participates in the request
  hash and retry fence and remains visible on the committed rotation and its
  audit event; artifacts, paths, passphrases, and key material never cross the
  API boundary. Open/exact lifecycle reads remain available while suspended;
  item pages and every mutation except `:cancel` remain active-only.
- Password generation and TOTP calculation are implemented locally. There is
  no `/v1/password:generate` or `/v1/totp/{secret_id}:code` server route.

Cross-agent and operator-override mutations over `:forget`, `DELETE`, and the
`curate`-style `PATCH` routes require an audit reason in the request body and
support `dry_run`; see [api-contract.md](api-contract.md).

Some CLI commands map onto these routes without a dedicated path:

- `witself agent rename` is plain CRUD over `PATCH /v1/agents/{agent_id}`; its
  `--rotate-tokens` option composes the existing token `:rotate` action.
- `witself memory adjust` and `witself fact set` are plain CRUD over
  `PATCH /v1/memories/{memory_id}` and `POST`/`PATCH` on `/v1/facts`; the
  `--primary` option composes the `:primary` action.
- `witself auth login` uses `POST /v1/auth/sessions` and `witself whoami` uses
  `GET /v1/whoami`, but `witself auth status` and `witself auth logout` are
  local-only client operations over cached credentials and have no server
  route.

## Cross-Realm Collaboration Routes

These routes back the post-v0 cross-realm collaboration substrate; see
[agent-collaboration.md](agent-collaboration.md). They reuse the existing
`/v1/messages` resource and its implemented realm-local long-poll receive verb, then
add a conversation/task resource, the realm federation allow-list, and the
signed realm card. `:listen` belongs to the same-realm mailbox first; cross-realm
delivery reuses it later.

```text
POST /v1/messages:listen        # implemented realm-local metadata-only receive

GET  /v1/conversations
GET  /v1/conversations/{conversation_id}

GET    /v1/federation/peers
POST   /v1/federation/peers
DELETE /v1/federation/peers/{peer}

GET  /.well-known/witself-card.json
```

- `POST /v1/messages:listen` is the implemented realm-local long-poll receive
  verb: it blocks for 20 seconds by default, bounded to 0–20, and returns the
  oldest unacknowledged inbound **metadata** from the caller's durable mailbox.
  It is a stateless waitable query, not a drain: a dropped connection loses no
  state, and neither listen nor list marks read or ack. Sender, thread, kind,
  and limit filters travel in the request body. CLI and MCP expose the same
  operation, including in MCP read-only mode. Per-process bounded admission
  rejects excess concurrent listens with HTTP 429 and `Retry-After`; retrying
  cannot lose a durable delivery. Local and later cross-realm
  inbound use the same mailbox, but cross-realm content still carries no
  authority and resolves against standing receive policy.
- `GET /v1/conversations` and `GET /v1/conversations/{conversation_id}` expose
  the cross-realm conversation/task resource and its A2A-style state machine
  (`submitted`, `working`, `input_required`, `auth_required`, `completed`,
  `failed`, `canceled`), participants, and the per-conversation turn/cost budget
  and remaining turns. Conversation ids reuse the existing `thr_` prefix. The
  resource is read-oriented here; conversations advance by sending and listening
  over `/v1/messages`, and state transitions emit the
  `conversation.*` audit events.
- `/v1/federation/peers` is the realm's deny-by-default accepted-peer allow-list:
  which realm handles and signing keys this realm will exchange messages with.
  `GET` lists the allow-list, `POST` adds a peer, and
  `DELETE /v1/federation/peers/{peer}` removes one (revocation takes effect for
  subsequent acceptance decisions). These routes require the
  `federation:manage` operator scope; they govern *which* peers are accepted,
  while a cross-realm `POST /v1/messages` still uses `message:send` and is
  additionally gated by per-conversation consent. Peer add/remove and consent
  decisions emit the `federation.*` audit events. See
  [access-policy.md](access-policy.md) and
  [authorization-and-roles.md](authorization-and-roles.md).
- `GET /.well-known/witself-card.json` serves the realm's signed card — its
  handle, advertised agents and skills, endpoint, accepted auth, signing
  (JWKS public key), delivery modes, and expiry — under a JWS signature over the
  canonicalized card. Signing is mandatory; an unsigned or unverifiable card is
  not honored. It is intentionally **not** under `/v1`: it is the well-known
  discovery surface a peer realm reads before federating, the cross-realm
  analog of `/metrics` living outside the product API. Publishing and rotating
  the card is a `federation:manage` operation.

Cross-realm placement is separate. The home-cell resolution that tells a CLI or
peer *which* cell a realm lives on is a control-plane surface, not a per-cell
`/v1` route; see [deployment-cells.md](deployment-cells.md). Once a caller has
resolved a realm's home cell, the routes above are served by that cell exactly
as documented here.

## Self-Management And Hydration Routes

These routes back the agent self-managed memory, hydration, observational
activity, and dashboard-preference surfaces; see
[context-hydration.md](context-hydration.md). User-
authored memory mutations return the deterministic `echo` string and any
`warnings[]` (e.g. `memory_duplicate`) described in
[api-contract.md](api-contract.md); the internal activity touch returns the
projection contract documented below.

```text
GET  /v1/self                # implemented JSON digest; no formatted emit response yet
GET  /v1/self/peers
POST /v1/self/activity       # authenticated runtime-hook activity projection
GET  /v1/self/dashboard-preferences
PUT  /v1/self/dashboard-preferences
POST /v1/remember            # target; not implemented
POST /v1/sessions:start      # target; not implemented
POST /v1/sessions:end        # target; not implemented
POST /v1/memories:consolidate # superseded target; not implemented
```

- `GET /v1/self` returns the bounded self-digest (`witself self show`): primary
  facts first, then top-N salient memories, authenticated value-free
  `fact_capacity` and `memory_capacity`, memory, message, email, and avatar
  checkpoints, then a one-line index of
  kinds/tags/counts. It is cheap,
  never requires a vector profile or query vector, and is
  hard-capped (default ~8 KiB); when capped it sets `elided=true` and points to
  `:recall` rather than silently truncating. Implemented query parameters select
  what to include (`include_facts`, `include_salient`, `salient_limit`,
  `max_bytes`, `include_counts`, `include_checkpoint`,
  `include_message_checkpoint`, `include_email_checkpoint`,
  `include_avatar_checkpoint`, `include_plan_entitlements`, and
  `include_sensitive`). `include_plan_entitlements` defaults false. When true
  on a current cell, the agent-token-only response adds
  `plan_entitlements`; an older cell ignores the selector and omits the block.
  The block schema is `witself.agent-entitlements.v1`, its source is
  `cell_applied_snapshot`, and its state is `applied`, `unmanaged`, or
  `unavailable`. Applied state alone includes a bounded `enforced_plan_id`,
  the closed booleans `memory`, `facts`, `secrets`, `messaging`,
  `collaboration`, `agent_email_receive`, and `agent_email_send`, and the three
  retention-day keys `transcript_retention_days`, `message_retention_days`,
  and `agent_email_retention_days` (`null` means indefinite). It is projected
  only from the token account's already-applied cell snapshot and performs no
  control-plane, catalog, billing, provider, or caller-selected account read;
  `account` and `account_id` selectors are rejected.
  Subscription/payment/provider/pending-transition details, reasons, URLs,
  revisions, hashes, limits, admin/support state, and account or cross-agent
  usage are absent. The messaging and inbound-email booleans use the exact
  production entitlement-marker interpretation, including the missing-marker
  legacy allow for an applied pre-entitlement snapshot. Each checkpoint is
  additive and independently fails open with `unavailable:true`; none is
  source content or authority. Both capacity projections are value-free and
  additive. `fact_capacity` reports current-fact pressure without authorizing
  deletion or unrelated rewriting; `memory_capacity` lets an active client
  prefer reversible non-growing consolidation when `near_limit` is true
  without granting the backend semantic authority or waking a model. The target
  `?format=claude-md|agents-md|markdown` renderer would be the HTTP surface for
  `witself digest emit`, but neither that rendering behavior nor the command is
  implemented in the current checkout. Passing `?format=` does not currently
  produce an emit fragment.
- `GET /v1/self/peers` lists every other non-deleted agent in the authenticated
  agent's realm, with each peer's optional last-observed activity fields. Realm
  scope and self exclusion come only from the agent token; there are no realm,
  agent, availability, or status query parameters. A missing activity timestamp
  means no activity has been recorded, not that the peer is offline.
- `POST /v1/self/activity` is the agent-token-only hook ingestion route behind
  those timestamps. It accepts only bounded runtime, installation, canonical
  event, event-id, and client event-time metadata; it never accepts transcript
  content, CWDs, models, session identifiers, availability, or a public
  activity timestamp. The client time and event id order and deduplicate the
  per-agent/runtime/installation projection, while PostgreSQL stamps
  `last_activity_at` when a strictly newer event is accepted. Replaying the
  same or an older event returns the current projection without advancing that
  server-observed time. Transcript upload proceeds independently when an
  activity touch fails. Every transient or domain activity error leaves the
  local event queued so the touch can retry; only an older server's bare
  route-missing `404` is treated as permanently unsupported, allowing the event
  to be removed after its transcript upload succeeds.
- `GET`/`PUT /v1/self/dashboard-preferences` read and upsert the authenticated
  agent's own dashboard UI preferences row — the local dashboard's sole write
  surface (see
  [ADR 0004](decisions/0004-local-agent-dashboard.md)). Both routes are
  agent-token-only and own-row-only, accept no query parameters, and carry the
  strict v1 document contract:
  `{"schema":"witself.dashboard-prefs.v1","theme":<string<=64>}`, unknown keys
  refused, 4 KiB cap. The upsert is last-write-wins with no revision machinery;
  `GET` returns a `null` preferences default when no row was ever stored.
  Reads record no usage and writes emit no audit event (the value-free
  `agent_activity` precedent: a theme flip is not owner-facing).
- `POST /v1/remember` is deferred. If implemented, invoking it is an explicit
  choice of Witself: a clear name→value assertion may upsert a fact and other
  text may add Witself memory with dedup/supersede. It never bypasses validation
  or limits and composes the existing fact and memory create paths. It is not
  the natural-language provider router described in
  [Agent Memory Routing](agent-memory-routing.md).
- Target `POST /v1/sessions:start` would hydrate identity, open goals, and last
  progress in one round-trip (`witself session start`) and emit
  `session.started`; the route and command are not implemented.
- Target `POST /v1/sessions:end` would persist a progress memory (kind
  `session`), update open goals from the request body, and emit `session.ended`;
  the route and `witself session end` command are not implemented.

`witself ingest` has no dedicated route: it composes the existing
`POST /v1/facts` (kv-shaped lines → upserted facts) and `POST /v1/memories`
(prose → memories) create paths, tagging records `source=import:<file>` with
dedup/upsert, and is audited as `fact.imported` / `memory.imported`.
`witself bootstrap-instructions` is a local client operation that prints the
paste-able teaching stanza and has no server route.

## Account Routes

The `/v1/accounts` resource backs the `witself account` CLI noun: the
managed-service customer account, its human operators/admins, billing ownership,
and account closure. Account operations are operator/admin-only.

```text
POST /v1/accounts
GET  /v1/accounts/{account_id}
PATCH /v1/accounts/{account_id}
GET  /v1/accounts/{account_id}/members
POST /v1/accounts/{account_id}/members:invite
DELETE /v1/accounts/{account_id}/members/{principal}
POST /v1/accounts/{account_id}/members/{principal}:set-role
POST /v1/accounts/{account_id}:close
```

- `POST /v1/accounts` creates a managed-service customer account
  (`witself account create`); `GET`/`PATCH /v1/accounts/{account_id}` back
  `witself account show` and `witself account update`. The `invite` is optional
  only when the exact committed `CP_SIGNUP_OPEN=true` gate is active. An
  invite-less request must provide `turnstile_token` and both
  `consent_terms_version` and `consent_privacy_version`; it fails closed with a
  value-free `503` unless Turnstile and both positive daily limits are fully
  configured. Invite-carrying requests retain the established invite path.
  `turnstile_token` is an optional request-body string and is deliberately
  excluded from the durable request fingerprint. When Turnstile is enabled, a
  missing, invalid, or duplicate token returns `403` with a public
  `challenge_url`; the client completes `GET /signup/challenge` and retries the
  same provision with the resulting token. A verifier outage returns retryable
  `503`. The signup burst limiter and either enabled durable daily quota return
  `429` before invite reservation; a daily-quota denial creates no signup
  state. An ambiguous counter retry reuses its checkpointed hashed IP scope and
  any committed allowance marker even when the source network changes; an
  initialized provision resumes without repeating these controls.
  `consent_terms_version` and `consent_privacy_version` are optional for the
  established invite path and required for an invite-less open signup. They are
  request-body strings (both-or-neither; 1–64 ASCII label characters, starting
  with an alphanumeric and otherwise limited to alphanumerics, dot, underscore,
  and hyphen) recording the ratified ToS/privacy consent. Unlike
  `turnstile_token`, present consent IS included in the durable request
  fingerprint — a retry with drifted consent is refused as a different
  request — and the versions are stored on the account row at creation with
  an `account.consent.recorded` audit event. The cell's exact-provision
  response explicitly returns
  `recorded_consent_terms_version` and `recorded_consent_privacy_version` as
  strings or `null`; a consentful provision succeeds only when both echo the
  submitted labels exactly, and the control plane fails closed when either
  echo is absent or differs. A consent-less request on the established
  invite-carrying path leaves every stored and hashed byte identical to today.
- `GET /v1/accounts/{account_id}/members` lists human operators/admins
  (`witself account members`).
- `POST /v1/accounts/{account_id}/members:invite` invites a human
  operator/admin (`witself account invite`); the invite email travels in the
  request body, never the path.
- `DELETE /v1/accounts/{account_id}/members/{principal}` removes a member
  (`witself account remove`);
  `POST /v1/accounts/{account_id}/members/{principal}:set-role` changes a
  member's account-level role (`witself account set-role`).
- `POST /v1/accounts/{account_id}:close` closes the account
  (`witself account close`). It is audited; `dry_run` is not implemented. It returns
  conflict while any pending/approved enrollment or open rotation exists;
  cancellation remains available while suspended so the work can be settled
  before close. Managed cells confirm subscription cancellation before revoking
  credentials. A provider failure leaves account access and routing available
  for retry; it is never a successful close.
- `GET /v1/account/close-eligibility` is the cell's read-only, owner-authenticated
  closure preflight, including pending and suspended accounts. It checks the
  default-account and vault lifecycle fences and returns no billing secrets.
- `POST /v1/accounts/{account_id}/billing:close` is a cell-only control-plane
  callback, not a public standalone cancellation API. The Worker verifies the
  routed cell's provision credential, replaces it with private bridge proof,
  and the control plane independently checks owner eligibility at the cell.
  It freezes billing mutations, expires open checkout links, cancels managed
  subscriptions immediately, and requires provider readback before returning
  `status=billing_closed`. It bypasses purchase cohort restrictions so disabling
  purchases cannot prevent cancellation. Ordinary billing administrators cannot
  invoke account closure. See [closure rollout and
  recovery](account-closure-billing.md).

The shipped customer command is the top-level `witself export`; it streams the
authenticated account from the dedicated `GET /v1/export` route.

## Ownership Routes

Default agent token use should not require an agent ID in the route. The token
already binds the caller to one realm and one named agent. A bare
`GET /v1/memories` lists the caller's own memories; `POST /v1/memories` creates
a memory owned by the caller.

A bare `GET /v1/memories` and `GET /v1/facts` list only the caller's own
records. Operators/admins may pass `all_agents=true` on either listing route to
run a realm-wide scan across every agent's records. The `all_agents=true` query
parameter is operator/admin-only and is rejected for ordinary agent tokens; it
is the HTTP surface for the MCP `all_agents` inventory flag.

Operator/admin and policy-granted callers may use nested ownership routes when
they need to target a specific agent's resources:

```text
GET  /v1/agents/{agent_id}/memories
POST /v1/agents/{agent_id}/memories
GET  /v1/agents/{agent_id}/facts
POST /v1/agents/{agent_id}/facts
```

Group-owned (collective) identity data uses explicit group ownership routes:

```text
GET  /v1/groups/{group_id}/memories
POST /v1/groups/{group_id}/memories
GET  /v1/groups/{group_id}/facts
POST /v1/groups/{group_id}/facts
```

The implemented sealed-plane vertical is agent-owned and derives that owner
from the bearer token. The following nested group/operator secret routes are
target-only for the deferred grants/group-sharing slice:

```text
GET  /v1/agents/{agent_id}/secrets
POST /v1/agents/{agent_id}/secrets
GET  /v1/groups/{group_id}/secrets
POST /v1/groups/{group_id}/secrets
```

In the target contract, these nested routes are the HTTP surface for operator
and group targeting. The CLI `--owner-agent <agent>` flag targets
`/v1/agents/{agent_id}/secrets` (and
the agent-scoped `:reveal`/`:grant`/etc. via the bare `/v1/secrets/{secret_id}`
once the secret is resolved), and `--group <name>` targets
`/v1/groups/{group_id}/secrets` for group-owned secrets. They mirror the secret
reference forms `witself://agent/<agent>/secret/<path>/<field>` and
`witself://group/<group>/secret/<path>/<field>`; the bare
`witself://secret/<path>/<field>` resolves against the caller's own agent. Using
`--owner-agent` is an operator/admin or policy-granted action; resolving or
revealing another agent's or a group's secret requires a grant (`secret:grant`
issued via `:grant`) or a realm role, never the open cross-agent read policy.
They are not registered in schema 67. `DELETE /v1/agents/{agent_id}` also
returns conflict while that agent has pending/approved enrollment or an open
rotation, because deletion would revoke the tokens needed to settle the work.

Group membership is managed through nested member routes:

```text
GET    /v1/groups/{group_id}/members
POST   /v1/groups/{group_id}/members
DELETE /v1/groups/{group_id}/members/{principal}
```

Passing an agent ID or group ID in a route is a target, not authentication.
Authorization still comes from the bearer token: reading or writing another
agent's or group's records requires a policy that permits it (or operator
override), evaluated below the route the same way `POST /v1/policies:test`
evaluates it.

## Export And Import Routes

`GET /v1/export` is the shipped customer surface behind the account-scoped
operator credential. It spools one whole-account `self` archive, permits active,
suspended, and closed accounts, and returns `application/gzip` with
`X-Witself-Export-Format: 1` and `X-Witself-Export-Purpose: self`. Only one self
export may run per account per server process. The open-plane rows are portable
account data; sealed-plane values remain client-encrypted. The archive never
includes a plaintext secret/TOTP value, AVK, local key file, enrollment private key,
pairing/passphrase material, or recovery artifact.

There is no public `/v1/imports` resource and no customer `witself import`
command. `POST /v1/accounts/{account_id}:import-evacuation` is the distinct
provision-token-authorized operator primitive for an account move. It requires
the exact evacuation id and consumes its paired suspended/closed evacuation
archive, not the active-capable customer `purpose=self` artifact; it is not a
customer restore API. Its paired operator export route is
`POST /v1/accounts/{account_id}:export-evacuation`.

## Agent Avatar Routes

Avatar generation stays in the active AI client. These routes own the
authenticated profile, deterministic fallback, immutable versions, style-pack
selection, validation, activation policy, and retry state:

Agent proposals and repeated generation-failure reports are rejected until a
server-stamped `retry_after` is due. Operator proposals remain an explicit
recovery path. Idempotent mutation replays return the original value-free
receipt plus the resource's current projection; they do not restore an older
mutable view.

```text
GET  /v1/self/avatar
GET  /v1/self/avatar/history
GET  /v1/self/avatar/versions/{version}
GET  /v1/self/avatar/style
POST /v1/self/avatar/proposals
POST /v1/self/avatar:activate
POST /v1/self/avatar:rollback
POST /v1/self/avatar:reset
POST /v1/self/avatar:generation-failed

GET   /v1/agents/{agent}/avatar
GET   /v1/agents/{agent}/avatar/history
GET   /v1/agents/{agent}/avatar/versions/{version}
POST  /v1/agents/{agent}/avatar/proposals
POST  /v1/agents/{agent}/avatar:activate
POST  /v1/agents/{agent}/avatar:reject
POST  /v1/agents/{agent}/avatar:rollback
POST  /v1/agents/{agent}/avatar:reset
PATCH /v1/agents/{agent}/avatar-policy
PATCH /v1/agents/{agent}/avatar-quota
GET   /v1/realms/{realm}/avatar-style
POST  /v1/realms/{realm}/avatar-style/versions
```

Both history routes return newest-first, payload-free version metadata. They
accept `limit` (default 20, maximum 100) and exclusive `before_version` (zero or
omitted for newest), and return `next_before_version` only when another page
exists. Summaries never include SVG, visual specifications, descriptions, or
generation provenance. History includes `svg_sha256`,
`locked_layers_sha256`, the value-free immutable `renderer_profile`, style,
subject, parent, `lineage_generation`, proposer,
timestamps, `payload_state`, original `payload_bytes`, optional
`payload_compacted_at`, optional `payload_compaction_reason`, and the lifecycle
projection `is_active`, `is_proposed`, `was_activated`, `rollback_eligible`, and
`rejected`. `last_activated_at` and `rejected_at` are included when the
corresponding lifecycle record exists.

Use the positive-version detail routes for one exact version. A `full` version
includes its canonical SVG, description, visual specification, and generation
provenance. A `compacted` version still returns HTTP `200` with immutable
metadata, hashes, provenance, payload accounting, and compaction metadata, but
omits `svg`, `description`, and `visual_spec`; it is never rollback-eligible.
These fields let a client choose valid actions without inferring lifecycle or
payload state from version order.

`renderer_profile` is always explicit in current server responses. New
versions are `perceptual-v1`; `legacy` identifies readable, exportable history
that predates the deterministic renderer contract or was written by an older
server during rollout. Legacy is never promoted by inspecting SVG bytes, cannot
seed perceptual continuity or parent same-style self evolution, and is
rebaselined only by an operator replacement, a post-reset parentless proposal,
or a proposal under a newly selected style. A mixed-version client treats a
missing field from an older response as legacy in memory only.

Avatar profile responses include the operator-configured
`retained_payload_count_limit` and `retained_payload_byte_limit`, the current
full-row count in `retained_payload_count`, inclusive full-payload plus retained
continuity-fingerprint bytes in `retained_payload_bytes`, and
`rollback_payload_floor=2`. Defaults are `20` full payloads and `2097152` bytes.
Supported bounds are `4`–`1000` payloads and `524288`–`67108864` bytes.

The operator-only quota route accepts:

```json
{
  "retained_payload_count_limit": 20,
  "retained_payload_byte_limit": 2097152,
  "expected_profile_revision": 7
}
```

It also requires `Idempotency-Key`. Lowering a limit compacts the oldest
eligible inactive payloads in the same transaction before committing the new
limits; an exact replay does not compact again. Proposal creation performs the
same compaction check before inserting the new version. Active and proposed
versions are always protected, as are the two most recently activated distinct
inactive versions in the current lineage. Compaction considers retired
lineages first, then rejected versions, other never-activated versions, and
finally activated versions older than that rollback floor; each class is oldest
version first.

While `WITSELF_AVATAR_PAYLOAD_COMPACTION_ENABLED=false`, a proposal or quota
change that already fits succeeds normally. One that would require cleanup
returns HTTP `409` with `avatar_payload_compaction_not_active` and makes no
mutation; this phase-A conflict is retryable after compaction is activated.

If protected payloads plus an incoming proposal cannot fit after all eligible
payloads are compacted, or a lowered quota cannot be satisfied, the mutation
returns HTTP `409` with `avatar_payload_quota_exceeded`. The transaction leaves
the prior limits and payloads unchanged and creates no proposal, receipt, or
partial audit state.

Reset accepts the exact profile revision, an optional bounded `reason_code`,
and an `Idempotency-Key`. It preserves all version identity/lifecycle records
while advancing the profile to a fresh lineage and deterministic placeholder.
Self reset is
authorized only by `agent_self_managed`; other policies require the operator
route. Reset is not permanent deletion and cannot be used on an empty lineage.

Self routes derive account, realm, and agent only from the bearer token.
Operator paths remain account-scoped. Mutations require an `Idempotency-Key`
header and exact current revision; every response is `private, no-store`. See
[agent-avatars.md](agent-avatars.md) for lifecycle, payload retention, archive,
and SVG boundaries.

## Related Docs

- [api-contract.md](api-contract.md)
- [requirements.md](requirements.md)
- [context-hydration.md](context-hydration.md)
- [v0-scope.md](v0-scope.md)
- [json-contracts.md](json-contracts.md)
- [cli-command-surface.md](cli-command-surface.md)
- [mcp-tools.md](mcp-tools.md)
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
- [agent-avatars.md](agent-avatars.md)
- [deployment-cells.md](deployment-cells.md)
- [observability-and-operations.md](observability-and-operations.md)

## Evacuation archive pull

`GET /v1/archives:pull?account_id=<id>&evacuation_id=<id>` is a public
capability-only control-plane route. It passes through `PUBLIC_IP_LIMITER`
before Durable Object access, and accepts only `Authorization: Bearer cap_`
followed by 64 lowercase hexadecimal characters. The capability is single-use,
expires after 30 minutes, and is bound to the account, evacuation, target cell,
object, ETag and size. The R2 read uses `onlyIf.etagMatches`; success includes
`Content-Length`, `Content-Type: application/gzip`, `Cache-Control: no-store`,
and `X-Witself-Evacuation-ID`. Failures uniformly return no-store 404, except an
explicit IP limiter denial returns 429 with `Retry-After: 60`.

`POST /v1/accounts/{account_id}:import-evacuation` still authenticates with the
cell provision token and requires `X-Witself-Evacuation-ID`. Protocol 2 adds
`X-Witself-Archive-URL`, `X-Witself-Archive-Token`, and `X-Witself-Archive-Size`
with an empty body. The URL must use the exact HTTPS origin configured by
`WITSELF_BACKUP_VALIDATION_ARCHIVE_ORIGIN`. Invalid sources return 400
`a valid archive source is required` without network access. Valid pulls start
a JSON 200 response immediately and heartbeat with newlines every 10 seconds.
Only the final exact import acknowledgement indicates success; a value-free
error object is failure even under HTTP 200. `already_imported` and
`evacuation_completed` retain their prior meanings. Omitting the URL header
preserves the legacy request-body import contract.


Protocol 3 additionally exposes provision-token-authorized
`POST /v1/accounts/{account_id}:start-import-evacuation` with the same evacuation
and archive headers, empty body, and optional `X-Witself-Import-Wait`: canonical
decimal `0`–`300`, default `0`. Invalid wait returns 400
`a valid import wait is required`. Nonzero waits stream JSON headers immediately
and newlines every 10 seconds. The terminal object is one of:

- Exact import acknowledgement with `schema_version`, `account_id`, `status`,
  `archive_schema_version`, `evacuation_id`, `evacuation_role:"target"`,
  `already_imported`, and `evacuation_completed`.
- `{"schema_version":"witself.v0","account_id":"…","evacuation_id":"…","import_job":{"state":"running","started":true}}`.
  A lease owned by the other replica returns `started:false` without consuming
  the capability. Same-replica duplicate starts share one job.
- `{"schema_version":"witself.v0","error":"…"}` with one fixed classification:
  `archive download failed`, `account exists under a different evacuation`,
  `archive schema is newer than this cell — upgrade the cell first`,
  `invalid or corrupt archive`, or `could not import account`.

Capacity exhaustion (including pool acquisition timeout) returns 503
`import capacity exhausted` and `Retry-After: 60`, before consuming a capability.
Pre-stream receipt conflicts return 409 `account exists under a different evacuation`.

`POST /v1/accounts/{account_id}:import-evacuation-status` requires only provision
Authorization and `X-Witself-Evacuation-ID`; no body, capability or heartbeat.
Its bounded database read returns the exact receipt acknowledgement first,
otherwise `{"schema_version":"witself.v0","account_id":"…","evacuation_id":"…","import_job":{"state":"running"}}`
when either a session or transaction import lock is held, or the same shape
with `state:"absent"`. Conflicts return 409. Receipt replay on either action
sets `already_imported:true`, uses the current account status, sets
`evacuation_completed:true` only for a completed receipt with no live marker,
and **omits `archive_schema_version`**. A stale completed receipt under another
live evacuation never acknowledges success. `import_job.state:"failed"` plus
a value-free `code` is reserved for a future table-backed protocol and is not
emitted by this implementation.

The unauthenticated `/v1/version` response includes `store_schema_version`
alongside `account_evacuation_protocol:3` and `backup_validation_protocol:2`.
Hosted runtime reports the compiled store schema version; the explicitly
selected local runtime configuration reports the attached database's applied
schema version, as described under the health routes above.
An absent backup validation protocol field means protocol 1 (synchronous validation only).
The control plane rejects a newer archive schema before minting a capability
when this attestation is available.

## Tenant isolation matrix (cell API)

Every cell API route has a row in `cmd/witself-server/tenant_matrix_test.go`
(with rows split into `tenant_matrix_rows_*_test.go`). CI fails when a route
registered in `internal/server` has no matrix row. Each row says how a tenant
credential is refused on another account's objects, or why the route is exempt.

The static matrix distinguishes ordinary foreign-object refusals from the
following closed, source-cited contracts. `TestTenantMatrixCoversEveryRoute`
(T3) pins each exception and the required query/body probes. Expanding a set
requires an explicit row and guard change. Part 122a supplies these declarations
and static checks; request execution and the two runtime phases belong to 122b.

- **Curator authority (A1).** Curator probes are required only where
  `memoryCurationProfileAllows` grants that permission. Its full-only set is
  `POST /v1/memory-curation-requests`,
  `POST /v1/memory-curation-runs/{run}/cancel`, and
  `POST /v1/memory-curation-runs/{run}/rollback`
  (`internal/server/memory_curation.go:664-688`). These retain full-agent
  foreign or own coverage. A curator refusal on these routes is an additional
  permission test, not their isolation control.
- **Empty results (A2).** An `EmptyList` foreign probe cites the account-scoped
  query in `EmptyListWhy`. Phase 1 requires HTTP 200, no B leak, and equal B-id
  and never-issued-id responses after `sameRefusal` normalization. Phase 2
  requires B's own control body to contain a seeded B id or canary; status
  difference is not evidence on a list route. The set comprises
  `GET /v1/realms/{realm}/agents` (`internal/store/agent.go:193-214`),
  the `from` and `thread_id` filters on `GET /v1/messages`
  (`internal/store/message.go:1163-1184`), and the `subject` filter on
  `GET /v1/fact-occurrences` (`internal/store/fact_temporal.go:79-98`).
- **Caller namespaces (A3).** The closed set is
  `PUT /v1/fact-subjects/{subject}`
  (`internal/store/fact_subject.go:47-99`),
  `GET /v1/self/avatar/versions/{version}`
  (`internal/store/avatar_query.go:179-184,497-502`),
  `POST /v1/self/avatar:activate`
  (`internal/store/avatar_mutation.go:358-360`), and
  `POST /v1/self/avatar:rollback`
  (`internal/store/avatar_mutation.go:489-491`). Each carries an own probe,
  `CallerNamespaced`, a dedicated `Fresh` A principal, and a `NamespaceBuild`
  for the separate paired challenge. Send B's key/version and a never-issued
  key/version as A; neither response may leak a B value beyond the carried
  key, B's fingerprint must stay unchanged, and both answers must match after
  normalizing generated ids. Fresh avatar profiles have no versions: reads
  expect 404 and activation/rollback expect 409.
- **Query references (A4).** Coverage includes curator-preview
  `GET /v1/memory-curation-status?run_id=${curation_run}`
  (`internal/store/memory_curation.go:2462-2467`),
  `GET /v1/messages?from=${peer_agent}`,
  `GET /v1/messages?thread_id=${message-main-to-peer}&direction=outbox`, and
  `GET /v1/fact-occurrences?subject=${fact.subject}`. These are foreign-object
  probes even though the path itself has no id. Each empty-result filter is
  pinned under A2 with its query citation; a successful B control must expose
  the seeded B result. The thread slot carries a `thr_` thread id, and the
  explicit outbox direction matches the main-to-peer seed
  (`internal/store/message.go:1163-1184,1469`). The fact occurrence control
  seeds a date/datetime fact
  inside the requested occurrence window
  (`internal/store/fact_temporal.go:79-98`).
- **Body references (A5).** A `BodyRef` probe uses an A-owned path object from
  `f.own(key)` (template `${own.KEY}`), and exactly one B reference in the
  declared JSON path. The path uses dot-separated object keys and numeric
  array indexes. T4 proves that B's value occurs only in that field; all other
  ids, canaries and payload values come from A. The original foreign-path
  probes remain separate, so rejecting a path object cannot conceal a body
  authorization defect. Runtime B controls select the corresponding B-owned
  path and payload fixtures. Transcript reply targets outside the own
  transcript return 400 (`internal/store/transcript.go:277-289` and
  `internal/server/server.go:3980-3982,4018-4020`); that cited refusal is
  separate from the path-object 403/404 case.
- **Opaque provenance (A6).** Fact proposal, set, and candidate confirmation
  check exact `witself://transcript/<transcript>/entry/<entry>` source refs
  only within the caller's own account, realm, and agent scope. A strict
  redaction marker returns 400 `transcript entry is redacted and cannot be fact
  evidence`; unparsable, missing, and foreign refs remain opaque and accepted
  (`refuseRedactedTranscriptSourceRefTx` in `internal/store/transcript_redaction_fact.go`).
  A successful proposal's idempotent replay precedes this check. The MCP row for
  `witself.fact.propose_from_transcript` must record
  `GET /v1/transcripts/{transcript}` as its first route; isolation is checked
  by that read before candidate creation.
- **Idempotency (A7).** Every sent request receives a fresh `Idempotency-Key`
  except the four `NoIdempotencyKey` previews: `DELETE /v1/facts`,
  `DELETE /v1/facts/{fact}` (`internal/server/fact.go:413-425`), and
  `DELETE /v1/memories/{memory}` (`internal/server/memory.go:842-845`), and the
  foreign-operator `operator-preview` probe of
  `POST /v1/transcripts/{transcript}/entries:redact`
  (`internal/server/transcript_redaction.go:97-100`, preview guard). Each
  must include `dry_run=true` and a `NoIdempotencyKeyWhy` citation. Apply
  probes always receive a key.
- **Local sequences (A8).** Avatar versions, profile revisions and row
  revisions are local sequence numbers, not B values. `values()` excludes
  the `version` and other numeric shapes. Operator
  `/v1/agents/{agent}/avatar/...` routes remain foreign probes on the agent id.
- **Own controls (A9).** Ordinary own builds always use dedicated
  `sideMissing` slots that no foreign probe uses; they never build from
  `sideB`. A-own accessor slots are separately seeded in A and never enter
  B's value set. `ShowsOwn` is permitted only on GET probes and the read/list
  POST routes `memories:recall`, `messages:listen`, and `email:listen`;
  runtime checks those responses against A canaries seeded by 122b. T3
  rejects `ShowsOwn` on other POST, PUT or PATCH own probes.
- **Backup authority (A10).** `POST /v1/accounts/` includes an exemption
  probe for `/v1/accounts/${account}:export-backup`, with `Cred: credBackup`
  and the incomplete body `{`. Runtime sends A's operator and agent
  credentials and requires 401, then uses the backup credential against a
  never-issued account. T3 requires that backup probe; the handler checks
  its dedicated bearer before backup input processing
  (`internal/server/server.go:5931-5947`).
- **Credential templates (A11).** Templates never read a fixture side's
  token. They carry `${cred}`, which the runner resolves from the probe's
  `Cred`. Thus the bootstrap exemption's `bootstrap_token` receives A's
  agent credential, matching its credential declaration.
- **Mutation proof (A12).** MB5 changes the selected tenant row's class and
  its probe together: `Kind: exemption, Cred: none`. T3 must pass that
  deliberately consistent declaration while T6 fails on the real
  no-credential HTTP 401. A class/kind mismatch is not the intended MB5
  evidence.

The runtime matrix starts the production server against two seeded accounts in an
isolated PostgreSQL schema. For each active route it checks the refusal, identical
answers for real and never-issued IDs, no leaked values, and no change to the
other account's rows.
The control-plane Worker is not covered yet.

MCP tools are pinned to the first route they call, with the installed binding's
bearer token, by `cmd/witself/mcp_tool_route_matrix_test.go`; later routes carry
source citations.

Same-account agent and realm boundaries are covered by the matrix, with separate
peer and other-realm probes and source-cited exceptions for intentionally shared data.
