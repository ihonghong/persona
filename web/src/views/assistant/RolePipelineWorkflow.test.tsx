// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { getState } from "../../lib/store";
import { TODO_STATUS_INFO } from "../../lib/todos";
import { collaborationRoleSlug, rolePipelineStageID } from "../../lib/task-core-wire";
import type { RolePipeline } from "../../lib/role-pipeline";
import { t } from "../../i18n";
import RolePipelineRail from "./RolePipelineRail";
import type { TaskWorkflow } from "./RolePipelineWorkflow";

const read = vi.hoisted(() => vi.fn());
vi.mock("../../lib/role-pipeline", async (original) => ({
  ...await original<typeof import("../../lib/role-pipeline")>(),
  readRolePipeline: read,
  readCollaborationRoles: async () => [],
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement;
let root: Root;
const at = "2026-12-01T08:00:00Z";
const agent = { machine_id: "desk", session_id: "review", linked_at: at, title: "Review" };
const pipeline: RolePipeline = {
  todo_id: "task", state: "running", created_at: at, updated_at: at, current: 1,
  rework_rounds: 0, max_rework_rounds: 1,
  stages: [
    { id: "one", role: "@writer", kind: "implement", contract: { commit: true } },
    { id: "two", role: "@review", kind: "review", contract: { verdict: true }, parallel_roles: ["@qa", "@review"],
      verify_seats: [
        { role: "@qa", state: "passed", summary: "Checks passed" },
        { role: "@review", state: "changes", summary: "Wrong selection", findings: ["Selection resets on page two."],
          machine_id: agent.machine_id, session_id: agent.session_id },
      ] },
  ],
  attempts: [
    { stage_index: 0, role: "@writer", kind: "done", round: 1, accepted: true, head: "abcdef0123456789", at },
    { stage_index: 1, role: "@qa", kind: "done", round: 1, accepted: true, verdict: "pass", at },
    { stage_index: 1, role: "@review", kind: "done", round: 1, accepted: true, verdict: "changes", at },
  ],
};

function taskView(p: RolePipeline): TaskWorkflow {
  return {
    userCheck: false,
    summary: {
      state: p.state, current: p.current, total: 2, updated_at: p.updated_at, rework_rounds: p.rework_rounds, max_rework_rounds: p.max_rework_rounds,
      stages: p.stages.map((s, i) => ({ id: rolePipelineStageID(s.id), role: collaborationRoleSlug(s.role), kind: s.kind,
        done: i < p.current, current: i === p.current,
        verify_seats: s.verify_seats?.map((seat) => ({ role: collaborationRoleSlug(seat.role), state: seat.state })) })),
    },
    linkedAgents: { historyAgents: [{ agent, pillLabel: "Ended" }], activeAgents: [] },
    EvidenceText: ({ text, session }) => <span data-source={session?.title}>{text}</span>,
  };
}

beforeEach(() => {
  read.mockReset();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  Object.assign(getState(), { assistant: { collaboration_roles: true }, todos: [], sessions: {} });
});
afterEach(() => { act(() => root.unmount()); host.remove(); });

const stage = (i: number) => host.querySelector<HTMLButtonElement>(`[data-workflow-stage="${i}"]`)!;
const seat = (role: string) => host.querySelector<HTMLButtonElement>(`[data-workflow-seat="${role}"]`)!;
const detail = () => host.querySelector("[data-workflow-detail]");
const render = async (p = pipeline, workflow = taskView(p)) => {
  read.mockResolvedValue(p);
  await act(async () => root.render(<RolePipelineRail todoId={p.todo_id} workflow={workflow} />));
};

it("only counts projected stages and keeps an ended session separate from its changes verdict", async () => {
  await render();
  expect(host.querySelector("[data-workflow-summary]")?.textContent).toContain(t("role-pipeline.stage_progress", { done: 1, total: 2 }));
  expect(stage(0).textContent).toContain(t("role-pipeline.state_completed"));
  expect(stage(1).textContent).not.toContain(t("role-pipeline.state_completed"));
  expect(detail()?.textContent).toContain("Selection resets");
  act(() => seat("@review").click());
  expect(seat("@review").getAttribute("aria-expanded")).toBe("true");
  expect(detail()?.textContent).toContain(t("role-pipeline.seat_state_changes"));
  expect(detail()?.textContent).toContain("Ended");
  expect(detail()?.querySelector("[data-source]")?.getAttribute("data-source")).toBe("Review");
  act(() => seat("@qa").click());
  expect(detail()?.textContent).not.toContain("Selection resets");
  expect(detail()?.querySelector("[data-source]")).toBeNull();
  act(() => seat("@qa").click());
  expect(detail()).toBeNull();
  expect(read).toHaveBeenCalledTimes(1);
});

it("never guesses completion from a stale task summary or a session from another machine", async () => {
  const view = taskView(pipeline);
  view.summary.updated_at = "2026-11-01T00:00:00Z";
  view.linkedAgents.historyAgents[0].agent = { ...agent, machine_id: "other" };
  await render(pipeline, view);
  expect(host.querySelector("[data-workflow-summary]")?.textContent).not.toContain("1/2");
  expect(stage(0).textContent).not.toContain(t("role-pipeline.state_completed"));
  act(() => seat("@review").click());
  expect(detail()?.querySelector("[data-source]")).toBeNull();
});

it("labels rejected evidence before its claimed verdict, even if that verdict says pass", async () => {
  const p = { ...pipeline, current: 0, attempts: [
    { stage_index: 0, kind: "done", round: 1, role: "@writer", verdict: "pass", accepted: false, reason: "Missing commit", at },
  ] };
  const view = taskView(p);
  view.summary.stages[0].done = false;
  await render(p, view);
  expect(detail()?.textContent).toContain("Missing commit");
  expect(detail()?.textContent).toContain(t("role-pipeline.receipt_refused"));
  expect(detail()?.textContent).not.toContain(t("role-pipeline.receipt_pass"));
});

it("shows pending review without asking for a human response until the task requests one", async () => {
  const p: RolePipeline = { ...pipeline, state: "pending_review" };
  const view = taskView(p);
  await render(p, view);
  const status = () => host.querySelector("[data-role-pipeline-state]")?.textContent;
  expect(status()).toBe(t("role-pipeline.state_pending_review"));
  await render(p, { ...view, userCheck: true });
  expect(status()).toBe(t("role-pipeline.awaiting_agent"));
});

it("keeps the whole task workflow absent and makes no read with Labs off", async () => {
  Object.assign(getState(), { assistant: { collaboration_roles: false } });
  await render();
  expect(host.textContent).toBe("");
  expect(read).not.toHaveBeenCalled();
});

it("refreshes a settled pipeline on approval from the task detail even when the chat store is stale", async () => {
  const pending: RolePipeline = { ...pipeline, state: "pending_review" };
  Object.assign(getState(), { todos: [{ id: pending.todo_id, title: "Review" }] });
  await render(pending);
  expect(host.querySelector("[data-role-pipeline-state]")?.textContent).toContain(t("role-pipeline.state_pending_review"));
  act(() => stage(0).click());
  const completed: RolePipeline = { ...pending, state: "completed" };
  await render(completed);
  await render(completed);
  expect(read).toHaveBeenCalledTimes(2);
  expect(stage(0).getAttribute("aria-expanded")).toBe("true");
  expect(host.querySelector("[data-role-pipeline-state]")?.textContent).toBe(t("role-pipeline.state_completed"));
});

it("refreshes a settled workflow when the summary changes within the same state, keeping focus", async () => {
  const pending: RolePipeline = { ...pipeline, state: "pending_review", revision: 6 };
  await render(pending);
  act(() => { stage(0).click(); stage(0).focus(); });
  const updated: RolePipeline = { ...pending, revision: 7, updated_at: "2026-12-01T08:03:00Z",
    attempts: [{ ...pending.attempts![0], summary: "New evidence" }] };
  await render(updated);
  await render(updated);
  expect(read).toHaveBeenCalledTimes(2);
  expect(document.activeElement).toBe(stage(0));
  expect(detail()?.textContent).toContain("New evidence");
  // A subsequent GET can itself return an older revision.
  await render(pending);
  expect(read).toHaveBeenCalledTimes(3);
  expect(detail()?.textContent).toContain("New evidence");
});

it("ignores a superseded response even if the transport ignores abort and has no revision", async () => {
  let resolve!: (p: RolePipeline) => void;
  read.mockReturnValueOnce(new Promise<RolePipeline>((done) => { resolve = done; }));
  await render();
  const changed: RolePipeline = { ...pipeline, stages: [pipeline.stages[0],
    { ...pipeline.stages[1], verify_seats: [
      { role: "@qa", state: "running" }, { role: "@review", state: "pending" },
    ] }] };
  await render(changed);
  expect(read).toHaveBeenCalledTimes(2);
  expect(read.mock.calls[0][2].aborted).toBe(true);
  await act(async () => resolve(pipeline));
  expect(seat("@qa").textContent).toContain(t("role-pipeline.seat_state_running"));
  expect(detail()?.textContent).not.toContain("Selection resets");
});

it("keeps the last review in history while a new ordinary review of a new commit is running", async () => {
  const a = "a".repeat(40), b = "b".repeat(40);
  const p: RolePipeline = {
    ...pipeline, rework_rounds: 1,
    reworks: [{ from_stage: 1, to_stage: 0, round: 1, head: a, findings: ["Old finding"], at }],
    stages: [pipeline.stages[0], { ...pipeline.stages[1], parallel_roles: undefined, verify_seats: undefined }],
    stage_heads: [b, a],
    stage_sessions: [{ stage_index: 1, machine_id: agent.machine_id, session_id: agent.session_id }],
    attempts: [
      { ...pipeline.attempts![2], head: a, findings: ["Old finding"] },
      { ...pipeline.attempts![0], head: b, round: 2 },
    ],
  };
  const view = taskView(p);
  // Older managers can retain the accepted changes receipt's done flag.
  view.summary.stages[1].done = true;
  await render(p, view);
  expect(host.querySelector("[data-workflow-summary]")?.textContent).not.toContain("2/2");
  expect(detail()?.textContent).toContain(t("role-pipeline.no_receipt"));
  expect(detail()?.textContent).not.toContain(a);
  expect(detail()?.textContent).not.toContain("Old finding");
  expect(detail()?.querySelector("[data-source]")).toBeNull();
  act(() => detail()?.querySelector<HTMLButtonElement>("button")?.click());
  expect(detail()?.querySelector('[data-workflow-round="1"]')?.textContent).toContain("Old finding");
  act(() => stage(0).click());
  expect(detail()?.querySelector('[data-workflow-round="2"]')?.textContent).toContain(b);
});

it("does not relabel the previous role's receipt after a hot swap", async () => {
  const p: RolePipeline = { ...pipeline, current: 0,
    stages: [{ ...pipeline.stages[0], role: "@replacement" }, pipeline.stages[1]] };
  await render(p);
  expect(detail()?.textContent).toContain("@replacement");
  expect(detail()?.textContent).toContain(t("role-pipeline.no_receipt"));
  expect(detail()?.textContent).not.toContain("@writer");
  act(() => detail()?.querySelector<HTMLButtonElement>("button")?.click());
  expect(detail()?.querySelector("[data-workflow-receipt]")?.textContent).toContain("@writer");
});

it("never calls a cancelled retry complete just because an earlier receipt was accepted", async () => {
  const p: RolePipeline = { ...pipeline, state: "cancelled", rework_rounds: 1, current: 0 };
  const view = taskView(p);
  Object.assign(view.summary.stages[0], { done: true, current: false });
  await render(p, view);
  expect(stage(0).textContent).toContain(t("role-pipeline.state_cancelled"));
  expect(host.querySelector("[data-workflow-summary]")?.textContent).not.toContain("1/2");
});

it("withholds progress for a partial or mixed-commit seat group", async () => {
  const seats = pipeline.stages[1].verify_seats!;
  const p: RolePipeline = { ...pipeline, stages: [pipeline.stages[0], { ...pipeline.stages[1],
    parallel_roles: ["@qa", "@review", "@keys"], verify_seats: seats.map((s) => ({ ...s, head: "a".repeat(40) })) }] };
  await render(p);
  expect(host.querySelector("[data-workflow-group-progress]")).toBeNull();
  await render({ ...p, stages: [p.stages[0], { ...p.stages[1], verify_seats: [
    ...p.stages[1].verify_seats!, { role: "@keys", head: "b".repeat(40), state: "failed" },
  ] }] });
  expect(host.querySelector("[data-workflow-group-progress]")).toBeNull();
});

it("labels neutral implementation findings as evidence and never as failure", async () => {
  const p = { ...pipeline, attempts: [{ ...pipeline.attempts![0], findings: ["go test ./..."] }] };
  await render(p);
  act(() => stage(0).click());
  expect(detail()?.textContent).toContain("go test ./...");
  expect(detail()?.textContent).toContain(t("role-pipeline.evidence"));
  expect(detail()?.textContent).not.toContain(t("role-pipeline.finding_label"));
});

it("preserves uncertain delivery without offering to send again or guessing a terminal session", async () => {
  const p = { ...pipeline, current: 0, personal_turn: { id: "unconfirmed" }, attempts: [],
    stages: [{ ...pipeline.stages[0], personal_agent: { account_id: "sample", name: "Research" } }, pipeline.stages[1]],
    stage_sessions: [{ stage_index: 0, machine_id: agent.machine_id, session_id: agent.session_id }] };
  const view = taskView(p);
  view.summary.stages[0].done = false;
  await render(p, view);
  expect(detail()?.textContent).toContain(t("role-pipeline.delivery_unconfirmed"));
  expect(detail()?.querySelector("[data-source]")).toBeNull();
  expect(host.querySelector("[data-personal-stage] button")).toBeNull();
});

it("counts only the current seats, keeping earlier changes and timeouts with their recorded commit", async () => {
  const a = "a".repeat(40), b = "b".repeat(40);
  const findings = ["Selection resets on page two.", "Export includes hidden rows."];
  const checks = { ...pipeline.stages[1], parallel_roles: ["@qa", "@review", "@keys"] };
  const first: RolePipeline = {
    ...pipeline, state: "needs_user",
    stages: [pipeline.stages[0], { ...checks, verify_seats: [
      { role: "@qa", head: a, state: "passed" },
      { role: "@review", head: a, state: "changes", findings },
      { role: "@keys", head: a, state: "failed", summary: "Timed out" },
    ] }],
    attempts: [
      { stage_index: 1, role: "@qa", kind: "done", round: 1, accepted: true, head: a, verdict: "pass", at },
      { stage_index: 1, role: "@review", kind: "done", round: 1, accepted: true, head: a, verdict: "changes", findings, at },
    ],
  };
  await render(first);
  const progress = () => host.querySelector("[data-workflow-group-progress]")?.textContent;
  expect(progress()).toBe(t("role-pipeline.group_finished", { ended: 3, total: 3 }));
  expect(stage(1).textContent).not.toContain(t("role-pipeline.state_completed"));
  expect(detail()?.textContent).toContain("Timed out");
  for (const finding of findings) expect(detail()?.textContent).toContain(finding);
  const second: RolePipeline = {
    ...first, state: "running", rework_rounds: 1,
    reworks: [{ from_stage: 1, to_stage: 0, round: 1, head: a, findings: ["[@keys] Timed out"], at }],
    stages: [pipeline.stages[0], { ...checks, verify_seats: [
      { role: "@qa", head: b, state: "passed" },
      { role: "@review", head: b, state: "running" },
      { role: "@keys", head: b, state: "pending" },
    ] }],
  };
  await render(second);
  expect(progress()).toBe(t("role-pipeline.group_finished", { ended: 1, total: 3 }));
  expect(host.textContent).not.toContain("Timed out");
  expect(host.textContent).not.toContain(a.slice(0, 10));
  expect(host.textContent).toContain(b.slice(0, 10));
  for (const finding of findings) expect(host.textContent).not.toContain(finding);
  act(() => detail()?.querySelector<HTMLButtonElement>("button")?.click());
  const history = detail()?.querySelectorAll('[data-workflow-round="1"]');
  expect(history).toHaveLength(2); // A timeout has a rework packet but no invented receipt.
  for (const attempt of history!) expect(attempt.getAttribute("data-workflow-head")).toBe(a);
  expect(detail()?.querySelector("[data-workflow-rework]")?.textContent).toContain("Timed out");
});

it.each(["interrupted", "usage_limit", "failed"] as const)("keeps the task's %s status above a running workflow", async (stop) => {
  const session = { ...agent, updated_at: at, cwd: "/code", state: "unread", status: "unread",
    turn_error: "Not logged in", turn_error_kind: stop === "usage_limit" ? "usage_limit" : "unrecoverable" };
  Object.assign(getState(), {
    todos: [{ id: pipeline.todo_id, title: "Review", created_at: at, updated_at: at, agents: [agent],
      start_error: stop === "failed" ? "Could not start" : undefined }],
    sessions: { desk: [session] },
  });
  await render();
  const status = host.querySelector("[data-role-pipeline-state]");
  expect(status?.textContent).toContain(TODO_STATUS_INFO[stop].label);
  expect(status?.textContent).not.toContain(t("role-pipeline.state_running"));
  expect(stage(1).textContent).toContain(TODO_STATUS_INFO[stop].label);
});
