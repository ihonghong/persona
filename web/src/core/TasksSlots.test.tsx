// @vitest-environment jsdom
// Tasks slot outlets (core/TasksSlots.tsx, #19908): when a module filling tasks.page / tasks.detail
// is OFF (hub omits module flag or browser switched it off), zero chunks and zero locale catalogs are
// requested and Core fallback UI stays intact. When ON, the module loads lazily on demand and errors
// fall back cleanly to Core.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  connectModuleHub,
  loadedModule,
  MODULES_FEATURE,
  registerModule,
  resetModulesForTest,
  type ModuleDescriptor,
  type TaskDetailSlotProps,
  type TasksPageSlotProps,
} from "./module-host";
import { forgetModuleSwitches, setModuleSwitchedOff } from "./module-switch";
import { TaskDetailSlot, TasksPageSlot } from "./TasksSlots";
import { getState, reset, subscribe } from "../lib/store";
import { taskID, taskManagerID, type TaskDetailsResponse } from "../features/tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function makePageProps(over: Partial<TasksPageSlotProps> = {}): TasksPageSlotProps {
  return {
    detailManager: "default",
    tasks: [],
    canWrite: true,
    narrow: false,
    refreshTick: 0,
    onSelectTask: vi.fn(),
    onSwitchToBasic: vi.fn(),
    onRefresh: vi.fn(),
    detailPane: <div data-testid="core-detail-pane">core detail</div>,
    ...over,
  };
}

function makeDetailProps(over: Partial<TaskDetailSlotProps> = {}): TaskDetailSlotProps {
  const detail: TaskDetailsResponse = {
    task: {
      id: taskID("todo_1"),
      manager: taskManagerID("default"),
      title: "Sample task" as never,
      notes: "",
      phase: "working",
      created_at: "2026-12-01T00:00:00Z",
      updated_at: "2026-12-01T00:00:00Z",
      done_at: null,
      quiet: false,
      agents: [],
    },
    criteria: [],
    rounds: [],
    decisions: [],
  };
  return {
    taskId: "todo_1",
    manager: "default",
    detail,
    canWrite: true,
    onOpenTask: vi.fn(),
    onMutated: vi.fn(),
    ...over,
  };
}

beforeEach(() => {
  connectModuleHub(getState, subscribe);
  localStorage.clear();
  forgetModuleSwitches();
  reset();
  resetModulesForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  resetModulesForTest();
  localStorage.clear();
  forgetModuleSwitches();
  vi.restoreAllMocks();
});

describe("TasksSlots outlets", () => {
  it("loads zero chunks and zero locale catalogs when module is omitted by hub or switched off", async () => {
    const loadChunk = vi.fn(async () => ({
      tasks: {
        "tasks.page": () => <div data-testid="slot-page">workspace</div>,
        "tasks.detail": () => <div data-testid="slot-detail">context</div>,
      },
    }));
    const loadStrings = vi.fn(async () => ({ default: { "demo.ok": "OK" }, fallbacks: {} }));
    const desc: ModuleDescriptor = {
      id: "task-workspace",
      feature: "module.task-workspace",
      title: () => "Demo",
      description: () => "Demo",
      tasksSlots: ["tasks.page", "tasks.detail"],
      locales: { "zh-Hans": loadStrings, en: loadStrings },
      load: loadChunk,
    };
    registerModule(desc);
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE] });

    act(() =>
      root.render(
        <>
          <TasksPageSlot {...makePageProps()} fallback={<div data-testid="core-fallback">basic</div>} />
          <TaskDetailSlot {...makeDetailProps()} />
        </>,
      ),
    );
    await flush();

    expect(host.querySelector('[data-testid="core-fallback"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="slot-page"]')).toBeNull();
    expect(host.querySelector('[data-testid="slot-detail"]')).toBeNull();
    expect(loadChunk).not.toHaveBeenCalled();
    expect(loadStrings).not.toHaveBeenCalled();

    // Even when hub advertises the feature, browser switch OFF keeps zero loads
    setModuleSwitchedOff("task-workspace", true);
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.task-workspace"] });
    await flush();
    expect(host.querySelector('[data-testid="core-fallback"]')).not.toBeNull();
    expect(loadChunk).not.toHaveBeenCalled();
    expect(loadStrings).not.toHaveBeenCalled();
  });

  it("loads lazily once enabled and falls back cleanly when a slot component throws", async () => {
    const errSpy = vi.spyOn(console, "error").mockImplementation(() => {});
    const loadChunk = vi.fn(async () => ({
      tasks: {
        "tasks.page": ({ detailPane }: TasksPageSlotProps) => (
          <div data-testid="slot-page">
            <span>board</span>
            {detailPane}
          </div>
        ),
        "tasks.detail": ({ taskId }: TaskDetailSlotProps) => (
          <div data-testid="slot-detail">ctx:{taskId}</div>
        ),
      },
    }));
    const loadStrings = vi.fn(async () => ({ default: {}, fallbacks: {} }));
    registerModule({
      id: "task-workspace",
      feature: "module.task-workspace",
      title: () => "Demo",
      description: () => "Demo",
      tasksSlots: ["tasks.page", "tasks.detail"],
      locales: { "zh-Hans": loadStrings, en: loadStrings },
      load: loadChunk,
    });
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.task-workspace"] });

    act(() =>
      root.render(
        <>
          <TasksPageSlot {...makePageProps()} fallback={<div data-testid="core-fallback">basic</div>} />
          <TaskDetailSlot {...makeDetailProps()} />
        </>,
      ),
    );
    await act(async () => {
      await vi.waitFor(() => expect(loadedModule("task-workspace")).toBeDefined());
    });

    expect(loadStrings).toHaveBeenCalledTimes(1);
    expect(loadChunk).toHaveBeenCalledTimes(1);
    expect(host.querySelector('[data-testid="slot-page"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="slot-detail"]')?.textContent).toBe("ctx:todo_1");

    // A throwing module falls back to Core basic view without crashing the app
    resetModulesForTest();
    const Boom = () => {
      throw new Error("boom");
    };
    registerModule({
      id: "task-workspace",
      feature: "module.task-workspace",
      title: () => "Broken",
      description: () => "Broken",
      tasksSlots: ["tasks.page"],
      load: async () => ({ tasks: { "tasks.page": Boom } }),
    });
    Object.assign(getState(), { loaded: true, features: [MODULES_FEATURE, "module.task-workspace"] });

    act(() =>
      root.render(
        <TasksPageSlot {...makePageProps()} fallback={<div data-testid="core-fallback">basic</div>} />,
      ),
    );
    await flush();
    expect(host.querySelector('[data-testid="core-fallback"]')).not.toBeNull();
    expect(errSpy).toHaveBeenCalled();
  });
});
