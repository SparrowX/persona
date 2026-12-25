// A personal agent session's avatar: the hub serves the Lark gateway's image at /agents/sessions/{id}/avatar (SVGs already
// rasterized to PNG); <img> signs the URL with a short-lived signature via SignedImg. The version keys the browser cache;
// without an avatar (or if it fails to load) the title's first letter is shown. A bot (#41197) is an assistant-like name of
// its own, so its letter sits on the color its id gives it, the assistants' rule, with the mark of the agent it runs in
// the corner, where a coding Agent's avatar has its engine's.
import { BASE } from "../../lib/base";
import { useState } from "react";
import { enc } from "../../lib/api";
import type { AgentBot } from "../../lib/agents";
import { firstCharacter } from "../../lib/first-character";
import { avatarColor } from "../../lib/managers";
import { AgentMark } from "../../ui/AgentMark";
import { cx } from "../../ui/atoms";
import { AVATAR_RING, type CodingAgentAvatarRing } from "../../ui/CodingAgentAvatar";
import { SignedImg } from "../../ui/SignedImg";

export interface AvatarSession {
  id: string;
  title: string;
  hasAvatar?: boolean;
  avatarVersion?: string;
  bot?: AgentBot;
}

export function agentAvatarURL(s: AvatarSession) {
  return `${BASE}/api/v1/agents/sessions/${enc(s.id)}/avatar?v=${enc(s.avatarVersion ?? "")}`;
}

export function agentAccountAvatarURL(source: string, accountId: string, avatarVersion?: string) {
  return `${BASE}/api/v1/agents/accounts/${enc(source)}/${enc(accountId)}/avatar?v=${enc(avatarVersion ?? "")}`;
}

/** `ring`: what the avatar sits on, for the halo that keeps a bot's agent mark apart from its color. */
export function AgentAvatar({ s, size, className, ring = "page" }: { s: AvatarSession; size: number; className?: string; ring?: CodingAgentAvatarRing }) {
  const [failed, setFailed] = useState<string | null>(null);
  const url = s.hasAvatar ? agentAvatarURL(s) : null;
  const letter = firstCharacter(s.title ?? "").toUpperCase() || "?";
  const drawn = url && failed !== url;
  const bot = s.bot;
  const face = (
    <span
      className={cx("flex shrink-0 items-center justify-center overflow-hidden rounded-full", bot && !drawn ? "text-surface" : "bg-inset text-ink-3", !bot && className)}
      style={{ width: size, height: size, fontSize: Math.round(size * 0.5), ...(bot && !drawn && { background: avatarColor(s.id) }) }}
      aria-hidden
    >
      {drawn ? <SignedImg src={url} alt="" width={size} height={size} loading="lazy" decoding="async" className="size-full object-cover" onError={() => setFailed(url)} /> : <span className={cx("leading-none", bot ? "font-semibold" : "font-medium")}>{letter}</span>}
    </span>
  );
  if (!bot) return face;
  const badge = Math.max(8, Math.min(16, Math.round(size * 0.48)));
  return (
    <span aria-hidden data-bot-avatar className={cx("relative flex shrink-0", className)}>
      {face}
      {bot.agent !== undefined && (
        <span className={cx("absolute -right-1 -bottom-0.5 flex items-center justify-center rounded-full bg-surface ring-1", AVATAR_RING[ring][0])} style={{ width: badge, height: badge }}>
          <AgentMark agent={bot.agent} label={bot.agentLabel} size={badge - 2} decorative />
        </span>
      )}
    </span>
  );
}
