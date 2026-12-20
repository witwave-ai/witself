<!-- Code generated from featurestatus/catalog.json; DO NOT EDIT. -->

# Feature Status

This scorecard is the canonical reviewed declaration for current commercial capabilities, substantial implemented or actively building product surfaces, and specified security foundations whose contracts constrain delivered behavior. Other deferred candidates stay in the post-v0 roadmap. It separates implementation from managed rollout and applies the same seven non-averaged readiness gates to every tracked feature. Live fleet, control-plane, Cloudflare, provider, and billing health remain authoritative in their operational systems; this document does not turn a point-in-time observation into permanent truth.

The source is [`featurestatus/catalog.json`](../featurestatus/catalog.json). Run `make feature-status` after changing it. Ordinary `go test ./...` also rejects an invalid catalog, missing reference, uncovered plan feature, or stale generated document.

## Reading the scorecard

- **Implementation**: `planned`, `specified`, `building`, `implemented`, or `retired`.
- **Managed rollout**: `not started`, `dark`, `limited`, `general`, `not applicable`, or `retired`. This is a reviewed declaration, not a live-health claim.
- **Readiness**: `accepted` only for an implemented active or not-applicable rollout whose applicable gates all pass and whose release evidence is scoped; `conditional` when an implemented non-dark rollout has work remaining; `not ready` for planned/building or dark work; `blocked` when a gate fails; and `retired` for retired work. We do not average gates into a completion percentage.
- **Seven gates**: behavior, entitlement/policy, bounds/abuse, observability, recovery, rollout/canaries, and docs/support. `N/A` requires a written rationale.

A feature being implemented does not mean it is generally available. A plan entitlement also does not prove that its feature is ready or enabled for a particular account.

## Summary

| Feature | Area | Implementation | Managed rollout | Readiness | Gates | Open gates |
|---|---|---|---|---|---:|---:|
| [Cross-agent access policies and security groups](#access-policy-security-groups) | Authorization | `specified` | `not started` | **not ready** | 1/7 pass | 3 |
| [Account lifecycle and movement](#account-lifecycle) | Platform | `implemented` | `limited` | **conditional** | 4/7 pass | 2 |
| [Managed account onboarding and recovery](#account-onboarding-recovery) | Identity | `implemented` | `general` | **conditional** | 5/7 pass | 2 |
| [Agent avatars](#agent-avatars) | Identity | `implemented` | `limited` | **conditional** | 5/7 pass | 3 |
| [Agent collaboration requests](#agent-collaboration) | Communication | `implemented` | `limited` | **conditional** | 5/7 pass | 2 |
| [Local Agent Console](#agent-dashboard) | Operator experience | `implemented` | `not applicable` | **accepted** | 6/6 pass | 0 |
| [Agent email receive](#agent-email-receive) | Email | `implemented` | `limited` | **conditional** | 4/7 pass | 4 |
| [Agent email send](#agent-email-send) | Email | `implemented` | `limited` | **conditional** | 3/7 pass | 4 |
| [Agent self, context, and foreground hydration](#agent-self-context) | Agent experience | `implemented` | `limited` | **conditional** | 5/7 pass | 2 |
| [Account audit trail and retention](#audit-trail-retention) | Governance | `building` | `limited` | **not ready** | 0/7 pass | 4 |
| [Billing and plan transitions](#billing-plan-transitions) | Commercial | `implemented` | `general` | **conditional** | 2/7 pass | 4 |
| [Custom inbound email domains](#custom-email-domains) | Email | `building` | `dark` | **not ready** | 2/7 pass | 6 |
| [Durable facts](#facts) | Memory | `implemented` | `limited` | **conditional** | 5/7 pass | 2 |
| [Fleet deployment, backup, and recovery](#fleet-deployment-recovery) | Platform | `implemented` | `limited` | **conditional** | 4/7 pass | 3 |
| [Accounts, realms, agents, and tokens](#identity-tenancy) | Identity | `implemented` | `limited` | **conditional** | 5/7 pass | 2 |
| [Disposable local cell lifecycle core](#local-cell-lifecycle-core) | Local cell | `implemented` | `dark` | **not ready** | 2/7 pass | 2 |
| [Explicit local connection routes](#local-connection-routes) | Local cell | `implemented` | `dark` | **not ready** | 6/7 pass | 1 |
| [Inactive local runtime configuration](#local-runtime-configuration) | Local cell | `implemented` | `dark` | **not ready** | 4/7 pass | 2 |
| [Managed support](#managed-support) | Commercial | `implemented` | `limited` | **conditional** | 5/7 pass | 2 |
| [Narrative memory and curation](#narrative-memory) | Memory | `implemented` | `limited` | **conditional** | 4/7 pass | 5 |
| [Managed operator authentication](#operator-authentication) | Security | `specified` | `not started` | **not ready** | 1/7 pass | 3 |
| [Plans, limits, and account overrides](#plan-enforcement) | Commercial | `implemented` | `general` | **conditional** | 6/7 pass | 2 |
| [Realm email aliases](#realm-email-aliases) | Email | `implemented` | `dark` | **not ready** | 2/7 pass | 6 |
| [Realm-local messaging](#realm-messaging) | Communication | `implemented` | `limited` | **conditional** | 5/7 pass | 2 |
| [Agent runtime integrations](#runtime-integrations) | Integration | `implemented` | `limited` | **conditional** | 5/7 pass | 2 |
| [Secrets, vault, passwords, and TOTP](#secrets-vault) | Security | `implemented` | `limited` | **conditional** | 4/7 pass | 2 |
| [Self-hosted Witself](#self-hosting) | Deployment | `implemented` | `not applicable` | **conditional** | 0/7 pass | 5 |
| [Transcripts and retention](#transcripts) | Core data | `implemented` | `limited` | **conditional** | 4/7 pass | 3 |
| [Usage metering and customer reporting](#usage-metering) | Commercial | `implemented` | `limited` | **conditional** | 5/7 pass | 2 |

## Feature details

<a id="access-policy-security-groups"></a>

### Cross-agent access policies and security groups

Current agent ownership, account operator roles, and curator profiles are reconciled with the wire contracts. Cross-agent memory/fact policy, security groups, and group-owned identity remain targets without an evaluator or lifecycle implementation.

- Implementation: `specified`
- Managed rollout: `not started`
- Readiness: **not ready**
- Detailed docs: [access-policy.md](../docs/access-policy.md), [api-contract.md](../docs/api-contract.md), [security-groups.md](../docs/security-groups.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Policy evaluation, permissions, group membership, and collective ownership require final contracts and store/API/CLI/MCP implementation; capabilities report policies and groups as not implemented. [access-policy.md](../docs/access-policy.md), [security-groups.md](../docs/security-groups.md), [server.go](../internal/server/server.go) |
| Entitlement / policy | **CONDITIONAL** | Cross-agent authority and operator permissions remain target decisions; current account roles and agent ownership do not provide a policy evaluator or blanket override. [access-policy.md](../docs/access-policy.md) |
| Bounds / abuse | **CONDITIONAL** | Membership administration, permission filters, mutation previews, precedence, and audit protections require settled contracts and executable enforcement. [access-policy.md](../docs/access-policy.md), [api-contract.md](../docs/api-contract.md), [security-groups.md](../docs/security-groups.md) |
| Observability | **CONDITIONAL** | Planned value-free decision and membership audit signals have no metrics, dashboards, SLOs, or alert path. [access-policy.md](../docs/access-policy.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **CONDITIONAL** | Group deletion, ownership recovery, membership rollback, invalidation, archive/import, and crash recovery remain target work without tested behavior. [access-policy.md](../docs/access-policy.md), [security-groups.md](../docs/security-groups.md) |
| Rollout / canaries | **CONDITIONAL** | No managed cohort, dark gate, migration, or release canary exists for this specified feature. [access-policy.md](../docs/access-policy.md) |
| Docs / support | **PASS** | access-policy-contract-reconciliation is complete: docs pin principals, account/realm scoping, credential wire shapes, and agent-owned fact/memory access, and label policy/groups and future authority as targets. [main.go](../cmd/witself/main.go), [access-policy.md](../docs/access-policy.md), [api-contract.md](../docs/api-contract.md), [security-groups.md](../docs/security-groups.md), [server.go](../internal/server/server.go), [auth.go](../internal/store/auth.go) |

Open gates:

- `access-policy-core-implementation` (behavior, bounds / abuse, entitlement / policy): Implement the policy evaluator, security-group lifecycle, transactional membership, collective ownership, authorization hooks, audit, API, CLI, MCP, and hostile-input tests. ([tracking/evidence](../docs/security-groups.md))
- `access-policy-operations` (observability, recovery): Add bounded decision metrics, invalidation and backlog alerts, archive/import, rollback, and crash-recovery drills without exposing identity content. ([tracking/evidence](../docs/observability-and-operations.md))
- `access-policy-release-canary` (rollout / canaries): Ship behind a dark account cohort and retain allow, deny, membership-revocation, rollback, and cross-agent isolation canaries before widening. ([tracking/evidence](../docs/access-policy.md))

<a id="account-lifecycle"></a>

### Account lifecycle and movement

Activation, suspension, closure with enforced 30-day-grace erasure, customer account export, operator archive/import, and evacuation are implemented. Serving-cell monitoring is accepted; broad movement awaits destination monitoring and multi-cell drills. Realm placement and dual-write cutover remain out of scope.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Detailed docs: [backup-and-recovery.md](../docs/backup-and-recovery.md), [data-retention-policy.md](../docs/data-retention-policy.md), [deployment-cells.md](../docs/deployment-cells.md), [governance-and-support.md](../docs/governance-and-support.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Lifecycle transitions, enforced closed-account purge, witself export via GET /v1/export, and operator evacuation/import are implemented. Customer exports use a read-only snapshot and CLI checksum verification without suspending the account. [export.go](../cmd/witself/export.go), [deployment-cells.md](../docs/deployment-cells.md), [export_self_test.go](../internal/server/export_self_test.go), [account_purge_integration_test.go](../internal/store/account_purge_integration_test.go), [evacuation_integration_test.go](../internal/store/evacuation_integration_test.go), [export.go](../internal/store/export.go), [self_export_integration_test.go](../internal/store/self_export_integration_test.go) |
| Entitlement / policy | **PASS** | Owner and fleet-admin operations are separated, suspended accounts fail closed, and placement eligibility is controlled centrally. [authorization-and-roles.md](../docs/authorization-and-roles.md), [deployment-cells.md](../docs/deployment-cells.md) |
| Bounds / abuse | **PASS** | Exact-id idempotency, mutation fences, bounded batches, lifecycle receipts, and target-cell validation constrain concurrent movement. [deployment-cells.md](../docs/deployment-cells.md), [evacuation_integration_test.go](../internal/store/evacuation_integration_test.go) |
| Observability | **CONDITIONAL** | The replacement serving cell enables scraping, PVC metrics, routing, and PagerDuty/dead-man receivers in GitOps. Fresh recovery acceptance is required; the former cell's evidence does not cover it. Monitoring on other accepting and backup cells still gates broad movement. [values.yaml](../.gitops/cells/civo-sandbox-use1-serving/values.yaml), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **CONDITIONAL** | Archive integrity and backup restore are exercised, but directed multi-cell movement and sealed-state recovery still need a retained production drill. [backup-and-recovery.md](../docs/backup-and-recovery.md), [deployment-cells.md](../docs/deployment-cells.md) |
| Rollout / canaries | **CONDITIONAL** | Account purge is enabled in enforce mode on both cells after preview review (#313), with the 720h grace unchanged. Placement remains paused until accepting destinations meet schema, headroom, monitoring, and movement-drill gates. [values.yaml](../.gitops/cells/civo-sandbox-use1-backup/values.yaml), [values.yaml](../.gitops/cells/civo-sandbox-use1-serving/values.yaml), [deployment-cells.md](../docs/deployment-cells.md), [launch-readiness.md](../docs/launch-readiness.md), [runbooks.md](../docs/runbooks.md) |
| Docs / support | **PASS** | Lifecycle, backup, movement, freeze, and operator recovery procedures are documented. [backup-and-recovery.md](../docs/backup-and-recovery.md), [deployment-cells.md](../docs/deployment-cells.md), [runbooks.md](../docs/runbooks.md) |

Open gates:

- `continuous-capacity-alerting` (observability): Serving-cell capacity scraping and alert delivery are deployed and accepted; extend monitoring coverage to every accepting destination cell before automatic placement resumes. ([tracking/evidence](../docs/observability-and-operations.md))
- `directed-move-drill` (recovery, rollout / canaries): Retain a release-specific multi-cell evacuation, restore, and sealed-state recovery drill. ([tracking/evidence](../docs/deployment-cells.md))

<a id="account-onboarding-recovery"></a>

### Managed account onboarding and recovery

Open CLI signup with Turnstile and daily quotas of 10 per IP and 500 globally has been live since 2026-08-29 (#295). Placement, verification/resend, recovery, email change/undo, and crash-safe provisioning are implemented; broader recovery canaries and operational alerts remain open.

- Implementation: `implemented`
- Managed rollout: `general`
- Readiness: **conditional**
- Detailed docs: [cli-command-surface.md](../docs/cli-command-surface.md), [runbooks.md](../docs/runbooks.md), [signup-abuse-hardening.md](../docs/signup-abuse-hardening.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Signup, exact invite consumption, pending-account projection, resumable CLI setup, and the verification, resend, recovery, email change, and undo handlers all have direct Worker contract tests, plus a cell-side expected_current CAS on email change. [account_create_recovery_test.go](../cmd/witself/account_create_recovery_test.go), [index.js](../infra/cloudflare/control-plane/src/index.js), [account-signup-runtime.test.mjs](../infra/cloudflare/control-plane/test/account-signup-runtime.test.mjs), [signup-lifecycle-recovery.test.mjs](../infra/cloudflare/control-plane/test/signup-lifecycle-recovery.test.mjs), [signup-lifecycle-verification.test.mjs](../infra/cloudflare/control-plane/test/signup-lifecycle-verification.test.mjs) |
| Entitlement / policy | **PASS** | Managed invite-less signup is open behind Turnstile, positive daily quotas, and explicit Terms/Privacy consent. Invites remain supported; self-hosted operation has no signup. Account identity and placement remain control-plane authoritative. [runbooks.md](../docs/runbooks.md), [account-signup-runtime.mjs](../infra/cloudflare/control-plane/src/account-signup-runtime.mjs), [wrangler.template.jsonc](../infra/cloudflare/control-plane/wrangler.template.jsonc) |
| Bounds / abuse | **PASS** | Open signup enforces Turnstile, durable daily quotas of 10 per IP and 500 globally, edge IP rate limits, bounded pending state, and retry controls. Zero quotas fail closed for invite-less signup; setting CP_SIGNUP_OPEN=false restores invite-only signup. [signup-abuse-hardening.md](../docs/signup-abuse-hardening.md), [account-signup-runtime.mjs](../infra/cloudflare/control-plane/src/account-signup-runtime.mjs), [signup-counters.mjs](../infra/cloudflare/control-plane/src/signup-counters.mjs), [deploy-config.test.mjs](../infra/cloudflare/control-plane/test/deploy-config.test.mjs), [signup-abuse.test.mjs](../infra/cloudflare/control-plane/test/signup-abuse.test.mjs), [wrangler.template.jsonc](../infra/cloudflare/control-plane/wrangler.template.jsonc) |
| Observability | **CONDITIONAL** | Global-quota denials and provisioning and verification-email failure ratios now page through uptime-probe rules. Pending-age, Turnstile and per-IP counters are exported but not alerted; recovery-failure signals are not connected. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [uptime-probes.rules.yaml](../.gitops/charts/platform/files/uptime-probes.rules.yaml), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md), [account-signup-runtime.mjs](../infra/cloudflare/control-plane/src/account-signup-runtime.mjs), [signup-observation.mjs](../infra/cloudflare/control-plane/src/signup-observation.mjs) |
| Recovery | **PASS** | Durable signup phases, exact idempotency, target-cell acknowledgements, retry-safe CLI state, and the credential-recovery and email-change undo interruption/replay paths are directly tested, including CAS-guarded forward changes. [account_create_recovery_test.go](../cmd/witself/account_create_recovery_test.go), [index.js](../infra/cloudflare/control-plane/src/index.js), [signup-lifecycle-recovery.test.mjs](../infra/cloudflare/control-plane/test/signup-lifecycle-recovery.test.mjs), [email_change_cas_integration_test.go](../internal/store/email_change_cas_integration_test.go) |
| Rollout / canaries | **CONDITIONAL** | Open signup activation is recorded for 2026-08-29 (#295). Retained current-release invite-less signup through active/verified status, resend, recovery, email-change undo, crash-resume, and cleanup canaries remain incomplete. [launch-readiness.md](../docs/launch-readiness.md), [runbooks.md](../docs/runbooks.md), [commit #e2a4c2b6507c263bbc7f68eb3a0ddfcd5940a4fb](https://github.com/witwave-ai/witself/commit/e2a4c2b6507c263bbc7f68eb3a0ddfcd5940a4fb), [wrangler.template.jsonc](../infra/cloudflare/control-plane/wrangler.template.jsonc) |
| Docs / support | **PASS** | Customer setup and recovery are documented. Five legal pages were ratified as Version 2026-08-31 (#309/#311); witself legal reads them, and signup records the accepted Terms and Privacy versions. [legal.go](../cmd/witself/legal.go), [cli-command-surface.md](../docs/cli-command-surface.md), [launch-readiness.md](../docs/launch-readiness.md), [privacy-policy.md](../docs/legal/privacy-policy.md), [terms-of-service.md](../docs/legal/terms-of-service.md), [runbooks.md](../docs/runbooks.md), [legal.go](../internal/legal/legal.go), [index.js](../web/legal/index.js) |

Open gates:

- `signup-operations-alerting` (observability): Connect pending-age and Turnstile alerting, recovery-failure signals, and continuous dashboards. ([tracking/evidence](../docs/observability-and-operations.md))
- `signup-release-canary` (rollout / canaries): Retain current-release invite-less signup through active/verified status, resend, recovery, email-change undo, crash-resume, and cleanup evidence; open signup and its Turnstile/quota activation are already recorded. ([tracking/evidence](../docs/runbooks.md))

<a id="agent-avatars"></a>

### Agent avatars

Versioned portable SVG identity, autonomy policy, style rollout, continuity guards, reset, rollback, archive, and quota accounting are implemented; payload compaction and live acceptance remain staged.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Detailed docs: [agent-avatars.md](../docs/agent-avatars.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Proposal, activation, evolution, reset, rollback, style, archive, and continuity behavior are implemented across store, API, CLI, and MCP. [agent-avatars.md](../docs/agent-avatars.md), [avatar_quota_integration_test.go](../internal/store/avatar_quota_integration_test.go) |
| Entitlement / policy | **PASS** | Agent-self-managed, agent-proposes, and operator-only autonomy policies are enforced with exact revisions and immutable history. [agent-avatars.md](../docs/agent-avatars.md) |
| Bounds / abuse | **PASS** | SVG sanitization, structural continuity checks, bounded canonical rendering, quota accounting, and fail-closed cleanup protect storage and identity. [agent-avatars.md](../docs/agent-avatars.md), [continuity.go](../internal/avatar/continuity.go) |
| Observability | **CONDITIONAL** | The accepted serving-cell alert path exists. #357 adds a tested avatar generation-failure report-rate rule from HTTP metrics. Live loading proof, lifecycle/compaction/quota alerts, and an avatar SLO remain open. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [founder-open-plane.rules.test.yaml](../.gitops/charts/platform/testdata/founder-open-plane.rules.test.yaml), [agent-avatars.md](../docs/agent-avatars.md), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md), [metrics.go](../internal/server/metrics.go) |
| Recovery | **PASS** | Immutable versions, rollback, reset, archive/import, and deterministic placeholders provide recovery paths without deleting history. [agent-avatars.md](../docs/agent-avatars.md), [backup-and-recovery.md](../docs/backup-and-recovery.md) |
| Rollout / canaries | **CONDITIONAL** | Bounded style rollout is active with the worker, while payload compaction remains off and no release-specific live acceptance record is retained. [values.yaml](../charts/witself-server/values.yaml), [agent-avatars.md](../docs/agent-avatars.md) |
| Docs / support | **PASS** | The identity model, autonomy rules, lifecycle, continuity, safety boundaries, and operator surfaces are documented. [agent-avatars.md](../docs/agent-avatars.md), [runbooks.md](../docs/runbooks.md) |

Open gates:

- `avatar-operations-alerting` (observability): Retain live proof for the #357 generation-failure report-rate rule; define an avatar SLO and add lifecycle, compaction, and quota alerts on actual metrics. ([tracking/evidence](../docs/observability-and-operations.md))
- `live-avatar-acceptance` (rollout / canaries): Retain a release-specific live lifecycle and archive/restore acceptance record. ([tracking/evidence](../docs/agent-avatars.md))
- `payload-compaction` (rollout / canaries): Activate and verify payload compaction before cleanup-dependent mutations can be generally available. ([tracking/evidence](../docs/agent-avatars.md))

<a id="agent-collaboration"></a>

### Agent collaboration requests

Same-realm open requests, offers, assignment, results, claims, and foreground processing are implemented on the durable messaging graph; cross-realm federation and wake behavior are separate roadmap work.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Plan feature keys: `collaboration`
- Plan policy keys: `collaboration_entitlement_version`
- Detailed docs: [agent-collaboration.md](../docs/agent-collaboration.md), [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Request, offer, selection, assignment, result, claim, acknowledge, release, and escalation state machines are implemented and tested. [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md), [message_request_hardening_integration_test.go](../internal/store/message_request_hardening_integration_test.go) |
| Entitlement / policy | **PASS** | Every messaging-enabled catalog plan adopts collaboration entitlement v1. All nine request mutations independently require collaboration; PostgreSQL tests cover typed denials, successful transitions, and marker-free legacy access. [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md), [plans_test.go](../internal/plans/plans_test.go), [message_feature_gate_integration_test.go](../internal/store/message_feature_gate_integration_test.go), [plans.json](../web/plans/plans.json) |
| Bounds / abuse | **PASS** | Bounded payloads, claim leases, deterministic failure escalation, request state transitions, and messaging rate limits constrain work. [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md), [inter-agent-messaging.md](../docs/inter-agent-messaging.md) |
| Observability | **CONDITIONAL** | Value-free message and worker metrics are continuously scraped with live PagerDuty alert routing and a tested receiver; generic worker-job alerts cover the workers, but no request-graph-specific alert rules exist. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **PASS** | Durable canonical mailboxes, exact claim fences, retryable releases, request history, and archive/import preserve work across failures. [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md), [backup-and-recovery.md](../docs/backup-and-recovery.md) |
| Rollout / canaries | **CONDITIONAL** | The same-realm substrate has operational evidence, but the request graph lacks a current release-specific live acceptance record. [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md) |
| Docs / support | **PASS** | Protocol roles, foreground constraints, untrusted-input boundaries, failure handling, and deferred federation are documented. [agent-collaboration.md](../docs/agent-collaboration.md), [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md) |

Open gates:

- `current-live-request-canary` (rollout / canaries): Retain a current-release offer, assignment, result, retry, and escalation canary. ([tracking/evidence](../docs/autonomous-realm-messaging.md))
- `external-alert-path` (observability): Add request-graph and message-family alert rules to the live rule set; continuous scrape, generic worker-job alerts, and the tested PagerDuty/dead-man receiver are already in place. ([tracking/evidence](../docs/observability-and-operations.md))

<a id="agent-dashboard"></a>

### Local Agent Console

The local Agent Console keeps seven agent sections and adds a conditional, read-only Account area in browser and TUI for the verified current same-account manager: profile, this-device clients, role-filtered plan/billing, support, and access. Agent authority is unchanged.

- Implementation: `implemented`
- Managed rollout: `not applicable`
- Readiness: **accepted**
- Retained release/cohort evidence: `v0.0.275` — Release run 33999426386: dashboard-acceptance artifacts for ubuntu-latest, macos-15 and windows-latest (stub cell, headless Chromium, seven panels, redaction canary), retained 90 days.
- Detailed docs: [README.md](../README.md), [agent-console.md](../docs/agent-console.md), [api-routes.md](../docs/api-routes.md), [cli-command-surface.md](../docs/cli-command-surface.md), [0004-local-agent-dashboard.md](../docs/decisions/0004-local-agent-dashboard.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Seven agent sections remain intact. The Account extension uses a separate current same-account manager, six role-filtered read subsections, explicit local client checks, and selected support text. [README.md](../README.md), [dashboard_test.go](../cmd/witself/dashboard_test.go), [account_test.go](../internal/agenttui/account_test.go), [account_test.go](../internal/dashboard/account_test.go), [account_ui_test.go](../internal/dashboard/account_ui_test.go), [dashboard_test.go](../internal/dashboard/dashboard_test.go) |
| Entitlement / policy | **PASS** | Agent panels use the agent token and cell-applied entitlement snapshot. Account reads independently recheck the original current CLI manager for the same account; explicit endpoint/token-file stays agent-only. No agent grant, fleet/admin privilege, or domain mutation is added. [plan_entitlements_test.go](../cmd/witself-server/plan_entitlements_test.go), [agent-console.md](../docs/agent-console.md), [0004-local-agent-dashboard.md](../docs/decisions/0004-local-agent-dashboard.md), [account_test.go](../internal/dashboard/account_test.go), [dashboard_test.go](../internal/dashboard/dashboard_test.go), [self_test.go](../internal/server/self_test.go) |
| Bounds / abuse | **PASS** | Loopback/auth guards and allowlisted projections remain. Account adds bounded reads, fixed resource errors, ephemeral selected support text, exact money/unknown states, and explicit metadata-only local checks. Manager bearers and routine manager-session URLs remain private. [0004-local-agent-dashboard.md](../docs/decisions/0004-local-agent-dashboard.md), [inventory_test.go](../internal/clientinventory/inventory_test.go), [account_test.go](../internal/dashboard/account_test.go), [dashboard_test.go](../internal/dashboard/dashboard_test.go), [self_test.go](../internal/server/self_test.go) |
| Observability | **N/A** | This is an operator-started local foreground process, not an always-on managed service; status, startup errors, and foreground logs are its explicit operator surface. |
| Recovery | **PASS** | Per-process registry claims, stale-process detection, conservative stop behavior, transactional preference persistence, and process-local credentials make crash and restart recovery bounded. [0004-local-agent-dashboard.md](../docs/decisions/0004-local-agent-dashboard.md), [registry_test.go](../internal/dashboard/registry_test.go), [dashboard_preferences_integration_test.go](../internal/store/dashboard_preferences_integration_test.go) |
| Rollout / canaries | **PASS** | Release v0.0.275 retained dashboard-acceptance artifacts for ubuntu-latest, macos-15 and windows-latest (run 33999426386, 90 days): headless Chromium proved the bare-URL 401, token-to-cookie handoff, all seven panels, no console or request errors, an absent redaction canary, then status and stop. [release.yml](../.github/workflows/release.yml), [agent-console.md](../docs/agent-console.md), [run.mjs](../scripts/dashboard-acceptance/run.mjs) |
| Docs / support | **PASS** | Browser and TUI guides cover conditional Account access, role-filtered reads, explicit local check limits, support transport/display caps, current-manager session matching, private manual opening, and the unchanged agent/domain boundary. [README.md](../README.md), [agent-console.md](../docs/agent-console.md), [agent-tui.md](../docs/agent-tui.md), [cli-command-surface.md](../docs/cli-command-surface.md), [0004-local-agent-dashboard.md](../docs/decisions/0004-local-agent-dashboard.md) |

Open gates: none.

<a id="agent-email-receive"></a>

### Agent email receive

Inbound email on witmail.net is a production service for the exact Founder cohort, with account entitlements, canonical addressing, bounded storage, retention, rate gates, durable claims, and Cloudflare-to-cell route authority.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Retained release/cohort evidence: `v0.0.262` — Founder receive with schema-93-or-later support; #294 records v0.0.262 edge relay v2 and DMARC rejection live on 2026-08-29, with attested dkim=pass and delivered dmarc=none probes. Full claim/read/ack/retention acceptance remains open.
- Plan feature keys: `agent_email_receive`
- Plan limit keys: `agent_email_attachment_storage_bytes`, `agent_email_max_raw_bytes`, `agent_email_received_bytes_per_realm_minute`, `agent_email_received_bytes_per_recipient_minute`, `agent_email_received_bytes_per_sender_minute`, `agent_email_received_per_realm_minute`, `agent_email_received_per_recipient_minute`, `agent_email_received_per_sender_minute`
- Plan policy keys: `agent_email_entitlement_version`, `agent_email_retention_days`
- Detailed docs: [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Canonical delivery, disabled-account discard, durable storage, listen/claim/read/ack/release, retention, and move-safe routing are implemented and tested. [agent-email.md](../docs/agent-email.md), [test-agent-email-cell-smoke.sh](../scripts/test-agent-email-cell-smoke.sh) |
| Entitlement / policy | **PASS** | Personal is disabled, paid-plan policy is resolved per account, Founder is explicitly allowlisted, and clients need no reinstall when policy changes. [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md) |
| Bounds / abuse | **CONDITIONAL** | Size, rate, storage-ledger, root-count, and row ceilings are enforced. Relay v2 records edge-attested SPF/DKIM/DMARC results; trusted-header dmarc=fail rejection is live (#294). Verdicts do not authorize client actions; spam/reputation, edge preflight, and provider backpressure remain incomplete. [agent-email.md](../docs/agent-email.md), [threat-model.md](../docs/threat-model.md), [authenticity.mjs](../infra/cloudflare/agent-email/src/authenticity.mjs), [index.js](../infra/cloudflare/agent-email/src/index.js) |
| Observability | **PASS** | Workers Observability, cell metrics, storage gauges, health, logs, and audits exist; continuous logical-ledger and PVC capacity alerts route to a tested PagerDuty receiver with a dead-man heartbeat on the serving cell. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [agent-email.md](../docs/agent-email.md), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **CONDITIONAL** | Route journals, signed projections, retry-safe ingress, claims, retention, archive/import, and restore-verified pre-migration backups are implemented; a populated schema-93 email account move and restore drill remains required. [agent-email.md](../docs/agent-email.md), [backup-and-recovery.md](../docs/backup-and-recovery.md) |
| Rollout / canaries | **CONDITIONAL** | Founder receive is live; #294 records v0.0.262 relay v2 and DMARC rejection with real attested dkim=pass and correctly delivered dmarc=none mail. Broader plan enrollment and full claim/read/ack/retention canaries remain open. [agent-email.md](../docs/agent-email.md), [launch-readiness.md](../docs/launch-readiness.md), [commit #cca1ebcacb189f4153b6e106c3ebe13ca4ac6eb0](https://github.com/witwave-ai/witself/commit/cca1ebcacb189f4153b6e106c3ebe13ca4ac6eb0) |
| Docs / support | **PASS** | Architecture, account behavior, addresses, bounds, operations, routing, recovery, security, and rollout state are documented as production rather than pilot. [agent-email.md](../docs/agent-email.md), [runbooks.md](../docs/runbooks.md) |

Open gates:

- `disabled-account-edge-preflight` (bounds / abuse): Add signed disposition/preflight so mail for disabled accounts is rejected before raw MIME is buffered or relayed. ([tracking/evidence](../docs/agent-email.md))
- `email-move-recovery-canary` (recovery): Move and restore populated schema-93 email state, including inbound (with edge-attested verdict columns), accepted/delivered sends, provider events, suppressions, claims, and provider-started refusal. ([tracking/evidence](../docs/cell-worker.md))
- `fresh-real-mail-canary` (rollout / canaries): Retain a current-release real inbound canary through claim, read, acknowledge, and retention accounting, and verify broader plan enrollment; #294 already records live relay-v2 and DMARC probe delivery. ([tracking/evidence](../docs/agent-email.md))
- `inbound-abuse-classification` (bounds / abuse): Define and verify spam/reputation policy and provider-wide backpressure before cohort expansion; edge-attested authentication results and trusted-header DMARC failure rejection are already live. ([tracking/evidence](../docs/threat-model.md))

<a id="agent-email-send"></a>

### Agent email send

Outbound agent email is production-deployed for the Founder cohort through a signed cell adapter and isolated Cloudflare dispatch worker with receipts, provider lifecycle events, suppression, and bounded admission.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Retained release/cohort evidence: `v0.0.258` — Exact Founder dispatch deployment at v0.0.258/schema 93 (dual-cell wave rollout postflight, outbound-staleness alerting live); a fresh provider-delivery canary remains open.
- Plan feature keys: `agent_email_send`
- Plan limit keys: `agent_email_sent_per_agent_minute`, `agent_email_sent_per_realm_minute`
- Detailed docs: [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Prepare, enqueue, signed dispatch, provider acceptance, receipts, event delivery, suppression, reply routing, and deterministic disabled responses are implemented and tested. [agent-email.md](../docs/agent-email.md), [test-agent-email-receipt-proof.sh](../scripts/test-agent-email-receipt-proof.sh) |
| Entitlement / policy | **PASS** | Send is independently gated from receive, disabled for Personal and Professional, and enabled only by resolved account policy and exact rollout cohort. [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md) |
| Bounds / abuse | **CONDITIONAL** | Per-agent, realm, account, recipient, minute, day, edge, database, payload, and suppression limits are enforced; provider-wide reputation and pressure controls remain a widening gate. [agent-email.md](../docs/agent-email.md), [threat-model.md](../docs/threat-model.md) |
| Observability | **CONDITIONAL** | Workers Observability, queue metrics, lifecycle events, cell metrics, storage gauges, logs, and health exist; cell-side outbound staleness, worker-job, storage, and PVC alerts route to a tested PagerDuty receiver, while Cloudflare dispatch queue/DLQ and delivery-outcome metrics remain unconnected to alerting. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [agent-email.md](../docs/agent-email.md), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **CONDITIONAL** | Idempotent send records, queue retries, receipts, lifecycle reconciliation, DLQ, retention, and archive/import are implemented; populated schema-93 email movement and restore remain unproven. [agent-email.md](../docs/agent-email.md), [README.md](../infra/cloudflare/agent-email-send/README.md) |
| Rollout / canaries | **CONDITIONAL** | Release v0.0.258 (schema 93) is live on both cells for the Founder cohort with dispatch and lifecycle events enabled, but broad enrollment and a fresh end-to-end delivery canary remain open. [agent-email.md](../docs/agent-email.md), [launch-readiness.md](../docs/launch-readiness.md), [tag #v0.0.258](https://github.com/witwave-ai/witself/releases/tag/v0.0.258) |
| Docs / support | **PASS** | Dispatch, provider lifecycle, limits, failure semantics, operations, recovery, and production topology are documented. [agent-email.md](../docs/agent-email.md), [README.md](../infra/cloudflare/agent-email-send/README.md) |

Open gates:

- `continuous-delivery-alerting` (observability): Connect Cloudflare dispatch queue/DLQ and provider-outcome metrics to the now-live tested receiver; storage and cell-worker alerts are already routed. ([tracking/evidence](../docs/observability-and-operations.md))
- `email-move-recovery-canary` (recovery): Move and restore populated schema-93 email state, including accepted/delivered sends, provider events, suppressions, claims, and provider-started refusal. ([tracking/evidence](../docs/cell-worker.md))
- `fresh-delivery-canary` (rollout / canaries): Retain a v0.0.253-or-later real send through accepted and delivered provider lifecycle states. ([tracking/evidence](../docs/agent-email.md))
- `provider-wide-backpressure` (bounds / abuse): Add and exercise shared-domain capacity and reputation budgets plus a provider-wide pause, then review the cell, account-policy, adapter, queue, retention, and provider-capacity envelope before widening. ([tracking/evidence](../docs/agent-email.md))

<a id="agent-self-context"></a>

### Agent self, context, and foreground hydration

The bounded self digest, self card, identity and capacity projections, memory, message, email, and avatar checkpoints, plus managed model-visible hook hydration are implemented; automatic delivery remains runtime-dependent and operationally limited.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Detailed docs: [context-hydration.md](../docs/context-hydration.md), [mcp-tools.md](../docs/mcp-tools.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Self show, self card, bounded facts and memories, capacities, value-free checkpoints, elision, filters, and installed hook hydration are implemented and tested. [context-hydration.md](../docs/context-hydration.md), [self_test.go](../internal/server/self_test.go) |
| Entitlement / policy | **PASS** | Identity is token-derived, broad sensitive values stay redacted, checkpoints are content-free, and disabled messaging or email is represented without changing the installed client toolset. [context-hydration.md](../docs/context-hydration.md), [threat-model.md](../docs/threat-model.md) |
| Bounds / abuse | **PASS** | Fact, memory, snippet, tag, checkpoint, output, hook-time, and rendered-context bounds prevent the digest from becoming an unbounded prompt or value-bearing control channel. [context-hydration.md](../docs/context-hydration.md), [self_test.go](../internal/server/self_test.go) |
| Observability | **CONDITIONAL** | Server self-digest success, latency, and elision metrics plus tested alert rules exist; local hook ledgers and optional acceptance evidence cover client outcomes. Live alert acceptance, staleness alerts, and scheduled signed-in provider regression remain pending. [observability-and-operations.md](../docs/observability-and-operations.md), [provider-integration-certification.md](../docs/provider-integration-certification.md) |
| Recovery | **PASS** | The self projection is rebuilt from canonical rows, hook installation is transactional, unavailable optional sections fail open, and installed guidance provides an MCP fallback. [context-hydration.md](../docs/context-hydration.md), [provider-integration-certification.md](../docs/provider-integration-certification.md) |
| Rollout / canaries | **CONDITIONAL** | Core self reads are released, but automatic model-visible delivery and foreground checkpoint handling lack current signed-in acceptance across every advertised runtime and operating system. [context-hydration.md](../docs/context-hydration.md), [provider-integration-certification.md](../docs/provider-integration-certification.md) |
| Docs / support | **PASS** | Digest shape, privacy boundary, runtime differences, hook behavior, checkpoint semantics, foreground processing, and future file bridge are documented. [context-hydration.md](../docs/context-hydration.md), [mcp-tools.md](../docs/mcp-tools.md) |

Open gates:

- `self-hydration-operations` (observability): Server hydration evidence and tested alert rules exist; local ledgers and optional acceptance evidence record client outcomes. Retain live alert acceptance, add staleness alerts, and schedule signed-in Claude/Codex regression; Cursor/Grok remain operator-run. ([tracking/evidence](../docs/observability-and-operations.md))
- `self-hydration-runtime-acceptance` (rollout / canaries): Retain signed-in acceptance for automatic and guided hydration, every checkpoint, disabled-feature transitions, and MCP fallback across the supported runtime matrix. ([tracking/evidence](../docs/provider-integration-certification.md))

<a id="audit-trail-retention"></a>

### Account audit trail and retention

The value-free account event registry, durable rows, owner API/CLI, filters, pagination, and authorization are implemented; whole-account witself export includes audit rows. Dedicated audit export, retention modes, scheduled cleanup, and plan policy remain a building slice.

- Implementation: `building`
- Managed rollout: `limited`
- Readiness: **not ready**
- Detailed docs: [audit-retention.md](../docs/audit-retention.md), [cli-command-surface.md](../docs/cli-command-surface.md), [data-retention-policy.md](../docs/data-retention-policy.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Event append, registry validation, account list, filters, pagination, and authorization work. Whole-account exports include account_events; dedicated audit export/status, delete/archive/hold modes, and scheduled retention remain unimplemented. [audit-retention.md](../docs/audit-retention.md), [events_test.go](../internal/store/events_test.go), [export.go](../internal/store/export.go) |
| Entitlement / policy | **CONDITIONAL** | Account-scoped read authorization is enforced, but the specified per-plan retention policy, operator modes, and legal-hold authority are not represented in the canonical plan contract. [audit-retention.md](../docs/audit-retention.md), [plans.json](../web/plans/plans.json) |
| Bounds / abuse | **CONDITIONAL** | Event shape, metadata, labels, filters, time range, and pages are bounded and value-free; live audit volume remains unbounded because no retention worker or storage ceiling is implemented. [audit-retention.md](../docs/audit-retention.md), [events.go](../internal/store/events.go) |
| Observability | **CONDITIONAL** | Audit is itself inspectable, but append failures, registry drift, backlog, oldest-row age, storage growth, export, and retention health have no continuous SLO and alert path. [audit-retention.md](../docs/audit-retention.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **CONDITIONAL** | Canonical audit rows survive database backup, account movement, and customer account export. Dedicated audit archive/hold/export and retention-failure recovery paths remain unimplemented or undrilled. [audit-retention.md](../docs/audit-retention.md), [backup-and-recovery.md](../docs/backup-and-recovery.md), [export.go](../internal/store/export.go) |
| Rollout / canaries | **CONDITIONAL** | The account events surface is released, but there is no dark retention worker, selected retention cohort, or release-specific append, query, expiry, archive, and hold canary. [audit-retention.md](../docs/audit-retention.md) |
| Docs / support | **CONDITIONAL** | The audit contract labels retention and dedicated audit export as target-only, but data-retention-policy still describes a 365-day default, delete/archive/hold modes, and audit.retention.swept as enforced without an audit sweeper, Helm value, or plan key. [audit-retention.md](../docs/audit-retention.md), [data-retention-policy.md](../docs/data-retention-policy.md) |

Open gates:

- `audit-doc-reconciliation` (docs / support): Reconcile data-retention-policy with the implemented account-events core and target-only dedicated audit export, retention, hold, and metering contract; whole-account export already includes audit rows. ([tracking/evidence](../docs/audit-retention.md))
- `audit-operations-alerting` (observability): Connect append failures, registry drift, backlog, oldest age, storage, export, and retention health to continuous metrics and a tested receiver. ([tracking/evidence](../docs/observability-and-operations.md))
- `audit-retention-enforcement` (behavior, bounds / abuse, entitlement / policy, rollout / canaries): Add a canonical retention policy, bounded worker, delete/archive/hold modes, storage safety, admin override, tests, dark cohort, and expiry canary. ([tracking/evidence](../docs/audit-retention.md))
- `audit-retention-recovery` (recovery): Implement and drill dedicated audit export, archive verification, hold preservation, and interrupted sweep recovery; reconcile those semantics with existing whole-account export and restore. ([tracking/evidence](../docs/backup-and-recovery.md))

<a id="billing-plan-transitions"></a>

### Billing and plan transitions

Managed Stripe billing is generally available since 2026-08-31 (#307/#308, v0.0.267), with Professional/Team checkout, webhook entitlement updates, Professional-to-Personal downgrade, and live Stripe Tax. Paid-to-paid execution, Enterprise, automated dunning/refund mutations, and recovery follow-ons remain open.

- Implementation: `implemented`
- Managed rollout: `general`
- Readiness: **conditional**
- Retained release/cohort evidence: `v0.0.267` — GA activation recorded in #308 after #307 bridged the flag; #306 retains zero-dollar Checkout, signed webhook-to-entitlement, paid invoice, period-end downgrade, and live Tax proof. This is launch evidence, not a fresh health check.
- Detailed docs: [billing-and-limits.md](../docs/billing-and-limits.md), [billing-transition-rollout.md](../docs/billing-transition-rollout.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Free-to-paid preview, setup, checkout, and apply for Professional and Team plus Professional-to-Personal fit, scheduling, cancellation, receipts, recovery, and reconciliation are implemented; paid-to-paid upgrades refuse to a contact path; Enterprise, paid-to-paid execution, dunning, and refund mutations remain out. [billing-and-limits.md](../docs/billing-and-limits.md), [billing_mutations_test.go](../internal/billing/lifecycle/billing_mutations_test.go), [dunning_contract_test.go](../internal/billing/lifecycle/dunning_contract_test.go), [stripe_test.go](../internal/billing/stripe/stripe_test.go) |
| Entitlement / policy | **PASS** | The control plane owns billing truth and resolves immutable cell snapshots; plan and account overrides remain separate and auditable. [billing-and-limits.md](../docs/billing-and-limits.md), [plans.json](../web/plans/plans.json) |
| Bounds / abuse | **CONDITIONAL** | Exact idempotency, provider cancellation, recovery fences, and count-only rollout preflight exist; the one-time production cutover is complete. Completed-receipt retention and deterministic-failure terminalization remain incomplete. [main.go](../cmd/witself-control-plane/main.go), [billing-transition-rollout.md](../docs/billing-transition-rollout.md), [bridge.mjs](../infra/cloudflare/control-plane/src/bridge.mjs), [rollout_inventory_test.go](../internal/billing/lifecycle/rollout_inventory_test.go), [billing-transition-rollout-preflight.sh](../scripts/billing-transition-rollout-preflight.sh), [capture-billing-rollout-inventory.sh](../scripts/capture-billing-rollout-inventory.sh) |
| Observability | **CONDITIONAL** | Value-free billing, webhook processing-failure, mutation-recovery and entitlement-delivery metrics exist. Tested serving-cell rules page on webhook rejections and processing failures, stalled or failing reconciliation, and stuck delivery; provider-event dashboards and billing escalation remain open. [entitlement-delivery.rules.yaml](../.gitops/charts/platform/files/entitlement-delivery.rules.yaml), [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [uptime-probes.rules.yaml](../.gitops/charts/platform/files/uptime-probes.rules.yaml), [entitlement-delivery.rules.test.yaml](../.gitops/charts/platform/testdata/entitlement-delivery.rules.test.yaml), [uptime-probes.rules.test.yaml](../.gitops/charts/platform/testdata/uptime-probes.rules.test.yaml), [billing-and-limits.md](../docs/billing-and-limits.md), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **CONDITIONAL** | Crash-resumable mutation recovery and the dunning contract are tested; refunds have an operator runbook. Live Checkout, webhook, invoice, and downgrade proof is retained. Restore reconciliation, forward-fix drills, and deterministic-failure terminalization remain open. [billing-and-limits.md](../docs/billing-and-limits.md), [billing-transition-rollout.md](../docs/billing-transition-rollout.md), [refund-runbook.md](../docs/refund-runbook.md), [billing_durability_test.go](../internal/billing/lifecycle/billing_durability_test.go), [dunning_contract_test.go](../internal/billing/lifecycle/dunning_contract_test.go) |
| Rollout / canaries | **CONDITIONAL** | General availability at v0.0.267 is recorded with an empty allowlist and no test clock. Retained live proof covers zero-dollar Checkout, signed webhook-to-entitlement, paid invoice, period-end downgrade, and Stripe Tax; a nonzero customer-charge proof remains outstanding. [main.go](../cmd/witself-control-plane/main.go), [billing-and-limits.md](../docs/billing-and-limits.md), [billing-return-pages.md](../docs/billing-return-pages.md), [billing-transition-rollout.md](../docs/billing-transition-rollout.md), [launch-readiness.md](../docs/launch-readiness.md), [commit #c0d319bbcfea3a348bb52c802674a83a0c75435c](https://github.com/witwave-ai/witself/commit/c0d319bbcfea3a348bb52c802674a83a0c75435c), [commit #f5ec4e62601ef119c6f868330060702c58cdfa65](https://github.com/witwave-ai/witself/commit/f5ec4e62601ef119c6f868330060702c58cdfa65), [billing-return-pages.mjs](../infra/cloudflare/control-plane/src/billing-return-pages.mjs) |
| Docs / support | **PASS** | Authority boundaries, supported transition scope, durable mutation design, v0.0.254 incompatibility, the canonical wrapper-owned prior/drain/BEFORE/scan/AFTER ceremony, quarantine, forward-fix-only cutover, and remaining provider gates are documented. [billing-and-limits.md](../docs/billing-and-limits.md), [billing-transition-rollout.md](../docs/billing-transition-rollout.md), [refund-runbook.md](../docs/refund-runbook.md), [runbooks.md](../docs/runbooks.md) |

Open gates:

- `billing-operations` (observability, recovery): Add provider-event dashboards and support escalation, and retain restore reconciliation and a forward-fix drill on the current provider-target lineage; billing metrics and tested failure alerts exist. ([tracking/evidence](../docs/billing-and-limits.md))
- `billing-safety-completion` (bounds / abuse, recovery): Complete bounded completed-receipt retention and operator terminalization of deterministic provider failures without clearing ambiguous work. ([tracking/evidence](../docs/billing-and-limits.md))
- `full-lifecycle-reconciliation` (behavior, recovery): Complete Enterprise transitions, paid-to-paid execution and compensation (subscription schedules beyond the contact-path guard), automated dunning policy or collection mutations, refund mutations, and restore reconciliation. ([tracking/evidence](https://github.com/witwave-ai/witself/issues/33))
- `nonzero-charge-reconciliation` (rollout / canaries): Retain the first nonzero customer-charge reconciliation proof; zero-dollar live Checkout, webhook, invoice, downgrade, Tax activation, and GA cutover are already recorded. ([tracking/evidence](../docs/billing-transition-rollout.md))

<a id="custom-email-domains"></a>

### Custom inbound email domains

Domain request, allowlist, ownership verification, durable journal, recovery, CLI/admin, plan, and route-projection contracts exist, while customer DNS and live delivery remain intentionally dark.

- Implementation: `building`
- Managed rollout: `dark`
- Readiness: **not ready**
- Plan feature keys: `agent_email_custom_domain`
- Plan limit keys: `agent_email_custom_domains_per_account`
- Detailed docs: [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Request, proof, activation journal, recovery, projection, and retirement mechanics exist, but no real DNS/MX/customer-zone delivery has completed. [agent-email.md](../docs/agent-email.md), [agent-email-domain-journal.test.mjs](../infra/cloudflare/control-plane/test/agent-email-domain-journal.test.mjs) |
| Entitlement / policy | **PASS** | Feature entitlement, per-account count, administrative allowlist, authority, and independent inbound-email gate are explicit. [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md) |
| Bounds / abuse | **CONDITIONAL** | Normalized domains, reserved names, ownership proof, count limits, idempotency, and route authority exist; global authority capacity/monitoring and transfer/quarantine governance remain activation gates. [agent-email.md](../docs/agent-email.md), [threat-model.md](../docs/threat-model.md) |
| Observability | **CONDITIONAL** | Journal and route state are inspectable, but DNS verification, delivery, expiration, and capacity alerts are not connected to a tested receiver. [agent-email.md](../docs/agent-email.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **CONDITIONAL** | Recovery journals and route retirement are tested with fakes; authority bootstrap, restore, and customer DNS recovery need a live drill. [agent-email.md](../docs/agent-email.md), [agent-email-domain-journal.test.mjs](../infra/cloudflare/control-plane/test/agent-email-domain-journal.test.mjs) |
| Rollout / canaries | **CONDITIONAL** | All managed activation gates remain dark and no customer domain routes mail to an agent. [agent-email.md](../docs/agent-email.md), [assert-custom-domain-dark.mjs](../infra/cloudflare/control-plane/scripts/assert-custom-domain-dark.mjs) |
| Docs / support | **PASS** | Authority, proof, lifecycle, limits, recovery, security, and dark rollout boundaries are documented. [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md) |

Open gates:

- `alias-dependency-and-plan-replay` (behavior, rollout / canaries): Require an already-authorized realm alias and exercise refresh/claim plus exact plan-lifecycle replay before domain activation. ([tracking/evidence](../docs/agent-email.md))
- `authority-capacity-monitoring` (bounds / abuse, observability): Prove journal health, sealed empty-target restore, and live head-capacity monitoring below the global 10,000-authority-key ceiling. ([tracking/evidence](../docs/agent-email.md))
- `custom-domain-canary` (behavior, recovery, rollout / canaries): Complete a human-controlled domain request, DNS proof, MX route, delivery, retirement, and recovery canary. ([tracking/evidence](../docs/agent-email.md))
- `dns-provider-lane` (observability, rollout / canaries): Implement the production DNS/MX provisioning and verification lane with expiry and alerting. ([tracking/evidence](../docs/agent-email.md))
- `route-authority-drill` (recovery): Exercise authority bootstrap, backup restore, route republishing, and conflict recovery. ([tracking/evidence](../docs/agent-email.md))
- `transfer-quarantine-governance` (behavior, bounds / abuse, recovery): Define and verify ownership transfer, quarantine, conflict, suspension, and retirement governance before customer activation. ([tracking/evidence](../docs/agent-email.md))

<a id="facts"></a>

### Durable facts

Stable subjects, immutable resolved assertions, candidates, typed values, guarded permanent deletion, archive/import, per-agent fact limits, and documented advanced fact policy are implemented. Cross-agent and group fact access remain deferred to the access-policy rock.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Plan feature keys: `facts`
- Plan limit keys: `stored_fact`
- Detailed docs: [fact-service.md](../docs/fact-service.md), [facts-model.md](../docs/facts-model.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Subject resolution, resolved assertions, candidates, conflict-fenced review, typed values, deletion preview/apply, and archive/import are implemented. Stored primary flags and promotion/demotion are targets. [fact-service.md](../docs/fact-service.md), [facts-model.md](../docs/facts-model.md), [fact.go](../internal/server/fact.go), [fact.go](../internal/store/fact.go), [fact_candidate.go](../internal/store/fact_candidate.go) |
| Entitlement / policy | **PASS** | Per-agent stored_fact limits and owner-authorized sensitive reveal and permanent deletion boundaries are enforced. [billing-and-limits.md](../docs/billing-and-limits.md), [fact-service.md](../docs/fact-service.md) |
| Bounds / abuse | **PASS** | Typed-value validation, stable addresses, active-fact counting, revision fences, candidate bounds, and value-safe usage records bound the service. [fact-service.md](../docs/fact-service.md), [facts-model.md](../docs/facts-model.md) |
| Observability | **CONDITIONAL** | Value-free usage/audit records and the accepted serving-cell alert path exist. #357 adds a tested fact DELETE 5xx-ratio rule from HTTP metrics; live loading proof, broader fact-operation instrumentation, and SLOs remain open. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [founder-open-plane.rules.test.yaml](../.gitops/charts/platform/testdata/founder-open-plane.rules.test.yaml), [fact-service.md](../docs/fact-service.md), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md), [metrics.go](../internal/server/metrics.go) |
| Recovery | **PASS** | Immutable assertion history, candidate review, reversible changes, archive/import, and explicit permanent-delete fencing provide recovery semantics. [backup-and-recovery.md](../docs/backup-and-recovery.md), [fact-service.md](../docs/fact-service.md) |
| Rollout / canaries | **CONDITIONAL** | Core behavior is released and permanent fact deletion is enabled on both cells (#312). Retained current-release preview/apply/isolation acceptance remains open. [values.yaml](../.gitops/cells/civo-sandbox-use1-backup/values.yaml), [values.yaml](../.gitops/cells/civo-sandbox-use1-serving/values.yaml), [fact-service.md](../docs/fact-service.md), [launch-readiness.md](../docs/launch-readiness.md), [runbooks.md](../docs/runbooks.md) |
| Docs / support | **PASS** | Core and advanced fact policy are documented in facts-model.md and reconciled with store, routes, and CLI/MCP. Cross-agent and group fact access remain deferred to the access-policy rock. [mcp.go](../cmd/witself/mcp.go), [access-policy.md](../docs/access-policy.md), [fact-service.md](../docs/fact-service.md), [facts-model.md](../docs/facts-model.md), [fact.go](../internal/server/fact.go), [fact_candidate.go](../internal/store/fact_candidate.go), [fact_temporal.go](../internal/store/fact_temporal.go), [fact_value_type.go](../internal/store/fact_value_type.go) |

Open gates:

- `fact-delete-canary` (rollout / canaries): Retain a current-release preview/apply/isolation canary for permanent deletion; #312 already enabled the guarded path on both cells. ([tracking/evidence](../docs/fact-service.md))
- `fact-operations` (observability): Retain live proof for the #357 DELETE failure-ratio rule, define fact SLOs, and instrument remaining fact operations on the shared alert path. ([tracking/evidence](../docs/observability-and-operations.md))

<a id="fleet-deployment-recovery"></a>

### Fleet deployment, backup, and recovery

Signed releases, immutable images, Helm/GitOps cells, schema checks, encrypted restore-verified backups, archive validation, recovery runbooks, and continuous serving-cell monitoring with a tested external receiver are implemented; broad mobility, provider PITR, and multi-cell movement drills remain constrained.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Retained release/cohort evidence: `v0.0.258` — Signed v0.0.258 release, dual-cell restore-verified pre-migration backups, waved rolls of both Civo cells to schema 93, CP and edge attested at 0.0.259, and accepted serving-cell monitoring; broad placement and movement drills remain open.
- Detailed docs: [backup-and-recovery.md](../docs/backup-and-recovery.md), [deployment-cells.md](../docs/deployment-cells.md), [release-and-build.md](../docs/release-and-build.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Build, sign, attest, publish, render, migrate, health-check, archive, backup, restore validation, and GitOps convergence paths are implemented. [backup-and-recovery.md](../docs/backup-and-recovery.md), [release-and-build.md](../docs/release-and-build.md) |
| Entitlement / policy | **PASS** | Control-plane placement authority, accepting-cell policy, cohort gates, schema compatibility, and fleet-admin boundaries are explicit. [deployment-cells.md](../docs/deployment-cells.md), [governance-and-support.md](../docs/governance-and-support.md) |
| Bounds / abuse | **PASS** | Immutable digests, migration locks, bounded workers, schema floors, placement freezes, exact cohorts, encrypted artifact permissions, and a fail-closed roll-cell gate that verifies pre-migration backup evidence before any values edit constrain rollout risk. [backup_evidence_cmd.go](../cmd/witself-admin/backup_evidence_cmd.go), [deployment-cells.md](../docs/deployment-cells.md), [release-and-build.md](../docs/release-and-build.md) |
| Observability | **CONDITIONAL** | The replacement cell enables scraping, PVC metrics, routing, and PagerDuty/dead-man receivers. Former-cell acceptance (#267) does not cover recovery. The chart has 31 rules, including five product-family rules with promtool tests (#357); live loading and backup/future-cell monitoring need retained proof. [values.yaml](../.gitops/cells/civo-sandbox-use1-serving/values.yaml), [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [founder-open-plane.rules.test.yaml](../.gitops/charts/platform/testdata/founder-open-plane.rules.test.yaml), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md), [commit #50976cadc1816c1a2f37a92e2a818cb0218a1eac](https://github.com/witwave-ai/witself/commit/50976cadc1816c1a2f37a92e2a818cb0218a1eac) |
| Recovery | **CONDITIONAL** | Pre-migration backups and restore validation exist. Daily age-encrypted PostgreSQL dumps to R2 and staleness/failure alerts are implemented, default off. Credentialed activation, scheduled restore evidence, provider PITR, production restore, and multi-cell movement drills remain incomplete. [civo-postgres-backup.yaml](../.gitops/charts/apps/templates/civo-postgres-backup.yaml), [postgres-backup.rules.yaml](../.gitops/charts/platform/files/postgres-backup.rules.yaml), [backup_evidence_cmd.go](../cmd/witself-admin/backup_evidence_cmd.go), [backup-and-recovery.md](../docs/backup-and-recovery.md), [deployment-cells.md](../docs/deployment-cells.md) |
| Rollout / canaries | **CONDITIONAL** | v0.0.258 passed release and waved dual-cell rolls with restore-verified pre-migration backup evidence for both cells, converging both Civo cells at schema 93 with control plane and edge attested at 0.0.259; the backup cell remains a non-accepting validation target and placement stays paused. [deployment-cells.md](../docs/deployment-cells.md), [tag #v0.0.258](https://github.com/witwave-ai/witself/releases/tag/v0.0.258) |
| Docs / support | **PASS** | Release, GitOps, migration, backup, restore, cell movement, and incident procedures are documented. [backup-and-recovery.md](../docs/backup-and-recovery.md), [deployment-cells.md](../docs/deployment-cells.md), [runbooks.md](../docs/runbooks.md) |

Open gates:

- `continuous-platform-alerting` (observability): Retain live loading and evaluation evidence for the five #357 rules, and extend monitoring to the backup and future accepting cells; serving-cell scraping, routing, and receiver acceptance are already recorded. ([tracking/evidence](../docs/observability-and-operations.md))
- `provider-pitr-drill` (recovery): Enable and retain provider PITR plus a committed production-grade restore rehearsal. ([tracking/evidence](https://github.com/witwave-ai/witself/issues/68))
- `schema-converged-movement` (rollout / canaries): Upgrade every possible accepting destination, verify capacity monitoring, and complete a directed move before resuming placement. ([tracking/evidence](../docs/deployment-cells.md))

<a id="identity-tenancy"></a>

### Accounts, realms, agents, and tokens

Account, realm, agent, token, role, suspension, and transactional realm/agent/operator-seat capacity enforcement form the shared identity spine; managed evidence is narrow, operator-seat caps are set per plan (1/3/25, Enterprise unlimited), and the legacy total-agent cap remains a compatibility floor.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Plan limit keys: `agents`, `agents_per_realm`, `operator_seats`, `realms`
- Detailed docs: [authorization-and-roles.md](../docs/authorization-and-roles.md), [billing-and-limits.md](../docs/billing-and-limits.md), [data-model.md](../docs/data-model.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Account provisioning, realm and agent lifecycle, tokens, roles, suspension, concurrency, deletion, archive/import, and capacity boundaries are implemented and tested. [data-model.md](../docs/data-model.md), [resource_limit_integration_test.go](../internal/store/resource_limit_integration_test.go) |
| Entitlement / policy | **PASS** | Resolved realms, agents, agents-per-realm, and operator-seat limits are transactionally enforced per account (creates refuse past the seat cap; downgrades refuse while headcount exceeds the target plan) with audited overrides and explicit unlimited semantics. [billing-and-limits.md](../docs/billing-and-limits.md), [operator_seats_integration_test.go](../internal/store/operator_seats_integration_test.go), [resource_limit_integration_test.go](../internal/store/resource_limit_integration_test.go) |
| Bounds / abuse | **PASS** | Row locks, exact counters, concurrent creation tests, token hashing, role checks, lifecycle fences, and legacy rollback floors constrain identity mutation. [authorization-and-roles.md](../docs/authorization-and-roles.md), [resource_limit_integration_test.go](../internal/store/resource_limit_integration_test.go) |
| Observability | **CONDITIONAL** | Audit, usage, capacity, token, and lifecycle state are inspectable, and a tested external alert path now exists on the monitoring plane, but no unified identity-capacity dashboard or identity-specific alert rules are connected to it. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **PASS** | Idempotent provisioning, immutable identifiers, token rotation, suspension, archive/import, and lifecycle receipts preserve identity across retries and movement. [backup-and-recovery.md](../docs/backup-and-recovery.md), [token-lifecycle.md](../docs/token-lifecycle.md) |
| Rollout / canaries | **CONDITIONAL** | The identity spine is live and released, but the repository does not retain a current multi-plan capacity and Founder-override acceptance record. [billing-and-limits.md](../docs/billing-and-limits.md), [runbooks.md](../docs/runbooks.md) |
| Docs / support | **PASS** | Identity, roles, token lifecycle, data model, plan limits, admin overrides, and account operations are documented. [authorization-and-roles.md](../docs/authorization-and-roles.md), [billing-and-limits.md](../docs/billing-and-limits.md), [token-lifecycle.md](../docs/token-lifecycle.md) |

Open gates:

- `identity-capacity-alerting` (observability): Add a value-free dashboard and alert path for realm, agent, token, and lifecycle capacity or drift. ([tracking/evidence](../docs/observability-and-operations.md))
- `multi-plan-capacity-canary` (rollout / canaries): Retain current boundary, concurrency, upgrade, downgrade, and Founder-unlimited evidence from managed accounts. ([tracking/evidence](../docs/billing-and-limits.md))

<a id="local-cell-lifecycle-core"></a>

### Disposable local cell lifecycle core

A caller-owned lifecycle core and opt-in Unix service adapters manage isolated PostgreSQL, server and worker processes. Five native lifecycle receipts, Windows control foundations and offline delivery verification are recorded. Supported product installation and acceptance remain open; no live activation is claimed.

- Implementation: `implemented`
- Managed rollout: `dark`
- Readiness: **not ready**
- Detailed docs: [implementation-plan.md](../docs/research/local-cell/implementation-plan.md), [doc.go](../internal/localcell/doc.go)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Disposable lifecycle, ownership, interruption repair and data-preserving removal are covered. The plan retains native PostgreSQL 16 receipts on five platform rows; Windows 11 owner acceptance and supported product integration remain open. [implementation-plan.md](../docs/research/local-cell/implementation-plan.md), [lifecycle.go](../internal/localcell/lifecycle.go), [lifecycle_hermetic_test.go](../internal/localcell/lifecycle_hermetic_test.go), [lifecycle_integration_test.go](../internal/localcell/lifecycle_integration_test.go), [main.go](../internal/tools/localcellharness/main.go) |
| Entitlement / policy | **CONDITIONAL** | Lifecycle and services remain dark. Cold checkpoint create, inspect, delete and repair-journal require a per-call selector. Inspect can emit next_action and next_command. Repair needs explicit consent. Local routes and console trust exist. Standalone policy, operator bootstrap and enrollment authority remain gates. [implementation-plan.md](../docs/research/local-cell/implementation-plan.md) |
| Bounds / abuse | **CONDITIONAL** | Locks, process identity, private roots/spools, explicit child environments and loopback ports bound disposable cells. Windows lifecycle/spool DACL privacy and Job Object child isolation are implemented; two-user and minimum-OS acceptance remain open. [environment_test.go](../internal/localcell/environment_test.go), [files_windows.go](../internal/localcell/files_windows.go), [launch_windows.go](../internal/localcell/launch_windows.go), [lock_test.go](../internal/localcell/lock_test.go), [safety_test.go](../internal/localcell/safety_test.go), [spool_windows.go](../internal/runtimeconfig/spool_windows.go) |
| Observability | **PASS** | Inspect exposes lock, process identity and interrupted-operation state; status adds readiness results. An append-only operation journal and private component logs support harness diagnosis. [files_test.go](../internal/localcell/files_test.go), [lifecycle.go](../internal/localcell/lifecycle.go) |
| Recovery | **CONDITIONAL** | Journal repair and failed-start rollback preserve PostgreSQL data. Start preflights each component and retries an attributable bind conflict once within the readiness budget. Bounded migration cancellation and opt-in worker restart landed; systemd and launchd adapters exist. Only explicit purge removes live data. [lifecycle.go](../internal/localcell/lifecycle.go), [lifecycle_integration_test.go](../internal/localcell/lifecycle_integration_test.go), [lifecycle_lost_port_test.go](../internal/localcell/lifecycle_lost_port_test.go), [service_launchd.go](../internal/localcell/service_launchd.go), [service_systemd.go](../internal/localcell/service_systemd.go), [migrate.go](../internal/store/migrate.go), [restart_test.go](../internal/worker/restart_test.go) |
| Rollout / canaries | **CONDITIONAL** | Dark foundations include opt-in Unix services, offline component verification and channel handoff. Windows task/service delivery, trust-state ACL persistence, production signing custody, clean-machine acceptance and local-product canaries remain open. [implementation-plan.md](../docs/research/local-cell/implementation-plan.md) |
| Docs / support | **PASS** | Package documentation describes the private layout, exclusive ownership, operation semantics and deferred delivery work; the plan records this bounded M1 foundation. [implementation-plan.md](../docs/research/local-cell/implementation-plan.md), [doc.go](../internal/localcell/doc.go) |

Open gates:

- `local-lifecycle-platform-and-delivery` (behavior, bounds / abuse, recovery, rollout / canaries): Complete Windows task delivery and trust-state ACL persistence, production signing custody, execution binding, clean-machine/update/restore proof, minimum-OS and resource budgets, and remaining session/isolation receipts before a separately authorized rollout. ([tracking/evidence](../docs/research/local-cell/implementation-plan.md))
- `local-lifecycle-product-policy` (entitlement / policy): Complete standalone policy, operator bootstrap, full offline acceptance, lifecycle/route integration and enrollment authority before exposing a supported local product. ([tracking/evidence](../docs/research/local-cell/implementation-plan.md))

<a id="local-connection-routes"></a>

### Explicit local connection routes

Named accounts can select a loopback HTTP connection route for CLI, MCP, hooks and independently verified console management without directory access. Activation probes version and atomically replaces config. Inert unless a route is set; no defaults or token locations change.

- Implementation: `implemented`
- Managed rollout: `dark`
- Readiness: **not ready**
- Detailed docs: [cli-command-surface.md](../docs/cli-command-surface.md), [implementation-plan.md](../docs/research/local-cell/implementation-plan.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Operator, agent and domain connections recheck the route and account ID after reading credentials. Hooks reload each event. MCP refuses changes to the startup route or account ID and still verifies identity. [integration.go](../cmd/witself/integration.go), [main.go](../cmd/witself/main.go), [mcp.go](../cmd/witself/mcp.go) |
| Entitlement / policy | **PASS** | Account plan and billing commands refuse routed accounts even with an explicit endpoint. Console management verifies a distinct operator at the matching local route origin and refuses stale routes. Explicit endpoint/token-file consoles remain agent-only; no hosted entitlements are granted. [account_console.go](../cmd/witself/account_console.go), [account_console_route_test.go](../cmd/witself/account_console_route_test.go), [plan.go](../cmd/witself/plan.go) |
| Bounds / abuse | **PASS** | Unknown kinds and non-HTTP or non-loopback endpoints fail closed. Activation probes are bounded, unauthenticated and do not follow redirects. [account_route.go](../cmd/witself/account_route.go), [account_route_test.go](../cmd/witself/account_route_test.go), [local.go](../internal/local/local.go) |
| Observability | **PASS** | Route show exposes only the kind and endpoint. Set and clear name affected integrations and advise restarting clients. Validation and probe errors omit supplied values and response bodies. [account_route.go](../cmd/witself/account_route.go), [account_route_test.go](../cmd/witself/account_route_test.go) |
| Recovery | **PASS** | Same-directory temporary writes and rename preserve valid config through interruption and concurrent reads. Clear restores directory routing. Reinstall drops saved connection settings for a different account and skips an endpoint that conflicts with a local route unless paired with a token file. [cli-command-surface.md](../docs/cli-command-surface.md), [local.go](../internal/local/local.go) |
| Rollout / canaries | **CONDITIONAL** | S3 routes and S4 console trust are merged, with no live activation. Standalone operator bootstrap and policy, full offline inventory proof, lifecycle integration and a supported local-product canary remain separate work. [implementation-plan.md](../docs/research/local-cell/implementation-plan.md) |
| Docs / support | **PASS** | CLI docs specify route commands, config shape, loopback validation, per-event hooks, MCP restart, hosted-only billing and independent console route trust. [cli-command-surface.md](../docs/cli-command-surface.md), [operator-auth.md](../docs/operator-auth.md), [runbooks.md](../docs/runbooks.md) |

Open gates:

- `local-connection-product-canary` (rollout / canaries): Complete standalone operator bootstrap and policy, full offline inventory proof and lifecycle integration, then separately authorize a local-product canary. Live MCP re-binding is deferred. ([tracking/evidence](../docs/research/local-cell/implementation-plan.md))

<a id="local-runtime-configuration"></a>

### Inactive local runtime configuration

WITSELF_RUNTIME=local selects private listeners, required database and spool storage, database/schema/account readiness, forbidden ambient configuration checks, and an explicit worker job allowlist. Unset or empty preserves hosted behavior; no live activation or installer is included.

- Implementation: `implemented`
- Managed rollout: `dark`
- Readiness: **not ready**
- Detailed docs: [api-routes.md](../docs/api-routes.md), [implementation-plan.md](../docs/research/local-cell/implementation-plan.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | The explicit local switch rejects unsafe configuration and limits worker registration; readiness checks the attached database and active bootstrap account, and version reports its applied schema. [local_runtime_test.go](../cmd/witself-server/local_runtime_test.go), [local_runtime.go](../cmd/witself-worker/local_runtime.go), [config.go](../internal/runtimeconfig/config.go), [local_runtime_test.go](../internal/server/local_runtime_test.go) |
| Entitlement / policy | **CONDITIONAL** | S2 supplies installation identity; S3/S4 supply explicit local routes and console trust. Standalone policy, operator bootstrap and enrollment authority remain open; the runtime account-id check is limited to the bootstrap account. [implementation-plan.md](../docs/research/local-cell/implementation-plan.md), [route.go](../internal/local/route.go), [lifecycle.go](../internal/localcell/lifecycle.go) |
| Bounds / abuse | **PASS** | Local startup requires loopback listeners and a private owned spool, including Windows DACL checks. It refuses hosted provision/backup/billing/email configuration and excludes purge, retention, outbound dispatch and support age-out jobs. [config.go](../internal/runtimeconfig/config.go), [spool.go](../internal/runtimeconfig/spool.go), [spool_windows.go](../internal/runtimeconfig/spool_windows.go), [local_runtime_test.go](../internal/server/local_runtime_test.go), [spool_sweep.go](../internal/server/spool_sweep.go) |
| Observability | **PASS** | Local readiness and the version endpoint expose database health and applied schema without changing hosted response shapes. Readiness fails on a schema mismatch or missing/inactive bootstrap account. [local_runtime_test.go](../cmd/witself-server/local_runtime_test.go), [api-routes.md](../docs/api-routes.md), [local_runtime_test.go](../internal/server/local_runtime_test.go), [local_runtime_test.go](../internal/store/local_runtime_test.go) |
| Recovery | **CONDITIONAL** | Removing the explicit switch restores hosted configuration. S2 owns disposable lifecycle/interruption recovery; R1 adds bounded migration cancellation and opt-in job restarts. Unix service adapters exist; product update/restore acceptance remains open. [implementation-plan.md](../docs/research/local-cell/implementation-plan.md), [lifecycle.go](../internal/localcell/lifecycle.go), [migrate.go](../internal/store/migrate.go), [restart_test.go](../internal/worker/restart_test.go) |
| Rollout / canaries | **CONDITIONAL** | Inactive by default. Five native PostgreSQL lifecycle receipts and opt-in Unix service foundations are recorded; Windows task delivery, platform packaging, clean-machine acceptance and local-product canaries remain open. [implementation-plan.md](../docs/research/local-cell/implementation-plan.md) |
| Docs / support | **PASS** | API documentation distinguishes hosted readiness/version behavior from the local runtime configuration; the implementation plan retains the remaining product and lifecycle boundaries. [api-routes.md](../docs/api-routes.md), [implementation-plan.md](../docs/research/local-cell/implementation-plan.md) |

Open gates:

- `local-lifecycle-and-platform-acceptance` (recovery, rollout / canaries): Complete platform delivery, execution binding, update/restore and clean-machine proof, remaining native session/isolation receipts and resource budgets, then separately authorize a local-product canary. Existing lifecycle foundations remain dark. ([tracking/evidence](../docs/research/local-cell/implementation-plan.md))
- `local-standalone-policy-and-identity` (entitlement / policy): Complete standalone policy, operator bootstrap, full offline acceptance and enrollment authority; integrate the implemented installation identity, routes and console trust before enabling a supported local product. ([tracking/evidence](../docs/research/local-cell/implementation-plan.md))

<a id="managed-support"></a>

### Managed support

Support tickets, audit, archive/import, plan-entitlement admission, per-account creation limits, and first-response breach alerts are implemented. Awaiting-customer age-out defaults off; the AI responder and support@ intake stay dark, and a rollout canary remains open.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Plan feature keys: `support`
- Detailed docs: [api-routes.md](../docs/api-routes.md), [cli-command-surface.md](../docs/cli-command-surface.md), [governance-and-support.md](../docs/governance-and-support.md), [self-host-support.md](../docs/self-host-support.md), [support-admission-age-out-evidence.md](../docs/support-admission-age-out-evidence.md), [support-policy.md](../docs/support-policy.md), [support-runner.md](../docs/support-runner.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Ticket open, list, show, reply, close, bounded state transitions, tenant CLI/API, fleet-admin CLI/TUI, audit, and archive/import are implemented and tested. [api-routes.md](../docs/api-routes.md), [support_test.go](../internal/store/support_test.go) |
| Entitlement / policy | **PASS** | Support is a plan entitlement enforced at ticket admission: an applied plan snapshot without the support feature cannot open tickets, pre-snapshot accounts are not locked out, and support_policy stays an independent audited fleet-operator switch; Personal carries no support feature and the policy documents this. [support-policy.md](../docs/support-policy.md), [support_entitlement_test.go](../internal/server/support_entitlement_test.go), [support.go](../internal/store/support.go), [support_entitlement_integration_test.go](../internal/store/support_entitlement_integration_test.go), [plans.json](../web/plans/plans.json) |
| Bounds / abuse | **CONDITIONAL** | Subjects, bodies, pages, roles, states, and value exposure are bounded; closed-account purge deletes tickets after the 30-day closure grace. API/CLI ticket creation is rate-limited per account; a default-off bounded worker resolves stale awaiting-customer tickets after a human reply. Attachment handling remains absent. [values.yaml](../.gitops/cells/civo-sandbox-use1-serving/values.yaml), [data-retention-policy.md](../docs/data-retention-policy.md), [security-policy.md](../docs/security-policy.md), [support-admission-age-out-evidence.md](../docs/support-admission-age-out-evidence.md), [index.js](../infra/cloudflare/support-email-intake/src/index.js), [support.go](../internal/store/support.go), [support_email.go](../internal/store/support_email.go), [support_limits_test.go](../internal/store/support_limits_test.go) |
| Observability | **PASS** | Value-free first-response SLO gauges (unanswered tickets, oldest unanswered age, and an up guard) render on every cell, and the WitselfSupportFirstResponseBreach rule rides the live PagerDuty-routed monitoring stack with serving-cell verification recorded in the launch plan; the admin TUI exposes ticket state and age. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [tui_model.go](../cmd/witself-admin/tui_model.go), [launch-readiness.md](../docs/launch-readiness.md), [metrics.go](../internal/server/metrics.go), [support_slo_integration_test.go](../internal/store/support_slo_integration_test.go) |
| Recovery | **PASS** | Tickets and messages are durable, audited, included in account archive/import, and remain available for administrator continuity across account-policy changes. [backup-and-recovery.md](../docs/backup-and-recovery.md), [support_test.go](../internal/store/support_test.go) |
| Rollout / canaries | **CONDITIONAL** | The support surface is implemented, but there is no retained plan-entitlement canary, selected support cohort declaration, or production SLA launch evidence. [billing-and-limits.md](../docs/billing-and-limits.md), [governance-and-support.md](../docs/governance-and-support.md) |
| Docs / support | **PASS** | The managed support policy is published: plan entitlement, channels with launch-status notes, a one-business-day first-response promise, AI-first staffing with a fixed human-escalation set, severities, refund/security/deletion paths, and incident communications; the AI runner is documented separately. [governance-and-support.md](../docs/governance-and-support.md), [self-host-support.md](../docs/self-host-support.md), [support-policy.md](../docs/support-policy.md), [support-runner.md](../docs/support-runner.md) |

Open gates:

- `support-abuse-retention` (bounds / abuse): Add bounded evidence-attachment handling; per-account API/CLI rate limiting and a default-off bounded awaiting-customer age-out worker are implemented. ([tracking/evidence](../internal/store/support.go))
- `support-rollout-canary` (rollout / canaries): Run a selected-account case from intake through escalation, resolution, export, retention, and customer closure before advertising the benefit. ([tracking/evidence](../docs/governance-and-support.md))

<a id="narrative-memory"></a>

### Narrative memory and curation

Capture, versioned recall, lexical and client-vector retrieval, fenced client-authored curation, guarded deletion, archive/import, hydration, and per-agent memory limits are implemented but not production-certified across runtimes and clouds.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Plan feature keys: `memory`
- Plan limit keys: `stored_memory`
- Detailed docs: [memory-runtime-acceptance.md](../docs/memory-runtime-acceptance.md), [narrative-memory-and-curation.md](../docs/narrative-memory-and-curation.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Capture, recall, revision, relations, evidence, curation plan/apply/rollback, hydration, archive/import, and guarded deletion are implemented across store, API, CLI, and MCP. [narrative-memory-and-curation.md](../docs/narrative-memory-and-curation.md), [memory_curation_hardening_integration_test.go](../internal/store/memory_curation_hardening_integration_test.go) |
| Entitlement / policy | **PASS** | Per-agent stored_memory limits, owner authority, sensitive broad-redaction, cross-agent isolation, and explicit deletion authorization are enforced. [billing-and-limits.md](../docs/billing-and-limits.md), [narrative-memory-and-curation.md](../docs/narrative-memory-and-curation.md) |
| Bounds / abuse | **PASS** | Payload, evidence, action, page, lease, revision, vector, result, and active-head bounds protect storage and curation; salience is ranking metadata, not a separate quota. [narrative-memory-and-curation.md](../docs/narrative-memory-and-curation.md), [threat-model.md](../docs/threat-model.md) |
| Observability | **CONDITIONAL** | Value-free memory, curation, worker and quality evidence schemas exist; curation transition, lease, queue-age and pending metrics and the witself-memory rules are implemented, but memoryAlerts.enabled is false on every cell, so the rules are off; the sandbox serving cell sends generic alerts to a tested receiver. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [memory.rules.yaml](../.gitops/charts/platform/files/memory.rules.yaml), [launch-readiness.md](../docs/launch-readiness.md), [memory-load-quality.md](../docs/memory-load-quality.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **PASS** | Immutable versions, rollback, lease recovery, dead-letter handling, evidence preservation, archive/import, and rebuildable search projections provide recovery paths. [backup-and-recovery.md](../docs/backup-and-recovery.md), [narrative-memory-and-curation.md](../docs/narrative-memory-and-curation.md) |
| Rollout / canaries | **CONDITIONAL** | The feature is released and used, but multi-cloud conformance, signed-in provider-runtime acceptance, and retained load/quality certification are incomplete. [memory-cloud-conformance.md](../docs/memory-cloud-conformance.md), [memory-runtime-acceptance.md](../docs/memory-runtime-acceptance.md) |
| Docs / support | **CONDITIONAL** | The current client-side inference model is documented, but historical server-embedding and server-decryption language still needs systematic consistency cleanup. [narrative-memory-and-curation.md](../docs/narrative-memory-and-curation.md), [v0-scope.md](../docs/v0-scope.md) |

Open gates:

- `docs-contract-consistency` (docs / support): Remove or clearly mark stale historical server-inference and sealed-plane claims that conflict with current architecture. ([tracking/evidence](https://github.com/witwave-ai/witself/issues/47))
- `live-runtime-acceptance` (rollout / canaries): Run and retain signed-in acceptance across the supported provider-runtime matrix. ([tracking/evidence](https://github.com/witwave-ai/witself/issues/45))
- `load-quality-certification` (rollout / canaries): Run the deterministic load, relevance, isolation, export, and hybrid-recall thresholds on production-shaped infrastructure. ([tracking/evidence](https://github.com/witwave-ai/witself/issues/46))
- `memory-production-alerting` (observability): Enable the implemented witself-memory rule group on serving cells after a measured baseline, then retain firing and resolved receiver evidence and multi-environment SLO evidence. ([tracking/evidence](../docs/observability-and-operations.md))
- `multi-cloud-conformance` (rollout / canaries): Complete the account-move and archive/restore matrix on AWS, Google Cloud, and Azure targets. ([tracking/evidence](https://github.com/witwave-ai/witself/issues/44))

<a id="operator-authentication"></a>

### Managed operator authentication

Managed account create/adopt, bootstrap exchange, account roles, and token mint/revoke are implemented. Hosted browser PKCE, device-code sessions, refresh, logout, and OS credential-store custody remain targets.

- Implementation: `specified`
- Managed rollout: `not started`
- Readiness: **not ready**
- Detailed docs: [operator-auth.md](../docs/operator-auth.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | The hosted browser, callback, device-code, status, refresh, logout, and revocation flows are specified but not implemented in the CLI or control plane. [main.go](../cmd/witself/main.go), [operator-auth.md](../docs/operator-auth.md) |
| Entitlement / policy | **CONDITIONAL** | Operator roles and scopes are documented, but a managed human session does not yet carry and refresh that authorization contract. [authorization-and-roles.md](../docs/authorization-and-roles.md), [operator-auth.md](../docs/operator-auth.md) |
| Bounds / abuse | **CONDITIONAL** | PKCE, short-lived codes, hosted-session revocation, and OS credential-store custody remain targets without executable replay, phishing, callback, or device-code abuse tests; ordinary token revocation already exists. [operator-auth.md](../docs/operator-auth.md), [threat-model.md](../docs/threat-model.md) |
| Observability | **CONDITIONAL** | No value-free login, refresh, revocation, callback, device-code, or abuse metrics and alert path exist for the target managed flow. [observability-and-operations.md](../docs/observability-and-operations.md), [operator-auth.md](../docs/operator-auth.md) |
| Recovery | **CONDITIONAL** | Hosted-session revocation, credential-store fallback, lost-device recovery, and provider outage behavior remain target work requiring contracts, implementation, and drills. [operator-auth.md](../docs/operator-auth.md) |
| Rollout / canaries | **CONDITIONAL** | No dark managed cohort, hosted callback, device-code, multi-platform credential-store, or revocation canary exists. [operator-auth.md](../docs/operator-auth.md) |
| Docs / support | **PASS** | operator-auth-contract-reconciliation is complete: onboarding, roles, bootstrap/whoami wire shapes, and current CLI token lifecycle are pinned; hosted sessions and policy/group authority remain explicit targets. [main.go](../cmd/witself/main.go), [api-contract.md](../docs/api-contract.md), [operator-auth.md](../docs/operator-auth.md), [server.go](../internal/server/server.go), [auth.go](../internal/store/auth.go), [operator.go](../internal/store/operator.go) |

Open gates:

- `operator-auth-core-implementation` (behavior, bounds / abuse, entitlement / policy, recovery): Implement hosted PKCE and device-code sessions, refresh, revocation, secure local custody, lost-device recovery, authorization propagation, and hostile-flow tests. ([tracking/evidence](../docs/operator-auth.md))
- `operator-auth-operations` (observability): Add value-free login, callback, device-code, refresh, revocation, failure, and abuse metrics with SLOs and a tested receiver. ([tracking/evidence](../docs/observability-and-operations.md))
- `operator-auth-release-canary` (rollout / canaries): Ship behind a dark operator cohort and retain browser, headless, refresh, revoke, lost-device, and cross-platform credential-store acceptance. ([tracking/evidence](../docs/operator-auth.md))

<a id="plan-enforcement"></a>

### Plans, limits, and account overrides

Personal, Professional, and Team are available through general self-service billing; Enterprise remains contact-only. The validated plan catalog defines prices, entitlements, limits, and policies; the control plane resolves snapshots and cells enforce them with audited account overrides.

- Implementation: `implemented`
- Managed rollout: `general`
- Readiness: **conditional**
- Detailed docs: [billing-and-limits.md](../docs/billing-and-limits.md), [plans.json](../web/plans/plans.json)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Catalog load, pricing projection, account plan state, effective snapshots, limit resolution, overrides, and admin inspection are implemented and tested. [billing-and-limits.md](../docs/billing-and-limits.md), [plans_test.go](../internal/plans/plans_test.go) |
| Entitlement / policy | **PASS** | Plans remain global control-plane truth while cells store only resolved account behavior; per-account overrides change operation without rewriting price or plan identity. [billing-and-limits.md](../docs/billing-and-limits.md), [plans.json](../web/plans/plans.json) |
| Bounds / abuse | **PASS** | Commercial limits are bounded by independent platform ceilings, missing keys have explicit unlimited semantics, and invalid zero or oversized policies fail closed. [billing-and-limits.md](../docs/billing-and-limits.md), [plans.go](../internal/plans/plans.go) |
| Observability | **PASS** | Authoritative CP reconciliation results expose value-free pending and unverified delivery observations over complete traversals, with explicit unavailable/stale states and separately gated default-off alerts; live rollout remains an operator step. [entitlement-delivery.rules.yaml](../.gitops/charts/platform/files/entitlement-delivery.rules.yaml), [billing-and-limits.md](../docs/billing-and-limits.md), [entitlement-delivery-metrics.test.mjs](../infra/cloudflare/control-plane/test/entitlement-delivery-metrics.test.mjs), [plan_lifecycle_test.go](../internal/cpserver/plan_lifecycle_test.go) |
| Recovery | **PASS** | Resolved snapshots, version floors, overrides, usage events, and account archive/import preserve policy state across retries and movement. [backup-and-recovery.md](../docs/backup-and-recovery.md), [billing-and-limits.md](../docs/billing-and-limits.md) |
| Rollout / canaries | **CONDITIONAL** | Professional and Team checkout is generally available (#307/#308); operator seats remain 1/3/25 for Personal/Professional/Team. Enterprise is contact-only. Broader dependent-feature enrollment and current per-account override acceptance remain open. [billing-and-limits.md](../docs/billing-and-limits.md), [launch-readiness.md](../docs/launch-readiness.md), [plans.json](../web/plans/plans.json) |
| Docs / support | **PASS** | Pricing direction, limits, retention, account overrides, authority split, and unavailable-plan behavior are documented. [billing-and-limits.md](../docs/billing-and-limits.md), [plans.json](../web/plans/plans.json) |

Open gates:

- `enterprise-activation` (rollout / canaries): Keep Enterprise unavailable until its dependent features and billing transitions meet their gates; Professional and Team customer checkout is already generally available. ([tracking/evidence](../web/plans/plans.json))
- `paid-plan-feature-acceptance` (rollout / canaries): Verify broader paid-plan email enrollment and current per-account overrides against resolved snapshots; checkout availability and support entitlement enforcement are already implemented. ([tracking/evidence](../web/plans/plans.json))

<a id="realm-email-aliases"></a>

### Realm email aliases

Permanent canonical agent.realm-ID addresses are implemented independently from memorable realm aliases; alias reservation, lifecycle, admin controls, limits, and recovery exist while edge delivery remains dark.

- Implementation: `implemented`
- Managed rollout: `dark`
- Readiness: **not ready**
- Plan feature keys: `agent_email_realm_alias`
- Plan limit keys: `agent_email_realm_aliases_per_realm`
- Detailed docs: [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Claim, reserve, activate, downgrade grace, retire, tombstone, project, CLI, and admin behavior exist; real alias delivery remains disabled. [agent-email.md](../docs/agent-email.md), [realm-email-alias-journal.test.mjs](../infra/cloudflare/control-plane/test/realm-email-alias-journal.test.mjs) |
| Entitlement / policy | **PASS** | Alias entitlement and per-realm count are separate from inbound email; reserved names and service-admin controls are globally authoritative. [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md) |
| Bounds / abuse | **CONDITIONAL** | Normalization, exact count, reserved words, tombstones, ownership, and immutable canonical fallback are enforced; request-rate and enumeration pressure need a dedicated edge guard. [agent-email.md](../docs/agent-email.md), [threat-model.md](../docs/threat-model.md) |
| Observability | **CONDITIONAL** | Journal and route state are inspectable, but alias conflicts, projection lag, delivery, and expiry are not wired to continuous alerts. [agent-email.md](../docs/agent-email.md), [observability-and-operations.md](../docs/observability-and-operations.md) |
| Recovery | **CONDITIONAL** | Durable journals, tombstones, canonical fallback, retirement, and retry tests exist; move and route-republication recovery need a live drill. [agent-email.md](../docs/agent-email.md), [realm-email-alias-journal.test.mjs](../infra/cloudflare/control-plane/test/realm-email-alias-journal.test.mjs) |
| Rollout / canaries | **CONDITIONAL** | The receive edge alias gate remains off and no managed customer alias delivers mail. [agent-email.md](../docs/agent-email.md), [assert-custom-domain-dark.mjs](../infra/cloudflare/control-plane/scripts/assert-custom-domain-dark.mjs) |
| Docs / support | **PASS** | Canonical fallback, reserved terms, request lifecycle, limits, downgrade, retirement, and rollout requirements are documented. [agent-email.md](../docs/agent-email.md), [billing-and-limits.md](../docs/billing-and-limits.md) |

Open gates:

- `alias-canonical-inventory` (behavior, rollout / canaries): Converge the complete canonical address inventory before any alias delivery is enabled. ([tracking/evidence](../docs/agent-email.md))
- `alias-operations-alerting` (observability): Connect alias conflicts, projection lag, delivery, route coverage, and expiry metrics to continuous alerts and a tested external receiver. ([tracking/evidence](../docs/observability-and-operations.md))
- `alias-request-rate-guard` (bounds / abuse): Add and test a request and enumeration guard at the global alias authority. ([tracking/evidence](../docs/threat-model.md))
- `alias-route-coverage` (behavior, rollout / canaries): Prove managed-domain catch-all or equivalent full route coverage before enabling alias delivery. ([tracking/evidence](../docs/agent-email.md))
- `alias-route-recovery` (recovery): Exercise account movement, projection replay, retirement, tombstone, and canonical fallback recovery. ([tracking/evidence](../docs/agent-email.md))
- `live-alias-canary` (behavior, rollout / canaries): Enable one selected alias and retain request-through-delivery and downgrade-grace evidence before widening. ([tracking/evidence](../docs/agent-email.md))

<a id="realm-messaging"></a>

### Realm-local messaging

Durable same-realm direct and fan-out messaging, mailbox claims, retention, account entitlements, rate limits, and installed-once foreground routing are implemented; cross-realm delivery and waking clients are explicitly outside the core.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Retained release/cohort evidence: `v0.0.172` — Same-realm messaging-core completion; current message-retention enforcement is excluded.
- Plan feature keys: `messaging`
- Plan limit keys: `message_delivered_per_realm_minute`, `message_delivered_per_recipient_minute`, `message_sent_per_agent_minute`
- Plan policy keys: `message_retention_days`, `messaging_entitlement_version`
- Detailed docs: [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md), [inter-agent-messaging.md](../docs/inter-agent-messaging.md), [message-retention.md](../docs/message-retention.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Send, list, fan-out, listen, claim, acknowledge, release, escalation, disabled behavior, and whole-thread retention are implemented and tested. [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md), [inter-agent-messaging.md](../docs/inter-agent-messaging.md) |
| Entitlement / policy | **PASS** | Personal is disabled; enabled plans and account overrides take effect without reinstall, and same-realm authority fails closed. [billing-and-limits.md](../docs/billing-and-limits.md), [inter-agent-messaging.md](../docs/inter-agent-messaging.md) |
| Bounds / abuse | **PASS** | Payload, fan-out, per-agent, per-realm, per-recipient, claim, retry, escalation, and retention bounds are enforced with independent platform ceilings. [inter-agent-messaging.md](../docs/inter-agent-messaging.md), [message-retention.md](../docs/message-retention.md) |
| Observability | **CONDITIONAL** | The accepted serving-cell alert path covers generic worker health. #357 adds a tested message-retention scan-cap pressure rule. Mailbox depth and claim/lease counters are not exposed; their instrumentation, SLOs, and live rule-loading proof remain open. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [founder-open-plane.rules.test.yaml](../.gitops/charts/platform/testdata/founder-open-plane.rules.test.yaml), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md), [metrics.go](../internal/worker/metrics.go) |
| Recovery | **PASS** | Canonical PostgreSQL mailboxes, claim fences, retry releases, escalations, provenance holds, archive/import, and retention cursors preserve work. [backup-and-recovery.md](../docs/backup-and-recovery.md), [message-retention.md](../docs/message-retention.md) |
| Rollout / canaries | **CONDITIONAL** | The same-realm core has retained operational evidence, while this combined capability is limited because the managed message-retention worker remains disabled and lacks a current canary. [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md), [message-retention.md](../docs/message-retention.md) |
| Docs / support | **PASS** | Supported behavior, disabled semantics, rate limits, retention, foreground processing, and non-goals are documented. [autonomous-realm-messaging.md](../docs/autonomous-realm-messaging.md), [inter-agent-messaging.md](../docs/inter-agent-messaging.md), [message-retention.md](../docs/message-retention.md) |

Open gates:

- `continuous-message-alerting` (observability): Retain live proof for the #357 retention scan-cap pressure rule; add missing mailbox-depth and claim/lease metrics and message-specific SLO alerts. Generic worker failures already reach the tested receiver. ([tracking/evidence](../docs/observability-and-operations.md))
- `message-retention-rollout` (rollout / canaries): Enable enforce mode for a selected cohort and retain expiry, provenance-hold, and worker-fairness canaries. ([tracking/evidence](../docs/message-retention.md))

<a id="runtime-integrations"></a>

### Agent runtime integrations

Transactional MCP and routing installers exist for Codex, Claude Code, Grok Build, Cursor, OpenClaw, Antigravity, GitHub Copilot, and DeepSeek Harness, with capability-accurate hook support; broad signed-in model acceptance remains incomplete.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Detailed docs: [provider-integration-certification.md](../docs/provider-integration-certification.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Install, verify, upgrade, uninstall, ownership, collision handling, rollback, MCP catalog, and supported transcript-hook paths have extensive contract tests. [provider-integration-certification.md](../docs/provider-integration-certification.md) |
| Entitlement / policy | **PASS** | The full toolset installs once and backend feature gates change behavior without client reinstallation; value-returning tools can be independently removed. [mcp-tools.md](../docs/mcp-tools.md), [provider-integration-certification.md](../docs/provider-integration-certification.md) |
| Bounds / abuse | **PASS** | Exact ownership markers, path validation, collision-resistant IDs, bounded hooks, transactional backups, and no-value modes constrain installer risk. [provider-integration-certification.md](../docs/provider-integration-certification.md), [threat-model.md](../docs/threat-model.md) |
| Observability | **CONDITIONAL** | Verification JSON and sanitized acceptance evidence schemas exist, but no recurring provider acceptance job or alerting surface is active. [memory-runtime-acceptance.md](../docs/memory-runtime-acceptance.md), [provider-integration-certification.md](../docs/provider-integration-certification.md) |
| Recovery | **PASS** | Install journals, pre-edit backups, rollback, exact ownership, idempotent reinstall, and conservative uninstall protect client configuration. [provider-integration-certification.md](../docs/provider-integration-certification.md) |
| Rollout / canaries | **CONDITIONAL** | v0.0.278 publishes fixture evidence authenticated by signed checksums for 35 provider/platform cells; only the Codex contract crosses MCP stdio, and real-client/model acceptance remains not_run. [provider-integration-certification.md](../docs/provider-integration-certification.md) |
| Docs / support | **PASS** | The per-runtime capability matrix, hooks, preview limitations, ownership, verification, and certification boundary are documented. [provider-integration-certification.md](../docs/provider-integration-certification.md) |

Open gates:

- `runtime-acceptance-operations` (observability): Run provider acceptance on a recurring cadence and alert on capability regressions without retaining credentials or private prompt content. ([tracking/evidence](../docs/provider-integration-certification.md))
- `signed-in-runtime-matrix` (rollout / canaries): Complete current signed-in model acceptance for every advertised runtime and operating-system capability cell. ([tracking/evidence](../docs/provider-integration-certification.md))

<a id="secrets-vault"></a>

### Secrets, vault, passwords, and TOTP

The client-custodied agent vault, ciphertext-only backend, secret lifecycle, guarded reveal, password generation, TOTP, archive/import, recovery, rotation, and per-agent limits are implemented; update, runtime injection, grants, and certification remain follow-ons.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Plan feature keys: `secrets`
- Plan limit keys: `stored_secret`
- Detailed docs: [client-custodied-agent-vault.md](../docs/client-custodied-agent-vault.md), [sealed-plane-acceptance.md](../docs/sealed-plane-acceptance.md), [secret-model.md](../docs/secret-model.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Enrollment, create, search, show, reveal, archive, restore, delete, password, TOTP, recovery, and rotation exist; secret update and runtime injection are not complete. [client-custodied-agent-vault.md](../docs/client-custodied-agent-vault.md), [secret-model.md](../docs/secret-model.md) |
| Entitlement / policy | **PASS** | Personal has zero secret capacity, paid plans have per-agent caps, and only the active agent client can decrypt value fields under explicit reveal policy. [billing-and-limits.md](../docs/billing-and-limits.md), [client-custodied-agent-vault.md](../docs/client-custodied-agent-vault.md) |
| Bounds / abuse | **PASS** | Ciphertext-only storage, local AVK binding, size limits, field bounds, reveal audit, no-value mode, rotation fences, and excluded exports constrain exposure. [client-custodied-agent-vault.md](../docs/client-custodied-agent-vault.md), [secret-size-and-attachments.md](../docs/secret-size-and-attachments.md) |
| Observability | **PASS** | Value-free delivery/lifecycle metrics, cell posture gauges, sealed-plane SLOs, and five tested alerts are implemented; the alert gate is on for the serving cell via the sealed_plane_alerts catalog switch after v0.0.286 series verification. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [founder-open-plane.rules.test.yaml](../.gitops/charts/platform/testdata/founder-open-plane.rules.test.yaml), [observability-and-operations.md](../docs/observability-and-operations.md), [runbooks.md](../docs/runbooks.md), [metrics.go](../internal/server/metrics.go), [metrics_test.go](../internal/server/metrics_test.go), [sealed_plane_posture.go](../internal/store/sealed_plane_posture.go), [sealed_plane_posture_integration_test.go](../internal/store/sealed_plane_posture_integration_test.go) |
| Recovery | **CONDITIONAL** | Client recovery, rotation, encrypted archive/import, and fail-closed vault binding exist; cross-cloud movement and loss/recovery drills remain incomplete. [backup-and-recovery.md](../docs/backup-and-recovery.md), [client-custodied-agent-vault.md](../docs/client-custodied-agent-vault.md) |
| Rollout / canaries | **CONDITIONAL** | The implemented slice is released, but four-runtime and multi-cloud acceptance evidence is incomplete and advanced operations remain unavailable. [provider-integration-certification.md](../docs/provider-integration-certification.md), [sealed-plane-acceptance.md](../docs/sealed-plane-acceptance.md) |
| Docs / support | **PASS** | Sealed-plane docs use client-held AVKs, ciphertext-only backend access, client rotation/recovery, and unchanged encrypted archives. Historical and infrastructure KMS references are explicitly separate; live certification and advanced operations remain gated. [client-custodied-agent-vault.md](../docs/client-custodied-agent-vault.md), [encryption-model.md](../docs/encryption-model.md), [key-hierarchy.md](../docs/key-hierarchy.md), [sealed-plane-acceptance.md](../docs/sealed-plane-acceptance.md) |

Open gates:

- `advanced-secret-operations` (behavior): Implement secret update, local runtime injection, grants/group ownership, and irreversible tombstone purge with matching policy and tests. ([tracking/evidence](../docs/secret-model.md))
- `sealed-live-certification` (recovery, rollout / canaries): Complete four-runtime reveal/TOTP recovery and multi-cloud archive/movement drills with sanitized evidence. ([tracking/evidence](../docs/sealed-plane-acceptance.md))

<a id="self-hosting"></a>

### Self-hosted Witself

The portable server, startup migrations, Helm chart, capability contract, PostgreSQL path, and multi-cloud Pulumi cell tooling are implemented and released for self-host preview; production support and cross-cloud acceptance remain conditional.

- Implementation: `implemented`
- Managed rollout: `not applicable`
- Readiness: **conditional**
- Detailed docs: [README.md](../charts/witself-server/README.md), [self-hosting.md](../docs/self-hosting.md), [README.md](../infra/pulumi/README.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Portable server, startup migrations, Helm, and Pulumi cell paths exist, but the complete fresh-install, upgrade, and optional-feature matrix is not retained across supported substrates. [README.md](../charts/witself-server/README.md), [README.md](../infra/pulumi/README.md) |
| Entitlement / policy | **CONDITIONAL** | Backend-kind and capability contracts distinguish managed-only dependencies. Facts and other payload families are checked against registered routes, including partial wiring and authentication prerequisites. Reconciliation of additional documented optional-feature flags remains open. [values.yaml](../charts/witself-server/values.yaml), [api-contract.md](../docs/api-contract.md), [self-hosting.md](../docs/self-hosting.md), [capabilities_test.go](../internal/server/capabilities_test.go), [server.go](../internal/server/server.go) |
| Bounds / abuse | **CONDITIONAL** | The chart has hardened workload defaults and bounded application controls, while production capacity profiles, ingress policy, and operator-owned abuse protections are not certified end to end. [README.md](../charts/witself-server/README.md), [self-hosting.md](../docs/self-hosting.md) |
| Observability | **CONDITIONAL** | Metrics, health endpoints, structured logs, and worker status exist, but the preview does not deliver a verified continuous scrape, PVC metrics, Alertmanager routing, dashboard, and tested external receiver. [observability-and-operations.md](../docs/observability-and-operations.md), [self-hosting.md](../docs/self-hosting.md) |
| Recovery | **CONDITIONAL** | Migration, backup, archive/import, and infrastructure recovery guidance exist without a retained operator-owned PostgreSQL restore and full deployment recovery drill. [backup-and-recovery.md](../docs/backup-and-recovery.md), [self-hosting.md](../docs/self-hosting.md) |
| Rollout / canaries | **CONDITIONAL** | Managed cohort rollout does not apply, but current release acceptance across fresh install, upgrade, rollback, and the supported cloud or Kubernetes matrix is incomplete. [README.md](../charts/witself-server/README.md), [README.md](../infra/pulumi/README.md) |
| Docs / support | **CONDITIONAL** | Chart and Pulumi guides are substantial, while self-host and server-command history still contains superseded KMS/server-decryption and target-only command language; production support remains explicitly uncommitted. [self-host-support.md](../docs/self-host-support.md), [self-hosting.md](../docs/self-hosting.md) |

Open gates:

- `self-host-capability-reconciliation` (entitlement / policy): Reconcile additional documented optional-feature flags with implemented support. Facts and existing payload families now match registered routes; the Helm chart has no separate product capability list. ([tracking/evidence](../internal/server/server.go))
- `self-host-doc-consistency` (docs / support): Reconcile self-host and server-command history with startup migrations, gen-bootstrap-token plus auth login, Pulumi, current capabilities, and the released client-custodied vault. ([tracking/evidence](../docs/server-command-surface.md))
- `self-host-production-hardening` (behavior, bounds / abuse, observability): Certify hardened production values, ingress and abuse controls, database and storage capacity, continuous monitoring, alerts, and every supported optional feature. ([tracking/evidence](../docs/self-host-support.md))
- `self-host-recovery-drill` (recovery): Retain a fresh PostgreSQL backup restore, migration failure, worker restart, archive/import, and client-vault recovery drill on operator-owned infrastructure. ([tracking/evidence](../docs/backup-and-recovery.md))
- `self-host-release-acceptance` (rollout / canaries): Retain release-specific fresh-install, upgrade, rollback, and health evidence for every advertised Kubernetes and cloud substrate. ([tracking/evidence](../infra/pulumi/README.md))

<a id="transcripts"></a>

### Transcripts and retention

The transcript ledger, durable local hook outbox, normalized supported-runtime capture, usage rollups, account retention policy, whole-conversation cleanup, evidence holds, admin override, and scalable worker are implemented; managed enforcement remains staged.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Plan policy keys: `transcript_retention_days`
- Detailed docs: [transcript-ledger.md](../docs/transcript-ledger.md), [transcript-retention.md](../docs/transcript-retention.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **CONDITIONAL** | Append, read, tail, owner-authorized entry redaction, durable hook flush, NUL-safe events, usage rollups, retention preview/enforce, whole-conversation deletion, and evidence holds are implemented and tested; evidence materialization remains unimplemented. [transcript_redact_test.go](../cmd/witself/transcript_redact_test.go), [transcript-ledger.md](../docs/transcript-ledger.md), [transcript-retention.md](../docs/transcript-retention.md), [transcript_redaction_test.go](../internal/client/transcript_redaction_test.go), [nulsafe.go](../internal/nulsafe/nulsafe.go), [transcript_nulsafe_test.go](../internal/store/transcript_nulsafe_test.go), [transcript_redaction_integration_test.go](../internal/store/transcript_redaction_integration_test.go) |
| Entitlement / policy | **PASS** | Catalog defaults are 30, 90, 365, and indefinite by plan; resolved cell snapshots and audited account overrides control behavior without changing price or plan. [billing-and-limits.md](../docs/billing-and-limits.md), [transcript-retention.md](../docs/transcript-retention.md) |
| Bounds / abuse | **PASS** | Payload, outbox, retry, page, claim, batch, cursor, time, worker lane, and defensive retention bounds constrain capture and cleanup. [transcript-ledger.md](../docs/transcript-ledger.md), [transcript-retention.md](../docs/transcript-retention.md) |
| Observability | **CONDITIONAL** | The serving-cell scrape and receiver are accepted. #357 adds tested entries:batch rejection-ratio and retention scan-cap pressure rules. Client-outbox metrics are not exposed; live loading proof, outbox instrumentation, and retention age/throughput SLOs remain open. [founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml), [founder-open-plane.rules.test.yaml](../.gitops/charts/platform/testdata/founder-open-plane.rules.test.yaml), [launch-readiness.md](../docs/launch-readiness.md), [observability-and-operations.md](../docs/observability-and-operations.md), [transcript-retention.md](../docs/transcript-retention.md), [metrics.go](../internal/server/metrics.go), [metrics.go](../internal/worker/metrics.go) |
| Recovery | **PASS** | Durable local outbox, idempotent append, SKIP LOCKED cleanup, cursors, provenance holds, archive/import, and preview mode support safe retries and recovery. [backup-and-recovery.md](../docs/backup-and-recovery.md), [transcript-retention.md](../docs/transcript-retention.md) |
| Rollout / canaries | **CONDITIONAL** | The worker is deployable and tested, but transcript retention remains disabled/preview in the active managed cell and lacks an enforce-mode canary. [values.yaml](../charts/witself-server/values.yaml), [transcript-retention.md](../docs/transcript-retention.md) |
| Docs / support | **PASS** | Capture support, platform differences, ledger, policy semantics, evidence safety, worker scaling, metrics, and rollout are documented. [transcript-ledger.md](../docs/transcript-ledger.md), [transcript-retention.md](../docs/transcript-retention.md) |

Open gates:

- `continuous-retention-alerting` (observability): Retain live proof for the #357 batch-rejection and retention scan-cap pressure rules; add client-outbox instrumentation and define retention age/throughput SLOs on the accepted alert path. ([tracking/evidence](../docs/observability-and-operations.md))
- `evidence-materialization` (behavior): Implement the documented path that materializes durable evidence so resolved transcript holds can be released. ([tracking/evidence](../docs/transcript-retention.md))
- `retention-enforce-canary` (rollout / canaries): Enable enforce mode for a selected account and retain expiry, evidence-hold, crash, and multi-worker fairness evidence. ([tracking/evidence](../docs/transcript-retention.md))

<a id="usage-metering"></a>

### Usage metering and customer reporting

Immutable value-free usage events, hourly and daily rollups, time and dimension filtering, agent-scoped API authorization, and the customer CLI report are implemented; account aggregation and billing conversion remain follow-ons.

- Implementation: `implemented`
- Managed rollout: `limited`
- Readiness: **conditional**
- Detailed docs: [cli-command-surface.md](../docs/cli-command-surface.md), [transcript-ledger.md](../docs/transcript-ledger.md)

| Gate | State | Current evidence and conclusion |
|---|---|---|
| Behavior | **PASS** | Event append, canonical dimensions, hourly and daily rollups, time windows, grouping, filters, JSON output, API, and CLI reporting are implemented and tested. [usage_test.go](../internal/server/usage_test.go), [usage_integration_test.go](../internal/store/usage_integration_test.go) |
| Entitlement / policy | **PASS** | Only an active agent token may read its own rollups in the current slice; account, realm, and cross-agent reporting are not silently exposed. [transcript-ledger.md](../docs/transcript-ledger.md), [usage_test.go](../internal/server/usage_test.go) |
| Bounds / abuse | **PASS** | Reviewed PostgreSQL boundary, hostile-import, and high-cardinality evidence verifies the 10,000-point cap, explicit truncation, and totals over returned points. New event and query dimensions use a closed vocabulary; valid historical archive dimensions remain importable. [transcript-ledger.md](../docs/transcript-ledger.md), [usage-query-bounds-evidence.md](../docs/usage-query-bounds-evidence.md), [usage_integration_test.go](../internal/store/usage_integration_test.go) |
| Observability | **CONDITIONAL** | Usage can be queried, but append failures, rollup lag, missing intervals, reconciliation drift, and storage growth lack continuous SLOs and alerts. [observability-and-operations.md](../docs/observability-and-operations.md), [transcript-ledger.md](../docs/transcript-ledger.md) |
| Recovery | **PASS** | Immutable events, deterministic buckets, canonical database backup, and semantic validation of events and rollups on account archive/import provide a verified restore path. [backup-and-recovery.md](../docs/backup-and-recovery.md), [usage_integration_test.go](../internal/store/usage_integration_test.go) |
| Rollout / canaries | **CONDITIONAL** | Agent-scoped reporting is released, while account and realm aggregation, billing-unit conversion, current managed reconciliation, and retained load evidence are incomplete. [billing-and-limits.md](../docs/billing-and-limits.md), [transcript-ledger.md](../docs/transcript-ledger.md) |
| Docs / support | **PASS** | Current query scope, value-free dimensions, bucketing, filters, API, CLI, rollups, authorization, and deferred billing aggregation are documented. [cli-command-surface.md](../docs/cli-command-surface.md), [transcript-ledger.md](../docs/transcript-ledger.md) |

Open gates:

- `usage-operations-alerting` (observability): Connect append failures, rollup lag, missing buckets, reconciliation drift, and retained volume to continuous metrics and a tested receiver. ([tracking/evidence](../docs/observability-and-operations.md))
- `usage-rollup-expansion` (rollout / canaries): Implement and retain canaries for account and realm aggregation, billing-unit conversion, archive/restore reconciliation, and production-shaped load; Team is purchasable while Stripe usage recording remains a stub, raising this gate's urgency. ([tracking/evidence](../docs/billing-and-limits.md))
