// The docs fast lane is intentionally limited to research notes and their index.
// Expanding this list is a validation-policy change and takes the full lane.
import {createHash} from 'node:crypto';
import {lstatSync, readFileSync, readdirSync} from 'node:fs';
import {join, resolve} from 'node:path';

export const docsIndex = 'docs/README.md';
export const docsDirectory = 'docs/research/local-cell';

// These documents need both docs validation and application tests.
// When a Go source starts naming a research document, add its path here.
export const testCoupledDocs = Object.freeze([
  'docs/research/local-cell/component-set-trust.md',
  'docs/research/local-cell/standalone-policy.md',
  'docs/research/local-cell/sync-contract.md',
]);

export function validPath(path) {
  return typeof path === 'string' && path.length > 0 && !path.startsWith('/') &&
    !path.split('/').some(part => part === '..' || part === '.' || !part) &&
    // A name Windows reserves for a device (aux.md) or cannot store: only the full lane may add one.
    !path.split('/').some(part => /^(con|prn|aux|nul|com[0-9]|lpt[0-9]) *([.:]|$)/i.test(part) || /[. ]$/.test(part)) &&
    !/[\0\ufffd\\]/u.test(path);
}

// A research document's name holds only the characters a product release accepts, in a path of at
// most 200 bytes. The rows of the release snapshot test that refuse other names, and the Windows
// and macOS jobs, do not run in this lane, so a document with another name takes the full lane.
export function isDocsPath(path) {
  if (!validPath(path)) return false;
  return path === docsIndex || (path.length <= 200 && /^docs\/research\/local-cell\/[A-Za-z0-9_@+-][A-Za-z0-9_@+.-]*\.md$/.test(path));
}

// Two names that differ only in the case of their letters are one file on a Windows or macOS
// checkout. The documents job in CI runs on Linux, where the folder can hold both.
export function assertDistinctNames(names) {
  if (new Set(names.map(name => name.toLowerCase())).size !== names.length) throw new Error('docs-names-differ-only-in-case');
}

export function isDocsFastLanePath(path) {
  return isDocsPath(path) && !testCoupledDocs.includes(path);
}

function regularFile(cwd, path) {
  const parts = path.split('/');
  for (let i = 1; i <= parts.length; i++) {
    const info = lstatSync(join(cwd, ...parts.slice(0, i)));
    if (info.isSymbolicLink() || (i < parts.length ? !info.isDirectory() : !info.isFile())) {
      throw new Error('nonregular-docs-input');
    }
    if (i === parts.length && (info.mode & 0o111)) throw new Error('executable-docs-input');
  }
  return {path, body: readFileSync(join(cwd, path))};
}

// Read every eligible document, not just changed paths. The caller can validate
// the complete index/link contract without coupling it to a Git diff. Throws
// on missing, symlinked, nonregular, or executable inputs or parent directories.
// Returned bodies are raw Buffers; callers choose their own strict text parser.
export function collectDocsInputs(cwd = process.cwd()) {
  cwd = resolve(cwd);
  const index = regularFile(cwd, docsIndex);
  const parts = docsDirectory.split('/');
  for (let i = 1; i <= parts.length; i++) {
    const info = lstatSync(join(cwd, ...parts.slice(0, i)));
    if (!info.isDirectory() || info.isSymbolicLink()) throw new Error('nonregular-docs-directory');
  }
  const names = readdirSync(join(cwd, docsDirectory));
  assertDistinctNames(names);
  const paths = names.map(name => `${docsDirectory}/${name}`).filter(isDocsPath).sort();
  return [index, ...paths.map(path => regularFile(cwd, path))];
}

// Stable raw-byte evidence for local callers bracketing docs checks. This covers
// docs inputs only; callers must also recheck Git scope/integrity before success.
export function captureDocsSnapshot(cwd = process.cwd()) {
  const hash = createHash('sha256');
  for (const {path, body} of collectDocsInputs(cwd)) {
    hash.update(`${Buffer.byteLength(path)}:${path}:100644:${body.length}:`).update(body);
  }
  return hash.digest('hex');
}
