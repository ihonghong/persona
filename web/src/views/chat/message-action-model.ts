// The header owns whole-conversation export. Message and selection actions keep their own
// projection, including the released locations on hubs that have not adopted a region.
import type { ShellContribution } from "../../core/ui-contracts";
import { usePublicUIPlacements, type PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { PHONE, useMedia } from "../../lib/viewport";
import { messageMoreVisibility, resolveMessageFooterPlacements, type MessageFooterEntryID, type ResolvedMessageFooterPlacements } from "./message-footer-placements";

type Contribution = Extract<ShellContribution, { role: "message-action" } | { region: "core/conversation.header" }>;
export type MessageActionRegion = Contribution["region"];
export type MessageActionID<R extends MessageActionRegion> = Extract<Contribution, { region: R }>["id"];

// Each host projects just its own region. Selection may be narrower than the viewport.
export function useMessageActions<T>(
  project: (placements: PublicPlacements | undefined, form: UIPlacementFormFactor) => T, compact: boolean,
): T {
  return project(usePublicUIPlacements(), compact ? "compact" : "regular");
}

export function useMessageFooter() {
  return useMessageActions(resolveMessageFooterPlacements, useMedia(PHONE));
}

// Forward and image export can both hand a message back to the chat for picking.
export function useCanPickMessages() {
  return messageMoreVisibility(useMessageFooter(), "core/message.pick-for-forward", "context") !== "hidden";
}

// Keep menu keys stable for keyboard navigation. The three footer renderers share one binding.
const footerIDs = {
  copy: "core/message.copy",
  fork: "core/message.fork",
  quote: "core/message.quote",
  translate: "core/message.translate",
  pin: "core/message.pin",
  forward: "core/message.forward",
  "share-image": "core/message.share-image",
  star: "core/message.star",
  "save-prompt": "core/message.save-as-prompt",
  edit: "core/message.edit",
  select: "core/message.select-text",
  "scroll-to-top": "core/message.scroll-to-top",
  context: "core/message.use-as-context",
  delete: "core/message.delete",
} as const satisfies Record<string, MessageFooterEntryID>;

// Picking preserves its fixed order. Copy and Cancel remain available throughout a selection.
export type PickActionKey = "forward" | "copy" | "export";

export function pickActionVisible({ visibility }: ResolvedMessageFooterPlacements, key: PickActionKey) {
  return key === "copy" || visibility[footerIDs[key === "export" ? "share-image" : key]] !== "hidden";
}

export type MessageActionKey = keyof typeof footerIDs | "rewind" | "side-read" | "send-parent" | "promote-side" | "publish-review";

export function indexFooterActions<T extends { key: MessageActionKey }>(actions: readonly T[]) {
  const byId = new Map<MessageFooterEntryID, T>();
  const bindings: Partial<Record<MessageActionKey, MessageFooterEntryID>> = footerIDs;
  for (const action of actions) {
    const id = bindings[action.key];
    if (id && !byId.has(id)) byId.set(id, action);
  }
  return byId;
}
