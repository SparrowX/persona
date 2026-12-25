// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";

const fileKey = "composer-files:synthetic-machine/synthetic-session";
const storedFile = [{
  id: "synthetic-file",
  name: "synthetic-report.pdf",
  size: 12,
  sent: 12,
  state: "ready",
  file: { kind: "file", path: "/synthetic/report.pdf", name: "synthetic-report.pdf", size: 12 },
}];

beforeEach(() => {
  vi.resetModules();
  localStorage.clear();
});

describe("composer file credential startup guard", () => {
  it("keeps stored file tiles when the saved token is published on a non-main conversation route", async () => {
    const api = await import("./api");
    api.setToken("synthetic-token");
    localStorage.setItem(fileKey, JSON.stringify(storedFile));

    const files = await import("./composer-file-drafts");
    expect(files.getComposerFiles("synthetic-machine/synthetic-session")).toHaveLength(1);
    expect(localStorage.getItem(fileKey)).not.toBeNull();

    api.setToken("");
    expect(files.getComposerFiles("synthetic-machine/synthetic-session")).toEqual([]);
    expect(localStorage.getItem(fileKey)).toBeNull();
  });

  it("does not mistake the first empty-token publication in cookie authentication for a sign-out", async () => {
    const api = await import("./api");
    expect(api.getToken()).toBe("");
    localStorage.setItem(fileKey, JSON.stringify(storedFile));

    const files = await import("./composer-file-drafts");
    api.credentialOwner(); // the first owner publication, with no bearer token
    expect(files.getComposerFiles("synthetic-machine/synthetic-session")).toHaveLength(1);
    expect(localStorage.getItem(fileKey)).not.toBeNull();
  });
});
