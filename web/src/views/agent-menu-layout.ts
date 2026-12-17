import { t } from "../i18n";
import { appArchiveDeps, archiveAgent, archiveOffers, closeOffer, offerSessionDelete, restoreAgent } from "../lib/agent-archives";
import { errorText } from "../lib/api";
import { closeAgentAction } from "../lib/close-agent-menu";
import type { Session } from "../lib/types";
import type { ArchiveCloseActions, NoticeTone } from "./AgentMenus";
import type { MenuItem } from "../ui/menu-model";
import { isPanelMenuItem } from "./chat/fixed-chat-placements";
import { CONVERSATION_TASKS, isHeaderPlacementID } from "./chat/conversation-header-placements";

// DESIGN_SYSTEM §3.4: an Agent's menu is one inventory in sections (#13396; the user's 2026-12-11 "sectioned, every
// item listed, in a tidy order"). The frequent actions come first; then this conversation (Share… first, #26515), what
// it opens, the terminal, organizing it, the developer's copies; the ways out last, Close… at the very end. Only named
// menu entries and projected toolbar actions can join these sections.
const AGENT_PRIMARY = ["open-tab", "back-to-chat", "stop", "seen", "rename", "auto-rename", "pin"];
/** The top level's rows, More and the way out counted (#13396). */
const AGENT_TOP_LIMIT = 7;
const AGENT_SECTIONS: { heading: string; keys: string[] }[] = [
  { heading: "agentmenus.section_conversation", keys: ["share", "search", "side-chat", "export", "clear", "important-turns", "session-review", "session-review-with", "review-shares"] },
  { heading: "agentmenus.section_view", keys: ["files", "git", "review", "preview", "background-activity", "sides", "space-agents", "compare", "feishu", "open-split", "open-spatial"] },
  { heading: "agentmenus.section_terminal", keys: ["terminal", "resume-terminal", "attach", "takeover", "takeover-continue"] },
  { heading: "agentmenus.section_organize", keys: ["auto-rename", "todo-detail", "relink-todo", "link-todo", "unlink-todo", "move-to-direction", "persona", "space", "mute", "mark-read"] },
  { heading: "agentmenus.developer", keys: ["info", "sid", "cwd", "resume"] },
];
const NODE_KEYS = new Set([
  "node-fold", "node-new-agent", "node-shell", "node-refresh", "node-rename", "node-close-pane", "node-worktree",
  "node-split", "node-agent", "node-git", "node-copy-path", "node-copy-session", "node-copy-id", "node-copy-branch",
  "node-copy-machine", "node-close-tab", "git", "delete",
]);
const AGENT_END = ["archive", "restore", "delete", "close"];

interface AgentSections {
  primary: MenuItem[];
  /** Each section's rows in order, its heading's words beside them. */
  sections: { heading: string; items: MenuItem[] }[];
  /** Archive, Restore, Delete chat…, Close…: in this order, Close… last. */
  end: MenuItem[];
}

function agentSections(items: MenuItem[], paneItems: MenuItem[], primaryKeys: readonly string[] = AGENT_PRIMARY): AgentSections {
  const remaining = new Map(items.map((item): [string, MenuItem] => [item.key, { ...item, divider: false }]));
  const take = (keys: readonly string[]) => keys.flatMap((key) => {
    const item = remaining.get(key);
    remaining.delete(key);
    return item ? [item] : [];
  });
  const primary = take(primaryKeys);
  const end = take(AGENT_END);
  const [conversation, view, terminal, organize, developer] = AGENT_SECTIONS.map((section) => ({ heading: section.heading, items: take(section.keys) }));
  view.items.push(...take([...remaining.keys()].filter(isHeaderPlacementID)));
  // Node actions own their keys and their groups. Their copies join the chat's; the rest are the terminal pane's.
  const pane = paneItems.filter(({ key }) => NODE_KEYS.has(key)).map((item) => ({ ...item, key: `pane:${item.key}` }));
  const nodeCopies = pane.filter((item) => item.key.startsWith("pane:node-copy-")).map((item) => ({ ...item, divider: false }));
  const nodeActions = pane.filter((item) => !item.key.startsWith("pane:node-copy-"));
  terminal.items.push(...nodeActions.map((item, index) => ({ ...item, divider: index === 0 ? terminal.items.length > 0 : item.divider })));
  developer.items.unshift(...nodeCopies);
  return { primary, sections: [conversation, view, terminal, organize, developer].filter((section) => section.items.length), end };
}

/** The rows of `sections`, a small heading over each and a hairline above every one but the first. */
function sectionRows(sections: AgentSections["sections"], leading: boolean): MenuItem[] {
  return sections.flatMap(({ heading, items }, index) => [
    { key: `section:${heading}`, label: t(heading), heading: true, divider: leading || index > 0, onSelect: () => {} },
    ...items,
  ]);
}

/** The Agent menu with at most seven top-level rows (#13396): the frequent actions, More with every section, then the
 *  one way out (Close…, else Delete chat…). Both Web entry points (a sidebar row, the Agent's chat) use it. */
export function groupAgentMenu(items: MenuItem[], paneItems: MenuItem[] = []): MenuItem[] {
  const { primary, sections, end } = agentSections(items, paneItems, topKeys(items, paneItems));
  const last = end.filter((item) => item.key === (end.some((it) => it.key === "close") ? "close" : "delete"));
  const ways = end.filter((item) => !last.includes(item));
  const children = [...sectionRows(sections, false), ...ways.map((item, index) => ({ ...item, divider: index === 0 && sections.length > 0 }))];
  const top = [...primary];
  if (children.length) top.push({ key: "more", label: t("sidebar.more"), icon: "more", children, onSelect: () => {} });
  return [...top, ...last.map((item) => ({ ...item, divider: true }))];
}

/** Auto Rename (#32843) sits beside Rename… while the top level has room; otherwise it opens the organize section under
 *  More, as the iPhone's menu does (AgentActionLayout). */
function topKeys(items: MenuItem[], paneItems: MenuItem[]): readonly string[] {
  if (!items.some((item) => item.key === "auto-rename")) return AGENT_PRIMARY;
  const { primary, sections, end } = agentSections(items, paneItems);
  const last = end.some((item) => item.key === "close" || item.key === "delete") ? 1 : 0;
  const more = sections.length > 0 || end.length > last ? 1 : 0;
  return primary.length + more + last <= AGENT_TOP_LIMIT ? AGENT_PRIMARY : AGENT_PRIMARY.filter((key) => key !== "auto-rename");
}

/** The same inventory with every item listed (a task panel's Agent, the user's 2026-12-11 "list them all"): the panel's
 *  own commands first (Open in new window, the to-do), then the frequent actions, every section under its heading, and
 *  the ways out last, the panel's Remove task… among them before Close…. */
export function listAgentMenu(items: MenuItem[], panelItems: MenuItem[] = []): MenuItem[] {
  const { primary, sections, end } = agentSections(items, []);
  const panel = panelItems.filter(isPanelMenuItem).map((item) => ({ ...item, key: `panel:${item.key}`, divider: false }));
  const opens = panel.filter((item) => !item.danger);
  const removes = panel.filter((item) => item.danger);
  const close = end.filter((item) => item.key === "close");
  const ways = [...end.filter((item) => item.key !== "close"), ...removes, ...close];
  const head = [opens, primary].filter((group) => group.length)
    .flatMap((group, index) => group.map((item, i) => ({ ...item, divider: index > 0 && i === 0 })));
  return [
    ...head,
    ...sectionRows(sections, head.length > 0),
    ...ways.map((item, index) => ({ ...item, divider: index === 0 && (head.length > 0 || sections.length > 0) })),
  ];
}

function mainContextItem(
  contextControls: MenuItem[],
  priorMains: readonly MenuItem[] = [],
  priorMainsLoading = false,
): MenuItem | null {
  const priorRows = priorMains.map((item) => ({ ...item, divider: false }));
  const priorSection: MenuItem[] = priorRows.length
    ? [
        { key: "section:previous-main-chats", label: t("assistant-assistantchat.previous_main_chats"), heading: true, divider: contextControls.length > 0, onSelect: () => {} },
        ...priorRows,
      ]
    : priorMainsLoading
      ? [{ key: "former-main-loading", label: t("common.loading"), note: true, divider: contextControls.length > 0, onSelect: () => {} }]
      : [];
  const contextChildren = [...contextControls, ...priorSection];

  return contextChildren.length
    ? { key: "context", label: t("assistant-assistantchat.context_menu"), icon: "layers", children: contextChildren, onSelect: () => {} }
    : null;
}

function developerMenuItem(developerItems: MenuItem[]): MenuItem | null {
  return developerItems.length
    ? { key: "developer", label: t("agentmenus.developer"), icon: "code", children: developerItems.map((item) => ({ ...item, divider: false })), onSelect: () => {} }
    : null;
}

const MAIN_CONTEXT_KEYS = new Set(["compact", "clear", "newmain"]);

/** Group main-chat sidebar menu context controls + prior mains under Context and copy actions under Developer (#30048).
 *  Pinned placement entries remain top-level without duplication. */
export function groupMainSidebarMenu(
  items: readonly MenuItem[],
  pinnedKeys: ReadonlySet<string>,
  priorMains: readonly MenuItem[],
  priorMainsLoading = false,
): MenuItem[] {
  const contextControls: MenuItem[] = [];
  const developerItems: MenuItem[] = [];
  const out: MenuItem[] = [];
  let contextSlot = -1;
  let developerSlot = -1;

  for (const item of items) {
    if (MAIN_CONTEXT_KEYS.has(item.key) && !pinnedKeys.has(item.key)) {
      if (contextSlot < 0) contextSlot = out.length;
      contextControls.push({ ...item, divider: false });
      continue;
    }
    if (item.key === "copy" && !pinnedKeys.has(item.key)) {
      if (developerSlot < 0) developerSlot = out.length;
      developerItems.push(item);
      continue;
    }
    out.push(item);
  }

  const contextItem = mainContextItem(contextControls, priorMains, priorMainsLoading);
  const developerItem = developerMenuItem(developerItems);
  if (developerItem) {
    const at = developerSlot >= 0 ? developerSlot : out.findIndex((item) => item.key === "end");
    const insertAt = at >= 0 ? at : out.length;
    out.splice(insertAt, 0, { ...developerItem, divider: insertAt > 0 });
    if (contextSlot > insertAt) contextSlot++;
  }
  if (contextItem) {
    const devIdx = out.findIndex((item) => item.key === "developer");
    const endIdx = out.findIndex((item) => item.key === "end");
    const fallback = devIdx >= 0 ? devIdx : endIdx >= 0 ? endIdx : out.length;
    const insertAt = contextSlot >= 0 ? contextSlot : fallback;
    out.splice(insertAt, 0, { ...contextItem, divider: insertAt > 0 });
  }

  if (out[0]?.divider) out[0] = { ...out[0], divider: false };
  return out;
}

export interface AssistantMenuLayoutOptions {
  /** Previous main chats are only offered during the main chat trial (#30048). */
  priorMains?: readonly MenuItem[];
  /** True while on-demand previous main chats are still loading. */
  priorMainsLoading?: boolean;
}

const ASSISTANT_PLACES = new Set([
  "mark-read", "space-agents", "conversation-project", "review-shares", "resume-terminal", "takeover",
  "takeover-continue", "terminal", "session-review", "session-review-with", "compare", "pin", "mute",
]);

// Share and conversation destinations come first, followed by context controls, session actions,
// diagnostics and copies, then ways out. Only group actions left in More by the header placement resolver.
export function groupAssistantMenu(items: MenuItem[], options?: AssistantMenuLayoutOptions): MenuItem[] {
  const remaining = new Map(items.map((item) => [item.key, item]));
  const take = (...keys: string[]) => keys.flatMap((key) => {
    const item = remaining.get(key);
    remaining.delete(key);
    return item ? [item] : [];
  });
  const share = take("share");
  const last = take("archive", "restore", "close", "delete");
  const developer = take("info", "cwd", "copyinfo", "sid", "resume");
  const context = take("side-chat");
  const controls = take("compact", "new-segment", "clear", "newmain").map((item) => ({ ...item, divider: false }));
  const submenu = mainContextItem(controls, options?.priorMains, options?.priorMainsLoading);
  if (submenu) context.push(submenu);
  const session = take("rename", "export", "stop");
  const back = take("main");
  const places = [
    ...share,
    ...take("kb", "profile", "background-activity", "search", "important-turns", CONVERSATION_TASKS, "sides",
      "files", "git", "review", "preview", "todo-detail", "relink-todo", "unlink-todo", "link-todo", "move-to-direction", "attach", "feishu"),
    ...take(...[...remaining.keys()].filter((key) => isHeaderPlacementID(key) || ASSISTANT_PLACES.has(key))),
    ...back,
  ];
  const developerItem = developerMenuItem(developer);
  const tools = developerItem ? [developerItem] : [];
  return [places, context, session, tools, last]
    .filter((group) => group.length)
    .flatMap((group, section) => group.map((item, index) => ({ ...item, divider: (index === 0 && section > 0) || item.divider })));
}

const isPromiseLike = (v: unknown): v is PromiseLike<unknown> => Boolean(v) && typeof (v as PromiseLike<unknown>).then === "function";

export function runControlled(fn: () => void | Promise<void>, onNotice?: (message: string, tone: NoticeTone) => void) {
  try {
    const res = fn();
    if (isPromiseLike(res)) void Promise.resolve(res).catch((e) => { onNotice?.(errorText(e), "error"); });
  } catch (e) { onNotice?.(errorText(e), "error"); }
}

/** "Archive" and "Close…" after a hairline (#7125). Archive (lib/agent-archives.ts) only hides the agent, so a busy one
 *  shows it disabled, saying what to wait for. Close… (lib/close-agent.ts) asks, then archives and closes an agent that
 *  is not busy, and says what closing interrupts before it closes a busy one. The chat's ⋯ offers the same. */
export function archiveCloseItems(s: Session, features: readonly string[], actions?: ArchiveCloseActions): MenuItem[] {
  const archive = archiveOffers(s, features).archive;
  const items: MenuItem[] = [
    ...(archive !== "no"
      ? [{ key: "archive", label: t("agentmenus.archive"), icon: "archive" as const, disabled: archive === "busy", detail: archive === "busy" ? t("agentmenus.archive_busy") : undefined,
          onSelect: () => { if (archive !== "busy") actions?.onArchive ? runControlled(() => actions.onArchive!(s), actions.onNotice) : void archiveAgent(s, false, appArchiveDeps); } }]
      : []),
    ...closeItems(s, features, actions?.onCloseAgent),
  ];
  return items.map((it, i) => (i === 0 ? { ...it, divider: true } : it));
}

/** "Close…" alone: an archived chat's ⋯ has it under Restore while its agent is still open on the computer. */
export function closeItems(s: Session, features: readonly string[], onCloseAgent?: (s: Session) => void): MenuItem[] {
  if (onCloseAgent) {
    const offer = closeOffer(s, features);
    if (offer === "no") return [];
    return [{ key: "close", label: t("agentmenus.close"), icon: "x" as const, danger: true,
      ...(offer === "busy" ? { disabled: true, detail: t("agentmenus.close_busy"), onSelect: () => {} } : { onSelect: () => onCloseAgent(s) }) }];
  }
  const close = closeAgentAction(s, features);
  return close ? [{ key: "close", label: t("agentmenus.close"), icon: "x" as const, danger: true, ...close }] : [];
}

/** The open chat uses the same archive and close actions as the Agent row. */
export function chatArchiveItems(s: Session, features: readonly string[], archived: Session | undefined, onDelete: () => void): MenuItem[] {
  if (archived) return [
    { key: "restore", label: t("agents-archives.restore"), icon: "undo", divider: true, onSelect: () => void restoreAgent(archived, appArchiveDeps) },
    ...closeItems({ ...s, archived: true }, features),
  ];
  return [
    ...archiveCloseItems(s, features),
    ...(offerSessionDelete(s, features) ? [{ key: "delete", label: t("chat-chatview.delete_chat"), icon: "trash" as const, danger: true, onSelect: onDelete }] : []),
  ];
}
