// The other tests run the adapter in Node against storage that they imitate.
// Here the real Worker and its real Durable Objects run in workerd.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { generateKeyPairSync } from "node:crypto";
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const require = createRequire(import.meta.url);
const workerd = createRequire(require.resolve("wrangler/package.json"))("workerd").default;
const template = JSON.parse(readFileSync(new URL("../wrangler.template.jsonc", import.meta.url), "utf8"));
const sources = readdirSync(new URL("../src/", import.meta.url));

const module = (name) => `(name = "${name}", esModule = embed "${name}")`;
const text = (name, value) => `(name = "${name}", text = ${JSON.stringify(value)})`;
const object = (binding, name, service) =>
  `(name = "${binding}", durableObjectNamespace = (className = "${name}"${service ? `, serviceName = "${service}"` : ""}))`;
const entrypoint = (binding, name) => `(name = "${binding}", service = (name = "adapter", entrypoint = "${name}"))`;

function run(t, services, ...filter) {
  const dir = mkdtempSync(join(tmpdir(), "witself-workerd-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  for (const name of sources) copyFileSync(new URL(`../src/${name}`, import.meta.url), join(dir, name));
  for (const name of ["workers-runtime-adapter.mjs", "workers-runtime-receipts.mjs"]) {
    copyFileSync(new URL(`./fixtures/${name}`, import.meta.url), join(dir, name));
  }
  writeFileSync(join(dir, "idle.mjs"), "export default { test() {} };");
  // On disk, because workerd's in-memory storage allows a deleteAll() inside a
  // transaction, which SQLite storage and so production refuses.
  mkdirSync(join(dir, "storage"));
  const config = join(dir, "config.capnp");
  writeFileSync(config, `using Workerd = import "/workerd/workerd.capnp";
const config :Workerd.Config = (services = [${services.join(",\n")},
  (name = "storage", disk = (path = ${JSON.stringify(join(dir, "storage"))}, writable = true))]);`);
  const result = spawnSync(workerd, ["test", config, ...filter], { encoding: "utf8", timeout: 60_000 });
  assert.equal(result.status, 0, `workerd: ${result.error ?? ""} ${result.stderr}`);
  assert.match(result.stderr, /\[ PASS \]/);
}

function worker(name, main, bindings, extra = "") {
  const modules = [main, ...sources.filter((source) => source !== main)];
  return `(name = "${name}", worker = (compatibilityDate = "${template.compatibility_date}",
    modules = [${modules.map(module).join(", ")}],
    durableObjectNamespaces = [${template.migrations.flatMap((each) => each.new_sqlite_classes)
      .map((each) => `(className = "${each}", uniqueKey = "${each}", enableSql = true)`).join(", ")}],
    durableObjectStorage = (localDisk = "storage"), bindings = [${bindings.join(", ")}]${extra}))`;
}
const objects = template.durable_objects.bindings;

test("the adapter starts in the Workers runtime", (t) => {
  run(t, [
    worker("adapter", "index.js", objects.map((each) => object(each.name, each.class_name))),
    `(name = "idle", worker = (compatibilityDate = "${template.compatibility_date}", modules = [${module("idle.mjs")}]))`,
  ]);
});

for (const [name, check] of [
  ["a send receipt is removed by its alarm after seven days", "alarm"],
  ["an expired receipt that lost its alarm goes away with the next request", "touch"],
  ["removing an expired receipt never removes the new one", "together"],
  ["an expired receipt that nobody asks for goes away with its provider route", "leftover"],
]) {
  test(name, (t) => {
    const { publicKey, privateKey } = generateKeyPairSync("ed25519");
    const signers = { "founder-cell": {
      public_key: Buffer.from(publicKey.export({ format: "jwk" }).x, "base64url").toString("base64"),
      account_ids: ["acc_aaaaaaaaaaaaaaaa"],
    } };
    run(t, [
      worker("adapter", "workers-runtime-adapter.mjs", [
        ...objects.map((each) => object(each.name, each.class_name)),
        entrypoint("EMAIL", "Mail"), entrypoint("DISPATCH_FRONTDOOR_LIMITER", "Limiter"),
        ...Object.entries({
          ...template.vars, DISPATCH_ENABLED: "true", RECEIPT_REPLAY_ENABLED: "true",
          DISPATCH_SIGNERS_JSON: JSON.stringify(signers),
        }).map(([key, value]) => text(key, value)),
      ]),
      `(name = "cell", worker = (compatibilityDate = "${template.compatibility_date}",
        modules = [${module("workers-runtime-receipts.mjs")}, ${module("signature.mjs")}],
        bindings = [(name = "ADAPTER", service = "adapter"), ${entrypoint("MAIL", "Mail")},
          ${objects.map((each) => object(each.name, each.class_name, "adapter")).join(", ")},
          ${text("PRIVATE_KEY", JSON.stringify(privateKey.export({ format: "jwk" })))}]))`,
    ], `cell:${check}`);
  });
}
