import { deliveryBounded } from "./entitlement-delivery-metrics.mjs";
import { readCanonicalLegal } from "./signup-legal.mjs";

export const SIGNUP_OBSERVATION_OBJECT = "signup-observation";
export const SIGNUP_OBSERVATION_KEY = "config:signup_observation";
export const SIGNUP_LEGAL_OBSERVATION_KEY = "config:signup_legal_observation";
// Two missed five-minute ticks are tolerated; an older answer proves nothing.
const SIGNUP_LEGAL_MAX_AGE_MS = 15 * 60_000;
export const SIGNUP_CLOSED_OBSERVATION = "signup_closed";
const STORAGE_KEY = "observation:counts";
// This closed table is the only source of persisted keys, metric names and
// labels. Neither requests nor stored documents contribute label values.
const OBSERVATIONS = [
  ["started", "witself_signup_events_total", '{event="started"}', "Signup lifecycle observations since the singleton was created."],
  ["provisioned", "witself_signup_events_total", '{event="provisioned"}'],
  ["provision_failed", "witself_signup_events_total", '{event="provision_failed"}'],
  ["verified", "witself_signup_events_total", '{event="verified"}'],
  ["quota_per_ip", "witself_signup_denials_total", '{reason="quota_per_ip"}', "Signup denial observations since the singleton was created."],
  ["quota_global", "witself_signup_denials_total", '{reason="quota_global"}'],
  ["turnstile_invalid", "witself_signup_denials_total", '{reason="turnstile_invalid"}'],
  ["turnstile_unavailable", "witself_signup_denials_total", '{reason="turnstile_unavailable"}'],
  [SIGNUP_CLOSED_OBSERVATION, "witself_signup_denials_total", '{reason="signup_closed"}'],
  ["email_signup_sent", "witself_signup_verification_email_total", '{context="signup",outcome="sent"}', "Verification email send observations since the singleton was created."],
  ["email_signup_failed", "witself_signup_verification_email_total", '{context="signup",outcome="failed"}'],
  ["email_resend_sent", "witself_signup_verification_email_total", '{context="resend",outcome="sent"}'],
  ["email_resend_failed", "witself_signup_verification_email_total", '{context="resend",outcome="failed"}'],
];
const KEYS = OBSERVATIONS.map(([key]) => key);
// A count added after the singleton's first write is optional: it is stored,
// published and exported only once counted, so counts that never saw it stay
// byte-identical in storage, snapshots, documents and metrics.
const OPTIONAL_KEYS = new Set([SIGNUP_CLOSED_OBSERVATION]);
const REQUIRED_KEYS = KEYS.filter((key) => !OPTIONAL_KEYS.has(key));
const fields = (value, keys) => value !== null && typeof value === "object" &&
  !Array.isArray(value) && Object.keys(value).length === keys.length &&
  keys.every((key) => Object.hasOwn(value, key));
const count = (value) => Number.isSafeInteger(value) && value >= 0;
const record = (value) => value !== null && typeof value === "object" && !Array.isArray(value);
const presentKeys = (value) => KEYS.filter((key) => !OPTIONAL_KEYS.has(key) || Object.hasOwn(value, key));
const countsValid = (value) => record(value) && fields(value, presentKeys(value)) &&
  presentKeys(value).every((key) => count(value[key]));
const timestamp = (value) => typeof value === "string" &&
  /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z$/.test(value) &&
  Number.isFinite(Date.parse(value)) && new Date(value).toISOString() === value;
const pickCounts = (value) => Object.fromEntries(presentKeys(value).map((key) => [key, value[key]]));

export const isSignupObservationKey = (key) => KEYS.includes(key);

export async function signupObservationSnapshot(storage) {
  const stored = await storage.get(STORAGE_KEY);
  if (stored === undefined) return Object.fromEntries(REQUIRED_KEYS.map((key) => [key, 0]));
  // Corruption must fail closed, never replace real totals with zeros.
  if (!countsValid(stored)) throw new Error("invalid signup observation counts");
  return pickCounts(stored);
}

export async function recordSignupObservationCount(transaction, key) {
  if (!isSignupObservationKey(key)) throw new Error("unknown signup observation key");
  const counts = await signupObservationSnapshot(transaction);
  const current = counts[key] ?? 0;
  if (current === Number.MAX_SAFE_INTEGER) throw new Error("signup observation count exhausted");
  await transaction.put(STORAGE_KEY, pickCounts({ ...counts, [key]: current + 1 }));
}

export async function recordSignupObservation(env, key, { timeoutMs = 1000 } = {}) {
  try {
    if (!isSignupObservationKey(key) || !env.ACCOUNT_SIGNUP) return;
    const stub = env.ACCOUNT_SIGNUP.get(env.ACCOUNT_SIGNUP.idFromName(SIGNUP_OBSERVATION_OBJECT));
    await deliveryBounded((signal) => stub.fetch(new Request(
      "https://account-signup.internal/observation/record", {
        method: "POST", headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ key }), signal,
      },
    )), timeoutMs);
  } catch {
    // Observations must never alter a signup, verify or resend response.
  }
}

const snapshotValid = (value) => fields(value, ["schema_version", "counts"]) &&
  value.schema_version === 1 && countsValid(value.counts);
const rawJSON = (raw) => {
  if (typeof raw !== "string" || raw.length > 4096 || new TextEncoder().encode(raw).length > 4096) return null;
  try { return JSON.parse(raw); } catch { return null; }
};
const documentValid = (value) => {
  if (!fields(value, ["schema_version", "observed_at", "counts", "pending"]) ||
      value.schema_version !== 1 || !countsValid(value.counts) ||
      !timestamp(value.observed_at) || Date.parse(value.observed_at) > Date.now() + 60_000 ||
      !fields(value.pending, ["accounts", "oldest_created_at", "complete"])) return false;
  const pending = value.pending;
  if ((pending.accounts !== null && !count(pending.accounts)) || typeof pending.complete !== "boolean" ||
      (pending.oldest_created_at !== null && (!timestamp(pending.oldest_created_at) ||
        Date.parse(pending.oldest_created_at) > Date.parse(value.observed_at))) ||
      (pending.accounts === null && (pending.oldest_created_at !== null || pending.complete)) ||
      (pending.accounts === 0 && pending.oldest_created_at !== null)) return false;
  return true;
};

async function scanPending(directory, signal) {
  // Stop starting reads before the outer ten-second guard so a settled scan
  // can publish partial coverage without overlapping an outstanding KV call.
  const deadline = Date.now() + 8000;
  const pending = { accounts: null, oldest_created_at: null, complete: false };
  try {
    // One page keeps the KV list cost fixed. An incomplete page remains an
    // explicitly partial scan, even if it contains fewer than 500 keys.
    const page = await directory.list({ prefix: "pending:", limit: 1000 });
    signal.throwIfAborted();
    if (!Array.isArray(page?.keys) || typeof page.list_complete !== "boolean") return pending;
    pending.accounts = 0;
    let processed = 0;
    for (const key of page.keys) {
      if (processed === 500 || Date.now() >= deadline) return pending;
      signal.throwIfAborted();
      const value = await directory.get(key.name, { type: "json" });
      signal.throwIfAborted();
      processed += 1;
      if (value === null) continue;
      pending.accounts += 1;
      const created = typeof value?.created_at === "string" ? Date.parse(value.created_at) : NaN;
      if (Number.isFinite(created)) {
        const iso = new Date(created).toISOString();
        if (pending.oldest_created_at === null || iso < pending.oldest_created_at) pending.oldest_created_at = iso;
      }
    }
    pending.complete = page.list_complete && Date.now() < deadline;
  } catch {
    // A settled failure permits the next sequential write. A deadline abort
    // propagates so a still-running, unabortable KV call cannot overlap it.
    signal.throwIfAborted();
  }
  return pending;
}

export async function runScheduledSignupObservation(env) {
  try {
    if (!env.ACCOUNT_SIGNUP || !env.DIRECTORY) return;
    const stub = env.ACCOUNT_SIGNUP.get(env.ACCOUNT_SIGNUP.idFromName(SIGNUP_OBSERVATION_OBJECT));
    const snapshot = await deliveryBounded(async (signal) => {
      const response = await stub.fetch(new Request("https://account-signup.internal/observation/snapshot", { signal }));
      signal.throwIfAborted();
      if (!response.ok) throw new Error("signup observation snapshot unavailable");
      const value = rawJSON(await response.text());
      signal.throwIfAborted();
      if (!snapshotValid(value)) throw new Error("invalid signup observation snapshot");
      return value;
    }, 5000);
    const pending = await deliveryBounded((signal) => scanPending(env.DIRECTORY, signal), 10_000);
    const document = {
      schema_version: 1, observed_at: new Date().toISOString(),
      counts: pickCounts(snapshot.counts), pending,
    };
    await deliveryBounded(() => env.DIRECTORY.put(SIGNUP_OBSERVATION_KEY, JSON.stringify(document)), 5000);
  } catch {
    // Preserve the last good document on failure; its timestamp ages.
  }
}

// Open signup refuses everybody while this read fails, and of the counts above
// only "started" moves then. The answer has its own document, so a hanging
// legal service can neither delay nor suppress the counts.
export async function runScheduledSignupLegalObservation(env) {
  try {
    if (!env.ACCOUNT_SIGNUP || !env.DIRECTORY) return;
    let up = 0;
    try {
      // Signup reads the documents only while enforcement is on.
      if (env.CP_SIGNUP_LEGAL_ENFORCEMENT === "true") await readCanonicalLegal(env);
      up = 1;
    } catch { /* Signup would answer 503 now. */ }
    const document = JSON.stringify({ observed_at: new Date().toISOString(), up });
    await deliveryBounded(() => env.DIRECTORY.put(SIGNUP_LEGAL_OBSERVATION_KEY, document), 5000);
  } catch {
    // The last document stays and ages into 0.
  }
}

async function signupLegalLines(env) {
  let raw = null;
  try {
    raw = await deliveryBounded(() => env.DIRECTORY.get(SIGNUP_LEGAL_OBSERVATION_KEY, { type: "text" }), 5000);
  } catch { /* An unreadable directory already shows as metrics_up 0. */ }
  if (raw === null) return []; // never observed, or not readable now
  const value = rawJSON(raw);
  const age = timestamp(value?.observed_at) ? Date.now() - Date.parse(value.observed_at) : NaN;
  const up = value?.up === 1 && age >= -60_000 && age <= SIGNUP_LEGAL_MAX_AGE_MS;
  return [
    "# HELP witself_signup_legal_up Whether the last five-minute check could read the legal documents that signup needs; 0 also when that check is older than 15 minutes.",
    "# TYPE witself_signup_legal_up gauge",
    `witself_signup_legal_up ${Number(up)}`,
  ];
}

export async function signupObservationLines(env) {
  return (await Promise.all([signupCountLines(env), signupLegalLines(env)])).flat();
}

async function signupCountLines(env) {
  let document = null;
  try {
    document = await deliveryBounded(async (signal) => {
      const raw = await env.DIRECTORY.get(SIGNUP_OBSERVATION_KEY, { type: "text" });
      signal.throwIfAborted();
      const value = rawJSON(raw);
      return documentValid(value) ? value : null;
    }, 5000);
  } catch { /* Independently unavailable; healthy probe scrapes remain HTTP 200. */ }
  const lines = [];
  const gauge = (name, help, value) => lines.push(
    `# HELP ${name} ${help}`, `# TYPE ${name} gauge`, `${name} ${value}`,
  );
  gauge("witself_signup_metrics_up", "Whether a valid signup observation is readable; independent of freshness and scan completeness.", Number(document !== null));
  if (document === null) return lines;
  gauge("witself_signup_observed_timestamp_seconds", "Last successful signup observation publication as Unix seconds.", Date.parse(document.observed_at) / 1000);
  for (const [key, name, labels, help] of OBSERVATIONS) {
    if (help) lines.push(`# HELP ${name} ${help}`, `# TYPE ${name} counter`);
    if (Object.hasOwn(document.counts, key)) lines.push(`${name}${labels} ${document.counts[key]}`);
  }
  gauge("witself_signup_pending_scan_complete", "Whether all pending keys were scanned within the read and time limits.", Number(document.pending.complete));
  if (document.pending.accounts !== null) {
    gauge("witself_signup_pending_accounts", "Non-null pending accounts observed in the bounded scan; may be partial.", document.pending.accounts);
    gauge("witself_signup_pending_oldest_age_seconds", "Age of the oldest observed window to verify an account; zero means no pending account with a parseable window start.",
      document.pending.oldest_created_at === null ? 0 : Math.max(0, (Date.now() - Date.parse(document.pending.oldest_created_at)) / 1000));
  }
  return lines;
}
