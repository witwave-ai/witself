import assert from 'node:assert/strict';
import {spawnSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {dirname, join} from 'node:path';
import test from 'node:test';
import {fileURLToPath} from 'node:url';
import {checkFiles, checkRecord, notesOf, prepare, privateShapes, programInside, stepsOf} from './lab-test-record.mjs';

const script = fileURLToPath(new URL('./lab-test-record.mjs', import.meta.url));
const version = '1.2.3';
const now = Date.parse('2026-12-22T03:00:00Z');
const sum = data => createHash('sha256').update(data).digest('hex');
const commit = createHash('sha1').update('commit').digest('hex');
// Written out here and not taken from the script or the workflow, so that a change there is seen.
const repository = 'witwave-ai/witself';
const predicateType = 'https://in-toto.io/attestation/test-result/v0.1';
const signingAction = 'actions/attest@1e69f48acb82d1966a394da916b4c1698aa569d6';

// Everything this file makes lies in one folder below $TMPDIR. Every program it starts goes through child(): it is stopped
// after a minute, and it gets no input it could wait for. (tar and unzip, which the script itself starts, get names of files.)
const own = mkdtempSync(join(tmpdir(), 'lab-test-record-test-'));
process.env.TMPDIR = own; // for the functions that are called here directly
process.on('exit', () => rmSync(own, {recursive: true, force: true}));
const child = (program, args, options = {}, timeout = 60_000) =>
  spawnSync(program, args, {encoding: 'utf8', ...options, input: undefined, stdio: ['ignore', 'pipe', 'pipe'], timeout, killSignal: 'SIGKILL'});
function run(program, args, options) {
  const {error, status, stdout, stderr} = child(program, args, options);
  assert.deepEqual([error, status], [undefined, 0], `${program} ends well: ${stderr}`);
  return stdout;
}

const steps = {
  linux: ['starts clean', 'install with the public command', 'a new terminal finds the right version', 'the short name ws works', 'help works',
    'lists the AI tools', 'a wrong command is refused by name', 'before sign-in: fact list stops cleanly', 'before sign-in: self show stops cleanly',
    'before sign-in: install claude stops cleanly', 'witself update says it is up to date', 'installing twice works',
    'a version that does not exist is refused', 'and the installed one still works', 'an older version can be installed',
    'witself update brings the newest version', 'updating from the older version works',
    'the installer leaves nothing extra behind', 'after removing it, it is gone', 'reached the end'],
  windows: ['starts clean', 'install with the public command', 'a new window finds the right version', 'the short name ws works', 'help works',
    'lists the AI tools', 'a wrong command is refused by name', 'before sign-in: fact list stops cleanly', 'before sign-in: self show stops cleanly',
    'before sign-in: install claude stops cleanly', 'witself update says it is up to date', 'installing twice works',
    'a version that does not exist is refused', 'and the installed one still works', 'an older version can be installed',
    'witself update brings the newest version', 'updating from the older version works',
    'the installer leaves nothing extra behind', 'one entry in PATH, not several', 'after removing it, it is gone', 'reached the end'],
};
// A version before 0.0.349 does not know "witself update", so a record of an update from one has the other steps only.
const withoutUpdate = list => list.filter(step => !step.startsWith('witself update '));
const from = older => c => { c[3].uri = `https://github.com/${repository}/releases/tag/v${older}`; };
const notes = ['fact-list-names-no-sign-up', 'self-show-names-no-sign-up', 'install-claude-names-no-sign-up', 'account-help-not-accepted',
  'install-help-not-accepted', 'update-not-accepted', 'files-left-after-removal'];
const machines = {
  linux: {
    archive: `witself_${version}_linux_amd64.tar.gz`, program: 'witself', installer: 'install.sh', script: 'customer-linux.sh', uri: 'pkg:generic/ubuntu@24.04.5?arch=amd64',
    about: {os: 'Ubuntu 24.04', version: '24.04.5 LTS', build: '24.04.5', kernel: '6.8.0-155-generic', arch: 'amd64', kind: 'new virtual machine, thrown away afterwards', image_sha256: sum('image')},
    notes,
  },
  windows: {
    archive: `witself_${version}_windows_amd64.zip`, program: 'witself.exe', installer: 'install.ps1', script: 'customer-windows.ps1', uri: 'pkg:generic/windows@26300.10251?arch=amd64',
    about: {os: 'Windows 11 Pro', version: '26H2', build: '26300.10251', arch: 'amd64', kind: 'laptop'},
    notes: [...notes, 'claude-folder-left-after-removal'],
  },
};

function statement(family = 'linux', change = () => {}, digests = {archive: sum('archive'), program: sum('program')}) {
  const machine = structuredClone(machines[family]);
  const result = {
    _type: 'https://in-toto.io/Statement/v1',
    subject: [{name: machine.archive, digest: {sha256: digests.archive}}, {name: machine.program, digest: {sha256: digests.program}}],
    predicateType,
    predicate: {
      result: 'PASSED',
      configuration: [
        {name: 'platform', uri: machine.uri, annotations: machine.about},
        {name: 'installer', uri: `https://raw.githubusercontent.com/${repository}/main/${machine.installer}`, digest: {sha256: sum('installer')}},
        {name: 'test', digest: {sha256: sum('test')}, annotations: {script: machine.script, commit, changedSinceCommit: false}},
        {name: 'updated from', uri: `https://github.com/${repository}/releases/tag/v1.2.2`},
        {name: 'full text', digest: {sha256: sum('text')}, annotations: {started: '2026-12-22T02:13:15Z', finished: '2026-12-22T02:14:44Z'}},
      ],
      passedTests: [...steps[family]],
      warnedTests: machine.notes,
      failedTests: [],
    },
  };
  change(result, result.predicate, result.predicate.configuration);
  return result;
}
const record = (...args) => JSON.stringify(statement(...args));
const refusal = (text, wanted = version, at = now) => {
  try { checkRecord(text, wanted, at); } catch (error) { return error.message; }
  return assert.fail('the record was accepted');
};

test('the closed lists are the steps and the notes of the two install tests', () => {
  for (const family of ['linux', 'windows']) {
    for (const older of ['0.0.349', '0.0.350', '0.1.0', '1.2.2']) assert.deepEqual(stepsOf(family, older), steps[family], older);
    for (const older of ['0.0.348', '0.0.99', '0.0.345']) assert.deepEqual(stepsOf(family, older), withoutUpdate(steps[family]), older);
    assert.equal(withoutUpdate(steps[family]).length, steps[family].length - 2);
  }
  assert.deepEqual(notesOf('linux'), machines.linux.notes);
  assert.deepEqual(notesOf('windows'), machines.windows.notes);
});

for (const family of ['linux', 'windows']) {
  test(`a complete ${family} record is accepted and returned unchanged`, () => {
    for (const text of [record(family), `${JSON.stringify(statement(family), null, 2)}\n`]) {
      const checked = checkRecord(text, version, now);
      assert.deepEqual(checked.archive, {name: machines[family].archive, sha256: sum('archive')});
      assert.deepEqual(checked.program, {name: machines[family].program, sha256: sum('program')});
      assert.deepEqual(checked.predicate, statement(family).predicate);
      assert.deepEqual([checked.version, checked.older, checked.started], [version, '1.2.2', Date.parse('2026-12-22T02:13:15Z')]);
    }
    assert.equal(checkRecord(record(family), null, now).version, version, 'without a version the record names it');
  });
}

const otherUbuntu = c => {
  Object.assign(c[0].annotations, {os: 'Ubuntu 26.04', version: '26.04.1 LTS', build: '26.04.1', kernel: '7.0.0-48-generic'});
  c[0].uri = 'pkg:generic/ubuntu@26.04.1?arch=amd64';
};
for (const [name, change] of [
  ['no notes', (_, p) => { p.warnedTests = []; }],
  ['the other Ubuntu', (_, _p, c) => { otherUbuntu(c); }],
  ['an Ubuntu before its first update', (_, _p, c) => { Object.assign(c[0].annotations, {version: '24.04 LTS', build: '24.04'}); c[0].uri = 'pkg:generic/ubuntu@24.04?arch=amd64'; }],
  ['the other processor', (s, _p, c) => { s.subject[0].name = `witself_${version}_linux_arm64.tar.gz`; c[0].annotations.arch = 'arm64'; c[0].uri = 'pkg:generic/ubuntu@24.04.5?arch=arm64'; }],
  ['a step that failed', (_, p) => { p.result = 'FAILED'; p.failedTests = p.passedTests.splice(4, 1); }],
  ['a run that was cut off', (_, p) => { p.result = 'FAILED'; p.passedTests = steps.linux.slice(0, 5); p.failedTests = ['reached the end']; p.warnedTests = []; }],
  ['a run that was cut off after a failure', (_, p) => { p.result = 'FAILED'; p.passedTests = steps.linux.slice(0, 5); p.failedTests = ['lists the AI tools', 'reached the end']; p.warnedTests = []; }],
  ['a run that stopped in the middle and still cleaned up', (_, p) => { p.result = 'FAILED'; p.passedTests = [...steps.linux.slice(0, 5), 'after removing it, it is gone']; p.failedTests = ['reached the end']; p.warnedTests = ['files-left-after-removal']; }],
  ['a run whose installation failed', (_, p) => { p.result = 'FAILED'; p.passedTests = ['starts clean']; p.failedTests = ['install with the public command', 'reached the end']; p.warnedTests = []; }],
  ['a run that was cut off right after the installation', (_, p) => { p.result = 'FAILED'; p.passedTests = steps.linux.slice(0, 2); p.failedTests = ['reached the end']; p.warnedTests = []; }],
  ['a version updated from an older line', (_, _p, c) => { c[3].uri = `https://github.com/${repository}/releases/tag/v0.99.100`; }],
  ['an update from the last version without "witself update"', (_, p, c) => { from('0.0.348')(c); p.passedTests = withoutUpdate(p.passedTests); }],
  ['an update from the first version with "witself update"', (_, _p, c) => { from('0.0.349')(c); }],
  ['a run in which "witself update" failed', (_, p) => { p.result = 'FAILED'; p.failedTests = p.passedTests.splice(p.passedTests.indexOf('witself update brings the newest version'), 1); }],
  ['a run of an hour', (_, _p, c) => { c[4].annotations.started = '2026-12-22T01:14:44Z'; }],
  ['a clock that is a little ahead', (_, _p, c) => { c[4].annotations.finished = '2026-12-22T03:05:00Z'; }],
]) test(`accepted: ${name}`, () => { assert.deepEqual(checkRecord(record('linux', change), version, now).predicate, statement('linux', change).predicate); });

const part = index => `predicate.configuration[${index}]`;
for (const [name, message, change, family = 'linux'] of [
  ['another statement type', '_type is not an in-toto statement', s => { s._type = 'https://in-toto.io/Statement/v0.1'; }],
  ['another predicate type', 'predicateType is not a test result', s => { s.predicateType = 'https://slsa.dev/provenance/v1'; }],
  ['one subject', 'subject does not name the archive and the program', s => { s.subject.pop(); }],
  ['three subjects', 'subject does not name the archive and the program', s => { s.subject.push(s.subject[1]); }],
  ['another version', 'subject[0].name is not a download of the version to sign for', s => { s.subject[0].name = 'witself_1.2.4_linux_amd64.tar.gz'; }],
  ['an internal download', 'subject[0].name is not a download the lab tests', s => { s.subject[0].name = `witself-admin_${version}_linux_amd64.tar.gz`; }],
  ['a Mac download, which the lab cannot test yet', 'subject[0].name is not a download the lab tests', s => { s.subject[0].name = `witself_${version}_darwin_arm64.tar.gz`; }],
  ['a processor without a download', 'subject[0].name is not a download the lab tests', s => { s.subject[0].name = `witself_${version}_linux_riscv64.tar.gz`; }],
  ['a Windows download for ARM', 'subject[0].name is not a download the lab tests', s => { s.subject[0].name = `witself_${version}_windows_arm64.zip`; }, 'windows'],
  ['a Linux download as zip', 'subject[0].name is not a download the lab tests', s => { s.subject[0].name = `witself_${version}_linux_amd64.zip`; }],
  ['a path as a name', 'subject[0].name is not a download the lab tests', s => { s.subject[0].name = `../witself_${version}_linux_amd64.tar.gz`; }],
  ['the program of another system', 'subject[1].name is not the program of that download', s => { s.subject[1].name = 'witself.exe'; }],
  ['the Linux program on Windows', 'subject[1].name is not the program of that download', s => { s.subject[1].name = 'witself'; }, 'windows'],
  ['a short digest', 'subject[0].digest.sha256 is not a SHA-256', s => { s.subject[0].digest.sha256 = 'abc'; }],
  ['a digest in capitals', 'subject[1].digest.sha256 is not a SHA-256', s => { s.subject[1].digest.sha256 = sum('program').toUpperCase(); }],
  ['a commit as a digest', 'subject[0].digest.sha256 is not a SHA-256', s => { s.subject[0].digest.sha256 = commit; }],
  ['the digest of nothing', `${part(1)}.digest.sha256 is a placeholder or the hash of nothing`, (_, _p, c) => { c[1].digest.sha256 = sum(''); }],
  ['a digest of zeros', `${part(4)}.digest.sha256 is a placeholder or the hash of nothing`, (_, _p, c) => { c[4].digest.sha256 = '0'.repeat(64); }],
  ['a commit of zeros', `${part(2)}.annotations.commit is a placeholder or the hash of nothing`, (_, _p, c) => { c[2].annotations.commit = '0'.repeat(40); }],
  ['a short commit', `${part(2)}.annotations.commit is not a commit`, (_, _p, c) => { c[2].annotations.commit = commit.slice(0, 8); }],

  ['passed with a failed step', 'predicate.result is not the result of its steps', (_, p) => { p.failedTests = p.passedTests.splice(4, 1); }],
  ['failed without a failed or missing step', 'predicate.result is not the result of its steps', (_, p) => { p.result = 'FAILED'; }],
  ['another result word', 'predicate.result is not the result of its steps', (_, p) => { p.result = 'WARNED'; }],
  ['a run that was cut off as passed', 'predicate.passedTests lacks a step and predicate.failedTests does not name it', (_, p) => { p.passedTests.pop(); }],
  ['a run without its first step', 'predicate.passedTests lacks a step and predicate.failedTests does not name it', (_, p) => { p.passedTests.shift(); }],
  ['only the first and the last step', 'predicate.passedTests lacks a step and predicate.failedTests does not name it', (_, p) => { p.passedTests = ['starts clean', 'reached the end']; }],
  ['no steps', 'predicate.passedTests lacks a step and predicate.failedTests does not name it', (_, p) => { p.passedTests = []; }],
  ['a failed run that does not name a missing step', 'predicate.passedTests lacks a step and predicate.failedTests does not name it', (_, p) => { p.result = 'FAILED'; p.failedTests = p.passedTests.splice(4, 1); p.passedTests.splice(4, 1); }],
  ['a failed run with two gaps', 'predicate.passedTests lacks steps in more than one place', (_, p) => { p.result = 'FAILED'; p.failedTests = [p.passedTests.pop()]; p.passedTests.splice(9, 1); p.passedTests.splice(4, 1); }],
  ['a machine that was not clean', 'predicate.passedTests lacks "starts clean", so the run says nothing about the release', (_, p) => { p.result = 'FAILED'; p.passedTests = []; p.failedTests = ['starts clean', 'reached the end']; p.warnedTests = []; }],
  ['a machine that was not clean, though the test went on', 'predicate.passedTests lacks "starts clean", so the run says nothing about the release', (_, p) => { p.result = 'FAILED'; p.failedTests = [p.passedTests.shift()]; }],
  ['a machine that was lost before the first step', 'predicate.passedTests lacks "starts clean", so the run says nothing about the release', (_, p) => { p.result = 'FAILED'; p.passedTests = []; p.failedTests = ['reached the end']; p.warnedTests = []; }],
  ['a machine that was lost before the installation', 'predicate has no result of "install with the public command", so the run did not reach the product', (_, p) => { p.result = 'FAILED'; p.passedTests = ['starts clean']; p.failedTests = ['reached the end']; p.warnedTests = []; }],
  ['a run that skipped the installation and still cleaned up', 'predicate has no result of "install with the public command", so the run did not reach the product', (_, p) => { p.result = 'FAILED'; p.passedTests = ['starts clean', 'after removing it, it is gone']; p.failedTests = ['reached the end']; }, 'windows'],
  ['a run without the steps of "witself update"', 'predicate.passedTests lacks a step and predicate.failedTests does not name it', (_, p) => { p.passedTests = withoutUpdate(p.passedTests); }],
  ['a step of "witself update" from a version without it', 'predicate.passedTests[10] is not on the closed list', (_, _p, c) => { from('0.0.348')(c); }],
  ['a step on both sides', 'predicate.failedTests has a step that also passed', (_, p) => { p.result = 'FAILED'; p.failedTests = ['help works']; }],
  ['a step twice', 'predicate.passedTests[5] is repeated or out of order', (_, p) => { p.passedTests.splice(5, 0, 'help works'); }],
  ['steps in another order', 'predicate.passedTests[1] is repeated or out of order', (_, p) => { p.passedTests.reverse(); }],
  ['a failed step twice', 'predicate.failedTests[1] is repeated or out of order', (_, p) => { p.result = 'FAILED'; p.failedTests = [p.passedTests.pop(), 'reached the end']; }],
  ['a step nobody knows', 'predicate.passedTests[4] is not on the closed list', (_, p) => { p.passedTests[4] = 'independently audited and certified'; }],
  ['a step with a letter that only looks the same', 'predicate.passedTests[4] is not on the closed list', (_, p) => { p.passedTests[4] = 'h\u0435lp works'; }],
  ['a failed step nobody knows', 'predicate.failedTests[0] is not on the closed list', (_, p) => { p.result = 'FAILED'; p.failedTests = ['help']; }],
  ['a step of the other system', 'predicate.passedTests[2] is not on the closed list', (_, p) => { p.passedTests[2] = 'a new window finds the right version'; }],
  ['steps that are no list', 'predicate.passedTests is not a list', (_, p) => { p.passedTests = {0: 'starts clean'}; }],
  ['failed steps as text', 'predicate.failedTests is not a list', (_, p) => { p.failedTests = 'help works'; }],
  ['the text of a note', 'predicate.warnedTests[0] is not on the closed list', (_, p) => { p.warnedTests[0] = 'witself update: not accepted: witself: unknown command "update"'; }],
  ['a code and more', 'predicate.warnedTests[6] is not on the closed list', (_, p) => { p.warnedTests[6] += ': 5 items'; }],
  ['a note twice', 'predicate.warnedTests[1] is repeated or out of order', (_, p) => { p.warnedTests[1] = p.warnedTests[0]; }],
  ['a note of the other system', 'predicate.warnedTests[7] is not on the closed list', (_, p) => { p.warnedTests.push('claude-folder-left-after-removal'); }],
  ['the notes of a run that was cut off before them', 'predicate.warnedTests[0] is about a step without a result', (_, p) => { p.result = 'FAILED'; p.passedTests = steps.linux.slice(0, 5); p.failedTests = ['reached the end']; }],
  ['one note more than the run got to', 'predicate.warnedTests[6] is about a step without a result', (_, p) => { p.result = 'FAILED'; p.passedTests = steps.linux.slice(0, 10); p.failedTests = ['reached the end']; p.warnedTests = notes; }],
  ['a line break in a note', 'predicate.warnedTests[0] is not on the closed list', (_, p) => { p.warnedTests[0] = 'x\n::notice::y'; }],

  ['a missing part', 'predicate.configuration does not have its five parts', (_, p) => { p.configuration.pop(); }],
  ['a part more', 'predicate.configuration does not have its five parts', (_, p, c) => { p.configuration.push(c[4]); }],
  ['parts that are no list', 'predicate.configuration does not have its five parts', (_, p) => { p.configuration = {length: 5}; }],
  ['parts in another order', `${part(1)} has no uri`, (_, _p, c) => { [c[1], c[2]] = [c[2], c[1]]; }],
  ['a part under another name', `${part(1)}.name is not "installer"`, (_, _p, c) => { c[1].name = 'platform'; }],
  ['a system nobody knows', `${part(0)}.annotations.os is not on the closed list`, (_, _p, c) => { c[0].annotations.os = 'Ubuntu 25.10'; }],
  ['a name every object has', `${part(0)}.annotations.os is not on the closed list`, (_, _p, c) => { c[0].annotations.os = 'constructor'; }],
  ['Windows for a Linux download', `${part(0)}.annotations.os is not a system for that download`, (_, _p, c) => { c[0].annotations.os = 'Windows 11 Pro'; }],
  ['Ubuntu for a Windows download', `${part(0)}.annotations.os is not a system for that download`, (_, _p, c) => { c[0].annotations.os = 'Ubuntu 24.04'; }, 'windows'],
  ['the version of the other Ubuntu', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { c[0].annotations.version = '26.04.1 LTS'; }],
  ['the other Ubuntu with this version', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { c[0].annotations.os = 'Ubuntu 26.04'; }],
  ['a Windows version nobody knows', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { c[0].annotations.version = '26H3'; }, 'windows'],
  ['a build that is not the one of the version', `${part(0)}.annotations.build is not the build of that version`, (_, _p, c) => { c[0].annotations.build = '24.04.4'; }],
  ['a Windows version without a line in the table', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { c[0].annotations.version = '23H2'; }, 'windows'],
  ['a name every object has as a Windows version', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { c[0].annotations.version = 'constructor'; }, 'windows'],
  ['a Windows build of another version', `${part(0)}.annotations.build is not a build of that version`, (_, _p, c) => { c[0].annotations.build = '22631.10251'; c[0].uri = 'pkg:generic/windows@22631.10251?arch=amd64'; }, 'windows'],
  ['a Windows build that nobody made', `${part(0)}.annotations.build is not a build of that version`, (_, _p, c) => { c[0].annotations.build = '00000.1'; c[0].uri = 'pkg:generic/windows@00000.1?arch=amd64'; }, 'windows'],
  ['a Windows build with a name', `${part(0)}.annotations.build is not a build of that version`, (_, _p, c) => { c[0].annotations.build = '26300.10251-lab'; }, 'windows'],
  ['the kernel of the other Ubuntu', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { c[0].annotations.kernel = '7.0.0-48-generic'; }],
  ['the other Ubuntu with this kernel', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { Object.assign(c[0].annotations, {os: 'Ubuntu 26.04', version: '26.04.1 LTS', build: '26.04.1'}); c[0].uri = 'pkg:generic/ubuntu@26.04.1?arch=amd64'; }],
  ['a kernel with a name', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { c[0].annotations.kernel = '6.8.0-155-generic-lab'; }],
  ['a platform of another processor', `${part(0)}.annotations.arch is not the processor of that download`, (_, _p, c) => { c[0].annotations.arch = 'arm64'; }],
  ['a Linux record from a laptop', `${part(0)}.annotations.kind is not the kind of machine the lab has for that system`, (_, _p, c) => { c[0].annotations.kind = 'laptop'; }],
  ['a name in front of the kernel', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { c[0].annotations.kernel = 'zebra 6.8.0-155-generic'; }],
  ['a name in front of the kernel of the other Ubuntu', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { otherUbuntu(c); c[0].annotations.kernel = 'zebra 7.0.0-48-generic'; }],
  ['a name behind the kernel of the other Ubuntu', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { otherUbuntu(c); c[0].annotations.kernel = '7.0.0-48-generic-lab'; }],
  ['a kernel without its first dot', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { c[0].annotations.kernel = '6x8.0-155-generic'; }],
  ['a kernel without its second dot', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { c[0].annotations.kernel = '6.8x0-155-generic'; }],
  ['a kernel of the other Ubuntu without its first dot', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { otherUbuntu(c); c[0].annotations.kernel = '7x0.0-48-generic'; }],
  ['a kernel of the other Ubuntu without its second dot', `${part(0)}.annotations.kernel is not a kernel of that system`, (_, _p, c) => { otherUbuntu(c); c[0].annotations.kernel = '7.0x0-48-generic'; }],
  ['an Ubuntu version without its first dot', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { Object.assign(c[0].annotations, {version: '24x04.5 LTS', build: '24x04.5'}); c[0].uri = 'pkg:generic/ubuntu@24x04.5?arch=amd64'; }],
  ['an Ubuntu version without its second dot', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { Object.assign(c[0].annotations, {version: '24.04x5 LTS', build: '24.04x5'}); c[0].uri = 'pkg:generic/ubuntu@24.04x5?arch=amd64'; }],
  ['the other Ubuntu version without its first dot', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { otherUbuntu(c); Object.assign(c[0].annotations, {version: '26x04.1 LTS', build: '26x04.1'}); c[0].uri = 'pkg:generic/ubuntu@26x04.1?arch=amd64'; }],
  ['the other Ubuntu version without its second dot', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { otherUbuntu(c); Object.assign(c[0].annotations, {version: '26.04x1 LTS', build: '26.04x1'}); c[0].uri = 'pkg:generic/ubuntu@26.04x1?arch=amd64'; }],
  ['a name in front of the version of the other Ubuntu', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { otherUbuntu(c); c[0].annotations.version = 'zebra 26.04.1 LTS'; }],
  ['a name behind the version of the other Ubuntu', `${part(0)}.annotations.version is not a version of that system`, (_, _p, c) => { otherUbuntu(c); c[0].annotations.version = '26.04.1 LTS zebra'; }],
  ['a Windows build without its dot', `${part(0)}.annotations.build is not a build of that version`, (_, _p, c) => { c[0].annotations.build = '26300x10251'; c[0].uri = 'pkg:generic/windows@26300x10251?arch=amd64'; }, 'windows'],
  ['an image that is no digest', `${part(0)}.annotations.image_sha256 is not a SHA-256`, (_, _p, c) => { c[0].annotations.image_sha256 = 'not a digest'; }],
  ['a kernel on Windows', `${part(0)}.annotations has an unknown field`, (_, _p, c) => { c[0].annotations.kernel = '6.8.0-155-generic'; }, 'windows'],
  ['the day Windows was installed', `${part(0)}.annotations has an unknown field`, (_, _p, c) => { c[0].annotations.installed = '2026-12-20T01:14:12Z'; }, 'windows'],
  ['an address that says another processor', `${part(0)}.uri is not the address made from the annotations`, (_, _p, c) => { c[0].uri = c[0].uri.replace('amd64', 'arm64'); }],
  ['an address that says another build', `${part(0)}.uri is not the address made from the annotations`, (_, _p, c) => { c[0].uri = c[0].uri.replace('24.04.5', '24.04.4'); }],
  ['another installer', `${part(1)}.uri is not the public installer of that system`, (_, _p, c) => { c[1].uri = 'https://example.test/install.sh'; }],
  ['the installer of the other system', `${part(1)}.uri is not the public installer of that system`, (_, _p, c) => { c[1].uri = c[1].uri.replace('install.ps1', 'install.sh'); }, 'windows'],
  ['the older form, which named the private repository', `${part(2)} has an unknown field`, (_, _p, c) => { c[2].uri = 'git+https://github.com/witwave-ai/example#lab/tests/customer-linux.sh'; }],
  ['the older form without that address', `${part(2)}.annotations has no script`, (_, _p, c) => { delete c[2].annotations.script; }],
  ['the test of the other system', `${part(2)}.annotations.script is not the test of that system`, (_, _p, c) => { c[2].annotations.script = 'customer-windows.ps1'; }],
  ['a test that was changed', `${part(2)}.annotations.changedSinceCommit is not false`, (_, _p, c) => { c[2].annotations.changedSinceCommit = true; }],
  ['a test that may have been changed', `${part(2)}.annotations.changedSinceCommit is not false`, (_, _p, c) => { c[2].annotations.changedSinceCommit = 'false'; }],
  ['an update from elsewhere', `${part(3)}.uri is not the page of a release`, (_, _p, c) => { c[3].uri = 'https://example.test/releases/tag/v1.2.2'; }],
  ['an update from an address that only looks the same', `${part(3)}.uri is not the page of a release`, (_, _p, c) => { c[3].uri = `https://githubXcom/${repository}/releases/tag/v1.2.2`; }],
  ['an update from the releases of somebody else', `${part(3)}.uri is not the page of a release`, (_, _p, c) => { c[3].uri = 'https://github.com/zebra/witself/releases/tag/v1.2.2'; }],
  ['an update from no version', `${part(3)}.uri is not the page of a release`, (_, _p, c) => { c[3].uri += '-rc1'; }],
  ['an update from itself', `${part(3)}.uri is not lower than the tested version`, (_, _p, c) => { c[3].uri = `https://github.com/${repository}/releases/tag/v${version}`; }],
  ['an update from a newer version', `${part(3)}.uri is not lower than the tested version`, (_, _p, c) => { c[3].uri = `https://github.com/${repository}/releases/tag/v1.10.0`; }],
  ['a time that does not exist', `${part(4)}.annotations.started is not a real time`, (_, _p, c) => { c[4].annotations.started = '2026-02-30T02:13:15Z'; }],
  ['hours that do not exist', `${part(4)}.annotations.finished is not a real time`, (_, _p, c) => { c[4].annotations.finished = '2026-12-22T24:00:00Z'; }],
  ['a month that does not exist', `${part(4)}.annotations.finished is not a real time`, (_, _p, c) => { c[4].annotations.finished = '9999-99-99T99:99:99Z'; }],
  ['a time without a zone', `${part(4)}.annotations.started is not a time in the form 2026-12-26T02:13:15Z`, (_, _p, c) => { c[4].annotations.started = '2026-12-22T02:13:15'; }],
  ['a run that ends before it starts', `${part(4)}.annotations.finished is not after started`, (_, _p, c) => { c[4].annotations.finished = '2026-12-22T02:13:14Z'; }],
  ['a run that ends when it starts', `${part(4)}.annotations.finished is not after started`, (_, _p, c) => { c[4].annotations.finished = c[4].annotations.started; }],
  ['a record made later from a kept text', `${part(4)}.annotations.finished is more than an hour after started`, (_, _p, c) => { c[4].annotations.started = '2026-12-22T01:14:43Z'; }],
  ['a run that ends in the future', `${part(4)}.annotations.finished is in the future`, (_, _p, c) => { c[4].annotations.finished = '2026-12-22T03:05:01Z'; }],
]) test(`refused: ${name}`, () => { assert.equal(refusal(record(family, change)), message); });

test('a note is accepted only in a run that got as far as the note', () => {
  const last = {'fact-list-names-no-sign-up': 'before sign-in: fact list stops cleanly', 'self-show-names-no-sign-up': 'before sign-in: self show stops cleanly',
    'install-claude-names-no-sign-up': 'before sign-in: install claude stops cleanly', 'account-help-not-accepted': 'before sign-in: install claude stops cleanly',
    'install-help-not-accepted': 'before sign-in: install claude stops cleanly', 'update-not-accepted': 'before sign-in: install claude stops cleanly',
    'files-left-after-removal': 'after removing it, it is gone', 'claude-folder-left-after-removal': 'after removing it, it is gone'};
  for (const family of ['linux', 'windows']) {
    // The run stopped after each step in turn. Its last step passed or failed: both are a result.
    for (let done = 2; done < steps[family].length; done += 1) {
      for (const lastStep of ['passed', 'failed']) {
        for (const code of machines[family].notes) {
          const text = record(family, (_, p) => {
            p.result = 'FAILED';
            p.passedTests = steps[family].slice(0, lastStep === 'passed' ? done : done - 1);
            p.failedTests = [...steps[family].slice(p.passedTests.length, done), 'reached the end'];
            p.warnedTests = [code];
          });
          // Windows cleans up before its removal step, also after a run that stopped in the middle.
          const fits = steps[family].indexOf(last[code]) < done || (family === 'windows' && code.endsWith('-after-removal'));
          const about = `${code}, ${family}, ${done} steps, the last one ${lastStep}`;
          if (fits) assert.doesNotThrow(() => checkRecord(text, version, now), about);
          else assert.equal(refusal(text), 'predicate.warnedTests[0] is about a step without a result', about);
        }
      }
    }
  }
});

// Every place of a record, as [path, value, change-it function], so that no field can be left out of the closed lists.
function places(root) {
  const found = [];
  const visit = (value, path, set) => {
    found.push({path, value, set});
    if (value === null || typeof value !== 'object') return;
    for (const key of Object.keys(value)) {
      visit(value[key], Array.isArray(value) ? `${path}[${key}]` : `${path}${path && '.'}${key}`, next => { value[key] = next; });
    }
  };
  visit(root, '', () => {});
  return found;
}

for (const family of ['linux', 'windows']) {
  const count = places(statement(family)).length;
  const altered = change => Array.from({length: count}, (_, index) => {
    const whole = statement(family);
    const place = places(whole)[index];
    return change(place) === false ? null : {path: place.path, message: refusal(JSON.stringify(whole))};
  }).filter(Boolean);

  test(`refused in every field of a ${family} record: free text, a list, a number, one letter more`, () => {
    for (const change of [() => 'zebra', () => 'zebra '.repeat(80).trim(), value => [value], () => 7, () => null, value => `${value}\n`, value => ` ${value}`, value => `${value}x`]) {
      const refused = altered(({value, set}) => (typeof value === 'string' ? set(change(value)) : false));
      assert.equal(refused.length, 56);
      for (const {path, message} of refused) {
        assert.ok(message.startsWith(`${path} is not `), `${path}: ${message}`);
        assert.ok(!message.includes('zebra'), 'a refusal never repeats the refused text');
      }
    }
  });

  test(`refused at every level of a ${family} record: a field more, a field less`, () => {
    const isObject = value => value !== null && typeof value === 'object' && !Array.isArray(value);
    const more = altered(({value}) => { if (!isObject(value)) return false; value.zebra = 'zebra'; return true; });
    assert.equal(more.length, 17);
    for (const {path, message} of more) assert.equal(message, `${path || 'the record'} has an unknown field`);
    for (const {path} of places(statement(family)).filter(({value}) => isObject(value))) {
      const at = whole => places(whole).find(place => place.path === path).value;
      for (const key of Object.keys(at(statement(family)))) {
        const whole = statement(family);
        delete at(whole)[key];
        assert.equal(refusal(JSON.stringify(whole)), `${path || 'the record'} has no ${key}`);
      }
    }
  });
}

test('refused: text that is no record, too much of it, and names that occur twice', () => {
  assert.equal(refusal('{'), 'the record is not JSON');
  assert.equal(refusal(`\ufeff${record()}`), 'the record is not JSON');
  assert.equal(refusal(`${record()}{}`), 'the record is not JSON');
  assert.equal(refusal('null'), 'the record is not an object');
  assert.equal(refusal('[]'), 'the record is not an object');
  for (const bad of ['', undefined, null, 7, record().padEnd(32 * 1024 + 1)]) assert.equal(refusal(bad), 'the record is missing or too large');
  assert.doesNotThrow(() => checkRecord(record().padEnd(32 * 1024), version, now));
  assert.equal(refusal(JSON.stringify({x: '\u00e9'.repeat(16 * 1024)})), 'the record is missing or too large', 'bytes count, not letters');
  const unusual = 'the record repeats a field name or spells its JSON in an unusual way';
  assert.equal(refusal(record().replace('"result":"PASSED"', '"result":"FAILED","result":"PASSED"')), unusual);
  assert.equal(refusal(record().replace('"os":', '"os":"Windows 11 Pro","os":')), unusual);
  assert.equal(refusal(record().replace('help works', '\\u0068elp works')), unusual);
  assert.equal(refusal(record().replace('{', '{"__proto__":{},')), 'the record has an unknown field');
});

test('refused: a version that is not a released one', () => {
  for (const bad of ['', 'v1.2.3', '1.2', '1.2.3-rc1', '1.2.3 --repo x', '01.2.3', '1.2.3\n', '1.2.123456', undefined, 1.2, ['1.2.3']]) {
    assert.throws(() => checkRecord(record(), bad, now), {message: 'the version is not a released version'});
  }
  assert.equal(refusal(record('linux', s => { s.subject[0].name = 'witself_01.2.3_linux_amd64.tar.gz'; }), null), 'subject[0].name is not a download the lab tests');
});

test('refused in any field, before anything else is looked at: text that may be private', () => {
  // Put together here, so that no scanner takes one of them for a real key.
  const samples = {
    'IPv4 address': ['192.168.4.1', 'seen at 100.101.102.103', '203.0.113.77:22'],
    'IPv6 or hardware address': ['[fd12::1]:22', '2601:281:c000:1:2:3:4:5', '00:1a:2B:3c:4d:5e', '00-1a-2b-3c-4d-5e'],
    'name in a local network': ['printer.local', 'nas.lan', 'server.home', 'db.internal'],
    'e-mail address or sign-in in an address': ['mail to someone@example.com', 'postgres://someone:word@db/x'],
    'folder of a user or a machine': ['C:\\Program', 'C:\\Users\\someone', '\\\\server\\share', '/home/someone', '/Users/someone', '/root', '/private/etc', '/srv/lab', '/var/lib', '/tmp/x', '~someone'],
    'Witself token': [`witself_agt_${'Ab-Cd_Ef'.repeat(4)}`, `witself_opr_a-${'b'.repeat(10)}`],
    'Witself id': [`acc_${'ab2c'.repeat(4)}`],
    'key of another service': [`gh${'p_'}${'a1B2'.repeat(9)}`, `github${'_pat_'}x`, `AK${'IA'}${'Z9'.repeat(8)}`, `sk${'-'}ant-${'a1'.repeat(8)}`, `ey${'J'}${'hbGci'.repeat(3)}`, `-----BEG${'IN'} X`],
  };
  assert.deepEqual(Object.keys(samples), Object.keys(privateShapes));
  for (const [shape, texts] of Object.entries(samples)) {
    assert.ok(texts.some(text => Object.entries(privateShapes).every(([name, pattern]) => pattern.test(text) === (name === shape))), `${shape} is needed`);
    for (const text of texts) {
      assert.equal(refusal(record('linux', (_, p) => { p.warnedTests[0] = text; })), 'predicate.warnedTests[0] may hold something private', text);
      assert.equal(refusal(record('linux', s => { s[text] = 1; })), 'a field name in the record may hold something private', text);
      assert.equal(refusal(record('linux', (_, _p, c) => { c[0].annotations.zebra = {os: text}; })), `${part(0)}.annotations.(unknown field).os may hold something private`, text);
    }
  }
  assert.equal(refusal(JSON.stringify('192.168.4.1')), 'the record may hold something private');
});

// ---- The files of the release, with stand-ins for GitHub. Nothing below asks the network, except where it says so.

const released = {'1.2.3': '2026-12-22T02:00:00Z', '1.2.2': '2026-12-18T18:18:05Z'};

const scratch = () => mkdtempSync(join(own, 'scratch-'));

// What a step writes into one of these files, the runner shows on the public page of the run or gives to the next step.
const published = ['GITHUB_STEP_SUMMARY', 'GITHUB_OUTPUT', 'GITHUB_ENV', 'GITHUB_PATH', 'GITHUB_STATE'];

function command(args, env = {}) {
  const directory = scratch();
  const TMPDIR = join(directory, 'tmp');
  mkdirSync(TMPDIR);
  const files = Object.fromEntries(published.map(name => [name, join(directory, name)]));
  for (const path of Object.values(files)) writeFileSync(path, '');
  const {error, status, stdout, stderr} = child(process.execPath, args, {env: {PATH: '', TMPDIR, ...files, ...env}});
  assert.equal(error, undefined, 'the command ends in time');
  assert.ok(!`${stdout}${stderr}`.includes('zebra'), 'no output ever repeats a refused text');
  for (const [name, path] of Object.entries(files)) assert.equal(readFileSync(path, 'utf8'), '', `nothing is written to ${name}`);
  assert.deepEqual(readdirSync(TMPDIR), [], 'nothing is left in the temporary folder');
  return [status, stdout, stderr];
}

function pack(directory, family, content = 'the released program') {
  const name = machines[family].program;
  writeFileSync(join(directory, name), content);
  const path = join(directory, machines[family].archive);
  if (family === 'windows') run('zip', ['-q', '-j', path, join(directory, name)]);
  else run('tar', ['-czf', path, '-C', directory, name]);
  return {path, digests: {archive: sum(readFileSync(path)), program: sum(content)}};
}

// What GitHub is asked, in order. DIRECTORY stands for the folder the archive is downloaded to.
const questions = family => [
  ['api', `repos/${repository}/releases/tags/v1.2.3`, '--jq', '{tag_name, draft, prerelease, published_at}'],
  ['api', `repos/${repository}/releases/tags/v1.2.2`, '--jq', '{tag_name, draft, prerelease, published_at}'],
  ['api', `repos/${repository}/commits/refs/tags/v1.2.3`, '--jq', '.sha'],
  ['release', 'download', 'v1.2.3', '--repo', repository, '--pattern', machines[family].archive, '--dir', 'DIRECTORY'],
  ['attestation', 'verify', `DIRECTORY/${machines[family].archive}`, '--repo', repository,
    '--signer-workflow', `${repository}/.github/workflows/release.yml`, '--signer-digest', commit,
    '--source-ref', 'refs/tags/v1.2.3', '--source-digest', commit, '--deny-self-hosted-runners'],
];
const subjects = (family, digests) => `${digests.archive}  ${machines[family].archive}\n${digests.program}  ${machines[family].program}\n`;

for (const family of ['linux', 'windows']) {
  test(`the command proves a ${family} download, then writes exactly the two files to sign`, () => {
    const directory = scratch();
    const {path, digests} = pack(directory, family);
    const bin = join(directory, 'bin');
    mkdirSync(bin);
    writeFileSync(join(bin, 'gh'), `#!${process.execPath}
      const fs = require('node:fs');
      const args = process.argv.slice(2);
      fs.appendFileSync(${JSON.stringify(join(directory, 'asked'))}, JSON.stringify(args) + '\\n');
      const tag = args[1].split('/v')[1];
      if (args[0] === 'api' && args[1].includes('/releases/')) console.log(JSON.stringify({tag_name: 'v' + tag, draft: false, prerelease: false, published_at: ${JSON.stringify(released)}[tag]}));
      else if (args[0] === 'api') console.log(${JSON.stringify(commit)});
      else if (args[0] === 'release') fs.copyFileSync(${JSON.stringify(path)}, args.at(-1) + '/' + args[6]);
      else if (!fs.existsSync(args[2])) process.exit(1);
    `);
    chmodSync(join(bin, 'gh'), 0o755);
    const text = record(family, () => {}, digests);
    writeFileSync(join(directory, 'event.json'), JSON.stringify({inputs: {version, record: text}, ref: 'refs/heads/main'}));
    const output = join(directory, 'output');
    const start = () => command([script, output], {PATH: `${bin}:${process.env.PATH}`, GITHUB_EVENT_PATH: join(directory, 'event.json')});
    assert.deepEqual(start(), [0, `lab test record: ${machines[family].archive} PASSED, ready to sign\n`, '']);
    const asked = readFileSync(join(directory, 'asked'), 'utf8').trim().split('\n').map(line => JSON.parse(line));
    const folder = asked[3].at(-1);
    assert.ok(folder.startsWith(own), 'the archive is downloaded into the scratch folder of this test');
    assert.deepEqual(asked.map(args => args.map(arg => arg.replace(folder, 'DIRECTORY'))), questions(family));
    assert.ok(!existsSync(folder), 'the downloaded archive is removed again');
    assert.deepEqual(readdirSync(output).sort(), ['predicate.json', 'subjects.txt']);
    assert.equal(readFileSync(join(output, 'subjects.txt'), 'utf8'), subjects(family, digests));
    assert.equal(readFileSync(join(output, 'predicate.json'), 'utf8'), `${JSON.stringify(JSON.parse(text).predicate)}\n`);
    // Nothing older may be signed with it. An error nobody planned shows its kind only, because its text may quote something.
    assert.deepEqual(start(), [1, '', 'lab test record refused: unexpected EEXIST\n']);
  });

  test(`a ${family} record that the release does not bear out writes nothing`, () => {
    const directory = scratch();
    const {path, digests} = pack(directory, family);
    const failedRun = (_, p) => { p.result = 'FAILED'; p.failedTests = [p.passedTests.pop()]; };
    // Each case changes the answer to one question (undefined: the question fails), the clock or the record.
    const attempt = ({answer = {}, change = () => {}, sums = digests, archive = path} = {}) => {
      const output = join(mkdtempSync(join(directory, 'attempt-')), 'output');
      const asked = [];
      let folder;
      const gh = args => {
        const index = asked.push(args) - 1;
        if (args[0] === 'release') {
          folder = args.at(-1);
          writeFileSync(join(folder, machines[family].archive), readFileSync(archive));
        }
        const wanted = args[1].split('/v')[1];
        const usual = index < 2 ? {tag_name: `v${wanted}`, draft: false, prerelease: false, published_at: released[wanted]} : index === 2 ? `${commit}\n` : '';
        const given = Object.hasOwn(answer, index) ? answer[index] : usual;
        if (given === undefined) throw new Error('gh failed');
        return typeof given === 'object' ? JSON.stringify({...usual, ...given}) : given;
      };
      let message;
      try { prepare({version, record: record(family, change, sums), output, now, gh}); } catch (error) { message = error.message; }
      assert.ok(folder === undefined || (folder.startsWith(own) && !existsSync(folder)), 'the archive is downloaded into the scratch folder of this test and removed again');
      assert.equal(existsSync(output), message === undefined, 'files exist only after every check has passed');
      return [message, asked.length, output];
    };

    const [none, all, output] = attempt({change: failedRun});
    assert.deepEqual([none, all], [undefined, 5]);
    assert.equal(JSON.parse(readFileSync(join(output, 'predicate.json'), 'utf8')).result, 'FAILED', 'a failed run is signed as failed');

    for (const [name, questionsAsked, message, options] of [
      ['a contradiction in the record', 0, 'predicate.result is not the result of its steps', {change: (_, p) => { p.result = 'FAILED'; }}],
      ['no such release', 1, 'the tested version has no public release', {answer: {0: undefined}}],
      ['a draft', 1, 'the tested version has no public release', {answer: {0: {draft: true}}}],
      ['a preview', 1, 'the tested version has no public release', {answer: {0: {prerelease: true}}}],
      ['the answer for another release', 1, 'the tested version has no public release', {answer: {0: {tag_name: 'v1.2.4'}}}],
      ['a run before the release', 1, 'the run started before the tested version was published', {answer: {0: {published_at: '2026-12-22T02:13:16Z'}}}],
      ['a release without a date', 1, 'the publication of the tested version is not a time in the form 2026-12-26T02:13:15Z', {answer: {0: {published_at: null}}}],
      ['no such older release', 2, 'the version updated from has no public release', {answer: {1: undefined}}],
      ['an older version that is a draft', 2, 'the version updated from has no public release', {answer: {1: {draft: true}}}],
      ['a run before the older release', 2, 'the run started before the version updated from was published', {answer: {1: {published_at: '2026-12-22T02:13:16Z'}}}],
      ['no commit', 3, 'the release has no commit', {answer: {2: undefined}}],
      ['something else as the commit', 3, 'the commit of the release is not a commit', {answer: {2: 'main\n'}}],
      ['no download', 4, 'the released archive could not be downloaded', {answer: {3: undefined}}],
      ['no proof of the build', 5, 'the released archive has no valid proof of its build', {answer: {4: undefined}}],
      ['another archive', 5, 'subject[0].digest.sha256 is not the one of the released archive', {sums: {...digests, archive: sum('another')}}],
      ['another program', 5, 'subject[1].digest.sha256 is not the one of the program in the archive', {sums: {...digests, program: sum('another')}}],
    ]) assert.deepEqual(attempt(options).slice(0, 2), [message, questionsAsked], name);
  });

  test(`a ${family} archive holds the program once, at the top`, () => {
    const directory = scratch();
    const {path, digests} = pack(directory, family);
    const {program: name, archive} = machines[family];
    assert.equal(programInside(path, name).toString(), 'the released program');
    const named = {archive: {name: archive, sha256: digests.archive}, program: {name, sha256: digests.program}};
    assert.doesNotThrow(() => checkFiles(named, path));
    mkdirSync(join(directory, 'folder'));
    writeFileSync(join(directory, 'folder', name), 'another program');
    writeFileSync(join(directory, 'other'), 'other');
    for (const [label, ...members] of [['without', 'other'], ['deeper', `folder/${name}`], ['twice', name, `folder/${name}`]]) {
      const bad = join(directory, `${label}-${archive}`);
      if (family === 'windows') run('zip', ['-q', bad, ...members], {cwd: directory});
      else run('tar', ['-czf', bad, ...members], {cwd: directory});
      assert.throws(() => programInside(bad, name), {message: 'the archive does not hold the program once'}, label);
    }
  });
}

// ---- The command itself.

test('the check-only mode asks nobody, writes nothing and says why it refuses', () => {
  const directory = scratch();
  const file = join(directory, 'record.json');
  const check = (text, ...more) => { writeFileSync(file, text); return command([script, '--check', file, ...more]); };
  assert.deepEqual(check(record()), [0, `lab test record: ${machines.linux.archive} PASSED, passed every check that needs no network\n`, '']);
  assert.deepEqual(check(record('windows', (_, p) => { p.result = 'FAILED'; p.failedTests = [p.passedTests.pop()]; })),
    [0, `lab test record: ${machines.windows.archive} FAILED, passed every check that needs no network\n`, '']);
  assert.deepEqual(check(record('linux', (_, p) => { p.warnedTests[1] = 'zebra'; })), [1, '', 'lab test record refused: predicate.warnedTests[1] is not on the closed list\n']);
  assert.deepEqual(check(record('linux', (_, _p, c) => { c[4].annotations.finished = '2999-01-01T00:00:00Z'; })), [1, '', `lab test record refused: ${part(4)}.annotations.finished is in the future\n`]);
  for (const text of ['zebra', `\ufeff${record()}`]) assert.deepEqual(check(text), [1, '', 'lab test record refused: the record is not JSON\n']);
  assert.deepEqual(check(Buffer.concat([Buffer.from(record()), Buffer.from([0xff])])), [1, '', 'lab test record refused: the file is missing or not UTF-8 text\n']);
  assert.deepEqual(check(`${'['.repeat(16000)}${']'.repeat(16000)}`).slice(0, 2), [1, '']);
  assert.deepEqual(command([script, '--check', join(directory, 'zebra')]), [1, '', 'lab test record refused: the file is missing or not UTF-8 text\n']);
  const usage = [2, '', 'usage: lab-test-record.mjs --check FILE | OUTPUT_DIRECTORY\n'];
  for (const args of [[], ['--check'], ['--help'], ['one', 'two'], ['--check', file, 'three']]) assert.deepEqual(command([script, ...args]), usage);
  assert.deepEqual(readdirSync(directory), ['record.json']);
});

test('the workflow mode refuses before it asks GitHub anything, and never repeats the event', () => {
  const directory = scratch();
  const event = join(directory, 'event.json');
  const start = text => { writeFileSync(event, text); return command([script, join(directory, 'output')], {GITHUB_EVENT_PATH: event}); };
  const refused = message => [1, '', `lab test record refused: ${message}\n`];
  assert.deepEqual(command([script, join(directory, 'output')]), refused('the event file is missing or not JSON'));
  assert.deepEqual(start('zebra'), refused('the event file is missing or not JSON'));
  assert.deepEqual(start('null'), refused('the event has no input version'));
  assert.deepEqual(start(JSON.stringify({inputs: {record: 'zebra'}})), refused('the event has no input version'));
  assert.deepEqual(start(JSON.stringify({inputs: {version, record: ['zebra']}})), refused('the event has no input record'));
  assert.deepEqual(start(JSON.stringify({inputs: {version: 'zebra', record: 'zebra'}})), refused('the version is not a released version'));
  assert.deepEqual(start(JSON.stringify({inputs: {version, record: '{"zebra":1}'}})), refused('the record has no _type'));
  assert.deepEqual(start(JSON.stringify({inputs: {version: '1.2.4', record: record()}})), refused('subject[0].name is not a download of the version to sign for'));
  // The clock is the real one, also when it is about signing.
  assert.deepEqual(start(JSON.stringify({inputs: {version, record: record('linux', (_, _p, c) => { c[4].annotations.finished = '2999-01-01T00:00:00Z'; })}})), refused(`${part(4)}.annotations.finished is in the future`));
  const soon = new Date(Date.now() + 10 * 60_000).toISOString().replace(/\.\d+Z$/, 'Z');
  assert.deepEqual(start(JSON.stringify({inputs: {version, record: record('linux', (_, _p, c) => { c[4].annotations.finished = soon; })}})), refused(`${part(4)}.annotations.finished is in the future`));
  // No program called gh can be found here: the first question fails, and no file is written.
  const [status, stdout, stderr] = start(JSON.stringify({inputs: {version, record: record()}}));
  assert.deepEqual([status, stdout, stderr], refused('the tested version has no public release'));
  assert.deepEqual(readdirSync(directory), ['event.json']);
});

test('the command works through a link to its folder', () => {
  const directory = scratch();
  symlinkSync(dirname(script), join(directory, 'link'));
  writeFileSync(join(directory, 'record.json'), '{}');
  assert.deepEqual(command([join(directory, 'link', 'lab-test-record.mjs'), '--check', join(directory, 'record.json')]), [1, '', 'lab test record refused: the record has no _type\n']);
});

// ---- The workflow.

const read = path => readFileSync(new URL(`../${path}`, import.meta.url), 'utf8');
const workflowText = read('.github/workflows/lab-test-record.yml');
// Ruby reads YAML here as in the other workflow checks of this repository. YAML 1.1 takes the name `on` for true.
// It gets the names of files: with the texts on its standard input it once waited without end.
function parse(texts) {
  const directory = scratch();
  const paths = texts.map((text, index) => {
    const path = join(directory, `${index}.yml`);
    writeFileSync(path, text);
    return path;
  });
  return JSON.parse(run('ruby', ['-rjson', '-ryaml', '-e', `
    puts JSON.generate(ARGV.map { |path| data = YAML.safe_load(File.read(path, encoding: 'UTF-8'), aliases: false); data['on'] = data.delete(true); data })
  `, ...paths]));
}

const exactMain = {name: 'Require the exact main branch', run: 'test "$GITHUB_REF" = refs/heads/main'};
const files = '${{ runner.temp }}/lab-test-record';

function assertWorkflow(text, workflow) {
  const same = (actual, expected, message) => assert.deepEqual(actual, expected, message);
  const jobs = workflow.jobs ?? {};
  const steps = Object.values(jobs).flatMap(job => job.steps ?? []);
  const strings = value => (typeof value === 'string' ? [value] : value !== null && typeof value === 'object' ? Object.values(value).flatMap(strings) : []);

  same(Object.keys(workflow.on), ['workflow_dispatch'], 'it is started by hand only');
  same(Object.entries(workflow.on.workflow_dispatch.inputs).map(([name, input]) => [name, input.required, input.type, Object.keys(input).length]),
    [['version', true, 'string', 3], ['record', true, 'string', 3]], 'its inputs are the version and the record, both without a default');
  // The runner prints env and with, and an expression inside a command is put into it as text.
  const expressions = strings(workflow).flatMap(value => value.match(/\$\{\{.*?\}\}/gs) ?? []);
  same(expressions.filter(value => !['${{ github.token }}', '${{ runner.temp }}'].includes(value)), [], 'no expression can hold an input');
  assert.ok(steps.every(step => !String(step.run ?? '').includes('${{')), 'no command holds an expression');
  assert.ok(!/GITHUB_EVENT_PATH|github\.event|inputs\./.test(strings(jobs).join('\n')), 'no step names an input or the event');
  assert.ok(!/continue-on-error|always\(\)|cancelled\(\)|failure\(\)/.test(strings(jobs).concat(places(jobs).map(({path}) => path)).join('\n')), 'no failure is ignored');
  same(workflow.concurrency, {group: 'lab-test-record', 'cancel-in-progress': false}, 'one run at a time, and a running one is never cancelled');

  same(workflow.permissions, {}, 'no right is given to every job');
  same(jobs.check?.permissions, {contents: 'read'}, 'the job that reads the record may only read');
  same(jobs.sign?.permissions, {'id-token': 'write', attestations: 'write'}, 'the job that signs may only sign');
  for (const [name, job] of Object.entries(jobs)) {
    const [branch, attempt, ...debug] = String(job.if).split(' && ');
    same(branch, "github.ref == 'refs/heads/main'", `${name} runs on main only`);
    same(attempt, 'github.run_attempt == 1', `${name} runs in the first attempt only, never in a re-run`);
    same(debug, ["vars.ACTIONS_RUNNER_DEBUG != 'true'", "vars.ACTIONS_STEP_DEBUG != 'true'"], `${name} does not run while a variable switches debug logging on`);
    same(job.steps[0], exactMain, `${name} first asks for exactly main`);
    same(job['runs-on'], 'ubuntu-24.04', `${name} runs on a pinned hosted runner`);
    same(job['timeout-minutes'], 10, `${name} ends in time`);
  }
  same(jobs.sign?.needs, 'check', 'nothing is signed before the check has passed');

  const uses = text.split('\n').filter(line => /^\s*(?:-\s+)?uses:/.test(line)).map(line => line.replace(/^\s*(?:-\s+)?uses:\s*/, ''));
  same(uses.length, steps.filter(step => step.uses).length, 'every action is on a line of its own');
  for (const use of uses) assert.match(use, /^actions\/[a-z-]+@[0-9a-f]{40} # v\d+(?:\.\d+\.\d+)?$/, 'every action is pinned by commit, with its version');
  same(steps.map(step => step.uses).filter(name => name?.startsWith('actions/attest@')), [signingAction], 'the action that signs has the commit that was reviewed');
  const ci = read('.github/workflows/ci.yml');
  for (const step of steps.filter(({uses: name}) => name && name !== signingAction)) assert.ok(ci.includes(`uses: ${step.uses} `), `${step.uses.split('@')[0]} has the commit CI uses`);
  same(steps.filter(step => step.env).map(step => [step.name, step.env]), [['Check the record against the release', {GH_TOKEN: '${{ github.token }}'}]], 'only the check against the release gets the token');

  const action = step => ({...step, uses: step.uses?.split('@')[0]});
  same(jobs.check.steps.slice(1).map(action), [
    {uses: 'actions/checkout', with: {'persist-credentials': false}},
    {uses: 'actions/setup-node', with: {'node-version': 22}},
    {name: 'Self-test the record check', run: 'node --test scripts/lab-test-record.test.mjs', uses: undefined},
    {name: 'Check the record against the release', env: {GH_TOKEN: '${{ github.token }}'}, run: 'node scripts/lab-test-record.mjs "$RUNNER_TEMP/lab-test-record"', uses: undefined},
    {uses: 'actions/upload-artifact', with: {name: 'lab-test-record', path: files, 'if-no-files-found': 'error', 'retention-days': 1}},
  ], 'the first job tests, checks and hands over');
  same(jobs.sign.steps.slice(1).map(action), [
    {uses: 'actions/download-artifact', with: {name: 'lab-test-record', path: files}},
    {name: 'Sign the record', uses: 'actions/attest', with: {'subject-checksums': `${files}/subjects.txt`, 'predicate-type': predicateType, 'predicate-path': `${files}/predicate.json`}},
  ], 'the second job signs what was handed over, and runs no script of ours');
  same([Object.keys(workflow).sort(), Object.keys(jobs), Object.keys(jobs.check).sort(), Object.keys(jobs.sign).sort()], [
    ['concurrency', 'jobs', 'name', 'on', 'permissions'], ['check', 'sign'],
    ['if', 'permissions', 'runs-on', 'steps', 'timeout-minutes'], ['if', 'needs', 'permissions', 'runs-on', 'steps', 'timeout-minutes'],
  ], 'nothing else is set');
}

test('the workflow checks without the right to sign, and signs only what was checked', () => {
  assertWorkflow(workflowText, parse([workflowText])[0]);
});

test('the workflow test turns red for each of these changes, for its own reason', () => {
  const release = '      - name: Check the record against the release\n        env:\n';
  const main = '      - name: Require the exact main branch\n        run: test "$GITHUB_REF" = refs/heads/main\n';
  const noDebug = "vars.ACTIONS_RUNNER_DEBUG != 'true' && vars.ACTIONS_STEP_DEBUG != 'true'";
  const ifMain = `    if: github.ref == 'refs/heads/main' && github.run_attempt == 1 && ${noDebug}\n`;
  const ofSign = '    needs: check\n';
  const selfTest = '        run: node --test scripts/lab-test-record.test.mjs\n';
  const command = '        run: node scripts/lab-test-record.mjs "$RUNNER_TEMP/lab-test-record"\n';
  const rows = [
    ['a tag instead of a commit', /actions\/attest@[0-9a-f]{40} # v4\.2\.2/, 'actions/attest@v4', 'every action is pinned by commit, with its version'],
    ['a branch instead of a commit', /actions\/checkout@[0-9a-f]{40} # v7\.0\.1/, 'actions/checkout@main', 'every action is pinned by commit, with its version'],
    ['another commit of a shared action', /setup-node@8fccf151/, 'setup-node@8fccf152', 'actions/setup-node has the commit CI uses'],
    ['another commit of the action that signs', /attest@1e69f48a/, 'attest@1e69f48b', 'the action that signs has the commit that was reviewed'],
    ['more rights for the check', '      contents: read\n', '      contents: write\n', 'the job that reads the record may only read'],
    ['the right to sign for the check', '      contents: read\n', '      contents: read\n      id-token: write\n', 'the job that reads the record may only read'],
    ['the right to store signatures for the check', '      contents: read\n', '      contents: read\n      attestations: write\n', 'the job that reads the record may only read'],
    ['more rights for the signing', '      attestations: write\n', '      attestations: write\n      contents: write\n', 'the job that signs may only sign'],
    ['all rights for the signing', /permissions:\n {6}id-token: write\n {6}attestations: write\n/, 'permissions: write-all\n', 'the job that signs may only sign'],
    ['all rights for every job', 'permissions: {}\n', 'permissions: write-all\n', 'no right is given to every job'],
    ['a check that may fail', command, `${command}        continue-on-error: true\n`, 'no failure is ignored'],
    ['a check job that may fail', '  check:\n', '  check:\n    continue-on-error: true\n', 'no failure is ignored'],
    ['a signing after a failed check', `${ofSign}${ifMain}`, `${ofSign}${ifMain.replace('if: ', 'if: always() && ')}`, 'no failure is ignored'],
    ['a signing beside the check', ofSign, '', 'nothing is signed before the check has passed'],
    ['the record in env', release, `${release}          LAB_RECORD: \${{ inputs.record }}\n`, 'no expression can hold an input'],
    ['the record in the env of every job', 'jobs:\n', 'env:\n  LAB_RECORD: ${{ github.event.inputs.record }}\njobs:\n', 'no expression can hold an input'],
    ['the record in the title of the run', 'name: lab-test-record\n\n', 'name: lab-test-record\nrun-name: ${{ inputs.record }}\n\n', 'no expression can hold an input'],
    ['the whole event in env', release, `${release}          EVENT: \${{ toJSON(github) }}\n`, 'no expression can hold an input'],
    ['the record in with', '          node-version: 22\n', '          node-version: 22\n          cache: ${{ inputs.record }}\n', 'no expression can hold an input'],
    ['the record in a command', selfTest, '        run: echo "${{ inputs.record }}"\n', 'no expression can hold an input'],
    ['the record in a command of several lines', selfTest, `        run: |\n          echo \${{ inputs.record }}\n          node --test scripts/lab-test-record.test.mjs\n`, 'no expression can hold an input'],
    ['another expression in a command', selfTest, '        run: echo ${{ runner.temp }}\n', 'no command holds an expression'],
    ['the event printed', selfTest, '        run: cat "$GITHUB_EVENT_PATH"\n', 'no step names an input or the event'],
    ['no exact test in the check', new RegExp(main.replace(/[$()]/g, '\\$&')), '', 'check first asks for exactly main'],
    ['no exact test before the signing', new RegExp(`(?<=attestations: write\\n {4}steps:\\n)${main.replace(/[$()]/g, '\\$&')}`), '', 'sign first asks for exactly main'],
    ['an exact test that lets everything through', 'run: test "$GITHUB_REF" = refs/heads/main\n', 'run: test "$GITHUB_REF" = refs/heads/main || true\n', 'check first asks for exactly main'],
    ['a check on any branch', ifMain, '', 'check runs on main only'],
    ['a check on any branch, once', ifMain, `    if: github.run_attempt == 1 && ${noDebug}\n`, 'check runs on main only'],
    ['a signing on any branch, once', `${ofSign}${ifMain}`, `${ofSign}    if: github.run_attempt == 1 && ${noDebug}\n`, 'sign runs on main only'],
    ['a check in a re-run', ifMain, `    if: github.ref == 'refs/heads/main' && ${noDebug}\n`, 'check runs in the first attempt only, never in a re-run'],
    ['a signing in a re-run', `${ofSign}${ifMain}`, `${ofSign}    if: github.ref == 'refs/heads/main' && ${noDebug}\n`, 'sign runs in the first attempt only, never in a re-run'],
    ...['ACTIONS_RUNNER_DEBUG', 'ACTIONS_STEP_DEBUG'].flatMap(name => [
      [`a check with debug logging from ${name}`, ifMain, ifMain.replace(` && vars.${name} != 'true'`, ''), 'check does not run while a variable switches debug logging on'],
      [`a signing with debug logging from ${name}`, `${ofSign}${ifMain}`, `${ofSign}${ifMain.replace(` && vars.${name} != 'true'`, '')}`, 'sign does not run while a variable switches debug logging on'],
    ]),
    ['a check with debug logging for somebody', ifMain, ifMain.replace('\n', " || github.actor == 'example'\n"), 'check does not run while a variable switches debug logging on'],
    ['a check in the second attempt', 'github.run_attempt == 1', 'github.run_attempt <= 2', 'check runs in the first attempt only, never in a re-run'],
    ['a check in a re-run that asks for it', 'github.run_attempt == 1', "github.run_attempt == 1 || github.actor == 'example'", 'check runs in the first attempt only, never in a re-run'],
    ['no concurrency group', /concurrency:\n.*\n.*\n/, '', 'one run at a time, and a running one is never cancelled'],
    ['a start that cancels a running one', 'cancel-in-progress: false', 'cancel-in-progress: true', 'one run at a time, and a running one is never cancelled'],
    ['a group for each run', 'group: lab-test-record', 'group: lab-test-record-${{ github.run_id }}', 'no expression can hold an input'],
    ['also on push', 'on:\n', 'on:\n  push:\n    branches: [main]\n', 'it is started by hand only'],
    ['a record that may be left out', "        description: The record as JSON; run lab-test-record.mjs --check on it first\n        required: true\n", "        description: The record\n        required: false\n", 'its inputs are the version and the record, both without a default'],
    ['the token for a whole job', '    timeout-minutes: 10\n    permissions:\n      contents: read\n', '    timeout-minutes: 10\n    env:\n      GH_TOKEN: ${{ github.token }}\n    permissions:\n      contents: read\n', 'nothing else is set'],
    ['the token for the self-test', selfTest, `        env:\n          GH_TOKEN: \${{ github.token }}\n${selfTest}`, 'only the check against the release gets the token'],
    ['no self-test', `      - name: Self-test the record check\n${selfTest}`, '', 'the first job tests, checks and hands over'],
    ['no check', /      - name: Check the record against the release\n(?: {8}.*\n)+/, '', 'only the check against the release gets the token'],
    ['a checkout that keeps its token', '          persist-credentials: false\n', '          persist-credentials: true\n', 'the first job tests, checks and hands over'],
    ['another Node', 'node-version: 22', 'node-version: latest', 'the first job tests, checks and hands over'],
    ['another file to sign', 'lab-test-record/predicate.json', 'lab-test-record/other.json', 'the second job signs what was handed over, and runs no script of ours'],
    ['another type of record', `predicate-type: ${predicateType}`, 'predicate-type: https://slsa.dev/provenance/v1', 'the second job signs what was handed over, and runs no script of ours'],
    ['a script in the signing job', '      - name: Sign the record\n', '      - run: node scripts/lab-test-record.mjs x\n      - name: Sign the record\n', 'the second job signs what was handed over, and runs no script of ours'],
    ['a runner that moves', 'runs-on: ubuntu-24.04', 'runs-on: ubuntu-latest', 'check runs on a pinned hosted runner'],
  ];
  const changed = rows.map(([name, from, to]) => {
    const text = workflowText.replace(from, () => to);
    assert.notEqual(text, workflowText, `${name}: nothing was changed`);
    return text;
  });
  parse(changed).forEach((workflow, index) => {
    const [name, , , message] = rows[index];
    assert.throws(() => assertWorkflow(changed[index], workflow), error => { assert.equal(error.message.split('\n')[0], message, name); return true; }, name);
  });
});

function assertCI(ci) {
  assert.ok(Object.hasOwn(ci.on, 'pull_request') && ci.on.push.branches.includes('main'), 'CI runs for pull requests and main');
  const runsIt = step => String(step.run).includes('scripts/lab-test-record.test.mjs');
  assert.deepEqual(Object.keys(ci.jobs).filter(job => ci.jobs[job].steps?.some(runsIt)), ['changes'], 'one job runs it, the one with the other script tests');
  const {steps, ...job} = ci.jobs.changes;
  assert.deepEqual([job.if, job['continue-on-error']], [undefined, undefined], 'that job always runs, and its failure counts');
  assert.deepEqual(steps.filter(runsIt), [{name: 'lab test record and its workflow contract checks', 'timeout-minutes': 5, run: 'node --test scripts/lab-test-record.test.mjs'}],
    'the step always runs, and its failure counts');
  const node = steps.findIndex(step => /^actions\/setup-node@[0-9a-f]{40}$/.test(step.uses));
  assert.ok(node >= 0 && node < steps.findIndex(runsIt), 'the pinned Node is there before it');
  assert.deepEqual([steps[node].if, steps[node].with], [undefined, {'node-version': 22}], 'the pinned Node is the one the workflow uses');
}

test('pull requests and main run this test in CI, on the pinned Node', () => {
  const [ci] = parse([read('.github/workflows/ci.yml')]);
  assertCI(ci);
  const at = steps => steps.findIndex(step => String(step.run).includes('lab-test-record'));
  const node = steps => steps.findIndex(step => String(step.uses).startsWith('actions/setup-node@'));
  for (const [name, message, change] of [
    ['no pull requests', 'CI runs for pull requests and main', ({on}) => { delete on.pull_request; }],
    ['not there', 'one job runs it, the one with the other script tests', (_, steps) => { steps.splice(at(steps), 1); }],
    ['in the job without the pinned Node', 'one job runs it, the one with the other script tests', ({jobs}, steps) => { jobs['helm-full'].steps.push(...steps.splice(at(steps), 1)); }],
    ['in a job that can be skipped', 'that job always runs, and its failure counts', ({jobs}) => { jobs.changes.if = "github.event_name == 'push'"; }],
    ['a step that can be skipped', 'the step always runs, and its failure counts', (_, steps) => { steps[at(steps)].if = 'false'; }],
    ['a failure that does not count', 'the step always runs, and its failure counts', (_, steps) => { steps[at(steps)]['continue-on-error'] = true; }],
    ['a failure that is hidden', 'the step always runs, and its failure counts', (_, steps) => { steps[at(steps)].run += ' || true'; }],
    ['no limit on its time', 'the step always runs, and its failure counts', (_, steps) => { delete steps[at(steps)]['timeout-minutes']; }],
    ['no pinned Node', 'the pinned Node is there before it', (_, steps) => { steps.splice(node(steps), 1); }],
    ['a Node that is not pinned', 'the pinned Node is there before it', (_, steps) => { steps[node(steps)].uses = 'actions/setup-node@v7'; }],
    ['the pinned Node after it', 'the pinned Node is there before it', (_, steps) => { steps.push(...steps.splice(node(steps), 1)); }],
    ['another Node', 'the pinned Node is the one the workflow uses', (_, steps) => { steps[node(steps)].with['node-version'] = 20; }],
  ]) {
    const changed = structuredClone(ci);
    change(changed, changed.jobs.changes.steps);
    assert.throws(() => assertCI(changed), error => { assert.equal(error.message.split('\n')[0], message, name); return true; }, name);
  }
});

test('no program this test starts can wait without end', () => {
  const text = read('scripts/lab-test-record.test.mjs');
  assert.deepEqual(text.match(/^import .*child_process.*$/gm), ["import {spawnSync} from 'node:child_process';"], 'nothing else can start a program');
  const [before, after, ...more] = text.split('spawnSync' + '(');
  assert.deepEqual([more, before.endsWith('timeout = 60_000) =>\n  ')], [[], true], 'one place starts it, and its limit is a minute');
  assert.match(after, /^program, args, \{encoding: 'utf8', \.\.\.options, input: undefined, stdio: \['ignore', 'pipe', 'pipe'\], timeout, killSignal: 'SIGKILL'\}\);\n/, 'nobody can take the limit away or give it an input');
  assert.equal(child(process.execPath, ['-e', 'setInterval(() => {}, 1000)'], {}, 200).error?.code, 'ETIMEDOUT', 'one that never ends is stopped');
});

// ---- Asks GitHub, reads only: WITSELF_LAB_RECORD_NETWORK=1 with a signed-in gh.

test('the real release 0.0.346 passes, and its signatures can be read without a right', {
  skip: process.env.WITSELF_LAB_RECORD_NETWORK === '1' ? false : 'NOT RUN: reads the network, set WITSELF_LAB_RECORD_NETWORK=1',
}, async () => {
  const directory = scratch();
  for (const [family, name, digests] of [
    ['linux', 'witself_0.0.346_linux_amd64.tar.gz', {archive: 'e09ce7d4d2639414924be270e10a4f73aa34e04393c7f799e3c827d87b4d22d1', program: '0e49689cd0d6cfb4b7a8f8784db022c5a55eb0b8dfc0b4635c72d8c1ca308296'}],
    ['windows', 'witself_0.0.346_windows_amd64.zip', {archive: '6f0cfb5e297d070c807b674dc73c532c25ade46e086b9c368156a22018828843', program: '49cb010cf4b81c27f7ce696da02fc2fe7ca739a5e86fee17b65f7af819abaf94'}],
  ]) {
    const real = (started, finished) => record(family, (s, p, c) => {
      s.subject[0].name = name;
      from('0.0.345')(c);
      p.passedTests = withoutUpdate(p.passedTests);
      Object.assign(c[4].annotations, {started, finished});
    }, digests);
    const output = join(directory, family);
    const at = Date.parse('2026-12-26T02:20:00Z');
    prepare({version: '0.0.346', record: real('2026-12-26T02:13:20Z', '2026-12-26T02:14:51Z'), output, now: at});
    assert.equal(readFileSync(join(output, 'subjects.txt'), 'utf8'), `${digests.archive}  ${name}\n${digests.program}  ${machines[family].program}\n`);
    assert.throws(() => prepare({version: '0.0.346', record: real('2026-12-25T13:33:00Z', '2026-12-25T13:40:00Z'), output: `${output}-early`, now: at}), {message: 'the run started before the tested version was published'});
    // The check job has no right to `attestations`. A public repository gives them to anyone, even without a token.
    const answer = await fetch(`https://api.github.com/repos/${repository}/attestations/sha256:${digests.archive}`);
    assert.equal(answer.status, 200);
  }
});
