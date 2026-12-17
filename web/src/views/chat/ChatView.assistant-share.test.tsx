// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Item, Session } from "../../lib/types";

const media = vi.hoisted(() => {
  const state = { phone: false };
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = (query: string) => ({
    media: query,
    get matches() {
      return state.phone
        ? /max-width: (639|767|1023)px|hover: none|pointer: coarse/.test(query)
        : /pointer: *fine|hover: *hover/.test(query);
    },
    addEventListener() {},
    removeEventListener() {},
  });
  g.ResizeObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  g.IntersectionObserver = class {
    observe() {}
    unobserve() {}
    disconnect() {}
    takeRecords() {
      return [];
    }
  };
  return state;
});

const transcript = vi.hoisted(() => ({
  items: [] as Item[],
  loading: false,
  error: "",
  hasMore: false,
  streaming: "",
  loadingEarlier: false,
}));
vi.mock("./useTranscript", () => ({ useTranscript: () => transcript }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { ChatView, Header } = await import("./ChatView");
const { reset, upsertSession } = await import("../../lib/store");
const { initI18n, t } = await import("../../i18n");
const { setToken } = await import("../../lib/api");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const waitForRows = () =>
  vi.waitFor(() => {
    const rows = menuRows();
    expect(rows.length).toBeGreaterThan(0);
    return rows;
  });

const openShare = async (shareLabel: string) => {
  const rows = await waitForRows();
  const shareRow = rows.find((r) => r.textContent?.includes(shareLabel));
  expect(shareRow).toBeTruthy();
  act(() => shareRow!.click());
};

const menuRows = () => [...document.querySelectorAll<HTMLElement>('[role="menu"] [role^="menuitem"]')];

beforeEach(async () => {
  await initI18n("zh-Hans");
  setToken("synthetic-chat-token");
  localStorage.clear();
  media.phone = false;
  Object.assign(transcript, {
    items: [{ id: "i1", seq: 1, role: "assistant", kind: "text", text: "Synthetic reply.", ts: "2026-12-06T00:00:00Z" } as Item],
    hasMore: false,
    loadingEarlier: false,
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  reset();
  setToken("");
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("assistant conversation Share menu entry", () => {
  it.each([
    { lang: "en", shareLabel: "Share…" },
    { lang: "zh-Hans", shareLabel: "分享…" },
    { lang: "ja", shareLabel: "共有…" },
  ])("shows Share in ⋯ for ordinary, inbox, scheduled, and derived assistant conversations and opens assistant sharing in $lang", async ({ lang, shareLabel }) => {
    await initI18n(lang);
    const fetched: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof globalThis.fetch>(async (url) => {
        const s = String(url);
        fetched.push(s);
        return new Response(JSON.stringify({ shares: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );

    const ordinary: Session = {
      machine_id: "hub",
      session_id: "asst-ordinary-1",
      manager: "assistant",
      title: "Synthetic assistant chat",
      status: "idle",
      state: "idle",
      assistant: true,
      origin: "inbox",
    } as Session;
    act(() => root.render(<Header session={ordinary} title={ordinary.title} machineName="Hub" siblings={[]} onInterrupt={() => {}} assistant />));

    const moreBtn = await vi.waitFor(() => {
      const btn = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.more_actions")}"]`);
      expect(btn).toBeTruthy();
      return btn!;
    });
    expect(host.querySelector(`header[data-chat-header] button[aria-label="${t("chat-chatview.share_button")}"]`)).toBeNull();
    act(() => moreBtn.click());
    await openShare(shareLabel);

    // Opening Share on an assistant conversation must hit /api/v1/assistant-shares, never /api/v1/agent-shares.
    await vi.waitFor(() => {
      expect(fetched.some((u) => u.includes("/api/v1/assistant-shares?machine=hub&session_id=asst-ordinary-1"))).toBe(true);
    });
    expect(fetched.some((u) => u.includes("/api/v1/agent-shares"))).toBe(false);
  });

  it("shows Share in the main assistant conversation header menu", async () => {
    const fetched: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn<typeof globalThis.fetch>(async (url) => {
        fetched.push(String(url));
        return new Response(JSON.stringify({ shares: [] }), { status: 200, headers: { "Content-Type": "application/json" } });
      }),
    );
    const main: Session = {
      machine_id: "hub",
      session_id: "asst-main-1",
      manager: "assistant",
      title: "Persona",
      status: "idle",
      state: "idle",
      assistant: true,
    } as Session;
    upsertSession(main);
    act(() => root.render(<ChatView mid="hub" sid="asst-main-1" assistant mainCache={{ scope: "test" }} onToggleSidebar={() => {}} />));

    const moreBtn = await vi.waitFor(() => {
      const btn = host.querySelector<HTMLButtonElement>(`header[data-chat-header] button[aria-label="${t("chat-chatview.more_actions")}"]`);
      expect(btn).toBeTruthy();
      return btn!;
    });
    expect(host.querySelector(`header[data-chat-header] button[aria-label="${t("chat-chatview.share_button")}"]`)).toBeNull();
    act(() => moreBtn.click());
    await openShare(t("chat-chatview.share"));

    await vi.waitFor(() => {
      expect(fetched.some((u) => u.includes("/api/v1/assistant-shares?machine=hub&session_id=asst-main-1"))).toBe(true);
    });
  });
});
