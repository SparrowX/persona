// What a roundtable's result links to, and what the owner may change about it. The chair's suggestions are choices like
// any other: only the owner's pick links something, and the server checks that it exists.
import { t } from "../../i18n";
import type { CollabResolution } from "../../lib/collab";
import { interactionAskLine, interactionTitle } from "../../lib/inbox";
import { defaultManager, managerHeaderFor } from "../../lib/manager-choice";
import { ownerIn, type ManagerList } from "../../lib/managers";
import type { Todo } from "../../lib/todos";
import type { Interaction } from "../../lib/types";

export interface CollabLinks {
  todo_ids: string[];
  decision_card_ref: string;
}

export interface CollabLinkChoice {
  key: string;
  label: string;
  /** The links after this choice. */
  links: CollabLinks;
}

const MAX_ASK = 80;

/** What a card asks: its title alone ("Persona asks") tells no two cards apart. */
function cardLabel(card: Interaction): string {
  const ask = [...interactionAskLine(card)];
  return ask.length > MAX_ASK ? `${ask.slice(0, MAX_ASK).join("")}…` : ask.join("") || interactionTitle(card);
}

/** Past its time, though the hub may not have swept it yet: the server links no such card. A card without a time limit
 *  carries Go's zero time, long before 1970. */
function expired(card: Interaction): boolean {
  const due = card.expires_at ? Date.parse(card.expires_at) : 0;
  return due > 0 && due <= Date.now();
}

/** Whether a thing belongs to the manager that answers for this group, which looks each target up in its own records. The
 *  group's requests need not go to the assistant the app shows: a path the picked assistant does not claim goes to the
 *  default. */
export function ofGroupManager(groupPath: string, roster: ManagerList | null): (item: { manager?: string }) => boolean {
  const owner = (id: string | undefined) => (roster ? ownerIn(roster, id) : id ?? defaultManager());
  const group = owner(managerHeaderFor(groupPath));
  return (item) => owner(item.manager) === group;
}

export function collabLinks(resolution: CollabResolution, todos: readonly Todo[], cards: readonly Interaction[],
  mine: (item: { manager?: string }) => boolean): {
  names: string[];
  choices: CollabLinkChoice[];
} {
  const now: CollabLinks = { todo_ids: resolution.linked_todo_ids ?? [], decision_card_ref: resolution.decision_card_ref ?? "" };
  const todoName = (id: string) => todos.find((x) => x.id === id)?.title || id;
  const cardName = (id: string) => {
    const card = cards.find((x) => x.id === id);
    return card ? cardLabel(card) : t("messages.collab_link_card");
  };
  const linkable = (card: Interaction) => card.kind === "question" && !card.private && !card.mirror_of && !expired(card) && mine(card);
  // A suggestion is left out when it is known to be refused; one this page has not loaded is the server's to judge.
  const suggested = (resolution.proposed_todo_ids ?? []).filter((id) =>
    !now.todo_ids.includes(id) && todos.every((x) => x.id !== id || mine(x)));
  const proposedCard = resolution.proposed_card_ref ?? "";
  const suggestedCard = proposedCard !== now.decision_card_ref && cards.every((x) => x.id !== proposedCard || linkable(x)) ? proposedCard : "";
  const withTodo = (id: string): CollabLinks => ({ ...now, todo_ids: [...now.todo_ids, id] });
  const withCard = (id: string): CollabLinks => ({ ...now, decision_card_ref: id });
  const choices: CollabLinkChoice[] = [
    ...suggested.map((id) => ({ key: `todo:${id}`, label: t("messages.collab_link_suggested", { name: todoName(id) }), links: withTodo(id) })),
    ...(suggestedCard ? [{ key: `card:${suggestedCard}`, label: t("messages.collab_link_suggested", { name: cardName(suggestedCard) }), links: withCard(suggestedCard) }] : []),
    ...now.todo_ids.map((id) => ({ key: `drop:${id}`, label: t("messages.collab_link_remove", { name: todoName(id) }),
      links: { ...now, todo_ids: now.todo_ids.filter((x) => x !== id) } })),
    ...(now.decision_card_ref ? [{ key: "drop-card", label: t("messages.collab_link_remove", { name: cardName(now.decision_card_ref) }), links: withCard("") }] : []),
    ...todos.filter((x) => mine(x) && !x.done_at && !now.todo_ids.includes(x.id) && !suggested.includes(x.id))
      .map((x) => ({ key: `todo:${x.id}`, label: t("messages.collab_link_todo", { name: x.title }), links: withTodo(x.id) })),
    ...cards.filter((x) => linkable(x) && x.id !== now.decision_card_ref && x.id !== suggestedCard)
      .map((x) => ({ key: `card:${x.id}`, label: t("messages.collab_link_question", { name: cardLabel(x) }), links: withCard(x.id) })),
  ];
  return { names: [...now.todo_ids.map(todoName), ...(now.decision_card_ref ? [cardName(now.decision_card_ref)] : [])], choices };
}
