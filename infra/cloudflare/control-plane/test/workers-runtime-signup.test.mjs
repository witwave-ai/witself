// A hosted sign-up from the first refusal to a changed e-mail address, one that is
// finished late and then not confirmed, the same account when KV refuses to
// delete, and an administrator's credentials, in workerd, through the bundle a deployment uploads and the settings of the
// deployment template. The other tests of these routes run in Node, which
// accepts requests that Workers refuses.
//
// Real here, as Wrangler runs them locally: the control plane with its Durable
// Objects, KV and rate limiters, and the legal Worker behind its service
// binding. Stand-ins: the human check, the cell, the mail sender and the write
// limit of production KV.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

import {
  sanitizedWranglerEnvironment,
  withReviewedWranglerEnvironmentFile,
} from "../../agent-email/scripts/wrangler-environment.mjs";
import { limitKeyWrites } from "./fixtures/kv-write-limit.mjs";

// Set before Wrangler loads: no telemetry, no log files, and no download of the
// sample request.cf object.
Object.assign(process.env, sanitizedWranglerEnvironment({}), { CLOUDFLARE_CF_FETCH_ENABLED: "false" });
const { createTestHarness } = await import("wrangler");

// Plain HTTP because Wrangler's local server gives the Worker an http: URL.
const ORIGIN = "http://control-plane.invalid";
const FLEET_TOKEN = "fleet-token";
const PROVISION_TOKEN = "provision-token";
const OPERATOR_TOKEN = "operator-token";
const OWNER = { provision_id: "person-1", email: "owner@example.test", display_name: "Owner" };
const NEW_EMAIL = "new@example.test";

function standIns(limited) {
  const nothing = () => ({ calls: [], mails: [], refused: [], waitedFor: [] });
  let seen = nothing();

  const unusedTokens = new Set(["challenge-1", "challenge-2"]);
  function humanCheck(form) {
    seen.calls.push(`human check ${form.get("response")} from ${form.get("remoteip")}`);
    assert.equal(form.get("secret"), "turnstile-secret");
    return Response.json(unusedTokens.delete(form.get("response"))
      ? { success: true, "error-codes": [] }
      : { success: false, "error-codes": ["timeout-or-duplicate"] });
  }

  // Answers as internal/server/server.go does on the routes this flow uses.
  const accounts = new Map();
  let bootstraps = 0;
  const withToken = ({ id, operator, email, status }) => ({
    account_id: id, operator_id: operator, email, status, bootstrap_token: `bootstrap-${++bootstraps}`,
  });
  function cell(method, path, bearer, body) {
    seen.calls.push([method, path, body?.verb].filter(Boolean).join(" "));
    if (path === "/v1/version") return Response.json({ account_provision_protocol: 1 });
    if (["/v1/account", "/v1/whoami", "/v1/operators"].includes(path)) {
      assert.equal(bearer, `Bearer ${OPERATOR_TOKEN}`);
      const account = accounts.get(OWNER.provision_id);
      return Response.json({ account, principal: { operator_id: account.operator },
        operators: [{ id: account.operator, is_root: true }] });
    }
    assert.equal(bearer, `Bearer ${PROVISION_TOKEN}`);
    if (path === "/v1/accounts:provision-exact") {
      const { provision_id, email, consent_terms_version, consent_privacy_version } = body;
      const replayed = accounts.has(provision_id);
      if (accounts.get(provision_id)?.status === "closed") {
        return Response.json({ error: "provision request is no longer safely replayable" }, { status: 409 });
      }
      const number = accounts.size + 1;
      if (!replayed) {
        accounts.set(provision_id, { id: `acct_${number}`, operator: `opr_${number}`, email, status: "pending" });
      }
      return Response.json({ schema_version: "witself.v0", provision_id, replayed,
        account: withToken(accounts.get(provision_id)),
        recorded_consent_terms_version: consent_terms_version,
        recorded_consent_privacy_version: consent_privacy_version }, { status: 201 });
    }
    const [, id, verb] = path.match(/^\/v1\/accounts\/([^:]+):(.+)$/);
    const account = [...accounts.values()].find((each) => each.id === id);
    if (verb === "events") return Response.json({ logged: "true" });
    if (verb === "contact") return Response.json({ account_id: id, email: account.email, status: account.status });
    if (verb === "recover") return Response.json({ account: withToken(account) });
    if (verb === "reap") {
      account.status = "closed";
      return Response.json({ account_id: id, status: "closed", reaped: true });
    }
    if (verb === "activate") {
      if (account.status === "closed") return Response.json({ error: "account cannot be activated" }, { status: 409 });
      const activated = account.status === "pending";
      account.status = "active";
      return Response.json({ account_id: id, status: "active", activated });
    }
    assert.equal(verb, "update-email");
    assert.equal(body.expected_current, account.email);
    if (!body.undo) assert.equal(body.operator_id, account.operator);
    account.email = body.new_email;
    return Response.json({ account_id: id, email: account.email });
  }

  const kv = { put: async () => {}, delete: async () => {} };
  const nextSecond = limitKeyWrites(kv, limited);
  const deletesToRefuse = new Set();
  const deletesToRepeat = new Set();
  let answered = Promise.withResolvers();

  async function answer(input, init) {
    const request = new Request(input, init);
    const url = new URL(request.url);
    const text = await request.text();
    try {
      if (url.host === "kv.invalid") {
        const key = decodeURIComponent(url.pathname.slice(1));
        await kv[request.method.toLowerCase()](key);
        if (request.method === "DELETE") {
          if (deletesToRefuse.delete(key)) {
            const tooLong = new Promise((resolve) => setTimeout(resolve, 10_000, "too long").unref());
            if (await Promise.race([answered.promise, tooLong])) seen.waitedFor.push(key);
            return new Response("KV DELETE failed: 500 Internal Error", { status: 500 });
          }
          deletesToRepeat.delete(key);
        }
        return new Response();
      }
      if (url.host === "mail.invalid") {
        seen.mails.push(JSON.parse(text));
        return new Response();
      }
      if (url.href === "https://challenges.cloudflare.com/turnstile/v0/siteverify") {
        return humanCheck(new URLSearchParams(text));
      }
      assert.equal(url.host, "cell.invalid");
      return cell(request.method, url.pathname, request.headers.get("Authorization"), text ? JSON.parse(text) : undefined);
    } catch (error) {
      seen.refused.push(`${request.method} ${url}: ${error.message}`);
      return new Response(error.message, { status: 500 });
    }
  }

  // What the stand-ins received since the last step. People act seconds apart,
  // so the next step may write the same keys again. A script is faster.
  function received(sameSecond = false) {
    const { refused, waitedFor, ...step } = seen;
    seen = nothing();
    answered.resolve();
    if (!sameSecond) nextSecond();
    assert.deepEqual(refused, [], "requests that a stand-in refused");
    assert.deepEqual(waitedFor, [], "deletes that held the answer back");
    return step;
  }
  // KV refuses the next delete of each key, but not the one after it. It is slow
  // to refuse: the answer of the next step has to come first.
  function refuseDeletes(...keys) {
    answered = Promise.withResolvers();
    for (const key of keys) {
      deletesToRefuse.add(key);
      deletesToRepeat.add(key);
    }
  }
  async function deletesRepeated() {
    for (let waited = 0; deletesToRepeat.size > 0 && waited < 20_000; waited += 50) {
      await new Promise((resolve) => setTimeout(resolve, 50));
    }
    received();
    assert.deepEqual([[...deletesToRefuse], [...deletesToRepeat]], [[], []], "deletes not tried, or not tried again");
  }
  return { answer, received, refuseDeletes, deletesRepeated };
}

async function startWorkers(t) {
  const file = (relative) => fileURLToPath(new URL(relative, import.meta.url));
  const root = mkdtempSync(join(tmpdir(), "witself-workers-runtime-signup-"));
  let server;
  t.after(async () => {
    await server?.close();
    rmSync(root, { recursive: true, force: true });
  });
  const template = JSON.parse(readFileSync(file("../wrangler.template.jsonc"), "utf8").replace(/^\s*\/\/.*$/gm, ""));
  // The container needs Docker, and no step of a sign-up may reach it.
  const { containers: _containers, send_email: _mail, ...config } = template;
  const configPath = join(root, "wrangler.json");
  writeFileSync(configPath, JSON.stringify({
    ...config,
    main: file("../src/index.js"),
    kv_namespaces: config.kv_namespaces.filter(({ binding }) => binding !== "DIRECTORY"),
    services: [
      ...config.services,
      { binding: "DIRECTORY", service: "stand-ins", entrypoint: "Directory" },
      { binding: "EMAIL", service: "stand-ins", entrypoint: "Mail" },
    ],
  }));
  // The bundle a deployment uploads. The one Wrangler makes for local use has
  // extra code around the Worker.
  const bundle = join(root, "bundle");
  const built = spawnSync(process.execPath, [
    file("../node_modules/wrangler/bin/wrangler.js"),
    ...withReviewedWranglerEnvironmentFile(["deploy", "--dry-run", "--config", configPath, "--outdir", bundle]),
  ], {
    cwd: root, encoding: "utf8", timeout: 60_000,
    // Without the banner, Wrangler does not ask the npm registry for a newer version.
    env: { ...sanitizedWranglerEnvironment({ PATH: process.env.PATH }), WRANGLER_HIDE_BANNER: "true" },
  });
  // Wrangler exits with 0 when the time limit stops it.
  assert.equal(built.error ?? built.status, 0, `Worker bundle failed: ${built.error?.message ?? built.stderr}`);

  const { compatibility_date } = config;
  server = createTestHarness({ root, workers: [
    { configPath, prebuiltWorkerDir: bundle, secrets: {
      FLEET_TOKEN,
      CP_SIGNUP_TURNSTILE_ENABLED: "true",
      CP_SIGNUP_TURNSTILE_SECRET_KEY: "turnstile-secret",
      CP_SIGNUP_TURNSTILE_SITE_KEY: "turnstile-site-key",
    } },
    { config: { name: "witself-legal", main: file("../../../../web/legal/index.js"), compatibility_date,
      rules: [{ type: "Text", globs: ["**/*.md"] }] } },
    { config: { name: "stand-ins", main: file("./fixtures/workers-runtime-signup-standins.mjs"), compatibility_date,
      kv_namespaces: [{ binding: "KV", id: "directory" }] } },
  ] });
  await server.listen();
  return server;
}

async function start(t, limited) {
  const { answer, received, ...deletes } = standIns(limited);
  // Every fetch of every Worker comes here. It is never put back, so not even a
  // late request can leave the machine.
  globalThis.fetch = answer;
  const server = await startWorkers(t);

  // One step: a request, its answer, and what the stand-ins received meanwhile.
  async function step(status, url, { body, method = body ? "POST" : "GET", bearer, ip = "203.0.113.1", sameSecond } = {}) {
    const response = await server.fetch(new URL(url, ORIGIN).href, {
      method,
      headers: { "CF-Connecting-IP": ip, ...(bearer ? { Authorization: `Bearer ${bearer}` } : {}) },
      ...(body ? { body: JSON.stringify(body) } : {}),
    });
    const text = await response.text();
    const { calls, mails } = received(sameSecond);
    assert.equal(response.status, status, `${url}: ${text}`);
    const json = response.headers.get("Content-Type")?.startsWith("application/json");
    return { body: json ? JSON.parse(text) : text, calls, mails, sent: mails.map(({ to, subject }) => `${to}: ${subject}`) };
  }

  await step(201, "/v1/cells", { bearer: FLEET_TOKEN,
    body: { name: "cell-1", endpoint: "https://cell.invalid", provision_token: PROVISION_TOKEN } });
  const published = await (await server.getWorker("witself-legal").fetch("/legal/versions.json")).json();
  const consent = {
    consent_terms_version: published.terms.version, consent_privacy_version: published.privacy.version,
  };
  return { server, step, received, consent, ...deletes };
}
const codeIn = (mail) => mail.text.match(/^Code: +(\d{3}-\d{3}-\d{3})$/m)[1];

test("a complete hosted sign-up works in the Workers runtime", { timeout: 180_000 }, async (t) => {
  const { server, step, consent } = await start(t);

  // Without the human check, the answer names the page that offers it.
  const unchecked = await step(403, "/v1/accounts", { body: { ...OWNER, ...consent } });
  assert.equal(unchecked.body.error, "turnstile challenge required");
  assert.deepEqual([unchecked.calls, unchecked.sent], [[], []]);
  const challenge = await step(200, unchecked.body.challenge_url);
  assert.match(challenge.body, /data-sitekey="turnstile-site-key"/);

  // With it, one account and one mail.
  const signup = { ...OWNER, ...consent, turnstile_token: "challenge-1" };
  const created = await step(201, "/v1/accounts", { body: signup });
  assert.deepEqual(created.body, {
    schema_version: "witself.v0", provision_id: OWNER.provision_id, replayed: false,
    account_id: "acct_1", operator_id: "opr_1", email: OWNER.email, status: "pending",
    verification_email_sent: true, cell: { name: "cell-1", endpoint: "https://cell.invalid" },
    bootstrap_token: "bootstrap-1",
  });
  assert.deepEqual(created.calls, [
    "human check challenge-1 from 203.0.113.1",
    "GET /v1/version",
    "POST /v1/accounts:provision-exact",
    "POST /v1/accounts/acct_1:events account.email.verify.sent",
  ]);
  assert.deepEqual(created.sent, [`${OWNER.email}: Verify your Witself account`]);

  // The same request again: the same account and no second mail.
  const replay = await step(201, "/v1/accounts", { body: signup });
  assert.deepEqual(replay.body, { ...created.body, replayed: true, bootstrap_token: "bootstrap-2" });
  assert.deepEqual([replay.calls, replay.sent], [["POST /v1/accounts:provision-exact"], []]);

  // Stale consent is refused with the current versions, before the cell. After
  // consenting to those, a new request needs no second human check.
  const ip = "203.0.113.2";
  const second = { email: "second@example.test", display_name: "Second" };
  const { body: refusal, ...stale } = await step(409, "/v1/accounts", { ip, body: { ...second,
    provision_id: "person-2", turnstile_token: "challenge-2",
    consent_terms_version: "2020-01-01", consent_privacy_version: "2020-01-01" } });
  assert.equal(refusal.code, "signup_legal_stale");
  assert.deepEqual([refusal.required_terms_version, refusal.required_privacy_version], Object.values(consent));
  assert.deepEqual([stale.calls, stale.sent], [["human check challenge-2 from 203.0.113.2"], []]);
  const candidate = { provision_id: "person-2-again", ...consent };
  const registered = await step(200, "/v1/account-signups/person-2:reconsent", { ip, body: {
    schema_version: "witself.signup-reconsent.v1", refusal, transition_id: "transition-1", candidate,
    ...second, invite: "" } });
  assert.deepEqual([registered.calls, registered.sent], [[], []]);
  const accepted = await step(201, "/v1/accounts", { ip, body: { ...second, ...candidate } });
  assert.equal(accepted.body.account_id, "acct_2");
  assert.deepEqual(accepted.calls, ["GET /v1/version", "POST /v1/accounts:provision-exact",
    "POST /v1/accounts/acct_2:events account.email.verify.sent"]);
  assert.deepEqual(accepted.sent, [`${second.email}: Verify your Witself account`]);

  // The mailed link verifies the account.
  const link = created.mails[0].text.match(/^ +(\S+\/verify\/[0-9a-f]{64})$/m)[1];
  assert.equal(new URL(link).origin, ORIGIN);
  const verified = await step(200, link);
  assert.match(verified.body, /<h1>Account verified<\/h1>.*acct_1/);
  assert.deepEqual([verified.calls, verified.sent], [["POST /v1/accounts/acct_1:activate"], []]);

  // A mailed recovery code gives new credentials, once.
  const recover = "/v1/accounts/acct_1:recover";
  const asked = await step(200, recover, { body: {} });
  assert.deepEqual(asked.calls, [
    "POST /v1/accounts/acct_1:contact",
    "POST /v1/accounts/acct_1:events recovery.requested",
    "POST /v1/accounts/acct_1:events account.email.recovery.sent",
  ]);
  assert.deepEqual(asked.sent, [`${OWNER.email}: Your Witself recovery code`]);
  const recovery = { body: { code: codeIn(asked.mails[0]) } };
  const recovered = await step(200, recover, recovery);
  assert.deepEqual([recovered.body.account_id, recovered.body.bootstrap_token], ["acct_1", "bootstrap-4"]);
  assert.deepEqual([recovered.calls, recovered.sent], [["POST /v1/accounts/acct_1:recover"], []]);
  const recoveredAgain = await step(401, recover, recovery);
  assert.deepEqual([recoveredAgain.calls, recoveredAgain.sent], [[], []]);

  // A code mailed to the new address moves the account there, once.
  const change = "/v1/accounts/acct_1:change-email";
  const ownerCheck = ["GET /v1/account", "GET /v1/whoami", "GET /v1/operators"];
  const requested = await step(200, change, { bearer: OPERATOR_TOKEN, body: { new_email: NEW_EMAIL } });
  assert.deepEqual(requested.calls, [
    ...ownerCheck,
    "POST /v1/accounts/acct_1:events account.email.change.initiated",
    "POST /v1/accounts/acct_1:events account.email.change.sent",
    "POST /v1/accounts/acct_1:events account.email.change.sent",
  ]);
  assert.deepEqual(requested.sent, [
    `${NEW_EMAIL}: Confirm your new Witself account email`,
    `${OWNER.email}: Security alert: your Witself account email is being changed`,
  ]);
  const confirmation = { bearer: OPERATOR_TOKEN, body: { new_email: NEW_EMAIL, code: codeIn(requested.mails[0]) } };
  const changed = await step(200, change, confirmation);
  assert.equal(changed.body.email, NEW_EMAIL);
  assert.deepEqual(changed.calls, [
    ...ownerCheck,
    "POST /v1/accounts/acct_1:update-email",
    "POST /v1/accounts/acct_1:events account.email.undo.sent",
  ]);
  assert.deepEqual(changed.sent, [`${OWNER.email}: Your Witself account email was changed`]);
  const changedAgain = await step(401, change, confirmation);
  assert.deepEqual([changedAgain.calls, changedAgain.sent], [ownerCheck, []]);

  // The Worker ignores a failed sign-up count, so no answer above shows one.
  const controlPlane = server.getWorker("witself-control-plane");
  const { ACCOUNT_SIGNUP } = await controlPlane.getEnv();
  const observation = ACCOUNT_SIGNUP.get(ACCOUNT_SIGNUP.idFromName("signup-observation"));
  const { counts } = await (await observation.fetch("https://account-signup.internal/observation/snapshot")).json();
  for (const event of ["started", "turnstile_invalid", "provisioned", "email_signup_sent", "verified"]) {
    assert.ok(counts[event] > 0, `sign-up event ${event} was not counted`);
  }
  // No step asked the container, not even one whose failure the Worker ignores.
  assert.deepEqual(await controlPlane.listDurableObjectIds("CONTROL_PLANE"), []);
});

test("a sign-up finished long after it began has the whole time to confirm the address", { timeout: 180_000 }, async (t) => {
  const { server, step, received, consent } = await start(t);
  // An hour in production, six seconds here.
  const seconds = 6;
  const windowPasses = () => new Promise((resolve) => setTimeout(resolve, seconds * 1000));
  const { KV } = await server.getWorker("stand-ins").getEnv();
  await KV.put("config:reaper", JSON.stringify({ enabled: true, ttl_minutes: seconds / 60 }));
  const cleanUp = async () => {
    await server.getWorker("witself-control-plane").scheduled({ cron: "*/5 * * * *", scheduledTime: new Date() });
    return received().calls;
  };

  // The attempt saves the human check and stops: no cell accepts accounts.
  const cell = { bearer: FLEET_TOKEN, method: "PATCH" };
  await step(200, "/v1/cells/cell-1", { ...cell, body: { accepting: false } });
  const signup = { body: { ...OWNER, ...consent, turnstile_token: "challenge-1" } };
  const stopped = await step(503, "/v1/accounts", signup);
  assert.equal(stopped.body.error, "no capacity: no accepting cells");
  await windowPasses();
  await step(200, "/v1/cells/cell-1", { ...cell, body: { accepting: true } });

  // The same request finishes it, and the clean-up leaves the account alone.
  const finished = await step(201, "/v1/accounts", signup);
  assert.match(finished.mails[0].text, /closed automatically after 0\.1 minutes\./);
  assert.deepEqual(await cleanUp(), []);
  await step(200, "/v1/directory/acct_1");
  assert.notEqual(await KV.get("pending:acct_1"), null);

  // Nobody clicks. Then every answer says to sign up again.
  await windowPasses();
  assert.deepEqual(await cleanUp(), ["POST /v1/accounts/acct_1:reap"]);
  assert.equal(await KV.get("pending:acct_1"), null);
  assert.match((await step(404, "/v1/directory/acct_1")).body.error, /was closed: sign up again$/);
  assert.match((await step(410, finished.mails[0].text.match(/\S+\/verify\/[0-9a-f]{64}/)[0])).body, /Sign up again/);
  assert.match((await step(409, "/v1/accounts", signup)).body.error, /is closed: .* repeat the command with --name /);
});

test("a delete that KV holds and then refuses hides no new credentials and no changed address", { timeout: 180_000 }, async (t) => {
  const { step, consent, refuseDeletes, deletesRepeated } = await start(t);
  const created = await step(201, "/v1/accounts", { body: { ...OWNER, ...consent, turnstile_token: "challenge-1" } });
  await step(200, created.mails[0].text.match(/^ +(\S+\/verify\/[0-9a-f]{64})$/m)[1]);

  // The cell has rotated the credentials: the owner gets them, and the retry
  // spends the code.
  const recover = "/v1/accounts/acct_1:recover";
  const asked = await step(200, recover, { body: {} });
  const recovery = { body: { code: codeIn(asked.mails[0]) } };
  refuseDeletes("recover-code:acct_1");
  assert.equal((await step(200, recover, recovery)).body.bootstrap_token, "bootstrap-2");
  await deletesRepeated();
  await step(401, recover, recovery);

  // The cell has moved the address: the owner hears it, and the old address
  // gets its undo link.
  const change = "/v1/accounts/acct_1:change-email";
  const requested = await step(200, change, { bearer: OPERATOR_TOKEN, body: { new_email: NEW_EMAIL } });
  const confirmation = { bearer: OPERATOR_TOKEN, body: { new_email: NEW_EMAIL, code: codeIn(requested.mails[0]) } };
  refuseDeletes("recover:acct_1", "recover-code:acct_1", "emailchange-code:acct_1");
  const changed = await step(200, change, confirmation);
  assert.equal(changed.body.email, NEW_EMAIL);
  assert.deepEqual(changed.sent, [`${OWNER.email}: Your Witself account email was changed`]);
  await deletesRepeated();
  await step(401, change, confirmation);

  // The cell has moved it back: the page says so, and the link is spent.
  const link = changed.mails[0].text.match(/^ +(\S+\/undo-email\/[0-9a-f]{64})$/m)[1];
  const undoKey = createHash("sha256").update(link.split("/").at(-1)).digest("hex");
  refuseDeletes(`undoemail:${undoKey}`, "recover:acct_1", "recover-code:acct_1",
    "emailchange:acct_1", "emailchange-code:acct_1");
  assert.match((await step(200, link)).body, /<h1>Email change reverted<\/h1>/);
  await deletesRepeated();
  await step(404, link);
});

test("an admin that a script revokes and deletes within a second gives its handle back", { timeout: 180_000 }, async (t) => {
  // KV refuses a second put within a second here, but allows a delete.
  const { step } = await start(t, ["put"]);
  const fleet = { bearer: FLEET_TOKEN };
  const { body: { admin } } = await step(201, "/v1/admins", { ...fleet, body: { handle: "alice" } });
  await step(200, `/v1/admins/${admin.admin_id}:revoke`, { ...fleet, method: "POST", sameSecond: true });
  await step(204, `/v1/admins/${admin.admin_id}`, { ...fleet, method: "DELETE" });
  await step(404, `/v1/admins/${admin.admin_id}`, fleet);
  await step(201, "/v1/admins", { ...fleet, body: { handle: "alice" } });
});
