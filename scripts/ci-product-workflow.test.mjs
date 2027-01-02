#!/usr/bin/env node
import assert from 'node:assert/strict';
import {execFileSync, spawnSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {fileURLToPath} from 'node:url';
import {chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {dirname, join} from 'node:path';
import test from 'node:test';
import {isDeepStrictEqual, stripVTControlCharacters} from 'node:util';
import {assertGate} from './ci-product-gate.mjs';
import {classifyChanges} from './ci-product-scope.mjs';
import {checkGoTestJSON} from './ci-go-test-json-check.mjs';

const root = fileURLToPath(new URL('../', import.meta.url));
const databaseWorkflows = ['ci.yml', 'release.yml', 'memory-load-quality.yml'];
const files = [...databaseWorkflows, 'product-site-checks.yml', 'product-site.yml'];
// Ruby/Psych is already a repository gate dependency. Normalize YAML 1.1's
// interpretation of the top-level `on` key before inspecting workflow data.
const workflows = JSON.parse(execFileSync('ruby', ['-rjson', '-ryaml', '-e', `
  result = ARGV.to_h do |path|
    data = YAML.safe_load(File.read(path), aliases: false)
    data['on'] = data.delete(true) if data.key?(true)
    [File.basename(path), data]
  end
  puts JSON.generate(result)
`, ...files.map(file => `${root}.github/workflows/${file}`)], {encoding: 'utf8'}));

// CI-WALL-5 (ruling W5): CI's non-store Go tests run in two jobs split by whole
// package. scripts/ci-go-rest-packages.sh lists both sides from one checked
// `go list`: go-rest tests every non-store package but internal/localcell, and
// go-rest-localcell tests that one package with the same flags, environment
// and service. CI-WALL-8: the release workflow runs the same two jobs.
// CI-WALL-9: go-rest-localcell is a matrix of four parts of that package's
// top-level tests. scripts/ci-localcell-tests.sh names the tests of a part in
// one -run pattern, and each part writes and uploads its own coverage.
const inlineNonStoreSelection = 'go list ./... | grep -vE \'/internal/store(/|$)\' > "$RUNNER_TEMP/go-test-packages.txt"';
const goRestList = '"$RUNNER_TEMP/go-test-packages.txt"';
const goRestSelection = mode => `bash scripts/ci-go-rest-packages.sh ${mode} > ${goRestList}`;
const localcellParts = [1, 2, 3, 4];
const localcellStrategy = {'fail-fast': false, matrix: {part: localcellParts}};
const localcellPartLine = 'part=${{ matrix.part }}';
const localcellPatternLine = `pattern=$(bash scripts/ci-localcell-tests.sh "$part" ${localcellParts.length})`;
const localcellFilter = '-run "$pattern"';
// artifact is the uploaded name, profile the same file's name in the script.
const goRestSides = [
  {job: 'go-rest', step: 'test non-store', mode: 'rest', artifact: 'go-coverage-rest', profile: 'go-coverage-rest'},
  {job: 'go-rest-localcell', step: 'test Local Cell package', mode: 'localcell',
    artifact: 'go-coverage-rest-localcell-${{ matrix.part }}', profile: 'go-coverage-rest-localcell-$part', strategy: localcellStrategy},
];
const goRestRequirements = ['WITSELF_TEST_REQUIRE_PACKAGE_DATABASE', 'WITSELF_TEST_REQUIRE_DATABASE', 'WITSELF_TEST_REQUIRE_NODE',
  'WITSELF_TEST_REQUIRE_OPENSSL', 'WITSELF_TEST_REQUIRE_BOOTSTRAP_PARITY'];
const goRestFlags = ['-race', '-shuffle=on', '-timeout=60m', '-covermode=atomic'];
const goRestProfile = profile => `-coverprofile="$RUNNER_TEMP/${profile}.out"`;
const goRestSelfTest = 'bash scripts/test-ci-go-rest-packages.sh';
const localcellSelfTest = 'bash scripts/test-ci-localcell-tests.sh';
// The jobs release's required gate `go` waits for, each with the variable that
// carries its result into the gate's loop.
const releaseGoGates = {
  'go-rest': 'GO_REST_RESULT',
  'go-rest-localcell': 'GO_REST_LOCALCELL_RESULT',
  'go-store': 'GO_STORE_RESULT',
  'go-infra': 'GO_INFRA_RESULT',
};

function goInstrumentation(recipe, label) {
  const commands = [...recipe.matchAll(/(?:^|[;&])[ \t]*(?:exec[ \t]+)?go[ \t]+test[ \t]+(?=([^\r\n]*))/gm)];
  assert.equal(commands.length, 1, `${label} must have one main go test command`);
  const words = commands[0][1].match(/(?:[^\s"';&|\\]|\\.|"(?:[^"\\]|\\.)*"|'[^']*')+|[;&|]/g) ?? [];
  const args = [];
  for (const word of words) {
    if (/^[#;&|]/.test(word)) break;
    args.push(word.replace(/"((?:[^"\\]|\\.)*)"|'([^']*)'|\\(.)/g,
      (_, doubleQuoted, singleQuoted, escaped) => doubleQuoted?.replace(/\\([$`"\\])/g, '$1') ?? singleQuoted ?? escaped));
  }

  const flags = {};
  const booleans = /^(?:[10tTfF]|true|True|TRUE|false|False|FALSE)$/;
  let coverage = false;
  for (let i = 0; i < args.length; i++) {
    if (/^--$|^--?args$/.test(args[i])) break;
    const flag = /^--?(?:test\.)?(race|shuffle|cover(?:mode|profile|pkg)?)(?:=(.*))?$/.exec(args[i]);
    if (!flag) continue;
    const [, name, inlineValue] = flag;
    let value = inlineValue;
    if (name === 'race' || name === 'cover') {
      if (value === undefined && booleans.test(args[i + 1])) value = args[++i];
      value ??= 'true';
      if (booleans.test(value)) value = /^(?:1|t|true)$/i.test(value);
    } else if (value === undefined) {
      value = args[++i];
    }
    if (name === 'coverprofile' && value && value !== '/dev/null') value = '<path>';
    if (name.startsWith('cover')) coverage = name !== 'cover' || value === true;
    flags[name] = value;
  }
  return {flags, coverage};
}

test('gate and CI main Go tests use the same instrumentation flags', () => {
  // Make folds assignment continuations to a space. The shell removes them.
  const makefile = readFileSync(join(root, 'Makefile'), 'utf8').replace(/[ \t]*\\\r?\n[ \t]*/g, ' ');
  const gate = makefile.match(/^override CHECK_GO_RACE = (.*)$/m)?.[1] ?? '';
  const flags = goInstrumentation(gate, 'Makefile CHECK_GO_RACE');
  assert.ok(flags.coverage && flags.flags.race === true && flags.flags.shuffle === 'on' &&
    flags.flags.covermode === 'atomic' && flags.flags.coverprofile === '<path>',
    'Makefile CHECK_GO_RACE must use race, shuffle, atomic coverage, and a coverage profile');
  for (const [job, name] of [['go-store', 'test store'], ['go-rest', 'test non-store'], ['go-rest-localcell', 'test Local Cell package']]) {
    const step = workflows['ci.yml'].jobs[job]?.steps.find(step => step.name === name);
    const recipe = (step?.run ?? '').replace(/\\\r?\n/g, '');
    const ciFlags = goInstrumentation(recipe, `CI ${job}`);
    assert.deepEqual(ciFlags, flags, `CI ${job} main Go test instrumentation flags must match Makefile CHECK_GO_RACE`);
  }
});

// CI's store step pins the two-worker recipe that release also uses.
const storeLedger = '${{ runner.temp }}/go-test-store-ledger.txt';
const storeCoverage = '${{ runner.temp }}/go-coverage-store.out';
const storeLedgerCheck = 'bash scripts/check-store-ledger.sh "$WITSELF_STORE_TEST_LEDGER"';
const storeCover = 'go tool cover -func="$RUNNER_TEMP/go-coverage-store.out"';
const storeRunnerBuild = 'go build -o "$RUNNER_TEMP/storetest" ./internal/tools/storetest';
const storeAllocatorBuild = 'if ! go build -o "$RUNNER_TEMP/storealloc" ./internal/tools/storealloc >/dev/null 2>&1; then';
const ciStoreFlags = ['-race', '-shuffle=on', '-timeout=60m', '-covermode=atomic'];
const ciStoreProfile = '-coverprofile="$RUNNER_TEMP/go-coverage-store.out"';
const ciStoreDirectory = 'allocation_dir="$(mktemp -d "$RUNNER_TEMP/store-allocation.XXXXXX")" || exit $?';
const ciStoreCreate = '"$RUNNER_TEMP/storealloc" create -dir "$allocation_dir" -workers 2 || exit $?';
const ciStoreRunner = String.raw`"\"$RUNNER_TEMP/storetest\" -converter \"$converter\" -workers 2 -allocation \"$allocation_dir/allocation\""`;
const ciStoreDrop = ['if ! "$RUNNER_TEMP/storealloc" drop -dir "$allocation_dir"; then', "echo 'store-allocation: FAIL drop failed' >&2",
  'if [[ $test_status -eq 0 ]]; then test_status=1; fi', 'fi'];
const ciStoreStatusExit = 'if [[ $test_status -ne 0 ]]; then exit "$test_status"; fi';
const ciStoreLines = [
  'rm -f -- "$WITSELF_STORE_TEST_LEDGER"',
  `if ! ${storeRunnerBuild} >/dev/null 2>&1; then`, "echo 'store-runner: FAIL build failed' >&2", 'exit 1', 'fi',
  storeAllocatorBuild, "echo 'store-allocation: FAIL build failed' >&2", 'exit 1', 'fi',
  'if ! converter="$(go tool -n test2json 2>/dev/null)" || [[ "$converter" != /* || ! -f "$converter" || ! -x "$converter" ]]; then',
  "echo 'store-runner: FAIL test2json resolution failed' >&2", 'exit 1', 'fi',
  ciStoreDirectory,
  ciStoreCreate,
  'test_status=0',
  ['go test ./internal/store/...', ...ciStoreFlags, ciStoreProfile, '-exec', ciStoreRunner, '||', 'test_status=$?'].join(' '),
  ...ciStoreDrop,
  ciStoreStatusExit,
  storeLedgerCheck,
  storeCover,
];
const ciStore = 'ci.yml go-store: test store';
const storeStepSelfTest = 'bash scripts/test-ci-store-step.sh';
const releaseStore = 'release.yml go-store: test store';
const storeText = {
  skipped: `${ciStore} cannot be skipped`,
  ignored: `${ciStore} cannot ignore a failure`,
  allocatorBuild: `${ciStore} builds the allocator from ./internal/tools/storealloc beside the runner, once`,
  oneTest: `${ciStore} runs one go test command`,
  oneCreate: `${ciStore} calls the allocator's create once`,
  oneDrop: `${ciStore} calls the allocator's drop once`,
  countFromEnvironment: `${ciStore}: the worker count is the literal 2 in the workflow, not read from the environment`,
  createBeforeTests: `${ciStore} calls create before go test`,
  createFailure: `${ciStore}: a failed create ends the step before go test`,
  createCount: `${ciStore}: create allocates for the literal count 2`,
  createDirectory: `${ciStore}: create works in the directory the step makes new`,
  newDirectory: `${ciStore} makes the allocation directory new with mktemp -d below $RUNNER_TEMP before create, so that an earlier attempt's allocation cannot be taken`,
  packages: `${ciStore}: go test runs the store packages`,
  filters: `${ciStore}: go test filters no tests`,
  flag: flag => `${ciStore}: go test passes ${flag}`,
  profile: `${ciStore}: go test writes its coverage profile to $RUNNER_TEMP/go-coverage-store.out`,
  exec: `${ciStore}: go test runs the store runner through -exec`,
  runner: `${ciStore}: -exec runs the built store runner`,
  converter: `${ciStore} must pass -converter to the store runner`,
  workers: `${ciStore}: the store runner is given -workers`,
  workerCount: `${ciStore}: the store runner runs the literal count of 2 workers`,
  allocation: `${ciStore}: the store runner is given -allocation`,
  allocationFile: `${ciStore}: the store runner reads the allocation file create wrote in create's directory`,
  runnerArguments: `${ciStore}: the store runner is given only the converter, -workers 2 and the allocation`,
  testStatus: `${ciStore}: go test keeps its status in test_status, so that drop also runs after failing tests`,
  dropAfterTests: `${ciStore} calls drop after go test`,
  dropDirectory: `${ciStore}: drop removes what create allocated, in create's directory`,
  dropIgnored: `${ciStore}: a failed drop is not ignored`,
  dropLine: `${ciStore}: a failed drop prints its own line`,
  dropFails: `${ciStore}: a failed drop fails the step, also after passing tests`,
  statusExit: `${ciStore}: after drop, failing tests end the step with their own status`,
  dropBeforeExit: `${ciStore} calls drop before failing tests end the step`,
  ledger: `${ciStore} checks the store ledger once`,
  ledgerAfter: `${ciStore} checks the store ledger only after a successful drop and passing tests`,
  coverLast: `${ciStore} prints the coverage summary last`,
  lines: `${ciStore} runs exactly the builds, the converter's resolution, create, the tests, drop, the tests' status, the ledger check and the coverage summary`,
  env: `${ciStore} keeps its environment`,
  steps: 'ci.yml go-store: steps are checkout, Go, Node, the store tests, the three memory steps and the upload',
  releaseParity: `${releaseStore} must match CI's test store step`,
  selfTest: 'ci.yml runs the store step\'s self-test once, in helm-full',
  selfTestRuns: 'ci.yml: the store step\'s self-test cannot be skipped or ignore a failure',
};

function storeTestStep(sources, file) {
  const job = sources[file]?.jobs?.['go-store'];
  assert(job, `${file}: missing go-store`);
  const steps = (job.steps ?? []).filter(step => step.name === 'test store');
  assert.equal(steps.length, 1, `${file} go-store: exactly one step test store`);
  return {job, step: steps[0]};
}

// Splits one shell command line into words as goInstrumentation does, with
// each run of ;, & and | one word.
const shellWords = line => line.match(/(?:[^\s"';&|\\]|\\.|"(?:[^"\\]|\\.)*"|'[^']*')+|[;&|]+/g) ?? [];

// The runner's words inside -exec's double-quoted value, quotes kept.
function storeRunnerWords(value) {
  const inner = /^"((?:[^"\\]|\\.)*)"$/.exec(value ?? '')?.[1];
  return inner === undefined ? [] : inner.replace(/\\(["\\$`])/g, '$1').match(/"[^"]*"|\S+/g) ?? [];
}

function assertCIStoreStep(ci) {
  const {job, step} = storeTestStep({'ci.yml': ci}, 'ci.yml');
  assert.equal(step.if, undefined, storeText.skipped);
  assert.equal(step['continue-on-error'], undefined, storeText.ignored);
  const lines = commandLines(step.run);
  assert.deepEqual(lines.filter(line => line.includes('go build') && line.includes('storealloc')), [storeAllocatorBuild], storeText.allocatorBuild);
  const tests = lines.flatMap((line, index) => /^go test\b/.test(line) ? [index] : []);
  assert.equal(tests.length, 1, storeText.oneTest);
  const testIndex = tests[0];
  const allocatorCalls = command => lines.flatMap((line, index) => new RegExp(String.raw`storealloc"?\s+${command}\b`).test(line) ? [index] : []);
  const creates = allocatorCalls('create');
  const drops = allocatorCalls('drop');
  assert.equal(creates.length, 1, storeText.oneCreate);
  assert.equal(drops.length, 1, storeText.oneDrop);
  const create = lines[creates[0]];
  const words = shellWords(lines[testIndex]);
  const execIndex = words.indexOf('-exec');
  const runner = storeRunnerWords(execIndex < 0 ? undefined : words[execIndex + 1]);
  const option = name => runner.includes(name) ? runner[runner.indexOf(name) + 1] : undefined;
  const createCount = /\s-workers\s+(\S+)/.exec(create)?.[1];
  assert(![createCount, option('-workers')].some(count => count?.includes('$')), storeText.countFromEnvironment);

  // create: before the tests, in the step's new directory, for two workers.
  assert(creates[0] < testIndex, storeText.createBeforeTests);
  assert(/ \|\| exit \$\?$/.test(create), storeText.createFailure);
  assert.equal(createCount, '2', storeText.createCount);
  const directory = /\s-dir\s+("[^"]*"|[^\s;]+)/.exec(create)?.[1];
  assert.equal(directory, '"$allocation_dir"', storeText.createDirectory);
  const assignments = lines.flatMap((line, index) => /^allocation_dir=/.test(line) ? [index] : []);
  assert(assignments.length === 1 && lines[assignments[0]] === ciStoreDirectory && assignments[0] < creates[0], storeText.newDirectory);

  // The tests: the store packages, the flags, the profile, and the runner on
  // two workers with create's allocation; their status is kept for later.
  assert.equal(words.slice(0, 3).join(' '), 'go test ./internal/store/...', storeText.packages);
  const goWords = words.filter((_, index) => execIndex < 0 || index !== execIndex + 1);
  assert(!goWords.some(word => /^--?(?:test\.)?(?:run|skip|list)(?:=|$)/.test(word)), storeText.filters);
  for (const flag of ciStoreFlags) assert(goWords.includes(flag), storeText.flag(flag));
  assert(goWords.includes(ciStoreProfile), storeText.profile);
  assert(execIndex > 0, storeText.exec);
  assert.equal(runner[0], '"$RUNNER_TEMP/storetest"', storeText.runner);
  assert.equal(option('-converter'), '"$converter"', storeText.converter);
  assert(runner.includes('-workers'), storeText.workers);
  assert.equal(option('-workers'), '2', storeText.workerCount);
  assert(runner.includes('-allocation'), storeText.allocation);
  assert.equal(option('-allocation'), `"${directory.slice(1, -1)}/allocation"`, storeText.allocationFile);
  assert.equal(words[execIndex + 1], ciStoreRunner, storeText.runnerArguments);
  assert.deepEqual(words.slice(execIndex + 2), ['||', 'test_status=$?'], storeText.testStatus);

  // drop: after the tests whether they passed or failed; a failed drop prints
  // its line and fails the step; then failing tests end it with their status.
  const drop = drops[0];
  assert(drop > testIndex, storeText.dropAfterTests);
  assert.equal(/\s-dir\s+("[^"]*"|[^\s;]+)/.exec(lines[drop])?.[1], directory, storeText.dropDirectory);
  assert.equal(lines[drop], ciStoreDrop[0], storeText.dropIgnored);
  assert.equal(lines[drop + 1], ciStoreDrop[1], storeText.dropLine);
  assert.deepEqual(lines.slice(drop + 2, drop + 4), ciStoreDrop.slice(2), storeText.dropFails);
  const exits = lines.flatMap((line, index) => line === ciStoreStatusExit ? [index] : []);
  assert.equal(exits.length, 1, storeText.statusExit);
  assert(exits[0] > drop + 3, storeText.dropBeforeExit);

  // Only then the ledger check and the coverage summary.
  const ledgers = lines.flatMap((line, index) => line.includes('scripts/check-store-ledger.sh') ? [index] : []);
  assert.equal(ledgers.length, 1, storeText.ledger);
  assert(ledgers[0] > exits[0], storeText.ledgerAfter);
  assert.equal(lines.at(-1), storeCover, storeText.coverLast);
  assert.deepEqual(lines, ciStoreLines, storeText.lines);
  assert.deepEqual(step.env, {WITSELF_STORE_TEST_LEDGER: storeLedger, WITSELF_TEST_REQUIRE_DATABASE: '1', WITSELF_TEST_REQUIRE_NODE: '1'}, storeText.env);
  const shape = step => step.name ?? step.uses?.replace(/@.*/, '');
  assert.deepEqual(job.steps.map(shape), ['actions/checkout', 'actions/setup-go', 'actions/setup-node', 'test store',
    'test import peak memory (no race)', 'test archive reader peak memory (no race)', 'test import state memory (no race)',
    'Upload Go store coverage'], storeText.steps);
}

function assertReleaseStoreStep(sources) {
  const {step: ci} = storeTestStep(sources, 'ci.yml');
  const {step: release} = storeTestStep(sources, 'release.yml');
  const lines = ci.run.split('\n');
  const setup = ciStoreLines.slice(0, ciStoreLines.indexOf(ciStoreDirectory));
  // The citation sits in a standalone comment after the complete setup commands.
  const prefix = lines.slice(0, setup.length).map(line => line.replace(/^[ \t]+/, ''));
  if (JSON.stringify(prefix) === JSON.stringify(setup)) {
    lines[setup.length] = lines[setup.length].replace(/^# Two workers \(ruling [A-Z]\d+\): the allocator creates the second$/,
      '# Two workers: the allocator creates the second');
  }
  assert(JSON.stringify(release) === JSON.stringify({...ci, run: lines.join('\n')}), storeText.releaseParity);
}

function assertStoreSteps(sources) {
  assertCIStoreStep(sources['ci.yml']);
  assertReleaseStoreStep(sources);
  // scripts/test-ci-store-step.sh runs the step's own text with stand-ins.
  const selfTests = Object.entries(sources['ci.yml'].jobs).flatMap(([job, {steps = []}]) =>
    steps.filter(step => step.run === storeStepSelfTest).map(step => ({job, step})));
  assert.deepEqual(selfTests.map(({job}) => job), ['helm-full'], storeText.selfTest);
  assert(selfTests[0].step.if === undefined && selfTests[0].step['continue-on-error'] === undefined, storeText.selfTestRuns);
}

test('CI and release store tests require accounting and keep store out of the non-store tests', () => {
  for (const file of ['ci.yml', 'release.yml']) {
    const {job, step} = storeTestStep(workflows, file);
    const label = `${file} go-store`;
    const run = step.run ?? '';
    assert.ok(run.includes(storeRunnerBuild), `${label} must build the store runner`);
    assert.ok(run.includes('converter="$(go tool -n test2json 2>/dev/null)"'),
      `${label} must resolve test2json before running the store tests`);
    const lines = run.replace(/\\\r?\n[ \t]*/g, '').split(/\r?\n/);
    assert.ok(lines[0] === 'rm -f -- "$WITSELF_STORE_TEST_LEDGER"',
      `${label} must remove an earlier ledger before anything else`);
    const testIndex = lines.findIndex(line => line.startsWith('go test ./internal/store/... '));
    const command = lines[testIndex] ?? '';
    assert.ok(command.includes(' -exec '), `${label} must use -exec for the store tests`);
    assert.ok(command.includes(' -converter '), `${label} must pass -converter to the store runner`);
    assert.ok(step.env?.WITSELF_STORE_TEST_LEDGER === storeLedger, `${label} must set the store ledger variable`);
    assert.ok(lines.slice(testIndex + 1).includes(storeLedgerCheck), `${label} must check the store ledger after the tests`);

    const upload = job.steps.find(step => step.name === 'Upload Go store coverage');
    const paths = upload?.with?.path?.trim().split(/\r?\n/) ?? [];
    assert.ok(paths.includes(storeLedger) && paths.includes(storeCoverage), `${label} must upload the coverage and ledger`);
    // Both workflows select the non-store packages through
    // scripts/ci-go-rest-packages.sh, whose rule is checked below.
    const rest = workflows[file].jobs['go-rest']?.steps.find(step => step.name === 'test non-store');
    assert.ok(rest?.run.includes(goRestSelection('rest')), `${file} go-rest must exclude the store package`);
  }
  assertStoreSteps(workflows);
  const helper = readFileSync(join(root, 'scripts/ci-go-rest-packages.sh'), 'utf8').replace(/\r\n/g, '\n');
  assert.equal(helper.match(/^readonly store_rule='([^']*)'$/m)?.[1], '/internal/store(/|$)',
    'the package helper drops exactly the packages go-store tests, ./internal/store/...');
  assert.equal(helper.match(/^readonly split_package='([^']*)'$/m)?.[1], 'github.com/witwave-ai/witself/internal/localcell',
    'the package helper splits out exactly the package internal/localcell');
  const parts = readFileSync(join(root, 'scripts/ci-localcell-tests.sh'), 'utf8').replace(/\r\n/g, '\n');
  assert.equal(parts.match(/^readonly package='([^']*)'$/m)?.[1], 'github.com/witwave-ai/witself/internal/localcell',
    'the test helper lists the tests of exactly the package internal/localcell');
  // So the listing names the tests of the binary the step then runs.
  const buildFlags = goRestFlags.filter(flag => /^-(?:race|covermode)\b/.test(flag)).join(' ');
  assert.equal(parts.split(`$(go test ${buildFlags} -list . "$package")`).length, 2, 'the test helper lists once, with the build flags of the test step');
});

test('database-backed workflow env maps require package databases', () => {
  for (const file of databaseWorkflows) {
    for (const [id, job] of Object.entries(workflows[file].jobs)) {
      const maps = [
        ['job', job.env],
        ...(job.steps ?? []).map((step, index) => [`step ${index + 1} (${step.name ?? step.id ?? step.uses})`, step.env]),
      ];
      for (const [scope, env] of maps) {
        if (!Object.hasOwn(env ?? {}, 'WITSELF_TEST_DATABASE_URL')) continue;
        assert.equal(env.WITSELF_TEST_REQUIRE_PACKAGE_DATABASE, '1',
          `${file} ${id} ${scope}: WITSELF_TEST_DATABASE_URL requires WITSELF_TEST_REQUIRE_PACKAGE_DATABASE="1" in the same env map`);
      }
    }
  }
});

const wrapperDependencies = {
  go: ['go-rest', 'go-rest-localcell', 'go-store', 'go-capture-principals', 'go-standalone-restart', 'go-capture-mixed', 'go-infra', 'localcell-windows', 'localcell-windows-native', 'client-windows', 'localcell-unix', 'macos-arm64-native', 'postgres-backup-image', 'postgres-image-mirror', 'provider-contract-evidence', 'static-analysis'],
  'release-config': ['release-config-full'],
  'homebrew-formula': ['homebrew-formula-full'],
  helm: ['helm-full'],
  'avatar-renderer-portability': ['avatar-renderer-portability-full'],
};
const fullJobs = [...new Set(Object.values(wrapperDependencies).flat()), 'provider-integration-contract'];
const checkNames = ['ubuntu-latest', 'ubuntu-24.04-arm'];
const testCommand = 'node --test scripts/ci-product-scope.test.mjs scripts/ci-product-gate.test.mjs scripts/ci-product-workflow.test.mjs scripts/check-docs.test.mjs scripts/run-docs-check.test.mjs';
const expression = value => String(value ?? '').replace(/^\s*\$\{\{\s*|\s*\}\}\s*$/g, '').trim();
const list = value => Array.isArray(value) ? value : [value];
const sorted = value => [...value].sort();

function needs(job, expected, label) {
  assert.deepEqual(sorted(list(job.needs)), sorted(expected), `${label}: exact dependency fence`);
}

function action(job, prefix, label) {
  const found = job.steps.filter(step => step.uses?.startsWith(prefix));
  assert.equal(found.length, 1, `${label}: exactly one ${prefix}`);
  assert.match(found[0].uses, /@[a-f0-9]{40}$/, `${label}: immutable action`);
  return found[0];
}

function assertClassifier(job, outputs, label) {
  const checkout = action(job, 'actions/checkout@', label);
  assert.equal(checkout.with['fetch-depth'], 0, `${label}: full comparison history`);
  assert.equal(checkout.with['persist-credentials'], false, `${label}: checkout has no persisted credential`);
  assert.equal(action(job, 'actions/setup-node@', label).with['node-version'], 22);
  for (const name of outputs) {
    assert.equal(job.outputs[name], `\${{ steps.scope.outputs.${name} }}`, `${label}: scope output ${name}`);
  }
  const scope = job.steps.filter(step => step.id === 'scope');
  assert.equal(scope.length, 1, `${label}: one classifier`);
  assert.equal(scope[0].run, 'node scripts/ci-product-scope.mjs');
  assert.equal(scope[0].if, undefined, `${label}: classifier cannot be skipped`);
  assert.equal(scope[0]['continue-on-error'], undefined, `${label}: classifier cannot ignore failure`);
  assert.equal(job['continue-on-error'], undefined);
  assert.equal(job.if, undefined, `${label}: classifier always runs for workflow events`);
  const check = job.steps.find(step => step.run === testCommand);
  assert(check, `${label}: classifier, gate, and wiring regressions run together`);
  assert.equal(check.if, undefined);
  assert.equal(check['continue-on-error'], undefined);
  assert(job.steps.indexOf(check) < job.steps.indexOf(scope[0]), `${label}: test before classification`);
}

const mergeRefRun = [
  'merge_sha=$(gh api "repos/${{ github.repository }}/pulls/${{ github.event.pull_request.number }}" --jq \'.merge_commit_sha // empty\' 2>/dev/null) || merge_sha=\'\'',
  'if [[ ! "$merge_sha" =~ ^[0-9a-f]{40}$ ]]; then merge_sha=\'\'; fi',
  'printf \'merge_sha=%s\\n\' "$merge_sha" >> "$GITHUB_OUTPUT"',
  '',
].join('\n');

function assertMergeRefLookup(ci) {
  const job = ci.jobs.changes;
  assert.deepEqual(job.permissions, {contents: 'read', 'pull-requests': 'read'}, 'ci changes: exact read-only permissions');
  for (const [name, other] of Object.entries(ci.jobs)) {
    if (name === 'changes') continue;
    assert.notEqual(typeof other.permissions, 'string', `${name}: no broad permission grant`);
    assert(!Object.hasOwn(other.permissions ?? {}, 'pull-requests'), `${name}: no pull-request permission declaration`);
  }
  const lookups = job.steps.filter(step => step.id === 'merge-ref');
  assert.equal(lookups.length, 1, 'ci changes: exactly one merge-ref step');
  const lookup = lookups[0];
  assert.equal(lookup.if, "github.event_name == 'pull_request'", 'ci changes: merge lookup only for pull requests');
  assert.equal(lookup.shell, 'bash');
  assert.deepEqual(lookup.env, {GH_TOKEN: '${{ github.token }}'}, 'ci changes: merge lookup uses the job token');
  assert.equal(lookup.run.replace(/\r\n/g, '\n'), mergeRefRun, 'ci changes: exact API lookup, failure fallback, SHA validation, and merge_sha output');
  assert.equal(lookup['continue-on-error'], undefined);
  assert(job.steps.indexOf(lookup) > job.steps.indexOf(action(job, 'actions/checkout@', 'ci changes')), 'ci changes: lookup after checkout');
  assert(job.steps.indexOf(lookup) > job.steps.indexOf(action(job, 'actions/setup-node@', 'ci changes')), 'ci changes: lookup after Node setup');
  assert(job.steps.indexOf(lookup) < job.steps.findIndex(step => step.run === testCommand), 'ci changes: lookup before classification tests');
  assert.deepEqual(job.steps.find(step => step.id === 'scope').env,
    {WITSELF_CI_PR_MERGE_SHA: '${{ steps.merge-ref.outputs.merge_sha }}'}, 'ci changes: classifier receives only the declared merge output');
}

function assertWebsiteCall(job, label) {
  needs(job, ['changes'], label);
  assert.equal(expression(job.if), "needs.changes.outputs.website == 'true'", `${label}: positive website classification`);
  assert.equal(job.uses, './.github/workflows/product-site-checks.yml');
  assert.equal(job.secrets, undefined, `${label}: no inherited deployment secrets`);
  assert.equal(job['continue-on-error'], undefined);
}

function assertDocsJob(job) {
  const label = 'documentation validation';
  assert(job, 'Missing documentation validation job');
  needs(job, ['changes'], label);
  assert.equal(expression(job.if), "needs.changes.outputs.docs == 'true'", 'Positive documentation classification only');
  assert.equal(job['runs-on'], 'ubuntu-24.04');
  assert.equal(job['continue-on-error'], undefined);
  assert.equal(job.services, undefined, 'Documentation validation needs no database or container service');
  assert.equal(job.env, undefined, 'Documentation validation needs no database or deployment configuration');
  assert.equal(job.environment, undefined, 'Documentation validation cannot enter a deployment environment');
  assert(!JSON.stringify(job).includes('secrets.'), 'Documentation validation receives no deployment secrets');
  const checkout = action(job, 'actions/checkout@', label);
  assert.equal(checkout.with['fetch-depth'], 0, 'Local and CI docs runner needs complete comparison history');
  assert.equal(checkout.with['persist-credentials'], false);
  assert.equal(action(job, 'actions/setup-node@', label).with['node-version'], 22);
  const go = action(job, 'actions/setup-go@', label);
  assert.equal(expression(go.if), "needs.changes.outputs.docs_index == 'true'", 'Only the runbook index guard needs Go');
  assert.equal(go.with['go-version-file'], 'go.mod');
  assert.equal(go.with['cache-dependency-path'], 'go.sum');
  const checks = job.steps.filter(step => step.run !== undefined);
  assert.deepEqual(checks.map(step => step.run), ['make check-docs'], 'Local and CI documentation checks share one bounded command');
  assert.equal(checks[0].if, undefined);
  assert.equal(checks[0]['continue-on-error'], undefined);
}

// The WitSelf app's checks run for every change that reaches apps/apple, mixed or not.
// These runners have no Xcode, so the job may not claim the build: it runs the one
// command the local gate runs, without the setting that makes a missing Xcode fatal.
function assertAppleJob(job) {
  const label = 'WitSelf app validation';
  assert(job, 'Missing WitSelf app validation job');
  needs(job, ['changes'], label);
  assert.equal(expression(job.if), "needs.changes.outputs.apple == 'true'", 'Every change that reaches the app is validated');
  assert.equal(job['runs-on'], 'ubuntu-24.04');
  assert.equal(job['continue-on-error'], undefined);
  assert.equal(job.services, undefined, 'WitSelf app validation needs no database or container service');
  assert.equal(job.env, undefined, 'WitSelf app validation needs no job environment');
  assert.equal(job.environment, undefined, 'WitSelf app validation cannot enter a deployment environment');
  assert(!JSON.stringify(job).includes('secrets.'), 'WitSelf app validation receives no secrets');
  assert.equal(action(job, 'actions/checkout@', label).with['persist-credentials'], false);
  assert.equal(action(job, 'actions/setup-node@', label).with['node-version'], 22);
  const checks = job.steps.filter(step => step.run !== undefined);
  assert.deepEqual(checks.map(step => step.run), ['make check-apple'], 'Local and CI app checks share one command');
  assert.equal(checks[0].if, undefined);
  assert.equal(checks[0]['continue-on-error'], undefined);
  assert.equal(checks[0].env, undefined, 'CI cannot require or claim an Xcode it does not have');
}

const checkpointStage = 'Test Local Checkpoint command and require complete results';
const checkpointTest = "go test -json ./cmd/witself -run '^TestLocalCheckpoint' -count=1 -timeout=10m";
const checkpointPlatforms = {
  'linux-x64': ['linux', 'amd64'], 'linux-arm64': ['linux', 'arm64'],
  'macos-intel': ['darwin', 'amd64'], 'macos-arm64': ['darwin', 'arm64'],
};

// The combined macOS job runs its own copy of the command step, so the arm64
// macOS row is checked against that copy.
function checkpointRows(ci) {
  const unix = ['localcell-unix', 'macos-arm64-native'].flatMap(job => ci.jobs[job].strategy.matrix.include.map(({platform}) => {
    assert.ok(Object.hasOwn(checkpointPlatforms, platform), `Unknown checkpoint CI platform ${platform}`);
    return [job, ...checkpointPlatforms[platform]];
  }));
  return [['localcell-windows', 'windows', 'amd64'], ...unix];
}

function checkpointRequired(ci, job) {
  const step = ci.jobs[job].steps.find(step => step.name === checkpointStage);
  const match = / --require (\S+)(?=\s|$)/u.exec(step?.run);
  assert.ok(match, `${job} is missing the checkpoint --require argument`);
  return match[1].split(',');
}

function checkpointCheck(job) {
  const required = checkpointRequired(workflows['ci.yml'], job).join(',');
  return `node scripts/ci-go-test-json-check.mjs --package github.com/witwave-ai/witself/cmd/witself --require ${required}`;
}

// The changes jobs that run this file set up Node and no Go, so which test
// files a CI row builds is decided from the sources alone, the way go/build
// decides it: the file name's system and architecture suffix and the one
// //go:build line before the package clause. Go's own lists (internal/syslist,
// Go 1.27) name the systems, the Unix systems and the architectures; a suffix
// or a term naming one of them constrains a file even where no CI row uses it.
const goSystems = new Set(['aix', 'android', 'darwin', 'dragonfly', 'freebsd', 'hurd', 'illumos', 'ios', 'js', 'linux', 'nacl', 'netbsd', 'openbsd', 'plan9', 'solaris', 'wasip1', 'windows', 'zos']);
const goUnixSystems = new Set(['aix', 'android', 'darwin', 'dragonfly', 'freebsd', 'hurd', 'illumos', 'ios', 'linux', 'netbsd', 'openbsd', 'solaris']);
const goArchitectures = new Set(['386', 'amd64', 'amd64p32', 'arm', 'armbe', 'arm64', 'arm64be', 'loong64', 'mips', 'mipsle', 'mips64', 'mips64le', 'mips64p32', 'mips64p32le', 'ppc', 'ppc64', 'ppc64le', 'riscv', 'riscv64', 's390', 's390x', 'sparc', 'sparc64', 'wasm']);

// Go ignores the name from its first dot on and up to its first underscore;
// then a final _GOOS_GOARCH, _GOOS or _GOARCH (before _test) must match the
// row, and any other final element (_other, _unix) means nothing.
function checkpointSuffixBuilds(file, goos, goarch) {
  const parts = file.split('.')[0].split('_').slice(1);
  if (parts.at(-1) === 'test') parts.pop();
  const [system, architecture] = parts.length >= 2 ? parts.slice(-2) : [];
  if (goSystems.has(system) && goArchitectures.has(architecture)) return system === goos && architecture === goarch;
  const last = parts.at(-1);
  if (goSystems.has(last)) return last === goos;
  return !goArchitectures.has(last) || last === goarch;
}

// A //go:build line counts only among the blank lines and comments before the
// package clause. A second one is an error to Go, and a // +build line without
// one is refused here rather than read.
function checkpointBuildLine(file, source) {
  let line;
  let plusBuild = false;
  let comment = false;
  lines: for (let text of source.split('\n')) {
    text = text.trim();
    if (!comment && /^\/\/go:build(?:\s|$)/u.test(text)) {
      assert.ok(line === undefined, `${file} has more than one //go:build line`);
      line = text.slice('//go:build'.length).trim();
    }
    if (!comment && /^\/\/\s*\+build(?:\s|$)/u.test(text)) plusBuild = true;
    while (text) {
      if (comment) {
        const end = text.indexOf('*/');
        if (end < 0) continue lines;
        comment = false;
        text = text.slice(end + 2).trim();
      } else if (text.startsWith('//')) {
        continue lines;
      } else if (text.startsWith('/*')) {
        comment = true;
        text = text.slice(2).trim();
      } else {
        break lines;
      }
    }
  }
  assert.ok(line !== undefined || !plusBuild, `${file} has a // +build line, which the checkpoint inventory does not read`);
  return line;
}

// go/build/constraint's grammar: || binds loosest, then &&, then !; parentheses
// group; a double negation is an error; a term is letters, digits, _ and dots.
// The terms read here are a system, an architecture, unix and cgo, which is
// true on every row because every runner builds natively with cgo on. Any
// other term is refused wherever it stands rather than guessed.
function checkpointBuildExpression(file, text) {
  const invalid = () => assert.fail(`${file} has a //go:build line the checkpoint inventory cannot parse`);
  const lexer = /[ \t]*(?:(&&|\|\||[()!])|([\p{L}\p{Nd}_.]+)|([^]))/uy;
  const tokens = [];
  for (let match; (match = lexer.exec(text));) {
    if (match[3] !== undefined) invalid();
    tokens.push(match[1] ?? {term: match[2]});
  }
  const terms = [];
  let at = 0;
  function or() {
    let either = and();
    while (tokens[at] === '||') {
      at++;
      const [left, right] = [either, and()];
      either = row => left(row) || right(row);
    }
    return either;
  }
  function and() {
    let both = not();
    while (tokens[at] === '&&') {
      at++;
      const [left, right] = [both, not()];
      both = row => left(row) && right(row);
    }
    return both;
  }
  function not() {
    if (tokens[at] !== '!') return atom();
    at++;
    if (tokens[at] === '!') invalid();
    const negated = atom();
    return row => !negated(row);
  }
  function atom() {
    const token = tokens[at++];
    if (token === '(') {
      const inner = or();
      if (tokens[at++] !== ')') invalid();
      return inner;
    }
    if (token?.term === undefined) invalid();
    terms.push(token.term);
    return ({goos, goarch}) => checkpointTerm(token.term, goos, goarch);
  }
  const expression = or();
  if (at !== tokens.length) invalid();
  for (const term of terms) {
    if (!goSystems.has(term) && !goArchitectures.has(term) && term !== 'unix' && term !== 'cgo') {
      assert.fail(`${file} uses build term ${term}, which the checkpoint inventory does not evaluate`);
    }
  }
  return expression;
}

function checkpointTerm(term, goos, goarch) {
  if (term === 'unix') return goUnixSystems.has(goos);
  if (term === 'cgo') return true;
  return term === goos || term === goarch;
}

function checkpointBuilds(file, source, goos, goarch) {
  const line = checkpointBuildLine(file, source);
  const expression = line === undefined ? () => true : checkpointBuildExpression(file, line);
  return checkpointSuffixBuilds(file, goos, goarch) && expression({goos, goarch});
}

// Group balanced Go blocks without interpreting braces or declarations inside
// strings, runes or comments. The command tests register first-level proofs
// with literal names, string ranges and tables whose first field is the name.
function checkpointDeclarations(source) {
  const words = source.match(/\/\/[^\n]*|\/\*[\s\S]*?\*\/|`[^`]*`|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[\p{L}_][\p{L}\p{Nd}_]*|\p{Nd}+|:=|[^\s]/gu)
    .filter(word => !word.startsWith('//') && !word.startsWith('/*'));
  const ends = new Map();
  const stack = [];
  for (const [i, word] of words.entries()) {
    if (word === '{' || word === '(' || word === '[') stack.push(i);
    if (word === '}' || word === ')' || word === ']') ends.set(stack.pop(), i);
  }

  const reexecuted = new Set();
  for (let i = 0; i < words.length; i++) {
    if (words[i] !== 'exec' || words[i + 1] !== '.' || words[i + 3] !== '(') continue;
    const method = words[i + 2];
    if (method !== 'Command' && method !== 'CommandContext') continue;
    let arg = i + 4;
    if (method === 'CommandContext') {
      while (arg < ends.get(i + 3) && words[arg] !== ',') arg = (ends.get(arg) ?? arg) + 1;
      arg++;
    }
    if (words.slice(arg, arg + 7).join(' ') !== 'os . Args [ 0 ] ,') continue;
    const selector = /^"-test\.run=\^(TestLocalCheckpoint[\p{L}\p{Nd}_]*)\$"$/u.exec(words[arg + 7]);
    if (selector) reexecuted.add(selector[1]);
  }
  const names = [];
  const helperCandidates = new Set();
  function groups(testName, receiver, start, end, bindings) {
    for (let i = start; i < end; i++) {
      if (words.slice(i, i + 3).join(' ') === 'for _ ,' && words.slice(i + 4, i + 8).join(' ') === ':= range [ ]') {
        const variable = words[i + 3];
        const type = words[i + 8];
        const values = type === 'struct' ? ends.get(i + 9) + 1 : i + 9;
        const rangeEnd = ends.get(values);
        if ((type === 'string' || type === 'struct') && words[values] === '{' && words[rangeEnd + 1] === '{') {
          const choices = [];
          for (let j = values + 1; j < rangeEnd; j++) {
            if (type === 'struct' && words[j] === '{') {
              choices.push(words[j + 1]);
              j = ends.get(j);
            } else if (type === 'string' && words[j] !== ',') {
              choices.push(words[j]);
            }
          }
          const field = type === 'struct' ? '.' + words[i + 10] : '';
          groups(testName, receiver, rangeEnd + 2, ends.get(rangeEnd + 1), {...bindings, [variable + field]: choices});
          i = ends.get(rangeEnd + 1);
          continue;
        }
      }
      if (words[i - 1] !== receiver || words.slice(i, i + 3).join(' ') !== '. Run (') continue;
      const comma = words.indexOf(',', i + 3);
      let labels = [''];
      for (const piece of words.slice(i + 3, comma).join('').split('+')) {
        const choices = bindings[piece] ?? [piece];
        assert.ok(choices.length && choices.every(value => /^"[\p{L}\p{Nd}_/-]+"$/u.test(value)), `Unsupported checkpoint subtest name in ${testName}`);
        labels = labels.flatMap(prefix => choices.map(value => prefix + value.slice(1, -1)));
      }
      names.push(...labels.map(label => `${testName}/${label}`));
      i = ends.get(i + 2); // Skip this t.Run call, including any grandchildren.
    }
  }

  for (let i = 0; i < words.length; i++) {
    const name = words[i + 1];
    if (words[i] !== 'func' || !/^TestLocalCheckpoint[\p{L}\p{Nd}_]*$/u.test(name) || words[i + 2] !== '(') continue;
    const body = words.indexOf('{', i + 3);
    // A helper process is excluded only when all three hold: its name ends in
    // HelperProcess, it takes an unused _ *testing.T (so it can register no
    // group of its own) and another test re-executes it by name.
    if (name.endsWith('HelperProcess') && words.slice(i + 3, body).join(' ') === '_ * testing . T )') helperCandidates.add(name);
    names.push(name);
    groups(name, words[i + 3], body + 1, ends.get(body), {});
    i = ends.get(body);
  }
  return {names, helperCandidates, reexecuted};
}

function checkpointNames(declarations) {
  const reexecuted = new Set(declarations.flatMap(file => [...file.reexecuted]));
  return declarations.flatMap(file => file.names.filter(name => !(file.helperCandidates.has(name) && reexecuted.has(name))));
}

function checkpointSource(file, source) {
  return {file, source, ...checkpointDeclarations(source)};
}

// The test files Go reads in a directory end in _test.go and begin with
// neither _ nor a dot. Only a file that spells TestLocalCheckpoint can declare
// or re-execute a checkpoint test, so no other file's build line is read.
function checkpointSources(directory) {
  return readdirSync(directory, {withFileTypes: true})
    .filter(entry => !entry.isDirectory() && /^[^_.].*_test\.go$/u.test(entry.name))
    .map(entry => entry.name).sort()
    .map(file => [file, readFileSync(join(directory, file), 'utf8')])
    .filter(([, source]) => source.includes('TestLocalCheckpoint'))
    .map(([file, source]) => checkpointSource(file, source));
}

function checkpointInventory(files, goos, goarch) {
  return checkpointNames(files.filter(({file, source}) => checkpointBuilds(file, source, goos, goarch)));
}

// The result checker refuses a required name outside its testNamePattern or
// one that carries 64 hex characters (scripts/ci-go-test-json-check.mjs). This
// is the same rule; a test below holds the two equal.
const checkerNamePattern = /^(?:Test|Example|Fuzz)[A-Za-z0-9_]*(?:\/[A-Za-z0-9_.,:=+\-[\]#]*)*$/;
const checkerAccepts = name => checkerNamePattern.test(name) && !/[a-f0-9]{64}/i.test(name);
const checkpointShown = name => name.replace(/[a-f0-9]{64}/gi, '[hex]');

function assertCheckpointNames(row, required, available) {
  for (const name of new Set([...available, ...required])) {
    assert.ok(checkerAccepts(name), `${row} checkpoint test name the result checker refuses: ${checkpointShown(name)}`);
  }
  const listed = new Set(required);
  for (const name of available) assert.ok(listed.has(name), `${row} missing checkpoint requirement ${name}`);
  for (const name of listed) assert.ok(available.includes(name), `${row} stale checkpoint requirement ${name}`);
  assert.equal(listed.size, required.length, `${row} duplicate checkpoint requirement`);
}

// The real check and its row fixtures run through this one loop.
function assertCheckpointRows(ci, files) {
  for (const [job, goos, goarch] of checkpointRows(ci)) {
    assertCheckpointNames(`${job} ${goos}/${goarch}`, checkpointRequired(ci, job), checkpointInventory(files, goos, goarch));
  }
}

test('checkpoint command requirements match the Go sources on every CI system', () => {
  assertCheckpointRows(workflows['ci.yml'], checkpointSources(join(root, 'cmd/witself')));
});

test('checkpoint inventory selects test files by name suffix and build line as Go does', () => {
  const rows = checkpointRows(workflows['ci.yml']).map(([, goos, goarch]) => `${goos}/${goarch}`);
  const [W, LA, LR, DR, DA] = ['windows/amd64', 'linux/amd64', 'linux/arm64', 'darwin/arm64', 'darwin/amd64'];
  const all = [W, LA, LR, DR, DA];
  const unix = [LA, LR, DR, DA];
  assert.deepEqual([...rows].sort(), [...all].sort());
  const built = (file, source) => rows.filter(row => checkpointBuilds(file, source, ...row.split('/'))).sort();
  const header = line => `${line}\n\npackage command\n`;
  const plain = 'package command\n';
  for (const [file, source, expected] of [
    ['plain_test.go', plain, all],
    ['adapter_windows_test.go', plain, [W]],
    ['adapter_linux_test.go', plain, [LA, LR]],
    ['adapter_darwin_test.go', plain, [DR, DA]],
    ['adapter_amd64_test.go', plain, [W, LA, DA]],
    ['adapter_arm64_test.go', plain, [LR, DR]],
    ['adapter_darwin_arm64_test.go', plain, [DR]],
    ['adapter_windows_amd64_test.go', plain, [W]],
    ['adapter_amd64_linux_test.go', plain, [LA, LR]],
    ['adapter_freebsd_test.go', plain, []],
    ['adapter_other_test.go', plain, all],
    ['adapter_unix_test.go', plain, all],
    ['windows_test.go', plain, all],
    ['adapter.v2_windows_test.go', plain, all],
    ['plain_test.go', header('//go:build windows'), [W]],
    ['plain_test.go', header('//go:build !windows'), unix],
    ['plain_test.go', header('//go:build linux && !arm64'), [LA]],
    ['plain_test.go', header('//go:build unix'), unix],
    ['plain_test.go', header('//go:build !unix'), [W]],
    ['plain_test.go', header('//go:build cgo'), all],
    ['plain_test.go', header('//go:build !cgo'), []],
    ['plain_test.go', header('//go:build (darwin || windows) && amd64'), [W, DA]],
    ['plain_test.go', header('//go:build linux || darwin && arm64'), [LA, LR, DR]],
    ['plain_test.go', header('//go:build !(linux || windows) && cgo'), [DR, DA]],
    ['plain_test.go', header('//go:build\tfreebsd || arm64'), [LR, DR]],
    ['adapter_linux_test.go', header('//go:build arm64'), [LR]],
    ['plain_test.go', header('//go:buildwindows'), all],
    ['plain_test.go', '// Header.\n\n/* A block\n   comment. */\n//go:build darwin\n\npackage command\n', [DR, DA]],
    ['plain_test.go', '/* A comment. */ package command\n\n//go:build windows\n', all],
    ['plain_test.go', 'package command\n\n//go:build windows\n', all],
    ['plain_test.go', '//go:build windows\r\n\r\npackage command\r\n', [W]],
  ]) assert.deepEqual(built(file, source), [...expected].sort(), `${file} ${JSON.stringify(source)}`);

  const unparsed = 'plain_test.go has a //go:build line the checkpoint inventory cannot parse';
  for (const [source, message] of [
    [header('//go:build ignore'), 'plain_test.go uses build term ignore, which the checkpoint inventory does not evaluate'],
    [header('//go:build linux || go1.21'), 'plain_test.go uses build term go1.21, which the checkpoint inventory does not evaluate'],
    [header('//go:build !gc && windows'), 'plain_test.go uses build term gc, which the checkpoint inventory does not evaluate'],
    [header('//go:build linux &&'), unparsed],
    [header('//go:build linux & darwin'), unparsed],
    [header('//go:build !!linux'), unparsed],
    [header('//go:build (linux'), unparsed],
    [header('//go:build linux)'), unparsed],
    [header('//go:build'), unparsed],
    [header('//go:build linux // a comment'), unparsed],
    ['//go:build linux\n//go:build darwin\n\npackage command\n', 'plain_test.go has more than one //go:build line'],
    [header('// +build linux'), 'plain_test.go has a // +build line, which the checkpoint inventory does not read'],
  ]) {
    for (const row of rows) {
      assert.throws(() => checkpointBuilds('plain_test.go', source, ...row.split('/')), {message}, `${JSON.stringify(source)} on ${row}`);
    }
  }
});

test('checkpoint inventory honors build expressions and filename suffixes in new test files', () => {
  const files = [
    checkpointSource('new_case_test.go', '//go:build linux && !arm64\n\npackage command\nimport "testing"\nfunc TestLocalCheckpointNew(t *testing.T) {}\n'),
    checkpointSource('new_windows_test.go', 'package command\nimport "testing"\nfunc TestLocalCheckpointWindows(t *testing.T) {}\n'),
    checkpointSource('common_test.go', 'package command\n'),
  ];
  for (const [goos, goarch, names] of [
    ['linux', 'amd64', ['TestLocalCheckpointNew']], ['linux', 'arm64', []], ['windows', 'amd64', ['TestLocalCheckpointWindows']],
  ]) {
    assertCheckpointNames(`fixture ${goos}/${goarch}`, names, checkpointInventory(files, goos, goarch));
  }
});

test('checkpoint requirements are compared on every CI row, not only the first or the Windows row', () => {
  const files = checkpointSources(join(root, 'cmd/witself'));
  const plus = (build, name) => [...files, checkpointSource('row_fixture_test.go', `//go:build ${build}\n\npackage command\nimport "testing"\nfunc ${name}(t *testing.T) {}\n`)];
  assert.throws(() => assertCheckpointRows(workflows['ci.yml'], plus('!windows', 'TestLocalCheckpointUnixRows')),
    {message: 'localcell-unix linux/amd64 missing checkpoint requirement TestLocalCheckpointUnixRows'}, 'the non-Windows rows are not compared');
  assert.throws(() => assertCheckpointRows(workflows['ci.yml'], plus('darwin && amd64', 'TestLocalCheckpointIntelRow')),
    {message: 'localcell-unix darwin/amd64 missing checkpoint requirement TestLocalCheckpointIntelRow'}, 'the macOS Intel row is not compared');
  assert.throws(() => assertCheckpointRows(workflows['ci.yml'], plus('darwin && arm64', 'TestLocalCheckpointArmRow')),
    {message: 'macos-arm64-native darwin/arm64 missing checkpoint requirement TestLocalCheckpointArmRow'}, 'the macOS arm64 row is not compared with the combined job');
});

test('checkpoint inventory excludes only explicitly re-executed helper processes', () => {
  const source = `package command
func TestLocalCheckpointChildHelperProcess(_ *testing.T) {}
func TestLocalCheckpointOtherHelperProcess(_ *testing.T) {}
const decoy = \`exec . Command ( os . Args [ 0 ] , "-test.run=^TestLocalCheckpointOtherHelperProcess$"\`
func TestLocalCheckpointRéparé(t *testing.T) {}`;
  const caller = `package command
func TestLocalCheckpointParent(t *testing.T) {
  fmt.Sprint(os.Args[0], "-test.run=^TestLocalCheckpointOtherHelperProcess$")
  exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLocalCheckpointChildHelperProcess$")
  t.Run("child", namedCallback)
  t.Run("sibling", func(t *testing.T) {})
}`;
  assert.deepEqual(checkpointNames([checkpointDeclarations(source), checkpointDeclarations(caller)]), [
    'TestLocalCheckpointOtherHelperProcess', 'TestLocalCheckpointRéparé', 'TestLocalCheckpointParent', 'TestLocalCheckpointParent/child', 'TestLocalCheckpointParent/sibling',
  ]);
});

test('checkpoint inventory excludes a helper process only when all three conditions hold', () => {
  const helpers = `package command
func TestLocalCheckpointChildHelperProcess(_ *testing.T) {}
func TestLocalCheckpointGroupsHelperProcess(t *testing.T) {
  t.Run("group", func(t *testing.T) {})
}
func TestLocalCheckpointChild(_ *testing.T) {}
func TestLocalCheckpointLoneHelperProcess(_ *testing.T) {}`;
  const caller = `package command
func TestLocalCheckpointParent(t *testing.T) {
  exec.Command(os.Args[0], "-test.run=^TestLocalCheckpointChildHelperProcess$")
  exec.Command(os.Args[0], "-test.run=^TestLocalCheckpointGroupsHelperProcess$")
  exec.Command(os.Args[0], "-test.run=^TestLocalCheckpointChild$")
}`;
  // Excluded: ChildHelperProcess meets all three. Required: a re-executed
  // HelperProcess whose handle is named, with the group it registers (a named
  // handle can carry proofs); a re-executed test whose name lacks the suffix;
  // and a HelperProcess with an unused handle that no test re-executes.
  assert.deepEqual(checkpointNames([checkpointDeclarations(helpers), checkpointDeclarations(caller)]), [
    'TestLocalCheckpointGroupsHelperProcess', 'TestLocalCheckpointGroupsHelperProcess/group', 'TestLocalCheckpointChild',
    'TestLocalCheckpointLoneHelperProcess', 'TestLocalCheckpointParent',
  ]);

  const files = checkpointSources(join(root, 'cmd/witself'));
  const helper = 'TestLocalCheckpointSignalHelperProcess';
  assert.ok(files.some(file => file.names.includes(helper) && file.helperCandidates.has(helper)), `${helper} is no longer declared with an unused handle`);
  assert.ok(files.some(file => file.reexecuted.has(helper)), `${helper} is no longer re-executed by name`);
  for (const [job, goos, goarch] of checkpointRows(workflows['ci.yml'])) {
    assert.ok(!checkpointInventory(files, goos, goarch).includes(helper), `${job} ${goos}/${goarch} requires the helper process ${helper}`);
  }
});

test('checkpoint names follow the result checker rule for required names', async () => {
  const checker = readFileSync(join(root, 'scripts/ci-go-test-json-check.mjs'), 'utf8').replace(/\r\n/g, '\n');
  assert.equal(/^const testNamePattern = (\/.+\/[a-z]*);$/m.exec(checker)?.[1], String(checkerNamePattern),
    'the checkpoint name rule differs from the result checker testNamePattern');
  assert.ok(checker.includes('!testNamePattern.test(name) || /[a-f0-9]{64}/i.test(name)'),
    'the result checker no longer refuses a name with 64 hex characters as the checkpoint name rule does');

  const packageName = 'github.com/witwave-ai/witself/cmd/witself';
  const event = (Action, Test) => JSON.stringify({Action, Package: packageName, ...(Test ? {Test} : {})});
  const hex = 'f'.repeat(64);
  const files = checkpointSources(join(root, 'cmd/witself'));
  const inventory = checkpointRows(workflows['ci.yml']).flatMap(([, goos, goarch]) => checkpointInventory(files, goos, goarch));
  for (const name of new Set([...inventory,
    'TestLocalCheckpointRéparé', 'TestLocalCheckpointArguments/réparé', 'TestLocalCheckpointΩ', 'TestLocalCheckpoint٣',
    'TestLocalCheckpoint Arguments', 'TestLocalCheckpointArguments/a b', 'TestLocalCheckpointArguments/a.b,c:d=e+f-g[h]#i_9',
    `TestLocalCheckpoint${hex}`, `TestLocalCheckpointArguments/x${hex.toUpperCase()}`, 'ExampleLocalCheckpoint', 'FuzzLocalCheckpoint',
    'LocalCheckpoint', 'TestLocalCheckpoint-dash', 'TestLocalCheckpointArguments/',
  ])) {
    const stream = [event('start'), event('run', name), event('pass', name), event('pass')].join('\n') + '\n';
    const {valid} = await checkGoTestJSON([stream], [name], {packageName});
    assert.equal(checkerAccepts(name), valid, `the checkpoint name rule and the result checker disagree on ${checkpointShown(name)}`);
  }

  const unicode = [
    checkpointSource('root_test.go', 'package command\nfunc TestLocalCheckpointRéparé(t *testing.T) {}\n'),
    checkpointSource('group_test.go', 'package command\nfunc TestLocalCheckpointNew(t *testing.T) {\n  t.Run("réparé", func(t *testing.T) {})\n}\n'),
  ];
  assert.throws(() => assertCheckpointNames('fixture linux/amd64', [], checkpointInventory(unicode.slice(0, 1), 'linux', 'amd64')),
    {message: 'fixture linux/amd64 checkpoint test name the result checker refuses: TestLocalCheckpointRéparé'});
  assert.throws(() => assertCheckpointNames('fixture linux/amd64', ['TestLocalCheckpointNew'], checkpointInventory(unicode.slice(1), 'linux', 'amd64')),
    {message: 'fixture linux/amd64 checkpoint test name the result checker refuses: TestLocalCheckpointNew/réparé'});
  assert.throws(() => assertCheckpointNames('unix', [`TestLocalCheckpoint${hex}`], []),
    {message: 'unix checkpoint test name the result checker refuses: TestLocalCheckpoint[hex]'});
});

test('checkpoint requirements reject missing and stale names on the affected row', () => {
  const name = 'TestLocalCheckpointNew';
  assert.throws(() => assertCheckpointNames('unix', [], [name]), {message: `unix missing checkpoint requirement ${name}`}, 'a missing name is accepted');
  assert.throws(() => assertCheckpointNames('unix', [name], []), {message: `unix stale checkpoint requirement ${name}`}, 'a stale name is accepted');
  assert.throws(() => assertCheckpointNames('unix', [name, name], [name]), {message: /^unix duplicate checkpoint requirement\n/}, 'a duplicate name is accepted');
});

function windowsJob(ci, label) {
  assert.equal(ci.env, undefined, `${label}: no inherited workflow environment`);
  const job = ci.jobs[label];
  assert(job, `Missing Windows job: ${label}`);
  needs(job, ['changes'], label);
  assert.equal(expression(job.if), "needs.changes.outputs.application == 'true'", `${label}: positive application classification only`);
  assert.equal(job['runs-on'], 'windows-latest', `${label}: must use windows-latest`);
  assert.deepEqual(job.permissions, {contents: 'read'});
  assert.equal(job['timeout-minutes'], 80);
  for (const key of ['continue-on-error', 'environment', 'env', 'services', 'secrets', 'strategy', 'defaults']) {
    assert.equal(job[key], undefined, `${label}: no ${key}`);
  }
  assert(!JSON.stringify(job).includes('secrets.'), `${label}: no secret access`);
  const checkout = action(job, 'actions/checkout@', label);
  assert.equal(checkout.uses, action(ci.jobs['go-rest'], 'actions/checkout@', 'go-rest').uses);
  assert.deepEqual(checkout.with, {'persist-credentials': false});
  const go = action(job, 'actions/setup-go@', label);
  assert.equal(go.uses, action(ci.jobs['go-rest'], 'actions/setup-go@', 'go-rest').uses);
  assert.deepEqual(go.with, {'go-version-file': 'go.mod', cache: true, 'cache-dependency-path': 'go.sum'});
  const node = action(job, 'actions/setup-node@', label);
  assert.equal(node.uses, action(ci.jobs.changes, 'actions/setup-node@', 'changes').uses);
  assert.deepEqual(node.with, {'node-version': 22});
  assert.deepEqual(job.steps.slice(0, 3), [checkout, go, node]);
  for (const step of job.steps) {
    for (const key of ['continue-on-error', 'working-directory', 'timeout-minutes']) {
      assert.equal(step[key], undefined, `${label}: ${step.name ?? step.uses} cannot override ${key}`);
    }
  }
  return job;
}

function assertWindowsSteps(job, label, expectedNames, expectedRuns) {
  const checks = job.steps.slice(3);
  assert.deepEqual(checks.map(step => step.name), expectedNames, `${label}: exact ordered steps`);
  assert.deepEqual(checks.map(step => step.run.trim()), expectedRuns,
    `${label}: execution is narrow, complete, and fails closed`);
  for (const step of checks) assert.equal(step.shell, 'pwsh');
  return checks;
}

function assertLocalcellWindowsUnitJob(ci) {
  const label = 'localcell-windows';
  const job = windowsJob(ci, label);
  const expectedNames = [
    'Build Local Cell packages', 'Vet Local Cell packages', 'Test Go JSON result checker',
    'Test Local Cell packages and require complete results', checkpointStage,
  ];
  const packages = './cmd/witself ./cmd/witself-server ./cmd/witself-worker ./internal/localcell/... ./internal/tools/localcellharness/... ./internal/runtimeconfig/...';
  const expectedRuns = [
    `go build ${packages}`,
    `go vet ${packages}`,
    'node --test scripts/ci-go-test-json-check.test.mjs',
    [
      '$goExit = 1',
      '& {',
      '  go test -json ./internal/localcell ./internal/runtimeconfig ./internal/tools/localcellharness -count=1 -timeout=60m',
      '  $script:goExit = $LASTEXITCODE',
      '} | node scripts/ci-go-test-json-check.mjs',
      '$parserExit = $LASTEXITCODE',
      'if ($goExit -ne 0 -or $parserExit -ne 0) { exit 1 }',
    ].join('\n'),
    ['$goExit = 1', '& {', `  ${checkpointTest}`, '  $script:goExit = $LASTEXITCODE', `} | ${checkpointCheck(label)}`, '$parserExit = $LASTEXITCODE', 'if ($goExit -ne 0 -or $parserExit -ne 0) { exit 1 }'].join('\n'),
  ];
  assertWindowsSteps(job, label, expectedNames, expectedRuns);
  for (const step of job.steps) {
    assert.equal(step.if, undefined, `${label}: required steps cannot skip`);
    assert.equal(step.env, undefined, `${label}: package steps run without PostgreSQL`);
  }
}

const windowsNativeModulesStage = 'Prepare Go modules for offline native builds';
const windowsProvisionStage = 'Provision pinned PostgreSQL sixteen';
const windowsLifecycleStage = 'Prove native PostgreSQL sixteen lifecycle';
const windowsServiceStage = 'Prove native service restart or record adapter capability';
const windowsCleanupStage = 'Clean PostgreSQL proof tree';

function assertLocalcellWindowsNativeJob(ci) {
  const label = 'localcell-windows-native';
  const job = windowsJob(ci, label);
  const expectedNames = [windowsNativeModulesStage, windowsProvisionStage, windowsLifecycleStage, windowsServiceStage, windowsCleanupStage];
  const expectedRuns = [
    'go list -mod=readonly -deps ./cmd/witself ./cmd/witself-server ./cmd/witself-worker ./internal/tools/localcellharness > $null',
    './scripts/ci-postgres16-windows.ps1',
    [
      "$proofJSON = Join-Path $env:RUNNER_TEMP 'lc-pg16\\proof.json'",
      "go test -json ./internal/localcell -run '^TestRealLifecycle$' -count=1 -timeout=25m > $proofJSON 2>&1",
      '$goExit = $LASTEXITCODE',
      'node scripts/ci-go-test-json-check.mjs --input $proofJSON --diagnose --require TestRealLifecycle,TestRealLifecycle/InstallStartRestartRemove,TestRealLifecycle/TwoCellsAreIndependent,TestRealLifecycle/InterruptedStartRepair,TestRealLifecycle/WaitsForReadiness,TestRealLifecycle/InstallerPrincipals,TestRealLifecycle/RetainedReinstall,TestRealLifecycle/Checkpoint,TestRealLifecycle/CheckpointCommand',
      '$parserExit = $LASTEXITCODE',
      'if ($goExit -ne 0 -or $parserExit -ne 0) { exit 1 }',
    ].join('\n'),
    [
      "$proofJSON = Join-Path $env:RUNNER_TEMP 'lc-pg16\\service-proof.json'",
      "go test -json ./internal/localcell -run '^TestNativeServiceLifecycle$' -count=1 -timeout=15m > $proofJSON 2>&1",
      '$goExit = $LASTEXITCODE',
      'node scripts/ci-go-test-json-check.mjs --input $proofJSON --diagnose --manager-required --require TestNativeServiceLifecycle,service_shutdown_channel',
      '$parserExit = $LASTEXITCODE',
      '# The checker prints successful capability outcomes only. Project the',
      '# fixed boot diagnostic fields so successful native rounds retain them.',
      'Get-Content -LiteralPath $proofJSON | ForEach-Object {',
      '  try { $event = $_ | ConvertFrom-Json -ErrorAction Stop } catch { return }',
      "  if ($event.Action -eq 'output' -and $event.Test -eq 'TestNativeServiceLifecycle' -and",
      "      $event.Output -cmatch '^\\s*service_native(?:_diagnostics)?_test\\.go:[0-9]+: (service_boot_identity ntstatus=0x[0-9a-f]{8} length=[0-9]{1,10} guid_nonzero=(?:true|false))\\r?\\n$') {",
      '    Write-Output $Matches[1]',
      '  }',
      '}',
      'if ($goExit -ne 0 -or $parserExit -ne 0) { exit 1 }',
    ].join('\n'),
    './scripts/ci-postgres16-windows.ps1 -Cleanup',
  ];
  const [, , proof, serviceProof, cleanup] = assertWindowsSteps(job, label, expectedNames, expectedRuns);
  assert.equal(proof.run, `${expectedRuns[2]}\n`, `${label}: lifecycle proof run text is byte-exact`);
  assert.equal(serviceProof.run, `${expectedRuns[3]}\n`, `${label}: service proof run text is byte-exact`);
  assert.deepEqual(proof.env, {
    WITSELF_LOCALCELL_PGBIN: '${{ runner.temp }}\\lc-pg16\\pgsql\\bin',
    TEMP: '${{ env.WITSELF_LC_PROOF_TEMP }}',
    TMP: '${{ env.WITSELF_LC_PROOF_TEMP }}',
  });
  assert.deepEqual(serviceProof.env, {...proof.env, WITSELF_LOCALCELL_SERVICE_ADAPTER: 'windows-logon-task'}, `${label}: Windows service proof explicitly selects the per-user manager`);
  assert.equal(serviceProof.run.trimEnd().split('\n').at(-1),
    'if ($goExit -ne 0 -or $parserExit -ne 0) { exit 1 }',
    `${label}: native and parser exits are evaluated after the diagnostic projection`);
  assert.equal(expression(cleanup.if), 'always()', `${label}: cleanup also runs after failure`);
  for (const step of job.steps) {
    if (step !== cleanup) assert.equal(step.if, undefined, `${label}: required steps cannot skip`);
    if (step !== proof && step !== serviceProof) assert.equal(step.env, undefined, `${label}: only the two native proofs receive PostgreSQL`);
  }
}

const clientPackages = ['agenttui', 'client', 'dashboard', 'legacyrunnercleanup', 'listenerdiagnostic', 'local', 'memorycurator',
  'memoryhydration', 'processtree', 'sealed', 'secretclient', 'transcriptcapture'].map(name => `./internal/${name}`);

function assertClientWindowsJob(ci) {
  const label = 'client-windows';
  const job = windowsJob(ci, label);
  const whole = (packages, limit, list, required) => [
    '$goExit = 1',
    '& {',
    `  go test -json ${packages.join(' ')} -count=1 -timeout=${limit}`,
    '  $script:goExit = $LASTEXITCODE',
    `} | node scripts/ci-go-test-json-check.mjs --whole ${list} --require ${required}`,
    '$parserExit = $LASTEXITCODE',
    'if ($goExit -ne 0 -or $parserExit -ne 0) { exit 1 }',
  ].join('\n');
  assertWindowsSteps(job, label, ['Vet client packages', 'Test client packages except the command', 'Test the witself command'], [
    `go vet ./cmd/witself ${clientPackages.join(' ')}`,
    whole(clientPackages, '20m', `'${clientPackages.join(',')}'`, 'TestPrivateStoreLeftoverFolders,TestPrivateStoreForeignCopy'),
    whole(['./cmd/witself'], '60m', './cmd/witself', 'TestVaultTerminalWindows'),
  ]);
  for (const step of job.steps) {
    assert.equal(step.if, undefined, `${label}: required steps cannot skip`);
    assert.equal(step.env, undefined, `${label}: steps get no environment of their own`);
  }
}

const unixRows = [
  {platform: 'linux-x64', runner: 'ubuntu-24.04'},
  {platform: 'linux-arm64', runner: 'ubuntu-24.04-arm'},
  {platform: 'macos-intel', runner: 'macos-15-intel'},
];
const providerRows = [
  {target: 'linux-x64', runner: 'ubuntu-24.04'},
  {target: 'linux-arm64', runner: 'ubuntu-24.04-arm'},
  {target: 'macos-intel', runner: 'macos-15-intel'},
  {target: 'windows-x64', runner: 'windows-latest'},
];
// The one row of the combined macOS job stands for a row of each source job.
const macosArm64Row = {platform: 'macos-arm64', target: 'macos-arm64', runner: 'macos-15'};
// Every platform that provisions PostgreSQL sixteen, in either job.
const unixPostgresPlatforms = [...unixRows, macosArm64Row].map(row => row.platform);
const lifecycleRequired = 'TestRealLifecycle,TestRealLifecycle/InstallStartRestartRemove,TestRealLifecycle/TwoCellsAreIndependent,TestRealLifecycle/InterruptedStartRepair,TestRealLifecycle/WaitsForReadiness,TestRealLifecycle/InstallerPrincipals,TestRealLifecycle/RetainedReinstall,TestRealLifecycle/Checkpoint,TestRealLifecycle/CheckpointCommand';
const restrictedProbeStage = 'Prove restricted update probe on PostgreSQL sixteen';
const restrictedProbePackage = 'github.com/witwave-ai/witself/cmd/witself-server';
const restrictedProbeParent = 'TestUpdateRestrictedProbePostgres';
const restrictedProbeRows = [restrictedProbeParent, ...[
  'happy', 'wrong_start', 'wrong_account', 'missing_sync', 'under_granted', 'expired', 'aggregate_resolution',
  'wrong_marker', 'sequence', 'type_resolution', 'transaction_open', 'transaction_failed', 'tcp_address',
  'backend_ended', 'channel_closed', 'hold_expired', 'postmaster_restarted',
].map(child => `${restrictedProbeParent}/${child}`)];
const restrictedProbeFile = 'lc-pg16/restricted-probe-proof.json';
const restrictedProbeRun = [
  `proof_json="$RUNNER_TEMP/${restrictedProbeFile}"`,
  'go_exit=0',
  "go test -json ./cmd/witself-server -run '^TestUpdateRestrictedProbePostgres$' -count=1 -timeout=15m > \"$proof_json\" 2>&1 || go_exit=$?",
  'parser_exit=0',
  `node scripts/ci-go-test-json-check.mjs --input "$proof_json" --package ${restrictedProbePackage} --require ${restrictedProbeRows.join(',')} || parser_exit=$?`,
  'if (( go_exit != 0 || parser_exit != 0 )); then exit 1; fi',
];

function restrictedProbeCheckerFields(step) {
  const checker = step.run.trim().split('\n')[4];
  return /^node scripts\/ci-go-test-json-check\.mjs --input "\$proof_json" --package (\S+) --require (\S+) \|\| parser_exit=\$\?$/u.exec(checker);
}

function assertLocalcellUnixJob(ci) {
  const label = 'localcell-unix';
  const job = ci.jobs[label];
  assert(job, 'Missing native Unix Local Cell job');
  assert.equal(ci.env, undefined, `${label}: no inherited workflow environment`);
  needs(job, ['changes'], label);
  assert.equal(expression(job.if), "needs.changes.outputs.application == 'true'");
  assert.equal(job['runs-on'], '${{ matrix.runner }}');
  assert.deepEqual(job.strategy, {'fail-fast': false, matrix: {include: unixRows}}, `${label}: exact native Unix matrix`);
  assert.deepEqual(job.permissions, {contents: 'read'});
  assert.equal(job['timeout-minutes'], 80);
  for (const key of ['continue-on-error', 'environment', 'env', 'services', 'secrets', 'defaults']) {
    assert.equal(job[key], undefined, `${label}: no ${key}`);
  }
  assert(!JSON.stringify(job).includes('secrets.'), `${label}: no secret access`);
  const windows = ci.jobs['localcell-windows'];
  const windowsNative = ci.jobs['localcell-windows-native'];
  assert.deepEqual(job.steps.slice(0, 3), windows.steps.slice(0, 3), `${label}: same pinned checkout and toolchain`);
  const checks = job.steps.slice(3);
  const packages = './cmd/witself ./cmd/witself-server ./cmd/witself-worker ./internal/localcell/... ./internal/tools/localcellharness/... ./internal/runtimeconfig/...';
  const windowsChecks = [
    ...windows.steps.slice(3),
    ...windowsNative.steps.slice(3).filter(step => step.name !== windowsNativeModulesStage),
  ];
  const orderedNames = windowsChecks.map(step => step.name);
  orderedNames.splice(7, 0, restrictedProbeStage);
  assert(checks.some(step => step.name === restrictedProbeStage), `${label}: restricted probe step is present`);
  assert.equal(checks.length, orderedNames.length, `${label}: restricted probe is the only Unix insertion`);
  const restrictedProbe = checks[7];
  assert.equal(restrictedProbe.name, restrictedProbeStage, `${label}: restricted probe follows lifecycle and precedes service`);
  assert.deepEqual(checks.map(step => step.name), orderedNames, `${label}: same ordered lifecycle and service proof stages`);
  assert.deepEqual(restrictedProbe.env, {TMPDIR: '${{ runner.temp }}/lc-pg16/testtmp'}, `${label}: restricted probe temporary directory`);
  assert.deepEqual(Object.keys(restrictedProbe).sort(), ['env', 'name', 'run', 'shell'], `${label}: restricted probe exact step fields`);
  const restrictedLines = restrictedProbe.run.trim().split('\n');
  assert.equal(restrictedLines[2], restrictedProbeRun[2], `${label}: restricted probe exact Go selection and capture`);
  const checkerFields = restrictedProbeCheckerFields(restrictedProbe);
  assert(checkerFields, `${label}: restricted probe exact checker invocation`);
  assert.equal(checkerFields[1], restrictedProbePackage, `${label}: restricted probe exact checker package`);
  assert.equal(checkerFields[2], restrictedProbeRows.join(','), `${label}: restricted probe exact required results`);
  assert(restrictedLines[5]?.includes('go_exit != 0'), `${label}: restricted probe propagates the Go exit`);
  assert(restrictedLines[5]?.includes('parser_exit != 0'), `${label}: restricted probe propagates the checker exit`);
  const cleanup = checks[9];
  assert.equal(cleanup.run.trim(), 'bash scripts/ci-postgres16-unix.sh --cleanup', `${label}: exact PostgreSQL proof tree cleanup`);
  assert.deepEqual(checks.map(step => step.run.trim()), [
    `go build ${packages}`,
    `go vet ${packages}`,
    'node --test scripts/ci-go-test-json-check.test.mjs',
    [
      'set +e',
      'go test -json ./internal/localcell ./internal/runtimeconfig ./internal/tools/localcellharness -count=1 -timeout=45m | node scripts/ci-go-test-json-check.mjs',
      'test_exits=("${PIPESTATUS[@]}")',
      'set -e',
      'if (( test_exits[0] != 0 || test_exits[1] != 0 )); then exit 1; fi',
    ].join('\n'),
    ['set +e', `${checkpointTest} | ${checkpointCheck(label)}`, 'test_exits=("${PIPESTATUS[@]}")', 'set -e', 'if (( test_exits[0] != 0 || test_exits[1] != 0 )); then exit 1; fi'].join('\n'),
    "bash scripts/ci-postgres16-unix.sh '${{ matrix.platform }}'",
    [
      'proof_json="$RUNNER_TEMP/lc-pg16/proof.json"',
      'go_exit=0',
      'go test -json ./internal/localcell -run \'^TestRealLifecycle$\' -count=1 -timeout=15m > "$proof_json" 2>&1 || go_exit=$?',
      'parser_exit=0',
      `node scripts/ci-go-test-json-check.mjs --input "$proof_json" --diagnose --require ${lifecycleRequired} || parser_exit=$?`,
      'if (( go_exit != 0 || parser_exit != 0 )); then exit 1; fi',
    ].join('\n'),
    restrictedProbeRun.join('\n'),
    [
      'proof_json="$RUNNER_TEMP/lc-pg16/service-proof.json"',
      'go_exit=0',
      'go test -json ./internal/localcell -run \'^TestNativeServiceLifecycle$\' -count=1 -timeout=15m > "$proof_json" 2>&1 || go_exit=$?',
      'parser_exit=0',
      'node scripts/ci-go-test-json-check.mjs --input "$proof_json" --diagnose --require TestNativeServiceLifecycle || parser_exit=$?',
      'if (( go_exit != 0 || parser_exit != 0 )); then exit 1; fi',
    ].join('\n'),
    'bash scripts/ci-postgres16-unix.sh --cleanup',
  ], `${label}: narrow proof preserves native and checker failures`);
  for (const step of checks) assert.equal(step.shell, 'bash');
  const proof = checks[6];
  const serviceProof = checks[8];
  assert.deepEqual(serviceProof.env, {TMPDIR: '${{ runner.temp }}/lc-pg16/testtmp'});
  assert.deepEqual(proof.env, {TMPDIR: '${{ runner.temp }}/lc-pg16/testtmp'});
  assert.equal(expression(cleanup.if), 'always()', `${label}: cleanup also runs after failure`);
  for (const step of job.steps) {
    for (const key of ['continue-on-error', 'working-directory']) {
      assert.equal(step[key], undefined, `${label}: step cannot override ${key}`);
    }
    if (step !== cleanup) assert.equal(step.if, undefined, `${label}: required steps use default success gating`);
    if (step !== proof && step !== restrictedProbe && step !== serviceProof) assert.equal(step.env, undefined, `${label}: only proof uses the private temporary tree`);
  }
}

// GitHub's arm64 macOS pool has handed a run one runner at a time, so one job
// instance of a run may ask for one. This resolves the labels of every instance,
// those of called workflows too, and refuses a form that it cannot resolve. A
// matrix names its rows in include, or is the one list part, of numbered parts.
// Labels have no case. Every macOS label is arm64 but -intel and -large ones.
function runnerInstances(sources, file) {
  return Object.entries(sources[file].jobs).flatMap(([id, job]) => {
    if (job.uses !== undefined) {
      const called = job.uses.replace(/^\.\/\.github\/workflows\//, '');
      assert(Object.hasOwn(sources, called), `${file} ${id}: the runners of a called workflow must be known`);
      return runnerInstances(sources, called).map(instance => ({...instance, job: `${id}/${instance.job}`}));
    }
    const unresolved = `${file} ${id}: the runner of every job instance must be known`;
    const matrix = job.strategy?.matrix ?? {include: [{}]};
    const rows = Array.isArray(matrix.part) ? matrix.part.map(part => ({part})) : matrix.include;
    assert(Array.isArray(rows) && Object.keys(matrix).length === 1, unresolved);
    return rows.map(row => {
      const reference = /^\$\{\{\s*matrix\.([\w-]+)\s*\}\}$/;
      const labels = list(job['runs-on']).flatMap(label => reference.test(label) ? list(row[reference.exec(label)[1]]) : [label]);
      assert(labels.length > 0 && labels.every(label => typeof label === 'string' && !label.includes('${{')), unresolved);
      return {job: id, labels};
    });
  });
}

function assertOneMacosArm64Runner(sources) {
  const arm64 = label => /^macos(?:-|$)/i.test(label) && !/-(?:intel|large)$/i.test(label);
  assert.deepEqual(runnerInstances(sources, 'ci.yml').filter(({labels}) => labels.some(arm64)), [{job: 'macos-arm64-native', labels: ['macos-15']}],
    'one job instance per run asks for an arm64 macOS runner: the one row of macos-arm64-native');
  // One asker needs no turn, and a group would only queue or cancel jobs.
  for (const [id, job] of Object.entries(sources['ci.yml'].jobs)) {
    assert.equal(job.concurrency, undefined, `${id}: no job declares a job-level concurrency group`);
  }
}

function assertJobSettings(job, label, settings) {
  for (const [key, value] of Object.entries(settings)) assert.deepEqual(job[key], value, `${label}: exact ${key}`);
  assert.deepEqual(sorted(Object.keys(job)), sorted([...Object.keys(settings), 'steps']), `${label}: no other job setting`);
}

const macosGuard = {
  name: 'Refuse untracked links and source before the Local Cell steps',
  shell: 'bash',
  run: String.raw`node - <<'JS'
const {spawnSync} = require('node:child_process');
const {readdirSync} = require('node:fs');
function refusal() {
  const git = spawnSync('git', ['--no-optional-locks', 'ls-files', '-z'], {maxBuffer: 2 ** 26});
  if (git.error || git.status !== 0 || git.stderr.length > 0) return 'cannot list the tracked files';
  // latin1 keeps every byte of a name, so names compare exactly.
  const records = git.stdout.toString('latin1').split('\0');
  if (records.pop() !== '' || records.includes('')) return 'cannot list the tracked files';
  const tracked = new Set(records);
  const directories = [''];
  for (const directory of directories) {
    const at = Buffer.from('./' + directory, 'latin1');
    for (const entry of readdirSync(at, {withFileTypes: true, encoding: 'buffer'})) {
      const path = directory + entry.name.toString('latin1');
      if (path === '.git') continue;
      if (tracked.has(path)) {
        if (entry.isFile()) continue;
        return 'a tracked path is not a regular file';
      }
      if (entry.isSymbolicLink()) return 'an untracked path is a symbolic link';
      if (entry.isDirectory()) directories.push(path + '/');
      else if (/\.s$|(?<!_test)\.go$/.test(path)) return 'an untracked path is Go or assembly source';
    }
  }
}
let reason;
try { reason = refusal(); } catch { reason = 'cannot read the whole workspace'; }
if (reason) process.exitCode = 1;
console.log('workspace guard: ' + (reason ? 'FAIL: ' + reason : 'PASS'));
JS
`,
};

// The combined job is its prelude, every step of provider-integration-contract
// after that job's prelude, the guard, and every step of localcell-unix after
// that job's prelude. Whole step objects are compared, so a change on either
// side of a copy is refused. assertLocalcellUnixJob pins its source job.
function assertMacosArm64Job(ci) {
  const label = 'macos-arm64-native';
  const job = ci.jobs[label];
  const provider = ci.jobs['provider-integration-contract'];
  const application = "needs.changes.outputs.application == 'true'";
  assertJobSettings(provider, 'provider-integration-contract', {
    name: 'provider integration / ${{ matrix.target }}', needs: 'changes', if: application,
    strategy: {'fail-fast': false, matrix: {include: providerRows}}, 'runs-on': '${{ matrix.runner }}',
  });
  assertJobSettings(job, label, {
    name: label, needs: 'changes', if: application,
    strategy: {'fail-fast': false, matrix: {include: [macosArm64Row]}}, 'runs-on': '${{ matrix.runner }}',
    permissions: {contents: 'read'}, 'timeout-minutes': 150,
  });

  const setup = (prefix, options) => ({uses: action(ci.jobs['go-rest'], prefix, 'go-rest').uses, with: options});
  assert.deepEqual(provider.steps.slice(0, 2), [
    setup('actions/checkout@', {'fetch-depth': 0}),
    setup('actions/setup-go@', {'go-version-file': 'go.mod', cache: true}),
  ], 'provider-integration-contract: exact prelude');
  assert.deepEqual(job.steps.slice(0, 3), [
    setup('actions/checkout@', {'fetch-depth': 0, 'persist-credentials': false}),
    setup('actions/setup-go@', {'go-version-file': 'go.mod', cache: true, 'cache-dependency-path': 'go.sum'}),
    setup('actions/setup-node@', {'node-version': 22}),
  ], `${label}: exact prelude`);

  const providerSteps = provider.steps.slice(2);
  const between = 3 + providerSteps.length;
  assert.deepEqual(job.steps.slice(3, between), providerSteps, `${label}: first the provider steps, as whole copies`);
  const guards = job.steps.flatMap((step, index) => step.name === macosGuard.name ? [index] : []);
  assert.equal(guards.length, 1, `${label}: one workspace guard`);
  assert.equal(guards[0], between, `${label}: the workspace guard is directly between the two copies`);
  assert.deepEqual(job.steps[between], macosGuard, `${label}: exact workspace guard`);
  assert.deepEqual(job.steps.slice(between + 1), ci.jobs['localcell-unix'].steps.slice(3), `${label}: last the Local Cell steps, as whole copies`);
  const ids = job.steps.flatMap(step => step.id ?? []);
  assert.equal(new Set(ids).size, ids.length, `${label}: the two copies share no step id`);
}

function assertUnixPostgresPins(pins) {
  assert.deepEqual(Object.keys(pins).sort(), sorted(unixPostgresPlatforms), 'One PostgreSQL pin per Unix matrix row');
  for (const platform of unixPostgresPlatforms) {
    const pin = pins[platform];
    assert.deepEqual(Object.keys(pin).sort(), ['major', 'sha256', 'url', 'version']);
    assert.equal(pin.major, 16, `${platform}: PostgreSQL sixteen required`);
    // Keep pin values out of diagnostics, including malformed checksum values.
    assert(typeof pin.sha256 === 'string' && /^[a-f0-9]{64}$/.test(pin.sha256), `${platform}: complete lowercase SHA-256 required`);
    assert(pin.version === '16.10', `${platform}: exact PostgreSQL sixteen source version`);
    const url = new URL(pin.url);
    assert(url.protocol === 'https:' && url.hostname === 'apt-archive.postgresql.org', `${platform}: allowlisted HTTPS archive host`);
    assert(url.pathname === `/pub/repos/apt/pool/main/p/postgresql-16/postgresql-16_${pin.version}.orig.tar.bz2`, `${platform}: exact PostgreSQL source archive`);
    assert(!url.username && !url.password && !url.port && !url.search && !url.hash, `${platform}: plain pinned archive URL`);
  }
  assert(new Set(Object.values(pins).map(pin => pin.sha256)).size === 1, 'Every row builds the same verified source bytes');
}

const unixPostgresPins = JSON.parse(readFileSync(new URL('./ci-postgres16-unix.json', import.meta.url), 'utf8'));

// The Unix provisioner must keep bash strict mode including pipefail as its first executable statement; a comment or
// string containing the words must not satisfy the check (review LC-S2-PL1R, finding E1).
const unixProvisionerSource = readFileSync(new URL('./ci-postgres16-unix.sh', import.meta.url), 'utf8');
function firstExecutableStatement(source) {
  const lines = source.split('\n').map((line) => line.trim());
  return lines.find((line, index) => index > 0 && line !== '' && !line.startsWith('#')) ?? '';
}
test('unix provisioner keeps strict mode with pipefail as its first executable statement', () => {
  assert.equal(firstExecutableStatement(unixProvisionerSource), 'set -euo pipefail');
  assert.ok(unixProvisionerSource.startsWith('#!/usr/bin/env bash\n'), 'bash shebang');
  const weakened = unixProvisionerSource.replace('set -euo pipefail', 'set -eu');
  assert.notEqual(firstExecutableStatement(weakened), 'set -euo pipefail', 'dropping pipefail is detected');
  const decoy = unixProvisionerSource.replace('set -euo pipefail', '# set -euo pipefail\nset -eu');
  assert.notEqual(firstExecutableStatement(decoy), 'set -euo pipefail', 'a commented decoy is not strict mode');
});
test('Unix PostgreSQL pins cover every native row with exact versions and verified digests', () => {
  assertUnixPostgresPins(unixPostgresPins);
});

test('Unix PostgreSQL provisioner is enrolled in the repository shell static analysis', () => {
  // The file set lives once in the shared library that both the CI script and
  // the local `make check-static` runner source; `scripts/test-check-static-local.sh`
  // proves the discovered set executably, this test pins the wiring.
  const library = readFileSync(new URL('./lib/static-analysis.sh', import.meta.url), 'utf8');
  assert(library.includes("find scripts -type f -name '*.sh' -print0"), 'Static analysis discovers every shell script');
  assert(library.includes("printf '%s\\0' install.sh"), 'Static analysis includes the installer');
  const source = readFileSync(new URL('./test-ci-static-analysis.sh', import.meta.url), 'utf8');
  assert(source.includes('source "$source_root/scripts/lib/static-analysis.sh"'), 'CI static analysis sources the shared library');
  assert(source.includes('static_analysis_run "$work_dir/shellcheck-v${shellcheck_version}/shellcheck" "$work_dir/actionlint"'), 'CI static analysis checks every discovered shell script through the shared runner');
});

for (const [name, mutate] of [
  ['missing platform', pins => { delete pins['linux-x64']; }],
  ['missing Linux arm64 platform', pins => { delete pins['linux-arm64']; }],
  ['extra platform', pins => { pins['linux-riscv64'] = {...pins['linux-x64']}; }],
  ['missing digest', pins => { delete pins['linux-x64'].sha256; }],
  ['malformed digest', pins => { pins['linux-x64'].sha256 = 'unverified'; }],
  ['wrong major', pins => { pins['linux-x64'].major = 17; }],
  ['unversioned artifact', pins => { pins['linux-x64'].version = 'latest'; }],
  ['HTTP archive', pins => { pins['linux-x64'].url = pins['linux-x64'].url.replace('https:', 'http:'); }],
  ['untrusted host', pins => { pins['linux-x64'].url = pins['linux-x64'].url.replace('apt-archive.postgresql.org', 'example.invalid'); }],
  ['wrong source version', pins => { pins['linux-x64'].url = pins['linux-x64'].url.replace('16.10', '16.9'); }],
  ['Linux arm64 uses different source bytes', pins => { pins['linux-arm64'].sha256 = createHash('sha256').update('different source').digest('hex'); }],
  ['embedded URL credentials', pins => { pins['linux-x64'].url = pins['linux-x64'].url.replace('https://', 'https://user:password@'); }],
]) {
  test(`rejects Unix PostgreSQL pin mutation: ${name}`, () => {
    const pins = structuredClone(unixPostgresPins);
    mutate(pins);
    assert.throws(() => assertUnixPostgresPins(pins));
  });
}

// Run the actual provisioner with generated command shims. The shims never
// download or execute PostgreSQL; the script's validation, sequencing, export,
// and cleanup stay unchanged. Trace records contain fixed operation names only.
const unixProvisionMockDriver = String.raw`
const {appendFileSync, mkdirSync, readFileSync, writeFileSync} = require('node:fs');
const {createHash} = require('node:crypto');
const {basename, join} = require('node:path');
const config = JSON.parse(readFileSync(process.env.LC_PROOF_MOCK_CONFIG, 'utf8'));
const command = basename(process.argv[2]);
const args = process.argv.slice(3);
const trace = value => appendFileSync(config.trace, value + '\n');
const executable = (path, name) => writeFileSync(path,
  '#!/bin/bash\nexec "$LC_PROOF_MOCK_NODE" "$LC_PROOF_MOCK_DRIVER" ' + name + ' "$@"\n', {mode: 0o755});
if (command === 'uname') {
  process.stdout.write(args[0] === '-s' ? config.os + '\n' : config.arch + '\n');
} else if (command === 'curl') {
  trace('download');
  writeFileSync(args[args.indexOf('--output') + 1], 'synthetic PostgreSQL source bytes');
} else if (command === 'shasum') {
  trace('hash');
  const digest = config.mode === 'checksum-mismatch' ? '0'.repeat(64)
    : createHash('sha256').update(readFileSync(args.at(-1))).digest('hex');
  process.stdout.write(digest + '  archive\n');
} else if (command === 'tar') {
  trace('extract');
  const source = join(args[args.indexOf('-C') + 1], 'postgresql-' + config.version);
  mkdirSync(source);
  executable(join(source, 'configure'), 'configure');
} else if (command === 'configure') {
  trace('configure');
  if (!args.includes('--prefix=' + config.runtime)) process.exit(42);
  if (config.mode === 'configure-failure') process.exit(1);
} else if (command === 'make') {
  const install = args[0] === 'install';
  trace(install ? 'install' : 'build');
  if (config.mode === 'build-failure' && !install) process.exit(1);
  if (config.mode === 'install-failure' && install) process.exit(1);
  if (install) {
    for (const directory of ['bin', 'lib', 'share']) mkdirSync(join(config.runtime, directory), {recursive: true});
    for (const name of ['postgres', 'initdb', 'pg_ctl', 'psql', 'createdb', 'pg_controldata']) {
      if (config.mode === 'missing-binary' && name === 'psql') continue;
      executable(join(config.runtime, 'bin', name), name);
    }
  }
} else if (['postgres', 'initdb', 'pg_ctl', 'psql', 'createdb', 'pg_controldata'].includes(command)) {
  if (args.length !== 1 || args[0] !== '--version') process.exit(42);
  trace('version:' + command);
  if (config.mode === 'nonzero-version' && command === 'initdb') process.exit(1);
  const version = config.mode === 'wrong-version' && command === 'initdb' ? '17.1' : config.version;
  process.stdout.write(command + ' (PostgreSQL) ' + version + '\n');
} else {
  process.exit(42);
}
`;

function withUnixProvisionFixture(options, check) {
  const temporary = mkdtempSync(join(root, '.lc-unix-provision-test-'));
  try {
    const scriptDirectory = join(temporary, 'scripts');
    const mockDirectory = join(temporary, 'commands');
    const runner = join(temporary, 'runner');
    for (const directory of [scriptDirectory, mockDirectory, runner]) mkdirSync(directory);
    const script = join(scriptDirectory, 'ci-postgres16-unix.sh');
    writeFileSync(script, readFileSync(new URL('./ci-postgres16-unix.sh', import.meta.url)));
    const pins = structuredClone(unixPostgresPins);
    const digest = createHash('sha256').update('synthetic PostgreSQL source bytes').digest('hex');
    for (const pin of Object.values(pins)) pin.sha256 = digest;
    options.mutatePin?.(pins);
    writeFileSync(join(scriptDirectory, 'ci-postgres16-unix.json'), JSON.stringify(pins));
    const trace = join(temporary, 'operations');
    // The provisioner's output is fixture data only; never source this file or
    // activate WITSELF_LOCALCELL_PGBIN in the test process or a real Go test.
    const githubEnvironment = join(temporary, 'github-env');
    writeFileSync(trace, '');
    writeFileSync(githubEnvironment, '');
    const driver = join(temporary, 'driver.cjs');
    writeFileSync(driver, unixProvisionMockDriver);
    for (const name of ['uname', 'curl', 'shasum', 'tar', 'make']) {
      writeFileSync(join(mockDirectory, name),
        '#!/bin/bash\nexec "$LC_PROOF_MOCK_NODE" "$LC_PROOF_MOCK_DRIVER" "$0" "$@"\n', {mode: 0o755});
    }
    const runtime = join(runner, 'lc-pg16', 'pgsql');
    const config = join(temporary, 'config.json');
    writeFileSync(config, JSON.stringify({
      mode: options.mode ?? 'success', trace, runtime, version: '16.10',
      os: options.os ?? 'Linux', arch: options.arch ?? 'x86_64',
    }));
    // Pass only fixture values and executable search paths; no user environment
    // is exposed to the mocked provisioner or its generated version shims.
    const environment = {
      PATH: [mockDirectory, dirname(process.execPath), '/usr/bin', '/bin', '/usr/sbin', '/sbin'].join(':'),
      RUNNER_TEMP: runner, GITHUB_ENV: githubEnvironment,
      LC_PROOF_MOCK_CONFIG: config, LC_PROOF_MOCK_NODE: process.execPath, LC_PROOF_MOCK_DRIVER: driver,
      PYTHONOPTIMIZE: '1',
    };
    const invoke = argument => spawnSync('/bin/bash', [script, argument], {
      env: environment, encoding: 'utf8', timeout: 20_000,
    });
    check({
      run: () => invoke(options.platform ?? 'linux-x64'), cleanup: () => invoke('--cleanup'),
      runtime, proofRoot: join(runner, 'lc-pg16'),
      operations: () => readFileSync(trace, 'utf8').trim().split('\n').filter(Boolean),
      exported: () => readFileSync(githubEnvironment, 'utf8'),
    });
  } finally {
    rmSync(temporary, {recursive: true, force: true});
  }
}

test('Unix provisioner checksum mismatch terminates before extraction or build without export', () => {
  withUnixProvisionFixture({mode: 'checksum-mismatch'}, fixture => {
    const result = fixture.run();
    assert(result.error === undefined && result.status === 1, 'Checksum mismatch must fail the actual script');
    assert.deepEqual(fixture.operations(), ['download', 'hash']);
    assert(fixture.exported() === '', 'A mismatched archive cannot publish PostgreSQL');
    assert(result.stderr.trim() === 'PostgreSQL proof: archive checksum mismatch', 'Checksum failure stays value-free');
    assert(result.stdout === '', 'Checksum failure cannot print archive values');
  });
});

for (const options of [
  {platform: 'linux-x64', os: 'Linux', arch: 'x86_64'},
  {platform: 'linux-arm64', os: 'Linux', arch: 'aarch64'},
]) {
  test(`Unix provisioner ${options.platform} verifies all six executables before export and cleanup is repeatable`, () => {
    withUnixProvisionFixture(options, fixture => {
      const result = fixture.run();
      assert(result.error === undefined && result.status === 0, 'Complete mocked provisioning must pass');
      assert.deepEqual(fixture.operations(), [
        'download', 'hash', 'extract', 'configure', 'build', 'install',
        'version:postgres', 'version:initdb', 'version:pg_ctl', 'version:psql', 'version:createdb', 'version:pg_controldata',
      ]);
      assert(fixture.exported() === `WITSELF_LOCALCELL_PGBIN=${fixture.runtime}/bin\n`, 'Only the completely verified runtime is published');
      assert(existsSync(join(fixture.proofRoot, 'testtmp')), 'Proof temporary files belong to the cleanup tree');
      assert(result.stdout === 'Pinned PostgreSQL sixteen runtime verified\n' && result.stderr === '', 'Successful provisioning has bounded value-free output');
      for (let attempt = 0; attempt < 2; attempt++) {
        const cleanup = fixture.cleanup();
        assert(cleanup.error === undefined && cleanup.status === 0, 'Cleanup must be repeatable');
        assert(!existsSync(fixture.proofRoot), 'Cleanup removes the complete proof tree');
      }
    });
  });
}

for (const [mode, message] of [
  ['wrong-version', 'runtime executable did not report major sixteen'],
  ['missing-binary', 'runtime executable is missing'],
  ['nonzero-version', 'runtime executable failed'],
  ['configure-failure', 'configure failed (runner build.log)'],
  ['build-failure', 'build failed (runner build.log)'],
  ['install-failure', 'staging failed (runner build.log)'],
]) {
  test(`Unix provisioner rejects ${mode} without exporting a runtime`, () => {
    withUnixProvisionFixture({mode}, fixture => {
      const result = fixture.run();
      assert(result.error === undefined && result.status === 1, 'Invalid runtime must fail provisioning');
      assert(fixture.exported() === '', 'Incomplete runtime cannot be published');
      assert(result.stderr.trim() === `PostgreSQL proof: ${message}`, 'Failure uses the expected bounded diagnostic');
      assert(result.stdout === '', 'Failed provisioning cannot print build values');
    });
  });
}

for (const [name, options, message] of [
  ['invalid pin', {mutatePin: pins => { pins['linux-x64'].major = 17; }}, 'invalid pin'],
  ['untrusted pin URL', {mutatePin: pins => { pins['linux-x64'].url = 'https://example.invalid/archive'; }}, 'invalid pin'],
  ['invalid digest', {mutatePin: pins => { pins['linux-x64'].sha256 = 'unverified'; }}, 'invalid pin'],
  ['native platform mismatch', {os: 'Darwin', arch: 'arm64'}, 'platform does not match the native runner'],
  ['Linux arm64 on x64 runner', {platform: 'linux-arm64', os: 'Linux', arch: 'x86_64'}, 'platform does not match the native runner'],
  ['Linux arm64 on macOS runner', {platform: 'linux-arm64', os: 'Darwin', arch: 'arm64'}, 'platform does not match the native runner'],
  ['unsupported native platform', {platform: 'linux-riscv64', os: 'Linux', arch: 'riscv64'}, 'platform does not match the native runner'],
]) {
  test(`Unix provisioner rejects ${name} before download`, () => {
    withUnixProvisionFixture(options, fixture => {
      const result = fixture.run();
      assert(result.error === undefined && result.status !== 0, 'Invalid platform or pin must fail provisioning');
      assert.deepEqual(fixture.operations(), []);
      assert(fixture.exported() === '', 'Rejected inputs cannot publish PostgreSQL');
      assert(result.stderr.trim() === `PostgreSQL proof: ${message}`, 'Input rejection stays value-free');
      assert(result.stdout === '', 'Rejected inputs cannot print pin values');
    });
  });
}

for (const stage of ['Test Local Cell packages and require complete results', checkpointStage, 'Prove native PostgreSQL sixteen lifecycle', restrictedProbeStage, 'Prove native service restart or record adapter capability']) {
  test(`Unix bash exit propagation: ${stage}`, () => {
    const ci = workflows['ci.yml'];
    assertLocalcellUnixJob(ci);
    let script = ci.jobs['localcell-unix'].steps.find(step => step.name === stage).run;
    for (const [command, substitute] of [
      ['go test -json', 'proof_test test -json'],
      ['node scripts/ci-go-test-json-check.mjs', 'proof_checker scripts/ci-go-test-json-check.mjs'],
    ]) {
      assert.equal(script.split(command).length, 2, `${stage}: mock must replace exactly one command`);
      script = script.replace(command, substitute);
      assert(!script.includes(command) && script.split(substitute).length === 2, `${stage}: only the mock command may run`);
    }
    const restricted = stage === restrictedProbeStage;
    const temporary = mkdtempSync(join(root, '.lc-unix-workflow-test-'));
    try {
      mkdirSync(join(temporary, 'lc-pg16'));
      for (const [goExit, checkerExit] of [[0, 0], [1, 0], [0, 1], [1, 1]]) {
        // Execute the actual workflow shell under Actions' bash flags. Functions
        // replace commands only: no Go tests, PostgreSQL, or downloads run here.
        const mock = [
          'RUNNER_TEMP=$1',
          `proof_test() { printf 'contract:captured-go-output\\n'; ${restricted ? "printf 'contract:captured-go-stderr\\n' >&2; " : ''}return ${goExit}; }`,
          `proof_checker() { ${restricted ? `[[ "$2" = --input && "$3" = "$RUNNER_TEMP/${restrictedProbeFile}" && -f "$3" ]] || return 98; ` : ''}if [[ "$*" != *'--input'* ]]; then cat >/dev/null; fi; printf 'contract:checker\\n'; return ${checkerExit}; }`,
          script,
        ].join('\n');
        const result = spawnSync('bash', ['--noprofile', '--norc', '-e', '-o', 'pipefail', '-c', mock, 'unix-workflow-contract', temporary], {
          encoding: 'utf8', timeout: 10_000,
        });
        assert(result.error === undefined, `${stage}: mock must execute`);
        assert.equal(result.status, goExit || checkerExit ? 1 : 0, `${stage}: native=${goExit} checker=${checkerExit}`);
        assert(result.stdout === 'contract:checker\n', `${stage}: checker always runs and Go output stays captured`);
        if (restricted) {
          assert.equal(result.stderr, '', 'Restricted Go stderr stays captured');
          assert.equal(readFileSync(join(temporary, restrictedProbeFile), 'utf8'),
            'contract:captured-go-output\ncontract:captured-go-stderr\n', 'Restricted proof captures both Go streams');
        }
      }
    } finally {
      rmSync(temporary, {recursive: true, force: true});
    }
  });
}

test('restricted server Unix proof requires the exact server rows', async () => {
  const step = workflows['ci.yml'].jobs['localcell-unix'].steps[10];
  assert.equal(step.name, restrictedProbeStage);
  const checker = restrictedProbeCheckerFields(step);
  assert(checker, 'Restricted proof must invoke the explicit server checker');
  const [, packageName, selection] = checker;
  assert.equal(packageName, restrictedProbePackage);
  const required = selection.split(',');
  assert.deepEqual(required, restrictedProbeRows);
  // The Go table is the source of the names: a row added there must reach every list here.
  const source = readFileSync(join(root, 'cmd/witself-server/update_restricted_probe_postgres_test.go'), 'utf8');
  const table = source.split(`func ${restrictedProbeParent}(t *testing.T) {`)[1]?.split('\n\t} {\n')[0] ?? '';
  assert.deepEqual([...table.matchAll(/^\t\t\{"([a-z_]+)", /gmu)].map(([, name]) => `${restrictedProbeParent}/${name}`), restrictedProbeRows.slice(1));
  const event = (Action, Test) => ({Action, Package: packageName, ...(Test === undefined ? {} : {Test})});
  const resultRows = names => names.flatMap(name => [event('run', name), event('pass', name)]);
  const [parent, ...children] = required;
  const events = [event('start'), event('run', parent), ...resultRows(children), event('pass', parent), event('pass')];
  const check = rows => checkGoTestJSON([rows.map(row => JSON.stringify(row)).join('\n') + '\n'], required, {packageName});
  assert.equal((await check(events)).valid, true);
  const flat = [event('start'), ...resultRows(required), event('pass')];
  assert.deepEqual(await check(flat), {valid: false, lines: [], reason: 'FAIL: invalid or incomplete restricted server proof'});
  for (const name of required) {
    assert.equal((await check(events.filter(row => row.Test !== name))).valid, false, `Missing restricted proof result: ${name}`);
  }
});

test('command proof requires every complete result', async () => {
  const packageName = 'github.com/witwave-ai/witself/cmd/witself';
  const required = checkpointRequired(workflows['ci.yml'], 'localcell-windows');
  const event = (Action, Test) => ({Action, Package: packageName, ...(Test ? {Test} : {})});
  const events = [event('start'), ...required.flatMap(name => [event('run', name), event('pass', name)]), event('pass')];
  const check = rows => checkGoTestJSON([rows.map(row => JSON.stringify(row)).join('\n') + '\n'], required, {packageName});
  assert.equal((await check(events)).valid, true, 'Complete command results must pass');
  for (const name of required) {
    assert.equal((await check(events.filter(row => row.Test !== name))).valid, false, 'Missing command result must fail');
    for (const Action of ['skip', 'fail']) assert.equal((await check(events.map(row => row.Test === name && row.Action === 'pass' ? {...row, Action} : row))).valid, false, 'Nonpassing command result must fail');
  }
  for (const rows of [[], events.slice(0, -1)]) assert.equal((await check(rows)).valid, false, 'Incomplete command stream must fail');
});

// This is a deliberately narrow structural contract, not a PowerShell evaluator.
// Preserve offsets and statement boundaries while removing non-executable text.
function postgresProvisionCode(source) {
  const code = source.split('');
  const erase = (start, end) => {
    for (let i = start; i < end; i++) if (!/[\r\n]/.test(code[i])) code[i] = ' ';
  };
  for (let i = 0; i < source.length;) {
    const start = i;
    if (source.startsWith('<#', i)) {
      let depth = 1;
      i += 2;
      while (i < source.length && depth > 0) {
        if (source.startsWith('<#', i)) { depth++; i += 2; }
        else if (source.startsWith('#>', i)) { depth--; i += 2; }
        else i++;
      }
      assert.equal(depth, 0, 'Provisioning block comment must close');
      erase(start, i);
    } else if (source[i] === '#') {
      while (i < source.length && source[i] !== '\n') i++;
      erase(start, i);
    } else if (source[i] === "'" || source[i] === '"') {
      const quote = source[i++];
      assert(source[start - 1] !== '@', 'Provisioning contract does not accept here strings');
      let closed = false;
      while (i < source.length) {
        if (quote === '"' && source[i] === '`') { i += 2; continue; }
        if (source[i++] !== quote) continue;
        if (quote === "'" && source[i] === "'") { i++; continue; }
        closed = true;
        break;
      }
      assert(closed, 'Provisioning string must close');
      erase(start, i);
    } else {
      // Reject continuation syntax outside literals so it cannot disguise a
      // statement boundary from the contract's restricted grammar.
      assert(source[i] !== '`', 'Provisioning contract does not accept escaped code tokens');
      i++;
    }
  }
  return code.join('');
}

function assertPostgresChecksumTermination(source) {
  const code = postgresProvisionCode(source);
  const mismatch = /\bif\s*\(\s*\$actualDigest\s+-cne\s+\$pin\.sha256\s*\)\s*\{/gi;
  const branches = [...code.matchAll(mismatch)];
  assert.equal(branches.length, 1, 'Exactly one executable hash mismatch branch is required');
  const branch = branches[0];
  const open = branch.index + branch[0].length - 1;
  const stack = [];
  let close;
  for (let i = 0; i < code.length; i++) {
    if (i === branch.index) assert.equal(stack.length, 0, 'Hash mismatch branch must execute at script scope');
    if ('({['.includes(code[i])) stack.push(code[i]);
    else if (')}]'.includes(code[i])) {
      assert.equal(stack.pop(), {')': '(', '}': '{', ']': '['}[code[i]], 'Provisioning delimiters must balance');
      if (code[i] === '}' && i > open && stack.length === 0 && close === undefined) close = i;
    }
  }
  assert.equal(stack.length, 0, 'Provisioning delimiters must close');
  assert(close !== undefined, 'Hash mismatch branch must close');
  // Requiring the first statement to terminate rules out dead nested branches,
  // early returns, and a checksum throw moved after archive access.
  const body = code.slice(open + 1, close).trimStart();
  assert(/^(?:throw(?=\s|;|$)|exit[ \t]+1[ \t]*(?:[;\r\n]|$))/i.test(body),
    'Hash mismatch branch must unconditionally terminate with throw or exit 1');
  const archive = /\[\s*(?:System\.)?IO\.Compression\.ZipFile\s*\]\s*::\s*(?:OpenRead|Open|ExtractToDirectory)\s*\(|\bExpand-Archive\b/gi;
  const firstArchive = archive.exec(code);
  assert(firstArchive !== null, 'Provisioning must open the verified archive');
  assert(close < firstArchive.index, 'Hash mismatch must terminate before the first archive-opening call');
}

function assertPostgresProvisionContract(source) {
  assertPostgresChecksumTermination(source);
  for (const guard of [
    "$pin.major -ne 16", "$pin.sha256 -cnotmatch '^[a-f0-9]{64}$'",
    "Get-FileHash -LiteralPath $archivePath -Algorithm SHA256",
    "if ($actualDigest -cne $pin.sha256)",
    "'^pgsql/(bin|lib|share)/'", "@('bin', 'lib', 'share')",
    "@('initdb', 'pg_ctl', 'postgres', 'psql', 'createdb', 'pg_controldata')",
    "$proofTemp = Join-Path $env:SystemDrive 'lc-pg16-tmp'",
    "Write-ProofPathFact -Label 'runner_temp' -Path $env:RUNNER_TEMP",
    "Write-ProofPathFact -Label 'chosen' -Path $proofTemp",
    "[Console]::Error.WriteLine(\"proof_path_facts label=$Label path=$Path drive_type=$($info.DriveType) filesystem=$($info.DriveFormat)\")",
    "[Console]::Error.WriteLine(\"proof_path_facts_ancestor label=$Label path=$ancestor reparse=$reparse\")",
    "[Console]::Error.WriteLine(\"proof_path_facts label=$Label unavailable\")",
    "throw 'PostgreSQL proof temp directory already exists'",
    "New-Item -ItemType Directory -Path $proofTemp",
    '"WITSELF_LC_PROOF_TEMP=$proofTemp" | Out-File -FilePath $env:GITHUB_ENV -Append -Encoding utf8',
    "$version -notmatch '\\(PostgreSQL\\) 16\\.[0-9]+'",
    "$LASTEXITCODE -ne 0", "$archive.Dispose()",
    "Remove-Item -LiteralPath $proofRoot -Recurse -Force",
    "Remove-Item -LiteralPath $proofTemp -Recurse -Force",
    "throw 'PostgreSQL proof cleanup failed'",
    "throw 'PostgreSQL proof temp cleanup failed'",
  ]) assert(source.includes(guard), `PostgreSQL provisioning guard missing: ${guard}`);
  assert(!/WITSELF_LOCALCELL_PGBIN|Write-(?:Output|Host).*\$(?:pin|actualDigest)|register|Start-Service/.test(source),
    'Provisioning cannot activate lifecycle, disclose digest, or install a service');
  // The only lifecycle-visible environment the provisioner may publish is the
  // chosen proof-temp path; every other GITHUB_ENV write is refused.
  const envWrites = [...source.matchAll(/Out-File[^\n]*\$env:GITHUB_ENV|>>\s*\$env:GITHUB_ENV/g)];
  assert.equal(envWrites.length, 1, 'Provisioning publishes exactly one environment variable');
  const envWriteLines = source.split('\n').filter(line => /\$env:GITHUB_ENV/.test(line));
  assert.equal(envWriteLines.length, 1, 'Provisioning references GITHUB_ENV on exactly one line');
  assert.match(envWriteLines[0], /"WITSELF_LC_PROOF_TEMP=\$proofTemp" \| Out-File -FilePath \$env:GITHUB_ENV -Append -Encoding utf8/,
    'Provisioning publishes only the proof-temp variable through GITHUB_ENV');
  assert(readFileSync(new URL('./test-powershell-static-analysis.ps1', import.meta.url), 'utf8')
    .includes("'scripts\\ci-postgres16-windows.ps1'"), 'Provisioning script must be analyzed');
}

const postgresProvision = readFileSync(new URL('./ci-postgres16-windows.ps1', import.meta.url), 'utf8');
const checksumThrow = "throw 'PostgreSQL proof archive checksum mismatch'";
for (const [name, replacement] of [
  ['comment out mismatch throw (M11)', `# ${checksumThrow}`],
  ['hide mismatch throw in block comment', `<# ${checksumThrow} #>`],
  ['hide mismatch throw in string', '"throw ignored"'],
  ['make mismatch throw unreachable', `if ($false) { ${checksumThrow} }`],
  ['return before mismatch throw', `return; ${checksumThrow}`],
  ['open archive before mismatch throw', `[IO.Compression.ZipFile]::OpenRead($archivePath); ${checksumThrow}`],
]) {
  test(`rejects structural checksum mutation: ${name}`, () => {
    assert(postgresProvision.includes(checksumThrow), 'Checksum mutation must target a real statement');
    assert.throws(() => assertPostgresChecksumTermination(postgresProvision.replace(checksumThrow, replacement)));
  });
}

test('checksum structural contract accepts terminating exit with non-code decoys removed', () => {
  assertPostgresChecksumTermination(postgresProvision.replace(checksumThrow,
    `# throw and [IO.Compression.ZipFile]::OpenRead are comments\n    <# { ignored } #>\n    exit 1`));
});

test('PowerShell mocked checksum mismatch terminates before archive access', t => {
  const archiveCall = '[IO.Compression.ZipFile]::OpenRead($archivePath)';
  assert(postgresProvision.includes(archiveCall), 'Mock must target the actual archive-opening expression');
  // Replace only the static archive call with an observable mock. All mismatch
  // control flow remains the real script; no download, files, or PG tools run.
  const source = postgresProvision.replace(archiveCall, '(Open-ProofArchive)');
  const harness = `
    $env:RUNNER_TEMP = [IO.Path]::GetTempPath()
    $env:SystemDrive = 'C:'
    $env:GITHUB_ENV = [IO.Path]::Combine([IO.Path]::GetTempPath(), 'github-env-mock')
    function Join-Path { param($Path, $ChildPath) 'proof-fixture' }
    function Get-Content {
      param($LiteralPath, [switch]$Raw)
      @{ major = 16; sha256 = ('a' * 64); url = 'https://get.enterprisedb.com/postgresql/postgresql-16.0-1-windows-x64-binaries.zip' } | ConvertTo-Json
    }
    function Test-Path { param($LiteralPath) $false }
    function New-Item { param($ItemType, $Path) }
    function Out-File {
      param([Parameter(ValueFromPipeline=$true)]$InputObject, $FilePath, [switch]$Append, $Encoding)
      process { [Console]::Out.WriteLine('contract:env') }
    }
    function Invoke-WebRequest {
      param([switch]$UseBasicParsing, $Uri, $OutFile)
      [Console]::Out.WriteLine('contract:download')
    }
    function Get-FileHash {
      param($LiteralPath, $Algorithm)
      [Console]::Out.WriteLine('contract:hash')
      [pscustomobject]@{ Hash = ('b' * 64) }
    }
    function Add-Type { param($AssemblyName) }
    function Open-ProofArchive {
      [Console]::Out.WriteLine('contract:archive')
      throw 'Archive must not open'
    }
    try {
      & ([scriptblock]::Create([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('${Buffer.from(source).toString('base64')}'))))
      exit 42
    } catch {
      if ($_.Exception.Message -eq 'PostgreSQL proof archive checksum mismatch') { exit 1 }
      exit 42
    }
  `;
  const result = spawnSync('pwsh', ['-NoLogo', '-NoProfile', '-NonInteractive', '-Command', harness], {
    encoding: 'utf8', timeout: 30_000,
  });
  if (result.error?.code === 'ENOENT') {
    t.skip('pwsh is unavailable; mocked PowerShell runtime contract requires PowerShell');
    return;
  }
  // Never include child output or values in diagnostics, even on a failing mock.
  assert(result.error === undefined, 'Mocked PowerShell contract must launch');
  assert(result.status === 1, 'Checksum mismatch must terminate the mocked PowerShell script');
  // The order on stdout pins that the proof-temp variable is published to
  // GITHUB_ENV before the archive is downloaded and hashed; no archive opens.
  assert(result.stdout.replaceAll('\r\n', '\n').trim() === 'contract:env\ncontract:download\ncontract:hash',
    'Variable publication must precede download and hashing without archive access');
});

test('Windows PowerShell service proof preserves both exits and projects only complete boot fields', t => {
  const script = workflows['ci.yml'].jobs['localcell-windows-native'].steps
    .find(step => step.name === windowsServiceStage).run;
  const bootFields = 'service_boot_identity ntstatus=0x00000000 length=32 guid_nonzero=true';
  const output = `    service_native_diagnostics_test.go:42: ${bootFields}\n`;
  const event = {Action: 'output', Test: 'TestNativeServiceLifecycle', Output: output};
  const fixture = [
    '{malformed JSON',
    JSON.stringify({...event, Output: 'unrelated output\n'}),
    JSON.stringify({...event, Output: output.replace(' guid_nonzero=true', '')}),
    JSON.stringify({...event, Output: output.replace('\n', ' extra\n')}),
    JSON.stringify({...event, Output: `${output}extra`}),
    JSON.stringify({...event, Output: `extra${output}`}),
    JSON.stringify({...event, Action: 'pass'}),
    JSON.stringify({...event, Test: 'TestOther'}),
    `${JSON.stringify(event)} trailing text`,
    JSON.stringify(event),
  ].join('\n');
  const temporary = mkdtempSync(join(root, '.lc-windows-workflow-test-'));
  try {
    mkdirSync(join(temporary, 'lc-pg16'));
    for (const [goExit, checkerExit] of [[0, 0], [1, 0], [0, 1], [1, 1]]) {
      // The actual workflow run text performs capture, projection, and exit
      // checks. Only go/node are mocked; neither native proof nor PostgreSQL runs.
      const harness = `
        $ErrorActionPreference = 'Stop'
        $env:RUNNER_TEMP = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('${Buffer.from(temporary).toString('base64')}'))
        function go {
          [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('${Buffer.from(fixture).toString('base64')}'))
          $global:LASTEXITCODE = ${goExit}
        }
        function node {
          Write-Output 'contract:checker'
          $global:LASTEXITCODE = ${checkerExit}
        }
        ${script}
      `;
      const result = spawnSync('pwsh', ['-NoLogo', '-NoProfile', '-NonInteractive', '-Command', harness], {
        encoding: 'utf8', timeout: 30_000,
      });
      if (result.error?.code === 'ENOENT') {
        t.skip('pwsh is unavailable; mocked PowerShell service proof runtime contract requires PowerShell');
        return;
      }
      assert(result.error === undefined, 'Mocked PowerShell service proof must launch');
      assert.equal(result.status, goExit || checkerExit ? 1 : 0,
        `Service proof native=${goExit} checker=${checkerExit}`);
      // Boolean checks prevent even synthetic raw event text reaching failure
      // diagnostics. Exact output rejects every malformed event and raw JSON leak.
      assert(result.stdout.replaceAll('\r\n', '\n') === `contract:checker\n${bootFields}\n`,
        'Checker always runs and projection emits only the three complete boot fields');
      assert(result.stderr === '', 'Rejected projection inputs produce no raw event diagnostics');
    }
  } finally {
    rmSync(temporary, {recursive: true, force: true});
  }
});

test('Windows PostgreSQL provisioning verifies a complete exact vendor pin and runtime before use', () => {
  const pin = JSON.parse(readFileSync(new URL('./ci-postgres16-windows.json', import.meta.url), 'utf8'));
  assert.deepEqual(Object.keys(pin).sort(), ['major', 'sha256', 'url']);
  assert.equal(pin.major, 16);
  // Boolean assertions keep the digest out of test diagnostics, even on failure.
  assert(/^[a-f0-9]{64}$/.test(pin.sha256), 'Owner must fill the verified PostgreSQL archive digest before gating');
  assert(/^https:\/\/get\.enterprisedb\.com\/postgresql\/postgresql-16\.[0-9]+-[0-9]+-windows-x64-binaries\.zip$/.test(pin.url),
    'An exact PostgreSQL sixteen x64 EDB binary ZIP must be pinned');
  assertPostgresProvisionContract(postgresProvision);
});

for (const [name, guard] of [
  ['drop the digest check', 'if ($actualDigest -cne $pin.sha256)'],
  ['drop the PostgreSQL major check', "$pin.major -ne 16"],
  ['drop executable major preflight', "$version -notmatch '\\(PostgreSQL\\) 16\\.[0-9]+'"],
  ['ignore executable native exit', '$LASTEXITCODE -ne 0'],
  ['remove extracted tree cleanup', 'Remove-Item -LiteralPath $proofRoot -Recurse -Force'],
  ['remove proof-temp directory cleanup', 'Remove-Item -LiteralPath $proofTemp -Recurse -Force'],
  ['drop proof-temp root selection', "$proofTemp = Join-Path $env:SystemDrive 'lc-pg16-tmp'"],
  ['drop runner temp facts print', "Write-ProofPathFact -Label 'runner_temp' -Path $env:RUNNER_TEMP"],
  ['drop chosen temp facts print', "Write-ProofPathFact -Label 'chosen' -Path $proofTemp"],
  ['drop already-exists refusal', "throw 'PostgreSQL proof temp directory already exists'"],
  ['drop ancestor fact line form', "[Console]::Error.WriteLine(\"proof_path_facts_ancestor label=$Label path=$ancestor reparse=$reparse\")"],
  ['drop fact-unavailable fallback', "[Console]::Error.WriteLine(\"proof_path_facts label=$Label unavailable\")"],
  ['drop proof-temp creation', 'New-Item -ItemType Directory -Path $proofTemp'],
  ['drop proof-temp env publication',
    '"WITSELF_LC_PROOF_TEMP=$proofTemp" | Out-File -FilePath $env:GITHUB_ENV -Append -Encoding utf8'],
  ['drop proof-temp cleanup-failed refusal', "throw 'PostgreSQL proof temp cleanup failed'"],
]) {
  test(`rejects PostgreSQL provisioning mutation: ${name}`, () => {
    assert(postgresProvision.includes(guard), 'Mutation must target a real guard');
    assert.throws(() => assertPostgresProvisionContract(postgresProvision.replace(guard, 'REMOVED')));
  });
}

test('rejects PostgreSQL provisioning mutation: smuggle a second GITHUB_ENV write', () => {
  const smuggled = postgresProvision.replace(
    '"WITSELF_LC_PROOF_TEMP=$proofTemp" | Out-File -FilePath $env:GITHUB_ENV -Append -Encoding utf8',
    '"WITSELF_LC_PROOF_TEMP=$proofTemp" | Out-File -FilePath $env:GITHUB_ENV -Append -Encoding utf8\n"OTHER=1" | Out-File -FilePath $env:GITHUB_ENV -Append -Encoding utf8');
  assert.throws(() => assertPostgresProvisionContract(smuggled));
});

// Evaluate only the small expression grammar used by deployment and concurrency.
// Never eval workflow source: mutation tests must not execute changed code.
function evaluateExpression(source, context) {
  const text = expression(source);
  const tokenPattern = /\s*(&&|\|\||==|!=|[()!]|'(?:[^']|'')*'|[A-Za-z_][A-Za-z0-9_.-]*)/gy;
  const tokens = [];
  let offset = 0;
  while (offset < text.length) {
    tokenPattern.lastIndex = offset;
    const match = tokenPattern.exec(text);
    assert(match, `Unsupported condition syntax near ${text.slice(offset)}`);
    tokens.push(match[1]);
    offset = tokenPattern.lastIndex;
  }
  let cursor = 0;
  const take = expected => {
    assert.equal(tokens[cursor++], expected, `Expected condition token ${expected}`);
  };
  const value = () => {
    const token = tokens[cursor++];
    assert(token !== undefined, 'Incomplete deployment condition');
    if (token === '(') {
      const result = or();
      take(')');
      return result;
    }
    if (token === '!') return !value();
    if (token.startsWith("'")) return token.slice(1, -1).replaceAll("''", "'");
    if (token === 'true' || token === 'false') return token === 'true';
    assert.match(token, /^[A-Za-z_][A-Za-z0-9_.-]*$/);
    return context[token];
  };
  const equal = () => {
    let left = value();
    if (['==', '!='].includes(tokens[cursor])) {
      const operator = tokens[cursor++];
      const right = value();
      // All equality operands here are strings; GitHub compares them without
      // case. A separate executed shell guard enforces the exact launch value.
      const same = typeof left === 'string' && typeof right === 'string'
        ? left.toLowerCase() === right.toLowerCase() : left === right;
      left = operator === '==' ? same : !same;
    }
    return left;
  };
  const and = () => {
    let left = equal();
    while (tokens[cursor] === '&&') {
      cursor++;
      const right = equal();
      left = left && right;
    }
    return left;
  };
  const or = () => {
    let left = and();
    while (tokens[cursor] === '||') {
      cursor++;
      const right = and();
      left = left || right;
    }
    return left;
  };
  const result = or();
  assert.equal(cursor, tokens.length, 'Unconsumed deployment condition');
  return result;
}

function assertCIConcurrency(ci) {
  assert.equal(ci.concurrency['cancel-in-progress'], true, 'New PR updates must cancel superseded checks');
  const group = context => {
    const template = ci.concurrency.group.match(/^([^$]*)\$\{\{([\s\S]+)\}\}$/);
    assert(template, 'Concurrency group must contain a supported expression');
    return template[1] + evaluateExpression(template[2], context);
  };
  const main = {'github.event_name': 'push', 'github.ref': 'refs/heads/main'};
  const pr = {'github.event_name': 'pull_request', 'github.ref': 'refs/pull/42/merge'};
  const firstMain = group({...main, 'github.run_id': '1001'});
  const nextMain = group({...main, 'github.run_id': '1002'});
  assert.notEqual(firstMain, nextMain, 'A docs or brochure main push must not cancel or queue behind earlier application CI');
  const firstPR = group({...pr, 'github.run_id': '1003'});
  assert.equal(firstPR, group({...pr, 'github.run_id': '1004'}), 'Updates to one PR must retain their cancellation group');
  assert.notEqual(firstPR, group({...pr, 'github.ref': 'refs/pull/43/merge', 'github.run_id': '1005'}), 'Different PRs must run independently');
  assert.notEqual(firstMain, firstPR, 'Main pushes and PRs must run independently');
}

function assertCaptureMixedJob(ci) {
  const label = 'capture mixed proof';
  const job = ci.jobs['go-capture-mixed'];
  assert(job, 'Missing capture mixed proof job');
  needs(job, ['changes'], label);
  assert.equal(expression(job.if), "needs.changes.outputs.application == 'true'");
  assert.equal(job['runs-on'], 'ubuntu-24.04');
  assert.equal(job['timeout-minutes'], 40);
  assert.deepEqual(job.permissions, {contents: 'read'});
  assert.deepEqual(job.services, ci.jobs['go-capture-principals'].services);
  assert.equal(job.env.GOTOOLCHAIN, 'local');
  assert.equal(job.env.WITSELF_TEST_DISPOSABLE_CLUSTER, '1');
  assert.equal(job.env.WITSELF_TEST_REQUIRE_DATABASE, '1');
  assert.equal(job.env.WITSELF_TEST_DATABASE_URL, ci.jobs['go-capture-principals'].env.WITSELF_TEST_DATABASE_URL);
  assert.equal(job.env.WITSELF_CAPTUREMIX_CURRENT_BIN_DIR, '${{ github.workspace }}/current/bin');
  assert.equal(job.env.WITSELF_CAPTUREMIX_PREDECESSOR_BIN_DIR, '${{ github.workspace }}/predecessor/bin');
  assert.equal(job.env.WITSELF_CAPTUREMIX_PREDECESSOR_COMMIT_FILE, '${{ github.workspace }}/predecessor/PREDECESSOR_COMMIT');
  const checkouts = job.steps.filter(step => step.uses?.startsWith('actions/checkout@'));
  assert.equal(checkouts.length, 2);
  const predecessor = checkouts.find(step => step.with?.path === 'predecessor');
  assert(predecessor, 'Predecessor checkout must have its own tree');
  const driverSource = readFileSync(join(root, 'internal/tools/capturemix/capturemix.go'), 'utf8');
  const pin = driverSource.match(/^const syncPredecessorCommit = "([a-f0-9]{40})"\r?$/m);
  assert(pin, 'Driver must retain one reviewed immutable predecessor constant');
  assert.equal(predecessor.with.ref, pin[1]);
  for (const checkout of checkouts) {
    assert.equal(checkout.uses, action(ci.jobs['go-store'], 'actions/checkout@', label).uses);
    assert.equal(checkout.with['persist-credentials'], false);
  }
  for (const prefix of ['actions/setup-go@', 'actions/setup-node@']) {
    assert.equal(action(job, prefix, label).uses, action(ci.jobs['go-store'], prefix, label).uses);
  }
  const priorBuild = job.steps.find(step => step.name === 'Build the predecessor with its own module and toolchain selection');
  assert.equal(priorBuild?.['working-directory'], 'predecessor');
  assert.match(priorBuild?.run ?? '', /git rev-parse HEAD > PREDECESSOR_COMMIT/);
  for (const command of ['server', 'worker']) {
    assert(priorBuild.run.includes(`go build -o bin/witself-${command} ./cmd/witself-${command}`));
    assert(job.steps.some(step => step.run?.includes(`go build -o current/bin/witself-${command} ./cmd/witself-${command}`)));
  }
  const identity = job.steps.find(step => step.name === 'Record private executable build identities');
  assert(identity?.run.includes('hashlib.sha256(binary.read_bytes()).hexdigest()'));
  assert.equal(identity.env?.WITSELF_CAPTUREMIX_ARTIFACT_DIR, '${{ runner.temp }}/capture-mixed-artifacts');
  assert(identity.run.includes("'build-identities.json'"));
  assert(identity.run.includes("'predecessor build identity recorded'"));
  assert(!identity.run.includes('print(records)'));
  const proof = job.steps.find(step => step.run?.includes("-run 'CaptureMix'"));
  assert.equal(proof?.shell, 'bash');
  assert.equal(proof.env?.WITSELF_CAPTUREMIX_ARTIFACT_DIR, '${{ runner.temp }}/capture-mixed-artifacts');
  assert.match(proof?.run ?? '', /go test -json \.\/internal\/store -run 'CaptureMix' -count=1 -timeout=25m/);
  assert.match(proof.run, /--diagnose --package github\.com\/witwave-ai\/witself\/internal\/store --require TestCaptureMixMatrix/);
  assert.match(proof.run, /if \(\( go_exit != 0 \|\| parser_exit != 0 \)\); then exit 1; fi/);
  assert(job.steps.indexOf(identity) < job.steps.indexOf(proof));
  const upload = action(job, 'actions/upload-artifact@', label);
  assert.equal(upload.uses, action(ci.jobs['go-store'], 'actions/upload-artifact@', label).uses);
  assert.equal(expression(upload.if), 'always()');
  assert.equal(upload.with.path, '${{ runner.temp }}/capture-mixed-artifacts');
  assert.equal(upload.with['if-no-files-found'], 'error');
  for (const step of job.steps) {
    assert.equal(step['continue-on-error'], undefined);
    if (step !== upload) assert.equal(step.if, undefined);
  }
  assert.equal(job['continue-on-error'], undefined);
  assert.equal(job.environment, undefined);
  assert(!JSON.stringify(job).includes('secrets.'));
}

// The shell command lines of a run block: continuations joined, runs of blanks
// made one, comments and empty lines dropped.
function commandLines(run) {
  return String(run ?? '').replace(/\\\r?\n[ \t]*/g, ' ').split(/\r?\n/)
    .map(line => line.replace(/[ \t]+/g, ' ').trim()).filter(line => line && !line.startsWith('#'));
}

function goRestTestStep(workflow, {job: id, step: name}) {
  const job = workflow.jobs[id];
  assert(job, `Missing non-store Go job: ${id}`);
  const steps = (job.steps ?? []).filter(step => step.name === name);
  assert.equal(steps.length, 1, `${id}: exactly one step ${name}`);
  return steps[0];
}

function goRestUpload(ci, id) {
  const uploads = (ci.jobs[id].steps ?? []).filter(step => step.uses?.startsWith('actions/upload-artifact@'));
  assert.equal(uploads.length, 1, `${id}: one coverage upload`);
  return uploads[0];
}

// Of a part's go test, the one filter is the pattern scripts/ci-localcell-tests.sh
// prints for the part of the matrix entry, out of as many parts as the matrix has.
function assertLocalcellPart(lines, words, label) {
  assert.deepEqual(lines.filter(line => /\bpart=/.test(line)), [localcellPartLine], `${label} takes its part only from the matrix`);
  const asks = lines.filter(line => line.includes('scripts/ci-localcell-tests.sh'));
  assert.equal(asks.length, 1, `${label} asks scripts/ci-localcell-tests.sh once`);
  const ask = /^pattern=\$\(bash scripts\/ci-localcell-tests\.sh ([^ |;&()`]+) ([^ |;&()`]+)\)$/.exec(asks[0]);
  assert(ask, `${label}: only a plain assignment of the pattern ends the step when its helper fails`);
  assert.equal(ask[1], '"$part"', `${label} asks for the tests of its own part`);
  assert.equal(ask[2], String(localcellParts.length), `${label} asks for one part of ${localcellParts.length}, the length of the matrix`);
  const filters = words.flatMap((word, index) => /^--?(?:test\.)?(?:run|skip|list)(?:=|$)/.test(word) ? [`${word} ${words[index + 1]}`] : []);
  assert.deepEqual(filters, [localcellFilter], `${label}: go test takes its filter only from the helper's pattern`);
}

function assertGoRestSide(ci, side) {
  const {job: id, step: name, mode, artifact, profile, strategy} = side;
  const job = ci.jobs[id];
  const step = goRestTestStep(ci, side);
  const label = `${id}: ${name}`;
  assert.equal(job['continue-on-error'], undefined, `${id}: the job cannot ignore a failure`);
  assert.equal(step.shell, 'bash', `${label} runs in bash, whose errexit and pipefail fail the step`);
  assert.equal(step.if, undefined, `${label} cannot be skipped`);
  assert.equal(step['continue-on-error'], undefined, `${label} cannot ignore a failure`);
  const lines = commandLines(step.run);
  assert(!lines.some(line => /\bgo list\b/.test(line)),
    `${label} lists no packages inline: scripts/ci-go-rest-packages.sh lists both sides, and an inline listing would test the Local Cell package twice`);
  const selections = lines.filter(line => line.includes('scripts/ci-go-rest-packages.sh'));
  assert.equal(selections.length, 1, `${label} selects its packages through scripts/ci-go-rest-packages.sh once`);
  assert(!/\|\||&&|;/.test(selections[0]), `${label}: a command list hides the helper's exit status`);
  assert(!/[|`]|\$\(|<\(/.test(selections[0]), `${label}: a pipeline or substitution hides the helper's exit status`);
  assert.equal(/ci-go-rest-packages\.sh (\S+)/.exec(selections[0])?.[1], mode, `${label} selects mode ${mode} of scripts/ci-go-rest-packages.sh`);
  const tests = lines.filter(line => /^go test\b/.test(line));
  assert.equal(tests.length, 1, `${label} runs one go test command`);
  const words = tests[0].split(' ').slice(2);
  const firstFlag = words.findIndex(word => word.startsWith('-'));
  assert.deepEqual(words.slice(0, firstFlag < 0 ? words.length : firstFlag), ['"${packages[@]}"'],
    `${label}: go test takes its packages only from the helper's list`);
  if (strategy) assertLocalcellPart(lines, words, label);
  else assert(!words.some(word => /^--?(?:test\.)?(?:run|skip|list)(?:=|$)/.test(word)), `${label}: go test filters no tests`);
  for (const flag of goRestFlags) assert(words.includes(flag), `${label}: go test passes ${flag}`);
  assert(words.includes(goRestProfile(profile)), `${label}: go test writes its coverage profile to $RUNNER_TEMP/${profile}.out`);
  assert.deepEqual(lines, [
    goRestSelection(mode),
    `mapfile -t packages < ${goRestList}`,
    ...strategy ? [localcellPartLine, localcellPatternLine] : [],
    ['go test "${packages[@]}"', ...strategy ? [localcellFilter] : [], ...goRestFlags, goRestProfile(profile)].join(' '),
    `go tool cover -func="$RUNNER_TEMP/${profile}.out"`,
  ], `${label} runs exactly the selection, the list, the tests and the coverage report`);
  for (const variable of goRestRequirements) assert.equal(step.env?.[variable], '1', `${label} sets ${variable}=1`);

  const upload = goRestUpload(ci, id);
  assert.equal(upload.with?.['if-no-files-found'], 'error', `${id}: the coverage upload fails on a missing profile`);
  assert.equal(upload.with?.name, artifact, `${id}: uploads its coverage as ${artifact}`);
  assert.equal(upload.with?.path, `\${{ runner.temp }}/${artifact}.out`, `${id}: uploads the profile its tests wrote`);
  assert.equal(upload.if, undefined, `${id}: the coverage upload cannot be skipped`);
  assert.equal(upload['continue-on-error'], undefined, `${id}: the coverage upload cannot ignore a failure`);
  assert(job.steps.indexOf(upload) > job.steps.indexOf(step), `${id}: uploads the profile after the tests`);
  return {job, step};
}

function assertGoRestSplit(sources) {
  const ci = sources['ci.yml'];
  for (const {job: id} of goRestSides) {
    assert(ci.jobs[id], `Missing non-store Go job: ${id}`);
    assert(list(ci.jobs.go?.needs).includes(id), `go: the required check needs ${id}`);
  }
  const artifacts = goRestSides.map(({job: id}) => goRestUpload(ci, id).with?.name);
  assert.equal(new Set(artifacts).size, artifacts.length, 'go-rest and go-rest-localcell upload their coverage under distinct artifact names');
  const [rest, localcell] = goRestSides.map(side => assertGoRestSide(ci, side));
  const id = 'go-rest-localcell';
  const words = ({step}) => commandLines(step.run).find(line => line.startsWith('go test ')).replace(/ -coverprofile=\S+/, '');
  assert.equal(words(localcell).replace(` ${localcellFilter}`, ''), words(rest),
    'go-rest and go-rest-localcell run go test with the same flags apart from the part\'s filter and the profile path');
  assert.deepEqual(localcell.step.env, rest.step.env, `${id}: the test step has go-rest's test environment`);
  assert(rest.job.services?.postgres, 'go-rest keeps its database service');
  assert.deepEqual(localcell.job.services, rest.job.services, `${id}: service block equals go-rest's`);
  assert.equal(expression(localcell.job.if), "needs.changes.outputs.application == 'true'", `${id}: runs on positive application classification only`);
  assert.equal(expression(localcell.job.if), expression(rest.job.if), `${id}: condition equals go-rest's`);
  assert.deepEqual(sorted(list(localcell.job.needs)), sorted(list(rest.job.needs)), `${id}: needs equal go-rest's`);
  assert.equal(localcell.job['runs-on'], rest.job['runs-on'], `${id}: runner label equals go-rest's`);
  assert.deepEqual(localcell.job.permissions, rest.job.permissions, `${id}: permissions equal go-rest's`);
  for (const key of ['env', 'timeout-minutes', 'container', 'defaults', 'environment', 'concurrency']) {
    assert.deepEqual(localcell.job[key], rest.job[key], `${id}: ${key} as in go-rest`);
  }
  assert.equal(rest.job.strategy, undefined, 'go-rest: one job, no matrix');
  assert.equal(localcell.job.strategy?.['fail-fast'], false, `${id}: a part that fails does not cancel the others`);
  assert.deepEqual(localcell.job.strategy.matrix?.part, localcellParts, `${id}: the matrix has each part from 1 to ${localcellParts.length} once`);
  assert.deepEqual(localcell.job.strategy, localcellStrategy, `${id}: the strategy is the parts and no more`);
  for (const prefix of ['actions/checkout@', 'actions/setup-go@', 'actions/setup-node@']) {
    assert.deepEqual(action(localcell.job, prefix, id), action(rest.job, prefix, 'go-rest'), `${id}: ${prefix} pinned and configured as in go-rest`);
  }
  const shape = step => step.name ?? step.uses?.replace(/@.*/, '');
  assert.deepEqual(localcell.job.steps.map(shape),
    ['actions/checkout', 'actions/setup-go', 'actions/setup-node', 'build', 'test Local Cell package', 'Upload Go Local Cell coverage'],
    `${id}: steps are checkout, Go, Node, build, the test and the upload`);
  // The package's tests build ./cmd/witself and other commands with
  // GOPROXY=off; go-rest's earlier steps leave every module in the cache.
  const builds = rest.job.steps.filter(step => step.name === 'build');
  assert.equal(builds.length, 1, 'go-rest has one build step');
  assert.deepEqual(localcell.job.steps[3], builds[0], `${id}: builds as go-rest does before its tests, which build commands offline`);
  for (const step of localcell.job.steps) {
    assert.equal(step.if, undefined, `${id}: ${shape(step)} cannot be skipped`);
    assert.equal(step['continue-on-error'], undefined, `${id}: ${shape(step)} cannot ignore a failure`);
  }

  for (const [helper, command] of [['package', goRestSelfTest], ['test', localcellSelfTest]]) {
    const selfTests = Object.entries(ci.jobs).flatMap(([job, {steps = []}]) =>
      steps.filter(step => step.run === command).map(step => ({job, step})));
    assert.deepEqual(selfTests.map(({job}) => job), ['helm-full'], `ci.yml runs the ${helper} helper's self-test once, in helm-full`);
    assert.equal(selfTests[0].step.if, undefined, `the ${helper} helper's self-test cannot be skipped`);
    assert.equal(selfTests[0].step['continue-on-error'], undefined, `the ${helper} helper's self-test cannot ignore a failure`);
  }

  assertReleaseGoRestSplit(sources);
}

// Release runs CI's two non-store jobs on the tagged commit. A side's test step
// may differ from CI's only in its comments. Release classifies no changes, so
// its two jobs neither wait for the classifier nor carry its condition.
function assertReleaseGoRestSplit(sources) {
  const ci = sources['ci.yml'];
  const release = sources['release.yml'];
  const commands = step => step.run === undefined ? step : {...step, run: commandLines(step.run)};
  const goTest = step => commandLines(step.run).filter(line => /^go test\b/.test(line));
  for (const key of ['env', 'defaults']) assert.deepEqual(release[key], ci[key], `release.yml: the workflow's ${key} is that of ci.yml`);
  for (const side of goRestSides) {
    const {job: id, step: name, mode} = side;
    const label = `release.yml ${id}`;
    const job = release.jobs[id];
    assert(job, `Missing non-store Go job in release.yml: ${id}`);
    const step = goRestTestStep(release, side);
    const ciStep = goRestTestStep(ci, side);
    assert.deepEqual(commandLines(step.run).filter(line => /\bgo list\b|ci-go-rest-packages\.sh/.test(line)), [goRestSelection(mode)],
      `${label}: ${name} lists its packages only through scripts/ci-go-rest-packages.sh ${mode}`);
    assert.deepEqual(goTest(step), goTest(ciStep), `${label}: ${name} runs go test with the flags of ci.yml`);
    assert.deepEqual(step.env, ciStep.env, `${label}: ${name} has the environment of ci.yml`);
    assert.deepEqual(commands(step), commands(ciStep), `${label}: ${name} is the step of ci.yml, comments apart`);
    assert.deepEqual(goRestUpload(release, id), goRestUpload(ci, id), `${label}: uploads its coverage as ci.yml does`);
    const {needs: _needs, if: _condition, steps: _steps, ...settings} = ci.jobs[id];
    const {steps: _releaseSteps, ...releaseSettings} = job;
    assert.deepEqual(releaseSettings, settings,
      `${label}: the job has the runner, matrix, service and permissions of ci.yml, waits for no job and has no condition`);
  }
  const split = 'go-rest-localcell';
  assert.deepEqual(release.jobs[split].steps.map(commands), ci.jobs[split].steps.map(commands),
    `release.yml ${split}: the steps are those of ci.yml, comments apart`);
  // CI's lint step also lints for Windows; every other step of go-rest is CI's.
  const shared = workflow => workflow.jobs['go-rest'].steps.filter(step => step.name !== 'golangci-lint').map(commands);
  assert.deepEqual(shared(release), shared(ci), 'release.yml go-rest: the steps but golangci-lint are those of ci.yml, comments apart');

  // `go` is what the publishing jobs wait for.
  const gate = release.jobs.go;
  for (const id of Object.keys(releaseGoGates)) assert(list(gate.needs).includes(id), `release.yml go: needs ${id}`);
  needs(gate, Object.keys(releaseGoGates), 'release.yml go');
  assert.equal(gate['continue-on-error'], undefined, 'release.yml go: the job cannot ignore a failure');
  assert.equal(gate.steps.length, 1, 'release.yml go: one step');
  const [check] = gate.steps;
  assert.equal(check.if, undefined, 'release.yml go: the check of the results cannot be skipped');
  assert.equal(check['continue-on-error'], undefined, 'release.yml go: the check of the results cannot ignore a failure');
  assert.equal(expression(gate.if), 'always()', 'release.yml go: reports when a gate did not succeed');
  assert.deepEqual(sorted(Object.keys(check)), ['env', 'name', 'run'], 'release.yml go: the check runs in the default shell, whose exit fails the job');
  const lines = commandLines(check.run);
  const loop = /^for result in (.*); do$/.exec(lines[0])?.[1].split(' ') ?? [];
  for (const [id, variable] of Object.entries(releaseGoGates)) {
    assert.equal(check.env?.[variable], `\${{ needs.${id}.result }}`, `release.yml go: ${variable} is the result of ${id}`);
    assert(loop.includes(`"$${variable}"`), `release.yml go: the loop tests the result of ${id}`);
  }
  assert.deepEqual(lines.slice(1), ['if [ "$result" != success ]; then',
    'echo "A required Go gate did not succeed: $result" >&2', 'exit 1', 'fi', 'done'],
    'release.yml go: a result other than success fails the check');

  // A status function in a publishing job's condition would run it past a failed gate.
  const {goreleaser, 'promote-latest': promote} = release.jobs;
  assert(list(goreleaser.needs).includes('go') && goreleaser.if === undefined, 'release.yml goreleaser: waits for go and has no condition');
  assert(isDeepStrictEqual(list(promote.needs), ['goreleaser']) && expression(promote.if) === "github.event_name == 'push'",
    'release.yml promote-latest: waits for goreleaser and has no status function in its condition');
}

function assertWorkflowContracts(sources) {
  const ci = sources['ci.yml'];
  const reusable = sources['product-site-checks.yml'];
  const publication = sources['product-site.yml'];
  assert.deepEqual(Object.keys(ci.on).sort(), ['pull_request', 'push']);
  assert.deepEqual(ci.on.push, {branches: ['main']}, 'CI main push cannot have a path filter');
  assert.equal(ci.on.pull_request, null, 'CI PR cannot have a path filter');
  assert.deepEqual(ci.permissions, {contents: 'read'});
  assertCIConcurrency(ci);
  assertClassifier(ci.jobs.changes, ['apple', 'apple_only', 'application', 'docs', 'docs_index', 'docs_only', 'website', 'website_only'], 'ci changes');
  assertMergeRefLookup(ci);
  assertWebsiteCall(ci.jobs.website, 'ci website');
  assertDocsJob(ci.jobs.docs);
  assertAppleJob(ci.jobs.apple);
  // Style and strict audit of the rendered formulae do not depend on the processor; the job stays on
  // macOS, on the pinned pool that hands out runners (the floating arm64 label left it unacquired).
  assert.equal(ci.jobs['homebrew-formula-full']?.['runs-on'], 'macos-15-intel', 'homebrew-formula-full: Homebrew audit runs on pinned Intel macOS');
  assertOneMacosArm64Runner(sources);
  assertLocalcellWindowsUnitJob(ci);
  assertLocalcellWindowsNativeJob(ci);
  assertClientWindowsJob(ci);
  assertLocalcellUnixJob(ci);
  assertMacosArm64Job(ci);
  assertCaptureMixedJob(ci);
  assertGoRestSplit(sources);
  assertStoreSteps(sources);

  for (const [id, dependencies] of Object.entries(wrapperDependencies)) {
    const job = ci.jobs[id];
    assert(job, `Missing required wrapper: ${id}`);
    assert.equal(expression(job.if), 'always()', `${id}: required check must report despite failed or skipped dependencies`);
    needs(job, ['changes', 'website', 'docs', 'apple', ...dependencies], id);
    assert.equal(job['continue-on-error'], undefined, `${id}: required gate cannot ignore failure`);
    const guard = job.steps.filter(step => step.run === 'node scripts/ci-product-gate.mjs');
    assert.equal(guard.length, 1, `${id}: strict helper runs exactly once`);
    assert.deepEqual(guard[0].env, {NEEDS_JSON: '${{ toJSON(needs) }}'}, `${id}: forward complete dependency results`);
    assert.equal(guard[0].if, undefined, `${id}: strict helper cannot be skipped`);
    assert.equal(guard[0]['continue-on-error'], undefined);
    assert.equal(action(job, 'actions/checkout@', id).with['persist-credentials'], false);
    assert.equal(action(job, 'actions/setup-node@', id).with['node-version'], 22);
    if (id === 'avatar-renderer-portability') {
      assert.equal(job.name, 'avatar-renderer-portability (${{ matrix.check }})');
      assert.equal(job['runs-on'], '${{ matrix.runner }}');
      assert.deepEqual(job.strategy.matrix.include, checkNames.map(check => ({check, runner: 'ubuntu-24.04'})));
    } else {
      assert.equal(job.name ?? id, id, `${id}: frozen required check name`);
      assert.equal(job['runs-on'], 'ubuntu-24.04');
    }
  }
  for (const id of fullJobs) {
    const job = ci.jobs[id];
    assert(job, `Missing application gate: ${id}`);
    assert.equal(job['continue-on-error'], undefined, `${id}: application failure remains blocking`);
    if (id === 'provider-contract-evidence') {
      needs(job, ['changes', 'provider-integration-contract', 'macos-arm64-native'], id);
      assert.equal(expression(job.if), "always() && needs.changes.outputs.application == 'true'");
      // Both results are required before any provider cell is downloaded.
      assert.deepEqual(job.steps[0], {
        name: 'Require every native provider job',
        env: {NATIVE_RESULT: '${{ needs.provider-integration-contract.result }}'},
        run: 'test "$NATIVE_RESULT" = success',
      }, `${id}: first requires every native provider job`);
      assert.deepEqual(job.steps[1], {
        name: 'Require the macOS arm64 provider job',
        env: {MACOS_ARM64_RESULT: '${{ needs.macos-arm64-native.result }}'},
        run: 'test "$MACOS_ARM64_RESULT" = success',
      }, `${id}: then requires the macOS arm64 job, with no other outcome accepted`);
    } else {
      needs(job, ['changes'], id);
      assert.equal(expression(job.if), "needs.changes.outputs.application == 'true'", `${id}: positive application classification only`);
    }
  }
  assert.deepEqual(ci.jobs['avatar-renderer-portability-full'].strategy.matrix.include, [
    {check: 'ubuntu-latest', runner: 'ubuntu-24.04'},
    {check: 'ubuntu-24.04-arm', runner: 'ubuntu-24.04-arm'},
  ], 'Full renderer gates retain both architectures');

  assert.deepEqual(Object.keys(reusable.on), ['workflow_call']);
  assert.deepEqual(reusable.permissions, {contents: 'read'});
  assert.deepEqual(Object.keys(reusable.jobs), ['validate']);
  assert(!JSON.stringify(reusable).includes('secrets.'), 'Reusable validation never receives deployment secrets');
  assert.equal(reusable.jobs.validate.environment, undefined, 'Validation does not enter a deployment environment');
  const checks = reusable.jobs.validate.steps.filter(step => step.run === 'make check-product-site');
  assert.equal(checks.length, 1, 'Local and CI website checks share one command');
  assert.equal(checks[0].if, undefined);
  assert.equal(checks[0]['continue-on-error'], undefined);
  assert.equal(reusable.jobs.validate['continue-on-error'], undefined);

  assert.deepEqual(Object.keys(publication.on).sort(), ['push', 'workflow_dispatch']);
  assert.deepEqual(publication.on.push, {branches: ['main']}, 'Publication uses complete comparisons, not truncated workflow path filtering');
  assert.equal(publication.on.workflow_dispatch.inputs.publish.type, 'boolean');
  assert.equal(publication.on.workflow_dispatch.inputs.publish.default, false);
  assert.equal(publication.concurrency['cancel-in-progress'], false, 'Do not interrupt an in-flight deployment');
  assert.deepEqual(publication.permissions, {contents: 'read'});
  assertClassifier(publication.jobs.changes, ['website', 'website_only'], 'publication changes');
  assertWebsiteCall(publication.jobs.validate, 'publication validation');
  const deploy = publication.jobs.deploy;
  needs(deploy, ['changes', 'validate'], 'deployment');
  assert.equal(deploy.environment.name, 'product-site');
  assert.equal(deploy['continue-on-error'], undefined);
  for (const event of ['push', 'workflow_dispatch', 'pull_request', 'unknown']) {
    for (const ref of ['refs/heads/main', 'refs/heads/other']) {
      for (const enabled of ['true', 'false', '']) {
        for (const validation of ['success', 'failure', 'skipped', 'cancelled']) {
          for (const websiteOnly of ['true', 'false', '']) {
            for (const publish of [true, false]) {
              const context = {
                'github.event_name': event, 'github.ref': ref,
                'vars.WITSELF_PRODUCT_PUBLISH_ENABLED': enabled,
                'needs.validate.result': validation,
                'needs.changes.outputs.website_only': websiteOnly,
                'inputs.publish': publish,
              };
              const expected = ref === 'refs/heads/main' && enabled === 'true' && validation === 'success' &&
                ((event === 'push' && websiteOnly === 'true') || (event === 'workflow_dispatch' && publish));
              assert.equal(evaluateExpression(deploy.if, context), expected, `Deployment fence: ${JSON.stringify(context)}`);
            }
          }
        }
      }
    }
  }
  const launch = deploy.steps.find(step => step.name === 'Require the exact launch ref and hold value');
  assert(launch, 'Deployment must enforce exact launch settings in shell');
  assert.deepEqual(launch.env, {LAUNCH_ENABLED: '${{ vars.WITSELF_PRODUCT_PUBLISH_ENABLED }}'});
  assert.equal(launch.run.trim(), 'test "$GITHUB_REF" = refs/heads/main\ntest "$LAUNCH_ENABLED" = true');
  assert.equal(launch.if, undefined);
  const publishIndex = deploy.steps.findIndex(step => step.name === 'Deploy static assets to Cloudflare');
  const currentMainIndex = deploy.steps.findIndex(step => step.name === 'Require the current main commit before publication');
  assert.equal(currentMainIndex, publishIndex - 1, 'Reject superseded queued main commits immediately before deployment');
  const currentMain = deploy.steps[currentMainIndex];
  assert(currentMain.run.includes('gh api "repos/$GITHUB_REPOSITORY/git/ref/heads/main" --jq .object.sha'));
  assert(currentMain.run.includes('test "$current_main" = "$GITHUB_SHA"'));
  assert.equal(currentMain.if, undefined);
  assert.equal(currentMain['continue-on-error'], undefined);
}

test('documentation and website lanes preserve required checks, application gates, and deployment boundaries', () => {
  assertWorkflowContracts(workflows);
});

// The guard's own text runs here in small trees below the temporary directory.
// It reads this repository's index with the tree as its work tree, so go.mod and
// cmd/witself/main.go are tracked. go.sum and cmd/witself-server/main.go are too:
// a tree has either one only where a case puts another kind of entry there. No
// other path in a tree is tracked.
const guardLeftover = {'dist/config.yaml': '', 'dist/witself_darwin_arm64/witself': ''};
const guardSource = 'workspace guard: FAIL: an untracked path is Go or assembly source\n';
const guardLink = 'workspace guard: FAIL: an untracked path is a symbolic link\n';
const guardKind = 'workspace guard: FAIL: a tracked path is not a regular file\n';
const guardList = 'workspace guard: FAIL: cannot list the tracked files\n';
for (const [name, {files = {}, links = {}, unreadable, git, gitDirectory}, expected] of [
  ['passes tracked files and the archive build', {}, 'workspace guard: PASS\n'],
  ['passes names that no walk opens', {files: {
    'dist/probe_test.go': '', 'dist/probe.go.txt': '', 'dist/probe.go\n': '', 'dist/probe.GO': '', 'dist/tree.go/notes': '', '.git/probe.go': '',
  }}, 'workspace guard: PASS\n'],
  ['refuses an ignored Go source', {files: {'dist/probe.go': ''}}, guardSource],
  ['refuses an untracked Go source beside tracked ones', {files: {'cmd/witself/probe.go': ''}}, guardSource],
  ['refuses an assembly source', {files: {'dist/probe.s': ''}}, guardSource],
  ['refuses a source below spaces and line breaks', {files: {'dist/a b\n c/ probe\n.go': ''}}, guardSource],
  ['refuses a source where only one walk looks', {files: {'internal/testdata/.hidden/probe.go': ''}}, guardSource],
  ['refuses a link to a file', {links: {'dist/notes': '../go.mod'}}, guardLink],
  ['refuses a link to a directory without following it', {links: {'dist/tree': '..'}}, guardLink],
  ['refuses a broken link', {links: {'dist/notes': 'missing'}}, guardLink],
  ['refuses a directory at a tracked file and the source below it', {files: {'cmd/witself-server/main.go/probe.go': ''}}, guardKind],
  ['refuses a link to a file at a tracked file', {links: {'go.sum': 'go.mod'}}, guardKind],
  ['refuses a broken link at a tracked file', {links: {'go.sum': 'missing'}}, guardKind],
  ['refuses a directory that it cannot read', {files: {'dist/private/inner/notes': ''}, unreadable: 'dist/private/inner'}, 'workspace guard: FAIL: cannot read the whole workspace\n'],
  ['refuses when git fails', {gitDirectory: 'missing'}, guardList],
  ['refuses when git warns and succeeds', {git: "#!/bin/bash\nprintf 'go.mod\\0cmd/witself/main.go\\0'\nprintf 'warning\\n' >&2\n"}, guardList],
  ['refuses a list whose last name has no terminator', {git: "#!/bin/bash\nprintf 'go.mod\\0cmd/witself/main.go'\n"}, guardList],
  ['refuses a list with an empty name', {git: "#!/bin/bash\nprintf 'go.mod\\0\\0cmd/witself/main.go\\0'\n"}, guardList],
]) {
  test(`workspace guard ${name}`, () => {
    const temporary = mkdtempSync(join(tmpdir(), 'witself-workspace-guard-'));
    const tree = join(temporary, 'tree');
    const closed = unreadable && join(tree, unreadable);
    try {
      for (const [path, text] of Object.entries({'go.mod': '', 'cmd/witself/main.go': '', ...guardLeftover, ...files})) {
        mkdirSync(dirname(join(tree, path)), {recursive: true});
        writeFileSync(join(tree, path), text);
      }
      for (const [path, target] of Object.entries(links)) symlinkSync(target, join(tree, path));
      const commands = join(temporary, 'commands');
      mkdirSync(commands);
      if (git) writeFileSync(join(commands, 'git'), git, {mode: 0o755});
      if (closed) {
        chmodSync(closed, 0);
        assert.throws(() => readdirSync(closed), {code: 'EACCES'}, 'this case needs a user that file modes bind');
      }
      const directory = gitDirectory ? join(temporary, gitDirectory)
        : execFileSync('git', ['-C', root, 'rev-parse', '--absolute-git-dir'], {encoding: 'utf8'}).trim();
      const guard = stepNamed(workflows['ci.yml'].jobs['macos-arm64-native'], macosGuard.name);
      const result = spawnSync('bash', ['--noprofile', '--norc', '-e', '-o', 'pipefail', '-c', guard.run], {
        cwd: tree, encoding: 'utf8', timeout: 20_000,
        env: {PATH: [commands, dirname(process.execPath), process.env.PATH].join(':'), HOME: temporary, TMPDIR: temporary,
          GIT_DIR: directory, GIT_WORK_TREE: tree, GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null'},
      });
      assert.equal(result.error, undefined, 'the guard must run');
      assert.deepEqual([result.stdout, result.stderr], [expected, ''], `the workspace guard ${name}`);
      assert.equal(result.status, expected.includes('FAIL') ? 1 : 0, `the workspace guard ${name}: exit status`);
    } finally {
      if (closed && existsSync(closed)) chmodSync(closed, 0o700);
      rmSync(temporary, {recursive: true, force: true});
    }
  });
}

test('merge-ref shell accepts only lowercase commit SHAs and tolerates unavailable API results', () => {
  const temporary = mkdtempSync(join(root, '.merge-ref-test-'));
  try {
    const lookup = workflows['ci.yml'].jobs.changes.steps.find(step => step.id === 'merge-ref');
    const command = lookup.run
      .replace('${{ github.repository }}', 'owner/repository')
      .replace('${{ github.event.pull_request.number }}', '42');
    const mock = 'gh() { printf \'%s\\n\' "$LOOKUP_RESULT"; return "$LOOKUP_STATUS"; }\n';
    const sha = 'a'.repeat(40);
    for (const [name, value, status, expected] of [
      ['valid commit', sha, 0, sha],
      ['empty result', '', 0, ''],
      ['null result', 'null', 0, ''],
      ['short commit', 'a'.repeat(39), 0, ''],
      ['uppercase commit', 'A'.repeat(40), 0, ''],
      ['non-hex commit', 'g'.repeat(40), 0, ''],
      ['extra output', `${sha}\nunexpected`, 0, ''],
      ['API error', '', 1, ''],
      ['API error with output', sha, 1, ''],
    ]) {
      const output = join(temporary, 'output');
      writeFileSync(output, '');
      const result = spawnSync('bash', ['--noprofile', '--norc', '-e', '-o', 'pipefail', '-c', mock + command], {
        encoding: 'utf8',
        env: {GITHUB_OUTPUT: output, LOOKUP_RESULT: value, LOOKUP_STATUS: String(status)},
      });
      assert.equal(result.status, 0, `${name}: lookup never blocks classification`);
      assert.equal(readFileSync(output, 'utf8'), `merge_sha=${expected}\n`, `${name}: exact validated output`);
    }
  } finally {
    rmSync(temporary, {recursive: true, force: true});
  }
});

test('main push runs remain independent while newer updates cancel only their own PR checks', () => {
  assertCIConcurrency(workflows['ci.yml']);
});

test('each Windows job blocks go on failure and all skip brochure-only and docs-only changes', () => {
  const windowsJobs = ['localcell-windows', 'localcell-windows-native', 'client-windows'];
  for (const [path, application] of [
    ['web/product/content.mjs', false],
    ['docs/research/local-cell/implementation-plan.md', false],
    ['apps/apple/WitSelf/WitSelfApp.swift', false],
    ['.github/workflows/ci.yml', true],
    ['scripts/ci-go-test-json-check.mjs', true],
  ]) {
    const scope = classifyChanges([{
      path, status: 'M', oldMode: '100644', newMode: '100644',
      oldOID: 'a'.repeat(40), newOID: 'b'.repeat(40),
    }]);
    assert.equal(scope.application, application, path);
    const outputs = Object.fromEntries(Object.entries(scope).filter(([key]) => key !== 'reason').map(([key, value]) => [key, String(value)]));
    const results = {
      changes: {result: 'success', outputs},
      docs: {result: scope.docs ? 'success' : 'skipped'},
      website: {result: scope.website ? 'success' : 'skipped'},
      apple: {result: scope.apple ? 'success' : 'skipped'},
      ...Object.fromEntries(wrapperDependencies.go.map(id => [id, {result: application ? 'success' : 'skipped'}])),
    };
    assert.doesNotThrow(() => assertGate(results), path);
    for (const id of windowsJobs) {
      const job = workflows['ci.yml'].jobs[id];
      assert.equal(evaluateExpression(job.if, {'needs.changes.outputs.application': String(scope.application)}), application, `${path}: ${id}`);
      for (const result of application ? ['failure', 'cancelled', 'skipped', undefined] : ['success', 'failure']) {
        assert.throws(() => assertGate({...results, [id]: {result}}), `${path}: ${id} ${result}`);
      }
    }
  }
});

test('either non-store Go job blocks go on failure and both skip brochure-only and docs-only changes', () => {
  for (const [path, application] of [
    ['web/product/content.mjs', false],
    ['docs/research/local-cell/implementation-plan.md', false],
    ['apps/apple/WitSelf/WitSelfApp.swift', false],
    ['.github/workflows/ci.yml', true],
    ['scripts/ci-go-rest-packages.sh', true],
    ['scripts/ci-localcell-tests.sh', true],
    ['internal/localcell/checkpoint.go', true],
  ]) {
    const scope = classifyChanges([{
      path, status: 'M', oldMode: '100644', newMode: '100644',
      oldOID: 'a'.repeat(40), newOID: 'b'.repeat(40),
    }]);
    assert.equal(scope.application, application, path);
    const outputs = Object.fromEntries(Object.entries(scope).filter(([key]) => key !== 'reason').map(([key, value]) => [key, String(value)]));
    const results = {
      changes: {result: 'success', outputs},
      docs: {result: scope.docs ? 'success' : 'skipped'},
      website: {result: scope.website ? 'success' : 'skipped'},
      apple: {result: scope.apple ? 'success' : 'skipped'},
      ...Object.fromEntries(wrapperDependencies.go.map(id => [id, {result: application ? 'success' : 'skipped'}])),
    };
    assert.doesNotThrow(() => assertGate(results), path);
    for (const {job: id} of goRestSides) {
      const job = workflows['ci.yml'].jobs[id];
      assert.equal(evaluateExpression(job.if, {'needs.changes.outputs.application': String(scope.application)}), application, `${path}: ${id}`);
      for (const result of application ? ['failure', 'cancelled', 'skipped', undefined] : ['success', 'failure']) {
        assert.throws(() => assertGate({...results, [id]: {result}}), `${path}: ${id} ${result}`);
      }
    }
  }
});

for (const id of ['localcell-unix', 'macos-arm64-native']) test(`native ${id} failures block go while brochure-only and docs-only changes skip it`, () => {
  const job = workflows['ci.yml'].jobs[id];
  for (const [path, application] of [
    ['web/product/content.mjs', false],
    ['docs/research/local-cell/implementation-plan.md', false],
    ['apps/apple/WitSelf/WitSelfApp.swift', false],
    ['.github/workflows/ci.yml', true],
    ['scripts/ci-postgres16-unix.sh', true],
    ['scripts/ci-postgres16-unix.json', true],
  ]) {
    const scope = classifyChanges([{
      path, status: 'M', oldMode: '100644', newMode: '100644',
      oldOID: 'a'.repeat(40), newOID: 'b'.repeat(40),
    }]);
    assert.equal(scope.application, application, path);
    assert.equal(evaluateExpression(job.if, {'needs.changes.outputs.application': String(scope.application)}), application, path);
    const outputs = Object.fromEntries(Object.entries(scope).filter(([key]) => key !== 'reason').map(([key, value]) => [key, String(value)]));
    const results = {
      changes: {result: 'success', outputs},
      docs: {result: scope.docs ? 'success' : 'skipped'},
      website: {result: scope.website ? 'success' : 'skipped'},
      apple: {result: scope.apple ? 'success' : 'skipped'},
      ...Object.fromEntries(wrapperDependencies.go.map(id => [id, {result: application ? 'success' : 'skipped'}])),
    };
    assert.doesNotThrow(() => assertGate(results), path);
    for (const result of application ? ['failure', 'cancelled', 'skipped', undefined] : ['success', 'failure']) {
      assert.throws(() => assertGate({...results, [id]: {result}}), {message: new RegExp(`Application gate did not match its scope: ${id}(?:\\n|$)`)}, `${path}: ${id} ${result}`);
    }
  }
});

test('classified docs, mixed, and checker changes preserve every required wrapper and publication fence', () => {
  const research = 'docs/research/local-cell/notes.md';
  const app = 'apps/apple/WitSelf/WitSelfApp.swift';
  const none = {apple: false, apple_only: false};
  const cases = [
    {paths: [research], application: false, docs: true, docs_index: false, docs_only: true, website: false, website_only: false, ...none},
    {paths: ['docs/README.md'], application: false, docs: true, docs_index: true, docs_only: true, website: false, website_only: false, ...none},
    {paths: [research, 'web/product/content.mjs'], application: true, docs: true, docs_index: false, docs_only: false, website: true, website_only: false, ...none},
    {paths: [research, 'internal/store/transcripts.go'], application: true, docs: true, docs_index: false, docs_only: false, website: false, website_only: false, ...none},
    {paths: ['web/product/content.mjs'], application: false, docs: false, docs_index: false, docs_only: false, website: true, website_only: true, ...none},
    ...['scripts/check-docs.mjs', 'scripts/run-docs-check.mjs'].map(path => ({
      paths: [path], application: true, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, ...none,
    })),
    // The app's own check scripts are product files, and a change of them also runs the app's checks.
    ...['scripts/check-apple.sh', 'scripts/test-check-apple.sh'].map(path => ({
      paths: [path], application: true, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: false,
    })),
    {paths: ['docs/README.md', '.github/workflows/ci.yml'], application: true, docs: true, docs_index: true, docs_only: false, website: true, website_only: false, ...none},
    // The app alone takes its own lane. With anything else, or with a kind of file the lane
    // does not name, every application gate runs and the app is validated as well.
    {paths: [app], application: false, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: true},
    {paths: [app, 'apps/apple/ci_scripts/release.py'], application: false, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: true},
    {paths: [app, 'internal/store/transcripts.go'], application: true, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: false},
    {paths: [app, 'web/product/content.mjs'], application: true, docs: false, docs_index: false, docs_only: false, website: true, website_only: false, apple: true, apple_only: false},
    {paths: [app, research], application: true, docs: true, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: false},
    {paths: ['apps/apple/Makefile'], application: true, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: false},
    {paths: ['apps/apple/tools/main.go'], application: true, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: false},
  ];
  for (const {paths, ...expected} of cases) {
    const {reason, ...scope} = classifyChanges(paths.map(path => ({
      path, status: 'M', oldMode: '100644', newMode: '100644',
      oldOID: 'a'.repeat(40), newOID: 'b'.repeat(40),
    })));
    assert.deepEqual(scope, expected, paths.join(', '));
    const outputs = Object.fromEntries(Object.entries(scope).map(([key, flag]) => [key, String(flag)]));
    const context = Object.fromEntries(Object.entries(outputs).map(([key, flag]) => [`needs.changes.outputs.${key}`, flag]));
    assert.equal(evaluateExpression(workflows['ci.yml'].jobs.docs.if, context), scope.docs);
    assert.equal(evaluateExpression(workflows['ci.yml'].jobs.website.if, context), scope.website);
    assert.equal(evaluateExpression(workflows['ci.yml'].jobs.apple.if, context), scope.apple, `${paths}: app validation`);
    for (const id of fullJobs) {
      assert.equal(evaluateExpression(expression(workflows['ci.yml'].jobs[id].if).replace(/^always\(\) && /, ''), context), scope.application, `${paths}: ${id}`);
    }
    for (const [id, dependencies] of Object.entries(wrapperDependencies)) {
      const results = {
        changes: {result: 'success', outputs},
        docs: {result: scope.docs ? 'success' : 'skipped'},
        website: {result: scope.website ? 'success' : 'skipped'},
        apple: {result: scope.apple ? 'success' : 'skipped'},
        ...Object.fromEntries(dependencies.map(name => [name, {result: scope.application ? 'success' : 'skipped'}])),
      };
      assert.equal(assertGate(results),
        scope.docs_only ? 'docs-only' : scope.website_only ? 'brochure-only' : scope.apple_only ? 'app-only' : 'application', `${paths}: ${id}`);
      for (const status of ['failure', 'cancelled', undefined]) {
        assert.throws(() => assertGate({...results, docs: {result: status}}), `${paths}: ${id} cannot hide documentation ${status}`);
        assert.throws(() => assertGate({...results, apple: {result: status}}), `${paths}: ${id} cannot hide app validation ${status}`);
      }
      assert.throws(() => assertGate({...results, apple: {result: scope.apple ? 'skipped' : 'success'}}),
        {message: /WitSelf app validation did not match its scope/}, `${paths}: ${id} app validation must match its scope`);
      for (const name of ['docs', 'apple']) assert.throws(() => {
        const missing = {...results};
        delete missing[name];
        assertGate(missing);
      }, `${paths}: ${id} cannot omit the ${name} result`);
    }
    assert.equal(evaluateExpression(workflows['product-site.yml'].jobs.deploy.if, {
      ...context,
      'github.event_name': 'push', 'github.ref': 'refs/heads/main',
      'vars.WITSELF_PRODUCT_PUBLISH_ENABLED': 'true',
      'needs.validate.result': 'success', 'inputs.publish': false,
    }), scope.website_only, `${paths}: automatic publication remains brochure-only`);
  }
});

test('exact launch shell guard rejects disabled, case-changed, and non-main settings', () => {
  const guard = workflows['product-site.yml'].jobs.deploy.steps.find(step => step.name === 'Require the exact launch ref and hold value');
  for (const [ref, enabled, expected] of [
    ['refs/heads/main', 'true', 0],
    ['refs/heads/main', 'TRUE', 1],
    ['refs/heads/main', 'false', 1],
    ['refs/heads/other', 'true', 1],
  ]) {
    const result = spawnSync('bash', ['-e', '-c', guard.run], {env: {...process.env, GITHUB_REF: ref, LAUNCH_ENABLED: enabled}});
    assert.equal(result.status, expected, `${ref}: ${enabled}`);
  }
});

test('release go refuses every result but success from each Go gate', () => {
  const [check] = workflows['release.yml'].jobs.go.steps;
  const run = results => {
    const env = Object.fromEntries(Object.entries(check.env).map(([name, value]) =>
      [name, results[/^\$\{\{ needs\.([\w-]+)\.result \}\}$/.exec(value)?.[1]] ?? '']));
    return spawnSync('bash', ['-e', '-c', check.run], {env: {...process.env, ...env}}).status;
  };
  const passing = Object.fromEntries(Object.keys(releaseGoGates).map(id => [id, 'success']));
  assert.equal(run(passing), 0, 'four successful gates pass');
  for (const id of Object.keys(releaseGoGates)) {
    for (const result of ['failure', 'cancelled', 'skipped', '']) {
      assert.equal(run({...passing, [id]: result}), 1, `${id}: ${result || 'no result'}`);
    }
  }
});

const escapeRegExp = text => text.replace(/[.*+?^${}()|[\]\\/]/g, '\\$&');
const goRestStepOf = (data, id, file = 'ci.yml') => goRestTestStep(data[file], goRestSides.find(side => side.job === id));
const storeStepOf = (data, file) => storeTestStep(data, file).step;
const storeRejection = text => new RegExp(`^${escapeRegExp(text)}(?:\\n|$)`);

function restrictedProbeReplacement(data, before, after) {
  const step = data['ci.yml'].jobs['localcell-unix'].steps[10];
  assert.equal(step.name, restrictedProbeStage);
  assert.equal(step.run.split(before).length, 2, 'Mutation must target exactly one restricted proof field');
  step.run = step.run.replace(before, after);
}

// Replaces the one place `from` names in a store step's run text.
function editStoreRun(data, file, from, to) {
  const step = storeStepOf(data, file);
  assert.equal(step.run.split(from).length, 2, `${file} test store: the edit must name exactly one place: ${from}`);
  step.run = step.run.replace(from, () => to);
}

// Replaces `count` lines of CI's store run text, from the one line that holds
// `first`, by `replacement`.
function spliceStoreRunLines(data, first, count, replacement) {
  const step = storeStepOf(data, 'ci.yml');
  const lines = step.run.split('\n');
  const holding = lines.flatMap((line, index) => line.includes(first) ? [index] : []);
  assert.equal(holding.length, 1, `one store run line must hold ${first}`);
  const removed = lines.splice(holding[0], count, ...replacement);
  step.run = lines.join('\n');
  return removed;
}

// Moves `count` lines of CI's store run text, from the one line that holds
// `first`, to just after the one line that holds `after`.
function moveStoreRunLines(data, first, count, after) {
  const moved = spliceStoreRunLines(data, first, count, []);
  const step = storeStepOf(data, 'ci.yml');
  const lines = step.run.split('\n');
  const holding = lines.flatMap((line, index) => line.includes(after) ? [index] : []);
  assert.equal(holding.length, 1, `one store run line must hold ${after}`);
  lines.splice(holding[0] + 1, 0, ...moved);
  step.run = lines.join('\n');
}

// Removes the continuation line holding exactly one word from a run block;
// when it was the command's last line, the line before it loses its
// continuation so the command still ends there.
function dropRunLine(run, word) {
  const lines = run.split('\n');
  const index = lines.findIndex(line => line.trim().replace(/[ \t]*\\$/, '') === word);
  assert(index > 0, `no run line holds ${word}`);
  const [removed] = lines.splice(index, 1);
  if (!/\\$/.test(removed)) lines[index - 1] = lines[index - 1].replace(/[ \t]*\\$/, '');
  return lines.join('\n');
}

// For the combined macOS job's mutants: its job, one named step, and the
// diagnostics that more than one of them must reach.
const macosArm64Job = data => data['ci.yml'].jobs['macos-arm64-native'];
function stepNamed(job, name) {
  const found = job.steps.filter(step => step.name === name);
  assert.equal(found.length, 1, `the edit must name exactly one step: ${name}`);
  return found[0];
}
const dropStep = (job, name) => { job.steps.splice(job.steps.indexOf(stepNamed(job, name)), 1); };
const oneMacosArm64Runner = /^one job instance per run asks for an arm64 macOS runner: the one row of macos-arm64-native(?:\n|$)/;
const providerCopy = /^macos-arm64-native: first the provider steps, as whole copies(?:\n|$)/;
const localcellCopy = /^macos-arm64-native: last the Local Cell steps, as whole copies(?:\n|$)/;
const macosArm64Required = /^provider-contract-evidence: then requires the macOS arm64 job, with no other outcome accepted(?:\n|$)/;

const mutations = [
  ['mixed proof predecessor uses mutable ref', data => { data['ci.yml'].jobs['go-capture-mixed'].steps.find(step => step.with?.path === 'predecessor').with.ref = 'main'; }],
  ['mixed proof predecessor builds current tree', data => { delete data['ci.yml'].jobs['go-capture-mixed'].steps.find(step => step.name === 'Build the predecessor with its own module and toolchain selection')['working-directory']; }],
  ['mixed proof loses required test', data => { const step = data['ci.yml'].jobs['go-capture-mixed'].steps.find(step => step.run?.includes("-run 'CaptureMix'")); step.run = step.run.replace(' --require TestCaptureMixMatrix', ''); }],
  ['mixed proof loses disposable selector', data => { delete data['ci.yml'].jobs['go-capture-mixed'].env.WITSELF_TEST_DISPOSABLE_CLUSTER; }],
  ['mixed proof ignores failed tests', data => { const step = data['ci.yml'].jobs['go-capture-mixed'].steps.find(step => step.run?.includes("-run 'CaptureMix'")); step.run = step.run.replace('then exit 1', 'then exit 0'); }],
  ['mixed proof loses private artifacts', data => { data['ci.yml'].jobs['go-capture-mixed'].steps = data['ci.yml'].jobs['go-capture-mixed'].steps.filter(step => !step.uses?.startsWith('actions/upload-artifact@')); }],
  ['missing merge-ref lookup', data => { data['ci.yml'].jobs.changes.steps = data['ci.yml'].jobs.changes.steps.filter(step => step.id !== 'merge-ref'); }],
  ['duplicate merge-ref lookup', data => { data['ci.yml'].jobs.changes.steps.push(structuredClone(data['ci.yml'].jobs.changes.steps.find(step => step.id === 'merge-ref'))); }],
  ['merge-ref lookup on push', data => { data['ci.yml'].jobs.changes.steps.find(step => step.id === 'merge-ref').if = "github.event_name == 'push'"; }],
  ['merge-ref lookup before Node setup', data => {
    const steps = data['ci.yml'].jobs.changes.steps;
    const index = steps.findIndex(step => step.id === 'merge-ref');
    [steps[index - 1], steps[index]] = [steps[index], steps[index - 1]];
  }],
  ['merge-ref lookup after classification tests', data => {
    const steps = data['ci.yml'].jobs.changes.steps;
    const index = steps.findIndex(step => step.id === 'merge-ref');
    [steps[index], steps[index + 1]] = [steps[index + 1], steps[index]];
  }],
  ['merge-ref token omitted', data => { delete data['ci.yml'].jobs.changes.steps.find(step => step.id === 'merge-ref').env; }],
  ['merge-ref API target changed', data => {
    const step = data['ci.yml'].jobs.changes.steps.find(step => step.id === 'merge-ref');
    step.run = step.run.replace('/pulls/', '/issues/');
  }],
  ['merge-ref SHA validation removed', data => {
    const step = data['ci.yml'].jobs.changes.steps.find(step => step.id === 'merge-ref');
    step.run = step.run.split('\n').filter(line => !line.includes('^[0-9a-f]{40}$')).join('\n');
  }],
  ['merge-ref output renamed', data => {
    const step = data['ci.yml'].jobs.changes.steps.find(step => step.id === 'merge-ref');
    step.run = step.run.replace('merge_sha=%s', 'merge=%s');
  }],
  ['merge-ref classifier env omitted', data => { delete data['ci.yml'].jobs.changes.steps.find(step => step.id === 'scope').env; }],
  ['merge-ref classifier output changed', data => { data['ci.yml'].jobs.changes.steps.find(step => step.id === 'scope').env.WITSELF_CI_PR_MERGE_SHA = '${{ steps.merge-ref.outputs.merge }}'; }],
  ['merge-ref write permission', data => { data['ci.yml'].jobs.changes.permissions['pull-requests'] = 'write'; }],
  ['merge-ref permission omitted', data => { delete data['ci.yml'].jobs.changes.permissions['pull-requests']; }],
  ['pull-request permission on another job', data => { data['ci.yml'].jobs.website.permissions = {'pull-requests': 'read'}; }],
  ['missing Unix lifecycle job', data => { delete data['ci.yml'].jobs['localcell-unix']; }],
  ['missing Unix dependency from go', data => { data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(id => id !== 'localcell-unix'); }],
  ['Unix matrix row removed', data => { data['ci.yml'].jobs['localcell-unix'].strategy.matrix.include.pop(); }],
  ['Linux arm64 matrix row removed', data => { data['ci.yml'].jobs['localcell-unix'].strategy.matrix.include = data['ci.yml'].jobs['localcell-unix'].strategy.matrix.include.filter(row => row.platform !== 'linux-arm64'); }],
  ['Linux arm64 runs on the x64 runner', data => { data['ci.yml'].jobs['localcell-unix'].strategy.matrix.include.find(row => row.platform === 'linux-arm64').runner = 'ubuntu-24.04'; }],
  ['Unix architecture runs on the wrong runner', data => { data['ci.yml'].jobs['localcell-unix'].strategy.matrix.include.find(row => row.platform === 'linux-x64').runner = 'ubuntu-24.04-arm'; },
    /^localcell-unix: exact native Unix matrix(?:\n|$)/],
  ['Homebrew audit returns to the floating macOS label', data => { data['ci.yml'].jobs['homebrew-formula-full']['runs-on'] = 'macos-latest'; }],
  ['Homebrew audit leaves macOS', data => { data['ci.yml'].jobs['homebrew-formula-full']['runs-on'] = 'ubuntu-24.04'; }],
  // One arm64 macOS runner per run, for the combined macOS job.
  ['a macos-15 row returns to localcell-unix', data => { data['ci.yml'].jobs['localcell-unix'].strategy.matrix.include.push({platform: 'macos-arm64', runner: 'macos-15'}); }, oneMacosArm64Runner],
  ['a macos-15 row returns to the provider matrix', data => { data['ci.yml'].jobs['provider-integration-contract'].strategy.matrix.include.push({target: 'macos-arm64', runner: 'macos-15'}); }, oneMacosArm64Runner],
  ['the combined macOS job runs on the Intel runner', data => { macosArm64Job(data).strategy.matrix.include[0].runner = 'macos-15-intel'; }, oneMacosArm64Runner],
  ['the combined macOS job gains a second arm64 row', data => { macosArm64Job(data).strategy.matrix.include.push({...macosArm64Row}); }, oneMacosArm64Runner],
  ['another job asks for arm64 macOS by a floating label in another case', data => { data['ci.yml'].jobs['go-infra']['runs-on'] = 'macOS-latest'; }, oneMacosArm64Runner],
  ['another matrix asks for a larger arm64 macOS runner', data => { data['ci.yml'].jobs['avatar-renderer-portability-full'].strategy.matrix.include[1].runner = ['macos-15-xlarge']; }, oneMacosArm64Runner],
  ['a called workflow asks for an arm64 macOS runner', data => { data['product-site-checks.yml'].jobs.validate['runs-on'] = 'macos-14'; }, oneMacosArm64Runner],
  ['another job hides its runner in an expression', data => { data['ci.yml'].jobs['go-infra']['runs-on'] = '${{ vars.RUNNER }}'; },
    /^ci\.yml go-infra: the runner of every job instance must be known(?:\n|$)/],
  ['another job hides its rows in a matrix axis', data => { data['ci.yml'].jobs['go-infra'].strategy = {matrix: {runner: ['macos-15']}}; },
    /^ci\.yml go-infra: the runner of every job instance must be known(?:\n|$)/],
  ['another job takes its runner from a list of parts', data => {
    Object.assign(data['ci.yml'].jobs['go-infra'], {strategy: {matrix: {part: ['macos-15']}}, 'runs-on': '${{ matrix.part }}'});
  }, oneMacosArm64Runner],
  ['a list of parts hides a row beside it', data => {
    data['ci.yml'].jobs['go-infra'].strategy = {matrix: {part: [1], include: [{part: 2}]}};
  }, /^ci\.yml go-infra: the runner of every job instance must be known(?:\n|$)/],
  ['a called workflow outside this contract', data => { data['ci.yml'].jobs['go-infra'] = {needs: 'changes', uses: './.github/workflows/other.yml'}; },
    /^ci\.yml go-infra: the runners of a called workflow must be known(?:\n|$)/],
  ['another job gains a job-level concurrency group', data => { data['ci.yml'].jobs['go-infra'].concurrency = {group: 'infra', 'cancel-in-progress': false}; },
    /^go-infra: no job declares a job-level concurrency group(?:\n|$)/],
  ['the combined macOS job gains a job-level concurrency group', data => { macosArm64Job(data).concurrency = 'macos'; },
    /^macos-arm64-native: no job declares a job-level concurrency group(?:\n|$)/],
  // The combined macOS job's own settings and those of the two source jobs.
  ...[
    ['strategy', job => { job.strategy.matrix.include.push({platform: 'macos-intel', target: 'macos-intel', runner: 'macos-15-intel'}); }, 'gains a second row'],
    ['strategy', job => { job.strategy['fail-fast'] = true; }, 'fails fast'],
    ['if', job => { job.if = 'always()'; }, 'always runs'],
    ['name', job => { job.name = 'macOS (${{ matrix.target }})'; }, 'loses its fixed name'],
    ['needs', job => { job.needs = ['changes', 'go-rest']; }, 'waits for another job'],
    ['permissions', job => { job.permissions.contents = 'write'; }, 'can write'],
    ['timeout-minutes', job => { job['timeout-minutes'] = 60; }, 'loses its time limit'],
  ].map(([key, edit, name]) => [`the combined macOS job ${name}`, data => edit(macosArm64Job(data)), new RegExp(`^macos-arm64-native: exact ${key}(?:\\n|$)`)]),
  ['the combined macOS job ignores its failure', data => { macosArm64Job(data)['continue-on-error'] = true; }, /^macos-arm64-native: no other job setting(?:\n|$)/],
  ['the combined macOS job gains an environment map', data => { macosArm64Job(data).env = {WITSELF_LOCALCELL_PGBIN: 'synthetic'}; }, /^macos-arm64-native: no other job setting(?:\n|$)/],
  ['the provider job always runs', data => { data['ci.yml'].jobs['provider-integration-contract'].if = 'always()'; }, /^provider-integration-contract: exact if(?:\n|$)/],
  ['the combined macOS checkout keeps its credential', data => { delete macosArm64Job(data).steps[0].with['persist-credentials']; }, /^macos-arm64-native: exact prelude(?:\n|$)/],
  ['the combined macOS job loses the Go cache path', data => { delete macosArm64Job(data).steps[1].with['cache-dependency-path']; }, /^macos-arm64-native: exact prelude(?:\n|$)/],
  ['the provider prelude gains a step without its copy', data => { data['ci.yml'].jobs['provider-integration-contract'].steps.unshift({run: 'true'}); }, /^provider-integration-contract: exact prelude(?:\n|$)/],
  ['the Local Cell prelude changes', data => { data['ci.yml'].jobs['localcell-unix'].steps[2].with['node-version'] = 24; }, /^localcell-unix: same pinned checkout and toolchain(?:\n|$)/],
  // Each side of the two copies, by whole step.
  ['the combined macOS job drops a copied provider step', data => { dropStep(macosArm64Job(data), 'Upload sanitized provider cell'); }, providerCopy],
  ['the combined macOS job drops a copied Local Cell step', data => { dropStep(macosArm64Job(data), 'Vet Local Cell packages'); }, localcellCopy],
  ['a copied provider step skipped on macOS changes', data => { stepNamed(macosArm64Job(data), 'Windows binary installer smoke').if = "runner.os != 'Linux'"; }, providerCopy],
  ['a copied Local Cell step runs other text', data => { const step = stepNamed(macosArm64Job(data), 'Test Local Cell packages and require complete results'); step.run = step.run.replace('-timeout=45m', '-timeout=44m'); }, localcellCopy],
  ['the copied proof cleanup only runs after success', data => { delete stepNamed(macosArm64Job(data), 'Clean PostgreSQL proof tree').if; }, localcellCopy],
  ['a provider source step changes without its copy', data => { const step = stepNamed(data['ci.yml'].jobs['provider-integration-contract'], 'Native platform safety primitives'); step.run = step.run.replace('-count=1', '-count=2'); }, providerCopy],
  ['a Local Cell source step changes without its copy', data => { stepNamed(data['ci.yml'].jobs['localcell-unix'], 'Vet Local Cell packages')['timeout-minutes'] = 5; }, localcellCopy],
  ['the two copies share a step id', data => { for (const id of ['localcell-unix', 'macos-arm64-native']) stepNamed(data['ci.yml'].jobs[id], 'Vet Local Cell packages').id = 'trust_native_proof'; },
    /^macos-arm64-native: the two copies share no step id(?:\n|$)/],
  // The guard between the copies.
  ['the workspace guard is removed', data => { dropStep(macosArm64Job(data), macosGuard.name); }, /^macos-arm64-native: one workspace guard(?:\n|$)/],
  ['the workspace guard moves behind the first Local Cell test step', data => {
    const {steps} = macosArm64Job(data);
    const [guard] = steps.splice(steps.findIndex(step => step.name === macosGuard.name), 1);
    steps.splice(steps.findIndex(step => step.name === 'Test Local Cell packages and require complete results') + 1, 0, guard);
  }, /^macos-arm64-native: the workspace guard is directly between the two copies(?:\n|$)/],
  ['the workspace guard text drops assembly sources', data => { const step = stepNamed(macosArm64Job(data), macosGuard.name); step.run = step.run.replace(String.raw`\.s$|`, ''); }, /^macos-arm64-native: exact workspace guard(?:\n|$)/],
  ['the workspace guard runs after a failed provider step', data => { stepNamed(macosArm64Job(data), macosGuard.name).if = 'always()'; }, /^macos-arm64-native: exact workspace guard(?:\n|$)/],
  // Both required checks that read the combined job's result.
  ['the combined macOS job leaves go', data => { data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(id => id !== 'macos-arm64-native'); },
    /^go: exact dependency fence[\s\S]*-\s+'macos-arm64-native'/],
  ['the combined macOS job leaves the provider evidence', data => { const job = data['ci.yml'].jobs['provider-contract-evidence']; job.needs = job.needs.filter(id => id !== 'macos-arm64-native'); },
    /^provider-contract-evidence: exact dependency fence[\s\S]*-\s+'macos-arm64-native'/],
  ['the provider evidence stops requiring the macOS arm64 job', data => { dropStep(data['ci.yml'].jobs['provider-contract-evidence'], 'Require the macOS arm64 provider job'); }, macosArm64Required],
  ['the provider evidence accepts a skipped macOS arm64 job', data => { stepNamed(data['ci.yml'].jobs['provider-contract-evidence'], 'Require the macOS arm64 provider job').run = 'test "$MACOS_ARM64_RESULT" != failure'; }, macosArm64Required],
  ['Unix matrix cancels remaining native rows', data => { data['ci.yml'].jobs['localcell-unix'].strategy['fail-fast'] = true; }],
  ['Unix job always runs', data => { data['ci.yml'].jobs['localcell-unix'].if = 'always()'; }],
  ...[
    ['runs-on', 'ubuntu-24.04'], ['needs', []], ['permissions', {contents: 'write'}],
    ['timeout-minutes', 26], ['continue-on-error', true], ['env', {WITSELF_LOCALCELL_PGBIN: 'synthetic'}],
  ].map(([key, value]) => [`Unix ${key} boundary changed`, data => { data['ci.yml'].jobs['localcell-unix'][key] = value; }]),
  ...[
    'Build Local Cell packages', 'Vet Local Cell packages', 'Test Go JSON result checker',
    'Test Local Cell packages and require complete results', checkpointStage, 'Provision pinned PostgreSQL sixteen',
    'Prove native PostgreSQL sixteen lifecycle', 'Prove native service restart or record adapter capability', 'Clean PostgreSQL proof tree',
  ].map(name => [`Unix stage removed: ${name}`, data => {
    const job = data['ci.yml'].jobs['localcell-unix'];
    job.steps = job.steps.filter(step => step.name !== name);
  }]),
  ['Unix proof runs before provisioning', data => {
    const steps = data['ci.yml'].jobs['localcell-unix'].steps;
    [steps[8], steps[9]] = [steps[9], steps[8]];
  }],
  ['Unix proof runs after failed provisioning', data => { data['ci.yml'].jobs['localcell-unix'].steps[9].if = 'always()'; }],
  ['Unix provisioning ignores failure', data => { data['ci.yml'].jobs['localcell-unix'].steps[8]['continue-on-error'] = true; }],
  ['Unix cleanup only runs after success', data => { delete data['ci.yml'].jobs['localcell-unix'].steps.at(-1).if; }],
  ['Unix unit loses native pipe exit', data => { data['ci.yml'].jobs['localcell-unix'].steps[6].run = data['ci.yml'].jobs['localcell-unix'].steps[6].run.replace('test_exits[0] != 0 || ', ''); }],
  ['Unix unit loses checker pipe exit', data => { data['ci.yml'].jobs['localcell-unix'].steps[6].run = data['ci.yml'].jobs['localcell-unix'].steps[6].run.replace(' || test_exits[1] != 0', ''); }],
  ...[
    ["'^TestRealLifecycle$'", "'TestRealLifecycle'", 'broadens the run filter'],
    [',TestRealLifecycle/WaitsForReadiness', '', 'omits a required child'],
    [',TestRealLifecycle/InstallerPrincipals', '', 'omits installer principals child'],
    [',TestRealLifecycle/RetainedReinstall', '', 'omits retained reinstall child'],
    [',TestRealLifecycle/Checkpoint', '', 'omits checkpoint child'],
    [',TestRealLifecycle/CheckpointCommand', '', 'omits checkpoint command child'],
    [' --diagnose', '', 'omits diagnostics'],
    [' --input "$proof_json"', '', 'does not read captured JSON'],
    [' > "$proof_json" 2>&1', '', 'prints raw Go output'],
    ['lc-pg16/proof.json', 'proof.json', 'leaves JSON outside cleanup tree'],
    [' || go_exit=$?', '', 'stops before checking Go failure'],
    [' || parser_exit=$?', '', 'loses checker exit capture'],
    ['go_exit != 0 || ', '', 'masks native exit'],
    [' || parser_exit != 0', '', 'masks checker exit'],
  ].map(([before, after, name]) => [`Unix proof ${name}`, data => {
    const step = data['ci.yml'].jobs['localcell-unix'].steps[9];
    step.run = step.run.replace(before, after);
  }]),
  ...[
    ["'^TestNativeServiceLifecycle$'", "'TestNativeServiceLifecycle'", 'broadens the run filter'],
    [' --require TestNativeServiceLifecycle', '', 'omits required service outcome'],
    [' > "$proof_json" 2>&1', '', 'prints raw Go output'],
    ['go_exit != 0 || ', '', 'masks native exit'],
    [' || parser_exit != 0', '', 'masks checker exit'],
  ].map(([before, after, name]) => [`Unix service proof ${name}`, data => {
    const step = data['ci.yml'].jobs['localcell-unix'].steps.find(step => step.name === 'Prove native service restart or record adapter capability');
    step.run = step.run.replace(before, after);
  }]),
  ['Unix proof temporary files escape cleanup tree', data => { data['ci.yml'].jobs['localcell-unix'].steps[9].env.TMPDIR = '${{ runner.temp }}'; }],
  ['restricted probe missing', data => {
    const steps = data['ci.yml'].jobs['localcell-unix'].steps;
    assert.equal(steps.splice(10, 1)[0].name, restrictedProbeStage);
  }, /^localcell-unix: restricted probe step is present$/u],
  ['restricted probe misplaced', data => {
    const steps = data['ci.yml'].jobs['localcell-unix'].steps;
    assert.equal(steps[10].name, restrictedProbeStage);
    [steps[10], steps[11]] = [steps[11], steps[10]];
  }, /^localcell-unix: restricted probe follows lifecycle and precedes service\n/u],
  ['restricted probe extra step', data => {
    const steps = data['ci.yml'].jobs['localcell-unix'].steps;
    assert.equal(steps[10].name, restrictedProbeStage);
    steps.splice(11, 0, structuredClone(steps[10]));
  }, /^localcell-unix: restricted probe is the only Unix insertion\n/u],
  ['restricted probe wrong temporary directory', data => {
    const step = data['ci.yml'].jobs['localcell-unix'].steps[10];
    assert.equal(step.name, restrictedProbeStage);
    step.env.TMPDIR = '${{ runner.temp }}';
  }, /^localcell-unix: restricted probe temporary directory\n/u],
  ...[
    ['wrong package', `--package ${restrictedProbePackage}`, '--package github.com/witwave-ai/witself/cmd/witself',
      /^localcell-unix: restricted probe exact checker package\n/u],
    ['missing child', `,${restrictedProbeParent}/tcp_address`, '',
      /^localcell-unix: restricted probe exact required results\n/u],
    ['broad run', "'^TestUpdateRestrictedProbePostgres$'", "'^TestUpdateRestrictedProbePostgres'",
      /^localcell-unix: restricted probe exact Go selection and capture\n/u],
    ['loses Go exit', 'go_exit != 0 || ', '', /^localcell-unix: restricted probe propagates the Go exit$/u],
    ['loses parser exit', ' || parser_exit != 0', '', /^localcell-unix: restricted probe propagates the checker exit$/u],
  ].map(([name, before, after, rejection]) => [`restricted probe ${name}`, data => restrictedProbeReplacement(data, before, after), rejection]),
  ['restricted probe changes cleanup', data => {
    const cleanup = data['ci.yml'].jobs['localcell-unix'].steps[12];
    assert.equal(cleanup.name, 'Clean PostgreSQL proof tree');
    assert.equal(cleanup.run.split('--cleanup').length, 2, 'Mutation must target exactly one cleanup flag');
    cleanup.run = cleanup.run.replace('--cleanup', '--cleanup-other-tree');
  }, /^localcell-unix: exact PostgreSQL proof tree cleanup\n/u],
  ...['localcell-windows', 'localcell-unix'].flatMap(label => [
    [`${label} command step removed`, data => { const job = data['ci.yml'].jobs[label]; job.steps = job.steps.filter(step => step.name !== checkpointStage); }],
    ...[
      ["'^TestLocalCheckpoint'", "'TestLocalCheckpoint'", 'broadens filter'],
      [' --package github.com/witwave-ai/witself/cmd/witself', '', 'omits package'],
      [`,${checkpointRequired(workflows['ci.yml'], label).at(-1)}`, '', 'omits required command result'],
      [' -count=1', '', 'allows cached command proof'],
      [label === 'localcell-windows' ? '$goExit -ne 0 -or ' : 'test_exits[0] != 0 || ', '', 'loses Go exit'],
      [label === 'localcell-windows' ? ' -or $parserExit -ne 0' : ' || test_exits[1] != 0', '', 'loses checker exit'],
    ].map(([before, after, name]) => [`${label} command ${name}`, data => {
      const step = data['ci.yml'].jobs[label].steps.find(step => step.name === checkpointStage);
      assert(step.run.includes(before), 'Command mutant must reach its raising site');
      step.run = step.run.replace(before, after);
    }]),
  ]),
  ['Windows proof step removed', data => { const job = data['ci.yml'].jobs['localcell-windows-native']; job.steps = job.steps.filter(step => step.name !== windowsLifecycleStage); }],
  ['Windows proof broadens the run filter', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace("'^TestRealLifecycle$'", "'TestRealLifecycle'"); }],
  ['Windows proof makes a skip acceptable', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(/ --require [^\n]+/, ''); }],
  ['Windows proof omits one required child', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(',TestRealLifecycle/WaitsForReadiness', ''); }],
  ['Windows proof omits installer principals child', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(',TestRealLifecycle/InstallerPrincipals', ''); }],
  ['Windows proof omits retained reinstall child', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(',TestRealLifecycle/RetainedReinstall', ''); }],
  ['Windows proof omits checkpoint child', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(',TestRealLifecycle/Checkpoint', ''); }],
  ['Windows proof omits checkpoint command child', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(',TestRealLifecycle/CheckpointCommand', ''); }],
  ['Windows proof ignores native exit', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace('$goExit -ne 0 -or ', ''); }],
  ['Windows proof ignores parser exit', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(' -or $parserExit -ne 0', ''); }],
  ['Windows proof omits bounded diagnostics', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(' --diagnose', ''); }],
  ['Windows proof reads stdin instead of its file', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(' --input $proofJSON', ''); }],
  ['Windows proof leaks output instead of capturing its file', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(' > $proofJSON 2>&1', ''); }],
  ['Windows proof leaves its file outside the cleanup tree', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace('lc-pg16\\proof.json', 'proof.json'); }],
  ['Windows proof loses the separate native exit capture', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace('$goExit = $LASTEXITCODE', '$goExit = 0'); }],
  ['Windows proof loses its Go limit', data => { const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsLifecycleStage); step.run = step.run.replace(' -timeout=25m', ''); }],
  ['Windows service proof step removed', data => {
    const job = data['ci.yml'].jobs['localcell-windows-native'];
    job.steps = job.steps.filter(step => step.name !== windowsServiceStage);
  }],
  ...[
    ["'^TestNativeServiceLifecycle$'", "'TestNativeServiceLifecycle'", 'broadens the run filter'],
    [' --require TestNativeServiceLifecycle', '', 'omits required service outcome'],
    [',service_shutdown_channel', '', 'omits required shutdown channel outcome'],
    [' --manager-required', '', 'allows capability or foreground receipts'],
    [' --diagnose', '', 'omits diagnostics'],
    [' --input $proofJSON', '', 'does not read captured JSON'],
    [' > $proofJSON 2>&1', '', 'prints raw Go output'],
    ['lc-pg16\\service-proof.json', 'service-proof.json', 'leaves JSON outside cleanup tree'],
    ['$goExit = $LASTEXITCODE', '$goExit = 0', 'loses the separate native exit capture'],
    ['$goExit -ne 0 -or ', '', 'masks native exit'],
    [' -or $parserExit -ne 0', '', 'masks checker exit'],
    [' guid_nonzero=(?:true|false)', '(?: guid_nonzero=(?:true|false))?', 'allows missing boot GUID presence field'],
    ['Write-Output $Matches[1]', 'Write-Output $_', 'leaks raw event text from projection'],
  ].map(([before, after, name]) => [`Windows service proof ${name}`, data => {
    const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsServiceStage);
    step.run = step.run.replace(before, after);
  }]),
  ['Windows service proof checks exits before projection', data => {
    const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsServiceStage);
    const exitCheck = 'if ($goExit -ne 0 -or $parserExit -ne 0) { exit 1 }';
    step.run = step.run.replace(exitCheck, '').replace('Get-Content', `${exitCheck}\nGet-Content`);
  }],
  ['Windows service proof loses explicit task selection', data => {
    delete data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsServiceStage).env.WITSELF_LOCALCELL_SERVICE_ADAPTER;
  }],
  ['Windows service proof loses PostgreSQL environment', data => {
    delete data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsServiceStage).env.WITSELF_LOCALCELL_PGBIN;
  }],
  ['Windows service proof ignores failure', data => {
    data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsServiceStage)['continue-on-error'] = true;
  }],
  ['Windows service proof runs after failed prerequisites', data => {
    data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsServiceStage).if = 'always()';
  }],
  ['Windows unit step enables proof diagnostics', data => { const step = data['ci.yml'].jobs['localcell-windows'].steps.find(step => step.name === 'Test Local Cell packages and require complete results'); step.run += ' --diagnose'; }],
  ['Windows proof cleanup removed', data => { data['ci.yml'].jobs['localcell-windows-native'].steps.pop(); }],
  ['Windows proof cleanup only on success', data => { delete data['ci.yml'].jobs['localcell-windows-native'].steps.at(-1).if; }],
  ['Windows PostgreSQL is enabled on the unit step', data => { data['ci.yml'].jobs['localcell-windows'].steps.find(step => step.name === 'Test Local Cell packages and require complete results').env = {WITSELF_LOCALCELL_PGBIN: 'synthetic'}; }],
  ['Windows proof uploads artifacts', data => { data['ci.yml'].jobs['localcell-windows-native'].steps.push({uses: 'actions/upload-artifact@' + 'a'.repeat(40)}); }],
  ['Windows inherits PostgreSQL lifecycle configuration', data => { data['ci.yml'].env = {WITSELF_LOCALCELL_PGBIN: 'synthetic'}; }],
  ['missing Windows unit job', data => { delete data['ci.yml'].jobs['localcell-windows']; }],
  ['missing Windows dependency from go', data => { data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(id => id !== 'localcell-windows'); }],
  ['Windows job failure ignored', data => { data['ci.yml'].jobs['localcell-windows']['continue-on-error'] = true; }],
  ['Windows job always runs', data => { data['ci.yml'].jobs['localcell-windows'].if = 'always()'; }],
  ['Windows parser step removed', data => { const job = data['ci.yml'].jobs['localcell-windows']; job.steps = job.steps.filter(step => step.name !== 'Test Local Cell packages and require complete results'); }],
  ['Windows parser bypassed', data => { data['ci.yml'].jobs['localcell-windows'].steps.find(step => step.name === 'Test Local Cell packages and require complete results').run = 'go test ./internal/localcell'; }],
  ['Windows test failure ignored', data => { data['ci.yml'].jobs['localcell-windows'].steps.find(step => step.name === 'Test Local Cell packages and require complete results')['continue-on-error'] = true; }],
  ['Windows native Go exit masked', data => { const step = data['ci.yml'].jobs['localcell-windows'].steps.find(step => step.name === 'Test Local Cell packages and require complete results'); step.run = step.run.replace('$goExit -ne 0 -or ', ''); }],
  ['Windows parser exit masked', data => { const step = data['ci.yml'].jobs['localcell-windows'].steps.find(step => step.name === 'Test Local Cell packages and require complete results'); step.run = step.run.replace(' -or $parserExit -ne 0', ''); }],
  ['Windows parser unit tests removed', data => { const job = data['ci.yml'].jobs['localcell-windows']; job.steps = job.steps.filter(step => step.run !== 'node --test scripts/ci-go-test-json-check.test.mjs'); }],
  ...[
    ['runs-on', 'ubuntu-24.04'], ['needs', []], ['permissions', {contents: 'write'}],
    ['timeout-minutes', 26], ['environment', 'production'], ['env', {WITSELF_LOCALCELL_PGBIN: 'synthetic'}],
  ].map(([key, value]) => [`Windows ${key} boundary changed`, data => { data['ci.yml'].jobs['localcell-windows'][key] = value; }]),
  ['Windows job loses its timeout-minutes', data => { delete data['ci.yml'].jobs['localcell-windows']['timeout-minutes']; }],
  ['Windows split loses the native job', data => {
    delete data['ci.yml'].jobs['localcell-windows-native'];
  }, /^Missing Windows job: localcell-windows-native$/],
  ['Windows split leaves the native job disconnected from go', data => {
    data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(id => id !== 'localcell-windows-native');
  }, /^go: exact dependency fence[\s\S]*-\s+'localcell-windows-native'/],
  ['Windows split leaves the package job disconnected from go', data => {
    data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(id => id !== 'localcell-windows');
  }, /^go: exact dependency fence[\s\S]*-\s+'localcell-windows'/],
  ['Windows split provisions PostgreSQL in both jobs', data => {
    const {jobs} = data['ci.yml'];
    const provision = jobs['localcell-windows-native'].steps.find(step => step.name === windowsProvisionStage);
    jobs['localcell-windows'].steps.push(provision);
  }, /^localcell-windows: exact ordered steps[\s\S]*\+\s+'Provision pinned PostgreSQL sixteen'/],
  ['Windows split provisions PostgreSQL in neither job', data => {
    const job = data['ci.yml'].jobs['localcell-windows-native'];
    job.steps = job.steps.filter(step => step.name !== windowsProvisionStage);
  }, /^localcell-windows-native: exact ordered steps[\s\S]*-\s+'Provision pinned PostgreSQL sixteen'/],
  ['Windows split gates native cleanup on success', data => {
    data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsCleanupStage).if = 'success()';
  }, /^localcell-windows-native: cleanup also runs after failure/],
  ['Windows split loses the native application condition', data => {
    delete data['ci.yml'].jobs['localcell-windows-native'].if;
  }, /^localcell-windows-native: positive application classification only/],
  ['Windows split changes the native runner label', data => {
    data['ci.yml'].jobs['localcell-windows-native']['runs-on'] = 'windows-2025';
  }, /^localcell-windows-native: must use windows-latest/],
  ['Windows split ignores a native provisioning failure', data => {
    const step = data['ci.yml'].jobs['localcell-windows-native'].steps.find(step => step.name === windowsProvisionStage);
    step['continue-on-error'] = true;
  }, /^localcell-windows-native: Provision pinned PostgreSQL sixteen cannot override continue-on-error/],
  ['Windows split provisions PostgreSQL after a native proof', data => {
    const {steps} = data['ci.yml'].jobs['localcell-windows-native'];
    const provision = steps.findIndex(step => step.name === windowsProvisionStage);
    const proof = steps.findIndex(step => step.name === windowsLifecycleStage);
    [steps[provision], steps[proof]] = [steps[proof], steps[provision]];
  }, /^localcell-windows-native: exact ordered steps[\s\S]*\+\s+'(?:Provision pinned PostgreSQL sixteen|Prove native PostgreSQL sixteen lifecycle)'/],
  ['Windows split drops offline module preparation', data => {
    const job = data['ci.yml'].jobs['localcell-windows-native'];
    job.steps = job.steps.filter(step => step.name !== windowsNativeModulesStage);
  }, /^localcell-windows-native: exact ordered steps[\s\S]*-\s+'Prepare Go modules for offline native builds'/],
  ['client-windows is missing', data => { delete data['ci.yml'].jobs['client-windows']; }, /^Missing Windows job: client-windows$/],
  ['go does not need client-windows', data => {
    data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(id => id !== 'client-windows');
  }, /^go: exact dependency fence[\s\S]*-\s+'client-windows'/],
  ['client-windows ignores a failure', data => { data['ci.yml'].jobs['client-windows']['continue-on-error'] = true; }, /^client-windows: no continue-on-error/],
  ['client-windows always runs', data => { data['ci.yml'].jobs['client-windows'].if = 'always()'; }, /^client-windows: positive application classification only/],
  ['client-windows has no time limit', data => { delete data['ci.yml'].jobs['client-windows']['timeout-minutes']; }],
  ...[4, 5].flatMap(index => {
    const change = (name, mutate, rejection = /^client-windows: execution is narrow, complete, and fails closed/) =>
      [`client-windows test step ${index} ${name}`, data => mutate(data['ci.yml'].jobs['client-windows'].steps[index]), rejection];
    const replace = (name, before, after) => change(name, step => {
      assert.equal(step.run.split(before).length, 2, 'Mutation must target exactly one place');
      step.run = step.run.replace(before, after);
    });
    return [
      change('ignores a failure', step => { step['continue-on-error'] = true; }, /^client-windows: .* cannot override continue-on-error/),
      change('always runs', step => { step.if = 'always()'; }, /^client-windows: required steps cannot skip/),
      replace('selects tests', ' -count=1', " -run '^TestA' -count=1"),
      replace('loses its Go limit', / -timeout=\d+m/.exec(workflows['ci.yml'].jobs['client-windows'].steps[index].run)[0], ''),
      replace('loses the Go exit', '$goExit -ne 0 -or ', ''),
      replace('loses the checker exit', ' -or $parserExit -ne 0', ''),
      replace('requires no test', / --require \S+/.exec(workflows['ci.yml'].jobs['client-windows'].steps[index].run)[0], ''),
    ];
  }),
  ...[3, 4].map(index => [`client-windows step ${index} lacks a package`, data => {
    const step = data['ci.yml'].jobs['client-windows'].steps[index];
    step.run = step.run.replaceAll(/[ ,]\.\/internal\/sealed\b/g, '');
  }, /^client-windows: execution is narrow, complete, and fails closed/]),
  // CI-WALL-5: the non-store Go split by whole package (ruling W5).
  ['non-store split loses go-rest-localcell', data => { delete data['ci.yml'].jobs['go-rest-localcell']; }, /^Missing non-store Go job: go-rest-localcell(?:\n|$)/],
  ...goRestSides.map(({job: id}) => [`go stops needing ${id}`, data => {
    data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(dependency => dependency !== id);
  }, new RegExp(`^go: the required check needs ${escapeRegExp(id)}(?:\\n|$)`)]),
  ...goRestSides.map(({job: id, step: name, mode}) => {
    const other = mode === 'rest' ? 'localcell' : 'rest';
    return [`${id} selects mode ${other}`, data => {
      const step = goRestStepOf(data, id);
      step.run = step.run.replace(goRestSelection(mode), goRestSelection(other));
    }, new RegExp(`^${escapeRegExp(`${id}: ${name} selects mode ${mode} `)}`)];
  }),
  ['go-rest back on the inline package listing', data => {
    const step = goRestStepOf(data, 'go-rest');
    step.run = step.run.replace(goRestSelection('rest'), inlineNonStoreSelection);
  }, /^go-rest: test non-store lists no packages inline/],
  ['go-rest-localcell names its package literally', data => {
    const step = goRestStepOf(data, 'go-rest-localcell');
    step.run = step.run.replace('go test "${packages[@]}"', 'go test ./internal/localcell/...');
  }, /^go-rest-localcell: test Local Cell package: go test takes its packages only from the helper's list(?:\n|$)/],
  ...goRestSides.flatMap(({job: id, step: name, mode, profile, strategy}) => {
    const label = escapeRegExp(`${id}: ${name}`);
    const change = (data, edit) => { const step = goRestStepOf(data, id); step.run = edit(step.run); };
    return [
      ...goRestFlags.map(flag => [`${id} drops ${flag}`, data => change(data, run => dropRunLine(run, flag)),
        new RegExp(`^${label}: go test passes ${escapeRegExp(flag)}(?:\\n|$)`)]),
      [`${id} drops its coverage profile`, data => change(data, run => dropRunLine(run, goRestProfile(profile))),
        new RegExp(`^${label}: go test writes its coverage profile to `)],
      [`${id} filters its tests with -run`, data => change(data, run => run.replace('go test "${packages[@]}"', 'go test "${packages[@]}" -run TestLocal')),
        new RegExp(`^${label}: go test ${strategy ? "takes its filter only from the helper's pattern" : 'filters no tests'}(?:\\n|$)`)],
      [`${id} hides the helper's exit status with || true`, data => change(data, run => run.replace(goRestSelection(mode), `${goRestSelection(mode)} || true`)),
        new RegExp(`^${label}: a command list hides the helper's exit status(?:\\n|$)`)],
      [`${id} pipes the helper into mapfile`, data => change(data, run => run.replace(`${goRestSelection(mode)}\nmapfile -t packages < ${goRestList}`,
        `bash scripts/ci-go-rest-packages.sh ${mode} | mapfile -t packages`)),
        new RegExp(`^${label}: a pipeline or substitution hides the helper's exit status(?:\\n|$)`)],
      [`${id} uploads without failing on a missing profile`, data => {
        delete goRestUpload(data['ci.yml'], id).with['if-no-files-found'];
      }, new RegExp(`^${escapeRegExp(id)}: the coverage upload fails on a missing profile(?:\\n|$)`)],
    ];
  }),
  ...goRestRequirements.map(variable => [`go-rest-localcell loses ${variable}`, data => {
    delete goRestStepOf(data, 'go-rest-localcell').env[variable];
  }, new RegExp(`^go-rest-localcell: test Local Cell package sets ${variable}=1(?:\\n|$)`)]),
  ['go-rest-localcell test environment differs from go-rest', data => {
    goRestStepOf(data, 'go-rest-localcell').env.WITSELF_TEST_DISPOSABLE_CLUSTER = '1';
  }, /^go-rest-localcell: the test step has go-rest's test environment(?:\n|$)/],
  ['go-rest-localcell loses its database service', data => { delete data['ci.yml'].jobs['go-rest-localcell'].services; },
    /^go-rest-localcell: service block equals go-rest's(?:\n|$)/],
  ['go-rest-localcell loses its application condition', data => { delete data['ci.yml'].jobs['go-rest-localcell'].if; },
    /^go-rest-localcell: runs on positive application classification only(?:\n|$)/],
  ['go-rest-localcell on another runner label', data => { data['ci.yml'].jobs['go-rest-localcell']['runs-on'] = 'ubuntu-24.04-arm'; },
    /^go-rest-localcell: runner label equals go-rest's(?:\n|$)/],
  ['go-rest-localcell ignores a job failure', data => { data['ci.yml'].jobs['go-rest-localcell']['continue-on-error'] = true; },
    /^go-rest-localcell: the job cannot ignore a failure(?:\n|$)/],
  ['go-rest-localcell ignores a test failure', data => { goRestStepOf(data, 'go-rest-localcell')['continue-on-error'] = true; },
    /^go-rest-localcell: test Local Cell package cannot ignore a failure(?:\n|$)/],
  ['go-rest-localcell skips its tests', data => { goRestStepOf(data, 'go-rest-localcell').if = 'false'; },
    /^go-rest-localcell: test Local Cell package cannot be skipped(?:\n|$)/],
  ['both non-store coverage uploads under one artifact name', data => { goRestUpload(data['ci.yml'], 'go-rest-localcell').with.name = 'go-coverage-rest'; },
    /^go-rest and go-rest-localcell upload their coverage under distinct artifact names(?:\n|$)/],
  ['go-rest-localcell loses its build step', data => {
    const job = data['ci.yml'].jobs['go-rest-localcell'];
    job.steps = job.steps.filter(step => step.name !== 'build');
  }, /^go-rest-localcell: steps are checkout, Go, Node, build, the test and the upload(?:\n|$)/],
  ['go-rest-localcell gains a job timeout', data => { data['ci.yml'].jobs['go-rest-localcell']['timeout-minutes'] = 30; },
    /^go-rest-localcell: timeout-minutes as in go-rest(?:\n|$)/],
  ['go-rest-localcell sets up Go without its cache', data => {
    data['ci.yml'].jobs['go-rest-localcell'].steps.find(step => step.uses?.startsWith('actions/setup-go@')).with.cache = false;
  }, /^go-rest-localcell: actions\/setup-go@ pinned and configured as in go-rest(?:\n|$)/],
  // CI-WALL-9: the package's tests in four parts.
  ...[
    ['loses a part', strategy => { strategy.matrix.part = [1, 2, 4]; }, 'the matrix has each part from 1 to 4 once'],
    ['runs a part twice', strategy => { strategy.matrix.part = [1, 2, 3, 3]; }, 'the matrix has each part from 1 to 4 once'],
    ['runs a fifth part', strategy => { strategy.matrix.part = [1, 2, 3, 4, 5]; }, 'the matrix has each part from 1 to 4 once'],
    ['cancels its parts at the first failure', strategy => { strategy['fail-fast'] = true; }, 'a part that fails does not cancel the others'],
    ['leaves fail-fast to its default', strategy => { delete strategy['fail-fast']; }, 'a part that fails does not cancel the others'],
    ['runs its parts one after the other', strategy => { strategy['max-parallel'] = 1; }, 'the strategy is the parts and no more'],
  ].map(([name, edit, text]) => [`go-rest-localcell ${name}`, data => edit(data['ci.yml'].jobs['go-rest-localcell'].strategy),
    new RegExp(`^go-rest-localcell: ${text}(?:\\n|$)`)]),
  ['go-rest-localcell loses its matrix', data => { delete data['ci.yml'].jobs['go-rest-localcell'].strategy; },
    /^go-rest-localcell: a part that fails does not cancel the others(?:\n|$)/],
  ['go-rest gains a matrix', data => { data['ci.yml'].jobs['go-rest'].strategy = structuredClone(localcellStrategy); },
    /^go-rest: one job, no matrix(?:\n|$)/],
  ...[
    ['asks for five parts', localcellPatternLine, localcellPatternLine.replace(' 4)', ' 5)'), ' asks for one part of 4, the length of the matrix'],
    ['asks for one part in every entry', localcellPatternLine, localcellPatternLine.replace('"$part"', '1'), ' asks for the tests of its own part'],
    ['sets its part by hand', localcellPartLine, 'part=1', ' takes its part only from the matrix'],
    ['ignores a failed test helper', localcellPatternLine, `${localcellPatternLine} || true`,
      ': only a plain assignment of the pattern ends the step when its helper fails'],
    ['exports the pattern', localcellPatternLine, `export ${localcellPatternLine}`,
      ': only a plain assignment of the pattern ends the step when its helper fails'],
    ['loses the test helper', `${localcellPatternLine}\n`, '', ' asks scripts/ci-localcell-tests.sh once'],
    ['writes its pattern as a literal', localcellFilter, "-run '^(TestCell)$'", ": go test takes its filter only from the helper's pattern"],
    ['runs every test in every part', `${localcellFilter} \\\n  `, '', ": go test takes its filter only from the helper's pattern"],
    ['skips a test', localcellFilter, `${localcellFilter} -skip '^TestCell$'`, ": go test takes its filter only from the helper's pattern"],
    ['changes its pattern before the tests', `${localcellPatternLine}\n`, `${localcellPatternLine}\npattern="\${pattern%%|*})$"\n`,
      ' runs exactly the selection, the list, the tests and the coverage report'],
  ].map(([name, before, after, text]) => [`go-rest-localcell ${name}`, data => {
    const step = goRestStepOf(data, 'go-rest-localcell');
    assert.equal(step.run.split(before).length, 2, `The step has one place to break: ${name}`);
    step.run = step.run.replace(before, () => after);
  }, new RegExp(`^go-rest-localcell: test Local Cell package${escapeRegExp(text)}(?:\\n|$)`)]),
  ['go-rest-localcell parts upload under one artifact name', data => {
    goRestUpload(data['ci.yml'], 'go-rest-localcell').with.name = 'go-coverage-rest-localcell';
  }, /^go-rest-localcell: uploads its coverage as go-coverage-rest-localcell-\$\{\{ matrix\.part \}\}(?:\n|$)/],
  ['go-rest-localcell parts upload the profile of part 1', data => {
    goRestUpload(data['ci.yml'], 'go-rest-localcell').with.path = '${{ runner.temp }}/go-coverage-rest-localcell-1.out';
  }, /^go-rest-localcell: uploads the profile its tests wrote(?:\n|$)/],
  ['test helper self-test leaves CI', data => {
    const job = data['ci.yml'].jobs['helm-full'];
    job.steps = job.steps.filter(step => step.run !== localcellSelfTest);
  }, /^ci\.yml runs the test helper's self-test once, in helm-full(?:\n|$)/],
  ['package helper self-test leaves CI', data => {
    const job = data['ci.yml'].jobs['helm-full'];
    job.steps = job.steps.filter(step => step.run !== goRestSelfTest);
  }, /^ci\.yml runs the package helper's self-test once, in helm-full(?:\n|$)/],
  // CI-WALL-8: release runs the same split, and its go gate waits for both sides.
  ...goRestSides.flatMap(({job: id, step: name, mode}) => {
    const job = escapeRegExp(`release.yml ${id}`);
    const label = `${job}: ${escapeRegExp(name)}`;
    const selects = new RegExp(`^${label} lists its packages only through scripts\\/ci-go-rest-packages\\.sh ${mode}(?:\\n|$)`);
    const flags = new RegExp(`^${label} runs go test with the flags of ci\\.yml(?:\\n|$)`);
    const environment = new RegExp(`^${label} has the environment of ci\\.yml(?:\\n|$)`);
    const settings = new RegExp(`^${job}: the job has the runner, matrix, service and permissions of ci\\.yml`);
    const other = mode === 'rest' ? 'localcell' : 'rest';
    const change = (data, edit) => { const step = goRestStepOf(data, id, 'release.yml'); step.run = edit(step.run); };
    return [
      [`release loses ${id}`, data => { delete data['release.yml'].jobs[id]; },
        new RegExp(`^Missing non-store Go job in release\\.yml: ${escapeRegExp(id)}(?:\\n|$)`)],
      [`release ${id} selects mode ${other}`, data => change(data, run => run.replace(goRestSelection(mode), goRestSelection(other))), selects],
      [`release ${id} back on the inline package listing`, data => change(data, run => run.replace(goRestSelection(mode), inlineNonStoreSelection)), selects],
      ...goRestFlags.map(flag => [`release ${id} drops ${flag}`, data => change(data, run => dropRunLine(run, flag)), flags]),
      [`release ${id} back on a 45-minute limit`, data => change(data, run => run.replace('-timeout=60m', '-timeout=45m')), flags],
      [`release ${id} filters its tests with -run`, data => change(data, run => run.replace('go test "${packages[@]}"', 'go test "${packages[@]}" -run TestLocal')), flags],
      ...['WITSELF_TEST_DATABASE_URL', ...goRestRequirements].map(variable => [`release ${id} loses ${variable}`, data => {
        delete goRestStepOf(data, id, 'release.yml').env[variable];
      }, environment]),
      [`release ${id} gains a variable`, data => { goRestStepOf(data, id, 'release.yml').env.WITSELF_TEST_DISPOSABLE_CLUSTER = '1'; }, environment],
      [`release ${id} ignores a test failure`, data => { goRestStepOf(data, id, 'release.yml')['continue-on-error'] = true; },
        new RegExp(`^${label} is the step of ci\\.yml, comments apart(?:\\n|$)`)],
      [`release ${id} uploads without failing on a missing profile`, data => {
        delete goRestUpload(data['release.yml'], id).with['if-no-files-found'];
      }, new RegExp(`^${job}: uploads its coverage as ci\\.yml does(?:\\n|$)`)],
      [`release ${id} loses its database service`, data => { delete data['release.yml'].jobs[id].services; }, settings],
      [`release ${id} can be skipped`, data => { data['release.yml'].jobs[id].if = "github.event_name == 'push'"; }, settings],
      [`release ${id} inherits the workflow's write permissions`, data => { delete data['release.yml'].jobs[id].permissions; }, settings],
    ];
  }),
  ['release sets a variable for every job', data => { data['release.yml'].env = {WITSELF_TEST_DISPOSABLE_CLUSTER: '1'}; },
    /^release\.yml: the workflow's env is that of ci\.yml(?:\n|$)/],
  ...[
    ['loses a part', strategy => { strategy.matrix.part.pop(); }],
    ['runs a part twice', strategy => { strategy.matrix.part[3] = 3; }],
    ['cancels its parts at the first failure', strategy => { strategy['fail-fast'] = true; }],
    ['leaves fail-fast to its default', strategy => { delete strategy['fail-fast']; }],
  ].map(([name, edit]) => [`release go-rest-localcell ${name}`, data => edit(data['release.yml'].jobs['go-rest-localcell'].strategy),
    /^release\.yml go-rest-localcell: the job has the runner, matrix, service and permissions of ci\.yml/]),
  ['release go-rest gains a matrix', data => { data['release.yml'].jobs['go-rest'].strategy = structuredClone(localcellStrategy); },
    /^release\.yml go-rest: the job has the runner, matrix, service and permissions of ci\.yml/],
  ['release go-rest-localcell asks for five parts', data => {
    const step = goRestStepOf(data, 'go-rest-localcell', 'release.yml');
    step.run = step.run.replace(localcellPatternLine, () => localcellPatternLine.replace(' 4)', ' 5)'));
  }, /^release\.yml go-rest-localcell: test Local Cell package is the step of ci\.yml, comments apart(?:\n|$)/],
  ['release go-rest-localcell writes its pattern as a literal', data => {
    const step = goRestStepOf(data, 'go-rest-localcell', 'release.yml');
    step.run = step.run.replace(localcellFilter, () => "-run '^(TestCell)$'");
  }, /^release\.yml go-rest-localcell: test Local Cell package runs go test with the flags of ci\.yml(?:\n|$)/],
  ['release go-rest-localcell parts upload under one artifact name', data => {
    goRestUpload(data['release.yml'], 'go-rest-localcell').with.name = 'go-coverage-rest-localcell';
  }, /^release\.yml go-rest-localcell: uploads its coverage as ci\.yml does(?:\n|$)/],
  ['release go-rest-localcell loses its build step', data => {
    const job = data['release.yml'].jobs['go-rest-localcell'];
    job.steps = job.steps.filter(step => step.name !== 'build');
  }, /^release\.yml go-rest-localcell: the steps are those of ci\.yml, comments apart(?:\n|$)/],
  ...Object.entries(releaseGoGates).flatMap(([id, variable]) => {
    const check = data => data['release.yml'].jobs.go.steps[0];
    return [
      [`release go stops needing ${id}`, data => {
        data['release.yml'].jobs.go.needs = data['release.yml'].jobs.go.needs.filter(dependency => dependency !== id);
      }, new RegExp(`^release\\.yml go: needs ${escapeRegExp(id)}(?:\\n|$)`)],
      [`release go stops reading the result of ${id}`, data => { delete check(data).env[variable]; },
        new RegExp(`^release\\.yml go: ${variable} is the result of ${escapeRegExp(id)}(?:\\n|$)`)],
      [`release go stops testing the result of ${id}`, data => { check(data).run = check(data).run.replace(` "$${variable}"`, ''); },
        new RegExp(`^release\\.yml go: the loop tests the result of ${escapeRegExp(id)}(?:\\n|$)`)],
    ];
  }),
  ...[
    ['selects another Go version', steps => { steps.find(step => step.uses?.startsWith('actions/setup-go@')).with = {'go-version': '1.26.0'}; }],
    ['loses its Node set-up', steps => { steps.splice(steps.findIndex(step => step.uses?.startsWith('actions/setup-node@')), 1); }],
    ['tests another ref', steps => { steps[0].with = {ref: 'main'}; }],
    ['loses its build step', steps => { steps.splice(steps.findIndex(step => step.name === 'build'), 1); }],
    ['sets a variable in an earlier step', steps => { steps.splice(3, 0, {name: 'prepare', run: 'echo WITSELF_TEST_X=1 >> "$GITHUB_ENV"'}); }],
  ].map(([name, edit]) => [`release go-rest ${name}`, data => edit(data['release.yml'].jobs['go-rest'].steps),
    /^release\.yml go-rest: the steps but golangci-lint are those of ci\.yml, comments apart(?:\n|$)/]),
  ['release go does not report a failed gate', data => { delete data['release.yml'].jobs.go.if; },
    /^release\.yml go: reports when a gate did not succeed(?:\n|$)/],
  ['release go checks its results in a shell that runs nothing', data => { data['release.yml'].jobs.go.steps[0].shell = 'bash -n {0}'; },
    /^release\.yml go: the check runs in the default shell/],
  ['release goreleaser runs past a failed gate', data => { data['release.yml'].jobs.goreleaser.if = '${{ always() }}'; },
    /^release\.yml goreleaser: waits for go and has no condition(?:\n|$)/],
  ['release promote-latest runs past a failed release', data => { data['release.yml'].jobs['promote-latest'].if = "always() && github.event_name == 'push'"; },
    /^release\.yml promote-latest: waits for goreleaser and has no status function/],
  ['release go passes a skipped gate', data => {
    const [check] = data['release.yml'].jobs.go.steps;
    check.run = check.run.replace('if [ "$result" != success ]; then', 'if [ "$result" = failure ]; then');
  }, /^release\.yml go: a result other than success fails the check(?:\n|$)/],
  // CI and release both run the store tests with two workers.
  // The allocator creates the second worker's database before the tests run.
  ['store step loses create', data => { spliceStoreRunLines(data, ciStoreCreate, 1, []); }, storeRejection(storeText.oneCreate)],
  ['store step calls create after go test', data => { moveStoreRunLines(data, ciStoreCreate, 1, '|| test_status=$?'); },
    storeRejection(storeText.createBeforeTests)],
  ['store step creates for three workers', data => { editStoreRun(data, 'ci.yml', '-workers 2 || exit $?', '-workers 3 || exit $?'); },
    storeRejection(storeText.createCount)],
  ['store runner without -workers', data => { editStoreRun(data, 'ci.yml', ' -workers 2 -allocation ', ' -allocation '); },
    storeRejection(storeText.workers)],
  ['store runner on one worker', data => { editStoreRun(data, 'ci.yml', ' -workers 2 -allocation ', ' -workers 1 -allocation '); },
    storeRejection(storeText.workerCount)],
  ['store runner without -allocation', data => { editStoreRun(data, 'ci.yml', String.raw` -allocation \"$allocation_dir/allocation\"`, ''); },
    storeRejection(storeText.allocation)],
  ['store runner reads an allocation outside create\'s directory', data => {
    editStoreRun(data, 'ci.yml', String.raw`\"$allocation_dir/allocation\"`, String.raw`\"$RUNNER_TEMP/allocation\"`);
  }, storeRejection(storeText.allocationFile)],
  ['store step loses drop', data => { spliceStoreRunLines(data, ciStoreDrop[0], 4, []); }, storeRejection(storeText.oneDrop)],
  ['store step drops before go test', data => { moveStoreRunLines(data, ciStoreDrop[0], 4, 'test_status=0'); },
    storeRejection(storeText.dropAfterTests)],
  ['store step drops only after passing tests: failing tests end the step', data => {
    editStoreRun(data, 'ci.yml', '|| test_status=$?', '|| exit $?');
  }, storeRejection(storeText.testStatus)],
  ['store step drops only after passing tests: the tests\' status ends the step first', data => {
    moveStoreRunLines(data, ciStoreDrop[0], 4, ciStoreStatusExit);
  }, storeRejection(storeText.dropBeforeExit)],
  ['store step ignores a failed drop', data => {
    spliceStoreRunLines(data, ciStoreDrop[0], 4, ['"$RUNNER_TEMP/storealloc" drop -dir "$allocation_dir" || true']);
  }, storeRejection(storeText.dropIgnored)],
  ['store step loses the failed drop\'s line', data => { editStoreRun(data, 'ci.yml', `${ciStoreDrop[1]}\n`, ':\n'); },
    storeRejection(storeText.dropLine)],
  ['store step passes after a failed drop', data => { editStoreRun(data, 'ci.yml', 'then test_status=1; fi', 'then :; fi'); },
    storeRejection(storeText.dropFails)],
  ['store step ignores a failed create', data => { editStoreRun(data, 'ci.yml', '-workers 2 || exit $?', '-workers 2 || true'); },
    storeRejection(storeText.createFailure)],
  ['store step loses the tests\' status', data => { spliceStoreRunLines(data, ciStoreStatusExit, 1, []); },
    storeRejection(storeText.statusExit)],
  ['store step loses the ledger check', data => { spliceStoreRunLines(data, storeLedgerCheck, 1, []); }, storeRejection(storeText.ledger)],
  ['store step checks the ledger before drop', data => { moveStoreRunLines(data, storeLedgerCheck, 1, '|| test_status=$?'); },
    storeRejection(storeText.ledgerAfter)],
  ['store allocator built from another package', data => {
    editStoreRun(data, 'ci.yml', '"$RUNNER_TEMP/storealloc" ./internal/tools/storealloc', '"$RUNNER_TEMP/storealloc" ./internal/tools/storetest');
  }, storeRejection(storeText.allocatorBuild)],
  ...ciStoreFlags.map(flag => [`store tests lose ${flag}`, data => {
    const step = storeStepOf(data, 'ci.yml');
    step.run = dropRunLine(step.run, flag);
  }, storeRejection(storeText.flag(flag))]),
  ['store tests lose their coverage profile', data => {
    const step = storeStepOf(data, 'ci.yml');
    step.run = dropRunLine(step.run, ciStoreProfile);
  }, storeRejection(storeText.profile)],
  ['store tests filtered by -run', data => { editStoreRun(data, 'ci.yml', '  -race \\\n', "  -race \\\n  -run '^TestStore' \\\n"); },
    storeRejection(storeText.filters)],
  ['store worker count read from the environment', data => {
    editStoreRun(data, 'ci.yml', '-workers 2 || exit $?', '-workers "$STORE_TEST_WORKERS" || exit $?');
    editStoreRun(data, 'ci.yml', ' -workers 2 -allocation ', ' -workers $STORE_TEST_WORKERS -allocation ');
    storeStepOf(data, 'ci.yml').env.STORE_TEST_WORKERS = '2';
  }, storeRejection(storeText.countFromEnvironment)],
  ['store step skipped', data => { storeStepOf(data, 'ci.yml').if = 'false'; }, storeRejection(storeText.skipped)],
  ['store step ignores a failure', data => { storeStepOf(data, 'ci.yml')['continue-on-error'] = true; }, storeRejection(storeText.ignored)],
  ['store step reuses a fixed allocation directory', data => {
    editStoreRun(data, 'ci.yml', ciStoreDirectory, 'allocation_dir="$RUNNER_TEMP/store-allocation"; mkdir -p -- "$allocation_dir"');
  }, storeRejection(storeText.newDirectory)],
  ['store drop names another directory', data => { editStoreRun(data, 'ci.yml', 'drop -dir "$allocation_dir"', 'drop -dir "$RUNNER_TEMP"'); },
    storeRejection(storeText.dropDirectory)],
  ['store step ignores a failed allocator build', data => {
    editStoreRun(data, 'ci.yml', "echo 'store-allocation: FAIL build failed' >&2\n  exit 1\n", "echo 'store-allocation: FAIL build failed' >&2\n  true\n");
  }, storeRejection(storeText.lines)],
  ['store step environment changed', data => { delete storeStepOf(data, 'ci.yml').env.WITSELF_TEST_REQUIRE_NODE; }, storeRejection(storeText.env)],
  ['store step loses the coverage summary', data => { spliceStoreRunLines(data, storeCover, 1, []); }, storeRejection(storeText.coverLast)],
  ['go-store gains a step before the memory steps', data => {
    const steps = data['ci.yml'].jobs['go-store'].steps;
    steps.splice(steps.findIndex(step => step.name === 'test store') + 1, 0, {name: 'drop leftover databases', run: 'true'});
  }, storeRejection(storeText.steps)],
  ['release store timeout back to 45m', data => {
    editStoreRun(data, 'release.yml', '-timeout=60m', '-timeout=45m');
  }, storeRejection(storeText.releaseParity)],
  ['release store runner loses its worker count', data => {
    editStoreRun(data, 'release.yml', ' -workers 2 -allocation ', ' -allocation ');
  }, storeRejection(storeText.releaseParity)],
  ['release store step loses the allocation drop block', data => {
    const [open, message, status, close] = ciStoreDrop;
    editStoreRun(data, 'release.yml', `${open}\n  ${message}\n  ${status}\n${close}\n`, '');
  }, storeRejection(storeText.releaseParity)],
  ['store step self-test leaves CI', data => {
    const job = data['ci.yml'].jobs['helm-full'];
    job.steps = job.steps.filter(step => step.run !== storeStepSelfTest);
  }, storeRejection(storeText.selfTest)],
  ['store step self-test skipped', data => {
    data['ci.yml'].jobs['helm-full'].steps.find(step => step.run === storeStepSelfTest).if = 'false';
  }, storeRejection(storeText.selfTestRuns)],
  ['release store step gains an extra command', data => {
    editStoreRun(data, 'release.yml', storeLedgerCheck, `echo 'extra store output'\n${storeLedgerCheck}`);
  }, storeRejection(storeText.releaseParity)],
  ['release store runner uses 64 workers', data => {
    editStoreRun(data, 'release.yml', ' -workers 2 -allocation ', ' -workers 64 -allocation ');
  }, storeRejection(storeText.releaseParity)],
  ['main pushes share a cancellation or queue group', data => { data['ci.yml'].concurrency.group = 'ci-${{ github.ref }}'; }],
  ['concurrency cancellation disabled', data => { data['ci.yml'].concurrency['cancel-in-progress'] = false; }],
  ['missing Go application dependency', data => { data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(id => id !== 'go-store'); }],
  ['missing required website dependency', data => { data['ci.yml'].jobs.helm.needs = data['ci.yml'].jobs.helm.needs.filter(id => id !== 'website'); }],
  ...Object.keys(wrapperDependencies).map(id => [
    `missing required documentation dependency from ${id}`,
    data => { data['ci.yml'].jobs[id].needs = data['ci.yml'].jobs[id].needs.filter(dependency => dependency !== 'docs'); },
  ]),
  ...Object.keys(wrapperDependencies).map(id => [
    `missing required app dependency from ${id}`,
    data => { data['ci.yml'].jobs[id].needs = data['ci.yml'].jobs[id].needs.filter(dependency => dependency !== 'apple'); },
  ]),
  ['wrong app output forwarding', data => { data['ci.yml'].jobs.changes.outputs.apple = '${{ steps.scope.outputs.apple_only }}'; }],
  ['missing app-only output', data => { delete data['ci.yml'].jobs.changes.outputs.apple_only; }],
  ['mixed app validation skipped', data => { data['ci.yml'].jobs.apple.if = "needs.changes.outputs.apple_only == 'true'"; }],
  ['app validation follows the application lane', data => { data['ci.yml'].jobs.apple.if = "needs.changes.outputs.application == 'true'"; }],
  ['different local and CI app gate', data => { data['ci.yml'].jobs.apple.steps.at(-1).run = 'echo passed'; }],
  ['app failure ignored', data => { data['ci.yml'].jobs.apple.steps.at(-1)['continue-on-error'] = true; }],
  ['app check skipped', data => { data['ci.yml'].jobs.apple.steps.at(-1).if = 'false'; }],
  ['app job failure ignored', data => { data['ci.yml'].jobs.apple['continue-on-error'] = true; }],
  ['app job claims an Xcode it does not have', data => { data['ci.yml'].jobs.apple.steps.at(-1).env = {WITSELF_TEST_REQUIRE_XCODE: '0'}; }],
  ['app job gains a secret', data => { data['ci.yml'].jobs.apple.env = {TOKEN: '${{ secrets.CLOUDFLARE_API_TOKEN }}'}; }],
  ['missing static analysis dependency', data => { data['ci.yml'].jobs.go.needs = data['ci.yml'].jobs.go.needs.filter(id => id !== 'static-analysis'); }],
  ['wrong docs output forwarding', data => { data['ci.yml'].jobs.changes.outputs.docs = '${{ steps.scope.outputs.website }}'; }],
  ['missing docs-only output', data => { delete data['ci.yml'].jobs.changes.outputs.docs_only; }],
  ['wrong docs index output forwarding', data => { data['ci.yml'].jobs.changes.outputs.docs_index = '${{ steps.scope.outputs.docs }}'; }],
  ['mixed documentation validation skipped', data => { data['ci.yml'].jobs.docs.if = "needs.changes.outputs.docs_only == 'true'"; }],
  ['different local and CI documentation gate', data => { data['ci.yml'].jobs.docs.steps.at(-1).run = 'echo passed'; }],
  ['documentation failure ignored', data => { data['ci.yml'].jobs.docs.steps.at(-1)['continue-on-error'] = true; }],
  ['documentation check skipped', data => { data['ci.yml'].jobs.docs.steps.at(-1).if = 'false'; }],
  ['documentation job failure ignored', data => { data['ci.yml'].jobs.docs['continue-on-error'] = true; }],
  ['research-only docs installs Go', data => { delete data['ci.yml'].jobs.docs.steps.find(step => step.uses?.startsWith('actions/setup-go@')).if; }],
  ['documentation index guard loses Go setup', data => { data['ci.yml'].jobs.docs.steps = data['ci.yml'].jobs.docs.steps.filter(step => !step.uses?.startsWith('actions/setup-go@')); }],
  ['documentation starts a database', data => { data['ci.yml'].jobs.docs.services = {postgres: {image: 'postgres'}}; }],
  ['skipped required wrapper', data => { data['ci.yml'].jobs.go.if = "needs.changes.outputs.application == 'true'"; }],
  ['lost dependency result forwarding', data => { data['ci.yml'].jobs.go.steps.at(-1).env.NEEDS_JSON = '{}'; }],
  ['ignored required gate failure', data => { data['ci.yml'].jobs.helm.steps.at(-1)['continue-on-error'] = true; }],
  ['broad application skip', data => { data['ci.yml'].jobs['go-store'].if = "github.event_name == 'push'"; }],
  ['provider failure hidden by success condition', data => { data['ci.yml'].jobs['provider-contract-evidence'].if = "success() && needs.changes.outputs.application == 'true'"; }],
  ['provider native target removed', data => { data['ci.yml'].jobs['provider-integration-contract'].strategy.matrix.include.pop(); }],
  ['renderer ARM runner lost', data => { data['ci.yml'].jobs['avatar-renderer-portability-full'].strategy.matrix.include[1].runner = 'ubuntu-24.04'; }],
  ['CI workflow path filtering', data => { data['ci.yml'].on.push.paths = ['web/product/**']; }],
  ['shallow classifier history', data => { data['ci.yml'].jobs.changes.steps[0].with['fetch-depth'] = 1; }],
  ['classifier errors ignored', data => { data['ci.yml'].jobs.changes.steps.at(-1)['continue-on-error'] = true; }],
  ['documentation checker regressions omitted', data => { data['ci.yml'].jobs.changes.steps.find(step => step.run === testCommand).run = testCommand.replace(' scripts/check-docs.test.mjs', ''); }],
  ['reusable validation credential', data => { data['product-site-checks.yml'].jobs.validate.env = {TOKEN: '${{ secrets.CLOUDFLARE_API_TOKEN }}'}; }],
  ['different local and CI website gate', data => { data['product-site-checks.yml'].jobs.validate.steps.at(-1).run = 'echo passed'; }],
  ['publication path filtering', data => { data['product-site.yml'].on.push.paths = ['web/product/**']; }],
  ['publication ignores failed validation', data => { data['product-site.yml'].jobs.deploy.if = data['product-site.yml'].jobs.deploy.if.replace("needs.validate.result == 'success' &&", ''); }],
  ['publication allows mixed main pushes', data => { data['product-site.yml'].jobs.deploy.if = data['product-site.yml'].jobs.deploy.if.replace(" && needs.changes.outputs.website_only == 'true'", ''); }],
  ['publication allows manual validation-only dispatch', data => { data['product-site.yml'].jobs.deploy.if = data['product-site.yml'].jobs.deploy.if.replace(' && inputs.publish', ''); }],
  ['publication loses main restriction', data => { data['product-site.yml'].jobs.deploy.if = data['product-site.yml'].jobs.deploy.if.replace("github.ref == 'refs/heads/main' &&", ''); }],
  ['publication loses validation dependency', data => { data['product-site.yml'].jobs.deploy.needs = ['changes']; }],
  ['publication accepts stale queued commit', data => { data['product-site.yml'].jobs.deploy.steps = data['product-site.yml'].jobs.deploy.steps.filter(step => step.name !== 'Require the current main commit before publication'); }],
];

for (const [name, mutate, rejection] of mutations) {
  test(`rejects mutation: ${name}`, () => {
    const changed = structuredClone(workflows);
    mutate(changed);
    assert.notDeepEqual(changed, workflows, 'Mutation must change its intended target');
    assert.throws(() => assertWorkflowContracts(changed), error => {
      assert(error instanceof assert.AssertionError, `The contract must reject the mutation, not stop on ${error.name}`);
      if (rejection) assert.match(stripVTControlCharacters(error.message), rejection);
      return true;
    });
  });
}


test('capture principal job owns its service and requires every executable principal proof', () => {
  const ci = workflows['ci.yml'];
  const job = ci.jobs['go-capture-principals'];
  assert(job, 'Missing capture principal proof job');
  needs(job, ['changes'], 'capture principal proof');
  assert.equal(expression(job.if), "needs.changes.outputs.application == 'true'");
  assert.equal(job['runs-on'], 'ubuntu-24.04');
  assert.equal(job['timeout-minutes'], 35);
  assert.deepEqual(job.permissions, {contents: 'read'});
  assert.deepEqual(job.services, ci.jobs['go-store'].services);
  assert.equal(job.env.GOTOOLCHAIN, 'local');
  assert.equal(job.env.WITSELF_TEST_DISPOSABLE_CLUSTER, '1');
  assert.equal(job.env.WITSELF_TEST_REQUIRE_DATABASE, '1');
  assert.equal(job.env.WITSELF_TEST_DATABASE_URL, ci.jobs['go-store'].env.WITSELF_TEST_DATABASE_URL);
  for (const prefix of ['actions/checkout@', 'actions/setup-go@', 'actions/setup-node@']) {
    assert.equal(action(job, prefix, 'capture principal proof').uses, action(ci.jobs['go-store'], prefix, 'store proof').uses);
  }
  const commands = job.steps.filter(step => step.run);
  assert.equal(commands.length, 3);
  // CI round 2 on #875: with the module cache cold, `go: downloading …` from the go tool's stderr entered the
  // merged proof stream and the checker rejected an otherwise all-pass run. Warm the cache first, in its own step.
  assert.equal(commands[0].run, 'go mod download');
  assert.equal(commands[0].shell, undefined);
  assert.equal(commands[1].run, 'node --test scripts/ci-go-test-json-check.test.mjs');
  assert.equal(commands[2].shell, 'bash');
  assert.match(commands[2].run, /go test -json \.\/internal\/store -run 'SyncPrincipal' -count=1 -timeout=25m/);
  const checker = commands[2].run
    .split(/\r?\n/u)
    .filter((line) => /^\s*node scripts\/ci-go-test-json-check\.mjs\s/u.test(line));
  assert.match(checker[0] ?? "", /\s--package github\.com\/witwave-ai\/witself\/internal\/store(?:\s|$)/u);
  const required = checker.flatMap((line) =>
    [...line.matchAll(/\s--require\s+([\w,]+)(?=\s|$)/gu)].map((match) => match[1]));
  assert.deepEqual(
    { invocations: checker.length, required },
    { invocations: 1, required: ["TestSyncPrincipalSeparation,TestSyncPrincipalBypassDenied,TestSyncPrincipalDowngradeDenied,TestSyncPrincipalCapabilityRevocation,TestSyncPrincipalActivationTopology,TestSyncPrincipalDProcedureContract"] },
    "sync admission assertion failed at CI/PrincipalRequired/DProcedure",
  );
  assert.match(commands[2].run, /if \(\( go_exit != 0 \|\| parser_exit != 0 \)\); then exit 1; fi/);
  for (const step of job.steps) {
    assert.equal(step['continue-on-error'], undefined);
    assert.equal(step.if, undefined);
  }
  assert.equal(job['continue-on-error'], undefined);
  assert.equal(job.environment, undefined);
  assert(!JSON.stringify(job).includes('secrets.'));
});

const goFlagAllowList = [
  // A null line exempts the pin itself. Any other entry exempts the lines of its file that are exactly its
  // text. The test of the exemptions below holds this list: a new entry is added there too, with its reason.
  {path: 'scripts/ci-product-workflow.test.mjs', line: null},
];

// The two names and the command are matched whole, in any case of the letters A to Z: a letter of any
// script, a combining mark, a decimal digit or "_" directly before or after makes another word; any other
// number, like a superscript two, does not. Each letter is written in its two ASCII forms and a line is
// matched as it stands. Lowering a line first turns "\u0130" into "i" and a combining mark, which hid a
// letter that stood directly before a name, and the `i` flag together with `u` takes "\u017f" for "s".
const goFlagPatterns = [
  ['GOFLAGS', /(?<![\p{L}\p{M}\p{Nd}_])[Gg][Oo][Ff][Ll][Aa][Gg][Ss](?![\p{L}\p{M}\p{Nd}_])/u],
  ['GOENV', /(?<![\p{L}\p{M}\p{Nd}_])[Gg][Oo][Ee][Nn][Vv](?![\p{L}\p{M}\p{Nd}_])/u],
  ['go env -w', /(?<![\p{L}\p{M}\p{Nd}_])[Gg][Oo][ \t]+[Ee][Nn][Vv][ \t]+-[Ww](?![\p{L}\p{M}\p{Nd}_])/u],
];

function goFlagFindings(path, text, allowList = goFlagAllowList) {
  // A line ends at CRLF, at CR alone or at LF: YAML reads each as a line break.
  return text.split(/\r\n|\r|\n/).flatMap((line, index) => {
    if (allowList.some(entry => entry.path === path &&
        (entry.line === null || entry.line === line))) return [];

    return goFlagPatterns.filter(([, pattern]) => pattern.test(line))
      .map(([kind]) => ({path, line: index + 1, kind}));
  });
}

function goFlagReport(findings) {
  return findings.map(({path, line, kind}) => `${path}:${line}: ${kind}`).join('\n');
}

// What is scanned is what git lists, tracked or staged, below the directories that hold what CI runs, and
// the Makefile: the files a checkout has. A file that only one machine holds (installed packages, a
// coverage profile, an editor's backup) is not read, and a new file is read once it is staged.
function goFlagListed(base) {
  return execFileSync('git', ['ls-files', '-z', '--', '.github', 'scripts', 'Makefile'], {cwd: base, encoding: 'utf8'})
    .split('\0').filter(path => path !== '');
}

// Every listed file is read whole. One that cannot be read fails the scan and is named: a file removed
// from the working tree and not yet from the index, or a name that is not valid UTF-8.
function goFlagScan(base, paths) {
  return paths.flatMap(path => {
    let text;
    try {
      text = readFileSync(join(base, path), 'utf8');
    } catch (error) {
      throw new Error(`${path}: git lists this file and it cannot be read (${error.code}): restore it or stage its removal`, {cause: error});
    }
    return goFlagFindings(path, text);
  });
}

test('CI files do not set Go flags through the environment', () => {
  const paths = goFlagListed(root);
  assert(paths.includes('scripts/ci-product-workflow.test.mjs'),
    'git lists no pin below this directory: the scan needs the checkout it runs in');
  const findings = goFlagScan(root, paths);
  assert.equal(findings.length, 0,
    'Remove each occurrence, or add a reviewed exact-line entry to goFlagAllowList and explain why the step still runs every test.\n' + goFlagReport(findings));
});

test('the Go flag scan reads and reports every file git lists below the three places', () => {
  // The list is taken a second time here, apart from goFlagListed, and each listed name gets a copy of its
  // file with one more line at its end, in an empty directory. A scan that leaves a file out by its name,
  // its place, its depth, its size or how it begins, that stops before a file's end, or that reads one
  // without reporting it, loses that file's line; so does a list that is narrower than this one.
  const pin = 'scripts/ci-product-workflow.test.mjs';
  const listed = execFileSync('git', ['ls-files', '-z', '--', '.github', 'scripts', 'Makefile'], {cwd: root, encoding: 'utf8'})
    .split('\0').filter(Boolean);
  for (const [label, held] of [
    ['the pin', listed.includes(pin)],
    ['the Makefile', listed.includes('Makefile')],
    ['a workflow', listed.some(path => path.startsWith('.github/workflows/'))],
    ['a file directly below .github', listed.some(path => /^\.github\/[^/]+$/u.test(path))],
    ['a script below a directory of scripts', listed.some(path => /^scripts\/[^/]+\/[^/]+/u.test(path))],
  ]) assert(held, `git lists ${label}`);

  assert.deepEqual(goFlagListed(root), listed, 'the scan takes the same list');

  const base = mkdtempSync(join(tmpdir(), 'witself-goflags-'));
  try {
    const expected = [];
    for (const path of listed) {
      const text = readFileSync(join(root, path), 'utf8');
      const copy = `${text === '' || text.endsWith('\n') ? text : `${text}\n`}GOENV\n`;
      mkdirSync(dirname(join(base, path)), {recursive: true});
      writeFileSync(join(base, path), copy);
      if (path !== pin) expected.push(`${path}:${copy.split(/\r\n|\r|\n/).length - 1}: GOENV`);
    }
    // Only the added lines are asked for: a finding the repository itself holds belongs to the test above.
    const reported = new Set(goFlagReport(goFlagScan(base, goFlagListed(root))).split('\n'));
    assert.deepEqual(expected.filter(line => !reported.has(line)), [], 'files whose added line was not reported');
  } finally {
    rmSync(base, {recursive: true, force: true});
  }
});

test('the Go flag scan reads each listed file whole and exempts only the pin itself', () => {
  const base = mkdtempSync(join(tmpdir(), 'witself-goflags-'));
  try {
    const files = {
      'Makefile': 'test:\n\tGOFLAGS=-short go test ./...\n',
      '.github/workflows/ci.yml': 'env:\n  GOENV: /tmp/settings\n',
      '.github/actions/setup/action.yml': 'runs:\n  steps:\n    - run: go env -w GOFLAGS=-count=1\n',
      '.github/top.yml': 'env:\n  GOFLAGS: -short\n',
      // The same kind on two lines of one file, and another kind between them.
      'scripts/top.sh': 'export GOFLAGS=-short\necho ok\nexport GOENV=/tmp/settings\nGOFLAGS=-count=1 go test ./...\n',
      'scripts/lib/deep/er.sh': '\n\ngoflags=-short\n',
      'scripts/clean.sh': 'go test ./...\n',
      'scripts/ci-product-workflow.test.mjs': 'GOFLAGS GOENV go env -w\n',
      'scripts/lib/ci-product-workflow.test.mjs': 'GOENV\n',
      // Names a scan might treat apart: installed packages that someone has committed, no extension, a
      // leading dot on a file and on a directory, a space, an unusual ending.
      'scripts/tool/node_modules/package/index.js': 'process.env.GOFLAGS\n',
      'scripts/hooks/run': 'GOENV=off\n',
      'scripts/.hidden.sh': 'go env -w GOPROXY=off\n',
      '.github/.cache/step.yml': 'env:\n  GOFLAGS: -short\n',
      'scripts/vendor/testdata/build/dist/a b.TXT~': 'goenv\n',
      // The smallest file that can hold a finding: one line of five letters and no line end.
      'scripts/least': 'GOENV',
      // Lines that end at CR alone, and at CRLF, are counted like lines that end at LF.
      '.github/workflows/cr.yml': 'env:\r  GOENV: off\rjobs:\r  GOFLAGS: -short\r',
      'scripts/crlf.ps1': 'Write-Host ok\r\n$env:GOFLAGS = "-short"\r\n',
    };
    for (const [path, text] of Object.entries(files)) {
      mkdirSync(dirname(join(base, path)), {recursive: true});
      writeFileSync(join(base, path), text);
    }
    // A file that the list does not name is not read, wherever it lies.
    writeFileSync(join(base, 'scripts/unlisted.sh'), 'GOFLAGS\n');

    assert.equal(goFlagReport(goFlagScan(base, Object.keys(files).sort())), [
      '.github/.cache/step.yml:2: GOFLAGS',
      '.github/actions/setup/action.yml:3: GOFLAGS',
      '.github/actions/setup/action.yml:3: go env -w',
      '.github/top.yml:2: GOFLAGS',
      '.github/workflows/ci.yml:2: GOENV',
      '.github/workflows/cr.yml:2: GOENV',
      '.github/workflows/cr.yml:4: GOFLAGS',
      'Makefile:2: GOFLAGS',
      'scripts/.hidden.sh:1: go env -w',
      'scripts/crlf.ps1:2: GOFLAGS',
      'scripts/hooks/run:1: GOENV',
      'scripts/least:1: GOENV',
      'scripts/lib/ci-product-workflow.test.mjs:1: GOENV',
      'scripts/lib/deep/er.sh:3: GOFLAGS',
      'scripts/tool/node_modules/package/index.js:1: GOFLAGS',
      'scripts/top.sh:1: GOFLAGS',
      'scripts/top.sh:3: GOENV',
      'scripts/top.sh:4: GOFLAGS',
      'scripts/vendor/testdata/build/dist/a b.TXT~:1: GOENV',
    ].join('\n'));

    assert.throws(() => goFlagScan(base, ['scripts/clean.sh', 'scripts/gone.sh']),
      {message: 'scripts/gone.sh: git lists this file and it cannot be read (ENOENT): restore it or stage its removal'},
      'a listed file that cannot be read fails the scan and is named');
  } finally {
    rmSync(base, {recursive: true, force: true});
  }
});

test('a Go flag exemption covers one file whole or one exact line of one file', () => {
  const exempt = '  export GOFLAGS=-mod=readonly';
  const allowList = [
    {path: 'scripts/whole.sh', line: null},
    {path: 'scripts/one.sh', line: exempt},
  ];
  const text = `export GOENV=off\n${exempt}\n`;
  const report = (path, source) => goFlagReport(goFlagFindings(path, source, allowList));

  assert.equal(report('scripts/whole.sh', text), '', 'a null line exempts every line of its file');
  assert.equal(report('scripts/other/whole.sh', text),
    'scripts/other/whole.sh:1: GOENV\nscripts/other/whole.sh:2: GOFLAGS', 'and no file of the same name elsewhere');
  assert.equal(report('scripts/one.sh', text), 'scripts/one.sh:1: GOENV',
    'an exact line exempts that line and no other line of its file');
  assert.equal(report('scripts/one.sh', text.replaceAll('\n', '\r\n')), 'scripts/one.sh:1: GOENV',
    'also in a file whose lines end with a carriage return and a line feed');
  assert.equal(report('scripts/one.sh', text.replaceAll('\n', '\r')), 'scripts/one.sh:1: GOENV',
    'and in one whose lines end with a carriage return alone');
  assert.equal(report('scripts/two.sh', text), 'scripts/two.sh:1: GOENV\nscripts/two.sh:2: GOFLAGS',
    'and not the same text in another file');
  for (const [label, line] of [
    ['less space before it', exempt.slice(1)],
    ['text after it', `${exempt} # reviewed`],
    ['text before it', `x${exempt}`],
    ['a space after it', `${exempt} `],
    ['another case', exempt.toUpperCase()],
  ]) {
    assert.equal(report('scripts/one.sh', line), 'scripts/one.sh:1: GOFLAGS', `a line with ${label} is not the exempt line`);
  }

  assert.deepEqual(goFlagFindings('scripts/ci-product-workflow.test.mjs', text), [], 'the list in force exempts the pin');
  assert.deepEqual(goFlagAllowList, [{path: 'scripts/ci-product-workflow.test.mjs', line: null}],
    'and nothing else: an entry added to goFlagAllowList is added to this assertion too, with its reason beside it');
});

test('Go flag text matching covers environment spellings and word boundaries', () => {
  const path = '.github/workflows/example.yml';
  const positive = [
    ['workflow env', 'env:\n  GOFLAGS: -count=1', 2, ['GOFLAGS']],
    ['job env', 'jobs:\n  check:\n    env:\n      GOFLAGS: -count=1', 4, ['GOFLAGS']],
    ['step env', 'steps:\r\n  - env:\r\n      GOFLAGS: -count=1', 3, ['GOFLAGS']],
    ['shell export', 'run: |\n  export GOFLAGS=-count=1', 2, ['GOFLAGS']],
    ['shell inline assignment', 'GOFLAGS=-count=1 go test ./pkg', 1, ['GOFLAGS']],
    ['runner environment file', 'echo "GOFLAGS=-count=1" >> "$GITHUB_ENV"', 1, ['GOFLAGS']],
    ['PowerShell assignment', '$env:GOFLAGS = "-count=1"', 1, ['GOFLAGS']],
    ['lower case', 'goflags=-count=1', 1, ['GOFLAGS']],
    ['mixed case', 'GoFlAgS=-count=1', 1, ['GOFLAGS']],
    ['env command', 'env GOFLAGS=-count=1 go test ./pkg', 1, ['GOFLAGS']],
    ['step Go environment file', 'steps:\n  - env:\n      GOENV: /tmp/go-settings', 3, ['GOENV']],
    ['two kinds on one line', 'go env -w GOFLAGS=-count=1', 1, ['GOFLAGS', 'go env -w']],
    ['variable whitespace and case', 'Go  EnV\t-W GOMAXPROCS=2', 1, ['go env -w']],
    ['comment', '# GOENV is mentioned here', 1, ['GOENV']],
    ['shell expansions', 'echo "$GOFLAGS ${GOENV}"', 1, ['GOFLAGS', 'GOENV']],
    ['workflow expression', "if: env.GOFLAGS != ''", 1, ['GOFLAGS']],
    ['command at the end of a line', 'run: /usr/local/go/bin/go env -w', 1, ['go env -w']],
    ['lower-case file name', 'goenv=/tmp/go-settings', 1, ['GOENV']],
    ['upper-case command', 'GO ENV -W GOMAXPROCS=2', 1, ['go env -w']],
    ['a file name and a flag, not the command', 'goenv -w', 1, ['GOENV']],
  ];
  for (const [label, source, line, kinds] of positive) {
    assert.deepEqual(goFlagFindings(path, source), kinds.map(kind => ({path, line, kind})), label);
  }

  const negative = [
    'GOFLAG',
    'go env',
    'go env GOMODCACHE',
    'GOEXPERIMENT',
    'go test -mod=readonly ./pkg',
    'MYGOFLAGS',
    'GOFLAGS_EXTRA',
    '9GOENV',
    'GOENVIRONMENT',
    'éGOENV',
    'GOFLAGS٢',
    '_GOENV',
    'GOENV1',
    'GO_FLAGS',
    'GOFLAG\u017f',
    'cargo env -w',
    'égo env -w',
    'go env -write',
    'go env -wé',
    'go env -w_all',
    'go\u00a0env -w',
    'go env\u00a0-w',
    'go env-w',
    'go env - w',
    // A letter whose lower-case form is a letter and a combining mark, and a letter written as one.
    '\u0130GOFLAGS',
    '\u0130GOENV',
    '\u0130go env -w',
    'GOFLAGS\u0130',
    'e\u0301GOENV',
    'GOFLAGS\u0301',
    'go env -w\u0301',
  ];
  for (const source of negative) {
    assert.deepEqual(goFlagFindings(path, source), [], source);
  }

  // Each gap of the command takes spaces and tabs in any number, whatever the other gap holds.
  for (const gap of [' ', '  ', '\t', '\t\t', ' \t', '\t ']) {
    for (const source of [`go${gap}env -w`, `go env${gap}-w`, `go${gap}env${gap}-w`]) {
      assert.deepEqual(goFlagFindings(path, source), [{path, line: 1, kind: 'go env -w'}], `${JSON.stringify(source)}: the command`);
    }
  }

  // What stands directly before and after decides whether the text is the whole word.
  for (const [kind, text] of [['GOFLAGS', 'GOFLAGS'], ['GOENV', 'GOENV'], ['go env -w', 'go env -w']]) {
    for (const part of ['a', 'Z', 'é', 'ж', '\u0130', '\u0301', '5', '٢', '_']) {
      for (const source of [`${part}${text}`, `${text}${part}`]) {
        assert.deepEqual(goFlagFindings(path, source), [], `${source}: another word`);
      }
    }
    // The last one is a superscript two: a number, and no decimal digit.
    for (const mark of ['$', '{', '}', '.', '-', ':', '=', '"', "'", '/', '(', ')', ';', ' ', '\t', '\ufeff', '\u00b2']) {
      for (const source of [`${mark}${text}`, `${text}${mark}`]) {
        assert.deepEqual(goFlagFindings(path, source), [{path, line: 1, kind}], `${JSON.stringify(source)}: the whole word`);
      }
    }
  }
});

const standaloneJob = 'go-standalone-restart';
const standaloneNeighbors = {
  "go-capture-principals": "d99d4a96e6657f2b311c709a7e04ee32032b42bb25404397d88a3f5fbb259bf9",
  "go-capture-mixed": "c6b0d0b442326b269e054a42ee830839bb976e4ac8c3b2880cf3035b2837e956"
};
const standaloneSetup = "faf4103886cbc1f775847e5b172cfb9070c1f3008651e5ffeb40a3355e657ad5";
const standaloneService = {
  "postgres": {
    "image": "pgvector/pgvector:pg16",
    "env": {
      "POSTGRES_USER": "postgres",
      "POSTGRES_PASSWORD": "witself",
      "POSTGRES_DB": "codex_standalone_restart"
    },
    "ports": [
      "5599:5432"
    ],
    "options": "--health-cmd \"pg_isready -h 127.0.0.1 -p 5432 -U postgres -d codex_standalone_restart\" --health-interval 5s --health-timeout 3s --health-retries 10"
  }
};
const standaloneStepEnv = {
  "GOTOOLCHAIN": "local",
  "WITSELF_TEST_DATABASE_URL": "postgres://postgres:witself@127.0.0.1:5599/codex_standalone_restart",
  "WITSELF_TEST_REQUIRE_PACKAGE_DATABASE": "1",
  "WITSELF_TEST_STANDALONE_RESTART": "1"
};
const standaloneUnset = "unset PGHOST PGHOSTADDR PGPORT PGDATABASE PGUSER PGPASSWORD PGPASSFILE PGSERVICE PGSERVICEFILE PGOPTIONS WITSELF_TEST_STANDALONE_RESTART_BIN_DIR";
const standaloneProofName = "Prove standalone data survives process restart";
const standaloneBuilds = [
  'go build -buildvcs=true -o "$proof_dir/witself-server" ./cmd/witself-server > "$proof_dir/service-build.log" 2>&1 || exit 1',
  'go build -buildvcs=true -o "$proof_dir/witself" ./cmd/witself > "$proof_dir/cli-build.log" 2>&1 || exit 1',
];
const standaloneBuildInspection = '  go version -m "$1" > "$proof_dir/build-info.log" 2>&1 || return 1';
const standaloneCleanBuildMarker = '        modifications == 1 && modified == "vcs.modified=false" &&';
const standaloneTestCommand = 'WITSELF_TEST_STANDALONE_RESTART_BIN_DIR="$proof_dir" go test -json ./cmd/witself-server -count=1 -timeout=6m -run \'^TestStandaloneDataProcessRestart$\' > "$proof_dir/proof.json" 2>&1';
const standaloneCheckerCommand = 'node scripts/ci-go-test-json-check.mjs --standalone-restart --input "$proof_dir/proof.json" > "$proof_dir/checker.log" 2>&1';

function standaloneWorkflowDigest(value) {
  return createHash('sha256').update(JSON.stringify(value)).digest('hex');
}

function standaloneProofStep(ci) {
  return ci.jobs[standaloneJob].steps.at(-1);
}

function assertStandaloneService(ci) {
  const job = ci.jobs[standaloneJob];
  const names = Object.keys(ci.jobs);
  const position = names.indexOf(standaloneJob);
  assert(position > 0 && names[position - 1] === 'go-capture-principals' && names[position + 1] === 'go-capture-mixed',
    'standalone job position');
  for (const [neighbor, digest] of Object.entries(standaloneNeighbors)) {
    assert(standaloneWorkflowDigest(ci.jobs[neighbor]) === digest, 'standalone neighboring job changed');
  }
  assert(isDeepStrictEqual(Object.keys(job).sort(), ['if', 'needs', 'permissions', 'runs-on', 'services', 'steps', 'timeout-minutes']),
    'standalone job fields');
  assert(job.needs === 'changes' && job.if === "needs.changes.outputs.application == 'true'" && job['runs-on'] === "ubuntu-24.04",
    'standalone job scope and runner');
  assert(job['timeout-minutes'] === 25 && isDeepStrictEqual(job.permissions, {contents: 'read'}),
    'standalone job timeout and permissions');
  assert(isDeepStrictEqual(job.services, standaloneService), 'standalone isolated service');
  assert(isDeepStrictEqual(ci.jobs.go.needs, ['changes', 'website', 'docs', 'apple', ...wrapperDependencies.go]),
    'standalone exact aggregate dependencies');
  assert(standaloneWorkflowDigest(job.steps.slice(0, -1)) === standaloneSetup, 'standalone immutable setup');
}

function assertStandaloneBuilds(ci) {
  const {run} = standaloneProofStep(ci);
  const lines = run.split('\n');
  assert(isDeepStrictEqual(lines.filter(line => line.startsWith('go build ')), standaloneBuilds), 'standalone two checkout builds');
  assert(lines.includes('checkout_head=$(git rev-parse --verify HEAD 2>/dev/null) || fail') &&
    lines.includes('[ "$checkout_head" = "$GITHUB_SHA" ] || fail') &&
    lines.includes('  current_head=$(git rev-parse --verify HEAD 2>/dev/null) || return 1') &&
    lines.includes('  checkout_status=$(git status --porcelain=v1 --untracked-files=all --ignored 2>/dev/null) || return 1') &&
    lines.includes('  [ "$current_head" = "$checkout_head" ] && [ -z "$checkout_status" ]') &&
    lines.indexOf('clean_checkout || fail') < lines.indexOf(standaloneBuilds[0]) &&
    lines.indexOf('clean_checkout || fail') >= 0 &&
    lines.indexOf('clean_checkout || exit 1') > lines.indexOf(standaloneBuilds[1]),
  'standalone clean checkout fences');
  assert(lines.includes('go mod download > "$proof_dir/modules.log" 2>&1 || exit 1') &&
    lines.includes('verify_binary "$proof_dir/witself-server" github.com/witwave-ai/witself/cmd/witself-server || exit 1') &&
    lines.includes('verify_binary "$proof_dir/witself" github.com/witwave-ai/witself/cmd/witself || exit 1') &&
    run.includes('awk -v module_path="$2" -v revision="$checkout_head"'),
  'standalone independent binary verification');

  const verifierStart = lines.indexOf('verify_binary() {');
  const verifierEnd = lines.indexOf('}', verifierStart + 1);
  assert(verifierStart >= 0 && verifierStart === lines.lastIndexOf('verify_binary() {') &&
    verifierEnd > verifierStart, 'standalone binary metadata verifier definition');
  const verifier = lines.slice(verifierStart, verifierEnd + 1);
  assert(verifier.includes(standaloneBuildInspection), 'standalone exact binary metadata inspection');
  assert(verifier.includes(standaloneCleanBuildMarker), 'standalone single clean binary modification marker');
  assert(isDeepStrictEqual(verifier, [
    'verify_binary() {',
    '  [ -f "$1" ] && [ -x "$1" ] && [ ! -L "$1" ] || return 1',
    standaloneBuildInspection,
    '  awk -v module_path="$2" -v revision="$checkout_head" \'',
    '    $1 == "path" { paths++; path = $2 }',
    '    $1 == "build" && $2 ~ /^vcs[.]revision=/ { revisions++; built = $2 }',
    '    $1 == "build" && $2 ~ /^vcs[.]modified=/ { modifications++; modified = $2 }',
    '    $1 == "build" && $2 ~ /^GOOS=/ { systems++; target_os = $2 }',
    '    $1 == "build" && $2 ~ /^GOARCH=/ { architectures++; architecture = $2 }',
    '    END {',
    '      exit !(paths == 1 && path == module_path && revisions == 1 && built == "vcs.revision=" revision &&',
    standaloneCleanBuildMarker,
    '        systems == 1 && target_os == "GOOS=linux" && architectures == 1 && architecture == "GOARCH=amd64")',
    '    }',
    '  \' "$proof_dir/build-info.log" >/dev/null 2>&1',
    '}',
  ]), 'standalone binary metadata verifier conditions');
}

function assertStandaloneScope(ci) {
  const step = standaloneProofStep(ci);
  assert(isDeepStrictEqual(Object.keys(step).sort(), ['env', 'name', 'run', 'shell']) &&
    step.name === standaloneProofName && step.shell === 'bash', 'standalone proof step fields');
  assert(step.env.WITSELF_TEST_REQUIRE_PACKAGE_DATABASE === '1', 'standalone required package database companion');
  assert(isDeepStrictEqual(step.env, standaloneStepEnv), 'standalone exact proof environment');
  const lines = step.run.split('\n');
  assert(isDeepStrictEqual(lines.filter(line => line.startsWith('unset ')), [standaloneUnset]),
    'standalone conflicting environment overrides');
  const testLines = lines.filter(line => /\bgo test\b/u.test(line));
  assert(testLines.length === 1 && testLines[0].startsWith(standaloneTestCommand + ' || '), 'standalone exact test selector');
  const checkerLines = lines.filter(line => /\bnode scripts\/ci-go-test-json-check\.mjs\b/u.test(line));
  assert(checkerLines.length === 1 && checkerLines[0].startsWith(standaloneCheckerCommand + ' || '), 'standalone closed checker flags');
}

function assertStandaloneResults(ci) {
  const lines = standaloneProofStep(ci).run.split('\n');
  assert(lines[0] === 'umask 077' &&
    lines.includes('runner_temp=$(cd -- "$RUNNER_TEMP" 2>/dev/null && pwd -P) || fail') &&
    lines.includes('case "$runner_temp/" in "$checkout_dir/"*) fail ;; esac') &&
    lines.includes('proof_dir=$(mktemp -d "$runner_temp/witself-standalone-restart.XXXXXXXX" 2>/dev/null) || fail') &&
    lines.includes('  rm -rf -- "$proof_dir" 2>/dev/null && [ ! -e "$proof_dir" ] && [ ! -L "$proof_dir" ]') &&
    lines.includes('  if ! cleanup || [ "$proof_status" -ne 0 ]; then') &&
    lines.includes('trap finish EXIT') && lines.includes("trap 'exit 1' HUP INT TERM"), 'standalone private cleanup');
  assert(lines.includes('go_status=0') && lines.includes(standaloneTestCommand + ' || go_status=$?'),
    'standalone test process status');
  assert(lines.includes('checker_status=0') && lines.includes(standaloneCheckerCommand + ' || checker_status=$?'),
    'standalone checker process status');
  assert(lines.at(-2) === '[ "$go_status" -eq 0 ] && [ "$checker_status" -eq 0 ] && clean_checkout',
    'standalone combined statuses');
}

function assertStandaloneWorkflowRejections(check, cases) {
  for (const [reason, change] of cases) {
    const clean = structuredClone(workflows['ci.yml']);
    check(clean);
    const changed = structuredClone(clean);
    change(changed);
    assert.throws(() => check(changed), error => error.message === reason);
    check(clean);
  }
}

function changeStandaloneRun(ci, before, after) {
  const step = standaloneProofStep(ci);
  assert(step.run.includes(before), 'standalone mutation anchor');
  step.run = step.run.replace(before, after);
}

// Restrict the executable shell fixture to a local scratch directory and mock
// every Git, Go, and Node invocation in the workflow step.
const standaloneShellFixture = String.raw`
RUNNER_TEMP=$1
fixture=$2
GITHUB_SHA=checkout-revision
fixture_dirty=
if [ "$fixture" = dirty-before-build ]; then fixture_dirty=yes; fi

git() {
  case "$*" in
    'rev-parse --verify HEAD')
      if [ "$fixture" = other-head ]; then printf '%s\n' other-revision; else printf '%s\n' "$GITHUB_SHA"; fi ;;
    'status --porcelain=v1 --untracked-files=all --ignored')
      if [ -n "$fixture_dirty" ]; then printf '%s\n' '?? synthetic-file'; fi ;;
    *) return 1 ;;
  esac
}
go() {
  case "$1" in
    mod) [ "$2" = download ] ;;
    build)
      [ "$2" = -buildvcs=true ] && [ "$3" = -o ] || return 1
      : > "$4" && chmod 700 "$4" || return 1
      if [ "$fixture" = dirty-after-build ]; then fixture_dirty=yes; fi ;;
    version)
      local binary revision="$GITHUB_SHA"
      [ "$#" -eq 3 ] && [ "$2" = -m ] || return 1
      case "$3" in
        "$proof_dir/witself-server") binary=witself-server ;;
        "$proof_dir/witself") binary=witself ;;
        *) return 1 ;;
      esac
      case "$fixture:$binary" in
        stale-pair:*|stale-server:witself-server|stale-cli:witself) revision=stale-revision ;;
      esac
      printf 'path\tgithub.com/witwave-ai/witself/cmd/%s\n' "$binary" || return 1
      printf '\tbuild\tvcs.revision=%s\n' "$revision" || return 1
      case "$fixture" in
        "modified:$binary") printf '\tbuild\tvcs.modified=true\n' || return 1 ;;
        "missing:$binary") ;;
        "duplicate:$binary") printf '\tbuild\tvcs.modified=false\n\tbuild\tvcs.modified=false\n' || return 1 ;;
        *) printf '\tbuild\tvcs.modified=false\n' || return 1 ;;
      esac
      printf '\tbuild\tGOOS=linux\n\tbuild\tGOARCH=amd64\n' || return 1
      : > "$RUNNER_TEMP/metadata-$binary" ;;
    test)
      [ -d "$WITSELF_TEST_STANDALONE_RESTART_BIN_DIR" ] || return 1
      : > "$RUNNER_TEMP/test-called"
      printf '%s\n' 'private synthetic test output'
      [ "$fixture" != test-fails ] ;;
    *) return 1 ;;
  esac
}
node() {
  : > "$RUNNER_TEMP/checker-called"
  printf '%s\n' 'private synthetic checker output'
  [ "$fixture" != checker-fails ]
}
rm() {
  [ "$fixture" != cleanup-fails ] && command rm "$@"
}
`;

function assertStandaloneShell(fixture, {status, proofRan = true, cleaned = true, metadataBinaries}) {
  const directory = mkdtempSync(join(tmpdir(), 'standalone-workflow-'));
  try {
    const checkout = join(directory, 'checkout');
    const runner = join(directory, 'runner');
    mkdirSync(checkout, {mode: 0o700});
    mkdirSync(runner, {mode: 0o700});
    const result = spawnSync('bash', ['-c', standaloneShellFixture + standaloneProofStep(workflows['ci.yml']).run,
      'standalone fixture', runner, fixture], {cwd: checkout, encoding: 'utf8', timeout: 10000});
    assert.equal(result.status, status, fixture);
    const expected = status === 0 ? 'PASS: standalone restart proof\n' : 'FAIL: standalone restart proof\n';
    assert(result.stdout === expected && result.stderr === '', 'standalone fixed workflow summary');
    assert.equal(existsSync(join(runner, 'test-called')), proofRan, 'standalone test reached');
    assert.equal(existsSync(join(runner, 'checker-called')), proofRan, 'standalone checker reached');
    if (metadataBinaries) {
      const inspected = ['witself-server', 'witself'].filter(binary => existsSync(join(runner, 'metadata-' + binary)));
      assert(isDeepStrictEqual(inspected, metadataBinaries), 'standalone expected binary metadata emitted');
    }
    assert.equal(readdirSync(runner).every(name => !name.startsWith('witself-standalone-restart.')), cleaned,
      'standalone proof directory cleanup');
  } finally {
    rmSync(directory, {recursive: true, force: true});
  }
}

function contrastStandaloneShell(fixture, options) {
  assertStandaloneShell('clean', {status: 0});
  assertStandaloneShell(fixture, {status: 1, ...options});
  assertStandaloneShell('clean', {status: 0});
}

test('standalone restart job owns its service and exact aggregate dependency', () => {
  assertStandaloneService(workflows['ci.yml']);
  assertStandaloneWorkflowRejections(assertStandaloneService, [
    ['standalone exact aggregate dependencies', ci => { ci.jobs.go.needs = ci.jobs.go.needs.filter(name => name !== standaloneJob); }],
    ['standalone exact aggregate dependencies', ci => { ci.jobs.go.needs.push(standaloneJob); }],
    ['standalone exact aggregate dependencies', ci => { ci.jobs.go.needs.push('unrelated-job'); }],
    ['standalone isolated service', ci => { ci.jobs[standaloneJob].services.postgres.image = 'synthetic-drift'; }],
    ['standalone isolated service', ci => { ci.jobs[standaloneJob].services.postgres.ports.length = 0; }],
    ['standalone job timeout and permissions', ci => { ci.jobs[standaloneJob]['timeout-minutes']++; }],
    ['standalone immutable setup', ci => { ci.jobs[standaloneJob].steps[0].uses += '-drift'; }],
    ['standalone neighboring job changed', ci => { ci.jobs['go-capture-mixed'].steps.pop(); }],
  ]);

  const ci = workflows['ci.yml'];
  for (const [path, application] of [
    ['cmd/witself-server/server.go', true],
    ['docs/research/local-cell/implementation-plan.md', false],
    ['web/product/content.mjs', false],
  ]) {
    const scope = classifyChanges([{
      path, status: 'M', oldMode: '100644', newMode: '100644', oldOID: 'a'.repeat(40), newOID: 'b'.repeat(40),
    }]);
    assert.equal(scope.application, application);
    assert.equal(evaluateExpression(ci.jobs[standaloneJob].if, {'needs.changes.outputs.application': String(application)}),
      application);
    const outputs = Object.fromEntries(Object.entries(scope).filter(([key]) => key !== 'reason').map(([key, value]) => [key, String(value)]));
    const result = scope.application ? 'success' : 'skipped';
    const aggregate = {
      changes: {result: 'success', outputs},
      docs: {result: scope.docs ? 'success' : 'skipped'},
      website: {result: scope.website ? 'success' : 'skipped'},
      apple: {result: scope.apple ? 'success' : 'skipped'},
      ...Object.fromEntries(wrapperDependencies.go.map(id => [id, {result}])),
    };
    assert.doesNotThrow(() => assertGate(aggregate));
    const changed = {...aggregate, [standaloneJob]: {result: scope.application ? 'failure' : 'success'}};
    assert.throws(() => assertGate(changed), /Application gate did not match its scope: go-standalone-restart/u);
    assert.doesNotThrow(() => assertGate(aggregate));
  }
});

test('standalone restart job requires two clean builds at checkout HEAD', () => {
  assertStandaloneBuilds(workflows['ci.yml']);
  assertStandaloneWorkflowRejections(assertStandaloneBuilds, [
    ['standalone two checkout builds', ci => changeStandaloneRun(ci, standaloneBuilds[1], standaloneBuilds[0])],
    ['standalone two checkout builds', ci => changeStandaloneRun(ci, 'go build -buildvcs=true', 'go build -buildvcs=false')],
    ['standalone independent binary verification', ci => changeStandaloneRun(ci, 'revision="$checkout_head"', 'revision="$built"')],
    ['standalone clean checkout fences', ci => changeStandaloneRun(ci, 'clean_checkout || exit 1', ':')],
    ['standalone exact binary metadata inspection', ci => changeStandaloneRun(ci,
      standaloneBuildInspection, standaloneBuildInspection.replace('version -m', 'version -v'))],
    ['standalone single clean binary modification marker', ci => changeStandaloneRun(ci,
      standaloneCleanBuildMarker + '\n', '')],
  ]);
  for (const scenario of ['stale-pair', 'stale-server', 'stale-cli', 'other-head', 'dirty-before-build', 'dirty-after-build']) {
    contrastStandaloneShell(scenario, {proofRan: false});
  }
  for (const marker of ['modified', 'missing', 'duplicate']) {
    contrastStandaloneShell(marker + ':witself-server', {proofRan: false, metadataBinaries: ['witself-server']});
    contrastStandaloneShell(marker + ':witself', {proofRan: false, metadataBinaries: ['witself-server', 'witself']});
  }
});

test('standalone restart job scopes its environment and exact test selector', () => {
  assertStandaloneScope(workflows['ci.yml']);
  assertStandaloneWorkflowRejections(assertStandaloneScope, [
    ['standalone required package database companion', ci => { delete standaloneProofStep(ci).env.WITSELF_TEST_REQUIRE_PACKAGE_DATABASE; }],
    ['standalone exact proof environment', ci => { standaloneProofStep(ci).env.EXTRA_FIXTURE_OVERRIDE = '1'; }],
    ['standalone conflicting environment overrides', ci => changeStandaloneRun(ci, standaloneUnset, ':')],
    ['standalone exact test selector', ci => changeStandaloneRun(ci, '^TestStandaloneDataProcessRestart$', 'TestStandaloneDataProcessRestart')],
    ['standalone exact test selector', ci => changeStandaloneRun(ci, '-count=1 -timeout=6m', '-count=2 -timeout=6m')],
    ['standalone closed checker flags', ci => changeStandaloneRun(ci, '--standalone-restart', '--diagnose')],
  ]);
});

test('standalone restart job requires both process and checker success', () => {
  assertStandaloneResults(workflows['ci.yml']);
  assertStandaloneWorkflowRejections(assertStandaloneResults, [
    ['standalone test process status', ci => changeStandaloneRun(ci, ' || go_status=$?', ' | cat > /dev/null')],
    ['standalone checker process status', ci => changeStandaloneRun(ci, ' || checker_status=$?', ' || true')],
    ['standalone combined statuses', ci => changeStandaloneRun(ci, '[ "$go_status" -eq 0 ] && ', '')],
    ['standalone combined statuses', ci => changeStandaloneRun(ci, '[ "$checker_status" -eq 0 ] && ', '')],
    ['standalone private cleanup', ci => changeStandaloneRun(ci, 'trap finish EXIT', ':')],
  ]);
  contrastStandaloneShell('test-fails');
  contrastStandaloneShell('checker-fails');
  contrastStandaloneShell('cleanup-fails', {cleaned: false});
});

// A commit that changes only the brochure, the research documents or the WitSelf app has a green
// run in which the product's own checks did not run. scripts/nearest-application-run.sh tells the
// two kinds of run apart by one job. That holds only while GitHub reports the job under its key,
// once per run, and only the application path runs it.
function assertApplicationJob(ci, name) {
  const job = ci.jobs[name];
  assert(job, `ci.yml has no job ${name}`);
  assert.equal(job.name, undefined, `${name}: GitHub reports the job under its key`);
  assert.equal(job.strategy, undefined, `${name}: a run has one job of that name`);
  assert.equal(job.uses, undefined, `${name}: the job runs here, not in a called workflow`);
  assert.equal(job['continue-on-error'], undefined, `${name}: a failed step fails the job`);
  assert.equal(expression(job.if), "needs.changes.outputs.application == 'true'", `${name}: only the application path runs it`);
  assert.deepEqual(Object.keys(ci.jobs).filter(id => (ci.jobs[id].name ?? id) === name), [name], `${name}: no other job is reported under that name`);
  // The control plane's tests hold every tracked file to the rules of the release snapshot.
  const tests = job.steps.filter(step => String(step.run ?? '').split('\n').some(line => line.trim() === 'npm --prefix infra/cloudflare/control-plane test'));
  assert.equal(tests.length, 1, `${name}: runs the control plane's tests`);
  assert.equal(tests[0].if, undefined, `${name}: the control plane's tests are not conditional`);
  assert.equal(tests[0]['continue-on-error'], undefined, `${name}: a failed control plane test fails the job`);
}

test('the nearest application run is told from a lane run by a job only the application path runs', () => {
  const script = readFileSync(join(root, 'scripts/nearest-application-run.sh'), 'utf8');
  const names = [...script.matchAll(/^APPLICATION_JOB='([^']*)'$/gm)].map(match => match[1]);
  assert.deepEqual(names, ['go-rest'], 'scripts/nearest-application-run.sh names the job once');
  assert.equal(script.split('"$APPLICATION_JOB"').length - 1 > 0, true, 'the script looks for the job it names');
  assertApplicationJob(workflows['ci.yml'], names[0]);
  for (const [label, change] of [
    ['the job gains a display name', ci => { ci.jobs['go-rest'].name = 'Go tests'; }],
    ['the job becomes a matrix', ci => { ci.jobs['go-rest'].strategy = {matrix: {shard: [1, 2]}}; }],
    ['the job is renamed', ci => { ci.jobs['go-tests'] = ci.jobs['go-rest']; delete ci.jobs['go-rest']; }],
    ['another job takes its name', ci => { ci.jobs.docs.name = 'go-rest'; }],
    ['the job runs in every lane', ci => { delete ci.jobs['go-rest'].if; }],
    ['the job also runs for the app', ci => { ci.jobs['go-rest'].if = "needs.changes.outputs.application == 'true' || needs.changes.outputs.apple == 'true'"; }],
    ['the job may fail', ci => { ci.jobs['go-rest']['continue-on-error'] = true; }],
    ['the control plane tests leave the job', ci => {
      for (const step of ci.jobs['go-rest'].steps) {
        if (typeof step.run === 'string') step.run = step.run.replace('npm --prefix infra/cloudflare/control-plane test', 'true');
      }
    }],
    ['the control plane tests may fail', ci => {
      for (const step of ci.jobs['go-rest'].steps) {
        if (String(step.run ?? '').includes('npm --prefix infra/cloudflare/control-plane test')) step['continue-on-error'] = true;
      }
    }],
  ]) {
    const changed = structuredClone(workflows['ci.yml']);
    change(changed);
    assert.throws(() => assertApplicationJob(changed, 'go-rest'), assert.AssertionError, label);
  }
});

// The app check runs three rows of the release snapshot test by their names, and refuses when one
// did not run. That test belongs to the product, and a product change does not run the app check:
// without this row a renamed row would pass there and stop the app lane at its next use.
test('the app check asks the release snapshot test for rows it has under exactly those names', () => {
  const script = readFileSync(join(root, 'scripts/check-apple.sh'), 'utf8').replace(/\r\n/g, '\n');
  const path = 'infra/cloudflare/control-plane/test/control-plane-release-snapshot.test.mjs';
  assert.equal(script.split(`\nsnapshot_test=\${WITSELF_APPLE_SNAPSHOT_TEST:-${path}}\n`).length, 2, 'the test the app check reads');
  const rows = [...script.matchAll(/^([a-z]+)_row='([^']+)'$/gm)].map(match => [match[1], match[2]]);
  assert.deepEqual(rows.map(([name]) => name), ['headroom', 'inventory', 'checkout'], 'the rows the app check asks for');
  assert.equal(script.split('--test-name-pattern "^(${headroom_row}|${inventory_row}|${checkout_row})\\$" "$snapshot_test"').length, 2,
    'the app check runs exactly those rows');
  assert.equal(script.split('\nfor snapshot_row in "$headroom_row" "$inventory_row" "$checkout_row"; do\n').length, 2,
    'the app check requires each of those rows to have run');
  const snapshot = readFileSync(join(root, path), 'utf8').replace(/\r\n/g, '\n');
  for (const [, row] of rows) {
    assert.equal(snapshot.split(`\ntest(${JSON.stringify(row)}, async (t) => {\n  const tracked = await trackedInventory(t);\n`).length, 2,
      `the release snapshot test has one row named: ${row}`);
  }
  // The checkout row's rule has its own tests; this holds the row to asking it about every tracked path.
  assert.equal(snapshot.split('\n  const refusals = checkoutRefusals(tracked.map((entry) => entry.path));\n  assert.equal(refusals.length, 0,\n').length, 2,
    'the checkout row reads every tracked path');
});

test('the self-test of the Local Cell test helper keeps its place in the local gate', () => {
  const makefile = readFileSync(join(root, 'Makefile'), 'utf8').replace(/\r\n/g, '\n');
  const recipe = /^check-infra:.*\n((?:\t.*\n)+)/m.exec(makefile)?.[1].split('\n') ?? [];
  // The whole line: a "-" before the command would make make ignore a failure.
  assert.equal(recipe.filter(line => line === `\t${localcellSelfTest}`).length, 1,
    'make check-infra runs the test helper\'s self-test once and stops at its failure');
});

test('the app check and the nearest application run test keep their place in the gates', () => {
  const makefile = readFileSync(join(root, 'Makefile'), 'utf8').replace(/\r\n/g, '\n');
  // The whole recipe: the hermetic self-test first, then the check itself.
  assert.match(makefile, /\ncheck-apple:[^\n]*\n\tbash scripts\/test-check-apple\.sh\n\tbash scripts\/check-apple\.sh\n(?!\t)/,
    'make check-apple runs the self-test of the app check, then the app check, and nothing else');
  assert.equal(makefile.split('\tbash scripts/test-release-ops.sh\n\tbash scripts/test-nearest-application-run.sh\n').length, 2,
    'make check runs the nearest application run test beside the release tests');
  const command = 'bash scripts/test-nearest-application-run.sh';
  const owners = Object.entries(workflows['ci.yml'].jobs).filter(([, job]) => (job.steps ?? []).some(step => String(step.run ?? '').includes(command)));
  assert.deepEqual(owners.map(([id]) => id), ['go-infra'], 'CI runs the nearest application run test in one job');
  const [id, job] = owners[0];
  const steps = job.steps.filter(step => String(step.run ?? '').includes(command));
  assert.equal(steps.length, 1);
  assert.equal(steps[0].run, command);
  assert.equal(steps[0].if, undefined);
  assert.equal(steps[0]['continue-on-error'], undefined);
  assert.equal(expression(job.if), "needs.changes.outputs.application == 'true'", 'it is a product check');
  assert.equal(action(job, 'actions/setup-node@', id).with['node-version'], 22, 'the test runs the change classifier, which needs Node');
});
