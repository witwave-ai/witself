// The adapter of workers-runtime.test.mjs: the real Worker and its real Durable
// Objects in workerd, with stand-ins for the mail sender and the rate limiter.
import { WorkerEntrypoint } from "cloudflare:workers";
import {
  OutboundReceipt as Receipt,
  ProviderRoute as Route,
} from "index.js";

export { default } from "index.js";

// Lets a test read an object's storage, count how often it was emptied, and give
// it the storage that an earlier release or seven days would have left behind.
const withStorage = (Base) => class extends Base {
  constructor(state, env) {
    super(state, env);
    const { storage } = state;
    const deleteAll = storage.deleteAll.bind(storage);
    this.emptied = 0;
    storage.deleteAll = () => {
      this.emptied += 1;
      return deleteAll();
    };
  }

  async fetch(request) {
    const { storage } = this.state;
    if (new URL(request.url).pathname !== "/test/storage") return super.fetch(request);
    if (request.method === "PUT") {
      const { values, alarm } = await request.json();
      for (const [key, value] of Object.entries(values)) await storage.put(key, value);
      if (alarm === null) await storage.deleteAlarm();
      else await storage.setAlarm(alarm);
    }
    return Response.json({
      values: Object.fromEntries(await storage.list()),
      alarm: await storage.getAlarm(),
      emptied: this.emptied,
    });
  }
};
export class OutboundReceipt extends withStorage(Receipt) {}
export class ProviderRoute extends withStorage(Route) {}

const sent = [];
export class Mail extends WorkerEntrypoint {
  // Email Sending refuses an address outside the verified domain, and it never
  // answers in the same instant.
  async send({ from, subject }) {
    if (!from.endsWith("@send.witmail.net")) {
      throw Object.assign(new Error("sender not verified"), { code: "E_SENDER_NOT_VERIFIED" });
    }
    await scheduler.wait(5);
    sent.push(subject);
    return { messageId: `provider-message-${sent.length}` };
  }

  sentCount(subject) {
    return sent.filter((each) => each === subject).length;
  }
}

export class Limiter extends WorkerEntrypoint {
  limit({ key }) {
    if (typeof key !== "string" || key === "") throw new TypeError("a rate limit needs a key");
    return { success: true };
  }
}
