// The page's voice call: at most one at a time, shown by the conversation page that started it (docs/assistant/voice.md
// 6.3, 6.5; docs/web/web.md "Voice chat"). A new call ends the one before; leaving the conversation keeps it (#20622: as on
// the iPhone, nothing in the app ends a call): the call is detached, the shell's live strip shows it on every page, and
// the conversation's page takes it back when it opens again. Closing or reloading the tab ends it (and asks first while
// it is live); a hidden tab keeps it (desktop multitasking) unless the browser suspends its audio. ChatView reads only
// whether a call is on here; the bar and the thread's tail read the call itself.
//
// This is the first screen's part: the store, its hooks and what the page's buttons call. The call's own code (the
// conversation, its audio, uplink and resampling: call-stack.ts) is a chunk of its own, imported when the page's first
// call starts, together with the page's parts for it (`ui`); until then the call's types are all this module takes from it.
import { useSyncExternalStore } from "react";
import { reportBoundary } from "../../lib/error-hook";
import { sameManager } from "../../lib/manager-choice";
import type { OutboundCallContextPacket } from "../../lib/voice-request";
import { closeContexts, openContexts, type VoiceContexts } from "./audio-contexts";
import { showOutside } from "./outside";
import type { VoiceConversation, VoiceDeps, VoiceSnapshot } from "./conversation";
import { DEFAULT_OUTPUT_RATE, type VoiceLine } from "./wire";

type CallStack = typeof import("./call-stack");

/** Which conversation page a call belongs to: the conversation, and the page that started it (the same conversation
 *  can be open twice, as a page and in a side panel; leaving one must not end the other's call). */
export interface VoiceOwner {
  mid: string;
  sid: string;
  owner: string;
}

interface Current {
  call: VoiceConversation;
  /** The page showing it; null while no page does (the page left the conversation): the live strip shows it then. */
  owner: string | null;
  /** Who it talks to, as the page that started it named them (the live strip's words). */
  label: string;
  /** When it started (ms), for the live strip's clock. */
  since: number;
  /** Whether it ended: changes only as it ends or is picked up again, so the page swaps the bar and the composer
   *  without drawing again on every caption. */
  over: boolean;
}

let current: Current | null = null;
/** The call's code once it is in; `loading` while it comes (a failed load is not kept: the next start asks again). */
let stack: CallStack | null = null;
let loading: Promise<CallStack> | null = null;
const listeners = new Set<() => void>();
/** Told of every change of the current call too (its captions, runs, the card it asks about). */
const deep = new Set<() => void>();
let unwatch: (() => void) | null = null;

function emit() {
  guardLeaving();
  syncOutside();
  listeners.forEach((l) => l());
}

/** The tab title, the media controls and the picture-in-picture window follow the live call (outside.ts, #20700). */
function syncOutside() {
  const c = current && !current.over ? current : null;
  showOutside(c && { call: c.call, label: c.label, since: c.since, end: () => voiceCalls.end() });
}

/** While a call is live, closing or reloading the tab asks first (the browser's own words); only then, since a page with
 *  the handler loses the browser's back-forward cache. */
function leaving(e: BeforeUnloadEvent) {
  e.preventDefault();
  e.returnValue = "";
}
let guarded = false;
function guardLeaving() {
  if (typeof window === "undefined") return;
  const live = Boolean(current && !current.over);
  if (live === guarded) return;
  guarded = live;
  if (live) window.addEventListener("beforeunload", leaving);
  else window.removeEventListener("beforeunload", leaving);
}

function setCurrent(next: Current | null) {
  unwatch?.();
  unwatch = null;
  current = next;
  if (next) {
    unwatch = next.call.subscribe(() => {
      deep.forEach((l) => l());
      if (current?.call === next.call && !next.call.over) syncOutside();
      if (current?.call !== next.call || current.over === next.call.over) return;
      current = { ...current, over: next.call.over };
      // a call that ended by the user's own doing leaves nothing behind (the call's code is in: it made this call)
      const phase = next.call.getSnapshot().phase;
      if (phase.kind === "ended" && stack?.endedByUser(phase.end)) setCurrent(null);
      emit();
    });
  }
  emit();
}

/** `ui`: the page's own code for a call (its bar, chat/VoiceCall.tsx), loaded with the call's: the first call
 *  is on only once both are in, so the bar draws at once in the composer's place. `contexts`: the audio an earlier click
 *  made for this call (a call pressed on the new-conversation page, dialing.ts), the call's own from then on. */
type Start = VoiceOwner & { extensionID: string; manager?: string; recent: VoiceLine[]; label: string; callID?: string; contextPacket?: OutboundCallContextPacket; deps?: VoiceDeps; ui?: () => Promise<unknown>; contexts?: VoiceContexts };

function loadStack(ui?: () => Promise<unknown>): Promise<CallStack> {
  return (loading ??= Promise.all([import("./call-stack"), ui?.()]).then(
    ([m]) => (stack = m),
    (e: unknown) => {
      loading = null;
      throw e;
    },
  ));
}

/** The page's first start while the call's code loads: what was tapped, and the audio contexts the click made. */
interface Pending {
  start: Start;
  contexts?: VoiceContexts;
  done: Promise<VoiceConversation | null>;
}

let pending: Pending | null = null;

/** The pending start goes (the page left, the call was ended, another start took its place): it starts nothing. */
function dropPending() {
  if (pending?.contexts) closeContexts(pending.contexts);
  pending = null;
}

function startNow(s: CallStack, o: Start, contexts?: VoiceContexts): VoiceConversation {
  if (current) {
    const c = current.call;
    if (c.mid === o.mid && c.sid === o.sid && c.extensionID === o.extensionID && sameManager(c.manager, o.manager) && current.owner === o.owner) {
      // audio made for this start goes unused: the call has its own
      const unused = contexts ?? o.contexts;
      if (unused) closeContexts(unused);
      if (c.over) void c.restart();
      return c;
    }
    c.end({ kind: "replaced" });
    setCurrent(null);
  }
  const call = new s.VoiceConversation({ mid: o.mid, sid: o.sid, extensionID: o.extensionID, manager: o.manager, recent: o.recent, callID: o.callID, contextPacket: o.contextPacket, deps: o.deps ?? s.browserDeps(o.mid, o.sid, o.extensionID, contexts ?? o.contexts, o.manager) });
  setCurrent({ call, owner: o.owner, label: o.label, since: Date.now(), over: false });
  void call.begin();
  return call;
}

export const voiceCalls = {
  /** Starts a call on `o`'s conversation (synchronously up to its audio: call it inside the click). The same page's
   *  ended call is picked up again; any other call ends first. The page's first call waits for the call's code: the
   *  click makes the audio contexts (a browser starts audio only from a gesture) and the call starts with them once the
   *  code is in; a second tap meanwhile is the same start. Settles with the call, or null when none started (the page
   *  left, another start took its place, or the code would not load: reported, and the next tap tries again). */
  start(o: Start): Promise<VoiceConversation | null> {
    if (stack) return Promise.resolve(startNow(stack, o));
    if (pending && samePage(pending.start, o) && pending.start.extensionID === o.extensionID && sameManager(pending.start.manager, o.manager)) {
      // the same start, already on its way with audio of its own: what this one was handed is not needed
      if (o.contexts) closeContexts(o.contexts);
      return pending.done;
    }
    dropPending();
    const mine: Pending = { start: o, contexts: o.deps ? undefined : o.contexts ?? openContexts(DEFAULT_OUTPUT_RATE), done: Promise.resolve(null) };
    pending = mine;
    mine.done = loadStack(o.ui).then(
      (s) => {
        if (pending !== mine) return null;
        pending = null;
        return startNow(s, o, mine.contexts);
      },
      (e: unknown) => {
        if (pending !== mine) return null;
        dropPending();
        // the chunk would not load (offline, or the hub was redeployed under the page): a warning, as a lazy overlay's
        reportBoundary(e, "voice_call", true);
        return null;
      },
    );
    return mine.done;
  },

  /** Fetches the call's code and `ui` ahead of a start that waits for something else first (a conversation being
   *  opened for it), so that start is on at once. A failed load is the start's to report. */
  preload(ui?: () => Promise<unknown>) {
    loadStack(ui).catch(() => {});
  },

  /** End tapped: ends the call, whichever page shows it. */
  end() {
    dropPending();
    current?.call.end({ kind: "user" });
    setCurrent(null);
  },

  /** Continue / Retry on the ended call of this page (inside the click: it makes the audio again). */
  resume(o: VoiceOwner) {
    if (current && bound(current, o) && current.call.over) void current.call.restart();
  },

  /** The page left the conversation (another one, another page): its live call goes on, detached, and the live strip
   *  shows it; an ended call's Continue row goes with the page; a first call still waiting for its code never starts. */
  leave(o: VoiceOwner) {
    if (pending && samePage(pending.start, o)) dropPending();
    if (!current || !bound(current, o)) return;
    if (current.call.over) return setCurrent(null);
    current = { ...current, owner: null };
    emit();
  },

  /** A page showing `o`'s conversation opened: it takes a detached call to that conversation back (its bar, its
   *  captions), and the live strip goes. */
  adopt(o: VoiceOwner) {
    if (!current || current.owner !== null || current.call.mid !== o.mid || current.call.sid !== o.sid) return;
    current = { ...current, owner: o.owner };
    emit();
  },

  /** The live strip's ✕ on a detached call that ended by itself. */
  dismiss() {
    if (current && current.owner === null && current.call.over) setCurrent(null);
  },

  /** Who the current call talks to while it is live, for the question before another one replaces it; null when none
   *  is live. */
  get liveLabel(): string | null {
    return current && !current.call.over ? current.label : null;
  },

  /** The call bound to this page, live or ended. */
  callOn(o: VoiceOwner): VoiceConversation | null {
    return current && bound(current, o) ? current.call : null;
  },

  /** Any call now (the tests, and the tab closing). */
  get current(): VoiceConversation | null {
    return current?.call ?? null;
  },
};

/** The call no page shows (its page left the conversation), live or ended by itself: what the live strip draws. */
export interface DetachedCall {
  call: VoiceConversation;
  label: string;
  since: number;
  over: boolean;
}

/** The detached call, if any (changes as calls start, end, leave or come back, not as they talk). */
export function useDetachedCall(): DetachedCall | null {
  const get = () => (current && current.owner === null ? current : null);
  return useSyncExternalStore(subscribe, get, get);
}

function bound(c: Current, o: VoiceOwner): boolean {
  return c.call.mid === o.mid && c.call.sid === o.sid && c.owner === o.owner;
}

function samePage(a: VoiceOwner, b: VoiceOwner): boolean {
  return a.mid === b.mid && a.sid === b.sid && a.owner === b.owner;
}

if (typeof window !== "undefined") {
  // closing or reloading the tab: hang up properly rather than leave the extension to notice a dead socket
  window.addEventListener("pagehide", () => {
    dropPending();
    current?.call.end({ kind: "left" });
  });
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}

/** Whether this page has a call: "live", "ended" (its Continue row), or null. Changes only as a call starts, ends or
 *  picks up again. */
export function useVoiceState(o: VoiceOwner): "live" | "ended" | null {
  const get = () => (current && bound(current, o) ? (current.over ? "ended" : "live") : null);
  return useSyncExternalStore(subscribe, get, get);
}

/** The call bound to this page (changes as calls come and go, not as they talk). */
export function useVoiceCall(o: VoiceOwner): VoiceConversation | null {
  const get = () => (current && bound(current, o) ? current.call : null);
  return useSyncExternalStore(subscribe, get, get);
}

const NONE = { subscribe: () => () => {}, getSnapshot: () => null };

/** What the call says now (every caption, run and state): only the bar and the thread's tail read it. */
export function useVoiceSnapshot(call: VoiceConversation | null): VoiceSnapshot | null {
  const src = call ?? NONE;
  return useSyncExternalStore(src.subscribe, src.getSnapshot, src.getSnapshot);
}

/** Whether the voice is asking this card's question now (the `ask` frame): the card says so, so a click and an answer
 *  said aloud are not taken for two questions (docs/assistant/voice.md 1.2 H). */
export function useVoiceAsking(ix: { id: string; machine_id: string; session_id: string }): boolean {
  const get = () => {
    const call = current?.call;
    if (!call || call.over || call.mid !== ix.machine_id || call.sid !== ix.session_id) return false;
    return call.getSnapshot().askingID === ix.id;
  };
  return useSyncExternalStore(subscribeDeep, get, get);
}

function subscribeDeep(l: () => void) {
  listeners.add(l);
  deep.add(l);
  return () => {
    listeners.delete(l);
    deep.delete(l);
  };
}
