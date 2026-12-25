// Realm e-mail authority in workerd: the real control plane with its Durable
// Objects, KV and R2 as Wrangler runs them locally. The stand-in is the cell,
// which refuses what internal/store/realm.go and agent_email.go refuse.
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import { sanitizedWranglerEnvironment } from "../../agent-email/scripts/wrangler-environment.mjs";

// Set before Wrangler loads: no telemetry, no log files, and no download of the
// sample request.cf object.
Object.assign(process.env, sanitizedWranglerEnvironment({}), { CLOUDFLARE_CF_FETCH_ENABLED: "false" });
const { createTestHarness } = await import("wrangler");

// Plain HTTP because Wrangler's local server gives the Worker an http: URL.
const ORIGIN = "http://control-plane.invalid";
const ACCOUNT = "acc_aaaaaaaaaaaaaaaa";
const DOMAIN = "witmail.net";
const ADMIN_TOKEN = "witself_adm_for-this-test-only";
const EDGE_TOKEN = "edge-token-for-this-test-only";
const RECOVERY_TOKEN = "recovery-token-for-this-test-only";
// The cell's answer to "does this account own this live realm?".
const TARGET = "email-realm-alias-target";
const PLAN = { features: ["agent_email_realm_alias"], limits: { agent_email_realm_aliases_per_realm: 5 } };
const MINUTE = 60_000;

const realm = (letter) => `realm_${letter.repeat(16)}`;

function standInCell() {
  const realms = new Map();
  const aliases = new Map();
  const calls = [];
  const down = new Set();
  const unrouted = new Set();
  const route = (id, { state, generation, operation_id }) => Response.json({
    account_id: ACCOUNT, realm_id: id, state, generation,
    ...(operation_id ? { operation_id } : {}),
  });
  const refuse = (status) => Response.json({ error: "refused" }, { status });

  async function answer(input, init) {
    const request = new Request(input, init);
    const url = new URL(request.url);
    if (url.host !== "cell.invalid") throw new Error(`unexpected request to ${url.host}`);
    const name = url.pathname.split(/[:/]/).at(-1);
    calls.push(name);
    if (down.has(name)) return refuse(503);
    // What the ingress in front of the cell answers without a route to it.
    if (unrouted.has(name)) return new Response("404 page not found\n", { status: 404 });
    const bearer = request.headers.get("Authorization");
    if (["whoami", "account", "realms"].includes(name)) {
      if (bearer !== "Bearer operator-token") return refuse(401);
      return Response.json({
        principal: { account_id: ACCOUNT, operator_id: "opr_1" },
        account: { id: ACCOUNT, plan_features: PLAN.features, plan_limits: PLAN.limits },
        realms: [...realms.keys()].map((id) => ({ id })),
      });
    }
    if (bearer !== "Bearer provision-token") return refuse(401);
    if (name === "email-realm-route") {
      const id = url.searchParams.get("realm_id");
      return realms.has(id) ? route(id, realms.get(id)) : refuse(404);
    }
    if (name === "plan") return Response.json({ account_id: ACCOUNT, revision: 0, snapshot_hash: "", ...PLAN });
    if (name === TARGET) {
      const id = url.searchParams.get("realm_id");
      return realms.has(id) ? Response.json({ account_id: ACCOUNT, realm_id: id, exists: true }) : refuse(404);
    }
    if (name === "email-realm-alias" && request.method === "GET") {
      const alias = aliases.get(url.searchParams.get("claim_id"));
      return alias ? Response.json(alias) : refuse(404);
    }
    const body = await request.json();
    const { realm_id: id, operation_id, expected_generation } = body;
    const row = realms.get(id);
    if (!row) return refuse(404);
    if (name === "email-realm-alias") {
      const alias = { account_id: ACCOUNT, ...body };
      const stored = aliases.get(alias.claim_id);
      if (stored?.controller_revision > alias.controller_revision || stored?.state === "retired") return refuse(409);
      aliases.set(alias.claim_id, alias);
      return down.has(`${name} answer`) ? refuse(502) : Response.json(alias);
    }
    if (name === "prepare-email-realm-route-retirement") {
      const replayed = row.operation_id === operation_id && row.generation === expected_generation + 1;
      if (!replayed) {
        if (row.state !== "live" || row.generation !== expected_generation || row.agents > 0) return refuse(409);
        Object.assign(row, { state: "closing", generation: row.generation + 1, operation_id });
      }
    } else {
      assert.equal(name, "commit-email-realm-route-retirement");
      if (row.operation_id !== operation_id || row.generation !== expected_generation || row.agents > 0) return refuse(409);
      row.state = "retired";
    }
    return down.has(`${name} answer`) ? refuse(502) : route(id, row);
  }

  return {
    answer, calls, down, unrouted,
    add: (id, agents = 0) => realms.set(id, { state: "live", generation: 1, agents }),
    set: (id, changes) => Object.assign(realms.get(id), changes),
    state: (id) => realms.get(id).state,
    aliases: () => [...aliases.values()].map(({ realm_label, state }) => [realm_label, state]),
  };
}

async function start(t) {
  const file = (relative) => fileURLToPath(new URL(relative, import.meta.url));
  const root = mkdtempSync(join(tmpdir(), "witself-workers-runtime-realm-email-"));
  const cell = standInCell();
  // Every fetch of the Worker comes here. It is never put back, so not even a
  // late request can leave the machine.
  globalThis.fetch = cell.answer;
  const { name, compatibility_date, durable_objects, migrations, kv_namespaces, vars, r2_buckets } =
    JSON.parse(readFileSync(file("../wrangler.template.jsonc"), "utf8").replace(/^\s*\/\/.*$/gm, ""));
  const { privateKey } = await crypto.subtle.generateKey("Ed25519", true, ["sign", "verify"]);
  const server = createTestHarness({ root, workers: [{ config: {
    name, compatibility_date, durable_objects, migrations, kv_namespaces, r2_buckets,
    main: file("./fixtures/workers-runtime-realm-email.mjs"),
    vars: {
      ...vars,
      AGENT_EMAIL_LEGACY_DOMAINS: "",
      AGENT_EMAIL_ROUTE_SIGNING_KEY_ID: "route-test",
      AGENT_EMAIL_ROUTE_ED25519_PRIVATE_KEY:
        Buffer.from(await crypto.subtle.exportKey("pkcs8", privateKey)).toString("base64"),
      CONTROL_PLANE_EDGE_TOKEN: EDGE_TOKEN,
      CP_REALM_EMAIL_ALIAS_RECOVERY_TOKEN: RECOVERY_TOKEN,
      CP_REALM_EMAIL_ALIAS_ACTIVATION_ENABLED: "true",
    },
  } }] });
  t.after(async () => {
    await server.close();
    rmSync(root, { recursive: true, force: true });
  });
  await server.listen();

  const { DIRECTORY, REALM_EMAIL_ALIASES } = await server.getWorker().getEnv();
  await DIRECTORY.put(`acct:${ACCOUNT}`, JSON.stringify({ cell: "cell-1" }));
  await DIRECTORY.put("cell:cell-1", JSON.stringify({
    endpoint: "https://cell.invalid", provision_token: "provision-token",
  }));
  await DIRECTORY.put("admin:adm_1", JSON.stringify({ admin_id: "adm_1", handle: "test" }));
  await DIRECTORY.put(
    `admintok:${createHash("sha256").update(ADMIN_TOKEN).digest("hex")}`,
    JSON.stringify({ admin_id: "adm_1" }),
  );
  const registry = REALM_EMAIL_ALIASES.get(REALM_EMAIL_ALIASES.idFromName("global"));
  // Rows of the registry under a prefix, after the given steps.
  const rows = async (prefix, steps = {}, path = "rows") => (await registry.fetch(
    `https://registry.internal/test/${path}`,
    { method: "POST", body: JSON.stringify({ prefix, ...steps }) },
  )).json();
  const send = async (path, token, body, headers = {}) => {
    const response = await server.fetch(`${ORIGIN}${path}`, {
      method: body ? "POST" : "GET",
      headers: { "CF-Connecting-IP": "203.0.113.1", Authorization: `Bearer ${token}`, ...headers },
      ...(body ? { body: JSON.stringify(body) } : {}),
    });
    return { status: response.status, ...await response.json() };
  };
  const admin = (path, body) => send(`/v1/admin/${path}`, ADMIN_TOKEN, body,
    { "X-Witself-Realm-Alias-Recovery": RECOVERY_TOKEN });
  const maintain = (verb, key, reason = "exercise the journal") =>
    admin(`realm-email-alias-journal:${verb}`, { reason, idempotency_key: key });
  // What the mail edge asks for a realm it does not know: 404 while all is well.
  const edge = () => send(`/v1/email/realm-routes/${DOMAIN}/unknown`, EDGE_TOKEN);
  await edge(); // The first request sets the registry up.
  return {
    cell,
    directory: DIRECTORY,
    rows,
    admin,
    maintain,
    // Repeats one maintenance request until it is complete or refused.
    async finish(verb, key) {
      for (;;) {
        const answer = await maintain(verb, key);
        if (answer.status !== 200 || answer.complete) return answer;
      }
    },
    // A drill: replays the journal up to a checkpoint into an empty registry.
    async recover(letter, { stream_id, sequence, hash }) {
      const id = `rear_${letter.repeat(16)}`;
      let answer = await admin("realm-email-alias-recoveries", {
        recovery_id: id, source_stream_id: stream_id, expected_head: { sequence, hash },
        reason: "exercise the recovery", idempotency_key: "start",
      });
      while (answer.status === 202) {
        answer = await admin(`realm-email-alias-recoveries/${id}:${answer.phase === "replay" ? "advance" : "verify"}`, {
          idempotency_key: "step", expected_action_fence: answer.action_fence,
        });
      }
      return answer;
    },
    edge,
    request: (id, alias, key = `request-${alias}`) =>
      send(`/v1/accounts/${ACCOUNT}/realms/${id}/email-alias-requests`, "operator-token", { alias, idempotency_key: key }),
    // One of the registry's internal routes, which the custom domains use.
    call: async (path, body) => (await registry.fetch(`https://registry.internal${path}`,
      { method: "POST", body: JSON.stringify(body) })).json(),
    // The phase of the realm's stored close order, and that an alarm will find it.
    order: async (id) => [
      ...(await rows(`realm-close-intent:${ACCOUNT}:${id}`)).map(([, { phase }]) => phase),
      ...(await rows("realm-close-due:")).filter(([, due]) => due === `${ACCOUNT}:${id}`).map(() => "due"),
    ],
    alarmAfter: (advance) => rows("", { advance }, "alarm"),
    alarmIsSet: () => rows("", {}, "alarm-is-set"),
    loseAlarm: () => rows("", {}, "lose-alarm"),
    // `witself realm delete`, with the key the command uses.
    async close(id) {
      const answer = await send(`/v1/accounts/${ACCOUNT}/realms/${id}:close`, "operator-token",
        { idempotency_key: `realm-delete:${id}` });
      return [answer.status, answer.error ?? answer.complete];
    },
  };
}

const PREPARE = "prepare-email-realm-route-retirement";
const NO_ORDER = [];

test("a refused realm delete ends, and an accepted one goes on", { timeout: 120_000 }, async (t) => {
  const { cell, directory, rows, order, alarmAfter, close } = await start(t);
  const refusal = [409, "canonical realm close is blocked by live resources or a stale fence"];

  await t.test("refused for its agents: nothing closes it when they are gone", async () => {
    const id = realm("a");
    cell.add(id, 2);
    assert.deepEqual(await close(id), refusal);
    cell.set(id, { agents: 0 });
    await alarmAfter(6 * MINUTE);
    assert.equal(cell.state(id), "live");
    assert.deepEqual(await order(id), NO_ORDER);
    // The same command, asked again, works.
    assert.deepEqual(await close(id), [200, true]);
    assert.equal(cell.state(id), "retired");
  });

  await t.test("refused for a live alias: the order ends before the cell is asked", async () => {
    const id = realm("e");
    cell.add(id);
    await rows("", { puts: [
      [`account-claim:${ACCOUNT}:${id}:2026-12-01T00:00:00.000Z:early`, "early"],
      ["claim:early", { account_id: ACCOUNT, realm_id: id, retired_at: null }],
    ] });
    assert.deepEqual(await close(id), [409, "realm has a live or pending email alias"]);
    assert.deepEqual(await order(id), NO_ORDER);
  });

  await t.test("a realm the account does not have: no order is stored", async () => {
    const id = realm("b");
    assert.deepEqual(await close(id), [404, "canonical realm route not found"]);
    assert.deepEqual(await order(id), NO_ORDER);
    // Not even while the cell cannot say so.
    cell.down.add("email-realm-route");
    assert.deepEqual(await close(id), [502, "cell rejected canonical realm route lookup"]);
    assert.deepEqual(await order(id), NO_ORDER);
    cell.down.clear();
  });

  await t.test("a realm known here as another account's: no order is stored", async () => {
    const id = realm("i");
    await rows("", { puts: [[`canonical:${DOMAIN}:${"i".repeat(16)}`, { account_id: "acc_bbbbbbbbbbbbbbbb" }]] });
    cell.down.add("email-realm-route");
    assert.deepEqual(await close(id), [502, "cell rejected canonical realm route lookup"]);
    assert.deepEqual(await order(id), NO_ORDER);
    cell.down.clear();
  });

  await t.test("an unknown outcome is retried", async () => {
    const id = realm("f");
    cell.add(id);
    cell.down.add(PREPARE);
    assert.deepEqual(await close(id), [202, false]);
    assert.equal(cell.state(id), "live");
    cell.down.clear();
    await alarmAfter(6 * MINUTE);
    assert.equal(cell.state(id), "retired");
  });

  await t.test("nothing ends an order whose cell is fenced, or may be", async () => {
    const id = realm("c");
    cell.add(id);
    cell.down.add(`${PREPARE} answer`);
    assert.deepEqual(await close(id), [202, false]);
    assert.equal(cell.state(id), "closing");
    cell.down.clear();
    // Without a route to the cell this is a 409, but not the cell's.
    const route = await directory.get(`acct:${ACCOUNT}`);
    await directory.delete(`acct:${ACCOUNT}`);
    await alarmAfter(6 * MINUTE);
    assert.deepEqual(await order(id), ["prepare_cell", "due"]);
    await directory.put(`acct:${ACCOUNT}`, route);
    // The cell refuses its commit, but it is fenced.
    cell.set(id, { agents: 1 });
    await alarmAfter(11 * MINUTE);
    assert.deepEqual(await order(id), ["commit_cell", "due"]);
    await alarmAfter(6 * MINUTE);
    assert.deepEqual(await order(id), ["commit_cell", "due"]);
    cell.set(id, { agents: 0 });
    await alarmAfter(11 * MINUTE);
    assert.equal(cell.state(id), "retired");
    assert.deepEqual(await order(id), NO_ORDER);
  });

  await t.test("a 404 that is not the cell's does not end an order whose cell is fenced", async () => {
    const id = realm("g");
    cell.add(id);
    cell.down.add(`${PREPARE} answer`);
    assert.deepEqual(await close(id), [202, false]);
    cell.down.clear();
    cell.unrouted.add("email-realm-route");
    await alarmAfter(6 * MINUTE);
    assert.deepEqual([cell.state(id), await order(id)], ["closing", ["prepare_cell", "due"]]);
    cell.unrouted.clear();
    await alarmAfter(11 * MINUTE);
    assert.equal(cell.state(id), "retired");
  });

  await t.test("nor one that the cell was asked to fence", async () => {
    const id = realm("h");
    cell.add(id);
    cell.unrouted.add(PREPARE);
    assert.deepEqual(await close(id), [202, false]);
    assert.deepEqual(await order(id), ["prepare_cell", "due"]);
    cell.unrouted.clear();
    await alarmAfter(6 * MINUTE);
    assert.equal(cell.state(id), "retired");
  });

  await t.test("nor does it say that a realm does not exist", async () => {
    const id = realm("j");
    cell.add(id);
    cell.unrouted.add("email-realm-route");
    assert.deepEqual(await close(id), [502, "cell rejected canonical realm route lookup"]);
    assert.deepEqual(await order(id), NO_ORDER);
    cell.unrouted.clear();
  });

  await t.test("an accepted order ends when the cell refuses it later", async () => {
    const id = realm("d");
    cell.add(id, 1);
    // This realm is known here, so its close is accepted without the cell.
    await rows("", { puts: [[`canonical:${DOMAIN}:${"d".repeat(16)}`, { account_id: ACCOUNT }]] });
    cell.down.add("email-realm-route");
    assert.deepEqual(await close(id), [202, false]);
    assert.deepEqual(await order(id), ["prepare_cell", "due"]);
    cell.down.clear();
    await alarmAfter(6 * MINUTE);
    assert.deepEqual(await order(id), NO_ORDER);
    assert.equal(cell.state(id), "live");
  });
});

test("orders stored by the version that kept refusals", { timeout: 120_000 }, async (t) => {
  const { cell, rows, order, alarmAfter, close } = await start(t);
  // As that version stored them. A refusal and an unknown outcome look the same.
  const stored = (id, changes = {}) => {
    const at = "2026-12-01T00:00:00.000Z";
    const order = {
      schema_version: "witself.realm-email-alias.v1", account_id: ACCOUNT, realm_id: id,
      domain: DOMAIN, domains: [DOMAIN], actor: { kind: "account_operator", id: "opr_1" },
      idempotency_key: `realm-delete:${id}`,
      fingerprint: JSON.stringify({ action: "realm_close", account_id: ACCOUNT, realm_id: id, domain: DOMAIN }),
      phase: "prepare_cell", alias_cursor: null, custom_domain_cursor: null,
      failure_count: 1, retry_at_ms: Date.parse(at), created_at: at, updated_at: at, last_failure_at: at,
      ...changes,
    };
    return rows("", { puts: [
      [`realm-close-intent:${ACCOUNT}:${id}`, order],
      [`realm-close-due:${String(order.retry_at_ms).padStart(16, "0")}:${ACCOUNT}:${id}`, `${ACCOUNT}:${id}`],
    ] });
  };
  const prepares = () => cell.calls.filter((name) => name === PREPARE).length;

  await t.test("one that failed before the fence needs a new request", async () => {
    const id = realm("a");
    cell.add(id);
    await stored(id);
    // While the cell cannot say whether it is fenced, the order stays as it is.
    cell.down.add("email-realm-route");
    await alarmAfter(0);
    assert.deepEqual(await order(id), ["prepare_cell", "due"]);
    cell.down.clear();
    await alarmAfter(11 * MINUTE);
    assert.deepEqual([cell.state(id), prepares()], ["live", 0]);
    assert.deepEqual(await order(id), NO_ORDER);
    assert.deepEqual(await close(id), [200, true]);
  });

  await t.test("one refused for an alias ends too, and one for an unknown realm", async () => {
    cell.add(realm("b"));
    await stored(realm("b"), { phase: "scan_aliases" });
    await stored(realm("c"));
    await alarmAfter(0);
    assert.equal(cell.state(realm("b")), "live");
    for (const id of ["b", "c"].map(realm)) assert.deepEqual(await order(id), NO_ORDER);
  });

  await t.test("the same command is that new request, before any alarm", async () => {
    const id = realm("d");
    cell.add(id);
    await stored(id, { retry_at_ms: Date.now() + 24 * 60 * MINUTE });
    assert.deepEqual(await close(id), [200, true]);
  });

  await t.test("one that is in progress goes on", async () => {
    // Never failed; failed, but the cell is fenced for it; failed after the fence.
    const [fresh, fenced, published] = ["e", "f", "g"].map(realm);
    for (const id of [fresh, fenced, published]) cell.add(id);
    const closing = (id) => ({ state: "closing", generation: 2, operation_id: `realm-delete:${id}` });
    cell.set(fenced, closing(fenced));
    cell.set(published, closing(published));
    await stored(fresh, { phase: "scan_aliases", failure_count: 0, last_failure_at: undefined });
    await stored(fenced);
    await stored(published, { phase: "publish_retired",
      cell_route: { account_id: ACCOUNT, realm_id: published, ...closing(published) } });
    await alarmAfter(0);
    for (const id of [fresh, fenced, published]) {
      assert.deepEqual([cell.state(id), await order(id)], ["retired", NO_ORDER]);
    }
  });

  await t.test("one of this version that the old one refused after going back", async () => {
    const id = realm("h");
    cell.add(id);
    await stored(id, { retriable_failure_at: "2026-11-30T00:00:00.000Z" });
    await alarmAfter(0);
    assert.equal(cell.state(id), "live");
    assert.deepEqual(await order(id), NO_ORDER);
  });
});

const refusalOf = ({ status, error }) => [status, error];
const COMPLETE = [200, undefined];
const JOURNAL = { timeout: 120_000 };

test("the alias journal takes key names in any order", JOURNAL, async (t) => {
  const { rows, finish, recover } = await start(t);
  // Byte order puts all upper case before all lower case, localeCompare mixes
  // them. More names than a page holds, in the authority and what derives from it.
  const names = Array.from({ length: 120 }, (_, index) =>
    `${index % 2 ? "a" : "A"}${String(index >> 1).padStart(2, "0")}`);
  await rows("", { puts: names.flatMap((name, index) => {
    const label = String(index).padStart(16, "0").replace(/\d/g, (digit) => "abcdefghij"[digit]);
    return [
      [`idem:test:${name}`, { index }],
      [`canonical:${DOMAIN}:${label}`, {
        domain: DOMAIN, account_id: `acc_${name}`, realm_id: `realm_${label}`, realm_label: label,
        state: "applied", controller_revision: 1, updated_at: "2026-12-01T00:00:00.000Z",
      }],
    ];
  }) });
  const bootstrap = await finish("bootstrap", "bootstrap");
  assert.deepEqual(refusalOf(bootstrap), COMPLETE);
  const recovered = await recover("a", bootstrap.head);
  assert.deepEqual([recovered.sealed, recovered.error], [true, undefined]);
});

test("an alias request can be rejected with the journal set up", JOURNAL, async (t) => {
  const { cell, rows, admin, finish, recover, request, close } = await start(t);
  const [first, second] = ["a", "b"].map(realm);
  for (const id of [first, second]) cell.add(id);
  assert.deepEqual(refusalOf(await finish("bootstrap", "bootstrap")), COMPLETE);
  const { request: { id: requestID } } = await request(first, "early");
  assert.deepEqual(refusalOf(await admin(`realm-email-alias-requests/${requestID}:reject`,
    { reason: "not this name", idempotency_key: "reject" })), COMPLETE);
  assert.deepEqual(await rows("claim:early"), []);
  // Its realm can close and its name is free, as without the journal.
  assert.deepEqual(await close(first), [200, true]);
  assert.equal((await request(second, "early", "again")).status, 202);
  const checkpoint = await finish("checkpoint", "checkpoint");
  assert.deepEqual(refusalOf(checkpoint), COMPLETE);
  assert.equal((await recover("a", checkpoint.head)).sealed, true);
});

test("an alias that is given up is retired in its cell too", { timeout: 120_000 }, async (t) => {
  const { cell, rows, admin, alarmAfter, request } = await start(t);
  const id = realm("a");
  cell.add(id);
  const { request: { id: requestID } } = await request(id, "early");
  // The cell takes the alias, but its answer is lost, so the approval stays open.
  cell.down.add("email-realm-alias answer");
  assert.equal((await admin(`realm-email-alias-requests/${requestID}:approve`,
    { reason: "fine", idempotency_key: "approve" })).status, 502);
  assert.deepEqual(cell.aliases(), [["early", "applied"]]);
  cell.down.clear();
  const abort = () => admin("realm-email-aliases/early:abort-provisioning",
    { reason: "give it up", idempotency_key: "abort" });
  // A 404 that is not the cell's does not say that the cell has no such realm.
  cell.unrouted.add("email-realm-alias");
  assert.deepEqual(refusalOf(await abort()), [502, "cell rejected realm alias projection"]);
  cell.unrouted.clear();
  await alarmAfter(6 * MINUTE);
  assert.deepEqual(cell.aliases(), [["early", "retired"]]);
  assert.deepEqual(await rows("projection-"), []);
  assert.equal((await abort()).assignment.status, "retired");
});

test("a 404 that is not the cell's does not give an alias up", { timeout: 120_000 }, async (t) => {
  const { cell, admin, alarmAfter, request } = await start(t);
  const id = realm("a");
  cell.add(id);
  const { request: { id: requestID } } = await request(id, "bakery");
  const approve = () => admin(`realm-email-alias-requests/${requestID}:approve`,
    { reason: "fine", idempotency_key: "approve" });
  const assign = () => admin("realm-email-aliases:assign-internal",
    { alias: "support", account_id: ACCOUNT, realm_id: id, reason: "platform use", idempotency_key: "assign" });
  const both = async () => [await approve(), await assign()];
  const asked = () => cell.calls.filter((name) => name === TARGET).length;

  // Before the work begins: nobody is told that the realm does not exist.
  const unknown = [502, "cell returned an invalid realm target preflight"];
  cell.unrouted.add(TARGET);
  assert.deepEqual((await both()).map(refusalOf), [unknown, unknown]);
  cell.unrouted.clear();

  // Both begin, but the cell cannot take the alias yet. When the alarm asks for
  // the realm again, there is no route to the cell.
  cell.down.add("email-realm-alias");
  assert.deepEqual((await both()).map(({ status }) => status), [502, 502]);
  cell.down.clear();
  cell.unrouted.add(TARGET);
  const before = asked();
  await alarmAfter(6 * MINUTE);
  assert.equal(asked(), before + 2);
  cell.unrouted.clear();
  await alarmAfter(11 * MINUTE);
  assert.deepEqual(cell.aliases().sort(), [["bakery", "applied"], ["support", "applied"]]);
  const [approved, assigned] = await both();
  assert.deepEqual([approved.status, approved.request.status], [200, "approved"]);
  assert.deepEqual([assigned.status, assigned.assignment.status], [201, "active"]);
});

test("a checkpoint takes an alias change that waits for a custom domain", JOURNAL, async (t) => {
  const { cell, rows, admin, finish, recover, request, call } = await start(t);
  const id = realm("a");
  cell.add(id);
  const { request: { id: requestID } } = await request(id, "shop");
  await admin(`realm-email-alias-requests/${requestID}:approve`, { reason: "fine", idempotency_key: "approve" });
  assert.deepEqual(refusalOf(await finish("bootstrap", "bootstrap")), COMPLETE);
  const claim_proof = await call("/alias/claim-proof", { account_id: ACCOUNT, realm_label: "shop" });
  await call("/alias/custom-domain-route-subscribe", { claim_proof });
  await admin("realm-email-aliases/shop:suspend", { reason: "pause", idempotency_key: "suspend" });
  assert.equal((await rows("custom-domain-sync:")).length, 1);
  const checkpoint = await finish("checkpoint", "checkpoint");
  assert.deepEqual(refusalOf(checkpoint), COMPLETE);
  assert.equal((await recover("a", checkpoint.head)).sealed, true);
});

test("an accepted close has its alarm after journal maintenance", JOURNAL, async (t) => {
  const { cell, maintain, finish, close, alarmIsSet, loseAlarm } = await start(t);
  cell.add(realm("a"));
  cell.down.add(PREPARE);
  assert.deepEqual(await close(realm("a")), [202, false]);
  for (const [run, end] of [
    ["dropped", () => maintain("abandon", "let-go")],
    ["kept", () => finish("bootstrap", "kept")],
  ]) {
    assert.equal((await maintain("bootstrap", run)).frozen, true);
    // As the platform does with an alarm that failed too often.
    await loseAlarm();
    assert.equal(await alarmIsSet(), false);
    assert.equal((await end()).frozen, false);
    assert.equal(await alarmIsSet(), true, run);
  }
});

test("journal maintenance that cannot finish", JOURNAL, async (t) => {
  const { cell, rows, admin, maintain, finish, recover, request, edge } = await start(t);
  const NOT_FROZEN = [404, "realm email route not found"];
  const FROZEN = [503, "realm email alias authority work is frozen for journal maintenance"];
  const status = () => admin("realm-email-alias-journal");
  cell.add(realm("a"));
  assert.deepEqual(refusalOf(await edge()), NOT_FROZEN);

  await t.test("is refused before the freeze when that is known by then", async () => {
    const lost = `request:earq_${"a".repeat(16)}`;
    await rows("", { puts: [[lost, { id: lost.slice(8), alias: "lost", status: "pending_review" }]] });
    assert.deepEqual(refusalOf(await maintain("bootstrap", "refused")),
      [409, "recovered request has no matching claim"]);
    assert.deepEqual(refusalOf(await edge()), NOT_FROZEN);
    await rows("", { deletes: [lost] });
  });

  await t.test("can be abandoned", async () => {
    await rows("", { puts: Array.from({ length: 120 }, (_, index) => [`idem:test:${index}`, { index }]) });
    assert.equal((await maintain("bootstrap", "stuck")).frozen, true);
    // A row behind the scan: the run now never matches the registry again.
    await rows("", { puts: [["idem:behind", {}]] });
    const changed = [409, "realm email alias authority changed while writes were frozen"];
    assert.deepEqual(refusalOf(await finish("bootstrap", "stuck")), changed);
    assert.deepEqual(refusalOf(await finish("bootstrap", "stuck")), changed);
    assert.deepEqual(refusalOf(await edge()), FROZEN);

    const abandoned = await maintain("abandon", "let-go", "the scan cannot match");
    assert.deepEqual([abandoned.status, abandoned.kind, abandoned.phase, abandoned.complete, abandoned.frozen],
      [200, "bootstrap", "abandoned", false, false]);
    assert.deepEqual(refusalOf(await edge()), NOT_FROZEN);
    assert.equal((await request(realm("a"), "early")).status, 202);
    const { events } = await admin("realm-email-alias-audit");
    const { actor_id, metadata } = events.find(({ action }) =>
      action === "authority_journal.maintenance_abandoned");
    assert.deepEqual([actor_id, metadata.kind, metadata.reason], ["adm_1", "bootstrap", "the scan cannot match"]);
  });

  await t.test("stays abandoned", async () => {
    assert.equal((await maintain("abandon", "let-go", "the scan cannot match")).phase, "abandoned");
    assert.deepEqual(refusalOf(await maintain("abandon", "let-go", "another reason")),
      [409, "idempotency_key was already used for a different request"]);
    assert.deepEqual(refusalOf(await maintain("abandon", "again")),
      [409, "no realm email alias journal maintenance operation is active"]);
    // The operator's loop may still be repeating the request of the run.
    assert.deepEqual(refusalOf(await maintain("bootstrap", "stuck")),
      [409, "this journal maintenance operation was abandoned; a new one needs a new idempotency_key"]);
    assert.deepEqual(refusalOf(await edge()), NOT_FROZEN);
  });

  await t.test("leaves a journal that goes on", async () => {
    assert.deepEqual(refusalOf(await finish("bootstrap", "bootstrap")), COMPLETE);
    const { head: { sequence } } = await status();
    assert.equal((await maintain("checkpoint", "dropped")).frozen, true);
    assert.equal((await maintain("abandon", "drop-it")).phase, "abandoned");
    // With a journal, the end of the freeze is an entry of it.
    assert.equal((await status()).head.sequence, sequence + 1);

    let written;
    do written = await maintain("checkpoint", "kept"); while (written.phase !== "complete");
    assert.deepEqual([written.complete, written.frozen], [false, true]);
    assert.deepEqual(refusalOf(await maintain("abandon", "too-late")),
      [409, "journal maintenance has written its result; repeat its own request to finish it"]);
    const checkpoint = await maintain("checkpoint", "kept");
    assert.equal(checkpoint.complete, true);
    assert.deepEqual(refusalOf(await edge()), NOT_FROZEN);
    assert.equal((await recover("a", checkpoint.head)).sealed, true);
  });
});
