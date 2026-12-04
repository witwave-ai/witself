import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { register } from "node:module";
import test from "node:test";

import { runScheduledPlanLifecycle } from "../src/bridge.mjs";
import {
  PLAN_LIFECYCLE_CURSOR_KEY as KEY, writeDeliveryCheckpoint,
} from "../src/entitlement-delivery-metrics.mjs";
import { storageObservation, storageObservationLines } from "../src/storage-observation.mjs";
import { stripeObservation } from "../src/stripe-observation.mjs";

register(new URL("./fixtures/cloudflare-containers-loader.mjs", import.meta.url));
const { default: worker } = await import("../src/index.js");
const NOW = Date.parse("2026-12-04T12:00:00.000Z");
const MAX = Number.MAX_SAFE_INTEGER;
const CHECKPOINT_BYTES = 64 * 1024; // MAX_BYTES of entitlement-delivery-metrics.mjs
const PRIVATE = 'acct_private_registry/accounts/x"} injected_metric{identity="private';
const fixture = () => JSON.parse(readFileSync(new URL(
  "../../../../internal/cpserver/testdata/storage-observation-v1.json", import.meta.url)));
const stripeFixture = () => JSON.parse(readFileSync(new URL(
  "../../../../internal/cpserver/testdata/stripe-observation-v2.json", import.meta.url)));
// The Stripe fixture observed at this test's clock.
const stripe = () => ({ ...stripeFixture(), oldest_pending_at: "2026-12-04T11:40:00Z", observed_at: "2026-12-04T12:00:00Z" });
const STORAGE_LINES = [
  "# HELP witself_cp_storage_requests_total Requests the control plane's storage client started; process-lifetime total sampled by lifecycle cron.",
  "# TYPE witself_cp_storage_requests_total counter",
  "witself_cp_storage_requests_total 28",
  "# HELP witself_cp_storage_attempt_retries_total Storage-client attempts followed by another attempt: not_sent (no connection was obtained) or no_response (a read that had a connection and no response); process-lifetime totals sampled by lifecycle cron.",
  "# TYPE witself_cp_storage_attempt_retries_total counter",
  'witself_cp_storage_attempt_retries_total{reason="not_sent"} 3',
  'witself_cp_storage_attempt_retries_total{reason="no_response"} 2',
  "# HELP witself_cp_storage_request_failures_total Storage-client requests that returned no response, each under one reason: exhausted, write_unknown, caller_ended or other; process-lifetime totals sampled by lifecycle cron.",
  "# TYPE witself_cp_storage_request_failures_total counter",
  'witself_cp_storage_request_failures_total{reason="exhausted"} 1',
  'witself_cp_storage_request_failures_total{reason="write_unknown"} 4',
  'witself_cp_storage_request_failures_total{reason="caller_ended"} 5',
  'witself_cp_storage_request_failures_total{reason="other"} 6',
];

class Directory {
  constructor() { this.values = new Map(); this.writes = []; }
  async get(key, options) {
    if (key.startsWith("acct:")) return { cell: "cell-fixture" };
    const raw = this.values.get(key) ?? null;
    return options?.type === "json" ? JSON.parse(raw) : raw;
  }
  async list() { return { keys: [{ name: "acct:fixture" }], list_complete: true }; }
  async put(key, raw) { this.writes.push({ key, raw }); this.values.set(key, raw); }
  document() { return JSON.parse(this.values.get(KEY)); }
}
const environment = (directory) => ({ DIRECTORY: directory,
  CP_PLAN_LIFECYCLE_ENABLED: "true", INTERNAL_BRIDGE_TOKEN: "fixture-bridge" });
// An acknowledgement as a container sends it; storage undefined is one of the
// release before, which has no such field.
const acknowledgement = (stripeDoc, storage) => ({
  schema_version: "witself.v0",
  plan_lifecycle: { scanned: 1, seeded: 0, apply_pending: 0, failed: 0, succeeded: true },
  ...(stripeDoc === undefined ? {} : { stripe_observation: stripeDoc }),
  ...(storage === undefined ? {} : { storage_observation: storage }),
});
async function tick(directory, ack, requests = []) {
  return runScheduledPlanLifecycle(environment(directory), async (request) => {
    requests.push(new URL(request.url).pathname);
    return Response.json(ack);
  });
}
async function scrape(directory) {
  const response = await worker.fetch(new Request("https://example.test/metrics/probes"), environment(directory), {});
  assert.equal(response.status, 200);
  return response.text();
}
const storageLines = (body) => body.split("\n").filter((line) => line.includes("witself_cp_storage_"));
const withoutStorage = (body) => body.split("\n").filter((line) => !line.includes("witself_cp_storage_")).join("\n");

// The page and checkpoint of a tick whose acknowledgement has no storage
// observation; every invalid one must leave both exactly so.
async function baseline() {
  const directory = new Directory();
  const result = await tick(directory, acknowledgement(stripe()));
  return { result, document: directory.document(), page: await scrape(directory) };
}

test("the Go contract fixture is stored beside the Stripe observation and rendered line by line", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: NOW });
  const before = await baseline();
  const directory = new Directory(), requests = [];
  const result = await tick(directory, acknowledgement(stripe(), fixture()), requests);
  assert.deepEqual(result, before.result, "the observation must not alter the scheduler's return values");
  assert.deepEqual(requests, ["/v1/plan-lifecycle:tick"]);
  assert.equal(directory.writes.length, 1, "one checkpoint write, as before");
  const document = directory.document();
  assert.equal(JSON.stringify(document.storage_observation), JSON.stringify(fixture()),
    "the stored observation keeps the Go contract's keys, values and order");
  assert.deepEqual(document.stripe_observation, stripe(), "the Stripe observation is unchanged beside it");
  const { storage_observation: stored, ...rest } = document;
  assert.ok(stored);
  assert.deepEqual(rest, before.document, "nothing else in the checkpoint changes");

  assert.deepEqual(storageObservationLines(fixture(), new Date(NOW).toISOString()), STORAGE_LINES);
  const page = await scrape(directory);
  assert.deepEqual(storageLines(page), STORAGE_LINES);
  assert.ok(page.includes(`witself_cp_entitlement_apply_blocked_total 6\n${STORAGE_LINES.join("\n")}\n`),
    "the storage lines follow the Stripe lines");
  assert.equal(withoutStorage(page), before.page, "every other line of the page is byte-identical");
  for (const line of storageLines(page).filter((line) => !line.startsWith("#"))) {
    assert.match(line, /^witself_cp_storage_(requests_total|attempt_retries_total\{reason="(not_sent|no_response)"\}|request_failures_total\{reason="(exhausted|write_unknown|caller_ended|other)"\}) \d+$/);
  }
});

test("every invalid storage observation renders no storage line and changes nothing else", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: NOW });
  const before = await baseline();
  const attacks = [
    ["not an object", () => "28"],
    ["an array", () => [fixture()]],
    ["null", () => null],
    ["extra top-level key", (v) => { v.extra = 1; }],
    ["private top-level key", (v) => { v[PRIVATE] = 1; }],
    ["extra retry reason", (v) => { v.attempt_retries.other = 1; }],
    ["private retry reason", (v) => { v.attempt_retries[PRIVATE] = 1; }],
    ["extra failure reason", (v) => { v.request_failures.timeout = 1; }],
    ["private failure reason", (v) => { v.request_failures[PRIVATE] = 1; }],
    ["retries as an array", (v) => { v.attempt_retries = [3, 2]; }],
    ["failures as null", (v) => { v.request_failures = null; }],
    ["wrong version 0", (v) => { v.schema_version = 0; }],
    ["wrong version 2", (v) => { v.schema_version = 2; }],
    ["version as a string", (v) => { v.schema_version = "1"; }],
    ["observed in the future beyond the tolerance", (v) => { v.observed_at = "2026-12-04T12:01:00.001Z"; }],
    ["invalid calendar timestamp", (v) => { v.observed_at = "2026-02-30T12:00:00Z"; }],
    ["timestamp with an offset", (v) => { v.observed_at = "2026-12-04T12:00:00+00:00"; }],
    ["private timestamp", (v) => { v.observed_at = PRIVATE; }],
  ];
  for (const key of ["schema_version", "requests", "attempt_retries", "request_failures", "observed_at"]) {
    attacks.push([`missing ${key}`, (v) => { delete v[key]; }]);
  }
  const targets = [["requests", (v) => v]];
  for (const reason of ["not_sent", "no_response"]) {
    attacks.push([`missing retry reason ${reason}`, (v) => { delete v.attempt_retries[reason]; }]);
    targets.push([reason, (v) => v.attempt_retries]);
  }
  for (const reason of ["exhausted", "write_unknown", "caller_ended", "other"]) {
    attacks.push([`missing failure reason ${reason}`, (v) => { delete v.request_failures[reason]; }]);
    targets.push([reason, (v) => v.request_failures]);
  }
  for (const [name, target] of targets) {
    for (const [kind, value] of [["negative", -1], ["fractional", 1.5], ["beyond the safe range", MAX + 1],
      ["string", "1"], ["null", null], ["private", PRIVATE], ["infinite", Infinity]]) {
      attacks.push([`${kind} ${name}`, (v) => { target(v)[name] = value; }]);
    }
  }
  assert.ok(attacks.length >= 70, `only ${attacks.length} invalid forms`);
  for (const [label, attack] of attacks) {
    const invalid = structuredClone(fixture());
    const replaced = attack(invalid);
    const value = replaced === undefined ? invalid : replaced;
    assert.equal(storageObservation(value, new Date(NOW).toISOString()), null, label);
    assert.deepEqual(storageObservationLines(value, new Date(NOW).toISOString()), [], label);
    // Through the tick: accepted as before, the checkpoint as before.
    const directory = new Directory(), requests = [];
    assert.deepEqual(await tick(directory, acknowledgement(stripe(), value), requests), before.result, label);
    assert.equal(requests.length, 1, label);
    assert.equal(directory.writes.length, 1, label);
    assert.deepEqual(directory.document(), before.document, `${label}: the checkpoint changed`);
    const ingested = await scrape(directory);
    assert.equal(ingested, before.page, `${label}: the page changed`);
    assert.ok(!ingested.includes(PRIVATE), label);
    // Persisted directly: the same page.
    const document = directory.document(); document.storage_observation = value;
    directory.values.set(KEY, JSON.stringify(document));
    const persisted = await scrape(directory);
    assert.equal(persisted, before.page, `${label}: a persisted invalid observation changed the page`);
    assert.ok(!persisted.includes(PRIVATE), label);
  }
});

test("timestamps follow the Stripe observation's rules", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: NOW });
  const at = new Date(NOW).toISOString();
  const cases = [
    ["2026-12-04T12:00:00Z", at, true],
    ["2026-12-04T12:00:00.123456789Z", at, true],
    ["2026-12-04T12:01:00Z", at, true], // exactly the one-minute tolerance
    ["2026-12-04T12:01:00.001Z", at, false],
    ["2026-12-04T12:00:00.1234567890Z", at, false],
    ["2026-13-01T00:00:00Z", at, false],
    ["2026-12-04 12:00:00Z", at, false],
    ["2026-12-04T11:00:00Z", "2026-12-04T12:01:00.000Z", true], // a checkpoint at the tolerance
    ["2026-12-04T11:00:00Z", "2026-12-04T12:01:00.001Z", false], // a checkpoint beyond it
    ["2026-12-04T11:00:00Z", PRIVATE, false],
  ];
  for (const [observedAt, checkpointAt, valid] of cases) {
    const value = { ...fixture(), observed_at: observedAt };
    assert.equal(storageObservation(value, checkpointAt) !== null, valid, `${observedAt} at ${checkpointAt}`);
    assert.equal(storageObservationLines(value, checkpointAt).length, valid ? STORAGE_LINES.length : 0);
    // The same answer as the existing observation's validator.
    const stripeValue = { ...stripe(), oldest_pending_at: null, reconciliation_complete: true, observed_at: observedAt };
    assert.equal(stripeObservation(stripeValue, checkpointAt) !== null, valid, `stripe: ${observedAt} at ${checkpointAt}`);
  }
});

test("a checkpoint and an acknowledgement of the release before render as before", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: NOW });
  const before = await baseline();
  // The acknowledgement of a container of the release before has no field.
  const directory = new Directory(), requests = [];
  assert.deepEqual(await tick(directory, acknowledgement(stripe())), before.result);
  assert.equal(directory.document().storage_observation, undefined);
  assert.deepEqual(storageLines(await scrape(directory)), []);
  // A checkpoint written by the Worker of the release before, which passes
  // no storage argument, renders exactly as the baseline.
  const old = new Directory();
  await writeDeliveryCheckpoint(old, null, null, null,
    { scanned: 1, seeded: 0, apply_pending: 0, failed: 0 }, stripe());
  assert.equal(old.document().storage_observation, undefined);
  assert.deepEqual(old.document(), before.document);
  assert.equal(await scrape(old), before.page);
  // A later valid observation adds only its own lines, and a following
  // acknowledgement without one removes them.
  await tick(directory, acknowledgement(stripe(), fixture()), requests);
  assert.equal(withoutStorage(await scrape(directory)), before.page);
  await tick(directory, acknowledgement(stripe()), requests);
  assert.equal(await scrape(directory), before.page, "a container of the release before leaves no stale storage line");
  assert.equal(requests.length, 2);
});

test("the observations are independent: an invalid Stripe observation keeps the storage lines", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: NOW });
  for (const stripeDoc of [undefined, { ...stripe(), extra: 1 }]) {
    const directory = new Directory();
    assert.equal((await tick(directory, acknowledgement(stripeDoc, fixture()))).succeeded, true);
    const page = await scrape(directory);
    assert.deepEqual(storageLines(page), STORAGE_LINES);
    assert.doesNotMatch(page, /^witself_cp_stripe_/m);
  }
});

test("storage metadata persistence failure uses the original cursor envelope without retrying billing", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: NOW });
  const directory = new Directory(), requests = [];
  directory.put = async (key, raw) => {
    directory.writes.push({ key, raw });
    if (JSON.parse(raw).storage_observation) throw new Error(PRIVATE);
    directory.values.set(key, raw);
  };
  assert.equal((await tick(directory, acknowledgement(undefined, fixture()), requests)).succeeded, true);
  assert.equal(requests.length, 1);
  assert.equal(directory.writes.length, 2);
  assert.deepEqual(directory.document(), { cursor: null, updated_at: new Date(NOW).toISOString() });
  assert.deepEqual(storageLines(await scrape(directory)), []);
});

const fingerprint = async (cursor) => [...new Uint8Array(await crypto.subtle.digest("SHA-256",
  new TextEncoder().encode(JSON.stringify(cursor))))].map((x) => x.toString(16).padStart(2, "0")).join("");

// The timers of this process, taken before any test mocks them.
const { setTimeout: realSetTimeout, clearTimeout: realClearTimeout } = globalThis;

// A bound on a clock that no test mocks. Where a test freezes the production
// timers, no deadline of the code under test can end a call, so an operation
// that never settles is named here instead of being waited for. It guards
// against a hang and asserts nothing about how long a call takes: the calls
// it bounds take milliseconds, and it is three orders of magnitude above that.
const settles = async (promise, what, milliseconds = 20_000) => {
  let timer;
  try {
    return await Promise.race([promise, new Promise((_, reject) => {
      timer = realSetTimeout(() => reject(new assert.AssertionError({
        message: `${what} did not settle within ${milliseconds} ms of real time`,
      })), milliseconds);
    })]);
  } finally {
    realClearTimeout(timer);
  }
};

// A copy of value that records, in order, the properties read from it: the
// evidence of how far the code under test went with it.
const traced = (value) => {
  const reads = [];
  return [new Proxy(value, {
    get(target, key, receiver) {
      reads.push(String(key));
      return Reflect.get(target, key, receiver);
    },
  }), reads];
};

test("checkpoint construction fallback writes only the cursor envelope", async (t) => {
  // What this test holds: when construction returns the envelope without a
  // throw and both observations are valid, nothing is attached to it. The two
  // guards that do this leave no trace when they hold, and a call that throws
  // before them writes the same envelope. So the test also refuses to pass
  // unless its own instruments show that the fallback call went the way of a
  // control call whose observations were attached: every digest resolved, and
  // each observation was read exactly as in the control, to its last read.
  //
  // setTimeout is mocked and never advanced, so neither deadline of
  // writeDeliveryCheckpoint can fire: a slow digest makes this test slower,
  // never different. settles() bounds each call on the real clock instead.
  t.mock.timers.enable({ apis: ["Date", "setTimeout"], now: NOW });
  assert.equal(typeof globalThis.crypto?.subtle?.digest, "function",
    "this runtime has no web crypto digest: a checkpoint cannot be constructed");
  const digests = { started: 0, resolved: 0 };
  const digest = globalThis.crypto.subtle.digest;
  t.mock.method(globalThis.crypto.subtle, "digest", async function (...args) {
    digests.started += 1;
    const result = await digest.apply(this, args);
    digests.resolved += 1;
    return result;
  });
  const counts = { scanned: 1, seeded: 0, apply_pending: 0, failed: 0 };
  const next = "next-page";

  // Control: with nothing stored, the same page and the same two observations
  // give a constructed document that carries both. So the observations are
  // valid at this clock, also when read through a recording copy, and the
  // recorded reads are those of a validation that returned an observation.
  const control = new Directory();
  const [controlStripe, controlStripeReads] = traced(stripe());
  const [controlStorage, controlStorageReads] = traced(fixture());
  await settles(writeDeliveryCheckpoint(control, null, null, next, counts, controlStripe, controlStorage),
    "the control call");
  assert.deepEqual(Object.keys(control.document()).sort(),
    ["cursor", "monitoring", "storage_observation", "stripe_observation", "updated_at"],
    "control: a constructed checkpoint must carry both observations");
  assert.ok(digests.started > 0 && digests.resolved === digests.started,
    "control: a digest was rejected or none was computed");

  const directory = new Directory();
  const completed = new Date(NOW + 30_000).toISOString();
  const stored = {
    cursor: null, updated_at: completed,
    monitoring: {
      schema_version: 1, last_ack_at: completed, last_page: counts, cycle: null,
      last_cycle: { started_at: new Date(NOW).toISOString(), completed_at: completed, pages: 1, counts },
    },
  };
  // A nonterminal page preserves the previous cycle, which completed after
  // the current clock's acknowledgement time: the new document is rejected
  // and construction returns the envelope, without a throw.
  const [stripeInput, stripeReads] = traced(stripe());
  const [storageInput, storageReads] = traced(fixture());
  const before = { ...digests };
  await settles(writeDeliveryCheckpoint(directory, stored, null, next, counts, stripeInput, storageInput),
    "the fallback call");

  assert.ok(digests.started > before.started,
    "construction did not run in the fallback call: it computed no digest");
  assert.equal(digests.resolved - before.resolved, digests.started - before.started,
    "construction did not return in the fallback call: a digest was rejected");
  assert.deepEqual(stripeReads, controlStripeReads,
    "the fallback call did not read the Stripe observation as the control call did: its validation did not complete");
  assert.deepEqual(storageReads, controlStorageReads,
    "the fallback call did not read the storage observation as the control call did: its validation did not complete");
  assert.equal(directory.writes.length, 1);
  const written = directory.document();
  assert.equal(Object.hasOwn(written, "stripe_observation"), false, "fallback checkpoint carried the Stripe observation");
  assert.deepEqual(Object.keys(written).sort(), ["cursor", "updated_at"], "fallback checkpoint must contain only cursor and updated_at");
  assert.equal(written.cursor, next);
  assert.equal(written.updated_at, new Date(NOW).toISOString());
});

test("the checkpoint's size bound holds with the largest valid document", async (t) => {
  t.mock.timers.enable({ apis: ["Date"], now: NOW });
  // The largest checkpoint the writer keeps: a measured cycle one page short
  // of the 512-page bound, cursors of 2048 characters that JSON escapes to six
  // bytes each, the largest counts, and both observations at their largest.
  const cursor = "\u0001".repeat(2048), next = "\u0002".repeat(2048);
  const pages = 510;
  const seen = [await fingerprint(null)];
  for (let i = 1; i < pages; i++) seen.push(await fingerprint(`page-${i}`));
  const updated = new Date(NOW - 300_000).toISOString();
  const full = (n) => ({ scanned: n, seeded: n, apply_pending: n, failed: n });
  const stored = {
    cursor, updated_at: updated,
    monitoring: {
      schema_version: 1, last_ack_at: updated, last_page: full(100),
      cycle: { started_at: new Date(NOW - 86_400_000).toISOString(), pages, counts: full(pages * 100), seen, resume: await fingerprint(cursor) },
      last_cycle: { started_at: new Date(NOW - 172_800_000).toISOString(), completed_at: new Date(NOW - 90_000_000).toISOString(), pages: 512, counts: full(51_200) },
    },
  };
  const largestStripe = {
    schema_version: 2, webhook_events: { verified: MAX, rejected: MAX, replayed: MAX, processing_failed: MAX },
    reconciliation_failures: MAX, oldest_pending_at: "2026-12-04T11:59:59.999999999Z",
    reconciliation_observed: true, reconciliation_complete: false,
    observed_at: "2026-12-04T12:00:59.999999999Z", mutation_batch_failures: MAX, entitlement_apply_blocked: MAX,
  };
  const largestStorage = {
    schema_version: 1, requests: MAX,
    attempt_retries: { not_sent: MAX, no_response: MAX },
    request_failures: { exhausted: MAX, write_unknown: MAX, caller_ended: MAX, other: MAX },
    observed_at: "2026-12-04T12:00:59.999999999Z",
  };
  const directory = new Directory();
  directory.values.set(KEY, JSON.stringify(stored));
  await writeDeliveryCheckpoint(directory, stored, cursor, next, full(100), largestStripe, largestStorage);
  const raw = directory.writes[0].raw;
  const document = JSON.parse(raw);
  assert.equal(document.monitoring.cycle.pages, pages + 1, "the cycle is still measured");
  assert.deepEqual(document.stripe_observation, largestStripe);
  assert.deepEqual(document.storage_observation, largestStorage);
  const bytes = new TextEncoder().encode(raw).length;
  assert.ok(bytes <= CHECKPOINT_BYTES, `the largest checkpoint is ${bytes} bytes, beyond ${CHECKPOINT_BYTES}`);
  assert.ok(bytes > 40_000, `the largest checkpoint is only ${bytes} bytes: not the largest`);
  const page = await scrape(directory);
  assert.match(page, /^witself_entitlement_delivery_metrics_up 1$/m);
  assert.equal(storageLines(page).filter((line) => !line.startsWith("#")).length, 7);
  for (const line of storageLines(page).filter((line) => !line.startsWith("#"))) assert.ok(line.endsWith(` ${MAX}`), line);
});
