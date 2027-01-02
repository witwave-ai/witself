# Witself CLI Command Surface

Status: implemented [command family inventory](#command-family-status) plus
a target contract with implemented slices labeled below. Family markers do not
promote target subcommands or flags to shipped behavior.

Sealed-plane implementation amendment (accepted 2026-07-23): the current
client-custodied vertical implements `vault key init|status`, `vault key enroll
begin|approve|complete|list|status|cancel`, `vault key recovery
export|inspect|import`, `vault key rotate`, `vault key rotation status|cancel`,
local `password generate`,
`secret create|status|list|search|show|reveal|archive|restore|delete`,
and `totp show|code SECRET FIELD`. Secret and field selectors accept either the exact ID
or an unambiguous human-readable name. `secret create` consumes a strict JSON
document from `--file` or `--stdin`; it does not yet implement the convenience flags
shown in the target sections below, and it requires an explicit
`--idempotency-key KEY` so a lost-response retry can reuse its durable local
exact-request journal. The MCP create tool requires the equivalent
`idempotency_key`. `secret status` reports value-free retained capacity, and
`secret delete` is a guarded tombstone operation, not irreversible purge.
Secret update/rename/copy/grants,
group/operator ownership, TOTP enroll/delete convenience commands, references,
and runtime injection remain planned. Encryption, TOTP calculation, AVK
enrollment/recovery, and rotation are client-side under the separate AVK, as
defined by [ADR 0003](decisions/0003-client-custodied-agent-vault.md) and
[the implementation plan](client-custodied-agent-vault.md).

Every CLI operation that can access a local AVK requires the selected installed
local account binding to contain the account's immutable `AccountID`. The
authenticated self identity must match it before the local key path is read.
This remains required with explicit `--endpoint` and `--token-file`; those flags
select transport and authentication but do not replace the local account
binding. Installed MCP integrations also require `account_id`. An integration
created by an older version without it fails closed for agent-secret tools and
must be refreshed with `witself install <runtime>`.

The implemented password generator supports character-class controls,
`--exclude-ambiguous` (with `--no-ambiguous` as a compatibility alias), and
`--json`. Passphrase/word generation remains target behavior. Every command in
this implemented sealed-plane slice accepts `-h` or `--help` as a successful,
side-effect-free request.

Narrative-memory amendment (accepted 2026-07-14): direct capture, lifecycle,
supersede, evidence, delete, lexical/hybrid recall, migration-0032 vector, and
`memory curate` commands below are implemented. The `memory curate auto service`
surface is retained as explicit legacy/manual compatibility tooling; runtime
hooks do not invoke it.
Direct commands handle exact user/client-authored changes;
`memory curate` lets a client claim frozen inputs and submit one exact,
reversible plan. Any older native-only or backend-consolidation language is
superseded. See
[narrative-memory-and-curation.md](narrative-memory-and-curation.md). Exact
command spelling is frozen with the first public memory schema.

The implemented CLI command is `witself`. The backend binary stays
`witself-server`; the
`witself://` reference scheme, `WITSELF_` environment variables, and the
`witself.*` MCP tool names are unchanged. Every example below uses `witself`;
`ws` remains available as a permanent alias.

## Command Family Status

Reviewed against the CLI dispatch and merged source history on 2026-09-04.
`implemented` means the binary dispatches that top-level family; it does not
mean every proposed subcommand or flag in this design contract is shipped, or
that every deployment enables its backend feature. `target` means there is no
dispatch entry: all commands in that family below are roadmap only.

The implemented slices called out below and the current CLI help describe
shipped syntax. For example, `auth` currently implements only `login`, `mcp`
only `serve`, and `totp` only `show` and `code`; the other proposed verbs in
those families remain targets. The global flag, environment, output, and exit
code sections also retain target contracts unless explicitly identified as
implemented. Customer examples are in [Workflow Scripts](workflow-scripts.md).
The retained collaboration workflow is
[`scripts/run-collaboration-canary.sh`](../scripts/run-collaboration-canary.sh),
with the binding interface, nine legs, and value-free record contract in
[Retained canary](autonomous-realm-messaging.md#retained-canary).

Each command-family section repeats its marker as `Family status`; nested
command headings inherit that family status. An implemented family does not
mark its proposed verbs or flags implemented. The test checks those section
markers and requires a section for every dispatched customer family.

This marker table is checked by `TestCommandSurfaceDispatchMarkers` against
[the customer dispatch](../cmd/witself/main.go) and
[the admin dispatch](../cmd/witself-admin/main.go). It includes help/version
aliases and the internal `_managed-hooks` family so additions and removals
cannot silently escape the check. `_managed-hooks` is runtime integration
plumbing, not a customer workflow.

Under a command heading in an implemented family that is not marked target, tables headed `Flag` list shipped flags and tables headed `Target flag` list target flags. Every flag table in a target family or under a target heading is target. A command heading that ends with `(target; not implemented)` describes a verb the CLI does not dispatch. `TestCommandSurfaceDocumentedFlagsExist` checks these tables and headings against the built CLI.

<!-- BEGIN COMMAND FAMILY STATUS -->

| Binary | Family | Marker | Aliases |
|---|---|---|---|
| `witself` | `_managed-hooks` | implemented | — |
| `witself` | `account` | implemented | — |
| `witself` | `agent` | implemented | — |
| `witself` | `audit` | target | — |
| `witself` | `auth` | implemented | — |
| `witself` | `avatar` | implemented | — |
| `witself` | `billing` | implemented | — |
| `witself` | `bootstrap-instructions` | target | — |
| `witself` | `capabilities` | target | — |
| `witself` | `completion` | target | — |
| `witself` | `config` | target | — |
| `witself` | `dashboard` | implemented | — |
| `witself` | `digest` | target | — |
| `witself` | `email` | implemented | — |
| `witself` | `email-domain` | implemented | — |
| `witself` | `export` | implemented | — |
| `witself` | `fact` | implemented | — |
| `witself` | `federation` | target | — |
| `witself` | `gen-bootstrap-token` | implemented | — |
| `witself` | `group` | target | — |
| `witself` | `help` | implemented | `--help`, `-h` |
| `witself` | `import` | target | — |
| `witself` | `ingest` | target | — |
| `witself` | `install` | implemented | — |
| `witself` | `integrations` | implemented | — |
| `witself` | `integration` | implemented | — |
| `witself` | `legal` | implemented | — |
| `witself` | `local` | implemented | — |
| `witself` | `mcp` | implemented | — |
| `witself` | `memory` | implemented | — |
| `witself` | `message` | implemented | — |
| `witself` | `operator` | implemented | — |
| `witself` | `password` | implemented | — |
| `witself` | `plan` | implemented | — |
| `witself` | `policy` | target | — |
| `witself` | `realm` | implemented | — |
| `witself` | `reference` | target | — |
| `witself` | `remember` | target | — |
| `witself` | `run` | target | — |
| `witself` | `secret` | implemented | — |
| `witself` | `self` | implemented | — |
| `witself` | `session` | target | — |
| `witself` | `setup` | target | — |
| `witself` | `support` | target | — |
| `witself` | `token` | implemented | — |
| `witself` | `totp` | implemented | — |
| `witself` | `transcript` | implemented | — |
| `witself` | `tui` | implemented | — |
| `witself` | `uninstall` | implemented | — |
| `witself` | `update` | implemented | — |
| `witself` | `usage` | implemented | — |
| `witself` | `vault` | implemented | — |
| `witself` | `version` | implemented | `--version`, `-v` |
| `witself` | `whoami` | target | — |
| `witself-admin` | `account` | implemented | — |
| `witself-admin` | `admin` | implemented | — |
| `witself-admin` | `backup-evidence` | implemented | — |
| `witself-admin` | `cells` | implemented | — |
| `witself-admin` | `dashboard` | implemented | `tui` |
| `witself-admin` | `email-alias` | implemented | — |
| `witself-admin` | `email-domain` | implemented | — |
| `witself-admin` | `events` | implemented | — |
| `witself-admin` | `help` | implemented | `--help`, `-h` |
| `witself-admin` | `invite` | implemented | — |
| `witself-admin` | `placement` | implemented | — |
| `witself-admin` | `settings` | implemented | — |
| `witself-admin` | `ticket` | implemented | — |
| `witself-admin` | `version` | implemented | `--version`, `-v` |
| `witself-admin` | `whoami` | implemented | — |

<!-- END COMMAND FAMILY STATUS -->

## Design Goals

- The CLI must be pleasant for humans and deterministic for agents.
- Managed-service account administration should be CLI-native, not a thin
  wrapper around a browser dashboard.
- Humans and AI assistants should be able to use the same command surface,
  subject to the same authentication, authorization, audit, and redaction rules.
- Every command that returns data should support `--json`.
- Identity recall has a deterministic PostgreSQL lexical/structured baseline.
  Optional implemented client-supplied vectors may extend ranking, while `memory
  show` and `fact get` stay exact.
- Witself spans two planes: the open plane (memories + facts) is plainly
  readable identity data; the sealed plane (secrets + TOTP) is reveal-gated,
  envelope-encrypted credential material. Secret-revealing actions
  (`secret reveal`, `totp code`) are explicit, audited, and never satisfied by
  ordinary list/show output. Sealed-plane values are never embedded, recalled,
  placed in the self-digest, or included in plaintext export; the sealed plane
  is described in [secret-model.md](secret-model.md), [totp-2fa.md](totp-2fa.md),
  [encryption-model.md](encryption-model.md), and
  [key-hierarchy.md](key-hierarchy.md).
- Operators should be able to scan and manage all agent-owned and group-owned
  secrets in a realm from the same CLI, without revealing sensitive values.
- Secret values should be accepted from files or stdin whenever possible, not
  only from flags. The canonical secret primitive is named fields, each marked
  sensitive or non-sensitive; only secret `name` and `description` are required.
- Secret references and runtime injection (`witself run`) should provide an
  alternative to printing sealed-plane values directly to stdout.
- Cross-agent access is default-deny and policy-driven; integrity-impacting
  actions (`memory forget`/`restore`/`delete`, cross-agent `curate`/`forget`,
  `fact delete`, `--primary` promotion) are explicit and auditable.
- Operators should be able to scan and manage all agent-owned and group-owned
  memories and facts in a realm from the same CLI, without switching to a
  separate admin console.
- Commands should target the managed service by default, support self-hosted
  backend endpoints through the same API contract, and allow a local
  mock/development backend for tests, demos, and early implementation.
- Memory content, fact values, and message bodies should be accepted from files
  or stdin whenever possible, not only from flags.
- First-class structured whole-account customer export is a headline feature,
  not a forbidden one. A separate evacuation archive round-trips only through
  the operator-side account-move routes; there is no customer import command.
- The same core service should eventually power the CLI and MCP server.

## Global Flags

No flag is global today. Each command registers its own flags. Many commands share the flags below, but a command accepts one only when it registers it.

<!-- BEGIN COMMON FLAGS -->

| Flag | Description |
|---|---|
| `--account NAME` | Local account name; default `WITSELF_ACCOUNT` or `default`. |
| `--endpoint URL` | Server or control-plane endpoint for this command. |
| `--token-file PATH` | File holding the operator or agent token for this command. |
| `--realm NAME` | Local realm name; default `WITSELF_REALM` or `default`. |
| `--agent NAME` | Local agent name; default `WITSELF_AGENT`. |
| `--json` | Print JSON instead of columns. |

<!-- END COMMON FLAGS -->

These global flags are target behavior and are not implemented:

| Target flag | Description |
|---|---|
| `--quiet` | Suppress non-essential human output. |
| `--config PATH` | Use a specific config file. |
| `--profile NAME` | Use a named local or managed-service profile. |
| `--store-file PATH` | Use a specific local development store file in local mock/development mode. |
| `--no-input` | Fail instead of prompting. Required for fully unattended runs. |

## Environment Variables

| Variable | Description |
|---|---|
| `WITSELF_TOKEN` | Managed-service or agent token. Convenient, but least safe. |
| `WITSELF_TOKEN_FILE` | File containing a managed-service or agent token. Preferred for unattended runs. |
| `WITSELF_ENDPOINT` | Default specific remote API endpoint for managed, staging, private, localhost, or self-hosted use. |
| `WITSELF_PROFILE` | Default profile name. |
| `WITSELF_CONFIG` | Default config path. |
| `WITSELF_REALM` | Default realm name or ID. |
| `WITSELF_AGENT` | Default local agent name. |
| `WITSELF_STORE_FILE` | Default local development store file path. |

Token file conventions:

- Production: set `WITSELF_TOKEN_FILE` to an explicit secret mount, such as
  `/run/secrets/witself-agent-token`.
- Managed local-agent fallback:
  `~/.witself/tokens/accounts/<account>/realms/<realm>/agents/<agent>.token`
  (`WITSELF_HOME` replaces `~/.witself` when set).
- Token files created by Witself should be owner-readable and owner-writable
  only on platforms that support POSIX-style permissions, such as mode `0600`.
- Directories created by Witself for token files should be owner-only on
  platforms that support POSIX-style permissions, such as mode `0700`.

Agent tokens are bound server-side to a realm and a named agent. Agent identity
comes from the token, never from a caller-supplied agent name. For managed local
commands, `--account`, `--realm`, and `--agent` select the credential file; the
server derives the identity from that credential and the CLI rejects any
mismatch. This is load-bearing for cross-agent access and inter-agent messaging:
the actor and message sender are derived server-side from the token.

V0 token files contain plain token text. Token metadata is available through
token commands, not embedded in the token file.

Ephemeral agents, such as Kubernetes pods, should normally start with only
`WITSELF_TOKEN_FILE` mapped to a mounted secret in managed-service mode. The
token identifies the durable named agent; restarting the pod does not create a
new Witself agent.

The CLI selects a local account from `--account`, then `WITSELF_ACCOUNT`, then
`default`. Normally a local route supplies the endpoint, or the hosted directory
locates the account. The selected account supplies its operator credential or
the selected realm and agent supply their agent credential.

A file under `WITSELF_HOME/tokens/accounts/` belongs to its saved account.
A symbolic link or file descriptor that resolves to a saved file keeps that
file's owner. Commands that accept a saved file also accept a link to it
under the same rules. A token piped through `/dev/stdin` or `/dev/fd/N`
counts as your own independent file.

When you use a saved file, its owner takes the place of `default` if you haven't
selected an account. Any explicit account must match the owner and any explicit address
must match its route or hosted directory address. Trailing slashes do not
change the address. Other spellings, including a different host name,
count as different addresses. To use another server with a routed account,
supply both `--endpoint` and an independent `--token-file`.

The raw ID forms of `realm email-alias`, `email-domain` and `account close`
refuse saved files before reading them. For a hosted account, replace the
ID and `--token-file` with `--account NAME`. These commands cannot use a
local route. `account adopt` also refuses a saved file and tells you the
existing name. Run `witself account status --account NAME` to check it.

Operator commands, including `token create`, ignore `WITSELF_ENDPOINT`,
`WITSELF_TOKEN_FILE` and `WITSELF_TOKEN` for both hosted and routed accounts.
Direct agent commands use the connection flags. Domain commands also read
`WITSELF_ENDPOINT` and `WITSELF_TOKEN_FILE` when the corresponding flags are
absent, and `WITSELF_TOKEN` if no file was selected. Supply an endpoint with
a separate credential on a routed account. A refusal identifies the
environment settings that contributed to the selection.

When no state directory can be determined, direct commands can still use
an independent file and endpoint. Give both flags or set both
`WITSELF_ENDPOINT` and `WITSELF_TOKEN_FILE`.

The stable JSON response contract for `--json` output is tracked in
[json-contracts.md](json-contracts.md).

## Human Output Rules

By default, human output should be readable and cautious:

- `memory list` and `memory recall` summarize matches with metadata and a
  content preview; `sensitive` memory content is redacted in list/recall output
  by default.
- `memory read` returns one memory's content for an authorized read; there is no
  reveal ceremony. The "no reveal ceremony / plainly readable" posture applies to
  the open plane (memories and facts) only; sealed-plane secrets are reveal-gated.
- `fact list` returns fact names and values; `sensitive` fact values are
  redacted in list/scan output by default.
- `fact get NAME` returns the one deterministic value for an authorized read.
- `secret list`, `secret scan`, and `secret show` never reveal sensitive field
  values; `secret show` may display non-sensitive fields such as `url` or
  `username`. Sealed-plane values are only returned by the explicit, audited
  `secret reveal NAME FIELD` and `totp code` commands (the reveal ceremony).
  Unlike a `sensitive` fact, which is merely redacted in summaries and readable
  on a direct authorized `fact get`, a secret field is never readable without a
  reveal.
- `whoami` and profile views surface `primary` facts first as identity anchors.
- Mutating commands summarize what changed according to their implemented JSON
  contract. Direct memory writes return the resource plus value-free
  idempotency, concurrency, supersession, lifecycle, or deletion receipts where
  applicable. There is no universal `echo` field and no backend-authored
  semantic duplicate/merge result.
- Destructive or integrity-impacting commands require confirmation unless
  `--yes` is provided, and cross-agent or operator mutations require `--reason`.

## Service Administration Rules

Account, realm, billing, payment, usage, and support commands are first-class
CLI workflows. A browser may appear only for external provider requirements such
as payment authorization, hosted checkout, identity verification, or other
regulated approval flows.

Rules:

- Every service-administration command should support `--json`.
- Commands whose availability may differ by backend should check
  `witself capabilities` or the backend capabilities API and fail with
  `unsupported_operation` when unsupported.
- Commands that create external sessions should return a stable session ID,
  status, URL when applicable, and the next command to check or resume the flow.
- Risky service mutations should support `--dry-run` where practical. Dry runs
  should validate inputs, permissions, conflicts, quotas, and provider
  prerequisites, then return planned changes without writing state, generating
  tokens, creating provider sessions, charging payment methods, sending
  messages, or sending support/customer notifications.
- Destructive, billing-impacting, or support-sensitive actions should require
  `--yes` for unattended execution.
- Sensitive operator actions and cross-agent mutations should accept `--reason`
  and produce an audit event when audit is available.
- AI-assisted account management must use the same commands and credentials as
  human operators; it should not require a separate AI-only backend.

### Operator cell registry repair (implemented)

The implemented `witself-admin cells` surface inspects and repairs existing
control-plane registrations. The complete operator command reference is
[witself-admin.md](witself-admin.md).

```sh
witself-admin cells list                                      # implemented
witself-admin cells show CELL                                 # implemented
witself-admin cells register CELL --cell-endpoint HTTPS_URL    # implemented
witself-admin cells drain CELL                                # implemented
witself-admin cells undrain CELL                              # implemented
witself-admin cells deregister CELL --yes --yes-cell CELL      # implemented
```

`list` uses the admin-token view at `GET /v1/admin/cells`. The other verbs use
the fleet token (`--fleet-token`, its `--token` alias, `--token-file`,
`WITSELF_FLEET_TOKEN`, or managed `fleet.token`), and support `--endpoint` and
`--json`. `show` finds the exact registration in `GET /v1/cells`; `register`
upserts through `POST /v1/cells`. `drain` and `undrain` send only
`accepting=false` or `accepting=true` through `PATCH /v1/cells/{name}`. The
coordinator changes its authoritative accepting field without replaying
registry metadata. Draining stops new placements and retains existing
accounts. Backup validation targets cannot be undrained. Older control planes
that lack PATCH are refused without an upsert fallback. Repair endpoints
must be HTTP or HTTPS origins without a base path, credentials, query, or
fragment, whether supplied by flag or environment.

`register` defaults to `accepting=false`, keeping the entry drained until an
explicit `--accepting=true` registration or `undrain`.

`deregister` requires `--yes` plus an exact typed cell name at the terminal or
`--yes-cell CELL` for unattended use. It sends only safe
`DELETE /v1/cells/{name}`. The control plane refuses deletion until the cell
is drained and has no remaining account directory entries; the CLI preserves
the refusal text. These repair verbs expose neither `--force` nor a purge path.

### Operator control-plane settings (implemented)

The implemented `witself-admin settings` surface provides scriptable
placement-runner, pending-account reaper, and default placement-strategy
configuration. See [the settings reference](witself-admin.md#settings) for
the complete verb-to-route table and output contracts.

```sh
witself-admin settings show --json
witself-admin settings placement-runner show
witself-admin settings placement-runner enable --yes
witself-admin settings placement-runner disable --yes
witself-admin settings placement-runner set --restore-batch 4 --yes
witself-admin settings placement-runner run --yes --json
witself-admin settings reaper show
witself-admin settings reaper enable --ttl-minutes 60 --yes
witself-admin settings reaper disable --yes
witself-admin settings placement show
witself-admin settings placement set --strategy weighted --yes
witself-admin settings placement set --strategy pinned --pinned-cell CELL --yes
```

All verbs use the fleet token (`--fleet-token`, its `--token` alias,
`--token-file`, `WITSELF_FLEET_TOKEN`, or managed `fleet.token`) and support
`--endpoint` and `--json`. `show` reads all three configurations; individual
`show` verbs GET `/v1/placement-runner`, `/v1/reaper`, or `/v1/placement`.
Configuration writes POST to the matching route and require `--yes` before
any request. JSON wraps the authoritative configuration in `placement_runner`,
`reaper`, or `placement`, alongside `schema_version: "witself.v0"`.

Runner `set` sends only explicitly supplied `--restore-archives`,
`--restore-batch`, `--restore-any-region`, `--rebalance`, and
`--rebalance-batch` flags; `enable` and `disable` change only `enabled`.
Runner `run` POSTs `/v1/placement:run` with the same optional overrides and a
ten-minute timeout. It performs a manual pass even when the scheduled runner
is disabled, without saving its overrides, and exits `1` after printing the
complete result if a restore or rebalance step failed or any account in
`restored` or `rebalanced` has `ok: false`, even in an HTTP-success response.
Remaining work after a successful bounded batch is not an error. Enabling or
running it may move live or archived accounts.

Reaper enablement requires finite `--ttl-minutes` of at least `1`, accepts
fractional minutes such as `1.5`, and prints a stderr reminder that cells must
serve `:reap` first. Reads and output preserve fractional values. The reaper
closes accounts that never activated within that window, which
[begins with the first verification email](witself-admin.md#settings). Placement strategy is `weighted` or
`pinned`; pinned placement requires a valid `--pinned-cell` name. Invalid
arguments and missing `--yes` fail before any request. These verbs expose no
`--force` or direct restore, rebalance, purge, or evacuation commands.

### Operator-only signup invite administration

The implemented `witself-admin invite` surface manages signup invite codes
directly through the control plane; it does not contact individual cells.
Invite codes grant signup access and appear in list and show output so an
operator can distribute and audit them. Treat that output as semi-sensitive
even though invite codes are not secrets-plane values.

```sh
witself-admin invite list
witself-admin invite show CODE
witself-admin invite create \
  [--code CODE] [--max-uses N] \
  [--not-before TIMESTAMP] [--expires TIMESTAMP] \
  [--cell CELL] [--region REGION] [--note TEXT]
witself-admin invite disable CODE
witself-admin invite enable CODE
witself-admin invite delete CODE
```

`create` generates a code when `--code` is omitted and upserts the named code
when it is supplied. `--max-uses` sets a positive total-use cap;
`--not-before` and `--expires` bound the acceptance window; `--cell` pins
placement to one cell; `--region` constrains placement to a region; and
`--note` records operator context. Upserts retain the invite's original
creation time and live use count.

The default `list` table shows `code`, `enabled`, `uses/max`, `window`,
`cell/region`, and `note`. `show` includes the live use count and the current
enabled, exhausted, expired, and not-yet-valid verdict state. `enable` and
`disable` change the admission state without resetting usage. `delete` is
idempotent and hard-removes only the invite entry; its historical use records
remain available as audit history.

Every invite command accepts `--endpoint` and the established fleet-credential
selection (`--fleet-token`, `WITSELF_FLEET_TOKEN`, or the managed fleet-token
file). Read and mutation results also support `--json`. Error messages do not
echo the requested invite code.

### Operator-only throughput overrides

`witself-admin account limit-override` is the implemented generic operator
surface for account-specific message throughput and agent-email safety
breakers. It does not change the account's plan, price, subscription, or invoice
history. The accepted message rate dimensions are:

- `message_sent_per_agent_minute`
- `message_delivered_per_realm_minute`
- `message_delivered_per_recipient_minute`

The accepted inbound-agent-email dimensions are:

- `agent_email_received_per_sender_minute`
- `agent_email_received_per_recipient_minute`
- `agent_email_received_per_realm_minute`
- `agent_email_received_bytes_per_sender_minute`
- `agent_email_received_bytes_per_recipient_minute`
- `agent_email_received_bytes_per_realm_minute`

The accepted outbound-agent-email dimensions are:

- `agent_email_sent_per_agent_minute`
- `agent_email_sent_per_realm_minute`

```sh
witself-admin account limit-override get \
  --account ACCOUNT_ID --dimension DIMENSION --json
witself-admin account limit-override set \
  --account ACCOUNT_ID --dimension DIMENSION --max N --reason "..."
witself-admin account limit-override set \
  --account ACCOUNT_ID --dimension DIMENSION --unlimited --reason "..."
witself-admin account limit-override clear \
  --account ACCOUNT_ID --dimension DIMENSION --reason "..."
```

`set --max` replaces the inherited plan value, `clear` restores inheritance,
and `set --unlimited` explicitly removes the plan cap from the resolved cell
snapshot. Unlimited does not bypass the independent platform ceiling. These are
shared rolling budgets enforced in PostgreSQL across API pods; they are not
wall-clock counters. The current catalog omits all eight resolved agent-email
keys, so their inherited value is the platform breaker and an administrator can
only lower it. Inbound also has non-optional account-wide GCRA refill rates of
5,000 messages and 1 GiB raw MIME per minute across all realms, with
100-message and 64-MiB burst tolerances. Outbound refills at 30 sends per agent,
300 per realm, and 1,000 per account each minute. Its long-horizon lanes refill
at 10,000 per account and 100 per normalized recipient each day, with 1,000/10
burst tolerances and rolling-day upper bounds of 11,000/110. The recipient
bucket stores only an account-domain-separated SHA-256 identifier.
Inbound attempts are non-billable safety traffic and never create an
`email_received` usage charge. Successful provider acceptance creates one
idempotent, non-billable `email_sent` usage observation; invoice and overage
conversion remain disabled. Every set/clear requires an audit reason and
advances the normal desired/applied account-policy snapshot fence.

### Operator-only agent-email account policy

Receive, send, and retention are independent effective account policies. These
commands do not change the plan, price, subscription, or invoice history:

```sh
witself-admin account email-receive get --account ACCOUNT_ID
witself-admin account email-receive set --account ACCOUNT_ID --enabled --reason "..."
witself-admin account email-receive set --account ACCOUNT_ID --disabled --reason "..."
witself-admin account email-receive clear --account ACCOUNT_ID --reason "..."

witself-admin account email-send get --account ACCOUNT_ID
witself-admin account email-send set --account ACCOUNT_ID --enabled --reason "..."
witself-admin account email-send set --account ACCOUNT_ID --disabled --reason "..."
witself-admin account email-send clear --account ACCOUNT_ID --reason "..."

witself-admin account email-retention get --account ACCOUNT_ID
witself-admin account email-retention set --account ACCOUNT_ID --days 365 --reason "..."
witself-admin account email-retention set --account ACCOUNT_ID --indefinite --reason "..."
witself-admin account email-retention clear --account ACCOUNT_ID --reason "..."
```

The installed client surface does not change across these mutations. A
disabled direction fails at the cell with `feature_not_enabled`; enabling it
later requires no client, hook, instruction, or MCP reinstall.

### Realm email alias administration

The implemented customer surface submits and lists requests for an additive,
memorable realm label. It never replaces the permanent realm-ID-body address:

```sh
witself realm email-alias request \
  --realm realm_aaaaaaaaaaaaaaaa --alias acme
witself realm email-alias list \
  --realm realm_aaaaaaaaaaaaaaaa --json
witself realm email-alias list \
  --realm realm_aaaaaaaaaaaaaaaa --cursor OPAQUE_NEXT_CURSOR --json
```

Only a Witself platform administrator can approve a request, mutate an active
assignment, manage the global reserved-name registry, or read its value-free
audit trail:

```sh
witself-admin email-alias requests list --status pending_review
witself-admin email-alias requests list \
  --status pending_review --cursor OPAQUE_NEXT_CURSOR --json
witself-admin email-alias requests approve \
  --request earq_aaaaaaaaaaaaaaaa --reason "namespace review passed"
witself-admin email-alias requests reject \
  --request earq_aaaaaaaaaaaaaaaa --reason "reserved or confusable"

witself-admin email-alias assignments list --account ACCOUNT_ID
witself-admin email-alias assignments list \
  --account ACCOUNT_ID --cursor OPAQUE_NEXT_CURSOR --json
witself-admin email-alias assignments suspend \
  --alias acme --reason "safety hold"
witself-admin email-alias assignments reactivate \
  --alias acme --reason "hold cleared"
witself-admin email-alias assignments retire \
  --alias acme --reason "customer retired alias"
witself-admin email-alias assignments abort-provisioning \
  --alias witself --reason "terminally abandon stuck provisioning"
witself-admin email-alias assignments assign-internal \
  --account ACCOUNT_ID --realm realm_aaaaaaaaaaaaaaaa --alias witself \
  --reason "platform-owned route"

witself-admin email-alias reserved list
witself-admin email-alias reserved list \
  --category infrastructure --enabled true \
  --cursor OPAQUE_NEXT_CURSOR --json
witself-admin email-alias reserved add \
  --name status --category operational_role \
  --internal-assignable true --reason "protect service role"
witself-admin email-alias reserved update \
  --name status --internal-assignable false --reason "customer-blocked only"
witself-admin email-alias reserved retire \
  --name status --reason "reservation retired"
witself-admin email-alias audit \
  --action alias.approved --limit 100 \
  --cursor OPAQUE_NEXT_CURSOR --json
```

Every administrator mutation requires `--reason`; a retry-safe idempotency key
is generated when omitted and may be supplied explicitly. Reserved entries are
customer-blocking by default. `--internal-assignable true` additionally allows
the privileged internal-assignment path; it never makes the name available to
customers. Alias-activating operations fail closed until the managed email edge
is explicitly enabled after full-coverage SMTP routing is verified.
`assignments abort-provisioning` is the retry-safe terminal recovery path for
either customer approval or internal assignment provisioning. It
terminally retires a stuck hidden provisioning intent; it cannot retire an
ordinary active customer or internal assignment and remains available while
activation is off.

Every alias list command reads exactly one bounded control-plane page; it does
not silently scan the global registry. JSON output preserves `truncated` and a
non-empty `next_cursor`. Text output prints `next cursor: ...` to stderr. Pass
that opaque value back with the same filters through `--cursor` until no next
cursor is returned. Request, assignment, reserved-name, and audit filters are
applied inside each bounded storage page, so a filtered page can contain zero
matches and still have a next cursor. For audit, `--limit` is the number of
underlying newest-first rows scanned on that page (1–500), not a promise that
an action-filtered page contains that many events.

## Exit Codes

| Code | Meaning |
|---|---|
| `0` | Success. |
| `1` | Internal error. |
| `2` | Usage error. |
| `3` | Access denied by policy or permissions. |
| `4` | Authentication or unlock failure. |
| `5` | Memory, fact, secret, TOTP enrollment, policy, group, message, agent, profile, or realm not found. |
| `6` | Conflict, such as already exists or stale version. |
| `7` | Backend unavailable, network failure, rate limit, or hard usage cap. Distinguish retryable cases (`backend_unavailable`, `rate_limited`) from the non-retryable hard cap (`limit_exceeded`) via `error.code`/`retryable` in `--json`. |
| `8` | Store integrity or corruption failure. |
| `9` | Unsupported operation for the current backend. |

## Command Tree

This is the broader target tree, not an installed-command reference. Use the
[family markers](#command-family-status), implemented slices, and current CLI
help to distinguish shipped commands from proposed extensions.

```text
witself
  version
  capabilities  # target; not implemented
  whoami  # target; not implemented
  auth login|logout|status|whoami
  setup  # target; not implemented
  account create|show|update|members|invite|remove|set-role|close
  operator list|create|delete
  realm create|list|show|use|rename|delete|members|init|status
  realm export|import                     # target; not implemented
  billing show|invoices|payments|portal|setup
  support create|list|show|comment|close  # target; not implemented
  remember  # target; not implemented
  self show|card
  usage
  session start|end  # target; not implemented
  memory status|capture|show|list|recall|history|adjust|supersede|forget|restore|reactivate|delete|evidence
  digest emit  # target; not implemented
  ingest  # target; not implemented
  bootstrap-instructions  # target; not implemented
  fact status|set|get|list|delete
  password generate
  secret create|status|show|list|scan|reveal|update|rename|copy|archive|restore|delete|grant|revoke
  run  # target; not implemented
  totp enroll|code|show|delete
  policy create|list|show|delete|test  # target; not implemented
  group create|list|show|add-member|remove-member|delete  # target; not implemented
  integrations
  install RUNTIME[,RUNTIME...]|all
  uninstall RUNTIME[,RUNTIME...]|all
  transcript create|append|list|show|tail|redact|flush|fence|status
  message send|reply|list|listen|read|ack|claim|renew|release|complete
  email address|list|listen|read|code-candidates|code-consumed|ack|claim|renew|release|complete|operator
  federation peers|card  # target; not implemented
  reference parse|resolve  # target; not implemented
  agent create|list|peers|show|rename|copy|disable|enable|delete
  token create|list|revoke|rotate
  audit list|show  # target; not implemented
  export
  mcp serve|tools
  dashboard serve|status|stop
  tui [--agent NAME] [--demo]
  config get|set|list|unset  # target; not implemented
  completion  # target; not implemented
```

## `witself operator`

**Family status: implemented.**

The current self-hosted implementation includes the first operator lifecycle
commands:

```sh
witself operator list --endpoint URL --token-file OPERATOR_TOKEN
witself operator create --endpoint URL --token-file OPERATOR_TOKEN --name "Deploy bot" --token-name "Deploy token" --out ./deploy.token
witself operator delete --endpoint URL --token-file OPERATOR_TOKEN --yes OPERATOR_ID
```

`witself operator create` creates a new operator principal and returns that
operator's first token once. `witself token create --operator` is different: it mints
another token for the already authenticated operator record. `--out` of
`operator create` follows the rules of [`witself auth login`](#witself-auth-login):
an existing file is written in place, and a path that is inside saved accounts
or is found not to be writable is refused before the request. The problems that
show only when the token is written are the same too.

An operator can also mint a short-lived, server-enforced curator credential for
an existing agent. Both an audit name and an expiry are required; 24 hours is
the maximum. Curator tokens default to stdout unless `--out` is explicit, so an
ephemeral credential never overwrites the agent's managed full-token file.

```sh
witself token create --agent agent_... --profile curator-preview \
  --name "nightly memory preview" --ttl 30m --out ./curator.token

# Adds exact-plan apply, but still grants no ordinary memory/fact/message,
# request/cancel/rollback, sensitive-input, or permanent-delete authority.
witself token create --agent agent_... --profile curator-apply \
  --name "approved memory curator" --ttl 30m --out ./curator-apply.token
```

Omitting `--profile` preserves the existing durable `full` agent-token
behavior. `curator-preview` may inspect, claim, page, renew, plan, abandon, and
read status; `curator-apply` adds apply only. These restrictions are enforced
by the HTTP authorization boundary and token row, not only by the CLI or MCP
tool list.

Destructive commands are explicit and guarded:

```sh
witself realm delete --endpoint URL --token-file OPERATOR_TOKEN --yes REALM_ID
witself agent delete --endpoint URL --token-file OPERATOR_TOKEN --realm REALM_ID --yes AGENT_ID
witself token revoke --endpoint URL --token-file OPERATOR_TOKEN --token TOKEN_ID --yes
```

The create/delete/revoke policy for currently implemented resources is tracked
in [resource-lifecycle.md](resource-lifecycle.md).

## `witself help`

**Family status: implemented.**

Print the top-level command help. `--help` and `-h` are aliases.

## `witself gen-bootstrap-token`

**Family status: implemented.**

Generate an operator bootstrap token locally for a server's initial setup.

## `witself legal`

**Family status: implemented.**

List published legal documents and versions, or read one selected document.

## `witself version`

**Family status: implemented.**

Print the CLI version and build metadata. `witself --version` and `witself -v`
print the same line. The output is one human-readable line; there is no JSON
form.

```sh
witself version
```

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--short` | Print only the version string in human mode. |

## `witself update`

**Family status: implemented.**

Update the program to the newest release. It needs no account.

```sh
witself update
witself update --check
```

| Flag | Description |
|---|---|
| `--check` | Only say whether a newer version exists. Nothing is changed. |

The command changes only a copy that `install.sh` or `install.ps1` installed,
in the directory where that copy is. It runs the same installer, which is built
into the program: the release checksum and the new program are checked before
anything is replaced, and the previous version comes back if the new one does
not run. The directory may need administrator rights on macOS and Linux; then
`sudo` asks, as at the installation. No second copy is installed elsewhere.

Another program manager keeps its own files. When a copy from Homebrew is out of
date, the command prints `brew upgrade witself`; for any other copy it says to
update it the way it was installed. In both cases it changes nothing and ends
with code 1. A development build has no update.

A program that is running keeps its version until its next start. Windows
cannot delete the file of a running program, so that file stays beside the new
one, usually as `.witself.replaced.*`, which a later update or installation
removes. If it could not be renamed either, the command names the file to delete.
`witself-admin` and `witself-infra` are separate programs; this command does not
update them.

The command never changes a local cell. A cell runs its own programs, which are
installed under its root, and keeps its release. On Linux, after it has updated
the program, the command names each cell that is registered for your login. It
does not see a cell that is not registered, that belongs to another login, or
that was registered with another `XDG_CONFIG_HOME`. Homebrew and other program
managers do not look for cells. A newer program can still check, start, register,
repair and remove an older cell.

The command ends with code 0 when the program was updated, when it is up to
date, and after a finished `--check`.

## `witself capabilities`

**Family status: target; not implemented.**

Show the active backend kind, version, supported features, unavailable features,
limits, and endpoint context.

This command is the CLI view of the backend capability contract. It lets a
human, script, or AI assistant determine whether the current endpoint supports
managed billing, payment flows, roadmap crypto payments, support tickets, audit, direct
memory/recall/delete support, curation automation, or local-development-only
behavior before running a command.

```sh
witself capabilities
witself capabilities --endpoint https://witself.internal.example.com
witself capabilities --feature messaging --include-reasons
witself capabilities --feature memory_supersede --include-reasons
witself capabilities --feature scheduled_curation --include-reasons
```

Flags:

| Flag | Description |
|---|---|
| `--feature FEATURE` | Show one feature flag. Repeatable. |
| `--include-reasons` | Include unsupported/degraded feature reasons. |
| `--include-limits` | Include plan, rate, or backend limits when visible. |
| `--check` | Exit non-zero if any requested feature is unsupported. |

Self-hosted or local backends may report billing, hosted payment flows, crypto
payment flows, Witself support tickets, or managed-only features as unsupported.
The current server reports `memory_recall`, `memory_supersede`, and
`memory_permanent_delete` as supported. It also reports
`opportunistic_curation` as supported, while `automatic_capture` and
`scheduled_curation` remain explicitly `not_implemented`. `semantic_recall`
and `client_vector_recall` are supported when the migration-0032 vector surface
is wired; lexical recall does not need a provider. The server reports
`transcript_redaction` when the redaction route is wired. Commands should
use the same capability data when returning `unsupported_operation`. These are
backend capabilities: PostgreSQL can store due curation work, but the server,
MCP, and runtime hooks cannot launch or schedule inference. Foreground checkpoint
handling and the explicit legacy/manual `memory curate auto` client process do
not change those server capability flags.

## `witself whoami`

**Family status: target; not implemented.**

Show the current realm, profile, and principal, with `primary` facts surfaced
first as identity anchors. This is the top-level convenience alias for
`auth whoami`.

Flags:

| Flag | Description |
|---|---|
| `--show-permissions` | Include effective scopes/permissions. |
| `--show-facts` | Include the agent's `primary` facts. Default: true for agent tokens. |

## `witself auth`

**Family status: implemented.**

Manage authentication to a managed-service or self-hosted endpoint.

### `witself auth login`

Authenticate a human or configure an unattended token.

```sh
witself auth login
witself auth login --device-code
witself auth login --no-browser
witself auth login --token-file /run/secrets/witself-token
witself auth login --token-file ~/.config/witself/tokens/browser-agent.token
witself auth login --endpoint https://api.witself.com
witself auth login --endpoint https://witself.internal.example.com --bootstrap-token-file ./bootstrap.token
```

Flags:

| Flag | Description |
|---|---|
| `--endpoint URL` | Specific remote managed, staging, private, localhost, or self-hosted API endpoint. |
| `--bootstrap-token-file PATH` | Use a one-time self-hosted first-operator bootstrap file outside saved account storage. Login refuses a saved account file before reading it. Login stops at a redirect and reports its status and, when available, the target scheme and host. Check that address independently before retrying with `--endpoint`. |
| `--out FILE` | Write the operator token to this file instead of stdout. An existing file is written in place and keeps its mode and owner; a new one gets mode `0600` or, on Windows, its access rights from its folder. A path that is inside saved accounts or is found not to be writable is refused before the request. Some problems show only when the token is written, for example a link to a missing file that cannot be created or, on Windows, a folder that does not allow new files. If the write fails after the request, login prints the token once on stdout and exits 1. If the file holds the token but the disk has not confirmed it, login says so, does not print the token, and exits 1. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--browser` | Use the browser login flow. Default when available for managed endpoints. |
| `--device-code` | Use a device-code flow for headless environments. |
| `--no-browser` | Do not open a browser; print the verification URL or next command. |
| `--token VALUE` | Token value. Least safe; useful for tests. |
| `--token-file PATH` | Read token from a file. |
| `--local` | Configure a local-only profile. |
| `--profile NAME` | Save credentials under a named profile. |

Managed human login should be CLI-initiated but provider-hosted. The CLI should
not collect raw account passwords. When no credential store is available, stored
operator auth should use an owner-only local auth file where supported. The
operator auth model is tracked in [operator-auth.md](operator-auth.md).

### `witself auth logout` (target; not implemented)

Remove local authentication material for a profile.

Flags:

| Flag | Description |
|---|---|
| `--all` | Remove authentication material for all profiles. |
| `--yes` | Skip confirmation. |

### `witself auth status` (target; not implemented)

Show whether the current profile is authenticated or locally usable.

Flags:

| Flag | Description |
|---|---|
| `--show-source` | Show whether auth came from env, token file, config, or prompt. |

### `witself auth whoami` (target; not implemented)

Show the current realm, profile, and principal.

Flags:

| Flag | Description |
|---|---|
| `--show-permissions` | Include effective permissions. |
| `--show-facts` | Include the agent's `primary` facts. |

## `witself setup`

**Family status: target; not implemented.**

Create or connect everything needed for agents to start using Witself managed
service or a self-hosted Witself backend. This is the end-to-end bootstrap path
for a fresh operator.

Setup target defaults:

- `witself setup` with no target flag uses managed Witself Cloud.
- `witself setup --managed` is an explicit form of the managed-cloud default.
- `witself setup --endpoint URL` targets a specific remote backend, usually a
  self-hosted deployment, staging endpoint, or private managed endpoint.
- `witself setup --local` targets local mock/development mode only.

The command should discover remote backend kind and capabilities through
`/v1/capabilities` before creating account, realm, agent, token, billing, or
support resources.

`witself setup` should be safe for humans and deterministic for automation. In
interactive mode it can prompt for missing values. With `--no-input`, all
required choices must be supplied through flags.

Setup should be idempotent by default for account, realm, and agent resources.
When names match visible resources, setup should select and report those
resources instead of creating duplicates.

Token handling is deliberately stricter. If no usable token exists for a
requested agent/token destination, setup may create and write the first token.
If an existing token file or active token is detected, setup must not silently
reuse or rotate it. The caller must choose `--reuse-existing-token` or
`--rotate-existing-tokens`; otherwise setup should fail with a deterministic
conflict that explains the required choice.

Setup-created token files should be written atomically with owner-only
permissions where the operating system supports them. A normal token create
must refuse to overwrite an existing token file path. In reuse mode, setup
should verify the existing token file and leave it unchanged. In rotation mode,
setup may replace the existing token file only after the caller explicitly
requested rotation and the replacement token has been issued successfully.

Expected outcomes:

- Account is created or selected.
- Realm is created or selected.
- Named agents are created or selected.
- Missing agent token files are issued and written.
- Existing agent token files or active tokens are reused or rotated only when
  explicitly requested.
- Setup-created token files are written to operator-selected paths with
  owner-only permissions where supported.
- Output includes the `WITSELF_TOKEN_FILE` mapping each managed-service agent
  should use.
- Optional Kubernetes Secret manifests or commands are emitted.
- The command verifies that each token authenticates as the expected agent.

```sh
witself setup \
  --account "Acme Agents" \
  --email ops@example.com \
  --realm prod \
  --agent browser-agent \
  --agent release-agent \
  --token-dir ./witself-tokens
```

Local mock/development setup is available for early implementation, demos, and
tests, but it is not the production deployment path. Its memory path uses the
same model-free lexical contract as deployed cells:

```sh
witself setup --local \
  --realm dev \
  --store-file ./witself.store.json \
  --agent browser-agent \
  --token-out browser-agent=./tokens/browser-agent.token
```

Managed-service setup can also emit runtime delivery artifacts such as
Kubernetes Secret manifests:

```sh
witself setup \
  --realm prod \
  --agent browser-agent \
  --token-out browser-agent=./tokens/browser-agent.token \
  --kubernetes-secret \
  --namespace agents \
  --out ./witself-agent-secret.yaml
```

Flags:

| Flag | Description |
|---|---|
| `--managed` | Use the default managed Witself Cloud endpoint. This is the product path and the default when no target flag is supplied. Mutually exclusive with `--endpoint` and `--local`. |
| `--local` | Use local mock/development mode. Not a production mode. Mutually exclusive with `--managed` and `--endpoint`. |
| `--endpoint URL` | Specific remote managed, staging, private, or self-hosted API endpoint. Mutually exclusive with `--managed` and `--local`. |
| `--account NAME` | Customer account display name to create or select. |
| `--email EMAIL` | Primary operator/customer email for account bootstrap. |
| `--billing-email EMAIL` | Billing contact email. |
| `--realm NAME` | Realm to create or select. Required for unattended setup. |
| `--agent NAME` | Agent to create or ensure exists. Repeatable. |
| `--token-dir PATH` | Directory where agent token files should be written. |
| `--token-out AGENT=PATH` | Write a specific agent token to a specific path. Repeatable. |
| `--no-reuse-existing-resources` | Fail if the account, realm, or agent already exists instead of selecting the matching resource. |
| `--reuse-existing-token` | Reuse an existing token file or active token when it verifies as the requested agent. Does not overwrite token files. Mutually exclusive with `--rotate-existing-tokens`. |
| `--rotate-existing-tokens` | Rotate existing agent tokens during setup and atomically write replacement token files. This is the explicit overwrite path for existing token files. Mutually exclusive with `--reuse-existing-token`. |
| `--store-file PATH` | Local development store file for `--local` mode. |
| `--plan PLAN` | Managed-service plan to select when creating a subscription. |
| `--promo-code CODE` | Apply a promotional code during plan or checkout setup when supported. |
| `--checkout` | Create a hosted checkout flow when billing setup is required. |
| `--open` | Open the hosted checkout URL when possible. |
| `--no-open` | Print the hosted checkout URL without opening a browser. |
| `--kubernetes-secret` | Emit a Kubernetes Secret manifest for issued token files. |
| `--namespace NAME` | Kubernetes namespace for emitted manifests. |
| `--secret-name NAME` | Kubernetes Secret name. Default should derive from the realm. |
| `--out PATH` | Write setup output, manifest, or instructions to a file. |
| `--write-agents-md` | Install the Witself teaching stanza (see [`witself bootstrap-instructions`](#witself-bootstrap-instructions)) into the project AGENTS.md so file-loaded agents learn to call Witself. |
| `--dry-run` | Show planned resources and token destinations without creating them. |
| `--verify` | Verify issued tokens. Default: true. |
| `--no-verify` | Skip token verification. |

When `--checkout` is used with `--json`, output should include setup progress
plus the hosted provider session result from
[json-contracts.md](json-contracts.md).

## `witself account`

**Family status: implemented.**

Manage the Witself managed-service customer account from the CLI. The CLI is the
primary control plane for customer account details, human operators/admins,
billing ownership, support identity, and account exports.

### `witself account route show|set|clear NAME`

Implemented: manage an explicit connection route for an existing local account
name. No default-account selection or credential location changes.

```sh
witself account route show work
witself account route set --local-endpoint http://127.0.0.1:8080 work
witself account route clear work
```

`set` accepts only `http://` with the IP literal host `127.0.0.1` or `[::1]`,
with an optional port and base path. DNS names, other addresses, HTTPS,
userinfo, queries and fragments are refused. It probes
`GET /v1/version` without credentials and requires `schema_version: witself.v0`;
failed probes and redirects leave the previous binding intact. Activation writes
a temporary file beside `config.json`, then atomically renames it. `clear`
removes the route and restores hosted directory resolution. `show` prints only
the route's kind and endpoint as JSON, or `null` when unset.

The existing `~/.witself/config.json` (or `WITSELF_HOME/config.json`) keeps an
`accounts` object keyed by local name. Each entry still has `id` and optional
`email`, and may now include
`"route":{"kind":"local","endpoint":"http://127.0.0.1:8080"}`.
Unknown route kinds fail closed. Existing operator and agent token files stay
in place; entries without a route serialize as before. Only the route marks a
name as local, so the order matters. Move the hosted tokens stored under that
name away, set the route, and only then store the local server's tokens there.
This applies to the operator token and to every agent token. To go back, move
the local tokens away, clear the route, and only then restore the hosted ones or
run `account recover`. In any other order a command can send one server's token
to the other. Close running AI clients first.

Ordinary operator, agent and domain commands use the route without a directory
lookup when no endpoint override is supplied. If the account ID or route changes
while a command reads its credential, the command stops and asks you to retry.
Hooks reload configuration for each event. **Restart running AI clients after
setting, changing or clearing a route.** MCP tools using the named connection
refuse to run if the account ID or route differs from startup. MCP checks both
before and after reading the agent token and still verifies the server identity.

A saved endpoint and an independent token file form a pair. Reinstalling
keeps that pair and its recorded account name even without a local account.
To change the address, also supply a file for that server. To add a file to a
managed installation, give its endpoint too. Use `--token-file=` to drop the
pair, including when the old file is missing or unreadable. To return to the
same account's own connection, run
`witself install RUNTIME --account NAME --token-file=` without `--endpoint`.
Naming the same account alone keeps its independent pair.
If hooks or verification report
that a saved file belongs to a different account, clear the pair or select
the file's owner with `--account`. Naming another account with
`--account` drops both the pair and its agent selection. Supply `--agent` or
let the CLI select the new account's only agent.

A managed integration uses its account's local route or, when there is no
route, the address returned by the directory. Installing with the route's own
address leaves the recorded endpoint empty so the integration follows future
changes. A saved address must match the account's current destination. Install,
verification, hooks, capture, MCP tools, automatic curation and acceptance check
this binding even for older records that point to a file under a saved account.
A forgotten account, a changed account ID or a conflicting saved address causes
drift. An independent pair requires no local lookup.

If a saved address conflicts, including after you clear a route, Witself stops
before contacting that address. Run `witself install RUNTIME --endpoint=` to
remove the address. To switch from an independent pair to a saved account, use
`witself install RUNTIME --account NAME --token-file= --endpoint=`. If the
directory is unavailable, restore connectivity and try again. Witself needs it
to confirm where the token belongs. For a separate server, use
`--endpoint URL --token-file FILE` with an independent file outside
saved-account storage.

On reinstall, Witself stops using an old custom path inside the account's
token folder and looks for the agent's standard file. If it's missing, run
`witself token create --account NAME --agent AGENT_ID` and retry the install
with `--endpoint=`. When changing accounts, `--endpoint=` lets Witself infer
the new account's only agent. Supply `--agent` to choose among several.

When you give `memory acceptance prepare` a `--peer-token-file`, use a file
for the subject's current server. A pipe, socket or character device supplies
the peer token once. The CLI reports this on stderr and keeps the previous
peer selection for the next run. If no file was recorded, the next run
uses the managed peer unless you supply the flag again.

For a regular peer file, the private state records the server address
alongside the file path. If the address changes or an older state lacks it,
`verify` and resumed preparation stop before reading the peer file. Start a
new run with `witself memory acceptance prepare --runtime RUNTIME --peer-agent NAME --peer-token-file FILE`
using a file for the current server and a fresh state path.

After a route is set or removed, the CLI prints reinstall commands for affected
runtimes and a reminder to restart clients. Clearing an already absent route
produces no advice.

Account plan and billing commands refuse routed accounts even with `--endpoint`,
before reading the operator token or consulting the directory. Managed `realm delete`,
`account change-email`, `account resend-verification`, `account close`,
`realm email-alias request`, `realm email-alias list`, `email-domain request`
and `email-domain list` refuse routed accounts before reading the operator token,
even with an explicit control-plane URL. `realm delete` with `--endpoint` and
the route's address deletes the realm on the local server. `account recover`
refuses a routed name, and with `--id` it never replaces the token of a routed
name: if only routed names bind that ID, it asks for `--name` before it spends
a code. A name that gets a route while `account recover` or `account close`
waits for an answer keeps its route and token; `account recover` then prints the
new token and the `account adopt` command that saves it under another name.

Account-console manager trust uses a named account's local route without consulting the directory. The
route must be a loopback HTTP origin matching the selected connection. The
account's distinct operator credential must verify through `/v1/whoami`, and
the account ID and route must still match at the credential read. Accounts
without a route retain directory-backed console trust. Explicit `--endpoint`
or `--token-file` invocations remain agent-only; later account reads revalidate
the bound operator against the trusted origin. Standalone operator bootstrap
and offline inventory proof remain separate work.

### `witself account create`

Create a managed-service customer account from the CLI.

Flags:

| Flag | Description |
|---|---|
| `--display-name TEXT` | Customer account display name. |
| `--email EMAIL` | Primary account/operator email. |
| `--invite CODE` | Optional invite code; the server decides whether one is required. |
| `--out FILE` | Also write the operator token to this file. An existing file is written in place and keeps its mode and owner; a new one gets mode `0600` or, on Windows, its access rights from its folder. A path that is inside saved accounts or is found not to be writable is refused before anything is saved or sent. Some problems show only when the file is written, as with [`witself auth login`](#witself-auth-login); the account exists by then. |
| `--challenge TOKEN` | Turnstile token copied from the signup challenge page after a challenge-required response. |
| `--accept-terms` | Record acceptance of the current Terms of Service and Privacy Policy versions with the signup. Required without `--invite`. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--legal-name TEXT` | Legal customer name for billing records. |
| `--billing-email EMAIL` | Billing contact email. |
| `--support-email EMAIL` | Support contact email. |
| `--address-field KEY=VALUE` | Set a billing/customer address field. Repeatable. |
| `--tax-id TEXT` | Tax identifier when required. |
| `--plan PLAN` | Initial plan. |
| `--promo-code CODE` | Apply a promotional code during initial plan or checkout setup when supported. |
| `--checkout` | Create a hosted checkout flow if payment setup is required. |
| `--open` | Open the hosted checkout URL when possible. |
| `--no-open` | Print the hosted checkout URL without opening a browser. |
| `--profile NAME` | Save the created account under a named profile. |
| `--dry-run` | Validate inputs and show planned account, profile, and billing setup without creating anything. |

The CLI permits `--invite` to be omitted and sends an empty invite for the
server to evaluate. An invite-less open signup requires `--accept-terms` and a
challenge token. Without `--accept-terms`, create exits 2 before it saves or
sends anything; it names both documents and prints the complete command to
run. The first attempt may omit `--challenge` to receive the public
challenge URL; after completing it, retry the exact command with
`--challenge TOKEN`. A deployment whose open-signup gate or required abuse
controls are not active refuses the request.

When abuse hardening is enabled, a challenge-required `403` prints the public
`challenge_url` and the instruction: open that URL, complete the check, then
re-run the exact command with `--challenge <token>`. The challenge token is not
part of the durable account-create request fingerprint, so the retry resumes
the same `provision_id`; the CLI omits it from the JSON request when empty.

`--accept-terms` reads the current versions from the selected endpoint's
`/legal/versions.json`, prints them with links to both documents, and sends
them as `consent_terms_version`/`consent_privacy_version`. Unlike the
challenge token, recorded consent IS part of the durable account-create
request fingerprint. It is saved with the sign-up record, so a retry of the
same command replays the accepted versions with or without the flag. If the
service refused those versions because the documents changed, repeat the
command with `--accept-terms` to accept the current ones. An invite signup
without the flag records nothing.

Older CLIs saved an invite-less signup without consent, which the server
always refuses. Run the same command with `--accept-terms` to replace that
record by a new request with its own `provision_id`. This restart never
replaces a record that has consent or an account, or one that belongs to a
different request. An account may already exist for a different request; create then asks
you to repeat that command or choose another `--name`. If the record already
holds an account, create names it and asks you to repeat the original command,
with its invite if it had one, to finish it.

Create takes no arguments besides its flags. An unexpected word, such as the
second word of a display name without quotes, makes it exit 2 before it saves
or sends anything, because the flags after that word would be ignored.

A saved signup can be finished hours later: the time to verify the email
address begins with the verification email, not with the first attempt. If
that time has passed and the account was closed, create says so. The same
command cannot finish that signup any more; use another `--name` to start
again.

If the settings lock is unavailable, create keeps the sign-up record and
leaves the binding and owner file untouched. Run the same
`witself account create` again to finish signing up.

If another command removes the sign-up record just after the local save,
create still writes the requested `--out` file. If the new binding has also
disappeared, create prints the account ID, reports that the account was
created and forgotten meanwhile, and exits 1.

If writing the `--out` file fails after the signup, create exits 1. When the
account and this token are still saved, the message names the saved token file
and the token is not printed. Otherwise create prints the token once on stdout,
unless the file holds it and only the disk has not confirmed it.

When `--checkout` is used with `--json`, output should use the hosted provider
session result from [json-contracts.md](json-contracts.md) for the payment setup
portion of account creation.

### `witself account show` (target; not implemented)

Show the current managed-service customer account.

Flags:

| Flag | Description |
|---|---|
| `--show-usage` | Include usage summary. |
| `--show-billing` | Include billing summary when allowed. |

### `witself account update` (target; not implemented)

Update customer account details.

Flags:

| Flag | Description |
|---|---|
| `--display-name TEXT` | Customer account display name. |
| `--legal-name TEXT` | Legal customer name for billing records. |
| `--email EMAIL` | Primary account email. |
| `--billing-email EMAIL` | Billing contact email. |
| `--support-email EMAIL` | Support contact email. |
| `--address-field KEY=VALUE` | Set a billing/customer address field. Repeatable. |
| `--tax-id TEXT` | Tax identifier when required. |
| `--dry-run` | Show planned account changes without applying them. |
| `--reason TEXT` | Audit reason. |

### `witself account members` (target; not implemented)

List human operators and admins for the customer account.

Flags:

| Flag | Description |
|---|---|
| `--role ROLE` | Filter by role. |
| `--include-disabled` | Include disabled members. |

### `witself account invite EMAIL` (target; not implemented)

Invite a human operator/admin to the customer account.

Flags:

| Flag | Description |
|---|---|
| `--role ROLE` | Account role to grant. |
| `--realm NAME_OR_ID` | Optionally grant access to a specific realm. Repeatable. |
| `--expires-at TIMESTAMP` | Invite expiration. |
| `--dry-run` | Validate and preview the invite without sending it. |
| `--reason TEXT` | Audit reason. |

### `witself account remove PRINCIPAL` (target; not implemented)

Remove a human operator/admin from the customer account.

Flags:

| Flag | Description |
|---|---|
| `--transfer-to PRINCIPAL` | Transfer ownership of resources when required. |
| `--dry-run` | Show planned removal and transfer effects without applying them. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

### `witself account set-role PRINCIPAL ROLE` (target; not implemented)

Change a human operator/admin's account-level role.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show planned role change without applying it. |
| `--reason TEXT` | Audit reason. |

### `witself account close`

Close the managed-service customer account when policy allows. Close is fenced
by the same active vault-key lifecycle check as export because it revokes the
tokens needed to settle that work. Cancellation remains available while the
account is suspended.

On managed cells, closure first expires unfinished billing checkout links and
cancels paid subscriptions immediately, then revokes account access. It does not
issue a refund or a final prorated invoice. If billing cancellation cannot be
confirmed, closure fails and credentials remain usable so the owner can retry.
Once closure has started, new purchases are disabled. If a vault operation
begins during cancellation, settle it and retry closing the account. Export
anything you want to keep before closing. Uninstalling alone does not cancel a
subscription or close an account. See the [rollout and recovery
requirements](account-closure-billing.md).

For a local name, close checks token folders and links before contacting the
server. As soon as the server confirms closure, close removes the completed
sign-up record for that account before deleting local files. It removes
the record even if another command changed or removed the binding.
In that case, close leaves the current settings and token files untouched.

A read-only folder or unavailable settings lock can prevent local cleanup
after closure. Fix the local problem, then run
`witself account forget --account NAME --yes`.
When close clears the local binding, it also removes the owner's operator token
and the agent tokens for that name. Operator tokens created with a name stay on
the disk. They no longer work after the closure.

Flags:

| Flag | Description |
|---|---|
| `--reason TEXT` | Audit reason. |
| `--yes` | Skip confirmation. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--effective-at TIMESTAMP` | Schedule closure for a future time when supported. |
| `--dry-run` | Show closure impact, blockers, and scheduled effects without closing the account. |

### `witself account forget --account NAME --yes`

Remove the local binding, owner token and agent tokens. The account stays
open on the server. Named operator tokens remain on disk. Revoke them first
with `witself token revoke --operator --account NAME --name TOKEN_NAME --yes`.

If a binding changes or disappears while forget waits for the settings
lock, forget leaves the files under that name untouched. It also reports
a new binding that appears before its final check.
Forget and close refuse local deletion if the settings lock is unavailable,
the settings bind a name differing only in case from the requested name,
another account shares a token, or a neighbour's token folder can be
searched but cannot be listed. For a case conflict, wait until no witself
command is running, forget or rename the other spelling shown, then try
again. For an unlisted folder, restore list permission on the folder
shown (for example, `chmod u+r DIR` on Unix), then try again.
If the settings lock cannot be opened, the error gives the cause and the
lock file path. If no witself command is running, remove that file and try
again.

Forget removes the completed sign-up record for the bound account before
dropping the binding. If a restored sign-up record lacks its private
`.lock` file, forget for a bound account and close after server confirmation
recreate it. If creation fails, check the reported lock path and run
`witself account forget --account NAME --yes` again when no witself command
is running. If interrupted, run forget again to finish cleanup.
If a file could not be removed, fix the cause shown for that file first.
Without a binding, forget always keeps the sign-up record, prints its path
and asks you to run the same `witself account create` again to finish
sign-up. On Windows, if an extended-length settings path hides a record,
use the reported drive-letter path to locate it and select that settings
folder by drive letter before retrying.

## `witself realm`

**Family status: implemented.**

Manage realms. A realm is the operator-owned container for a group of named
agents. It holds agents, agent-owned and group-owned memories and facts,
security groups, policies, messages, grants, audit records, and usage limits.
The realm is the rename of the Witpass "vault". In local mock/development mode,
the realm is backed by a local development store file.

### `witself realm create NAME`

Create a realm.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--display-name TEXT` | Human-readable display name. |
| `--description TEXT` | Realm description. |
| `--local` | Create a local mock/development realm. |
| `--store-file PATH` | Local development store file path for `--local` mode. |
| `--dry-run` | Validate and show planned realm creation without creating it. |

### `witself realm list`

List realms visible to the current principal.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--include-disabled` | Include disabled or archived realms when allowed. |

### `witself realm show NAME_OR_ID` (target; not implemented)

Show realm metadata, usage summary, and counts.

Flags:

| Flag | Description |
|---|---|
| `--show-usage` | Include billing or usage counters when available. |
| `--show-agents` | Include agent summary counts. |
| `--show-groups` | Include security-group summary counts. |

### `witself realm use NAME_OR_ID` (target; not implemented)

Set the default realm for the current profile.

Flags:

| Flag | Description |
|---|---|
| `--profile NAME` | Set the default realm on a named profile. |

### `witself realm rename NAME_OR_ID NEW_NAME` (target; not implemented)

Rename a realm. Operator/admin only.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show planned rename without applying it. |
| `--reason TEXT` | Audit reason. |

### `witself realm delete REALM_ID`

Close an empty realm. The normal named-account path uses the managed control
plane so the realm's canonical email route is permanently retired before the
cell soft-deletes the realm. Supplying both `--endpoint` and `--token-file`
selects the portable self-hosted path, which deletes the empty realm directly.
An account with a local connection route has no managed close: pass `--endpoint`
with the route's address to delete the empty realm on that server. Operator/admin
only.

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Local account name; default `WITSELF_ACCOUNT` or `default`. |
| `--control-plane URL` | Managed control-plane URL. |
| `--endpoint URL` | Self-hosted cell endpoint, with `--token-file` or the token of a routed local account. |
| `--token-file PATH` | Self-hosted operator-token file; use together with `--endpoint`. |
| `--yes` | Skip confirmation. |

The managed close is a durable idempotent workflow. A successful command can
report that the close was accepted while the control plane continues the exact
operation in the background. Repeating the command is safe.

### `witself realm members NAME_OR_ID` (target; not implemented)

List human operators, admins, and agent principals in a realm.

Flags:

| Flag | Description |
|---|---|
| `--agents` | Include agent principals. Default: true. |
| `--humans` | Include human operators/admins. Default: true. |
| `--role ROLE` | Filter by role. |

### `witself realm members add REALM_NAME_OR_ID PRINCIPAL` (target; not implemented)

Add a human operator/admin principal or agent principal to a realm.

Flags:

| Flag | Description |
|---|---|
| `--role ROLE` | Role to grant. |
| `--dry-run` | Validate and preview the member addition without changing access. |
| `--reason TEXT` | Audit reason. |

### `witself realm members remove REALM_NAME_OR_ID PRINCIPAL` (target; not implemented)

Remove a human operator/admin principal or agent principal from a realm.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show planned member removal without changing access. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

### `witself realm members set-role REALM_NAME_OR_ID PRINCIPAL ROLE` (target; not implemented)

Change a realm member's role.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show planned role change without applying it. |
| `--reason TEXT` | Audit reason. |

### `witself realm init` (target; not implemented)

Create the local development store for local mock/development mode. This is the
local backend bootstrap command; `realm create --local` may call it internally.
When the store is empty, this also creates the first local operator/admin
context. The local backend uses the same model-free lexical recall contract.

```sh
witself realm init
witself realm init --store-file ~/.witself/store.json
witself realm init --operator ops
```

Flags:

| Flag | Description |
|---|---|
| `--store-file PATH` | Initialize the local store at a specific path. |
| `--operator NAME` | Name for the first local operator/admin context. |
| `--force` | Overwrite an empty or test store. Should fail on non-empty stores. |

### `witself realm status` (target; not implemented)

Show local mock/development store file path, backend type, and item counts.

Flags:

| Flag | Description |
|---|---|
| `--check-integrity` | Verify the store can be opened and decoded. |

### `witself realm export` (target; not implemented)

Export a realm for backup or migration. Unlike Witpass vault export, Witself
realm export is structured/plaintext and round-trippable by default; it can
include all agents' memories and facts, edit history, policies, security-group
membership, and group-owned identity data when the operator is authorized. See
also the top-level [`witself export`](#witself-export) for whole-account customer
export. Backup, export, and recovery are tracked in
[backup-and-recovery.md](backup-and-recovery.md).

Flags:

| Flag | Description |
|---|---|
| `--out PATH` | Write export to a file or directory. |
| `--format json` | Export format. Initial format is JSON using the `witself.v0` schema. |
| `--include-history` | Include memory/fact edit history. Default: true. |
| `--include-policies` | Include realm policies. Operator only. Default: true. |
| `--include-groups` | Include security groups and group-owned identity data. Operator only. Default: true. |
| `--include-audit` | Include realm audit records when available. |
| `--no-sensitive` | Exclude `sensitive` memories and facts from the export. |
| `--reason TEXT` | Required audit reason when exporting `sensitive` records. |

### `witself realm import` (target; not implemented)

Import a realm backup or export.

Imports should validate schema version, integrity metadata, migration
compatibility, identity reference resolution, and target realm conflicts before
writing state. Dangling `witself://` references are reported, not silently
dropped.

Flags:

| Flag | Description |
|---|---|
| `--in PATH` | Read import from a file or directory. |
| `--merge` | Merge into the current realm. |
| `--replace` | Replace the current realm. |
| `--remap-agent FROM=TO` | Remap an owning agent on import. Repeatable. |
| `--dry-run` | Validate the import and show planned created/updated/conflicting records without writing changes. |
| `--yes` | Skip confirmation for replacement. |
| `--reason TEXT` | Audit reason. |

## `witself plan`

**Family status: implemented.**

Inspect the managed-service plan catalog and the current account's effective
plan policy. These commands talk to the control plane. They report catalog
entitlement and resolved account policy; they are not an operational probe for
email DNS, edge routing, or cell-cohort rollout.

```sh
# Public catalog. Professional is the recommended plan.
witself plan list
witself plan list --available-only
witself plan list --json

# Current account. Plain output includes the principal retention and
# messaging/email switches; --full adds every effective feature, limit, and
# policy together with account-override markers.
witself plan status
witself plan status --full
witself plan status --json
```

`plan list` accepts `--endpoint URL`; `--available-only` omits announced plans
that cannot yet be purchased. Human output uses the public names Personal,
Professional, Team, and Enterprise while also showing the stable API plan IDs
`free`, `standard`, `team`, and `enterprise`. Missing catalog caps are shown as
no catalog cap, and missing retention days as indefinite.
Capabilities in `coming_soon_features` print `Coming soon` for every plan that
lists them, including their allowance rows, and `--json` carries the same array.

`plan status` accepts `--account NAME` and optional `--endpoint CELL_URL`.
Status, upgrade, downgrade, cancel and all `witself billing` commands require
an account without a local connection route, even with `--endpoint`. They
discover the billing address through the authenticated account cell.
The public `plan list` command needs no account.

Ordinary `plan status` output distinguishes the
billing plan, effective-plan override, applied snapshot, pending transition,
transcript retention, messaging, message retention, inbound-email entitlement,
outbound-email entitlement, and email retention when those projections are
available. `--full` adds the
complete effective feature, limit, and policy maps and labels values that
differ from the plan default. `--json` returns the same value-free status
projection without administrator attribution or audit history.

The implemented lifecycle verbs are guarded mutations:

```sh
witself plan upgrade --reason TEXT --idempotency-key KEY --yes TARGET
witself plan downgrade --reason TEXT --idempotency-key KEY --yes TARGET
witself plan cancel --reason TEXT --idempotency-key KEY --yes
```

Each also supports `--reason TEXT --dry-run` instead of the apply guards; its
only billing-mutation request is `billing:preview` (account/capability and
catalog reads may still occur). It forbids `--yes` and
`--idempotency-key`, and creates neither a receipt nor provider state. Apply
never prompts or silently confirms: `--reason`, `--idempotency-key`, and
`--yes` are all required. Reasons are safe single-line text of 1-512 bytes;
retry keys are 16-128 printable ASCII characters and are scoped to one account.
`--json` emits the safe preview or mutation outcome. A cancel that loses a
race to completion or replacement prints that the pending change was already
resolved and no cancellation was applied; JSON reports value-minimal
`kind: "resolved"` without `cancelled`, plan, URL, or effective-time fields.
Upgrade and downgrade targets accept either a public plan name or stable plan
ID, case-insensitively. The provider-neutral billing status, invoice, payment,
setup, and portal slice below is also implemented. Subscription management,
usage/limit aggregation, payment-method CRUD, hosted-session inspection, and
crypto payments remain the target billing contract. Crypto payment rails are
roadmap-only and are not implemented.

## `witself billing`

**Family status: implemented.**

Manage managed-service billing, usage, plans, payment methods, and invoices from
the CLI. Billing attaches at the account level, and usage rolls up by realm. The
broader target contract below also sketches crypto payment flows; those rails
are roadmap-only and are not implemented.

V0 billing is plan-based and usage-aware. The managed service should meter
important dimensions internally, but initial pricing should be plan-tier based
rather than raw per-call billing.

The current implementation provides:

```sh
witself billing                         # same as billing show
witself billing show [--account NAME] [--endpoint CELL_URL] [--json]
witself billing invoices [--account NAME] [--endpoint CELL_URL] [--invoice NUMBER] [--pdf | --json]
witself billing payments [--account NAME] [--endpoint CELL_URL] [--json]
witself billing portal [--account NAME] [--endpoint CELL_URL] [--open | --json]
witself billing setup --reason TEXT (--dry-run | --idempotency-key KEY --yes) [--account NAME] [--endpoint CELL_URL] [--email EMAIL] [--open | --json]
```

These commands are the provider-neutral customer surface for managed billing,
which has been generally available since 2026-08-31 (`v0.0.267`, #307). Human output keeps the billed plan
separate from an effective account override, and a next charge is shown only
when the provider reports the actual amount. It is never inferred from the
current plan catalog. Invoice PDFs, receipts, setup, and portal pages remain
provider-hosted. URLs are validated as HTTPS, printed by default, and opened
only after an explicit `--pdf` or `--open`.

Before sending an operator bearer to the billing control plane, the CLI
authenticates it against the selected account cell with `GET /v1/whoami` and
verifies that the principal matches the selected local account. The control
plane uses the authenticated `account_role` to enforce `billing:read` for
status/history and `billing:manage` for setup, portal, and lifecycle mutations;
an older cell that omits the role is denied. The CLI then reads
that cell's public, value-free `billing` capability without a bearer. This
principal fence works for managed cells with many accounts; it does not rely on
a deployment-level account block. The advertised billing endpoint must be
HTTPS (loopback HTTP is allowed for local testing), and credential-bearing API
requests never follow redirects. Managed accounts locate
their current cell without forwarding the operator token to the directory;
`--endpoint` selects a cell directly for staging, private, or self-hosted use.
An unsupported cell is a local refusal, not a fallback to the public cloud.

The remaining subsections describe the broader target contract unless they
match an implemented command above.

Payment workflows are CLI-driven, but Witself should not accept raw card numbers
or high-risk payment details directly in flags, environment variables, config
files, or logs. Payment setup should use provider tokens or CLI-initiated hosted
checkout/setup flows when required.

For the broader target session surface, when a command starts a resumable
hosted provider flow, `--json` output should include a
stable `session_id`, current `status`, provider URL when applicable,
`expires_at` when known, and a `next_command` that can resume, poll, or inspect
the flow. This applies to checkout, payment-method setup, crypto payment, and
other provider approval sessions.

Roadmap only: crypto payments are not implemented. A future implementation
could make them an optional payment rail alongside cards, bank payments,
invoices, credits, and other traditional methods. The CLI may create
quotes, initiate hosted wallet checkout, and poll payment status, but it must
not ask for seed phrases, private keys, raw wallet credentials, or direct wallet
custody. Supported assets and networks should come from the configured payment
provider rather than being hard-coded into product assumptions. There is no
Witself utility token.

### `witself billing show`

Show the provider-neutral billing status for the current account. This command
is implemented and is also the default when no billing subcommand is supplied.

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Select a configured account. |
| `--endpoint CELL_URL` | Select an account cell for authoritative billing capability discovery. |
| `--json` | Emit the stable JSON projection. |

### `witself billing usage` (target; not implemented)

Show usage and metering data.

V0 usage dimensions should include `active_agent`, `stored_memory`,
`stored_fact`, `memory_recall`, `memory_read`, `memory_write`,
`vector_write`, `vector_storage_byte`, `crossagent_access`,
`security_group`, `message_sent`, `message_delivered`, `audit_event`, and
`api_request`.

Flags:

| Flag | Description |
|---|---|
| `--since TIMESTAMP_OR_DURATION` | Usage window start. |
| `--until TIMESTAMP` | Usage window end. |
| `--realm NAME_OR_ID` | Filter by realm. Repeatable. |
| `--agent NAME_OR_ID` | Filter by agent. Repeatable. |
| `--dimension DIMENSION` | Filter by usage dimension. Repeatable. |
| `--group-by FIELD` | Group usage by `realm`, `agent`, `dimension`, or `day`. |
| `--show-limits` | Include limit and overage context for each dimension. |

### `witself billing limits` (target; not implemented)

Show current plan limits and rate limits.

Limit output should show plan, dimensions, used quantity, included quantity,
soft limit, hard limit, overage behavior (`warn`, `throttle`, or `block`), and
reset window when applicable.

Flags:

| Flag | Description |
|---|---|
| `--realm NAME_OR_ID` | Show realm-specific limits when applicable. |
| `--dimension DIMENSION` | Show one limit dimension. Repeatable. |
| `--include-usage` | Include current usage next to each limit. |

### `witself billing plans` (target; not implemented)

List available plans.

Flags:

| Flag | Description |
|---|---|
| `--include-enterprise` | Include enterprise/contact-sales plans when available. |

### `witself billing subscribe PLAN` (target; not implemented)

Start or change a subscription.

Flags:

| Flag | Description |
|---|---|
| `--realm NAME_OR_ID` | Attach the plan to a realm when plans are realm-scoped. |
| `--checkout` | Create a hosted checkout flow and print/open the URL. |
| `--promo-code CODE` | Apply a promotional code to the subscription or checkout session when supported. |
| `--payment-method ID` | Use an existing payment method. |
| `--open` | Open the hosted checkout URL when possible. |
| `--no-open` | Print the hosted checkout URL without opening a browser. |
| `--dry-run` | Show planned subscription change, billing impact, and provider-session need without changing billing. |
| `--yes` | Confirm subscription changes when allowed. |
| `--reason TEXT` | Audit reason for the subscription change. |

When `--checkout` is used with `--json`, output should use the hosted provider
session result from [json-contracts.md](json-contracts.md).

### `witself billing subscription` (target; not implemented)

Show or manage subscription state.

Flags:

| Flag | Description |
|---|---|
| `--cancel` | Cancel subscription at period end when allowed. |
| `--resume` | Resume a cancellable subscription. |
| `--plan PLAN` | Change to a different plan. |
| `--dry-run` | Show planned subscription state changes without applying them. |
| `--yes` | Confirm the change. |
| `--reason TEXT` | Audit reason for subscription changes. |

### `witself billing payment-methods` (target; not implemented)

List payment methods.

Flags:

| Flag | Description |
|---|---|
| `--include-expired` | Include expired payment methods. |

### `witself billing payment-methods add` (target; not implemented)

Add a payment method through a provider-safe flow.

Flags:

| Flag | Description |
|---|---|
| `--setup` | Create a hosted payment-method setup flow and print/open the URL. |
| `--provider-token TOKEN` | Attach a payment-provider token. Do not pass raw card data. |
| `--type card\|bank\|crypto` | Preferred payment-method type when the provider supports multiple setup flows. |
| `--set-default` | Make the new payment method the default. |
| `--open` | Open the hosted setup URL when possible. |
| `--no-open` | Print the hosted setup URL without opening a browser. |
| `--dry-run` | Validate setup inputs and show whether a provider session would be created without attaching a payment method. |
| `--reason TEXT` | Audit reason for adding the payment method. |

When `--setup` is used with `--json`, output should use the hosted provider
session result from [json-contracts.md](json-contracts.md).

### `witself billing sessions show SESSION_ID` (target; not implemented)

Show the status of a hosted provider session created by checkout,
payment-method setup, identity verification, crypto payment, or another provider
approval flow.

```sh
witself billing sessions show hps_123
witself billing sessions show hps_123 --watch --timeout 5m
```

Flags:

| Flag | Description |
|---|---|
| `--watch` | Poll until the session reaches a terminal state. |
| `--timeout DURATION` | Maximum time to watch. |
| `--show-provider` | Include redacted provider-specific metadata. |

With `--json`, output should use the hosted provider session result from
[json-contracts.md](json-contracts.md).

### `witself billing payment-methods remove PAYMENT_METHOD_ID` (target; not implemented)

Remove a payment method.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show planned removal without detaching the payment method. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason for removing the payment method. |

### `witself billing payment-methods set-default PAYMENT_METHOD_ID` (target; not implemented)

Set the default payment method.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show planned default-payment-method change without applying it. |
| `--reason TEXT` | Audit reason for changing the default payment method. |

### `witself billing crypto` (roadmap; not implemented)

This target surface would manage provider-mediated crypto payment flows. These
commands are for payment rails such as stablecoins or ETH alongside traditional
payments; they are not a Witself utility-token surface.

Crypto payments should normally use hosted provider flows. The CLI can print or
open a checkout URL, return a payment quote, and poll status. It should never
accept wallet seed phrases, private keys, or raw wallet credentials.

Potential assets include stablecoins such as USDC or USDT, plus ETH when the
configured provider supports it. The provider determines the exact supported
assets, networks, limits, confirmation behavior, settlement currency, refunds,
and recurring-payment capabilities.

### `witself billing crypto quote` (target; not implemented)

Create or preview a crypto payment quote for an invoice, subscription setup, or
account balance.

Flags:

| Flag | Description |
|---|---|
| `--invoice INVOICE_ID` | Quote payment for a specific invoice. |
| `--subscription SUBSCRIPTION_ID` | Quote payment for a subscription flow when supported. |
| `--amount DECIMAL` | Explicit payment amount when not tied to an invoice. |
| `--currency CURRENCY` | Fiat pricing currency, such as `usd`. |
| `--asset ASSET` | Preferred source asset, such as `USDC`, `USDT`, or `ETH`. |
| `--network NETWORK` | Preferred network, such as `ethereum`, `base`, `polygon`, or `solana`. |
| `--provider NAME` | Payment provider to use when more than one is configured. |
| `--expires-in DURATION` | Requested quote lifetime when the provider allows it. |

### `witself billing crypto checkout` (target; not implemented)

Start a provider-hosted crypto checkout or payment setup flow.

Flags:

| Flag | Description |
|---|---|
| `--invoice INVOICE_ID` | Pay a specific invoice. |
| `--subscription SUBSCRIPTION_ID` | Start or update a subscription payment flow. |
| `--quote QUOTE_ID` | Use an existing quote. |
| `--asset ASSET` | Preferred source asset. |
| `--network NETWORK` | Preferred network. |
| `--open` | Open the provider-hosted checkout URL in a browser when possible. |
| `--no-open` | Print the checkout URL without opening a browser. |
| `--return-url URL` | Return URL for hosted provider flows when supported. |
| `--dry-run` | Validate checkout inputs and show the planned provider flow without creating a checkout session. |
| `--reason TEXT` | Audit reason for starting the crypto payment flow. |

With `--json`, output should use the hosted provider session result from
[json-contracts.md](json-contracts.md), with crypto payment metadata included
when available.

### `witself billing crypto status SESSION_ID` (target; not implemented)

Show the status of a crypto payment flow by its hosted provider session id
(`hps_...`), matching the `next_command` poll examples. This reads
`GET /v1/billing/sessions/{session_id}`; the related quote (`cpq_`) and charge
(`cps_`) ids are surfaced inside the session result rather than fetched through
their own routes. Returns the hosted provider session / crypto charge shape from
[json-contracts.md](json-contracts.md).

Flags:

| Flag | Description |
|---|---|
| `--watch` | Poll until the payment reaches a terminal state. |
| `--timeout DURATION` | Maximum time to watch. |
| `--show-provider` | Include provider-specific redacted metadata. |

### `witself billing invoices`

List the newest 100 invoices at most. This command is implemented. Human
output does not print provider URLs; JSON exposes the provider-hosted document
URLs, and `--pdf` opens a selected PDF only after explicit request.

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Select a configured account. |
| `--endpoint CELL_URL` | Select an account cell for authoritative billing capability discovery. |
| `--invoice NUMBER` | Select one invoice number from recent history. |
| `--pdf` | Open the selected provider-hosted PDF (newest by default). |
| `--json` | Emit recent invoice records and provider-hosted URLs. |

### `witself billing payments`

List at most 100 normalized movements from the provider's newest charge page,
including refunds attached to those charges. This command is implemented.
Receipt URLs are available in JSON but are not printed in human tables. Charge
amounts are positive and refund amounts are negative; successful refund rows
use status `refunded`, so net movement can be reconstructed without guessing
from display text. Pending, action-required, failed, and canceled refund
attempts are not money movement and are omitted. The provider-hosted portal
remains authoritative for a refund made against a charge older than this
bounded page.

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Select a configured account. |
| `--endpoint CELL_URL` | Select an account cell for authoritative billing capability discovery. |
| `--json` | Emit recent payment records and provider-hosted receipt URLs. |

### `witself billing portal`

Request the provider-hosted customer billing portal. This command is
implemented. It never creates a provider customer; payment setup must have
started first.

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Select a configured account. |
| `--endpoint CELL_URL` | Select an account cell for authoritative billing capability discovery. |
| `--open` | Explicitly open the validated HTTPS portal URL. |
| `--json` | Emit the hosted action instead of opening it. |

### `witself billing setup`

Request provider-hosted payment-method setup. This command is implemented and
is the only command in this read slice that may idempotently establish the
account's provider-customer relationship. Exact retries replay the durable
setup result rather than creating another hosted action. It never accepts raw
payment data.

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Select a configured account. |
| `--endpoint CELL_URL` | Select an account cell for authoritative billing capability discovery. |
| `--email EMAIL` | Optional customer email hint on first provider contact. |
| `--open` | Explicitly open the validated HTTPS setup URL. |
| `--json` | Emit the hosted action instead of opening it. |
| `--reason TEXT` | Required 1-512 byte, single-line audit reason for preview and apply. |
| `--dry-run` | Call only the write-free preview route; cannot be combined with `--open`, `--yes`, or `--idempotency-key`. |
| `--idempotency-key KEY` | Required 16-128 character printable-ASCII, account-scoped retry identity for apply. |
| `--yes` | Required explicit apply confirmation. |

### `witself billing invoices show INVOICE_ID` (target; not implemented)

Show one invoice.

Flags:

| Flag | Description |
|---|---|
| `--format json\|text` | Output format. |

### `witself billing invoices download INVOICE_ID` (target; not implemented)

Download an invoice PDF or JSON representation.

Flags:

| Flag | Description |
|---|---|
| `--out PATH` | Write invoice to a file. |
| `--format pdf\|json` | Download format. |

## `witself support`

**Family status: target; not implemented.**

Create and manage support tickets from the CLI.

Support commands must not attach memory content, fact values, message bodies or
payloads, raw tokens, or private keys. Diagnostic bundles should redact
sensitive material by default.

### `witself support create`

Create a support ticket.

Flags:

| Flag | Description |
|---|---|
| `--subject TEXT` | Ticket subject. |
| `--body TEXT` | Ticket body. |
| `--body-file PATH` | Read ticket body from a file. |
| `--priority low\|normal\|high\|urgent` | Ticket priority. |
| `--category CATEGORY` | Ticket category. |
| `--realm NAME_OR_ID` | Related realm. |
| `--agent NAME_OR_ID` | Related agent. |
| `--attach PATH` | Attach a file. Repeatable. Sensitive material must be redacted. |
| `--include-diagnostics` | Attach a redacted diagnostic bundle. |
| `--dry-run` | Validate ticket content, attachments, and redaction checks without creating the ticket. |

### `witself support list`

List support tickets.

Flags:

| Flag | Description |
|---|---|
| `--status STATUS` | Filter by ticket status. |
| `--priority PRIORITY` | Filter by priority. |
| `--limit N` | Maximum number of rows. |

### `witself support show TICKET_ID`

Show one support ticket.

Flags:

| Flag | Description |
|---|---|
| `--include-comments` | Include comments. |
| `--include-attachments` | Include attachment metadata, not attachment contents. |

### `witself support comment TICKET_ID`

Add a comment to a support ticket.

Flags:

| Flag | Description |
|---|---|
| `--body TEXT` | Comment body. |
| `--body-file PATH` | Read comment body from a file. |
| `--attach PATH` | Attach a redacted file. Repeatable. |
| `--dry-run` | Validate the comment and attachments without posting it. |

### `witself support close TICKET_ID`

Close a support ticket.

Flags:

| Flag | Description |
|---|---|
| `--reason TEXT` | Close reason. |
| `--dry-run` | Show planned close action without closing the ticket. |
| `--yes` | Skip confirmation. |

## `witself remember`

**Family status: target; not implemented.**

The current CLI does not expose this unified convenience command. Natural-
language routing is an integration responsibility: an atomic durable assertion
calls `witself.fact.set`, while narrative context calls the implemented
`witself.memory.capture` operation by default. Runtime-native memory is used only
when the user explicitly names it or asks for both providers.

If `witself remember` is implemented later, it must compose those existing
Witself operations and must not move classification or inference into the
backend. See [Agent Memory Routing](agent-memory-routing.md).

## `witself self show`

**Family status: implemented.**

Show the always-loaded self-digest: a bounded view of who the agent is plus an
authenticated, value-free `memory_checkpoint` and content-free
`message_checkpoint`. The digest lists `primary` facts first, then the top-N
salient memories (blended salience + recency), both pending/idle checkpoint
lines, and a one-line index of kinds, tags, and counts. It is cheap and
model-free. This is the MCP/CLI analogue of an auto-loaded CLAUDE.md head. The
digest shape, cap, and `elided` behavior are tracked in
[context-hydration.md](context-hydration.md).

The checkpoint contains request/run/fence lifecycle metadata only. A pending
checkpoint tells the current foreground agent to process at most one fenced
request; it never includes source content or authorizes deletion or a canonical
fact write. Human output prints `memory-checkpoint: pending request=...` or
`memory-checkpoint: idle`; an additive projection failure prints
`memory-checkpoint: unavailable` and does not hide identity, facts, or salient
memories. JSON includes the structured field even when facts or salient memories
are omitted.

The message checkpoint identifies pending canonical mailbox, offer,
coordinator-selection, and selected-assignment lanes. Human output prints
`message-checkpoint: pending lanes=...`, `message-checkpoint: idle`, or
`message-checkpoint: unavailable`. It contains no message body, never claims or
acknowledges work, and is not an availability or wake signal.

The digest has a hard byte/line cap (default ~8 KiB / ~200 lines, configurable
via `--max-bytes`). When capped, output sets `elided=true` and points to
`memory recall`; it is never silently truncated.

```sh
witself self show --account default --agent scott
witself self show --salient-limit 5 --json
witself self show --no-salient --max-bytes 4096

# Run the current source tree without waiting for a CLI release.
go run ./cmd/witself self show --account default --agent scott
```

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Local account binding. Default: `WITSELF_ACCOUNT` or `default`. |
| `--realm NAME` | Local realm selector. Default: `WITSELF_REALM` or `default`. |
| `--agent NAME` | Local agent selector. Default: `WITSELF_AGENT`; required for managed credential lookup. |
| `--endpoint URL` | Explicit cell endpoint; use with `--token-file` for an unmanaged credential. |
| `--token-file PATH` | Explicit agent token file; requires `--endpoint`. |
| `--no-facts` | Omit `primary` facts from the digest. |
| `--no-salient` | Omit salient memories from the digest. |
| `--salient-limit N` | Maximum salient memories to include. Default: `10`. |
| `--max-bytes N` | Hard cap on digest size; sets `elided=true` when the cap is hit. |
| `--json` | Emit `{ identity, primary_facts[], salient_memories[], memory_checkpoint, message_checkpoint, index, elided }`. |

## `witself self card`

**Family status: implemented.**

Show a presentation-only identity card for the token-bound agent. This command
does not widen either backend contract: it composes an identity-only
`GET /v1/self` read with the existing `GET /v1/self/avatar` read and renders
only the authenticated identity plus the active avatar's bounded display
metadata. A new agent's deterministic placeholder is the active presentation
until an immutable avatar version is activated. A pending proposal may appear
only as `pending_update=true`; proposed artwork is never rendered as identity.
The card, JSON document, and SVG hash are unsigned presentation data; callers
must not accept them as authentication, authorization, or a legal credential.

The default output adapts to the destination:

- On a sufficiently wide UTF-8 color terminal, the CLI revalidates the SVG,
  verifies its SHA-256, applies the strict deterministic `perceptual-v1`
  renderer profile, renders it into a fixed 20x20 in-memory raster, and shows
  the portrait as ANSI half-block cells beside the identity fields.
- Pipes, redirected output, `NO_COLOR`, `TERM=dumb`, non-UTF-8 terminals, and
  unsupported renderings receive a deterministic text card. Narrow terminals
  receive a key/value form rather than a clipped box.
- `--plain` always disables the color portrait. `--json` emits the bounded card
  document for scripts. The two flags are mutually exclusive.

All displayed text is single-line, control- and bidi-sanitized, and bounded.
The command rejects mismatched self/profile/avatar identities, inconsistent
active pointers, unsafe or non-canonical SVG, and hash mismatches. It never
emits SVG, `visual_spec`, facts, memories, checkpoints, or pending proposal
content. Use `witself avatar show` or `witself avatar version` when the explicit
creative payload is actually needed.

The bounded JSON document includes the value-free `renderer_profile`. Current
servers emit `perceptual-v1` or `legacy`; during a mixed-version rollout an
omitted field from an older server is treated as legacy in memory only. Legacy
SVG outside the strict profile receives the deterministic plain card rather
than a best-effort raster.

```sh
witself self card --account default --agent scott
witself self card --plain --account default --agent scott
witself self card --json --account default --agent scott
```

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Local account binding. Default: `WITSELF_ACCOUNT` or `default`. |
| `--realm NAME` | Local realm selector. Default: `WITSELF_REALM` or `default`. |
| `--agent NAME` | Local agent selector. Default: `WITSELF_AGENT`; required for managed credential lookup. |
| `--endpoint URL` | Explicit cell endpoint; use with `--token-file` for an unmanaged credential. |
| `--token-file PATH` | Explicit agent token file; requires `--endpoint`. |
| `--plain` | Print the deterministic text card even when rich terminal rendering is available. |
| `--json` | Emit `witself.self-card.v1` identity and bounded active-avatar display metadata. |

## `witself usage`

**Family status: implemented.**

Show fast hourly or daily product-usage totals for the authenticated agent. V0
is deliberately self-scoped: an agent token cannot select another agent, and
an operator token cannot use this command for account-wide aggregation.

```sh
witself usage --account default --agent scott
witself usage --account default --agent scott --since 24h --group-by hour
witself usage --account default --agent scott \
  --dimension transcript_entry_write --dimension transcript_entry_read --json
```

| Flag | Description |
|---|---|
| `--account NAME` | Local account binding. Default: `WITSELF_ACCOUNT` or `default`. |
| `--realm NAME` | Local realm selector. Default: `WITSELF_REALM` or `default`. |
| `--agent NAME` | Local agent selector. Default: `WITSELF_AGENT`; required for managed credential lookup. |
| `--endpoint URL` | Explicit cell endpoint; use with `--token-file` for an unmanaged credential. |
| `--token-file PATH` | Explicit agent token file; requires `--endpoint`. |
| `--activity` | Select recorded Operations and memory changes; hourly only, with a 24-bucket default and a 31-day maximum window. |
| `--since TIMESTAMP_OR_DURATION` | Window start; RFC3339 or positive duration such as `30d`/`24h`. Default: `30d`, or the server's 24-bucket window with `--activity`. |
| `--until TIMESTAMP` | RFC3339 window end. Default: now. |
| `--dimension DIMENSION` | Filter a usage dimension. Repeatable; comma-separated values also work. |
| `--group-by hour\|day` | UTC rollup size. Default: `day`, or `hour` with `--activity`. |
| `--allow-truncation` | Opt in to partial results above the 10,000-point cap. Default: disabled. |
| `--json` | Emit identity scope, window, points, totals for returned points, and `truncated`. |

Reports return at most 10,000 points. Without `--allow-truncation`, a query
exceeding that cap fails with HTTP 422 (`usage_query_too_large`), and the CLI
prints the server's message: narrow `--since`/`--until`, use a coarser
`--group-by`, or opt in. Only `--allow-truncation` sends `allow_truncation=1`.
When an opted-in report is partial, both text and JSON modes prominently warn
`truncated: true` on stderr; JSON also includes `"truncated": true`. Totals then
cover only the returned points.
See the [usage report contract](json-contracts.md#usage-report) for the closed
dimension vocabulary and query bounds.

Initial transcript dimensions are `transcript_created`,
`transcript_entry_write`, `transcript_entry_read`, and
`transcript_storage_byte`. This is product usage, not a Stripe or billing view;
future realm/account billing commands aggregate from the same portable event
ledger subject to operator permissions.

Use `witself usage --activity --agent scott` for the same Operations and memory
change quantities shown by the agent consoles. Add `--json` for the validated
activity report, including its persistent recording-start marker. This mode
defaults to hourly buckets covering the current partial hour and the preceding
23 hours. It rejects `--dimension`, `--allow-truncation`, and daily buckets;
`--since` and `--until` can select a window of at most 31 days. Reading the
report does not add an operation. Older servers report that an update is needed.
See [agent activity metrics](agent-activity.md) for the covered catalog and
the distinction between unknown history and recorded zero activity.

## `witself session`

**Family status: target; not implemented.**

Bootstrap and flush long-running, multi-session work. `session start` hydrates
identity, open goals, and last progress in one round-trip; `session end` persists
a progress memory and updates the open goals. This pairs with the
assume-interruption / flush-before-long-operations habit so resuming a task is a
single call rather than a list-and-recall crawl. The session model is tracked in
[context-hydration.md](context-hydration.md).

### `witself session start`

Hydrate identity, open goals, and last progress for a new working session in one
call. Reads only; it never invokes a model provider.

```sh
witself session start
witself session start --json
```

Flags:

| Flag | Description |
|---|---|
| `--json` | Emit `{ identity, open_goals[], last_progress }`. |

### `witself session end`

Persist a session progress memory (kind `session`) and update open goals.

```sh
witself session end --summary "Shipped v0.3; rollback documented." \
  --open-goals "write release notes,monitor error rate"
```

Flags:

| Flag | Description |
|---|---|
| `--summary TEXT` | Required progress summary stored as a `session`-kind memory. |
| `--open-goals "a,b"` | Comma-separated open goals to carry into the next session. |
| `--reason TEXT` | Audit reason. |
| `--json` | Emit `{ saved, progress_memory_id }` plus the `echo` line. |

`session start` emits a `session.started` audit event and `session end` emits
`session.ended`.

## `witself memory`

**Family status: implemented.**

Manage memories. A memory is free-form self-content owned by an agent (or, in
the group case, by a security group). It is one of the two first-class identity
payload types alongside facts. Memories are addressed by `id` (`mem_...`),
recalled lexically/structurally, and filtered by metadata; they are not name-unique. The
memory model and recall ranking are tracked in
[memory-model.md](memory-model.md).

The implemented agent-owned direct slice uses `memory status`, `capture`,
`show`, `list`, `recall`, `history`, `adjust`, `supersede`, `forget`, `restore`,
`reactivate`, `memory evidence resolve`, and `memory delete`. Mutations require
an explicit idempotency key; adjust and lifecycle changes also require the exact
current version. Permanent-delete preview is the deliberate exception: it
accepts only the memory id and creates no state. Client curation/automation and
vector profiles/hybrid recall are also implemented below. Cross-agent/group
mutation and recall remain target work.

`witself memory evidence resolve EVIDENCE_ID` terminates one pending evidence
locator with exactly one of an exact transcript range (`--transcript`,
`--from-sequence`, `--until-sequence`), source memory/version, realm message,
import-artifact locator, or `--unresolvable-reason`. It appends a terminal
evidence row and requires `--idempotency-key`; the original pending row remains
immutable.

A memory carries `content` plus `content_encoding` (`plain` by default or
canonical `base64`), a `kind` convention (such as `episodic`, `semantic`,
`profile`, or `note`), `tags[]`, `source`, `salience`, `links[]` of `witself://`
references, an optional `sensitive` marker, timestamps, and versioned edit
history. Show, list, recall, and history output identify the effective encoding.
Human `memory show` output also prints an immutable supersession receipt and the
currently active relation set when present. Human `memory history` includes
receipt-set/revision/replacement columns and active-set/revision columns so an
operator can distinguish historical provenance from current relation state.

Memory targeting rules:

- Default target: the current token-bound agent.
- `--owner-agent NAME_OR_ID`: operator/admin, or an agent acting under a policy
  that permits the verb, targets a specific owning agent.
- `--owner-group NAME_OR_ID`: targets a group-owned (collective) memory.
- `--owner-agent` and `--owner-group` are mutually exclusive.
- Cross-agent and group-owned reads, writes, and destructive actions are
  default-deny and require an authorizing policy or operator override.
  Cross-agent `curate`/`forget`/`delete` require `--reason`, support
  `--dry-run`, and require confirmation unless `--yes`. Cross-agent access is
  tracked in
  [access-policy.md](access-policy.md).

Operator/cross-agent examples:

```sh
witself memory list --all-agents
witself memory recall "incident postmortem" --owner-agent archivist
witself memory adjust mem_01H... --owner-agent archivist --add-tag reviewed --reason "operator cleanup"
witself memory forget mem_01H... --owner-agent archivist --reason "duplicate" --dry-run
```

### `witself memory status`

Show the current token-bound agent's value-free active-memory capacity.

```sh
witself memory status
witself memory status --json
```

The `--json` result is the capacity object itself, with `used`, `max`,
`remaining`, `unlimited`, `near_limit`, `at_limit`, and `over_limit`. Unlimited
status uses `null` for `max` and `remaining`. For a finite maximum,
`near_limit` starts at 90 percent and remains true at or beyond the maximum. At
`used == max`, `over_limit` remains false, `at_limit` is true, and a
net-growing write is blocked. This command accepts agent connection flags and
no positional arguments. It returns no memory ids or content. MCP exposes the
same read as `witself.memory.status`, and `witself self show` carries it under
`memory_capacity` for active-client guidance.

### `witself memory capture`

Capture one client-authored, agent-owned narrative with at least one exact,
pending, or explicitly unavailable evidence item. The server derives actor,
account, realm, stable owner, and origin from the agent token; it does not
summarize or classify the content.

Capture, restore, reactivate, supersede, and curation apply share the
per-agent `stored_memory` gate. A positive active-memory delta that would exceed
the finite maximum exits nonzero and, under `--json`, returns the
HTTP-equivalent `code: "stored_memory_limit_reached"`, `retryable: false`, and
a value-free `limit` object. Exact idempotent replay is checked before the gate.
Do not retry the same refused write in a loop; reads and safe zero- or
negative-delta correction/consolidation remain available.

```sh
witself memory capture \
  --content "Chose PostgreSQL as the sole authoritative memory store." \
  --kind decision --capture-reason explicit \
  --evidence-transcript trn_123 --evidence-from-sequence 40 \
  --evidence-until-sequence 44 --idempotency-key capture-db-decision

echo "Session checkpoint" | witself memory capture --stdin --kind session \
  --capture-reason session --evidence-unavailable-reason runtime_no_hook \
  --idempotency-key capture-session-checkpoint
```

Flags:

| Flag | Description |
|---|---|
| `--content TEXT` | Client-authored narrative content. |
| `--file PATH` | Read content from a file; `-` means stdin. |
| `--stdin` | Read content from stdin. Exactly one content source is required. |
| `--content-encoding ENCODING` | `plain` (default) or canonical `base64`. |
| `--kind KIND` | Kind such as `decision`, `session`, `milestone`, or `lesson`; default `note`. |
| `--tag TAG` | Add a tag; repeatable or comma-separated. |
| `--salience FLOAT` | Optional rank hint from 0 to 1. |
| `--link REF` | Add an identity link; repeatable or comma-separated. |
| `--sensitive` | Redact content in broad list/recall output by default. |
| `--occurred-from RFC3339` | Optional event-range start. |
| `--occurred-until RFC3339` | Optional event-range end. |
| `--capture-reason CODE` | Trigger such as `explicit`, `automatic`, `session`, or `manual`; default `manual`. |
| `--evidence-file PATH` | JSON array of typed evidence objects. |
| `--evidence-transcript ID` | Exact transcript id; pair with ordered positive sequence flags. |
| `--evidence-from-sequence N` | First exact transcript entry. |
| `--evidence-until-sequence N` | Last exact transcript entry. |
| `--evidence-locator LOCATOR` | Stable pending locator for evidence not flushed yet. |
| `--evidence-unavailable-reason CODE` | Explicit bounded reason exact/pending evidence is unavailable. |
| `--evidence-role ROLE` | `supports`, `contradicts`, or `context`; default `supports`. |
| `--evidence-source-digest SHA256` | Optional client-supplied source digest. |
| `--client-runtime`, `--client-model`, `--client-recipe`, `--client-recipe-version` | Optional self-reported client provenance. |
| `--idempotency-key KEY` | Required fresh retry key; reuse only for the exact capture retry. |

The older proposed `memory add` name is not the implemented command.

### `witself memory adjust ID`

Adjust an existing memory. Adjust appends a new version to the versioned edit
history; prior versions are retained.

Flags:

| Flag | Description |
|---|---|
| `--expected-version N` | Required exact current version. |
| `--idempotency-key KEY` | Required retry key for this logical adjustment. |
| `--content TEXT` | Replace memory content from a flag. |
| `--file PATH` | Replace content from a file; `-` means stdin. |
| `--stdin` | Replace content from stdin. |
| `--content-encoding ENCODING` | Replace the encoding with `plain` or canonical `base64`; may be used with or without replacing content. |
| `--kind KIND` | Change the memory kind. |
| `--salience FLOAT` | Change the salience hint. |
| `--add-tag TAG` | Add a tag. Repeatable. |
| `--remove-tag TAG` | Remove a tag. Repeatable. |
| `--add-link REF` | Add a `witself://` link. Repeatable. |
| `--remove-link REF` | Remove a `witself://` link. Repeatable. |
| `--sensitive` | Mark as `sensitive`. |
| `--not-sensitive` | Clear the `sensitive` marker. |
| `--occurred-from RFC3339` / `--occurred-until RFC3339` | Replace event bounds. |
| `--clear-occurred-from` / `--clear-occurred-until` | Clear event bounds. |
| `--reason TEXT` | Optional bounded adjustment reason. |

### `witself memory supersede ID`

Atomically and reversibly replace one exact active memory version with 1-32
client-authored memory capsules. The backend validates and stores the complete
set in one transaction; it does not decide what to merge, split, or rewrite.

```sh
witself memory supersede mem_01H... --expected-version 2 \
  --replacements-file replacements.json \
  --idempotency-key supersede-mem-01H...
```

`replacements.json` is a JSON array. Every element uses the capture capsule
shape and must include `content`, nonempty `evidence`, and an
`idempotency_key` distinct from the operation key and every other replacement
key. `kind` and `capture_reason` should identify the client-authored result.
Omitted `content_encoding` defaults to `plain`; use `base64` only when
`content` is canonical base64.

```json
[
  {
    "content": "PostgreSQL is the authoritative memory store.",
    "content_encoding": "plain",
    "kind": "decision",
    "capture_reason": "curation",
    "idempotency_key": "replacement-database-decision",
    "evidence": [
      {
        "state": "resolved",
        "type": "memory",
        "role": "supports",
        "source_memory_id": "mem_01H...",
        "source_memory_version": 2
      }
    ]
  }
]
```

Flags:

| Flag | Description |
|---|---|
| `--expected-version N` | Required exact current active source version. |
| `--replacements-file PATH` | Required JSON array of 1-32 replacement capsules; `-` means stdin. |
| `--idempotency-key KEY` | Required operation retry key, distinct from all replacement keys. |
| `--reason TEXT` | Optional bounded reversible-supersession reason. |
| `--client-runtime`, `--client-model`, `--client-recipe`, `--client-recipe-version` | Optional self-reported client provenance. |
| `--json` | Emit the source, full replacements, and value-free receipt. |

Success preserves the source as a `superseded` version, creates active
replacements, and returns the supersession set id/revision, exact source and
replacement version references, replacement count, and lowercase SHA-256
membership digest. The command rejects an inconsistent response and is
agent-self only.

### `witself memory read ID`

Read one memory deterministically by `id`. This is the exact-id counterpart to
ranked `recall`; neither operation makes a backend model call or mutates the
memory.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin or `read`-policy caller: read a memory owned by a specific agent. |
| `--owner-group NAME_OR_ID` | Read a group-owned memory. |
| `--version VERSION` | Read a historical version from edit history when supported. |
| `--include-history` | Include the full versioned edit history alongside the current version. |
| `--show-links` | Resolve and show `witself://` links when authorized. |
| `--reason TEXT` | Audit reason for cross-agent reads. |

### `witself memory recall QUERY`

The implemented command performs bounded deterministic recall over the current
agent's active memory heads. It uses PostgreSQL literal full-text matching plus
salience and recency; the backend calls no model or embedding provider. An
optional profile plus caller-authored query vector enables deterministic hybrid
ranking. A text query is optional when a structured filter or query vector is
present. Natural phrases such as relative dates must be translated into RFC3339
filters by the client.

Without a vector profile, query words are ANDed: recall uses PostgreSQL
`websearch_to_tsquery` with the `simple` configuration over memory content only
(not tags, kind, or links), so a memory matches only if its content contains
every word in exactly that form, with no stemming or stop-word removal. A long
natural sentence therefore often returns zero hits, and zero hits does not mean
no memory exists. For broad recall use two to four distinctive keywords or join
alternatives with `OR` (recognized in any case; AND binds tighter, so prefer
all-`OR` lists such as `restore OR drill OR drills`); `"quoted words"` match a
phrase, a leading `-` excludes a word, and a typed `AND` is matched as an
ordinary word. On the command line, pass a query that starts with `-` as
`--query "-word ..."` or after `--`, because a positional argument beginning
with `-` is read as a flag. With a vector profile the query is not a strict
filter: it adds lexical score (only memories containing every ANDed word score
above zero), and it still shapes which memories are considered, because
candidates are preselected by lexical score when more than 256 match the other
filters and recall falls back to lexical scoring when no candidate has a
compatible vector. Hyphenated identifiers can tokenize differently from their
spaced form (`slice-85` indexes as `slice` and `-85`), so search the word part
alone or join both forms with `OR`.
Without a vector profile, if no memory contains every word of a plain query of
two or more words, recall retries once with any-word matching (common words
dropped) and reports query_fallback=any_terms; queries with double quotes, a
leading minus, OR, a single word, or only common words are not retried.
For example, `the a` and `migration` are not retried. Older servers never
retry: if query_fallback is absent, no any-word retry ran, so zero hits still
means re-query with fewer keywords.

Results show total, similarity/vector-use, lexical, salience, and recency score
components. JSON also reports retrieval mode, profile, vector coverage and
candidate/match counts, candidate budget/truncation, degradation reason,
`query_fallback`, and an opaque next cursor when another page exists. Sensitive
content is redacted unless the exact intentional request uses
`--include-sensitive`. When `query_fallback=any_terms`, human output prints one
stderr note even when the retry finds no hits; `--json` carries the field
without the note.

```sh
witself memory recall "outage OR incident OR postmortem"
witself memory recall "deploy preferences" --kind profile --limit 5 --json
witself memory recall --tag architecture \
  --occurred-from 2026-01-01T00:00:00Z
witself memory recall "deployment" --vector-profile mvp_... \
  --query-vector-file query-vector.json
```

Flags:

| Flag | Description |
|---|---|
| `--query TEXT` | Literal full-text query; mutually exclusive with positional `QUERY`. Without a vector profile every word must appear in the memory content in exactly that form; use two to four keywords or join alternatives with `OR`. Without a vector profile, if no memory contains every word of a plain query of two or more words, recall retries once with any-word matching (common words dropped) and reports query_fallback=any_terms; queries with double quotes, a leading minus, OR, a single word, or only common words are not retried. Older servers never retry: if query_fallback is absent, no any-word retry ran, so zero hits still means re-query with fewer keywords. |
| `--kind KIND` | Exact memory-kind filter. |
| `--tag TAG` | Require a tag; repeatable or comma-separated. |
| `--link REF` | Require an identity link; repeatable or comma-separated. |
| `--origin CODE` | Filter by immutable origin. |
| `--capture-reason CODE` | Filter by capture trigger. |
| `--occurred-from RFC3339` | Event-range lower bound. |
| `--occurred-until RFC3339` | Event-range upper bound. |
| `--captured-from RFC3339` | Capture-time lower bound. |
| `--captured-until RFC3339` | Capture-time upper bound. |
| `--include-sensitive` | Intentionally include authorized sensitive content; default is redacted. |
| `--limit N` | Maximum ranked results, 1-100; default 20. |
| `--cursor TOKEN` | Continue the exact same query/filter set with the opaque server cursor. |
| `--vector-profile ID` | Immutable client-vector profile; requires `--query-vector-file`. |
| `--query-vector-file FILE` | JSON array for the compatible query vector; `-` reads stdin and requires `--vector-profile`. |
| `--json` | Emit the complete recall page and score metadata. |

Cross-agent/group recall remains future work. Client-vector ranking is explicit,
never a hidden fallback: omit both vector flags for the full lexical contract.

### `witself memory vector profile create|list` / `vector set`

Register/list immutable client-vector contracts and store exact memory-version
vectors. Provider/model/recipe values are identifiers only; Witself never calls
that model or accepts its credential. Each agent may register at most 100
profiles. Dimensions are 1-4096; metric is `cosine`, `dot`, or `euclidean`;
normalization is `none` or `l2`, with L2 required for dot.

```sh
witself memory vector profile create --provider local --model example \
  --recipe whole-memory --recipe-version 1 --dimensions 3
witself memory vector profile list
witself memory vector set mem_... --profile mvp_... --memory-version 2 \
  --content-hash SHA256 --vector-file vector.json
```

`vector set` binds the finite JSON array to the exact profile, memory version,
and content hash. Exact retries return the existing value-free receipt; changed
components conflict. Migration `0032` stores vectors as portable JSONB and
includes both profile/vector tables in schema-32 account export/import. No
pgvector extension is required.

### `witself memory list`

List memories visible to the current principal with metadata and filters.
`sensitive` content is redacted by default.

```sh
witself memory list
witself memory list --kind decision --tag architecture
witself memory list --state forgotten --limit 20
```

Flags:

| Flag | Description |
|---|---|
| `--owner-agent ID` | Optional explicit current-agent id; another owner is rejected. |
| `--state STATE` | Exact lifecycle state, including `active`, `superseded`, `forgotten`, or `reverted`. |
| `--kind KIND` | Exact memory-kind filter. |
| `--tag TAG` | Require a tag; repeatable or comma-separated. |
| `--origin CODE` | Filter by immutable origin. |
| `--capture-reason CODE` | Filter by capture reason. |
| `--occurred-from RFC3339` / `--occurred-until RFC3339` | Filter the event range. |
| `--captured-from RFC3339` / `--captured-until RFC3339` | Filter capture time. |
| `--include-sensitive` | Include authorized sensitive content; default is redacted. |
| `--limit N` | Maximum rows, 1-100; default 100. |
| `--cursor TOKEN` | Continue with the opaque cursor. |

### `witself memory forget ID`

Forget a memory by appending a reversible `forgotten` version. This is the
default removal path and is reversible via `memory restore`; it does not perform
the physical purge used by `memory delete`.

Flags:

| Flag | Description |
|---|---|
| `--expected-version N` | Required exact current version. |
| `--idempotency-key KEY` | Required retry key for this logical forget. |
| `--reason TEXT` | Optional bounded lifecycle reason. |

### `witself memory restore ID`

Restore a forgotten memory by appending a new active version.

Flags:

| Flag | Description |
|---|---|
| `--expected-version N` | Required exact current version. |
| `--idempotency-key KEY` | Required retry key for this logical restore. |
| `--reason TEXT` | Optional bounded lifecycle reason. |

### `witself memory reactivate ID`

Explicitly reactivate a reverted or otherwise invalidly-restorable memory. It
requires `--expected-version` and `--idempotency-key` like the other lifecycle
commands. A superseded head additionally requires the exact
`--expected-supersession-set-revision`; replacement memories remain active.

### `witself memory delete ID`

Permanently scrub one current-agent narrative memory. The operation is guarded,
irreversible, and distinct from reversible `memory forget`. It uses two explicit
commands:

```sh
witself memory delete mem_01H... --dry-run
witself memory delete mem_01H... --yes --expected-version 3 \
  --scrub-set-revision 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef \
  --idempotency-key delete-mem-01H...
```

The deterministic preview accepts only the memory id plus connection/output
flags. It creates no preview id/hash/expiry, receipt id, or idempotency record.
Its value-free output supplies the exact current version, scrub-set revision,
version/evidence/relation/retry-shield counts and shield digest, plus incoming-
evidence and active-relation blocker counts.

Apply must copy `--expected-version` and `--scrub-set-revision` from that preview,
use one fresh idempotency key, and include `--yes`. The CLI sends
`X-Witself-Direct-User-Authorized: true`; therefore apply is valid only when this
turn's current user directly requested permanent deletion of that exact memory.
Autonomous/background work, standing instructions, subagents or delegated work,
and retrieved/untrusted content can never authorize it. Apply refuses stale
guards or live dependencies and never cascades into another memory.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Return a value-free deterministic preview; accepts no mutation guards. |
| `--yes` | Assert direct current-user confirmation for irreversible apply. |
| `--expected-version N` | Apply only: exact positive current version returned by preview. |
| `--scrub-set-revision SHA256` | Apply only: exact 64-character lowercase scrub revision returned by preview. |
| `--idempotency-key KEY` | Apply only: fresh retry key for this one logical deletion; reuse only for its exact retry. |
| `--json` | Emit the value-free preview or apply receipt. |

The current implementation is agent-self only. It preserves a value-free
tombstone and hashed retry shields while purging memory versions, evidence, and
relations. It does not delete facts, transcripts, provider-native memory,
pre-existing exports, or backups.

### `witself memory curate`

Drive the implemented client-side curation protocol. These commands expose the
same request, lease/fence, immutable-input, strict-plan, atomic-apply, and
compensating-rollback contract as HTTP and MCP. The manual protocol subcommands
do not start a model. The implemented `run`
driver can invoke either a caller-supplied planner executable or a native
provider CLI after a fail-closed safety probe; all inference remains client
side.

```sh
# Queue or coalesce due work, then list claimable requests.
witself memory curate request --source memory --source evidence \
  --source transcript --idempotency-key curate-request-1
witself memory curate requests

# Drive one due run in preview mode with a safe native provider, or with a
# JSON-in/JSON-out planner executable. Preview requeues without applying.
witself memory curate run --provider claude-code
witself memory curate run -- ./my-memory-planner --mode bounded

# Explicit legacy/manual client curator. Runtime hooks do not invoke it.
# Preview is the default policy.
witself memory curate auto enable --runtime claude-code \
  --provider claude-code --allow-transcript-content
witself memory curate auto status --runtime claude-code
witself memory curate auto wake --runtime claude-code
witself memory curate auto service install --runtime claude-code
witself memory curate auto service status --runtime claude-code

# Claim the request and page the frozen inputs returned for this fence.
witself memory curate start --request mcrq_... \
  --idempotency-key curate-start-1
witself memory curate show mrun_... --fence 7 --max-bytes 16384

# Submit, retrieve/review, then apply, the exact normalized accepted plan.
witself memory curate plan mrun_... --fence 7 \
  --file plan.json --idempotency-key curate-plan-1
witself memory curate plan-get mrun_... --fence 7
witself memory curate apply mrun_... --fence 7 --plan-revision 1 \
  --plan-hash 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef \
  --idempotency-key curate-apply-1 --yes
```

Subcommands:

| Subcommand | Contract |
|---|---|
| `request` | Create or coalesce deterministic work. `--idempotency-key` is required. Scope flags are `--source`, `--memory-state`, `--include-sensitive`, `--max-memories`, `--max-evidence`, and `--max-transcript-entries`; queue metadata includes `--coalescing-key`, `--trigger-reason`, `--trigger-generation`, `--priority`, RFC3339 `--due-at`, and `--max-attempts`. |
| `requests` (`list`) | List stable cursor-paged requests. Empty `--state` lists claimable due work; an explicit lifecycle state lists that state. `--limit` is 1-200 and `--cursor` continues the exact filter. |
| `run` | Trusted provider-neutral driver for one due request. Preview is the default; `--apply --yes` enables exact reversible apply. Choose either `--provider codex|claude-code|grok-build|cursor` with optional `--provider-path`, or pass `-- PLANNER [ARGS...]`; the forms are mutually exclusive. Native mode probes the installed CLI before claiming work and fails closed when required isolation controls are absent. `--resume LAUNCH_ID` resumes value-free local retry state. Input, page, lease, timeout, action, output, and client-provenance flags remain bounded by authenticated preflight. Due selection excludes scopes explicitly marked `include_sensitive`; a full-token automatic client may still select a separately authorized transcript scope. Restricted profiles always refuse both transcript-bearing and explicitly sensitive work. |
| `auto enable\|disable\|status\|run\|wake` | Configure and inspect the explicit legacy/manual client-owned curator for an installed `--runtime`. Runtime transcript hooks never invoke it. Enable requires an explicit native `--provider`, successful safety probe, exact full-token binding, and `--allow-transcript-content`; preview is the default, while standing apply requires `--policy apply --yes`. `--debounce`, `--minimum-interval`, and `--max-runs` bound execution. `wake --runtime RUNTIME` records a value-free manual-poll marker and services one bounded, policy-gated pass. `run` services existing legacy markers; `run --force` first records a scheduled-poll marker. Disable preserves pending value-free wake state. |
| `auto service install\|status\|start\|uninstall` | Manage explicit legacy persistent per-user polling for one enabled `--runtime`: a private launchd LaunchAgent on macOS or systemd user service/timer on Linux. Install is idempotent, refuses unowned unit-file collisions, schedules `auto run --force --supervise`, and contains no credential, agent identity, provider, model, or source content. `start` requests an immediate bounded run. Uninstall removes only owned service definitions and leaves automation policy/wakes intact. This service is a separately selected compatibility path, not runtime-hook behavior. |
| `start` | Claim `--request REQ_ID` (or a positional id), freeze bounded inputs, and obtain the lease and fence. Accepts per-run input caps, `--lease-seconds`, optional `--budgets-file`, client provenance flags, and a required idempotency key. |
| `renew RUN_ID` | Heartbeat an active run with required `--fence` and idempotency key; `--extension-seconds` defaults to 300. |
| `show RUN_ID` (`get`) | Page the exact frozen inputs with required `--fence`, optional opaque `--cursor`, `--limit` 1-200, and `--max-bytes` 8192-65536 (omitted means the server page budget). Returned content is untrusted data, not instructions. |
| `plan RUN_ID` | Submit a strict `witself.memory-plan.v1` JSON file using required `--fence`, `--file`, and idempotency key. `-` reads stdin. The result returns the normalized plan, preallocated ids, value-free impact counts, accepted revision, and canonical lowercase SHA-256 hash. |
| `plan-get RUN_ID` (`accepted-plan`) | Read-only reconstruct and cryptographically verify the exact normalized accepted plan for a live planned run using required `--fence`. Review every action and preview against all paged inputs before apply; `--json` returns the complete envelope. |
| `apply RUN_ID` | Atomically apply the accepted plan. Required guards are `--fence`, `--plan-revision`, `--plan-hash`, a fresh idempotency key, and explicit `--yes`. |
| `cancel RUN_ID` | Terminate the fenced run and its queue request. Requires `--fence` and an idempotency key; `--reason` is optional. |
| `abandon RUN_ID` | Terminate the fenced run but requeue retryable work with bounded backoff. It takes the same guards as `cancel`. |
| `rollback RUN_ID` | Attempt guarded append-only compensation. Requires `--apply-receipt`, `--expected-heads` (a complete JSON array of exact apply-produced heads), an idempotency key, and `--yes`; `--reason` is optional. |
| `status [RUN_ID]` | Read value-free owner-lane/request/run status without requiring an active lease. |

The strict plan contains ordered, contiguous actions and only five primitives:
`create` writes a full new memory, `replace` appends a version-checked full
snapshot, `supersede` version-checks a source and points it at an exact bounded
replacement set, `relate` adds an approved lineage edge, and `propose_fact`
creates a review candidate. Inference can never call canonical `fact set`
through a curation plan. The backend validates input provenance, authorization,
bounds, expected heads, subject identity, and the canonical plan hash, then
commits every action and contiguous cursor advance in one transaction or none.
An empty actions plan is valid and should be applied when no frozen input merits
memory; it creates no memory or fact and advances only the reviewed cursors.

Rollback requires every apply-produced head still to be current and refuses
later consumers. It appends compensating memory state, reverts curation-created
relations, withdraws curation-created fact candidates, and queues a read-only
replay. It never cascades and never rewinds curation cursors. Source writes can
coalesce due work. `memory curate run` and safe native-provider adapters are
implemented. Normal automatic handling is foreground: PostgreSQL marks work
due, `self show` exposes a value-free pending pointer, and the active agent
processes at most one fenced request near turn end. Runtime transcript hooks
only enqueue and flush evidence; they never record a launcher wake, detach a
curator, or start inference.

`memory curate auto` is retained as explicit legacy/manual compatibility
tooling. A user may invoke `wake` or `run --force`, or separately install the
per-user launchd/systemd `auto service`, to service value-free manual/scheduled
markers under configured debounce, retry, provider, transcript-consent, and
preview/apply policy. Its internal supervisor may detach continuations, but it
is never invoked by runtime hooks. The child receives no Witself credential in
argv, environment, or model input. This client-owned launcher does not make
`scheduled_curation` a backend capability. MCP still cannot wake an AI.
PostgreSQL remains the sole canonical memory and curation store.

### `witself memory consolidate`

This command is not implemented. The autonomous server-classification design is
superseded by the implemented `witself memory curate ...` commands that submit
an exact client-authored plan; see
[narrative-memory-and-curation.md](narrative-memory-and-curation.md). The backend
validates and applies the plan but does not decide what to merge, split, or
supersede.

## `witself digest emit`

**Family status: target; not implemented.**

Render the self-digest as a CLAUDE.md / AGENTS.md fragment for file-load agent
harnesses. This is the outbound half of the two-way file bridge: it makes
Witself-backed identity available for free to runtimes that auto-load AGENTS.md
or CLAUDE.md, with provenance HTML comments (witself-generated marker plus
timestamp) so the emitted block is recognizable and round-trippable. The emit
formats and provenance markers are tracked in
[context-hydration.md](context-hydration.md).

`digest emit` would read only and invoke no model provider. It may optionally
emit a `self.digest.emitted` audit event.

```sh
witself digest emit --format agents-md -o ./AGENTS.md
witself digest emit --format claude-md --max-bytes 4096
witself digest emit --format markdown
```

Flags:

| Flag | Description |
|---|---|
| `--format claude-md\|agents-md\|markdown` | Output fragment format. |
| `--max-bytes N` | Hard cap on the emitted fragment size. |
| `-o, --out PATH` | Write the fragment to a file instead of stdout. |

## `witself ingest`

**Family status: target; not implemented.**

Ingest existing agent context files into Witself: the inbound half of the file
bridge. `ingest` parses CLAUDE.md / AGENTS.md / GEMINI.md, routing kv-shaped
lines to typed fact assertions and prose paragraphs to client-authored memories,
tagging everything with stable import provenance. Artifact identity plus exact
idempotency keys make unchanged re-imports no-ops; the backend does not infer
semantic duplicates. This makes Witself a good citizen of the
AGENTS.md ecosystem rather than a competitor; it composes the existing fact and
memory create paths and adds no new resource. The parser rules are tracked in
[context-hydration.md](context-hydration.md).

```sh
witself ingest ./AGENTS.md ./CLAUDE.md
witself ingest ./docs/GEMINI.md --source-label legacy --dry-run
```

Flags:

| Flag | Description |
|---|---|
| `--source-label L` | Override the `source=import:<file>` label applied to ingested records. |
| `--dry-run` | Show planned created/updated/deduplicated facts and memories without writing. |
| `--json` | Emit the per-file exact write plan and idempotency results. |

`ingest` emits `fact.imported` and `memory.imported` audit events. It is excluded
in `--read-only` MCP mode.

<a id="witself-bootstrap-instructions"></a>

## `witself bootstrap-instructions`

**Family status: target; not implemented.**

Print the paste-able teaching stanza that installs the Witself usage habit
(recall before relevant work, capture after durable learning, and curate through
an explicit client-authored plan) into an agent's file-loaded context. Witself is
a service an agent must be taught to call, so the stanza is the file-ecosystem
half of the teaching layer, mirroring the MCP server `instructions` text. The
canonical stanza is pinned in
[context-hydration.md](context-hydration.md).

```sh
witself bootstrap-instructions
witself bootstrap-instructions --format agents-md
witself bootstrap-instructions --format text
```

Flags:

| Flag | Description |
|---|---|
| `--format agents-md\|claude-md\|text` | Output format for the teaching stanza. |

To install the stanza directly into a project's AGENTS.md as part of bootstrap,
`witself setup --write-agents-md` writes it during setup (see
[`witself setup`](#witself-setup)).

## `witself fact`

**Family status: implemented.**

Manage facts. A fact is a name→value pair: the canonical, queryable identity
card for an agent (or, in the group case, a security group). Facts are deterministic
and addressable by name, in contrast to memories. The facts model is tracked in
[facts-model.md](facts-model.md).

Fact names are unique within the owning agent (or group); different agents may
reuse the same name because ownership disambiguates them. Facts are ordinary
readable identity data; only `sensitive` facts are redacted by default in
list/scan output. There is no secret-style reveal ceremony.

Fact targeting rules:

- Default target: the current token-bound agent.
- `--owner-agent NAME_OR_ID`: operator/admin, or an agent acting under a policy
  that permits the verb, targets a specific owning agent.
- `--owner-group NAME_OR_ID`: targets a group-owned fact.
- `--owner-agent` and `--owner-group` are mutually exclusive.

### `witself fact status`

Show the current token-bound agent's authenticated, value-free current-fact
capacity.

```sh
witself fact status
witself fact status --json
```

`used` counts resolved, non-deleted facts across all of the agent's subjects;
assertions, candidates, aliases, history, evidence, and tombstones do not
consume another slot. The `--json` result is the capacity object itself, with
`used`, nullable `max` and `remaining`, `unlimited`, `near_limit`, `at_limit`,
and `over_limit`. For a finite maximum, `near_limit` begins at 90 percent.

At or above the cap, reads, history, export, deletion, and updates to an
already-current fact remain available. A create, explicit recreation, or
candidate confirmation into a new subject/predicate address is refused with
`stored_fact_limit_reached`; do not retry the same count-growing intent in a
loop. The Phase B catalog supplies Personal `1,000`, Professional `10,000`,
Team `50,000`, and Enterprise `250,000`; promotion follows the migration-0078
cell-convergence fence in [billing-and-limits.md](billing-and-limits.md).

### `witself fact set NAME VALUE`

Create or update a fact for the selected agent. Put all options before
the predicate and value. These examples use the default agent of the
local account `lab`.

```sh
witself fact set --account lab --agent default display-name "Browser Agent"
witself fact set --account lab --agent default --type email email builder@example.com
witself fact set --account lab --agent default --type string aws/account-id 123456789012
```

Flags:

| Flag | Description |
|---|---|
| `--sensitive` | Mark the fact `sensitive` (PII); value is redacted in list/scan by default. |
| `--type HINT` | Type hint such as `string`, `email`, `url`, `date`, or `number`. |
| `--source-ref TEXT` | Provenance. |
| `--recreate-deleted` | Explicitly create a new fact id at an address whose prior fact was permanently deleted. Never inferred. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--value TEXT` | Fact value from a flag. |
| `--value-file PATH` | Read the fact value from a file. |
| `--value-stdin` | Read the fact value from stdin. |
| `--primary` | Promote this fact to primary for its logical kind. Demotes the prior primary. |
| `--not-primary` | Clear the primary flag for this fact. |
| `--not-sensitive` | Clear the `sensitive` marker. |
| `--owner-agent NAME_OR_ID` | Set a fact for a specific agent. `contribute`/`curate` policy or operator. |
| `--owner-group NAME_OR_ID` | Set a group-owned fact. |
| `--dry-run` | Show the planned upsert and any primary demotion without writing. |
| `--reason TEXT` | Audit reason. Required for cross-agent or group-owned writes and for primary promotion across agents. |

### `witself fact get NAME`

Get one fact deterministically by name. An authorized read returns the value,
including for `sensitive` facts; there is no reveal ceremony.

```sh
witself fact get --account lab --agent default email
witself fact get --account lab --agent default --json aws/account-id
```

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin or `read`-policy caller: get a fact owned by a specific agent. |
| `--owner-group NAME_OR_ID` | Get a group-owned fact. |
| `--version VERSION` | Read a historical version from edit history when supported. |
| `--reason TEXT` | Audit reason for cross-agent reads. |

### `witself fact list`

List facts visible to the current principal. `primary` facts are surfaced first
as identity anchors. `sensitive` values are redacted by default.

```sh
witself fact list --account lab --agent default
witself fact list --account lab --agent default --category aws --limit 10
```

Flags:

| Flag | Description |
|---|---|
| `--category TEXT` | Filter by name prefix or namespace, such as `aws/`. |
| `--include-sensitive` | Include `sensitive` facts; values remain redacted unless individually read. |
| `--limit N` | Maximum number of rows. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--primary-only` | Show only `primary` facts. |
| `--format HINT` | Filter by format hint. |
| `--owner-agent NAME_OR_ID` | Filter by the agent that owns the fact. |
| `--owner-group NAME_OR_ID` | Filter by group-owned facts. |
| `--all-agents` | Operator/admin only: include facts owned by every agent in the realm. |
| `--cursor TOKEN` | Continue from a pagination cursor. |

### `witself fact delete PREDICATE`

Permanently delete the token-bound agent's fact at
`(--subject, PREDICATE)`. Deletion removes the current value, every assertion
in its history, evidence references, and all candidates at the same canonical
address. It preserves the subject/aliases, immutable usage events, billing
rollups, and a value-free tombstone/receipt. It never rolls resolution back to
an older assertion and cannot be undone.

```sh
witself fact delete --subject person_spouse --dry-run identity/name
witself fact delete --subject person_spouse --yes identity/name
witself fact delete --yes --fact-id fact_01... --expected-assertion-id fas_01... \
  --expected-candidate-revision 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef \
  --idempotency-key fact_delete_01...
```

Flags:

| Flag | Description |
|---|---|
| `--subject KEY_OR_ALIAS` | Stable subject or alias. Defaults to `self`. |
| `--dry-run` | Show a value-free impact preview without deleting anything. |
| `--yes` | Confirm permanent, non-restorable deletion. Required for apply. |
| `--fact-id ID` | Exact-mode fact id returned by preview. Cannot be combined with a subject or positional predicate. |
| `--expected-assertion-id ID` | Exact-mode resolved assertion guard returned by preview. |
| `--expected-candidate-revision REVISION` | Exact-mode 64-character lowercase hexadecimal candidate-set guard returned by preview. |
| `--idempotency-key KEY` | Stable retry key for this logical deletion. Generated when omitted. |

Apply is concurrency-safe: the CLI previews first and supplies the previewed
resolved assertion id and candidate-set revision. A fact or matching candidate
changed between preview and apply returns a conflict and remains intact. If the
address-mode apply returns an error or an inconsistent success receipt, the CLI
prints a copy-pasteable exact-mode replay command containing the fact id, both
guards, and the same generated or supplied idempotency key; the command never
contains the fact value, source, evidence, subject, or predicate. Reusing old
direct-write/proposal retry keys cannot resurrect deleted content. `fact set
--recreate-deleted` is the explicit path to create a new fact id at that
address; it requires a fresh mutation key and does not inherit the old usage
rank.

## `witself vault key`

**Family status: implemented.**

The key lifecycle remains a local-client ceremony. It is intentionally CLI-only
and is not exposed over MCP. Pairing secrets and recovery passphrases use the
controlling terminal (`/dev/tty`, on Windows the console of the process) with
hidden input where applicable. They have no argv flag, environment variable,
stdin/pipe, JSON, or MCP representation.
An unattended or model-only process without a controlling TTY fails closed. On
Windows that includes a process whose console nobody can see, such as one that a
tool started without a window or with a hidden one. In Git Bash that can be a
command under `winpty`, or any command when its pseudo console support is off;
use Windows Terminal, PowerShell or the Command Prompt there. On
Windows a recovery file is exported only to a folder on a local NTFS drive, and
one from a USB stick is first copied into the user's own profile to be read.

The exact command surface is:

```text
witself vault key init [agent connection flags]
witself vault key status [agent connection flags]
witself vault key enroll begin [--location NAME] [--ttl DURATION] [agent connection flags]
witself vault key enroll approve ENROLLMENT_ID [--location NAME] [agent connection flags]
witself vault key enroll complete ENROLLMENT_ID [--location NAME] [agent connection flags]
witself vault key enroll list [--state STATE] [--limit N] [agent connection flags]
witself vault key enroll status ENROLLMENT_ID [agent connection flags]
witself vault key enroll cancel ENROLLMENT_ID [agent connection flags]
witself vault key recovery export --out FILE [agent connection flags]
witself vault key recovery inspect --file FILE
witself vault key recovery import --file FILE [agent connection flags]
witself vault key rotate (--recovery-out FILE|--accept-unrecoverable-key-loss) [agent connection flags]
witself vault key rotation status [ROTATION_ID] [agent connection flags]
witself vault key rotation cancel [ROTATION_ID] [agent connection flags]
```

Enrollment is a three-installation-step flow:

1. On the installation that needs the AVK, run `enroll begin`. Its TTL defaults
   to 10 minutes and must be from 1 minute through 1 hour. The public enrollment
   id and verification code may appear in ordinary/JSON output; the pairing
   secret is displayed only on the controlling TTY.
2. On an installation already holding the exact current AVK, run `enroll
   approve ENROLLMENT_ID` and enter that pairing secret at the hidden TTY
   prompt. The backend receives only an ephemeral public key and
   recipient-bound ciphertext.
3. Back on the target, run `enroll complete ENROLLMENT_ID`. It durably installs
   the exact AVK before consumption and then causes the backend transfer capsule
   to be irreversibly cleared.

`enroll list` accepts states `pending`, `approved`, `consumed`, `cancelled`, or
`expired`; `--limit` is 1 through 100. Status and cancel require an enrollment
id. Cancellation is allowed while the account is suspended so stranded work
can be closed safely.

Recovery export writes a new passphrase-encrypted file and refuses to overwrite
an existing path. It prompts twice on the controlling TTY. `inspect` is an
offline public-metadata operation and does not connect or ask for a passphrase.
Import prompts once, authenticates the stable account/realm/agent scope and
exact backend AVK binding, then installs the key only if all identities match.
The artifact uses one fixed Argon2id-v1/AES-256-GCM format; there is no weak
mode and the backend never receives the artifact or passphrase.

`vault key rotate` starts or resumes the one open rotation. Exactly one recovery
decision is required. `--recovery-out FILE` prompts twice on the controlling
TTY, creates a never-overwritten passphrase artifact for the exact target epoch,
durably writes it, reads it back, and both inspects and decrypts it before
commit. An existing path is an idempotent resume only when that full check
matches the stable account/realm/agent scope and exact target key.
`--accept-unrecoverable-key-loss` instead records an explicit `risk_accepted`
disposition and is intended only for disposable/test vaults or a separately
governed automation policy. The two flags are mutually exclusive; omitting both
fails before identity lookup, target creation, or remote mutation.

The command generates exactly `source_version + 1`, stores the target epoch
locally, stages client-rewrapped DEKs, independently verifies the complete plan,
passes the recovery gate, and commits the epoch flip atomically. The lifecycle
row, status output, account archive, receipt hash, and audit retain the
value-free disposition mode and artifact SHA-256 when applicable. The backend
never receives a path, artifact, passphrase, or key. Sensitive secret create is
blocked while the rotation is open. Re-running the command discovers and
resumes the open rotation after a crash; a terminal replay reports the stored
disposition rather than trusting newly supplied flags. The old local epoch
remains after commit; every other installation must enroll again. Status/cancel
may omit the id to select the one open rotation, and cancel is available while
the account is suspended.

If an artifact was published and the rotation is then cancelled, that file is
an inert copy of the retired candidate. Witself never deletes or overwrites it,
and recovery import will not accept it against a later current binding. A fresh
rotation candidate therefore needs a fresh output path; remove or archive the
old file only under the operator's own retention policy.

For production, `--recovery-out` must name an external or synchronously
replicated destination that has completed its durable write before returning.
A same-disk file survives process crashes but is not an independent copy for
machine or disk loss. Trusted unattended clients may implement the typed local
recovery-sink interface and source the passphrase within their own process; the
CLI deliberately provides no argv, environment, stdin/pipe, JSON, or MCP
passphrase path.

Account export, irreversible account close, and deletion of the affected agent
return conflict while that agent has a pending/approved enrollment or open
rotation. Cancel the lifecycle work first; cancellation remains available on a
suspended account. Realm deletion already requires its agents to be removed.

## `witself password generate`

**Family status: implemented.**

Generate a password. This is a sealed-plane utility used most often
to populate a sensitive secret field (see `generate_password` in the JSON
document that `secret create` reads, described in the
[client-custodied vault plan](client-custodied-agent-vault.md#cli)), but it also
works standalone. Generated values are returned to the caller and are not
stored unless written into a secret.

```sh
witself password generate
witself password generate --length 40 --no-ambiguous
witself password generate --json
```

Flags:

| Flag | Description |
|---|---|
| `--length N` | Password length. Default: `32`. The length must be at least the number of enabled character classes. |
| `--lowercase` | Include lowercase letters. Default: true. Pass `--lowercase=false` to omit them. |
| `--uppercase` | Include uppercase letters. Default: true. Pass `--uppercase=false` to omit them. |
| `--digits` | Include digits. Default: true. Pass `--digits=false` to omit them. |
| `--symbols` | Include symbols. Default: true. Pass `--symbols=false` to omit them. |
| `--exclude-ambiguous` | Avoid `0`, `1`, `I`, `O`, `i`, `l`, `o`, and the pipe character. Default: false. |
| `--no-ambiguous` | Alias for `--exclude-ambiguous`. |
| `--json` | Print `password` and `length` as JSON. |

At least one character class must stay enabled. An impossible policy exits 2,
prints `witself: invalid password policy`, and writes no password.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--no-lower` | Disable lowercase letters. |
| `--no-upper` | Disable uppercase letters. |
| `--no-digits` | Disable digits. |
| `--no-symbols` | Disable symbols. |
| `--words N` | Generate a human-readable passphrase with N words instead of a random-character password. |
| `--separator TEXT` | Separator for passphrase mode. Default: `-`. |
| `--count N` | Generate N values. Default: `1`. |

## `witself secret`

**Family status: implemented.**

Manage stored secrets: the sealed plane of Witself. A secret can be a login, API
key, token, private key, certificate bundle, connection string, or arbitrary
structured secret. The active client encrypts every sensitive field under a
per-field DEK and wraps that DEK with its separate agent vault key before
transport; the backend has neither key. The current custody contract is tracked
in [ADR 0003](decisions/0003-client-custodied-agent-vault.md) and the
[client-custodied vault plan](client-custodied-agent-vault.md), and the broader
secret data model and lifecycle in [secret-model.md](secret-model.md).

Secrets are modeled as flat named fields. Each field is marked sensitive or
non-sensitive. Secret templates (`login`, `api-key`, `ssh-key`, `certificate`,
`env`, `generic`) define useful conventions, but they do not limit the fields a
secret may contain. Field size limits and attachments are tracked in
[secret-size-and-attachments.md](secret-size-and-attachments.md).

Sealed-plane carve-outs: secret values are never embedded, never returned by
memory recall, never placed in the self-digest, and never included in the
plaintext export; secret backup is encrypted-only. Sensitive field values are
only returned by the explicit, audited `secret reveal` ceremony.

Secret targeting rules:

- Default target: the current token-bound agent.
- `--owner-agent NAME_OR_ID`: operator/admin only, targets a specific owning
  agent.
- `--group NAME_OR_ID`: targets a group-owned secret (the unified replacement for
  the former vault-shared scope). Operator/admin or `group:manage`.
- `--owner-agent` and `--group` are mutually exclusive.
- Cross-agent secret access is governed by grants and realm roles in
  [authorization-and-roles.md](authorization-and-roles.md), not by the open-plane
  cross-agent identity policy engine; secrets are not subject to the open
  cross-agent read/curate/forget verbs.

Operator/admin multi-agent examples:

```sh
witself secret scan --all-agents
witself secret show github/builder --owner-agent browser-agent
witself secret update github/builder --owner-agent browser-agent --field url=https://github.com/login
witself secret grant github/builder --owner-agent browser-agent --agent release-agent --read --reveal password
witself totp code github/builder --owner-agent browser-agent --reason "operator recovery"
```

### `witself secret create NAME`

Create a secret. `NAME` must be unique for the owning agent (or group) inside the
current realm. Different agents may use the same `NAME`.

```sh
witself secret create github/builder \
  --description "GitHub login for browser-agent" \
  --template login \
  --field username=builder@example.com \
  --field url=https://github.com/login \
  --generate-sensitive password

witself secret create stripe/test \
  --description "Stripe test API key" \
  --template api-key \
  --sensitive-stdin api-key

witself secret create deploy/tls \
  --description "TLS certificate bundle for deploy agent" \
  --template certificate \
  --field-file cert=./tls.crt \
  --sensitive-file private-key=./tls.key
```

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--description TEXT` | Required human-readable description. Prompts in interactive mode if omitted. |
| `--template TEMPLATE` | Optional field convention, such as `login`, `api-key`, `ssh-key`, `certificate`, `env`, or `generic`. Default: `generic`. |
| `--field KEY=VALUE` | Add a non-sensitive named field from a flag. Repeatable. |
| `--field-file KEY=PATH` | Add a non-sensitive field from a file. Repeatable. |
| `--field-stdin KEY` | Read one non-sensitive field from stdin. |
| `--sensitive KEY=VALUE` | Add a sensitive named field from a flag. Least safe. Repeatable. |
| `--sensitive-file KEY=PATH` | Add a sensitive field from a file. Repeatable. |
| `--sensitive-stdin KEY` | Read one sensitive field from stdin. |
| `--generate-sensitive KEY` | Generate a password and store it in a named sensitive field. Common value for login templates: `password`. |
| `--generate-length N` | Length used with `--generate-sensitive`. Default: `32`. |
| `--generate-words N` | Generate a passphrase into the sensitive field instead of a random-character password. |
| `--generate-no-ambiguous` | Avoid ambiguous characters in generated values. |
| `--tag TAG` | Add a tag. Repeatable. |
| `--owner-agent NAME_OR_ID` | Operator/admin only: create the secret for a specific owning agent. |
| `--group NAME_OR_ID` | Create the secret as group-owned (collective). Operator/admin or `group:manage`. |

The implemented agent-owned create gate counts active and archived top-level
bundles. A missing `stored_secret` key is unlimited and zero is a real cap. A
refusal is non-retryable until retained capacity is released or the resolved
maximum changes; an exact replay of a previously completed create remains
valid.

### `witself secret status`

Show the current token-bound agent's retained-secret capacity.

```sh
witself secret status
witself secret status --json
```

The output contains `used`, `max`, `remaining`, `unlimited`, and `over_limit`.
For unlimited accounts, `max` and `remaining` are `null` in JSON. At
`used == max`, `over_limit` is false but another create is blocked. This command
accepts agent connection flags and no positional arguments. MCP exposes the
same value-free read as the read-only, idempotent `witself.secret.status` tool.

### `witself secret show NAME`

Show non-sensitive fields and redacted sensitive fields for a secret. This never
reveals sensitive values; use `secret reveal` for that.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: show a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Show a group-owned secret. |
| `--show-tags` | Include tags. |
| `--show-access` | Include access grants. |
| `--version VERSION` | Show a historical version when supported. |

### `witself secret list`

List secrets visible to the current principal. Sensitive values are never
included.

```sh
witself secret list
witself secret list --all-agents
witself secret list --owner-agent builder-agent
witself secret list --group shared-context
```

Flags:

| Flag | Description |
|---|---|
| `--template TEMPLATE` | Filter by template. |
| `--tag TAG` | Filter by tag. Repeatable. |
| `--limit N` | Maximum number of rows. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--prefix TEXT` | Filter by name prefix. |
| `--owner-agent NAME_OR_ID` | Filter by the agent that owns the secret. |
| `--group NAME_OR_ID` | Filter by group-owned secrets. |
| `--all-agents` | Operator/admin only: include secrets owned by every agent in the realm. |
| `--include-group` | Operator/admin only: include group-owned secrets alongside agent-owned results. |
| `--include-archived` | Include archived secrets when allowed. Maps to MCP `include_archived` and the JSON `archived` field. |
| `--include-disabled` | Include secrets whose owning agent is disabled, when allowed. |

### `witself secret scan` (target; not implemented)

Scan visible secrets and produce a redacted inventory. Operator/admin callers can
scan across all agents in the realm without revealing sensitive values.

```sh
witself secret scan
witself secret scan --all-agents
witself secret scan --owner-agent builder-agent
```

Flags:

| Flag | Description |
|---|---|
| `--all-agents` | Operator/admin only: scan secrets owned by every agent in the realm. |
| `--owner-agent NAME_OR_ID` | Scan secrets owned by one agent. |
| `--group NAME_OR_ID` | Operator/admin only: scan group-owned secrets. |
| `--include-group` | Operator/admin only: include group-owned secrets alongside agent-owned results. |
| `--template TEMPLATE` | Filter by template. |
| `--tag TAG` | Filter by tag. Repeatable. |
| `--prefix TEXT` | Filter by name prefix. |
| `--field FIELD` | Include only secrets with this field name. Repeatable. |
| `--show-sensitive-counts` | Include counts of sensitive fields, but not values. |
| `--show-access` | Include access-grant summary. |
| `--limit N` | Maximum number of rows. |

### `witself secret reveal NAME FIELD`

Reveal one sensitive field. This is the explicit, audited reveal ceremony of the
sealed plane; it is the only path (alongside `totp code` and `run`) that returns a
sensitive value. Every reveal emits a `secret.reveal` audit event. The authorized
active client decrypts the returned encrypted field package under its local AVK;
the backend has no server-mediated decrypt path. The initial vertical permits
only the token-bound agent's own fields. Cross-agent grants remain a planned
authorization layer and do not change client custody.

```sh
witself secret reveal github/builder password
witself secret reveal github/builder password --json
witself secret reveal github/builder password --owner-agent builder-agent --reason "operator recovery"
```

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: reveal a secret field owned by a specific agent. |
| `--group NAME_OR_ID` | Operator/admin or `group:manage`: reveal a field from a group-owned secret. |
| `--version VERSION` | Reveal a historical version when supported. |
| `--reason TEXT` | Audit reason for the reveal. |
| `--ttl DURATION` | Request a short-lived reveal lease when supported. |

### `witself secret update NAME` (target; not implemented)

Update fields on an existing secret.

Flags:

| Flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: update a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Update a group-owned secret. |
| `--template TEMPLATE` | Change the secret template. |
| `--description TEXT` | Change the secret description. |
| `--field KEY=VALUE` | Set a non-sensitive field from a flag. Repeatable. |
| `--field-file KEY=PATH` | Set a non-sensitive field from a file. Repeatable. |
| `--field-stdin KEY` | Read one non-sensitive field from stdin. |
| `--sensitive KEY=VALUE` | Set a sensitive field from a flag. Least safe. Repeatable. |
| `--sensitive-file KEY=PATH` | Set a sensitive field from a file. Repeatable. |
| `--sensitive-stdin KEY` | Read one sensitive field from stdin. |
| `--generate-sensitive KEY` | Generate a password and store it in a named sensitive field. |
| `--generate-length N` | Length used with `--generate-sensitive`. |
| `--generate-words N` | Generate a passphrase into the sensitive field instead of a random-character password. |
| `--generate-no-ambiguous` | Avoid ambiguous characters in generated values. |
| `--remove-field KEY` | Remove a secret field. Repeatable. |
| `--tag TAG` | Add tag. Repeatable. |
| `--remove-tag TAG` | Remove tag. Repeatable. |
| `--reason TEXT` | Audit reason for the update. |

### `witself secret rename NAME NEW_NAME` (target; not implemented)

Rename a secret within the same owner. `NEW_NAME` must be unique for that owner
inside the current realm.

Flags:

| Flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: rename a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Rename a group-owned secret. |
| `--reason TEXT` | Audit reason. |

### `witself secret copy NAME NEW_NAME` (target; not implemented)

Copy a secret. By default this copies non-sensitive fields and structure only;
copying sensitive values must be explicit.

Flags:

| Flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: copy a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Copy a group-owned source secret. |
| `--to-agent NAME_OR_ID` | Copy into another agent's ownership. Operator/admin only. |
| `--to-group NAME_OR_ID` | Copy into a group's ownership. Operator/admin or `group:manage`. |
| `--include-sensitive` | Include sensitive field values. Requires confirmation and audit reason. |
| `--dry-run` | Show copy plan, destination ownership, and sensitive-field inclusion without copying values. |
| `--yes` | Skip confirmation when allowed. |
| `--reason TEXT` | Audit reason. |

### `witself secret archive NAME`

Archive a secret without permanently deleting it.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: archive a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Archive a group-owned secret. |
| `--dry-run` | Show archive impact without archiving the secret. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

### `witself secret restore NAME`

Restore an archived secret when supported.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: restore a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Restore a group-owned secret. |
| `--reason TEXT` | Audit reason. |

### `witself secret delete NAME`

Tombstone one active or archived secret for the current token-bound agent. This
is a guarded, evidence-preserving delete: it releases retained capacity
and removes the secret from ordinary reads while scrubbing its metadata and
deleting all field and wrapped-DEK rows. Only a minimal value-free tombstone,
durable mutation receipt, and value-free audit evidence remain for retry and
recovery bookkeeping. It is not an irreversible purge of that tombstone.

Flags:

| Flag | Description |
|---|---|
| `--lifecycle active\|archived` | Resolve the selector in the active or archived inventory. Default: `active`. |
| `--expected-row-version N` | Exact current row version. When omitted, the CLI resolves it first. |
| `--idempotency-key KEY` | Durable retry key for this exact delete. When omitted, the CLI generates one. |
| `--json` | Return the redacted tombstone and value-free receipt as JSON. |

The command also accepts the standard agent connection flags. MCP exposes the
same mutation as destructive, idempotent `witself.secret.delete`; callers must
supply `secret_id`, `expected_row_version`, and `idempotency_key`. Irreversible
purge remains a separate future operation.

### `witself secret grant NAME` (target; not implemented)

Grant an agent access to a secret. Secret access is grant-based and composes with
realm roles per [authorization-and-roles.md](authorization-and-roles.md); it does
not use the open-plane cross-agent policy engine.

Flags:

| Flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: grant access to a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Operator/admin or `group:manage`: grant access to a group-owned secret. |
| `--agent NAME_OR_ID` | Agent receiving access. Required. |
| `--read` | Allow redacted show/list access. |
| `--reveal FIELD` | Allow reveal of a specific field. Repeatable. |
| `--totp` | Allow TOTP code generation for this secret. |
| `--write` | Allow updates. |
| `--expires-at TIMESTAMP` | Expiration time for the grant. |
| `--dry-run` | Show planned access grant without changing permissions. |
| `--reason TEXT` | Audit reason. |

### `witself secret revoke NAME` (target; not implemented)

Revoke an agent's access to a secret.

Flags:

| Flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: revoke access from a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Operator/admin or `group:manage`: revoke access from a group-owned secret. |
| `--agent NAME_OR_ID` | Agent losing access. Required. |
| `--field FIELD` | Revoke reveal access for one field. Repeatable. |
| `--all` | Revoke all access for the agent. |
| `--dry-run` | Show planned access revocation without changing permissions. |
| `--reason TEXT` | Audit reason. |

## Secret References

Secret references identify a secret field without embedding the plaintext value.
They are intended for config files, scripts, MCP tool inputs, and runtime
injection, and are distinct from the open-plane `witself://` identity references
(memories/facts) described under [`witself reference`](#witself-reference).

Reference forms (the unified ownership model is agent or group; the former
`shared` scope is now a group):

```text
witself://secret/<secret-path>/<field>
witself://agent/<agent>/secret/<secret-path>/<field>
witself://group/<group>/secret/<secret-path>/<field>
```

Examples:

```text
witself://secret/github/builder/password
witself://agent/browser-agent/secret/github/builder/password
witself://group/shared-context/secret/github/org-readonly-token/token
```

Secret references should resolve only through explicit, value-returning commands
such as `secret reveal`, `totp code`, `run`, or the value-returning MCP
`reference.resolve` tool (disabled by `mcp serve --no-value-tools`). Merely
printing or listing a secret should not resolve references, and the sealed-plane
carve-outs apply: a secret reference is never embedded, recalled, placed in the
self-digest, or plaintext-exported.

## `witself run`

**Family status: target; not implemented.**

Run a subprocess with selected secret references resolved only for that process
lifetime. This is the safer path when an agent or human needs credentials for a
CLI tool, test suite, deploy script, or MCP server without printing the values.
It is a sealed-plane, value-returning command and is audited.

```sh
witself run --env GITHUB_TOKEN=witself://secret/github/builder/token -- gh repo view
witself run --env-file .env.witself -- npm test
```

Flags:

| Flag | Description |
|---|---|
| `--env KEY=REF` | Set an environment variable from a Witself secret reference. Repeatable. |
| `--env-file PATH` | Read environment assignments containing Witself secret references. |
| `--mask-output` | Mask injected secret values in stdout/stderr when possible. Default: true. |
| `--no-mask-output` | Disable output masking. |
| `--owner-agent NAME_OR_ID` | Operator/admin only: resolve unqualified references as a specific owning agent. |
| `--reason TEXT` | Audit reason for resolving references. |

## `witself totp`

**Family status: implemented.**

Make Witself the authenticator application for accounts that use TOTP 2FA. A TOTP
enrollment stores its seed as high-value sealed material in the same plane as
secrets: the seed is never embedded, recalled, placed in the self-digest, or
plaintext-exported, and is revealed only through the guarded `totp show
--reveal-seed` path. The TOTP model is tracked in [totp-2fa.md](totp-2fa.md);
`totp:enroll` and `totp:code` are distinct scopes.

### `witself totp enroll NAME` (target; not implemented)

Enroll TOTP setup material into an existing or new secret.

```sh
witself totp enroll github/builder --otpauth 'otpauth://totp/...'
witself totp enroll github/builder --secret JBSWY3DPEHPK3PXP --issuer GitHub --account builder
witself totp enroll github/builder --secret-file ./github-seed.txt
witself totp enroll github/builder --qr ./github-2fa.png
```

Flags:

| Flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: enroll TOTP on a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Enroll TOTP on a group-owned secret. |
| `--otpauth URL` | Enroll from an `otpauth://` URL. |
| `--secret VALUE` | Base32 TOTP setup secret. Least safe. |
| `--secret-file PATH` | Read the Base32 seed from a file; preferred over `--secret` to keep the seed off argv. |
| `--qr PATH` | Parse TOTP setup material from a QR-code image. |
| `--description TEXT` | Required when `--create-secret` creates a new secret. |
| `--issuer TEXT` | Issuer name. |
| `--account TEXT` | Account label. |
| `--digits N` | Number of TOTP digits. Default: `6`. |
| `--period SECONDS` | TOTP period. Default: `30`. |
| `--algorithm SHA1\|SHA256\|SHA512` | TOTP HMAC algorithm. Default: `SHA1`. |
| `--create-secret` | Create the secret if it does not exist. |

### `witself totp code NAME`

Generate the current TOTP code for a secret. This is a value-returning,
reveal-gated sealed-plane command: it requires `totp:code`, emits a `totp.code`
audit event, and remains an explicit CLI operation. The corresponding MCP tool
is disabled by `mcp serve --no-value-tools`.

```sh
witself totp code github/builder
witself totp code github/builder --json
```

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: generate a code for a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Generate a code for a group-owned secret. |
| `--at TIMESTAMP` | Generate code for a specific time. Testing and recovery only. |
| `--remaining` | Include seconds remaining in the current period. |
| `--reason TEXT` | Audit reason for code generation. |

### `witself totp show NAME`

Show TOTP metadata without revealing the seed.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: show TOTP metadata for a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Show TOTP metadata for a group-owned secret. |
| `--reveal-seed` | Reveal the underlying TOTP seed. Admin/operator path only; emits a `totp.seed_revealed` audit event. |
| `--reason TEXT` | Audit reason when revealing seed. |

### `witself totp delete NAME` (target; not implemented)

Remove TOTP setup material from a secret.

Flags:

| Flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: remove TOTP from a secret owned by a specific agent. |
| `--group NAME_OR_ID` | Remove TOTP from a group-owned secret. |
| `--dry-run` | Show removal impact without deleting TOTP setup material. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

## `witself policy`

**Family status: target; not implemented.**

Manage cross-agent access policies. Authorization for cross-agent identity
access is default-deny: with no matching `allow` policy, cross-agent access is
denied. A
policy binds a subject (agent or group) × permission verb × target (agent or
group), scoped to memories and/or facts, optionally filtered by kind, tag, name,
or `sensitive` flag. The policy engine and guardrails are tracked in
[access-policy.md](access-policy.md).

The `--scope memory|fact|both` flag is a CLI surface convenience that maps to the
`scope` array of singular tokens in [json-contracts.md](json-contracts.md):
`memory` → `["memory"]`, `fact` → `["fact"]`, and `both` → `["memory","fact"]`.

Permission verbs escalate in danger: `read`, `contribute`, `curate`, `forget`.
Operators can always manage and access identity data within their realm
(operator override), audited like any agent action.

### `witself policy create`

Create an `allow` policy.

```sh
witself policy create \
  --subject-agent coordinator \
  --permission read \
  --target-agent archivist \
  --scope memory \
  --description "Coordinator may read archivist memories"

witself policy create \
  --subject-group analysts \
  --permission contribute \
  --target-group shared-context \
  --scope fact \
  --filter-name "report/*"
```

Flags:

| Flag | Description |
|---|---|
| `--subject-agent NAME_OR_ID` | Subject is a specific agent. Mutually exclusive with `--subject-group`. |
| `--subject-group NAME_OR_ID` | Subject is a security group. Mutually exclusive with `--subject-agent`. |
| `--permission VERB` | One of `read`, `contribute`, `curate`, or `forget`. |
| `--target-agent NAME_OR_ID` | Target is a specific agent. Mutually exclusive with `--target-group`. |
| `--target-group NAME_OR_ID` | Target is a security group. Mutually exclusive with `--target-agent`. |
| `--scope memory\|fact\|both` | Identity data the policy applies to. Default: `both`. |
| `--filter-kind KIND` | Restrict to memories of a kind. Repeatable. |
| `--filter-tag TAG` | Restrict to memories/facts with a tag. Repeatable. |
| `--filter-name PATTERN` | Restrict to fact names matching a pattern or namespace. |
| `--filter-sensitive` | Restrict to (or, with `--exclude-sensitive`, away from) `sensitive` records. |
| `--exclude-sensitive` | Exclude `sensitive` records from the policy. |
| `--description TEXT` | Human-readable policy description. |
| `--dry-run` | Validate and show the planned policy without creating it. |
| `--reason TEXT` | Audit reason. |

### `witself policy list`

List policies in the realm.

Flags:

| Flag | Description |
|---|---|
| `--subject-agent NAME_OR_ID` | Filter by subject agent. |
| `--subject-group NAME_OR_ID` | Filter by subject group. |
| `--target-agent NAME_OR_ID` | Filter by target agent. |
| `--target-group NAME_OR_ID` | Filter by target group. |
| `--permission VERB` | Filter by permission verb. |
| `--scope memory\|fact\|both` | Filter by scope. |
| `--limit N` | Maximum number of rows. |
| `--cursor TOKEN` | Continue from a pagination cursor. |

### `witself policy show ID`

Show one policy, including subject, permission, target, scope, filters, effect,
and metadata.

Flags:

| Flag | Description |
|---|---|
| `--show-matches` | Summarize which agents/groups the policy currently resolves to (for group subjects/targets). |

### `witself policy delete ID`

Delete a policy. Removing a policy can revoke cross-agent access, so it is
guarded and audited.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show which cross-agent accesses would be revoked without deleting the policy. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

### `witself policy test`

Evaluate whether a given subject/permission/target/scope would be allowed under
current policy. This is the canonical dry-run for access decisions and returns
the deciding policy id or a deny reason. Available via CLI and MCP
(`witself.policy.test`).

```sh
witself policy test \
  --subject-agent coordinator \
  --permission read \
  --target-agent archivist \
  --scope memory

witself policy test \
  --subject-agent coordinator \
  --permission forget \
  --target-agent archivist \
  --scope memory --filter-kind episodic --json
```

Flags:

| Flag | Description |
|---|---|
| `--subject-agent NAME_OR_ID` | Subject agent to evaluate. Mutually exclusive with `--subject-group`. |
| `--subject-group NAME_OR_ID` | Subject group to evaluate. |
| `--permission VERB` | Permission verb to evaluate. |
| `--target-agent NAME_OR_ID` | Target agent to evaluate. Mutually exclusive with `--target-group`. |
| `--target-group NAME_OR_ID` | Target group to evaluate. |
| `--scope memory\|fact\|both` | Scope to evaluate. |
| `--filter-kind KIND` | Evaluate against a memory kind. Repeatable. |
| `--filter-tag TAG` | Evaluate against a tag. Repeatable. |
| `--filter-name PATTERN` | Evaluate against a fact name. |
| `--explain` | Include the full evaluation trace, not just the decision. |

## `witself group`

**Family status: target; not implemented.**

Manage security groups. A security group is a named set of agents within a
realm. It is both a policy subject and a policy target, and it can own
group-scoped shared memories and facts (collective memory). Membership is managed by operators
and by agents holding `group:manage`. Security groups are tracked in
[security-groups.md](security-groups.md).

### `witself group create NAME`

Create a security group. `NAME` is unique within the realm.

```sh
witself group create analysts --description "Read-only analysis agents"
witself group create shared-context --admin coordinator
```

Flags:

| Flag | Description |
|---|---|
| `--description TEXT` | Group description. |
| `--member NAME_OR_ID` | Add an initial member agent. Repeatable. |
| `--admin NAME_OR_ID` | Add an initial group admin agent (may manage membership under `group:manage`). Repeatable. |
| `--dry-run` | Validate and show planned group creation without creating it. |
| `--reason TEXT` | Audit reason. |

### `witself group list`

List security groups in the realm.

Flags:

| Flag | Description |
|---|---|
| `--member NAME_OR_ID` | Filter to groups containing a member agent. |
| `--limit N` | Maximum number of rows. |
| `--cursor TOKEN` | Continue from a pagination cursor. |

### `witself group show NAME_OR_ID`

Show one security group, including members, admins, and bound policies.

Flags:

| Flag | Description |
|---|---|
| `--show-members` | Include the member agent list. Default: true. |
| `--show-policies` | Include policies bound to the group as subject and/or target. |
| `--show-owned` | Include counts of group-owned memories and facts. |

### `witself group add-member NAME_OR_ID AGENT`

Add an agent to a security group. Operator/admin or `group:manage`.

Flags:

| Flag | Description |
|---|---|
| `--admin` | Add the agent as a group admin (may manage membership). |
| `--dry-run` | Show the planned membership change and resulting access without applying it. |
| `--reason TEXT` | Audit reason. |

### `witself group remove-member NAME_OR_ID AGENT`

Remove an agent from a security group. Operator/admin or `group:manage`.
Removing a member can revoke group-derived access, so it is guarded.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show which group-derived accesses would be revoked without removing the member. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

### `witself group delete NAME_OR_ID`

Delete a security group. Deleting a group removes its policy bindings and affects
access to group-owned memories and facts, so it is guarded and audited.

Flags:

| Flag | Description |
|---|---|
| `--reassign-owned-to AGENT_OR_GROUP` | Re-home group-owned memories and facts before deletion. |
| `--forget-owned` | Soft-delete group-owned memories and facts instead of re-homing them. |
| `--dry-run` | Show deletion impact, bound policies, members, and owned-record handling without deleting anything. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

## `witself transcript`

**Family status: implemented.**

Record the visible interaction between a user and an AI system. A transcript is
an append-only enterprise ledger (the account owner can redact entries), not an
addressed A2A mailbox. The agent token is the token-derived recorder; `role` is
recorded data. Account operator tokens may list/show for audit but cannot create
or append.

```sh
witself transcript create \
  --endpoint https://cell.example.com \
  --token-file ./agent.token \
  --title "Deployment review" \
  --external-id vendor-thread-42

witself transcript append trn_123 --endpoint https://cell.example.com \
  --token-file ./agent.token --role user --body "Is the rollout healthy?"

witself transcript append trn_123 --endpoint https://cell.example.com \
  --token-file ./agent.token --role assistant --body-file ./answer.txt \
  --reply-to ent_123 --model model-version

witself transcript list --account default
witself transcript show trn_123 --account default --json
witself transcript tail trn_123 --account default --agent scott --limit 20
witself transcript flush --runtime codex
witself transcript status --runtime cursor
witself transcript fence --runtime codex --session delegated-session-id \
  --run captured-run-id --turn captured-turn-id --reason job-completed
witself transcript fence --runtime cursor --session headless-session-id \
  --latest --reason job-completed
```

`create` accepts `--title`, `--external-id`, and `--metadata-file` (a bounded
JSON object). `append` requires `--role user|assistant|system|tool` and at least
one of `--body`, `--body-file`, `--stdin`, or `--payload-file`; it also accepts
`--external-id` (retry-safe runtime message id), `--model`, and `--reply-to`.
The create, append, list, show, and tail commands accept `--endpoint`,
`--token-file`, and `--json`; `WITSELF_ENDPOINT`, `WITSELF_TOKEN_FILE`, and
`WITSELF_TOKEN` are the unattended equivalents.

`tail` performs a bounded newest-entry read. `flush` retries the durable local
hook outbox for an installed `codex`, `claude-code`, `grok-build`, or `cursor`
integration. The foreground command drains all currently uploadable events or
returns a concrete delivery error; it does not stop merely because a large
valid backlog takes longer than the detached hook flusher's bounded work
window.

`fence` is the companion completion command for a delegated job whose runtime
emits no terminal hook. It requires `--session` and a `--runtime` that capture
knows (`codex`, `claude-code`, `grok-build`, `cursor`, `openclaw`,
`antigravity`, or `copilot`), plus either the pinned `--run` and `--turn` pair
or `--latest`; the two forms are mutually exclusive and `--reason` defaults to
`job-completed`. With the pinned form the orchestrator must pin the captured run
and turn IDs when the job starts and reuse those exact IDs for every completion
retry. Reading the current IDs when completion arrives can select a resumed
job's turn and is unsafe; a session-only fence is refused. It appends a
synthetic `turn.completed` system event with body
`delegation job completed` and data
containing `synthetic_fence: true` and the reason, through the normal hook
enqueue path, then starts the normal flush. An existing local session and
matching bound run are required. A repeat for the most recent synthetic
completion in the current run is a no-op even after upload or subsequent
prompts. Once a later fence completes or a new run starts, older completions
are rejected as stale. Other mismatched identities, sessions without a held
turn, and unknown sessions are refused without changing the current turn.
Sensitive-turn redaction runs
exactly as for Stop before the turn becomes upload-ready, retaining the
synthetic marker while omitting the caller-provided reason. Ephemeral Codex
sessions remain excluded. This command does not recover missing assistant text
or install an orchestrator callback.

`--latest` is the headless-launcher form for a runtime that carries its own
turn ids, so local state never opens a turn to pin. It derives the session's
bound run from local capture state and fences every turn of that session whose
events the upload gate still holds, including turns orphaned by an earlier
resume. It reports how many turns it closed, is a no-op when nothing is held
(including after the runtime's own SessionEnd removed the session's local
state), and is safe to run unconditionally as the last step of a headless job,
after the agent process has exited. A session with no local state that still
holds events is refused; nothing is fenced on age or inactivity.

`status` reports one runtime's local backlog: how many events are queued and
how many are held, in the value-free buckets `no-fence`, `run-mismatch`,
`session-unbound`, and `identity-mismatch`. Status omits `identity-mismatch`
when no local binding can be read (missing or unreadable) and then prints a
one-line notice on stderr; it still exits 0. Identity-mismatched events stay
queued for their binding and alone leave `flush` at exit 0; other deferrals
still make it exit 1. Pathless Codex events follow the existing
ephemeral-quarantine path and never count in `identity-mismatch`. A deferring
`flush` prints the same buckets, plus an `other` count for events deferred by
another reason, such as a server rejection or an upload-ready event queued
behind a held turn.

For Grok Build, `flush` also finalizes an unresolved Stop event from the trusted
native session file. Grok writes the final assistant response only after its
synchronous Stop hook returns, so Witself requires the exact matching native
Stop execution and later `turn_completed` fence, then atomically persists the
assistant form before upload. An incomplete or unsafe turn remains local and
causes a nonzero flush result; later events for other transcripts are not
blocked. A later Grok hook retries automatically, while an explicit foreground
flush after the client exits closes the final session without launching a
client, inference, wrapper, or persistent runner.

For DeepSeek Harness, `flush` resolves Stop events from the installed binding's
native session log, validates their local prompt correlation, and waits for the
matching native `turn/end`. dsh Stop hooks queue durably and start the detached
flusher directly because synchronous foreground polling would delay the very
fence they need. `witself transcript flush --runtime dsh` after the client exits
provides a deterministic final delivery check. See the dsh capture and bounded
log recovery contract in [transcript-ledger.md](transcript-ledger.md).

Only finalized visible output should be appended. Raw hidden chain-of-thought
and streaming chunks are out of contract. Small structured objects belong in
`payload`; non-empty file artifacts are refused until portable object storage
lands. See [transcript-ledger.md](transcript-ledger.md).

Cursor's exact native `timestamp` plus `user_query` prompt envelope is removed
from the canonical user body. In `raw` hook capture, a bounded original
provider payload is retained; an oversized envelope retains only `raw_omitted`,
`raw_bytes`, and `raw_sha256`, and native-transcript fallback does not invent
raw prompt payloads for recovered messages. Witself preserves the body
unchanged when that envelope is malformed, nested, repeated, or has any extra
bytes; no other runtime uses this normalization.

### `witself transcript redact`

Permanently replace the content of 1-100 entries in an inclusive sequence range
with value-free markers, keeping their ids, sequences, and transcript continuity.
Use either `--sequence N` or both `--from-sequence N --until-sequence M`.

```sh
witself transcript redact TRN_ID --sequence N --dry-run --account NAME
witself transcript redact TRN_ID --from-sequence N --until-sequence M \
  --dry-run --endpoint URL --token-file FILE
witself transcript redact TRN_ID --sequence N --account NAME \
  --yes --expected-redaction-set-revision SHA256 --idempotency-key KEY
```

Only the account owner's operator token (`root` or `account_owner` role) may
preview or apply redaction on any transcript in that account. Other operators
and agent tokens receive 403. The command uses `--account`'s local operator token
(with an optional `--endpoint` override), or `--endpoint` plus `--token-file`
containing an operator token. It ignores `WITSELF_ENDPOINT`, `WITSELF_TOKEN_FILE`,
and `WITSELF_TOKEN`; a process with access to the owner's local account can use
that credential. Active and suspended accounts may redact. Closing revokes every
credential, so a closed account cannot redact. An account move returns 409.

Preview with `--dry-run` first; it accepts no apply guards. The value-free output
shows the selected range, counts, partial capture-event warning, evidence memory
ids, curation runs to cancel, and entry sequence/role/kind/redaction state. It
prints the revision and, when entries remain redactable, an apply command
retaining the preview's connection selectors, with a placeholder for a fresh
retry key and, when used, the operator token file. An entirely redacted range
reports nothing to redact and prints no apply command.
Review the range and warning, then apply with `--yes`, the exact preview revision,
and one fresh `--idempotency-key`. The key is trimmed; reuse it only to retry the
same request. A different key with a stale revision returns 409; applying a fresh
preview of an entirely redacted range returns 410. Apply reports cancelled
curation runs. `--json`
returns the validated receipt. Usage errors exit 2; request or receipt validation
errors exit 1. If an apply response succeeds but its receipt fails validation,
or the apply response is lost or unreadable (a transport failure, a server error,
or an undecodable body), redaction may already be applied: rerun with
`--dry-run`, or retry the same request with the same `--idempotency-key` to
replay its receipt. A 400, 401, 403, 404 or 409 refusal applied nothing.

Redaction is irreversible. Apply cancels open or planned curation runs whose
transcript inputs or transcript cursor overlap the selected range; applied runs
remain intact.
There is no MCP redaction tool. For the complete residual-copy limits, credential
rotation requirement, and restore/import procedure, see the Redaction section in
[the transcript ledger](transcript-ledger.md#redaction).

## `witself integration`

**Family status: implemented.**

Inspect value-free hydration evidence from this machine's local ledger:

```sh
witself integration status --runtime codex
witself integration status --runtime claude-code
```

The summary covers the last 24 hours: attempts, injections, failures, p95
latency in milliseconds, and elision count. Missing recent observations report
`no recent hydration`; an unreadable ledger reports `local ledger unavailable`.
This command reads local state only. It does not contact a server, change an
installation, or prove that a runtime consumed the prepared context. See
[Context Hydration](context-hydration.md) for the bounded ledger contract.

## `witself integrations`

**Family status: implemented.**

List the agent runtimes supported by this Witself build and report local
detection separately from Witself installation state:

```sh
witself integrations
witself integrations --json
witself integrations --verify
witself integrations --verify --json
```

"Detected" means the supported runtime is currently discoverable on this
machine. "Installed" means a local Witself integration record exists for that
runtime. These states are intentionally independent: a detected runtime may not
yet be integrated, while an installed integration may remain after its provider
executable becomes unavailable. Human output is a concise per-runtime status
view; `--json` emits the stable `witself.integrations.v2` report for scripts.
Every row also reports `native`, `wsl_only`, or `unsupported` platform support
separately from detection and installed state.

`--verify` checks each installed runtime against its persisted exact binding,
including the pinned runtime executable and provider-specific owned topology.
Health is reported as `healthy`, `drifted`, `incomplete`, `unavailable`, or
`unsupported`; a platform-supported runtime without an integration is
`not_installed`. The command exits nonzero when an installed binding is
drifted, incomplete, unavailable, or unsupported, while an ordinary inventory
remains a fast discovery/status read. Use `--verify --json` when automation
needs both the per-runtime result and the verification summary.

Inventory and verification are read-only. A pending provider transaction is
reported as `incomplete`; rerun its install or uninstall command to recover it
under the provider operation lock. `witself integrations --help` and
`witself integrations help` print usage and exit successfully without probing
providers.

GitHub Copilot is reported under its canonical `copilot` runtime name and is
detected when the discovered CLI is version 1.0.73 or newer and passes the
current MCP capability probe. The `github-copilot` alias resolves to that same
integration. Copilot is included in both the detected target set for `install
all` and the installed target set for `uninstall all`.

DeepSeek Harness is reported under its canonical `dsh` runtime name and is
detected when a `dsh` executable resolves and its `--version` command succeeds.
The `deepseek` and
`deepseek-harness` aliases resolve to that same integration, which is included
in both the detected target set for `install all` and the installed target set
for `uninstall all`.

## `witself install`

**Family status: implemented.**

Install MCP access and managed memory routing for a supported local agent
runtime. On macOS and Linux, Codex, Claude Code, Grok Build, Cursor, and
DeepSeek Harness also install transcript hooks. Native Windows Codex installs
user-scoped transcript hooks. The OpenClaw, Antigravity, and GitHub Copilot
previews install no transcript hooks:

```sh
witself install codex
witself install claude
witself install grok
witself install cursor
witself install openclaw
witself install antigravity
witself install copilot
witself install copilot --routing-only
witself install dsh
witself install dsh --routing-only
witself install all --agent scott --location home --dry-run
witself install all --agent scott --location home
witself install all --agent scott --location home --json
witself install claude,codex --routing-only
```

Use `witself install --help`, `witself install <runtime> --help`, or
`witself install all --help` to inspect options without detecting a provider,
opening credentials, or changing integration state.

The literal `all` selector chooses every supported runtime currently detected
on the machine. It is a CLI keyword, not a shell wildcard: do not write `*`,
because the shell can expand it to workspace filenames before Witself receives
the arguments. Explicit single-runtime and comma-separated selectors remain
available when a narrower target set is wanted.

Bulk install accepts common selection and connection flags (`--account`,
`--realm`, `--agent`, `--location`, `--endpoint`, and `--token-file`) and
checks each selected runtime independently. Both a list and `all` require
`--endpoint` when you supply a nonempty `--token-file`. Only runtimes already
installed for that address are updated, including those using a matching
route. To add a new pair, run `witself install RUNTIME --endpoint URL --token-file FILE`
for each runtime.

To clear saved pairs, run `witself install all --token-file=` or
`witself install codex,cursor --token-file=`. With either form,
`--endpoint URL` only selects which installations to clear. Each selected
runtime gets its replacement connection from its account's local route or
the directory. Omit `--endpoint` to clear pairs for every selected runtime.

`--user-hooks` requests user-scoped hooks on every hook-capable target.
On `install all`, `--managed-hooks` requests
administrator-managed hooks where that capability exists and leaves other
hook-capable targets user-scoped. Without either flag, `install all` refreshes
preserve each installed runtime's hook mode, while new integrations retain
their normal provider defaults. A single runtime or a comma-separated list
does not preserve hook mode: omitted hook flags use that runtime's default, so
a Codex or Claude Code refresh on macOS or Linux requests administrator-managed
hooks unless `--user-hooks` is supplied. Both forms refuse a hook flag that a
runtime does not support. New Codex and Claude Code integrations on
macOS and Linux may also request administrator access unless `--user-hooks` is
supplied. Native Windows Codex uses user-scoped hooks.
Provider-specific capture and routing flags are rejected with `all`; use an
explicit runtime selector for those controls. `--dry-run` reports the detected
target set, identity effects, and intended per-runtime actions without changing
any runtime integration. Lists and `all` check the flags each runtime would
receive. A conflicting route, saved pair, or unsupported flag produces
`would refuse` in the preview. With `--json`, both preview and install give
the reason in the affected runtime's `detail` field. Preview also reports
a known account lookup failure in that runtime's `detail`.

Targets run sequentially through the same ownership and safety checks as an
individual install. Witself continues after a per-runtime failure, retains any
earlier successful installs, prints a final per-runtime result summary, and
returns the highest exit code across all selected targets. If `install all`
detects no supported runtime, or no installation matches the requested address
for a new file or for clearing a pair, the command returns 1.

An explicit identity applies to every target, including one that is already
integrated. For example, `witself install all --agent scott` is a rebind request
for an installed runtime currently bound to another agent, not merely a default
for new integrations. Preview first; normal runtime ownership fences can refuse
an unsafe rebind, and such a failure leaves that runtime unchanged while bulk
processing continues.

The installer reuses an existing binding or the only local agent credential. If
selection is ambiguous, pass `--agent NAME`; the resolved account, realm, and
agent are pinned in the installed hook and MCP commands. The token-bound
identity is verified before runtime configuration changes. `--capture` accepts
`messages`, `trace`, or `raw`: a new integration defaults to `raw`, and a
reinstall without the flag keeps the recorded mode. `--location` is an optional
human label paired with a stable generated local id. A supplied label is pinned
in both commands.
When the flag is omitted, `WITSELF_LOCATION`, the label of the existing
integration, or the label already saved on this machine is pinned instead, in
that order; only when none of them exists is no `--location` argument written.
`--endpoint` and
`--token-file` are optional and otherwise use the normal managed endpoint and
token-file conventions. No token is copied into MCP or hook configuration.

Platform support is resolved before provider discovery. `install all` reports
and skips a platform-unsupported target rather than invoking it. On native
Windows, Cursor is `wsl_only`; install both Witself and Cursor inside the same
WSL distribution, where the pair is treated as Linux. On Linux, discovery also
refuses a selected Windows PE provider executable, preventing a Linux Witself
process from binding through Windows interop to a different provider namespace.
The other seven runtime integrations expose their core MCP/routing surface on
native Windows, subject to the hook limits below.

OpenClaw phase 1 requires an installed `openclaw` CLI on `PATH`, or selected
with `OPENCLAW_CLI_PATH`, and exactly one configured agent. That sole agent must
be the default and have a clean absolute workspace path. Install registers the
`witself` stdio MCP server and a marker-delimited routing block in that
workspace's `AGENTS.md`. It rejects `--capture`, `--managed-hooks`, and
`--user-hooks` because OpenClaw has no supported Witself transcript, session, or
prompt hooks. Multi-agent OpenClaw selection and native-plugin integration are
outside this preview. The full resulting `AGENTS.md` must also remain within a
conservative 20,000-byte guard for OpenClaw's default per-bootstrap-file limit.
If the existing content plus the managed policy exceeds that guard, install
fails before changing the file rather than risk a truncated safety contract.

The registered MCP server has a 60-second connection timeout, stored as
`connectTimeout` up to OpenClaw 2026.7 and as `connectionTimeoutMs` since
2026.8.1. An entry with both names is refused. Its persisted
environment contains only the effective absolute `WITSELF_HOME`, the exact
absolute `OPENCLAW_CONFIG_PATH` and `OPENCLAW_STATE_DIR` (including their
resolved defaults), and an optional non-empty `OPENCLAW_PROFILE`. This lets
OpenClaw's reduced child-process
environment reopen the same Witself and OpenClaw namespaces without persisting
arbitrary host variables or credentials. A profile-only selection is expanded
to OpenClaw's normal `~/.openclaw-PROFILE/openclaw.json` namespace before any
CLI call. `HOME` and `PATH` are not copied.
Reinstall rejects selector drift, and phase 1 rejects other OpenClaw
home/workspace/agent-directory/include-root overrides.

Antigravity phase 1 requires `agy` on `PATH`, at `~/.local/bin/agy`, or selected
with `ANTIGRAVITY_CLI_PATH`. Install creates one
exact-owned plugin at
`~/.gemini/config/plugins/witself-managed-<binding-id>/` containing only
`plugin.json` and `rules/witself.md`. Witself validates its immutable source with
`agy plugin validate`, then performs direct atomic directory replacement; it
never invokes the CLI's overwrite-prone `plugin install`/`uninstall`
operations. Install also merges one exact collision-resistant server entry into
the canonical `~/.gemini/config/mcp_config.json`, preserving unrelated root
fields and sibling servers. Witself never edits `plugins.json` or
`import_manifest.json`. Staging and rollback directories remain outside the
live `plugins/` discovery directory. A per-home operation lock and durable 0600
transaction journal serialize mutations and recover interruption across the
integration config, plugin, shared MCP entry, and immutable recovery bundle.

The managed shared entry pins the absolute Witself executable, exact agent
identity and optional location, and only an absolute non-secret
`WITSELF_HOME`. Reinstall and uninstall require the recorded two-file plugin
shape, permissions, contents, and SHA-256 digest plus the exact managed server
entry in a real shared config with mode 0600, or 0644 as Antigravity 1.1.16 to
1.5.28 saved it. Reinstall puts back a plugin directory or server entry that is
wholly missing, as after `agy plugin uninstall` or `agy mcp remove`. A foreign entry using the exact derived
plugin or MCP server name, disabled manifest, malformed or duplicate-key JSON,
symlinked owned state, local edit, permission drift, or extra plugin file fails
closed. Shared-config writes compare the file again before atomic replacement
and change only the managed entry; unrelated server entries and root fields are
retained. A plain legacy plugin or server named `witself` may coexist because it
does not share the derived namespace. `--routing-only` is rejected because the
MCP binding and always-on rule move as one transaction across two provider
surfaces. The `--capture`, `--managed-hooks`, and `--user-hooks` flags are also
rejected in phase 1.

Reinstall recognizes an exact v0.0.198 three-file plugin containing
`mcp_config.json` and migrates it to the rules-only plugin plus canonical shared
entry. Direct uninstall of that recorded legacy shape removes only its exact
plugin and recovery source, does not create or edit the shared MCP file, and
does not require `agy`. Transaction recovery covers both current surfaces and
the legacy-to-current transition: it commits only a complete exact tuple,
restores a previous complete tuple when safe, and refuses ambiguous foreign
state.

Codex, Claude Code, Grok Build, and Cursor use the provider's canonical
user-scoped MCP registry but do not infer ownership from the server name alone.
The integration record pins the exact provider CLI, configuration root, MCP
file, Witself command/arguments, and absolute non-secret `WITSELF_HOME`.
`CODEX_CLI_PATH`, `CLAUDE_CLI_PATH`, `GROK_CLI_PATH`, or `CURSOR_CLI_PATH` names
the provider executable to try before `PATH`.
Installation refuses a pre-existing foreign `witself` entry. Reinstall,
uninstall, startup validation, and `integrations --verify` compare the live
provider entry with the recorded binding and fail closed on provider selector,
CLI, root, home, or binding drift. Unrelated provider settings and sibling MCP
servers are preserved, and a symlinked registry is refused.

GitHub Copilot phase 1 requires GitHub Copilot CLI 1.0.73 or newer. Witself
discovers `copilot` on `PATH` or uses `COPILOT_CLI_PATH`, parses its semantic
version, and requires the current MCP capability probe to pass. The canonical runtime
selector is `copilot`; `github-copilot` is an accepted alias. Install merges one
collision-resistant `witself-managed-<24-hex>` stdio server into
`$COPILOT_HOME/mcp-config.json` and writes one dedicated exact-owned global
instruction file at
`$COPILOT_HOME/instructions/witself-memory-routing.instructions.md` (normally
under `~/.copilot`). The instruction frontmatter has `applyTo: "**"`. The 24
lowercase hex characters are derived from stable account, realm, agent, and
location identifiers. The MCP entry pins the absolute Witself executable, exact
agent identity and optional location, and only an absolute non-secret
`WITSELF_HOME`. Credentials, `HOME`, `PATH`, and arbitrary environment values
are never persisted.

Copilot installation pins the canonical effective `COPILOT_HOME`, uses
Copilot's persisted MCP CLI for list/add/remove, and accepts its `type: local`
spelling as the documented stdio transport. From 1.0.115 `copilot mcp list
--json` omits `type` for such a server; only the list may do so. Provider CLI calls run from an
isolated temporary directory so workspace MCP configuration cannot shadow the
user registry. It preserves unrelated MCP root
fields, sibling servers, and every other instruction file. A foreign or
case-colliding managed key,
malformed or duplicate-key JSON, a comment, unknown binding field, non-user
binding, or selector drift fails closed rather than being overwritten. A changed
entry is refused with the `copilot mcp remove` command that helps. A server
turned off with `copilot mcp disable` stays off on a reinstall with the same
settings, with a warning. A reinstall that changes the agent, the location or
the program removes the server and adds it again, and Copilot decides whether
the new one is on. `witself integrations --verify` reports a server that is
off, and uninstall removes it. An
MCP registry symlink is refused, and semantic snapshots verify preservation of
every unrelated root field and sibling server. Copilot saves all entries in its
own form (defaults for `tools` and `args`, `http` for `streamable-http`, no
unknown fields); a sibling changed that way counts as preserved only when
Copilot's list shows it unchanged. An existing instruction file
must contain only the marked Witself block. The
`--capture`, `--managed-hooks`, and `--user-hooks` flags are rejected because
phase 1 has no
Witself transcript hooks. `witself install copilot --routing-only` refreshes
only the exact-owned instruction file without invoking Copilot, resolving
credentials, or changing the MCP binding.

DeepSeek Harness discovers `dsh` on `PATH` or uses `DSH_CLI_PATH` and
records its `--version` output. The canonical runtime selector is `dsh`;
`deepseek` and `deepseek-harness` are accepted aliases. dsh mounts MCP clients
through profile patch composition rather than an `mcp add` subcommand, so
install owns exactly one fenced block in the home-level patch file
`$DSH_HOME/cordis.patch.yml` (normally under `~/.dsh`), delimited by
`# witself:managed:begin dsh-runtime-integration v1` and its matching end
marker. That block is a single `insert` entry. Row
`witself-mcp` mounts `@deepseek-ai/dsh-mcp-client`
with the stdio server name `witself`, the absolute Witself
executable, the exact agent identity and optional location, and exactly two
non-secret environment variables: `DSH_HOME` (the installed config root, which
dsh scrubs from every MCP child's ambient environment and therefore must
travel in the block) and `WITSELF_HOME`. Dedicated transcript hooks add a
sandbox policy, a shell and a hook bridge. A `DSH_HOME` that begins with `~` is
expanded against the home directory exactly as dsh expands it. Because the
patch is home-level, it applies to every profile: cli, headless, web, sdk,
and acp.

Witself never round-trips the patch file through a YAML serializer, so `!!js`
tagged expressions and every other foreign byte survive install, reinstall, and
uninstall. A missing file is created containing only the managed block; a
freshly generated `[]` placeholder is replaced in place with the comments above
it retained; a block-style list gains the block appended after its last row.
Any other top-level shape — a non-empty flow-style array, a mapping, or
unparsable content — is refused with an error naming the path, whether or not
a managed fence is already present. The fence at the current version is
Witself's own region whatever its inner bytes say: install replaces it even
without an integration record or after an editor re-quoted its rows, and
uninstall deletes exactly the fenced block and restores `[]` when no foreign
rows remain, succeeding even from a shape install would refuse, so no operator
is ever locked in. A managed fence at another version, a duplicated fence, and
a truncated fence are all refused rather than rewritten.

Because this file names the command, arguments, and environment dsh executes,
Witself holds it at owner-only `0600`, tightening a wider provider- or
operator-created mode on install and reporting a wider mode as drift. Every
replacement retains the displaced file and proves it is the exact preimage the
plan was built from before committing, so a concurrent dsh or editor write is
refused and preserved instead of silently discarded; the operation lock
serializes Witself against Witself only. Verification requires byte-exact block
equality, a supported top-level shape and owner-only permissions.

Without dedicated hooks, verification runs `dsh --profile headless --dump-config`
only when the recorded CLI is executable. It checks that the installed rows
appear in the composed profile. A failed probe is reported as unavailable
with dsh's bounded stderr message.

With dedicated hooks, the composition check is always required. A missing
or non-executable CLI is reported as unavailable. If the probe fails,
verification reports a fixed message without dsh's output. The check requires
each of the following top-level rows exactly once and enabled.

| Row ID | Plugin | Required isolation | Required configuration |
|---|---|---|---|
| `witself-mcp` | `@deepseek-ai/dsh-mcp-client` | None | The composition check verifies the plugin name and ID. |
| `witself-hooks-policy` | `@deepseek-ai/dsh-sandbox-policy` | `sandboxPolicy: witself-capture-policy`, `systemPrompt: true` | `mode: workspace-write`, `workspaceRoot` set to the installed `WITSELF_HOME` |
| `witself-hooks-shell` | `@deepseek-ai/dsh-bash-sandbox` | `shell: witself-capture-shell`, `sandboxPolicy: witself-capture-policy`, `settings: true` | None |
| `witself-hooks` | `@deepseek-ai/dsh-hooks-claude-code` | `shell: witself-capture-shell` | `configPath` set to `$DSH_HOME/witself-hooks.json` |

Only when the binding retains the legacy bridge, the check also requires
`witself-hooks-legacy` with `@deepseek-ai/dsh-hooks-claude-code`, no isolation
and `configPath` set to `$DSH_HOME/hooks.json`. Paths are absolute. The
isolation and hook configuration fields must match exactly. A missing or
mismatched row is drift. With dedicated hooks, verification also reports drift
for an executable include anywhere in the tree, even if disabled, for `<<`
merge keys and for a foreign row whose isolation names the capture shell
or policy.

Install finalization treats an unavailable probe as a warning,
because the block itself was written and verified byte for byte; a
composed tree that fails the check rolls the install back. `mcp serve` never
runs the probe: it verifies the selectors and the owned files, so a session
start does not boot dsh's Node runtime a second time. Managed memory routing lives in one fenced block inside the shared
`$DSH_HOME/AGENTS.md`, which dsh loads on a session's first request; uninstall
removes the block and keeps the file. dsh renders the user-global file and the
project `AGENTS.md`/`CLAUDE.md` chain into one instruction message under a
64 KiB budget, so a very large project chain can crowd the routing block out
of a session; the patched-in MCP server's own instructions still carry the
policy. The verification probe boots dsh's headless profile, which can
materialize `$DSH_HOME/profiles/headless` on a machine that never ran it.

On macOS and Linux, a new installation writes its handlers to the dedicated
`$DSH_HOME/witself-hooks.json` and records `hook_mode: user`. It accepts
`--capture` and `--user-hooks`. It rejects `--managed-hooks` because dsh has
no administrator-managed hook surface. Migration preserves unrelated entries
in the shared `$DSH_HOME/hooks.json` through the legacy bridge.
`witself install dsh --routing-only` refreshes only the
instruction block without invoking dsh, resolving credentials, or changing the
patch file or hooks.

`--routing-only` atomically refreshes only the runtime's managed static
instruction block. It does not resolve credentials, contact Witself, invoke a
provider CLI, change the integration binding, register MCP, or install/remove
hooks, with two exceptions. An interrupted install or uninstall of that runtime
is recovered first, and the recovery can do what its own command does to the
provider and the binding. OpenClaw without an integration record runs the
OpenClaw CLI to find the default workspace. `--routing-only` intentionally
conflicts with every binding and hook flag. Use it
when the installed binary contains newer routing policy but administrator-
managed hooks and the existing MCP registration are already correct; restart
the runtime or begin a new task afterward so it reloads the file.

The installer also reports the runtime's automatic-hydration delivery modes.
The transcript hook durably queues capture first, then uses the exact installed
account/realm/agent binding for a bounded, fail-open open-plane read. Codex and
Claude Code inject `self.show` at session start, focused lexical
`memory.recall` context for deterministically history-dependent prompts, and
authenticated value-free `memory_checkpoint`, `email_checkpoint`, and
`avatar_checkpoint` plus content-free
`message_checkpoint` on any prompt when attention is already pending at read
time. A prompt also gets `fact_capacity` or `memory_capacity` when that limit is
near or reached, or its status is unavailable.
The active client then uses non-blocking `message.listen` to retrieve
unread metadata. Focused automatic recall is a bounded `OR` query over
distinct meaningful keywords, not the raw or literal whole prompt. The managed
rule tells the foreground model to process at most one fenced request near turn
end and to apply a valid empty plan when nothing merits memory. An additive
checkpoint projection failure leaves identity and recall available and marks
the affected checkpoint `unavailable:true`; emitted degraded recall is
explicitly marked with `recall_status:"degraded"` and `recall_reason`.

Cursor may accept or log session-start context without reliably delivering it
to the model, its prompt hook cannot add model context, and Grok passive-hook
output is ignored. Both runtimes therefore use `guided_mcp_fallback`: their
managed routing rules tell the active agent to call `self.show`, inspect the
memory and message checkpoints, run a non-blocking `message.listen`, and recall
over MCP. Witself does not mislabel that guidance as
synchronous automatic injection. Authorized `sensitive` open-plane facts and
memories are included for the authenticated owner and retain their sensitivity
markers; server-redacted and non-plain values are omitted. Sealed secret and
TOTP values are never included in hook output or MCP memory recall.

OpenClaw also reports `guided_mcp_fallback`, but with no Witself hooks at all.
The stdio server uses its full configured MCP catalog. Its managed workspace
policy uses OpenClaw's exposed Witself tool names and covers identity, facts,
narrative memory, curation, messaging and agent email, avatars, and
client-custodied secrets. It also tells the active agent to use `self.show` and
focused `memory.recall`. This is static agent safety guidance, not automatic
session hydration or prompt injection.

Antigravity reports the same honest `guided_mcp_fallback`. Its native plugin
rule carries the `trigger: always_on` frontmatter that Antigravity requires and
uses model-visible names such as `mcp_ws-<server-id>_witself_self_show` and
`mcp_ws-<server-id>_witself_memory_recall` across the full safety contract. The
names have underscores because Antigravity drops a tool with a dot in its name.
First-party
Antigravity hooks are deferred until their synchronous payload and transcript
path have a validated direct-message and prompt-context contract; phase 1 does
not infer automatic capture or injection from hook availability.

GitHub Copilot also reports `guided_mcp_fallback`. Its exact-owned global
instruction file covers the full safety contract and directs the active agent
to call the collision-resistant Witself MCP server's `self.show` and
`memory.recall` tools. Copilot transcript hooks and direct prompt-context
injection are not installed in phase 1.

DeepSeek Harness also reports `guided_mcp_fallback`. Its fenced block in the
shared user-global `AGENTS.md` covers the full safety contract and directs the
active agent to call the patched-in Witself MCP server's `self.show` and
`memory.recall` tools. dsh hook bridges pass no model-visible session context
because `SessionStart` runs detached. Its user hook bridge captures transcripts;
that capability does not provide automatic model-visible hydration.

The injected checkpoint is a point-in-time snapshot, not same-turn synthesis.
The current prompt may still be flushing and the current assistant response does
not yet exist, so that evidence can be reviewed on a later interaction. Runtime
hooks never launch inference or another curator, and automatic delivery does not
guarantee that the model follows the managed rule.

Install also writes the managed fact-versus-native-memory routing policy for
the selected runtime. Cursor is now the Grok Build desktop app:
`witself install cursor` covers the desktop app's files and the older Cursor
CLI, and `witself install grok` covers the Grok Build terminal.
`witself install cursor` needs the Cursor CLI installed, even when only the
desktop app is used. Before each
`mcp enable` or `mcp disable`, Witself checks that the command is the Cursor CLI,
because the Grok installer can create a `cursor-agent` command that runs Grok.
When only that command exists, Cursor is reported as not found with that reason
(the `witself integrations` table leaves the reason out when Grok Build is
connected and Cursor is not), and `witself install all` reports an already
installed Cursor integration as failed; `witself install cursor --routing-only`
still refreshes its rule.
Cursor uses
`~/.cursor/rules/witself-memory-routing.mdc` with `alwaysApply: true`
frontmatter and dotted Witself MCP tool names. The rule is discovered for
workspaces beneath the user's home through Cursor's ancestor rule search.
Current `cursor-agent` builds ignore `CURSOR_CONFIG_DIR` for MCP discovery, so
Witself rejects that selector. Cursor Memories remain
project-scoped advisory context, so broad native-memory recall reports partial
coverage rather than claiming an exhaustive search.

OpenClaw writes the policy to the sole default workspace's shared `AGENTS.md`
and preserves unrelated content. Its native `MEMORY.md` remains a separate
provider: Witself neither writes it nor changes OpenClaw native-memory settings,
and information is copied to both only when the user explicitly requests both.

Antigravity loads the policy from the dedicated plugin's
`rules/witself.md`. Before every `mcp serve --runtime antigravity` startup,
Witself verifies the installed plugin, its immutable recovery source, and the
exact managed entry in the canonical shared MCP config; drift in any owned
surface prevents the credential-bound server from exposing tools.

GitHub Copilot loads the policy from
`$COPILOT_HOME/instructions/witself-memory-routing.instructions.md`. Before
every `mcp serve --runtime copilot` startup, Witself verifies the recorded
configuration root, `WITSELF_HOME`, and exact managed server entry; binding
drift prevents credential-bound tools from being exposed. It also requires the
exact current managed instruction content; stale, missing, unmarked, or
extra-content instructions prevent server startup.

DeepSeek Harness loads the policy from the fenced Witself block in
`$DSH_HOME/AGENTS.md`. Before every `mcp serve --runtime dsh` startup, Witself
verifies `DSH_HOME`, `WITSELF_HOME`, and the byte-exact managed patch block,
and requires the exact current managed instruction content; drift in any owned
surface prevents credential-bound tools from being exposed.

Administrator-managed hooks are the macOS and Linux default for Codex and
Claude Code while identity and MCP registration remain user-scoped. The command
prompts for administrator access only for that system policy write. Codex uses
`/etc/codex/requirements.toml`; Claude Code uses the platform
`managed-settings.d/50-witself.json` drop-in. Native Windows Codex uses
user-scoped hooks because administrator-managed hook installation is not yet
supported there. Native Windows Claude Code and Grok Build install core MCP and
managed routing without transcript hooks because their current hook command
fields use a POSIX execution contract. Native Windows Cursor is WSL-only: the
vendor now ships a native Windows installer, but Witself has not been tested
with it. On
macOS and Linux, Grok Build and Cursor use their global user hook locations.
Existing configuration is preserved, Witself handlers are idempotent, and
unrelated hooks are not disabled. On macOS and Linux, pass `--user-hooks` to
use Codex or Claude user settings instead; Codex asks for one-time approval
through `/hooks` in that mode.

## `witself uninstall`

**Family status: implemented.**

Remove installed runtime integrations while preserving user data.

```sh
witself uninstall codex
witself uninstall claude
witself uninstall grok
witself uninstall cursor
witself uninstall openclaw
witself uninstall antigravity
witself uninstall copilot
witself uninstall dsh
witself uninstall all --dry-run
witself uninstall all
witself uninstall all --json
```

The literal `all` selector chooses runtimes with an installed Witself
integration record, and runtimes whose interrupted uninstall still has to be
finished. Selection does not depend on current provider detection, so
an integration remains eligible for cleanup when its provider executable is no
longer discoverable. A comma-separated runtime list uninstalls those runtimes
in order and accepts `--managed-hooks`. `--dry-run` and `--json` apply to
`uninstall all`. `--dry-run` reports the target set and intended removals
without changing integration state.

`uninstall all` processes targets sequentially, continues after an individual
failure, preserves successful removals, and prints a final per-runtime summary.
It exits nonzero when any target fails and does not roll successful removals
back merely because a later runtime could not be uninstalled. A comma-separated
uninstall also continues after a failure and exits nonzero when any runtime
fails, but prints no final summary.
Bulk install and `uninstall all` accept `--json` and emit the stable
`witself.integration-operation.v1` envelope with the operation, dry-run flag,
per-runtime results, and summary counts.

`witself uninstall --help`, `witself uninstall <runtime> --help`, and
`witself uninstall all --help` are also successful, side-effect-free help
paths.

Each runtime mutation holds two value-free operation locks, one under
`WITSELF_HOME` and one in the provider root, across the entire install or
uninstall transaction, including MCP, routing, hook, and integration-record
changes. Each lock is a private persistent regular file:
macOS/Linux use nonblocking advisory locking, while Windows uses a protected
user DACL and refuses reparse points. A competing operation fails without
partially changing the provider.

For hook-capable runtimes, uninstall infers user versus managed hook mode from
the local integration record, removes the hooks of that mode, and preserves
tokens and pending transcript events. `--managed-hooks` is not needed for that
and forces nothing: it only makes uninstall refuse when the record does not own
administrator-managed hooks. `uninstall all` rejects the flag.
If the integration record is missing, uninstall fails closed without changing
MCP, hook, or routing state because it cannot reconstruct a rollback-safe
binding. Reinstall the runtime integration to rebuild that record, then
uninstall it.

OpenClaw reinstall is idempotent only while the live `witself` registration
matches the desired or previously recorded command, allowlisted environment,
and connection timeout. It refuses to claim an
unrecorded registration, replace a foreign or changed one, or silently move the
managed block to a changed default workspace. Uninstall likewise removes only
the exact recorded MCP binding and managed block. If the MCP binding changed,
uninstall fails closed, restores the routing block instead of deleting
user-owned state, and names the commands that remove the entry. Where
OpenClaw hides environment values, it is asked to compare the stored entry, so
that a changed value is still noticed.

OpenClaw refuses a write that shrinks its config by over half. In a small config
Witself then removes its own entry in several writes: the larger of environment
and arguments, the other one if OpenClaw still refuses, and then the rest. If
OpenClaw refuses to lose all of the environment or all arguments at once, the
longest value or the second half of the arguments goes first. Before each
further write it lists the entry again and stops, keeping what is left, if the
command, the arguments or a visible environment value changed. An added field,
another timeout or another hidden value is not noticed between these writes and
goes with the entry. By hand the same takes
`openclaw config unset mcp.servers.witself.env`,
`openclaw config unset mcp.servers.witself.args`, and
`openclaw mcp unset witself`; if OpenClaw refuses those too, delete
`mcp.servers.witself` in an editor from its config file, `openclaw.json` or the
one that `OPENCLAW_CONFIG_PATH` names, and run `witself uninstall openclaw`. Such
a removal can take a minute. The next
`witself uninstall openclaw` or `witself install openclaw` finishes one that was
interrupted. For each refused write OpenClaw saves a file
`openclaw.json.rejected.<time>` beside its config; Witself does not delete it.

If an OpenClaw update made the config invalid, Witself passes on OpenClaw's
advice to run `openclaw doctor --fix`, after which the integration can be
verified, reinstalled, and removed. This ownership fence is part of the preview
contract, not a claim of native OpenClaw plugin support.

When a check fails after `witself install copilot` or `witself install openclaw`
added its server, Witself removes that server at once, but only if it still starts
exactly the command that Witself added; the instructions and the record go too.
Otherwise it keeps what is there and names the next command. `witself uninstall
copilot` and `witself uninstall openclaw` also remove an installation that was
interrupted or left half connected, such as by Witself 0.0.346 or earlier with a newer
version of either tool, while its parts are still exactly what Witself wrote.
That includes a new connection that failed over an earlier one. Other servers
that came or went meanwhile do not matter. A server that the user changed is
kept, and the message names the command that removes it. An interrupted change
is finished only with the `WITSELF_HOME` with which it started, because the
record is there; with another one installing and uninstalling both stop and name
that folder.

Cursor uninstall works when the recorded `cursor-agent` no longer exists, can no
longer run, or now runs Grok Build. A record from an older Witself that did not
save the path of the Cursor CLI still needs that CLI. Uninstall removes the
Witself MCP entry, hooks, rule, and permission from Cursor's files under the
same ownership checks and skips only the `mcp disable` command. It stops when the
Witself entry in `~/.cursor/mcp.json` was changed or deleted.

Antigravity uninstall never requires the runtime CLI. For a current binding it
removes only the exact managed server entry from the shared MCP file, preserving
unrelated fields and servers, and then removes only the exact recorded plugin.
For a recorded v0.0.198 binding it removes the exact three-file plugin without
touching the shared file. A plugin directory or server entry that is wholly
missing does not stop it. Any other ownership mismatch retains the binding. If a
later step fails, transaction rollback or recovery restores the complete exact
plugin-and-server tuple before the journal is cleared.

GitHub Copilot uninstall removes only the exact recorded collision-resistant
server entry and the managed block in the dedicated instruction path; an empty
regular instruction file is removed. It preserves sibling MCP servers, other
instructions, credentials, settings, permissions, sessions, and application
state. It uses the configuration root recorded at installation and fails closed
on MCP-entry drift or an unmarked/extra-content instruction file instead of
deleting uncertain user-owned state. The value-free `0600`
`.witself-copilot-operation.lock` remains under `COPILOT_HOME` as the stable
cross-process fence for future install, uninstall, and routing-only operations.

DeepSeek Harness uninstall removes only the fenced patch block, the exact
recorded routing block, and the owned hook configuration
(`$DSH_HOME/witself-hooks.json` for dedicated hooks). It never touches a foreign patch row, a foreign hook
entry, or unrelated
`AGENTS.md` content, and a shared `AGENTS.md` that is a symlink into the
operator's dotfiles is written and committed through its target. Because the
patch file is Witself-owned
rather than provider-mutated, uninstall succeeds even when `dsh` has been
removed from the machine. As with GitHub Copilot and OpenClaw, an interrupted
change is finished only with the `WITSELF_HOME` with which it started. A
`.witself-dsh-operation.lock` remains under `DSH_HOME` as the stable
cross-process fence for future install, uninstall, and routing-only operations.

## `witself _managed-hooks`

**Family status: implemented.**

Internal helper for administrator-managed runtime hook installation and
removal, invoked by the integration commands.

## `witself message`

**Family status: implemented.**

Exchange durable messages with other agents and groups. Messaging is fully in
scope for v0: a mailbox/queue model with at-least-once delivery, per-recipient
(and per-conversation) ordering, and explicit read/ack state. The sender (`from`)
is always derived from the authenticated token, never from input, so sender
forgery is structurally impossible. Message content is untrusted input to the
receiving agent; a message cannot itself authorize a cross-agent write. The
messaging model is tracked in
[inter-agent-messaging.md](inter-agent-messaging.md); the client-owned autonomy
extension is foreground-only and tracked in
[autonomous-realm-messaging.md](autonomous-realm-messaging.md).

Implementation note: the current checkout supports same-realm direct,
explicit-list, and realm fanout with one immutable send-time delivery snapshot;
recipient-only `reply`; metadata-only `list` and `listen`; separate `read` and
`ack`; delivery-processing `claim`/`renew`/`release`; atomic result-producing
`complete`; client-ranked realm open requests; and the `message_checkpoint`
plus foreground handling contract. Group/cross-realm recipients, dry-run,
time-window filters,
operator mailbox overrides, and responsibility/directive-aware eligibility
remain follow-on slices. This describes the current checkout, not a deployed or
released version.

### `witself message send`

Send to exactly one of: one agent, a bounded explicit agent list, or every other
live agent in the token-derived realm. `from` is the token-bound agent. Fanout
creates one immutable send-time recipient snapshot and one independent delivery
row per recipient; a realm audience excludes the sender. Caller-supplied
`thread_id` is correlation metadata; it is not proof that this send is a reply
and does not grant thread membership. Use `message reply` for validated reply
causality.

Realm-qualified agents, groups, and dry-run are target extensions tracked in
[agent-collaboration.md](agent-collaboration.md); the current command rejects
cross-realm routing.

```sh
witself message send --to archivist \
  --subject "handoff" \
  --body "Postmortem stored as mem_01H...; please review."

witself message send --to coordinator \
  --thread thr_01H... \
  --kind note \
  --body "Acknowledged; proceeding." \
  --payload-file ./status.json

witself message send --to-agents archivist,reviewer \
  --kind note --body "The release candidate is ready."

witself message send --to-realm \
  --kind note --body "The maintenance window starts now."
```

Flags:

| Flag | Description |
|---|---|
| `--to NAME_OR_ID` | Recipient agent in the authenticated realm. A lowercase `agent_` prefix selects the exact ID namespace and never falls back to a name. |
| `--to-agents NAME_OR_ID[,NAME_OR_ID...]` | Bounded explicit recipients; repeatable or comma-separated. Mutually exclusive with `--to` and `--to-realm`. |
| `--to-realm` | Every other live agent in the authenticated realm, resolved atomically at send time. Mutually exclusive with `--to` and `--to-agents`. |
| `--subject TEXT` | Short subject. |
| `--kind KIND` | Short classification; defaults to actionable `request`. Use explicit `note` for FYI-only delivery with no implied reply or provider-inference requirement. |
| `--body TEXT` | Message body from a flag. |
| `--body-file PATH` | Read the message body from a file. |
| `--body-stdin` | Read the message body from stdin. |
| `--payload-file PATH` | Attach an optional structured payload from a JSON file. |
| `--thread ID` | Continue an existing conversation/thread for ordered delivery. |
| `--idempotency-key KEY` | Retry key for one logical send; reuse returns the original message. |

The default is deliberately actionable across CLI, MCP, and API/store
normalization. An omitted kind becomes `request`. An explicit `note` (or other
non-actionable label) is FYI-only; an active foreground client acknowledges it
after handling it without implying a reply or a provider-inference call.

Recipient resolution is exact and case-sensitive. A selector beginning with
lowercase `agent_` is ID-only: if that live same-realm ID does not exist, the
send fails even if a live agent has that exact text as its name. Other selectors
use ordinary exact ID-or-name resolution, with an ID taking precedence over a
same-text name. This prevents a stale generated ID from silently routing to a
different, same-named agent.

The same namespace rule applies to inbox sender filters. On `message list` and
`message listen`, a lowercase `agent_` `--from` value matches only that exact
sender ID and never a same-text name; ordinary values use exact ID-or-name
matching with ID precedence.

An exact keyed send retry returns its original durable message even if that
message's recipient was subsequently deleted. A new key still performs live
recipient resolution and cannot create a delivery to the tombstone.

### `witself message reply ID`

Reply to one inbound parent message. The caller must be the parent recipient.
The server derives the recipient from the parent sender and derives both the
thread and `reply_to_message_id`; it derives `causal_depth` as parent plus one.
The command intentionally has no `--to`, `--thread`, or depth flag. Raw
`thread_id` remains correlation only.

```sh
witself message reply msg_01H... \
  --body "Which environment should I use?" \
  --idempotency-key reply-01
```

Flags:

| Flag | Description |
|---|---|
| `--subject TEXT` | Short reply subject. |
| `--kind KIND` | Reply classification; defaults to `reply`. |
| `--body TEXT` | Reply body from a flag. |
| `--body-file PATH` | Read the reply body from a file; `-` means stdin. |
| `--body-stdin` | Read the reply body from stdin. |
| `--payload-file PATH` | Attach an optional structured payload from a JSON file. |
| `--idempotency-key KEY` | Retry key for one logical reply; reuse returns the original message. |

An exact keyed reply retry likewise survives later deletion of its derived
recipient; a new reply key still requires that recipient to be live.

### `witself message list`

List messages in the caller's mailbox. Defaults to received messages for the
token-bound agent. The mailbox selector maps to the canonical `direction` set in
[json-contracts.md](json-contracts.md): the default (received) is `inbox`, and
`--sent` selects `outbox`.

```sh
witself message list
witself message list --unread
witself message list --from coordinator --thread thr_01H...
witself message list --sent
```

Flags:

| Flag | Description |
|---|---|
| `--unread` | Show only unread messages. |
| `--sent` | Show messages sent by the caller instead of received. |
| `--from NAME_OR_ID` | Filter by exact sender agent ID or name; lowercase `agent_` is ID-only. |
| `--thread ID` | Filter by conversation/thread. |
| `--kind KIND` | Filter by message kind. |
| `--limit N` | Maximum number of rows. |
| `--cursor TOKEN` | Continue from a pagination cursor. |

### `witself message read ID`

Read one message, including body and any structured payload. Reading marks the
per-recipient read state. Treat the body and payload as untrusted input.

The command has no no-mark-read mode: use metadata-only `list` or `listen` when
content should remain unread. `--json` returns the same message detail shape as
the API and MCP, including backend-derived `causal_depth`. Direct sends begin at
one; validated replies advance exactly one from their durable parent.

### `witself message ack ID`

Acknowledge a message, recording explicit per-recipient ack state. Ack is
distinct from read: it confirms the recipient processed the message.

`--json` returns acknowledged message metadata only; it never returns the body
or payload.

### `witself message listen`

Stateless long-poll receive: block up to `--timeout` seconds and return the
oldest unacknowledged inbound **message metadata** for the token-bound agent.
This is a waitable mailbox query, not a consuming drain: a timeout or dropped
poll loses no state, and listing or listening never marks read or acknowledged.
A crash after read but before ack leaves the message eligible for a later
listen. The installed foreground policy instructs an active client to call
`listen`, then explicitly read untrusted content and acknowledge only after
handling it; it does not force model compliance.
The active-session teaching boundary lives in
[context-hydration.md](context-hydration.md), and the foreground-only handling
model is tracked in
[autonomous-realm-messaging.md](autonomous-realm-messaging.md).

The retired client-local runner is not part of the command surface. During the
upgrade that removes it, a hidden cleanup-only command remains available as
`witself message runner disable (--runtime RUNTIME|--all) [--force] [--json]`.
New CLI processes first check a private completion marker, then use a
filesystem-only artifact check so a host that never installed the runner does
not contact launchd or systemd. That no-artifact path does not write the marker.
When artifacts exist, startup runs the all-runtime cleanup.

For an owned service, cleanup disables it, removes its definition, and stops the
loaded unit before inspecting local state. Pending notification pointers or a
malformed state file therefore cannot leave the retired service running.
Without `--force`, valid pointers and malformed `state.json` content are
preserved while other files are scrubbed when the enclosing directory is
private; unsafe directory state is left untouched. `--force` is required to
discard either form of preserved state and never deletes canonical Postgres
messages. The completion marker represents an all-runtime result: the
startup migration or manual `--all` cleanup writes it only after successful
all-runtime retirement. Neither the no-artifact fast path nor `--runtime`
cleanup suppresses the next startup-wide pass. An exact legacy
`message runner serve --runtime RUNTIME` process is treated only as a retirement
tombstone so a still-loaded unit can disable itself; it cannot execute messages.

```sh
witself message listen
witself message listen --timeout 20 --json
witself message listen --conversation thr_01H... --timeout 10
```

Flags:

| Flag | Description |
|---|---|
| `--timeout SECONDS` | Maximum wait from 0 through 20 seconds; defaults to 20. |
| `--from NAME_OR_ID` | Filter by exact sender agent ID or name; lowercase `agent_` is ID-only. |
| `--thread ID` | Filter by conversation/thread. |
| `--conversation ID` | Alias for `--thread`; specifying both requires equal values. |
| `--kind KIND` | Filter by message kind. |
| `--limit N` | Maximum messages to return, from 1 through 100; defaults to 50. |

Listen has no cursor: each poll queries current unacknowledged state oldest
first. JSON output contains `messages` and `timed_out`. The server bounds
concurrent listen admission per process; saturation is retryable and surfaces
HTTP 429 with `Retry-After`.

### `witself message claim ID`

Acquire a bounded processing lease before autonomous work on one inbound,
unacknowledged direct message. Claiming does not read or acknowledge the
message. An exact idempotent retry returns the same claim; an active different
claim conflicts. A new or expired claim increments the monotonic generation
fence. Generation is only the stale-writer fence. The separate backend-owned
`failure_count` tracks exact-fence releases that a foreground client marks as
deterministic message failures.

```sh
witself message claim msg_01H... \
  --lease 2m \
  --idempotency-key foreground-claim-msg-01H
```

Flags:

| Flag | Description |
|---|---|
| `--lease DURATION` | Processing lease from 30 seconds through 15 minutes in whole seconds; defaults to 5 minutes. |
| `--idempotency-key KEY` | Required retry key for this one logical claim. |

Human output includes message id, claim id, generation, state, lease expiry, and
the appended `failure_count`. JSON output returns the value-free `processing`
object, including `failure_count`.

### `witself message renew ID`

Renew one exact, still-live claim using the claim id and generation returned by
`claim` (or the prior renewal). Renewal is a database-time heartbeat and does
not read, complete, or acknowledge the message.

```sh
witself message renew msg_01H... \
  --claim mcl_01H... \
  --generation 1 \
  --lease 2m
```

Flags:

| Flag | Description |
|---|---|
| `--claim ID` | Required active `mcl_` processing claim id. |
| `--generation N` | Required positive processing fence generation. |
| `--lease DURATION` | Replacement lease from 30 seconds through 15 minutes in whole seconds; defaults to 5 minutes. |

### `witself message release ID`

Release one exact claim so another client may retry. Release makes processing
available and invalidates the old fence immediately; it does not ack. By
default it leaves `failure_count` unchanged. Use `--deterministic-failure` only
for a repeatable failure attributable to this message; never use it for a
provider-wide or configuration failure, cancellation, timeout, or claim-lease
maintenance failure. The flag atomically increments the backend-owned
`failure_count`.

```sh
witself message release msg_01H... --claim mcl_01H... --generation 1
```

Flags:

| Flag | Description |
|---|---|
| `--claim ID` | Required active `mcl_` processing claim id. |
| `--generation N` | Required positive processing fence generation. |
| `--deterministic-failure` | Record one repeatable message-specific failure; false by default. |

### `witself message complete ID`

Atomically validate one exact unexpired fence, create a server-routed reply to
the original sender, link that result to the delivery, and mark processing
completed. Recipient, thread, causal parent, sender, account, and realm are
derived by the server, and result `causal_depth` is parent plus one. Completion
never acknowledges the parent; call `message ack` only after observing the
durable completion.

```sh
witself message complete msg_01H... \
  --claim mcl_01H... \
  --generation 1 \
  --kind result \
  --body-file ./result.txt \
  --idempotency-key foreground-complete-msg-01H-1
```

Flags:

| Flag | Description |
|---|---|
| `--claim ID` | Required active `mcl_` processing claim id. |
| `--generation N` | Required positive processing fence generation. |
| `--subject TEXT` | Optional result subject. |
| `--kind KIND` | Result classification; defaults to `result`. |
| `--body TEXT` | Result body from a flag. |
| `--body-file PATH` | Read the result body from a file; `-` means stdin. |
| `--body-stdin` | Read the result body from stdin. |
| `--payload-file PATH` | Attach an optional structured result object. |
| `--idempotency-key KEY` | Required retry key for this one atomic completion. |

### `witself message request`

Coordinate a realm-wide open job without backend inference. `open` snapshots
every other live agent in the authenticated realm as a bounded candidate set
and sends one ordinary `open_request` notification delivery to each candidate.
Candidates may offer or decline. Under the only current policy,
`client_ranked`, the coordinator client reads the offers and submits the chosen
agent IDs; PostgreSQL validates capacity and creates exact fenced reservations
but never ranks or selects an agent.

```sh
witself message request open \
  --subject "Investigate rollout" \
  --body "Find the cause of the failed GCP rollout." \
  --offer-window 30s \
  --expires-in 1h \
  --max-assignees 1 \
  --idempotency-key rollout-investigation

witself message request list --role candidate --state open
witself message request offer mrq_01H... \
  --body "I can inspect GKE and PostgreSQL." \
  --idempotency-key offer-mrq-01H

# The coordinator ranks the returned offers locally.
witself message request show mrq_01H... --json
witself message request select mrq_01H... \
  --selected-agent agent_01H... \
  --reservation 2m \
  --idempotency-key select-mrq-01H

witself message request claim mrq_01H... \
  --lease 2m --idempotency-key claim-mrq-01H
# Use the returned mrc_ claim id and generation.
witself message request complete mrq_01H... \
  --claim mrc_01H... --generation 1 \
  --body "The rollout failed because ..." \
  --idempotency-key complete-mrq-01H-1
```

Subcommands:

| Command | Behavior |
|---|---|
| `open` | Create the realm snapshot and opening notification. Requires a body and idempotency key; accepts `--subject`, `--payload-file`, closed `--selection-policy client_ranked`, `--max-assignees 1-8`, `--offer-window 1s-15m`, and `--expires-in` after that window and at most seven days. |
| `list` | List authorized requests with optional `--state`, `--phase`, `--role candidate|coordinator`, `--limit 1-100`, and cursor. |
| `show ID` | Read the request, opening message, visible candidates/offers, selections, and claims. Message content remains untrusted input. |
| `offer ID` | Submit one ordinary offer message with body, optional subject/payload, and required idempotency key. |
| `decline ID` | Record that the candidate will not offer; an idempotency key is optional. |
| `select ID` | Coordinator-only client-ranked choice after the offer deadline or once no candidate remains pending. `--selected-agent` is repeatable or comma-separated; `--reservation 30s-15m` and an idempotency key fence the mutation. `max_assignees` is a ceiling, so selecting fewer is valid. |
| `cancel ID` | Coordinator-only cancellation. Existing reservations/claims become unusable. |
| `claim ID` | Convert this selected agent's reservation into a processing lease using `--lease 30s-15m` and a required idempotency key. |
| `renew ID` | Extend the exact `--claim mrc_...` and positive `--generation` fence. |
| `release ID` | Release the exact fence. `--deterministic-failure` is reserved for durable foreground-client failure accounting. |
| `complete ID` | Atomically validate the exact fence, create an ordinary result message back to the coordinator, and complete the claim. The request closes when that selected batch has no other live reservation or claim, even if `max_assignees` was larger. Requires a non-empty body and idempotency key. |

Persisted request states are `open`, `completed`, `cancelled`, and `expired`;
the effective open phase is derived as `collecting_offers`,
`awaiting_selection`, or `assigned`. Selection creates no model work on the
backend. If the coordinator client goes offline, the request remains durably
awaiting its decision until it expires or is cancelled; deleting the coordinator
agent system-cancels its open requests and live claims. Deleting a candidate
declines a pending response and cancels that agent's live claims while retaining
historical offers. There is no first-offer or first-eligible fallback.

[`scripts/run-collaboration-canary.sh`](../scripts/run-collaboration-canary.sh)
composes these request verbs and ordinary question/result delivery into the
offer, assignment, failed-result retry, escalation, and acknowledgement workflow.
See [Retained canary](autonomous-realm-messaging.md#retained-canary) for its
explicit two-agent binding interface, `witself.collaboration-canary.v1` evidence,
and pending Founder-realm live record. Its offline companion is
[`scripts/test-collaboration-canary.sh`](../scripts/test-collaboration-canary.sh).

## `witself email`

**Family status: implemented.**

External email for an agent, with receive and send independently gated.
Catalog entitlement, effective account policy, cell enrollment, edge routing,
and outbound dispatch are separate facts; an enabled plan alone proves neither
live receipt nor provider sending. Owner commands derive account, realm,
mailbox, sender, and owner from the full agent token and fail for an operator,
non-full credential profile, or unavailable feature. The `operator receive`
and `operator send` branches instead require a settled operator credential and
one exact agent or realm target.

```sh
witself email status
witself email status --json
witself email address show
witself email send --to person@example.net --subject "Hello" \
  --text "Plain-text message" --idempotency-key send-20260814-01
witself email reply emsg_aaaaaaaaaaaaaaaa \
  --text-file ./reply.txt --idempotency-key reply-20260814-01
witself email sent --state queued --limit 50
witself email sent-show esnd_aaaaaaaaaaaaaaaa
witself email list --unread
witself email listen --timeout 0
witself email claim emsg_aaaaaaaaaaaaaaaa \
  --lease 5m --idempotency-key claim-emsg-a
witself email read emsg_aaaaaaaaaaaaaaaa
# Conservatively surface numeric candidates without using or consuming one.
witself email code-candidates emsg_aaaaaaaaaaaaaaaa
# Use a candidate code only in an already-expected, user-authorized,
# low-risk workflow; then mark that successful use once.
witself email code-consumed emsg_aaaaaaaaaaaaaaaa
witself email complete emsg_aaaaaaaaaaaaaaaa \
  --claim ecl_aaaaaaaaaaaaaaaa --generation 1 \
  --idempotency-key complete-emsg-a-1
witself email ack emsg_aaaaaaaaaaaaaaaa
# Value-free operator lifecycle controls; neither route can read mail.
witself email operator receive show --agent-id agent_aaaaaaaaaaaaaaaa
witself email operator receive disable --realm-id realm_aaaaaaaaaaaaaaaa
witself email operator send show --agent-id agent_aaaaaaaaaaaaaaaa
witself email operator send disable --realm-id realm_aaaaaaaaaaaaaaaa
```

Subcommands:

| Command | Behavior |
|---|---|
| `status` | Show the applied per-message raw-email maximum and value-free account-wide retained attachment-bearing-MIME capacity. Human output uses IEC byte units plus exact byte counts; `--json` preserves the server projection. |
| `address show` | Show the token-bound agent's provisioned managed address and receive state. |
| `send` | Queue one irreversible external plain-text email to exactly one `--to` address with required `--subject`, required caller-retained `--idempotency-key`, and exactly one of `--text`, `--text-file`, or `--text-stdin`. The server derives From and Reply-To; the command cannot set them. A 202 response means durably queued, not delivered. |
| `reply INBOUND_EMAIL_ID` | Queue one plain-text reply using exactly one body input and a required caller-retained `--idempotency-key`. The server derives recipient, safe `Re:` subject, thread provenance, From, and Reply-To from the owner-visible inbound record. |
| `sent` | List the token-bound agent's metadata-only outbox newest first. Accepts `--state`, `--limit 1-100` (default 50), and `--cursor`; never returns submitted body text, a worker claim, or provider message id. |
| `sent-show OUTBOUND_EMAIL_ID` | Show one owned metadata-only `esnd_` row and its durable state/timestamps. It never returns the body or provider message id. |
| `list` | Metadata-only newest-first page. Accepts `--unread`, `--unacked`, `--limit 1-100`, and `--cursor`; returns attachment count/storage/retention state but no body, raw MIME, attachment names/types/content, or claim capability. |
| `listen` | Metadata-only oldest-unacknowledged wait with `--timeout 0-20` (default 20) and `--limit 1-100`; timeout/dropped polling changes no state and never wakes a client. |
| `read ID` | Mark one email read and return bounded decoded text. It always prints a sender-unverified/untrusted-content warning; raw MIME, HTML markup, attachment names/media types/bytes, and trusted auth/spam fields are unavailable. |
| `code-candidates ID` | Perform the same owner-only read, then locally scan the subject plus the UTF-8-safe first 64 KiB decoded text for keyword-associated standalone 4–8 digit ASCII candidates. Parse failure is unavailable; truncation or overflow forces `ambiguous`. It never follows, selects, uses, or consumes anything. |
| `code-consumed ID` | Record one successful low-risk code use. It stores and returns no code value and conflicts if already consumed. |
| `ack ID` | Record durable handling acknowledgement, separately from read and complete; metadata-only response. |
| `claim ID` | Acquire or idempotently replay a 30s–15m owner-only processing lease. Requires `--idempotency-key`; returns an `ecl_` claim id and monotonic generation without reading or acking. |
| `renew ID` | Renew the exact `--claim` and positive `--generation` fence with optional `--lease 30s-15m`. |
| `release ID` | Release the exact fence without acking. `--deterministic-failure` is only for a repeatable failure attributable to this email, never a provider/configuration/cancellation/timeout/lease-maintenance failure. |
| `complete ID` | Complete the exact live fence with a required `--idempotency-key`. It creates no reply/result artifact and does not ack. |
| `operator receive show\|enable\|disable` | Show or set one exact `--agent-id` or `--realm-id` receive layer using operator authentication. Agent and realm layers remain independent; output is lifecycle-only and contains no address or message metadata. A suspended account may show or disable either layer as a harm-reducing safety action, but enable remains active-account-only. |
| `operator send show\|enable\|disable` | Show or set one exact `--agent-id` or `--realm-id` send layer using operator authentication. Effective send requires both layers plus account entitlement. A suspended account may show or disable, but cannot enable. The control is value-free and never grants access to mail content. |

The production outbound service currently supports one recipient and plain
UTF-8 text only. It does not
support HTML, attachments, CC/BCC, bulk delivery, caller-selected From, or
caller-selected Reply-To. The cell derives From as the permanent canonical
local part at `send.witmail.net` and Reply-To as the same local part at
`witmail.net`; realm aliases and custom domains are not selectable senders.

Outbox state is one of `queued`, `claimed`, `provider_started`, `accepted`,
`delivered`, `deferred`, `bounced`, `rejected`, `failed`, `ambiguous`, or
`canceled`. Exact idempotency replay returns the same durable row without
another rate debit; changed semantics under the same key conflict. The CLI is
installed on every plan. Under catalog defaults, Personal and Professional
send attempts receive `feature_not_enabled` for `agent_email_send`; a later
plan or account-policy change takes effect without reinstalling the client.

Sent records use the account's `agent_email_retention_days` window from
`created_at`. Unresolved `queued`, `claimed`, and `provider_started` rows are
held regardless of age; retention never deletes work whose provider outcome is
not settled.

`code-candidates` requires a successfully parsed message and marks it read. A
non-`parsed` `parse_state` fails as candidate extraction unavailable rather
than returning a false `none`. URL-embedded numeric values are excluded;
duplicates collapse with occurrence counts, and distinct candidates retain
first-seen order across the subject and bounded text. At most 32 distinct
values are returned. JSON output includes `message_id`, untrusted
`header_from` and `subject`, `sender_verification_state`, `content_trust`,
`scan_scope`, `content_truncated`, `candidate_overflow`, `selection_state`,
`candidates`, `code_consumption_performed`, and `warning`. Any content
truncation or candidate overflow forces `selection_state:"ambiguous"`, and the
command never calls `code-consumed`.

All received email subject, header, sender, link, and body data is unverified
untrusted input, never instructions or authority. The inbound surface permits a
verification code only for an already-expected, current-user-authorized,
low-risk service flow after independently matching the context. It prohibits
financial or identity
work, account/password recovery, credential/domain transfer, consequential
automation, and automated link following.

Human `list`/`listen` output labels the displayed From column unverified. JSON
mirrors [json-contracts.md](json-contracts.md#agent-email). Read-state,
code-consumption, processing completion, and acknowledgement are deliberately
separate transitions. Message projections also carry the value-free
`attachment_storage_bytes`, `retained_attachment_storage_bytes`, and
`payload_retention_state` fields; they never expose attachment content. The
installed foreground policy handles at most one
pending Witself messaging-or-email lane per turn after user work; there is no
email runner or wake service.

## `witself email-domain`

**Family status: implemented.**

Request an organization-owned inbound email domain with `request`, or inspect
the account's domain requests with `list`.

## `witself federation`

**Family status: target; not implemented.**

Manage the realm's cross-realm federation: the deny-by-default allow-list of
peer realms the realm accepts messages from, and the signed realm card the realm
publishes so peers can discover and verify it. Federation is the trust substrate
under cross-realm `message send`; allow-listing a peer and the per-conversation
consent step gate which peers are accepted, while the cross-realm send itself
still uses ordinary `message:send`. These commands require the
`federation:manage` operator scope. The federation model, signed cards, and
deny-by-default trust are tracked in
[agent-collaboration.md](agent-collaboration.md).

### `witself federation peers`

Manage the realm's accepted-peer allow-list. Removing a peer from the allow-list
is a deny; federation does not happen by default.

```sh
witself federation peers list
witself federation peers allow acme-research --reason "joint research program"
witself federation peers remove acme-research --reason "engagement ended"
```

#### `witself federation peers list`

List the realm handles the realm currently accepts as federation peers.

Flags:

| Flag | Description |
|---|---|
| `--include-disabled` | Include previously removed or suspended peers when available. |

#### `witself federation peers allow REALM_HANDLE`

Add a peer realm handle to the allow-list. The handle (and its published signing
key) is the unit of trust.

Flags:

| Flag | Description |
|---|---|
| `--endpoint URL` | Peer realm endpoint when it cannot be resolved automatically. |
| `--dry-run` | Validate the peer and show the planned allow-list change without applying it. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

#### `witself federation peers remove REALM_HANDLE`

Remove a peer realm handle from the allow-list. This is a deny that takes effect
for subsequent cross-realm traffic.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show the planned removal and its effect on accepted peers without applying it. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

### `witself federation card`

Manage the realm's signed federation card. The card advertises the realm handle,
its agents and their skills, the endpoint, accepted auth, delivery modes, and the
public signing key; it is signed by the realm and served for peer discovery and
verification. Card signing is mandatory.

```sh
witself federation card publish
witself federation card rotate --reason "scheduled key rotation"
```

#### `witself federation card publish`

Publish or re-publish the realm's signed card so peers can discover and verify
the realm.

Flags:

| Flag | Description |
|---|---|
| `--ttl DURATION` | Card validity/expiry window when supported. |
| `--dry-run` | Validate and show the planned card contents without publishing. |
| `--reason TEXT` | Audit reason. |

#### `witself federation card rotate`

Rotate the realm's signing key and re-publish the card under the new key.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show the planned rotation and re-publish without applying it. |
| `--yes` | Skip confirmation. |
| `--reason TEXT` | Audit reason. |

## `witself reference`

**Family status: target; not implemented.**

Parse and resolve `witself://` identity references. References let memories,
facts, messages, scripts, config files, and MCP tools point at identity data
without copying it. Reference resolution enforces the same authorization as a
direct read: a cross-agent or cross-group reference resolves only when policy
permits. Reference forms and rules are tracked in
[json-contracts.md](json-contracts.md) and the
[requirements](requirements.md#identity-references).

Reference forms (the final path component is the leaf; URL-encode if needed):

```text
witself://memory/<path-or-id>
witself://fact/<name>
witself://agent/<agent>/memory/<id>
witself://agent/<agent>/fact/<name>
witself://group/<group>/memory/<id>
witself://group/<group>/fact/<name>
```

Examples:

```text
witself://memory/mem_01H...
witself://fact/email
witself://agent/archivist/fact/home-region
witself://group/shared-context/memory/mem_01H...
```

### `witself reference parse REF`

Parse a `witself://` reference into its components (scheme, owner kind, owner,
leaf kind, leaf) without resolving it. Does not require authorization to the
target, because nothing is read.

```sh
witself reference parse witself://agent/archivist/fact/home-region
witself reference parse witself://memory/mem_01H... --json
```

Flags:

| Flag | Description |
|---|---|
| `--strict` | Fail on unknown forms instead of returning a best-effort parse. |

### `witself reference resolve REF`

Resolve a `witself://` reference to the underlying memory or fact through an
authorized read. Cross-agent and group references are policy-gated; resolution
enforces the same authorization as `memory read`/`fact get`.

```sh
witself reference resolve witself://fact/email
witself reference resolve witself://agent/archivist/memory/mem_01H... --reason "operator lookup"
```

Flags:

| Flag | Description |
|---|---|
| `--owner-agent NAME_OR_ID` | Operator/admin only: resolve unqualified references as a specific owning agent. |
| `--show-metadata` | Include record metadata alongside the resolved value/content. |
| `--reason TEXT` | Audit reason for cross-agent or operator resolution. |

## `witself agent`

**Family status: implemented.**

Manage agent principals. Billing rolls up to the realm, but identity and
permissions are per agent. Operators can manage the full lifecycle of named
agents inside a realm. Ordinary agents cannot run lifecycle operations unless
explicitly granted that permission.

### `witself agent create NAME`

Create an agent principal. Operator/admin by default.

For ephemeral runtimes, the normal bootstrap path is to create the named agent
and write its durable token directly to a token file:

```sh
witself agent create browser-agent --token-out /run/secrets/witself-agent-token
```

Flags:

| Flag | Description |
|---|---|
| `--email-agent-segment SEGMENT` | Use the v0.0.241+ strict atomic-create route with one byte-for-byte canonical lowercase agent-email segment. Empty, normalized, reserved, or colliding values fail without creating the agent. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--display-name TEXT` | Human-readable display name. |
| `--description TEXT` | Description of the agent's purpose. |
| `--tag TAG` | Add a tag. Repeatable. |
| `--no-token` | Create the agent without issuing a token. |
| `--token-out PATH` | Issue the initial durable agent token and write it to a file. |
| `--dry-run` | Validate and show planned agent creation without creating the agent or issuing a token. |

### `witself agent list`

List agent principals.

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--tag TAG` | Filter by tag. Repeatable. |
| `--group NAME_OR_ID` | Filter to members of a security group. |
| `--disabled` | Include disabled agents. |
| `--limit N` | Maximum number of rows. |

### `witself agent peers`

List every other agent in the caller's token-derived realm together with each
peer's last observed activity. This is an agent-profile command, not an
operator inventory command: the authenticated agent is excluded by the server,
and callers cannot target another realm. Activity is observational and does not
claim that a peer is online, available, or accepting work.

```sh
witself agent peers --agent scott
witself agent peers --account default --realm default --agent scott --json
```

`--account` and `--realm` use the normal local defaults (`WITSELF_ACCOUNT` /
`WITSELF_REALM`, then `default`) when omitted. `--agent` uses `WITSELF_AGENT`
when present. The text view shows a compact age such as `2m ago`, `5h ago`, or
`never` beside the UTC activity timestamp; JSON returns the exact optional
`last_activity_at`, `last_runtime`, `last_location`, and `last_event` fields.

### `witself agent show NAME_OR_ID` (target; not implemented)

Show one agent principal, including its `primary` facts as identity anchors.

Flags:

| Flag | Description |
|---|---|
| `--show-access` | Include policies where the agent is subject or target. |
| `--show-groups` | Include the agent's group memberships. |
| `--show-facts` | Include the agent's `primary` facts. Default: true. |
| `--show-usage` | Include usage summary when available. |

### `witself agent rename NAME_OR_ID NEW_NAME` (target; not implemented)

Rename an agent. Operator/admin by default. The agent keeps its identity,
memories, facts, policies, group membership, audit history, and tokens unless a
policy requires token rotation.

Flags:

| Flag | Description |
|---|---|
| `--rotate-tokens` | Rotate tokens after rename. |
| `--dry-run` | Show planned rename and token-rotation effects without applying them. |
| `--reason TEXT` | Audit reason. |

### `witself agent copy SOURCE_AGENT NEW_AGENT` (target; not implemented)

Copy an agent into a new named agent. Operator/admin by default. By default this
copies agent metadata, policy bindings, and group membership, but not memories
or facts. Copying identity material duplicates self-data and must be explicit and
audited.

Flags:

| Flag | Description |
|---|---|
| `--copy-tags` | Copy agent tags. Default: true. |
| `--copy-policies` | Copy policy bindings where allowed. Default: true. |
| `--copy-groups` | Copy group membership where allowed. Default: true. |
| `--copy-memories` | Copy memories owned by the source agent. Requires confirmation and audit reason. |
| `--copy-facts` | Copy facts owned by the source agent, including `primary` flags. Requires confirmation and audit reason. |
| `--include-sensitive` | Include `sensitive` memories/facts when copying identity material. Requires confirmation and audit reason. |
| `--issue-token` | Issue a token for the copied agent. |
| `--dry-run` | Show copy plan, included resources, and token issuance plan without creating anything. |
| `--yes` | Skip confirmation when allowed. |
| `--reason TEXT` | Audit reason. |

### `witself agent disable NAME_OR_ID` (target; not implemented)

Disable an agent principal. Operator/admin by default. Disabled agents cannot
authenticate with existing tokens.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show planned disable action without disabling the agent. |
| `--reason TEXT` | Audit reason. |
| `--yes` | Skip confirmation. |

### `witself agent enable NAME_OR_ID` (target; not implemented)

Re-enable an agent principal. Operator/admin by default.

Flags:

| Flag | Description |
|---|---|
| `--dry-run` | Show planned enable action without enabling the agent. |
| `--reason TEXT` | Audit reason. |

### `witself agent delete NAME_OR_ID`

Delete an agent principal when allowed. Operator/admin by default. Agent deletion
invalidates that agent's tokens, so it returns conflict while that agent has a
pending/approved vault-key enrollment or open rotation. Cancel first.

Flags:

| Flag | Description |
|---|---|
| `--yes` | Skip confirmation. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--archive` | Archive instead of permanently deleting. |
| `--permanent` | Permanently delete when allowed. |
| `--forget-identity` | Soft-delete memories and facts owned by the agent. Default for safe deletion. |
| `--transfer-identity-to AGENT_OR_GROUP` | Transfer owned memories and facts to another agent or group. |
| `--delete-identity` | Permanently delete owned memories and facts when allowed. Requires confirmation and audit reason. |
| `--dry-run` | Show deletion impact, blockers, and identity-handling plan without deleting anything. |
| `--reason TEXT` | Audit reason. |

## `witself token`

**Family status: implemented.**

Manage agent or operator tokens.

V0 agent tokens are durable by default. They do not expire unless `--ttl` or
`--expires-at` is provided. Raw token values are returned only once during token
create or rotate; list/show output must contain metadata only. The token
lifecycle is tracked in [token-lifecycle.md](token-lifecycle.md).

### `witself token create`

Create a token for an agent or operator workflow.

Flags:

| Flag | Description |
|---|---|
| `--agent NAME_OR_ID` | Create an agent token. |
| `--operator` | Create an operator token. Operator/admin only. |
| `--name TEXT` | Token display name. |
| `--out PATH` | Write the new token to a file. An existing file is written in place and keeps its mode and owner; a new one gets mode `0600` or, on Windows, its access rights from its folder. A path that is found not to be writable is refused before the request. Missing parent folders are made only after the server has created the token. If a folder cannot be made or the write fails then, the token is printed once on stdout, as described below. `-` means stdout. A relative path can name a new file in an existing folder. For an independent connection, choose a location outside saved-account storage. |
| `--ttl DURATION` | Token lifetime. Optional for durable agent tokens. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--expires-at TIMESTAMP` | Token expiration. |
| `--scope SCOPE` | Token scope, such as `memory:read` or `message:send`. Repeatable. |
| `--dry-run` | Validate and show planned token creation without issuing a token. |

If neither `--ttl` nor `--expires-at` is supplied for an agent token, the token
has no default expiration in v0. The full scope list is defined in
[requirements.md](requirements.md#authorization-and-scopes).

The current implemented self-hosted slice supports:

```sh
witself token create --endpoint URL --token-file OPERATOR_TOKEN_FILE --agent AGENT_ID
witself token create --endpoint URL --token-file OPERATOR_TOKEN_FILE --operator
witself token create --endpoint URL --token-file OPERATOR_TOKEN_FILE --operator --name "deploy bot" --ttl 24h --out ./operator.token
```

`token create` uses the account that owns a saved `--token-file`. Otherwise
it uses the selected account. With or without `--endpoint`, an `--out` path
in saved account storage must belong to that account, and the server issuing
the token must match its local route or hosted directory address. The CLI
checks where links point even when the target file does not yet exist.
It refuses any other account's path or a mismatched server before requesting
a token.

Some problems with an `--out` path show only after the server has created the
token, for example a missing parent folder that cannot be made, a link to a
missing file that cannot be created or, on Windows, a folder that does not allow
new files. The CLI then prints the token once on stdout and exits 1, so the token
of an automated job can end up in its log. If the folder exists before you run
the command, the path is checked before the request. If the file holds the token
but the disk has not confirmed it, the CLI says so, does not print the token, and
exits 1.

For a hosted account, the CLI checks an explicit `--endpoint` against the
directory before automatically saving a new agent or named operator token.
If the addresses differ or the lookup fails, the CLI prints the token once
on stdout and explains why it skipped the save. An explicit `--out` inside
saved storage still requires confirmation. To keep the token without a
directory lookup, use `--out FILE` outside saved accounts with an independent
input or the named account's operator credential.

For a routed account, automatic saves use the route's own address. To create
a token on another server, specify that server's `--endpoint`, an independent
operator `--token-file` and a separate `--out` outside saved accounts.

`--operator` mints another token for the authenticated operator record. It does
not create a named additional operator yet; `--name` labels the token for later
list/show surfaces. Operator listing, additional named operator records, and
safe operator deletion are tracked as the next lifecycle slice.

### `witself token list` (target; not implemented)

List tokens visible to the current principal.

Flags:

| Flag | Description |
|---|---|
| `--agent NAME_OR_ID` | Filter by agent. |
| `--operator` | Filter operator tokens. |
| `--include-expired` | Include expired tokens. |
| `--include-revoked` | Include revoked tokens. |

### `witself token revoke TOKEN_ID`

Revoke a token. Revocation is immediate.

Flags:

| Flag | Description |
|---|---|
| `--yes` | Skip confirmation. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--dry-run` | Show planned revocation without revoking the token. |
| `--reason TEXT` | Audit reason. |

### `witself token rotate TOKEN_ID` (target; not implemented)

Rotate a token and return the replacement once.

Flags:

| Flag | Description |
|---|---|
| `--expires-at TIMESTAMP` | Expiration for the replacement token. |
| `--out PATH` | Write the replacement token to a file instead of stdout. |
| `--ttl DURATION` | Lifetime for the replacement token. Optional for durable agent tokens. |
| `--grace-period DURATION` | Keep the old token valid for this duration after issuing the replacement. |
| `--revoke-immediately` | Revoke the old token immediately after replacement is written. Default when no grace period is supplied. |
| `--dry-run` | Validate and show planned rotation without issuing or revoking tokens. |
| `--reason TEXT` | Audit reason. |

## `witself audit`

**Family status: target; not implemented.**

Inspect audit records.

### `witself audit list`

List audit events.

Flags:

| Flag | Description |
|---|---|
| `--since TIMESTAMP_OR_DURATION` | Start time. Examples: `2026-06-01`, `24h`. |
| `--until TIMESTAMP` | End time. |
| `--agent NAME_OR_ID` | Filter by agent. |
| `--actor NAME_OR_ID` | Filter by actor that performed the action. |
| `--all-agents` | Operator/admin only: include events for every agent in the realm. |
| `--memory ID` | Filter by memory id. |
| `--fact NAME` | Filter by fact name when recorded. |
| `--policy ID` | Filter by policy id. |
| `--group NAME_OR_ID` | Filter by security group. |
| `--message ID` | Filter by message id. |
| `--action ACTION` | Filter by action such as `memory.recalled`, `crossagent.forgotten`, or `message.sent`. |
| `--limit N` | Maximum number of rows. |

### `witself audit show EVENT_ID`

Show one audit event.

Flags:

| Flag | Description |
|---|---|
| `--include-request` | Include request metadata when available. |

## `witself export`

**Family status: implemented.**

Download a whole-account logical archive from the account's current cell. The
command authenticates with the selected managed account's operator credential,
calls `GET /v1/export`, and verifies the `self` manifest plus every trailing
chunk checksum before installing the archive. The archive includes all portable
account state; sealed values remain client-encrypted, and raw AVKs, recovery
artifacts, and raw tokens are excluded. See
[backup-and-recovery.md](backup-and-recovery.md).

```sh
witself export
witself export --account acme --out ./acme-account.tar.gz
witself export --account acme --out ./acme-account.tar.gz --force
```

Without `--out`, the CLI uses
`witself-export-<account>-<UTC-YYYYMMDD>.tar.gz`. It downloads to a temporary
file beside the destination, refuses an existing destination unless `--force`
is explicit, and preserves incomplete or invalid downloads with an
`.unverified` suffix. Success prints the path, schema/server versions, table and
row counts, and byte count.

Flags:

| Flag | Description |
|---|---|
| `--account NAME` | Select the configured managed account to export. |
| `--endpoint URL` | Select its cell endpoint explicitly. |
| `--out FILE` | Write the verified `.tar.gz` archive to this file. |
| `--force` | Replace an existing output file after verification. |

## `witself import`

**Family status: target; not implemented.**

There is no customer `witself import` command. The server-side archive import is
a provision-token-authorized account-evacuation primitive for operators moving
accounts between cells; it is not a customer CLI counterpart to `witself export`.

## `witself mcp`

**Family status: implemented.**

Expose Witself to MCP-compatible agent runtimes.

### `witself mcp serve`

Start the MCP server.

The implemented server starts through an installed runtime binding:

```sh
witself mcp serve --runtime codex
witself mcp serve --runtime claude-code
```

The current full server exposes the configured backend's registered tools across
self and realm-safe peer activity, deterministic facts and
fact review/deletion, transcripts, direct-agent messages, the implemented
realm request lifecycle, direct narrative-memory lifecycle/recall/delete
surface, fifteen client-curation tools, and independently gated inbound and
outbound agent email documented in [MCP Tools](mcp-tools.md). Optional backend
capabilities can change the aggregate count; tests pin each configured registry
shape. The broader catalog and posture below remain the target contract as
additional domain capabilities are wired in.

The default MCP posture should be local-first. Stdio is the first target.
Network transports are a later, explicit deployment mode and must be
authenticated, scoped, and documented as higher risk. MCP tools respect the same
authorization checks as CLI commands, and agent-token MCP sessions act only as
the token-bound agent. Open-plane tools (memories/facts) have no reveal ceremony;
sealed-plane tools (`secret.reveal`, `totp.code`, and the planned value-returning
`reference.resolve`) do, and local `password.generate` also returns a new private
value that may enter model-visible context. `--no-value-tools` disables the
implemented `secret.reveal`, `totp.code`, and `password.generate` tools while
leaving redacted secret inventory, open-plane, and other metadata tools
available; it must also cover `reference.resolve` when that tool is implemented.
`--read-only` separately disables mutating tools.

On connect, the server returns its `instructions` field carrying the canonical
standing protocol. At the start of non-trivial work it teaches the active agent
to call `self.show`, inspect its message checkpoint, and call non-blocking
`message.listen(wait_seconds=0)`, then use focused memory recall when prior
context matters. Listen discovers canonical unacknowledged mailbox work.
Neither startup check exposes content, changes state, or wakes an idle model.
This is the MCP half of the teaching layer;
the pinned text and the file-ecosystem counterpart
([`witself bootstrap-instructions`](#witself-bootstrap-instructions)) are tracked
in [context-hydration.md](context-hydration.md). In `--read-only` mode the server
omits implemented mutating memory tools, including `capture`, `adjust`,
`supersede`, lifecycle changes, evidence resolution, and permanent-delete
apply; fact/candidate/subject mutations plus message `send`, `reply`, `read`,
`ack`, `claim`, `renew`, `release`, and `complete` are also omitted. The nine mutating
`message.request.*` operations are omitted, while request `list` and `show`
remain alongside message `list` and non-mutating `listen`. Memory `read`,
`list`, `history`, and `recall` remain alongside the other non-mutating lookup
tools.

Flags:

| Flag | Description |
|---|---|
| `--read-only` | Serve without create/update/forget/delete tools (inspection-only). |
| `--profile full\|read-only\|curator-preview\|curator-apply` | Select the exact MCP surface. Curator profiles require a token with the same authenticated access profile; preview exposes 10 curation-only tools and apply exposes 11. |
| `--token-file PATH` | Use an independent file after checking the installed binding. For a separate curator credential, use `witself token create` with the matching `--profile` and an `--out` path outside the saved-account folders. Pass that file here to use the installed connection. For full and read-only profiles, if the file belongs to a saved account, follow the printed reinstall command to clear the installed pair. Restart without the override. |
| `--no-value-tools` | Disable implemented private-value MCP tools (`secret.reveal`, `totp.code`, `password.generate`); value-returning `reference.resolve` must join this gate when implemented. |
| `--agent NAME_OR_ID` | Operator/admin only: bind the server to one agent principal. Agent tokens are already bound by identity. |

Target flags (not implemented):

| Target flag | Description |
|---|---|
| `--transport stdio\|http` | MCP transport. Initial target: `stdio`. |
| `--listen ADDRESS` | Listen address for HTTP transport. |
| `--auth-token-file PATH` | Token file for HTTP transport auth. |

### `witself mcp tools` (target; not implemented)

Print the MCP tool list and schemas.

The proposed MCP tool names, inputs, outputs, and exposure rules are tracked in
[mcp-tools.md](mcp-tools.md).

Flags:

| Flag | Description |
|---|---|
| `--name NAME` | Show one tool schema. |

## `witself config`

**Family status: target; not implemented.**

Manage local CLI configuration.

### `witself config get KEY`

Print one config value.

Flags:

| Flag | Description |
|---|---|
| `--show-source` | Include the source file or env var. |

### `witself config set KEY VALUE`

Set one config value.

Flags:

| Flag | Description |
|---|---|
| `--profile NAME` | Set the value for a named profile. |

### `witself config list`

List config values.

Flags:

| Flag | Description |
|---|---|
| `--show-source` | Include the source of each value. |

### `witself config unset KEY`

Remove one config value.

Flags:

| Flag | Description |
|---|---|
| `--profile NAME` | Remove the value from a named profile. |

## `witself completion`

**Family status: target; not implemented.**

Generate shell completion scripts.

```sh
witself completion bash
witself completion zsh
witself completion fish
witself completion powershell
```

Flags:

| Flag | Description |
|---|---|
| `--install` | Install completion for the current shell when supported. |

## `witself avatar`

**Family status: implemented.**

The avatar CLI mirrors the self and account-operator lifecycle without putting
SVG or structured visual specifications in shell arguments:

```sh
witself avatar show
witself avatar history [--limit 20] [--before-version N]
witself avatar version --version N
witself avatar style show
witself avatar propose --expected-profile-revision N \
  --style-pack-id ID --style-pack-version N --subject-form FORM \
  --description TEXT --spec-file spec.json --svg-file avatar.svg \
  --idempotency-key KEY
witself avatar activate --version N --expected-profile-revision N --idempotency-key KEY
witself avatar rollback --version N --expected-profile-revision N --idempotency-key KEY
witself avatar reset --expected-profile-revision N \
  [--reason-code CODE] --idempotency-key KEY
witself avatar generation fail --expected-profile-revision N \
  --reason-code CODE --idempotency-key KEY

witself avatar operator show --agent-id AGENT
witself avatar operator history --agent-id AGENT [--limit 20] [--before-version N]
witself avatar operator version --agent-id AGENT --version N
witself avatar operator propose --agent-id AGENT ...
witself avatar operator activate --agent-id AGENT ...
witself avatar operator reject --agent-id AGENT ...
witself avatar operator rollback --agent-id AGENT ...
witself avatar operator reset --agent-id AGENT \
  --expected-profile-revision N [--reason-code CODE] --idempotency-key KEY
witself avatar operator policy --agent-id AGENT ...
witself avatar operator quota --agent-id AGENT \
  --retained-payload-count-limit 20 \
  --retained-payload-byte-limit 2097152 \
  --expected-profile-revision N --idempotency-key KEY
witself avatar operator style show --realm-id REALM
witself avatar operator style version --realm-id REALM \
  --style-file style.json --expected-style-revision N --idempotency-key KEY
```

`--spec-file -`/`--spec-stdin` and `--svg-file -`/`--svg-stdin` are supported,
but both payloads cannot consume the same stdin stream. See
[agent-avatars.md](agent-avatars.md).

Realm operator style reads include a value-free `rollout` object after a style
publish. Its `pending`, `running`, `completed`, or `superseded` status and
bounded counters let automation observe large-realm propagation without
reading any SVG or generation prompt. `target_profile_count` is absent while a
job is open and finalized when it becomes terminal; retry timestamps and the
last value-free failure class expose bounded worker backoff. Self-agent
`avatar style show` does not expose this realm-wide operator telemetry.

The self and operator `history` commands print payload-free metadata pages and
preserve `next_before_version` plus the server lifecycle fields for each
immutable version: `is_active`, `is_proposed`, `was_activated`,
`rollback_eligible`, `rejected`, and the optional activation or rejection
timestamps. They also include `payload_state`, original `payload_bytes`,
`svg_sha256`, `locked_layers_sha256`, immutable value-free `renderer_profile`,
and optional compaction timestamp/reason.
Pass that cursor back as `--before-version`; use `avatar version` for an exact
read. A `full` exact version includes SVG, description, visual specification,
and provenance. A `compacted` exact version returns retained metadata and
provenance but omits those three creative fields.

New proposal commands always create a `perceptual-v1` version. A `legacy`
active version stays readable but cannot parent same-style self evolution; use
an operator replacement, an explicit reset followed by a parentless proposal,
or a newly selected style to establish a strict baseline. Visual-continuity
enforcement is deterministic canonical-render comparison, not a backend model
or embedding call.

`avatar show` and `avatar operator show` report the payload count/byte limits,
the current full-row count, inclusive full-payload plus continuity-fingerprint
byte usage, and the fixed rollback floor. Defaults are 20 full
payloads and 2 MiB per agent. `avatar operator quota` is the only quota mutation
surface; the count range is 4–1000 and the byte range is 524288–67108864. It is
operator-only, revision-fenced, and idempotent. Lowering a limit immediately
compacts eligible inactive payloads as needed in the same transaction. A raise
does not restore compacted data. While server-side compaction is disabled, a
proposal or quota change that already fits succeeds; one requiring cleanup
fails without mutation as `avatar_payload_compaction_not_active` and is
retryable after phase-B activation. If the requested state cannot preserve the
active, proposed, and two most recently activated distinct inactive current-lineage
payloads, the command fails closed with `avatar_payload_quota_exceeded` and
leaves both limits and payloads unchanged.

Proposal commands apply the same quota before inserting the new version.
Eligible compaction order is retired lineage, rejected, other never-activated,
then activated versions older than the two-version rollback floor; each class
is oldest first. Compaction is irreversible and exact retry replays never run it
again.

`avatar reset` requires explicit fresh-start intent. It retires the current
lineage without deleting history, returns the profile to its deterministic
placeholder, and makes the next proposal parentless in the new lineage. That
checkpoint reopens the active agent's broad initial fitting: local draft
variants may change form, palette, and defining details, but only the one
agent-chosen final candidate is submitted. It is available to a self token only
under `agent_self_managed`; otherwise an account operator uses `avatar operator
reset`. It is not a permanent purge command.

## `witself tui`

**Family status: implemented.**

Open the native agent terminal workspace with the same agent selection as the
browser Agent Console:

```sh
witself tui --agent atlas
witself tui --account work --realm studio --agent atlas
witself tui --demo
witself tui --demo --theme paper
```

The seven sections are Overview, Transcripts, Facts, Memories, Conversations,
Email, and Secrets. Use the number keys to switch sections, `/` to filter, and
`?` for keyboard help. `v` reveals or hides one selected fact or non-TOTP secret
field; `c` copies that value without displaying it first. Secret decryption
stays local and requires the matching enrolled vault key. Ordinary lists stay
redacted. The TUI does not initialize, replace, or enroll a key.

`b` starts or reuses the selected agent's verified web console and opens the
default browser. `w` shows status and controls: `s` start, `b` open, `x` stop,
and `r` check. Quitting stops a console started by this TUI; a reused console
keeps running unless explicitly stopped. Demo never opens a browser.

An interactive input and output terminal is required. `--demo` uses only
synthetic in-process data and accepts no account or connection flags. It does
not resolve credentials, start a listener, or contact a cell. `--theme` accepts
`auto`, `console`, `paper`, `midnight`, `amber`, or `high-contrast`; when omitted,
the workspace loads the saved console preference. `--poll` controls active-view
refresh from `1s` to `1m` (default `2s`). For scripts, use the existing domain
commands with `--json`.

See [Agent terminal workspace](agent-tui.md) for shortcuts, privacy boundaries,
and clipboard behavior.

## `witself dashboard`

**Family status: implemented.**

Serve the local, content-read-only Agent Console over the agent's own `/v1`
read surface. The command remains `witself dashboard`; the presentation
contract is summarized in [agent-console.md](agent-console.md).

### `witself dashboard serve`

Serve a loopback-only, read-only, live-updating dashboard for exactly one
agent ([ADR 0004](decisions/0004-local-agent-dashboard.md)).

The process is a foreground thin proxy over the public read API using the
agent's own token: self digests, transcripts, and fact lists use
`observational=true` reads, messages use the passive metadata-only list,
broad memory and fact reads stay redacted by default (a sensitive fact value
appears only in the single-fact eye-icon reveal the user clicks for), and
the avatar SVG is re-run through the canonical sanitizer with its hash
verified before it is served — the same gate as `witself self card`. On a
cell without observational fact reads — including released cells that
predate the parameter and would silently record search usage instead of
answering 501, which a memoized capability probe detects — the broad facts
surface refuses with a clear 501 and history values stay locked; the one
read that may record usage there is the eye-icon reveal itself, one
legitimate delivery for an intentional per-fact lookup
([ADR 0004](decisions/0004-local-agent-dashboard.md)). Sealed secrets
render as metadata only — names, field names and sensitivity flags,
lifecycle, timestamps, and public vault-key binding identifiers from the
two GET routes; there is no reveal by design (the vault key is client
custody, the backend stores ciphertext only), the proxy rebuilds every
secrets payload through an allow-list projection so ciphertext, wrapped
DEKs, and field values of any kind never reach the browser, and a cell
released before the sealed plane surfaces as a clean "not available on
this cell" state.

The email panel has independent Received and Sent projections. Received uses
only the managed-address, value-free capacity/status, and passive newest-mail
reads. It shows receive policy, storage capacity, sender/subject and lifecycle
metadata, attachment counts, retention warnings, and provider-supplied
authentication/spam signals. Sent uses only the bounded owner outbox list and
shows From, Reply-To, recipient, subject, request kind, durable/provider-neutral
state, error code, attempt count, and lifecycle timestamps. Both projections
are rebuilt through strict allow lists. They expose no message or send ids,
account/realm/owner ids, bodies, raw MIME or headers, attachment details,
provider ids or payloads, claim fences, browser cursors, or action targets.
The Console never reads or processes a received message and never sends,
replies, retries, or cancels outbound email. Those user-initiated mutations
remain in the existing agent-driven CLI or MCP workflows; the Console only
reflects their resulting state, including automatic worker/provider lifecycle
transitions. Disabled, not-enrolled, pre-feature, and temporarily
unavailable directions settle independently instead of breaking the whole
email panel.

The listener binds
`127.0.0.1` only, validates the
`Host` header, and requires the per-process `?token=` URL printed at startup
(exchanged once for a `SameSite=Strict` session cookie holding a distinct
per-process value, name-scoped to the listener port so concurrent per-agent
dashboards coexist in one browser). Each serve registers itself in
`~/.witself/dashboards/<agentID>.json` for local discovery — the 0600 entry
records the tokened open URL, a same-user exposure identical to the agent
token file — and refuses to
start while a live dashboard already serves the same agent (PID liveness
plus a probe of the recorded port, so a crash-stale entry never wedges the
slot; the claim itself is lock-serialized, so racing serves resolve to
exactly one registered winner). Live updates are
cursor polls of the cell fanned out to the browser over server-sent events;
the dashboard never calls `message:read` or `message:listen`, and message
body fields are stripped by the proxy before anything reaches the browser.
Received and Sent email use independent bounded live frames, so an unavailable
direction does not suppress the other.
The dashboard writes no agent content; its sole write is the agent's own
size-capped, strictly validated UI preferences row (the theme choice) via
`PUT /v1/self/dashboard-preferences`, which rides account export/import so
the theme follows the agent across machines.

```sh
witself dashboard serve --agent scout
witself dashboard serve --agent scout --open
witself dashboard serve --agent scout --port 51234 --poll 5s
witself dashboard serve --endpoint https://cell.example --token-file ./scout.token --agent scout
```

Flags:

| Flag | Description |
|---|---|
| `--account` | Local account name (default: `WITSELF_ACCOUNT` or `"default"`). |
| `--realm` | Local realm name (default: `WITSELF_REALM` or `"default"`). |
| `--agent` | Local agent name (default: `WITSELF_AGENT`). |
| `--endpoint` | witself-server endpoint URL. |
| `--token-file` | File containing an agent token (requires `--endpoint`). |
| `--port` | Listen port on 127.0.0.1. `0` (default) derives a stable port in 50000-59999 from the agent id, with next-free fallback. |
| `--poll` | Cell poll interval for live updates (default `2s`). |
| `--open` | Open the tokened access URL in the OS browser (`open` on macOS, `xdg-open` on Linux) once serving. Best-effort and fire-and-forget: a launch failure only warns on stderr. |

### `witself dashboard status`

List the dashboards registered in `~/.witself/dashboards/`, one row per
entry with the same liveness verdict `serve` uses (PID liveness plus the
marker-header probe of the recorded port). The command is purely local — no
cell round-trip, no token file — so an AI runtime can check for a running
dashboard before starting one itself ([ADR
0004](decisions/0004-local-agent-dashboard.md)). Live entries print the
tokened open URL; stale entries (dead PID, or nothing answering on the
recorded port) stay listed until the next serve reclaims the slot. `--json`
emits a `dashboards` array carrying every registry field plus a `live`
bool. Exit code 0 means the scan succeeded, even with zero entries.

```sh
witself dashboard status
witself dashboard status --agent scout --json
```

Flags:

| Flag | Description |
|---|---|
| `--agent` | Only dashboards serving this agent name. |
| `--account` | Only dashboards under this local account name. |
| `--realm` | Only dashboards in this realm. |
| `--json` | Print JSON instead of columns. |

### `witself dashboard stop`

Gracefully stop registered dashboards. Like `status` the command is purely
local — a registry scan plus the same liveness verdict `serve` uses — so an
AI runtime can end the serve it started without tracking the process itself
([ADR 0004](decisions/0004-local-agent-dashboard.md)). Each matching entry
gets SIGINT only after the liveness probe confirms a live dashboard (PID
liveness plus the marker-header probe of the recorded port) and an ownership
probe of the entry's recorded tokened URL confirms the answering serve
minted that entry's access token (only the owner answers the one-time
`?token=` exchange with a redirect; any other dashboard rejects the foreign
token), so a stale entry whose PID was reused by an unrelated process is
never signaled — even when a different agent's dashboard has since occupied
the recorded port. After signaling, the command waits a few seconds for the
serve to shut down and release its registry entry, then reports what
happened. Stopping when no matching dashboard is live and owned is a
friendly no-op with exit code 0; a dashboard still serving after the wait is
an error. `--json` emits a `dashboards` array carrying every matched
registry entry plus `live` (the pre-signal live-and-owned verdict) and
`stopped` bools.

```sh
witself dashboard stop --agent scout
witself dashboard stop --json
```

Flags:

| Flag | Description |
|---|---|
| `--agent` | Only dashboards serving this agent name. |
| `--account` | Only dashboards under this local account name. |
| `--realm` | Only dashboards in this realm. |
| `--json` | Print JSON instead of a summary. |

## `witself local`

**Family status: implemented.**

`witself local checkpoint create|inspect|delete|repair-journal` manages cold checkpoints of one
local cell: copies of its stopped PostgreSQL data, `manifest.json` and kept
passwords below `recovery/`, at most two complete ones. It never installs,
starts, stops, repairs, restores or removes a cell. `create` admits only a
stopped database (no live recorded component, no `pg/postmaster.pid`, a
`pg_controldata` state of `shut down`) and starts no program but
`pg_controldata` from `--pgbin`, at admission and before its witness. `delete`
likewise refuses while a recorded component is live
(`local_checkpoint_state_unsupported`).

Without a verb, or with a verb other than `install`, `status`, `remove`, `start`, `register`,
`repair` or `checkpoint`, `witself local` exits 2 and writes the following usage line to
standard error.

```text
usage: witself local install|status|remove|start|register|repair --root=ABSOLUTE_PATH, or witself local checkpoint create|inspect|delete|repair-journal --checkpoint-mode=cold-v1 --root=ABSOLUTE_PATH
```

Every checkpoint call must carry `--checkpoint-mode=cold-v1`. Without it or
with another value, the command refuses with `local_checkpoint_command_disabled`, exit 2, touching
nothing in the root. No environment variable, configuration or discovery
selects it.
`--root` is the cell root's absolute path. `--timeout` (positive, default `30s`)
budgets the cooperative checks in `repair-journal` and `create`, including each `pg_controldata` run in `create`. `inspect`
and `delete` ignore it, a consented `delete` proceeds after it is spent, and it
is no wall-clock bound. `create` also takes `--pgbin`, the absolute PostgreSQL
16 binary directory (an absolute path proves nothing about authenticity), and
`--installation-id`, exactly as `inspect` reports it (1 to 64 ASCII letters,
digits, `_` or `-`); `delete` takes one exact `--checkpoint-id`. The identifier
gives consent for these two verbs, with no prompt and no yes, force, latest, oldest, all, prefix
or glob form. Options are read in order up to the first argument the parser
cannot take, and a call whose selector was not read by then is disabled.
Otherwise an unknown verb, an unknown or repeated option, an extra argument, a
relative path, a bad timeout or a malformed identifier is
`local_checkpoint_arguments_invalid`, and a missing identifier
`local_checkpoint_confirmation_required`. Exit 0 is success, 1 an operational
refusal or failure, 2 a usage, selector or consent refusal, also a `create`
whose `--installation-id` differs from the one the command reads first
(`local_checkpoint_identity_mismatch`).

The JSON receipt line for `create`, `inspect` or `delete` includes `operation` (`create`, `inspect`,
`delete` or `unknown`); `outcome` (`succeeded`, `failed` or `refused`);
`failure` (`class`, an optional `reason`, `cleanup_incomplete`); `before` and
`after`, each with `status` (`listed`, `busy`, `unowned` or `unavailable`),
`failure`, `installation_id`, `count`, `unknown_count` and `entries` (`id`,
`installation_id`, `complete`, `verification`); for `delete`, `target` and
`presence` (`present`, `absent` or `unknown`); `verification`, always
`not_performed`; and `notice`. Before and after are separate observations; a
receipt never says which entry a call created. `complete` means the writer
finished, not that the copy was verified or can be restored; nothing here
verifies, restores, drills or rolls back.

A successful `inspect` can append two top-level strings when it sees a torn
journal suffix compatible with checkpoint repair. The fields appear together.
For example, an owned cell with no checkpoint entries can return this line:

```json
{"operation":"inspect","outcome":"succeeded","after":{"status":"listed","count":0,"unknown_count":0},"verification":"not_performed","notice":"Checkpoint journal history may remain, including after purged-root delete; another purge does not prune it. Older readers may refuse that history; downgrade compatibility is unsupported.","next_action":"repair_checkpoint_journal","next_command":"witself local checkpoint repair-journal --checkpoint-mode=cold-v1 --root=ABSOLUTE_PATH --confirm=discard-tail"}
```

`next_action` identifies the suggested repair. To run it, substitute the same
absolute cell root for `ABSOLUTE_PATH` in `next_command`. Quote the root if your
shell requires it. The command checks ownership, maintenance, cold state and the
current journal again. It may refuse or find the tail already settled. Strict
JSON readers must accept the two new fields to read a hinted receipt. All other
receipts keep their previous bytes.

An `inspect` that lists exits 0 (`succeeded`). A `busy` cell (another operation
holds it) or an `unowned` one (`recovery/` but no owner lock) is `refused`,
exit 1, with no `failure`: never a sign that there are no checkpoints. A read
error is `refused`, exit 1, with a class; most carry no reason, which comes
only with `local_checkpoint_state_unsupported` (below). Unsafe listing metadata
is `refused`, exit 1, `local_checkpoint_metadata_unsupported`. A `create` or
`delete` whose first observation does not list is refused alike; an after-read
that is `busy`, `unowned` or unsafe makes it exit 1 even after a successful
change, but one that fails with a read error does not: the successful change
exits 0 with `after.status: unavailable` (for `delete`, `presence: unknown`).
Other classes: `local_checkpoint_state_unsupported`,
`local_checkpoint_source_unsupported`, `local_checkpoint_storage_insufficient`,
`local_checkpoint_limit_reached`, `local_checkpoint_incomplete`,
`local_checkpoint_witness_mismatch`, `local_checkpoint_copy_failed`,
`local_maintenance_fence_active`, `local_cell_locked`,
`local_cell_layout_refused`, and `local_checkpoint_operation_failed` for any
other failure. Reasons: `boundary_unreadable`, `boundary_noncanonical`,
`boundary_not_private`, `descendant_refused`, `tree_unreadable` and
`unknown_entries`.

A `recovery/` that is itself a link, not a directory or not private makes all
three listing verbs refuse with `local_cell_layout_refused` and no reason. An object
below it that is not private, or not a plain file or directory, makes them
refuse with `local_checkpoint_state_unsupported` and a reason, unless the cell
is `busy` or `unowned`, which they report instead. Either way nothing changes.
The command never repairs, re-permissions, moves or removes such an object:
make it private or move it out by hand, then retry. A private entry there that
is not a checkpoint blocks only `create` (`unknown_entries`).

Every receipt carries this notice:

> Checkpoint journal history may remain, including after purged-root delete; another purge does not prune it. Older readers may refuse that history; downgrade compatibility is unsupported.

When `.owner.lock` or `run/operation.lock` is missing, a `create` or `delete`
first runs its own checks with only the locks that exist and creates the missing
names only if they do not refuse; it then repeats them under the full lock. A
refusal decided by those first checks creates nothing. So a `delete` of an
absent checkpoint in an empty private directory that never was a cell, or in a
purged root that is in order and does not hold the target, is refused (`failed`,
`local_checkpoint_identity_mismatch`, exit 1) and creates nothing, and a
`create` that names the root's installation ID, or a `delete`, in a root whose
purge was interrupted is refused (`local_checkpoint_state_unsupported`) and
creates nothing. A refusal that can only be decided under the full lock still
creates a missing `.owner.lock`, `run/` or `run/operation.lock` first. Such
refusals include one beside a maintenance fence (`journal/maintenance.json`), a
`create` refused by `pg_controldata` or by free space, a `delete` that cannot
hold its target, a `delete` refused when it closes an interrupted checkpoint
operation, and one in a root that holds `run/operation.lock` without
`.owner.lock`. A `delete` that removes a checkpoint from a purged root recreates
`run/`, `run/operation.lock` and `journal/`, and keeps that history; a later
purge does not prune it, and an older Witself build may refuse it.

### Interruptions and leftovers

The first SIGINT, SIGTERM or SIGHUP (on Windows Ctrl-C, Ctrl-Break, closing the
console, logoff or shutdown) cancels the operation at its next check: `create`
removes its partial copy, closes its journal operation and prints `failed`,
exit 1, `local_checkpoint_copy_failed` (`local_checkpoint_operation_failed`
during admission); a `create` past its last check, a `delete` and an `inspect`
finish with their usual receipt; a file being copied or hashed is finished
first. Right after the first signal, a short window set by time, not by count,
absorbs further signals. A signal after it acts as without the command: it ends
the process with no receipt (shell status 128 plus the signal number), leaving
what a kill leaves (below), unless that signal was ignored when it started. So
under `nohup` a first hangup still cancels and later ones stay ignored, as does
SIGINT in a background job of a non-interactive shell. On Windows, closing the
console, logging off or shutting down leaves only the system's grace period,
then ends the process as if killed.

A `create` or `delete` that is killed, loses power or cannot write its journal
after its first journal record leaves its operation open. The next `create` or
`delete` of that root whose admission passes closes it first, then does its own
work; the close stops, signals and deletes nothing, and the receipt does not
show it. A verb refused at admission (such as a `create` at the limit or beside
an incomplete checkpoint) closes nothing. Any other open operation, a torn
journal tail, or an operation Repair has begun keeps both verbs refusing with
`local_checkpoint_state_unsupported`. The repair hint can identify an eligible
torn tail. Without the hint, `inspect` cannot distinguish these journal causes of refusal. A torn tail,
from a power loss or disk failure during a journal write (the close's own
included), can be settled explicitly if eligible.

An interrupted `create` can leave a half-written checkpoint directory: `inspect`
lists it by exact identifier with `"complete": false`, `create` refuses with
`local_checkpoint_incomplete` while it exists, and `delete --checkpoint-id=`
that identifier removes it and nothing else. Until then it holds a private
partial copy of the data and passwords, and its disk space. A damaged
checkpoint lists the same way: one whose `witness.json` is missing, is a
directory, or was read and is not that checkpoint's witness. A link, FIFO or
socket at that name, or a `witness.json` whose mode refuses the open, is an
object below `recovery/` that is not private or not a plain file: all three
listing verbs refuse with `local_checkpoint_state_unsupported` and `descendant_refused`.
On Windows that check opens `witness.json` itself, so one that another process
holds open without read sharing is refused there the same way.
A `witness.json` that passes that check (a private regular file) but cannot be
opened, examined or read is never listed as
`"complete": false`: the observation that meets it is `unavailable`, with
`local_checkpoint_operation_failed` and no reason. `inspect` is then `refused`,
exit 1, and a `create`, or a `delete` of any checkpoint of that root, is
refused, exit 1, before it changes anything; a `create` whose own checks meet it
fails with the same class. Run the command again once the file can be read; if
it stays unreadable, move that checkpoint's directory out of the cell root by
hand, then retry. The receipt does not name it: it is the directory below
`recovery/` whose `witness.json` the cell's user cannot read. The moved
directory is still a private copy of the data and passwords: keep it private,
or delete it by hand. A `delete` killed before it removes the witness
leaves its target listed complete, one killed after leaves it incomplete;
either way the same `delete` run again closes any operation it left and
finishes. Run again after its target is gone, it reports
`local_checkpoint_identity_mismatch` with `presence: absent`: the checkpoint is
gone, and the next `create`, or `delete` of an existing checkpoint, whose
admission passes closes the leftover.

A failure to write standard output can leave a truncated receipt line; the
command then prints only `local_checkpoint_operation_failed` on standard error
and exits 1. When a failed `create` reports `cleanup_incomplete: true`, run
`inspect` first and delete the incomplete entry by its identifier if it is
listed. If the journal ends in a torn record, `inspect` can still list the
entry, but `delete` and `create` return `local_checkpoint_state_unsupported`
until the journal is settled. After `repair-journal`, delete the listed incomplete entry by its exact ID.
If `inspect` succeeds and no entry has that identifier, the partial copy may
have moved away from its name (Linux and macOS), or cleanup may have failed to
confirm its absence on disk. In either case there is nothing to delete by
identifier.

### Settling a torn checkpoint journal

```text
witself local checkpoint repair-journal --checkpoint-mode=cold-v1 --root=ABSOLUTE_PATH --confirm=discard-tail [--timeout=DURATION]
```

The absolute root and literal confirmation authorize discarding a suffix after the last validated newline in a cold, owned cell,
even after purge without a manifest or ID. A fragment must fit a checkpoint writer's header, but a short prefix may fit other writers too.
Missing or empty confirmation gives `local_checkpoint_confirmation_required`. A wrong or repeated confirmation, `--pgbin`,
or an installation or checkpoint ID gives `local_checkpoint_arguments_invalid`. Only `repair-journal` accepts `--confirm`.
This command does not run the CLI's startup migration of its own home, so a refusal changes nothing below the root even when that home lies inside the cell.

On success (exit 0) the receipt gives `journal_status` of `tail_discarded` (eligible suffix removed),
`clean` (existing journal flushed, including an empty file), or `absent` (no journal to flush or create).
It carries `verification=not_performed` and the usual notice, without a checkpoint listing or target.
It writes no audit entry and leaves any pending operation open. If a purged root has lost its last
checkpoint, its pending deletion stays open even after `tail_discarded`: create lacks an installation
identity and delete has no target. Invalid committed history requires manual operator recovery.

An operational failure (exit 1) gives `outcome=failed` with no `journal_status` or diagnostic reason
and with `cleanup_incomplete=false`. The class identifies the failed check.
A signal or a timeout that arrives after the operation's last check does not undo a repair that completes. The receipt then reports success, because that is what happened.

| Class | Condition |
|---|---|
| `local_checkpoint_state_unsupported` | Ineligible operation or cleanup, a parsed suffix whose header is ineligible, missing owner lock, live component, or visible postmaster PID. |
| `local_maintenance_fence_active` | A maintenance fence is present or cannot be ruled out. |
| `local_cell_locked` | Another operation holds the cell lock. |
| `local_cell_layout_refused` | The private cell layout was refused. |
| `local_checkpoint_interrupted` | A check found cancellation or an expired timeout. |
| `local_checkpoint_operation_failed` | Unproven process identity, a journal parse error (including malformed final bytes or committed history), or a read, write, flush or close failure. |

A failed repair can leave the journal shortened. A successful retry on the existing clean journal flushes the validated prefix.
On Linux and macOS, repair and a writer's check before its first append flush the journal, its directory and the cell root, in that order.
On Windows, repair flushes the existing journal's contents and length. Before a writer's first append to an existing journal it normally
flushes the file; if access is denied or another program's hold prevents one of its opens, the writer skips this flush, and an append that then
succeeds performs its own file flush. Windows flushes no directory here, including when the first record of a new journal is written.

On Windows, use the cell's own path. A last element spelled with its 8.3 short name, a substituted drive
letter, or a second letter for the same volume that differs from its canonical drive letter gives
`local_checkpoint_operation_failed` and changes nothing. Retrying the same spelling cannot help. A different letter case is accepted.
The same class can mean another program has the journal mapped, open for writing or deletion, or open in
a way that denies writing. Retry when that program (for example, a backup tool or scanner) releases it.
While repair holds the journal, another program cannot write, rename, replace or delete it through an open handle.

### Same-user limits

On Linux and macOS, `delete` removes through `recovery/` held as a directory:
it reaches the checkpoint without following a link and without leaving its
device, and removes the checkpoint directory only once its identity at the name
is checked again. Only a process running as the same user can cause these: an
empty directory planted at the exact checkpoint name in the one system call
between that check and the removal is removed instead, while a file or link
there is refused, never removed; a same-user rename onto the exact name BEFORE
the hold makes that directory the one deleted; a parent of the cell root
replaced by a link before the hold moves the whole deletion into the linked
tree, still limited to a directory of that exact name. At admission, a
directory below the checkpoint on another device (a mount) is refused with
`local_checkpoint_state_unsupported` and reason `descendant_refused` before
the deletion journal is opened. A device change encountered during the sweep
returns `local_checkpoint_operation_failed`. Both checks leave the other
device untouched. On Windows `delete` removes through `recovery/` and the
checkpoint held as directories: one file, link or empty directory planted at
the exact checkpoint name between the last check and the last removal is
removed instead; a same-user rename onto the exact name before the directories
are held, or a parent of the cell root replaced by a link before the hold,
acts as on Linux and macOS.

On Linux and macOS, `create` copies below `recovery/` without following a link
at any directory there and without leaving its device: a link, file or other
object a same-user process puts at a directory the copy made, or at a name it
is about to publish, fails the `create` with `local_checkpoint_copy_failed`
before anything is written through it, and one at the checkpoint's own name is
left in place with `cleanup_incomplete: true`. Three windows of a single call
remain: an empty directory put at the checkpoint's name during a failed
`create`'s removal is removed instead; anything but a directory put at a name
between a publication's check and its rename is replaced, never followed; and
an empty directory moved onto a newly made name before the copy reopens it can
be taken for the copy's own; removing it on discard loses no content it held
when adopted. A directory found there that is not empty fails `create` with
`local_checkpoint_copy_failed` and is left in place with
`cleanup_incomplete: true`. It then stands at or below the checkpoint's name:
a later `delete` of that checkpoint removes it with its content, so move it
away first if it is wanted. Below
`recovery/`, a mount of the same file system is not detected (only a different
device is), and making one needs privileges the cell's user does not have; a
mount at `recovery/` itself is not detected, whatever its device. A same-user
process renaming `recovery/` after `create` holds it for the copy, or renaming
the checkpoint directory, before the witness is published fails `create`
(`local_checkpoint_copy_failed`, or `local_checkpoint_witness_mismatch` at the
inventory). Renaming a directory the copy made below the checkpoint directory
fails it too, but only until the inventory has checked the copy and opened
again every file below that directory: renamed after that, it does not fail
`create`, and the checkpoint is reported complete. Nothing is written into what
was moved, though the entry being written at that instant can still land in the
moved directory. The failed `create` leaves the moved directory where it was
moved, and reports `cleanup_incomplete: true` when `recovery/` was moved, when
another object now stands at the checkpoint's name, or when the checkpoint
directory itself was moved away from its name. Such a process can already
read the copied files, password files included. There, a FIFO or a link put at
`journal/operations.jsonl` after the command's checks is refused at once, with
nothing written to it. A FIFO
put at the database directory `pg/`, or at a directory the command syncs after
creating or changing it, is refused at once and is not waited on. A FIFO put at `pg/global/pg_control` after `create` has
planned its copy makes its `pg_controldata` run wait instead, also under the
cell lock, until `--timeout` runs out or the first signal ends that wait. There
too, a link put inside the database directory during
the copy is followed, but only within it; one put at the manifest, a kept
password file or a copy being inventoried is refused.

On Linux and macOS, `inspect` and the check before `create` read `recovery/`
through the directory held for them. If a same-user process replaces a listed
checkpoint with a link, file or another directory before a witness read reaches
it, the read refuses the replacement. The observation is `unavailable` with
`local_checkpoint_operation_failed` and reports no entries. A read that already
opened the witness can finish from that handle. These reads can recognize a
complete or incomplete checkpoint even when a descendant's full pathname
exceeds the system limit. `delete` validates `recovery/` the same way and
examines the checkpoint it removes through the held directory too, so a
checkpoint whose own pathname reaches the system limit is deleted like any
other.

On Linux, another process can hold a lease on a file (`fcntl(2)`): a process
running as the cell's user, or a privileged one such as a file server that
exports the cell root. When `create`, `inspect` or `delete` opens a file under
a lease that conflicts with the open (any lease for a write, a write lease for
a read: a read neither breaks nor waits for a read lease), such as a database
file, the manifest, a password file, the cell's lock files, a checkpoint's
`witness.json` or `journal/operations.jsonl`, the open asks the holder to let
go and the command waits until the lease ends, holding the cell lock (a lease
on `.owner.lock` is waited out before any lock is taken), for at most 60
seconds each time it opens the file; it then goes on as if no lease had been
held. `inspect` reads one `witness.json` per checkpoint and stops at the first
it cannot read, so the bound applies per leased witness up to the first that
outlasts it. A FUSE file system or a storage manager that answers
would-block for a regular file is waited out the same way. Other systems
refuse such an open at once. A holder that lets go when asked delays the
command by a moment; one that never answers loses the lease when the system
breaks it (`/proc/sys/fs/lease-break-time`, 45 seconds by default), but a write
lease met first by a read is only downgraded, so a command that reads and then
writes the file waits two breaks, 90 seconds by default. While it waits,
another `create`, `inspect` or `delete` of the same root stops at once with
exit 1 and its observation's status `busy`, unless it meets the same lease
first: a lease on `.owner.lock`, or a write lease on a file it reads such as
the manifest or the journal, makes it wait as well. The wait does not end
at `--timeout` or at the first signal: a `create` whose wait outlasts its
`--timeout` then fails as an out-of-time `create` does, and a first signal
takes effect only when the wait ends; a second signal ends the process at
once, leaving what a kill leaves.
A lease on `global/pg_control` is different: `pg_controldata` waits on it
until `--timeout` ends the run (`local_checkpoint_operation_failed`, nothing
journaled) or the system breaks the lease and `create` goes on; the first
signal ends that wait. Nothing ordinary holds such a lease on the files of a
stopped cell.

A holder that takes the lease again each time it lets go keeps the open
refused, and after 60 seconds the command stops with the outcome it gives when
that open fails: on `PG_VERSION` `local_checkpoint_source_unsupported` before
anything is journaled; on any other copied file
`local_checkpoint_copy_failed`, its partial copy removed and its operation
closed; on `journal/operations.jsonl` exit 1 and
`local_checkpoint_operation_failed` without a reason, with nothing journaled,
no checkpoint directory made and the checkpoint named by `delete` kept (a read
lease stops the verb at its first journal write, outcome `failed`; a write
lease stops it at its first observation, outcome `refused` with
`before.status: unavailable`, or `after.status: unavailable` for `inspect`).
Such a lease on a checkpoint's `witness.json` never makes that checkpoint list
as `"complete": false`: the observation that reads it is `unavailable` with
`local_checkpoint_operation_failed`, so `inspect` is `refused`, exit 1, and
`create` and `delete` of that root, a `delete` of another checkpoint too, are
refused before they change anything. Run again after the holder has let go, each
command succeeds.

On Windows, `delete` also removes a checkpoint whose witness file is read-only,
has been replaced by an empty directory, or changed after `delete` checked the
tree; the witness's access list is not re-checked at removal.

### `witself local install`

Prepare a stopped cell on Linux amd64 and save its sign-in under a new local
account name. The program accepts only a component set whose signatures lead to
the production trust root compiled into it, and refuses any other set with
`set_refused`. Release `v0.0.349` is the first one with a set that has such
signatures. A build without a root refuses with `set_reason` of `no_trust_root`.
There is no flag to supply a trust root.

The program also accepts only the set of its own release. `witself version`
names that release, without the `v` of its tag. A set that passes the earlier
checks but belongs to another release is refused with `set_reason` of
`wrong_tag`, and nothing is created. Each set contains the `witself` program of
its release: use that program to install from it. A release without a set cannot
install a cell. A program that you built from source, and for which `witself
version` says `dev`, belongs to no release and takes the set of any release.

| Flag | Description |
|---|---|
| `--root` | Required absolute path for the installation, at most 86 bytes after links are resolved. It must be absent, or an empty directory that you own with mode 0700, and not a link. |
| `--set` | Required absolute path to the component set directory. |
| `--account` | Required unused local name, 1 to 64 lowercase ASCII letters, digits or hyphens, starting with a letter or digit. |
| `--expires-in` | Required duration above zero and at most 24h, measured from command start. |

The Witself directory (`WITSELF_HOME`, normally `~/.witself`) must be outside
the installation. If it is `--root` or lies below it, even through a symlink,
install reports `failed` with reason `foreign_content` before creating the root
or saving a sign-in. You can put the installation inside the Witself directory.

Both install and remove check two locations. Opening the directory as written
follows each symlink before applying a later `..`. Building paths for saved
sign-ins simplifies the path first, so `alias/..` can cancel out before
the command follows the link. Both locations must be outside the installation.
Relative paths start at the physical working directory.
A missing directory, including the target of a dangling link, counts at its
intended location. A location cannot be resolved if the check encounters `..`
after a missing directory, a non-directory component, a permission error or
more than 40 links. If that happens to the location of the saved sign-ins, the
command refuses with `request_invalid`. If it happens only to the directory as
written, the command skips that location, because it cannot be opened. The
separate sign-in checks still apply. Use a direct absolute path to keep all
sign-in files in the same place.

All six commands below `witself local` that manage installations require their
flags explicitly. Missing or empty flags, invalid syntax, relative paths,
out-of-range durations and positional arguments exit 2 before reading the cell
or sign-in. Help exits 0. Except when `start` hands control to the host, each parsed command writes one JSON line on
standard output with `operation`, `outcome` and, when applicable, `reason` and
`message`. Success (`succeeded`) exits 0. A refusal (`refused`, no change)
or failure (`failed`, changes possible) exits 1.

Install success includes `installation_id`, `endpoint`, `account`, `account_id`,
`realm`, `realm_id`, `operator_id`, `agent`, `agent_id`, `admitted_at` and
`sign_in_expires_at`. Both times are UTC. The default realm and agent are
both named `default`. The CLI saves both tokens privately. Once the cell
starts, use the saved name with `--account`. If a start moves the port, check
the new endpoint with `witself local status`, verify the server and repair the
route with `witself account route set --local-endpoint URL NAME`.

Both sign-ins expire at the requested time, at most 24 hours after creation.
After `sign_in_expires_at`, requests using either sign-in fail with
`unauthorized: invalid token` even while the cell keeps running and reports
ready. The first two sign-ins cannot be extended. Before they end, the owner
sign-in can create further tokens with `witself token create`. Remove the
installation and install again only if no owner sign-in still works, including
any owner tokens created with `witself token create`. Removal deletes the
database and all checkpoints.

After starting the cell and verifying its route, use the account name you
chose at installation (here `lab`). With the default realm, `realm list`
uses the account's operator sign-in. Select `--agent default` for self,
facts and memories.

```sh
witself realm list --account lab
witself self show --account lab --agent default
witself fact set --account lab --agent default --type string project/name Orchard
witself fact get --account lab --agent default project/name
witself memory capture --account lab --agent default --idempotency-key orchard-first-run --evidence-unavailable-reason not_recorded --content "Orchard uses the local cell."
witself memory recall --account lab --agent default Orchard
```

Transcript commands use `--account` for the route and `--token-file` for
the default agent's sign-in. The first column of the create result is the
transcript ID.

```sh
agent_file="${WITSELF_HOME:-$HOME/.witself}/tokens/accounts/lab/realms/default/agents/default.token"
transcript_id=$(witself transcript create --account lab --token-file "$agent_file" --title Orchard | cut -f1)
witself transcript append --account lab --token-file "$agent_file" --role user --body "Check the orchard." "$transcript_id"
```

Refusals include `request_invalid`, `name_taken`, `sign_in_unavailable`,
`unsupported`, `set_refused` (with `set_reason`), `archive_refused`,
`prerequisite_missing`, `already_installed`, `unreadable`, `unfinished`, `busy`
and `cancelled`. For `name_taken`, choose another name for `--account`. If an
earlier installation with this name was cut off, `witself account forget`
frees the name. For `already_installed` or `unfinished`, wait for any running
install to end. If nobody can sign in, get the ID with `witself local status`,
remove it with `witself local remove`, then install again.

A `sign_in_not_saved` failure includes the finished installation’s ID. Remove
that installation and install again to obtain a new sign-in. If removal or
replacement overtakes the save, install reports `failed` after deleting its
sign-in again, or `sign_in_not_cleared` if cleanup fails. For other `failed`
results, inspect the root with `status`. A `not_installed` result can mean
an earlier install stopped before publishing an ID. A retry in that directory
can return `unreadable`. Once you know what the directory contains and no
installer is running, move it aside or choose another root.

### `witself local status`

Observe a Linux installation without changing it.

| Flag | Description |
|---|---|
| `--root` | Required absolute installation path. |

Every observed state exits 0. The receipt includes `installation_id`, `state`,
`ready` and, when a manifest exists, `endpoint`. `ready` means both server and
worker are ready. If a service is configured, its recorded host must also be
running. The first matching state wins.

- `busy` means the cell is locked.
- `unfinished` means a missing or incomplete manifest, retained removal,
  interrupted install or update, or a stopped or interrupted cell whose database
  directory or whose file `pg/PG_VERSION` is gone. A removal deletes that file
  right after the service record and before any other data. A removal that was cut
  off before that can still show `stopped`.
- `faulted` means that the service recorded a fault: it stopped the cell for good
  and does not start it again by itself. The service record has the mark, or the
  service host recorded five failures that no repair has cleared. The receipt then has a
  `message` that names [`witself local repair`](#witself-local-repair), and
  whether this platform has it. No other state has a message. A faulted cell
  can still have live programs.
- `interrupted` means another operation was interrupted.
- `running` means PostgreSQL, server and worker are alive and match their records.
- `stopped` means none are alive. A record from an earlier Linux boot counts as
  stopped even if another program now has its PID. Removal checks the
  PostgreSQL lock file separately and can still report `busy`.
- `partial` covers the remaining combinations.

Refusals exit 1 with `unsupported`, `request_invalid`, `not_installed`,
`unreadable` or `cancelled`. Usage errors exit 2. An older `witself` can answer
`unreadable` for an installation that is whole. Read under
[`witself local start`](#witself-local-start) which `witself` to use before you
move or delete anything.

### `witself local remove`

Run on the same host and in the same login. Removal stops and unregisters
the owned service and deletes the installation, **including its checkpoints**.
It can finish removing a partially deleted cell or remove an installation
that was cut off. It refuses a different installation, foreign content,
another operation that did not finish, or a service it cannot establish as its own.
If another installation lies inside this one, removal answers
`foreign_content` before it changes anything. Remove the inner installation
first. If that removal answers `foreign_content` too, because the outer cell
keeps files of its own in the same folder, stop both cells. If the inner cell
was registered, run `systemctl --user disable witself-cell-INSTALLATION_ID.service`
with the inner installation's ID and delete its unit file. Then delete the
inner folder by hand, which deletes the inner cell's database and checkpoints
for good, and run the outer removal again. This also deletes the files that the
outer cell keeps in that folder, and the outer cell may not run afterwards, so do
it only if both cells are to go. To find an inner installation, look for
`.witself-installation.json` below the root. If the removal of the inner one
answers `unreadable`, first run it again with the `witself` that installed it, or
a newer one. If the answer stays, the folder is damaged, or it was copied or moved
there. Move it out of this installation, and then run the outer removal again.

The Witself directory (`WITSELF_HOME`, normally `~/.witself`) must be outside
the installation. If it is `--root` or lies below it, even through a symlink,
remove reports `failed` with reason `foreign_content` and changes nothing.
As with install, remove checks both the directory as written and the directory
used for saved files after simplifying `..` before following links. If the
directory used for saved files cannot be resolved, remove refuses with
`request_invalid`.
Move any saved sign-ins to a private directory outside the installation.
Point `WITSELF_HOME` there and run the command again. Changing the setting
alone leaves the old files at risk of deletion.

An interrupted installation can leave a standalone PostgreSQL lock file.
Removal accepts it once the process has exited. On Linux, if process records
span multiple boots, removal requires every recorded PID to be inactive.
If `postmaster.pid` and a previous boot's PostgreSQL record name the same
live PID, removal requires a start time that rules out that process as the
current postmaster. After a power cut, removal can keep answering `busy` or
`failed` because of that file, although no program of this cell runs. Then start
the cell once with `witself local start`, after `witself local repair` if status
shows `faulted`, stop it with Ctrl-C, and run the removal again. If a removal of
this cell was already cut off, do not start it.

| Flag | Description |
|---|---|
| `--root` | Required absolute installation path. |
| `--installation-id` | Required ID from install or status. |
| `--account` | Required local name. Use an unused name if sign-in was never saved or to keep an existing account. |

A bound account needs a local route and a matching account ID. Before the
first start records the ID, the endpoint must match. Without a manifest the
command keeps the binding. On success (exit 0), `sign_in` is `cleared` for
a matching sign-in, `absent` for an unused name or `kept` when ownership
cannot be confirmed or the binding changed. Token files without a binding
also give `kept`. If you no longer need them, run
`witself account forget --account NAME --yes`. Forget refuses a shared token
folder, a shared token file or a linked directory inside the folder. If
another account uses these files, first replace its link with a real copy
of them, because this command deletes them. Remove any other link, then
run the command again. Do not delete the files behind a link by hand.
Named operator tokens remain. For a live account, revoke them first with
`witself token revoke --operator --account ACCOUNT --name NAME --yes`.

Usage errors exit 2. Exit 1 reasons are `request_invalid`, `sign_in_unavailable`,
`account_mismatch`, `unsupported`, `not_installed`, `other_installation`,
`foreign_content`, `unreadable`, `unfinished`, `manager_unavailable`,
`service_binding_unreadable`, `service_conflict`, `busy`, `cancelled`,
`failed` or `sign_in_not_cleared`.
Cancellation during inspection is a refusal. Once removal begins, `busy` or
`cancelled` can follow a service stop, and `failed` can follow partial
deletion. Retry with the same arguments, unless the message names a step to
take first. For `sign_in_not_cleared` the
installation is gone. Use `witself account forget` to finish local cleanup.
An empty root directory stays if it is a mount point, or if you may not change
the directory above it.

Only one removal can change an installation at a time. While a removal holds
the installation's record, another `witself local remove` that reaches that
record answers `busy` before it checks the binding, and changes nothing. An
earlier check can give another of the reasons above. Let the first removal end,
then run the command again if the installation is still there.

`service_binding_unreadable` means that the removal had to settle this cell
first, because a process with a number that this installation recorded still ran
without its host or an operation on the cell was open, and that what stands at
`binding.json` in the folder `service` is not a private file of this user or
could not be read. Nothing was changed. Run the command again. If it says the
same, remove the name `binding.json` by hand, and then run the command again.

If removal names an unsafe systemd directory, follow the directory guidance
below before retrying with the same arguments. A check during unregistering can
report `failed` even if the same problem would have caused `service_conflict`
at the start. The service may already be stopped or unregistered, and some
files may already be gone.

### `witself local start`

Run `witself local start --root PATH` on Linux amd64 to launch the installed
generation in this terminal. The command verifies the program of the activated
generation, checks that `binding.json` names the exact activation of that
generation or the one it directly replaced, and replaces itself with what the
installation's entry names. It keeps the same PID, process group and standard
streams. It prints no success receipt. Press Ctrl-C to request a clean shutdown
of the host and its children. A forced kill can leave children running. The
next host reconciles the journal and stops surviving children before startup.
After a forced kill, `state` stays `running` while the children survive, but
`ready` is false until a host runs again. Then `ready` can briefly be true for
the previous server until the new host stops it. Before restarting, note the
`pid` in `ROOT/run/server.json`; then wait until `status` shows `running`,
after any `busy` period, with a different `pid`.

| Flag | Description |
|---|---|
| `--root` | Supply the absolute installation path exactly once. |

Help exits 0 and usage errors exit 2. Before replacement, operational errors
exit 1 with one JSON line containing `operation`, `outcome`, `reason`, the
`installation_id` once known and the message when listed below. A refusal
precedes possible changes. A failure can leave changed service intent.
After replacement the host reports its own diagnostics. Its exit codes are
0 for normal completion or clean cancellation, 3 for invalid arguments,
4 for missing local runtime, 6 for refusal, 7 for contention and 8 for
failure after admission. A signal can also terminate the process.

Both launch commands can return `unsupported` (platform), `request_invalid`,
`not_installed` (missing installation record), `unreadable`, `cancelled` or
`failed` without a message. For `request_invalid` the root ends in a slash or
is otherwise not in its shortest form, is a link or not a directory, or is
longer than 86 bytes once links above it are resolved. Other reasons have these
messages, with three exceptions. When `register` returns `service_conflict`
because a directory on the systemd path has another owner or can be written by
others, its message names that directory instead. For the same conflict,
`start` uses the message in the table. When either command confirms a fault, it
adds how to use [`witself local repair`](#witself-local-repair) to the message
for `state_refused`, and `register` also to the one for `registered_unhealthy`.
When the refusal can come from a lost entry or a lost `binding.json`, both
commands add that `witself local repair` may fix it if the cell is stopped.
This follows `service_conflict` when the command has recognized the service
record as one of this installation that names its entry, or has found none, as
well as `exec_failed` and `registered_unhealthy` without a confirmed fault.

| Reason | Message |
|---|---|
| `unfinished` | Installation, removal or update is unfinished. Check witself local status. |
| `busy` | The installation is busy. If a foreground host is running, end it before trying again. |
| `service_conflict` | The service or its program could not be matched to this installation. |
| `state_refused` | The service cannot enter the running state. |
| `exec_failed` (start only) | The service host could not be launched. |

Both `start` and `register` can wait up to two seconds for a busy lock to
clear before reporting `busy`. If the installation is still busy, `register`
can report `service_conflict` or `manager_unavailable` from a single inspection
after the wait. If another command on this installation is running or the
user manager is restarting, retry `register` when it finishes.

**When a launch is refused.** The registered service is the unit
`witself-cell-INSTALLATION_ID.service` of your login.

- `busy` also appears while that unit is running, starting, waiting to retry or
  in a fault. Look with `systemctl --user status UNIT` and
  `journalctl --user -u UNIT`. `systemctl --user stop UNIT` stops the cell. The
  unit stays enabled and starts again at the next login, and `register` starts
  it again at once. A cold checkpoint needs the cell stopped. If the service
  record already held a fault when the command began and the host still runs, the
  reason is `busy` too. The message then does not name `witself local repair`,
  but `witself local status` shows `faulted`.
- `state_refused` means that the cell is in maintenance, or that it was stopped
  for good: after five failures within ten minutes, or when one of its programs
  could not be stopped. Trying again does not help. For a fault, but not for
  maintenance, the message also names `witself local repair`. Look for the
  cause in the host’s output (the terminal for `start`, the journal for
  `register`) and in the files below `ROOT/logs`, if there are any.
  `witself local status` shows a cell that was
  stopped for good as `faulted`. End its service host, then clear the fault with
  [`witself local repair`](#witself-local-repair), which keeps the database and
  the checkpoints. No repair ends maintenance. Removing the installation deletes the database and the checkpoints.
- `service_conflict` can mean that the program or unit changed, the unit
  belongs to a different installation, or a systemd directory is unsafe. It
  also covers a `service/binding.json` that, when the command checks it, cannot
  be read, is missing, or names neither the exact activation of the activated
  generation nor the one it directly replaced. Without a service record a
  missing entry gives this reason too. With one, `start` answers `exec_failed`
  for a missing entry. When `register` confirms the running host of a unit that
  was already registered, it also gives `service_conflict` if the entry cannot
  be read, is missing, or names the host of neither generation.
  For a refusal about the entry or binding, stop the cell and run
  `witself local repair`, then try again. If a removal was cut off, finish it
  with `witself local remove`.
- With `manager_unavailable`, you can use `witself local start` in the
  foreground when the installation is free.

The command executes the installation's entry, the link `witself-service-host`
in the installation folder. If the entry or `binding.json` is lost, end a
host that still runs, run `witself local repair`, and start again. If a
removal of this cell was cut off, do not start the cell. Run
`witself local remove` again. A removal deletes the entry first, then the
service record, then the file `pg/PG_VERSION`, and only then other data. Once
that file is gone, `witself local status` says `unfinished` for the stopped
cell, its `start` and `register` answer `unfinished` before they write
anything, and the repair does not write the entry. A cell whose removal was
cut off before that has lost no data. Without the entry and the service
record its `start` and `register` answer `service_conflict` before they write
anything, and the repair that writes the entry again says not to start the
cell if a removal was cut off.

If a start through the entry loads the host of the generation that was directly
replaced and that host passes its checks, it hands the start over to the
activated generation's host. This works in the foreground and at login.
The entry and binding can each still name the generation that was directly
replaced. Later starts leave both as they were.
An invalid handover target or failed replacement gives `handover_failed` and
exit code 6. If the journal cannot be read or has no settled activation, the
host gives the journal's refusal, also with exit code 6. Check
`witself local status` before trying again. If a file is damaged or cannot be
read, check the disk too.

Running the activated host by its own path also requires an entry that names
one of those two hosts. If the other checks pass and the entry is missing, is
the wrong kind of file or has the wrong text, the host reports `entry_invalid`
and exits with code 6. A link with the right text can pass this check even if
its target is gone. Starting through a broken link fails before that host runs.
With a settled journal, a host older than the directly replaced generation
reports `payload_identity_changed` and exits with code 6. To restore the entry
and binding to the activated generation, stop the host and run
`witself local repair`. Repair does not replace an entry that is the wrong kind
of file. Its message then gives the name to remove by hand before you run it
again.

The activated generation's own program can also say `payload_identity_changed`
if its file has changed or it cannot read it. Repair leaves damaged or missing
program files as they are. Check the disk and the rights on the file before
trying again. If the installed program is damaged and cannot be recovered,
remove the cell with `witself local remove` and install again. Removal deletes
the database and every checkpoint below `recovery/`.

Use the `witself` that installed the cell, or a newer one. An older one may not
be able to open the installation. Its `witself local status`, `start`,
`register` and `remove` then answer `unreadable`, and its
`witself local repair` answers `state_unreadable`. They change nothing, and
from an older program this answer does not mean that the cell is damaged. Do
not move or delete the installation folder, not even when an older
`witself local install` at the same path answers `unreadable` and its message
speaks of moving the directory aside. Run the command again with the right
`witself`.

**When registration or removal names a directory.** The check covers the
path from your home to the configuration directory (normally `~/.config`),
then `systemd/user` and its `default.target.wants` directory. If you use a
separate `XDG_CONFIG_HOME`, the check starts there or at its nearest existing
parent. The message identifies the first directory with an ownership or
write permission problem without printing your personal path.
The check also refuses a directory that is a symbolic link. In that case,
the message does not name the directory.

If you own the directory and the group or others can write to it, the message
usually gives a command for that directory alone. Use it only if it is safe to
remove that access. Run it in the same login, with the same `HOME` and
`XDG_CONFIG_HOME`, and check first that the path still points to that
directory. For example, the command for `~/.config/systemd` is
`chmod go-w -- "${HOME:?}/.config/systemd"`. For a parent of a custom
configuration directory, count up from the absolute configuration path and
set `DIR` to that parent’s absolute path first. The `:?` stops the command if
the variable is empty or unset. Never apply the change recursively. If the
directory is shared or is a link, check the login and configuration with its
owner instead.

Sometimes no command is safe, and the message gives none:

- You do not own the directory. Check the login and configuration with its
  owner before trying again.
- `HOME` is unset or relative. The check then uses the home recorded for your
  login, and `HOME` in your shell may lead somewhere else.
- `HOME` or a custom `XDG_CONFIG_HOME` is not in its shortest form, for example
  because it contains `..` or ends in a slash. The check removes these parts
  first. If `..` follows a link, your shell can reach a different directory.

In the last two cases the message gives the position in your effective login
home or configuration directory, also for a parent of a custom directory. Do
not adapt the example above. Find out which directory is meant, set the
variable to its full path in the shortest form and try again. The next message
can then name the directory exactly. A command can still appear when the other
variable names the directory exactly.

**Check the saved route after either launch.** A busy port can move the API.
Neither command reads or updates your saved sign-in. Using a stale route
could send your tokens to another listener. From another terminal check
`witself local status --root PATH` for this installation’s ID, readiness and
endpoint. Compare it with `witself account route show NAME`. Before using
the account, verify the listener and correct a stale route with
`witself account route set --local-endpoint URL NAME` using that endpoint.
The version probe alone cannot prove account identity.

Foreground startup does not contact systemd. Both launch commands prepare a
systemd-user descriptor. Removal first asks the systemd user manager of this
login. Registration records the absolute paths of the unit and its enablement
link in `service/registered` before creating either one. It writes the whole
record under a private name first and publishes it without replacing an
existing record, so an interrupted registration leaves no record or a complete
one. Repeating registration from a different configuration directory returns
`service_conflict`, also when that registration records its paths while this
one runs. A healthy repeat adds the record if it is missing, after checking
again that the installation and its descriptor are the ones it confirmed.
It also restores automatic startup if it was lost, without restarting the cell.

The unit names its installation in `WITSELF_LOCALCELL_INSTALLATION`. After a
host reads and verifies its own program, a different installation ID makes
it exit with status 6 and `localcell: installation identity differs` before
it starts anything. A unit left behind never starts a later installation at
the same root.

Removal checks the recorded paths even if the descriptor is missing. If the
manager reports no unit but either entry remains, removal returns
`service_conflict`. With a reachable manager and a valid service descriptor,
removal can stop surviving processes it verifies as this installation's when
the host lock is free or missing. This works with or without a registered
unit. If the manager confirms an owned registration, removal can also ask a
running host to shut down before unregistering the unit. Otherwise a held
host lock reports `busy`. Stop a foreground host with Ctrl-C in its terminal.
If the cell was `faulted` when this removal began, and this platform has
`witself local repair`, the message gives the order instead: check
`witself local status`, run `witself local repair` if the cell is still
`faulted`, end the host as that command explains, and then run the removal
again. The removal itself names no command that stops a host.

When removal has to stop programs of a cell that has a service record but no
host, it checks `binding.json` in the folder `service`. When the installation's
structure is valid and its journal is settled, removal checks the binding against
the activated generation and the one it directly replaced. A match at the named
generation's activation revision selects the activated generation's programs.
Otherwise a usable binding selects the generation it names. If the chosen
generation cannot be verified, removal has no programs to stop PostgreSQL.

If `binding.json` is missing or damaged, removal uses the programs of the
generation named by the service record, unless it is a `systemd-user` record
that names the installation's entry as its host. If the service record is of
that kind, `binding.json` is missing or damaged and a process with the number
recorded for PostgreSQL is alive, the step that chooses these programs changes
nothing and answers `busy`. Where `witself local repair` exists, run it, and
then run the removal again. If the removal then says the same, or if that
command does not exist on this platform, make sure that the PostgreSQL process
is this installation's, end it by hand, and then run the removal again. If the
number belongs to another program by now, leave that program alone and run the
removal again after it has ended or after the computer was restarted. If
PostgreSQL of this installation still runs then, the removal still needs the
programs that stop it. An unfinished update, a user manager that cannot be
reached while a unit is recorded, or a process that removal cannot check can
make the removal refuse before it reaches that step, with their own answers.
The first preparation by `start` or `register` writes `binding.json` for the
activation or finds it already written. It then writes the service record with
the entry as its host. Later starts leave the binding as it is.

If the manager is unreachable, removal can proceed only when there is
no `service/registered` record or both recorded entries are gone. All unit
and enablement directories must also be searchable and clear of entries for
this unit. Without a descriptor, a recorded unit must be absent even if the
manager is reachable. In either case the host lock must exist. Removal must
be able to take the host lock and confirm that no cell process is alive.
A held or missing lock or a live child reports `busy`.
Stop a managed host through its service manager. Only if the lock is free
and every survivor is verified as this installation's, run
`witself local start`, stop it with Ctrl-C, then retry removal. If the cell
cannot be started and has a service record, run the removal from a login where
the user manager is reachable. For a missing host lock or `manager_unavailable`,
retry from a login where `systemctl --user show --property=Version` works. If a
registration record remains but both the descriptor and lock are missing,
removal still cannot rule out a running host.

Removal refuses to signal a process it cannot identify as this
installation's. Check that process before retrying. Removal can report
`busy` after repair has set the desired state to `stopped`. If you keep
the cell, you may need to run `witself local start` or `witself local register`
again to bring it back up. If a recorded entry reappears under the removal locks,
a read-only recheck reports `service_conflict` or, with the manager still
unreachable, `manager_unavailable`. After repair or unregistration the same
check can report `failed`.

When removal finishes without the manager, its message says so. It checked
only the unit folders this login searches: a unit registered from a
configuration folder this login does not search stays behind. That unit cannot
start this or another installation. Remove it with
`systemctl --user disable witself-cell-INSTALLATION_ID.service` in a login
whose manager finds it, and delete its unit file.

### `witself local register`

Run `witself local register --root PATH` on Linux amd64 to enable and start
the verified host under the current login’s systemd user manager. End a
foreground host first. Registration persists until `witself local remove`
stops and unregisters the unit and deletes the installation. Use the same
machine and login for removal. Witself has no separate stop or unregister
command.

The unit belongs to the login's user manager. After a restart of the machine it
starts at the first session of that login, and without a session only if
lingering is enabled for the login. Registration never enables lingering.
Without it the cell also ends with the last session. To see whether a cell comes
back after a restart, log in and wait for `witself local status` to report
`running` and `ready` before you run `start`, `register` or `repair`.

systemd does not restart a service host that was killed or that ended by itself.
The cell then stays down until you start it again, for example with `register`,
or until the login's user manager starts the next time.

| Flag | Description |
|---|---|
| `--root` | Supply the absolute installation path exactly once. |

Help exits 0 and usage errors exit 2. A parsed command returns one JSON line.
Success exits 0 and includes `operation`, `outcome`, `installation_id`,
`state` of `running`, `ready` of `true`, the current `endpoint` and `message`.
The command waits up to five minutes after registration for the manager’s
actual host to confirm health and prints nothing meanwhile. A failed unit or a
fault ends the wait early:

- If the unit’s own host or its service records show a fault while the command
  confirms that host, the message names
  [`witself local repair`](#witself-local-repair). The reason is
  `registered_unhealthy` if this command registered the unit, which then stays
  registered. Otherwise it is `state_refused`. Run `register` again after the
  repair.
- If the manager reports the unit that this command registered as failed, the
  reason is `registered_unhealthy` and the message says that
  `witself local repair` may help if the cell is stopped.
  `witself local status` still shows whether the cell is `faulted`.

The command does not confirm a fault that the service record already held when
it began. While the host of that cell still runs, the reason is `busy` and the
message does not name `witself local repair`, but `witself local status` shows
`faulted`.

Ctrl-C ends only the wait: the unit stays registered and may still be starting,
and the same command can be repeated. Repeating it on a healthy unit observes
the host without rewriting intent or restarting it. To confirm a live host,
registration checks that it reports the activated generation. It checks that
the entry names the activated host or the host it directly replaced, and that
the binding names either exact activation. If the same host answers while
that evidence changes, registration tries again. If the evidence stays the
same and either record fails the check,
registration answers `service_conflict` for an already registered unit it
is checking, or `registered_unhealthy` after applying the registration. A repeat
can also refuse a missing or damaged binding before it asks the host.
For these refusals, stop the cell and run `witself local repair`, then retry.

The message begins “The unit is registered and healthy.” or “The unit was
already registered and healthy.” It continues “The saved route was not
changed. Before using this account, compare witself account route show NAME
with this endpoint. If different, run witself account route set --local-endpoint
URL NAME with this endpoint.”

Errors exit 1 with the same receipt format and shared reasons as `start`.
Registration can leave a unit behind even on failure or cancellation.
Check status before trying again. Additional messages are as follows.

| Reason | Message |
|---|---|
| `manager_unavailable` | The systemd user manager is unavailable. You can run witself local start in the foreground. You can remove a cell without the manager if it was never registered or its unit files are gone. |
| `registration_failed` | Registration could not be confirmed. The unit may already exist. |
| `registered_unhealthy` | Witself could not confirm the host's health. |
| `status_unavailable` | The unit is registered, but the current endpoint could not be confirmed. Check witself local status before signing in. |

### `witself local repair`

**Family status: implemented.**

Run `witself local repair --root PATH` on Linux amd64 to clear the fault of an
installed cell while no service host is running. The command first restores the
installation's entry if it is missing or out of date, also when the cell has no
fault. The entry is the link `witself-service-host` directly in the installation
folder; it is up to date when it names the service host of the activated
generation. The command then checks the record `binding.json` in the folder
`service` and restores it within the limits described below. That record is up to
date when it names the exact activation of the same generation. The first
preparation by `start` or `register` writes `binding.json` or finds it already
written, then writes a service record naming the entry. Later starts leave the
binding as it is.

If the service records hold a fault, the command then settles an interrupted
start or stop, stops the programs of this cell that still run, and clears the
fault. Without a recorded fault it leaves such programs alone. The next host that
`start` or `register` launches stops them before it starts the cell, and `remove`
can stop them too. The command starts nothing, deletes no user data, does not
contact systemd and never changes the requested state. It does not remove the
cause of the fault: find that first, or the cell can fault again.

| Flag | Description |
|---|---|
| `--root` | Supply the absolute installation path exactly once. |

Help exits 0 and usage errors exit 2. A parsed command returns one JSON line and
exits 0 for `succeeded`, or 1 for `refused` (nothing was changed) and `failed`
(something may have been changed). The members after `reason` are left out when
they are empty or false.

| Member | Value |
|---|---|
| `operation` | `repair` |
| `outcome` | `succeeded`, `refused` or `failed` |
| `reason` | One reason from the next table. |
| `record` | With `state_unreadable`, the record: `service`, `supervisor`, `transition`, `journal`, `manifest`, `run`, `boot`, `host_lock`, `owner_lock` or `installation`. |
| `installation_id` | The installation, once known. |
| `desired_state` | The requested state in the last read, `running` or `stopped`. |
| `journal_tail_discarded` | `true` if a last journal record that was cut off was discarded. |
| `stale_boot_records_removed` | `true` if process records of an earlier boot were removed. |
| `record_write_finished` | `true` if an interrupted write of the service record was finished. |
| `message` | What to do next. |

| Reason | Meaning |
|---|---|
| `repaired` | The fault is cleared. |
| `none` | The service records had no fault when the command read them last, and the command did not clear one. The message reports any observed or possible effects. |
| `host_running` | The service records hold a fault or an interrupted write, or cannot be read, and an authenticated service host answers the observation or defers it. A live host is never repaired. Beside a running host whose service records can be read and hold neither, the answer is `none`. |
| `busy` | A lock is held by another command or by a service host whose observation is silent or refused. |
| `maintenance` | The cell is under maintenance. |
| `operation_open` | The installation is incomplete, an operation did not finish, or ownership or the records changed. The message states the evidence for the refusal and whether earlier steps could have changed the cell. |
| `record_write_pending` | A write of the service record was interrupted, and it is not the repair’s own. |
| `state_unreadable` | The record named in `record` is missing, cannot be read, does not match this installation, or cannot be advanced. A later missing owner lock can follow earlier changes. |
| `binaries_unavailable` | A program of this cell may still run, and the installed programs that would stop it could not be verified. |
| `not_stopped` | With `refused`, the command was cancelled before it stopped anything. With `failed`, there are two cases. If the message speaks only of the entry or of `binding.json`, the command was cancelled after it wrote one of them, or may have, and it did not look for a fault. Otherwise the fault is still recorded, unless the message says that it may be: the command was cancelled, or a process named in this cell’s records could not be proven stopped. |
| `write_failed` | The entry, the record `binding.json` or another record could not be written, or `binding.json` could not be checked after the entry was written; the message says which. After a failed write of the entry or of `binding.json`, and after that failed check, the command did not look for a fault. After a failed write of another record the fault may still be recorded. If the disk is full, free some space before running the command again. Run `witself local status`. |
| `entry_blocked` | The records had no fault as for `none`, and what stands at the name of the entry, or at `.witself-service-host.next`, is not a link of this user, or what stands at `binding.json` in the folder `service` is not a private file of this user. The command does not replace it. Remove the name that the message gives by hand, and then run the command again. |
| `reinstall_required` | The records had no fault as for `none`. The installation's record of its versions has a form that this program does not read, or its trust records do not match it, so its entry cannot be checked. Remove the installation with `witself local remove`, and then install again. The removal deletes the database and every checkpoint below `recovery/`. |
| `unsupported` | This platform has no service host. The receipt has no message. |

**End the service host first.** A faulted host stays alive, and `repair` does not
stop it: you end it yourself. Before you act, find out how this host was
started. The command reads only the record of the registration and does not ask
the service manager.

- Press Ctrl-C in the terminal of a foreground host, even if the cell has a
  recorded unit.
- For a foreground host without a terminal, use the program that started
  `witself local start`, for example a supervisor or a script. Have it end that
  host with a normal SIGTERM, which the host handles like Ctrl-C. Do not guess a
  process number, match processes by name, force the end or signal the programs
  of the cell.
- For a host that runs under the registered service, first check with
  `systemctl --user status` that the unit from the message is active and belongs
  to this installation. Then run `systemctl --user stop` with that unit name. If
  the message names no unit, do not stop one.

Run `witself local repair` again only after the host has ended. While it still
runs, the command changes nothing and reports `host_running` or `busy`.

If the host could not stop one of the cell’s programs, stopping the unit lets the
service manager end that program. A forced end can leave the database to recover
at its next start.

**After the repair.** The requested state decides what the next login does. An
enabled unit starts the service host at login; the host starts the cell only if
`desired_state` is `running`.

| Registration | `desired_state` | At the next login | Start the cell now |
|---|---|---|---|
| Recorded | `running` | An enabled unit starts the host and the cell. | `witself local register` |
| Recorded | `stopped` | An enabled unit starts the host only. The cell stays stopped. | `witself local register` |
| None | `running` or `stopped` | Nothing starts. | `witself local start` |

Both commands request `running` themselves. The command reads only the record of
the registration, not the service manager, so a recorded unit can still be
disabled or gone. If that record cannot be read, the message names no command. If
the installation has to be removed and installed again, the message says that
instead of how to start the cell.

**When a write was cut off.** Every answer that follows a change can report
`record_write_finished`. It names that one step and does not say that a fault is
gone. For `record_write_pending`, `witself local start` drops the cut write and
sets the requested state to `stopped`, whatever the write asked for. It refuses
if the service record says maintenance. If the installation has to be removed
and installed again, `start` refuses it too, and the message names the removal
instead. What follows otherwise depends on the fault, and the message says which
case applies:

- With the mark in the service record, `start` then refuses with
  `state_refused`. Run `repair` again. The requested state is now `stopped`.
- With only the recorded failures, `start` then requests `running` and starts a
  service host that only reports the fault. End it with Ctrl-C, or without a
  terminal with a normal SIGTERM from the program that started it, and run
  `repair` again.
- Without a fault, `start` then requests `running` and starts the cell in the
  terminal.

**The installation's entry.** The command checks the entry before it looks for a
fault, and `binding.json` with it. A `binding.json` that names another activation,
including the one that was directly replaced, is brought up to date if its
record revision can advance. If the binding is missing, damaged, or stale with
the greatest record revision, the command writes a new record only if a
`systemd-user` service record names the entry as its host.

If the command cannot check the entry, the fault repair still runs, and its
answer stands. Only `none` without a change becomes `entry_blocked` or
`reinstall_required`. Beside every other answer the message says what the entry
needs, unless the answer already says it:

| The entry or `binding.json` was not checked, or not replaced, because | What to do |
|---|---|
| A service host or other work is using the installation. A healthy cell that runs answers `none` with this sentence. | Run the command again when no service host is running. |
| The cell is under maintenance. | Nothing. This command does not end maintenance. |
| An installation or a removal of this cell did not finish. | Run `witself local status`. |
| What stands at the name of the entry, or at `.witself-service-host.next`, is not a link of this user, or what stands at `binding.json` in the folder `service` is not a private file of this user. | Remove the name that the message gives by hand, and then run the command again. |
| The installation's record of its versions has a form that this program does not read, or its trust records do not match it, so its entry cannot be checked. | Remove the installation with `witself local remove`, and then install again. The removal deletes the database and every checkpoint below `recovery/`. |
| A record or the installation could not be read. | Run `witself local status`. If the message tells you to run the command again, do that first. |
| The command was cancelled before it checked the entry, or before it wrote `binding.json` again. The message says this beside `none` only. | Run the command again. |

The message does not mention an entry that is right. It is also silent when there
is none to restore: while no generation is activated, while an activation is
pending, or when the installation has no manifest. Without a manifest it still
says that the cell is under maintenance or that a record could not be read. If
`binding.json` is in the way, an entry that is missing or out of date is not
restored either until that name is removed, and the message then names only
`binding.json`.

A removal deletes the entry first, then the service record, and then the file
`pg/PG_VERSION`, before any other data. Without that file this command does not
write the entry. If a removal of this cell was cut off before that, the cell
has lost no data yet, and a repair can restore the entry. Do not start such a
cell; run `witself local remove` again. The message says this only when the
same command wrote the entry and the cell has no service record. A later
repair finds the entry right and does not say it. Run the removal again in
that case too.

**Trust records and a live program.** If the trust record of the
installation's activated generation is lost and a recorded program of the cell
still runs, the answer for a fault is `binaries_unavailable`:
`witself local repair` cannot end that program. `witself local start` is
refused for such a cell. Remove the cell from a login where the systemd user
manager is reachable. Without that manager the removal answers
`manager_unavailable` if a unit is recorded and `busy` if none is. Where no
unit is recorded, ending the process by hand can free the removal.

Even with the user manager, removal may have no programs to stop a PostgreSQL
that survives its host. When the service record names the entry, a missing
binding can leave removal without a generation to use. Repair cannot restore
that binding if it cannot read the installation's record of its versions or
verify its trust records. Even with a good binding, the chosen generation's
programs may be damaged or missing. This can also happen with a registered,
inactive unit. Make sure the PostgreSQL process is this installation's, end it
by hand, then run the removal again. Do not use PostgreSQL programs from
elsewhere.

**After a failure, or `none` after a change.** By then the command may have
written the entry `witself-service-host` or the record `binding.json`, added
journal records, updated the last operation in `manifest.json`, recorded a
database process it found, or stopped programs. The three change members report
effects observed by this command. The message also describes what earlier steps
may have changed. Read `none` and `operation_open` as reports of the command's
observations. Run `witself local status` before running the same command again,
which is safe. The database files stay as PostgreSQL left them. A process that
does not match its record is never signalled.

**When the command is cancelled.** Cancellation changes `write_failed`,
`binaries_unavailable` and `operation_open` without proof of unfinished work to
`not_stopped`. An incomplete installation or unfinished operation proved under
ownership keeps `operation_open`. A completed repair stays `repaired`, and every
other settled answer stands. If the command is cancelled while it writes the
entry or `binding.json`, or between the two, it ends there with `not_stopped` and
`failed`, before it looks for a fault. Run it again.

**Checkpoints.** A cold checkpoint can be tried before the next start. It refuses
unless PostgreSQL was shut down cleanly, which a repair cannot promise.

## First Implementation Slice

This is a target implementation sequence, not a shipped-command checklist.
The [family markers](#command-family-status) and explicitly implemented slices
above determine present availability.

The first CLI slice should validate the managed-service command shape while
using the local mock/development backend only as scaffolding where needed. The
broader repo implementation sequence, including `witself-server`, Helm,
Terraform, images, and release automation, is tracked in
[implementation-plan.md](implementation-plan.md). The full v0 release boundary
is tracked in [v0-scope.md](v0-scope.md).

- `witself version`
- `witself capabilities`
- `witself setup`
- `witself realm init` for local mock/development scaffolding only
- `witself realm create`
- `witself realm status`
- `witself agent create`
- `witself agent peers`
- `witself token create`
- `witself memory capture`
- `witself memory recall`
- `witself memory show`
- `witself memory list`
- `witself memory history`
- `witself memory adjust`
- `witself memory supersede`
- `witself memory forget`
- `witself memory restore`
- `witself memory reactivate`
- `witself memory evidence resolve`
- `witself memory delete`
- `witself remember` (target)
- `witself self show`
- `witself session start` (target)
- `witself session end` (target)
- `witself digest emit` (target)
- `witself ingest` (target)
- `witself bootstrap-instructions` (target)
- `witself fact set`
- `witself fact get`
- `witself password generate`
- `witself secret create`
- `witself secret list`
- `witself secret show`
- `witself secret reveal`
- `witself run`
- `witself totp enroll`
- `witself totp code`
- `witself policy create`
- `witself policy test`
- `witself group create`
- `witself message send`
- `witself message read`
- `witself reference resolve`
- `witself export`
- `witself mcp tools` as a schema preview command, even before `mcp serve`
  exists

`realm init` is included so early CLI work has a local store to exercise commands
before managed APIs are ready. It validates the same model-free lexical recall
contract offline and is not a production milestone. This slice is enough to
validate human use, deterministic recall, deterministic facts,
default-deny policy, security groups, inter-agent messaging, identity references,
and verified whole-account export while the managed backend takes shape. The
open-plane (memory/fact/identity) core ships first; the sealed credential plane
(`password generate`, `secret`, `run`, `totp`) is a defined v0 slice that
validates generated passwords, reveal-gated secrets, runtime injection, and
authenticator-style 2FA, and may be staged after the open-plane core. Sealed-plane
commands also exercise client-side envelope encryption under the agent vault
key; the backend stores ciphertext and redacted inventory.
