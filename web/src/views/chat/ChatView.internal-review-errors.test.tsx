// @vitest-environment jsdom
// A failed / error-notice card-review turn must not be counted as a clean completed review in the aggregated fold
// (round-2 P2): notice-form API errors and synthetic session turn errors stay standalone with their error/retry UI.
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

const review = (id: string, seq: number, source = "agent_permission"): Item => ({
  id, seq, ts: "2026-12-11T09:00:00Z", role: "user", kind: "text",
  // i18n-ignore: canonical routed-card prompt
  text: `请审核这张内部卡片（${source}）。interaction_id=ix_${seq}`,
});
const answer = (id: string, seq: number, text: string): Item => ({ id, seq, ts: "2026-12-11T09:00:05Z", role: "assistant", kind: "text", text });

beforeEach(() => {
  media.clear();
  localStorage.clear();
  captured.placements = undefined;
  captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session;
  transcript.items = [];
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

describe("ChatView internal card-review error forms stay unaggregated", () => {
  beforeEach(() => {
    vi.spyOn(feed, "useTranscript").mockReturnValue(transcript as ReturnType<typeof feed.useTranscript>);
    vi.spyOn(store, "getSession").mockImplementation(() => captured.session);
    vi.spyOn(store, "useStore").mockImplementation((select) =>
      select({
        ...store.getState(),
        sessions: { hub: [captured.session] },
        // Enable Main-chat inline background folding + push grading so review aggregation is eligible.
        assistant: { main: "c1", main_background_folded: true } as never,
        pushGrading: true,
      }));
  });

  it("does not count a synthetic session turn error as a completed review", async () => {
    transcript.items = [
      review("r1-u#0", 1), answer("r1-a#0", 2, "First review done."),
      review("r2-u#0", 3), // no answer -> empty response, then session turn_error
    ];
    captured.session = {
      ...captured.session,
      status: "idle", state: "idle",
      turn_error: "API Error: 502 Simulated review turn failure",
      turn_error_kind: "transient",
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    // The two reviews must not be presented as one completed count.
    expect(host.textContent).not.toContain("已后台审核 2 张卡片");
    expect(host.querySelectorAll('[data-background-fold-group]')).toHaveLength(0);
    // The failed turn keeps its error card and a retry affordance.
    expect(host.textContent).toMatch(/502|暂时不可用|失败/);
    expect([...host.querySelectorAll("button")].some((b) => /重试|Retry/.test(b.textContent ?? ""))).toBe(true);
  });

  it("does not count a notice-form API error review as completed", async () => {
    transcript.items = [
      review("r1-u#0", 1), answer("r1-a#0", 2, "First review done."),
      review("r2-u#0", 3),
      { id: "n-err#0", seq: 4, ts: "2026-12-11T09:00:06Z", role: "system", kind: "notice", text: "API Error: 502 notice form failure" },
    ];
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    expect(host.textContent).not.toContain("已后台审核 2 张卡片");
    expect(host.querySelectorAll('[data-background-fold-group]')).toHaveLength(0);
    // The notice-form error is surfaced as an error card with a retry affordance rather than folded into completion.
    expect(host.textContent).toMatch(/502|暂时不可用|失败/);
    expect([...host.querySelectorAll("button")].some((b) => /重试|Retry/.test(b.textContent ?? ""))).toBe(true);
  });

  it("does not mark a normally completed answer cut when a no_output error follows", async () => {
    transcript.items = [review("r1-u#0", 1), answer("r1-a#0", 2, "Reviewed and decided.")];
    captured.session = {
      ...captured.session,
      status: "idle", state: "idle",
      turn_error: "This turn had no output",
      turn_error_kind: "no_output",
      turn_error_after_work: false,
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    // Expand the standalone review row so its answer body (and any cut warning) mounts.
    const reviewToggle = host.querySelector<HTMLButtonElement>('[data-internal-card-review="agent_permission"] button');
    expect(reviewToggle).toBeTruthy();
    await act(async () => { reviewToggle!.click(); await vi.dynamicImportSettled(); });
    await flush();

    // The finished answer stays intact and must not show the "did not complete" cut warning.
    expect(host.textContent).toContain("Reviewed and decided.");
    expect(host.querySelector("[data-cut-short]")).toBeNull();
  });
});
