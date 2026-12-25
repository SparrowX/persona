import { afterEach, describe, expect, it, vi } from "vitest";
import en from "../src/i18n/locales/en/public-review.json";
import ja from "../src/i18n/locales/ja/public-review.json";
import zh from "../src/i18n/locales/zh-Hans/public-review.json";
import { isCommentForm, MAX_COMMENT_CHARS, ReviewViewerController, sendErrorText } from "./viewer";

// A comment or a name that fails to send leaves the document on the page and says why beside the form (#40571).

function jsonResponse(status: number, body: unknown) {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

const review = { id: "r1", title: "Doc", markdown: "# Doc\n\nText.", locked: false, expires_at: null, created_at: "2026-12-11T00:00:00Z", assets: [] };
const earlier = { id: "c0", parent_id: null, section_key: "sec-1", author_name: "Ann", body: "Earlier", is_mine: false, created_at: "2026-12-11T01:00:00Z" };
const mine = (id: string, parent: string | null, body: string) => ({ id, parent_id: parent, section_key: "sec-1", author_name: "Dee", body, is_mine: true, created_at: "2026-12-11T02:00:00Z" });
const opened = (named: boolean, ...more: unknown[]) => jsonResponse(200, {
  status: "active", requires_passcode: false, unlocked: true, review, comments: [earlier, ...more],
  viewer: named ? { display_name: "Dee", has_name: true } : { display_name: "", has_name: false },
});
const posted = (id: string, parent: string | null) => jsonResponse(201, { comment: mine(id, parent, "Looks good"), viewer: { display_name: "Dee", has_name: true } });
const method = (call: Parameters<typeof fetch>) => call[1]?.method ?? "GET";

/** The `client_id` of each comment sent, in order. */
const clientIds = (calls: Parameters<typeof fetch>[]) => calls
  .filter((call) => String(call[0]).endsWith("/comments"))
  .map((call) => (JSON.parse(String(call[1]?.body)) as { client_id?: string }).client_id);

/** A controller on an open review, with what the hub answers next. */
async function open(named: boolean, ...next: (Response | Error)[]) {
  const fetchMock = vi.fn<typeof fetch>().mockResolvedValueOnce(opened(named));
  for (const answer of next) {
    if (answer instanceof Error) fetchMock.mockRejectedValueOnce(answer);
    else fetchMock.mockResolvedValueOnce(answer);
  }
  vi.stubGlobal("fetch", fetchMock);
  const ctrl = new ReviewViewerController("tok12345678901234567890", () => {});
  await ctrl.load();
  expect(ctrl.state.phase).toBe("ready");
  return { ctrl, fetchMock };
}

describe("a comment that fails to send on the shared review page", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("keeps the document, the comments and the text when the connection is lost, and sends on the next try", async () => {
    const { ctrl, fetchMock } = await open(true, new TypeError("Failed to fetch"), posted("c1", null));
    ctrl.selectSection("sec-1");
    ctrl.setDraftBody(null, "Looks good");

    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.review?.id).toBe("r1");
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0"]);
    expect(ctrl.state.activeSection).toBe("sec-1");
    expect(ctrl.state.draftCommentBody).toBe("Looks good");
    expect(ctrl.state.busy).toBe(false);
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_unconfirmed");

    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(ctrl.state.errorCode).toBe("");
    expect(ctrl.state.errorAt).toBeNull();
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "c1"]);
    expect(ctrl.state.draftCommentBody).toBe("");
    expect(fetchMock.mock.calls.map(method)).toEqual(["GET", "POST", "POST"]);
  });

  it("names a comment the same on every try until it is stored, so the hub can tell a retry", async () => {
    const { ctrl, fetchMock } = await open(true, new TypeError("Failed to fetch"), jsonResponse(429, { code: "rate_limited" }), jsonResponse(503, { code: "unavailable" }), posted("c1", null), posted("c2", null));
    for (const body of [" Looks good ", "Looks good", "Looks good"]) expect(await ctrl.submitComment("sec-1", body, null)).toBe(false);
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    // stored: the same words again are a new comment
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    const ids = clientIds(fetchMock.mock.calls);
    expect(ids[0]).toMatch(/^[0-9a-f]{32}$/);
    expect(new Set(ids.slice(0, 4)).size).toBe(1);
    expect(ids[4]).not.toBe(ids[0]);
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "c1", "c2"]);
  });

  it("sends the comment without its ID to a hub that does not know the field yet", async () => {
    const { ctrl, fetchMock } = await open(true, jsonResponse(400, { code: "invalid_request" }), posted("c1", null));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(ctrl.state.errorCode).toBe("");
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "c1"]);
    const [withId, without] = fetchMock.mock.calls.slice(1).map((call) => JSON.parse(String(call[1]?.body)) as Record<string, unknown>);
    const { client_id, ...rest } = withId;
    expect(client_id).toMatch(/^[0-9a-f]{32}$/);
    expect(without).toEqual(rest);
  });

  it("sends a comment refused for another reason only once", async () => {
    const { ctrl, fetchMock } = await open(true, jsonResponse(400, { code: "invalid_comment" }), jsonResponse(409, { code: "client_id_reused" }));
    for (let i = 0; i < 2; i++) expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(fetchMock.mock.calls.map(method)).toEqual(["GET", "POST", "POST"]);
  });

  it("tries a refused request without its ID once, then says it failed", async () => {
    const { ctrl, fetchMock } = await open(true, jsonResponse(400, { code: "invalid_request" }), jsonResponse(400, { code: "invalid_request" }));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_failed");
    expect(fetchMock.mock.calls.map(method)).toEqual(["GET", "POST", "POST"]);
  });

  it("does not take the same words sent from another tab for the comment that got lost", async () => {
    const { ctrl, fetchMock } = await open(true, new TypeError("Failed to fetch"), opened(true, mine("tab2", null, "Looks good")), posted("c1", null));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    await ctrl.load();
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(fetchMock.mock.calls.map(method)).toEqual(["GET", "POST", "GET", "POST"]);
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "tab2", "c1"]);
  });

  it("shows a comment once when the page had already loaded the one a retry is answered with", async () => {
    const { ctrl } = await open(true, new TypeError("Failed to fetch"), opened(true, mine("c1", null, "Looks good")), posted("c1", null));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    await ctrl.load();
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "c1"]);
  });

  it("sends a different text after a lost answer as another comment", async () => {
    const { ctrl, fetchMock } = await open(true, new TypeError("Failed to fetch"), posted("c2", null));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(await ctrl.submitComment("sec-1", "Looks good to me", null)).toBe(true);
    expect(new Set(clientIds(fetchMock.mock.calls)).size).toBe(2);
  });

  it("sends again when the quoted words changed after a lost answer", async () => {
    const { ctrl, fetchMock } = await open(true, new TypeError("Failed to fetch"), posted("c2", null));
    ctrl.setQuoteSelection({ sectionKey: "sec-1", text: "Text" });
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    ctrl.clearQuoteSelection();
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(new Set(clientIds(fetchMock.mock.calls)).size).toBe(2);
  });

  it("sends again for the same words quoted at another place", async () => {
    const { ctrl, fetchMock } = await open(true, new TypeError("Failed to fetch"), posted("c2", null));
    ctrl.setQuoteSelection({ sectionKey: "sec-1", text: "Text", start: 7, end: 11 });
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    ctrl.setQuoteSelection({ sectionKey: "sec-1", text: "Text", start: 40, end: 44 });
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(new Set(clientIds(fetchMock.mock.calls)).size).toBe(2);
  });

  it("remembers each comment that got no answer", async () => {
    const { ctrl, fetchMock } = await open(true, new TypeError("Failed to fetch"), new TypeError("Failed to fetch"), posted("c1", null));
    expect(await ctrl.submitComment("sec-1", "First", null)).toBe(false);
    expect(await ctrl.submitComment("sec-1", "Second", null)).toBe(false);
    expect(await ctrl.submitComment("sec-1", "First", null)).toBe(true);
    const ids = clientIds(fetchMock.mock.calls);
    expect(ids[2]).toBe(ids[0]);
    expect(ids[1]).not.toBe(ids[0]);
  });

  it("shows a failure only under the form that was sent", async () => {
    const { ctrl } = await open(true, jsonResponse(503, { code: "unavailable" }));
    ctrl.selectSection("sec-1");
    const sending = ctrl.submitComment("sec-1", "Looks good", null);
    ctrl.selectSection("sec-2"); // the reader moves on before the answer is in
    expect(await sending).toBe(false);
    expect(isCommentForm(ctrl.state.errorAt, "sec-2", null)).toBe(false);
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", "c0")).toBe(false);
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    expect(ctrl.state.errorAt?.form).toBe("comment");

    // opening the name popover neither takes the note over nor clears it
    const seq = ctrl.state.errorSeq;
    ctrl.openNicknameModal();
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    ctrl.closeNicknameModal();
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_failed");
    expect(ctrl.state.errorSeq).toBe(seq);
  });

  it("keeps a reply's late failure for when its form is opened again", async () => {
    const { ctrl } = await open(true, jsonResponse(503, { code: "unavailable" }));
    ctrl.selectSection("sec-1");
    ctrl.setReplyTo("c0");
    const sending = ctrl.submitComment("sec-1", "Agreed", "c0");
    ctrl.selectSection("sec-2");
    expect(await sending).toBe(false);
    ctrl.selectSection("sec-1");
    ctrl.setReplyTo("c0");
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", "c0")).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_failed");
    ctrl.setReplyTo(null);
    expect(ctrl.state.errorAt).toBeNull();
  });

  it("keeps a new comment's late failure behind an open reply until its own form is back", async () => {
    const { ctrl } = await open(true, jsonResponse(503, { code: "unavailable" }));
    ctrl.selectSection("sec-1");
    const sending = ctrl.submitComment("sec-1", "Looks good", null);
    ctrl.setReplyTo("c0");
    expect(await sending).toBe(false);
    ctrl.setReplyTo(null); // cancelling the reply brings the new comment's form back
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_failed");
    ctrl.setReplyTo("c0"); // seen now: it goes with its form
    expect(ctrl.state.errorAt).toBeNull();
  });

  it("keeps a late failure while the reader moves between other paragraphs", async () => {
    const { ctrl } = await open(true, jsonResponse(503, { code: "unavailable" }));
    ctrl.selectSection("sec-1");
    const sending = ctrl.submitComment("sec-1", "Looks good", null);
    ctrl.selectSection("sec-2");
    expect(await sending).toBe(false);
    ctrl.selectSection("sec-3");
    ctrl.selectSection(null);
    ctrl.selectSection("sec-1");
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    ctrl.selectSection(null);
    expect(ctrl.state.errorAt).toBeNull();
  });

  it("keeps an unseen failure when another form sends", async () => {
    const { ctrl } = await open(true, jsonResponse(503, { code: "unavailable" }), posted("c1", "c0"));
    ctrl.selectSection("sec-1");
    const sending = ctrl.submitComment("sec-1", "Looks good", null);
    ctrl.setReplyTo("c0");
    expect(await sending).toBe(false);
    expect(await ctrl.submitComment("sec-1", "Agreed", "c0")).toBe(true);
    expect(ctrl.state.replyToId).toBeNull();
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_failed");
  });

  it("drops a note when the reader leaves its paragraph", async () => {
    const { ctrl } = await open(true, jsonResponse(503, { code: "unavailable" }));
    ctrl.selectSection("sec-1");
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    // coming back to the paragraph still finds the note; leaving it takes the note away
    ctrl.selectSection("sec-1");
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    ctrl.selectSection("sec-2");
    expect(ctrl.state.errorAt).toBeNull();
    expect(ctrl.state.errorCode).toBe("");
  });

  it("keeps a reply open with its text when the hub says there were too many attempts", async () => {
    const { ctrl } = await open(true, jsonResponse(429, { code: "rate_limited" }));
    ctrl.selectSection("sec-1");
    ctrl.setReplyTo("c0");
    ctrl.setDraftBody("c0", "Agreed");

    expect(await ctrl.submitComment("sec-1", "Agreed", "c0")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.replyToId).toBe("c0");
    expect(ctrl.state.draftReplyBody).toBe("Agreed");
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", "c0")).toBe(true);
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(false);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("rate_limited");

    // leaving the reply takes its note with it
    ctrl.setReplyTo(null);
    expect(ctrl.state.errorCode).toBe("");
    expect(ctrl.state.errorAt).toBeNull();
  });

  it.each([
    [500, "internal", "comment_failed"],
    [503, "unavailable", "comment_failed"],
    [400, "invalid_comment", "comment_invalid"],
    [400, "invalid_parent", "comment_failed"],
    [400, "invalid_quote", "comment_failed"],
  ] as const)("stays on the document after a %i %s", async (status, code, text) => {
    const { ctrl } = await open(true, jsonResponse(status, { code }));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.review).not.toBeNull();
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe(text);
  });

  it.each([
    [410, "expired", "expired"],
    [410, "revoked", "revoked"],
    [404, "not_found", "unavailable"],
    [403, "passcode_required", "error"], // Retry loads the link again, which asks for the passcode
    [403, "invite_revoked", "error"],
  ] as const)("still leaves the document for a link that answers %i %s", async (status, code, phase) => {
    const { ctrl } = await open(true, jsonResponse(status, { code }));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(ctrl.state.phase).toBe(phase);
  });

  it("still marks a review locked by its owner, with no note of its own", async () => {
    const { ctrl } = await open(true, jsonResponse(423, { code: "locked" }));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.review?.locked).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("");
    expect(ctrl.state.errorAt).toBeNull();
  });

  it("marks the review locked when the first comment's name is saved and the comment is refused", async () => {
    const { ctrl } = await open(false, jsonResponse(200, { viewer: { display_name: "Dee", has_name: true } }), jsonResponse(423, { code: "locked" }));
    expect(await ctrl.submitComment("sec-1", "Looks good", null, "Dee")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.review?.locked).toBe(true);
    expect(ctrl.state.errorAt).toBeNull();
  });
});

describe("a name that fails to save on the shared review page", () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("keeps the popover open on the document, and closing it clears the note", async () => {
    const { ctrl } = await open(true, new TypeError("Failed to fetch"));
    ctrl.openNicknameModal();
    expect(await ctrl.saveNickname("Dee Dee")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.nicknamePrompt.open).toBe(true);
    expect(ctrl.state.viewer.display_name).toBe("Dee");
    expect(ctrl.state.errorAt).toEqual({ form: "name" });
    expect(sendErrorText(ctrl.state.errorCode, "name")).toBe("name_failed");

    ctrl.closeNicknameModal();
    expect(ctrl.state.errorCode).toBe("");
    expect(ctrl.state.errorAt).toBeNull();
  });

  it("says a refused name cannot be used", async () => {
    const { ctrl } = await open(true, jsonResponse(400, { code: "invalid_display_name" }));
    ctrl.openNicknameModal();
    expect(await ctrl.saveNickname("\u0000")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(sendErrorText(ctrl.state.errorCode, "name")).toBe("name_invalid");
  });

  it("tells a refused name beside the first comment when it was typed there", async () => {
    const { ctrl } = await open(false, jsonResponse(400, { code: "invalid_display_name" }));
    ctrl.setDraftBody(null, "Looks good");
    expect(await ctrl.submitComment("sec-1", "Looks good", null, "\u0000")).toBe(false);
    expect(ctrl.state.nicknamePrompt.open).toBe(false);
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("name_invalid");
    expect(ctrl.state.draftCommentBody).toBe("Looks good");
  });

  it("says the name was not saved when a first comment's name is lost on the way, not that the comment may have arrived", async () => {
    const { ctrl, fetchMock } = await open(false, new TypeError("Failed to fetch"));
    ctrl.setDraftBody(null, "Looks good");
    expect(await ctrl.submitComment("sec-1", "Looks good", null, "Dee")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("name_failed");
    expect(ctrl.state.draftCommentBody).toBe("Looks good");
    expect(fetchMock).toHaveBeenCalledTimes(2); // the page, the name: no comment was sent
  });

  it("cannot be cancelled once the name is on its way, so the waiting comment is not sent behind a closed popover", async () => {
    const { ctrl } = await open(false, jsonResponse(200, { viewer: { display_name: "Dee", has_name: true } }), posted("c1", null));
    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(false); // no name yet: the popover asks
    expect(ctrl.state.nicknamePrompt.open).toBe(true);
    const saving = ctrl.saveNickname("Dee");
    ctrl.closeNicknameModal();
    expect(ctrl.state.nicknamePrompt.open).toBe(true);
    expect(await saving).toBe(true);
    expect(ctrl.state.nicknamePrompt.open).toBe(false);
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "c1"]);
  });

  it("keeps a first comment's text when the name typed beside it is saved but the comment is not", async () => {
    const { ctrl } = await open(false, jsonResponse(200, { viewer: { display_name: "Dee", has_name: true } }), jsonResponse(503, { code: "unavailable" }), posted("c1", null));
    ctrl.setDraftBody(null, "Looks good");
    expect(await ctrl.submitComment("sec-1", "Looks good", null, "Dee")).toBe(false);
    expect(ctrl.state.phase).toBe("ready");
    expect(ctrl.state.viewer.has_name).toBe(true);
    expect(ctrl.state.nicknamePrompt.open).toBe(false);
    expect(ctrl.state.draftCommentBody).toBe("Looks good");
    expect(isCommentForm(ctrl.state.errorAt, "sec-1", null)).toBe(true);
    expect(sendErrorText(ctrl.state.errorCode, "comment")).toBe("comment_failed");

    expect(await ctrl.submitComment("sec-1", "Looks good", null)).toBe(true);
    expect(ctrl.state.comments.map((c) => c.id)).toEqual(["c0", "c1"]);
  });
});

describe("what a failed send says", () => {
  it("names the reason for each form", () => {
    expect(sendErrorText("", "comment")).toBe("");
    expect(sendErrorText("locked", "comment")).toBe("");
    expect(sendErrorText("network_error", "comment")).toBe("comment_unconfirmed");
    expect(sendErrorText("invalid_response", "comment")).toBe("comment_unconfirmed");
    expect(sendErrorText("unavailable", "comment")).toBe("comment_failed");
    expect(sendErrorText("network_error", "name")).toBe("name_failed");
    expect(sendErrorText("rate_limited", "comment")).toBe("rate_limited");
    expect(sendErrorText("rate_limited", "name")).toBe("rate_limited");
    expect(sendErrorText("display_name_required", "comment")).toBe("name_required");
    expect(sendErrorText("invalid_display_name", "comment")).toBe("name_invalid");
    expect(sendErrorText("invalid_display_name", "name")).toBe("name_invalid");
    expect(sendErrorText("invalid_comment", "comment")).toBe("comment_invalid");
  });

  it("has its words in English, Chinese and Japanese", () => {
    for (const key of ["comment_failed", "comment_unconfirmed", "comment_invalid", "name_failed", "name_invalid", "name_required", "rate_limited"] as const) {
      for (const words of [en, zh, ja]) expect(words[key], key).toBeTruthy();
    }
    for (const words of [en, zh, ja]) expect(words.comment_invalid).toContain("{max}");
    expect(MAX_COMMENT_CHARS).toBe(4000);
  });
});
