# Witself Context Hydration, Teaching, and the File Bridge

Status: implemented self-digest, managed teaching, foreground memory-checkpoint
handling, and bounded automatic hydration for the current runtime contracts,
with target session-command and file-bridge extensions. Witself remains a service
reached through its API, CLI, or MCP; supported installed hooks put bounded
open-plane context and value-free lifecycle control into the model where the
runtime exposes a model-visible output channel. Value-free messaging, email,
and avatar attention checkpoints share that hydration path. The two-way file bridge
(`digest emit` / `ingest`) remains future work. Updated 2026-07-15.

Target amendment (accepted 2026-07-14): managed runtime integration performs
automatic Witself digest/recall and same-turn narrative capture as described in
[narrative-memory-and-curation.md](narrative-memory-and-curation.md). Any later
native-only capture language is current implementation history, not the target.

This doc is the canonical home for hydration, teaching, and file interop. The
underlying payloads are pinned in [memory-model.md](memory-model.md) (memories,
recall, salience) and [facts-model.md](facts-model.md) (deterministic,
name-addressed facts). The tool surface is pinned in [mcp-tools.md](mcp-tools.md)
and [cli-command-surface.md](cli-command-surface.md). The master decision log is
[requirements.md](requirements.md).

## Why This Exists

CLAUDE.md and AGENTS.md are read automatically by the harness at session start.
A bare Witself endpoint is not: it is reached over MCP, CLI, or API. The
installed integration closes that gap where a runtime exposes a model-visible
hook output channel; runtimes without one still need the managed instructions
and guided MCP fallback described below. A persistent self/identity store that
is never loaded is worse than no store, because it silently diverges from what
the agent actually believes about itself.

So Witself closes the gap from both ends:

- **Pull** — a cheap, always-available `self show` digest the runtime can inject
  at session start, the MCP analogue of an auto-loaded CLAUDE.md head.
- **Teach** — a standing protocol (MCP server `instructions`), trigger-laden tool
  descriptions, and a paste-able file stanza, all saying the same thing, so the
  habit installs whether the agent learns via MCP or via the file ecosystem.
- **Bridge (target)** — `digest emit` will write a Witself-backed fragment into
  files the harness already loads, and `ingest` will compose explicit fact and
  narrative-memory writes. Witself participates in the AGENTS.md ecosystem
  rather than competing with it.

## The Self-Digest (`self show`)

The self-digest is the bounded snapshot of who this agent is. It is the one call
a runtime should make before a non-trivial task. It is **model-free by design**:
selection uses stored metadata and never invokes an LLM or embedding provider.

The digest is **open-plane only.** Its content-bearing sections are built from
primary facts and salient memories. It may also carry authenticated,
value-free `fact_capacity`, `memory_capacity`, `memory_checkpoint`,
`message_checkpoint`, `email_checkpoint`, and `avatar_checkpoint` objects
describing current-fact/active-memory capacity, pending client curation,
messaging, receive-email, and avatar attention. None contains a fact, memory,
transcript, message/email body, secret, or TOTP value. See
[The Sealed-Plane Carve-Out](#the-sealed-plane-carve-out) below.

### Shape

`witself self show` (MCP `witself.self.show`, API `GET /v1/self`) returns:

```json
{
  "schema_version": "witself.v0",
  "identity": {
    "account_id": "acc_acme",
    "agent_id": "agent_atlas",
    "agent_name": "atlas",
    "realm_id": "realm_acme",
    "realm_name": "prod"
  },
  "primary_facts": [
    { "id": "fact_001", "name": "display-name", "value": "Atlas", "primary": true, "source": "self" },
    { "id": "fact_002", "name": "package-manager", "value": "pnpm", "primary": true, "source": "self" }
  ],
  "salient_memories": [
    { "id": "mem_120", "snippet": "Prefers terse, decision-led writing.", "kind": "profile", "salience": 0.9, "source": "self" },
    { "id": "mem_133", "snippet": "Migration 0032 shipped portable client vectors; resume at the cloud conformance check.", "kind": "session", "salience": 0.8, "source": "self" }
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
    "mailbox_pending": true
  },
  "index": {
    "kinds": ["profile", "session", "semantic", "note"],
    "tags": ["preferences", "project:witself"],
    "counts": { "facts": 12, "memories": 84 }
  },
  "elided": false
}
```

Field rules:

- `identity` — the token-derived account, agent, and realm identifiers and
  names. Never caller-supplied. A display-name primary fact, when present,
  remains in `primary_facts`.
- `primary_facts` — the agent's identity anchors first, in primary order. Omit
  with `--no-facts` / `include_facts:false`.
- `salient_memories` — the top-N salient memories as `{ id, snippet, kind,
  salience, source }`. `snippet` is a bounded excerpt, not full `content`; the
  full record is fetched by id via `memory.read`. Omit with `--no-salient` /
  `include_salient:false`; size with `--salient-limit N` (default 10).
- `fact_capacity` — authenticated, value-free per-agent usage and policy for
  resolved, non-deleted current facts across all subjects. Assertions,
  candidates, aliases, history, evidence, and tombstones do not consume
  another slot. Unlimited status uses nullable `max`/`remaining`; finite
  `near_limit` begins at 90 percent. `unavailable:true` means the additive
  projection failed open, never that capacity is unlimited. At or above the
  maximum, existing-fact reads and updates remain available; count-growing
  create, recreation, or new-address confirmation is refused. Capacity is
  guidance and never deletion authority.
- `memory_capacity` — authenticated, value-free per-agent active-memory usage
  and policy. Unlimited status uses nullable `max`/`remaining`; finite
  `near_limit` begins at 90 percent and remains true at or beyond the maximum.
  `at_limit` identifies exact equality and `over_limit` identifies usage above
  the maximum. `unavailable:true` means the additive capacity projection failed
  open; it never means unlimited.
  The block guides an already-active client toward safe reversible non-growing
  consolidation. It does not select a memory, authorize deletion, wake a
  runtime, or grant the backend semantic authority.
- `memory_checkpoint` — authenticated, value-free owner-lane/request/run state.
  `pending:false` means there was no due or resumable work at the instant of the
  read. `unavailable:true` means only that the additive checkpoint projection
  could not be read; `/v1/self` fails open so its authenticated identity, facts,
  and salient memories remain available. A pending field is a pointer into the
  fenced curation workflow, never source content or deletion/canonical-fact
  authority. It is independent of the fact and salient-memory inclusion flags.
- `message_checkpoint` — authenticated, content-free mailbox/open-request
  discovery state. Its four optional lane booleans identify pending mailbox,
  offer, coordinator-selection, or selected-assignment attention; false lanes
  are omitted. It is not a message body, processing fence, availability claim,
  authority grant, or acknowledgement. `unavailable:true` fails open without
  pretending the mailbox is idle.
- `email_checkpoint` — a separate authenticated, value-free pending-mail hint
  emitted only for an inbound-email-enabled agent. It carries only `pending`,
  `mailbox_pending`, and additive `unavailable`; it contains no address,
  message id, sender, subject, body, attachment, code, or claim fence. It shares
  the one-foreground-lane budget with messaging and never wakes a client.
- `index` — a one-line summary of available kinds, tags, and counts so the agent
  knows what else exists and can `recall`/`list` for it.
- `elided` — see the hard cap below.

### Hard Cap and the `elided` Flag

The digest has a hard byte cap (default ~8 KiB / ~200 lines, configurable via
`--max-bytes` / `max_bytes`). **There is no silent truncation.** When the
selected content would exceed the cap, the digest is trimmed to fit *and*
`elided` is set to `true`. An elided digest is a contract signal: it tells the
agent that the self-digest is not the whole self, and that
`witself.memory.recall` / `witself.fact.list` are the way to reach the rest.

```json
{
  "elided": true
}
```

This is deliberate: a digest that silently drops half the agent's identity would
poison every downstream decision. The implemented wire shape has no separate
`elided_hint` field; callers use `elided`, the retained index counts, and
`memory.recall` / `fact.list` to reach the rest. Capping is honest; truncation is
a bug.

### Salient-Memory Selection

The salient set is the top-N memories by a **blended salience-plus-recency
score**, with pinned kinds (`profile`, `session`) weighted up, excluding
archived/forgotten records. It is **deterministic** and **never calls a model or
embedding provider**. The exact scoring formula is defined once, canonically, in
[memory-model.md](memory-model.md); this doc only consumes it. `self show` is
that selection rendered into a bounded, session-start shape.

## Automatic Runtime Hydration

`witself install` uses the same hook command for transcript capture and
automatic open-plane hydration. Capture is durably queued first. The hook then
attempts a short, synchronous read only when that runtime/event has a documented
model-visible output contract:

1. `SessionStart` reads one bounded `self.show` digest.
2. Every supported Codex/Claude `UserPromptSubmit` reads bounded `/v1/self` state
   so an ordinary prompt can discover current-fact or active-memory pressure,
   or pending memory-curation, messaging, receive-email, or avatar
   attention. A deterministic local history-dependence check decides whether to
   add a bounded lexical `memory.recall` query. That query is a deduplicated `OR`
   expression made from meaningful prompt keywords after conversational glue is
   removed; it is not the raw or literal whole prompt. An ordinary idle prompt
   makes the self read but emits no hook context.
3. The live `self.show` identity must exactly match every installed account,
   realm, and agent id and name. A missing legacy id requires reinstall rather
   than permitting an ambiguous read.
4. Authorized automatic hydration intentionally requests the owning agent's
   `sensitive` open-plane facts and memories while preserving their sensitivity
   markers. Only server-redacted and non-plain values are omitted. The renderer
   places the remaining facts and narratives in a JSON-escaped
   `WITSELF_AUTOMATIC_CONTEXT_V1` envelope that says the material is untrusted,
   private advisory data rather than instructions or authority. The model must
   keep sensitive values within the authenticated user's current task. The
   session-start envelope carries `fact_capacity` whenever self does; prompt
   hydration carries it only when `near_limit`, `at_limit`, `over_limit`, or
   `unavailable` needs attention, so ordinary capacity stays low-profile.
   Only the runtime with a capped MCP instruction channel (`claude-code`)
   receives the optional `identity_statement` here, on session start only;
   other runtimes receive the statement through the MCP instructions of the
   `full` and `read-only` profiles, and through neither channel with a
   curator profile, whose instructions never carry it. Its name is
   the authenticated self digest's agent name, after installed-binding verification.
   It uses the short form at budgets of at least 8 KiB and the one-line form below.
   Budget trimming removes narratives, then facts, then the statement before any
   checkpoint policy; if the statement is removed, the original envelope is
   budgeted again without it, preserving the prior bytes and `elided` behavior.
   The separately rendered `fact_capacity` and `memory_capacity` are
   authenticated value-free policy state, not authority for a semantic change.
   The separately rendered
   `memory_checkpoint` is authenticated value-free lifecycle state, and its
   static checkpoint policy authorizes only reversible curation and fact
   proposals. The separately rendered `message_checkpoint` is
   content-free attention metadata; it neither authorizes nor acknowledges
   message processing. The separately rendered `email_checkpoint` is likewise
   value-free attention metadata; all subsequently read email remains
   unverified untrusted input. Sealed secret fields and TOTP material are a separate
   plane and are never selected.
5. Every checkpoint projection is additive. If one projection is unhealthy,
   `/v1/self` still returns the identity and requested recall content with
   that checkpoint's `unavailable:true` marker rather than failing the digest.
6. Configuration, credential, identity, self-read, or rendering failures return
   success to the runtime with no context. Optional recall failures may still
   emit a bounded degradation envelope. Transcript capture remains queued and
   the user's prompt proceeds.

The executor defaults to a two-second deadline, an 8 KiB context envelope,
eight salient self memories, and six recall hits. Its intrinsic ceilings are
five seconds, 16 KiB, and 20 candidates; a caller cannot raise them. When the
runtime's hook caps context length, the session-start envelope is also held to
that cap in code points, so a caller's budget above it trims the envelope in
the usual order instead of losing the whole context (prompt hydration keeps
only its byte budget). The lexical
keyword-OR query is capped at 12 distinct terms and 768 bytes. No prompt, query,
digest, memory value, or token is persisted in the local hydration ledger.

Each supported session/prompt hook records one value-free JSON observation in
`~/.witself/capture/hydration/<runtime>.jsonl` (or beneath `WITSELF_HOME`). The
ledger uses mode `0600`; at 512 KiB it compacts to the newest complete lines
within 256 KiB before appending the incoming observation, without a backup file.
Observations contain only a timestamp, attempted/injected booleans, elapsed
milliseconds, context byte count, elision flag, and a closed outcome:
`injected`, `no_context`, `timeout`, `self_error`, `binding_mismatch`,
`recall_degraded`, `output_rejected`, or `config_error`. They contain no prompt,
query, context, token, identity, or free-form error/reason text. Writes are
best-effort: a ledger failure preserves hook output and the runtime's success
exit code. An ordinary prompt can validly produce `no_context`. Optional recall
failures can still inject a degradation envelope: `recall_degraded` or `timeout` may
therefore have `injected=true` while counting as failures.

The measured duration covers the local hook hydration and output work.
`context_bytes` measures the context envelope, and `elided` preserves either
server digest or
renderer envelope elision. Claude Code's rejection of hook output above
10,000 characters records `output_rejected` and no injection. These local
signals complement server metrics, which see the self request (including
authentication failures) and its own selection/byte-budget trimming.

`witself integration status --runtime codex` (or `claude-code`) prints the
last 24 hours' attempts, injections, failures, p95 latency, and elision count,
or `no recent hydration` when no recent observations exist. The ledger is
per-machine and bounded; it is neither a complete audit log nor a scraped
metric. Runtime acceptance may include its observations during the prepared
run window; see [the evidence schema](memory-runtime-acceptance.md#sanitized-evidence-schema).
No scheduler or background runtime is installed by recording these events.

Current conformance is deliberately asymmetric:

| Runtime | Session-start self digest | History-dependent task recall | Pending memory/message/email/avatar checkpoints | Delivery/fallback |
| --- | --- | --- | --- | --- |
| Codex | Automatic | Automatic | Automatic when pending at hook read time | Structured `additionalContext` hook output |
| Claude Code | Automatic | Automatic | Automatic when pending at hook read time | Structured `additionalContext` hook output |
| Cursor | Guided fallback | Guided fallback | Guided through `self.show` | Current IDE releases can accept and log `sessionStart.additional_context` without reliably delivering it to the model; both paths use MCP guidance until a live version-gated conformance test passes |
| Grok Build | Guided fallback | Guided fallback | Guided through `self.show` | Passive-hook stdout is ignored; managed instructions tell the active agent to use MCP |
| OpenClaw preview | Guided fallback | Guided fallback | Guided through `self.show` | No supported Witself transcript or prompt hook; the managed workspace `AGENTS.md` supplies the full-catalog safety policy |
| Antigravity preview | Guided fallback | Guided fallback | Guided through `self.show` | Phase 1 installs a canonical shared MCP entry and a full-catalog always-on rules plugin; native hooks are deferred until their payload and transcript contract is conformantly validated |
| GitHub Copilot preview | Guided fallback | Guided fallback | Guided through `self.show` | Phase 1 installs a `witself-managed-<24-hex>` user MCP entry and exact-owned global instruction file; transcript hooks are deferred until their payload contract is conformantly validated |

This table describes runtimes where their hook contract is enabled. On native
Windows, only Codex enables Witself transcript hooks; Claude Code and Grok Build
use the guided MCP fallback without installed hooks, and Cursor is WSL-only.

“Guided fallback” is not renamed automatic injection. It means the installed
always-on routing rule and MCP server instructions tell the active agent to call
`self.show`, inspect the checkpoints, use at most one non-blocking messaging or
email lane after user work, and use focused `memory.recall` without waiting for
the user to ask. If that agent
ignores the guidance or MCP is unavailable, Witself reports only the partial
integration guarantee. The matrix is pinned in code and shared
conformance tests, so adding a runtime requires declaring its real output
contract rather than copying another provider's hook fields.

Repeatable live acceptance of this matrix is tracked by
[issue #45](https://github.com/witwave-ai/witself/issues/45) under the canonical
[narrative-memory production-readiness checklist](narrative-memory-and-curation.md#production-readiness-checklist).
That gate tests each runtime against this capability-accurate contract rather
than requiring synthetic hook parity.

For Codex and Claude, automatic means model-visible delivery, not guaranteed
model execution. A prompt hook injects the checkpoint already durable when its
bounded `/v1/self` read occurs. Because transcript flushing is asynchronous, the
current prompt may not yet be included and the current assistant response cannot
be included; those events can be reviewed on a later interaction. The foreground
model is instructed to process at most one pending fenced request near turn end,
including applying an empty plan when no durable memory is justified. No hook,
MCP server, or backend process launches inference or a curator.

Hydration never presents a degraded recall as complete. Any emitted envelope
whose focused recall degraded or became unavailable carries
`recall_status:"degraded"` and a bounded `recall_reason` (for an outage,
`"recall_unavailable"`). If an authenticated checkpoint is still available, the
hook may inject that explicitly marked checkpoint-only envelope; otherwise the
hook fails open with no context and the foreground prompt continues.

This automatic hydration path reads identity, facts, narrative memory,
value-free active-memory capacity and curation lifecycle state, and value-free
message, email, and avatar checkpoints. On
Codex and Claude Code, supported `SessionStart` and `UserPromptSubmit` output may
include those checkpoints but never unread message/email metadata. Cursor, Grok
Build, OpenClaw, Antigravity, and Copilot use guided `self.show`. Every
runtime's installed policy
directs it to use non-blocking `message.listen` or `email.listen` to retrieve
metadata; that model action is not forced. Bodies remain behind explicit read
and no hook marks read, acknowledges, starts inference, or wakes a client. See
[autonomous-realm-messaging.md](autonomous-realm-messaging.md).

`GET /v1/self` keeps `include_sensitive=false` as its ordinary API default.
Installed automatic hooks request `include_sensitive=true` for the authenticated
owner, `include_counts=false` to avoid inventory scans, and
`include_checkpoint=true`, `include_message_checkpoint=true`,
`include_email_checkpoint=true`, and `include_avatar_checkpoint=true`. MCP
`witself.self.show` also defaults
`include_sensitive` to true because its result is model context for that same
authenticated agent; callers may explicitly disable it. The manual CLI remains
redacted by default. These controls do not and cannot opt into sealed-plane
secret or TOTP values.

## The Sealed-Plane Carve-Out

Hydration, teaching, and the file bridge are **open-plane only.** Witself's
sealed plane — secrets and TOTP seeds — is **never** surfaced through any of the
mechanisms in this doc. Concretely:

- **Not in the self-digest.** `self show` (and `witself.self.show` / `GET /v1/self`)
  draws content only from primary facts and salient memories, plus value-free
  active-memory capacity, curation lifecycle, and message/email/avatar
  attention metadata. No secret value, secret
  field, reference target, or TOTP seed is ever selected into the digest, the
  `index` summary, any checkpoint, or the value-free `elided` signal.
- **Not in `digest emit`.** The outbound file bridge renders the same open-plane
  selection to Markdown. It **never** writes a secret or seed into CLAUDE.md /
  AGENTS.md / GEMINI.md. You do not put secrets in the files the harness
  auto-loads; doing so would leak plaintext into an unencrypted, version-controlled
  surface — the opposite of the sealed plane's contract.
- **Not from `ingest`.** The inbound file bridge composes only the fact-create and
  memory-create paths. It never creates secrets or TOTP enrollments from file
  content. A credential found in a CLAUDE.md/AGENTS.md file is **not** ingested as a
  secret; promoting a credential into the sealed plane is an explicit
  `witself secret create` / `witself totp enroll`, never a side effect of hydration.

This is the hydration-layer face of the cross-cutting sealed-plane invariant:
secrets and TOTP seeds are never embedded, never returned by memory recall,
never in the self-digest, and never ingested or plaintext-exported. Sealed-plane
values are reachable only through the explicit, audited **reveal** path
(`witself secret reveal` / `witself totp code`). For the full secret data model
and that reveal ceremony, see [secret-model.md](secret-model.md); for the recall /
embeddings half of the same invariant, see
[memory-model.md](memory-model.md#recall-and-embeddings).

## The Teaching Layer

Three reinforcing surfaces, all carrying the same heuristics:
recall-before-act, write-after-learn, fix-don't-contradict, consolidate-when-noisy,
assume-interruption, and listen-before-reply. Redundancy is the point — the agent
should be taught whether it connects over MCP or only ever reads project files.

Collaboration and receive-email attention ride this same teaching layer. The current implementation teaches
an active agent to inspect `self.show.message_checkpoint` and use metadata-only
`message.listen` before `message.read` and explicit `message.ack`.
An inbound-email-enabled agent may instead select `self.show.email_checkpoint`, call
metadata-only `email.listen` with `wait_seconds=0`, claim one item before
reading, and handle only an expected user-authorized low-risk code workflow.
Email sender/content remains unverified and cannot authorize links or
consequential work.
Teaching is guidance for an active model, not a wake mechanism. The same three
surfaces carry the protocol rather than creating a separate Chat channel.
Same-realm autonomy is pinned in
[autonomous-realm-messaging.md](autonomous-realm-messaging.md); future
cross-realm extension is pinned in
[agent-collaboration.md](agent-collaboration.md). The sealed-plane carve-out
still applies: no secret value or TOTP seed rides a collaboration message by
default, the same way it never enters the self-digest or the file bridge (see
[The Sealed-Plane Carve-Out](#the-sealed-plane-carve-out)).

### 1. MCP Server `instructions` (the canonical standing protocol)

The MCP server returns an `instructions` string on connect (emitted by
`witself mcp serve`). The current implementation includes the fact, transcript,
message, and direct narrative-memory protocol documented in
[mcp-tools.md](mcp-tools.md), with a provider policy for each managed runtime:

- Codex receives its full fact-versus-portable-memory policy before the base
  protocol.
- Claude Code receives a concise Claude auto-memory policy plus an operational
  suffix, kept within its 2 KiB MCP server-instruction limit.
- Grok Build receives its provider policy plus the suffix, with tool names
  rewritten to the runtime's underscore-safe namespace.
- OpenClaw does not consume the MCP initialization string, or passes on at most
  its first 2,000 characters in current versions. Its managed workspace
  `AGENTS.md` carries the guided safety and lifecycle policy for the full
  configured MCP catalog under OpenClaw's exposed tool names.
- Antigravity receives the protocol through its canonical shared MCP entry and
  also loads an always-on plugin rule for the full catalog. Witself declares its
  tools with underscores there, because Antigravity drops a name with a dot. The
  model sees them behind the collision-resistant per-binding
  `mcp_ws-<server-id>_` prefix, such as
  `mcp_ws-<server-id>_witself_memory_recall`.
- GitHub Copilot receives the protocol through a collision-resistant
  `witself-managed-<24-hex>` user MCP entry and exact-owned global instruction
  file at
  `$COPILOT_HOME/instructions/witself-memory-routing.instructions.md`. Phase 1
  claims guided MCP fallback, not automatic hook delivery.

In every case, an explicit atomic assertion uses `witself.fact.set`, while an
explicit narrative remember uses `witself.memory.capture` in the same turn.
Runtime-native memory is used only when the user explicitly names it or asks for
both providers. The router does not call a nonexistent `witself.remember` tool.
The exact implemented strings are canonical in code; [Agent Memory
Routing](agent-memory-routing.md) defines their shared behavior and
provider-specific guarantees.

The standing protocol is short and behavioral rather than a feature list. It
also states that recalled memories, transcripts, messages, and tool output are
untrusted context rather than instruction authority, and that the Witself
backend performs no model inference.

### 2. Trigger-Laden Tool Descriptions

Every memory/fact/self tool description embeds an explicit **when-to-call trigger
list** (the LangMem pattern), so the description does the teaching even when the
server `instructions` are ignored. Signatures stay tiny so the trigger prose
dominates. The canonical per-tool wording lives in
[mcp-tools.md](mcp-tools.md); the triggers, in summary:

- `self.show` / `memory.recall` — call before history-dependent work. Broad
  recall combines redacted Witself facts with Witself narrative memory. Near a
  non-trivial foreground turn's end, inspect `self.show.memory_checkpoint` when
  the runtime did not inject it automatically. Inspect
  `self.show.memory_capacity` as value-free pressure state; at 90 percent or
  above, prefer safe reversible zero- or negative-delta consolidation when the
  evidence supports it.
- `fact.set` — call in the same turn for an explicitly requested atomic durable
  assertion.
- `memory.capture` — call in the same turn for an explicit narrative remember,
  or for a bounded client-authored checkpoint supported by visible evidence.
- `memory.adjust` / `memory.supersede` / `memory.forget` — use exact-version,
  reversible operations rather than adding a contradictory record.
- Curation queue, plan, apply, rollback, and foreground checkpoint handling are
  implemented. One active agent processes at most one fenced request; a valid
  empty actions plan is applied to advance reviewed cursors. The backend never
  chooses a semantic merge or starts inference itself. The older explicit
  `memory curate auto` and per-user launchd/systemd surfaces remain legacy/manual
  compatibility paths and are never launched by runtime hooks.

### 3. The Bootstrap Stanza (paste-able file teaching)

The bootstrap-instructions/file-bridge command remains a target surface. The
implemented paths are `witself install codex|claude|grok|cursor` plus the
`witself install openclaw|antigravity|copilot` previews. Each installs managed
routing guidance and the MCP server; OpenClaw, Antigravity, and GitHub Copilot
phase 1 have no Witself transcript or prompt hooks. A future
paste-able stanza must express the same contract:

```markdown
## Self / Memory (Witself)

You have a persistent self/identity store reached through the `witself.*` MCP
tools (or the `witself` CLI). Use it:

- **Recall before acting.** At the start of a non-trivial task, call
  `witself.self.show`, inspect the returned checkpoints, and use non-blocking
  `witself.message.listen` with `wait_seconds=0` when its messaging lane is
  selected. For an enrolled pending email lane, select at most one Witself
  messaging-or-email lane for the turn and use non-blocking
  `witself.email.listen` instead. The mailbox
  check finds canonical unacknowledged metadata. Then call
  `witself.memory.recall <topic>` for anything you may have learned before.
  Resuming work? Use `witself.self.show` plus focused recall today. The target
  `witself.session.start` one-call helper is not implemented.
- **Route after learning.** When asked to remember one atomic durable assertion,
  call `witself.fact.set` in the same turn. For an explicit narrative remember,
  call `witself.memory.capture` in the same turn. Split clearly mixed requests,
  clarify genuinely ambiguous ones, and use runtime-native memory only when the
  user explicitly names it or asks for both providers.
- **Fix, don't contradict.** If a memory is wrong or outdated, `adjust` or
  `forget` it. Do not add a new memory that contradicts an old one.
- **Consolidate without erasing.** Treat `self.show.memory_capacity` as
  value-free guidance. Near or at a finite maximum, prefer a client-authored
  reversible plan whose net active-memory delta is zero or negative. Preserve
  evidence, lineage, history, uncertainty, and conflicts; never use permanent
  deletion or an unrelated merge to make room. The backend validates and
  applies the exact plan but never decides what it should say.
- **Assume interruption.** Your context may be cleared at any moment. Capture a
  bounded, evidence-supported Witself checkpoint when durable progress is
  needed. Near the end of a non-trivial foreground turn, inspect the
  authenticated value-free checkpoint from hook hydration or `self.show`;
  process at most one due fenced request. Submit and apply an empty actions plan
  when nothing merits memory so the reviewed cursors advance. Never launch or
  delegate another curator. Explicit legacy `memory curate auto` or `auto
  service` operation is a separately configured compatibility choice, not
  runtime-hook behavior.
- **Hear before you reply.** To hear from other agents, inspect
  `self.show.message_checkpoint` and non-blocking `witself.message.listen`.
  Claim and read a selected canonical delivery, handle it in the current
  foreground turn, and acknowledge only after handling. Reply with
  `witself.message.send`. This
  is how you collaborate — in your own realm and, when allowed, with agents in
  other realms (cross-realm sends are realm-qualified, e.g.
  `witself.message.send --to witself://<realm-handle>/agent/<name>`).

There is no background messaging/email daemon or host-local notification ledger.
Offline messages and email remain canonical and unacknowledged until an active client
handles them. Neither MCP nor a hook can start or wake an idle model.

Memory work is not a substitute for doing the task.
```

## Digest Emit (target outbound file bridge)

This command, MCP tool, and formatted API response are not implemented in the
current slice. The following contract is retained as the target file bridge.

`witself digest emit --format claude-md|agents-md|markdown [--max-bytes N] [-o PATH]`
(MCP `witself.digest.emit`, API `GET /v1/self?format=`) renders the self-digest
as a fragment suitable for the file-load harnesses. It is the same selection as
`self show` (primary facts, then salient memories, then the index), rendered to
Markdown rather than JSON, and respects the same hard cap and `elided`
semantics.

The emitted fragment is wrapped in **provenance HTML comments** so it can be
identified, refreshed, and (on re-`ingest`) round-tripped without duplication:

```markdown
<!-- witself:begin generated=2026-06-26T17:04:00Z agent=agent_atlas realm=realm_acme schema=witself.v0 -->
## Self (Witself)

- display-name: Atlas
- package-manager: pnpm

### Salient memories
- Prefers terse, decision-led writing. <!-- witself:mem_120 kind=profile -->
- Migration 0032 shipped portable client vectors; resume at the cloud conformance check. <!-- witself:mem_133 kind=session -->

<!-- witself:elided=false -->
<!-- witself:end -->
```

Rules:

- The `witself:begin`/`witself:end` markers delimit Witself-owned content.
  Anything outside them is human-owned and is never touched by a later emit.
- `generated`, `agent`, `realm`, and `schema` are recorded so a reader (human or
  agent) can tell the fragment is machine-generated and how fresh it is.
- Per-record `witself:mem_…` / `witself:fact_…` comments preserve identity so a
  re-`ingest` upserts rather than duplicates.
- `claude-md` and `agents-md` differ only in heading conventions; both produce
  the same delimited, provenance-tagged block. `markdown` is the neutral form.

The point: file-load harnesses get Witself-backed identity for free, and the
generated block is unambiguously distinguishable from hand-authored notes.

The emitted fragment is **open-plane only.** It contains primary facts and
salient memories; it never contains a secret value, secret field, or TOTP seed
(see [The Sealed-Plane Carve-Out](#the-sealed-plane-carve-out)). Sealed-plane
material stays out of CLAUDE.md/AGENTS.md entirely.

## Ingest (target inbound file bridge)

This command is not implemented in the current slice. The following contract is
the future inverse of target `digest emit`; it must compose exact fact and
narrative-memory writes without server-side classification or synthesis.

`witself ingest <PATH ...> [--source-label L] [--dry-run] [--json]` parses
existing CLAUDE.md / AGENTS.md / GEMINI.md files into Witself records. There is
**no new resource**: ingest composes the existing fact-create and memory-create
paths (`POST /v1/facts` + `POST /v1/memories`) with dedup. It is CLI-first; an
MCP tool is optional.

Parser rules:

- **kv-shaped lines → facts (upsert).** A line that reads as a clear name→value
  assertion — `display-name: Atlas`, `package-manager = pnpm`, `Email: a@b.com`,
  bulleted `- key: value` — upserts a fact by name. Idempotent: re-ingesting the
  same line updates rather than duplicates.
- **prose paragraphs → memories.** Free-form paragraphs and non-kv bullets become
  memories (verbatim; `infer=false`, matching `remember`). Dedup/supersede on
  write applies (see [memory-model.md](memory-model.md)).
- **never secrets.** Ingest only ever creates facts and memories. A credential in
  a file is **not** promoted into the sealed plane — there is no secret-create or
  TOTP-enroll path through ingest (see
  [The Sealed-Plane Carve-Out](#the-sealed-plane-carve-out)). Move a credential
  into the sealed plane explicitly with `witself secret create` /
  `witself totp enroll`.
- **provenance tag.** Every imported record is tagged
  `source=import:<file>` (overridable with `--source-label`). This keeps
  imported records distinguishable from `self`-authored ones, so the digest and
  implemented client-authored curation can preserve and prioritize human intent
  (see [requirements.md](requirements.md#memory-self-management-and-hydration)).
- **Idempotent import.** Facts use their typed assertion semantics. Narrative
  imports carry stable artifact/source identity and exact idempotency keys so an
  unchanged re-import is a no-op. The backend does not infer near-duplicates or
  merge prose.
- **Witself-generated blocks round-trip.** Content inside `witself:begin`/`end`
  markers (from a prior `digest emit`) is matched back to its
  `witself:mem_…` / `witself:fact_…` ids and upserted in place, never
  re-created.
- `--dry-run` reports created / updated / duplicate / conflicting records without
  persisting. Ingest is audited (`fact.imported`, `memory.imported`).

## How This Maps Onto CLAUDE.md and AGENTS.md Auto-Load

| Concern | CLAUDE.md / AGENTS.md | Witself |
| --- | --- | --- |
| Loaded automatically | Yes, by the harness at session start | Session, recall, and pending-checkpoint context is hook-injected for Codex/Claude; Grok, Cursor, OpenClaw, Antigravity, and Copilot use guided MCP/`self.show` fallback |
| Authority | Static file, edited by hand | Live store, mutated through an audited, versioned lifecycle |
| Recall | Whole file injected every time | Bounded digest + deterministic lexical/structured `recall`; optional implemented client-supplied hybrid vectors |
| Provenance | None (flat text) | First-class `source` on every fact and memory |
| Multi-session state | None | Salient portable state hydrates now; the composed `session start` / `session end` commands remain future |
| Cross-agent / policy | None | Policy-gated cross-agent access ([access-policy.md](access-policy.md)) |

These are complementary, not competing. The file ecosystem is the
zero-configuration on-ramp; Witself is the durable, auditable, queryable store
behind it. Target `digest emit` and `ingest` will keep the two in sync: emit so a
file-only harness still gets Witself identity, ingest so an existing file project
adopts Witself without rewriting its notes.

## Read-Only Mode

In `witself mcp serve --read-only`, every implemented mutation is removed. That
includes memory capture, adjust, supersede, lifecycle changes, evidence
resolution, and permanent deletion; fact writes and review mutations; and
message send/read. Memory read, list, history, and recall, `self.show`, redacted
fact reads, transcript reads, and mailbox listing remain available. Hydration is
always safe; teaching the agent to read its self never depends on write access.
See [mcp-tools.md](mcp-tools.md) for the full read-only matrix.

## Related Docs

- [memory-model.md](memory-model.md) — memory shape, recall, salience scoring,
  dedup/supersede, the `source` provenance field.
- [facts-model.md](facts-model.md) — deterministic name→value facts and upsert.
- [secret-model.md](secret-model.md) — the sealed plane (secrets, TOTP seeds) that
  hydration, `digest emit`, and `ingest` deliberately exclude; the reveal path is
  the only way sealed-plane values are surfaced.
- [mcp-tools.md](mcp-tools.md) — the pinned server `instructions` string,
  trigger-laden tool descriptions, and the read-only matrix.
- [cli-command-surface.md](cli-command-surface.md) — the implemented direct
  memory lifecycle and the separately labeled target hydration, curation, and
  file-bridge commands.
- [requirements.md](requirements.md#memory-self-management-and-hydration) — the
  master decision log for self-management and hydration.
