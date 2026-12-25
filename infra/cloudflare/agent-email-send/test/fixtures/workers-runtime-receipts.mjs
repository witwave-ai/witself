// The checks of workers-runtime.test.mjs. They run in workerd as a cell does,
// with signed requests to the adapter Worker.
import assert from "node:assert/strict";
import { HEADERS, DISPATCH_SCHEMA, RECEIPT_REPLAY_AUDIENCE, sha256Hex, signatureInput } from "signature.mjs";

const ACCOUNT = "acc_aaaaaaaaaaaaaaaa";
const KEY_ID = "founder-cell";
const WEEK = 7 * 24 * 60 * 60 * 1000;

function envelope(sendId) {
  return new TextEncoder().encode(JSON.stringify({
    schema_version: DISPATCH_SCHEMA,
    send_id: sendId,
    account_id: ACCOUNT,
    realm_id: "realm_aaaaaaaaaaaaaaaa",
    agent_id: "agent_aaaaaaaaaaaaaaaa",
    from: "scott.aaaaaaaaaaaaaaaa@send.witmail.net",
    reply_to: "scott.aaaaaaaaaaaaaaaa@witmail.net",
    to: "person@example.com",
    subject: sendId,
    text: "Plain text",
  }));
}

async function call(env, path, audience, sendId) {
  const body = envelope(sendId);
  const digest = await sha256Hex(body);
  const timestamp = new Date().toISOString();
  const key = await crypto.subtle.importKey("jwk", JSON.parse(env.PRIVATE_KEY), { name: "Ed25519" }, false, ["sign"]);
  const signature = await crypto.subtle.sign({ name: "Ed25519" }, key,
    signatureInput({ version: DISPATCH_SCHEMA, timestamp, keyId: KEY_ID, audience, digest }));
  const response = await env.ADAPTER.fetch(`https://adapter.internal${path}`, {
    method: "POST",
    headers: {
      "CF-Connecting-IP": "192.0.2.10",
      [HEADERS.version]: DISPATCH_SCHEMA,
      [HEADERS.timestamp]: timestamp,
      [HEADERS.keyId]: KEY_ID,
      [HEADERS.audience]: audience,
      [HEADERS.digest]: digest,
      [HEADERS.signature]: Buffer.from(signature).toString("base64"),
    },
    body,
  }).catch((error) => new Response(JSON.stringify({ thrown: error.message }), { status: 500 }));
  return { status: response.status, ...(await response.json()) };
}
const dispatch = (env, sendId) => call(env, "/v1/dispatch", "witself-agent-email-send", sendId);
const replay = (env, sendId) => call(env, "/v1/dispatch:receipt-replay", RECEIPT_REPLAY_AUDIENCE, sendId);

const receipt = (env, sendId) => env.RECEIPTS.get(env.RECEIPTS.idFromName(sendId));
const route = (env, messageId) => env.PROVIDER_ROUTES.get(env.PROVIDER_ROUTES.idFromName(messageId));
async function storage(object, content) {
  const response = await object.fetch("https://object.internal/test/storage",
    content && { method: "PUT", body: JSON.stringify(content) });
  return response.json();
}
const EMPTY = { values: {}, alarm: null, emptied: 1 };
async function emptied(object) {
  let now;
  for (let waited = 0; waited < 15_000; waited += 100) {
    now = await storage(object);
    if (now.emptied > 0) break;
    await scheduler.wait(100);
  }
  return now;
}

// A receipt whose seven days are over, as the current release stores it. Its
// alarm is gone, because the platform gives up on an alarm that keeps failing.
async function leaveExpired(env, sendId, state) {
  const digest = await sha256Hex(envelope(sendId));
  const expired = {
    digest,
    signer_key_id: KEY_ID,
    state: "provider_started",
    provider_call_started_count: 1,
    verified_replay_count: 0,
    started_at: new Date(Date.now() - WEEK - 60_000).toISOString(),
    expires_at: new Date(Date.now() - 60_000).toISOString(),
  };
  if (state === "accepted") {
    Object.assign(expired, {
      state, status: 200, route_pending: false, route_attempts: 0,
      provider_message_id: `old-${sendId}`,
      route: { schema_version: "witself.agent-email-provider-route.v1", send_id: sendId,
        account_id: ACCOUNT, realm_id: "realm_aaaaaaaaaaaaaaaa", signer_key_id: KEY_ID },
      response: { schema_version: "witself.agent-email-dispatch-response.v1", send_id: sendId,
        state, provider: "cloudflare_email_sending", provider_message_id: `old-${sendId}` },
      completed_at: expired.started_at,
    });
  }
  await storage(receipt(env, sendId), { values: { receipt: expired }, alarm: null });
  return expired;
}

// After seven days the platform's own alarm removes the receipt.
export const alarm = { async test(_controller, env) {
  const sendId = "esnd_alarm";
  const before = Date.now();
  assert.equal((await dispatch(env, sendId)).status, 200);
  assert.equal((await dispatch(env, sendId)).status, 200);
  assert.equal(await env.MAIL.sentCount(sendId), 1, "a replay must not send again");
  const { values, alarm: expiry } = await storage(receipt(env, sendId));
  assert.equal(expiry, Date.parse(values.receipt.expires_at));
  assert.ok(expiry >= before + WEEK && expiry <= Date.now() + WEEK);
  const soon = Date.now() + 300;
  values.receipt.expires_at = new Date(soon).toISOString();
  await storage(receipt(env, sendId), { values, alarm: soon });
  assert.deepEqual(await emptied(receipt(env, sendId)), EMPTY, "the expiry alarm must remove the receipt");
} };

// An expired receipt without an alarm goes away with the first request that
// meets it. That request still learns the known result and sends nothing.
export const touch = { async test(_controller, env) {
  await leaveExpired(env, "esnd_touch", "accepted");
  const known = await dispatch(env, "esnd_touch");
  assert.deepEqual([known.status, known.provider_message_id], [200, "old-esnd_touch"],
    "a request that meets an expired receipt must get its result");
  assert.equal(await env.MAIL.sentCount("esnd_touch"), 0);
  assert.deepEqual(await storage(receipt(env, "esnd_touch")), EMPTY);

  await leaveExpired(env, "esnd_proof", "accepted");
  const proof = await replay(env, "esnd_proof");
  assert.deepEqual([proof.status, proof.error_code], [404, "receipt_missing"]);
  assert.deepEqual(await storage(receipt(env, "esnd_proof")), EMPTY);
} };

// Requests that arrive while an expired receipt is removed. The first one that
// finds no receipt sends and stores a new one, which must survive. So no second
// request may still meet the old receipt: its removal could come too late.
export const together = { async test(_controller, env) {
  for (let round = 0; round < 25; round++) {
    const sendId = `esnd_together${round}`;
    const { digest } = await leaveExpired(env, sendId, "provider_started");
    // Straight to the object, so that they wait for each other there.
    const answers = await Promise.all(Array.from({ length: 12 }, async () => {
      const response = await receipt(env, sendId).fetch("https://receipt.internal/dispatch", {
        method: "POST",
        headers: { "X-Witself-Verified-Digest": digest, "X-Witself-Verified-Key-Id": KEY_ID },
        body: envelope(sendId),
      });
      return { status: response.status, ...(await response.json()) };
    }));
    const { values, alarm: expiry, emptied: removals } = await storage(receipt(env, sendId));
    assert.equal(removals, 1, "only one request may meet the expired receipt");
    assert.equal(await env.MAIL.sentCount(sendId), 1, "a new receipt must prevent a second mail");
    assert.equal(values.receipt?.state, "accepted", "the new receipt must survive");
    assert.equal(expiry, Date.parse(values.receipt.expires_at));
    const accepted = answers.filter(({ status }) => status === 200);
    assert.ok(accepted.length > 0);
    for (const answer of accepted) {
      assert.equal(answer.provider_message_id, values.receipt.provider_message_id);
    }
  }
} };

// No request may ever meet an old expired receipt again. Its provider route is
// the one record that names it, and takes it along at its own 400-day expiry.
export const leftover = { async test(_controller, env) {
  const { provider_message_id, route: value } = await leaveExpired(env, "esnd_leftover", "accepted");
  await dispatch(env, "esnd_kept");
  const { values: kept } = await storage(receipt(env, "esnd_kept"));
  for (const [messageId, stored] of [
    [provider_message_id, value],
    [kept.receipt.provider_message_id, kept.receipt.route],
  ]) {
    await storage(route(env, messageId), { values: { route: stored }, alarm: Date.now() + 300 });
    assert.deepEqual(await emptied(route(env, messageId)), EMPTY, "a route expires on its own");
  }
  assert.deepEqual(await storage(receipt(env, "esnd_leftover")), EMPTY, "the route must take its expired receipt along");
  assert.deepEqual((await storage(receipt(env, "esnd_kept"))).values, kept, "a live receipt must stay");
} };
