// @vitest-environment jsdom
import { composerModes, mockComposerPlacements } from "../../test/composer-placements";
import { act, type ComponentProps } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { clearResume } from "../../lib/agent-resume";
import { onOpenNewAgent, type NewAgentPreset } from "../../lib/new-agent";
import { applyCompleteSessions, refreshTodos, reset } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import type { Session } from "../../lib/types";
import { ChatView } from "./ChatView";

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof IntersectionObserver;
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const source: Session = {
  machine_id: "workstation", session_id: "source", title: "Review checkout flow", cwd: "/projects/shop",
  host: "orca", launcher: "claude-team", agent: "claude", status: "offline",
  capabilities: { read: true, send: false, terminal: false }, read_only_reason: "The terminal is no longer available.",
};
const machine = { id: source.machine_id, name: "Workstation", online: true, engine_hosts: ["orca"] };
const todo = { id: "checkout", title: "Improve checkout" };
const at = "2026-11-28T08:00:00Z";
const linkedAgent = { machine_id: source.machine_id, session_id: source.session_id, linked_at: at };
const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

let host: HTMLElement;
let root: Root;
let todos: Todo[];
let online: boolean;
let resumeResponse: Promise<Response>;
let fetcher: ReturnType<typeof vi.fn<(url: string, options?: RequestInit) => Promise<Response>>>;
const line = () => host.querySelector<HTMLElement>("[data-readonly-agent-line]");
const button = (label: string) => [...(line()?.querySelectorAll("button") ?? [])].find((b) => b.textContent === t(label));
const open = async (session: Session, props: Partial<ComponentProps<typeof ChatView>> = {}) => {
  await act(async () => {
    applyCompleteSessions([session], [], { machines: [{ ...machine, online }] });
    root.render(<ChatView mid={session.machine_id} sid={session.session_id} inPage {...props} />);
  });
  await act(async () => { await vi.dynamicImportSettled(); });
};

beforeEach(() => {
  todos = [];
  online = true;
  resumeResponse = Promise.resolve(json({ session: source }));
  fetcher = vi.fn(async (url: string, options?: RequestInit) => {
    if (url.endsWith("/sessions") && options?.method === "POST") return resumeResponse;
    if (new URL(url, "http://localhost").pathname.endsWith("/todos")) return json({ todos });
    if (url.includes("/items")) return json({ items: [{ id: "message", seq: 1, role: "assistant", kind: "text", text: "Checked the flow.", ts: at }] });
    return json({});
  });
  vi.stubGlobal("fetch", fetcher);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  clearResume(source.machine_id, source.session_id);
  vi.unstubAllGlobals();
});

it.each(composerModes)("carries the current to-do into New Agent (%s)", async (mode) => {
  mockComposerPlacements(mode);
  const opened = vi.fn<(preset: NewAgentPreset) => void>();
  const off = onOpenNewAgent(opened);
  try {
    await open({ ...source, todo });
    expect(line()?.textContent).toContain(source.read_only_reason);
    expect(line()?.closest("[data-chat-dock]")).not.toBeNull();
    expect(host.querySelector("textarea")).toBeNull();
    expect(button("chat-closed.resume")).toBeUndefined();
    act(() => button("chat-readonly-agent.start_new")!.click());
    expect(opened).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({
      machineId: source.machine_id, cwd: source.cwd, host: source.host, launcher: source.launcher,
      continuation: { todo },
      forwards: [expect.objectContaining({ kind: "context", title: source.title, url: "persona://session/workstation/source" })],
    }));
    expect(fetcher.mock.calls.some(([url, options]) => url.endsWith("/sessions") && options?.method === "POST")).toBe(false);
  } finally { off(); }
});

it("uses an active membership on the same computer as a fallback, without using conversation-origin or released links", async () => {
  const other = { created_at: at, updated_at: at, title: "Another to-do" };
  todos = [
    { ...other, id: "origin", origin: source.session_id },
    { ...other, id: "other-machine", agents: [{ ...linkedAgent, machine_id: "elsewhere" }] },
    { ...other, id: "released", agents: [{ ...linkedAgent, released_at: at }] },
    { ...other, ...todo, agents: [linkedAgent] },
  ];
  await act(async () => refreshTodos());
  const opened = vi.fn<(preset: NewAgentPreset) => void>();
  const off = onOpenNewAgent(opened);
  try {
    await open(source);
    act(() => button("chat-readonly-agent.start_new")!.click());
    expect(opened.mock.lastCall?.[0].continuation?.todo).toEqual(todo);
    await open({ ...source, completed_todo: todo });
    act(() => button("chat-readonly-agent.start_new")!.click());
    expect(opened.mock.lastCall?.[0].continuation?.todo).toBeUndefined();
  } finally { off(); }
});

it.each(composerModes)("can request a fresh chat and retry an unconfirmed start (%s)", async (mode) => {
  mockComposerPlacements(mode);
  await open({ ...source, status: "idle", state: "idle", read_only_reason: undefined,
    capabilities: { read: true, send: true }, context_restart_recommended: true });
  const continueChat = () => [...host.querySelectorAll<HTMLButtonElement>("[data-context-restart-notice] button")]
    .find((b) => b.textContent === t("chat-contextrestart.continue"));
  await act(async () => continueChat()!.click());
  expect(fetcher).toHaveBeenCalledWith(expect.stringMatching(/\/continue-in-new-chat$/), expect.objectContaining({ method: "POST" }));
  expect(continueChat()?.disabled).toBe(false);
});

const resumable = { ...source, capabilities: { read: true, terminal: true } };

it.each(composerModes)("keeps Terminal and Resume when stopped while respecting hidden setup controls (%s)", async (mode) => {
  mockComposerPlacements(mode);
  await open({ ...resumable, permission_mode: "default" });
  const stopped = host.querySelector("[data-stopped-agent]")!;
  expect(Boolean(stopped.querySelector("[data-stopped-modes]"))).toBe(mode !== "hidden");
  const buttons = [...stopped.querySelectorAll("button")];
  for (const key of ["lib-terminals.terminal", "chat-closed.resume"]) {
    expect(buttons.find((b) => b.textContent === t(key))?.disabled).toBe(false);
  }
});

it.each(composerModes)("keeps recovery usable after a failed resume without a terminal (%s)", async (mode) => {
  mockComposerPlacements(mode);
  let rejectResume!: (response: Response) => void;
  resumeResponse = new Promise((resolve) => { rejectResume = resolve; });
  await open(resumable, { terminalAvailable: false });
  act(() => button("chat-closed.resume")!.click());
  expect(button("chat-closed.resume")?.getAttribute("aria-busy")).toBe("true");
  expect(line()?.querySelector('[role="status"]')?.textContent).toContain(t("chat-readonly-agent.resuming"));
  expect(button("chat-readonly-agent.start_new")?.disabled).toBe(true);
  const start = fetcher.mock.calls.find(([url, options]) => url.endsWith("/sessions") && options?.method === "POST");
  expect(JSON.parse(String(start?.[1]?.body))).toEqual({ machine_id: source.machine_id, resume_session_id: source.session_id });
  await act(async () => rejectResume(json({ code: "node_unreachable", error: "Offline", delivered: "none" }, 503)));
  expect(line()?.querySelector('[role="alert"]')?.textContent).toBe(t("chat-closed.resume_failed", { error: t("lib-api.computer_offline") }));
  expect(button("chat-closed.resume")?.disabled).toBe(false);
  expect(button("chat-readonly-agent.start_new")?.disabled).toBe(false);
});

it.each(composerModes)("keeps the new-Agent entry usable when the original computer is offline (%s)", async (mode) => {
  mockComposerPlacements(mode);
  online = false;
  await open(resumable, { terminalAvailable: false });
  expect(line()?.textContent).toContain(t("chat-readonly-agent.computer_offline"));
  expect(button("chat-closed.resume")).toBeUndefined();
  expect(button("chat-readonly-agent.start_new")?.disabled).toBe(false);
});

it.each([
  ["read-only", false, true, "chat-takeover.takeover"],
  ["fork-only", false, false, "chat-claude-takeover.fork"],
  ["writable", true, true, "chat-takeover.takeover"],
] as const)("keeps the %s Claude session on its takeover route", async (_label, send, canResume, action) => {
  await open({ ...source, source_kind: "claude_cli", can_fork: true,
    capabilities: { read: true, send, claude_takeover: { can_resume: canResume, running: false } },
  }, { terminalAvailable: false });
  await vi.waitFor(async () => {
    await act(async () => { await vi.dynamicImportSettled(); });
    const footer = host.querySelector("[data-claude-takeover-line]");
    expect([...footer?.querySelectorAll("button") ?? []].map((button) => button.textContent)).toContain(t(action));
  });
  expect(line()).toBeNull();
  expect(Boolean(host.querySelector("textarea"))).toBe(send);
});

it.each([
  ["writable", { capabilities: { read: true, send: true } }, "textarea"],
  ["stopped with a terminal view", resumable, "[data-stopped-agent]"],
  ["Codex takeover", { agent: "codex", capabilities: { read: true, takeover: { can_resume: true, running: false } } }, "[data-codex-readonly-line]"],
  ["child", { is_subagent: true, parent_session_id: "parent" }, "[data-subagent-readonly-line]"],
  ["Assistant", { assistant: true }, "textarea"],
  ["guest", { guest: true }, "textarea"],
] satisfies [string, Partial<Session>, string][])("keeps the existing footer for %s", async (_label, patch, selector) => {
  await open({ ...source, ...patch });
  expect(host.querySelector(selector)).not.toBeNull();
  expect(line()).toBeNull();
});
