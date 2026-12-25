import { describe, expect, it } from "vitest";
import { adminCatalog } from "../admin/catalog";
import { byLanguage, initI18n, t, type CatalogModule, type Lang } from "./index";

// Counts that can be one and used to have a single English form, so one read "1 replies", "1 items" (#40543).
// key → [vars besides count, the English text for one, the English text for two]
const COUNTS: Record<string, [Record<string, string>, string, string]> = {
  "messages.thread_replies": [{}, "1 reply", "2 replies"],
  "agent-sharing.selected": [{}, "1 message shared", "2 messages shared"],
  "agent-sharing.summary_messages": [{}, "1 message", "2 messages"],
  "agent-sharing.selected_now": [{}, "1 message selected", "2 messages selected"],
  "admin-pages-sharing.share_selected_count": [{}, "1 message", "2 messages"],
  "admin-pages-sharing.confirm_summary": [{ source: "chat" }, "Source: chat · 1 message", "Source: chat · 2 messages"],
  "assistant-decisionrow.detail_items": [{}, "1 item", "2 items"],
  "chat-sessioninsights.inspector_order_count": [{}, "1 item", "2 items"],
  "lib-todo-tree.spawned_agents": [{}, "1 agent it spawned", "2 agents it spawned"],
  "machines.res_cores": [{}, "1 core", "2 cores"],
  "rewind.done_checkpoint": [{}, "Conversation rewound; 1 file restored", "Conversation rewound; 2 files restored"],
  "role-pipeline.pulse": [{}, "1 pipeline", "2 pipelines"],
  "role-pipeline.stages_summary": [{ chain: "plan" }, "1 stage · plan", "2 stages · plan"],
  "settings.revoked_other_browsers_toast": [{}, "Revoked 1 browser", "Revoked 2 browsers"],
  "ui-modelpanel.model_count": [{}, "1 model", "2 models"],
  "settings-inbox-automation.pipe_count_rules": [{}, "1 rule", "2 rules"],
  "settings-inbox-automation.pipe_4_sub_errors": [{}, "1 anomalous run escalated", "2 anomalous runs escalated"],
  "machines-storage.git_confirm_action": [{ size: "3 MB" }, "Remove 1 item (3 MB)", "Remove 2 items (3 MB)"],
  "machines-storage.git_summary_checkouts_note": [{}, "1 entry · excludes Git object stores", "2 entries · excludes Git object stores"],
  "machines-storage.git_summary_stores_note": [{}, "1 store · shared counted once", "2 stores · shared counted once"],
  "machines-storage.git_summary_mirrors_note": [{}, "1 mirror · local bare caches", "2 mirrors · local bare caches"],
  "settings-ui-layout.transfer_import_summary_batches": [{}, "1 batch", "2 batches"],
  "paged-agents.earlier_hint": [{ window: "7 days" }, "1 session last active before this window (7 days)", "2 sessions last active before this window (7 days)"],
  "settings-v2.cap_inspect_files_total": [{ size: "3 KB" }, "1 file · 3 KB", "2 files · 3 KB"],
  "task-story-diagram.toggle_workers": [{}, "Show or hide 1 worker", "Show or hide 2 workers"],
};

const moduleCatalogs = byLanguage(import.meta.glob<CatalogModule>("./locales/*/_meta.json", { query: "?catalog=modules" }));
const use = (lang: Lang) => initI18n(lang, adminCatalog, moduleCatalogs);

describe("counts of one", () => {
  it("are worded in the singular in English, and in the plural for none and several", async () => {
    await use("en");
    for (const [key, [vars, one, two]] of Object.entries(COUNTS)) {
      expect(t(key, { ...vars, count: 1 }), key).toBe(one);
      expect(t(key, { ...vars, count: 2 }), key).toBe(two);
      expect(t(key, { ...vars, count: 0 }), key).toBe(two.replace("2", "0"));
    }
  });

  it.each(["zh-Hans", "ja"] as const)("keep one wording in %s, with the number in it", async (lang) => {
    await use(lang);
    for (const [key, [vars]] of Object.entries(COUNTS)) {
      const one = t(key, { ...vars, count: 1 });
      expect(one, key).not.toBe(key);
      expect(one, key).toContain("1");
      expect(t(key, { ...vars, count: 2 }), key).toBe(one.replace("1", "2"));
    }
  });
});
