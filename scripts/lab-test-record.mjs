#!/usr/bin/env node
// Check one lab test record before .github/workflows/lab-test-record.yml signs it.
//
// A record is an in-toto Test Result statement (https://in-toto.io/attestation/test-result/v0.1) written by the
// install test on a lab machine. It arrives as untrusted text, and a signature made here is public and can never be
// taken back. So a record says only what this file lets it say: every field is from a closed list or matches a strict
// pattern, and nothing may be missing, unknown or repeated. A new step, note or system of the lab needs its line here
// first; that is wanted. A refusal names the field and the rule, never the refused value.
//
//   node scripts/lab-test-record.mjs --check FILE      every check that needs no network; writes nothing
//   node scripts/lab-test-record.mjs OUTPUT_DIRECTORY  in the workflow: takes the inputs from $GITHUB_EVENT_PATH, also
//                                                      checks the record against the release, writes the files to sign
import {execFileSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {fileURLToPath} from 'node:url';

const repository = 'witwave-ai/witself';
const predicateType = 'https://in-toto.io/attestation/test-result/v0.1';

// The first two steps. Without them a run says nothing about the release.
const cleanStart = 'starts clean';
const installation = 'install with the public command';
// The steps with a note.
const factList = 'before sign-in: fact list stops cleanly';
const selfShow = 'before sign-in: self show stops cleanly';
const installClaude = 'before sign-in: install claude stops cleanly';
const removal = 'after removing it, it is gone';
// "witself update" exists since this version. Its steps are in a record exactly when the version updated from knew the command, so that
// the records of earlier runs stay good.
const firstWithUpdate = '0.0.349';
// The steps of the lab's install test in the order they run. The second value names the only system that has the step, the third the
// lowest version that a run with this step can update from.
const stepList = [
  [cleanStart],
  [installation],
  ['a new terminal finds the right version', 'linux'],
  ['a new window finds the right version', 'windows'],
  ['the short name ws works'],
  ['help works'],
  ['lists the AI tools'],
  ['a wrong command is refused by name'],
  [factList],
  [selfShow],
  [installClaude],
  ['witself update says it is up to date', null, firstWithUpdate],
  ['installing twice works'],
  ['a version that does not exist is refused'],
  ['and the installed one still works'],
  ['an older version can be installed'],
  ['witself update brings the newest version', null, firstWithUpdate],
  ['updating from the older version works'],
  ['the installer leaves nothing extra behind'],
  ['one entry in PATH, not several', 'windows'],
  [removal],
  ['reached the end'],
];

// What a newcomer may stumble over; it never changes the result. A record carries only the code, this is its meaning. The
// third value is the last step before the note: a run without a result of that step did not get as far as the note.
// Windows says the two about the removal before that step, see checkRecord.
const noteList = [
  ['fact-list-names-no-sign-up', 'Before sign-in, "witself fact list" does not tell a newcomer to create an account.', factList],
  ['self-show-names-no-sign-up', 'Before sign-in, "witself self show" does not tell a newcomer to create an account.', selfShow],
  ['install-claude-names-no-sign-up', 'Before sign-in, "witself install claude" does not tell a newcomer to create an account.', installClaude],
  ['account-help-not-accepted', '"witself account --help" is not accepted.', installClaude],
  ['install-help-not-accepted', '"witself install --help" is not accepted.', installClaude],
  ['update-not-accepted', '"witself update" is not accepted.', installClaude],
  ['files-left-after-removal', 'After the program was removed, files it had made were still in the user folder.', removal],
  ['claude-folder-left-after-removal', 'After the program was removed, a .claude folder it had made was still there, without Claude Code.', removal, 'windows'],
];

export const stepsOf = (family, older) =>
  stepList.filter(([, only, first]) => (!only || only === family) && (!first || !isLower(older, first))).map(([name]) => name);
export const notesOf = family => noteList.filter(([, , , only]) => !only || only === family).map(([code]) => code);

const families = {
  linux: {program: 'witself', installer: 'install.sh', script: 'customer-linux.sh', processors: ['amd64', 'arm64'], archive: 'tar.gz'},
  windows: {program: 'witself.exe', installer: 'install.ps1', script: 'customer-windows.ps1', processors: ['amd64'], archive: 'zip'},
};

// The systems of the lab, with what belongs together: an Ubuntu and its kernel, a Windows version and the first part of
// its build. The number inside an Ubuntu version is its build. Mac has no lab machine and no steps yet.
const ubuntu = (version, kernel) => ({family: 'linux', id: 'ubuntu', version, kernel, kind: 'new virtual machine, thrown away afterwards'});
const systems = {
  'Ubuntu 24.04': ubuntu(/^(24\.04(?:\.\d{1,2})?) LTS$/, /^6\.8\.0-\d{1,4}-generic$/),
  'Ubuntu 26.04': ubuntu(/^(26\.04(?:\.\d{1,2})?) LTS$/, /^7\.0\.0-\d{1,4}-generic$/),
  'Windows 11 Pro': {family: 'windows', id: 'windows', builds: {'26H2': /^26300\.\d{1,5}$/}, kind: 'laptop'},
};

// What a record says about the run, in this order, each with exactly these fields.
const parts = [
  ['platform', 'uri', 'annotations'],
  ['installer', 'uri', 'digest'],
  ['test', 'digest', 'annotations'],
  ['updated from', 'uri'],
  ['full text', 'digest', 'annotations'],
];

const maximumBytes = 32 * 1024;
const clockSkew = 5 * 60 * 1000;
const longestRun = 60 * 60 * 1000;
const number = String.raw`(?:0|[1-9]\d{0,4})`;
const releaseNumber = String.raw`${number}\.${number}\.${number}`;
const releasedVersion = new RegExp(`^${releaseNumber}$`);
const download = new RegExp(String.raw`^witself_(${releaseNumber})_(linux|windows)_([a-z0-9]+)\.(tar\.gz|zip)$`);
const releasePage = new RegExp(String.raw`^https://github\.com/${repository}/releases/tag/v(${releaseNumber})$`);
const digestOfNothing = createHash('sha256').digest('hex');

// The second barrier, behind the closed lists: text shaped like an address, a folder, an id or a key is refused in any
// field, so that one careless line above cannot publish it.
export const privateShapes = {
  'IPv4 address': /\b\d{1,3}(?:\.\d{1,3}){3}\b/,
  'IPv6 or hardware address': /::[0-9a-f]|(?:[0-9a-f]{1,4}[:-]){5}[0-9a-f]/i,
  'name in a local network': /\b[\w-]+\.(?:local|lan|home|internal)\b/i,
  'e-mail address or sign-in in an address': /[\w.+-]+@[\w-]+\.[a-z]{2,}|:\/\/[^/\s]*@/i,
  'folder of a user or a machine': /\b[a-z]:\\|\\\\|[\\/](?:home|users|root|private|srv|var|tmp)\b|~\w/i,
  // The random part of a token may hold a hyphen (internal/token/token.go). An id has 16 letters (internal/id/id.go).
  'Witself token': /witself_[a-z]{2,8}_[\w-]{8,}/i,
  'Witself id': /\b[a-z]{2,12}_[a-z2-7]{16}\b/,
  'key of another service': /\bgh[a-z]_\w{16,}|github_pat_|\bAKIA[0-9A-Z]{12}|\bsk-[\w-]{8,}|\beyJ[\w-]{8,}|-----BEGIN/,
};

class Refusal extends Error {}
const fail = message => { throw new Refusal(message); };
const sha256 = data => createHash('sha256').update(data).digest('hex');

// Every name a record may use for a field, so that a refusal never repeats an unknown one.
const fieldNames = new Set(['_type', 'subject', 'predicateType', 'predicate', 'name', 'digest', 'sha256', 'uri', 'annotations',
  'result', 'configuration', 'passedTests', 'warnedTests', 'failedTests', 'os', 'version', 'build', 'kernel', 'arch', 'kind',
  'image_sha256', 'script', 'commit', 'changedSinceCommit', 'started', 'finished']);

function refusePrivate(value, where) {
  if (typeof value === 'string') {
    if (Object.values(privateShapes).some(shape => shape.test(value))) fail(`${where || 'the record'} may hold something private`);
  } else if (Array.isArray(value)) {
    value.forEach((item, index) => refusePrivate(item, `${where}[${index}]`));
  } else if (value !== null && typeof value === 'object') {
    for (const [key, item] of Object.entries(value)) {
      refusePrivate(key, `a field name in ${where || 'the record'}`);
      refusePrivate(item, `${where}${where && '.'}${fieldNames.has(key) ? key : '(unknown field)'}`);
    }
  }
}

function exact(value, keys, where) {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) fail(`${where} is not an object`);
  for (const key of keys) if (!Object.hasOwn(value, key)) fail(`${where} has no ${key}`);
  if (Object.keys(value).length !== keys.length) fail(`${where} has an unknown field`);
  return value;
}

// A pattern turns a list of one text into that text, so every field is first asked for its type.
function matching(value, pattern, where, rule) {
  const match = typeof value === 'string' ? pattern.exec(value) : null;
  if (!match) fail(`${where} is not ${rule}`);
  return match;
}

function equal(value, expected, where, rule) {
  if (value !== expected) fail(`${where} is not ${rule}`);
}

function listed(value, list, where) {
  if (typeof value !== 'string' || !list.includes(value)) fail(`${where} is not on the closed list`);
  return value;
}

// Names from a closed list, each at most once and in the order of that list.
function inOrder(value, list, where) {
  if (!Array.isArray(value)) fail(`${where} is not a list`);
  let last = -1;
  value.forEach((name, index) => {
    const position = list.indexOf(listed(name, list, `${where}[${index}]`));
    if (position <= last) fail(`${where}[${index}] is repeated or out of order`);
    last = position;
  });
  return value;
}

function hash(value, length, where, rule) {
  matching(value, new RegExp(`^[0-9a-f]{${length}}$`), where, rule);
  if (value === digestOfNothing || /^(.)\1*$/.test(value)) fail(`${where} is a placeholder or the hash of nothing`);
  return value;
}

const digest = (value, where) => hash(exact(value, ['sha256'], where).sha256, 64, `${where}.sha256`, 'a SHA-256');

function time(value, where) {
  matching(value, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/, where, 'a time in the form 2026-12-26T02:13:15Z');
  const milliseconds = Date.parse(value);
  if (Number.isNaN(milliseconds) || new Date(milliseconds).toISOString() !== value.replace('Z', '.000Z')) fail(`${where} is not a real time`);
  return milliseconds;
}

function isLower(one, other) {
  const [a, b] = [one, other].map(version => version.split('.').map(Number));
  const differs = a.findIndex((part, index) => part !== b[index]);
  return differs >= 0 && a[differs] < b[differs];
}

// All checks that need no network. The version is the one the workflow was started for, or null to take the record's own.
export function checkRecord(record, version, now) {
  if (version !== null) matching(version, releasedVersion, 'the version', 'a released version');
  if (typeof record !== 'string' || record === '' || Buffer.byteLength(record) > maximumBytes) fail('the record is missing or too large');
  let statement;
  try { statement = JSON.parse(record); } catch { fail('the record is not JSON'); }
  // JSON.parse keeps the last of two equal names, so a reader of the text may have seen another value than the signed one.
  if (record.replace(/"(?:[^"\\]|\\.)*"|\s+/g, part => (part[0] === '"' ? part : '')) !== JSON.stringify(statement)) {
    fail('the record repeats a field name or spells its JSON in an unusual way');
  }
  refusePrivate(statement, '');
  exact(statement, ['_type', 'subject', 'predicateType', 'predicate'], 'the record');
  equal(statement._type, 'https://in-toto.io/Statement/v1', '_type', 'an in-toto statement');
  equal(statement.predicateType, predicateType, 'predicateType', 'a test result');

  // The download decides what the rest must say: its system, its processor, its program, its installer and its test.
  if (!Array.isArray(statement.subject) || statement.subject.length !== 2) fail('subject does not name the archive and the program');
  const [archive, program] = statement.subject.map((item, index) => {
    exact(item, ['name', 'digest'], `subject[${index}]`);
    return {name: item.name, sha256: digest(item.digest, `subject[${index}].digest`)};
  });
  const [, tested, familyName, processor, ending] = matching(archive.name, download, 'subject[0].name', 'a download the lab tests');
  const family = families[familyName];
  if (!family.processors.includes(processor) || family.archive !== ending) fail('subject[0].name is not a download the lab tests');
  if (version !== null) equal(tested, version, 'subject[0].name', 'a download of the version to sign for');
  equal(program.name, family.program, 'subject[1].name', 'the program of that download');

  const predicate = exact(statement.predicate, ['result', 'configuration', 'passedTests', 'warnedTests', 'failedTests'], 'predicate');
  const configuration = predicate.configuration;
  if (!Array.isArray(configuration) || configuration.length !== parts.length) fail('predicate.configuration does not have its five parts');
  const where = parts.map((part, index) => `predicate.configuration[${index}]`);
  const [platform, installer, script, updated, full] = parts.map(([name, ...fields], index) => {
    const item = exact(configuration[index], ['name', ...fields], where[index]);
    equal(item.name, name, `${where[index]}.name`, `"${name}"`);
    return item;
  });

  const about = platform.annotations;
  const inAbout = `${where[0]}.annotations`;
  exact(about, familyName === 'linux' ? ['os', 'version', 'build', 'kernel', 'arch', 'kind', 'image_sha256'] : ['os', 'version', 'build', 'arch', 'kind'], inAbout);
  const system = systems[listed(about.os, Object.keys(systems), `${inAbout}.os`)];
  equal(system.family, familyName, `${inAbout}.os`, 'a system for that download');
  if (familyName === 'windows') {
    if (typeof about.version !== 'string' || !Object.hasOwn(system.builds, about.version)) fail(`${inAbout}.version is not a version of that system`);
    matching(about.build, system.builds[about.version], `${inAbout}.build`, 'a build of that version');
  } else {
    const [, build] = matching(about.version, system.version, `${inAbout}.version`, 'a version of that system');
    equal(about.build, build, `${inAbout}.build`, 'the build of that version');
    matching(about.kernel, system.kernel, `${inAbout}.kernel`, 'a kernel of that system');
  }
  equal(about.arch, processor, `${inAbout}.arch`, 'the processor of that download');
  equal(about.kind, system.kind, `${inAbout}.kind`, 'the kind of machine the lab has for that system');
  if (familyName === 'linux') hash(about.image_sha256, 64, `${inAbout}.image_sha256`, 'a SHA-256');
  equal(platform.uri, `pkg:generic/${system.id}@${about.build}?arch=${about.arch}`, `${where[0]}.uri`, 'the address made from the annotations');

  equal(installer.uri, `https://raw.githubusercontent.com/${repository}/main/${family.installer}`, `${where[1]}.uri`, 'the public installer of that system');
  digest(installer.digest, `${where[1]}.digest`);
  digest(script.digest, `${where[2]}.digest`);
  exact(script.annotations, ['script', 'commit', 'changedSinceCommit'], `${where[2]}.annotations`);
  equal(script.annotations.script, family.script, `${where[2]}.annotations.script`, 'the test of that system');
  hash(script.annotations.commit, 40, `${where[2]}.annotations.commit`, 'a commit');
  equal(script.annotations.changedSinceCommit, false, `${where[2]}.annotations.changedSinceCommit`, 'false');
  const [, older] = matching(updated.uri, releasePage, `${where[3]}.uri`, 'the page of a release');
  if (!isLower(older, tested)) fail(`${where[3]}.uri is not lower than the tested version`);

  digest(full.digest, `${where[4]}.digest`);
  exact(full.annotations, ['started', 'finished'], `${where[4]}.annotations`);
  const started = time(full.annotations.started, `${where[4]}.annotations.started`);
  const finished = time(full.annotations.finished, `${where[4]}.annotations.finished`);
  if (started >= finished) fail(`${where[4]}.annotations.finished is not after started`);
  if (finished > now + clockSkew) fail(`${where[4]}.annotations.finished is in the future`);
  // The lab stops a test after eight minutes. So after more than an hour the record was not made right after its run, but later, from
  // a kept text: then its end is not the end of the run, and its commit and its test may be others too.
  if (finished - started > longestRun) fail(`${where[4]}.annotations.finished is more than an hour after started`);

  const steps = stepsOf(familyName, older);
  const passed = inOrder(predicate.passedTests, steps, 'predicate.passedTests');
  const failed = inOrder(predicate.failedTests, steps, 'predicate.failedTests');
  const warned = inOrder(predicate.warnedTests, notesOf(familyName), 'predicate.warnedTests');
  equal(predicate.result, failed.length === 0 ? 'PASSED' : 'FAILED', 'predicate.result', 'the result of its steps');
  if (passed.some(step => failed.includes(step))) fail('predicate.failedTests has a step that also passed');
  // A step in neither list did not run to its end: the test says something about a step only after it. That is so only in
  // a run that hung or was cut off: one gap, and the end was not reached.
  const missing = steps.filter(step => !passed.includes(step) && !failed.includes(step));
  if (missing.length > 0) {
    if (failed.at(-1) !== steps.at(-1)) fail('predicate.passedTests lacks a step and predicate.failedTests does not name it');
    const first = steps.indexOf(missing[0]);
    if (missing.some((step, index) => step !== steps[first + index])) fail('predicate.passedTests lacks steps in more than one place');
  }
  // Trouble of the lab itself is no result of the release: a machine that was not clean, or was lost before the end of the
  // installation. An installer that hangs looks the same, so it gives no signed record either.
  if (!passed.includes(cleanStart)) fail(`predicate.passedTests lacks "${cleanStart}", so the run says nothing about the release`);
  if (!passed.includes(installation) && !failed.includes(installation)) {
    fail(`predicate has no result of "${installation}", so the run did not reach the product`);
  }
  // A note is about something that ran. The Windows test cleans up before its removal step, also after a run that stopped in the
  // middle. So there a machine that was lost right after that leaves the note without the step.
  warned.forEach((code, index) => {
    const [, , step] = noteList.find(([name]) => name === code);
    if (passed.includes(step) || failed.includes(step) || (step === removal && familyName === 'windows')) return;
    fail(`predicate.warnedTests[${index}] is about a step without a result`);
  });
  return {version: tested, older, archive, program, predicate, started};
}

// The program inside a release archive. An archive holds exactly one file of that name, at its top level.
export function programInside(path, name) {
  const [list, read] = path.endsWith('.zip')
    ? [['unzip', ['-Z1', path]], ['unzip', ['-p', path, name]]]
    : [['tar', ['-tzf', path]], ['tar', ['-xzOf', path, name]]];
  const entries = execFileSync(...list, {encoding: 'utf8'}).split('\n').filter(entry => entry.split('/').at(-1) === name);
  if (entries.length !== 1 || entries[0] !== name) fail('the archive does not hold the program once');
  return execFileSync(...read, {maxBuffer: 512 * 1024 * 1024});
}

export function checkFiles({archive, program}, path) {
  if (sha256(readFileSync(path)) !== archive.sha256) fail('subject[0].digest.sha256 is not the one of the released archive');
  if (sha256(programInside(path, program.name)) !== program.sha256) fail('subject[1].digest.sha256 is not the one of the program in the archive');
}

const runGitHub = args => execFileSync('gh', args, {encoding: 'utf8', stdio: ['ignore', 'pipe', 'inherit'], maxBuffer: 16 * 1024 * 1024});

// Everything the workflow signs is checked here first, and nothing is written before all of it has passed.
export function prepare({version, record, output, now, gh = runGitHub}) {
  const checked = checkRecord(record, version, now);
  const ask = (refusal, ...args) => { try { return gh(args); } catch { return fail(refusal); } };
  for (const [name, wanted] of [['the tested version', version], ['the version updated from', checked.older]]) {
    const answer = ask(`${name} has no public release`, 'api', `repos/${repository}/releases/tags/v${wanted}`, '--jq', '{tag_name, draft, prerelease, published_at}');
    const release = JSON.parse(answer);
    if (release.tag_name !== `v${wanted}` || release.draft !== false || release.prerelease !== false) fail(`${name} has no public release`);
    if (checked.started < time(release.published_at, `the publication of ${name}`)) fail(`the run started before ${name} was published`);
  }
  // The same proof the release itself demands of its archives, see scripts/verify-release-artifact-contract.sh.
  const [commit] = matching(ask('the release has no commit', 'api', `repos/${repository}/commits/refs/tags/v${version}`, '--jq', '.sha').trim(), /^[0-9a-f]{40}$/, 'the commit of the release', 'a commit');
  const directory = mkdtempSync(join(tmpdir(), 'lab-test-record-'));
  try {
    const path = join(directory, checked.archive.name);
    ask('the released archive could not be downloaded', 'release', 'download', `v${version}`, '--repo', repository, '--pattern', checked.archive.name, '--dir', directory);
    ask('the released archive has no valid proof of its build', 'attestation', 'verify', path, '--repo', repository,
      '--signer-workflow', `${repository}/.github/workflows/release.yml`, '--signer-digest', commit,
      '--source-ref', `refs/tags/v${version}`, '--source-digest', commit, '--deny-self-hosted-runners');
    checkFiles(checked, path);
  } finally {
    rmSync(directory, {recursive: true, force: true});
  }
  mkdirSync(output); // a new directory, so nothing older can be signed with it
  writeFileSync(join(output, 'subjects.txt'), `${checked.archive.sha256}  ${checked.archive.name}\n${checked.program.sha256}  ${checked.program.name}\n`);
  writeFileSync(join(output, 'predicate.json'), `${JSON.stringify(checked.predicate)}\n`);
  return checked;
}

// The runner prints every `env:` and `with:` of a step, but not this file, so the record is not in the log of a normal
// run. Debug logging would show it, also a refused one. So both jobs of the workflow run in the first attempt only, and not
// while a variable of the repository switches debug logging on. A secret can do the same, and the workflow cannot see that.
function workflowInputs(path) {
  let event;
  try { event = JSON.parse(readFileSync(path, 'utf8')); } catch { fail('the event file is missing or not JSON'); }
  for (const name of ['version', 'record']) if (typeof event?.inputs?.[name] !== 'string') fail(`the event has no input ${name}`);
  return event.inputs;
}

function readRecord(path) {
  try { return new TextDecoder('utf-8', {fatal: true, ignoreBOM: true}).decode(readFileSync(path)); } catch { return fail('the file is missing or not UTF-8 text'); }
}

function main(args) {
  const say = ({archive, predicate}, more) => console.log(`lab test record: ${archive.name} ${predicate.result}, ${more}`);
  if (args.length === 2 && args[0] === '--check') {
    say(checkRecord(readRecord(args[1]), null, Date.now()), 'passed every check that needs no network');
  } else if (args.length === 1 && !args[0].startsWith('-')) {
    const {version, record} = workflowInputs(process.env.GITHUB_EVENT_PATH ?? '');
    say(prepare({version, record, output: args[0], now: Date.now()}), 'ready to sign');
  } else {
    console.error('usage: lab-test-record.mjs --check FILE | OUTPUT_DIRECTORY');
    return 2;
  }
  return 0;
}

function invokedAsMain() {
  try {
    return Boolean(process.argv[1]) && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url));
  } catch {
    return false;
  }
}

if (invokedAsMain()) {
  try {
    process.exitCode = main(process.argv.slice(2));
  } catch (error) {
    // The message of any other error may quote the record, so only its kind is shown.
    console.error(`lab test record refused: ${error instanceof Refusal ? error.message : `unexpected ${error.code ?? error.name}`}`);
    process.exitCode = 1;
  }
}
