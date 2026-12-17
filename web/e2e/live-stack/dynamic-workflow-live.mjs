// Run after npm run build, with Docker, Go, Git and Chromium available.
// No external model or user account. All UI traffic goes to the Hub on loopback.
import { chromium } from "playwright-core";
import assert from "node:assert/strict";
import { execFileSync, spawn } from "node:child_process";
import { once } from "node:events";
import { randomBytes } from "node:crypto";
import { writeFileSync, readFileSync, mkdirSync, mkdtempSync, existsSync, rmSync, renameSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { setTimeout as sleep } from "node:timers/promises";

const here = dirname(fileURLToPath(import.meta.url)),
  web = resolve(here, "../.."),
  root = resolve(web, "..");
const dist = resolve(process.env.WEB_LIVE_DIST ?? join(web, "dist"));
assert.ok(existsSync(join(dist, "index.html")), "Build web first");
const scratch = mkdtempSync(join(tmpdir(), "workflow-live-"));
const repo = join(scratch, "repo"),
  out = resolve(process.env.WEB_LIVE_OUT ?? join(tmpdir(), "workflow-results"));
mkdirSync(repo);
mkdirSync(out, { recursive: true });
const write = (name, value) => writeFileSync(join(scratch, name), value);
const run = (exe, args, cwd = root) => execFileSync(exe, args, { cwd, encoding: "utf8" }).trim();
const docker = (...args) => run("docker", args);
const git = (...args) => run("git", args, repo);
const token = randomBytes(32).toString("hex"),
  password = randomBytes(24).toString("hex");
const evidence = {
  base: run("git", ["rev-parse", "HEAD"]),
  fixtures: ["plan proposal", "Ensemble connector", "terminal RPC", "supervisor tool input", "paired test owner"],
  pids: [],
  snapshots: [],
  errors: [],
};
const binary = join(scratch, "hub.test");
let pg,
  child,
  base,
  browser,
  page,
  id,
  log = "";
const read = (name) => (existsSync(join(scratch, name)) ? readFileSync(join(scratch, name), "utf8") : "");
const events = (kind) =>
  read("events")
    .trim()
    .split("\n")
    .filter(Boolean)
    .map(JSON.parse)
    .filter((e) => e.kind === kind);
async function until(fn, description, limit = 20000) {
  const before = Date.now();
  while (Date.now() - before < limit) {
    if (child && (child.exitCode !== null || child.signalCode !== null)) throw Error("Fixture exited");
    const result = await fn();
    if (result) return result;
    await sleep(150);
  }
  throw Error("Timed out waiting for " + description);
}
async function start() {
  const port = base ? new URL(base).port : "0";
  log = "";
  child = spawn(binary, ["-test.run=^TestWorkflowLive$", "-test.v", "-test.timeout=10m"], {
    cwd: scratch,
    env: {
      HOME: scratch,
      PATH: process.env.PATH,
      TMPDIR: scratch,
      WORKFLOW_OWNER: token,
      WORKFLOW_TEMP: scratch,
      WORKFLOW_SEED: base ? "no" : "yes",
      WORKFLOW_PORT: port,
      WEB_LIVE_DIST: dist,
      WORKFLOW_POSTGRES:
        "postgres://postgres:" + password + "@" + docker("port", pg, "5432/tcp") + "/postgres?sslmode=disable",
    },
  });
  for (const stream of [child.stdout, child.stderr])
    stream.on("data", (b) => {
      log += b;
    });
  base = await until(() => log.match(/WORKFLOW_READY (http:\/\/127\.0\.0\.1:\d+)/)?.[1], "Hub and Manager", 60000);
  console.log("Ready", child.pid);
  evidence.pids.push(child.pid);
}
async function stop() {
  if (child && child.exitCode === null && child.signalCode === null) {
    const closed = once(child, "close");
    child.kill("SIGKILL");
    assert.equal((await closed)[1], "SIGKILL");
  }
}
async function api(path, body, status = 200, method = body ? "POST" : "GET") {
  const resp = await fetch(base + path, {
    method,
    headers: {
      Authorization: "Bearer " + token,
      "X-Persona-Manager": "assistant",
      "Content-Type": "application/json",
    },
    body: body ? JSON.stringify(body) : undefined,
  });
  const raw = await resp.text();
  assert.equal(resp.status, status, path + " " + raw.slice(0, 400));
  return JSON.parse(raw);
}
const todoPath = () => "/api/v1/todos/" + id,
  pipelinePath = () => todoPath() + "/pipeline";
const pipeline = async () => (await api(pipelinePath())).pipeline;
const todo = async () => (await api(todoPath())).todo;
async function snapshot(label) {
  const p = await pipeline();
  const db = JSON.parse(
    docker(
      "exec",
      pg,
      "psql",
      "-U",
      "postgres",
      "-XAtc",
      "SELECT json_build_object('rev',revision,'doc',pipeline) FROM todo_role_pipelines WHERE todo_id='" + id + "'",
    ),
  );
  assert.equal(db.rev, p.revision);
  assert.equal(db.doc.state, p.state);
  assert.equal(db.doc.current, p.current);
  assert.deepEqual(db.doc.personal_turn, p.personal_turn);
  assert.deepEqual(db.doc.attempts, p.attempts);
  const row = {
    label,
    task: id,
    pid: child.pid,
    stage: p.current + 1,
    state: p.state,
    revision: db.rev,
    turn: p.personal_turn,
    sends: events("send").length,
    starts: events("start").length,
    sessions: p.stage_sessions,
    receipts: p.attempts,
  };
  evidence.snapshots.push(row);
  console.log(label, row.stage, row.state, row.revision, row.sends, row.starts);
  return p;
}
async function restart(label) {
  const p = await snapshot(label + " before");
  await page.goto("about:blank");
  await stop();
  await start();
  await sleep(1200);
  const reloaded = await snapshot(label + " after");
  assert.deepEqual(reloaded, p);
  const t = await todo();
  assert.ok(!t.done_at && !t.start_error, label + ": task incorrectly closed by startup recovery: " + t.start_error);
}
async function shot(name) {
  await page.evaluate(() => document.fonts.ready);
  await sleep(250);
  await page.screenshot({ path: join(out, name + ".png") });
}
async function board() {
  await page.goto(base + "/tasks");
  await page.getByTestId("tw-overview-mode-board").click();
  const card = page.locator('[data-testid="tw-kanban-card"][data-task-id="' + id + '"]');
  await card.locator("[data-role-pipeline-mini]").waitFor();
  await card.click();
  const drawer = page.getByTestId("tw-kanban-drawer");
  await drawer.locator("[data-role-pipeline]").waitFor();
  return drawer;
}
async function clickPost(btn, path) {
  const response = page.waitForResponse((r) => new URL(r.url()).pathname === path && r.request().method() === "POST");
  await btn.click();
  const r = await response;
  assert.ok(r.ok(), path + " " + (await r.text()).slice(0, 250));
}
try {
  const server = join(root, "server");
  write(
    "overlay.json",
    JSON.stringify({
      Replace: {
        [join(server, "internal/assistant/live_workflow.go")]: join(here, "fixture/workflow_assistant.go"),
        [join(server, "internal/hub/live_workflow_test.go")]: join(here, "fixture/workflow_hub_test.go"),
      },
    }),
  );
  run(
    "go",
    [
      "test",
      "-p=1",
      "-vet=off",
      "-gcflags=github.com/nwverse/persona/server/internal/assistant=-N -l",
      "-gcflags=github.com/nwverse/persona/server/internal/hub=-N -l",
      "-overlay=" + join(scratch, "overlay.json"),
      "-c",
      "-o",
      binary,
      "./internal/hub",
    ],
    server,
  );
  pg = docker(
    "run",
    "--rm",
    "-d",
    "-e",
    "POSTGRES_PASSWORD=" + password,
    "-p",
    "127.0.0.1::5432",
    "postgres:18-alpine",
  );
  await until(() => {
    try {
      return docker("exec", pg, "pg_isready", "-U", "postgres", "-h", "127.0.0.1").includes("accepting");
    } catch {
      return false;
    }
  }, "Postgres");
  evidence.postgres = docker("exec", pg, "postgres", "--version");
  git("init", "-q", "-b", "main");
  git("config", "user.email", "fixture@example.com");
  git("config", "user.name", "Fixture");
  write("repo/go.mod", "module example.com/retry\n\ngo 1.23\n");
  write("repo/retry.go", "package retry\n\nfunc allow(attempt int) bool { return attempt <= 4 }\n");
  git("add", ".");
  git("commit", "-qm", "Initial failing retry limit");
  await start();
  browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH, headless: true });
  const context = await browser.newContext({
    viewport: { width: 1500, height: 980 },
    locale: "zh-CN",
    serviceWorkers: "block",
  });
  await context.addInitScript((token) => {
    if (location.protocol === "http:") {
      localStorage.setItem("persona.token", token);
      localStorage.setItem("persona.language", "zh-Hans");
      localStorage.setItem("persona.theme", window.name === "dark" ? "dark" : "light");
    }
  }, token);
  page = await context.newPage();
  page.setDefaultTimeout(13000);
  page.on("pageerror", (err) => evidence.errors.push(err.message));
  page.on("response", (r) => {
    if (r.status() >= 400) console.log("HTTP", r.status(), new URL(r.url()).pathname);
  });
  const off = [];
  function track(r) {
    if (/pipeline|collaboration-roles|checkpoints/.test(new URL(r.url()).pathname)) off.push(r.url());
  }
  page.on("request", track);
  await page.goto(base + "/settings?tab=labs");
  const toggle = page.locator('[data-configuration-field="collaboration_roles"] [role="switch"]');
  await toggle.waitFor();
  assert.equal(await toggle.getAttribute("aria-checked"), "false");
  assert.equal(
    await page
      .locator('[data-configuration-field="workspace_checkpoint_rewind"] [role="switch"]')
      .getAttribute("aria-checked"),
    "false",
  );
  assert.deepEqual(off, []);
  page.off("request", track);
  evidence.defaultOff = true;
  await toggle.click();
  await until(async () => (await api("/api/v1/assistant")).collaboration_roles, "Labs write");
  // Configure only the two synthetic roles in the fresh database. The terminal's cwd is
  // already a private checkout, and its boundary fixture does not run a workspace manager.
  for (const name of ["codeinsight", "dev"]) {
    const { revision } = await api("/api/v1/model-roles");
    await api(
      "/api/v1/model-roles/" + name,
      {
        revision,
        launcher: "claude",
        display_name: name,
        ...(name === "dev" ? { pipeline_worktree: false } : { readonly: true }),
      },
      200,
      "PUT",
    );
  }
  await page.goto(base + "/persona/main-chat");
  await page.locator("[data-plan-pipeline-customize]").click();
  const select = page.locator('[data-composer-stage="0"] select').first();
  const choice = select.locator("option").filter({ hasText: "Ensemble (fixture)" });
  await choice.waitFor({ state: "attached" });
  assert.equal(await choice.count(), 1);
  await select.selectOption(await choice.getAttribute("value"));
  await shot("01-plan");
  await clickPost(page.getByTestId("plan-primary"), "/api/v1/task-plans/plan_workflow/start");
  id = await until(
    async () => (await api("/api/v1/todos")).todos?.find((t) => t.plan_id === "plan_workflow")?.id,
    "new task",
  );
  assert.match(id, /^[a-zA-Z0-9_-]+$/);
  evidence.task = id;
  await until(async () => (await pipeline()).personal_turn, "owner dispatch");
  const pending = await snapshot("waiting for owner");
  assert.ok(!pending.personal_turn.id);
  assert.equal(events("send").length, 0);
  let drawer = await board();
  await shot("02-owner-send");
  await clickPost(drawer.locator("[data-personal-stage] button"), pipelinePath() + "/dispatch");
  const turn = await until(async () => {
    const t = (await pipeline()).personal_turn;
    return t?.session_key && t;
  }, "bound conversation");
  assert.equal(turn.session_key, "research");
  const sent = events("send");
  assert.equal(sent.length, 1);
  assert.equal(sent[0].args.device, "dev_workflow");
  assert.ok(sent[0].args.request.text.includes(turn.id));
  await api(pipelinePath() + "/dispatch", { expected_revision: pending.revision }, 409);
  await api(
    pipelinePath() + "/receipt",
    { receipt: { kind: "done", stage_index: 0, artifact_ref: "forged.md" } },
    409,
  );
  await restart("research");
  const artifact = "findings.md",
    summary = "retry.go accepts a fourth attempt";
  function reply(turnID) {
    write(
      "next",
      JSON.stringify({
        session_key: "research",
        state: "idle",
        messages: [
          {
            role: "assistant",
            text: JSON.stringify({ turn: turnID, kind: "done", artifact_ref: artifact, summary }),
          },
        ],
      }),
    );
    renameSync(join(scratch, "next"), join(scratch, "reply"));
  }
  reply("old");
  const n = events("read").length;
  await until(() => events("read").length > n + 1, "manager poll");
  assert.equal((await pipeline()).current, 0);
  assert.equal(events("start").length, 0);
  write(artifact, summary + "\n");
  reply(turn.id);
  await until(
    async () => (await pipeline()).stage_sessions?.some((s) => s.session_id === "worker"),
    "worker handoff",
  );
  const starts = events("start");
  assert.equal(starts.length, 1);
  assert.ok(
    starts[0].args.prompt.includes(artifact) && starts[0].args.prompt.includes(summary),
    "handoff must include both summary and evidence",
  );
  write("worker", "running");
  await restart("implementation");
  write(
    "repo/retry_test.go",
    'package retry\n\nimport "testing"\n\nfunc TestBoundary(t *testing.T) { if !allow(3) || allow(4) { t.Fatal("attempt limit") } }\n',
  );
  write("repo/retry.go", read("repo/retry.go").replace("<= 4", "<= 3"));
  evidence.test = run("go", ["test", "-count=1", "./..."], repo);
  git("add", ".");
  git("commit", "-qm", "Cap retries at three attempts");
  const head = git("rev-parse", "HEAD");
  evidence.commit = head;
  evidence.report = await api("/__fixture/report", { head });
  const reported = await snapshot("supervisor review");
  assert.equal(reported.state, "pending_review");
  assert.equal(reported.attempts.length, 2);
  assert.equal(reported.attempts[0].artifact_ref, artifact);
  assert.equal(reported.attempts[1].head, head);
  evidence.review = await api("/__fixture/review", { todo: id, head });
  await until(async () => (await todo()).supervision?.state === "user_check", "owner approval");
  await restart("approval");
  assert.equal((await todo()).supervision?.state, "user_check");
  assert.ok(!(await todo()).done_at);
  for (const theme of ["light", "dark"]) {
    await page.goto(base + "/tasks");
    await page.evaluate((theme) => {
      window.name = theme;
    }, theme);
    drawer = await board();
    await drawer.locator("[data-role-pipeline-details-toggle]").click();
    // Check the existing board and drawer independently. The server receipt array above is authoritative.
    const mini = page.locator('[data-testid="tw-kanban-card"][data-task-id="' + id + '"] [data-role-pipeline-mini]');
    assert.ok((await mini.innerText()).includes(artifact));
    const rail = drawer.locator("[data-role-pipeline]");
    await rail.getByText(head, { exact: false }).first().waitFor();
    assert.ok(reported.attempts[1].summary);
    await rail.getByText(reported.attempts[1].summary, { exact: false }).first().waitFor();
    await shot("03-evidence-" + theme);
  }
  const accept = drawer.getByTestId("task-ask-card").getByRole("button", { name: /验收通过|Accept/ });
  await accept.scrollIntoViewIfNeeded();
  await shot("04-approval");
  await clickPost(accept, "/api/v1/tasks/" + id + "/accept");
  await until(async () => (await pipeline()).state === "completed", "approved pipeline");
  const accepted = await todo();
  assert.ok(accepted.done_at);
  assert.equal(accepted.supervision.state, "accepted");
  await snapshot("accepted");
  await drawer.getByRole("button", { name: /重新打开|Reopen/ }).first().waitFor();
  assert.equal(await drawer.getByTestId("task-ask-card").count(), 0);
  evidence.ownerApproval = {
    required: true,
    browserAction: "accept",
    state: accepted.supervision.state,
    taskAction: "reopen",
  };
  await page.goto(base + "/tasks");
  await page.getByTestId("tw-overview-mode-board").waitFor();
  await shot("05-after-approval");
  assert.equal(events("send").length, 1);
  assert.equal(events("start").length, 1);
  assert.equal(new Set(evidence.pids).size, 4);
  assert.equal(events("terminal_send").filter((e) => e.args.text?.includes(artifact)).length, 0);
  evidence.handoff = {
    artifact,
    summary,
    pairedOwner: true,
    staleTurnRejected: true,
    manualReceiptRefused: true,
    terminalStarts: 1,
    connectorSends: 1,
  };
  // A second task loses its connector acknowledgement after the receiver records the send.
  // The restarted process must keep the unconfirmed ID and refuse a blind repeat.
  write("hold", "yes");
  id = (await api("/api/v1/todos", { title: "Connector acknowledgement interrupted", item_type: "task" })).todo.id;
  assert.match(id, /^[a-zA-Z0-9_-]+$/);
  const reserve = await api(pipelinePath(), { stages: [pending.stages[0]] });
  await until(() => events("send").length === 2, "unconfirmed send at the receiver");
  assert.ok(reserve.pipeline.personal_turn.id && !reserve.pipeline.personal_turn.session_key);
  await restart("unconfirmed");
  await api(pipelinePath() + "/dispatch", { expected_revision: reserve.pipeline.revision }, 409);
  assert.equal(events("send").length, 2);
  assert.equal(events("start").length, 1);
  evidence.unconfirmed = { task: id, received: 1, automaticReplays: 0, retryStatus: 409 };
  drawer = await board();
  await drawer.locator("[data-personal-stage]").waitFor();
  assert.equal(await drawer.locator("[data-personal-stage] button").count(), 0);
  assert.ok(await drawer.getByTestId("role-pipeline-hotswap").isDisabled());
  await shot("06-unconfirmed");
  assert.equal(events("send").length, 2);
  assert.deepEqual(evidence.errors, []);
  writeFileSync(join(out, "result.json"), JSON.stringify(evidence, null, 2));
  console.log("PASS", out);
} catch (error) {
  console.error(log.slice(-2200), read("events").slice(-1000));
  if (page && !page.isClosed()) {
    console.error(
      (
        await page
          .locator("body")
          .innerText()
          .catch(() => "")
      ).slice(-1400),
      evidence.errors,
    );
    await shot("debug").catch(() => {});
  }
  if (id) console.error(JSON.stringify(await todo().catch(() => null)).slice(-1100));
  throw error;
} finally {
  await browser?.close();
  await stop();
  if (pg) docker("stop", "-t", "1", pg);
  rmSync(scratch, { recursive: true, force: true });
}
