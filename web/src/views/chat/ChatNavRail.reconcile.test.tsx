// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { NavRailTick } from "../../lib/nav-rail";
import { resetPullGatesForTests } from "../../lib/pull-gate";
import { reset } from "../../lib/store";
import type { Item } from "../../lib/types";
import { chatLines } from "../../lib/turns";

interface PendingInputRead {
  path: string;
  resolve: (value: unknown) => void;
  signal?: AbortSignal;
}

const apiState = vi.hoisted(() => ({
  pending: [] as PendingInputRead[],
}));

const railCalls = vi.hoisted(() => ({
  resets: [] as (string | undefined)[],
  tickCounts: [] as number[],
  totals: [] as (number | undefined)[],
  onJump: undefined as ((id: string) => Promise<void>) | undefined,
  onPreview: undefined as ((at: number) => void) | undefined,
  previewCalls: [] as { history: string; ids: string[] }[],
}));

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  sessionPath: (mid: string, sid: string) => `/sessions/${mid}/${sid}`,
  api: (path: string, opts?: { signal?: AbortSignal }) =>
    new Promise((resolve) => apiState.pending.push({ path, resolve, signal: opts?.signal })),
}));

vi.mock("./input-navigation", async (orig) => ({
  ...(await orig<typeof import("./input-navigation")>()),
  readInputPreviews: async (_mid: string, _sid: string, positions: { id: string }[], history: string) => {
    railCalls.previewCalls.push({ history, ids: positions.map((p) => p.id) });
    return [];
  },
}));

vi.mock("./NavRail", () => ({
  NavRail: ({
    ticks,
    total,
    reset: resetProp,
    onJump,
    onPreview,
  }: {
    ticks: NavRailTick[];
    total?: number;
    reset?: string;
    onJump: (id: string) => Promise<void>;
    onPreview?: (at: number) => void;
  }) => {
    railCalls.resets.push(resetProp);
    railCalls.tickCounts.push(ticks.length);
    railCalls.totals.push(total);
    railCalls.onJump = onJump;
    railCalls.onPreview = onPreview;
    return null;
  },
}));

vi.mock("./QuestionMarksHost", () => ({ default: () => null }));
vi.mock("./TimelineHighlightsDrawer", () => ({ TimelineHighlightsDrawer: () => null }));

const { ChatNavRail } = await import("./ChatNavRail");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const makeItems = (seq: number): Item[] => [
  { id: `u${seq - 4}#0`, seq: seq - 4, role: "user", kind: "text", text: `Prompt ${seq - 4}` },
  { id: `a${seq - 4}#0`, seq: seq - 3, role: "assistant", kind: "text", text: `Answer ${seq - 4}` },
  { id: `u${seq - 2}#0`, seq: seq - 2, role: "user", kind: "text", text: `Prompt ${seq - 2}` },
  { id: `a${seq - 2}#0`, seq: seq - 1, role: "assistant", kind: "text", text: `Answer ${seq - 2}` },
  { id: `u${seq}#0`, seq, role: "user", kind: "text", text: `Prompt ${seq}` },
  { id: `a${seq}#0`, seq: seq + 1, role: "assistant", kind: "text", text: `Answer ${seq}` },
];

beforeEach(() => {
  apiState.pending.length = 0;
  railCalls.resets.length = 0;
  railCalls.tickCounts.length = 0;
  railCalls.totals.length = 0;
  railCalls.onJump = undefined;
  railCalls.onPreview = undefined;
  railCalls.previewCalls.length = 0;
  reset();
  resetPullGatesForTests();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetPullGatesForTests();
});

describe("ChatNavRail stability across tail reconciliation", () => {
  it("preserves reset key and indexed tick count while history rotates without replaceEpoch bump, and resets on genuine rewrite", async () => {
    const items = makeItems(99);
    const scroller = document.createElement("div");
    const renderRail = (history: string, replaceEpoch: number) =>
      act(() => {
        root.render(
          <ChatNavRail
            mid="m"
            sid="main"
            lines={chatLines(items)}
            items={items}
            history={history}
            replaceEpoch={replaceEpoch}
            reload={() => {}}
            scroller={scroller}
            onJump={async () => true}
            questionsOn={false}
            loading={false}
          />,
        );
      });

    renderRail("agy:h1", 0);
    expect(apiState.pending).toHaveLength(1);
    await act(async () => {
      apiState.pending[0]!.resolve({
        total: 50,
        history: "agy:h1",
        inputs: Array.from({ length: 50 }, (_, i) => ({ id: `u${i + 1}#0`, seq: i * 2 + 1 })),
      });
    });

    expect(railCalls.resets.at(-1)).toBe("m/main/0");
    expect(railCalls.tickCounts.at(-1)).toBe(50);
    expect(railCalls.totals.at(-1)).toBe(50);

    // Tail reconciliation rotates history without bumping replaceEpoch: NavRail keeps m/main/0 and all 50 ticks during refetch!
    railCalls.resets.length = 0;
    railCalls.tickCounts.length = 0;
    renderRail("agy:h2", 0);

    expect(railCalls.resets.every((r) => r === "m/main/0")).toBe(true);
    expect(Math.min(...railCalls.tickCounts)).toBe(50);

    await act(async () => {
      apiState.pending[1]!.resolve({
        total: 51,
        history: "agy:h2",
        inputs: Array.from({ length: 51 }, (_, i) => ({ id: `u${i + 1}#0`, seq: i * 2 + 1 })),
      });
    });
    expect(railCalls.resets.at(-1)).toBe("m/main/0");
    expect(railCalls.tickCounts.at(-1)).toBe(51);

    // Genuine rewrite increments replaceEpoch: reset prop advances cleanly and drops stale 51 ticks.
    renderRail("agy:h3", 1);
    expect(railCalls.resets.at(-1)).toBe("m/main/1");
    expect(railCalls.tickCounts.at(-1)).toBe(3);
  });

  it("omits stale history from onJump/useInputPreviews during refetch and suppresses lastStableIndex on loading, empty items, highlights toggle, and invalidation", async () => {
    const items = makeItems(99);
    const scroller = document.createElement("div");
    const jumps: { id: string; history?: string }[] = [];
    const reload = vi.fn();
    const renderRail = (opts: {
      history: string;
      replaceEpoch?: number;
      loading?: boolean;
      items?: Item[];
      highlightsOn?: boolean;
    }) =>
      act(() => {
        const list = opts.items ?? items;
        root.render(
          <ChatNavRail
            mid="m"
            sid="main"
            lines={chatLines(list)}
            items={list}
            history={opts.history}
            replaceEpoch={opts.replaceEpoch ?? 0}
            reload={reload}
            scroller={scroller}
            onJump={async (id, indexed) => {
              jumps.push({ id, history: indexed?.history });
              return true;
            }}
            questionsOn={false}
            loading={opts.loading ?? false}
            highlightsOn={opts.highlightsOn ?? false}
          />,
        );
      });

    renderRail({ history: "agy:h1" });
    await act(async () => {
      apiState.pending[0]!.resolve({
        total: 50,
        history: "agy:h1",
        inputs: Array.from({ length: 50 }, (_, i) => ({ id: i === 49 ? "u99#0" : `u${i + 1}#0`, seq: i * 2 + 1 })),
      });
    });
    expect(railCalls.tickCounts.at(-1)).toBe(50);

    // Tail reconcile rotates history to agy:h2 without replaceEpoch bump while index refetch is pending.
    renderRail({ history: "agy:h2" });
    expect(railCalls.tickCounts.at(-1)).toBe(50);

    // Clicking a loaded tick omits stale indexed.history; hovering unloaded tick must NOT query previews with stale agy:h1.
    await act(async () => {
      await railCalls.onJump?.("seg:u99#0");
      railCalls.onPreview?.(0);
    });
    expect(jumps.at(-1)).toEqual({ id: "seg:u99#0", history: undefined });
    expect(railCalls.previewCalls).toEqual([]);

    // Once agy:h2 index arrives, indexed.history and previews resume with agy:h2.
    await act(async () => {
      apiState.pending[1]!.resolve({
        total: 51,
        history: "agy:h2",
        inputs: Array.from({ length: 51 }, (_, i) => ({ id: i === 50 ? "u99#0" : `u${i + 1}#0`, seq: i * 2 + 1 })),
      });
    });
    await act(async () => {
      await railCalls.onJump?.("seg:u99#0");
      railCalls.onPreview?.(0);
    });
    expect(jumps.at(-1)).toEqual({ id: "seg:u99#0", history: "agy:h2" });
    expect(railCalls.previewCalls.at(-1)?.history).toBe("agy:h2");

    // 1. highlightsOn toggle clears/avoids reusing non-highlights lastStableIndex.
    renderRail({ history: "agy:h2", highlightsOn: true });
    expect(railCalls.tickCounts.at(-1)).toBe(3);
    await act(async () => {
      apiState.pending[2]!.resolve({
        total: 51,
        history: "agy:h2",
        inputs: Array.from({ length: 51 }, (_, i) => ({ id: i === 50 ? "u99#0" : `u${i + 1}#0`, seq: i * 2 + 1 })),
      });
    });
    expect(railCalls.tickCounts.at(-1)).toBe(51);

    // 2. Explicit useUserInputs invalidation (index.history !== history) drops stale 51 ticks instead of keeping lastStableIndex.
    renderRail({ history: "agy:h3", highlightsOn: true });
    expect(railCalls.tickCounts.at(-1)).toBe(51);
    await act(async () => {
      apiState.pending[3]!.resolve({
        total: 10,
        history: "agy:mismatch",
        inputs: Array.from({ length: 10 }, (_, i) => ({ id: `u${i + 1}#0`, seq: i * 2 + 1 })),
      });
    });
    expect(reload).toHaveBeenCalledTimes(1);
    expect(railCalls.tickCounts.at(-1)).toBe(3);

    // Re-seed stable index, then verify loading=true and empty items=[] suppress lastStableIndex.
    renderRail({ history: "agy:h4", highlightsOn: true });
    await act(async () => {
      apiState.pending[4]!.resolve({
        total: 40,
        history: "agy:h4",
        inputs: Array.from({ length: 40 }, (_, i) => ({ id: `u${i + 1}#0`, seq: i * 2 + 1 })),
      });
    });
    expect(railCalls.tickCounts.at(-1)).toBe(40);

    renderRail({ history: "agy:h4", highlightsOn: true, loading: true });
    expect(railCalls.tickCounts.at(-1)).toBe(3);

    railCalls.tickCounts.length = 0;
    renderRail({ history: "agy:h4", highlightsOn: true, items: [] });
    // With lastStableIndex suppressed and 0 items, NavRail is unmounted (< NAV_RAIL_MIN_INPUTS).
    expect(railCalls.tickCounts).toEqual([]);
  });
});

describe("ChatNavRail internal-review filtering (P2 Nit)", () => {
  const reviewText = "请审核这张内部卡片（agent_permission）。";
  const items: Item[] = [
    { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Real question one" },
    { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Answer one" },
    { id: "u3#0", seq: 3, role: "user", kind: "text", text: reviewText },
    { id: "a3#0", seq: 4, role: "assistant", kind: "text", text: "Reviewed" },
    { id: "u5#0", seq: 5, role: "user", kind: "text", text: "Real question two" },
    { id: "a5#0", seq: 6, role: "assistant", kind: "text", text: "Answer two" },
    { id: "u7#0", seq: 7, role: "user", kind: "text", text: reviewText },
    { id: "a7#0", seq: 8, role: "assistant", kind: "text", text: "Reviewed too" },
    { id: "u9#0", seq: 9, role: "user", kind: "text", text: "Real question three" },
    { id: "a9#0", seq: 10, role: "assistant", kind: "text", text: "Answer three" },
  ];

  it("passes the filtered total/tick count (5 index inputs minus 2 reviews = 3) to NavRail", async () => {
    const scroller = document.createElement("div");
    await act(async () => {
      root.render(
        <ChatNavRail mid="m" sid="main" lines={chatLines(items)} items={items} history="h1"
          scroller={scroller} onJump={async () => true} questionsOn={false} loading={false} reload={vi.fn()} />,
      );
    });
    await act(async () => {
      apiState.pending[0]!.resolve({
        total: 5,
        history: "h1",
        inputs: [
          { id: "u1#0", seq: 1 },
          { id: "u3#0", seq: 3 },
          { id: "u5#0", seq: 5 },
          { id: "u7#0", seq: 7 },
          { id: "u9#0", seq: 9 },
        ],
      });
    });

    expect(railCalls.tickCounts.at(-1)).toBe(3);
    expect(railCalls.totals.at(-1)).toBe(3);
  });
});
