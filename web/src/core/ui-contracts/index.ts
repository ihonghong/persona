// Public to Web hosts and feature authors. The registry owns membership, the host owns rendering and defaults.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementRegion, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";

export const EXPAND_COMPOSER_EVENT = "persona:expand-composer";

export interface ExpandComposerEventDetail {
  targetContainer?: Element | null;
}

type Host<Role extends string, Region extends WebUIPlacementRegionID> = {
  [R in Region]: { readonly role: Role; readonly region: R };
}[Region];

// React-bearing contracts live in the panel layer (web/src/ui), because this directory is declared headless in
// schema/core-paths.txt and must not import React: useChatStageHost -> ui/chat-stage, phone preview -> ui/phone-preview.

// Optional slots are bound to the Web registry. Live controls have no editable placement.
export type ChatSlot = "composer.trailingAction" | "chat.tail" | "chat.bar" | "interaction.asked" | "starter.trailingAction";
export type ModuleSlot = ChatSlot | "advanced.options" | "models.computers" | "connectors.lark" | "tasks.page" | "tasks.detail";
export type LiveSlot = { "shell.live": "core/media.live-call-and-recording" };

export type ShellHost =
  | Host<"module-slot", "core/composer.trailing-actions" | "core/agents.launch-surface" | "core/settings.web-shell"
    | "core/tasks.board-toolbar" | "core/tasks.detail-content">
  | Host<"module-live", LiveSlot[keyof LiveSlot]>
  | Host<"row-decoration", "core/navigation.sidebar-conversations">
  | Host<"conversation-frame", "core/conversation.header" | "core/conversation.header-actions" | "core/conversation.header-overflow">
  | Host<"banner", "core/conversation.chrome">
  | Host<"message-stream", "core/message.process-blocks" | "core/conversation.interactive-cards">
  | Host<"message-action", "core/message.footer" | "core/message.more" | "core/message.selection-toolbar">
  | Host<"display-mode", "core/message.process-blocks" | "core/message.footer">
  | Host<"composer", "core/composer.actions" | "core/composer.attachments-menu" | "core/composer.trailing-actions" | "core/composer.input-and-delivery">
  | Host<"status-bar", "core/composer.status-bar" | "core/conversation.activity-status">
  | Host<"root-overlay", "core/shell.side-panel" | "core/shell.split-stage" | "core/shell.assistant-tray"
    | "core/shell.usage-popover" | "core/shell.search-and-command-palette">;

export type ShellRegion = ShellHost["region"];

type EntryID<Entry> = Entry extends { id: infer ID } ? ID : Entry;
type Entries<R> = R extends { access: "editable"; entries: readonly (infer E)[] } ? EntryID<E> : never;
// Board mode already ships in Tasks, ahead of its adoption by the public toolbar.
type BoardMode<R> = Extract<WebUIPlacementRegion, { id: R }> extends { pendingEntries: readonly (infer E)[] }
  ? Extract<EntryID<E>, "module/task-workspace/board-mode"> : never;
type BoundID = { [R in WebUIPlacementRegion as R["id"]]: Entries<R> };

// Distribute over hosts to keep each role paired with its own region and registered entries.
// Whole surfaces and protected paths belong to the host and offer no optional entries.
type Contribution<H extends ShellHost> = H extends ShellHost ? H & {
  readonly id: H["role"] extends "module-slot" ? Extract<BoundID[H["region"]] | BoardMode<H["region"]>, `module/${string}/${string}`>
    : H["role"] extends "row-decoration" ? Extract<BoundID[H["region"]], `core/navigation.conversation-row-${string}`>
    : H["role"] extends "display-mode" ? Extract<BoundID[H["region"]], "core/message.turn-usage" | BoundID["core/message.process-blocks"]>
    : BoundID[H["region"]];
} : never;
export type ShellContribution = Contribution<ShellHost>;

type ReadonlyPlacement<T> = T extends string ? T : { readonly [K in keyof T]: ReadonlyPlacement<T[K]> };
export type ShellProjection = ReadonlyPlacement<UIPlacementBucket>;

/** Read the current Web scope without adopting entries or changing the host's fallback for missing data. */
export function shellPlacements(placements: PublicPlacements | undefined, formFactor: UIPlacementFormFactor): readonly ShellProjection[] {
  return effectiveUIPlacements(placements, webUIPlacementScope(formFactor));
}

export function shellProjection(
  placements: PublicPlacements | undefined, formFactor: UIPlacementFormFactor, region: ShellRegion,
): ShellProjection | undefined {
  return shellPlacements(placements, formFactor).find((bucket) => bucket.region_id === region);
}

type Binding<H> = H extends { role: "module-slot" } ? Omit<H, "role"> : never;
export type ModuleBinding = Binding<ShellContribution>;
