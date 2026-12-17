// Pure projection for the checkpoint-fork candidate bar (#34281 Phase 6B-1, Refs #28869).
// Aligns with server/internal/assistant/uiplacements/uiplacementshttp/recommendation_chat.go.
//
// The bar is additionally gated by the beta `workspace_checkpoint_rewind` capability and by
// the existence of an active fork candidate. The two entries below govern the adopt/discard
// decisions. Both ship `hidden` for new hubs; when the feed has no bucket for this region
// (an older hub or an unadopted layout) the projection keeps the shipped capability-gated
// exposure, so an upgrade never removes a reachable action.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const CHECKPOINT_FORK_REGION =
  "core/conversation.checkpoint-fork" satisfies WebUIPlacementRegionID;

export const CHECKPOINT_FORK_ADOPT =
  "core/conversation.checkpoint-fork-adopt" satisfies WebUIPlacementEntryID;
export const CHECKPOINT_FORK_DISCARD =
  "core/conversation.checkpoint-fork-discard" satisfies WebUIPlacementEntryID;

export const checkpointForkPlacementBinding = {
  region: CHECKPOINT_FORK_REGION,
  entries: {
    [CHECKPOINT_FORK_ADOPT]: { defaultVisibility: "hidden" as UIPlacementVisibility },
    [CHECKPOINT_FORK_DISCARD]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedCheckpointFork {
  showAdopt: boolean;
  showDiscard: boolean;
}

// No projection feed: preserve the shipped beta-capability exposure.
const LEGACY_CHECKPOINT_FORK: ProjectedCheckpointFork = { showAdopt: true, showDiscard: true };

/** Resolve the adopt/discard visibility for the active Web form factor. */
export function projectCheckpointFork(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedCheckpointFork {
  if (!placements) return LEGACY_CHECKPOINT_FORK;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === CHECKPOINT_FORK_REGION);
  if (!bucket) return LEGACY_CHECKPOINT_FORK;
  const visibility = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    visibility.set(entry.id, entry.visibility);
  }
  return {
    showAdopt: visibility.get(CHECKPOINT_FORK_ADOPT) !== "hidden",
    showDiscard: visibility.get(CHECKPOINT_FORK_DISCARD) !== "hidden",
  };
}
