#!/usr/bin/env node
// Local pre-push selection. Research documentation shares its gate with CI.
// The WitSelf app's gate adds what CI's runners cannot do: the build and the UI tests.
import {spawnSync} from 'node:child_process';
import {createHash} from 'node:crypto';
import {lstatSync, readFileSync, realpathSync} from 'node:fs';
import {resolve} from 'node:path';
import {fileURLToPath} from 'node:url';
import {classifyLocal as classifyProduct} from './ci-product-scope.mjs';
import {classifyLocal as classifyRoll, checkLocalIntegrity, checkLocalContext} from './local-roll-scope.mjs';
import {checkLocalRoll, GateFailure, RollIneligible} from './check-local-roll.mjs';
import {captureLocalDocsState} from './run-docs-check.mjs';

const BASE = 'origin/main';

// apple: whether the change reaches the WitSelf app. Only an exact false says it does not.
function select(cwd, productClassifier, rollClassifier, integrityChecker) {
  let apple = true;
  try {
    if (integrityChecker(cwd).safe !== true) return {gate: 'application', apple};
    const scope = productClassifier(BASE, cwd);
    apple = scope.apple !== false;
    if (scope.website_only === true) return {gate: 'website', apple};
    if (scope.docs_only === true) return {gate: 'documentation', apple};
    if (scope.apple_only === true) return {gate: 'apple', apple};
    if (rollClassifier(BASE, cwd).roll_only === true) return {gate: 'release-roll', apple};
  } catch {
    // A missing comparison or unsupported change never earns the shorter path.
  }
  return {gate: 'application', apple};
}

export function selectLocalGate(cwd, productClassifier = classifyProduct, rollClassifier = classifyRoll, integrityChecker = checkLocalIntegrity) {
  return select(cwd, productClassifier, rollClassifier, integrityChecker).gate;
}

// The app lane approves the bytes it built and tested, so a change made while Xcode ran is not
// approved: the commit, the base, the index, every tracked difference and every untracked file.
export function captureLocalAppleState(cwd) {
  const hash = createHash('sha256');
  const add = value => {
    const bytes = Buffer.isBuffer(value) ? value : Buffer.from(value);
    hash.update(String(bytes.length)); hash.update(':'); hash.update(bytes);
  };
  const git = (...args) => {
    const result = spawnSync('git', args, {cwd, maxBuffer: 512 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe']});
    if (result.error || result.signal || result.status !== 0) throw new Error('local check: checkout state unavailable');
    return result.stdout;
  };
  for (const args of [
    ['rev-parse', '--verify', 'HEAD^{commit}'],
    ['rev-parse', '--verify', `${BASE}^{commit}`],
    ['ls-files', '--stage', '-z'],
    ['diff', '--no-ext-diff', '--no-textconv', '--binary', 'HEAD', '--'],
  ]) add(git(...args));
  const untracked = new TextDecoder('utf-8', {fatal: true}).decode(git('ls-files', '--others', '--exclude-standard', '-z'));
  if (untracked && !untracked.endsWith('\0')) throw new Error('local check: incomplete untracked path list');
  for (const path of untracked ? untracked.slice(0, -1).split('\0') : []) {
    const full = resolve(cwd, path), info = lstatSync(full);
    if (!info.isFile() || info.isSymbolicLink()) throw new Error('local check: unsupported untracked file');
    add(path); add(String(info.mode)); add(readFileSync(full));
  }
  return hash.digest('hex');
}

// The app's checks take their release snapshot rows from the product's own test. The variable
// that names another file is for the tests of scripts/check-apple.sh, so a caller's environment
// does not reach the checks with it.
function appleEnvironment(env) {
  return Object.fromEntries(Object.entries(env).filter(([name]) => name !== 'WITSELF_APPLE_SNAPSHOT_TEST'));
}

function execute(file, args, options) {
  const result = spawnSync(file, args, {...options, stdio: 'inherit'});
  if (result.error || result.signal || result.status !== 0) {
    throw new Error(`local check: ${file} did not complete successfully`);
  }
}

export async function runLocalChecks({
  cwd = process.cwd(), env = process.env, run = execute,
  productClassifier = classifyProduct, rollClassifier = classifyRoll,
  integrityChecker = checkLocalIntegrity,
  contextChecker = checkLocalContext,
  verifyRoll = checkLocalRoll, log = console.log,
  captureDocsState = captureLocalDocsState,
  captureAppleState = captureLocalAppleState,
} = {}) {
  // Never classify against a stale remote-tracking ref or accept a caller's
  // substitute base. Tests inject operations directly, not through CLI flags.
  if (contextChecker(cwd).safe !== true) throw new Error('local check: repository context unavailable');
  run('git', ['fetch', 'origin'], {cwd, env});
  const selected = select(cwd, productClassifier, rollClassifier, integrityChecker);
  let gate = selected.gate;
  log(`local check: selected ${gate}`);
  const docsState = gate === 'documentation' ? captureDocsState(cwd) : undefined;
  const appleState = gate === 'apple' ? captureAppleState(cwd) : undefined;
  if (gate === 'website') {
    run('npm', ['ci', '--ignore-scripts', '--prefix', 'infra/cloudflare/control-plane'], {cwd, env});
    run('make', ['check-product-site'], {cwd, env});
  } else if (gate === 'documentation') {
    // This selector approves the complete local state, even when invoked from
    // an environment carrying an unrelated GitHub event comparison.
    run('make', ['check-docs'], {cwd, env: {...env, GITHUB_ACTIONS: 'false'}});
  } else if (gate === 'apple') {
    // This lane's approval is the build and the UI tests. A machine without
    // Xcode cannot give it, so there the gate fails instead of passing unrun.
    run('make', ['check-apple'], {cwd, env: {...appleEnvironment(env), WITSELF_TEST_REQUIRE_XCODE: '1'}});
  } else if (gate === 'release-roll') {
    // Bad or unavailable release evidence is a refusal. Passing application
    // tests cannot make an incorrect released artifact safe to deploy.
    try {
      const proof = await verifyRoll({baseRef: BASE, cwd});
      if (proof?.passed !== true) throw new Error('local check: release verification did not pass');
    } catch (error) {
      if (!(error instanceof RollIneligible)) throw error;
      gate = 'application';
      log('local check: migration sources differ; selected application');
    }
  }
  if (gate === 'application') {
    run('make', ['check'], {cwd, env: {
      ...env, WITSELF_TEST_REQUIRE_DATABASE: '1', WITSELF_TEST_REQUIRE_NODE: '1',
      WITSELF_TEST_REQUIRE_PACKAGE_DATABASE: '1',
    }});
    // A change that reaches the app without earning its lane also gets the app's
    // own checks. Without Xcode they say NOT RUN for the build and the UI tests.
    if (selected.apple) run('make', ['check-apple'], {cwd, env: appleEnvironment(env)});
  } else if (selectLocalGate(cwd, productClassifier, rollClassifier, integrityChecker) !== gate) {
    throw new Error('local check: checkout changed during focused checks');
  }
  if (gate === 'documentation' && captureDocsState(cwd) !== docsState) {
    throw new Error('local check: document validation state changed during focused checks');
  }
  if (gate === 'apple' && captureAppleState(cwd) !== appleState) {
    throw new Error('local check: app validation state changed during focused checks');
  }
  log(`local check: PASS ${gate}`);
  return {passed: true, gate};
}

export async function main(args = process.argv.slice(2)) {
  if (args.length) throw new Error('usage: node scripts/check-local.mjs');
  return runLocalChecks();
}

function invokedAsMain() {
  try {
    return Boolean(process.argv[1]) && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url));
  } catch {
    return false;
  }
}

if (invokedAsMain()) {
  main().catch(error => {
    // GateFailure contains only a fixed reason code, never provider output.
    if (error instanceof GateFailure) console.error(error.message);
    console.error('local check: FAIL; no local pre-push approval. Resolve the failed gate; release verification remains required.');
    process.exitCode = 1;
  });
}
