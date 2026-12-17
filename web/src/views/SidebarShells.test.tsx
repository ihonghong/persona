// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { seedAgentsDisplay } from "../lib/agents-display";
import { resetAgentListFilters } from "../lib/agent-list-filters";
import { setSidebarTerminals } from "../lib/sidebar-terminals";
import { stateName } from "../lib/state-labels";
import { applyCompleteSessions, applyMachine, connect, reset } from "../lib/store";
import type { PanesResponse } from "../lib/terminals";
import type { Machine, Session } from "../lib/types";
import { Sidebar } from "./Sidebar";
import { GROUP_FILL } from "./SidebarTree";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static all: FakeSocket[] = [];
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number }) => void) | null = null;
  constructor() {
    FakeSocket.all.push(this);
  }
  send() {}
  close() {
    this.readyState = 3;
  }
  open() {
    this.readyState = 1;
    this.onopen?.();
  }
  push(msg: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(msg) });
  }
}

const mac: Machine = { id: "mac", name: "Workstation", online: true };
const agent: Session = {
  machine_id: "mac",
  session_id: "s1",
  title: "Fix release script",
  cwd: "/code/app",
  status: "working",
  state: "working",
  space_id: "w1",
  space_kind: "herdr",
  space_name: "app",
  slot_id: "w1:t1",
  slot_name: "agent",
  pane_id: "w1:p1",
};
const panes: PanesResponse = {
  hosts: [
    {
      kind: "herdr",
      stream: true,
      control: true,
      new_tab: true,
      workspaces: [
        { id: "w1", label: "app", number: 1, cwd: "/code/app" },
        { id: "w2", label: "ops", number: 2, cwd: "/code/ops" },
      ],
      tabs: [
        { id: "w1:t1", workspace_id: "w1", label: "agent", number: 1 },
        { id: "w1:t2", workspace_id: "w1", label: "shell", number: 2 },
        { id: "w2:t1", workspace_id: "w2", label: "logs", number: 1 },
      ],
      panes: [
        { pane: "w1:p1", terminal: "pane:w1:p1", tab_id: "w1:t1", workspace_id: "w1", agent: "claude", status: "working", session_id: "s1", cwd: "/code/app" },
        { pane: "w1:p2", terminal: "pane:w1:p2", tab_id: "w1:t2", workspace_id: "w1", title: "zsh", cwd: "/code/app" },
        { pane: "w2:p1", terminal: "pane:w2:p1", tab_id: "w2:t1", workspace_id: "w2", title: "htop", cwd: "/code/ops" },
      ],
    },
  ],
};

const json = (body: unknown, status = 200) =>
  Promise.resolve(new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }));

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  await act(async () => { await vi.dynamicImportSettled(); });
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  sessionStorage.clear();
  localStorage.setItem("persona.agentGrouping", "machine");
  // Settings › Show terminals in sidebar: plain shells with no Agent are listed only with it on
  setSidebarTerminals(true);
  reset();
  seedAgentsDisplay({ show_botmux: true, configured: true, show_filter: false });
  resetAgentListFilters();
  FakeSocket.all = [];
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("fetch", vi.fn((url: string) => {
    if (url.endsWith("/api/v1/machines/mac/panes")) return json(panes);
    if (url.endsWith("/api/v1/sessions")) return json({ sessions: [agent] });
    if (url.endsWith("/api/v1/machines")) return json({ machines: [mac] });
    if (url.endsWith("/api/v1/todos")) return json({ todos: [] });
    return json({});
  }));
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetAgentListFilters();
  vi.unstubAllGlobals();
});

async function mountSidebar(route: Parameters<typeof Sidebar>[0]["route"] = { name: "home" }) {
  connect();
  const sock = FakeSocket.all[FakeSocket.all.length - 1]!;
  sock.open();
  sock.push({ type: "hello", server_version: "v1", features: ["terminal_panes"] });
  sock.push({ type: "machines", machines: [mac] });
  sock.push({ type: "sessions", machine_id: "mac", sessions: [agent] });
  act(() => root.render(<Sidebar route={route} onSearch={() => {}} onNewAgent={() => {}} />));
  await flush();
}

// an Agent row's avatar draws its letter until its tables are in (ui/CodingAgentAvatar.tsx, #18057): in before the rows
beforeAll(async () => {
  await (await import("../ui/CodingAgentAvatar")).avatarParts.load();
});

describe("Sidebar unified active shell tabs", () => {
  it("surfaces active shell tabs inside their owning workspace group and aligns leading columns with Agent rows", async () => {
    await mountSidebar({ name: "terminal", mid: "mac", id: "pane:w1:p2" });

    const agentLink = host.querySelector<HTMLAnchorElement>('a[href*="/t/mac/w1/w1%3At1"]')!;
    const shellLink = host.querySelector<HTMLAnchorElement>('a[data-shell-row="term:mac/pane:w1:p2"]')!;
    const opsShellLink = host.querySelector<HTMLAnchorElement>('a[data-shell-row="term:mac/pane:w2:p1"]')!;

    expect(agentLink).toBeTruthy();
    expect(shellLink).toBeTruthy();
    expect(opsShellLink).toBeTruthy();
    expect(shellLink.getAttribute("href")).toBe("/terminal/mac/pane%3Aw1%3Ap2");
    expect(shellLink.getAttribute("aria-current")).toBe("page");
    expect(shellLink.textContent).toContain("zsh");
    expect(opsShellLink.textContent).toContain("htop");

    // Same workspace container holds both the Agent row and its sibling Shell row (no separate nested "Terminal" folder):
    // the workspace's rows sit on one group fill, the other workspace's shell on its own.
    const workspaceList = agentLink.closest(`[class="${GROUP_FILL}"]`);
    expect(workspaceList?.contains(shellLink)).toBe(true);
    expect(workspaceList?.contains(opsShellLink)).toBe(false);
    expect(opsShellLink.closest(`[class="${GROUP_FILL}"]`)).not.toBeNull();

    // Leading icon-column alignment: ShellRow reserves the exact same 16px mark slot + 14px status-dot slot + gap-2 as SessionRow.
    expect(agentLink.className).toContain("gap-2");
    expect(shellLink.className).toContain("gap-2");
    expect(agentLink.className).toContain("px-2");
    expect(shellLink.className).toContain("px-2");

    const agentAvatar = agentLink.querySelector<HTMLElement>("[data-coding-agent-avatar]")!;
    const agentMark = agentLink.querySelector<HTMLElement>("[data-agent-mark]")!;
    const shellMark = shellLink.querySelector<HTMLElement>("[data-shell-mark]")!;
    const shellStatus = shellLink.querySelector<HTMLElement>("[data-shell-status]")!;

    expect(agentAvatar.style.width).toBe("16px");
    expect(agentMark.style.width).toBe("15px");
    expect(shellMark.className).toContain("size-4");
    expect(shellStatus.className).toContain("size-3.5");
    expect(agentLink.children[1]?.className).toContain("size-3.5");
  });

  it("lists plain shells only once Settings › Show terminals in sidebar is on", async () => {
    setSidebarTerminals(false);
    await mountSidebar();
    expect(host.querySelector('a[href*="/t/mac/w1/w1%3At1"]')).toBeTruthy();
    expect(host.querySelector("a[data-shell-row]")).toBeNull();

    act(() => setSidebarTerminals(true));
    await flush();
    expect(host.querySelector('a[data-shell-row="term:mac/pane:w1:p2"]')).toBeTruthy();
    expect(host.querySelector('a[data-shell-row="term:mac/pane:w2:p1"]')).toBeTruthy();
  });

  it("keeps the selected quick filter in place when the last working Agent finishes", async () => {
    localStorage.setItem("persona.agentFilter", "terminal");
    await mountSidebar();
    const buttons = () => [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"][aria-label="' + t("sidebar.quick_filters") + '"] button')];
    const selected = buttons().find((b) => b.getAttribute("aria-checked") === "true")!;
    const working = buttons().find((b) => b.title === stateName("working"))!;
    const initial = buttons().indexOf(selected);
    expect(working).toBeDefined();
    expect(initial).toBeGreaterThan(buttons().indexOf(working));
    await act(async () => applyCompleteSessions([{ ...agent, status: "idle", state: "idle" }]));
    await flush();
    expect(buttons()[initial]).toBe(selected);
    expect(working.disabled).toBe(true);
    expect(working.getAttribute("aria-label")).toBe(`${stateName("working")} 0`);
    await act(async () => applyCompleteSessions([agent]));
    await flush();
    expect(working.disabled).toBe(false);
    expect(buttons()[initial]).toBe(selected);
    await act(async () => applyCompleteSessions([{ ...agent, status: "idle", state: "unread" }]));
    await flush();
    expect(buttons()[initial]).toBe(selected);
    expect(buttons().some((b) => b.getAttribute("aria-label") === `${stateName("unread")} 1`)).toBe(true);
    await act(async () => buttons()[0]!.click());
    await flush();
    expect(buttons()).not.toContain(working);
  });

  it("shows plain shells in All, and an In a tab filter chosen before counts only Agents", async () => {
    // In a tab is no longer offered (2026-12-02); a browser that chose it before keeps it until it chooses another
    localStorage.setItem("persona.agentFilter", "terminal");
    await mountSidebar();

    const shell = () => host.querySelector('a[data-shell-row="term:mac/pane:w1:p2"]');
    const otherShell = () => host.querySelector('a[data-shell-row="term:mac/pane:w2:p1"]');
    const filterButton = (label: string) => [...host.querySelectorAll<HTMLButtonElement>('[role="radiogroup"] [role="radio"]')]
      .find((button) => button.getAttribute("aria-label") === label);
    expect(filterButton(`${t("lib-agent-filter.terminal")} 1`)!.getAttribute("aria-checked")).toBe("true");
    expect(host.querySelector('a[href*="/t/mac/w1/w1%3At1"]')).toBeTruthy();
    expect(shell()).toBeNull();
    expect(otherShell()).toBeNull();

    await act(async () => filterButton(t("lib-agent-filter.all"))!.click());
    await flush();
    expect(shell()).toBeTruthy();
    expect(otherShell()).toBeTruthy();
    expect(filterButton(`${t("lib-agent-filter.terminal")} 1`)).toBeUndefined(); // gone once another is chosen

    await act(async () => filterButton(`${stateName("working")} 1`)!.click());
    await flush();
    expect(shell()).toBeNull();
    expect(otherShell()).toBeNull();
  });
});

describe("sidebar terminal grace", () => {
  const rows = Array.from({ length: 9 }, (_, i): Session => ({
    ...agent, session_id: `s${i + 1}`, title: `Task ${i + 1}`, pane_id: `w1:p${i + 1}`, slot_id: `w1:t${i + 1}`,
  }));
  const pins = { sessions: ["mac/s1", "mac/s2"], spaces: [] };
  const missing = (row: Session): Session => ({
    ...row, pane_id: undefined, space_id: undefined, space_name: undefined, slot_id: undefined, slot_name: undefined,
  });
  const pinRows = () => [...host.querySelectorAll<HTMLElement>("[data-pin-row]")].map((el) => el.dataset.pinRow);
  const count = () => host.querySelector('[role="radiogroup"] [aria-checked="true"][title="' + t("lib-agent-filter.terminal") + '"]')?.getAttribute("aria-label");
  const check = () => {
    expect(pinRows()).toEqual(pins.sessions);
    expect(count()).toBe(`${t("lib-agent-filter.terminal")} 9`);
  };
  const setOnline = (online: boolean) => act(() => applyMachine({ ...mac, online }));
  const tick = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });

  beforeEach(async () => {
    localStorage.setItem("persona.agentFilter", "terminal");
    await mountSidebar();
    act(() => applyCompleteSessions(rows, [], { pins }));
    await flush();
    vi.useFakeTimers();
    check();
  });
  afterEach(() => { vi.useRealTimers(); });

  it("keeps both pins, the tab count and the workspace stable through a missing pane and an offline refresh", async () => {
    const tab = () => host.querySelector('a[href*="/t/mac/w1/w1%3At3"]');
    const original = tab();
    expect(original).toBeTruthy();
    act(() => applyCompleteSessions([missing(rows[0]), missing(rows[2])]));
    check();
    expect(tab()).toBe(original);
    await tick(1_000);
    act(() => applyCompleteSessions([{ ...rows[0], state: "offline", status: "offline", title: "Updated title" }]));
    check();
    expect(host.querySelector('[data-pin-row="mac/s1"]')?.textContent).toContain("Updated title");
    await tick(2_000);
    act(() => applyCompleteSessions(rows));
    await tick(15_000);
    check();
  });

  it("expires each gap from its first miss even without a further push", async () => {
    act(() => applyCompleteSessions([missing(rows[0])]));
    await tick(2_000);
    act(() => applyCompleteSessions([{ ...missing(rows[0]), state: "offline" }, missing(rows[1])]));
    await tick(12_999);
    check();
    await tick(1);
    expect(host.querySelector('a[href="/s/mac/s1"]')).toBeNull();
    expect(host.querySelector('a[href="/s/mac/s2"]')).toBeTruthy();
    expect(count()).toBe(`${t("lib-agent-filter.terminal")} 8`);
    await tick(2_000);
    expect(pinRows()).toEqual([]);
    expect(count()).toBe(`${t("lib-agent-filter.terminal")} 7`);
  });

  it("drops archived, deleted and absent sessions immediately and forgets their placement", async () => {
    act(() => applyCompleteSessions(rows.slice(0, 3).map(missing)));
    check();
    act(() => applyCompleteSessions([{ ...rows[0], archived: true }, { ...rows[1], deleted: true }], [JSON.stringify(["mac", "s3"])]));
    expect(pinRows()).toEqual([]);
    expect(count()).toBe(`${t("lib-agent-filter.terminal")} 6`);
    await act(async () => applyCompleteSessions([missing(rows[0]), missing(rows[2])]));
    expect(count()).toBe(`${t("lib-agent-filter.terminal")} 6`);
  });

  it("does not bring a new session on the same offline machine into the tab filter", async () => {
    setOnline(false);
    await tick(1_000);
    await act(async () => applyCompleteSessions([{ ...agent, session_id: "new", pane_id: "w1:new", slot_id: "new" }]));
    check();
  });

  it("holds a disconnected machine for two seconds and expires a later sustained outage", async () => {
    setOnline(false);
    await tick(2_000);
    check();
    expect(host.querySelector('a[href*="/t/mac/w1/w1%3At3"]')).toBeTruthy();
    setOnline(true);
    check();
    setOnline(false);
    await tick(14_999);
    check();
    await tick(1);
    expect(pinRows()).toEqual([]);
    expect(host.querySelector('a[href*="/t/mac/w1/w1%3At3"]')).toBeNull();
  });
});
