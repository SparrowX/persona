import { t } from "../../i18n";
import { ago, bytes } from "../../lib/format";
import { kbCountLabel, type KBStats } from "./kb-stats";

/** The knowledge summary line: count state, optional disk use and last index update. */
export function KBStatsSummary({ stats }: { stats: KBStats }) {
  const parts = [
    kbCountLabel(stats, t("overview-morning.kb_counting"), (count) => t("overview-morning.kb_total", { count })),
    stats.disk && bytes(stats.disk.bytes),
    stats.search_index?.updated_at && t("overview-morning.kb_indexed", { time: ago(stats.search_index.updated_at) }),
  ];
  return <p className="mt-2 text-label text-ink-3">{parts.filter(Boolean).join(" · ")}</p>;
}
