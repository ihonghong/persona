// @vitest-environment jsdom
// In stale / needs_you / pending-interaction states turnLines suppresses the emptyResponse marker, so an unanswered
// card-review turn must still be treated as unresolved and excluded from the completed aggregation (round-3 P2-2).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import { initI18n } from "../../i18n";

await initI18n("zh-Hans");

const media = vi.hoisted(() => new Set<string>());
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({ get matches() { return media.has(query); }, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() { return []; } };
});

const captured = vi.hoisted(() => ({
  session: { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session,
  placements: undefined as PublicPlacements | undefined,
  interactions: [] as Array<Record<string, unknown>>,
}));
const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, firstRead: true, streaming: "", streamEnded: true, streamEndedThrough: undefined as number | undefined }));

vi.mock("../../lib/ui-placements-client", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => captured.placements,
}));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "c1" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const store = await import("../../lib/store");
const feed = await import("./useTranscript");
const { ChatView } = await import("./ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  await act(() => vi.dynamicImportSettled());
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};

const review = (id: string, seq: number): Item => ({
  id, seq, ts: "2026-12-11T09:00:00Z", role: "user", kind: "text",
  // i18n-ignore: canonical routed-card prompt
  text: `请审核这张内部卡片（agent_permission）。interaction_id=ix_${seq}`,
});
const answer = (id: string, seq: number, text: string): Item => ({ id, seq, ts: "2026-12-11T09:00:05Z", role: "assistant", kind: "text", text });
const toolUse = (id: string, seq: number, tool: string, toolUseId: string): Item =>
  ({ id, seq, ts: "2026-12-11T09:00:06Z", role: "assistant", kind: "tool_use", tool_use_id: toolUseId, tool_name: `mcp__persona__${tool}`, tool_input: {} });
const toolResult = (id: string, seq: number, toolUseId: string, text: string, isError = false): Item =>
  ({ id, seq, ts: "2026-12-11T09:00:07Z", role: "user", kind: "tool_result", tool_use_id: toolUseId, text, ...(isError ? { is_error: true } : {}) });
const systemText = (id: string, seq: number, text: string): Item =>
  ({ id, seq, ts: "2026-12-11T09:00:08Z", role: "system", kind: "text", text });
const noopReceipt = '{"ok":true,"noop":true,"message":"no finish disposition needed"}';

beforeEach(() => {
  media.clear();
  localStorage.clear();
  captured.placements = undefined;
  captured.interactions = [];
  captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session;
  transcript.items = [
    review("r1-u#0", 1), answer("r1-a#0", 2, "First review done."),
    review("r2-u#0", 3), // unanswered, no tool closure
  ];
  transcript.loading = false;
  transcript.firstRead = true;
  transcript.streaming = "";
  transcript.streamEnded = true;
  transcript.streamEndedThrough = undefined;
  for (const key of Object.keys(store.getState().outbox)) store.setOutbox(key, []);
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  await flush();
  host.remove();
  vi.restoreAllMocks();
  store.reset();
  vi.unstubAllGlobals();
});

describe("ChatView unresolved card reviews under empty-marker suppression (P2-2)", () => {
  beforeEach(() => {
    vi.spyOn(feed, "useTranscript").mockReturnValue(transcript as ReturnType<typeof feed.useTranscript>);
    vi.spyOn(store, "getSession").mockImplementation(() => captured.session);
    vi.spyOn(store, "useStore").mockImplementation((select) =>
      select({
        ...store.getState(),
        sessions: { hub: [captured.session] },
        assistant: { main: "c1", main_background_folded: true } as never,
        pushGrading: true,
        interactions: captured.interactions as never,
      }));
  });

  const render = async () => {
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
  };

  it("excludes the unanswered review when the read is stale", async () => {
    transcript.firstRead = false; // stale=true -> emptyResponse marker suppressed
    await render();
    expect(host.textContent).not.toContain("已后台审核 2 张卡片");
    expect(host.querySelectorAll("[data-background-fold-group]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-internal-card-review]")).toHaveLength(2);
  });

  it("excludes the unanswered review when the session needs you", async () => {
    captured.session = { ...captured.session, status: "needs_you", state: "needs_you" } as Session;
    await render();
    expect(host.textContent).not.toContain("已后台审核 2 张卡片");
    expect(host.querySelectorAll("[data-background-fold-group]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-internal-card-review]")).toHaveLength(2);
  });

  it("excludes the unanswered review while a pending interaction owns the card", async () => {
    captured.interactions = [{ id: "ix-1", machine_id: "hub", session_id: "c1" }];
    await render();
    expect(host.textContent).not.toContain("已后台审核 2 张卡片");
    expect(host.querySelectorAll("[data-background-fold-group]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-internal-card-review]")).toHaveLength(2);
  });

  it("excludes the unanswered review when the session state is unknown (marker suppressed)", async () => {
    captured.session = { ...captured.session, status: "unknown", state: "unknown" } as Session;
    await render();
    expect(host.textContent).not.toContain("已后台审核 2 张卡片");
    expect(host.querySelectorAll("[data-background-fold-group]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-internal-card-review]")).toHaveLength(2);
  });

  it.each(["interaction_answer", "task_review"] as const)(
    "aggregates an idle successful silent %s review without No-response/Retry",
    async (toolName) => {
      transcript.items = [
        review("r1-u#0", 1), answer("r1-a#0", 2, "First review done."),
        review("r2-u#0", 3),
        { id: "tu4#0", seq: 4, role: "assistant", kind: "tool_use", tool_use_id: "c2", tool_name: `mcp__persona__${toolName}`, tool_input: {} },
        { id: "tr5#0", seq: 5, role: "user", kind: "tool_result", tool_use_id: "c2", text: "{}" },
      ];
      await render();
      // Both turns have positive closure (answer / successful tool receipt), so they fold into one completed group.
      expect(host.textContent).toContain("已后台审核 2 张卡片");
      expect(host.querySelectorAll("[data-background-fold-group]")).toHaveLength(1);
      // The silent tool turn must not be flagged cut / incomplete.
      expect(host.querySelector("[data-cut-short]")).toBeNull();
    },
  );

  it.each(["failed", "missing"] as const)(
    "does not aggregate a review whose %s interaction_answer is followed by a no-op supervision_finish",
    async (state) => {
      transcript.items = [
        review("r1-u#0", 1), answer("r1-a#0", 2, "First review done."),
        review("r2-u#0", 3),
        toolUse("tu4#0", 4, "interaction_answer", "c2"),
        ...(state === "failed" ? [toolResult("tr5#0", 5, "c2", "answer failed", true)] : []),
        toolUse("tu6#0", 6, "supervision_finish", "c3"),
        toolResult("tr7#0", 7, "c3", noopReceipt),
      ];
      await render();
      // The no-op receipt records no disposition: the second review stays a standalone unresolved row, not a count.
      expect(host.textContent).not.toContain("已后台审核 2 张卡片");
      expect(host.querySelectorAll("[data-background-fold-group]")).toHaveLength(0);
      expect(host.querySelectorAll("[data-internal-card-review]")).toHaveLength(2);
    },
  );

  it("does not aggregate a review closed only by system-role text", async () => {
    transcript.items = [
      review("r1-u#0", 1), answer("r1-a#0", 2, "First review done."),
      review("r2-u#0", 3),
      systemText("sys4#0", 4, "Internal status note"),
    ];
    await render();
    expect(host.textContent).not.toContain("已后台审核 2 张卡片");
    expect(host.querySelectorAll("[data-background-fold-group]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-internal-card-review]")).toHaveLength(2);
  });

  it("does not aggregate system-role text arriving after a failed interaction_answer", async () => {
    transcript.items = [
      review("r1-u#0", 1), answer("r1-a#0", 2, "First review done."),
      review("r2-u#0", 3),
      toolUse("tu4#0", 4, "interaction_answer", "c2"),
      toolResult("tr5#0", 5, "c2", "answer failed", true),
      systemText("sys6#0", 6, "Internal status note after failure"),
    ];
    await render();
    expect(host.textContent).not.toContain("已后台审核 2 张卡片");
    expect(host.querySelectorAll("[data-background-fold-group]")).toHaveLength(0);
    expect(host.querySelectorAll("[data-internal-card-review]")).toHaveLength(2);
  });
});
