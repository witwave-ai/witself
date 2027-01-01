import test from 'node:test';
import assert from 'node:assert/strict';
import {spawnSync} from 'node:child_process';
import {chmodSync, mkdirSync, mkdtempSync, renameSync, rmSync, symlinkSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {dirname, join, resolve} from 'node:path';
import {fileURLToPath, pathToFileURL} from 'node:url';
import {captureLocalAppleState, runLocalChecks, selectLocalGate, main} from './check-local.mjs';
import {RollIneligible} from './check-local-roll.mjs';

function fixture(overrides = {}) {
  const calls = [], logs = [];
  const options = {
    cwd: '/fixture', env: {MARKER: 'retained'},
    run: (file, args, options) => calls.push({file, args, options}),
    productClassifier: () => ({website_only: false, apple: false}),
    rollClassifier: () => ({roll_only: false}),
    integrityChecker: () => ({safe: true}),
    contextChecker: () => ({safe: true}),
    verifyRoll: async () => { throw new Error('unexpected release verification'); },
    captureDocsState: () => 'unchanged-fixture',
    captureAppleState: () => 'unchanged-fixture',
    log: text => logs.push(text), ...overrides,
  };
  return {options, calls, logs};
}

test('ordinary or uncertain changes use the full gate with required package databases and Node tests', async () => {
  for (const rollClassifier of [() => ({roll_only: false}), () => { throw new Error('missing base'); }]) {
    const f = fixture({rollClassifier});
    assert.deepEqual(await runLocalChecks(f.options), {passed: true, gate: 'application'});
    assert.deepEqual(f.calls.map(c => [c.file, ...c.args]), [['git', 'fetch', 'origin'], ['make', 'check']]);
    assert.deepEqual(f.calls[1].options.env, {
      MARKER: 'retained', WITSELF_TEST_REQUIRE_DATABASE: '1', WITSELF_TEST_REQUIRE_NODE: '1',
      WITSELF_TEST_REQUIRE_PACKAGE_DATABASE: '1',
    });
  }
});

const fullEnv = {
  MARKER: 'retained', WITSELF_TEST_REQUIRE_DATABASE: '1', WITSELF_TEST_REQUIRE_NODE: '1',
  WITSELF_TEST_REQUIRE_PACKAGE_DATABASE: '1',
};

test('an app-only change runs the app gate and requires Xcode for its approval', async () => {
  const f = fixture({
    productClassifier: () => ({website_only: false, docs_only: false, apple: true, apple_only: true}),
    rollClassifier: () => assert.fail('must not inspect release roll'),
  });
  assert.deepEqual(await runLocalChecks(f.options), {passed: true, gate: 'apple'});
  assert.deepEqual(f.calls.map(c => [c.file, ...c.args]), [['git', 'fetch', 'origin'], ['make', 'check-apple']]);
  assert.deepEqual(f.calls[1].options.env, {MARKER: 'retained', WITSELF_TEST_REQUIRE_XCODE: '1'});
  assert.deepEqual(f.logs, ['local check: selected apple', 'local check: PASS apple']);
});

test('the app gate overrides a caller that waived Xcode and leaves the caller environment alone', async () => {
  const env = {MARKER: 'retained', WITSELF_TEST_REQUIRE_XCODE: '0'};
  const f = fixture({env, productClassifier: () => ({apple: true, apple_only: true})});
  assert.equal((await runLocalChecks(f.options)).gate, 'apple');
  assert.deepEqual(f.calls[1].options.env, {MARKER: 'retained', WITSELF_TEST_REQUIRE_XCODE: '1'});
  assert.equal(env.WITSELF_TEST_REQUIRE_XCODE, '0');
});

test('the app checks are never handed another release snapshot test', async () => {
  const env = {MARKER: 'retained', WITSELF_APPLE_SNAPSHOT_TEST: 'test/other.test.mjs'};
  const lane = fixture({env, productClassifier: () => ({apple: true, apple_only: true})});
  assert.equal((await runLocalChecks(lane.options)).gate, 'apple');
  assert.deepEqual(lane.calls[1].options.env, {MARKER: 'retained', WITSELF_TEST_REQUIRE_XCODE: '1'});
  const mixed = fixture({env, productClassifier: () => ({apple: true})});
  assert.equal((await runLocalChecks(mixed.options)).gate, 'application');
  assert.deepEqual(mixed.calls.map(c => [c.file, ...c.args]), [['git', 'fetch', 'origin'], ['make', 'check'], ['make', 'check-apple']]);
  assert.deepEqual(mixed.calls[2].options.env, {MARKER: 'retained'});
  assert.equal(env.WITSELF_APPLE_SNAPSHOT_TEST, 'test/other.test.mjs');
});

test('a change that reaches the app without its lane runs the full gate and then the app checks', async () => {
  // Exactly false says the app is untouched. A missing, truthy or unknown value does not.
  for (const scope of [{apple: true}, {apple: true, apple_only: false}, {}, {apple: 'false'}, {apple: 0}, {apple: null},
    {apple: true, apple_only: 'true'}, {apple: true, apple_only: 1}]) {
    const f = fixture({productClassifier: () => ({website_only: false, ...scope})});
    assert.deepEqual(await runLocalChecks(f.options), {passed: true, gate: 'application'}, JSON.stringify(scope));
    assert.deepEqual(f.calls.map(c => [c.file, ...c.args]),
      [['git', 'fetch', 'origin'], ['make', 'check'], ['make', 'check-apple']], JSON.stringify(scope));
    assert.deepEqual(f.calls[1].options.env, fullEnv);
    // A host without Xcode still gates the product: it reports the app's build as not run.
    assert.deepEqual(f.calls[2].options.env, {MARKER: 'retained'});
  }
});

test('an unknown comparison or hidden Git state runs the app checks as well as the full gate', async () => {
  for (const overrides of [
    {productClassifier: () => { throw new Error('missing base'); }},
    {integrityChecker: () => ({safe: false}), productClassifier: () => assert.fail('hidden comparison')},
    {integrityChecker: () => { throw new Error('unknown'); }, productClassifier: () => assert.fail('hidden comparison')},
  ]) {
    const f = fixture(overrides);
    assert.deepEqual(await runLocalChecks(f.options), {passed: true, gate: 'application'});
    assert.deepEqual(f.calls.map(c => [c.file, ...c.args]), [['git', 'fetch', 'origin'], ['make', 'check'], ['make', 'check-apple']]);
  }
});

test('a failed full gate never reaches the app checks, and failed app checks never pass', async () => {
  const stopped = fixture({productClassifier: () => ({apple: true}), run: (file, args) => {
    if (args[0] === 'check') throw new Error('tests failed');
    if (args[0] === 'check-apple') assert.fail('app checks after a failed gate');
  }});
  await assert.rejects(runLocalChecks(stopped.options), /tests failed/);
  for (const scope of [{apple: true}, {apple: true, apple_only: true}]) {
    const f = fixture({productClassifier: () => scope, run: (file, args) => { if (args[0] === 'check-apple') throw new Error('UI test failed'); }});
    await assert.rejects(runLocalChecks(f.options), /UI test failed/);
    assert.equal(f.logs.some(l => l.includes('PASS')), false);
  }
});

test('app bytes that change while Xcode runs are not approved', async () => {
  let snapshots = 0;
  const f = fixture({productClassifier: () => ({apple: true, apple_only: true}), captureAppleState: () => String(++snapshots)});
  await assert.rejects(runLocalChecks(f.options), /app validation state changed/);
  assert.equal(snapshots, 2);
  assert.equal(f.logs.some(l => l.includes('PASS')), false);
});

// The real capture, in a real repository: every change that could reach the build gives another
// state, and the same checkout gives the same one.
test('the app state follows the commit, the base, the index, tracked differences and untracked bytes', t => {
  const cwd = mkdtempSync(join(tmpdir(), 'witself-check-local-state-'));
  t.after(() => rmSync(cwd, {recursive: true, force: true}));
  const git = (...args) => {
    const result = spawnSync('git', ['-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid',
      '-c', 'commit.gpgsign=false', '-c', 'core.hooksPath=/dev/null', ...args], {cwd, encoding: 'utf8'});
    assert.equal(result.status, 0, `git ${args[0]}: ${result.stderr}`);
  };
  const write = (path, content) => {
    mkdirSync(dirname(join(cwd, path)), {recursive: true});
    writeFileSync(join(cwd, path), content);
  };
  git('init', '--quiet', '--initial-branch=main');
  write('.gitignore', 'build/\n');
  write('app/App.swift', '// one\n');
  git('add', '--all');
  git('commit', '--quiet', '-m', 'fixture');
  git('update-ref', 'refs/remotes/origin/main', 'HEAD');
  const seen = [];
  const next = step => {
    const state = captureLocalAppleState(cwd);
    assert.match(state, /^[0-9a-f]{64}$/, step);
    assert.equal(captureLocalAppleState(cwd), state, `${step}: the same checkout gives the same state`);
    assert.equal(seen.includes(state), false, `${step}: the state did not change`);
    seen.push(state);
  };
  next('a clean checkout');
  write('app/New.swift', '// two\n');
  next('an untracked file');
  write('app/New.swift', '// six\n');
  next('other bytes of the same length in an untracked file');
  renameSync(join(cwd, 'app/New.swift'), join(cwd, 'app/Now.swift'));
  next('another name of an untracked file');
  renameSync(join(cwd, 'app/Now.swift'), join(cwd, 'app/New.swift'));
  chmodSync(join(cwd, 'app/New.swift'), 0o755);
  next('another mode of an untracked file');
  git('add', 'app/New.swift');
  next('a staged file');
  write('app/App.swift', '// ten\n');
  next('a tracked file edited and not staged');
  git('commit', '--quiet', '--all', '-m', 'second');
  next('another commit');
  // Each of the next three changes one thing only: the commit, the base, the index.
  git('commit', '--quiet', '--allow-empty', '-m', 'third');
  next('another commit of the same files');
  git('update-ref', 'refs/remotes/origin/main', 'HEAD');
  next('another base');
  write('app/App.swift', '// idx\n');
  git('add', 'app/App.swift');
  write('app/App.swift', '// ten\n');
  next('a staged change that the working tree no longer shows');
  // Build products are ignored files: they change while Xcode runs and are not part of the state.
  const before = captureLocalAppleState(cwd);
  write('build/product.o', 'object\n');
  assert.equal(captureLocalAppleState(cwd), before, 'an ignored file is not part of the state');
  symlinkSync('App.swift', join(cwd, 'app/Link.swift'));
  assert.throws(() => captureLocalAppleState(cwd), /unsupported untracked file/);
  rmSync(join(cwd, 'app/Link.swift'));
  git('update-ref', '-d', 'refs/remotes/origin/main');
  assert.throws(() => captureLocalAppleState(cwd), /checkout state unavailable/);
});

test('a checkout that leaves the app lane during its checks is not approved', async () => {
  let calls = 0;
  const f = fixture({productClassifier: () => (++calls === 1 ? {apple: true, apple_only: true} : {apple: true, apple_only: false})});
  await assert.rejects(runLocalChecks(f.options), /checkout changed/);
  assert.equal(f.logs.some(l => l.includes('PASS')), false);
});

test('other lanes never capture or compare app state', async () => {
  for (const scope of [{website_only: true, apple: false}, {docs_only: true, apple: false}, {apple: false}, {apple: true}]) {
    const f = fixture({productClassifier: () => scope, captureAppleState: () => assert.fail('app state outside the app lane')});
    await runLocalChecks(f.options);
  }
});

test('brochure-only selection installs locked tooling and runs the existing website gate', async () => {
  const f = fixture({productClassifier: () => ({website_only: true}), rollClassifier: () => { throw new Error('must not inspect roll'); }});
  assert.equal((await runLocalChecks(f.options)).gate, 'website');
  assert.deepEqual(f.calls.map(c => [c.file, ...c.args]), [
    ['git', 'fetch', 'origin'], ['npm', 'ci', '--ignore-scripts', '--prefix', 'infra/cloudflare/control-plane'], ['make', 'check-product-site'],
  ]);
});

test('audited documentation uses its shared gate without database or Worker setup', async () => {
  const f = fixture({productClassifier: () => ({website_only: false, docs_only: true}), rollClassifier: () => assert.fail('must not inspect release roll')});
  assert.deepEqual(await runLocalChecks(f.options), {passed: true, gate: 'documentation'});
  assert.deepEqual(f.calls.map(c => [c.file, ...c.args]), [['git', 'fetch', 'origin'], ['make', 'check-docs']]);
  assert.deepEqual(f.calls[1].options.env, {MARKER: 'retained', GITHUB_ACTIONS: 'false'});
});

test('local documentation approval cannot inherit a narrower GitHub event comparison', async () => {
  const env = {MARKER: 'retained', GITHUB_ACTIONS: 'true', GITHUB_EVENT_NAME: 'push', GITHUB_EVENT_PATH: '/unrelated/event.json'};
  const f = fixture({env, productClassifier: () => ({docs_only: true})});
  assert.deepEqual(await runLocalChecks(f.options), {passed: true, gate: 'documentation'});
  assert.deepEqual(f.calls[1].options.env, {...env, GITHUB_ACTIONS: 'false'});
  assert.equal(env.GITHUB_ACTIONS, 'true', 'Local dispatch must not mutate its caller environment');
});

test('changed content cannot pass merely because it is still in the documentation lane', async () => {
  let snapshots = 0;
  const f = fixture({productClassifier: () => ({docs_only: true}), captureDocsState: () => String(++snapshots)});
  await assert.rejects(runLocalChecks(f.options), /document validation state changed/);
  assert.equal(f.logs.some(l => l.includes('PASS')), false);
});

test('failed documentation validation blocks approval without a fallback pass', async () => {
  const f = fixture({productClassifier: () => ({docs_only: true}), run: file => { if (file === 'make') throw new Error('broken document link'); }});
  await assert.rejects(runLocalChecks(f.options), /broken document link/);
  assert.equal(f.logs.some(l => l.includes('PASS')), false);
});

test('pin-only selection must pass release verification at the fixed refreshed base', async () => {
  let request;
  const f = fixture({rollClassifier: () => ({roll_only: true}), verifyRoll: async value => { request = value; return {passed: true}; }});
  assert.equal((await runLocalChecks(f.options)).gate, 'release-roll');
  assert.deepEqual(request, {baseRef: 'origin/main', cwd: '/fixture'});
  assert.equal(f.calls.length, 1);
  assert.equal(f.logs.at(-1), 'local check: PASS release-roll');
});

test('unverified artifacts fail without laundering the refusal through application tests', async () => {
  for (const verifyRoll of [async () => { throw new Error('bad provenance'); }, async () => ({passed: false}), async () => undefined]) {
    const f = fixture({rollClassifier: () => ({roll_only: true}), verifyRoll});
    await assert.rejects(runLocalChecks(f.options));
    assert.deepEqual(f.calls.map(c => c.file), ['git']);
    assert.equal(f.logs.some(l => l.includes('PASS')), false);
  }
});

test('confirmed migration changes select the full local path without focused approval', async () => {
  const f = fixture({rollClassifier: () => ({roll_only: true}), verifyRoll: async () => { throw new RollIneligible(); }});
  assert.deepEqual(await runLocalChecks(f.options), {passed: true, gate: 'application'});
  assert.deepEqual(f.calls.map(c => [c.file, ...c.args]), [['git', 'fetch', 'origin'], ['make', 'check']]);
  assert.equal(f.calls[1].options.env.WITSELF_TEST_REQUIRE_DATABASE, '1');
  assert.equal(f.calls[1].options.env.WITSELF_TEST_REQUIRE_PACKAGE_DATABASE, '1');
  assert.equal(f.calls[1].options.env.WITSELF_TEST_REQUIRE_NODE, '1');
  assert.equal(f.logs.at(-1), 'local check: PASS application');
});

test('hidden Git state cannot select either short lane', async () => {
  for (const integrityChecker of [() => ({safe: false}), () => ({safe: 'true'}), () => { throw new Error('unknown'); }]) {
    const f = fixture({integrityChecker, productClassifier: () => assert.fail('hidden comparison'), rollClassifier: () => assert.fail('hidden comparison')});
    assert.equal((await runLocalChecks(f.options)).gate, 'application');
  }
});

test('integrity is rechecked before focused approval', async () => {
  let calls = 0;
  const f = fixture({productClassifier: () => ({website_only: true}), integrityChecker: () => ({safe: ++calls === 1})});
  await assert.rejects(runLocalChecks(f.options), /checkout changed/);
  assert.equal(f.logs.some(l => l.includes('PASS')), false);
});

test('failed fetch stops before classification or checks', async () => {
  const f = fixture({run: () => { throw new Error('fetch failed'); }, productClassifier: () => assert.fail('stale comparison')});
  await assert.rejects(runLocalChecks(f.options));
  assert.deepEqual(f.logs, []);
});

test('redirected or unavailable repository context refuses before fetch can mutate refs', async () => {
  for (const contextChecker of [() => ({safe: false}), () => ({safe: 'true'}), () => { throw new Error('unavailable'); }]) {
    const f = fixture({contextChecker});
    await assert.rejects(runLocalChecks(f.options));
    assert.deepEqual(f.calls, []);
    assert.deepEqual(f.logs, []);
  }
});

test('check failures never emit a passing verdict', async () => {
  const f = fixture({run: file => { if (file === 'make') throw new Error('tests failed'); }});
  await assert.rejects(runLocalChecks(f.options));
  assert.equal(f.logs.some(l => l.includes('PASS')), false);
});

test('truthy eligibility and unsupported base overrides cannot grant the shorter path', async () => {
  assert.equal(selectLocalGate('/fixture', () => ({website_only: 'true'}), () => ({roll_only: 1}), () => ({safe: true})), 'application');
  assert.equal(selectLocalGate('/fixture', () => ({docs_only: 'true'}), () => ({roll_only: false}), () => ({safe: true})), 'application');
  assert.equal(selectLocalGate('/fixture', () => ({apple: true, apple_only: 'true'}), () => ({roll_only: false}), () => ({safe: true})), 'application');
  assert.equal(selectLocalGate('/fixture', () => ({apple: true, apple_only: true}), () => ({roll_only: false}), () => ({safe: true})), 'apple');
  assert.equal(selectLocalGate('/fixture', () => ({apple: true, apple_only: true}), () => ({roll_only: false}), () => ({safe: false})), 'application');
  // The first short lane that claims the change takes it: the classifier never claims two.
  assert.equal(selectLocalGate('/fixture', () => ({website_only: true, apple_only: true}), () => ({roll_only: false}), () => ({safe: true})), 'website');
  assert.equal(selectLocalGate('/fixture', () => ({docs_only: true, apple_only: true}), () => ({roll_only: false}), () => ({safe: true})), 'documentation');
  await assert.rejects(main(['--base', 'HEAD']), /usage/);
});

const script = fileURLToPath(new URL('./check-local.mjs', import.meta.url));
const repository = resolve(dirname(script), '..');

function assertMainProbe(path, cwd) {
  // Arguments are rejected before document checks, Git commands, or child gates.
  const result = spawnSync(process.execPath, [path, '--invalid'], {cwd, encoding: 'utf8', timeout: 10000});
  assert.ifError(result.error);
  assert.equal(result.signal, null);
  return {status: result.status, stdout: result.stdout, stderr: result.stderr};
}

function assertLinkedMain(linked, cwd) {
  const expected = assertMainProbe(script, cwd);
  assert.notDeepEqual(expected, {status: 0, stdout: '', stderr: ''});
  assert.deepEqual(assertMainProbe(linked, cwd), expected);
}

test('main guard runs through a linked directory', t => {
  const directory = mkdtempSync(join(tmpdir(), 'main-guard-directory-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  const linked = join(directory, 'checkout');
  symlinkSync(repository, linked, 'junction');
  assertLinkedMain(join(linked, 'scripts', 'check-local.mjs'), directory);
});

test('main guard runs through a linked file', {
  skip: process.platform === 'win32' ? 'file symbolic links need privilege on Windows' : false,
}, t => {
  const directory = mkdtempSync(join(tmpdir(), 'main-guard-file-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  const linked = join(directory, 'renamed-tool.mjs');
  symlinkSync(script, linked);
  assertLinkedMain(linked, directory);
});

test('main guard keeps imports inert with absent, nonexistent, or another entry file', t => {
  const directory = mkdtempSync(join(tmpdir(), 'main-guard-import-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  for (const entry of [undefined, join(directory, 'missing.mjs'), fileURLToPath(import.meta.url)]) {
    const source = `process.argv[1] = ${JSON.stringify(entry)};
      process.argv[2] = '--invalid';
      await import(${JSON.stringify(pathToFileURL(script).href)});
      console.log('imported');`;
    const result = spawnSync(process.execPath, ['--input-type=module', '--eval', source], {
      cwd: directory, encoding: 'utf8', timeout: 10000,
    });
    assert.ifError(result.error);
    assert.equal(result.signal, null);
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, 'imported\n');
    assert.equal(result.stderr, '');
  }
});
