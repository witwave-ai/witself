// Deleting a revoked admin through the Worker's real fetch handler, when KV
// refuses a write half way. The delete must be repeatable, and it must give the
// handle back.
import assert from "node:assert/strict";
import { timingSafeEqual as nodeTimingSafeEqual } from "node:crypto";
import { register } from "node:module";
import test from "node:test";

import { limitKeyWrites } from "./fixtures/kv-write-limit.mjs";

register(new URL("./fixtures/cloudflare-containers-loader.mjs", import.meta.url));
const worker = (await import("../src/index.js")).default;
// Workers has it, Node does not.
if (typeof crypto.subtle.timingSafeEqual !== "function") {
  Object.defineProperty(Object.getPrototypeOf(crypto.subtle), "timingSafeEqual", { value: nodeTimingSafeEqual });
}

class KVFake {
  map = new Map();
  writes = [];
  refuse = () => false;

  async get(key, opts) {
    const raw = this.map.get(key) ?? null;
    return raw && opts?.type === "json" ? JSON.parse(raw) : raw;
  }

  write(name, key) {
    this.writes.push(`${name} ${key.split(":")[0]}`);
    if (this.refuse(this.writes.length)) throw new Error(`KV ${name.toUpperCase()} failed: 500`);
  }

  async put(key, value) {
    this.write("put", key);
    this.map.set(key, value);
  }

  async delete(key) {
    this.write("delete", key);
    this.map.delete(key);
  }
}

function setup(limited) {
  const kv = new KVFake();
  const nextSecond = limitKeyWrites(kv, limited);
  const call = async (method, path, body) => {
    kv.writes = [];
    // Cloudflare answers 500 for a Worker that throws.
    const response = await worker.fetch(new Request(`https://cp.test.invalid/v1/admins${path}`, {
      method, headers: { Authorization: "Bearer fleet-token" }, ...(body ? { body: JSON.stringify(body) } : {}),
    }), { DIRECTORY: kv, FLEET_TOKEN: "fleet-token" }, {}).catch((error) => new Response(error.message, { status: 500 }));
    const text = await response.text();
    return { status: response.status, body: response.status < 300 && text ? JSON.parse(text) : text };
  };
  const mint = async (handle = "alice") => {
    nextSecond();
    return call("POST", "", { handle });
  };
  return { kv, call, mint, nextSecond };
}

async function revokedAdmin(harness) {
  const { body: { admin: { admin_id: id } } } = await harness.mint();
  harness.nextSecond();
  assert.equal((await harness.call("POST", `/${id}:revoke`)).status, 200);
  return id;
}
const left = ({ kv }) => [...kv.map.keys()].filter((key) => !key.startsWith("adminrev:"));

test("revoke and delete within one second give the handle back, whether or not KV counts deletes", async () => {
  for (const [limited, first] of [[["put"], 204], [["put", "delete"], 500]]) {
    const harness = setup(limited);
    const id = await revokedAdmin(harness);
    assert.equal((await harness.call("DELETE", `/${id}`)).status, first);
    if (first !== 204) {
      harness.nextSecond();
      assert.equal((await harness.call("DELETE", `/${id}`)).status, 204, "a repeated delete must finish");
    }
    assert.deepEqual(left(harness), []);
    assert.equal((await harness.mint()).status, 201);
  }
});

test("a delete that KV refuses at any step can be repeated", async () => {
  const steps = ["delete admintok", "delete adminh", "delete admin"];
  for (let refused = 1; refused <= steps.length; refused += 1) {
    const harness = setup();
    const id = await revokedAdmin(harness);
    harness.nextSecond();
    harness.kv.refuse = (number) => number === refused;
    assert.equal((await harness.call("DELETE", `/${id}`)).status, 500);
    assert.deepEqual(harness.kv.writes, steps.slice(0, refused));
    harness.kv.refuse = () => false;
    harness.nextSecond();
    assert.equal((await harness.call("DELETE", `/${id}`)).status, 204, steps[refused - 1]);
    assert.deepEqual(left(harness), []);
    assert.equal((await harness.mint()).status, 201);
  }
});

test("a repeated delete leaves the handle to the admin who holds it by now", async () => {
  const harness = setup();
  const id = await revokedAdmin(harness);
  harness.nextSecond();
  harness.kv.refuse = (number) => number === 3;
  assert.equal((await harness.call("DELETE", `/${id}`)).status, 500);
  harness.kv.refuse = () => false;
  const next = await harness.mint();
  assert.equal(next.status, 201);
  harness.nextSecond();
  assert.equal((await harness.call("DELETE", `/${id}`)).status, 204);
  assert.equal(JSON.parse(harness.kv.map.get("adminh:alice")).admin_id, next.body.admin.admin_id);
  assert.equal((await harness.mint()).status, 409);
});

test("a delete after a revoke that was cut short writes the missing tombstone", async () => {
  const harness = setup();
  const { body: { admin } } = await harness.mint();
  harness.nextSecond();
  harness.kv.refuse = (number) => number === 2;
  assert.equal((await harness.call("POST", `/${admin.admin_id}:revoke`)).status, 500);
  assert.deepEqual(harness.kv.writes, ["put admin", "put adminrev"]);
  harness.kv.refuse = () => false;
  harness.nextSecond();
  assert.equal((await harness.call("DELETE", `/${admin.admin_id}`)).status, 204);
  assert.equal([...harness.kv.map.keys()].filter((key) => key.startsWith("adminrev:")).length, 1);
});
