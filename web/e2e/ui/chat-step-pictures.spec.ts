// The pictures a tool call brought back, among a work summary's steps: each box keeps its own picture's shape. In a row
// of them the boxes used to stretch to the tallest, and the wide one had bands above and below its picture. Real layout
// only: jsdom has none.
import { AT, MACHINE, MAIN_ID, expect, test } from "./fixtures/mock-hub";

const SIZES: Record<string, [number, number]> = { wide: [1100, 400], tall: [600, 1100], square: [800, 800] };
const picture = (id: string, seq: number) => ({ id, seq, role: "user", kind: "image", tool_use_id: "look", image: { mime: "image/svg+xml", lazy: true }, ts: AT });
const ITEMS = [
  { id: "u1", seq: 1, role: "user", kind: "text", text: "Compare these three pictures.", ts: AT },
  { id: "t1", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "look", tool_name: "mcp__demo__look", tool_input: { page: "start" }, ts: AT },
  picture("wide", 3), picture("tall", 4), picture("square", 5),
  { id: "a1", seq: 6, role: "assistant", kind: "text", text: "They show the same page.", ts: AT },
];

for (const theme of ["light", "dark"] as const) {
  test(`the pictures of one step keep their own shapes side by side (${theme})`, async ({ openApp }) => {
    const page = await openApp({
      theme,
      features: ["url_sign"],
      api: ({ path, method, body }) => {
        if (method === "POST" && path === "/auth/url-sign") {
          const urls = (body as { urls: string[] }).urls.map((u) => `${u}${u.includes("?") ? "&" : "?"}sig=e2e`);
          return { body: { urls, expires_at: new Date(Date.parse(AT) + 5 * 60_000).toISOString() } };
        }
        if (path === `/sessions/${MACHINE.id}/${MAIN_ID}/items`) return { body: { items: ITEMS, has_more: false } };
        const size = SIZES[/\/items\/(\w+)\/image$/.exec(path)?.[1] ?? ""];
        if (size) return { body: Buffer.from(`<svg xmlns="http://www.w3.org/2000/svg" width="${size[0]}" height="${size[1]}"><rect width="100%" height="100%" fill="teal"/></svg>`), contentType: "image/svg+xml" };
        return undefined;
      },
    });
    await page.locator('[data-work-group="done"] > button').click();
    const images = page.locator("[data-work-group] img");
    await expect(images).toHaveCount(3);
    await expect.poll(() => images.evaluateAll((all) => (all as HTMLImageElement[]).every((img) => img.complete && img.naturalWidth > 0))).toBe(true);
    // how much of each box's height and width its picture leaves empty, in px
    const bands = () => images.evaluateAll((all) => (all as HTMLImageElement[]).map((img) => {
      const box = img.closest("button")!.getBoundingClientRect();
      const scale = Math.min(box.width / img.naturalWidth, box.height / img.naturalHeight);
      return Math.max(box.width - img.naturalWidth * scale, box.height - img.naturalHeight * scale) < 1.5 ? "none" : `${Math.round(box.width)} x ${Math.round(box.height)}`;
    }));
    await expect.poll(bands).toEqual(["none", "none", "none"]);
  });
}
