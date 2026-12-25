import {
  LEGAL_PHASES, allowedCounterReceipt, awaitLegalAbort, legalCore, legalCoreByteLength, legalCoreCanonical, readCanonicalLegal, readLegalJSON, registrationAck,
  sameLegalValue, validLegalCore, validLegalState, validReconsent, validRegistration,
} from "./signup-legal.mjs";
import {
  consumeSignupCounter,
  parseSignupLimit,
  SIGNUP_GLOBAL_SCOPE,
  signupIPScope,
} from "./signup-counters.mjs";
import {
  turnstileEnabled,
  verifyTurnstileToken,
} from "./signup-turnstile.mjs";

import {
  SIGNUP_CLOSED_OBSERVATION,
  SIGNUP_OBSERVATION_OBJECT,
  isSignupObservationKey,
  recordSignupObservation,
  recordSignupObservationCount,
  signupObservationSnapshot,
} from "./signup-observation.mjs";

const ACCOUNT_ID = /^[A-Za-z0-9_-]{1,128}$/;
const CELL_NAME = /^[a-z0-9-]{1,64}$/;
// Dark ToS/privacy consent version labels mirror the cell store's bounds:
// 1..64 ASCII label characters, starting with an alphanumeric.
const CONSENT_VERSION = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const INVITE_CODE = /^[a-z0-9][a-z0-9-]{2,63}$/;
const PROVISION_ID = /^[A-Za-z0-9_-]{1,128}$/;
const SIGNUP_IP_SCOPE = /^signup-counter:ip:[0-9a-f]{64}$/;
const STATE_KEY = "account-signup";
const INVITE_COUNT_KEY = "invite-count";
const INVITE_USE_PREFIX = "invite-use:";
const INVITE_USE_INDEX_PREFIX = "invite-use-index:";
// CP_SIGNUP_NEW_ACCOUNTS_CLOSED is a runtime-only operator switch. Only the
// exact string "true" closes new hosted signups; an absent, empty or any other
// value keeps the established behavior.
const HOSTED_SIGNUP_CLOSED_ERROR =
  "New hosted accounts are closed. Witself now installs on your own computer: https://witself.com";
const HOSTED_SIGNUP_CLOSED_CODE = "hosted_signup_closed";
const SAFE_INVITE_AUTHORITY_ERRORS = new Set([
  "invalid invite reservation",
  "invalid invite: unknown code",
  "invalid invite: disabled",
  "invalid invite: not yet valid",
  "invalid invite: expired",
  "invalid invite: fully used",
  "invite reservation transaction is unavailable",
  "invite reservation is unavailable",
  "invite count is unavailable",
  "invite generation changed; use a new provision_id",
  "provision_id conflicts with an existing invite reservation",
]);

const PHASE = {
  abuse_preflight: -1,
  initialized: 0,
  invite_reserved: 1,
  cell_selected: 2,
  protocol_verified: 3,
  target_reserved: 4,
  cell_acknowledged: 5,
  target_attached: 6,
  pending_projected: 7,
  route_projected: 8,
  resident_promoted: 9,
  completed: 10,
};

function json(value, status = 200) {
  return new Response(JSON.stringify(value), {
    status,
    headers: { "Content-Type": "application/json", "Cache-Control": "private, no-store" },
  });
}

function errorResponse(message, status, fields = {}) {
  return json({
    schema_version: "witself.v0",
    error: message,
    ...fields,
  }, status);
}

function isObject(value) {
  return value !== null && typeof value === "object" &&
    !Array.isArray(value);
}

function newHostedSignupsClosed(env) {
  return env?.CP_SIGNUP_NEW_ACCOUNTS_CLOSED === "true";
}

class SignupError extends Error {
  constructor(message, status = 500, options = {}) {
    super(message, options);
    this.name = "SignupError";
    this.status = status;
    this.responseFields = options.responseFields ?? {};
  }
}

function fail(message, status = 500, options = {}) {
  throw new SignupError(message, status, options);
}

function phaseAtLeast(state, phase) {
  return PHASE[state.phase] >= PHASE[phase];
}

function requireStoredSignupState(state) {
  // Unknown checkpoints must never fall through phase comparisons and start
  // provisioning. This also makes unsupported state from a newer deployment
  // fail closed when an operator rolls back to this runtime.
  if (
    !isObject(state) ||
    state.schema_version !== "witself.signup.v1" ||
    typeof state.phase !== "string" ||
    (!Object.hasOwn(PHASE, state.phase) && !validLegalState(state)) ||
    !Number.isSafeInteger(state.revision) ||
    state.revision < 0
  ) {
    fail("account signup checkpoint is invalid", 500);
  }
}

function consentVersionError(
  consentTermsVersion,
  consentPrivacyVersion,
) {
  if (consentTermsVersion === null || consentPrivacyVersion === null) {
    return "consent versions must be strings";
  }
  if ((consentTermsVersion === "") !== (consentPrivacyVersion === "")) {
    return "consent_terms_version and consent_privacy_version must be provided together";
  }
  if (
    consentTermsVersion !== "" &&
    (
      !CONSENT_VERSION.test(consentTermsVersion) ||
      !CONSENT_VERSION.test(consentPrivacyVersion)
    )
  ) {
    return "consent versions must be 1 to 64 characters, starting with an alphanumeric and containing only alphanumerics, dots, underscores, or hyphens";
  }
  return null;
}

function normalizedRequest(input, {
  inviteOptional = false,
  deferConsentValidation = false,
} = {}) {
  if (!isObject(input)) {
    fail("invalid signup request", 400);
  }
  const provisionID = typeof input.provision_id === "string"
    ? input.provision_id.trim()
    : "";
  const email = typeof input.email === "string"
    ? input.email.trim().toLowerCase()
    : "";
  const displayName = input.display_name == null
    ? ""
    : typeof input.display_name === "string"
    ? input.display_name.trim()
    : null;
  const invite = typeof input.invite === "string" ? input.invite : "";
  const sourceIP = input.source_ip == null
    ? ""
    : typeof input.source_ip === "string"
    ? input.source_ip
    : null;
  const turnstileToken = input.turnstile_token == null
    ? ""
    : typeof input.turnstile_token === "string"
    ? input.turnstile_token
    : null;
  const consentTermsVersion = input.consent_terms_version == null
    ? ""
    : typeof input.consent_terms_version === "string"
    ? input.consent_terms_version
    : null;
  const consentPrivacyVersion = input.consent_privacy_version == null
    ? ""
    : typeof input.consent_privacy_version === "string"
    ? input.consent_privacy_version
    : null;
  if (!PROVISION_ID.test(provisionID)) {
    fail(
      "provision_id is required and must be a nonempty opaque identifier",
      400,
    );
  }
  if (!email || !email.includes("@")) {
    fail("valid email required", 400);
  }
  if (displayName === null || displayName.length > 200) {
    fail("display_name must be a string of at most 200 characters", 400);
  }
  if (!INVITE_CODE.test(invite) && !(inviteOptional && invite === "")) {
    fail("invite code required", 403);
  }
  if (sourceIP === null) {
    fail("source_ip must be a string", 400);
  }
  if (turnstileToken === null) {
    fail("turnstile_token must be a string", 400);
  }
  if (!deferConsentValidation) {
    const consentError = consentVersionError(
      consentTermsVersion,
      consentPrivacyVersion,
    );
    if (consentError !== null) {
      fail(consentError, 400);
    }
  }
  return {
    provision_id: provisionID,
    email,
    display_name: displayName,
    invite,
    source_ip: sourceIP,
    turnstile_token: turnstileToken,
    consent_terms_version: consentTermsVersion,
    consent_privacy_version: consentPrivacyVersion,
  };
}

function signupChallengeURL(origin) {
  if (typeof origin !== "string" || origin.length < 1) {
    return "/signup/challenge";
  }
  try {
    const parsed = new URL(origin);
    if (parsed.protocol !== "https:" && parsed.protocol !== "http:") {
      return "/signup/challenge";
    }
    return `${parsed.origin}/signup/challenge`;
  } catch {
    return "/signup/challenge";
  }
}

async function sha256Hex(value) {
  const bytes = new TextEncoder().encode(value);
  const digest = await globalThis.crypto.subtle.digest("SHA-256", bytes);
  return [...new Uint8Array(digest)]
    .map((byte) => byte.toString(16).padStart(2, "0"))
    .join("");
}

function requestCanonical(input) {
  const canonical = [
    input.provision_id,
    input.email,
    input.display_name,
    input.invite,
  ];
  // Dark consent capture: a consent-less request keeps the exact historical
  // canonical bytes, so its durable fingerprint never changes across deploys.
  // Recorded consent appends a domain-separated consent/v1 block, making a
  // retry with drifted consent a different signup request.
  if (input.consent_terms_version !== "") {
    canonical.push(
      "consent/v1",
      input.consent_terms_version,
      input.consent_privacy_version,
    );
  }
  return JSON.stringify(canonical);
}

export function inviteVerdict(invite, uses, nowMs) {
  const enabled = Boolean(invite) && invite.enabled !== false;
  const notYetValid = Boolean(invite?.not_before) &&
    nowMs < Date.parse(invite.not_before);
  const expired = Boolean(invite?.expires_at) &&
    nowMs >= Date.parse(invite.expires_at);
  const exhausted = Boolean(invite) &&
    Number.isFinite(invite.max_uses) &&
    uses >= invite.max_uses;
  const derived = {
    enabled,
    exhausted,
    expired,
    not_yet_valid: notYetValid,
  };

  if (!invite) {
    return { ...derived, valid: false, reason: "unknown code" };
  }
  if (!enabled) {
    return { ...derived, valid: false, reason: "disabled" };
  }
  if (notYetValid) {
    return { ...derived, valid: false, reason: "not yet valid" };
  }
  if (expired) {
    return { ...derived, valid: false, reason: "expired" };
  }
  if (exhausted) {
    return { ...derived, valid: false, reason: "fully used" };
  }
  return { ...derived, valid: true };
}

function inviteSnapshot(invite) {
  return {
    ...(typeof invite.cell === "string" ? { cell: invite.cell } : {}),
    ...(typeof invite.region === "string" ? { region: invite.region } : {}),
  };
}

function inviteUseKey(generation, provisionID, version) {
  return version === 1
    ? `${INVITE_USE_PREFIX}${generation}:${provisionID}`
    : `${INVITE_USE_PREFIX}${provisionID}`;
}

async function responseBody(response) {
  const text = await response.text().catch(() => "");
  let body = null;
  try {
    body = JSON.parse(text);
  } catch {
    // External acknowledgements are accepted only as exact JSON.
  }
  return { text, body };
}

/**
 * One instance named provision:<provision_id> serializes a public signup.
 * Instances named invite:<code> serialize exact invite consumption, and
 * signup-counter:<scope> instances serialize daily abuse counters. The
 * signup-observation singleton holds only aggregate observation counters.
 * No role ever persists the bootstrap token returned by a cell.
 */
export class DurableAccountSignup {
  constructor(ctx, env, dependencies = {}) {
    this.ctx = ctx;
    this.storage = ctx.storage;
    this.env = env;
    this.objectName = ctx.id?.name ?? "";
    // Cloudflare's native fetch must retain globalThis as its receiver. A
    // direct assignment followed by this.fetchImpl(...) binds the Durable
    // Object instance instead and fails with an illegal invocation.
    this.fetchImpl =
      dependencies.fetch ?? ((...args) => globalThis.fetch(...args));
    this.placeAccount = dependencies.placeAccount;
    this.sendVerification = dependencies.sendVerification ?? (() => false);
    this.logVerification = dependencies.logVerification ?? (() => {});
    const recordObservation = dependencies.recordObservation ??
      ((key) => recordSignupObservation(this.env, key));
    this.recordObservation = async (key) => {
      try {
        await recordObservation(key);
      } catch {
        // Observations must never change a signup response or saved state.
      }
    };
    this.now = dependencies.now ?? (() => new Date());
    this.hash = dependencies.hash ?? sha256Hex;
    this.verifyTurnstile =
      dependencies.verifyTurnstile ??
      ((input) => verifyTurnstileToken({
        ...input,
        fetchImpl: this.fetchImpl,
      }));
    this.consumeCounterImpl =
      dependencies.consumeCounter ??
      ((input) => this.requestCounterAuthority(input));
    this.reserveInviteImpl =
      dependencies.reserveInvite ??
      ((input) => this.requestInviteAuthority(input));
    this.targetRequestImpl =
      dependencies.targetRequest ??
      ((cellName, path, payload) =>
        this.requestTargetCoordinator(cellName, path, payload));
    this.queue = Promise.resolve();
  }

  fetch(request) {
    // A predecessor never waits on a candidate while owning its queue. Two
    // opposite successor requests therefore fail on occupancy, not deadlock.
    if (request.method === "POST" && new URL(request.url).pathname === "/legal/reconsent") {
      return this.handleReconsent(request);
    }
    return this.serial(() => this.handleFetch(request));
  }

  serial(work) {
    const result = this.queue.then(work, work);
    this.queue = result.catch(() => {});
    return result;
  }

  async handleFetch(request) {
    const url = new URL(request.url);
    if (request.method === "GET" &&
        (url.pathname === "/invite/status" || url.pathname === "/observation/snapshot")) {
      try {
        if (url.pathname === "/observation/snapshot") {
          if (this.objectName !== SIGNUP_OBSERVATION_OBJECT) {
            fail("account signup endpoint not found", 404);
          }
          return json({ schema_version: 1, counts: await signupObservationSnapshot(this.storage) });
        }
        return await this.inviteStatus();
      } catch (error) {
        return errorResponse(
          String(error?.message ?? error),
          error instanceof SignupError ? error.status : 500,
          error instanceof SignupError ? error.responseFields : {},
        );
      }
    }
    if (request.method !== "POST") {
      return errorResponse("account signup endpoint not found", 404);
    }
    if (url.pathname === "/observation/record" &&
        this.objectName !== SIGNUP_OBSERVATION_OBJECT) {
      return errorResponse("account signup endpoint not found", 404);
    }
    let input;
    try {
      input = await request.json();
    } catch {
      return errorResponse("invalid JSON body", 400);
    }
    try {
      if (url.pathname === "/observation/record") {
        // A closure count is accepted only while new hosted signups are
        // closed, so with the switch absent this route answers as before.
        if (!isObject(input) || Object.keys(input).length !== 1 ||
            !Object.hasOwn(input, "key") || !isSignupObservationKey(input.key) ||
            (input.key === SIGNUP_CLOSED_OBSERVATION && !newHostedSignupsClosed(this.env))) {
          fail("invalid signup observation", 400);
        }
        if (typeof this.storage.transaction !== "function") {
          fail("signup observation transaction is unavailable", 503);
        }
        await this.storage.transaction((transaction) =>
          recordSignupObservationCount(transaction, input.key));
        return json({ ok: true });
      }
      if (url.pathname === "/run") {
        return await this.run(input, request.signal);
      }
      if (url.pathname === "/legal/reserve") {
        return await this.reserveLegalCandidate(input);
      }
      if (url.pathname === "/invite/reserve") {
        return await this.reserveInvite(input);
      }
      if (url.pathname === "/counter/consume") {
        return await this.consumeCounter(input);
      }
      return errorResponse("account signup endpoint not found", 404);
    } catch (error) {
      return errorResponse(
        String(error?.message ?? error),
        error instanceof SignupError ? error.status : 500,
        error instanceof SignupError ? error.responseFields : {},
      );
    }
  }

  async admitLegal(state, signal) {
    if (!validLegalState(state)) fail("signup legal checkpoint is invalid", 500);
    const abuse = state.legal_abuse;
    if (state.legal_open_signup && this.env.CP_SIGNUP_OPEN !== "true") {
      fail("open signup is unavailable", 503);
    }
    if (abuse.turnstile !== turnstileEnabled(this.env) ||
        abuse.per_ip_limit !== parseSignupLimit(this.env.CP_SIGNUP_DAILY_LIMIT_PER_IP) ||
        abuse.global_limit !== parseSignupLimit(this.env.CP_SIGNUP_DAILY_LIMIT_GLOBAL)) {
      fail("signup abuse policy changed; retry when the original policy is available", 503);
    }
    let manifest;
    try { manifest = await readCanonicalLegal(this.env, signal); }
    catch { fail("signup legal authority is unavailable", 503); }
    if (signal?.aborted) fail("signup legal authority is unavailable", 503);
    if (state.legal_terms_version !== manifest.terms || state.legal_privacy_version !== manifest.privacy) {
      return this.save({
        ...state, phase: "legal_rejected", legal_manifest_sha256: manifest.manifest_sha256,
        legal_refusal: {
          schema_version: "witself.signup-legal-refusal.v1", code: "signup_legal_stale",
          error: "signup legal acceptance is out of date", provision_id: state.provision_id,
          request_fingerprint: state.request_fingerprint,
          consent_terms_version: state.legal_terms_version,
          consent_privacy_version: state.legal_privacy_version,
          refusal_id: crypto.randomUUID(), refusal_revision: state.revision + 1,
          required_terms_version: manifest.terms, required_privacy_version: manifest.privacy,
        },
      });
    }
    const { legal_core_fingerprint: _core, legal_terms_version: _terms, legal_privacy_version: _privacy,
      legal_open_signup: _open, legal_abuse: _abuse, ...admitted } = state;
    return this.save({ ...admitted, phase: "initialized", legal_admission: manifest });
  }

  async handleReconsent(request) {
    const controller = new AbortController();
    const abort = () => controller.abort();
    request.signal.addEventListener("abort", abort, { once: true });
    if (request.signal.aborted) abort();
    const timeout = setTimeout(abort, 15000);
    const signal = controller.signal;
    try {
      const { value: input } = await readLegalJSON(request, signal);
      if (!validReconsent(input)) fail("invalid signup re-consent request", 400);
      const prepared = await awaitLegalAbort(this.serial(async () => {
        if (signal.aborted) fail("signup re-consent is unavailable", 503);
        const state = await this.storage.get(STATE_KEY);
        if (!validLegalState(state) || state.phase !== "legal_rejected") {
          fail("signup refusal is unavailable", 409);
        }
        if (this.objectName !== `provision:${input.refusal.provision_id}` ||
            !sameLegalValue(state.legal_refusal, input.refusal)) fail("signup refusal conflicts", 409);
        const candidate = normalizedRequest({ ...input, ...input.candidate }, { inviteOptional: state.legal_open_signup });
        if (!validLegalCore(legalCore(candidate)) || legalCoreByteLength(input) > 32 * 1024) {
          fail("invalid bounded signup candidate", 400);
        }
        if (await this.hash(legalCoreCanonical(candidate)) !== state.legal_core_fingerprint) {
          fail("signup re-consent request conflicts", 409);
        }
        const registration = {
          refusal: input.refusal, transition_id: input.transition_id, candidate: input.candidate,
          core_fingerprint: state.legal_core_fingerprint, open_signup: state.legal_open_signup,
          request_fingerprint: await this.hash(requestCanonical(candidate)),
          abuse: state.legal_abuse, registered: false,
        };
        if (state.legal_successor !== undefined) {
          if (!sameLegalValue({ ...state.legal_successor, registered: false }, registration)) {
            fail("signup successor already selected", 409);
          }
          return state.legal_successor;
        }
        if (signal.aborted) fail("signup re-consent is unavailable", 503);
        await this.save({ ...state, legal_successor: registration });
        return registration;
      }), signal);
      if (!prepared.registered) {
        if (!this.env.ACCOUNT_SIGNUP) fail("signup successor authority is unavailable", 503);
        const id = this.env.ACCOUNT_SIGNUP.idFromName(`provision:${prepared.candidate.provision_id}`);
        let response;
        try {
          response = await awaitLegalAbort(this.env.ACCOUNT_SIGNUP.get(id).fetch(new Request("https://account-signup.internal/legal/reserve", {
            method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify(prepared), signal,
          })), signal);
        } catch { fail("signup successor outcome is ambiguous", 502); }
        if (response.status === 409) fail("signup successor conflicts", 409);
        let ack;
        try { ack = (await readLegalJSON(response, signal)).value; }
        catch { fail("signup successor outcome is ambiguous", 502); }
        if (response.status !== 200 || !sameLegalValue(ack, registrationAck(prepared))) {
          fail("signup successor outcome is ambiguous", 502);
        }
      }
      return await awaitLegalAbort(this.serial(async () => {
        if (signal.aborted) fail("signup re-consent is unavailable", 503);
        const state = await this.storage.get(STATE_KEY);
        if (!validLegalState(state) || state.phase !== "legal_rejected" ||
            !sameLegalValue({ ...state.legal_successor, registered: false }, { ...prepared, registered: false })) {
          fail("signup successor checkpoint conflicts", 409);
        }
        if (signal.aborted) fail("signup re-consent is unavailable", 503);
        if (!state.legal_successor.registered) {
          await this.save({ ...state, legal_successor: { ...prepared, registered: true } });
        }
        return json(registrationAck(prepared));
      }), signal);
    } catch (error) {
      return errorResponse(error instanceof SignupError ? error.message : "signup re-consent is unavailable",
        error instanceof SignupError ? error.status : 503);
    } finally {
      clearTimeout(timeout);
      request.signal.removeEventListener("abort", abort);
    }
  }

  async reserveLegalCandidate(registration) {
    if (!validRegistration(registration) || registration.registered !== false ||
        this.objectName !== `provision:${registration.candidate.provision_id}`) {
      fail("invalid signup successor reservation", 400);
    }
    const current = await this.storage.get(STATE_KEY);
    if (current !== undefined) {
      requireStoredSignupState(current);
      if (current.provision_id !== registration.candidate.provision_id ||
          current.request_fingerprint !== registration.request_fingerprint ||
          !sameLegalValue(current.legal_reservation, registration)) fail("signup successor conflicts", 409);
      return json(registrationAck(registration));
    }
    await this.storage.put(STATE_KEY, {
      schema_version: "witself.signup.v1", revision: 0, phase: "legal_reserved",
      provision_id: registration.candidate.provision_id, request_fingerprint: registration.request_fingerprint,
      cell: null, account: null, created_at: this.now().toISOString(),
      email_attempted: false, verification_email_sent: false,
      legal_core_fingerprint: registration.core_fingerprint,
      legal_terms_version: registration.candidate.consent_terms_version,
      legal_privacy_version: registration.candidate.consent_privacy_version,
      legal_open_signup: registration.open_signup, legal_abuse: registration.abuse,
      legal_reservation: registration,
      ...(registration.abuse.turnstile ? { turnstile_verified: true } : {}),
    });
    return json(registrationAck(registration));
  }

  async inviteStatus() {
    const code = this.objectName.startsWith("invite:")
      ? this.objectName.slice("invite:".length)
      : "";
    if (!INVITE_CODE.test(code)) {
      fail("invalid invite status request", 400);
    }
    const countState = await this.storage.get(INVITE_COUNT_KEY);
    if (countState == null) {
      return json({
        schema_version: "witself.v0",
        initialized: false,
      });
    }
    if (
      !isObject(countState) ||
      typeof countState.generation !== "string" ||
      !Number.isSafeInteger(countState.count) ||
      countState.count < 0
    ) {
      fail("invite status is unavailable", 503);
    }
    return json({
      schema_version: "witself.v0",
      initialized: true,
      generation: countState.generation,
      uses: countState.count,
    });
  }

  async run(input, signal) {
    let state = await this.storage.get(STATE_KEY);
    if (state !== undefined) requireStoredSignupState(state);
    // Closed new hosted signups refuse only a fresh provision that carries no
    // invite. Stored state of any phase (admitted, legal, abuse preflight, or a
    // reserved re-consent successor) and every invite-carrying request keep
    // the established path. The check precedes normalization, so it spends no
    // Turnstile verdict, daily counter or consent check and writes no state.
    if (state === undefined && newHostedSignupsClosed(this.env) &&
        this.objectName.startsWith("provision:") && isObject(input) &&
        (input.invite == null || input.invite === "")) {
      await this.recordObservation(SIGNUP_CLOSED_OBSERVATION);
      fail(HOSTED_SIGNUP_CLOSED_ERROR, 403, {
        responseFields: { code: HOSTED_SIGNUP_CLOSED_CODE },
      });
    }
    const legalState = state !== undefined && LEGAL_PHASES.has(state.phase);
    const admitted = state !== undefined && !legalState && state.phase !== "abuse_preflight";
    const openSignup = (this.env.CP_SIGNUP_OPEN === "true" || legalState || admitted) &&
      isObject(input) &&
      (input.invite == null || input.invite === "");
    const request = normalizedRequest(input, {
      inviteOptional: openSignup,
      deferConsentValidation: openSignup && !legalState,
    });
    if (!admitted && !legalState && this.env.CP_SIGNUP_LEGAL_ENFORCEMENT === "true" && request.consent_terms_version &&
        (!validLegalCore(legalCore(request)) || legalCoreByteLength({
          email: input.email,
          display_name: input.display_name ?? "",
          invite: typeof input.invite === "string" ? input.invite : "",
        }) > 32 * 1024)) fail("invalid bounded signup request", 400);
    const perIPLimit = parseSignupLimit(
      this.env.CP_SIGNUP_DAILY_LIMIT_PER_IP,
    );
    const globalLimit = parseSignupLimit(
      this.env.CP_SIGNUP_DAILY_LIMIT_GLOBAL,
    );
    if (
      openSignup && !legalState && !admitted &&
      (
        !turnstileEnabled(this.env) ||
        perIPLimit < 1 ||
        globalLimit < 1
      )
    ) {
      fail("open signup configuration is invalid", 503);
    }
    if (this.objectName !== `provision:${request.provision_id}`) {
      fail("signup Durable Object identity mismatch", 400);
    }
    const fingerprint = await this.hash(requestCanonical(request));
    if (state === undefined) await this.recordObservation("started");
    if (state !== undefined) {
      requireStoredSignupState(state);
      if (
        state.provision_id !== request.provision_id ||
        state.request_fingerprint !== fingerprint
      ) {
        fail(
          "provision_id was already used for a different signup request",
          409,
        );
      }
      if (state.phase === "abuse_preflight") {
        if (
          !SIGNUP_IP_SCOPE.test(state.signup_ip_scope ?? "") ||
          (
            Object.hasOwn(state, "turnstile_verified") &&
            state.turnstile_verified !== true
          )
        ) {
          fail("signup abuse checkpoint is invalid", 500);
        }
      }
    }

    if (legalState) {
      if (state.legal_terms_version !== request.consent_terms_version || state.legal_privacy_version !== request.consent_privacy_version ||
          state.legal_open_signup !== (request.invite === "") ||
          state.legal_core_fingerprint !== await this.hash(legalCoreCanonical(request))) {
        fail("signup legal checkpoint is invalid", 500);
      }
      if (state.phase === "legal_rejected") return json(state.legal_refusal, 409);
      state = await this.admitLegal(state, signal);
    }

    const openConsentError = openSignup && !legalState
      ? consentVersionError(
          request.consent_terms_version,
          request.consent_privacy_version,
        ) ?? (request.consent_terms_version === ""
          ? "consent_terms_version and consent_privacy_version are required for open signup"
          : null)
      : null;
    let turnstileVerified = state?.turnstile_verified === true;
    if (!state) {
      // Before the challenge token is verified: a token works once, and the
      // person must be able to send it again with the consent added.
      if (openConsentError !== null) fail(openConsentError, 400);
      if (turnstileEnabled(this.env)) {
        const verdict = await this.verifyTurnstile({
          secretKey: this.env.CP_SIGNUP_TURNSTILE_SECRET_KEY,
          token: request.turnstile_token,
          remoteIp: request.source_ip,
        });
        if (verdict?.ok !== true) {
          if (verdict?.reason === "invalid") {
            await this.recordObservation("turnstile_invalid");
            fail("turnstile challenge required", 403, {
              responseFields: {
                challenge_url: signupChallengeURL(input.origin),
              },
            });
          }
          await this.recordObservation("turnstile_unavailable");
          fail("turnstile verification unavailable", 503, {
            responseFields: { retryable: true },
          });
        }
        turnstileVerified = true;
      }

      // Persist the selected hashed IP scope before any counter self-call.
      // A retry can then replay the exact marker even if the caller's network
      // changes after a committed response is lost. Successful Turnstile
      // verification shares this preflight so it is never repeated either.
      if (perIPLimit > 0 || globalLimit > 0 ||
          (this.env.CP_SIGNUP_LEGAL_ENFORCEMENT === "true" &&
           request.consent_terms_version !== "" && turnstileVerified)) {
        state = {
          schema_version: "witself.signup.v1",
          revision: 0,
          phase: "abuse_preflight",
          provision_id: request.provision_id,
          request_fingerprint: fingerprint,
          cell: null,
          account: null,
          created_at: this.now().toISOString(),
          email_attempted: false,
          verification_email_sent: false,
          signup_ip_scope: await signupIPScope(
            request.source_ip,
            this.hash,
          ),
          ...(turnstileVerified ? { turnstile_verified: true } : {}),
        };
        await this.storage.put(STATE_KEY, state);
      }
    }

    if (!state || state.phase === "abuse_preflight") {
      let perIPReceipt = null;
      let globalReceipt = null;
      if (perIPLimit > 0) {
        const scope = state?.signup_ip_scope ??
          await signupIPScope(request.source_ip, this.hash);
        const verdict = await this.consumeCounterImpl({
          scope,
          provision_id: request.provision_id,
          limit: perIPLimit,
        });
        if (typeof verdict?.allowed !== "boolean") {
          fail("signup counter returned an invalid verdict", 502);
        }
        perIPReceipt = allowedCounterReceipt(verdict, perIPLimit);
        if (!verdict.allowed) {
          console.log(`signup: daily counter denied scope ${scope}`);
          if (state?.phase === "abuse_preflight") {
            await this.storage.delete(STATE_KEY);
          }
          await this.recordObservation("quota_per_ip");
          fail("signup rate limit exceeded", 429);
        }
      }

      if (globalLimit > 0) {
        const verdict = await this.consumeCounterImpl({
          scope: SIGNUP_GLOBAL_SCOPE,
          provision_id: request.provision_id,
          limit: globalLimit,
        });
        if (typeof verdict?.allowed !== "boolean") {
          fail("signup counter returned an invalid verdict", 502);
        }
        globalReceipt = allowedCounterReceipt(verdict, globalLimit);
        if (!verdict.allowed) {
          console.log(
            `signup: daily counter denied scope ${SIGNUP_GLOBAL_SCOPE}`,
          );
          if (state?.phase === "abuse_preflight") {
            await this.storage.delete(STATE_KEY);
          }
          await this.recordObservation("quota_global");
          fail("signup rate limit exceeded", 429);
        }
      }

      // Only a preflight saved before the check above existed gets here.
      if (openConsentError !== null) {
        await this.storage.delete(STATE_KEY);
        fail(openConsentError, 400);
      }

      if (this.env.CP_SIGNUP_LEGAL_ENFORCEMENT === "true" && request.consent_terms_version !== "") {
        if (turnstileVerified !== turnstileEnabled(this.env)) {
          fail("signup abuse policy changed; retry when the original policy is available", 503);
        }
        if ((perIPLimit > 0 && !perIPReceipt) || (globalLimit > 0 && !globalReceipt)) {
          fail("signup counter returned an invalid completion receipt", 502);
        }
        // Completed abuse controls are persisted before the legal read. A
        // timeout retries the same receipt instead of spending a token twice.
        const pending = {
          ...(state ?? {
            schema_version: "witself.signup.v1", revision: 0,
            provision_id: request.provision_id, request_fingerprint: fingerprint,
            cell: null, account: null, created_at: this.now().toISOString(),
            email_attempted: false, verification_email_sent: false,
          }),
          phase: "legal_pending", legal_core_fingerprint: await this.hash(legalCoreCanonical(request)),
          legal_terms_version: request.consent_terms_version, legal_privacy_version: request.consent_privacy_version,
          legal_open_signup: openSignup,
          legal_abuse: {
            root_provision_id: request.provision_id,
            signup_ip_scope: perIPLimit > 0 ? state.signup_ip_scope : null,
            turnstile: turnstileEnabled(this.env), per_ip_limit: perIPLimit,
            global_limit: globalLimit, per_ip: perIPReceipt, global: globalReceipt,
          },
          ...(turnstileVerified ? { turnstile_verified: true } : {}),
        };
        delete pending.signup_ip_scope;
        if (!validLegalState(pending)) fail("signup legal checkpoint is invalid", 500);
        state = await this.save(pending);
        state = await this.admitLegal(state, signal);
      } else if (state?.phase === "abuse_preflight") {
        const { signup_ip_scope: _signupIPScope, ...initialized } = state;
        state = await this.save({
          ...initialized,
          phase: "initialized",
        });
      } else {
        state = {
          schema_version: "witself.signup.v1",
          revision: 0,
          phase: "initialized",
          provision_id: request.provision_id,
          request_fingerprint: fingerprint,
          cell: null,
          account: null,
          created_at: this.now().toISOString(),
          email_attempted: false,
          verification_email_sent: false,
          ...(turnstileVerified ? { turnstile_verified: true } : {}),
        };
        await this.storage.put(STATE_KEY, state);
      }
    }

    if (state.phase === "legal_rejected") return json(state.legal_refusal, 409);
    if (!phaseAtLeast(state, "invite_reserved")) {
      if (openSignup) {
        state = await this.advance(state, "invite_reserved", {
          placement: {},
        });
      } else {
        const invite = await this.reserveInviteImpl({
          invite: request.invite,
          provision_id: state.provision_id,
          request_fingerprint: state.request_fingerprint,
        });
        state = await this.advance(state, "invite_reserved", {
          placement: invite.snapshot,
        });
      }
    }

    const provisionAttempt = !phaseAtLeast(state, "completed");
    let cell, cellReceipt, account;
    try {
      if (!phaseAtLeast(state, "cell_selected")) {
        if (typeof this.placeAccount !== "function") {
          fail("signup placement authority is unavailable", 503);
        }
        const placed = await this.placeAccount(state.placement);
        if (placed?.fail instanceof Response) {
          if (provisionAttempt) await this.recordObservation("provision_failed");
          return placed.fail;
        }
        const cell = placed?.cell;
        const registrationID =
          cell?.registration_id ?? cell?.registered_at ?? null;
        if (
          !cell ||
          !CELL_NAME.test(cell.name ?? "") ||
          !registrationID
        ) {
          fail("no eligible cell registration is available", 503);
        }
        state = await this.advance(state, "cell_selected", {
          cell: {
            name: cell.name,
            registration_id: registrationID,
          },
        });
      }

      cell = await this.exactCell(state);
      if (!phaseAtLeast(state, "protocol_verified")) {
        await this.requireProvisionProtocol(cell);
        state = await this.advance(state, "protocol_verified");
      }

      if (!phaseAtLeast(state, "target_reserved")) {
        const begun = await this.targetRequestImpl(
          state.cell.name,
          "/provision/begin",
          {
            provision_id: state.provision_id,
            registration_id: state.cell.registration_id,
          },
        );
        if (
          begun?.provision_id !== state.provision_id ||
          begun?.registration_id !== state.cell.registration_id
        ) {
          fail("target cell returned an invalid provisioning reservation", 502);
        }
        state = await this.advance(state, "target_reserved");
      }

      // Always replay the same cell operation, including after completion. The
      // cell reissues a fresh bootstrap token only while its exact receipt still
      // points at a pending, unclaimed account. The token stays on this stack.
      cell = await this.exactCell(state);
      cellReceipt = await this.provisionAtCell(state, cell, request);
      account = cellReceipt.account;
      if (state.account) {
        for (
          const field of ["account_id", "operator_id", "status"]
        ) {
          if (state.account[field] !== account[field]) {
            fail("cell provisioning receipt changed across replay", 409);
          }
        }
      } else {
        state = await this.advance(state, "cell_acknowledged", {
          account: {
            account_id: account.account_id,
            operator_id: account.operator_id,
            status: account.status,
          },
        });
      }

      if (!phaseAtLeast(state, "target_attached")) {
        const attached = await this.targetRequestImpl(
          state.cell.name,
          "/provision/attach",
          {
            provision_id: state.provision_id,
            registration_id: state.cell.registration_id,
            account_id: state.account.account_id,
            route_epoch: 0,
          },
        );
        if (
          attached?.provision_id !== state.provision_id ||
          attached?.account_id !== state.account.account_id ||
          attached?.attached !== true
        ) {
          fail("target cell returned an invalid provisioning attachment", 502);
        }
        state = await this.advance(state, "target_attached");
      }

      if (!phaseAtLeast(state, "pending_projected")) {
        const startedAt = this.now().toISOString();
        await this.projectPending(state, startedAt);
        state = await this.advance(state, "pending_projected", {
          window_started_at: startedAt,
        });
      }

      const routeKey = `acct:${state.account.account_id}`;
      const route = {
        cell: state.cell.name,
        endpoint: cell.endpoint,
        region: cell.region ?? null,
        region_code: cell.region_code ?? null,
        cell_registration_id: state.cell.registration_id,
        epoch: 0,
      };
      if (!phaseAtLeast(state, "route_projected")) {
        const current = await this.env.DIRECTORY.get(routeKey, {
          type: "json",
        });
        if (
          current &&
          (
            current.cell !== route.cell ||
            current.cell_registration_id !== route.cell_registration_id ||
            (Number.isSafeInteger(current.epoch) ? current.epoch : 0) !== 0
          )
        ) {
          fail("account route changed before signup projection", 409);
        }
        await this.env.DIRECTORY.put(routeKey, JSON.stringify(route));
        state = await this.advance(state, "route_projected");
      }

      if (!phaseAtLeast(state, "resident_promoted")) {
        const promoted = await this.targetRequestImpl(
          state.cell.name,
          "/provision/promote",
          {
            provision_id: state.provision_id,
            registration_id: state.cell.registration_id,
            account_id: state.account.account_id,
            route_epoch: 0,
          },
        );
        if (
          promoted?.provision_id !== state.provision_id ||
          promoted?.account_id !== state.account.account_id ||
          promoted?.resident !== true
        ) {
          fail("target cell returned an invalid resident promotion", 502);
        }
        state = await this.advance(state, "resident_promoted");
      }

      if (!phaseAtLeast(state, "completed")) {
        state = await this.advance(state, "completed");
        await this.recordObservation("provisioned");
      }
    } catch (error) {
      if (provisionAttempt) await this.recordObservation("provision_failed");
      throw error;
    }

    if (!state.email_attempted) {
      // The window to confirm the address begins with this email. The pending
      // entry already says so if it was written a moment ago, and KV refuses a
      // second write to one key within a second. It is older if an earlier run
      // stopped before the email. Versions without window_started_at wrote the
      // start of the attempt into it.
      let startedAt = state.window_started_at ?? state.created_at;
      const now = this.now();
      if (now - Date.parse(startedAt) > 10_000) {
        startedAt = now.toISOString();
        await this.projectPending(state, startedAt);
      }
      // Email is best-effort at-most-once. Persist intent before the external
      // send; if the Worker dies after this checkpoint, the explicit resend
      // endpoint is the recovery path rather than duplicate delivery. From
      // here on, no run moves the window.
      state = await this.save({
        ...state,
        window_started_at: startedAt,
        email_attempted: true,
        verification_email_sent: false,
      });
      let emailSent = false;
      try {
        emailSent = await this.sendVerification({
          origin: typeof input.origin === "string" ? input.origin : "",
          email: request.email,
          account_id: state.account.account_id,
          cell_name: state.cell.name,
        });
        if (emailSent) {
          // Not in the pending record: it was written a moment ago and KV
          // refuses a second write to one key within a second. The key spaces
          // the first resend; the send cap counts this email by default.
          await this.env.DIRECTORY.put(
            `verify-cooldown:${state.account.account_id}`,
            JSON.stringify({ last_email_at: this.now().toISOString() }),
            { expirationTtl: 120 },
          );
          await this.logVerification({
            cell,
            account_id: state.account.account_id,
            email: request.email,
          });
        }
      } catch {
        console.log(
          `signup: verification email step failed for ${state.account.account_id} (reason=email_send_or_record_error)`,
        );
      }
      await this.recordObservation(emailSent === true ? "email_signup_sent" : "email_signup_failed");
      if (emailSent) {
        state = await this.save({
          ...state,
          verification_email_sent: true,
        });
      }
    }

    return json({
      schema_version: "witself.v0",
      provision_id: state.provision_id,
      replayed: cellReceipt.replayed,
      account_id: account.account_id,
      operator_id: account.operator_id,
      email: account.email,
      status: account.status,
      verification_email_sent: state.verification_email_sent,
      cell: { name: state.cell.name, endpoint: cell.endpoint },
      bootstrap_token: account.bootstrap_token,
    }, 201);
  }

  async reserveInvite(input) {
    const inviteCode = input?.invite;
    const provisionID = input?.provision_id;
    const fingerprint = input?.request_fingerprint;
    if (
      !INVITE_CODE.test(inviteCode ?? "") ||
      !PROVISION_ID.test(provisionID ?? "") ||
      !/^[0-9a-f]{64}$/.test(fingerprint ?? "") ||
      this.objectName !== `invite:${inviteCode}`
    ) {
      fail("invalid invite reservation", 400);
    }
    const inviteKey = `invite:${inviteCode}`;
    const invite = await this.env.DIRECTORY.get(inviteKey, {
      type: "json",
    });
    const generation = invite?.created_at ?? "legacy";
    const nowMs = this.now().getTime();
    if (typeof this.storage.transaction !== "function") {
      fail("invite reservation transaction is unavailable", 503);
    }
    const outcome = await this.storage.transaction(async (txn) => {
      const indexKey = `${INVITE_USE_INDEX_PREFIX}${provisionID}`;
      const indexed = await txn.get(indexKey);
      if (indexed) {
        if (
          !isObject(indexed) ||
          typeof indexed.generation !== "string" ||
          ![0, 1].includes(indexed.use_key_version) ||
          typeof indexed.request_fingerprint !== "string"
        ) {
          fail("invite reservation is unavailable", 503);
        }
        if (indexed.request_fingerprint !== fingerprint) {
          fail(
            "provision_id conflicts with an existing invite reservation",
            409,
          );
        }
        const indexedUseKey = inviteUseKey(
          indexed.generation,
          provisionID,
          indexed.use_key_version,
        );
        const existing = await txn.get(indexedUseKey);
        if (
          !isObject(existing) ||
          existing.request_fingerprint !== indexed.request_fingerprint ||
          !Number.isSafeInteger(existing.uses) ||
          existing.uses < 1
        ) {
          fail("invite reservation is unavailable", 503);
        }
        const currentCountState = await txn.get(INVITE_COUNT_KEY);
        const projectionCount =
          currentCountState?.generation === indexed.generation &&
            Number.isSafeInteger(currentCountState.count) &&
            currentCountState.count >= existing.uses
            ? currentCountState.count
            : null;
        return {
          count: projectionCount ?? existing.uses,
          snapshot: existing.snapshot,
          generation: indexed.generation,
          projection_count: projectionCount,
        };
      }

      // Pre-index deployments used one stable unversioned record per
      // provision id. Check it before touching current-generation count state
      // so an ambiguous old reservation can still replay after delete/recreate.
      const legacyUseKey = inviteUseKey(generation, provisionID, 0);
      const legacyExisting = await txn.get(legacyUseKey);
      if (legacyExisting) {
        if (legacyExisting.request_fingerprint !== fingerprint) {
          fail(
            "provision_id conflicts with an existing invite reservation",
            409,
          );
        }
        const legacyCountState = await txn.get(INVITE_COUNT_KEY);
        const legacyGeneration = typeof legacyExisting.generation === "string"
          ? legacyExisting.generation
          : legacyCountState?.use_key_version !== 1 &&
              typeof legacyCountState?.generation === "string"
          ? legacyCountState.generation
          : null;
        const legacyCount = Number.isSafeInteger(legacyExisting.uses) &&
            legacyExisting.uses >= 1
          ? legacyExisting.uses
          : legacyGeneration !== null &&
              legacyCountState?.generation === legacyGeneration &&
              Number.isSafeInteger(legacyCountState.count) &&
              legacyCountState.count >= 1
          ? legacyCountState.count
          : 0;
        const projectionCount =
          legacyGeneration !== null &&
            legacyCountState?.generation === legacyGeneration &&
            Number.isSafeInteger(legacyCountState.count) &&
            legacyCountState.count >= legacyCount
            ? legacyCountState.count
            : null;
        return {
          count: projectionCount ?? legacyCount,
          snapshot: legacyExisting.snapshot,
          generation: legacyGeneration,
          projection_count: projectionCount,
        };
      }

      let countState = await txn.get(INVITE_COUNT_KEY);
      let useKeyVersion;
      if (!countState || countState.generation !== generation) {
        countState = {
          generation,
          count:
            Number.isSafeInteger(invite?.uses) && invite.uses >= 0
              ? invite.uses
              : 0,
          use_key_version: 1,
        };
        useKeyVersion = 1;
      } else {
        // Count states created before generation-scoped keys keep reading and
        // writing their unversioned records so retries remain idempotent after
        // deployment. Fresh states and every later generation use v1 keys.
        useKeyVersion = countState.use_key_version === 1 ? 1 : 0;
      }
      if (
        !Number.isSafeInteger(countState.count) ||
        countState.count < 0
      ) {
        fail("invite count is unavailable", 503);
      }
      const useKey = inviteUseKey(generation, provisionID, useKeyVersion);
      const existing = await txn.get(useKey);
      if (existing) {
        if (existing.request_fingerprint !== fingerprint) {
          fail(
            "provision_id conflicts with an existing invite reservation",
            409,
          );
        }
        return {
          count: countState.count,
          snapshot: existing.snapshot,
          generation,
          projection_count: countState.count,
        };
      }

      const verdict = inviteVerdict(invite, countState.count, nowMs);
      if (!verdict.valid) {
        fail(`invalid invite: ${verdict.reason}`, 403);
      }
      const snapshot = inviteSnapshot(invite);
      const nextCount = countState.count + 1;
      await txn.put(useKey, {
        provision_id: provisionID,
        request_fingerprint: fingerprint,
        snapshot,
        reserved_at: this.now().toISOString(),
        generation,
        uses: nextCount,
      });
      await txn.put(indexKey, {
        generation,
        use_key_version: useKeyVersion,
        request_fingerprint: fingerprint,
      });
      await txn.put(INVITE_COUNT_KEY, {
        generation,
        count: nextCount,
        ...(useKeyVersion === 1 ? { use_key_version: 1 } : {}),
      });
      return {
        count: nextCount,
        snapshot,
        generation,
        projection_count: nextCount,
      };
    });

    // KV remains an admin/read projection. A retry repairs an interrupted
    // projection from the exact durable count without consuming twice.
    const fresh = await this.env.DIRECTORY.get(inviteKey, {
      type: "json",
    });
    if (
      outcome.generation !== null &&
      outcome.projection_count !== null &&
      fresh &&
      (fresh.created_at ?? "legacy") === outcome.generation
    ) {
      await this.env.DIRECTORY.put(
        inviteKey,
        JSON.stringify({ ...fresh, uses: outcome.projection_count }),
      );
    }
    return json({
      ok: true,
      provision_id: provisionID,
      invite: inviteCode,
      snapshot: outcome.snapshot,
      uses: outcome.count,
    });
  }

  async consumeCounter(input) {
    const provisionID = input?.provision_id;
    const limit = input?.limit;
    if (
      !this.objectName.startsWith("signup-counter:") ||
      !PROVISION_ID.test(provisionID ?? "") ||
      !Number.isSafeInteger(limit) ||
      limit < 1
    ) {
      fail("invalid signup counter consumption", 400);
    }
    if (typeof this.storage.transaction !== "function") {
      fail("signup counter transaction is unavailable", 503);
    }
    const verdict = await this.storage.transaction((transaction) =>
      consumeSignupCounter(transaction, {
        provisionId: provisionID,
        limit,
        now: this.now(),
      })
    );
    return json({
      ok: true,
      scope: this.objectName,
      provision_id: provisionID,
      ...verdict,
    });
  }

  async requestInviteAuthority(input) {
    if (!this.env.ACCOUNT_SIGNUP) {
      fail("account signup Durable Object is unavailable", 503);
    }
    let response;
    try {
      const id = this.env.ACCOUNT_SIGNUP.idFromName(
        `invite:${input.invite}`,
      );
      response = await this.env.ACCOUNT_SIGNUP.get(id).fetch(
        new Request("https://account-signup.internal/invite/reserve", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify(input),
        }),
      );
    } catch {
      fail("invite reservation outcome is ambiguous", 502);
    }
    const { body } = await responseBody(response);
    if (!response.ok || body?.ok !== true) {
      const authorityError = typeof body?.error === "string" &&
          SAFE_INVITE_AUTHORITY_ERRORS.has(body.error)
        ? body.error
        : response.ok
        ? "invite reservation returned an invalid response"
        : `invite reservation failed (HTTP ${response.status})`;
      fail(
        authorityError,
        response.ok ? 502 : response.status,
      );
    }
    return body;
  }

  async requestCounterAuthority(input) {
    if (!this.env.ACCOUNT_SIGNUP) {
      fail("account signup Durable Object is unavailable", 503);
    }
    const id = this.env.ACCOUNT_SIGNUP.idFromName(input.scope);
    let response;
    try {
      response = await this.env.ACCOUNT_SIGNUP.get(id).fetch(
        new Request("https://account-signup.internal/counter/consume", {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            provision_id: input.provision_id,
            limit: input.limit,
          }),
        }),
      );
    } catch (error) {
      fail(
        `signup counter outcome is ambiguous: ${String(error?.message ?? error)}`,
        502,
      );
    }
    const { text, body } = await responseBody(response);
    if (
      !response.ok ||
      body?.ok !== true ||
      typeof body?.allowed !== "boolean"
    ) {
      fail(
        body?.error ??
          `signup counter returned HTTP ${response.status}: ${text.slice(0, 120)}`,
        response.ok ? 502 : response.status,
      );
    }
    return body;
  }

  async requestTargetCoordinator(cellName, path, payload) {
    if (!this.env.CELL_COORDINATOR) {
      fail("target cell coordinator Durable Object is unavailable", 503);
    }
    const id = this.env.CELL_COORDINATOR.idFromName(cellName);
    let response;
    try {
      response = await this.env.CELL_COORDINATOR.get(id).fetch(
        new Request(`https://target-cell.internal${path}`, {
          method: "POST",
          headers: { "Content-Type": "application/json" },
          body: JSON.stringify({
            cell_name: cellName,
            ...payload,
          }),
        }),
      );
    } catch (error) {
      fail(
        `target cell coordinator outcome is ambiguous: ${String(error?.message ?? error)}`,
        502,
      );
    }
    const { text, body } = await responseBody(response);
    if (!response.ok || body?.ok !== true) {
      fail(
        body?.error ??
          `target cell coordinator returned HTTP ${response.status}: ${text.slice(0, 120)}`,
        response.ok ? 502 : response.status,
      );
    }
    return body;
  }

  async exactCell(state) {
    const cell = await this.env.DIRECTORY.get(
      `cell:${state.cell.name}`,
      { type: "json" },
    );
    if (
      !cell?.endpoint ||
      !cell?.provision_token ||
      (cell.registration_id ?? cell.registered_at) !==
        state.cell.registration_id
    ) {
      fail(
        `selected cell ${state.cell.name} registration is unavailable`,
        503,
      );
    }
    return { ...cell, name: state.cell.name };
  }

  async requireProvisionProtocol(cell) {
    let response;
    try {
      response = await this.fetchImpl(`${cell.endpoint}/v1/version`, {
        method: "GET",
        signal: AbortSignal.timeout(10_000),
      });
    } catch (error) {
      fail(
        `cell ${cell.name} provision protocol probe failed: ${String(error?.message ?? error)}`,
        502,
      );
    }
    const { text, body } = await responseBody(response);
    if (
      !response.ok ||
      !isObject(body) ||
      body.account_provision_protocol !== 1
    ) {
      fail(
        `cell ${cell.name} does not attest account provision protocol 1: HTTP ${response.status} ${text.slice(0, 120)}`,
        409,
      );
    }
  }

  async provisionAtCell(state, cell, request) {
    let response;
    try {
      response = await this.fetchImpl(
        `${cell.endpoint}/v1/accounts:provision-exact`,
        {
          method: "POST",
          headers: {
            "Content-Type": "application/json",
            Authorization: `Bearer ${cell.provision_token}`,
          },
          body: JSON.stringify({
            email: request.email,
            display_name: request.display_name,
            provision_id: state.provision_id,
            ...(request.consent_terms_version !== ""
              ? {
                consent_terms_version: request.consent_terms_version,
                consent_privacy_version: request.consent_privacy_version,
              }
              : {}),
          }),
          signal: AbortSignal.timeout(15_000),
        },
      );
    } catch (error) {
      fail(
        `cell ${cell.name} provisioning outcome is ambiguous: ${String(error?.message ?? error)}`,
        502,
      );
    }
    const { text, body } = await responseBody(response);
    if (!response.ok) {
      if (response.status === 404 || response.status === 405) {
        fail(
          `cell ${cell.name} exact provision route is not available yet`,
          502,
        );
      }
      if (
        response.status === 409 && state.account &&
        await this.accountClosed(cell, state.account.account_id)
      ) {
        fail(
          "the account of this sign-up is closed: an account closes when its email address is not confirmed in time. To start again, repeat the command with --name and a new local name",
          409,
        );
      }
      fail(
        body?.error ??
          `cell provisioning failed (${cell.name}): HTTP ${response.status}`,
        response.status >= 400 && response.status < 500
          ? response.status
          : 502,
      );
    }
    const account = body?.account;
    if (
      response.status !== 201 ||
      body?.schema_version !== "witself.v0" ||
      body?.provision_id !== state.provision_id ||
      typeof body?.replayed !== "boolean" ||
      !isObject(account) ||
      !ACCOUNT_ID.test(account.account_id ?? "") ||
      typeof account.operator_id !== "string" ||
      account.operator_id.length < 1 ||
      account.email !== request.email ||
      account.status !== "pending" ||
      typeof account.bootstrap_token !== "string" ||
      account.bootstrap_token.length < 1
    ) {
      fail(
        `cell ${cell.name} returned an invalid provision receipt: ${text.slice(0, 120)}`,
        502,
      );
    }
    if (
      request.consent_terms_version !== "" &&
      (
        body.recorded_consent_terms_version !==
          request.consent_terms_version ||
        body.recorded_consent_privacy_version !==
          request.consent_privacy_version
      )
    ) {
      fail(
        `cell ${cell.name} did not confirm the requested consent versions`,
        502,
      );
    }
    return { replayed: body.replayed, account };
  }

  // The cell refuses a replay with one answer for every account that is no
  // longer pending. Only a closed one needs a new sign-up.
  async accountClosed(cell, accountID) {
    try {
      const response = await this.fetchImpl(
        `${cell.endpoint}/v1/accounts/${accountID}:contact`,
        {
          method: "POST",
          headers: { Authorization: `Bearer ${cell.provision_token}` },
          signal: AbortSignal.timeout(15_000),
        },
      );
      return response.ok && (await response.json()).status === "closed";
    } catch {
      return false;
    }
  }

  // created_at is where the window to confirm the address begins. The
  // clean-up, the deadline in a resent email and the oldest-pending metric
  // read it.
  async projectPending(state, startedAt) {
    await this.env.DIRECTORY.put(
      `pending:${state.account.account_id}`,
      JSON.stringify({
        cell: state.cell.name,
        created_at: startedAt,
        route_epoch: 0,
        provision_id: state.provision_id,
      }),
    );
  }

  async advance(state, phase, patch = {}) {
    if (PHASE[phase] < PHASE[state.phase]) {
      fail("account signup phase regressed", 500);
    }
    return this.save({ ...state, ...patch, phase });
  }

  async save(state) {
    if (!Number.isSafeInteger(state.revision + 1)) fail("account signup revision is exhausted", 500);
    const saved = { ...state, revision: state.revision + 1 };
    await this.storage.put(STATE_KEY, saved);
    return saved;
  }
}
