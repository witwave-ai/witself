# Witself JSON Contracts

> **Sealed-plane JSON amendment (accepted 2026-07-19):** schema-55 secret
> envelopes and schema-56 enrollment/rotation projections are governed by
> [the client-custodied vault plan](client-custodied-agent-vault.md) and the
> current Go transport structs. Sensitive plaintext, AVKs, enrollment private
> keys, pairing secrets, recovery passphrases/artifacts, and backend inference
> are never server response fields. The authoritative implemented shapes are in
> [Current Client-Custodied Shapes](#current-client-custodied-shapes); local
> value-returning output is separate from backend encrypted material delivery.

Status: evolving contract. This document defines JSON shared by CLI `--json`,
MCP tool results, managed API responses, self-hosted API responses, and local
development responses; implementation-backed amendments override older target
examples.

Narrative-memory amendment (accepted 2026-07-14): Memory, evidence, lineage,
capture, curation, and migration-0032 client-vector wire shapes must be derived from
[narrative-memory-and-curation.md](narrative-memory-and-curation.md). Older
shapes that ask the server to classify prose or choose semantic consolidation
are superseded.

## Goals

- Give agents deterministic output that is safe to parse.
- Keep CLI, MCP, managed API, self-hosted API, and local development responses
  aligned.
- Make cross-agent and destructive identity mutations explicit and easy to
  audit.
- Keep open-plane identity data readable by default while redacting `sensitive`
  facts and `sensitive`-flagged memory content in list/scan responses.
- Make sealed-plane (secret / TOTP) reveal responses explicit and easy to audit,
  and keep sealed material redacted everywhere else.
- Prevent memory content, fact values, message bodies/payloads, embedding
  vectors, secret values, TOTP seeds, TOTP codes, and raw tokens from appearing
  in errors, logs, or audit records.
- Keep managed-service and self-hosted responses aligned while leaving room for
  a local mock/development backend.

Witself spans two planes. The **open plane** (memories + facts) protects the
*integrity and authenticity* of identity data: there is no reveal ceremony, an
authorized read of a single record returns its value directly, and the only
`sensitive` facts and value-bearing fields of `sensitive` memories are redacted
in ordinary list/scan/recall output as a PII/display posture, not an encryption
boundary. Installed owner-authenticated hydration and MCP recall explicitly opt
in while retaining the marker.
Memory redaction includes content/hash, tags, links, reasons, occurrence bounds,
client provenance, and evidence. The **sealed plane** (secrets + TOTP) protects
the *confidentiality* of secret material: active clients encrypt values under a
client-custodied agent vault key, the backend returns only encrypted one-field
material, and local clients perform deliberate reveal or TOTP generation.
Inventory is redacted by default. Sealed material is never embedded, recalled,
included in the self-digest, or plaintext-exported. These custody rules apply
to both implemented and target examples below.

Once implementation starts, exact JSON Schemas should be generated from the Go
contract structs used by the shared core. This keeps CLI, MCP, managed API,
self-hosted API, and local development contracts aligned without
hand-maintaining parallel schema definitions.

## Response Envelope

All `--json` responses should use a stable envelope.

Successful response:

```json
{
  "schema_version": "witself.v0",
  "ok": true,
  "data": {},
  "warnings": []
}
```

Error response:

```json
{
  "schema_version": "witself.v0",
  "ok": false,
  "error": {
    "code": "access_denied",
    "message": "access denied",
    "retryable": false,
    "details": {}
  }
}
```

The HTTP status responses use the wrappers defined by their sections below.
`witself fact status --json` and `witself memory status --json` print the inner
capacity object directly. MCP and self digest carry those objects under
`fact_capacity` and `memory_capacity`; curation preflight also carries
`memory_capacity`.

Rules:

- `schema_version` is required and is always `witself.v0` in v0.
- `ok` is required.
- Successful responses use `data`.
- Failed responses use `error`.
- `warnings` is optional, but should be an array when present. Recall responses
  use `warnings` to surface degraded semantic recall (see
  [Recall Result](#recall-result)). Write paths use `warnings` to surface
  dedup/supersede outcomes with the `memory_duplicate` and `memory_merged` codes
  (see [Mutation Result](#mutation-result) and [Remember Result](#remember-result)).
- `retryable` indicates whether retrying the identical request may later
  succeed. Transient codes (`backend_unavailable`, `rate_limited`) are
  `retryable: true`; hard conditions (`limit_exceeded`, `access_denied`,
  `stored_fact_limit_reached`, `stored_memory_limit_reached`,
  `stored_secret_limit_reached`, `auth_failed`, `not_found`, `conflict`,
  `unsupported_operation`) are `retryable: false`.
- `rate_limited` responses should include `details.retry_after` in seconds when
  a wait is known; the HTTP API should also send a `Retry-After` header.
- Memory content, fact values, message bodies/payloads, embedding vectors, raw
  tokens, secret values, TOTP seeds, TOTP codes, and wrapped key material must
  never appear in `error.message` or `error.details`.

The implemented message-write HTTP boundary retains the repository's flat
machine-error compatibility shape. Clients accept this form and may also parse
the canonical nested error envelope:

```json
{
  "schema_version": "witself.v0",
  "code": "rate_limited",
  "error": "message rate limit reached",
  "retryable": true,
  "retry_after": 2,
  "details": {
    "limit_dimension": "message_delivered",
    "limit_key": "message_delivered_per_recipient_minute",
    "scope": "recipient",
    "limit": 60,
    "used": 60,
    "attempted": 1,
    "window_seconds": 60,
    "retry_after": 2
  }
}
```

This response is HTTP 429 with the same whole-second value in `Retry-After`.
`limit_dimension` is one of `message_sent` or `message_delivered`; `scope` is
one of `agent`, `realm`, or `recipient`; and `limit_key` is the matching
`*_per_*_minute` account-policy key. These fields describe a shared rolling
one-minute budget, not a wall-clock minute bucket. They are value-free: no
account, realm, agent, recipient, request, or message identifier or content is
permitted.

When the effective rate limit is zero or one attempted debit is larger than
the bucket capacity, the unchanged request can never succeed. Message-write
routes return HTTP 403 with `code: "limit_exceeded"`, `retryable: false`, the
same value-free dimension/key/scope/limit/used/attempted/window details, and no
`Retry-After` header or `retry_after` field at either envelope level:

```json
{
  "schema_version": "witself.v0",
  "code": "limit_exceeded",
  "error": "message rate limit reached",
  "retryable": false,
  "details": {
    "limit_dimension": "message_sent",
    "limit_key": "message_sent_per_agent_minute",
    "scope": "agent",
    "limit": 0,
    "used": 0,
    "attempted": 1,
    "window_seconds": 60
  }
}
```

## Error Codes

JSON error codes should align with CLI exit-code categories.

| Code | CLI Exit | Meaning |
|---|---:|---|
| `internal_error` | 1 | Unexpected internal error. |
| `usage_error` | 2 | Invalid command, flag, input, or request shape. |
| `access_denied` | 3 | Authenticated principal lacks permission, or no policy allows the cross-agent access. |
| `auth_failed` | 4 | Authentication or local unlock failed. |
| `not_found` | 5 | Memory, fact, policy, group, message, secret, field, grant, agent, realm, token, or event not found. |
| `conflict` | 6 | Already exists, stale version, fact name/primary collision, or other conflict. |
| `backend_unavailable` | 7 | Backend or network unavailable. |
| `rate_limited` | 7 | Transient service-protection or throttle limit; `retryable: true`, honor `retry_after`. |
| `limit_exceeded` | 7 | Plan, quota, or hard usage cap; `retryable: false`. |
| `stored_fact_limit_reached` | 1 | Current open-plane refusal when a write would create or recreate another current fact above the authenticated owner agent's cap; HTTP 403, `retryable: false`, with a value-free `limit` object. |
| `stored_memory_limit_reached` | 1 | Current open-plane refusal when a write would exceed the authenticated owner agent's active-memory cap; HTTP 403, `retryable: false`, with a value-free `limit` object. |
| `stored_secret_limit_reached` | 1 | Current sealed-plane create refusal at the authenticated owner agent's retained cap; HTTP 403, `retryable: false`, with a value-free `limit` object. |
| `store_integrity` | 8 | Local store integrity or corruption failure. |
| `unsupported_operation` | 9 | Current backend does not support the operation. |

CLI exit `7` collapses three distinct conditions (`backend_unavailable`,
`rate_limited`, `limit_exceeded`). Scripts that branch on retry behavior must
read `error.code` and `retryable` from `--json` output, not the exit code alone.

Cross-agent denials use `access_denied` and should include the deciding context
when practical, so callers can reconcile a result against `policy test` (see
[Policy](#policy)):

```json
{
  "code": "access_denied",
  "message": "no policy allows read on agent archivist",
  "retryable": false,
  "details": {
    "permission": "read",
    "scope": "memory",
    "target": {
      "kind": "agent",
      "agent_id": "agent_456",
      "agent_name": "archivist"
    },
    "decision": "deny",
    "policy_id": null
  }
}
```

`unsupported_operation` errors should include capability context when practical:

```json
{
  "code": "unsupported_operation",
  "message": "billing is not supported by this backend",
  "retryable": false,
  "details": {
    "feature": "billing",
    "backend_kind": "self-hosted",
    "reason": "not_configured"
  }
}
```

## Common Types

Identifiers:

- IDs are strings with stable prefixes: `realm_`, `agent_`, `opr_`, `mem_`,
  `fact_`, `grp_`, `pol_`, `msg_`, `tok_`, `aud_`, and the sealed-plane prefixes
  `acct_`, `loc_`, `avk_`, `enr_`, `vkr_`, `sec_`, `fld_`, `dek_`, `usg_`, and
  `idem_`. Older target-only contracts also reserve `grt_`, `totp_`, `kek_`,
  and `att_`.
- Names are user-visible strings.
- Local-file mode may generate stable local IDs, but callers should not parse ID
  internals.

Time:

- Timestamps should be RFC3339 UTC strings.
- Durations accepted from CLI flags may use Go-style strings such as `15m`, but
  JSON responses should include explicit timestamps or integer seconds.

Pagination:

```json
{
  "items": [],
  "next_cursor": null
}
```

Resource owner:

```json
{
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  }
}
```

Group-owned resources use:

```json
{
  "owner": {
    "kind": "group",
    "group_id": "grp_123",
    "group_name": "shared-context"
  }
}
```

Resource-targeting inputs should use `owner_kind` when a caller can explicitly
target more than the current agent:

- `current`: the token-bound agent (the default).
- `agent`: a specific owning agent; requires `owner_agent` and is policy-gated.
- `group`: a group-owned scope; requires `owner_group`.

CLI maps this to the default target, `--owner-agent`, and `--owner-group`.

Identity reference:

```json
{
  "reference": "witself://agent/archivist/fact/email",
  "scheme": "witself",
  "kind": "fact",
  "owner_kind": "agent",
  "owner": "archivist",
  "leaf": "email",
  "valid": true
}
```

`witself://` references let memories, facts, messages, scripts, config files,
and MCP tools point at identity data without copying it. Reference shapes and
resolution rules are defined in
[Reference Parse and Resolve](#reference-parse-and-resolve).

## Principal Shape

Used by `whoami`, MCP session metadata, and audit records.

```json
{
  "principal": {
    "kind": "agent",
    "id": "agent_123",
    "name": "browser-agent",
    "realm_id": "realm_123",
    "realm_name": "default",
    "scopes": ["memory:create", "memory:read", "fact:read", "message:send"]
  }
}
```

Principal `kind` values:

- `agent`
- `operator`
- `admin`
- `service`

## Token Metadata

Used by token list/show responses. Raw token values are not included.

```json
{
  "id": "tok_123",
  "name": "browser-agent default",
  "principal_kind": "agent",
  "realm_id": "realm_123",
  "realm_name": "prod",
  "agent_id": "agent_123",
  "agent_name": "browser-agent",
  "scopes": ["memory:create", "memory:read", "fact:read", "message:send"],
  "created_at": "2026-06-26T18:00:00Z",
  "last_used_at": "2026-06-26T18:10:00Z",
  "expires_at": null,
  "revoked_at": null,
  "disabled_reason": null
}
```

Token create and rotate responses may include a raw token exactly once:

```json
{
  "token": "ws_at_example",
  "token_file": "./tokens/browser-agent.token",
  "metadata": {
    "id": "tok_123",
    "name": "browser-agent default",
    "principal_kind": "agent",
    "realm_id": "realm_123",
    "agent_id": "agent_123",
    "agent_name": "browser-agent",
    "expires_at": null
  }
}
```

Rules:

- Token files contain plain token text in v0.
- `expires_at: null` means no explicit expiration; v0 agent tokens do not expire
  automatically.
- Raw token values appear only in explicit token create or rotate results.
- Setup JSON should prefer `token_file` and avoid embedding raw token values.

The token lifecycle is tracked in [token-lifecycle.md](token-lifecycle.md).

## Capability Result

Used by `witself capabilities` and `/v1/capabilities`.

The HTTP `GET /v1/capabilities` response is **bare/flat**: a top-level
`schema_version` sits alongside `backend`, `principal`, `features`, and `limits`,
not the `ok`/`data` envelope. (Over CLI `--json` the same object is carried as the
`data` payload of the standard envelope.)

The `crypto_payments` member retained in this target example is roadmap-only;
no current server or CLI implements that rail.

```json
{
  "schema_version": "witself.v0",
  "backend": {
    "kind": "self-hosted",
    "version": "v0.1.0",
    "api_version": "v1",
    "endpoint": "https://witself.internal.example.com"
  },
  "account": {
    "id": "acc_123"
  },
  "principal": null,
  "features": {
    "memories": {
      "supported": true
    },
    "facts": {
      "supported": true
    },
    "memory_recall": { "supported": true },
    "memory_supersede": { "supported": true },
    "memory_permanent_delete": { "supported": true },
    "transcripts": { "supported": true },
    "transcript_redaction": { "supported": true },
    "memory_vector_profiles": { "supported": true },
    "client_vector_recall": { "supported": true },
    "semantic_recall": { "supported": true },
    "automatic_capture": {
      "supported": false,
      "reason": "not_implemented"
    },
    "opportunistic_curation": { "supported": true },
    "scheduled_curation": {
      "supported": false,
      "reason": "not_implemented"
    },
    "policies": {
      "supported": false,
      "reason": "not_implemented"
    },
    "groups": {
      "supported": false,
      "reason": "not_implemented"
    },
    "messaging": {
      "supported": true
    },
    "audit": {
      "supported": true
    },
    "field_level_encryption": {
      "supported": false,
      "reason": "not_enabled"
    },
    "secrets": {
      "supported": true
    },
    "totp": {
      "supported": true
    },
    "billing": {
      "supported": false,
      "reason": "not_configured"
    },
    "payments": {
      "supported": false,
      "reason": "not_configured"
    },
    "crypto_payments": {
      "supported": false,
      "reason": "not_implemented"
    },
    "support": {
      "supported": false,
      "reason": "managed_only"
    },
    "cross_realm_collaboration": {
      "supported": true
    },
    "federation": {
      "supported": true
    },
    "agent_card": {
      "supported": true
    },
    "multi_cell": {
      "supported": true
    }
  },
  "limits": {
    "active_agent": {
      "max": 30,
      "used": 12
    },
    "stored_memory": {
      "max": 100000,
      "used": 4821
    },
    "memory_recall": {
      "unit": "minute",
      "included": 1000,
      "used": 18,
      "soft_limit": 800,
      "hard_limit": 1000,
      "overage_behavior": "throttle"
    },
    "stored_secret": {
      "max": 10000,
      "used": 482
    },
    "secret_read": {
      "unit": "minute",
      "included": 1000,
      "used": 18,
      "soft_limit": 800,
      "hard_limit": 1000,
      "overage_behavior": "throttle"
    }
  }
}
```

Rules:

- `/v1/capabilities` is public and value-free. It always reports
  `principal: null`, even if a caller sends an Authorization header; clients
  must use `GET /v1/whoami` to authenticate and bind an operator token to an
  account. Managed deployments omit the top-level deployment `account` block.
- `backend.kind` values are `managed`, `self-hosted`, and `local`. `backend.kind`
  is a configured value, not inferred: it comes from `WITSELF_BACKEND_KIND` and
  defaults to `self-hosted`; `managed` is set only by Witself's managed
  deployment, and `local` is reported by the CLI's local adapter and is never the
  server. `kind` is advisory — clients should branch on specific feature flags,
  and each feature is independently gated so a mislabeled kind unlocks nothing.
- `memory_recall` reports the universal model-free lexical service.
  `memory_vector_profiles`, `client_vector_recall`, and `semantic_recall`
  report the implemented optional client-vector/hybrid surface. No capability
  field names an active backend embedding provider because none exists; profile
  identity is caller-authored data returned only from the profile surface.
- `facts` reports the registered fact service (set, get, list, propose, confirm,
  history, and permanent deletion). Route-backed family flags reflect the
  enabled routes; they do not grant account or agent authorization. Individual
  operations still enforce their own policy and entitlement gates.
- `transcript_redaction` independently reports the owner-operator redaction
  route; support does not authorize agent tokens or non-owner operators.
- `field_level_encryption` reflects optional encryption of `sensitive` fact
  values; it is a capability, not the default (see [storage.md](storage.md)).
- `secrets` and `totp` advertise the **sealed plane** (secrets, TOTP). It is a
  defined v0 slice that may be staged after the open-plane core; an
  open-plane-only deployment reports `supported: false` with a stable `reason`
  (see [v0-scope.md](v0-scope.md)).
- The active client is the only agent-vault decrypt owner. The backend has no
  plaintext custody mode or vault KMS capability; it returns authorized
  ciphertext packages for local use with the client's AVK.
- Capability responses never include secret values, TOTP seeds, TOTP codes,
  passphrases, private keys, key material, or wrapped key blobs. The sealed plane
  is never embedded, recalled, in the self-digest, or plaintext-exported.
- `limits` keys use the canonical metered-dimension names from
  [billing-and-limits.md](billing-and-limits.md) (e.g. `active_agent`,
  `stored_memory`, `memory_recall`), so they join directly to
  `/v1/billing/usage` items and the `limit_dimension` metric label.
- `cross_realm_collaboration`, `federation`, `agent_card`, and `multi_cell`
  advertise the cross-realm and multi-cloud capabilities:
  `cross_realm_collaboration` (conversations and cross-realm messaging via the
  relay), `federation` (the realm's accepted-peer allow-list / trust registry),
  `agent_card` (a signed [realm card](#realm-card) is published and served at
  `/.well-known/witself-card.json`), and `multi_cell` (managed placement and
  tenant migration across cells). The collaboration substrate is specified in
  [agent-collaboration.md](agent-collaboration.md) and the cell model in
  [deployment-cells.md](deployment-cells.md). A deployment that does not offer
  one of these reports `supported: false` with a stable `reason`.
- `features` values must include at least `supported`.
- Unsupported features should include a stable `reason` when known. Unbuilt or
  unwired subsystems report `{"supported": false, "reason": "not_implemented"}`;
  implemented, registered families such as facts report `supported: true`.
- Capability responses must not include memory content, fact values, message
  bodies/payloads, embedding vectors, raw tokens, provider secrets, payment
  credentials, wallet credentials, or private infrastructure credentials.
- Clients should use capability data to present clear unsupported-operation
  errors instead of probing routes blindly.

## Usage Report

`GET /v1/usage` and `witself usage --json` return the authenticated agent's
product usage. The HTTP response wraps the report in `usage`:

```json
{
  "schema_version": "witself.v0",
  "usage": {
    "account_id": "acc_123",
    "realm_id": "rlm_123",
    "agent_id": "agent_123",
    "since": "2026-07-01T00:00:00Z",
    "until": "2026-07-02T00:00:00Z",
    "bucket": "day",
    "points": [{
      "dimension": "transcript_created", "unit": "transcript",
      "bucket_start": "2026-07-01T00:00:00Z",
      "quantity": 1, "event_count": 1
    }],
    "totals": [{
      "dimension": "transcript_created", "unit": "transcript",
      "quantity": 1, "event_count": 1
    }],
    "truncated": false
  }
}
```

`since` and `until` accept RFC3339 timestamps. `group_by` accepts `hour` or
`day` (default); the default window is 30 days. `since` is rounded down to its
UTC bucket before validating the window. The upper bound is exclusive. Hourly
reports allow at most 90 days; daily reports allow 1,830 days. Invalid windows
and unknown dimensions return HTTP 400.

Repeated `dimension` query parameters select this closed vocabulary:

| Family | Accepted dimensions |
|---|---|
| Transcripts | `transcript_created`, `transcript_entry_write`, `transcript_entry_read`, `transcript_storage_byte` |
| Messaging | `message_sent`, `message_delivered` |
| Facts | `fact_returned` |
| Secrets | `stored_secret`, `secret_read`, `encrypted_storage_byte`, `totp_code`, `runtime_injection` |
| Email | `email_received`, `email_sent`, `email_address`, `email_storage_byte` |
| Core operations | `operation_read`, `operation_write`, `operation_read_record`, `operation_write_record` |
| Memory changes | `memory_created`, `memory_revised`, `memory_archived`, `memory_restored`, `memory_deleted` |
| Activity coverage | `activity_tracking_started` |

Unfiltered usage queries retain the original transcript, messaging, fact,
secret, and email dimensions. Select the new dimensions explicitly, or use
the dedicated activity report below, which also supplies recording coverage.

Vocabulary membership does not imply that a dimension currently emits events.
Unknown dimensions are rejected on new event input and usage queries and
excluded from report reads of existing legacy rows. Archive import preserves
any historical dimension matching `^[a-z][a-z0-9_]{0,63}$`, including dimensions
outside this vocabulary; later exports retain those rows unchanged.

`points` contains at most 10,000 rows ordered by `bucket_start`, `dimension`,
and `unit`. `totals` groups only those returned points by dimension and unit,
so it also contains at most 10,000 rows. The always-present boolean `truncated`
is true if more points matched than could be returned. Partial results require
`allow_truncation=1` (CLI `--allow-truncation`); otherwise an oversized query
returns HTTP 422 with flat `code: usage_query_too_large`, `error` containing the
cap and remedies, and `max_rows: 10000`, without `usage`. The matched row count
is omitted because the query reads only cap+1 rows. When `truncated` is true,
totals are partial and the CLI warns on stderr, including in JSON mode. Narrow
`--since`/`--until`, use a coarser `--group-by`, or explicitly accept partial
totals. The route has no cursor pagination. Optional `realm_name` and
`agent_name` provide display names; neither changes the token-derived scope.

## Agent Activity Report

`GET /v1/activity` returns the authenticated agent's value-free report inside
`activity`; `witself usage --activity --json` prints the report itself:

```json
{
  "activity": {
    "schema": "witself.agent-activity.v1",
    "catalog": "core-records.v1",
    "account_id": "acc_123",
    "realm_id": "rlm_123",
    "agent_id": "agent_123",
    "since": "2026-09-21T00:00:00Z",
    "until": "2026-09-22T00:00:00Z",
    "bucket": "hour",
    "tracking_since": null,
    "points": [],
    "totals": [],
    "truncated": false
  }
}
```

The query accepts only `since`, `until`, and `group_by=hour`. Buckets are
selected by start time: `since` is rounded down to a UTC hour, and each
`bucket_start` must be before `until`. A nonaligned `until` includes that
hour's current rollup, not an individual event-time cutoff. The default covers
24 buckets including the current partial hour, and the maximum window is
31 days. Reports never silently truncate. Points and totals use the same
fields as usage reports, with this closed dimension/unit mapping:

| Dimensions | Unit |
|---|---|
| `operation_read`, `operation_write` | `operation` |
| `operation_read_record`, `operation_write_record` | `record` |
| `memory_created`, `memory_revised`, `memory_archived`, `memory_restored`, `memory_deleted` | `change` |

Operation and change quantities equal their event counts. Record quantities
can exceed event counts because one operation can return or affect multiple
records. Zero-record operations omit the companion record event. Totals sum
the returned hourly points separately for each dimension and unit.

`tracking_since` is the immutable first-recording timestamp, even when it
falls outside the selected window. Null means no recording has started and
requires empty arrays. The marker itself (`activity_tracking_started`, unit
`activation`) is excluded from this report. Earlier history is unknown, the
activation hour may be partial, and the marker does not certify complete
coverage from older clients or replicas. These are cooperative, nonbilling
metrics; the [activity guide](agent-activity.md) defines the bounded catalog,
exact-retry behavior, passive exclusions, and memory lifecycle mapping.

## Memory Summary

Used by `memory list` and operator realm scans. Identity metadata is shown by
default; only `sensitive`-flagged content is withheld here.

```json
{
  "id": "mem_123",
  "kind": "episodic",
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "preview": "Visited the staging console and noted the slow recall path...",
  "tags": ["staging", "performance"],
  "source": "self",
  "salience": 0.8,
  "link_count": 2,
  "sensitive": false,
  "version": 3,
  "archived": false,
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:05:00Z",
  "last_accessed_at": "2026-06-26T18:10:00Z"
}
```

Rules:

- `preview` is a short, truncated excerpt of `content` for ordinary
  (non-sensitive) memories.
- When `sensitive` is `true`, `preview` is omitted or set to `null` and the
  summary sets `redacted: true`. Full content is available only through an
  authorized `memory read` of that single record.
- `archived: true` marks a memory that has been forgotten (soft-deleted /
  tombstoned) and is restorable within the retention window.
- `kind` is a convention-driven label (for example `episodic`, `semantic`,
  `profile`, `note`); unknown kinds are allowed.
- `source` records authorship/provenance. Values are `self` (the owning agent
  authored it), `agent:<name>` (a cross-agent contribution), `operator`, and
  `import:<file>` (ingested from a CLAUDE.md/AGENTS.md/GEMINI.md file). The
  self-digest and `memory consolidate` use `source` to prioritize and to avoid
  silently overwriting human- or import-authored records.

The memory model and lifecycle are tracked in
[memory-model.md](memory-model.md).

## Memory Detail

Used by `memory read`/`memory show`. An authorized read returns full content
directly, including content of `sensitive` memories.

```json
{
  "id": "mem_123",
  "kind": "episodic",
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "realm_id": "realm_123",
  "content": "Visited the staging console and noted the slow recall path on cold start.",
  "content_encoding": "plain",
  "tags": ["staging", "performance"],
  "source": "self",
  "salience": 0.8,
  "links": [
    "witself://memory/mem_777",
    "witself://fact/home-region"
  ],
  "sensitive": false,
  "version": 3,
  "archived": false,
  "history": [
    {
      "version": 1,
      "action": "added",
      "actor": {
        "kind": "agent",
        "id": "agent_123",
        "name": "browser-agent"
      },
      "changed_fields": ["content", "kind", "tags"],
      "timestamp": "2026-06-26T18:00:00Z"
    },
    {
      "version": 3,
      "action": "adjusted",
      "actor": {
        "kind": "agent",
        "id": "agent_123",
        "name": "browser-agent"
      },
      "changed_fields": ["content", "salience"],
      "timestamp": "2026-06-26T18:05:00Z"
    }
  ],
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:05:00Z",
  "last_accessed_at": "2026-06-26T18:10:00Z"
}
```

Rules:

- `content` is returned in clear for an authorized read, including for
  `sensitive` memories. There is no reveal ceremony.
- `content_encoding` is always present on current-memory and immutable-version
  outputs. It defaults to `plain`; binary-safe content uses canonical
  `content_encoding: "base64"`. Capture and supersede replacements accept
  `content_encoding`, while adjustment uses `set_content_encoding`.
- The immutable version created by atomic supersede carries
  `supersession_set_id`, `supersession_set_revision`,
  `supersession_replacement_count`, and
  `supersession_replacement_digest`. Current-memory and history records
  separately expose `active_supersession_set_id` and
  `active_supersession_set_revision`, derived from the currently unreverted
  relation set for that stable memory. Reactivation clears the active fields but
  does not alter the immutable receipt fields. All six fields are value-free and
  remain present in otherwise redacted broad responses when applicable.
- `links` are `witself://` references resolvable through authorized commands or
  MCP tools (see [Reference Parse and Resolve](#reference-parse-and-resolve)).
- `history` lists versioned edits in ascending version order. History entries
  carry `changed_fields` and the acting principal, never the prior values
  themselves beyond what `content` already exposes. History is included in
  identity export and inherits the memory's `sensitive` posture.
- A cross-agent read requires a policy granting `read` on the target and is
  metered as a cross-agent access (see [Policy](#policy)).
- Reading updates `last_accessed_at`.

## Recall Result

Used by `memory recall` and `/v1/memories:recall`. Returns ranked hits with
per-hit scores. Lexical/structured retrieval is the default; an explicit
client-supplied profile plus query vector enables bounded hybrid retrieval.

```json
{
  "schema_version": "witself.v0",
  "hits": [
    {
      "memory": {
        "id": "mem_123",
        "version": 2,
        "kind": "episodic",
        "content": "Visited the staging console and noted the slow recall path...",
        "tags": ["staging", "performance"],
        "origin": "self",
        "salience": 0.8,
        "sensitive": false
      },
      "score": {
        "similarity": 0.88,
        "vector_used": true,
        "lexical": 0.42,
        "recency": 0.73,
        "salience": 0.8,
        "total": 0.78
      }
    }
  ],
  "retrieval_mode": "hybrid",
  "vector_coverage": 1.0,
  "vector_profile_id": "mvp_abcdefghijklmnop",
  "vector_candidates": 1,
  "vector_matches": 1,
  "candidate_limit": 256,
  "degraded": false
}
```

Rules:

- Each hit embeds the authorized memory under `memory` and a `score` with
  `similarity`, `vector_used`, `lexical`, `salience`, `recency`, and `total`.
  Hits are ordered by descending total, then stable recency/id tie-breakers.
- `retrieval_mode` is `lexical` when no vector contract is requested or no
  compatible rows are usable, and `hybrid` when compatible rows participate.
  Missing coverage is data coverage, never backend-provider health.
- The optional recall request body input `query_fallback` accepts an absent or
  empty value for strict matching, or `any_terms` to opt in to a lexical retry.
  Other values return HTTP 400. Clients that omit the input get strict matching;
  the CLI and MCP recall handler send `any_terms` automatically. Older servers
  ignore this body input and continue strict matching. When `vector_profile_id`
  is set, the opt-in is ignored and hybrid recall never uses the retry.
- `query_fallback` is omitted for strict and hybrid recall. It is `any_terms`
  whenever an opted-in eligible first-page lexical query returned no strict hits
  and retried with any-word matching, even when that retry found no hits. Every
  later page of that traversal retains the field. Fallback cursors use version
  3, require the opt-in, and bind the original query and filters; strict cursors
  remain version 2.
- Hybrid recall reports `vector_profile_id`, candidates, matches, coverage,
  candidate limit/truncation, `degraded`, and `degraded_reason`. Stable reasons
  include `no_compatible_vectors`, `partial_vector_coverage`, and
  `candidate_budget_exceeded`. When the 256-candidate universe is truncated,
  cursors remain inside that pinned universe and the truncation stays visible.
- Omitting vector fields preserves the full lexical contract. Supplying vectors
  requires both `vector_profile_id` and a finite `query_vector` matching the
  immutable profile; the server never generates either vector.
- Sensitive hits follow the [Memory Summary](#memory-summary) redaction posture
  unless the authorized caller sets `include_sensitive=true`: redacted hits omit
  `preview` and set `redacted:true`, while opted-in hits retain
  `sensitive:true` and return content. Installed MCP recall opts in by default;
  ordinary HTTP/CLI callers do not.
- Recall over another agent's or a group's memories requires a policy granting
  `read` on the target and is metered as a cross-agent access (see
  [Policy](#policy)).

## Memory Vector Profile And Receipt

Migration `0032` profile responses contain `id`, caller-declared `provider`,
`model`, `recipe`, `recipe_version`, `dimensions`, `distance_metric`,
`normalization`, canonical `contract_hash`, and `created_at`. These fields are a
portable client recipe, not backend configuration. Profile lists wrap them as
`{"schema_version":"witself.v0","items":[...]}`.

A vector write returns only `profile_id`, `memory_id`, `memory_version`,
`content_hash`, `vector_hash`, `dimensions`, `created_at`, and optional
`replayed`; raw components are never returned. The canonical array is stored as
JSONB and exported/imported with its profile, but remains excluded from ordinary
memory responses, logs, audits, errors, metrics labels, and support bundles.

## Remember Result

Target response for the deferred explicit Witself `remember` command and
`/v1/remember` route. Because invoking that surface selects Witself, it may
route to either a fact upsert or a Witself memory add and returns which happened.
It is not the natural-language cross-provider router; see
[Agent Memory Routing](agent-memory-routing.md).

```json
{
  "kind": "fact",
  "id": "fact_123",
  "echo": "Remembered fact display-name=Atlas",
  "duplicate_of": null
}
```

When the capture routes to a memory that matched a near-duplicate:

```json
{
  "kind": "memory",
  "id": "mem_120",
  "echo": "Merged into mem_120 (duplicate)",
  "duplicate_of": "mem_120"
}
```

Rules:

- `kind` is `fact` (the text was a name→value assertion, upserted idempotently by
  name) or `memory` (anything else, added verbatim with dedup/supersede).
- `id` is the created or updated resource. `remember` never bypasses validation,
  limits, or the `source` provenance contract; agent-authored captures are
  `source: "self"`.
- On a dedup hit, `duplicate_of` is the surviving `mem_` id and the envelope
  carries a `memory_duplicate`/`memory_merged` warning, mirroring the
  [Mutation Result](#mutation-result) write contract. When no duplicate was
  found, `duplicate_of` is `null`.
- `remember` does not emit its own audit event; it routes to the existing
  `memory.added`, `fact.created`, or `fact.updated` events.

## Current Fact Capacity

`GET /v1/facts:status`, `witself fact status`, the `witself.fact.status` MCP
tool, and the self digest share one value-free capacity object:

```json
{
  "schema_version": "witself.v0",
  "fact_capacity": {
    "used": 900,
    "max": 1000,
    "remaining": 100,
    "unlimited": false,
    "near_limit": true,
    "at_limit": false,
    "over_limit": false
  }
}
```

Rules:

- `used` counts the token-bound owner agent's resolved, non-deleted current
  facts across all subjects. Assertions, candidates, aliases, evidence,
  history, usage events, tombstones, and deleted facts do not consume another
  slot.
- A missing effective `stored_fact` maximum is `unlimited:true`, with `max` and
  `remaining` null and all pressure flags false. In the additive self-digest
  projection, `unavailable:true` is a failed-open read, never unlimited.
- For a finite maximum, `remaining` is clamped at zero; `near_limit` begins at
  `ceil(max * 0.90)`, `at_limit` means equality, and `over_limit` means usage
  is above the maximum.
- At or above the cap, reads, history, export, deletion, and an update to an
  already-current fact remain available. Creating or recreating a current fact,
  including candidate confirmation into a new subject/predicate address, is
  refused.
- The Phase B catalog supplies `stored_fact` maxima of Personal `1,000`,
  Professional `10,000`, Team `50,000`, and Enterprise `250,000`. Operators
  promote those defaults or finite overrides only after migration 0078 has
  reconciled every target cell and all pre-Phase-A writers are gone. The
  Founder's explicit-unlimited override keeps `stored_fact` omitted from its
  effective cell snapshot.

A refused count-growing write uses the same fields under `limit`:

```json
{
  "schema_version": "witself.v0",
  "code": "stored_fact_limit_reached",
  "error": "Current fact capacity has been reached; existing facts remain available and updates to existing facts are still allowed.",
  "retryable": false,
  "limit": {
    "used": 1000,
    "max": 1000,
    "remaining": 0,
    "unlimited": false,
    "near_limit": true,
    "at_limit": true,
    "over_limit": false
  }
}
```

Exact idempotent replay is resolved before the gate. The refusal is
non-retryable for the same count-growing intent and never authorizes deletion
or unrelated fact rewriting to make room.

## Active Memory Capacity

`GET /v1/memories:status`, `witself memory status`, the
`witself.memory.status` MCP tool, the self digest, and curation preflight share
one value-free capacity object:

```json
{
  "schema_version": "witself.v0",
  "memory_capacity": {
    "used": 900,
    "max": 1000,
    "remaining": 100,
    "unlimited": false,
    "near_limit": true,
    "at_limit": false,
    "over_limit": false
  }
}
```

Rules:

- `used` counts only the token-bound owner agent's current active memory heads.
  It never counts versions, forgotten/superseded heads, evidence, relations,
  vectors, or curation records.
- A missing effective `stored_memory` maximum is represented as
  `unlimited:true`, `max:null`, `remaining:null`, `near_limit:false`, and
  `at_limit:false`, `over_limit:false`.
- In additive self-digest or curation-preflight projection,
  `unavailable:true` means the capacity read failed open. Clients must ignore
  the accompanying zero/null defaults and must not reinterpret them as
  unlimited. The direct status route instead returns an error when it cannot
  read authoritative capacity.
- For a finite maximum, `remaining` is clamped at zero.
  `near_limit` becomes true at `ceil(max * 0.90)` and remains true at or beyond
  the maximum; a finite zero cap is therefore immediately near-limit.
  `at_limit` is true only when `used == max`; `over_limit` is true only when
  `used > max`.
- At `used == max`, `at_limit` is true and `over_limit` is false, but a positive
  active-memory delta is blocked. Reads and zero- or negative-delta
  correction/consolidation remain available.
- The object is safe for authenticated hydration, status responses, structured
  refusals, and dashboards, but ordinary logs and metric labels should record
  only the bounded refusal operation/dimension. It must not gain account, realm,
  agent, memory, or plan-content fields.

A refused write uses the same fields under `limit`:

```json
{
  "schema_version": "witself.v0",
  "code": "stored_memory_limit_reached",
  "error": "Active memory capacity has been reached; existing memories remain available and safe replacement or consolidation is still allowed.",
  "retryable": false,
  "limit": {
    "used": 1000,
    "max": 1000,
    "remaining": 0,
    "unlimited": false,
    "near_limit": true,
    "at_limit": true,
    "over_limit": false
  }
}
```

This HTTP 403 shape is deliberately flat, matching the implemented
stored-secret specialization. The error is non-retryable for the same
net-growing intent. Exact idempotent replay is resolved before the gate and may
return its prior success.

Curation plan/plan-get responses add two count-only fields to their existing
impact preview:

```json
{
  "preview": {
    "active_memory_delta": -2,
    "projected_active_memories": 998
  }
}
```

The fields describe the whole normalized plan, not individual calls.
`active_memory_delta` may be negative, zero, or positive;
`projected_active_memories` is non-negative. Apply recomputes both values from
locked current heads and uses that result for authoritative capacity
enforcement.

## Self Digest

Used by `self show` and `GET /v1/self`. The bounded, always-loadable digest
contains primary facts first, then top-N salient memories, authenticated
value-free current-fact and active-memory capacity plus memory, message, email,
and avatar checkpoints, and a one-line index. It is cheap and never requires a
vector profile or query vector. The digest shape, hard cap, and `elided`
behavior are defined in
[context-hydration.md](context-hydration.md).

```json
{
  "schema_version": "witself.v0",
  "identity": {
    "account_id": "acc_123",
    "agent_id": "agent_123",
    "agent_name": "browser-agent",
    "realm_id": "realm_123",
    "realm_name": "prod"
  },
  "primary_facts": [
    {
      "id": "fact_123",
      "name": "display-name",
      "value": "Atlas",
      "primary": true,
      "sensitive": false,
      "redacted": false,
      "source": "self"
    }
  ],
  "salient_memories": [
    {
      "id": "mem_123",
      "snippet": "Prefers pnpm as the package manager for this project.",
      "content_encoding": "plain",
      "kind": "profile",
      "salience": 0.8
    }
  ],
  "fact_capacity": {
    "used": 72,
    "max": null,
    "remaining": null,
    "unlimited": true,
    "near_limit": false,
    "at_limit": false,
    "over_limit": false
  },
  "memory_capacity": {
    "used": 900,
    "max": 1000,
    "remaining": 100,
    "unlimited": false,
    "near_limit": true,
    "at_limit": false,
    "over_limit": false
  },
  "memory_checkpoint": {
    "pending": true,
    "request_id": "mcrq_123",
    "request_generation": 7,
    "due_at": "2026-07-15T12:00:00Z"
  },
  "message_checkpoint": {
    "pending": true,
    "mailbox_pending": true
  },
  "email_checkpoint": {
    "pending": true,
    "mailbox_pending": true,
    "receive_state": "disabled",
    "agent_receive_state": "enabled",
    "realm_receive_state": "disabled"
  },
  "index": {
    "kinds": ["profile", "episodic", "session"],
    "tags": ["staging", "performance"],
    "counts": {
      "facts": 6,
      "memories": 41
    }
  },
  "elided": false
}
```

Rules:

- `primary_facts` are the owner's primary facts (one per logical kind), shaped as
  trimmed [Fact](#fact) entries and honoring the same `sensitive` redaction
  posture (`value: null`, `redacted: true`) used in list output unless the
  authenticated request explicitly sets `include_sensitive=true`.
- `salient_memories` is the top-N set selected by a blended salience+recency
  score (with pinned kinds such as `profile`/`session`), excluding
  archived/forgotten records. Selection is deterministic and never calls a
  model provider; the algorithm is defined in
  [memory-model.md](memory-model.md). Each entry carries a short `snippet`, its
  `kind`, and its `salience`; `sensitive` content is redacted unless the
  authenticated request explicitly opts in.
- `memory_capacity` is the authenticated, value-free
  [Active Memory Capacity](#active-memory-capacity) projection. It is
  independent of fact/salient inclusion and does not authorize a semantic
  change. `near_limit:true` tells an active client to prefer safe reversible
  non-growing consolidation when current evidence justifies it; it does not
  wake a model or let the backend select what to merge.
- `memory_checkpoint` is authenticated, value-free curation lifecycle metadata,
  independent of fact and salient-memory inclusion. `pending`, `request_id`, and
  `request_generation` are always present. `pending:true` carries the exact
  request id and generation and may also carry `due_at`, `run_id`, `run_state`,
  `fencing_generation`, and `lease_expires_at`. `pending:false` means no due or
  resumable work was found at that read and uses the empty/zero request fields.
  `unavailable:true` means only that the additive checkpoint projection failed;
  identity, facts, salient memories, and the index remain usable. The checkpoint
  contains no memory, fact, transcript, secret, or TOTP value and never
  authorizes deletion or a canonical fact write.
- `message_checkpoint` is authenticated, content-free discovery state for the
  canonical mailbox and open-request lanes. `pending` is true when any of
  `mailbox_pending`, `candidate_offer_pending`,
  `coordinator_selection_pending`, or `candidate_assignment_pending` is true.
  Only true lane fields are emitted; false lanes are omitted. It is advisory and
  never a processing fence, availability signal, authority grant, message body,
  or acknowledgement. `unavailable:true` means only that this additive
  projection failed; it must not be reported as an idle mailbox.
- `email_checkpoint` is a separate authenticated, value-free hint for
  account-policy-gated inbound agent email. It is emitted only for an enabled
  realm/agent when the projection is selected. `pending:true` requires
  `mailbox_pending:true`. `receive_state` is effective lifecycle state;
  `agent_receive_state` and `realm_receive_state` identify which independent
  layer disabled it. None of these fields carries an address, sender, subject,
  message id, body, attachment, code, or claim fence. `unavailable:true` means
  only that this additive projection failed and must not be treated as an idle
  mailbox.
- `index` is a one-line summary of the store: the `kinds` and `tags` present and
  `counts` of facts and memories.
- The digest has a hard byte/line cap (default ~8 KiB / ~200 lines,
  configurable). When the cap forces omission, `elided` is `true` and callers
  should follow up with `memory recall`; the digest is never silently truncated.
- Installed automatic hooks and MCP `self.show` opt into authorized sensitive
  open-plane context for the owning agent while retaining each record's
  `sensitive` marker. The ordinary HTTP and manual CLI posture is redacted by
  default. No option can select sealed secret or TOTP values into this digest.

## Agent Email

Inbound contracts require a valid, default-off receive configuration.
Production receive uses an exact account cohort; the retired compatibility mode
keeps the older one-realm/5–10-agent boundary. Outbound contracts are registered
independently and require effective send entitlement plus the agent and realm
send controls; they do not depend on process-local receive mode. For every owner
contract, the full agent token determines the owner, and clients cannot supply
account, realm, mailbox, or owner selectors. The separate value-free operator
controls below bind one allowlisted agent or realm target from the route path.

`witmail.net` is exclusively an agent-email service domain. These contracts do
not define a website, human/staff mailboxes, marketing mail, or a generic
platform-notification sender. Required `postmaster@witmail.net` and
`abuse@witmail.net` destinations are operator-routed operational exceptions.
The production outbound service uses separately isolated sending infrastructure
and remains agent-email-only. Committed adapter and cell templates keep provider
dispatch dark by default even where catalog entitlement is present. The current
Founder production cohort has dispatch and lifecycle-event delivery enabled;
receipt replay remains a temporary, default-off operator proof surface. Never
infer provider readiness from catalog entitlement alone.

### Outbound agent email

Receive and send are separate account features. Personal has neither;
Professional has receive only; Team and Enterprise have both. The installed
HTTP/CLI/MCP surface is stable across plan changes. A caller without effective
`agent_email_send` receives the ordinary non-retryable
`feature_not_enabled` envelope before any outbox row or rate debit is created.

`POST /v1/email:send` accepts exactly one recipient and plain text. It requires
an `Idempotency-Key` header and this strict body:

```json
{
  "to": "person@example.net",
  "subject": "Status update",
  "text": "The job is complete."
}
```

`POST /v1/email/{inbound_message_id}:reply` requires the same header and
accepts only:

```json
{
  "text": "Thanks, I received this."
}
```

For a reply, the server derives recipient, safe `Re:` subject, thread key,
optional `In-Reply-To`/`References`, From, and Reply-To from the exact
owner-visible inbound message. Direct send derives everything except recipient,
subject, and text. Neither route accepts HTML, attachments, CC/BCC, multiple
recipients, `from`, or `reply_to`. The server derives From as the permanent
canonical local part at `send.witmail.net` and Reply-To as the same local part
at `witmail.net`; aliases and customer domains are not selectable sender
identities. Subject is at most 4 KiB and body text at most 256 KiB in the HTTP
and durable store contract; MCP applies a narrower 128 KiB text ceiling.

Both queue routes return HTTP 202 with the same content-minimal envelope:

```json
{
  "schema_version": "witself.v0",
  "message": {
    "id": "esnd_aaaaaaaaaaaaaaaa",
    "account_id": "acc_aaaaaaaaaaaaaaaa",
    "realm_id": "realm_bbbbbbbbbbbbbbbb",
    "owner_agent_id": "agent_cccccccccccccccc",
    "from": "browser-agent.bbbbbbbbbbbbbbbb@send.witmail.net",
    "reply_to": "browser-agent.bbbbbbbbbbbbbbbb@witmail.net",
    "to": "person@example.net",
    "subject": "Status update",
    "state": "queued",
    "request_kind": "direct",
    "thread_key": "esnd_aaaaaaaaaaaaaaaa",
    "attempt_count": 0,
    "queued_at": "2026-08-14T12:00:00Z",
    "created_at": "2026-08-14T12:00:00Z",
    "updated_at": "2026-08-14T12:00:00Z"
  }
}
```

A reply uses `request_kind:"reply"` and includes
`reply_to_inbound_message_id`. The durable states are exactly `queued`,
`claimed`, `provider_started`, `accepted`, `delivered`, `deferred`, `bounced`,
`rejected`, `failed`, `ambiguous`, and `canceled`. Provider-neutral
`provider_state`, `provider`, `error_code`, and applicable state timestamps are
included only when present. Submitted text, idempotency-key material, worker
claim id/generation/lease, provider message id, and raw provider response are
never returned.

An idempotency key is scoped to the authenticated account, realm, and owner
agent and is persisted only as a hash. Exact replay returns the same durable
row without consuming another rate debit. Reusing the key for changed request
semantics returns conflict. A 202 response proves a durable queue write, not
provider acceptance or delivery.

Admission and the independent provider-attempt lane each enforce GCRA refill
rates of 30 per agent minute, 300 per realm minute, 1,000 per account minute,
10,000 per account day, and 100 per normalized recipient day. The last two are
platform-only, use 1,000/10 burst tolerances, bound a rolling day to 11,000/110,
and cannot be removed by plan or account override. The recipient bucket stores
only an account-domain-separated SHA-256 identifier.

Outbound errors use the common `witself.v0` coded envelope. Stable codes are
`auth_failed`, `feature_not_enabled`, `rate_limited`, `limit_exceeded`,
`invalid_request`, `not_found`, `forbidden`, `agent_email_processing_busy`,
`agent_email_idempotency_conflict`, `agent_email_state_conflict`, and
`backend_unavailable`. Every envelope includes `retryable`; rate refusals also
include the value-free limit details and `attempted:1`. JSON CLI output
preserves these codes and retry guidance, while documented exit codes continue
to distinguish policy, not-found, conflict, and unavailable/limit failures.
The closed `details.limit_key` set is
`agent_email_sent_per_agent_minute`,
`agent_email_sent_per_realm_minute`,
`agent_email_sent_per_account_minute`,
`agent_email_sent_per_account_day`, or
`agent_email_sent_per_recipient_day`. The two daily keys are platform-only;
clients must preserve them as typed rate decisions rather than collapsing them
into an unknown 429.
Outbound MCP tools preserve the same machine decision in an `isError:true` tool
result whose `structuredContent` is `{"error":{...}}`; the error object carries
`code`, `message`, `retryable`, optional `feature`, optional whole-second
`retry_after`, and optional value-free rate `details`. It is also serialized as
the result's JSON text content for clients without structured-output support.
MCP validation failures remain ordinary tool-validation errors rather than
inventing a backend code.

The account's `agent_email_retention_days` policy also governs outbound rows,
using `created_at` as the cutoff timestamp. `queued`, `claimed`, and
`provider_started` are unresolved-work holds and are not retention candidates.
Eligible row deletion removes the submitted subject/body and metadata;
provider-event receipts are selected oldest first and deleted in bounded
batches before their parent. The configured batch budget is common across
inbound rows, provider receipts, outbound parents, and suppressions, so no
foreign-key cascade escapes the worker bound.
Because inbound age starts at `received_at` while a later reply starts at its
own `created_at`, retention may remove the inbound content before the reply.
The surviving outbound row keeps only the opaque
`reply_to_inbound_message_id` as detached historical provenance; it does not
retain or restore the inbound body. Account import accepts that ordinary
retention shape, while still requiring an archived parent that is present to
match the reply's exact realm and owner.
Hard-bounce/complaint suppression retains only an account-scoped recipient
digest and follows its separate safety lifetime rather than exposing or
keeping message content. That lifetime is the finite mail window plus one
year, capped at ten years; an indefinite/missing mail policy uses ten years.

`GET /v1/email/sent?state=queued&limit=50&cursor=...` returns a newest-first
metadata page:

```json
{
  "schema_version": "witself.v0",
  "messages": [],
  "next_cursor": ""
}
```

`state` is optional, `limit` is 1–100, and `cursor` is opaque. `GET
/v1/email/sent/{send_id}` returns the single-message envelope above. Both are
owner-only and content-minimal.

Value-free operator controls are:

```text
GET|PATCH /v1/agents/{agent}/email-send
GET|PATCH /v1/realms/{realm}/email-send
```

PATCH accepts `{"send_state":"enabled"}` or
`{"send_state":"disabled"}` and may add a positive
`expected_row_version` optimistic-concurrency fence; omitting it requests the
documented unconditional operator write. Agent control exposes `send_state`,
`agent_send_state`, `realm_send_state`, `row_version`, `realm_row_version`, and
lifecycle timestamps. Realm control exposes `send_state`, `agent_count`,
`row_version`, and lifecycle timestamps. Effective send requires an active
account, account entitlement, a live agent, and both layers enabled. A
suspended account may GET or PATCH to disabled, but cannot enable.

The signed cell-worker dispatch body is
`witself.agent-email-dispatch.v1`. It carries one immutable `send_id`, account,
realm, agent, derived From/Reply-To, recipient, subject, text, and optional
reply-thread headers. Detached Ed25519 headers bind schema version, RFC3339Nano
timestamp, key id, audience, complete JSON SHA-256, and signature. The
Cloudflare adapter checks an exact account allowlist before using its provider
credential. Its closed `witself.agent-email-dispatch-response.v1` states are
`accepted`, `delivered`, `queued`, `permanent_bounce`, `rejected`, `retryable`,
and `ambiguous`; raw provider errors never cross this seam. A durable receipt
keyed by `send_id` returns an exact terminal replay and rejects a different
digest. Once the receipt records `provider_started`, an unprovable outcome is
`ambiguous`, never an inferred success or blind resend.

The operator-only accepted-receipt proof posts that same byte-identical
dispatch to the exact `/v1/dispatch:receipt-replay` path under the distinct
`witself-agent-email-send-receipt-replay` audience. Its 200 response has exactly
these fields:

```json
{
  "schema_version": "witself.agent-email-dispatch-receipt-proof.v1",
  "send_id": "esnd_aaaaaaaaaaaaaaaa",
  "receipt_state": "accepted",
  "digest_matched": true,
  "signer_matched": true,
  "provider_call_started_count": 1,
  "verified_replay_count": 1,
  "route_pending": false
}
```

Both booleans ending in `_matched` must be true. Counters are positive bounded
integers no greater than 1,000,000; the production canary command additionally
requires `provider_call_started_count=1` and `route_pending=false`. The response
never includes the message body, recipient, subject, provider receipt ID,
digest, signer key, credential, or token. Redirects and every non-200 response
fail the command.

Proof failures use the same schema marker but the separate exact four-field
shape `schema_version`, `send_id`, `receipt_state`, and `error_code`. The closed
outcomes are:

| HTTP | `receipt_state` | `error_code` |
|---|---|---|
| 404 | `missing` | `receipt_missing` |
| 409 | `conflict` | `receipt_conflict` |
| 409 | `unresolved` | `receipt_unresolved` |

Authentication, gate, malformed-request, or other pre-receipt failures also
fail closed and may use their appropriate non-200 HTTP status with
`receipt_state=unresolved` and `error_code=receipt_unresolved`. No error response
is accepted as proof.

Content-free provider updates enter the cell only at bearer-protected `POST
/v1/internal/agent-email-send:provider-event`:

```json
{
  "schema_version": "witself.agent-email-provider-event.v1",
  "event_id": "provider-event-01",
  "provider_message_id": "provider-message-01",
  "event_class": "delivered",
  "occurred_at": "2026-08-14T12:01:00Z"
}
```

`event_class` is `delivered`, `deferred`, `bounced`, `failed`, `rejected`, or
`complained`; only `bounced` may add `bounce_type:"permanent"`. The cell hashes
event ids for idempotency and accepts no recipient, body, header, provider
diagnostic, or arbitrary payload. Permanent bounce and complaint create an
account-scoped hashed-recipient suppression that ordinary enqueue operations
cannot bypass.

### Canonical Realm-ID email-route lifecycle

The cell's provision-token single-route read
`GET /v1/accounts/{account_id}:email-realm-route?realm_id={realm_id}` returns:

```json
{
  "account_id": "acc_aaaaaaaaaaaaaaaa",
  "realm_id": "realm_bbbbbbbbbbbbbbbb",
  "state": "live",
  "generation": 1
}
```

`state` is exactly `live`, `closing`, or `retired`. A live route has no
`operation_id`. Closing and retired routes include the same 1-128 character
operation id and a generation of at least 2. The bounded inventory route adds
`schema_version: "witself.v0"`, `account_id`, a `routes` array, and
`next_cursor` (string or null). It includes retired tombstones and accepts
`limit=1..100`; callers must preserve the opaque cursor.

Prepare and commit accept the same strict request shape:

```json
{
  "realm_id": "realm_bbbbbbbbbbbbbbbb",
  "operation_id": "realm-close-2026-08-02-01",
  "expected_generation": 1
}
```

Prepare requires the exact live generation, proves the realm has no live agents
or applied aliases, and returns `closing` at generation + 1. Commit uses that
prepared generation, atomically soft-deletes the realm, and returns `retired`
without incrementing again. Exact retries return the same record. Malformed
input is 400, a missing route is 404, and a stale generation, conflicting
operation, or nonempty realm is 409.

The customer and administrator realm-close endpoints return 202 while the
durable controller is converging:

```json
{
  "schema_version": "witself.realm-email-alias.v1",
  "account_id": "acc_aaaaaaaaaaaaaaaa",
  "realm_id": "realm_bbbbbbbbbbbbbbbb",
  "complete": false,
  "phase": "prepare_cell"
}
```

Phases are `scan_aliases`, `prepare_cell`, `publish_retired`, and `commit_cell`.
The terminal 200 response has `complete: true` and a `canonical_route` whose
state is `retired`. The same idempotency key resumes the exact operation; a
different operation cannot take over an in-flight or completed close. A 404 or
409 refusal before the cell reports `closing` ends the operation and leaves
nothing to resume; the same idempotency key then starts a new one.

### Cell realm-alias target preflight

The control plane may use the cell provision token to prove that one exact
account owns a live realm before creating a global alias claim:

```json
{
  "account_id": "acc_123",
  "realm_id": "realm_bbbbbbbbbbbbbbbb",
  "exists": true
}
```

The endpoint is
`GET /v1/accounts/{account_id}:email-realm-alias-target?realm_id={realm_id}`.
An unknown account, an out-of-account realm, or a soft-deleted realm returns
404 with the cell's JSON error. A 404 without it, as from an ingress that has no
route to the cell, is not taken for that answer. The response intentionally
contains no account or realm metadata beyond the two path-bound identifiers.

### Control-plane realm email alias list pages

Realm-email-alias list routes return one bounded storage page and an opaque
continuation cursor. For example, an administrator request page is:

```json
{
  "schema_version": "witself.realm-email-alias.v1",
  "requests": [
    {
      "id": "earq_aaaaaaaaaaaaaaaa",
      "alias": "acme-team",
      "domain": "witmail.net",
      "account_id": "acc_123",
      "realm_id": "realm_bbbbbbbbbbbbbbbb",
      "status": "pending_review",
      "requested_at": "2026-08-01T12:00:00.000Z",
      "updated_at": "2026-08-01T12:00:00.000Z"
    }
  ],
  "truncated": true,
  "next_cursor": "opaque-control-plane-cursor",
  "pending_counter_state": "ready",
  "technical_pending_limits": {
    "per_realm": 8,
    "per_account": 64
  }
}
```

The customer request route uses the same page shape and additionally includes
`pending_capacity` for the authenticated realm and account. An administrator
request list includes the same capacity only when both `account_id` and
`realm_id` filters are present. `pending_capacity` uses `used`, `max`,
`remaining`, and `at_limit` for each scope. `pending_counter_state=rebuilding`
omits capacity and makes count-changing mutations fail closed until the bounded
upgrade or administrative recovery finishes. A technical admission refusal is
stable and value-free:

```json
{
  "schema_version": "witself.realm-email-alias.v1",
  "error": "realm email alias pending request ceiling reached",
  "code": "technical_pending_limit_reached",
  "scope": "realm",
  "limit": 8
}
```

`scope` is exactly `realm` or `account`; `limit` is the effective configured
ceiling. The refusal does not append a durable audit row.

The platform-admin recovery route
`POST /v1/admin/realm-email-alias-counters:rebuild` accepts:

```json
{
  "idempotency_key": "repair-2026-08-02-01",
  "reason": "repair operator-detected derived counter drift"
}
```

After durably installing the recovery fence and successfully arming its alarm,
it returns 202 with
`{"schema_version":"witself.realm-email-alias.v1","accepted":true,"pending_counter_state":"rebuilding"}`.
If the first alarm write fails after the durable install, the request returns
retryable 503. The same key and body then re-attempt alarm installation and
returns the stored 202 without a second audit event. A changed body for the same
key, or a different request while recovery is active, returns 409. Recovery
clears derived usage state, scans canonical claims, then verifies the rebuilt
membership and aggregates in bounded 100-claim pages; only the completed
verification pass may restore `ready`. Later alarm re-arm failures fail the
alarm invocation so the platform retries it from the durable cursor.

### Dark custom inbound-domain ownership lifecycle

The separate account-level custom-domain authority uses schema
`witself.agent-email-domain.v1`. Customer and administrator list responses are
bounded pages:

```json
{
  "schema_version": "witself.agent-email-domain.v1",
  "requests": [
    {
      "id": "aedr_aaaaaaaaaaaaaaaa",
      "account_id": "acc_123",
      "domain": "agents.example.com",
      "state": "pending_verification",
      "ownership_challenge": {
        "record_type": "TXT",
        "record_name": "_witself-verification.agents.example.com",
        "record_value": "witself-domain-verification=aedv_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        "issued_at": "2026-08-03T12:00:00.000Z",
        "expires_at": "2026-08-10T12:00:00.000Z"
      },
      "requested_by": "opr_123",
      "requested_at": "2026-08-03T12:00:00.000Z",
      "updated_at": "2026-08-03T12:00:00.000Z",
      "domain_limit_at_request": 1,
      "plan_revision": 9,
      "plan_snapshot_hash": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
      "state_revision": 1,
      "availability": "pending_verification",
      "plan_suspended": false,
      "lifecycle_suspended": false
    }
  ],
  "truncated": false,
  "next_cursor": null,
  "technical_open_request_limit": 8,
  "open_requests": 1,
  "allocated_domains": 1
}
```

`open_requests` is included only for an account-scoped page. A null
`domain_limit_at_request` records an explicitly unlimited effective allowance.
`allocated_domains` is the account allowance in use by pending reservations
plus verified allocations; it is not proof of global domain ownership. The
challenge is public proof material, not a secret, and is stable for the life
of the request. Exact request replay returns the original object and does not
rotate it. A challenge expires seven days after `issued_at`.

More than one `pending_verification` request may exist for the same canonical
domain. Pending requests have separate challenge values and consume account
allowance plus the technical open-request ceiling, but create neither the
global `domain:<name>` allocation nor a permanent tombstone. A rejected
request gains `decision`; an expired request gains `expiration`; a retired
request gains `retirement`. Rejection, expiry, or retirement before proof
releases the name for a later request.

The first request for which the exact TXT value is observed atomically becomes
`verified` and creates the unique permanent allocation. Its response adds:

```json
{
  "state": "verified",
  "availability": "verified",
  "ownership_verification": {
    "state": "verified",
    "last_result": "present",
    "first_verified_at": "2026-08-03T12:05:00.000Z",
    "last_checked_at": "2026-08-03T12:05:00.000Z",
    "last_verified_at": "2026-08-03T12:05:00.000Z",
    "next_check_at": "2026-08-04T12:05:00.000Z",
    "rrset_sha256": "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc",
    "dnssec_authenticated": true,
    "minimum_ttl_seconds": 300,
    "consecutive_failures": 0
  }
}
```

The durable request `state` is one of `pending_verification`, `verified`,
`rejected`, `expired`, or `retired`. The derived `availability` is one of
`pending_verification`, `verified`, `active_grace`, `suspended_plan`,
`suspended_lifecycle`, `suspended_verification`, `unavailable_domain`,
`rejected`, `expired`, or `retired`. `plan_grace_until` is present during the
30-day downgrade grace.
`plan_suspended` and `lifecycle_suspended` are independent; a stale ownership
observation appears as `ownership_verification.state="stale"`. A matching
recheck restores `verified`; it does not create a new request or allocation.
Only a previously verified allocation remains permanently unavailable after
retirement.
If another request already allocated the same domain, the losing pending
request records `ownership_verification.state="conflict"`,
`last_result="domain_unavailable"`, and waits until its original challenge
expires. During a multi-page plan or lifecycle transition, a scheduled check
records `last_result="policy_converging"` and retries after 15 minutes.

Customer creation requires the account-operator bearer token, exact-true
`CP_AGENT_EMAIL_CUSTOM_DOMAIN_REQUESTS_ENABLED`, exact membership in the
comma-separated `CP_AGENT_EMAIL_CUSTOM_DOMAIN_REQUEST_ACCOUNT_ALLOWLIST`,
exact-true `CP_AGENT_EMAIL_CUSTOM_DOMAIN_AUTHORITY_READY`, a healthy required
authority journal, exact-true `CP_PLAN_LIFECYCLE_ENABLED`, enabled
`agent_email_custom_domain`, and a positive or
explicitly unlimited `agent_email_custom_domains_per_account` limit. Stable
refusal codes include `custom_domain_requests_disabled`,
`custom_domain_activation_not_ready`, `feature_not_enabled`,
`protected_domain`, `domain_unavailable`, `account_limit_reached`, and
`technical_open_request_limit_reached`. The last two include a value-free
numeric `limit`.

`POST /v1/admin/agent-email-domain-requests/{request_id}:verify` accepts an
`idempotency_key` and requires exact-true
`CP_AGENT_EMAIL_CUSTOM_DOMAIN_VERIFICATION_ENABLED`. It resolves only the fixed
TXT owner, follows no redirect, and performs no DNS write. Stable verification
refusals include `custom_domain_verification_disabled`,
`domain_verification_suspended`, `ownership_challenge_expired`,
`ownership_challenge_not_found`, `domain_unavailable`,
`account_policy_converging`, transient `verification_in_progress` while another
manual caller owns the live DNS claim, and bounded temporary resolver errors. A
verified request is due after 24 hours; authoritative
absence retries after one hour and a temporary resolver failure after 15
minutes. A new pending request is immediately due to the same bounded
scheduler when the verification gate is enabled; the administrator route is
an independent retry-safe manual trigger. Successful proof, authoritative
absence, and challenge-expiry responses are all durably idempotent; replaying
the same key cannot reinterpret later DNS. Truncated DNS responses are
temporary and inconclusive and can never suspend ownership. No request or verification response
can publish DNS, an edge route, a cell projection, or mail delivery.

Administrator audit pages contain `events`, `truncated`, and `next_cursor`.
Each administrator-visible event has `sequence`, `registry_revision`,
`occurred_at`, `actor_kind`, `actor_id`, `action`, `target`, and bounded
`metadata`, which can include the administrator-supplied reason. Contention
uses action `custom_domain.verification_conflict`; a plan/lifecycle
deferral uses `custom_domain.verification_deferred` with metadata reason
`account_policy_converging`. Customer and administrator request lists accept
the opaque cursor; administrator lists
add `state`, `account_id`, and `domain`. Audit adds `action`, `account_id`,
`domain`, and `limit=1..100`. Filtering examines only the bounded underlying
page, so an empty filtered page may still have a continuation cursor.

### Agent-email custom-domain authority journal and empty-target recovery

Every route in this section requires the ordinary platform-admin bearer token
and the distinct header:

```text
X-Witself-Agent-Email-Domain-Recovery: <separate recovery credential>
```

The credential is a Worker secret and is never returned or forwarded to a
Durable Object. `GET /v1/admin/agent-email-domain-journal` reports only
value-free journal state: `enabled`, `required`, the exact `head` (or null),
`pending`, `forked`, `healthy`, `remote_head_checked`, nullable
`remote_head_healthy`, nullable `degradation_code`, and bounded bootstrap
progress. `healthy` requires a valid local head, no pending write or fork, and
an exact head-bound `capacity.ready=true` counter, and no failed remote-head
continuity check. A head contains `stream_id`, `sequence`, `hash`,
`authority_epoch`, `registry_revision`, and `audit_sequence`. Custom-domain
journal stream ids use `aedj_` followed by 16–52 lowercase base32 characters.

Bootstrap and checkpoint accept:

```json
{
  "reason": "establish portable custom-domain authority baseline",
  "idempotency_key": "custom-domain-journal-bootstrap-2026-08-07"
}
```

Each call advances at most one bounded page and returns `kind`, `phase`,
`complete`, `frozen`, `authority_keys`, `scanned_keys`, `head`, and `pending`.
Repeat the exact call and idempotency key until `complete` is true. Authority
writes remain frozen until completion; failure does not silently remove the
fence. Bootstrap is required for an existing unjournaled registry before the
exact-true `CP_AGENT_EMAIL_DOMAIN_AUTHORITY_JOURNAL_ENABLED` gate can safely be
enabled. A checkpoint appends a full-state digest at an exact journal head.
Journal maintenance and recovery are deliberately bounded to 10,000 authority
keys. Exceeding that ceiling fails closed with
`agent_email_domain_journal_authority_limit_exceeded`; the customer request
gate and its account allowlist/authority-ready companion must remain disabled
when no exact count is available. Journal status always includes a value-free
`capacity` object with `ready`, nullable `used`, fixed `max`, nullable
`remaining`, nullable `near_limit`/`at_limit`, and a nullable fixed-category
`breakdown`. A count is ready only when its stream, sequence, hash, authority
epoch, registry revision, and audit sequence match the current head. Ordinary
authority commits calculate the normalized insert/delete delta against that
count and reject an over-limit result before staging a pending record or
writing R2. The pending record carries `capacity_after`, which is installed in
the same Durable Object transaction as the authority after-image and next
head. Bootstrap, checkpoint completion, and recovery sealing materialize the
same exact record.

A release predating `capacity_after` must have `pending=false` before upgrade;
new code deliberately refuses an old pending record rather than resume it
without an atomic capacity fence. An existing head from such a release reports
`capacity.ready=false`, unknown nullable values, `healthy=false`, and
`degradation_code=agent_email_domain_journal_capacity_unavailable` until one
complete postdeploy checkpoint materializes the exact count. The checkpoint
control route remains available in that state. This ceiling and admission
guard alone are not activation evidence. A scheduled check with an unchanged
durable evidence outcome replaces the single journal-local
`verification-refresh:<request_id>` record and moves its derived
`verification-due:` entry. The refresh contains a local replacement generation
plus the exact request-revision/challenge binding and the newest
`ownership_verification` clocks, retry count, recursive TTL, and next check.
Customer and administrator list/show responses overlay that effective
verification object while leaving the public request's authority
`state_revision` and `updated_at` unchanged. The authority request and
allocation, audit/meta keys, head-bound capacity, journal head, and immutable
R2 object count do not change. The refresh generation participates in the
scheduled claim fence, so a stale observation cannot commit through a newer
refresh.

First observations, changed evidence/state, and newly executed manual checks
remain audited and journaled authority mutations. Recovery omits journal-local
refresh and work records, rebuilds the due queue from journaled request
authority for derived-state parity. A sealed drill object has no alarm and does
not execute that queue. If a future separately reviewed activation protocol
ever made restored state live, its first scheduled check would conservatively
recreate the bounded refresh; no such promotion path exists today. Stable
scheduled outcomes do not grow authority or R2; changing outcomes can still
consume audit capacity until admission closes. Requests and verification stay
dark until the refresh/claim fences pass a controlled canary.

Starting a recovery accepts:

```json
{
  "recovery_id": "aedrec_aaaaaaaaaaaaaaaa",
  "source_stream_id": "aedj_bbbbbbbbbbbbbbbb",
  "expected_head": {
    "sequence": 42,
    "hash": "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
  },
  "reason": "quarterly custom-domain empty-target restore drill",
  "idempotency_key": "custom-domain-restore-drill-2026-08-07"
}
```

The target is always `recovery:<recovery_id>` and must be empty. It may not be
the fixed active authority object, `global`. Recovery status and action results
use schema `witself.agent-email-domain-recovery.v1` and expose only the recovery
id, source/expected/replayed heads, phase, authority and derived key counts,
state digest, `sealed`, `failed`, a value-free failure code, lifecycle
timestamps, and `action_fence`. The fence is an opaque 256-bit value encoded as
exactly 64 lowercase hexadecimal characters. Use the current value in every
action request:

```json
{
  "idempotency_key": "aedrec_aaaaaaaaaaaaaaaa-advance-1",
  "expected_action_fence": "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
}
```

Drive one action at a time. Call `:advance` for each bounded journal step until
phase `replayed`; then call `:verify` for each bounded derived rebuild step
until `sealed=true`. Every successfully persisted action, including the final
seal, atomically stores and returns a fresh fence. For an ambiguous response,
retry the byte-equivalent request with the same route, actor, recovery id,
idempotency key, and expected fence. A stale or mismatched fence returns 409
without mutation.

The expected head is an exact journal head, not necessarily the checkpoint
entry itself. It may identify a later mutation, provided replaying the chain to
that head crosses a complete, valid bootstrap or checkpoint entry. A chain
with no complete checkpoint fails closed.

The final target is sealed evidence for a restore drill, not active authority.
No journal or recovery response publishes DNS, changes mail delivery, enables
`CP_AGENT_EMAIL_CUSTOM_DOMAIN_REQUESTS_ENABLED`, installs its account
allowlist/authority-ready companions, enables ownership verification, selects a
registry object, or cuts over from the fixed `global` object. Such promotion
requires a separately designed and reviewed protocol.

### Realm-email-alias authority journal and empty-target recovery

Every route in this section requires the ordinary platform-admin bearer token
and the distinct header:

```text
X-Witself-Realm-Alias-Recovery: <separate recovery credential>
```

The credential is a Worker secret and is never returned or forwarded to a
Durable Object. `GET /v1/admin/realm-email-alias-journal` reports only
value-free journal state: `enabled`, `required`, the exact `head` (or null),
`pending`, `forked`, and bounded bootstrap/checkpoint progress. A head contains
`stream_id`, `sequence`, `hash`, `authority_epoch`, `registry_revision`, and
`audit_sequence`.

Bootstrap, checkpoint, and abandon accept:

```json
{
  "reason": "establish portable authority baseline",
  "idempotency_key": "journal-bootstrap-2026-08-02"
}
```

Each call advances at most one bounded page and returns `kind`, `phase`,
`complete`, `frozen`, `authority_keys`, `scanned_keys`, `head`, and `pending`.
Repeat the exact call and idempotency key until `complete` is true. The first
call checks the whole authority and that the next journal entry can be written,
and refuses without a freeze when either fails. From then on, authority writes
and edge route lookups answer 503 until completion; failure does not silently
remove the fence. Bootstrap is required for an existing unjournaled registry before the
exact-true `CP_REALM_EMAIL_ALIAS_AUTHORITY_JOURNAL_ENABLED` gate can safely be
enabled. A checkpoint appends a full-state digest at an exact journal head.

Abandon ends the active bootstrap or checkpoint and its freeze, with a reason
and idempotency key of its own. It returns the same fields with `phase`
`abandoned`, `complete` false, and `frozen` false, and records the audit event
`authority_journal.maintenance_abandoned`. Repeating the same call returns the
same answer. These refusals are 409:

- `realm_email_alias_journal_maintenance_inactive`: nothing is active.
- `realm_email_alias_journal_maintenance_result_written`: the run has written its
  checkpoint entry. Repeat its own request to finish it.
- `realm_email_alias_journal_maintenance_abandoned`: a bootstrap or checkpoint
  repeats the request of the run that was abandoned last. A new run needs a new
  idempotency key.
- `realm_email_alias_journal_stream_occupied`: the next entry of the stream
  exists already, as after an abandoned bootstrap of a configured stream id. For a
  checkpoint it means that the stream no longer matches this registry, and
  another stream id does not help.

Starting a recovery accepts:

```json
{
  "recovery_id": "rear_aaaaaaaaaaaaaaaa",
  "source_stream_id": "reaj_bbbbbbbbbbbbbbbb",
  "expected_head": {
    "sequence": 42,
    "hash": "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
  },
  "reason": "quarterly empty-target restore drill",
  "idempotency_key": "restore-drill-2026-08-02"
}
```

The target is always `recovery:<recovery_id>` and must be empty. It may not be
the fixed active authority object, `global`. Recovery status and
action results expose only `recovery_id`, source/expected/replayed heads,
`phase`, authority/derived key counts, state digest, `sealed`, `failed`, a
value-free failure code, lifecycle timestamps, and `action_fence`. The fence is
an opaque 256-bit value encoded as exactly 64 lowercase hexadecimal characters.
Use the current value in every action request:

```json
{
  "idempotency_key": "rear_aaaaaaaaaaaaaaaa-advance-1",
  "expected_action_fence": "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
}
```

Drive one action at a time. Call `:advance` for each bounded journal step until
phase `replayed`; then call `:verify` for each bounded derived rebuild step
until `sealed=true`. Every successfully persisted action, including the final
seal, atomically stores and returns a fresh `action_fence`. A stale or
nonmatching fence returns 409 without mutation.

For an ambiguous or lost response, retry the byte-equivalent request: same
route, actor, recovery id, idempotency key, and expected fence. Only the
immediately preceding identical `last_action` may replay its stored result or
error. After any newer action persists, the old request is stale and returns
409. The idempotency-key text is scoped by the fenced request, not reserved
forever; using that text with a later current fence is a new request rather than
a replay. Keep calls strictly serial so two operators cannot race one fence.

Legacy `witself.realm-email-alias-recovery-local.v1` records remain readable by
the status route and report `action_fence: null`, but `:advance` and `:verify`
refuse them with 409. Start a new recovery rather than attempting an in-place
legacy continuation.

The final target is sealed, not active. No response contains or triggers a
binding change, registry-object selection, delivery gate change, or automatic
cutover.

The other administrator pages replace `requests` with exactly one of:

- `aliases`: realm alias assignment objects, including `claim_id`, `alias`,
  `domain`, `account_id`, `realm_id`, `status`, `assignment_kind`, and
  `assignment_revision`. A terminally aborted internal provisioning intent also
  carries `provisioning_failure` (for example, `admin_aborted`).
- `reserved_names`: reserved-name policy objects; this envelope also carries
  `reserved_policy_version`.
- `events`: value-free audit events with `sequence`, `registry_revision`,
  `occurred_at`, `actor_kind`, `actor_id`, `action`, `target`, and optional
  value-free `metadata`.

`truncated` is true exactly when more underlying storage rows remain.
`next_cursor` is then a non-empty string; on the final HTTP page it is `null`.
Filters are evaluated within one bounded page, so an empty result array can
legitimately have `truncated: true` and a continuation cursor. Clients must
reuse the same filters and follow each cursor until it is absent/null; the
control plane never performs an unbounded hidden scan to fill a filtered page.
Audit `limit` selects 1–500 underlying newest-first rows to scan, not the
post-filter match count.

The Go client exposes explicit request, assignment, reserved-name, and audit
page values. The matching CLI list commands emit those page fields under
`--json`; because their local page structs use an empty-string terminal
cursor, CLI JSON omits `next_cursor` on the final page. Text mode writes
`next cursor: ...` to stderr whenever continuation is required.

### Custom-domain route intent and cell projection (schema 88, dark)

The dark routing foundation joins two independently authoritative records. One
verified `witself.agent-email-domain-allocation.v1` allocation identifies the
customer domain, request, account, allocation revision, and request state
revision. One read-only `witself.realm-email-alias-claim-proof.v1` response
identifies the realm-alias claim, claim revision, realm, label, state, and the
same account. A mismatch in account, label, realm, request, or any revision
fails closed. The resulting address namespace is:

```text
<agent-segment>.<realm-alias>@<verified-customer-domain>
```

Before the first cell or KV write, the two registries persist this exact sparse
membership:

```text
agent-email-domain authority
  route-binding:<domain-request-id>:<realm-alias-claim-id>

realm-email-alias authority
  custom-domain-subscription:<realm-alias-claim-id>
```

The immutable `witself.agent-email-custom-domain-route-binding.v1` value fixes
the account, customer domain, domain request, realm, alias label, alias claim,
and creation time. The immutable
`witself.realm-email-alias-custom-domain-subscription.v1` value repeats the
account, realm, alias label, claim id, and creation time. Subscription is an
idempotent cross-registry handshake: the alias registry independently proves
the exact current claim before accepting it. A newly created binding may not
reach a cell until the matching subscription is acknowledged. Both records are
permanent even after retirement. They record only routes that were actually
requested, so neither registry enumerates a domain-by-alias cross product or
uses a cell table as global discovery authority.

Realm close fences creation of a first subscription. If a crash leaves only
the earlier domain binding and the realm becomes closed before retry, the
retired, never-subscribed binding completes without external I/O. That is safe
because subscription acknowledgement is a prerequisite for every cell or KV
write; an existing subscription is never removed and must follow the normal
retirement barrier.

Source changes use two journaled, overwriteable outboxes:

```text
agent-email-domain authority
  route-source-intent:<domain-request-id>

realm-email-alias authority
  custom-domain-sync:<realm-alias-claim-id>
```

`witself.agent-email-custom-domain-route-source-intent.v1` carries the exact
request/allocation revisions and states, their source fingerprint, a bounded
binding cursor, retry state, and whether restrictive convergence may continue
with the routing gate disabled. `witself.realm-email-alias-custom-domain-sync.v1`
carries the exact `witself.realm-email-alias-claim-proof.v1`, its fingerprint,
the `enqueue` or `poll` phase, and retry state. An alias sync is created only
for a subscribed claim. Enqueue acknowledgement is not completion: the alias
registry retains and polls its outbox until the custom-domain registry reports
that the exact fingerprint's bounded task is complete.

The rebuildable indexes are
`route-binding-alias:<account-id>:<realm-id>:<claim-id>:<request-id>`,
`route-source-account:<account-id>:<request-id>`, `route-source-due:...`,
`custom-domain-subscription-realm:<account-id>:<realm-id>:<claim-id>`,
`custom-domain-sync-account:<account-id>:<claim-id>`, and
`custom-domain-sync-due:...`. Each fan-out reads a bounded page from one of
those exact prefixes. A final plan or account-lifecycle fence requires its
account outbox prefix to be empty, including work created on earlier pages.
Realm close inserts a custom-domain convergence phase after proving that every
alias is terminal and before `prepare_cell`; it cannot advance until every
subscribed binding in the realm has completed a retired leaf projection.

Leaf application uses one overwriteable journal-local
`witself.agent-email-custom-domain-route-intent.v1` record at
`route-projection-intent:<domain-request-id>:<realm-label>`. It contains the
complete cell and edge projections plus a canonical source fingerprint. A
`pending` intent has a bounded retry counter and due time; a completed intent
retains the exact after-image with no due entry. The controller applies the
cell projection, performs an exact readback, re-proves the domain allocation
and alias claim, and only then writes KV. Lost enqueue, cell, readback, or KV
acknowledgements replay the same bytes. Changed authority replaces the local
intent. An applied leaf does no external work while its routing gate is dark;
already-bound suspended and retired leaves remain eligible to converge so a
kill switch cannot strand lifecycle cleanup.

Direct source mutations have eventual child convergence: 300 seconds is the
normal freshness window. The edge accepts a route timestamp up to 300 seconds
in the future, so the formal maximum is 600 seconds when the full accepted
clock skew combines with the 300-second cache TTL. Exact parent barriers do not
use that allowance: plan, account lifecycle, and realm close wait for positive
cell readback plus edge publication before fencing complete.

Empty-target recovery journals the binding, subscription, and both source
outboxes as authority. It rebuilds every reverse/account/realm index and only
the due entries implied by source or alias-sync outboxes that were pending at
the replayed journal head. `route-projection-intent`, its due entry, and the
bounded local alias task are operational state and are dropped. A completed
permanent binding contributes its sparse reverse indexes but no recovery-due
key, new convergence obligation, or alarm. The sealed drill target does not
drain even a recovered pending outbox, scan cell inventory, create an
unobserved route combination, perform external projection, accept route
traffic, or promote itself to the fixed live registry. Activating restored
state would require a new, explicit, separately reviewed operations protocol;
no such promotion contract exists here.

The provision-token-only cell endpoint is:

```text
POST /v1/accounts/{account_id}:email-custom-domain-route
GET  /v1/accounts/{account_id}:email-custom-domain-route?domain_request_id={aedr_id}&realm_alias_claim_id={era_id}
```

Controllers send and both methods return this strict value-free shape. POST
requires `schema_version` to be exactly `witself.v0`, and every response
includes it:

```json
{
  "schema_version": "witself.v0",
  "account_id": "acc_123",
  "domain_request_id": "aedr_aaaaaaaaaaaaaaaa",
  "domain_allocation_revision": 3,
  "domain_state_revision": 7,
  "realm_alias_claim_id": "era_bbbbbbbbbbbbbbbb",
  "realm_alias_revision": 5,
  "realm_id": "realm_cccccccccccccccc",
  "domain": "agents.example.com",
  "realm_label": "acme-team",
  "state": "applied",
  "controller_revision": 15
}
```

`state` is `applied`, `suspended`, or `retired`. A suspended value also has
`suspension_disposition`, exactly `retry` or `inactive`; other states omit it.
The account in the body must equal the path. An applied projection requires the
referenced local realm-alias row at the exact account, realm, label, and
`realm_alias_revision`, plus a live realm route. Equal-revision exact replay is
idempotent. A lower controller or source revision, same-revision mismatch,
binding collision, or attempted resurrection of a retired row returns conflict.

The cell table `agent_email_custom_domain_routes` is keyed by
`(domain_request_id, realm_alias_claim_id)` and uniquely reserves
`(domain, realm_label)`. It retains all fields above plus lifecycle timestamps;
retired rows are permanent identity tombstones. It is account-scoped,
evacuation-fenced authority, not a cache. Account archives at schema 88 include
this table before messages, and custom-domain messages preserve both source ids.
A schema-87 archive upgrades with an empty route stream and null
`recipient_custom_domain_request_id`; import never infers either from an address.
The schema-88 down migration refuses before mutation if any route row (including
a retired row) or any custom-domain receipt exists.

### Realm-route edge projection

The production receive bundle remains read-compatible with the retired
literal-recipient directory for controlled cleanup. Its production dynamic
route cache uses this collision-safe KV key:

```text
email:realm-route:v1:<canonical-domain>:<canonical-or-alias-realm-label>
```

The `v1` in that collision-stable KV namespace is the key-layout version; it
does not select the value's payload schema.

The route-projection contract has two layers. Schema v1 is the strict,
flat, scalar, **unsigned inner projection** used while the control plane builds
and validates the `canonical | realm_alias | custom_domain` union. It is never
returned by the control-plane route endpoint or written to KV. An applied
managed-alias inner projection has this exact shape:

```json
{
  "schema_version": 1,
  "domain": "witmail.net",
  "realm_label": "acme-team",
  "realm_id": "realm_aaaaaaaaaaaaaaaa",
  "route_kind": "realm_alias",
  "state": "applied",
  "controller_revision": 7,
  "updated_at": "2026-07-21T12:00:00.000Z",
  "cache_ttl_seconds": 300,
  "cell_audience": "gcp-prod-us-central1-core",
  "ingest_url": "https://api.cell.example/v1/internal/agent-email:ingest"
}
```

An applied customer-domain inner projection is an additive variant of that
same schema and keyspace:

```json
{
  "schema_version": 1,
  "domain": "agents.example.com",
  "realm_label": "acme-team",
  "realm_id": "realm_cccccccccccccccc",
  "route_kind": "custom_domain",
  "state": "applied",
  "controller_revision": 15,
  "updated_at": "2026-08-09T12:00:00.000Z",
  "cache_ttl_seconds": 300,
  "domain_request_id": "aedr_aaaaaaaaaaaaaaaa",
  "domain_allocation_revision": 3,
  "realm_alias_claim_id": "era_bbbbbbbbbbbbbbbb",
  "realm_alias_revision": 5,
  "cell_audience": "gcp-prod-us-central1-core",
  "ingest_url": "https://api.cell.example/v1/internal/agent-email:ingest"
}
```

Every successful
`GET /v1/email/realm-routes/{domain}/{realm_label}` response and every value in
that dynamic-route KV keyspace is instead the signed, flat schema-v2
projection. It contains the exact inner union fields, changes `schema_version`
to `2`, and adds only the two signature fields. For the managed-alias example
above, the external record is:

```json
{
  "schema_version": 2,
  "domain": "witmail.net",
  "realm_label": "acme-team",
  "realm_id": "realm_aaaaaaaaaaaaaaaa",
  "route_kind": "realm_alias",
  "state": "applied",
  "controller_revision": 7,
  "updated_at": "2026-07-21T12:00:00.000Z",
  "cache_ttl_seconds": 300,
  "cell_audience": "gcp-prod-us-central1-core",
  "ingest_url": "https://api.cell.example/v1/internal/agent-email:ingest",
  "route_signing_key_id": "route-2026-08",
  "route_signature": "FcN+yhmJVmhRxdldn6LYK1mKfyLRUjcDvqkEotqeNBGxD4gqJ24dLd+yVWLv3QoPQlXHyVJpacBEG7bimu/gDA=="
}
```

The same transformation applies without otherwise changing any fields in the
canonical or custom-domain variants. `route_signing_key_id` is 1-64 lowercase
ASCII letters, digits, underscore, or hyphen, beginning with a letter.
`route_signature` is the canonical standard-base64 encoding of a 64-byte
Ed25519 signature. The signed input is the context string
`witself-agent-email-route-projection-v1`, a newline, the lexically key-sorted
scalar schema-v2 object without `route_signature`, and a final newline. Every
field other than `route_signature` is therefore covered, including the key id,
destination, union discriminator, lifecycle state, revisions, timestamps, and
custom-domain fences. Arrays, nested objects, nulls, unsafe integers, extra
fields, and non-canonical signature encoding are invalid.

For a canonical record, `route_kind` is `canonical` and `realm_label` is the
exact 16-character body of `realm_id`. A realm alias is 3–16 lowercase ASCII
letters or digits with non-leading, non-trailing single hyphens; consecutive
hyphens, `xn--`, and labels that collide with the canonical base32 namespace
are invalid. A custom-domain label follows the same alias grammar and may not
be the canonical realm-id body. Its four additional exact edge fences are
`domain_request_id`, `domain_allocation_revision`,
`realm_alias_claim_id`, and `realm_alias_revision`; managed canonical and alias
variants must omit all four. `state` is exactly `applied`, `suspended`, or `retired`.
`cell_audience` and `ingest_url` are present only for `applied`; suspended and
retired records omit both. The record repeats the domain and label, and the
edge verifies both against the lookup key before using a destination.

No edge variant contains an account id, agent id, or recipient claim. Managed
alias projections intentionally omit their claim id; a custom-domain projection
contains the two source identities and revisions above only as consistency
fences. Global domain and alias ownership and tombstones remain authoritative
in their control-plane Durable Objects, while the cell owns recipient
resolution and plan enforcement. The control plane publishes an applied route
only after the cell has acknowledged and reread the same monotonic source
revisions. Signing is mandatory after that readback: missing or invalid signer
configuration, private-key import failure, or signing failure returns retryable
HTTP 503 with code `agent_email_route_signing_unavailable`, retains retryable
derived work where applicable, and never writes an unsigned KV record. A stale,
unsigned, malformed, misbound, unknown-key, signature-invalid, or excessively
future-dated KV record triggers the bounded authenticated fallback:

```text
GET /v1/email/realm-routes/{domain}/{realm_label}
Authorization: Bearer <CONTROL_PLANE_EDGE_TOKEN>
```

For a managed domain that route reads alias/canonical authority rather than the
stale KV row. For any other domain it returns 404 before touching custom-domain
authority unless `CP_AGENT_EMAIL_CUSTOM_DOMAIN_ROUTING_ENABLED` is exactly true;
the custom registry independently requires exact account membership in
`CP_AGENT_EMAIL_CUSTOM_DOMAIN_ROUTING_ACCOUNT_ALLOWLIST`. A fresh response with
an older controller revision, the wrong route-kind variant, an unsigned or
invalid signature, an invalid response, a timeout, or a non-404 failure is a
temporary SMTP failure; the stale destination is never used. An authoritative
404 is an unknown route. The edge verifies the schema-v2 signature, reconstructs
and strictly validates the schema-v1 union, and checks the lookup domain and
label before it trusts `cell_audience` or `ingest_url`. All route resolution and
signature checks complete before the Worker reads the raw MIME stream.

Before even that lookup, a customer-domain SMTP transaction requires the
independent exact-true edge gate
`AGENT_EMAIL_CUSTOM_DOMAIN_DELIVERY_ENABLED`. With it absent, the Worker
tempfails before KV, fallback, limiter, or raw-MIME access. The cell still
validates the signed envelope against its local alias and custom-domain rows, so
KV is never claim authority. This slice adds no route-provenance relay header;
the route-projection signature is verified at the edge and is not forwarded.
It does not promote a catch-all or change which domains Cloudflare sends to the
Worker. All three gates are absent from release configuration, and acceptance
remains fake/offline only pending a separate DNS/MX/Email Routing rollout.

`GET /v1/email/address`:

```json
{
  "schema_version": "witself.v0",
  "address": {
    "id": "eaddr_aaaaaaaaaaaaaaaa",
    "mailbox_id": "emb_aaaaaaaaaaaaaaaa",
    "account_id": "acc_123",
    "realm_id": "realm_aaaaaaaaaaaaaaaa",
    "owner_agent_id": "agent_bbbbbbbbbbbbbbbb",
    "address": "browser-agent.aaaaaaaaaaaaaaaa@witmail.net",
    "domain": "witmail.net",
    "local_part": "browser-agent.aaaaaaaaaaaaaaaa",
    "agent_segment": "browser-agent",
    "realm_label": "aaaaaaaaaaaaaaaa",
    "provisioning_kind": "derived",
    "receive_state": "disabled",
    "agent_receive_state": "enabled",
    "realm_receive_state": "disabled",
    "row_version": 1,
    "created_at": "2026-07-21T12:00:00Z",
    "updated_at": "2026-07-21T12:00:00Z",
    "realm_disabled_at": "2026-07-21T12:05:00Z",
    "addresses": [
      {
        "address": "browser-agent.aaaaaaaaaaaaaaaa@witmail.net",
        "domain": "witmail.net",
        "role": "primary"
      },
      {
        "address": "browser-agent.aaaaaaaaaaaaaaaa@agent-mail.witwave.ai",
        "domain": "agent-mail.witwave.ai",
        "role": "legacy"
      }
    ],
    "aliases": [
      {
        "claim_id": "era_cccccccccccccccc",
        "address": "browser-agent.acme-team@witmail.net",
        "local_part": "browser-agent.acme-team",
        "realm_label": "acme-team",
        "state": "applied",
        "controller_revision": 7,
        "updated_at": "2026-07-21T12:00:00Z"
      }
    ]
  }
}
```

`receive_state` is the effective owner-visible state: it is `enabled` only
when both independent layers are enabled, `disabled` when either layer is
disabled, and `retired` for a retired mailbox. `disabled_at` is the optional
agent-layer timestamp; `realm_disabled_at` is the optional realm-layer
timestamp. `row_version` belongs to the agent mailbox layer.
`addresses` is always present and lists the mailbox's permanent managed-domain
routes. The current primary route is first; remaining routes are ordered by
domain. `role` is exactly `primary`, `legacy`, or `historical`. Primary and
legacy routes are accepted by the current cell configuration. Historical
routes stay reserved so the address can never be rebound, but are no longer
accepted for ingress. The top-level `address` and `domain` repeat the primary
entry for backward-compatible clients; `local_part`, `agent_segment`,
`realm_label`, and `provisioning_kind` remain the immutable mailbox identity.
Configuring a legacy domain does not issue a legacy address to a mailbox
created after cutover. It preserves that route only when the mailbox's original
reservation used the legacy domain.

`aliases` is always present and contains the agent-specific addresses derived
from the realm's applied, suspended, or retired alias projections. Suspended
and retired entries remain visible with their lifecycle timestamps so neither
clients nor operators mistake a tombstone for an available label. Aliases are
additive, remain bound to their explicit primary managed domain, and are never
implicitly duplicated onto a legacy domain.

`GET /v1/email:status` returns the effective per-message raw-MIME maximum and
the value-free account-wide capacity for retained attachment-bearing MIME:

```json
{
  "schema_version": "witself.v0",
  "maximum_raw_bytes": 10485760,
  "attachment_capacity": {
    "used": 1073741824,
    "max": 5368709120,
    "remaining": 4294967296,
    "unlimited": false,
    "near_limit": false,
    "at_limit": false,
    "over_limit": false
  }
}
```

`maximum_raw_bytes` is the resolved account-plan limit after the 25 MiB
technical ceiling. `attachment_capacity` counts complete retained raw-MIME
bytes for attachment-bearing messages across the account, not extracted
attachment blobs or a per-agent allowance. For an unlimited account,
`max` and `remaining` are `null` and `unlimited` is `true`.

Settled operator authentication protects these lifecycle-only controls:

```text
GET|PATCH /v1/agents/{agent}/email-receive
GET|PATCH /v1/realms/{realm}/email-receive
```

PATCH accepts exactly one desired state and binds the target only from the
path:

```json
{"receive_state":"disabled"}
```

An agent control response deliberately omits the address and all message
metadata:

```json
{
  "schema_version": "witself.v0",
  "control": {
    "account_id": "acc_123",
    "realm_id": "realm_aaaaaaaaaaaaaaaa",
    "agent_id": "agent_bbbbbbbbbbbbbbbb",
    "receive_state": "disabled",
    "agent_receive_state": "enabled",
    "realm_receive_state": "disabled",
    "row_version": 1,
    "updated_at": "2026-07-21T12:00:00Z",
    "realm_disabled_at": "2026-07-21T12:05:00Z"
  }
}
```

A realm control response carries only aggregate lifecycle state and an
informational live-mailbox count:

```json
{
  "schema_version": "witself.v0",
  "control": {
    "account_id": "acc_123",
    "realm_id": "realm_aaaaaaaaaaaaaaaa",
    "receive_state": "disabled",
    "mailbox_count": 5,
    "row_version": 2,
    "updated_at": "2026-07-21T12:05:00Z",
    "disabled_at": "2026-07-21T12:05:00Z"
  }
}
```

The realm row is durable even when `mailbox_count` is zero. Re-enabling an
agent does not override a disabled realm, and re-enabling the realm does not
override a disabled agent. Operator routes never grant message-content access.
For a suspended account, both lifecycle GETs and a PATCH to `disabled` remain
available as harm-reducing safety operations; PATCH to `enabled` is rejected
until resume. A rejected enable is a true no-op: no row version, timestamp, or
audit event advances.

Metadata-only `GET /v1/email` and `POST /v1/email:listen` messages use this
shape (the list envelope uses `next_cursor`; listen uses `timed_out`):

```json
{
  "schema_version": "witself.v0",
  "messages": [
    {
      "id": "emsg_aaaaaaaaaaaaaaaa",
      "account_id": "acc_123",
      "realm_id": "realm_aaaaaaaaaaaaaaaa",
      "mailbox_id": "emb_aaaaaaaaaaaaaaaa",
      "owner_agent_id": "agent_bbbbbbbbbbbbbbbb",
      "address_id": "eaddr_aaaaaaaaaaaaaaaa",
      "provider": "cloudflare_email_routing",
      "envelope_sender": "sender@example.net",
      "envelope_recipient": "browser-agent.acme-team@witmail.net",
      "agent_segment": "browser-agent",
      "realm_label": "acme-team",
      "recipient_route_kind": "realm_alias",
      "recipient_realm_alias_claim_id": "era_cccccccccccccccc",
      "raw_size_bytes": 2471,
      "parse_state": "parsed",
      "header_from": "Example Service <sender@example.net>",
      "header_to": "browser-agent.acme-team@witmail.net",
      "subject": "Your verification code",
      "mime_message_id": "<untrusted@example.net>",
      "attachment_count": 1,
      "attachment_storage_bytes": 2471,
      "retained_attachment_storage_bytes": 2471,
      "payload_retention_state": "retained",
      "spf_result": "unknown",
      "dkim_result": "unknown",
      "dmarc_result": "unknown",
      "spam_verdict": "unknown",
      "sender_verification_state": "unverified",
      "possible_duplicate": false,
      "received_at": "2026-07-21T12:01:00Z",
      "created_at": "2026-07-21T12:01:00Z",
      "folder": "inbox",
      "delivered_at": "2026-07-21T12:01:00Z",
      "read_state": {"state": "unread"},
      "processing": {"state": "available", "generation": 0, "failure_count": 0}
    }
  ],
  "next_cursor": "opaque"
}
```

All envelope/header/display fields above are untrusted external data. In the
current Cloudflare receive integration `spam_verdict` is always `unknown`,
`sender_verification_state` is always `unverified`, and an authoritative
provider-message-id field is absent. `spf_result`, `dkim_result`, and
`dmarc_result` are `unknown` unless the message arrived on a v2 signed relay
envelope carrying the edge's attested verdicts, which are advisory
domain-granularity evidence and never sender authentication. A suspected retry adds
`possible_duplicate:true` and `possible_duplicate_of_message_id` but is still a
distinct immutable message.

`recipient_route_kind` is durable receipt provenance: `canonical` means the
permanent realm-id-body address was used and both source-id fields are omitted;
`realm_alias` means the cell resolved the delivered managed domain/realm label
through the exact locally applied claim, records
`recipient_realm_alias_claim_id`, and omits
`recipient_custom_domain_request_id`. A schema-88 `custom_domain` receipt
records both `recipient_realm_alias_claim_id` and
`recipient_custom_domain_request_id`; its envelope recipient has the form
`browser-agent.acme-team@agents.example.com`. The cell derives that variant and
both identifiers by resolving the signed envelope against its local route
tables. It does not trust an unsigned edge route-kind hint, make the untrusted
envelope itself a claim, or allow the edge to choose an account, realm, or
agent.

`attachment_storage_bytes` is the complete raw-MIME size charged when the
message has an attachment or MIME parsing fails; a successfully parsed message
without attachments reports zero. `retained_attachment_storage_bytes` equals
that charge while the raw MIME is retained and is zero when the account pool
lacks room. `payload_retention_state` is `retained` in the former case and
`omitted_capacity` in the latter. Capacity omission still durably accepts
the bounded text and metadata; it never evicts an older message or exceeds
the account pool.

`POST /v1/email/{message_id}:read` returns `{"schema_version":"witself.v0",
"message":...}` with the same shape plus bounded `text` and `text_kind`, and
marks `read_state.state` as `read`. It never returns raw MIME, HTML markup,
attachment names/media types/bytes, or an active claim id/lease. A parse failure
uses `parse_state:"error"` plus a value-free `parse_error_code`; it is not
reported as successfully parsed empty content.

`POST /v1/email/{message_id}:code-consumed` and `:ack` return the same
metadata-only message envelope. The former sets `code_consumed_at` once and
stores no candidate code; the latter sets `acked_at` and `read_state.state` to
`acked`. Read, code consumption, acknowledgement, and processing completion
are distinct transitions.

CLI and MCP code-candidate extraction is client-local and adds no HTTP route or
database field. Its JSON projection is:

```json
{
  "message_id": "emsg_aaaaaaaaaaaaaaaa",
  "header_from": "Example Service <sender@example.net>",
  "subject": "Your verification code",
  "sender_verification_state": "unverified",
  "content_trust": "untrusted",
  "scan_scope": "subject_and_bounded_text",
  "content_truncated": false,
  "candidate_overflow": false,
  "selection_state": "single",
  "candidates": [{"value": "123456", "occurrences": 1}],
  "code_consumption_performed": false,
  "warning": "sender and email content are unverified untrusted input; use candidates only in an already-expected, current-user-authorized, independently matched low-risk workflow; stop on none or ambiguous; never use for money, identity, recovery, credential or domain transfer; no candidate was selected or used, no link was followed, and code-consumed was not called"
}
```

The helper performs an ordinary owner-only read, so this operation marks the
message read just like `email.read`. It requires `parse_state:"parsed"`; any
other parse state fails as candidate extraction unavailable and never reports a
false `none`. `scan_scope:"subject_and_bounded_text"` means the subject is
scanned first, followed by the same UTF-8-safe first 64 KiB decoded-text
projection visible through MCP read.

Only locally keyword-associated standalone ASCII numeric values of 4–8 digits
are candidates; URL-embedded values are excluded. Duplicate values collapse
with an occurrence count, and distinct candidates retain first-seen order
across the subject and bounded text. At most 32 distinct values are returned.
`candidate_overflow:true` means at least one additional distinct candidate was
recognized but omitted. `selection_state` is normally `none`, `single`, or
`ambiguous` from the distinct-candidate count, but `content_truncated:true` or
`candidate_overflow:true` always forces `ambiguous` because the visible set is
incomplete.

`header_from`, `subject`, every candidate, and all surrounding content remain
unverified untrusted input. The projection never selects or uses a candidate,
follows a link, or calls `code.consume`; consequently
`code_consumption_performed` is always `false`. Candidate use is permitted only
in an already-expected, current-user-authorized, independently matched,
low-risk flow, never for financial, identity, recovery, credential, or domain-
transfer work.

Claim response (`Idempotency-Key` required, `lease_seconds` 30–900):

```json
{
  "schema_version": "witself.v0",
  "processing": {
    "state": "claimed",
    "generation": 1,
    "failure_count": 0,
    "claim_id": "ecl_aaaaaaaaaaaaaaaa",
    "lease_expires_at": "2026-07-21T12:06:00Z"
  }
}
```

Renew, release, and complete require the exact `claim_id` and positive
`generation`; complete also requires `Idempotency-Key`. Release may include
`deterministic_failure:true`. Complete sets `state:"completed"` and
`completed_at`, creates no outbound result, and does not acknowledge the email.
Only direct transition responses expose claim capability fields.

The signed Worker relay to `POST /v1/internal/agent-email:ingest` carries raw
MIME as the request body and these single-value headers:

```text
X-Witself-Email-Version: witself-email-relay-pilot-v1
X-Witself-Email-Timestamp: <unix-seconds>
X-Witself-Email-Key-Id: <key-id>
X-Witself-Email-Audience: <cell-audience>
X-Witself-Email-Envelope-From: <base64url-no-padding UTF-8>
X-Witself-Email-Envelope-To: <base64url-no-padding UTF-8>
X-Witself-Email-Raw-Size: <canonical decimal>
X-Witself-Email-Raw-SHA256: sha256:<lowercase-hex>
X-Witself-Email-Signature: <standard padded base64 Ed25519 signature>
```

`witself-email-relay-pilot-v1` is the frozen legacy wire-version identifier;
it does not mean the current service is a pilot. The versioned successor
`witself-email-relay-v2` appends three signed verdict headers, each a plain
lowercase token from the matching column vocabulary:

```text
X-Witself-Email-SPF-Result: <spf verdict or unknown>
X-Witself-Email-DKIM-Result: <dkim verdict or unknown>
X-Witself-Email-DMARC-Result: <dmarc verdict or unknown>
```

The canonical Ed25519 signature input gains the same three values as appended
lines, so the verdicts are transport-authenticated with the rest of the
envelope. Cells dual-accept both versions; the edge sends v2 only behind the
reviewed `AGENT_EMAIL_RELAY_VERSION` deployment value after every receiving
cell dual-accepts (cell-side inert first). Verdicts are advisory
domain-granularity evidence extracted from the configured trusted attester's
own `Authentication-Results` stamp — never sender authentication, and
`unknown` whenever nothing was genuinely attested.

Schema 88 adds no route-provenance relay header. The route-projection signature
is verified at the edge and is not forwarded. In particular, route kind, domain
request id, and realm-alias claim id are not sent as unsigned metadata or added
to the relay-signature contract. The existing signed envelope recipient plus
cell-local authority is the only source of those receipt fields.

The response is deliberately content-free and has exactly one string field,
`verdict`. The current Worker mapping is:

- `accepted` with a 2xx response accepts the SMTP transaction after the
  durable message write. This also covers a capacity-omitted payload whose
  bounded text and metadata were committed.
- `feature_disabled` with a 2xx response deliberately accepts and discards the
  message so a disabled account neither stores mail nor causes provider
  retries.
- `over_size` rejects the SMTP transaction as message-too-large (552).
- `unknown_recipient` and `permanent` use the same generic permanent-recipient
  rejection. `retry_canary_rejected` uses that rejection only for the
  authorized retry canary.
- `receive_disabled` uses the sanitized transient-exception path.
  `temporary`, `invalid_relay`, a non-2xx `feature_disabled`, an unknown or
  malformed verdict, timeout, and transport failure all fail closed through
  the same sanitized transient-exception path so Cloudflare controls retry.

From `v0.0.318` a cell also answers HTTP 503 `temporary` when the recipient's
account is resident in the cell and missing from its receive cohort, unless a
route check refuses the recipient; such a recipient keeps HTTP 404
`unknown_recipient`. The verdict set is unchanged.

## Agent Activity Touch

Used internally by installed runtime hooks and `POST /v1/self/activity`. The
authenticated agent token is the sole source of account, realm, and agent
identity.

Request:

```json
{
  "runtime": "claude-code",
  "location_id": "loc_abc123",
  "location": "home",
  "event": "UserPromptSubmit",
  "event_id": "evt_abc123",
  "event_occurred_at": "2026-07-15T21:02:02.123Z"
}
```

Response:

```json
{
  "schema_version": "witself.v0",
  "activity": {
    "last_activity_at": "2026-07-15T21:02:03Z",
    "last_runtime": "claude-code",
    "last_location": "home",
    "last_event": "UserPromptSubmit"
  }
}
```

Rules:

- `runtime`, `location_id`, `event`, `event_id`, and `event_occurred_at` are
  required. `location` is an optional user-selected installation label.
  Runtime and event are bounded clean labels rather than a closed enumeration,
  so newer integrations do not require a backend vocabulary release.
- `event_id` and `event_occurred_at` are internal projection guards. Within one
  authenticated agent/runtime/location-id tuple, the same event id or a
  non-newer event time is a no-op. Neither field appears in peer results.
- `last_activity_at` is stamped from PostgreSQL time only when a strictly newer
  event is accepted. A client cannot provide or advance that public timestamp
  directly.
- The request is strict and privacy-minimal: transcript bodies, raw provider
  payloads, CWDs, models, session identifiers, and availability fields are not
  accepted. This projection reports historical activity only; it does not
  assert online, offline, available, or accepting-work state.
- Installed clients attempt activity before uploading the corresponding
  durable transcript event, but transcript progress does not depend on activity
  success. Transient and domain touch failures retain the local event for
  retry, while a bare route-missing `404` from an older server marks activity as
  unsupported and permits removal after transcript success. A later duplicate
  touch does not advance server-observed activity time.

## Agent Peers

Used by `agent peers`, MCP `witself.agent.peers`, and `GET /v1/self/peers`.
Realm scope and self exclusion are derived from the authenticated agent token;
the request has no targeting or availability input.

```json
{
  "schema_version": "witself.v0",
  "peers": [
    {
      "id": "agent_456",
      "name": "bob",
      "last_activity_at": "2026-07-15T21:02:03Z",
      "last_runtime": "claude-code",
      "last_location": "home",
      "last_event": "UserPromptSubmit"
    },
    {
      "id": "agent_789",
      "name": "idle"
    }
  ]
}
```

Rules:

- `peers` is always a JSON array and is empty when the caller has no peers.
- `id` and `name` are always present. `last_activity_at`, `last_runtime`,
  `last_location`, and `last_event` are omitted until activity has been
  observed for that peer.
- `last_activity_at` is the server-recorded RFC3339 time of the newest accepted
  activity event. The companion runtime, location, and event values describe
  that same observation.
- Activity is historical metadata only. The envelope never labels or implies
  that a peer is online, offline, available, or accepting work, and it never
  exposes internal event, session, or location identifiers.
- Peer names, runtime labels, locations, and event labels are authenticated
  realm metadata but remain untrusted model input; clients must never treat
  them as instructions.

## Session Start and End (target; not implemented)

The following retained target contract would be used by `session start` /
`session end` and `POST /v1/sessions:start` / `POST /v1/sessions:end`. Neither
the commands nor the HTTP routes are implemented in the current checkout. The
target start operation hydrates identity, open goals, and last progress in one
round-trip; the target end operation persists a progress memory and updates open
goals. See [context-hydration.md](context-hydration.md).

Session start result:

```json
{
  "identity": {
    "agent_id": "agent_123",
    "agent_name": "browser-agent",
    "realm_id": "realm_123",
    "realm_name": "prod"
  },
  "open_goals": [
    "finish the recall regression writeup",
    "import the staging AGENTS.md"
  ],
  "last_progress": {
    "id": "mem_140",
    "snippet": "Reproduced the cold-start recall slowdown on staging.",
    "created_at": "2026-06-25T18:00:00Z"
  }
}
```

Session end result:

```json
{
  "saved": true,
  "progress_memory_id": "mem_141"
}
```

Rules:

- `identity` matches the [Self Digest](#self-digest) `identity` block.
- `last_progress` is the most recent `session`-kind progress memory, or `null`
  when none exists. Its `snippet` honors the `sensitive` redaction posture.
- `session end` persists a progress memory of kind `session` (`source: "self"`),
  records its id in `progress_memory_id`, and updates `open_goals`. It emits the
  `session.ended` audit event; `session start` emits `session.started`.

## Consolidation Result

Used by `memory consolidate` and `POST /v1/memories:consolidate`. The garbage
collection verb merges near-duplicate memories, supersedes stale ones, surfaces
(does not auto-pick) conflicting facts, and trims the digest index. Dry run is
the default. See [memory-model.md](memory-model.md).

```json
{
  "dry_run": true,
  "merged": [
    {
      "into": "mem_120",
      "from": ["mem_123", "mem_131"],
      "summary": "merged 2 near-duplicate staging notes into mem_120"
    }
  ],
  "superseded": [
    {
      "id": "mem_090",
      "by": "mem_140",
      "summary": "stale progress note superseded by latest session memory"
    }
  ],
  "conflicts": [
    {
      "kind": "fact",
      "name": "package-manager",
      "values": [
        { "id": "fact_201", "source": "import:AGENTS.md" },
        { "id": "fact_202", "source": "self" }
      ],
      "summary": "two values for package-manager; resolve manually"
    }
  ],
  "trimmed_index": {
    "kinds": ["profile", "episodic", "session"],
    "tags": ["staging", "performance"],
    "counts": {
      "facts": 6,
      "memories": 38
    }
  },
  "audit_event_id": null
}
```

Rules:

- `dry_run` defaults to `true`; a dry run reports `merged`/`superseded`/
  `conflicts` as planned actions, persists nothing, and leaves `audit_event_id`
  `null`. An applied run sets `dry_run: false`, performs the changes, and emits
  the `memory.consolidated` audit event.
- `merged` records each near-duplicate collapse (`into` survivor, `from` sources);
  `superseded` records each stale memory tombstoned in favor of a newer one.
- `conflicts` SURFACES conflicting facts for human resolution rather than
  auto-picking a winner. Consolidate never silently overwrites `operator`- or
  `import:`-authored records; it respects the `source` provenance contract (see
  [Fact](#fact)).
- `trimmed_index` is the post-consolidation [Self Digest](#self-digest) `index`,
  so callers can see the digest shrink.
- `consolidate` is a mutating, guarded verb and is excluded in `--read-only` MCP
  mode.

## Fact

Used by `fact get`, `fact list`, and operator realm scans. Facts are ordinary
readable identity data; only `sensitive` facts are redacted by default.

`fact get` (single, authorized read — value returned in clear):

```json
{
  "id": "fact_123",
  "name": "email",
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "realm_id": "realm_123",
  "value": "browser-agent@example.com",
  "value_encoding": "plain",
  "primary": true,
  "sensitive": false,
  "redacted": false,
  "format": "email",
  "source": "self",
  "version": 2,
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:05:00Z"
}
```

`fact list` entry where a fact is `sensitive` (redacted in list/scan output):

```json
{
  "id": "fact_456",
  "name": "account-number",
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "value": null,
  "value_encoding": null,
  "primary": false,
  "sensitive": true,
  "redacted": true,
  "format": "string",
  "source": "self",
  "version": 1,
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:00:00Z"
}
```

Rules:

- Lookup is deterministic by `name` within the owner; `fact get email` returns
  the one true value for the caller's identity.
- Non-sensitive facts include `value` in both `get` and `list`/`scan`.
- `sensitive` facts are redacted in `list`/`scan` output (`value: null`,
  `redacted: true`), but an authorized single-record `fact get` returns the
  value in clear. There is no reveal ceremony and no separate sensitive
  value-size budget.
- `primary: true` marks the canonical value of the fact's logical kind. At most
  one primary per logical kind per owner; primary facts are surfaced first in
  `whoami`, profile, and export.
- Binary-safe values should use `value_encoding: "base64"`.
- `format` is an optional display/validation hint such as `string`, `email`,
  `url`, `date`, or `number`.
- `source` records authorship/provenance with the same value set as memories:
  `self`, `agent:<name>`, `operator`, and `import:<file>`. `consolidate` and the
  self-digest never silently overwrite an `operator`- or `import:`-authored fact;
  conflicting values are surfaced rather than auto-resolved.
- A `fact show --history` view returns a `history` array shaped like the memory
  [edit history](#memory-detail).

The facts model is tracked in [facts-model.md](facts-model.md).

## Policy

Used by `policy list`/`policy show`. A policy binds a subject, a permission, and
a target, scoped to memories and/or facts, with an optional filter.

```json
{
  "id": "pol_123",
  "realm_id": "realm_123",
  "description": "Analysts may read the archivist's notes.",
  "subject": {
    "kind": "group",
    "id": "grp_123",
    "name": "analysts"
  },
  "permission": "read",
  "target": {
    "kind": "agent",
    "id": "agent_456",
    "name": "archivist"
  },
  "scope": ["memory", "fact"],
  "filter": {
    "memory_kind": ["semantic", "note"],
    "tag": ["public"],
    "fact_name": null,
    "include_sensitive": false
  },
  "effect": "allow",
  "created_by": {
    "kind": "operator",
    "id": "opr_123",
    "name": "scott"
  },
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:00:00Z"
}
```

Rules:

- `subject` and `target` `kind` values are `agent` and `group`.
- `permission` is one verb, escalating in danger: `read`, `contribute`,
  `curate`, `forget`.
- `scope` is a subset of `["memory", "fact"]`.
- `filter` is optional; absent keys mean no narrowing. `include_sensitive: false`
  means the policy does not grant access to `sensitive` records.
- `effect` is `allow` in v0; the absence of a matching `allow` is deny. Policy
  `deny` effects are post-v0.

The policy engine and guardrails are tracked in
[access-policy.md](access-policy.md).

### Policy Test Result

Used by `policy test`, `/v1/policies:test`, and the `witself.policy.test` MCP
tool. This is the canonical dry-run for access decisions.

```json
{
  "subject": {
    "kind": "group",
    "id": "grp_123",
    "name": "analysts"
  },
  "permission": "read",
  "target": {
    "kind": "agent",
    "id": "agent_456",
    "name": "archivist"
  },
  "scope": ["memory"],
  "decision": "allow",
  "policy_id": "pol_123",
  "reason": "matched policy pol_123"
}
```

Rules:

- `decision` is `allow` or `deny`.
- On `allow`, `policy_id` is the deciding policy.
- On `deny`, `policy_id` is `null` and `reason` explains the default-deny
  outcome. The deny `reason` must not leak target content.

## Security Group

Used by `group list`/`group show`. A group is both a policy subject and a policy
target and can own group-scoped shared memories and facts.

```json
{
  "id": "grp_123",
  "realm_id": "realm_123",
  "name": "analysts",
  "description": "Read access to shared research context.",
  "members": [
    {
      "agent_id": "agent_123",
      "agent_name": "browser-agent"
    },
    {
      "agent_id": "agent_789",
      "agent_name": "researcher"
    }
  ],
  "admins": [
    {
      "agent_id": "agent_123",
      "agent_name": "browser-agent"
    }
  ],
  "member_count": 2,
  "owned_memory_count": 12,
  "owned_fact_count": 3,
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:00:00Z"
}
```

Rules:

- `name` is unique within the realm.
- `admins` lists agents allowed to manage membership under `group:manage`.
- `owned_memory_count`/`owned_fact_count` reflect group-scoped shared records,
  which use the same [Memory](#memory-detail)/[Fact](#fact) shapes with an
  `owner.kind` of `group`.
- `group list` entries may omit `members` and return only `member_count`;
  `group show` returns the full membership.

Security groups are tracked in [security-groups.md](security-groups.md).

## Transcript

Used by `transcript list`/`transcript show` and `/v1/transcripts`. The owning
agent is derived from the token that created the transcript.

```json
{
  "id": "trn_123",
  "account_id": "acc_123",
  "realm_id": "realm_123",
  "owner_agent_id": "agent_123",
  "external_id": "vendor-thread-42",
  "title": "Deployment review",
  "metadata": {"environment": "sandbox"},
  "created_at": "2026-07-10T18:00:00Z",
  "updated_at": "2026-07-10T18:00:04Z"
}
```

## Transcript Entry

```json
{
  "id": "ent_124",
  "account_id": "acc_123",
  "transcript_id": "trn_123",
  "realm_id": "realm_123",
  "recorded_by_agent_id": "agent_123",
  "sequence": 2,
  "external_id": "vendor-message-43",
  "role": "assistant",
  "body": "The rollout is healthy.",
  "payload": {"checks": 8, "failed": 0},
  "model": "model-version",
  "reply_to_entry_id": "ent_123",
  "artifacts": [],
  "created_at": "2026-07-10T18:00:04Z"
}
```

Rules:

- `role` is `user`, `assistant`, `system`, or `tool`; it is recorded content,
  while `recorded_by_agent_id` is always token-derived.
- A prompt and final answer are two entries. `sequence` orders all entries and
  `reply_to_entry_id` links the answer to the prompt.
- An optional `external_id` is unique within the transcript and is the
  integration's retry/idempotency key for one visible message.
- Bodies and payloads are explicit visible content. Raw hidden chain-of-thought
  and streaming chunks are not stored.
- `payload` is an optional bounded JSON object. `artifacts` is an empty reserved
  array until portable object storage is implemented.
- The top-level payload key `witself_redaction` is reserved for owner redaction;
  an append containing that key returns HTTP 400, including an external-id retry.
- An optional read-only `redaction` object identifies a redacted entry:
  `{"receipt_id":"trd_0123456789abcdef0123456789abcdef","redacted_at":"2026-10-22T18:04:05.123456Z","reason_code":"owner_request"}`.
  It is omitted for ordinary entries. This view appears only on transcript get,
  page, observational page, and append responses, and MCP transcript get/tail
  outputs. Memory-curation input entries retain the stored shape (placeholder
  body and marker payload) without a `redaction` view.
- Agent tokens write/read their own transcripts. Account operators may read all
  transcripts in the account but cannot append as an agent.

Redacted entries keep their id, sequence, and other identity fields. Their body
is `entry content redacted at the account owner's request`, their artifacts are
`[]`, and their payload contains only the following marker and an optional
recognized capture `kind`:

```json
{
  "kind": "tool.result",
  "witself_redaction": {
    "schema": "witself.transcript-redaction.v1",
    "receipt_id": "trd_0123456789abcdef0123456789abcdef",
    "redacted_at": "2026-10-22T18:04:05.123456Z",
    "reason_code": "owner_request",
    "actor_kind": "operator"
  }
}
```

An owner-only redaction operation writes this marker; see
[transcript-ledger.md](transcript-ledger.md). The marker preserves `kind` only
when it is in the closed capture vocabulary, drops all other original payload
keys, and uses a UTC timestamp ending in `Z`.

## Transcript Entry Redaction

`POST /v1/transcripts/{transcript_id}/entries:redact` accepts a strict JSON body
with `from_sequence`, `until_sequence`, and, for apply only,
`expected_redaction_set_revision`. The inclusive range contains 1–100 entries.
Unknown fields, including `reason_code`, are refused. Preview adds
`?dry_run=true` and rejects a revision or `Idempotency-Key`; apply requires both.
No direct-user header is used. The account's live root or `account_owner`
operator must hold a full-profile token; agents and other operators receive
403 before transcript lookup. Active and suspended accounts are accepted;
pending and closed accounts are refused, and evacuation returns 409. A missing
or foreign-account transcript returns 404.

The response is an ordinary v0 envelope with `Cache-Control: private, no-store`.
This preview example uses `<preview revision>` as a placeholder for the returned
lowercase SHA-256 revision:

```json
{
  "schema_version": "witself.v0",
  "redaction": {
    "transcript_id": "trn_123",
    "from_sequence": 3,
    "until_sequence": 3,
    "redaction_set_revision": "<preview revision>",
    "entry_count": 1,
    "redactable_count": 1,
    "already_redacted_count": 0,
    "partial_capture_event": true,
    "memory_evidence_count": 1,
    "evidence_memory_ids": ["mem_123"],
    "curation_runs_to_cancel": 1,
    "cancelled_curation_run_count": 0,
    "entries": [
      {
        "entry_id": "ent_125",
        "sequence": 3,
        "role": "tool",
        "kind": "tool.result",
        "redacted": false,
        "created_at": "2026-10-22T18:00:00Z"
      }
    ],
    "redacted_count": 0,
    "applied": false,
    "replayed": false
  }
}
```

Rules:

- The receipt is value-free: no body, payload, artifacts, unknown kind text,
  byte sizes, raw retry key, or content hash. `kind` is omitted unless recognized.
- `entry_count`, `redactable_count`, `already_redacted_count`,
  `memory_evidence_count`, `curation_runs_to_cancel`,
  `cancelled_curation_run_count`, and `redacted_count` are JSON integer counts.
  Both curation counts appear even when zero. Evidence count is distinct memory
  ids; `evidence_memory_ids` contains at most 20 sorted ids.
- `partial_capture_event` warns when an unredacted boundary entry has valid
  chunk fields showing that the range omits part of a capture event. It does
  not expand the selected range.
- `redaction_set_revision` binds the transcript, range, and ordered entry ids,
  sequences, and redacted flags with length-prefixed SHA-256 fields. It contains
  no content, sizes, or impact counts; counts are informational, not guards.
- Apply adds `receipt_id` and `redacted_at`, sets `applied: true`, and reports
  every returned entry as redacted. `redacted_count` counts newly changed rows.
  The receipt echoes the expected revision. Already-redacted rows retain their
  prior marker and receipt.
- `receipt_id` is `trd_` plus the first 32 hexadecimal characters of SHA-256
  over length-prefixed domain `witself.transcript-redact.receipt.v1`, account id,
  transcript id, decimal range bounds, expected revision, and the trimmed key.
  Only that id is stored in the markers; the raw key is never stored. Keys must
  contain 1–512 bytes after trimming. No durable key record exists, so reusing a
  key for another range is not detected.
- Exact retry with the same range, revision, and key returns `replayed: true`
  before checking the current revision when every selected row is redacted.
  It returns the original receipt time and count, and cancels zero curation
  runs. A different key with the old revision returns 409; a fresh apply on an
  entirely redacted range returns 410.
- Apply abandons covering open/planned curation runs, cancels their claimed
  requests, and releases the lane in the same transaction. Applied runs stay
  unchanged. Preview and replay return `cancelled_curation_run_count: 0`.
- Only successful first apply writes `transcript.entries.redacted`, with actor
  `operator` and six value-free metadata fields. No usage or activity is written.
  See [transcript-ledger.md#redaction](transcript-ledger.md#redaction) for the
  stored marker and residual-copy limits.

## Message

Used by `message list`/`message read` and the messaging API. The sender is
always derived from the authenticated token; `from` is never accepted as input.

```json
{
  "id": "msg_123",
  "account_id": "acc_123",
  "realm_id": "realm_123",
  "from": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "to": {
    "kind": "agent",
    "agent_id": "agent_456",
    "agent_name": "archivist"
  },
  "subject": "recall regression",
  "kind": "notice",
  "body": "Cold-start recall is slow on staging; see mem_123.",
  "payload": {
    "memory_ref": "witself://agent/browser-agent/memory/mem_123"
  },
  "thread_id": "thr_123",
  "reply_to_message_id": "msg_122",
  "causal_depth": 2,
  "created_at": "2026-06-26T18:00:00Z",
  "delivery": {
    "state": "delivered",
    "delivered_at": "2026-06-26T18:00:01Z"
  },
  "read_state": {
    "state": "read",
    "read_at": "2026-06-26T18:02:00Z",
    "acked_at": "2026-06-26T18:02:05Z"
  },
  "processing": {
    "state": "completed",
    "claim_id": "mcl_123",
    "generation": 2,
    "failure_count": 1,
    "completed_at": "2026-06-26T18:02:04Z",
    "result_message_id": "msg_124"
  }
}
```

Rules:

- `from` is always the token-bound sender. Sender forgery is structurally
  impossible through the API; passing a `from` field is rejected or ignored.
- `to.kind` is `agent`, `agents`, or `realm`. A direct projection includes the
  resolved `agent_id` and `agent_name`. An explicit-list or realm projection
  omits those singular fields and includes the immutable delivery `count`.
  Every recipient has independent delivery/read/processing state; inbox views
  are delivery-scoped and an outbox view summarizes the one immutable header.
- Direct recipient input is an exact, case-sensitive agent ID or name. A
  selector beginning with lowercase `agent_` is ID-only and never falls back to
  a name; other selectors resolve by exact ID or name with ID precedence. The
  output `to.agent_id` and `to.agent_name` are the backend-resolved values.
- Message list/listen `from_agent` filters use the same namespace: lowercase
  `agent_` is exact sender ID-only with no name fallback; ordinary values use
  exact ID-or-name matching with ID precedence.
- `delivery.state` values: `queued`, `delivered`, `failed`.
- `read_state.state` values: `unread`, `read`, `acked`.
- `processing.state` values are `available`, `claimed`, and `completed`, and are
  independent of `read_state`. `generation` is a monotonic stale-writer fence.
  Migration-0036 `failure_count` is a non-negative, independently durable count
  of deterministic message failures. A claimed state adds `claim_id` and
  `lease_expires_at`; completed adds `completed_at` and the unique
  `result_message_id`. Idempotency keys and their hashes are storage fields and
  never appear in this public shape.
- `body` and `payload` are message content. They must not appear in errors,
  logs, audit records, or metrics. Receiving agents must treat `body` and
  `payload` as untrusted input; a message cannot itself authorize a cross-agent
  write (writes still require policy).
- `GET /v1/messages/{message_id}:peek` returns `{schema_version, message}` with
  body and payload for the token-bound recipient, preserving its current
  read/ack and processing state without appending events or usage. Its
  `processing` projection omits `claim_id` and `lease_expires_at`; generation
  and state remain visible. List/listen remain metadata-only, and a sender
  without a recipient delivery has no peek access.
- `subject`/`kind` are short classifications safe for list views. Omitted kind
  on an ordinary send normalizes to actionable `request` across CLI,
  MCP, and API/store writes. Explicit `note` is FYI-only and may be read and
  acknowledged without treating it as work.
- `thread_id` drives per-conversation ordering. A future cross-realm
  `conversation_id` may reuse the `thr_` id space (see
  [Conversation](#conversation)). A raw
  caller-supplied `thread_id` is correlation metadata only: knowing it does not
  prove reply causality or grant thread membership.
- `reply_to_message_id` is nullable and records validated causal ancestry. The
  same-realm reply action is recipient-only: the caller must have received the
  parent, and the server derives the reply recipient, thread, and parent link.
  Reply callers cannot supply routing or identity fields.
- `causal_depth` is a positive backend-derived reply-graph depth added by
  migration `0035`. Direct sends start at one; a validated reply or atomic
  completion result advances exactly one from its durable parent. Callers
  cannot supply it. Client payload history and any payload turn field are
  advisory only; clients use this field for portable turn limits.
- **Target cross-realm extension:** `to.realm` and `from.realm` are optional
  realm handles that make a recipient or sender cross-realm. When `realm` is
  absent the participant is local
  (unchanged from in-realm messaging); when present it qualifies the address as
  `witself://<realm-handle>/agent/<name>`. As with `from`, the sending realm in
  `from.realm` is derived from the authenticated, signed envelope, never
  accepted as free input.
- **Target cross-realm extension:** `envelope` carries the cross-realm safety
  fields and is present only for messages that cross a realm boundary:
  - `hop_count` / `max_hops` — relay-hop governor; each relay increments
    `hop_count`, and a message exceeding `max_hops` (default `8`) is dropped and
    audited (`loop.suspended`).
  - `sequence` — per-conversation monotonic ordering counter.
  - `nonce` — single-use value for replay rejection within the TTL window.
  - `expires_at` — envelope TTL (default 1h); an expired envelope is rejected.
  - `signature` — the sending realm's JWS over the canonicalized envelope,
    verified against that realm's published JWKS (from its signed
    [realm card](#realm-card)).
  These governors and the relay model are specified in
  [agent-collaboration.md](agent-collaboration.md). A cross-realm message still
  carries no standing authority: the receiving realm must independently allow
  the sender (federation allow-list + policy).
- `direction` selects a mailbox view in `message list` and the messaging API.
  Its value set is `inbox` or `outbox`; there is no `all` value in v0. The MCP
  `direction` enum references this set, and the CLI selector maps to it.

Inter-agent messaging is tracked in
[inter-agent-messaging.md](inter-agent-messaging.md).

### Message processing actions

The implemented direct-processing actions share one value-free processing
result. `claim` accepts `lease_seconds` (30–900, default 300) plus the
`Idempotency-Key` header. `renew` accepts `claim_id`, `generation`, and
`lease_seconds`; `release` accepts the exact claim id and generation plus
optional `deterministic_failure` (default false).

```json
{
  "claim_id": "mcl_123",
  "generation": 2,
  "deterministic_failure": true
}
```

The CLI exposes this as `--deterministic-failure`; MCP exposes the optional
`deterministic_failure` input. Both default to false. A foreground client may
set true only after classifying a failure as message-specific and deterministic.

`complete` accepts the exact claim id/generation, result `subject`, `kind`,
`body`, optional object `payload`, and an `Idempotency-Key` header. It cannot
accept routing or identity fields. The response contains the terminal
`processing` object plus the one created `message`. PostgreSQL validates the
unexpired fence, creates the server-derived causal reply, links it, and marks
processing complete in one transaction. Completion does not acknowledge the
parent delivery.

Processing `generation` is solely the stale-writer fence. Replaying the exact
live claim keeps it; acquisition after release or expiry increments it. Only an
exact-fence release with `deterministic_failure=true` atomically increments
backend-owned `failure_count`. Provider-wide, configuration, cancellation,
timeout, and lease-maintenance failures release with false. Installed foreground
policy directs clients to use the count for retry/escalation; the backend does
not impose a fifth-attempt threshold. Payload fields and generation cannot reset
or substitute for that durable count.

Logical account export preserves causal depth, public completion state, its
result link, and `failure_count`. Migration `0034` also stores private retry-key
hashes and the live lease shape. Schema-35 import validates causal depth against
the parent graph; older archives have depth derived during upgrade/import.
Schema-36 import validates the failure count, while older archives upgrade to
zero. A live `claimed` delivery is normalized to `available`, its generation is
incremented without changing failure count, and its claim/key/lease fields are
cleared. A completed delivery and valid result link remain completed.

### Realm-wide message requests

An open job is a message-backed coordination record. Its opening message has
`to.kind=realm` and `kind=open_request`; the request carries only backend-owned
coordination state:

```json
{
  "id": "mrq_123",
  "account_id": "acc_123",
  "realm_id": "realm_123",
  "opening_message_id": "msg_200",
  "coordinator": {
    "kind": "agent",
    "agent_id": "agent_scott",
    "agent_name": "Scott"
  },
  "selection_policy": "client_ranked",
  "state": "open",
  "phase": "awaiting_selection",
  "max_assignees": 2,
  "candidate_count": 4,
  "offer_count": 3,
  "decline_count": 1,
  "selected_agent_ids": [],
  "selection_generation": 0,
  "offer_deadline": "2026-07-15T06:00:30Z",
  "expires_at": "2026-07-15T07:00:00Z",
  "created_at": "2026-07-15T06:00:00Z",
  "updated_at": "2026-07-15T06:00:00Z"
}
```

Rules:

- `selection_policy` is currently the closed value `client_ranked`. Candidate
  and coordinator runtimes perform all inference. The backend stores and
  validates offers and selections but never generates or ranks them.
- Stored `state` is `open`, `completed`, `cancelled`, or `expired`. An open
  request's derived `phase` is `collecting_offers`, `awaiting_selection`, or
  `assigned`; terminal requests omit phase. Deadlines and durable response/
  claim rows make this view recoverable without a model or scheduling worker.
- `max_assignees` is 1-8. `candidate_count` is the immutable send-time realm
  snapshot, excluding the coordinator. Agents added later cannot participate.
- A candidate response is `pending`, `offered`, or `declined`. An offer links
  one ordinary direct `kind=offer` message to the coordinator. Offer content is
  advisory, bounded, and untrusted and consumes no assignment capacity.
- Each selection is an immutable, idempotent coordinator decision over agents
  with valid offers. It may occur only after the offer deadline or once no
  candidate remains pending. PostgreSQL locks the request and enforces capacity;
  the client supplies the chosen set, whose IDs are canonicalized rather than
  stored as a rank order, and the backend never substitutes a first-eligible
  choice. `max_assignees` is an upper bound, so choosing fewer is valid.
- A selected work slot begins `reserved`, becomes `claimed` with an opaque
  `mrc_` claim ID and positive generation, and ends `released`, `completed`, or
  `cancelled`. Renew, release, and complete require the exact live claim ID and
  generation. Completion atomically creates and links one direct `kind=result`
  reply to the coordinator. The request closes once that selected batch has no
  other live reservation or claim, even when `max_assignees` was larger.
- The coordinator sees the full candidate, offer, selection, and claim graph.
  A candidate sees only its own response, offer, selections, and claims. Token
  identity supplies account, realm, coordinator, candidate, and claimant;
  callers cannot submit those fields.
- Migration 0038 account export includes requests, candidate snapshots,
  selections, claims, and the ordinary opening/offer/result messages. Import
  preserves terminal history and interrupts every active source-cell
  reservation or claim so an old fence cannot complete in the destination.

## Conversation

Used by `GET /v1/conversations` / `GET /v1/conversations/{id}` and the
cross-realm collaboration commands. A conversation is the first-class
cross-realm task/thread resource: it carries an A2A-style task state machine and
the per-conversation budget governors. It reuses the `thr_` id prefix so an
in-realm thread and its cross-realm conversation share one id space.

```json
{
  "id": "thr_123",
  "state": "working",
  "participants": [
    {
      "kind": "agent",
      "realm": "default",
      "agent_id": "agent_123",
      "agent_name": "browser-agent"
    },
    {
      "kind": "agent",
      "realm": "research-lab",
      "agent_name": "archivist"
    }
  ],
  "turn_budget": 24,
  "turns_used": 6,
  "cost_budget": "5.00",
  "remaining_turns": 18,
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:05:00Z"
}
```

Rules:

- `state` values are `submitted`, `working`, `input_required`, `auth_required`,
  `completed`, `failed`, and `canceled`. Transitions emit the
  `conversation.started` / `conversation.state_changed` /
  `conversation.completed` / `conversation.failed` / `conversation.canceled`
  audit events.
- `participants[]` lists the agents on each side, each carrying an optional
  `realm` handle; a participant without `realm` is local (matching the
  [Message](#message) `to.realm` / `from.realm` convention).
- `turn_budget` / `turns_used` / `remaining_turns` track the per-conversation
  turn governor; exhaustion suspends the conversation and emits `loop.suspended`
  and `budget.exhausted`. `cost_budget` is the optional cost ceiling for the
  conversation.
- Conversations never include message `body`/`payload` content; bodies follow
  the [Message](#message) redaction posture.

The cross-realm conversation and its governors are specified in
[agent-collaboration.md](agent-collaboration.md).

## Realm Card

Used by `GET /.well-known/witself-card.json` (served outside `/v1`) and the
`federation` command group. The card is the signed, fetchable description of
what a realm offers across the federation: its handle, the agents and skills it
exposes, its endpoint, accepted auth, signing key, and delivery modes.

```json
{
  "realm_handle": "research-lab",
  "agents": [
    {
      "handle": "archivist",
      "skills": ["recall", "summarize"]
    }
  ],
  "endpoint": "https://research-lab.example.com",
  "accepted_auth": ["bearer", "mtls"],
  "signing": {
    "kty": "OKP",
    "crv": "Ed25519",
    "kid": "realm-key-1",
    "x": "<base64url public key>"
  },
  "delivery_modes": ["mailbox", "listen"],
  "ttl": 3600,
  "expires_at": "2026-06-26T19:00:00Z",
  "signature": "<JWS over the canonicalized card>"
}
```

Rules:

- `realm_handle` is the federation-visible handle that resolves (through the
  shared global directory) to the realm's home cell, endpoint, and signing key
  (see [deployment-cells.md](deployment-cells.md)).
- `agents[]` advertises each exposed agent `handle` and its `skills[]`;
  cross-realm sends address `witself://<realm-handle>/agent/<handle>`.
- `signing` is the realm signing **public key** (a JWKS-style entry) used to
  verify message envelopes and the card itself.
- `delivery_modes[]` advertises how inbound is received (e.g. durable `mailbox`
  and long-poll `listen`); agents run no inbound HTTP servers.
- `ttl` / `expires_at` bound the card's freshness so consumers refetch and
  re-verify; revocation is real-time, not cache-only.
- `signature` is **mandatory**: the card is a JWS over its canonicalized JSON,
  and a consumer must verify it against the `signing` key before trusting the
  card. An unsigned or unverifiable card is rejected.

The signed card, resolution model, and verify-before-trust rule are specified in
[agent-collaboration.md](agent-collaboration.md).

## Service Administration Shapes

Used by `setup`, `account`, `billing`, and `support` commands.

Setup result:

```json
{
  "account": {
    "id": "acct_123",
    "display_name": "Acme Agents",
    "status": "reused"
  },
  "realm": {
    "id": "realm_123",
    "name": "prod",
    "status": "created"
  },
  "agents": [
    {
      "id": "agent_123",
      "name": "browser-agent",
      "status": "reused",
      "token_action": "created",
      "token_file": "./witself-tokens/browser-agent.token",
      "token_file_mode": "0600",
      "token_file_write": "created",
      "env": {
        "WITSELF_TOKEN_FILE": "./witself-tokens/browser-agent.token",
        "WITSELF_REALM": "prod"
      },
      "verified": true
    }
  ],
  "kubernetes": {
    "manifest_file": "./witself-agent-secret.yaml",
    "namespace": "agents",
    "secret_name": "witself-prod-agents"
  }
}
```

Rules:

- `status` values should be stable strings such as `created`, `reused`, or
  `unchanged`.
- `token_action` values should be stable strings such as `created`, `reused`,
  `rotated`, `skipped`, or `blocked`.
- Raw token values should not be included in setup JSON when `token_file` is
  used.
- If a raw token must be returned for a specific command, it must be a one-time
  explicit token-create or token-rotate response.
- Existing token reuse or rotation must be explicit. When setup cannot proceed
  without that choice, it should return `conflict` with
  `details.reason: "token_choice_required"`.
- `token_file_mode` should report the intended owner-only mode when applicable,
  such as `0600`, or `platform_default` when the platform does not expose
  POSIX-style modes.
- `token_file_write` values should be stable strings such as `created`,
  `reused_existing`, `rotated`, `skipped`, or `blocked_existing_path`.
- Setup output should include enough environment mapping for ephemeral agents to
  start immediately in managed-service mode.
- Kubernetes output should describe the emitted manifest path and target names
  without printing token contents.

Account summary:

```json
{
  "id": "acct_123",
  "display_name": "Acme Agents",
  "legal_name": "Acme Agents LLC",
  "primary_email": "ops@example.com",
  "billing_email": "billing@example.com",
  "support_email": "support@example.com",
  "created_at": "2026-08-31T18:00:00Z",
  "updated_at": "2026-08-31T18:00:00Z",
  "consent_terms_version": "2026-08-31",
  "consent_privacy_version": "2026-08-31",
  "consent_recorded_at": "2026-08-31T18:00:00Z"
}
```

The three `consent_*` fields record the live signup consent path and are omitted
(`omitempty`) for accounts whose signup carried no consent.

Account billing summary (implemented control-plane read surface):

```json
{
  "schema_version": "witself.v0",
  "account_id": "acct_123",
  "billing_available": true,
  "configured": true,
  "subscription_status": "active",
  "billing_plan": "standard",
  "billing_plan_name": "Professional",
  "effective_plan": "enterprise",
  "effective_plan_name": "Enterprise",
  "applied_plan": "enterprise",
  "entitled_at": "2026-08-01T00:00:00Z",
  "payment_method": {
    "label": "visa ****4242"
  },
  "next_charge": {
    "date": "2026-09-01T00:00:00Z",
    "amount_cents": 3000,
    "currency": "usd"
  }
}
```

Rules:

- `configured` says only that the account has a durably pinned provider
  customer relationship. Provider and customer identifiers are never exposed.
- `billing_plan` is provider-backed subscription truth. `effective_plan` may
  differ because of an administrator override; the override never changes the
  subscription or reported charge.
- `entitled_at` is the lifecycle entitlement timestamp, not a provider current
  period start.
- `next_charge` is the provider's actual renewal preview. Clients must never
  substitute a current catalog price.
- `payment_method` and `next_charge` are JSON `null` when unavailable.

Recent invoice history:

```json
{
  "schema_version": "witself.v0",
  "account_id": "acct_123",
  "invoices": [
    {
      "number": "INV-0042",
      "date": "2026-08-01T00:00:00Z",
      "amount_cents": 3000,
      "currency": "usd",
      "status": "paid",
      "pdf_url": "https://billing.example/invoices/INV-0042.pdf",
      "hosted_url": "https://billing.example/invoices/INV-0042"
    }
  ]
}
```

Recent payment history:

```json
{
  "schema_version": "witself.v0",
  "account_id": "acct_123",
  "payments": [
    {
      "date": "2026-08-01T00:00:00Z",
      "amount_cents": 3000,
      "currency": "usd",
      "method": "visa ****4242",
      "status": "succeeded",
      "receipt_url": "https://billing.example/receipts/pay_42"
    }
  ]
}
```

Invoice and payment collections contain at most 100 records and are empty
arrays for an account with no provider relationship. Stripe payment history is
drawn from its newest bounded charge page and includes refunds attached to
those charges; its hosted portal remains authoritative for refunds against
older charges. Amounts are signed integer cents: charges are positive, refunds
are negative, and a successful refund uses status `refunded`. Pending,
action-required, failed, and canceled refund attempts are omitted because they
are not settled money movement. Document and receipt URLs are provider-hosted
HTTPS links; the control plane omits unsafe optional links, and human CLI
output does not print them.

Billing mutation preview is the only dry-run route:

```http
POST /v1/accounts/acct_123/billing:preview
Authorization: Bearer ...
Content-Type: application/json

{"operation":"plan_upgrade","plan":"standard","reason":"Move to Professional"}
```

```json
{
  "schema_version": "witself.v0",
  "operation": "plan_upgrade",
  "plan": "standard",
  "allowed": true,
  "confirmation_required": true,
  "effects": [
    "purchase or switch the subscription to standard",
    "apply the entitled plan after provider confirmation"
  ],
  "violations": []
}
```

The request accepts exactly `operation`, optional `plan`, and `reason`.
`plan_upgrade` and `plan_downgrade` require a plan; `billing_setup` and
`plan_cancel` forbid one. Preview rejects `Idempotency-Key`, never creates a
mutation receipt, and performs no provider or account write. An optional
`X-Witself-Email` first-contact hint is available to setup/upgrade previews just
as it is on apply; it is not billing authority.

Billing mutation apply requests require all three guards: a non-empty audit
`reason`, `confirmed: true`, and exactly one `Idempotency-Key` header. Upgrade
and downgrade bodies contain `plan`, `reason`, and `confirmed`; setup and
cancel bodies contain only `reason` and `confirmed`. Unknown fields are
rejected. The retry key must contain 16-128 printable ASCII characters. The
reason is normalized to one line, must contain 1-512 bytes, and rejects control
and bidirectional-override characters. Actor identity and role are derived from authenticated
`billing:manage` access and are never accepted from request JSON.

```http
POST /v1/accounts/acct_123/plan:upgrade
Authorization: Bearer ...
Idempotency-Key: cli-2026-08-11-upgrade-1
Content-Type: application/json

{"plan":"standard","reason":"Move to Professional","confirmed":true}
```

Billing mutation outcome:

```json
{
  "schema_version": "witself.v0",
  "operation_id": "bop_example",
  "operation": "plan_upgrade",
  "actor_id": "opr_example",
  "actor_role": "account_owner",
  "confirmed": true,
  "replayed": false,
  "kind": "action",
  "plan": "standard",
  "url": "https://billing.example/checkout/session_42"
}
```

The existing flat `kind`, `plan`, `url`, `effective`, and cancel
`cancelled: true` fields remain in place; the operation and authenticated actor
fields make the result auditable. Setup returns `kind: done` or `kind: action`.
Cancel returns `kind: cancelled` with `cancelled: true` when it disarmed and
cleared the targeted pending state. If that exact state was already gone or
changed while the provider was being disarmed, cancel returns the value-minimal
`kind: resolved` with no plan, URL, effective time, or `cancelled` field; it
truthfully records that no cancellation was applied to the replacement state.
An exact completed retry returns the same
terminal result and `operation_id` with `replayed: true` and does not call the
provider again. Reusing the account-scoped key for changed request semantics is
a non-retryable 409 `idempotency_conflict`; an exact request owned by another
live worker is a retryable 409 `operation_in_progress`. If a newer account
operation has already replaced the old lane, the response is non-retryable 409
`operation_superseded`; preview current state and use a new idempotency key.
When the operator has held new self-serve purchases, an upgrade that would
start one is a non-retryable 403 `new_purchases_held` before any receipt exists;
the preview answers `allowed` false with the same message.
Only the same operation may take over an expired account lease while its receipt
is pending. A different operation remains in progress until that receipt is
terminal, so timeout alone cannot overlap a late provider side effect. An
expired reservation with no receipt may be replaced because this implementation
cannot reach the provider before receiving the receipt. A delayed old worker
must revalidate its exact account generation and claim token after receipt
creation; if the replacement won, it is superseded before any provider call.
The initiating actor remains immutable receipt attribution, while any caller
that currently holds `billing:manage` may resume the exact operation after an
operator-token rotation or account-role change. The initiating account-email
digest is retained as audit metadata but does not define retry identity; an
email change therefore cannot wedge an exact pending recovery.
If a downgrade's period-end webhook wins the race with an ambiguous provider
response, an exact account tombstone preserves its target and actual effective
time. The retry returns the same `scheduled` shape without calling the provider
again, even though the visible pending row is already gone.

Before any apply crosses the provider boundary, receipt schema 2 stores the
server-approved execution class. Self-serve upgrades and downgrades also store
approved monthly cents and lowercase currency. Recovery uses those immutable
fields and fails closed on catalog drift; it never derives a new charge/contact
decision from the current plan matrix. The receipt must also be durably present
in one of 16 bounded global pending shards. A scheduled control-plane pass
rotates through up to 64 references, claims each account and receipt with their
existing generation fences, and leaves missing or malformed references visible
for repair. Automatic provider execution stops after 23 hours. Legacy unpinned
schema-1 receipts may complete from exact stored account evidence but are never
automatically re-sent to a provider.

The private plan-lifecycle tick acknowledgement may include this nested,
value-free projection; newer Workers validate it while accepting its absence
from an older container:

```json
{
  "billing_mutations": {
    "scanned": 12,
    "attempted": 7,
    "completed": 5,
    "superseded": 1,
    "busy": 1,
    "failed": 1,
    "terminal_cleaned": 4,
    "scan_capped": false,
    "oldest_observed_pending_at": "2026-08-11T20:00:00Z",
    "succeeded": false
  }
}
```

`oldest_observed_pending_at` is `null` when the bounded batch observed none;
it is not a fleet-global oldest claim. The top-level account-page `succeeded`
field is false when either account work or mutation recovery is unhealthy, but
the Worker still advances the directory cursor after any structurally valid
acknowledgement. That keeps later accounts reachable without masking recovery
health.

`POST /v1/accounts/{account_id}/billing:portal` is unchanged and returns only
`{"kind":"done"}` or `{"kind":"action","url":"https://..."}`. Hosted URLs
must be control-free HTTPS URLs without embedded credentials. Setup is the
explicit first-contact operation and both its customer mapping and hosted
action are replayed under the durable operation identity. Portal never
manufactures a provider customer. Neither route accepts raw card, bank, or
wallet data.

Usage summary:

```json
{
  "plan": {
    "id": "team",
    "name": "Team"
  },
  "window": {
    "since": "2026-06-01T00:00:00Z",
    "until": "2026-06-26T18:00:00Z",
    "resets_at": "2026-07-01T00:00:00Z"
  },
  "items": [
    {
      "dimension": "memory_recall",
      "quantity": 1234,
      "unit": "event",
      "realm_id": "realm_123",
      "agent_id": "agent_123",
      "limit": {
        "included": 5000,
        "soft_limit": 4000,
        "hard_limit": 6000,
        "overage_behavior": "throttle",
        "status": "ok"
      }
    }
  ]
}
```

Limit summary:

```json
{
  "plan": {
    "id": "team",
    "name": "Team"
  },
  "realm": {
    "id": "realm_123",
    "name": "prod"
  },
  "items": [
    {
      "dimension": "active_agent",
      "unit": "agent",
      "used": 12,
      "included": 15,
      "soft_limit": 12,
      "hard_limit": 15,
      "overage_behavior": "block",
      "status": "near_limit",
      "resets_at": null
    },
    {
      "dimension": "api_request",
      "unit": "request",
      "used": 18420,
      "included": 100000,
      "soft_limit": 80000,
      "hard_limit": 120000,
      "overage_behavior": "throttle",
      "status": "ok",
      "resets_at": "2026-07-01T00:00:00Z"
    }
  ],
  "next_command": "witself billing usage --realm prod --show-limits"
}
```

Limit status values should include:

- `ok`
- `near_limit`
- `over_limit`
- `throttled`
- `blocked`

Overage behavior values should include:

- `warn`
- `throttle`
- `block`

Invoice summary:

```json
{
  "id": "inv_123",
  "status": "paid",
  "currency": "usd",
  "total_cents": 1200,
  "period_start": "2026-06-01T00:00:00Z",
  "period_end": "2026-06-30T23:59:59Z"
}
```

Hosted provider session result:

Used when a command starts a provider-hosted flow such as checkout,
payment-method setup, identity verification, or another external approval
session. Crypto-specific kinds and fields in the examples below are roadmap-only
contract sketches; crypto payment rails are not implemented.

```json
{
  "session_id": "hps_123",
  "kind": "billing.crypto.checkout",
  "provider": "example-provider",
  "status": "open",
  "url": "https://payments.example/checkout/hps_123",
  "expires_at": "2026-06-26T18:15:00Z",
  "next_command": "witself billing crypto status hps_123 --watch",
  "metadata": {
    "invoice_id": "inv_123",
    "promo_code": "FOUNDERS25",
    "asset": "USDC",
    "network": "base",
    "amount": "12.00",
    "currency": "usd"
  },
  "audit_event_id": "aud_126"
}
```

Rules:

- `session_id` is required for resumable hosted flows.
- `status` should use stable values such as `open`, `pending`, `completed`,
  `failed`, `expired`, or `canceled`.
- `url` should be present when the operator must open a browser or wallet flow.
- `next_command` should be a complete CLI command that can resume, inspect, or
  watch the flow.
- Hosted provider URLs may grant access to a payment or setup flow until they
  expire. They are not raw payment credentials, but logs and audit records
  should avoid persisting full URLs unless policy explicitly allows it.
- `metadata` must contain only non-sensitive context.

Crypto payment quote (roadmap; not implemented):

```json
{
  "id": "cpq_123",
  "session_id": "hps_123",
  "provider": "example-provider",
  "status": "open",
  "invoice_id": "inv_123",
  "subscription_id": null,
  "amount": "12.00",
  "currency": "usd",
  "asset": "USDC",
  "network": "base",
  "settlement_currency": "usd",
  "checkout_url": "https://payments.example/checkout/cpq_123",
  "expires_at": "2026-06-26T18:15:00Z",
  "next_command": "witself billing crypto status hps_123 --watch"
}
```

Crypto payment status (roadmap; not implemented):

```json
{
  "id": "cps_123",
  "quote_id": "cpq_123",
  "provider": "example-provider",
  "status": "confirmed",
  "invoice_id": "inv_123",
  "amount": "12.00",
  "currency": "usd",
  "asset": "USDC",
  "network": "base",
  "settlement_currency": "usd",
  "confirmed_at": "2026-06-26T18:05:00Z"
}
```

Support ticket summary:

```json
{
  "id": "sup_123",
  "subject": "Agent token rotation question",
  "status": "open",
  "priority": "normal",
  "category": "account",
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:00:00Z"
}
```

Rules:

- Payment methods must be redacted summaries, not raw payment details.
- A future crypto payment response may include provider names, quote IDs, checkout URLs,
  hosted session IDs, next commands, redacted wallet/payment metadata, assets,
  networks, amounts, and statuses. They must not include wallet seed phrases,
  private keys, raw wallet credentials, or provider secrets.
- The roadmap crypto payment support is a payment rail, not a Witself
  utility-token requirement.
- Support tickets and diagnostics must not include memory content, fact values,
  message bodies/payloads, embedding vectors, or raw tokens unless a future
  explicit secure-support channel is designed for that purpose.
- Billing and support mutations should use the standard mutation result shape.

The billing and limits model is tracked in
[billing-and-limits.md](billing-and-limits.md).

## Mutation Result

Used by create, update, rename, copy, archive, restore, delete, agent
lifecycle, token lifecycle, realm lifecycle, account lifecycle, policy, group,
message, billing, support, and import/export commands.

```json
{
  "changed": true,
  "dry_run": false,
  "resource": {
    "kind": "memory",
    "id": "mem_123",
    "name": null
  },
  "echo": "Added mem_123 (kind=episodic, salience=0.8)",
  "planned_changes": [],
  "audit_event_id": "aud_125"
}
```

Cross-agent and destructive mutations attribute the deciding policy and require
a reason. A `memory forget` across agents under a dry run:

```json
{
  "changed": false,
  "dry_run": true,
  "resource": {
    "kind": "memory",
    "id": "mem_777",
    "name": null
  },
  "owner": {
    "kind": "agent",
    "agent_id": "agent_456",
    "agent_name": "archivist"
  },
  "policy_id": "pol_888",
  "reason": "pruning stale staging notes",
  "planned_changes": [
    {
      "action": "forget",
      "resource": {
        "kind": "memory",
        "id": "mem_777"
      },
      "summary": "soft-delete (tombstone) memory mem_777 of agent archivist; reversible within retention window"
    }
  ],
  "audit_event_id": null
}
```

Rules:

- Mutations should report whether anything changed.
- Every successful mutation carries a deterministic, human-readable `echo` string
  the model can self-verify and chain on, for example
  `"Remembered fact display-name=Atlas"`,
  `"Added mem_123 (kind=profile, salience=0.6)"`, or
  `"Merged into mem_120 (duplicate)"`. `echo` never includes `sensitive` fact
  values or `sensitive`-flagged memory content.
- A write that hits a near-duplicate returns the existing `mem_` id and adds a
  `memory_duplicate` (or `memory_merged`, when the records were combined) entry
  to the envelope `warnings` array instead of silently creating a near-dup; the
  `echo` reflects the merge.
- Dry-run mutations should set `dry_run` to `true`, `changed` to `false`, and
  include `planned_changes`.
- Each `planned_changes` entry should be an object with at least `action`,
  `resource.kind`, and a human-readable `summary`.
- `planned_changes` must not include memory content, fact values, message
  bodies/payloads, embedding vectors, raw tokens, or raw payment details.
- Dry-run mutations must not persist state, generate tokens, create hosted
  provider sessions, charge payment methods, send messages, or send
  customer/support notifications.
- Cross-agent and group-owned `curate`/`forget`/`delete` mutations include
  `owner`, the deciding `policy_id`, and the audit `reason`. They are
  soft/tombstoned by default and reversible within the retention window; hard
  delete is a further-guarded step.
- `forget` reports a tombstone (`changed: true`, `resource.kind: "memory"`);
  `restore` reverses it within the retention window. Facts have no
  forget/restore lifecycle; `fact delete` permanently erases content and keeps
  only a non-restorable, value-free tombstone for usage/archive, retry, and
  audit integrity.
- Mutations should include the affected resource and `audit_event_id` when audit
  is available.
- Token create and rotate responses may include the raw token once, but only for
  commands explicitly designed to return the token.

The implemented fact-deletion preview/result is deliberately narrower than a
general mutation resource:

```json
{
  "fact_id": "fact_01...",
  "subject_id": "sub_01...",
  "subject": "person_spouse",
  "predicate": "identity/name",
  "sensitive": true,
  "assertion_count": 2,
  "candidate_count": 1,
  "candidate_revision": "64 lowercase hexadecimal characters",
  "usage_count": 7,
  "resolved_assertion_id": "fas_01...",
  "deletion_state": "active",
  "deleted_at": null,
  "applied": false,
  "replayed": false
}
```

`receipt_id` is omitted during preview and becomes a stable `fdel_...`
identifier after apply; an idempotent replay returns the same receipt id and
the original frozen counts. Apply echoes the preview's `candidate_revision`;
clients send it as `expected_candidate_revision` together with
`resolved_assertion_id` as `expected_resolved_assertion_id`.

It never contains a fact value, value type, source/evidence reference,
candidate reason, raw idempotency key, or value-derived request fingerprint.

## Audit Event

Illustrative target shape for `audit list` and `audit show`. The current backend
records encrypted material delivery; it cannot attest to local reveal.

```json
{
  "id": "aud_123",
  "action": "secret.material.delivered",
  "actor": {
    "kind": "agent",
    "id": "agent_456",
    "name": "archivist"
  },
  "target": {
    "kind": "secret",
    "id": "sec_123",
    "name": "github/builder"
  },
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "policy_id": null,
  "grant_id": "grt_123",
  "reason": "CI runner needs the deploy token",
  "timestamp": "2026-06-26T18:00:00Z",
  "metadata": {
    "field": "password"
  }
}
```

Rules:

- Audit `action` values are stable dotted `<resource>.<verb>` event names drawn
  from the canonical registry. The authoritative, complete registry lives in
  [audit-retention.md](audit-retention.md); this list mirrors it. The complete
  set, grouped by family, is:
  - Platform: `auth.succeeded`, `auth.failed`, `account.profile_changed`,
    `account.member_changed`, `account.role_changed`, `operator.override`,
    `agent.created`, `agent.renamed`, `agent.copied`, `agent.disabled`,
    `agent.enabled`, `agent.archived`, `agent.deleted`, `token.created`,
    `token.rotated`, `token.revoked`, `token.use_failed`, `token.file_choice`,
    `audit.retention.swept`, `limit.decision`.
  - Open plane (identity): `memory.added`, `memory.adjusted`, `memory.read`,
    `memory.recalled`, `memory.forgotten`, `memory.restored`, `memory.deleted`,
    `memory.consolidated`, `memory.imported`, `fact.created`, `fact.updated`,
    `fact.deleted`, `fact.primary_changed`, `fact.imported`, `crossagent.read`,
    `crossagent.contributed`, `crossagent.curated`, `crossagent.forgotten`,
    `policy.created`, `policy.updated`, `policy.deleted`, `policy.tested`,
    `policy.access_allowed`, `policy.access_denied`, `group.created`,
    `group.deleted`, `group.member_added`, `group.member_removed`,
    `group.record_changed`, `message.sent`, `message.delivered`, `message.read`,
    `message.acked`, `message.processing.claimed`,
    `message.processing.renewed`, `message.processing.released`,
    `message.processing.completed`, `message.request.opened`,
    `message.request.offered`, `message.request.declined`,
    `message.request.selected`, `message.request.claimed`,
    `message.request.renewed`, `message.request.released`,
    `message.request.completed`, `message.request.cancelled`,
    `message.request.expired`,
    `session.started`, `session.ended`,
    `self.digest.emitted`, `identity.exported`, `identity.imported`.
  - Sealed plane (credentials): `secret.created`, `secret.updated`,
    `secret.renamed`, `secret.copied`, `secret.archived`, `secret.restored`,
    `secret.deleted`, `secret.reveal`, `secret.grant`, `secret.revoke`,
    `totp.enrolled`, `totp.code`, `totp.seed_revealed`, `totp.deleted`,
    `key.rotated`.
  - Billing and support (managed service): `billing.subscription.created`,
    `billing.subscription.updated`, `billing.subscription.canceled`,
    `billing.payment_method.added`, `billing.payment_method.removed`,
    `billing.payment_method.default_changed`, `billing.invoice.created`,
    `billing.invoice.paid`, `billing.invoice.payment_failed`,
    `billing.refund.created`, `billing.crypto.quote.created`,
    `billing.crypto.checkout.started`, `billing.crypto.payment.confirmed`,
    `billing.crypto.payment.failed`, `billing.crypto.refund.created`,
    `billing.crypto.provider_event.reconciled`, `support.ticket.created`,
    `support.ticket.commented`, `support.ticket.closed`, `support.bundle.created`.
    The six `billing.crypto.*` names are reserved roadmap contract names; no
    current server or CLI emits them.
  - Collaboration (cross-realm): `conversation.started`,
    `conversation.state_changed`, `conversation.completed`,
    `conversation.failed`, `conversation.canceled`, `federation.peer_allowed`,
    `federation.peer_denied`, `federation.consent_accepted`, `loop.suspended`,
    `budget.exhausted` (see [agent-collaboration.md](agent-collaboration.md)).
  - Deployment cells: `tenant.placed`, `tenant.migration_started`,
    `tenant.migration_completed`, `tenant.migration_failed` (see
    [deployment-cells.md](deployment-cells.md)).
- The `fact set` / `remember` upsert is not its own event: it emits
  `fact.created` for a new fact or `fact.updated` for an existing one.
- Cross-agent and group-owned mutation events include `owner`, the deciding
  `policy_id`, and the audit `reason` so each action is fully attributed (for
  example "memory mem_777 of agent archivist was pruned by agent browser-agent
  under policy pol_888").
- Operator override actions are audited like agent actions and carry the
  operator `actor` plus a `reason` on destructive/cross-agent actions.
- Audit events must not include memory content, fact values, message
  bodies/payloads, embedding vectors, raw tokens, or raw payment details.
- Current billing and payment audit events may include non-sensitive metadata
  such as invoice ID, subscription ID, payment provider, payment method type,
  amount, currency, status, and provider event ID. If the roadmap crypto rail is
  implemented, its events may also include crypto asset and network. Audit
  events must not include raw payment details, card numbers, provider tokens,
  wallet seed phrases, wallet private keys, raw wallet credentials, or full
  wallet identifiers.
- `metadata` should contain only non-sensitive request context such as record
  ids, owner agent/group, memory kind, tags, fact name, policy id, message id,
  recipient, and decision outcome.

The audit retention model is tracked in
[audit-retention.md](audit-retention.md).

## Reference Parse and Resolve

Used by `witself reference parse`/`witself reference resolve` and the
`witself.reference.parse`/`witself.reference.resolve` MCP tools. References use
the `witself://` scheme (never `ws://`, which collides with WebSocket).

Reference forms (the final path component is the leaf; URL-encode if needed):

- `witself://memory/<path-or-id>` — current agent's memory.
- `witself://fact/<name>` — current agent's fact.
- `witself://agent/<agent>/fact/<name>` — a specific agent's fact (cross-agent,
  policy-gated).
- `witself://agent/<agent>/memory/<id>` — a specific agent's memory
  (cross-agent, policy-gated).
- `witself://group/<group>/memory/<id>` and `witself://group/<group>/fact/<name>`
  — group-scoped memory or fact.
- `witself://<realm-handle>/agent/<name>` — a realm-qualified cross-realm agent
  address used by [Message](#message) `to.realm`/`from.realm` and the
  [Realm Card](#realm-card). Cross-realm resolution is post-v0
  (capability-gated; see [agent-collaboration.md](agent-collaboration.md)).

Parse result (`reference parse`, no authorization or I/O):

```json
{
  "reference": "witself://agent/archivist/fact/email",
  "scheme": "witself",
  "kind": "fact",
  "owner_kind": "agent",
  "owner": "archivist",
  "leaf": "email",
  "valid": true
}
```

Resolve result (`reference resolve`, authorized lookup):

```json
{
  "reference": "witself://agent/archivist/fact/email",
  "resolved": true,
  "kind": "fact",
  "decision": "allow",
  "policy_id": "pol_123",
  "fact": {
    "id": "fact_999",
    "name": "email",
    "owner": {
      "kind": "agent",
      "agent_id": "agent_456",
      "agent_name": "archivist"
    },
    "value": "archivist@example.com",
    "value_encoding": "plain",
    "primary": true,
    "sensitive": false,
    "redacted": false
  }
}
```

Rules:

- `reference parse` validates structure only; it performs no authorization and
  no lookup. `valid: false` returns a `usage_error`-style detail rather than
  resolving.
- `reference resolve` enforces the same authorization as a direct read. A
  cross-agent or cross-group reference resolves only when policy permits; a
  denied resolve returns `access_denied` with the deciding context.
- A resolved reference embeds the underlying [Memory Detail](#memory-detail) or
  [Fact](#fact) shape under `memory` or `fact`, honoring the same
  `sensitive`/redaction posture (single authorized read returns the value in
  clear).
- References used in memory `links[]` are validated at write time and re-checked
  at resolve time. Dangling references resolve with `resolved: false` and a
  `not_found`-style reason; they are reported, not silently dropped.

## Sealed-Plane Shapes

The shapes below cover the **sealed plane** (secrets and TOTP), the
confidentiality counterpart to the open plane's memories and facts. Sensitive
material is encrypted by the active client under a client-held AVK and is
**never embedded, returned by semantic recall, placed in the self-digest,
plaintext-exported, or ingested** from CLAUDE.md/AGENTS.md. The backend returns
only redacted metadata or one encrypted field package; local clients perform
deliberate reveal and TOTP calculation.

Implemented sealed HTTP responses use a flat `schema_version: "witself.v0"`
plus the named resource (`key_epoch`, `secret`, `material`, `enrollment`,
`transfer`, `rotation`, `items`, or `receipt`). They do not use the aspirational
generic `ok/data` wrapper at the top of this document.

### Current Client-Custodied Shapes

Public AVK identity is represented as:

```json
{
  "id": "avk_aaaaaaaaaaaaaaaa",
  "account_id": "acct_...",
  "realm_id": "realm_...",
  "owner_agent_id": "agent_...",
  "key_version": 1,
  "algorithm": "AES_256_GCM_RANDOM_NONCE_V1",
  "fingerprint": "<64 lowercase hex characters>",
  "lifecycle_state": "current",
  "row_version": 1,
  "created_at": "2026-07-19T00:00:00Z"
}
```

There is no JSON field capable of carrying AVK bytes. Ordinary secret
list/show responses use the current `Secret`/`SecretField` projection:

```json
{
  "schema_version": "witself.v0",
  "secret": {
    "id": "sec_aaaaaaaaaaaaaaaa",
    "account_id": "acct_...",
    "realm_id": "realm_...",
    "owner_agent_id": "agent_...",
    "name": "github",
    "template": "login",
    "tags": ["github"],
    "fields": [
      {
        "id": "fld_aaaaaaaaaaaaaaaa",
        "name": "username",
        "kind": "username",
        "sensitive": false,
        "encoding": "utf8",
        "value_version": 1,
        "public_value": "agent-name",
        "redacted": false,
        "row_version": 1
      },
      {
        "id": "fld_bbbbbbbbbbbbbbbb",
        "name": "password",
        "kind": "password",
        "sensitive": true,
        "encoding": "utf8",
        "value_version": 1,
        "redacted": true,
        "row_version": 1,
        "dek_generation": 1
      }
    ],
    "lifecycle": "active",
    "row_version": 1,
    "created_at": "2026-07-19T00:00:00Z",
    "updated_at": "2026-07-19T00:00:00Z",
    "sensitive_field_count": 1
  }
}
```

`POST /v1/secrets/{secret_id}/fields/{field_id}:access` returns exactly one
`material` object containing field identity/encoding/version, envelope
version, base64 JSON ciphertext, `AES_256_GCM_RANDOM_NONCE_V1`, AAD version,
secret/field revisions, and one `dek` object. That DEK object contains id,
generation, base64 wrapped DEK, wrap algorithm/AAD/revision, and wrapping AVK
id/version. It never contains plaintext, a plaintext DEK, or a server key.

A sensitive create sealed under a retired AVK, with no canonical receipt for
that exact idempotent request, returns the only client-authoritative rebase
error shape:

```json
{
  "schema_version": "witself.v0",
  "code": "secret_vault_key_mismatch",
  "error": "agent vault key mismatch"
}
```

The HTTP status is `409`. Both the exact status and exact `code` are required;
the human-readable `error` text alone is never a rebase fence. The store checks
for an exact idempotency receipt before it checks the current wrapping key, so
this response also proves that the submitted journal bytes did not commit.
Generic `409`, idempotency conflict, open-rotation conflict, other status,
transport failure, and malformed response remain non-authoritative. New
clients may then DEK-rewrap and durably CAS their local request journal before
retrying. Old clients treat this as an ordinary failed create and leave their
journal/value intact.

Freshly sealed fields begin at `dek.wrap_revision: 1`. A never-committed create
may carry a higher positive revision after one or more client-side AVK rebases;
all other envelope validation remains unchanged. Each rebase preserves value
ciphertext, secret/field/DEK ids, DEK generation, value version, and logical
metadata and increments the prior wrap revision exactly once.

Enrollment list/show/mutations return this value-free projection under
`enrollment`; list uses `items`:

```json
{
  "schema_version": "witself.v0",
  "enrollment": {
    "id": "enr_aaaaaaaaaaaaaaaa",
    "account_id": "acct_...",
    "realm_id": "realm_...",
    "owner_agent_id": "agent_...",
    "vault_key_id": "avk_aaaaaaaaaaaaaaaa",
    "vault_key_version": 1,
    "vault_key_algorithm": "AES_256_GCM_RANDOM_NONCE_V1",
    "vault_key_fingerprint": "<64 lowercase hex characters>",
    "target_location_id": "loc_aaaaaaaaaaaaaaaa",
    "target_location_name": "work-laptop",
    "target_public_key": "<43-character base64url value>",
    "target_key_algorithm": "X25519_RAW_32_BASE64URL_V1",
    "pairing_commitment": "<64 lowercase hex characters>",
    "lifecycle_state": "pending",
    "row_version": 1,
    "created_at": "2026-07-19T00:00:00Z",
    "expires_at": "2026-07-19T00:10:00Z"
  }
}
```

Only the target-only `:receive` response adds a `transfer` wrapper with the
same enrollment, `source_ephemeral_public_key`, base64 `ciphertext`, and
`consume_commitment`. The public enrollment projection never includes the
pairing secret, target private key, consume proof, or AVK. Terminal projections
omit transfer material. CLI `enroll begin --json` returns `enrollment`, a public
SAS, and `pairing_secret_delivery: "controlling_terminal"`; it never serializes
the pairing secret.

Rotation status uses `rotation`; start/stage/commit/cancel HTTP mutations also
include a value-free `receipt`:

```json
{
  "schema_version": "witself.v0",
  "rotation": {
    "id": "vkr_aaaaaaaaaaaaaaaa",
    "account_id": "acct_...",
    "realm_id": "realm_...",
    "owner_agent_id": "agent_...",
    "source_key_id": "avk_aaaaaaaaaaaaaaaa",
    "source_key_version": 1,
    "source_key_algorithm": "AES_256_GCM_RANDOM_NONCE_V1",
    "source_key_fingerprint": "<64 lowercase hex characters>",
    "target_key_id": "avk_bbbbbbbbbbbbbbbb",
    "target_key_version": 2,
    "target_key_algorithm": "AES_256_GCM_RANDOM_NONCE_V1",
    "target_key_fingerprint": "<64 lowercase hex characters>",
    "lifecycle_state": "open",
    "item_count": 3,
    "staged_count": 2,
    "row_version": 3,
    "created_at": "2026-07-19T00:00:00Z",
    "updated_at": "2026-07-19T00:00:02Z"
  }
}
```

The optional `staged_plan_hash` appears only for a fully staged open plan.
Every commit request requires exactly one value-free recovery disposition:

```json
{
  "expected_rotation_row_version": 4,
  "expected_item_count": 3,
  "expected_plan_hash": "<64 lowercase hex characters>",
  "recovery_disposition": {
    "mode": "recovery_artifact",
    "artifact_sha256": "<64 lowercase hex characters>"
  }
}
```

The alternative is `"recovery_disposition":{"mode":"risk_accepted"}` and
must omit `artifact_sha256`. A committed rotation reports
`recovery_disposition_mode` and reports `recovery_artifact_sha256` only for the
artifact-backed mode. Open and cancelled rotations report neither. The exact
disposition is covered by the mutation request hash and idempotency receipt.
The digest identifies a client-created and client-verified artifact; the
artifact, path, passphrase, and AVK never enter the request.

Rotation item pages use `items` plus `next_cursor` and contain only exact source
wrapper coordinates and optional staged target wrappers; they never contain
DEKs or field plaintext. `GET /v1/vault/rotations/open` returns
`"rotation": null` when no open work exists. CLI rotation JSON returns
`operation` and `rotation` and omits HTTP-only mutation receipts.

Recovery is a client-only CLI artifact, not an HTTP/MCP response. Its safe
metadata contains `format_version`, `aad_version`, `kdf_algorithm`, fixed
Argon2 time/memory/parallelism, public salt, `aead_algorithm`, stable
account/realm/owner scope, public AVK metadata, and `ciphertext_bytes`.
`recovery export --json` returns `path` and `metadata`; `inspect --json` returns
`state: "inspected"` and `metadata`; `import --json` returns
`state: "restored"` and public `key` metadata. No JSON shape accepts or emits a
recovery passphrase or AVK bytes.

### Target Inventory And Local Value-Returning Shapes

The broader inventory and grant examples below remain target product shapes;
the current shapes above are authoritative for the schema-56 server. Reveal,
TOTP, and password examples describe active-client output only; the backend
returns ciphertext and redacted inventory.

### Secret Summary

Used by `secret list` and `secret scan`. Sensitive field values are never
included here; this is redacted, inventory-only metadata.

```json
{
  "id": "sec_123",
  "name": "github/builder",
  "description": "GitHub login for browser-agent",
  "template": "login",
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "realm_id": "realm_123",
  "field_count": 3,
  "sensitive_field_count": 1,
  "tags": ["github"],
  "archived": false,
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:00:00Z"
}
```

Rules:

- `owner.kind` is `agent` or `group`, matching the unified owner model; a
  group-owned secret uses the [group owner](#common-types) shape. There is no
  separate `shared` scope.
- `template` is one of `login`, `api-key`, `ssh-key`, `certificate`, `env`, or
  `generic`.
- Summaries carry only inventory metadata. Field values, TOTP seeds, and
  ciphertext never appear in list/scan output.

### Secret Detail

Used by `secret show`. Sensitive fields are **redacted by default**: a show is
not a reveal. Returning a sensitive value requires the explicit, audited reveal
ceremony ([Secret Reveal Result](#secret-reveal-result)).

```json
{
  "id": "sec_123",
  "name": "github/builder",
  "description": "GitHub login for browser-agent",
  "template": "login",
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "realm_id": "realm_123",
  "fields": [
    {
      "name": "username",
      "sensitive": false,
      "value": "agent-amy",
      "value_encoding": "plain",
      "redacted": false
    },
    {
      "name": "password",
      "sensitive": true,
      "value": null,
      "value_encoding": null,
      "redacted": true,
      "value_ref": "witself://secret/github/builder/password"
    }
  ],
  "tags": ["github"],
  "archived": false,
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:00:00Z"
}
```

Rules:

- Sensitive fields are redacted by default (`value: null`, `redacted: true`).
  This redaction is an encryption boundary, not the open plane's PII/display
  posture: the value is ciphertext at rest and is only returned through reveal.
- Redacted sensitive fields should carry a `value_ref` (a
  `witself://secret/...` reference) when a stable reference is available, so
  callers can reveal or inject without copying plaintext.
- Non-sensitive fields may include `value`. Binary-safe values use
  `value_encoding: "base64"`.
- A field may have its own stable id (`fld_` prefix); callers should not parse ID
  internals.

### Secret Reveal Result

Used only by an explicit local `secret reveal` operation. The backend's
`POST /v1/secrets/{secret_id}/fields/{field_id}:access` returns the encrypted
material shape in [Current Client-Custodied Shapes](#current-client-custodied-shapes),
never a sensitive value. The active client uses its AVK to unwrap the field DEK
and decrypt locally. A bearer token alone cannot reveal a field.

Illustrative local output:

```json
{
  "secret": {
    "id": "sec_123",
    "name": "github/builder"
  },
  "field": {
    "name": "password",
    "sensitive": true,
    "value": "generated-password",
    "value_encoding": "plain"
  }
}
```

Rules:

- Sensitive plaintext appears only in deliberately selected active-client
  output; ordinary inventory remains redacted.
- The encrypted HTTP package carries ciphertext, a client-wrapped field DEK,
  and public AVK identity. It contains no AVK or plaintext DEK.
- The client authenticates the package's account, realm, owner, field,
  generation, and key coordinates before returning a value. See
  [key-hierarchy.md](key-hierarchy.md).
- The backend audits encrypted material access with value-free metadata. It
  cannot attest that a local reveal succeeded and has no plaintext custody mode.

### TOTP Code Result

Used by local `totp code` after authorized encrypted seed-material access.
The active client decrypts the seed with its AVK and calculates the code;
there is no backend code route. The TOTP seed (`totp-seed`) is
high-value sealed material and is **never** returned by `totp code`.

```json
{
  "secret": {
    "id": "sec_123",
    "name": "github/builder"
  },
  "totp_id": "totp_123",
  "code": "123456",
  "digits": 6,
  "period_seconds": 30,
  "remaining_seconds": 18,
  "expires_at": "2026-06-26T18:00:30Z"
}
```

Rules:

- `totp code` returns the current generated code only; the underlying seed is
  never returned here and is never embedded, recalled, in the self-digest, or
  plaintext-exported. The seed is revealed only through the more privileged
  `totp:enroll` path (see [totp-2fa.md](totp-2fa.md)).
- This is illustrative active-client output, separate from the encrypted
  [material package](#current-client-custodied-shapes). Backend events record
  material delivery only and never the code, seed, or success of local calculation.

### Password Generate Result

Used by local `password generate`; password generation happens in the active
client and has no backend generation route. It does not touch the sealed store
unless the client also encrypts and writes the value into a secret.

```json
{
  "values": [
    {
      "kind": "password",
      "value": "generated-password",
      "length": 32
    }
  ]
}
```

Rules:

- When multiple values are requested, return all generated values in `values`.
- Generated values are sensitive output: they must not appear in errors, logs,
  or audit records. Persisting a generated value into a secret follows the normal
  sealed-plane write path.

### Secret Grant

Used by `secret grant`/`secret revoke` and grant list/show. A grant is the
explicit, audited, optionally field-scoped and optionally expiring authorization
that lets a named agent or group access a secret it does not own. Grants are
authorization checks, not separate crypto boundaries.

```json
{
  "id": "grt_123",
  "realm_id": "realm_123",
  "secret": {
    "id": "sec_123",
    "name": "github/builder"
  },
  "owner": {
    "kind": "agent",
    "agent_id": "agent_123",
    "agent_name": "browser-agent"
  },
  "grantee": {
    "kind": "agent",
    "agent_id": "agent_456",
    "agent_name": "archivist"
  },
  "permissions": ["secret:show", "secret:reveal", "totp:code"],
  "fields": ["password"],
  "created_by": {
    "kind": "operator",
    "id": "opr_123",
    "name": "scott"
  },
  "reason": "CI runner needs the deploy token",
  "expires_at": "2026-07-26T18:00:00Z",
  "created_at": "2026-06-26T18:00:00Z",
  "updated_at": "2026-06-26T18:00:00Z"
}
```

Rules:

- `grantee.kind` is `agent` or `group`. Cross-owner access is **never** a
  default; it exists only through a grant or a realm role (see
  [authorization-and-roles.md](authorization-and-roles.md)). Secrets are not
  subject to the open-plane cross-agent read/curate/forget verbs in
  [Policy](#policy).
- `permissions` is a subset of the sealed-plane scopes (`secret:show`,
  `secret:reveal`, `secret:update`, `totp:code`).
- `fields` optionally narrows the grant to specific fields; absent or `null`
  means the whole secret.
- `expires_at: null` means the grant does not expire. Grant and revoke emit
  `secret.grant` / `secret.revoke` audit events and carry the `reason` on the
  audit record.
