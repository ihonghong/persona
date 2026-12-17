// @vitest-environment jsdom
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

import { initI18n } from "../../../i18n";
import { InboxAutomationPage, type InboxAutomationApi } from "./InboxAutomationPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
import type { AuditEntry, InboxAutomationConfig } from "./types";

beforeAll(async () => {
  await initI18n("zh-Hans");
});

const config: InboxAutomationConfig = {
  enabled: true,
  sources: [
    {
      id: "ci-poll", name: "CI 轮询", enabled: true, command: "/usr/local/bin/poll",
      args: ["--repo", "nwverse/persona"], interval_seconds: 300, timeout_seconds: 30,
      format: "jsonl", tier: "action", tags: [{ key: "repo", value: "nwverse/persona" }],
    },
  ],
  scripts: [
    { id: "rerun", name: "重跑", enabled: true, path: "/home/me/run.py", args: [], timeout_seconds: 25 },
  ],
  rules: [
    { id: "r1", name: "规则一", source: "command", tag: "repo", value: "nwverse/persona", script_id: "rerun" },
  ],
};

const audit: AuditEntry[] = [
  { id: "a1", at: "2026-12-17T09:24:11Z", kind: "script_run", ref_id: "rerun", ok: true, verdict: "done", duration_ms: 142 },
  { id: "a2", at: "2026-12-17T09:08:52Z", kind: "script_run", ref_id: "rerun", ok: false, verdict: "escalate", timed_out: true, duration_ms: 15000 },
];

function api(overrides: Partial<InboxAutomationApi> = {}): InboxAutomationApi {
  return {
    load: vi.fn(async () => ({ config, audit, available: true })),
    submit: vi.fn(async () => "applied" as const),
    ...overrides,
  };
}

let container: HTMLDivElement;
let root: Root;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
});

async function renderPage(ui: React.ReactElement) {
  await act(async () => {
    root.render(<Suspense fallback={null}>{ui}</Suspense>);
  });
  await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
}

const click = (el: Element | undefined | null) => act(() => { (el as HTMLElement | undefined)?.click(); });
const text = () => document.body.textContent ?? "";

describe("InboxAutomationPage", () => {
  it("renders master, four tabs and loaded counts", async () => {
    await renderPage(<InboxAutomationPage api={api()} />);
    expect(text()).toContain("规则一");
    for (const label of ["触发规则", "命令来源", "脚本白名单", "执行审计"]) {
      expect(container.querySelector(`[role="tab"]`) !== null).toBe(true);
      expect(text()).toContain(label);
    }
  });

  it("shows unsupported state for an older server", async () => {
    await renderPage(<InboxAutomationPage api={api({ load: vi.fn(async () => ({ config, audit: [], available: false })) })} />);
    expect(text()).toContain("尚未提供收件箱脚本自动化接口");
  });

  it("blocks an invalid relative path in the source editor", async () => {
    await renderPage(<InboxAutomationPage api={api()} initialTab="sources" />);
    expect(text()).toContain("CI 轮询");
    const add = [...document.querySelectorAll("button")].find((b) => /登记命令来源/.test(b.textContent ?? ""));
    click(add);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const input = document.querySelector("#src-cmd") as HTMLInputElement;
    expect(input).not.toBeNull();
    await act(async () => {
      const setter = Object.getOwnPropertyDescriptor(Object.getPrototypeOf(input), "value")!.set!;
      setter.call(input, "./relative.sh");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const save = [...document.querySelectorAll("button")].find((b) => /加入待审批草稿/.test(b.textContent ?? ""));
    click(save);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    expect(text()).toContain("必须填写本机绝对路径");
  });

  it("blocks removing a script referenced by a rule", async () => {
    await renderPage(<InboxAutomationPage api={api()} initialTab="scripts" />);
    expect(text()).toContain("重跑");
    const remove = [...document.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "移除")[0];
    click(remove);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    expect(container.querySelector('[role="alert"]')?.textContent).toContain("规则一");
  });

  it("filters audit to errors and exposes the timeout verdict", async () => {
    await renderPage(<InboxAutomationPage api={api()} initialTab="audit" />);
    expect(text()).toContain("done · 自动归档");
    const errorFilter = [...document.querySelectorAll("button")].find((b) => /异常\/超时/.test(b.textContent ?? ""));
    click(errorFilter);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    expect(text()).toContain("超时 → escalate");
    expect(text()).not.toContain("done · 自动归档");
  });
});
