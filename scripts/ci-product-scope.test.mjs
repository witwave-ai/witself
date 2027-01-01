import assert from 'node:assert/strict';
import {execFileSync, spawnSync} from 'node:child_process';
import {chmodSync, existsSync, lstatSync, mkdtempSync, mkdirSync, readFileSync, readdirSync, rmSync, symlinkSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {dirname, join} from 'node:path';
import {fileURLToPath, pathToFileURL} from 'node:url';
import test from 'node:test';
import {REASONS, appleKinds, appleNamedOutside, applePrefix, brochureFiles, classifyCommit, classifyEvent, classifyLocal, classifyPaths, classifyChanges, isAppleFastLanePath, parseChanges, parsePaths} from './ci-product-scope.mjs';
import {assertDistinctNames, captureDocsSnapshot, collectDocsInputs, docsIndex as docsIndexPath, isDocsPath, testCoupledDocs, validPath} from './docs-scope.mjs';
import {cleanupGitFixture, configureFixtureGit, fixtureGitArgs} from './test-support/git-fixture.mjs';
import {findGoDocReferences} from './test-support/go-doc-references.mjs';

const script = fileURLToPath(new URL('./ci-product-scope.mjs', import.meta.url));
const site = {application: false, website: true, website_only: true, docs: false, docs_only: false, docs_index: false, apple: false, apple_only: false};
const full = {application: true, website: true, website_only: false, docs: true, docs_only: false, docs_index: true, apple: true, apple_only: false};
const application = {application: true, website: false, website_only: false, docs: false, docs_only: false, docs_index: false, apple: false, apple_only: false};
const apple = {...application, application: false, apple: true, apple_only: true};
const mixedApple = {...application, apple: true};
const applePath = 'apps/apple/WitSelf/WitSelfApp.swift';
const mixedWebsite = {...application, website: true};
const docs = {...application, application: false, docs: true, docs_only: true};
const docsIndex = {...docs, docs_index: true};
const mixedDocs = {...application, docs: true};
const docsPath = 'docs/research/local-cell/notes.md';
function scope(actual, expected) {
  assert.deepEqual(Object.fromEntries(Object.keys(expected).map(key => [key, actual[key]])), expected);
}
function fixture(t, researchPath = docsPath) {
  const cwd = mkdtempSync(join(tmpdir(), 'witself-product-scope-'));
  t.after(() => cleanupGitFixture(cwd, t.name));
  const git = (...args) => execFileSync('git', fixtureGitArgs(args), {
    cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
    env: {...process.env, GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null',
      GIT_AUTHOR_NAME: 'Scope Test', GIT_AUTHOR_EMAIL: 'scope@example.invalid',
      GIT_COMMITTER_NAME: 'Scope Test', GIT_COMMITTER_EMAIL: 'scope@example.invalid'},
  }).trim();
  const write = (path, content = 'fixture\n') => {
    mkdirSync(dirname(join(cwd, path)), {recursive: true});
    writeFileSync(join(cwd, path), content);
  };
  const commit = message => {
    git('add', '--all');
    git('-c', 'commit.gpgsign=false', 'commit', '--quiet', '-m', message);
    return git('rev-parse', 'HEAD');
  };
  git('init', '--quiet', '--initial-branch=main');
  configureFixtureGit(git);
  write('web/product/content.mjs', 'base brochure\n');
  write('web/product/styles.css', 'base styles\n');
  write('cmd/witself/main.go', 'base application\n');
  write('docs/README.md', '# Docs\n');
  write(researchPath, '# Research\n');
  write(applePath, '// base app\n');
  write('apps/apple/ci_scripts/ci_post_clone.sh', '#!/bin/sh\n');
  const base = commit('base');
  return {cwd, git, write, commit, base};
}
const push = (before, after) => ({before, after});
const pull = (base, head) => ({pull_request: {base: {sha: base}, head: {sha: head}}});

function docsMergeFixture(t, researchPath = docsPath) {
  const f = fixture(t, researchPath);
  f.git('switch', '--quiet', '-c', 'research');
  f.write(researchPath, '# Branch research\n');
  const head = f.commit('research');
  f.git('switch', '--quiet', 'main');
  f.write('cmd/witself/main.go', 'main advances\n');
  const target = f.commit('new base');
  f.git('-c', 'commit.gpgsign=false', 'merge', '--quiet', '--no-ff', 'research', '-m', 'synthetic test merge');
  const merge = f.git('rev-parse', 'HEAD');
  return {...f, head, target, merge};
}

test('docs event refusal reasons are an exact frozen contract', () => {
  assert(Object.isFrozen(REASONS));
  assert.deepEqual(REASONS, ['merge-ref-unavailable', 'docs-checkout-mismatch', 'app-checkout-mismatch', 'comparison-unavailable']);
});

test('Git fixtures disable background maintenance for direct and indirect commands', t => {
  const f = fixture(t);
  assert.deepEqual(fixtureGitArgs(['status']), ['-c', 'gc.auto=0', '-c', 'maintenance.auto=false', 'status']);
  for (const [key, value] of [['gc.auto', '0'], ['maintenance.auto', 'false']]) {
    assert.equal(f.git('config', '--get', key), value);
    // --local checks persisted settings, independent of the command overrides.
    assert.equal(execFileSync('git', fixtureGitArgs(['config', '--local', '--get', key]), {
      cwd: f.cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
    }).trim(), value);
  }
});

test('Git fixture cleanup removes a late-created .git file on its bounded retry', t => {
  const f = fixture(t);
  let attempts = 0;
  let pauses = 0;
  cleanupGitFixture(f.cwd, t.name, {
    remove(dir, options) {
      assert.deepEqual(options, {recursive: true, force: true, maxRetries: 10, retryDelay: 100});
      attempts++;
      if (attempts === 1) {
        rmSync(join(dir, '.git'), options);
        throw Object.assign(new Error('fixture removal interrupted'), {code: 'ENOTEMPTY'});
      }
      assert.equal(readFileSync(join(dir, '.git', 'late-file'), 'utf8'), 'late fixture write');
      rmSync(dir, options);
    },
    pause(milliseconds) {
      assert.equal(milliseconds, 100);
      pauses++;
      mkdirSync(join(f.cwd, '.git'));
      writeFileSync(join(f.cwd, '.git', 'late-file'), 'late fixture write');
    },
  });
  assert.equal(attempts, 2);
  assert.equal(pauses, 1);
  assert.equal(existsSync(f.cwd), false);
});

test('Git fixture cleanup retries a residual directory and reports a persistent leak by test name', t => {
  const f = fixture(t);
  for (const throws of [false, true]) {
    let attempts = 0;
    let pauses = 0;
    assert.throws(() => cleanupGitFixture(f.cwd, t.name, {
      remove() {
        attempts++;
        if (throws) throw new Error(`private filesystem details: ${f.cwd}`);
      },
      pause(milliseconds) { assert.equal(milliseconds, 100); pauses++; },
    }), {message: `Temporary Git fixture cleanup failed for test: ${t.name}`});
    assert.equal(attempts, 2);
    assert.equal(pauses, 1);
  }
});

test('only the explicit brochure allowlist bypasses application checks', () => {
  assert.deepEqual([...brochureFiles], [
    'web/product/README.md', 'web/product/DISCOVERY.md', 'web/product/content.mjs',
    'web/product/build.mjs', 'web/product/styles.css', 'web/product/app.js',
    'web/product/favicon.svg', 'web/product/assets/screenshots/agent-console.png',
    'web/product/assets/screenshots/agent-tui.png', 'web/product/assets/screenshots/manifest.json',
  ]);
  for (const path of brochureFiles) scope(classifyPaths([path]), site);
  scope(classifyPaths([...brochureFiles]), site);
  scope(classifyPaths(['cmd/witself/main.go']), application);
  scope(classifyPaths(['web/product/content.mjs', 'cmd/witself/main.go']), mixedWebsite);
  for (const path of [
    'web/plans/plans.json', 'web/product/wrangler.toml',
    'web/product/check.mjs', 'web/product/check.test.mjs',
    'web/product/screenshots/capture.mjs', 'web/product/screenshots/demo/main.go',
    'web/product/assets/screenshots/unknown.png', 'web/product/new-file.md',
    '.github/workflows/ci.yml', '.github/workflows/product-site.yml',
    'infra/cloudflare/control-plane/package-lock.json', 'infra/cloudflare/wrangler-version.env',
    'scripts/ci-product-scope.mjs', 'scripts/ci-product-gate.test.mjs', 'CLAUDE.md', 'Makefile',
  ]) scope(classifyPaths([path]), mixedWebsite);
  for (const path of ['go.mod', 'go.sum', 'README.md', 'scripts/dashboard-acceptance/package.json']) {
    scope(classifyPaths([path]), application);
  }
});

test('missing or malformed paths fail closed', () => {
  for (const paths of [undefined, null, {}, 'web/product/content.mjs', [], [''], [null], [1],
    ['/web/product/content.mjs'], ['./web/product/content.mjs'], ['web//product/content.mjs'],
    ['web/product/../product/content.mjs'], ['web/product/content.mjs\0'], ['web/product/\ufffd']]) {
    scope(classifyPaths(paths), full);
  }
});

test('NUL path parsing preserves whitespace and rejects truncation or invalid UTF-8', () => {
  assert.deepEqual(parsePaths(Buffer.from('web/product/content.mjs\0odd file\nname.go\0')), [
    'web/product/content.mjs', 'odd file\nname.go',
  ]);
  assert.deepEqual(parsePaths(Buffer.alloc(0)), []);
  assert.deepEqual(parsePaths(Buffer.from('\ufeffdocs/research/local-cell/notes.md\0')), ['\ufeffdocs/research/local-cell/notes.md']);
  scope(classifyPaths(parsePaths(Buffer.from('web/product/content.mjs\0odd file\nname.go\0'))), mixedWebsite);
  assert.throws(() => parsePaths(Buffer.from('web/product/content.mjs')));
  assert.throws(() => parsePaths(Buffer.from([0xff, 0])));
  assert.throws(() => parsePaths(Buffer.from('web/product/content.mjs\0\0')));
});

test('PR comparison uses its merge base when main has moved', t => {
  const f = fixture(t);
  f.git('switch', '--quiet', '-c', 'brochure');
  f.write('web/product/content.mjs', 'new brochure\n');
  const head = f.commit('brochure');
  f.git('switch', '--quiet', 'main');
  f.write('cmd/witself/main.go', 'unrelated application change on main\n');
  const movedBase = f.commit('main advances');
  scope(classifyEvent('pull_request', pull(movedBase, head), f.cwd), site);
});

test('push comparison covers every commit in the range', t => {
  const f = fixture(t);
  f.write('cmd/witself/main.go', 'application changed first\n');
  f.commit('application');
  f.write('web/product/content.mjs', 'brochure changed last\n');
  const head = f.commit('brochure');
  scope(classifyEvent('push', push(f.base, head), f.cwd), mixedWebsite);
});

test('complete git comparison sees more than 300 paths and newline filenames', t => {
  const f = fixture(t);
  for (let index = 0; index < 350; index++) f.write(`web/product/generated/file-${index}.md`);
  f.write('zz-application\nwith-space .go');
  f.write('web/product/content.mjs', 'brochure\n');
  const head = f.commit('many files');
  scope(classifyEvent('push', push(f.base, head), f.cwd), mixedWebsite);
});

test('renaming into or out of the allowlist includes both source and destination', t => {
  for (const intoBrochure of [true, false]) {
    const f = fixture(t);
    if (intoBrochure) {
      f.git('rm', 'web/product/content.mjs');
      f.git('mv', 'cmd/witself/main.go', 'web/product/content.mjs');
    } else {
      f.git('mv', 'web/product/content.mjs', 'cmd/witself/copied.go');
    }
    const head = f.commit('rename across boundary');
    scope(classifyEvent('push', push(f.base, head), f.cwd), mixedWebsite);
    scope(classifyEvent('pull_request', pull(f.base, head), f.cwd), mixedWebsite);
  }
});

test('missing, invalid, unavailable, zero, and nonancestor event SHAs fail closed', t => {
  const f = fixture(t);
  f.write('web/product/content.mjs', 'first branch\n');
  const first = f.commit('first');
  f.git('switch', '--quiet', '-c', 'other', f.base);
  f.write('web/product/styles.css', 'other branch\n');
  const other = f.commit('other');
  scope(classifyEvent('push', push(first, other), f.cwd), full);
  for (const invalid of [undefined, null, '', 'main', '--help', '0'.repeat(40), 'f'.repeat(40), 42, 'a'.repeat(39)]) {
    scope(classifyEvent('push', push(invalid, other), f.cwd), full);
    scope(classifyEvent('push', push(f.base, invalid), f.cwd), full);
    scope(classifyEvent('pull_request', pull(invalid, other), f.cwd), full);
    scope(classifyEvent('pull_request', pull(f.base, invalid), f.cwd), full);
  }
  for (const event of [undefined, null, {}, {pull_request: {}}, {before: f.base}]) {
    scope(classifyEvent('push', event, f.cwd), full);
    scope(classifyEvent('pull_request', event, f.cwd), full);
  }
  for (const eventName of [undefined, 'workflow_dispatch', 'schedule', 'pull_request_target']) {
    scope(classifyEvent(eventName, push(f.base, other), f.cwd), full);
  }
  scope(classifyEvent('push', push(f.base, f.base), f.cwd), full);
});

test('local scope includes committed, staged, unstaged, and untracked changes', t => {
  for (const source of ['committed', 'staged', 'unstaged', 'untracked']) {
    const f = fixture(t);
    f.write('web/product/content.mjs', 'brochure commit\n');
    f.commit('brochure');
    scope(classifyLocal(f.base, f.cwd), site);
    const path = source === 'untracked' ? 'cmd/witself/new.go' : 'cmd/witself/main.go';
    f.write(path, 'application change\n');
    if (source === 'committed') f.commit('application');
    if (source === 'staged') f.git('add', path);
    scope(classifyLocal(f.base, f.cwd), mixedWebsite);
  }
});

test('uncommitted reversals cannot hide committed or staged application changes from a local push check', t => {
  for (const source of ['committed', 'staged']) {
    const f = fixture(t);
    f.write('web/product/content.mjs', 'brochure change\n');
    f.commit('brochure commit');
    f.write('cmd/witself/main.go', 'application change being pushed\n');
    if (source === 'committed') f.commit('mixed commit');
    else f.git('add', 'cmd/witself/main.go');
    f.write('cmd/witself/main.go', 'base application\n');
    scope(classifyLocal(f.base, f.cwd), mixedWebsite);
  }
});

test('local scope uses merge base and rejects unknown comparisons', t => {
  const f = fixture(t);
  f.git('switch', '--quiet', '-c', 'brochure');
  f.write('web/product/content.mjs', 'new brochure\n');
  f.commit('brochure');
  f.git('switch', '--quiet', 'main');
  f.write('cmd/witself/main.go', 'new application on main\n');
  f.commit('main advances');
  f.git('switch', '--quiet', 'brochure');
  scope(classifyLocal('main', f.cwd), site);
  for (const ref of [undefined, '', '--help', 'nonexistent']) scope(classifyLocal(ref, f.cwd), full);
});

test('CLI writes explicit outputs and fails closed for missing or malformed event files', t => {
  const f = fixture(t);
  f.write('web/product/content.mjs', 'updated\n');
  const head = f.commit('brochure');
  const eventPath = join(f.cwd, '.git', 'event.json');
  const outputPath = join(f.cwd, '.git', 'outputs');
  const run = () => {
    writeFileSync(outputPath, '');
    const stdout = execFileSync(process.execPath, [script], {cwd: f.cwd, encoding: 'utf8', env: {
      ...process.env, GITHUB_EVENT_NAME: 'push', GITHUB_EVENT_PATH: eventPath, GITHUB_OUTPUT: outputPath,
    }});
    const result = JSON.parse(stdout);
    assert.equal(readFileSync(outputPath, 'utf8'),
      `application=${result.application}\nwebsite=${result.website}\nwebsite_only=${result.website_only}\ndocs=${result.docs}\ndocs_only=${result.docs_only}\ndocs_index=${result.docs_index}\n` +
      `apple=${result.apple}\napple_only=${result.apple_only}\n`);
    return result;
  };
  scope(run(), {...full, reason: 'event-unavailable'});
  writeFileSync(eventPath, '{ invalid JSON');
  scope(run(), {...full, reason: 'event-unavailable'});
  writeFileSync(eventPath, JSON.stringify(push(f.base, head)));
  scope(run(), {...site, reason: 'brochure-only'});
  assert.throws(() => execFileSync(process.execPath, [script, '--unknown'], {
    cwd: f.cwd, stdio: ['ignore', 'pipe', 'pipe'],
  }));
});

test('CLI reads the trimmed declared merge for PRs and never reads it for push', t => {
  const f = docsMergeFixture(t);
  const eventPath = join(f.cwd, '.git', 'event.json');
  const outputPath = join(f.cwd, '.git', 'outputs');
  const run = (eventName, event, declaredMerge, guardPush = false) => {
    writeFileSync(eventPath, JSON.stringify(event));
    writeFileSync(outputPath, '');
    // Observe main's env boundary as well as its result: forwarding this value
    // to push is otherwise invisible because classifyEvent also ignores it.
    const guardedMain = `
      import {main} from ${JSON.stringify(pathToFileURL(script).href)};
      const guardedEnv = new Proxy(process.env, {
        get(target, key) {
          if (key === 'WITSELF_CI_PR_MERGE_SHA') throw new Error('push read the PR merge environment');
          return target[key];
        },
      });
      main([], guardedEnv);
    `;
    const args = guardPush ? ['--input-type=module', '--eval', guardedMain] : [script];
    const stdout = execFileSync(process.execPath, args, {
      cwd: f.cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
      env: {PATH: process.env.PATH, SystemRoot: process.env.SystemRoot,
        GIT_CONFIG_NOSYSTEM: '1', GIT_CONFIG_GLOBAL: '/dev/null',
        GITHUB_EVENT_NAME: eventName, GITHUB_EVENT_PATH: eventPath, GITHUB_OUTPUT: outputPath,
        WITSELF_CI_PR_MERGE_SHA: declaredMerge},
    });
    const result = JSON.parse(stdout);
    assert.equal(readFileSync(outputPath, 'utf8'),
      `application=${result.application}\nwebsite=${result.website}\nwebsite_only=${result.website_only}\ndocs=${result.docs}\ndocs_only=${result.docs_only}\ndocs_index=${result.docs_index}\n` +
      `apple=${result.apple}\napple_only=${result.apple_only}\n`);
    return result;
  };
  const event = pull(f.target, f.head);
  event.pull_request.merge_commit_sha = null;
  assert.deepEqual(run('pull_request', event, ` \t${f.merge}\n`), {...docs, reason: 'research-docs-only'}, 'PR trims and uses the environment merge');
  assert.deepEqual(run('pull_request', event, ''), {...full, reason: 'merge-ref-unavailable'}, 'PR without a declaration refuses truthfully');
  assert.deepEqual(run('push', push(f.base, f.head), f.merge), {...full, reason: 'docs-checkout-mismatch'}, 'push cannot use the PR merge checkout');
  f.git('switch', '--quiet', '--detach', f.head);
  assert.deepEqual(run('push', push(f.base, f.head), f.merge), {...docs, reason: 'research-docs-only'}, 'push keeps the head binding');
  assert.deepEqual(run('push', push(f.base, f.head), f.merge, true), {...docs, reason: 'research-docs-only'}, 'push must not read WITSELF_CI_PR_MERGE_SHA');
});

test('docs allowlist is direct-child Markdown and the exact docs index', () => {
  for (const path of [docsPath, 'docs/research/local-cell/README.md', 'docs/README.md']) {
    assert.equal(isDocsPath(path), true);
    // Bare paths cannot establish the regular-file/status contract.
    scope(classifyPaths([path]), {...mixedDocs, docs_index: path === 'docs/README.md'});
  }
  for (const path of ['docs/other.md', 'README.md', 'docs/research/notes.md',
    'docs/research/local-cell/nested/notes.md', 'docs/research/local-cell/.hidden.md',
    'docs/research/local-cell/notes.MD', 'docs/research/local-cell/notes.json',
    'docs/research/local-cell/../notes.md', 'docs/research/local-cell//notes.md',
    'docs/research/local-cell\\notes.md', '/docs/README.md', './docs/README.md',
    'scripts/check-docs.mjs', 'scripts/run-docs-check.mjs', 'scripts/docs-scope.mjs']) {
    assert.equal(isDocsPath(path), false, path);
    assert.equal(classifyPaths([path]).docs_only, false, path);
  }
});

const repositoryRoot = fileURLToPath(new URL('../', import.meta.url));
const coupledPaths = [
  'docs/research/local-cell/component-set-trust.md',
  'docs/research/local-cell/standalone-policy.md',
  'docs/research/local-cell/sync-contract.md',
];
const coupledScope = {...mixedDocs, reason: 'application-or-shared-change'};

function modifiedDoc(path) {
  return {path, oldMode: '100644', newMode: '100644', oldOID: 'a'.repeat(40), newOID: 'b'.repeat(40), status: 'M'};
}

test('coupled_alone', () => {
  const actual = coupledPaths.map(path => ({path, scope: classifyChanges([modifiedDoc(path)])}));
  const expected = coupledPaths.map(path => ({path, scope: coupledScope}));
  assert.deepEqual(actual, expected, 'coupled_alone: each coupled document must select application and docs');
});

test('coupled_with_plain', t => {
  const f = fixture(t);
  const [coupledPath] = coupledPaths;
  f.write(coupledPath, '# Coupled research\n');
  const base = f.commit('add coupled research');
  f.write(coupledPath, '# Updated coupled research\n');
  f.write(docsPath, '# Updated ordinary research\n');
  assert.deepEqual(classifyLocal(base, f.cwd), coupledScope,
    'coupled_with_plain: mixed research edits must select application and docs');
});

test('coupled_evidence', t => {
  const comparisons = path => {
    const f = docsMergeFixture(t, path);
    const tree = f.git('rev-parse', `${f.merge}^{tree}`);
    const reversed = f.git('commit-tree', tree, '-p', f.head, '-p', f.target, '-m', 'reversed parents');
    const pr = merge => ({pull_request: {...pull(f.target, f.head).pull_request, merge_commit_sha: merge}});
    const cases = [
      ['wrong push checkout', 'push', push(f.base, f.head), f.merge, undefined, 'docs-checkout-mismatch'],
      ['PR without declaration', 'pull_request', pr(), f.merge, undefined, 'merge-ref-unavailable'],
      ['PR with wrong parents', 'pull_request', pr(), reversed, reversed, 'docs-checkout-mismatch'],
      ['PR with missing payload object', 'pull_request', pr('f'.repeat(40)), f.merge, f.merge, 'comparison-unavailable'],
      ['PR with matching declaration', 'pull_request', pr(), f.merge, f.merge],
      ['PR with matching payload', 'pull_request', pr(f.merge), f.merge],
    ];
    return cases.map(([name, kind, event, checkout, declared, reason]) => {
      f.git('switch', '--quiet', '--detach', checkout);
      return {name, reason, result: classifyEvent(kind, event, f.cwd, declared)};
    });
  };
  const plain = comparisons(docsPath);
  for (const path of coupledPaths) {
    for (const [index, {name, reason, result}] of comparisons(path).entries()) {
      const ordinary = reason ? {...full, reason} : {...docs, reason: 'research-docs-only'};
      assert.deepEqual(plain[index].result, ordinary, `coupled_evidence: ordinary document, ${name}`);
      assert.deepEqual(result, reason ? plain[index].result : coupledScope,
        `coupled_evidence: coupled documents must retain checkout evidence requirements (${name})`);
    }
  }
});

test('plain_alone', () => {
  assert.deepEqual(classifyChanges([modifiedDoc(docsPath)]), {...docs, reason: 'research-docs-only'},
    'plain_alone: an ordinary research edit must select documentation only');
});

test('still_validated', () => {
  const inputs = collectDocsInputs(repositoryRoot).map(input => input.path);
  assert.deepEqual(coupledPaths.filter(path => isDocsPath(path) && inputs.includes(path)), coupledPaths,
    'still_validated: every coupled document must remain an eligible input to docs validation');
});

test('entries_exist', () => {
  const files = testCoupledDocs.filter(path => isDocsPath(path) &&
    lstatSync(join(repositoryRoot, path), {throwIfNoEntry: false})?.isFile());
  assert.deepEqual({frozen: Object.isFrozen(testCoupledDocs), files},
    {frozen: true, files: [...new Set(testCoupledDocs)].sort()},
    'entries_exist: the frozen list must be sorted, unique, and name eligible files');
});

function assertTrackedGoDocs(cwd) {
  const files = parsePaths(execFileSync('git', fixtureGitArgs(['ls-files', '-z', '--', '*.go']), {cwd}));
  const documents = collectDocsInputs(cwd).map(input => input.path).filter(path => path !== docsIndexPath);
  const references = files.flatMap(file => findGoDocReferences(readFileSync(join(cwd, file), 'utf8'), documents)
    .map(reference => ({...reference, file})));
  const missing = references.filter(({path}) => !testCoupledDocs.includes(path))
    .map(({file, line, path}) => `${file}:${line}: ${path}`);
  assert.deepEqual(missing, [], 'go_sources_named: research documents named in Go sources must be listed');
  assert.ok(references.some(({path}) => testCoupledDocs.includes(path)),
    'go_sources_named: tracked Go sources must name at least one listed research document');
}

test('go_sources_named', () => {
  assertTrackedGoDocs(repositoryRoot);
});

test('go_sources_helper', async t => {
  for (const [file, path] of [
    ['internal/example/helper.go', docsPath],
    ['internal/syncharness/helper_test.go', docsPath],
    ['cmd/review/check.go', 'docs/research/local-cell/unlisted.md'],
    ['internal/example/check.go', 'docs/research/local-cell/A_b+c@2.md'],
    ['review.go', 'docs/research/local-cell/unlisted.md'],
    ['internal/testdata/check.go', 'docs/research/local-cell/unlisted.md'],
  ]) {
    await t.test(file, t => {
      const f = fixture(t, path);
      f.write(file, 'package example\n// README.md is the docs index.\n');
      f.commit('track a Go source without a research document name');
      assert.throws(() => assertTrackedGoDocs(f.cwd), {
        code: 'ERR_ASSERTION',
        message: 'go_sources_named: tracked Go sources must name at least one listed research document',
      }, 'go_sources_helper: the docs index alone must fail the research reference positive control');

      f.write(file, `package example\n// ${path.split('/').at(-1)}\n`);
      assert.throws(() => assertTrackedGoDocs(f.cwd),
        {code: 'ERR_ASSERTION', actual: [`${file}:2: ${path}`]},
        'go_sources_helper: a tracked Go source must report its unlisted research reference');
    });
  }
  await t.test('the main index next to a listed research document, then a missing tracked Go source', t => {
    const listed = testCoupledDocs[0];
    const f = fixture(t, listed);
    f.write('cmd/review/check.go', `package example\n// docs/README.md and ${listed}\n`);
    f.commit('track references to the main index and a listed document');
    assert.doesNotThrow(() => assertTrackedGoDocs(f.cwd),
      'go_sources_helper: the main index is outside the research reference check');
    const missing = join(f.cwd, 'cmd/witself/main.go');
    rmSync(missing);
    assert.throws(() => assertTrackedGoDocs(f.cwd), {code: 'ENOENT', path: missing},
      'go_sources_helper: a missing tracked Go source must fail with its path');
  });
  await t.test('a tracked backup and an untracked Go source are outside the row', t => {
    const listed = testCoupledDocs[0];
    const f = fixture(t, listed);
    f.write('docs/research/local-cell/unlisted.md', '# Research\n');
    f.write('cmd/review/check.go', `package example\n// ${listed}\n`);
    f.write('cmd/review/check.go.bak', 'package example\n// unlisted.md\n');
    f.commit('track a listed reference, an unlisted document and a backup that names it');
    assert.doesNotThrow(() => assertTrackedGoDocs(f.cwd),
      'go_sources_helper: a tracked backup of a Go source is outside the research reference check');
    f.write('cmd/review/loose.go', 'package example\n// unlisted.md\n');
    assert.doesNotThrow(() => assertTrackedGoDocs(f.cwd),
      'go_sources_helper: an untracked Go source is outside the research reference check');
  });
});

test('go_name_probes', async t => {
  const policy = 'docs/research/local-cell/standalone-policy.md';
  const sync = 'docs/research/local-cell/sync-contract.md';
  const readme = 'docs/research/local-cell/README.md';
  const apiReadme = 'docs/research/local-cell/API-README.md';
  const multiline = 'docs/research/local-cell/two\nlines.md';
  const overlapping = 'docs/research/local-cell/x.md\nx.md';
  const leadingLF = 'docs/research/local-cell/\nfirst.md';
  const leadingSpace = 'docs/research/local-cell/ note.md';
  const decomposed = 'docs/research/local-cell/cafe\u0301.md';
  const documents = [policy, sync, readme, apiReadme, multiline, overlapping, leadingLF, leadingSpace, decomposed];
  const policyOnFirstLine = {path: policy, line: 1};
  const probes = [
    ['interpreted string', 'var _ = "standalone-policy.md"', [policyOnFirstLine]],
    ['raw string', 'var _ = `standalone-policy.md`', [policyOnFirstLine]],
    ['line comment', '// standalone-policy.md', [policyOnFirstLine]],
    ['block comment reports the line with the name', '/*\nGuide:\nstandalone-policy.md\n*/',
      [{path: policy, line: 3}]],
    ['doubled directory separator', 'var _ = "docs//research/local-cell/standalone-policy.md"', [policyOnFirstLine]],
    ['dot directory prefix', 'var _ = "./docs/standalone-policy.md"', [policyOnFirstLine]],
    ['parent directory prefixes', 'var _ = "../../docs/standalone-policy.md"', [policyOnFirstLine]],
    ['backslash path', 'var _ = `docs\\research\\local-cell\\standalone-policy.md`', [policyOnFirstLine]],
    ['longer name with a prefix', 'var _ = "xstandalone-policy.md"', [policyOnFirstLine]],
    ['longer name with a suffix', 'var _ = "standalone-policy.md.bak"', [policyOnFirstLine]],
    ['repeated name counts once on a line', '// standalone-policy.md standalone-policy.md', [policyOnFirstLine]],
    ['repeated name counts on each line', '// standalone-policy.md\n// standalone-policy.md\n// standalone-policy.md',
      [policyOnFirstLine, {path: policy, line: 2}, {path: policy, line: 3}]],
    ['two document names on one line', '// standalone-policy.md sync-contract.md',
      [policyOnFirstLine, {path: sync, line: 1}]],
    ['CRLF preserves the LF line numbers', '// standalone-policy.md\r\n\r\n// standalone-policy.md\r\n',
      [policyOnFirstLine, {path: policy, line: 3}]],
    ['no matching name', '// different-guide.md', []],
    ['the directory README with its directory', 'var _ = "docs/research/local-cell/README.md"', [{path: readme, line: 1}]],
    ['shortest directory README spelling', '// local-cell/README.md', [{path: readme, line: 1}]],
    ['a bare name ending in README.md', '// API-README.md', [{path: apiReadme, line: 1}]],
    ['literal dot in the name', '// sync-contractXmd', []],
    ['an initial blank line', '\n// sync-contract.md', [{path: sync, line: 2}]],
    ['a lone carriage return', '// one\r// sync-contract.md', [{path: sync, line: 1}]],
    ['two initial blank lines', '\n\n// sync-contract.md', [{path: sync, line: 3}]],
    ['Unicode line separators start no line', '// \u2028 \u2029 sync-contract.md', [{path: sync, line: 1}]],
    ['a name beginning with LF is reported where the LF is', 'x\nfirst.md', [{path: leadingLF, line: 1}]],
    ['a leading space is part of the name', '//note.md', []],
    ['a decomposed name matches decomposed text', '// cafe\u0301.md', [{path: decomposed, line: 1}]],
    ['a name containing LF starts on line two', 'package example\nvar _ = `two\nlines.md`\n',
      [{path: multiline, line: 2}]],
    ['a name starts at the first character', 'sync-contract.md', [{path: sync, line: 1}]],
    ['overlapping occurrences start on different lines', 'x.md\nx.md\nx.md',
      [{path: overlapping, line: 1}, {path: overlapping, line: 2}]],
    ['a README of another directory', '// README.md, docs/README.md and cell/README.md', []],
    ['stated floor: the directory README by parts', 'var _ = filepath.Join("local-cell", "README.md")', []],
    ['case-sensitive name', '// Standalone-policy.md', []],
    ['stated floor: name split across literals', 'var _ = "standalone-" + "policy.md"', []],
    ['stated floor: name written with an escape', 'var _ = "standalone-\\x70olicy.md"', []],
  ];
  for (const [name, source, expected] of probes) {
    await t.test(name, () => {
      assert.deepEqual(findGoDocReferences(source, documents), expected, `go_name_probes: ${name}`);
    });
  }
  await t.test('empty search name includes the trailing empty line', () => {
    assert.deepEqual(findGoDocReferences('text\n', ['']), [{path: '', line: 1}, {path: '', line: 2}],
      'go_name_probes: the last offset also starts a line for an empty name');
  });
  await t.test('the search advances after each occurrence', () => {
    const source = new String('sync-contract.md sync-contract.md');
    const offsets = new Set();
    source.indexOf = (name, start) => {
      assert(!offsets.has(start), 'go_name_probes: the next search must advance past the occurrence');
      offsets.add(start);
      return String.prototype.indexOf.call(source, name, start);
    };
    assert.deepEqual(findGoDocReferences(source, [sync]), [{path: sync, line: 1}]);
  });
});

test('raw NUL parser requires complete canonical records and both modes', () => {
  const oid = 'a'.repeat(40);
  const raw = `:100644 100644 ${oid} ${oid} M\0${docsPath}\0`;
  const record = {path: docsPath, oldMode: '100644', newMode: '100644', oldOID: oid, newOID: oid, status: 'M'};
  assert.deepEqual(parseChanges(Buffer.from(raw)), [record]);
  scope(classifyChanges([record]), docs);
  assert.deepEqual(parseChanges(Buffer.alloc(0)), []);
  scope(classifyChanges([]), full);
  for (const malformed of [raw.slice(0, -1), raw + '\0', raw.replace(' M\0', ' R100\0'),
    raw.replace(' M\0', ' X\0'), raw.replace(':100644', ':100600'), raw.replace(oid, 'a'.repeat(7)),
    raw.replace(docsPath, '../notes.md'), raw.replace(' M\0', ' A\0'),
    raw.replace(docsPath, ''), `:100644 100644 ${oid} ${oid} M\0`]) {
    assert.throws(() => parseChanges(Buffer.from(malformed)), malformed);
  }
  assert.throws(() => parseChanges(Buffer.from([0xff, 0])));
  for (const invalid of [undefined, null, {}, ['docs/README.md'], [{...record, path: '../notes.md'}],
    [{...record, newMode: '100600'}], [{...record, status: 'R100'}]]) {
    scope(classifyChanges(invalid), full);
  }
});

test('docs add and modify qualify for PR, push, and every local comparison layer', t => {
  for (const path of [docsPath, 'docs/research/local-cell/new.md', 'docs/README.md']) {
    const expected = path === 'docs/README.md' ? docsIndex : docs;
    const f = fixture(t);
    f.write(path, '# Updated\n');
    scope(classifyLocal(f.base, f.cwd), expected);
    f.git('add', path);
    scope(classifyLocal(f.base, f.cwd), expected);
    const head = f.commit('docs');
    scope(classifyLocal(f.base, f.cwd), expected);
    scope(classifyEvent('push', push(f.base, head), f.cwd), expected);
    scope(classifyEvent('pull_request', pull(f.base, head), f.cwd), expected);
  }
});

test('docs plus brochure or runtime changes always require application checks', t => {
  for (const path of ['web/product/content.mjs', 'cmd/witself/main.go', 'docs/other.md',
    'docs/research/local-cell/nested/new.md', 'docs/research/local-cell/.hidden.md', 'scripts/run-docs-check.mjs']) {
    const f = fixture(t);
    f.write(docsPath, '# Updated\n');
    f.write(path, 'other change\n');
    const expected = {...mixedDocs, website: path.startsWith('web/product/')};
    scope(classifyLocal(f.base, f.cwd), expected);
    const head = f.commit('mixed');
    scope(classifyEvent('push', push(f.base, head), f.cwd), expected);
  }
});

test('docs PR and local comparisons use the merge base when main advances', t => {
  const f = fixture(t);
  f.git('switch', '--quiet', '-c', 'research');
  f.write(docsPath, '# Branch research\n');
  const head = f.commit('research');
  f.git('switch', '--quiet', 'main');
  f.write('cmd/witself/main.go', 'unrelated main update\n');
  f.write('docs/README.md', '# Main index update\n');
  const movedBase = f.commit('main moves');
  f.git('switch', '--quiet', 'research');
  scope(classifyEvent('pull_request', pull(movedBase, head), f.cwd), docs);
  scope(classifyLocal('main', f.cwd), docs);
});

test('docs event grants bind to head checkout or the exact declared PR test merge', async t => {
  const f = docsMergeFixture(t);
  const {head, target, merge} = f;
  const tree = f.git('rev-parse', `${merge}^{tree}`);
  const reversed = f.git('commit-tree', tree, '-p', head, '-p', target, '-m', 'reversed parents');
  const differentBase = f.git('commit-tree', tree, '-p', f.base, '-p', head, '-m', 'different base');
  const differentHead = f.git('commit-tree', tree, '-p', target, '-p', f.base, '-m', 'different head');
  f.write('cmd/witself/main.go', 'later runtime commit\n');
  const later = f.commit('later');
  const cases = [
    {name: 'head checkout needs no declared merge', checkout: head, payload: null, expected: docs, reason: 'research-docs-only'},
    {name: 'payload null without declared merge', payload: null, reason: 'merge-ref-unavailable'},
    {name: 'payload absent without declared merge', reason: 'merge-ref-unavailable'},
    {name: 'payload malformed without declared merge', payload: 'invalid', reason: 'merge-ref-unavailable'},
    {name: 'payload null with exact declared merge', payload: null, declared: merge, expected: docs, reason: 'research-docs-only'},
    {name: 'payload absent with exact declared merge', declared: merge, expected: docs, reason: 'research-docs-only'},
    {name: 'payload malformed with exact declared merge', payload: 'a'.repeat(39), declared: merge, expected: docs, reason: 'research-docs-only'},
    {name: 'declared base commit is not the merge', payload: null, declared: target, reason: 'docs-checkout-mismatch'},
    {name: 'declared 39-character value is unavailable', payload: null, declared: 'a'.repeat(39), reason: 'merge-ref-unavailable'},
    {name: 'declared nonexistent commit is unavailable', payload: null, declared: 'f'.repeat(40), reason: 'merge-ref-unavailable'},
    {name: 'declared reversed parents refuse at the parent check', payload: null, declared: reversed, checkout: reversed, reason: 'docs-checkout-mismatch'},
    {name: 'declared different base refuses at the parent check', payload: null, declared: differentBase, checkout: differentBase, reason: 'docs-checkout-mismatch'},
    {name: 'declared different head refuses at the parent check', payload: null, declared: differentHead, checkout: differentHead, reason: 'docs-checkout-mismatch'},
    {name: 'payload different head refuses at the parent check', payload: differentHead, checkout: differentHead, reason: 'docs-checkout-mismatch'},
    {name: 'payload governs matching checkout despite different declared merge', payload: merge, declared: target, expected: docs, reason: 'research-docs-only'},
    {name: 'payload governs mismatch even when declared merge matches checkout', payload: target, declared: merge, reason: 'docs-checkout-mismatch'},
    {name: 'well-formed unavailable payload cannot be replaced by declared merge', payload: 'f'.repeat(40), declared: merge, reason: 'comparison-unavailable'},
    {name: 'payload merge must have the event base', payload: merge, base: f.base, reason: 'docs-checkout-mismatch'},
    {name: 'declared merge cannot authorize a later checkout', payload: null, declared: merge, checkout: later, reason: 'docs-checkout-mismatch'},
    {name: 'payload merge cannot authorize a later checkout', payload: merge, checkout: later, reason: 'docs-checkout-mismatch'},
    {name: 'invalid comparison precedes merge availability', payload: null, base: 'invalid', reason: 'comparison-unavailable'},
  ];
  for (const row of cases) await t.test(row.name, () => {
    f.git('switch', '--quiet', '--detach', row.checkout ?? merge);
    const event = pull(row.base ?? target, head);
    if (row.payload !== undefined) event.pull_request.merge_commit_sha = row.payload;
    const result = classifyEvent('pull_request', event, f.cwd, row.declared);
    assert.deepEqual(result, {...(row.expected ?? full), reason: row.reason}, row.name);
    if (!result.docs_only) assert(REASONS.includes(result.reason), 'refusal is in the frozen contract');
  });
});

test('non-docs PRs retain their reasons when the payload merge is null', t => {
  const f = fixture(t);
  for (const row of [
    {name: 'application', path: 'cmd/witself/main.go', expected: application, reason: 'application-or-shared-change'},
    {name: 'brochure', path: 'web/product/content.mjs', expected: site, reason: 'brochure-only'},
    {name: 'empty comparison', expected: full, reason: 'empty-comparison'},
  ]) {
    f.git('switch', '--quiet', '--detach', f.base);
    if (row.path) f.write(row.path, 'updated\n');
    const head = row.path ? f.commit(row.name) : f.base;
    const event = pull(f.base, head);
    event.pull_request.merge_commit_sha = null;
    for (const declared of [undefined, 'a'.repeat(39), f.base]) {
      assert.deepEqual(classifyEvent('pull_request', event, f.cwd, declared), {...row.expected, reason: row.reason}, row.name);
    }
  }
});

test('push events ignore declared merges for matching and mismatched checkouts', t => {
  const f = docsMergeFixture(t);
  for (const checkout of [f.head, f.merge]) {
    f.git('switch', '--quiet', '--detach', checkout);
    for (const declared of [undefined, f.merge, f.head, 'a'.repeat(39), 'f'.repeat(40)]) {
      assert.deepEqual(classifyEvent('push', push(f.base, f.head), f.cwd, declared),
        checkout === f.head ? {...docs, reason: 'research-docs-only'} : {...full, reason: 'docs-checkout-mismatch'});
    }
  }
});

test('docs comparison includes more than 300 paths and a final runtime change', t => {
  const f = fixture(t);
  for (let index = 0; index < 350; index++) f.write(`docs/research/local-cell/note-${index}.md`);
  const docsHead = f.commit('many docs');
  scope(classifyEvent('push', push(f.base, docsHead), f.cwd), docs);
  scope(classifyLocal(f.base, f.cwd), docs);
  f.write('zz-runtime.go');
  scope(classifyLocal(f.base, f.cwd), mixedDocs);
  const mixedHead = f.commit('runtime after docs');
  scope(classifyEvent('push', push(f.base, mixedHead), f.cwd), mixedDocs);
});

test('docs local union preserves staged and committed runtime and index reversals', t => {
  for (const source of ['committed', 'staged']) {
    for (const path of ['cmd/witself/main.go', 'docs/README.md']) {
      const f = fixture(t);
      f.write(docsPath, '# Updated\n');
      f.commit('docs');
      f.write(path, 'change that may be pushed independently\n');
      if (source === 'committed') f.commit('independent change');
      else f.git('add', path);
      f.write(path, path === 'docs/README.md' ? '# Docs\n' : 'base application\n');
      scope(classifyLocal(f.base, f.cwd), path === 'docs/README.md' ? docsIndex : mixedDocs);
    }
  }
});

test('repository configuration cannot hide a mixed submodule change', t => {
  const f = fixture(t);
  f.git('update-index', '--add', '--cacheinfo', `160000,${f.base},vendor/module`);
  f.git('-c', 'commit.gpgsign=false', 'commit', '--quiet', '-m', 'gitlink baseline');
  const before = f.git('rev-parse', 'HEAD');
  f.write(docsPath, '# Updated\n');
  f.git('add', docsPath);
  f.git('update-index', '--cacheinfo', `160000,${before},vendor/module`);
  f.git('-c', 'commit.gpgsign=false', 'commit', '--quiet', '-m', 'mixed gitlink');
  const head = f.git('rev-parse', 'HEAD');
  f.git('config', 'diff.ignoreSubmodules', 'all');
  scope(classifyEvent('push', push(before, head), f.cwd), mixedDocs);
  scope(classifyEvent('pull_request', pull(before, head), f.cwd), mixedDocs);
});

test('docs deletion and renames within or across the allowlist never qualify', t => {
  for (const mutation of ['delete', 'within', 'out', 'in']) {
    const f = fixture(t);
    if (mutation === 'delete') f.git('rm', docsPath);
    else if (mutation === 'within') f.git('mv', docsPath, 'docs/research/local-cell/renamed.md');
    else if (mutation === 'out') f.git('mv', docsPath, 'docs/outside.md');
    else f.git('mv', 'cmd/witself/main.go', 'docs/research/local-cell/moved.md');
    scope(classifyLocal(f.base, f.cwd), mixedDocs);
    const head = f.commit(mutation);
    scope(classifyEvent('push', push(f.base, head), f.cwd), mixedDocs);
    scope(classifyEvent('pull_request', pull(f.base, head), f.cwd), mixedDocs);
  }
});

test('docs executable, symlink, and type changes never qualify', t => {
  for (const mutation of ['executable', 'executable-add', 'symlink', 'symlink-add', 'directory']) {
    const f = fixture(t);
    const path = mutation.endsWith('-add') ? 'docs/research/local-cell/new.md' : docsPath;
    if (mutation.startsWith('executable')) {
      f.write(path, '# Updated\n');
      chmodSync(join(f.cwd, path), 0o755);
      // Filemode must be checked even if repository configuration hides it.
      f.git('config', 'core.filemode', 'false');
    } else {
      rmSync(join(f.cwd, path), {force: true});
      if (mutation === 'directory') f.write(`${path}/file.txt`);
      else symlinkSync('../../README.md', join(f.cwd, path));
    }
    assert.equal(classifyLocal(f.base, f.cwd).docs_only, false, mutation);
    f.git('-c', 'core.filemode=true', 'add', '--all');
    f.git('-c', 'commit.gpgsign=false', 'commit', '--quiet', '-m', mutation);
    const head = f.git('rev-parse', 'HEAD');
    for (const result of [classifyEvent('push', push(f.base, head), f.cwd),
      classifyEvent('pull_request', pull(f.base, head), f.cwd)]) {
      assert.equal(result.application, true, mutation);
      assert.equal(result.docs_only, false, mutation);
    }
  }
});

test('mode reversals and executable-to-regular transitions do not qualify', t => {
  const f = fixture(t);
  chmodSync(join(f.cwd, docsPath), 0o755);
  f.git('add', docsPath);
  chmodSync(join(f.cwd, docsPath), 0o644);
  scope(classifyLocal(f.base, f.cwd), mixedDocs);
  chmodSync(join(f.cwd, docsPath), 0o755);
  const executableBase = f.commit('executable docs');
  chmodSync(join(f.cwd, docsPath), 0o644);
  const head = f.commit('regular again');
  scope(classifyEvent('push', push(executableBase, head), f.cwd), mixedDocs);
});

test('local hidden paths, clean filters, and failed comparisons fail closed', t => {
  for (const mode of ['assume-unchanged', 'skip-worktree', 'filter', 'fsmonitor']) {
    const f = fixture(t);
    f.write(docsPath, '# Updated\n');
    if (mode === 'filter') {
      f.write('.gitattributes', 'cmd/witself/main.go filter=conceal\n');
      f.commit('attribute baseline');
      f.git('config', 'filter.conceal.clean', "printf 'base application\\n'");
      f.write(docsPath, '# New update\n');
    } else if (mode === 'fsmonitor') f.git('config', 'core.fsmonitor', 'true');
    else f.git('update-index', `--${mode}`, 'cmd/witself/main.go');
    f.write('cmd/witself/main.go', 'hidden runtime change\n');
    scope(classifyLocal(f.base, f.cwd), full);
  }
  const f = fixture(t);
  f.write(docsPath, '# Updated\n');
  for (const ref of [undefined, 42, '', '--help', 'missing']) scope(classifyLocal(ref, f.cwd), full);
});

test('docs collector reads all direct documents and snapshot binds paths and raw bytes', t => {
  const f = fixture(t);
  f.write('docs/research/local-cell/second.md', '# Another\n');
  f.write('docs/research/local-cell/nested/ignored.md', '# Outside lane\n');
  f.write('docs/research/local-cell/.hidden.md', '# Outside lane\n');
  const inputs = collectDocsInputs(f.cwd);
  assert.deepEqual(inputs.map(input => input.path), ['docs/README.md', docsPath, 'docs/research/local-cell/second.md']);
  assert.ok(inputs.every(input => Buffer.isBuffer(input.body)));
  const before = captureDocsSnapshot(f.cwd);
  f.write(docsPath, '# Changed\n');
  const modified = captureDocsSnapshot(f.cwd);
  assert.notEqual(before, modified);
  assert.equal(captureDocsSnapshot(f.cwd), modified);
  f.write('docs/research/local-cell/third.md', '# Added\n');
  assert.notEqual(captureDocsSnapshot(f.cwd), modified);
});

test('docs collector rejects symlink parents, symlink sources, executable and missing input', t => {
  for (const mutation of ['parent', 'source', 'executable', 'missing-index', 'directory-source', 'missing-directory']) {
    const f = fixture(t);
    if (mutation === 'parent') {
      f.git('mv', 'docs/research/local-cell', 'docs/research/elsewhere');
      symlinkSync('elsewhere', join(f.cwd, 'docs/research/local-cell'));
    } else if (mutation === 'source') {
      rmSync(join(f.cwd, docsPath));
      symlinkSync('../../README.md', join(f.cwd, docsPath));
    } else if (mutation === 'executable') chmodSync(join(f.cwd, docsPath), 0o755);
    else if (mutation === 'missing-index') rmSync(join(f.cwd, 'docs/README.md'));
    else if (mutation === 'missing-directory') rmSync(join(f.cwd, 'docs/research/local-cell'), {recursive: true});
    else {
      rmSync(join(f.cwd, docsPath));
      mkdirSync(join(f.cwd, docsPath));
    }
    assert.throws(() => collectDocsInputs(f.cwd), mutation);
    assert.throws(() => captureDocsSnapshot(f.cwd), mutation);
  }
});

// The WitSelf app lane.
const appRecord = (path, status = 'M', oldMode = '100644', newMode = '100644') => ({
  path, status, oldMode, newMode,
  oldOID: status === 'A' ? '0'.repeat(40) : 'a'.repeat(40), newOID: status === 'D' ? '0'.repeat(40) : 'b'.repeat(40),
});

// The product's Windows and macOS jobs do not run in the documents lane or the app lane, so a
// name that Windows cannot check out must not earn either: it takes the full lane, whose release
// snapshot test refuses it for every tracked path.
test('a name Windows reserves for a device or cannot store takes the full lane', () => {
  for (const path of ['docs/research/local-cell/aux.md', 'docs/research/local-cell/AUX.md', 'docs/research/local-cell/nul.notes.md',
    'docs/research/local-cell/com1.md', 'docs/research/local-cell/COM0.md', 'docs/research/local-cell/lpt9.md',
    'docs/research/local-cell/prn.md', 'docs/research/local-cell/Con.md', 'docs/research/local-cell/con .md',
    'docs/research/local-cell/notes.md ', 'docs/research/local-cell/notes.md.', 'apps/apple/WitSelf/Aux.swift',
    'apps/apple/WitSelf/Con/Screen.swift', 'apps/apple/Now./Screen.swift', 'apps/apple/Now /Screen.swift',
    'apps/apple/WitSelf/prn.png', 'apps/apple/nul/App.swift', 'apps/apple/WitSelf/aux:stream.swift', 'internal/aux/aux.go', 'aux']) {
    assert.equal(validPath(path), false, path);
    assert.equal(isDocsPath(path), false, path);
    assert.equal(isAppleFastLanePath(path), false, path);
    for (const paths of [[path], [docsPath, path], [applePath, path]]) {
      assert.deepEqual(classifyPaths(paths), {...full, reason: 'invalid-path'}, path);
    }
    for (const changes of [[appRecord(path)], [appRecord(applePath), appRecord(path)]]) scope(classifyChanges(changes), full);
  }
  // A research document with a name that a release refuses, or that Windows cannot store, is no
  // document of the lane: it is a product change, and the release snapshot rows of its checks refuse it.
  const long = `docs/research/local-cell/${'n'.repeat(200 - 'docs/research/local-cell/.md'.length)}.md`;
  for (const name of ['why?.md', 'plan: now.md', 'a*b.md', 'a<b.md', 'a>b.md', 'a|b.md', 'a"b.md', 'my note.md', 'tab\t.md',
    'line\n.md', 'bell\u0007.md', 'caf\u00e9.md', 'cafe\u0301.md', 'com\u00b9.md', 'conin$.md', '.hidden.md', 'x/y.md']
    .map(name => `docs/research/local-cell/${name}`).concat(long.replace('.md', 'n.md'))) {
    assert.equal(isDocsPath(name), false, name);
    scope(classifyChanges([appRecord(name)]), application);
    scope(classifyChanges([appRecord(docsPath), appRecord(name)]), mixedDocs);
  }
  assert.equal(Buffer.byteLength(long), 200);
  for (const path of [long, 'docs/research/local-cell/A_b-c.d+e@2.md']) assert.equal(isDocsPath(path), true, path);
  // A name that only begins like one, or that has one as a later part, is an ordinary name.
  for (const path of ['docs/research/local-cell/auxiliary.md', 'docs/research/local-cell/console.md', 'docs/research/local-cell/com10.md',
    'docs/research/local-cell/nulls.md', 'docs/research/local-cell/lpt.md', 'docs/research/local-cell/a.aux.md']) {
    assert.equal(validPath(path), true, path);
    assert.equal(isDocsPath(path), true, path);
  }
  for (const path of ['apps/apple/WitSelf/Console.swift', 'apps/apple/WitSelf/Auxiliary.swift', 'apps/apple/WitSelf/a.aux.swift',
    'apps/apple/WitSelf/com10.png', 'apps/apple/.gitignore']) {
    assert.equal(validPath(path), true, path);
    assert.equal(isAppleFastLanePath(path), true, path);
    scope(classifyChanges([appRecord(path)]), apple);
  }
});

test('two research documents whose names differ only in case are refused', t => {
  assert.doesNotThrow(() => assertDistinctNames([]));
  assert.doesNotThrow(() => assertDistinctNames(['README.md', 'plan.md', 'plan-2.md']));
  for (const names of [['plan.md', 'Plan.md'], ['README.md', 'a.md', 'readme.md'], ['a.md', 'b.MD', 'b.md']]) {
    assert.throws(() => assertDistinctNames(names), /docs-names-differ-only-in-case/, names.join());
  }
  // The collector asks it about the folder. Only a file system that keeps both names can show that
  // whole; every one shows that the collector reads the folder once, for both uses.
  const source = readFileSync(new URL('./docs-scope.mjs', import.meta.url), 'utf8').replace(/\r\n/g, '\n');
  assert.equal(source.split('\n  const names = readdirSync(join(cwd, docsDirectory));\n  assertDistinctNames(names);\n  const paths = names.map(').length, 2);
  const cwd = mkdtempSync(join(tmpdir(), 'witself-docs-case-'));
  t.after(() => rmSync(cwd, {recursive: true, force: true}));
  mkdirSync(join(cwd, 'docs/research/local-cell'), {recursive: true});
  for (const path of ['docs/README.md', 'docs/research/local-cell/plan.md']) writeFileSync(join(cwd, path), '# One\n');
  assert.deepEqual(collectDocsInputs(cwd).map(input => input.path), ['docs/README.md', 'docs/research/local-cell/plan.md']);
  writeFileSync(join(cwd, 'docs/research/local-cell/Plan.md'), '# Two\n');
  if (readdirSync(join(cwd, 'docs/research/local-cell')).length === 2) {
    assert.throws(() => collectDocsInputs(cwd), /docs-names-differ-only-in-case/);
  } else {
    t.diagnostic('this file system keeps one of two names that differ only in case; the whole-folder row ran nowhere here');
  }
});

test('app lane takes regular files of named kinds below apps/apple and nothing else', () => {
  assert(Object.isFrozen(appleKinds));
  assert.deepEqual([...appleKinds], [...new Set(appleKinds)].sort(), 'the kinds are sorted and unique');
  assert.equal(applePrefix, 'apps/apple/');
  for (const kind of appleKinds) assert.equal(isAppleFastLanePath(`apps/apple/Folder/name.${kind}`), true, kind);
  for (const path of [applePath, 'apps/apple/.gitignore', 'apps/apple/README.md', 'apps/apple/WitSelf.xcodeproj/project.pbxproj',
    'apps/apple/WitSelf/Assets.xcassets/AppIcon.appiconset/Contents.json', 'apps/apple/ci_scripts/release.py',
    'apps/apple/a b/odd name.swift']) {
    assert.equal(isAppleFastLanePath(path), true, path);
    scope(classifyChanges([appRecord(path)]), apple);
  }
  // Source that Go tooling compiles or vets, build and configuration files that a tool
  // finds by name, a name without a kind, and every path that is not below the folder.
  for (const path of ['apps/apple/tools/main.go', 'apps/apple/tools/asm.s', 'apps/apple/go.mod', 'apps/apple/go.sum',
    'apps/apple/go.work', 'apps/apple/Makefile', 'apps/apple/Dockerfile', 'apps/apple/.gitattributes', 'apps/apple/.gitmodules',
    'apps/apple/workflow.yml', 'apps/apple/config.yaml', 'apps/apple/script.mjs', 'apps/apple/tool.js', 'apps/apple/lib.c',
    'apps/apple/name.swift.', 'apps/apple/name.', 'apps/apple/swift', 'apps/apple/.swift/file', 'apps/apple/NAME.SWIFT',
    'apps/apple', 'apps/apple/', 'apps/applex/App.swift', 'apps/apple2/App.swift', 'apps/android/App.swift',
    'xapps/apple/App.swift', 'App.swift', 'Apps/Apple/App.swift']) {
    assert.equal(isAppleFastLanePath(path), false, path);
  }
  for (const path of ['apps/apple/tools/main.go', 'apps/apple/Makefile', 'apps/apple/.gitattributes', 'apps/apple/workflow.yml']) {
    scope(classifyChanges([appRecord(path)]), mixedApple);
    scope(classifyChanges([appRecord(applePath), appRecord(path)]), mixedApple);
  }
  for (const invalid of [undefined, null, 7, {}, [], '', '/apps/apple/App.swift', 'apps/apple/../App.swift', 'apps/apple//App.swift',
    'apps/apple/./App.swift', 'apps/apple\\App.swift']) {
    assert.equal(isAppleFastLanePath(invalid), false, String(invalid));
  }
});

test('app additions, edits and deletions of regular files qualify; links, submodules, type changes and mode changes never do', () => {
  for (const [status, oldMode, newMode] of [
    ['A', '000000', '100644'], ['A', '000000', '100755'],
    ['M', '100644', '100644'], ['M', '100755', '100755'],
    ['D', '100644', '000000'], ['D', '100755', '000000'],
  ]) {
    assert.deepEqual(classifyChanges([appRecord(applePath, status, oldMode, newMode)]), {...apple, reason: 'app-only'},
      `${status} ${oldMode} ${newMode}`);
  }
  for (const [status, oldMode, newMode] of [
    ['A', '000000', '120000'], ['A', '000000', '160000'],
    ['M', '100644', '100755'], ['M', '100755', '100644'],
    ['M', '120000', '120000'], ['M', '160000', '160000'],
    ['T', '100644', '120000'], ['T', '120000', '100644'], ['T', '100644', '160000'], ['T', '160000', '100644'],
    ['D', '120000', '000000'], ['D', '160000', '000000'],
    ['U', '100644', '100644'],
  ]) {
    const change = appRecord(applePath, status, oldMode, newMode);
    assert.deepEqual(classifyChanges([change]), {...mixedApple, reason: 'application-or-shared-change'},
      `${status} ${oldMode} ${newMode}`);
    assert.deepEqual(classifyChanges([appRecord('apps/apple/README.md'), change]), {...mixedApple, reason: 'application-or-shared-change'},
      `with a regular edit: ${status} ${oldMode} ${newMode}`);
  }
});

test('path-only callers and empty or malformed comparisons never earn the app lane', () => {
  scope(classifyPaths([applePath]), mixedApple);
  scope(classifyPaths([applePath, 'apps/apple/README.md']), mixedApple);
  scope(classifyPaths([]), full);
  scope(classifyChanges([]), full);
  for (const invalid of [[{...appRecord(applePath), newMode: '100600'}], [{...appRecord(applePath), status: 'R100'}],
    [{...appRecord(applePath), path: 'apps/apple/../x.swift'}], [appRecord(applePath), null]]) {
    scope(classifyChanges(invalid), full);
  }
});

test('the app with a brochure, documentation or runtime change always requires application checks', () => {
  for (const [path, extra] of [
    ['cmd/witself/main.go', {}], ['web/product/content.mjs', {website: true}], [docsPath, {docs: true}],
    ['docs/README.md', {docs: true, docs_index: true}], ['scripts/check-apple.sh', {}], ['.github/workflows/ci.yml', {website: true}],
    ['apps/README.md', {}], ['apps/apple.md', {}], ['Makefile', {website: true}],
  ]) {
    assert.deepEqual(classifyChanges([appRecord(applePath), appRecord(path)]),
      {...mixedApple, ...extra, reason: 'application-or-shared-change'}, path);
    assert.deepEqual(classifyChanges([appRecord(path), appRecord(applePath)]),
      {...mixedApple, ...extra, reason: 'application-or-shared-change'}, `${path} first`);
  }
  // Each short lane stands alone: together they are an application change.
  for (const lane of [docs, site]) assert.equal(lane.apple || lane.apple_only, false);
  scope(classifyChanges([appRecord('web/product/content.mjs')]), site);
  scope(classifyChanges([appRecord(docsPath)]), docs);
});

test('app changes qualify for PR, push, and every local comparison layer', t => {
  for (const [name, change] of [
    ['edit', f => f.write(applePath, '// edited\n')],
    ['add', f => f.write('apps/apple/WitSelf/New.swift', '// new\n')],
    ['delete', f => rmSync(join(f.cwd, applePath))],
    ['rename', f => { f.write('apps/apple/WitSelf/Renamed.swift', '// base app\n'); rmSync(join(f.cwd, applePath)); }],
    ['hook edit', f => f.write('apps/apple/ci_scripts/ci_post_clone.sh', '#!/bin/sh\nexit 0\n')],
  ]) {
    const f = fixture(t);
    change(f);
    assert.deepEqual(classifyLocal(f.base, f.cwd), {...apple, reason: 'app-only'}, `${name}: unstaged`);
    f.git('add', '--all');
    assert.deepEqual(classifyLocal(f.base, f.cwd), {...apple, reason: 'app-only'}, `${name}: staged`);
    const head = f.commit(name);
    assert.deepEqual(classifyLocal(f.base, f.cwd), {...apple, reason: 'app-only'}, `${name}: committed`);
    assert.deepEqual(classifyEvent('push', push(f.base, head), f.cwd), {...apple, reason: 'app-only'}, `${name}: push`);
    assert.deepEqual(classifyEvent('pull_request', pull(f.base, head), f.cwd), {...apple, reason: 'app-only'}, `${name}: PR`);
  }
});

test('app links, unknown kinds and outside changes never qualify in any local layer or event', t => {
  // A link in the index, or in place of a tracked file, stops the local comparison before it
  // classifies anything, with every check selected. An event has no working tree to distrust
  // and reads the link's mode.
  const linked = {...full, reason: 'nonregular-or-unmerged-index-file'};
  for (const [name, change, extra = {}, indexed, working] of [
    ['symbolic link', f => symlinkSync('WitSelfApp.swift', join(f.cwd, 'apps/apple/WitSelf/Link.swift')), {}, linked],
    ['link replacing a file', f => { rmSync(join(f.cwd, applePath)); symlinkSync('../README.md', join(f.cwd, applePath)); }, {}, linked,
      {...full, reason: 'nonregular-working-file'}],
    ['Go source', f => f.write('apps/apple/tools/main.go', 'package main\n')],
    ['unnamed kind', f => f.write('apps/apple/Makefile', 'all:\n')],
    ['mode change', f => chmodSync(join(f.cwd, 'apps/apple/ci_scripts/ci_post_clone.sh'), 0o755)],
    ['mode change with an edit', f => { f.write('apps/apple/ci_scripts/ci_post_clone.sh', '#!/bin/sh\nexit 0\n'); chmodSync(join(f.cwd, 'apps/apple/ci_scripts/ci_post_clone.sh'), 0o755); }],
    ['runtime change beside the app', f => { f.write(applePath, '// edited\n'); f.write('cmd/witself/main.go', 'changed\n'); }],
    ['brochure change beside the app', f => { f.write(applePath, '// edited\n'); f.write('web/product/content.mjs', 'changed\n'); }, {website: true}],
  ]) {
    const f = fixture(t);
    const mixed = {...mixedApple, ...extra, reason: 'application-or-shared-change'};
    change(f);
    assert.deepEqual(classifyLocal(f.base, f.cwd), working ?? mixed, `${name}: unstaged`);
    f.git('add', '--all');
    assert.deepEqual(classifyLocal(f.base, f.cwd), indexed ?? mixed, `${name}: staged`);
    const head = f.commit(name);
    assert.deepEqual(classifyLocal(f.base, f.cwd), indexed ?? mixed, `${name}: committed`);
    assert.deepEqual(classifyEvent('push', push(f.base, head), f.cwd), mixed, `${name}: push`);
    assert.deepEqual(classifyEvent('pull_request', pull(f.base, head), f.cwd), mixed, `${name}: PR`);
  }
});

test('an uncommitted reversal cannot hide a committed runtime change behind an app change', t => {
  const f = fixture(t);
  f.write('cmd/witself/main.go', 'changed\n');
  f.write(applePath, '// edited\n');
  f.commit('mixed');
  f.write('cmd/witself/main.go', 'base application\n');
  assert.deepEqual(classifyLocal(f.base, f.cwd), {...mixedApple, reason: 'application-or-shared-change'});
  f.git('add', '--all');
  assert.deepEqual(classifyLocal(f.base, f.cwd), {...mixedApple, reason: 'application-or-shared-change'});
});

test('app PR and local comparisons use the merge base when main advances', t => {
  const f = fixture(t);
  f.git('switch', '--quiet', '-c', 'app');
  f.write(applePath, '// branch\n');
  const head = f.commit('app');
  f.git('switch', '--quiet', 'main');
  f.write('cmd/witself/main.go', 'unrelated main update\n');
  const movedBase = f.commit('main moves');
  f.git('switch', '--quiet', 'app');
  assert.deepEqual(classifyEvent('pull_request', pull(movedBase, head), f.cwd), {...apple, reason: 'app-only'});
  assert.deepEqual(classifyLocal('main', f.cwd), {...apple, reason: 'app-only'});
});

test('app event grants bind to head checkout or the exact declared PR test merge', async t => {
  const f = fixture(t);
  f.git('switch', '--quiet', '-c', 'app');
  f.write(applePath, '// branch\n');
  const head = f.commit('app');
  f.git('switch', '--quiet', 'main');
  f.write('cmd/witself/main.go', 'main advances\n');
  const target = f.commit('new base');
  f.git('-c', 'commit.gpgsign=false', 'merge', '--quiet', '--no-ff', 'app', '-m', 'synthetic test merge');
  const merge = f.git('rev-parse', 'HEAD');
  const tree = f.git('rev-parse', `${merge}^{tree}`);
  const reversed = f.git('commit-tree', tree, '-p', head, '-p', target, '-m', 'reversed parents');
  const differentBase = f.git('commit-tree', tree, '-p', f.base, '-p', head, '-m', 'different base');
  f.write('cmd/witself/main.go', 'later runtime commit\n');
  const later = f.commit('later');
  const granted = {expected: apple, reason: 'app-only'};
  const cases = [
    {name: 'head checkout needs no declared merge', checkout: head, payload: null, ...granted},
    {name: 'payload null without declared merge', payload: null, reason: 'merge-ref-unavailable'},
    {name: 'payload absent without declared merge', reason: 'merge-ref-unavailable'},
    {name: 'payload null with exact declared merge', payload: null, declared: merge, ...granted},
    {name: 'payload with the exact merge', payload: merge, ...granted},
    {name: 'declared base commit is not the merge', payload: null, declared: target, reason: 'app-checkout-mismatch'},
    {name: 'declared reversed parents refuse at the parent check', payload: null, declared: reversed, checkout: reversed, reason: 'app-checkout-mismatch'},
    {name: 'declared different base refuses at the parent check', payload: null, declared: differentBase, checkout: differentBase, reason: 'app-checkout-mismatch'},
    {name: 'payload governs mismatch even when declared merge matches checkout', payload: target, declared: merge, reason: 'app-checkout-mismatch'},
    {name: 'well-formed unavailable payload cannot be replaced by declared merge', payload: 'f'.repeat(40), declared: merge, reason: 'comparison-unavailable'},
    {name: 'declared merge cannot authorize a later checkout', payload: null, declared: merge, checkout: later, reason: 'app-checkout-mismatch'},
    {name: 'payload merge cannot authorize a later checkout', payload: merge, checkout: later, reason: 'app-checkout-mismatch'},
  ];
  for (const row of cases) await t.test(row.name, () => {
    f.git('switch', '--quiet', '--detach', row.checkout ?? merge);
    const event = pull(target, head);
    if (row.payload !== undefined) event.pull_request.merge_commit_sha = row.payload;
    const result = classifyEvent('pull_request', event, f.cwd, row.declared);
    assert.deepEqual(result, {...(row.expected ?? full), reason: row.reason}, row.name);
    if (!result.apple_only) assert(REASONS.includes(result.reason), 'refusal is in the frozen contract');
  });
  await t.test('a push run validates the pushed commit, not another checkout', () => {
    f.git('switch', '--quiet', '--detach', head);
    assert.deepEqual(classifyEvent('push', push(f.base, head), f.cwd), {...apple, reason: 'app-only'});
    f.git('switch', '--quiet', '--detach', later);
    assert.deepEqual(classifyEvent('push', push(f.base, head), f.cwd), {...full, reason: 'app-checkout-mismatch'});
  });
});

// scripts/nearest-application-run.sh asks about one commit of main at a time: was its own change,
// against its first parent, one that the product's checks had to run for?
test('one commit is classified by its own change against its first parent', t => {
  const f = fixture(t);
  f.write(applePath, '// app change\n');
  const app = f.commit('app');
  f.write('cmd/witself/main.go', 'application change\n');
  const product = f.commit('product');
  f.write('web/product/content.mjs', 'brochure change\n');
  const brochure = f.commit('brochure');
  f.write(docsPath, '# Research change\n');
  const research = f.commit('research');
  f.write(applePath, '// app change beside the product\n');
  f.write('cmd/witself/main.go', 'application change beside the app\n');
  const both = f.commit('both');
  f.git('-c', 'commit.gpgsign=false', 'commit', '--quiet', '--allow-empty', '-m', 'empty');
  const empty = f.git('rev-parse', 'HEAD');

  scope(classifyCommit(app, f.cwd), {...apple, reason: 'app-only'});
  scope(classifyCommit(product, f.cwd), {...application, reason: 'application-or-shared-change'});
  scope(classifyCommit(brochure, f.cwd), {...site, reason: 'brochure-only'});
  scope(classifyCommit(research, f.cwd), {...docs, reason: 'research-docs-only'});
  scope(classifyCommit(both, f.cwd), {...mixedApple, reason: 'application-or-shared-change'});
  // Only the commit's own change counts, not what its ancestors changed.
  scope(classifyCommit(research, f.cwd), classifyChanges(parseChanges(execFileSync('git', fixtureGitArgs(
    ['diff', '--no-renames', '--raw', '--abbrev=40', '-z', `${brochure}`, `${research}`, '--']), {cwd: f.cwd}))));
  // No change is not "no application change", and neither is a commit that cannot be compared.
  scope(classifyCommit(empty, f.cwd), {...full, reason: 'empty-comparison'});
  scope(classifyCommit(f.base, f.cwd), {...full, reason: 'comparison-unavailable'});
  for (const unknown of ['0'.repeat(40), 'no-such-ref', '--all', '', undefined, 7]) {
    scope(classifyCommit(unknown, f.cwd), {...full, reason: 'comparison-unavailable'});
  }
  scope(classifyCommit(app, join(f.cwd, 'no-such-directory')), {...full, reason: 'comparison-unavailable'});

  // The checkout is not read: what is staged, changed or untracked does not change the answer.
  f.write('cmd/witself/main.go', 'not committed\n');
  f.write('cmd/witself/untracked.go', 'untracked\n');
  f.git('add', 'cmd/witself/main.go');
  scope(classifyCommit(app, f.cwd), {...apple, reason: 'app-only'});
  f.git('reset', '--quiet', '--hard', 'HEAD');
  rmSync(join(f.cwd, 'cmd/witself/untracked.go'));

  // A merge is compared with its first parent: the line of main.
  f.git('switch', '--quiet', '-c', 'side', app);
  f.write('cmd/witself/main.go', 'side application change\n');
  f.commit('side');
  f.git('switch', '--quiet', '-c', 'line', app);
  f.write(applePath, '// app change on the line\n');
  const line = f.commit('line');
  f.git('-c', 'commit.gpgsign=false', 'merge', '--quiet', '--no-ff', 'side', '-m', 'merge the side');
  const merge = f.git('rev-parse', 'HEAD');
  assert.equal(f.git('rev-parse', `${merge}^1`), line);
  scope(classifyCommit(merge, f.cwd), {...application, reason: 'application-or-shared-change'});
  scope(classifyCommit(line, f.cwd), {...apple, reason: 'app-only'});
});

test('the command line answers about one commit and sets no workflow output', t => {
  const f = fixture(t);
  f.write(applePath, '// app change\n');
  const app = f.commit('app');
  const outputPath = join(f.cwd, 'github-output');
  const run = (...args) => spawnSync(process.execPath, [script, ...args], {
    cwd: f.cwd, encoding: 'utf8', env: {...process.env, GITHUB_OUTPUT: outputPath, GITHUB_EVENT_NAME: 'push', GITHUB_EVENT_PATH: join(f.cwd, 'no-event')},
  });
  const answer = run('--commit', app);
  assert.equal(answer.status, 0, answer.stderr);
  assert.deepEqual(JSON.parse(answer.stdout), {...apple, reason: 'app-only'});
  assert.equal(answer.stdout.trim().split('\n').length, 1, 'one line');
  assert.equal(existsSync(outputPath), false, 'a question about history sets no workflow output');
  assert.deepEqual(JSON.parse(run('--commit', f.base).stdout), {...full, reason: 'comparison-unavailable'});
  for (const args of [['--commit'], ['--commit', app, 'extra'], ['--commits', app]]) {
    const wrong = run(...args);
    assert.notEqual(wrong.status, 0, `${args.join(' ')} is a wrong call`);
    assert.match(wrong.stderr, /usage: ci-product-scope\.mjs \[--base origin\/main \| --commit SHA\]/);
    assert.equal(existsSync(outputPath), false);
  }
});

// The lane rests on one fact: no product check reads a file below apps/apple by name. A file
// outside the folder that starts to name it may have made that false. Read what it reads, then
// either list it here or keep the app's files out of the lane.
test('app_named_outside', () => {
  assert(Object.isFrozen(appleNamedOutside));
  assert.deepEqual([...appleNamedOutside], [...new Set(appleNamedOutside)].sort(), 'the list is sorted and unique');
  const needle = Buffer.from('apps/apple');
  const tracked = parsePaths(execFileSync('git', fixtureGitArgs(['ls-files', '-z']), {cwd: repositoryRoot, maxBuffer: 64 * 1024 * 1024}));
  assert(tracked.some(path => path.startsWith(applePrefix)), 'the app is tracked');
  const naming = tracked.filter(path => !path.startsWith(applePrefix)).filter(path => {
    const info = lstatSync(join(repositoryRoot, path), {throwIfNoEntry: false});
    return info?.isFile() && readFileSync(join(repositoryRoot, path)).includes(needle);
  });
  assert.deepEqual(naming, [...appleNamedOutside],
    'app_named_outside: exactly the listed files outside apps/apple may name it');
});

function mainProbe(path, cwd) {
  const result = spawnSync(process.execPath, [path, ...['--base', '--invalid']], {
    cwd, encoding: 'utf8', env: {...process.env, GITHUB_OUTPUT: ''},
  });
  assert.ifError(result.error);
  return {status: result.status, stdout: result.stdout, stderr: result.stderr};
}

function checkLinkedInvocation(t, kind) {
  const directory = mkdtempSync(join(tmpdir(), 'witself-ci-product-scope-main-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  const real = fileURLToPath(new URL('./ci-product-scope.mjs', import.meta.url));
  let linked;
  if (kind === 'directory') {
    const root = join(directory, 'linked-root');
    symlinkSync(dirname(dirname(real)), root, 'junction');
    linked = join(root, 'scripts', 'ci-product-scope.mjs');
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
  const directory = mkdtempSync(join(tmpdir(), 'witself-ci-product-scope-import-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  const url = new URL('./ci-product-scope.mjs', import.meta.url).href;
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
