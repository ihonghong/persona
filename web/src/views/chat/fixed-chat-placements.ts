import type { ShellContribution, ShellProjection } from "../../core/ui-contracts";
import type { MenuItem } from "../../ui/menu-model";

// Fixed controls keep their native position. Only previously shipped keys have a fallback
// before adoption (including on older hubs). An accepted visibility always wins.
type FixedBinding = {
  [R in ShellContribution["region"]]: {
    region: R;
    entries: Partial<Record<Extract<ShellContribution, { region: R }>["id"], { key: string; defaultVisibility: "hidden"; shipped?: "pinned" | "more" }>>;
  }
}[ShellContribution["region"]];

export function fixedChatKeys(sheet: readonly ShellProjection[], binding: FixedBinding): ReadonlySet<string> {
  const bucket = sheet.find((item) => item.region_id === binding.region);
  const keys = new Set<string>();
  for (const [id, entry] of Object.entries(binding.entries)) {
    const accepted = bucket?.entries?.find((item) => item.id === id && item.binding?.hosts.includes("web"));
    const visibility = accepted?.visibility ?? entry.shipped ?? entry.defaultVisibility;
    if (visibility === "pinned" || visibility === "more") keys.add(entry.key);
  }
  return keys;
}

export const headerActionsPlacementBinding = {
  region: "core/conversation.header-actions",
  entries: {
    "core/conversation.team": { key: "team", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.screen": { key: "screen", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.open-spatial": { key: "open-spatial", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.terminal-switch": { key: "terminal-switch", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.takeover-button": { key: "takeover-button", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.space-actions": { key: "space-actions", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.module-actions": { key: "module-actions", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.panel-open-page": { key: "panel-open-page", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.panel-beside": { key: "panel-beside", defaultVisibility: "hidden", shipped: "pinned" },
    "core/conversation.panel-lead": { key: "panel-lead", defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedBinding;

export const headerOverflowPlacementBinding = {
  region: "core/conversation.header-overflow",
  entries: {
    "core/conversation.panel-open-window": { key: "open-window", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.panel-remove-task": { key: "remove", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.mark-read": { key: "mark-read", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.space-agents": { key: "space-agents", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.assistant-profile": { key: "profile", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.assistant-info-copy": { key: "copyinfo", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.manage-reviews": { key: "review-shares", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.todo-detail": { key: "todo-detail", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.link-todo": { key: "link-todo", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.relink-todo": { key: "relink-todo", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.unlink-todo": { key: "unlink-todo", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.attach-live": { key: "attach", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.side-sessions": { key: "sides", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.resume-terminal": { key: "resume-terminal", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.take-over": { key: "takeover", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.continue-takeover": { key: "takeover-continue", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.review-session": { key: "session-review", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.review-session-with": { key: "session-review-with", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.compare-runs": { key: "compare", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.preview": { key: "preview", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.open-in-lark": { key: "feishu", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.important-turns": { key: "important-turns", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.session-info": { key: "info", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.rename-space": { key: "space", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.copy-folder": { key: "cwd", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.copy-resume-command": { key: "resume", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.restore": { key: "restore", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.close": { key: "close", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.project": { key: "conversation-project", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.back-to-main": { key: "main", defaultVisibility: "hidden", shipped: "more" },
    "core/conversation.mark-seen": { key: "seen", defaultVisibility: "hidden", shipped: "more" },
  },
} as const satisfies FixedBinding;

export const attachmentsMenuPlacementBinding = {
  region: "core/composer.attachments-menu",
  entries: {
    "core/composer.reference-role": { key: "role", defaultVisibility: "hidden", shipped: "more" },
    "core/composer.reference-workspace": { key: "workspace", defaultVisibility: "hidden", shipped: "more" },
    "core/composer.reference-direction": { key: "direction", defaultVisibility: "hidden", shipped: "more" },
    "core/composer.reference-repository": { key: "repository", defaultVisibility: "hidden", shipped: "more" },
  },
} as const satisfies FixedBinding;

export const composerTrailingPlacementBinding = {
  region: "core/composer.trailing-actions",
  entries: {
    "module/voice/call": { key: "module/voice/call", defaultVisibility: "hidden", shipped: "pinned" },
  },
} as const satisfies FixedBinding;

type OverflowEntries = typeof headerOverflowPlacementBinding.entries;
export type HeaderMenuItem<Key extends OverflowEntries[keyof OverflowEntries]["key"]> = MenuItem & { key: Key };

export function isPanelMenuItem({ key }: MenuItem) {
  return key === "open-window" || key === "remove" || key === "todo-detail";
}
