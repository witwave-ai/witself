import assert from 'node:assert/strict';
import {execFileSync, spawnSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {mkdtempSync, readFileSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import test from 'node:test';
import {fileURLToPath} from 'node:url';
import {checkFiles, checkRecord, predicateType, programInside, repository} from './lab-test-record.mjs';

const version = '1.2.3';
const a = 'a'.repeat(64);
const b = 'b'.repeat(64);

function record(change = () => {}) {
  const statement = {
    _type: 'https://in-toto.io/Statement/v1',
    subject: [
      {name: `witself_${version}_linux_amd64.tar.gz`, digest: {sha256: a}},
      {name: 'witself', digest: {sha256: b}},
    ],
    predicateType,
    predicate: {
      result: 'PASSED',
      configuration: [
        {name: 'platform', uri: 'pkg:generic/ubuntu@24.04.5?arch=amd64', annotations: {os: 'Ubuntu 24.04', version: '24.04.5 LTS', build: '24.04.5', arch: 'amd64', kind: 'new virtual machine'}},
        {name: 'installer', uri: `https://raw.githubusercontent.com/${repository}/main/install.sh`, digest: {sha256: a}},
        {name: 'test', digest: {sha256: b}, annotations: {script: 'customer-linux.sh', commit: 'c'.repeat(40), changedSinceCommit: false}},
        {name: 'updated from', uri: `https://github.com/${repository}/releases/tag/v1.2.2`},
        {name: 'full text', digest: {sha256: a}, annotations: {started: '2026-12-26T02:13:15Z', finished: '2026-12-26T02:14:44Z'}},
      ],
      passedTests: ['starts clean', 'help works', 'reached the end'],
      warnedTests: ['witself update: not accepted'],
      failedTests: [],
    },
  };
  change(statement, statement.predicate, statement.predicate.configuration);
  return JSON.stringify(statement);
}

test('a complete record is accepted and returned unchanged', () => {
  const checked = checkRecord(record(), version);
  assert.deepEqual(checked.archive, {name: `witself_${version}_linux_amd64.tar.gz`, sha256: a});
  assert.deepEqual(checked.program, {name: 'witself', sha256: b});
  assert.deepEqual(checked.predicate, JSON.parse(record()).predicate);
});

test('a failed run is accepted only as failed', () => {
  const failed = record((_, p) => { p.result = 'FAILED'; p.passedTests = ['starts clean']; p.failedTests = ['help works', 'reached the end']; });
  assert.equal(checkRecord(failed, version).predicate.result, 'FAILED');
});

for (const [name, message, change] of [
  ['another statement type', /not a test result/, s => { s._type = 'x'; }],
  ['another predicate type', /not a test result/, s => { s.predicateType = 'https://slsa.dev/provenance/v1'; }],
  ['an extra field', /unknown field/, s => { s.extra = 1; }],
  ['one subject', /archive and the program/, s => { s.subject.pop(); }],
  ['another version', /not about a download/, s => { s.subject[0].name = 'witself_1.2.4_linux_amd64.tar.gz'; }],
  ['an internal download', /not about a download/, s => { s.subject[0].name = `witself-admin_${version}_linux_amd64.tar.gz`; }],
  ['a path as a name', /not about a download/, s => { s.subject[0].name = `../witself_${version}_linux_amd64.tar.gz`; }],
  ['another program', /another program/, s => { s.subject[1].name = 'ws'; }],
  ['a short digest', /not a SHA-256/, s => { s.subject[0].digest.sha256 = 'abc'; }],
  ['a second digest', /unknown field/, s => { s.subject[0].digest.sha1 = 'abc'; }],
  ['passed with a failed step', /does not match its steps/, (_, p) => { p.failedTests = ['help works']; }],
  ['failed without a failed step', /does not match its steps/, (_, p) => { p.result = 'FAILED'; }],
  ['another result word', /does not match its steps/, (_, p) => { p.result = 'WARNED'; }],
  ['a run that was cut off', /not complete/, (_, p) => { p.passedTests.pop(); }],
  ['a run without its first step', /not complete/, (_, p) => { p.passedTests.shift(); }],
  ['no steps', /not complete/, (_, p) => { p.passedTests = []; }],
  ['a step on both sides', /both passed and failed/, (_, p) => { p.result = 'FAILED'; p.failedTests = ['help works']; }],
  ['a step that is not text', /not a short text/, (_, p) => { p.passedTests.splice(1, 0, {x: 1}); }],
  ['a line break in a step', /control character/, (_, p) => { p.warnedTests = ['x\n::notice::y']; }],
  ['text that is written backwards', /control character/, (_, p) => { p.warnedTests = ['x\u202ey']; }],
  ['a lab address', /something private/, (_, p) => { p.warnedTests = ['seen at 192.168.4.1']; }],
  ['an e-mail address', /something private/, (_, p) => { p.warnedTests = ['mail to someone@example.com']; }],
  ['a user folder', /something private/, (_, p) => { p.warnedTests = ['left in C:\\Users\\someone']; }],
  ['a token', /something private/, (_, p) => { p.warnedTests = ['witself_tok_abcdefgh1234']; }],
  ['a missing part', /configuration is not/, (_, p) => { p.configuration.pop(); }],
  ['another order', /configuration is not/, (_, p) => { p.configuration.reverse(); }],
  ['an unknown platform field', /unknown field/, (_, _p, c) => { c[0].annotations.host = 'x'; }],
  ['a platform of another processor', /does not fit the download/, (_, _p, c) => { c[0].annotations.arch = 'arm64'; }],
  ['another installer', /not the public one/, (_, _p, c) => { c[1].uri = 'https://example.test/install.sh'; }],
  ['a test that was not saved', /not a saved version/, (_, _p, c) => { c[2].annotations.changedSinceCommit = true; }],
  ['a test with a path', /test is not named/, (_, _p, c) => { c[2].annotations.script = '../x.sh'; }],
  ['an update from elsewhere', /not a release/, (_, _p, c) => { c[3].uri = 'https://example.test/releases/tag/v1.2.2'; }],
  ['a run that ends before it starts', /ends before it starts/, (_, _p, c) => { c[4].annotations.finished = '2026-12-26T02:13:14Z'; }],
]) test(`refused: ${name}`, () => { assert.throws(() => checkRecord(record(change), version), message); });

test('refused: no JSON, too much of it, no version', () => {
  assert.throws(() => checkRecord('{', version), /not JSON/);
  assert.throws(() => checkRecord('null', version), /not an object/);
  assert.throws(() => checkRecord(' '.repeat(33 * 1024), version), /too large/);
  for (const bad of ['', 'v1.2.3', '1.2', '1.2.3-rc1', '1.2.3 --repo x']) assert.throws(() => checkRecord(record(), bad), /not a released version/);
});

test('the archive and the program inside must be the ones named', t => {
  const directory = mkdtempSync(join(tmpdir(), 'lab-test-record-'));
  t.after(() => rmSync(directory, {recursive: true}));
  const path = join(directory, 'one.tar.gz');
  writeFileSync(join(directory, 'witself'), 'program');
  writeFileSync(join(directory, 'other'), 'other');
  execFileSync('tar', ['-czf', path, '-C', directory, 'witself']);
  const sum = data => createHash('sha256').update(data).digest('hex');
  const archive = {name: 'one.tar.gz', sha256: sum(readFileSync(path))};
  const program = {name: 'witself', sha256: sum('program')};
  assert.equal(programInside(path, 'witself').toString(), 'program');
  assert.doesNotThrow(() => checkFiles({archive, program}, path));
  assert.throws(() => checkFiles({archive: {...archive, sha256: a}, program}, path), /another archive/);
  assert.throws(() => checkFiles({archive, program: {...program, sha256: b}}, path), /another program/);
  const without = join(directory, 'without.tar.gz');
  execFileSync('tar', ['-czf', without, '-C', directory, 'other']);
  assert.throws(() => programInside(without, 'witself'), /does not hold the program once/);
});

test('the command refuses before it asks GitHub anything', () => {
  const script = fileURLToPath(new URL('./lab-test-record.mjs', import.meta.url));
  const run = env => spawnSync(process.execPath, [script, join(tmpdir(), 'lab-test-record-unused')], {encoding: 'utf8', env: {...env}});
  const none = run({PATH: ''});
  assert.equal(none.status, 1);
  assert.match(none.stderr, /^lab test record refused: the version/);
  const bad = run({PATH: '', LAB_VERSION: version, LAB_RECORD: '{}'});
  assert.equal(bad.status, 1);
  assert.match(bad.stderr, /^lab test record refused: the record has no _type/);
});

test('the workflow signs what this script checked, as the type it checked', () => {
  const workflow = readFileSync(new URL('../.github/workflows/lab-test-record.yml', import.meta.url), 'utf8');
  assert.ok(workflow.includes(`predicate-type: ${predicateType}\n`));
  assert.ok(workflow.includes('subject-checksums: ${{ runner.temp }}/lab-test-record/subjects.txt\n'));
  assert.ok(workflow.includes('predicate-path: ${{ runner.temp }}/lab-test-record/predicate.json\n'));
  assert.ok(workflow.includes("if: github.ref == 'refs/heads/main'\n"));
  assert.ok(!/run:.*\$\{\{/.test(workflow), 'an input must reach a command only through the environment');
});
