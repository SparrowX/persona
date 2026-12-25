// Pure helpers for GoalBar dialog actions (docs/integrations/agent-goal.md): kept in the lazy GoalBar chunk
// rather than the first-screen bundle.
import { canUseGoalCommand } from "../../lib/composer-commands";
import { lookupActiveDescriptor } from "../../lib/driver-store";
import { GOAL_TEXT } from "../../lib/goal-command";
import type { Session } from "../../lib/types";

export const GOAL_CLEAR_COMMAND = "/goal clear";
export const GOAL_PAUSE_COMMAND = "/goal pause";
export const GOAL_RESUME_COMMAND = "/goal resume";

/** Maximum length accepted for a goal condition (matches server proto.StartGoalMax). */
export const GOAL_CONDITION_MAX = 2000;

/** Subcommands reserved by `/goal` so editing a goal condition cannot accidentally clear/pause/resume. */
const RESERVED_GOAL_SUBCOMMANDS = new Set(["clear", "pause", "resume"]);

/** Collapse multiline whitespace into a single line, matching node's `cleanStartGoal` (`strings.Fields`). */
export function normalizeGoalCondition(raw: string): string {
  return raw.trim().replace(/\s+/g, " ");
}

/** Whether a normalized goal condition collides with a reserved `/goal` subcommand (`clear` / `pause` / `resume`). */
export function isReservedGoalCondition(normalized: string): boolean {
  return RESERVED_GOAL_SUBCOMMANDS.has(normalized.toLowerCase());
}

/** Count Unicode code points to match Go's `utf8.RuneCountInString` (`proto.StartGoalMax`). */
export function goalConditionLength(normalized: string): number {
  return Array.from(normalized).length;
}

/** Build a `/goal <condition>` command after normalizing whitespace, or `null` when empty, reserved, or over limit. */
export function buildGoalSetCommand(raw: string): string | null {
  const normalized = normalizeGoalCondition(raw);
  if (!normalized || goalConditionLength(normalized) > GOAL_CONDITION_MAX || isReservedGoalCondition(normalized)) return null;
  return `${GOAL_TEXT}${normalized}`;
}

/** Whether `s` supports Codex's `/goal pause` and `/goal resume` subcommands: terminal Codex Agents only
 *  (Claude Code only supports `/goal <condition>` and `/goal clear`). */
export function canPauseGoalCommand(s: Session | undefined, assistant?: boolean): boolean {
  if (!canUseGoalCommand(s, assistant)) return false;
  if (!s || assistant || s.assistant || s.source_kind) return false;
  const live = lookupActiveDescriptor(s);
  if (live) return (live.family ?? "").toLowerCase() === "codex";
  return s.agent === "codex";
}
