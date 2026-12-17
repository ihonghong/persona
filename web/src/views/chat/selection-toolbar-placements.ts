// Pure projection for `core/message.selection-toolbar` (#28869 Phase 3-a2).
// Aligns strictly with server/internal/assistant/uiplacements/uiplacementshttp/recommendation.go.
// Falls back to bundled defaults when no snapshot is available or the region has not been adopted yet.
import { orderPlacementGroup } from "../../lib/ui-placements-effective";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { MessageActionID, MessageActionRegion } from "./message-action-model";
import { uIPlacementRegionID, type UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const SELECTION_TOOLBAR_REGION = uIPlacementRegionID("core/message.selection-toolbar" satisfies MessageActionRegion);

export type SelectionToolbarEntryID = MessageActionID<"core/message.selection-toolbar">;

// Declaration order is the shipped order for entries the hub has not adopted.
export const SELECTION_TOOLBAR_DEFAULTS: Readonly<Record<SelectionToolbarEntryID, UIPlacementVisibility>> = {
  "core/message.selection-copy": "pinned",
  "core/message.selection-share": "pinned",
  "core/message.selection-translate": "pinned",
  "core/message.selection-ask-on-side": "pinned",
  "core/message.selection-add-image": "pinned",
};

export const SELECTION_TOOLBAR_ENTRY_IDS = Object.keys(SELECTION_TOOLBAR_DEFAULTS) as readonly SelectionToolbarEntryID[];

export const selectionToolbarPlacementBinding = {
  region: "core/message.selection-toolbar" satisfies MessageActionRegion,
  entries: SELECTION_TOOLBAR_DEFAULTS,
} as const;

export interface ResolvedSelectionToolbarPlacements {
  /** True when `core/message.selection-toolbar` has live adopted Web placements. */
  live: boolean;
  visibility: Readonly<Record<SelectionToolbarEntryID, UIPlacementVisibility>>;
  order: readonly SelectionToolbarEntryID[];
  /** Visible entries in projected order (honoring explicit bucket.limit when set). */
  visible: readonly SelectionToolbarEntryID[];
}

const BUNDLED_FALLBACK: ResolvedSelectionToolbarPlacements = {
  live: false,
  visibility: SELECTION_TOOLBAR_DEFAULTS,
  order: SELECTION_TOOLBAR_ENTRY_IDS,
  visible: SELECTION_TOOLBAR_ENTRY_IDS,
};

/** Resolve `core/message.selection-toolbar` for the active Web form factor (`web:regular` / `web:compact`). */
export function resolveSelectionToolbarPlacements(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ResolvedSelectionToolbarPlacements {
  if (!placements) return BUNDLED_FALLBACK;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === SELECTION_TOOLBAR_REGION);
  if (!bucket?.entries?.length) return BUNDLED_FALLBACK;

  const liveById = new Map<SelectionToolbarEntryID, UIPlacementVisibility>();
  for (const entry of bucket.entries) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    if (!Object.hasOwn(SELECTION_TOOLBAR_DEFAULTS, entry.id)) continue;
    const id = entry.id as SelectionToolbarEntryID;
    liveById.set(id, entry.visibility);
  }
  if (!liveById.size) return BUNDLED_FALLBACK;

  const order = orderPlacementGroup(SELECTION_TOOLBAR_ENTRY_IDS, liveById);
  const visibility = { ...SELECTION_TOOLBAR_DEFAULTS };
  for (const [id, vis] of liveById) visibility[id] = vis;

  const limit = bucket.limit !== undefined && bucket.limit >= 0 ? bucket.limit : undefined;
  const allVisible = order.filter((id) => visibility[id] !== "hidden");
  const visible = limit === undefined ? allVisible : allVisible.slice(0, limit);

  return {
    live: true,
    visibility,
    order,
    visible,
  };
}

/** CommentBar draws this required field directly alongside the projected selection actions. */
export const SELECTION_SAVE_ENTRY = "protected/selection.save";

/** A row of the menu over selected words (#31799): a projected toolbar entry or the comment field. */
export type SelectionMenuEntryID = SelectionToolbarEntryID | typeof SELECTION_SAVE_ENTRY;

// What a row does to the words: take them away (copy, share), ask about them (translate, side question), or comment on
// them (the note, its images). A divider goes where the kind changes, so a reordered layout still reads in groups.
const MENU_KIND: Readonly<Record<SelectionMenuEntryID, number>> = {
  "core/message.selection-copy": 0,
  "core/message.selection-share": 0,
  "core/message.selection-translate": 1,
  "core/message.selection-ask-on-side": 1,
  [SELECTION_SAVE_ENTRY]: 2,
  "core/message.selection-add-image": 2,
};

/** The rows of the menu over selected words (#31799), the only source of them: the projected entries the toolbar
 *  offers, in the projected order (`visible` from resolveSelectionToolbarPlacements), with the comment field before Add
 *  images (last when images are not offered), and a divider before a row whose kind differs from the one above it. */
export function selectionMenuEntries(
  visible: readonly SelectionToolbarEntryID[],
  offered: (id: SelectionToolbarEntryID) => boolean,
): { id: SelectionMenuEntryID; divider: boolean }[] {
  const ids: SelectionMenuEntryID[] = visible.filter(offered);
  const image = ids.indexOf("core/message.selection-add-image");
  ids.splice(image < 0 ? ids.length : image, 0, SELECTION_SAVE_ENTRY);
  return ids.map((id, i) => ({ id, divider: i > 0 && MENU_KIND[id] !== MENU_KIND[ids[i - 1]!] }));
}
