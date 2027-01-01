#!/usr/bin/env node
// Only explicit brochure files, verified regular research-doc additions and
// modifications, or regular WitSelf app files of named kinds can replace
// application gates. Mixed scopes take the full lane.
import {appendFileSync, lstatSync, readFileSync, realpathSync} from 'node:fs';
import {execFileSync} from 'node:child_process';
import {fileURLToPath} from 'node:url';
import {docsIndex, isDocsFastLanePath, isDocsPath, validPath} from './docs-scope.mjs';
import {checkLocalIntegrity} from './local-roll-scope.mjs';
import {join} from 'node:path';

export const brochureFiles = Object.freeze([
  'web/product/README.md',
  'web/product/DISCOVERY.md',
  'web/product/content.mjs',
  'web/product/build.mjs',
  'web/product/styles.css',
  'web/product/app.js',
  'web/product/favicon.svg',
  'web/product/assets/screenshots/agent-console.png',
  'web/product/assets/screenshots/agent-tui.png',
  'web/product/assets/screenshots/manifest.json',
]);

// The WitSelf iPhone and iPad app. Nothing outside this folder names a file in
// it, and Go tooling, the release snapshot and the workspace guards read it only
// as files: so a change of regular files of these kinds, and nothing else, can
// neither break nor be covered by an application gate. A kind that is not named
// here, a link, or a submodule takes the full lane.
export const applePrefix = 'apps/apple/';
export const appleKinds = Object.freeze([
  'entitlements', 'gitignore', 'jpeg', 'jpg', 'json', 'md', 'otf', 'pbxproj', 'pdf', 'plist', 'png', 'py', 'sh',
  'strings', 'stringsdict', 'svg', 'swift', 'ttf', 'txt', 'xcconfig', 'xcprivacy', 'xcscheme', 'xcstrings',
  'xctestplan',
]);
// The app's checks run for a change of the app's files and for a change of the checks themselves.
export const appleCheckers = Object.freeze(['scripts/check-apple.sh', 'scripts/test-check-apple.sh']);
const appleInput = path => path.startsWith(applePrefix) || appleCheckers.includes(path);
// Every tracked file outside the folder that names it, kept exact by a test. Each was read
// for what it does with the app's files: these classify, check or describe them and none is
// a product check whose result changes with their content.
export const appleNamedOutside = Object.freeze([
  'CLAUDE.md',
  'scripts/check-apple.sh',
  'scripts/ci-product-scope.mjs',
  'scripts/ci-product-scope.test.mjs',
  'scripts/ci-product-workflow.test.mjs',
  'scripts/test-check-apple.sh',
  'scripts/test-nearest-application-run.sh',
]);
export function isAppleFastLanePath(path) {
  if (typeof path !== 'string' || !validPath(path) || !path.startsWith(applePrefix)) return false;
  const name = path.slice(path.lastIndexOf('/') + 1);
  const dot = name.lastIndexOf('.');
  return dot >= 0 && dot < name.length - 1 && appleKinds.includes(name.slice(dot + 1));
}

// Refusals specific to proving a docs or app event's comparison and checkout binding.
export const REASONS = Object.freeze([
  'merge-ref-unavailable', 'docs-checkout-mismatch', 'app-checkout-mismatch', 'comparison-unavailable',
]);

const full = reason => ({application: true, website: true, website_only: false,
  docs: true, docs_only: false, docs_index: true, apple: true, apple_only: false, reason});
const websiteInput = path => path.startsWith('web/product/') ||
  path.startsWith('web/plans/') || path.startsWith('infra/cloudflare/') ||
  path.startsWith('.github/workflows/') || path.startsWith('scripts/ci-product-') ||
  ['Makefile', 'CLAUDE.md'].includes(path);

function classify(paths, docsOnly = false, appleOnly = false) {
  if (!Array.isArray(paths) || paths.length === 0) return full('empty-comparison');
  if (paths.some(path => !validPath(path))) return full('invalid-path');
  const websiteOnly = paths.every(path => brochureFiles.includes(path));
  return {
    application: !websiteOnly && !docsOnly && !appleOnly,
    website: paths.some(websiteInput),
    website_only: websiteOnly,
    docs: paths.some(isDocsPath),
    docs_only: docsOnly,
    docs_index: paths.includes(docsIndex),
    apple: paths.some(appleInput),
    apple_only: appleOnly,
    reason: websiteOnly ? 'brochure-only' : docsOnly ? 'research-docs-only' : appleOnly ? 'app-only'
      : 'application-or-shared-change',
  };
}

// Path-only callers cannot establish the file type/status contract for docs or the app.
export function classifyPaths(paths) {
  return classify(paths);
}

export function parsePaths(buffer) {
  // Do not lose the second side of a rename or split filenames on whitespace.
  const text = new TextDecoder('utf-8', {fatal: true, ignoreBOM: true}).decode(buffer);
  if (text === '') return [];
  if (!text.endsWith('\0')) throw new Error('incomplete-path-list');
  const paths = text.slice(0, -1).split('\0');
  if (paths.some(path => !path)) throw new Error('empty-path-record');
  return paths;
}

const modes = new Set(['000000', '100644', '100755', '120000', '160000']);
const objectID = /^[a-f0-9]{40}$/;
function validChange(change) {
  if (!change || typeof change !== 'object' || !validPath(change.path) ||
      !modes.has(change.oldMode) || !modes.has(change.newMode) ||
      !objectID.test(change.oldOID ?? '') || !objectID.test(change.newOID ?? '') ||
      !['A', 'M', 'D', 'T', 'U'].includes(change.status)) return false;
  if (change.status === 'A') return change.oldMode === '000000' && change.newMode !== '000000' && /^0+$/.test(change.oldOID);
  if (change.status === 'D') return change.oldMode !== '000000' && change.newMode === '000000' && /^0+$/.test(change.newOID);
  if (change.status === 'U') return true;
  return change.oldMode !== '000000' && change.newMode !== '000000';
}

// --raw -z preserves status, both modes, and every filename. --no-renames emits
// source deletions separately, so even a rename within the docs allowlist fails
// the add/modify contract. Rename records reaching this parser are malformed.
export function parseChanges(buffer) {
  const fields = parsePaths(buffer);
  if (fields.length % 2) throw new Error('incomplete-change-list');
  const changes = [];
  for (let i = 0; i < fields.length; i += 2) {
    const match = /^:(\d{6}) (\d{6}) ([a-f0-9]{40}) ([a-f0-9]{40}) ([AMDTU])$/.exec(fields[i]);
    if (!match) throw new Error('invalid-change-record');
    const [, oldMode, newMode, oldOID, newOID, status] = match;
    const change = {path: fields[i + 1], oldMode, newMode, oldOID, newOID, status};
    if (!validChange(change)) throw new Error('invalid-change-record');
    changes.push(change);
  }
  return changes;
}

function allDocsChanges(changes, matchesPath) {
  return changes.length > 0 && changes.every(change => matchesPath(change.path) && change.newMode === '100644' &&
    (change.status === 'A' && change.oldMode === '000000' ||
     change.status === 'M' && change.oldMode === '100644'));
}

// Additions, edits and deletions of regular files. A rename is its deletion and
// its addition (--no-renames), so both of its sides lie below the folder. A link, a
// submodule, a change of type or a change of mode is not one.
const regularMode = mode => mode === '100644' || mode === '100755';
function allAppleChanges(changes) {
  return changes.length > 0 && changes.every(change => isAppleFastLanePath(change.path) && (
    change.status === 'A' && change.oldMode === '000000' && regularMode(change.newMode) ||
    change.status === 'M' && regularMode(change.oldMode) && change.newMode === change.oldMode ||
    change.status === 'D' && regularMode(change.oldMode) && change.newMode === '000000'));
}

export function classifyChanges(changes) {
  if (!Array.isArray(changes) || changes.length === 0) return full('empty-comparison');
  if (changes.some(change => !validChange(change))) return full('invalid-change-record');
  return classify(changes.map(change => change.path), allDocsChanges(changes, isDocsFastLanePath),
    allAppleChanges(changes));
}

function git(args, cwd) {
  return execFileSync('git', ['--no-replace-objects', '-c', 'core.filemode=true', '-c', 'core.fsmonitor=false', ...args],
    {cwd, maxBuffer: 32 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe']});
}

function changed(cwd, ...range) {
  return parseChanges(git(['diff', '--no-ext-diff', '--no-textconv', '--no-renames', '--ignore-submodules=none', '--raw',
    '--abbrev=40', '-z', ...range, '--'], cwd));
}

function untracked(cwd) {
  return parsePaths(git(['ls-files', '--others', '--exclude-standard', '-z'], cwd)).map(path => {
    if (!validPath(path)) throw new Error('invalid-path');
    const parts = path.split('/');
    let mode;
    for (let i = 1; i <= parts.length; i++) {
      const info = lstatSync(join(cwd, ...parts.slice(0, i)));
      if (i < parts.length) {
        if (info.isSymbolicLink() || !info.isDirectory()) throw new Error('nonregular-parent');
      } else if (info.isSymbolicLink()) mode = '120000';
      else if (info.isFile()) mode = info.mode & 0o111 ? '100755' : '100644';
      else throw new Error('nonregular-untracked-file');
    }
    return {path, status: 'A', oldMode: '000000', newMode: mode, oldOID: '0'.repeat(40), newOID: '0'.repeat(40)};
  });
}

function commit(ref, cwd) {
  if (!/^[a-f0-9]{40}$/i.test(ref ?? '') || /^0+$/.test(ref)) throw new Error('invalid-ref');
  git(['cat-file', '-e', `${ref}^{commit}`], cwd);
  return ref;
}

// One rule for both focused lanes: their jobs validate the checked-out tree.
function docsCheckoutMatches(eventName, event, head, target, cwd, declaredMerge) {
  const checkout = commit(git(['rev-parse', 'HEAD'], cwd).toString().trim(), cwd);
  if (checkout === head) return true;
  if (eventName !== 'pull_request') return false;
  // Actions normally checks out GitHub's test merge. Bind it to the event's
  // exact merge object and ordered base/head parents, not any two-parent commit.
  const payloadMerge = event?.pull_request?.merge_commit_sha;
  let merge;
  if (/^[a-f0-9]{40}$/i.test(payloadMerge ?? '')) {
    // A declared payload object governs. A missing object is still a git
    // comparison failure; a later lookup must not replace this declaration.
    merge = commit(payloadMerge, cwd);
  } else {
    try {
      merge = commit(declaredMerge, cwd);
    } catch {
      throw new Error('merge-ref-unavailable');
    }
  }
  if (checkout !== merge) return false;
  const parents = git(['rev-list', '--parents', '-n', '1', merge], cwd).toString().trim().split(' ');
  return parents.length === 3 && parents[0] === merge && parents[1] === target && parents[2] === head;
}

export function classifyEvent(eventName, event, cwd = process.cwd(), declaredMerge) {
  try {
    let base;
    let head;
    let target;
    if (eventName === 'pull_request') {
      head = commit(event?.pull_request?.head?.sha, cwd);
      target = commit(event?.pull_request?.base?.sha, cwd);
      base = commit(git(['merge-base', target, head], cwd).toString().trim(), cwd);
    } else if (eventName === 'push') {
      base = commit(event?.before, cwd);
      head = commit(event?.after, cwd);
      git(['merge-base', '--is-ancestor', base, head], cwd);
    } else {
      return full('unsupported-event');
    }
    const changes = changed(cwd, base, head);
    if (allDocsChanges(changes, isDocsPath) && !docsCheckoutMatches(eventName, event, head, target, cwd, declaredMerge)) {
      return full('docs-checkout-mismatch');
    }
    if (allAppleChanges(changes) && !docsCheckoutMatches(eventName, event, head, target, cwd, declaredMerge)) {
      return full('app-checkout-mismatch');
    }
    return classifyChanges(changes);
  } catch (error) {
    if (error.message === 'merge-ref-unavailable') return full('merge-ref-unavailable');
    // An unavailable comparison never permits skipping application checks.
    return full('comparison-unavailable');
  }
}

export function classifyLocal(baseRef, cwd = process.cwd()) {
  try {
    if (typeof baseRef !== 'string' || !baseRef || baseRef.startsWith('-')) return full('invalid-local-base');
    const integrity = checkLocalIntegrity(cwd);
    if (!integrity.safe) return full(integrity.reason);
    const target = commit(git(['rev-parse', '--verify', '--end-of-options', `${baseRef}^{commit}`], cwd).toString().trim(), cwd);
    const head = commit(git(['rev-parse', 'HEAD'], cwd).toString().trim(), cwd);
    const base = commit(git(['merge-base', target, head], cwd).toString().trim(), cwd);
    // Union each layer: an uncommitted reversal must not hide a committed or
    // staged application change that could still be pushed independently.
    const changes = [...changed(cwd, base, head), ...changed(cwd, '--cached', head),
      ...changed(cwd), ...untracked(cwd)];
    return classifyChanges(changes);
  } catch {
    return full('comparison-unavailable');
  }
}

// One commit of main against its first parent: the change its own push run was given to check.
// It reads history only; no checkout is being approved, so no checkout is compared.
export function classifyCommit(ref, cwd = process.cwd()) {
  try {
    const head = commit(ref, cwd);
    const parents = git(['rev-list', '--parents', '-n', '1', head], cwd).toString().trim().split(' ');
    if (parents.length < 2 || parents[0] !== head) return full('comparison-unavailable');
    return classifyChanges(changed(cwd, commit(parents[1], cwd), head));
  } catch {
    return full('comparison-unavailable');
  }
}

export function main(args = process.argv.slice(2), env = process.env) {
  let result;
  if (args.length === 2 && args[0] === '--base') {
    result = classifyLocal(args[1]);
  } else if (args.length === 2 && args[0] === '--commit') {
    // A reader's question about history: it prints and sets no workflow output.
    result = classifyCommit(args[1]);
    console.log(JSON.stringify(result));
    return result;
  } else if (args.length) {
    throw new Error('usage: ci-product-scope.mjs [--base origin/main | --commit SHA]');
  } else {
    try {
      const declaredMerge = env.GITHUB_EVENT_NAME === 'pull_request' ? env.WITSELF_CI_PR_MERGE_SHA?.trim() : undefined;
      result = classifyEvent(env.GITHUB_EVENT_NAME, JSON.parse(readFileSync(env.GITHUB_EVENT_PATH, 'utf8')), process.cwd(), declaredMerge);
    } catch {
      result = full('event-unavailable');
    }
  }
  console.log(JSON.stringify(result));
  if (env.GITHUB_OUTPUT) {
    appendFileSync(env.GITHUB_OUTPUT, ['application', 'website', 'website_only', 'docs', 'docs_only', 'docs_index',
      'apple', 'apple_only'].map(key => `${key}=${result[key]}\n`).join(''));
  }
  return result;
}

function invokedAsMain() {
  try {
    return Boolean(process.argv[1]) && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url));
  } catch {
    return false;
  }
}

if (invokedAsMain()) main();
