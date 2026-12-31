import assert from 'node:assert/strict';
import {execFileSync, spawnSync} from 'node:child_process';
import {fileURLToPath} from 'node:url';
import {mkdtempSync, rmSync, symlinkSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {dirname, join} from 'node:path';
import test from 'node:test';
import {assertGate} from './ci-product-gate.mjs';

const none = {apple: false, apple_only: false};
const lanes = {
  brochure: {application: false, docs: false, docs_index: false, docs_only: false, website: true, website_only: true, ...none},
  docs: {application: false, docs: true, docs_index: false, docs_only: true, website: false, website_only: false, ...none},
  index: {application: false, docs: true, docs_index: true, docs_only: true, website: false, website_only: false, ...none},
  app: {application: false, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: true},
  application: {application: true, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, ...none},
  mixed: {application: true, docs: false, docs_index: false, docs_only: false, website: true, website_only: false, ...none},
  'docs-code': {application: true, docs: true, docs_index: false, docs_only: false, website: false, website_only: false, ...none},
  'docs-brochure': {application: true, docs: true, docs_index: false, docs_only: false, website: true, website_only: false, ...none},
  'app-code': {application: true, docs: false, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: false},
  'app-brochure': {application: true, docs: false, docs_index: false, docs_only: false, website: true, website_only: false, apple: true, apple_only: false},
  'app-docs': {application: true, docs: true, docs_index: false, docs_only: false, website: false, website_only: false, apple: true, apple_only: false},
  unknown: {application: true, docs: true, docs_index: true, docs_only: false, website: true, website_only: false, apple: true, apple_only: false},
};

// The WitSelf app's job is `apple`. `app-first` and `app-second` stand for application jobs.
function needs(lane = 'brochure') {
  const {application, docs, website, apple} = lanes[lane];
  return {
    changes: {result: 'success', outputs: Object.fromEntries(Object.entries(lanes[lane]).map(([key, value]) => [key, String(value)]))},
    website: {result: website ? 'success' : 'skipped'},
    docs: {result: docs ? 'success' : 'skipped'},
    apple: {result: apple ? 'success' : 'skipped'},
    'app-first': {result: application ? 'success' : 'skipped'},
    'app-second': {result: application ? 'success' : 'skipped'},
  };
}

test('only successful applicable gates and deliberately skipped inapplicable gates pass', () => {
  assert.equal(assertGate(needs('brochure')), 'brochure-only');
  assert.equal(assertGate(needs('docs')), 'docs-only');
  assert.equal(assertGate(needs('index')), 'docs-only');
  assert.equal(assertGate(needs('app')), 'app-only');
  for (const lane of ['application', 'mixed', 'docs-code', 'docs-brochure', 'app-code', 'app-brochure', 'app-docs', 'unknown']) {
    assert.equal(assertGate(needs(lane)), 'application');
  }
});

test('missing, failed, cancelled, or skipped classification never passes', () => {
  for (const input of [null, undefined, [], 'success', {}]) assert.throws(() => assertGate(input));
  for (const status of [undefined, null, '', 'failure', 'cancelled', 'skipped', 'neutral', 'timed_out']) {
    const value = needs();
    value.changes.result = status;
    assert.throws(() => assertGate(value));
  }
});

test('missing outputs or booleans other than exact strings fail closed', () => {
  for (const lane of Object.keys(lanes)) {
    for (const name of Object.keys(lanes[lane])) {
      for (const invalid of [undefined, null, true, false, 0, 1, '', 'TRUE', 'False', 'unknown']) {
        const value = needs(lane);
        value.changes.outputs[name] = invalid;
        assert.throws(() => assertGate(value), `${lane}: ${name}=${String(invalid)}`);
      }
    }
  }
  const value = needs();
  delete value.changes.outputs;
  assert.throws(() => assertGate(value));
});

test('the complete scope truth table cannot waive application, documentation, website, or app validation', () => {
  const names = ['application', 'docs', 'docs_index', 'docs_only', 'website', 'website_only', 'apple', 'apple_only'];
  let passed = 0;
  for (let mask = 0; mask < 2 ** names.length; mask++) {
    const scope = Object.fromEntries(names.map((name, index) => [name, Boolean(mask & (1 << index))]));
    const value = needs();
    value.changes.outputs = Object.fromEntries(Object.entries(scope).map(([name, flag]) => [name, String(flag)]));
    value.website.result = scope.website ? 'success' : 'skipped';
    value.docs.result = scope.docs ? 'success' : 'skipped';
    value.apple.result = scope.apple ? 'success' : 'skipped';
    value['app-first'].result = value['app-second'].result = scope.application ? 'success' : 'skipped';
    const validApplication = scope.application && !scope.docs_only && !scope.website_only && !scope.apple_only &&
      (!scope.docs_index || scope.docs);
    const validDocs = !scope.application && scope.docs && scope.docs_only && !scope.website && !scope.website_only &&
      !scope.apple && !scope.apple_only;
    const validBrochure = !scope.application && !scope.docs && !scope.docs_index && !scope.docs_only && scope.website &&
      scope.website_only && !scope.apple && !scope.apple_only;
    const validApp = !scope.application && scope.apple && scope.apple_only && !scope.docs && !scope.docs_index &&
      !scope.docs_only && !scope.website && !scope.website_only;
    const label = JSON.stringify(scope);
    if (validApplication || validDocs || validBrochure || validApp) {
      assert.doesNotThrow(() => assertGate(value), label);
      passed++;
    } else assert.throws(() => assertGate(value), label);
  }
  // Application: docs and docs_index give three states, website and apple two each. Then
  // documentation with and without its index, the brochure, and the app.
  assert.equal(passed, 3 * 2 * 2 + 2 + 1 + 1);
});

test('each documentation, website, and application dependency must match its exact applicable result', () => {
  for (const lane of Object.keys(lanes)) {
    for (const key of ['website', 'docs', 'apple', 'app-first', 'app-second']) {
      const expected = needs(lane)[key].result;
      for (const status of [undefined, null, '', 'success', 'failure', 'cancelled', 'skipped', 'neutral', 'timed_out', 'in_progress']) {
        if (status === expected) continue;
        const value = needs(lane);
        value[key].result = status;
        assert.throws(() => assertGate(value), `${lane}: ${key} unexpectedly ${String(status)}`);
      }
    }
  }
});

test('absent documentation, website, and application result objects fail closed', () => {
  for (const lane of Object.keys(lanes)) {
    for (const replacement of [undefined, null, {}]) {
      for (const key of ['website', 'docs', 'apple', 'app-first']) {
        const value = needs(lane);
        value[key] = replacement;
        assert.throws(() => assertGate(value), `${lane}: missing ${key}`);
      }
    }
    const value = needs(lane);
    delete value['app-first'];
    delete value['app-second'];
    assert.throws(() => assertGate(value));
  }
});

test('all observed application dependencies are checked, including extra dependencies', () => {
  for (const lane of Object.keys(lanes)) {
    const value = needs(lane);
    value.extra = {result: lanes[lane].application ? 'skipped' : 'success'};
    assert.throws(() => assertGate(value));
    value.extra.result = lanes[lane].application ? 'success' : 'skipped';
    assert.doesNotThrow(() => assertGate(value));
  }
});

test('CLI exits unsuccessfully for malformed or missing dependency input', () => {
  const script = fileURLToPath(new URL('./ci-product-gate.mjs', import.meta.url));
  for (const input of ['', 'not json', 'null', '{}',
    JSON.stringify({...needs(), website: {result: 'failure'}}),
    JSON.stringify({...needs('docs'), docs: {result: 'failure'}}),
    JSON.stringify({...needs('app'), apple: {result: 'failure'}}),
    JSON.stringify({...needs('app'), apple: {result: 'skipped'}}),
    JSON.stringify({...needs('app-code'), apple: {result: 'skipped'}}),
    JSON.stringify({...needs('application'), apple: {result: 'success'}})]) {
    assert.throws(() => execFileSync(process.execPath, [script], {
      env: {...process.env, NEEDS_JSON: input}, stdio: ['ignore', 'pipe', 'pipe'],
    }));
  }
  for (const [lane, message] of [
    ['brochure', /PASS: brochure-only change; website validation succeeded/],
    ['docs', /PASS: docs-only change; documentation validation succeeded/],
    ['app', /PASS: app-only change; WitSelf app validation succeeded; application gates are not applicable/],
    ['docs-code', /PASS: all required application gates and any affected documentation, website and WitSelf app validation succeeded/],
    ['app-code', /PASS: all required application gates and any affected documentation, website and WitSelf app validation succeeded/],
  ]) {
    const output = execFileSync(process.execPath, [script], {
      env: {...process.env, NEEDS_JSON: JSON.stringify(needs(lane))}, encoding: 'utf8',
    });
    assert.match(output, message);
  }
});

function mainProbe(path, cwd) {
  const result = spawnSync(process.execPath, [path, ...[]], {
    cwd, encoding: 'utf8', env: {...process.env, NEEDS_JSON: JSON.stringify(needs('brochure'))},
  });
  assert.ifError(result.error);
  return {status: result.status, stdout: result.stdout, stderr: result.stderr};
}

function checkLinkedInvocation(t, kind) {
  const directory = mkdtempSync(join(tmpdir(), 'witself-ci-product-gate-main-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  const real = fileURLToPath(new URL('./ci-product-gate.mjs', import.meta.url));
  let linked;
  if (kind === 'directory') {
    const root = join(directory, 'linked-root');
    symlinkSync(dirname(dirname(real)), root, 'junction');
    linked = join(root, 'scripts', 'ci-product-gate.mjs');
  } else {
    linked = join(directory, 'different-name.mjs');
    symlinkSync(real, linked);
  }
  const expected = mainProbe(real, directory);
  assert.notDeepEqual(expected, {status: 0, stdout: '', stderr: ''}, 'probe must prove main ran');
  assert.deepEqual(mainProbe(linked, directory), expected);
}

test('main runs through a linked directory', t => checkLinkedInvocation(t, 'directory'));
test('main runs through a linked file', {
  skip: process.platform === 'win32' ? 'file symbolic links need privilege on Windows' : false,
}, t => checkLinkedInvocation(t, 'file'));

test('import stays inert when argv names another file, is absent, or does not exist', t => {
  const directory = mkdtempSync(join(tmpdir(), 'witself-ci-product-gate-import-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  const url = new URL('./ci-product-gate.mjs', import.meta.url).href;
  for (const argument of [fileURLToPath(import.meta.url), undefined, join(directory, 'missing.mjs')]) {
    const source = `process.argv[1] = ${JSON.stringify(argument)}; await import(${JSON.stringify(url)});`;
    const result = spawnSync(process.execPath, ['--input-type=module', '-e', source], {
      cwd: directory, encoding: 'utf8', env: {...process.env, GITHUB_OUTPUT: ''},
    });
    assert.ifError(result.error);
    assert.equal(result.status, 0, result.stderr);
    assert.equal(result.stdout, '');
    assert.equal(result.stderr, '');
  }
});
