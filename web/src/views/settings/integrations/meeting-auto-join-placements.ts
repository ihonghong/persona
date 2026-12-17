// Pure runtime projection for `core/settings.meeting-auto-join`: the Feishu bot's auto-join rules for meetings
// (MeetingRules.tsx, under Join online meetings in Settings › the Feishu bot). It is one optional entry, hidden until
// the owner turns it on in Settings › Labs (views/settings/labs-meeting-auto-join.ts, which writes this placement);
// every control of the rules is bound to it, so none of them shows while it is hidden. A hub whose catalog does not
// publish the entry yet, or placements not read yet, keep it hidden. The rules themselves stay as the hub keeps them:
// hiding the entry hides their settings, never turns a rule off.
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { effectiveUIPlacements } from "../../../lib/ui-placements-effective";
import { webUIPlacementScope, type UIPlacementFormFactor } from "../../../lib/ui-placements-projection";
import type { WebUIPlacementEntryID, WebUIPlacementRegionID } from "../../../lib/ui-placements-registry";
import type { UIPlacementVisibility } from "../../../lib/ui-placements-wire";

export const MEETING_AUTO_JOIN_REGION = "core/settings.meeting-auto-join" satisfies WebUIPlacementRegionID;
export const MEETING_AUTO_JOIN = "module/lark/meeting-auto-join" satisfies WebUIPlacementEntryID;

export const meetingAutoJoinPlacementBinding = {
  region: MEETING_AUTO_JOIN_REGION,
  entries: {
    [MEETING_AUTO_JOIN]: { defaultVisibility: "hidden" as UIPlacementVisibility },
  },
} as const;

export interface ProjectedMeetingAutoJoin {
  /** The rules' settings and their controls show. */
  shown: boolean;
}

export function projectMeetingAutoJoin(
  placements: PublicPlacements | undefined,
  formFactor: UIPlacementFormFactor,
): ProjectedMeetingAutoJoin {
  // Hidden unless the owner's layout says otherwise, also before the placements are read and on a hub without the entry.
  const vis = new Map<string, UIPlacementVisibility>([[MEETING_AUTO_JOIN, "hidden"]]);
  const bucket = effectiveUIPlacements(placements, webUIPlacementScope(formFactor))
    .find((item) => item.region_id === MEETING_AUTO_JOIN_REGION);
  for (const entry of bucket?.entries ?? []) {
    if (entry.id === MEETING_AUTO_JOIN && entry.visibility && entry.binding?.hosts.includes("web")) vis.set(entry.id, entry.visibility);
  }
  return { shown: vis.get(MEETING_AUTO_JOIN) !== "hidden" };
}
