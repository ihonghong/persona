import { describe, expect, it } from "vitest";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, type UIPlacementVisibility } from "../../../lib/ui-placements-wire";
import { MEETING_AUTO_JOIN, MEETING_AUTO_JOIN_REGION, meetingAutoJoinPlacementBinding, projectMeetingAutoJoin } from "./meeting-auto-join-placements";

function sheet(entry?: { visibility: UIPlacementVisibility; hosts?: string[] }, scope = "web:regular"): PublicPlacements {
  return {
    layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("one"), baseline: [], overrides: [] },
    recommendation: { digest: "test", baseline: [] },
    effective: [{
      scope: uIPlacementScope(scope), region_id: uIPlacementRegionID(MEETING_AUTO_JOIN_REGION),
      entries: entry ? [{ id: uIPlacementID(MEETING_AUTO_JOIN), visibility: entry.visibility, binding: { hosts: entry.hosts ?? ["web"] } }] : [],
    }],
  };
}

describe("the auto-join rules' placement", () => {
  it("is one entry, hidden by default", () => {
    expect(meetingAutoJoinPlacementBinding.entries).toEqual({ [MEETING_AUTO_JOIN]: { defaultVisibility: "hidden" } });
  });

  it("keeps the rules hidden until the owner's layout shows them", () => {
    expect(projectMeetingAutoJoin(undefined, "regular").shown).toBe(false);
    expect(projectMeetingAutoJoin(sheet(), "regular").shown).toBe(false);
    expect(projectMeetingAutoJoin(sheet({ visibility: "hidden" }), "regular").shown).toBe(false);
    expect(projectMeetingAutoJoin(sheet({ visibility: "pinned", hosts: ["ios"] }), "regular").shown).toBe(false);
    expect(projectMeetingAutoJoin(sheet({ visibility: "pinned" }), "regular").shown).toBe(true);
  });

  it("reads the window's own size", () => {
    expect(projectMeetingAutoJoin(sheet({ visibility: "pinned" }, "web:regular"), "compact").shown).toBe(false);
    expect(projectMeetingAutoJoin(sheet({ visibility: "pinned" }, "web:compact"), "compact").shown).toBe(true);
  });
});
