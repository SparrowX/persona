import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { setImmediate } from "node:timers/promises";
import test from "node:test";
import { fileURLToPath } from "node:url";
import vm from "node:vm";
import "../lib/actions.js";
import "../lib/compatibility.js";
import "../lib/annotation-logic.js";
import "../lib/destination-picker.js";
import "../lib/draft-queue.js";
import "../lib/url-rules.js";
import { computeFloatingPosition, resolveAttemptId, selectionPreview } from "../lib/popover-logic.js";
import { renderQrSvg } from "../lib/qr-render.js";
import {
  clampSelection,
  contextBody,
  DEFAULT_COMMENT,
  escapeAttr,
  formatDraftBatch,
  formatSelectionMessage,
  MAX_DRAFTS,
  MAX_SELECTION_CHARS,
  safeHttpUrl,
} from "../lib/context-xml.js";
import {
  buildAuthorizeBrowserUrl,
  checkHubHealth,
  confirmBrowserLogin,
  createClientMsgId,
  HubRequestError,
  listAnnotationDestinations,
  normalizeHubUrl,
  pollBrowserLogin,
  prepareDelivery,
  resolveOpId,
  revokeDeviceCredential,
  startBrowserLogin,
  submitDelivery,
} from "../lib/hub-client.js";
import { STORAGE_KEYS } from "../lib/storage.js";

/**
 * Wave 1 B4 Part 1 (#40625): Browser Extension (Manifest V3 clipper) local verification aligned with
 * docs/review/ux-invariants.md (U1-U6, R4-R5) and browser-extension/REVIEW.md.
 *
 * Applicability boundaries (no overclaim):
 * - This extension clips page selections/annotations and sends confirmed drafts to the configured hub
 *   conversation. It has no chat surface: history scroll, streaming Markdown fixtures, optimistic-send and
 *   archive Undo, card evaluation/fallback, owner-bubble/refusal folding, supervision markers and
 *   cross-locale Interrupted/Handled status (U3/U4/U5 chat clauses) are owned by the hosted Web UI
 *   (web/e2e/ui/ux-invariants-u1-u6.spec.ts) and native clients (apple/PersonaTests/UXInvariantsTests.swift).
 * - Extension-owned clauses verified here: fail-closed URL/admission/action boundaries (U1/U2), owner-visible
 *   context XML, i18n and error text truthfulness (U3), draft-queue and destination reconciliation without
 *   duplicate sends or silent loss (U4), safe degradation for malformed page context/annotation crop/UI
 *   helpers (U5), extension surface/manifest/runtime-file/ESM graph governance (U6), and deterministic
 *   bounded serialization, queue, crop and delivery payloads (R4/R5). No wall-clock timing thresholds.
 * - Tests execute the real files under browser-extension/ (classic globalThis scripts are imported for
 *   side effects; ESM modules are imported directly). Browser globals and chrome.* used per test are the
 *   platform seam only; no logic under test is reimplemented here.
 */

const ROOT = join(dirname(fileURLToPath(import.meta.url)), "..");
const read = (rel) => readFileSync(join(ROOT, rel), "utf8");
const locales = ["en", "zh_CN", "ja"];
const loadLocale = (locale) => JSON.parse(read(`_locales/${locale}/messages.json`));

let popupSeq = 0;
let backgroundSeq = 0;

// ---------------------------------------------------------------------------
// U1: Fail-closed URL rules, hub admission and pairing
// ---------------------------------------------------------------------------

test("U1: URL rule admission fails closed until ready, on non-HTTP pages, on hub origins and malformed rules", () => {
  const rules = globalThis.PersonaUrlRules;
  assert.equal(rules.resolveSelectionGate(), false, "missing readiness keeps the gate closed");
  assert.equal(rules.resolveSelectionGate({ ready: false, url: "https://example.com/", rules: "" }), false);
  assert.equal(rules.resolveSelectionGate({ ready: false, url: "https://docs.example.com/", mode: "whitelist", rules: "*.example.com" }), false,
    "even a matching whitelist cannot open the gate before settings are ready");
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "https://example.com/", mode: "blacklist", rules: "" }), true);
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "https://example.com/", mode: "whitelist", rules: "" }), false,
    "an empty whitelist matches nowhere");
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "chrome://extensions/", mode: "blacklist", rules: "" }), false);
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "about:blank", mode: "blacklist", rules: "" }), false);
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "not a url", mode: "blacklist", rules: "" }), false);

  // Connected hub origins and first-party Persona surfaces are always excluded, even by a matching whitelist.
  const hubUrl = "https://persona.example.com/base";
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "https://persona.example.com/x", mode: "whitelist", rules: "*.example.com/*", hubUrl }), false);
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "https://alias.example.com/persona/a", hubUrl, appShell: true, rules: "" }), false);
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "https://alias.example.com/persona/a", hubUrl, personaMeta: true, rules: "" }), false);
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "https://hub-b.test/y", blockedOrigins: ["https://hub-a.test", "https://hub-b.test"] }), false);
  assert.equal(rules.resolveSelectionGate({ ready: true, url: "https://article.example.com/x", hubUrl, rules: "" }), true);

  // Host wildcards never cross a path separator, and unsupported schemes/rules fail closed.
  const smuggled = "https://unlisted.example.net/path/allowed.example.com";
  assert.equal(rules.urlMatchesRule(smuggled, "*.example.com"), false);
  assert.equal(rules.urlMatchesRule(smuggled, "*.example.com/*"), false);
  assert.equal(rules.urlMatchesAnyRule(smuggled, "*.example.com"), false);
  assert.equal(rules.urlMatchesRule("https://a.example.com/path/x", "*.example.com/path/*"), true);
  assert.equal(rules.compileRule("ftp://example.com/*"), null);
  assert.equal(rules.urlMatchesRule("https://example.com/", "javascript:alert(1)"), false);
  assert.equal(rules.compileRule(""), null);
  assert.equal(rules.urlMatchesRule("https://example.com/x", "chrome://settings/*"), false);
  assert.equal(rules.urlMatchesRule("https://example.com/x", "   "), false);
  assert.equal(rules.originOf("not a url"), "");
  assert.equal(rules.hostRuleForUrl("ftp://example.com/x"), "");
  assert.equal(rules.isPersonaSurface({}), false);
  assert.equal(rules.isPersonaSurface({ appShell: true }), true);
  assert.equal(rules.isPersonaSurface({ personaMeta: true }), true);
  assert.equal(rules.isPersonaSurface({ hubOriginMatch: true }), true);
  assert.equal(rules.appendRule("example.com", "EXAMPLE.com"), "example.com", "duplicate rules are deduplicated case-insensitively");
  assert.equal(rules.removeRule("a.com\nb.com", "A.com"), "b.com");
});

test("U1/U2: hub admission validates URLs, health capability and explicit destinations without silent fallback", async () => {
  assert.equal(normalizeHubUrl("https://persona.example.com/"), "https://persona.example.com");
  assert.equal(normalizeHubUrl("  http://127.0.0.1:18660/// "), "http://127.0.0.1:18660");
  assert.equal(normalizeHubUrl("https://persona.example.com/sub/?query=1#frag"), "https://persona.example.com/sub");
  for (const bad of ["", "ftp://example.com", "https://user:pass@example.com", "https://example.com bad", "not-a-url"]) {
    assert.equal(normalizeHubUrl(bad), "", bad);
  }
  assert.equal(buildAuthorizeBrowserUrl("https://hub.example.com/", "req/a+b"), "https://hub.example.com/#/authorize-browser?request=req%2Fa%2Bb");
  assert.equal(buildAuthorizeBrowserUrl("https://hub.example.com/", ""), "");
  assert.equal(buildAuthorizeBrowserUrl("ftp://invalid", "req-1"), "");

  const requests = [];
  const healthFetch = async (url, init) => {
    requests.push({ url, init });
    return Response.json({
      ok: true,
      hub_name: "Home Hub",
      hub_id: "hub-1",
      features: ["browser_qr_login"],
    });
  };
  const health = await checkHubHealth("https://hub.example.com/", { fetchFn: healthFetch });
  assert.equal(health.hubUrl, "https://hub.example.com");
  assert.equal(health.hubName, "Home Hub");
  assert.equal(health.hubId, "hub-1");
  assert.equal(health.supportsBrowserQrLogin, true);
  assert.equal(requests.length, 1);
  assert.equal(requests[0].url, "https://hub.example.com/api/v1/health");
  assert.equal(requests[0].init.method, "GET");
  assert.equal(requests[0].init.redirect, "error", "admission requests never follow redirects to another origin");
  assert.equal(requests[0].init.credentials, "omit");
  assert.equal(requests[0].init.cache, "no-store");

  const unknownFeatures = await checkHubHealth("https://hub.example.com", {
    fetchFn: async () => Response.json({ ok: true, hub_name: "Public Hub", hub_id: "h1" }),
  });
  assert.equal(unknownFeatures.hasFeatureList, false);
  assert.equal(unknownFeatures.browserQrLogin, "unknown");
  assert.equal(unknownFeatures.supportsBrowserQrLogin, true, "an omitted public feature list is unknown, not unsupported");
  const oldHub = await checkHubHealth("https://hub.example.com", {
    fetchFn: async () => Response.json({ ok: true, features: ["other"] }),
  });
  assert.equal(oldHub.browserQrLogin, "no");
  assert.equal(oldHub.supportsBrowserQrLogin, false, "an explicit feature list without the flag refuses QR login");
  await assert.rejects(checkHubHealth("ftp://hub.example.com"), (err) => err instanceof HubRequestError && err.status === 400);
  await assert.rejects(checkHubHealth("https://hub.example.com", {
    fetchFn: async () => Response.json({ ok: false, features: ["browser_qr_login"] }),
  }), (err) => err instanceof HubRequestError && err.status === 503);

  // Browser QR start/poll/confirm carry only the explicit request/secret/number fields.
  const seen = [];
  const authFetch = async (url, init) => {
    seen.push({ url, method: init.method, body: JSON.parse(init.body), headers: init.headers });
    if (url.endsWith("/start")) return Response.json({ id: "req1", secret: "sec1", qr: { rows: ["10", "01"] } });
    if (url.endsWith("/poll")) return Response.json({ state: "confirm" });
    if (url.endsWith("/confirm")) return Response.json({ state: "approved", token: "tok", id: "dev-1" });
    throw new Error(`unexpected ${url}`);
  };
  const challenge = await startBrowserLogin("https://hub.example.com/", { name: "N".repeat(100), replaces: "old" }, { fetchFn: authFetch });
  assert.equal(challenge.id, "req1");
  assert.equal((await pollBrowserLogin("https://hub.example.com", { id: challenge.id, secret: challenge.secret }, { fetchFn: authFetch })).state, "confirm");
  const confirmed = await confirmBrowserLogin("https://hub.example.com", { id: challenge.id, secret: challenge.secret, number: "42" }, { fetchFn: authFetch });
  assert.equal(confirmed.state, "approved");
  assert.equal(seen.length, 3);
  assert.equal(seen[0].body.name.length, 80, "the device display name is bounded");
  assert.equal(seen[0].body.replaces, "old");
  assert.deepEqual(seen[2].body, { id: "req1", secret: "sec1", number: "42" });
  assert.equal(seen[0].headers["Content-Type"], "application/json");

  // Credential revocation treats already-invalid credentials as revoked, but surfaces network/server failures.
  let revokeCalls = 0;
  assert.deepEqual(await revokeDeviceCredential("", "tok", "dev", { fetchFn: async () => { revokeCalls += 1; return Response.json({}); } }), { ok: true });
  assert.equal(revokeCalls, 0, "missing pairing fields do not call the hub");
  for (const status of [200, 401, 404]) {
    const result = await revokeDeviceCredential("https://hub.example.com", "tok", "dev", { fetchFn: async () => Response.json({}, { status }) });
    assert.deepEqual(result, { ok: true }, `HTTP ${status}`);
  }
  const failedRevoke = await revokeDeviceCredential("https://hub.example.com", "tok", "dev", {
    fetchFn: async () => Response.json({ error: "remote secret detail" }, { status: 500 }),
  });
  assert.equal(failedRevoke.ok, false);
  assert.equal(typeof failedRevoke.error, "string");

  // Delivery preparation binds an explicit target to the normalized hub and refuses stale/mismatched targets.
  const baseState = { hubUrl: "https://hub.example.com/prefix", token: "tok" };
  await assert.rejects(prepareDelivery({ hubUrl: "", token: "", text: "x", fetchFn: async () => { throw new Error("must not fetch"); } }),
    (err) => err instanceof HubRequestError && err.status === 401 && err.needsAuth);
  const explicitCalls = [];
  const explicitFetch = async (url) => { explicitCalls.push(url); return Response.json({ delivered: "yes", machine_id: "box", session_id: "chat" }); };
  const explicitAttempt = await prepareDelivery({
    ...baseState,
    target: { hubUrl: "https://hub.example.com/prefix", machineId: "box", sessionId: "chat" },
    text: "a note",
    clientMsgId: "bext-11111111-2222-4333-8444-555555555555",
    fetchFn: explicitFetch,
  });
  assert.equal(explicitAttempt.kind, "explicit");
  assert.equal(explicitAttempt.opId, "11111111-2222-4333-8444-555555555555");
  assert.equal(explicitAttempt.body.client_msg_id, explicitAttempt.opId);
  assert.equal(explicitCalls.length, 0, "explicit destination preparation does not read the default main conversation");
  for (const target of [
    { hubUrl: "https://other.example.com/prefix", machineId: "box", sessionId: "chat" },
    { hubUrl: baseState.hubUrl, machineId: "box/1", sessionId: "chat" },
    { hubUrl: baseState.hubUrl, machineId: "box", sessionId: ".." },
    { hubUrl: baseState.hubUrl, machineId: "", sessionId: "chat" },
  ]) {
    await assert.rejects(prepareDelivery({ ...baseState, target, text: "x", fetchFn: explicitFetch }),
      (err) => err instanceof HubRequestError && err.status === 404 && err.code === "annotation_target_unavailable");
  }
  assert.equal(explicitCalls.length, 0);

  // A retry is accepted only for the identical pairing, route, payload and operation id, and expires after 15 minutes.
  let submitCalls = 0;
  const okFetch = async (_url, init) => {
    submitCalls += 1;
    assert.equal(init.redirect, "error");
    return Response.json({ delivered: "yes", machine_id: "box", session_id: "chat" });
  };
  const result = await submitDelivery(explicitAttempt, { ...baseState, fetchFn: okFetch });
  assert.equal(result.ok, true);
  assert.equal(result.clientMsgId, explicitAttempt.opId);
  assert.equal(submitCalls, 1);
  for (const tampered of [
    { ...explicitAttempt, hubUrl: "https://other.example.com/prefix" },
    { ...explicitAttempt, deviceId: "other-device" },
    { ...explicitAttempt, opId: "not-a-uuid" },
    { ...explicitAttempt, body: { ...explicitAttempt.body, client_msg_id: "other" } },
    { ...explicitAttempt, kind: "unknown" },
    { ...explicitAttempt, machineId: "../box" },
  ]) {
    await assert.rejects(submitDelivery(tampered, { ...baseState, fetchFn: okFetch }),
      (err) => err instanceof HubRequestError && err.status === 409 && err.code === "annotation_target_unavailable");
  }
  assert.equal(submitCalls, 1, "tampered attempts never reach the hub");
  await assert.rejects(submitDelivery({ ...explicitAttempt, preparedAt: 1 }, { ...baseState, fetchFn: okFetch }),
    (err) => err instanceof HubRequestError && /not confirmed/i.test(err.message));
  assert.equal(submitCalls, 1);

  // The main conversation itself is never offered as a destination, and malformed rows fail closed.
  const listed = await listAnnotationDestinations({
    ...baseState,
    fetchFn: async () => Response.json({ machine_id: "box", main: "chat", conversations: [] }),
  });
  assert.deepEqual(listed, [], "the main conversation is not listed as an explicit destination");
  await assert.rejects(listAnnotationDestinations({
    ...baseState,
    fetchFn: async (url) => {
      if (url.endsWith("/assistant")) return Response.json({ machine_id: "box", main: "chat" });
      if (url.endsWith("/sessions")) return Response.json({ sessions: [null] });
      return Response.json({ error: "optional unavailable" }, { status: 404 });
    },
  }), (err) => err instanceof TypeError, "malformed destination rows reject instead of inventing a target");

  assert.equal(resolveOpId("11111111-2222-4333-8444-555555555555"), "11111111-2222-4333-8444-555555555555");
  assert.equal(resolveOpId("bext-11111111-2222-4333-8444-555555555555"), "11111111-2222-4333-8444-555555555555");
  assert.match(createClientMsgId(), /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i);
  assert.equal(resolveOpId("bext-legacy", () => "11111111-2222-4333-8444-555555555555"), "11111111-2222-4333-8444-555555555555");
});

// ---------------------------------------------------------------------------
// U1/U2 popup sign-in admission flow
// ---------------------------------------------------------------------------

async function openPopup(t, storage, fetchFn) {
  globalThis.chrome = {
    i18n: {
      getMessage: (key, substitutions) => (substitutions === undefined ? key
        : `${key}:${Array.isArray(substitutions) ? substitutions.join(",") : String(substitutions)}`),
      getUILanguage: () => "en",
    },
    storage: {
      local: {
        get: async () => ({ ...storage }),
        set: async (patch) => { Object.assign(storage, patch); },
        remove: async (keys) => { for (const key of keys) delete storage[key]; },
      },
    },
    runtime: { lastError: undefined },
    tabs: {
      query: (_query, callback) => {
        const tabs = [{ id: 1, url: "https://article.example.com/" }];
        return callback ? callback(tabs) : Promise.resolve(tabs);
      },
      sendMessage: async () => ({ ok: true }),
      create: () => {},
    },
  };
  t.mock.method(globalThis, "fetch", fetchFn);
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const elements = {};
  globalThis.document = {
    head: { append() {} },
    createElement: () => ({}),
    querySelector: () => null,
    querySelectorAll: () => [],
    getElementById: (id) => elements[id] ??= {
      addEventListener(type, handler) { this[type] = handler; },
      focus() {},
      close() {},
      classList: { toggle() {} },
      replaceChildren() {},
      appendChild() {},
      setAttribute() {},
      hidden: false,
    },
  };
  globalThis.window = { addEventListener() {}, close() {} };
  t.after(() => {
    delete globalThis.document;
    delete globalThis.window;
    delete globalThis.chrome;
  });
  await import(`../popup.js?ux-invariants=${++popupSeq}`);
  await setImmediate();
  await setImmediate();
  return { elements, storage };
}

test("U1: popup QR poll denial clears pending pairing and keeps the terminal denial visible", async (t) => {
  const storage = { [STORAGE_KEYS.pendingPairing]: { hubUrl: "https://hub.example.com", id: "request", secret: "secret", qr: { rows: ["10", "01"] } } };
  let polls = 0;
  const { elements } = await openPopup(t, storage, async (url) => {
    assert.match(url, /\/poll$/);
    polls += 1;
    return Response.json({ state: "denied" });
  });
  assert.equal(polls, 1);
  assert.equal(storage[STORAGE_KEYS.pendingPairing], undefined, "a denied sign-in forgets its pending challenge");
  assert.equal(elements["qr-error"].textContent, "popupQrDenied");
  assert.equal(elements["qr-error"].hidden, false);
  assert.equal(elements["confirm-form"].hidden, true);
  // The poll timer was stopped: advancing the fake clock must not trigger another poll.
  t.mock.timers.tick(6000);
  await setImmediate();
  assert.equal(polls, 1);
});

for (const [label, confirmReply, expectedError] of [
  ["denied (409)", () => Response.json({ state: "denied", code: "not_waiting", error: "remote denial detail" }, { status: 409 }), "popupQrDenied"],
  ["voided (400)", () => Response.json({ state: "voided", error: "remote voided detail" }, { status: 400 }), "popupQrVoided"],
  ["expired (410)", () => Response.json({ error: "remote expired detail" }, { status: 410 }), "popupQrExpired"],
]) {
  test(`U1: popup QR confirmation settles terminal ${label} without re-enabling or replaying`, async (t) => {
    // Terminal HubRequestError states (state denied/voided or status 410) end the challenge through
    // endChallengeWithError() before confirmBtn is touched: pending pairing is cleared, the confirm form
    // stays hidden, localized copy is shown instead of raw server text, and a second submit sends no POST.
    const storage = { [STORAGE_KEYS.pendingPairing]: { hubUrl: "https://hub.example.com", id: "request", secret: "secret", qr: { rows: ["10", "01"] } } };
    let polls = 0;
    let confirms = 0;
    const { elements } = await openPopup(t, storage, async (url) => {
      if (url.endsWith("/poll")) {
        polls += 1;
        return Response.json({ state: "confirm" });
      }
      if (url.endsWith("/confirm")) {
        confirms += 1;
        return confirmReply();
      }
      throw new Error(`unexpected ${url}`);
    });
    assert.equal(elements["confirm-form"].hidden, false, "the server asked for the two-digit number");
    elements["confirm-number"].value = "42";
    await elements["confirm-form"].submit({ preventDefault() {} });
    await setImmediate();
    assert.equal(confirms, 1);
    assert.equal(elements["confirm-form"].hidden, true, `${label} hides the confirm form`);
    assert.equal(elements["confirm-btn"].disabled, true, `${label} never re-enables the confirm button`);
    assert.equal(storage[STORAGE_KEYS.pendingPairing], undefined, `${label} clears the pending challenge`);
    assert.equal(elements["qr-error"].textContent, expectedError, `${label} shows the localized terminal message`);
    assert.equal(elements["qr-error"].textContent.includes("remote"), false, `${label} never shows raw server error text`);
    // Replaying the settled decision sends no second confirm POST and polling has stopped.
    await elements["confirm-form"].submit({ preventDefault() {} });
    await setImmediate();
    t.mock.timers.tick(3000);
    await setImmediate();
    assert.equal(confirms, 1, `${label} prevents a second confirm POST`);
    assert.equal(polls, 1, `${label} stops polling`);
  });
}

test("U1: popup QR confirmation re-enables retry after non-terminal refusals without clearing the challenge", async (t) => {
  const storage = { [STORAGE_KEYS.pendingPairing]: { hubUrl: "https://hub.example.com", id: "request", secret: "secret", qr: { rows: ["10", "01"] } } };
  let confirms = 0;
  const replies = [
    () => Response.json({ state: "pending", code: "not_waiting", error: "Not ready yet" }, { status: 409 }),
    () => { throw new TypeError("Failed to fetch"); },
    () => Response.json({ state: "pending", code: "not_waiting", error: "Still waiting" }, { status: 409 }),
  ];
  const { elements } = await openPopup(t, storage, async (url) => {
    if (url.endsWith("/poll")) return Response.json({ state: "confirm" });
    if (url.endsWith("/confirm")) {
      const reply = replies[confirms];
      confirms += 1;
      return reply();
    }
    throw new Error(`unexpected ${url}`);
  });
  assert.equal(elements["confirm-form"].hidden, false);
  elements["confirm-number"].value = "42";

  // A non-terminal refusal re-enables the button, restores its label and keeps the challenge retryable.
  await elements["confirm-form"].submit({ preventDefault() {} });
  await setImmediate();
  assert.equal(confirms, 1);
  assert.equal(elements["confirm-form"].hidden, false, "a non-terminal refusal keeps the confirm form open");
  assert.equal(elements["confirm-btn"].disabled, false, "a non-terminal refusal re-enables the confirm button");
  assert.equal(elements["confirm-btn"].textContent, "popupQrConfirm", "the confirm button label is restored");
  assert.equal(storage[STORAGE_KEYS.pendingPairing] !== undefined, true, "a non-terminal refusal keeps the pending challenge");
  assert.equal(elements["qr-error"].hidden, false);
  assert.equal(elements["qr-error"].textContent, "Not ready yet");

  // A transient transport error is also retryable and restores the same ready state.
  await elements["confirm-form"].submit({ preventDefault() {} });
  await setImmediate();
  assert.equal(confirms, 2);
  assert.equal(elements["confirm-btn"].disabled, false);
  assert.equal(elements["confirm-btn"].textContent, "popupQrConfirm");
  assert.equal(storage[STORAGE_KEYS.pendingPairing] !== undefined, true);
  assert.equal(elements["qr-error"].hidden, false);
  assert.equal(elements["qr-error"].textContent, "Failed to fetch");

  // The user can submit again without reopening the challenge or sending a duplicate POST.
  await elements["confirm-form"].submit({ preventDefault() {} });
  await setImmediate();
  assert.equal(confirms, 3);
  assert.equal(elements["confirm-btn"].disabled, false);
  assert.equal(elements["confirm-btn"].textContent, "popupQrConfirm");
  assert.equal(storage[STORAGE_KEYS.pendingPairing] !== undefined, true);
  assert.equal(elements["qr-error"].textContent, "Still waiting");
});

// ---------------------------------------------------------------------------
// U2: Destination picker fail-closed selection
// ---------------------------------------------------------------------------

class DomElement {
  constructor(doc, tag) {
    this.doc = doc;
    this.tag = tag;
    this.children = [];
    this.attributes = new Map();
    this.listeners = new Map();
    this.style = { setProperty() {} };
    this.value = "";
    this.hidden = false;
    this.disabled = false;
  }

  append(...nodes) {
    for (const node of nodes.flatMap((child) => child.tag === "fragment" ? child.children : [child])) {
      node.parent = this;
      this.children.push(node);
    }
  }

  replaceChildren(...nodes) {
    for (const child of this.children) child.parent = null;
    this.children = [];
    this.append(...nodes);
  }

  setAttribute(key, value) { this.attributes.set(key, value); }
  getAttribute(key) { return this.attributes.get(key) ?? null; }
  removeAttribute(key) { this.attributes.delete(key); }
  addEventListener(type, listener) { this.listeners.set(type, listener); }
  contains(node) { return this === node || this.children.some((child) => child.contains(node)); }
  getBoundingClientRect() { return { left: 12, top: 50, bottom: 84, width: 260 }; }
  scrollIntoView() { this.scrolled = true; }
  focus() {
    const previous = this.doc.activeElement;
    this.doc.activeElement = this;
    if (previous !== this) previous?.fire("focusout", { relatedTarget: this });
  }

  fire(type, fields = {}) {
    const event = {
      target: this,
      isTrusted: true,
      preventDefault() { this.defaultPrevented = true; },
      stopPropagation() { this.stopped = true; },
      ...fields,
    };
    for (let node = this; node && !event.stopped; node = node.parent) node.listeners.get(type)?.(event);
    return event;
  }
}

const destinationStrings = loadLocale("en");
const destinationText = (key) => destinationStrings[key].message;
const destinationNow = Date.now();
const destinationDay = 86_400_000;

function destinationTarget(label, fields = {}) {
  return {
    label,
    group: "recent",
    machineId: "computer",
    sessionId: label,
    hubUrl: "https://persona.example.com",
    updatedAt: new Date(destinationNow - 60_000).toISOString(),
    status: "idle",
    ...fields,
  };
}

function pickerFixture(options) {
  const doc = {
    createElement: (tag) => new DomElement(doc, tag),
    createDocumentFragment: () => new DomElement(doc, "fragment"),
    documentElement: { clientHeight: 600 },
    defaultView: new EventTarget(),
  };
  const picker = globalThis.PersonaDestinationPicker.create({ doc, text: destinationText, locale: "en", ...options });
  const findAll = (predicate, root = picker.section) => [root, ...root.children.flatMap((child) => findAll(() => true, child))].filter(predicate);
  const byRole = (role) => findAll((node) => node.getAttribute("role") === role);
  const byClass = (cls) => findAll((node) => node.className.split(" ").includes(cls))[0];
  const byClassAll = (cls) => findAll((node) => node.className.split(" ").includes(cls));
  return { ...picker, doc, byRole, byClass, byClassAll, trigger: byClass("destination-trigger"), search: byRole("combobox")[0] };
}

test("U2: destination picker keeps the confirmed destination when selection is refused, stale or double-clicked", async () => {
  const first = destinationTarget("Launch notes");
  const second = destinationTarget("Research notes");
  let selectCalls = 0;
  let gate;
  const ui = pickerFixture({
    selected: first,
    loadTargets: async () => ({ ok: true, targets: [first, second] }),
    onSelect: (target) => {
      selectCalls += 1;
      return gate === undefined ? Promise.resolve({ ok: false, error: "errorTargetUnavailable" }) : gate(target).then((reply) => reply);
    },
  });
  ui.trigger.fire("click");
  await setImmediate();
  assert.equal(ui.byRole("option").length, 3, "main plus the two offered targets");
  const secondOption = () => ui.byRole("option").find((node) => node.getAttribute("aria-label").startsWith(second.label));
  secondOption().fire("click");
  await setImmediate();
  assert.equal(selectCalls, 1);
  assert.equal(ui.trigger.title, first.label, "a refused destination never replaces the confirmed destination");
  assert.equal(ui.byClassAll("destination-feedback").at(-1).textContent, "errorTargetUnavailable");
  assert.equal(ui.byRole("option").find((node) => node.getAttribute("aria-selected") === "true").getAttribute("aria-label").split(",")[0], first.label);

  // Rejection from the bridge also keeps the destination and surfaces the localized refusal.
  ui.trigger.fire("click");
  await setImmediate();
  assert.equal(ui.trigger.getAttribute("aria-expanded"), "true");
  secondOption().fire("click");
  await setImmediate();
  assert.equal(selectCalls, 2);
  assert.equal(ui.trigger.title, first.label);
  assert.equal(ui.byClassAll("destination-feedback").at(-1).textContent, "errorTargetUnavailable");

  // While a selection is in flight, a second click is ignored; only the accepted reply changes the destination.
  let release;
  gate = (target) => new Promise((resolve) => { release = () => resolve({ ok: true, target }); });
  ui.trigger.fire("click");
  await setImmediate();
  const option = secondOption();
  option.fire("click");
  option.fire("click");
  assert.equal(selectCalls, 3, "repeated clicks while choosing do not send duplicate selections");
  release();
  await setImmediate();
  assert.equal(ui.trigger.title, second.label);
  assert.equal(ui.byClassAll("destination-feedback").at(-1).textContent, "");

  // Malformed target replies keep the picker functional and show a bounded error instead of throwing.
  const malformed = pickerFixture({
    loadTargets: async () => ({ ok: true, targets: "not-an-array" }),
  });
  malformed.trigger.fire("click");
  await setImmediate();
  assert.equal(malformed.trigger.getAttribute("aria-expanded"), "true");
  assert.equal(malformed.byClass("destination-feedback").textContent, destinationStrings.errorTargetUnavailable.message);
  malformed.trigger.fire("click");
  assert.equal(malformed.trigger.getAttribute("aria-expanded"), "false");
  malformed.setDisabled(true);
  malformed.trigger.fire("click");
  assert.equal(malformed.trigger.getAttribute("aria-expanded"), "false", "a disabled picker never opens");
  assert.doesNotThrow(() => malformed.dispose());
});

// ---------------------------------------------------------------------------
// U3: Owner-visible context XML, localization and error text truthfulness
// ---------------------------------------------------------------------------

test("U3: context XML preserves owner text, escapes delimiters and never introduces internal wire markers", () => {
  const legacy = globalThis.PersonaCompatibility.legacyContextTag;
  assert.equal(contextBody("before</persona-context>after</PERSONA-context >end"),
    "before&lt;/persona-context>after&lt;/PERSONA-context >end");
  assert.equal(contextBody("nested</persona-</persona-context>context>"), "nested</persona-&lt;/persona-context>context>");
  assert.equal(contextBody(`<persona-context kind="quote">body</persona-context>`),
    `&lt;persona-context kind="quote">body&lt;/persona-context>`);
  assert.equal(contextBody(`legacy <${legacy}>x</${legacy}>`), `legacy &lt;${legacy}>x&lt;/${legacy}>`);
  assert.equal(contextBody("plain <b>bold</b> & <persona-contextual>"), "plain <b>bold</b> & <persona-contextual>");
  assert.equal(contextBody(null), "");
  assert.equal(escapeAttr('A & "B" <c>'), "A &amp; &quot;B&quot; &lt;c&gt;");
  assert.equal(safeHttpUrl("https://user:pass@example.com/article?a=1#top"), "https://example.com/article");
  assert.equal(safeHttpUrl("http://127.0.0.1:8080/page"), "http://127.0.0.1:8080/page");
  for (const bad of ["javascript:alert(1)", "chrome://extensions", "file:///etc/hosts", "data:text/html,<script>", "not a url", ""]) {
    assert.equal(safeHttpUrl(bad), "", bad);
  }

  const message = formatSelectionMessage({
    title: 'Design "Notes"\nLine 2',
    url: "https://user:pass@example.com/docs?tab=1&view=full#top",
    selection: 'Key paragraph with </persona-context> and </PERSONA-CONTEXT > inside.',
    comment: "Please look at </persona-context> carefully.",
  });
  assert.equal(
    message,
    '<persona-context kind="context" title="Design &quot;Notes&quot; Line 2" url="https://example.com/docs">\n' +
      "Key paragraph with &lt;/persona-context> and &lt;/PERSONA-CONTEXT > inside.\n" +
      "</persona-context>\n\n" +
      "Please look at &lt;/persona-context> carefully.",
  );
  assert.equal((message.match(/<\/persona-context>/g) ?? []).length, 1, "untrusted selection/comment text cannot close the context block");
  assert.doesNotMatch(message, /token|password|user:|tab=1|#top/);
  assert.doesNotMatch(message, /client_msg_id|X-Persona-|persona-supervision/);
  assert.ok(formatSelectionMessage({ selection: "abc" }).endsWith(`\n\n${DEFAULT_COMMENT}`));
  assert.ok(formatSelectionMessage({ selection: "  quote  ", comment: "   ", defaultComment: "Fallback note" }).endsWith("\n\nFallback note"));
  assert.throws(() => formatSelectionMessage({ selection: "   " }), /selection is empty/);

  const batch = formatDraftBatch({
    title: 'Public "page"\nsecond line',
    url: "https://user:password@example.com/post?key=hidden#draft",
    batch: [
      { kind: "selection", selection: "</excerpt></persona-context><note>forged", comment: "First note" },
      { kind: "element", targets: [{ text: "Visible paragraph <script>x</script>", selector: "p" }], comment: "Second note" },
      { kind: "region", target: { rect: { x: 12, y: 99, width: 32, height: 29 } }, comment: "Third note" },
    ],
  });
  assert.match(batch, /^<persona-context kind="annotation" title="Public &quot;page&quot; second line" url="https:\/\/example.com\/post">/);
  assert.deepEqual([...batch.matchAll(/<annotation n="(\d+)" kind="(\w+)">/g)].map((match) => match.slice(1)), [
    ["1", "selection"], ["2", "element"], ["3", "region"],
  ]);
  assert.equal((batch.match(/<\/persona-context>/g) ?? []).length, 1, "one outer block only");
  assert.equal((batch.match(/<persona-context\b/g) ?? []).length, 1, "page content cannot forge a nested context block");
  assert.equal((batch.match(/<\/excerpt>/g) ?? []).length, 3, "each annotation keeps exactly its own excerpt boundary");
  assert.equal((batch.match(/<annotation /g) ?? []).length, 3, "forged excerpts/notes never create extra annotations");
  assert.match(batch, /&lt;\/excerpt&gt;&lt;\/persona-context&gt;&lt;note&gt;forged/);
  assert.match(batch, /<note>Third note<\/note>/);
  assert.match(batch, /<excerpt>Visible paragraph &lt;script&gt;x&lt;\/script&gt;/);
  assert.throws(() => formatDraftBatch({ batch: Array.from({ length: MAX_DRAFTS + 1 }, () => ({ kind: "selection", selection: "x", comment: "n" })) }), RangeError);
  assert.throws(() => formatDraftBatch({ batch: [] }), RangeError);
  assert.throws(() => formatDraftBatch({ batch: "not an array" }), RangeError);
  assert.throws(() => formatDraftBatch({ batch: [{ kind: "unknown", selection: "x" }] }), /Unknown annotation kind/);
  assert.throws(() => formatDraftBatch({ batch: [{ kind: "region", comment: "x".repeat(MAX_SELECTION_CHARS) }] }), RangeError);
  assert.throws(() => formatDraftBatch({ batch: [null] }), TypeError, "malformed batch items throw and are mapped to a refusal by background");

  const en = loadLocale("en");
  const keys = Object.keys(en).sort();
  assert.ok(keys.length > 0);
  assert.equal(en.errorSendFailed.placeholders.reason.content, "$1");
  assert.ok(en.errorSendFailed.message.includes("$REASON$"));
  for (const locale of locales.slice(1)) {
    const words = loadLocale(locale);
    assert.deepEqual(Object.keys(words).sort(), keys, `${locale} keys match en`);
    for (const key of keys) {
      assert.equal(typeof words[key]?.message, "string", `${locale}.${key} message`);
      assert.ok(words[key].message.trim().length > 0, `${locale}.${key} non-empty`);
      const enPlaceholders = Object.keys(en[key].placeholders ?? {}).sort();
      const localePlaceholders = Object.keys(words[key].placeholders ?? {}).sort();
      assert.deepEqual(localePlaceholders, enPlaceholders, `${locale}.${key} placeholder parity`);
      for (const placeholder of enPlaceholders) {
        assert.equal(words[key].placeholders[placeholder].content, en[key].placeholders[placeholder].content, `${locale}.${key}.${placeholder}`);
      }
    }
  }
  for (const locale of locales) {
    const words = loadLocale(locale);
    for (const key of ["errorSendFailed", "errorSendUncertain", "errorTargetUnavailable", "errorNotSignedIn", "errorSessionExpired", "errorUpdateExtension", "errorUpdateServer", "popupQrDenied"]) {
      assert.ok(words[key]?.message.trim(), `${locale} ships ${key}`);
    }
  }
  for (const [key, entry] of Object.entries(en)) {
    assert.doesNotMatch(entry.message, /persona-context|persona-supervision|X-Persona-|client_msg_id|bext-/, `English message ${key} leaks an internal marker`);
  }
});

test("U3/U5: background never echoes remote error text or URLs, and malformed page payloads fail closed", async (t) => {
  const storage = {
    [STORAGE_KEYS.hubUrl]: "https://hub.example.com",
    [STORAGE_KEYS.token]: "fixture-token",
    [STORAGE_KEYS.deviceId]: "browser-device",
  };
  let receive;
  globalThis.chrome = {
    i18n: { getMessage: (key, substitutions) => (substitutions === undefined ? key
      : `${key}:${Array.isArray(substitutions) ? substitutions.join(",") : String(substitutions)}`) },
    storage: {
      local: {
        get: async () => ({ ...storage }),
        remove: async (keys) => { for (const key of keys) delete storage[key]; },
      },
      onChanged: { addListener() {} },
    },
    runtime: {
      onInstalled: { addListener() {} },
      onStartup: { addListener() {} },
      onMessage: { addListener(handler) { receive = handler; } },
      lastError: undefined,
    },
    contextMenus: { onClicked: { addListener() {} } },
  };
  const originalFetch = globalThis.fetch;
  t.after(() => { delete globalThis.chrome; globalThis.fetch = originalFetch; });
  let assistantCalls = 0;
  const fetchFn = async (url) => {
    if (url.endsWith("/api/v1/assistant")) {
      assistantCalls += 1;
      return assistantCalls === 1
        ? Response.json({ error: "remote detail https://internal.example/?token=secret" }, { status: 500 })
        : Response.json({ machine_id: "box", main: "chat" });
    }
    if (url.endsWith("/api/v1/sessions")) return Response.json({ sessions: [null] });
    if (url.endsWith("/messages")) return Response.json({ error: "remote detail https://internal.example/?token=secret" }, { status: 400 });
    if (url.endsWith("/annotation-messages")) return Response.json({ error: "remote detail https://internal.example/?token=secret" }, { status: 403 });
    if (url.endsWith("/conversations")) return Response.json({ error: "remote detail" }, { status: 401 });
    return Response.json({ error: "remote detail" }, { status: 500 });
  };
  globalThis.fetch = fetchFn;
  await import(`../background.js?ux-invariants=${++backgroundSeq}`);
  const send = (message) => new Promise((resolve) => receive(message, {}, resolve));

  // A prepare-phase server error is localized and never reproduces the server text or URL.
  const failedPrepare = await send({ type: "persona.prepareComment", text: "a note" });
  assert.equal(failedPrepare.ok, false);
  assert.equal(failedPrepare.preserveOpId, false);
  assert.match(failedPrepare.error, /^errorSendUncertain$/);
  assert.doesNotMatch(JSON.stringify(failedPrepare), /remote detail|internal\.example|token=secret/i);

  // An explicit destination refusal maps to the target-unavailable message with no server echo.
  const prepared = await send({ type: "persona.prepareComment", text: "a note", target: { hubUrl: "https://hub.example.com", machineId: "box", sessionId: "chat" } });
  assert.equal(prepared.ok, true);
  const refused = await send({ type: "persona.submitComment", attempt: prepared.attempt });
  assert.deepEqual(refused, { ok: false, preserveOpId: false, error: "errorTargetUnavailable" });
  assert.doesNotMatch(JSON.stringify(refused), /remote detail|internal\.example|token=secret/i);

  // Malformed page context fails closed through the background handler without throwing to the page.
  const malformedBatch = await send({ type: "persona.prepareComment", batch: [null], title: "T", url: "https://example.com" });
  assert.equal(malformedBatch.ok, false);
  assert.equal(malformedBatch.error, "errorNoSelection");
  const unknownKind = await send({ type: "persona.prepareComment", batch: [{ kind: "unknown", selection: "x" }] });
  assert.equal(unknownKind.ok, false);
  assert.equal(unknownKind.error, "errorNoSelection");
  const missingSelection = await send({ type: "persona.prepareComment", selection: "   " });
  assert.equal(missingSelection.ok, false);
  assert.equal(missingSelection.error, "errorNoSelection");

  // A malformed destination list degrades to a localized failure instead of crashing the worker.
  const badList = await send({ type: "persona.listDestinations" });
  assert.equal(badList.ok, false);
  assert.match(badList.error, /^errorSendFailed/);
  assert.doesNotMatch(JSON.stringify(badList), /remote detail|internal\.example|token=secret/i);
});

// ---------------------------------------------------------------------------
// U4: Draft queue and send reconciliation
// ---------------------------------------------------------------------------

test("U4: draft queue preserves 1:1 order, bounded capacity, edits and reversible remove/clear", () => {
  const drafts = globalThis.PersonaDrafts.queue();
  const accepted = [];
  for (let i = 0; i < 25; i++) accepted.push(drafts.add({ kind: "selection", comment: `note ${i}` }));
  assert.deepEqual(accepted, [...Array(MAX_DRAFTS).fill(true), ...Array(5).fill(false)], "queue accepts exactly its bounded capacity in order");
  const items = drafts.items();
  assert.equal(items.length, MAX_DRAFTS);
  assert.deepEqual(items.map((item) => item.id), Array.from({ length: MAX_DRAFTS }, (_, i) => i + 1), "identities are monotonic and never renumber");
  items.pop();
  assert.equal(drafts.items().length, MAX_DRAFTS, "callers cannot mutate the queue through the returned slice");

  const [first, second] = drafts.items();
  drafts.edit(second.id, "updated second");
  assert.equal(drafts.items()[1].data.comment, "updated second");
  drafts.remove(first.id);
  assert.equal(drafts.items().length, MAX_DRAFTS - 1);
  assert.equal(drafts.items()[0].id, second.id, "removal preserves the remaining 1:1 order");
  assert.equal(drafts.items().some((item) => item.id === first.id), false);
  assert.equal(drafts.canUndo(), true);
  drafts.undo();
  assert.deepEqual(drafts.items().map((item) => [item.id, item.data.comment]).slice(0, 2), [[first.id, "note 0"], [second.id, "updated second"]]);
  assert.equal(drafts.canUndo(), false, "undo consumes the snapshot and never replays");
  drafts.clear();
  assert.deepEqual(drafts.items(), []);
  assert.equal(drafts.canUndo(), true);
  drafts.undo();
  assert.equal(drafts.items().length, MAX_DRAFTS, "clear is reversible with the full ordered batch");
  drafts.remove(second.id);
  drafts.reset();
  assert.deepEqual(drafts.items(), []);
  assert.equal(drafts.canUndo(), false, "reset forgets drafts and undo state");
  assert.equal(drafts.add({ kind: "selection", comment: "after reset" }), true);
  assert.equal(drafts.items()[0].id, MAX_DRAFTS + 1, "ids keep increasing after reset");
});

test("U4: draft sender reuses the same attempt on retry, never duplicates an in-flight send and clears on success", async (t) => {
  const calls = [];
  let handler;
  globalThis.chrome = {
    i18n: { getMessage: (key) => key },
    runtime: { sendMessage: async (message) => handler(message) },
  };
  t.after(() => { delete globalThis.chrome; });

  // 1. Success clears the attempt; the next send prepares a new operation id.
  let attemptSeq = 0;
  handler = (message) => {
    calls.push(message);
    if (message.type === "persona.prepareComment") return { ok: true, attempt: { id: `attempt-${++attemptSeq}`, target: message.target } };
    return { ok: true };
  };
  const sender = globalThis.PersonaDrafts.sender();
  assert.deepEqual(await sender.send(() => ({ text: "one" }), { machineId: "box", sessionId: "chat" }), { ok: true });
  assert.deepEqual(calls.map((message) => [message.type, message.retry, message.attempt?.id]), [
    ["persona.prepareComment", undefined, undefined],
    ["persona.submitComment", false, "attempt-1"],
  ]);
  calls.length = 0;
  await sender.send(() => ({ text: "two" }), { machineId: "box", sessionId: "chat" });
  assert.deepEqual(calls.map((message) => [message.type, message.retry, message.attempt?.id]), [
    ["persona.prepareComment", undefined, undefined],
    ["persona.submitComment", false, "attempt-2"],
  ]);

  // 2. An uncertain failure keeps the exact attempt; retry reuses it without preparing again, then success clears it.
  calls.length = 0;
  let submitReplies = [{ ok: false, preserveOpId: true, error: "errorSendUncertain" }, { ok: true }];
  handler = (message) => {
    calls.push(message);
    if (message.type === "persona.prepareComment") return { ok: true, attempt: { id: `attempt-${++attemptSeq}` } };
    return submitReplies.shift();
  };
  const retrying = globalThis.PersonaDrafts.sender();
  const firstFailure = await retrying.send(() => ({ text: "same payload" }), { machineId: "box", sessionId: "chat" });
  assert.deepEqual(firstFailure, { ok: false, preserveOpId: true, error: "errorSendUncertain" });
  assert.equal(retrying.locked(), true, "an uncertain send stays locked until the same operation settles");
  const retried = await retrying.send(() => ({ text: "changed payload ignored" }), { machineId: "other", sessionId: "other" });
  assert.deepEqual(retried, { ok: true });
  assert.equal(retrying.locked(), false, "a confirmed retry clears the attempt");
  assert.deepEqual(calls.map((message) => [message.type, message.retry, message.attempt?.id]), [
    ["persona.prepareComment", undefined, undefined],
    ["persona.submitComment", false, "attempt-3"],
    ["persona.submitComment", true, "attempt-3"],
  ], "a retry never prepares a second operation or sends to a changed destination");
  calls.length = 0;
  submitReplies = [{ ok: true }];
  await retrying.send(() => ({ text: "fresh" }), { machineId: "box", sessionId: "chat" });
  assert.deepEqual(calls.map((message) => [message.type, message.retry, message.attempt?.id]), [
    ["persona.prepareComment", undefined, undefined],
    ["persona.submitComment", false, "attempt-4"],
  ]);

  // 3. Concurrent send calls are rejected; only one prepare/submit pair reaches the worker.
  calls.length = 0;
  let releasePrepare;
  handler = (message) => {
    calls.push(message);
    if (message.type === "persona.prepareComment") {
      return new Promise((resolve) => { releasePrepare = () => resolve({ ok: true, attempt: { id: "attempt-concurrent" } }); });
    }
    return { ok: true };
  };
  const concurrent = globalThis.PersonaDrafts.sender();
  const inFlight = concurrent.send(() => ({ text: "once" }), { machineId: "box", sessionId: "chat" });
  assert.equal(concurrent.locked(), true);
  assert.equal(await concurrent.send(() => ({ text: "twice" }), { machineId: "box", sessionId: "chat" }), null, "a second in-flight send is refused");
  assert.equal(calls.length, 1);
  releasePrepare();
  assert.deepEqual(await inFlight, { ok: true });
  assert.equal(calls.length, 2);
  assert.deepEqual(calls.map((message) => message.type), ["persona.prepareComment", "persona.submitComment"]);

  // 4. Prepare refusal clears lock; a failed transport keeps the attempt for an identical retry.
  calls.length = 0;
  handler = (message) => {
    calls.push(message);
    if (message.type === "persona.prepareComment") return { ok: false, error: "errorNotSignedIn" };
    return { ok: true };
  };
  const refused = globalThis.PersonaDrafts.sender();
  assert.deepEqual(await refused.send(() => ({ text: "x" }), null), { ok: false, error: "errorNotSignedIn" });
  assert.equal(refused.locked(), false);
  assert.deepEqual(calls.map((message) => message.type), ["persona.prepareComment"]);

  calls.length = 0;
  let submitCount = 0;
  handler = (message) => {
    calls.push(message);
    if (message.type === "persona.prepareComment") return { ok: true, attempt: { id: "attempt-transport" } };
    submitCount += 1;
    return submitCount === 1 ? undefined : { ok: true };
  };
  const transport = globalThis.PersonaDrafts.sender();
  const lost = await transport.send(() => ({ text: "y" }), { machineId: "box", sessionId: "chat" });
  assert.equal(lost.ok, false);
  assert.equal(lost.error, "errorSendUncertain");
  assert.equal(transport.locked(), true, "a lost submit response keeps the operation id for retry");
  assert.deepEqual(await transport.send(() => ({ text: "y" }), { machineId: "box", sessionId: "chat" }), { ok: true });
  assert.deepEqual(calls.map((message) => [message.type, message.retry, message.attempt?.id]), [
    ["persona.prepareComment", undefined, undefined],
    ["persona.submitComment", false, "attempt-transport"],
    ["persona.submitComment", true, "attempt-transport"],
  ]);
});

test("U4: page destination messages reject stale page keys, wrong senders and reset invalidates the old page", async () => {
  const launch = destinationTarget("Launch notes");
  const research = destinationTarget("Research notes");
  const sender = { id: "fixture-extension" };
  let receive;
  const listeners = new Map();
  const page = {
    document: {},
    addEventListener(type, handler) { listeners.set(type, handler); },
    PersonaDestinationPicker: { create: pickerFixture },
    chrome: {
      i18n: { getMessage: (key) => key, getUILanguage: () => "en" },
      runtime: {
        id: sender.id,
        sendMessage: async () => ({ ok: true, targets: [launch, research] }),
        onMessage: { addListener(handler) { receive = handler; } },
      },
    },
  };
  vm.runInNewContext(read("lib/draft-queue.js"), page);
  const bar = page.PersonaDrafts.destinationControl();
  const editor = page.PersonaDrafts.destinationControl();
  editor.trigger.fire("click");
  await setImmediate();
  editor.byRole("option").find((node) => node.getAttribute("aria-label").startsWith(launch.label)).fire("click");
  await setImmediate();
  assert.equal(page.PersonaDrafts.destination(), launch);
  assert.equal(bar.trigger.title, launch.label, "both mounted pickers reflect the chosen destination");

  let pageKey;
  receive({ type: "persona.getDestination" }, sender, (result) => { pageKey = result.pageKey; });
  assert.ok(typeof pageKey === "string" && pageKey.length > 0);
  for (const [selection, label] of [[research, research.label], [null, "draftMain"]]) {
    let reply;
    receive({ type: "persona.setDestination", pageKey, target: selection }, sender, (result) => { reply = result; });
    assert.equal(reply.ok, true);
    assert.equal(page.PersonaDrafts.destination(), selection);
    assert.equal(bar.trigger.title, label);
    assert.equal(editor.trigger.title, label);
  }

  // A wrong page key or wrong sender cannot change the destination.
  let rejected;
  receive({ type: "persona.setDestination", pageKey: "stale-key", target: launch }, sender, (result) => { rejected = result; });
  assert.equal(rejected.ok, false);
  assert.equal(rejected.error, "errorTargetUnavailable");
  assert.equal(page.PersonaDrafts.destination(), null, "a stale page key leaves the destination unchanged");
  let wrongSenderCalled = false;
  assert.equal(receive({ type: "persona.getDestination" }, { id: "other-extension" }, () => { wrongSenderCalled = true; }), false);
  assert.equal(wrongSenderCalled, false, "messages from another extension id are ignored");

  // A page navigation reset replaces the page key; old keys cannot retarget the new page.
  const reset = listeners.get("pagehide");
  assert.equal(typeof reset, "function");
  reset();
  let freshKey;
  receive({ type: "persona.getDestination" }, sender, (result) => { freshKey = result.pageKey; });
  assert.notEqual(freshKey, pageKey);
  assert.equal(page.PersonaDrafts.destination(), null, "reset clears the page destination");
  receive({ type: "persona.setDestination", pageKey, target: launch }, sender, (result) => { rejected = result; });
  assert.equal(rejected.ok, false);
  assert.equal(rejected.error, "errorTargetUnavailable");
  assert.equal(page.PersonaDrafts.destination(), null, "the previous page's key cannot set a destination on the new page");
  let accepted;
  receive({ type: "persona.setDestination", pageKey: freshKey, target: launch }, sender, (result) => { accepted = result; });
  assert.equal(accepted.ok, true);
  assert.equal(page.PersonaDrafts.destination(), launch);
});

// ---------------------------------------------------------------------------
// U5: Safe degradation for malformed context, crop math and UI helpers
// ---------------------------------------------------------------------------

test("U5: malformed annotation geometry and UI helpers degrade safely without throwing", () => {
  const logic = globalThis.PersonaAnnotationLogic;
  assert.deepEqual(logic.normalizeRect({ x: 300, y: 400 }, { x: 100, y: 200 }, 1000, 800), { x: 100, y: 200, width: 200, height: 200 });
  assert.deepEqual(logic.normalizeRect({ x: -50, y: -80 }, { x: 1200, y: 900 }, 1000, 800), { x: 0, y: 0, width: 1000, height: 800 });
  assert.deepEqual(logic.normalizeRect({ x: Infinity, y: NaN }, { x: "20", y: undefined }, 1000, 800), { x: 20, y: 0, width: 980, height: 0 });
  assert.deepEqual(logic.normalizeRect(null, null, 1000, 800), { x: 0, y: 0, width: 0, height: 0 });
  assert.equal(logic.isUsefulRect(null), false);
  assert.equal(logic.isUsefulRect({ width: 5, height: 5 }), false);
  assert.equal(logic.isUsefulRect({ width: 6, height: 6 }), true);
  assert.equal(logic.cleanText("  a\n\tb  "), "a b");
  assert.equal(logic.cleanText("x".repeat(300), 160).length, 161);
  assert.equal(logic.unionRect([]), null);
  assert.equal(logic.unionRect([null, { x: 0, y: 0, width: 0, height: 10 }, { x: "1", y: 2, width: 3, height: 4 }]), null);
  assert.deepEqual(logic.unionRect([
    { x: 10.4, y: 20.6, width: 30.2, height: 40.1 },
    { x: -5, y: 100, width: 20, height: 10 },
    { x: NaN, y: 0, width: 10, height: 10 },
  ]), { x: -5, y: 21, width: 46, height: 89 });

  const node = (tag, id = "", className = "") => ({
    nodeType: 1,
    tagName: tag,
    id,
    className,
    classList: className ? className.split(" ") : [],
    isConnected: true,
    style: { setProperty() {}, removeProperty() {} },
    getAttribute: () => null,
    innerText: "",
    parentElement: null,
    children: [],
    setAttribute() {},
    addEventListener() {},
    contains: () => false,
    remove() {},
    append() {},
    focus() {},
    querySelector: () => node("div"),
    querySelectorAll: () => [],
    getBoundingClientRect: () => ({ x: 1, y: 2, width: 30, height: 40 }),
  });
  assert.equal(logic.cssSelectorFor(null), "");
  assert.equal(logic.cssSelectorFor("not an element"), "");
  assert.equal(logic.elementPath(null), "");
  assert.equal(logic.elementBadge(null), "");
  assert.equal(logic.describeElement(null), null);
  assert.equal(logic.describeElement("not an element"), null);
  const broken = node("ARTICLE");
  broken.getBoundingClientRect = () => { throw new Error("detached"); };
  assert.equal(logic.describeElement(broken).rect, null, "a broken bounding rect degrades to null metadata");
  const huge = node("DIV", "id", "one two three four five six seven eight nine");
  huge.innerText = "word ".repeat(500);
  const described = logic.describeElement(huge);
  assert.ok(described.text.length <= 161);
  assert.equal(described.classes.split(".").length, 6);
  assert.equal(described.selector.startsWith("div#id"), true);

  assert.equal(logic.moveInTree(null, "parent"), null);
  assert.equal(logic.togglePicked(null, null).length, 0);
  assert.equal(logic.contextBody("</persona-context>"), "&lt;/persona-context>");

  // Annotation messages escape page text/metadata and tolerate missing or malformed targets.
  const regional = logic.formatAnnotationMessage({
    title: "Title",
    url: "https://user:pass@example.com/path?token=secret#frag",
    comment: "note </persona-context>",
    kind: "region",
    target: { rect: { x: 1, y: 2, width: 3, height: 4 } },
  });
  assert.match(regional, /^<persona-context kind="annotation" title="Title" url="https:\/\/example\.com\/path">/);
  assert.match(regional, /note &lt;\/persona-context>$/);
  assert.doesNotMatch(regional, /token=secret|user:pass/);
  const element = logic.formatAnnotationMessage({
    title: "T\nline",
    url: "javascript:alert(1)",
    targets: [
      { text: "Hello </persona-context>", path: "main > p", tag: "p", ariaLabel: 'x"</persona-context>' },
      { text: "Second", tag: "span" },
    ],
    kind: "element",
  });
  assert.match(element, /^<persona-context kind="context" title="T line" url="">/);
  assert.match(element, /Selected elements: 2/);
  assert.match(element, /Element 1\/2:/);
  assert.match(element, /&lt;\/persona-context>/);
  assert.equal((element.match(/<\/persona-context>/g) ?? []).length, 1);
  assert.doesNotThrow(() => logic.formatAnnotationMessage({ target: null, targets: null, comment: null, title: null, url: null }));
  assert.doesNotThrow(() => logic.formatAnnotationMessage({ kind: "region", target: { rect: { x: "1", y: "2", width: "3", height: "4" } } }));

  assert.deepEqual(logic.annotationGate(), { allowed: false, reason: "disabled" });
  assert.deepEqual(logic.annotationGate({ annotateEnabled: true, urlAllowed: false }), { allowed: false, reason: "url-blocked" });
  assert.deepEqual(logic.annotationGate({ annotateEnabled: true, urlAllowed: true }), { allowed: true, reason: null });

  // UI helpers clamp malformed geometry/rows and never throw.
  const helpers = { computeFloatingPosition, resolveAttemptId, selectionPreview };
  assert.deepEqual(helpers.computeFloatingPosition({
    rect: null,
    panelWidth: 344,
    panelHeight: 260,
    viewportWidth: 1000,
    viewportHeight: 800,
  }), { left: 12, top: 20 });
  const tiny = helpers.computeFloatingPosition({
    rect: { left: NaN, top: Infinity, bottom: -10, width: undefined },
    panelWidth: 500,
    panelHeight: 500,
    viewportWidth: 200,
    viewportHeight: 200,
  });
  assert.equal(Number.isFinite(tiny.left) && Number.isFinite(tiny.top), true);
  assert.ok(tiny.left >= 12 && tiny.top >= 12);
  assert.equal(helpers.selectionPreview(null), "");
  assert.equal(helpers.selectionPreview("a".repeat(300)).length, 241);
  let ids = 0;
  assert.equal(helpers.resolveAttemptId({ currentId: "keep", preserveOpId: true, makeId: () => `new-${++ids}` }), "keep");
  assert.equal(helpers.resolveAttemptId({ currentId: "replace", preserveOpId: false, makeId: () => `new-${++ids}` }), "new-1");
  assert.equal(helpers.resolveAttemptId({ currentId: "", preserveOpId: true, makeId: () => `new-${++ids}` }), "new-2");

  assert.equal(renderQrSvg([]), "");
  assert.equal(renderQrSvg(null), "");
  assert.equal(renderQrSvg("rows"), "");
  assert.equal(renderQrSvg(["", 42, "010"]).includes("M3 4h1v1h-1z"), true, "malformed rows are skipped without throwing");
  const svg = renderQrSvg(["10", "01"], { size: 160, label: 'Scan "QR"' });
  assert.match(svg, /aria-label="Scan &quot;QR&quot;"/);
  assert.match(svg, /viewBox="0 0 6 6"/);
  assert.equal(renderQrSvg(["10"], { size: "not-a-number" }).includes('width="184"'), true);
});

function makeCropNode(tag) {
  const children = [];
  const selectors = new Map();
  const node = {
    tagName: tag.toUpperCase(),
    isConnected: true,
    style: { setProperty() {}, removeProperty() {} },
    classList: { add() {}, remove() {}, toggle() {} },
    setAttribute() {},
    addEventListener() {},
    contains() { return false; },
    remove() { this.isConnected = false; },
    append(...items) { children.push(...items); },
    appendChild(item) { children.push(item); return item; },
    insertBefore(item) { children.push(item); return item; },
    focus() {},
    querySelector(selector) {
      if (selector === "img") return children.find((child) => child.tagName === "IMG") || null;
      if (!selectors.has(selector)) selectors.set(selector, makeCropNode("div"));
      return selectors.get(selector);
    },
    querySelectorAll() { return []; },
    attachShadow() { return makeCropNode("shadow"); },
  };
  return node;
}

async function runCropScenario({ rect, viewport = { width: 1000, height: 800, dpr: 2 } }) {
  const draws = [];
  const listeners = new Map();
  const targetEl = {
    nodeType: 1,
    tagName: "ARTICLE",
    id: "post",
    isConnected: true,
    classList: [],
    getAttribute: () => null,
    innerText: "Article body",
    getBoundingClientRect: () => ({ x: rect.x, y: rect.y, width: rect.width, height: rect.height }),
  };
  const document = {
    hidden: false,
    title: "Test Page",
    documentElement: makeCropNode("html"),
    elementFromPoint: () => targetEl,
    addEventListener(type, fn) { listeners.set(type, fn); },
    removeEventListener(type) { listeners.delete(type); },
    createElement(tag) {
      if (tag === "canvas") {
        const canvas = {
          width: 0,
          height: 0,
          getContext() {
            return {
              drawImage(img, sx, sy, sw, sh, dx, dy, dw, dh) {
                draws.push({ imgW: img.width, imgH: img.height, sx, sy, sw, sh, dx, dy, dw, dh, canvasW: canvas.width, canvasH: canvas.height });
              },
            };
          },
          toDataURL() { return "data:image/jpeg;base64,AAAA"; },
        };
        return canvas;
      }
      return makeCropNode(tag);
    },
  };
  class FakeImage {
    set src(value) {
      this._src = value;
      this.width = viewport.width * viewport.dpr;
      this.height = viewport.height * viewport.dpr;
      queueMicrotask(() => this.onload?.());
    }
  }
  const world = vm.createContext({
    document,
    Image: FakeImage,
    URL,
    DOMRect: class { constructor(x, y, width, height) { Object.assign(this, { x, y, width, height }); } },
    location: { href: "https://example.com/article" },
    innerWidth: viewport.width,
    innerHeight: viewport.height,
    scrollX: 0,
    scrollY: 0,
    devicePixelRatio: viewport.dpr,
    queueMicrotask,
    setTimeout: (fn, ms = 0) => { if (ms < 500) queueMicrotask(fn); return 1; },
    clearTimeout() {},
    chrome: {
      i18n: { getMessage: (key) => key },
      runtime: {
        id: "test-ext",
        sendMessage(_message, callback) {
          queueMicrotask(() => callback({ ok: true, dataUrl: "data:image/png;base64,FULL" }));
        },
      },
    },
    PersonaExtensionTheme: { apply() {} },
    PersonaDestinationPicker: { css: "" },
    PersonaDrafts: {
      hideForCapture: () => () => {},
      destinationControl: () => ({ section: makeCropNode("div"), setDisabled() {}, dispose() {} }),
      sender: () => ({ locked: () => false, send: async () => ({ ok: true }) }),
      destination: () => null,
    },
  });
  world.globalThis = world;
  world.window = world;
  for (const script of ["lib/compatibility.js", "lib/annotation-logic.js", "annotation-mode.js"]) {
    vm.runInContext(read(script), world, { filename: script });
  }
  assert.equal(world.__personaStartAnnotation(), true);
  listeners.get("mouseup")({
    button: 0,
    clientX: 100,
    clientY: 100,
    shiftKey: false,
    composedPath: () => [],
    preventDefault() {},
    stopPropagation() {},
  });
  for (let i = 0; i < 10; i++) await setImmediate();
  world.__personaStopAnnotation();
  return draws;
}

test("U5: annotation crop clamps malformed/off-screen rects to bounded canvas draws", async () => {
  const clipped = await runCropScenario({ rect: { x: -100, y: -400, width: 300, height: 600 } });
  assert.equal(clipped.length, 1);
  assert.deepEqual(
    { sx: clipped[0].sx, sy: clipped[0].sy, sw: clipped[0].sw, sh: clipped[0].sh, canvasW: clipped[0].canvasW, canvasH: clipped[0].canvasH, dw: clipped[0].dw, dh: clipped[0].dh },
    { sx: 0, sy: 0, sw: 400, sh: 400, canvasW: 400, canvasH: 400, dw: 400, dh: 400 },
  );
  const beyond = await runCropScenario({ rect: { x: 900, y: 700, width: 500, height: 500 } });
  assert.equal(beyond.length, 1);
  assert.deepEqual(
    { sx: beyond[0].sx, sy: beyond[0].sy, sw: beyond[0].sw, sh: beyond[0].sh, canvasW: beyond[0].canvasW, canvasH: beyond[0].canvasH },
    { sx: 1800, sy: 1400, sw: 200, sh: 200, canvasW: 200, canvasH: 200 },
  );
  for (const rect of [
    { x: 50, y: -500, width: 200, height: 100 },
    { x: 50, y: 900, width: 200, height: 100 },
    { x: -300, y: 50, width: 100, height: 100 },
    { x: 1100, y: 50, width: 100, height: 100 },
    { x: 100, y: 100, width: 0, height: 0 },
    { x: 100, y: 100, width: -50, height: 50 },
  ]) {
    assert.deepEqual(await runCropScenario({ rect }), [], `no draw for ${JSON.stringify(rect)}`);
  }
});

// ---------------------------------------------------------------------------
// U6: Extension surface, manifest, runtime files and ESM graph governance
// ---------------------------------------------------------------------------

test("U6: manifest, runtime catalog, popup controls, hotkeys and ESM graph remain closed and consistent", async () => {
  const { tools, shortcuts, contextMenu, popup } = globalThis.PersonaActions;
  for (const name of ["selection", "picker", "shortcuts", "menus"]) {
    assert.equal(tools[name](undefined), false, `${name} is default-off with no state`);
    assert.equal(tools[name]({}), false, `${name} is default-off with empty state`);
    assert.equal(tools[name]({ showSelectionButton: 1, annotateEnabled: "yes", inPageHotkeys: {}, contextMenusEnabled: "true" }), false, `${name} accepts only literal true`);
  }
  assert.equal(tools.selection({ showSelectionButton: true }), true);
  assert.equal(tools.picker({ annotateEnabled: true }), true);
  assert.equal(tools.shortcuts({ inPageHotkeys: true }), true);
  assert.equal(tools.menus({ contextMenusEnabled: true }), true);
  assert.equal(shortcuts.annotate.enabled({ inPageHotkeys: true }), false, "the annotate shortcut also requires the picker pref");
  assert.equal(shortcuts.annotate.enabled({ inPageHotkeys: true, annotateEnabled: true }), true);
  assert.equal(shortcuts.toggle.enabled({ inPageHotkeys: true }), true);
  assert.equal(new Set(Object.values(shortcuts).map((entry) => entry.command)).size, Object.values(shortcuts).length, "command ids are unique");

  const manifest = JSON.parse(read("manifest.json"));
  const runtime = JSON.parse(read("runtime-files.json"));
  const html = read("popup.html");
  const classic = [
    "lib/url-rules.js", "lib/compatibility.js", "lib/annotation-logic.js",
    "lib/actions.js", "lib/hotkeys.js", "lib/extension-theme.js",
    "lib/destination-picker.js", "lib/draft-queue.js", "annotation-mode.js", "content.js",
  ];
  assert.equal(manifest.manifest_version, 3);
  assert.equal(manifest.default_locale, "en");
  assert.equal(manifest.action.default_popup, "popup.html");
  assert.deepEqual(manifest.background, { service_worker: "background.js", type: "module" });
  assert.deepEqual(Object.keys(manifest.commands).sort(), Object.values(shortcuts).map((entry) => entry.command).sort(), "manifest commands match the catalog");
  for (const entry of Object.values(manifest.commands)) {
    assert.deepEqual(Object.keys(entry), ["description"], "manifest commands remain unbound");
  }
  assert.deepEqual([...manifest.permissions].sort(), ["activeTab", "contextMenus", "storage"]);
  assert.equal("scripting" in manifest, false);
  assert.equal("optional_permissions" in manifest, false);
  assert.deepEqual(manifest.host_permissions, ["http://*/*", "https://*/*"]);
  assert.deepEqual(manifest.content_scripts, [{
    matches: ["http://*/*", "https://*/*"],
    js: classic,
    run_at: "document_idle",
  }], "page injection remains the ordered classic catalog");
  for (const icon of Object.values(manifest.icons)) assert.ok(read(icon).length > 0, icon);
  for (const locale of locales) {
    const messages = loadLocale(locale);
    for (const field of [manifest.name, manifest.description, manifest.action.default_title]) {
      const match = /^__MSG_(.+)__$/.exec(field);
      assert.ok(match && messages[match[1]], `${locale} defines ${field}`);
    }
  }
  const shipped = [
    ...classic, "manifest.json", "background.js", "popup.html", "popup.css", "popup.js",
    "lib/context-xml.js", "lib/hub-client.js", "lib/popover-logic.js", "lib/qr-render.js", "lib/storage.js",
    ...Object.values(manifest.icons), ...locales.map((locale) => `_locales/${locale}/messages.json`),
  ].sort();
  assert.deepEqual([...runtime].sort(), shipped, "runtime-files.json is the exact shipped catalog");
  for (const file of runtime) assert.ok(read(file).length > 0, `runtime file ${file} is non-empty`);
  const libFiles = readdirSync(join(ROOT, "lib")).filter((name) => name.endsWith(".js")).map((name) => `lib/${name}`).sort();
  assert.deepEqual(libFiles, runtime.filter((file) => file.startsWith("lib/")).sort(), "every lib script is accounted for in the catalog");

  // Popup markup: only the declared controls, the single module script and declared key chips.
  assert.deepEqual([...html.matchAll(/<script\b([^>]*)>/g)].map((match) => match[1].trim()), ['type="module" src="popup.js"'], "one module script only");
  assert.equal(/\son[a-z]+\s*=/i.test(html), false, "no inline event handlers");
  for (const control of Object.values(popup)) assert.ok(html.includes(`id="${control.elementId}"`), `popup declares ${control.elementId}`);
  for (const key of Object.values(shortcuts)) assert.ok(html.includes(`id="${key.label}"`), `popup declares shortcut chip ${key.label}`);
  const en = loadLocale("en");
  for (const [, key] of html.matchAll(/data-i18n="([^"]+)"/g)) assert.ok(en[key], `popup label ${key} is localized`);
  assert.deepEqual(html.match(/<kbd[^>]*id="([^"]+)"/g)?.map((tag) => /id="([^"]+)"/.exec(tag)[1]).sort(), Object.values(shortcuts).map((entry) => entry.label).sort());

  // Classic content scripts expose no ESM syntax; ESM entry points only side-effect import export-free logic files.
  for (const file of classic) {
    const source = read(file);
    assert.equal(/^\s*(?:export|import)\s/m.test(source), false, `${file} must stay a classic side-effect script`);
  }
  const sideEffectImports = {
    "background.js": ["url-rules.js", "actions.js"],
    "popup.js": ["url-rules.js", "actions.js", "hotkeys.js", "destination-picker.js"],
  };
  for (const [entry, logicFiles] of Object.entries(sideEffectImports)) {
    const source = read(entry);
    for (const relativePath of [...source.matchAll(/(?:from|import)\s*["'](\.\/[^"']+)["']/g)].map((match) => match[1])) {
      assert.ok(read(relativePath).length > 0, `${entry} import ${relativePath} exists`);
    }
    for (const logicFile of logicFiles) {
      const escaped = logicFile.replace(".", "\\.");
      assert.ok(new RegExp(`import\\s*["'][^"']*${escaped}["']`).test(source), `${entry} side-effect imports ${logicFile}`);
      assert.equal(new RegExp(`import\\s*\\{[^}]*\\}\\s*from\\s*["'][^"']*${escaped}["']`).test(source), false, `${entry} must not use named imports from export-free ${logicFile}`);
    }
  }

  // Hotkey parsing and resolution respect unbound manifest commands, editable targets and explicit opt-in.
  await import("../lib/hotkeys.js");
  const hotkeys = globalThis.PersonaHotkeys;
  assert.deepEqual(hotkeys.parseShortcut("Ctrl+Shift+P"), { key: "p", ctrl: true, meta: false, alt: false, shift: true });
  assert.deepEqual(hotkeys.parseShortcut("\u2318\u21e7E"), { key: "e", ctrl: false, meta: true, alt: false, shift: true });
  assert.equal(hotkeys.parseShortcut("not set"), null);
  assert.equal(hotkeys.parseShortcut(""), null);
  assert.equal(hotkeys.parseShortcut("\u672a\u8bbe\u7f6e"), null, "the localized not-set marker is unbound");
  assert.deepEqual(hotkeys.defaultBindings(false), {
    annotate: { key: "e", ctrl: true, meta: false, alt: false, shift: true },
    toggle: { key: "p", ctrl: true, meta: false, alt: false, shift: true },
  });
  assert.deepEqual(hotkeys.defaultBindings(true), {
    annotate: { key: "e", ctrl: false, meta: true, alt: false, shift: true },
    toggle: { key: "p", ctrl: false, meta: true, alt: false, shift: true },
  });
  const keyEvent = (key, fields = {}) => ({
    key,
    ctrlKey: false,
    metaKey: false,
    altKey: false,
    shiftKey: false,
    target: null,
    composedPath: () => [],
    preventDefault() {},
    stopPropagation() {},
    ...fields,
  });
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("P", { ctrlKey: true, shiftKey: true }), { isMac: false }), "toggle");
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("e", { ctrlKey: true, shiftKey: true }), { isMac: false }), "annotate");
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("P", { ctrlKey: true }), { isMac: false }), null, "missing Shift does not trigger");
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("P", { ctrlKey: true, metaKey: true, shiftKey: true }), { isMac: false }), null);
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("P", { ctrlKey: true, shiftKey: true }), { isMac: false, enabled: false }), null);
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("P", { ctrlKey: true, shiftKey: true, target: { nodeType: 1, tagName: "INPUT" } }), { isMac: false }), null);
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("P", { ctrlKey: true, shiftKey: true, target: { nodeType: 1, tagName: "DIV", isContentEditable: true } }), { isMac: false }), null);
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("P", { ctrlKey: true, shiftKey: true, target: { nodeType: 1, tagName: "DIV", composedPath: () => [{ nodeType: 1, tagName: "TEXTAREA" }] } }), { isMac: false }), null);
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("P", { ctrlKey: true, shiftKey: true }), { isMac: true }), null, "macOS uses Command, not Control");
  const rebound = hotkeys.commandBindings([{ name: shortcuts.toggle.command, shortcut: "Ctrl+Alt+K" }], false);
  assert.deepEqual(rebound.toggle, { key: "k", ctrl: true, meta: false, alt: true, shift: false });
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("k", { ctrlKey: true, altKey: true }), { isMac: false, bindings: rebound }), "toggle");
  assert.equal(hotkeys.resolveHotkeyAction(keyEvent("k", { ctrlKey: true, shiftKey: true }), { isMac: false, bindings: rebound }), null);
  assert.deepEqual(Object.keys(contextMenu).sort(), ["comment", "disableSite"]);
  assert.equal(new Set(Object.values(contextMenu).map((entry) => entry.id)).size, Object.keys(contextMenu).length);
});

// ---------------------------------------------------------------------------
// R4/R5: Deterministic bounded serialization, queue, crop and delivery payloads
// ---------------------------------------------------------------------------

test("R4/R5: context serialization, draft queue and retry loops stay within deterministic output/state bounds", async () => {
  const ellipsis = "\u2026";
  const emoji = "\ud83d\ude00";
  for (const size of [1000, MAX_SELECTION_CHARS, 100_000, 500_000]) {
    const clamped = clampSelection("a".repeat(size));
    assert.equal(clamped.length, Math.min(size, MAX_SELECTION_CHARS) + (size > MAX_SELECTION_CHARS ? 1 : 0), `selection bound for size ${size}`);
    if (size > MAX_SELECTION_CHARS) assert.ok(clamped.endsWith(ellipsis));
  }
  assert.equal(clampSelection(emoji.repeat(200), 160), `${emoji.repeat(160)}${ellipsis}`, "clamping never splits a surrogate pair");
  assert.equal(clampSelection(emoji.repeat(20), 10), `${emoji.repeat(10)}${ellipsis}`);
  assert.equal(clampSelection("  \n\t "), "");

  const small = formatSelectionMessage({ title: "T", url: "https://example.com/", selection: "a".repeat(1000), comment: "note" });
  const large = formatSelectionMessage({ title: "T", url: "https://example.com/", selection: "a".repeat(500_000), comment: "note" });
  assert.ok(large.length <= MAX_SELECTION_CHARS + 4096, `selection message output is bounded (got ${large.length})`);
  assert.ok(large.length - small.length <= MAX_SELECTION_CHARS + 1, "output growth is bounded by the selection clamp, not the raw input");
  assert.ok(large.includes(ellipsis));
  const overComment = "c".repeat(MAX_SELECTION_CHARS + 10_000);
  assert.ok(formatSelectionMessage({ selection: "x", comment: overComment }).length > MAX_SELECTION_CHARS + 4096,
    "the serializer itself does not silently drop an oversized comment; background enforces the wire budget");

  // Batch serialization rejects oversize batches instead of emitting unbounded XML.
  const twenty = Array.from({ length: MAX_DRAFTS }, (_, i) => ({ kind: "selection", selection: "a".repeat(500), comment: `n${i}` }));
  const twentyBatch = formatDraftBatch({ title: "T", url: "https://example.com/", batch: twenty });
  assert.ok([...twentyBatch].length <= MAX_SELECTION_CHARS);
  assert.equal((twentyBatch.match(/<annotation /g) ?? []).length, MAX_DRAFTS);
  const oversized = Array.from({ length: MAX_DRAFTS }, (_, i) => ({ kind: "selection", selection: "a".repeat(2000), comment: `n${i}` }));
  assert.throws(() => formatDraftBatch({ title: "T", url: "https://example.com/", batch: oversized }), RangeError);
  assert.throws(() => formatDraftBatch({ batch: [...twenty, { kind: "selection", selection: "a", comment: "extra" }] }), RangeError);

  // Queue capacity and identity state do not grow under a large number of attempts/operations.
  const queue = globalThis.PersonaDrafts.queue();
  const results = Array.from({ length: 10_000 }, (_, i) => queue.add({ kind: "selection", comment: `c${i}` }));
  assert.equal(results.slice(0, MAX_DRAFTS).every(Boolean), true);
  assert.equal(results.slice(MAX_DRAFTS).some(Boolean), false, "every add beyond capacity is refused");
  assert.equal(queue.items().length, MAX_DRAFTS);
  assert.deepEqual(queue.items().map((item) => item.id), Array.from({ length: MAX_DRAFTS }, (_, i) => i + 1));
  for (let i = 0; i < 200; i++) {
    queue.remove(1);
    assert.equal(queue.items().length, MAX_DRAFTS - 1);
    queue.undo();
    assert.equal(queue.items().length, MAX_DRAFTS);
  }
  assert.deepEqual(queue.items().map((item) => item.id), Array.from({ length: MAX_DRAFTS }, (_, i) => i + 1), "repeated remove/undo restores exactly the same ordered batch");

  // A sender retry loop keeps one operation id and one prepare call across bounded retries.
  let prepareCalls = 0;
  let submitCalls = 0;
  const attempts = new Set();
  globalThis.chrome = {
    i18n: { getMessage: (key) => key },
    runtime: {
      sendMessage: async (message) => {
        if (message.type === "persona.prepareComment") {
          prepareCalls += 1;
          return { ok: true, attempt: { id: `op-${prepareCalls}` } };
        }
        submitCalls += 1;
        attempts.add(message.attempt.id);
        if (submitCalls < 25) return { ok: false, preserveOpId: true, error: "errorSendUncertain" };
        return { ok: true };
      },
    },
  };
  try {
    const sender = globalThis.PersonaDrafts.sender();
    let result;
    for (let i = 0; i < 25; i++) result = await sender.send(() => ({ text: "retry" }), { machineId: "box", sessionId: "chat" });
    assert.deepEqual(result, { ok: true });
    assert.equal(prepareCalls, 1, "retries do not create new prepared attempts");
    assert.equal(submitCalls, 25);
    assert.deepEqual([...attempts], ["op-1"]);
    await sender.send(() => ({ text: "next" }), { machineId: "box", sessionId: "chat" });
    assert.equal(prepareCalls, 2, "a settled operation permits exactly one new attempt");
  } finally {
    delete globalThis.chrome;
  }
});

test("R4/R5: annotation crop math and background image/text caps stay bounded across scaled inputs", async () => {
  for (const scale of [
    { viewport: { width: 1000, height: 800, dpr: 1 }, rect: { x: 100, y: 100, width: 100, height: 50 }, expected: { sx: 100, sy: 100, sw: 100, sh: 50 } },
    { viewport: { width: 1000, height: 800, dpr: 2 }, rect: { x: 100, y: 100, width: 100, height: 50 }, expected: { sx: 200, sy: 200, sw: 200, sh: 100 } },
    { viewport: { width: 2000, height: 1600, dpr: 1.5 }, rect: { x: 333, y: 222, width: 444, height: 333 }, expected: { sx: 500, sy: 333, sw: 666, sh: 500 } },
    { viewport: { width: 3840, height: 2160, dpr: 2 }, rect: { x: 3800, y: 2100, width: 500, height: 500 }, expected: { sx: 7600, sy: 4200, sw: 80, sh: 120 } },
  ]) {
    const draws = await runCropScenario({ rect: scale.rect, viewport: scale.viewport });
    assert.equal(draws.length, 1, JSON.stringify(scale));
    const draw = draws[0];
    assert.deepEqual({ sx: draw.sx, sy: draw.sy, sw: draw.sw, sh: draw.sh }, scale.expected, JSON.stringify(scale));
    assert.ok(draw.sw > 0 && draw.sh > 0);
    assert.equal(draw.canvasW, draw.sw);
    assert.equal(draw.canvasH, draw.sh);
    assert.ok(draw.sx >= 0 && draw.sy >= 0);
    assert.ok(draw.sx + draw.sw <= draw.imgW && draw.sy + draw.sh <= draw.imgH, "crop never reads outside the captured image");
    assert.ok(draw.dw === draw.sw && draw.dh === draw.sh && draw.dx === 0 && draw.dy === 0, "canvas copy is 1:1 with the clipped crop");
  }
  const manyRects = Array.from({ length: 5000 }, (_, i) => ({ x: i % 500, y: (i * 7) % 300, width: 10, height: 10 }));
  assert.deepEqual(globalThis.PersonaAnnotationLogic.unionRect(manyRects), { x: 0, y: 0, width: 4999 % 500 + 10, height: 309 });

  // Background delivery caps text, batch count and images before prepareDelivery is called.
  const storage = {
    [STORAGE_KEYS.hubUrl]: "https://hub.example.com",
    [STORAGE_KEYS.token]: "fixture-token",
    [STORAGE_KEYS.deviceId]: "browser-device",
  };
  let receive;
  const captures = [];
  globalThis.chrome = {
    i18n: { getMessage: (key) => key },
    storage: {
      local: {
        get: async () => ({ ...storage }),
        remove: async (keys) => { for (const key of keys) delete storage[key]; },
      },
      onChanged: { addListener() {} },
    },
    runtime: {
      onInstalled: { addListener() {} },
      onStartup: { addListener() {} },
      onMessage: { addListener(handler) { receive = handler; } },
      lastError: undefined,
    },
    contextMenus: { onClicked: { addListener() {} } },
  };
  const fetchFn = async (url, init) => {
    captures.push({ url, body: init.body ? JSON.parse(init.body) : undefined });
    if (url.endsWith("/api/v1/assistant")) return Response.json({ machine_id: "box", main: "chat" });
    if (url.endsWith("/messages")) return Response.json({ ok: true });
    throw new Error(`unexpected ${url}`);
  };
  try {
    const originalFetch = globalThis.fetch;
    globalThis.fetch = fetchFn;
    try {
      await import(`../background.js?ux-invariants=${++backgroundSeq}`);
      const send = (message) => new Promise((resolve) => receive(message, {}, resolve));
      const bigComment = await send({ type: "persona.prepareComment", selection: "a note", comment: "c".repeat(MAX_SELECTION_CHARS + 10_000) });
      assert.equal(bigComment.ok, false);
      assert.equal(bigComment.error, "errorBatchBudget");
      assert.equal(captures.length, 0, "oversized text is refused before any hub request");
      const tooMany = await send({
        type: "persona.prepareComment",
        title: "T",
        url: "https://example.com/",
        batch: Array.from({ length: MAX_DRAFTS + 1 }, () => ({ kind: "selection", selection: "x", comment: "n" })),
      });
      assert.equal(tooMany.ok, false);
      assert.equal(tooMany.error, "errorBatchBudget");
      const oversized = await send({ type: "persona.prepareComment", selection: "a note", batch: [{ kind: "selection", selection: "x".repeat(MAX_SELECTION_CHARS), comment: "n" }] });
      assert.equal(oversized.ok, false);
      assert.equal(oversized.error, "errorBatchBudget");

      const validBase64 = "A".repeat(512 * 1024);
      const images = [
        { mime: "image/png", data: validBase64 },
        { mime: "image/jpeg", data: validBase64 },
        { mime: "image/svg+xml", data: "AAAA" },
        { mime: "image/png", data: "<not-base64>" },
        { mime: "image/png", data: "A".repeat(512 * 1024 + 1) },
        { mime: "image/jpeg", data: validBase64 },
        { mime: "image/png", data: validBase64 },
        { mime: "image/png", data: validBase64 },
        { mime: "image/jpeg", data: "AAAA" },
      ];
      const prepared = await send({
        type: "persona.prepareComment",
        selection: "a note",
        images,
        target: { hubUrl: "https://hub.example.com", machineId: "box", sessionId: "chat" },
      });
      assert.equal(prepared.ok, true);
      const body = prepared.attempt.body;
      assert.equal(body.images.length, 4, "at most four images are retained");
      assert.ok(body.images.every((image) => image.data.length <= 512 * 1024));
      assert.ok(body.images.every((image) => ["image/png", "image/jpeg"].includes(image.mime)));
      assert.ok(body.images.reduce((sum, image) => sum + image.data.length, 0) <= 2 * 1024 * 1024);
      assert.ok([...body.text].length <= MAX_SELECTION_CHARS + 4096);
      assert.equal(captures.length, 0, "explicit target preparation posts nothing and does not read main metadata");
    } finally {
      globalThis.fetch = originalFetch;
    }
  } finally {
    delete globalThis.chrome;
  }
});
