// The other tests run these modules in Node, which accepts requests that the
// Workers runtime refuses. Here they run in workerd, the runtime itself.
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const src = fileURLToPath(new URL("../src/", import.meta.url));
const require = createRequire(import.meta.url);
const workerd = createRequire(require.resolve("wrangler/package.json"))("workerd").default;

const MAIN = `
import { readCanonicalLegal } from "signup-legal.mjs";
import { resolveAgentEmailDomainTXT } from "agent-email-domain-verification.mjs";
const rejects = async (promise, message) => {
  let error;
  try { await promise; } catch (caught) { error = caught; }
  if (error?.message !== message) throw new Error("want " + message + ", got " + error);
};
const equal = (got, want) => {
  if (JSON.stringify(got) !== JSON.stringify(want)) throw new Error("got " + JSON.stringify(got));
};
export default { async test(_controller, env) {
  const legal = await readCanonicalLegal({ LEGAL_DOCUMENTS: env.LEGAL });
  equal([legal.terms, legal.privacy, legal.manifest_sha256.length], ["2026-01-01", "2026-01-02", 64]);
  await rejects(readCanonicalLegal({ LEGAL_DOCUMENTS: env.REDIRECT }), "signup legal authority is unavailable");
  const name = "_witself-verification.customer.example";
  const dns = await resolveAgentEmailDomainTXT(name, (url, init) => env.DNS.fetch(url, init));
  equal(dns.answers, ["value"]);
  await rejects(resolveAgentEmailDomainTXT(name, (url, init) => env.REDIRECT.fetch(url, init)),
    "DNS ownership resolver is temporarily unavailable");
} };
`;
const LEGAL = `export default { fetch() { return Response.json({
  terms: { version: "2026-01-01", path: "/legal/terms" },
  privacy: { version: "2026-01-02", path: "/legal/privacy" },
}); } };`;
const DNS = `export default { fetch(request) {
  const name = new URL(request.url).searchParams.get("name");
  return Response.json({ Status: 0, TC: false, Question: [{ name, type: 16 }],
    Answer: [{ name, type: 16, TTL: 300, data: '"value"' }] });
} };`;
// The redirect and its target both carry a usable legal document, so following
// the redirect would pass, and so would reading its body despite the status.
const REDIRECT = `export default { fetch(request) {
  const moved = new URL(request.url).pathname === "/moved";
  return Response.json({
    terms: { version: "2026-01-01", path: "/legal/terms" },
    privacy: { version: "2026-01-02", path: "/legal/privacy" },
  }, moved ? {} : { status: 302, headers: { Location: "https://legal.internal/moved" } });
} };`;

test("canonical legal and DNS reads work in the Workers runtime and refuse redirects", (t) => {
  const dir = mkdtempSync(join(tmpdir(), "witself-workerd-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const template = readFileSync(new URL("../wrangler.template.jsonc", import.meta.url), "utf8");
  const date = template.match(/"compatibility_date": "(\d{4}-\d{2}-\d{2})"/)[1];
  const files = { "main.mjs": MAIN, "legal.mjs": LEGAL, "dns.mjs": DNS, "redirect.mjs": REDIRECT };
  for (const name of ["signup-legal.mjs", "agent-email-domain-verification.mjs"]) {
    files[name] = readFileSync(join(src, name), "utf8");
  }
  for (const [name, text] of Object.entries(files)) writeFileSync(join(dir, name), text);
  const module = (name) => `(name = "${name}", esModule = embed "${name}")`;
  const worker = (name, modules, bindings = "") => `(name = "${name}", worker = (compatibilityDate = "${date}",
    modules = [${modules.map(module).join(", ")}], bindings = [${bindings}]))`;
  writeFileSync(join(dir, "config.capnp"), `using Workerd = import "/workerd/workerd.capnp";
const config :Workerd.Config = (services = [
  ${worker("main", ["main.mjs", "signup-legal.mjs", "agent-email-domain-verification.mjs"],
    ["LEGAL", "DNS", "REDIRECT"].map((n) => `(name = "${n}", service = "${n.toLowerCase()}")`).join(", "))},
  ${worker("legal", ["legal.mjs"])}, ${worker("dns", ["dns.mjs"])}, ${worker("redirect", ["redirect.mjs"])},
]);`);
  const run = spawnSync(workerd, ["test", join(dir, "config.capnp")], { encoding: "utf8", timeout: 60_000 });
  assert.equal(run.status, 0, `workerd: ${run.error ?? ""} ${run.stderr}`);
  assert.match(run.stderr, /\[ PASS \]/);
});

test("no Worker source asks for the redirect mode that the Workers runtime refuses", () => {
  const root = new URL("../../", import.meta.url);
  let read = 0;
  for (const worker of readdirSync(root, { withFileTypes: true }).filter((entry) => entry.isDirectory())) {
    const dir = new URL(`${worker.name}/src/`, root);
    for (const name of readdirSync(dir, { recursive: true })) {
      if (!/\.m?js$/.test(name)) continue;
      read++;
      assert.doesNotMatch(readFileSync(new URL(name, dir), "utf8"), /redirect:\s*["'`]error["'`]/, `${worker.name}/src/${name}`);
    }
  }
  assert.ok(read > 10, `read ${read} source files`);
});
