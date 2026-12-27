# Witself Backup And Recovery

Status: implementation-backed backup and recovery contract with a sealed-plane
amendment. Decision:
v0 backup/export carries a **dual posture**, one per plane. The OPEN plane
(memories + facts) supports a first-class customer whole-account export and a
separate operator-side evacuation archive round trip. The SEALED plane (secrets
and TOTP) travels only as client-encrypted ciphertext, wrapped DEKs, public AVK
bindings, and value-free lifecycle history, never plaintext and never client
key material.

> **Sealed-plane custody amendment (accepted 2026-07-19):**
> [ADR 0003](decisions/0003-client-custodied-agent-vault.md) and the
> [client-custodied vault plan](client-custodied-agent-vault.md) define the
> client-custodied backup and recovery boundary. Schema-56 account archives
> carry public AVK bindings, secret metadata, sensitive-field ciphertext,
> wrapped per-field DEKs, terminal enrollment/rotation history and receipts,
> and value-free secret mutation receipts. They never carry an AVK, local key
> file, enrollment private key, pairing secret, recovery passphrase/artifact,
> or plaintext sensitive value. The encrypted streams copy unchanged between
> cells and require no KMS identity, source-cloud unwrap, or destination
> re-wrap. An authorized client must separately provide the matching AVK after
> import by protected local-key transfer, recovery-artifact import, or
> enrollment from another active installation. The provider-native
> pre-migration database backup procedures remain current and mandatory where
> stated.

### Schema-56 lifecycle and archive fence

Account export first expires due enrollment requests, then fails with conflict
while any enrollment remains `pending`/`approved` or any rotation remains
`open`, and also rejects any pending AVK not owned as the exact target of that
open rotation. It does not attempt to migrate live transfer ciphertext,
target-private state, or a partially staged rotation. Irreversible account close
and deletion of the affected agent treat any pending AVK as lifecycle work
because those operations revoke the tokens needed to finish, cancel, or repair
it. Realm deletion already requires no live agents. Enrollment and rotation
cancellation remain available while an account is suspended, so the operator
can cancel first and retry export, agent deletion, or account close.

Terminal enrollment transfer capsules are purged, and terminal rotation item
staging rows are absent. Before writing any archive bytes, export fails closed
if a terminal rotation still has staging items or has a source pending, a
committed target pending or unequal staged/item counts, or a cancelled target
that is not retired. Export/import preserves the remaining public/value-free
lifecycle records and receipts in foreign-key order; import rejects live
authority or terminal records carrying forbidden capsule/staging data. A
schema-55 pending AVK has no rotation parent, so schema-56 database migration
and schema-55 archive upgrade both normalize it to `retired` with
`retired_at = created_at` without changing `row_version`. The offline recovery
artifact is deliberately outside the account archive. Move it through a
separate protected channel and run `witself vault key recovery import --file
FILE` only after the account is present in the destination cell.

AVK rotation cannot rely on a post-commit reminder: once every DEK wrapper and
the current binding move to the target epoch, recovery artifacts and other
installations holding only the source epoch cannot restore current access.
Accordingly, the production rotation path durably writes, reads back, inspects,
and decrypt-verifies an exact target recovery artifact before commit. The
terminal rotation row and archive retain only its value-free disposition and
SHA-256 digest; the artifact, path, passphrase, and AVK remain client-custodied.
An explicit `risk_accepted` branch exists for disposable/test or separately
governed automation, but it is not a backup. Production recovery destinations
must be external or synchronously replicated; a same-disk file is not an
independent machine-loss copy.

The sealed/lifecycle portion of canonical archive order is
`agent_vault_keys`, `agent_vault_key_enrollments`,
`vault_key_enrollment_receipts`, `secrets`, `secret_fields`, `secret_deks`,
`agent_vault_key_rotations`, `agent_vault_key_rotation_items`,
`vault_key_rotation_receipts`, then `secret_mutation_receipts`. All streams are
required at their introduced schema version even when they contain zero rows.

Visible transcript conversations and entries are account-owned open-plane data.
They travel in the logical account export/import stream in conversation then
entry order. When file artifacts land, an export is complete only when its blob
manifest/content travels with the relational metadata; restoring dangling
object references is not acceptable.

Narrative-memory amendment (accepted 2026-07-14): the implemented account
archive carries memory heads, full versions, evidence, lineage, value-free
permanent-delete tombstones, and complete hashed retry-shield sets. Transcripts
restore before evidence-bearing versions, and the derived full-text index
rebuilds. Superseded versions carry a value-free replacement count/digest
commitment. Migration `0030` curation lanes, cursors, requests, runs, frozen
inputs, actions, mutation receipts, and their memory/relation/fact-candidate
attribution participate in the same implemented account archive. Migration
`0032` vector profiles and exact version/content-hash-bound JSONB vector rows
also participate in export/import. Cross-cell moves require source freeze or
placement-epoch fencing as specified in
[narrative-memory-and-curation.md](narrative-memory-and-curation.md).
Migration `0034` direct-message processing state also participates. Completed
processing and its result-message link are preserved; import interrupts every
active message claim by advancing its generation and clearing its
claim/key/lease fields before the destination account resumes.
Migration `0035` backend-derived message causal depth also participates.
Schema-35 import validates depth against the reply graph; older archives have
depth deterministically derived during upgrade/import.
Migration `0036` adds the durable direct-message `failure_count`. Schema-36
archives preserve and validate it; earlier archives upgrade to zero because
they contain no trustworthy per-message deterministic failure history.
Migration `0037` adds explicit-list and realm audience metadata; the ordinary
delivery rows remain the authoritative immutable send-time snapshot. Migration
`0038` adds the complete open-request graph: requests, candidate snapshots,
selections, and claims, linked to the ordinary opening, offer, and result
messages. Terminal request history survives import. Active source-cell
reservations and claims are imported as interrupted history with stale fences.
Migration `0039` adds the canonical latest-only `agent_activity` projection. Every
agent/runtime/installation row, including its internal retry/order guards and
PostgreSQL-stamped `last_activity_at`, participates in account export/import so
peer activity survives a cross-cell move. The client-local runtime-hook outbox
that delivers those observations is host retry state, not server or account
archive data. Restored observations remain historical metadata only and do not
assert availability or presence.
Messaging has no client-local canonical or handoff state. PostgreSQL messages,
delivery/read/ack state, audience snapshots, and request/claim graphs are all
included in account export/import. Offline and terminal deliveries remain
unacknowledged until an active destination client handles them, so there is no
host-local notification ledger or provider-credential file to move.

Migration `0087` adds `agent_email_address_domains` to the whole-account
logical archive immediately after `agent_email_addresses` and before
`agent_email_mailboxes`. These rows are canonical permanent route reservations,
not a rebuildable cache. Schema-87 archives require the stream even when it is
empty. Import validates tenant/realm/agent/address/local-part scope, canonical
domain syntax, global address non-reuse, chronology, and that every address
retains its original-domain route. Archives from schema 86 or earlier have no
route stream; after importing their address rows, the destination synthesizes
exactly the original `agent_email_addresses.domain` route. Startup may then add
the new configured primary route under the ordinary reconciliation contract.
It never infers or issues a legacy route for a mailbox created after cutover.

Schema `0087` intentionally refuses downgrade once any additive route differs
from its parent address's original domain. After cutover, rollback means running
the prior application behavior/configuration posture while leaving the database
at schema 87 and preserving all route reservations. Use a forward fix; never
delete a route reservation merely to make the down migration pass.

Schema-88 archives add canonical custom-domain route authority and immutable
message provenance. Schema-89 archives additionally carry realm/agent send
controls, outbound messages, provider-event receipts, and account-scoped
recipient suppressions in dependency order. Those rows are account data and
move with the mailbox. Schema 90 changes only cell-local defensive debt: the
inbound realm table, inbound account table, and outbound minute/daily/recipient
rate-bucket table are all excluded from account archives. A destination starts
with fresh limiter state; export/import never synthesizes or transfers debt.
Freeze moves while any possible destination is older than schema 90 because it
must reject a newer archive rather than silently discard these streams.


Schema 91 likewise adds no portable account stream. Its one-row
`agent_email_cell_storage_capacity` ledger is cell-local platform safety state
and is excluded from logical account archives. The destination's schema-91
triggers charge each imported mail row in the same transaction as that row; an
import that crosses the destination admission or hard boundary fails atomically
with the capacity refusal. Never copy the source singleton, disable the
triggers, or treat a Founder-unlimited account override as import headroom.
Freeze moves while any possible destination is older than schema 91. A physical
whole-database restore does preserve the singleton and triggers; verify its
three measured counters against the five counted tables before reopening mail.

Migration `0095_add_support_ticket_admission_index.sql` participates as an
index-only schema change: it adds `support_tickets_by_account_opened` on
`support_tickets (account_id, opened_at DESC)` for the admission window. It
adds no account archive stream or row transformation; logical restore rebuilds
the index from imported tickets, and Down removes only the index. The release
must follow the schema-change backup and migration procedure and cannot use a
`--no-schema-change` attestation.

Migrations `0099_index_foreign_key_delete_paths_hot.sql` and
`0100_index_foreign_key_delete_paths.sql` build 38 supporting indexes for
foreign-key deletion checks. Migration 0099 contains the transcript reply
index and the two memory-curation mutation cascade indexes; migration 0100
contains the other 35 fact, memory, avatar, vault, and email indexes. These
indexes locate referencing rows without scanning the child tables for every
deleted parent row. Each file runs outside a transaction and builds each index
`CONCURRENTLY`, allowing writes during the build. Each build first drops its
index `CONCURRENTLY`, so a retry rebuilds every index of the interrupted file,
including its completed indexes. Goose records each file only after its last
statement succeeds; the split checkpoints the three hot builds so a retry of
0100 preserves the completed 0099 indexes. Down drops only these indexes, also
`CONCURRENTLY`. The migrations advance the schema to 100 without changing
account rows, constraints, or archive streams; the release train requires
schema-change handling and `--backup-evidence`.

The train carrying 0099 and 0100 must not overlap a pre-migration backup, the
nightly 00:00Z backup export, a restore drill, or an in-flight evacuation import,
because concurrent builds wait for older snapshots. Before the train, the
dispatcher times both migrations on a restored copy of the serving cell. Store
migrations run at server and worker startup, before the health listener, so the
startup probe bounds each migration file: the chart allows 600 s
(`probes.startup` and `worker.probes.startup`, 5 s x 120). The apps chart does
not forward probe settings, so a cell cannot raise this for one roll; a file
whose measured time approaches half the budget needs a code change first.

Migration `0101_add_transcript_storage_usage.sql` adds the cell-local
`transcript_storage_usage` table, which is excluded from account archives;
it performs no entry backfill and takes no explicit lock on `accounts`. Its only
contended strong lock is SHARE ROW EXCLUSIVE on `transcript_entries`. Bounded
attempts can stall new entry writers for at most 1 s each for the first three
attempts, then 2–4 s each according to `deadlock_timeout`. A refreshed holder
probe avoids queuing behind conflicting client transactions older than 10 s;
autovacuum workers and transactions whose start time is not visible are excluded
from that probe. After 20 attempts or the 90 s retry deadline, contention fails
with SQLSTATE 55P03, the migration rolls back, and the pod exits and restarts.
Plain reads and traffic on other tables continue while it waits.

At T0, accounts with entries receive 16 zero-byte, non-exact counter rows. Signed
entry triggers maintain subsequent deltas, and the separately enabled, paced
reconcile job makes eligible rows exact without a migration-time recount.
Logical import likewise resets all 16 account rows to zero and non-exact with
fresh epochs; evacuation imports remain deferred until evacuation completes.
A physical whole-database restore preserves the triggers and each counter row's
exact or non-exact state, so an enabled reconciler continues pending work. See
[transcript-ledger.md](transcript-ledger.md#storage-usage-counter) for the drift
reset requirements and [cell-worker.md](cell-worker.md) for worker operation.

The release must follow the schema-change backup procedure and cannot use
`--no-schema-change`. Production is forward-only once schema 101 is recorded.
Down is for tests only: it first takes ACCESS EXCLUSIVE NOWAIT on
`transcript_entries`, then drops the counter's triggers, functions, table, and
owned epoch sequence; the 0099/0100 indexes remain.

Later instructions to reconnect a backend embedding provider or run server-side
re-embedding are superseded.

## Decision

Witself treats backup, export, and recovery as two distinct postures matched to
the two planes: ordinary, well-supported plaintext operations on identity data
(the open plane), and security-sensitive encrypted-only operations on secret
material (the sealed plane). See [data-model.md](data-model.md) for the plane
split and [encryption-model.md](encryption-model.md) for the sealed-plane
confidentiality model.

V0 posture (open plane — memories + facts):

- Backups preserve all identity data and the metadata needed to bring a realm
  fully back, including memories, facts, primary flags, memory edit history,
  policies, group membership, group-owned records, messages, and audit.
- Customer export is supported, not forbidden. `witself export` produces a
  checksum-verified whole-account logical archive. Archive import is an
  operator-side account-move/restore primitive; there is no customer
  `witself import` command. See
  [Identity Export And Import](#identity-export-and-import).
- Open-plane recovery does **not** require any KMS or key-material custody.
  There is no encrypted-only export, no no-plaintext rule, and no break-glass
  decrypt path for identity data, because identity has no secret-confidentiality
  pillar to protect.
- Optional client-supplied vectors are derived data rather than memory authority,
  but schema-32 archives preserve their immutable profiles and rows. Lexical
  recall remains the correctness baseline. See
  [Client-Supplied Vectors](#client-supplied-vectors).

V0 posture (sealed plane — secrets + TOTP):

- Secret backup is **encrypted-only**: sensitive-field ciphertext and envelope
  metadata, AVK-wrapped per-field DEKs, public AVK bindings, and value-free
  lifecycle history and receipts. Never plaintext secret values, TOTP seeds or
  codes, or client key material. See
  [Sealed-Plane Secret Backup](#sealed-plane-secret-backup).
- Secrets and TOTP seeds are **excluded from plaintext export**. The whole-account
  `witself export` archive carries their client-encrypted envelopes and public,
  value-free lifecycle state, but never emits a plaintext secret value, seed,
  AVK, or recovery artifact. See
  [Identity Export And Import](#identity-export-and-import) and
  [key-hierarchy.md](key-hierarchy.md).
- Sealed-plane recovery requires a matching client AVK, supplied through
  protected local-key transfer, recovery-artifact import, or enrollment from
  another active installation. A backend restore does not recover a lost AVK;
  the open plane is unaffected. There is no managed break-glass decrypt. See
  [Client-Key Loss And Recovery](#client-key-loss-and-recovery).

- Secrets/TOTP seeds are sealed material: never embedded, never returned by
  semantic recall, never in the self-digest, never plaintext-exported, never
  ingested from CLAUDE.md/AGENTS.md. The only value-returning paths are the
  audited `witself secret reveal` / `witself totp code` reveal ceremonies, which
  backup/restore never exercises.

Managed cloud recovery restores both planes: customer identity data, encrypted
secret material, and service availability. Self-hosted operators are responsible
for backing up Postgres, object/blob storage when used, migration version,
server configuration, public AVK bindings, and vault lifecycle metadata. Client-vector profiles/rows are ordinary PostgreSQL and
schema-32 archive data, not backend provider configuration.

The threat framing is **dual**: integrity and authenticity of open-plane
identity data, and confidentiality of sealed-plane secret material.
Backup/restore is correspondingly oriented toward not losing or corrupting
identity, and toward not leaking secrets. See [threat-model.md](threat-model.md).

## Backup Scope

Production backups should include:

- Postgres backup. This is the system of record and carries memories, facts,
  primary flags, memory edit history, policies, group membership, group-owned
  records, curation queue/run/receipt state, messages and per-recipient
  delivery/read/ack plus fenced processing state, audience snapshots, open
  message requests and their candidate/selection/claim graph, tokens (hashes
  and metadata only), audit records, and usage/limit state.
- Migration-0032 client-vector profiles/rows; vector rows are optional derived
  data to use, but their table streams and existing rows are part of a complete
  schema-32 archive (see [Client-Supplied Vectors](#client-supplied-vectors)).
- Object/blob storage backup when object storage is used (large exports,
  diagnostic bundles, support attachments, backup artifacts).
- Encrypted sealed-plane material: sensitive-field envelopes and AVK-wrapped
  per-field DEKs. These ride in the PostgreSQL backup as ciphertext; only a
  client with the matching AVK can recover their values. See
  [Sealed-Plane Secret Backup](#sealed-plane-secret-backup) and
  [storage.md](storage.md).
- Public AVK identity, version, fingerprint, and value-free lifecycle history
  and receipts. Client AVKs and recovery artifacts remain outside the backend
  backup. See [key-hierarchy.md](key-hierarchy.md).

- Migration version, so a restored database is matched to a compatible
  `witself-server` build. See [storage.md](storage.md).
- Immutable client-vector profile identity (provider/model/recipe, dimensions,
  distance metric, and normalization) for every retained vector row.
- Server configuration needed to reconnect to storage. The server has no
  embedding-provider credentials or agent-vault KMS configuration.
- Helm release values without raw secrets. See [helm-chart.md](helm-chart.md).
- Terraform state stored outside the public repo and protected as sensitive
  infrastructure state. See
  [terraform-infrastructure.md](terraform-infrastructure.md).

Backups should preserve the integrity-critical identity structures explicitly,
not just the raw rows:

- **Policies** — every `pol_…` binding (subject, permission, target, scope,
  filter, effect, metadata) so the default-deny access surface is restored
  exactly. See [access-policy.md](access-policy.md).
- **Group membership** — every `grp_…` group, its `members[]`, `admins[]`/owner,
  and the policies bound to it as subject and target, plus any group-owned
  `mem_…`/`fact_…` records. See [security-groups.md](security-groups.md).
- **Fact primary flags** — the `primary` flag and logical-kind uniqueness on
  every `fact_…`, so identity anchors and `whoami`/profile ordering survive a
  restore. At most one primary per logical kind per owner must hold after
  restore. See [facts-model.md](facts-model.md).
- **Memory edit history** — the full versioned history of every `mem_…`
  (version number, actor, timestamp, changed fields), so safe operator recovery,
  conflict detection, and audit remain possible after restore. See
  [memory-model.md](memory-model.md).

Production backups must not include:

- Raw agent or operator tokens (only token hashes and token metadata).
- Database URLs, embedding-provider credentials, or other provider secrets.
- Raw KMS credentials, AVKs or unwrapped DEKs, or any sealed-plane key material —
  the backup carries public AVK bindings and encrypted wrapping metadata only,
  never client key material. See [key-hierarchy.md](key-hierarchy.md).
- Plaintext secret values, TOTP seeds, or generated TOTP codes. Sealed-plane
  material is present in the backup only as the at-rest AEAD envelope
  (ciphertext), never decrypted. See [Sealed-Plane Secret Backup](#sealed-plane-secret-backup).
- Payment provider secrets or wallet credentials.
- Memory content, fact values, message bodies/payloads, or client-supplied vectors in
  logs, metrics, or diagnostic output. Identity content lives in the backup
  payload itself, not in operational telemetry. See
  [observability-and-operations.md](observability-and-operations.md).

Open-plane identity content (memory `content`, fact `value`,
message `body`/`payload`) **is** present in the backup payload by design —
Witself stores and restores it in clear. Sealed-plane secret values and TOTP
seeds are the deliberate inverse: present only as encrypted envelope ciphertext
and never recoverable from the backup without the matching client AVK.

## Sealed-Plane Secret Backup

Secret and TOTP backup is encrypted-only, by construction. There is no plaintext
secret backup path and no plaintext secret export path; the reveal ceremony
(`witself secret reveal` / `witself totp code`) is the only value-returning
surface and backup/restore never touches it.

What a secret backup contains:

- Sensitive-field ciphertext, AEAD algorithm, nonce, DEK identifier, and
  associated envelope metadata, exactly as stored. Encryption and decryption
  happen only in the active client. See
  [encryption-model.md](encryption-model.md).
- `secret_deks` wrapping rows: per-field DEKs encrypted under the AVK, with
  the public AVK version and wrapping metadata. The backup never holds an
  unwrapped data key. See [key-hierarchy.md](key-hierarchy.md) and
  [storage.md](storage.md).
- Public AVK bindings, terminal enrollment/rotation history, and value-free
  lifecycle and secret-mutation receipts. The archive fence described above
  excludes unresolved enrollment and rotation work from a logical account move.
- Sealed-plane non-sensitive metadata that lives outside the envelope, such as
  secret labels, templates, and usernames/URLs/issuers, so secrets restore with
  their structure intact. Losing a client AVK does not erase this metadata.

What it must never contain: plaintext secret values, TOTP seeds, generated TOTP
codes, AVKs, unwrapped DEKs, recovery passphrases/artifacts, or raw infrastructure KMS credentials. The sealed plane
is **never embedded, never recalled, never in the self-digest, never
plaintext-exported, never ingested**; the encrypted backup is the one and only
way secret material leaves the live store, and it leaves as ciphertext.

Restoring a secret backup re-lands the envelopes, AVK-wrapped DEKs, and public
vault bindings unchanged. Restore never decrypts values or unwraps keys. An
authorized client must separately provide the matching AVK before local reveal;
restoring ciphertext cannot recreate a missing client key.

<a id="kms-loss-and-crypto-shred-posture"></a>

## Client-Key Loss And Recovery

The sealed plane roots sensitive values in the client-held AVK and per-field
DEKs. Losing every matching AVK copy and usable client recovery path makes the
values inaccessible; retaining backend ciphertext alone cannot recover them.
See [key-hierarchy.md](key-hierarchy.md),
[encryption-model.md](encryption-model.md), and [storage.md](storage.md).

- **The open plane is unaffected by AVK loss.** Memories, facts, primary flags,
  edit history, policies, group membership, messages, and audit remain ordinary
  data-at-rest and restore independently of the client vault key.
- **Key loss does not erase metadata/PII.** Secret labels,
  usernames/URLs/issuers, and audit/operator PII remain subject to their
  retention rules. Erasing that metadata is a separate action. See
  [data-model.md](data-model.md).
- **No managed break-glass decrypt.** Managed recovery restores service
  availability, operator account access, encrypted secret material, and the open
  plane — never plaintext secrets. There is no support path that decrypts secret
  values.
- **Recovery is client-side.** An authorized client supplies the matching AVK
  through protected local-key transfer, recovery-artifact import, or enrollment
  from another active installation. Password generation, decryption, and TOTP
  calculation remain in that active client.

For recovery-gated schema-56 rotation, the client decrypt-verifies an artifact
before commit; production certification requires an independent
recovery destination. Backend backups carry encrypted vault state and public
lifecycle metadata, never the client key or recovery passphrase/artifact.
This recovery contract does not claim to implement irreversible crypto-shred;
see [sealed-plane-acceptance.md](sealed-plane-acceptance.md).

## Client-Supplied Vectors

Vectors are optional derived data, never a source of truth. Migration `0032`
adds `memory_vector_profiles` and `memory_vectors`; both table streams and all
existing rows are included in every schema-32 account archive. Recall remains
fully functional in lexical mode when profiles or compatible rows are absent.

An authorized client supplies memory/query vectors under an immutable
provider/model/recipe/dimension/distance/normalization profile. The backend only
validates, stores canonical JSONB arrays, compares, exports/imports, and
deterministically blends them; it never contacts an embedding provider. Each row
is bound to the exact owner, profile, memory version, and content hash. Import
validates that binding, dimensions, finite values, vector/contract hashes,
chronology, and table completeness. Restore reports coverage rather than
scheduling server-side re-embedding. Any future pgvector/ANN projection is
rebuildable acceleration, not canonical archive data or a restore prerequisite.

## Identity Export And Import

The shipped customer surface is a whole-account logical archive:
`witself export` downloads `GET /v1/export` with the selected managed account's
operator credential. There is no customer `witself import` command. A separate
archive from the paired evacuation-export route is consumed by the
provision-token-authorized operator import for account moves; the customer
`purpose=self` artifact is not accepted there.

Usage archive recovery preserves the historical dimension syntax
`^[a-z][a-z0-9_]{0,63}$` for both events and hourly/daily rollups, including
dimensions such as `legacy_custom` that are outside the current ingestion
vocabulary. Import validates syntax, scope, and matching rollups without
renaming or discarding those dimensions; later exports preserve them unchanged.
The closed dimension vocabulary applies to new usage-event ingestion, so older
account archives remain restorable and portable without a data migration.

**Sealed-plane carve-out.** The whole-account archive includes portable
client-encrypted secret/TOTP state, public AVK bindings, and value-free lifecycle
history. It never includes a plaintext secret value or TOTP seed, an AVK, a
local key file, an enrollment private key, pairing/passphrase material, or a
recovery artifact. Sealed material is never embedded, recalled, placed in the
self-digest, or ingested either. See [key-hierarchy.md](key-hierarchy.md).

**Future sealed plaintext export (post-v0).** A plaintext secret/TOTP export is
not part of v0 and is tracked as a post-v0 candidate in
[post-v0-roadmap.md](post-v0-roadmap.md). This note records the constraints so
they are not lost if the feature is later built: any future plaintext sealed
export must be designed as a separate high-risk feature, distinct from the open
plane's first-class identity export, with explicit operator action and strong
confirmation, an audit `--reason`, least-privilege authorization, an optional
break-glass framing, redaction controls for support and diagnostics, and its own
design doc separate from this normal backup/export guidance. It would route
through the audited reveal ceremony, not `witself export`. See
[secret-model.md](secret-model.md) and [threat-model.md](threat-model.md).

Customer export rules:

- `witself export` emits the complete portable account archive as a gzip/tar
  stream with `manifest.json`, ordered JSONL table chunks, and a trailing
  `checksums.json`. Its manifest purpose is `self`; it carries neither a backup
  id nor an evacuation id.
- The command is account-scoped, not agent-scoped. It accepts `--account`,
  `--endpoint`, `--out`, and `--force`; without `--out` it chooses a dated
  `.tar.gz` filename for the selected account.
- The server permits an active, suspended, or closed account, takes a read-only
  `REPEATABLE READ` snapshot, and performs no reconciliation write or account-row
  lock. It allows only one concurrent self export per account.
- The CLI downloads beside the destination, verifies the manifest and every
  chunk checksum before installation, refuses to overwrite without `--force`,
  and preserves an incomplete or invalid download under an `.unverified` name.
- A permanently deleted memory exports only its value-free head tombstone and
  the complete `memory_deleted_references` retry-shield set. The tombstone binds
  receipt/idempotency hashes, prior version, deterministic scrub revision,
  purged row counts, and retry-shield count/digest; no purged version, evidence,
  relation, content-derived hash, locator, or raw retry key may reappear.
- Export must not include raw tokens.
- A redacted entry exports only its marker. Copies whose snapshot began before
  redaction can retain the original content; redact again after restoring or
  importing an older copy. See the Redaction section in
  [the transcript ledger](transcript-ledger.md#redaction) for the complete residual-copy
  limits.

Sensitivity handling (display-level, not encryption):

- `sensitive` facts and memories remain open-plane account data in the archive.
  There is no reveal ceremony or value-size split for identity data. `sensitive`
  is the open plane's lightweight redaction marker, distinct from the sealed
  plane: an actual credential belongs in a secret, whose value remains encrypted
  in the archive. See
  [facts-model.md](facts-model.md) and [secret-model.md](secret-model.md).

Operator-side archive import rules:

- The server-side evacuation import consumes the logical archive only through
  `POST /v1/accounts/{account_id}:import-evacuation`, with the provision token
  and exact evacuation id. It is account-wide and not exposed by the customer
  CLI.
- Importing facts re-applies primary promotion atomically, demoting any prior
  primary of the same logical kind so the at-most-one-primary invariant holds.
- Imported references are re-resolved and re-checked for authorization; a
  cross-agent or cross-group reference resolves only when policy permits.
- Import rejects a live memory carrying deletion metadata, a deleted memory
  with live version/evidence/relation rows, any non-idempotency or non-SHA-256
  deleted-reference row, and any retry-shield count/digest mismatch. This keeps
  a crafted archive from turning tombstones into a payload side channel or
  weakening delayed-retry protection.
- Import verifies that a complete supersession relation set matches its
  committed replacement count/digest and rejects an incomplete live set. A
  smaller historical set is portable only after the set was reverted and cannot
  become the current head; an exact retry then fails closed.
- The logical archive includes seven curation streams in dependency order:
  `memory_curation_lanes`, `memory_curation_cursors`,
  `memory_curation_requests`, `memory_curation_runs`,
  `memory_curation_run_inputs`, `memory_curation_actions`, and
  `memory_curation_mutations`. It also preserves curation attribution on memory
  versions/relations and fact candidates. Import validates owner scope, ids,
  request/run/action graph membership, plan/action hashes, result provenance,
  cursor streams, and receipt references before writing the graph.
- A schema-32 logical archive also includes `memory_vector_profiles` before
  `memory_vectors`. Import rejects missing streams, duplicate contracts/keys,
  cross-owner references, profile/dimension/normalization mismatches,
  content-hash or vector-hash mismatches, invalid components, and a profile or
  vector timestamp that predates its required source row.
- Active curation work never resumes across an archive boundary. Export retains
  enough state for audit and compensation, but import clears the lane's active
  run, interrupts an open/planned run and claimed request, removes the live
  lease, and reserves the next fencing generation. A destination client must
  claim fresh due work; an old source-cell fence cannot apply.
- Active direct-message processing also never resumes across an archive
  boundary. Import validates the delivery's processing shape and result-message
  scope. It preserves `completed` rows and their unique result links, but
  normalizes `claimed` rows to `available`, increments the generation, and
  clears `claim_id`, claim-key hash, and lease expiry. The source client's fence
  is therefore stale on the destination.
- Direct-message `causal_depth` is portable safety state, not a client hint.
  Schema-35 imports must match every reply's depth to parent plus one; legacy
  archive rows receive deterministic depths derived from their validated reply
  graph. Migration-0036 `failure_count` is also portable safety state and is
  preserved for available, claimed-normalized, and completed deliveries.
  Processing generation remains solely a stale-writer fence; interrupting an
  active import claim advances that fence without incrementing `failure_count`.
- Fan-out messages restore one immutable header plus their exact delivery
  snapshot; current realm membership is never re-resolved during import. Open
  request candidates therefore remain the original send-time set. Completed,
  released, and cancelled request claims retain their history and result links.
  A source-cell `reserved` or `claimed` request slot imports as cancelled
  history with its generation advanced, so no old worker can renew or complete
  it in the destination.
- Whole-account archives preserve every `agent_email_address_domains` route
  reservation. Schema-87 import rejects a missing original route, a route whose
  tenant/realm/agent/local-part does not exactly match its parent address, or a
  `(domain, local_part)` collision. Pre-87 imports synthesize only the original
  address domain; accepted legacy configuration is never treated as proof that
  a new mailbox was issued on that domain.

Periodic backups and customer `ExportAccountSelf` accept active, suspended, or
closed accounts and use read-only `REPEATABLE READ` transactions without an
account-row lock or reconciliation writes. Of these paths, only evacuation
export requires the account to be suspended or closed and holds the account-row
fence.

Before any ordinary, evacuation, or periodic-backup account archive writes
bytes, the exporter compares the live Goose migration version with the schema
embedded in its server binary. An out-of-date replica fails closed when the
database is newer and must be upgraded before retrying, rather than writing a
lossy archive whose manifest hides columns that replica cannot project.

Customer self exports and operator evacuation archives share the versioned
layout and checksum machinery, but their manifest identity and lifecycle fences
are distinct. The import route accepts the paired suspended/closed evacuation
archive with its exact evacuation ID, not the active-capable customer
`purpose=self` artifact; none of this implies a customer import command. See
[cli-command-surface.md](cli-command-surface.md).

### Explicit local sync archive extension

LC-S6B adds a separately versioned sync namespace, installed only when both
`WITSELF_RUNTIME=local` and `WITSELF_LOCAL_SYNC_SCHEMA=1` are selected. It does
not advance the core schema version. The namespace's installed version is a
durable database-wide requirement: clearing the selection does not remove DDL,
erase evidence, or permit a core-only export or import.

A sync-bearing manifest carries optional `sync_extension` with `version: 1`,
`schema_version: 1`, and the exact ordered `required_streams` list. These streams
also appear after the core streams in `tables`; checksums declare empty streams
explicitly. Core archives from databases without the namespace omit the field
and retain their original bytes. A core-only importer refuses the extra table
membership; a current importer refuses unsupported extensions, missing or
unknown streams, and sync archives when the destination namespace is absent.
A destination with installed sync schema refuses core-only archives. Install
the selected namespace explicitly before restoring its evidence; import never
implicitly runs DDL.

The sync registry preserves identity, operations and separately stored payloads,
immutable outcomes and public verifiers, sealed bundles, publication evidence,
counters, configured budgets, deletion knowledge, retained evidence and pins.
Current capture controls, database-principal capabilities, transaction admissions
and touches, and resource reservations are explicitly excluded. Import copies
historical evidence without enabling writers or transport; later capture
activation must establish fresh coverage and reconcile capacity reservations.
Backups include all portable sync streams and imply no independent witness or
whole-host recovery guarantee.

A destructive source finalization or an eligible account purge (including
purge preview) refuses with
`sync evidence prevents destructive finalization or purge` whenever the sync
namespace is installed. This conservative refusal applies even to empty streams
and survives configuration removal. LC-S6E/F must supply successor publication,
retained floors and terminal denial before destructive movement can be enabled.
The ordinary non-sync finalization and purge contract is unchanged. Sync schema
downgrades and databases ahead of the compiled sync version fail closed and
preserve data. Core `/readyz` remains independent; selected local processes
expose `/sync-readyz` for installed-versus-compiled sync schema readiness only.
This is not capture or convergence readiness; guards/capture are LC-S6C.

## Restore Scope

Restore should validate:

- Export/backup schema version (`witself.v0`).
- Integrity metadata of the backup or export.
- Migration compatibility between the backed-up database and the target
  `witself-server` build.
- Target realm/agent/account conflicts, including fact-name uniqueness and
  primary logical-kind uniqueness per owner.
- Whether the restore is a merge, a replace, or a new-realm/new-agent import.
- Every imported vector row has its matching immutable profile, exact live
  owner-scoped memory version/content hash, valid dimensions/components/hash,
  and valid chronology. An archive from before schema 32 may upgrade with zero
  vector coverage without blocking lexical recall.
- Sealed-field envelopes, AVK-wrapped DEKs, public vault bindings, and lifecycle
  rows restore consistently. Only an authorized client with the matching AVK
  can subsequently reveal values; restore never decrypts the envelopes.

Restore should reconstruct integrity-critical structures in dependency order:

1. Agents and groups, so ownership targets exist.
2. Group membership and admins, so group-scoped ownership and policy subjects
   resolve.
3. Transcripts, memories, evidence, lineage, and facts (with edit history),
   assigning owners and re-resolving `witself://` references.
4. Curation owner lanes and cursors, then requests, normalized runs, frozen
   inputs, actions, mutation receipts, and curation attribution. Active source
   leases are interrupted and fences advanced during import.
5. Fact primary flags, enforcing at-most-one-primary per logical kind per owner.
6. Policies, so the default-deny access surface is restored before cross-agent
   access resumes.
7. Messages and per-recipient delivery/read/ack state.
8. Public AVK bindings, secret metadata, sensitive-field envelopes, wrapped
   `secret_deks`, and value-free vault lifecycle rows in their archive
   dependency order. These restore as ciphertext and public metadata; no
   decryption occurs during restore.
9. Audit records, when included.

Open-plane restore does **not** require KMS or any key-material custody — there
is no plaintext-exposure exception to manage, because identity data is plaintext
by design. Sealed-plane restore re-lands ciphertext and wrapping rows and
requires the matching AVK in the authorized client for later reveal. A lost
client key cannot be recreated from the restored database (see
[Client-Key Loss And Recovery](#client-key-loss-and-recovery)).
Restore never exposes plaintext secret values. Restore and recovery actions are
audited.

## Managed Cloud Recovery

Managed Witself Cloud recovery focuses on restoring customer identity data,
encrypted secret material, and service availability.

- Recovery restores memories, facts (with primary flags), memory edit history,
  policies, group membership, group-owned records, messages, and audit for the
  affected realms.
- Recovery also re-lands encrypted secret envelopes, AVK-wrapped per-field
  DEKs, public vault bindings, and value-free lifecycle state. It never restores
  plaintext secrets or client AVK bytes. Secret values stay sealed until an
  authorized client provides the matching key and performs local reveal. See
  [Client-Key Loss And Recovery](#client-key-loss-and-recovery).

- **Open-plane** recovery does not depend on KMS key material; there is no
  scenario where identity becomes unrecoverable because a key was lost. Loss of
  the Postgres system of record and all its backups is the limiting risk for
  identity, which is why backups are the operational safeguard.
- **Sealed-plane** value recovery requires the matching client AVK or a usable
  client recovery path. Restoring the database alone cannot recover a lost AVK;
  the open plane remains independent of that client key.
- Lexical recall is immediately available after index rebuild. Restored vector
  coverage reflects the imported profile/rows and may be zero for an older
  archive; the backend does not schedule re-embedding.
- Operator account recovery may restore access to the account or realm
  administration surface, but it must not bypass authorization. Operator access
  to identity data after recovery is audited exactly like any operator override.
  See [operator-auth.md](operator-auth.md).
- Because identity data is plaintext, recovery and any support access to
  identity content follow the standard authorization, redaction, and audit
  rules; support diagnostic bundles redact identity content by default and never
  contain plaintext secret values, TOTP seeds/codes, or key material. See
  [audit-retention.md](audit-retention.md).

### Periodic logical account snapshots

The managed control plane can take independent, point-in-time logical snapshots
of routed accounts into the dedicated Cloudflare R2 bucket
`witself-backups`. This protocol is separate from cell evacuation:

- a backup reads an active account in one PostgreSQL `REPEATABLE READ`,
  read-only transaction and does not suspend it, alter placement, or write an
  evacuation marker. The transaction runs as
  `application_name = witself-export-backup` for its whole duration;
- every cell receives a `witself_bak_...` credential distinct from its
  `witself_prv_...` provisioning credential, and neither credential is accepted
  as the other authority;
- every generation has an immutable key of the form
  `accounts/<account>/<YYYY>/<MM>/<DD>/backup_<UTC-slot>.tar.gz`;
- the Worker streams the completed R2 object back through gzip, tar, manifest,
  per-chunk checksum, trailing-checksum, account, purpose, and backup-id
  validation before adding it to the per-account Durable Object catalog; and
- the source route and cell registration are pinned before export and checked
  again before catalog commit, so an account move cannot silently attribute a
  backup to the wrong source.

The backup manifest's `cell` field is the control plane's registered name for
the source cell. It can differ from `WITSELF_CELL_NAME` after re-registration
under a legacy registry name, as in the 2026-09-19 recovery: the serving cell's
environment name is `civo-sandbox-use1-serving`, while its registered name is
`civo-sandbox-usw2-dev`. The control plane sends that registered name in
`X-Witself-Backup-Cell`, alongside `X-Witself-Backup-ID`, and requires the cell
to echo both exactly before accepting the archive stream. A missing or different
cell echo cancels the stream and produces a retryable export failure.

Roll out this protocol change to **cells first, control plane second**. An old
cell does not echo `X-Witself-Backup-Cell`, so a new control plane rejects its
export. A new cell with an old control plane keeps the previous behavior: when
the header is absent, it stamps and echoes `WITSELF_CELL_NAME`. Manifest source
checks on commit and restore drills remain exact.

For every migration that builds indexes concurrently at startup, the cell roll
must not overlap a pre-migration backup, the nightly 00:00Z backup export, a
restore drill, or an in-flight evacuation import, because concurrent builds
wait for older snapshots.

Large accounts stream in bounded NDJSON chunks. Each completed chunk flushes
both gzip and the HTTP response; the outer gzip stream may contain sync flush
points, which ordinary gunzip/tar readers handle without a format change. The
cell logs each completed table's name, chunk count, row count, and elapsed time,
and warns when a source produces no row for 30 seconds. A stalled source cannot
emit a new data chunk until rows arrive; these warnings help distinguish source
stalls from transport failures. See [#555](https://github.com/witwave-ai/witself/issues/555).

Import reads each chunk row by row, using a fixed read buffer plus the largest
row (briefly twice a row that spans the buffer). Complete rows from a corrupt
entry may reach the importer before corruption is detected; the whole import
still fails and rolls back, and validation never commits.

The schedule is deliberately disabled by default when
`CP_ACCOUNT_BACKUPS_ENABLED` is absent or false. The committed Worker
configuration leaves this operator activation binding absent; set it as a
Worker secret only after the manual path is healthy so later code deployments
do not reset it. Enabling the cell export credential and enabling the
Cloudflare schedule are separate rollout steps. Manual fleet-token operations
make the path observable before the clock is activated. The
periodic scan is cursor-based and bounded, and every account/interval pair has
one deterministic backup id, so retries do not create mutable "latest" objects.
The pass resumes across intervals in directory order; at the five-minute cron,
capacity is 288 × page size accounts per one-day interval, reduced by pending,
archived and unrouted directory entries that also consume page slots.
Runtime defaults are one generation per 1,440 minutes, four accounts per scan
page, concurrency two, four stream attempts per generation, and 64 catalog entries per
account. Their bounded overrides are
`CP_ACCOUNT_BACKUPS_INTERVAL_MINUTES`, `CP_ACCOUNT_BACKUPS_PAGE_SIZE`,
`CP_ACCOUNT_BACKUPS_CONCURRENCY`, `CP_ACCOUNT_BACKUPS_MAX_ATTEMPTS`, and
`CP_ACCOUNT_BACKUPS_CATALOG_LIMIT`.

The fleet-authenticated `POST /v1/backups:run` accepts `account_id` and an
optional `scheduled_at` (default: now). It acknowledges the deterministic
minute-slot generation immediately and executes the export through the
Durable Object alarm. Every successful acknowledgement includes
`schema_version: "witself.v0"`, `account_id`, and the requested `backup_id`:

| HTTP | Status | Additional fields and meaning |
| --- | --- | --- |
| 202 | `accepted` | `scheduled_at`; this generation is pending or already in flight. |
| 200 | `committed` | `backup`; this exact generation is already in the immutable catalog. |
| 200 | `busy` | `current_backup_id`; another generation is pending, running, or retrying. Poll that id instead. |
| 200 | `failed` | `attempts`; this generation exhausted its attempts or failed terminally. |

Repeating the same `scheduled_at` minute slot is idempotent: an open job is
acknowledged again without replacing it or resetting its attempts, a committed
generation is returned unchanged, and the current failed generation is not restarted.
Omitting `scheduled_at` in a later minute selects a different generation.
Invalid `account_id` or unparseable `scheduled_at` retains HTTP 400.
Poll `GET /v1/backups/status?account_id=...`, checking `current_job.status`
and `last_committed_at`, until the selected id appears in the committed
catalog. Acceptance alone is not a completed backup.

Each backup attempt has two durable stages, executed in separate alarm
invocations. The `stream` stage completes the R2 multipart upload, persists
`current_job.stage: "verify"`, `streamed_at`, and `streamed_size`, then arms an
immediate alarm and returns. The fresh `verify` invocation reads the completed
object and performs the archive and source-identity checks before catalog
commit. A completed object found after an interrupted stream takes the same
verification path. Re-entering the verify stage after an interruption verifies
that object again without fetching another export.

Before each fresh stream, the job persists `current_job.attempt_object`, a
distinct R2 key derived from the scheduler's `object` by inserting `.a<attempt>`
before `.tar.gz` (or appending it if that suffix is absent). Verification and
cleanup use that exact persisted key, so a late deletion from an earlier
attempt cannot erase a later attempt's object. The scheduler's `object`, backup
identity, and `/start` input remain unchanged. The committed catalog entry's
`object` is the exact key that committed; consumers use that field rather than
deriving a key from `backup_id`. Legacy jobs without `attempt_object` use their
original `object` for recovery, verification, and cleanup.

`current_job.attempts` counts stream attempts and failed recovery HEAD probes
against `max_attempts`. Recovery arms its alarm and checks the persisted
attempt's object before starting another stream. A successful probe consumes
nothing, whether the object is present or absent; a completed upload resumes
verification without incrementing the count. A failed probe increments and
persists `attempts` and records `backup_recovery_probe_failed`. At the retry
budget it fails the generation with `backup retry budget exhausted`, retaining
the probe reason in `attempt_errors`; a probe that fails with an already
exhausted budget fails immediately without increasing the count. The persisted
`attempt_object` still names the last upload, so its attempt suffix may be
lower than the count after a failed probe. Each fresh stream also increments
and persists `attempts` before export.
`verify_attempts` is persisted before verification and permits at most two
verification invocations per streamed object, including interrupted invocations.
If both are used without a commit, the next invocation deletes the object and
returns to a stream retry, which consumes another stream attempt. An archive
integrity failure deletes the object and returns to a stream retry immediately.
Exhausting the stream budget makes the generation terminally failed. The stage
and verification fields are optional additions; jobs persisted before these
fields existed still validate and resume.

If the final catalog write persists but its acknowledgement fails, the worker
reloads durable state. An existing catalog entry for the same `backup_id`
remains committed, and the recovery alarm is cleared without recording a
failure or starting another attempt.

The stream watchdog allows 120 seconds without body-byte progress, below the
cell's 150-second write-stall guard, and 13 minutes overall. The verify stage has
its own 10-minute deadline. Both overall deadlines leave time to record a
retryable failure before the platform's 15-minute alarm wall-time limit;
stream deadline expiry records `export_overall_timeout`, and verify expiry
records `backup_verify_timeout`. An R2 deletion failure keeps the verify
checkpoint retryable; cleanup must finish before another stream begins, and
cleanup retries never run a third archive verification. A fresh stream uses a
new attempt key even if an earlier timed-out deletion is still in flight. After
the two verification invocations, `verify_cleanup_attempts` permits at most two
cleanup invocations, including interrupted calls. Exhausting that cleanup
budget fails the generation without cataloging or reusing the object.

The authenticated status read exposes `current_job.attempt_errors`, a bounded
list of at most eight `{attempt, stage, at, error}` records, newest last. Each
error is a bounded, value-free reason, without response bodies, URLs, headers,
credentials, or stack traces. Terminal failure carries this list into the
generation's `failures` record, preserving recent attempt evidence even when
`last_error` reports that the retry budget was exhausted. Older jobs may omit
the list. The `attempt` number identifies the charged stream budget position,
including failed recovery probes; object keys are not copied into these error
records.

Scheduled scans use the same asynchronous Durable Object `/start` path as
manual backups. A cron tick waits for dispatch acknowledgements, then records
its page and returns without waiting for exports. An acknowledgement must be
an OK HTTP response with `schema_version: "witself.v0"`, the requested
`account_id` and `backup_id`, and status `accepted`, `committed`, `busy`, or
`failed`. Only `accepted` and `committed` count toward `scan.accepted`;
`busy`, `failed`, and invalid acknowledgements count toward `scan.failed`.
The gauge `witself_control_plane_account_backup_pass_failed_accounts` exposes
that recorded pass's `scan.failed`: it counts dispatches without acceptance,
not backup execution failures. A missing acknowledgement does not prove that
the job failed or was never created; inspect its per-account status and catalog.
Exports and retries continue through the Durable Object's existing alarm
policy. The synchronous internal `/run` endpoint remains available for older
control planes, but the scheduler no longer uses it.

Health and previous-slot terminal-failure accounting still read each account's
status before dispatch. The current pass's acceptance does not attest a fresh
commit or clear stale health; check the selected generation in the committed
catalog after its alarm executor finishes.

The public health snapshot can reflect a previously stale account's recovery
within one five-minute scheduler tick, provided its pass is complete, has
available health and a nonzero stale count, and recorded at most 16 stale or
overdue accounts without truncation. On a tick that does not advance a page or
finish a pass, the scheduler re-reads those accounts with the configured
concurrency. The scheduler waits at most 120 seconds for the whole refresh and
starts no further reads or writes after that deadline. If every read succeeds,
it recalculates their stale status and commit ages. The oldest age retains
pass-time evidence for accounts not re-read and for still-stale accounts, but
drops a recovered account's old age. If `stale_accounts`,
`oldest_committed_age_seconds`, and `never_committed_accounts` match the effective
current health, including a valid refresh overlay, the scheduler skips the write
and preserves `computed_at`: that timestamp is when the snapshot's values were
last established, not when they were last confirmed.

The refresh writes only versioned overlay records at
`config:account_backup_health_refresh:<pass_started_slot>:<inverted_timestamp>:<random_version>`.
The pass timestamp uses fixed-width RFC 3339 UTC. The version timestamp is
`String(253402300799999 - Date.parse(computed_at)).padStart(15, "0")`, supporting
canonical UTC timestamps with four-digit years. Its fixed-width inversion makes
newer records sort first in KV's ascending key order. Each observation appends
32 lowercase hex characters from 16 bytes generated by `crypto.getRandomValues`,
so concurrent observations at the same tick have independent version keys.
Each randomly versioned record (never intentionally rewritten; a visible key
collision is retried a bounded number of times, but KV has no conditional put)
has an empty value, a three-day TTL, and metadata
containing `schema_version`, `identity`, and the five projected `health` fields.
The identity captures `slot`, `pass_started_slot`, `updated_at`, `complete`,
`cursor`, and `scanned` from the scan it refreshed. The refresh never writes the
scan record or deliberately reuses an existing version key.

Public metrics and the authenticated fleet route's scan projection obtain the
overlay with one KV list of the current pass prefix, limited to 32 records.
They select the lexicographically first valid matching key among those returned,
independent of response iteration or write arrival order. This selects the newest
timestamp; among equal timestamps, the lexicographically first random version
wins deterministically. The exact key format and its encoded timestamp must
match strictly validated metadata, all six identity fields must match the scan
exactly, and `computed_at` must be later than the scan health's timestamp.
Invalid or mismatched records are ignored without deletion. The newest-first
ordering keeps newer visible records on the first page even after a pass exceeds
32 records. A failed list or no eligible record leaves scan health unchanged.
KV list, like get, is eventually consistent, so selection remains limited to
the records visible in that bounded page, not a globally consistent latest value.
When a completed pass rolls into a new pass, the pass writer uses this same
selection once to carry the previous effective health into incomplete pages.
If selection fails, it carries scan-only health as before. Other page writes
do not read the overlay and still write the scan once per ordinary page.

Immediately before writing, the refresh repeats the same bounded list and skips
the write when a valid matching record has `computed_at` at or after the tick
time. Concurrent equal-time refreshes whose checks miss each other may both
publish distinct records; the deterministic tie rule selects their effective
health. A visible collision with the generated version key is never overwritten.
KV has no conditional put, so cryptographic randomness and visible-key checks
do not provide atomic create-if-absent or a mathematical uniqueness guarantee.
An already-issued put can finish after the 120-second deadline, but a delayed
older record cannot overwrite or sort ahead of a newer timestamp's record.
Records from an older pass have a different prefix
and cannot replace the current pass's records. Legacy snapshots without the
recorded list and truncated lists wait for a later pass. Failed status reads
or a timeout before the write preserve the snapshot for the next eligible tick.
`WitselfAccountBackupStale` can clear once the snapshot reflects recovery and no
other accounts remain stale. See the [account backup runbook](runbooks.md#operate-periodic-account-backups).

The Durable Object catalog is a bounded operational index, not the retention
authority. Cataloged R2 objects are not deleted when old catalog entries age
out. Configure the `witself-backups` bucket's access policy, multipart-abort
rule, generation retention, and any expiration policy explicitly before
activation. Preserve multiple verified generations and do not overwrite an
existing object. For a stronger 3-2-1 posture, replicate retained generations
to a second account or provider: R2 snapshots in the same Cloudflare account
are an independent logical copy, but not an independent administrative failure
domain.

The initial development policy for the `accounts/` prefix is 90-day lifecycle
expiration. The bucket also retains Cloudflare's default rule that aborts
incomplete multipart uploads after seven days. Do not apply a bucket lock to
the direct-write prefix yet: an upload that completes but fails archive
validation must remain deletable so the same deterministic generation can be
retried. Provider-enforced immutability requires a future staging-to-final
object promotion design; until then the application never overwrites a
cataloged generation.

These snapshots complement, rather than replace, each provider's PostgreSQL
PITR/final-backup controls. Provider recovery restores a whole cell quickly;
logical snapshots recover one portable account and catch archive/import
compatibility failures that a volume-level backup cannot.

#### Rollback-only restore drills

A restore drill selects one committed catalog generation and a registered cell
that is both `accepting=false` and free of live account projections. That drill
cell must explicitly enable `WITSELF_BACKUP_VALIDATION_ENABLED`; ordinary cells
leave it false.

The control plane re-reads and validates the R2 object, then sends it to the
cell with the dedicated backup credential. The cell runs the complete semantic
import with the archived account status, validates every graph and checksum,
forces all deferred PostgreSQL constraints, and deliberately rolls the
transaction back. The imported rows remain invisible outside that transaction.
That transaction runs as `application_name = witself-import-validation`;
evacuation imports run as `witself-import-evacuation`, and plain imports as
`witself-import-account`.
Only an exact rollback-validation acknowledgement is recorded in the backup
catalog. The drill never changes `acct:` or `archived:` routing and there is no
routine HTTP endpoint that commits a backup restore.

The control plane keeps a durable record of the latest drill per account,
available as `account.restore_drill` on the per-account backup status read.
One drill may run per account at a time; a concurrent POST returns HTTP 409
with that record. The default answer waits for completion; opt-in
`heartbeat: true` sends HTTP 200 after pre-flight and a newline every ten
seconds before one terminal JSON object, so inspect `validated: true` rather
than the status alone. Send no `Accept-Encoding` header to avoid buffering
heartbeat bytes through edge compression. Both framings return a `drill_id`
on success and the `X-Witself-Restore-Drill-ID` and
`X-Witself-Restore-Drill-Driver` headers after recording the drill. With
`wait: false`, an alarm drill returns HTTP 202 with its record immediately.

A drill whose record carries `driver: "alarm"` continues to a recorded outcome
whatever the client does. Its request only waits on the record. A drill whose
record has no `driver` field runs inside the request that started it, so the
client must stay connected until the answer arrives. An active client
disconnect (closing the connection, an interrupt, or the client's own timeout)
cancels a request-driven drill in either framing: any import already running
on the drill cell is cancelled and rolled back, and the record stays `running`
until its 30-minute deadline and then reads `failed` with `finished_at: null`.
Use a client timeout of 30 minutes for that path. A client that waits longer
can keep a drill running after its record reads `failed`. The heartbeat keeps
an intermediary that drops idle connections from closing a silent request,
but it does not make a request-driven drill safe to disconnect.
Do not rely on an undetected connection loss for a request-driven drill.

After a lost answer, do not start another drill while the record is `running`
or an earlier request-driven drill's request is still open. Confirm that the
record belongs to that request: its `drill_id` equals the
`X-Witself-Restore-Drill-ID` header if one arrived; otherwise its `backup_id`
and `target_cell` match the request and its `started_at` is not earlier than
the time the request was sent. An error answer without the drill-id header
means no drill was recorded. A 502 `restore drill could not be recorded` with
the drill-id header may still have been recorded: wait one minute, then read
the record and compare its `drill_id` to that header. For the request's own
record, a catalog `validations` entry for that backup and target cell with
`validated_at >= restore_drill.started_at` proves success regardless of the
record's state. Poll for at most 90 minutes from `started_at` for an alarm
drill, plus two minutes for its driver's final report, or 30 minutes for a
request-driven drill. An unreported drill becomes deadline-failed;
`state: "failed"` with `finished_at: null` identifies that projection, and a
late completion can still report its outcome until a new drill supersedes it.

The control plane drives an alarm drill from a Durable Object alarm of its own,
separate from the account's backup schedule, in short steps. The drill cell
runs rollback-only validation as a background job, one per account per cell,
and keeps a finished result for up to 30 minutes. The receipt waits for a
running export instead of failing. A drill cell that does not attest backup
validation protocol 2, including when its `/v1/version` cannot be reached,
gets a request-driven drill. `wait: false` refuses that path with HTTP 409
`asynchronous restore drill requires a target cell with backup validation protocol 2`
and records no drill.

The control plane keeps a value-free restore drill freshness summary across all
accounts, updated when a drill starts and when it finishes. It never records
which account. The public probe scrape exposes its timestamps, latest finished
result and unexpired running count only when periodic backups are enabled.
A catalog validation receipt alone does not update this summary.

A full disaster-recovery exercise that commits data must use a
disposable database or namespace under an operator-reviewed recovery procedure.
Destroy that disposable target after verification; do not turn the routine
drill endpoint into an account-import escape hatch.

The [avatar live acceptance record](agent-avatars.md#live-acceptance-record)
combines the shipped `witself export` self archive with a separate committed
backup generation and this rollback-only validation path. It checks a synthetic
agent's activated, rolled-back, rejected, reset, and compacted avatar lineage.
The result can attest **validated by rollback-only restore drill**; it cannot
claim a committed restore of the self export. There is no customer `witself
import` command, and an active account's non-backup archive is rejected by the
store's committed import path.

That harness's manual `POST /v1/backups:run` writes another R2 object and is a
billing-bearing operation requiring operator authorization before the live run.
An operator may instead wait for the next scheduled generation taken after the
synthetic lifecycle completes and run the drill against that exact generation.
A generation predating the synthetic agent cannot prove its avatar lineage.
This scheduled alternative uses the separate operator procedure; the harness
itself requests a new backup. It fences the returned minute-slot ID against a
post-lifecycle observation of the durable current job and catalog, refuses
explicit existing-object recovery, and requires the matching committed current
job before drilling. A later `exported_at` alone cannot prove a fresh database
snapshot.

### Scheduled restore drills (off by default)

The five-minute maintenance cron checks the weekly drill schedule after the
periodic backup tick settles. It is dark until the operator secret
`CP_RESTORE_DRILLS_ENABLED` is `true` (case-insensitive, with surrounding
whitespace ignored). While disabled, the drill tick reads only that switch and
returns; it touches no binding, creates no alarm and starts no drill. The four
`CP_RESTORE_DRILLS_*` settings are operator secrets, absent from the committed
Worker configuration.

The default window is Wednesday 16:00–20:00Z, including its start and excluding
its end. `CP_RESTORE_DRILLS_WEEKDAY` accepts 0–6 (Sunday–Saturday), default 3;
`CP_RESTORE_DRILLS_START_HOUR_UTC` accepts 1–18, default 16. The window is always
four hours and avoids 00:00–01:00Z. The required
`CP_RESTORE_DRILLS_TARGET_CELL` names the registered isolated validation cell,
currently `civo-sandbox-use1-backup`; it must match `^[a-z0-9-]{1,64}$`.
`CP_PUBLIC_ORIGIN` must already be an exact HTTPS origin without a trailing
slash or path. Invalid settings are refused, never clamped, and no binding is
touched outside the window.

The cron's `scheduledTime` selects the window, and the scheduler checks the
current clock again immediately before calling begin. A delayed tick that
reaches that point at or after the window end holds with `window_closed`.

Each window rotates through live account ids in sorted cyclic order after the
previous selected account, wrapping at the end. A one-account fleet can drill
that account each week. The tick lists only `acct:` keys, at most ten pages of
1,000 keys, then examines at most three candidates. It remembers the last
examined candidate so later ticks continue the search. Accounts beyond the
10,000-key listing cap are not covered by this rotation. The selected generation
is the largest backup id among catalog entries that pass the committed-catalog
validator.

A start requires all of these guards to clear:

- The directory, account backup and lifecycle objects, backup bucket, and cell
  coordinator bindings are present.
- When periodic backups are enabled, the persisted backup pass has
  `complete: true` and its `pass_started_slot ?? slot` matches the current
  pass slot. Both ticks calculate that slot with `backupJobIdentity`, the
  configured backup interval and the cron's `scheduledTime`. An earlier
  complete pass does not clear the guard. A failed or rejected backup tick
  also holds the drill tick with `backup_scan_incomplete`. With backups
  disabled, this scan key is not read.
- The freshness summary is absent or valid and has no unexpired running drill.
  A failed, hung, unparsable or invalid freshness read holds the start.
- The candidate has a valid live route to a cell other than the target, with
  neither a pending nor an archived directory entry.
- Its lifecycle status is readable and `operation === null`, so no move,
  evacuation or close is in progress.
- Its backup status is readable, has no pending, running or retrying export,
  has no running restore drill, and contains a valid committed catalog entry.

If a candidate already has a running restore drill, the tick stops with
`pending`/`drill_running`, keeps the rotation unchanged and starts no other
account. This account-level guard also holds when the freshness summary has
not yet recorded that running drill. Other ineligible candidates are skipped
within the three-candidate limit. Each new window clears the examined cursor
and resumes from the preserved rotation position.

The existing start checks also require a registered target marked
`accepting=false` and `backup_validation_target=true`, free of live account
projections. Scheduled starts always require the alarm driver and backup
validation protocol 2; there is no request-driven fallback. The scheduler never
commits restored data. The alarm performs the same rollback-only validation as
the manual drill and records its outcome in the account's `restore_drill` and
the value-free freshness summary. Successful validation also writes a catalog
`validations` receipt.

Fleet-authenticated `GET /v1/backups/status` exposes `restore_drill_schedule`
only while enabled and when no `account_id` is supplied. Per-account status
does not read or include this fleet record. Unlike the value-free freshness
summary, this operational record contains selected account and backup ids,
rotation cursors and a drill id; do not copy it to logs or public metrics. It
retains at most eight prior windows with only their window start, state and
drill id.

| Schedule state | Meaning |
| --- | --- |
| `pending` | No accepted start yet; the reason below explains a guard or retryable refusal. |
| `starting` | The selected candidate and generation were persisted before the start call. |
| `started` | The alarm drill start was acknowledged; its drill id links to the actual outcome. Later ticks that observe this record do not start in this window. |
| `start_failed` | The start failed for another reason; a fixed value-free error is retained and the rotation advances for the next window. |
| `start_unconfirmed` | The start may have happened, or a later tick found `starting` without a recorded outcome. It never retries in that window. |
| `no_eligible_account` | The bounded candidate list was exhausted without an eligible account. Later ticks that observe this record do not start in this window. |

| Pending reason | Meaning |
| --- | --- |
| `backup_scan_incomplete` | The enabled periodic backup pass has no complete record for the current slot, or the preceding backup tick failed or rejected. |
| `freshness_unavailable` | The existing freshness record could not be read or validated. |
| `drill_running` | The freshness summary or the candidate's account status shows a running drill, or the start refused because another drill is busy. The tick starts no other account. |
| `target_unavailable` | The start could not confirm alarm protocol support on the target. |
| `candidates_exhausted_this_tick` | Three candidates were examined without finding an eligible account; the next tick continues. |
| `window_closed` | The current clock reached the window end before begin; no start was attempted. |

The reason is null when none applies. Busy and protocol refusals preserve the
previous rotation position so the next tick can retry the same candidate;
a busy outcome must also preserve any newer stored rotation position.
After begin, every outcome write, including its retry, first re-reads the
schedule with a bounded read. If that window is already `started`,
`start_failed`, `start_unconfirmed` or `no_eligible_account`, the tick keeps
the stored record and logs only
`restore-drill-schedule: state=<stored state> reason=kept`.
The scheduler writes at most two successful schedule records per tick. Because
KV limits writes to roughly one per second per key, an outcome write is retried
once after 1,100 ms. If both attempts fail, the stored state remains `starting`
and the next tick marks it `start_unconfirmed`, avoiding a duplicate start.
Logs contain fixed states and reasons, never account, backup or drill ids.
These re-reads narrow overlapping-tick races, but KV has no compare-and-set;
the guards do not provide fleet-wide mutual exclusion for overlapping ticks
or manual drills. Follow the operating hold and manual-drill procedure in the
[runbook](runbooks.md#operate-periodic-account-backups).

### Realm email alias authority recovery

Realm email alias claims, permanent tombstones, reserved-name versions,
pending reviews, idempotency fences, lifecycle/plan intents, and their audit
sequence live in the global `RealmEmailAliasRegistry` Durable Object. Cell
archives preserve only the applied account projection; they cannot safely
reconstruct global uniqueness, reservations, or claim history.

The registry uses a SQLite-backed Durable Object, so Cloudflare provides a
[30-day point-in-time recovery API](https://developers.cloudflare.com/durable-objects/api/sqlite-storage-api/#pitr-point-in-time-recovery-api)
for both its SQL and key/value state. That is
a useful first-line rollback facility for a dark deployment, but a raw rollback
can erase tombstones or regress controller revisions created after the selected
bookmark. It is therefore not the production recovery contract.

The portable authority journal and bounded empty-target recovery foundation are
implemented. Each logical authority mutation durably appends a create-only,
hash-chained after-image to the dedicated private
`REALM_EMAIL_ALIAS_AUTHORITY_JOURNAL` R2 binding before an external projection
may become successful. An existing registry must first complete a bounded
bootstrap; later checkpoints use the same bounded scan. Bootstrap and
checkpoint first check what they can, then install a global authority-write
freeze for their full duration and leave it intact on failure. An operator can
[abandon a run that cannot finish](runbooks.md#abandon-a-run-that-cannot-finish).
The journal itself is never stored in the mutable account-archive or
periodic-backup buckets.

Recovery requires both authenticated platform-administrator authority and the
distinct `CP_REALM_EMAIL_ALIAS_RECOVERY_TOKEN`, plus a reason, idempotency key,
source stream, and exact expected sequence/hash. It always targets the named
Durable Object `recovery:<rear_id>` and refuses any nonempty or differently
bound object. Replay validates every create-only object and hash link through
the exact checkpoint head, validates the full authority digest and monotonic
registry/audit fences, reconstructs derived indexes in bounded pages, then
compares the complete derived result. A successful target becomes permanently
sealed against ordinary writes.

Recovery never merges into the live authority object and never changes the
fixed `global` authority object, any alias gate, or either canonical delivery
gate. There is deliberately no cutover endpoint or deployment selector. A
future incident that genuinely requires cutover needs a separately designed
and reviewed promotion protocol. Alias activation remains off until a
successful restore drill and the other acceptance prerequisites complete.

### Switch the PostgreSQL database image to GHCR

Publication and cell activation are separate. The release's `mirror-postgresql`
job publishes approved content to `ghcr.io/witwave-ai/images/postgresql`. It first
checks for the digest in GHCR and reuses it for the new release tag, copying from
Docker Hub only when that digest has not yet been mirrored. A mirror failure
does not block publication of the server release; it blocks selecting that
release's missing mirror tag.
The backup and serving cells currently have different upstream digests; the
release preserves both with tags `VERSION-civo-sandbox-use1-backup` and
`VERSION-civo-sandbox-use1-serving`. Never substitute one cell's tag for the other.
`images/postgresql/mirror.json` records the reviewed digests, the known original
source tag, `latest`, and each pinned image's version from its image config
labels. The digest determines the exact image content; neither `latest` nor the
chart version establishes the PostgreSQL build version.

Schedule the switch in a maintenance window. Changing the registry/repository
changes the StatefulSet pod template and restarts PostgreSQL even though its
image bytes remain identical. Expect about one minute of server outage while
both server replicas crash-loop as PostgreSQL restarts, as documented in the
serving-cell overlay; two replicas and PDBs do not mask this database outage.
Collect fresh, verified backup evidence for both cells immediately before the
switch, following the
[Civo backup procedure](#civo-postgresql-pre-migration-backup), with the intended
target release. Always pass that evidence with `--backup-evidence`; never use
`--no-schema-change` for this restart operation.

A cell that has never been provisioned has no database and no StatefulSet to restart. Its first PostgreSQL pin is written with `scripts/roll-cell.sh CELL VERSION --first-sync --postgres-image` (see [the runbook](runbooks.md)), which refuses unless the catalog records the cell as unprovisioned, no kube context for it exists and its API host cannot be resolved.

After the first release containing the mirror:

1. Open the `witwave-ai` organization's GitHub Packages page, select
   **images/postgresql**, open **Package settings**, and change its visibility
   to **Public** once. This is the same manual visibility step as the backup
   image. The rollout resolver and cell kubelets pull anonymously; private
   package access is not sufficient. Verify anonymous resolution before rolling.
2. Require the target server release to be published and the separate mirror
   job to succeed, including its source/destination digest checks, signatures,
   SBOM attestations, and provenance. A published server release alone does not
   prove mirror availability. Use a reviewed checkout containing this
   generator and the target `vVERSION` tag locally. A tag that predates the
   mirror or an absent/inaccessible mirror cannot be selected by the helper.
3. Roll and verify the backup cell first through the same helper and normal
   reviewed GitOps process. Its PostgreSQL content remains at its own digest.
   Then prepare the serving cell switch:

   ```sh
   VERSION="${RELEASE_VERSION:?set the published version without v}"
   scripts/roll-cell.sh civo-sandbox-use1-serving "$VERSION" --postgres-image \
     --backup-evidence "${BACKUP_CELL_EVIDENCE:?set the backup-cell evidence directory}" \
     --backup-evidence "${SERVING_CELL_EVIDENCE:?set the serving-cell evidence directory}"
   bash scripts/gitops-cell-values.sh --check
   bash scripts/test-helm-rollout.sh
   bash scripts/test-roll-cell-gate.sh
   ```

   For the backup-cell step use `civo-sandbox-use1-backup` in the same command.
   Keep both fresh evidence arguments for each cell's switch. The helper updates
   the server release pins too, so assess the whole release. Add `--backup-image` only if
   also selecting that release's separate backup tool image.
4. Review the generated diff: only the server release pins,
   `apps.civoPostgres.image.{registry,repository,tag,digest}`, and
   `apps.civoPostgres.allowInsecureImages: true` should change (plus backup image
   pins if explicitly requested). The PostgreSQL digest must remain unchanged.
   The Bitnami chart requires this explicit verification bypass for a reviewed
   mirror; it applies to all child containers, including the metrics exporter.
   Do not edit the overlay, catalog, backup schedule, or Secret references.
5. Complete the owner's commit, full gate, review, and merge; reconcile Argo in
   the scheduled maintenance window. Wait for the PostgreSQL restart and the
   expected roughly one-minute server crash-loop to settle. Verify database and
   server readiness, the PostgreSQL container's GHCR
   reference and digest, and confirm backup/monitoring health before proceeding.
   Retain the previous generated values for an owner-reviewed Git revert if
   image pulling fails; reverting can restart PostgreSQL again and restores the
   Docker Hub dependency.

Ordinary server rolls and generator checks/writes preserve the selected
PostgreSQL registry, repository, and tag; the overlay owns its digest. Repeat
`--postgres-image` to select another release's mirror tag; the helper refuses a
digest that changes the current cell's content.
This procedure does not upgrade PostgreSQL. The chart package and optional
metrics-exporter image still depend on their existing upstream registries.

For a future PostgreSQL image change, edit the cell's digest in
`internal/gitopsvalues/overlays/<cell>.yaml.tmpl` and its matching digest and
upstream metadata in `images/postgresql/mirror.json`, then run
`bash scripts/gitops-cell-values.sh --write`. Publish a release and require its
mirror job to succeed before using
`scripts/roll-cell.sh CELL VERSION --postgres-image` with fresh backup evidence
to select the new release tag.
After a cell has switched to GHCR, `--write` propagates the new overlay digest
while preserving the old release tag, producing `:<old tag>@<new digest>`.
The new digest may be unavailable in GHCR until the next release mirrors it;
complete publication and the `--postgres-image` roll before reconciling this
intermediate values change.

### Enabling the clean-stop hook on a cell

Enabling the clean-stop hook on a serving cell is an operator decision. Take a
restore-verified backup first, then set that cell's
`switches.postgres_fast_shutdown: true` in `.gitops/cells/catalog.yaml` and run
`make gitops-cell-values` before the reviewed roll.

The roll that applies the hook still stops the database the old way once:
expect `automatic recovery in progress` on that one start. After the hook is
applied, prove it with one deliberate `kubectl delete pod` of the PostgreSQL
pod. Read the server log for `database system is shut down` and, on the next
start, `database system was shut down at`. A `FailedPreStopHook` warning event
is expected on a clean stop because the hook's own exec ends when the server
exits. Do not use `kubectl rollout restart`: it edits the template that Argo CD
self-heals.

### Scheduled PostgreSQL backups

The cell apps chart includes a **default-off** logical dump every six hours to
Cloudflare R2, outside the Kubernetes provider. The checked-in
`.gitops/cells/catalog.yaml` sets `switches.postgres_backup: true` for
`civo-sandbox-use1-serving` and keeps
it `false` for `civo-sandbox-use1-backup`. These desired-state switches do not
prove live backup acceptance. Publishing the purpose-built image changes
neither switch and provisions no credentials or bucket policy.
This is **not PITR**: there is no WAL archive or recovery between dumps, and a
healthy schedule has a recovery point of about 6 hours plus dump time. It does
not replace the separate pre-migration backup and restore-validation gate below.

`witself-postgresql-backup` runs at 03:00, 09:00, 15:00, and 21:00 UTC with
`concurrencyPolicy: Forbid`, no automatic retry, a one-hour deadline, and one
successful/three failed Job records retained. It streams
`pg_dump --no-owner --no-privileges | gzip | age -r`
to the S3 API. Plaintext dump files are never written. Each object is first
uploaded with an `.incomplete` suffix and promoted within the same bucket/prefix
only after every pipeline stage succeeds and R2 reports a nonzero encrypted
object size. The final object is
`<prefix>/<cell>/<UTC-timestamp>-<pod-uid>.sql.gz.age`. Failed attempts try to
remove the staging object; interrupted uploads may leave incomplete objects or
multipart uploads for operator cleanup under the existing bucket policy.

The fallback `apps.civoPostgres.backup.legacyImage`, `postgres:18-alpine3.23`,
supplies `pg_dump`, `psql`, Bash, and gzip. The chart defaults `backup.image`
to an empty object, which selects this fallback; legacy scalar image values
remain supported. In either case, the Job installs `age` and `aws-cli` from the
image's signed Alpine repositories at startup. It needs outbound HTTPS to those repositories
and R2, and starts as root for package installation. Package availability
remains a runtime dependency in this mode; a failed install fails the Job and
records a failed attempt when the telemetry database remains reachable.

The purpose-built `ghcr.io/witwave-ai/images/witself-postgres-backup` image
instead installs exact `age` and `aws-cli` versions during its release build,
on a digest-pinned PostgreSQL 18 Alpine base. It is published for amd64 and
arm64 with the same signing, BuildKit provenance, and SBOM attestation path as
the server image. Configure an image object with `repository` and `tag`, and
optionally `digest`; a nonempty digest takes precedence over the tag. This
mode checks the required tools and fails closed if any are missing, without
running `apk` or falling back to package installation. It still needs database
and R2 connectivity. Tool preflight failures happen before telemetry writes;
inspect Job failures and backup freshness when no attempt row exists. The
container security context and backup schedule remain unchanged.

The dump uses the read-only `witself_backup_dump` login; run telemetry
uses `witself_backup_metrics`, with write privileges only on its dedicated
table. The Job receives neither a PostgreSQL administrator credential nor a
Kubernetes API token.

After the first successful release containing the backup image, switch the
serving cell through the generator:

1. After the first release publishes
   `ghcr.io/witwave-ai/images/witself-postgres-backup`, an operator must set
   that GHCR package's visibility to **public** once in its package settings.
   Both the digest resolver and the kubelet pull anonymously; the resolver
   does not consult operator registry credentials. Until the package is
   public, `scripts/roll-cell.sh CELL VERSION --backup-image` refuses with
   `registry manifest unreachable`.
2. Verify the release workflow completed, including publication, signature,
   provenance, and SBOM checks for both architectures of the backup image.
   Use a reviewed checkout containing these chart/generator changes and the
   target `vVERSION` tag locally. Do not select a release predating this image.
3. Run the existing schema rollout gate with the explicit image opt-in:

   ```sh
   VERSION="${RELEASE_VERSION:?set the published version without v}"
   scripts/roll-cell.sh civo-sandbox-use1-serving "$VERSION" --backup-image \
     --backup-evidence "${BACKUP_CELL_EVIDENCE:?set the backup-cell evidence directory}" \
     --backup-evidence "${SERVING_CELL_EVIDENCE:?set the serving-cell evidence directory}"
   bash scripts/gitops-cell-values.sh --check
   bash scripts/test-postgres-backup.sh
   ```

   For a release proven unable to advance the database schema, replace both
   evidence arguments with `--no-schema-change`. The script verifies image
   support in the local target tag, resolves both release index digests, and
   writes them together. It updates the server release pin as well as the
   backup pin; it does not enable the backup switch. No cell overlay edit is
   needed. Existing backup pins survive normal regeneration and ordinary
   server rolls; see **Keeping the backup image pin current** below for when
   to repeat `--backup-image`.
4. Review the serving cell's generated diff: the server release pin and
   `apps.civoPostgres.backup.image` should be the only changes. Keep the
   schedule, switches, and Secret references unchanged. Follow the normal
   owner-reviewed commit, gate, merge, and GitOps reconciliation process.
5. If backups are already enabled, wait for reconciliation and use the initial
   Job procedure below, avoiding overlap with another backup. Verify the Job
   uses the reviewed image digest, completes, records a final encrypted object
   and successful telemetry, and passes a disposable restore. If backups are
   disabled, complete the separate activation steps below first. An image pin
   alone is not backup acceptance.

**Keeping the backup image pin current.**
`TestCommittedBackupImagePinsCarryReleasedTools` fails when a cell's release
backup pin carries older `age` on either `x86_64` or `aarch64`, older `aws-cli`,
or a different PostgreSQL base than its own server release builds. The
append-only ledger records each distinct tool set at its first release. The
Dockerfile selects an exact `age_version` for each architecture in its
`case "$(apk --print-arch)"` block, rejects unsupported architectures, and
installs `"age=$age_version"` with one pinned `aws-cli` revision. Release
0.0.337 pins `age=1.3.2-r1` on both architectures and `aws-cli=2.34.63-r0`;
0.0.336 still used `age=1.3.2-r0` on `x86_64`. Release 0.0.342 keeps those pins
and moves to the current `postgres:18-alpine` digest, upgrading `brotli-libs`,
`libcurl` and `zlib` to their Alpine 3.24 security fixes. With
`backupImageMaxPatchLag` set to 20, the test also refuses pins
more than 20 patch releases behind that server, or from an older minor or major
release. The rules live in `internal/gitopsvalues/backup_image_tools.go`.
Cells with backup off are checked too (`backupImageCheckBackupOff = true`).

The test runs in `go-rest` in CI and in the release workflow. A stale committed
pin blocks every PR's `go` check and publication of any tagged release, including
a security release, until it is re-pinned. Only age and aws-cli are pinned in the Dockerfile;
the rest of the image is whatever Alpine served on the build day. The distance
limit refreshes those packages even when the tool pins are unchanged. The
weekly security scan (`scripts/security-scan.sh`, run by
`.github/workflows/security-scan.yml`; see
[Weekly scheduled run](release-and-build.md#weekly-scheduled-run)) scans the
committed backup pin of each live cell with backups enabled and reports known
vulnerabilities in it.
The guard trusts the pin's tag; its match to the digest comes only from
`scripts/roll-cell.sh`'s resolver.

To re-pin at the cell's current release, set `CURRENT` to the cell's
`apps.witselfServer.imageTag`, then run:

```sh
scripts/roll-cell.sh CELL "$CURRENT" --backup-image --no-schema-change
```

The server pins do not change, so the no-schema-change attestation holds. The
diff must change only `backup.image.tag` and `backup.image.digest`; at the same
release the tag may already match. Then follow step 5 above. Re-pinning ahead
of the limit keeps trains green. If a train's serving wave would break a rule,
that wave's PR checks fail. Close that PR, roll the cell by hand with
`--backup-image` and the same gate arguments, and finish the wave as a
hand-finished wave. Production's roll from 0.0.321 to a release at or after
0.0.330 must add `--backup-image`.

If only the backup image must roll back while the server stays put, revert the
standalone re-pin change when that is how the pin moved. If the pin moved
together with the server, restore only the three
`apps.civoPostgres.backup.image` lines from the values file before the roll
(`git show <commit>:.gitops/cells/<cell>/values.yaml`). This is the one sanctioned
edit of a generated file until FU134-8 supplies a generator path. Run
`bash scripts/gitops-cell-values.sh --check`; it still passes because generation
keeps an existing pin. In the same change, add a reviewed entry to
`backupImagePinExceptions` with the cell, the exact restored tag and the reason.
Remove the entry when the cell is re-pinned at a fixed release.

For operator activation on a provisioned cell:

1. Provision the database roles and telemetry table once, before enabling the
   CronJob. These are operator tasks, separate from the two Secrets and catalog
   switch; the Job cannot provision or repair its own privileges. Using the
   existing authorized administrator connection, run the checked-in SQL in the
   indicated databases with `ON_ERROR_STOP` and a transaction:

   ```sh
   psql --no-psqlrc --set=ON_ERROR_STOP=1 --single-transaction --dbname=witself \
     --file=.gitops/charts/apps/files/postgres-backup-dump-role.sql
   psql --no-psqlrc --set=ON_ERROR_STOP=1 --single-transaction --dbname=postgres \
     --file=.gitops/charts/apps/files/postgres-backup-metrics-role.sql
   ```

   The first script grants SELECT on current public tables/sequences and on
   future public objects created by `witself`. Additional schemas or object
   owners require equivalent explicit grants. The second creates
   `witself_ops.backup_runs` in `postgres` and grants its dedicated writer
   SELECT/INSERT/UPDATE. The SQL query reuses the chart's existing exporter
   credentials and `postgres` database; those credentials are not given to the
   backup Job. If the exporter login is customized, grant that login schema
   USAGE and table SELECT separately. Both scripts fail on existing role/schema
   names rather than overwrite unknown configuration. Review existing state
   before retrying provisioning.

   Set each new login password privately with interactive psql
   `\password witself_backup_dump` and `\password witself_backup_metrics`;
   keep those passwords out of shell arguments, Git, and command output. Supply
   the same passwords in the Secret below.
2. Create these **two backup Secrets** in the PostgreSQL namespace (`witself`),
   using the [Cell operator Secrets (SOPS) workflow](runbooks.md#cell-operator-secrets-sops)
   for the managed Civo cells. Commit only whole-document encrypted artifacts;
   never commit their plaintext contents. The SOPS custody identity is separate
   from the PostgreSQL backup encryption identity described below.

   | Default Secret name | Keys |
   | --- | --- |
   | `witself-postgresql-backup-age` | `recipient`: the age public recipient; keep the private identity outside the cell and backup bucket |
   | `witself-postgresql-backup-r2` | `access-key-id`, `secret-access-key`, `endpoint` (HTTPS R2 S3 endpoint), `bucket`, `prefix`, `dump-password` (for `witself_backup_dump`), `metrics-password` (for `witself_backup_metrics`) |

   Values `apps.civoPostgres.backup.ageRecipientSecretName` and
   `apps.civoPostgres.backup.r2SecretName` can reference other names; only names
   are rendered. Use an existing operator-selected bucket and a separate cell
   prefix. The R2 credential needs upload, multipart, object metadata/read,
   copy, and delete operations used for staging and promotion. This slice adds
   no retention policy or second destination.
3. Set that cell's single `switches.postgres_backup` to `true` in the catalog and
   run `make gitops-cell-values`. The generated values enable the CronJob,
   existing PostgreSQL exporter's custom query, and
   `platform.monitoring.postgresBackupAlerts.enabled` together. The chart
   enables the exporter if needed, but the switch does not enable a
   ServiceMonitor, monitoring stack, or alert receiver. Rules render only when
   the backup switch and `platform.monitoring.enabled` are both enabled.
   `civo-sandbox-use1-backup` therefore gets dumps and exporter telemetry but
   **no page** while its monitoring stack remains off. The serving cell's
   generated values enable monitoring and alerting with the PagerDuty
   receiver, so both backup alerts reach PagerDuty; its service configuration
   determines paging urgency. Follow the normal reviewed GitOps rollout.
   No account-snapshot switch, including `CP_ACCOUNT_BACKUPS_ENABLED`, is involved.
4. Once GitOps has converged, run an initial Job so activation does not wait for
   tomorrow's schedule:

   ```sh
   kubectl --context "$CELL_CONTEXT" -n witself create job \
     --from=cronjob/witself-postgresql-backup "postgres-backup-initial-$(date -u +%s)"
   ```

   Verify Job completion, a final encrypted R2 object, its successful telemetry
   row, and a disposable restore before recording backup acceptance. On a
   monitored cell, also verify the exported metrics and alert-rule loading;
   record paging acceptance only after receiver delivery is separately proven.
   Do not run manual Jobs concurrently with scheduled Jobs in the 03:00, 09:00,
   15:00, or 21:00 UTC windows; Kubernetes' `Forbid` applies only to Jobs created
   by the CronJob controller.

The chart's existing Bitnami `postgres_exporter` supports custom SQL queries;
it has no textfile collector or Pushgateway. The Job inserts one row per attempt
in `witself_ops.backup_runs` in the exporter's `postgres` database. Each row
records `started_at`, `finished_at`, `succeeded`, encrypted `bytes`,
`object_key`, and bounded `error_text` containing a static failure stage rather
than command output or database content. Only complete upload, promotion, and
staging cleanup record success. The exporter exposes:

- `witself_postgres_backup_last_success_timestamp_seconds`: latest successful
  completion, or zero before any success.
- `witself_postgres_backup_last_attempt_timestamp_seconds`: latest attempt's
  start time, or zero before any attempt.
- `witself_postgres_backup_last_attempt_succeeded`: `1` for success, `0` for a
  completed failure, and `-1` for an unfinished attempt or no attempts.
- `witself_postgres_backup_failures_total`: count of completed failed attempts.

A killed Pod can leave an unfinished row. Missing Secrets or a database outage
can prevent any telemetry update, so the absence/staleness alert remains
necessary. This table is outside the `witself` logical dump and starts fresh on
a replacement cluster after provisioning.

When the rules render, `WitselfPostgresBackupStale` (critical) fires after five
minutes without a successful-backup series, with a zero last-success timestamp,
or with a success older than 8 hours. A never-successful backup therefore alerts
after activation. `WitselfPostgresBackupFailed` (warning) fires immediately for
a completed failed latest attempt, or when an unfinished attempt exceeds 7,200
seconds (the chart's maximum configurable deadline). It remains firing until a
later attempt replaces the failure; a historical failure count or exporter
restart alone does not trigger it. The next attempt replaces the failed result
while it runs, which ends the match, and the rule holds the warning for ten
minutes from the first evaluation that no longer sees the failure
(`keep_firing_for: 10m`). When that attempt's failure is seen before the hold
ends, a failure that persists across attempts stays one warning; when the
attempt is still unfinished at the end of the hold, the warning clears and
fires again if the attempt then fails. After a successful attempt the warning
clears ten minutes after the rule first saw that attempt running. Both rules
are absent when backup or the monitoring stack is off.

Both alerts take the incident route and carry their severity to the receiver.
One failed dump is a warning because the previous dump still bounds the
recovery point; the overdue backup is the critical alert. Firing alerts only
deliver to the receiver when the independent receiver policy is active, and
what a warning does there (a low-urgency incident, for example) is the
receiver's own setting.

Restore into a **new, empty, disposable database first**, using a compatible
PostgreSQL major with required extensions (including pgvector) already available.
Provision the destination database and its owner separately; this dump omits
cluster roles and ownership/ACL commands. With R2 credentials supplied privately
to the operator's AWS CLI and a separately held age identity:

```bash
set -o pipefail
aws --endpoint-url "$R2_ENDPOINT" s3 cp "$ENCRYPTED_BACKUP_S3_URI" - \
  | age --decrypt -i "$AGE_IDENTITY_FILE" \
  | gzip --decompress \
  | psql --no-psqlrc --set=ON_ERROR_STOP=1 --single-transaction "$RESTORE_DATABASE_URL"
```

For the scripted check, supply `RESTORE_DATABASE_URL` privately in the environment,
keep shell tracing disabled, and use a regular age identity file accessible only
to its owner:

```bash
scripts/verify-scheduled-backup-restore.sh \
  --object "$ENCRYPTED_BACKUP_S3_URI" --endpoint-url "$R2_ENDPOINT" \
  --age-identity-file "$AGE_IDENTITY_FILE"
```

Use `--file PATH` instead of `--object` and `--endpoint-url` for an already
downloaded encrypted object; the input file is preserved. Add
`--expect-schema-version N` to require a particular migration version.
`PASS` proves the object restores into an initially empty target and passes
schema-version, table, index and constraint checks with an exact row total; it
does not provide application-level validation or the pre-migration manifest
contract. Failures print a static reason; `--keep-workdir` retains the private
diagnostic directory and prints its path for operator inspection. Dispose of the
target database separately after the check.

Check schema version, extension state, constraints/indexes, and application data
before any operator-approved cutover. A successful upload is not evidence of a
successful restore. Scheduled dumps do not claim the pre-migration script's
restore-verified manifest contract.

### Civo PostgreSQL pre-migration backup

The backup script accepts three reviewed Civo cells. The two sandbox cells use
standalone PostgreSQL on in-cluster persistent volumes.
`civo-sandbox-use1-serving` in NYC1 is the serving cell.
`civo-sandbox-use1-backup` is the empty, isolated rollback-only
drill target, registered `backup_validation_target=true` and `accepting=false`;
do not place or commit restored accounts there unless it is deliberately
reclassified.
Before changing either cell's GitOps image or chart to a release that may
advance the schema, create a separate logical
backup with [`scripts/civo-pre-migration-backup.sh`](../scripts/civo-pre-migration-backup.sh).
This is a hard gate for both databases in the selected pair, including its
serving cell. The examples show the default pair of `civo-sandbox-use1-backup`
and `civo-sandbox-use1-serving`. An account-level R2 snapshot or the existence
of the persistent volume does not satisfy it.

The script is intentionally narrower than a general database administration
tool:

- it accepts only the reviewed Civo cell names and an explicit kubeconfig
  plus context, then verifies that context against the cell label on the Argo
  CD PostgreSQL Application;
- it selects exactly one Ready PostgreSQL primary and runs only read-only
  `psql` probes and `pg_dump --format=custom --serializable-deferrable`, with
  `default_transaction_read_only=on`; it does not create, alter, or delete a
  database or Kubernetes resource in the source cell;
- it reads the database password only inside the PostgreSQL container from the
  chart's mounted password file. The password is never copied to the operator
  host, placed in an argument, printed, or written to the artifact;
- dump bytes stream directly through `age` without writing a plaintext dump
  file. With `--restore-storage volume`, the restored plaintext database lives
  on Docker's disk until the volume is removed. The artifact directory,
  encrypted dump, checksum, and manifest are owner-only, and the script
  refuses a source-checkout destination, a symlink, or a group/world-accessible
  destination or key file;
- it calculates the SHA-256 of the completed ciphertext and writes an exact
  backup identifier, checksum, source schema version, target release, script
  checksum, and restore-image ID to a JSON manifest; and
- it decrypts the artifact directly into `pg_restore` in a network-isolated
  local PostgreSQL container whose major version exactly matches the source
  and whose data directory is on a tmpfs or a named Docker volume. The restore
  image must make pgvector available, while the restored database's
  installed-extension state must exactly match the source. The restore must
  match the source schema version and have no invalid indexes or unvalidated
  constraints.
  The script removes the exact labeled container and, in volume mode, the
  exact labeled volume. It proves their absence before the manifest changes
  from `pending` to `verified`.

The restore image must already be present locally. The script resolves the
supplied reference to its immutable Docker image ID and runs with
`--pull=never`; image acquisition and review are a separate operator step.
Provide a reviewed pgvector image for the source PostgreSQL major, preferably
by digest. The example `pgvector/pgvector:pg18` is a tag for PostgreSQL 18. The
manifest records the immutable image ID.
The script discovers the live source major and verifies that the local image
matches it, and verifies `vector.control`, before dumping. It then verifies the
extension is available and that its installed state in the disposable database
matches the live source. The age
identity must be held separately from the encrypted backup. A public recipient
file containing a private key is rejected.

Before creating the backup directory or running `pg_dump`, the script reads
the source database size and estimates the required restore space. It adds
one eighth of the source size for growth, twice the source size plus 64 MiB
for WAL (capped at 2048 MiB), and 52 MiB for initialization and filesystem
overhead to the source size.

The procedure assumes the operator has exclusive control of one local Docker
daemon for the run, with nothing else creating, renaming, or removing
`witself-pgverify-*` containers or volumes on it. Volume mode refuses a
non-local endpoint. Run the script in the foreground with normal signal
handling, without `nohup` or backgrounding.

Use `--restore-storage tmpfs` (the default) when Docker's total memory covers
the estimate plus 512 MiB. The check does not subtract memory used by other
containers, so stop them first or use volume mode. The script keeps the 4 GiB
tmpfs for smaller restores and rounds larger estimates up to whole MiB for the
mount size. Tmpfs pages can be swapped to disk, inside the VM on Docker Desktop
or to host swap on Linux.

Use `--restore-storage volume` when the database exceeds the tmpfs memory
budget and Docker has enough free disk space for the estimate. Use this mode
only on a machine with full-disk encryption. The plaintext database lives inside
the VM disk on Docker Desktop. Docker Desktop keeps that disk under the user's
home by default, and its location is configurable. The preflight checks free
space inside the VM disk, so also check the Mac's free space. On Linux the
database lives at `<DockerRootDir>/volumes/<name>/_data`.
Removing the volume does not securely erase its contents. Deleted blocks can
persist in the disk file, snapshots, or host backups.

Run the procedure once per cell immediately before changing GitOps. Store the
output outside the repository on a protected backup volume.
The serving database exceeds a typical Docker Desktop memory budget, so its
command selects volume mode while the small backup cell uses the tmpfs default.

```sh
VERSION="${RELEASE_VERSION:?set release version without the v prefix}"
BACKUP_ROOT="${WITSELF_PRE_MIGRATION_BACKUP_DIR:?set an existing mode-0700 directory outside the checkout}"
AGE_RECIPIENTS="${WITSELF_BACKUP_AGE_RECIPIENTS:?set an owner-only public-recipient file}"
AGE_IDENTITY="${WITSELF_BACKUP_AGE_IDENTITY:?set the matching owner-only age identity file}"
RESTORE_IMAGE="${WITSELF_BACKUP_RESTORE_IMAGE:?set a preloaded same-major PostgreSQL image or digest}"

scripts/civo-pre-migration-backup.sh \
  --cell civo-sandbox-use1-backup \
  --kubeconfig "${WITSELF_CIVO_USE1_KUBECONFIG:?set the owner-only kubeconfig}" \
  --context "${WITSELF_CIVO_USE1_CONTEXT:?set the exact context}" \
  --release "$VERSION" \
  --output-dir "$BACKUP_ROOT" \
  --age-recipient-file "$AGE_RECIPIENTS" \
  --age-identity-file "$AGE_IDENTITY" \
  --restore-image "$RESTORE_IMAGE"

scripts/civo-pre-migration-backup.sh \
  --cell civo-sandbox-use1-serving \
  --kubeconfig "${WITSELF_CIVO_USE1_SERVING_KUBECONFIG:?set the owner-only serving kubeconfig}" \
  --context witself-civo-sandbox-use1-serving \
  --release "$VERSION" \
  --output-dir "$BACKUP_ROOT" \
  --age-recipient-file "$AGE_RECIPIENTS" \
  --age-identity-file "$AGE_IDENTITY" \
  --restore-image "$RESTORE_IMAGE" \
  --restore-storage volume
```

For `civo-prod-use1-serving`, substitute its cell name, kubeconfig and context. Start with tmpfs and use volume mode if the preflight refuses.

For each cell, preserve the `.dump.age`, `.sha256`, and `.json` files together
and record the manifest's exact `backup_id` and `ciphertext_sha256` in the
private rollout record. The gate passes only when both manifests report
`restore_verification.status = "verified"` for the intended release and each
sidecar checksum still matches. A failed drill deliberately leaves the
encrypted artifact marked `pending`; do not roll the cell from that artifact.

The script does not restore into the live cell. Any destructive recovery from
one of these artifacts still requires explicit approval, a coordinated write
freeze, a separately reviewed restore plan, and a new destination. After the
rollout and its rollback window, retain or expire the encrypted bundle under
the reviewed backup-retention policy; never commit it to Git.

#### Clean up after an interrupted restore check

An interrupted run can leave the restore container (either mode) and, in volume mode, the volume.

The script pins the Docker context for the run unless `DOCKER_HOST` is
nonempty, and it refuses to certify cleanup if the daemon changes. With a
nonempty `DOCKER_HOST`, volume mode uses that host and ignores
`DOCKER_CONTEXT`; tmpfs mode does not require a local socket. If Docker stops
answering, the script waits. Interrupt it. If the script still does not end,
stop it with `kill -9 <script PID>`, because its cleanup ignores ordinary
signals. Once Docker answers again, follow the cleanup procedure below.

Before treating an empty listing as proof of absence or removing any object,
confirm that your commands reach the same Docker daemon the run used. Compare
`docker context show` (or the `DOCKER_HOST` value if the run used one) and
`docker info --format '{{.ID}}'` with the run's `Docker context:` and
`Docker daemon:` lines. Once they match, look up the objects using the
interrupted run's backup ID. The backup ID is in the run's
`Creating encrypted backup <backup id> from <cell>...` line and is the name of
its directory under the output directory; a wrong ID lists nothing, which is
not proof of absence.

```sh
docker ps --all --filter "label=com.witwave.witself.backup-id=<backup id>"
docker volume ls --filter "label=com.witwave.witself.backup-id=<backup id>"
```

Confirm each leftover's backup-id label. Remove the matching container first,
then the matching volume in volume mode:

```sh
docker rm --force --volumes <container>
docker volume rm <volume>
```

#### Scripted verification of retained pre-migration evidence

`witself-admin backup-evidence verify` is the scripted, fail-closed form of
the manifest gate above. It re-validates retained artifact directories
offline — no network, cluster, database, or control-plane access, and it
never decrypts an artifact.

An older `witself-admin` rejects volume-mode evidence and rejects any artifact
above 4 GiB in either mode. For both cases, use a release that includes the
updated verifier or, until then, a build from a main checkout that does. Export
the binary's absolute path as `WITSELF_ADMIN_BIN` because the train changes directory before
verification. If building it, run the snippet from the root of that checkout;
with a release binary, omit the `go build` line.
Verify both selected databases before starting the rollout, proceed only on
PASS, and keep the same binary for both waves. A schema-changing release
follows the founder-approved two-wave procedure in the runbook, with its
maintenance-window and database-setting requirements; the release chain covers
only the sandbox pair under its documented prerequisites.
For `--max-age`, use the same value as `--evidence-max-age` if you override it.
The evidence age must be at or below the limit when the second wave runs.
The verification example shows the default sandbox pair.

```sh
export WITSELF_ADMIN_BIN=/absolute/path/to/witself-admin
go build -o "$WITSELF_ADMIN_BIN" ./cmd/witself-admin &&
"$WITSELF_ADMIN_BIN" backup-evidence verify \
  --release "${RELEASE_VERSION:?without the v prefix}" \
  --max-age 24h \
  --cell civo-sandbox-use1-backup --cell civo-sandbox-use1-serving \
  "$BACKUP_ROOT/${BACKUP_ID:?set the backup-cell backup ID}" \
  "$BACKUP_ROOT/${SERVING_BACKUP_ID:?set the serving-cell backup ID}"
```

For the production pair, use `--cell civo-sandbox-use1-backup --cell civo-prod-use1-serving "$BACKUP_ROOT/$BACKUP_ID" "$PRODUCTION_SERVING_EVIDENCE_DIR"`, where `PRODUCTION_SERVING_EVIDENCE_DIR` is the production cell's evidence directory. A manual roll of the shared backup cell for the production pair must pass `--evidence-cells civo-sandbox-use1-backup,civo-prod-use1-serving` to `scripts/roll-cell.sh`; without it the helper verifies the default sandbox pair.

The command exits 0 only when every gate property holds for every selected
cell (by default every reviewed cell; `roll-cell.sh` selects the pair it rolls): the exact `witself.civo-pre-migration-backup.v1` schema with no
unknown fields, duplicate keys, or trailing data; a `verified` restore
drill whose restored schema version equals the source schema version, with
zero invalid indexes, zero unvalidated constraints, a matching pgvector
state, and a cleaned disposable target; the intended `target_release`; a
ciphertext whose size and SHA-256 match both the manifest and the sidecar
checksum file; internally consistent timestamps up to five minutes in the
future; and owner-only permissions on the artifact directory and all three
files. A `pending` manifest, a tampered or truncated artifact, a renamed
directory, an extra file in the artifact directory, duplicate evidence for one
cell, or a missing cell all fail closed with a nonzero exit.

The output includes the report schema, the intended release, the result,
counts, and bounded failure classifications. It omits artifact paths, backup
IDs, cell names, checksums, and manifest contents, so it is safe to keep with
rollout evidence. The verifier checks the exact three-file layout and streams
ciphertext hashing in constant memory. It rejects more than 32 GiB of
ciphertext to bound hashing work. That
limit exceeds the largest volume currently provisioned for a reviewed cell
(30 GiB). Review the bound before provisioning a larger volume.
`--evidence-out FILE` additionally writes the same report as JSON, creates
the file with mode 0600, and never overwrites an existing file. Record it
alongside the manifest's `backup_id` and
`ciphertext_sha256` in the private rollout record. `--cell CELL` (repeatable)
narrows the required-cell set within the three reviewed cells for partial checks;
other cell names are rejected. `--max-age DURATION`
optionally rejects evidence older than an operator-chosen bound; the standalone
verifier has no default age limit. The roll scripts apply a 24-hour bound by
default. Their `--evidence-max-age DURATION` override accepts only positive whole
hours or minutes (`<N>h` or `<N>m`, decimal digits without leading zeros), up to
`72h` or `4320m`; it cannot disable the bound and is invalid with
`--no-schema-change` or `--first-sync`. `release-chain.sh` and `roll-train.sh`
forward an explicit override unchanged on the backup-evidence route. The train
checks evidence when each wave runs, so evidence that ages out between waves
blocks the later wave. The command verifies retained evidence; it does not
replace running the backup script, and a passing summary is not a
substitute for the encrypted artifacts themselves. `scripts/roll-cell.sh`
runs this command automatically on the directories passed with
`--backup-evidence` and refuses to edit a cell's values pins on any nonzero
exit.

### GCP Cloud SQL pre-migration backup

Before a managed GCP rollout can start a binary that may advance the database
schema, create and verify one on-demand Cloud SQL backup. `VERSION` omits the
Git tag's `v` prefix, and `CELL` is the exact GitOps cell name:

```sh
VERSION="${RELEASE_VERSION:?set release version without the v prefix}"
PROJECT="${GCP_PROJECT:?set GCP project ID}"
CELL="${WITSELF_CELL:?set Witself cell name}"

INSTANCE="$(
  gcloud sql instances list --project "$PROJECT" \
    --filter="name~'^witself-${CELL}-db-'" \
    --format='value(name)'
)"
test -n "$INSTANCE"
test "$(printf '%s\n' "$INSTANCE" | wc -l | tr -d ' ')" -eq 1

BACKUP_DESCRIPTION="pre-v${VERSION}-migration-$(date -u +%Y%m%dT%H%M%SZ)"
gcloud sql backups create \
  --project "$PROJECT" \
  --instance "$INSTANCE" \
  --description "$BACKUP_DESCRIPTION"

BACKUP_ID="$(
  gcloud sql backups list \
    --project "$PROJECT" \
    --instance "$INSTANCE" \
    --filter="description='$BACKUP_DESCRIPTION'" \
    --sort-by='~enqueuedTime' \
    --limit=1 \
    --format='value(id)'
)"
test -n "$BACKUP_ID"

gcloud sql backups describe "$BACKUP_ID" \
  --project "$PROJECT" \
  --instance "$INSTANCE" \
  --format='yaml(id,status,type,description,enqueuedTime,startTime,endTime)'

test "$(
  gcloud sql backups describe "$BACKUP_ID" \
    --project "$PROJECT" \
    --instance "$INSTANCE" \
    --format='value(status)'
)" = SUCCESSFUL
```

Record the instance name and backup ID in the private rollout record before
changing GitOps. GCP cells using the development/minimal database profile have
automatic backups disabled, so an on-demand backup is a hard rollout gate for
them. Create this backup before a schema-changing rollout even when scheduled
backups are enabled; do not assume that a recent scheduled backup has completed.

Once any new server process begins or completes a schema migration, do not
downgrade to an older server binary. Keep the feature gate off and ship a
forward fix. Restoring the pre-migration backup is a destructive recovery
action, not an automatic deployment rollback: it requires explicit operator
approval, a coordinated write freeze, and a separate restore plan.

## Self-Hosted Recovery

Self-hosted operators own:

- Database backup and restore, including memories, facts, primary flags, memory
  edit history, curation queue/run/receipt state, policies, group membership,
  group-owned records, messages, message audience snapshots, open request
  coordination state, and audit.
- Migration-0032 client-vector profile/row backup and restore.
- Object/blob backup and restore when used.
- Migration version tracking and upgrade ordering. See [storage.md](storage.md).
- Client-vector profile retention for every vector row; no backend
  embedding-provider configuration exists.
- Public vault bindings and encrypted lifecycle-state backup. Matching AVK
  custody, enrollment, rotation, and recovery artifacts remain client
  responsibilities; backend backups never carry client key material. See
  [key-hierarchy.md](key-hierarchy.md) and
  [self-host-support.md](self-host-support.md).

- Terraform state protection. See
  [terraform-infrastructure.md](terraform-infrastructure.md).
- Helm values and Kubernetes Secret protection. See
  [helm-chart.md](helm-chart.md).
- Disaster recovery execution and rehearsal.

For the **open plane** there is no KMS key-retention obligation and no scenario
where lost key material makes identity unrecoverable. If a self-hosted operator
loses the Postgres system of record and all backups, identity data is lost; this
is the single operational failure mode for identity that self-hosters must guard
against. For the **sealed plane**, there is an additional, deliberate failure
mode: if every matching client AVK and usable recovery path is lost, Witself
cannot recover the affected secret values or TOTP seeds, while the open plane
remains recoverable from Postgres. Production self-host support is
paid or contracted once backup/restore, migrations, upgrade, observability, and
disaster recovery are real. See [self-host-support.md](self-host-support.md).

## Tenant Migration Between Cells

Witself deploys as a fleet of independent cells under a thin global control
plane; a tenant has exactly one home cell at a time. Moving a realm/account from
cell A to cell B is a deliberate, bounded operation — not continuous
replication — and it **reuses the backup/export posture on this page unchanged**
rather than adding a parallel data-movement path. See
[deployment-cells.md](deployment-cells.md) for the cell topology and the
control-plane repoint that completes a move.

Migration is dual-plane, matching the two postures above:

- **Open plane (memories + facts + curation + messaging)** moves through the
  operator-side whole-account evacuation export/import described in
  [Identity Export And Import](#identity-export-and-import), not through a
  customer `witself import` command. Identity data travels in clear by design,
  so no KMS custody is involved. Migration-0032
  client-supplied vector profiles/rows move in the same archive under the
  [Client-Supplied Vectors](#client-supplied-vectors) validation rules.
- **Sealed plane (secrets + TOTP)** moves as unchanged sensitive-field
  ciphertext, AVK-wrapped DEKs, public vault bindings, and value-free lifecycle
  state under the account archive fence. Neither cell unwraps keys or reveals
  values; no source-cloud or destination-cloud KMS operation is needed. The
  authorized client must separately possess the matching AVK after import. See
  [Sealed-Plane Secret Backup](#sealed-plane-secret-backup),
  [key-hierarchy.md](key-hierarchy.md), and [storage.md](storage.md).

Agent-email mailboxes, messages, aliases, permanent domain-route reservations,
send controls, outbound messages, provider-event receipts, and recipient
suppressions are account spine state. They move in the implemented whole-account
logical archive, not a per-agent identity artifact. Freeze
export/import and cell movement during any mixed-version wave until every
possible destination accepts the source archive schema. For schema 90 that
means every destination understands the schema-89 outbound streams and the
schema-90 rule that all three rate-bucket tables are cell-local exclusions.
For schema 91, the destination must also have its own configured cell-storage
singleton and active triggers. That singleton is not imported: destination
triggers reconstruct its charge from the portable rows and fail the whole
account import if the destination cannot admit them. Capacity must be checked
before cutover alongside archive-schema compatibility; increasing a cell safety
boundary is a separately reviewed infrastructure change, not an account move.

After both planes land in cell B, the control-plane realm/account -> home-cell
mapping is repointed and clients re-resolve to cell B. Migration emits
`tenant.migration_started`, `tenant.migration_completed`, and
`tenant.migration_failed` (see [audit-retention.md](audit-retention.md)).

**Open decisions.** The migration cutover mechanism is not yet fixed: a brief
read-only freeze on cell A while the final delta moves, versus dual-write +
reconcile across both cells during the transition. The
placement/migration unit (account vs realm) is likewise open. Both are tracked
in [deployment-cells.md](deployment-cells.md) and are not resolved here.

## Restore Checklist

A managed or self-hosted restore should proceed in this order:

1. Confirm the target `witself-server` build and its expected migration version.
2. Restore the Postgres system of record from backup.
3. Start the target build against the restored database while the destination
   remains out of service. Database-backed server/worker startup applies the
   embedded forward Goose migrations under the shared migration lock; a failure
   aborts startup. See [storage.md](storage.md).
4. Restore object/blob storage when used.
5. Rebuild the derived full-text index. Restore schema-32 vector profiles and
   rows through the validated archive streams; rebuild any future ANN
   projection separately. For an older archive, report zero vector coverage.
6. Restore server configuration and reconnect to storage. No backend embedding
   provider is involved.
7. Verify that sealed-field ciphertext, wrapped DEKs, public AVK bindings, and
   value-free lifecycle rows restored consistently. Do not unwrap keys during
   restore. For subsequent client reveal, the authorized client must separately
   provide the matching AVK through local-key transfer, recovery-artifact import,
   or enrollment. See [key-hierarchy.md](key-hierarchy.md).

8. Verify integrity invariants: fact-name uniqueness per owner, at-most-one
   primary per logical kind per owner, group membership and admins, policy
   bindings (default-deny surface), memory edit-history continuity, curation
   request/run/action/receipt ownership and attribution, inactive imported
   leases with reserved fences, message delivery/read/ack state, completed
   processing/result links, preserved deterministic failure counts, and
   interrupted active message claims with advanced generations. For schema 87,
   also verify every agent-email address has its original domain route, every
   additive `(domain, local_part)` remains globally reserved, and no restored
   legacy route was synthesized for a post-cutover mailbox.
   For schema 89 or newer, verify realm/agent send controls, outbound messages,
   provider-event receipts, recipient suppressions, reply provenance, and
   terminal versus unresolved state. For schema 90, also verify that inbound
   realm/account and outbound minute/daily/recipient rate debt was not imported;
   the destination must begin with fresh cell-local limiter state.
   For schema 91, verify exactly one destination-local
   `agent_email_cell_storage_capacity` row, confirm its configured thresholds,
   and reconcile `root_rows`/`counted_rows` plus the logical byte charge against
   the five counted mail tables. A logical account archive must never contain or
   overwrite the source cell's singleton.
9. Confirm lexical recall works. Confirm restored hybrid recall and reported
   coverage when compatible vector rows exist; zero coverage remains a supported
   lexical fallback, not an unsupported memory service.
10. Verify health and readiness probes and metrics. See
    [observability-and-operations.md](observability-and-operations.md).
11. Confirm restore/recovery audit events are present, including any
    `key.rotated` and sealed-plane events when the sealed plane is enabled. See
    [audit-retention.md](audit-retention.md).

## Restore drill archive pull protocol

Restore drills pull the committed archive from the control plane. Pushing it in
the Worker-to-cell request can exceed Cloudflare's plan-dependent request body
limit, even when the cell accepts larger streams. Streaming the archive as a
Worker response avoids that request upload boundary.

For each drill, the account Durable Object mints a random 256-bit bearer
capability with a 30-minute TTL, bound to the committed backup object, ETag,
size, source cell and target cell. Only a SHA-256 hash indexes the stored
capability. Consumption marks it used durably before returning its object
identity; expired and used entries are opportunistically removed. A failed
or interrupted pull requires a new drill and capability, not a retry of the
same token. The public archive route shares the public IP limiter (300 requests
per 60 seconds, keyed by `CF-Connecting-IP`) before accessing capability storage.
Throttles return 429 with `Retry-After: 60`; other failures retain the uniform 404.

The Worker sends the target an empty validation POST with the archive URL,
capability and size headers described in [API routes](api-routes.md). The public
archive URL uses the origin of the fleet request that started the drill.
The cell requires an explicit HTTPS origin allow-list setting,
`backup.validation.archiveOrigin` (for example `https://self.witwave.ai`),
rejects redirects, and verifies the advertised download length before returning
its existing rollback-only validation acknowledgement. The Worker still checks
the exact acknowledgement and target isolation before recording a receipt.
It allows 20 minutes for the cell request. Rejected acknowledgements report only
the cell's fixed `error` string, sanitized to printable ASCII and capped at 120
characters; other responses report `missing exact acknowledgement`.

Startup rejects a nonempty
`WITSELF_BACKUP_VALIDATION_ARCHIVE_ORIGIN` unless it is HTTPS with a host and
no path, query, fragment, or userinfo. One trailing slash is removed. Empty
keeps legacy body validation available but leaves pulls unconfigured. The startup
line reports only whether archive pulls are configured, never the origin.

Roll out cells first, including the drill cell's archive origin configuration,
and the control plane second. The cell retains legacy request-body validation
for older Workers; the new Worker has no push fallback. The generated backup-cell
field is `apps.witselfServer.backup.validationArchiveOrigin`; the apps chart maps
it to `backup.validation.archiveOrigin` once the cell's server chart is 0.0.310 or
newer, so the value is inert until the cell rolls. Confirm the rendered
ConfigMap contains `WITSELF_BACKUP_VALIDATION_ARCHIVE_ORIGIN`. Never log archive
capabilities or archive URL query strings.

## Related Docs

- [requirements.md](requirements.md)
- [data-model.md](data-model.md)
- [storage.md](storage.md)
- [deployment-cells.md](deployment-cells.md)
- [memory-model.md](memory-model.md)
- [facts-model.md](facts-model.md)
- [secret-model.md](secret-model.md)
- [totp-2fa.md](totp-2fa.md)
- [encryption-model.md](encryption-model.md)
- [key-hierarchy.md](key-hierarchy.md)
- [secret-size-and-attachments.md](secret-size-and-attachments.md)
- [access-policy.md](access-policy.md)
- [security-groups.md](security-groups.md)
- [inter-agent-messaging.md](inter-agent-messaging.md)
- [self-hosting.md](self-hosting.md)
- [self-host-support.md](self-host-support.md)
- [helm-chart.md](helm-chart.md)
- [terraform-infrastructure.md](terraform-infrastructure.md)
- [observability-and-operations.md](observability-and-operations.md)
- [audit-retention.md](audit-retention.md)
- [operator-auth.md](operator-auth.md)
- [cli-command-surface.md](cli-command-surface.md)
- [threat-model.md](threat-model.md)
- [implementation-plan.md](implementation-plan.md)
- [post-v0-roadmap.md](post-v0-roadmap.md)

## Evacuation archive transport (protocols 2 and 3)

The protocol-3 transport change itself leaves schema 98 unchanged: deploy the
control plane first, then protocol-3 cells with
`roll-train.sh VERSION --no-schema-change …` only when the release contains no
schema changes. Releases containing migrations 0099/0100/0101 require the schema-change
procedure described above. See
[the rollout matrix and mixed-version rules](deployment-cells.md#account-evacuation-transport-rollout).

For protocol-2 and protocol-3 targets, the lifecycle Durable Object issues a
single-use, 30-minute capability for each new import start. Only its SHA-256
hash is stored, bound to account, evacuation, target cell, R2 object, ETag and
size. The target pulls `GET /v1/archives:pull` at the operation's pinned origin:
configured `CP_PUBLIC_ORIGIN`, otherwise the initiating request's origin;
older operations fall back to configured `CP_PUBLIC_ORIGIN`.

Protocol 3 starts a cell-side job with a 20-second inline wait and a 90-second
start-call timeout. Alarm ticks poll every 60 seconds, with a 15-second poll
request timeout. Operator requests poll inline every 10 seconds for up to
120 seconds per account (maximum requested inline budget 240 seconds). The
cell job and its download client default to 3 hours. The control plane flags
jobs older than 3.5 hours from their first start for operator attention while
continuing to poll for a receipt. Absent or retryable failed jobs use exponential
backoff from 60 seconds to 30 minutes; after six attempts they retry on a
6-hour cadence and need operator attention. Capacity 503 honors `Retry-After`
(clamped to 60 seconds–30 minutes), without charging an attempt. Re-running
`witself-admin cells restore` immediately re-drives a non-running job even
before its backoff expires. Polls never mint or present a capability.

Each server replica runs at most one import by default. A PostgreSQL session
advisory lock owns the job across replicas; receipts survive a lost response.
The session uses TCP keepalives (30-second idle, 10-second interval, six probes)
for approximately 90-second detection of a vanished pod without a FIN. Shutdown
cancels downloads and statements and closes the pinned session. A replacement
job uses a fresh capability and re-downloads; spools are ephemeral per pod.

Protocol-2 targets retain the 30-minute synchronous import contract and
15-minute download client. Their alarm-resumed import still risks Cloudflare's
15-minute alarm wall-time cap. Lifecycle export now streams and verifies in
separate alarm invocations; a connected `/run` still does both inline. The stream
checkpoint records the completed R2 object's ETag and size, and verification
checks that identity before and after reading the full object at rest. Placement
policy travels with the checkpoint. Objects without a stream checkpoint are
never adopted. There are at most three stream attempts and three verification
attempts; an exhausted budget aborts and reactivates the account on the source.
A thrown stream or verification error aborts immediately, including a
non-integrity verification error. Two cases do not abort: an invocation that
finds it has lost durable ownership stops without touching the operation, and
a failed `/v1/version` probe of the source ends the tick before an attempt is
counted.
Only an invocation cut without an exception resumes from its durable checkpoint.
The watchdog still allows 120 seconds without export-byte progress and 60 minutes
overall; verification-only ticks disarm the idle timer. Each alarm invocation
still faces the platform's 15-minute cap. Up to six cut attempts can therefore
leave the source suspended for about 90 minutes, plus scheduling overhead and
any wait for a lingering cell-side export before abort is acknowledged.
The cell bounds that wait to about 150 seconds after writes stop draining.

The 2026-09-27/28 measurements below are **BACKUP exports**, using a read-only
snapshot with no account row lock; they are not evacuation rehearsal evidence.
Cell-request timings were reconstructed from Prometheus, and verify/commit times
from the remaining ledger interval, rather than retained per-table export logs.

| Run (UTC) | Executor | Cell export | Verify + commit | Total |
| --- | --- | --- | --- | --- |
| 2026-09-27 10:30 manual | alarm | 257.1 s | approximately 48–54 s | 5 m 11 s |
| 2026-09-27 06:09–06:40 manual attempts | alarm | 283.8, 290.6, 290.6, 291.2 s | failed later | — |
| 2026-09-28 00:00 nightly, first request | cron → `/run` fetch | 669.5 s | did not commit | — |
| 2026-09-28 00:00 nightly, second request | alarm (inferred) | 346.2 s | approximately 128 s | approximately 7 m 54 s |

The two-attempt reading of the nightly run and the founder attribution remain
inferences: metrics have no account label, and the live backup job attempt
counters were not read for this review. The 16-minute ledger span includes overlapping
exports; it is not one invocation and did not exercise the 15-minute cap.
For the 327 MB archive, clean rates were 1.12–1.27 MB/s; 346.2 s was 0.94 MB/s
with overlap. The 669.5 s rate of **0.49 MB/s is an upper-bound artefact**: that
request overlapped its successor and outlived its consumer. At that artefact
rate, 15 minutes carries about 440 MB; it is not a proven sustainable rate.
Conservatively, an archive above about **400 MB** is not proven to fit one stream
tick and needs evacuation rehearsal evidence or the cell-side asynchronous
export follow-up. Time a real evacuation using the new stream/verify log lines;
an evacuation holds the account row lock and performs reconciliation writes.
Use the [large-account operator sequence](runbooks.md#account-moves-in-a-chosen-order).

Protocol-3 import no longer requires a connected operator request. First-start
archive validation still reads the entire R2 object and is residual alarm-cap
exposure; a successful pass is cached only for the same operation and ETag.
Download-only, import-only, validation, stream and verification measurements
must come from drill logs, not the combined drill duration.

The cell validates exact HTTPS origin, capability grammar and size (up to 8 GiB)
before network access, refuses redirects, and spools before import. Both download
clients retain the two-minute per-read deadline and pinned HTTP/1.1 transport.
Start and status require provision-token authentication. Inline responses send
newline heartbeats every 10 seconds and finish with an exact acknowledgement,
a running object, or a value-free error; HTTP 200 alone is not completion.
Receipt replay omits `archive_schema_version` because no manifest was read.

`WITSELF_BACKUP_VALIDATION_ARCHIVE_ORIGIN` governs validation and import pulls;
configure it on serving and validation cells. Legacy request-body imports and
backup drills are unchanged. Protocol-1 targets accept legacy pushes only up
to 90 MiB; larger archives require protocol 2 or 3.
