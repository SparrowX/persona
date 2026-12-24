// React hook wiring the sidebar to the unified per-conversation subtask status rollup.
// Reads only existing in-memory stores (directionTree, store.todos/sessions/interactions/answered, feed.plans/trays)
// with zero per-row requests or polling, and stabilizes entry references to preserve SessionRow memoization.
import { useMemo, useRef, useSyncExternalStore } from "react";
import {
  computeConversationSubtaskStatuses,
  createDirectionAgentWaitObserver,
  stabilizeSubtaskStatuses,
  type ConversationSubtaskStatus,
} from "../lib/conversation-subtask-status";
import { directionTreeNow, directionTreeReadState, subscribeDirectionTree, subscribeDirectionTreeReads, type Direction, type DirectionAgent, type DirectionTree } from "../lib/direction-tree";
import { useFeed } from "../lib/feed";
import { getState, onAppSocket, onHubEvent, subscribe, taskSessionLookup, useStore } from "../lib/store";
import { withInteractionLookup } from "../lib/todos";
import { answeredLookup } from "./assistant/answered-lookup";

const EMPTY_RECORD = {};
const EMPTY_LIST: never[] = [];
const NO_SETTLED_AGENTS: ReadonlySet<DirectionAgent> = new Set();
const waitListeners = new Set<() => void>();
let settledAgents = NO_SETTLED_AGENTS;
// The observer lives with the account and direction tree, not with one sidebar mount: hiding the last sidebar keeps the
// settled wait evidence so showing it again does not bring an old tree request back.
let observing = false;
let observe = createDirectionAgentWaitObserver();
let previousTree: ReturnType<typeof directionTreeNow>;
let previousReadVersion: number | undefined;
let previous: Pick<ReturnType<typeof getState>, "sessions" | "sessionSummaries" | "agentSummaries" | "taskRows" | "interactions" | "answered" | "rev"> | undefined;
let previousConnected: boolean | undefined;
let socketConnected: boolean | undefined;
let unsettled = false;

function announceSettled(notifyViews: boolean) {
  if (!notifyViews || !unsettled) return;
  unsettled = false;
  waitListeners.forEach((listener) => listener());
}

function updateWaitObserver(notifyViews = true) {
  const tree = directionTreeNow();
  const readVersion = directionTreeReadState()[3];
  const state = getState();
  const connected = socketConnected !== false;
  // Another login bumps rev; a tree reset clears the tree. Both end the observed account/tree lifecycle.
  const accountReset = previous !== undefined && previous.rev !== state.rev;
  const treeReset = tree === undefined && previousTree !== undefined;
  if (accountReset || treeReset) {
    observe = createDirectionAgentWaitObserver();
    if (settledAgents !== NO_SETTLED_AGENTS) unsettled = true;
    settledAgents = NO_SETTLED_AGENTS;
  } else if (
    previous &&
    tree === previousTree &&
    readVersion === previousReadVersion &&
    state.sessions === previous.sessions &&
    state.sessionSummaries === previous.sessionSummaries &&
    state.agentSummaries === previous.agentSummaries &&
    state.taskRows === previous.taskRows &&
    state.interactions === previous.interactions &&
    state.answered === previous.answered &&
    connected === previousConnected
  ) {
    announceSettled(notifyViews);
    return;
  }
  previousTree = tree;
  previousReadVersion = readVersion;
  previous = state;
  previousConnected = connected;
  const next = observe(tree, withInteractionLookup(taskSessionLookup(state), state.interactions), state.answered, connected, state.interactions);
  if (next !== settledAgents) {
    settledAgents = next;
    unsettled = true;
  }
  announceSettled(notifyViews);
}

export function startConversationWaitObserver() {
  if (observing) return;
  observing = true;
  onAppSocket((connected) => {
    socketConnected = connected;
    updateWaitObserver();
  });
  subscribeDirectionTree(updateWaitObserver);
  subscribeDirectionTreeReads(updateWaitObserver);
  subscribe(updateWaitObserver);
  onHubEvent("*", () => updateWaitObserver(false));
  updateWaitObserver();
}


function subscribeSettledAgents(listener: () => void) {
  waitListeners.add(listener);
  startConversationWaitObserver();
  return () => {
    waitListeners.delete(listener);
    // Keep observing while the account and tree live; the last sidebar may mount again.
  };
}

/** Track accepted tree snapshots even when React batches a tree read and a worker update in one render. */
export function useSettledTreeAgents() {
  return useSyncExternalStore(subscribeSettledAgents, () => settledAgents);
}

export function useConversationSubtaskStatuses(opts: {
  directionTree: DirectionTree | null | undefined;
  conversationNodes: readonly Direction[];
  knownConversationIds: ReadonlySet<string>;
  mainId?: string;
  backgroundSupervisor?: string;
  manager?: string;
}): ReadonlyMap<string, ConversationSubtaskStatus> {
  const { directionTree, conversationNodes, knownConversationIds, mainId, backgroundSupervisor, manager } = opts;
  const todos = useStore((s) => s.todos);
  const plans = useFeed((s) => s.plans);
  const trays = useFeed((s) => s.trays);
  const deferred = useFeed((s) => s.later);

  const hasWorkSources = todos.length > 0 ||
    Boolean(directionTree?.directions.length) ||
    conversationNodes.length > 0;

  // Avoid subscribing to unrelated agent session pushes when no todos or direction tree exist.
  const sessions = useStore((s) => (hasWorkSources ? s.sessions : EMPTY_RECORD));
  const sessionSummaries = useStore((s) => (hasWorkSources ? s.sessionSummaries : EMPTY_LIST));
  const agentSummaries = useStore((s) => (hasWorkSources ? s.agentSummaries : EMPTY_LIST));
  const taskRows = useStore((s) => (hasWorkSources ? s.taskRows : EMPTY_RECORD));
  const interactions = useStore((s) => (hasWorkSources ? s.interactions : EMPTY_LIST));
  const answered = useStore((s) => (hasWorkSources ? s.answered : EMPTY_RECORD));
  const settledTreeAgents = useSettledTreeAgents();

  const lookup = useMemo(
    () => (hasWorkSources
      ? answeredLookup(taskSessionLookup({ sessions, sessionSummaries, agentSummaries, taskRows }), interactions, answered)
      : undefined),
    [hasWorkSources, sessions, sessionSummaries, agentSummaries, taskRows, interactions, answered],
  );

  const prevRef = useRef<Map<string, ConversationSubtaskStatus>>(new Map());

  return useMemo(() => {
    const computed = computeConversationSubtaskStatuses({
      directionTree,
      conversationNodes,
      todos,
      interactions,
      plans,
      trays,
      deferred,
      lookup,
      settledTreeAgents,
      knownConversationIds,
      mainId,
      backgroundSupervisor,
      manager,
    });
    const stable = stabilizeSubtaskStatuses(prevRef.current, computed);
    prevRef.current = stable;
    return stable;
  }, [
    directionTree,
    conversationNodes,
    todos,
    interactions,
    plans,
    trays,
    deferred,
    lookup,
    settledTreeAgents,
    knownConversationIds,
    mainId,
    backgroundSupervisor,
    manager,
  ]);
}
