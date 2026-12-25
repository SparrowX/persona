// Both sidebar layouts bind the same group actions at menu-open / pointerdown, before any lazy import.
import { useCallback, useLayoutEffect, useRef, useState } from "react";
import { groupsSupported } from "../lib/conversation-groups";
import { captureGroupWrite, groupHold, groupScope, groupWriteCurrent, scopeCurrent, type GroupHold, type GroupWriteContext, type GroupWriteScope } from "../lib/conversation-groups-scope";
import type { AssistantInfo, ConversationGroup, Session } from "../lib/types";
import type { MenuAt } from "../ui/menu-model";
import type { RowMenuFn } from "./SidebarParts";

export interface GroupEditorSource { action: GroupWriteContext; anchor: HTMLElement; chat?: Session; tag?: string }
/** What a chat's menu does with the groups: change them through `action`, or say why it cannot (`hold`). */
export type RowGroups = { action: GroupWriteContext; chat: Session } | {
  action?: undefined;
  hold: GroupHold;
  /** The row-specific structural reason (`pinned`/`task`), kept separate from the displayed `hold`: a global hold can
   *  explain the blocked actions while this row still must not show Remove from group. */
  structuralHold?: GroupHold;
  groups: readonly ConversationGroup[];
  chat: Session;
};
type RowMenu = { s: Session; anchor: HTMLElement; at?: MenuAt; main?: boolean; scope?: GroupWriteScope; action?: GroupWriteContext };
const groupWrites = () => import("../lib/conversation-groups-save");
const say = (hold: GroupHold) => void groupWrites().then(m => m.sayGroupHold(hold));

/** `inNoGroup`: why a chat stays outside every sidebar tag group (a scheduled task's or a displayed pinned chat). */
export function useSidebarGroups(profile: AssistantInfo | null, groups: readonly ConversationGroup[], chats: readonly Session[], onChoose?: () => void, inNoGroup?: (s: Session) => GroupHold | undefined) {
  const [convMenu, setConvMenu] = useState<RowMenu | null>(null);
  const [editor, setEditor] = useState<GroupEditorSource | null>(null);
  // Memoized rows keep their menu callback. Read the committed render synchronously at the event, never at selection or release.
  const source = useRef({ profile, groups, chats });
  useLayoutEffect(() => { source.current = { profile, groups, chats }; }, [profile, groups, chats]);
  /** The change a gesture on the group list itself starts now, or the reason it cannot. */
  const capture = () => {
    const action = captureGroupWrite(profile, groups);
    if (!action) say(groupHold(profile) ?? "changed");
    return action;
  };
  const onConvMenu = useCallback<RowMenuFn>((s, anchor, at) => {
    const start = source.current;
    // A row can decorate its live status. Take tags from the actual chat in the rendered list, not the decorated copy.
    const chat = start.chats.find(c => c.session_id === s.session_id && c.machine_id === s.machine_id);
    const action = chat && captureGroupWrite(start.profile, start.groups);
    setConvMenu(m => !at && m?.anchor === anchor ? null : { s: chat ?? s, anchor, at, action, scope: groupScope() });
  }, []);
  const onMainMenu = useCallback<RowMenuFn>((s, anchor, at) => {
    setConvMenu(m => !at && m?.anchor === anchor ? null : { s, anchor, at, main: true });
  }, []);
  /** The open menu's groups as they are now. A profile read again while the menu is open takes the place of the one it
   *  opened on, for the same login and assistant only; the check before the write is the same either way. */
  const rowGroups = (menu: RowMenu): RowGroups | undefined => {
    if (menu.main || !menu.scope || !groupsSupported(profile)) return;
    // The structural role (pinned / scheduled task) is independent of the hold shown at the top of the menu: such rows
    // never belong to a tag group, so their Remove from group item stays hidden even while a global hold explains why
    // the other actions are blocked.
    const structuralHold = inNoGroup?.(menu.s);
    // The press-bound scope is checked first, matching dropChat: after a re-pair or assistant switch the old scope can
    // already be stale while the new live profile has not arrived yet, and the stale-scope explanation wins over the
    // not-loaded one. Both profile and scope holds outrank the row-specific pinned/task guidance (#41146 P2, #39427).
    if (!scopeCurrent(menu.scope)) return { hold: "changed", structuralHold, groups, chat: menu.s };
    const profileHold = groupHold(profile);
    if (profileHold) return { hold: profileHold, structuralHold, groups, chat: menu.s };
    if (structuralHold) return { hold: structuralHold, groups, chat: menu.s };
    if (menu.action && groupWriteCurrent(menu.action)) return { action: menu.action, chat: menu.s };
    const chat = chats.find(c => c.session_id === menu.s.session_id && c.machine_id === menu.s.machine_id);
    if (!chat) return;
    const action = captureGroupWrite(profile, groups, menu.scope);
    return action ? { action, chat } : { hold: groupHold(profile) ?? "changed", structuralHold, groups, chat };
  };
  /** Binds the press to its login and assistant; the release takes the groups as they are then (dropChat). */
  const prepareDrop = (id: string) => {
    const scope = groupScope();
    return (tag: string) => void groupWrites().then(m => { void m.dropChat(() => source.current, scope, id, tag); });
  };
  const shown = convMenu && rowGroups(convMenu);
  return {
    convMenu, setConvMenu, onConvMenu, onMainMenu, prepareDrop, editor,
    groupSource: shown ? { ...shown, onChoose, edit: setEditor } : undefined,
    closeEditor: () => setEditor(current => current === editor ? null : current),
    capsule: { capture, onEdit: (action: GroupWriteContext, tag: string, anchor: HTMLElement) => setEditor({ action, tag, anchor }) },
  };
}
