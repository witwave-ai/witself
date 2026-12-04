// Public projection of the Go container's optional, value-free observation of
// its storage client's own decisions (ruling R2): requests started, attempts
// followed by another attempt and requests that returned no response, each by
// a reason from the closed vocabulary below. Counters are process-lifetime
// totals sampled by the existing lifecycle tick. Metric names, labels and
// label values come only from this module, never from the payload.
const RETRY_REASONS = ["not_sent", "no_response"];
const FAILURE_REASONS = ["exhausted", "write_unknown", "caller_ended", "other"];
const KEYS = ["schema_version", "requests", "attempt_retries", "request_failures", "observed_at"];
const object = (v) => v !== null && typeof v === "object" && !Array.isArray(v);
const fields = (v, keys) => object(v) && Object.keys(v).length === keys.length &&
  keys.every((key) => Object.hasOwn(v, key));
const count = (v) => Number.isSafeInteger(v) && v >= 0;
// The timestamp rules of stripe-observation.mjs: RFC 3339 UTC with up to nine
// fractional digits, a real calendar date, observed no later than one minute
// after the checkpoint, and a checkpoint no later than one minute from now.
const timestamp = (v) => typeof v === "string" &&
  /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d{1,9})?Z$/.test(v) &&
  Number.isFinite(Date.parse(v)) &&
  new Date(v).toISOString().slice(0, 19) === v.slice(0, 19);
const counts = (v, keys) => fields(v, keys) && keys.every((key) => count(v[key]));

export function storageObservation(value, checkpointAt) {
  if (!fields(value, KEYS) || value.schema_version !== 1 || !count(value.requests) ||
      !counts(value.attempt_retries, RETRY_REASONS) ||
      !counts(value.request_failures, FAILURE_REASONS) ||
      !timestamp(value.observed_at) || !timestamp(checkpointAt) ||
      Date.parse(value.observed_at) > Date.parse(checkpointAt) + 60_000 ||
      Date.parse(checkpointAt) > Date.now() + 60_000) return null;
  return {
    schema_version: 1,
    requests: value.requests,
    attempt_retries: Object.fromEntries(RETRY_REASONS.map((reason) => [reason, value.attempt_retries[reason]])),
    request_failures: Object.fromEntries(FAILURE_REASONS.map((reason) => [reason, value.request_failures[reason]])),
    observed_at: value.observed_at,
  };
}

export function storageObservationLines(value, checkpointAt) {
  const observation = storageObservation(value, checkpointAt);
  if (!observation) return [];
  const requests = "witself_cp_storage_requests_total";
  const retries = "witself_cp_storage_attempt_retries_total";
  const failures = "witself_cp_storage_request_failures_total";
  return [
    `# HELP ${requests} Requests the control plane's storage client started; process-lifetime total sampled by lifecycle cron.`,
    `# TYPE ${requests} counter`,
    `${requests} ${observation.requests}`,
    `# HELP ${retries} Storage-client attempts followed by another attempt: not_sent (no connection was obtained) or no_response (a read that had a connection and no response); process-lifetime totals sampled by lifecycle cron.`,
    `# TYPE ${retries} counter`,
    ...RETRY_REASONS.map((reason) => `${retries}{reason="${reason}"} ${observation.attempt_retries[reason]}`),
    `# HELP ${failures} Storage-client requests that returned no response, each under one reason: exhausted, write_unknown, caller_ended or other; process-lifetime totals sampled by lifecycle cron.`,
    `# TYPE ${failures} counter`,
    ...FAILURE_REASONS.map((reason) => `${failures}{reason="${reason}"} ${observation.request_failures[reason]}`),
  ];
}
