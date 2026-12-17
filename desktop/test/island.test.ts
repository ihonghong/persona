import { EntryPreferences } from "../src/entry-preferences.js";
import assert from "node:assert/strict";
import { EventEmitter } from "node:events";
import { registerHooks } from "node:module";
import test from "node:test";
import { ISLAND_ROWS, ISLAND_SIDE, ISLAND_WINDOW, LIST_WIDTH, NOTCH_WIDTH, ROW_HEIGHT, hasNotch, islandDisplay, islandRect, islandSides, islandState } from "../src/island-model.js";
import { ISLAND_URL, islandFile } from "../src/island-page.js";

const row = (n: number, extra: Record<string, unknown> = {}) => ({ title: `Example agent ${n}`, state: "working", label: "Working", line: "", route: `/s/computer/session-${n}`, ...extra });

test("the island takes only a well-formed state from the web", () => {
  assert.equal(islandState(undefined), undefined);
  assert.equal(islandState("3"), undefined);
  assert.equal(islandState([]), undefined);
  const s = islandState({
    needsYou: 2, working: -1, unread: 1.5, summary: "  2 need you\n",
    rows: [
      row(1, { state: "needs_you", title: "  A   question \n", line: "Has a question: which framework?" }),
      row(2, { route: "https://other.example/s/computer/x" }),
      row(3, { route: "//other.example/x" }),
      row(4, { state: "idle" }),
      row(5, { title: " " }),
      "not a row",
      row(6), row(7), row(8), row(9), row(10), row(11),
    ],
  });
  assert.ok(s);
  assert.deepEqual([s.needsYou, s.working, s.unread, s.summary], [2, 0, 0, "2 need you"]);
  assert.equal(s.rows.length, ISLAND_ROWS);
  assert.deepEqual(s.rows[0], { title: "A question", state: "needs_you", label: "Working", line: "Has a question: which framework?", route: "/s/computer/session-1" });
  assert.deepEqual(s.rows.map(r => r.route), ["/s/computer/session-1", "/s/computer/session-6", "/s/computer/session-7", "/s/computer/session-8", "/s/computer/session-9"]);
});

test("the pill shows the most urgent category on the left and the next one on the right, as the iPhone's preset A", () => {
  const sides = (needsYou: number, working: number, unread: number) =>
    islandSides({ needsYou, working, unread, rows: [], summary: "" }).map(s => s && `${s.category}:${s.count}`);
  assert.deepEqual(sides(2, 3, 1), ["needs_you:2", "working:3"]);
  assert.deepEqual(sides(0, 3, 1), ["working:3", "unread:1"]);
  assert.deepEqual(sides(2, 0, 1), ["needs_you:2", "unread:1"]);
  assert.deepEqual(sides(0, 0, 4), ["unread:4", undefined]);
  assert.deepEqual(sides(0, 0, 0), [undefined, undefined]);
});

test("the island sits around the notch of the built-in display, or as a pill at the top center without one", () => {
  const macbook = { bounds: { x: 0, y: 0, width: 1512, height: 982 }, workArea: { x: 0, y: 38, width: 1512, height: 944 }, internal: true };
  const external = { bounds: { x: 1512, y: -200, width: 2560, height: 1440 }, workArea: { x: 1512, y: -175, width: 2560, height: 1415 }, internal: false };
  assert.equal(hasNotch(macbook), true);
  assert.equal(hasNotch(external), false);
  assert.equal(hasNotch({ ...macbook, workArea: { ...macbook.workArea, y: 24 } }), false); // a MacBook without a notch
  assert.equal(islandDisplay([external, macbook], external), macbook);
  assert.equal(islandDisplay([external], external), external);

  const closed = islandRect(macbook, false, 3);
  assert.deepEqual(closed, { x: Math.round((1512 - NOTCH_WIDTH - 2 * ISLAND_SIDE) / 2), y: 0, width: NOTCH_WIDTH + 2 * ISLAND_SIDE, height: 38 });
  const open = islandRect(macbook, true, 3);
  assert.deepEqual(open, { x: closed.x, y: 0, width: LIST_WIDTH, height: 38 + 3 * ROW_HEIGHT + 14 });

  const pill = islandRect(external, false, 0);
  assert.deepEqual(pill, { x: 1512 + Math.round((2560 - 2 * ISLAND_SIDE) / 2), y: -200, width: 2 * ISLAND_SIDE, height: 25 });
  const pillOpen = islandRect(external, true, 2);
  assert.deepEqual(pillOpen, { x: 1512 + Math.round((2560 - LIST_WIDTH) / 2), y: -200, width: LIST_WIDTH, height: 25 + 2 * ROW_HEIGHT + 14 });
});

test("opening the island around a notch only grows it downward: it covers no more of the menu bar than the pill (#16301)", () => {
  // built-in notched displays of three sizes, with menu bars of 33 to 38 pt
  for (const [width, height, bar] of [[1512, 982, 38], [1728, 1117, 33], [1470, 956, 37]] as const) {
    const d = { bounds: { x: 0, y: 0, width, height }, workArea: { x: 0, y: bar, width, height: height - bar }, internal: true };
    const closed = islandRect(d, false, 0);
    for (let rows = 1; rows <= ISLAND_ROWS; rows++) {
      const open = islandRect(d, true, rows);
      assert.deepEqual([open.x, open.y, open.width], [closed.x, closed.y, closed.width], `${width} pt, ${rows} rows`);
      assert.equal(open.height, bar + rows * ROW_HEIGHT + 14);
    }
  }
});

test("the island's window has no title bar style, so macOS leaves its corners square at the top of the screen (#16301)", () => {
  // Electron keeps a frameless window titled unless roundedCorners is false, and macOS rounds a titled window's corners
  assert.equal(ISLAND_WINDOW.frame, false);
  assert.equal(ISLAND_WINDOW.roundedCorners, false);
  assert.equal(ISLAND_WINDOW.transparent, true);
  assert.equal(ISLAND_WINDOW.hasShadow, false);
  assert.equal(ISLAND_WINDOW.focusable, false);
  assert.equal(ISLAND_WINDOW.type, "panel");
});

test("the island's scheme serves its page's three files and nothing else", () => {
  assert.equal(ISLAND_URL, "persona-island://app/island.html");
  for (const name of ["island.html", "island.css", "island.cjs"]) {
    const file = islandFile(`persona-island://app/${name}`);
    assert.ok(file?.startsWith("file://") && file.endsWith(`/island/${name}`), `${name}: ${file}`);
    assert.equal(islandFile(`persona-island://app/${name}`, "HEAD"), file);
  }
  assert.equal(islandFile(ISLAND_URL, "POST"), undefined);
  for (const raw of [
    "persona-island://app/island-preload.cjs", "persona-island://app/main.js", "persona-island://app/locales/en.json",
    "persona-island://app/", "persona-island://app/island/island.html", "persona-island://app/../main.js",
    "persona-island://app/%2e%2e/main.js", "persona-island://app/island%2Ehtml", "persona-island://app/..\\main.js",
    "persona-island://other/island.html", "persona-island://app:1/island.html", "persona-island://someone@app/island.html",
    "persona-island://app/island.html?x=1", "persona-island://app/island.html#top", "persona-setup://app/island.html",
    "file:///island.html", "https://app/island.html", "not a url",
  ]) assert.equal(islandFile(raw), undefined, raw);
});

const islandChoice = (island: boolean) => new EntryPreferences("darwin", { update: async () => {} }, { island });
const ISLAND_STUB_KEY = "__personaIslandElectronStub";
let islandCaseSeq = 0;

interface StubIslandFrame {
  detached?: boolean;
}

interface StubIslandWindow extends EventEmitter {
  destroyed: boolean;
  visible: boolean;
  views: unknown[];
  webContents: EventEmitter & {
    mainFrame: StubIslandFrame | null;
    destroyed: boolean;
    isDestroyed(): boolean;
    setWindowOpenHandler(fn: unknown): void;
    send(channel: string, payload: unknown): void;
  };
  isDestroyed(): boolean;
  isVisible(): boolean;
  setAlwaysOnTop(): void;
  setVisibleOnAllWorkspaces(): void;
  setBounds(): void;
  hide(): void;
  showInactive(): void;
  destroy(): void;
  loadURL(url: string): Promise<void>;
}

async function createIslandHarness(t: test.TestContext, opts: { rejectLoadOnDestroy?: boolean } = {}) {
  const origPlatform = Object.getOwnPropertyDescriptor(process, "platform");
  Object.defineProperty(process, "platform", { value: "darwin", configurable: true });

  const screen = Object.assign(new EventEmitter(), {
    getAllDisplays: () => [{ bounds: { x: 0, y: 0, width: 1512, height: 982 }, workArea: { x: 0, y: 38, width: 1512, height: 944 }, internal: true }],
    getPrimaryDisplay: () => ({ bounds: { x: 0, y: 0, width: 1512, height: 982 }, workArea: { x: 0, y: 38, width: 1512, height: 944 }, internal: true }),
  });
  const ipcMain = new EventEmitter();
  const windows: StubIslandWindow[] = [];

  class FakeBrowserWindow extends EventEmitter {
    destroyed = false;
    visible = false;
    views: unknown[] = [];
    private rejectLoad: ((err: Error) => void) | undefined;
    webContents: StubIslandWindow["webContents"];
    constructor() {
      super();
      let currentMainFrame: StubIslandFrame | null = { detached: false };
      const wc = Object.assign(new EventEmitter(), {
        destroyed: false,
        isDestroyed() { return wc.destroyed; },
        setWindowOpenHandler() {},
        send: (_channel: string, payload: unknown) => {
          if (wc.destroyed) throw new TypeError("Object has been destroyed");
          this.views.push(payload);
        },
      });
      Object.defineProperty(wc, "mainFrame", {
        enumerable: true,
        get() {
          if (wc.destroyed) throw new TypeError("Object has been destroyed");
          return currentMainFrame;
        },
        set(value: StubIslandFrame | null) {
          currentMainFrame = value;
        },
      });
      this.webContents = wc as unknown as StubIslandWindow["webContents"];
      windows.push(this as unknown as StubIslandWindow);
    }
    isDestroyed() { return this.destroyed; }
    isVisible() { return this.visible; }
    setAlwaysOnTop() {}
    setVisibleOnAllWorkspaces() {}
    setBounds() {}
    hide() { this.visible = false; }
    showInactive() { this.visible = true; }
    destroy() {
      if (this.destroyed) return;
      this.destroyed = true;
      const reject = this.rejectLoad;
      this.rejectLoad = undefined;
      if (reject) reject(Object.assign(new Error("ERR_ABORTED"), { code: "ERR_ABORTED" }));
      this.emit("closed");
    }
    loadURL() {
      if (opts.rejectLoadOnDestroy) {
        return new Promise<void>((_resolve, reject) => { this.rejectLoad = reject; });
      }
      return Promise.resolve();
    }
  }

  const electronStub = {
    BrowserWindow: FakeBrowserWindow,
    ipcMain,
    net: { fetch: () => Promise.resolve(new Response("")) },
    protocol: { handle: () => {} },
    screen,
  };
  (globalThis as Record<string, unknown>)[ISLAND_STUB_KEY] = electronStub;

  const caseId = ++islandCaseSeq;
  const virtualUrl = `virtual:electron-island-stub?case=${caseId}`;
  const hooks = registerHooks({
    resolve(specifier, context, nextResolve) {
      if (specifier === "electron") return { url: virtualUrl, shortCircuit: true };
      return nextResolve(specifier, context);
    },
    load(url, context, nextLoad) {
      if (url === virtualUrl) {
        return {
          format: "module",
          shortCircuit: true,
          source: `const s = globalThis[${JSON.stringify(ISLAND_STUB_KEY)}];
export const BrowserWindow = s.BrowserWindow;
export const ipcMain = s.ipcMain;
export const net = s.net;
export const protocol = s.protocol;
export const screen = s.screen;`,
        };
      }
      return nextLoad(url, context);
    },
  });

  const opened: string[] = [];
  const mod = await import(`../src/island.js?case=${caseId}`) as typeof import("../src/island.js");
  const actions: [string, string | undefined][] = [];
  const island = new mod.NotchIsland(route => { opened.push(route); }, (action, id) => actions.push([action, id]));

  t.after(() => {
    island.applyPreference(islandChoice(false));
    hooks.deregister();
    delete (globalThis as Record<string, unknown>)[ISLAND_STUB_KEY];
    if (origPlatform) Object.defineProperty(process, "platform", origPlatform);
  });

  const ownEvent = (w: StubIslandWindow) => ({ sender: w.webContents, senderFrame: w.webContents.mainFrame });
  return { island, screen, ipcMain, windows, opened, actions, ownEvent };
}

test("NotchIsland cleans up screen/IPC listeners and open state when its window closes externally", async (t) => {
  const { island, screen, ipcMain, windows, ownEvent } = await createIslandHarness(t);
  island.setState({ needsYou: 1, rows: [row(1)] }, 1);
  island.applyPreference(islandChoice(true));
  const w1 = windows[0];
  assert.ok(w1);
  assert.equal(screen.listenerCount("display-metrics-changed"), 1);
  assert.equal(ipcMain.listenerCount("island:hover"), 1);

  // Open list and arm the closing timer, then simulate an external window close.
  ipcMain.emit("island:hover", ownEvent(w1), true);
  ipcMain.emit("island:hover", ownEvent(w1), false);
  w1.destroyed = true;
  w1.emit("closed");

  assert.equal(screen.listenerCount("display-metrics-changed"), 0, "external close must remove display-metrics-changed listener");
  assert.equal(screen.listenerCount("display-added"), 0, "external close must remove display-added listener");
  assert.equal(screen.listenerCount("display-removed"), 0, "external close must remove display-removed listener");
  assert.equal(ipcMain.listenerCount("island:hover"), 0, "external close must remove island:hover listener");
  assert.equal(ipcMain.listenerCount("island:open"), 0, "external close must remove island:open listener");

  // Re-enabling must not duplicate screen listeners and must start closed (not open).
  island.applyPreference(islandChoice(true));
  const w2 = windows[1];
  assert.ok(w2);
  w2.webContents.emit("did-finish-load");
  assert.equal(screen.listenerCount("display-metrics-changed"), 1, "re-enabling must not duplicate screen listeners");
  assert.equal((w2.views.at(-1) as { open?: boolean } | undefined)?.open, false, "re-created island must reset open to false");
});

test("NotchIsland handles loadURL rejection on destroy and reports disabled when window is destroyed", async (t) => {
  const { island, windows } = await createIslandHarness(t, { rejectLoadOnDestroy: true });
  const unhandled: unknown[] = [];
  const onUnhandled = (reason: unknown) => { unhandled.push(reason); };
  process.on("unhandledRejection", onUnhandled);
  t.after(() => process.removeListener("unhandledRejection", onUnhandled));

  island.applyPreference(islandChoice(true));
  island.applyPreference(islandChoice(false));
  await new Promise<void>(resolve => setImmediate(resolve));
  assert.deepEqual(unhandled, [], "destroying while loadURL is pending must not trigger an unhandledRejection");

  island.applyPreference(islandChoice(true));
  const w = windows.at(-1);
  assert.ok(w);
  w.destroyed = true;
  assert.equal(island.status().enabled, false, "status().enabled must be false once window.isDestroyed() is true");
});

test("NotchIsland cancels a pending hover-close timer when a row is clicked", async (t) => {
  const timers: { cleared: boolean; unrefed: boolean }[] = [];
  const origSetTimeout = globalThis.setTimeout;
  const origClearTimeout = globalThis.clearTimeout;
  t.mock.method(globalThis, "setTimeout", ((fn: (...args: unknown[]) => void, ms?: number, ...args: unknown[]) => {
    if (ms === 250) {
      const entry = { cleared: false, unrefed: false, unref() { entry.unrefed = true; return entry; } };
      timers.push(entry);
      return entry as unknown as ReturnType<typeof setTimeout>;
    }
    return origSetTimeout(fn, ms, ...args);
  }) as typeof setTimeout);
  t.mock.method(globalThis, "clearTimeout", ((handle: unknown) => {
    if (handle && typeof handle === "object" && "cleared" in handle) {
      (handle as { cleared: boolean }).cleared = true;
      return;
    }
    origClearTimeout(handle as ReturnType<typeof setTimeout>);
  }) as typeof clearTimeout);

  const { island, ipcMain, windows, opened, ownEvent } = await createIslandHarness(t);
  island.setState({ needsYou: 1, rows: [row(1)] }, 1);
  island.applyPreference(islandChoice(true));
  const w = windows[0];
  assert.ok(w);

  ipcMain.emit("island:hover", ownEvent(w), true);
  ipcMain.emit("island:hover", ownEvent(w), false);
  assert.equal(timers.length, 1);
  assert.equal(timers[0]?.cleared, false);
  assert.equal(timers[0]?.unrefed, true, "closing timer should be unrefed");

  ipcMain.emit("island:open", ownEvent(w), "/s/computer/session-1");
  assert.equal(timers[0]?.cleared, true, "clicking a row must cancel any pending hover-close timer");
  assert.deepEqual(opened, ["/s/computer/session-1"]);
});

test("NotchIsland rejects null and detached senderFrame on IPC channels", async (t) => {
  const { island, ipcMain, windows, opened, ownEvent } = await createIslandHarness(t);
  island.setState({ needsYou: 1, rows: [row(1)] }, 1);
  island.applyPreference(islandChoice(true));
  const w = windows[0];
  assert.ok(w);

  // When both senderFrame and mainFrame are null, null === null must NOT authorize IPC.
  w.webContents.mainFrame = null;
  ipcMain.emit("island:hover", ownEvent(w), true);
  ipcMain.emit("island:open", ownEvent(w), "/s/computer/session-1");
  assert.deepEqual(opened, [], "null senderFrame must not open routes");
  assert.equal((w.views.at(-1) as { open?: boolean } | undefined)?.open, undefined, "null senderFrame must not open hover list");

  // A detached main frame must also be rejected.
  w.webContents.mainFrame = { detached: true };
  ipcMain.emit("island:hover", ownEvent(w), true);
  ipcMain.emit("island:open", ownEvent(w), "/s/computer/session-1");
  assert.deepEqual(opened, [], "detached senderFrame must not open routes");
  assert.equal((w.views.at(-1) as { open?: boolean } | undefined)?.open, undefined, "detached senderFrame must not open hover list");
});

test("NotchIsland guards destroyed webContents across IPC authorization and render() triggers", async (t) => {
  const { island, screen, ipcMain, windows, opened } = await createIslandHarness(t);
  island.setState({ needsYou: 1, rows: [row(1)] }, 1);
  island.applyPreference(islandChoice(true));
  const w = windows[0];
  assert.ok(w);
  const liveFrame = w.webContents.mainFrame;

  // Simulate webContents tearing down before BrowserWindow.isDestroyed() flips to true.
  w.webContents.destroyed = true;

  assert.doesNotThrow(() => {
    ipcMain.emit("island:hover", { sender: w.webContents, senderFrame: liveFrame }, true);
    ipcMain.emit("island:open", { sender: w.webContents, senderFrame: liveFrame }, "/s/computer/session-1");
  }, "IPC handlers must not throw when webContents is destroyed");
  assert.deepEqual(opened, []);

  assert.doesNotThrow(() => {
    island.setState({ needsYou: 2, rows: [row(1), row(2)] }, 1);
    screen.emit("display-metrics-changed");
  }, "render() must not throw when webContents is destroyed");
});

// Calls and meetings on the island (#21418).
import { islandLiveRows, islandView as islandViewOf, islandRect as islandRectOf } from "../src/island-model.js";

const liveWords = { mute: "Mute", unmute: "Unmute", hangUp: "Hang Up", pause: "Pause", resume: "Resume", stop: "Stop Recording", recording: "Recording", paused: "Paused" };
const ringing = { id: "call_ring", title: "Urgent call", body: "Cloud bill running away", answer: "Answer", decline: "Decline" };

test("the island's live rows: a ringing call first, then the call, then the recording, each with its buttons", () => {
  const rows = islandLiveRows({ ring: ringing, call: { name: "Persona", muted: false, since: 1_000 }, recording: { name: "Weekly sync", paused: true } }, liveWords);
  assert.deepEqual(rows.map(r => [r.kind, r.title, r.line, r.buttons.map(b => `${b.label}:${b.action}:${b.tone}`)]), [
    ["ring", "Urgent call", "Cloud bill running away", ["Decline:decline:red", "Answer:answer:green"]],
    ["call", "Persona", "", ["Mute:mute:plain", "Hang Up:hang-up:red"]],
    ["recording", "Weekly sync", "Paused", ["Resume:resume-recording:plain", "Stop Recording:stop-recording:red"]],
  ]);
  assert.equal(rows[1]?.since, 1_000);
  const muted = islandLiveRows({ call: { name: "Persona", muted: true }, recording: { name: "Weekly sync", paused: false } }, liveWords);
  assert.deepEqual(muted.map(r => r.buttons[0]?.action), ["unmute", "pause-recording"]);
  assert.equal(muted[0]?.since, undefined);
  assert.deepEqual(islandLiveRows({}, liveWords), []);
});

test("something live takes the pill's left side, the Agents' most urgent count moving to the right; the list grows by its rows", () => {
  const state = { needsYou: 2, working: 3, unread: 0, rows: [], summary: "" };
  const display = { bounds: { x: 0, y: 0, width: 1512, height: 982 }, workArea: { x: 0, y: 38, width: 1512, height: 944 }, internal: true };
  const plain = islandViewOf(state, display, false);
  assert.equal(plain.liveSide, undefined);
  assert.deepEqual(plain.sides.map(s => s?.category), ["needs_you", "working"]);
  const live = islandLiveRows({ call: { name: "Persona", muted: false, since: 5_000 } }, liveWords);
  const view = islandViewOf(state, display, true, live);
  assert.deepEqual(view.liveSide, { kind: "call", since: 5_000 });
  assert.deepEqual(view.sides.map(s => s?.category), [undefined, "needs_you"]);
  assert.equal(view.live.length, 1);
  assert.equal(islandRectOf(display, true, 3).height - islandRectOf(display, true, 2).height, 48);
});

test("a ringing call cannot open the island without opt-in and the existing choice restores the current rows", async t => {
  const { island, windows, ipcMain } = await createIslandHarness(t);
  island.setLiveWords(liveWords);
  island.setRings([ringing]);
  island.setLive({ offers: { call: true, meeting: true }, call: { name: "Persona", muted: false } });
  const entries = new EntryPreferences("darwin", { update: async () => {} }, { trayCall: true });
  assert.equal(island.applyPreference(entries).enabled, false);
  assert.equal(windows.length, 0);
  assert.equal(ipcMain.listenerCount("island:live"), 0);

  await entries.setIsland(true);
  assert.equal(island.applyPreference(entries).enabled, true);
  const w = windows[0]!;
  w.webContents.emit("did-finish-load");
  assert.equal(w.visible, true);
  const view = w.views.at(-1) as ReturnType<typeof islandViewOf>;
  assert.equal(view.open, true);
  assert.deepEqual(view.live.map(r => r.kind), ["ring", "call"]);
  await entries.setIsland(false);
  assert.equal(island.applyPreference(entries).enabled, false);
  assert.equal(w.destroyed, true);
  island.setRings([ringing]);
  assert.equal(windows.length, 1);
  assert.equal(ipcMain.listenerCount("island:live"), 0);
});

test("island clicks use current session controls even with every shortcut off", async t => {
  const { island, windows, ipcMain, ownEvent, actions } = await createIslandHarness(t);
  island.setLiveWords(liveWords);
  island.setRings([ringing]);
  island.setLive({ offers: { call: true, meeting: true }, recording: { name: "Meeting", paused: false } });
  island.applyPreference(islandChoice(true));
  const event = ownEvent(windows[0]!);
  const click = (id: string) => ipcMain.emit("island:live", event, id);
  for (const id of ["call", "start-meeting", "unknown", "resume-recording", "hang-up"]) click(id);
  assert.deepEqual(actions, []);
  for (const id of ["answer", "open", "pause-recording", "stop-recording"]) click(id);
  assert.deepEqual(actions, [["answer", ringing.id], ["open", undefined], ["pause-recording", undefined], ["stop-recording", undefined]]);
  island.applyPreference(islandChoice(false));
  assert.equal(click("open"), false);
});
