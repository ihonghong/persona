import { onTestFinished, vi } from "vitest";
import * as client from "../lib/ui-placements-client";
import { WEB_UI_PLACEMENT_REGISTRY } from "../lib/ui-placements-registry";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../lib/ui-placements-wire";

export const composerModes = ["hidden", "pinned", "legacy"] as const;

// Include every optional public placement, even controls outside the composer that share its dock.
export function composerPlacements(mode: typeof composerModes[number]): client.PublicPlacements | undefined {
  if (mode === "legacy") return undefined;
  const regions = Object.values(WEB_UI_PLACEMENT_REGISTRY).flat();
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") },
      revision: uIPlacementRevision(mode), baseline: [], overrides: [],
    },
    recommendation: { digest: "test", baseline: [] },
    effective: ["web:regular", "web:compact"].flatMap((scope) => regions.flatMap((region) =>
      region.kind === "ordered_items" && region.owner === "ui_placements" ? [{
        scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(region.id),
        entries: region.entries.map((entry) => ({
          id: uIPlacementID(typeof entry === "string" ? entry : entry.id), visibility: mode, binding: { hosts: ["web"] },
        })),
      }] : [])),
  };
}

export function mockComposerPlacements(mode: typeof composerModes[number]) {
  const reader = vi.spyOn(client, "usePublicUIPlacements").mockReturnValue(composerPlacements(mode));
  onTestFinished(() => reader.mockRestore());
}
