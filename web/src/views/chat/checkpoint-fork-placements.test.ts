import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementBucket } from "../../lib/ui-placements-wire";
import {
  CHECKPOINT_FORK_ADOPT,
  CHECKPOINT_FORK_DISCARD,
  CHECKPOINT_FORK_REGION,
  checkpointForkPlacementBinding,
  projectCheckpointFork,
} from "./checkpoint-fork-placements";

function bucket(visibility: Record<string, "hidden" | "pinned" | "more">): UIPlacementBucket {
  return {
    scope: "web:regular",
    region_id: CHECKPOINT_FORK_REGION,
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

describe("checkpoint fork placements", () => {
  it("declares both decisions hidden by default in the typed binding", () => {
    expect(checkpointForkPlacementBinding.region).toBe(CHECKPOINT_FORK_REGION);
    expect(checkpointForkPlacementBinding.entries[CHECKPOINT_FORK_ADOPT]?.defaultVisibility).toBe("hidden");
    expect(checkpointForkPlacementBinding.entries[CHECKPOINT_FORK_DISCARD]?.defaultVisibility).toBe("hidden");
  });

  it("keeps the shipped exposure when the feed has no region (older hub)", () => {
    expect(projectCheckpointFork(undefined, "regular")).toEqual({ showAdopt: true, showDiscard: true });
    expect(projectCheckpointFork(placements([]), "regular")).toEqual({ showAdopt: true, showDiscard: true });
  });

  it("hides both decisions when the catalog defaults are hidden", () => {
    const feed = placements([bucket({
      [CHECKPOINT_FORK_ADOPT]: "hidden",
      [CHECKPOINT_FORK_DISCARD]: "hidden",
    })]);
    expect(projectCheckpointFork(feed, "regular")).toEqual({ showAdopt: false, showDiscard: false });
  });

  it("projects each decision independently", () => {
    const feed = placements([bucket({
      [CHECKPOINT_FORK_ADOPT]: "pinned",
      [CHECKPOINT_FORK_DISCARD]: "hidden",
    })]);
    expect(projectCheckpointFork(feed, "regular")).toEqual({ showAdopt: true, showDiscard: false });
  });
});
