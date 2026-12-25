// The control plane as workers-runtime-realm-email.test.mjs runs it: the real
// Worker, whose realm-email registry also has a clock the test moves, and lets
// the test run its alarm and write rows as an earlier version stored them. The
// customer domains take over alias changes, but never finish doing so.
import {
  DurableRealmEmailAliasRegistry,
} from "../../src/realm-email-alias-runtime.mjs";
import { AgentEmailDomainRegistry as DomainRegistry } from "../../src/index.js";

export * from "../../src/index.js";
export { default } from "../../src/index.js";

export class AgentEmailDomainRegistry extends DomainRegistry {
  async fetch(request) {
    const { pathname } = new URL(request.url);
    if (!pathname.startsWith("/route/alias-convergence/")) return super.fetch(request);
    const { source_fingerprint } = await request.json();
    return Response.json({ complete: false, source_fingerprint }, { status: 202 });
  }
}

let skew = 0;

export class RealmEmailAliasRegistry extends DurableRealmEmailAliasRegistry {
  constructor(ctx, env) {
    super(ctx, env, { now: () => new Date(Date.now() + skew) });
  }

  async fetch(request) {
    const { pathname } = new URL(request.url);
    if (!pathname.startsWith("/test/")) return super.fetch(request);
    const { advance = 0, puts = [], deletes = [], prefix = "" } = await request.json();
    skew += advance;
    for (const [key, value] of puts) await this.storage.put(key, value);
    for (const key of deletes) await this.storage.delete(key);
    if (pathname === "/test/alarm") await this.alarm();
    if (pathname === "/test/lose-alarm") await this.storage.deleteAlarm();
    if (pathname === "/test/alarm-is-set") return Response.json(await this.storage.getAlarm() !== null);
    return Response.json([...await this.storage.list({ prefix })]);
  }
}
