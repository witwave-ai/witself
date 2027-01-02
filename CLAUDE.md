# Working in this repository

## Gates

Before every push, use the deterministic local check selector:

```sh
make check-local
```

It fetches `origin`, compares against `origin/main`, and includes the complete
branch plus staged, unstaged, and untracked files. Do not substitute a narrower
base or decide eligibility from a short diff. It selects one of five paths:

- **Brochure only:** the existing positive `website_only` classification installs
  locked website tooling and runs `make check-product-site`. Its exact allowlist
  remains in `scripts/ci-product-scope.mjs`.
- **Audited research documentation only:** regular, non-executable additions or
  edits directly under `docs/research/local-cell/*.md`, plus `docs/README.md`,
  can select `make check-docs` when they exclude the documents in `testCoupledDocs`.
  The command validates local links, anchors, source-line bounds, and content.
  It selects the existing Go index contract, which needs no PostgreSQL, when its
  comparison includes the main docs index or cannot be established, and runs it
  after document and whitespace validation succeed. Deletions, renames, mode/type changes,
  unknown paths, and mixed changes stay on the full path. The same docs gate
  runs in PR and main CI. See [the docs gate guide](docs/docs-validation.md).
  The coupled documents `component-set-trust.md`, `standalone-policy.md` and
  `sync-contract.md` are listed in `scripts/docs-scope.mjs` and receive both
  documentation and application checks. The check searches every tracked Go
  file for the file name of each research document (the directory's README
  with its directory). A name anywhere in code or a comment requires its
  document on the list. The check only finds names that appear as contiguous
  text in the source.
- **WitSelf app only:** regular files of the kinds `scripts/ci-product-scope.mjs`
  names, added, edited or deleted below `apps/apple/` and nowhere else, run
  `make check-apple` with Xcode required. It refuses signing material by name,
  holds every tracked file to what a product release can take, runs the release
  script tests, builds the app and runs its UI tests in the iPhone and iPad
  simulators; on a machine without Xcode it fails. Mode or type changes, links,
  other kinds of file, and mixed changes stay on the full path, which runs
  `make check-apple` as well and says `NOT RUN` loudly where there is no Xcode.
  See [the app's check guide](apps/apple/README.md#checks).
- **Verified release roll only:** `scripts/local-roll-scope.mjs` must accept an
  existing cell's generated application chart version, image tag, and image
  digest as the only changes. `scripts/check-local-roll.mjs` then verifies the
  release, artifact identities, unchanged migration sources, generated values,
  and selected-cell rendering. Only its complete PASS replaces the full local
  application gate. Partial updates, downgrades, extra configuration, database
  or backup images, secrets, and source changes do not qualify. A confirmed
  migration-source change selects the full application path automatically.
- **Everything else:** run `make check`, including `check-infra`, with required
  PostgreSQL and Node tests. Prepare the isolated database and locked Worker
  dependencies described below before running this path. On Linux `check-infra`
  runs beside the Go phase and its output follows the Go phase in the log;
  `CHECK_INFRA_SERIAL=1` keeps the serial order (see the rollout gate guide).

These are standing, machine-checked local rules; no per-push exception is needed
when the selected gate passes. If release evidence or artifact verification is
missing or fails, the selector stops. Passing unrelated application tests does
not repair bad release evidence; resolve it or use the normal full validation
and release procedure. See [the rollout gate guide](docs/local-roll-gate.md).

A lane's run is green without the product's own checks having run. A release
tag therefore also needs the nearest earlier run on main that ran them:
`scripts/release-tag.sh` requires it through
`scripts/nearest-application-run.sh` and refuses when it cannot be read. For
the same reason a merge is proven by its own commit's run. A later commit's
green run counts only where that script finds the product's checks at the merge
commit or above it; `scripts/release-merge-pr.sh` and `scripts/roll-train.sh`
hold to that.

Shared dependencies, hosting, screenshot tools, workflows, check code, and this
policy always require the full path. Changes to this policy or any gate
implementation require the full path. Required PR check names, exact post-merge
checks,
backup-first rollout order, schema/backup obligations, and live convergence are
unchanged. The command does not push, merge, tag, deploy, or authorize a rollout.
It is not a Git hook and cannot prevent someone from bypassing local checks.
Never tag on red.

**Read a gate's verdict from its own output, never from a wrapper's exit
code.** A gate wrapped inline as

```
make check > gate.log 2>&1; echo "EXIT=$?" >> gate.log; tail -3 gate.log
```

exits with the status of the last command in the list — the `tail`, which
always succeeds. Anything reading that exit code, including an agent harness
reporting a completed background task, is told the gate passed when `make`
actually failed. Use `scripts/run-gate.sh`, which exits with the gate's real
status and ends its log with `run-gate: PASS <cmd>` or
`run-gate: FAIL <code> <cmd>`:

```
scripts/run-gate.sh --log /tmp/check.log check
```

To retain the selector's complete verdict, use
`scripts/run-gate.sh --log /tmp/local-check.log -- make check-local`.

### Store test workers

The local gate runs the store tests on two workers when
`WITSELF_TEST_DATABASE_URL` is non-empty. The database role must be allowed to
create databases. The gate creates the second worker's database on the same
server and drops it after the test job ends. Set `STORE_TEST_WORKERS=1` to run
one worker without allocating another database. Run only one gate at a time
per database server.

If the gate prints `store-allocation: cleanup kept <dir>`, wait for the test
job to end, then run `<dir>/storealloc drop -dir <dir>` to remove the databases
kept for cleanup.

CI's store job (`go-store` in `.github/workflows/ci.yml`) also runs two
workers through the allocator. The release workflow's store job runs one
worker and does not call the allocator.

### Local Cell test parts

The local gate runs the race tests of `internal/localcell` in
`LOCALCELL_TEST_PARTS` processes side by side, four by default as in CI. Each
part has the whole time limit and takes up to about 1.5 GB of memory. Set
`LOCALCELL_TEST_PARTS=1` to run them in one process. When a part fails, the log
names it in a line such as `localcell part 2 of 4: FAIL (exit 1) 612.3s` and
holds its whole output behind the lines of all parts.

## Tests that pass by not running

Three traps in this repository produce a green result that proves nothing:

- **PostgreSQL integration tests skip silently** when
  `WITSELF_TEST_DATABASE_URL` is unset. A local `make check` without a
  database has not exercised the store. Set `WITSELF_TEST_REQUIRE_DATABASE=1`
  to make an unset DSN fatal; use `WITSELF_TEST_REQUIRE_NODE=1` analogously
  for a missing Node executable. Before trusting one, start a
  database and export the DSN:

  ```
  docker run -d --name witself-test-pg -p 5599:5432 -e POSTGRES_PASSWORD=test postgres:16
  export WITSELF_TEST_DATABASE_URL="postgres://postgres:test@127.0.0.1:5599/postgres?sslmode=disable"
  ```

  Each test package then runs in its own database derived from the configured
  one. If that database cannot be created the package falls back to the
  configured database and prints `NOT RUN package_database_unavailable`; a run
  with that line is not isolated. `WITSELF_TEST_REQUIRE_PACKAGE_DATABASE=1`
  makes it fatal; `make check-local` and CI set it, so the test principal must
  be allowed to create databases.

- **A fresh git worktree has no `node_modules`** under `infra/cloudflare/*/`,
  so `check-infra` fails on a missing wrangler until `npm ci` has run in each
  worker directory. That failure is environmental, not a code defect — but do
  not paper over it, install and re-run.

- **The roll-state matrix needs a verified PostgreSQL child chart.** The
  runner fetches and verifies it. `WITSELF_TEST_SKIP_POSTGRESQL_CHART=1`
  skips the child-chart row loudly with a `NOT RUN test-civo-postgres-chart`
  line on stderr; a run with that line in its output is not a full gate, and
  the knob does not make `check-infra` work offline (the fetch contract
  checks still need the verified chart).

Prefer timing assertions that are proportional to the fixture's own timings
over absolute wall-clock bounds, which flake on a loaded machine.

## Generated and mirrored files

- `docs/feature-status.md` is generated from `featurestatus/catalog.json`.
  Regenerate with `make feature-status`; never hand-edit it. The catalog
  validator enforces closed vocabularies, byte caps (feature and gate
  summaries 320, `evidence_scope` 240, open-gate summaries 300), sorted
  evidence lists, and the existence of every referenced path.
- `internal/supportrunner/context/support-policy.md` is a byte-for-byte copy
  of `docs/support-policy.md` and a test enforces it. Edit both together.

## Change discipline

Commit locally per logical change; push, run CI, and tag once per feature
batch. Merge only at a settle-verified green: confirm the local head matches
the PR head, wait until every check has reported and none is failing, then
squash-merge with `--match-head-commit` and verify post-merge CI against the
new commit. The six required check names remain real, successful checks in every
lane: for a positively classified brochure-only change, they require passed
website validation and confirm application jobs were intentionally skipped.
For positively classified research documentation, they require successful docs
validation and confirm application and website jobs were intentionally skipped.
For a positively classified WitSelf app change, they require successful app
validation and confirm application, website and docs jobs were intentionally
skipped.
For application or mixed changes, every applicable application gate must pass.
Brochure-only merges publish automatically after the separate website checks;
mixed changes retain manual website publication after full CI.
