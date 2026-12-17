import { useEffect, useMemo, useState } from "react";
import { assistantEntries, type AssistantEntries } from "../../lib/assistant-entries";
import { isBackgroundSupervisorInteraction } from "../../lib/background-supervisor";
import { directUserInteraction, directUserWaiting, directWaitingCount, projectDirectWaiting } from "../../lib/direct-waiting";
import { directionCounts } from "../../lib/direction-names";
import { agentRef, leaderDirections, taskAgents, type Direction, type DirectionTree } from "../../lib/direction-tree";
import { loadFeed, retainFeedConversation, useFeed, type FeedItem } from "../../lib/feed";
import { useShownManager } from "../../lib/manager-choice";
import { taskSessionLookup, useStore } from "../../lib/store";
import type { TaskCardMetadata } from "../../lib/task-cards";
import { useRestoredTodos } from "../../lib/todo-restore";
import type { Interaction, Session } from "../../lib/types";
import { answeredLookup, answeredSessions } from "./answered-lookup";

const EMPTY_FEED: FeedItem[] = [];
const EMPTY_CARDS: TaskCardMetadata[] = [];
const EMPTY_ASKS: Interaction[] = [];
const EMPTY_ENTRIES: AssistantEntries = { needsYou: [], verify: [], running: [], runningRoots: new Map(), shelved: [], parked: [], review: [], finished: [] };

/** The main conversation's own waiting list, shared by its sidebar row and the in-chat tray. */
export function useMainWaiting(main?: Session) {
  const conversation = main?.session_id ?? "";
  const manager = useShownManager();
  const plans = useFeed((s) => s.plans);
  const feed = useFeed((s) => conversation ? (s.feeds[conversation] ?? EMPTY_FEED) : EMPTY_FEED);
  const metadata = useFeed((s) => conversation ? (s.taskCards[conversation] ?? EMPTY_CARDS) : EMPTY_CARDS);
  const deferred = useFeed((s) => s.later);
  const todos = useStore((s) => s.todos);
  const sessionRows = useStore((s) => s.features.includes("sessions_list") ? s.sessionSummaries : Object.values(s.sessions).flat());
  const sessions = useStore((s) => s.sessions);
  const sessionSummaries = useStore((s) => s.sessionSummaries);
  const taskRows = useStore((s) => s.taskRows);
  const interactions = useStore((s) => s.interactions);
  const answered = useStore((s) => s.answered);
  const assistantInfo = useStore((s) => s.assistant);
  const mainId = assistantInfo?.main;
  const backgroundSupervisor = assistantInfo?.background_supervisor;
  const [restored] = useRestoredTodos();
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const id = window.setInterval(() => setTick((n) => n + 1), 60_000);
    return () => window.clearInterval(id);
  }, []);
  useEffect(() => {
    if (!conversation) return;
    const release = retainFeedConversation(conversation);
    void loadFeed(conversation);
    return release;
  }, [conversation]);
  const lookup = useMemo(() => answeredLookup(taskSessionLookup({ sessions, sessionSummaries, taskRows }), interactions, answered),
    [sessions, sessionSummaries, taskRows, interactions, answered]);
  const entries = useMemo(() => conversation ? assistantEntries({
    conversation, conversationMachine: main?.machine_id, main: mainId, backgroundSupervisor, manager, todos, sessions: answeredSessions(sessionRows, interactions, answered),
    interactions, plans, feed, cards: metadata, deferred, lookup, restored, now: Date.now(),
  }) : EMPTY_ENTRIES,
    // eslint-disable-next-line react-hooks/exhaustive-deps -- tick refreshes time-based buckets once a minute
    [conversation, main?.machine_id, mainId, backgroundSupervisor, manager, todos, sessionRows, interactions, answered, plans, feed, metadata, deferred, lookup, restored, tick]);
  const waiting = useMemo(() => directUserWaiting(entries.needsYou, deferred), [entries.needsYou, deferred]);
  const ownInteractions = useMemo(() => {
    if (!main) return EMPTY_ASKS;
    return interactions.filter((ix) =>
      (ix.machine_id === main.machine_id && (ix.session_id === main.session_id || ix.folded_side === main.session_id)) ||
      ((ix.folded_under_machine_id || ix.machine_id) === main.machine_id && ix.folded_under === main.session_id) ||
      isBackgroundSupervisorInteraction(assistantInfo, ix, manager));
  }, [main, interactions, assistantInfo, manager]);
  const ownAsks = useMemo(() => ownInteractions.filter(directUserInteraction), [ownInteractions]);
  const projectedCount = directWaitingCount(waiting, ownAsks);
  // Older hubs and the first snapshot may expose only a scalar. Once cards are
  // available, never let that scalar override the direct-user projection.
  const count = projectedCount === 0 && ownInteractions.length === 0 ? (main?.pending_interactions ?? 0) : projectedCount;
  return { waiting, ownAsks, count };
}

/** Only rows the sidebar lists can take a request out of Main. A leader without a chat or
 *  an external row may still be in the tree, and ordinary homes only exist in tree mode. */
export function sidebarHomes(tree: DirectionTree | null | undefined, conversations: readonly Direction[], visible: ReadonlySet<string>, background?: string) {
  return [...leaderDirections(tree), ...conversations].filter((home) => home.id !== background && visible.has(home.id));
}

/** The sidebar shows the union of the chat's direct requests and the tasks behind its disclosure. */
export function mainDirectionCounts(node: Direction | undefined, { waiting, ownAsks, count }: ReturnType<typeof useMainWaiting>, conversations: readonly Direction[] = []) {
  const counts = directionCounts(node);
  const tasks = node?.tasks?.filter((task) => task.state === "needs_you") ?? [];
  const todoIds = new Set(tasks.map((task) => task.id));
  const agentIds = new Set(tasks.flatMap(taskAgents).map(agentRef));
  const directAsks = projectDirectWaiting(waiting, ownAsks).ownAsks;
  // An older snapshot may have only a scalar; its anonymous requests can be the same ones as the tree's.
  if (!(waiting.length || directAsks.length)) {
    return { ...counts, needs_you: Math.max(counts.needs_you, count) };
  }

  // The main tray gathers requests from across Assistant. Sidebar requests with their own conversation home appear there.
  const conversationTasks = conversations.flatMap((home) => home.tasks ?? []);
  conversationTasks.forEach((task) => todoIds.add(task.id));
  conversationTasks.flatMap(taskAgents).forEach((agent) => agentIds.add(agentRef(agent)));
  conversations.flatMap((home) => home.sessions ?? []).forEach((session) => agentIds.add(agentRef(session)));
  const outsideTree = waiting.filter((item) => {
    if (item.kind === "task") return !todoIds.has(item.todo.id) &&
      !(item.asks.length && item.asks.every((ask) => agentIds.has(agentRef(ask))));
    if (item.kind === "agent") return !agentIds.has(agentRef(item.session)) && !todoIds.has(item.session.todo?.id ?? "");
    if (item.kind === "plan") return !conversations.some((home) => home.id === item.plan.conversation);
    return true;
  });
  const uniqueKey = (ask: Interaction) => JSON.stringify([ask.manager ?? "", ask.mirror_of || ask.id]);
  const seenAsks = new Set(waiting.flatMap((item) => "asks" in item ? item.asks.map(uniqueKey) : []));
  for (const ask of directAsks) {
    if (agentIds.has(agentRef(ask))) seenAsks.add(uniqueKey(ask));
  }
  const countedAsks = seenAsks.size;
  directAsks.forEach((ask) => seenAsks.add(uniqueKey(ask)));
  const remaining = outsideTree.length + seenAsks.size - countedAsks;
  return { ...counts, needs_you: tasks.length ? counts.needs_you + remaining : Math.max(counts.needs_you, remaining) };
}
