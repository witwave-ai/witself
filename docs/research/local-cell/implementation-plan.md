# Local cell implementation plan

[WitSelf running locally](README.md)

Status: **draft for joint implementation planning with Claude**. The local-cell
direction is selected and revisable; the milestones below are proposed work,
not completed features. This plan authorizes no installation, production change,
or change to existing accounts. The [requirements](local-first-mode.md) govern
product scope; the [assessment](local-mode-code-assessment.md) supplies the
architecture rationale. The repository [feature scorecard](../../feature-status.md)
remains the progress authority once implementation begins.

Build a native, privately accessible WitSelf cell with managed PostgreSQL first,
while designing synchronization in parallel. Prove installation and recovery
early on all three operating systems. Then add account enrollment, an authorized
read replica, and progressively writable synchronization. Preserve the existing
remote client throughout. Continuous sync is required for the connected offering;
a standalone canary is an intermediate result, not completion of this plan.
The finished upgrade connects the existing local cell to paid SaaS automatically;
clients keep using that cell without starting over or manually moving data.

## Requirements to carry into every slice

- The default new WitSelf installation automatically provides a usable free local
  cell, replacing the hosted free plan. Installation provisions and initializes
  the cell in the same operation, without a separate deployment or local-mode
  selection step; users do not administer PostgreSQL. Avoid mandatory Docker or
  Kubernetes. PostgreSQL is a separate managed process, not an embedded database.
- macOS, Windows, and Linux belong to the first supported local release. A
  macOS canary is useful evidence but does not satisfy that release gate.
- Keep a lightweight remote-only installation for SaaS and self-managed
  services, without a local database, cell download, or service registration.
- Connected cells continuously synchronize the whole account by default. Core
  local reads, searches, transcript capture, and declared mutations continue
  during a service outage. The AI client still performs memory inference.
- Paid signup/enrollment and return to free local use preserve the same local
  cell, logical identities, data and client integrations. Automate bootstrap and
  catch-up; do not require manual export/import, recreated agents, a new empty
  account or a client endpoint switch. Local work continues through transfer.
- Agent messaging is required locally and through the paid transition. Standalone
  coordination uses local authority; connected message/request routing, claims,
  acknowledgements and recovery need explicit protocol rules. Copied records or
  leases never authorize duplicate execution. Cross-device delivery needs a
  working transport; local messaging must not depend on a SaaS subscription.
- Email receipt/delivery is the sole hosted-only product feature exception,
  because of its infrastructure overhead. Local history can be read/searched;
  provider dispatch, routes, billing and hosted entitlements retain service authority.
- Preserve data and pending changes on capacity refusal, disconnect, failed
  upgrade, or ordinary uninstall. Distinguish local durability, remote acceptance,
  convergence, and delivery to an external service.
- Require disclosed, bounded, nonblocking usage reporting and quiet contextual
  hosted-feature discovery. Reporting failure cannot interrupt local work.
- Ship inactive foundations and deliberately enrolled canaries. The free local
  default and replacement of the hosted free plan are selected product direction
  (2026-10-23). Activation timing, migration of existing free SaaS customers, and
  live catalog, billing or account changes require a reviewed transition plan;
  ordinary upgrades must not silently change existing bindings or account homes.

Non-email features must not be excluded merely because a cell is local. The
operation matrix still needs precise safe coverage, including vault/key behavior
and cross-device coordination; this is design work, not permission to make another
core feature SaaS-only. Future decentralized cells, exposing
a local cell as a public bare-metal service, and alternative backup destinations
remain follow-on opportunities. Basic local restore is required now.

## Code boundaries to use

These entry points were checked at `6c55133f1e7c`. The original research records
its earlier `adc6f186` baseline. Recheck affected code before implementing a slice;
the paths below identify reuse seams, not finished local-mode implementations.
The request-coordination and account-console seams added by the 2026-10-23
review were rechecked at `5380baec`; their current behavior motivates the gates
below rather than proving local or synchronized support.
On 2026-10-23 every source reference in these five documents was re-verified at
`88fce5a3`: no behavioral statement was contradicted; 18 line anchors were
corrected.

| Boundary | Existing entry points | Planned adaptation |
|---|---|---|
| Connection and installed identity | [CLI resolution](../../../cmd/witself/main.go), [local bindings](../../../internal/local/local.go), [MCP](../../../cmd/witself/mcp.go) | Explicit local, connected-local, and remote-only connection routes; offline local resolution without changing existing directory-based routing |
| Account-console authority | [manager resolution](../../../cmd/witself/account_console.go#L35), [account-view authorization](../../../internal/dashboard/account.go#L97) | Authenticated local connection route/installation trust independent of the hosted directory; preserve operator/agent credential separation and origin/identity checks |
| Application and database | [server startup](../../../cmd/witself-server/main.go), [store](../../../internal/store/store.go), [migrations](../../../internal/store/migrate.go) | Private local runtime configuration, durable bootstrap identity, serialized lifecycle and authenticated database-backed health |
| Temporary archives | [startup spool sweep](../../../internal/server/spool_sweep.go), [self-export](../../../internal/server/export_self.go) | Private temporary directories owned by one active server lifecycle; never sweep host-global temporary files or another cell's archives |
| Background jobs | [worker startup](../../../cmd/witself-worker/main.go), [runtime](../../../internal/worker/runtime.go) | Explicit job eligibility for standalone data versus synchronized projections; prevent copied remote work from executing |
| Native delivery | [release targets](../../../.goreleaser.yaml), [Unix installer](../../../install.sh), [Windows installer](../../../install.ps1), [Homebrew generator](../../../tools/homebrew-formula/main.go) | Deliver compatible cell components separately from the lean client and invoke one shared lifecycle |
| Infrastructure management | [infra module](../../../infra/pulumi/README.md), [protected preview](../../../infra/pulumi/cmd/witself-infra/deletion_plan.go) | Reuse inventory, preview, identity, and recovery concepts without introducing Pulumi/cloud dependencies into local or remote-only installs |
| Synchronization | [transcripts](../../../internal/store/transcript.go), [memory versions](../../../internal/store/memory.go), [export](../../../internal/store/export.go), [import](../../../internal/store/import.go) | Stable operation/evidence identities, transactional change capture, consistent snapshot plus catch-up, resumable application |
| Messages and request coordination | [protocol ownership](../../../internal/store/message.go#L1873), [request operations](../../../internal/store/message_request.go#L548), [inspection reconciliation](../../../internal/store/message_request.go#L669) | Atomic visibility of each compound request operation; request-wide authority and ordering; projection-only inspection of imported requests |
| Remote account movement and recovery | [evacuation finalization](../../../internal/store/finalize_evacuation.go), [import leases](../../../internal/store/account_import_lease.go), [account purge](../../../internal/store/account_purge.go) | Carry or explicitly invalidate sync state during move, restore and purge; bind cursors and receipts to a proven authority incarnation |
| Usage and audit provenance | [usage rollups](../../../internal/store/usage.go), [activity context](../../../internal/activity/context.go), [fact reads](../../../internal/store/fact.go) | Separate logical actions, replica application, local utilization and derived counters before sync activation |
| Deletion and sealed data | [fact deletion](../../../internal/store/fact_delete.go), [memory deletion](../../../internal/store/memory_delete.go), [vault associated data](../../../internal/sealed/aad.go) | Non-resurrection rules, retained deletion knowledge, stable account/realm/agent identities, separately held client keys |

Current native server/worker release targets cover macOS and Linux; the CLI also
covers Windows AMD64. Windows cell packaging and execution need proof early.
The existing infra CLI's local backend stores Pulumi state locally; it is not
a desktop process driver. Existing installers protect binary replacement;
whole-cell data upgrades need an additional lifecycle contract.

## Proposed milestones and dependencies

Use small reviewable PRs within each milestone. Assign one integration owner and
an independent reviewer; separate platform adapters and test harnesses can run
in parallel once their interfaces agree. These are completion criteria; current
implementation evidence and incomplete milestones are tracked in the living record.

| ID | Deliverable | Depends on | Completion evidence |
|---|---|---|---|
| M0 | Operation, identity, lifecycle, and compatibility contracts | Existing research | Reviewed decisions and explicit unresolved gates; no assumed sync semantics |
| M1 | Inactive local runtime and lifecycle foundation | M0a | Private authenticated cell, isolated state, repeatable lifecycle, unchanged hosted path |
| M2 | Standalone local operations and explicit routing | M1; M0b | Durable offline CLI/MCP and authorized account-console use, retrieval comparison, restart and concurrency proof |
| M3 | Native installers, updates, and restore | M1; M0a packaging and platform decisions; M2 smoke fixtures (not complete M2) | Clean-machine and interruption matrix on macOS, Windows, Linux; lean remote package |
| M4 | Synchronization journal and failure simulator | M0c capture, authority-continuity and accounting contracts | Atomic capture/apply, mixed-version writer coverage, duplicate-safe move/restore and replay accounting |
| M5 | Enrollment and authorized snapshot plus catch-up | M4 capture barrier and recovery proof; M1 isolation; M0c destination policy and identity transitions | Authorized admission, restartable snapshot, proven authority continuity and read-only convergence without side effects |
| M6 | Writable domain synchronization | M5; M2; deletion/conflict rules in M0c | Two local writers plus remote-only writer converge under the failure matrix |
| M7 | Connected authority, vault coverage, and account transitions | M5/M6 as appropriate; M0c destination and accounting contracts | No copied delivery authority; tested revocation, capacity, key and lifecycle behavior |
| M8 | Usage reporting and product state visibility | disclosure, control and receiver decisions (founder); M2 for local status states; M5 only for connected-state labels | Disclosed payload, retrievable aggregates, retention and bounded failure behavior; accurate non-promotional UI |
| M9 | Opt-in canaries and supported offering | Applicable evidence from M0–M8 | Platform, security, recovery, sync, support and compatibility exit gates met |

M1 and M4 start in parallel from different M0 subsets; M3 starts when M1 has a
lifecycle interface and M2 has smoke fixtures. Do not postpone Windows discovery
until synchronization is complete. M8 UI design can start early, but collection
stays disabled until its disclosure/control contract is settled. M9 is progressive.

### M0 Define the contracts before durable user data

#### Terms

- **Cell:** one application plus its database, not a deployment topology.
- **Installation identity:** the identity of one managed local installation,
  separate from the logical account and its devices.
- **Device or replica:** an enrolled participant or its synchronized account copy.
- **Authority incarnation:** the authoritative account's restore/cutover
  generation, not its ID or software version.
- **Enrollment**, **adoption**, and **namespace join:** respectively authorizing
  a device, hosting an existing standalone logical account at a destination,
  and merging two populated accounts; these are three distinct transitions.
- **Connection route:** the client-side choice of local, connected-local, or
  remote-only cell for CLI/MCP/hooks.
- **Access profile:** MCP's `full`, `read-only`, `curator-preview`, or
  `curator-apply` permission surface
  ([current profiles](../../../cmd/witself/mcp.go#L1191)).
- **Local runtime configuration:** server/worker private listeners, owned paths,
  child environment, job eligibility and readiness.

#### M0a runtime and lifecycle contract

- Choose process/service ownership, private paths and transport, component
  manifest format, supported OS/architecture versions, PostgreSQL distribution
  and version floor, extension requirements, and application/schema/protocol compatibility.
  Evaluate native processes first; use measured counterevidence to revisit them.
- Set measurable release budgets for startup, idle CPU/RAM, disk growth, search
  latency/relevance, and sync recovery. Establish small and large representative
  synthetic account fixtures and expected answers before measuring alternatives.

#### M0b standalone identity and policy contract

The [standalone identity and policy record](standalone-policy.md) is on main (B1-POLICY, #891). It records the proposed bootstrap and entitlement rules and their open owner decisions.

- Define local installation identity separately from account, realm, agent,
  device, and replica identity; specify local, connected-local and remote-only
  connection routes.
- Define offline account-console trust independently of hosted directory access,
  preserving origin/account verification and separate operator/agent authority.
- Specify standalone messaging authority: local routing, ownership/delegation,
  fencing epochs, deduplication, receipts and cancellation. Independent local
  messaging must continue without SaaS enrollment.
- Define the standalone columns of the operation matrix for every API family:
  support, write authority, permissions, conflicts, deletion and retention;
  explicitly classify unsupported operations.
- Define the standalone policy snapshot the free local cell runs under. Feature
  gates read the applied plan/policy snapshot from the database
  ([mutation gate](../../../internal/store/message.go#L266),
  [snapshot interpretation](../../../internal/store/message.go#L308)), and the
  current [hosted Personal plan](../../../web/plans/plans.json#L13) disables
  messaging and has zero secret capacity. The local cell therefore needs its own
  explicit standalone policy (messaging enabled, declared vault capacity, no
  hosted entitlements) rather than any hosted plan row or the unmanaged defaults
  (seeding applies no catalog, limits and features start empty, legacy messaging
  is allowed and a missing secret limit means unlimited:
  [seeding](../../../internal/store/seed.go#L33),
  [messaging default](../../../internal/store/message.go#L286),
  [secret limit](../../../internal/store/secret_limit.go#L75)), and connected
  enrollment must never accept that local snapshot as entitlement.

#### M0c synchronization contract

The [synchronization contract record](sync-contract.md) is a draft of the planning
lead defaults, with testable DECIDED rules, source-backed CURRENT CODE and owned
OPEN gates. It awaits review and authorizes no implementation or durable customer data.

Nothing in M0c blocks M1–M3.

- Complete the connected columns of the operation matrix for every API family:
  connected offline support, write authority, permissions, conflicts, deletion,
  retention, and required online coordination. Explicitly classify unsupported
  operations rather than relying on missing configuration.
- Specify adoption of a populated local account at a new remote destination,
  namespace join with an already populated remote account, and device enrollment
  as distinct transitions. Existing single-home cell moves/imports do not
  implement either synchronization flow.
- Define seamless upgrade/return acceptance: preserve local endpoints and logical
  identities; automate authorized data bootstrap while journaling ongoing writes;
  resume interruptions; preserve local use on capacity or identity conflicts.
  Include message history, pending sends, completed requests and live claims.
  Use the [populated-account transition acceptance](#populated-account-transition-acceptance)
  fixture: independently populated local and hosted accounts must not be reduced
  to an empty-destination test. Resolve identity/ownership collisions and sealed
  identity continuity before enabling that enrollment path.
- Specify connected messaging authority alongside M0b standalone authority: routing,
  ownership/delegation, fencing epochs, deduplication, receipts and cancellation.
  Define which cross-device work waits during a partition; independent local
  messaging must continue. SaaS enrollment cannot create two valid claim owners
  or replay completed work, and return to local use cannot silently reset claims.
  Set the authority unit to the complete request graph, or prove equivalent
  coordination: offers/declines, selection generations, all sibling reservations,
  claim/renew/release, completion, cancellation and expiry share its ordering.
  One owner per individual claim alone cannot enforce request-wide capacity or
  safe settlement. Define authority transfer and stale-epoch rejection for this
  whole unit, including which operations wait during a partition.
  Preserve the visibility boundary of each compound request operation and its
  linked opening/offer/result messages during snapshots and incremental replay.
  Specify projection-only inspection of imported requests; ordinary list/show
  currently reconcile lifecycle state and are not inherently read-only.
- Write the sync envelope and state machine: origin, operation ID, expected
  version/causal basis, schema/protocol version, authorization context, durable
  receipt, and explicit rejected/conflicting outcomes. Decide per-domain rules;
  do not choose blanket last-write-wins or wall-clock ordering.
- Define a capture activation barrier for every server and worker version that
  can write the account. Either capture below incompatible application writers
  or prove they are drained/blocked before enrollment and snapshot creation.
  Include transactions begun before the barrier that commit after it; observing
  no old processes is insufficient. Define capability checks and rollback
  behavior; an ordinary remote client using a new server does not prove that
  old writers are covered.
- Define the authoritative account's incarnation and cutover contract for
  evacuation and backup restore. Specify which journals, receipts, deletion
  knowledge and device enrollment records move with it, which are invalidated,
  and how cursors authenticate continuity. Set recovery limits for an older
  remote backup; do not assume that accepted operations absent from it can be
  recovered without retained evidence or surviving replicas.
- Set accounting and audit semantics before replication: stable logical-action
  identity/origin independent of transport batches, local utilization, hosted
  work, sync overhead, and derived rollups/index state. Distinguish new user
  reads from replay and preserve event
  provenance without counting an action twice. Nonbilling activity and billable
  usage are different concepts; pricing decisions need not be settled here.
- Define authoritative enrollment, authorization and feature-entitlement policy
  for both SaaS and self-managed destinations before M5. Do not assume a
  self-managed service requires a SaaS subscription, or trust a local plan row.
  Record intentional feature differences as testable policy, not exceptions
  inferred during enrollment.
  Local messaging is not gated by a paid SaaS entitlement; enabling it must not
  grant hosted email, provider credentials or forged paid-plan authority.
- Define account/device enrollment, offline authorization lifetime, deletion
  knowledge retention and retired-device rebootstrap, plus authority for local
  curation versus shared curation. Stable transcript/evidence identity is a
  prerequisite, not a later repair by renumbering records.

**Exit:** reviewed contract records linked from this plan; each unresolved item
has an owner and a milestone it blocks. Runtime experiments may use disposable
synthetic identities meanwhile. Do not create durable customer data with IDs or
schemas the eventual enrollment design cannot preserve or migrate.

### M1 Build an isolated native cell foundation

LC-S1 implements the opt-in runtime configuration, server/worker private listeners, owned archive spool, explicit worker job selection, and database/schema/bootstrap-account readiness bullets; lifecycle, child-environment construction, PostgreSQL ownership and singleton isolation: LC-S2 (merged #824); LC-S2-R1 adds bounded, cancellable migration waits and an opt-in worker job restart policy, superseding those two deferrals in LC-S2. Opt-in process supervision and Unix service adapters subsequently landed in LC-S7A #850 (Linux systemd user) and LC-S7C1 #872 (macOS launchd). The Windows foreground host (#873), opt-in child shutdown channel (#887) and per-user logon-task adapter (#907) have also merged dark. Product acceptance remains open.

LC-S2 #824 implements the disposable lifecycle module, exclusive ownership and interruption recovery, PostgreSQL/process identity, explicit child environments, private spool/temp layout, loopback ports and bounded readiness checks. PW1 #830 supplies Windows lifecycle/spool DACL privacy; PW2 #831 supplies child isolation; R1 #839 supplies bounded migration cancellation and worker job restart policy. Five native PostgreSQL 16 lifecycle receipts are retained below. LC-S7B1/B2/B3 #855/#860/#865 add offline component verification, opt-in bootstrap verification and channel handoff foundations, while production signing custody, Windows trust-state persistence, execution binding, clean-machine/update/restore acceptance and a supported product remain open. Reclaiming a crashed cell's stale SysV shared-memory segment on purge remains deferred (a normally stopped cell leaves none). These foundations remain dark; no live installation or activation is claimed. Windows private-generation preparation, sealing and read-only verification have since merged dark (#930, #939, #943). Public Windows trust-record entry points retain their refusals (#897).

Interrupted PostgreSQL recovery accepts a kernel process creation time from
60 seconds before through one second after the epoch in `postmaster.pid`.
The postmaster writes that epoch after creation, so load can delay publication;
the one-second allowance after the epoch absorbs clock granularity. The unchanged
process identity equality check before and after reading the creation time is
the PID-reuse defense; the start-time window alone does not authorize adoption.

- Introduce an explicit local runtime configuration and a dependency-light lifecycle module
  or companion executable. Keep its location and command names open until the
  module review; native installers and a possible infra CLI frontend use the
  same implementation. Do not embed the cloud provisioning engine in the client.
- Implement inspect/plan/install/start/stop/status/repair/remove semantics with
  one lifecycle owner, an exclusive operation lock, an installation manifest,
  and recovery after interruption. Preserve data on ordinary removal.
- Own only this installation's PostgreSQL process and directories. Check
  identity before stop/repair, never attach to or kill a user's unrelated
  database, and keep data outside package-managed binary directories.
- Construct local process configuration from an explicit allowlist. An existing
  shell's database, provision, dispatch, or cloud credentials must not redirect
  local startup to hosted resources or activate external jobs.
- Give every active server lifecycle a private archive/spool directory, including
  overlapping upgrades and multiple cells. Configure the applicable
  `TMPDIR`/`TEMP`/`TMP` before launching the process; protect permissions/ACLs and
  verify ownership before cleanup. Today, in the hosted configuration, the sweep
  removes regular files matching
  `witself-(backup-validate|account-import|self-export)-<n>.tar.gz` in the process
  temp directory with no ownership check
  ([sweep](../../../internal/server/spool_sweep.go#L11)); self-export, backup
  validation and import all spool there
  ([self-export](../../../internal/server/export_self.go#L73),
  [validation](../../../internal/server/server.go#L6104),
  [import download](../../../internal/server/server.go#L7590)). Never point that
  sweep at host-global temp or share it between active servers.
- Bind API, PostgreSQL, health and metrics privately, avoid port collisions,
  protect files/Windows ACLs, and authenticate local clients. Loopback alone is
  not an authorization boundary against other users or untrusted browser requests.
- Explicitly select allowed worker jobs. Review retention, purge, style rollout,
  and outbound dispatch for each runtime/data role. A local projection must not
  execute imported remote claims, purge account data, or dispatch mail. Today,
  in the hosted configuration,
  [ten configurable job types](../../../cmd/witself-worker/main.go#L177) exist,
  three enabled by default, and the default `message_rate_bucket_cleanup` also
  performs [activity retirement](../../../internal/store/message_rate_bucket_cleanup_worker.go#L91)
  of nonbilling events older than 35 days. Request reconciliation and curation expiry have foreground
  paths ([requests](../../../internal/store/message_request.go#L669),
  [curation](../../../internal/store/memory_curation.go#L1532)), and
  [usage rollups](../../../internal/store/usage.go#L334) update transactionally
  wherever an event is recorded, including
  [worker settlement](../../../internal/store/agent_email_outbound_worker.go#L321),
  so disabling the worker does not make a copy inert.
- Every configured server startup that reaches
  [email-capacity configuration](../../../cmd/witself-server/main.go#L193)
  rewrites the shared singleton; a second cell or an upgrade must not overwrite
  another cell's limits.
- [Migration waiting](../../../internal/store/migrate.go#L93) uses a background
  context with no deadline and the
  [worker runtime](../../../internal/worker/runtime.go#L118) exits when a job
  returns, without restarting it; the lifecycle owner needs bounded, cancellable
  waits and an explicit restart policy.
- Require database/schema and authenticated operation checks for cell readiness.
  Today, in the hosted configuration, `/readyz` succeeds with no database
  configured (unless email receive
  requires one) and otherwise checks only a store ping; `/v1/version` reports the
  compiled schema version, not the attached database's
  ([startup](../../../cmd/witself-server/main.go#L2043),
  [readiness](../../../internal/server/server.go#L7504),
  [version](../../../internal/server/server.go#L2459)). Startup migrations still
  verify schema compatibility; these endpoints do not establish cell identity.
  Prove native startup on every intended OS early; cross-compilation alone does
  not establish Windows runtime support.

**Exit:** repeated install/start/stop and crash restart preserve synthetic data;
parallel lifecycle calls serialize; unrelated processes remain untouched;
starting or restarting a second cell leaves the first cell's active and retained
archives and foreign temporary files intact. Listeners are private; disabled
local support changes no existing install, account endpoint, background service,
or hosted job behavior.

### M2 Make standalone use complete enough for a canary

LC-S3 implements connection routes, atomic route activation, per-event hook adoption and the hosted-only plan/billing refusal (#825). Hermetic tests exercise offline reads through the HTTP API and the routed MCP backend (#895), and local messaging and delegation through CLI and API routes (#896). Live MCP re-binding is deferred (restart required).
LC-S4 implements the console route trust path with independent operator verification and stale-route refusal (#826). The offline account-console composition has end-to-end proof with the hosted directory blocked (#892). Standalone operator bootstrap, policy implementation and full offline acceptance remain open (#891).

- Add explicit connection routes without changing named hosted-account resolution by
  default. Local resolution must survive a blocked directory/control-plane
  connection; a local failure must never silently reroute writes remotely.
- Stage and atomically activate connection route/credential bindings, with recovery from
  interruption. Define how running MCP clients and hooks adopt a changed connection route;
  a partial switch must not combine one cell's identity with another's endpoint.
- Bootstrap a standalone account and its operator/agent permissions without
  granting hosted entitlements. Retain identity verification through CLI, MCP,
  hooks, console and TUI. Avoid automatic identity remapping on later enrollment.
- Give account-console management its own authenticated local installation/connection route
  trust path. Adapting ordinary client endpoint resolution is insufficient: the
  console independently verifies the local route or hosted directory before admitting
  operator authority. Preserve origin/account identity verification and distinct
  operator/agent credentials; do not bypass these checks or promote an agent
  token to account-wide access to make offline views work. The directory
  lookup remains in the CLI manager resolver for accounts without a route; it
  also declines account-manager credentials for explicit endpoint/token-file invocations
  ([resolver](../../../cmd/witself/account_console.go#L35),
  [route and directory selection](../../../cmd/witself/account_console.go#L44)); the lower-level
  verifier already accepts a trusted loopback origin via `/v1/whoami`
  ([origin validation](../../../internal/client/account_console.go#L61),
  [manager verification](../../../internal/client/account_console.go#L90)) and is the reuse
  seam. Named CLI/agent connections without a route or explicit endpoint require the
  directory ([CLI](../../../cmd/witself/main.go#L338),
  [agent](../../../cmd/witself/main.go#L390)).
- Exercise transcripts, narrative memories, facts, their references and recall,
  including client-driven curation for the declared local scope. Define local
  lease ownership; sync must not transplant completed/shared authority later.
- Exercise real local messaging: send/listen/read, claim/acknowledge/release and
  request/offer/assignment/result workflows among authorized agents sharing the
  cell. Prove this without SaaS registration, payment or connectivity, including
  contention, retry, expiry and restart. Keep inference and agent execution in
  the client; a durable mailbox does not launch an offline agent.
- Provide local operation and storage status with explicit unsupported hosted
  features. Existing remote-only behavior remains available unchanged.
- Compare retrieval using identical representative records, queries, indexes,
  configuration and compatible application versions. Verify relevant memories
  and provenance as well as latency; same PostgreSQL engine alone is not parity.

**Exit:** multiple local AI clients can capture/read/search through real API/MCP
paths, restart offline, and recover committed data. A blocked reporting or hosted
endpoint does not delay core operations. No copied vault keys or provider
credentials are needed for a canary using synthetic transcripts and memories.
Interrupted connection route activation and concurrently running clients preserve correct
identity/routing and recover to an explicit, usable state.
Local messaging completes with no hosted dependency and no duplicate claim owner.
With the hosted directory blocked, authorized account views and local client
inventory work offline. Agent-only credentials and mismatched origin/account
bindings remain denied; enrollment and return later preserve these boundaries.

### M3 Deliver and update the cell through native installation

The October 23 planning review (#821) found that embedded migrations require
[no PostgreSQL extension](../../self-hosting.md#L233), and startup checks no
PostgreSQL version floor; [Compose uses 16](../../../compose.yaml#L17) and the
[fleet configuration uses 18](../../../infra/pulumi/cmd/witself-infra/main.go#L348).
M0a sets the floor. The installers verify checksums but not the published
signatures ([Unix](../../../install.sh#L389), [Windows](../../../install.ps1#L520));
the component manifest needs an explicit trust contract.
[`install.sh` rejects the worker](../../../install.sh#L63), and
[Homebrew ships no server or worker](../../../tools/homebrew-formula/main.go#L40).
None of the three existing backup formats is a native desktop restore
([pre-migration dump](../../../scripts/civo-pre-migration-backup.sh#L311),
[scheduled backup](../../../.gitops/charts/apps/files/postgres-backup.sh#L103),
[archive validation](../../../internal/store/import.go#L7073)), so basic local
restore is new work.

A successful self-export of an active account is not importable even into an
empty destination:
[self-export permits an active account](../../../internal/store/export.go#L279),
while [ordinary import](../../../internal/store/import.go#L6624) requires a
suspended or closed manifest and the
[backup purpose](../../../internal/store/import.go#L6618) is accepted only by the
[rollback-only validation path](../../../internal/store/import.go#L7073).
Export [preserves `is_default`](../../../internal/store/export.go#L403) and
import [rejects `is_default=true`](../../../internal/store/import.go#L1637), so using today's
bootstrap account as the local cell's account is also a snapshot/restore
compatibility choice. Vault files require exact 0700/0600 modes, hard-link
publication and directory sync
([vault directory](../../../internal/local/vault.go#L346),
[key publication](../../../internal/local/vault.go#L382)), and the
[Windows journal adapter](../../../internal/local/account_provision_journal_fs_windows.go#L56)
already treats mode bits as insufficient; Windows vault custody needs native
proof. The bullets below are proposed work, not runtime acceptance.

- Prepare the ordinary new-install path to provision and initialize the free
  local cell automatically and verify usable CLI/MCP access without a second
  setup step. Keep activation behind the M9 rollout gate; test explicit
  remote-only installation separately, with no local cell payload or startup.
- Define one compatible component manifest for app, server, selected workers,
  PostgreSQL and required extensions. Verify downloaded artifacts; support
  repair without overwriting a newer incompatible data directory.
- Adapt Homebrew and shell delivery on macOS, the chosen native Windows
  installer/distribution path, and Linux shell/package delivery to that lifecycle.
  Resolve packaging/signing/licensing and supported platform requirements in
  M0/M3 before selecting dependencies. A package manager supplies software;
  the lifecycle owns data transitions.
- Preserve installation-channel ownership: do not let a self-updater overwrite
  Homebrew/MSI/package-owned files. Define ownership of private managed payloads
  separately, and recover interrupted updates through the selected channel.
- Define per-user versus system service ownership, login/boot/on-demand startup,
  least privilege, multi-user isolation, sleep/resume, reboot and PATH behavior.
  Keep the remote-only artifact free of cell payload and startup hooks.
  Specify foreground/non-systemd operation on supported Linux environments.
- Implement update preflight, safe writer coordination, recovery point,
  serialized schema migration, component activation, and authenticated health
  verification. Persist each step so interrupted updates can resume or recover.
- Separate compatible binary rollback, application schema recovery, and
  PostgreSQL major upgrade. Test restoration including pending sync operations;
  never describe disabling a flag as reversing a migration.

**Exit:** the same install/update/reinstall/uninstall contract passes on clean
machines for every declared platform/channel. Test locked files, long/non-ASCII
paths, occupied ports, missing permissions, full disk, partial downloads,
interrupted migration, unsupported version skew, reboot and offline restart.
Restore is demonstrated, not inferred from successful backup creation.

### M4 Prove the synchronization mechanics in isolation

The October 23 planning review (#821) found no account-wide change stream, replication journal
or CDC. The
[outbound-email outbox](../../../internal/store/agent_email_outbound.go#L388) and
[audit stream](../../../internal/store/events.go#L47) are domain-specific and
cannot be assumed to capture every account change. At the reviewed October revision `account_events` had no row
images and dashboard-preference writes emitted no event. On the selected local capture path, #869 converted
[the preference writer](../../../internal/store/dashboard_preferences.go#L149). Memory `change_seq` is an owner-lane counter that
[permanent deletion](../../../internal/store/memory_delete.go#L162) does not advance.
[Transcript retention](../../../internal/store/transcript_retention.go#L611) leaves
no tombstone and frees the conversation
[`external_id`](../../../internal/store/transcript.go#L124) for reuse;
[message retention](../../../internal/store/message_retention.go#L1205) removes
idempotency evidence a receipt horizon would need, and
[account purge](../../../internal/store/account_purge.go#L581) removes historical
usage and audit. [Resource IDs](../../../internal/id/id.go#L15) are random, not
serial; [transcript sequences](../../../internal/store/transcript.go#L239) and
[memory versions](../../../internal/store/memory.go#L863) are integer coordinates
disconnected writers can collide on.

Capture must observe database changes, not API outcomes: a failed request
mutation can still commit lifecycle changes through due-expiry reconciliation
([reconcile](../../../internal/store/message_request.go#L1308),
[commit on failure path](../../../internal/store/message_request.go#L1315)), and
[operator agent deletion](../../../internal/store/agent.go#L242) writes the
[request graph](../../../internal/store/message_request.go#L1383).
Self-export refuses while an unexpired vault enrollment is pending or approved,
a rotation is open or pending keys are orphaned
([enrollment](../../../internal/store/export.go#L302),
[rotation and keys](../../../internal/store/export.go#L326)). The control plane
already keeps a numeric account lifecycle epoch on
[lifecycle claims](../../../infra/cloudflare/control-plane/src/account-lifecycle-state.mjs#L858)
and [projections](../../../infra/cloudflare/control-plane/src/account-lifecycle-state.mjs#L221);
evaluate it as a seam for authority incarnation rather than presuming it
sufficient. The harness below must supply the runtime evidence.

- Build a deterministic harness with two local cells, a remote authority and a
  second remote move/restore destination, plus an ordinary remote-only client.
  Use real stores and synthetic accounts; inject partitions, duplicate/reordered
  delivery, crashes, delayed acknowledgements, expired history and incompatible
  versions without touching production.
- Capture accepted local writes and their outbound operations in one database
  transaction. Commit inbound mutations and their deduplication/receipt state
  atomically. Acknowledge only after durable commit; bound queues and batches.
- Preserve atomic visibility of each compound request operation, including its
  request/candidate/claim links and opening/offer/result messages. Apply together
  or stage invisibly until the operation is complete; transport batch boundaries
  must not expose a partial graph to list/listen/show, checkpoints or claims.
  Current ordinary-message claiming distinguishes protocol notifications through
  these links, so message deduplication and foreign keys alone are insufficient.
  Deliver notifications before their links, reorder fragments, split batches,
  crash between writes, and race an ordinary claim against publication in both
  snapshot and incremental replay. No protocol notification may become ordinary
  actionable work, and retry must publish the compound operation only once.
- Include writes made by remote-only clients and relevant background jobs in
  the remote change stream. A journal inside only the new desktop client misses
  existing write paths. Applied inbound records must not create replication loops.
- Prove the M0 capture barrier using mixed old/new server and worker binaries.
  Exercise writes before and after snapshot creation, activation, and rollback.
  Include in-flight transactions crossing the barrier and maintenance writers.
  Either all accepted writes enter the stream or incompatible writers are
  fenced/drained. Losing coverage suspends sync readiness explicitly, preserves
  pending work, and requires a safe catch-up/rebootstrap before resuming.
- Make snapshot watermarks, cursor scope, retry semantics, retention and
  resnapshot/rebase behavior explicit. Never lose pending local operations when
  rebuilding a replica; old backups and cloned devices need new session rules.
- Integrate new sync tables with export/import, evacuation fencing/finalization,
  backup/restore and purge registries. Exercise remote cutover with a committed
  operation whose ACK was lost, a stale endpoint, pending local work and deletion
  knowledge. Repeating a snapshot alone does not repair lost acceptance receipts.
  Test older remote restores and rollback against the declared recovery boundary:
  detect missing history, reconcile surviving acceptance evidence, and surface
  unresolved loss/conflicts rather than silently duplicating or dropping work.
  An ambiguous accepted operation must not be silently retried as a new action.
- Apply the M0 accounting contract to snapshot and incremental replay. Prove
  expected usage/audit outcomes for capture, new user reads, duplicates, lost
  ACKs, retry and rebuilding a replica before M5/M6 activation. Imported audit
  provenance, local sync diagnostics and derived rollups must not masquerade as
  repeated user actions; sync diagnostics can still record actual sync work.
  Split/regroup batches during retry and verify both stored events and rollups:
  suppressing every event is not a substitute for recording each required action.
- Define ordering/identity independently from timestamps and database-assigned
  sequence numbers. Carry enough evidence to distinguish retries, competing
  changes, explicit recreation, and stale resurrection after deletion.

**Exit:** within the declared durability/recovery contract, injected failures
cannot lose an acknowledged operation, apply a retry twice, cross an account
boundary, loop indefinitely, or skip changes at a snapshot boundary. Demonstrate
both committing-before-ACK and crashing-before-commit. For an older authoritative
backup, prove detection and bounded recovery with available evidence; an
unrecoverable gap blocks a claim of convergence.
Mixed-version capture and move/restore tests must pass, with expected accounting
counts. Preserve a reproducible failure seed and minimized fixture for defects.
The compound-request fixtures must also prove no partially visible or ordinarily
claimable protocol notification at any interruption point.

### M5 Enroll a device and synchronize an authorized read replica

- Use explicit owner-authorized enrollment with device credentials and least
  privilege. Agent-scoped API access must not become full-account download
  permission. Separate replica-host trust from the permissions of each local AI
  agent; the OS owner can access downloaded open-plane data.
- Negotiate protocol/schema/features and use authoritative destination policy.
  A modified local row cannot set a paid plan, provider route, ownership, or
  credential authority. Use M0's explicit SaaS and self-managed policy fixtures;
  enrollment cannot pass while either destination's admission contract is open.
- Block enrollment/snapshot activation until M4's complete-writer capture
  barrier is satisfied. Bind continuation to the authenticated account authority
  incarnation. After relocation or restore, prove continuity or enter explicit
  rebootstrap/reconciliation that preserves pending local work and acceptance
  evidence; a copied cursor or matching account ID alone is insufficient.
- Preflight capacity in both directions and enforce admission during transfer.
  Resume or refuse coherently; never trim data or label a partial copy synchronized.
- Tie the initial consistent snapshot to a durable change-stream watermark,
  catch up while the remote account is changing, and publish readiness only
  when the declared data coverage is available. Exclude executable leases,
  authentication tokens, private vault keys and remote dispatch credentials
  from materialized views. Sealed records are copied as ciphertext only in M5;
  key enrollment and recovery are asserted in M7.
- Prove automatic bootstrap in both directions: a populated local cell adopts a
  new hosted destination, and an authorized local replica joins an existing
  hosted account. Include the independently populated local-and-hosted fixture
  below; use the M0 collision policy and retain ongoing local writes.
  This read-only synchronization stage is intermediate evidence; do not expose
  it as the finished paid upgrade before writable continuity in M6/M7 passes.
- Introduce authority-aware, projection-only inspection for imported request
  views. Current request list/show perform foreground reconciliation that can
  persist expiry, claim cancellation and completion; disabling worker jobs does
  not stop those writes. Imported views must not run that reconciliation, while
  standalone local requests retain their ordinary lifecycle behavior.
- Define revoke, disconnect, re-enroll and expired-cursor behavior, including
  which cached data remains available and how stale authorization is presented.

**Exit:** remote writes during bootstrap are present exactly once; interrupted
transfer resumes safely; an unauthorized/shared device cannot enroll; capacity
refusal preserves both sides; mirrored email/messages remain read-only and
produce zero delivery, claim, acknowledgement or billing effects. Old-writer
rollback cannot falsely report caught-up status, and authority move/restore
cannot silently reuse invalid cursors or erase pending work. Snapshot/replay and
new reads have the distinct accounting outcomes established in M4.
These read-only constraints apply to imported views in this stage, not to the
standalone local messaging already accepted in M2.
Exercise ordinary foreground list/show against mixed local/imported requests,
with clock skew, expired-looking leases and delayed sibling updates. Imported
inspection produces no lifecycle mutations or reconciliation audit events;
legitimate local reconciliation and M4's ordinary-read accounting still work.

### M6 Add writable domains with deletion and conflicts together

Advance one family at a time after its semantics and failure cases pass. A
partial writable canary must advertise its coverage; it is not whole-account
writable synchronization.

| Family | First bounded slice | Gate before enabling it |
|---|---|---|
| Transcripts and evidence | Append and read with stable entry/origin IDs | Concurrent appends and remote-only writes preserve ordering semantics, evidence ranges and provenance; retention/replay cannot resurrect removed content |
| Memories and facts | Independent capture, then updates/replacements/relationships | Expected versions, competing assertions, provenance, tombstones and explicit recreation survive retry/reconnect; no silent overwrite |
| Messages and request workflows | Continue the local API while synchronizing authorized messages and outcomes across cells | Stable identities, atomic compound-operation visibility and duplicate suppression; request-wide authority, capacity and selection ordering; fenced handoff, acknowledgements and cancellation across offline/reconnect and paid/local transitions |
| Curation and shared state | Local inference with scope-aware plans | A plan based on stale versions is rejected or rebased explicitly; remote leases never acquire local authority; no AI inference moves into the backend |
| Other account content | Avatars, profiles and remaining declared domains | Per-domain revisions, policy and deletion rules; enumerate residual exclusions rather than omitting them |

Deletion protection ships with the first writable slice. Define how deletion
knowledge outlives replayable history, how a long-offline or restored device is
forced to rebootstrap, and which explicit authorized operation may recreate a
deleted item. Replication applies an already-authorized deletion event; it must
not fabricate a new direct-user authorization or call a foreground deletion
ceremony as though a user had just requested it. Pending queues, snapshots and
conflict records need deletion and retention treatment too; they must not become
extra indefinite content stores.

**Exit:** two offline local writers plus an online remote-only writer pass
conflicting edits, deletion versus stale upload, lost ACK, retry, reordering,
crash, restore and schema skew tests. Conflicts preserve user work and have a
resolution path. No unexplained loss or duplicate effects is acceptable; target
latency and convergence bounds use the budgets agreed in M0.
For request workflows, race local and remote-only selections for the same request
and completion against a sibling renewal. Assert maximum assignees, ordered
selection generations and correct settlement across partitions and authority
handoff, including rejection of late operations under a retired authority epoch.

### M7 Complete connected authority and account transitions

- Keep email receipt/delivery hosted. Implement connected messaging through the
  same local interface used standalone, following M0's authority/ownership
  contract. Validate each claim, acknowledgement and cancellation at its current
  authority; never execute a copied fence or conflate accepted local intent with
  delivery to another machine. Preserve independent local messaging during outages.
  Apply the request-wide authority contract to offers, selection, reservations,
  renewals, expiry and settlement as well as individual claims/acknowledgements.
  Transfers must not leave two cells independently coordinating the same graph.
- Implement the declared local secrets/TOTP coverage and connected key lifecycle.
  Preserve sealed
  associated-data identities; transfer/enroll client keys separately from
  account replication. Test absent keys, rotation/retired epochs, revoked grants,
  offline access policy and recovery without sending plaintext keys to a server.
- Complete seamless standalone-to-paid adoption and return to local use. After
  owner-approved signup/enrollment, automatically bootstrap and catch up the
  hosted account while clients keep using their existing local cell. Preserve
  identities, data, integrations and messaging progress; no manual export/import,
  empty replacement account or per-agent reconfiguration. Test interruptions
  during ongoing reads, writes, sends and claims, including an existing populated
  hosted destination and rollback to local-only operation. Complete every branch
  of the [populated-account transition acceptance](#populated-account-transition-acceptance)
  fixture; an empty hosted account alone cannot satisfy this gate.
- For planned disconnect/downgrade, bring authorized remote changes local before
  declaring transfer complete. Keep local work usable if connectivity or a
  capacity check prevents catch-up, and show pending work rather than discarding
  it. Define remote-only coexistence, expired subscription and closure separately:
  stopping sync does not cancel billing or close an account, hosted email does
  not become local, and stale uploads cannot undo remote closure.
- Reconcile access/role changes and revocation with cached local reads and
  pending writes. The product must state the permitted offline access horizon;
  it cannot promise immediate erasure of an unreachable device's copy.
- Exercise oversized local/remote accounts and growth while offline. Preserve
  unsynchronized changes and provide a visible recovery path; never silently
  convert whole-account sync into selective sync to fit a plan.
- Verify connected product policy against the M0/M4 accounting mechanics already
  required by M5/M6. Replica application and retries must not double-count
  billable usage or logical audit events; distinguish actual remote work from
  local utilization and sync overhead. Resolve any remaining pricing policy
  before enabling the affected feature, rather than redefining replay semantics.

**Exit:** authority and identity tests pass across local, connected-local and
remote-only clients for SaaS and a self-managed test service. The supported
operation matrix is complete, including explicitly decided exclusions and their
user-visible behavior. Product decisions still open cannot be treated as passed.
Upgrade and return use the same working local environment with automatic data
continuity; local and connected messaging pass claim/retry/partition tests. Email
is the only hosted-only feature, not a label applied to unfinished local domains.
Offline account-console authority and client inventory remain usable before,
during and after the transition, with agent/operator boundaries intact.

#### Populated-account transition acceptance

This is one required end-to-end specification whose steps are asserted in stages:
M5 asserts steps 1–4 for read-only continuity (identity preservation, admission,
interrupted bootstrap, projection-only inspection); M6 adds the writable-domain
branches of steps 3–4; M7 asserts steps 5–6 plus key custody, authority handoff and
return; the supported M9 release requires every step. This is not an implemented
test or permission to use customer accounts.
Use real stores and synthetic identities, clients and service integrations.
Cover native installation/connection route behavior on macOS, Windows and Linux through
the M3 matrix; keep protocol fault cases reproducible in the M4 harness.

1. **Start with two independently populated accounts.** The local cell and an
   existing hosted account each contain realms/agents, transcripts, facts,
   memories with evidence, sealed secrets with their legitimate client-held keys,
   and message history. Include pending sends, completed requests and live request
   reservations/claims within their executable lifetime. Request authority ages
   on database time: requests default to one hour, with a seven-day maximum;
   offer collection lasts at most 15 minutes, and each reservation/claim lease
   grant or renewal lasts at most 15 minutes, bounded by request expiry. Renewal
   retains the same generation
   ([request bounds](../../../internal/store/message_request.go#L44),
   [input bounds](../../../internal/store/message_request.go#L284),
   [renewal](../../../internal/store/message_request.go#L2337),
   [lease bounds](../../../internal/store/message.go#L58)). Keep installed CLI/MCP
   clients, hooks and an authorized console using the local cell, plus a
   remote-only client writing to the hosted
   account. Record expected logical identities, references, permissions and
   message outcomes without recording content or keys in ordinary proof.
2. **Authorize adoption and prove admission.** Exercise the M0 ownership and
   collision contract for joining both populated accounts; do not silently choose
   a side, overwrite a record, remap sealed identities, or replace either account
   with an empty one. Include overlapping names, conflicting records, unauthorized
   enrollment and capacity mismatch. Refusals preserve local operation and both
   data sets, explain the needed resolution and can resume after it; user-reviewed
   conflict resolution is distinct from a manual data-transfer procedure.
3. **Enroll while both sides continue working.** One owner-approved paid enrollment
   initiates automatic snapshot/catch-up. Continue local reads, writes, searches,
   transcript capture, secret access and messaging, with concurrent remote-only
   writes. Preserve installed bindings, local endpoints and authorized access;
   no manual export/import, recreated agents or per-client reconfiguration.
   Required key enrollment/recovery uses client custody, never server-held
   plaintext or an assumption that a data snapshot transfers private keys.
4. **Interrupt and resume the transition.** Partition the network, restart the
   local cell, lose an acknowledgement, replay/reorder fragments and interrupt
   authority handoff. Resume automatically where safe; otherwise expose the
   specific conflict or pending state without discarding work. Verify evidence
   references and authorized secret decryption, once-only logical effects,
   request-wide capacity/ordering, stale-fence rejection and no replay of completed
   work. Continuity preserves request state, history and authority epoch, not an
   executable reservation/claim lease beyond its database-time bound across a
   sleep or partition. Imported request inspection must remain non-mutating where
   M5 applies.
5. **Change paid-service status and return to local use.** Test a lower hosted
   quota, effective subscription cancellation/expiry and deliberate sync disconnect
   as separate cases. Catch up authorized remote changes before marking a planned
   return complete; if unavailable or over capacity, keep local work usable and
   identify outstanding remote data and delivery. Hosted policy changes must not
   disable independent local messaging or destroy local data. Preserve pending
   work and valid request authority without resetting or duplicating claims;
   cross-device work may wait under the declared contract. Sync disconnect alone
   must not cancel billing or close the hosted account. Email remains a hosted
   operation and follows its authoritative availability; it never dispatches
   locally. Exercise closure separately so stale replay cannot reopen it.
6. **Assert continuity and honest completion.** The same local cell and installed
   clients remain usable, including offline account views/client inventory with
   the directory blocked; agent credentials never gain operator access. No
   acknowledged mutation is lost, no completed work is replayed, no conflicting
   record is silently discarded and no partial transfer is labeled caught up.
   Local durability, remote acceptance, convergence and remote delivery have
   separate assertions. Retain value-free before/after identity and reference
   checks, expected event/usage counts, fault seeds and unresolved-state evidence.

### M8 Add reporting and accurate product visibility

- Settle disclosed fields, purpose, identity/account linkage, retention and
  controls before enabling reporting. Define a modification indicator narrowly;
  no source diffs, transcripts, memories, secrets or content-bearing paths.
- Assign an owner for the receiving service and its operator interface. Implement
  bounded intake/validation, permitted storage and aggregation, retention/removal,
  and an authorized query/report path. Define report identity, retry deduplication
  and partial-report semantics so a lost response does not inflate totals.
  Report observed installations and coverage accurately; offline or modified
  clients make reporting incomplete, and installation counts are not people.
- Keep reporting independent from sync and license enforcement. Use bounded
  buffering, asynchronous short deadlines, backoff and expiry/drop behavior.
  Blackholed networks and a full telemetry queue must not stall local work.
- Show local-only, pending, caught-up, conflict, stale, capacity-blocked and
  service-unavailable states. Distinguish paid restriction, unconfigured,
  unsupported and offline features in CLI/MCP, TUI and console.
- Offer contextual details for hosted capabilities without banners or repeated
  prompts. Preserve useful local statistics even when hosted features are absent.

**Exit:** inspect exact payloads and disclosure; prove reporting failure within
the agreed CPU/disk/network budgets and unaffected core operation latency.
Send synthetic permitted counters end to end, lose a response and retry, then
retrieve the expected aggregate through the authorized operator path. Verify
retention/removal and bounded rejection of malformed, oversized or abusive input.
Collector unavailability still cannot interrupt local use; no collection is
enabled before the disclosure/control contract passes.
UI acceptance includes misleading-success cases, not just screenshots.

### M9 Expand canaries and meet the support gate

Keep separate controls for shipping components, installing a cell, routing to it,
enrolling sync, enabling each writable family, reporting, and changing defaults.
Each cohort has an owner, exact component/protocol versions, enabled operations,
evidence location, rollback procedure and next review point.
Before activating sync, record complete server/worker capture coverage, the
current authority incarnation, destination policy and replay-accounting proof.
Recheck coverage after version changes or rollback; pause sync on loss of the
barrier until safe recovery passes, without deleting pending local work.

Start with synthetic accounts and explicitly enrolled machines. For each stage,
verify the old remote path and the new path together. Read comparison is allowed
only on authorized isolated data; shadow traffic must never replay production
email, mailbox claims, billing, account closure or other side effects.

Pause expansion on data loss/resurrection, an authority violation, unintended
network exposure, incorrect delivery, broken existing behavior, or resource use
beyond agreed limits. A locally usable stop-sync control preserves pending work
and local access. Recovery must not require a working control plane or discard
local changes merely to switch the client back remotely.

The supported release requires all promised domains, all three platforms,
upgrade/restore evidence, security review, support diagnostics/runbooks,
reporting disclosure, usable conflict/capacity handling and compatible old/new
clients. Require the populated-account transition fixture above, including its
interruption, policy-change, offline-console and return-to-local branches. Record
implementation and rollout separately in the feature catalog
and regenerate its scorecard. After this gate, activate the selected free-local
default for new installations and replace the hosted free plan through a reviewed
transition plan. Define existing-user notice, migration, retention, grace periods
and hosted-feature continuity before changing live policy. These are rollout
decisions, not an open choice about whether local replaces hosted free. Preserve
explicit remote-only installation and existing users' data and bindings throughout.

## First implementation batch

Each slice records `ID / scope / acceptance / dependencies (satisfied?) /
evidence class / activation boundary / recovery limit / owner`. These are proposed
slices, not implementation authorization; do not turn them into one long branch.

The original first-batch scopes below were recorded in #821; #838 refined the platform-proof scope. LC-S1 and LC-S2 merged opt-in runtime and harness foundations; LC-S3 and LC-S4 exposed explicit routes and the routed console while managed rollout stayed dark (#822, #824, #825, #826). LC-S2-P has native CI evidence on five platform rows (#834, #838, #841), with the Windows PW4 owner receipt still owed. LC-S5A through LC-S5D and the remaining model allocations merged as harness work (#843, #844, #845, #846, #848).

- **LC-S0 contracts** / Scope: M0a and M0b text (this review supplies it);
  residual synthetic fixture inventory and expected outcomes are folded into
  LC-S1's first commit / Acceptance: text complete in this review; fixtures
  pending authorization / Dependencies: none / Evidence: static / Activation:
  none / Recovery: documentation only; no runtime state / Owner: planning lead
  for text; vacant for fixtures.
- **LC-S1 inactive local runtime configuration** / Scope: typed configuration
  for private listeners, owned data/temp paths, allowlisted child environment,
  per-job eligibility, authenticated database/schema/account readiness;
  existing defaults byte-identical when not selected / Acceptance: refuses a
  missing database, wrong installation identity, public listeners and disallowed
  jobs; `/readyz` and `/v1/version` under the configuration reflect the attached
  database / Dependencies: LC-S0 text (satisfied by this review) / Evidence: unit
  plus real PostgreSQL; one native macOS run / Activation: nothing changes unless
  explicitly selected / Recovery: remove the configuration; behavior reverts /
  Owner: Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner).
  **Authorized by Scott on 2026-10-23 (decision D1); LC-S1 through LC-S4 merged (#822, #824, #825, #826).** Implemented subset:
  see the M1 note.
- **LC-S2 disposable lifecycle core** / Scope: one owner for process, data and
  temp with an exclusive lock, manifest and interruption journal / Acceptance:
  inspect/install/start/stop/status/repair/remove on synthetic data /
  Dependencies: LC-S1 (merged #822) / Evidence: fixture, real PostgreSQL, native /
  Activation: explicit harness only / Recovery: synthetic data only / Owner:
  vacant.
- **LC-S2-P platform adapters** / Scope: platform adapters and native PostgreSQL
  16 CI proofs; Windows adapters first because server/worker have no Windows
  release target (cross-compilation already passes)
  ([server targets](../../../.goreleaser.yaml#L32),
  [worker targets](../../../.goreleaser.yaml#L71)) / Acceptance: native lifecycle
  proof for the selected OS / Dependencies: LC-S2 and the M0a platform decisions
  (D8 answered 2026-10-24) / Evidence: native / Activation: explicit synthetic harness only /
  Recovery: synthetic data only / Owner: vacant.
  LC-S2-P PW1 implements protected Windows DACLs, private creation, and local NTFS/reparse path boundaries for lifecycle state and the archive spool. Retained handles fence renames; in-place reparse changes are detected after pathname creation with handle-bound rollback, not prevented. Windows also has a creator that opens or creates one component at a time beneath a held directory handle (#1039, #1043). The dark restore-drill reservation uses it (#1048, #1054). The general PW1 private-file helpers still use guarded pathname operations; handle-relative creation for those helpers remains deferred (#830). PW2 #831 subsequently supplied the launch/environment adapter; PW3 #834 supplied native executable fixtures and PostgreSQL lifecycle proof.
  LC-S2-P PW2 implements suspended Windows launch with atomic Job Object crash cleanup, durable creation-identity fences, isolated console shutdown, and exact trusted child environments; PW3 #834 subsequently supplied PostgreSQL 16 private-child-filesystem compatibility, executable fixtures and the native lifecycle proof.
  LC-S2-P PW3 implements portable executable fixtures, retained harness builds, private PostgreSQL child files, and the pinned PostgreSQL 16 Windows CI proof with required lifecycle scenarios, UTF8/Unicode and process cleanup assertions; intentional Unix test/harness changes use the process temp directory, fail configured-but-incomplete PostgreSQL distributions, require PostgreSQL 16, and retain mode-0700 harness builds until purge; the retained Windows x86_64 CI receipt is recorded in LC-S2-P below; the Windows 11 owner receipt remains PW4. PW0 #829 separately supplies Windows build/vet/unit CI. Slice 164 #836 (`934c79cb`) supplies the attempt-based PostgreSQL capability probe used by Windows acceptance; the earlier maximum-value probe is superseded.
  LC-S2-PL1 adds the required `localcell-unix` matrix alongside `localcell-windows`, running the same PostgreSQL 16 lifecycle proof protocol on Linux x86_64, macOS arm64 and macOS x86_64; each Unix runner builds the complete runtime from the checksum-pinned PGDG 16.10 source package in its temporary directory. LC-S2-PL2 adds Linux arm64 on `ubuntu-24.04-arm` with the same source pin and proof protocol; all five native lifecycle receipts are retained in LC-S2-P below (#834/#838/#841). These receipts do not establish minimum-OS, resource-budget or clean-machine acceptance.
- **LC-S3 explicit local connection route** / Scope: CLI/MCP/hooks select a local
  cell with the directory blocked / Acceptance: atomic binding activation;
  fail-closed partial switch / Dependencies: LC-S1; route foundation merged #825 /
  Evidence: fixture plus real API / Activation: explicitly selected synthetic
  local route only / Recovery: restore the prior complete binding; no customer
  account transition / Owner: vacant.
- **LC-S4 offline account-console trust** / Scope: independent local manager
  binding on the existing verifier seam / Acceptance: agent-only, stale and
  wrong-origin cases denied / Dependencies: LC-S3 (merged #825) / Evidence: fixture
  plus real API / Activation: explicitly selected synthetic local manager
  binding only / Recovery: remove that binding; no privilege promotion / Owner:
  vacant.
- **LC-S5 sync model and failure-harness skeleton** / Scope: parallel track from
  M0c; operation IDs, capture, incarnation, receipts, accounting, deletion
  knowledge, compound publication; two local stores plus a remote and a move
  target / Acceptance: failure-harness scaffolding is not synchronization /
  Dependencies: [M0c open items](sync-contract.md#open-items-by-milestone) (the six M4-blocking items closed in #842) /
  Evidence: fixture plus real PostgreSQL /
  Activation: synthetic harness only; no account synchronization / Recovery:
  disposable stores only; no user-data recovery claim / Owner: vacant.

Recorded dissent: the LC-4 review lane recommended authorizing LC-S0's fixtures
as a separate first slice before any runtime code. The planning lead folds those
fixtures into LC-S1 because the contract text now exists and a fixture-only slice
would delay the first native evidence; the dissent stands until LC-S1's review.

## Validation and evidence for each slice

Use focused contract/integration tests during development, then follow the
current [repository gates](../../../CLAUDE.md) before any push. `make check-local`
selects the required path; application/shared tooling and these research docs do
not qualify as a verified-release pin-only roll. Require database and Node tests
where prescribed, keep isolated resources private, and read the actual gate's
terminal verdict. Preserve failures as failures. Do not rerun unchanged passing
gates or substitute a mock-only result for platform/database/live evidence.

Keep full applicable GitHub checks, exact-head merge verification, exact
post-merge CI, and existing release/rollout requirements. The local-cell feature
does not bypass backup-first cloud rollout or schema/recovery obligations. A
documentation draft is not authorization to publish a release or enroll a device.

Every completed slice should record:

- Owner/reviewer, source commit and bounded scope, plus dependencies fulfilled.
- Tests and failures with exact outcomes; separate static, fixture, real
  PostgreSQL, native-platform, release and canary evidence.
- Compatibility range, activation controls, changed data/side effects, and
  recovery limits. Preserve pending writes when disabling a capability.
- Remaining gates and next slice. Store credentials, private bodies and customer
  data outside ordinary evidence; diagnostics must be value-free.

## Claude review and living progress record

The planning lead should first challenge the runtime boundary, identity/adoption design,
all-writer change capture, deletion retention, worker eligibility and upgrade
recovery. Add source-backed findings and measured alternatives. A simpler design
may replace this proposal if it meets the same requirements; record why and how
existing local data would survive. The local-cell decision remains revisable.

Resolve these before their dependent milestones:

| Decision | Needed before | Reviewer contribution | Owner |
|---|---|---|---|
| Exact standalone/offline operation set and secrets coverage | M0, M2, M7 | Fill the operation matrix; distinguish local curation from shared work | planning lead |
| Supported OS/architecture versions and PostgreSQL packaging/extensions | M1/M3 | Native proof, footprint and distribution/maintenance assessment | founder |
| Startup/service ownership and lifecycle command/module placement | M1/M3 | Compare user/system scope and infra frontend without dependency inflation | planning lead |
| Identity adoption, device trust, at-rest protection and offline access horizon | Durable enrollment in M5 | Threat scenarios and existing account/vault constraints | founder |
| Request-wide authority, handoff and lifecycle ordering | M0 contract; M4/M6/M7 messaging proof | Concurrent selection, sibling renewal/settlement and stale-epoch fixtures; individual claim uniqueness is insufficient | planning lead |
| Compound request visibility and projection-only imported inspection | M4 publication; M5 read replicas | Reordered notification/link delivery, interrupted apply, mixed local/imported list/show and no imported reconciliation writes | planning lead |
| Offline account-console authority | M2; transition proof in M7 | Directory-blocked account views/inventory, identity/origin checks and distinct agent/operator permissions | planning lead |
| Populated-local plus populated-hosted continuity | M5 bootstrap; complete M7/M9 acceptance | Identity/key/collision admission, ongoing writes, interruption, subscription changes and return using the same cell and clients | planning lead |
| Capture activation and rollback barrier across server/worker versions | M4 proof; any M5 snapshot/enrollment | Mixed-version writes, verified capture or drain, explicit recovery after coverage loss | planning lead |
| Remote authority incarnation, cutover and restore continuity | M4 proof; M5 enrollment | Lost-ACK relocation, portable receipt/deletion state, stale endpoints and older-backup recovery limits | planning lead |
| Logical usage/audit identity, replay and derived-state accounting | M4; before M5/M6 activation | Expected counts for user actions, snapshot, retry and replica application; separate pricing policy | planning lead |
| Self-managed and SaaS admission, authorization and feature entitlements | M5 enrollment; M7 feature activation | Authoritative policy fixtures for both destinations; no assumed SaaS billing rule for self-managed | founder |
| Conflict rules, stable transcript evidence and deletion/history horizon | M4/M6 | Executable multi-writer and stale-device counterexamples | planning lead |
| Reporting fields, linkage, disclosure, controls and receiver ownership | Enabling M8 | Payload/resource contract, operator aggregate and retention proof, product/privacy review | founder |
| Resource/retrieval budgets, canary duration and expansion thresholds | Enrolling the relevant M9 cohort | Named fixtures, baselines and pass/fail values | founder |
| Activation timing and existing free-user transition | Product transition after M9 | Implement the selected free-local default and hosted-free replacement; define notice, migration, retention and continuity without silently switching existing bindings | founder |
| PostgreSQL version floor and distribution per OS | M0a before M3 | Candidate distributions per OS, footprint and update cadence; no extension is required today | planning lead |
| Standalone local policy snapshot | M0b before M2 | Explicit messaging, vault and capacity policy for the free local cell; never uploaded as entitlement | planning lead |

For each milestone, append a record using `ID / owner / state / PR or decision /
evidence / unresolved gate / next action`. Use proposed, in progress, blocked, or
complete deliberately; a merged disabled slice is not an enabled capability.
Update the feature scorecard through its generator when implementation progresses,
and keep this plan focused on execution order and decisions rather than a second
competing readiness ledger.

### Living progress record

**As of 2026-11-29, `origin/main` at `629a96752a00` (#1112).** Explicit account routes and the routed console have shipped since v0.0.341 (#825, #826). A CLI built from main provides `witself local checkpoint` with four opt-in verbs, `create`, `inspect`, `delete` and `repair-journal` (#1029, #1103); no release through v0.0.342 contains them. In that build a successful `inspect` can point to `repair-journal` for a repairable tail (#1108).

The count uses one work item per row in [the inventory](#work-items-behind-the-counts).
Each row belongs to its primary milestone. Several slices or fixes can contribute to one row.
“On main” counts the stated implementation, design record or retained proof. “Not on main”
counts the named delivery or acceptance work still owed. A merged foundation can therefore
sit beside an outstanding acceptance row. Release means a user can invoke the feature
through a tagged release of the CLI; a command that is only on main is not released. In this record
"dark" means off by default and outside any managed rollout; some dark pieces can be reached by an
explicit selection in a tagged build (the server and worker's local runtime selection, the
installers' verification path). The [CLI command reference](../../cli-command-surface.md) documents the explicit M2 route verbs. The
[feature catalog](../../feature-status.md) keeps managed rollout dark. M1 shared code also runs
under the M3 checkpoint commands built from main (#1029, #1061).

| Milestone | On main | Not on main | Any released to users? |
|---|---:|---:|---|
| M0 | 3 | 2 | No |
| M1 | 9 | 2 | No separate lifecycle command |
| M2 | 5 | 2 | Yes (explicit account routes, since v0.0.341) |
| M3 | 12 | 5 | No (the opt-in checkpoint commands are on main; no tagged release contains them) |
| M4 | 5 | 6 | No |
| M5 | 0 | 4 | No |
| M6 | 0 | 5 | No |
| M7 | 0 | 4 | No |
| M8 | 0 | 3 | No |
| M9 | 0 | 3 | No |

Record shape: `ID / owner / state / PR or decision / evidence / unresolved gate /
next action`. States: proposed, in progress, blocked, complete. A merged but
disabled slice is not an enabled capability. Edit this section only from the
branch named in the active review record below, or after that review hands off.

The following review paragraph is the historical planning baseline; its proposed
next actions are superseded by the merged-slice records below.

**PLAN-REVIEW-2026-10-23** / Fable 5.1 (planning lead); Codex GPT-6 Astra at
`ultra` for five read-only lanes / complete for this pass / Decisions: adopt the
M0a/M0b/M0c split and the dependency changes above; adopt connection route and local
runtime configuration terminology; stage the populated-account acceptance across
M5/M6/M7; LC-S1 through LC-S4 are merged; with D2–D8 answered on 2026-10-24, LC-S2-P (Windows adapters first) and LC-S5 are the next slices; the local-cell architecture stays the
provisional baseline (lane verdict "revise-with-conditions": native PostgreSQL
first, embedded-service challenger retained, remote-cache-only fails the fixed
requirements, container cell adds a runtime) with measurable budgets required
before ratification / Evidence: source revision
`88fce5a365c2e1a21d088173c82018f3146edd1d`; 130 references re-verified (0 contradicted,
18 anchors corrected); five lane reports and an adversarial re-check of 18 key
findings (12 confirmed, 4 qualified, 2 refuted and dropped) retained outside the
repository under the handoff reports directory; Codex model and effort verified
from session metadata / Unresolved gates: founder decisions listed in the decision
table; no runtime evidence yet (static review only) / Next action: Scott decides
whether to authorize LC-S1; the implementing agent claims ownership in this record
before starting.

**DOCSROW-B1, 2026-11-07:** reconciled against the frozen merged snapshot
`dbacf2a1`. Each cited merged PR carries its required checks at the reviewed head
under the owner's all-green merge rule. That provenance is scoped CI evidence,
not a new native receipt or milestone acceptance. The platform timings and owner
reboot receipt below are retained evidence; M1–M4 remain incomplete.
The four original native timing rows were retained in #840 and Linux arm64 in
#847; the Linux arm64 reboot/login receipt was retained in #857, executed at
`917a2b99`. This reconciliation does not add a native run.

| ID | Owner | State | PR or decision | Evidence | Unresolved gate | Next action |
|---|---|---|---|---|---|---|
| M0 | planning lead | in progress | M0a/M0b text; M0c contract record merged as a reviewed draft (#837); six M4-blocking design items CLOSED in #842. B1-POLICY records the standalone operation matrix and identity design (#891). | static review; sync-contract.md with 84 numbered rules including 12 matrix rows and 13 OPEN rows remaining in the consolidated table | founder items O-14 (M8), O-15 (M7), O-17 (M5); CLOSED O-2/O-5/O-7/O-9/O-11/O-12 retain LC-S5/M4 implementation and runtime proof obligations | Complete the remaining contract fixtures and the M4 proof. The LC-S5 model and harness merged (#843–#846, #848). Resolve the remaining OPEN items with their owners. |
| M1 | Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner) | in progress | LC-S1 #822, LC-S2 #824, PW0–PW3 #829/#830/#831/#834, PL1/PL2 #838/#841, LC-S2-R1 #839; Unix service foundations LC-S7A #850 and LC-S7C1 #872. Windows control, child shutdown and the logon-task adapter landed (#873, #887, #907). The checked-reader and Linux lease series are in the work-item inventory (#1017, #1035, #1097); the service-endpoint series is counted under M3 (#1075). | unit, real PostgreSQL, hermetic lifecycle, retained native proofs on five platform rows, executable reviews | minimum-OS, budgets, remaining session/isolation receipts and supported product integration | complete remaining platform and product acceptance; retain dark defaults |
| M2 | Codex GPT-6 Astra (S3/S4 implementer); Fable 5.1 (integration owner) | in progress | LC-S3 #825 (`2e76f0af`, includes `internal/local/route.go` despite its docs-oriented subject); LC-S4 #826. B1-CONSOLE, B1-READ and B1-MESSAGE added offline composition proofs (#892, #895, #896). | route/CLI/MCP/hook tests and independent console trust/real API tests retained in S3/S4 below. The three B1 proofs exercise selected workflows through the routed interfaces (#892, #895, #896). | standalone operator bootstrap and policy; full offline operation/inventory, retrieval, restart and concurrency acceptance; lifecycle integration | complete M2 product gates; merged routes and console trust alone do not complete M2 |
| M3 | Codex GPT-6 Astra (LC-S7A implementer); Fable 5.1 (integration owner) | in progress | native lifecycle CI receipts recorded: Windows (#834), Linux x86_64, macOS arm64, macOS x86_64 (#838), Linux arm64 (#841); LC-S7A #850 merged (service descriptor, supervisor, desired-state fence, authenticated control, Linux systemd user adapter, explicit foreground host); LC-S7A-R #856 merged (owner reboot-receipt driver, read-only `observe` control action); reboot-and-login receipt recorded 2026-10-30; LC-S7B1 #855, LC-S7B2 #860 and LC-S7B3 #865 merged (component-set trust format v1 with its offline Go verifier; shell, PowerShell and Homebrew bootstrap verifiers; channel-ownership receipts, bounded private payload generations, lifecycle handoff journal and protected activation; all dark, no production root); LC-S7C1 #872 merged (macOS LaunchAgent and native proof wiring); LC-S7C2a1 #873 merged (private Windows control and boot identity). The Windows shutdown channel and dark task adapter landed (#887, #907). LC-S7D wired update-fence enforcement (#946, #947, #954, #956, #962, #963, #965, #975), retained reinstall (#982), and dark drill verification and reservation (#1007, #1054). Main exposes checkpoint create, inspect, delete and journal repair with explicit opt-in (#1029, #1103, #1108); no tagged release contains them. | the `go` check requires `localcell-windows` for the Windows package streams, `localcell-windows-native` for the Windows PostgreSQL and service proofs, and `localcell-unix` for the four Unix D8 platform rows; the Linux rows now register, restart and remove a real systemd user service with an authenticated write surviving; owner receipt on a disposable Linux arm64 VM (Ubuntu 26.04, systemd 259, PostgreSQL 16.15) at 917a2b99: boot id changed, automatic authenticated readiness after the owning user's login observed without any start call, fresh process identity, write survived, removal retained the data | Windows 11 receipt (PW4, founder VM); minimum-OS and per-platform resource budgets (D8); remaining two-user, reboot/login/logout and sleep/resume receipts; S7-F1 (per-user MSI, winget) and S7-F2 (organization-owned signing custody) answered 2026-10-27, vendor enrollment deferred | Collect the remaining platform, manager and session/isolation receipts (#857, #907). Supervisor integration, execution protection, executable update/restore and clean-machine acceptance remain open (#865, #1007, #1054). The S7-F1 Windows channel and S7-F2 custody enrollment stay founder-keyed. |
| M4 | Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner) | in progress | LC-S5A–D #843/#844/#845/#846; LC-S6A #848 completed H03/H05 model allocations; LC-S6B #861, C1 #869 and C2a #875 merged selected-local foundations. The pinned mixed-executable profile (#901), its five retained capability results (#903) and fresh selected installer principals (#908) landed. | S5 retained 42 real-PostgreSQL SyncHarness store tests, model/catalog suites and ten executable Codex reviews; typed capability records, C1 single-executable PostgreSQL evidence and C2a scoped required CI checks. The [runtime results](../../../internal/syncharness/testdata/runtime_results/results.v1.json) record 26 capability-level PASS and 77 NOT_RUN entries for 69 obligations. The five reviewed mixed-binary results were promoted in #903. No individual capability closes a whole obligation: all 69 runtime obligations remain NOT_RUN/SCAFFOLD_ONLY absent separate reviewed promotion. | Complete capture acceptance, installer receipt and LC-S6C4 conversion/recovery for existing one-role installs (#903, #908). D application/accounting, E movement, F recovery, native restore proof, independent-witness proof, and F3/D9 remain open. | complete LC-S6 runtime-proof and acceptance gates; merged foundations do not close M4 |
| M5 | vacant | proposed | staged assertions (steps 1–4) | none | M4 barrier proof; destination admission policy | blocked on M4 |
| M6 | vacant | proposed | none | none | deletion and conflict rules | blocked on M5 |
| M7 | vacant | proposed | steps 5–6, keys, handoff, return | none | request-wide authority and key-custody contracts | blocked on M5/M6 |
| M8 | vacant | proposed | none | none | reporting disclosure and controls (founder) | UI states may start early; collection stays off |
| M9 | vacant | proposed | none | none | all exit gates; transition plan for existing free users (founder) | last |
| LC-S0 | planning lead; fixtures vacant | in progress | text complete | static | fixtures | Complete the residual contract fixtures. LC-S1 merged in #822. |
| LC-S1 | Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner) | merged (disabled) | PR #822 | unit, real PostgreSQL, nine killed mutations, native macOS readiness/version | no live activation | LC-S2 merged (#824). Product activation remains gated. |
| LC-S2 | Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner) | merged (disabled) | PR #824; FLAKE-3 adds fixed lifecycle causes, asymmetric recovery start tolerance, saved-port preflight, Windows stop completion and Linux process-exit observation | unit, mutation, synthetic lifecycle, native real PostgreSQL 4/4 with no shared-memory leak, three executable reviews (19 killed mutations) | no live activation | LC-S3 merged (#825). Product activation remains gated. |
| FLAKE-11F | Codex (implementer); integration owner | merged (#893); owner acceptance pending | Start preflights and reallocates only the next component's ports; server/worker address-in-use exits allow one relaunch within the original readiness budget; Install allocation and probe retries are bounded | deterministic fixture port loss, occupied-port preflight, exhaustion, value-free diagnostics and proportional readiness-budget tests | native port-churn acceptance remains owner-run; no live activation | owner gate and host acceptance |
| LC-S2-P | Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner) | in progress | PW0 #829, PW1 #830, PW2 #831, PW3 #834, slice 164 #836 (attempt-based capability probe), PL1 #838, PL2 #841 merged | native real-PostgreSQL 16 lifecycle proofs in CI: Windows x86_64 (5m17s), Linux x86_64 (3m49s), macOS arm64 (4m8s), macOS x86_64 (8m39s), Linux arm64 (4m5s) | Windows 11 acceptance receipt (PW4, founder VM); minimum-OS and per-platform resource budgets (D8) | owner PW4 receipt and platform acceptance |
| LC-S3 | Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner) | merged (explicit route, managed rollout dark) | PR #825 | route/CLI/MCP/hook tests; executable review (9 killed mutations) plus a default-account fix pass | no live activation | LC-S4 merged (#826). Product activation remains gated. |
| LC-S4 | Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner) | merged (explicit route, managed rollout dark) | PR #826 | route/console and real API tests; executable review (10 killed mutations) | no live activation | The D8 decision is recorded (#828). LC-S2-P has five native CI rows (#834, #838, #841), M0c is recorded (#837) and LC-S5 model work merged (#843–#846, #848). The owner gates remain. |
| LC-S2-R1 | Codex GPT-6 Astra (implementer); Fable 5.1 (integration owner) | merged (disabled) | PR #839 | migration-lock cancellation, worker restart policy and lifecycle readiness tests; five executable reviews (two merge-regression tests added) | no live activation | Native service adapters merged dark (#850, #872, #907). Platform and product acceptance remain open. |
| LC-S5 | Codex GPT-6 Astra (implementer); Fable (integration owner) | merged (harness-only): LC-S5A #843, LC-S5B #844, LC-S5C #845, LC-S5D #846; H03/H05 model allocations completed subsequently by LC-S6A #848 | synthetic topology/catalogs/scheduler; typed protocol; local capture/publication/accounting; transition, authority and recovery oracles; trace replay/reducer; H01–H69 manifests | scoped model/vector fixtures and opted-in PostgreSQL miniature transaction, fixture reopen and reducer tests; hosted dependency/byte baselines | [LC-S5-owned inventories and M4 proof](sync-contract.md#open-items-by-milestone); missing production adapters remain SCAFFOLD_ONLY and runtime schedules NOT_RUN | Five mixed-executable capability results are retained (#901, #903). Fresh selected principals are implemented (#908). M4 still owes the remaining real writer, movement, mixed-binary, role (including existing-role conversion/recovery), restore and independent-witness proofs. |
| LC-S6 | Codex GPT-6 Astra (LC-S6A/B/C1/C2a/C2b/C3 implementer); Fable (integration owner) | LC-S6A merged #848; LC-S6B merged #861 (F1 answered yes 2026-10-27); LC-S6C1 merged #869; LC-S6C2a merged #875 (`be4778ee`, 2026-11-04), adding the local-only principal boundary; LC-S6C2b merged #901 (2026-11-07), adding the pinned predecessor, default-off proof profile and mixed-executable CI entry; C3 (#908) implements fresh explicitly selected principal topology, owner acceptance pending; D/E/F remain pending | A separates executable capability evidence from immutable v1 obligations; B adds the selected sync namespace; C1 adds guarded capture and committed-prefix finalization; C2a adds protected admission functions, principal topology refusal and capability revocation drain; C2b separates local rehearsal from disposable mixed-binary evidence; C3 adds separate migration custody and restricted runtime credentials for fresh installations | C1 retains seven single-executable PostgreSQL capability records; C2a required PR checks include scoped disposable-cluster principal/bypass/downgrade evidence; shared-database role experiments remain NOT_RUN, distinct from owner-path results; five C2b H34/H36/H43 mixed-executable results were promoted to identity-bound PASS in #903; C3 allocates one H43 native installer capability, committed NOT_RUN pending all five native child receipts; no obligation promotion | complete mixed-executable capture acceptance; LC-S6C4 conversion and recovery of existing one-role installations; D application/accounting, E movement, F recovery; F3/D9 unresolved | Existing one-role installations remain migration-refused at 0003 (`sync_principals_missing`) and activation-refused (`sync_principal_topology_unverified`); C3 does not adopt or convert them, activate capture, or close broader M4 acceptance; C2a required PR checks do not close broader M4 acceptance; local current processes start after guard installation without the profile, so preinstallation execution and the current-server admitted path remain NOT_RUN |
| LC-S7 | Codex GPT-6 Astra (LC-S7A/C1 implementer); Fable (integration owner) | LC-S7A merged #850 (nine executable reviews, eight fix passes; the first real Linux CI runs replaced the `GetUnit` lookup with `LoadUnit` and removed `User=` from per-user units); LC-S7A-R #856 merged; reboot-and-login receipt recorded 2026-10-30 (Linux arm64 VM); LC-S7B1 #855, LC-S7B2 #860, LC-S7B3 #865 merged; LC-S7C1 merged #872 (three executable reviews, two fix passes, one Windows CI round: autocrlf rewrote the byte-exact `launchctl print` fixture, cured with `.gitattributes -text`; a darwin diagnostics test asserting darwin separators moved to the `!windows` file); LC-S7C2a1 merged #873 (`e5f0acc1`, 2026-11-05): Windows private named-pipe control and boot-session identity; foreground host proof wired on the Windows row; LC-S7C2a2 merged #887 (eight executable reviews, seven fix passes, three Windows CI rounds; the rebase onto FLAKE-11F ordered the fixture's shutdown-channel install before its launch-attempt accounting): console-free child shutdown channel with command cancellation, escalation policy and authenticated host-exit; the `service_shutdown_channel` proof enrolled on the Windows row; LC-S7C2b adds an explicit per-user Windows logon-task adapter and manager-required receipt gate, pending native query classification. The Windows adapter merged in #907. LC-S7D has merged enforcement and dark restore-drill foundations (#946, #975, #1007, #1054) and wired opt-in checkpoint commands into main (#1029, #1103). | explicit foreground supervisor, Linux systemd user and macOS launchd LaunchAgent adapters; two-phase receipt driver and read-only `observe` control; component-set trust format v1 with offline Go, shell, PowerShell and Homebrew verification and channel-owned payload handoff, all dark | hermetic service ownership, authenticated control, desired-state and old-boot fences; native registration, same-boot restart, persisted write and exact removal proven on both Linux CI rows; C2a1 required PR checks are the merged CI evidence; no new independent native receipt is inferred; sanitized diagnostics on failure; C2a2 portable config, descriptor, drain and host-exit proofs; synthetic Windows channel receipt on the Windows row | C2b typed-query premise and native manager receipt open; two-user/reboot/sleep receipts owed; no minimum-OS or Linux x86_64 reboot acceptance yet; one arm64 VM row does not certify the glibc floor | Retain #873 required-check provenance and collect the separate native manager, owner session and isolation receipts (#907). Dark maintenance-fence checks cover lifecycle, service, host and native adapter admissions (#946, #947, #954, #956, #962, #963, #965, #975, #978). Retained removal and same-build reinstall landed (#977, #982). The cold checkpoint API (at most two kept) has five native proof rows (#988, #989). A CLI built from main exposes create, inspect, delete and repair-journal (#1029, #1103), and its inspect command can name the repair (#1108); no tagged release through v0.0.342 includes them. Restore-drill integrity, listing, deletion and reservation are dark (#1007, #1011, #1013, #1054). The executable restore drill, executable update/restore, restore-verified rollback, forward migration on reinstall, custody-loss recovery and D9 remain open. |

### Work items behind the counts

| Milestone | Named work item | State | Evidence or outstanding gate |
|---|---|---|---|
| M0 | Runtime and lifecycle contract text (LC-S0 / M0a) | merged (design) | The first-batch contract and its fixture obligation were separated in #821. Founder decisions are recorded in #828. |
| M0 | Standalone identity and policy design (M0b) | merged (design) | B1-POLICY maps operation families, bootstrap and offline authority (#891). |
| M0 | Synchronization contract (M0c) | merged (design) | #837 recorded the contract. M0C2 closed the six M4-blocking design items (#842). |
| M0 | LC-S0 executable contract fixtures | in progress | LC-S0 records static evidence. The residual fixture work remains open (#821, #842, #891). |
| M0 | Remaining contract decisions | in progress | M0c closed the six M4-blocking design questions in #842. The numbered open items and their milestone owners remain in the M0 summary and synchronization contract. |
| M1 | Local runtime selection (LC-S1) | merged (disabled) | Server and worker accept the explicit runtime profile (#822). |
| M1 | Disposable lifecycle core (LC-S2) | merged (disabled) | Installation, process ownership, inspection, repair and removal landed in #824. |
| M1 | Migration waits and worker restarts (LC-S2-R1) | merged (disabled) | Cancellation and restart policy landed in #839. |
| M1 | Platform lifecycle proofs (LC-S2-P) | merged (disabled) | PW0–PW3 added the Windows CI lane, private filesystem, child lifecycle and PostgreSQL proof (#829, #830, #831, #834). PL1–PL2 added the four Unix rows (#838, #841). Later work added native Windows lint (#921), ran the CI result checker locally (#945), expanded failure classification (#1070), reduced package test cost (#966), and adjusted package and job time limits (#960, #1045, #1092, #1096, #1105). |
| M1 | Port-collision recovery (FLAKE-11F) | merged (disabled) | Bounded reallocation for an address lost between selection and bind landed in #893. |
| M1 | Checked reads and writes (LC-READERS) | merged | Checked opens cover the manifest and journal, private records, directory operations, readiness, journal append and child logs (#1017, #1020, #1026, #1027, #1030, #1032). #1033 distinguishes a missing file from a non-directory ancestor on Windows. Windows private atomic publications retry transient sharing failures, first in service-lease and boot-record publication and then in the common writer (#912, #983, #984). |
| M1 | Linux file leases and cancellation (LC-LEASE) | merged | #1061 passed the operation context through checkpoint create, inspect and delete while preserving their independently bounded Linux file-lease wait; repair-journal uses its live operation context for the lock and manifest reads (#1103). Bounded waits reach openers, writes, locks and journals (#1035, #1046, #1049, #1053), checkpoints and record readers (#1061, #1063, #1068, #1073), service operations and PostgreSQL boot binding (#1077, #1078, #1081, #1082, #1084, #1086, #1087, #1091, #1093, #1097). The host answers control requests while work is in flight (#1065). |
| M1 | Private-file identity and tree validation | merged | LC-IDPIN-1 pins file identity (#950), FLAKE-63 and FLAKE-63B retry concurrent tree walks (#1051, #1052), and LC-TREEWALK-F1 distinguishes an object that disappeared (#1058). |
| M1 | Package source contracts (LC-CONTRACT) | merged | The reader, writer and removal inventories and their cost fix landed in #1036, #1047 and #1050. #1104 reduced the cost of the separate lease source contract. |
| M1 | Owner port-churn acceptance | owner receipt owed | FLAKE-11F has deterministic fixture proof, and #893 reports passing owner-run port-churn rounds on its candidate. The FLAKE-11F progress row still lists formal native acceptance as pending. |
| M1 | Supported lifecycle integration | in progress | The five CI rows prove the disposable lifecycle (#834, #838, #841). Integrating it into the supported product remains open. The platform and session receipts are counted under M3 (#857, #907). |
| M2 | Local connection routing (LC-S3) | merged (explicit CLI) | The shipped account route commands show, set or clear a named account's local connection route for CLI, MCP and hook clients (#825). |
| M2 | Account-console route (LC-S4) | merged (explicit CLI) | The account console can use the explicit route without hosted directory discovery (#826). |
| M2 | Offline console proof (B1-CONSOLE) | merged (fixture proof) | Hermetic composition exercises the routed console (#892). |
| M2 | Offline data reads (B1-READ) | merged (fixture proof) | Routed transcript, memory, fact, reference and curation reads have composition tests (#895). |
| M2 | Offline messaging and delegation (B1-MESSAGE) | merged (fixture proof) | Local message and delegation workflows have composition tests (#896). |
| M2 | Standalone account bootstrap and policy | proposed | M0b records the design. Complete standalone authority and operator bootstrap remain M2 gates (#891). |
| M2 | Full offline operation inventory and lifecycle integration | proposed | The B1 proofs cover selected operations. M2 still requires its complete offline inventory, restart and concurrency checks, identity-safe route changes and retrieval comparison. Hooks adopt the route per event and running MCP clients adopt it after restart (#825). |
| M3 | Native service adapters and control (LC-S7A / LC-S7C) | merged (dark) | systemd and launchd (#850, #872, #899), Windows transport, child shutdown and per-user logon-task adapter (#873, #887, #907). Windows shutdown preserves the lost-acknowledgment deadline (#931). Service control settles a completed ordinary command before replying (#970) and waits up to the response budget for handlers before removing the endpoint, recording an incomplete drain on timeout (#976). |
| M3 | Component trust, channel ownership and private generations (LC-S7B / LC-S7D0) | merged (dark) | Verifier, bootstraps, receipts and handoff (#855, #860, #865), private Windows trust-record seam and generation preparation, seal and verification (#897, #930, #939, #943). |
| M3 | Update record and maintenance-fence enforcement (LC-S7D1) | merged (dark) | #941, #949 and #951 define and validate the fence. #946 and #947 cover lifecycle and publication, #952 fixture cleanup, #954 transitions, and #956 and #962 the host and status. #963, #965 and #975 fence native adapter mutations. #978 pins systemd unit removal order under both locks, and #967 restores running intent before the native service proof reinstalls the registration. |
| M3 | Retained-data removal and reinstall (LC-S7D2A–D) | merged (dark) | Ordinary removal keeps data (#977, #981). On Unix, #980 syncs the parent directory when publishing a new journal or private directory; Windows flushes journal file data and skips the directory sync. Exact same-build reinstall verifies identity before clearing the removal marker (#982). Failed and repaired reinstalls have rollback fixtures (#1009). |
| M3 | Cold checkpoint storage and proof (LC-S7D2E–F) | merged (used by the CLI on main) | The recovery boundary, inventory, witness, native proof, copy retry and control-runner test landed in #986, #988, #989, #990 and #992. #993 clears stale configuration temporaries that can prevent checkpointing. Inspection, diagnoses, journal settlement and held-root deletion followed (#998, #1001, #1002, #1015, #1018). #1029 wired the API to the CLI. |
| M3 | Restore-drill verification, record and rollback compatibility (LC-S7D2G) | merged (dark) | Offline integrity and compatibility decisions (#1007), drill listing and held-root deletion (#1011, #1013, #1014, #1023). |
| M3 | Restore-drill storage admission and reservation (LC-S7D2G4) | merged (dark) | Estimate and volume identity (#1034), Linux allocation proof (#1037), Windows handle-relative creation and reservation primitives (#1039, #1043, #1048), reservation, record and discard (#1054). |
| M3 | Service-host removal and endpoint identity (LC-HOST-REMOVE-STOP / LC-HOST-ENDPOINT) | merged (dark) | Removal waits for a deferred stop (#1067), and the developer harness waits out a busy host on start, stop and health (#1072). A guarded Windows read (#1074), discovery bound to one listener start (#1075) and one fault for repeated refusals of the same stop (#1076) followed. |
| M3 | Linux arm64 reboot and login (LC-S7A-R) | owner receipt retained | The driver landed in #856. #857 records the systemd owner run on a disposable arm64 VM. |
| M3 | Checkpoint create, inspect and delete (LC-S7D2F) | merged (opt-in CLI on main; in no tagged release) | CI command checks, disconnected handler, adapter and signal context (#1003, #1008, #1012, #1016, #1019, #1022). #1029 exposed the three verbs. A refused mutation avoids early lock creation (#1031). |
| M3 | Checkpoint traversal and receipts (LC-CKPT-WALK / LC-CKPT-RECEIPT) | merged (opt-in CLI on main; in no tagged release) | On Linux and macOS, checkpoint creation verifies its copy through the held recovery directory; checkpoint listing, deletion and failed-create discard also use that directory (#1057, #1060, #1062, #1064, #1066, #1079). An unreadable witness makes inspection refuse instead of guessing (#1038). A failed create preserves its cleanup outcome when a second storage error follows (#1069). |
| M3 | Checkpoint journal repair and inspect hint (LC-CKPT-TORN-JOURNAL) | merged (opt-in CLI on main; in no tagged release) | Internal repair and append barriers (#1080, #1083, #1085, #1098, #1102). #1103 added repair-journal to the CLI on main. Inspect can identify a repairable tail (#1106, #1108). CI requires the checkpoint command tests (#1111). |
| M3 | Windows 11 PW4 and native session/isolation receipts | owner receipt owed | #834, #872 and #907 supply native CI evidence. PW4, the remaining reboot/login/logout, two-user and sleep/resume receipts remain owner gates. #857 covers one Linux arm64 VM. |
| M3 | Minimum OS and platform resource budgets (D8) | owner receipt owed | #828 records the decision. The native CI matrix (#834, #838, #841) does not establish the acceptance floors. |
| M3 | Native installer channels, signing custody and activation | proposed | The S7-F1/F2 channel and custody decisions are recorded. Their rollout gates remain founder-keyed. Dark verifier, handoff and private Windows generations are on main (#855, #860, #865, #939). |
| M3 | Coordinated update and rollback execution | proposed | Dark fence enforcement, retained reinstall and the rollback compatibility decision are on main (#946, #975, #982, #1007). Executable update, including forward migration and custody-loss recovery, remains open. |
| M3 | Restore-drill execution and restore verification | proposed | Main contains internal verification, reservation and discard routines (#1007, #1054); no command executes the drill. Running the drill and proving a restore remain open. |
| M4 | Sync model and failure harness (LC-S5) | merged (dark) | Scheduler and fixture model, identity and capture, compound publication, deletion, accounting and transition models (#843, #844, #845, #846). #848 completes the model allocations. |
| M4 | Runtime evidence and sync schema (LC-S6A/B) | merged (explicit server and worker selection; managed sync dark) | Executable evidence records and the separate sync migration namespace landed in #848 and #861. |
| M4 | Writer capture and principal checks (LC-S6C1/C2a) | merged (dark) | Guard migration and PostgreSQL capability evidence (#869, #875). |
| M4 | Mixed old/new executable proof (LC-S6C2b) | merged (default-off proof profile; managed sync dark) | The pinned predecessor profile merged in #901. #903 retained five identity-bound capability results. |
| M4 | Fresh installer principals (LC-S6C3) | merged (dark) | Explicitly selected fresh installations can provision separate principals (#908). The broader M4 gate remains open. |
| M4 | Fresh installer principal receipt | owner receipt owed | The topology landed in #908. Its installer capability remains NOT_RUN in the committed runtime results. |
| M4 | Complete writer and capture acceptance | in progress | Five mixed-executable capabilities have retained results (#903). The remaining writer/capture matrix still gates M4. |
| M4 | Existing one-role conversion and recovery (LC-S6C4) | proposed | The fresh-install path in #908 leaves this gate open. |
| M4 | Application accounting (LC-S6D) | proposed | Model allocations landed in #845 and #848. Production application accounting proof remains open. |
| M4 | Movement (LC-S6E) | proposed | The separate schema and guarded capture landed in #861 and #869. M4 still requires its movement proof. |
| M4 | Recovery and independent restore witness (LC-S6F) | proposed | M4 still requires native restore evidence and F3/D9. The component rollback decision in #1007 serves M3. |
| M5 | Device enrollment and policy negotiation | proposed | M5 requires least-privilege enrollment and destination policy (#818, #837). |
| M5 | Capture barrier and capacity admission | proposed | M5 depends on complete M4 writer evidence and both directions of admission (#837, #842). |
| M5 | Consistent snapshot and resumable bootstrap | proposed | Includes the read replica, both populated bootstrap directions and the transition watermark (#818, #837). |
| M5 | Request inspection and disconnect/re-enroll | proposed | Includes authority-aware read projection, revocation and expired cursors (#818, #837). |
| M6 | Transcript writes | proposed | M6 transcript domain row (#765) and synchronization rules (#837). |
| M6 | Memories and facts | proposed | M6 identity, version and tombstone row (#765) and synchronization rules (#837). |
| M6 | Message workflows | proposed | M6 compound operation and authority row (#818, #837). |
| M6 | Curation | proposed | M6 curation authority and lease row (#765) and synchronization rules (#837). |
| M6 | Avatars and remaining declared domains | proposed | M6 revision, exclusion and deletion row (#765) and synchronization rules (#837). |
| M7 | Connected message delivery and email authority | proposed | M7 connected authority and hosted-delivery gate (#818, #837). |
| M7 | Connected secrets and TOTP | proposed | M7 key lifecycle and custody gate (#818, #837). |
| M7 | Populated-account adoption, join and return to local use | proposed | M7 acceptance includes continuity, planned disconnect and unplanned downgrade (#818, #821). |
| M7 | Revocation, capacity and accounting | proposed | M7 requires access reconciliation, offline oversized-account behavior and product accounting (#818, #837). |
| M8 | Reporting disclosure and receiving service | proposed | M8 requires the field and retention decisions and a receiver with an accountable owner (#818, #821). |
| M8 | Independent bounded reporting | proposed | M8 requires bounded reporting queues and continued local use during reporting failures (#765). |
| M8 | Status and capability visibility | proposed | M8 specifies status visibility and contextual upgrade information (#765), with dependencies for local and connected states refined in #821. |
| M9 | Cohort rollout and shadow comparison | proposed | M9 starts with synthetic accounts and explicitly enrolled machines, limits read comparisons to authorized isolated data, and records each cohort's owner, exact versions, enabled operations, evidence location, rollback procedure and next review point (#765). |
| M9 | Pause, recovery and stop-sync | proposed | M9 requires an exercisable stop and recovery path preserving local access (#765). |
| M9 | Support and default-change gate | proposed | Includes populated-account transition evidence, supported-platform receipts and the existing free-user transition decision (#818, #821). |

### Evidence from individual slices

LC-S6B implements the first production sync schema in a separate embedded
`internal/store/sync_migrations/` namespace with its own Goose version table.
Only `WITSELF_RUNTIME=local` together with `WITSELF_LOCAL_SYNC_SCHEMA=1` selects
migration and the separate `/sync-readyz` check; core schema, core readiness,
hosted defaults and unselected archive bytes remain unchanged. Installation
persists a database-wide archive requirement even after selection is removed.
The versioned sync extension includes every portable evidence stream, including
empty streams; live capability/admission/capture state is excluded and cannot
confer authority after import. Finalization and account purge refuse until E/F
supply retained floors, successor publication and terminal denial. Budgets are
explicit and empty by default. LC-S6B (#861) and LC-S6C1 (#869) merged the schema, guards, admission, seal and activation; C2b's
later five mixed-executable results cover H34/H36/H43 (#901, #903). The registry work here establishes
the H47 registry component only, not movement completion, sync activation or
M4 acceptance.

LC-S6C1 adds sync migration 0002 and a reviewed fixed-order domain-table
inventory, relation-lock installation drain, explicit admit/touch/seal/commit
transactions, deferred semantic coverage, and an account committed-prefix
counter. Explicit selected-local store calls enable capabilities and activate
capture under a session gate; the same physical connection acknowledges a pinned
snapshot, whose materialization remains D. Capture status is separately typed as
`disabled`, `bootstrapping` or `suspended`, with no `ready` state. Dashboard
preferences are the only converted production writer; every other covered writer
against a capture-active account refuses until D supplies its admitted adapter.
Hosted and unselected-local behavior remains unchanged. The seven C1 capability
records are scoped to single-executable PostgreSQL experiments; prepared
transactions remain NOT_RUN when the server reports `max_prepared_transactions=0`.
All H obligation statuses remain NOT_RUN/SCAFFOLD_ONLY. C2a supplied the scoped disposable-cluster principal boundary (#875), C2b supplied
CI mixed-executable evidence for five allocations (#901, #903), and C3 supplied the
fresh-install principal topology (#908). Its committed installer capability remains
NOT_RUN. Before capture or M4 acceptance: complete the remaining worker-capture and
mixed-executable proof, obtain the five native C3 installer receipts, complete C4 conversion and
recovery, and prove D application/accounting, E movement and F recovery.

LC-S6C2a adds sync migration 0003 and typed principal preflight, protected
admission/touch/seal/finalization functions, control-table DML revocation,
activation topology checks and a capability revocation drain. Its dedicated
`go-capture-principals` CI job owns a disposable cluster for the actual principal,
bypass and downgrade matrix. The shared local database records
`NOT_RUN disposable_cluster_unavailable` for those role experiments; catalog
and owner-path checks do not substitute for their execution. C2a merged as
`be4778ee` (#875, 2026-11-04); its required PR checks supply scoped CI evidence
for the dedicated job, without promoting any H obligation or shared-database result. Migration 0003 refuses a one-role database that lacks the required principals.
Existing one-role Local Cell installations remain migration-refused at 0003
(`sync_principals_missing`) and activation-refused
(`sync_principal_topology_unverified`). LC-S6C3 adds only fresh explicitly selected
principal topology, with bounded migration custody, private per-role credentials
and restricted server, worker and maintenance logins. Its native
`TestRealLifecycle/InstallerPrincipals` capability remains committed NOT_RUN
until every assertion and cleanup executes; it does not activate capture or
close M4. LC-S6C4 owns conversion and recovery of existing one-role installations.
The owner-only test seam retains the C1 regression matrix and permits the
protected-function path to be checked without making the shared database a
principal-isolation receipt. Everything remains local-only, explicitly selected,
default-off and dark. C2a shipped neither feature: C2b implemented F2's pinned predecessor server and worker and
F4's default-off worker proof profile (#901), and its reviewed CI evidence promoted five capability
allocations (#903). All H obligations remain NOT_RUN/SCAFFOLD_ONLY.


LC-S6C2b pins the immutable sync-schema-1 predecessor `2f1c1943` in the
[driver](../../../internal/tools/capturemix/) and `go-capture-mixed` CI job,
which builds both versions separately and retains their exact identities in
private artifacts. The default-off local capture-proof profile requires selected
sync, a positively identified disposable database and loopback provider stubs;
ordinary local eligibility is unchanged. The proof-only marker is installed
explicitly outside the three-version sync migration namespace and is excluded
from archives. The four server/worker combinations bind
[mixed capability receipts](../../../internal/syncharness/mixed_runtime_results.go)
to `TestCaptureMixMatrix`: H34 profile registration, H36 executable versions,
writer admission and legacy refusal, and H43 mixed downgrade denial. None of
those H rows gains executed mixed-binary evidence from the local owner-login
rehearsal: it records `NOT RUN mixed_binaries_roles_unavailable` and
`NOT RUN proof_profile_database_unavailable`. Its current server and worker start
after guard installation without the profile, recorded as
`NOT RUN current_process_preinstall_unavailable`; the current server's admitted
preferences path is not executed
(`NOT RUN current_server_profile_database_unavailable`). An unavailable offline
predecessor build records `NOT RUN predecessor_build_unavailable`. CI may issue
all five identity-bound PASS capability receipts only after all four combinations complete every
required check with no NOT RUN; process startup or a static job-set test cannot
supply that evidence. Each genuine job records one fixed evidence class in the
row checks and private artifact: `guard_cause_exact` requires the observed
`sync writer not admitted` cause; `guard_cause_hidden` is allowed only for
`support_ticket_age_out` (generic batch error) and
`transcript_storage_reconcile` (failure count), whose predecessor callbacks hide
the cause, together with unchanged candidate rows; `preguard_refusal` is allowed
only for `account_purge`, whose nonzero-sync-version destruction refusal occurs
before the covered-DML guard, also with unchanged rows. All other profile jobs
require `guard_cause_exact`; these per-job qualifications do not claim an
unobserved exact guard cause. The owner recorded the identity from post-merge
run 42407817035 (artifact `capture-mixed-evidence`, 2026-11-07) in the repository
runtime results. The five allocations are PASS with evidence class
`mixed_binaries`; H34/H36/H43 gain only these capability rows. These five allocations leave C3's installer receipt, existing-installation
conversion, D–F and M4 acceptance open. The selected fresh-install topology itself
merged in C3 (#908). This evidence promotion
changed no production behavior.

LC-S7A adds an explicitly selected local foreground host and a per-user Linux
systemd adapter around the existing lifecycle. Its supervisor holds a lifetime
lease, persists stopped and maintenance fences, authenticates local control,
and reconciles old-boot records without signaling reused PIDs. LC-S7C1 merged #872
(three executable reviews, two fix passes, one Windows CI round: autocrlf rewrote
the byte-exact `launchctl print` fixture, cured with `.gitattributes -text`; a
darwin diagnostics test asserting darwin separators moved to the `!windows`
file). It adds the
macOS per-user LaunchAgent in the owning user's `gui/<uid>` domain, selected only
by explicit local `service install`, and extends the same native proof to both
macOS CI rows: registration, same-boot host restart, authenticated write
persistence and exact removal. Missing GUI/user-manager capability records
`NOT_RUN service_manager_unavailable` and exercises foreground persistence.
Hermetic fakes establish rendering and refusal behavior. Since #899, launchd
Apply consults `print-disabled` and enables only an explicitly disabled label; enabling
can leave a harmless persistent per-label override in the gui domain listing after
removal. `KeepAlive=false` leaves restart supervision to the
host; the durable desired-state fence keeps explicit `service stop` stopped.
Availability after reboot means after the owning user's login. macOS minimum-OS, logout/login, sleep/resume, reboot, two-user and resource-budget
receipts remain owed. C2a2 added the Windows child shutdown channel (#887) and C2b
added its opt-in task adapter (#907). The manager and owner receipts remain
separate. Hosted startup remains the default with an empty WITSELF_RUNTIME. This
service proof adds no installer change. The separate Linux
arm64 owner reboot receipt was recorded 2026-10-30 (M3 row above); see
[service-reboot-receipt.md](service-reboot-receipt.md).

LC-S7C2a1 implements the opt-in Windows foreground control foundations: a private
owner/SYSTEM named pipe, peer PID/creation-identity/TokenUser checks before HTTP
or bearer bytes, a private installation/generation/revision/lease-bound endpoint,
and a validated boot-session GUID with fail-closed old-boot reconciliation. The
Windows row wires the existing foreground persistence proof with value-free
boot and endpoint diagnostics. C2a1 merged as `e5f0acc1` (#873, 2026-11-05);
its required PR checks are the CI receipt under the owner's merge rule. No new
independent native success receipt is recorded here, and cross-compilation is
not a Windows receipt. The pipe DACL and same-user peer check
supplement bearer authentication; same-user compromise is outside the isolation
claim. C2a1 registers no task and retains console CTRL_BREAK child stop, including
its no-console refusal. C2a2 owns console-free child shutdown, C2b owns the task
adapter, and two-user/reboot/login/sleep/Fast-Startup and minimum-OS receipts remain
owed. Empty `WITSELF_RUNTIME` remains hosted.
RECEIPT-1 pins one shutdown receipt per successful stop helper call and two for the synthetic two-host proof, with CI projecting at most four validated receipts per package from a passing native service proof.

| LC-S7 | Codex GPT-6 Astra (B3 implementer); Fable (integration owner) | LC-S7B3 merged #865: channel receipts/adapters, private payload generations, handoff journal, protected activation (dark); two executable coverage reviews and one fix pass (a lexical ownership-overlap check that could claim a case alias of a package-owned path was replaced by observed file identity; 14/14 mutations killed) | [component-set trust v1](component-set-trust.md#channel-ownership-and-payload-handoff) | hermetic ownership, generation and handoff checks; B1/B2 corpus unchanged; native evidence remains separate | LC-S7D supervisor execution protection and update flow; Windows ACL persistence/MSI; production signing custody | LC-S7A supplied the systemd adapter (#850), and LC-S7C supplied launchd (#872) and the Windows logon-task adapter (#907). Supervisor integration of protected execution and update/restore acceptance remain open. |

LC-S7C2a2 adds a typed local-only child shutdown descriptor and a private pipe
per child incarnation. A suspended launch publishes the descriptor; the child
verifies its identity and waits before store startup until the host publishes its
accepted record and disarms the launch job. Authenticated cancellation reaches the
server and worker production contexts. Only a runtime-ready child with an accepted
request and a retained launch-time handle can be forced after its 15-second drain;
a confirmed forced exit permits the rest of the tree to drain, with a non-graceful
result. One 75-second tree budget includes PostgreSQL's ordinary stop. Authenticated
`exit-host` separates acceptance from observed host/lease exit, and removal persists
stopped intent before requesting it. Windows synthetic tests and the native row
require `PASS service_shutdown_channel`; native execution is still the owner's CI
receipt. The dark task-registration adapter merged in C2b (#907). The native manager
registration receipt and the reboot, startup, sleep and two-user owner receipts
remain outstanding. Hosted startup remains the default and does not select the Windows child shutdown channel.

LC-S7C2b adds the dark, explicitly selected `windows-logon-task` adapter and a
`task-host --runtime=local` entry that reopens existing installation authority.
New Windows installations allocate alphanumeric IDs for the strict task-name
namespace; existing IDs remain unchanged, and legacy underscore IDs are refused
by this adapter rather than aliased to another registration name.
The Windows CI service proof selects this manager and requires ordered stage
receipts plus passing child assertions for typed query capability, exact
registration, on-demand launch, authenticated write/read, fresh same-boot
identities, durable stop, exact unregister, resource closure and bystander/data
survival. Capability-only and foreground outcomes cannot close that receipt.
The native absent/access-denied/RPC exit-code triplet has not been established;
production therefore refuses with `query_result_untyped`, and CI records the
missing manager receipt instead of inferring success from English diagnostics.
The benign-default export table remains empty pending a native export; portable
XML and fake-manager proofs are not native acceptance. Reboot/login, A/B users,
sleep/resume and Windows 11 minimum-OS evidence remain owner receipts.

LC-S7D1A adds private journal-authoritative update-record and maintenance-fence
foundations only. The fence now governs lifecycle admission (#946), service publication and
work-enabling transitions (#947, #954), host scheduling and status (#956, #962),
and native adapter mutations (#963, #965, #975). Executable update, update repair
and a public update start/resume command remain open.
There is no supported operation that clears a maintenance fence. Manual deletion
is never a safe recovery procedure. D1B supplied enforcement and legacy-path coverage (#946, #954, #962, #975, #978).
Executable update requires separate proofs. The intent-creation helper is withheld
because legacy manifests cannot authenticate component-set identity. Retained
record helpers require pre-existing private intent and matching immutable
metadata; they do not provide executable recovery. D1A deferred the manifest generation fields to the enforcement unit. D1B enforced admissions without adding them, so that part of its assignment remains open. The shipped
and predecessor readers reject manifests carrying `active_generation` or
`maintenance_generation`.
Older binaries reject journals that contain an update operation or an
`update_id`. The current reader accepts valid open and closed update records.
While an update is open, inspection and protective shutdown remain available.
The cell refuses startup, repair, removal, reinstallation, checkpoint changes
and recovery drills. These requests leave the journal, manifest and PGDATA
unchanged. A protective stop can still record stopped intent. A downgrade
does not resume an update.

The hosted dependency boundary forbids a localcell trust import. Authenticated
installation/channel identity, a safe complete-stage discard API and migration
lock/process observations remain prerequisites. ACK/quiesce, migration,
activation, authenticated health, commit and native update receipts remain
pending. D2 still owns rollback and restore; its same-build retained-data reinstall (#982) and
cold recovery points with explicit checkpoint commands on main (#1029) have landed. D9 remains a
separate founder decision. These foundations do not claim M4/M5 completion
or a supported offering.

LC-S7D2A bounds ordinary removal to a verified stop and durable launch refusal.
It preserves the initialized installation identity, PGDATA, private run custody,
the entire journal, payload/trust/service recovery material and temporary
spool/tmp/log files. The omitted-when-false `removal_retained` marker makes Start
refuse before any journal record, credential read or launch (only its operation
lock may be created first) and independently refuses service PostgreSQL boot;
retained roots are not adopted by Install.
D2A supplied no reinstall; D2D later added the explicit identity-exact, same-build `Reinstall` (#982). Current journals close runtime cleanup and
the remove operation before the manifest checkpoint clears. Repair settles only
the surviving obligation, without inventing missing credentials or history,
replaying purge intent, or duplicating completion after a crash. Only a current
explicit purge authorizes deletion of the existing owned cleanup targets; no
extra trust or payload roots are added. Temporary-file retention makes no durable
pending-work guarantee. Same-build retained-data reinstall merged in #982, with a native lifecycle proof
and retained-state tests (#1009). Executable update, native restore, D9
and the remaining five-platform acceptance evidence are pending. M4 and M5 make no
completion claim.

LC-S7D2D adds one dark lifecycle operation, `Reinstall`, that readmits exactly
the installation an ordinary removal retained. The caller names the installation
identity read from `Inspect`; nothing else readmits a retained root, and
`Install` still refuses it. Under the operation lock and the maintenance fence,
and before any write beyond the `run/` lock entries that its lock prefix creates
on a purged root (as Start's does), Reinstall requires that exact identity, the
retained marker on an installed manifest with no cleanup checkpoint, a verified
default account, a last verified schema equal to this build's, a closed journal
with no torn tail, no live or unproven component, a service descriptor, if any,
that is not in maintenance, Faulted or mid-transition, private PGDATA whose
`PG_VERSION` is a small regular file reporting PostgreSQL 16, and complete
retained custody: the bootstrap password, plus all six selected credentials for
a selected layout. `Inspect` reports `explicit reinstall available` only where
the same offline admission predicate holds, and otherwise `reinstall
unsupported`. Reinstall then journals four steps. It starts
PostgreSQL only for the proof. It proves identity read-only: a legacy layout
compares the default account and the applied schema through the bootstrap role,
and a selected layout reruns the install-time principal verification (credential
authentication, schema equality, account readiness, startup grants and the
privileged-session drain). A selected layout's bootstrap password is
format-checked only, because that layout never uses the bootstrap login after
install. It stops PostgreSQL, and only then clears the marker,
last. A failed proof is stopped and closed with the marker still set. Repair
settles an interrupted reinstall to stopped and never clears or sets the marker,
so the cell is readmitted exactly when that final publication was durable. No
credential is created, rotated or deleted; nothing is migrated, converted,
purged or deleted, and each layout stays as it is. A running desired state
recorded while the cell was removed takes effect after readmission, as after any
Repair. Forward migration on reinstall, restore, rollback and custody-loss recovery remain
pending; D9 (an independent witness or copy that survives whole-host loss) separately awaits
the founder's decision. Main wires cold checkpoints into the CLI (#1029) and contains the dark
verifier and rollback compatibility decision (#1007). Until D1 and D2.1 exist, a different build
refuses with `local_reinstall_version_mismatch` and the data stays retained. This is no M4/M5 completion or supported-offering claim.

LC-S7D2E0, LC-S7D2E1 and LC-S7D2E2 add cold checkpoints; on main
`witself local checkpoint create|inspect|delete` reaches them, opt-in per call,
and [`repair-journal`](../../cli-command-surface.md#settling-a-torn-checkpoint-journal) can discard an eligible suffix with explicit consent.
A successful `inspect` can return `next_action=repair_checkpoint_journal` and
`next_command` when it observes a compatible torn journal. Running the command
checks the cell and its current journal again.
`Checkpoint` copies the PGDATA, `manifest.json` and
retained custody (the bootstrap password, plus the six role credentials in a
selected layout) of the installation named by its exact identity from
`Inspect`, byte for byte, into a new `recovery/<id>/`. It re-reads every copy
against its copy-time digest, writes `inventory.json`, and writes `witness.json`
last; only a witnessed checkpoint is complete. Before any write it proves the
cell cold: no live recorded component, no `pg/postmaster.pid`, and a
`pg_controldata` cluster state of `shut down`. Before the witness it requires an
equal second control reading, no `pg/postmaster.pid` and an unchanged
`pg/global/pg_control`; process liveness is not re-checked then. `pg_controldata`
runs from `Binaries.PostgresDir`, so a
bundle without it refuses every checkpoint; both CI bundles now preflight it. At
most two complete checkpoints are kept, and a new one starts only when free space
is at least 2·S + 1 GiB, where S is the estimated size of the copy and the second
S reserves the drill's space. Only `DeleteCheckpoint` naming one exact identifier
deletes a checkpoint; purge, removal, `Reinstall` and Repair keep checkpoints. A
checkpoint holds all data and every password, survives purge, and is not proven
restorable until the D2.1-b2 drill: complete means that the writer finished, not
that the data was verified. The inventory and witness record digests that a
later check can use to detect accidental corruption or truncation, not a
same-user rewrite. A dark offline verifier can recheck a retained checkpoint (#1007). On main,
inspect lists witnesses without running that verifier, so a damaged checkpoint
may still be listed as complete (#1029). Windows transient refusals while publishing a
copied file or reopening it for re-hashing use the shared 2 s retry budget and
25–200 ms backoff, bounded also by 10 s plus 100 ms per planned file in cumulative
requested sleep and by context cancellation. Other failures remain single
attempts. Ordinary operations
validate only the `recovery/` directory itself; `Checkpoint` and `DeleteCheckpoint`
validate all of `recovery/**` and refuse a tree that fails, which must then be
repaired by hand. `Inspect` validates and lists checkpoints only while holding
the cell lock, reporting `checkpoint_listing: listed`. It reports `busy` while
another operation owns the cell, or `unowned` when no lock file exists and the
recovery boundary cannot be shown absent; neither state means there are no
checkpoints. With no lock file and an absent boundary it reports `listed` with
no checkpoints and creates nothing. A private unknown entry in `recovery/` (for
example a 0600 `.DS_Store` on Unix) blocks `Checkpoint` but permits `Inspect`
and exact-id `DeleteCheckpoint`; a non-private entry (for example 0644 on Unix)
makes both mutations and an owned `Inspect` refuse until repaired by hand.
A new installation in a purged root inherits the old checkpoints, with their
passwords, which count toward the limit. W1 uses synthetic files written by a
restricted-token child with real inherited ACLs; real PostgreSQL files are
copied on Windows only by the
native proof. LC-S7D2E2 requires that PostgreSQL 16 proof,
`TestRealLifecycle/Checkpoint`, on all five CI rows, and the command's
proof, `TestRealLifecycle/CheckpointCommand`, is required on all five too. The offline verifier, drill record and rollback compatibility decision (#1007),
held-root drill listing and deletion (#1011, #1013), and storage admission and
reservation (#1034, #1037, #1048, #1054) are dark. The executable restore drill,
rollback, update wiring and D9 remain pending. M4, M5 and the supported offering
retain their completion gates.

LC-S7B1 supplies the frozen component-set format, offline Go verification,
fixture vectors and manifest tooling. LC-S7B2 adds explicitly selected shell and
PowerShell bootstrap verification and a dormant Homebrew helper, with parity
suites over the unchanged B1 corpus. Default installer behavior and all three
current Homebrew formulae remain unchanged. LC-S7B3 adds explicit channel
receipts and observe/preflight adapters, four bounded private payload generations,
persisted acquisition authority, a separate lifecycle handoff journal, and an
activation receipt with a harness-only launch identity check. The previous
active generation is retained; unknown process visibility refuses retirement.
The trust-record I/O seam merged with the public Windows refusals retained (#897).
Separate dark Windows work prepared private generations and added the root seal,
fresh verification and read-only sessions (#930, #939, #943). Windows trust-record
persistence remains open. A pathname check
does not atomically bind a later execution: LC-S7D still owns supervisor wiring,
execution protection and update/restore acceptance. No production root, manifest
publication, release-pipeline change or MSI build is introduced. S7-F1 follow-up
owns the production Windows channel and S7-F2 owns production signing custody.
B1, B2 and B3 are merged (#855, #860, #865); M3 and M9 remain incomplete. Gate
lessons from this arc: B2 passed the full local gate and then failed CI on
ShellCheck findings the local gate never ran, so `make check` now runs the same
ShellCheck and actionlint analysis as CI (#862); a scratch directory that the
LC-S7A fix passes had committed by accident was removed (#863).
Four CI flakes were then fixed at their root rather than retried: a
migration-cancellation assertion that depended on which stage a deadline
expired in (#859); the lifecycle fixture's non-atomic pidfile publication on
Windows (#864); a Windows direct-stop identity mismatch, where the test
launched `pg_ctl` from the short-name temp root while the record carried the
symlink-normalized long root, now reported with fixed, source-safe causes
(#867); and a Windows launch-refusal test whose absolute one-second deadline
let the start-deadline refusal masquerade as the ownership refusal, now
calibrated from a measured fixture startup and asserting the exact refusal
reason (#868). LC-S6C1's own gate added one lesson: an immediate-success
expectation after releasing an old snapshot contradicts the horizon contract,
so the test now waits with a bounded, classified resume loop whose per-attempt
operation context is separate from the retry allowance, and a refused
activation releases its session gate explicitly before the transport closes.
FLAKE-6 (#871) adds the shared-gate lesson: a `pg_catalog` snapshot test must
scope to its own fixture schema family because packages run concurrently against
one shared gate database.

Later merged gate lessons through `dbacf2a1` keep test-environment repairs,
diagnostics and product behavior distinct:

- FLAKE-8 (`ec95fa6f`, #876, 2026-11-04) gives fixture admission a bounded,
  horizon-aware retry using the existing production predicate, with classified
  failures and a proportional allowance; production admission remains unchanged
  ([fixture retry](../../../internal/store/sync_capture_fixture_retry_test.go)).
- FLAKE-7 (`22b926a9`, #880, 2026-11-05) observes the exact installation-drain
  lock through a dedicated connection, with proportional bounds and a pool-pressure
  regression ([drain proof](../../../internal/store/sync_capture_drain_test.go)).
- FLAKE-10 (`304bf7ef`, #885, 2026-11-06) excludes abandoned-client cancellation
  from host diagnostics while preserving host cancellation and independent joined
  failures. This is a scoped diagnostic correction, not a lifecycle acceptance
  receipt ([control diagnostics](../../../internal/localcell/service_control.go),
  [failure classification](../../../internal/localcell/service_failure_site.go)).
- FLAKE-9 (`7eb196e8`, #881, 2026-11-06) waits for the fixture startup signal
  before the original strict readiness assertions; production behavior and readiness
  requirements stay unchanged ([startup wait](../../../internal/worker/startup_wait_test.go)).
- FLAKE-11D (`5decb873`, #886, 2026-11-06) adds a closed diagnostic line before
  unchanged readiness failures. Instrumentation alone neither fixes readiness nor
  closes FLAKE-11F ([hermetic lifecycle](../../../internal/localcell/lifecycle_hermetic_test.go),
  [native helper](../../../internal/localcell/lifecycle_integration_test.go)).
- SBX-1 (`97732ae8`, #888, 2026-11-07) disables VCS stamping only for the
  executable-name fixture built outside a repository. It is a sandbox fixture
  repair, not a product lifecycle change or global stamping override
  ([harness test](../../../internal/tools/localcellharness/main_test.go)).
- FLAKE-12 (`dbacf2a1`, #889, 2026-11-07) retries Windows transient file-sharing
  failures while fixture records publish, within the existing reader deadline and
  a bounded child rename allowance. The non-Windows transient errno set stays
  empty ([publication reads](../../../internal/localcell/lifecycle_fixture_publication_read_test.go),
  [non-Windows classification](../../../internal/localcell/lifecycle_fixture_publication_read_other_test.go),
  [child publication](../../../internal/localcell/testdata/lifecyclefixture/publication.go)).

The local-cache-first pinned-lint resolution (`303d3e5b`, #874, 2026-11-03)
is a tooling lesson only ([Makefile](../../../Makefile)); it adds no product progress.

LC-S5A/B supply four separately migrated schemas and a minimal witness in one
disposable PostgreSQL database, an ordinary remote-only client, deterministic
scheduling, catalogs, typed identities, strict canonical vectors and immutable
signed receipts. LC-S5C adds synthetic transaction admission and semantic capture,
a committed-prefix counter, compound staging and atomic inert projections,
publication outbox/pin states, payload retirement and evidence pins, and original
action/hour/day accounting. LC-S5D adds the recovery and reproducibility skeleton (its inherited
H03/H05 model deferrals were completed by LC-S6A #848) with distinct
adoption/join/enrollment transitions, restore markers, graph authority transfer,
recovery evidence intervals and overrides, signed continuation proofs, recorded
schedule replay/reduction, and miniature PostgreSQL persistence/reopen evidence.
Every H01–H69 obligation has a versioned manifest. Implemented dispositions bind
directly to executing scoped model/catalog tests; they retain separate
`SCAFFOLD_ONLY` full obligations and `NOT_RUN` runtime capability results. The ten
SC-5 schedules execute controlled model barriers over U/I/V/T/A/S and name each
missing runtime capability. The harness movement registry covers every miniature
table and stream, including empty streams, for all five movement purposes;
production archive policies and unknown production accounting counts remain
unreviewed inventory. The disconnected baseline includes nonempty local capture.
No production caller, migration, endpoint or default is activated, and no
cross-store apply adapter is installed. All fixture schemas, including W, share
one host and database failure domain. C2b supplied five mixed-binary capability results (#901, #903). M4 still owes the
remaining real writer-role isolation, mixed-version, native restore, cross-store
apply, full movement and independent witness proofs. All four slices are merged; failure-harness scaffolding is not
synchronization and does not close M4.

LC-S6A completes the deferred H03 legacy projection backfill and H05 ordered
evidence membership model allocations. Runtime results are separate, versioned
records that bind each capability outcome to its executing adapter, scenario,
build label, database/platform class and retained value-free artifact. They
distinguish fixture, real PostgreSQL, mixed binaries, native lifecycle and
independent failure-domain evidence. No obligation's runtime status changes in
this slice: the v1 scaffold inventory retains `NOT_RUN` and `SCAFFOLD_ONLY`, and
capability evidence cannot promote those fields without a separate explicit,
reviewed promotion step. LC-S6A activates no production behavior. B (#861), C1 (#869), C2a (#875), C2b (#901, #903) and C3 (#908) have merged as
selected-local foundations. C3's installer receipt and C4–F remain open. The M4
runtime acceptance gates are unchanged.

## Founder decisions (answered)

Scott answered D1 on 2026-10-23 and D2–D8 on 2026-10-24, each taking the
planning lead's recommendation. These are the standing answers; a later change
is recorded here with its date.

- **F2 — CI-built immutable predecessor for the mixed-executable proof:** YES (2026-11-02). The predecessor is built in CI from the
  pinned commit `2f1c1943` (the parent of LC-S6C1's merge, sync schema 1, no guards) into a separate output directory, recorded by
  digest in evidence, never fetched from a mutable channel.
- **F4 — Default-off local capture-proof worker profile:** YES (2026-11-02). Under `WITSELF_RUNTIME=local` and the selected sync
  schema only, an explicit opt-in lets the real production worker run its genuine job registrations against the capture guards in
  a positively identified disposable database with isolated test principals and fake provider endpoints; hosted behavior unchanged,
  off by default, never against a real account, nothing ships enabled.

F2/F4 retain these dated YES answers. The owner reconciled the earlier part-C2
scheduling note on 2026-11-07: no scheduling hold remains. F3 is unresolved,
but its question text is not retained in this plan; the owner must supply it
before dependent work. No F3 question is inferred here.

- **D1 — Authorize LC-S1:** YES (2026-10-23). LC-S1 through LC-S4 are merged.
- **D2 — Identity adoption, namespace join and collisions:** adoption preserves
  the account namespace; joins require user-reviewed, per-item resolution; never
  silent remapping (2026-10-24).
- **D3 — Device trust, shared machines and offline access horizon:**
  owner-authorized personal replicas first; stale state is explicit; no promise
  of remote erasure (2026-10-24).
- **D4 — At-rest protection baseline:** an explicit threat model precedes
  whole-account enrollment; vault keys remain client-held (2026-10-24).
- **D5 — Usage reporting fields, linkage, retention and controls:** coarse
  bounded aggregates and a narrow build signal, bounded retention, and reporting
  failure never gates local work (2026-10-24).
- **D6 — Existing free-hosted user transition:** deferred until after M9
  (2026-10-24).
- **D7 — Destination commercial policy:** no SaaS subscription prerequisite for
  local messaging or self-managed enrollment (2026-10-24).
- **D8 — Supported OS versions/architectures and resource budgets:** macOS 14+
  on arm64 and x86_64, Windows 11 x86_64, and Linux glibc x86_64 and arm64, with
  the Windows proof first; resource budgets are set per platform by LC-S2-P
  (2026-10-24).
- **D9 — Self-managed disaster recovery witness (pending):** must supported self-managed recovery include an independent witness or content copy that survives whole-host loss, or is explicit continuity-unproven recovery acceptable? Default until answered: continuity-unproven recovery is surfaced as such and never certified (sync-contract SC-6.13–SC-6.14). Asked when it blocks M5.
