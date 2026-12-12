import { afterEach, describe, expect, it, vi } from "vitest";
import {
  addAgyProfile,
  crossAccount,
  deleteAgyProfile,
  isValidAgyProfileID,
  isValidAgyProfileName,
  loadAgyProfiles,
  patchAgyProfile,
} from "./agy-profiles";

const api = vi.hoisted(() => vi.fn());
vi.mock("./api", () => ({ api, enc: (v: string) => encodeURIComponent(v) }));

describe("agy-profiles client", () => {
  afterEach(() => vi.clearAllMocks());

  it("GET hits /machines/{mid}/agy-profiles (api.ts prepends /api/v1)", async () => {
    api.mockResolvedValue({ profiles: [], pool_mode: "explicit" });
    await loadAgyProfiles("m1");
    expect(api).toHaveBeenCalledWith("/machines/m1/agy-profiles", expect.objectContaining({ signal: undefined }));
  });

  it("POST adds, PATCH changes, DELETE with ?id=", async () => {
    api.mockResolvedValue({ profiles: [{ id: "w" }] });
    await addAgyProfile("m1", { id: "w", display_name: "Work" });
    expect(api).toHaveBeenCalledWith("/machines/m1/agy-profiles", { method: "POST", json: { id: "w", display_name: "Work" } });

    api.mockResolvedValue({ profiles: [{ id: "w", enabled: false }] });
    await patchAgyProfile("m1", { id: "w", enabled: false });
    expect(api).toHaveBeenLastCalledWith("/machines/m1/agy-profiles", { method: "PATCH", json: { id: "w", enabled: false } });

    api.mockResolvedValue({ profiles: [] });
    await deleteAgyProfile("m1", "w");
    expect(api).toHaveBeenLastCalledWith("/machines/m1/agy-profiles?id=w", { method: "DELETE" });
  });
});

describe("agy-profiles validation", () => {
  it("accepts lowercase letters, digits, _ and -, rejects reserved ids", () => {
    expect(isValidAgyProfileID("work")).toBe(true);
    expect(isValidAgyProfileID("w_1-x")).toBe(true);
    expect(isValidAgyProfileID("")).toBe(false);
    expect(isValidAgyProfileID("Work")).toBe(false);
    expect(isValidAgyProfileID("default")).toBe(false);
    expect(isValidAgyProfileID("native")).toBe(false);
    expect(isValidAgyProfileID("@x")).toBe(false);
    expect(isValidAgyProfileID("a".repeat(33))).toBe(false);
  });

  it("rejects display names with @ or control chars", () => {
    expect(isValidAgyProfileName("Work account")).toBe(true);
    expect(isValidAgyProfileName("user@example.com")).toBe(false);
    expect(isValidAgyProfileName("line1\nline2")).toBe(false);
  });

  it("crossAccount only for auto_fallback / pooled", () => {
    expect(crossAccount("explicit")).toBe(false);
    expect(crossAccount("auto_fallback")).toBe(true);
    expect(crossAccount("pooled")).toBe(true);
    expect(crossAccount(undefined)).toBe(false);
  });
});
