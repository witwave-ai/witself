// Workers KV refuses more than one write per second to the same key
// (https://developers.cloudflare.com/kv/api/write-key-value-pairs/). In-memory
// fakes accept any rate, so a request that writes one key twice passes with
// them and fails in production. This makes an existing fake refuse as KV does.
// The documentation does not say whether a delete counts; here it does, unless
// a test asks for the other reading.
//
// Tests send requests within milliseconds that people send seconds apart, so
// they call the returned function before each request.
export function limitKeyWrites(kv, limited = ["put", "delete"]) {
  const written = new Map();
  for (const name of limited) {
    const write = kv[name]?.bind(kv);
    if (!write) continue;
    kv[name] = async (key, ...rest) => {
      if (Date.now() - written.get(key) < 1000) {
        throw new Error(`KV ${name.toUpperCase()} failed: 429 Too Many Requests`);
      }
      written.set(key, Date.now());
      return write(key, ...rest);
    };
  }
  return () => written.clear();
}
