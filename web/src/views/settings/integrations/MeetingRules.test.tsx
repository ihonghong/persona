// @vitest-environment jsdom
// The auto-join rules under the Feishu bot's Join online meetings (docs/web/web.md "Auto-join rules"; MeetingRules.tsx,
// meeting-rules.ts): inactive and saying why while joining is off; every rule off by default; a switch sends the whole
// set at once and a refusal puts back what the hub keeps; the title rule asks for a word before it is turned on; the
// exclusions; the meetings the rules booked, each with Skip; hidden on a hub without rules, and a failed read offers a
// retry, never an empty list.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../../i18n";
import { ApiError } from "../../../lib/api";
import type { MeetingBooking, MeetingRuleSet } from "../../../lib/meetings-wire";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import type { PublicPlacements } from "../../../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope, type UIPlacementVisibility } from "../../../lib/ui-placements-wire";
import { MEETING_AUTO_JOIN, MEETING_AUTO_JOIN_REGION } from "./meeting-auto-join-placements";
import { keywordsProblem, parseKeywords, ruleMatches, withRule } from "./meeting-rules";

type Route = (body: Record<string, unknown> | undefined) => unknown;
const hub = vi.hoisted(() => ({ routes: new Map<string, Route>(), calls: [] as Array<{ method: string; path: string; body?: Record<string, unknown> }> }));
const toasts = vi.hoisted(() => [] as string[]);

/** The bot's assistant, as the settings page hands it over: every request goes through it. */
async function call(method: string, path: string, json?: unknown) {
  const body = json as Record<string, unknown> | undefined;
  hub.calls.push({ method, path, body });
  const route = hub.routes.get(`${method} ${path}`);
  if (!route) throw new Error(`no route ${method} ${path}`);
  const out = await route(body);
  if (out instanceof Error) throw out;
  return out;
}
const client = {
  managerId: "builtin", key: "test",
  read: (path: string) => call("GET", path),
  request: (path: string, mutation?: { method: string; json?: unknown }) => call(mutation?.method ?? "GET", path, mutation?.json),
} as unknown as ScopedAssistantClient;
/** The owner's layout as the hub serves it: the rules' placement shown (pinned) or hidden, or none read yet. */
const layout = vi.hoisted(() => ({ placements: undefined as unknown }));
function placements(visibility: UIPlacementVisibility | null): PublicPlacements | undefined {
  if (visibility === null) return undefined;
  return {
    layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") }, revision: uIPlacementRevision("one"), baseline: [], overrides: [] },
    recommendation: { digest: "test", baseline: [] },
    effective: [{ scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID(MEETING_AUTO_JOIN_REGION),
      entries: [{ id: uIPlacementID(MEETING_AUTO_JOIN), visibility, binding: { hosts: ["web"] } }] }],
  };
}
vi.mock("../../../lib/ui-placements-client", async (orig) => ({
  ...(await orig<typeof import("../../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => layout.placements,
}));
vi.mock("../../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../../ui/atoms")>()), toast: (text: string) => void toasts.push(text) }));

const { MeetingRules } = await import("./MeetingRules");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (hours: number) => new Date(Date.now() + hours * 3_600_000).toISOString();
const OFF: MeetingRuleSet = { provider: "feishu" as never, rules: [{ kind: "organizer" }, { kind: "title" }, { kind: "accepted" }] };
const match = (id: string, title: string, hours: number, rule: MeetingBooking["rule"] = "organizer"): MeetingBooking => ({
  id: id as never, provider: "feishu" as never, repeat: "once", source: "rule", rule, title, created_at: at(-1),
  next: { event_id: `${id}-ev` as never, start: at(hours), end: at(hours + 1) },
});
const OWNERS: MeetingBooking = { id: "own" as never, provider: "feishu" as never, repeat: "once", source: "owner", title: "Mine", created_at: at(-1), next: { start: at(3) } };

let host: HTMLDivElement;
let root: Root;
const q = <T extends Element = HTMLElement>(sel: string) => document.querySelector(sel) as T | null;
const flush = () => act(async () => {});
const sw = (label: string) => q<HTMLButtonElement>(`[role="switch"][aria-label="${label}"]`);
const button = (text: string) => [...document.querySelectorAll("button")].find((b) => b.textContent === text) as HTMLButtonElement | undefined;
const answer = (route: string, out: unknown | Route) => hub.routes.set(route, typeof out === "function" ? (out as Route) : () => out);
const puts = () => hub.calls.filter((c) => c.method === "PUT");
/** The field its <label> names. */
const field = (label: string) => {
  const l = [...document.querySelectorAll("label")].find((x) => x.textContent === label)!;
  return document.getElementById(l.htmlFor) as HTMLInputElement;
};

async function show(joinOn = true) {
  await act(async () => root.render(<MeetingRules client={client} joinOn={joinOn} />));
  await flush();
}

function typeInto(input: HTMLInputElement, value: string) {
  const set = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  set.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}

beforeEach(() => {
  layout.placements = placements("pinned"); // the owner turned the rules on in Settings › Labs
  hub.routes.clear();
  hub.calls.length = 0;
  toasts.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  answer("GET /meetings/rules", { sets: [OFF] });
  answer("GET /meetings/bookings", { bookings: [] });
  answer("GET /meetings/upcoming?days=1", { providers: [{ provider: "feishu", calendar: "ready" }], events: [], until: at(24) });
  answer("PUT /meetings/rules", (body: Record<string, unknown> | undefined) => body);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("auto-join rules", () => {
  it("shows nothing and asks the hub nothing while the placement is hidden, and everything once it is on", async () => {
    for (const hidden of [null, "hidden"] as const) {
      layout.placements = placements(hidden);
      await show();
      expect(host.textContent).toBe("");
      expect(q("[data-meeting-rules]")).toBeNull();
      expect(hub.calls).toEqual([]);
      await show(false);
      expect(host.textContent).toBe("");
    }
    layout.placements = placements("pinned");
    await show();
    expect(sw(t("settings-feishubot.rules_organizer"))).not.toBeNull();
    expect(host.textContent).toContain(t("settings-feishubot.rules_intro"));
    expect(hub.calls.map((c) => `${c.method} ${c.path}`)).toContain("GET /meetings/rules");
  });

  it("lists the rules' meetings with Skip only under the placement", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/bookings", { bookings: [match("b1", "Planning", 2)] });
    await show();
    expect(button(t("settings-feishubot.rules_skip"))).toBeDefined();
    layout.placements = placements("hidden");
    await show();
    expect(button(t("settings-feishubot.rules_skip"))).toBeUndefined();
    expect(host.textContent).not.toContain("Planning");
  });

  it("is inactive and says why while Join online meetings is off, asking the hub nothing", async () => {
    await show(false);
    expect(host.textContent).toContain(t("settings-feishubot.rules_needs_join"));
    expect(q('[role="switch"]')).toBeNull();
    expect(hub.calls).toEqual([]);
  });

  it("shows every rule off by default, private and unanswered meetings skipped, and no meetings list", async () => {
    await show();
    for (const key of ["rules_organizer", "rules_title", "rules_accepted"]) {
      expect(sw(t(`settings-feishubot.${key}`))?.getAttribute("aria-checked")).toBe("false");
    }
    expect(sw(t("settings-feishubot.rules_skip_private"))?.getAttribute("aria-checked")).toBe("true");
    expect(sw(t("settings-feishubot.rules_skip_unanswered"))?.getAttribute("aria-checked")).toBe("true");
    expect(host.textContent).toContain(t("settings-feishubot.rules_declined"));
    expect(q("[data-rules-matches]")).toBeNull();
    expect(hub.calls.some((c) => c.path.startsWith("/meetings/upcoming"))).toBe(false); // no rule on: the calendar is not read
  });

  it("turns a rule on at once, sending the whole set", async () => {
    await show();
    await act(async () => sw(t("settings-feishubot.rules_organizer"))!.click());
    await flush();
    expect(puts()).toHaveLength(1);
    expect(puts()[0].body).toEqual({ ...OFF, rules: [{ kind: "organizer", on: true }, { kind: "title" }, { kind: "accepted" }] });
    expect(sw(t("settings-feishubot.rules_organizer"))?.getAttribute("aria-checked")).toBe("true");
    expect(q("[data-rules-matches]")?.textContent).toContain(t("settings-feishubot.rules_no_matches"));
  });

  it("puts back what the hub keeps when it refuses a change, and says so", async () => {
    let release!: () => void;
    answer("PUT /meetings/rules", () => new Promise((resolve) => {
      release = () => resolve(new ApiError(503, "The meetings cannot be kept now.", { error: "The meetings cannot be kept now.", code: "unavailable" }));
    }));
    await show();
    await act(async () => sw(t("settings-feishubot.rules_accepted"))!.click());
    expect(sw(t("settings-feishubot.rules_accepted"))?.getAttribute("aria-checked")).toBe("true"); // shown at once
    await act(async () => release());
    await flush();
    expect(sw(t("settings-feishubot.rules_accepted"))?.getAttribute("aria-checked")).toBe("false");
    expect(toasts.join(" ")).toContain("The meetings cannot be kept now");
  });

  it("asks for a word before the title rule is turned on, then sends it with the words", async () => {
    await show();
    await act(async () => sw(t("settings-feishubot.rules_title"))!.click());
    expect(puts()).toHaveLength(0);
    expect(host.textContent).toContain(t("settings-feishubot.rules_keywords_needed"));
    const input = field(t("settings-feishubot.rules_keywords"));
    const save = () => [...input.closest("[data-row]")!.querySelectorAll("button")].find((b) => b.textContent === t("settings-feishubot.rules_save"))!;
    expect(save().disabled).toBe(true);
    await act(async () => typeInto(input, "Review, weekly  sync, review"));
    await act(async () => save().click());
    await flush();
    expect(puts()).toHaveLength(1);
    expect(puts()[0].body?.rules).toEqual([{ kind: "organizer" }, { kind: "title", on: true, keywords: ["Review", "weekly sync"] }, { kind: "accepted" }]);
    expect(sw(t("settings-feishubot.rules_title"))?.getAttribute("aria-checked")).toBe("true");
  });

  it("refuses a keyword list the hub would refuse before sending it", async () => {
    await show();
    const input = field(t("settings-feishubot.rules_exclude"));
    await act(async () => typeInto(input, "x".repeat(41)));
    expect(host.textContent).toContain(t("settings-feishubot.rules_keywords_over_length"));
    const save = [...input.closest("[data-row]")!.querySelectorAll("button")].find((b) => b.textContent === t("settings-feishubot.rules_save"))!;
    expect(save.disabled).toBe(true);
    await act(async () => typeInto(input, "1:1, Interview"));
    await act(async () => {
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await flush();
    expect(puts()[0].body?.exclude_keywords).toEqual(["1:1", "Interview"]);
  });

  it("lets private and unanswered meetings in when the owner turns their skip off", async () => {
    await show();
    await act(async () => sw(t("settings-feishubot.rules_skip_private"))!.click());
    await flush();
    expect(puts()[0].body?.include_private).toBe(true);
    await act(async () => sw(t("settings-feishubot.rules_skip_unanswered"))!.click());
    await flush();
    expect(puts()[1].body).toMatchObject({ include_private: true, include_unanswered: true });
  });

  it("lists the meetings the rules booked with why, and skips one at once", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/bookings", { bookings: [match("b1", "Planning", 2), OWNERS, match("b2", "Budget review", 26, "title")] });
    let skipped = "";
    answer("POST /meetings/bookings/b1/skip", () => {
      skipped = "b1";
      return { ...match("b1", "Planning", 2), next: undefined };
    });
    await show();
    const list = q("[data-rules-matches]")!;
    expect(list.textContent).toContain("Planning");
    expect(list.textContent).toContain(t("settings-feishubot.rules_match_organizer"));
    expect(list.textContent).toContain(t("settings-feishubot.rules_match_title"));
    expect(list.textContent).not.toContain("Mine"); // the owner's own booking is not a rule's
    const row = [...list.querySelectorAll("[data-row]")].find((r) => r.textContent?.includes("Planning"))!;
    await act(async () => (row.querySelector("button") as HTMLButtonElement).click());
    expect(q("[data-rules-matches]")!.textContent).not.toContain("Planning");
    await flush();
    expect(skipped).toBe("b1");
  });

  it("brings a skipped meeting back when the hub refuses the skip", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/bookings", { bookings: [match("b1", "Planning", 2)] });
    answer("POST /meetings/bookings/b1/skip", () => new ApiError(503, "Try again later.", { error: "Try again later.", code: "unavailable" }));
    await show();
    await act(async () => button(t("settings-feishubot.rules_skip"))!.click());
    await flush();
    expect(toasts.join(" ")).toContain("Try again later");
    expect(q("[data-rules-matches]")!.textContent).toContain("Planning");
  });

  it("says when the calendar cannot be read for the rules", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/upcoming?days=1", { providers: [{ provider: "feishu", calendar: "needs_grant" }], events: [], until: at(24) });
    await show();
    expect(q("[data-rules-matches]")!.textContent).toContain(t("settings-feishubot.rules_calendar_needed"));
  });

  it("shows nothing on a hub without rules, and a retry when the read failed", async () => {
    answer("GET /meetings/rules", () => new ApiError(404, "404 page not found", {}));
    await show();
    expect(host.textContent).toBe("");
    act(() => root.unmount());
    root = createRoot(host);
    answer("GET /meetings/rules", () => new ApiError(503, "unavailable", { error: "unavailable", code: "unavailable" }));
    await show();
    expect(host.textContent).toContain(t("settings-feishubot.rules_failed"));
    answer("GET /meetings/rules", { sets: [OFF] });
    await act(async () => button(t("settings-feishubot.rules_retry"))!.click());
    await flush();
    expect(sw(t("settings-feishubot.rules_organizer"))).not.toBeNull();
  });
});

describe("auto-join rules: the details", () => {
  it("asks whether the calendar can be read once the first rule is turned on here", async () => {
    answer("GET /meetings/upcoming?days=1", { providers: [{ provider: "feishu", calendar: "needs_grant" }], events: [], until: at(24) });
    await show();
    expect(hub.calls.some((c) => c.path.startsWith("/meetings/upcoming"))).toBe(false);
    await act(async () => sw(t("settings-feishubot.rules_organizer"))!.click());
    await flush();
    await flush();
    expect(hub.calls.filter((c) => c.path.startsWith("/meetings/upcoming"))).toHaveLength(1);
    expect(q("[data-rules-matches]")!.textContent).toContain(t("settings-feishubot.rules_calendar_needed"));
  });

  it("says when this server cannot read the calendar at all, apart from asking to allow it", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/upcoming?days=1", { providers: [{ provider: "feishu", calendar: "unavailable" }], events: [], until: at(24) });
    await show();
    const list = q("[data-rules-matches]")!.textContent;
    expect(list).toContain(t("settings-feishubot.rules_calendar_unavailable"));
    expect(list).not.toContain(t("settings-feishubot.rules_calendar_needed"));
  });

  it("sends nothing when the title rule is turned on and off again before it had a word", async () => {
    await show();
    await act(async () => sw(t("settings-feishubot.rules_title"))!.click());
    await act(async () => sw(t("settings-feishubot.rules_title"))!.click());
    await flush();
    expect(puts()).toHaveLength(0);
    expect(sw(t("settings-feishubot.rules_title"))?.getAttribute("aria-checked")).toBe("false");
  });

  it("holds Skip while a change is being saved", async () => {
    answer("GET /meetings/rules", { sets: [withRule(OFF, "organizer", { on: true })] });
    answer("GET /meetings/bookings", { bookings: [match("b1", "Planning", 2)] });
    let release!: () => void;
    answer("PUT /meetings/rules", (body: Record<string, unknown> | undefined) => new Promise((resolve) => { release = () => resolve(body); }));
    await show();
    expect(button(t("settings-feishubot.rules_skip"))!.disabled).toBe(false);
    await act(async () => sw(t("settings-feishubot.rules_accepted"))!.click());
    expect(button(t("settings-feishubot.rules_skip"))!.disabled).toBe(true);
    await act(async () => release());
    await flush();
    expect(button(t("settings-feishubot.rules_skip"))!.disabled).toBe(false);
  });
});

describe("meeting-rules helpers", () => {
  it("reads keywords split by any script's commas, without repeats", () => {
    expect(parseKeywords(" Review，周会、 review ;; weekly   sync ")).toEqual(["Review", "周会", "weekly sync"]);
    expect(parseKeywords("")).toEqual([]);
    expect(keywordsProblem(Array.from({ length: 21 }, (_, i) => `w${i}`))).toBe("count");
    expect(keywordsProblem(["x".repeat(41)])).toBe("length");
    expect(keywordsProblem(["ok"])).toBe("");
  });

  it("keeps every known rule once, in order", () => {
    const set = withRule({ provider: "feishu" as never, rules: [{ kind: "accepted", on: true }] }, "title", { on: true, keywords: ["x"] });
    expect(set.rules).toEqual([{ kind: "organizer" }, { kind: "title", on: true, keywords: ["x"] }, { kind: "accepted", on: true }]);
  });

  it("lists only the rules' bookings with a meeting", () => {
    const withoutNext = { ...match("b3", "Gone", 1), next: undefined };
    expect(ruleMatches([match("b1", "A", 1), OWNERS, withoutNext]).map((b) => b.id)).toEqual(["b1"]);
  });
});
