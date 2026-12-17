// @vitest-environment jsdom
// A sessions push does not re-render the shell (and the sidebar, palette, new-agent dialog and page it draws): the
// attention signals that read every push are a leaf of their own (AttentionSignals), which still puts the "Needs you"
// count in the tab title.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
// every render of the shell draws its sidebar: these stand-ins count them and read nothing from the store themselves
const drawn = vi.hoisted(() => ({ sidebar: 0, home: 0 }));
vi.mock("./views/Sidebar", () => ({
  Sidebar: () => {
    drawn.sidebar++;
    return null;
  },
  SidebarRail: () => null,
}));
vi.mock("./views/Home", () => ({
  Home: () => {
    drawn.home++;
    return null;
  },
}));
vi.mock("./views/Palette", () => ({ Palette: () => null }));
vi.mock("./views/NewAgent", () => ({ NewAgent: () => null }));
vi.mock("./views/NewWorktreeHost", () => ({ NewWorktreeHost: () => null }));
vi.mock("./views/SidePanel", () => ({ SidePanel: () => null }));
vi.mock("./views/ShortcutHelp", () => ({ ShortcutHelp: () => null }));
vi.mock("./lib/store", async (load) => ({ ...(await load<typeof import("./lib/store")>()), connect: () => {}, disconnect: () => {} }));
import { getState, refresh, reset, upsertSession } from "./lib/store";
import { setToken } from "./lib/api";
import { initI18n } from "./i18n";
import { chooseManager, MANAGER_HEADER, resetManagerChoice } from "./lib/manager-choice";
import { setRoster, type ManagerList } from "./lib/managers";
import type { Machine, Session } from "./lib/types";
import { App } from "./App";
import { preloadModulePage } from "./core/ModulePage";
import { tasksSlotFillers } from "./core/module-page-slots";
import { enabledSettingsTabs } from "./core/module-settings";
import { enabledNavItems, hubServes, MODULES_FEATURE, moduleById } from "./core/module-host";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const machines: Machine[] = [{ id: "mac", name: "MacBook", online: true }];
const sessions: Session[] = ["s1", "s2"].map((id, i) => ({ machine_id: "mac", session_id: id, title: `任务 ${i + 1}`, cwd: "/code", status: "working", state: "working" }));
const answers: Record<string, unknown> = { "/api/v1/sessions": { sessions }, "/api/v1/machines": { machines } };

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  setToken("tok");
  drawn.sidebar = drawn.home = 0;
  vi.stubGlobal("fetch", vi.fn((url: string) => Promise.resolve(new Response(JSON.stringify(answers[new URL(url, "http://x").pathname] ?? {}), { headers: { "Content-Type": "application/json" } }))));
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

describe("a sessions push", () => {
  it("leaves the shell alone and still counts 需要你 in the tab title", async () => {
    await act(() => refresh());
    act(() => root.render(<App />));
    await flush();
    expect(drawn.sidebar).toBeGreaterThan(0);
    expect(document.title).not.toMatch(/^\(\d+\)/);
    const sidebar = drawn.sidebar, home = drawn.home;

    act(() => upsertSession({ ...getState().sessions.mac[0], state: "needs_you", status: "needs_you" }));
    await flush();
    expect(document.title).toMatch(/^\(1\) /);
    act(() => upsertSession({ ...getState().sessions.mac[1], title: "任务 2（改）" }));
    await flush();
    expect(drawn.sidebar).toBe(sidebar);
    expect(drawn.home).toBe(home);

    act(() => upsertSession({ ...getState().sessions.mac[0], state: "working", status: "working" }));
    await flush();
    expect(document.title).not.toMatch(/^\(\d+\)/);
    expect(drawn.sidebar).toBe(sidebar);
  });
});

describe("modules of the current assistant", () => {
  const personalTodos = "personal-todos";
  const workspace = "task-workspace";
  const hasTaskModules = Boolean(moduleById(personalTodos) && moduleById(workspace));
  const allModules = [MODULES_FEATURE, `module.${personalTodos}`, `module.${workspace}`];
  const persona = { id: "assistant", name: "Persona", online: true, module_features: allModules };
  const work = { id: "work", name: "Work", online: true, module_features: [MODULES_FEATURE] };
  const roster: ManagerList = {
    default: persona.id,
    managers: [persona, work],
  };

  function expectModuleEntries(shown: boolean) {
    expect(enabledNavItems().some((item) => item.key === personalTodos)).toBe(shown);
    expect(enabledSettingsTabs().some((tab) => tab.module === workspace)).toBe(shown);
    for (const slot of ["tasks.page", "tasks.detail"] as const) {
      expect(tasksSlotFillers(slot).some((filler) => filler.id === workspace)).toBe(shown);
    }
  }

  beforeEach(() => {
    getState().features = allModules;
  });

  afterEach(() => {
    setRoster(null);
    resetManagerChoice();
  });

  it.runIf(hasTaskModules)("hides module contributions and keeps an open Personal To-dos page usable after a switch", async () => {
    const itemsPath = "/api/v1/modules/personal-todos/items";
    const reads: Array<{ manager: string | null; signal: AbortSignal | null | undefined }> = [];
    let respondToFirstRead!: (response: Response) => void;
    const pendingRead = new Promise<Response>((resolve) => { respondToFirstRead = resolve; });
    const fetcher = vi.mocked(fetch);
    const otherFetch = fetcher.getMockImplementation()!;
    fetcher.mockImplementation((input, init) => {
      const path = new URL(String(input), location.origin).pathname;
      if (path === "/api/v1/managers") return Promise.resolve(Response.json(roster));
      if (path !== itemsPath) return otherFetch(input, init);
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      reads.push({ manager, signal: init?.signal });
      if (manager === "work") return Promise.resolve(new Response("404 page not found", { status: 404 }));
      return reads.length === 1 ? pendingRead : Promise.resolve(Response.json({ items: [] }));
    });

    await initI18n("en");
    setRoster(roster);
    await preloadModulePage(personalTodos);
    history.replaceState(null, "", "/personal-todos");
    await act(async () => root.render(<App />));
    expectModuleEntries(true);
    expect(reads.map(({ manager }) => manager)).toEqual([null]);

    act(() => chooseManager("work"));
    expectModuleEntries(false);
    await act(async () => {
      respondToFirstRead(new Response("404 page not found", { status: 404 }));
      await vi.dynamicImportSettled();
    });
    expect(reads[0].signal?.aborted).toBe(true);
    expect(reads.map(({ manager }) => manager)).toEqual([null]);
    expect(location.pathname).toBe("/personal-todos");
    expect(host.textContent).toContain("This feature is turned off for the current assistant.");
    expect(host.textContent).not.toContain("HTTP 404");

    await act(async () => chooseManager(null));
    expectModuleEntries(true);
    expect(host.querySelector('[data-testid="personal-todos-page"]')).not.toBeNull();
    expect(reads.map(({ manager }) => manager)).toEqual([null, null]);
  });

  it.runIf(hasTaskModules)("follows roster-only flag changes and falls back to hello without an online publication", () => {
    expectModuleEntries(true);
    setRoster({ ...roster, managers: [persona, { id: "work", name: "Work", online: true }] });
    chooseManager("work");
    expectModuleEntries(true);

    setRoster(roster);
    expectModuleEntries(false);
    setRoster({ ...roster, managers: [persona, { ...work, online: false }] });
    expectModuleEntries(true);
    setRoster({ ...roster, managers: [persona, { ...work, module_features: [`module.${personalTodos}`] }] });
    expectModuleEntries(true);

    getState().features = [MODULES_FEATURE, "other_feature"];
    setRoster({ ...roster, managers: [persona, { ...work, module_features: allModules }] });
    expectModuleEntries(true);
    expect(hubServes("other_feature", getState())).toBe(true);
  });
});
