// @vitest-environment jsdom
// The auto-join rules behind their optional placement, from the first independent review of #34187 (docs/web/web.md
// "Auto-join rules"): with the placement off or not read, the Feishu bot's settings show none of the rules, ask the hub
// nothing about them and keep Join online meetings' description as it was; MeetingRules alone shows nothing for a
// hidden, unread, other-size or other-host placement, whatever the hub keeps. No real network, no timers.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeishuBotStatus } from "../../../lib/feishu-bot";
import type { MeetingBooking, MeetingRuleSet } from "../../../lib/meetings-wire";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementVisibility,
} from "../../../lib/ui-placements-wire";
import { legacyDetailModel } from "./compat/legacy-catalog-adapter";
import { MEETING_AUTO_JOIN, MEETING_AUTO_JOIN_REGION } from "./meeting-auto-join-placements";
import { withRule } from "./meeting-rules";

const layoutState = vi.hoisted(() => ({ placements: undefined as PublicPlacements | undefined }));
const botStatusResolvers = vi.hoisted(() => [] as Array<(s: FeishuBotStatus) => void>);
const fetchCalls = vi.hoisted(() => [] as string[]);

vi.mock("../../../lib/ui-placements-client", async (orig) => ({
  ...(await orig<typeof import("../../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => layoutState.placements,
}));

vi.mock("../../../lib/channels", async (orig) => ({
  ...(await orig<typeof import("../../../lib/channels")>()),
  bindChannel: () => new Promise(() => {}),
  forgetChannels: () => {},
  channelDetail: async () => ({
    id: "feishu",
    name: "Feishu",
    kind: "im",
    source: "builtin",
    installed: true,
    enabled: true,
    state: "connected",
    capabilities: {},
    bind: "fields",
    waiting: { answers: 0, asks: 0 },
  }),
}));

vi.mock("../../../lib/feishu-bot", async (orig) => ({
  ...(await orig<typeof import("../../../lib/feishu-bot")>()),
  botStatus: () => new Promise<FeishuBotStatus>((resolve) => botStatusResolvers.push(resolve)),
  updateBot: async (s: FeishuBotStatus) => s,
  pairBot: () => new Promise<FeishuBotStatus>(() => {}),
}));

vi.mock("../../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../../ui/atoms")>()),
  toast: vi.fn(),
}));

import { t } from "../../../i18n";
import { FeishuBotDetail } from "./FeishuBotSection";
import { MeetingRules } from "./MeetingRules";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

function makePlacements(
  visibility: UIPlacementVisibility | null,
  scope = "web:regular",
  hosts: string[] = ["web"],
): PublicPlacements | undefined {
  if (visibility === null) return undefined;
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("rev-1"),
      baseline: [],
      overrides: [],
    },
    recommendation: { digest: "digest-1", baseline: [] },
    effective: [
      {
        scope: uIPlacementScope(scope),
        region_id: uIPlacementRegionID(MEETING_AUTO_JOIN_REGION),
        entries: [{ id: uIPlacementID(MEETING_AUTO_JOIN), visibility, binding: { hosts } }],
      },
    ],
  };
}

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  layoutState.placements = undefined;
  botStatusResolvers.length = 0;
  fetchCalls.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    fetchCalls.push(url);
    return Response.json({});
  });
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});

describe("auto-join rules behind their placement", () => {
  it("keeps the Feishu bot settings as they were while the placement is off or not read", async () => {
    const manager = "assistant";
    const target = { kind: "builtin", id: "feishu-bot", channelId: "feishu", connectorId: "larkcli", manager } as const;
    const model = {
      ...legacyDetailModel({ kind: "service", id: target.id, manager }, true, () => {}, false),
      readConnectors: () => Promise.resolve([]),
    };
    const status: FeishuBotStatus = {
      enabled: true,
      app_id: "cli_test",
      domain: "https://open.feishu.cn",
      has_secret: true,
      configured: true,
      from_config: false,
      features: { main: true, cards: true, all_cards: false, pushes: false, sync: false, agents: false, reports: true, board: false, meetings: true },
      connected: true,
      owner: { name: "owner", paired_at: 1 },
      pairing: null,
    };

    for (const vis of [null, "hidden"] as const) {
      layoutState.placements = makePlacements(vis);
      fetchCalls.length = 0;
      botStatusResolvers.length = 0;

      await act(async () => root.render(<FeishuBotDetail manager={manager} resourceKey={target.id} target={target} model={model} />));
      await act(async () => botStatusResolvers[0](status));
      await act(async () => {});

      // Expand Advanced tuning where Join online meetings lives.
      const advButton = host.querySelector<HTMLButtonElement>(`[data-disclosure-row="feishu-advanced-tuning"] button[aria-expanded]`);
      expect(advButton).not.toBeNull();
      if (advButton?.getAttribute("aria-expanded") === "false") {
        await act(async () => advButton.click());
      }
      await act(async () => {});

      // 1. No rules controls or Skip buttons shown.
      expect(host.querySelector("[data-meeting-rules]")).toBeNull();
      expect(host.querySelector(`[data-ui-placement="${MEETING_AUTO_JOIN}"]`)).toBeNull();

      // 2. Zero calls to /meetings/rules, /meetings/bookings, or /meetings/upcoming.
      expect(fetchCalls.filter((u) => u.includes("/meetings/"))).toEqual([]);

      // 3. Join online meetings reads as it did: never "the auto-join rules below" while they are hidden.
      const meetingsSwitch = host.querySelector<HTMLButtonElement>(
        `[role="switch"][aria-label="${t("settings-feishubot.feature_meetings_title")}"]`,
      );
      expect(meetingsSwitch).not.toBeNull();
      const meetingsRow = meetingsSwitch!.parentElement!;
      expect(meetingsRow.textContent).not.toMatch(/auto-join rules|自动参会规则|自動参加ルール/i);
      expect(meetingsRow.textContent).toContain(t("settings-feishubot.feature_meetings_detail"));

      act(() => root.unmount());
      root = createRoot(host);
    }
  });

  it("names the rules in Join online meetings' description once their placement is on", async () => {
    const manager = "assistant";
    const target = { kind: "builtin", id: "feishu-bot", channelId: "feishu", connectorId: "larkcli", manager } as const;
    const model = {
      ...legacyDetailModel({ kind: "service", id: target.id, manager }, true, () => {}, false),
      readConnectors: () => Promise.resolve([]),
    };
    const status: FeishuBotStatus = {
      enabled: true, app_id: "cli_test", domain: "https://open.feishu.cn", has_secret: true, configured: true, from_config: false,
      features: { main: true, cards: true, all_cards: false, pushes: false, sync: false, agents: false, reports: true, board: false, meetings: true },
      connected: true, owner: { name: "owner", paired_at: 1 }, pairing: null,
    };
    layoutState.placements = makePlacements("pinned");
    await act(async () => root.render(<FeishuBotDetail manager={manager} resourceKey={target.id} target={target} model={model} />));
    await act(async () => botStatusResolvers[0](status));
    await act(async () => {});
    const advButton = host.querySelector<HTMLButtonElement>(`[data-disclosure-row="feishu-advanced-tuning"] button[aria-expanded]`);
    if (advButton?.getAttribute("aria-expanded") === "false") await act(async () => advButton.click());
    await act(async () => {});
    const meetingsSwitch = host.querySelector<HTMLButtonElement>(`[role="switch"][aria-label="${t("settings-feishubot.feature_meetings_title")}"]`);
    expect(meetingsSwitch!.parentElement!.textContent).toContain(t("settings-feishubot.feature_meetings_detail_with_rules"));
  });

  it("shows no rule or Skip and asks nothing for a hidden, unread, other-size or other-host placement", async () => {
    const calls: string[] = [];
    const OFF: MeetingRuleSet = { provider: "feishu" as never, rules: [{ kind: "organizer" }, { kind: "title" }, { kind: "accepted" }] };
    const booking: MeetingBooking = {
      id: "rule-b1" as never,
      provider: "feishu" as never,
      repeat: "once",
      source: "rule",
      rule: "organizer",
      title: "Sensitive Planning",
      created_at: "2026-12-15T08:00:00Z",
      next: { event_id: "ev-1" as never, start: "2026-12-16T09:00:00Z", end: "2026-12-16T10:00:00Z" },
    };
    const client = {
      managerId: "builtin",
      key: "adv8",
      read: async (path: string) => {
        calls.push(`GET ${path}`);
        if (path === "/meetings/rules") return { sets: [withRule(OFF, "organizer", { on: true })] };
        if (path === "/meetings/bookings") return { bookings: [booking] };
        return { providers: [{ provider: "feishu", calendar: "ready" }], events: [], until: "2026-12-16T09:00:00Z" };
      },
      request: async (path: string, m?: { method?: string }) => {
        calls.push(`${m?.method ?? "GET"} ${path}`);
        return {};
      },
    } as unknown as ScopedAssistantClient;

    const blockedCases: Array<[string, PublicPlacements | undefined]> = [
      ["unloaded", makePlacements(null)],
      ["hidden on regular", makePlacements("hidden", "web:regular", ["web"])],
      ["pinned only on compact", makePlacements("pinned", "web:compact", ["web"])],
      ["pinned only on ios host", makePlacements("pinned", "web:regular", ["ios"])],
    ];

    for (const [label, sheet] of blockedCases) {
      calls.length = 0;
      layoutState.placements = sheet;
      await act(async () => root.render(<MeetingRules client={client} joinOn />));
      await act(async () => {});
      expect(host.textContent, label).toBe("");
      expect(host.querySelector("[data-meeting-rules]"), label).toBeNull();
      expect(calls, label).toEqual([]);
      act(() => root.unmount());
      root = createRoot(host);
    }
  });
});
