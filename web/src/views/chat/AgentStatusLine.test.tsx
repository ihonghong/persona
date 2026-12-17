// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import * as api from "../../lib/api";
import { openFirstScreenGate } from "../../lib/first-screen-gate";
import { clearRateHistories, emptyRateHistory, saveRateHistory } from "../../lib/token-rate";
import { StandaloneLayout } from "./composer-layout/host";
import { RefinedAgentStatusLine } from "./RefinedAgentStatusLine";
import type { Session } from "../../lib/types";
import type { UsageAccount } from "../../lib/usage-windows";
import { AgentStatusLine, gitPanelCwd, sessionQuota, workingLocation } from "./AgentStatusLine";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const session: Session = { machine_id: "m", session_id: "s", title: "Example", cwd: "/work/topic/src", status: "idle", agent: "codex" };
const now = Date.parse("2026-11-16T16:00:00Z");
const quota: UsageAccount = {
  id: "codex", provider: "codex", name: "Codex", sampled_at: new Date(now).toISOString(),
  windows: [
    { label: "5h", window_minutes: 300, used_percent: 4 },
    { label: "7d", window_minutes: 10080, used_percent: 33, model: "example" },
  ],
};

describe("Agent status line", () => {
  it("uses the latest turn average until a generation sample arrives for this session", () => {
    const host = document.createElement("div");
    const root = createRoot(host);
    try {
      act(() => root.render(<StandaloneLayout scene="agent"><RefinedAgentStatusLine session={session} items={[
        { id: "user", seq: 1, role: "user", kind: "text", ts: "2026-01-01T10:00:00Z", text: "Prompt" },
        { id: "answer", seq: 2, role: "assistant", kind: "text", ts: "2026-01-01T10:00:10Z", text: "Answer", usage: [{ out: 272 }] },
      ]} /></StandaloneLayout>));
      const sample = { ...emptyRateHistory(), samples: [{ durationMs: 2000, rate: 32.8 }], latestRate: 32.8 };
      act(() => saveRateHistory("m/other", sample));
      expect(host.querySelector('[data-speed-source="turn"]')?.textContent).toContain("27.2");
      act(() => saveRateHistory("m/s", sample));
      expect(host.querySelector('[data-speed-source="stream"]')?.textContent).toContain("32.8");
    } finally {
      act(() => root.unmount());
      clearRateHistories();
    }
  });

  it.each(["prop", "session"])("skips the usage subscription for an Assistant identified by its %s", async (kind) => {
    openFirstScreenGate();
    const read = vi.spyOn(api, "api").mockResolvedValue({ accounts: [{ ...quota, sampled_at: new Date().toISOString() }] });
    vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
    const host = document.createElement("div");
    const root = createRoot(host);
    try {
      await act(async () => root.render(
        <AgentStatusLine session={{ ...session, assistant: kind === "session" }} assistant={kind === "prop"} />,
      ));
      expect(read).not.toHaveBeenCalled();

      await act(async () => root.render(<AgentStatusLine session={session} />));
      expect(read).toHaveBeenCalledExactlyOnceWith("/usage/windows");
      expect(host.textContent).toContain("5h 4%");
    } finally {
      act(() => root.unmount());
      vi.restoreAllMocks();
    }
  });

  it("uses the repository name and a folder relative to the linked worktree", () => {
    const linked = { ...session, repo_root: "/work/project", worktree: "/work/topic", branch: "topic" };
    expect(workingLocation(linked)).toEqual({ name: "project", subfolder: "src", branch: "topic", folder: "/work/topic/src" });
    expect(renderToStaticMarkup(<AgentStatusLine session={linked} />)).toContain("project");
    expect(workingLocation({ ...linked, cwd: "/work/topic-other/src" })?.subfolder).toBe("");
  });

  it("uses the physical directory where available and shows only the folder outside git", () => {
    expect(workingLocation({ ...session, cwd: "/alias", workspace_cwd: "/work/topic/src", repo_root: "/work/topic" })?.subfolder).toBe("src");
    expect(workingLocation(session)).toEqual({ name: "src", subfolder: "", branch: "", folder: "/work/topic/src" });
    expect(renderToStaticMarkup(<AgentStatusLine session={{ ...session, cwd: "" }} />)).toBe("");
  });

  // #26986: after the agent cd's into a linked worktree, the branch line follows current_branch while the repo/folder
  // identity stays anchored to the start place; older nodes (no current_* fields) keep the start branch.
  it("shows the current worktree branch but keeps the start repo identity (#26986)", () => {
    const moved = {
      ...session,
      cwd: "/work/project",
      repo_root: "/work/project",
      worktree: "/work/project",
      branch: "main",
      current_cwd: "/work/project/.worktrees/feat",
      current_worktree: "/work/project/.worktrees/feat",
      current_branch: "me/feat",
    };
    expect(workingLocation(moved)).toMatchObject({ name: "project", branch: "me/feat" });
    expect(gitPanelCwd(moved)).toBe("/work/project/.worktrees/feat");

    const html = renderToStaticMarkup(<AgentStatusLine session={moved} />);
    expect(html).toContain("me/feat");
    expect(html).not.toContain(">main<");

    // No current fields: exact legacy behavior.
    const start = { ...session, repo_root: "/work/project", worktree: "/work/project", branch: "main" };
    expect(workingLocation(start)?.branch).toBe("main");
    expect(gitPanelCwd(start)).toBe("/work/topic/src");

    // A current branch without a current cwd still drives the label; the panel falls back to the start cwd.
    const branchOnly = { ...start, current_branch: "hotfix" };
    expect(workingLocation(branchOnly)?.branch).toBe("hotfix");
    expect(gitPanelCwd(branchOnly)).toBe("/work/topic/src");
  });

  it("does not fall back to the start branch for a detached current worktree (#26986)", () => {
    const detached = {
      ...session,
      repo_root: "/work/project",
      worktree: "/work/project",
      branch: "main",
      current_cwd: "/work/project/.worktrees/detached",
      current_worktree: "/work/project/.worktrees/detached",
      // current_branch absent: HEAD is detached there.
    };
    expect(workingLocation(detached)?.branch).toBe("");
  });

  it("uses a single unambiguous live subscription for the session's engine", () => {
    const claude = { ...quota, id: "claude", provider: "claude" };
    expect(sessionQuota([quota, claude], session, now)?.windows.map((window) => window.label)).toEqual(["5h"]);
    expect(sessionQuota([quota, { ...quota, id: "other" }], session, now)).toBeNull();
    expect(sessionQuota([claude], session, now)).toBeNull();
    expect(sessionQuota([{ ...quota, stale: true }], session, now)).toBeNull();
  });

  it("shows agy context before items load, with a progress bar only for a known window", () => {
    const agy = { ...session, cwd: "", agent: "agy", model: "gemini-3.8-flash-high", context_tokens: 32_768 };
    const known = renderToStaticMarkup(<AgentStatusLine session={{ ...agy, context_window: 131_072 }} />);
    expect(known).toContain('role="progressbar"');
    expect(known).toContain('aria-valuenow="25"');
    expect(known).toContain(t("context.meter_share", { tokens: "32.8K", percent: 25 }));
    const unknown = renderToStaticMarkup(<AgentStatusLine session={{ ...agy, model: "custom", context_window: 0 }} />);
    expect(unknown).toContain(t("context.current_tokens", { tokens: "32.8K" }));
    expect(unknown).not.toMatch(/progressbar|%/);
  });

  it("shows ContextMeter in Assistant chats without folder/repo when context or item usage is known", () => {
    const asst: Session = { ...session, assistant: true, context_tokens: 40_000, context_window: 200_000 };
    const html = renderToStaticMarkup(<AgentStatusLine session={asst} assistant />);
    expect(html).toContain("data-composer-usage");
    expect(html).toContain('aria-valuenow="20"');
    expect(html).not.toContain("data-composer-source");

    const usageOnly = renderToStaticMarkup(
      <AgentStatusLine
        session={{ ...session, assistant: true }}
        assistant
        items={[{ id: "a1", seq: 1, role: "assistant", kind: "text", usage: [{ in: 1200, out: 800 }] }]}
      />,
    );
    expect(usageOnly).toContain("2K tok");

    expect(renderToStaticMarkup(<AgentStatusLine session={{ ...session, assistant: true }} assistant />)).toBe("");
  });
});
