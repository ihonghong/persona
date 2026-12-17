// @vitest-environment jsdom
// While the main Persona conversation runs a foreground turn, its state is said in exactly one place for the whole turn:
// the message stream (sending/preparing feedback, then the live work line). The dock's running status bar never repeats
// it, including across transcript loads and state pushes; it returns only for work that outlives the turn (background
// workflow / subagent / wait / working command). Agent chats keep the full dock bar (#6230, rework after live verification).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { pinFollowUpMode } from "../../test/follow-up-placement";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AssistantInfo, Item, Session } from "../../lib/types";
import { initI18n, t } from "../../i18n";
import { ComposerSurfaceContext } from "../../lib/composer-collapse";
import { restoreFiles, takeReadyFiles } from "../../lib/composer-files";
import { resetMessageFeedback } from "../../lib/message-send";
import { NARROW, SHORT } from "../../lib/viewport";

await initI18n("zh-Hans");

const media = vi.hoisted(() => new Set<string>());
vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({ get matches() { return media.has(query); }, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

const captured = vi.hoisted(() => ({
  session: { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session,
  assistant: undefined as AssistantInfo | undefined,
  conn: "online" as "online" | "connecting" | "offline",
}));
const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "", streamEnded: false, streamEndedThrough: undefined as number | undefined }));
const toast = vi.hoisted(() => vi.fn());
vi.mock("../../ui/atoms", async (orig) => ({ ...await orig<typeof import("../../ui/atoms")>(), toast }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/store", async (importOriginal) => {
  const store = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...store,
    getSession: () => captured.session,
    useStore: <T,>(select: (s: ReturnType<typeof store.getState>) => T) =>
      select({ ...store.getState(), conn: captured.conn, sessions: { hub: [captured.session] }, ...(captured.assistant && { assistant: captured.assistant }) }),
  };
});
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", id: "c1" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView } = await import("./ChatView");
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  // The first dock bar suspends while its module loads. Timer ticks alone can finish before it renders.
  await act(() => vi.dynamicImportSettled());
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const dockBar = () => host.querySelector("[data-running-status]");
const liveWorkLine = () => host.querySelector('[data-work-group="live"]');
const sendFeedback = () => host.querySelector("[data-message-feedback]");
// Activity stays in the stream: receipt feedback, the live work line, then the answer itself while it streams.
const inStreamIndicator = () => liveWorkLine() ?? sendFeedback() ?? host.querySelector('[data-answer="streaming"]');

beforeEach(async () => {
  media.clear();
  captured.conn = "online";
  toast.mockClear();
  localStorage.clear();
  const { setOutbox } = await import("../../lib/store");
  for (const key of Object.keys((await import("../../lib/store")).getState().outbox)) setOutbox(key, []);
  transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "What should I do today?", ts: "2026-11-13T01:00:00Z" }];
  transcript.loading = false;
  transcript.streaming = "";
  transcript.streamEnded = false;
  transcript.streamEndedThrough = undefined;
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(async () => {
  act(() => root.unmount());
  captured.assistant = undefined;
  (await import("../../lib/store")).reset();
  host.remove();
  vi.unstubAllGlobals();
});

describe("queued messages around a collapsible composer", () => {
  const working: Session = {
    machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", agent: "claude",
    status: "working", state: "working", capabilities: { send: true, queue_edit: true },
  };
  const panel = () => host.querySelector<HTMLElement>("[data-queue-panel]");
  const collapsed = () => host.querySelector<HTMLButtonElement>("[data-composer-collapsed-bar]");
  const collapse = () => host.querySelector<HTMLButtonElement>("[data-composer-collapse-btn]");
  const input = () => host.querySelector<HTMLTextAreaElement>("[data-composer-input]")!;
  const visible = (el: Element | null) => el !== null && !el.closest('[hidden], [aria-hidden="true"]');
  const draw = async (surface: "normal" | "split" | "side-panel" = "normal") => {
    await act(async () => root.render(
      <ComposerSurfaceContext.Provider value={surface}>
        <ChatView mid="hub" sid="c1" assistant={captured.session.assistant} />
      </ComposerSurfaceContext.Provider>,
    ));
    await flush();
  };
  const viewport = (narrow: boolean, short = false) => {
    media.clear();
    if (narrow) media.add(NARROW);
    if (short) media.add(SHORT);
  };
  afterEach(() => {
    act(() => {
      takeReadyFiles("hub/c1");
      resetMessageFeedback();
    });
  });

  it.each(["normal", "split", "side-panel"] as const)("keeps one mounted queue while the %s editor folds and unfolds", async (surface) => {
    viewport(surface === "normal");
    captured.session = { ...working, queued: ["Queued follow-up"] };
    await draw(surface);
    const queue = panel();
    const editor = input();
    expect(collapsed()).not.toBeNull();
    expect(visible(queue)).toBe(true);
    expect(visible(editor)).toBe(false);
    expect(queue?.textContent).toContain("Queued follow-up");

    act(() => collapsed()!.click());
    expect(visible(editor)).toBe(true);
    expect(panel()).toBe(queue);
    act(() => collapse()!.click());
    expect(visible(editor)).toBe(false);
    expect(visible(queue)).toBe(true);
    expect(panel()).toBe(queue);
    expect(input()).toBe(editor);
    expect(host.querySelectorAll("[data-queue-panel]")).toHaveLength(1);
  });

  it("shows relayed messages in the folded Assistant chat", async () => {
    viewport(true);
    captured.session = { ...working, assistant: true, queued: ["Relayed follow-up"], queued_relayed: 1 };
    await draw();
    expect(collapsed()).not.toBeNull();
    const summary = panel()?.querySelector<HTMLButtonElement>("[data-queue-relayed-summary]") ?? null;
    expect(visible(summary)).toBe(true);
    act(() => summary!.click());
    expect(panel()?.querySelector("[data-queue-relayed]")?.textContent).toContain("Relayed follow-up");
    expect(collapsed()).not.toBeNull();
  });

  it.each([false, true])("only reports admission to the originating chat (navigated away: %s)", async (navigated) => {
    let respond!: (response: Response) => void;
    const fetch = vi.fn((url: string, _init?: RequestInit) => url.endsWith("/relays/deliver")
      ? new Promise<Response>((resolve) => { respond = resolve; })
      : Promise.resolve(new Response("{}", { headers: { "Content-Type": "application/json" } })));
    vi.stubGlobal("fetch", fetch);
    viewport(true);
    captured.session = { ...working, assistant: true, queued: ["来自「Review」（稍后唤醒）：Check this"], queued_relayed: 1 };
    const deliver = () => panel()?.querySelector<HTMLButtonElement>("[data-queue-deliver-now]") ?? null;
    captured.conn = "offline";
    await draw();
    expect(panel()).not.toBeNull();
    expect(deliver()).toBeNull();
    captured.conn = "online";
    await draw();
    expect(visible(deliver())).toBe(true);
    act(() => deliver()!.click());
    expect(fetch).toHaveBeenCalledWith("/api/v1/assistant/conversations/c1/relays/deliver", expect.objectContaining({ method: "POST", body: undefined }));

    // The session push can remove the whole queue strip before the POST responds.
    captured.session = { ...captured.session, queued: [], queued_relayed: 0 };
    await draw();
    expect(panel()).toBeNull();
    if (navigated) await act(async () => root.render(null));
    await act(async () => respond(new Response('{"queued_count":1}', { headers: { "Content-Type": "application/json" } })));
    if (navigated) expect(toast).not.toHaveBeenCalled();
    else expect(toast).toHaveBeenCalledExactlyOnceWith(t("chat-queuepanel.delivery_queued", { count: 1 }), "ok");
  });

  it("keeps a local follow-up visible when folded before the hub confirms the queue", async () => {
    viewport(true);
    let acknowledge!: (response: Response) => void;
    vi.stubGlobal("fetch", vi.fn((url: string) => url.endsWith("/messages")
      ? new Promise<Response>((resolve) => { acknowledge = resolve; })
      : Promise.resolve(new Response("{}"))));
    captured.session = { ...working, assistant: true };
    await draw();
    act(() => collapsed()!.click());
    const editor = input();
    const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(editor, "Still sending");
      editor.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')!.click());
    await flush();
    try {
      expect(acknowledge).toBeTypeOf("function");
      act(() => collapse()!.click());
      expect(visible(panel())).toBe(true);
      expect(panel()?.querySelector("[data-queue-row]")?.textContent).toContain("Still sending");
      expect(host.querySelectorAll("[data-queue-row]")).toHaveLength(1);
    } finally {
      acknowledge?.(new Response(JSON.stringify({ ok: true, queued: true })));
      await flush();
    }
  });

  it("opens and focuses a folded editor when pulling back a file-only message, keeping its existing draft and files", async () => {
    viewport(true);
    const queued = '<persona-file kind="file" path="/demo/queued.txt" name="queued.txt" />';
    const fetchMock = vi.fn(async (url: string) => new Response(JSON.stringify(url.endsWith("/queue") ? { queue: [queued] } : {})));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = { ...working, queued: [queued] };
    await draw();
    act(() => collapsed()!.click());
    const editor = input();
    const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(editor, "Keep these words");
      editor.dispatchEvent(new Event("input", { bubbles: true }));
      restoreFiles("hub/c1", [{ kind: "file", path: "/demo/draft.txt", name: "draft.txt" }]);
    });
    act(() => collapse()!.click());
    const edit = panel()?.querySelector<HTMLButtonElement>("[data-queue-edit]") ?? null;
    expect(visible(edit)).toBe(true);
    await act(async () => edit!.click());
    await flush();
    await act(async () => { await new Promise<void>((done) => requestAnimationFrame(() => done())); });

    expect(fetchMock).toHaveBeenCalledWith(expect.stringMatching(/\/queue$/), expect.objectContaining({ body: JSON.stringify({ keep: [] }) }));
    expect(collapsed()).toBeNull();
    expect(document.activeElement).toBe(editor);
    expect(editor.value).toBe("Keep these words");
    expect(host.querySelector("[data-composer-attachments]")?.textContent).toContain("draft.txt");
    expect(host.querySelector("[data-composer-attachments]")?.textContent).toContain("queued.txt");
  });

  it("uses just the status-row queue in a short viewport", async () => {
    viewport(true, true);
    captured.session = { ...working, queued: ["Queued follow-up"] };
    await draw();
    expect(collapsed()).not.toBeNull();
    expect(visible(panel())).toBe(true);
    expect(panel()?.matches("[data-queue-strip]")).toBe(true);
    expect(panel()?.closest("[data-chat-dock-above]")).not.toBeNull();
    act(() => collapsed()!.click());
    expect(host.querySelectorAll("[data-queue-panel]")).toHaveLength(1);
    expect(host.querySelector("[data-composer-top]")).toBeNull();
  });

  it("leaves the empty folded bar without a queue surface", async () => {
    viewport(true);
    captured.session = { ...working };
    await draw();
    expect(collapsed()).not.toBeNull();
    expect(host.querySelector("[data-composer-top]")).toBeNull();
  });

  it("keeps the wide chat queue above the editor without collapse controls", async () => {
    captured.session = { ...working, queued: ["Queued follow-up"] };
    await draw();
    expect(visible(input())).toBe(true);
    expect(visible(panel())).toBe(true);
    expect(panel()?.closest("[data-composer-top]")).not.toBeNull();
    expect(collapsed()).toBeNull();
    expect(collapse()).toBeNull();
  });
});

describe("follow-up delivery while a reply is running", () => {
  const working: Session = {
    machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code",
    agent: "agy", assistant: true, source_kind: "runtime", launcher: "agy", model: "model-a", effort: "medium",
    status: "working", state: "working", capabilities: { send: true, queue_send_now: true },
  };
  const draw = async () => {
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant={captured.session.assistant} />));
    await flush();
  };
  const expectDelivery = (placeholder: string, label: string, title: string) => {
    expect(host.querySelector("textarea")?.placeholder).toBe(placeholder);
    const button = host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]');
    expect(button?.getAttribute("aria-label")).toBe(label);
    expect(button?.title).toBe(title);
  };
  const expectQueue = (placeholder = t("chat-chatview.queue_placeholder")) =>
    expectDelivery(placeholder, t("chat-composer.queue"), t("chat-composer.queue_hint"));
  const expectImmediate = () => expectDelivery("补充消息，立即发送", "立即发送", "立即发送（Enter）");
  const setPreference = (on: boolean) => {
    captured.assistant = { machine_id: "hub", conversations: [], interject_background: on };
  };

  it.each([1, 2, 4])("keeps recovery on each bubble and sends normally with %i expired receipts", async (count) => {
    const undelivered = Array.from({ length: count }, (_, i) => ({
      id: `expired-${i}`, text: `Earlier message ${i}`, at: "2026-11-13T00:00:00Z",
      state: "failed" as const, reason: "receipt_expired" as const, error: "Delivery was not confirmed",
    }));
    captured.session = { ...working, status: "idle", state: "needs_you", undelivered };
    await draw();
    expectDelivery(t("chat-chatview.reply_placeholder", { name: "Persona" }), t("chat-composer.send"), t("chat-composer.send_hint"));
    const banner = host.querySelector("[data-delivery-banner]")!;
    expect(banner.textContent).toBe(t("chat-undeliveredbubbles.banner_expired", { count }));
    expect(banner.querySelector('button, [role="alert"], .text-red')).toBeNull();
    expect(host.querySelectorAll("[data-undelivered]")).toHaveLength(count);
    for (const message of undelivered) {
      const bubble = host.querySelector(`[data-undelivered="${message.id}"]`)!;
      expect(bubble.textContent).toContain(message.text);
      expect(bubble.querySelectorAll('[role="alert"]')).toHaveLength(1);
      expect([...bubble.querySelectorAll('[role="alert"] button')].map((b) => b.textContent)).toEqual([
        t("chat-undeliveredbubbles.resend"), t("chat-undeliveredbubbles.ignore"),
      ]);
    }
  });

  it("switches the Assistant composer between queue and immediate delivery in the open chat", async () => {
    captured.session = working;
    setPreference(false);
    await draw();
    expectQueue();
    setPreference(true);
    await draw();
    expectImmediate();
    setPreference(false);
    await draw();
    expectQueue();
  });

  it.each<[string, Partial<Session>]>([
    ["compaction", { compaction: { state: "running", started_at: "2026-11-13T01:00:01Z" } }],
    ["an approval wait", { status: "blocked", state: "needs_you" }],
    ["an approval before the phase changes", { pending_interactions: 1 }],
    ["a native queued follow-up", { queued: ["Earlier follow-up", "Assistant update"], queued_relayed: 1 }],
    ["a new model", { model_pick: { launcher: "agy", model: "model-b" } }],
    ["a new effort", { model_pick: { launcher: "agy", model: "model-a", effort: "high" } }],
    ["a launcher switch", { pending_switch: { launcher: "other" } }],
    ["a pending permission change", { bypass_pending: true }],
    ["a guest chat", { guest: true }],
    ["an inbox chat", { origin: "inbox" }],
  ])("keeps queue delivery during %s with immediate delivery enabled", async (_reason, patch) => {
    captured.session = { ...working, ...patch };
    setPreference(true);
    await draw();
    expectQueue();
  });

  it("keeps the background wait prompt when Antigravity holds its queue", async () => {
    captured.session = { ...working, background_waiting: true };
    setPreference(true);
    await draw();
    expectQueue(t("chat-chatview.queue_placeholder_background"));
  });

  it("sends immediately across Assistant runtimes (native Claude, Agent SDK, Codex, generic runtime) when enabled", async () => {
    setPreference(true);
    for (const patch of [
      { agent: "claude", source_kind: undefined, launcher: "claude" },
      { agent: "claude", runtime: "agentsdk" },
      { agent: "codex", source_kind: "runtime" },
      { agent: "other", source_kind: "runtime" },
    ]) {
      captured.session = { ...working, ...patch };
      await draw();
      expectImmediate();
    }
  });

  it("switches busy Agent sessions between Queue and Steer with the unified preference", async () => {
    captured.session = { ...working, assistant: false, agent: "claude", capabilities: { send: true, queue_edit: true, queue_send_now: true } };
    setPreference(false);
    await draw();
    expectQueue();
    setPreference(true);
    await draw();
    expectImmediate();
    captured.session = { ...captured.session, status: "blocked", state: "needs_you" };
    await draw();
    expectQueue();
  });

  it("hides the composer follow-up toggle when idle or guarded, and syncs PUT /assistant when flipped during a busy turn", async () => {
    pinFollowUpMode();
    const toggle = () => host.querySelector<HTMLButtonElement>('[data-testid="composer-follow-up-mode"]');
    const puts: Record<string, unknown>[] = [];
    let putResult: () => Response = () => new Response(JSON.stringify({ manager: "assistant", interject_background: true }), { status: 200 });
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const path = String(input).split("?")[0];
      if (path.endsWith("/assistant") && init?.method === "PUT") {
        puts.push(JSON.parse(String(init.body)));
        return putResult();
      }
      if (path.endsWith("/assistant")) {
        return new Response(JSON.stringify(captured.assistant ?? { manager: "assistant", interject_background: false }), { status: 200 });
      }
      return new Response("{}", { status: 200 });
    }));

    // Idle composer: toggle is absent (keeps default idle screen uncluttered).
    setPreference(false);
    captured.session = { ...working, status: "idle", state: "idle", assistant: false, agent: "claude" };
    await draw();
    expect(toggle()).toBeNull();

    // Busy working Agent: toggle shows Queue and flips optimistically to Steer on click, saving PUT /assistant.
    captured.session = { ...working, assistant: false, agent: "claude", capabilities: { send: true, queue_edit: true, queue_send_now: true } };
    await draw();
    expect(toggle()?.getAttribute("data-follow-up-mode")).toBe("queue");
    expect(toggle()?.getAttribute("aria-pressed")).toBe("false");
    putResult = () => {
      captured.assistant = { machine_id: "hub", conversations: [], interject_background: true };
      return new Response(JSON.stringify({ interject_background: true }), { status: 200 });
    };
    await act(async () => toggle()!.click());
    await flush();
    expect(puts).toEqual([{ interject_background: true }]);
    await draw();
    expect(toggle()?.getAttribute("data-follow-up-mode")).toBe("immediate");
    expect(toggle()?.getAttribute("aria-pressed")).toBe("true");
    expectImmediate();

    // Rejection rolls back cleanly and notifies via toast.
    putResult = () => new Response(JSON.stringify({ error: "Denied" }), { status: 403 });
    await act(async () => toggle()!.click());
    await flush();
    expect(toast).toHaveBeenCalledWith(expect.stringContaining("Denied"), "error");
    expect(toggle()?.getAttribute("data-follow-up-mode")).toBe("immediate");

    // Safety-guarded needs_you hides the toggle and forces Queue mode.
    captured.session = { ...captured.session, status: "blocked", state: "needs_you" };
    await draw();
    expect(toggle()).toBeNull();
    expectQueue();
  });

  it("keeps a different Assistant manager's preference out of this conversation", async () => {
    captured.session = { ...working, manager: "work" };
    captured.assistant = { manager: "assistant", machine_id: "hub", conversations: [], interject_background: true };
    await draw();
    expectQueue();
  });

  it("sends immediately on direct Codex peers and queues on Codex peers with a queue", async () => {
    pinFollowUpMode();
    setPreference(false);
    captured.session = { ...working, assistant: false, agent: "codex", source_kind: "codex_app_server", capabilities: { send: true } };
    await draw();
    expectImmediate();
    // Direct Codex peer without queue capability must not show a contradictory Queue toggle.
    expect(host.querySelector('[data-testid="composer-follow-up-mode"]')).toBeNull();
    captured.session = { ...captured.session, capabilities: { send: true, queue_send_now: true } };
    await draw();
    expectQueue();
    expect(host.querySelector('[data-testid="composer-follow-up-mode"]')?.getAttribute("data-follow-up-mode")).toBe("queue");
  });
});

describe("the Persona conversation says its foreground turn exactly once (#6230)", () => {
  it.each([true, false])("shows one compaction status with queued input and relays (Assistant route: %s)", async (assistant) => {
    captured.session = {
      machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code",
      state: "working", status: "working", assistant: true,
      capabilities: { send: true, interrupt: false },
      compaction: { state: "running", started_at: "2026-11-13T01:00:01Z" },
      // i18n-ignore: match the hub's relay prefix.
      queued: ["Owner's next request", "来自「Example chat」：Background update"],
      queued_relayed: 1,
      undelivered: [{
        id: "waiting", text: "Waiting for delivery", at: "2026-11-13T01:00:02Z",
        state: "waiting", reason: "queued", error: "Will send after the current reply",
      }],
    };
    const render = () => act(() => root.render(<ChatView mid="hub" sid="c1" assistant={assistant} />));
    render();
    await flush();

    const compaction = [...host.querySelectorAll('[role="status"]')].filter(el => el.textContent === t("assistant-assistantchat.compacting"));
    expect(compaction).toHaveLength(1);
    expect(compaction[0].classList.contains("shadow-card")).toBe(false);
    expect(inStreamIndicator()).toBeNull();
    expect(host.textContent).not.toContain(t("chat-empty-response.no_response"));
    expect(dockBar()).toBeNull();
    expect(host.querySelector("[data-queue-header], [data-delivery-banner]")).toBeNull();
    expect(host.querySelector("[data-queue-row]")?.textContent).toContain("Owner's next request");
    const relay = host.querySelector<HTMLButtonElement>("[data-queue-relayed-summary]")!;
    expect(relay.getAttribute("aria-expanded")).toBe("false");
    expect(relay.querySelector("[data-queue-relayed-when]")).toBeNull();
    act(() => relay.click());
    expect(host.querySelector("[data-queue-relayed-list]")?.textContent).toContain("Background update");

    const footnote = host.querySelector('[data-undelivered="waiting"] [role="status"] span');
    expect(footnote?.classList.contains("text-ink-2")).toBe(true);
    expect(footnote?.textContent).toBe(t("chat-undeliveredbubbles.queued_default"));
    expect(host.querySelector("textarea")?.placeholder).toBe("补充消息，排队发送");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="composer-send"]')?.title).toBe("排队发送（Enter）");

    transcript.streaming = "An actual streamed reply";
    render();
    await flush();
    expect(host.querySelector('[data-answer="streaming"]')?.textContent).toContain(transcript.streaming);
  });

  it("closes the task tray before Escape can interrupt a foreground turn", async () => {
    captured.session = { ...captured.session, status: "working", state: "working", capabilities: { send: true, interrupt: true } };
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    const entry = host.querySelector<HTMLButtonElement>('[data-tray-entry="needs"]')!;
    const composer = host.querySelector<HTMLElement>("[data-composer-input]")!;
    const escape = (target: EventTarget, repeat = false) => target.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true, repeat }));
    act(() => entry.click());
    await flush();
    act(() => { composer.focus(); escape(composer); });
    expect(entry.getAttribute("aria-expanded")).toBe("false");
    expect(document.activeElement).toBe(entry);
    act(() => { escape(entry, true); });
    expect(vi.mocked(fetch).mock.calls.some(([url]) => String(url).endsWith("/interrupt"))).toBe(false);
  });

  it("hides the dock bar across the whole working turn, keeping one in-stream indicator", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(dockBar()).toBeNull();

    // Reloading with cached history keeps the live work line in place and leaves the dock hidden.
    act(() => { transcript.loading = true; root.render(<ChatView mid="hub" sid="c1" assistant />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();
    expect(sendFeedback()).toBeNull();
    expect(host.querySelectorAll('[data-work-group="live"], [data-message-feedback]')).toHaveLength(1);

    // The streamed answer remains visible while the reload is still pending.
    act(() => { transcript.streaming = "The answer so far"; root.render(<ChatView mid="hub" sid="c1" assistant />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(sendFeedback()).toBeNull();
    expect(host.querySelector('[data-answer="streaming"]')?.textContent).toContain("The answer so far");
    act(() => { transcript.loading = false; transcript.streaming = ""; root.render(<ChatView mid="hub" sid="c1" assistant />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();
  });

  it("shows Processing feedback on a brand-new working Persona conversation before its first transcript item arrives", async () => {
    const { noteSent } = await import("../../lib/outbox");
    transcript.items = [];
    noteSent("hub", "c1", { text: "Inspect the current workspace" });
    captured.session = { machine_id: "hub", session_id: "c1", title: "", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant starting />));
    await flush();
    expect(dockBar()).toBeNull();
    expect(sendFeedback()?.getAttribute("data-message-feedback")).toBe("processing");
    expect(inStreamIndicator()).not.toBeNull();
  });

  // The sending / awaiting window (an outbox message on its way, before the hub reports working) is covered end to end in
  // ChatView.failure.test.tsx, which drives the real message-send feedback and asserts the dock bar is null while the
  // in-stream "sending"/"processing" feedback is the one indicator.

  it("brings the dock bar back for background-only work the turn leaves behind", async () => {
    // state stays "working" but only background commands wait, so the turn is drawn finished (backgroundOnly): the stream
    // shows only quiet fold rows and the dock bar is allowed again.
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", background_waiting: true } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(dockBar()).not.toBeNull();
    act(() => { transcript.loading = true; root.render(<ChatView mid="hub" sid="c1" assistant />); });
    await flush();
    expect(dockBar()).not.toBeNull();
    expect(sendFeedback()).toBeNull();
  });

  it("draws an ended turn with a working background command finished and brings the dock bar back", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", background_working: true,
      background: [{ id: "build", kind: "shell", description: "Build release", command: "make release", started_at: "2026-11-13T01:00:02Z" }] } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(liveWorkLine()).toBeNull();
    expect(dockBar()).not.toBeNull();
    expect(dockBar()?.getAttribute("data-running-background")).toBe("command");
  });

  it("still draws the dock bar throughout in an Agent chat", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
    act(() => { transcript.loading = true; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).not.toBeNull();
  });

  it("keeps an Agent's existing wait and subagent bars while the answer streams", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", background_working: true, background_waiting: true,
      background: [{ id: "wait", kind: "shell", description: "Wait for CI", command: "gh pr checks --watch", started_at: "2026-11-13T01:00:02Z" }] } as Session;
    transcript.streaming = "The answer so far";
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(dockBar()?.getAttribute("data-running-background")).toBe("waiting");

    captured.session = { ...captured.session, background_waiting: false,
      subagents: [{ id: "a", session_id: "c1@a", running: true, background: true }] } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(dockBar()?.getAttribute("data-running-background")).toBe("subtasks");
  });
});

// A Persona conversation opened from the generic agent session route (/s/<mid>/<sid>) mounts ChatView without the
// `assistant` prop; only session.assistant marks it. The foreground turn still says its state once (#6230, follow-up:
// supervisor and other non-main Persona chats showed the line twice on that route).
describe("a Persona conversation on the generic session route says its foreground turn exactly once (#6230)", () => {
  it("hides the dock bar across the whole working turn without the assistant prop, keeping one in-stream indicator", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Supervisor", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: true } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(dockBar()).toBeNull();

    // The generic route still uses the cached work line during a reload.
    act(() => { transcript.loading = true; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();
    expect(sendFeedback()).toBeNull();
    expect(host.querySelectorAll('[data-work-group="live"], [data-message-feedback]')).toHaveLength(1);

    // An empty transcript while loading renders only the single "Loading chat" loader, never a second "Processing…" spinner.
    const cached = transcript.items;
    act(() => { transcript.items = []; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).toBeNull();
    expect(sendFeedback()).toBeNull();
    const statuses = [...host.querySelectorAll('[role="status"]')];
    expect(statuses).toHaveLength(1);
    expect(statuses[0]?.textContent).toContain("正在加载对话");
    expect(host.textContent).not.toContain("处理中…");
    act(() => { transcript.items = cached; transcript.loading = false; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();

    // streaming the answer: still one place, never the dock bar
    act(() => { transcript.streaming = "The answer so far"; root.render(<ChatView mid="hub" sid="c1" />); });
    await flush();
    expect(dockBar()).toBeNull();
    expect(inStreamIndicator()).not.toBeNull();
    act(() => { transcript.streaming = ""; root.render(<ChatView mid="hub" sid="c1" />); });
  });

  it("brings the dock bar back for background-only work on the generic route", async () => {
    // state stays "working" but only a background wait remains, so the turn is drawn finished (backgroundOnly): the
    // stream shows only quiet fold rows and the dock bar is allowed again, keeping background work announced once.
    captured.session = { machine_id: "hub", session_id: "c1", title: "Supervisor", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: true, background_waiting: true } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
  });

  it("keeps the dock bar for a plain Agent session on the generic route even when a session object carries no prop", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
  });
});

describe("Agent chats never render duplicate competing Working… timers (#12380)", () => {
  const workClocks = () => host.querySelectorAll("[data-work-elapsed]");
  const dockClocks = () => host.querySelectorAll("[data-running-elapsed]");

  it("renders only the dock status bar timer before any tool steps arrive after launch handoff", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "Fix the bug", ts: "2026-11-13T01:00:00Z" }];
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
    expect(dockClocks()).toHaveLength(1);
    expect(liveWorkLine()).toBeNull();
    expect(workClocks()).toHaveLength(0);
  });

  it("keeps the expandable live work summary when tool steps exist without duplicating foreground verb or elapsed timer", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Fix the bug", ts: "2026-11-13T01:00:00Z" },
      { id: "t1#0", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: "call-1", tool_input: { command: "git status" }, ts: "2026-11-13T01:00:01Z" },
      { id: "t1-r#0", seq: 3, role: "user", kind: "tool_result", tool_use_id: "call-1", text: "clean", ts: "2026-11-13T01:00:02Z" },
    ];
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
    expect(dockBar()?.querySelector("[data-running-verb]")).toBeNull();
    expect(dockClocks()).toHaveLength(0);
    expect(liveWorkLine()?.textContent).toContain("进行中");
    expect(liveWorkLine()?.querySelector<HTMLButtonElement>(":scope > button")?.getAttribute("aria-expanded")).toBe("false");
    expect(workClocks()).toHaveLength(1);
  });

  it("keeps the live work line above batched streamed text in an Agent chat with only one elapsed timer", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "Fix the bug", ts: "2026-11-13T01:00:00Z" }];
    transcript.streaming = "Investigating now.";
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(dockBar()).not.toBeNull();
    expect(dockClocks()).toHaveLength(0);
    expect(liveWorkLine()).not.toBeNull();
    expect(workClocks()).toHaveLength(1);
  });

  it("still shows the in-stream elapsed timer in Persona chats where the dock bar is hidden", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Persona", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: true } as Session;
    transcript.items = [{ id: "u1#0", seq: 1, role: "user", kind: "text", text: "What is next?", ts: "2026-11-13T01:00:00Z" }];
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(dockBar()).toBeNull();
    expect(liveWorkLine()).not.toBeNull();
    expect(workClocks()).toHaveLength(1);
  });

  it("renders a single Loading chat spinner when entering a working Assistant chat whose history is still loading", async () => {
    captured.session = { machine_id: "hub", session_id: "c1", title: "Persona", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: true } as Session;
    transcript.items = [];
    transcript.loading = true;
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(dockBar()).toBeNull();
    expect(sendFeedback()).toBeNull();
    const loaders = [...host.querySelectorAll('[role="status"]')];
    expect(loaders).toHaveLength(1);
    expect(loaders[0]?.textContent).toContain("正在加载对话");
    expect(host.textContent).not.toContain("处理中…");
  });
});

describe("launch handoff pending message state (#16657)", () => {
  it("renders an accepted launch handoff bubble as sent, shows Processing only before working, and settles on client_msg_id", async () => {
    const { getState, putLaunch } = await import("../../lib/store");
    const launch = {
      id: "local-16657",
      machineId: "hub",
      cwd: "/code",
      launcher: "agy",
      text: "Check the broken view",
      attachments: [],
      phase: "ready" as const,
      session: { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "idle" as const, state: "idle" as const, launcher: "agy" },
      outgoing: { text: "Check the broken view", images: [{ mime: "image/png", data: "iVBORw0KGgo=" }] },
      uploaded: {},
      startOpId: "start-16657",
      startPromptOpId: "start-prompt-16657",
      messageId: "msg-launch-16657",
      handoffAt: Date.now(),
    };
    putLaunch(launch);
    try {
      // Before the hub reports working and before the transcript echoes the first prompt:
      // POST /messages has already succeeded, so the handed-off bubble is "sent" (not dimmed "sending")
      // and the inline feedback says "Processing…" rather than "Sending…".
      captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "idle", state: "idle", launcher: "agy" } as Session;
      transcript.items = [];
      await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
      await flush();
      const bubble = host.querySelector("[data-user-bubble]");
      expect(bubble?.getAttribute("data-send-state")).toBe("sent");
      expect(sendFeedback()?.getAttribute("data-message-feedback")).toBe("processing");

      // Once the session is already working (even before the transcript echoes the prompt):
      // never show a competing "Sending…" spinner underneath the live work state.
      captured.session = { ...captured.session, status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" } as Session;
      await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
      await flush();
      expect(host.querySelector("[data-user-bubble]")?.getAttribute("data-send-state")).toBe("sent");
      expect(sendFeedback()).toBeNull();

      // Once the transcript item arrives with the matching client_msg_id (even without the attached image in the
      // transcript item), the pending launch bubble settles immediately with no duplicate bubble.
      transcript.items = [{
        id: "u1#0",
        seq: 1,
        role: "user",
        kind: "text",
        text: "Check the broken view",
        client_msg_id: "msg-launch-16657",
        ts: "2026-11-13T01:00:00Z",
      }];
      await act(async () => root.render(<ChatView mid="hub" sid="c1" />));
      await flush();
      const bubbles = host.querySelectorAll("[data-user-bubble]");
      expect(bubbles).toHaveLength(1);
      expect(bubbles[0]?.hasAttribute("data-send-state")).toBe(false);
      expect(sendFeedback()).toBeNull();
      expect(getState().launches[launch.id]?.outgoing).toBeUndefined();
    } finally {
      putLaunch({ ...launch, phase: "failed", outgoing: undefined, handoffAt: undefined });
    }
  });
});

describe("foreground Stop and Esc are hidden when only background work remains", () => {
  const stopBtn = () => host.querySelector<HTMLButtonElement>(`[data-testid="composer-stop"]`);
  const barInterruptBtn = () => dockBar()?.querySelector<HTMLButtonElement>(`button`);
  const composerInput = () => host.querySelector<HTMLTextAreaElement>("textarea");
  const escapeKey = () => act(() => {
    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
  });

  it("hides dock interrupt, composer Stop, queue placeholder, and Esc shortcut during background-only state", async () => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: true,
      background: [{ id: "hub/task-1", kind: "monitor", description: "Timer: 3m", started_at: "2026-11-13T01:00:02Z" }],
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(dockBar()).not.toBeNull();
    expect(barInterruptBtn()).toBeNull();
    expect(stopBtn()).toBeNull();
    expect(composerInput()?.getAttribute("placeholder")).toBe(t("chat-chatview.agent_placeholder"));

    const callsBefore = fetchMock.mock.calls.length;
    escapeKey();
    await flush();
    expect(fetchMock.mock.calls.slice(callsBefore).some(([url]) => String(url).includes("/interrupt"))).toBe(false);
  });

  it.each([true, false])("keeps foreground Interrupt only in the composer and supports Esc (bar shown: %s)", async (shown) => {
    media.add("(min-width: 640px)");
    media.add(NARROW);
    const chrome = await import("./conversation-chrome-placements");
    const placement = vi.spyOn(chrome, "projectConversationChrome").mockReturnValue({
      ...chrome.DEFAULT_CONVERSATION_CHROME, showRunningStatusBar: shown,
    });
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: false,
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    placement.mockRestore();
    expect(Boolean(dockBar())).toBe(shown);
    expect(barInterruptBtn() ?? null).toBeNull();
    const expand = host.querySelector<HTMLButtonElement>("[data-composer-collapsed-bar]")!;
    expect(expand.nextElementSibling).toBe(stopBtn());
    act(() => expand.click());
    expect(host.querySelectorAll('[data-testid="composer-stop"]')).toHaveLength(1);
    expect(stopBtn()?.closest('[aria-hidden="true"]')).toBeNull();
    expect(composerInput()?.getAttribute("placeholder")).toBe(t("chat-chatview.queue_placeholder"));

    escapeKey();
    await flush();
    expect(fetchMock.mock.calls.some(([url]) => String(url).endsWith("/interrupt"))).toBe(true);
  });

  it("also hides Stop and Esc for background-only runtime agents/workflows where backgroundTurn returns null", async () => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: true,
      background: [{ id: "hub/task-2", kind: "agent", description: "Subagent", started_at: "2026-11-13T01:00:02Z" }],
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(barInterruptBtn()).toBeNull();
    expect(stopBtn()).toBeNull();
    expect(composerInput()?.getAttribute("placeholder")).toBe(t("chat-chatview.agent_placeholder"));

    const callsBefore = fetchMock.mock.calls.length;
    escapeKey();
    await flush();
    expect(fetchMock.mock.calls.slice(callsBefore).some(([url]) => String(url).includes("/interrupt"))).toBe(false);
  });

  it("clears stopping state immediately when interrupting transitions into background-only work", async () => {
    const fetchMock = vi.fn(async (_url: string | URL | Request, _init?: RequestInit) => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    vi.stubGlobal("fetch", fetchMock);
    const fg = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: false,
    } as Session;
    captured.session = fg;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    act(() => { stopBtn()!.click(); });
    await flush();

    // State remains "working" because background work continues; stopping lock must clear right away.
    captured.session = {
      ...fg,
      background_working: true,
      background: [{ id: "hub/task-2", kind: "agent", description: "Subagent", started_at: "2026-11-13T01:00:02Z" }],
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(stopBtn()).toBeNull();

    // Starting another foreground turn sees an enabled Stop button rather than staying disabled for STOP_SETTLE_MS.
    captured.session = fg;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("unlocks Stop as soon as the hub settles the interrupt, even while the row still says working", async () => {
    const fetchMock = vi.fn(async (url: string | URL | Request, init?: RequestInit) => {
      if (String(url).endsWith("/interrupt") && init?.method === "POST") {
        return new Response(JSON.stringify({ ok: true, settled: true }), { status: 200, headers: { "Content-Type": "application/json" } });
      }
      return new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } });
    });
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "agy",
      source_kind: "runtime",
      capabilities: { send: true, interrupt: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: false,
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();
    expect(stopBtn()?.disabled).toBe(false);

    act(() => { stopBtn()!.click(); });
    await flush();
    expect(fetchMock.mock.calls.some(([url]) => String(url).endsWith("/interrupt"))).toBe(true);
    // No status push yet: the settled answer alone ends the stopping lock.
    expect(stopBtn()?.getAttribute("aria-label")).toBe(t("chat-composer.interrupt"));
    expect(stopBtn()?.disabled).toBe(false);
  });

  it("does not route new sends into QueuePanel while only background work runs", async () => {
    let resolveSend!: (r: Response) => void;
    const fetchMock = vi.fn(() => new Promise<Response>((res) => { resolveSend = res; }));
    vi.stubGlobal("fetch", fetchMock);
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Agent",
      agent: "claude",
      capabilities: { send: true, interrupt: true, queue_edit: true },
      cwd: "/code",
      status: "working",
      state: "working",
      state_since: "2026-11-13T01:00:01Z",
      background_working: true,
      background: [{ id: "hub/task-2", kind: "agent", description: "Subagent", started_at: "2026-11-13T01:00:02Z" }],
    } as Session;
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    const box = composerInput()!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(box, "Start next turn");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => {
      box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true }));
    });
    await flush();

    expect(host.querySelector("[data-queue-panel]")).toBeNull();
    resolveSend(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    await flush();
  });

  it("never shows message feedback alongside a live work group when the echoed turn renders while state is still idle", async () => {
    const { resetMessageFeedback } = await import("../../lib/message-send");
    let resolveSend!: (r: Response) => void;
    let clientMsgId = "";
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      if (String(input).includes("/messages") && init?.method === "POST") {
        clientMsgId = JSON.parse(String(init.body ?? "{}")).client_msg_id ?? "";
        return new Promise<Response>((res) => { resolveSend = res; });
      }
      return Promise.resolve(new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } }));
    }));
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle", capabilities: { send: true } } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "What should I do today?", ts: "2026-11-13T01:00:00Z" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Ready to help.", ts: "2026-11-13T01:00:00Z" },
    ];
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();

    const box = composerInput()!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      setValue.call(box, "Also check test coverage");
      box.dispatchEvent(new Event("input", { bubbles: true }));
    });
    act(() => {
      host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-composer.send")}"]`)!.click();
    });
    await flush();
    expect(clientMsgId).not.toBe("");
    expect(sendFeedback()?.getAttribute("data-message-feedback")).toBe("sending");

    resolveSend(new Response(JSON.stringify({ ok: true }), { status: 200, headers: { "Content-Type": "application/json" } }));
    await flush();
    expect(sendFeedback()?.getAttribute("data-message-feedback")).toBe("processing");
    expect(liveWorkLine()).toBeNull();

    // Even when the echoed user item renders without clearing message-send first and session.state is still "idle",
    // liveSeg takes ownership of the turn indicator so Processing… and Working… never overlap.
    act(() => {
      transcript.items = [
        ...transcript.items,
        { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Also check test coverage", ts: new Date().toISOString() },
      ];
      root.render(<ChatView mid="hub" sid="c1" assistant />);
    });
    await flush();

    expect(liveWorkLine()).not.toBeNull();
    expect(sendFeedback()).toBeNull();
    expect(host.querySelectorAll('[data-work-group="live"], [data-message-feedback]')).toHaveLength(1);
    act(() => resetMessageFeedback());
  });

  it.each([
    { assistant: true, label: "正在处理…" },
    { assistant: false, label: "进行中" },
  ])("shows working after a complete reply in an open turn (assistant=$assistant)", async ({ assistant, label }) => {
    captured.session = { ...captured.session, assistant, status: "working", state: "working", state_since: "2026-11-13T01:00:01Z" };
    transcript.items.push(
      { id: "t1#0", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Read", tool_use_id: "read" },
      { id: "r1#0", seq: 3, role: "user", kind: "tool_result", tool_use_id: "read", text: "OK" },
      { id: "a1#0", seq: 4, role: "assistant", kind: "text", text: "Here is the complete report." },
    );

    act(() => root.render(<ChatView mid="hub" sid="c1" assistant={assistant} />));
    await flush();

    expect(host.textContent).toContain("Here is the complete report.");
    expect((liveWorkLine() ?? dockBar())?.textContent).toContain(label);
    expect(host.querySelector('[data-answer="streaming"]')).toBeNull();
  });

  it("Agent chats show the active action, completed steps and one elapsed timer together", async () => {
    const { turnCapsule } = await import("./TurnStatusCapsule");
    await turnCapsule.load();
    captured.session = { machine_id: "hub", session_id: "c1", title: "Agent", cwd: "/code", status: "working", state: "working", state_since: "2026-11-13T01:00:01Z", assistant: false } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Inspect and test", ts: "2026-11-13T01:00:00Z" },
      { id: "t1#0", seq: 2, role: "assistant", kind: "tool_use", tool_name: "Read", tool_use_id: "call-1", tool_input: { file_path: "src/a.ts" }, ts: "2026-11-13T01:00:01Z" },
      { id: "t1-r#0", seq: 3, role: "user", kind: "tool_result", tool_use_id: "call-1", text: "ok", ts: "2026-11-13T01:00:02Z" },
      { id: "t2#0", seq: 4, role: "assistant", kind: "tool_use", tool_name: "Bash", tool_use_id: "call-2", tool_input: { command: "npm test" }, ts: "2026-11-13T01:00:03Z" },
    ];
    act(() => root.render(<ChatView mid="hub" sid="c1" />));
    await flush();

    expect(dockBar()?.querySelector("[data-running-verb]")).toBeNull();
    expect(dockBar()?.querySelectorAll("[data-running-elapsed]")).toHaveLength(0);
    const live = liveWorkLine();
    expect(live?.textContent).toContain("正在跑测试");
    expect(live?.querySelector(".chat-shimmer")).not.toBeNull();
    expect(live?.textContent).not.toContain("读取 1 个文件");
    expect(live?.textContent).not.toContain("运行 1 条命令");
    expect(live?.textContent).not.toContain("进行中");
    expect(live?.querySelector("[data-work-elapsed]")).not.toBeNull();
    expect(live?.querySelector("[data-work-steps]")?.textContent).toBe("已完成 1 步");
  });
});


describe("previous reply translation while another turn starts (#19309)", () => {
  it.each([true, false])("keeps translation through pending send and streaming (assistant=%s)", async (assistant) => {
    const { setOutbox } = await import("../../lib/store");
    const { outboxKey } = await import("../../lib/outbox");
    const { setToken } = await import("../../lib/api");
    setToken(`translation-19309-${assistant}`);
    const translated = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      const isTranslation = String(url).endsWith("/translate/message");
      if (isTranslation) translated();
      return new Response(JSON.stringify(isTranslation ? { text: "Translated previous reply" } : {}),
        { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    captured.session = { machine_id: "hub", session_id: "c1", title: "Conversation", cwd: "/code", status: "idle", state: "idle" } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "First question" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Completed previous reply" },
    ];
    const draw = async () => {
      await act(async () => {
        root.render(<ChatView mid="hub" sid="c1" assistant={assistant} />);
        await vi.dynamicImportSettled();
      });
      await flush();
      await act(async () => { await vi.dynamicImportSettled(); });
    };
    const previous = () => host.querySelector('[data-items="a1#0"]')?.closest("[data-segment]");
    const toggle = () => previous()?.querySelector<HTMLButtonElement>('[data-reply-bar] [data-testid="reply-translate"]');
    await draw();
    expect(toggle()).toBeTruthy();
    await act(async () => { toggle()!.click(); await vi.dynamicImportSettled(); });
    await flush();
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    // A new prompt is still local; the transcript ends at the completed answer.
    setOutbox(outboxKey("hub", "c1"), [{ id: "next-prompt", text: "Next question", images: [], at: Date.now(), state: "sending" }]);
    await draw();
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    expect(toggle()?.disabled).toBe(false);
    await act(async () => toggle()!.click());
    expect(previous()?.textContent).toContain("Completed previous reply");
    await act(async () => toggle()!.click());
    expect(translated).toHaveBeenCalledTimes(1);
    // The stream can beat the prompt's transcript echo. It belongs after the pending bubble,
    // never inside the previous answer (including the end-marker / saved-item gap).
    captured.session = { ...captured.session, status: "working", state: "working" } as Session;
    transcript.streaming = "New words before the prompt echo";
    await draw();
    const pendingStream = host.querySelector('[data-answer="streaming"]');
    expect(pendingStream?.textContent).toContain("New words before the prompt echo");
    const pendingBubble = [...host.querySelectorAll("[data-user-bubble]")].at(-1)!;
    expect(pendingBubble.compareDocumentPosition(pendingStream!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    transcript.streamEnded = true;
    transcript.streamEndedThrough = 2;
    captured.session = { ...captured.session, status: "idle", state: "idle" } as Session;
    await draw();
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    expect(host.querySelector('[data-answer="streaming"]')?.textContent).toContain("New words before the prompt echo");
    transcript.streamEnded = false;
    transcript.streamEndedThrough = undefined;
    // The next turn is echoed and streaming; the previous translation stays mounted.
    setOutbox(outboxKey("hub", "c1"), []);
    transcript.items = [...transcript.items, { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Next question" }];
    captured.session = { ...captured.session, status: "working", state: "working" } as Session;
    transcript.streaming = "The next answer is growing";
    await draw();
    expect(host.querySelector('[data-answer="streaming"]')?.textContent).toContain("The next answer is growing");
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    await act(async () => toggle()!.click());
    expect(previous()?.textContent).toContain("Completed previous reply");
    await act(async () => toggle()!.click());
    expect(previous()?.querySelector("[data-reply-translation]")?.textContent).toBe("Translated previous reply");
    expect(translated).toHaveBeenCalledTimes(1);
  });
});

describe("composer background wait slot (#21108)", () => {
  const drawChat = async (assistant: boolean) => {
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" assistant={assistant} />);
      await vi.dynamicImportSettled();
    });
    await flush();
    await act(async () => {
      await vi.dynamicImportSettled();
    });
  };

  const bgTask = {
    id: "bg-1",
    kind: "shell" as const,
    command: "npm run dev",
    started_at: new Date(Date.now() - 60_000).toISOString(),
    output_file: "/tmp/bg-1.log",
  };

  it("shows ambient wait bar + queue placeholder in Assistant chat once reply is written, and merges cleanly on queue", async () => {
    const { getPanel, closePanel } = await import("../../lib/panel");
    closePanel();

    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Conversation",
      cwd: "/code",
      status: "working",
      state: "working",
      capabilities: { send: true, interrupt: true },
      queued: [],
      background: [bgTask],
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Start dev server" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Server is running in background." },
    ];
    transcript.streaming = "";

    await drawChat(true);

    // Assistant chat suppresses the generic RunningStatusBar when only held background work remains,
    // surfacing the 1-line ambient wait bar and honest composer placeholder instead.
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeTruthy();
    expect(host.querySelector("[data-queue-header]")).toBeNull();
    expect(host.querySelector('[data-work-bar]')).toBeNull();
    const ta = host.querySelector<HTMLTextAreaElement>("textarea");
    expect(ta?.placeholder).toContain("后台");

    // Adding a queued message merges into the single [data-queue-header] row with cause pill.
    captured.session = { ...captured.session, queued: ["Check logs next"] } as Session;
    await drawChat(true);
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    expect(host.querySelector("[data-queue-header]")?.querySelector("[data-queue-wait-toggle]")).toBeTruthy();

    // Expanding inspector lets View output open the background detail panel.
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")!.click();
    });
    const inspector = host.querySelector("[data-queue-wait-inspector]");
    expect(inspector).toBeTruthy();
    await act(async () => {
      inspector!.querySelector<HTMLButtonElement>('[data-wait-output="bg-1"]')!.click();
    });
    expect(getPanel()).toEqual({ kind: "background", mid: "hub", sid: "c1", task: "bg-1" });

    // First Escape closes the inspector without firing /interrupt; second Escape interrupts the foreground turn.
    const interrupts = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (url: string | URL | Request) => {
      if (String(url).includes("/interrupt")) interrupts();
      return new Response(JSON.stringify({}), { status: 200, headers: { "Content-Type": "application/json" } });
    }));
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    expect(host.querySelector<HTMLButtonElement>("[data-queue-wait-toggle]")?.getAttribute("aria-expanded")).toBe("false");
    expect(interrupts).not.toHaveBeenCalled();
    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(interrupts).toHaveBeenCalledTimes(1);

    closePanel();
  });

  it("suppresses the wait bar while foreground streaming or a running tool is active", async () => {
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Conversation",
      cwd: "/code",
      status: "working",
      state: "working",
      capabilities: { send: true, interrupt: true },
      queued: [],
      background: [bgTask],
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Run checks" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Started checks." },
    ];
    transcript.streaming = "Still streaming more output...";

    await drawChat(true);
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    expect(host.querySelector("[data-queue-panel]")).toBeNull();
  });

  it("keeps Agent chat without ambient wait before queueing, then shows cause pill inside header once queued", async () => {
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Conversation",
      cwd: "/code",
      status: "working",
      state: "working",
      capabilities: { send: true, interrupt: true },
      queued: [],
      background: [bgTask],
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Run dev server" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Started dev server." },
    ];
    transcript.streaming = "";

    await drawChat(false);
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    expect(host.querySelector("[data-queue-panel]")).toBeNull();

    captured.session = { ...captured.session, queued: ["Run lint"] } as Session;
    await drawChat(false);
    expect(host.querySelector("[data-queue-ambient-wait]")).toBeNull();
    expect(host.querySelector("[data-queue-header]")?.querySelector("[data-queue-wait-toggle]")).toBeTruthy();

    // When background_working flips true while messages are already queued, keep cause pill visible without Stop waiting.
    captured.session = { ...captured.session, background_working: true } as Session;
    await drawChat(false);
    const pill = host.querySelector<HTMLButtonElement>("[data-queue-header] [data-queue-wait-toggle]");
    expect(pill).toBeTruthy();
    await act(async () => {
      pill!.click();
    });
    expect(host.querySelector("[data-queue-wait-inspector]")).toBeTruthy();
    expect(host.querySelector("[data-queue-wait-stop]")).toBeNull();
  });

  it("does not show background queue placeholder on non-queuing runtime Agent sessions", async () => {
    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Runtime Agent",
      cwd: "/code",
      source_kind: "runtime",
      status: "working",
      state: "working",
      capabilities: { send: true, interrupt: true },
      queued: [],
      background: [bgTask],
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Start dev server" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Started." },
    ];
    transcript.streaming = "";

    await drawChat(false);
    const ta = host.querySelector<HTMLTextAreaElement>("textarea");
    expect(ta?.placeholder).not.toContain("后台");
    expect(ta?.placeholder).toBe(t("chat-chatview.queue_placeholder"));
  });
});

describe("Assistant opt-in token speed in ChatView (#26174)", () => {
  afterEach(async () => {
    const { setAssistantTokenSpeedShown } = await import("../../lib/assistant-token-speed");
    const { clearRateHistories } = await import("../../lib/token-rate");
    const { clearLive } = await import("../../lib/live");
    setAssistantTokenSpeedShown(false);
    clearRateHistories();
    clearLive("hub", "c1");
  });

  it("hides TPS by default in Assistant chats and shows live & settled latest-turn tok/s + RunningSpeedCard when enabled", async () => {
    const { setAssistantTokenSpeedShown } = await import("../../lib/assistant-token-speed");
    const { receiveLive } = await import("../../lib/live");
    await import("./RunningSpeedCard");

    captured.session = {
      machine_id: "hub",
      session_id: "c1",
      title: "Assistant Chat",
      cwd: "/code",
      assistant: true,
      status: "idle",
      state: "idle",
      capabilities: { send: true, interrupt: true },
    } as Session;
    transcript.items = [
      { id: "u1#0", seq: 1, role: "user", kind: "text", text: "Explain throughput", ts: "2026-11-13T01:00:00Z" },
      { id: "a1#0", seq: 2, role: "assistant", kind: "text", text: "Throughput is tokens per second.", ts: "2026-11-13T01:00:05Z", usage: [{ in: 120, out: 210 }] },
    ];

    // Default OFF: zero TPS bar in Assistant chat.
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant />));
    await flush();
    expect(dockBar()).toBeNull();
    expect(host.querySelector("[data-running-rate]")).toBeNull();

    // Opt-in ON while idle: shows settled latest-turn 42 tok/s (210 tok / 5s) without a left verb, and opens RunningSpeedCard on click.
    await act(async () => setAssistantTokenSpeedShown(true));
    await flush();
    expect(dockBar()?.getAttribute("data-running-status")).toBe("settled");
    expect(host.querySelector("[data-running-verb]")).toBeNull();
    expect(host.querySelector("[data-running-rate]")?.textContent).toBe("42 tok/s");

    const trigger = host.querySelector<HTMLButtonElement>("[data-running-speed]")!;
    expect(trigger).not.toBeNull();
    await act(async () => trigger.click());
    expect(document.querySelector('[data-speed-card="pinned"]')).not.toBeNull();
    expect(document.querySelector("[data-speed-latest]")?.textContent).toBe("42");
    await act(async () => document.querySelector<HTMLButtonElement>("[data-speed-close]")!.click());

    // Live working turn with streaming SessionLive tokens: keeps single in-stream WorkGroup and surfaces live tok/s in the dock pill.
    const baseMs = Date.now() - 6_000;
    captured.session = { ...captured.session, status: "working", state: "working", state_since: new Date(baseMs).toISOString() };
    transcript.items = [
      ...transcript.items,
      { id: "u2#0", seq: 3, role: "user", kind: "text", text: "Keep going", ts: new Date(baseMs).toISOString() },
    ];
    act(() => {
      receiveLive({ machine_id: "hub", session_id: "c1", live: { verb: "Generating", elapsed_s: 1, tokens_down: 50, at: new Date(baseMs + 1_000).toISOString() } });
      root.render(<ChatView mid="hub" sid="c1" assistant />);
    });
    await flush();
    expect(liveWorkLine()).not.toBeNull();
    expect(host.querySelector("[data-running-verb]")).toBeNull();

    act(() => receiveLive({ machine_id: "hub", session_id: "c1", live: { verb: "Generating", elapsed_s: 2, tokens_down: 120, at: new Date(baseMs + 2_200).toISOString() } }));
    await flush();
    act(() => receiveLive({ machine_id: "hub", session_id: "c1", live: { verb: "Generating", elapsed_s: 4, tokens_down: 220, at: new Date(baseMs + 3_700).toISOString() } }));
    await flush();
    act(() => receiveLive({ machine_id: "hub", session_id: "c1", live: { verb: "Generating", elapsed_s: 5, tokens_down: 320, at: new Date(baseMs + 5_400).toISOString() } }));
    await flush();
    expect(host.querySelector("[data-running-rate]")?.textContent).toContain("tok/s");

    // Toggling OFF immediately hides the TPS bar again.
    await act(async () => setAssistantTokenSpeedShown(false));
    await flush();
    expect(dockBar()).toBeNull();
  });
});
