#!/usr/bin/env node
// Check one lab test record before .github/workflows/lab-test-record.yml signs it.
//
// A record is an in-toto Test Result statement (https://in-toto.io/attestation/test-result/v0.1) written by the
// install test on a lab machine. It arrives as untrusted text. Only the form checked here is signed, and only for a
// file our own release workflow built: the archive and the program inside it must be the ones named in the record.
//
//   LAB_VERSION=0.0.347 LAB_RECORD='{...}' node scripts/lab-test-record.mjs OUTPUT_DIRECTORY
import {execFileSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {mkdirSync, readFileSync, writeFileSync} from 'node:fs';
import {join} from 'node:path';
import {pathToFileURL} from 'node:url';

export const repository = 'witwave-ai/witself';
export const predicateType = 'https://in-toto.io/attestation/test-result/v0.1';
const configurationNames = ['platform', 'installer', 'test', 'updated from', 'full text'];
const platformKeys = ['os', 'version', 'build', 'kernel', 'arch', 'kind', 'installed', 'image_sha256'];
const maximumBytes = 32 * 1024;
const hex = /^[0-9a-f]{64}$/;
// The signature is public for good: no address, no name of a person's folder, no key.
const privateText = /\b(?:192\.168|10\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01]))\.\d{1,3}\.\d{1,3}\b|[\w.+-]+@[\w-]+\.[a-z]{2,}|witself_[a-z]{2,8}_\w{8,}|\b[A-Z]:\\|\/(?:home|Users|root)\//i;

const fail = message => { throw new Error(message); };
const sha256 = data => createHash('sha256').update(data).digest('hex');

function exact(value, required, optional, where) {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) fail(`${where} is not an object`);
  for (const key of required) if (!Object.hasOwn(value, key)) fail(`${where} has no ${key}`);
  for (const key of Object.keys(value)) if (!required.includes(key) && !optional.includes(key)) fail(`${where} has an unknown field`);
  return value;
}

function text(value, where, limit = 300) {
  if (typeof value !== 'string' || value === '' || value.length > limit) fail(`${where} is not a short text`);
  if (/[\p{Cc}\p{Cf}\p{Zl}\p{Zp}]/u.test(value)) fail(`${where} holds a control character`);
  if (privateText.test(value)) fail(`${where} may hold something private`);
  return value;
}

function digest(value, where) {
  if (!hex.test(exact(value, ['sha256'], [], where).sha256)) fail(`${where} is not a SHA-256`);
  return value.sha256;
}

function names(value, where) {
  if (!Array.isArray(value) || value.length > 200) fail(`${where} is not a list of steps`);
  value.forEach((name, index) => text(name, `${where}[${index}]`));
  return value;
}

export function checkRecord(record, version) {
  if (!/^\d{1,4}\.\d{1,4}\.\d{1,6}$/.test(version)) fail('the version is not a released version');
  if (typeof record !== 'string' || Buffer.byteLength(record) > maximumBytes) fail('the record is missing or too large');
  let statement;
  try { statement = JSON.parse(record); } catch { fail('the record is not JSON'); }
  exact(statement, ['_type', 'subject', 'predicateType', 'predicate'], [], 'the record');
  if (statement._type !== 'https://in-toto.io/Statement/v1' || statement.predicateType !== predicateType) fail('the record is not a test result');

  if (!Array.isArray(statement.subject) || statement.subject.length !== 2) fail('the record must name the archive and the program');
  const [archive, program] = statement.subject.map((item, index) => {
    exact(item, ['name', 'digest'], [], `subject[${index}]`);
    return {name: text(item.name, `subject[${index}].name`), sha256: digest(item.digest, `subject[${index}].digest`)};
  });
  const target = ['windows_amd64.zip', 'linux_amd64.tar.gz', 'linux_arm64.tar.gz', 'darwin_arm64.tar.gz', 'darwin_amd64.tar.gz']
    .find(suffix => archive.name === `witself_${version}_${suffix}`);
  if (!target) fail(`the record is not about a download of ${version}`);
  if (program.name !== (target.startsWith('windows') ? 'witself.exe' : 'witself')) fail('the record names another program');

  const predicate = exact(statement.predicate, ['result', 'configuration', 'passedTests', 'warnedTests', 'failedTests'], [], 'the result');
  const passed = names(predicate.passedTests, 'passedTests');
  names(predicate.warnedTests, 'warnedTests');
  const failed = names(predicate.failedTests, 'failedTests');
  if (predicate.result !== (failed.length === 0 ? 'PASSED' : 'FAILED')) fail('the result does not match its steps');
  if (failed.length === 0 && !(passed[0] === 'starts clean' && passed.at(-1) === 'reached the end')) fail('the run is not complete');
  if (passed.some(name => failed.includes(name))) fail('a step both passed and failed');

  const configuration = predicate.configuration;
  if (!Array.isArray(configuration) || configuration.map(item => item?.name).join('|') !== configurationNames.join('|')) fail('the configuration is not the expected one');
  const [platform, installer, test, updated, full] = configuration;
  exact(platform, ['name', 'uri', 'annotations'], [], 'platform');
  text(platform.uri, 'platform.uri');
  exact(platform.annotations, ['os', 'version', 'arch', 'kind'], platformKeys, 'platform.annotations');
  for (const [key, value] of Object.entries(platform.annotations)) text(value, `platform.annotations.${key}`);
  if (!target.includes(`_${platform.annotations.arch}.`)) fail('the platform does not fit the download');
  exact(installer, ['name', 'uri', 'digest'], [], 'installer');
  digest(installer.digest, 'installer.digest');
  if (installer.uri !== `https://raw.githubusercontent.com/${repository}/main/install.${target.startsWith('windows') ? 'ps1' : 'sh'}`) fail('the installer is not the public one');
  exact(test, ['name', 'digest', 'annotations'], [], 'test');
  digest(test.digest, 'test.digest');
  exact(test.annotations, ['script', 'commit', 'changedSinceCommit'], [], 'test.annotations');
  if (!/^[a-z0-9-]{1,40}\.(?:sh|ps1)$/.test(test.annotations.script)) fail('the test is not named');
  if (!/^[0-9a-f]{40}$/.test(test.annotations.commit) || test.annotations.changedSinceCommit !== false) fail('the test was not a saved version');
  exact(updated, ['name', 'uri'], [], 'updated from');
  if (!new RegExp(`^https://github\\.com/${repository}/releases/tag/v\\d+\\.\\d+\\.\\d+$`).test(updated.uri)) fail('updated from is not a release');
  exact(full, ['name', 'digest', 'annotations'], [], 'full text');
  digest(full.digest, 'full text.digest');
  exact(full.annotations, ['started', 'finished'], [], 'full text.annotations');
  for (const key of ['started', 'finished']) if (!/^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/.test(full.annotations[key])) fail(`${key} is not a time`);
  if (full.annotations.started >= full.annotations.finished) fail('the run ends before it starts');
  return {archive, program, predicate};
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
  if (sha256(readFileSync(path)) !== archive.sha256) fail('the record is about another archive');
  if (sha256(programInside(path, program.name)) !== program.sha256) fail('the record is about another program');
}

function main(output) {
  const version = process.env.LAB_VERSION ?? '';
  const checked = checkRecord(process.env.LAB_RECORD ?? '', version);
  mkdirSync(output, {recursive: true});
  const gh = (...args) => execFileSync('gh', args, {stdio: ['ignore', 'ignore', 'inherit']});
  gh('release', 'download', `v${version}`, '--repo', repository, '--pattern', checked.archive.name, '--dir', output);
  const path = join(output, checked.archive.name);
  gh('attestation', 'verify', path, '--repo', repository, '--signer-workflow', `${repository}/.github/workflows/release.yml`, '--source-ref', `refs/tags/v${version}`);
  checkFiles(checked, path);
  writeFileSync(join(output, 'subjects.txt'), `${checked.archive.sha256}  ${checked.archive.name}\n${checked.program.sha256}  ${checked.program.name}\n`);
  writeFileSync(join(output, 'predicate.json'), `${JSON.stringify(checked.predicate)}\n`);
  console.log(`lab test record: ${checked.archive.name} ${checked.predicate.result}`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  if (process.argv.length !== 3) {
    console.error('usage: lab-test-record.mjs OUTPUT_DIRECTORY');
    process.exit(2);
  }
  try { main(process.argv[2]); } catch (error) {
    console.error(`lab test record refused: ${error.message.split('\n')[0]}`);
    process.exit(1);
  }
}
