// A request Orca 1.4.321+ takes the answer to only in its own apps (#41220): a card to read on web.
// Checks three real shapes (a long plan, several questions, a command) across light/dark themes and desktop/phone
// widths: readable content, working Details, one clear line on where to answer, Stop button, no answer controls, no
// pairing hint, and zero horizontal overflow. Set ORCA_CARD_SHOTS=<dir> to save screenshots for visual review.
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { AGENT_ID, AGENT_SESSION, AT, expect, MACHINE, MAIN_SESSION, test } from "./fixtures/mock-hub";

const shots = process.env.ORCA_CARD_SHOTS;
if (shots) mkdirSync(shots, { recursive: true });

const BASE_CARD = {
  machine_id: MACHINE.id,
  session_id: AGENT_ID,
  agent: "claude",
  created_at: AT,
  terminal_only: true,
  answer_in: "orca",
  card: { card_class: "answer" },
};

const LONG_PLAN = `# Migrate job queue to worker leases

## 1. Schema and lease table
- Add \`worker_leases\` table with \`job_id\`, \`holder_id\`, \`expires_at\`, and \`fencing_token\`.
- Backfill active jobs in batches of 500 rows inside \`migrateLeases\`, keeping read replicas under 50 ms lag.
- Retain the old \`claimed_at\` column for one release so rolling upgrades stay compatible.

## 2. Heartbeat and recovery loop
- Renew active leases every 15 seconds with a 45-second TTL and jittered backoff on transient DB timeouts.
- Reclaim expired leases via \`SELECT ... FOR UPDATE SKIP LOCKED\` so stalled workers never block healthy queues.
- Emit structured counters for renewals, expirations, and fencing mismatches.

## 3. Verification and rollout
- Add property tests covering clock skew, duplicate renewals, and mid-flight worker restarts.
- Run \`go test -race ./internal/queue/...\` and verify zero duplicate deliveries under simulated crashes.
- Enable lease mode behind \`queue.leases_enabled\` in staging for 24 hours before flipping default on.`;

const SEVERAL_QUESTIONS = [
  "1. Which cache backend should the worker use?",
  "• Redis — shared across replicas with TTL eviction",
  "• SQLite — local disk file, zero extra services",
  "• In-memory — fastest for single-node setups",
  "",
  "2. How should schema migrations run on deploy?",
  "• Automatic on startup — apply pending migrations before serving traffic",
  "• Manual CLI step — run migrate separately in the release pipeline",
  "",
  "3. Keep verbose request logging in staging?",
  "• Yes, for 24 hours — helps verify latency headers",
  "• No, errors only — keeps log volume small",
].join("\n");

const COMMAND_TEXT = [
  "rsync -av --delete --exclude '.git' ./dist/ /srv/app/releases/2026-12-25/",
  "ln -sfn /srv/app/releases/2026-12-25 /srv/app/current",
  "systemctl reload app-worker",
].join(" && \\\n  ");

const SCENARIOS = {
  plan: {
    card: { ...BASE_CARD, id: "orca_read_plan", kind: "plan", plan: LONG_PLAN },
    items: [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "Draft a plan to move the background job queue to worker leases with safe failover.", ts: AT },
      { id: "a1", seq: 2, role: "assistant", kind: "text", text: "I inspected the queue worker and drafted a three-phase migration plan ready for your review.", ts: AT },
    ],
    mustContain: ["Migrate job queue to worker leases"],
    hasDetails: true,
    detailsText: "Enable lease mode behind",
  },
  questions: {
    card: {
      ...BASE_CARD,
      id: "orca_read_questions",
      kind: "question",
      questions: [{ question: SEVERAL_QUESTIONS, options: [] }],
    },
    items: [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "Set up the staging deployment configuration for the new worker service.", ts: AT },
      { id: "a1", seq: 2, role: "assistant", kind: "text", text: "Before writing the config files, I need three quick decisions from you.", ts: AT },
    ],
    mustContain: [
      "1. Which cache backend should the worker use?",
      "Redis",
    ],
    hasDetails: true,
    detailsText: "3. Keep verbose request logging in staging?",
  },
  command: {
    card: {
      ...BASE_CARD,
      id: "orca_read_command",
      kind: "permission",
      tool_name: "Bash",
      tool_input: {
        command: COMMAND_TEXT,
        description: "Sync the release bundle to staging and reload the worker",
      },
      summary: "Sync the release bundle to staging and reload the worker",
    },
    items: [
      { id: "u1", seq: 1, role: "user", kind: "text", text: "Deploy the compiled staging bundle and reload the worker process.", ts: AT },
      { id: "a1", seq: 2, role: "assistant", kind: "text", text: "The build finished cleanly. I need permission to run the deploy command.", ts: AT },
    ],
    mustContain: ["rsync -av --delete"],
    hasDetails: true,
    detailsText: "systemctl reload app-worker",
  },
} as const;

for (const theme of ["light", "dark"] as const) {
  for (const [sizeName, viewport] of [["desktop", { width: 1280, height: 860 }], ["phone", { width: 390, height: 844 }]] as const) {
    for (const [kind, scenario] of Object.entries(SCENARIOS)) {
      test(`card to read (${kind}) renders cleanly in ${theme} on ${sizeName}`, async ({ openApp }) => {
        const session = {
          ...AGENT_SESSION,
          title: "Staging worker migration",
          name: "Staging worker migration",
          state: "needs_you",
          status: "blocked",
          source_kind: "runtime",
          pending_interactions: 1,
          capabilities: { read: true, send: true, interrupt: true, approve: false },
        };
        const page = await openApp({
          path: `/s/${MACHINE.id}/${AGENT_ID}`,
          theme,
          viewport,
          api: ({ path }) => {
            if (path === "/interactions") return { body: { interactions: [scenario.card] } };
            if (path === "/sessions") return { body: { sessions: [MAIN_SESSION, session] } };
            if (path === `/sessions/${MACHINE.id}/${AGENT_ID}`) return { body: { session } };
            if (path === `/sessions/${MACHINE.id}/${AGENT_ID}/items`) return { body: { items: scenario.items, has_more: false } };
            return undefined;
          },
        });

        const card = page.locator("[data-pending-card]");
        await expect(card).toBeVisible();
        const footerLine = card.locator('[data-card-to-read="orca"]');
        await expect(footerLine).toBeVisible();
        await expect(footerLine).toContainText("Orca");
        // No hint at pairing, no disabled fieldset, no answer controls.
        const text = await card.innerText();
        expect(text.toLowerCase()).not.toContain("pair");
        await expect(page.locator("fieldset[disabled]")).toHaveCount(0);
        await expect(card.locator("[data-permission-action], [data-plan-mode], [data-tap-answer]")).toHaveCount(0);
        await expect(card.getByRole("button", { name: "Stop" })).toBeVisible();
        for (const snippet of scenario.mustContain) {
          await expect(card).toContainText(snippet);
        }

        // Wait briefly for card animation to settle before measuring & capturing.
        await page.waitForTimeout(250);

        // No horizontal clipping/overflow on the card itself.
        const overflow = await card.evaluate((el) => el.scrollWidth - el.clientWidth);
        expect(overflow).toBeLessThanOrEqual(1);

        if (shots) {
          await page.screenshot({ path: join(shots, `${kind}-${sizeName}-${theme}.png`) });
        }

        // Verify Details opens the full unwrapped text (side panel on desktop, bottom sheet on phone).
        if (scenario.hasDetails) {
          const detailsBtn = card.getByRole("button", { name: /Details/i }).first();
          if (await detailsBtn.isVisible()) {
            await detailsBtn.click();
            const detailsBody = page.locator("[data-card-details]").first();
            await expect(detailsBody).toBeVisible();
            await expect(detailsBody).toContainText(scenario.detailsText);
            if (shots && kind === "plan" && sizeName === "desktop") {
              await page.waitForTimeout(200);
              await page.screenshot({ path: join(shots, `plan-details-${sizeName}-${theme}.png`) });
            }
          }
        }
      });
    }
  }
}
