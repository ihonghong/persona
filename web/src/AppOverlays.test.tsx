// @vitest-environment jsdom
// The command palette and the new-agent dialog are lazy chunks (App.tsx): neither is mounted before its first open,
// and once opened each stays mounted when it closes, so its exit animation and focus restore run as before.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
// the stand-ins record each render's open prop (undefined: not mounted)
const seen = vi.hoisted(() => ({
  help: undefined as boolean | undefined, helpMounts: 0,
  palette: undefined as boolean | undefined, newAgent: undefined as boolean | undefined, mounts: 0,
  fail: false, failNewAgent: false, failed: 0,
  sidebarFull: 0, sidebarRail: 0, panelLoads: 0, splitLoads: 0, trayLoads: 0, usageLoads: 0,
}));
vi.mock("./views/Palette", async () => {
  const { useEffect } = await import("react");
  return {
    Palette: ({ open }: { open: boolean }) => {
      if (seen.fail && ++seen.failed) throw new Error("Failed to fetch dynamically imported module");
      seen.palette = open;
      useEffect(() => void seen.mounts++, []);
      return null;
    },
  };
});
vi.mock("./views/NewAgent", () => ({
  NewAgent: ({ open }: { open: boolean }) => {
    if (seen.failNewAgent && ++seen.failed) throw new Error("Failed to fetch dynamically imported module");
    seen.newAgent = open;
    return null;
  },
}));
vi.mock("./views/Sidebar", () => ({
  Sidebar: () => { seen.sidebarFull++; return null; },
  SidebarRail: () => { seen.sidebarRail++; return null; },
}));
vi.mock("./views/Home", () => ({ Home: () => null }));
vi.mock("./views/NewWorktreeHost", () => ({ NewWorktreeHost: () => null }));
vi.mock("./views/SidePanel", () => {
  seen.panelLoads++;
  return { SidePanel: () => <aside data-panel-loaded /> };
});
vi.mock("./views/assistant/AssistantTrayContents", () => {
  seen.trayLoads++;
  return { AssistantTrayContents: () => <section data-tray-loaded /> };
});
vi.mock("./views/UsagePopover", () => {
  seen.usageLoads++;
  return { UsagePopover: ({ open }: { open: boolean }) => <div data-usage-loaded={open} /> };
});
vi.mock("./views/SplitStage", () => {
  seen.splitLoads++;
  return { SplitStage: () => <section data-stage-loaded /> };
});
vi.mock("./views/ShortcutHelp", async load => {
  const real = await load<typeof import("./views/ShortcutHelp")>();
  const { useEffect } = await import("react");
  const { useHelpOpen } = await import("./lib/shortcut-help");
  return { ...real, ShortcutHelp: () => {
    seen.help = useHelpOpen();
    useEffect(() => void seen.helpMounts++, []);
    return <real.ShortcutHelp />;
  } };
});
const reported = vi.hoisted(() => ({ list: [] as { boundary: string; chunk: boolean }[] }));
vi.mock("./lib/error-hook", async (load) => ({
  ...(await load<typeof import("./lib/error-hook")>()),
  reportBoundary: (_e: unknown, boundary: string, chunk: boolean) => void reported.list.push({ boundary, chunk }),
}));
vi.mock("./lib/store", async (load) => ({ ...(await load<typeof import("./lib/store")>()), connect: () => {}, disconnect: () => {} }));
import { refresh, reset } from "./lib/store";
import { setToken } from "./lib/api";
import { closePalette, openPalette } from "./lib/palette";
import { openPanel, closePanel } from "./lib/panel";
import { navigate } from "./lib/router";
import { openNewAgent } from "./lib/new-agent";
import { closeHelp } from "./lib/shortcut-help";
import { setSidebarCollapsed } from "./lib/layout";
import { askChoice, askConfirm, answerAsk } from "./lib/node-ask";
import { App } from "./App";
import { AssistantActionBar } from "./views/assistant/Tasks";
import { UsageBars } from "./views/UsageBars";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const answers: Record<string, unknown> = { "/api/v1/sessions": { sessions: [] }, "/api/v1/machines": { machines: [{ id: "mac", name: "MacBook", online: true }] } };

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 5; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};
/**
 * Waits inside act until `check` passes (5 s at most): a lazy chunk's import can take a while on a busy machine, and
 * it has to finish inside an act for React to draw what it suspended on.
 */
const until = async (check: () => void) => {
  for (let i = 0; i < 500; i++) {
    await act(async () => { await new Promise((ok) => setTimeout(ok, 10)); });
    try {
      return check();
    } catch {
      // not yet
    }
  }
  check();
};

beforeEach(() => {
  localStorage.clear();
  setToken("tok");
  seen.palette = seen.newAgent = seen.help = undefined;
  seen.helpMounts = 0;
  seen.mounts = seen.failed = 0;
  seen.fail = seen.failNewAgent = false;
  seen.sidebarFull = seen.sidebarRail = 0;
  reported.list = [];
  setSidebarCollapsed(false);
  vi.stubGlobal("fetch", vi.fn((url: string) => Promise.resolve(new Response(JSON.stringify(answers[new URL(url, "http://x").pathname] ?? {}), { headers: { "Content-Type": "application/json" } }))));
  history.replaceState(null, "", "/");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  closePalette();
  closeHelp();
  answerAsk();
  setSidebarCollapsed(false);
  reset();
  vi.unstubAllGlobals();
});

const dialogButton = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>("[role=dialog] button")].find((b) => b.textContent?.trim() === label);

describe("root overlays", () => {
  it("loads the panel and split stage independently and retains the panel across close", async () => {
    await act(() => refresh());
    await act(async () => root.render(<App />));
    expect([seen.panelLoads, seen.splitLoads]).toEqual([0, 0]);
    await act(async () => openPanel({ kind: "usage" }));
    await until(() => expect(host.querySelector("[data-panel-loaded]")).not.toBeNull());
    const panel = host.querySelector("[data-panel-loaded]");
    act(() => closePanel());
    expect(host.querySelector("[data-panel-loaded]")).toBe(panel);
    expect([seen.panelLoads, seen.splitLoads]).toEqual([1, 0]);
    await act(async () => navigate({ name: "split" }));
    await until(() => expect(host.querySelector("[data-stage-loaded]")).not.toBeNull());
    expect([seen.panelLoads, seen.splitLoads]).toEqual([1, 1]);
  });

  it("keeps the anchored tray and usage chunks cold until their respective triggers are used", async () => {
    const account = {
      id: "example", name: "Example", provider: "codex", sampled_at: new Date().toISOString(),
      windows: [{ label: "5h", window_minutes: 300, used_percent: 95 }],
    };
    await act(async () => root.render(<>
      <AssistantActionBar conversation="example" />
      <UsageBars accounts={[account]} />
    </>));
    expect([seen.trayLoads, seen.usageLoads]).toEqual([0, 0]);
    await act(async () => host.querySelector<HTMLButtonElement>("[data-tray-entry=running]")!.click());
    await until(() => expect(host.querySelector("[data-tray-loaded]")).not.toBeNull());
    expect([seen.trayLoads, seen.usageLoads]).toEqual([1, 0]);
    const trigger = host.querySelector<HTMLButtonElement>("[data-usage-bars] button")!;
    await act(async () => trigger.click());
    await until(() => expect(host.querySelector('[data-usage-loaded="true"]')).not.toBeNull());
    await act(async () => trigger.click());
    expect(host.querySelector('[data-usage-loaded="false"]')).not.toBeNull();
    expect([seen.trayLoads, seen.usageLoads]).toEqual([1, 1]);
  });

  it("keeps safety questions mounted when the wide sidebar is only a rail", async () => {
    await act(() => refresh());
    setSidebarCollapsed(true);
    await act(async () => root.render(<App />));
    await flush();
    await until(() => expect(seen.sidebarRail).toBeGreaterThan(0));
    expect(seen.sidebarFull).toBe(0);

    let confirmed: Promise<boolean> | undefined;
    act(() => { confirmed = askConfirm("Clear the main chat?", "Choose explicitly.", "Clear"); });
    await until(() => expect(document.querySelector("[role=dialog]")?.textContent).toContain("Choose explicitly."));
    act(() => dialogButton("Clear")!.click());
    await expect(confirmed).resolves.toBe(true);

    let choice: Promise<"primary" | "secondary" | null> | undefined;
    act(() => { choice = askChoice("Send with attachments?", "Choose a destination.", "Send to Persona", "Open task chat"); });
    await until(() => expect(document.querySelector("[role=dialog]")?.textContent).toContain("Choose a destination."));
    act(() => dialogButton("Open task chat")!.click());
    await expect(choice).resolves.toBe("secondary");
  });

  it("keeps the help shortcut live before the dialog loads and retains its mount across close and reopen", async () => {
    await act(() => refresh());
    await act(async () => root.render(<App />)); await flush();
    expect(seen.help).toBeUndefined(); expect(seen.helpMounts).toBe(0);
    const open = async () => {
      const key = new KeyboardEvent("keydown", { key: "/", ctrlKey: true, bubbles: true, cancelable: true });
      await act(async () => { dispatchEvent(key); });
      expect(key.defaultPrevented).toBe(true);
      await until(() => expect(seen.help).toBe(true));
      expect(document.querySelector('[role="dialog"] ul li')).not.toBeNull();
    };
    await open();
    await act(async () => { dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true })); }); await flush();
    expect(seen.help).toBe(false);
    expect(document.querySelector('[role="dialog"]')).toBeNull();
    await open();
    expect(seen.helpMounts).toBe(1);
  });

  it("mount on their first open and stay mounted when closed", async () => {
    await act(() => refresh());
    await act(async () => root.render(<App />));
    await flush();
    expect(seen.palette).toBeUndefined();
    expect(seen.newAgent).toBeUndefined();

    await act(async () => openPalette("jump"));
    await flush();
    await until(() => expect(seen.palette).toBe(true));
    await act(async () => closePalette());
    await flush();
    expect(seen.palette).toBe(false);
    await act(async () => openPalette("command"));
    await flush();
    expect(seen.palette).toBe(true);
    expect(seen.mounts).toBe(1);

    await act(async () => openNewAgent({}));
    await flush();
    await until(() => expect(seen.newAgent).toBe(true));
  });

  // the open entry points (sidebar Search, the New agent buttons) only ever ask to open: a failed overlay must not be
  // left open, or the next ask changes nothing and the button stays dead until a reload
  it("keep a failed palette from taking the shell down, and try again on the next open", async () => {
    const error = vi.spyOn(console, "error").mockImplementation(() => {});
    await act(() => refresh());
    await act(async () => root.render(<App />));
    await flush();
    seen.fail = true;
    await act(async () => openPalette("jump"));
    // the chunk has loaded and its render failed
    await until(() => expect(seen.failed).toBeGreaterThan(0));
    await flush();
    expect(seen.palette).toBeUndefined();
    // reported as a warning (a chunk that would not load); the overlay still closes as before
    expect(reported.list[0]).toEqual({ boundary: "overlay_boundary", chunk: true });
    // the rest of the shell still works
    await act(async () => openNewAgent({}));
    await until(() => expect(seen.newAgent).toBe(true));

    seen.fail = false;
    await act(async () => openPalette("jump"));
    await until(() => expect(seen.palette).toBe(true));
    error.mockRestore();
  });

  it("keep a failed new-agent dialog from taking the shell down, and try again on the next open", async () => {
    const error = vi.spyOn(console, "error").mockImplementation(() => {});
    await act(() => refresh());
    await act(async () => root.render(<App />));
    await flush();
    seen.failNewAgent = true;
    await act(async () => openNewAgent({}));
    await until(() => expect(seen.failed).toBeGreaterThan(0));
    await flush();
    expect(seen.newAgent).toBeUndefined();

    seen.failNewAgent = false;
    await act(async () => openNewAgent({}));
    await until(() => expect(seen.newAgent).toBe(true));
    error.mockRestore();
  });
});
