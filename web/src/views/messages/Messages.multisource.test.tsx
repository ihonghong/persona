// @vitest-environment jsdom
// Multi-source /api/v1/messaging aggregation, capability gating, pagination boundaries,
// per-source toggles/filters, and zero-Lark operation on the Messages page.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentSession } from "../../lib/agents";
import type { MessagingConversation, MessagingMessage, MessagingSource } from "../../lib/extension-wire";
import type { Session } from "../../lib/types";

vi.mock("../../lib/store", async (original) => ({
  ...(await original<typeof import("../../lib/store")>()),
  useLarkOn: () => false,
}));
vi.mock("../../views/chat/ChatView", () => ({
  ChatView: ({ mid, sid }: { mid: string; sid: string }) => <div data-testid="embedded-coding-chat">{mid}/{sid}</div>,
}));
await import("./Messages");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const at = (h: number) => Date.UTC(2026, 10, 22, h);

const workSource: MessagingSource = {
  extension: "work-ext",
  id: "work_chat",
  name: "Work Chat",
  icon: "chat",
  capabilities: ["send", "read", "pinned"],
};
const dmSource: MessagingSource = {
  extension: "dm-ext",
  id: "community_dm",
  name: "Community DM",
  icon: "chat",
  capabilities: ["read_only"],
};

const conv = (id: string, name: string, h: number, more: Partial<MessagingConversation> = {}): MessagingConversation => ({
  id,
  name,
  kind: "direct",
  unread: 0,
  preview: `latest in ${name}`,
  updated_at: new Date(at(h)).toISOString(),
  ...more,
});

const agent = (key: string, h: number): AgentSession => ({
  id: `assistant:${key}`,
  source: "assistant",
  sessionKey: key,
  provider: "muse",
  title: `Assistant ${key}`,
  canSend: true,
  unreadCount: 0,
  rankTimeMs: at(h),
  previewText: "Summary ready",
});

const coding = (mid: string, sid: string, h: number): Session => ({
  machine_id: mid,
  session_id: sid,
  title: `Coding ${sid}`,
  cwd: `/work/${sid}`,
  status: "idle",
  state: "idle",
  agent: "claude",
  model: "claude-opus-5-5",
  host: "orca",
  updated_at: new Date(at(h)).toISOString(),
});

let host: HTMLDivElement;
let root: Root;
let calls: { method: string; url: string; body?: string }[] = [];
let sources: MessagingSource[] = [];
let workRows: MessagingConversation[] = [];
let workPinned: MessagingConversation[] = [];
let workCursor: string | undefined;
let dmRows: MessagingConversation[] = [];
let dmMessages: MessagingMessage[] = [];
let workMessages: MessagingMessage[] = [];
let agentSessions: AgentSession[] = [];
let groupSetting: { enabled: boolean; writable: boolean } | undefined;

const load = async () => {
  vi.resetModules();
  const prefs = await import("../../lib/messages-prefs");
  prefs.setMessagesHome(true);
  const ms = await import("../../lib/messaging-sources");
  ms.resetSourceConversationsForTest();
  const store = await import("../../lib/store");
  Object.assign(store.getState(), { features: ["messaging"], loaded: true, readOnlySession: false, sessions: {}, sessionSummaries: [], machines: [], pins: { spaces: [], sessions: [] } });
  return {
    ...(await import("./Messages")),
    prefs,
    ms,
    store,
    i18n: await import("../../i18n"),
  };
};

const flush = async (n = 35) => {
  for (let i = 0; i < n; i++) await act(async () => { await Promise.resolve(); });
};

const rowKeys = () => [...host.querySelectorAll<HTMLElement>("section[aria-label] > div > div > div.mt-3 > a[data-chat]")].map((a) => a.dataset.chat);
const shelfKeys = () => [...host.querySelectorAll<HTMLElement>("section > div.flex.gap-1 > a[data-chat]")].map((a) => a.dataset.chat);

beforeEach(() => {
  calls = [];
  localStorage.clear();
  sources = [workSource, dmSource];
  workRows = [conv("w10", "Design Sync", 10, { unread: 2 }), conv("w4", "Release", 4)];
  workPinned = [conv("wp1", "Pinned Room", 1)];
  workCursor = undefined;
  dmRows = [conv("d8", "Alex DM", 8, { unread: 1 }), conv("d2", "Sam DM", 2)];
  workMessages = [
    { id: "wm1", position: "10", sender: { name: "Taylor" }, mine: false, parts: [{ kind: "text", text: "Ready to ship?" }], text: "Ready to ship?" },
  ];
  dmMessages = [
    { id: "dm1", position: "5", sender: { name: "Alex" }, mine: false, parts: [{ kind: "text", text: "Read-only update" }], text: "Read-only update" },
  ];
  agentSessions = [agent("a6", 6)];
  groupSetting = undefined;

  vi.stubGlobal("IntersectionObserver", class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } });
  vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal("CSS", { escape: (v: string) => v });
  Element.prototype.scrollTo = vi.fn();
  Element.prototype.scrollIntoView = vi.fn();

  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const method = (init?.method ?? "GET").toUpperCase();
    calls.push({ method, url, body: init?.body ? String(init.body) : undefined });
    let body: unknown = {};
    if (url.endsWith("/api/v1/messaging") || url.includes("/api/v1/messaging?")) {
      body = { sources };
    } else if (url.includes("/api/v1/messaging/work_chat/conversations/w10/messages")) {
      if (method === "POST") {
        const sent = JSON.parse(String(init?.body ?? "{}"));
        workMessages = [...workMessages, { id: "wm2", position: "11", sender: { name: "Me" }, mine: true, parts: [{ kind: "text", text: sent.text }], text: sent.text }];
        body = { message_id: "wm2" };
      } else {
        body = { messages: workMessages, has_older: false };
      }
    } else if (url.includes("/api/v1/messaging/work_chat/conversations/w10/read")) {
      body = {};
    } else if (url.includes("/api/v1/messaging/work_chat/conversations")) {
      body = { conversations: workRows, next_cursor: workCursor };
    } else if (url.includes("/api/v1/messaging/work_chat/pinned")) {
      body = { conversations: workPinned };
    } else if (url.includes("/api/v1/messaging/work_chat/status")) {
      body = { configured: true, connected: true, signed_in: true };
    } else if (url.includes("/api/v1/messaging/community_dm/conversations/d8/messages")) {
      if (url.includes("before=5")) {
        body = {
          messages: [
            { id: "dm0", position: "4", sender: { name: "Alex" }, mine: false, parts: [{ kind: "text", text: "Earlier read-only note" }], text: "Earlier read-only note" },
          ],
          has_older: false,
        };
      } else {
        body = { messages: dmMessages, has_older: true, older_cursor: "5" };
      }
    } else if (url.includes("/api/v1/messaging/community_dm/conversations")) {
      body = { conversations: dmRows };
    } else if (url.includes("/api/v1/messaging/community_dm/status")) {
      body = { configured: true, connected: true, signed_in: true };
    } else if (url.endsWith("/api/v1/settings/collab")) {
      body = groupSetting ?? {};
    } else if (url.endsWith("/api/v1/collab/groups") && method === "POST") {
      body = { group: { id: "grp_1" } };
    } else if (url.includes("/api/v1/agents/prefs")) {
      body = { pins: [] };
    } else if (url.includes("/api/v1/agents/sessions")) {
      body = { sessions: agentSessions };
    }
    return { ok: true, status: 200, text: async () => JSON.stringify(body), headers: new Headers() };
  }));

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.clear();
  vi.unstubAllGlobals();
});

describe("multi-source Messages without Lark", () => {
  it("interleaves multiple messaging sources, AI assistants, and coding Agents with source chips and badges", async () => {
    const m = await load();
    m.prefs.setMessagesCodingMix(true);
    Object.assign(m.store.getState(), {
      sessions: { m1: [coding("m1", "s9", 9)] },
      machines: [{ id: "m1", name: "Workstation", online: true }],
    });

    await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
    await flush();

    // Works with useLarkOn() === false!
    expect(shelfKeys()).toEqual(["source:work_chat/wp1"]);
    expect(rowKeys()).toEqual([
      "source:work_chat/w10",
      "coding:m1/s9",
      "source:community_dm/d8",
      "agent:assistant:a6",
      "source:work_chat/w4",
      "source:community_dm/d2",
    ]);

    // Source badges appear on generic rows; filter chips list each source dynamically.
    expect(host.querySelector('[data-chat="source:community_dm/d8"]')!.textContent).toContain("Community DM");
    expect(host.querySelector('[data-chat="source:work_chat/w10"]')!.textContent).toContain("Work Chat");

    const chip = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === label)!;
    await act(async () => chip("Community DM").click());
    expect(rowKeys()).toEqual(["source:community_dm/d8", "source:community_dm/d2"]);
    expect(shelfKeys()).toEqual([]);

    await act(async () => chip("Work Chat").click());
    expect(rowKeys()).toEqual(["source:work_chat/w10", "source:work_chat/w4"]);
    expect(shelfKeys()).toEqual(["source:work_chat/wp1"]);

    // Minimal read-only source never receives /pinned or /accounts requests.
    expect(calls.some((c) => c.url.includes("/community_dm/pinned"))).toBe(false);
    expect(calls.some((c) => c.url.includes("/community_dm/accounts"))).toBe(false);
    expect(calls.some((c) => c.url.includes("/work_chat/pinned"))).toBe(true);
  });

  it("respects pagination boundary so older items wait when a source has more pages", async () => {
    workCursor = "page2";
    const m = await load();
    await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
    await flush();

    // w4 is at h=4, so d2 (h=2) from community_dm waits for work_chat's next page.
    expect(rowKeys()).toEqual([
      "source:work_chat/w10",
      "source:community_dm/d8",
      "agent:assistant:a6",
      "source:work_chat/w4",
    ]);
  });

  it("hides a source completely when disabled in Settings › Messages", async () => {
    const m = await load();
    m.prefs.setMessagingSourceEnabled("community_dm", false);
    await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
    await flush();

    expect(rowKeys()).toEqual(["source:work_chat/w10", "agent:assistant:a6", "source:work_chat/w4"]);
    expect(calls.some((c) => c.url.includes("/community_dm/conversations"))).toBe(false);
  });

  it("opens a read-only minimal source in-tab without composer or read POSTs, and sends on an interactive source", async () => {
    const m = await load();

    // 1. Open read-only minimal source: shows messages + read-only notice, no composer, no POST /read,
    //    and loads earlier history without sending source id as account or calling GET /me.
    await act(async () => root.render(
      <m.Messages sourceTarget={{ sourceId: "community_dm", id: "d8" }} onToggleSidebar={() => {}} />,
    ));
    await flush();
    await vi.waitFor(() => expect(host.textContent).toContain("Read-only update"));
    expect(host.querySelector('[data-testid="messaging-readonly-notice"]')).not.toBeNull();
    expect(host.querySelector("textarea")).toBeNull();
    expect(calls.some((c) => c.url.includes("/community_dm/conversations/d8/read"))).toBe(false);

    const loadEarlierBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(m.i18n.t("messages.load_earlier")))!;
    expect(loadEarlierBtn).toBeDefined();
    await act(async () => loadEarlierBtn.click());
    await flush();
    await vi.waitFor(() => expect(host.textContent).toContain("Earlier read-only note"));
    const olderCall = calls.find((c) => c.url.includes("/community_dm/conversations/d8/messages") && c.url.includes("before=5"));
    expect(olderCall).toBeDefined();
    expect(olderCall!.url).not.toContain("account=");
    expect(calls.some((c) => c.url.includes("/community_dm/me"))).toBe(false);

    // 2. Open interactive source: reports read (POST /read) and sends a message (POST /messages).
    await act(async () => root.render(
      <m.Messages sourceTarget={{ sourceId: "work_chat", id: "w10" }} onToggleSidebar={() => {}} />,
    ));
    await flush();
    await vi.waitFor(() => expect(host.textContent).toContain("Ready to ship?"));
    expect(calls.some((c) => c.method === "POST" && c.url.includes("/work_chat/conversations/w10/read"))).toBe(true);

    const textarea = host.querySelector("textarea")!;
    expect(textarea).not.toBeNull();
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, "Ship it!");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const sendBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.includes(m.i18n.t("messages.send")))!;
    await act(async () => sendBtn.click());
    await flush();

    expect(calls.some((c) => c.method === "POST" && c.url.includes("/work_chat/conversations/w10/messages") && c.body?.includes("Ship it!"))).toBe(true);
    expect(host.textContent).toContain("Ship it!");
  });

  it("links to the owner's group settings with no active sources and never opts in on their behalf", async () => {
    sources = [];
    groupSetting = { enabled: false, writable: true };
    const m = await load();
    Object.assign(m.store.getState(), { features: [] });
    await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
    await flush();
    const action = host.querySelector<HTMLButtonElement>('[data-ui-placement="core/messages.new-collaboration"] button')!;
    expect(action.getAttribute("aria-label")).toBe(m.i18n.t("messages.collab_setup"));
    await act(async () => action.click());
    expect(location.hash).toBe("#messages-collab");
    expect(calls.some((c) => c.method !== "GET")).toBe(false);
    expect(calls.some((c) => c.url.includes("/collab/groups"))).toBe(false);
  });

  it("does not treat a third-party source named collab as the built-in group manager", async () => {
    sources = [{ ...workSource, id: "collab", name: "External" }];
    const m = await load();
    await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
    await flush();
    expect(host.querySelector('[data-ui-placement="core/messages.new-collaboration"] button')).toBeNull();
    expect(calls.some((c) => c.url.includes("/collab/groups"))).toBe(false);
  });

  it.each(["read-only session", "read-only source", "unwritable setting"])(
    "hides the group shortcut for a %s",
    async (restriction) => {
      sources = [{ ...workSource, extension: "collab", id: "collab", name: "Groups" }];
      if (restriction === "read-only source") sources[0].capabilities = ["read_only"];
      if (restriction === "unwritable setting") {
        sources = [];
        groupSetting = { enabled: false, writable: false };
      }
      const m = await load();
      if (restriction === "read-only session") Object.assign(m.store.getState(), { readOnlySession: true });
      await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
      await flush();
      expect(host.querySelector('[data-ui-placement="core/messages.new-collaboration"]')).toBeNull();
      expect(calls.some((c) => c.method !== "GET")).toBe(false);
    },
  );

  it("keeps locally hidden collaboration groups off and links to source preferences", async () => {
    sources = [{ ...workSource, extension: "collab", id: "collab", name: "Groups" }];
    const m = await load();
    m.prefs.setMessagingSourceEnabled("collab", false);
    await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
    await flush();
    const action = host.querySelector<HTMLButtonElement>('[data-ui-placement="core/messages.new-collaboration"] button')!;
    expect(action.getAttribute("aria-label")).toBe(m.i18n.t("messages.collab_setup"));
    await act(async () => action.click());
    expect(location.hash).toBe("#messages-sources");
    expect(calls.some((c) => c.method !== "GET" || c.url.includes("/messaging/collab"))).toBe(false);
  });

  it.each(["coding", "read-only assistant"])("preselects only an eligible chat from the %s detail", async (detail) => {
    sources = [{ ...workSource, extension: "collab", id: "collab", name: "Groups" }];
    agentSessions = [{ ...agent("a6", 6), canSend: false }];
    const m = await load();
    Object.assign(m.store.getState(), { sessions: { m1: [coding("m1", "work", 8)] } });
    const target = detail === "coding" ? { coding: { mid: "m1", sid: "work" } } : { agent: "assistant:a6" };
    await act(async () => root.render(<m.Messages {...target} onToggleSidebar={() => {}} />));
    await flush();
    const action = host.querySelector<HTMLButtonElement>('[data-ui-placement="core/messages.new-collaboration"] button')!;
    await act(async () => action.click());
    await act(async () => { await import("./CollabGroupModal"); });
    await flush();
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog.querySelector('[data-collab-candidate="ensemble:assistant:a6"]')).toBeNull();
    const selected = [...dialog.querySelectorAll<HTMLElement>("[data-collab-selected]")];
    expect(selected.map((row) => row.dataset.collabSelected)).toEqual(detail === "coding" ? ["coding:m1/work"] : []);
    expect(calls.filter((c) => c.method === "POST" && !c.url.endsWith("/read"))).toEqual([]);
  });

  it("creates a group mixing assigned roles and peers without auto-starting a turn", async () => {
    sources = [{ ...workSource, extension: "collab", id: "collab", name: "Groups" }];
    const m = await load();
    m.prefs.setMessagesMix(false);
    Object.assign(m.store.getState(), { assistant: { conversations: [coding("hub", "plan", 7)] },
      sessionSummaries: [coding("m1", "work", 8)] });
    await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
    await flush();
    const action = host.querySelector<HTMLButtonElement>('[data-ui-placement="core/messages.new-collaboration"] button')!;
    expect(action.getAttribute("aria-label")).toBe(m.i18n.t("messages.collab_new_group"));
    await act(async () => action.click());
    await act(async () => { await import("./CollabGroupModal"); });
    await flush();
    const dialog = document.querySelector('[role="dialog"]')!;
    const name = dialog.querySelector<HTMLInputElement>("input:not([type=search])")!;
    const role = (key: string) => dialog.querySelector<HTMLSelectElement>(`[data-collab-selected="${key}"] select`)!;
    const keys = ["persona:hub/plan", "coding:m1/work", "ensemble:assistant:a6"];
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(name, "Release");
      name.dispatchEvent(new Event("input", { bubbles: true }));
    });
    for (const key of keys) {
      await act(async () => dialog.querySelector<HTMLLabelElement>(`[data-collab-candidate="${key}"]`)!.click());
      expect(role(key).value).toBe("");
    }
    expect(role(keys[2]).querySelector<HTMLOptionElement>('[value="architect"]')?.disabled).toBe(true);
    await act(async () => {
      role(keys[0]).value = "architect";
      role(keys[0]).dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(role(keys[1]).querySelector<HTMLOptionElement>('[value="architect"]')?.disabled).toBe(true);
    const create = [...dialog.querySelectorAll("button")].find((b) => b.textContent === m.i18n.t("messages.collab_create"))!;
    await act(async () => create.click());
    await flush();
    const posted = calls.filter((c) => c.method === "POST");
    expect(posted).toHaveLength(1);
    expect(posted[0].url).toContain("/api/v1/collab/groups");
    expect(JSON.parse(posted[0].body!).members).toMatchObject([
      { kind: "persona_agent", participant_id: "architect", role: "chair" },
      { kind: "coding_agent", participant_id: "member2", role: "member", display_name: "Coding work" },
      { kind: "personal_agent", participant_id: "member3", role: "member" },
    ]);
    expect(location.pathname).toMatch(/\/messages\/source\/collab\/grp_1$/);
  });

  it("shows empty-state guidance to Settings › Messages when all sources and Agents are off", async () => {
    sources = [];
    agentSessions = [];
    const m = await load();
    m.prefs.setMessagesMix(false);
    m.prefs.setMessagesCodingMix(false);

    await act(async () => root.render(<m.Messages onToggleSidebar={() => {}} />));
    await flush();

    expect(host.querySelector('[data-ui-placement="core/messages.new-collaboration"]')).toBeNull();
    expect(host.textContent).toContain(m.i18n.t("messages.empty_no_sources_title"));
    expect(host.textContent).toContain(m.i18n.t("messages.goto_messages_settings"));
  });
});
