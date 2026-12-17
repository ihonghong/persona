// @vitest-environment jsdom
import { act, useLayoutEffect, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { requestVoiceCall, takeVoiceCall } from "../lib/voice-request";
import * as placements from "../lib/ui-placements-client";
import { uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope } from "../lib/ui-placements-wire";
import { ChatTail, useChatBar, useComposerAction } from "./ChatSlots";
import { loadedModule, loadModule, registerModule, resetModulesForTest, type ChatPageProps, type ModuleCode } from "./module-host";
import { forgetModuleSwitches, setModuleSwitchedOff } from "./module-switch";
import { useNewAgentSlots } from "./NewAgentSlots";
import { SettingsRows } from "./SettingsRows";
import { ShellLive } from "./ShellSlots";
import { useHasTasksSlot, useTasksSlot } from "./TasksSlots";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const entries = [
  ["core/composer.trailing-actions", "module/voice/call"],
  ["core/agents.launch-surface", "module/execution-pools/advanced.options"],
  ["core/settings.web-shell", "module/execution-pools/models.computers"],
  ["core/settings.web-shell", "module/lark/connectors.lark"],
  ["core/tasks.board-toolbar", "module/task-workspace/board-mode"],
  ["core/tasks.detail-content", "module/task-workspace/tasks.detail"],
] as const;

function snapshot(visibility: "hidden" | "pinned"): placements.PublicPlacements {
  return {
    layout: { owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("owner") },
      revision: uIPlacementRevision("one"), baseline: [], overrides: [] },
    recommendation: { digest: "test", baseline: [] },
    effective: [...new Set(entries.map(([region]) => region))].map(region => ({
      scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID(region),
      entries: entries.filter(([r]) => r === region).map(([, id]) => ({
        id: uIPlacementID(id), visibility, binding: { hosts: ["web"] },
      })),
    })),
  };
}

let host: HTMLElement;
let root: Root;
const loads = vi.fn();
const strings = vi.fn(async () => ({ default: {}, fallbacks: {} }));
const page: ChatPageProps = { mid: "m", sid: "s", owner: "page", session: undefined, assistant: true, label: "Persona", persona: "Persona", canSend: true, items: () => [], cards: [] };

const chat: ModuleCode["chat"] = {
  "composer.trailingAction": ({ offer }) => {
    useLayoutEffect(() => offer({ placementId: "module/voice/call", icon: "call", name: "Call", label: "Call", primary: true, onClick() {} }), [offer]);
    return "Entry";
  },
  "starter.trailingAction": () => "Starter",
  "chat.tail": () => "Tail",
  "chat.bar": () => null,
};

function Live() {
  const [state, setState] = useState("Paused");
  return state === "Ended" ? null : <button onClick={() => setState(state === "Paused" ? "Running" : "Ended")}>{state}</button>;
}

beforeEach(() => {
  resetModulesForTest();
  host = document.createElement("div");
  root = createRoot(host);
  const descriptor = (id: string, code: ModuleCode) => ({
    id, title: () => id, description: () => id, locales: { en: strings, "zh-Hans": strings },
    load: async () => { loads(id); return code; },
  });
  registerModule({ ...descriptor("voice", { chat, shell: { "shell.live": Live } }),
    chatSlots: ["composer.trailingAction", "starter.trailingAction", "chat.tail", "chat.bar"], shellSlots: ["shell.live"] });
  registerModule({ ...descriptor("execution-pools", {
    newAgent: { "advanced.options": ({ offer }) => {
      useLayoutEffect(() => offer({ pool: "Pool" }), [offer]);
      return "Options";
    } },
    settingsRows: { "models.computers": () => "Computers" },
  }), newAgentSlots: ["advanced.options"], settingsRows: ["models.computers"] });
  registerModule({ ...descriptor("lark", { settingsRows: { "connectors.lark": () => "Messages" } }), settingsRows: ["connectors.lark"] });
  registerModule({ ...descriptor("task-workspace", { tasks: { "tasks.page": () => null, "tasks.detail": () => null } }),
    tasksSlots: ["tasks.page", "tasks.detail"] });
});

afterEach(() => {
  act(() => root.unmount());
  resetModulesForTest();
  localStorage.clear();
  forgetModuleSwitches();
  vi.restoreAllMocks();
  vi.clearAllMocks();
});

function Optional() {
  const launch = useNewAgentSlots(true, "m");
  const board = useHasTasksSlot("tasks.page");
  const tasks = useTasksSlot("tasks.page");
  const detail = useTasksSlot("tasks.detail");
  const call = useComposerAction(page);
  const starter = useComposerAction({ label: "Persona", calling() {}, canStart: true, open: async () => null }, "starter.trailingAction");
  const bar = useChatBar(page);
  return <>{call.slot}{call.action?.label}{starter.slot}<ChatTail {...page} />{bar.bar("composer")}
    {launch.slot}{launch.patch.pool}<SettingsRows place="models.computers" /><SettingsRows place="connectors.lark" />
    {board && "Switch"}{tasks.fillers.length > 0 && "Board"}{detail.fillers.length > 0 && "Detail"}</>;
}

it("checks placements before requesting code or catalogs and withdraws offers, launch patches and Tasks mode together", async () => {
  const read = vi.spyOn(placements, "usePublicUIPlacements").mockReturnValue(snapshot("hidden"));
  const draw = () => act(async () => root.render(<Optional />));
  await draw();
  expect(loads).not.toHaveBeenCalled();
  expect(strings).not.toHaveBeenCalled();
  expect(host.textContent).toBe("");
  for (const sheet of [snapshot("pinned"), undefined]) {
    read.mockReturnValue(sheet);
    await draw();
    await act(async () => {
      await vi.waitFor(() => {
        for (const id of ["voice", "execution-pools", "lark", "task-workspace"]) expect(loadedModule(id)).toBeDefined();
      });
    });
    expect(host.textContent).toBe("EntryCallStarterTailOptionsPoolComputersMessagesSwitchBoardDetail");
    read.mockReturnValue(snapshot("hidden"));
    await draw();
    expect(host.textContent).toBe("");
  }
  expect(loads).toHaveBeenCalledTimes(4);
});

it("keeps only the loaded live control through hiding and switching off until the operation ends", async () => {
  const read = vi.spyOn(placements, "usePublicUIPlacements").mockReturnValue(undefined);
  const draw = () => act(async () => root.render(<ShellLive place="sidebar" />));
  await draw();
  expect(loads).not.toHaveBeenCalled();
  await act(async () => { await loadModule("voice"); });
  expect(host.textContent).toBe("Paused");
  read.mockReturnValue(snapshot("hidden"));
  await draw();
  act(() => host.querySelector("button")!.click());
  expect(host.textContent).toBe("Running");
  act(() => void setModuleSwitchedOff("voice", true));
  expect(host.textContent).toBe("Running");
  act(() => host.querySelector("button")!.click());
  expect(host.textContent).toBe("");
  expect(loads).toHaveBeenCalledTimes(1);
});

it("only authorizes the declared provider and the specific placement, even within one module", async () => {
  const sheet = snapshot("pinned");
  sheet.effective = sheet.effective!.filter(b => b.region_id !== "core/agents.launch-surface")
    .concat(snapshot("hidden").effective!.filter(b => b.region_id === "core/agents.launch-surface"));
  vi.spyOn(placements, "usePublicUIPlacements").mockReturnValue(sheet);
  const other = vi.fn(async () => ({ settingsRows: { "models.computers": () => "Extra" } }));
  registerModule({ id: "extra", title: () => "", description: () => "", settingsRows: ["models.computers"], load: other });
  function Fields() {
    const launch = useNewAgentSlots(true, "m");
    return <>{launch.slot}{launch.patch.pool}<SettingsRows place="models.computers" /></>;
  }
  await act(async () => root.render(<Fields />));
  await act(async () => {
    await vi.waitFor(() => expect(loadedModule("execution-pools")).toBeDefined());
  });
  expect(host.textContent).toBe("Computers");
  expect(other).not.toHaveBeenCalled();
});

it("takes an answered call for this chat without offering the hidden Start action", async () => {
  vi.spyOn(placements, "usePublicUIPlacements").mockReturnValue(snapshot("hidden"));
  await act(async () => root.render(<Optional />));
  act(() => requestVoiceCall("m", "other"));
  expect(loads).not.toHaveBeenCalled();
  act(() => requestVoiceCall(page.mid, page.sid));
  await act(async () => {
    await vi.waitFor(() => expect(loadedModule("voice")).toBeDefined());
  });
  expect(host.textContent).toBe("Entry");
  expect(takeVoiceCall(page.mid, page.sid)).toBe(true);
  expect(loads).toHaveBeenCalledTimes(1);
});
