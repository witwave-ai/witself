import assert from 'node:assert/strict';
import {spawnSync} from 'node:child_process';
import {mkdirSync, mkdtempSync, readFileSync, readdirSync, realpathSync, rmSync, symlinkSync, writeFileSync} from 'node:fs';
import {tmpdir} from 'node:os';
import {dirname, join} from 'node:path';
import test from 'node:test';
import {fileURLToPath} from 'node:url';
import {checkGoTestJSON, checkWholePackagesJSON} from './ci-go-test-json-check.mjs';

const script = fileURLToPath(new URL('./ci-go-test-json-check.mjs', import.meta.url));
// Independent of the implementation: dropping a required package must fail.
const packages = [
  'github.com/witwave-ai/witself/internal/localcell',
  'github.com/witwave-ai/witself/internal/runtimeconfig',
  'github.com/witwave-ai/witself/internal/tools/localcellharness',
];
const diagnostic = 'FAIL: invalid or incomplete Go test JSON stream\n';
const failureDiagnostic = 'FAIL: Go test failures\n';

function event(Action, Package, Test, extra = {}) {
  return {Action, Package, ...(Test === undefined ? {} : {Test}), ...extra};
}

function packageEvents(Package, action = 'pass') {
  return [event('start', Package), event('run', Package, 'TestFixture'),
    event(action, Package, 'TestFixture'), event(action === 'fail' ? 'fail' : 'pass', Package)];
}

function stream(events) {
  return `${events.map(value => JSON.stringify(value)).join('\n')}\n`;
}

function summary(counts = {}) {
  return `${packages.flatMap(name => {
    const {pass = 1, skip = 0, fail = 0, names = [], failedNames = [], why = {}} = counts[name] ?? {};
    const outcomes = [...names.map(testName => [testName, 'skip']), ...failedNames.map(testName => [testName, 'fail'])]
      .sort(([left], [right]) => left.localeCompare(right));
    return [`package ${name} pass=${pass} skip=${skip} fail=${fail}`, ...outcomes.flatMap(([testName, action]) => [
      `${action} ${name} ${testName}`, ...(action === 'fail' ? [`why ${name} ${testName} :: ${why[testName] ?? '(unclassified)'}`] : []),
    ])];
  }).join('\n')}\n`;
}

const passing = packages.flatMap(name => packageEvents(name));

function mainGuardProbe(entry) {
  const result = spawnSync(process.execPath, [entry, '--invalid-mainguard-probe'], {encoding: 'utf8', input: '', timeout: 10000});
  assert.ifError(result.error);
  return {status: result.status, stdout: result.stdout, stderr: result.stderr};
}

function assertMainGuardProbe(entry) {
  const expected = mainGuardProbe(script);
  assert.deepEqual(expected, {status: 1, stdout: '', stderr: 'FAIL: invalid Go test checker arguments\n'});
  const actual = mainGuardProbe(entry);
  assert.deepEqual(actual, expected);
  assert.notDeepEqual(actual, {status: 0, stdout: '', stderr: ''});
}

test('main guard runs through a linked directory', t => {
  const directory = mkdtempSync(join(tmpdir(), 'witself-go-json-main-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  symlinkSync(dirname(dirname(script)), join(directory, 'checkout'), 'junction');
  assertMainGuardProbe(join(directory, 'checkout', 'scripts', 'ci-go-test-json-check.mjs'));
});

test('main guard runs through a linked file',
  process.platform === 'win32' ? {skip: 'file symbolic links need privilege on Windows'} : {}, t => {
    const directory = mkdtempSync(join(tmpdir(), 'witself-go-json-main-'));
    t.after(() => rmSync(directory, {recursive: true, force: true}));
    symlinkSync(script, join(directory, 'renamed-checker.mjs'));
    assertMainGuardProbe(join(directory, 'renamed-checker.mjs'));
  });

test('main guard keeps imports inert with absent, nonexistent, or another entry file', t => {
  const directory = mkdtempSync(join(tmpdir(), 'witself-go-json-import-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  const other = join(directory, 'other.mjs');
  writeFileSync(other, '');
  for (const entry of [undefined, join(directory, 'nonexistent.mjs'), other]) {
    const setup = entry === undefined ? 'delete process.argv[1];' : `process.argv[1] = ${JSON.stringify(entry)};`;
    const code = `${setup} await import(${JSON.stringify(new URL('./ci-go-test-json-check.mjs', import.meta.url).href)});`;
    const result = spawnSync(process.execPath, ['--input-type=module', '--eval', code], {encoding: 'utf8', input: '', timeout: 10000});
    assert.ifError(result.error);
    assert.deepEqual({status: result.status, stdout: result.stdout, stderr: result.stderr},
      {status: 0, stdout: '', stderr: ''}, `import with entry ${entry}`);
  }
});

test('main guard source contract covers every scripts module without URL equality', () => {
  const directory = dirname(script);
  const files = readdirSync(directory).filter(file => file.endsWith('.mjs') && !file.endsWith('.test.mjs'));
  // Pin coverage as well as discovering future tools: silently excluding any
  // current gate from the scan must fail even when its guard is healthy.
  for (const name of ['check-docs', 'check-local-roll', 'check-local', 'ci-go-test-json-check',
    'ci-product-gate', 'ci-product-scope', 'local-roll-scope', 'run-docs-check']) {
    assert(files.includes(`${name}.mjs`), `source contract omitted ${name}.mjs`);
  }
  // Reject either orientation, including wrapped/aliased argv expressions.
  // A direct URL equality cannot establish filesystem entry-point identity.
  const urlEquality = /\bimport\s*\.\s*meta\s*\.\s*url\s*===|===\s*import\s*\.\s*meta\s*\.\s*url\b/;
  for (const file of files) {
    const source = readFileSync(join(directory, file), 'utf8').replace(/\r\n/g, '\n');
    assert.doesNotMatch(source, urlEquality, `${file}: compare real paths instead of module URLs`);
  }
});

test('native service capability results stay explicit and require the selected persistence proof', async () => {
  const name = 'TestNativeServiceLifecycle';
  for (const [outcomes, valid] of [
    [['PASS service_manager_available', 'PASS service_manager_persistence'], true],
    [['NOT_RUN service_manager_unavailable', 'PASS service_foreground_persistence'], true],
    [['NOT_RUN service_adapter_unsupported'], true],
    [['NOT_RUN native_postgres_unconfigured'], false],
    [[], false],
    [['NOT_RUN service_manager_unavailable'], false],
    [['PASS service_manager_available'], false],
    [['PASS service_manager_available', 'PASS service_foreground_persistence'], false],
    [['NOT_RUN service_adapter_unsupported', 'PASS service_manager_available', 'PASS service_manager_persistence'], false],
  ]) {
    const events = [event('start', packages[0]), event('run', packages[0], name),
      ...outcomes.map(message => event('output', packages[0], name, {Output: `    service_native_test.go:10: ${message}\n`})),
      event('pass', packages[0], name), event('pass', packages[0])];
    const result = await checkGoTestJSON([stream(events)], [name]);
    assert.equal(result.valid, valid);
    for (const outcome of outcomes) assert(result.lines.includes(`capability ${packages[0]} ${name} :: ${outcome}`));
  }
});

test('native service capability output cannot disclose arbitrary diagnostics', async () => {
  const name = 'TestNativeServiceLifecycle';
  const events = [event('start', packages[0]), event('run', packages[0], name),
    event('output', packages[0], name, {Output: '    service_native_test.go:10: NOT_RUN service_manager_unavailable private-marker\n'}),
    event('pass', packages[0], name), event('pass', packages[0])];
  const result = await checkGoTestJSON([stream(events)], [name]);
  assert.equal(result.valid, false);
  assert(!result.lines.join('\n').includes('private-marker'));
});

const serviceTest = 'TestNativeServiceLifecycle';
const serviceReceiptArgs = ['--diagnose', '--require', serviceTest];
const serviceReceipts = [
  'service_shutdown phase=idle operation=none journal_pending=false journal_read_ok=true',
  'service_shutdown phase=control operation=stop journal_pending=true journal_read_ok=false',
];

function serviceReceiptEvents(outputs, action = 'pass', name = serviceTest, packageName = packages[0]) {
  return [event('start', packageName), event('run', packageName, name),
    event('output', packageName, name, {Output: '    service_native_test.go:10: NOT_RUN service_manager_unavailable\n'}),
    event('output', packageName, name, {Output: '    service_native_test.go:11: PASS service_foreground_persistence\n'}),
    ...outputs.map(Output => event('output', packageName, name, {Output})),
    event(action, packageName, name), event(action === 'fail' ? 'fail' : 'pass', packageName)];
}

function serviceReceiptSummary(receipts = []) {
  return [`package ${packages[0]} pass=1 skip=0 fail=0`,
    `capability ${packages[0]} ${serviceTest} :: NOT_RUN service_manager_unavailable`,
    `capability ${packages[0]} ${serviceTest} :: PASS service_foreground_persistence`,
    ...receipts.map(receipt => `diagnose ${packages[0]} ${serviceTest} :: ${receipt}`), ''].join('\n');
}

test('passing native service proof projects two shutdown receipts verbatim after the Go prefix', () => {
  assertFixture(script, {args: serviceReceiptArgs, status: 0,
    input: stream(serviceReceiptEvents([
      `    service_native_test.go:20: ${serviceReceipts[0]}\r\n`,
      `    service_native_diagnostics_test.go:21: ${serviceReceipts[1]}\n`,
      '    service_native_test.go:22: private-fixture-marker\n',
    ])), output: serviceReceiptSummary(serviceReceipts)});
});

test('passing native service receipts reject extra, missing and non-vocabulary fields without rejecting the stream', async () => {
  const receipt = serviceReceipts[0];
  const invalid = [
    `${receipt} private-fixture-marker`, `private-fixture-marker ${receipt}`,
    `${receipt} site=health_ready`, `${receipt} `,
    receipt.replace(' phase=idle', ''), receipt.replace(' operation=none', ''),
    receipt.replace(' journal_pending=false', ''), receipt.replace(' journal_read_ok=true', ''),
    receipt.replace('phase=idle', 'phase=unknown'), receipt.replace('operation=none', 'operation=unknown'),
    receipt.replace('journal_pending=false', 'journal_pending=unknown'), receipt.replace('journal_read_ok=true', 'journal_read_ok=unknown'),
    receipt.replace('journal_pending=false', 'journal_pending=False'), receipt.replace('journal_read_ok=true', 'journal_read_ok=True'),
  ];
  const result = await checkGoTestJSON([stream(serviceReceiptEvents([
    ...invalid.map(line => `    service_native_test.go:20: ${line}\n`),
    `    service_native_test.go:21: ${receipt}\n`,
  ]))], [serviceTest], {diagnose: true});
  assert.equal(result.valid, true);
  assert.equal(`${result.lines.join('\n')}\n`, serviceReceiptSummary([receipt]));
});

test('passing native service receipts accept each closed vocabulary value', async () => {
  for (const phase of ['startup', 'tick', 'control', 'idle']) {
    for (const operation of ['none', 'reconcile', 'repair', 'stop', 'start', 'health']) {
      const receipts = ['true', 'false'].flatMap(pending => ['true', 'false'].map(read =>
        `service_shutdown phase=${phase} operation=${operation} journal_pending=${pending} journal_read_ok=${read}`));
      const result = await checkGoTestJSON([stream(serviceReceiptEvents(receipts.map(line => `${line}\n`)))], [serviceTest], {diagnose: true});
      assert.equal(result.valid, true);
      assert.equal(`${result.lines.join('\n')}\n`, serviceReceiptSummary(receipts));
    }
  }
});

test('passing native service proof caps receipts at four across output events without deduplicating stops', () => {
  const receipts = [...serviceReceipts, ...serviceReceipts, ...serviceReceipts];
  assertFixture(script, {args: serviceReceiptArgs, status: 0,
    input: stream(serviceReceiptEvents([
      `${receipts[0]}\n${receipts[1]}\n`, ...receipts.slice(2).map(line => `${line}\n`),
    ])), output: serviceReceiptSummary(receipts.slice(0, 4))});
});

test('failed native service receipts retain the existing uncapped failure diagnostic path only', async () => {
  const outputs = [...serviceReceipts, ...serviceReceipts, ...serviceReceipts,
    `${serviceReceipts[0]} private-fixture-marker`, 'service_shutdown phase=unknown']
    .map(line => `    service_native_test.go:20: ${line}\n`);
  const result = await checkGoTestJSON([stream(serviceReceiptEvents(outputs, 'fail'))], [serviceTest], {diagnose: true});
  assert.equal(result.valid, false);
  assert.equal(result.reason, failureDiagnostic.trimEnd());
  assert.deepEqual(result.lines.filter(line => line.startsWith('diagnose ')), [
    '    service_native_test.go:10: NOT_RUN service_manager_unavailable',
    '    service_native_test.go:11: PASS service_foreground_persistence',
    ...outputs.map(line => line.trimEnd()),
  ].map(line => `diagnose ${packages[0]} ${serviceTest} :: ${line}`));
});

test('shutdown receipt projection remains exclusive to the selected passing native proof', async () => {
  const output = `    service_native_test.go:20: ${serviceReceipts[0]}\n`;
  for (const name of ['TestFixture', `${serviceTest}/Child`]) {
    const result = await checkGoTestJSON([stream(serviceReceiptEvents([output], 'pass', name))], [name], {diagnose: true});
    assert.equal(result.valid, true);
    assert(!result.lines.some(line => line.startsWith('diagnose ')));
  }
  for (const packageName of packages.slice(1)) {
    const result = await checkGoTestJSON([stream(serviceReceiptEvents([output], 'pass', serviceTest, packageName))],
      [serviceTest], {diagnose: true, packageName});
    assert(!result.lines.some(line => line.startsWith('diagnose ')));
  }
  const skipped = await checkGoTestJSON([stream(serviceReceiptEvents([output], 'skip'))], [serviceTest], {diagnose: true});
  assert(!skipped.lines.some(line => line.startsWith('diagnose ')));
  assertFixture(script, {args: ['--require', serviceTest], status: 0,
    input: stream(serviceReceiptEvents([output])), output: serviceReceiptSummary()});
});

test('three-package unit mode remains byte-identical with native proof receipt noise', async () => {
  const events = [...serviceReceiptEvents([]), ...packages.slice(1).flatMap(name => packageEvents(name))];
  const noisy = events.flatMap(value => value.Action === 'run'
    ? [value, event('output', value.Package, value.Test, {Output: `${serviceReceipts[0]}\n${serviceReceipts[1]} private-fixture-marker\n`})] : [value]);
  for (const diagnose of [false, true]) {
    const expected = await checkGoTestJSON([stream(events)], [], {diagnose});
    const result = await checkGoTestJSON([stream(noisy)], [], {diagnose});
    assert.equal(result.valid, true);
    assert.deepEqual(result, expected);
    assert(!result.lines.some(line => line.startsWith('diagnose ')));
  }
});

for (const mutation of [
  {name: 'shutdown receipt leading anchor removed', from: '= /^service_shutdown phase=', to: '= /service_shutdown phase=',
    outputs: [`private-fixture-marker ${serviceReceipts[0]}\n`]},
  {name: 'shutdown receipt trailing anchor removed', from: 'journal_read_ok=(true|false)$/;', to: 'journal_read_ok=(true|false)/;',
    outputs: [`${serviceReceipts[0]} private-fixture-marker\n`]},
  {name: 'fifth shutdown receipt allowed', from: 'state.shutdownReceipts.length === 4', to: 'state.shutdownReceipts.length === 5',
    outputs: Array.from({length: 5}, () => `${serviceReceipts[0]}\n`)},
  {name: 'failed native receipts also projected as success receipts',
    from: "if (action === 'pass' && testName === serviceProofTest)", to: "if (['pass', 'fail'].includes(action) && testName === serviceProofTest)",
    action: 'fail', outputs: [`    service_native_test.go:20: ${serviceReceipts[0]}\n`]},
]) {
  test(`mutation killed: ${mutation.name}`, () => {
    withDiagnosticSources(target => {
      // Keep the original failure path enrolled in the copied checker, so a
      // missing source allowlist cannot accidentally kill the failure mutant.
      writeFileSync(join(target, '..', '..', 'internal', 'localcell', 'service_native_test.go'), 'package localcell\n');
      const input = stream(serviceReceiptEvents(mutation.outputs, mutation.action));
      const expected = spawnSync(process.execPath, [target, ...serviceReceiptArgs], {input, encoding: 'utf8'});
      assert.equal(expected.status, mutation.action === 'fail' ? 1 : 0);
      const fixture = {args: serviceReceiptArgs, input, output: expected.stdout, stderr: expected.stderr,
        status: expected.status};
      assertFixture(script, fixture);
      const source = readFileSync(target, 'utf8');
      assert.equal(source.split(mutation.from).length, 2, 'mutation must target exactly one guard');
      writeFileSync(target, source.replace(mutation.from, mutation.to));
      assert.throws(() => assertFixture(target, fixture), {code: 'ERR_ASSERTION'});
    });
  });
}

test('Windows shutdown channel requirement needs its own observed persistence outcome', async () => {
  const name = 'TestNativeServiceLifecycle';
  const foreground = ['NOT_RUN service_manager_unavailable', 'PASS service_foreground_persistence'];
  for (const [outcomes, required, valid] of [
    [[...foreground, 'PASS service_shutdown_channel'], [name, 'service_shutdown_channel'], true],
    [foreground, [name, 'service_shutdown_channel'], false],
    [['NOT_RUN service_adapter_unsupported'], [name, 'service_shutdown_channel'], false],
    [['PASS service_manager_available', 'PASS service_manager_persistence', 'PASS service_shutdown_channel'], [name, 'service_shutdown_channel'], false],
    [[...foreground, 'PASS service_shutdown_channel'], ['service_shutdown_channel'], false],
    [[...foreground, 'PASS service_shutdown_channel'], [name, 'service_shutdown_channel', 'service_shutdown_channel'], false],
    [[...foreground, 'PASS service_shutdown_channel'], [name], true],
  ]) {
    const events = [event('start', packages[0]), event('run', packages[0], name),
      ...outcomes.map(message => event('output', packages[0], name, {Output: `    service_native_test.go:10: ${message}\n`})),
      event('pass', packages[0], name), event('pass', packages[0])];
    const result = await checkGoTestJSON([stream(events)], required);
    assert.equal(result.valid, valid);
  }
});
// Kept independent of the checker export: deleting a stage from the checker
// must not silently narrow the acceptance contract.
const managerStages = [
  'query_typed', 'registration', 'on_demand', 'readiness_write', 'same_boot_restart',
  'persisted_read', 'durable_stop', 'unregister', 'resources_closed', 'bystander_retained',
];
function managerEvents(stages = managerStages) {
  const name = serviceTest;
  return [event('start', packages[0]), event('run', packages[0], name),
    ...stages.flatMap(stage => [
      event('run', packages[0], `${name}/manager_${stage}`),
      event('pass', packages[0], `${name}/manager_${stage}`),
      event('output', packages[0], name, {Output: `    service_native_windows_task_test.go:10: PASS service_manager_stage=${stage}\n`}),
    ]),
    ...['PASS service_manager_available', 'PASS service_manager_persistence', 'PASS service_shutdown_channel']
      .map(Output => event('output', packages[0], name, {Output: `${Output}\n`})),
    event('pass', packages[0], name), event('pass', packages[0])];
}
const managerOptions = {managerRequired: true};
const managerRequirements = [serviceTest, 'service_shutdown_channel'];
const managerArgs = ['--manager-required', '--require', managerRequirements.join(',')];

function missingManagerEvents(outcomes) {
  return [event('start', packages[0]), event('run', packages[0], serviceTest),
    ...outcomes.map(Output => event('output', packages[0], serviceTest, {Output: `${Output}\n`})),
    event('pass', packages[0], serviceTest), event('pass', packages[0])];
}

for (const reason of ['windows_task_query_result_untyped', 'windows_task_interactive_token_unavailable']) {
  test(`manager-required projects approved missing receipt as NOT RUN: ${reason}`, async () => {
    const outcomes = ['NOT_RUN service_manager_receipt_missing', `NOT_RUN ${reason}`];
    const input = stream(missingManagerEvents(outcomes));
    const output = [`package ${packages[0]} pass=1 skip=0 fail=0`,
      ...outcomes.map(outcome => `capability ${packages[0]} ${serviceTest} :: ${outcome}`), ''].join('\n');
    assertFixture(script, {args: managerArgs, input, status: 0, output});
    const result = await checkGoTestJSON([input], managerRequirements, managerOptions);
    assert.equal(result.valid, true);
    assert.equal(result.lines.some(line => line.startsWith('receipt ') || line.includes('PASS service_manager_')), false);
    // Ordinary required-service mode still requires its existing proof outcome.
    assert.equal((await checkGoTestJSON([input], [serviceTest])).valid, false);
  });
}

test('manager-required refuses mixed duplicate malformed or attempted missing-receipt evidence', async () => {
  const missing = ['NOT_RUN service_manager_receipt_missing', 'NOT_RUN windows_task_query_result_untyped'];
  for (const outcomes of [
    missing.slice(0, 1), missing.slice(1),
    [...missing, missing[0]], [...missing, missing[1]],
    [...missing, 'NOT_RUN windows_task_interactive_token_unavailable'],
    [...missing, 'NOT_RUN windows_task_manager_unavailable'],
    ...['PASS service_manager_available', 'PASS service_manager_persistence',
      'PASS service_foreground_persistence', 'NOT_RUN service_manager_unavailable',
      'NOT_RUN service_adapter_unsupported', 'NOT_RUN native_postgres_unconfigured',
      'PASS service_shutdown_channel', 'PASS service_manager_stage=query_typed',
      'NOT_RUN windows_task_unknown', 'NOT_RUN windows_task_query_result_untyped extra',
      'NOT_RUN service_manager_receipt_missing extra', 'extra NOT_RUN service_manager_receipt_missing',
      'PASS service_manager_available extra'].map(extra => [...missing, extra]),
  ]) {
    const result = await checkGoTestJSON([stream(missingManagerEvents(outcomes))], managerRequirements, managerOptions);
    assert.equal(result.valid, false, 'mixed or malformed missing-manager evidence accepted');
  }
  for (const action of ['pass', 'fail', 'skip']) {
    const events = missingManagerEvents(missing);
    events.splice(events.length - 2, 0, event('run', packages[0], `${serviceTest}/manager_query_typed`),
      event(action, packages[0], `${serviceTest}/manager_query_typed`));
    assert.equal((await checkGoTestJSON([stream(events)], managerRequirements, managerOptions)).valid, false,
      'attempted manager proof accepted as unavailable');
  }
  const failed = missingManagerEvents(missing).map(value => value.Action === 'pass' ? {...value, Action: 'fail'} : value);
  assert.equal((await checkGoTestJSON([stream(failed)], managerRequirements, managerOptions)).valid, false);
  const mixedSuccess = managerEvents();
  mixedSuccess.splice(mixedSuccess.length - 2, 0, ...missing.map(Output =>
    event('output', packages[0], serviceTest, {Output: `${Output}\n`})));
  const result = spawnSync(process.execPath, [script, ...managerArgs], {input: stream(mixedSuccess), encoding: 'utf8'});
  assert.equal(result.status, 1, 'missing-manager marker plus manager success was accepted');
  assert.equal(result.stderr, diagnostic);
});

test('manager-required rejects misplaced evidence in package sibling and child output', async () => {
  const missing = ['NOT_RUN service_manager_receipt_missing', 'NOT_RUN windows_task_query_result_untyped'];
  for (const name of [undefined, 'TestFixture', `${serviceTest}/unrelated`]) {
    for (const proof of [missingManagerEvents(missing), managerEvents()]) {
      for (const message of [
        ...missing, 'NOT_RUN windows_task_interactive_token_unavailable',
        'PASS service_manager_available', 'PASS service_manager_persistence',
        'PASS service_manager_stage=query_typed', 'PASS service_foreground_persistence',
        'PASS service_shutdown_channel', 'NOT_RUN service_manager_unavailable',
        'NOT_RUN service_adapter_unsupported', 'NOT_RUN native_postgres_unconfigured',
        'PASS service_manager_available extra', 'NOT_RUN windows_task_unknown',
      ]) {
        for (const prefix of ['', '    service_native_windows_task_test.go:10: ']) {
          const events = [...proof];
          events.splice(events.length - 2, 0,
            ...(name === undefined ? [] : [event('run', packages[0], name)]),
            event('output', packages[0], name, {Output: `${prefix}${message}\n`}),
            ...(name === undefined ? [] : [event('pass', packages[0], name)]));
          assert.equal((await checkGoTestJSON([stream(events)], managerRequirements, managerOptions)).valid, false,
            'misattributed manager evidence accepted');
        }
      }
      // A source filename containing windows_task is not itself evidence.
      const unrelated = [...proof];
      unrelated.splice(unrelated.length - 2, 0,
        ...(name === undefined ? [] : [event('run', packages[0], name)]),
        event('output', packages[0], name, {Output: '    service_native_windows_task_test.go:10: ordinary fixture output\n'}),
        ...(name === undefined ? [] : [event('pass', packages[0], name)]));
      assert.equal((await checkGoTestJSON([stream(unrelated)], managerRequirements, managerOptions)).valid, true);
    }
  }
});

test('manager-required accepts only complete ordered manager stages with passing child assertions', async () => {
  const result = await checkGoTestJSON([stream(managerEvents())], managerRequirements, managerOptions);
  assert.equal(result.valid, true);
  assert.equal(result.lines.filter(line => line.startsWith('receipt ')).length, managerStages.length);
  for (const stage of managerStages) {
    for (const action of ['skip', 'fail', undefined]) {
      const events = managerEvents().flatMap(value => value.Test === `${serviceTest}/manager_${stage}` && value.Action === 'pass'
        ? action ? [{...value, Action: action}] : [] : [value]);
      assert.equal((await checkGoTestJSON([stream(events)], managerRequirements, managerOptions)).valid, false, `${stage} ${action}`);
    }
    const missing = managerEvents().filter(value => !(value.Output ?? '').includes(`stage=${stage}\n`));
    assert.equal((await checkGoTestJSON([stream(missing)], managerRequirements, managerOptions)).valid, false, stage);
  }
});

test('manager-required rejects duplicate, reordered, unknown and malformed stage evidence', async () => {
  const fixture = managerEvents();
  const index = fixture.findIndex(value => (value.Output ?? '').includes('service_manager_stage='));
  for (const replacement of [
    [fixture[index], fixture[index]],
    [{...fixture[index], Output: 'PASS service_manager_stage=query_typed private-fixture-marker\n'}],
    [{...fixture[index], Output: 'PASS service_manager_stage=unapproved\n'}],
    [{...fixture[index], Output: 'PASS service_manager_stage=\n'}],
    [{...fixture[index], Output: 'PASS service_manager_stage query_typed\n'}],
  ]) {
    const events = [...fixture.slice(0, index), ...replacement, ...fixture.slice(index + 1)];
    const result = await checkGoTestJSON([stream(events)], managerRequirements, managerOptions);
    assert.equal(result.valid, false);
    assert(!result.lines.join('\n').includes('private-fixture-marker'));
  }
  const reversed = managerEvents([...managerStages].reverse());
  assert.equal((await checkGoTestJSON([stream(reversed)], managerRequirements, managerOptions)).valid, false);
});

test('manager-required rejects capability-only, foreground, unsupported and a duplicate outcome', async () => {
  for (const outcomes of [
    ['PASS service_manager_available'],
    ['NOT_RUN service_manager_unavailable', 'PASS service_foreground_persistence', 'PASS service_shutdown_channel'],
    ['NOT_RUN service_adapter_unsupported'],
    ['NOT_RUN service_manager_receipt_missing', 'NOT_RUN windows_task_manager_unavailable'],
  ]) {
    const events = [event('start', packages[0]), event('run', packages[0], serviceTest),
      ...outcomes.map(Output => event('output', packages[0], serviceTest, {Output: `${Output}\n`})),
      event('pass', packages[0], serviceTest), event('pass', packages[0])];
    const result = await checkGoTestJSON([stream(events)], managerRequirements, managerOptions);
    assert.equal(result.valid, false);
    for (const missing of outcomes.filter(outcome => outcome.includes('receipt_missing') || outcome.includes('windows_task_'))) {
      assert(result.lines.some(line => line.endsWith(missing)));
    }
  }
  const events = managerEvents();
  events.splice(events.length - 2, 0, event('output', packages[0], serviceTest, {Output: 'PASS service_manager_available\n'}));
  assert.equal((await checkGoTestJSON([stream(events)], managerRequirements, managerOptions)).valid, false);
});

test('manager-required cannot be enabled for unit mode or another package', async () => {
  for (const [required, options] of [
    [[], managerOptions], [[serviceTest], {...managerOptions, packageName: packages[1]}],
    [[serviceTest], {managerRequired: 'yes'}],
  ]) assert.equal((await checkGoTestJSON([stream(managerEvents())], required, options)).valid, false);
  const result = spawnSync(process.execPath, [script, '--manager-required'], {input: '', encoding: 'utf8'});
  assert.equal(result.status, 1);
  assert.equal(result.stderr, 'FAIL: invalid Go test checker arguments\n');
});

for (const mutation of [
  {name: 'manager child completion ignored',
    from: "state.tests.get(`${serviceProofTest}/manager_${stage}`) !== 'pass'", to: 'false',
    events: () => managerEvents().filter(value => value.Test !== `${serviceTest}/manager_registration`)},
  {name: 'manager receipt order ignored',
    from: 'stages[index] !== stage ||', to: '',
    events: () => managerEvents().map(value => value.Output?.includes('stage=query_typed')
      ? {...value, Output: value.Output.replace('query_typed', 'registration')}
      : value.Output?.includes('stage=registration') ? {...value, Output: value.Output.replace('registration', 'query_typed')} : value)},
  {name: 'manager extra receipt accepted',
    from: 'stages.length !== serviceManagerStages.length ||', to: '',
    events: () => { const events = managerEvents(); events.splice(events.length - 2, 0,
      event('output', packages[0], serviceTest, {Output: 'PASS service_manager_stage=query_typed\n'})); return events; }},
  {name: 'manager malformed extra receipt ignored',
    from: "else if (message.includes('service_manager_stage')) invalid = true;", to: '',
    events: () => { const events = managerEvents(); events.splice(events.length - 2, 0,
      event('output', packages[0], serviceTest, {Output: 'PASS service_manager_stage=query_typed extra\n'})); return events; }},
  {name: 'manager duplicate outcome accepted',
    from: 'if (managerRequired && state.serviceOutcomes.has(message)) invalid = true;', to: '',
    events: () => { const events = managerEvents(); events.splice(events.length - 2, 0,
      event('output', packages[0], serviceTest, {Output: 'PASS service_manager_available\n'})); return events; }},
]) {
  test(`mutation killed: ${mutation.name}`, () => {
    withDiagnosticSources(target => {
      const args = ['--manager-required', '--require', managerRequirements.join(',')];
      const input = stream(mutation.events());
      const expected = spawnSync(process.execPath, [target, ...args], {input, encoding: 'utf8'});
      assert.equal(expected.status, 1);
      const fixture = {args, input, status: expected.status, output: expected.stdout, stderr: expected.stderr};
      const source = readFileSync(target, 'utf8');
      assert.equal(source.split(mutation.from).length, 2, 'mutation must target exactly one manager guard');
      writeFileSync(target, source.replace(mutation.from, mutation.to));
      assert.throws(() => assertFixture(target, fixture), {code: 'ERR_ASSERTION'});
    });
  });
}

const failures = [
  {name: 'one failing test', input: stream(packages.flatMap((name, index) => packageEvents(name, index === 0 ? 'fail' : 'pass'))),
    output: summary({[packages[0]]: {pass: 0, fail: 1, failedNames: ['TestFixture']}}), stderr: failureDiagnostic},
  {name: 'test failure even with a passing package summary',
    input: stream(passing.map(value => value.Test && value.Action === 'pass' && value.Package === packages[0] ? {...value, Action: 'fail'} : value)),
    output: summary({[packages[0]]: {pass: 0, fail: 1, failedNames: ['TestFixture']}}), stderr: failureDiagnostic},
  {name: 'zero tests in one package',
    input: stream(passing.filter(value => value.Package !== packages[0] || value.Test === undefined)),
    output: summary({[packages[0]]: {pass: 0}})},
  {name: 'truncated final record delimiter', input: stream(passing).trimEnd(), output: summary()},
  {name: 'truncated extra record after passing summaries', input: stream(passing) + '{"Action":', output: summary()},
  {name: 'package without a summary', input: stream(passing.filter(value => value.Package !== packages[0] || value.Action !== 'pass' || value.Test !== undefined)), output: summary()},
];
const completeFailure = {
  input: stream([
    event('start', packages[0]), event('run', packages[0], 'TestParent'),
    event('run', packages[0], 'TestParent/child'),
    event('output', packages[0], 'TestParent/child', {Output: 'private-fixture-marker\n'}),
    event('fail', packages[0], 'TestParent/child'), event('fail', packages[0], 'TestParent'),
    event('run', packages[0], 'TestSkipped'), event('skip', packages[0], 'TestSkipped'),
    event('run', packages[0], 'TestUnrelated'), event('pass', packages[0], 'TestUnrelated'),
    event('output', packages[0], undefined, {Output: 'FAIL\n'}), event('fail', packages[0]),
    ...packageEvents(packages[1], 'fail'), ...packageEvents(packages[2]),
  ]),
  output: summary({
    [packages[0]]: {pass: 1, skip: 1, fail: 2, names: ['TestSkipped'], failedNames: ['TestParent', 'TestParent/child']},
    [packages[1]]: {pass: 0, fail: 1, failedNames: ['TestFixture']},
  }),
  stderr: failureDiagnostic,
};

function assertFixture(target, {input, output, status = 1, stderr = status === 0 ? '' : diagnostic, args = []}) {
  const result = spawnSync(process.execPath, [target, ...args], {input, encoding: 'utf8'});
  assert.equal(result.error, undefined);
  assert.equal(result.signal, null);
  assert.equal(result.status, status);
  assert.equal(result.stdout, output);
  assert.equal(result.stderr, stderr);
}

test('fixture: all packages pass with exact exit code and summary', () => {
  assertFixture(script, {input: stream(passing), output: summary(), status: 0});
});

test('fixture: a skipped test is allowed and listed by name', () => {
  assertFixture(script, {
    input: stream(packages.flatMap((name, index) => packageEvents(name, index === 0 ? 'skip' : 'pass'))),
    output: summary({[packages[0]]: {pass: 0, skip: 1, names: ['TestFixture']}}), status: 0,
  });
});

for (const fixture of failures) {
  test(`fixture: ${fixture.name} fails with exact exit code and summary`, () => assertFixture(script, fixture));
}

test('fixture: a complete stream with several failures and Go FAIL output lists every failure with the failure reason', () => {
  assertFixture(script, completeFailure);
});

test('fixture: a failing stream still requires complete JSON records and package summaries', () => {
  assertFixture(script, {...completeFailure, input: completeFailure.input.trimEnd(), stderr: diagnostic});
});

test('interleaved packages, nested tests, parallel pauses, CRLF, and chunk boundaries preserve counts', async () => {
  const name = packages[0];
  const events = [event('start', name), event('run', name, 'TestParent'),
    ...packageEvents(packages[1]), event('run', name, 'TestParent/child'),
    event('pause', name, 'TestParent/child'), ...packageEvents(packages[2]),
    event('cont', name, 'TestParent/child'), event('pass', name, 'TestParent/child'),
    event('run', name, 'TestParent/skipped'), event('skip', name, 'TestParent/skipped'),
    event('pass', name, 'TestParent'), event('pass', name)];
  const input = stream(events).replaceAll('\n', '\r\n');
  const expected = summary({[name]: {pass: 2, skip: 1, names: ['TestParent/skipped']}});
  assertFixture(script, {input, output: expected, status: 0});
  const result = await checkGoTestJSON([...input]);
  assert.equal(result.valid, true);
  assert.equal(`${result.lines.join('\n')}\n`, expected);
});

test('unit mode lists the ten slowest top-level tests of a package after its results', async () => {
  const name = packages[0];
  const timed = (testName, Elapsed, action = 'pass') => [event('run', name, testName), event(action, name, testName, {Elapsed})];
  const ladder = Array.from({length: 11}, (_, index) => [`TestSlow${String(index).padStart(2, '0')}`, 5 + index]);
  const events = [event('start', name), ...ladder.flatMap(([testName, seconds]) => timed(testName, seconds)),
    ...timed('TestTieB', 15), ...timed('TestTieA', 15.2), ...timed('TestBelow', 4.99), ...timed('TestText', '99'),
    event('run', name, 'TestParent'), event('run', name, 'TestParent/child'),
    event('pass', name, 'TestParent/child', {Elapsed: 99}), event('pass', name, 'TestParent', {Elapsed: 0.5}),
    ...timed('TestSlowFail', 30.6, 'fail'), event('fail', name),
    ...packageEvents(packages[1]), ...packageEvents(packages[2])];
  const expected = [`package ${name} pass=17 skip=0 fail=1`, `fail ${name} TestSlowFail`, `why ${name} TestSlowFail :: (unclassified)`,
    ...[['TestSlowFail', 31], ['TestTieA', 15], ['TestSlow10', 15], ['TestTieB', 15], ['TestSlow09', 14], ['TestSlow08', 13],
      ['TestSlow07', 12], ['TestSlow06', 11], ['TestSlow05', 10], ['TestSlow04', 9]]
      .map(([testName, seconds]) => `slow ${name} ${testName} :: ${seconds}s`),
    `package ${packages[1]} pass=1 skip=0 fail=0`, `package ${packages[2]} pass=1 skip=0 fail=0`];
  assertFixture(script, {input: stream(events), output: `${expected.join('\n')}\n`, stderr: failureDiagnostic});
  const result = await checkGoTestJSON([stream(events)]);
  assert.deepEqual(result, {valid: false, lines: expected, reason: failureDiagnostic.trimEnd()});
});

test('slow test lines need a numeric elapsed time at the threshold and stay out of proof mode', async () => {
  const name = packages[0];
  const timedPackage = Elapsed => [event('start', name), event('run', name, 'TestFixture'),
    event('pass', name, 'TestFixture', {Elapsed}), event('pass', name, undefined, {Elapsed: 600})];
  const others = [...packageEvents(packages[1]), ...packageEvents(packages[2])];
  for (const Elapsed of [undefined, null, '60', 4.999, Number.MAX_VALUE * 10, -60]) {
    const result = await checkGoTestJSON([stream([...timedPackage(Elapsed), ...others])]);
    assert.deepEqual(result, {valid: true, lines: summary().trimEnd().split('\n'), reason: null}, String(Elapsed));
  }
  const atThreshold = await checkGoTestJSON([stream([...timedPackage(5), ...others])]);
  assert.deepEqual(atThreshold.lines, [`package ${name} pass=1 skip=0 fail=0`, `slow ${name} TestFixture :: 5s`,
    `package ${packages[1]} pass=1 skip=0 fail=0`, `package ${packages[2]} pass=1 skip=0 fail=0`]);
  const proof = await checkGoTestJSON([stream(timedPackage(60))], ['TestFixture']);
  assert.deepEqual(proof, {valid: true, lines: [`package ${name} pass=1 skip=0 fail=0`], reason: null});
});

test('output values and dependency build output are discarded', () => {
  const secretMarker = 'private-fixture-marker';
  const events = [{Action: 'build-output', ImportPath: 'dependency', Output: secretMarker},
    ...passing.flatMap(value => value.Action === 'run'
      ? [value, event('output', value.Package, value.Test, {Output: `${secretMarker}\n${'a'.repeat(64)}`})] : [value])];
  assertFixture(script, {input: stream(events), output: summary(), status: 0});
});

function withCheckerCopy(callback) {
  const directory = realpathSync(mkdtempSync(join(tmpdir(), 'witself-go-json-diagnostics-')));
  try {
    mkdirSync(join(directory, 'scripts'));
    const target = join(directory, 'scripts', 'ci-go-test-json-check.mjs');
    writeFileSync(target, readFileSync(script), {mode: 0o600});
    return callback(target, directory);
  } finally {
    rmSync(directory, {recursive: true, force: true});
  }
}

function withDiagnosticSources(callback) {
  withCheckerCopy((target, directory) => {
    for (const name of ['localcell', 'runtimeconfig', 'tools/localcellharness']) {
      mkdirSync(join(directory, 'internal', name), {recursive: true});
    }
    writeFileSync(join(directory, 'internal', 'localcell', 'errors.go'), `package localcell
var allowed = errors.New("localcell: fixed private error")
var concatenated = errors.New("concatenated error" + suffix)
// errors.New("comment error")
var quoted = \`errors.New("quoted error")\`
var formatted = fmt.Errorf("formatted error")
var wrongFile = fixedCause("fixed cause from wrong file")
`);
    writeFileSync(join(directory, 'internal', 'localcell', 'fixed_cause.go'), `package localcell
var allowed = fixedCause("local_fixture_fixed_cause")
var concatenated = fixedCause("fixed concatenated cause") + suffix
var dynamic = fixedCause(value)
var nested = helper(fixedCause("fixed nested cause"))
// var comment = fixedCause("fixed comment cause")
var quoted = \`var quoted = fixedCause("fixed quoted cause")\`
`);
    writeFileSync(join(directory, 'internal', 'runtimeconfig', 'fixed_cause.go'), `package runtimeconfig
var wrongPackage = fixedCause("fixed cause from wrong package")
`);
    writeFileSync(join(directory, 'internal', 'runtimeconfig', 'policy_test.go'), `package runtimeconfig
func TestPolicy(t *testing.T) {
  t.Fatal("owner-is-admin-group")
  t.Errorf("ace-count")
  t.Fatal("assertion with 12 safe digits")
  t.Fatal("assertion with 123 unsafe digits")
  t.Fatal("private/path")
  t.Fatal("private\\\\path")
  t.Fatal("private=marker")
  t.Fatal("private: marker")
  t.Fatalf("private %s", value)
  t.Fatal("multiple arguments", value)
  // t.Fatal("comment assertion")
  t.Fatal("concatenated assertion" + value)
  t.Fatalf("abcdefghijkl: %v", value)
  t.Errorf("abcdefghijk: %v", value)
  t.Fatalf("safe formatted assertion: %v", value)
  t.Fatalf("safe formatted: detail: %v", value)
  t.Errorf("safe formatted assertion without colon %s", value)
  t.Fatalf("unsafe formatted/path: %v", value)
  t.Fatalf("unsafe formatted=value: %v", value)
  t.Fatalf("unsafe formatted 123 digits: %v", value)
  t.Fatal("nonformat method assertion: %v", value)
  t.Fatalf("concatenated formatted assertion: %v" + value)
  // t.Fatalf("comment formatted assertion: %v", value)
  _ = \`t.Fatalf("quoted formatted assertion: %v", value)\`
  _ = errors.New("test-only error")
}
`);
    callback(target);
  });
}

function outputFailure(output, message = '(unclassified)', packageName = packages[1]) {
  return {input: stream(packages.flatMap(name => name === packageName
    ? [event('start', name), event('run', name, 'TestFixture'),
      ...output.map(Output => event('output', name, 'TestFixture', {Output})),
      event('fail', name, 'TestFixture'), event('fail', name)] : packageEvents(name))),
  output: summary({[packageName]: {pass: 0, fail: 1, failedNames: ['TestFixture'], why: {TestFixture: message}}}),
  stderr: failureDiagnostic};
}

function withClassSources(callback, {testSource = '', productionSource = '', otherSource = ''} = {}) {
  const directory = realpathSync(mkdtempSync(join(tmpdir(), 'witself-go-json-classes-')));
  try {
    mkdirSync(join(directory, 'scripts'));
    const target = join(directory, 'scripts', 'ci-go-test-json-check.mjs');
    writeFileSync(target, readFileSync(script, 'utf8'));
    for (const name of ['localcell', 'runtimeconfig', 'tools/localcellharness']) {
      mkdirSync(join(directory, 'internal', name), {recursive: true});
    }
    // Exercise Windows source newlines as well as CRLF output events.
    writeFileSync(join(directory, 'internal', 'runtimeconfig', 'class_test.go'), `package runtimeconfig
func TestClass(t *testing.T) {
  t.Logf("fixture error class: %s", value)
  t.Logf("fixture other class=%s", value)
  t.Fatal("class fixture assertion failed")
  _ = "ok next final fourth sentinel=deadline_exceeded windows_errno=other path=journal"
  ${testSource}
}
`.replace(/\r?\n/g, '\r\n'));
    writeFileSync(join(directory, 'internal', 'runtimeconfig', 'class.go'), `package runtimeconfig\n${productionSource}\n`.replace(/\r?\n/g, '\r\n'));
    writeFileSync(join(directory, 'internal', 'localcell', 'class_test.go'), `package localcell\n${otherSource}\n`.replace(/\r?\n/g, '\r\n'));
    callback(target);
  } finally {
    rmSync(directory, {recursive: true, force: true});
  }
}

function classFailure(outputs, classes, reason = '(unclassified)', packageName = packages[1]) {
  const fixture = outputFailure(outputs, reason, packageName);
  const why = `why ${packageName} TestFixture :: ${reason}\n`;
  return {...fixture, output: fixture.output.replace(why,
    why + classes.map(message => `class ${packageName} TestFixture :: ${message}\n`).join(''))};
}

test('class diagnostics enroll colon and equals suffixes with safe fixed prefixes', () => {
  const prefixes = ['fixture error class: ', 'fixture other class=', 'abcde class=',
    'Class (safe), said "yes"; item_2!? class='];
  const testSource = prefixes.slice(2).map(prefix => `logger.Logf(${JSON.stringify(`${prefix}%s`)}, value)`).join('\n');
  withClassSources(target => {
    for (const prefix of prefixes) {
      assertFixture(target, classFailure([`    class_test.go:12: ${prefix}ok\r\n`], [`${prefix}ok`]));
    }
  }, {testSource});
});

test('class diagnostics reject unenrolled formats and preserve existing why classification', () => {
  const cases = [
    ['two directives class: %s%s', 'two directives class: ', 't.Logf'],
    ['integer format class: %d', 'integer format class: ', 't.Logf'],
    ['generic format class: %v', 'generic format class: ', 't.Logf'],
    ['width format class: %12s', 'width format class: ', 't.Logf'],
    ['escaped percent class: %%s', 'escaped percent class: ', 't.Logf'],
    ['abcd class=%s', 'abcd class=', 't.Logf'],
    ['unsafe/path class: %s', 'unsafe/path class: ', 't.Logf'],
    ['unsafe 123 class: %s', 'unsafe 123 class: ', 't.Logf'],
    [`unsafe ${'a'.repeat(64)} class: %s`, `unsafe ${'a'.repeat(64)} class: `, 't.Logf'],
    ['wrong suffix category: %s', 'wrong suffix category: ', 't.Logf'],
    ['trailing format class: %s tail', 'trailing format class: ', 't.Logf'],
    ['ordinary log class: %s', 'ordinary log class: ', 't.Log'],
    ['error method class: %s', 'error method class: ', 't.Errorf', 'error method class'],
  ];
  const extra = [
    ['concatenated format class: ', 't.Logf("concatenated format class: %s" + suffix, value)'],
    ['dynamic format class: ', 't.Logf(dynamicFormat, value)'],
    ['raw format class: ', 't.Logf(`raw format class: %s`, value)'],
    ['comment format class: ', '// t.Logf("comment format class: %s", value)'],
    ['block comment class: ', '/* t.Logf("block comment class: %s", value) */'],
    ['quoted format class: ', '_ = "t.Logf(\\"quoted format class: %s\\", value)"'],
    ['raw quoted class: ', '_ = `t.Logf("raw quoted class: %s", value)`'],
    ['missing comma class: ', 't.Logf("missing comma class: %s")'],
    ['nonidentifier receiver class: ', 'logger().Logf("nonidentifier receiver class: %s", value)'],
  ];
  const testSource = [...cases.map(([format, , method]) => `${method}(${JSON.stringify(format)}, value)`),
    ...extra.map(([, source]) => source)].join('\n');
  withClassSources(target => {
    for (const [, prefix, , why = '(unclassified)'] of cases) {
      assertFixture(target, outputFailure([`${prefix}ok\n`], why));
    }
    for (const [prefix] of extra) assertFixture(target, outputFailure([`${prefix}ok\n`]));
    assertFixture(target, outputFailure(['another package class: ok\n']));
    assertFixture(target, outputFailure(['production format class: ok\n']));
    assertFixture(target, outputFailure(['fixture error class: ok\n'], '(unclassified)', packages[0]));
  }, {testSource, otherSource: 'func other(t *testing.T) { t.Logf("another package class: %s", value); _ = "ok" }',
    productionSource: 'func other(t *testing.T) { t.Logf("production format class: %s", value) }'});
});

test('class diagnostics vocabulary uses only eligible package test literals and whole words', () => {
  const tooLongWord = 'q'.repeat(41);
  const tooLongLiteral = `longliteralprivate ${'x'.repeat(64)}`;
  const testSource = String.raw`
  _ = "joined-left split_word,equals=pair"
  _ = "concatword" + "concatsecond"
  // _ = "commentprivate"
  /* _ = "blockprivate" */
  _ = ` + '`rawprivate`' + String.raw`
  _ = "quoted \"insideprivate\""
  _ = "uppercaseprivate UPPER"
  _ = "digitprivate 7"
  _ = "slashprivate/path"
  _ = "colonprivate:path"
  _ = "newlineprivate\n"
  _ = "tabprivate\t"
  _ = "_invalidfirst"
  ` + `_ = ${JSON.stringify(tooLongWord)}\n_ = ${JSON.stringify(tooLongLiteral)}`;
  withClassSources(target => {
    for (const value of ['joined-left split_word,equals=pair', 'concatword concatsecond']) {
      assertFixture(target, classFailure([`fixture error class: ${value}\n`], [`fixture error class: ${value}`]));
    }
    for (const value of ['commentprivate', 'blockprivate', 'rawprivate', 'insideprivate', 'uppercaseprivate',
      'digitprivate', 'slashprivate', 'colonprivate', 'newlineprivate', 'tabprivate', 'invalidfirst', tooLongWord,
      'longliteralprivate', 'productionprivate', 'otherpackageprivate']) {
      assertFixture(target, classFailure([`fixture error class: ${value}\n`], ['fixture error class: (rejected)']));
    }
  }, {testSource, productionSource: 'var value = "productionprivate"', otherSource: 'var value = "otherpackageprivate"'});
});

test('class diagnostics print valid values verbatim and reject private values without fragments', () => {
  const value = 'sentinel=deadline_exceeded windows_errno=other path=journal';
  const journalPrefix = 'journal repair error class: ';
  withClassSources(target => {
    // Even an enrolled journal prefix in runtimeconfig cannot opt into numeric errno output.
    assertFixture(target, classFailure([`fixture error class: ${value}\n`, `${journalPrefix}${value.replace('other', '33')}\n`],
      [`fixture error class: ${value}`, `${journalPrefix}(rejected)`]));
    for (const rejected of ['outofvocabularyprivate', 'digitprivate7', 'Uppercaseprivate', 'slashprivate/pathprivate',
      'backslashprivate\\pathprivate', 'colonprivate:pathprivate', '', 'lengthprivate'.repeat(14), 'a'.repeat(64),
      'ok  next', 'ok, next', 'ok=', 'ok ', 'ok\tprivate', 'ok\rprivate', 'ok\u0000private']) {
      assertFixture(target, classFailure([`fixture error class: ${rejected}\n`], ['fixture error class: (rejected)']));
    }
  }, {testSource: 't.Logf("journal repair error class: %s", value)'});
});

test('class diagnostics enforce the value length boundary even for enrolled words', () => {
  const forty = 'p'.repeat(40);
  const thirtySeven = 'q'.repeat(37);
  const value = [forty, forty, forty, thirtySeven].join(' ');
  assert.equal(value.length, 160);
  withClassSources(target => {
    assertFixture(target, classFailure([`fixture error class: ${value}\n`], [`fixture error class: ${value}`]));
    assertFixture(target, classFailure([`fixture error class: ${value} ok\n`], ['fixture error class: (rejected)']));
  }, {testSource: `_ = ${JSON.stringify(forty)}\n_ = ${JSON.stringify(thirtySeven)}`});
});

test('class diagnostics are failed-only and leave passing and skipped streams byte-identical', () => {
  withClassSources(target => {
    for (const action of ['pass', 'skip']) {
      const events = packages.flatMap(name => name === packages[1]
        ? [event('start', name), event('run', name, 'TestFixture'),
          event('output', name, 'TestFixture', {Output: 'fixture error class: ok\nfixture other class=outofvocabularyprivate\n'}),
          event(action, name, 'TestFixture'), event('pass', name)] : packageEvents(name));
      assertFixture(target, {input: stream(events), status: 0,
        output: action === 'pass' ? summary() : summary({[packages[1]]: {pass: 0, skip: 1, names: ['TestFixture']}})});
    }
  });
});

test('class diagnostics keep the first three distinct displayed lines across events and CRLF', () => {
  withClassSources(target => {
    assertFixture(target, classFailure([
      '    class_test.go:12: fixture error class: ok\r\nfixture error class: ok\r\n',
      'fixture other class=next\r\nfixture error class: ok\r\n',
      'fixture error class: final\r\nfixture error class: fourth\r\n',
    ], ['fixture error class: ok', 'fixture other class=next', 'fixture error class: final']));
    assertFixture(target, classFailure([
      'fixture error class: outofvocabularyprivate\r\nfixture error class: differentprivate\r\n',
      'fixture other class=next\r\nfixture error class: ok\r\nfixture error class: fourth\r\n',
    ], ['fixture error class: (rejected)', 'fixture other class=next', 'fixture error class: ok']));
  });
});

test('class diagnostics prefer the longest enrolled prefix when formats overlap', () => {
  withClassSources(target => {
    assertFixture(target, classFailure(['fixture error class: extra class: ok\n'],
      ['fixture error class: extra class: ok']));
  }, {testSource: 't.Logf("fixture error class: extra class: %s", value)'});
});

test('class diagnostics stay local to each failed test including nested failures', () => {
  withClassSources(target => {
    const packageName = packages[1];
    const names = ['TestParent', 'TestParent/child'];
    const events = packages.flatMap(name => name === packageName
      ? [event('start', name), event('run', name, names[0]), event('run', name, names[1]),
        event('output', name, names[0], {Output: 'fixture error class: ok\n'}),
        event('output', name, names[1], {Output: 'fixture error class: next\n'}),
        event('fail', name, names[1]), event('fail', name, names[0]), event('fail', name)] : packageEvents(name));
    let output = summary({[packageName]: {pass: 0, fail: 2, failedNames: names}});
    for (const [index, testName] of names.entries()) {
      const why = `why ${packageName} ${testName} :: (unclassified)\n`;
      output = output.replace(why, `${why}class ${packageName} ${testName} :: fixture error class: ${index === 0 ? 'ok' : 'next'}\n`);
    }
    assertFixture(target, {input: stream(events), output, stderr: failureDiagnostic});
  });
});

test('class diagnostics never replace why even when a formatted assertion shares the prefix', () => {
  withClassSources(target => {
    assertFixture(target, classFailure(['fixture error class: ok\n', 'class fixture assertion failed\n'],
      ['fixture error class: ok'], 'class fixture assertion failed'));
    assertFixture(target, classFailure(['fixture error class: ok\n'], ['fixture error class: ok']));
    assertFixture(target, classFailure(['class fixture assertion failed\n', 'fixture error class: ok\n'],
      ['fixture error class: ok'], 'class fixture assertion failed'));
  }, {testSource: 't.Errorf("fixture error class: %s", value)'});
});

test('class diagnostics enroll the real journal repair format and reject an unknown path word', () => {
  const name = 'TestJournalTornTailRepair/operation_done/partial';
  const prefix = 'journal repair error class: ';
  for (const [value, expected] of [
    ['sentinel=deadline_exceeded windows_errno=other path=journal', 'sentinel=deadline_exceeded windows_errno=other path=journal'],
    ['sentinel=deadline_exceeded windows_errno=other path=notasourcewordprivate', '(rejected)'],
  ]) {
    const events = packages.flatMap(packageName => packageName === packages[0]
      ? [event('start', packageName), event('run', packageName, name),
        event('output', packageName, name, {Output: `    journal_recovery_test.go:12: ${prefix}${value}\r\n`}),
        event('fail', packageName, name), event('fail', packageName)] : packageEvents(packageName));
    const output = summary({[packages[0]]: {pass: 0, fail: 1, failedNames: [name]}});
    const why = `why ${packages[0]} ${name} :: (unclassified)\n`;
    assertFixture(script, {input: stream(events),
      output: output.replace(why, `${why}class ${packages[0]} ${name} :: ${prefix}${expected}\n`), stderr: failureDiagnostic});
  }
});

test('only the Windows errno field of a journal repair class admits decimal digits', async () => {
  const pkg = packages[0];
  const name = 'TestJournalTornTailRepair/operation_done/partial';
  for (const [value, accepted, prefix = 'journal repair error class: '] of [
    ['sentinel=other windows_errno=1224 path=journal step=truncate', true],
    ['sentinel=other windows_errno=4294967295 path=other', true],
    ['sentinel=other windows_errno=other path=other step=open_or_identity', true],
    ['sentinel=other windows_errno=0 path=journal', true],
    ['sentinel=other windows_errno=-1 path=journal', false],
    ['sentinel=other windows_errno=33 path=/journal/operations.jsonl', false],
    ['sentinel=other windows_errno=33 path=journal step=32', false],
    ['sentinel=other windows_errno=33 path=journal', false, 'Lifecycle start class: '],
    [`sentinel=${'other,'.repeat(18)}canceled windows_errno=4294967295 path=other`, false],
    ['sentinel=other windows_errno=4294967296 path=other', false],
    ['sentinel=other windows_errno=01234 path=other', false],
    ['sentinel=other windows_errno=33 path=private123', false],
    ['sentinel=other windows_errno=33 path=journal step=private123', false],
    ['sentinel=other windows_errno=33 path=journal windows_errno=1234', false],
  ]) {
    const input = stream([event('start', pkg), event('run', pkg, name),
      event('output', pkg, name, {Output: `    journal_recovery_test.go:12: ${prefix}${value}\r\n`}),
      event('fail', pkg, name), event('fail', pkg)]);
    const result = await checkGoTestJSON([input], [name]);
    assert.deepEqual(result.lines.filter(line => line.startsWith('class ')),
      [`class ${pkg} ${name} :: ${prefix}${accepted ? value : '(rejected)'}`], 'incorrect hosted journal repair class');
  }
});

test('control and launch classes preserve fixed failures and reject unknown words in proof diagnostics', async () => {
  const pkg = packages[0];
  const name = 'TestFixture';
  for (const [file, why, logs] of [
    ['service_supervisor_worker_rollback_test.go', 'could not obtain a settled control observation', [
      ['worker control type class=', 'service_failure'], ['worker control step class=', 'endpoint_record'],
      ['worker control site class=', 'endpoint_read']]],
    ...['not-found', 'access-denied', 'sharing-violation', 'timeout', 'other', 'other at=create-process'].map(kind =>
      ['postgres_launch_windows_test.go', 'direct PostgreSQL fixture did not launch', [['PostgreSQL launch class: ', `step=postgres kind=${kind}`]]]),
    ['lifecycle_integration_test.go', 'readiness deadline lost the live matching identity observed before rollback', [
      ['Lifecycle start class: ', 'step=server_ready kind=timeout']]],
  ]) {
    for (const invalid of [false, true]) {
      const location = `    ${file}:12: `;
      const output = logs.map(([prefix, value]) => prefix + (invalid ? 'unenrolledprivateword' : value));
      const shown = logs.map(([prefix, value]) => prefix + (invalid ? '(rejected)' : value));
      const input = stream([event('start', pkg), event('run', pkg, name), event('output', pkg, name,
        {Output: [...output, why].map(line => location + line + '\r\n').join('')}), event('fail', pkg, name), event('fail', pkg)]);
      const result = await checkGoTestJSON([input], [name], {diagnose: true});
      assert.equal(result.reason, failureDiagnostic.trimEnd());
      assert.deepEqual(result.lines, [`package ${pkg} pass=0 skip=0 fail=1`, `fail ${pkg} ${name}`, `why ${pkg} ${name} :: ${why}`,
        ...shown.map(line => `class ${pkg} ${name} :: ${line}`),
        ...[...shown, why].map(line => `diagnose ${pkg} ${name} :: ${location}${line}`)]);
    }
  }
});

const shutdownClassDiagnostics = [
  {
    name: 'TestWindowsShutdownEscalation/idempotent-ack',
    prefix: 'shutdown handler completion class: ',
    fatal: 'second cancel handler did not complete',
    values: [
      ...['absent', 'one', 'two', 'other', 'unreadable'].map(marker => `marker=${marker} read=none stage=none publish=none`),
      ...['sharing_violation', 'access_denied', 'not_exist', 'other'].map(read => `marker=unreadable read=${read} stage=none publish=none`),
      ...['sharing_violation', 'access_denied', 'not_exist', 'other'].map(publish => `marker=one read=none stage=handler publish=${publish}`),
      'marker=one read=none stage=callback publish=other',
      'marker=one read=none stage=other publish=other',
    ],
  },
  {
    name: 'TestWindowsShutdownParentDeadline',
    prefix: 'shutdown parent deadline class: ',
    fatal: 'parent exhaustion did not raise at the actual shutdown deadline',
    values: [
      ...['deadline', 'ack', 'pipe', 'descriptor', 'incarnation', 'migration', 'force_rights', 'force', 'forced', 'none', 'other']
        .map(outcome => `kind=pass detail=fail context=pass outcome=${outcome}`),
      'kind=fail detail=pass context=pass outcome=deadline',
      'kind=pass detail=pass context=fail outcome=deadline',
      'kind=fail detail=fail context=fail outcome=other',
    ],
  },
  {
    name: 'TestWindowsShutdownParentDeadline',
    prefix: 'shutdown descriptor replay class: ',
    fatal: 'parent exhaustion did not raise at the actual shutdown deadline',
    values: [
      ...['none', 'path', 'tree', 'root', 'service_dir', 'children', 'record', 'open', 'decode']
        .map(descriptor => `descriptor=${descriptor} error=none root=none service=none boot=none match=pass pending=zero scan=none`),
      ...['error', 'root', 'service', 'boot', 'scan'].flatMap(field =>
        ['sharing', 'access', 'missing', 'other'].map(value =>
          'descriptor=none error=none root=none service=none boot=none match=pass pending=zero scan=none'
            .replace(`${field}=none`, `${field}=${value}`))),
      ...['unreadable', 'record', 'boot', 'installation', 'generation']
        .map(match => `descriptor=none error=none root=none service=none boot=none match=${match} pending=zero scan=none`),
      // Decimal digits are spelled separately so the exact count stays within
      // the existing word-only class vocabulary (one,two means twelve).
      ...['zero', 'one', 'two', 'three', 'four', 'five', 'six', 'seven', 'eight', 'nine', 'one,two']
        .map(pending => `descriptor=none error=none root=none service=none boot=none match=pass pending=${pending} scan=none`),
      'descriptor=service_dir error=sharing root=sharing service=sharing boot=sharing match=installation pending=one,two scan=sharing',
    ],
  },
];

function shutdownClassEvents(row, value, action = 'fail') {
  return packages.flatMap(packageName => packageName === packages[0]
    ? [event('start', packageName), event('run', packageName, row.name),
      event('output', packageName, row.name,
        {Output: `    service_shutdown_windows_test.go:12: ${row.prefix}${value}\r\n`}),
      ...(action === 'fail' ? [event('output', packageName, row.name,
        {Output: `    service_shutdown_windows_test.go:13: ${row.fatal}\r\n`})] : []),
      event(action, packageName, row.name), event(action === 'fail' ? 'fail' : 'pass', packageName)]
    : packageEvents(packageName));
}

test('Windows shutdown class diagnostics enroll the real fixture prefixes and preserve fixed failures', async () => {
  for (const row of shutdownClassDiagnostics) {
    for (const value of row.values) {
      const result = await checkGoTestJSON([stream(shutdownClassEvents(row, value))]);
      assert.equal(result.valid, false);
      assert(result.lines.includes(`why ${packages[0]} ${row.name} :: ${row.fatal}`));
      assert.deepEqual(result.lines.filter(line => line.startsWith('class ')),
        [`class ${packages[0]} ${row.name} :: ${row.prefix}${value}`]);
    }
  }
});

test('Windows shutdown class diagnostics reject private values and stay failed-only', async () => {
  for (const row of shutdownClassDiagnostics) {
    for (const value of ['untrustedprivatevalue', 'path=C:\\private', 'error=private-value: details']) {
      const result = await checkGoTestJSON([stream(shutdownClassEvents(row, value))]);
      assert.equal(result.valid, false);
      assert.deepEqual(result.lines.filter(line => line.startsWith('class ')),
        [`class ${packages[0]} ${row.name} :: ${row.prefix}(rejected)`]);
      assert(!result.lines.join('\n').includes(value));
    }
    for (const action of ['pass', 'skip']) {
      const result = await checkGoTestJSON([stream(shutdownClassEvents(row, row.values[0], action))]);
      assert.equal(result.valid, true);
      const counts = action === 'skip' ? {[packages[0]]: {pass: 0, skip: 1, names: [row.name]}} : {};
      assert.equal(`${result.lines.join('\n')}\n`, summary(counts));
    }
  }
});

test('Windows shutdown descriptor replay count preserves the word-only privacy boundary', async () => {
  const row = shutdownClassDiagnostics.find(entry => entry.prefix === 'shutdown descriptor replay class: ');
  for (const pending of ['12', 'one,untrustedprivatevalue', 'C:\\private', 'one,two private-value: details']) {
    const value = `descriptor=none error=none root=none service=none boot=none match=pass pending=${pending} scan=none`;
    const result = await checkGoTestJSON([stream(shutdownClassEvents(row, value))]);
    assert.equal(result.valid, false);
    assert.deepEqual(result.lines.filter(line => line.startsWith('class ')),
      [`class ${packages[0]} ${row.name} :: ${row.prefix}(rejected)`]);
    assert(!result.lines.join('\n').includes(pending));
  }
});

test('why diagnostics accept only exact fixed errors and package-local literal assertions', () => {
  withDiagnosticSources(target => {
    for (const message of ['localcell: fixed private error', 'local_fixture_fixed_cause', 'owner-is-admin-group', 'ace-count', 'assertion with 12 safe digits']) {
      assertFixture(target, outputFailure([`    policy_test.go:123: ${message}\r\n`], message));
    }
    // A fixed helper error may propagate to another package; assertions may not.
    assertFixture(target, outputFailure(['localcell: fixed private error\n'], 'localcell: fixed private error', packages[2]));
    assertFixture(target, outputFailure(['owner-is-admin-group\n'], '(unclassified)', packages[0]));
  });
});

test('why diagnostics suppress unallowlisted, unsafe, interpolated, commented and test-only errors', () => {
  withDiagnosticSources(target => {
    for (const message of ['private-fixture-marker', 'assertion with 123 unsafe digits', 'private/path', 'private\\path',
      'private=marker', 'private: marker', 'private value', 'multiple arguments value', 'concatenated error',
      'comment error', 'quoted error', 'formatted error', 'comment assertion', 'concatenated assertion', 'test-only error',
      'fixed concatenated cause', 'fixed nested cause', 'fixed comment cause', 'fixed quoted cause',
      'fixed cause from wrong file', 'fixed cause from wrong package', 'local_fixture_fixed_cause private-fixture-marker',
      'owner-is-admin-group private-fixture-marker', 'private/path_test.go:12: owner-is-admin-group', 'a'.repeat(64)]) {
      assertFixture(target, outputFailure([`    policy_test.go:12: ${message}\n`]));
    }
  });
});

test('why diagnostics emit at most the first allowlisted output line per failed test', () => {
  withDiagnosticSources(target => {
    assertFixture(target, outputFailure(['private-fixture-marker\n    policy_test.go:12: ace-count\nowner-is-admin-group\n',
      'localcell: fixed private error\n'], 'ace-count'));
  });
});

test('why diagnostics from the actual packages recognize production errors and native assertions', () => {
  assertFixture(script, outputFailure(['    policy_test.go:12: canonical policy was rejected\n'], 'canonical policy was rejected'));
  assertFixture(script, outputFailure(['    fixture_test.go:12: local cell password file is unavailable or not private\n'],
    'local cell password file is unavailable or not private', packages[0]));
  for (const cause of ['local_migration_phase_required', 'local_runtime_login_owns_tables',
    'local_principal_layout_invalid', 'local_principal_provision_refused', 'local_privileged_sessions_present',
    'local_principal_repair_required', 'local_principal_credentials_refused',
    'local_maintenance_fence_active', 'local_update_partial_state', 'local_reinstall_state_unsupported',
    'local_reinstall_identity_mismatch', 'local_reinstall_version_mismatch', 'local_checkpoint_state_unsupported',
    'local_checkpoint_identity_mismatch', 'local_checkpoint_source_unsupported', 'local_checkpoint_storage_insufficient',
    'local_checkpoint_limit_reached', 'local_checkpoint_incomplete', 'local_checkpoint_witness_mismatch',
    'local_checkpoint_copy_failed']) {
    assertFixture(script, outputFailure([`    fixture_test.go:12: ${cause}\n`], cause, packages[0]));
    assertFixture(script, outputFailure([`    fixture_test.go:12: ${cause} private-fixture-marker\n`], '(unclassified)', packages[0]));
  }
});

test('Windows shutdown regression assertions classify every fixed failure without private details', async () => {
  // Independent of source extraction: losing a direct assertion literal must
  // fail this fixture instead of silently returning an unclassified CI reason.
  const cases = [
    ['service_failure_receipt_test.go', 'TestServiceFailureReceiptOnceActualControlPath', [
      'cannot create failure receipt fixture',
      'cannot secure failure receipt fixture',
      'cannot configure failure receipt fixture',
      'cannot prepare failure receipt fixture layout',
      'cannot write failure receipt fixture manifest',
      'failure receipt fixture executable unavailable',
      'cannot prepare failure receipt service',
      'cannot capture receipt',
      'foreground fixture cleanup did not finish',
      'foreground host exited before control request',
      'foreground never became ready',
      'foreground did not stop',
      'failure receipt host did not exit cleanly',
      'failed control stop was not rejected',
      'failed control stop did not preserve shutdown policy',
      'cannot read failure receipt service descriptor',
      'failed control stop did not preserve durable fault and stopped intent',
      'cannot read receipt',
      'one failed control operation did not emit exactly one site receipt',
      'failed control operation lost its inner supervisor_stop site',
    ]],
    ['service_native_deadline_test.go', 'TestServiceRunShutdownSharedDeadline', [
      'shutdown did not create one fresh signal-independent platform budget',
      'cannot read supervisor shutdown budget source',
      'supervisor shutdown budget lost platform cap or independent parent',
      'supervisor shutdown budget mutation did not apply',
      'supervisor shutdown budget contract accepted a broken policy',
    ]],
    ['service_shutdown_windows_test.go', 'TestWindowsNoConsoleShutdown', [
      'no-console probe result unavailable',
      'detached probe unexpectedly had a console',
      'no-console probe launch failed',
      'detached probe unexpectedly attached to parent console',
      'detached AttachConsole probe did not prove ERROR_INVALID_HANDLE',
      'no-console probe exited unexpectedly',
    ]],
    ['service_shutdown_console_contract_test.go', 'TestWindowsNoConsoleProbeSourceContract', [
      'no-console probe source unavailable',
      'no-console probe lost detached parent or exact error proof',
      'no-console probe mutation site changed',
      'no-console probe contract accepted a broken oracle',
      'no-console probe contract rejected CRLF source',
    ]],
  ];
  for (const [file, testName, messages] of cases) {
    for (const message of messages) {
      for (const appended of [false, true]) {
        const input = stream(packages.flatMap(name => name === packages[0]
          ? [event('start', name), event('run', name, testName),
            event('output', name, testName, {Output: `    ${file}:12: ${message}${appended ? ' private-fixture-marker' : ''}\n`}),
            event('output', name, testName, {Output: '    private details are not diagnostics\n'}),
            event('fail', name, testName), event('fail', name)] : packageEvents(name)));
        const result = await checkGoTestJSON([input]);
        assert.equal(result.reason, failureDiagnostic.trimEnd());
        assert(result.lines.includes(`why ${packages[0]} ${testName} :: ${appended ? '(unclassified)' : message}`));
        assert(!result.lines.join('\n').includes('private-fixture-marker'));
      }
    }
  }
});

function lostACKFailure(outputs, reason, genericFatal = true) {
  const parent = 'TestWindowsShutdownEscalation';
  const child = `${parent}/lost`;
  const generic = 'lost ACK with observed exit did not complete safely';
  return {
    input: stream(packages.flatMap(name => name === packages[0]
      ? [event('start', name), event('run', name, parent), event('run', name, child),
        ...[...outputs,
          'shutdown kind=private-lost-ack-sentinel detail=private-lost-ack-sentinel budget=private-lost-ack-sentinel startup=private-lost-ack-sentinel',
          ...(genericFatal ? [generic] : [])]
          .map(Output => event('output', name, child, {Output: `    service_shutdown_windows_test.go:12: ${Output}\n`})),
        event('fail', name, child), event('fail', name, parent), event('fail', name)] : packageEvents(name))),
    output: summary({[packages[0]]: {pass: 0, fail: 2, failedNames: [parent, child],
      why: {[parent]: reason === '(unclassified)' ? reason : `child failed: ${reason}`, [child]: reason}}}),
    stderr: failureDiagnostic,
    status: 1,
  };
}

test('lost ACK final outcomes remain fixed value-free failure reasons', async () => {
  // Independent expected literals: source enrollment must come from the real
  // direct Error calls, including when the unchanged generic Fatal follows.
  const messages = [
    'lost ACK final outcome forced',
    'lost ACK final outcome unknown deadline',
    'lost ACK final outcome unknown ack',
    'lost ACK final outcome unknown incarnation',
    'lost ACK final outcome unknown force',
    'lost ACK final outcome refused incarnation',
    'lost ACK final outcome refused descriptor',
    'lost ACK final outcome refused pipe',
    'lost ACK final outcome refused ack',
    'lost ACK final outcome refused migration',
    'lost ACK final outcome refused force_rights',
    'lost ACK final outcome refused force',
    'lost ACK final outcome unclassified',
  ];
  for (const message of messages) {
    const fixture = lostACKFailure(['irrelevant private-lost-ack-sentinel', message], message);
    const result = await checkGoTestJSON([fixture.input]);
    assert.equal(result.valid, false);
    assert.equal(result.reason, failureDiagnostic.trimEnd());
    assert.equal(`${result.lines.join('\n')}\n`, fixture.output);
    assert(!JSON.stringify(result).includes('private-lost-ack-sentinel'));
    assertFixture(script, fixture);
  }
});

test('lost ACK final outcome rejects unregistered output', async () => {
  for (const output of [
    'lost ACK final outcome refused pipe:',
    'lost ACK final outcome refused pipe private-lost-ack-sentinel',
    'private-lost-ack-sentinel lost ACK final outcome refused pipe',
    'lost ACK final outcome refused pipe=private-lost-ack-sentinel',
    'lost ACK final outcome refused pipe/private-lost-ack-sentinel',
    'lost ACK final outcome refused',
    'lost ACK final outcome unregistered',
    'arbitrary private-lost-ack-sentinel value=private-lost-ack-sentinel',
  ]) {
    for (const genericFatal of [false, true]) {
      const reason = genericFatal ? 'lost ACK with observed exit did not complete safely' : '(unclassified)';
      const fixture = lostACKFailure([output], reason, genericFatal);
      const result = await checkGoTestJSON([fixture.input]);
      assert.equal(result.valid, false);
      assert.equal(result.reason, failureDiagnostic.trimEnd());
      assert.equal(`${result.lines.join('\n')}\n`, fixture.output);
      assert(!JSON.stringify(result).includes('private-lost-ack-sentinel'));
      assertFixture(script, fixture);
    }
  }
});

test('child control and native proof retain each closed transport cause as why', async () => {
  for (const step of ['dial', 'deadline', 'eof', 'response']) {
    const message = `localcell: service_control_unavailable: transport:${step}`;
    for (const testName of ['TestServiceControlChildProcessClient', 'TestNativeServiceLifecycle']) {
      const native = testName === 'TestNativeServiceLifecycle';
      const outputs = [
        `    service_native_diagnostics_test.go:12: ${message}\n`,
        '    service_native_diagnostics_test.go:13: service_control accept=rejected step=peer:sid\n',
      ];
      const failed = [event('start', packages[0]), event('run', packages[0], testName),
        ...outputs.map(Output => event('output', packages[0], testName, {Output})),
        event('fail', packages[0], testName), event('fail', packages[0])];
      const input = native ? failed : [...failed, ...packages.slice(1).flatMap(name => packageEvents(name))];
      const result = await checkGoTestJSON([stream(input)], native ? [testName] : [], {diagnose: native});
      assert.equal(result.valid, false);
      assert.equal(result.reason, failureDiagnostic.trimEnd());
      assert(result.lines.includes(`why ${packages[0]} ${testName} :: ${message}`));
      assert.equal(result.lines.some(line => line.startsWith('diagnose ') && line.includes('step=peer:sid')), native);
    }
  }
});

test('transport why rejects appended private text and unknown transport steps', () => {
  for (const message of ['localcell: service_control_unavailable: transport:unknown',
    'localcell: service_control_unavailable: transport:eof private-marker']) {
    assertFixture(script, outputFailure([`    service_native_diagnostics_test.go:12: ${message}\n`], '(unclassified)', packages[0]));
  }
});

test('unchanged checker retains assertion fallback for dynamic pipe refusal and native diagnose detail', async () => {
  for (const native of [false, true]) {
    const testName = native ? 'TestNativeServiceLifecycle' : 'TestServiceControlChildProcessClient';
    const assertion = native ? 'authenticated native service stop failed' : 'child control action failed: stop';
    const reason = native ? assertion : 'child control action failed';
    const failed = [event('start', packages[0]), event('run', packages[0], testName),
      ...['localcell: service_control_refused: pipe:io', 'service_control accept=rejected step=peer:sid', assertion]
        .map(message => event('output', packages[0], testName, {Output: `    service_native_diagnostics_test.go:12: ${message}\n`})),
      event('fail', packages[0], testName), event('fail', packages[0])];
    const input = native ? failed : [...failed, ...packages.slice(1).flatMap(name => packageEvents(name))];
    const result = await checkGoTestJSON([stream(input)], native ? [testName] : [], {diagnose: native});
    assert(result.lines.includes(`why ${packages[0]} ${testName} :: ${reason}`));
    assert.equal(result.lines.some(line => line.startsWith('diagnose ') && line.includes('service_control_refused: pipe:io')), native);
  }
});

function foregroundHostFailure(output, message) {
  const testName = 'TestWindowsServiceForegroundSubprocessCommands';
  return {
    input: stream(packages.flatMap(name => name === packages[2]
      ? [event('start', name), event('run', name, testName),
        ...output.map(Output => event('output', name, testName, {Output})),
        event('fail', name, testName), event('fail', name)] : packageEvents(name))),
    output: summary({[packages[2]]: {pass: 0, fail: 1, failedNames: [testName], why: {[testName]: message}}}),
    stderr: failureDiagnostic,
  };
}

test('foreground harness first lifecycle error wins before a classified exit fatal without diagnose', () => {
  const message = 'localcell: service_lease_unavailable';
  assertFixture(script, foregroundHostFailure([
    `    service_subprocess_windows_test.go:12: ${message}\n`,
    '    service_subprocess_windows_test.go:13: exit_code=1\n',
    '    service_subprocess_windows_test.go:14: foreground host exited with error before authenticated status after restart\n',
  ], message));
});

test('foreground harness first classified exit fatal wins before a lifecycle error without diagnose', () => {
  const message = 'foreground host exited with error before authenticated status after restart';
  assertFixture(script, foregroundHostFailure([
    `    service_subprocess_windows_test.go:12: ${message}\n`,
    '    service_subprocess_windows_test.go:13: localcell: service_lease_unavailable\n',
  ], message));
});

test('foreground harness classifies every iteration and exit cause without diagnose', () => {
  // Independent contract: collapsing the direct Fatal call sites to the old
  // generic assertion removes these source allowlist entries and fails here.
  for (const iteration of ['on first start', 'after restart']) {
    for (const cause of [
      'foreground command budget expired before authenticated status',
      'foreground synthetic budget expired before authenticated status',
      'foreground host exited with error before authenticated status',
      'foreground host exited cleanly before authenticated status',
      'foreground readiness exceeded synthetic budget',
      'foreground host did not expose authenticated status within allowance',
      'foreground command budget expired during shutdown',
      'foreground synthetic budget expired during shutdown',
      'foreground host exited with error during shutdown',
      'foreground shutdown exceeded synthetic budget',
      'foreground console shutdown exceeded allowance',
    ]) {
      const message = `${cause} ${iteration}`;
      assertFixture(script, foregroundHostFailure([
        '    service_subprocess_windows_test.go:12: exit_code=1\n',
        `    service_subprocess_windows_test.go:13: ${message}\n`,
      ], message));
    }
  }
});

test('formatted concurrent Start failure is classified by its value-free source prefix', () => {
  assertFixture(script, outputFailure([
    '    lifecycle_hermetic_test.go:123: independent concurrent Start did not finish: fixture error\n',
  ], 'independent concurrent Start did not finish', packages[0]));
});

test('a failure sharing only the first eleven source-prefix characters stays unclassified', () => {
  assert.equal('independent'.length, 11);
  assertFixture(script, outputFailure([
    '    lifecycle_hermetic_test.go:123: independent private-fixture-marker\n',
  ], '(unclassified)', packages[0]));
});

// Ordinary output and why classification are value-free; the inherited
// --require … --diagnose proof path masks by pattern and is unchanged.
test('ordinary output and why classification omit formatted values', () => {
  assertFixture(script, outputFailure([
    `    lifecycle_hermetic_test.go:123: independent concurrent Start did not finish: private-fixture-marker ${'a'.repeat(64)} password=private-value\n`,
  ], 'independent concurrent Start did not finish', packages[0]));
});

test('formatted assertion prefixes require at least twelve safe display characters', () => {
  withDiagnosticSources(target => {
    assertFixture(target, outputFailure(['    policy_test.go:12: abcdefghijkl: private-fixture-marker\n'], 'abcdefghijkl'));
    assertFixture(target, outputFailure(['    policy_test.go:12: abcdefghijk: private-fixture-marker\n']));
  });
});

test('formatted prefixes require the complete source prefix and remain package-local', () => {
  withDiagnosticSources(target => {
    assertFixture(target, outputFailure(['    policy_test.go:12: safe formatted assertion: private-fixture-marker\n'], 'safe formatted assertion'));
    assertFixture(target, outputFailure(['    policy_test.go:12: safe formatted: detail: private-fixture-marker\n'], 'safe formatted: detail'));
    assertFixture(target, outputFailure(['    policy_test.go:12: safe formatted assertion without colon private-fixture-marker\n'],
      'safe formatted assertion without colon'));
    for (const message of ['safe formatted assertion private-fixture-marker', 'safe formatted assertion:private-fixture-marker',
      'safe formatted assertion without colony private-fixture-marker']) {
      assertFixture(target, outputFailure([`    policy_test.go:12: ${message}\n`]));
    }
    assertFixture(target, outputFailure(['    policy_test.go:12: safe formatted assertion: private-fixture-marker\n'], '(unclassified)', packages[0]));
  });
});

test('unsafe, commented, quoted, concatenated and nonformat prefixes cannot enroll diagnostics', () => {
  withDiagnosticSources(target => {
    for (const prefix of ['unsafe formatted/path', 'unsafe formatted=value',
      'unsafe formatted 123 digits', 'nonformat method assertion', 'concatenated formatted assertion',
      'comment formatted assertion', 'quoted formatted assertion']) {
      assertFixture(target, outputFailure([`    policy_test.go:12: ${prefix}: private-fixture-marker\n`]));
    }
  });
});

test('hermetic install and startup-barrier failures identify their stage without values', () => {
  for (const prefix of ['synthetic install', 'start ended before owning the startup barrier']) {
    assertFixture(script, outputFailure([`    lifecycle_integration_test.go:12: ${prefix}: private-fixture-marker\n`], prefix, packages[0]));
  }
  const fixed = 'start did not reach the startup barrier within its fixture deadline';
  assertFixture(script, outputFailure([`    lifecycle_integration_test.go:12: ${fixed}\n`], fixed, packages[0]));
});

for (const {name, output, leafReason, ancestorReason} of [
  {
    name: 'classified nested lifecycle failure gives both ancestors the safe child reason',
    output: '    lifecycle_hermetic_test.go:174: start did not reach the startup barrier within its fixture deadline\nprivate-fixture-marker\n',
    leafReason: 'start did not reach the startup barrier within its fixture deadline',
    ancestorReason: 'child failed: start did not reach the startup barrier within its fixture deadline',
  },
  {
    name: 'unclassified nested lifecycle failure leaves both ancestors unclassified',
    output: '    lifecycle_hermetic_test.go:174: private-fixture-marker\n',
    leafReason: '(unclassified)',
    ancestorReason: '(unclassified)',
  },
]) {
  test(name, () => {
    const parent = 'TestHermeticLifecycle';
    const intermediate = `${parent}/ConcurrentStartIndependentRoots`;
    const leaf = `${intermediate}/OverlappingStarts`;
    assertFixture(script, {
      input: stream([
        event('start', packages[0]), ...[parent, intermediate, leaf].map(name => event('run', packages[0], name)),
        event('output', packages[0], leaf, {Output: output}),
        ...[leaf, intermediate, parent].map(name => event('fail', packages[0], name)), event('fail', packages[0]),
      ]),
      args: ['--require', parent],
      output: [
        `package ${packages[0]} pass=0 skip=0 fail=3`,
        `fail ${packages[0]} ${parent}`, `why ${packages[0]} ${parent} :: ${ancestorReason}`,
        `fail ${packages[0]} ${intermediate}`, `why ${packages[0]} ${intermediate} :: ${ancestorReason}`,
        `fail ${packages[0]} ${leaf}`, `why ${packages[0]} ${leaf} :: ${leafReason}`, '',
      ].join('\n'),
      stderr: failureDiagnostic,
    });
  });
}

test('ancestor fallback uses classification event order and preserves direct reasons', () => {
  withDiagnosticSources(target => {
    const parent = 'TestFixture';
    const runFirst = `${parent}/ZRunFirst`;
    const reasonFirst = `${parent}/MReasonFirst`;
    const failFirst = `${parent}/AFailFirst`;
    for (const direct of [false, true]) {
      assertFixture(target, {
        input: stream([
          ...packageEvents(packages[0]), event('start', packages[1]),
          ...[parent, runFirst, reasonFirst, failFirst].map(name => event('run', packages[1], name)),
          event('output', packages[1], reasonFirst, {Output: `safe formatted assertion: private-fixture-marker ${'a'.repeat(64)} password=private-value\n`}),
          event('output', packages[1], runFirst, {Output: 'ace-count\n'}),
          event('output', packages[1], failFirst, {Output: 'owner-is-admin-group\n'}),
          ...(direct ? [event('output', packages[1], parent, {Output: 'localcell: fixed private error\n'})] : []),
          ...[failFirst, runFirst, reasonFirst, parent].map(name => event('fail', packages[1], name)),
          event('fail', packages[1]), ...packageEvents(packages[2]),
        ]),
        output: summary({[packages[1]]: {pass: 0, fail: 4, failedNames: [parent, runFirst, reasonFirst, failFirst], why: {
          [parent]: direct ? 'localcell: fixed private error' : 'child failed: safe formatted assertion',
          [runFirst]: 'ace-count', [reasonFirst]: 'safe formatted assertion', [failFirst]: 'owner-is-admin-group',
        }}}),
        stderr: failureDiagnostic,
      });
    }
  });
});

test('ancestor fallback excludes passing or skipped children, prefix siblings and other packages', () => {
  withDiagnosticSources(target => {
    const parent = 'TestFixture';
    const passed = `${parent}/Passed`;
    const skipped = `${parent}/Skipped`;
    const unclassified = `${parent}/Unclassified`;
    const sibling = `${parent}Sibling/Failed`;
    assertFixture(target, {
      input: stream([
        event('start', packages[0]), event('run', packages[0], unclassified),
        event('output', packages[0], unclassified, {Output: 'localcell: fixed private error\n'}),
        event('fail', packages[0], unclassified), event('fail', packages[0]),
        event('start', packages[1]), event('run', packages[1], parent),
        ...[[passed, 'pass'], [skipped, 'skip'], [sibling, 'fail'], [unclassified, 'fail']].flatMap(([name, action]) => [
          event('run', packages[1], name),
          event('output', packages[1], name, {Output: name === unclassified ? 'private-fixture-marker\n' : 'ace-count\n'}),
          event(action, packages[1], name),
        ]),
        event('fail', packages[1], parent), event('fail', packages[1]), ...packageEvents(packages[2]),
      ]),
      output: summary({
        [packages[0]]: {pass: 0, fail: 1, failedNames: [unclassified], why: {[unclassified]: 'localcell: fixed private error'}},
        [packages[1]]: {pass: 1, skip: 1, fail: 3, names: [skipped], failedNames: [parent, sibling, unclassified], why: {[sibling]: 'ace-count'}},
      }),
      stderr: failureDiagnostic,
    });
  });
});

test('autobuild lifecycle failures classify each formatted assertion without operation or component values', () => {
  for (const prefix of ['harness operation failed', 'harness cleanup witness did not observe the running component',
    'harness process survived removal', 'harness purge failed']) {
    assertFixture(script, outputFailure([`    main_test.go:12: ${prefix}: private-fixture-marker\n`], prefix, packages[2]));
  }
  for (const fixed of ['cannot build lifecycle fixture', 'cannot prepare fixture tool', 'cannot repair harness fixture during cleanup',
    'cannot purge harness fixture during cleanup', 'autobuilt component disappeared after command return',
    'cannot witness synthetic bootstrap custody', 'non-purge removal changed synthetic bootstrap custody',
    'cannot inspect retained harness cell', 'non-purge removal did not retain installation identity and close the journal',
    'purge retained autobuilt components', 'cannot retain harness process cleanup identity',
    'invalid harness process cleanup identity', 'cannot prepare harness cleanup witness', 'cannot create harness cleanup witness',
    'cannot retain harness cleanup witness', 'cannot construct harness cleanup witness', 'cannot verify harness cleanup identity',
    'harness cleanup witness lost its process identity']) {
    assertFixture(script, outputFailure([`    main_test.go:12: ${fixed}\n`], fixed, packages[2]));
  }
});

test('runtime configuration failures retain fixed first-line reasons before formatted details', () => {
  // Independent list: reverting any assertion to a formatted-only failure must
  // lose its source allowlist entry and fail this fixture. Details stay private.
  for (const message of [
    'hosted config changed', 'local not selected', 'unsafe selector diagnostic',
    'loopback refused', 'unsafe listener accepted or disclosed',
    'server listener defaults could not be loaded', 'worker listener defaults could not be loaded',
    'local listener defaults changed', 'dangerous environment baseline could not be loaded',
    'forbidden variable accepted or value disclosed', 'hosted configuration changed',
    'required configuration refusal missing', 'account configuration could not be loaded',
    'account identity must not be normalized',
  ]) {
    assertFixture(script, outputFailure([
      `    config_test.go:12: ${message}\n`,
      '    config_test.go:13: configuration error: private-fixture-marker\n',
    ], message));
  }
});

test('build failures, malformed input, and unexpected package or unsafe test names fail without reflecting values', () => {
  for (const extra of [
    {Action: 'build-fail', ImportPath: 'private-fixture-marker'},
    {Action: 'start', Package: 'private-fixture-marker'},
    {Action: 'private-fixture-marker', Package: packages[0]},
    null, [], 'private-fixture-marker',
  ]) assertFixture(script, {input: stream([passing[0], extra, ...passing.slice(1)]), output: summary()});
  for (const name of ['TestPrivate\nprivate-fixture-marker', `Test${'a'.repeat(64)}`, 42]) {
    for (const action of ['skip', 'fail']) {
      assertFixture(script, {input: stream([passing[0], event('run', packages[0], name),
        event(action, packages[0], name), ...passing.slice(1)]), output: summary()});
    }
  }
  for (const tail of ['{', 'private-fixture-marker\n', '\n']) {
    assertFixture(script, {input: stream(passing) + tail, output: summary()});
  }
});

test('missing packages, package-only skips, duplicate summaries, and unfinished or unordered tests fail closed', () => {
  const name = packages[0];
  const others = packages.slice(1).flatMap(value => packageEvents(value));
  for (const events of [
    [], [event('start', name), event('skip', name)],
    [event('start', name), event('run', name, 'TestFixture'), event('pass', name)],
    [event('start', name), event('pass', name, 'TestFixture'), event('pass', name)],
    [event('run', name, 'TestFixture'), event('pass', name, 'TestFixture'), event('pass', name)],
  ]) assertFixture(script, {input: stream([...events, ...others]), output: summary({[name]: {pass: 0}})});
  assertFixture(script, {input: stream([...passing, event('pass', name)]), output: summary()});
  assertFixture(script, {input: '', output: summary(Object.fromEntries(packages.map(value => [value, {pass: 0}])))});
});

test('an input stream error fails closed without reflecting its message', async () => {
  async function* interrupted() {
    yield stream(passing);
    throw new Error('private-fixture-marker');
  }
  const result = await checkGoTestJSON(interrupted());
  assert.equal(result.valid, false);
  assert.equal(`${result.lines.join('\n')}\n`, summary());
});

const requiredTests = ['TestRealLifecycle', ...[
  'InstallStartRestartRemove', 'TwoCellsAreIndependent', 'InterruptedStartRepair', 'WaitsForReadiness', 'InstallerPrincipals',
  'RetainedReinstall', 'Checkpoint',
].map(name => `TestRealLifecycle/${name}`)];
const requiredArgs = ['--require', requiredTests.join(',')];
const proofEvents = [event('start', packages[0]), event('run', packages[0], requiredTests[0]),
  ...requiredTests.slice(1).flatMap(name => [event('run', packages[0], name), event('pass', packages[0], name)]),
  event('pass', packages[0], requiredTests[0]), event('pass', packages[0])];
const proofSummary = count => `package ${packages[0]} pass=${count} skip=0 fail=0\n`;

test('required-test mode accepts the complete native proof without requiring unrelated unit packages', () => {
  assertFixture(script, {args: requiredArgs, input: stream(proofEvents), output: proofSummary(requiredTests.length), status: 0});
});

for (const required of requiredTests) {
  test(`required-test mode rejects missing ${required}`, () => {
    assertFixture(script, {args: requiredArgs,
      input: stream(proofEvents.filter(value => value.Test !== required)), output: proofSummary(requiredTests.length - 1)});
  });
  test(`required-test mode rejects skipped ${required}`, () => {
    assertFixture(script, {args: requiredArgs,
      input: stream(proofEvents.map(value => value.Test === required && value.Action === 'pass' ? {...value, Action: 'skip'} : value)),
      output: `package ${packages[0]} pass=${requiredTests.length - 1} skip=1 fail=0\nskip ${packages[0]} ${required}\n`});
  });
}

test('required-test mode rejects truncated proof and package skip', () => {
  assertFixture(script, {args: requiredArgs, input: stream(proofEvents).trimEnd(), output: proofSummary(requiredTests.length)});
  for (const Action of ['skip']) {
    assertFixture(script, {args: requiredArgs,
      input: stream([...proofEvents.slice(0, -1), event(Action, packages[0])]), output: proofSummary(requiredTests.length)});
  }
});

test('required-test mode classifies complete failed tests and packages as Go test failures without stream diagnostics', async () => {
  for (const required of [undefined, ...requiredTests]) {
    const events = proofEvents.map(value => value.Action === 'pass' &&
      (value.Test === required || value.Test === undefined) ? {...value, Action: 'fail'} : value);
    const result = await checkGoTestJSON([stream(events)], requiredTests, {diagnose: true});
    assert.equal(result.valid, false);
    assert.equal(result.reason, failureDiagnostic.trimEnd());
    assert.equal(result.lines.some(line => line.startsWith('stream ')), false);
    if (required !== undefined) assert(result.lines.includes(`fail ${packages[0]} ${required}`));
  }
});

test('required-test mode diagnoses missing and skipped requirements as incomplete even with a failed package', async () => {
  for (const action of ['missing', 'skip']) {
    const events = proofEvents.filter(value => action !== 'missing' || value.Test !== requiredTests[1])
      .map(value => value.Action === 'pass' && value.Test === undefined ? {...value, Action: 'fail'}
        : value.Action === 'pass' && value.Test === requiredTests[1] ? {...value, Action: action} : value);
    const result = await checkGoTestJSON([stream(events)], requiredTests, {diagnose: true});
    assert.equal(result.reason, diagnostic.trimEnd());
    assert(result.lines.some(line => line.startsWith('stream ')));
  }
});

test('mutation killed: required failure classified as an incomplete stream', () => {
  const directory = realpathSync(mkdtempSync(join(tmpdir(), 'witself-go-json-failure-')));
  try {
    const source = readFileSync(script, 'utf8');
    const guard = "!['pass', 'fail'].includes(state.tests.get(testName))";
    assert.equal(source.split(guard).length, 2);
    const target = join(directory, 'mutant.mjs');
    writeFileSync(target, source.replace(guard, "state.tests.get(testName) !== 'pass'"));
    const input = stream(proofEvents.map(value => value.Action === 'pass' &&
      (value.Test === requiredTests[1] || value.Test === requiredTests[0] || value.Test === undefined)
      ? {...value, Action: 'fail'} : value));
    const args = [...requiredArgs, '--diagnose'];
    const expected = spawnSync(process.execPath, [script, ...args], {input, encoding: 'utf8'});
    assert.equal(expected.status, 1);
    assert.equal(expected.stderr, failureDiagnostic);
    assert(!expected.stdout.includes('stream records='));
    assert.throws(() => assertFixture(target, {args, input, output: expected.stdout, stderr: expected.stderr}), {code: 'ERR_ASSERTION'});
  } finally {
    rmSync(directory, {recursive: true, force: true});
  }
});

test('required-test mode rejects an additional skipped child even when every named scenario passes', () => {
  const extra = 'TestRealLifecycle/AdditionalScenario';
  assertFixture(script, {args: requiredArgs,
    input: stream([...proofEvents.slice(0, -2), event('run', packages[0], extra), event('skip', packages[0], extra), ...proofEvents.slice(-2)]),
    output: `package ${packages[0]} pass=${requiredTests.length} skip=1 fail=0\nskip ${packages[0]} ${extra}\n`});
});

function diagnosedFailure(outputs, {packageOutput = [], finish = true} = {}) {
  const name = requiredTests[0];
  return [event('start', packages[0]), event('run', packages[0], name),
    ...outputs.map(Output => event('output', packages[0], name, {Output})),
    ...packageOutput.map(Output => event('output', packages[0], undefined, {Output})),
    ...(finish ? [event('fail', packages[0], name), event('fail', packages[0])] : [])];
}

const diagnoseArgs = ['--diagnose', '--require', requiredTests[0]];

test('diagnose emits only failed required tests and repository test assertions or Go FAIL lines', async () => {
  const output = '    lifecycle_proof_test.go:42: cannot start native database\n';
  const events = diagnosedFailure([output, 'raw PostgreSQL output is private\n',
    '    foreign_test.go:42: foreign assertion is private\n',
    '    lifecycle.go:42: production log is private\n',
    '    --- FAIL: TestRealLifecycle (0.25s)\n']);
  const result = await checkGoTestJSON([stream(events)], [requiredTests[0]], {diagnose: true});
  assert.deepEqual(result.lines.filter(line => line.startsWith('diagnose ')), [
    `diagnose ${packages[0]} ${requiredTests[0]} :: ${output.trimEnd()}`,
    `diagnose ${packages[0]} ${requiredTests[0]} ::     --- FAIL: TestRealLifecycle (0.25s)`,
  ]);
  const passed = await checkGoTestJSON([stream(events.map(value => value.Action === 'fail' ? {...value, Action: 'pass'} : value))], [requiredTests[0]], {diagnose: true});
  assert.equal(passed.lines.some(line => line.startsWith('diagnose ')), false);
  const unit = await checkGoTestJSON([stream(events)], [], {diagnose: true});
  assert.equal(unit.lines.some(line => line.startsWith('diagnose ') || line.startsWith('stream ')), false);
  const extra = 'TestRealLifecycle/Unrequired';
  const unrequired = await checkGoTestJSON([stream([
    ...proofEvents.slice(0, -2), event('run', packages[0], extra), event('output', packages[0], extra, {Output: output}),
    event('fail', packages[0], extra), ...proofEvents.slice(-2),
  ])], requiredTests, {diagnose: true});
  assert.equal(unrequired.lines.some(line => line.startsWith('diagnose ')), false);
});

test('diagnose masks credentials before truncating and caps each failed test at 128 lines of two hundred characters', async () => {
  const prefix = '    lifecycle_proof_test.go:42: ';
  const outputs = [
    `${prefix}digest ${'a'.repeat(64)}\n`,
    `${prefix}password=private-password\n`,
    `${prefix}password="private password with spaces"\n`,
    `${prefix}--pwfile="private password path" other text\n`,
    `${prefix}PGPASSWORD=private-environment\n`,
    `${prefix}postgres://private-user:private-secret@127.0.0.1/db\n`,
    `${prefix}private-user:private-secret@127.0.0.1/db\n`,
    `${prefix}postgres://private-user:priv'ate"sec\\ret@127.0.0.1/db\n`,
    `${prefix}private-user:it's-private@127.0.0.1/db\n`,
    `${prefix}${'x '.repeat(80)}${'b'.repeat(64)}\n`,
    `${prefix}${'x '.repeat(125)}\n`,
    ...Array.from({length: 140}, (_, i) => `${prefix}assertion ${i}\n`),
  ];
  const result = await checkGoTestJSON([stream(diagnosedFailure(outputs))], [requiredTests[0]], {diagnose: true});
  const diagnostics = result.lines.filter(line => line.startsWith('diagnose ')).map(line => line.split(' :: ')[1]);
  assert.equal(diagnostics.length, 128);
  assert(diagnostics.every(line => line.length <= 200));
  assert.equal(diagnostics[10].length, 200);
  assert.equal(diagnostics[0], `${prefix}digest [MASKED]`);
  assert.equal(diagnostics[1], `${prefix}password=[MASKED]`);
  assert.equal(diagnostics[2], `${prefix}password=[MASKED]`);
  assert.equal(diagnostics[3], `${prefix}--[MASKED]`);
  assert.equal(diagnostics[4], `${prefix}[MASKED]`);
  assert.equal(diagnostics[5], `${prefix}postgres://[MASKED]@127.0.0.1/db`);
  assert.equal(diagnostics[6], `${prefix}[MASKED]@127.0.0.1/db`);
  assert.equal(diagnostics[7], `${prefix}postgres://[MASKED]@127.0.0.1/db`);
  assert.equal(diagnostics[8], `${prefix}[MASKED]@127.0.0.1/db`);
  assert.equal(diagnostics[9], `${prefix}${'x '.repeat(80)}[MASKED]`);
  assert(!result.lines.join('\n').includes('private-'));
  assert(!/[a-f0-9]{64}/i.test(result.lines.join('\n')));
});

test('diagnose reports the first invalid line masked and bounded with the observed record count', async () => {
  const invalid = `postgres://private-user:private-secret@127.0.0.1 ${'a'.repeat(64)} ${'x '.repeat(100)}`;
  const result = await checkGoTestJSON([stream(proofEvents) + `${invalid}\nsecond-invalid-line\n`], requiredTests, {diagnose: true});
  const detail = result.lines.find(line => line.startsWith('stream '));
  assert.equal(detail, `stream records=${proofEvents.length + 2} :: first offending line: ${`postgres://[MASKED]@127.0.0.1 [MASKED] ${'x '.repeat(100)}`.slice(0, 120)}`);
  assert(!detail.includes('private-'));
  assert(!detail.includes('second-invalid-line'));
  for (const fragment of ['password="private password with spaces"', 'PGPASSWORD=private-value', '--pwfile="private path"']) {
    const rejected = await checkGoTestJSON([stream(proofEvents) + fragment], requiredTests, {diagnose: true});
    assert(!rejected.lines.join('\n').includes('private'));
    assert(rejected.lines.some(line => line.startsWith(`stream records=${proofEvents.length} :: first offending line: `)));
  }
});

for (const [kind, canary] of [
  ['SID', ['S', '1', '5', '21', '7139', '2846', '9025', '1007'].join('-')],
  ['Windows drive path', String.raw`C:\private fixture\host.exe`],
  ['Windows UNC path', String.raw`\\fixture-server\private share\host.exe`],
  ['task namespace', String.raw`\Witself-Cell-privatefixture`],
  ['named pipe', String.raw`\\.\pipe\private-fixture-control`],
  ['base64 run', 'cHJpdmF0ZS1maXh0dXJlLW9ubHktY2FuYXJ5'],
]) {
  test(`diagnose masks ${kind} before and across both truncation boundaries`, async () => {
    for (const boundary of [false, true]) {
      const prefix = '    lifecycle_proof_test.go:42: ';
      const padding = boundary ? ' '.repeat(196 - prefix.length) : '';
      const output = `${prefix}${padding}${canary}\n`;
      const result = await checkGoTestJSON([stream(diagnosedFailure([output]))], [requiredTests[0]], {diagnose: true});
      const detail = result.lines.find(line => line.startsWith('diagnose '))?.split(' :: ')[1];
      assert.equal(detail === `${prefix}${padding}[MASKED]`.slice(0, 200), true,
        'private native diagnostic was not masked before its display boundary');

      const invalidPrefix = 'invalid: ';
      const invalidPadding = boundary ? ' '.repeat(116 - invalidPrefix.length) : '';
      const invalidLine = `${invalidPrefix}${invalidPadding}${canary}`;
      const rejected = await checkGoTestJSON([stream(proofEvents) + `${invalidLine}\n`], requiredTests, {diagnose: true});
      const streamDetail = rejected.lines.find(line => line.startsWith('stream '));
      const expected = `stream records=${proofEvents.length + 1} :: first offending line: ${`${invalidPrefix}${invalidPadding}[MASKED]`.slice(0, 120)}`;
      assert.equal(streamDetail === expected, true,
        'private invalid-stream diagnostic was not masked before its display boundary');
    }
  });
}

test('diagnose masks exactly thirty-two base64 characters and preserves shorter ordinary text', async () => {
  const prefix = '    lifecycle_proof_test.go:42: ';
  for (const length of [31, 32, 33]) {
    const result = await checkGoTestJSON([stream(diagnosedFailure([`${prefix}${'Q'.repeat(length)}\n`]))],
      [requiredTests[0]], {diagnose: true});
    const detail = result.lines.find(line => line.startsWith('diagnose '))?.split(' :: ')[1];
    assert.equal(detail === `${prefix}${length >= 32 ? '[MASKED]' : 'Q'.repeat(length)}`, true,
      'base64 diagnostic mask has the wrong minimum length');
  }
});

for (const [kind, canary, suffix] of [
  ['SID', ['S', '1', '5', '21', '7139', '2846', '9025', '1007'].join('-'), 'x'],
  ['Windows drive path', String.raw`C:\private fixture\host.exe`, ''],
]) {
  test(`diagnose masks concatenated ${kind} before and across both truncation boundaries`, async () => {
    for (const boundary of [false, true]) {
      const prefix = '    lifecycle_proof_test.go:42: ';
      const padding = boundary ? ' '.repeat(195 - prefix.length) : '';
      const output = `${prefix}${padding}x${canary}${suffix}\n`;
      const result = await checkGoTestJSON([stream(diagnosedFailure([output]))], [requiredTests[0]], {diagnose: true});
      const detail = result.lines.find(line => line.startsWith('diagnose '))?.split(' :: ')[1];
      assert.equal(detail === `${prefix}${padding}x[MASKED]${suffix}`.slice(0, 200), true,
        'concatenated private native diagnostic escaped masking');

      const invalidPrefix = 'invalid: ';
      const invalidPadding = boundary ? ' '.repeat(115 - invalidPrefix.length) : '';
      const invalidLine = `${invalidPrefix}${invalidPadding}x${canary}${suffix}`;
      const rejected = await checkGoTestJSON([stream(proofEvents) + `${invalidLine}\n`], requiredTests, {diagnose: true});
      const streamDetail = rejected.lines.find(line => line.startsWith('stream '));
      const expected = `stream records=${proofEvents.length + 1} :: first offending line: ${`${invalidPrefix}${invalidPadding}x[MASKED]${suffix}`.slice(0, 120)}`;
      assert.equal(streamDetail === expected, true,
        'concatenated private invalid-stream diagnostic escaped masking');
    }
  });
}

test('diagnose preserves both forty-line readiness log tails after cause and identity details', async () => {
  for (const component of ['server', 'worker']) {
    const details = [`inner cause: local cell ${component} exited before readiness`,
      `${component} identity before rollback: recorded=true alive=false matches=false exit_observed=true observation_failed=false`,
      ...[component, 'postgres'].flatMap(name => Array.from({length: 40}, (_, i) => `${name} log: line ${i}`))];
    const events = diagnosedFailure(details.map(line => `    lifecycle_diagnostics_test.go:99: ${line}\n`));
    const result = await checkGoTestJSON([stream(events)], [requiredTests[0]], {diagnose: true});
    const diagnostics = result.lines.filter(line => line.startsWith('diagnose '));
    assert.equal(diagnostics.length, 82);
    assert(diagnostics.at(-1).endsWith('postgres log: line 39'));
    assert.equal(result.reason, failureDiagnostic.trimEnd());
    assert.equal(result.lines.some(line => line.startsWith('stream ')), false);
  }
});

test('diagnose explains a stream ending before the package summary and preserves unit output', async () => {
  const input = stream(proofEvents.slice(0, -1));
  const result = await checkGoTestJSON([input], requiredTests, {diagnose: true});
  assert.equal(result.lines.at(-1), `stream records=${proofEvents.length - 1} :: stream ended before the package summary`);
  const normal = await checkGoTestJSON([input], requiredTests);
  assert.deepEqual(normal.lines, result.lines.slice(0, -1));
});

test('timeout panic is classified in both test and package output, including unfinished tests', async () => {
  for (const packageLevel of [false, true]) {
    for (const finish of [false, true]) {
      const panic = 'panic: test timed out after 15m0s\n';
      const events = diagnosedFailure(packageLevel ? [] : [panic], {packageOutput: packageLevel ? [panic] : [], finish});
      const result = await checkGoTestJSON([stream(events)], [requiredTests[0]], {diagnose: true});
      assert(result.lines.includes(`why ${packages[0]} ${requiredTests[0]} :: test timed out`));
      assert(!result.lines.some(line => line.endsWith('(unclassified)')));
      assert(!result.lines.some(line => line.startsWith('diagnose ')));
    }
  }
});

test('input mode reads the named UTF-8 proof file instead of stdin and diagnoses invalid file input', () => {
  const directory = realpathSync(mkdtempSync(join(tmpdir(), 'witself-go-json-input-')));
  try {
    const input = join(directory, 'proof.json');
    writeFileSync(input, stream(proofEvents).replaceAll('\n', '\r\n'));
    assertFixture(script, {args: [...requiredArgs, '--input', input, '--diagnose'], input: 'invalid stdin\n', output: proofSummary(requiredTests.length), status: 0});
    writeFileSync(input, stream(proofEvents.slice(0, -1)));
    assertFixture(script, {args: [...requiredArgs, '--input', input, '--diagnose'], input: '',
      output: `${proofSummary(requiredTests.length)}stream records=${proofEvents.length - 1} :: stream ended before the package summary\n`});
    assertFixture(script, {args: [...requiredArgs, '--input', join(directory, 'private-missing-file'), '--diagnose'], input: '',
      output: 'package ' + packages[0] + ' pass=0 skip=0 fail=0\nstream records=0 :: stream ended before the package summary\n'});
  } finally {
    rmSync(directory, {recursive: true, force: true});
  }
});

test('diagnose and input argument validation fails without reflecting values or enabling unit diagnostics', () => {
  for (const args of [['--diagnose'], ['--input'], ['--input', ''], ['--input', '--diagnose'],
    [...diagnoseArgs, '--diagnose'], [...requiredArgs, '--require', requiredTests[0]], ['--input', 'private-input', '--input', 'private-input']]) {
    assertFixture(script, {args, input: '', output: '', stderr: 'FAIL: invalid Go test checker arguments\n'});
  }
});

for (const mutation of [
  {name: 'diagnostic limit removed', from: 'if (diagnostics.length === 128) break;', to: '',
    outputs: Array.from({length: 129}, (_, i) => `--- FAIL: TestRealLifecycle (${i}s)\n`)},
  {name: 'diagnostic width limit removed', from: '.slice(0, limit);', to: ';',
    outputs: [`--- FAIL: TestRealLifecycle ${'x '.repeat(125)}\n`]},
  {name: 'diagnostic masking removed', from: "return maskedDiagnostic(line.replace(/\\r$/, ''), 200);", to: "return line.replace(/\\r$/, '').slice(0, 200);",
    outputs: [`--- FAIL: TestRealLifecycle ${'a'.repeat(64)}\n`, '--- FAIL: TestRealLifecycle password=private-value\n']},
  {name: 'foreign test assertions accepted', from: 'testFiles.get(packageName)?.has(assertion[1])', to: 'true',
    outputs: ['    foreign_test.go:42: private-value\n']},
  {name: 'timeout classification removed', from: 'state.timedOut.add(name)', to: 'void name',
    outputs: ['panic: test timed out after 15m0s\n']},
]) {
  test(`mutation killed: ${mutation.name}`, () => {
    const directory = realpathSync(mkdtempSync(join(tmpdir(), 'witself-go-json-proof-mutation-')));
    try {
      const source = readFileSync(script, 'utf8');
      assert.equal(source.split(mutation.from).length, 2, 'mutation must target exactly one guard');
      const target = join(directory, 'mutant.mjs');
      writeFileSync(target, source.replace(mutation.from, mutation.to));
      const input = stream(diagnosedFailure(mutation.outputs));
      const expected = spawnSync(process.execPath, [script, ...diagnoseArgs], {input, encoding: 'utf8'});
      assert.equal(expected.status, 1);
      const fixture = {args: diagnoseArgs, input, output: expected.stdout, stderr: expected.stderr};
      assert.throws(() => assertFixture(target, fixture), {code: 'ERR_ASSERTION'});
    } finally {
      rmSync(directory, {recursive: true, force: true});
    }
  });
}

test('required-test mode rejects malformed arguments without reflecting their values', () => {
  for (const args of [['--require'], ['--require', ''], ['--private-fixture-marker'], ['--require', requiredTests.join(','), 'extra']]) {
    assertFixture(script, {args, input: stream(proofEvents), output: '', stderr: 'FAIL: invalid Go test checker arguments\n'});
  }
  for (const names of [['TestPrivate\nprivate-fixture-marker'], [`Test${'a'.repeat(64)}`], ['TestRealLifecycle', 'TestRealLifecycle']]) {
    assertFixture(script, {args: ['--require', names.join(',')], input: stream(proofEvents), output: proofSummary(requiredTests.length)});
  }
});

for (const [name, replacement, events, output] of [
  ['missing required children accepted', 'false', proofEvents.filter(value => value.Test !== requiredTests[1]), proofSummary(requiredTests.length - 1)],
  ['skipped required children accepted', "!['pass', 'fail', 'skip'].includes(state.tests.get(testName))",
    proofEvents.map(value => value.Test === requiredTests[1] && value.Action === 'pass' ? {...value, Action: 'skip'} : value),
    `package ${packages[0]} pass=${requiredTests.length - 1} skip=1 fail=0\nskip ${packages[0]} ${requiredTests[1]}\n`],
]) {
  test(`mutation killed: ${name}`, () => {
    const directory = realpathSync(mkdtempSync(join(tmpdir(), 'witself-go-json-required-')));
    try {
      const source = readFileSync(script, 'utf8');
      const guard = "!['pass', 'fail'].includes(state.tests.get(testName))";
      assert.equal(source.split(guard).length, 2);
      const target = join(directory, 'mutant.mjs');
      writeFileSync(target, source.replace(guard, replacement).replace('state.skip !== 0 ||', ''));
      const fixture = {args: requiredArgs, input: stream(events), output};
      assertFixture(target, {...fixture, status: 0});
      assert.throws(() => assertFixture(target, fixture), {code: 'ERR_ASSERTION'});
    } finally {
      rmSync(directory, {recursive: true, force: true});
    }
  });
}

for (const mutation of [
  {name: 'ignoring a fail action', from: "if (action === 'fail') failed = true;", to: '', fixture: failures[1], changed: {status: 0, stderr: ''}},
  {name: 'accepting zero tests', from: 'if (state.tests.size === 0) invalid = true;', to: '', fixture: failures[2], changed: {status: 0, stderr: ''}},
  {name: 'accepting a truncated stream', from: 'if (pending.length !== 0) invalid = true;', to: '', fixture: failures[4], changed: {status: 0, stderr: ''}},
  {name: 'suppressing fail-name emission', from: "if (action === 'fail') {", to: 'if (false) {', fixture: failures[0],
    changed: {output: summary({[packages[0]]: {pass: 0, fail: 1}})}},
  {name: 'misclassifying a complete failing package as incomplete', from: 'if (!terminalActions.has(state.summary)) invalid = true;',
    to: "if (!['pass', 'skip'].includes(state.summary)) invalid = true;", fixture: completeFailure, changed: {stderr: diagnostic}},
  {name: 'printing an unallowlisted output line', from: 'if (allowlist.get(event.Package)?.has(message)) {', to: 'if (message) {',
    fixture: outputFailure(['private-fixture-marker\n']), changed: {output: outputFailure(['private-fixture-marker\n'], 'private-fixture-marker').output}},
]) {
  test(`mutation killed: ${mutation.name}`, () => {
    // Node resolves the module URL through symlinks; use the same canonical
    // path in argv so the mutant's CLI entrypoint really executes on macOS.
    const directory = realpathSync(mkdtempSync(join(tmpdir(), 'witself-go-json-mutation-')));
    try {
      const source = readFileSync(script, 'utf8');
      assert.equal(source.split(mutation.from).length, 2, 'mutation must target exactly one guard');
      const target = join(directory, 'mutant.mjs');
      writeFileSync(target, source.replace(mutation.from, mutation.to));
      assertFixture(target, {input: stream(passing), output: summary(), status: 0});
      assertFixture(target, {...mutation.fixture, ...mutation.changed});
      assert.throws(() => assertFixture(target, mutation.fixture), {code: 'ERR_ASSERTION'});
    } finally {
      rmSync(directory, {recursive: true, force: true});
    }
  });
}

const storePackage = 'github.com/witwave-ai/witself/internal/store';
const commandPackage = 'github.com/witwave-ai/witself/cmd/witself';
const commandFile = 'local_checkpoint_command_test.go';

test('explicit command package requires a complete non-skipped proof', async () => {
  for (const action of ['pass', 'skip', 'fail']) {
    const input = stream(packageEvents(commandPackage, action));
    const result = await checkGoTestJSON([input], ['TestFixture'], {packageName: commandPackage});
    assert.equal(result.valid, action === 'pass');
    assert.equal(result.reason, action === 'pass' ? null : action === 'fail' ? failureDiagnostic.trimEnd() : diagnostic.trimEnd());
    assert.equal(result.lines[0], `package ${commandPackage} pass=${Number(action === 'pass')} skip=${Number(action === 'skip')} fail=${Number(action === 'fail')}`);
    assertFixture(script, {input, args: ['--package', commandPackage, '--require', 'TestFixture'],
      status: action === 'pass' ? 0 : 1, stderr: result.reason ? `${result.reason}\n` : '', output: `${result.lines.join('\n')}\n`});
  }
});

test('command package names each missing requirement and preserves observed results', () => {
  const proof = stream([
    event('start', commandPackage),
    ...['pass', 'skip', 'fail'].flatMap(action => [
      event('run', commandPackage, `TestFixture/${action}`), event(action, commandPackage, `TestFixture/${action}`),
    ]),
    event('fail', commandPackage),
  ]);
  const requirements = ['TestAbsent', 'TestFixture/pass', 'TestFixture/skip', 'TestFixture/fail', 'TestFixture/absent'];
  assertFixture(script, {input: proof, args: ['--package', commandPackage, '--require', requirements.join(',')],
    output: `package ${commandPackage} pass=1 skip=1 fail=1\nmissing ${commandPackage} TestAbsent\nmissing ${commandPackage} TestFixture/absent\n` +
      `fail ${commandPackage} TestFixture/fail\nwhy ${commandPackage} TestFixture/fail :: (unclassified)\nskip ${commandPackage} TestFixture/skip\n`});
});

test('command package suppresses missing names for malformed requirements', () => {
  for (const malformed of ['TestPrivate\nprivate-fixture-marker', `Test${'a'.repeat(64)}`, 'TestAbsent']) {
    assertFixture(script, {input: stream(packageEvents(commandPackage)),
      args: ['--package', commandPackage, '--require', `TestAbsent,${malformed}`],
      output: `package ${commandPackage} pass=1 skip=0 fail=0\n`});
  }
});

test('command package cannot widen default or native package coverage', async () => {
  const {expectedPackages} = await import('./ci-go-test-json-check.mjs');
  assert.deepEqual(expectedPackages, packages);
  assert(Object.isFrozen(expectedPackages));
  const input = stream(packageEvents(commandPackage));
  for (const required of [[], ['TestFixture']]) {
    const result = await checkGoTestJSON([input], required);
    assert.equal(result.valid, false);
    assertFixture(script, {input, args: required.length ? ['--require', 'TestFixture'] : [],
      status: 1, stderr: diagnostic, output: `${result.lines.join('\n')}\n`});
  }
  for (const events of [passing, packageEvents(storePackage)]) {
    assert.equal((await checkGoTestJSON([stream(events)], ['TestFixture'], {packageName: commandPackage})).valid, false);
  }
});

test('command package rejects absent tests zero tests skipped children truncation and service modes', async () => {
  const proof = packageEvents(commandPackage);
  for (const events of [
    [event('start', commandPackage), event('pass', commandPackage)],
    proof.map(value => value.Test ? {...value, Test: 'TestOther'} : value),
    [...proof.slice(0, 2), event('run', commandPackage, 'TestFixture/child'),
      event('skip', commandPackage, 'TestFixture/child'), ...proof.slice(2)], proof.slice(0, -1),
  ]) {
    const input = stream(events);
    const result = await checkGoTestJSON([input], ['TestFixture'], {packageName: commandPackage});
    assert.equal(result.valid, false);
    assertFixture(script, {input, args: ['--package', commandPackage, '--require', 'TestFixture'],
      status: 1, stderr: diagnostic, output: `${result.lines.join('\n')}\n`});
  }
  assert.equal((await checkGoTestJSON([stream(proof)], [], {packageName: commandPackage})).valid, false);
  for (const args of [[], ['--manager-required', '--require', serviceTest], ['--require', `${serviceTest},service_shutdown_channel`]]) {
    const run = name => spawnSync(process.execPath, [script, '--package', name, ...args], {input: stream(proof), encoding: 'utf8'});
    const actual = run(commandPackage), baseline = run(storePackage);
    assert.equal(actual.status, 1);
    assert.deepEqual([actual.stdout, actual.stderr], [baseline.stdout, baseline.stderr]);
    if (!args.length) assert.deepEqual([actual.stdout, actual.stderr], ['', 'FAIL: invalid Go test checker arguments\n']);
    const result = await checkGoTestJSON([stream(proof)], args.length ? args.at(-1).split(',') : [],
      {packageName: commandPackage, managerRequired: args.includes('--manager-required')});
    assert.equal(result.valid, false);
  }
});

function withCommandSources(callback) {
  withDiagnosticSources(target => {
    const directory = join(target, '..', '..', 'cmd', 'witself');
    const store = join(target, '..', '..', 'internal', 'store');
    mkdirSync(directory, {recursive: true});
    mkdirSync(store, {recursive: true});
    writeFileSync(join(store, 'errors.go'), 'var err = errors.New("store fixed error")');
    writeFileSync(join(directory, 'main.go'), 'var err = errors.New("command production error")');
    writeFileSync(join(directory, 'other_test.go'), 't.Fatal("command fixed assertion"); t.Fatalf("unenrolled fixed prefix: %s", value); t.Logf("unenrolled class: %s", value); _ = "outside"');
    writeFileSync(join(directory, commandFile), 't.Fatal("command fixed assertion"); t.Fatalf("command fixed prefix: %s", value); t.Logf("command class: %s", value); _ = "inside"');
    callback(target, directory);
  });
}

function commandFailure(packageName, output) {
  return stream([event('start', packageName), event('run', packageName, 'TestFixture'),
    event('output', packageName, 'TestFixture', {Output: output}), event('fail', packageName, 'TestFixture'), event('fail', packageName)]);
}

test('command package diagnostics are closed to its enrolled test file', () => {
  withCommandSources((target, directory) => {
    const check = (name, message, why = '(unclassified)', extra = '') => assertFixture(target, {
      input: commandFailure(name, `    ${commandFile}:12: ${message}\n`), status: 1, stderr: failureDiagnostic,
      args: ['--package', name, '--require', 'TestFixture'],
      output: `package ${name} pass=0 skip=0 fail=1\nfail ${name} TestFixture\nwhy ${name} TestFixture :: ${why}\n${extra}`,
    });
    check(commandPackage, 'command fixed assertion', 'command fixed assertion');
    check(commandPackage, 'command fixed prefix: private-marker', 'command fixed prefix');
    check(commandPackage, 'command class: inside', '(unclassified)', `class ${commandPackage} TestFixture :: command class: inside\n`);
    check(commandPackage, 'command class: outside', '(unclassified)', `class ${commandPackage} TestFixture :: command class: (rejected)\n`);
    for (const message of ['command production error', 'localcell: fixed private error', 'store fixed error',
      'unenrolled fixed prefix: private-marker', 'unenrolled class: outside']) check(commandPackage, message);
    for (const name of [packages[0], storePackage]) {
      for (const message of ['command fixed assertion', 'command fixed prefix: private-marker', 'command class: inside']) check(name, message);
    }
    rmSync(join(directory, commandFile));
    check(commandPackage, 'command fixed assertion');
    check(commandPackage, 'command fixed prefix: private-marker');
    check(commandPackage, 'command class: inside');
  });
});

test('command package output stays masked and value-free', () => {
  withCommandSources(target => {
    const values = ['a'.repeat(64), ['reader', 'fixture'].join(':') + '@', '/private/fixture/path'];
    const output = values.map(value => `    ${commandFile}:12: ${value}\n`).join('') + '    other_test.go:12: unenrolled marker\n';
    assertFixture(target, {input: commandFailure(commandPackage, output), status: 1, stderr: failureDiagnostic,
      args: ['--diagnose', '--package', commandPackage, '--require', 'TestFixture'],
      output: `package ${commandPackage} pass=0 skip=0 fail=1\nfail ${commandPackage} TestFixture\nwhy ${commandPackage} TestFixture :: (unclassified)\n` +
        ['[MASKED]', '[MASKED]@', '[MASKED]'].map(value => `diagnose ${commandPackage} TestFixture ::     ${commandFile}:12: ${value}\n`).join('')});
  });
});

for (const [name, row, edits] of [
  ['M1', 'explicit command package requires a complete non-skipped proof', [
    ['[...expectedPackages, storePackage, commandPackage]', '[...expectedPackages, storePackage]']]],
  ['M2', 'command package cannot widen default or native package coverage', [
    ['export const expectedPackages = Object.freeze([', "export const expectedPackages = Object.freeze(['github.com/witwave-ai/witself/cmd/witself',"]]],
  ['M3', 'command package diagnostics are closed to its enrolled test file', [
    ['...(name === commandPackage ? commandErrors : name === storePackage', '...(name === commandPackage ? errors : name === storePackage']]],
  ['M4', 'command package diagnostics are closed to its enrolled test file', [
    ['? commandTestFiles : readdirSync(directory)', "? readdirSync(directory).filter(file => file.endsWith('_test.go')) : readdirSync(directory)"]]],
  ['M5', 'command package diagnostics are closed to its enrolled test file', [
    ['? commandTestFiles : readdirSync(directory)', "? [...commandTestFiles, ...readdirSync(directory).filter(file => file.endsWith('.go') && !file.endsWith('_test.go'))] : readdirSync(directory)"]]],
  ['M6', 'command package rejects absent tests zero tests skipped children truncation and service modes', [
    ['&& requiredTests.length !== 0)', '&& (requiredTests.length !== 0 || packageName === commandPackage))'],
    ["options['--diagnose'] || options['--package'] ||", "options['--diagnose'] || (options['--package'] && options['--package'] !== commandPackage) ||"]]],
]) {
  test(`mutation killed: command package ${name}`, () => {
    withDiagnosticSources(target => {
      let source = readFileSync(target, 'utf8');
      for (const [from, to] of edits) {
        assert.equal(source.split(from).length, 2, `${name} must target exactly one site`);
        source = source.replace(from, to);
      }
      writeFileSync(target, source);
      const suite = join(dirname(target), 'ci-go-test-json-check.test.mjs');
      writeFileSync(suite, readFileSync(fileURLToPath(import.meta.url), 'utf8'));
      const childEnvironment = {...process.env};
      delete childEnvironment.NODE_TEST_CONTEXT;
      const result = spawnSync(process.execPath, ['--test', '--test-name-pattern', `^${row}$`, suite], {encoding: 'utf8', timeout: 30000, env: childEnvironment});
      assert.ifError(result.error);
      assert.equal(result.status, 1, `${name} must fail its named row`);
      assert(result.stdout.includes(row) && result.stdout.includes('ERR_ASSERTION'), `${name} must raise an assertion in its named row`);
    });
  });
}

// The closed list's second entry. Its literal also sits in an unenrolled test
// file and in the production file beside it; each row writes the entry itself.
const adapterFile = 'local_checkpoint_adapter_test.go';
const windowsAdapterFile = 'local_checkpoint_adapter_windows_test.go';
const adapterSource = 't.Fatal("adapter fixed assertion"); t.Fatalf("adapter fixed prefix: %s", value); t.Logf("adapter class: %s", value); _ = "adapted"';
const diagnoseCommand = ['--diagnose', '--package', commandPackage, '--require', 'TestFixture'];

function withAdapterSources(callback) {
  withCommandSources((target, directory) => {
    const other = join(directory, 'other_test.go');
    writeFileSync(other, `${readFileSync(other, 'utf8')}; t.Fatal("adapter fixed assertion")`);
    writeFileSync(join(directory, 'local_checkpoint_adapter.go'), 'var err = errors.New("adapter fixed assertion"); t.Fatal("adapter fixed assertion")');
    callback(target, directory);
  });
}

function commandCheck(target, name, lines, why = '(unclassified)', {file = adapterFile, args = ['--package', name, '--require', 'TestFixture'], extra = ''} = {}) {
  assertFixture(target, {input: commandFailure(name, [lines].flat().map(line => `    ${file}:12: ${line}\n`).join('')),
    args, status: 1, stderr: failureDiagnostic,
    output: `package ${name} pass=0 skip=0 fail=1\nfail ${name} TestFixture\nwhy ${name} TestFixture :: ${why}\n${extra}`});
}

test('command package diagnostics cover the adapter test file', () => {
  withAdapterSources((target, directory) => {
    const [command, adapter, arbitrary] = ['command fixed assertion', 'adapter fixed assertion', 'arbitrary private-marker'];
    // Original file only: the adapter literal in other_test.go and the production file stays unclassified.
    commandCheck(target, commandPackage, command, command, {file: commandFile});
    commandCheck(target, commandPackage, adapter);
    commandCheck(target, commandPackage, arbitrary, undefined, {args: diagnoseCommand});
    writeFileSync(join(directory, adapterFile), adapterSource);
    for (const message of [command, adapter]) commandCheck(target, commandPackage, message, message);
    commandCheck(target, commandPackage, 'adapter fixed prefix: private-marker', 'adapter fixed prefix');
    commandCheck(target, commandPackage, 'adapter class: adapted', undefined, {extra: `class ${commandPackage} TestFixture :: adapter class: adapted\n`});
    commandCheck(target, commandPackage, adapter, adapter, {args: diagnoseCommand,
      extra: `diagnose ${commandPackage} TestFixture ::     ${adapterFile}:12: ${adapter}\n`});
    // Adapter file only, then neither: an absent entry enrolls nothing and licenses no output.
    rmSync(join(directory, commandFile));
    commandCheck(target, commandPackage, adapter, adapter);
    commandCheck(target, commandPackage, command, undefined, {file: commandFile});
    commandCheck(target, commandPackage, arbitrary, undefined, {file: commandFile, args: diagnoseCommand});
    rmSync(join(directory, adapterFile));
    for (const message of [command, adapter]) commandCheck(target, commandPackage, message);
  });
});

test('adapter test file enrollment stays inside the command package', () => {
  withAdapterSources((target, directory) => {
    writeFileSync(join(directory, adapterFile), adapterSource);
    const lines = ['adapter fixed assertion', 'adapter fixed prefix: private-marker', 'adapter class: adapted'];
    commandCheck(target, commandPackage, lines, lines[0], {extra: `class ${commandPackage} TestFixture :: adapter class: adapted\n`});
    for (const name of [...packages, storePackage]) commandCheck(target, name, lines);
    commandCheck(target, packages[0], lines, undefined, {args: ['--require', 'TestFixture']});
    const output = lines.map(line => `    ${adapterFile}:12: ${line}\n`).join('');
    for (const name of packages) assertFixture(target, outputFailure([output], '(unclassified)', name));
    // Default and native modes reject command-package events exactly as the one-entry list did.
    const command = commandFailure(commandPackage, output);
    assertFixture(target, {input: command, output: summary(Object.fromEntries(packages.map(name => [name, {pass: 0}])))});
    assertFixture(target, {input: command, args: ['--require', 'TestFixture'], output: `package ${packages[0]} pass=0 skip=0 fail=0\n`});
  });
});

test('command package classifies fixed Windows checkpoint adapter failures', () => {
  for (const reason of [
    'cannot prepare the witness sharing refusal',
    'cannot hold the witness without read sharing',
  ]) {
    commandCheck(script, commandPackage, reason, reason, {file: windowsAdapterFile});
  }
});

test('command test file list is closed at three entries', () => {
  const declarations = readFileSync(script, 'utf8').match(/^const commandTestFiles = [^\r\n]*/gm);
  assert.deepEqual(declarations, [`const commandTestFiles = Object.freeze(['${commandFile}', '${adapterFile}', '${windowsAdapterFile}']);`]);
  withAdapterSources((target, directory) => {
    const unreviewed = 'local_checkpoint_unreviewed_test.go';
    writeFileSync(join(directory, adapterFile), adapterSource);
    writeFileSync(join(directory, unreviewed), 't.Fatal("unreviewed fixed assertion"); t.Fatalf("unreviewed fixed prefix: %s", value); t.Logf("unreviewed class: %s", value); _ = "unreviewed"');
    for (const message of ['command fixed assertion', 'adapter fixed assertion']) commandCheck(target, commandPackage, message, message);
    commandCheck(target, commandPackage, ['unreviewed fixed assertion', 'unreviewed fixed prefix: private-marker', 'unreviewed class: unreviewed'],
      undefined, {file: unreviewed, args: diagnoseCommand});
  });
});

for (const [name, row, from, to] of [
  ['M1', 'command package diagnostics cover the adapter test file', `, '${adapterFile}'`, ''],
  ['M2', 'command package diagnostics cover the adapter test file', `'${adapterFile}'`, "'local_checkpoint_adapter.go'"],
  ['M3', 'command test file list is closed at three entries', '? commandTestFiles : readdirSync(directory)',
    "? readdirSync(directory).filter(file => file.endsWith('_test.go')) : readdirSync(directory)"],
  ['M4', 'adapter test file enrollment stays inside the command package', 'storeErrors : errors), ...messages',
    'storeErrors : [...errors, ...assertions.get(commandPackage)]), ...messages'],
  ['M5', 'command test file list is closed at three entries', `, '${windowsAdapterFile}'`, ''],
]) {
  test(`mutation killed: adapter enrollment ${name}`, () => {
    withDiagnosticSources(target => {
      const source = readFileSync(target, 'utf8');
      assert.equal(source.split(from).length, 2, `${name} must target exactly one site`);
      writeFileSync(target, source.replace(from, to));
      const suite = join(dirname(target), 'ci-go-test-json-check.test.mjs');
      writeFileSync(suite, readFileSync(fileURLToPath(import.meta.url), 'utf8'));
      const childEnvironment = {...process.env};
      delete childEnvironment.NODE_TEST_CONTEXT;
      const result = spawnSync(process.execPath, ['--test', '--test-name-pattern', `^${row}$`, suite], {encoding: 'utf8', timeout: 30000, env: childEnvironment});
      assert.ifError(result.error);
      assert.equal(result.status, 1, `${name} must fail its named row`);
      assert(result.stdout.includes(row) && result.stdout.includes('ERR_ASSERTION'), `${name} must raise an assertion in its named row`);
    });
  });
}

const principalTest = 'TestSyncPrincipalBypassDenied';

test('explicit store package requires a complete non-skipped principal proof', async () => {
  for (const [action, valid] of [['pass', true], ['skip', false], ['fail', false]]) {
    const input = stream([event('start', storePackage), event('run', storePackage, principalTest),
      event(action, storePackage, principalTest), event(action === 'fail' ? 'fail' : 'pass', storePackage)]);
    const result = await checkGoTestJSON([input], [principalTest], {packageName: storePackage});
    assert.equal(result.valid, valid);
    assert.equal(result.lines[0], `package ${storePackage} pass=${Number(action === 'pass')} skip=${Number(action === 'skip')} fail=${Number(action === 'fail')}`);
    const cli = spawnSync(process.execPath, [script, '--package', storePackage, '--require', principalTest], {input, encoding: 'utf8'});
    assert.equal(cli.status, valid ? 0 : 1);
  }
});

test('store package cannot widen default or native package coverage', async () => {
  const input = stream(packageEvents(storePackage));
  assert.equal((await checkGoTestJSON([input])).valid, false);
  assert.equal((await checkGoTestJSON([input], ['TestFixture'])).valid, false);
  assert.equal((await checkGoTestJSON([stream(passing)], ['TestFixture'], {packageName: storePackage})).valid, false);
});

test('explicit package rejects absent tests zero tests skipped children and unreviewed packages', async () => {
  const options = {packageName: storePackage};
  for (const events of [
    [event('start', storePackage), event('pass', storePackage)],
    packageEvents(storePackage),
    [event('start', storePackage), event('run', storePackage, principalTest),
      event('run', storePackage, `${principalTest}/case`), event('skip', storePackage, `${principalTest}/case`),
      event('pass', storePackage, principalTest), event('pass', storePackage)],
  ]) assert.equal((await checkGoTestJSON([stream(events)], [principalTest], options)).valid, false);
  assert.equal((await checkGoTestJSON([stream(packageEvents(storePackage))], [], options)).valid, false);
  assert.equal((await checkGoTestJSON([], [principalTest], {packageName: 'private-marker'})).valid, false);
  for (const args of [
    ['--package', storePackage],
    ['--package', 'private-marker', '--require', principalTest],
    ['--package', storePackage, '--package', storePackage, '--require', principalTest],
    ['--package', '--require', principalTest],
  ]) {
    const result = spawnSync(process.execPath, [script, ...args], {input: '', encoding: 'utf8'});
    assert.equal(result.status, 1);
    assert.equal(result.stderr, 'FAIL: invalid Go test checker arguments\n');
    assert.equal(result.stdout, '');
  }
});


test('store proof classifies only reviewed cluster-helper fixed assertions', () => {
  withDiagnosticSources(target => {
    const directory = join(target, '..', '..', 'internal', 'testenv');
    mkdirSync(directory, {recursive: true});
    writeFileSync(join(directory, 'disposable_cluster.go'), `package testenv
func DisposableCluster(t testing.TB) {
 t.Fatal("disposable cluster create role failed")
 t.Fatalf("disposable cluster setup failure: %s", privateValue)
 t.Fatalf("private %s", privateValue)
 t.Fatal("disposable cluster bad " + privateValue)
 // t.Fatal("disposable cluster commented assertion")
}
`);
    for (const [output, why] of [
      ['disposable cluster create role failed', 'disposable cluster create role failed'],
      ['disposable cluster setup failure: private-marker', 'disposable cluster setup failure'],
      ['disposable cluster create role failed private-marker', '(unclassified)'],
      ['private private-marker', '(unclassified)'],
      ['disposable cluster bad private-marker', '(unclassified)'],
      ['disposable cluster commented assertion', '(unclassified)'],
    ]) {
      const input = stream([event('start', storePackage), event('run', storePackage, principalTest),
        event('output', storePackage, principalTest, {Output: `    disposable_cluster.go:12: ${output}\n`}),
        event('fail', storePackage, principalTest), event('fail', storePackage)]);
      assertFixture(target, {input, status: 1, stderr: failureDiagnostic,
        args: ['--package', storePackage, '--require', principalTest],
        output: `package ${storePackage} pass=0 skip=0 fail=1\nfail ${storePackage} ${principalTest}\nwhy ${storePackage} ${principalTest} :: ${why}\n`});
    }
    const native = stream([event('start', packages[0]), event('run', packages[0], principalTest),
      event('output', packages[0], principalTest, {Output: '    disposable_cluster.go:12: disposable cluster create role failed\n'}),
      event('fail', packages[0], principalTest), event('fail', packages[0])]);
    assertFixture(target, {input: native, status: 1, stderr: failureDiagnostic, args: ['--require', principalTest],
      output: `package ${packages[0]} pass=0 skip=0 fail=1\nfail ${packages[0]} ${principalTest}\nwhy ${packages[0]} ${principalTest} :: (unclassified)\n`});
  });
});

const restrictedServer = 'github.com/witwave-ai/witself/cmd/witself-server';
const restrictedParent = 'TestUpdateRestrictedProbePostgres';
const restrictedRows = [
  restrictedParent,
  `${restrictedParent}/happy`,
  `${restrictedParent}/wrong_start`,
  `${restrictedParent}/wrong_account`,
  `${restrictedParent}/missing_sync`,
  `${restrictedParent}/under_granted`,
  `${restrictedParent}/expired`,
  `${restrictedParent}/aggregate_resolution`,
  `${restrictedParent}/wrong_marker`,
  `${restrictedParent}/sequence`,
  `${restrictedParent}/type_resolution`,
  `${restrictedParent}/transaction_open`,
  `${restrictedParent}/transaction_failed`,
  `${restrictedParent}/tcp_address`,
  `${restrictedParent}/backend_ended`,
  `${restrictedParent}/channel_closed`,
  `${restrictedParent}/hold_expired`,
  `${restrictedParent}/postmaster_restarted`,
];
const restrictedStreamFailure = 'FAIL: invalid or incomplete restricted server proof';
const restrictedSelectionFailure = 'FAIL: invalid restricted server proof selection';

function restrictedEvents(children = restrictedRows.slice(1)) {
  const row = (action, name, extra) => event(action, restrictedServer, name, extra);
  return [
    {Action: 'build-output', ImportPath: restrictedServer, Output: 'synthetic build notice\n'},
    row('start'), row('run', restrictedParent),
    ...children.flatMap(name => [row('run', name), row('pass', name)]),
    row('pass', restrictedParent), row('output', undefined, {Output: 'synthetic package output\n'}), row('pass'),
  ];
}

function restrictedAPI(input, required = restrictedRows, options = {}) {
  return checkGoTestJSON([input], required, {packageName: restrictedServer, ...options});
}

function restrictedCLI(input, args = ['--require', restrictedRows.join(',')], selection = ['--package', restrictedServer]) {
  const result = spawnSync(process.execPath, [script, ...selection, ...args], {input, encoding: 'utf8', timeout: 10_000});
  assert.ifError(result.error);
  return {status: result.status, stdout: result.stdout, stderr: result.stderr};
}

async function assertRestrictedStreamFailure(input, label, diagnose = false) {
  assert.deepEqual(await restrictedAPI(input, restrictedRows, {diagnose}), {
    valid: false, lines: [], reason: restrictedStreamFailure,
  }, label);
  const args = ['--require', restrictedRows.join(','), ...(diagnose ? ['--diagnose'] : [])];
  assert.deepEqual(restrictedCLI(input, args), {status: 1, stdout: '\n', stderr: `${restrictedStreamFailure}\n`}, label);
}

test('restricted server explicit proof accepts exactly the enrolled results', async () => {
  const children = restrictedRows.slice(1);
  for (const order of [children, [...children].reverse()]) {
    const events = restrictedEvents(order);
    const [child] = order;
    const position = events.findIndex(row => row.Action === 'pass' && row.Test === child);
    events.splice(position, 0,
      event('pause', restrictedServer, child), event('cont', restrictedServer, child),
      event('output', restrictedServer, child, {Output: 'synthetic test output\n'}),
    );
    const input = stream(events);
    for (const required of [restrictedRows, [...restrictedRows].reverse()]) {
      assert.deepEqual(await restrictedAPI(input, required), {valid: true, lines: ['PASS: restricted server proof'], reason: null});
      assert.deepEqual(restrictedCLI(input, ['--require', required.join(',')]), {status: 0, stdout: 'PASS: restricted server proof\n', stderr: ''});
    }
    const split = input.indexOf('\n') - 1;
    assert.equal((await checkGoTestJSON([input.slice(0, split), input.slice(split)], restrictedRows, {packageName: restrictedServer})).valid, true);
  }
});

test('restricted server proof refuses incomplete or unexpected results', async () => {
  const events = restrictedEvents();
  for (const name of restrictedRows) {
    await assertRestrictedStreamFailure(stream(events.filter(row => row.Test !== name)), `missing ${name}`);
  }
  const name = restrictedRows[1];
  const find = (action, test) => events.find(row => row.Action === action && row.Test === test);
  const parentRun = find('run', restrictedParent);
  const parentPass = find('pass', restrictedParent);
  const childRun = find('run', name);
  const childPass = find('pass', name);
  const lastChildPass = find('pass', restrictedRows.at(-1));
  const insertBefore = (records, anchor, ...rows) => records.flatMap(row => row === anchor ? [...rows, row] : [row]);
  const moveBefore = (row, anchor) => insertBefore(events.filter(record => record !== row), anchor, row);
  const pause = event('pause', restrictedServer, name);
  const sortedRecords = rows => rows.map(row => JSON.stringify(row)).sort();
  for (const [label, rows, added = []] of [
    ['child runs before parent', moveBefore(childRun, parentRun)],
    ['flat parent result before children', moveBefore(parentPass, childRun)],
    ['parent passes with a live child', moveBefore(parentPass, lastChildPass)],
    ['paused child passes without continuation', insertBefore(events, childPass, pause), [pause]],
  ]) {
    assert.notDeepEqual(rows, events, label);
    assert.deepEqual(sortedRecords(rows), sortedRecords([...events, ...added]), label);
    await assertRestrictedStreamFailure(stream(rows), label, true);
  }

  const changeResult = (Action, test) => events.map(row => row.Action === 'pass' && row.Test === test ? {...row, Action} : row);
  const extra = test => [event('run', restrictedServer, test), event('pass', restrictedServer, test)];
  for (const [label, rows] of [
    ['skipped child', changeResult('skip', name)],
    ['failed child', changeResult('fail', name)],
    ['skipped parent', changeResult('skip', restrictedParent)],
    ['failed parent', changeResult('fail', restrictedParent)],
    ['skipped package', changeResult('skip')],
    ['failed package', changeResult('fail')],
    ['unexpected child', insertBefore(events, parentPass, ...extra(`${restrictedParent}/extra`))],
    ['unexpected parent', insertBefore(events, parentPass, ...extra('TestExtra'))],
    ['repeated registration', insertBefore(events, parentPass, ...extra(name))],
    ['repeated package completion', [...events, events.at(-1)]],
    ['repeated package start', [events[1], ...events.slice(1)]],
    ['absent package completion', events.slice(0, -1)],
    ['wrong package', events.map(row => row.Package === restrictedServer ? {...row, Package: commandPackage} : row)],
    ['mixed packages', events.map(row => row.Test === name ? {...row, Package: commandPackage} : row)],
    ['zero results', [event('start', restrictedServer), event('pass', restrictedServer)]],
    ['build failure', [{Action: 'build-fail', ImportPath: restrictedServer}, ...events]],
  ]) await assertRestrictedStreamFailure(stream(rows), label);
  await assertRestrictedStreamFailure('', 'empty input');
  await assertRestrictedStreamFailure(stream(events).slice(0, -1), 'missing final newline');
  await assertRestrictedStreamFailure(stream(events).slice(0, -7), 'truncated package record');
});

test('restricted server proof rejects incompatible selection and preserves defaults', async () => {
  const input = stream(restrictedEvents());
  const invalidArguments = {status: 1, stdout: '', stderr: 'FAIL: invalid Go test checker arguments\n'};
  for (const [required, options, flags] of [
    [[], {}, []],
    [[restrictedParent], {}, []],
    [restrictedRows.slice(1), {}, []],
    [[...restrictedRows.slice(0, -1), restrictedParent], {}, []],
    [[...restrictedRows, 'TestExtra'], {}, []],
    [[...restrictedRows.slice(0, -1), 'invalid name'], {}, []],
    [[...restrictedRows, 'service_shutdown_channel'], {}, []],
    [restrictedRows, {managerRequired: true}, ['--manager-required']],
  ]) {
    assert.deepEqual(await restrictedAPI(input, required, options), {valid: false, lines: [], reason: restrictedSelectionFailure});
    const args = required.length ? ['--require', required.join(','), ...flags] : flags;
    assert.deepEqual(restrictedCLI(input, args), invalidArguments);
  }
  assert.deepEqual(restrictedCLI(input, ['--require', restrictedRows.join(','), '--standalone-restart']), invalidArguments);
  assert.deepEqual(restrictedCLI(input, ['--require', restrictedRows.join(',')], ['--package', 'invalid-fixture']), invalidArguments);
  for (const [events, required] of [[passing, []], [packageEvents(packages[0]), ['TestFixture']]]) {
    const defaultInput = stream(events);
    const args = required.length ? ['--require', required.join(',')] : [];
    assert.equal((await checkGoTestJSON([defaultInput], required)).valid, true);
    assert.equal(restrictedCLI(defaultInput, args, []).status, 0);
    assert.equal((await checkGoTestJSON([input], required)).valid, false);
    assert.equal(restrictedCLI(input, args, []).status, 1);
  }
  assertRestartResult(stream(restartEvents()));
});

test('restricted server diagnostics remain fixed', async () => {
  const inert = 'SyntheticPrivateFixtureText';
  const records = restrictedEvents();
  records.splice(-1, 0, event('output', restrictedServer, undefined, {Output: inert}));
  const input = stream(records);
  assert.deepEqual(await restrictedAPI(input, restrictedRows, {diagnose: true}), {
    valid: true, lines: ['PASS: restricted server proof'], reason: null,
  });
  const args = ['--require', restrictedRows.join(','), '--diagnose'];
  assert.deepEqual(restrictedCLI(input, args), {status: 0, stdout: 'PASS: restricted server proof\n', stderr: ''});
  const parentPass = records.findIndex(row => row.Action === 'pass' && row.Test === restrictedParent);
  const unknown = stream([...records.slice(0, parentPass), event('run', restrictedServer, `Test${inert}`), ...records.slice(parentPass)]);
  const malformedOutput = stream([...records.slice(0, -1), event('output', restrictedServer, undefined, {Output: {inert}}), records.at(-1)]);
  const failed = records.flatMap(row => row.Action === 'pass' && row.Test === restrictedParent ? [
    event('output', restrictedServer, restrictedParent, {Output: `    restricted_probe_test.go:1: ${inert}\n`}),
    {...row, Action: 'fail'},
  ] : [row]);
  for (const [label, malformed] of [
    ['bad record', `${input}${inert}\n`],
    ['pending text', `${input}${inert}`],
    ['unknown test name', unknown],
    ['malformed output field', malformedOutput],
    ['wrong package name', stream([event('start', inert)])],
    ['failed test with assertion-shaped output', stream(failed)],
  ]) await assertRestrictedStreamFailure(malformed, label, true);
  assert.deepEqual(await restrictedAPI(input, [...restrictedRows, `Test${inert}`], {diagnose: true}), {
    valid: false, lines: [], reason: restrictedSelectionFailure,
  });
  assert.deepEqual(restrictedCLI(input, ['--diagnose', '--require', `${restrictedRows.join(',')},Test${inert}`]),
    {status: 1, stdout: '', stderr: 'FAIL: invalid Go test checker arguments\n'});
});

const wholePaths = ['./cmd/witself', './internal/local'];
const [wholeCommand, wholeLocal] = wholePaths.map(path => path.replace('.', 'github.com/witwave-ai/witself'));
const freeName = 'TestPaths/C:\\Program_Files/"a|b"';
const wholeEvents = [
  event('start', wholeCommand), event('run', wholeCommand, 'TestPaths'), event('run', wholeCommand, freeName),
  event('output', wholeCommand, freeName, {Output: 'not shown\n'}),
  event('pass', wholeCommand, freeName), event('pass', wholeCommand, 'TestPaths'), event('pass', wholeCommand, undefined, {Elapsed: 61.4}),
  event('start', wholeLocal), event('run', wholeLocal, 'TestRequired'), event('pass', wholeLocal, 'TestRequired'),
  event('run', wholeLocal, 'TestOther'), event('skip', wholeLocal, 'TestOther'),
  event('run', wholeLocal, 'TestMore'), event('pass', wholeLocal, 'TestMore'), event('pass', wholeLocal, undefined, {Elapsed: 2}),
];
const wholeFailure = 'FAIL: a package or a required test did not pass';

test('whole packages pass with free test names, and skipped tests are listed', async () => {
  const input = stream(wholeEvents);
  const lines = [
    `ok ${wholeCommand} pass pass=2 skip=0 fail=0 61s`,
    `ok ${wholeLocal} pass pass=2 skip=1 fail=0 2s`,
    `skip ${wholeLocal} TestOther`,
    'required TestRequired pass',
  ];
  assert.deepEqual(await checkWholePackagesJSON([input.slice(0, 99), input.slice(99)], wholePaths, ['TestRequired']),
    {valid: true, lines, reason: null});
  const run = (args, text = input) => {
    const {status, stdout, stderr} = spawnSync(process.execPath, [script, ...args], {input: text, encoding: 'utf8', timeout: 10_000});
    return {status, stdout, stderr};
  };
  const whole = ['--whole', wholePaths.join(','), '--require', 'TestRequired'];
  assert.deepEqual(run(whole), {status: 0, stdout: `${lines.join('\n')}\n`, stderr: ''});
  const cut = run(whole, stream(wholeEvents.slice(0, -1)));
  assert.deepEqual([cut.status, cut.stderr], [1, `${wholeFailure}\n`]);
  assert.deepEqual(run([...whole, '--diagnose']), {status: 1, stdout: '', stderr: 'FAIL: invalid Go test checker arguments\n'});
  assert.equal((await checkGoTestJSON([input], ['TestPaths'], {packageName: wholeCommand})).valid, false, 'the other modes keep their rules');
});

const wholeWithout = (...gone) => wholeEvents.filter(row => !gone.includes(row));
const wholeChanged = (index, change) => wholeEvents.map((row, at) => at === index ? {...row, ...change} : row);
for (const [name, input, expected] of [
  ['a package that is missing', stream(wholeEvents.slice(0, 7)), `FAIL ${wholeLocal} missing pass=0 skip=0 fail=0 0s`],
  ['a package that did not end', stream(wholeEvents.slice(0, -1)), `FAIL ${wholeLocal} missing pass=2 skip=1 fail=0 0s`],
  ['a package that failed', stream(wholeChanged(6, {Action: 'fail'})), `FAIL ${wholeCommand} fail pass=2 skip=0 fail=0 61s`],
  ['a package without test files', stream([...wholeEvents.slice(7), event('start', wholeCommand), event('skip', wholeCommand, undefined, {Elapsed: 0})]),
    `FAIL ${wholeCommand} skip pass=0 skip=0 fail=0 0s`],
  ['a package that ran no test', stream([...wholeEvents.slice(7), event('start', wholeCommand), event('pass', wholeCommand, undefined, {Elapsed: 0})]),
    `FAIL ${wholeCommand} pass pass=0 skip=0 fail=0 0s`],
  ['a package that nobody named', stream([...wholeEvents, event('pass', 'example.com/other', undefined, {Elapsed: 0})]),
    '| {"Action":"pass","Package":"example.com/other","Elapsed":0}'],
  ['a line that is no event', `${stream(wholeEvents)}::error::broken\n`, '| ::error::broken'],
  ['a last line that is cut off', `${stream(wholeEvents)}{"Action":`, '| {"Action":'],
  ['a required test that is missing', stream(wholeWithout(wholeEvents[8], wholeEvents[9])), 'required TestRequired missing'],
  ['a required test that was skipped', stream(wholeChanged(9, {Action: 'skip'})), 'required TestRequired skip'],
  ['a required test that failed', stream(wholeChanged(9, {Action: 'fail'})), 'required TestRequired fail'],
  ['a required test that did not end', stream(wholeWithout(wholeEvents[9])), 'required TestRequired unfinished'],
]) test(`whole packages refuse ${name}`, async () => {
  const result = await checkWholePackagesJSON([input], wholePaths, ['TestRequired']);
  assert.deepEqual([result.valid, result.reason], [false, wholeFailure]);
  assert(result.lines.includes(expected), result.lines.join('\n'));
});

test('whole packages show what failed tests, stopped tests, packages and builds printed', async () => {
  const printed = (test, Output) => event('output', wholeLocal, test, {Output});
  const {lines} = await checkWholePackagesJSON([stream([
    event('build-output', undefined, undefined, {ImportPath: wholeCommand, Output: 'main.go:1:1: does not build\n'}),
    event('start', wholeLocal), event('run', wholeLocal, 'TestRed'), printed('TestRed', '::add-mask::'), printed('TestRed', 'x\r\n::error::y\n'),
    event('fail', wholeLocal, 'TestRed'), event('run', wholeLocal, 'TestHangs'), printed('TestHangs', 'panic: test timed out after 20m0s\n'),
    printed(undefined, 'exit status 2\n'), event('fail', wholeLocal, undefined, {Elapsed: 1200}),
  ])], wholePaths);
  assert.deepEqual(lines, [
    `FAIL ${wholeCommand} missing pass=0 skip=0 fail=0 0s`,
    `FAIL ${wholeLocal} fail pass=0 skip=0 fail=1 1200s`,
    `fail ${wholeLocal} TestRed`, '| ::add-mask::x\n| ::error::y',
    `unfinished ${wholeLocal} TestHangs`, '| panic: test timed out after 20m0s',
    '| exit status 2', '| main.go:1:1: does not build',
  ]);
});

const restartPackage = 'github.com/witwave-ai/witself/cmd/witself-server';
const restartTest = 'TestStandaloneDataProcessRestart';
const restartChildren = ['transcript-fact', 'memory-delete', 'narrowed-visibility'].map(child => `${restartTest}/${child}`);
const restartReceipt = "restart owner receipt: two authenticated generations, two acknowledged exits, transcript/fact/memory continuity and store counts";

function restartEvents(location = 96, newline = '\n') {
  return [
    event('start', restartPackage),
    event('run', restartPackage, restartTest),
    ...restartChildren.flatMap(child => [
      event('run', restartPackage, child),
      event('output', restartPackage, child, {Output: `=== RUN   ${child}${newline}`}),
      event('pass', restartPackage, child),
    ]),
    event('output', restartPackage, restartTest, {Output: `    standalone_data_restart_test.go:${location}: ${restartReceipt}${newline}`}),
    event('pass', restartPackage, restartTest),
    event('pass', restartPackage),
  ];
}

function restartReceiptIndex(events) {
  return events.findIndex(record => record.Action === 'output' && record.Test === restartTest);
}

function assertRestartResult(input, reason = null, args = ['--standalone-restart']) {
  const result = spawnSync(process.execPath, [script, ...args], {input, encoding: 'utf8', timeout: 10000});
  assert.equal(result.status, reason === null ? 0 : 1, reason ?? 'complete restart proof');
  assert(result.stderr === '', 'standalone checker must keep stderr private');
  const expected = reason === null ? 'PASS: standalone restart proof\n' : `FAIL: standalone restart proof (${reason})\n`;
  assert(result.stdout === expected, reason ?? 'fixed standalone success summary');
}

function assertRestartRejections(cases) {
  const baseline = restartEvents();
  for (const [reason, change] of cases) {
    assertRestartResult(stream(baseline));
    const fixture = structuredClone(baseline);
    const changedInput = change(fixture, restartReceiptIndex(fixture));
    assertRestartResult(changedInput ?? stream(fixture), reason);
    assertRestartResult(stream(baseline));
  }
}

test('standalone restart accepts the complete receipt across line endings and source moves', () => {
  assertRestartResult(stream(restartEvents()));
  assertRestartResult(stream(restartEvents(204)));
  assertRestartResult(stream(restartEvents(381, '\r\n')).replaceAll('\n', '\r\n'));
  const build = {Action: 'build-output', ImportPath: restartPackage, Output: 'synthetic build notice\n'};
  assertRestartResult(stream([build, ...restartEvents()]));
});

test('standalone restart rejects missing duplicate early and foreign receipts', () => {
  assertRestartRejections([
    ['missing receipt', (events, receipt) => { events.splice(receipt, 1); }],
    ['duplicate receipt', (events, receipt) => { events.splice(receipt, 0, {...events[receipt]}); }],
    ['early receipt', (events, receipt) => { events.splice(2, 0, ...events.splice(receipt, 1)); }],
    ['early receipt', (events, receipt) => { events.splice(receipt - 1, 0, ...events.splice(receipt, 1)); }],
    ['misplaced receipt', (events, receipt) => { delete events[receipt].Test; }],
    ['misplaced receipt', (events, receipt) => { events[receipt].Test = restartChildren[0]; }],
    ['misplaced receipt', (events, receipt) => { events.splice(receipt + 1, 0, ...events.splice(receipt, 1)); }],
    ['unexpected test', (events, receipt) => { events[receipt].Test = 'TestSibling'; }],
    ['unexpected package', (events, receipt) => { events[receipt].Package = packages[0]; }],
    ['malformed receipt', (events, receipt) => { events[receipt].Output = `${restartReceipt}\n`; }],
    ['malformed receipt', (events, receipt) => { events[receipt].Output = events[receipt].Output.replace(restartReceipt, `prefix ${restartReceipt}`); }],
    ['malformed receipt', (events, receipt) => { events[receipt].Output = events[receipt].Output.replace(restartReceipt, `${restartReceipt} suffix`); }],
    ['malformed receipt', (events, receipt) => { events[receipt].Output += 'second line\n'; }],
    ['malformed receipt', (events, receipt) => { events[receipt].Output = events[receipt].Output.replace('standalone_data_restart_test.go', 'unrelated_test.go'); }],
  ]);
});

test('standalone restart rejects incomplete failed skipped and extra lifecycles', () => {
  const rejectedTerminals = [
    ['fail', 'test failed'],
    ['skip', 'test skipped'],
  ].flatMap(([action, reason]) => [4, -2, -1].map(index => [reason, events => { events.at(index).Action = action; }]));
  assertRestartRejections([
    ['incomplete lifecycle', events => { events.pop(); }],
    ['invalid stream', events => stream(events).slice(0, -1)],
    ['invalid stream', events => stream(events) + '{'],
    ['invalid stream', events => stream(events) + 'null\n'],
    ['invalid stream', events => stream(events) + '{' + '\n'],
    ['invalid stream', events => { delete events[3].Output; }],
    ['build failed', events => { events.unshift({Action: 'build-fail', ImportPath: restartPackage}); }],
    ...rejectedTerminals,
    ['unexpected lifecycle', events => { events.splice(0, 1); }],
    ['unexpected lifecycle', events => { events.splice(1, 1); }],
    ['unexpected lifecycle', events => { events.splice(1, 0, {...events[0]}); }],
    ['unexpected lifecycle', events => { events.splice(2, 0, {...events[1]}); }],
    ['unexpected lifecycle', events => { events.splice(4, 1); }],
    ['unexpected lifecycle', events => { [events[2], events[4]] = [events[4], events[2]]; }],
    ['unexpected lifecycle', events => { events.splice(5, 0, {...events[2]}); }],
    ['unexpected lifecycle', events => { events.splice(5, 0, {...events[4]}); }],
    ['unexpected lifecycle', events => { [events[events.length - 1], events[events.length - 2]] = events.slice(-2); }],
    ['unexpected lifecycle', events => { events.push({...events.at(-1)}); }],
    ['unexpected test', events => { events[2].Test = `${restartTest}/extra`; }],
    ['unexpected package', events => { events.unshift(event('start', packages[0])); }],
  ]);
});

test('standalone restart preserves existing modes and suppresses raw diagnostics', () => {
  assertFixture(script, {input: stream(passing), output: summary(), status: 0});
  assertFixture(script, {args: serviceReceiptArgs, status: 0,
    input: stream(serviceReceiptEvents(serviceReceipts.map(line => `${line}\n`))),
    output: serviceReceiptSummary(serviceReceipts)});
  assertRestartRejections([
    ['invalid stream', events => 'private synthetic compiler detail\n' + stream(events)],
    ['unexpected package', events => { events[0].Package = 'private-synthetic-foreign-package'; }],
    ['unexpected test', events => { events[1].Test = 'TestPrivateSyntheticInput'; }],
    ['test failed', events => { events.at(-1).Action = 'fail'; events.at(-1).Output = 'private synthetic diagnostic'; }],
  ]);

  const input = stream(restartEvents());
  for (const flag of ['--diagnose', '--manager-required', '--package', '--require', '--standalone-restart', '--pg16-stage-measure']) {
    assertRestartResult(input);
    const argument = flag === '--package' ? [packages[0]] : flag === '--require' ? [restartTest] : [];
    const result = spawnSync(process.execPath, [script, '--standalone-restart', flag, ...argument],
      {input, encoding: 'utf8', timeout: 10000});
    assert.equal(result.status, 1, 'standalone mode must reject combined and repeated flags');
    assert(result.stdout === '' && result.stderr === 'FAIL: invalid Go test checker arguments\n' && !result.stderr.includes(restartReceipt),
      'standalone argument failure must keep input private');
    assertRestartResult(input);
  }
});

const pg16Mode = '--pg16-stage-measure';
const pg16Package = 'github.com/witwave-ai/witself/tools/internal/pgstage';
const pg16Parent = 'TestPostgres16StageMeasure';
const pg16Time = '2026-01-02T03:04:05.000Z';
const pg16Pass = 'PASS: pg16 stage measure proof\n';
const pg16Private = 'private synthetic text';
const pg16ArgumentError = 'FAIL: invalid Go test checker arguments\n';
const pg16Index = {start: 0, run: 1, receipt: 3, testPass: 5, packageOutput: 6, packagePass: 8};

function pg16Payload({members = 1, u = 1, c = 100, placeholder, lower = 164, upper = 173,
  decision = 'continue'} = {}) {
  return `pg16_stage_measure members=${members} u=${u} c=${c} placeholder=${placeholder ?? upper} ` +
    `lower=${lower} upper=${upper} decision=${decision}`;
}

function pg16Events(payload = pg16Payload(), {file = 'stage_measure_test.go', line = 96, newline = '\n'} = {}) {
  const output = (name, text) => event('output', pg16Package, name, {Time: pg16Time, Output: text + newline});
  return [
    event('start', pg16Package, undefined, {Time: pg16Time}),
    event('run', pg16Package, pg16Parent, {Time: pg16Time}),
    output(pg16Parent, `=== RUN   ${pg16Parent}`),
    output(pg16Parent, `    ${file}:${line}: ${payload}`),
    output(pg16Parent, `--- PASS: ${pg16Parent} (0.00s)`),
    event('pass', pg16Package, pg16Parent, {Time: pg16Time, Elapsed: 0}),
    output(undefined, 'PASS'),
    output(undefined, `ok  \t${pg16Package}\t0.001s`),
    event('pass', pg16Package, undefined, {Time: pg16Time, Elapsed: 0.001}),
  ];
}

function pg16Build(Output = pg16Private) {
  return {Action: 'build-output', ImportPath: 'fixture/compiler-dependency', Output};
}

function pg16Checker(t) {
  let processes = 0;
  t.after(() => t.diagnostic(`checker processes: ${processes}`));
  return (label, input, {payload, reason, args = [pg16Mode],
    status = payload === undefined ? 1 : 0,
    stdout = payload === undefined ? `FAIL: pg16 stage measure proof (${reason})\n` : payload + '\n' + pg16Pass,
    stderr = ''} = {}) => {
    processes++;
    const result = spawnSync(process.execPath, [script, ...args], {input, encoding: 'utf8', timeout: 10000});
    // Assert on comparisons so a rejected stream or input path stays private even when a check fails.
    assert(!result.error && result.signal === null, 'checker process must exit normally');
    assert(result.status === status && result.stdout === stdout && result.stderr === stderr, label);
  };
}

function pg16RejectCases(check, cases) {
  for (const [label, reason, edit] of cases) {
    const events = pg16Events();
    edit(events);
    check(label, stream(events), {reason});
  }
}

function pg16InputDir(t) {
  const directory = mkdtempSync(join(tmpdir(), 'witself-pg16-input-'));
  t.after(() => rmSync(directory, {recursive: true, force: true}));
  return directory;
}

const pg16Edges = [
  {u: 1, c: 262070, lower: 262134, upper: 262143, decision: 'continue'},
  {u: 1, c: 262071, lower: 262135, upper: 262144, decision: 'straddle'},
  {u: 1, c: 262079, lower: 262143, upper: 262152, decision: 'straddle'},
  {u: 1, c: 262080, lower: 262144, upper: 262153, decision: 'stop'},
  {u: 1000000000, c: 262070, lower: 262143, upper: 262143, decision: 'continue'},
  {u: 1000000000, c: 262071, lower: 262144, upper: 262144, decision: 'stop'},
];

test('pg16 measure accepts exact streams on stdin and file', t => {
  const check = pg16Checker(t);
  for (const [index, edge] of pg16Edges.entries()) {
    const payload = pg16Payload(edge);
    check(`LF arithmetic edge ${index + 1}`, stream(pg16Events(payload)), {payload});
  }

  const payload = pg16Payload(pg16Edges[1]);
  const newline = '\r\n';
  const events = pg16Events(payload, {line: 507, newline});
  const extra = text => event('output', pg16Package, pg16Parent, {Time: pg16Time, Output: text + newline});
  events.splice(pg16Index.receipt + 1, 0, extra('    stage_measure_test.go:508: after measurement'));
  events.splice(pg16Index.receipt, 0, extra('    stage_measure_test.go:506: before measurement, not run status'));
  events.unshift(pg16Build('synthetic compiler note\r\n'));
  const input = stream(events).replace(/\n/g, newline);
  check('CRLF with moved receipt, build output and parent output on both sides', input, {payload});
  const onePackageOutput = pg16Events(payload);
  const [okOutput] = onePackageOutput.splice(pg16Index.packageOutput + 1, 1);
  onePackageOutput[pg16Index.packageOutput].Output += okOutput.Output;
  check('one package output event carries PASS and ok', stream(onePackageOutput), {payload});

  const file = join(pg16InputDir(t), 'measure.jsonl');
  writeFileSync(file, input, {mode: 0o600});
  check('CRLF file in mode-first order', '', {args: [pg16Mode, '--input', file], payload});
  writeFileSync(file, stream(pg16Events(payload)), {mode: 0o600});
  check('LF file in input-first order', '', {args: ['--input', file, pg16Mode], payload});

  const framedEvents = pg16Events(payload);
  framedEvents[pg16Index.run + 1].OutputType = 'frame';
  framedEvents[pg16Index.testPass - 1].OutputType = 'frame';
  framedEvents.splice(pg16Index.testPass, 0, event('output', pg16Package, pg16Parent, {
    Time: pg16Time, Output: '    stage_measure_test.go:97: after the PASS frame\n',
  }));
  const framedInput = stream(framedEvents);
  check('framed stream on stdin', framedInput, {payload});
  writeFileSync(file, framedInput, {mode: 0o600});
  check('framed stream in file', '', {args: [pg16Mode, '--input', file], payload});
});

test('pg16 measure rejects argument combinations', t => {
  const check = pg16Checker(t);
  const file = join(pg16InputDir(t), 'unopened.jsonl');
  const input = stream(pg16Events());
  const invalid = (label, args) => check(label, input, {args, stdout: '', stderr: pg16ArgumentError});
  for (const [flag, ...values] of [
    ['--diagnose'], ['--manager-required'], ['--package', packages[0]], ['--require', pg16Parent],
    ['--standalone-restart'],
  ]) {
    invalid(`mode before ${flag}`, [pg16Mode, flag, ...values]);
    invalid(`${flag} before mode`, [flag, ...values, pg16Mode]);
  }
  invalid('duplicated mode', [pg16Mode, pg16Mode]);
  invalid('missing input value', [pg16Mode, '--input']);
  invalid('mode in place of input value', ['--input', pg16Mode]);
  invalid('empty input value', [pg16Mode, '--input', '']);
  invalid('missing require value', [pg16Mode, '--require']);
  invalid('missing package value', ['--package', pg16Mode]);
  invalid('repeated input', ['--input', file, pg16Mode, '--input', file]);
  invalid('unknown flag with an unopened file', [pg16Mode, '--input', file, '--private-synthetic-argument']);
  invalid('extra positional argument', [pg16Mode, pg16Private]);
});

test('pg16 measure rejects stream defects', t => {
  const check = pg16Checker(t);
  const input = stream(pg16Events());
  check('malformed JSON before a valid stream', '{"unfinished":\n' + input, {reason: 'invalid stream'});
  for (const value of [null, [], 19, 'synthetic text']) {
    check(`nonobject JSON ${JSON.stringify(value)}`, stream([value]) + input, {reason: 'invalid stream'});
  }
  check('empty line before a valid stream', '\n' + input, {reason: 'invalid stream'});
  check('complete final object without a newline', input.slice(0, -1), {reason: 'invalid stream'});
  check('partial record after a valid package pass', input + '{"partial":', {reason: 'invalid stream'});
  const runOutputStart = input.indexOf('=== RUN');
  check('invalid UTF-8 in an output event', Buffer.concat([
    Buffer.from(input.slice(0, runOutputStart)), Buffer.from([0xff]), Buffer.from(input.slice(runOutputStart)),
  ]), {reason: 'invalid stream'});
  check('unfinished lifecycle at EOF', stream(pg16Events().slice(0, -1)), {reason: 'incomplete lifecycle'});
  check('empty stream at EOF', '', {reason: 'incomplete lifecycle'});

  const directory = pg16InputDir(t);
  const file = join(directory, 'incomplete.jsonl');
  writeFileSync(file, input.slice(0, -1), {mode: 0o600});
  check('file with an unterminated final event', input, {args: [pg16Mode, '--input', file], reason: 'invalid stream'});
  writeFileSync(file, stream(pg16Events(pg16Payload({placeholder: 174}))), {mode: 0o600});
  check('file with a complete but inconsistent receipt', input, {args: [pg16Mode, '--input', file], reason: 'inconsistent receipt'});
  check('missing input file', input, {args: ['--input', join(directory, 'missing.jsonl'), pg16Mode], reason: 'invalid stream'});
  pg16RejectCases(check, [
    ['missing action', 'invalid stream', events => { delete events[pg16Index.run].Action; }],
    ['nonstring action', 'invalid stream', events => { events[pg16Index.run].Action = 5; }],
    ['missing test output', 'invalid stream', events => { delete events[pg16Index.receipt].Output; }],
    ['nonstring package output', 'invalid stream', events => { events[pg16Index.packageOutput].Output = {}; }],
    ['build output with NOT RUN is refused', 'not run', events => events.unshift(pg16Build('NOT RUN compiler fixture'))],
    ['build output with NOT_RUN', 'not run', events => events.unshift(pg16Build('NOT_RUN compiler fixture'))],
    ['NOT RUN in ignored metadata', 'not run', events => { events[pg16Index.run].Other = {nested: ['NOT RUN']}; }],
    ['NOT_RUN in package output', 'not run', events => { events[pg16Index.packageOutput].Output = 'NOT_RUN\n'; }],
    ['compiler failure', 'build failed', events => events.unshift({...pg16Build(), Action: 'build-fail'})],
    ['missing compiler import path', 'invalid stream', events => events.unshift({Action: 'build-output', Output: pg16Private})],
    ['empty compiler import path', 'invalid stream', events => events.unshift({...pg16Build(), ImportPath: ''})],
    ['nonstring compiler import path', 'invalid stream', events => events.unshift({...pg16Build(), ImportPath: 12})],
    ['nonstring compiler output', 'invalid stream', events => events.unshift(pg16Build([]))],
    ['absent compiler output', 'invalid stream', events => events.unshift({Action: 'build-output', ImportPath: 'fixture/dependency'})],
    ['build output with package field', 'invalid stream', events => events.unshift({...pg16Build(), Package: pg16Package})],
    ['build output with test field', 'invalid stream', events => events.unshift({...pg16Build(), Test: pg16Parent})],
    ['build output after package start', 'invalid stream', events => events.splice(1, 0, pg16Build())],
    ['named failure', 'test failed', events => { events[pg16Index.testPass].Action = 'fail'; }],
    ['package failure', 'test failed', events => { events[pg16Index.packagePass].Action = 'fail'; }],
    ['named skip', 'test skipped', events => { events[pg16Index.testPass].Action = 'skip'; }],
    ['package skip', 'test skipped', events => { events[pg16Index.packagePass].Action = 'skip'; }],
    ['late output after package pass', 'unexpected lifecycle', events => events.push(events[pg16Index.packageOutput])],
    ['late build failure after package pass', 'build failed', events => events.push({Action: 'build-fail', Output: pg16Private})],
    ['earlier test failure wins over later NOT RUN', 'test failed', events => {
      events[pg16Index.testPass].Action = 'fail';
      events[pg16Index.packageOutput].Output = 'NOT RUN';
    }],
    ['NOT RUN wins over build failure in one record', 'not run', events => events.unshift({Action: 'build-fail', Output: 'NOT RUN'})],
    ['NOT_RUN wins over foreign package and skip in one record', 'not run', events => events.push({
      Action: 'skip', Package: pg16Private, Output: 'NOT_RUN',
    })],
  ]);
  const escaped = stream([{...pg16Build(), Output: 'NOT RUN'}]).replace('NOT RUN', 'NOT\\u0020RUN');
  check('escaped NOT RUN is detected after decoding', escaped + input, {reason: 'not run'});
  const escapedUnderscore = stream([{...pg16Build(), Output: 'NOT_RUN'}]).replace('NOT_RUN', 'NOT\\u005fRUN');
  check('escaped NOT_RUN is detected after decoding', escapedUnderscore + input, {reason: 'not run'});
});

test('pg16 measure pins package and parent', t => {
  const check = pg16Checker(t);
  for (const [label, name] of [
    ['package with a suffix is refused', pg16Package + '/extra'],
    ['package with a prefix is refused', 'extra/' + pg16Package],
    ['package without its last segment is refused', pg16Package.slice(0, pg16Package.lastIndexOf('/'))],
    ['package with different letter case is refused', pg16Package.replace('pgstage', 'PGstage')],
  ]) {
    check(label, stream(pg16Events().map(record => ({...record, Package: name}))), {reason: 'unexpected package'});
  }
  for (const [label, name] of [
    ['parent with a suffix is refused', pg16Parent + 'Extra'],
    ['parent with a prefix is refused', 'Extra' + pg16Parent],
    ['parent without its last character is refused', pg16Parent.slice(0, -1)],
    ['parent with different letter case is refused', 't' + pg16Parent.slice(1)],
    ['child test is refused', pg16Parent + '/child'],
  ]) {
    const events = pg16Events().map(record => record.Test === undefined ? record : {
      ...record, Test: name, ...(record.Output === undefined ? {} : {Output: record.Output.replace(pg16Parent, name)}),
    });
    check(label, stream(events), {reason: 'unexpected test'});
  }
  pg16RejectCases(check, [
    ['missing package field', 'unexpected package', events => { delete events[pg16Index.start].Package; }],
    ['nonstring package field', 'unexpected package', events => { events[pg16Index.start].Package = 9; }],
    ['nonstring test field', 'unexpected test', events => { events[pg16Index.run].Test = null; }],
    ['missing test field on run', 'unexpected lifecycle', events => { delete events[pg16Index.run].Test; }],
    ['missing package start', 'unexpected lifecycle', events => events.shift()],
    ['repeated package start', 'unexpected lifecycle', events => events.unshift(events[pg16Index.start])],
    ['missing test run', 'unexpected lifecycle', events => events.splice(pg16Index.run, 1)],
    ['repeated test run', 'unexpected lifecycle', events => events.splice(pg16Index.run, 0, events[pg16Index.run])],
    ['missing named pass', 'unexpected lifecycle', events => events.splice(pg16Index.testPass, 1)],
    ['repeated named pass', 'unexpected lifecycle', events => events.splice(pg16Index.testPass, 0, events[pg16Index.testPass])],
    ['missing package pass', 'incomplete lifecycle', events => events.pop()],
    ['repeated package pass', 'unexpected lifecycle', events => events.push(events[pg16Index.packagePass])],
    ['named pass before run', 'unexpected lifecycle', events => {
      events.splice(pg16Index.run, 0, events.splice(pg16Index.testPass, 1)[0]);
    }],
    ['named output before run', 'unexpected lifecycle', events => events.splice(pg16Index.run, 0, events[pg16Index.run + 1])],
    ['package pass before named pass', 'unexpected lifecycle', events => {
      events.splice(pg16Index.testPass, 0, events.pop());
    }],
    ['no package output before package pass', 'unexpected lifecycle', events => events.splice(pg16Index.packageOutput, 2)],
    ['package output before start', 'unexpected lifecycle', events => events.unshift(events[pg16Index.packageOutput])],
    ['package output before test run', 'unexpected lifecycle', events => {
      events.splice(pg16Index.run, 0, events[pg16Index.packageOutput]);
    }],
    ['package output while test runs', 'unexpected lifecycle', events => {
      events.splice(pg16Index.receipt, 0, events[pg16Index.packageOutput]);
    }],
    ['named output after its pass', 'unexpected lifecycle', events => {
      events.splice(pg16Index.packageOutput, 0, events[pg16Index.testPass - 1]);
    }],
    ...['pause', 'cont', 'attr', 'benchmark'].map(action => [
      `unsupported ${action} action`, 'unexpected lifecycle',
      events => events.splice(pg16Index.receipt, 0, event(action, pg16Package, pg16Parent, {Time: pg16Time})),
    ]),
  ]);
});

test('pg16 measure pins receipt placement', t => {
  const check = pg16Checker(t);
  pg16RejectCases(check, [
    ['missing receipt at package pass', 'missing receipt', events => events.splice(pg16Index.receipt, 1)],
    ['second valid receipt is refused', 'duplicate receipt', events => events.splice(pg16Index.receipt, 0, events[pg16Index.receipt])],
    ['receipt before test run', 'misplaced receipt', events => {
      events.splice(pg16Index.run, 0, events.splice(pg16Index.receipt, 1)[0]);
    }],
    ['first receipt after named pass', 'misplaced receipt', events => {
      const [receipt] = events.splice(pg16Index.receipt, 1);
      events.splice(pg16Index.packageOutput - 1, 0, receipt);
    }],
    ['receipt in package output', 'misplaced receipt', events => {
      events[pg16Index.packageOutput].Output = events[pg16Index.receipt].Output;
    }],
    ['receipt in build output', 'misplaced receipt', events => events.unshift(pg16Build(events[pg16Index.receipt].Output))],
    ['receipt on foreign test output', 'unexpected test', events => { events[pg16Index.receipt].Test += 'Foreign'; }],
    ['receipt on test run instead of output', 'misplaced receipt', events => {
      events[pg16Index.run].Output = events[pg16Index.receipt].Output;
    }],
    ['receipt after package pass', 'misplaced receipt', events => events.push(events[pg16Index.receipt])],
    ['malformed text after valid receipt', 'malformed receipt', events => {
      events.splice(pg16Index.receipt + 1, 0, {...events[pg16Index.receipt], Output: 'pg16_stage_measure\n'});
    }],
  ]);
  for (const [label, options] of [
    ['foreign source basename', {file: 'other_stage_test.go'}],
    ['source path rather than basename', {file: 'private/stage_measure_test.go'}],
    ['zero source location', {line: 0}],
    ['source location with leading zero', {line: '096'}],
  ]) {
    check(label, stream(pg16Events(pg16Payload(), options)), {reason: 'malformed receipt'});
  }
  for (const [label, change] of [
    ['no source prefix', line => line.trimStart().replace(/^stage_measure_test\.go:96: /, '')],
    ['extra indentation', line => ' ' + line],
    ['extra space after source location', line => line.replace(':96: ', ':96:  ')],
    ['receipt with an extra prefix line', line => 'synthetic prefix\n' + line],
    ['receipt with an extra suffix line', line => line + 'synthetic suffix\n'],
    ['receipt with an extra newline', line => line + '\n'],
    ['receipt without output line ending', line => line.slice(0, -1)],
    ['receipt with bare CR', line => line.slice(0, -1) + '\r'],
    ['trailing space on receipt', line => line.replace('\n', ' \n')],
    ['marker occurs in other text', () => 'synthetic pg16_stage_measure text\n'],
  ]) {
    const events = pg16Events();
    events[pg16Index.receipt].Output = change(events[pg16Index.receipt].Output);
    check(label, stream(events), {reason: 'malformed receipt'});
  }
});

test('pg16 measure pins arithmetic', t => {
  const check = pg16Checker(t);
  const accept = (label, fields) => {
    const payload = pg16Payload(fields);
    check(label, stream(pg16Events(payload)), {payload});
  };
  const reject = (label, fields, reason = 'inconsistent receipt') => {
    check(label, stream(pg16Events(pg16Payload(fields))), {reason});
  };
  for (const [u, lower] of [[0, 164], [1, 164], [9, 164], [10, 165], [999999999, 172], [1000000000, 173], [1073741824, 173]]) {
    accept(`decimal width at u=${u}`, {u, lower});
  }
  accept('4096 members at the cap', {members: 4096});
  accept('zero compressed bytes', {u: 0, c: 0, lower: 64, upper: 73});
  accept('upper at the safe integer ceiling', {
    c: 9007199254740918, lower: 9007199254740982, upper: Number.MAX_SAFE_INTEGER, decision: 'stop',
  });
  reject('zero members', {members: 0}, 'malformed receipt');
  reject('4097 members exceed the cap', {members: 4097}, 'malformed receipt');
  reject('1073741825 bytes exceed the inventory cap', {u: 1073741825, lower: 173}, 'malformed receipt');

  for (const [label, u] of [
    ['leading zero', '01'], ['explicit plus', '+1'], ['negative value', '-1'], ['negative zero', '-0'],
    ['decimal fraction', '1.0'], ['exponent notation', '1e0'], ['non-ASCII decimal digit', '١'],
    ['more than sixteen digits', '10000000000000000'],
  ]) {
    reject(label, {u}, 'malformed receipt');
  }
  for (const field of ['members', 'u', 'c', 'placeholder', 'lower', 'upper']) {
    reject(`unsafe ${field} operand`, {[field]: '9007199254740992'}, 'malformed receipt');
  }
  reject('unknown decision label', {decision: 'STOP'}, 'malformed receipt');
  reject('safe c with an unsafe sum', {
    c: 9007199254740919, lower: 9007199254740983, upper: Number.MAX_SAFE_INTEGER, decision: 'stop',
  });
  reject('upper must equal c plus 73', {upper: 174});
  reject('placeholder must equal upper', {placeholder: 174});
  reject('lower must match the decimal width formula', {lower: 165});
  for (const [index, edge] of pg16Edges.entries()) {
    for (const decision of ['continue', 'straddle', 'stop']) {
      if (decision !== edge.decision) {
        reject(`edge ${index + 1} refuses ${decision} instead of ${edge.decision}`, {...edge, decision});
      }
    }
  }
});

test('pg16 measure preserves existing modes', t => {
  const check = pg16Checker(t);
  check('ordinary package census remains exact', stream(passing), {args: [], status: 0, stdout: summary()});
  check('ordinary checker keeps malformed input private', stream(passing) + pg16Private,
    {args: [], stdout: summary(), stderr: diagnostic});
  check('pg16 package is not selectable in the ordinary package mode', stream(pg16Events()),
    {args: ['--package', pg16Package, '--require', pg16Parent], stdout: '', stderr: pg16ArgumentError});
  check('required service diagnostic stays enrolled',
    stream(serviceReceiptEvents(serviceReceipts.map(line => `${line}\n`))), {
      args: serviceReceiptArgs, status: 0, stdout: serviceReceiptSummary(serviceReceipts),
    });
  check('standalone proof retains its output', stream(restartEvents()), {
    args: ['--standalone-restart'], status: 0, stdout: 'PASS: standalone restart proof\n',
  });
  const foreignRestart = restartEvents();
  foreignRestart[0].Package = pg16Private;
  check('standalone proof keeps foreign input private', stream(foreignRestart), {
    args: ['--standalone-restart'], stdout: 'FAIL: standalone restart proof (unexpected package)\n',
  });
  check('pg16 proof keeps foreign input private', stream(pg16Events().map(record => ({...record, Package: pg16Private}))),
    {reason: 'unexpected package'});
  check('pg16 argument rejection keeps its input private', pg16Private,
    {args: [pg16Mode, '--private-synthetic-argument'], stdout: '', stderr: pg16ArgumentError});

  const source = readFileSync(script, 'utf8').replace(/\r\n/g, '\n');
  const mode = /^async function checkPg16StageMeasureJSON\(input\) \{[\s\S]*?^\}/m.exec(source)?.[0];
  assert(mode, 'pg16 source contract finds the separate proof function');
  for (const identifier of ['diagnosticAllowlist', 'allowlist', 'prefixAllowlist', 'classAllowlist',
    'testFiles', 'checkGoTestJSON', 'classPrefix', 'classDiagnostic', 'proofDiagnostic']) {
    assert.doesNotMatch(mode, new RegExp(`\\b${identifier}\\b`, 'u'), `pg16 source contract excludes ${identifier}`);
  }
});

const pg16MutationBaselines = new Map();

function runPg16Parent(suite, parent, timeout, failure) {
  const childEnvironment = {...process.env};
  for (const key of ['NODE_TEST_CONTEXT', 'NODE_TEST_REPORTER', 'NODE_TEST_REPORTER_DESTINATION',
    'NODE_OPTIONS', 'NODE_V8_COVERAGE']) {
    delete childEnvironment[key];
  }
  const start = performance.now();
  // Only the exact direct parent can run in the copy, so mutation tests cannot launch recursively.
  const result = spawnSync(process.execPath, [
    '--test', '--test-reporter=tap', '--test-name-pattern', `^${parent}$`, suite,
  ], {encoding: 'utf8', timeout, env: childEnvironment});
  const elapsed = performance.now() - start;
  assert(!result.error && result.signal === null, 'named test process must exit normally');
  assert(result.status === (failure ? 1 : 0) && result.stderr === '', 'named test process exit and stderr');
  const lines = result.stdout.split(/\r?\n/u);
  const outcomes = lines.filter(line => /^(?:not )?ok \d+ - /u.test(line));
  assert(outcomes.length === 1 && outcomes[0] === `${failure ? 'not ok' : 'ok'} 1 - ${parent}`,
    'exactly the selected direct parent must execute');
  for (const line of ['1..1', '# tests 1', '# cancelled 0', '# skipped 0', '# todo 0',
    failure ? '# pass 0' : '# pass 1', failure ? '# fail 1' : '# fail 0']) {
    assert(lines.includes(line), 'named test must report a complete passing or failing TAP summary');
  }
  if (failure) {
    const code = lines.find(line => line.startsWith('  code: '));
    const error = lines.find(line => line.startsWith('  error: '));
    assert(code === "  code: 'ERR_ASSERTION'" &&
      [`  error: '${failure}'`, `  error: "${failure}"`, `  error: ${failure}`].includes(error),
    'the first failure must be the targeted assertion diagnostic');
  }
  const processes = /^# checker processes: ([1-9][0-9]*)$/m.exec(result.stdout);
  assert(processes, 'the named test must launch the checker');
  return {elapsed, processes: Number(processes[1])};
}

for (const [title, parent, diagnostic, before, after] of [
  ['mutation killed pg16 package equality', 'pg16 measure pins package and parent', 'package with a suffix is refused',
    "if (packageName !== pg16Package) return 'unexpected package';",
    "if (typeof packageName !== 'string') return 'unexpected package';"],
  ['mutation killed pg16 test equality', 'pg16 measure pins package and parent', 'parent with a suffix is refused',
    "if (named && name !== pg16Parent) return 'unexpected test';",
    "if (named && typeof name !== 'string') return 'unexpected test';"],
  ['mutation killed pg16 not run', 'pg16 measure rejects stream defects', 'build output with NOT RUN is refused',
    "if (hasNotRun(event)) return 'not run';",
    "if (action !== 'build-output' && hasNotRun(event)) return 'not run';"],
  ['mutation killed pg16 receipt count', 'pg16 measure pins receipt placement', 'second valid receipt is refused',
    "if (receipt !== undefined) return 'duplicate receipt';",
    "if (receipt === null) return 'duplicate receipt';"],
  ['mutation killed pg16 upper identity', 'pg16 measure pins arithmetic', 'upper must equal c plus 73',
    "if (upper !== expectedUpper) return 'inconsistent receipt';", ''],
  ['mutation killed pg16 placeholder identity', 'pg16 measure pins arithmetic', 'placeholder must equal upper',
    "if (placeholder !== upper) return 'inconsistent receipt';", ''],
  ['mutation killed pg16 lower identity', 'pg16 measure pins arithmetic', 'lower must match the decimal width formula',
    "if (lower !== expectedLower) return 'inconsistent receipt';", ''],
  ['mutation killed pg16 stop boundary', 'pg16 measure pins arithmetic', 'edge 4 refuses straddle instead of stop',
    "lower >= componentSetLimit ? 'stop'", "lower > componentSetLimit ? 'stop'"],
  ['mutation killed pg16 straddle boundary', 'pg16 measure pins arithmetic', 'edge 2 refuses continue instead of straddle',
    "upper >= componentSetLimit ? 'straddle'", "upper > componentSetLimit ? 'straddle'"],
  ['mutation killed pg16 member cap', 'pg16 measure pins arithmetic', '4097 members exceed the cap',
    'members > 4096', 'members > 4097'],
  ['mutation killed pg16 inventory cap', 'pg16 measure pins arithmetic', '1073741825 bytes exceed the inventory cap',
    'u > 1073741824', 'u > 1073741825'],
]) {
  test(title, t => withCheckerCopy((target, directory) => {
    const suite = join(directory, 'scripts', 'ci-go-test-json-check.test.mjs');
    writeFileSync(suite, readFileSync(fileURLToPath(import.meta.url)), {mode: 0o600});
    const original = readFileSync(target);
    const source = original.toString('utf8');
    assert(source.split(before).length === 2, 'mutation site must occur exactly once');
    let baseline = pg16MutationBaselines.get(parent);
    if (!baseline) {
      baseline = runPg16Parent(suite, parent, 180000);
      pg16MutationBaselines.set(parent, baseline);
      t.diagnostic(`clean ${parent}: ${baseline.elapsed.toFixed(1)} ms, ${baseline.processes} checker processes`);
    }
    const timeout = Math.max(60000, Math.ceil(5 * baseline.elapsed));
    try {
      writeFileSync(target, source.replace(before, () => after));
      runPg16Parent(suite, parent, timeout, diagnostic);
    } finally {
      writeFileSync(target, original);
      assert(readFileSync(target).equals(original), 'checker source restoration must be exact');
    }
    const restored = runPg16Parent(suite, parent, timeout);
    assert(restored.processes === baseline.processes, 'restored test must execute every clean case');
  }));
}
