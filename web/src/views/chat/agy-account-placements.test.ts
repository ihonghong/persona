import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";
import {
  AGY_MANAGE_ACCOUNTS,
  AGY_ACCOUNTS_REGION,
  agyAccountPlacementBinding,
  projectAgyAccountPlacements,
} from "./agy-account-placements";

function bucket(visibility: Record<string, "hidden" | "pinned" | "more">): UIPlacementBucket {
  return {
    scope: "web:regular",
    region_id: AGY_ACCOUNTS_REGION,
    entries: Object.entries(visibility).map(([id, value]) => ({
      id,
      visibility: value,
      binding: { hosts: ["web"] },
    })),
  } as unknown as UIPlacementBucket;
}

function placements(regions: UIPlacementBucket[]): PublicPlacements {
  return {
    layout: { baseline: regions, overrides: [] },
    recommendation: { baseline: regions },
  } as unknown as PublicPlacements;
}

describe("agy account placements", () => {
  it("declares the manage shortcut hidden by default", () => {
    expect(agyAccountPlacementBinding.region).toBe(AGY_ACCOUNTS_REGION);
    expect(agyAccountPlacementBinding.entries[AGY_MANAGE_ACCOUNTS]?.defaultVisibility).toBe("hidden");
  });

  it("keeps the shipped manage entry on feeds without the region", () => {
    expect(projectAgyAccountPlacements(undefined, "regular")).toEqual({ showManageAccounts: true });
    expect(projectAgyAccountPlacements(placements([]), "regular")).toEqual({ showManageAccounts: true });
  });

  it("hides the manage shortcut when the catalog default is hidden", () => {
    const feed = placements([bucket({ [AGY_MANAGE_ACCOUNTS]: "hidden" })]);
    expect(projectAgyAccountPlacements(feed, "regular")).toEqual({ showManageAccounts: false });
  });
});
