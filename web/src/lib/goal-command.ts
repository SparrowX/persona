// `/goal` in the composer's "/" palette (docs/integrations/agent-goal.md): fills `/goal ` so the user can type a
// completion condition (or `clear`) without sending an empty command.
import { t } from "../i18n";
import type { ComposerCommand } from "./extension-prompts";

export const GOAL_COMMAND = "/goal";

/** What picking `/goal` inserts into the composer, leaving the caret ready for the condition. */
export const GOAL_TEXT = "/goal ";

/** Palette entry for `/goal`. */
export const goalCommand = (): ComposerCommand => ({
  word: GOAL_COMMAND,
  desc: t("chat-composer.cmd_goal_desc"),
  text: GOAL_TEXT,
});
