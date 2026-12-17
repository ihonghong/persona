// Chromium acceptance against a loopback Vite build and a direction-clear protocol fixture.
// CHROME_BIN=<installed Chromium> node web/e2e/direction-clear.mjs <app URL> <artifact directory> [standard|large]
import assert from "node:assert/strict";
import { mkdir, writeFile } from "node:fs/promises";
import { join, resolve } from "node:path";
import { expect } from "@playwright/test";
import { chromium } from "playwright-core";

const [address, directory, textSize = "standard"] = process.argv.slice(2);
const base = new URL(address);
assert.ok(["127.0.0.1", "localhost", "[::1]"].includes(base.hostname));
const output = resolve(directory);
const check = expect.configure({ timeout: 15_000 });
await mkdir(output, { recursive: true });
const mid = "example-computer", sid = "example-direction", ordinary = "example-chat";
const directionPath = "/persona/" + sid, ordinaryPath = "/persona/" + ordinary;
const beforeAt = "2026-03-01T10:00:00Z", floorAt = "2026-03-01T10:30:00Z", afterAt = "2026-03-01T11:00:00Z";
const floor = 6;
const messages = (offset, prefix, ts) => Array.from({ length: 3 }, (_, i) => [
  { id: prefix + "-input-" + i + "#0", seq: offset + i * 2 + 1, role: "user", kind: "text", text: prefix + " question " + (i + 1), ts },
  { id: prefix + "-reply-" + i + "#0", seq: offset + i * 2 + 2, role: "assistant", kind: "text", text: prefix + " reply " + (i + 1), ts },
]).flat();
const old = messages(0, "Earlier", beforeAt), active = messages(floor, "Current", afterAt);
const oldCard = { id: "earlier-card", conversation: sid, at: beforeAt, kind: "routed", body: { text: "Earlier direction note" } };
const oldCardNext = { ...oldCard, id: "earlier-card-next", body: { text: "Another earlier direction note" } };
const machine = { id: mid, name: "Example computer", online: true };
const sessions = [
  { session_id: "example-main", title: "Main chat" },
  { session_id: sid, title: "Garden planning" },
  { session_id: ordinary, title: "Ordinary chat" },
].map(row => ({ ...row, machine_id: mid, assistant: true, agent: "claude", status: "idle", state: "idle", capabilities: { read: true, send: true } }));
const assistant = { machine_id: mid, main: "example-main", leaders: [sid], conversations: sessions };
const browser = await chromium.launch({ executablePath: process.env.CHROME_BIN, headless: true });
const results = [];

async function fixture(theme, { cleared = false, withItems = false, feature = true, supported = true } = {}) {
  const context = await browser.newContext({ viewport: { width: 1440, height: 950 }, colorScheme: theme, locale: "en-US", serviceWorkers: "block" });
  await context.addInitScript(({ theme, textSize }) => {
    localStorage.setItem("persona.token", "synthetic-only");
    localStorage.setItem("persona.language", "en");
    localStorage.setItem("persona.theme", theme);
    localStorage.setItem("persona.text-size", textSize);
  }, { theme, textSize });
  const state = { cleared, withItems, feature, supported, mode: "idle", turn: 1, poll: false };
  const turnId = () => "garden-turn-" + state.turn;
  const calls = { body: 0, index: 0, oldBodies: 0, oldIndexes: 0, watches: 0, feed: [], writes: [], segments: 0, messages: 0, errors: [] };
  const history = () => state.cleared ? "after-clear" : "before-clear";
  const floorFields = () => state.cleared ? { clear_floor_seq: floor } : {};
  const snapshot = () => {
    const items = state.cleared ? (state.withItems ? active : []) : old;
    return { items, history: history(), from_seq: state.cleared ? floor : 0, to_seq: items.at(-1)?.seq ?? floor, has_more: false, ...floorFields() };
  };
  await context.route("**/*", async route => {
    const req = route.request(), url = new URL(req.url());
    if (url.origin !== base.origin) return route.abort("blockedbyclient");
    if (!url.pathname.startsWith("/api/")) return route.continue();
    const path = url.pathname.replace(/^\/api\/v1/, "");
    const q = url.searchParams;
    const respond = (json, status = 200) => route.fulfill({ json, status });
    if (path.endsWith("/segments")) {
      assert.ok(path.includes(sid), "only the direction asks about clear eligibility");
      calls.segments++;
      return respond({ enabled: true, direction_clear: state.supported, epoch: state.cleared ? 2 : 1 });
    }
    if (path.endsWith("/clear")) {
      assert.equal(path, "/assistant/conversations/" + sid + "/clear");
      const request = req.postDataJSON();
      calls.writes.push(request);
      assert.equal(request.machine_id, mid);
      assert.equal(request.expected_epoch, 1);
      const response = { operation_id: request.operation_id };
      if (state.mode === "pending") return respond({ ...response, code: "segment_interaction_pending" }, 409);
      if (state.mode !== "idle") {
        if (!request.confirmation_token) return respond({ ...response, code: "segment_confirmation_required", confirmation_token: "proof-" + turnId(),
          state: { status: "working", turn_id: turnId(), expires_at: "2026-12-31T10:00:00Z" } }, 409);
        if (state.mode === "expired" || state.mode === "changed") {
          const code = state.mode === "expired" ? "segment_confirmation_expired" : "segment_turn_changed";
          state.turn++;
          return respond({ ...response, code, state: { status: "working", turn_id: turnId() } }, 409);
        }
        if (!state.poll) { state.poll = true; return respond({ ...response, phase: "prepared" }, 202); }
      }
      state.cleared = true;
      state.withItems = false;
      return respond({ ...response, phase: "accepted", epoch: 2, history: history(), ...floorFields(), clear_floor_at: floorAt });
    }
    if (path.endsWith("/feed")) {
      if (!path.includes(sid)) return respond({ items: [] });
      const expand = q.get("before_clear") === "1", next = q.has("cursor");
      calls.feed.push({ expand, next });
      if (next) assert.ok(expand, "older feed cursor retains its window");
      return respond({ items: expand ? [next ? oldCardNext : oldCard] : state.cleared ? [] : [oldCard],
        next_cursor: expand && !next ? "earlier-page-2" : "", ...(state.cleared ? { clear_floor_at: floorAt } : {}) });
    }
    if (path.includes("/items/")) {
      assert.ok(path.includes(sid));
      const item = old.find(item => path.endsWith("/" + encodeURIComponent(item.id) + "/full"));
      if (!item) return respond({}, 404);
      calls.oldBodies++;
      return respond(item);
    }
    if (path.endsWith("/items")) {
      if (!path.includes(sid)) return respond({ items: [], has_more: false });
      const expand = q.get("include_before_clear") === "1";
      if (q.has("around_seq")) {
        assert.equal(q.get("history"), history());
        calls.oldBodies++;
        return respond({ items: old, history: history(), has_more: false, more_after: state.withItems,
          from_seq: 0, to_seq: floor });
      }
      if (q.has("user_inputs")) {
        calls.index++;
        if (state.cleared && expand) calls.oldIndexes++;
        const items = expand ? [...old, ...snapshot().items] : snapshot().items;
        const inputs = items.filter(item => item.role === "user").map(({ id, seq }) => ({ id, seq }));
        return respond({ total: inputs.length, inputs, history: history(), ...floorFields() });
      }
      calls.body++;
      if (state.cleared && expand) {
        calls.oldBodies++;
        assert.equal(q.get("before_seq"), String(floor + 1));
        return respond({ ...snapshot(), items: old, from_seq: 0, to_seq: floor });
      }
      return respond(snapshot());
    }
    if (path.endsWith("/messages")) calls.messages++;
    return respond({
      "/sessions": { sessions, total: sessions.length, has_more: false },
      "/machines": { machines: [machine] }, "/assistant": assistant,
      "/assistant/leaders": { leaders: [{ id: sid, name: "Garden planning" }] },
      "/interactions": { interactions: [] }, "/todos": { todos: [] },
      "/mutes": { spaces: [], sessions: [], allowed: [] }, "/pins": { spaces: [], sessions: [], sections: [] },
      "/agents/sessions": { sessions: [] }, "/managers": { managers: [], default_id: "" },
      "/personas": { personas: [] }, "/assistant/personas": { personas: [] }, "/extensions": { extensions: [] },
      ...Object.fromEntries(sessions.map(row => ["/sessions/" + mid + "/" + row.session_id + "/info", row])),
    }[path] ?? {});
  });
  await context.routeWebSocket("**/api/v1/ws*", socket => {
    const send = event => socket.send(JSON.stringify(event));
    send({ type: "hello", server_version: "mock", protocol: 1, features: state.feature ? ["assistant_direction_clear"] : [] });
    send({ type: "machines", machines: [machine] });
    send({ type: "sessions", machine_id: mid, sessions });
    socket.onMessage(raw => {
      const event = JSON.parse(String(raw));
      if (event.type === "app_ping") send({ type: "pong", id: event.id });
      if (event.type === "subscribe" && event.session_id === sid) {
        calls.watches++;
        send({ ...snapshot(), type: "items", machine_id: mid, session_id: sid, backlog: true });
      }
    });
  });
  const page = await context.newPage();
  page.on("pageerror", error => calls.errors.push(error.message));
  const goto = (path = directionPath) => page.goto(new URL(path, base).href);
  const open = async path => {
    await goto(path);
    try {
      await check(page.locator("[data-chat-scroll]")).toBeVisible();
    } catch (error) {
      console.error(await page.locator("body").innerText(), calls.errors);
      throw error;
    }
  };
  const menu = () => page.locator("[data-chat-header]").getByRole("button", { name: "More actions", exact: true }).click();
  const clearItem = () => page.getByRole("menuitem", { name: "Clear context", exact: true });
  const clear = async () => {
    await menu();
    await page.getByRole("menuitem", { name: "Context", exact: true }).click();
    await clearItem().click();
  };
  const confirm = () => page.getByRole("dialog").getByRole("button", { name: "Stop and clear" }).click();
  const earlier = page.getByRole("button", { name: "Show earlier history" });
  const shot = name => page.screenshot({ path: join(output, name + "-" + theme + ".png"), animations: "disabled" });
  const verifyZero = (label) => {
    assert.equal(calls.oldBodies, 0, label + " body");
    assert.equal(calls.oldIndexes, 0, label + " index");
    results.push({ theme, label, bodyReads: calls.body, indexReads: calls.index, wsWatches: calls.watches, oldBodies: 0, oldIndexes: 0 });
  };
  return { context, page, state, turnId, calls, open, menu, clearItem, clear, confirm, earlier, shot, verifyZero };
}

try {
  for (const theme of ["light", "dark"]) {
    const f = await fixture(theme, { cleared: true, withItems: true });
    await f.open();
    await expect(f.page.getByText("Current question 3", { exact: true })).toBeVisible();
    await expect.poll(() => f.calls.index).toBeGreaterThan(0);
    await expect.poll(() => f.calls.watches).toBeGreaterThan(0);
    f.verifyZero("cold open");
    await f.page.locator('aside a[href="' + ordinaryPath + '"]').first().click();
    await expect(f.page).toHaveURL(new URL(ordinaryPath, base).href);
    await f.menu();
    await expect(f.clearItem()).toHaveCount(0);
    await f.page.keyboard.press("Escape");
    const before = f.calls.body;
    await f.page.locator('aside a[href="' + directionPath + '"]').first().click();
    await expect(f.page.getByText("Current question 3", { exact: true })).toBeVisible();
    await expect.poll(() => f.calls.body).toBeGreaterThan(before);
    f.verifyZero("warm open");
    assert.deepEqual(f.calls.errors, []);
    await f.context.close();

    const g = await fixture(theme);
    await g.open();
    await expect(g.page.getByText("Earlier question 3", { exact: true })).toBeVisible();
    await expect(g.page.getByText("Earlier direction note", { exact: true })).toBeVisible();
    await expect.poll(() => g.calls.segments).toBeGreaterThan(0);
    for (const [mode, copy] of [["expired", /confirmation expired/], ["changed", /current turn changed/], ["pending", /waiting question or permission request/]]) {
      g.state.mode = mode;
      const segments = g.calls.segments;
      await g.clear();
      if (mode !== "pending") {
        await expect(g.page.getByRole("dialog")).toContainText(g.turnId());
        await g.confirm();
      }
      const refusal = g.page.getByText(copy);
      await expect(refusal).toBeVisible();
      if (mode !== "pending") await expect(refusal).toContainText(g.turnId());
      await expect.poll(() => g.calls.segments).toBeGreaterThan(segments);
      await expect(g.page.getByText("Earlier question 3", { exact: true })).toBeVisible();
      await refusal.locator("..").getByRole("button", { name: "Close", exact: true }).click();
    }
    g.state.mode = "busy";
    const composer = g.page.locator("textarea").last();
    await composer.fill("/clear");
    await expect(g.page.getByText("/clear", { exact: true }).first()).toBeVisible();
    await composer.press("Control+Enter");
    await expect(g.page.getByRole("dialog")).toContainText(g.turnId());
    await g.shot("confirm");
    await g.confirm();
    await expect(g.earlier).toBeVisible();
    assert.deepEqual(g.calls.writes.slice(-3), [g.calls.writes.at(-3),
      { ...g.calls.writes.at(-3), confirmation_token: "proof-" + g.turnId() },
      { ...g.calls.writes.at(-3), confirmation_token: "proof-" + g.turnId() }]);
    assert.equal(g.calls.messages, 0, "clear never goes to the model");
    assert.equal(g.state.poll, true);
    await g.page.locator('aside a[href="' + ordinaryPath + '"]').first().click();
    await g.page.locator('aside a[href="' + directionPath + '"]').first().click();
    await expect(g.earlier).toBeVisible();
    await expect(g.page.getByText("Earlier question 3", { exact: true })).toHaveCount(0);
    await expect(g.page.getByText("Earlier direction note", { exact: true })).toHaveCount(0);
    g.verifyZero("first reopen after clear");
    await g.shot("empty");
    await g.earlier.click();
    await expect(g.page.getByText("Earlier question 3", { exact: true })).toBeVisible();
    await expect(g.page.getByText("Another earlier direction note", { exact: true })).toBeVisible();
    await expect.poll(() => g.calls.oldIndexes).toBeGreaterThan(0);
    assert.ok(g.calls.oldBodies > 0 && g.calls.feed.some(read => read.expand && read.next));
    await g.shot("earlier");
    await g.open(directionPath + "?at=" + encodeURIComponent(old[1].id));
    await expect(g.page.locator("[data-chat-context-window]")).toBeVisible();
    await expect(g.page.getByText("Earlier reply 1", { exact: true })).toBeVisible();
    assert.deepEqual(g.calls.errors, []);
    results.push({ theme, confirmations: ["expired", "changed", "pending", "busy"], continuedFeed: true, expandedIndex: true, oldDeepLink: true });
    await g.context.close();
  }
  const idle = await fixture("light");
  await idle.open();
  await expect(idle.page.getByText("Earlier question 3", { exact: true })).toBeVisible();
  await expect.poll(() => idle.calls.segments).toBeGreaterThan(0);
  idle.state.mode = "busy";
  await idle.clear();
  const dialog = idle.page.getByRole("dialog");
  await expect(dialog).toContainText(idle.turnId());
  await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
  await expect(dialog).toHaveCount(0);
  assert.equal(idle.calls.writes.length, 1, "cancelling the confirmation sends no interruption proof");
  idle.state.mode = "idle";
  await idle.clear();
  await expect(idle.earlier).toBeVisible();
  await expect(dialog).toHaveCount(0);
  assert.equal(idle.calls.writes.length, 2);
  assert.notEqual(idle.calls.writes[0].operation_id, idle.calls.writes[1].operation_id);
  assert.equal(idle.calls.writes[1].confirmation_token, undefined);
  results.push({ cancelled: true, idleClear: true });
  await idle.context.close();
  for (const options of [{ feature: false }, { supported: false }]) {
    const f = await fixture("light", options);
    await f.open();
    await expect(f.page.getByText("Earlier question 3", { exact: true })).toBeVisible();
    if (options.supported === false) await expect.poll(() => f.calls.segments).toBeGreaterThan(0);
    await f.menu();
    await expect(f.clearItem()).toHaveCount(0);
    if (options.feature === false) assert.equal(f.calls.segments, 0);
    await f.context.close();
  }
  console.log("Direction clear Chromium (11 scenario groups) passed");
} finally {
  await browser.close();
  await writeFile(join(output, "chromium-results.json"), JSON.stringify(results, null, 2));
}
