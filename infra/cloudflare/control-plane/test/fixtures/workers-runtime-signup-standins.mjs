// The stand-in Worker of workers-runtime-signup.test.mjs. It runs in workerd
// beside the control plane and takes the place of two of its bindings. Its own
// fetches never leave the machine: the test answers them.
import { WorkerEntrypoint } from "cloudflare:workers";

async function ask(url, method, body) {
  const response = await fetch(url, { method, body });
  if (!response.ok) throw new Error(await response.text());
}

// DIRECTORY. The local KV keeps the data, but it accepts every write rate, so
// each write first asks the test, which refuses as production KV does.
export class Directory extends WorkerEntrypoint {
  get(...args) {
    return this.env.KV.get(...args);
  }

  list(...args) {
    return this.env.KV.list(...args);
  }

  async put(key, ...args) {
    await ask(`https://kv.invalid/${encodeURIComponent(key)}`, "PUT");
    return this.env.KV.put(key, ...args);
  }

  async delete(key) {
    await ask(`https://kv.invalid/${encodeURIComponent(key)}`, "DELETE");
    return this.env.KV.delete(key);
  }
}

// EMAIL.
export class Mail extends WorkerEntrypoint {
  send(message) {
    return ask("https://mail.invalid/", "POST", JSON.stringify(message));
  }
}

export default {
  fetch: () => new Response(null, { status: 404 }),
};
