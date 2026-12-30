# Witself Transcript Ledger

Status: implemented ledger and owner-authorized entry redaction. Witself stores
an append-only ledger, except that owner redaction replaces entry content with a
value-free marker. It records the visible conversation an agent runtime chooses
to capture and is distinct from addressed inter-agent messaging.

The accepted narrative-memory design uses stable entry identities as evidence,
never as memory or instruction. Content is immutable except owner-authorized
redaction, which preserves ids and sequences. Client-side capture and curation
attach exact entry/range references as specified in
[narrative-memory-and-curation.md](narrative-memory-and-curation.md).

## Goal

Give agent runtimes and enterprise operators a portable record of what crossed
the model boundary without pretending that Witself can or should capture a
model's private reasoning.

A normal exchange is two entries with stable identities in one transcript:

1. A `user` entry records the prompt delivered to the model.
2. An `assistant` entry records the finalized response and points to the prompt
   through `reply_to_entry_id`.

Additional turns share the transcript id and receive a monotonically increasing
sequence number. Explicit `system` and `tool` entries may be recorded when an
integration needs an execution trace. Streaming token chunks are not entries;
the integration records the finalized visible result.

Codex, Claude Code, Grok Build, and Cursor integrations normalize their
different hook envelopes into this same model. Runtime-specific fields are
retained as metadata, but do not leak into the durable identity or ordering
contract.

## Boundary From Messaging And Memory

- A **transcript** is an append-only record of visible interaction, except
  owner-authorized content redaction. The
  authenticated agent token identifies the recorder, while `role` describes
  the recorded participant and is treated as asserted data.
- A **message** is an addressed delivery between authenticated agents. Its
  sender is always the token-bound agent and can never be supplied as data. See
  [inter-agent-messaging.md](inter-agent-messaging.md).
- A **memory** is curated durable identity state. Transcript entries do not
  automatically become memories; an explicit extraction or curation step is
  required. This keeps conversational noise and prompt injection out of the
  agent's durable self.
- An **audit event** proves that an operation occurred without copying prompt or
  response bodies into the audit ledger.

Keeping these resources separate preserves the anti-spoofing boundary for A2A
messages and lets each resource have independent retention and access policy.

## First-Slice Model

`transcript_conversations` owns the ordered thread:

- `trn_` id, account, realm, and owning/recording agent.
- Optional external conversation id, title, and small JSON metadata object.
- The recorder's authenticated agent id and name, runtime (`codex`,
  `claude-code`, `grok-build`, or `cursor`), stable installation/location id and label, native session id,
  and workspace label are captured as metadata. The agent name is display
  metadata; the token-bound agent id remains authoritative.
- `next_sequence`, created time, and last-updated time.

`transcript_entries` is append-only; owner redaction may replace an entry's
content with a marker:

- `ent_` id, transcript id, sequence, and token-derived recorder agent.
- Optional external message id, unique within the transcript, for idempotent
  capture when an integration retries a write.
- `role`: `user`, `assistant`, `system`, or `tool`.
- Visible text body, optional small JSON payload, optional model label, and an
  optional same-transcript `reply_to_entry_id`.
- A reserved `artifacts` array. The first slice accepts only an empty array; the
  field exists so file references can be added without changing the entry
  envelope.

The first-slice limits are 256 characters for a title, 512 characters for an
external id, 64 KiB for body text, and 16 KiB serialized for metadata or
payload. At least one of body or payload must be present on an entry.

Agent tokens may create, append, list, and read their own transcripts. Account
operator tokens may list and read every transcript in their account for audit
and compliance, but they cannot manufacture entries on an agent's behalf.
Only the account's live root or `account_owner` operator may redact entries;
other operators and all agents are refused before transcript lookup.

Creating a transcript with the same external conversation id is retry-safe and
returns the existing transcript. Entry batches are also retry-safe: repeating
an external entry id with identical content returns the existing entry, while
reusing it for different content is a conflict. An entry may point to an
earlier runtime event through `reply_to_external_id`; the server resolves that
reference to the immutable same-transcript entry id.
A retry of a redacted entry's external id returns the redacted entry when role,
model, and reply target match; the retried content is never stored.

## Runtime Installation And Identity

The supported local installation commands are:

```sh
witself install codex
witself install claude
witself install grok
witself install cursor
witself install claude,codex,grok,cursor --agent scott --location home
```

Each command verifies the agent token against `/v1/self` and installs a stdio
MCP server named `witself`. On macOS and Linux it also merges Witself command
hooks into the runtime's existing hook configuration. Native Windows installs
hooks only for Codex; Claude Code and Grok Build receive MCP and routing without
capture hooks, and Cursor is WSL-only. No token is put in a hook or MCP command.
The local binding stores the account, realm, agent selector, endpoint, optional
token-file path, capture mode, and server-confirmed agent identity under
`~/.witself/integrations/<runtime>/config.json`.

The command reuses the existing runtime binding or the only local agent
credential. If multiple local agents exist, pass `--agent NAME`. The selected
account, realm, and agent are written explicitly into every hook and MCP command
and checked again when either entry point runs. `--location home` is optional;
when supplied it is also written into both commands, and when omitted no
location argument is written. `~/.witself/location.json` always contains a
stable generated `loc_` id and includes a human label only when one is supplied.
The runtime name, native session id, generated run id, turn id, and event id
distinguish overlapping sessions across all four runtimes at that location.
`WITSELF_HOME` replaces `~/.witself` when set.

The local binding also pins the exact provider CLI, provider configuration root
and MCP path, Witself command/arguments, and absolute non-secret
`WITSELF_HOME`. A foreign `witself` MCP entry is never claimed or overwritten.
Installing again replaces only the exact recorded MCP registration and hook
handlers for that runtime; provider selector, CLI, root, home, or binding drift
fails closed and unrelated runtime configuration is preserved. Install and
uninstall hold one provider-root operation lock across MCP, routing, hook, and
integration-record changes. One local binding per runtime is supported in this
slice. On macOS and Linux, Codex and Claude
Code default to administrator-managed hooks; the CLI keeps identity and MCP
configuration user-scoped, then uses a narrow elevation only for system policy.
Do not run the whole command with `sudo`. Native Windows Codex uses user-scoped
hooks and does not request that elevation. Native Windows Claude Code and Grok
Build install no transcript hooks. Grok Build and Cursor use their user-scoped
hook locations on macOS and Linux, including Cursor inside WSL as Linux.

DeepSeek Harness captures transcripts on macOS and Linux through its
user-scoped claude-code hook bridge; native Windows installs no hooks. The
OpenClaw, Antigravity, and GitHub Copilot preview integrations install MCP
access and managed memory routing only: they record `hook_mode: none`, install
no hooks, write nothing to `~/.witself/capture/outbox/`, and report
`transcript capture: unavailable` at install.

DeepSeek Harness keeps the v1 managed fence in
`$DSH_HOME/cordis.patch.yml`. Fresh user-hook installs add `witself-hooks-policy`,
`witself-hooks-shell`, and `witself-hooks` beside the unchanged `witself-mcp` row.
The capture policy uses literal `workspace-write` with the canonical persisted
`WITSELF_HOME` as its workspace root. The private shell and hook bridge share the
reserved `witself-capture-shell` label; the policy and shell share
`witself-capture-policy`. Policy `systemPrompt: true` and shell `settings: true`
isolation prevent duplicate context/settings registration. The root policy,
ordinary shell, and tools retain their existing scope; capture adds no
unsandboxed executor.

The private bridge reads only the canonical `$DSH_HOME/witself-hooks.json`.
Witself must own the **complete document**, including every event and handler;
foreign commands, metadata, or mixed handler sets are refused. An existing file
cannot be claimed by first install even if it matches the desired commands. A
previous binding or a durable recovery journal supplies the exact ownership
capability. Fresh installs leave unrelated `$DSH_HOME/hooks.json` untouched and
do not mount it.

Legacy configs and v1 journals retain the old MCP plus ordinary hook bridge
rendering. An omitted legacy `hook_config_path` resolves explicitly to
`hooks.json`. Reinstall migrates a legacy user-hook binding by establishing the
dedicated document, then removing only its exact prior Witself handlers from the
shared file. Remaining operator handlers retain an ordinary root-policy bridge,
`witself-hooks-legacy`. The persisted `dsh_legacy_hook_bridge` boolean records this
choice; identity rebinds carry it without deriving a new choice from live foreign
commands. Only legacy user-hook migration can initially acquire it. Bare event
maps containing Witself markers are a supported refusal because the shared-file
remover cannot safely subtract them. Foreign-only bare maps can migrate without
rewriting. Shared-document install and restore inspect the same parsed snapshot
used by their CAS write and refuse to wrap nonempty supported bare events,
because the old bridge would then mask those events. Malformed or marker-bearing
bare events also receive a value-free refusal. A late rollback refusal leaves
the journal pending for safe forward recovery.

The installer rechecks the legacy choice before mutation and publication. It
validates dedicated ownership before publishing private rows, including during
recovery and rollback. Recovery reconciles both documents even when the dedicated
file already verifies. Journals contain prior/desired owned bindings, not raw
foreign commands; both changed hook-file states enter durability closure before
journal removal. Ownership drift or incomplete rollback leaves recovery pending.
Uninstall removes all managed bridge/provider rows and the exact owned hook set;
it preserves operator hooks. MCP-only bindings remain supported.

A composed-config check parses the final `--dump-config` YAML as bounded,
non-evaluating nodes. It verifies active managed IDs, exact private isolation and
literal policy/path fields, compatibility selection, and reserved-label consumers
in loader entries/groups. Unresolved executable Include entries cause verification
refusal because the dump does not expose their effective children from backing
files or patches. The check recognizes `cordis:include`, the full
`@deepseek-ai/cordis-plugin-include` name, and direct absolute, relative, or file-URL paths to
that package's `lib/index.js` after non-evaluating path normalization. All such
carriers are refused, including disabled ones; unrelated nested config data is
preserved. The check does not classify every arbitrary custom plugin or symlink
alias, load referenced files, or evaluate or rewrite foreign `!!js` content.
This verifies the supported configuration boundary; plugin startup,
operating-system confinement, and live capture require separate evidence.
An unavailable provider is reported separately.
OS acceptance must independently prove private storage writes and ordinary
session denial; fake executor tests cannot prove sandbox enforcement. Live
capture still requires the real client and transcript acceptance evidence.

The bridge emits claude-code-shaped payloads for `SessionStart`,
`UserPromptSubmit`, `PreToolUse`, `PostToolUse`, and `Stop`.
Its `Stop` payload carries neither assistant text nor a transcript path, so the
Stop event is captured value-free and marked pending native finalization, and
flush resolves the turn from the installed binding's session store under
`$DSH_HOME/sessions/`; an ambient `DSH_HOME` is used only without a loadable
binding. The log artifact must be a real regular file no larger than 64 MiB,
owned by the current user and reached only through directories with the same
property; the project directory matching the hook's `cwd` wins, and an ambiguous
session id leaves the event pending. The same 64 MiB cap applies to decoded JSONL,
alongside a 500,000-record cap. Crossing either bound settles the affected Stop
as a value-free completion with a fixed diagnostic, because a growing log will
not become readable by retrying. Later answers in that oversized log therefore
cannot be recovered by this bounded reader.

Because the bridge carries no turn identity, capture seeds `dsh_turn_ordinal`
from the log's existing user-sourced prompts on first SessionStart or resume.
A local prompt digest validates the selected native prompt; a shifted ordinal
recovers the latest matching prompt, and no match settles value-free. The digest
stays in local state and pending events and is removed before upload. Native
plugin and agent-instruction messages do not count as user prompts, even when
the bridge emits UserPromptSubmit for their inbox batch. A Stop
without a trusted ordinal uses its prompt digest; legacy events without either
anchor follow the latest started turn, waiting if it is still open.

The log's first record must be its own session header. Finalization requires the
native `turn/end`; dsh writes it after synchronous Stop returns, so dsh Stop
queues durably and starts a detached flusher without a foreground polling wait.
Unchanged log artifacts reuse the previous projection during polling. Multiple
user prompts inside one native turn own separate step segments. Multiple human
messages in one pre-step inbox batch form one prompt. A local Stop ordinal splits
plugin continuations at native Stop markers, counting multiple handler markers
in one step only once. This keeps repeated Stops from duplicating answers or
accounting. Reasoning blocks are
excluded, and a failed final model attempt leaves the final answer empty instead
of promoting preceding intermediate text.

In `trace` and `raw` modes, earlier assistant text and missing tool records ride
along as children of the Stop event. Recovery tracks tool ids and hook phases,
so a captured call does not hide a missing result. A turn that exceeds the
bounded tracking list records an overflow and recovers no tools. A sealed turn
is never rehydrated. The log applies the hook plane's fences for Witself sealed
tool names, MCP wrapper payloads naming a sealed tool, and shell payloads invoking
the sealed CLI. Later tool payloads and assistant text remain sealed. Native dsh
`subagent` and `subagent_fork` calls are conservatively omitted because parent
relay output carries no trusted child sealing provenance.

On macOS, Codex policy is merged into `/etc/codex/requirements.toml`; an
existing managed hook directory is reused when one is already defined. Claude
Code receives an isolated drop-in at
`/Library/Application Support/ClaudeCode/managed-settings.d/50-witself.json`.
Linux uses `/etc/codex/requirements.toml` and
`/etc/claude-code/managed-settings.d/50-witself.json`. The hook policy invokes
an administrator-owned runner, and the runner records the absolute Witself
executable selected at installation. Reinstalling updates that path and the
capture-mode event set without duplicating handlers.

Grok Build receives `~/.grok/hooks/witself.json` and a native MCP entry in
`~/.grok/config.toml`. Cursor merges handlers into `~/.cursor/hooks.json`,
preserves unrelated entries in `~/.cursor/mcp.json`, and asks the Cursor CLI to
enable the `witself` MCP registration. Cursor is now the Grok Build desktop
app; these files serve the desktop app and the older Cursor CLI. Cursor also
receives an always-applied MDC routing rule at
`~/.cursor/rules/witself-memory-routing.mdc`. The path is discovered as an
ancestor rule for workspaces beneath the user's home. Current `cursor-agent`
builds ignore `CURSOR_CONFIG_DIR` for MCP discovery, so Witself rejects that
selector and does not write a routing rule into each project.

Grok Build also discovers Claude and Cursor hooks and MCP servers through its
compatibility layer. That discovery can otherwise run a Claude- or
Cursor-pinned Witself hook inside a Grok session and attribute the event to the
wrong agent. `witself install grok` therefore runs `grok inspect --json` as a
read-only preflight. It reports imported Witself hooks, rejects a foreign hook
that points at a different Witself executable, and rejects foreign Witself MCP
aliases that would remain callable beside Grok's native `witself` server. The
hook command itself also uses Grok's documented `GROK_HOOK_EVENT` environment
marker to ignore a Grok-originated invocation unless its installed runtime is
`grok-build`. Finally, `grok mcp list --json` must show the exact enabled native
user command that the installer requested; a project-scoped or foreign binding
cannot shadow it.

The installer deliberately does not write `[compat.claude]` or
`[compat.cursor]`: those switches affect unrelated user configuration. An
operator who wants to prevent the foreign processes from being launched at all
can explicitly set `hooks = false` and/or `mcps = false` for the applicable
vendor in `$GROK_HOME/config.toml`. The preflight also warns when Grok loads
Witself's Cursor rule; `rules = false` under `[compat.cursor]` stops all Cursor
rules. See Grok Build's official
[hook contract](https://docs.x.ai/build/features/hooks) and
[MCP compatibility controls](https://docs.x.ai/build/features/mcp-servers).

The installer does not set Codex `allow_managed_hooks_only` or Claude Code
`allowManagedHooksOnly`, so unrelated user, project, and plugin hooks remain
available. If Claude Code is already governed by a higher-precedence server or
MDM managed-settings source, deploy the same hook object through that active
source instead; Claude Code does not merge separate managed tiers.

`witself uninstall codex|claude|grok|cursor` removes the MCP registration,
integration binding, managed memory-routing block or dedicated rule, and the
recorded user or managed hooks. Agent tokens and pending local transcript events
are deliberately preserved. Cursor uninstall removes its dedicated MDC rule
when empty and preserves unrelated Cursor MCP and hook configuration.
`--managed-hooks` forces removal of the administrator-managed policy for a
supported runtime. If the local integration record is missing, uninstall makes
no changes; reinstall that runtime integration to reconstruct a rollback-safe
binding, then uninstall it.

## Capture And Delivery

Hooks write an owner-only event file to
`~/.witself/capture/outbox/<runtime>/` before starting a detached flush. The hook
returns success even when the network is unavailable, so transcript storage
does not block or break the agent runtime. A failed flush leaves the event in
the outbox; the next hook retries it, or it can be retried explicitly:

```sh
witself transcript flush --runtime codex
witself transcript flush --runtime claude-code
witself transcript flush --runtime grok-build
witself transcript flush --runtime cursor
witself transcript flush --runtime dsh
```

Codex capture follows Codex's own persistence boundary: when a hook's
`transcript_path` is null or empty, Codex did not persist that session as a
rollout, so Witself does not treat it as the agent's narrative record. This
structurally excludes the desktop app's internal background agents, without
matching prompt text, and also excludes deliberately ephemeral sessions such as
`codex exec --ephemeral` and non-persisted app-server threads. Witself neither
captures nor emits automatic memory hydration for those sessions. This boundary
is enforced by the `witself` binary that the managed Codex hook runner executes,
so the exclusion requires `v0.0.273` or later in that executable. An older hooked
binary can still queue ephemeral events, which each flush by an upgraded build
re-quarantines. Witself keeps a value-free,
session-hash-named audit marker under
`~/.witself/capture/skipped/codex/` containing only `schema_version`, `runtime`,
`reason`, `session_hash`, `first_seen`, `last_seen`, `events`, `hook_events`,
`runtime_version`, and `model`. On flush, already-queued Codex events without a
source transcript path are moved, never deleted, into
`~/.witself/capture/quarantine/codex/`; an operator may inspect or delete that
quarantine directory by hand. A move that fails is held from upload for that
run, and the flush exits 1. The cumulative record is the quarantine directory
plus the skipped markers, because a hook-spawned detached flush prints nothing.

A queued event whose account, realm, agent or location differs from the
runtime's installed binding is held for its binding. It stays in the outbox,
where sealed redaction still reaches it, and uploads only if that binding is
installed again, once its turn is complete. Held-for-binding events are reported
in the `identity-mismatch` bucket and alone no longer make a flush exit 1; any
other deferral still does. This change never moves, uploads, releases or deletes
held-for-binding events. How an operator retires that backlog remains an open
decision on [issue #335](https://github.com/witwave-ai/witself/issues/335).
`transcript fence` refuses a session that still holds such an event. Pathless
Codex events follow the existing ephemeral-quarantine path first, as described
above; status and flush summaries never count them in `identity-mismatch`.

Before changing a runtime's agent, account, realm or location, run
`witself transcript flush --runtime RUNTIME` and check
`witself transcript status --runtime RUNTIME`: events still queued will be held
for the old binding after the change.

### Known capture limitations

- [Issue #339](https://github.com/witwave-ai/witself/issues/339): Stop and
  SessionEnd hooks now attempt a best-effort foreground flush with a maximum
  three-second budget before spawning the normal detached flusher, except dsh
  Stop, which must return before its native completion fence can land. On macOS
  and Linux the detached flusher starts in its own session and process group,
  with detached standard streams and no controlling terminal, so it survives
  the headless client exiting. Flush failures never fail the hook; undelivered
  events remain in the durable outbox. Once the hooked binary includes this
  fix, an explicit foreground flush is optional belt-and-braces before
  verifying delivery.
- [Issue #335](https://github.com/witwave-ai/witself/issues/335): Codex
  app-server delegated sessions end without a terminal fence, so their final
  turn remains in the local outbox until a companion emits
  `witself transcript fence --runtime codex --session <session_id> --run <run_id> --turn <turn_id>`
  after the job completes, using the captured run and turn IDs pinned when
  that job starts, or `--latest` when the launcher cannot pin them. This
  implements the companion-emitted fence option; the operator-purge and
  liveness options remain undecided. The delegation orchestrator must wire
  this call into job completion.
- [Transcript release design](transcript-release-design.md): parked
  operator-release reference, unresolved safety findings, and proposed
  re-implementation slices for unfenced residue.
- [Issue #336](https://github.com/witwave-ai/witself/issues/336): the Codex
  persistence-boundary exclusion shipped in `v0.0.273` via
  [PR #341](https://github.com/witwave-ai/witself/pull/341). With that release
  or later installed as the hooked binary, pathless Codex sessions are
  structurally excluded at capture and queued pathless events are quarantined.
  No per-run subject rotation is needed for this exclusion; see
  [memory-runtime-acceptance.md](memory-runtime-acceptance.md#codex-pathless-sessions-are-structurally-excluded)
  for the separate certification-fixture and window-isolation requirements.

Captured content is NUL-safe: NUL bytes and their JSON escape sequences are
replaced with U+FFFD in bodies at capture (both the hook and batch-assembly
halves sanitize) and rejected in identifiers, and residual unstorable input
maps to a typed invalid-input error rather than a server failure.

An explicit foreground flush is a full delivery fence: it keeps draining every
currently uploadable event until the outbox is empty or a concrete delivery
error occurs. Individual network requests remain time-bounded. Detached
hook-triggered flushers are deliberately short-lived; if one reaches its work
window, the next hook retries the durable remainder.

If a flusher fails while a competing hook has queued new eligible work, it
hands that work's trigger to one detached successor after releasing ownership.
Unchanged failures and privacy-held turns do not repeatedly spawn flushers;
an ongoing outage can still leave events queued for a later hook or manual
flush. A successor applies the usual binding, completion, and suppression checks.

Flush ownership uses a permanent kernel lease alongside the legacy PID marker.
Do not delete the lease file to clear a busy queue: process exit releases its
kernel lock. When upgrading from a binary that uses only the PID marker, let
old uploaders exit before starting new ones. The new lease serializes new
uploaders and respects a live legacy owner, but cannot coordinate a stale-lock
reclamation already in progress in an old binary.

`witself transcript fence --runtime RUNTIME --session <session_id> --run <run_id> --turn <turn_id> [--reason job-completed]`
appends a synthetic `turn.completed` system event
with body `delegation job completed`, `synthetic_fence: true`, and the reason
in its data, then starts the normal flush. `--runtime` accepts any runtime
capture knows, so every headless lane can close its own jobs. It requires an
existing local session with a matching bound run and uses the same hook enqueue
and turn bookkeeping as a real Stop. The orchestrator must pin the captured run
and turn IDs when the delegated job starts and reuse those exact IDs for every
completion retry; it must not read the current IDs when completion arrives.
A session-only fence is refused. Repeating the most recent synthetic completion
in the current run is a no-op, including after its events have flushed or
subsequent prompts have opened newer turns. Once a later fence completes or a
new run starts, older completions are rejected as stale. Other mismatched
identities are refused without changing the current turn. Unknown sessions and
sessions with no open turn are refused unless they are an idempotent repeat.
A turn the runtime carries in its own ids, which local state never opens, is
fenced only while the upload gate still holds its events. Sensitive turns
retain the sealed-tool suppression: pending content is redacted through the
same path as Stop before the fence can release the turn. The synthetic marker
is retained, but a sensitive turn's caller-provided reason is omitted. The
command does not capture ephemeral sessions or recover missing assistant text.

### Headless Job Completion And Resumed Runs

A headless launcher that cannot pin ids runs
`witself transcript fence --runtime cursor --session <session_id> --latest --reason job-completed`
as the last step of the job, after the agent process exits. `--latest` derives
the session's bound run from local capture state and closes every turn of that
session whose queued events the upload gate still holds, including turns
orphaned by an earlier resume. It is idempotent: with nothing held it makes no
event and exits 0, including after the runtime's own SessionEnd has removed the
session's local state, so a launcher may always call it once the agent process
has exited. `--latest` and the pinned
`--run`/`--turn` form are mutually exclusive. Nothing here is age- or
inactivity-based; only a real completion signal from the launcher, the runtime,
or a run rollover releases a turn.

Resuming a provider session (`agent -p ... --resume <session_id>` for Cursor,
and the equivalent for other runtimes) keeps the session id and starts a new
run. Capture now closes the prior run before binding the new one: the first
event of the restarted session enqueues one synthetic `turn.completed` event
per still-held turn of the prior run, with body
`run completed when the session restarted` and `synthetic_fence: true`. The
reason names the restart the runtime reported in its session-start `source`:
`resumed` (the default when a runtime sends no source) or `cleared`. A
session-start with source `compact` is context compaction, which Claude Code
can report in the middle of a running turn; it keeps the run and the open turn
and fences nothing, so a sealed tool later in that turn still suppresses the
prompt captured before compaction. Those terminal events carry the prior run's id, are written before
the restarted run's first event, and never reorder or drop anything: both runs
reach the ledger in capture order. The outbox format is unchanged and a
rollover needs no new state field, because the events still held in the outbox
are the durable record of what to close. The session-state file gains one
additive field, `sealed_turns`: the run/turn pairs that handled sealed
material, recorded before their redaction is attempted and kept across run
rollover, so a fence can still close such a turn sealed when the redaction that
would have marked its queued events failed.

A rollover fence is best-effort in the capture path: if the outbox cannot be
projected (an unreadable queued file, or one written under a different
binding), the hook is still captured and the fence is skipped, so capture never
stops on a flush-side problem. `transcript fence --latest` closes the prior run
once that file is resolved or removed. A fence redacts a turn exactly when the
hook path sealed that turn: one of the turn's own queued events already carries
the sealed marker, or `sealed_turns` recorded it. The session's run-level
sealed flag is never projected onto other held turns, because the hook path
clears that flag at the next real prompt, so closing an older or later turn
never rewrites content that no sealed tool touched. A sealed fence re-runs the
turn's redaction, which retries one that failed at capture time.

`witself transcript status --runtime RUNTIME` and every deferring
`witself transcript flush` print the same value-free backlog buckets:

- `identity-mismatch`: events queued under another account, realm, agent or
  location of this runtime, held for that binding. They can upload if it is
  installed again, once their turns are complete. This bucket requires a
  readable local binding and excludes pathless Codex events. When the binding
  is missing or cannot be read, status leaves the bucket out, prints
  `witself: identity-mismatch not classified: no readable <runtime> binding`
  on stderr, and still exits 0.
- `no-fence`: the session's bound run is still waiting for a terminal event.
- `run-mismatch`: the events belong to a run the session no longer binds, which
  an older build orphaned on resume. `--latest` recovers them.
- `session-unbound`: the session has no local state while events are still
  held, so no local command can derive their missing terminal. These events
  stay queued and value-free. Both fence entry points refuse such a session on
  purpose, because publishing a
  terminal for an identity this install can no longer prove is exactly the
  age-based release that issue #335 rejected; how an operator retires that
  backlog remains open there.

The buckets are counts only. Held-for-binding events are reported but are not a
flush failure. A flush that defers events for another reason, such as a server
rejection or an upload-ready event queued behind a held turn, reports the
remainder as `other`.

Cursor's `beforeSubmitPrompt` hook wraps the visible prompt in one provider
timestamp and `user_query` envelope. Witself removes that transport-only
wrapper before writing the canonical user body, but only when the entire value
matches the exact native grammar with one non-empty single-line timestamp, one
query pair, no extra bytes, and at most 256 UTF-8 bytes in the timestamp.
Malformed, nested, repeated, or otherwise ambiguous wrappers are retained
unchanged. The same strict compatibility rule lets acceptance verification
recognize transcripts captured before this normalization without weakening
duplicate-prompt detection. Other runtimes and ordinary prompt markup are
unaffected.

Grok Build has one provider-specific ordering rule. Its synchronous `Stop` hook
finishes before the native session file receives the final assistant response.
Witself therefore leaves an unresolved Grok Stop event in the local outbox and
the detached one-shot flusher finalizes it only after the trusted native file
contains the exact matching Stop execution, assistant chunks, and subsequent
`turn_completed` fence. Finalization atomically rewrites the original event
before upload, preserving its event, turn, reply, and retry identities. An
incomplete or unsafe native file remains pending and blocks only later events
for that same transcript; other Grok sessions can continue to flush. When a
session ends, Grok sends one more `Stop` with the reason `shutdown` that names no
prompt. It belongs to no turn, so the flusher closes it without content after
the same bounded wait.

Normal use is automatic: the Stop-triggered one-shot flusher usually observes
the post-hook append, and every later Grok hook retries any prior pending turn.
For a deterministic final-session fence after the Grok process exits, run
`witself transcript flush --runtime grok-build`. This command reads no model,
launches no client or inference, and is not a daemon, wrapper, or background
curator.

Capture modes are cumulative:

- `messages` records session, prompt, response, subagent, and compaction
  lifecycle events that the runtime exposes.
- `trace` also records runtime-exposed tool calls/results, failures,
  permissions, notifications, and Cursor thought summaries.
- `raw` also retains the hook envelope, local transcript path, and other
  runtime-exposed fields. It still cannot expose hidden chain-of-thought.

Visible bodies larger than one entry are split into ordered 60 KiB chunks and
are never silently truncated. Append batches are also split by both entry
count and encoded JSON size so escaping cannot push a valid large event beyond
the server request limit. A bounded raw hook envelope is stored in the
entry payload; oversized raw envelopes keep a digest and byte count in Postgres
while the complete pending event remains in the local outbox. There are no
per-token or streaming writes. Flushes use batches of at most 100 entries, and
reads use bounded forward pages or a bounded tail.

Every entry also has a provider-neutral JSON payload with `kind`, canonical and
native event names, runtime/session/run/turn ids, location, model, cwd, and
typed `data`. Tool entries keep structured name, use id, input/output or error;
turn entries keep status, reason, duration, and token usage when supplied.
Large structured values retain a digest and byte count instead of overrunning
the 16 KiB payload limit.

Every entry uses the same nullable `provenance` object across Codex, Claude
Code, Grok Build, and Cursor. `runtime` is always the installed integration;
`runtime_version` is captured from the native CLI at installation and may be
overridden by a version explicitly supplied by the hook. `model_provider` and
`model` are recorded only when a runtime supplies them. When a response hook
omits the model but the runtime's bounded native session transcript contains
it, Witself records that exact value with source `native_transcript`. A parallel
`sources` object identifies `integration`, `cli`, `hook`, or
`native_transcript` provenance for each value; unavailable values and sources
are JSON `null` rather than inferred. Runtime version remains associated with
each entry's `run_id`, so resumed transcripts can accurately span runtime
upgrades without adding a separate run table.

The common lifecycle is session start, user prompt, turn stop, tool call/result,
subagent start/stop, and pre-compaction. Witself also records session end,
turn/tool failures, post-compaction, permission events, notifications, and
Cursor thought summaries where the runtime exposes them. Missing provider
events are never fabricated, and a thought summary is not treated as hidden
chain-of-thought.

## Reasoning And Execution Traces

Witself does not request, expose, or store raw hidden chain-of-thought. When an
enterprise needs to understand a complex action, an integration may record:

- The visible prompt and final response.
- Explicit tool calls and sanitized tool results as `tool` entries.
- A concise decision or rationale summary in a visible assistant/system entry.
- Model, timing, citation, and cost metadata in the small JSON payload.

This provides an inspectable execution record without treating private model
reasoning or every internal token as durable customer data.

## Usage Accounting

Transcript usage is recorded in the product-owned `usage_events` ledger and
transactionally projected into hourly and daily `usage_rollups`. It is not
owned by Stripe or another billing provider.

- `transcript_created`: one transcript, idempotent by transcript id.
- `transcript_entry_write`: newly inserted entries only; external-id retries
  add zero.
- `transcript_entry_read`: entries successfully returned to the owning agent;
  account-operator audit reads add zero.
- `transcript_storage_byte`: logical captured content bytes. It sums external
  ids, roles, visible bodies, JSON payload/artifact bytes, model labels, reply
  ids, titles, and transcript metadata. Generated database ids and storage
  engine overhead are excluded.

Usage events and rollups move inside the account archive. They are immutable,
value-free accounting history and survive expiration of the referenced
transcript payload. Import therefore accepts a well-formed transcript subject
that retention enforcement deleted, while still requiring an exact agent/realm
match whenever that transcript is present in the archive. Import restores usage
verbatim and does not meter the restore itself. `GET /v1/usage` and
`witself usage` expose only the bearer-token agent's own rollups in this slice;
realm/account aggregation and billing conversion remain deferred.

Redaction writes no usage events or rollups and does not decrement historical
`transcript_storage_byte` usage. The retained-bytes counter instead receives the
exact signed delta from replacing body, payload, and artifacts; a marker may be
larger than a short original entry, so that counter can increase or decrease.

### Storage usage counter

Schema 101 adds the cell-local `transcript_storage_usage` counter, which measures
retained entry bytes: the entry half of `transcript_storage_byte`, including
external ids, roles, visible bodies, JSON payload/artifact bytes, model labels,
and reply ids. It excludes conversation titles and metadata, the entry's own
generated id, and storage engine overhead. Sixteen shards per account are chosen
by transcript. Statement triggers apply signed, linear byte deltas in the same
transaction as each entry insert, update, or delete; UPDATE applies the net
change for each account/shard. There is no subtraction clamp. A positive delta
that creates a row starts it as `exact = true`; a decrease that creates a missing
row, or drives an existing row below zero, leaves it non-exact for reconciliation.

At migration time (T0), every account with existing entries gets all 16 rows at
zero bytes with `exact = false`; the migration does no entry backfill. Import
sets the transaction-local `witself.transcript_storage_usage_bulk` setting to
skip trigger accounting, then resets all 16 account rows to zero and non-exact
with fresh `reconcile_epoch` values, without recounting entries. This also resets
rows left from an earlier incarnation of the account. An already-imported replay
leaves those rows and epochs unchanged.

The `transcript_storage_reconcile` worker job is off by default. One advisory
lease permits one reconciler per cell. For each pending shard it measures the
entries and counter together in a bounded, read-only REPEATABLE READ snapshot,
paging entries and pacing queries with bounded sleeps inside the transaction.
It then adds the measured difference to the latest counter value with an epoch
compare-and-set. This preserves concurrent trigger deltas and rejects a stale
measurement after an import reset, row recreation, or another reconcile. A
successful non-negative result becomes exact. The worker defers accounts with
an evacuation id and closed accounts awaiting purge, and checks eligibility
again when applying. Purged tombstones can reconcile to zero. See
[cell-worker.md](cell-worker.md) for enablement, pacing, and operator status.

The exact flag detects drift only when a write drives a row below zero; it does
not detect arbitrary out-of-band changes. Any future change to either
`witself_transcript_entry_storage_bytes` or `witself_transcript_storage_shard`,
any table rewrite or TRUNCATE that bypasses the triggers, and any bulk untracked
write must, in the same transaction, set every affected counter row to
`exact = false, reconcile_epoch = nextval('transcript_storage_usage_epoch_seq')`.
A shard-function change must also insert all 16 rows for every account that has
entries.

There is no account foreign key: finalization leaves harmless orphan counter
rows, excluded by the reconciler's join to accounts; this job does not sweep
them. The counter is cell-local and never archived. Nothing enforces a transcript
storage cap yet. Future A2 enforcement must fail open for an account unless all
its counter rows are exact and non-negative.

## Structured Objects And File Artifacts

The object-store adapter in this section is roadmap-only and is not
implemented. Current integrations may use only the bounded inline behavior
described below.

Postgres `jsonb` is the right first-slice home for small structured objects:
tool arguments, result summaries, citations, decisions, and other bounded JSON.
It remains queryable and travels with the account archive.

Postgres can technically store arbitrary bytes in `bytea`, but Witself will not
use ordinary rows as a general file store. Generated documents, images,
archives, and other binary artifacts require a cell-local object-store adapter.
When that slice lands:

- Postgres stores `art_` metadata, ownership, content type, size, checksum,
  source entry, version, retention, and object key.
- Object storage holds the bytes.
- Account export/import carries both the metadata and blob manifest/content so
  moving an account never leaves its artifacts behind.
- Revisions create new immutable versions rather than overwriting prior output.

Until then, an integration may store a bounded structured result in `payload`,
but non-empty file attachments are refused instead of creating a non-portable
reference.

## First-Slice Surfaces

API:

```text
GET  /v1/transcripts
POST /v1/transcripts
GET  /v1/transcripts/{transcript_id}?after_sequence=0&limit=100
GET  /v1/transcripts/{transcript_id}?tail=true&limit=20
POST /v1/transcripts/{transcript_id}/entries
POST /v1/transcripts/{transcript_id}/entries:batch
POST /v1/transcripts/{transcript_id}/entries:redact
```

CLI:

```text
witself transcript create
witself transcript append TRANSCRIPT_ID
witself transcript list
witself transcript show TRANSCRIPT_ID
witself transcript tail TRANSCRIPT_ID --limit 20
witself transcript flush --runtime codex|claude-code|grok-build|cursor|dsh
```

The installed stdio MCP server exposes read-only transcript tools through
`witself.transcript.list`, `witself.transcript.get`, and
`witself.transcript.tail`. Hook capture remains the transcript write path;
model-initiated MCP transcript mutation is intentionally not part of this
slice.

The separate `witself.fact.propose_from_transcript` tool lets a supported agent
turn one explicit durable claim from one exact user entry into a fact candidate.
It fetches only that sequence, verifies the immutable transcript/entry
relationship and user role, and refuses an entry that carries a `redaction`
view. For an eligible entry it stores an evidence reference. It never mutates
the transcript or promotes the candidate to canonical truth. Semantic
interpretation stays in the supported agent integration, so transcript capture
remains provider-neutral and the service gains no model dependency.

Transcript rows physically present in the account snapshot are included in the
logical export/import stream in foreign-key order. Export never doubles as
retention enforcement: an expired conversation not yet reached by the bounded
worker moves with the account, including while the worker is disabled or in
preview. Once enforcement deletes an unheld conversation, later archives omit
the already-absent conversation and entries; terminal curation inputs retain
value-free counts and intervals as detached metadata. Bodies and payloads must
never appear in logs, metrics, errors, or account-event metadata.

`POST /v1/transcripts/{transcript_id}/entries:redact` lets the account's owner
operator remove selected entry content; there is no whole-entry deletion or
general editing endpoint. The account-level
retention worker may delete an expired whole conversation under the resolved
control-plane policy; it never truncates individual entries, and evidence or
curation provenance holds defer deletion. See
[transcript-retention.md](transcript-retention.md) for tier defaults, admin
exceptions, worker bounds, and the separation from memory retention.
The partial `transcript_entries_by_reply_to` index, built concurrently in
migration 0099, supports reply-reference checks during retention, evacuation,
and account purge, avoiding a scan of the whole entries table for each deleted
entry. Migration 0099 checkpoints this index and the two hot memory-curation
mutation cascade indexes before the remaining foreign-key indexes in 0100,
so retrying 0100 preserves the completed reply-reference index.

## Redaction

Only the account owner's operator credential can preview or apply redaction.
The operator row must be live (`deleted_at IS NULL`) and either root or have
the `account_owner` role. It may redact any transcript in its account, across
realms and owners, including transcripts of deleted agents. Agents and other
operators receive 403 before transcript lookup; a missing or foreign-account
transcript receives 404. The route requires a full access profile and accepts
active or suspended accounts only. Pending and closed accounts receive 403;
an evacuation in progress receives 409 `account move in progress`. No
direct-user authorization header or MCP redaction tool is used.

Preview uses `POST /v1/transcripts/{transcript_id}/entries:redact?dry_run=true`
with `from_sequence` and `until_sequence` in its JSON body. The inclusive range
must contain 1–100 existing entries. It takes no row locks and writes nothing.
The value-free response contains entry ids, sequences, roles, recognized capture
kinds, creation times, redaction state, a chunk-boundary warning, distinct
evidence-memory counts (with at most 20 sorted ids), and covering curation-run
counts. It never returns content, artifacts, unrecognized kind text, byte sizes,
or content hashes. Counts are informational and never concurrency guards.

Apply uses the same route without `dry_run`, the same range, the preview's
`expected_redaction_set_revision`, and an `Idempotency-Key`. Preview rejects the
revision and key. Unknown body fields, including `reason_code`, are rejected;
the server fixes the reason to `owner_request`. Responses use
`Cache-Control: private, no-store`.

The revision is lowercase SHA-256 over length-prefixed fields: the domain
`witself.transcript-redact.set.v1`, transcript id, decimal range bounds, then
each entry's id, decimal sequence, and redacted flag (`1` or `0`) in sequence
order. It contains no content, sizes, or impact counts. Apply checks the revision
after checking for an exact replay. A stale revision returns 409. A fresh
preview followed by apply on a fully redacted range returns 410.

The receipt id is `trd_` followed by the first 32 hexadecimal characters of
SHA-256 over length-prefixed fields: `witself.transcript-redact.receipt.v1`,
account id, transcript id, decimal range bounds, the expected revision, and the
trimmed `Idempotency-Key`. The key must contain 1–512 bytes after trimming.
Only the receipt id is stored, in the marker; the raw key is never stored.
The exact range, revision, and key replay the prior result when every selected
entry is now redacted. Reusing the range and old revision with another key
returns 409. There is no key record, so reusing a key for a different range is
not detected. Already-redacted entries retain their original markers.

Apply replaces body with
`entry content redacted at the account owner's request`, artifacts with `[]`,
and payload with exactly this marker plus `kind` only when it is in the closed
capture vocabulary:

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

The timestamp comes from the database clock in UTC at microsecond precision.
No other original payload key survives. Entry id, account, transcript, realm,
recorder, sequence, external id, role, model, reply link, and creation time stay
unchanged. The conversation's `updated_at` and `next_sequence` stay unchanged,
so redaction does not extend retention. The storage trigger maintains retained
bytes; the operation writes no usage, activity, curation-due marker, or transcript
read usage. One inline `transcript.entries.redacted` audit event records the
operator actor, transcript and receipt ids, range bounds, entry count, and newly
redacted count. Preview, replay, conflicts, and already-redacted refusal emit no
event.

In the same transaction, covering open or planned curation runs become
`abandoned` with terminal reason `transcript_redacted`, their claimed requests
become `cancelled`, and their active lanes are released with a new fencing
generation. Coverage includes overlapping transcript/transcript-coverage ranges
and overlapping transcript cursor intervals. Applied and non-overlapping runs
are unchanged. This emits no separate curation event or mutation receipt.
Preview reports `curation_runs_to_cancel`; every receipt includes
`cancelled_curation_run_count`, which is zero for preview and replay. Existing
memory evidence remains intact. Fact proposal, set, and candidate confirmation
refuse a source reference resolving to a redacted entry in the caller's own
scope; opaque, foreign, and missing references retain their existing behavior.

Redaction changes only the live entry rows. Copies made before the redaction committed keep the original content until their own retention removes them:

- per-account archive snapshots in R2 (the initial lifecycle for the `accounts/` prefix is 90 days);
- cell-wide PostgreSQL dumps and pre-migration dumps, on their own retention;
- exports and evacuation archives already written or downloaded, including one whose snapshot began before the redaction committed;
- PostgreSQL's own dead row versions and write-ahead log, until vacuum and log recycling reuse that space.

Restoring or importing one of those copies brings the original content back without the redaction or its audit event, so redact again after any such restore. Redaction also does not reach copies held outside the entry: memories, memory evidence excerpts, facts and fact candidates written from the entry, curation plans, a client's local capture outbox, runtime-native session files, and anything already sent to a model provider.

Redaction does not revoke or rotate a leaked credential; rotate it separately.
Cell-wide PostgreSQL dumps and pre-migration dumps have no automatic retention; they remain until an operator deletes them.
