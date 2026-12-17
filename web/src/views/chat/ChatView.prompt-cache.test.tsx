// @vitest-environment jsdom
// The expired prompt cache line (#18249): over an idle Agent's composer once its cache has expired, in place of the
// context restart notice; never while it works, never in the assistant's conversations.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setRoute } from "../../lib/feed";
import type { Session } from "../../lib/types";
import { ChatView } from "./ChatView";

const mocks = vi.hoisted(() => ({
  session: {
    machine_id: "hub",
    session_id: "c1",
    title: "Agent",
    cwd: "/code",
    status: "idle",
    agent: "claude",
    context_tokens: 300_000,
    context_window: 1_000_000,
  } as Session,
  features: [] as string[],
  blocked: undefined as { label: string; onClick?: () => void } | undefined,
  api: vi.fn(),
  apiOp: vi.fn(),
  toast: vi.fn(),
}));

vi.mock("./Composer", async (importOriginal) => ({
  ...await importOriginal<typeof import("./Composer")>(),
  Composer: () => <div data-testid="composer" />,
}));
vi.mock("./useTranscript", () => ({
  useTranscript: () => ({ items: [], loading: false, error: "", hasMore: false, streaming: "" }),
}));
vi.mock("../../lib/store", async (importOriginal) => {
  const real = await importOriginal<typeof import("../../lib/store")>();
  return {
    ...real,
    getSession: () => mocks.session,
    useStore: <T,>(select: (s: ReturnType<typeof real.getState>) => T) => select({ ...real.getState(), features: mocks.features, sessions: { hub: [mocks.session] } }),
  };
});
vi.mock("../../lib/api", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/api")>(),
  api: (...args: unknown[]) => mocks.api(...args),
}));
vi.mock("../../lib/panel", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/panel")>(),
  usePanel: () => null,
}));
vi.mock("../../lib/router", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/router")>(),
  useRoute: () => ({ name: "session", mid: "hub", id: "c1" }),
}));
vi.mock("../../lib/ops", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../lib/ops")>(),
  apiOp: (...args: unknown[]) => mocks.apiOp(...args),
}));
vi.mock("../../ui/atoms", async (importOriginal) => ({
  ...await importOriginal<typeof import("../../ui/atoms")>(),
  toast: (...args: unknown[]) => mocks.toast(...args),
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));
vi.mock("../assistant/AssistantChat", () => ({
  AssistantFace: () => null,
  CompactionStrip: () => null,
  useAssistantMenu: () => ({ items: [], dialogs: null }),
}));
vi.mock("../assistant/Tasks", () => ({
  DayLine: () => null,
  FeedLineView: () => null,
  QuickResultCard: () => null,
  RouteChip: () => null,
  AssistantActionBar: () => null,
}));
vi.mock("../assistant/Readiness", () => ({
  ChatOnlyNote: () => null,
  FailureCard: () => null,
  ReadinessCard: () => null,
  useReadinessGate: () => ({ blocked: mocks.blocked, dialog: null, help: () => {}, confirm: () => {} }),
}));

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  (globalThis as Record<string, unknown>).IS_REACT_ACT_ENVIRONMENT = true;
  (globalThis as Record<string, unknown>).matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  if (typeof globalThis.ResizeObserver === "undefined") {
    globalThis.ResizeObserver = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    } as unknown as typeof ResizeObserver;
  }
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  mocks.blocked = undefined;
  mocks.features = [];
  mocks.session = {
    machine_id: "hub",
    session_id: "c1",
    title: "Agent",
    cwd: "/code",
    status: "idle",
    agent: "claude",
    context_tokens: 300_000,
    context_window: 1_000_000,
  };
  mocks.api.mockReset().mockResolvedValue({});
  mocks.apiOp.mockReset().mockResolvedValue({ delivered: true });
  mocks.toast.mockReset();
  setRoute("c1", null);
});

afterEach(async () => {
  await act(async () => {
    root.unmount();
  });
  host.remove();
  setRoute("c1", null);
});

async function waitForSelector<T extends Element>(selector: string, container: ParentNode = document): Promise<T> {
  for (let i = 0; i < 40; i++) {
    const el = container.querySelector<T>(selector);
    if (el) return el;
    await act(async () => {
      await new Promise((r) => setTimeout(r, 10));
    });
  }
  throw new Error(`Selector not found: ${selector}`);
}

const expired = () => ({ expires_at: new Date(Date.now() - 60_000).toISOString(), ttl: "one_hour" as const, rewrite_tokens: 300_000 });

async function settle() {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await new Promise((r) => setTimeout(r, 10));
    });
  }
}

describe("ChatView expired prompt cache line", () => {
  it("shows over an idle Agent's composer in place of the context restart notice", async () => {
    mocks.session = { ...mocks.session, prompt_cache: expired(), context_restart_recommended: true };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    await waitForSelector("[data-prompt-cache-notice]", host);
    expect(host.querySelector("[data-context-restart-notice]")).toBeNull();
  });

  it("turns up when the cache expires while the chat is open", async () => {
    // A busy renderer may need longer than the cache lifetime just to mount.
    vi.useFakeTimers({ toFake: ["Date", "setTimeout", "clearTimeout"] });
    try {
      mocks.session = { ...mocks.session, prompt_cache: { ...expired(), expires_at: new Date(Date.now() + 120).toISOString() } };
      await act(async () => {
        root.render(<ChatView mid="hub" sid="c1" />);
      });
      expect(host.querySelector("[data-prompt-cache-notice]")).toBeNull();
      await act(async () => { await vi.advanceTimersByTimeAsync(131); });
    } finally {
      vi.useRealTimers();
    }
    await waitForSelector("[data-prompt-cache-notice]", host);
  });

  it("stays away while the Agent works and when the row has no prompt cache", async () => {
    mocks.session = { ...mocks.session, status: "working", state: "working", prompt_cache: expired() };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    await settle();
    expect(host.querySelector('[data-testid="composer"]')).not.toBeNull();
    expect(host.querySelector("[data-prompt-cache-notice]")).toBeNull();
    mocks.session = { ...mocks.session, status: "idle", state: "idle", prompt_cache: undefined, context_restart_recommended: true };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" />);
    });
    await waitForSelector("[data-context-restart-notice]", host);
    expect(host.querySelector("[data-prompt-cache-notice]")).toBeNull();
  });

  it("is not drawn in the assistant's conversations", async () => {
    mocks.session = { ...mocks.session, assistant: true, prompt_cache: expired() };
    await act(async () => {
      root.render(<ChatView mid="hub" sid="c1" assistant />);
    });
    await settle();
    expect(host.querySelector('[data-testid="composer"]')).not.toBeNull();
    expect(host.querySelector("[data-prompt-cache-notice]")).toBeNull();
  });
});
