// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import type { Session, UndeliveredMessage } from "../../lib/types";
import { followUpDeliveryMode } from "./follow-up-delivery";

const expired: UndeliveredMessage = {
  id: "old", text: "Earlier message", at: "2026-11-27T12:00:00Z", state: "failed", reason: "receipt_expired",
};
const row: Session = {
  machine_id: "hub", session_id: "chat", title: "Conversation", cwd: "", status: "idle", state: "needs_you",
  undelivered: [expired],
};
const options = { assistant: true, interject: false, backgroundEnded: false, heldBackground: false, cardWaits: false };

describe("follow-ups after delivery confirmation expires", () => {
  it("offers normal sending with either an idle row or an attention flag for expired history alone", () => {
    expect(followUpDeliveryMode({ ...row, state: "idle" }, options)).toBe("send");
    expect(followUpDeliveryMode(row, options)).toBe("send");
    expect(followUpDeliveryMode({ ...row, view: { phase: "needs_you", rank: 11 }, undelivered: [
      expired, { ...expired, id: "another" },
    ] }, options)).toBe("send");
  });

  it.each<[string, Partial<Session>]>([
    ["a real turn", { status: "working", state: "working" }],
    ["a terminal prompt", { status: "blocked", view: { phase: "needs_you", reason: { kind: "terminal_dialog" }, rank: 11 } }],
    ["a pending card", { view: { phase: "needs_you", reason: { kind: "cards", n: 1 }, rank: 10 } }],
    ["an interaction", { pending_interactions: 1 }],
    ["compaction", { compaction: { state: "running", started_at: expired.at } }],
    ["a switch", { pending_switch: { launcher: "other" } }],
    ["a queued message", { queued: ["Another message"] }],
    ["a pending receipt", { undelivered: [expired, { ...expired, id: "new", state: "waiting", reason: "awaiting_receipt" }] }],
    ["an unrelated failure", { undelivered: [{ ...expired, reason: undefined }] }],
    ["an unexplained attention flag", { undelivered: [] }],
  ])("keeps queue mode for %s", (_reason, patch) => {
    expect(followUpDeliveryMode({ ...row, ...patch }, options)).toBe("queue");
  });

  it("respects active waits that the chat supplies separately", () => {
    expect(followUpDeliveryMode(row, { ...options, cardWaits: true })).toBe("queue");
    expect(followUpDeliveryMode(row, { ...options, heldBackground: true })).toBe("queue");
  });
});
