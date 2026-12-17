import { expect, expectTypeOf, it } from "vitest";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket,
} from "../../lib/ui-placements-wire";
import { projectSidebarFooter, SIDEBAR_FOOTER_REGION, NAV_SIDEBAR_USAGE } from "../sidebar-placements";
import {
  CONVERSATION_TASK_TRAY_BAR, CONVERSATION_TASK_TRAY_REGION, projectConversationTaskTray,
} from "../assistant/conversation-task-tray-placements";
import { shellProjection, type ShellContribution, type ShellHost } from "../../core/ui-contracts";
import type { RootOverlay } from "./root-overlays";

type Root = Extract<ShellHost, { role: "root-overlay" }>;
const surfaces = ["core/shell.side-panel", "core/shell.split-stage", "core/shell.assistant-tray", "core/shell.usage-popover"] as const;
const palette = "core/shell.search-and-command-palette";
const search = "core/shell.palette-files";
const owner = { kind: "hub_public" as const, hub_scope: "example", manager_id: uIPlacementManagerID("default") };

it("keeps the four surfaces independent of the palette's optional entries", () => {
  expectTypeOf<Root["region"]>().toEqualTypeOf<typeof surfaces[number] | typeof palette>();
  expectTypeOf<Extract<ShellContribution, { role: "root-overlay"; region: typeof surfaces[number] }>["id"]>().toBeNever();
  expectTypeOf<RootOverlay<typeof palette>>().not.toExtend<RootOverlay<"core/shell.split-stage">>();
  for (const region of [...surfaces, palette] as const) expect(shellProjection(undefined, "regular", region)).toBeUndefined();
});

it.each(["hidden", "pinned"] as const)("projects %s choices without inventing a whole-surface switch", (visibility) => {
  const baseline: UIPlacementBucket[] = [
    [palette, search], [SIDEBAR_FOOTER_REGION, NAV_SIDEBAR_USAGE], [CONVERSATION_TASK_TRAY_REGION, CONVERSATION_TASK_TRAY_BAR],
  ].map(([region, id]) => ({
    scope: uIPlacementScope("global"), region_id: uIPlacementRegionID(region),
    entries: [{ id: uIPlacementID(id), visibility, binding: { hosts: ["web"] } }],
  }));
  const legacy = {
    layout: { owner, revision: uIPlacementRevision("one"), baseline, overrides: [] },
    recommendation: { digest: "test", baseline },
  };
  const effective = baseline.map((b) => ({ ...b, scope: uIPlacementScope("web:regular") }));
  for (const snapshot of [legacy, { ...legacy, effective }]) {
    for (const region of surfaces) expect(shellProjection(snapshot, "regular", region)).toBeUndefined();
    expect(shellProjection(snapshot, "regular", palette)?.entries).toEqual(baseline[0].entries);
    expect(projectSidebarFooter(snapshot, "regular").showUsage).toBe(visibility === "pinned");
    expect(projectConversationTaskTray(snapshot, "regular").showBar).toBe(visibility === "pinned");
  }
  // A recommendation alone (fresh install or upgrade) grants no new entry.
  const fresh = { ...legacy, layout: { ...legacy.layout, baseline: [] } };
  expect(shellProjection(fresh, "regular", palette)).toBeUndefined();
  expect(projectSidebarFooter(fresh, "regular")).toEqual(projectSidebarFooter(undefined, "regular"));
  expect(projectConversationTaskTray(fresh, "regular")).toEqual(projectConversationTaskTray(undefined, "regular"));
});
