import assert from "node:assert/strict";
import test from "node:test";
import { EntryPreferences } from "../src/entry-preferences.js";
import { liveMenu, parseLive, startsLive } from "../src/live.js";
import { LIVE, SHORTCUTS, TRAY, UPDATE } from "../src/shell-actions.js";
import { openDesktop, trayLabels, trayTemplate } from "../src/tray-menu.js";
import { updateMenu } from "../src/update-state.js";

const labels = {
  call: "Call", startMeeting: "Start", onCall: "On call", mute: "Mute", unmute: "Unmute",
  hangUp: "Hang up", recording: "Recording", stopRecording: "Stop",
};
const offers = { call: true, meeting: true };

test("every start follows exactly its registered preference and page offer", async () => {
  const entries = new EntryPreferences("darwin", { update: async () => {} });
  assert.deepEqual(entries.settings(), Object.entries(SHORTCUTS).map(([key, item]) => ({ key, ...item, enabled: false })));
  for (const { key } of entries.settings()) {
    await entries.setShortcut(key, true);
    const expected = Object.entries(LIVE).filter(([, p]) => "tray" in p && p.tray === key).map(([id]) => id);
    const starts = liveMenu({ offers }, labels, entries).map(item => item.action);
    assert.deepEqual(starts, expected, key);
    assert.ok(starts.every(action => action && startsLive(action)));
    assert.deepEqual(liveMenu(parseLive({}), labels, entries), []);
    await entries.setShortcut(key, false);
    assert.deepEqual(liveMenu({ offers }, labels, entries), []);
  }
});

test("turning every shortcut and the island off leaves open, recovery, live controls, update and quit operable", async () => {
  const entries = new EntryPreferences("darwin", { update: async () => {} }, { island: true });
  for (const { key } of entries.settings()) await entries.setShortcut(key, false);
  await entries.setIsland(false);
  const active = parseLive({ offers, call: { name: "Persona" }, recording: { name: "Meeting" } });
  const events: string[] = [];
  let window: Parameters<typeof openDesktop>[0];
  let connect: Parameters<typeof openDesktop>[1];
  const setup = async () => { events.push("setup"); };
  const menu = trayTemplate(trayLabels({}), updateMenu({ phase: "idle", notice: "failed", manual: false }, {}), {
    open: () => openDesktop(window, connect, setup),
    quit: () => events.push("quit"),
    update: action => events.push(action),
    live: action => events.push(action),
  }, liveMenu(active, labels, entries));
  for (const item of menu) {
    if (!item.click) continue;
    assert.notEqual(item.visible, false);
    assert.notEqual(item.enabled, false);
    Reflect.apply(item.click, undefined, []);
  }
  assert.deepEqual(events, ["setup", "mute", "hang-up", "stop-recording", "check", "quit"]);
  const open = menu[0]!.click!;
  connect = async () => { events.push("retry"); throw new Error("offline"); };
  Reflect.apply(open, undefined, []);
  await Promise.resolve();
  assert.deepEqual(events.slice(-2), ["retry", "setup"]);
  window = { isDestroyed: () => false, show: () => events.push("show"), focus: () => events.push("focus") };
  Reflect.apply(open, undefined, []);
  assert.deepEqual(events.slice(-2), ["show", "focus"]);
});

// Independent invariants. Even a matching change to the preference and its host must not hide a required control.
function checkRequired(shortcuts: string[], live: Record<string, { tray?: string; island?: string }>) {
  const controls = ["connect", "recover", "retry", "reload", "forceReload", ...Object.keys(TRAY), ...Object.keys(UPDATE)];
  for (const id of [...controls, ...Object.keys(live).filter(id => live[id]?.island)]) {
    assert.ok(!shortcuts.includes(id), id + " cannot be optional");
  }
  for (const id of ["mute", "unmute", "hang-up", "stop-recording"]) assert.equal(live[id]?.tray, "required", id);
}

test("required controls cannot be reclassified as shortcuts", () => {
  const keys = Object.keys(SHORTCUTS);
  checkRequired(keys, LIVE);
  for (const id of ["open", "quit", "connect", "retry", "reload", "restart"]) {
    assert.throws(() => checkRequired([...keys, id], LIVE), /cannot be optional/);
  }
  assert.throws(() => checkRequired(keys, { ...LIVE, "stop-recording": { tray: "trayMeeting" } }), /stop-recording/);
});
