import { describe, expect, it } from "vitest";
import en from "../src/i18n/locales/en/public-review.json";
import ja from "../src/i18n/locales/ja/public-review.json";
import zh from "../src/i18n/locales/zh-Hans/public-review.json";
import { reviewText } from "./text";

const english = new Intl.PluralRules("en");

describe("the shared review page's texts", () => {
  it("words one comment and one reply in the singular in English", () => {
    expect(reviewText(en, english, "comments_count", { count: 1 })).toBe("1 comment");
    expect(reviewText(en, english, "replies_count", { count: 1 })).toBe("1 reply");
  });

  it("keeps the plural for none and for several", () => {
    expect(reviewText(en, english, "comments_count", { count: 0 })).toBe("0 comments");
    expect(reviewText(en, english, "comments_count", { count: 2 })).toBe("2 comments");
    expect(reviewText(en, english, "replies_count", { count: 12 })).toBe("12 replies");
  });

  it("leaves Chinese and Japanese as they were", () => {
    expect(reviewText(zh, new Intl.PluralRules("zh-Hans"), "comments_count", { count: 1 })).toBe("1 条评论");
    expect(reviewText(zh, new Intl.PluralRules("zh-Hans"), "replies_count", { count: 3 })).toBe("3 条回复");
    expect(reviewText(ja, new Intl.PluralRules("ja"), "comments_count", { count: 1 })).toBe("1件のコメント");
    expect(reviewText(ja, new Intl.PluralRules("ja"), "replies_count", { count: 3 })).toBe("返信 3 件");
  });

  it("reads a text without forms by its own name, with or without a count", () => {
    expect(reviewText(en, english, "all_comments")).toBe(en.all_comments);
    expect(reviewText({ shown: "{count} shown" }, english, "shown", { count: 1 })).toBe("1 shown");
  });

  it("returns an unknown name as itself", () => {
    expect(reviewText(en, english, "no_such_text")).toBe("no_such_text");
  });
});
