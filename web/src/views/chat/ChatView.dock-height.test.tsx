// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Interaction, Item, Session } from "../../lib/types";
import type { Todo, TodoDecisionLaterReceipt } from "../../lib/todos";
import { COMMAND_DOCK_MAX, DESKTOP_CARD_DOCK_MAX, DOCK_MAX } from "./dock";

const media = vi.hoisted(() => {
  const state = { narrow: false, listeners: new Set<() => void>() };
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    media: query,
    get matches() { return query === "(max-width: 1023px)" && state.narrow; },
    addEventListener(_: string, l: () => void) { state.listeners.add(l); },
    removeEventListener(_: string, l: () => void) { state.listeners.delete(l); },
  });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
  return state;
});

const transcript = vi.hoisted(() => ({ items: [] as Item[], loading: false, error: "", hasMore: false, streaming: "" }));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../../lib/panel", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/panel")>(), usePanel: () => null }));
vi.mock("../../lib/router", async (importOriginal) => ({ ...await importOriginal<typeof import("../../lib/router")>(), useRoute: () => ({ name: "session", mid: "hub", sid: "s1" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView } = await import("./ChatView");
const { getState, reset, upsertSession } = await import("../../lib/store");
const { loadPages } = await import("../../lib/lazy-page");
const { t } = await import("../../i18n");
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
const originalScrollIntoView = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "scrollIntoView");

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
const dockMax = () => host.querySelector<HTMLElement>("[data-chat-dock]")?.style.getPropertyValue("--dock-max");
const setNarrow = (narrow: boolean) => act(() => {
  media.narrow = narrow;
  media.listeners.forEach((l) => l());
});

const agentQuestion: Interaction = {
  id: "ix_agent_q",
  machine_id: "hub",
  session_id: "s1",
  kind: "question",
  tool_name: "AskUserQuestion",
  questions: [{ question: "Which option should we pick?", header: "Choice", options: [{ label: "Option A" }, { label: "Option B" }] }],
  created_at: "2026-12-08T00:00:00Z",
};

const assistantQuestion: Interaction = {
  ...agentQuestion,
  id: "ix_assistant_q",
  session_id: "c1",
  tool_name: "ask_user",
};

const commandInput: Interaction = {
  id: "ix_cmd_input",
  machine_id: "hub",
  session_id: "s1",
  kind: "permission",
  tool_name: "command_input",
  tool_input: { prompt: "Proceed? [y/N]" },
  created_at: "2026-12-08T00:00:00Z",
};

beforeEach(() => {
  localStorage.clear();
  media.narrow = false;
  transcript.items = [];
  Object.defineProperty(HTMLElement.prototype, "scrollIntoView", { configurable: true, writable: true, value: vi.fn() });
  vi.stubGlobal("requestAnimationFrame", (callback: FrameRequestCallback) => window.setTimeout(() => callback(0), 0));
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  upsertSession({ machine_id: "hub", session_id: "s1", title: "Agent", status: "working", state: "needs_you", agent: "claude" } as Session);
  upsertSession({ machine_id: "hub", session_id: "c1", title: "Persona", status: "working", state: "needs_you", assistant: true, agent: "claude" } as Session);
  Object.assign(getState(), { interactions: [], answered: {}, todos: [] });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  if (originalScrollIntoView) Object.defineProperty(HTMLElement.prototype, "scrollIntoView", originalScrollIntoView);
  else Reflect.deleteProperty(HTMLElement.prototype, "scrollIntoView");
  reset();
  vi.unstubAllGlobals();
});

describe("owner decisions in Assistant conversations", () => {
  const at = "2026-12-08T00:00:00Z";
  const task: Todo = {
    id: "launch", title: "Launch date", origin: "main", created_at: at, updated_at: at,
    supervision: { supervisor: "c1", state: "needs_user" },
    ask: { outcome: "decide", asked_at: at, verdict: "Needs your decision", question: "When should we launch?",
      options: [{ label: "Friday", leads_to: "" }, { label: "Monday", leads_to: "" }] },
    view: { phase: "needs_you", section: "needs_you", reason: "owner_decides", rank: 0 },
  };
  const cards = () => host.querySelectorAll("[data-decision-row]");
  const click = async (selector: string) => {
    await act(async () => host.querySelector<HTMLButtonElement>(selector)!.click());
    await act(() => vi.dynamicImportSettled());
    await flush();
  };
  const show = async (todos: Todo[], main = "main", embedded = false) => {
    Object.assign(getState(), { todos, assistant: { machine_id: "hub", main, conversations: [] } });
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant embedded={embedded} onToggleSidebar={() => {}} />));
    await act(() => vi.dynamicImportSettled());
    await flush();
  };
  it("docks one decision, hands it to the tray and collapses to the capsule for this round", async () => {
    await show([task]);
    expect(cards()).toHaveLength(1);
    expect(dockMax()).toBe(DESKTOP_CARD_DOCK_MAX);
    await click('[data-tray-entry="needs"]');
    expect(cards()).toHaveLength(0);
    await click('button[data-needs-row="task:launch"]');
    expect(cards()).toHaveLength(1);
    expect(cards()[0].closest("[data-assistant-tray]")).not.toBeNull();
    await click('[data-tray-entry="needs"]');
    await click(`button[aria-label="${t("chat-interactions.decision_collapse")}"]`);
    expect(cards()).toHaveLength(0);
    expect(dockMax()).toBe(DOCK_MAX);
    expect(host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')?.textContent).toBe("1");
    await show([{ ...task, ask: { ...task.ask!, asked_at: "2026-12-09T00:00:00Z" } }]);
    expect(cards()).toHaveLength(1);
  });
  it("folds on a narrow screen and opens the oldest eligible decision", async () => {
    media.narrow = true;
    await show([{ ...task, id: "other", ask: { ...task.ask!, asked_at: "2026-12-09T00:00:00Z" } }, task]);
    expect(cards()).toHaveLength(0);
    await click("[data-chat-cards-fold]");
    expect(cards()).toHaveLength(1);
    expect(cards()[0].getAttribute("data-needs-row")).toBe("task:launch");
    expect(dockMax()).toBe(DOCK_MAX);
  });
  it("leaves a watched decision in Main's folded Needs you tray", async () => {
    await show([task], "c1");
    expect(cards()).toHaveLength(0);
    expect(host.querySelector('[data-tray-entry="needs"] [data-tray-entry-count]')?.textContent).toBe("1");
    expect(host.querySelector("[data-chat-cards-fold]")).toBeNull();
  });
  it("skips unrelated, finished, deferred, dismissed and structured questions", async () => {
    await show([
      { ...task, id: "unrelated", supervision: { supervisor: "other", state: "needs_user" } },
      { ...task, id: "done", done_at: at },
      { ...task, id: "later", decision_later: { round_at: at, later_until: "2026-12-09T00:00:00Z", receipt: "later" as TodoDecisionLaterReceipt } },
      { ...task, id: "dismissed", decision_review: { review_at: at, dismissal_id: "dismissed" } },
      { ...task, id: "question", ask: { ...task.ask!, questions: agentQuestion.questions } },
    ]);
    expect(cards()).toHaveLength(0);
    expect(dockMax()).toBe(DOCK_MAX);
    await show([task], "main", true);
    expect(cards()).toHaveLength(0);
  });
  it("lets a live task interaction take the slot", async () => {
    Object.assign(getState(), { interactions: [agentQuestion] });
    await show([{ ...task, agents: [{ machine_id: "hub", session_id: "s1", linked_at: at }] }]);
    expect(host.querySelector("[data-decision-pager]")).not.toBeNull();
    expect(cards()).toHaveLength(0);
  });
});

describe("ChatView dock height cap", () => {
  it("uses DESKTOP_CARD_DOCK_MAX on desktop when an agent waiting card is open, and DOCK_MAX without cards or on narrow screens", async () => {
    act(() => root.render(<ChatView mid="hub" sid="s1" inPage onToggleSidebar={() => {}} />));
    await flush();
    expect(dockMax()).toBe(DOCK_MAX);

    Object.assign(getState(), { interactions: [agentQuestion] });
    act(() => root.render(<ChatView mid="hub" sid="s1" inPage onToggleSidebar={() => {}} />));
    await flush();
    expect(dockMax()).toBe(DESKTOP_CARD_DOCK_MAX);

    setNarrow(true);
    await flush();
    expect(dockMax()).toBe(DOCK_MAX);

    setNarrow(false);
    await flush();
    expect(dockMax()).toBe(DESKTOP_CARD_DOCK_MAX);

    // An answered receipt alone is not an open waiting card.
    Object.assign(getState(), {
      interactions: [],
      answered: { [agentQuestion.id]: { ix: agentQuestion, resolution: { answers: { "Which option should we pick?": "Option A" } }, at: Date.now() } },
    });
    act(() => root.render(<ChatView mid="hub" sid="s1" inPage onToggleSidebar={() => {}} />));
    await flush();
    expect(dockMax()).toBe(DOCK_MAX);
  });

  it("uses DESKTOP_CARD_DOCK_MAX for an open TaskDecision on desktop and stays DOCK_MAX on narrow", async () => {
    const todo = {
      id: "todo_1",
      title: "Review migration",
      agents: [{ machine_id: "hub", session_id: "s1" }],
      ask: { outcome: "decide", verdict: "needs_user", headline: "Approve migration?", asked_at: "2026-12-08T00:00:00Z" },
    } as unknown as Todo;
    Object.assign(getState(), { todos: [todo] });
    act(() => root.render(<ChatView mid="hub" sid="s1" inPage onToggleSidebar={() => {}} />));
    await flush();
    expect(dockMax()).toBe(DESKTOP_CARD_DOCK_MAX);

    setNarrow(true);
    await flush();
    expect(dockMax()).toBe(DOCK_MAX);
  });

  it("relaxes to DESKTOP_CARD_DOCK_MAX in Persona Assistant chats when DecisionPager is open and returns to DOCK_MAX when collapsed or narrow", async () => {
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant onToggleSidebar={() => {}} />));
    await flush();
    expect(dockMax()).toBe(DOCK_MAX);

    Object.assign(getState(), { interactions: [assistantQuestion] });
    act(() => root.render(<ChatView mid="hub" sid="c1" assistant onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector("[data-decision-pager]")).not.toBeNull();
    expect(dockMax()).toBe(DESKTOP_CARD_DOCK_MAX);

    const collapse = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-interactions.decision_collapse")}"]`);
    expect(collapse).not.toBeNull();
    act(() => collapse!.click());
    await flush();
    expect(host.querySelector("[data-decision-pager]")).toBeNull();
    expect(dockMax()).toBe(DOCK_MAX);

    // Reopen and confirm narrow viewports stay at DOCK_MAX.
    const entry = host.querySelector<HTMLButtonElement>("[data-decision-entry]");
    expect(entry).not.toBeNull();
    act(() => entry!.click());
    await flush();
    expect(dockMax()).toBe(DESKTOP_CARD_DOCK_MAX);

    setNarrow(true);
    await flush();
    expect(dockMax()).toBe(DOCK_MAX);
  });

  it("preserves COMMAND_DOCK_MAX on compact docks when revealing a waiting command input", async () => {
    media.narrow = true;
    Object.assign(getState(), { interactions: [commandInput] });
    act(() => root.render(<ChatView mid="hub" sid="s1" inPage onToggleSidebar={() => {}} />));
    await flush();
    expect(dockMax()).toBe(DOCK_MAX);

    const answer = [...host.querySelectorAll<HTMLButtonElement>("button")]
      .find((b) => b.textContent?.trim() === t("chat-command-waiting.answer"));
    expect(answer).toBeDefined();
    act(() => answer!.click());
    await flush();
    expect(dockMax()).toBe(COMMAND_DOCK_MAX);
  });
});
