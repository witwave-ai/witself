# Local checks for a verified release roll

Run `make check-local` before pushing. It refreshes `origin/main`, examines the
complete change, and selects the required local gate. This saves repeated local
application testing when a cell only moves to an already tested release. Full
GitHub PR and post-merge CI remain required.

The command retains the existing brochure-only path and the
[audited research documentation path](docs-validation.md). All other changes
use the full application gate unless the deployment-specific classifier and
verifier both pass. Prepare PostgreSQL and the locked Worker dependencies for
the full path as described in [CLAUDE.md](../CLAUDE.md). The selector requires database and
Node tests on that path; an unset database cannot silently skip integration
coverage.

`make check` also runs `check-static` for ShellCheck and actionlint; set
`WITSELF_TEST_REQUIRE_STATIC=1` to fail when either local tool is missing instead
of accepting a `NOT RUN` result.

Before the full race suite, `make check` runs `check-localcell-stream` to require
CI's complete Local Cell Go test JSON results; missing Node reports `NOT RUN`
unless `WITSELF_TEST_REQUIRE_NODE=1` makes it fail.

## The order of `make check`

On Linux, `make check` runs `check-infra` beside its Go phase, the Local Cell
stream check followed by the root race suite. After `go build`, one recipe line
calls [the gate script](../scripts/check-gate.py) with the private target
`check-go-phase` and with `check-infra`. The Go phase writes to the log as it
runs; the output of `check-infra` is held and follows it in the log, whichever
finished first. The memory proofs, the lints, `govulncheck` and
`check: all gates green` start only after both sides have ended, with nothing of
either still running. A failure of either side fails `check`. `make check-local`
reaches `check` without a job limit, so it takes this path too.

Within the root race suite, the tests of `internal/localcell` run in
`LOCALCELL_TEST_PARTS` processes side by side (4 by default, CI's number; 1 turns
the split off). `scripts/ci-localcell-tests.sh` lists the tests of each part
before the store databases are allocated, and no test starts unless the parts
together hold every test of the package exactly once. Each part has the whole
time limit and takes up to about 1.5 GB of memory. A red part is named in the
log, `localcell part 2 of 4: FAIL (exit 1) 612.3s`, with its output behind the
lines of all parts.

`make check` keeps the serial order, `check-infra` last, on a system that is not
Linux, without `python3` on the path, with GNU make older than 4, with
`CHECK_INFRA_SERIAL=1` (on the command line or in the environment; any
non-empty value), with `MAKE` set in the environment or on the command line,
under `make -e`, and in the modes `-n`, `-q`, `-t` and `-i`. Make reads the
system, `python3`, its version and the switch when it reads the Makefile, and
the modes again when it expands the recipe of `check`, so a mode that another
makefile, an `--eval` string or a `MAKEFILES` entry adds later also keeps the
serial order. No flag, and no variable set on the command line or in the
environment, turns the overlap on where these conditions say off. Make code that
is evaluated into this Makefile (an `--eval` string, a `MAKEFILES` entry or a
makefile that includes this one) can change anything in it, as it can redefine
`check` itself; that holds for the serial recipe as well. With a job limit (`-j` in any form, a load limit or a parent's
jobserver) the script runs `check-go-phase` and then `check-infra`, one after
the other, before the memory proofs.

The serial paths keep today's behaviour, including that a step which hands work
to a child process and exits is not noticed. Beside each other, a side is
rejected if a process it started is still running ten seconds after its make
has exited. Either way, a program that ignores its own failed write is not
noticed, as today, and work handed to a service that is already running is
outside what the script can see.

Beside each other, the two sides compete for processors and memory, and some
tests have tight time budgets. Read a red gate before you rerun it. To get the
serial order, rerun with `CHECK_INFRA_SERIAL=1` (for example
`CHECK_INFRA_SERIAL=1 make check-local`). A red under the overlap that a serial
rerun does not show is a finding against the overlap: report it with the name of
the failing test. Three such findings in a week turn the default back to serial
until they are understood.

The script's lines start with `check-gate: `. It prints none of the lines a
gate wrapper counts; only `check: all gates green` certifies a gate.

| Line | Meaning |
|---|---|
| `check-gate: check-go-phase Ns, check-infra Ns` | Both sides ran beside each other; their durations in whole seconds. |
| `check-gate: running serially (switch, job limit or unavailable kernel support)` | A job limit or missing kernel support: the two targets ran one after the other. |
| `check-gate: stopping check-infra after check-go-phase failed` | The Go phase failed; `check-infra` was stopped and its output so far follows. |
| `check-gate: TARGET left pid PID (NAME)` | That side left a process running past its ten seconds; the side is rejected. |
| `check-gate: runner fault` | The script itself failed (status 125); the gate is red. |
| `check-gate: usage: MAKE FIRST SECOND`, `check-gate: make execution disabled` | A wrong call or a no-execution mode; the gate is red. |

## What qualifies

The first version deliberately accepts only one existing catalog cell at a
time. Its generated `apps.witselfServer.chartVersion`, `imageTag`, and
`imageDigest` must advance together. Every other byte stays unchanged. The
classifier checks branch commits, the index, the working tree, and untracked
files, so reversing or hiding an unrelated edit does not earn the shorter path.
A shared integrity check also checks raw tracked-file bytes before every
shorter path, including the existing brochure and documentation paths.
An unavailable or redirected repository context refuses before fetching.

First provisioning, multiple-cell changes, rollbacks, PostgreSQL
or backup image changes, secrets, configuration changes, source edits, and
changes to the checking tools or policy stay on the normal full path. This is
not an alternative to generating values with `scripts/roll-cell.sh`.

## What the focused gate proves

The verifier binds the target's local and remote release identities to a
published stable release and its completed successful release workflow. It
checks the pinned image and released chart against that identity, verifies
signing/provenance, checks generated-values consistency, and renders the
selected cell using the verified released chart.

A version-pin-only diff can still select a binary that migrates the database.
The focused gate therefore also compares migration sources and orchestration
between the previously pinned and target releases. It cannot replace the
existing schema attestation or backup-evidence requirement in `roll-cell.sh`.
Confirmed different migration sources select the full local application gate
automatically. Unknown migration sources stop verification. The normal
schema-change and backup procedure still applies to those releases.

Missing tools, unavailable release evidence, identity mismatches, failed
verification, or a changed checkout stop the gate. A full application test run
does not turn a mismatched artifact into a verified release. Resolve the failed
proof or follow the normal full validation and release procedure; do not bypass
the error with a locally authored success receipt.

To preserve the local verdict:

```sh
scripts/run-gate.sh --log /tmp/local-check.log -- make check-local
```

The exact implementation is in [the selector](../scripts/check-local.mjs),
[scope classifier](../scripts/local-roll-scope.mjs), and
[focused verifier](../scripts/check-local-roll.mjs). Their regression tests run
inside the existing roll-cell contract suite in full local, CI, and release
checks. The generated roll-state matrix uses that suite's `--cell-derived-only`
mode to repeat all original cell-dependent contracts without repeating the
local-gate tests, which establish their own fixtures. The selector is a local
command, not a mandatory Git hook. Repository
policy directs humans and agents to use it; GitHub independently enforces the
selected scope and required checks.
Release-roll-only changes still require full GitHub application checks.

## What stays unchanged

Review the generated diff, settle every applicable PR check at its exact head,
squash-merge with the reviewed head fence, and verify exact post-merge CI.
Deploy backup before serving and verify live convergence. Existing release
publication, schema/backup evidence, and credential-handling requirements still
apply. This command performs checks only; it does not push, merge, publish, or
deploy anything.
