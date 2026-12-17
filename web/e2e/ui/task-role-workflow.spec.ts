// Synthetic PR review in the compiled app. The shared fixture intercepts HTTP and WebSocket traffic.
// The manager's task projection and its full pipeline are separate responses, as on a real task.
import { join } from "node:path";
import type { Page } from "@playwright/test";
import { expectNoHorizontalOverflow } from "./fixtures/assertions";
import { AGENT_SESSION, AT, expect, MACHINE, MAIN_ID, MAIN_SESSION, test, type OpenAppFn } from "./fixtures/mock-hub";
import type { RolePipeline, RolePipelineAttempt, RolePipelineVerifySeat } from "../../src/lib/role-pipeline";

const id = "todo_export_review";
const title = "PR #128 · 导出筛选后的订单";
const head = "d41b23a8ef91ae30ea2b5f79609c448ce4333dc2";
const firstHead = "761faf051cf396365d150146fa21a586edbc7fa8";
const report = "https://example.com/reviews/128/export.md";
const finding = "切换到第二页后再导出，CSV 里仍包含第一页的订单。";
const conversation = "复现步骤：选中第二页的 2 条订单，导出文件却有 22 行。";
const origin = "2026-11-28T07:35:00Z";
const manager = "assistant";
const pipelinePath = `/todos/${id}/pipeline`;
const firstFindings = ["导出时丢失了日期筛选条件。", "空选择时错误地导出全部订单。"];
const timeoutNote = "键盘检查超时，未收到结论。";
type Scenario = "rework" | "needs_user" | "pending_review" | "running" | "unconfirmed";

function review(scenario: Scenario): RolePipeline {
  const pending = scenario === "pending_review";
  const firstRound = scenario === "rework";
  const rework = scenario === "needs_user" || scenario === "running" || firstRound;
  const needsUser = scenario === "needs_user";
  const early = scenario === "unconfirmed";
  const common = { head, machine_id: MACHINE.id, started_at: "2026-11-28T07:55:00Z" };
  const seats: RolePipelineVerifySeat[] = [
    { ...common, role: "@security", state: "passed", session_id: "review-permissions", summary: "导出请求复用了订单列表的权限检查。" },
    { ...common, role: "@qa", session_id: "review-export", ...(needsUser
      ? { state: "changes", summary: "跨页选择时导出范围不正确。", findings: [finding] }
      : pending ? { state: "passed", summary: "导出内容与所选订单一致。" } : { state: "running" }) },
    { role: "@a11y", ...(needsUser
      ? { head, state: "failed", summary: "浏览器未能启动。", findings: ["未完成键盘操作检查。"] }
      : pending ? { ...common, state: "passed", session_id: "review-keys", summary: "可以用键盘完成导出。" } : { head, state: "pending" }) },
  ];
  if (firstRound) {
    seats[0] = { ...seats[0], head: firstHead, session_id: "permissions-round-one" };
    seats[1] = { ...seats[1], state: "changes", session_id: "export-round-one", head: firstHead, findings: firstFindings };
    seats[2] = { role: "@a11y", state: "failed", head: firstHead, summary: timeoutNote, findings: [timeoutNote] };
  }
  const done = { kind: "done", accepted: true, round: 1, at: "2026-11-28T07:42:00Z" };
  const implementation = { ...done, stage_index: 1, role: "@dev", head, summary: "导出请求携带筛选条件，已补充回归用例。" };
  const lastFindings = [...firstFindings.map(f => "[@qa] " + f), "[@a11y] " + timeoutNote];
  const attempts: RolePipelineAttempt[] = [
    { ...done, stage_index: 0, role: "@research", artifact_ref: report, summary: "对比了列表查询和导出请求，定位到筛选条件丢失的位置。" },
    ...(rework ? [
      { ...implementation, head: firstHead, summary: "保留了订单状态筛选条件。" },
      { ...done, stage_index: 2, role: "@security", head: firstHead, verdict: "pass" },
      { ...done, stage_index: 2, role: "@a11y", head: firstHead, accepted: false, reason: "timeout", summary: timeoutNote, findings: [timeoutNote] },
      { ...done, stage_index: 2, role: "@qa", head: firstHead, verdict: "changes", findings: firstFindings },
    ] : []),
    ...(firstRound ? [] : [{ ...implementation, round: rework ? 2 : 1, at: "2026-11-28T07:54:00Z" }]),
  ];
  for (const seat of firstRound ? [] : seats) {
    if (seat.state === "running" || seat.state === "pending") continue;
    attempts.push({ ...done, stage_index: 2, role: seat.role, head, summary: seat.summary, findings: seat.findings,
      round: rework ? 2 : 1, at: AT, ...(seat.state === "failed" ? { accepted: false, reason: "failed" }
        : { verdict: seat.state === "passed" ? "pass" : "changes" }) });
  }
  return {
    todo_id: id, title, state: early ? "running" : scenario, current: early ? 0 : firstRound ? 1 : 2, created_at: origin, updated_at: AT, revision: firstRound ? 9 : 12,
    ...(early ? { personal_turn: { id: "dispatch-unconfirmed" } } : {}),
    stages: [
      { id: "scope", kind: "investigate", role: "@research", readonly: true, contract: { artifact: true },
        personal_agent: { account_id: "demo-research", name: "Ensemble · 需求分析" }, prompt: "找出导出范围与订单筛选结果不一致的原因。" },
      { id: "fix", kind: "implement", role: "@dev", runtime: "codex", worktree: true, contract: { commit: true }, prompt: "修复导出范围并补充回归测试。" },
      { id: "review", kind: "review", role: "@review", runtime: "codex", readonly: true, contract: { commit: true, verdict: true },
        parallel_roles: seats.map(s => s.role), verify_seats: early ? seats.map(s => ({ role: s.role, state: "pending" })) : seats,
        prompt: "只读检查同一提交的权限、导出范围和键盘操作。" },
    ],
    stage_sessions: early ? [] : [{ stage_index: 1, machine_id: MACHINE.id, session_id: "implement-export" }],
    max_rework_rounds: 1, rework_rounds: rework ? 1 : 0, attempts: early ? [] : attempts, stage_heads: early ? [] : ["", firstRound ? firstHead : head, ""],
    reworks: rework ? [{ from_stage: 2, to_stage: 1, round: 1, findings: lastFindings, head: firstHead, at: "2026-11-28T07:45:00Z" }] : [],
  };
}

async function openReview(openApp: OpenAppFn, scenario: Scenario, options: { mobile?: boolean; theme?: "light" | "dark"; large?: boolean; on?: boolean; stale?: boolean } = {}) {
  const { mobile, theme, on = true, stale } = options;
  const requests: string[] = [];
  const p = review(scenario);
  const initialRework = scenario === "rework";
  const seats = p.stages[2].verify_seats!;
  const summary = {
    state: p.state, current: p.current, total: 3, updated_at: stale ? origin : AT, rework_rounds: p.rework_rounds, max_rework_rounds: 1,
    last_head: p.stage_heads?.[1], last_artifact: p.attempts?.[0]?.artifact_ref, last_finding: p.reworks?.[0]?.findings[0],
    stages: p.stages.map((s, i) => ({
      id: s.id, kind: s.kind, role: s.role, runtime: s.personal_agent ? "personal_agent" : s.runtime,
      done: i < p.current || scenario === "pending_review", current: i === p.current && (p.state === "running" || initialRework),
      sent_back: i === 2 && (scenario === "needs_user" || initialRework), verify_seats: s.verify_seats?.map(({ role, state }) => ({ role, state })),
    })),
  };
  const phase = scenario === "needs_user" ? "needs_you" : scenario === "pending_review" ? "pending_review" : "working";
  const row = { id, manager, title, phase, updated_at: AT, role_pipeline: summary };
  const sessions = seats.filter(s => s.session_id).map(s => {
    const state = s.state === "running" ? "working" : "idle";
    const name = s.role === "@qa" ? "核对导出范围" : s.role === "@security" ? "检查订单访问权限" : "检查键盘操作";
    return { ...AGENT_SESSION, name, title: name, state, status: state, agent: "codex", session_id: s.session_id! };
  });
  if (p.stage_sessions?.length) {
    const name = "修复导出筛选条件";
    sessions.unshift({ ...AGENT_SESSION, name, title: name, state: "idle", status: "idle", agent: "codex", session_id: "implement-export" });
  }
  const agents = sessions.map(({ machine_id, session_id, title, agent }) => ({
    machine_id, session_id, title, agent, linked_at: origin, released_at: p.state === "running" && session_id !== "implement-export" ? null : AT,
  }));
  const task = { ...row, agents: stale ? [] : agents, created_at: origin, done_at: null, quiet: false, notes: "导出文件应只包含勾选的订单，保留日期和状态筛选条件。" };
  const page = await openApp({
    path: "/tasks", theme, viewport: mobile ? { width: 390, height: 844 } : { width: 1440, height: 900 },
    storage: { ...(options.large && { "persona.text-size": "large" }), "persona.language": "zh-Hans", "persona.tasks.view": "basic", "persona.tasksSessionFolded": "1" },
    features: ["tasks_contracts_v1", "tasks_write_routes_v1"], inboxItems: [],
    api: ({ path, method }) => {
      if (path.includes("pipeline") || path.includes("collaboration-roles")) requests.push(`${method} ${path}`);
      if (path === "/assistant") return { body: { manager, machine_id: MACHINE.id, main: MAIN_ID, conversations: [MAIN_SESSION],
        tasks: [], memory: [], tasks_kernel: true, todos_v2: true, collaboration_roles: on } };
      if (path === "/managers") return { body: { default: manager, managers: [{ id: manager, name: "Persona", online: true, builtin: true,
        tasks_contracts_v1: true, tasks_write_routes_v1: true }] } };
      if (path === "/tasks") return { body: { tasks: [row], counts: { open: 1, closed: 0, needs_you: phase === "needs_you" ? 1 : 0 } } };
      if (path === `/tasks/${id}`) return { body: { task, criteria: [], decisions: [], gates: [], links: [], rounds: [], handoffs: [] } };
      if (path === `/tasks/${id}/timeline`) return { body: { id, manager, events: [] } };
      if (path === pipelinePath) return { body: { pipeline: p } };
      if (path === "/assistant/collaboration-roles") return { body: { roles: [{ role: "@review", name: "Reviewer" }] } };
      if (path === "/sessions") return { body: { sessions: [MAIN_SESSION, ...sessions] } };
      for (const session of sessions) {
        const base = `/sessions/${MACHINE.id}/${session.session_id}`;
        if (path === base) return { body: { session } };
        if (path === base + "/items") return { body: { has_more: false, items: [
          { id: "review#0", seq: 1, role: "assistant", kind: "text", text: session.session_id === "review-export" ? conversation : session.title, ts: AT },
        ] } };
      }
    },
  });
  const listRow = page.locator(`[data-task-row="${id}"]`);
  await expect(listRow).toContainText(title);
  if (on) await expect(page.locator("[data-role-pipeline-mini]")).toBeVisible();
  if (mobile) await listRow.tap();
  else { await listRow.click(); await page.mouse.move(0, 0); }
  const detail = page.getByTestId("task-detail-view");
  await expect(detail).toContainText(title);
  const workflow = detail.locator("[data-role-pipeline]");
  if (on) await expect(workflow.locator("[data-role-pipeline-rail][data-role-workflow]")).toBeVisible();
  // Re-open this same task with a later manager snapshot, preserving the first round's
  // immutable history. Sessions without a matching agent in the snapshot stay unlinked.
  async function loadSecondRound() {
    const next = review("running");
    Object.assign(p, next);
    Object.assign(summary, { state: p.state, current: 2, last_head: head, last_finding: undefined });
    for (const [i, stage] of summary.stages.entries()) {
      Object.assign(stage, { done: i < 2, current: i === 2, sent_back: false,
        verify_seats: p.stages[i].verify_seats?.map(({ role, state }) => ({ role, state })) });
    }
    await page.reload();
    await expect(workflow.locator("[data-role-workflow]")).toBeVisible();
  }
  return { page, detail, workflow, requests, loadSecondRound, panel: workflow.locator("[data-workflow-detail]") };
}

async function capture(page: Page, name: string) {
  const dir = process.env.PERSONA_WORKFLOW_SHOTS;
  if (dir) await page.screenshot({ path: join(dir, name + ".png"), animations: "disabled" });
}

test("Labs off hides even a cached projection and does not read the pipeline", async ({ openApp }) => {
  const { page, requests } = await openReview(openApp, "needs_user", { on: false });
  await expect(page.locator("[data-role-workflow], [data-role-pipeline], [data-role-pipeline-mini]")).toHaveCount(0);
  expect(requests).toEqual([]);
});

test("the original disclosure still shows the rework history", async ({ openApp }) => {
  const { detail } = await openReview(openApp, "needs_user");
  await detail.locator("[data-role-pipeline-details-toggle]").click();
  await expect(detail.locator("[data-role-pipeline-rework-history]")).toContainText(firstHead.slice(0, 10));
});

for (const mobile of [false, true]) {
  const device = mobile ? "mobile" : "desktop";
  test.describe(device, () => {
    test.use({ hasTouch: mobile, isMobile: mobile });
    test("only the current commit counts after a rework", async ({ openApp }) => {
      const { page, workflow, panel, loadSecondRound, requests } = await openReview(openApp, "rework", { mobile });
      const progress = workflow.locator("[data-workflow-group-progress]");
      const merge = workflow.locator('button[data-workflow-stage="2"]');
      const qa = workflow.locator('button[data-workflow-seat="@qa"]');
      await expect(progress).toHaveText("3/3 已结束");
      await expect(merge).not.toContainText(/已完成|通过/);
      await expect(workflow.locator('button[data-workflow-seat="@a11y"]')).toContainText("失败");
      if (mobile) await qa.tap();
      else { await qa.focus(); await page.keyboard.press("Enter"); }
      for (const finding of firstFindings) await expect(panel).toContainText(finding);
      await capture(page, "pr-round-a-" + device);
      await loadSecondRound();
      await expect(progress).toHaveText("1/3 已结束");
      await expect(qa).toContainText("运行中");
      await expect(merge).not.toContainText(/已完成|通过/);
      if (mobile) await qa.tap();
      else { await qa.focus(); await page.keyboard.press("Space"); }
      await expect(panel).not.toContainText(firstFindings[0]);
      await expect(panel.getByTestId("workflow-session")).toHaveCount(0);
      const history = panel.getByRole("button", { name: "回执记录" });
      if (mobile) await history.tap();
      else { await history.focus(); await page.keyboard.press("Enter"); }
      const prior = panel.locator('[data-workflow-round="1"][data-workflow-head="' + firstHead + '"]');
      await expect(prior).toHaveCount(1);
      for (const finding of firstFindings) await expect(prior).toContainText(finding);
      await expect(prior).not.toContainText(head);
      await expect(progress).toHaveText("1/3 已结束");
      await expectNoHorizontalOverflow(page, "[data-role-workflow], [data-workflow-detail]");
      await capture(page, "pr-round-b-" + device);
      if (mobile) await merge.tap();
      else { await merge.focus(); await page.keyboard.press("Enter"); }
      if (await history.getAttribute("aria-expanded") !== "true") await history.click();
      const packet = panel.locator('[data-workflow-rework="1"]');
      await expect(packet).toContainText(firstHead);
      await expect(packet).toContainText(timeoutNote);
      await expect(panel.locator('[data-workflow-round="1"][data-workflow-head="' + firstHead + '"]')).toHaveCount(3);
      await expect(panel.locator('[data-workflow-round="2"][data-workflow-head="' + head + '"]')).toHaveCount(1);
      expect(requests.filter(r => !r.startsWith("GET "))).toEqual([]);
    });
    for (const theme of ["light", "dark"] as const) {
      test(`${theme}: large text keeps each verification seat accessible`, async ({ openApp }) => {
        const { page, workflow, panel, requests } = await openReview(openApp, "needs_user", { mobile, theme, large: true });
        await expect(page.locator("html")).toHaveAttribute("data-text-size", "large");
        const qa = workflow.locator('button[data-workflow-seat="@qa"]');
        if (mobile) await qa.tap();
        else { await qa.focus(); await page.keyboard.press("Enter"); }
        await expect(panel).toContainText(finding);
        await expect(workflow.locator("[data-workflow-group-progress]")).toHaveText("3/3 已结束");
        const sizes = await workflow.locator("button[data-workflow-seat]").evaluateAll(nodes => nodes.map(node => node.getBoundingClientRect().height));
        expect(sizes).toHaveLength(3);
        expect(Math.min(...sizes)).toBeGreaterThanOrEqual(44);
        await expectNoHorizontalOverflow(page, "[data-role-workflow], [data-workflow-detail]");
        await capture(page, `pr-review-${device}-${theme}-large`);
        expect(requests.filter(r => !r.startsWith("GET "))).toEqual([]);
      });
      test(`${theme}: inspect a finding and open its linked session`, async ({ openApp }) => {
        const { page, workflow, panel, requests } = await openReview(openApp, "needs_user", { mobile, theme });
        await expect(workflow.locator("[data-role-pipeline-state]")).toContainText("等你确认");
        await expect(workflow.locator("button[data-workflow-seat]")).toHaveCount(3);
        const qa = workflow.locator('button[data-workflow-seat="@qa"]');
        await expect(qa).toContainText("需修改");
        const failed = workflow.locator('button[data-workflow-seat="@a11y"]');
        await expect(failed).toContainText("失败");
        await expect(workflow.locator('button[data-workflow-stage="2"]')).not.toContainText("已完成");
        if (mobile) await qa.tap();
        else await qa.click();
        await expect(qa).toHaveAttribute("aria-expanded", "true");
        await expect(panel).toContainText(finding);
        await expect(panel).toContainText(head.slice(0, 10));
        await expect(panel.getByTestId("workflow-session")).toBeVisible();
        await expectNoHorizontalOverflow(page, "[data-role-workflow], [data-workflow-detail]");
        await capture(page, `pr-review-${device}-${theme}`);
        if (mobile) {
          await qa.tap();
          await expect(qa).toHaveAttribute("aria-expanded", "false");
          await expect(panel).toBeHidden();
          await qa.tap();
          await panel.getByTestId("workflow-session").getByRole("link").tap();
          await expect(page).toHaveURL(/\/s\/demo\/review-export/);
        } else {
          await failed.click();
          await expect(panel).toContainText("未完成键盘操作检查。");
          await expect(panel.getByTestId("workflow-session")).toHaveCount(0);
          await qa.click();
          await panel.getByTestId("workflow-session").getByRole("link").click();
          await expect(page).toHaveURL(/\/s\/demo\/review-export/);
        }
        await expect(page.getByText(conversation, { exact: true }).first()).toBeVisible();
        expect(requests.filter(r => !r.startsWith("GET "))).toEqual([]);
      });
    }
  });
}

test("keyboard visits research evidence and a writer's receipt without dispatching", async ({ openApp }) => {
  const { page, workflow, panel, requests } = await openReview(openApp, "pending_review");
  await expect(workflow.locator("[data-workflow-summary]")).toContainText("已完成 3/3 个阶段");
  await expect(workflow).toContainText("待验收");
  const research = workflow.locator('button[data-workflow-stage="0"]');
  await research.focus();
  await page.keyboard.press("Enter");
  await expect(research).toHaveAttribute("aria-expanded", "true");
  await expect(panel).toContainText("Ensemble · 需求分析");
  await expect(panel.getByRole("link")).toHaveAttribute("href", report);
  await expect(panel.getByRole("link")).toHaveAttribute("rel", /noopener/);
  await capture(page, "pr-review-desktop-research");
  await expect(panel.getByTestId("workflow-session")).toHaveCount(0);
  await page.keyboard.press("Tab");
  await expect(panel.getByRole("link")).toBeFocused();
  await page.keyboard.press("Tab");
  const writer = workflow.locator('button[data-workflow-stage="1"]');
  await expect(writer).toBeFocused();
  await page.keyboard.press("Space");
  await expect(writer).toHaveAttribute("aria-expanded", "true");
  await expect(panel).toContainText("导出请求携带筛选条件");
  await expect(panel.getByTestId("workflow-session")).toBeVisible();
  await expect(panel).toContainText(head.slice(0, 10));
  expect(requests.filter(r => !r.startsWith("GET "))).toEqual([]);
});

test("a single passing receipt does not complete the group", async ({ openApp }) => {
  const { detail, workflow, requests } = await openReview(openApp, "running");
  await expect(workflow.locator("[data-workflow-summary]")).toContainText("已完成 2/3 个阶段");
  await expect(workflow.locator('button[data-workflow-seat="@security"]')).toContainText("通过");
  await expect(workflow.locator('button[data-workflow-seat="@qa"]')).toContainText("运行中");
  await expect(workflow.locator('button[data-workflow-seat="@a11y"]')).toContainText("等待中");
  await expect(workflow.locator('button[data-workflow-stage="2"]')).not.toContainText(/已完成|通过/);
  await expect(detail.getByTestId("role-pipeline-hotswap")).toBeDisabled();
  await detail.locator("[data-role-pipeline-details-toggle]").click();
  await expect(detail.locator("[data-role-pipeline-details]").getByRole("button", { name: "取消" })).toBeVisible();
  expect(requests.filter(r => !r.startsWith("GET "))).toEqual([]);
});

test("unconfirmed Ensemble dispatch gives no receipt, session, or resend", async ({ openApp }) => {
  const { page, workflow, detail, requests } = await openReview(openApp, "unconfirmed");
  await expect(workflow).toContainText("正在确认发送");
  await expect(workflow).not.toContainText("已收回执");
  await expect(workflow.getByTestId("workflow-session")).toHaveCount(0);
  await expect(detail.getByRole("button", { name: "发送给 Agent" })).toHaveCount(0);
  await page.reload();
  await expect(workflow).toContainText("正在确认发送");
  await expect(detail.getByRole("button", { name: "发送给 Agent" })).toHaveCount(0);
  expect(requests.filter(r => !r.startsWith("GET "))).toEqual([]);
});

test("a stale projection and unlinked session do not supply progress or navigation", async ({ openApp }) => {
  const { workflow, panel } = await openReview(openApp, "running", { stale: true });
  await expect(workflow.locator("[data-workflow-summary]")).not.toContainText("已完成");
  await workflow.locator('button[data-workflow-seat="@security"]').click();
  await expect(panel).toContainText("导出请求复用了订单列表的权限检查。");
  await expect(panel.getByTestId("workflow-session")).toHaveCount(0);
});
