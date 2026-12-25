// Maintained Web UX regression coverage for docs/review/ux-invariants.md (U1-U6, R4) and the declarative layout/focus
// invariants (C4). Complements the existing specifications instead of duplicating them:
// - U4 scroll anchoring and virtual scrolling already live in chat-scroll-stability/chat-virtual-scroll; this file adds
//   optimistic-send reconciliation, frame-level scroll stability and archive Undo consistency.
// - U5 Markdown fixtures and cards are driven from the shared fixture data and real layout, not PNG baselines.
// - U6 browser checks prove default-hidden placements stay absent and desktop/mobile chrome passes the L4 geometry and
//   keyboard focus-reachability helper in helpers/layout-focus-invariants.ts.
import { readFileSync } from "node:fs";
import type { Page, WebSocketRoute } from "@playwright/test";
import {
  AGENT_ID,
  AGENT_SESSION,
  AT,
  MACHINE,
  MAIN_ID,
  MAIN_SESSION,
  expect,
  openSplitPanelAgent,
  test as hubTest,
} from "./fixtures/mock-hub";
import {
  activeFocus,
  collectGeometryViolations,
  expectActiveFocusValid,
  expectEscapeRestoresFocus,
  expectFocusContained,
  expectLayoutInvariants,
  expectModalInitialFocus,
  expectTabCycle,
  expectTabReaches,
} from "./helpers/layout-focus-invariants";
import { WEB_UI_PLACEMENT_REGISTRY } from "../../src/lib/ui-placements-registry";

const DECLARED_PLACEMENT_IDS = (() => {
  const ids = new Set<string>();
  for (const region of Object.values(WEB_UI_PLACEMENT_REGISTRY).flat()) {
    const entries = [
      ...("entries" in region && region.entries ? region.entries : []),
      ...("pendingEntries" in region && region.pendingEntries ? region.pendingEntries : []),
    ];
    for (const entry of entries) ids.add(typeof entry === "string" ? entry : entry.id);
  }
  return ids;
})();

/** Every placement attribute rendered on the page must be declared by the Web placement registry (U6). */
async function expectRenderedPlacementsDeclared(page: Page): Promise<string[]> {
  const rendered = await page.locator("[data-ui-placement]").evaluateAll((els) =>
    els.map((el) => el.getAttribute("data-ui-placement") ?? "").filter((id) => id.startsWith("core/") || id.startsWith("module/")),
  );
  expect(rendered.length, "rendered placement attributes on the page").toBeGreaterThan(0);
  const unique = [...new Set(rendered)].sort();
  expect(unique.filter((id) => !DECLARED_PLACEMENT_IDS.has(id)), "rendered placement IDs declared in WEB_UI_PLACEMENT_REGISTRY").toEqual([]);
  return unique;
}

const readText = (file: URL): string => readFileSync(file, "utf8");
const readJson = <T = Record<string, unknown>>(file: URL): T => JSON.parse(readText(file)) as T;

// Files outside web/ are written out in full. scripts/ci/paths.py finds them here to decide which changes run the web
// checks; a path with a variable at its start would mean every file in the repository.
const HUB_TRANSCRIPT_WORDS = {
  en: new URL("../../../server/internal/i18n/locales/en/hub-transcript_text.json", import.meta.url),
  "zh-Hans": new URL("../../../server/internal/i18n/locales/zh-Hans/hub-transcript_text.json", import.meta.url),
  ja: new URL("../../../server/internal/i18n/locales/ja/hub-transcript_text.json", import.meta.url),
};

const localeValue = (file: string, language: string, key: string): string => {
  const catalog = readJson<Record<string, unknown>>(new URL(`../../src/i18n/locales/${language}/${file}.json`, import.meta.url));
  const value = catalog[key];
  if (typeof value !== "string") throw new Error(`missing ${language}/${file}.${key}`);
  return value;
};

interface RawSocket {
  ws: WebSocketRoute;
  send: (message: Record<string, unknown>) => void;
  close: () => Promise<void>;
  hello: Promise<void>;
}

interface RawApp {
  page: Page;
  sockets: RawSocket[];
  apiCalls: { path: string; method: string; body: unknown }[];
  waitForSocket: (count: number) => Promise<RawSocket>;
  push: (message: Record<string, unknown>) => void;
  closeLatestSocket: () => Promise<void>;
}

interface RawReply {
  status?: number;
  body?: unknown;
  contentType?: string;
}

interface RawAppOptions {
  path?: string;
  theme?: "light" | "dark";
  viewport?: { width: number; height: number };
  features?: string[];
  sessions?: Record<string, unknown>[];
  items?: Record<string, unknown[]>;
  interactions?: Record<string, unknown>[];
  todos?: Record<string, unknown>[];
  feed?: Record<string, unknown>[];
  plans?: Record<string, unknown>;
  api?: (request: { path: string; method: string; body: unknown; search: string }) => RawReply | Promise<RawReply> | undefined;
  onSocket?: (message: Record<string, unknown>, socket: RawSocket, app: RawApp) => void;
}

type OpenRawFn = (options?: RawAppOptions) => Promise<RawApp>;

const STATUS_REASON: Record<number, string> = {
  400: "Bad Request",
  403: "Forbidden",
  404: "Not Found",
  409: "Conflict",
  410: "Gone",
  500: "Internal Server Error",
  502: "Bad Gateway",
  503: "Service Unavailable",
};

const test = hubTest.extend<{ openRaw: OpenRawFn }>({
  openRaw: async ({ page }, use) => {
    const pageErrors: string[] = [];
    const expectedConsoleErrors = new Set<string>();
    page.on("pageerror", (error) => pageErrors.push(String(error)));
    page.on("console", (message) => {
      if (message.type() !== "error") return;
      const key = `${message.text()}|${message.location().url}`;
      if (!expectedConsoleErrors.has(key)) pageErrors.push(message.text());
    });
    const openRaw: OpenRawFn = async (options = {}) => {
      const {
        path = `/persona/${MAIN_ID}`,
        theme = "light",
        viewport = { width: 1440, height: 900 },
        features = [],
        sessions = [MAIN_SESSION, AGENT_SESSION],
        items = {},
        interactions = [],
        todos = [],
        feed = [],
        plans = {},
        api: answer,
        onSocket,
      } = options;
      await page.setViewportSize(viewport);
      await page.emulateMedia({ colorScheme: theme, reducedMotion: "reduce" });
      await page.addInitScript((themeArg: string) => {
        localStorage.setItem("persona.token", "mock");
        localStorage.setItem("persona.language", "en");
        localStorage.setItem("persona.theme", themeArg);
      }, theme);
      await page.route(/^https?:\/\/(?!127\.0\.0\.1|localhost|\[::1\])/, (route) => route.abort());
      const calls: RawApp["apiCalls"] = [];
      await page.route("**/api/v1/**", async (route) => {
        const request = route.request();
        const url = new URL(request.url());
        const apiPath = url.pathname.replace(/^.*\/api\/v1/, "");
        const method = request.method();
        let ownBody: unknown;
        try { ownBody = request.postDataJSON(); } catch { ownBody = undefined; }
        calls.push({ path: apiPath, method, body: ownBody });
        const resolved = await answer?.({ path: apiPath, method, body: ownBody, search: url.search });
        const fulfill = async (value: RawReply) => {
          const status = value.status ?? 200;
          if (status >= 400) {
            const reason = STATUS_REASON[status] ?? "Error";
            expectedConsoleErrors.add(`Failed to load resource: the server responded with a status of ${status} (${reason})|${request.url()}`);
          }
          if (Buffer.isBuffer(value.body)) {
            return route.fulfill({ status, contentType: value.contentType ?? "application/octet-stream", body: value.body });
          }
          return route.fulfill({ status, contentType: value.contentType ?? "application/json", body: JSON.stringify(value.body ?? {}) });
        };
        if (resolved) return fulfill(resolved);
        if (method !== "GET") return fulfill({ body: {} });
        const json = (body: unknown) => fulfill({ body });
        if (apiPath === "/machines") return json({ machines: [MACHINE] });
        if (apiPath === "/sessions") return json({ sessions, total: sessions.length, has_more: false });
        if (apiPath === "/interactions") return json({ interactions });
        if (apiPath === "/assistant") return json({ machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION], tasks: [], memory: [] });
        if (apiPath.endsWith("/feed")) return json({ items: feed, plans, task_cards: [] });
        if (apiPath === "/todos") return json({ todos });
        if (apiPath === "/extensions") return json({ extensions: [] });
        if (apiPath === "/managers") return json({ managers: [] });
        if (apiPath === "/extensions/ui") return json({ slots: [] });
        if (apiPath === "/mutes") return json({ spaces: [], sessions: [], allowed: [] });
        if (apiPath === "/pins") return json({ sessions: [], spaces: [] });
        if (apiPath === `/sessions/${MACHINE.id}/${MAIN_ID}/items` || apiPath === `/sessions/${MACHINE.id}/${AGENT_ID}/items`) {
          const key = apiPath.includes(AGENT_ID) ? AGENT_ID : MAIN_ID;
          return json({ items: items[key] ?? [], has_more: false });
        }
        if (apiPath === `/sessions/${MACHINE.id}/${MAIN_ID}` || apiPath === `/sessions/${MACHINE.id}/${AGENT_ID}`) {
          const id = apiPath.endsWith(AGENT_ID) ? AGENT_ID : MAIN_ID;
          return json({ session: sessions.find((s) => s.session_id === id) ?? MAIN_SESSION });
        }
        return json({});
      });
      const sockets: RawSocket[] = [];
      const waiters: (() => void)[] = [];
      const controller: RawApp = {
        page,
        sockets,
        apiCalls: calls,
        waitForSocket: (count) => new Promise<RawSocket>((resolve) => {
          if (sockets.length >= count) { resolve(sockets[count - 1]!); return; }
          const check = () => {
            if (sockets.length >= count) resolve(sockets[count - 1]!);
            else waiters.push(check);
          };
          waiters.push(check);
        }),
        push: (message) => sockets.at(-1)?.send(message),
        closeLatestSocket: async () => { await sockets.at(-1)?.close(); },
      };
      await page.routeWebSocket("**/api/v1/ws**", (ws) => {
        let resolveHello!: () => void;
        const hello = new Promise<void>((resolve) => { resolveHello = resolve; });
        const socket: RawSocket = {
          ws,
          send: (message) => ws.send(JSON.stringify(message)),
          close: () => ws.close(),
          hello,
        };
        sockets.push(socket);
        socket.send({ type: "hello", server_version: "demo", hub_name: "Demo hub", features });
        socket.send({ type: "machines", machines: [MACHINE] });
        socket.send({ type: "sessions", machine_id: MACHINE.id, sessions });
        ws.onMessage((data) => {
          const message = JSON.parse(String(data)) as Record<string, unknown>;
          if (message.type === "app_ping") socket.send({ type: "pong" });
          if (message.type === "client_hello") resolveHello();
          onSocket?.(message, socket, controller);
        });
        waiters.splice(0).forEach((notify) => notify());
      });
      await page.goto(path);
      await page.locator("[data-app-shell] > main").waitFor({ state: "visible" });
      await page.locator("[data-app-shell] > main header, [data-settings-v2]").first().waitFor({ state: "visible" });
      await page.evaluate(() => document.fonts.ready);
      return controller;
    };
    await use(openRaw);
    expect(pageErrors, "Unexpected pageerror/console error in raw app harness").toEqual([]);
  },
});

async function openApprovalPanel(page: Page): Promise<ReturnType<Page["locator"]>> {
  await openSplitPanelAgent(page);
  return page.locator("aside[data-side-panel]");
}

async function revealDecisionRow(page: Page): Promise<ReturnType<Page["locator"]>> {
  const row = page.locator("[data-decision-row]").first();
  const folded = page.locator('button[data-needs-row][aria-expanded="false"]');
  await expect.poll(async () => (await folded.count()) > 0 || (await row.isVisible().catch(() => false))).toBe(true);
  if (await folded.count()) await folded.first().click();
  await expect(row).toBeVisible();
  return row;
}

async function settleAnimations(locator: ReturnType<Page["locator"]>): Promise<void> {
  await expect
    .poll(() => locator.evaluate((el) => el.getAnimations({ subtree: true }).filter((animation) => {
      if (animation.playState !== "running") return false;
      const timing = animation.effect?.getComputedTiming();
      return timing !== undefined && Number.isFinite(Number(timing.activeDuration));
    }).length))
    .toBe(0);
}

// ── U1: what you see is what you approve ────────────────────────────────────────────────────────────────────────

test("U1 plan permission preview revisions are sent back verbatim and a stale start refuses and rechecks", async ({ openRaw }) => {
  const plan = {
    id: "plan_u1", conversation: MAIN_ID, created_at: AT, state: "open",
    tasks: [
      { title: "Update cache", prompt: "Update cache", machine: MACHINE.id, cwd: "/demo/a" },
      { title: "Check indexing", prompt: "Check indexing", machine: MACHINE.id, cwd: "/demo/b" },
    ],
  };
  const previews: unknown[] = [];
  const starts: { body: Record<string, unknown> }[] = [];
  let previewRevision = "rev-1";
  let refuseStart = true;
  const app = await openRaw({
    features: ["permissions.task-plan-preview"],
    feed: [{ id: "plan-event", conversation: MAIN_ID, at: AT, kind: "plan", ref: plan.id }],
    plans: { [plan.id]: plan },
    api: ({ path, method, body }) => {
      if (path === `/task-plans/${plan.id}/permission-preview` && method === "POST") {
        previews.push(body);
        return { body: {
          permissions: [
            { requested: "bypassPermissions", effective: "bypassPermissions", source: "agent", revision: previewRevision, allowed_modes: ["default"], machine: MACHINE.id, workspace: "/demo/a", launcher: "herdr", agent: "claude" },
            { requested: "bypassPermissions", effective: "", source: "agent", reason: "unsupported", revision: "rev-blocked", allowed_modes: [], machine: MACHINE.id, workspace: "/demo/b", launcher: "herdr", agent: "claude" },
          ],
          ready_count: 1,
          blocked_count: 1,
        } };
      }
      if (path === `/task-plans/${plan.id}/permission-start` && method === "POST") {
        starts.push({ body: body as Record<string, unknown> });
        if (refuseStart) {
          refuseStart = false;
          previewRevision = "rev-2";
          return { status: 409, body: { code: "permission_preview_changed", error: "preview changed" } };
        }
        return { body: { plan: { ...plan, state: "started" } } };
      }
      return undefined;
    },
  });
  const primary = app.page.getByTestId("plan-primary");
  await expect(primary).toBeEnabled();
  expect(await primary.textContent()).toMatch(/start 1 ready/i);
  await expect.poll(() => previews.length).toBe(1);
  await primary.click();
  await expect.poll(() => starts.length).toBe(1);
  expect(starts[0]!.body).toMatchObject({ start_ready_only: true, remember: false });
  const sentFirst = starts[0]!.body.permissions as { revision: string; effective: string }[];
  expect(sentFirst.map((p) => p.revision)).toEqual(["rev-1", "rev-blocked"]);
  // A stale preview must not silently start: the card says so, refetches once and leaves the second press to the owner.
  await expect(app.page.locator("[data-plan-permission-summary]")).toContainText(/permissions changed/i);
  await expect.poll(() => previews.length).toBe(2);
  expect(starts).toHaveLength(1);
  await expect(primary).toBeEnabled();
  await primary.click();
  await expect.poll(() => starts.length).toBe(2);
  expect((starts[1]!.body.permissions as { revision: string }[]).map((p) => p.revision)).toEqual(["rev-2", "rev-blocked"]);
});

test("U1 a missing preview revision is never fabricated and a conflicting decision refuses then uses the refreshed revision", async ({ openRaw }) => {
  const updated = {
    id: "todo-u1", title: "Demo release", origin: MAIN_ID, created_at: AT, updated_at: AT,
    agents: [{ machine_id: MACHINE.id, session_id: "worker", linked_at: AT }],
    supervision: { supervisor: MAIN_ID, state: "needs_user", reviews: [{ at: AT, verdict: "needs_user", note: "Needs your decision." }] },
    decision_review: { review_at: AT },
    ask: {
      outcome: "decide", verdict: "Needs your decision: start fixes with full access?",
      question: "Start fixes with full access?", asked_at: AT, why_owner: "priority", recommend: "Start fixes",
      responses: ["decide_yourself"],
      options: [
        { label: "Start fixes", leads_to: "Local changes only", grants_execute: true, execution_permission: {
          revision: "rev-1", machine: MACHINE.id, agent: "claude", launcher: "herdr", host: "herdr", mode: "bypassPermissions", source: "agent",
          allowed_modes: ["default", "auto", "bypassPermissions"],
        } },
        { label: "Keep report", leads_to: "No changes" },
      ],
    },
  };
  let current = updated;
  const posts: Record<string, unknown>[] = [];
  const app = await openRaw({
    todos: [updated],
    api: ({ path, method, body }) => {
      if (path === "/todos") return { body: { todos: [current] } };
      if (method === "POST" && (path === "/tasks/todo-u1/accept" || path === "/todos/todo-u1/accept")) {
        posts.push(body as Record<string, unknown>);
        if (posts.length === 1) {
          const refreshed = structuredClone(updated);
          refreshed.ask.options[0]!.execution_permission!.revision = "rev-2";
          current = refreshed;
          return { status: 409, body: { code: "execution_permission_changed", error: "permission changed", todo: refreshed } };
        }
        return { body: { ok: true, delivered: "handled" } };
      }
      return undefined;
    },
  });
  const page = app.page;
  await page.locator('[data-tray-entry="needs"]').click();
  let row = await revealDecisionRow(page);
  await row.locator("[data-execution-adjust]").click();
  await row.locator('[data-execution-mode="default"]').click();
  await expect(row.locator("[data-execution-permission]")).toContainText("Ask per request");
  await row.locator("button").filter({ hasText: "Start fixes" }).first().click();
  await expect.poll(() => posts.length).toBe(1);
  expect(posts[0]).toEqual({ asked_at: AT, option: "Start fixes", execution_mode: "default", execution_revision: "rev-1" });
  // The hub refused the mismatch: the row is not marked answered and says permission changed.
  await expect(row.locator("[data-decision-done]")).toHaveCount(0);
  await expect(page.locator('[aria-live="polite"].fixed')).toContainText(/permissions|permission changed|changed/i);
  // After the refresh the row carries rev-2; choosing again sends the refreshed revision, never the stale rev-1.
  await expect.poll(async () => {
    if (!(await row.isVisible().catch(() => false))) row = await revealDecisionRow(page);
    else if (await page.locator('button[data-needs-row][aria-expanded="false"]').count()) row = await revealDecisionRow(page);
    return row.locator("[data-execution-permission]").textContent().catch(() => "");
  }).toMatch(/Full access/);
  await row.locator("[data-execution-adjust]").click();
  await row.locator('[data-execution-mode="default"]').click();
  await row.locator("button").filter({ hasText: "Start fixes" }).first().click();
  await expect.poll(() => posts.length).toBe(2);
  expect(posts[1]).toEqual({ asked_at: AT, option: "Start fixes", execution_mode: "default", execution_revision: "rev-2" });
  await expect(row.locator("[data-decision-done]")).toBeVisible();
});

test("U1 a plan preview without a revision sends no invented revision and refuses without approving", async ({ openRaw }) => {
  const plan = { id: "plan_missing", conversation: MAIN_ID, created_at: AT, state: "open", tasks: [{ title: "Task", prompt: "Task", machine: MACHINE.id, cwd: "/demo/a" }] };
  const starts: Record<string, unknown>[] = [];
  let previews = 0;
  const app = await openRaw({
    features: ["permissions.task-plan-preview"],
    feed: [{ id: "plan-event", conversation: MAIN_ID, at: AT, kind: "plan", ref: plan.id }],
    plans: { [plan.id]: plan },
    api: ({ path, method, body }) => {
      if (path === `/task-plans/${plan.id}/permission-preview` && method === "POST") {
        previews++;
        return { body: {
          permissions: [{ requested: "default", effective: "default", source: "once", allowed_modes: ["default"], machine: MACHINE.id, workspace: "/demo/a", launcher: "herdr", agent: "claude" }],
          ready_count: 1,
          blocked_count: 0,
        } };
      }
      if (path === `/task-plans/${plan.id}/permission-start` && method === "POST") {
        starts.push(body as Record<string, unknown>);
        return starts.length === 1
          ? { status: 409, body: { code: "permission_preview_changed", error: "missing revision" } }
          : { body: { plan: { ...plan, state: "started" } } };
      }
      return undefined;
    },
  });
  const primary = app.page.getByTestId("plan-primary");
  await expect(primary).toBeEnabled();
  await expect.poll(() => previews).toBe(1);
  await primary.click();
  await expect.poll(() => starts.length).toBe(1);
  const sent = (starts[0]!.permissions as { revision?: string }[])[0]!;
  expect(sent.revision).toBeUndefined();
  await expect(app.page.getByText(/permissions changed/i)).toBeVisible();
  await expect.poll(() => previews).toBe(2);
  expect(starts).toHaveLength(1);
});

// ── U2: settled approval cards never resurrect, across frames and reconnect ─────────────────────────────────────

test("U2 an answered approval card stays settled after a stale frame, a reconnect snapshot and a lagging list read", async ({ openRaw }) => {
  const card = {
    id: "ix_perm", machine_id: MACHINE.id, session_id: AGENT_ID, kind: "permission", agent: "claude", tool_name: "Bash",
    tool_input: { command: "npm test", description: "Run tests" },
    delegate: { reason: "Owner must approve", recommend: "Allow" },
    created_at: AT,
  };
  const resolves: unknown[] = [];
  let interactionReads = 0;
  const app = await openRaw({
    interactions: [card],
    api: ({ path, method, body }) => {
      if (path === "/interactions" && method === "GET") {
        interactionReads++;
        // Lagging list read: still includes the settled card after the answer.
        return { body: { interactions: [card] } };
      }
      if (path === `/interactions/${card.id}/resolve` && method === "POST") {
        resolves.push(body);
        return { body: { ok: true } };
      }
      return undefined;
    },
  });
  const page = app.page;
  await app.waitForSocket(1);
  await app.sockets[0]!.hello;
  const panel = await openApprovalPanel(page);
  const pending = panel.locator("[data-pending-card]");
  await expect(pending).toHaveCount(1);
  await expect(pending).toContainText("Run tests or checks.");
  await pending.getByRole("button", { name: "Allow", exact: true }).click();
  const confirm = panel.getByRole("button", { name: "Confirm approval", exact: true });
  if (await confirm.isVisible().catch(() => false)) await confirm.click();
  await expect.poll(() => resolves.length).toBe(1);
  expect(resolves[0]).toEqual({ allow: true });
  await expect(panel.locator("[data-pending-card]")).toHaveCount(0);
  await expect(panel.locator("[data-answered]")).toHaveCount(1);
  // A stale interaction frame (resumed stream snapshot) must not put the settled card back.
  app.push({ type: "interaction", interaction: card });
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await expect(panel.locator("[data-pending-card]")).toHaveCount(0);
  // Reconnect: the hub's pending read still contains the stale card; the page must merge it out.
  const readsBefore = interactionReads;
  await app.closeLatestSocket();
  await expect.poll(() => app.sockets.length, { timeout: 15_000 }).toBeGreaterThan(1);
  const second = await app.waitForSocket(2);
  await second.hello;
  second.send({ type: "interaction", interaction: card });
  await expect.poll(() => interactionReads, { timeout: 15_000 }).toBeGreaterThan(readsBefore);
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await expect(panel.locator("[data-pending-card]")).toHaveCount(0);
  // The receipt is transient (20 s); it may expire during a slow reconnect, but it never duplicates.
  expect(await panel.locator('[data-answered="ix_perm"]').count()).toBeLessThanOrEqual(1);
  expect(resolves).toHaveLength(1);
});

test("U2 a superseded permission card gives way to exactly one screen card and neither resurrects", async ({ openRaw }) => {
  const permission = {
    id: "ix_perm_swap", machine_id: MACHINE.id, session_id: AGENT_ID, kind: "permission", agent: "claude", tool_name: "Bash",
    tool_use_id: "toolu_1", tool_input: { command: "npm test", description: "Run tests" }, created_at: AT,
  };
  const screen = {
    id: "ix_screen_swap", machine_id: MACHINE.id, session_id: AGENT_ID, kind: "screen", agent: "claude", tool_use_id: "toolu_1",
    dialog: { question: "Run npm test?", command: "npm test", options: [{ key: "1", label: "Yes" }, { key: "2", label: "No" }] },
    created_at: "2026-11-28T08:00:01Z",
  };
  const app = await openRaw({ interactions: [permission] });
  const page = app.page;
  await app.waitForSocket(1);
  await app.sockets[0]!.hello;
  const panel = await openApprovalPanel(page);
  await expect(panel.locator("[data-pending-card]")).toHaveCount(1);
  await expect(panel.locator('[data-card="ix_perm_swap"]')).toBeVisible();
  // The hub settles the native card and presents the terminal screen card for the same request.
  app.push({ type: "interaction_resolved", id: permission.id, created_at: permission.created_at });
  app.push({ type: "interaction", interaction: screen });
  await expect(panel.locator('[data-card="ix_perm_swap"]')).toHaveCount(0);
  await expect(panel.locator("[data-pending-card]")).toHaveCount(1);
  await expect(panel.locator('[data-card="ix_screen_swap"]')).toBeVisible();
  await expect(panel.locator("[data-pending-card]")).toContainText("npm test");
  await expect(panel.locator("[data-pending-card]")).toContainText("Claude wants to run a command");
  // The settled permission occurrence arriving late must not reappear beside or after the screen card.
  app.push({ type: "interaction", interaction: permission });
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await expect(panel.locator('[data-card="ix_perm_swap"]')).toHaveCount(0);
  await expect(panel.locator("[data-pending-card]")).toHaveCount(1);
  app.push({ type: "interaction_resolved", id: screen.id, created_at: screen.created_at });
  await expect(panel.locator("[data-pending-card]")).toHaveCount(0);
});

// ── U3: owner-visible text, refusals, supervision markers and cross-locale interruption ────────────────────────

test("U3 owner text stays visible, a policy refusal is not an owner bubble and supervision markers do not leak", async ({ openApp }) => {
  const golden = readText(new URL("../../../server/internal/assistant/testdata/prompts/supervise.digest.golden", import.meta.url)).split("\n");
  const supervisionRaw = [golden[0], golden[1], golden[2], "", "1. Synthetic task (todo_demo, signal=idle): synthetic checkpoint"].join("\n");
  const policyText = "Persona command policy blocked the command (not a manual user rejection):\nWriting to this path is blocked.\nDo not retry the blocked command. Choose a compliant alternative or explain this restriction to the user.";
  const autoContinue = '<persona-context kind="message-source" title="">\n{"kind":"auto-continue"}\n</persona-context>\n' + policyText;
  const items = [
    { id: "u1", seq: 1, role: "user", kind: "text", text: "Summarize the fictional report", ts: AT, client_msg_id: "owner-1" },
    { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "The fictional report has three sections.", ts: AT },
    { id: "u2", seq: 3, role: "user", kind: "text", text: supervisionRaw, ts: AT, source: { kind: "supervision" } },
    { id: "a2#0", seq: 4, role: "assistant", kind: "text", text: "Supervision conclusion.", ts: AT },
    { id: "u3", seq: 5, role: "user", kind: "text", text: autoContinue, ts: AT },
    { id: "u4", seq: 6, role: "user", kind: "text", text: policyText, ts: AT, client_msg_id: "owner-policy" },
    { id: "a4#0", seq: 7, role: "assistant", kind: "text", text: "Understood.", ts: AT },
    { id: "u5", seq: 8, role: "user", kind: "text", text: "Continue after interrupt", ts: AT, client_msg_id: "owner-5" },
    { id: "n5#0", seq: 9, role: "system", kind: "notice", text: readJson<Record<string, string>>(HUB_TRANSCRIPT_WORDS["zh-Hans"]).interrupted, ts: AT },
  ];
  const page = await openApp({
    api: ({ path }) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { body: { items, has_more: false } } : undefined,
  });
  const scroller = page.locator("[data-chat-scroll]");
  await scroller.locator("section[data-segment]").first().waitFor({ state: "visible" });
  // The owner's reply round stays visible (both the question and its answer).
  await expect(scroller.locator('[data-user-bubble][data-items="u1"]')).toContainText("Summarize the fictional report");
  await expect(scroller.locator('[data-answer][data-items="a1#0"]')).toContainText("The fictional report has three sections.");
  await expect(scroller.locator('[data-answer][data-items="a2#0"]')).toContainText("Supervision conclusion.");
  // The policy refusal renders as its automatic-continuation source, never as an owner bubble; the owner's genuine
  // repetition of the same words stays an owner bubble.
  const autoSource = scroller.locator('[data-message-source="auto-continue"]');
  await expect(autoSource).toBeVisible();
  await expect(autoSource).toContainText("Writing to this path is blocked.");
  expect(await autoSource.evaluate((el) => el.closest("[data-user-bubble]") === null)).toBe(true);
  expect(await autoSource.getAttribute("data-items")).toBe("u3");
  const bubbles = await scroller.locator("[data-user-bubble]").evaluateAll((els) => els.map((el) => el.getAttribute("data-items")));
  expect(bubbles).toEqual(["u1", "u4", "u5"]);
  await expect(scroller.locator('[data-user-bubble][data-items="u4"]')).toContainText("Writing to this path is blocked.");
  // Internal supervision markers never leak; only the sanitized source summary and the reply are owner-visible.
  const supervisionSource = scroller.locator('[data-message-source="supervision"]');
  await expect(supervisionSource).toBeVisible();
  await expect(supervisionSource).toContainText(/Supervision/i);
  const visibleText = await scroller.innerText();
  expect(visibleText).not.toContain("persona-supervision");
  expect(visibleText).not.toContain(golden[0]!.trim());
  expect(visibleText).not.toContain(golden[1]!.trim());
  expect(visibleText).not.toContain("todo_demo");
  expect(await page.locator("body").evaluate((body) => body.textContent?.includes("persona-supervision"))).toBe(false);
  // Cross-locale transcript interruption reads as the page locale's Interrupted, never as Handled.
  await expect(scroller.getByText(localeValue("chat-chatview", "en", "interrupted"), { exact: true })).toBeVisible();
  const handledEn = localeValue("chat-supervision", "en", "activity_done");
  expect(await scroller.getByText(handledEn, { exact: true }).count()).toBe(0);
});

for (const uiLanguage of ["en", "zh-Hans", "ja"] as const) {
  test(`U3 cross-locale Interrupted is never misreported as Handled in the ${uiLanguage} interface`, async ({ openApp }) => {
    const transcriptLanguages = ["en", "zh-Hans", "ja"] as const;
    const markers = transcriptLanguages.map((language) => ({
      language,
      marker: readJson<Record<string, string>>(HUB_TRANSCRIPT_WORDS[language]).interrupted,
    }));
    const expectedInterrupted = localeValue("chat-chatview", uiLanguage, "interrupted");
    const handledLabels = [
      ...transcriptLanguages.map((language) => localeValue("chat-supervision", language, "activity_done")),
      ...transcriptLanguages.map((language) => localeValue("chat-lines", language, "supervision_done")),
    ];
    const items = markers.flatMap(({ language, marker }, index) => [
      { id: `u${index}`, seq: index * 2 + 1, role: "user", kind: "text", text: `Interrupt round ${language}`, ts: AT, client_msg_id: `owner-int-${index}` },
      { id: `n${index}`, seq: index * 2 + 2, role: "system", kind: "notice", text: marker, ts: AT },
    ]);
    const page = await openApp({
      path: `/persona/${MAIN_ID}`,
      storage: { "persona.language": uiLanguage },
      api: ({ path }) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { body: { items, has_more: false } } : undefined,
    });
    const scroller = page.locator("[data-chat-scroll]");
    await scroller.getByText("Interrupt round en", { exact: true }).waitFor({ state: "visible" });
    await expect(scroller.getByText(expectedInterrupted, { exact: true })).toHaveCount(markers.length);
    for (const { marker } of markers) {
      const count = await scroller.getByText(marker, { exact: true }).count();
      expect(count, `marker ${marker} in ${uiLanguage} interface`).toBe(marker === expectedInterrupted ? markers.length : 0);
    }
    for (const handled of handledLabels) {
      expect(await scroller.getByText(handled, { exact: true }).count(), `handled label ${handled}`).toBe(0);
    }
  });
}

// ── U4: optimistic send reconciliation, scroll anchor and reversible archive Undo ─────────────────────────────

test("U4 an optimistic send reconciles 1:1 with its authoritative echo without duplicates or scroll jump", async ({ openApp, page }) => {
  const text = "Reconcile optimistic send without jump";
  let push: ((message: Record<string, unknown>) => void) | undefined;
  let postedId = "";
  let releasePost!: () => void;
  const postGate = new Promise<void>((resolve) => { releasePost = resolve; });
  const items = [
    { id: "u1", seq: 1, role: "user", kind: "text", text: "Hello there", ts: AT, client_msg_id: "owner-1" },
    { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Existing answer before the send.", ts: AT },
    { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Another owner line", ts: AT, client_msg_id: "owner-2" },
    { id: "a2#0", seq: 4, role: "assistant", kind: "text", text: "Second existing answer.", ts: AT },
  ];
  await openApp({
    features: ["client_msg_id"],
    onSocketMessage: (_message, send) => { push = send; },
    api: ({ path }) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { body: { items, has_more: false } } : undefined,
  });
  const scroller = page.locator("[data-chat-scroll]");
  await scroller.locator('[data-answer][data-items="a2#0"]').waitFor({ state: "visible" });
  await expect.poll(() => Boolean(push)).toBe(true);
  await page.route(`**/api/v1/sessions/${MACHINE.id}/${MAIN_ID}/messages`, async (route) => {
    if (route.request().method() !== "POST") return route.fallback();
    postedId = (route.request().postDataJSON() as { client_msg_id: string }).client_msg_id;
    await postGate;
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify({ ok: true, delivered: "delivered" }) });
  });
  const editor = page.locator("[data-app-shell] > main textarea").first();
  await editor.fill(text);
  await editor.press("Enter");
  await expect.poll(() => postedId).toBeTruthy();
  const bubble = scroller.locator("[data-user-bubble]").filter({ hasText: text });
  await expect(bubble).toHaveCount(1);
  await expect(bubble).toHaveAttribute("data-send-state", "sending");
  await expect.poll(async () => scroller.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThanOrEqual(2);
  const anchorBefore = await scroller.locator('[data-answer][data-items="a2#0"]').evaluate((el) =>
    el.getBoundingClientRect().top - el.closest("[data-chat-scroll]")!.getBoundingClientRect().top,
  );
  // Record every animation frame between the echo and the restored confirmed bubble.
  await page.evaluate((sendText) => {
    const w = window as unknown as { __sendProbe?: { frames: { count: number; sending: boolean; echoed: boolean; anchor: number; gap: number }[]; active: boolean } };
    const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
    const anchorEl = sc.querySelector<HTMLElement>('[data-answer][data-items="a2#0"]')!;
    const probe = { frames: [] as { count: number; sending: boolean; echoed: boolean; anchor: number; gap: number }[], active: true };
    w.__sendProbe = probe;
    const sample = () => {
      const bubbles = [...sc.querySelectorAll<HTMLElement>("[data-user-bubble]")].filter((el) => el.textContent?.includes(sendText));
      return {
        count: bubbles.length,
        sending: bubbles.some((el) => el.getAttribute("data-send-state") === "sending"),
        echoed: bubbles.some((el) => el.getAttribute("data-items")?.includes("u5#0")),
        anchor: anchorEl.getBoundingClientRect().top - sc.getBoundingClientRect().top,
        gap: sc.scrollHeight - sc.clientHeight - sc.scrollTop,
      };
    };
    const tick = () => {
      if (!probe.active) return;
      probe.frames.push(sample());
      requestAnimationFrame(tick);
    };
    requestAnimationFrame(tick);
  }, text);
  push!({ type: "items", machine_id: MACHINE.id, session_id: MAIN_ID, history: "agy:h1", from_seq: 4, to_seq: 5, items: [
    { id: "u5#0", seq: 5, role: "user", kind: "text", text, client_msg_id: postedId, ts: AT },
  ] });
  await expect(bubble).toHaveAttribute("data-items", /u5#0/);
  await expect(bubble).not.toHaveAttribute("data-send-state", "sending");
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  const frames = await page.evaluate(() => {
    const w = window as unknown as { __sendProbe?: { frames: { count: number; sending: boolean; echoed: boolean; anchor: number; gap: number }[]; active: boolean } };
    w.__sendProbe!.active = false;
    return w.__sendProbe!.frames;
  });
  expect(frames.length).toBeGreaterThan(0);
  expect(frames.every((frame) => frame.count <= 1), "optimistic send never duplicates its bubble").toBe(true);
  expect(frames.some((frame) => frame.echoed), "authoritative echo claimed the same bubble").toBe(true);
  for (const frame of frames.filter((entry) => entry.echoed)) {
    expect(Math.abs(frame.anchor - anchorBefore), "anchor stays put while the optimistic bubble reconciles").toBeLessThanOrEqual(2);
    expect(frame.gap, "reading view stays at the bottom while sending").toBeLessThanOrEqual(2);
  }
  releasePost();
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await expect(bubble).toHaveCount(1);
  await expect(bubble).toHaveAttribute("data-items", "u5#0");
  expect(await scroller.evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop)).toBeLessThanOrEqual(2);
});

test("U4 archiving an idle agent is reversible through Undo and returns the row to its place", async ({ openApp, page }) => {
  const agent = {
    machine_id: MACHINE.id, session_id: AGENT_ID, title: "Inspect split panel", state: "idle", status: "idle", agent: "claude",
    cwd: "/demo/project", updated_at: AT, capabilities: { send: true, interrupt: true, approve: true },
  };
  let archived = false;
  let push: ((message: Record<string, unknown>) => void) | undefined;
  const archivePosts: string[] = [];
  const pushSessions = () => push?.({ type: "sessions", machine_id: MACHINE.id, sessions: archived ? [MAIN_SESSION] : [MAIN_SESSION, agent] });
  await openApp({
    features: ["agent_session_archives", "agent_session_archive_close"],
    onSocketMessage: (message, send) => {
      push = send;
      if (message.type === "sessions") pushSessions();
    },
    api: ({ path, method, body }) => {
      if (path === "/sessions") return { body: { sessions: archived ? [MAIN_SESSION] : [MAIN_SESSION, agent], total: archived ? 1 : 2, has_more: false } };
      if (path === `/sessions/${MACHINE.id}/${AGENT_ID}`) return { body: { session: agent } };
      if (path === `/sessions/${MACHINE.id}/${AGENT_ID}/archive` && method === "POST") {
        archived = true;
        archivePosts.push(JSON.stringify(body));
        queueMicrotask(pushSessions);
        return { body: { ok: true } };
      }
      if (path === `/sessions/${MACHINE.id}/${AGENT_ID}/unarchive` && method === "POST") {
        archived = false;
        archivePosts.push(JSON.stringify(body));
        queueMicrotask(pushSessions);
        return { body: { ok: true } };
      }
      return undefined;
    },
  });
  const row = page.locator(`[data-sidebar-root] a[href="/s/${MACHINE.id}/${AGENT_ID}"]`);
  await expect(row).toHaveCount(1);
  const boxBefore = await row.boundingBox();
  expect(boxBefore).not.toBeNull();
  await row.click({ button: "right" });
  await expect(page.getByRole("menu")).toBeVisible();
  await page.getByRole("menuitem", { name: "More", exact: true }).click();
  await expect(page.locator("[role=menu]")).toHaveCount(2);
  const archiveItem = page.getByRole("menuitem", { name: "Archive", exact: true });
  await expect(archiveItem).toBeVisible();
  await expect(archiveItem).toBeEnabled();
  await archiveItem.click();
  await expect.poll(() => archived).toBe(true);
  const toast = page.locator('[aria-live="polite"].fixed');
  await expect(toast).toContainText("Archived “Inspect split panel”");
  await expect(row).toHaveCount(0);
  const undo = page.getByRole("button", { name: "Undo", exact: true });
  await expect(undo).toBeVisible();
  await undo.click();
  await expect.poll(() => archived).toBe(false);
  await expect(row).toHaveCount(1);
  await expect(toast).toContainText("Restored “Inspect split panel”");
  const boxAfter = await row.boundingBox();
  expect(boxAfter).not.toBeNull();
  expect(Math.abs(boxAfter!.y - boxBefore!.y), "Undo restores the row at its original place without a scroll jump").toBeLessThanOrEqual(1);
  expect(archivePosts).toHaveLength(2);
});

// ── U5: streaming Markdown and bounded card evaluation ──────────────────────────────────────────────────────────

test("U5 shared single-tilde fixtures stay literal and double tilde remains strikethrough in the browser", async ({ openApp }) => {
  const fixture = readJson<{ cases: { name: string; input: { markdown: string }; expected: { struck: string[]; text: string } }[] }>(new URL("../../../spec/fixtures/markdown/strikethrough.json", import.meta.url));
  const markdown = fixture.cases.map((entry) => entry.input.markdown).join("\n\n");
  const page = await openApp({
    api: ({ path }) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { body: { items: [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "Run the strikethrough fixture", ts: AT },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: markdown, ts: AT },
    ], has_more: false } } : undefined,
  });
  const answer = page.locator('[data-answer][data-items="a1#0"]');
  await answer.waitFor({ state: "visible" });
  const paragraphs = answer.locator("p");
  await expect(paragraphs).toHaveCount(fixture.cases.length);
  for (const [index, entry] of fixture.cases.entries()) {
    const paragraph = paragraphs.nth(index);
    const text = (await paragraph.textContent())?.replace(/\s+/g, " ").trim() ?? "";
    expect(text, `${entry.name} text`).toBe(entry.expected.text);
    const struck = await paragraph.locator("del").allTextContents();
    expect(struck, `${entry.name} struck`).toEqual(entry.expected.struck);
  }
  await expect(answer.locator('[data-message-source="auto-continue"]')).toHaveCount(0);
  const layout = await expectLayoutInvariants(page, { root: '[data-answer][data-items="a1#0"]', overflowContainers: ['[data-answer][data-items="a1#0"]'], minControls: 0 });
  expect(layout.violations).toEqual([]);
});

test("U5 an unclosed streaming fence degrades safely without swallowing the reply or growing the layout", async ({ openApp, page }) => {
  const opening = "Streaming intro before the fence.\n\n```ts\nconst answer = 42;\n";
  const rest = "\n```\nStreaming tail after the closed fence.";
  let send: ((message: Record<string, unknown>) => void) | undefined;
  await openApp({
    features: [],
    onSocketMessage: (_message, raw) => { send = raw; },
    api: ({ path }) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { body: { items: [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "Stream a fenced reply", ts: AT },
    ], has_more: false } } : undefined,
  });
  const scroller = page.locator("[data-chat-scroll]");
  await expect.poll(() => Boolean(send)).toBe(true);
  send!({ type: "session", session: { ...MAIN_SESSION, state: "working", status: "working" } });
  send!({ type: "delta", machine_id: MACHINE.id, session_id: MAIN_ID, text: opening });
  const streaming = page.locator('[data-answer="streaming"]');
  await expect(streaming).toContainText("Streaming intro before the fence.");
  await expect(streaming).toContainText("const answer = 42;");
  const whileOpen = await collectGeometryViolations(page, { root: '[data-answer="streaming"]', overflowContainers: ['[data-answer="streaming"]'], minControls: 0 });
  expect(whileOpen.violations).toEqual([]);
  const openBox = await streaming.boundingBox();
  expect(openBox).not.toBeNull();
  expect(openBox!.height).toBeLessThan(420);
  expect(openBox!.width).toBeLessThanOrEqual((await scroller.boundingBox())!.width + 1);
  send!({ type: "delta", machine_id: MACHINE.id, session_id: MAIN_ID, text: rest });
  await expect(streaming).toContainText("Streaming tail after the closed fence.");
  const whileClosed = await expectLayoutInvariants(page, { root: '[data-answer="streaming"]', overflowContainers: ['[data-answer="streaming"]'], minControls: 0 });
  expect(whileClosed.violations).toEqual([]);
  const closedBox = await streaming.boundingBox();
  expect(closedBox).not.toBeNull();
  expect(closedBox!.height).toBeLessThan(520);
});

test("U5 unknown and oversized cards fall back with bounded height and no payload leak", async ({ openApp }) => {
  const payload = "payload-marker".repeat(5_000);
  const viewBlock = (fallback: string) => "```persona-view\n" + JSON.stringify({ fallback, sections: [{ items: [{ type: "timeline" }] }] }) + "\n```";
  const text = [
    "Before the cards.",
    "",
    viewBlock("Unknown component fallback"),
    "",
    '~~~persona-view\n{"fallback":"Oversized fallback","image":"' + payload + "\n~~~",
    "",
    "After the cards.",
    "",
    "```ts",
    "const stillRendered = true;",
    "```",
  ].join("\n");
  const pageObj = await openApp({
    features: ["assistant_views"],
    api: ({ path }) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { body: { items: [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "Evaluate these cards", ts: AT },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text, ts: AT },
    ], has_more: false } } : undefined,
  });
  const answer = pageObj.locator('[data-answer][data-items="a1#0"]');
  await answer.waitFor({ state: "visible" });
  const cards = answer.locator('[data-assistant-card="fallback"]');
  await expect(cards).toHaveCount(2);
  await expect(cards.nth(0)).toContainText("Unknown component fallback");
  await expect(cards.nth(1)).toContainText("Oversized fallback");
  expect(await answer.evaluate((el) => el.textContent?.includes("payload-marker"))).toBe(false);
  await expect(answer).toContainText("After the cards.");
  await expect(answer.locator("pre code")).toContainText("const stillRendered = true;");
  const boxes = await cards.evaluateAll((els) => els.map((el) => el.getBoundingClientRect().height));
  expect(boxes.every((height) => height > 0 && height < 400), "fallback cards stay bounded").toBe(true);
  const layout = await expectLayoutInvariants(pageObj, {
    root: '[data-answer][data-items="a1#0"]',
    overflowContainers: ['[data-answer][data-items="a1#0"]'],
    minControls: 0,
  });
  expect(layout.violations).toEqual([]);
});

// ── U6 / C4: UI governance defaults, desktop and mobile declarative geometry and keyboard focus ──────────────

test("U6 desktop: default-hidden placements stay absent and the shell passes declarative geometry and keyboard checks", async ({ openApp, page }) => {
  await openApp({ viewport: { width: 1440, height: 900 } });
  // Default-hidden optional Core entries are not mounted; shipped pinned entries are mounted once in their host.
  for (const hidden of ["core/navigation.fullscreen", "core/navigation.conversation-row-machine", "core/navigation.conversation-create-direction"]) {
    await expect(page.locator(`[data-ui-placement="${hidden}"]`), `${hidden} default hidden`).toHaveCount(0);
  }
  for (const shown of ["core/navigation.search-chats", "core/navigation.open-split", "core/navigation.conversation-display", "core/navigation.conversation-create"]) {
    await expect(page.locator(`[data-ui-placement="${shown}"]`), `${shown} pinned by default`).toHaveCount(1);
  }
  await expectRenderedPlacementsDeclared(page);
  await expectLayoutInvariants(page, { minControls: 8 });
  await expectLayoutInvariants(page, {
    root: "[data-app-shell] > main header",
    overflowContainers: ["[data-app-shell] > main header"],
    overlapContainers: ["[data-app-shell] > main header"],
    minControls: 4,
    minOverlapPairs: 4,
  });
  await expectLayoutInvariants(page, {
    root: "[data-chat-dock]",
    overflowContainers: ["[data-chat-dock]"],
    overlapContainers: ["[data-chat-dock]"],
    minControls: 4,
    minOverlapPairs: 4,
  });
  await expectLayoutInvariants(page, {
    root: "[data-sidebar-root]",
    overflowContainers: ["[data-sidebar-root]"],
    overlapContainers: ["[data-sidebar-root]"],
    minControls: 8,
    minOverlapPairs: 8,
  });
  // Tab and Shift+Tab reach the primary header controls with valid :focus-visible state.
  await expectTabReaches(page, [
    '[data-app-shell] > main header button[aria-label="Files"]',
    '[data-app-shell] > main header button[aria-label="New chat"]',
    '[data-app-shell] > main header button[aria-label="Conversation tasks"]',
  ], { startSelector: '[data-app-shell] > main header button[aria-label="Locate current conversation in sidebar"]', steps: 6 });
  await expectTabReaches(page, [
    '[data-app-shell] > main header button[aria-label="New chat"]',
    '[data-app-shell] > main header button[aria-label="Files"]',
  ], { direction: "backward", startSelector: '[data-app-shell] > main header button[aria-label="Conversation tasks"]', steps: 6 });
  // A modal dialog traps keyboard focus, closes on Escape and returns focus to its trigger; its controls pass geometry.
  const search = page.locator('button[aria-label="Search chats"]').first();
  await search.click();
  const dialog = page.getByRole("dialog", { name: "Search sessions" });
  await expect(dialog).toBeVisible();
  await settleAnimations(dialog);
  await expectFocusContained(page, { scope: '[role="dialog"]', steps: 8, directions: ["forward", "backward"], minDistinct: 3 });
  await expectLayoutInvariants(page, { root: '[role="dialog"]', overflowContainers: ['[role="dialog"]'], minControls: 2 });
  await expectEscapeRestoresFocus(page, { overlay: dialog, trigger: search });
  await expectActiveFocusValid(page);
  // A dismissible popover menu closes on Escape and restores focus to its trigger.
  const more = page.locator('[data-app-shell] > main header button[aria-label="More actions"]');
  await more.click();
  const menu = page.getByRole("menu");
  await expect(menu).toBeVisible();
  await settleAnimations(menu);
  await expectActiveFocusValid(page);
  const focusOnTriggerOrMenu = await page.evaluate(() => Boolean(document.activeElement?.closest('[role="menu"]')) || document.activeElement?.getAttribute("aria-haspopup") === "menu");
  expect(focusOnTriggerOrMenu, "an open menu keeps focus on itself or its trigger, not on the page behind").toBe(true);
  await expectEscapeRestoresFocus(page, { overlay: menu, trigger: more });
});

test("U6 mobile: default-hidden placements stay absent and header, composer and sidebar drawer pass geometry and focus checks", async ({ openApp, page }) => {
  await openApp({ viewport: { width: 390, height: 844 } });
  for (const hidden of ["core/navigation.fullscreen", "core/navigation.conversation-row-machine", "core/navigation.conversation-create-direction"]) {
    await expect(page.locator(`[data-ui-placement="${hidden}"]`), `${hidden} default hidden on mobile`).toHaveCount(0);
  }
  await expectRenderedPlacementsDeclared(page);
  await expectLayoutInvariants(page, { minControls: 6 });
  await expectLayoutInvariants(page, {
    root: "[data-app-shell] > main header",
    overflowContainers: ["[data-app-shell] > main header"],
    overlapContainers: ["[data-app-shell] > main header"],
    minControls: 2,
  });
  await expectLayoutInvariants(page, {
    root: "[data-chat-dock]",
    overflowContainers: ["[data-chat-dock]"],
    overlapContainers: ["[data-chat-dock]"],
    minControls: 2,
  });
  const main = page.locator("[data-app-shell] > main").first();
  const toggle = main.locator("header").first().getByRole("button", { name: /^Sidebar/ }).first();
  await expect(toggle).toBeVisible();
  await toggle.click();
  const drawer = page.locator('[data-sidebar-column][role="dialog"][aria-modal="true"]');
  await expect(drawer).toBeVisible();
  await settleAnimations(drawer);
  await expect(main).toHaveJSProperty("inert", true);
  await expectLayoutInvariants(page, {
    root: '[data-sidebar-column][role="dialog"]',
    overflowContainers: ['[data-sidebar-column][role="dialog"]'],
    overlapContainers: ["[data-sidebar-root]"],
    minControls: 6,
    minOverlapPairs: 4,
  });
  await expect(page.locator('[data-sidebar-root] [data-ui-placement="core/navigation.search-chats"]')).toHaveCount(1);
  for (const hidden of ["core/navigation.fullscreen", "core/navigation.conversation-row-machine", "core/navigation.conversation-create-direction"]) {
    await expect(drawer.locator(`[data-ui-placement="${hidden}"]`), `${hidden} default hidden in mobile drawer`).toHaveCount(0);
  }
  await expectRenderedPlacementsDeclared(page);
  await expectActiveFocusValid(page, { scope: '[data-sidebar-column][role="dialog"]' });
  await expectFocusContained(page, { scope: '[data-sidebar-column][role="dialog"]', steps: 10, directions: ["forward"], minDistinct: 3 });
  await expectEscapeRestoresFocus(page, { overlay: drawer, trigger: toggle });
  await expect(main).toHaveJSProperty("inert", false);
});

// -- D5: multi-viewport geometry, focus cycles, Escape restoration and honest pins --

const APPROVAL_CARD = {
  id: "ix_d5_approval",
  machine_id: MACHINE.id,
  session_id: AGENT_ID,
  kind: "permission",
  agent: "claude",
  tool_name: "Bash",
  tool_input: { command: "npm test", description: "Run tests" },
  delegate: { reason: "Owner must approve", recommend: "Allow" },
  created_at: AT,
};

const approvalApi = ({ path }: { path: string }) =>
  path === "/interactions" ? { body: { interactions: [APPROVAL_CARD] } } : undefined;

test("D5 desktop deep-link geometry: the Agent session route passes overlap, clipping and overflow checks", async ({ openApp, page }) => {
  await openApp({ viewport: { width: 1440, height: 900 }, path: `/s/${MACHINE.id}/${AGENT_ID}` });
  await page.getByText("Split panel active.", { exact: false }).first().waitFor({ state: "visible" });
  await expectLayoutInvariants(page, { minControls: 8 });
  await expectLayoutInvariants(page, {
    root: "[data-app-shell] > main header",
    overflowContainers: ["[data-app-shell] > main header"],
    overlapContainers: ["[data-app-shell] > main header"],
    minControls: 4,
    minOverlapPairs: 4,
  });
  await expectLayoutInvariants(page, {
    root: "[data-chat-dock]",
    overflowContainers: ["[data-chat-dock]"],
    overlapContainers: ["[data-chat-dock]"],
    minControls: 4,
    minOverlapPairs: 4,
  });
  await expectLayoutInvariants(page, {
    root: "[data-sidebar-root]",
    overflowContainers: ["[data-sidebar-root]"],
    overlapContainers: ["[data-sidebar-root]"],
    minControls: 8,
    minOverlapPairs: 8,
  });
});

test("D5 mobile deep-link geometry: the Agent session route and sidebar drawer pass overlap, clipping and overflow checks", async ({ openApp, page }) => {
  await openApp({ viewport: { width: 390, height: 844 }, path: `/s/${MACHINE.id}/${AGENT_ID}` });
  await page.getByText("Split panel active.", { exact: false }).first().waitFor({ state: "visible" });
  await expectLayoutInvariants(page, { minControls: 6 });
  await expectLayoutInvariants(page, {
    root: "[data-app-shell] > main header",
    overflowContainers: ["[data-app-shell] > main header"],
    overlapContainers: ["[data-app-shell] > main header"],
    minControls: 2,
  });
  await expectLayoutInvariants(page, {
    root: "[data-chat-dock]",
    overflowContainers: ["[data-chat-dock]"],
    overlapContainers: ["[data-chat-dock]"],
    minControls: 2,
  });
  const main = page.locator("[data-app-shell] > main").first();
  const toggle = main.locator("header").first().getByRole("button", { name: /^Sidebar/ }).first();
  await toggle.click();
  const drawer = page.locator('[data-sidebar-column][role="dialog"][aria-modal="true"]');
  await expect(drawer).toBeVisible();
  await settleAnimations(drawer);
  await expectLayoutInvariants(page, {
    root: '[data-sidebar-column][role="dialog"]',
    overflowContainers: ['[data-sidebar-column][role="dialog"]'],
    overlapContainers: ["[data-sidebar-root]"],
    minControls: 6,
    minOverlapPairs: 4,
  });
  await page.keyboard.press("Escape");
  await expect(drawer).toBeHidden();
  await expectLayoutInvariants(page, { minControls: 6 });
});

test("D5 desktop focus: the search modal cycles Tab and Shift+Tab with visible focus rings and restores focus on Escape", async ({ openApp, page }) => {
  await openApp({ viewport: { width: 1440, height: 900 } });
  const search = page.locator('button[aria-label="Search chats"]').first();
  await search.click();
  const dialog = page.getByRole("dialog", { name: "Search sessions" });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("button", { name: "Saved searches" })).toBeEnabled();
  await settleAnimations(dialog);
  const cycle = await expectTabCycle(page, { scope: '[role="dialog"]', minControls: 3 });
  expect(cycle.count, "search modal visible focusables").toBeGreaterThanOrEqual(3);
  expect(cycle.labels.length, "search modal focus labels").toBe(cycle.count);
  await expectEscapeRestoresFocus(page, { overlay: dialog, trigger: search });
});

test("D5 desktop approval surface: approval controls are keyboard reachable with focus rings, and Escape closes the panel back to its trigger", async ({ openApp, page }) => {
  await openApp({ viewport: { width: 1440, height: 900 }, api: approvalApi });
  await openSplitPanelAgent(page);
  const panel = page.locator("aside[data-side-panel]");
  await expect(panel).toBeVisible();
  await settleAnimations(panel);
  await expect(panel.locator("[data-pending-card]")).toHaveCount(1);
  await expect(panel.locator("[data-pending-card]").getByRole("button", { name: "Allow", exact: true })).toBeVisible();
  // The desktop split panel is a non-modal pane beside the conversation: Tab reaches its approval controls with a
  // visible focus ring, and may continue past its last control into the page.
  await expectTabReaches(page, ["aside[data-side-panel] [data-pending-card] button"], {
    startSelector: "aside[data-side-panel] [data-pending-card] button",
    steps: 24,
    requireFocusRing: true,
  });
  await panel.locator("[data-pending-card]").getByRole("button", { name: "Always allow", exact: true }).focus();
  await page.keyboard.press("Tab");
  const ring = await activeFocus(page, { root: "aside[data-side-panel]" });
  expect(ring.label, "keyboard focus lands on Allow").toBe("Allow");
  expect(ring.focusVisible, "keyboard-focused Allow has :focus-visible").toBe(true);
  expect(ring.focusRing, `Allow shows a focus ring (outline=${ring.outline}, box-shadow=${ring.boxShadow})`).toBe(true);
  // Escape on the panel header (outside the card's own Escape handling) closes the panel and restores the agent row.
  const trigger = page.locator(`[data-running-agent="${MACHINE.id}/${AGENT_ID}"]`);
  await panel.getByRole("button", { name: "Close panel" }).focus();
  await expectEscapeRestoresFocus(page, { overlay: panel, trigger });
});

test("D5 mobile drawer focus: the sidebar drawer cycles Tab and Shift+Tab with visible focus rings and restores focus on Escape", async ({ openApp, page }) => {
  await openApp({ viewport: { width: 390, height: 844 } });
  const main = page.locator("[data-app-shell] > main").first();
  const toggle = main.locator("header").first().getByRole("button", { name: /^Sidebar/ }).first();
  await toggle.click();
  const drawer = page.locator('[data-sidebar-column][role="dialog"][aria-modal="true"]');
  await expect(drawer).toBeVisible();
  await settleAnimations(drawer);
  await expect(main).toHaveJSProperty("inert", true);
  const cycle = await expectTabCycle(page, { scope: '[data-sidebar-column][role="dialog"]', minControls: 3 });
  expect(cycle.count, "mobile drawer visible focusables").toBeGreaterThanOrEqual(3);
  await expectEscapeRestoresFocus(page, { overlay: drawer, trigger: toggle });
  await expect(main).toHaveJSProperty("inert", false);
});

test("D5 mobile approval surface: Escape on the panel closes it and restores focus to the agent row", async ({ openApp, page }) => {
  await openApp({ viewport: { width: 390, height: 844 }, api: approvalApi });
  await openSplitPanelAgent(page);
  const panel = page.locator("aside[data-side-panel]");
  await expect(panel).toBeVisible();
  await settleAnimations(panel);
  await expect(panel.locator("[data-pending-card]")).toHaveCount(1);
  const trigger = page.locator(`[data-running-agent="${MACHINE.id}/${AGENT_ID}"]`);
  await panel.getByRole("button", { name: "Close panel" }).focus();
  await expectEscapeRestoresFocus(page, { overlay: panel, trigger });
});

test("D5 mobile approval surface: the side panel is a modal focus trap with full forward/reverse Tab cycles, focus rings and Escape focus restoration", async ({ openApp, page }) => {
  // docs/review/ux-invariants.md U6 layout/focus rules: on a narrow screen SidePanel.tsx renders the fixed overlay
  // as a modal dialog (role="dialog", aria-modal="true"), makes the page behind inert, moves focus to its first
  // visible control, keeps forward Tab and reverse Shift+Tab inside its full control cycle with visible focus rings,
  // recovers focus that escapes, and returns focus to the trigger on Escape.
  await openApp({ viewport: { width: 390, height: 844 }, api: approvalApi });
  await openSplitPanelAgent(page);
  const panel = page.locator("aside[data-side-panel]");
  await expect(panel).toBeVisible();
  expect(await panel.getAttribute("role"), "narrow overlay is role=dialog").toBe("dialog");
  expect(await panel.getAttribute("aria-modal"), "narrow overlay is aria-modal=true").toBe("true");
  await expect(page.locator("[data-app-shell] > main").first()).toHaveJSProperty("inert", true);
  await settleAnimations(panel);
  const initial = await expectModalInitialFocus(page, { scope: "aside[data-side-panel]" });
  expect(initial.present, "initial focus is on a real control inside the panel").toBe(true);
  expect(initial.inRoot, "initial focus is inside the approval panel").toBe(true);

  // Focus escaping to an outside body-level control is pulled back inside the modal.
  const escaped = await page.evaluate(() => {
    const probe = document.createElement("button");
    probe.id = "d5-sidepanel-focus-probe";
    probe.textContent = "Outside probe";
    document.body.append(probe);
    probe.focus();
    const inside = Boolean(document.activeElement && document.querySelector("aside[data-side-panel]")?.contains(document.activeElement));
    const activeLabel = (document.activeElement?.getAttribute("aria-label") || document.activeElement?.textContent || "").trim();
    probe.remove();
    return { inside, activeLabel };
  });
  expect(escaped.inside, `focus escaping outside the panel returns inside (found ${escaped.activeLabel})`).toBe(true);

  // Full closed cycles: forward Tab visits every visible focusable control and wraps from the last to the first;
  // reverse Shift+Tab visits them in reverse and wraps from the first to the last. Non-text controls show a visible ring.
  const cycle = await expectTabCycle(page, { scope: "aside[data-side-panel]", minControls: 2, requireFocusRing: true, focusRevealMs: 500 });
  expect(cycle.labels.length, "initial visible focusable controls inside the approval panel").toBeGreaterThanOrEqual(2);
  expect(cycle.count, "cycle visits at least every initially visible control").toBeGreaterThanOrEqual(cycle.labels.length);
  expect(cycle.steps.length, "forward and reverse cycle steps were exercised").toBeGreaterThanOrEqual(cycle.count * 2);

  const trigger = page.locator(`[data-running-agent="${MACHINE.id}/${AGENT_ID}"]`);
  await panel.getByRole("button", { name: "Close panel" }).focus();
  await expectEscapeRestoresFocus(page, { overlay: panel, trigger });
  await expect(page.locator("[data-app-shell] > main").first()).toHaveJSProperty("inert", false);
});

// ── R4: main-thread work stays bounded with chat size ─────────────────────────────────────────────────────────

function longConversation(turns: number): Record<string, unknown>[] {
  const items: Record<string, unknown>[] = [];
  for (let i = 1; i <= turns; i++) {
    items.push({ id: `u${i}#0`, seq: i * 2 - 1, role: "user", kind: "text", text: `Question ${i}: bounded main-thread check.`, ts: AT });
    items.push({
      id: `a${i}#0`, seq: i * 2, role: "assistant", kind: "text", ts: AT,
      text: `Answer ${i}:\n\nDetailed response block for the bounded main-thread check with enough words to give the row a real height.`,
    });
  }
  return items;
}

test("R4 a 400-turn chat keeps its mounted DOM bounded and its main-thread long tasks capped", async ({ openApp, page }, testInfo) => {
  test.setTimeout(60_000);
  const turns = 400;
  await page.addInitScript(() => {
    const w = window as unknown as { __longTasks: { start: number; duration: number }[] };
    w.__longTasks = [];
    try {
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries()) w.__longTasks.push({ start: entry.startTime, duration: entry.duration });
      }).observe({ type: "longtask", buffered: true });
    } catch {
      // longtask is available in Chromium; a host without it leaves the structural bound below as the hard check.
    }
  });
  await openApp({
    path: `/persona/${MAIN_ID}`,
    api: ({ path }) => path === `/sessions/${MACHINE.id}/${MAIN_ID}/items` ? { body: { items: longConversation(turns), has_more: false } } : undefined,
  });
  const scroller = page.locator("[data-chat-scroll]");
  await scroller.locator("[data-virtual-transcript]").first().waitFor({ state: "attached" });
  await expect(scroller.getByText("Question 400: bounded main-thread check.", { exact: true })).toBeVisible();
  await expect.poll(async () => scroller.locator("[data-virtual-row]").count()).toBeGreaterThan(0);
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  const initial = await page.evaluate(() => {
    const sc = document.querySelector<HTMLElement>("[data-chat-scroll]")!;
    return {
      rows: sc.querySelectorAll("[data-virtual-row]").length,
      segments: sc.querySelectorAll("section[data-segment]").length,
      nodes: document.querySelectorAll("*").length,
      longTasks: (window as unknown as { __longTasks: { start: number; duration: number }[] }).__longTasks.slice(),
      longTaskSupported: PerformanceObserver.supportedEntryTypes.includes("longtask"),
    };
  });
  expect(initial.rows, "the 400-turn chat mounts a bounded virtual window").toBeGreaterThan(0);
  expect(initial.rows).toBeLessThanOrEqual(16);
  expect(initial.segments, "mounted segments stay bounded").toBeLessThanOrEqual(20);
  expect(initial.nodes, "document DOM stays bounded regardless of 400-turn history").toBeLessThan(3500);
  const loadBlocking = initial.longTasks.reduce((sum, task) => sum + task.duration, 0);
  const loadMax = Math.max(0, ...initial.longTasks.map((task) => task.duration));
  // Reset the observer window before the scroll tour.
  await page.evaluate(() => { (window as unknown as { __longTasks: { start: number; duration: number }[] }).__longTasks = []; });
  const tour: { rows: number; gap: number }[] = [];
  for (const fraction of [1, 0.75, 0.5, 0.25, 1]) {
    await scroller.evaluate((el, value) => {
      const top = (el.scrollHeight - el.clientHeight) * value;
      el.dispatchEvent(new WheelEvent("wheel", { deltaY: top - el.scrollTop, bubbles: true }));
      el.scrollTop = top;
      el.dispatchEvent(new Event("scroll"));
    }, fraction);
    await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    tour.push(await scroller.evaluate((el) => ({
      rows: el.querySelectorAll("[data-virtual-row]").length,
      gap: el.scrollHeight - el.clientHeight - el.scrollTop,
    })));
  }
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  const scrollTasks = await page.evaluate(() => (window as unknown as { __longTasks: { start: number; duration: number }[] }).__longTasks.slice());
  const scrollBlocking = scrollTasks.reduce((sum, task) => sum + task.duration, 0);
  const scrollMax = Math.max(0, ...scrollTasks.map((task) => task.duration));
  for (const sample of tour) {
    expect(sample.rows, "row budget holds during the scroll tour").toBeLessThanOrEqual(16);
  }
  expect(tour.at(-1)!.gap, "the tour ends at the bottom").toBeLessThanOrEqual(2);
  // Generous caps under default parallel workers: work must stay bounded, not scale with the 400-turn history.
  expect(loadMax, "longest load task").toBeLessThan(1_500);
  expect(loadBlocking, "total load blocking time").toBeLessThan(5_000);
  expect(scrollMax, "longest scroll task").toBeLessThan(1_000);
  expect(scrollBlocking, "total scroll blocking time").toBeLessThan(3_000);
  testInfo.annotations.push({
    type: "r4-main-thread",
    description: JSON.stringify({
      turns, supported: initial.longTaskSupported, mountedRows: initial.rows, mountedSegments: initial.segments,
      domNodes: initial.nodes, loadMaxMs: Math.round(loadMax), loadBlockingMs: Math.round(loadBlocking),
      scrollMaxMs: Math.round(scrollMax), scrollBlockingMs: Math.round(scrollBlocking),
      tourRows: tour.map((sample) => sample.rows),
    }),
  });
});
