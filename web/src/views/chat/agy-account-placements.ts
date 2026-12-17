// Pure projection for the optional AGY account-management shortcut (#34281 Phase 6B-1,
// Refs #28869). Aligns with recommendation_chat.go. The account selector itself is the
// essential model-picker path and stays visible; only the shortcut to the machine
// account-management destination is an optional entry and ships hidden for new hubs.
// Feeds without this region (older hubs / unadopted layouts) keep the shipped exposure.
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { projectUIPlacements, webUIPlacementScope, type UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../lib/ui-placements-wire";

export const AGY_ACCOUNTS_REGION = "core/model.agy-accounts" satisfies WebUIPlacementRegionID;

export const AGY_MANAGE_ACCOUNTS =
  "core/model.agy-manage-accounts" satisfies WebUIPlacementEntryID;

export const agyAccountPlacementBinding = {
  region: AGY_ACCOUNTS_REGION,
  entries: {
    [AGY_MANAGE_ACCOUNTS]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedAgyAccounts {
  showManageAccounts: boolean;
}

const LEGACY_AGY_ACCOUNTS: ProjectedAgyAccounts = { showManageAccounts: true };

/** Resolve the optional AGY account-management shortcut for the active form factor. */
export function projectAgyAccountPlacements(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedAgyAccounts {
  if (!placements) return LEGACY_AGY_ACCOUNTS;
  const bucket = projectUIPlacements(
    placements.layout,
    placements.recommendation,
    webUIPlacementScope(formFactor),
  ).find((item) => item.region_id === AGY_ACCOUNTS_REGION);
  if (!bucket) return LEGACY_AGY_ACCOUNTS;
  const visibility = new Map<string, UIPlacementVisibility>();
  for (const entry of bucket.entries ?? []) {
    if (!entry.binding?.hosts.includes("web") || !entry.visibility) continue;
    visibility.set(entry.id, entry.visibility);
  }
  return { showManageAccounts: visibility.get(AGY_MANAGE_ACCOUNTS) !== "hidden" };
}
