import { afterEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../../i18n";
import { formatOkrDelta, formatOkrValue } from "./okr-model";

// OKR values are grouped as the interface language does (formatLocale), like the numbers around them (#40546).

/** The interface in `lang` on a system set to `system`. */
async function use(lang: string, system: string) {
  vi.spyOn(navigator, "languages", "get").mockReturnValue([system]);
  await initI18n(lang);
}

describe("OKR values in the interface language", () => {
  afterEach(async () => {
    vi.restoreAllMocks();
    await initI18n("zh-Hans");
  });

  it("keeps the system's region when it is in the interface language", async () => {
    await use("en", "en-IN");
    expect(formatOkrValue(1234567)).toBe("12,34,567");
    expect(formatOkrDelta(1234567)).toBe("+12,34,567");
    expect(formatOkrDelta(-1234567, "ms")).toBe("−12,34,567 ms");
  });

  it("uses the interface language on a system in another language", async () => {
    await use("en", "de-DE");
    expect(formatOkrValue(1234567)).toBe("1,234,567");
    expect(formatOkrValue(12.5, "ms")).toBe("12.5 ms");
    expect(formatOkrValue(87.25, "%")).toBe("87.3%");
    expect(formatOkrDelta(-1234.4)).toBe("−1,234");
  });
});
