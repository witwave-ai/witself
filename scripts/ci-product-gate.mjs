#!/usr/bin/env node
// Required check names remain real checks in every lane. A missing, failed,
// cancelled, or unexpectedly skipped dependency must never become green.
import assert from 'node:assert/strict';
import {realpathSync} from 'node:fs';
import {fileURLToPath} from 'node:url';

export function assertGate(needs) {
  assert(needs && typeof needs === 'object' && !Array.isArray(needs), 'Missing dependency results');
  assert.equal(needs.changes?.result, 'success', 'Change classification must succeed');
  const outputs = needs.changes.outputs;
  for (const name of ['apple', 'apple_only', 'application', 'docs', 'docs_index', 'docs_only', 'website', 'website_only']) {
    assert(['true', 'false'].includes(outputs?.[name]), `Missing or invalid scope output: ${name}`);
  }
  const apple = outputs.apple === 'true';
  const appleOnly = outputs.apple_only === 'true';
  const application = outputs.application === 'true';
  const docs = outputs.docs === 'true';
  const docsOnly = outputs.docs_only === 'true';
  const docsIndex = outputs.docs_index === 'true';
  const website = outputs.website === 'true';
  const websiteOnly = outputs.website_only === 'true';
  assert.equal(application, !(websiteOnly || docsOnly || appleOnly), 'Inconsistent application scope');
  assert(!websiteOnly || (website && !docs && !docsOnly && !apple && !appleOnly),
    'Brochure-only scope must validate only the website');
  assert(!docsOnly || (docs && !website && !websiteOnly && !apple && !appleOnly),
    'Docs-only scope must validate only documentation');
  assert(!appleOnly || (apple && !website && !websiteOnly && !docs && !docsOnly && !docsIndex),
    'App-only scope must validate only the WitSelf app');
  assert(!docsIndex || docs, 'Documentation index scope must validate documentation');
  assert.equal(needs.website?.result, website ? 'success' : 'skipped', 'Website validation did not match its scope');
  assert.equal(needs.docs?.result, docs ? 'success' : 'skipped', 'Documentation validation did not match its scope');
  assert.equal(needs.apple?.result, apple ? 'success' : 'skipped', 'WitSelf app validation did not match its scope');
  const applicationResults = Object.entries(needs).filter(([name]) => !['changes', 'website', 'docs', 'apple'].includes(name));
  assert(applicationResults.length > 0, 'Missing application dependencies');
  for (const [name, dependency] of applicationResults) {
    assert.equal(dependency?.result, application ? 'success' : 'skipped', `Application gate did not match its scope: ${name}`);
  }
  return docsOnly ? 'docs-only' : websiteOnly ? 'brochure-only' : appleOnly ? 'app-only' : 'application';
}

function invokedAsMain() {
  try {
    return Boolean(process.argv[1]) && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url));
  } catch {
    return false;
  }
}

if (invokedAsMain()) {
  const lane = assertGate(JSON.parse(process.env.NEEDS_JSON ?? 'null'));
  const messages = {
    'docs-only': 'PASS: docs-only change; documentation validation succeeded; application gates are not applicable.',
    'brochure-only': 'PASS: brochure-only change; website validation succeeded; application gates are not applicable.',
    'app-only': 'PASS: app-only change; WitSelf app validation succeeded; application gates are not applicable.',
    application: 'PASS: all required application gates and any affected documentation, website and WitSelf app validation succeeded.',
  };
  console.log(messages[lane]);
}
