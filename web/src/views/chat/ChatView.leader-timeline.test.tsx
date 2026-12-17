// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { applyCompleteSessions, getState, patchAssistant, reset } from "../../lib/store";
import type { Item, Session } from "../../lib/types";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  type UIPlacementEntry,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  CONVERSATION_CHROME_REGION,
  CONVERSATION_GOAL_BAR,
  CONVERSATION_LEADER_TIMELINE,
  CONVERSATION_NAV_RAIL,
  CONVERSATION_PINNED_ANCHOR_BAR,
  CONVERSATION_QUEUE_STRIP,
  CONVERSATION_RELATION_BAR,
  CONVERSATION_RUNNING_STATUS_BAR,
  CONVERSATION_TOPICS_BAR,
} from "./conversation-chrome-placements";
import { forgetExpanded } from "./expanded";

await initI18n("en");

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const placementState = vi.hoisted(() => ({
  snapshot: undefined as PublicPlacements | undefined,
  listeners: new Set<() => void>(),
}));
vi.mock("../../lib/ui-placements-client", async (load) => {
  const actual = await load<typeof import("../../lib/ui-placements-client")>();
  const { useSyncExternalStore } = await import("react");
  const subscribe = (listener: () => void) => {
    placementState.listeners.add(listener);
    return () => { placementState.listeners.delete(listener); };
  };
  return {
    ...actual,
    usePublicUIPlacements: () => useSyncExternalStore(subscribe, () => placementState.snapshot, () => placementState.snapshot),
    usePublicUIPlacementsReadOnly: () => undefined,
  };
});

const transcript = vi.hoisted(() => ({ items: [] as Item[] }));
vi.mock("./useTranscript", () => ({
  useTranscript: () => ({
    items: transcript.items, loading: false, firstRead: true, error: "", hasMore: false,
    streaming: "", history: "leader-history", reload: vi.fn(), loadEarlier: vi.fn(), expandFold: vi.fn(),
  }),
}));
vi.mock("./Composer", async (load) => ({ ...await load<typeof import("./Composer")>(), Composer: () => null }));
vi.mock("../../lib/panel", async (load) => ({ ...await load<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView, Header } = await import("./ChatView");
const { ReadOnlyChatView } = await import("./ReadOnlyChatView");
const MID = "hub";
const SID = "direction-leader";
const OTHER = "other-direction-leader";
const NORMAL = "s1";
const row: Session = { machine_id: MID, session_id: SID, title: "Direction", cwd: "/example", status: "idle", state: "idle", assistant: true };
const otherRow: Session = { ...row, session_id: OTHER, title: "Other direction" };
const normalRow: Session = { ...row, session_id: NORMAL, title: "Regular chat" };
const at = "2026-12-15T12:00:00Z";
const routine: Item = {
  id: "routine#0", seq: 1, ts: at, role: "user", kind: "text", text: "Routine scheduled input",
  injected: { kind: "followup", state: "daily", title: "Routine check", line: "Routine check started" },
  source: { kind: "patrol", title: "Routine check" },
};
const routineAnswer: Item = { id: "routine-answer#0", seq: 2, ts: at, role: "assistant", kind: "text", text: "Routine answer remains reachable" };
const sourceOnlyWarning: Item = {
  id: "source-only#0", seq: 3, ts: at, role: "user", kind: "text", text: "Historical event with unknown severity",
  source: { kind: "extension", title: "Legacy monitor" },
};

const owner = { kind: "hub_public" as const, hub_scope: "test-hub", manager_id: uIPlacementManagerID("assistant") };
const webEntry = (id: string, visibility: UIPlacementVisibility): UIPlacementEntry => ({
  id: uIPlacementID(id), visibility, binding: { hosts: ["web"] },
});

function makeChromePlacements(
  mode: "unadopted" | "hidden" | "pinned" | "old-hub",
): PublicPlacements {
  const region_id = uIPlacementRegionID(CONVERSATION_CHROME_REGION);
  if (mode === "old-hub") {
    return {
      layout: { owner, revision: uIPlacementRevision("rev-old"), baseline: [], overrides: [] },
      recommendation: { digest: "digest-old", baseline: [] },
    };
  }
  const baseEntries = [
    webEntry(CONVERSATION_NAV_RAIL, "pinned"),
    webEntry(CONVERSATION_RELATION_BAR, "pinned"),
    webEntry(CONVERSATION_TOPICS_BAR, "pinned"),
    webEntry(CONVERSATION_PINNED_ANCHOR_BAR, "pinned"),
    webEntry(CONVERSATION_GOAL_BAR, "pinned"),
    webEntry(CONVERSATION_RUNNING_STATUS_BAR, "pinned"),
    webEntry(CONVERSATION_QUEUE_STRIP, "pinned"),
    ...(mode === "unadopted" ? [] : [webEntry(CONVERSATION_LEADER_TIMELINE, "hidden")]),
  ];
  return {
    layout: {
      owner,
      revision: uIPlacementRevision(`rev-${mode}`),
      baseline: [{ scope: uIPlacementScope("global"), region_id, entries: baseEntries }],
      overrides: mode === "pinned"
        ? [{ scope: uIPlacementScope("web:regular"), region_id, entries: [{ id: uIPlacementID(CONVERSATION_LEADER_TIMELINE), visibility: "pinned" }] }]
        : [],
    },
    recommendation: {
      digest: "digest-chrome",
      baseline: [{ scope: uIPlacementScope("global"), region_id, entries: [...baseEntries, ...(mode === "unadopted" ? [webEntry(CONVERSATION_LEADER_TIMELINE, "hidden")] : [])] }],
    },
  };
}

function setPlacements(next: PublicPlacements | undefined) {
  placementState.snapshot = next;
  placementState.listeners.forEach((listener) => listener());
}

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  setToken("");
  localStorage.clear();
  forgetExpanded();
  transcript.items = [];
  placementState.snapshot = undefined;
  reset();
  Object.assign(getState(), {
    loaded: true,
    assistant: { machine_id: MID, main: "main-chat", leaders: [SID, OTHER], conversations: [row, otherRow, normalRow] },
  });
  applyCompleteSessions([row, otherRow, normalRow]);
  history.replaceState(null, "", `/persona/${SID}`);
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({})));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  history.replaceState(null, "", "/");
  reset();
  forgetExpanded();
  setToken("");
  localStorage.clear();
  vi.unstubAllGlobals();
});

async function open(embedded = false, sid = SID) {
  history.replaceState(null, "", `/persona/${sid}`);
  await act(async () => { root.render(<ChatView mid={MID} sid={sid} assistant embedded={embedded} />); });
  for (let i = 0; i < 6; i++) await act(async () => { await vi.dynamicImportSettled(); });
}

async function openMenu() {
  const more = host.querySelector<HTMLButtonElement>('header button[aria-label="More actions"]');
  expect(more).not.toBeNull();
  await act(async () => { more!.click(); });
  for (let i = 0; i < 6; i++) await act(async () => { await vi.dynamicImportSettled(); });
  const menu = document.body.querySelector<HTMLElement>('[role="menu"]');
  expect(menu).not.toBeNull();
  return menu!;
}

function menuRow(menu: HTMLElement, text: string) {
  return [...menu.querySelectorAll<HTMLButtonElement>('[role="menuitem"], [role="menuitemradio"], [role="menuitemcheckbox"]')]
    .find((el) => el.textContent?.trim() === text);
}

describe("ChatView leader timeline governance (#33369)", () => {
  it.each([
    ["cold start (undefined placements)", undefined, false],
    ["fresh install (default hidden)", makeChromePlacements("hidden"), false],
    ["upgrade without adoption", makeChromePlacements("unadopted"), false],
    ["old hub without chrome bucket", makeChromePlacements("old-hub"), false],
    ["embedded pane default hidden", makeChromePlacements("hidden"), true],
    ["embedded pane cold start", undefined, true],
    ["embedded pane upgrade without adoption", makeChromePlacements("unadopted"), true],
    ["embedded pane on an old hub", makeChromePlacements("old-hub"), true],
  ] as const)("stays in legacy mode with no bar, no compactAutomated, and no leader-only fold on %s", async (_label, snap, embedded) => {
    setPlacements(snap);
    // Pre-existing localStorage preference must NOT opt in the feature by itself.
    const modeKey = `persona.leaderTimelineMode:${MID}/${SID}`;
    localStorage.setItem(modeKey, "full");
    transcript.items = [routine, routineAnswer];
    await open(embedded);

    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(host.querySelector('[data-compact-automated="true"]')).toBeNull();
    expect(host.querySelector("[data-background-fold-group]")).toBeNull();
    expect(host.textContent).toContain(routineAnswer.text);
    // Stored preference stays intact for when the user explicitly opts in later.
    expect(localStorage.getItem(modeKey)).toBe("full");
  });

  it("shows LeaderTimelineBar in both full-page and embedded views once explicitly pinned, and cleanly returns to legacy when hidden again", async () => {
    transcript.items = [routine, routineAnswer];
    const modeKey = `persona.leaderTimelineMode:${MID}/${SID}`;
    localStorage.setItem(modeKey, "full");

    // 1. Default hidden -> legacy mode in main view
    setPlacements(makeChromePlacements("hidden"));
    await open(false);
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(host.querySelector('[data-compact-automated="true"]')).toBeNull();

    // 2. Explicitly pin core/conversation.leader-timeline -> restores saved "full" mode immediately
    await act(async () => { setPlacements(makeChromePlacements("pinned")); });
    for (let i = 0; i < 4; i++) await act(async () => { await vi.dynamicImportSettled(); });
    const bar = host.querySelector('[data-testid="leader-timeline-bar"]');
    expect(bar).not.toBeNull();
    expect(bar?.getAttribute("data-leader-view-mode")).toBe("full");
    expect(host.querySelector('[data-compact-automated="true"]')).not.toBeNull();
    expect(host.textContent).toContain(routineAnswer.text);

    // 3. Switch to Focused -> folds routine patrol round
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-view-focused"]')!.click(); });
    expect(bar?.getAttribute("data-leader-view-mode")).toBe("focused");
    expect(host.querySelector("[data-background-fold-group]")).not.toBeNull();
    expect(host.textContent).not.toContain(routineAnswer.text);
    expect(localStorage.getItem(modeKey)).toBe("focused");

    // 4. Turn placement back to hidden -> returns cleanly to legacy mode (no bar, no compactAutomated, no leader-only fold)
    await act(async () => { setPlacements(makeChromePlacements("hidden")); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(host.querySelector('[data-compact-automated="true"]')).toBeNull();
    expect(host.querySelector("[data-background-fold-group]")).toBeNull();
    expect(host.textContent).toContain(routineAnswer.text);
    // Saved preference survives disable
    expect(localStorage.getItem(modeKey)).toBe("focused");

    // 5. Same behavior in embedded view when explicitly enabled
    await act(async () => { setPlacements(makeChromePlacements("pinned")); });
    await open(true);
    const embeddedBar = host.querySelector('[data-testid="leader-timeline-bar"]');
    expect(embeddedBar).not.toBeNull();
    expect(embeddedBar?.getAttribute("data-leader-view-mode")).toBe("focused");
    expect(host.querySelector("[data-background-fold-group]")).not.toBeNull();
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-view-full"]')!.click(); });
    expect(embeddedBar?.getAttribute("data-leader-view-mode")).toBe("full");
    expect(host.querySelector("[data-background-fold-group]")).toBeNull();
    expect(host.textContent).toContain(routineAnswer.text);
  });

  it.each([false, true])("drops Full log strips on a live downgrade and restores the saved choice only on opt-in (embedded=%s)", async (embedded) => {
    transcript.items = [routine, routineAnswer];
    setPlacements(makeChromePlacements("pinned"));
    await open(embedded);
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-view-full"]')!.click(); });
    for (const mode of ["old-hub", "unadopted", "hidden"] as const) {
      expect(host.querySelector('[data-compact-automated="true"]')).not.toBeNull();
      await act(async () => { setPlacements(makeChromePlacements(mode)); });
      expect(host.querySelector("[data-compact-automated], [data-background-fold-group], [data-leader-view-mode]")).toBeNull();
      expect(host.textContent).toContain(routineAnswer.text);
      await act(async () => { setPlacements(makeChromePlacements("pinned")); });
      expect(host.querySelector("[data-leader-view-mode]")?.getAttribute("data-leader-view-mode")).toBe("full");
    }
  });

  it.each([false, true])("keeps main chat folding under push grading even if the main ID is also listed as a leader (grading=%s)", async (grading) => {
    patchAssistant({ main: SID });
    Object.assign(getState(), { pushGrading: grading });
    transcript.items = [{ ...routine, source: { ...routine.source!, push: "asked" } }, routineAnswer];
    localStorage.setItem(`persona.leaderTimelineMode:${MID}/${SID}`, "full");
    setPlacements(makeChromePlacements("pinned"));
    await open();
    for (const mode of ["pinned", "hidden", "old-hub"] as const) {
      await act(async () => { setPlacements(makeChromePlacements(mode)); });
      expect(host.querySelector("[data-compact-automated], [data-leader-view-mode]")).toBeNull();
      expect(Boolean(host.querySelector("[data-background-fold-group]"))).toBe(grading);
    }
  });

  it("keeps read-only history in its original view even with a saved Full log preference", async () => {
    transcript.items = [routine, routineAnswer];
    localStorage.setItem(`persona.leaderTimelineMode:${MID}/${SID}`, "full");
    await act(async () => { root.render(<ReadOnlyChatView mid={MID} sid={SID} onToggleSidebar={vi.fn()} />); });
    for (const mode of ["hidden", "unadopted", "old-hub", "pinned", "hidden"] as const) {
      await act(async () => { setPlacements(makeChromePlacements(mode)); });
      expect(host.querySelector("[data-chat-readonly]")).not.toBeNull();
      expect(host.querySelector("[data-compact-automated], [data-background-fold-group], [data-leader-view-mode]")).toBeNull();
      expect(host.textContent).toContain(routineAnswer.text);
    }
  });

  it.each([false, true])("leaves no bar for an empty or withdrawn transcript even when pinned (embedded=%s)", async (embedded) => {
    setPlacements(makeChromePlacements("pinned"));
    await open(embedded);
    const pane = host.querySelector("[data-chat-pane]")!.closest(".session-workspace")!;
    const siblings = () => [...pane.parentElement!.children];
    const initial = siblings();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();

    transcript.items = [{ ...routine, withdrawn: true }];
    await open(embedded);
    expect(siblings()).toEqual(initial);

    transcript.items = [routine, routineAnswer];
    await open(embedded);
    const bar = host.querySelector('[data-testid="leader-timeline-bar"]');
    expect(bar?.nextElementSibling).toBe(pane);
    expect(siblings()).toHaveLength(initial.length + 1);
    await act(async () => { setPlacements(makeChromePlacements("hidden")); });
    expect(siblings()).toEqual(initial);
  });

  it("isolates and restores each leader conversation's view choice when enabled", async () => {
    setPlacements(makeChromePlacements("pinned"));
    transcript.items = [routine, routineAnswer];
    await open();
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-view-full"]')!.click(); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')?.getAttribute("data-leader-view-mode")).toBe("full");
    await open(false, OTHER);
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')?.getAttribute("data-leader-view-mode")).toBe("focused");
    await open();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')?.getAttribute("data-leader-view-mode")).toBe("full");
  });

  it("counts a fail-visible automated row as attention, not as folded or an empty focused view when enabled", async () => {
    setPlacements(makeChromePlacements("pinned"));
    transcript.items = [sourceOnlyWarning];
    await open();
    expect(host.querySelector('[data-testid="leader-timeline-status"]')?.textContent).toBe("Showing 1 attention event");
    expect(host.querySelector('[data-testid="leader-only-folded-hint"]')).toBeNull();
    expect(host.textContent).toContain("Legacy monitor");
  });

  it("hides the switch bar when the owner Labs setting is on but keeps the fold summary expandable", async () => {
    setPlacements(makeChromePlacements("pinned"));
    transcript.items = [routine, routineAnswer];
    await open();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).not.toBeNull();
    await act(async () => { patchAssistant({ hide_leader_view_bar: true }); });
    await vi.dynamicImportSettled();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    const group = host.querySelector("[data-background-fold-group]");
    expect(group).not.toBeNull();
    expect(group?.getAttribute("data-background-fold-state")).toBe("collapsed");
    expect(host.textContent).not.toContain(routineAnswer.text);
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="background-fold-toggle"]')!.click(); });
    expect(host.querySelector("[data-background-fold-group]")?.getAttribute("data-background-fold-state")).toBe("expanded");
    expect(host.querySelectorAll("[data-background-fold-item]").length).toBeGreaterThan(0);
  });

  it("stays Focused when the bar is hidden even if Full log was remembered", async () => {
    setPlacements(makeChromePlacements("pinned"));
    transcript.items = [routine, routineAnswer];
    await open();
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-view-full"]')!.click(); });
    expect(host.querySelector("[data-background-fold-group]")).toBeNull();
    expect(host.textContent).toContain(routineAnswer.text);
    await act(async () => { patchAssistant({ hide_leader_view_bar: true }); });
    await vi.dynamicImportSettled();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    const group = host.querySelector("[data-background-fold-group]");
    expect(group).not.toBeNull();
    expect(group?.getAttribute("data-background-fold-state")).toBe("collapsed");
    expect(host.textContent).not.toContain(routineAnswer.text);
    await act(async () => { patchAssistant({ hide_leader_view_bar: false }); });
    await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')?.getAttribute("data-leader-view-mode")).toBe("full");
    expect(host.textContent).toContain(routineAnswer.text);
  });

  it.each([false, true])("keeps the hide-bar preference subordinate to placement opt-in (embedded=%s)", async (embedded) => {
    transcript.items = [routine, routineAnswer];
    patchAssistant({ hide_leader_view_bar: true });
    setPlacements(makeChromePlacements("unadopted"));
    await open(embedded);
    const expectLegacy = () => {
      expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
      expect(host.querySelector('[data-compact-automated="true"]')).toBeNull();
      expect(host.querySelector("[data-background-fold-group]")).toBeNull();
      expect(host.textContent).toContain(routineAnswer.text);
    };
    expectLegacy();
    await act(async () => { setPlacements(makeChromePlacements("pinned")); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(host.querySelector("[data-background-fold-group]")).not.toBeNull();
    await act(async () => { setPlacements(makeChromePlacements("hidden")); });
    expectLegacy();
  });

  it("dismisses the bar, keeps inline folds usable, remembers the choice, and restores or switches views from the header menu", async () => {
    setPlacements(makeChromePlacements("pinned"));
    transcript.items = [routine, routineAnswer];
    await open();
    const dismiss = host.querySelector<HTMLButtonElement>('[data-testid="leader-timeline-dismiss"]');
    expect(dismiss).not.toBeNull();
    expect(dismiss?.classList.contains("touch-hit")).toBe(true);
    expect(dismiss?.getAttribute("aria-label")).toBe("Hide view bar");

    await act(async () => { dismiss!.click(); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(host.querySelector("[data-background-fold-group]")?.getAttribute("data-background-fold-state")).toBe("collapsed");
    expect(host.textContent).not.toContain(routineAnswer.text);
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="background-fold-toggle"]')!.click(); });
    expect(host.querySelector("[data-background-fold-group]")?.getAttribute("data-background-fold-state")).toBe("expanded");
    expect(host.textContent).toContain("Routine check started");

    await act(async () => root.unmount());
    root = createRoot(host);
    forgetExpanded();
    await open();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();

    const menu1 = await openMenu();
    expect(menuRow(menu1, "Focused")?.getAttribute("role")).toBe("menuitemradio");
    expect(menuRow(menu1, "Focused")?.getAttribute("aria-checked")).toBe("true");
    expect(menuRow(menu1, "Full log")?.getAttribute("role")).toBe("menuitemradio");
    expect(menuRow(menu1, "Full log")?.getAttribute("aria-checked")).toBe("false");
    expect(menuRow(menu1, "Show top view bar")).toBeDefined();

    await act(async () => { menuRow(menu1, "Full log")!.click(); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(host.querySelector("[data-background-fold-group]")).toBeNull();
    expect(host.textContent).toContain(routineAnswer.text);

    const menu2 = await openMenu();
    expect(menuRow(menu2, "Focused")?.getAttribute("aria-checked")).toBe("false");
    expect(menuRow(menu2, "Full log")?.getAttribute("aria-checked")).toBe("true");
    await act(async () => { menuRow(menu2, "Show top view bar")!.click(); });
    for (let i = 0; i < 4; i++) await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')?.getAttribute("data-leader-view-mode")).toBe("full");

    const menu3 = await openMenu();
    await act(async () => { menuRow(menu3, "Hide top view bar")!.click(); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
  });

  it("isolates dismissal and view choices by credential and reacts to cross-tab storage changes", async () => {
    setToken("u1");
    setPlacements(makeChromePlacements("pinned"));
    transcript.items = [routine, routineAnswer];
    await open();
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-view-full"]')!.click(); });
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-timeline-dismiss"]')!.click(); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(Object.keys(localStorage).filter((key) => key.endsWith(":leader-timeline-bar-hidden"))).toHaveLength(1);
    expect(Object.keys(localStorage).every((key) => !key.includes("u1"))).toBe(true);

    await act(async () => root.unmount());
    root = createRoot(host);
    forgetExpanded();
    await open();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(host.querySelector("[data-background-fold-group]")).toBeNull();

    await act(async () => { setToken("u2"); });
    for (let i = 0; i < 6; i++) await act(async () => { await vi.dynamicImportSettled(); });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')?.getAttribute("data-leader-view-mode")).toBe("focused");
    expect(host.querySelector("[data-background-fold-group]")).not.toBeNull();

    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-timeline-dismiss"]')!.click(); });
    const savedKey = Object.keys(localStorage).find((key) => key.endsWith(":leader-timeline-bar-hidden"));
    expect(savedKey).toBeTruthy();
    localStorage.removeItem(savedKey!);
    await act(async () => {
      window.dispatchEvent(new StorageEvent("storage", { key: savedKey!, oldValue: "1", newValue: null }));
    });
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).not.toBeNull();
  });

  it("leaves legacy, non-leader, and embedded conversations without the new controls", async () => {
    setPlacements(makeChromePlacements("hidden"));
    transcript.items = [routine, routineAnswer];
    await open();
    const legacyMore = host.querySelector<HTMLButtonElement>('header button[aria-label="More actions"]');
    if (legacyMore) {
      await act(async () => { legacyMore.click(); });
      for (let i = 0; i < 6; i++) await act(async () => { await vi.dynamicImportSettled(); });
    }
    const legacyMenuText = document.body.querySelector<HTMLElement>('[role="menu"]')?.textContent ?? "";
    for (const label of ["Focused", "Full log", "Show top view bar", "Hide top view bar"]) {
      expect(legacyMenuText).not.toContain(label);
    }

    await act(async () => { setPlacements(makeChromePlacements("pinned")); });
    await open(false, NORMAL);
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    const regularMore = host.querySelector<HTMLButtonElement>('header button[aria-label="More actions"]');
    if (regularMore) {
      await act(async () => { regularMore.click(); });
      for (let i = 0; i < 6; i++) await act(async () => { await vi.dynamicImportSettled(); });
    }
    const regularMenuText = document.body.querySelector<HTMLElement>('[role="menu"]')?.textContent ?? "";
    for (const label of ["Focused", "Full log", "Show top view bar", "Hide top view bar"]) {
      expect(regularMenuText).not.toContain(label);
    }

    await open();
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-timeline-dismiss"]')!.click(); });
    await open(true);
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="leader-timeline-dismiss"]')).toBeNull();

    // The embedded bar has no header. Showing it must not undo a full-page dismissal.
    await open();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    const menu = await openMenu();
    await act(async () => { menuRow(menu, "Show top view bar")!.click(); });
    expect(host.querySelectorAll('[data-testid="leader-timeline-bar"]')).toHaveLength(1);
  });

  it("keeps all local view-bar controls out of the menu while Labs hides the bar", async () => {
    setPlacements(makeChromePlacements("pinned"));
    patchAssistant({ hide_leader_view_bar: true });
    transcript.items = [routine, routineAnswer];
    await open();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')).toBeNull();
    expect(host.querySelector("[data-background-fold-group]")).not.toBeNull();
    const menu = await openMenu();
    expect(menuRow(menu, "Focused")).toBeUndefined();
    expect(menuRow(menu, "Full log")).toBeUndefined();
    expect(menuRow(menu, "Show top view bar")).toBeUndefined();
    expect(menuRow(menu, "Hide top view bar")).toBeUndefined();
  });

  it("keeps an existing unscoped view choice readable when a signed-in account first uses the scoped preference", async () => {
    setToken("u1");
    const legacyKey = `persona.leaderTimelineMode:${MID}/${SID}`;
    localStorage.setItem(legacyKey, "full");
    setPlacements(makeChromePlacements("pinned"));
    transcript.items = [routine, routineAnswer];
    await open();
    expect(host.querySelector('[data-testid="leader-timeline-bar"]')?.getAttribute("data-leader-view-mode")).toBe("full");
    await act(async () => { host.querySelector<HTMLButtonElement>('[data-testid="leader-view-focused"]')!.click(); });
    const scopedMode = Object.keys(localStorage).find((key) => key.endsWith(`:leader-timeline-mode:${MID}/${SID}`));
    expect(scopedMode).toBeTruthy();
    expect(localStorage.getItem(scopedMode!)).toBe("focused");
    expect(localStorage.getItem(legacyKey)).toBe("full");
  });

  it("keeps restoration reachable while session details and other menu actions are unavailable", async () => {
    const restore = vi.fn();
    const noop = () => {};
    await act(async () => {
      root.render(<Header
        title="Direction"
        machineName="Hub"
        siblings={[]}
        onInterrupt={noop}
        leaderView={{ expanded: false, barHidden: true, collapse: noop, expand: noop, dismiss: noop, restore }}
      />);
    });
    const more = host.querySelector<HTMLButtonElement>('header button[aria-label="More actions"]');
    expect(more).not.toBeNull();
    await act(async () => { more!.click(); });
    for (let i = 0; i < 6; i++) await act(async () => { await vi.dynamicImportSettled(); });
    const menu = document.body.querySelector<HTMLElement>('[role="menu"]');
    expect(menu).not.toBeNull();
    await act(async () => { menuRow(menu!, "Show top view bar")!.click(); });
    expect(restore).toHaveBeenCalledTimes(1);
  });
});
