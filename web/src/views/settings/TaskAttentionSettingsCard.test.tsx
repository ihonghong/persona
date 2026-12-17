// @vitest-environment jsdom
// Component and integration tests for formal Task Attention (6 settings) and Manager Modules
// in Settings, while verifying graduated todos_v2 and tasks_kernel Labs cards are omitted (#19908, #27236).
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

const mediaState = vi.hoisted(() => ({ phone: false, reduced: false }));
vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    get matches() {
      if (query === "(prefers-reduced-motion: reduce)") return mediaState.reduced;
      if (query.includes("max-width")) return mediaState.phone;
      return false;
    },
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { registerModule, resetModulesForTest } from "../../core/module-host";
import { forgetModuleSwitches } from "../../core/module-switch";
import { initI18n, t } from "../../i18n";
import { loadPages } from "../../lib/lazy-page";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { currentRoster, resetRoster, setRoster } from "../../lib/managers";
import { resetTodosV2StateForTest } from "../../lib/settings/task-attention";
import { writeSettingsFocusMode } from "../../lib/settings/focus-mode";
import { writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { patchAssistant, reset as resetStore } from "../../lib/store";
import { SettingsV2Shell } from "../settings-v2/SettingsV2Shell";
import { TaskAttentionSettingsCard } from "./TaskAttentionSettingsCard";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let appShell: HTMLDivElement;
let root: Root;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

const flush = async (times = 10) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function setInputValue(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  setter.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function installMockObservers(scrollerWidth = 1080) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: scrollerWidth });
      this.cb([{ contentRect: { width: scrollerWidth } } as ResizeObserverEntry], {} as ResizeObserver);
    }
    unobserve() {}
    disconnect() {}
  }
  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

beforeAll(async () => {
  await loadPages();
}, 60_000);

beforeEach(async () => {
  mediaState.phone = false;
  mediaState.reduced = false;
  localStorage.clear();
  writeSettingsScrollMode(false);
  writeSettingsFocusMode(false);
  resetTodosV2StateForTest();
  resetRoster();
  resetManagerChoice();
  resetStore();
  resetModulesForTest();
  forgetModuleSwitches();
  setRosterDefault("assistant");
  setRoster({
    default: "assistant",
    managers: [{ id: "assistant", name: "Personal", online: true, builtin: true, since: "2026-12-09T10:00:00Z" }],
  });
  await initI18n("en");
  installMockObservers(1080);
  vi.stubGlobal("isSecureContext", true);

  appShell = document.createElement("div");
  appShell.setAttribute("data-app-shell", "");
  host = document.createElement("div");
  appShell.append(host);
  document.body.append(appShell);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  appShell.remove();
  resetTodosV2StateForTest();
  resetModulesForTest();
  forgetModuleSwitches();
  resetRoster();
  resetManagerChoice();
  resetStore();
  localStorage.clear();
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("TaskAttentionSettingsCard and Settings integration", () => {
  it("reads and saves all six attention preferences through task-attention.ts with validation and 409 conflict refresh", async () => {
    let profile = {
      manager: "work",
      todos_v2: false,
      todos_v2_auto_seen: "all_autonomous",
      todos_v2_pending_review_sla_hours: 24,
      todos_v2_can_wait_sla_hours: 48,
      todos_v2_quiet_hours: "",
      todos_v2_digest_window_minutes: 0,
      todos_v2_fold_children: true,
    };
    const puts: Array<{ manager: string | null; body: Record<string, unknown> }> = [];
    let failConflict = false;

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const method = (init?.method ?? "GET").toUpperCase();
        const managerHeader = new Headers(init?.headers).get(MANAGER_HEADER);
        if (url.endsWith("/api/v1/assistant") && method === "GET") {
          return json(profile);
        }
        if (url.endsWith("/api/v1/assistant") && method === "PUT") {
          const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
          puts.push({ manager: managerHeader, body });
          if (failConflict) {
            failConflict = false;
            profile = { ...profile, todos_v2_digest_window_minutes: 30 };
            return json({ code: "configuration_conflict", error: "Settings changed elsewhere" }, 409);
          }
          profile = { ...profile, ...body };
          return json(profile);
        }
        return json({});
      }),
    );

    await act(async () => {
      root.render(<TaskAttentionSettingsCard manager="work" />);
    });
    await flush();

    // All 6 preference controls render even when legacy todos_v2 flag is false.
    for (const key of [
      "todos_v2_auto_seen",
      "todos_v2_pending_review_sla_hours",
      "todos_v2_can_wait_sla_hours",
      "todos_v2_quiet_hours",
      "todos_v2_digest_window_minutes",
      "todos_v2_fold_children",
    ]) {
      expect(host.querySelector(`[data-todos-v2-pref="${key}"]`), key).not.toBeNull();
    }

    // 1. Auto-seen
    const autoSeenBtn = [...host.querySelectorAll<HTMLButtonElement>('[data-todos-v2-pref="todos_v2_auto_seen"] [role="radio"]')]
      .find((b) => b.textContent === t("settings-labs.todos_v2_auto_seen_subtasks"))!;
    await act(async () => autoSeenBtn.click());
    await flush();
    expect(puts.at(-1)).toEqual({ manager: "work", body: { todos_v2_auto_seen: "subtasks" } });

    // 2. Pending review SLA
    const reviewBtn = [...host.querySelectorAll<HTMLButtonElement>('[data-todos-v2-pref="todos_v2_pending_review_sla_hours"] [role="radio"]')]
      .find((b) => b.textContent === t("settings-labs.todos_v2_hours", { hours: 12 }))!;
    await act(async () => reviewBtn.click());
    await flush();
    expect(puts.at(-1)).toEqual({ manager: "work", body: { todos_v2_pending_review_sla_hours: 12 } });

    // 3. Can-wait SLA
    const canWaitBtn = [...host.querySelectorAll<HTMLButtonElement>('[data-todos-v2-pref="todos_v2_can_wait_sla_hours"] [role="radio"]')]
      .find((b) => b.textContent === t("settings-labs.todos_v2_hours", { hours: 72 }))!;
    await act(async () => canWaitBtn.click());
    await flush();
    expect(puts.at(-1)).toEqual({ manager: "work", body: { todos_v2_can_wait_sla_hours: 72 } });

    // 4. Quiet hours validation & valid save
    const startInput = host.querySelector<HTMLInputElement>('[data-testid="todos-v2-quiet-hours-start"]')!;
    const endInput = host.querySelector<HTMLInputElement>('[data-testid="todos-v2-quiet-hours-end"]')!;
    const saveQuiet = host.querySelector<HTMLButtonElement>('[data-testid="todos-v2-quiet-hours-save"]')!;
    await act(async () => {
      setInputValue(startInput, "23:00");
      setInputValue(endInput, "23:00");
    });
    await act(async () => saveQuiet.click());
    await flush();
    expect(host.querySelector('[data-testid="todos-v2-quiet-hours-error"]')).not.toBeNull();

    await act(async () => setInputValue(endInput, "07:30"));
    await act(async () => saveQuiet.click());
    await flush();
    expect(puts.at(-1)).toEqual({ manager: "work", body: { todos_v2_quiet_hours: "23:00-07:30" } });

    // 5. Digest window 409 conflict refreshes from Manager
    failConflict = true;
    const digest120 = [...host.querySelectorAll<HTMLButtonElement>('[data-todos-v2-pref="todos_v2_digest_window_minutes"] [role="radio"]')]
      .find((b) => b.textContent === t("settings-labs.todos_v2_minutes", { minutes: 120 }))!;
    await act(async () => digest120.click());
    await flush();
    expect(host.querySelector('[role="alert"]')?.textContent).toContain("Settings changed elsewhere");
    expect(
      host.querySelector('[data-todos-v2-pref="todos_v2_digest_window_minutes"] [aria-checked="true"]')?.textContent,
    ).toBe(t("settings-labs.todos_v2_minutes", { minutes: 30 }));

    // 6. Fold subtasks toggle
    const foldSwitch = host.querySelector<HTMLButtonElement>('[data-todos-v2-pref="todos_v2_fold_children"] [role="switch"]')!;
    await act(async () => foldSwitch.click());
    await flush();
    expect(puts.at(-1)).toEqual({ manager: "work", body: { todos_v2_fold_children: false } });
  });

  it("renders module lifecycle and Task Attention settings in Settings while omitting graduated Labs cards", async () => {
    registerModule({
      id: "personal-todos",
      feature: "module.personal-todos",
      title: () => "Personal To-dos",
      description: () => "Personal notes and reminders",
      load: async () => ({}),
    });

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const url = String(input);
        if (url.endsWith("/api/v1/managers")) return json(currentRoster());
        if (url.endsWith("/api/v1/assistant/modules")) {
          return json({
            enabled: ["personal-todos"],
            disabled: [],
            opt_in: ["personal-todos", "task-workspace"],
            loaded: [],
            restart_required: true,
          });
        }
        if (url.endsWith("/api/v1/assistant")) {
          return json({
            manager: "assistant",
            settings_v2: true,
            todos_v2: true,
            tasks_kernel: true,
            todos_v2_auto_seen: "subtasks",
            todos_v2_pending_review_sla_hours: 12,
            todos_v2_can_wait_sla_hours: 24,
            todos_v2_quiet_hours: "22:00-08:00",
            todos_v2_digest_window_minutes: 60,
            todos_v2_fold_children: true,
          });
        }
        if (url.endsWith("/api/v1/assistant/tasks")) return json({ tasks: [] });
        return json({});
      }),
    );

    act(() => patchAssistant({ manager: "assistant", tasks_kernel: true }));

    history.replaceState(null, "", "/settings?tab=integrations&integration=builtin_module%3Apersonal-todos");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await flush(12);
    await act(async () => vi.dynamicImportSettled());
    const detail = await vi.waitFor(() => {
      const pane = host.querySelector('[data-integration-detail="personal-todos"]');
      expect(pane).not.toBeNull();
      return pane;
    });
    expect(detail?.querySelector("[data-module-restart-banner]")?.getAttribute("data-restart-required")).toBe("true");
    expect(detail?.querySelector('[data-browser-display-preference="personal-todos"]')).not.toBeNull();

    // 2. Settings v2 › Automation renders formal TaskAttentionSettingsCard with all 6 controls.
    const automationNav = host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="automation"]')!;
    await act(async () => automationNav.click());
    await flush(12);
    expect(host.querySelector('[data-settings-group="task-attention"]')).not.toBeNull();
    expect(host.querySelectorAll('[data-task-attention-settings] [data-todos-v2-pref]')).toHaveLength(6);

    // 3. Settings v2 › Labs omits graduated todos_v2 and tasks_kernel cards while keeping active trials.
    const labsNav = host.querySelector<HTMLButtonElement>('[data-settings-v2-tab="labs"]')!;
    await act(async () => labsNav.click());
    await flush(12);
    expect(host.querySelector('[data-settings-row="configuration-assistant-todos-v2-todos_v2"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="configuration-assistant-tasks-kernel-tasks_kernel"]')).toBeNull();
    expect(host.querySelector('[data-settings-row="configuration-assistant-timeline-highlights-timeline_highlights"]')).not.toBeNull();
  });
});
