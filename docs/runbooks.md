# Runbooks

Hand-testing recipes for what is actually built and running. Grown one entry at
a time. Commands here use the `default` account — what every command picks when
`--account` is omitted and `WITSELF_ACCOUNT` is unset. To juggle several
accounts, add `--name NAME` at create and `--account NAME` everywhere after.

**Unrehearsed runbooks:** [Move a Professional account to Team by hand](runbook-professional-to-team.md) — not rehearsed; [Roll the control plane back to the previous release](runbook-control-plane-rollback.md) — not rehearsed; [Serving cell lost](runbook-serving-cell-lost.md) — not rehearsed; [The onboarding push: invite waves, then the open push](runbook-onboarding-push.md) — not rehearsed.

## Create an account on Witself Cloud

Open self-service signup is live. An invite-less signup records acceptance of
the current Terms of Service and Privacy Policy and must pass the production
Turnstile challenge. The first attempt returns the public challenge URL; open
it, complete the check, then repeat the command with the displayed token:

```sh
witself account create --email scott@witwave.ai --accept-terms
witself account create --email scott@witwave.ai --accept-terms \
  --challenge TURNSTILE_TOKEN
```

Production also applies daily quotas of 10 signups per source IP and 500
globally, in addition to the fixed edge request limits. Invite codes remain an
optional controlled-cohort path. A platform operator can mint a named, capped
code and inspect its live use count through the control plane. Disable it when
the cohort should stop accepting signups; disabling does not reset the count or
remove historical use records.

```sh
witself-admin invite create --code launch-2026 --max-uses 100 \
  --expires 2026-09-30T23:59:59Z --note "launch cohort"
witself-admin invite show launch-2026
witself-admin invite disable launch-2026
```

The account is remembered locally as `default` (binding in
`~/.witself/config.json`, token under `~/.witself/tokens/accounts/`).
Each `accounts` entry contains `id`, optional `email`, and an optional `route`
object with `kind: local` and a loopback HTTP `endpoint`; see
[connection routes](cli-command-surface.md#witself-account-route-showsetclear-name).
Creating a hosted account does not set a route.
Older releases ignore `config.lock`, so avoid changing local accounts with
an older release while another command is updating them.

## Publish the legal pages

The public `self.witwave.ai/legal*` pages live in the separate `witself-legal`
Worker in `web/legal/`, which bundles the Markdown in `docs/legal/`. A
control-plane deploy does not publish these pages. For a normal application
release, publish from the same clean release tag worktree used for the
control-plane deploy, after that tag's release workflow succeeds. Confirm that
`git status --porcelain` is empty and that `git describe --tags --exact-match
HEAD` identifies the intended release tag.

A policy-only update may instead publish only `witself-legal` from a clean,
tested commit merged to `main`, without an application release, control-plane
deploy, or plan deploy. This exception covers legal text and its version,
archive, fingerprint, and publication documentation changes; it does not cover
Worker logic or configuration changes. Before using it:

- Give changed policy text a new version and Effective date, preserve its prior
  text byte-for-byte under `docs/legal/versions/<version>/`, update the affected
  compiled consent version, and append its new fingerprint to
  `internal/legal/testdata/published-versions.json`. Never rewrite published
  fingerprints or archives.
- Pass the local full `make check` required by [CLAUDE.md](../CLAUDE.md), the
  legal version/archive tests, and the legal Worker deployment dry run. Require
  full GitHub CI to pass for the PR and exact merged commit; legal updates do
  not qualify for the brochure-only check path.
- Verify that the deployed control-plane version reads canonical consent
  versions through its `LEGAL_DOCUMENTS` binding and that the released CLI
  selects signup versions from `/legal/versions.json`. If either prerequisite
  is missing, use the coordinated, tagged application release procedure.
- Record the exact merged `main` commit being published and confirm its
  checkout is clean. This policy-only path does not require a release tag.

From the root of that worktree, run:

```sh
cd infra/cloudflare/control-plane
npm ci
npm run deploy:legal
```

`deploy:legal` runs exactly
`wrangler deploy --config ../../../web/legal/wrangler.toml`, using the local
Wrangler installed from the committed lockfile. It uses the legal Worker's own
configuration and does not run the control-plane config renderer or require its
deploy inputs such as `EMAIL_DIRECTORY_KV_ID`. Normal Cloudflare deployment
authentication is still required.

After publication, return to the repository root and compare the served
Markdown with the approved source:

```sh
curl --fail --silent --show-error -H 'Accept: text/markdown' \
  https://self.witwave.ai/legal/privacy | cmp docs/legal/privacy-policy.md -
curl --fail --silent --show-error -H 'Accept: text/markdown' \
  https://self.witwave.ai/legal/dpa | cmp docs/legal/data-processing-addendum.md -
curl --fail --silent --show-error https://self.witwave.ai/legal/versions.json
```

Require exact bytes, including Version/Effective lines, from the published
commit. Repeat the comparison with `?format=md` and for any other changed legal
document. Verify every manifest entry's version and `/legal/<slug>` path against
the bundled documents; unchanged entries must remain unchanged. An old page or
manifest means publication is not complete. The legal Worker derives the
manifest from those Markdown headers, and the control plane reads its Terms
and Privacy versions through `LEGAL_DOCUMENTS`. Normal application releases
still deploy the legal Worker and control plane from the same tag. See the
[release checklist](release-and-build.md#current-automated-release-and-rollout-boundary).

## Check account status

New accounts stay **pending** until the owner clicks the emailed verification
link. The time to do so begins with that first email, which names it; an account
that is not verified by then is closed, and its owner can sign up again. Run
`witself account resend-verification` to send a fresh link. It names the time
that is left and does not extend it. If the
server redirects the request, the CLI stops and shows only the destination
scheme and host when available. Check the address independently before
retrying with `--endpoint`.

Watch for the account to become `active` with the following command.

```sh
witself account status
```

## Create a realm and an agent

What an active account is for: realms partition the account, agents live in a
realm, and an agent token is the credential your agent actually runs with.
The ids come from each command's output.

```sh
witself realm create prod
witself agent create --realm realm_01xyz my-agent
witself token create --agent agt_01xyz
```

The agent token is written to
`~/.witself/tokens/accounts/default/agents/my-agent.token` — hand it to the
workload; `witself token revoke --token tok_ID --yes` kills it without touching
anything else.

## Inspect and install local AI integrations

Inventory is read-only. The normal view separates provider detection, platform
support, and persisted Witself state; `--verify` additionally checks each
installed provider against its exact recorded binding:

```sh
witself integrations
witself integrations --verify
witself integrations --verify --json
```

Preview a bulk install before changing provider configuration, then use the
literal `all` selector:

```sh
witself install all --agent my-agent --location home --dry-run
witself install all --agent my-agent --location home
witself install all --agent my-agent --location home --json
```

Do not substitute an unquoted `*`; the shell can expand it to filenames before
Witself receives the command. Bulk install skips runtimes that are undetected or
unsupported on the current platform, continues after an individual failure, and
does not roll back earlier successful runtimes. On native Windows, Cursor is
WSL-only: the vendor's native Windows installer has not been tested with
Witself, so install both the Cursor CLI and Witself inside the same WSL
distribution. Cursor is now the Grok Build desktop app; `witself install cursor`
covers its files and the older Cursor CLI, and `witself install grok` covers the
Grok Build terminal. `witself install cursor` needs the Cursor CLI installed, even
when only the desktop app is used.
Native Windows Claude Code and Grok Build install core MCP/routing without
transcript hooks, while Windows Codex receives user-scoped hooks.

After restarting each installed runtime, use `witself integrations --verify` to
check the local topology. A healthy result proves exact local configuration,
not that an authenticated provider model invoked a tool. End-to-end acceptance
uses a dedicated provider QA account and disposable provider profile, never a
personal profile. To remove every recorded integration while retaining Witself
tokens and queued transcript events:

```sh
witself uninstall all --dry-run
witself uninstall all
witself uninstall all --json
```

## List operators

Every account is born with one root operator, `owner` — the identity your
local token authenticates as. Operators you add later appear alongside it:

```sh
witself operator list
```

## Create a backup operator token

A second credential for the same operator, so losing `owner.token` doesn't
lock you out:

```sh
witself token create --operator --name backup
```

The token is written to
`~/.witself/tokens/accounts/default/operators/backup.token`. Copy it into a
password manager (1Password or similar) and delete the file — a backup that
lives beside `owner.token` disappears with it, and re-minting under the same
name refuses while the file exists. Add `--out -` to print to the screen
instead, or `--out FILE` for a path of your choosing.

## Revoke a token

Each token dies independently — revoking one never touches the others:

```sh
witself token revoke --operator --name backup --yes
```

Revoking by name also removes the managed token file (revoking by id leaves
files alone). Any token (an agent's, another operator's) can be revoked by id
instead: `witself token revoke --token tok_ID --yes` — ids are in the last column
of `witself operator list`.

## Recover a lost owner token

Recovery proves inbox control: a code goes to the account's email, and
redeeming it rotates the owner's credentials — the old tokens die, agents and
other operators are untouched. Requesting a code does not change the account
or its credentials; a new request replaces any earlier unused code. Requests
are rate-limited.

```sh
witself account recover
# check the account's email for the code (valid ~15 minutes), then:
witself account recover --code 123-456-789
```

`witself account list` shows this machine's local names and account ids — handy
when the token is gone but you need the id. From a machine with no binding,
use `--id acc_...` (add `--name NAME` to save the recovered credential).

Recovery revokes **every** token the owner holds — including a backup stored
in a password manager — so re-mint the backup afterward. Tokens on other
operators and agents survive; automation that must outlive a recovery belongs
on its own operator.

---

The entries below are rarely needed.

## Adopt an existing account

For a token that arrived without a local name: a teammate minted you an
operator token, the token predates local names (a pre-v0.0.63 `--out` file),
or this is a second machine for an account created elsewhere.

```sh
witself account adopt --id acc_01xyz --token-file teammate.token --name shared-account
```

The token is verified against the account's cell first — it must authenticate
and belong to `acc_01xyz`. On success the binding is saved like `witself account
create` would: follow-up commands are just `--account shared-account`.
`--name` is required; adopting never falls back to `default`.

## Change the account email

Owner-only; nothing else changes — tokens, operators, and agents all keep
working. Three emails tell the story:

1. **New address**: a confirmation code (proves the inbox can receive).
2. **Old address, immediately**: a warning that a change was requested — if it
   wasn't you, request a code with `witself account recover`, then redeem it
   with `witself account recover --code CODE`. Redeeming the code revokes
   every owner token, so a change that has not yet been submitted cannot
   commit with the old token.
3. **Old address, after the commit**: a revert link valid for **48 hours**.
   Clicking it points the account back at the old address and kills any
   outstanding recovery code — the safety net if a stolen token moved the
   email out from under you. It refuses politely if the email has since
   changed again legitimately.

```sh
witself account change-email --new-email new@example.com
# check the new address for the code, then:
witself account change-email --new-email new@example.com --code 123-456-789
```

## Add a second operator

For a teammate (or automation that must survive an owner recovery). Your side:
create the operator with a short-lived transfer token —

```sh
witself operator create --name "Alice" --token-name alice-bootstrap --ttl 24h --out alice.token
```

— then send Alice two things over a channel you trust: the `alice.token` file
and this command (fill in your account id from `witself account list`):

```sh
witself account adopt --id acc_01xyz --token-file alice.token --name work
```

Her side: the adopt binds the account on her machine, then
`witself token create --operator --name laptop` mints her own durable token into
her managed path — a credential only she has ever seen. The transfer token
expires within 24 hours on its own.

`witself operator delete --yes opr_ID` retires an operator and revokes everything
it holds.

## Forget a stranded local name

When an account is closed out from under the CLI — the verification window
expired and the reaper took it — the local name lives on with a dead token,
and `witself account close` can no longer authenticate to clean it up. Drop the
local binding, operator token and agent tokens (this never contacts the server):

```sh
witself account forget --account default --yes
```

Operator tokens that you created with a name stay on the machine. If the account
is still alive, revoke them before you forget the name, because revoking uses the
binding: `witself token revoke --account default --operator --name laptop --yes`.

## Suspend and resume an account

Suspend freezes ordinary account work while keeping credentials and explicit
safety paths alive — a reversible pause for time off, an audit, or a planned
migration. Agent-email receive controls are the narrow exception: lifecycle
state remains readable and an operator may disable an agent or realm layer
while suspended, but may not re-enable either layer until the account resumes.

```sh
witself account suspend --yes                       # optionally --reason "on vacation"
# ordinary domain commands now refuse:
#   witself: account is suspended — this action requires an active account
# harm-reducing receive shutdown remains available:
witself email operator receive disable --realm-id realm_aaaaaaaaaaaaaaaa
# status still works, and shows why:
witself account status
witself account resume
```

Only the owner can suspend or resume their own suspension. Future non-owner
suspensions (planned: migration, fleet-admin, billing) will refuse `witself account
resume` — the authority that suspended is the one that resumes.

## Close an account

Closing is permanent: every credential is revoked and the account is retired
(its record remains as a tombstone). On success the local name is removed too.

```sh
witself account close --yes
```

Add `--reason TEXT` to record why.

## Handle a data-subject request

A data-subject request asks to see, export, correct or delete personal data.

**Intake.** Requests arrive at `legal@witwave.ai` or as an in-product support
ticket. The [Privacy Policy](legal/privacy-policy.md) promises a reply within
30 days. Data-deletion tickets always go to a human
([support-policy.md](support-policy.md)).

**Who is asking.** No operator command exports, corrects or closes an account
for its owner, so the owner runs every step. Account-level steps (`status`,
`export`, `events`, `change-email`, `change-display-name`, `close`) use the
owner's operator credential. `recover` needs no credential; the code emailed
to the account address is the proof. Deleting one fact or memory
runs as the agent that holds it (`--account`, `--realm`, `--agent`, or an
agent `--token-file`); the owner manages those agents. Holding these
credentials is the identity check, and only the account email can recover the
owner credential; see
[Account email is the root of trust](security-policy.md#account-email-is-the-root-of-trust).
Never ask for a token, a recovery code or a vault key. An owner who lost the
credential runs `witself account recover`, then redeems the emailed code with
`--code`. Managed recovery works only for an active account: a suspended
owner who lost the credential has no self-service path, so escalate.

Transcript entry redaction uses the account owner's operator token (`root` or
`account_owner` role); other operators and agent tokens receive 403. Active or
suspended accounts may redact. Closing revokes every credential, so a closed
account cannot redact. An account move returns 409. See the Redaction section in
[the transcript ledger](transcript-ledger.md#redaction) for residual copies and the need
to redact again after restoring or importing an older copy.

**Someone else's data.** If the requester is not the account holder, for
example a person named in an agent's memories, the customer is the controller
of that content (see the Privacy Policy). Tell the requester to contact the
customer. Do not search customer content.

| Request | Owner runs | Notes |
| --- | --- | --- |
| Access and portability | `witself account status`, `witself export --out FILE`, `witself account events` | The export is the whole account and is verified before it is written. Sealed-plane values export only as ciphertext. `account events` is the owner's audit trail. |
| Correction | `witself account change-email`, `witself account change-display-name` | `change-email` sends a code to the new address; run it again with `--code` to commit. Agents correct their own facts and memories with their usual write commands. Delete a wrong item as in the next row. |
| Deletion of one item | `witself fact delete`, `witself memory delete` (as the agent) | Preview with `--dry-run`. `fact delete` applies with `--yes`. `memory delete` applies with `--yes --expected-version N --scrub-set-revision SHA256 --idempotency-key KEY`. Take `--expected-version` and `--scrub-set-revision` from the preview. Choose a fresh `--idempotency-key`; reuse it only to retry the same deletion. Deletion is permanent. |
| Redaction of transcript entries | `witself transcript redact` (owner operator token) | Preview with `--dry-run`. Apply with `--yes --expected-redaction-set-revision SHA256 --idempotency-key KEY`. Take the revision from the preview and choose a fresh key; reuse it only to retry the same redaction. Redaction is permanent. |
| Deletion of the account | `witself export --out FILE`, then `witself account close --yes` | See the timing below. |

```sh
witself account status
witself export --out FILE
witself account events
witself account change-email --new-email new@example.com
witself account change-display-name "New Display Name"
witself fact delete --dry-run PREDICATE
witself memory delete MEM_ID --dry-run
witself transcript redact TRN_ID --sequence N --dry-run
witself account close --yes
witself account recover
```

Closing revokes every credential at once. It does not delete content at once.
The cell's purge worker treats a closed account as eligible 720 hours (30 days)
after it closed. It runs every 5 minutes and takes up to 100 eligible accounts
per pass, in closure order. It waits while the account's vault lifecycle work
is active and while the account is being moved between cells. Afterwards only
a value-free tombstone remains; see
[the data-retention policy](data-retention-policy.md#account-closure-and-erasure).

The purge does not delete backup copies: account snapshots in R2, the nightly
encrypted cell database dumps, pre-migration database dumps, and evacuation
archives in R2. How long each copy is kept depends on bucket lifecycle rules
and operator procedures that Git does not record. An evacuation archive of a
closed account is kept as durable retention and is never restored, so the
purge does not reach it. Stripe keeps its own billing records. The control
plane's directory keeps routing entries without the email address. An email
change keeps the old and new addresses in a control-plane record that is
deleted when its code is used and otherwise expires after 30 minutes; its
revert record keeps both for 48 hours.

**Reply.** Answer within 30 days of the request and say what was done. For a
closed account, give the closure time and the earliest purge time, 720 hours
later. Do not confirm that the purge has finished: no operator command reads
one account's purge state yet.

## Close a realm without resurrecting its email route

Delete every agent and permanently retire every memorable alias in the realm,
then use the ordinary named-account command:

```sh
witself realm delete --account default --yes realm_aaaaaaaaaaaaaaaa
```

For a managed account this calls the control plane, which persists one exact
close operation, verifies there are no live/pending aliases, prepares the cell
route generation, publishes the canonical tombstone, and commits the cell
soft-delete. A response such as `close accepted (publish_retired)` is success:
the durable alarm continues the same operation until complete. Repeating the
same CLI command uses the same deterministic idempotency key and is safe.

An error that says the realm still has agents or aliases, or does not exist,
changes nothing and is final, unless an earlier close of the realm was already
accepted: no close stays behind that could retire the realm later. A close that
has fenced the cell is kept and finished even if a repeat answers such an error.
Remove what is left and run the command again. An accepted close goes on through
timeouts and unavailable cells, but until the cell is fenced it also ends at the
first such refusal; the realm then stays in `witself realm list`. The
control-plane log shows each end as `realm_close_order_ended`, without account
or realm.

Releases before this rule kept a refused close and retried it at least hourly.
Their stored orders do not say whether they were refused or only failed. At its
next retry, such an order goes on if it never failed or if the cell is already
fenced for it. Any other ends with `reason` `needs_new_request`, and the realm
closes only when the command is run again.

Do not bypass this path by calling the managed cell's realm-delete endpoint;
the cell refuses that operation before its canonical retirement fence exists.
Explicit `--endpoint` plus `--token-file` remains the self-hosted path and
directly deletes an empty realm while writing the same portable retired shape.

## Deletion protection and break-glass

Inventory version 1 accepts `deletion_protection` on each cell and in
`defaults`: **cell record > defaults > true when absent**. It is independent
of the existing `minimal` and `prod` sizing profiles; both are protected by
default. There is no CLI override. Missing inventories and unrecorded cells
remain protected, even with `-allow-unknown-cell`.

```yaml
version: 1
defaults:
  deletion_protection: true
cells:
  aws-production-usw2-primary:
    cloud: aws
    account_alias: production
    region: us-west-2
    role: primary
    profile: prod
    deletion_protection: true
```

`witself-infra config show -cell CELL` reports the effective value. The CLI
passes it as `witself:deletionProtection` to the inline program, where absence
also means true. `up` and `preview` do not edit the inventory. A false default
is supported; use a cell-specific edit for an auditable break-glass target.

### Provider primitives

Names below are Pulumi logical names. The false column describes a cell that
has never enabled protection; Azure's irreversible exception follows the table.

| Provider/resource | Previous posture; `deletion_protection: false` | `deletion_protection: true` |
| --- | --- | --- |
| AWS RDS instance `witself` | `deletionProtection=false`; existing snapshot/backup policy unchanged | RDS `deletionProtection=true` and Pulumi `Protect` |
| AWS Secrets Manager `witself-db`, `witself-bootstrap-token`, `witself-provision-token` | Recovery window 0 for minimal/unknown profiles, 30 days for prod | Maximum 30-day recovery window; no `ForceDeleteWithoutRecovery`; Pulumi `Protect` |
| GCP Cloud SQL instance `witself` | Both protection booleans false; `deletionPolicy=DELETE` | `deletionProtection=true` and `settings.deletionProtectionEnabled=true`; Pulumi `Protect` on instance and logical database |
| GCP Secret Manager `witself-db`, `witself-bootstrap-token`, `witself-provision-token` | `deletionProtection=false`, `deletionPolicy=DELETE`, no version-destruction delay | Provider-state `deletionProtection=true`, Pulumi `Protect`, and `versionDestroyTtl=2592000s` (30 days) |
| Azure PostgreSQL Flexible Server `witself` | No management lock | `authorization.ManagementLockAtResourceLevel`, `CanNotDelete`, scoped to `Microsoft.DBforPostgreSQL/flexibleServers/<server>`; Pulumi `Protect` on server and logical database |
| Azure Key Vault `cell` | Soft delete enabled, retention 7 days, purge protection unset | Purge protection enabled; same 7-day retention; Pulumi `Protect` |
| Azure Key Vault secrets `witself-db`, `witself-bootstrap-token`, `witself-provision-token` | Vault soft-delete policy, no Pulumi protection | Vault soft-delete/purge policy and Pulumi `Protect` on each secret |
| Civo Kubernetes Secrets `civo-postgres-auth`, `witself-db`, `witself-bootstrap`, `witself-provision`, `witself-backup` | Kubernetes deletion; no provider recovery/purge primitive | Unchanged; the inventory destroy gate still applies to Civo |

AWS and GCP create one version per secret. Versions remain replaceable for
credential rotation; their parent stores are protected. GCP's
`deletionProtection` is provider-enforced, not a Secret Manager API flag.
Its destruction delay protects versions, not whole-secret deletion; there is
no Azure-style purge protection. Civo PostgreSQL is managed through GitOps
inside Kubernetes. State-backend KMS/Key Vault resources are outside the cell
resource graph and this field.

Azure purge protection **cannot be disabled once enabled**. False removes
reversible protection while omitting and ignoring changes to
`properties.enablePurgeProtection`. Break-glass permits soft deletion, not
immediate purge or reuse of a retained vault name. Retention stays at 7 days
because Azure permits setting it only at vault creation. See
[Azure soft-delete and purge rules](https://learn.microsoft.com/en-us/azure/key-vault/general/soft-delete-overview).

### Adopting protection without replacement

For pinned AWS v6.83.4, GCP v9.36.0, and Azure Native v3.27.0 providers, **none
of the selected changes requires replacement of a database or secret store**.
Protection flags and recovery settings update in place; Azure adds a separate
lock; Pulumi `Protect` changes state metadata. First adoption may show updates
and an Azure lock create, so it is not necessarily a zero-change preview.
Mocks do not prove a live-stack no-op; inspect the actual preview during an
authorized rollout.

CLI `preview` and the preview performed by `up` refuse database/store deletion
or replacement while the effective field is true, including legacy resources
whose old state has `protect=false`. The error lists the affected resource
URNs. `up` applies the exact reviewed saved plan; its private temporary plan
is removed afterward. With the field false, previously applied Pulumi or
native protection still blocks combining unprotection and replacement in one
update for database/secret stores.

For Civo, the cluster and workload namespace registrations do not set Pulumi
`Protect`: recording `deletion_protection: false` permits replacement on the
next `up`, without a separate unprotection interlock. Only `destroy` inspects
the persisted stack state and refuses while it still records protection, so a
cell whose state carries the protection fields needs an applied unprotection
`up` first. Legacy state that predates those fields records no protection and
passes that check. Keep protection enabled throughout a node-count change.

If a provider proposes replacement to enable protection, do not apply it.
Use a provider-supported in-place protection operation, then
`witself-infra refresh -cell CELL` and preview again. If no in-place operation
exists, arrange a separately reviewed migration with backup/restore validation;
this feature will not replace the store. Changing Azure retention is a separate
migration decision, outside this field.

Replacement behavior is documented by the pinned provider implementations:
[AWS RDS update](https://github.com/hashicorp/terraform-provider-aws/blob/f7a3b98da589ab1d52756b0dcee0dbf2de83d635/internal/service/rds/instance.go#L2531),
[AWS secret recovery/delete](https://github.com/hashicorp/terraform-provider-aws/blob/f7a3b98da589ab1d52756b0dcee0dbf2de83d635/internal/service/secretsmanager/secret.go#L369),
[GCP SQL schema](https://github.com/hashicorp/terraform-provider-google-beta/blob/313c9ff796034d7dfe47057db24fb5d0d1af70e3/google-beta/services/sql/resource_sql_database_instance.go#L280),
[GCP secret mutable settings](https://github.com/hashicorp/terraform-provider-google-beta/blob/313c9ff796034d7dfe47057db24fb5d0d1af70e3/google-beta/services/secretmanager/resource_secret_manager_secret.go#L381),
and [Azure lock semantics](https://learn.microsoft.com/en-us/azure/azure-resource-manager/management/lock-resources).
The [Pulumi engine replacement check](https://github.com/pulumi/pulumi/blob/v3.260.0/pkg/resource/deploy/step_generator.go#L1951)
explains why protection adoption also needs plan review. Synthetic engine-event
tests cover that refusal because resource mocks do not execute provider diffs.

### Two-step unprotect, then destroy or replace

For Civo replacement, this sequence is an operator procedure, not an enforced
two-step interlock: recording false already permits replacement on the next
`up`. Before `destroy`, the tool refuses while the persisted stack state still
records protection, which enforces the separate applied update for every cell
whose state carries the protection fields. Legacy state that predates those
fields records no protection and passes that check.

1. Record the break-glass decision in the operator's inventory
   (`~/.witself/infra.yaml`, or the same `-config` path used to provision the
   cell): edit **that cell** to `deletion_protection: false`. Keep the edit in
   the normal inventory audit trail; there is no CLI bypass.
2. Apply a **separate unprotect-only update**, retaining all other resource
   inputs. Preview must remove Pulumi protection, disable RDS/Cloud SQL and GCP
   secret protection/delay, restore AWS's profile recovery window, and remove
   Azure's database lock. Azure purge protection remains enabled.

   ```sh
   witself-infra config show -cell CELL
   witself-infra preview -cell CELL
   witself-infra up -cell CELL
   ```

3. After that update succeeds, follow the evacuation, backup and typed-cell
   confirmation procedure below, then run `witself-infra destroy -cell CELL`.
   For replacement, make the intended resource change in a subsequent update.
   Existing account and confirmation gates still apply.
4. If the cell remains in service, restore `deletion_protection: true` on its
   record and apply a separate update to re-enable protection.

A protected destroy refuses before provider identity, credentials, placement
reads or fleet operations and names the record edit and separate `up` required.
Editing the record alone does not change applied protection: destroy also checks
the exported stack state before fleet removal. Remaining Pulumi protection,
native deletion flags, the Azure database lock, or the applied
`deletionProtection: true` output cause refusal; unreadable or unsupported
snapshots fail closed. Azure's irreversible purge protection and AWS's prod
recovery window allow the subsequent soft-delete destroy.

## Account moves in a chosen order

For a large account, use **`cells evacuate` then `cells restore`**, and rehearse
the evacuation path with its stream/verify timing lines. The conservative rule
is that an archive above about 400 MB needs rehearsal evidence or the cell-side
asynchronous export follow-up before moving. This guidance does not cover kind
`move` (rebalance): its target reservation lease is five minutes and is renewed
only between steps; the verify tick also continues into import START, which
reads the whole archive again.

Run outside **00:00–00:30Z** (a conservative backup exclusion window), with the
placement runner disabled, no open backup job for the account, and no train or
control-plane deploy. Keep `witself-admin cells evacuate NAME --account ID`
connected. Updated clients allow 30 minutes for evacuation; restore remains at
10 minutes, and old evacuation clients still time out at 10 minutes. The message
`evacuate request failed; inspect control-plane diagnostics` indicates a request
failure; when caused by the client deadline it is not proof that evacuation
failed. Check `GET /v1/directory/ID` before deciding what to do next.

After a client timeout or cut stream, an alarm can re-stream successfully only
if the earlier cell-side export has ended. Otherwise the retry waits on the
account row lock, hits the 120-second idle timeout, and aborts. The account is
reactivated on the source once the earlier export ends; re-run the evacuation
afterwards. Re-running while a tick holds the fence (up to 15 minutes) returns a
`pending` row with `reason:"busy"` and exits zero, without adding a failed account
or incrementing completed progress. Wait and read the directory. Between ticks,
a re-run resumes verification inline without re-exporting. After completion,
evacuating the same account from the old cell returns 404 because it is no
longer routed there.

`witself-infra` follows the same contract in its evacuate and restore loops: it
prints `pending ACCOUNT on CELL`, never counts a pending row as evacuated or
restored, waits 30 seconds when every row of a batch was pending, and stops
with the account named when a pending row is not retryable.

Updated `witself-admin cells restore` reports `pending`, `attempts`, and
`retryable` while an async import continues. `pending` with `reason:"busy"`
means another `/run` or alarm holds the lifecycle fence; it is expected during
an in-flight import and is not a failure. Re-run `cells restore` after fixing a
cause to immediately re-drive a non-running job. Remaining work includes
pending accounts, even when the command exits zero. Inspect a pending or busy
account with `witself-admin placement lifecycle --account-id ID` without
competing for its fence.

Upgrade the control plane to support `account_id` selectors before using this
sequence. Older handlers ignore that field and can evacuate a different account.

Use fleet registry names (which may differ from inventory names) and the managed
fleet token or `--token-file PATH`; never place a credential value on argv.
Confirm DST is accepting and satisfies the account's placement policy. Coordinate
with the placement runner and other operators so they do not restore the archive
before this sequence finishes.

```sh
witself-admin cells drain SRC
witself-admin cells evacuate SRC --account ID
witself-admin cells restore DST --batch 1
# Verify GET /v1/directory/ID resolves to DST before continuing.
```

Repeat per account in the chosen order, leaving the founder until last if needed.
Evacuation selects exactly ID and ignores `--batch`. Restore has no account
selector: `--batch 1` restores the first eligible archive, so an existing backlog
can select a different account. Inspect the returned account ID and verify the
specific directory route after every restore. Restore defaults to batch 4;
`--all-regions` relaxes only legacy archive region matching, never hard policy pins.
Move commands print only account IDs, success/error status, and remaining work
(with schema and cell metadata in JSON); an account failure exits nonzero.

While ID remains archived, rollback is:

```sh
witself-admin cells undrain SRC
witself-admin cells restore SRC --batch 1
# Verify GET /v1/directory/ID resolves to SRC.
```

Same-cell restore verifies the archive and promotes frozen rows in place. Once
the account is routed to DST, rollback requires another evacuation from DST
and restore to SRC. See [admin account moves](witself-admin.md#account-moves)
for selector grammar, output, and fleet rebalance dry-run behavior.

### Agent email across a move

Before a cohort account leaves, converge `v0.0.317` or newer on source and
destination (and backup cells), including the destination's first-sync pins.
Start a new cell with email dark until its four operator Secrets exist, then
enable through the separate config-only rollout. Pre-list the moving account
on the destination and leave it in the source fleet cohort. Prove the cohort
and retry-canary Secret bytes equal the source's using in-memory comparisons
that emit only match/mismatch. Startup counts cannot prove ID correctness.
Provision a destination provider-event token and per-cell dispatch key; retain
the fleet receive relay key and use the destination registry name as audience.
Prepare the send Worker's signer entry with the exact sending accounts, and
its destination event-target entry with the new signer plus every unexpired
historical signer. Keep the source entry, Secrets, and signer for reverse moves.
These are operator prerequisites, not actions performed by the move command.

The lifecycle suspends email projections before removing the source route,
imports email tables with the account archive, and republishes projections
after committing the destination route. Frozen accounts tempfail. From
`v0.0.318` mail for a resident account that is missing from the ingest cohort is
deferred instead of rejected, unless a route check refuses the recipient.
Destination pre-listing is still required:
deferred mail is not delivered until the cohort is corrected, and sending
servers give up after some days. Evacuation refuses while an outbound row is
`provider_started`; wait and retry.

Between `cells evacuate SRC --account ACCOUNT` and `cells restore DST --batch 1`,
replace `EVENT_TARGETS_JSON` so the account targets DST and retains all required
signer provenance. Re-apply the send Worker gates, verify its version and Queue
state, then promptly start restore. Repoint and verification must precede
activation: lifecycle restore has no operator pause between import and
activation. Events reaching DST before import commits retry; the frozen
source refuses receipt writes. The budget is 25 retries at 60 seconds, then
the dead-letter Queue requires manual re-drive. The account stays archived
while the replacement is installed and verified.

Immediately after restore, verify the directory route, one accepted inbound
message, an accepted outbound send under the destination signer, a provider
event callback answered 204, and the strict read-only destination canary
manifest. That operation requires every cohort account to be resident and the
canary to be live. Update canary and near-limit endpoint variables and any
explicit operator `--endpoint` to DST when their recipients moved.

Before the first move, prove public `/v1/version`, the control plane's cell
probe, Secret byte equality, the startup line, the send Worker's version and
gates, and the destination's receive boundary with
[the reachability probe](#probe-a-new-cells-agent-email-boundary-before-its-first-account).
The probe needs no account, cohort entry, allowlist change, routing rule, or
Worker deployment. It does not prove Email Routing, the receive Worker's route
resolution, allowlist, or own fetch, the cohort, storage, owner read-back, the
dispatch signer, a provider-event callback with its token, or an `applied`
republish with the new audience and URL. The receive smoke relay forwards only
to loopback and needs a resident mailbox.
`witself-server agent-email provider-event-canary` binds a loopback listener
and needs a recent accepted send for a resident account. Under the
Founder-only cohort contract, the first delivery end to end on a new cell is
still the Founder move; an edge transport failure tempfails and provider
events have the bounded retry budget above.

While the account is archived, rollback to SRC also requires pointing its
event target back to SRC and verifying the replacement before restore. After
activation on DST, use a reverse evacuation and restore with the same ordering.
Before rolling a cell below `v0.0.317`, first disable receive or select a new
immutable resident-only cohort Secret (disable receive when no cohort account
is resident, because an empty cohort is rejected). Keep historical signer provenance until
all its routes pass their 400-day expiry; keep the source cell's configuration
until retirement so the reverse move remains possible.

### Probe a new cell's agent-email boundary before its first account

Run this against a new cell after it answers on its public host, and again
after its config-only email enablement has rolled, before the first cohort
account moves. The probe needs no account, cohort entry, allowlist change,
Email Routing rule, Worker deployment, or Secret. It sends no email and writes
nothing on the cell. It uses only Node built-ins and this repository's
receive-edge modules, so it runs from a checkout of `main` without a
dependency install. Calibrate it once against a serving cell that already
receives mail, so that a later failure belongs to the new cell and not to the
probe.

`ENDPOINT` is the cell's registry endpoint, `.cell.endpoint` in
`witself-admin cells show CELL --json`; the control plane appends
`/v1/internal/agent-email:ingest` to it when it projects routes. `CELL` is the
registry name, which the control plane projects as the receive audience.

Public mode needs no credential:

```sh
node infra/cloudflare/agent-email/scripts/cell-reachability-probe.mjs \
  --mode public --endpoint "$ENDPOINT" \
  --expect-receive on --expect-provider-event on
```

It reads `/v1/version`, fails when the cell's `Date` header and the local
clock differ by more than 60 seconds, and POSTs without credentials to the
ingest route and to the provider-event route. With `--expect-receive on` the
ingest route must answer 401 `invalid_relay`; with `off` it must answer the
server's own 404, which proves that receive is not wired. With
`--expect-provider-event on` the provider-event route must answer 401
`auth_failed`; with `off`, the server's 404. Use `off` right after the first
sync to prove that a dark cell is dark, and `on` for each route after its
enablement has rolled.

Signed mode also proves that the running cell trusts the fleet relay key for
its own audience and for no other. It reads the fleet relay private key, as
base64 or PEM PKCS8, from standard input only. Pipe it from approved escrow in
the same command, never from a pod or provider log, and never write it to a
file. The committed public key comes from the cell's generated values
(`CATALOG_NAME` is the cell's directory under `.gitops/cells`). Run the whole
block in one shell; `READ_RELAY_KEY` stands for the escrow's read command,
which must print only the key:

```sh
set -euo pipefail
RELAY_PUBLIC_KEY=$(sed -n "s/^ *relayPublicKeysJSON: '\(.*\)'$/\1/p" \
  ".gitops/cells/CATALOG_NAME/values.yaml" | jq -r '."relay-2026-08"')
READ_RELAY_KEY | node infra/cloudflare/agent-email/scripts/cell-reachability-probe.mjs \
  --mode signed --endpoint "$ENDPOINT" --audience CELL \
  --expect-receive on --expect-provider-event on \
  --key-id relay-2026-08 --relay-public-key "$RELAY_PUBLIC_KEY" \
  --relay-private-key-stdin --large-body
```

Before its first request, signed mode refuses unless standard input is not a
terminal and holds at most 4096 bytes, and the key's public key equals
`--relay-public-key`. On a `cells.witself.witwave.ai` host, `--audience` must
be the cell name in the host. It then signs, with the receive Worker's own
signing code and header set, two relays for one random canonical
`@witmail.net` address that no agent owns. The first names the control
audience `witself-reachability-control`, which is no cell's audience, and must
be refused with 401 `invalid_relay`. The second names `--audience` and must
come back 404 `unknown_recipient`: the cell verified the key, signature,
audience, timestamp, and body, looked the address up in its database, and
stored nothing. `--large-body` repeats the second relay with a 4 MiB body,
which the cell must read within 30 seconds, so run it from a host with enough
upload bandwidth. While it uploads it holds one of the two relay body-read
slots of the API pod that answers it, so a real delivery arriving at that moment
may tempfail once and be retried by the edge. The default envelope is `witself-email-relay-v2`;
pass `--relay-version witself-email-relay-pilot-v1` only if the deployed
receive Worker still sends v1.

The probe prints one JSON document and exits 0 only when every check passed.
It stops at the first failed check, sends nothing further, and reports the
remaining checks as `not_run`. The document names the host, the cell version,
the store schema, the clock difference, and one result per check. It never
contains a key, signature, digest, recipient, or token. Each check reaches
only the pods that answered it.

| First failed check | Look at |
| --- | --- |
| `version` | DNS, certificate, load balancer, ingress, or no ready API pod |
| `clock` | the node clock of the cell or of the operator host; relays fail beyond the replay window |
| `ingest_unsigned` | 404 with `on`: the pods that answered run without receive; an invalid receive configuration stops new pods at startup, so check the rollout and pod status; 401 with `off`: receive is wired; `unexpected_body` on a 404: the answer did not come from the server |
| `provider_event_unauthenticated` | 404 with `on`: the pods that answered have no provider-event token; a token outside 32 to 4096 bytes stops new pods at startup, so check the rollout; 401 with `off`: the route is wired |
| `ingest_control_audience` | the cell accepted an audience that is not its own; stop and inspect its receive audience |
| `ingest_unknown_recipient` | 401: the running audience or relay public key differs from the committed values; 503: database or ingest failure, or both body-read slots of the answering pod busy; re-run once |
| `ingest_unknown_recipient_large` | as above; a 503 while the small relay passed usually means the upload took longer than 30 seconds or a slot was busy; re-run once from the same host |

The probe does not exercise MX, Email Routing, the receive Worker's route
resolution, allowlist, gates, DMARC handling, or its own fetch from
Cloudflare; the receive cohort, entitlement, rate limits, storage, or owner
read-back; the `applied` republish with the new audience and URL; the
dispatch signer; or a provider-event callback with its token. The checks after
restore in [Agent email across a move](#agent-email-across-a-move) remain the
proof of a real delivery.

## Decommission a cell and preserve its accounts

`witself-infra destroy` is the fleet operator's counterpart to signup: it drains
the cell (stops placement), evacuates every account into a per-account archive
in Cloudflare R2, then removes the cell from the fleet and tears down the AWS
resources. The accounts wait in R2 as `archived — awaiting placement` until
they are restored onto another cell.
Drain uses an accepting-only `PATCH /v1/cells/:name` with `accepting=false` and
requires control plane **v0.0.274 or newer** (the #378 release).
An unregistered cell skips fleet removal and proceeds to infrastructure destroy,
subject to the existing destroy safety guards.

Before using this procedure, complete the separate unprotect update in
[Deletion protection and break-glass](#deletion-protection-and-break-glass).

```sh
witself-infra destroy \
  -account-alias sandbox -aws-profile witwave-sandbox \
  -backend s3 -cloud aws -region us-west-2 -role dev \
  -control-plane https://self.witwave.ai \
  -fleet-token-file ~/.witself/tokens/fleet.token \
  -domain cells.witself.witwave.ai
```

Destroy safety runs four fail-closed guards before provider or Pulumi work.
First, the exact cell/stack name must exist in the current
`~/.witself/infra.yaml` inventory; `--allow-unknown-cell` overrides only that
phantom-stack check. Second, effective `deletion_protection` must be false;
there is no flag override, and an unrecorded cell remains protected. Third,
the control plane must report zero live and zero archived accounts still
placed on that cell; use `--force-with-accounts` to acknowledge known nonzero
counts, or `--skip-account-check` when placement status cannot be checked
(including an intentional self-hosted destroy with no control plane). Finally,
an interactive operator must type the exact cell name; a non-interactive
invocation must instead pass `--yes-cell=NAME`, with `NAME` exactly matching the
target. The account flags do not imply `-destroy-accounts`, which remains the
separate data-purge choice. After these guards, the CLI verifies the exported
stack has applied unprotection before it drains or removes the cell.

You'll see one line per account: `evacuated acc_… from <cell>` for real users,
`reaped pending acc_… on <cell> (no archive)` for signups that hadn't yet
verified their email (those die with the cell — incomplete signups are not
preserved). The loop ends with `<cell>: N accounts evacuated to Cloudflare R2`,
after which Pulumi tears down the stack.

Evacuation does not make an R2 upload authoritative merely because its HTTP
body reached EOF. Each attempt uses an isolated object key, then the Worker
streams the committed object back through gzip, tar, manifest, and trailing
checksum validation before it writes `archived:` or removes `acct:`. A failed
validation deletes only that attempt's object and leaves routing intact. The
control plane then removes the exact source write fence only after the cell
acknowledges that same evacuation id as aborted. If that acknowledgement is
ambiguous, the account intentionally remains fenced and routed rather than
guessing that it is safe; do not tear the cell down. Diagnose the source-cell
export log and retry evacuation.
Every close, evacuation, and restore for an account is serialized through that
account's Durable Object, and an existing `archived:` pointer is revalidated
before it can retire a still-live source route.
The SHA-256 checksums and in-memory manifest, scope, and graph checks detect
truncation and accidental corruption; they are integrity checks, not archive
authentication. A compromised writer that can forge both an archive and its
checksums is outside this mechanism's guarantee, so preserve the provision-token
and R2 access boundaries.

R2 bucket invariant: the archive bucket must have a lifecycle rule that aborts
stale incomplete multipart uploads for every prefix. The production
`witself-archives` bucket uses `Default Multipart Abort Rule` with a seven-day
limit. Do not remove or narrow that rule: a Worker terminated before it can
record the multipart upload id cannot abort that upload itself. If multipart
completion is ambiguous before archive authority is committed, the Worker
persists `abort_requested` before requesting the exact source abort, then
persists its receipt in `abort_cleanup_pending` before deleting only that
attempt-unique completed object key. The alarm retries deletion and exact
target-reservation release before retiring the operation; it never re-exports
after durable abort intent. The original live route remains authoritative.

Once either abort phase is written, the supported rollback floor is a Worker
that understands both `abort_requested` and `abort_cleanup_pending`. Older
readers, including v0.0.283, reject these phases and retain the alarm and object,
but cannot finish cleanup and may renew a move's target reservation. An
emergency older rollback therefore pauses cleanup and can block further
lifecycle operations: restore a compatible reader, and never rewrite the
phase backward or clear its alarm. This does not authorize scanning or deleting
older orphan candidates, authoritative waiting archives, or closed archives.

Sandbox override: add `-destroy-accounts` to skip the archive step entirely
and force-purge the directory entries. This is an explicit acknowledgment
that every account on the cell dies with it — no restore is possible.

While the archives sit in R2 you can verify state at any time:

```sh
witself account status --account <name>          # says "archived — awaiting placement"
curl https://self.witwave.ai/v1/directory/<account-id>
```

## Cell operator Secrets (SOPS)

Cell operator Secrets are stored as whole-document SOPS binary ciphertext
under `.gitops/secrets/<cell>/<namespace>/<name>.sops`. The public repository
exposes those paths and SOPS envelope metadata, including the age public
recipient; Kubernetes data key names and vendor details inside the manifest
remain encrypted. Never commit plaintext manifests or use `stringData`.
Argo CD does not decrypt this directory. See the
[layout and artifact rules](../.gitops/secrets/README.md).

Keep the private age identity only in the 1Password item
`witself-cell-secrets-age`, never in CI or a cell. Install Bash, Ruby, SOPS,
age, kubectl and the 1Password CLI on the operator workstation.
`scripts/cell-secrets.sh` uses an explicitly set `SOPS_AGE_KEY_FILE`, or reads
`op://Private/witself-cell-secrets-age/credential` into an ephemeral mode-0600
identity file removed on exit. Never pass the identity as an argument.

For initial population, run `export` once for each inventory entry below;
the command reads only the explicitly selected `witself-<cell>` context
and encrypts the manifest in memory. Export requires the existing Secret
to be immutable and adds `metadata.annotations["witself.io/cell"]` to bind
the encrypted manifest to that cell. For example:

```sh
scripts/cell-secrets.sh export civo-sandbox-use1-serving monitoring/witself-monitoring-pagerduty-v1
make check-cell-secrets
```

Review and commit only ciphertext. For a rebuild, restore the named
kubeconfig context and run:

```sh
scripts/cell-secrets.sh decrypt-apply civo-sandbox-use1-serving --diff-names
scripts/cell-secrets.sh decrypt-apply civo-sandbox-use1-serving --dry-run
scripts/cell-secrets.sh decrypt-apply civo-sandbox-use1-serving
```

`decrypt-apply <cell>` restores all files for that cell, or accepts selected
`<namespace>/<name>` arguments. Both inspection
modes read cluster state; `--dry-run` uses client-side kubectl dry run.
Plaintext is piped to kubectl without a disk file. An existing immutable
Secret with identical data and type is a no-op; different data refuses before
apply and reports only the name and namespace.
Run restores during an operator maintenance window: the read before apply
does not fence concurrent cluster changes. Export retains only the manifest
contract and the cell annotation, removing existing server metadata, labels
and annotations.

Rotate by supplying a complete immutable Secret with a new `-vN` name to
`scripts/cell-secrets.sh encrypt <cell> - --rotate` through private stdin.
Include `metadata.annotations["witself.io/cell"]` equal to the selected
cell; the tool preserves the complete manifest bytes and checks this
annotation, namespace and name against the artifact path before apply.
The name must be unused throughout the cell, a predecessor must exist in
the same cell and namespace, and the version must increase. Existing
ciphertext is never overwritten. An unversioned predecessor can begin at
`-v1`. Prepare the values reference change in
the source overlay and run `make gitops-cell-values`; apply the new Secret
before rolling out the reference. Once all consumers use the new name,
delete the old cluster Secret and retire the old ciphertext file. If the
age identity may have been exposed, replace it and rotate every Secret
value. Git history keeps old ciphertext forever; re-encrypting old values
does not revoke access to those historical values.

The recovery inventory supplied for 2026-09-20 names these eight Secrets
in `civo-sandbox-use1-serving`:

- `monitoring/witself-monitoring-pagerduty-v1`
- `monitoring/witself-monitoring-deadman-v1`
- `witself/witself-agent-email-provider-event-v2`
- `witself/witself-agent-email-outbound-dispatch-v1`
- `witself/witself-agent-email-receive-cohort-v1`
- `witself/witself-agent-email-retry-canary-v1`
- `witself/witself-postgresql-backup-age`
- `witself/witself-postgresql-backup-r2`

`civo-sandbox-use1-backup` has none of these in that inventory. All eight
were populated on 2026-09-20 with `export` from the live serving cell, and
`decrypt-apply civo-sandbox-use1-serving --diff-names` reported every file
identical to the cluster at that time. The inventory above is the dated
names-only record; re-run the inspection before trusting it as current
cluster state. The private identity is read from the 1Password item
`witself-cell-secrets-age` by its field ID `credential` (the field's label
is "identity (AGE-SECRET-KEY, private)"); the item also carries the public
`recipient`, which must equal the pin in `.gitops/secrets/.sops.yaml`.

### Copy the agent-email cohort and canary Secrets to another cell

`scripts/copy-cell-secrets.sh` copies the receive-cohort and retry-canary
Secrets from one cell to another byte for byte, and proves a copy with a
match-only comparison. It accepts only
`witself/witself-agent-email-receive-cohort-vN` and
`witself/witself-agent-email-retry-canary-vN`. Every other operator Secret
of a new cell holds a new value and is never copied. It refuses
`civo-sandbox-use1-backup`, which runs no agent email.

```sh
scripts/copy-cell-secrets.sh copy civo-sandbox-use1-serving civo-prod-use1-serving \
  witself/witself-agent-email-receive-cohort-v1 witself/witself-agent-email-retry-canary-v1
scripts/copy-cell-secrets.sh compare civo-sandbox-use1-serving civo-prod-use1-serving \
  witself/witself-agent-email-receive-cohort-v1 witself/witself-agent-email-retry-canary-v1
```

The tool uses only the `witself-<cell>` kubectl contexts, from the
kubeconfig that kubectl itself would use (`KUBECONFIG`, else
`~/.kube/config`). Before it reads a Secret it refuses when both contexts
reach the same cluster (equal `kube-system` namespace UID), or when the
Argo CD Application `witself-server` reached through a context does not
carry that cell's `witself.io/cell` label. Secret data stays in the tool's
memory and reaches the target only through the standard input of
`kubectl create`. It is never printed, logged, written to a file, placed in
an argument, or reduced to a length or a digest, and kubectl's error output
is discarded unread.

Standard output is one line per Secret, `<namespace>/<name> match` or
`<namespace>/<name> mismatch`, and nothing else. Exit status 0 means every
line is `match`, 3 means at least one `mismatch`, and 1 means a refusal,
explained by one value-free line on standard error. `match` requires both
Secrets to be immutable, of the same type, with the same data keys and
identical bytes. An absent target is a `mismatch`.

`copy` never writes through the source context. It creates each absent
target Secret as an immutable copy that carries only its name, namespace,
type, data and the `witself.io/cell` annotation of the target, reads it back
and compares it. A target that already matches is left alone. If any target
exists with different content, `copy` writes nothing and reports
`mismatch`. `--replace` deletes and re-creates such a target, and is refused
while a Deployment, StatefulSet, DaemonSet, Job or CronJob in the target
namespace references the Secret: a referenced Secret changes only through a
new `-vN` name, as described above.

Run `compare` after the copy, before the change that enables receive on the
target cell, after any re-creation, and at a move's go/no-go. Then export
each copied Secret with `scripts/cell-secrets.sh export` as above, and
confirm the envelopes with `decrypt-apply` in `--diff-names` mode. Name the
copied Secrets so that no other envelope of the cell is decrypted; each must
report `identical`:

```sh
scripts/cell-secrets.sh decrypt-apply civo-prod-use1-serving \
  witself/witself-agent-email-receive-cohort-v1 \
  witself/witself-agent-email-retry-canary-v1 --diff-names
```

Both `export` and `decrypt-apply` read the private age identity.

## PostgreSQL image pin: how to re-pin

Read the running PostgreSQL container's image ID using the reviewed cell's
explicit kubeconfig/context:

```sh
kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" -n witself \
  get pod witself-postgresql-0 \
  -o jsonpath='{.spec.containers[?(@.name=="postgresql")].image}{"\n"}{.status.containerStatuses[?(@.name=="postgresql")].imageID}{"\n"}'
```

Copy the `sha256:…` suffix from that container's `imageID` into
`apps.civoPostgres.image.digest` in `.gitops/cells/<cell>/values.yaml`; omit any
runtime prefix or repository before `@`. Keep `image.registry` and
`image.repository` matched to the running image (currently
`registry-1.docker.io` and `bitnami/postgresql`). Render the apps chart with that
cell file and review the nested PostgreSQL image values before merging.
Update the reviewed digest expectation in `scripts/test-helm-rollout.sh` and
run that rendering gate with the new pin.
An empty digest returns to tag-based resolution; it is not a rollback pin.

A pin of the current image preserves content, but the changed image reference
updates the StatefulSet pod template and can roll PostgreSQL. Verify readiness
and the resulting image ID after sync. Re-pin the rollback-only
`civo-sandbox-use1-backup` first, verify it, and review the serving
`civo-sandbox-use1-serving` separately. Their current digests differ; copying one
cell's digest to the other is a separate image-alignment change, not merely
recording its current image.

## Enable cell egress isolation

`egressPolicy.enabled` ships `false` in both the apps and server charts. Leave
it disabled until the following preflight succeeds. This runbook describes a
later rollout; adding the chart capability does not authorize or perform that
rollout. The destination matrix and enforcement limits are in
[cell egress isolation](deployment-cells.md#cell-egress-isolation-shipped-disabled).

1. Release and deploy charts containing the policy **before** enabling it.
   Both checked-in live cells pin `apps.witselfServer.chartVersion: 0.0.289`.
   The apps chart refuses enabled egress with a child chart below `0.0.293`;
   this placeholder minimum must equal the release that actually ships the
   feature. Inspect that exact child-chart artifact and render both charts:
   server DNS + PostgreSQL, worker DNS + PostgreSQL + agent-email, PostgreSQL
   DNS only, and backup Job DNS + PostgreSQL + R2 when enabled. Keep generated
   cell values sourced from their overlays; this feature adds no catalog switch.
2. Verify Cilium on the reviewed Civo context. The provisioning code selects
   Cilium, not Flannel/kube-router. **Neither live enforcement settings nor
   DNS-proxy capability were inspected for this change.** Run these read-only
   checks with the reviewed cell's existing kubeconfig/context; repeat the
   in-agent commands for every Cilium pod listed:

   ```sh
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" -n kube-system \
     get pods -l k8s-app=cilium -o wide
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" -n kube-system \
     get configmap cilium-config \
     -o jsonpath='{.data.enable-policy}{"\n"}{.data.enable-l7-proxy}{"\n"}'
   # Set CILIUM_POD to one of the observed pod names, then repeat for each pod.
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" -n kube-system \
     exec "$CILIUM_POD" -c cilium-agent -- cilium-dbg version
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" -n kube-system \
     exec "$CILIUM_POD" -c cilium-agent -- cilium-dbg config --all
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" -n kube-system \
     exec "$CILIUM_POD" -c cilium-agent -- cilium-dbg status --verbose
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" -n kube-system \
     exec "$CILIUM_POD" -c cilium-agent -- cilium-dbg endpoint list
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" -n kube-system \
     get pods -l k8s-app=kube-dns --show-labels
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" \
     get networkpolicies.networking.k8s.io -A
   kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" \
     get ciliumnetworkpolicies.cilium.io,ciliumclusterwidenetworkpolicies.cilium.io -A
   ```

   On older Cilium releases whose in-agent binary is named `cilium`, use that
   binary in the `exec` commands. Check effective `PolicyEnforcement` against
   configured `enable-policy`: `default` or `always` can enforce; `never` cannot.
   Missing ConfigMap keys require checking the installed version's effective
   defaults, not assuming enforcement. Confirm endpoint egress enforcement
   after reconciliation. Inspect selected policies for additive broad grants,
   and check database labels/namespaces and actual service/NAT paths.
   The DNS peer **assumes CoreDNS pods labelled `k8s-app: kube-dns` in
   `kube-system`**; a different resolver or NodeLocal DNS path needs review.
   For the FQDN follow-up, verify `enable-l7-proxy=true`, healthy proxy status,
   and DNS redirects after a separately reviewed `rules.dns` test policy.
   Zero redirects without such a policy is not proof that DNS proxying is
   unavailable. See [Cilium config commands](https://docs.cilium.io/en/stable/cmdref/cilium-dbg_config/)
   and [Cilium status checks](https://docs.cilium.io/en/stable/operations/troubleshooting/).
   Configuration output and test renders do not prove traffic enforcement.
3. Prepare only the address groups used by each role: `agentEmailCIDRs` for
   workers and `r2CIDRs` for backup Jobs. Keep `controlPlaneCIDRs` and
   `stripeCIDRs` empty; they grant nothing to the current cell roles. Resolve
   each reviewed endpoint through the cell's resolver and record its complete
   A/AAAA set, TTL, destination owner, refresh owner, and change procedure.
   Prefer exact `/32` or `/128` hosts where stable; for anycast services,
   reviewed published provider ranges are acceptable within the schema bounds
   (IPv4 `/16`–`/32`, IPv6 `/32`–`/128`). Broader published prefixes are
   rejected; review the narrower ranges actually needed rather than importing
   an entire broader range. Record provider range refresh ownership too.
   Empty lists deny that group's external access.
   Shared Cloudflare or Stripe addresses cannot enforce hostname separation.
   If that residual access is unacceptable, hold enablement and complete the
   [Cilium FQDN follow-up](deployment-cells.md#follow-up-cilium-fqdn-policy) or a
   separately reviewed proxy design. FQDN address learning also does not bind
   TLS identities. Do not treat current DNS answers as permanent address pins.
4. Start with **`civo-sandbox-use1-backup`** for a **boot smoke test only**:
   its checked-in configuration has no agent-email outbound dispatch, no
   PostgreSQL backup Job, and no monitoring stack. It exercises DNS and
   PostgreSQL connectivity; it is not a canary for serving-cell external
   dependencies. Preserve its non-accepting, rollback-only role. In a reviewed
   configuration change, set top-level `egressPolicy.enabled: true` in apps
   inputs. The database namespace is automatic; standalone server installs
   set `egressPolicy.postgresNamespace`. Observe policy reconciliation, then
   test fresh DNS over UDP/TCP and application database connections.
5. Test denied connections from disposable pods with the same selectors as
   each protected workload: unrelated internet and in-cluster destinations,
   unapproved ports, server HTTPS, and PostgreSQL-primary HTTPS must fail.
   A server must not inherit the worker's agent-email grant or the backup
   Job's R2 grant. Check metrics scraping wherever monitoring is installed.
   Reusing an established connection does not prove policy enforcement.
6. Prepare **`civo-sandbox-use1-serving`** separately. Its enabled PostgreSQL
   backup Job requires the **#503 preinstalled structured backup image first**;
   the apps chart refuses egress enablement with the legacy APK-installing
   image. Render that prerequisite and the role-specific address inventory
   before proceeding. The backup-cell smoke test supplies no email or R2
   canary coverage; record that gap. Validate those paths in a separately
   reviewed representative canary setup, or keep serving enablement held
   until an operator accepts a bounded serving validation plan.
7. After accepting the smoke-test evidence and the serving validation plan,
   enable the serving cell through the reviewed GitOps inputs. Require fresh
   worker dispatch and backup-Job PostgreSQL/R2 connections, rejected unrelated
   destinations, real agent-email delivery/provider receipts, a completed
   encrypted R2 PostgreSQL backup and existing restore verification, API/worker
   readiness, and metrics. Watch
   `witself_postgres_backup_last_success_timestamp_seconds`, attempt results,
   failures, and exporter scrape health. Use the established receive, outbound,
   and provider-event canary workflows; the replacement serving cell retains
   a legacy receive audience, so follow the recovery-aware procedure. Verify
   address-refresh behavior and retain value-free evidence and the exact
   reviewed configuration for each cell.

For rollback, revert `egressPolicy.enabled` to `false` through the same reviewed
GitOps inputs and verify all affected Applications have reconciled. This removes
the added server/worker/backup restrictions and restores the prior PostgreSQL
egress shape; it deliberately restores the previous unrestricted-egress posture.
Do not disable the cluster's policy controller as a rollback technique. Keep
the address inventory maintained while enabled, and repeat the relevant probes
after endpoint, DNS, CNI, namespace, label, or policy changes.

## Verify a scheduled PostgreSQL backup with a disposable restore

Provision a new, empty, disposable database on a PostgreSQL 18 server, the
major the backup image dumps from, with the required extensions available. Use
a `psql` client at least that new: the dump carries `\restrict` lines that
older clients reject. Supply `RESTORE_DATABASE_URL` privately in the
environment, keep shell tracing disabled, and provide the AWS CLI's R2
credentials privately. The script passes the URL to `psql` as an argument, so
it is visible in the process list while the check runs; use a single-user
machine and a throwaway credential for the disposable target. The age identity
must be a regular file accessible only to its owner. Run:

```bash
scripts/verify-scheduled-backup-restore.sh \
  --object "$ENCRYPTED_BACKUP_S3_URI" --endpoint-url "$R2_ENDPOINT" \
  --age-identity-file "$AGE_IDENTITY_FILE"
```

For an already downloaded object, replace `--object` and `--endpoint-url` with
`--file PATH`. Add `--expect-schema-version N` when the expected migration
version is known. `PASS` proves an initially empty target accepted the restore
and passed schema-version, table, index and constraint checks with an exact row
total; it does not provide application-level validation or the pre-migration
manifest contract. Retain the value-free result as restore evidence, complete
the application checks in
[Scheduled PostgreSQL backups](backup-and-recovery.md#scheduled-postgresql-backups),
and dispose of the target separately. On failure, use `--keep-workdir` to retain
the private diagnostic directory for operator inspection. A failed run can
leave a partial restore in the target when the input stream ends early, so
dispose of the target after a failure too and never reuse it.

## Back up both reviewed Civo databases before a migration

Before running `scripts/roll-cell.sh` for a release that can advance the
database schema, run the encrypted logical backup and disposable restore drill
for **both** databases in the selected pair. The backup script accepts three
reviewed Civo cells. `civo-sandbox-use1-serving` is the
serving cell in NYC1. `civo-sandbox-use1-backup` is an isolated
rollback-only drill target registered `backup_validation_target=true` and
`accepting=false`, with no registered accounts; do not move or import accounts
into it until it has been deliberately upgraded and reclassified. This is not
the account-archive or
periodic R2 backup path.

Use an explicit owner-only kubeconfig/context for each cell, an existing
mode-0700 output directory outside the checkout, a separate age recipient and
identity, and a preloaded pgvector image matching the live PostgreSQL major.
Then follow the invocations for the selected pair in
[Civo PostgreSQL pre-migration backup](backup-and-recovery.md#civo-postgresql-pre-migration-backup).

Do not change either GitOps values file until there are two current manifests
with all of these properties, one for each cell in the selected pair (by
default, `civo-sandbox-use1-backup` and `civo-sandbox-use1-serving`).

```sh
jq -e --arg version "$RELEASE_VERSION" '
  .schema == "witself.civo-pre-migration-backup.v1" and
  .target_release == $version and
  .restore_verification.status == "verified" and
  .restore_verification.disposable_target_cleaned == true and
  .restore_verification.pgvector_extension_matches_source == true and
  .restore_verification.schema_version == .source.schema_version
' /protected/path/<backup-id>/<backup-id>.json
```

From inside each artifact directory, verify its ciphertext checksum with
`sha256sum -c <backup-id>.sha256` (or `shasum -a 256 -c` on a host without
`sha256sum`). Record the exact two backup IDs and SHA-256 values in the private
rollout record. The script never writes to the source database and never leaves
a plaintext dump file. It checks Docker capacity before dumping and restores
into a local tmpfs by default. `--restore-storage volume` puts the restored
plaintext database on Docker's disk until the named volume is removed. Use it
only on a machine with full-disk encryption. Removal does not securely erase
the data. An interrupted run can leave the restore container and, in volume
mode, the volume. Follow the
[Docker cleanup procedure](backup-and-recovery.md#clean-up-after-an-interrupted-restore-check)
if a run is interrupted or cleanup fails. A `pending` manifest or any nonzero exit blocks the rollout.
Do not run a live restore as part of this procedure.

`scripts/roll-cell.sh` enforces this gate before it delegates the release pin update
to the values generator.
Pass each verified artifact directory with `--backup-evidence` (one per
cell in the selected pair); the helper first runs `witself-admin backup-evidence verify
--release "$RELEASE_VERSION" --max-age 24h` on those directories and aborts with
the values file untouched on any nonzero exit, or when no verifier binary is executable.
`WITSELF_ADMIN_BIN` overrides the binary resolved from `PATH`. For volume-mode
evidence or any artifact above 4 GiB, use the `WITSELF_ADMIN_BIN` binary described in
[Scripted verification of retained pre-migration evidence](backup-and-recovery.md#scripted-verification-of-retained-pre-migration-evidence)
and verify the evidence before starting the rollout.
Proceed only on PASS and use the same binary for both waves. A schema-changing
release follows the founder-approved two-wave procedure below; the release chain
covers only the sandbox pair under its documented prerequisites. For a release
that cannot advance the database schema, attest that explicitly with
`--no-schema-change` instead; the two options are mutually exclusive, and
omitting both fails closed.

On the backup-evidence route, `--evidence-max-age DURATION` overrides the
24-hour default. All three roll scripts (`roll-cell.sh`, `roll-train.sh`, and
`release-chain.sh`) accept only positive whole hours or minutes (`<N>h` or
`<N>m`, decimal digits without leading zeros), at most `72h` or `4320m`.
The option cannot disable the bound and is invalid with `--no-schema-change`
or `--first-sync`; the chain and train forward an explicit override unchanged.

A cell that the catalog records as onboarded and never provisioned
(`unprovisioned: true` in `.gitops/cells/catalog.yaml`) has no database, so
neither backup evidence nor a schema attestation describes it. Write its first
pins with `--first-sync` instead, for example:

```sh
scripts/roll-cell.sh civo-prod-use1-serving "$RELEASE_VERSION" --first-sync --backup-image --postgres-image
```

`--first-sync` cannot be combined with `--no-schema-change`,
`--backup-evidence`, `--evidence-cells` or `--evidence-max-age` and never runs the
verifier. Before any registry request or values edit it requires, in order: the catalog marker
and a generated values file; a target release no lower than the cell's
`chartVersion` and `imageTag`; no kube context named `witself-<cell>` in the
active kube configuration; and an API host that this machine cannot resolve
(curl exit 6). A resolved name, a refused connection, any HTTP answer, a TLS
failure, a timeout or a failed context listing refuses. The marker is read from
the checkout, so run from a clean checkout of `main`. The two live checks only
corroborate the marker, because a resolver failure also reads as an
unresolvable name. The other checks are unchanged: `--postgres-image` still
requires the mirror to carry the digest the cell already pins. Commit the
result as its own pins commit. Remove the marker in its own change once the
cell's first-sync pins have merged and before its first `witself-infra`
preview; from then on the cell rolls like any other.

### Cell identity after a same-name re-endpoint

The serving cell created on 2026-09-19 is the Kubernetes cluster
`witself-civo-sandbox-use1-serving` (server `WITSELF_CELL_NAME=civo-sandbox-use1-serving`),
but it is registered in the fleet registry under the name of the cell it
replaced, `civo-sandbox-usw2-dev`, with that cell's `registration_id`. The
coordinator's same-instance rule allowed the endpoint change without
re-placing accounts, and the agent-email audience and dispatch key id
(`civo-sandbox-usw2-dev`, `civo-sandbox-usw2-dev-2026-08`) are projected by
the edge under that name. Decision (2026-09-20): keep the registry name until
a deliberate cell-rename lifecycle exists; renaming today would require
evacuating and restoring every account and re-issuing the agent-email
dispatch key. Operators must therefore read `civo-sandbox-usw2-dev` in
`witself-admin cells` output as the live serving cell, and
`civo-sandbox-use1-serving` in GitOps, kubectl contexts and Pulumi state.

Set the optional per-cell `registry_name: civo-sandbox-usw2-dev` on the
`civo-sandbox-use1-serving` entry in `~/.witself/infra.yaml`. This maps health
probes and existing fleet lookups/teardown to the retained registry identity;
health output keeps the inventory name and includes `registry_name` in JSON or
`(registry civo-sandbox-usw2-dev)` in text. The field must be a valid fleet cell
name and cannot collide with another inventory key or cell's `registry_name`;
it cannot be set in `defaults`. It does not rename the Pulumi stack or change
new-cell registration and its post-registration readiness/restore steps.

### Restore transport: `kubectl exec -i` can hang after `pg_restore` exits

During the 2026-09-19 restore, `kubectl exec -i` into the PostgreSQL pod with
the dump on stdin did not return after `pg_restore` finished; the restore had
completed and the verification query proved it. Prefer a Kubernetes Job that
reads the dump from a volume or object storage, or run `pg_restore` with a
`timeout` and verify with the documented row check rather than waiting on the
exec session.

### After restoring a cell from backup: entitlement re-delivery

A PostgreSQL restore can put the cell's plan revision behind the control
plane's last acknowledgement and the global email authorities. With plan
lifecycle enabled, the scheduled control-plane tick detects that fence
mismatch and uses conditional fit-and-apply to re-deliver its resolved plan.
It can retry the existing desired revision; a restore does not necessarily
mint a new revision.

The Worker validates plan keys and bounds against the generated Go catalog
contract. After verifying that the cell revision is older, the Worker can ask
both email authorities to prepare an exact completed revision again, checking
current allocation usage and fencing allocation changes
before the cell write. After the cell accepts the snapshot, the Worker
completes both authorities. An interrupted preparation is recovered against
the verified current cell snapshot and retried. Completed authority fences
are never rolled back to the backup's older revision; conflicting hashes,
newer authority work, and usage that does not fit remain blocked.

After the restored cell is reachable, observe at least one fresh, complete
lifecycle scan. Require
`witself_entitlement_delivery_last_cycle_accounts{outcome="failed"} == 0`
and scheduled tick logs with `failed=0` and `succeeded=true`. A stale metric
sample or a successful page before the scan finishes is insufficient.

If delivery does not converge over subsequent ticks, retain the per-account
HTTP status and value-free error message and verify the account's cell route,
cell reachability, and lifecycle configuration. Inspect the account-filtered
`witself-admin email-alias audit` and `witself-admin email-domain audit`, plus
`witself-admin email-domain journal status`, for incomplete reconciliation or
unhealthy journals. A 400 target-validation error requires checking the
deployed Worker's plan contract. A fit refusal requires resolving the reported
capacity or entitlement mismatch; repeated 502 authority failures require
reviewing the exact branch, pending work, and journal health. Retry through
the normal lifecycle tick after correcting the cause. Escalate conflicting
revision/hash evidence or a newer authority fence to the control-plane owner;
do not clear Durable Object fences, edit snapshots, or use an unconditional
apply to bypass the refusal.

## Two-wave roll (automated)

Run `scripts/roll-train.sh` from a local operator checkout with access to both
cells. It rolls `civo-sandbox-use1-backup` first, verifies that wave, then rolls
the serving cell `civo-sandbox-use1-serving`. The operator's kube contexts must be
named `witself-<full-cell-directory-name>` (the serving context is
`witself-civo-sandbox-use1-serving`). This runs locally because verifying
Argo CD convergence requires those kube contexts; no GitHub Actions cell
kubeconfig or new secret is needed.

```text
scripts/roll-train.sh VERSION
  [--no-schema-change | --backup-evidence DIR [--backup-evidence DIR] [--evidence-max-age DURATION]]
  [--cells BACKUP,SERVING] [--serving-url URL] [--workdir DIR]
  [--ci-timeout SECONDS] [--argo-timeout SECONDS]
  [--poll-interval SECONDS] [--resume] [--dry-run]
scripts/roll-train.sh --help
```

Use a numeric `VERSION` such as `0.0.300`, without the release tag's `v` prefix.
Review the local plan first; dry-run performs local reads only, creates no
files, and makes no network requests:

```sh
scripts/roll-train.sh "$VERSION" --dry-run
```

For a release that cannot advance the database schema, supply the explicit
attestation. Set `SERVING_URL` to the serving cell's live HTTPS base URL:

```sh
scripts/roll-train.sh "$VERSION" --no-schema-change \
  --serving-url "$SERVING_URL"
```

For a schema-changing release, complete the two-database backup procedure
above, then pass both verified artifact directories. The `roll-cell.sh`
backup-evidence gate applies the 24-hour default (or `--evidence-max-age`
override) when each wave runs; evidence that ages out between waves blocks
the later wave:

```sh
scripts/roll-train.sh "$VERSION" \
  --backup-evidence "$BACKUP_CELL_EVIDENCE_DIR" \
  --backup-evidence "$SERVING_CELL_EVIDENCE_DIR" \
  --serving-url "$SERVING_URL"
```

The host needs Bash, Git, authenticated `gh`, `jq`, Mike Farah's `yq`,
`kubectl`, `curl`, and Node (`node`), plus a configured Git author for
signed-off commits.
The backup-evidence route also requires the verifier and age bound described
above and accepts only a reviewed cell pair in `BACKUP,SERVING` order, either
the default sandbox pair shown in the examples or
`civo-sandbox-use1-backup,civo-prod-use1-serving` for the production serving cell.
Each wave forwards the selected pair to `roll-cell.sh` as
`--evidence-cells`, so the verifier checks those two databases. Any other
`--cells` pair requires `--no-schema-change`.
The script checks `gh auth status`, namespace access to `argocd` in each context
with a 20-second request timeout, a published `v<VERSION>` release, and a
successful latest `release.yml` push run on that tag (a later manually
dispatched run on the tag does not hide it). GitHub can list that run
late, or as still running for a moment after it has completed: while no run
is listed or the latest push run has not completed, the train reads it again
every poll interval, at most six times (about a minute and a half at the
default), then stops. A run that completed with any other result stops it at
once. Before starting the train,
the serving `/v1/version` must be strictly lower than `VERSION` (with `--resume`
after wave 2 merged: lower or equal, see below). Its URL
defaults to the serving cell values' `apiHost`; pass `--serving-url` when the
live host differs, as it can for Civo values overridden by infrastructure.

Each wave starts a separate worktree from an exact fetched `origin/main` commit.
Before editing, both desired `chartVersion` and `imageTag` must be strictly
lower than the target. The cell's live Argo revision, deployment image tags,
pod image tags, and running container image tags must be valid numeric versions
no newer than the target. Already or partly pinned cells require manual
inspection; the train does not resume them automatically.
Verification covers the server deployment and, when enabled, the worker
deployment, and the version guard refuses a downgrade of either.
Digest-pinned cells can report bare config digests in container status; the train uses the validated `imageID` manifest reference to check the recorded release pin and convergence.
It then runs `roll-cell.sh`,
commits and pushes a branch, and creates a PR recording the wave and schema
attestation or evidence gate. It waits for all required PR checks to pass. If
a check fails, the train prints `ACTION REQUIRED` with the GitHub Actions run id
of that check and waits, until the PR checks deadline, for a re-run to pass. It
never re-runs jobs itself and never accepts a failed check. Only a check in
state `FAILURE` whose details link names a GitHub Actions job of the repository
waits. A cancelled, timed-out or otherwise failed check, and a skipped required
check, still stop the train at once. A job that fails later in the same run
prints another line. The line can appear before its run has completed, so wait
with `gh run watch RUN_ID` first. Genuine defects of a roll fail here, so judge
each failure: re-run one that the change did not cause with
`gh run rerun RUN_ID --failed` (the whole run, `gh run rerun RUN_ID`, after a
failed provider integration job), and stop the train with `Ctrl-C` when it is
real. Once every check passes, the train verifies the head OID and `main` base,
re-fetches the selected cell's values to reject concurrent changes, and repeats
the live version checks before squash-merging with `--match-head-commit`. Both
pin lines must change under
standard text-merge semantics, so a newer pin arriving after the final read
conflicts at merge. It then requires a successful `ci.yml` push run on that
exact merge commit. If that run was cancelled, the newest `ci.yml` push run
whose head contains the merge commit decides instead: a failed one stops the
train, and a cancelled one makes it wait for a newer run. A green one counts
only where `scripts/nearest-application-run.sh` finds the product's own checks
at the merge commit or at a commit that contains it: the run of a brochure,
document or app change is green without them, and the train then waits for a
newer run. `scripts/release-merge-pr.sh` holds a later commit's green run to
the same proof, and only when no run of the merge commit itself is left to
decide: its own run was cancelled, or it has none. The two differ in which
later run they ask. The train lets the newest run whose head contains the merge
commit decide, and waits when that one proves nothing; the merge step tries
every green run among the newest 15 and passes on the first that proves the
merge. If the merge commit's own run fails, the train prints `ACTION REQUIRED`
with the run id and waits, until the post-merge CI deadline, for a successful
attempt of the same run. It never re-runs jobs itself and never accepts a failed
run. Re-run a failure that the change did not cause with
`gh run rerun RUN_ID --failed`; after a failed provider integration job, re-run
the whole run with `gh run rerun RUN_ID`, because provider evidence is collected
per attempt. Each push run on `main` has its own `ci.yml` concurrency group, so
a re-run does not cancel another `main` run; only a pull request's newer run
replaces its older one.
Argo Application `witself-server` in namespace `argocd` must
report `Synced`, `Healthy`, and sync revision `VERSION`; the selected
server/worker pod list must be nonempty, with Running, Ready, nonterminating
pods and ready running containers whose desired and reported images end in
`:<VERSION>`. Deployments must have observed their current generation and all
desired replicas updated, ready, and available; the live pod count must match
those replicas. Only after these checks does it remove that wave's worktree
and branch and proceed to the next wave.

The default cells are
`--cells civo-sandbox-use1-backup,civo-sandbox-use1-serving`, in that order.
`--workdir` defaults to `$(git rev-parse --git-common-dir)/../.roll-train`,
with a unique directory per run; the primary checkout need not be clean.
Timeouts default to 3,600 seconds for each PR and post-merge CI phase and
1,200 seconds for Argo convergence, polling every 15 seconds. In those three
waits, a `gh` or `kubectl` read that fails, for example on a network error or
a GitHub 5xx, prints a `read failed` line and is tried again after one poll
interval: at most five failed reads in a row, and never past the wait's
deadline. The `git fetch` of the post-merge wait does the same, and so do the
train's one-shot network reads, each within eight poll intervals of its own
(two minutes at the default): the repository name, release, release run and
`argocd` reads of the preconditions, every other `git fetch`, the cleanup's `git ls-remote`,
both pull request reads around the merge, both serving `/v1/version` reads
and the live version guard's Argo application, pod and deployment reads.
After the merge, a pull request that GitHub still shows as open is read again
as the release run is. Not retried: `gh auth status`. The health step runs
`witself-infra health` for a cell again after one poll interval while every
target it reports as not `ok` is `timeout` or `down`, which is how an unreachable
or slow control plane is reported. It does so at most five failed runs in a
row, within eight poll intervals. A `degraded` target, or any other failure,
stops the train at once. A persistent health failure reports
`witself-infra health failed for CELL (exit 1)`, or
`fleet health (CELL) timed out` if the eight-interval deadline passes first.
A failed read is never taken as an answer, and an interrupted read or any write
is never retried.
The train creates its run directory before its first network read, so a stop
in the preconditions names it too. Apart from the two CI waits and these
retries, any failed step stops the train and preserves the current
wave's worktree for inspection (a cleanup failure may leave it detached after
branch deletion). There is no automatic resume or rollback; inspect the PR,
GitOps pins, CI, and live state before continuing. If a train of the default
pair stopped after wave 1 merged, run it again with the same arguments plus
`--resume`. `--resume` refuses any other pair. Wave 1 is then verified, not
rolled: both backup-cell pins on `origin/main` must equal `VERSION`, and the
last commit that changed that cell's values must have raised
both pins from a lower release. The train waits for that commit's post-merge CI
and the cell's Argo convergence as a wave does, then rolls wave 2, unless wave 2
merged too. The stopped run's worktree and branch, and any open wave-2 pull
request it left, stay for the operator to remove. If wave 2 had also merged,
`--resume` verifies it instead of rolling it. This applies when both
serving-cell pins on `origin/main` equal `VERSION`. The serving `/v1/version`
may then already equal `VERSION` but must not be newer. The same roll-commit
checks apply to the serving cell. The train waits for that commit's post-merge
CI and the serving cell's Argo convergence, then checks the serving
`/v1/version` and fleet health as a full train does. Nothing is written: no
branch, pull request or cleanup. This also finishes a train that stopped in the
health step. The script never
force-pushes. After the serving wave, it prints and verifies the serving
`/v1/version`. If `witself-infra` is installed, it then runs
`witself-infra health --json -cell CELL` for each of the two train cells and
prints the records, so an inventory entry for another cell, such as one that
no `up` has registered yet, cannot stop the train. A train cell that the local
inventory lacks is reported, and the final summary names it as not checked.
A health failure that is not retried, or that persists, stops the train after
both waves have merged. If wave 2 was rolled in this run, its worktree is kept
for inspection; a stop during a resumed wave-2 verification has no worktree to
inspect. Once the cause is fixed, rerun the default pair with `--resume` to
verify both waves and the health step. For any other pair, including the
production pair, finish by hand: verify post-merge CI, Argo convergence, the
serving `/v1/version`, and `witself-infra health`.

To roll the production serving cell, select its pair explicitly; the default
stays the sandbox pair:

```sh
scripts/roll-train.sh "$VERSION" \
  --cells civo-sandbox-use1-backup,civo-prod-use1-serving \
  --backup-evidence "$BACKUP_CELL_EVIDENCE_DIR" \
  --backup-evidence "$PRODUCTION_CELL_EVIDENCE_DIR"
```

Read the plan with `--dry-run` first, and pass `--serving-url` when the live
host differs from the cell values. The same 24-hour evidence bound applies to
the selected pair's manifests, including the production serving cell's
manifest. Add `--evidence-max-age DURATION` only to choose another allowed bound.
The production cell must be provisioned, reachable through its kube context
and answering `/v1/version`, and
`witself-admin` must be 0.0.315 or newer.
For volume-mode evidence or any artifact above 4 GiB, use the `WITSELF_ADMIN_BIN` binary described in
[Scripted verification of retained pre-migration evidence](backup-and-recovery.md#scripted-verification-of-retained-pre-migration-evidence).

Wave 1 is still `civo-sandbox-use1-backup`. Wave 2 is `civo-prod-use1-serving`,
read through the kube context `witself-civo-prod-use1-serving`, and the serving
URL defaults to that cell's `apiHost`. The version guards compare each cell
with `VERSION`, never with the other cell. A serving cell that pins an older
release than the backup cell is rolled straight to `VERSION`. A train cannot
target the release that the backup cell already pins: wave 1 refuses it with
`must be strictly lower` before any pin is edited, and keeps its worktree and
branch for inspection. Raising a lagging cell to exactly that release is outside
the train. Roll only that cell with `scripts/roll-cell.sh CELL
"$VERSION"`, passing `--no-schema-change` or one evidence directory for each
cell of its pair, both targeting `VERSION`. With `--no-schema-change` the
attestation must hold for every release between that cell's pin and `VERSION`.
Then follow the per-cell steps of the manual rollout below and skip its
backup-cell steps. `roll-cell.sh` has no version guard outside `--first-sync`, so compare the cell's
pins with `VERSION` by hand first.

The manual rollout remains the fallback: use `scripts/roll-cell.sh` with the
same attestation or backup evidence, create and merge a reviewed PR for the
backup cell, verify post-merge CI and Argo/pod convergence, then repeat those
steps for the serving cell. Keep the backup gate and wave order when
recovering from a partially completed train.

Every live read binds to the Argo Application's `witself.io/cell` label: an
aliased or misconfigured kube context that returns another cell's Application
stops the train with an "unexpected cell identity" diagnostic instead of
certifying that cell's workloads.

Run the train's offline contract suite without a cluster or credentials (the
only network use is Go fetching modules into a cold module cache):

```sh
bash scripts/test-roll-train.sh
```

It substitutes `git`, `gh`, `kubectl`, `curl` and `roll-cell.sh` with fixtures
and then runs the six `scripts/test-roll-train-*.sh` suites. It needs `git`,
`jq`, Mike Farah's `yq`, `go`, `node` and `shasum` on `PATH`. Both `make check-infra`
and the CI `helm` job run it.

## Ship a fix and close signups without an AI agent

Status: DRAFT; not rehearsed.

These commands need no AI agent. Every `scripts/release-*.sh` script is a
dry run by default: it checks its inputs, prints its plan and contacts
nothing. Add `--execute` to act. Each script ends with one line,
`<script>: PASS ...` or `<script>: FAIL ...`, and exits nonzero on failure.
Read that line, not a wrapper's exit code.

This path covers only the default sandbox pair shown in the rollout examples,
`civo-sandbox-use1-backup` and `civo-sandbox-use1-serving`. `release-chain.sh`
stops at preflight while `civo-prod-use1-serving` is registered with the
control plane. Roll that cell as "Two-wave roll (automated)" describes for the
production pair.
This section is for releases without a schema change. A release that adds
migrations needs the backups of [Back up both reviewed Civo databases before a migration](runbooks.md#back-up-both-reviewed-civo-databases-before-a-migration).
It also needs a window and database settings that the founder approves for
that release and that no script applies. Do not run it from this section;
the founder runs that release with the [two-wave roll](runbooks.md#two-wave-roll-automated).
Control-plane rollback is not covered here.

### What the machine needs

- `bash`, `git`, `gh` (authenticated: `gh auth status`), `jq`, Mike Farah's
  `yq`, `kubectl`, `curl`, `shasum`, `node`, `npm`, `witself`,
  `witself-admin` and Homebrew.
- A Git identity that may push tags and branches to `witwave-ai/witself`.
  `release-tag.sh` creates an annotated tag, and `roll-train.sh` commits
  with `Signed-off-by`.
- Kube contexts `witself-civo-sandbox-use1-backup` and
  `witself-civo-sandbox-use1-serving` (see "Two-wave roll (automated)").
- A terminal that stays open, on a machine that does not sleep. On macOS,
  start the chain under `caffeinate -i`.
- Time. A train usually takes 1.5 to 2.5 hours and a restore drill about
  20 minutes. CI, the release run and the deploy add to that. With every
  wait at its bound, the chain can run for more than 14 hours.

### Prepare the inputs

Keep every token file mode 0600, in a directory only you can open, outside
every Git checkout:

```sh
umask 077
SECRETS_DIR=$(mktemp -d)
```

1. Edge token. Witself must be up. Set `EDGE_TOKEN_SECRET` to the vault
   secret id of the control-plane edge token, from the founder's record,
   and add your usual agent connection flags:

   ```sh
   witself secret reveal "$EDGE_TOKEN_SECRET" token --json | jq -j .value > "$SECRETS_DIR/edge.token"
   EDGE_TOKEN_FILE="$SECRETS_DIR/edge.token"
   ```

   If Witself is down, use the founder's escrow copy. Without one, this
   path stops here.
2. Fleet and admin tokens. Use the managed token files that `witself-admin`
   already reads (see "Connection, credentials, and output" in
   `docs/witself-admin.md`). Set `FLEET_TOKEN_FILE` and `ADMIN_TOKEN_FILE`
   to their absolute paths.
3. Cloudflare API token for the production account. Either write it to a
   0600 file and set `CLOUDFLARE_TOKEN_FILE`, or keep it in
   `CLOUDFLARE_API_TOKEN` and leave out `--cloudflare-token-file`. When both
   exist, the file wins. Either way the scripts read the token once and
   hide it from every child except `npm run deploy`.
4. Deploy identifiers. Write `DEPLOY_ENV_FILE` (0600) with exactly four
   `NAME=VALUE` lines, for `CLOUDFLARE_ACCOUNT_ID`, `EMAIL_DIRECTORY_KV_ID`,
   `AGENT_EMAIL_ROUTE_SIGNING_KEY_ID` and
   `CP_AGENT_EMAIL_MANAGED_DELIVERY_ACCOUNT_ALLOWLIST`. The values come from
   the founder's record. No repository command prints them. Without that
   record, this path stops here.
5. Serving URL:

   ```sh
   SERVING_URL=$(witself-admin cells show civo-sandbox-use1-serving --token-file "$FLEET_TOKEN_FILE" --json | jq -r .cell.endpoint)
   ```

6. `DRILL_ACCOUNT_ID`: the account whose nightly backup the drill restores,
   from the founder's record.

When you finish, run `rm -rf "$SECRETS_DIR"`.

### Ship a fix

Start with the fix pushed to a branch and an open PR, after
`scripts/run-gate.sh --log /tmp/check.log check` passed. Set `PR` to the PR
number and `VERSION` to the next release without the `v`. It must be higher
than every existing tag; the chain's dry run prints the highest one.

From the fix branch's checkout, merge, then move to an up-to-date `main`:

```sh
scripts/release-merge-pr.sh "$PR" --expect-head "$(git rev-parse HEAD)" --execute
git switch main && git pull --ff-only
```

The merge happens only at a settled green: every check passed, the PR head
is the commit you have, and the post-merge CI run succeeds.

Read the chain's plan:

```sh
scripts/release-chain.sh "$VERSION" --order cp-first --serving-url "$SERVING_URL" \
  --edge-token-file "$EDGE_TOKEN_FILE" --cloudflare-token-file "$CLOUDFLARE_TOKEN_FILE" \
  --deploy-env-file "$DEPLOY_ENV_FILE" \
  --attest-canonical-email-active --attest-signup-open-active \
  --fleet-token-file "$FLEET_TOKEN_FILE" --drill-account-id "$DRILL_ACCOUNT_ID"
```

Then run the same command with `--execute` added at the end (on macOS,
prefixed with `caffeinate -i`). This changes production. When it ends with
`release-chain: PASS`, upgrade the local tools:

```sh
brew upgrade witself witself-admin witself-infra
```

The chain does not deploy the public plans page, a separate Worker. As soon
as the chain prints `release-chain: STAGE cp PASS`, or, when you recover by
hand, `scripts/release-deploy-control-plane.sh` prints its
`release-deploy-control-plane: PASS control plane at` line, deploy it in a
second terminal from a clean worktree at the same tag. If it fails, the
cells still roll; redeploy the plans page from the same tag. Rolling it
back to an earlier release is the founder's decision.

```sh
PLANS_WT=$(mktemp -d)/plans
git fetch origin --tags && git worktree add --detach "$PLANS_WT" "v$VERSION"
git -C "$PLANS_WT" describe --tags --exact-match   # must print v$VERSION
test -z "$(git -C "$PLANS_WT" status --porcelain)"
(cd "$PLANS_WT/infra/cloudflare/control-plane" && umask 022 && set -a && . "$DEPLOY_ENV_FILE" && set +a \
  && if [ -n "${CLOUDFLARE_TOKEN_FILE:-}" ]; then CLOUDFLARE_API_TOKEN=$(cat "$CLOUDFLARE_TOKEN_FILE"); fi \
  && export CLOUDFLARE_API_TOKEN && npm ci && npm run deploy:plans)
git worktree remove --force "$PLANS_WT"
```

The chain, in order:

1. checks that your checkout is `origin/main` and that the production cell
   is not registered;
2. checks the schema of the commit it will tag against the live serving
   cell, and stops before tagging if the schema advances;
3. waits for green CI on that commit, tags `v$VERSION` and waits for the
   release run;
4. deploys the control plane and rolls both cells with
   `scripts/roll-train.sh`, in the order you chose;
5. proves a restore drill: validated, and no rows left in the drill
   database.

It does not start the deploy or the drill in the 30 minutes before 23:30Z,
nor the train in the 150 minutes before 23:30Z, and none of them before
00:45Z. Only stage starts are guarded: a stage that is running continues.

Once weekly scheduled restore drills are switched on, the chain does not
know their window. On the drill weekday (default Wednesday, 16:00-20:00Z),
do not start the chain, or a train, from 13:30Z, and do not start a
control-plane deploy by hand from 15:30Z, until 21:32Z (92 minutes after
the window ends). Before any drill, including the chain's, confirm that
`witself_control_plane_account_backup_restore_drill_running` on the control
plane's `/metrics/probes` is 0. An absent gauge is not zero. If the founder
moved the window, shift these times with it.

- `--order`: use `cp-first` unless a PR in the release says to roll cells
  first. Releases that change a cell-to-control-plane protocol say which
  side goes first.
- The two `--attest-...` flags state the live production state: canonical
  realm email and open signup are both active. Leave a flag out only if that
  state has changed; the deploy then refuses while the matching secrets
  exist.
- If the chain stops at stage schema because the schema advances, do not
  pass `--backup-evidence`, whatever the chain's message says. Stop, and run
  the schema train with the founder as the sentence above describes.

If a stage fails, fix the cause. Then run the schema check, and the failed
stage's script and every later one by hand, in the chain's order (with
`cp-first`, the deploy comes before the train):

```sh
scripts/release-schema-check.sh "$VERSION" --serving-url "$SERVING_URL" --execute
scripts/release-tag.sh "$VERSION" --execute
scripts/release-deploy-control-plane.sh "$VERSION" --edge-token-file "$EDGE_TOKEN_FILE" \
  --cloudflare-token-file "$CLOUDFLARE_TOKEN_FILE" --deploy-env-file "$DEPLOY_ENV_FILE" \
  --attest-canonical-email-active --attest-signup-open-active --execute
# Then deploy the plans page from the same tag, as described above.
# Only when release-schema-check printed gate=--no-schema-change:
scripts/roll-train.sh "$VERSION" --no-schema-change --serving-url "$SERVING_URL"
scripts/release-drill-proof.sh --account-id "$DRILL_ACCOUNT_ID" \
  --fleet-token-file "$FLEET_TOKEN_FILE" --execute
```

If release-schema-check printed gate=--backup-evidence, stop: this is a schema release.

Without `--commit`, `release-tag.sh` reuses the commit of an existing
`v$VERSION`. If CI on that commit was cancelled, it prints the
`gh run rerun` command to run first. For a train that stopped after wave 1
merged, see `--resume` above. `release-deploy-control-plane.sh` may deploy
the live version again but refuses a lower one: control-plane rollback is
not covered here.

### Close signups

This is a live change.

```sh
witself-admin cells list --token-file "$ADMIN_TOKEN_FILE" --json | jq -r '.cells[] | select(.accepting == true) | .name'
witself-admin cells drain "$CELL" --token-file "$FLEET_TOKEN_FILE" --json | jq -e '.cell.accepting == false'
sleep 60; witself-admin cells list --token-file "$ADMIN_TOKEN_FILE" --json | jq -e '[.cells[] | select(.accepting == true)] | length == 0'
```

The first command prints every cell that accepts new accounts. Write the
names down. Run the second once for each name, with `CELL` set to it. It
exits 0 only when the control plane confirms the cell no longer accepts.
The third waits a minute, because signup placement reads a registry copy
that can lag, then exits 0 only when no cell accepts.

New signups are then refused at cell placement with HTTP 503. The message
is `no capacity: no accepting cells`, or a variant that names an invite's
pinned cell or region. The refusal comes after the signup's abuse checks
and its invite reservation, so a refused attempt still counts against the
daily signup quotas (per IP and global) for that UTC day, and an invite
attempt keeps its invite use reserved. A retry that reuses the attempt's
provision ID replays both instead of counting again; a new attempt counts
again. Existing accounts keep working. Moves and restores into a drained cell are
refused with HTTP 409.

To reopen, run `witself-admin cells undrain "$CELL" --token-file
"$FLEET_TOKEN_FILE" --json` for each name you wrote down.

A `witself-infra up` with `-control-plane` registers the cell again, as
accepting unless `-register-draining` is passed or the cell record sets
`register_draining`. Do not run one while signups must stay closed.

`cells list` shows `accepting` as false for an entry that has no such
field, while placement treats that entry as accepting. Entries written by
registration or by `drain` and `undrain` always carry the field.

Switching to invite-only signup instead (`CP_SIGNUP_OPEN=false`) is not a
quick lever: the deploy verifier pins the committed value, so it needs a
reviewed code change, a release and a control-plane deploy.

## K3s minor upgrade (Civo)

Keep the desired K3s version in each cell's `k8s_version` field in the
operator's `~/.witself/infra.yaml` (inventory `version: 1`), alongside
`civo_node_size`. It is a cell field, outside the nested Civo credential
context. A command-line `-k8s-version` overrides the record for that invocation;
`up` and `preview` do not save that override. An absent cell field can inherit
`defaults.k8s_version`. If the effective version is empty after merging flags,
the cell record, and defaults, no `KubernetesVersion` input is sent and Civo
chooses its default on creation. Once pinned, keep the field in the record for every
subsequent operation.

The reviewed baseline on 2026-09-04 is kubelet `v1.35.0+k3s1` on both cells.
Its Civo API pin is **`1.35.0-k3s1`**. The
[Pulumi Civo v2.4.8 `KubernetesClusterArgs.KubernetesVersion` field](https://github.com/pulumi/pulumi-civo/blob/v2.4.8/sdk/go/civo/kubernetesCluster.go)
is an optional string input. Civo's
[versions API](https://www.civo.com/api/kubernetes#list-available-versions)
distinguishes `version` (`1.20.0+k3s1`), `label` (`v1.20.0+k3s1`), and
`flat_version` (`1.20.0-k3s1`); its cluster examples use the flattened form for
`kubernetes_version`. The
[Civo CLI versions command](https://github.com/civo/cli/blob/master/cmd/kubernetes/kubernetes_list_version.go)
displays the label as `Name` and the version as `K8s version`, so its display
can contain `v` and `+` even though the pin uses the flattened API form.
Recheck `civo kubernetes versions --region REGION` and the existing cluster's
version in its actual recorded Civo region before choosing a target; the
legacy cell names do not determine Civo region codes.

Add only these fields to the existing records; this fragment is not a
replacement inventory:

```yaml
cells:
  civo-sandbox-use1-backup:
    k8s_version: "1.35.0-k3s1"
  civo-sandbox-use1-serving:
    k8s_version: "1.35.0-k3s1"
```

**First establish the no-op proof.** Use `witself-infra` built from the
reviewed checkout, with the existing inventory, credentials, backend, and
`state_dir`. After adding the current-version pins, run:

```sh
witself-infra preview -config "$HOME/.witself/infra.yaml" -cell civo-sandbox-use1-backup
witself-infra preview -config "$HOME/.witself/infra.yaml" -cell civo-sandbox-use1-serving
```

`preview` runs Pulumi Preview without applying cloud changes. Pinning to the
**currently running** version must preview as **no changes** for each existing
stack. Preserve that output in the private change record. A successful exit
alone is insufficient: any proposed update, create, delete, or replacement
blocks the no-op claim and must be investigated before `up`. Preview uses the
stack's recorded state, so compare it with live Civo and node versions;
suspected stale state must be reconciled separately. A differing pin is an
upgrade request and must follow the procedure below, even if the application
release stays the same. A lower version is not a supported upgrade.

Before an upgrade:

- Create fresh encrypted PostgreSQL backups and successful disposable restore
  evidence for both cells using
  [Civo PostgreSQL pre-migration backup](backup-and-recovery.md#civo-postgresql-pre-migration-backup).
  Use each cell's retained application release as the evidence target; this
  operation changes K3s, not the application/schema release. Verify the
  artifacts and checksums with `witself-admin backup-evidence verify`, using
  `--cell CELL --release VERSION --max-age 24h` for each artifact directory.
  For volume-mode evidence or any artifact above 4 GiB, use the `WITSELF_ADMIN_BIN` binary described in
  [Scripted verification of retained pre-migration evidence](backup-and-recovery.md#scripted-verification-of-retained-pre-migration-evidence).
  This runbook requires evidence from the current maintenance window and at
  most 24 hours old; recreate it if the window slips. Retain the exact backup
  IDs, checksums, age identity access, and a reviewed rebuild/restore plan.
- Require all nodes Ready, the Argo bootstrap and child Applications
  `Synced`/`Healthy`, and normal external health and alerts. Record the current
  `/v1/version` response for each cell and the serving endpoint. No database
  schema rollout or other application/infra rollout may be in flight; keep
  those release pins fixed throughout this upgrade.
- Review the target K3s release notes, removed Kubernetes APIs, and compatibility
  of Argo CD, CNI, CSI, ingress, and monitoring. Upgrade one minor at a time,
  using a version available in both cells' actual Civo regions. Schedule a
  maintenance window that permits a PostgreSQL or application interruption.
- Review node-pool capacity, pod placement, disruption budgets, and PVC
  attachment behavior. The current standalone PostgreSQL does not become
  highly available merely because a pool has two workers.

Upgrade **`civo-sandbox-use1-backup` first**, keeping it
`backup_validation_target=true`, `accepting=false`, and free of registered
accounts. Change only its `k8s_version` to the reviewed target, then run:

```sh
witself-infra preview -config "$HOME/.witself/infra.yaml" -cell civo-sandbox-use1-backup
# Only after reviewing the expected Kubernetes version update:
witself-infra up -config "$HOME/.witself/infra.yaml" -cell civo-sandbox-use1-backup
```

Require the preview to show the intended Kubernetes version update with no
unrelated change or cluster, pool, network, firewall, or storage replacement.
Civo owns the cluster upgrade and its worker-node rollout; this Pulumi program
sets a cluster version and does not implement a node-pool rolling controller.
The public API/CLI contract does not specify a one-node-at-a-time guarantee,
surge capacity, or automatic drain/PDB handling. Confirm the actual rolling
behavior for the selected release with Civo before the maintenance window,
and observe every pool through completion. Do not substitute node recycling:
[Civo documents that recycling deletes and recreates a node without draining it](https://www.civo.com/docs/kubernetes/advanced/managing-node-pools#recycling-nodes).
An API acknowledgement or `up` success is not proof that every kubelet and
workload has converged.

For the backup cell, then again for the serving cell, use its explicit
owner-only kubeconfig and context to verify:

```sh
kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" get nodes -o wide
kubectl --kubeconfig "$CELL_KUBECONFIG" --context "$CELL_CONTEXT" \
  -n argocd get applications.argoproj.io \
  -o custom-columns=NAME:.metadata.name,SYNC:.status.sync.status,HEALTH:.status.health.status
witself-infra cell-health -config "$HOME/.witself/infra.yaml" -cell "$CELL"
curl --fail --silent --show-error "https://${CELL_API_HOST}/v1/version"
```

Set `CELL`, `CELL_KUBECONFIG`, and `CELL_CONTEXT` for the cell under review and
take `CELL_API_HOST` from that stack's `apiHost` output. Every expected worker
must be Ready and report the target kubelet version; inspect all pools, not
just the first node. All Argo Applications must return to `Synced`/`Healthy`.
`/v1/version` must retain the recorded application release and commit. Its
`schema_version` is the API envelope version, not the database migration level;
confirm the database schema still matches the pre-upgrade backup evidence.
PostgreSQL, PVCs, and application pods must be healthy. `cell-health` includes
the provider's stored `kubernetesVersion` output; `health --json` is the
separate endpoint/probe summary. Neither replaces the live node-version check.
Verify alert silence after any maintenance suppression expires: no new or
unresolved actionable alerts, working scrapes, and a healthy external probe
and watchdog. The intentionally firing `WitselfWatchdog` is expected; missing
monitoring is not successful alert silence. Observe at least 30 minutes of
healthy service after convergence before advancing.

Only after all backup-cell checks pass, change the serving cell's
`k8s_version` to the same target and repeat preview, review, apply, and the
entire verification/observation period:

```sh
witself-infra preview -config "$HOME/.witself/infra.yaml" -cell civo-sandbox-use1-serving
# Only after reviewing the expected Kubernetes version update:
witself-infra up -config "$HOME/.witself/infra.yaml" -cell civo-sandbox-use1-serving
```

Also recheck the public serving `/v1/version` and external availability after
the serving cell converges. Preserve both preview/apply results and the
before/after node, Argo, application, and alert evidence.

**Rollback means rebuild from backup evidence. Civo does not downgrade K3s.**
The [Civo update API](https://www.civo.com/api/kubernetes#updating-a-cluster)
explicitly excludes downgrades; reverting `k8s_version` and running `up` is
not recovery. Stop before upgrading the next cell if any gate fails. Recover
through the separately reviewed procedure: coordinate a serving write freeze,
provision a new destination at a Civo-supported compatible version, restore
the verified encrypted database evidence with the matching application/schema,
validate it, and then coordinate routing/reclassification. Record the possible
loss of writes since the backup and retain the failed cluster until recovery
is accepted. The isolated backup cell is not an automatic serving failover.

## Change a Civo cell's node count

The `minimal` profile defaults to one node and `prod` to two. A per-cell
`civo_node_count` can raise that count to at most five; leaving the key out
keeps the profile default. A count above the default adds monthly spend.
See [Civo node count and core quota](../infra/pulumi/README.md#civo-node-count-and-core-quota-opt-in)
for the supported sizes and planned core arithmetic.

A decrease is enforced only by review, not by code: every machine that may
run `up -cell` for a scaled cell must carry the same recorded count, or an
`up` from a machine without it shrinks the pool, so run the backup-first
step before any decrease.

**Preconditions — stop if any fails:**

1. The owner approved the spend.
2. `witself-infra version` on every machine that runs `scripts/roll-train.sh`
   or the dashboard reports a release that knows `civo_node_count` and
   `civo_core_quota`. Upgrade the installed release before recording either
   key: older binaries reject the inventory, including the `health` command
   that runs for both cells at the end of a train. A dispatcher build from
   `main` alone is not sufficient.
3. Use a release whose [deletion-protection plan review](../infra/pulumi/cmd/witself-infra/deletion_plan.go)
   refuses `delete`, `replace`, `create-replacement`, `delete-replaced`,
   `read-replacement`, `discard-replaced` and `import-replacement` steps on
   `civo:index/kubernetesCluster:KubernetesCluster` and the Civo workload
   namespace `witself-namespace` in both `preview` and `up`. Keep deletion
   protection enabled (the default when neither the cell nor inventory
   defaults records the key). Replacing the Civo cluster or workload
   namespace would delete the in-cluster PostgreSQL volumes.
4. A read-only `preview` has shown, once, that a node-count change is an
   in-place `pools.nodeCount` update of `civo-cluster` in the pinned
   `pulumi-civo` v2.4.8 provider. Mocks cannot establish this.

**Steps:**

1. Check the planned inventory arithmetic and the account's quota page.
   `civo_core_quota` belongs only under `defaults:` and defaults to 16.
   The guard counts planned Civo cells with the same or no account pin;
   without `-cell`, it counts only the target. A total equal to the quota
   passes and leaves no room for a scratch or rehearsal cell. Civo still
   enforces its quota at apply time.
2. Before scaling down, back up first using
   [Back up both reviewed Civo databases before a migration](#back-up-both-reviewed-civo-databases-before-a-migration).
3. Record `civo_node_count` in the cell's inventory entry. It must be from
   the profile default to five; the inventory loader refuses zero.
4. Run `witself-infra preview -cell CELL`. The only change must be an
   **update** of `civo-cluster` whose diff is `pools.nodeCount`. Stop on a
   replace or on any other change, and remove the record line.
5. Run `witself-infra up -cell CELL`.
6. With the intended cell's kubeconfig and context selected, verify that
   `kubectl get nodes` shows the new count and every node is `Ready`.
7. To go back, remove the `civo_node_count` line (or pass
   `-civo-node-count 0` explicitly to both commands), then preview and
   continue to `up` only on an in-place `pools.nodeCount` update of
   `civo-cluster`; stop on a replace or any other change, as in step 4.
   With `-cell`, an explicit zero overrides the recorded count and returns
   the pool to its profile default. Follow the backup-first step before
   any decrease.

Every `up` and `preview` of an already scaled cell runs the quota guard.
A retired cell left in the inventory, or a newly recorded cell, can therefore
make even a routine `up` fail, including the `up` that sets
`deletion_protection: false` before a destroy. Remove retired cells with
`config remove-cell`; never record a quota above Civo's real quota to bypass
the refusal. If the remaining planned cells still exceed it, the account
needs a real quota increase from Civo or a smaller reviewed plan.

## Move and stage the `witmail.net` managed-email domain

This is the retained registrar and edge-foundation procedure, not an email
activation. The inter-account move completed on 2026-08-14; `witmail.net` is now
in the production Cloudflare account and carries the separately gated Founder
production service. Do not repeat the move steps against the live zone. They are
preserved to explain the fail-closed transfer and recovery boundary and must be
revalidated against Cloudflare's current rules before any future domain move.

`witmail.net` was originally registered with Cloudflare Registrar on 2026-08-03
in a source Cloudflare account so the name could be secured. Before the move,
the source-account zone was intentionally dormant: it contained restrictive
SPF/DKIM/DMARC anti-spoofing records but no MX records, Email Routing
configuration, Worker route, catch-all, or DNSSEC delegation. No delivery path
was added while the registration remained in the source account.

Cloudflare's
[Registrar inter-account move](https://developers.cloudflare.com/registrar/account-options/inter-account-transfer/)
is different from a transfer to another registrar. At the time of this
decision, Cloudflare requires the registration to be **more than 10 days old**
before an inter-account move. The strict threshold passes partway through
2026-08-13 for this registration, so use **2026-08-14** as the earliest
practical move date and let the dashboard's live eligibility result be
authoritative. A successful move applies a 30-day
registration transfer lock. Do not change registrant contact information while
waiting: a contact change can create a separate 60-day lock that also blocks an
inter-account move.

Before requesting the move:

1. Confirm the exact production Cloudflare account ID and record it in the
   private operator change record, not in this repository.
2. Add `witmail.net` to that target account as a DNS zone (the Cloudflare UI may
   call this a website), select its plan, add no web records, and wait until
   Cloudflare reports the target zone ready for the move.
3. Verify the registrant email. Keep DNSSEC off and release any source-zone
   lock as Cloudflare requires.
4. Export the source DNS zone and separately record the reviewed restrictive
   sender-auth records. Cloudflare moves WHOIS registration data but **no zone
   configuration or settings**.
5. Submit the move from the source account. An administrator of the target
   account must accept it within Cloudflare's five-day window; otherwise the
   request is canceled.

After acceptance, verify the registration, renewal responsibility, nameservers,
and target-zone ownership before writing DNS. Recreate the restrictive
SPF/DKIM/DMARC posture from the reviewed record, compare it with the source
export, and only then enable DNSSEC in the target account. Do not copy an MX
record, Email Routing rule, catch-all, Worker association, KV projection, or
secret from the source account; none should exist there, and all production
edge state must be created from reviewed infrastructure in the target account.

Before changing the configured primary managed domain, prove that
`agent-mail.witwave.ai` has no realm-alias request, assignment, or cell
projection. If a future cutover finds one, resolve and retire it under the old
primary-domain configuration first. The compatibility path deliberately keeps
only previously issued canonical local parts; it cannot converge a legacy
realm alias after `.net` becomes primary.

The completed production rollout used this fail-closed order; repeat it only
for an explicitly reviewed recovery or equivalent new-domain ceremony:

1. Deploy code and configuration that name `witmail.net` as the primary managed
   domain while all five gates below are absent or exactly `false`. If an
   account was suspended during this cutover, resume it first and then
   explicitly restart or run normal startup reconciliation; resume alone does
   not add the missing primary route. Verify that reconciliation preserves the
   existing address and mailbox IDs.
2. Prove the authority journal and registry are healthy, inventory current
   canonical local parts, and verify that no new alias can target the retired
   `agent-mail.witwave.ai` domain.
3. Build a bounded compatibility manifest containing only canonical local
   parts that were actually issued on `agent-mail.witwave.ai`. Never add a new
   legacy canonical identity or alias, and never attach a broad catch-all to
   the legacy domain.
4. Recreate the `witmail.net` Email Routing foundation only after the Worker,
   target-cell validation, role-address destinations, and rollback path have
   all passed review. Use the separately fenced production path: bootstrap
   `witself-agent-email-receive` dark, converge the exact account cohort and
   mailbox backfill, establish the operator role routes, and require the
   ordinary, storage, and large-payload production probes below to pass before
   broad routing. Keep the public apex catch-all disabled until its own
   reviewed activation step.
5. Treat canonical inventory, canonical delivery, alias activation, and alias
   delivery as separate later reviews. Personal remains receive-disabled even
   after the managed domain is live, and a plan-table address promise never
   enables delivery by itself.

The required dark gates are:

- `CP_REALM_EMAIL_ALIAS_ACTIVATION_ENABLED`
- `REALM_EMAIL_ALIAS_DELIVERY_ENABLED`
- `CP_REALM_EMAIL_CANONICAL_INVENTORY_ENABLED`
- `CP_REALM_EMAIL_CANONICAL_DELIVERY_ENABLED`
- `REALM_EMAIL_CANONICAL_DELIVERY_ENABLED`

Before any routing review, choose and verify operator-controlled destinations
for `postmaster@witmail.net` and `abuse@witmail.net`. That is a human governance
decision; do not silently route either role address to a personal mailbox.

### Bootstrap the production receive Worker once

The production service is `witself-agent-email-receive`; it is not the retired
`witself-agent-email-pilot` Worker. A Worker rename does not transfer secrets,
deployments, or routes. Before deploying a control plane whose release guard
expects the production name, bootstrap the new Worker dark from that same clean
tag. Use the existing email-route KV namespace ID and legacy physical title;
never create a second namespace.

Prepare a temporary mode-`0600` JSON secrets file outside Git containing
exactly `CONTROL_PLANE_EDGE_TOKEN` and the base64 PKCS#8
`RELAY_ED25519_PRIVATE_KEY`. With the cohort empty, both receive delivery gates
false, the exact `witmail.net` account/zone/KV environment, and an API token
that can read the complete Email Routing inventory in both managed zones, set
`CLOUDFLARE_LEGACY_EMAIL_ZONE_ID` to the distinct `witwave.ai` zone ID, set
`RELAY_ED25519_PUBLIC_KEY` to the reviewed canonical base64 raw public key and
set the operator `CONTROL_PLANE_EDGE_TOKEN` to the byte-identical token in the
secrets file. Then run:

```sh
cd infra/cloudflare/agent-email
npm run bootstrap:production-receive -- \
  --secrets-file /absolute/private/receive-bootstrap-secrets.json \
  --receipt /absolute/private/receive-bootstrap-receipt.json
```

The command refuses an existing production Worker, checks that every retired
Worker delivery trust anchor is absent, requires the `witmail.net` catch-all
and all routes targeting either Witself email Worker to be disabled, and holds
the global operations lease. The existing `witwave.ai` company-mail catch-all
and unrelated forwarding rules may remain active, but their complete state is
fingerprinted and neither may target a Witself email Worker. The command
freezes the exact tagged Worker sources and writes a durable pending receipt
before the provider mutation. The secrets file and receipt must both be
outside the repository. It uploads both secrets with the initial tagged
version and finalizes success only after the exact resulting deployment,
unchanged predecessor and two-zone route inventories, lease release, and
private-input cleanup are verified. A pending receipt means stop and
reconcile; it is not permission to retry elsewhere. Securely remove the
operator secrets file afterward. Keep the retired Worker deployed and
unrouted through the production soak period.

### Roll out production cell receive and the v0.0.245 retry canary

This procedure supersedes the earlier blanket instruction not to deploy schema
88 to a serving cell. Production receive itself requires chart and image
`v0.0.241` or newer; this production procedure uses matching `v0.0.245` or
newer so the selected retry canary can remain outside Git and the non-secret
ConfigMap. It promotes the cell-side scalable receive foundation; it does not
approve custom-domain provider delivery or turn on any control-plane, edge, MX,
catch-all, canonical-delivery, or alias-delivery gate. Those remain dark until
their own reviewed stage.

Starting with `v0.0.317`, serving startup treats the production cohort as a
fleet allowlist. Each pod uses one bounded read-only snapshot and emits:

```text
witself-server: agent-email production receive cohort configured=N resident=N departed=N unknown=N retry_canary=STATE closed=N
```

Absent accounts are skipped: `departed` means this cell finalized their
evacuation; otherwise they are `unknown`. From `v0.0.319` a listed account
whose row on this cell has status `closed` is skipped as well and counted as
`closed`; configured equals resident plus departed plus unknown plus closed.
The canary state is `none`, `ready`, `absent`, or `closed` (from `v0.0.319`:
the canary agent belongs to a `closed` cohort account). A resident account
must still be `active` or `suspended`; any other status except `closed`, for
example `pending`, stops startup. An existing canary must be live in a
resident cohort account or belong to a `closed` one; an absent canary is
reported instead of failing startup. A pod older than `v0.0.319` prints the
line without `closed=N` and stops at a `closed` cohort account.


Expected line per state from `v0.0.319` (one cohort account, the Founder); an older pod prints the same line without its last token:

| Cell and moment | Line |
|---|---|
| Source before any move | `configured=1 resident=1 departed=0 unknown=0 retry_canary=ready closed=0` |
| Destination pre-listing, account not arrived | `configured=1 resident=0 departed=0 unknown=1 retry_canary=absent closed=0` |
| Destination after arrival, on the next pod start | `configured=1 resident=1 departed=0 unknown=0 retry_canary=ready closed=0` |
| Source after the account left, on the next pod start | `configured=1 resident=0 departed=1 unknown=0 retry_canary=absent closed=0` |

After ANY change of a cohort or canary Secret, read this line on every server
pod and confirm `resident` equals the number of cohort accounts that live on
that cell and, from `v0.0.319`, that `closed` is `0`. An `unknown` count on a
cell that holds the account means a wrong
ID: roll the Secret back. From `v0.0.318` mail for the resident account that a
wrong cohort leaves out is deferred while the cohort is wrong, unless a route
check refuses the recipient; on an older release it bounces permanently. Byte
equality with the source covers a copy,
not a rotation that changes content.
A `closed` count above `0` means that a listed account was closed on this
cell. Its mail is rejected permanently, and the strict operations below fail
with `account_not_active`, until a new immutable cohort Secret leaves it out,
or receive is disabled when it is the only cohort account. If the canary state
is `closed`, change the canary in the same change: point it at an agent in a
resident cohort account through a new immutable canary Secret, or remove the
canary reference from the cell's values. A canary outside the cohort still
stops startup. An owner close changes no Secret, so also read this line after
every roll and before any strict operation or account move.

This line does not validate IDs. `unknown` is expected only on a destination
pre-listing an account before its first arrival; a mistyped ID looks identical.
An `absent` canary likewise does not prove its ID is right. Before enablement,
the operator must prove the cohort and canary Secret bytes equal the source
cell's, comparing in memory and printing only match/mismatch, never values or
digests. Repeat after any Secret re-creation. For a planned move, list the
account on the destination before arrival and leave it on the source. From
`v0.0.318` a cohort miss at ingest is deferred when the recipient's account is
resident in the cell with status `active` or `suspended` and no route check
refuses the recipient; every other cohort miss remains a permanent rejection.
After any cohort change also read the
[receive cohort deferral signals](observability-and-operations.md#receive-cohort-deferral-signals).

Explicit backfill, preflight, and canary-manifest operations remain strict:
every listed account must be resident, and the configured canary must be live
in the cohort. A cohort spanning cells fails these operations on every cell;
this move procedure is acceptable only while the cohort is one account.
Run the strict read-only canary-manifest operation on the destination
immediately after restore. Pods older than `v0.0.317` exit at startup when a
cohort lists a non-resident account, and pods older than `v0.0.319` exit when
it lists a `closed` account. Before rolling below the floor that applies,
install a resident-only cohort using a new immutable Secret name, or disable
receive.
When no cohort account is resident on the cell (the source after the Founder
left), a resident-only cohort would be empty and the parser rejects an empty
cohort, so disabling receive is the only option.

1. Create and verify the normal pre-migration backup. Deploy matching chart and
   image `v0.0.245` or newer with both `receivePilot.enabled` and
   `receiveProduction.enabled` false. Wait for every old writer to drain and
   verify the release's migrations plus API health before changing receive
   configuration.
2. Build one canonical, byte-sorted CSV of 1-100 exact account IDs in the fleet
   allowlist, with no whitespace or trailing newline. Store it outside Git and
   provision it as one immutable, versioned Kubernetes Secret data value in the
   server namespace. Set only `accountIDsExistingSecret.name` and `.key` in
   managed cell values; leave the literal `accountIDs` array and
   `retryCanaryAgentID` empty. Also leave
   `retryCanaryAgentIDExistingSecret.name` empty for this first rollout. Deploy
   the identical CSV to the
   separately guarded control-plane/edge cohort settings, but keep every
   delivery gate false. There is no wildcard. A missing Secret/key, duplicated,
   malformed, whitespace-padded, or unsorted CSV must stop the rollout.
   Before pre-listing a cross-cell account, converge `v0.0.317` or newer and
   prove cohort and canary Secret byte equality with the source cell. Never
   mutate the referenced Secret in place: create the next
   immutable Secret and update its versioned reference name, which rolls every
   API pod. Verify the new cohort before changing edge state.
3. Enable only `agentEmail.receiveProduction` in the cell. Its startup is
   read-only and O(cohort): each API pod reports fleet cohort residency and,
   after the second rollout below, retry-canary readiness, absence or closed
   state. It never scans or mutates all agents.
   Missing existing mailboxes therefore do not block readiness. From this point,
   every successful new-agent create in the cohort includes its mailbox in the
   same transaction.
4. Run exactly one isolated backfill Job from the released cell image. Never
   exec the command in an API pod:

   ```sh
   scripts/run-agent-email-cell-operation.sh \
     --cell CELL --kubeconfig KUBECONFIG --context CONTEXT \
     --operation backfill \
     --artifact-output /absolute/private/backfill-exception.json
   ```

   The fixed Job name prevents concurrent runs. The script snapshots only the
   non-secret ConfigMap, inherits the exact database/cohort and optional
   retry-canary Secret references without reading their values, and exports
   from a memory-backed volume without putting identities or Secret references
   in its output. A retry-canary Secret is accepted only from a `v0.0.245` or
   newer source image. Record only its
   value-free JSON counts. The exception path must be new,
   canonical, absolute, and outside Git. It is created mode `0600` only if one
   agent needs a private operator override; review it locally and use a new
   path on the rerun. The command pages at 100 agents, is idempotent,
   and is safe to rerun after interruption. Never add it to API startup or run
   one copy per replica. A successful result must report
   `missing_mailbox_count_after: 0`. Suspended accounts are verified read-only;
   resume and rerun explicitly if repair is required.

   A killed operator process can leave the fixed concurrency lock behind. Do
   not delete it merely because a later invocation reports a collision. Inspect
   only the exact operation Job and its exact job-name pod set first:

   ```sh
   KUBE=(kubectl --request-timeout=30s --kubeconfig KUBECONFIG \
     --context CONTEXT -n witself)
   "${KUBE[@]}" get job witself-agent-email-operation \
     --ignore-not-found=true \
     -o 'jsonpath={.metadata.name}{"\t"}{.status.active}{"\t"}{.status.succeeded}{"\t"}{.status.failed}{"\n"}'
   "${KUBE[@]}" get pods \
     -l 'batch.kubernetes.io/job-name=witself-agent-email-operation' \
     -o 'jsonpath={range .items[*]}{.metadata.name}{"\t"}{.status.phase}{"\n"}{end}'
   ```

   A failed read is unknown and therefore active. Treat a Job active count as
   active, and treat every pod phase other than the terminal `Succeeded` and
   `Failed` phases as active, including `Unknown`. Stop and resolve operator
   ownership before touching the fixed resources if any result is active or
   ambiguous. Once no operator owns the run and every observed exact pod is
   terminal, foreground-delete the exact Job and then separately prove that its
   exact pod set is empty. Only after that proof may the override Secret and
   fixed lock be removed:

   ```sh
   if ! "${KUBE[@]}" delete job witself-agent-email-operation \
     --ignore-not-found=true --cascade=foreground --wait=true --timeout=30s; then
     echo 'could not foreground-delete the exact operation Job; leave the lock in place' >&2
     exit 1
   fi

   REMAINING_PODS="$("${KUBE[@]}" get pods \
     -l 'batch.kubernetes.io/job-name=witself-agent-email-operation' \
     -o name)" || {
       echo 'could not prove the exact operation pods absent; leave the lock in place' >&2
       exit 1
     }
   [ -z "$REMAINING_PODS" ] || {
     echo 'exact operation pods remain; leave the lock and override Secret in place' >&2
     exit 1
   }

   if ! "${KUBE[@]}" delete secret witself-agent-email-operation-overrides \
     --ignore-not-found=true --wait=true --timeout=30s; then
     echo 'could not delete the exact override Secret; leave the lock in place' >&2
     exit 1
   fi
   "${KUBE[@]}" delete configmap witself-agent-email-operation-lock \
     --ignore-not-found=true --wait=true --timeout=30s
   ```

   If foreground deletion times out or the pod absence read fails, stop and
   deliberately leave the lock and override Secret stale. Never delete by a
   broad application label. A lost private artifact is recovered by rerunning
   the idempotent operation with a new absent local output path.
5. Verify a receive-disabled Personal account in the cohort still reaches the
   deterministic accept-and-discard path with no message or delivery row, while
   an entitled test account persists one signed synthetic delivery. Keep this
   inside the cell/relay test boundary; provider routing is still dark. Verify a
   plan flip takes effect without reinstalling the client.
6. Generate a new mode-0600 canary manifest with the cell-native command in the
   next section. It must be derived after zero-missing verification. Choose one
   eligible agent from that private artifact. Store exactly its canonical
   `agent_*` ID, with no leading or trailing whitespace and no trailing newline,
   in a distinct immutable, versioned Kubernetes Secret. Do not reuse the
   cohort Secret. Keep the literal `retryCanaryAgentID` empty and set only
   `retryCanaryAgentIDExistingSecret.name` and `.key` in a separate config-only
   rollout. Changing either field changes both server rollout checksums. Wait
   for every replacement API pod to become Ready; startup must verify that the
   selected agent is live and belongs to the configured cohort. Re-run the
   exporter to a new absent path and verify privately that the selected agent
   is included. That second manifest must pass `routes:primary -- status`
   before a disabled-rule plan is created.

### Prove the Personal-to-Professional receive boundary inside one cell

Run this before enabling a provider rule. It proves the signed cell-ingest
boundary only; it does not send through Cloudflare, change DNS or routing,
create an account, install a client, or mutate a plan. Use an existing,
dedicated Personal account already in the exact cell cohort with one live
canonical `@witmail.net` mailbox. Do not use a customer mailbox or an account
with an existing plan override.

Prepare a mode-`0700` directory outside every Git worktree. In it, create:

- a mode-`0600` target JSON with exactly the schema printed by
  `scripts/run-agent-email-cell-smoke.sh --help`;
- an absent path for the state JSON;
- the existing installed client's full `witself_agt_*` token in a mode-`0600`
  file; use the same file and bytes in both signed phases;
- the reviewed base64 PKCS8 Ed25519 relay private key in a mode-`0600` file,
  obtained from approved escrow rather than a pod or provider log;
- the mode-`0600` kubeconfig for the destination cell.

The target is private because it contains account, realm, agent, and canonical
address identities. The state is private crash-recovery evidence and remains
the same path for every phase. The harness obtains the matching public key and
audience from the fenced cell ConfigMap, proves the private key has exactly one
matching key ID, and does not read that key until the cell, cohort, target,
effective policy, and zero-row preconditions pass.
It likewise delays reading the agent token until those preconditions pass,
proves its hash is one live full credential for the exact target, and stores
only that digest in the private state. The plaintext token is never placed in
an argument, environment variable, SQL statement, or operator output.

First prove authoritative Personal policy. The entitlement-version marker must
be `1`, `agent_email_receive` must be absent, and there must be no existing
message, delivery, or receive-event row for the fresh probe:

```sh
SMOKE_STATE=/absolute/private/receive-smoke-state.json
SMOKE_TARGET=/absolute/private/receive-smoke-target.json
RELAY_KEY_FILE=/absolute/private/relay-ed25519-private-key
RELAY_KEY_ID=reviewed-key-id
AGENT_TOKEN_FILE=/absolute/private/installed-agent-token

scripts/run-agent-email-cell-smoke.sh \
  --cell CELL --kubeconfig KUBECONFIG --context CONTEXT \
  --phase disabled --target-file "$SMOKE_TARGET" \
  --state-file "$SMOKE_STATE" \
  --agent-token-file "$AGENT_TOKEN_FILE" \
  --relay-key-id "$RELAY_KEY_ID" \
  --relay-private-key-file "$RELAY_KEY_FILE"
```

Success is one value-free JSON document with HTTP 200,
`verdict:"feature_disabled"`, and zero messages, deliveries, and audit events
before and after, including zero change in the target owner's total receive
event count. Before ingest, the same loopback service must return the exact
HTTP 403, non-retryable `feature_not_enabled` owner response to that agent token.
The script signs operator-side, reaches only a loopback
`kubectl port-forward` to the fenced API Service, and issues at most one POST.
It shares the fixed cell-operation lock with backfill/canary Jobs. A timeout or
lost response is `indeterminate`; never rerun the signed phase. Keep the state
and use `--phase cleanup` to reconcile zero or one row.

This is a temporary audited classification exception, not a billing change.
First prove that the billing and effective plans are Personal, application is
settled, and no plan override exists:

```sh
CONTROL_PLANE_URL="${CONTROL_PLANE_URL:-https://self.witwave.ai}"
PLATFORM_ADMIN_TOKEN_FILE=/absolute/private/platform-admin-token
ACCOUNT_ID=acc_reviewed

witself-admin account plan-override get \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --account "$ACCOUNT_ID" --json |
  jq -e '.billing_plan=="free" and .plan=="free" and
    .plan_override==null and .apply_pending==false and
    .desired_revision==.applied_revision'
```

Stop if this read fails or reports a pre-existing override. Set Professional
with a reviewed reason, then poll `plan-override get --json` until
`plan=="standard"`, `email_receive.enabled==true`, `apply_pending==false`, and
the desired/applied revisions match. A `set` response may intentionally return
nonzero while cell application is pending; accept only a parseable policy
document and verify convergence independently:

```sh
witself-admin account plan-override set \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --account "$ACCOUNT_ID" --plan standard \
  --reason "production receive plan-flip smoke" --json

witself-admin account plan-override get \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --account "$ACCOUNT_ID" --json |
  jq -e '.billing_plan=="free" and .plan=="standard" and
    .plan_override.plan=="standard" and .email_receive.enabled==true and
    .apply_pending==false and .desired_revision==.applied_revision'
```

Run the entitled phase with the byte-identical target, state, agent token, key
ID, key, kubeconfig, context, and cell. The harness requires a strictly newer
applied snapshot while the Deployment UID, generation, image, ConfigMap
checksum, API Service UID/resourceVersion, exact selector and port set, and
target remain unchanged. The Service selector must exactly match the fenced
Deployment selector before, immediately before, and immediately after the
request. The harness rejects a different token digest and requires the same
token to return its exact enabled canonical mailbox before ingest. Together,
those are the no-reinstall/no-redeploy proof:

```sh
scripts/run-agent-email-cell-smoke.sh \
  --cell CELL --kubeconfig KUBECONFIG --context CONTEXT \
  --phase entitled --target-file "$SMOKE_TARGET" \
  --state-file "$SMOKE_STATE" \
  --agent-token-file "$AGENT_TOKEN_FILE" \
  --relay-key-id "$RELAY_KEY_ID" \
  --relay-private-key-file "$RELAY_KEY_FILE"
```

Success is HTTP 200 with `verdict:"accepted"`, an exact `0 -> 1` message,
delivery, and probe-linked event transition, and exactly `+1` in the target
owner's total receive-event count. It also reports `cleanup_required:true`.
Run cleanup once; it uses no relay key and sends no request:

```sh
scripts/run-agent-email-cell-smoke.sh \
  --cell CELL --kubeconfig KUBECONFIG --context CONTEXT \
  --phase cleanup --target-file "$SMOKE_TARGET" \
  --state-file "$SMOKE_STATE"
```

Cleanup locks the account and every row matching any unique probe marker. It
requires each suspect to satisfy the complete synthetic predicate, recomputes
the hash from stored raw MIME, and uses the exact verified Professional
message ID when available. It then refuses any row that was read,
acknowledged, claimed, completed, failure-counted, duplicate-linked,
retry-canary-linked, ambiguous, or missing its one receive audit event. On a
safe row it deletes only the synthetic message; its delivery cascades and the
attachment counter trigger reconciles. The append-only account event and
shared rate-limiter state remain. If cleanup cannot prove safety, retain the
state and investigate; never hand-delete by digest, address, or broad label.

Finally clear only the override created above and poll until Personal is
settled again. Do this on success and on every failure after `set`:

```sh
witself-admin account plan-override clear \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --account "$ACCOUNT_ID" \
  --reason "restore Personal after production receive smoke" --json

witself-admin account plan-override get \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --account "$ACCOUNT_ID" --json |
  jq -e '.billing_plan=="free" and .plan=="free" and
    .plan_override==null and .email_receive.enabled==false and
    .apply_pending==false and .desired_revision==.applied_revision'
```

Do not delete the private state until synthetic cleanup and Personal restore
are both verified. Record only the three value-free harness result documents
and the control-plane audit reason; never attach the target, state, key, or raw
SQL/HTTP artifacts to a ticket.

Before provider activation, rollback is config-only: disable any canary
schedule, settle an unused arm or let its 15-minute TTL expire, clear
`retryCanaryAgentIDExistingSecret.name`, and wait for every API pod to converge.
To deploy code older than `v0.0.245`, that Secret reference must be empty; the
app-of-apps omits the unknown field from older strict child schemas. To deploy
code older than `v0.0.241`, also set production receive false and drain all
newer pods. Leave the idempotently created mailboxes and permanent address
reservations intact; do not delete mailbox rows to undo a cohort selection.
Once any edge rule is prepared or activated, also follow the separately fenced
primary-route disable and removal sequence below.

### Stage the primary-domain canary and catch-all

Do not use `infra/cloudflare/agent-email`'s original `npm run routes` command
for `witmail.net`. That command owns only the retired legacy manifest and
unsigned `pilot:*` KV rows; the primary-domain Worker ignores those rows.
Do not hand-author address strings. After the released cell's explicit mailbox
backfill reports zero missing mailboxes, run the cell-native read-only exporter
once with that cell's exact production receive environment:

```sh
scripts/run-agent-email-cell-operation.sh \
  --cell CELL --kubeconfig KUBECONFIG --context CONTEXT \
  --operation canary-manifest \
  --artifact-output /absolute/private/primary-canary.json
```

The output path must be new and outside the repository. The command derives
5-10 sorted entries from actual `witmail.net` primary mailbox rows with active
entitlement and enabled account/realm/agent receive state, and creates the exact
edge manifest using exclusive mode `0600`. A configured retry canary is included
for both literal/private and managed Secret-backed modes. The operation Job
copies and fences the optional Secret reference without reading or printing its
value. On the first managed export the reference is empty; after choosing one
eligible agent and completing the `v0.0.245` config-only Secret rollout above,
create a second export and require that it includes the selection. The command
prints no identities or addresses. Move each private artifact to
operator-controlled storage without relaxing its mode.

Before creating any Worker-targeted rule, enable the zone-wide Email Routing
subaddressing foundation through its dedicated fenced helper. Run these
commands from `infra/cloudflare/agent-email` with the exact production
Cloudflare account and `witmail.net` zone environment:

```sh
npm run routing:foundation -- status
npm run routing:foundation -- enable \
  --output /absolute/private/routing-foundation-enable-plan.json
# Review the mode-0600 plan's target ids, current and desired settings,
# complete provider fingerprints, expiration, and printed SHA-256.
npm run routing:foundation -- apply \
  --plan /absolute/private/routing-foundation-enable-plan.json \
  --plan-sha256 REVIEWED_SHA256 \
  --receipt-output /absolute/private/routing-foundation-enable-receipt.json
npm run routing:foundation -- status
```

The enable planner requires ready Email Routing with subaddressing currently
false, a disabled catch-all, both operator role forwards, and zero rules
targeting either email Worker. Apply reconstructs the exact 15-minute plan
under the global `email_routing_settings_apply` lease, PATCHes only the
normalized settings contract, and refuses changed zone, setting, catch-all,
role, or rule-inventory state. It reserves and fsyncs a new mode-`0600` pending
receipt before mutation and replaces it only after exact readback. An enable
provider mutation or postcondition failure attempts to restore the exact
disabled predecessor while the original lease remains renewable. If a pending
marker remains, retain it and reconcile live state before retrying. A lease
settlement, release, or receipt-commit failure is ambiguous: subaddressing may
have changed, but the disabled catch-all and absence of Witself Worker rules keep
delivery dark.

Emergency rollback of this foundation is a separately planned `disable` and
is accepted only while no enabled rule targets either Worker:

```sh
npm run routing:foundation -- disable \
  --output /absolute/private/routing-foundation-disable-plan.json
npm run routing:foundation -- apply \
  --plan /absolute/private/routing-foundation-disable-plan.json \
  --plan-sha256 REVIEWED_DISABLE_SHA256 \
  --receipt-output /absolute/private/routing-foundation-disable-receipt.json
npm run routing:foundation -- status
```

A failed or ambiguous disable never auto-enables subaddressing. Do not use a
raw Cloudflare API call or dashboard edit for this setting.

Before preparing rules, deploy the byte-identical sorted canary-account CSV in
`CP_AGENT_EMAIL_MANAGED_DELIVERY_ACCOUNT_ALLOWLIST` and
`AGENT_EMAIL_MANAGED_DELIVERY_ACCOUNT_ALLOWLIST`. Keep edge canonical delivery
false. Stage the two control-plane canonical gates only through their atomic,
fenced helper:

```sh
npm run gates:canonical -- status
npm run gates:canonical -- enable \
  --output /absolute/private/canonical-gates-enable-plan.json
# Review deployment/release, all-binding and secret-name fingerprints, the
# exact Founder cohort digest, expiration, and printed plan SHA-256.
npm run gates:canonical -- apply \
  --plan /absolute/private/canonical-gates-enable-plan.json \
  --plan-sha256 REVIEWED_SHA256 \
  --receipt-output /absolute/private/canonical-gates-enable-receipt.json
npm run gates:canonical -- status
```

The enable plan requires both names absent and a one-account Founder cohort.
Apply holds `control_plane_canonical_gates_apply`, rechecks the exact plan just
before one Cloudflare bulk-secret PATCH, preserves every unrelated binding and
secret, and proves both gates present on the active successor. An ambiguous
enable attempts to delete both gates atomically; an ambiguous disable never
re-enables them. A durable pending receipt means reconcile live status before
retry. To roll back, create and apply a separate `disable` plan using the same
command and a new receipt path. Never edit one gate independently in the
dashboard or with Wrangler.

Deploy and verify the control-plane release containing
`control_plane_canonical_gates_apply` while both gates are still absent; only
then create the enable plan. The protected control-plane deploy path refuses
active email activation secrets. For a future control-plane release, first
make external delivery dark, use this helper to disable both gates, deploy and
verify, then create a fresh enable plan and reconverge inventory before
restoring external delivery.

After the enable receipt, let inventory converge. The authenticated
control-plane readiness endpoint
must report the same cohort count and SHA-256 as both active Worker bindings,
with canonical inventory and delivery true. Keep edge alias delivery false.

Only after that cohort and signed inventory have converged, validate the cell
artifact from `infra/cloudflare/agent-email`. The first command below must
report `ready_for_prepare: true` before a disabled-rule plan is created:

```sh
npm run routes:primary -- status /absolute/private/primary-canary.json
npm run routes:primary -- prepare /absolute/private/primary-canary.json \
  --output /absolute/private/primary-prepare-plan.json
# Review the mode-0600 plan, including target ids, route/role/catch-all hashes,
# cohort digest, gates, and every signed projection fence.
npm run routes:primary -- apply \
  --plan /absolute/private/primary-prepare-plan.json \
  --plan-sha256 REVIEWED_SHA256 \
  --receipt-output /absolute/private/primary-prepare-receipt.json
```

The status and planner compare each realm's authenticated control-plane route
with its isolated-KV row byte for byte, verify its trusted signature and fresh
applied canonical state, and prove its signed `account_id` is in the exact
deployed cohort. They also require ready Email Routing with subaddressing, a
disabled catch-all, and enabled forwarding rules for both operator role
addresses. Prepare writes no KV and cannot mutate the catch-all.

After the disabled rules are visible in Cloudflare, deploy the same reviewed
edge release with `REALM_EMAIL_CANONICAL_DELIVERY_ENABLED=true`, leaving alias
delivery false. Re-run status, then create and apply a new activation plan:

```sh
npm run routes:primary -- activate /absolute/private/primary-canary.json \
  --output /absolute/private/primary-activate-plan.json
npm run routes:primary -- apply \
  --plan /absolute/private/primary-activate-plan.json \
  --plan-sha256 REVIEWED_SHA256 \
  --receipt-output /absolute/private/primary-activate-receipt.json
npm run routes:primary -- status /absolute/private/primary-canary.json
```

Every plan expires after 15 minutes. Apply rejects a changed target, catch-all,
role route, managed rule, Worker release, gate, cohort, or projection. A partial
activation disables all owned canary rules. After the first active status, wait
at least 60 seconds, run status again, then send one synthetic message to one
exact canary address and verify the committed owner mailbox plus value-free
edge metrics. Disable and cleanup use separate reviewed plans and do not depend
on healthy projections or enabled delivery gates:

```sh
npm run routes:primary -- disable /absolute/private/primary-canary.json \
  --output /absolute/private/primary-disable-plan.json
npm run routes:primary -- apply \
  --plan /absolute/private/primary-disable-plan.json \
  --plan-sha256 REVIEWED_DISABLE_SHA256 \
  --receipt-output /absolute/private/primary-disable-receipt.json
npm run routes:primary -- status /absolute/private/primary-canary.json
# Only after status proves every owned rule disabled may removal be planned.
npm run routes:primary -- remove /absolute/private/primary-canary.json \
  --output /absolute/private/primary-remove-plan.json
npm run routes:primary -- apply \
  --plan /absolute/private/primary-remove-plan.json \
  --plan-sha256 REVIEWED_REMOVE_SHA256 \
  --receipt-output /absolute/private/primary-remove-receipt.json
npm run routes:primary -- status /absolute/private/primary-canary.json
```

Each primary apply receipt path must be canonical, absolute, private, and new.
The tool exclusively creates and fsyncs a complete pending marker before the
first Cloudflare mutation, then atomically replaces it with the verified
mode-`0600` receipt containing exact before/after rule evidence. If a crash or
failure leaves the pending marker, do not delete and retry blindly: inspect
live status, use the separately planned fail-closed disable path if needed, and
retain the marker with the incident record.

Do not plan a catch-all while the provider-contract blockers remain open. Once
an explicit review closes them, hash that external review record and create a
short-lived catch-all plan. Planning remains read-only:

```sh
npm run routes:catch-all -- status /absolute/private/primary-canary.json
npm run routes:catch-all -- enable /absolute/private/primary-canary.json \
  --change-id REVIEW_ID \
  --provider-review-sha256 REVIEW_RECORD_SHA256 \
  --output /absolute/private/catch-all-enable-plan.json
```

Apply requires the exact plan fence, a literal domain confirmation, and a new
mode-`0600` receipt path. It rechecks the active primary canary, cohort, gates,
projections, operator routes, and disabled catch-all before the only catch-all
mutation:

```sh
npm run routes:catch-all -- apply \
  --plan /absolute/private/catch-all-enable-plan.json \
  --plan-sha256 REVIEWED_SHA256 \
  --receipt-output /absolute/private/catch-all-enable-receipt.json \
  --confirm-enable-witmail-net
```

Apply exclusively creates and fsyncs a pending marker at the receipt path
before contacting Cloudflare. An existing or unwritable path therefore blocks
the mutation. If a crash leaves the pending marker, do not treat it as a
receipt: inspect live status and use the separately planned disable path before
operator cleanup.

If enable verification fails, the tool restores the exact disabled predecessor.
Plan rollback only from that protected enable receipt; rollback can target only
the disabled predecessor and never enables mail:

```sh
npm run routes:catch-all -- rollback /absolute/private/primary-canary.json \
  --receipt /absolute/private/catch-all-enable-receipt.json \
  --output /absolute/private/catch-all-rollback-plan.json
npm run routes:catch-all -- apply \
  --plan /absolute/private/catch-all-rollback-plan.json \
  --plan-sha256 REVIEWED_SHA256 \
  --receipt-output /absolute/private/catch-all-rollback-receipt.json
```

A separately reviewed disable is always the emergency path:

```sh
npm run routes:catch-all -- disable /absolute/private/primary-canary.json \
  --output /absolute/private/catch-all-disable-plan.json
npm run routes:catch-all -- apply \
  --plan /absolute/private/catch-all-disable-plan.json \
  --plan-sha256 REVIEWED_DISABLE_SHA256 \
  --receipt-output /absolute/private/catch-all-disable-receipt.json
```

Disable or rollback recovery never auto-enables a rule. Keep every manifest,
plan, receipt, external review, token, and account mapping outside Git and in
operator-controlled storage.

## Operate production outbound agent email

Outbound agent email is live only for the exact Founder cohort. This is a
production service, but it is not a broad customer rollout. Repository templates
and a new cell remain dark by default; current live state must be verified, not
inferred from those defaults or from plan entitlement.

The production resources are:

- Worker: `witself-agent-email-send`;
- sending domain: `send.witmail.net`;
- managed Reply-To domain: `witmail.net`;
- lifecycle Queue: `witself-agent-email-send-events`;
- dead-letter Queue: `witself-agent-email-send-events-dlq`;
- Email Service subscription: `witself-agent-email-send-lifecycle`, source
  `email.sending`, scoped to `send.witmail.net` and the six configured lifecycle
  event classes.

The v0.0.253 deployed adapter first charges a hashed source-IP lane, verifies
the Ed25519 header envelope before reading the body,
then performs the bounded 2 MiB body read/digest and exact JSON/account
authorization. Only an authenticated, account-authorized request may charge the
aggregate and signer lanes or reach Durable Objects/provider dispatch. The
live Worker binds namespace `2301` at 1,000 requests per 60 seconds, disables
version preview URLs (`preview_urls=false`), and enables Cloudflare Workers
Observability. The deployment-time account-wide inventory proved `2301` was
unused by every other Worker.

Cloudflare Rate Limiter namespaces are shared account-wide. Before any future
deployment or binding change, inventory every Worker binding in the production
Cloudflare account and stop if namespace `2301` is already used. Also stop if
the rendered deployment omits `DISPATCH_FRONTDOOR_LIMITER`, changes its 1,000/60
configuration, exposes version preview URLs, or disables Cloudflare Workers
Observability. The counters
are point-of-presence-local and eventually consistent; use this as a coarse
abuse breaker, not exact global accounting, a tenant quota, or a substitute for
the cell's authoritative rate controls. Valid worker pods that share one NAT
egress address also share the source-IP lane, so keep expected aggregate
legitimate dispatch below the 1,000/60 boundary and alert on saturation before
widening a cohort.

For the Founder cohort, expected live gates are
`DISPATCH_ENABLED=true`, `RECEIPT_REPLAY_ENABLED=false`, and
`EVENT_DELIVERY_ENABLED=true`; the lifecycle subscription is enabled. The Civo
cell runs two `witself-worker` replicas with `worker.agentEmailOutbound`
enabled. Only the exact Founder account may appear in the adapter signer cohort,
event target map, cell receive cohort, and effective account policy. Never print
or export the signer or target-map secret values to verify them.

From `infra/cloudflare/agent-email-send`, select the production Cloudflare
account and zone as described in the component README, then perform the
value-free status check:

```sh
npx --no-install wrangler --config wrangler.template.jsonc deployments status --json
./scripts/manage-events.sh status
npx --no-install wrangler --config wrangler.template.jsonc \
  queues info witself-agent-email-send-events
npx --no-install wrangler --config wrangler.template.jsonc \
  queues consumer list witself-agent-email-send-events
npx --no-install wrangler --config wrangler.template.jsonc \
  queues info witself-agent-email-send-events-dlq
```

Stop if the selected Cloudflare account is not the account that owns
`witmail.net`, if either required secret name is absent, if the subscription
source/domain/event set differs, if the main Queue has no consumer, or if any
gate differs from the expected posture. Also stop
unless the live Worker reports the reviewed Rate Limiter binding, namespace,
preview-URL posture, and observability configuration above. The configured
consumer uses batches of 10, a five-second batch timeout, 25 retries,
concurrency four, and the named DLQ. Treat configuration drift as an incident
rather than repairing it with an ad hoc dashboard edit.

Monitor both boundaries. In the cell, inspect `/readyz`, `/healthz`, `/metrics`,
the bounded `witself_worker_agent_email_outbound_*` families, and the durable
outbox states. At the edge, correlate Queue backlog and DLQ depth with the
privacy-safe `witself.agent-email-provider-event-consume-log.v1` outcome codes.
Those logs intentionally contain no tenant, address, send, provider, target URL,
token, body, or error-text value. Successful provider acceptance emits one
idempotent `email_sent` usage observation. It is operational and non-billable;
invoice and overage conversion remain disabled.

Rollback is gate-first and forward-only:

1. Disable effective send for the affected account or cohort and disable
   `worker.agentEmailOutbound` in its cell. Confirm that no new outbox rows are
   claimed.
2. Set adapter dispatch false while leaving lifecycle delivery true so already
   accepted sends can still settle.
3. Let the main Queue drain and reconcile every accepted send and any DLQ
   evidence.
4. Only when no accepted send can produce another expected event, disable the
   subscription and then make lifecycle delivery dark.

Do not down-migrate the cell database or deploy an older schema-incompatible
binary. Do not purge the main lifecycle Queue. A non-empty DLQ is retained
incident evidence: reconcile its value-free cell/provider state and use an
explicitly reviewed repair or replay procedure. `queues purge` is irreversible
deletion, not replay; the DLQ may be purged only after durable reconciliation
and explicit operator approval.

Before adding a cell or widening beyond Founder, repeat the complete staged
procedure in
[the sending-adapter README](../infra/cloudflare/agent-email-send/README.md):
provision the Queue/DLQ/subscription disabled, deploy every gate dark, converge
the schema-compatible cell and two worker replicas, prove receipt replay and
provider-event idempotency with disposable canaries, then enable dispatch,
lifecycle delivery, and the subscription in that order. Keep the account-only
1,000-per-minute and 10,000-per-day breakers, the recipient-only 100-per-day
breaker, and the agent/realm 30/300-per-minute breakers in force. Inbound
expansion also retains the non-optional account-wide 5,000-message/minute and
1-GiB/minute GCRA refill rates across all realms, with 100-message and 64-MiB
burst tolerances.

Production runs `worker.agentEmailRetention` in enforcement mode on both
replicas, even though Founder has an explicit indefinite policy. Verify the
exact cell configuration: `enabled: true`, `batchSize: 100`, `interval: 1m`,
`batchTimeout: 2m`, and `mode: enforce`. Each enforce attempt is bounded to 32
productive passes and 48 total passes, allowing one sparse 16-lane sweep.
Capped nonempty lanes remain due behind older work; empty and lock-only lanes
wait the normal interval. Preview executes one bounded sample per interval. At
batch 100, one replica can scan at most 3,200 rows and delete at most 1,024 MiB
of raw MIME per enforce attempt; two replicas can scan at most 6,400 rows and
delete at most 2,048 MiB. Maximum-sized 25 MiB rows yield 800/1,600 MiB because
each database batch fits only one. Durable per-account kind rotation prevents
outbound/provider-event and suppression starvation over repeated visits. These
are work ceilings, not throughput guarantees or reserved inbound shares;
persistent capped/time-out batches require investigation, and they do not
provide a multi-account cell-capacity guarantee.

Schema 91 adds that independent cell-capacity guarantee. Its logical ledger is
transactionally maintained by database triggers across inbound roots,
deliveries, outbound roots, provider-event receipts, and recipient
suppressions. The defaults are a 3-GiB/25,000-root admission boundary and a
4-GiB/100,000-counted-row hard boundary. Each row is charged 8 KiB plus the
retained immutable identity and customer-content fields actually stored. The
fixed charge absorbs bounded mutable lifecycle metadata; inbound-delivery and
outbound claim IDs have 128-byte database caps, so claim, release, and terminal
updates remain charge-neutral even at the hard boundary. The 25,000-root
admission threshold leaves 75,000 rows—three lifecycle children per fully
admitted root on average—under the hard cap. Repeated provider events remain
bounded by that cap, not guaranteed unlimited headroom. The hard threshold also
catches old binaries, imports, and direct maintenance writers. Deletes and
cascades release charge, so do not use `pg_database_size` as the admission
signal.

Treat the schema-91 deployment as a forward migration:

Before changing GitOps, disable the fleet placement runner and verify zero
pending moves, restores, evacuation work, database migration locks, active
Jobs, and outbound claims. Disabling the scheduled runner does not revoke a
fleet token or fence manual placement endpoints, so operators must also avoid
manual restore, rebalance, export/import, and evacuation during the rollout.
Keep the runner disabled while any possible accepting destination remains below
schema 91, lacks verified email-capacity headroom, or lacks continuous capacity
monitoring; otherwise an archived account can enter an unsafe cell between
checks.

1. Verify current encrypted backups and restore evidence. Deploy the receive
   Worker version that recognizes HTTP 507 `storage_full` before a cell can
   emit that verdict; it must issue only the sanitized permanent SMTP rejection.
2. Set and review `agentEmail.cellStorage.admissionBytes`, `admissionRows`,
   `hardBytes`, and `hardRows`. Defaults are `3221225472`, `25000`,
   `4294967296`, and `100000`; each admission value must be strictly below its
   corresponding hard value. These are cell safety values, not plan values.
3. Roll the schema-91-capable image. The migration takes account-first `NOWAIT`
   locks, measures the existing five-table footprint, and installs the triggers
   in one transaction. A lock conflict must fail and be retried through the
   normal rollout; do not bypass the fence or seed the singleton manually.
4. After every process is Ready, verify the configured and measured state with
   a read-only query:

   ```sql
   SELECT retained_bytes, root_rows, counted_rows,
          admission_bytes, admission_root_rows,
          hard_bytes, hard_counted_rows, updated_at
     FROM agent_email_cell_storage_capacity
    WHERE singleton = 1;
   ```

   Require exactly one row, nonnegative counts, `root_rows <= counted_rows`,
   and the reviewed four thresholds. Re-read after a bounded create/delete
   canary and verify that exact logical charge is added and then released.
5. Scrape the API pod's `/metrics` listener and require
   `witself_agent_email_cell_storage_metrics_up 1` plus all seven unlabeled
   usage/threshold gauges. Install aggregate alerts equivalent to:

   ```promql
   absent(witself_agent_email_cell_storage_metrics_up)
   or witself_agent_email_cell_storage_metrics_up != 1

   witself_agent_email_cell_storage_retained_bytes
     / witself_agent_email_cell_storage_admission_bytes >= 0.80
   or witself_agent_email_cell_storage_root_rows
     / witself_agent_email_cell_storage_admission_root_rows >= 0.80

   witself_agent_email_cell_storage_retained_bytes
     / witself_agent_email_cell_storage_hard_bytes >= 0.80
   or witself_agent_email_cell_storage_counted_rows
     / witself_agent_email_cell_storage_hard_counted_rows >= 0.80
   ```

   Also require an independent PVC/PostgreSQL physical-utilization alert before
   80%; the logical ledger releases charge on delete but database files need not
   shrink. A scrape failure emits only `metrics_up 0`, never database error text.
   The v0.0.253 production rollout passed this point-in-time scrape and ledger
   check, but continuous Prometheus scraping, PVC metrics collection,
   Alertmanager routing, and a tested external receiver are not installed.
   Database triggers still enforce the safety boundary; continuous logical/PVC alerts
   with a tested receiver and provider backpressure block cohort expansion.
6. Verify the closed refusal contracts without provider traffic: inbound is
   HTTP 507 `storage_full`, which the receive edge maps to
   `rejected_cell_capacity`; a new outbound root is HTTP 507
   `agent_email_storage_full` with `retryable: false` and no `Retry-After`.
   Keep the exact-account cohort unchanged until these checks, continuous alert
   delivery, provider backpressure, and the outbound front-door deployment are
   all complete.

Alert well before either admission threshold; the hard boundary is emergency
lifecycle reserve, not a normal operating target. If root admission closes,
stop cohort growth and new sends, investigate retention/evacuation, and preserve
the permanent inbound rejection so providers do not retry without bound. If a
cell is already above a newly lowered threshold, leave the limits in place:
positive writes remain closed while deletes and charge-reducing updates can
recover capacity. No plan change or Founder-unlimited override is a remedy.

Do not down-migrate schema 91 on a cell that retains any counted email row. The
down migration deliberately refuses before removing its triggers. Gate receive
and send off, drain or evacuate the account data under the normal migration
contract, and roll forward; never disable triggers to force a rollback.

As of 2026-09-26, the checked-in overlays for `civo-sandbox-use1-backup` and
`civo-sandbox-use1-serving` enable transcript and message retention in
value-free `preview` mode (batch sizes 100/25, interval `5m`, timeout `2m`).
Agent-email retention is unchanged: the serving cell keeps its existing
`enforce` posture described above, and the backup cell (which receives no
mail) runs it in `preview`. The owner must verify preview batches and
eligible/deferred counts on each cell after Argo sync before any transcript
or message enforcement decision, which is a separate reviewed config-only
change.

For a new cell, first run this exact shape in preview and review only value-free
counts, then explicitly promote it to enforcement before admitting a finite
cohort. Once production enforcement is active, Professional mail automatically
ages at 90 days and Team mail at 365 days without another mode change. Prove the
finite path with a disposable policy canary; Founder's indefinite policy alone
cannot demonstrate deletion.

The safe config-only pause is `enabled: false`; returning `mode` to `preview`
also stops destructive deletion while retaining bounded observations. Roll only
the worker Deployment, keep the current database schema in place, verify the API
pod UID and config checksum remain unchanged, and confirm the retention deletion
counters stop advancing. The live v0.0.253 cell is on schema 91; do not remove
its storage triggers. Neither schema-90 nor schema-89 binaries are a rollback.

## Deploy, checkpoint, and drill the dark custom-domain authority

The deployed v0.0.238 procedure in this section is a control-plane-only rollout.
It covers both a fresh authority-journal bootstrap and later dark deployments
of the request, ownership-verification, plan, and account-lifecycle state
machine. It reuses the existing
`AgentEmailDomainRegistry` Durable Object class and fixed active object name
`global`; there is no new Durable Object migration, cell database migration,
cell selection, plan deployment, DNS operation, Email Routing change, or mail
delivery activation. The later schema-88 dark routing foundation is documented
separately below and is not part of this completed v0.0.238 procedure.

The release must contain the custom-domain journal/recovery runtime, external
administrator routes, Go client and `witself-admin` commands, and the private R2
binding. Verify those surfaces in:

- `infra/cloudflare/control-plane/src/agent-email-domain-journal.mjs`
- `infra/cloudflare/control-plane/src/agent-email-domain-journal-runtime.mjs`
- `infra/cloudflare/control-plane/src/agent-email-domain-runtime.mjs`
- `infra/cloudflare/control-plane/src/agent-email-domain-verification.mjs`
- `infra/cloudflare/control-plane/src/agent-email-domain-api.mjs`
- `infra/cloudflare/control-plane/src/agent-email-domain-recovery-api.mjs`
- `infra/cloudflare/control-plane/src/account-lifecycle-runtime.mjs`
- `infra/cloudflare/control-plane/src/bridge.mjs`
- `infra/cloudflare/control-plane/src/index.js`
- `infra/cloudflare/control-plane/wrangler.template.jsonc`
- `internal/client/agent_email_domain_recovery.go`
- `cmd/witself-admin/email_domain_cmd.go`

Keep the four v0.0.238 customer and DNS-observation controls absent during every
dark authority deployment:

- `CP_AGENT_EMAIL_CUSTOM_DOMAIN_REQUESTS_ENABLED`
- `CP_AGENT_EMAIL_CUSTOM_DOMAIN_REQUEST_ACCOUNT_ALLOWLIST`
- `CP_AGENT_EMAIL_CUSTOM_DOMAIN_AUTHORITY_READY`
- `CP_AGENT_EMAIL_CUSTOM_DOMAIN_VERIFICATION_ENABLED`

There is intentionally no wildcard account allowlist. Request creation must
fail unless the request gate, exact account membership, and authority-ready
gate all pass. It also requires the existing
`CP_PLAN_LIFECYCLE_ENABLED=true` durable scanner so an `awaiting_cell` intent
can recover after a lost bridge completion. Administrator and scheduled
verification must fail/no-op unless
the separate verification gate passes. Also keep every managed-domain
canonical/alias activation and delivery gate absent or exactly `false`.
Installing the distinct recovery secret enables none of these controls.

That managed-domain requirement records the original v0.0.238 journal-only
acceptance snapshot; it is not an instruction to remove an established alias
authority workflow during later signed-route releases. The current coordinated
readiness contract permits
`CP_REALM_EMAIL_ALIAS_ACTIVATION_ENABLED` to remain present while both edge
managed-delivery flags are exactly `false` and both canonical controls remain
absent.

For a fresh unjournaled registry, also keep
`CP_AGENT_EMAIL_DOMAIN_AUTHORITY_JOURNAL_ENABLED` absent until bootstrap
establishes a valid head. For an already bootstrapped production registry,
leave that journal-required secret exactly `true`; removing it would permit
journal-unaware authority writes. Do not run bootstrap again. Freeze
administrator request mutations for the short checkpoint/drill window so the
active head can be compared exactly before and after the drill.

The journal/recovery implementation supports at most 10,000 authority keys.
This is not a plan allowance. It is a hard recovery bound and therefore a
customer-request activation boundary. Each ordinary authority commit now uses
an exact count bound to the current journal head, applies only the normalized
after-image delta, and rejects an over-limit result before creating a pending
record or writing R2. If bootstrap or checkpoint reports
`agent_email_domain_journal_authority_limit_exceeded`, keep the request gate
dark and redesign or raise the reviewed recovery bound before accepting any
customer request.

Do not treat that static ceiling or successful admission as the whole
activation case. The admin status exposes only value-free head-bound counts and
a fixed category breakdown; an over-limit refusal emits one value-free
structured event. The durable claim/observe/commit flow resolves DNS outside
the global authority lane. A scheduled observation whose durable evidence
outcome is unchanged replaces one journal-local
`verification-refresh:<request_id>` record and its derived due entry. That
record carries the newest clocks, retry counter, recursive TTL, and schedule,
and list/show responses expose those effective values. It does not modify the
authority request or allocation, audit/meta keys, head-bound capacity, journal
head, or immutable R2 object count. The refresh generation is part of the
scheduled claim fence.

The first persisted refresh is also a forward-only activation boundary for
code versions that predate this key class, including v0.0.237. Those versions
cannot classify `verification-refresh:` and cannot preserve its effective due
entry. A dark deployment is rollback-safe while the verification gate remains
absent and no refresh exists. After verification is enabled, do not roll back
to a pre-refresh release. A supported downgrade would first need a bounded,
drilled drain that blocks new claims, removes every refresh and work record,
restores each request's authority-derived due entry, checkpoints the exact
head, and proves zero refresh keys plus exact derived parity. This release does
not expose that drain, so live activation must be treated as forward-only.

First observations, evidence/state changes, and every newly executed manual
check remain audited authority commits, so genuinely changing DNS can still
consume audit capacity until admission closes. Recovery intentionally drops
refresh and work records and reconstructs scheduling from journaled request
authority; an unchanged conservative repeat check recreates the single local
refresh. Keep both request and verification gates dark until these
refresh/claim fences have passed a controlled canary and exact `awaiting_cell`
plan recovery has been exercised through the durable plan workflow.
Custom-domain provider routing, cell projection, and mail delivery must be
accepted separately.

### Schema-88 dark routing acceptance: live controls remain off

This engineering slice, through `v0.0.240`, was not a production activation. It adds the cell
table/API, permanent sparse authority, durable source outboxes, a journal-local
leaf route intent, the schema-v1 unsigned inner route union carried by the
signed schema-v2 projection, and receipt provenance for
`agent.realm-alias@customer-domain`. The control-plane and edge code may be
deployed dark, but do not deploy schema 88 to a serving cell, enable a live
route, send a real canary, or change DNS, MX, Cloudflare Email Routing, a
catch-all, Worker association, or a customer zone during this acceptance pass.
The `v0.0.241` cell-receive procedure above supersedes only the schema-deployment
ban for its exact target cell. Every custom-domain and provider-activation ban
in this section remains in force.

In addition to the four v0.0.238 authority controls above, the new control-plane
release must prove that both routing controls are absent:

- `CP_AGENT_EMAIL_CUSTOM_DOMAIN_ROUTING_ENABLED`
- `CP_AGENT_EMAIL_CUSTOM_DOMAIN_ROUTING_ACCOUNT_ALLOWLIST`

The agent-email Worker must independently prove that
`AGENT_EMAIL_CUSTOM_DOMAIN_DELIVERY_ENABLED` is absent. The first two controls
must later be exact-true plus exact account membership, with no wildcard or
surrounding whitespace; the edge control must be the exact lowercase string
`true`. None is implied by request, verification, managed alias, canonical, or
receive-entitlement state.

The control-plane deployment guard now rejects any of its six custom-domain
secret names plus both canonical inventory/delivery controls. It intentionally
permits the existing alias-activation authority secret. Verify only secret
names, never values:

```sh
CP_DIR="${WITSELF_RELEASE_CHECKOUT:?set clean release checkout}/infra/cloudflare/control-plane"
EDGE_DIR="${WITSELF_RELEASE_CHECKOUT}/infra/cloudflare/agent-email"
(
  cd "$CP_DIR"
  npm run assert:custom-domain-dark
)

(
  cd "$EDGE_DIR"
  npm run assert:custom-domain-dark
)
```

Use repository fakes and a disposable test database to prove this exact order:

1. The control plane resolves one verified domain allocation and one existing
   realm-alias claim with the same account, exact realm, and exact label.
2. The domain registry journals the permanent sparse binding and its source
   outbox; the alias registry independently proves the claim and journals its
   permanent subscription marker.
3. Only after both acknowledgements does the domain registry durably stage the
   journal-local leaf intent keyed by domain request and realm label.
4. It POSTs the complete schema-88 projection to the account's cell and GETs the
   same request/claim identity back under the provision token.
5. It re-proves both source authorities, then publishes
   `email:realm-route:v1:<domain>:<realm-label>` with
   `route_kind=custom_domain` and the four request/allocation and
   claim/revision fences. Before either the control-plane response or KV write,
   it signs the complete scalar projection as schema version 2 with the active
   route-authority key.
6. The fake edge accepts only a fresh, trusted schema-version-2 signature and
   then the exact custom-domain variant when its test-only gate is exact true.
   Signature verification must finish before raw MIME is read. The fake cell
   derives both receipt ids from the existing signed envelope and local route
   rows; no new relay header is present.
7. Lost subscription/cell/KV acknowledgements replay durable work, stale authority
   prevents KV publication, and suspended/retired rows fail closed.

Run the complete suites rather than enabling any live control:

```sh
make check
(
  cd infra/cloudflare/control-plane
  npm test
)
(
  cd infra/cloudflare/agent-email
  npm test
)
```

Run the PostgreSQL custom-domain integration/archive/downgrade tests only with
`WITSELF_TEST_DATABASE_URL` pointing at a disposable database. Require schema
88, exact POST/readback replay, `custom_domain` message provenance with both
source ids, schema-88 archive round trip, schema-87 archive compatibility, and
fail-closed downgrade with any route or receipt. Delete only the disposable
test database when finished; never delete a retired route or message from a
serving cell to make a rollback pass.

Passing these tests makes the branch reviewable; it does not authorize a cell,
control-plane, or edge rollout. Provider onboarding, DNS/MX/Email Routing,
live route publication, live delivery, routing-account selection, and a real
canary remain separate human-assisted work.

For any dark deployment containing signed route projections, require the
control-plane plain variable `AGENT_EMAIL_ROUTE_SIGNING_KEY_ID`, its separately
stored `AGENT_EMAIL_ROUTE_ED25519_PRIVATE_KEY` secret, and an email-edge
`AGENT_EMAIL_ROUTE_ED25519_PUBLIC_KEYS` keyring containing that exact id. Inspect
secret names only; never print the private key. Keep canonical, alias, and
custom-domain delivery dark across the mixed-version interval. The control
plane must never publish an unsigned fallback: key configuration, import, or
signing failure is retryable `503 agent_email_route_signing_unavailable`, while
KV failure remains 502. The edge treats unsigned, unknown-key, malformed, and
modified projections as unusable and tempfails when no authenticated fallback
can replace them.

Provision the signer and shared fallback token only with the coordinated
ceremony. From one clean exact release tag, render both generated configs first
with edge alias/canonical delivery exactly `false`, canonical controls absent,
and all custom-domain controls absent. The existing
`CP_REALM_EMAIL_ALIAS_ACTIVATION_ENABLED` authority workflow may remain active;
it is not a mail-delivery gate. Then run from
`infra/cloudflare/agent-email`:

```sh
npm run provision:route-signing-secrets -- \
  --agent AGENT \
  --route-secret ROUTE_SECRET \
  --route-private-field PRIVATE_FIELD \
  --route-public-field PUBLIC_FIELD \
  --fallback-secret FALLBACK_SECRET \
  --fallback-field TOKEN_FIELD \
  --receipt /absolute/private/path/agent-email-secret-receipt.json
```

This command requires two existing Workers and the existing edge relay secret.
It preflights both live deployments and secret-name inventories, validates the
Witself reveal envelopes, proves the private/public Ed25519 keypair, and sends
values to Wrangler only over stdin with logs and metrics disabled. The validated
fallback token authenticates `route_signing_secret_provision` directly against
the canonical control-plane origin read from the live email edge; the token and
all endpoint-selector environment variables are removed from every Wrangler
child. Once the lease is held, the command reacquires the complete live/dark
fence, renews immediately before and after each bounded secret write, installs
the route private key on the control plane and one exact fallback token on both
Workers, re-inspects the resulting bindings, and renews before creating a
value-free v2 mode-`0600` receipt. If a sequential token put fails, keep every
delivery gate dark, correct the cause, and rerun. Independent edge secret-put npm
commands are not exposed and their old names are unknown to npm; binding
presence cannot prove that separately entered token values match. A first-ever
Worker bootstrap is a different, explicitly reviewed `--secrets-file`
procedure.

Rotate an existing cell-relay signing key with the dedicated edge-only ceremony,
never with an ad hoc Wrangler command. Create or select a Witself secret with
three distinct UTF-8 fields: a nonsensitive `text` key id, a nonsensitive
`text` canonical base64 raw 32-byte Ed25519 public key, and a
sensitive/redacted `private_key` containing the matching base64 PKCS#8 private
key. If the live control plane is still v0.0.240, only the exact v0.0.242
recovery deploy may use the bounded legacy-404 lease bootstrap; v0.0.241 never
reached a control-plane provider mutation, and v0.0.243 or later fails closed
on that legacy state. Deploy the exact v0.0.241-or-newer control plane dark
first, then deploy the same release of the edge dark while it still has the old
relay id/private key.
From the unchanged tag, re-render both target configs with empty managed
cohorts, both delivery flags false, and the desired new public `RELAY_KEY_ID`,
but do not deploy that edge config yet. Keep direct Cloudflare dashboard/API
routing and Worker mutation globally frozen, provide
`CONTROL_PLANE_EDGE_TOKEN` securely in the operator environment, and run from
`infra/cloudflare/agent-email`:

```sh
npm run provision:relay-signing-key -- \
  --agent AGENT \
  --relay-secret RELAY_SECRET \
  --relay-key-id-field KEY_ID_FIELD \
  --relay-public-field PUBLIC_KEY_FIELD \
  --relay-private-field PRIVATE_KEY_FIELD \
  --provider-zone-name witmail.net \
  --receipt /absolute/private/path/relay-signing-key-receipt.json
```

The command requires both exact live Workers and an already bound relay secret.
It proves the exact target version/commit/tag on the control plane and edge,
while requiring the live edge's old relay id to differ from the desired id.
`--provider-zone-name` defaults to `witmail.net`; Cloudflare must return that
exact active zone in the exact Worker account. An explicit `witwave.ai` target
is only legacy compatibility evidence and cannot satisfy primary-zone staging.
The `witmail.net` registrar move is complete and the zone is active in that
account; the Founder ceremony still requires every remaining dark-release and
operator-route prerequisite below.

The command freezes the two rendered target configs before validation in
separate unpredictable mode-`0700` directories with mode-`0400` files. All
Worker inspection and the secret write use only those private snapshots, which
are rechecked under the lease and removed on success or failure. It also strips
the deprecated `CF_ACCOUNT_ID` and `CF_API_TOKEN` aliases from every Wrangler
child; canonical `CLOUDFLARE_*` credentials remain the sole provider account
authority.

It refuses nonempty control-plane or edge cohorts, either enabled edge delivery
flag, a custom-domain delivery control, an enabled catch-all, any enabled owned
route, or any enabled Worker action targeting either
`witself-agent-email-receive` or the retired `witself-agent-email-pilot`.
Unrelated enabled Worker routes are permitted but included in the stable
provider-inventory fingerprint. It validates public field policy, reveals only
the private field, proves the private key derives the selected public key, then
acquires `relay_signing_key_provision` and reacquires every live/provider fence.
It reserves the receipt with a complete mode-`0600` value-free pending marker
before writing only `RELAY_ED25519_PRIVATE_KEY` over stdin. It changes no plain
variable. Success requires a new edge deployment and version, unchanged control
plane, unchanged non-secret edge resources, exact binding/inventory, unchanged
provider state, and a final lease fence. The atomically committed receipt binds
the prior/desired key ids, public-key digest, target release/config digests,
provider-zone/account digests, and successor ids, but contains no key value,
Witself secret id, field id, or source-secret reference.

The secret write creates an unannotated Worker successor. Immediately redeploy
the email edge from the same unchanged exact tag, then run coordinated
readiness and deploy the matching public key to the selected cell before any
cohort, delivery gate, or provider route is enabled. This command rotates an
existing binding only; use the separately reviewed complete `--secrets-file`
path for first-ever Worker bootstrap.

If a failure occurs after reservation, the pending marker remains and every
rerun refuses it. Keep the rollout dark and use the marker's predecessor ids and
non-secret digests to reconcile bindings, provider state, and any successor. If
no successor exists, preserve the marker in the private incident/change record
and rerun identical desired inputs at an empty receipt path. If a secret-only
successor exists, first redeploy the unchanged tag with the recorded prior
`RELAY_KEY_ID` to restore the tagged dark precondition, verify it, preserve the
marker, and then rerun the identical desired-key ceremony. Never delete or
overwrite a pending marker simply to unblock the command, and never treat it as
proof of the private value.

The desired fallback token must already match the live control-plane lease
credential. This ceremony therefore cannot rotate `CONTROL_PLANE_EDGE_TOKEN`:
changing the credential that authenticates acquire, renew, and release would
invalidate its own fence. Perform such a rotation only through the control-plane
package's explicit `secret:put:break-glass` path while globally freezing every
control-plane/email-edge deploy or rollback, route-signing ceremony,
routing-foundation/primary/catch-all apply, and direct Cloudflare dashboard/API
Worker mutation. Keep that freeze until both Workers and their exact tagged
verification have converged.

Every secret update creates a successor without the reviewed release
annotations. After the ceremony, deploy the unchanged exact tag to the control
plane first and then the email edge; the release commands enforce this order.
Each deploy renders and freezes a private per-invocation config, rechecks its
digest under the global operations lease, and removes it afterward; the shared
preview config cannot be raced into a provider upload. The edge deploy also
pins its lease to the exact `https://self.witwave.ai` authority.
Only then run readiness. Preserve the ceremony
receipt and both final deployment attestations together; the receipt proves
same-value upload while readiness proves final binding presence and release
identity.

After both exact tagged Workers are deployed, but before any delivery gate or
provider route is changed, run the coordinated value-free attestation from the
agent-email directory:

```sh
npm run verify:route-signing-readiness
```

It follows the control-plane and agent-email production deployments through
Wrangler JSON to one exact 100-percent version each. Require `outcome=verified`,
one shared immutable release identity, every `dark` field true, the active
signer id among `trusted_key_ids`, and every secret-binding presence field
true. The output intentionally omits key bytes and secret values. A secret-only
version does not retain the reviewed release annotations and therefore does not
pass this coordinated check; redeploy the same exact tagged release after any
such secret update. This attests matching configuration and binding presence,
not secret values. The coordinated ceremony receipt proves that the uploaded
private key derives the configured public key and that one exact fallback token
was sent to both Workers. Neither receipt proves live provider execution; prove
that only with the separately authorized signed-route canary while all live
delivery gates remain dark.

For an email-edge code rollback, create and review a two-phase fenced plan;
never deploy an arbitrary historical version directly:

```sh
cd infra/cloudflare/agent-email
npm run rollback -- \
  --candidate-version 01234567-89ab-4cde-8f01-23456789abcd \
  --output /absolute/private/path/agent-email-rollback.json
npm run rollback -- \
  --apply \
  --plan /absolute/private/path/agent-email-rollback.json \
  --plan-sha256 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
```

The first command creates a new mode-`0600` file and refuses overwrite. Review
the exact current/candidate versions, invariant checks, contract digest, and
`apply_fence.sha256`; the second command must repeat that exact fence. Apply is
interactive because Cloudflare versions carry secret state. Wrangler may ask
whether an older secret value should be restored; never accept an unexpected
secret difference. The tool rechecks the current deployment and candidate
contract before mutation, does not pass an automatic-confirmation flag, and
verifies the selected version at 100 percent afterward.

The first signed-route release cannot roll back to the preceding unsigned
email-edge version: its binding and signature contract is incompatible, so the
planner rejects it. Leave every delivery gate dark and forward-fix until an
older signed release with the exact same operational contract exists.

### Dark lifecycle and ownership-verification deployment

Use this path when the active registry is already bootstrapped and journal
enforcement is required. Before deployment, capture the exact control-plane
release identity, complete journal head, request/audit counts, and Worker
binding/secret names. For an exact v0.0.235 source, confirm journal status is
`enabled=true`, `required=true`, `pending=false`, and `forked=false`, with a
nonnull head whose sequence is positive. That source predates the `healthy`
and `remote_head_*` response fields; false or null values filled in by a newer
client from absent JSON are not evidence of degradation. Instead, independently
download and validate the complete create-only R2 chain through the captured
head, require its replayed head to match every captured head field exactly, and
require the replayed authority to match the zero-inventory preflight. Freeze
administrator mutations between that replay and deployment. This one-time
legacy-source check is not a waiver of the strict postdeploy health contract.

For every journal-aware source release, `pending=false` and `bootstrap=null`
are hard predeploy requirements, not only health observations. Pending records
written before the head-bound capacity release do not contain `capacity_after`,
and in-progress maintenance records do not contain the category breakdown;
new code refuses either incomplete old record rather than invent an atomic
capacity fence. Finish the old pending write or maintenance operation on the
old release before deploying. Never delete or rewrite either record.

Confirm all four dark controls above are absent from the persistent Worker
secret-name list, not only from rendered configuration. The pre-v0.0.236
authority has no migration
for the new account/domain and verification-due indexes: require exactly zero
existing request rows and exactly zero audit rows. Any nonzero request or audit
count is a hard deployment abort until an explicit migration is implemented
and reviewed. Do not attempt to infer a secret value by issuing a customer
request or verification mutation.

Capture and validate the secret names without printing their values:

```sh
DARK_CUSTOM_DOMAIN_NAMES='CP_AGENT_EMAIL_CUSTOM_DOMAIN_REQUESTS_ENABLED|CP_AGENT_EMAIL_CUSTOM_DOMAIN_REQUEST_ACCOUNT_ALLOWLIST|CP_AGENT_EMAIL_CUSTOM_DOMAIN_AUTHORITY_READY|CP_AGENT_EMAIL_CUSTOM_DOMAIN_VERIFICATION_ENABLED'
SECRET_INVENTORY="$(npm exec -- wrangler secret list --name witself-control-plane --format json)" || exit 1
jq -e 'type == "array" and all(.[]; type == "object" and (.name | type == "string"))' \
  <<<"$SECRET_INVENTORY" >/dev/null || exit 1
SECRET_NAMES="$(jq -r '.[].name' <<<"$SECRET_INVENTORY")" || exit 1
if grep -Eq "^(${DARK_CUSTOM_DOMAIN_NAMES})$" <<<"$SECRET_NAMES"; then
  echo "custom-domain activation secret is present; aborting dark deploy" >&2
  exit 1
fi
```

Deploy only a clean tagged control-plane release. Do not run
`npm run deploy:plans`, deploy the agent-email Worker, upgrade a cell, change
MX/TXT records, or alter Cloudflare Email Routing. The existing scheduled
handler may run, but with the verification gate absent it must return before a
DNS lookup. Plan and account-lifecycle reconciliation may be called by their
ordinary fenced workflows. While an account is not request-allowlisted, an
account with no active custom-domain request (including one with terminal
history only) must complete without creating new registry or journal state;
an already-pending intent still converges fail closed.

For this already-bootstrapped path, inspect rather than recreate the bucket and
recovery credential, perform deployment step 3, skip bootstrap and journal
enablement steps 4-5, then continue with checkpoint and recovery steps 6-8.

After deployment from a release that predates head-bound capacity, require all
of the following before appending the mandatory checkpoint:

- `/v1/version` is the exact new tagged release;
- the four dark controls remain absent and the journal-required secret remains
  present;
- raw journal-status JSON reports `remote_head_checked=true` and
  `remote_head_healthy=true`, while `.capacity.ready=false`,
  `.capacity.used=null`, `.capacity.remaining=null`, and
  `.capacity.max=10000`; `healthy=false` with
  `degradation_code=agent_email_domain_journal_capacity_unavailable` is the
  only accepted degradation, and the positive complete head is byte-for-byte
  unchanged;
- customer creation remains `custom_domain_requests_disabled`, administrator
  verification remains `custom_domain_verification_disabled`, exactly zero
  request and audit rows remain exactly zero, and the persistent Worker secret
  list again contains none of the four dark control names; and
- there was no DNS lookup, route publication, cell projection, Email Routing
  change, or mail delivery change.

Then append one complete checkpoint. Require it to materialize capacity bound
to the new exact head and return the journal to `healthy=true` before sealing
one newly named empty recovery target using the procedures below. Preserve the
exact `aedrec_` id, source head, action fences, sealed result, and post-drill
active head in the private rollout record. The active head must remain
unchanged during the recovery drill. Leave request, allowlist, authority-ready,
and verification controls absent after acceptance; this completes only the
dark deployment.

### 1. Provision and inspect the private R2 bucket

Use an authenticated Cloudflare operator in the production account. Install
the repository-pinned Wrangler version before issuing bucket commands:

```sh
REPO="${WITSELF_RELEASE_CHECKOUT:?set clean release checkout}"
CONTROL_PLANE_DIR="$REPO/infra/cloudflare/control-plane"
JOURNAL_BUCKET="witself-agent-email-domain-authority-journal"

cd "$CONTROL_PLANE_DIR"
npm ci

# Inspect first. Create only when Cloudflare confirms that it does not exist.
npm exec -- wrangler r2 bucket info "$JOURNAL_BUCKET"
npm exec -- wrangler r2 bucket create "$JOURNAL_BUCKET"

# The second info call is mandatory after creation.
npm exec -- wrangler r2 bucket info "$JOURNAL_BUCKET"
npm exec -- wrangler r2 bucket lifecycle list "$JOURNAL_BUCKET"
npm exec -- wrangler r2 bucket lock list "$JOURNAL_BUCKET"
npm exec -- wrangler r2 bucket dev-url get "$JOURNAL_BUCKET"
```

Do not run `bucket create` when the first `info` succeeds, and never delete or
recreate an existing bucket to make this step pass. The accepted initial
policy matches the established realm-alias journal: private access, r2.dev
disabled, no object-expiration rule, the default incomplete-multipart abort
rule, and no bucket-lock rule. If r2.dev is enabled, disable it and re-read the
status:

```sh
npm exec -- wrangler r2 bucket dev-url disable "$JOURNAL_BUCKET"
npm exec -- wrangler r2 bucket dev-url get "$JOURNAL_BUCKET"
```

Treat stronger object-lock/retention policy as a separate reviewed governance
change. Never add an expiration rule to the journal prefixes.

### 2. Install the independent recovery credential

The recovery credential must be distinct from the platform-admin, fleet,
edge, provisioning, and realm-alias recovery credentials. Keep the same bytes
in Cloudflare and in one operator-protected file. The CLI rejects symlinks,
non-regular files, and, on non-Windows systems, any group/world-readable mode.

```sh
RECOVERY_TOKEN_FILE="${AGENT_EMAIL_DOMAIN_RECOVERY_TOKEN_FILE:?set a new token-file path}"
umask 077
openssl rand -base64 48 | tr -d '\r\n' > "$RECOVERY_TOKEN_FILE"
chmod 600 "$RECOVERY_TOKEN_FILE"

cd "$CONTROL_PLANE_DIR"
npm exec -- wrangler secret put CP_AGENT_EMAIL_DOMAIN_RECOVERY_TOKEN \
  --name witself-control-plane < "$RECOVERY_TOKEN_FILE"
```

Do not print the file, place its value in an environment variable, or include
it in a ticket or rollout log. `wrangler secret list --name
witself-control-plane` may be used to confirm only the secret name.

### 3. Deploy exactly one tagged control-plane release

Use a clean checkout whose `HEAD` has exactly one semantic release tag. The
renderer enforces both conditions and embeds the immutable version, commit, and
date. Supply the existing dedicated agent-email KV namespace id; it must not be
the broad control-plane directory namespace.

```sh
cd "$REPO"
test -z "$(git status --porcelain)"
test "$(git tag --points-at HEAD --list 'v*' | wc -l | tr -d ' ')" = 1

cd "$CONTROL_PLANE_DIR"
EMAIL_DIRECTORY_KV_ID="${EMAIL_DIRECTORY_KV_ID:?set dedicated agent-email KV id}" \
  npm run deploy
```

Since the production-receive rollout installed the two
`CP_REALM_EMAIL_CANONICAL_*` activation secrets, every control-plane deploy
must additionally attest that reviewed live state with the exact literal
`CP_DEPLOY_CANONICAL_EMAIL_ACTIVE=true`; without it the dark guard refuses
(fail closed) because an activation secret is present. Since open signup
installed the three `CP_SIGNUP_TURNSTILE_*` secrets, every deploy must also
pass the exact literal `CP_DEPLOY_SIGNUP_OPEN_ACTIVE=true`. Each attestation
frees only its own secrets; custom-domain activation secrets are still
refused unconditionally.

`npm run deploy` renders `wrangler.generated.jsonc`, deploys the Worker and its
existing Durable Object class set, and runs deployment verification. Do not run
`npm run deploy:plans`; this slice changes no plan matrix. Do not deploy or
migrate any cell. Confirm the deployed configuration contains the
`AGENT_EMAIL_DOMAIN_AUTHORITY_JOURNAL` binding and does not contain any of the
four customer/verification controls above. Immediately repeat the persistent
`wrangler secret list` name-only check from the preflight and abort acceptance
if any dark-control name appears. For a fresh bootstrap, also confirm that the
journal-required gate is absent.

If deployment or verification fails before bootstrap starts, redeploy the
previous clean tagged control-plane release. Keep the new bucket and recovery
secret; neither changes authority by itself.

### 4. Bootstrap the existing fixed active registry

Use the released `witself-admin`. The ordinary admin token and distinct
recovery token are both required. The default admin-token file is allowed, but
the recovery file must remain owner-only.

```sh
CONTROL_PLANE_URL="${CONTROL_PLANE_URL:-https://self.witwave.ai}"
PLATFORM_ADMIN_TOKEN_FILE="${PLATFORM_ADMIN_TOKEN_FILE:?set admin token file}"
BOOTSTRAP_KEY="${BOOTSTRAP_KEY:?set one durable bootstrap idempotency key}"
BOOTSTRAP_REASON="${BOOTSTRAP_REASON:?set reviewed bootstrap reason}"

while :; do
  if ! RESPONSE="$(witself-admin email-domain journal bootstrap \
      --endpoint "$CONTROL_PLANE_URL" \
      --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
      --recovery-token-file "$RECOVERY_TOKEN_FILE" \
      --reason "$BOOTSTRAP_REASON" \
      --idempotency-key "$BOOTSTRAP_KEY" \
      --json)"; then
    echo "custom-domain journal bootstrap failed" >&2
    exit 1
  fi
  jq . <<<"$RESPONSE" || exit 1
  if jq -e '.complete == true' <<<"$RESPONSE" >/dev/null; then
    break
  fi
done
jq -e '.complete == true' <<<"$RESPONSE" >/dev/null || exit 1

witself-admin email-domain journal status \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --recovery-token-file "$RECOVERY_TOKEN_FILE" \
  --json | jq .
```

Repeat the byte-equivalent bootstrap call with the same reason and idempotency
key until `complete=true`. An incomplete operation deliberately leaves
authority writes frozen. When complete, require `enabled=true`, `pending=false`,
`forked=false`, `healthy=true`, `.capacity.ready=true`,
status `.capacity.used` equal to the completed bootstrap response's
`authority_keys`, `.capacity.max == 10000`, and a fixed breakdown whose values
sum exactly to `.capacity.used`. Stop on an unknown
storage key, storage/authority limit, R2 failure, fork, fence mismatch, missing
capacity, or any other failed state; do not remove the bucket, reset the
Durable Object, or enable a gate to work around it.

Bootstrap creates the journal head even though the journal-required gate stays
absent. Once a valid head exists, this release writes every later authority
mutation R2-first. The absent gate merely avoids forcing an unjournaled
pre-existing registry before this deliberate bootstrap.

### 5. Enable journal enforcement only

After bootstrap reports a valid head with `pending=false` and `forked=false`,
install the exact-true enforcement secret:

```sh
cd "$CONTROL_PLANE_DIR"
printf '%s' 'true' | npm exec -- wrangler secret put \
  CP_AGENT_EMAIL_DOMAIN_AUTHORITY_JOURNAL_ENABLED \
  --name witself-control-plane

witself-admin email-domain journal status \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --recovery-token-file "$RECOVERY_TOKEN_FILE" \
  --json | jq -e \
    '.enabled == true and .required == true and .healthy == true and
     .pending == false and .forked == false and .capacity.ready == true and
     .capacity.max == 10000'
```

This enables only fail-closed journal enforcement. It does not enable customer
requests, DNS verification, routing, projection, or delivery. Recheck the
control-plane release identity after the secret deployment. Stop if the
journal status is not exact or the release identity changes unexpectedly.

### 6. Append a complete checkpoint and capture an exact head

```sh
CHECKPOINT_KEY="${CHECKPOINT_KEY:?set one durable checkpoint idempotency key}"
CHECKPOINT_REASON="${CHECKPOINT_REASON:?set reviewed checkpoint reason}"

while :; do
  if ! RESPONSE="$(witself-admin email-domain journal checkpoint \
      --endpoint "$CONTROL_PLANE_URL" \
      --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
      --recovery-token-file "$RECOVERY_TOKEN_FILE" \
      --reason "$CHECKPOINT_REASON" \
      --idempotency-key "$CHECKPOINT_KEY" \
      --json)"; then
    echo "custom-domain journal checkpoint failed" >&2
    exit 1
  fi
  jq . <<<"$RESPONSE" || exit 1
  if jq -e '.complete == true' <<<"$RESPONSE" >/dev/null; then
    break
  fi
done
jq -e '.complete == true' <<<"$RESPONSE" >/dev/null || exit 1

ACTIVE_BEFORE="$(witself-admin email-domain journal status \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --recovery-token-file "$RECOVERY_TOKEN_FILE" \
  --json)"
jq -e '
  .enabled == true and .required == true and .healthy == true and
  .pending == false and .forked == false and
  .capacity.ready == true and .capacity.max == 10000 and
  (.capacity.used | type == "number") and
  (.capacity.remaining == (10000 - .capacity.used)) and
  ([.capacity.breakdown[]] | add) == .capacity.used
' <<<"$ACTIVE_BEFORE" >/dev/null || exit 1
SOURCE_STREAM_ID="$(jq -er '.head.stream_id' <<<"$ACTIVE_BEFORE")"
EXPECTED_SEQUENCE="$(jq -er '.head.sequence' <<<"$ACTIVE_BEFORE")"
EXPECTED_HASH="$(jq -er '.head.hash' <<<"$ACTIVE_BEFORE")"
```

The recovery target is an exact journal head, not necessarily the checkpoint
entry itself. A later mutation head is valid if its replay chain contains the
complete checkpoint. This maintenance window freezes admin mutations, so the
captured status head should normally equal the checkpoint head. Never label a
guessed sequence or hash as the expected head.

### 7. Replay and seal one named empty recovery target

Generate one fresh id using the required `aedrec_` prefix and 16 lowercase
base32 characters, then start against the captured exact head:

```sh
RECOVERY_ID="aedrec_$(python3 -c \
  'import secrets; print("".join(secrets.choice("abcdefghijklmnopqrstuvwxyz234567") for _ in range(16)))')"
RECOVERY_REASON="${RECOVERY_REASON:?set reviewed drill reason}"
RECOVERY_START_KEY="${RECOVERY_START_KEY:?set one start idempotency key}"

witself-admin email-domain recovery start \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --recovery-token-file "$RECOVERY_TOKEN_FILE" \
  --recovery "$RECOVERY_ID" \
  --source-stream "$SOURCE_STREAM_ID" \
  --expected-sequence "$EXPECTED_SEQUENCE" \
  --expected-hash "$EXPECTED_HASH" \
  --reason "$RECOVERY_REASON" \
  --idempotency-key "$RECOVERY_START_KEY" \
  --json | jq .
```

The only permitted target is `recovery:<recovery_id>` and it must be empty and
alarm-free. The start response supplies an opaque 64-lowercase-hex
`action_fence`. Use one operator and one serial action at a time.

For each replay page, read status, preserve the fence and idempotency key, then
advance once:

```sh
STEP=1
STATUS="$(witself-admin email-domain recovery status \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --recovery-token-file "$RECOVERY_TOKEN_FILE" \
  --recovery "$RECOVERY_ID" --json)"
ACTION_FENCE="$(jq -er '.action_fence | select(test("^[0-9a-f]{64}$"))' \
  <<<"$STATUS")"
ADVANCE_KEY="$RECOVERY_ID-advance-$STEP"

witself-admin email-domain recovery advance \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --recovery-token-file "$RECOVERY_TOKEN_FILE" \
  --recovery "$RECOVERY_ID" \
  --expected-action-fence "$ACTION_FENCE" \
  --idempotency-key "$ADVANCE_KEY" \
  --json | jq .
```

Repeat status plus one `advance` with a newly numbered key and the newly
returned fence until `phase` is `replayed`. If an acknowledgement is lost, do
not read a newer status and do not invent a new key: retry the exact command
with the saved key and fence. A persisted action rotates the fence; a stale
fence returns 409 without mutation.

Then use the same serial pattern with `verify` until `sealed=true`:

```sh
STEP=1
STATUS="$(witself-admin email-domain recovery status \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --recovery-token-file "$RECOVERY_TOKEN_FILE" \
  --recovery "$RECOVERY_ID" --json)"
ACTION_FENCE="$(jq -er '.action_fence | select(test("^[0-9a-f]{64}$"))' \
  <<<"$STATUS")"
VERIFY_KEY="$RECOVERY_ID-verify-$STEP"

witself-admin email-domain recovery verify \
  --endpoint "$CONTROL_PLANE_URL" \
  --token-file "$PLATFORM_ADMIN_TOKEN_FILE" \
  --recovery-token-file "$RECOVERY_TOKEN_FILE" \
  --recovery "$RECOVERY_ID" \
  --expected-action-fence "$ACTION_FENCE" \
  --idempotency-key "$VERIFY_KEY" \
  --json | jq .
```

Stop immediately on `failed=true`, a missing complete checkpoint, sequence gap,
fork, digest mismatch, authority limit, nonempty target, invalid fence, or an
unexpected collision. Never delete or reuse that target. The sealed object is
restore-drill evidence only; there is no merge, promotion, active-object
selector, or cutover endpoint.

### 8. Prove non-activation and close the rollout

Read active status again and compare the complete `.head` with
`ACTIVE_BEFORE`. With administrator mutations frozen, they must be identical.
Confirm the sealed recovery status is still readable, r2.dev remains disabled,
all four request/allowlist/authority-ready/verification controls remain absent,
the journal-required status remains exactly true, and no DNS, Email Routing,
edge directory, cell, plan, or delivery configuration changed.
The customer request endpoint must continue returning
`custom_domain_requests_disabled` for an authenticated account operator, and
the administrator verification endpoint must continue returning
`custom_domain_verification_disabled`.

Leave `CP_AGENT_EMAIL_DOMAIN_AUTHORITY_JOURNAL_ENABLED` enabled after the drill;
once the journal head exists, journal-unaware writers are unsafe. Do not enable
the request gate, account allowlist, authority-ready gate, or verification gate
until head-bound capacity is ready and every remaining ownership, lifecycle,
projection, and receive-canary blocker in [agent-email.md](agent-email.md) is
closed through a separately reviewed canary.

### Stop and rollback rules

- The schema-88 custom-domain route foundation still has no live provider
  activation or destructive rollback procedure. The `v0.0.241` cell receive
  rollout above permits the schema on its exact serving-cell cohort but does
  not authorize customer-domain delivery. On a disposable test cell, an empty
  route table and zero custom-domain receipts permit the migration's normal down path. Once any
  route exists, including a retired tombstone, or any `custom_domain` receipt
  exists, schema 88 refuses downgrade before mutation. Leave schema 88 intact
  and roll application behavior forward; never delete authority or mail to
  force schema 87.
- A release that understands `verification-refresh:` may roll back to a
  pre-refresh release only while the verification gate has remained absent and
  an exact scan proves that no refresh record exists. After the first refresh
  write, block verification and roll forward; there is no supported in-place
  downgrade until the bounded drain described above exists and has been
  drilled.
- A dark lifecycle/verification deployment whose journal head and registry
  state remain unchanged may roll back to the immediately previous
  journal-aware release. Once a new request state, ownership observation,
  allocation, plan/lifecycle fence, due index, or related audit event is
  written, do not roll back to code that cannot classify and recover those
  keys. Block mutations and roll forward to compatible code.
- Before bootstrap begins, a code rollback to the previous clean release tag is
  safe. Keep the bucket and secret; they are inert without the new code.
- After bootstrap, the previous code is journal-unaware. It is an emergency
  rollback only while the customer request gate remains absent, all
  custom-domain administrator mutations are operationally blocked, and the
  active authority is proven unchanged. Restore service, then roll forward to
  journal-aware code before allowing any authority mutation.
- After any post-bootstrap authority mutation, or after this rollout enables
  the journal-required gate, do not deploy journal-unaware code. Roll
  forward. Otherwise a successful old-code write could exist without its R2
  after-image.
- Never delete or truncate the journal bucket, clear a pending/fork fence,
  mutate the fixed `global` object, delete a sealed recovery target, or treat a
  recovery object as active authority during rollback.
- Rotating a suspected recovery credential is independent of code rollback:
  replace the Worker secret and the owner-only operator file together, then
  verify dual authentication again.

## Bootstrap, checkpoint, and drill the realm-email-alias authority journal

This is a control-plane procedure. It does not restore a cell database and it
does not turn on email. Before starting, confirm the release configuration has
all of these gates absent or set to the exact string `false`:

- `CP_REALM_EMAIL_ALIAS_ACTIVATION_ENABLED`
- `REALM_EMAIL_ALIAS_DELIVERY_ENABLED`
- `CP_REALM_EMAIL_CANONICAL_INVENTORY_ENABLED`
- `CP_REALM_EMAIL_CANONICAL_DELIVERY_ENABLED`
- `REALM_EMAIL_CANONICAL_DELIVERY_ENABLED`
- `CP_REALM_EMAIL_ALIAS_AUTHORITY_JOURNAL_ENABLED` for the initial bootstrap

The control plane must already have the dedicated private
`witself-realm-email-alias-authority-journal` R2 bucket bound as
`REALM_EMAIL_ALIAS_AUTHORITY_JOURNAL`. Configure
`CP_REALM_EMAIL_ALIAS_RECOVERY_TOKEN` as a distinct Worker secret; do not reuse
the platform-admin token, fleet token, edge token, or a cell provision token.
The commands below intentionally read both credentials from operator-protected
files and never print them:

```sh
CONTROL_PLANE_URL="${CONTROL_PLANE_URL:?set control-plane URL}"
PLATFORM_ADMIN_TOKEN_FILE="${PLATFORM_ADMIN_TOKEN_FILE:?set admin token file}"
RECOVERY_TOKEN_FILE="${REALM_ALIAS_RECOVERY_TOKEN_FILE:?set token file}"
PLATFORM_ADMIN_TOKEN="$(tr -d '\r\n' < "$PLATFORM_ADMIN_TOKEN_FILE")"
REALM_ALIAS_RECOVERY_TOKEN="$(tr -d '\r\n' < "$RECOVERY_TOKEN_FILE")"
ADMIN_AUTH="Authorization: Bearer $PLATFORM_ADMIN_TOKEN"
RECOVERY_AUTH="X-Witself-Realm-Alias-Recovery: $REALM_ALIAS_RECOVERY_TOKEN"
JOURNAL_API="$CONTROL_PLANE_URL/v1/admin/realm-email-alias-journal"
RECOVERY_API="$CONTROL_PLANE_URL/v1/admin/realm-email-alias-recoveries"
```

Do not place either value in command history, a JSON body, a ticket, or a
rollout record. The normal admin bearer token and the distinct recovery header
are both required on every journal/recovery request.

### Bootstrap an existing active registry

Choose one durable idempotency key and reason. Repeat the byte-equivalent call
with the same key until `.complete` is `true`; every incomplete or failed step
leaves authority writes and the mail edge's route lookups frozen. Never change
the active registry object during this loop.

Only the first call can fail without a freeze; `GET` on the journal then shows
`"bootstrap": null`. It refuses a registry that could not be recovered, a journal
bucket it cannot read, and a stream that is already in use. A `503` with code
`realm_email_alias_journal_operational_work_active` means that an ordinary
request or alarm was in flight; retry the same call after that work ends.

```sh
BOOTSTRAP_KEY="${BOOTSTRAP_KEY:?set one durable bootstrap idempotency key}"
BOOTSTRAP_REASON="${BOOTSTRAP_REASON:?set reviewed bootstrap reason}"

while :; do
  REQUEST_BODY="$(jq -nc \
    --arg reason "$BOOTSTRAP_REASON" --arg key "$BOOTSTRAP_KEY" \
    '{reason:$reason,idempotency_key:$key}')" || exit 1
  if ! RESPONSE="$(curl --fail-with-body --silent --show-error \
      -H "$ADMIN_AUTH" \
      -H "$RECOVERY_AUTH" \
      -H 'Content-Type: application/json' \
      --data-binary "$REQUEST_BODY" \
      "$JOURNAL_API:bootstrap")"; then
    echo "realm-alias journal bootstrap failed" >&2
    exit 1
  fi
  jq . <<<"$RESPONSE" || exit 1
  if jq -e '.complete == true' <<<"$RESPONSE" >/dev/null; then
    break
  fi
done
jq -e '.complete == true' <<<"$RESPONSE" >/dev/null || exit 1
```

Then read status and record only the value-free stream id, sequence, hash,
authority epoch, registry revision, audit sequence, and scan counts:

```sh
curl --fail-with-body --silent --show-error \
  -H "$ADMIN_AUTH" \
  -H "$RECOVERY_AUTH" \
  "$JOURNAL_API" | jq .
```

Only after bootstrap reports `complete=true`, status reports `enabled=true`,
`pending=false`, and `forked=false`, and R2 retention/access controls have been
reviewed may a separate deployment review consider setting
`CP_REALM_EMAIL_ALIAS_AUTHORITY_JOURNAL_ENABLED=true`. That journal-only gate
does not authorize alias creation, canonical inventory, or any delivery gate.

### Append a complete checkpoint

Use one new idempotency key and repeat the same checkpoint request until
complete. Keep all email gates dark during a drill. The same pre-freeze
`realm_email_alias_journal_operational_work_active` response is safe to retry
with the identical key after the active work ends.

```sh
CHECKPOINT_KEY="${CHECKPOINT_KEY:?set one durable checkpoint idempotency key}"
CHECKPOINT_REASON="${CHECKPOINT_REASON:?set reviewed checkpoint reason}"

while :; do
  REQUEST_BODY="$(jq -nc \
    --arg reason "$CHECKPOINT_REASON" --arg key "$CHECKPOINT_KEY" \
    '{reason:$reason,idempotency_key:$key}')" || exit 1
  if ! RESPONSE="$(curl --fail-with-body --silent --show-error \
      -H "$ADMIN_AUTH" \
      -H "$RECOVERY_AUTH" \
      -H 'Content-Type: application/json' \
      --data-binary "$REQUEST_BODY" \
      "$JOURNAL_API:checkpoint")"; then
    echo "realm-alias journal checkpoint failed" >&2
    exit 1
  fi
  jq . <<<"$RESPONSE" || exit 1
  if jq -e '.complete == true' <<<"$RESPONSE" >/dev/null; then
    break
  fi
done
jq -e '.complete == true' <<<"$RESPONSE" >/dev/null || exit 1
```

Use the returned checkpoint head, not a guessed or older journal position, for
the recovery drill.

### Abandon a run that cannot finish

First repeat the run's own request, which is right after a timeout or an R2
outage. A `503` with code `realm_email_alias_journal_unavailable` or
`realm_email_alias_journal_operational_work_active` can pass, and one with
`realm_email_alias_journal_write_frozen` means that the request is not the run's
own. Abandon the run when it answers the same `409`, or a `503` with any other
code, each time: it can never finish, and until it ends, alias changes, realm
closes, and route lookups answer `503`.

```sh
ABANDON_KEY="${ABANDON_KEY:?set one new idempotency key}"
ABANDON_REASON="${ABANDON_REASON:?set why the run cannot finish}"

jq -nc --arg reason "$ABANDON_REASON" --arg key "$ABANDON_KEY" \
  '{reason:$reason,idempotency_key:$key}' |
  curl --fail-with-body --silent --show-error \
    -H "$ADMIN_AUTH" \
    -H "$RECOVERY_AUTH" \
    -H 'Content-Type: application/json' \
    --data-binary @- \
    "$JOURNAL_API:abandon" | jq .
```

`"phase": "abandoned"` means that the freeze is over. The alias audit lists it as
`authority_journal.maintenance_abandoned` with the administrator and the reason.
In an existing journal this is itself an entry, so while R2 is unavailable it
fails with the freeze in place; repeat the same request.

- A `409` that the run has written its result means that it can finish. Repeat
  the run's own request instead.
- An abandoned run cannot be resumed. Stop the loop that repeats its request, and
  find the cause before starting another with a new key.
- The pages of an abandoned bootstrap stay in R2 and belong to no journal. If
  `CP_REALM_EMAIL_ALIAS_AUTHORITY_STREAM_ID` is configured, the next bootstrap
  needs another, never used id. Do not delete the pages.
- If `CP_REALM_EMAIL_ALIAS_AUTHORITY_JOURNAL_ENABLED` is already `true`, the
  registry stays closed after an abandoned bootstrap until one completes.

### Journals of earlier releases

Earlier releases ordered keys by language rules instead of bytes. Their journals
and checkpoints stay valid: recovery accepts both orders. A run they left frozen
is either finished by repeating its request or ends in a `409` and is abandoned.

Do not run a checkpoint or a recovery after going back to such a release. It
cannot read an entry that this release wrote if its keys sort differently, nor
one that rejects an alias request, and a checkpoint of a registry with a rejected
request leaves it frozen without this command. If the change that was in flight
when it was rolled back is such an entry, that release also refuses every write.
Going forward again resolves all of these.

### Recover only into a named empty target

Choose a new valid `rear_` id, provide the checkpoint's exact `reaj_` stream,
sequence, and SHA-256 hash, and create the recovery. The service derives the
only permitted target name as `recovery:<recovery_id>` and refuses a nonempty
or differently bound Durable Object.

```sh
RECOVERY_ID="${RECOVERY_ID:?set a new rear_ id with 16 base32 characters}"
SOURCE_STREAM_ID="${SOURCE_STREAM_ID:?set exact checkpoint stream id}"
EXPECTED_SEQUENCE="${EXPECTED_SEQUENCE:?set exact checkpoint sequence}"
EXPECTED_HASH="${EXPECTED_HASH:?set exact checkpoint SHA-256}"
RECOVERY_REASON="${RECOVERY_REASON:?set reviewed drill reason}"
RECOVERY_START_KEY="${RECOVERY_START_KEY:?set one start idempotency key}"

jq -nc \
  --arg recovery_id "$RECOVERY_ID" \
  --arg stream "$SOURCE_STREAM_ID" \
  --argjson sequence "$EXPECTED_SEQUENCE" \
  --arg hash "$EXPECTED_HASH" \
  --arg reason "$RECOVERY_REASON" \
  --arg key "$RECOVERY_START_KEY" \
  '{recovery_id:$recovery_id,source_stream_id:$stream,
    expected_head:{sequence:$sequence,hash:$hash},reason:$reason,
    idempotency_key:$key}' |
  curl --fail-with-body --silent --show-error \
    -H "$ADMIN_AUTH" \
    -H "$RECOVERY_AUTH" \
    -H 'Content-Type: application/json' \
    --data-binary @- \
    "$RECOVERY_API" | jq .
```

The start response and every later status response expose the current opaque
`action_fence` as 64 lowercase hexadecimal characters. Drive the recovery from
one operator and issue only one action at a time. Each request must carry the
current fence; every successfully persisted action returns a different fence.
A 409 fence mismatch means the supplied fence is stale and nothing changed.

Advance one journal entry at a time. Preserve each generated request body
until its response is known. If the connection drops or the acknowledgement is
otherwise ambiguous, retry that byte-equivalent body before reading a newer
status or issuing another action. Only the immediately preceding identical
action can replay its durable result. The idempotency-key label is part of that
fenced request rather than a forever-reserved global key.

```sh
STEP=1
while :; do
  STATUS="$(curl --fail-with-body --silent --show-error \
    -H "$ADMIN_AUTH" \
    -H "$RECOVERY_AUTH" \
    "$RECOVERY_API/$RECOVERY_ID")" || break
  jq . <<<"$STATUS"
  jq -e '.failed == true' <<<"$STATUS" >/dev/null && break
  jq -e '.phase != "replay"' <<<"$STATUS" >/dev/null && break
  ACTION_FENCE="$(jq -er \
    '.action_fence | select(type == "string" and test("^[0-9a-f]{64}$"))' \
    <<<"$STATUS")" || break
  ADVANCE_KEY="${RECOVERY_ID}-advance-${STEP}"
  ADVANCE_BODY="$(jq -nc \
    --arg key "$ADVANCE_KEY" --arg fence "$ACTION_FENCE" \
    '{idempotency_key:$key,expected_action_fence:$fence}')"
  RESULT="$(curl --fail-with-body --silent --show-error \
      -H "$ADMIN_AUTH" \
      -H "$RECOVERY_AUTH" \
      -H 'Content-Type: application/json' \
      --data-binary "$ADVANCE_BODY" \
      "$RECOVERY_API/$RECOVERY_ID:advance")" || break
  jq . <<<"$RESULT"
  NEXT_ACTION_FENCE="$(jq -er \
    '.action_fence | select(type == "string" and test("^[0-9a-f]{64}$"))' \
    <<<"$RESULT")" || break
  test "$NEXT_ACTION_FENCE" != "$ACTION_FENCE" || break
  STEP=$((STEP + 1))
done
```

If `curl` exits without an authoritative HTTP response, do not regenerate
`ADVANCE_BODY`; retry exactly that saved body. A stored success returns its
already-rotated fence. A persisted deterministic failure likewise occupies the
immediate replay slot; its identical retry returns the same failure. An R2
unavailable error before local persistence leaves the fence unchanged.

Then repeat verification one page at a time until `sealed=true`. Verification
rebuilds derived state in bounded pages and checks the complete authority
digest and exact checkpoint fences. Apply the same lost-ack rule to
`VERIFY_BODY`.

```sh
STEP=1
while :; do
  STATUS="$(curl --fail-with-body --silent --show-error \
    -H "$ADMIN_AUTH" \
    -H "$RECOVERY_AUTH" \
    "$RECOVERY_API/$RECOVERY_ID")" || break
  jq . <<<"$STATUS"
  jq -e '.failed == true' <<<"$STATUS" >/dev/null && break
  jq -e '.sealed == true' <<<"$STATUS" >/dev/null && break
  ACTION_FENCE="$(jq -er \
    '.action_fence | select(type == "string" and test("^[0-9a-f]{64}$"))' \
    <<<"$STATUS")" || break
  VERIFY_KEY="${RECOVERY_ID}-verify-${STEP}"
  VERIFY_BODY="$(jq -nc \
    --arg key "$VERIFY_KEY" --arg fence "$ACTION_FENCE" \
    '{idempotency_key:$key,expected_action_fence:$fence}')"
  RESULT="$(curl --fail-with-body --silent --show-error \
      -H "$ADMIN_AUTH" \
      -H "$RECOVERY_AUTH" \
      -H 'Content-Type: application/json' \
      --data-binary "$VERIFY_BODY" \
      "$RECOVERY_API/$RECOVERY_ID:verify")" || break
  jq . <<<"$RESULT"
  jq -e '.failed == true' <<<"$RESULT" >/dev/null && break
  NEXT_ACTION_FENCE="$(jq -er \
    '.action_fence | select(type == "string" and test("^[0-9a-f]{64}$"))' \
    <<<"$RESULT")" || break
  test "$NEXT_ACTION_FENCE" != "$ACTION_FENCE" || break
  jq -e '.sealed == true' <<<"$RESULT" >/dev/null && break
  STEP=$((STEP + 1))
done
```

A legacy recovery whose status reports `action_fence: null` is readable for
diagnosis but cannot be advanced or verified; the action routes return 409.
Start a new recovery id rather than trying to upgrade that target in place.

Stop on any `failed`, `forked`, digest mismatch, gap, unexpected collision, or
nonempty-target response. Preserve the active object and all gates. A sealed
target is evidence for the drill only: there is no automatic cutover, no merge,
and no active-object selector. Production authority remains fixed to `global`.
Any future cutover requires a separately designed promotion protocol, incident
plan, and independent review.

## Operate periodic account backups

Before a pull-based drill, configure the drill cell with
`backup.validation.archiveOrigin: https://self.witwave.ai` (environment
`WITSELF_BACKUP_VALIDATION_ARCHIVE_ORIGIN`) and verify that value in its rendered
ConfigMap. The generated overlay field is `backup.validationArchiveOrigin`
under `apps.witselfServer`; the apps chart maps it into the server chart from
chart version 0.0.310. Roll cells first, then the control plane. A drill can take 20 minutes;
the curl below permits 1500 seconds. Each attempt receives a fresh single-use,
30-minute archive capability. Do not print the capability or archive URL query.

Periodic logical backups use the dedicated `witself-backups` R2 bucket and are
independent of cell-evacuation archives. Before activation:

1. Roll out the provider secret changes so every cell registration contains a
   distinct backup credential.
2. Enable `apps.witselfServer.backup.enabled` for source cells only after the
   referenced backup Secret contains `backup_token`. Provider-backed ESO cells
   use the extracted `witself-provision` Secret; Civo uses the additive
   `witself-backup` Secret so provisioning authority is never replaced.
3. Keep `apps.witselfServer.backup.validationEnabled=false` on serving cells.
   Enable it only on a registered, drained drill cell whose registry entry has
   `accepting=false` and no live account projections.
4. Create `witself-backups`, restrict its Worker/API access, and configure the
   multipart-abort and reviewed generation-retention rules. The initial
   development policy is 90-day expiration on `accounts/`, alongside the
   default seven-day incomplete-multipart abort rule. Do not lock the
   direct-write prefix: invalid completed objects must remain deletable for an
   exact-generation retry.
5. Leave the `CP_ACCOUNT_BACKUPS_ENABLED` Worker secret absent (or false) until
   one manual snapshot and one rollback-only drill have succeeded.

Fleet operations use the ordinary fleet bearer token:

```sh
CONTROL_PLANE="${WITSELF_CONTROL_PLANE_URL:?set control-plane URL}"
FLEET_TOKEN_FILE="${WITSELF_FLEET_TOKEN_FILE:?set fleet-token file}"
ACCOUNT_ID="${WITSELF_ACCOUNT_ID:?set account id}"
DRILL_CELL="${WITSELF_BACKUP_DRILL_CELL:?set accepting=false drill cell}"
FLEET_TOKEN="$(tr -d '\r\n' < "$FLEET_TOKEN_FILE")"

# The drill-cell infra profile must set backup_validation_target: true.
# Registration then atomically records that purpose and accepting=false.
curl --fail-with-body \
  -H "Authorization: Bearer ${FLEET_TOKEN}" \
  "${CONTROL_PLANE}/v1/cells" |
jq --arg name "$DRILL_CELL" '
  .cells[] |
  select(.name == $name) |
  {
    name,
    backup_validation_target,
    accepting,
    has_backup_token
  }'

# Inspect schedule/scan state, then inspect one account's immutable catalog.
curl --fail-with-body \
  -H "Authorization: Bearer ${FLEET_TOKEN}" \
  "${CONTROL_PLANE}/v1/backups/status"
curl --fail-with-body \
  -H "Authorization: Bearer ${FLEET_TOKEN}" \
  "${CONTROL_PLANE}/v1/backups/status?account_id=${ACCOUNT_ID}"

# Create one deterministic manual generation.
curl --fail-with-body -X POST \
  -H "Authorization: Bearer ${FLEET_TOKEN}" \
  -H "Content-Type: application/json" \
  --data "{\"account_id\":\"${ACCOUNT_ID}\"}" \
  "${CONTROL_PLANE}/v1/backups:run"
```

The call returns HTTP 202 `accepted` with the `backup_id` immediately; the
Durable Object alarm performs the export. Copy that id. If it returns HTTP 200
`busy`, use `current_backup_id`, the generation already in flight, instead.
Poll `GET /v1/backups/status?account_id=...` until that exact id appears in
the committed catalog. Inspect `current_job.status` for progress or failure
and `last_committed_at` for the latest committed timestamp; the timestamp
alone does not prove the selected generation committed. A repeat for an
already committed id returns HTTP 200 `committed`; a terminally failed id
returns HTTP 200 `failed`. A 502 is still possible in the sub-second window
while another operation is preparing its first durable job; repeating the
same call (same `scheduled_at`, or none within the same minute) is safe and
idempotent, so retry it instead of probing with new generations. Then run
the isolated rollback-only restore drill only after the selected id is
committed:

If no answer arrives within a minute, leave the command running: an older
control plane is running the drill inside this request.

```sh
BACKUP_ID="${WITSELF_BACKUP_ID:?set committed backup id}"
SENT_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

curl --fail-with-body -i -m 1800 -X POST \
  -H "Authorization: Bearer ${FLEET_TOKEN}" \
  -H "Content-Type: application/json" \
  --data "{\"account_id\":\"${ACCOUNT_ID}\",\"backup_id\":\"${BACKUP_ID}\",\"target_cell\":\"${DRILL_CELL}\",\"wait\":false}" \
  "${CONTROL_PLANE}/v1/backups:restore-drill"
```

An HTTP 202 carries `restore_drill.drill_id`, `restore_drill.driver: "alarm"`
and the `X-Witself-Restore-Drill-Driver` header. Copy the drill id: the drill
continues to a recorded outcome whatever the client does. Poll
`GET /v1/backups/status?account_id=${ACCOUNT_ID}` until
`account.restore_drill.state` is not `running`, at most 90 minutes from
`started_at`. A `failed` record with `finished_at: null` can still be followed
by the driver's own report within two more minutes. Confirm the record's
`drill_id` equals the 202's, then apply the precedence rule: a catalog
`validations` entry for this backup and target cell with
`validated_at >= restore_drill.started_at` means success regardless of the
record's state. Do not re-POST while the drill runs.

An HTTP 502 `restore drill could not be recorded` that carries
`X-Witself-Restore-Drill-ID` may still have been recorded: wait one minute,
then read the record. If its `drill_id` equals that header, follow it as above;
otherwise no drill was recorded for this attempt, so run the block again.
An HTTP 409
`asynchronous restore drill requires a target cell with backup validation protocol 2`
means the control plane did not confirm protocol 2 on the drill cell: the cell
does not run it, or its `/v1/version` did not answer while it was rolling or
slow. No drill was recorded. Run the block once more after a minute; if the
answer repeats, use the connected procedure below.

A completed drill answer without the `X-Witself-Restore-Drill-Driver` header
comes from a control plane older than this release: it ignored `wait`, ran
the drill inside this request and answered as the connected procedure does.
This is why the block also uses `-m 1800`. Pre-flight errors, including the
protocol refusal above, carry no driver header on the current control plane.

For the connected procedure, use the default framing:

```sh
BACKUP_ID="${WITSELF_BACKUP_ID:?set committed backup id}"
SENT_AT="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

curl --fail-with-body -i -m 1800 -X POST \
  -H "Authorization: Bearer ${FLEET_TOKEN}" \
  -H "Content-Type: application/json" \
  --data "{\"account_id\":\"${ACCOUNT_ID}\",\"backup_id\":\"${BACKUP_ID}\",\"target_cell\":\"${DRILL_CELL}\"}" \
  "${CONTROL_PLANE}/v1/backups:restore-drill"
```

Success returns `validated: true` and records `validated_at` plus the drill
cell in that exact backup's catalog entry. Confirm the account still has no row
in the drill database and that its live directory route is unchanged. A generic
2xx from the cell is not accepted as proof.

A drill whose record has no `driver` field runs inside the request that started
it, so keep it connected until the answer arrives: run it from a shell and
host that stay up for 30 minutes, keep `-m` at 1800 (the record's 30-minute
deadline), and do not interrupt it. An active client disconnect (Ctrl-C, a
closed terminal, or a shorter `-m`) cancels a request-driven drill in either
framing: any import already running on the drill cell is cancelled and rolled
back, and the record stays `running` until its 30-minute deadline and then
reads `failed` with `finished_at: null`. A longer `-m` can keep a drill running
after its record reads `failed`. Do not rely on a lost connection going
unnoticed by the control plane.

If the answer is lost or is not `validated: true`, do not re-POST while the
drill may still be running: poll
`GET /v1/backups/status?account_id=${ACCOUNT_ID}` until
`account.restore_drill.state` is not `running` (at most 30 minutes from the
record's `started_at` for a request-driven drill, or 90 minutes plus two
minutes for an alarm drill's final report); a POST meanwhile returns HTTP
409 with the current record. Then confirm that the record is this attempt's:
its `drill_id` equals the `X-Witself-Restore-Drill-ID` header when the answer
carried one (`-i` prints it); otherwise its `backup_id` and `target_cell` match
the request and its `started_at` is not earlier than `SENT_AT` (compare to the
second). An error answer without that header, or a record that fails both
tests, means this attempt recorded no drill: fix the cause and run the block
again. For a 502 with the drill-id header, wait one minute before checking the
record as described above. For this attempt's record, read its `state` and
`error`, then check the selected backup's catalog `validations` entry for the
target cell. An entry with `validated_at >= restore_drill.started_at` means
the drill succeeded regardless of the record's state. A failed record with
`finished_at: null` means the deadline rule applied, not that the driver
reported a failure. Start a new drill only after the record is no longer
`running` and the earlier `curl` has exited.

This connected block uses the default framing: a failure after the drill is
recorded returns a real HTTP 409 or 502 that `--fail-with-body` reports. The
opt-in `heartbeat: true` answers HTTP 200 after pre-flight, a newline every ten
seconds, then one terminal JSON object, so HTTP 200 alone proves nothing.
Request-driven drills (no `driver` field, or
`X-Witself-Restore-Drill-Driver: request`) need the client connected for the
whole drill. For them, the heartbeat keeps an intermediary that drops idle
connections from closing a silent request but does not make a disconnect safe.
Use it only behind such an intermediary, with no `Accept-Encoding` header.

After the manual path is healthy, activate the operator-controlled Worker
secret:

```sh
printf '%s' true |
  wrangler secret put CP_ACCOUNT_BACKUPS_ENABLED \
    --name witself-control-plane
```

Confirm `/v1/backups/status` reports `schedule.enabled=true`, then watch it
through at least one complete directory pass. A pass resumes from its cursor in
directory order across intervals, so a slot change never discards an unfinished
tail. `scan.pass_started_slot` identifies its starting interval; `scan.slot` is
the latest tick's interval. `scan.scanned`, `scan.accepted`, `scan.failed` and
`scan.failure_sample` reset only when a new pass starts. Scheduled dispatch uses
the Durable Object's asynchronous `/start` path: the tick records each immediate
acknowledgement while alarms execute exports and retries. `scan.accepted` counts
matching `accepted` or `committed` acknowledgements, not new completions;
`scan.failed` counts dispatches without acceptance, including `busy`, `failed`,
and invalid acknowledgements. A failed dispatch does not prove a failed backup:
the job may already be running or committed. Read the account's status and check
the selected backup id in its committed catalog. Inspect
`scan.previous_slot_terminal_failures` for accounts with a terminal failure
in the immediately preceding scheduled slot, and
`scan.previous_slot_status_unavailable` for accounts whose state could not be
read. These previous-slot counters reset when `scan.previous_slot` changes and
accumulate over pages read since the current slot began, before new dispatches;
they cover only those pages even when `scan.complete=true` finishes a pass that
spanned slots. Retry-in-progress is not a terminal failure. Failures from older
slots are not included in that counter.

Per-account `account.last_committed_at` is null until a verified catalog entry
exists. New entries retain `committed_at`; older entries use `verified_at` as
the best retained commit-time evidence. Fleet `stale_accounts` counts live
routed accounts (excluding pending/archived accounts) with a newest commit
strictly older than twice the configured interval. Accounts without a commit
become stale only when their earliest known current or failed job's
`scheduled_at` is strictly older than twice the interval. All accounts without
a commit also contribute to `never_committed_accounts`; that gauge alone never
pages. With no known job there is no overdue evidence.
`oldest_committed_age_seconds` is the maximum age of those accounts' newest
commits, or null when none has a commit. Authenticated live health discovery is
capped at 100 pages. Failed or incomplete health reads preserve HTTP 200 and
`schedule`/`scan`, with `health_available: false` and all live aggregates null.

The export watchdog aborts after 120 seconds without body bytes (including
waiting for response headers); each nonempty chunk resets that deadline.
A separate 60-minute ceiling bounds fetch and multipart transfer even with
progress. EOF stops the idle timer; the ceiling still bounds R2 completion.
Catalog `current_job.last_error`/`failures[].last_error` distinguish
`export_idle_timeout`, `export_overall_timeout`, and `connection_lost`.
The existing retry budget and backoff still apply. This does not extend the
edge/provider's own connection or invocation lifetime; cell streaming and
provider-compatible execution remain necessary.

The public `/metrics/probes` scrape reads the persisted scan and optional
versioned `config:account_backup_health_refresh:` records, using the effective
health and value-free pass fields. The scheduled pass reuses per-account
status reads from previous-slot failure accounting. When a completed pass rolls
into a new pass, the writer selects the previous pass's effective health once
and carries it through incomplete pages within the starting interval. A failed
overlay list or validation falls back to the previous scan-only snapshot.
Other page writes do not read overlays, and ordinary pages still write the scan
once. Once the
pass overruns, at most once per later slot it counts unreached `acct:` entries
using keys only and writes a snapshot before loading the next page. This adds
the count to progress `stale_accounts` and timestamps it with the current tick,
so a failed page load still leaves overdue evidence. `unreached_entries` is an
upper bound on unreached live accounts: it also includes pending, archived and
unrouted keys, and filtered keys already read after the last reached account.
The count stops after 100 lists of 1,000 keys; `unreached_capped=true` means the
retained partial count is no longer a guaranteed upper bound. An overrunning incomplete pass
contributes at least one. Unavailable progress publishes unavailable health.
Completion clears `unreached_entries` and publishes progress health, counting
every account first reached after the starting slot as stale once. The pass
records the first 16 stale or overdue account ids and their commit ages; more
than 16 sets `stale_ids_truncated`. Completed health initially uses the first
page's observation time for `computed_at` and age calculations.

Once a pass is complete with available health and a nonzero stale count, a later
tick in the same slot re-reads its recorded stale accounts if the list is complete
and not truncated. Reads use the configured concurrency. The scheduler waits at
most 120 seconds for the whole refresh and starts no further reads or writes
after that deadline. All reads must succeed before the scheduler writes the
health overlay: it recomputes stale status from the current account state without
carrying forward the pass's overdue flag. The oldest commit age is recomputed from those
reads, retained pass-time ages of still-stale accounts, and the pass-time maximum
for accounts not re-read. A recovered account's previous age no longer holds the
maximum up. `never_committed_accounts` remains the pass-time count. If those three
public aggregates match the effective current health, including a valid overlay,
there is no write and `computed_at` stays the same; otherwise it becomes the tick
time. `computed_at` is the time the snapshot's values were last established, not
the last time they were confirmed.

Before reading account statuses, the refresh captures the scan record's `slot`,
`pass_started_slot`, `updated_at`, `complete`, `cursor`, and `scanned`. The refresh
writes a randomly versioned record (never intentionally rewritten; KV has no
conditional put, so a visible key collision is retried a bounded number of times) at
`config:account_backup_health_refresh:<pass_started_slot>:<inverted_timestamp>:<random_version>`.
The pass timestamp is fixed-width RFC 3339 UTC. The version timestamp is
`String(253402300799999 - Date.parse(computed_at)).padStart(15, "0")`; canonical
UTC timestamps with four-digit years are supported. This fixed-width inversion
sorts newer records first within the pass prefix in KV's ascending key order.
The random version consists of 32 lowercase hex characters from 16 bytes
generated by `crypto.getRandomValues` for each observation. Its value is empty;
KV metadata contains `schema_version`, that `identity`, and the five projected
`health` fields. Each record expires after three days. The refresh never writes
the scan record or deliberately reuses an existing version key.

Readers make one KV list call for the current pass prefix with `limit: 32` and
select the lexicographically first valid matching key among those returned,
regardless of response iteration or write arrival order. The newest timestamp
wins; at equal timestamps, the lexicographically first random version wins
deterministically. Readers strictly validate the exact key format and encoded
timestamp against the metadata's schema, identity and health shapes, and use
its health only when all six identity fields match the scan exactly and its
`computed_at` is later than `scan.health.computed_at`. Invalid or mismatched
records are ignored without deletion. The newest-first order keeps newer
visible records in the first page even when a pass has more than 32 records.
KV list, like get, is eventually consistent; selection is limited to that
visible bounded page, not a globally consistent latest value.
Missing or ineligible records leave scan health unchanged. The pass writer
reads this overlay selection only at the completed-to-new-pass transition;
the carried effective snapshot preserves recovered health during the next
pass's incomplete pages.

Immediately before writing, the refresh repeats the same bounded list and
skips a write when a valid matching record has `computed_at` at or after the
tick time. Concurrent equal-time refreshes can publish distinct versions when
their pre-write checks miss each other; the tie rule then selects effective
health. A visible collision with the generated version key is never overwritten.
KV has no conditional put: cryptographic randomness and visible-key checks do
not provide atomic create-if-absent or a mathematical uniqueness guarantee.
An already-issued put cannot be cancelled and may finish after the deadline.
Its older timestamp key cannot overwrite or sort ahead of a newer timestamp's
record; an older pass's prefix cannot replace a current pass record.
Refreshes never change pass counters, cursors,
previous-slot counters, or overrun accounting. Ticks that advance a page or
finish a pass do not refresh.
Legacy records without the list and truncated lists wait for another pass.
Failed status reads or a timeout before the write preserve the entire health
snapshot until a later eligible tick. The authenticated fleet route merges the
overlay into its scan projection through the same helper; its separate live
age-based health is unchanged.

Gauges prefixed `witself_control_plane_account_backup_` are `enabled`,
`interval_seconds`, `health_available`, `health_age_seconds`, `stale_accounts`,
`never_committed_accounts`, and `oldest_committed_age_seconds`. Valid pass records
also expose `pass_started_timestamp_seconds` (Unix seconds),
`pass_scanned_accounts`, `pass_failed_accounts`, `pass_complete` (0 or 1), and
`unreached_entries`. Invalid pass records omit these five gauges. The commit-age gauge
is the computed commit age (zero when no commits exist); snapshot age measures
time since `computed_at`. Missing or incomplete health evidence sets availability
to zero and omits aggregate counts. Disabled schedules expose enabled/availability
only. A failed five-second scan KV read returns HTTP 503 and is covered by
existing scrape availability alerts. The overlay list has its own bound and is
failure-isolated: a failed list or only malformed, mismatched, or non-newer
records preserves the scan health.

With uptime-probe scraping and founder-open-plane rules enabled,
`WitselfAccountBackupStale` pages after five minutes of overdue backup evidence.
An overrunning pass therefore pages at critical about 10 minutes after its
interval ends: up to one five-minute tick plus the rule's `for: 5m`. At the default
one-day interval this is the interval plus up to about 10 minutes, even for
accounts the scheduler has never reached.
After a previously stale account commits, the health snapshot can reflect recovery
within one five-minute scheduler tick when the completed pass has available
health and an untruncated list of at most 16 stale accounts, every re-read
succeeds within the refresh deadline, the scan identity remains unchanged, and
the tick does not advance or finish a pass. Other stale accounts can keep the
alert firing. The alert expression and its `for: 5m` duration are unchanged.
`WitselfAccountBackupHealthUnavailable` pages after five minutes of availability
zero or snapshot age greater than three configured intervals. For old snapshots,
inspect scan cursor progress and the scheduler; do not infer fresh health from
old counts. These metrics contain no account ids, backup ids, object paths, or
error text.

`WitselfRestoreDrillStale` pages at warning after no restore drill has validated
a committed account backup for more than eight days, sustained for 30 minutes.
Run the drill block in this section on any account with a committed backup.
`WitselfRestoreDrillFailed` pages at warning when the most recent finished drill
failed, sustained for ten minutes without a later finish. Read
`account.restore_drill` and the catalog `validations` for the last drill, then run
the drill once more. Both rules bridge scrape gaps of less than one hour and
require periodic backups to be enabled. Neither alert can fire before the first
drill recorded after the deploy; a staleness alert also needs a recorded
validated finish. Deleting `config:restore_drill_freshness` removes future
evidence; both alerts go silent after their retained one-hour scrape history
expires and stay silent until the next drill supplies the relevant evidence.
A request-driven drill whose finish report is lost does not refresh the
freshness summary, even when its catalog receipt exists. A drill that never
reports a finish is not recorded as failed in the summary; the staleness alert
covers the lack of validation only when an earlier validated finish is recorded.

Weekly scheduled restore drills ship off by default. Activate them only with
the founder's go, after the freshness signal has recorded a validated drill and
the backup-cell load is accepted: two drills at or under 160 MiB, or an explicit
founder exception. Configure the operator secrets in this order:
`CP_RESTORE_DRILLS_TARGET_CELL=civo-sandbox-use1-backup` first; then, if the
defaults are unsuitable, `CP_RESTORE_DRILLS_WEEKDAY` (0–6, default 3) and
`CP_RESTORE_DRILLS_START_HOUR_UTC` (1–18, default 16); finally
`CP_RESTORE_DRILLS_ENABLED=true`. Keep all four settings out of the committed
Worker configuration. The existing `CP_PUBLIC_ORIGIN` must be an exact HTTPS
origin without a trailing slash. The registered target must remain
`accepting=false`, `backup_validation_target=true` and free of live projections.

The default window is Wednesday 16:00–20:00Z. Hold every train, control-plane
deploy and move from the window start until 92 minutes after the window ends:
16:00–21:32Z for the default. The scheduler waits for the current periodic
backup pass to complete, for the freshness summary to have no running drill,
and for an eligible account with no lifecycle operation or active export. It
examines at most three accounts per tick in a stable weekly rotation and always requires
an alarm-driven drill. A complete scan clears the backup guard only when its
`pass_started_slot ?? slot` matches the slot calculated with the same
`backupJobIdentity` helper, interval and `scheduledTime` as the backup tick.
A stale or unavailable scan, or a failed or rejected backup tick, holds the
schedule at `pending`/`backup_scan_incomplete`. If a candidate already has a
running drill, the tick holds at `pending`/`drill_running`, preserves the
rotation and starts no other account, even if freshness has not yet caught
up. Immediately before begin, the scheduler checks the current clock; at or
after the window end it writes `pending`/`window_closed` without starting.
Before starting any manual drill, including the release chain's drill, wait until
`witself_control_plane_account_backup_restore_drill_running` is 0. An absent or
unavailable gauge is not zero; establish that no drill is running before
proceeding. KV has no compare-and-set, so these guards are not a fleet-wide
lock against overlapping ticks or manual starts.

Read the schedule without printing its account or backup ids:

```sh
curl --fail-with-body \
  -H "Authorization: Bearer ${FLEET_TOKEN}" \
  "${CONTROL_PLANE}/v1/backups/status" |
jq '.restore_drill_schedule | if . == null then null else {state, reason, window_start, drill_id} end'
```

The field is absent while disabled or when the status request supplies
`account_id`; an enabled but unavailable fleet schedule is null. `started`
acknowledges only the start: follow the matching drill id in
the account record and catalog `validations` to prove validation, and check
that the freshness gauges advance. A `starting` record without a saved outcome
becomes `start_unconfirmed` on the next tick and is not retried that window.
Every post-begin outcome write, including its retry, first re-reads the
schedule. If the same window already has a final state, that record is kept
and the tick logs `restore-drill-schedule: state=<stored state> reason=kept`.
A busy outcome preserves the rotation seen by that re-read rather than
moving it backwards.
See [scheduled restore drills](backup-and-recovery.md#scheduled-restore-drills-off-by-default)
for every state and reason. To turn scheduling off, set
`CP_RESTORE_DRILLS_ENABLED` to `false` or delete that secret. A running drill
still finishes through its own alarm.

For an over-capacity fleet, raise `CP_ACCOUNT_BACKUPS_PAGE_SIZE` only with the
founder's go. The maximum is 20: at one page per five-minute tick, that is 5,760
directory entries per day, with pending, archived and unrouted entries also
consuming page slots. An overrun that persists while `pass_scanned_accounts`
does not move points at a stuck cursor. Delete `config:account_backup_scan` to
reset it; the next tick starts a new pass, and health reads unavailable until
that pass completes or publishes an available overrun snapshot.
`pass_failed_accounts` exposes the recorded pass's `scan.failed`, so a value
above zero for several passes points at accounts whose dispatch is not accepted.
Inspect `scan.failure_sample` and per-account status to distinguish a busy
generation, terminal job failure, or missing/invalid acknowledgement; the gauge
alone does not prove a backup failed. Conversely, zero means every recorded
dispatch was accepted, not that every export has committed. No rule pages on
that gauge yet; an account reached but rejected before its Durable Object
saves a job may still have no age-based stale evidence.

Set the secret to `false` (or delete
it, since absence is disabled) to stop future periodic scans. Do not
enable the schedule when the backup bucket, credential rollout, or drill-cell
is incomplete. Provider PostgreSQL PITR remains required.

## Bring archived accounts back onto a new cell

`witself-infra up -restore-archives` closes the loop: after the new cell
registers, it asks the control plane to restore each archive eligible for that
cell under the archive's placement policy (or the legacy same-region rule).
For a live account, the import preserves its credentials and portable data and
then removes the system suspension.

```sh
witself-infra up -restore-archives \
  -account-alias sandbox -aws-profile witwave-sandbox \
  -backend s3 -cloud aws -region us-west-2 -role dev \
  -control-plane https://self.witwave.ai \
  -fleet-token-file ~/.witself/tokens/fleet.token \
  ...  # the full up flag set
```

One line per account: `restored acc_… onto <cell>`. The loop ends with
`<cell>: N accounts restored from Cloudflare R2`. If no archive is eligible
for that cell, the up completes normally — a fresh cell with no eligible
archives is not an error.

A validated archive whose manifest status is `closed` remains the canonical
recovery artifact. A restore or replay may discover that status while importing
the archive's tombstone, but it retains both the R2 object and
`archived:<account>` discovery pointer and never publishes a live `acct:`
route. Once the pointer records `status: closed`, placement reports it as
retained rather than pending work. Cell teardown therefore cannot hide the only
portable copy of a closed account.

Placement-policy `allowed_regions` and `allowed_channels` lists are hard
eligibility filters (as is `allowed_clouds`); an empty list leaves that axis
unpinned. The corresponding `preferred_*` lists rank eligible cells in their
declared order but do not make an unlisted value ineligible. The control plane
compares cloud preference, then region preference, then channel preference,
then favors the less-loaded cell and uses cell name as a deterministic tie
breaker.

Archives created before placement policies use the legacy same-region guard:
`region_code` is compared when both archive and cell have one, otherwise their
provider region strings must match. An explicit `all_regions: true` restore
(the placement runner's `restore_any_region` option) bypasses only that legacy
guard. It does not override any policy's hard `allowed_*` filters.

If restore fails mid-flight (one account errors, or the cell endpoint is not
ready yet), the up command exits with the failure detail. Fix the reported
condition and re-run `up -restore-archives`. The account lifecycle Durable
Object resumes the same operation and evacuation id; already acknowledged
steps short-circuit. The Worker's `restore:<cell>` KV entry is a progress
projection, not lifecycle authority.

A deterministic gzip, tar, manifest, or checksum failure quarantines only that
exact archive identity. The control plane releases any exact target
reservation, retains the `archived:<account>` pointer and R2 object as recovery
evidence, and does not publish a live route. Repeating the same restore fails
fast without rereading or reserving it, so one corrupt archive cannot wedge the
placement queue. A transient R2/body-stream failure remains retryable and is
never quarantine evidence. To recover later, replace the archived projection
with a newly validated archive identity through a separately reviewed recovery
workflow; do not delete or rewrite the quarantined object in place.

### Directory routing after a same-name re-endpoint

For an endpoint change under the same fleet registry cell name, the public
`GET /v1/directory/<account>` route reads the current `cell:<name>` HTTPS
endpoint and region fields. Resend-verification also resolves the current
registry endpoint. Once this Worker change ships, rewriting each
`acct:<account>` row after a re-endpoint is no longer required for clients or
resend-verification, but remains recommended so the stored fallback is not
stale.

The registry's region fields win whenever present, including empty strings;
only absent or null fields retain the account's stored region hints. The cell
coordinator uses empty strings as defaults for these fields. A missing cell
row or invalid HTTPS endpoint leaves the directory's entire stored account
route unchanged and makes resend-verification use the stored account endpoint.
Directory registry reads and public responses use a 60-second cache window,
subject to KV propagation.

### Cell identity after a same-name re-endpoint

The account row's `cell_registration_id` and `epoch` remain unchanged even if
the registry's `registration_id` differs: an endpoint refresh is not proof that
the account was placed on a replacement cell instance. Preserve that fence;
use the restore lifecycle above when placement on another instance is needed.

## Diagnose an interrupted restore or source finalization

For evacuation export, use `wrangler tail` on the control-plane Worker to observe
these fixed-format lines (no object key, ETag, endpoint or credential):

```text
account lifecycle export for <account_id> streamed attempt=<n> bytes=<size> ms=<ms>
account lifecycle export for <account_id> verified attempt=<n> bytes=<size> ms=<ms>
account lifecycle export for <account_id> aborted reason=stream_attempts_exhausted
account lifecycle export for <account_id> aborted reason=verify_attempts_exhausted
```

`streamed` confirms the durable stream checkpoint; `verified` is emitted only
after archive authority is saved. An exhausted budget aborts and reactivates the
account on the source. If a cut consumer leaves its cell-side evacuation export
running, the next export waits on that transaction's account row lock without
headers. After 120 seconds the watchdog raises `export_idle_timeout`; abort
needs the same row and its request times out after 15 seconds. The operation
remains `abort_requested`, retried every 60 seconds until the earlier export ends
and source reactivation is acknowledged. When the consumer's connection closes,
the cell ends the export at once. If the connection stays open but stops draining,
the cell ends the export when a single write or flush fails to finish within
150 seconds, releasing the snapshot and account row lock. A lingering export
therefore delays the next export or abort by about 150 seconds at most after its
writes stop draining. Each write call carries up to about 64 KiB of compressed
archive and must finish within 150 seconds, so a reader slower than about
440 bytes per second is cut. A slow database read between writes does not count.
Use `GET /v1/directory/ID` to determine the routed outcome; a client timeout alone
does not prove failure. The existing alarm failure line may include upstream error
details; handle it as sensitive operator diagnostics, unlike the new timing lines.

For protocol-3 import, inspect pending rows (`attempts`/`retryable`) from
`witself-admin cells restore`, and the cell's value-free start and finish stderr
lines (`account_id`, `cell`, `evacuation_id`, `outcome`, `duration`). A busy pending
row means another driver owns the lifecycle fence. Read status without competing for that fence:

```sh
witself-admin placement lifecycle --account-id ACCOUNT_ID
```

- **Running:** `driver active`. During export, `revision` advances at stream
  start, stream completion and verify start. `export_job` shows the stream and
  verify attempt counters, with a budget of three attempts each. An unchanged
  revision with `driver_active:false` and no alarm is the signal worth
  investigating.
- **Waiting:** the import job shows `next alarm action wait` with `retry at` in
  the future. Backoff runs up to 30 minutes, or six hours after exhaustion or a
  permanent error; revision does not change during the wait.
- **Nothing is driving:** an operation exists, driver is idle, and alarm is `-`
  or more than two minutes in the past. Re-drive with the applicable move verb.
- **Needs operator:** the `attention` row reports `needs operator`.
- **Not visible here:** a non-import phase failing on every alarm retains
  `last error -` and re-arms the alarm. Only `wrangler tail` shows that failure.

In `wrangler tail`, `pending:` carries fixed `last_error` text; `failed:` carries
raw exception text, may contain upstream detail, and must not be pasted into
tickets. The status table's `evacuation` value supplies `$2` in the existing
`pg_locks` query below. Poll no faster than every five seconds. Deploy the
control plane before using the new CLI route.

Observe the import owner without acquiring its lock (bind `$1` to account and
`$2` to evacuation):

```sql
WITH k AS (
  SELECT hashtextextended(current_database() || ':witself:account-import:v1:' || $1 || ':' || $2, 0) AS key
)
SELECT l.pid FROM pg_locks l, k
WHERE l.locktype = 'advisory' AND l.granted
  AND l.database = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND l.classid = ((k.key >> 32) & 4294967295)::oid
  AND l.objid = (k.key & 4294967295)::oid AND l.objsubid = 1;
```

For an independently confirmed stuck owner, an operator-approved recovery may
use `SELECT pg_terminate_backend(<confirmed_pid>)`; this rolls back uncommitted
import work and releases session ownership. Retain the archive, confirm status
is absent, then re-run `cells restore` for a fresh download. Do not terminate a
backend based on an unverified or stale PID.

Successful restore no longer requires normal-path SQL cleanup on a losing
source cell. After the target import and resume are acknowledged and the target
route becomes authoritative, the account lifecycle coordinator calls
`:finalize-evacuation` on the original source with the exact account and
evacuation id. The source deletes the portable account rows transactionally
only when that row still has the matching `source` role and evacuation id, and
then records an idempotent finalization receipt. A retry with that same id
returns the receipt; a stale id, a different account, or a restored `target`
row cannot authorize deletion. A same-cell restore promotes the source row to
the target role without purging it.

If a restore or finalization reports an ambiguous outcome:

1. Stop cell teardown and retain both source databases and the R2 object.
2. Record the account id, evacuation id, source and target cell names, and
   their registration ids from the lifecycle/control-plane logs.
3. Check the public directory without changing it:

   ```sh
   curl https://self.witwave.ai/v1/directory/<account-id>
   ```

4. Confirm whether the target cell acknowledges the exact evacuation id and
   whether the source has an exact finalization receipt. Treat a stale
   `restoring:` or `restore:<cell>` KV record as a projection to reconcile, not
   proof that import or deletion committed.
5. After fixing reachability or version skew, retry the same restore/drain
   workflow so the Durable Object resumes its recorded phase.

Rows still visible on the old source after the directory points at the target
are not, by themselves, permission to delete anything. Do not manually import
the archive, issue ad hoc SQL deletes, remove `acct:` or `archived:` keys, or
delete the R2 object while lifecycle state is ambiguous. Escalate with the
captured ids and logs if exact acknowledgements disagree; direct database work
requires a separately reviewed recovery plan and backups.

## Founder open-plane monitoring

The monitoring capability is default-off. Roll it out in three ordered GitOps
changes. Cross-parent sync waves do not order the platform and apps children,
so never combine stack installation, application discovery, and alert routing
in one parent commit.

1. Verify the target node's allocatable CPU, memory, and storage class can hold
   the bounded requests plus rolling workload surge. Verify the selected
   storage class and retain the exact chart-package digest plus the six pinned
   multi-architecture image-index digests. The Argo Application annotation
   records the reviewed chart SHA-256 but does not enforce package bytes:
   immediately before sync, fetch the exact declared repository/name/version
   and independently match the reviewed package hash. Independently resolve
   each declared image tag and require it to match the committed digest before
   activation; retain those checks without image registry credentials or
   private configuration.
2. In the first GitOps change, enable only `platform.monitoring`; keep
   `platform.monitoring.alerting.enabled`, both Witself ServiceMonitors, and
   both metrics NetworkPolicy peers disabled. Wait for the child Argo
   Application, CRDs, Prometheus, null-routed Alertmanager, PVCs, kubelet
   target, and kube-state-metrics target to become Healthy. Confirm no Witself
   alert rule or external receiver route exists, Prometheus and Alertmanager
   remain ClusterIP-only, Alertmanager ingress is limited to Prometheus and its
   config reloader, AlertmanagerConfig discovery is release- and
   monitoring-namespace-scoped, and Grafana and node exporter are absent.
3. In the second GitOps change, enable both Witself ServiceMonitors with label
   `release: witself-monitoring`. Set each server and worker `metricsFrom` peer
   to the conjunction of namespace label
   `kubernetes.io/metadata.name: monitoring` and pod label
   `app.kubernetes.io/name: prometheus`. Wait for server, worker, kubelet, and
   kube-state-metrics targets and every required schema-91 gauge to remain up
   across multiple scrape intervals. Do not enable alerting while a target is
   absent or stale; absence rules deliberately fail closed.
4. Pre-create the immutable receiver Secrets. Do not print, commit, or pass
   their values in argv.

   - **Incident receiver.** With `platform.monitoring.receiver.kind: pagerduty`
     the selected key holds only the PagerDuty Events API v2 integration
     (routing) key, which Alertmanager reads through `routing_key_file`;
     firing maps to trigger, resolved maps to resolve, and the alert `severity`
     label is carried through. With the default `kind: webhook` the key holds a
     full HTTPS URL read through `url_file` instead.
   - **Dead-man heartbeat.** Set `platform.monitoring.receiverDeadman` to a
     second immutable Secret holding the heartbeat endpoint URL. The
     always-firing `WitselfWatchdog` alert is routed there and nowhere else;
     it deliberately carries no `witself_alert` label, so it never opens an
     incident. Configure that external monitor (PagerDuty's free tier has no
     native dead-man, so use Dead Man's Snitch, healthchecks.io, or equivalent)
     to page the same PagerDuty service when a check-in is missed. The route
     flushes every minute and repeats every four, which lands the heartbeat on
     an exact five-minute beat: Alertmanager sends on the first flush tick
     where the last send is older than the repeat interval. Set the monitor's
     missed-check-in window to roughly fifteen minutes — three beats of margin,
     which tolerates a normal Alertmanager restart without flapping. Two traps
     to avoid when changing these numbers: never set the repeat interval equal
     to the group interval, because the flush tick gates the repeat check and
     the beat silently halves; and keep the group interval small, because a
     failed delivery is only retried on the next tick, so a coarse tick turns
     one transient 5xx into a missed window.
     Leaving `receiverDeadman.secretName` empty omits the route, the receiver,
     and the mount entirely.

   In the third GitOps change, set the immutable Secret names/keys and enable
   `platform.monitoring.alerting.enabled`. Wait for the exact null-root plus
   `witself_alert=true` incident route, the `witself_watchdog=true` dead-man
   route, and the enabled subset of the committed bounded incident rules to
   converge. Four collector rules and five sealed-plane rules have separate
   default-off gates; `WitselfWatchdog` is the separate heartbeat rule.
   Confirm zero
   `prometheus_rule_evaluation_failures_total`, the schema-91 logical storage
   gauges are present, and PostgreSQL PVC capacity/available metrics match the
   live claim. Treat missing PVC metrics as a blocker, not zero utilization.
5. Run the synthetic canary only with explicit mutation authorization:

   ```sh
   scripts/run-monitoring-alert-canary.sh \
     --context witself-civo-sandbox-use1-serving \
     --cell civo-sandbox-use1-serving \
     --out /private/monitoring-acceptance.json \
     --apply
   ```

   The command creates one fixed value-free rule, observes it firing in the
   private Alertmanager, holds it past the external route's 30-second group
   wait, atomically changes the owned rule to false, holds the resolved state
   past the five-minute group interval, deletes only the exact UID, and
   atomically publishes a mode-0600 sanitized value-free artifact. A create response loss
   leaves the fixed rule for explicit operator reconciliation; do not rerun or
   delete it by name. The command does not inspect or claim external delivery.
   Retain separate access-controlled receiver evidence for the firing and
   resolved notifications before closing any production gate. Separately prove
   the dead-man: confirm the heartbeat monitor is checking in on the five-minute
   `WitselfWatchdog` cadence, then stop the heartbeat (silence the Watchdog or
   pause Alertmanager delivery) and confirm the external monitor pages once its
   window lapses. Restore delivery and confirm the monitor returns to healthy.
   Retain that evidence too; an incident path that pages only while the cluster
   is alive is not a dead-man.
6. Observe normal rules and storage growth for the declared acceptance window.
   Update the canonical feature-status catalog only in a later evidence PR.

The hydration rules ship with the platform chart's existing alerting gate.
First roll the server/client release and confirm self-digest counters and
histograms on the serving cell after authenticated reads; then roll the rules
through a separate cell-GitOps PR. No hydration metric-absence rule is present.
The error threshold (>5% over five minutes, >0.05 reads/second, for ten minutes)
and latency threshold (five-minute p95 >1.5 seconds for ten minutes) are
provisional and need a serving-cell baseline. The traffic floor may suppress
error alerts on a quiet cell. Retain separate firing/resolved receiver evidence before
closing live hydration alert acceptance; local promtool success alone does
not provide that evidence.

| Hydration alert | First diagnostic step |
| --- | --- |
| `WitselfSelfDigestErrorRatioHigh` | Compare `witself_self_digest_reads_total` rates by closed `surface` and `result`; check authentication/refusal behavior and self-loader/database health. Failures include 4xx and 5xx; metrics contain no error text or tenant identity. |
| `WitselfSelfDigestSlow` | Inspect `witself_self_digest_read_duration_seconds_bucket` by surface and compare server/database latency. The histogram ends at the server and cannot measure client network or hook deadlines. |

The dashboard recording rule `witself:self_digest_elision_ratio:rate5m` divides
the summed five-minute rates of reads with `elided="true"` by the summed rates
of all reads, across surfaces and results. Elision is expected when a digest
exceeds the hydration byte budget, so this share has no alert. When both sums
are present and the total read rate is zero, the ratio is NaN; absent series
can leave it without a sample. Compare it with the
`witself_self_digest_elided_entries` histogram for known omissions: the histogram
counts digest byte trimming plus exact store-selection omissions only when
`include_counts=true`. Count-disabled pagination hints still set `elided=true`,
but their unknown omitted-entry counts are excluded from the histogram; zero
does not prove a complete digest.

For client-only failures, run `witself integration status --runtime codex` or
`--runtime claude-code` on the affected machine. Its recent value-free ledger
summary covers attempts, injections, failures, p95 latency, and elision; no
recent ledger is unknown rather than healthy. Optional runtime-acceptance
`hydration` evidence covers only `prepared_at..verified_at`, with maximum
latency and output-rejection counts. Inspect `timeout`, `self_error`,
`binding_mismatch`, `recall_degraded`, `output_rejected`, and `config_error`
outcomes without copying prompts, contexts, tokens, or error text. The ledger
is not scraped and does not establish which acceptance stage received
context. Scheduling the authenticated `~/.witself/mra-claude-code.sh` and
`~/.witself/mra-codex.sh` legs remains Claude-driven operator work; no cron,
launchd, or CI job is added here. Cursor and Grok legs remain Scott's runtimes.
Freshness/staleness alerts and live provider regression evidence remain open.

The [container OOM rules](observability-and-operations.md#container-oom-alerts)
raise warning alerts on the existing incident route. They aggregate away pod
identity, so first find the restarted pod. They currently cover only
`civo-sandbox-use1-serving`; production monitoring is disabled and the backup
cell runs no Prometheus. Each alert fires at the first evaluation that sees the
restart and normally remains active for about 35 minutes: the 30-minute restart
window plus `keep_firing_for: 5m`. If the pod is deleted (by an operator, a
release roll or Argo sync replacing pods, or a node drain), or the container
restarts for another reason, the alert resolves about five minutes later; a
resolve does not mean the memory problem is fixed. A scrape gap or
kube-state-metrics replacement shorter than five minutes does not resolve it;
an outage longer than five minutes inside the window can cause a resolve
followed by another trigger.

| Alert | First diagnostic step |
| --- | --- |
| `WitselfServerOOMKilled` | Find the pod with `kubectl -n witself get pods -l app.kubernetes.io/name=witself-server` and its RESTARTS column, or query `kube_pod_container_status_last_terminated_reason{namespace="witself",container="witself-server",reason="OOMKilled"}`. Inspect `kubectl -n witself get pod <pod> -o jsonpath='{.status.containerStatuses[*].restartCount} {.status.containerStatuses[*].lastState.terminated.reason}'`, then `kubectl -n witself logs <pod> -c witself-server --previous`; use `kubectl describe node` to check memory pressure and a node-wide kill. Check whether a backup export, backup validation, or account import or export was running. A kill during backup validation or an evacuation import loses the in-memory job, which then reads `absent`; the control plane starts the drill or import again within its retry policy (see [API routes](api-routes.md)). Repeated kills on the same archive need the planned memory-bounded import and validation work, not another restart. |
| `WitselfWorkerOOMKilled` | Find the pod with `kubectl -n witself get pods -l app.kubernetes.io/name=witself-worker` and its RESTARTS column, or query `kube_pod_container_status_last_terminated_reason{namespace="witself",container="witself-worker",reason="OOMKilled"}`. Inspect `kubectl -n witself get pod <pod> -o jsonpath='{.status.containerStatuses[*].restartCount} {.status.containerStatuses[*].lastState.terminated.reason}'`, then `kubectl -n witself logs <pod> -c witself-worker --previous`; use `kubectl describe node` to check memory pressure and a node-wide kill. |
| `WitselfArgoCDControllerOOMKilled` | Check `kubectl -n argocd get pod argocd-application-controller-0 -o jsonpath='{.status.containerStatuses[*].restartCount} {.status.containerStatuses[*].lastState.terminated.reason}'`, then `kubectl -n argocd logs argocd-application-controller-0 -c application-controller --previous`. Check whether the witself-infra limit is applied with `kubectl -n argocd get pod argocd-application-controller-0 -o jsonpath='{.spec.containers[0].resources.limits.memory}'` (the value comes from `argocdReleaseValues` in `infra/pulumi/internal/cell/aws_argocd.go`, shared by every provider). If it prints nothing, `witself-infra up` has not applied the limit yet and the kill was node-level; check `kubectl describe node` for memory pressure. Compare current use with `kubectl -n argocd top pod argocd-application-controller-0 --containers`. Applying or raising the limit is a `witself-infra up`, which is a founder checkpoint. A kubelet eviction recreates the pod with restart count 0 and does not raise this alert. |

<a id="collector-alert-enablement"></a>

Enable the four identity-capacity and audit-append alerts through the cell's
catalog switch `collector_alerts`; see
[.gitops/cells/catalog.yaml](../.gitops/cells/catalog.yaml) for the current state.

1. Obtain the founder's go.
2. Port-forward the cell's Prometheus:

   ```sh
   kubectl -n monitoring port-forward svc/prometheus-operated 9090:9090
   ```

   Run each read with
   `curl -sG http://127.0.0.1:9090/api/v1/query --data-urlencode 'query=<QUERY>'`.
   All must be as expected:

   - **Q1:** `witself_identity_capacity_metrics_up` returns one series per
     server pod, each 1.
   - **Q2:** `count by (container) (witself_audit_append_metrics_up)` returns
     exactly two series, `container="witself-server"` and
     `container="witself-worker"`. Then `min(witself_audit_append_metrics_up)`
     is 1. Then
     `count((witself_up or witself_worker_up) unless on (namespace, pod, container) witself_audit_append_metrics_up)`
     returns no samples.
   - **Q3:** For each of `WitselfIdentityCapacityMetricsUnavailable`,
     `WitselfAuditAppendMetricsUnavailable`, and `WitselfAuditAppendFailures`,
     copy the rule's `expr` from
     [.gitops/charts/platform/files/founder-open-plane.rules.yaml](../.gitops/charts/platform/files/founder-open-plane.rules.yaml)
     and run it. Each returns no samples.
   - **Q4:** Record `max(witself_identity_capacity_accounts_at_limit)`. Any
     value is fine, because the rule never pages.
3. One reviewed PR sets the cell's catalog switch `collector_alerts: true`
   and runs `make gitops-cell-values`.
4. Rollback is reverting that PR. For an immediate stop, add an Alertmanager
   silence on `service="identity"` or `service="audit"`.

Existing alert routing and other rules are independent of this gate.

`witself_identity_capacity_accounts_at_limit` counts only elective capacity:
finite caps above the structural baseline of one root operator, one realm,
and zero seeded agents per realm. Caps at or below those minimums remain in
`accounts_measured` but contribute neither to `accounts_at_limit` nor to
`accounts_near_limit` (80 percent of the total cap), nor to
`min_headroom_ratio`; headroom is 1 when no eligible finite caps exist.
Thus Personal's 1/1 operator and realm limits do not alert, while Professional's
3/3 operator seats raise the informational `WitselfIdentityCapacityAtLimit`
after 30 minutes, which never reaches PagerDuty. Unlimited accounts contribute
only to `accounts_unlimited`. This measures saturation, not attempted or
rejected growth. Follow the [enablement procedure above](#collector-alert-enablement)
to enable `collectorAlerts`.

First diagnostics once these collector alerts are enabled:

| Alert | First diagnostic step |
| --- | --- |
| `WitselfIdentityCapacityMetricsUnavailable` | Check the server scrape target and `witself_identity_capacity_metrics_up`; if the target is healthy but the collector is 0, inspect database reachability and the read-only query's two-second timeout. Error text is intentionally absent from metrics. |
| `WitselfIdentityCapacityAtLimit` | Informational: severity `info` and no `witself_alert`, so it never reaches PagerDuty. To see it, run `kubectl -n monitoring port-forward svc/prometheus-operated 9090:9090` and query `ALERTS{alertname="WitselfIdentityCapacityAtLimit"}`, or run `kubectl -n monitoring port-forward svc/alertmanager-operated 9093:9093` and read `http://127.0.0.1:9093/api/v2/alerts?filter=alertname%3D%22WitselfIdentityCapacityAtLimit%22`. Compare `witself_identity_capacity_accounts_at_limit` and `witself_identity_capacity_min_headroom_ratio` by the closed `dimension` label to identify which elective realm, agent-per-realm, or operator-seat caps are saturated. Use authenticated plan/count reads before changing limits; the scrape contains no account identity. |
| `WitselfAuditAppendMetricsUnavailable` | Every server and worker replica must expose a healthy collector: compare `witself_up` and `witself_worker_up` with `witself_audit_append_metrics_up` on `namespace`, `pod`, and `container`. A missing collector from any replica, absence of either role's collectors, or any collector value below 1 fires the alert. Verify each process-local audit failure reader is wired and succeeding. |
| `WitselfAuditAppendFailures` | Compare ten-minute increases in the server's `witself_audit_append_total{result="error",reason="error"}` and both server and worker `witself_audit_append_tx_failures_total` series, then inspect database insert failures in protected process logs. Nonzero counters without the same series in the ten-minutes-ago view also alert, covering startup failures before the first scrape; this can conservatively repeat an alert after a scrape gap. Both counters reset on process restart; a standalone insert failure can affect both, while input-validation errors are excluded from the transaction counter. A successful worker batch can still contain an earlier rolled-back audit failure, so its generic job-failure counter alone is insufficient. |

Rollback alert routing first by setting `platform.monitoring.alerting.enabled`
false, then roll back the ServiceMonitor/NetworkPolicy change. After the child
Application has synchronized once, do **not** use
`platform.monitoring.enabled=false` as rollback: the Argo finalizer owns the
stack and flag removal can cascade resource deletion. Keep the Application
enabled and forward-fix it. Stack/PVC teardown is a separate destructive
procedure after retained evidence has been exported and the incident owner has
approved deletion. A one-node cluster loss can also remove this alerting plane,
so production acceptance requires the external dead-man above (the
`WitselfWatchdog` heartbeat and its outside monitor) in addition to the
in-cluster receiver path.

### Sealed-plane alerts

The five `witself-sealed-plane` rules require both
`platform.monitoring.alerting.enabled` and the separate, default-off
`platform.monitoring.sealedPlaneAlerts.enabled`. The gate is rendered from the
cell catalog switch `sealed_plane_alerts` (see
[GitOps values generation](gitops-values-generation.md)). It was enabled for
the former serving cell after v0.0.286 verified the posture, vault-lifecycle,
and material-delivery series there. The replacement `civo-sandbox-use1-serving`
now enables this gate in its values file; the recovery fixture retains the
staged activation sequence. Keep a new cell's gate off until a
compatible server release is serving and its metrics
are verified. The platform chart automatically syncs from its configured GitOps
revision, so the release-before-rules merge order remains: ship the server
metrics, roll the release train, verify the new series on the serving cell,
then enable the switch in a separately reviewed catalog change.
Never flip the gate while posture metrics are absent: that condition pages after
three minutes. The chart's safe default also protects an early rules sync.

Verify `witself_sealed_plane_posture_metrics_up=1` and all five posture gauges
across multiple scrapes. Verify `witself_secret_material_deliveries_total` and
`witself_vault_lifecycle_operations_total` after an authorized operation has
created their process-local series; an idle process need not have a counter
series. Review the [sealed-plane SLOs](observability-and-operations.md#sealed-plane-slos)
before interpreting these signals. A material delivery means the server returned
ciphertext and its wrapped key after authorization. It does not establish that
the client decrypted or used the material. No account, agent, secret, or field
identifier appears in these rules or their metrics.

| Alert | Trigger and first diagnostic step |
| --- | --- |
| `WitselfSealedPlanePostureMetricsUnavailable` | Critical after the collector is absent or its maximum `_up` is below 1 for 3 minutes. Check the server release and scrape target, then database reachability and the posture query timeout. A failed read suppresses the posture gauges; missing gauges are not healthy zeroes. |
| `WitselfSecretMaterialDeliveryErrorRatio` | Warning when delivery `result="error"` exceeds 5% over 10 minutes, with total traffic above 0.01 requests/second, for 10 minutes. Inspect protected server logs for database and audit-append failures. The `conflict`, `forbidden`, `not_found`, and `invalid` result classes count as non-error outcomes for the availability SLO; inspect them separately when diagnosing a failed client workflow. |
| `WitselfVaultRotationFenceConflicts` | Warning when rotation `result="conflict"` calls exceed a combined budget of 5 over 15 minutes for 5 minutes, summing reset-adjusted observed increases across all series and any new-series count not already included in those increases. Compare the bounded `operation` classes (`start`, `stage`, `commit`, `cancel`) and inspect the authenticated rotation's current fence and staged progress. The class includes state/key and idempotency conflicts; it does not prove every conflict was a stale fence. Resume the existing rotation through the supported workflow after resolving ownership; do not clear fences or rotate keys from an alert alone. |
| `WitselfVaultRotationStuckOpen` | Warning when the oldest open rotation exceeds 86,400 seconds for 15 minutes. Inspect active rotation state and missing staging acknowledgements through an authorized client. A long-running client-owned rotation needs an explicit resume or cancel decision; no backend job completes it automatically. |
| `WitselfSecretMaterialDeliveryVolumeAnomaly` | Warning when aggregate delivery attempts exceed 1/second over 15 minutes, or `witself_secret_material_max_agent_deliveries_15m` exceeds 120, for 15 minutes. Compare bounded result and field-kind classes, recent workload changes, and authenticated audit evidence. The SQL gauge is the single maximum count of best-effort successful `secret_read` usage events across account/agent pairs, so it may undercount delivered material and cannot identify an agent. |

The rotation conflict alert always includes each series' reset-adjusted observed
increase, preserving observed conflicts if a newly started counter resets during
the alert hold. Until a series has a fifteen-minute-old observation, it also adds
any positive difference between its current count and that increase, or its full
current count if there are too few samples to calculate an increase. These
contributions are summed before checking the budget, so conflicts split between
established and newly started replicas can exceed the combined budget without
counting an observed increase twice. Counting newly observed series can
conservatively repeat an alert after a scrape gap that removes the older observation.

The conflict and volume ceilings are provisional: there is no established
production sealed-plane volume baseline. Tune them against reviewed normal
traffic after activation; retain warning severity for these signals. Use
`witself_vault_pending_enrollments` and
`witself_vault_oldest_pending_enrollment_seconds` to investigate pending or
approved enrollments before their expiry; expired records are excluded even if
lazy cleanup has not run. Enrollment age has a documented review objective but
no separate paging rule in this group.

For a rule-only rollback, set the cell's `sealed_plane_alerts` catalog switch
false and regenerate its values (the generator's drift test and generated-values
tests pin the serving cell's expected state, so update them in the same
change). Other alert groups and the monitoring stack remain enabled. Keep any
diagnostic evidence value-free; credentials, ciphertext, wrapped keys, and
client error details belong outside metric labels and public incident notes.

### Support ticket alerts

| Alert | Condition | Severity | First diagnostic step |
| --- | --- | --- | --- |
| `WitselfSupportFirstResponseBreach` | Oldest unanswered ticket is over 24 hours old for 15 minutes. | Critical | Run `witself-admin ticket list`, then answer urgent tickets first, oldest next. |
| `WitselfSupportTicketOpened` | At least one unanswered ticket exists and the newest is under 30 minutes old for 1 minute. | Warning | Run `witself-admin ticket list`, then answer urgent tickets first, oldest next. |
| `WitselfSupportFirstResponseSlow` | Oldest unanswered ticket is over 4 hours old for 15 minutes. | Warning | Run `witself-admin ticket list`, then answer urgent tickets first, oldest next. |
| `WitselfSupportUrgentTicketWaiting` | At least one urgent-priority ticket awaits its first response for 1 minute. | Warning | Run `witself-admin ticket list`, then answer urgent tickets first, oldest next. |

The alerts carry no ticket, account or email identifiers, so the queue is the
only place to see which ticket fired. They cover only tickets with no first
response. A customer's follow-up on an answered ticket raises nothing.

Tickets arriving less than 30 minutes apart hold one
`WitselfSupportTicketOpened` alert open. The queue, not the alert count, shows how
many are waiting. Production renders these rules only once its alerting is
enabled.

### Signup funnel alerts

The `witself-uptime-probes` group includes four warning alerts for the public
control-plane scrape target (`job="witself-probes"`). The existing
`platform.monitoring.uptimeProbes.enabled` switch renders them only in the
current sandbox serving cell. Production's uptime-probe switch remains disabled. These
rules consume the five-minute observations described in
[Signup funnel and verification email observations](observability-and-operations.md#signup-funnel-and-verification-email-observations);
the counters are best-effort observations, not a ledger.

| Alert | Meaning and first read-only checks |
| --- | --- |
| `WitselfSignupGlobalQuotaDenied` | Any observed global-quota denial in the last 15 minutes fires immediately. Inspect `increase(witself_signup_denials_total{job="witself-probes",reason="quota_global"}[15m])` and the current control-plane quota variables. Daily quotas reset at 00:00Z. Raising the ceiling or returning to invite-only requires a reviewed change to `infra/cloudflare/control-plane/wrangler.template.jsonc` with Scott's go; an alert does not authorize that change. |
| `WitselfSignupProvisioningFailureRatioHigh` | More than 20% of provisioning attempts failed over 30 minutes, with at least three observed failures, for five minutes. Check the target cell's probe alerts, the Worker's `signup:` log lines, placement configuration and serving-cell PostgreSQL memory. Completed-provision replay failures and user/abuse refusals are excluded. |
| `WitselfVerificationEmailFailureRatioHigh` | More than 20% of verification-email attempts failed over 30 minutes, with at least two observed failures, for five minutes. Signup and resend contexts are summed. Check the two contexts' sent/failed counters and the Worker's neutral email failure reason codes. Cloudflare Email Service is in public beta; signups still succeed when delivery fails, and users can recover with resend. A sent observation records dispatch success, not inbox delivery. |
| `WitselfSignupMetricsUnavailable` | For 15 minutes, a reachable scrape target has missing or invalid signup observations, or a valid observation is older than 30 minutes. Check the five-minute maintenance cron and the `/metrics/probes` body for `witself_signup_metrics_up`, observation time, the twelve counter samples and pending scan completeness. Check `up{job="witself-probes"}` first: `WitselfProbeScrapeDown` owns a wholly unavailable scrape. A failed singleton read preserves the old document so it can age rather than replacing totals with zeros. |

The ratio rules use reset-aware increases for their ratios and raw in-window
counter differences for their minimum counts, so extrapolation on young
series cannot turn two provisioning failures into three. The global rule
does not detect a denial already present in the first-ever sample after a
Prometheus restart. Pending age, Turnstile and per-IP counters remain exported
without paging rules; recovery-failure signals and continuous dashboards are
still follow-up work. Keep diagnostic evidence value-free.

Deploy and live-check the observation capability before merging these rules.
Within 15 minutes of the control-plane deployment, confirm metrics-up is 1,
`witself_signup_legal_up` is present and 1, the observation is less than 600
seconds old, all twelve counters and pending
gauges are present (a thirteenth counter, the `signup_closed` denial reason,
appears only after the first refusal counted while new-account signup is
closed), and two scrapes six minutes apart have no decreasing counter. Confirm no email or account markers appear; do not create accounts
for this check. Before the rules merge, inspect the global-denial increase and
tell Scott if it predicts an immediate page. Public aggregate exposure and
all four warning severities have founder approval; Part B still waits for
Part A's successful live acceptance. Merge rules outside a release train,
then check all four rule names and their alert state in Prometheus.

## Incident communications

The public incident log is the GitHub `incident` label on
`github.com/witwave-ai/witself`. One issue per incident; the support policy
points customers here.

1. Open a public issue titled `Incident: <short impact summary>` with the
   `incident` label as soon as customer impact is confirmed. State impact,
   scope, and start time in value-free operational language — never account
   data, tokens, identifiers beyond cell names, or open-/sealed-plane content.
2. Post timeline updates as issue comments at a cadence matched to severity
   (`urgent`-class: hourly or better). Paste the same update into any affected
   account's support ticket that asks.
3. On resolution, post the resolution note (one-paragraph root cause,
   user-visible effect, follow-up work), close the issue, and leave the label
   attached so the history stays queryable.
4. Security incidents stay on the private path
   (security@witwave.ai, [security-policy.md](security-policy.md)) and get a
   public issue only after the disclosure decision, under the same value-free
   rules.

## Billing failure alerts

`WitselfStripeWebhookRejections` is critical when the summed rejected webhook
rate over 15 minutes exceeds `0.01` per second for five minutes. Read the public,
value-free `witself_cp_stripe_webhook_events_total{outcome="rejected"}` series
first, then the authenticated `/v1/plan-lifecycle/status`; investigate Stripe
endpoint/signing configuration and rejected traffic through authorized operator
procedures. Do not manually change entitlements, reset the lifecycle cursor, or
paste account, customer, subscription, event, receipt or cursor identifiers into
alerts or public incident notes. It clears when the trailing rejection rate
falls to or below the threshold.

`WitselfBillingReconciliationStalled` is critical when observed backlog age is
over 900 seconds and reconciliation failures increased in the last 15 minutes,
sustained for five minutes. Read the public, value-free
`witself_cp_billing_reconciliation_lag_seconds` and
`witself_cp_billing_reconciliation_failures_total` series first, then the
authenticated `/v1/plan-lifecycle/status` to investigate failed lifecycle or
billing-mutation recovery. Do not manually change entitlements, reset the
lifecycle cursor, or paste identifiers into alerts or public incident notes.
Catching up to at most 900 seconds of observed lag, or having no failures in the
trailing 15-minute window, clears it; old work alone does not keep it open.

`WitselfStripeWebhookProcessingFailures` warns when at least three verified
Stripe deliveries failed to fold into billing state within the trailing six
hours, sustained for five minutes. Read the public, value-free
`witself_cp_stripe_webhook_events_total{outcome="processing_failed"}` series
first, then the authenticated `/v1/plan-lifecycle/status`. Check the Stripe
dashboard's failed deliveries: a first event for a customer not yet linked to an
account is repaired only by Stripe's redelivery. One or two failures can be a
receipt-lease race or a transient store error that redelivery repairs. Do not
manually change entitlements, reset the lifecycle cursor, or paste identifiers
into alerts or public incident notes. It clears once fewer than three failures
remain in the window: six hours after the earliest of three failures, if no more
arrive, subject to scrape and evaluation timing.

`WitselfBillingMutationRecoveryFailing` is critical when at least ten
billing-mutation recovery batches failed in the trailing hour for five minutes
and no backlog older than 900 seconds is known. Read the public, value-free
`witself_cp_billing_mutation_batch_failures_total` and
`witself_cp_billing_reconciliation_lag_seconds` series first, then the
authenticated `/v1/plan-lifecycle/status`; investigate list failures, item
failures and batch deadlines. Absent lag is unknown backlog coverage. Do not
manually change entitlements, reset the lifecycle cursor, or paste identifiers
into alerts or public incident notes. It clears when fewer than ten failed
batches remain in the trailing hour, when the batch series becomes stale, or
when observed backlog age exceeds 900 seconds. Requiring a live batch series
prevents retained range samples from paging after rollback or a probe scrape
outage makes lag stale. As a young backlog ages past 900 seconds it can hand
over to `WitselfBillingReconciliationStalled`, opening a second critical incident for
the same fault; treat both as one incident.

## Entitlement delivery monitoring

These alerts diagnose the CP-to-cell acknowledgement path without changing
billing or bypassing capacity checks. First distinguish the reported state:
explicit `enabled=0` is disabled; missing, invalid or unavailable observations
are not successful delivery. Confirm the monitoring capability and rule gate
were intentionally rolled out before treating a missing new metric family as
an account incident. No activation is performed by the monitoring code.

For `WitselfEntitlementDeliveryMetricsUnavailable`, inspect the existing public
probe scrape and the closed snapshot-state gauge. The probe endpoint's own
HTTP failure is covered by existing probe alerts. If probes remain healthy,
check Worker checkpoint-read/persistence availability through existing
operator procedures; never paste cursor documents, account identifiers,
credentials or error bodies into alerts or public incident reports.

For `WitselfEntitlementDeliverySchedulerStale`, compare the fixed last page
acknowledgement timestamp with current time. It is not a latest-attempt
heartbeat: unacknowledged, partial, malformed or unavailable CP responses do
not refresh it. Inspect the existing authenticated lifecycle status and safe
Worker diagnostics. Do not manually advance or reset its private directory
cursor to make the alert clear.

For `WitselfEntitlementDeliveryCycleIncomplete`, inspect coverage and cycle
start/completion timestamps. A legacy or invalid midcycle checkpoint must
finish that unmeasured tail and then complete a fresh traversal. Large fleets
need one five-minute tick per directory page. When both completion and current
start timestamps are zero, the start is unknown and sustained incomplete
coverage alerts after 15 minutes. A measured first traversal or a previous
completion uses the six-hour budget plus 15 minutes; the threshold is an
operational budget, not a promised individual entitlement delay. Monitoring
page/size bounds or repeated cursors can make coverage unavailable even while
ordinary reconciliation continues. Concurrent, eventually consistent KV
writes may expose older coherent checkpoints; do not interpret them as a
transactional fleet snapshot.

For `WitselfEntitlementDeliveryGap`, examine pending and failed observations
separately. Pending means the CP has not recorded the exact desired snapshot
acknowledgement, including never-delivered requests, lost acknowledgements and
blocked downgrades. A refused downgrade that is still pending counts as pending
and is counted as blocked, not failed. A refusal on an account that is not
pending still counts as failed. The `witself_cp_entitlement_apply_blocked_total`
counter records blocked account visits and exists only when a Stripe provider
is configured. Failed includes an unknown current delivery result even when
stored revisions previously matched. Use existing authorized admin
inspection to compare desired/applied revision and hash for the affected
account; preserve the CP as entitlement authority. Do not force an apply,
override a plan, change billing, or bypass a fit check as monitoring remediation.
A later completely measured healthy traversal clears the gap. Its 30-minute
persistence is aggregate observation persistence, not the age of one account.

When the failed observations come from failed lifecycle ticks, read the control
plane's storage client counters on the same public page. Compare their
increases over the window, not their totals: they reset when the container
restarts. They count every storage request of the container, not only the
tick's: account plan and billing requests, operator overrides and
payment-provider webhooks use the same client, so an increase is not by
itself the tick's.

- `witself_cp_storage_attempt_retries_total` rising while
  `witself_cp_storage_request_failures_total` stays flat means the client is
  covering bad connections: a new attempt succeeded. `reason="not_sent"` means
  connections that never completed (for example a TLS handshake that never
  finished); `reason="no_response"` means the other reads that got no answer,
  normally on a connection they had. Their ratio says in which phase
  connections fail.
- `witself_cp_storage_request_failures_total{reason="write_unknown"}` means
  writes failed with an unknown outcome: the store may have applied them, and
  the client did not send them again. For a write of the tick itself, later
  ticks re-read the record and reconcile it; do not repeat the write by hand.
  The counter also includes writes made for other requests. A payment-provider
  webhook that failed this way was answered with an error, is delivered again
  by the provider and folds idempotently. An operator override or an account's
  billing change that failed this way was answered with an error and may or
  may not be stored: read the record with the existing authorized admin
  inspection before repeating the change.
  The counter can also rise without a control-plane request failing. This can
  happen when a re-read confirms a billing-change completion write whose reply
  was lost, or when the billing code ignores the error of a lease-release
  write whose outcome is unknown.
- `witself_cp_storage_request_failures_total{reason="exhausted"}` means the
  store could not be reached in three attempts: no connection, or for a read
  no answer, each time. Look at the storage provider's status and the
  container's outbound path.
- `caller_ended` means the request's own caller ended it: the tick's deadline
  or the end of the tick request itself, or the deadline or disconnect of
  another control-plane request that was using the registry (a client that
  gave up on a plan read, for example).
  `other` means a response that came with an error or a request that could
  not be built.

Absent storage series mean the observation is missing or invalid, or the
Worker or container predates it, not that the store is healthy. No alert uses
these counters yet.

For `WitselfEntitlementDeliveryStuck`, every observed completed traversal has
retained a failed delivery for six hours, with at least two traversal results
in the window (the result in force at its start and a completion inside it).
The failed gauge must be present for at least 300 of 360 one-minute scrapes and
the condition must persist for ten minutes; a new series with only failing
samples can reach that floor after five hours. With 130a, refused downgrades
that remain pending count as blocked. A control plane below 130a counts refused
downgrades as failed again, so Stuck can page during such a rollback. The
absence of `witself_cp_entitlement_apply_blocked_total` shows the old
classification when Stripe observation is available. First check whether a
cell is down, then follow the `WitselfEntitlementDeliveryGap` steps above
without forcing entitlements or
resetting the cursor. A healthy completed traversal clears it. At 100 directory
entries per five-minute tick, above about 7,200 entries a traversal outgrows the
six-hour window and this rule can stay silent;
`WitselfEntitlementDeliveryCycleIncomplete` warns instead.

For the **130a rollback acceptance check**, confirm the control-plane version
and inspect `witself_cp_entitlement_apply_blocked_total` alongside the public
Stripe observation series. A control plane below 130a counts refused downgrades
as failed again; absence of the blocked counter shows that old classification
when Stripe observation is available. Accept that Stuck can page during such a
rollback if its persistence conditions are met. If Stripe observation itself
is absent, counter absence alone does not identify the control-plane version.

## Account-move transport rollout

The confirmed order is **control plane first, then cells** with
`roll-train.sh VERSION --no-schema-change …`. Schema remains 98. The new control
plane accepts protocols 1, 2 and 3: protocol 1 uses legacy push only up to 90 MiB,
protocol 2 keeps synchronous pull, and protocol 3 adds asynchronous, resumable
pull import while retaining the protocol-2 route.

This inverts the protocol-2 cells-first rule: that rule was specific to an old
control plane that could only push archives up to 90 MiB. The new control plane
can be deployed against protocol-2 cells without freezing operations. If cells
are rolled first instead, the existing freeze applies: start no drain, move,
restore or `witself-infra destroy`, and have no such operation in flight between
the roll and control-plane deployment. The old control plane answers 409
`does not attest account evacuation protocol 1 or 2` at every protocol-3 probe
until it is upgraded.

During a two-replica rolling update, `/v1/version` may answer 2 or 3. Each import
tick re-probes; it does not reuse `target_preflight.protocol`. Without async job
metadata, a protocol-2 probe uses synchronous import; a later protocol-3 probe
switches to async. In-flight synchronous requests finish synchronously. Once
`import_job` exists, that operation never falls back to streaming: a protocol-2
probe waits retryably for the roll. Rolling a target back to protocol 2 therefore
stalls its async moves until protocol 3 returns. On upgraded replicas, the import transaction advisory lock also excludes a
synchronous request racing an async job for the same epoch. Old protocol-2
binaries do not take this new lock: it cannot prevent overlapping downloads
from those replicas during the roll; exact receipt checks remain mandatory.
A pod roll cancels an in-flight import and it is re-started automatically at the
cost of a re-download; the other replica cannot use its ephemeral spool or spent
capability.

All potential targets, including serving cells, must configure
`WITSELF_BACKUP_VALIDATION_ARCHIVE_ORIGIN` (chart setting
`backup.validationArchiveOrigin`) to the exact control-plane HTTPS origin,
`https://self.witwave.ai` for managed cells. `CP_PUBLIC_ORIGIN` must match it.
Keep temporary disk capacity for the entire archive. Pre-slice `witself-admin`
binaries ignore pending fields and print `ok`; `remaining >= 1` is their only
signal that import is still pending. Updated `witself-admin` and `witself-infra`
understand pending rows.

Never log capability headers. Lifecycle export streams and verifies in separate
alarm invocations, while `/run` remains inline. The persisted R2 ETag and size
must match before and after verification; the persisted placement policy is
carried into archive authority. Three stream attempts and three verify attempts
bound cut invocations; exhaustion aborts and reactivates the source account,
while a thrown stream or verification error aborts immediately (a lost-ownership
stop and a failed source version probe do not abort and do not count an attempt). Export retains the 120-second idle
watchdog and 60-minute overall bound; verification-only ticks disarm idle.
Each alarm stage still faces the 15-minute invocation cap. BACKUP measurements
on 2026-09-27/28 carried export plus verify/commit in 5 m 11 s and about 7 m 54 s.
The nightly 16-minute span is inferred to be two overlapping exports, not one
invocation; the 15-minute cap was not exercised. Clean 327 MB export rates were
1.12–1.27 MB/s. The overlapping 669.5 s request's 0.49 MB/s is an upper-bound
artefact, not a clean rate. Conservatively, above about 400 MB requires evacuation
rehearsal evidence or the cell-side asynchronous export follow-up. BACKUP
exports do not exercise the evacuation row lock. Protocol-3 import no longer
requires a connected request. See [backup budgets and dated measurements](backup-and-recovery.md#evacuation-archive-transport-protocols-2-and-3).
