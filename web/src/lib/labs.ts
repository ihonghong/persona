import { uiLabPreference } from "./ui-lab-preferences";
import { localUILabChoice, uiLabStorageKey } from "./labs-catalog";
import { useSyncExternalStore } from "react";
import { useStore } from "./store";

// Settings › Labs' terminal renderer as this browser keeps it (#9877, docs/web/web.md "Labs"). The Labs page shows it
// through the generic configuration form (lib/labs-terminal.ts turns it into a Document). Both terminal views read it
// when they open.
//
// Scope: this browser only (localStorage). GPU support differs per browser and machine, so the choice never reaches the
// hub, another browser, another device or another user, and it grants nothing: it picks between two renderers the page
// already has.
//
// Storage: WebGL keeps the old "1" value. Standard uses "0", which an older build also renders as Standard. With no
// override the current default applies. Unknown values stay in place until a choice replaces them.

export type TerminalRenderer = "standard" | "webgl";
export const DEFAULT_TERMINAL_RENDERER: TerminalRenderer = "webgl";
export const TERMINAL_RENDERER_KEY = "persona.terminal.webgl";

/** Where the value read came from. "invalid": something this build does not recognize was saved (left in place);
 *  "unreadable": this browser does not let the page read its storage. Both read as the default. */
export type LabSource = "default" | "saved" | "invalid" | "unreadable";

export interface LabState<V> {
  value: V;
  source: LabSource;
  /** What is stored, for telling one saved state from another (null: nothing, or unreadable). */
  raw: string | null;
}

export type LabWrite = { ok: true } | { ok: false; reason: "invalid" | "storage" };

/** The renderer chosen, and where that came from. Read it once where a terminal opens. */
export function readTerminalRenderer(): LabState<TerminalRenderer> {
  let raw: string | null;
  try {
    raw = localStorage.getItem(TERMINAL_RENDERER_KEY);
  } catch {
    return { value: DEFAULT_TERMINAL_RENDERER, source: "unreadable", raw: null };
  }
  if (raw === "1") return { value: "webgl", source: "saved", raw };
  if (raw === "0") return { value: "standard", source: "saved", raw };
  return { value: DEFAULT_TERMINAL_RENDERER, source: raw === null ? "default" : "invalid", raw };
}

const listeners = new Set<() => void>();

/** Keeps a renderer as an explicit choice. A value the source does not offer is refused. */
export function writeTerminalRenderer(value: TerminalRenderer): LabWrite {
  if (value === "webgl") return storeTerminalRenderer("1");
  if (value === "standard") return storeTerminalRenderer("0");
  return { ok: false, reason: "invalid" };
}

export function resetTerminalRenderer(): LabWrite {
  return storeTerminalRenderer(null);
}

function storeTerminalRenderer(raw: "0" | "1" | null): LabWrite {
  return storePreference(TERMINAL_RENDERER_KEY, raw, listeners) ? { ok: true } : { ok: false, reason: "storage" };
}

function storePreference(key: string, raw: string | null, subscribers: ReadonlySet<() => void>): boolean {
  try {
    if (raw === null) localStorage.removeItem(key);
    else localStorage.setItem(key, raw);
    if (localStorage.getItem(key) !== raw) return false;
  } catch {
    return false;
  }
  subscribers.forEach((listener) => listener());
  return true;
}

/** Called when the choice may have changed: a write here, or another tab of this browser. */
export function subscribeTerminalRenderer(listener: () => void): () => void {
  return subscribePreference(TERMINAL_RENDERER_KEY, listeners, listener);
}

function subscribePreference(key: string, subscribers: Set<() => void>, listener: (event?: StorageEvent) => void): () => void {
  subscribers.add(listener);
  const storage = (e: StorageEvent) => {
    if (e.key === null || e.key === key) listener(e);
  };
  if (typeof window !== "undefined") window.addEventListener("storage", storage);
  return () => {
    subscribers.delete(listener);
    if (typeof window !== "undefined") window.removeEventListener("storage", storage);
  };
}

export const TERMINAL_LOCAL_OUTPUT_KEY = "persona.labs.terminal_local_output";
const terminalLocalOutputListeners = new Set<() => void>();

/** Local terminal output is opt-in on this installation. Unreadable or unknown values leave it off. */
export function terminalLocalOutputEnabled(): boolean {
  try {
    return localStorage.getItem(TERMINAL_LOCAL_OUTPUT_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeTerminalLocalOutput(enabled: boolean): boolean {
  return storePreference(TERMINAL_LOCAL_OUTPUT_KEY, enabled ? "1" : null, terminalLocalOutputListeners);
}

export function subscribeTerminalLocalOutput(listener: (enabled: boolean) => void): () => void {
  return subscribePreference(TERMINAL_LOCAL_OUTPUT_KEY, terminalLocalOutputListeners, (event) => {
    // Storage events carry the historical change even if the tab sees both an off and an on after the fact.
    listener(event ? event.newValue === "1" : terminalLocalOutputEnabled());
  });
}

export const SIDEBAR_KEEP_PLACE_KEY = uiLabStorageKey("sidebar_keep_place");
export const DEFAULT_SIDEBAR_KEEP_PLACE = false;
export const readSidebarKeepPlace = () => localUILabChoice("sidebar_keep_place");
export const sidebarKeepPlacePreference = uiLabPreference("sidebar_keep_place");
export const sidebarKeepPlace = sidebarKeepPlacePreference.read;
export const writeSidebarKeepPlace = sidebarKeepPlacePreference.writeLocal;
export const subscribeSidebarKeepPlace = sidebarKeepPlacePreference.subscribe;

export const VERIFY_DRAWER_KEY = uiLabStorageKey("verify_drawer");
export const verifyDrawerEnabledPreference = uiLabPreference("verify_drawer");
export const verifyDrawerEnabled = verifyDrawerEnabledPreference.read;
export const writeVerifyDrawer = verifyDrawerEnabledPreference.writeLocal;
export const subscribeVerifyDrawer = verifyDrawerEnabledPreference.subscribe;

export const REVIEW_REPORT_KEY = uiLabStorageKey("review_report");
export const reviewReportLabPreference = uiLabPreference("review_report");
export const reviewReportLab = reviewReportLabPreference.read;
export const writeReviewReportLab = reviewReportLabPreference.writeLocal;
export const subscribeReviewReportLab = reviewReportLabPreference.subscribe;

export const TODO_DETAIL_LAYOUT_KEY = uiLabStorageKey("todo_detail_layout");
export const todoDetailLayoutPreference = uiLabPreference("todo_detail_layout");
export const todoDetailLayout = todoDetailLayoutPreference.read;
export const writeTodoDetailLayout = todoDetailLayoutPreference.writeLocal;
export const subscribeTodoDetailLayout = todoDetailLayoutPreference.subscribe;

export const SIDEBAR_DERIVED_NAV_KEY = "persona.labs.sidebar_derived_nav";

const sidebarDerivedNavListeners = new Set<() => void>();

/** Whether the 3-tab Assistant sidebar & derived work navigation lab is enabled in this browser (#25221). */
export function sidebarDerivedNav(): boolean {
  try {
    return localStorage.getItem(SIDEBAR_DERIVED_NAV_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeSidebarDerivedNav(on: boolean): boolean {
  return storePreference(SIDEBAR_DERIVED_NAV_KEY, on ? "1" : null, sidebarDerivedNavListeners);
}

export function subscribeSidebarDerivedNav(listener: () => void): () => void {
  return subscribePreference(SIDEBAR_DERIVED_NAV_KEY, sidebarDerivedNavListeners, () => listener());
}

/** Whether the 3-tab Assistant sidebar & derived work navigation lab is enabled (#25221): follows the assistant when supported, or this browser otherwise. */
export function useSidebarDerivedNav(): boolean {
  const server = useStore((s) => s.assistant?.sidebar_derived_nav);
  const local = useSyncExternalStore(subscribeSidebarDerivedNav, sidebarDerivedNav, () => false);
  return typeof server === "boolean" ? server : local;
}

// Settings › Labs: graph cards that stay readable at phone width. Local to this browser (localStorage), off by
// default. Off, a graph is drawn exactly as before: the view's own `direction` (right when it sets none), one line per
// node title, no arrowheads, and a card in the chat that is the full canvas. On, in a narrow card a graph with no
// `direction` is laid out top to bottom, opens fitted, lets the chat's own scroll through, draws a small arrowhead at
// the end of each edge, and wraps a node's title to two lines. Nothing is written to the hub: the look depends on the
// browser's width, which the hub cannot see.
export const GRAPH_NARROW_KEY = "persona.labs.graph_narrow";

const graphNarrowListeners = new Set<() => void>();

/** Whether the graph-card lab is on in this browser; an unreadable store reads as off. */
export function graphNarrowLab(): boolean {
  try {
    return localStorage.getItem(GRAPH_NARROW_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeGraphNarrowLab(on: boolean): boolean {
  return storePreference(GRAPH_NARROW_KEY, on ? "1" : null, graphNarrowListeners);
}

export function subscribeGraphNarrowLab(listener: () => void): () => void {
  return subscribePreference(GRAPH_NARROW_KEY, graphNarrowListeners, () => listener());
}

/** The lab's value for drawing, subscribing so a toggle redraws open graphs: `useGraphNarrowLab`. */
export function useGraphNarrowLab(): boolean {
  return useSyncExternalStore(subscribeGraphNarrowLab, graphNarrowLab, () => false);
}

// Read on mouse release so a change in any tab applies to the next selection.
export const SELECTION_AUTOFOCUS_KEY = "persona.labs.selection_autofocus";
const selectionAutofocusListeners = new Set<() => void>();

export function selectionAutofocusLab(): boolean {
  try {
    return localStorage.getItem(SELECTION_AUTOFOCUS_KEY) === "1";
  } catch {
    return false;
  }
}

export function writeSelectionAutofocusLab(on: boolean | null): boolean {
  return storePreference(SELECTION_AUTOFOCUS_KEY, on === null ? null : on ? "1" : "0", selectionAutofocusListeners);
}

export function subscribeSelectionAutofocusLab(listener: () => void): () => void {
  return subscribePreference(SELECTION_AUTOFOCUS_KEY, selectionAutofocusListeners, listener);
}

export function useSelectionAutofocusLab(): boolean {
  return useSyncExternalStore(subscribeSelectionAutofocusLab, selectionAutofocusLab, () => false);
}

// Settings › Labs › "Right-hand workspace" (#30419, docs/web/web.md "Side panels"), as the chat header reads it while it
// draws (the switch is changed on the Labs page, away from any chat). The side panel's tabs (lib/workspace.ts) and the
// Labs page that writes it (lib/labs-workspace.ts) spell the same key in their lazy parts; a test holds the three equal.
export const WORKSPACE_LAB_KEY = "persona.labs.side_workspace";

export function workspaceLab(): boolean {
  try {
    return localStorage.getItem(WORKSPACE_LAB_KEY) === "1";
  } catch {
    return false;
  }
}
