// Code highlighting (highlight.js 11's common languages through lowlight). The grammars and the highlighting itself
// move into the lazy Markdown worker (ui/markdown.worker.ts) when the browser has Worker; tests, SSR and a browser
// without Worker use the synchronous main-thread fallback here, which loads the same grammars on demand.
//
// Each code block colors itself (#2465, docs/web/web.md "Markdown cache and on-demand highlighting"): the reply's
// Markdown no longer runs rehype-highlight, so grammar work draws again only the blocks near the viewport, not every
// reply that has code, and a reply's kept/compiled tree (markdown-cache.ts) does not depend on it. A block is near when
// it is within one height of its scroll container above or below what shows (one observer per container); blocks in
// the viewport have priority over blocks only near it. In worker mode blocks near the viewport send a request to the
// worker (viewport priority queue, chunked/budgeted results, AbortSignal cancellation when the block unmounts or
// scrolls away); there is no 60 KB abort cliff: large blocks are highlighted off the main thread and their result is
// delivered and applied progressively. What a block draws is what rehype-highlight 7 draws: one lowlight with the
// common grammars, no guessing of unnamed languages, the `hljs` class first and `hljs-` token classes.
import { createContext, createElement, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { flushSync } from "react-dom";
import type { Root } from "hast";
import type { VFile } from "vfile";
import { commonLowlight } from "../../lib/lowlight";
import {
  highlightTree,
  languageOf,
  wantsLanguage,
  type HighlightIr,
  type HighlightPriority,
  type HighlightToken,
  type Lowlight,
} from "../../lib/markdown-highlight";
import { hasLanguageFence } from "../markdown-syntax";
import { markdownWorkerSupported, requestHighlight, warmupMarkdownWorker, type HighlightRequestHandle } from "../markdown-worker";
import { whenIdle } from "./idle";
import { lazyPlugin } from "./lazy-plugin";

export { hasLanguageFence };
export { languageOf, wantsLanguage };

type Plugin = () => (tree: Root, file: VFile) => void;

/** Rollback switch: off highlights through rehype-highlight in every reply's Markdown again, as before #2465. */
export const codeHighlight = { inBlock: true };

/** rehype-highlight, for the switch's off position. No size limit: the grammars run in the worker (or fallback). */
const plugin = lazyPlugin<Plugin>(() => import("rehype-highlight").then(({ default: rehypeHighlight }) => () => {
  const highlight = rehypeHighlight();
  return (tree: Root, file: VFile) => highlight(tree, file);
}));

// The lowlight the code views use too (lib/lowlight.ts); the fallback when there is no Worker.
const grammars = lazyPlugin<Lowlight>(commonLowlight);

/** Loads the highlighter (once). Worker mode asks the worker for its grammars; the fallback loads them here. */
export const loadHighlight = (): Promise<unknown> => {
  if (!codeHighlight.inBlock) return plugin.load();
  return markdownWorkerSupported() ? warmupMarkdownWorker() : grammars.load();
};

/** The rehype-highlight plugin once loaded, with the switch off; asks for it when `wanted`. */
export const useHighlight = plugin.use;

/** Asks for the highlighter (when the page is idle) for a reply whose blocks highlight themselves. */
export function useAskHighlight(wanted: boolean): void {
  const worker = markdownWorkerSupported();
  grammars.ask(wanted && !worker);
  useEffect(() => {
    if (!wanted || !worker) return;
    return whenIdle(() => void warmupMarkdownWorker().catch(() => {}), 1500);
  }, [wanted, worker]);
}

/** Whether the blocks of the Markdown around them are highlighted (its text names a language: hasLanguageFence). */
export const HighlightWanted = createContext(false);

/** What a highlighted <code> takes: rehype-highlight's classes, and its tokens unless lowlight had none. */
export type Highlighted = { className: string; children?: ReactNode[] };

function toReact(nodes: HighlightToken[]): ReactNode[] {
  return nodes.map((node, i) => {
    if (typeof node === "string") return node;
    return createElement(node.tag, { key: i, className: node.className }, ...toReact(node.children));
  });
}

/** The highlighted tokens as React nodes. */
export function highlightedFromIr(ir: HighlightIr): Highlighted {
  return ir.children ? { className: ir.className, children: toReact(ir.children) } : { className: ir.className };
}

/** What rehype-highlight 7 makes of a <code className={className}> holding `text` inside a <pre>. Null: left as it is. */
export function highlightCode(lowlight: Lowlight, className: string | undefined, text: string): Highlighted | null {
  const ir = highlightTree(lowlight, className, text);
  return ir ? highlightedFromIr(ir) : null;
}

// ── Highlight result cache (remounts and scroll-backs reuse it without flicker) ──

const CACHE_MAX_CHARS = 2_000_000;
const CACHE_MAX_BLOCKS = 800;
const cache = new Map<string, HighlightIr>();
let cacheChars = 0;

function cachedHighlight(key: string): HighlightIr | undefined {
  const hit = cache.get(key);
  if (!hit) return undefined;
  cache.delete(key);
  cache.set(key, hit);
  return hit;
}

function rememberHighlight(key: string, ir: HighlightIr): void {
  if (key.length > CACHE_MAX_CHARS / 8) return;
  const previous = cache.get(key);
  if (previous) {
    cache.delete(key);
    cacheChars -= key.length;
  }
  cache.set(key, ir);
  cacheChars += key.length;
  for (const old of cache.keys()) {
    if (cacheChars <= CACHE_MAX_CHARS && cache.size <= CACHE_MAX_BLOCKS) break;
    cache.delete(old);
    cacheChars -= old.length;
  }
}

/** Tests: forget kept highlight results. */
export function forgetHighlightCache(): void {
  cache.clear();
  cacheChars = 0;
}

// ── Blocks near the viewport ──────────────────────────────

type LookState = { near: boolean; visible: boolean; now: boolean };
type Entry = {
  el: HTMLElement;
  look: (state: LookState) => boolean | void;
  near: boolean;
  visible: boolean;
  root?: Element | null;
  observer?: Observer;
};
type Observer = {
  near: IntersectionObserver;
  visible: IntersectionObserver;
  n: number;
  root: Element | null;
};

const noObserver = () => typeof IntersectionObserver === "undefined";
/** One height of the scroll container above and below what shows. */
const MARGIN = "100% 0px";

const watched = new Map<Element, Entry>();
const observers = new Map<Element | null, Observer>();
let pending: Entry[] = [];
let frame = false;

/** The boxes that scroll Markdown, marked so a block finds its box with `closest()`: reading each ancestor's computed
 *  style made the browser work out the styles of a whole long chat as it opened (#2905). The chat (`data-chat-scroll`),
 *  a folded message or recap (`data-fold-scroll`, views/chat/fold-scroll.tsx), and `data-scroll-box` on the other boxes
 *  in and over the chat that scroll Markdown (an open quote, a plan, the cards and notes over the composer, the recaps'
 *  dialog). A marked box always scrolls vertically, and a box that scrolls between a block and a marked one is marked
 *  too: the block would take the outer one. A block with no marked box (a file, the Inbox) walks up as before. */
const SCROLL_BOXES = "[data-chat-scroll],[data-fold-scroll],[data-scroll-box]";

/** An exchange of the chat (its size and position are reserved by the chat virtualizer while it is off screen). */
const EXCHANGE = "section[data-segment]";

/** The nearest ancestor that scrolls vertically (null: the page): a marked one, else the first whose computed style
 *  scrolls, remembered per ancestor so a page's blocks walk up once. An ancestor that sets only `overflow-x` computes
 *  `overflow-y: auto` as well and is taken too: its blocks are then all near and colored at once, which is correct,
 *  just not lazy. None of the containers that hold Markdown does that. */
const rootOf = new WeakMap<Element, Element | null>();
function scrollRoot(el: Element): Element | null {
  const marked = el.parentElement?.closest(SCROLL_BOXES);
  if (marked) return marked;
  const path: Element[] = [];
  let root: Element | null = null;
  for (let p = el.parentElement; p && p !== document.body && p !== document.documentElement; p = p.parentElement) {
    const known = rootOf.get(p);
    if (known !== undefined && (known === null || known.isConnected)) {
      root = known;
      break;
    }
    const o = getComputedStyle(p).overflowY;
    if (o === "auto" || o === "scroll") {
      root = p;
      break;
    }
    path.push(p);
  }
  for (const p of path) rootOf.set(p, root);
  return root;
}

function onIntersect(kind: "near" | "visible", items: IntersectionObserverEntry[]) {
  for (const it of items) {
    const e = watched.get(it.target);
    if (!e) continue;
    if (kind === "near") {
      e.near = it.isIntersecting;
      if (!e.near) e.visible = false;
    } else {
      e.visible = it.isIntersecting;
    }
    if (e.look({ near: e.near, visible: e.visible, now: false }) === true) unwatch(e);
  }
}

function observerFor(root: Element | null): Observer {
  let o = observers.get(root);
  if (!o) {
    o = {
      near: new IntersectionObserver((items) => onIntersect("near", items), { root, rootMargin: MARGIN }),
      visible: new IntersectionObserver((items) => onIntersect("visible", items), { root, rootMargin: "0px" }),
      n: 0,
      root,
    };
    observers.set(root, o);
  }
  return o;
}

function unwatch(e: Entry) {
  if (watched.get(e.el) !== e) return;
  watched.delete(e.el);
  const o = e.observer;
  if (!o) return;
  o.near.unobserve(e.el);
  o.visible.unobserve(e.el);
  if (--o.n === 0) {
    o.near.disconnect();
    o.visible.disconnect();
    observers.delete(o.root);
  }
}

// The grammars arrived (fallback mode): only the blocks known to be near draw again; the others when they come near.
grammars.subscribe(() => showNear(false));

function showNear(now: boolean) {
  const entries = [...watched.values()].filter((e) => e.near);
  for (const e of entries) {
    if (watched.get(e.el) !== e) continue;
    if (e.look({ near: e.near, visible: e.visible, now }) === true) unwatch(e);
  }
}

/** What one look at the blocks of a frame has read: each scroll box's edges, and each exchange's box once. */
type Looked = { boxes: Map<Element | null, { top: number; bottom: number }>; exchanges: Map<Element, DOMRect> };

/** Whether a box at `r` is within `factor` heights of `root`'s view above or below it. */
function within(r: DOMRect, root: Element | null, seen: Looked, factor: number): boolean {
  if (!r.width && !r.height) return false; // not laid out (a hidden panel)
  let box = seen.boxes.get(root);
  if (!box) {
    const b = root ? root.getBoundingClientRect() : { top: 0, bottom: innerHeight };
    box = { top: b.top, bottom: b.bottom };
    seen.boxes.set(root, box);
  }
  const h = box.bottom - box.top;
  return r.bottom >= box.top - h * factor && r.top <= box.bottom + h * factor;
}

// A block's own position in an exchange the chat skips drawing makes the browser lay that exchange out (#2905); the
// exchange's box is there without it. A block the chat scrolls is not near when its exchange is not, so only the blocks
// of near exchanges are read, and the others are left to the observer. A block in a box of its own (an open quote, a
// fold) is near by where it is in that box, wherever the exchange is: it is read as before.
function isNear(e: Entry, seen: Looked, factor: number): boolean {
  const root = e.root ?? null;
  const ex = e.el.closest(EXCHANGE);
  if (ex && scrollRoot(ex) === root) {
    let rect = seen.exchanges.get(ex);
    if (!rect) seen.exchanges.set(ex, (rect = ex.getBoundingClientRect()));
    if (!within(rect, root, seen, factor)) return false;
  }
  return within(e.el.getBoundingClientRect(), root, seen, factor);
}

// Blocks mounted in the last commit, looked at once in the next frame before it is painted: by then the chat has moved
// to where it shows (its own layout effects), and their reads come together (styles, then positions, then the writes).
function checkPending() {
  frame = false;
  const batch = pending.filter((e) => watched.get(e.el) === e);
  pending = [];
  for (const e of batch) e.root = scrollRoot(e.el);
  const seen: Looked = { boxes: new Map(), exchanges: new Map() };
  for (const e of batch) {
    const near = isNear(e, seen, 1);
    const visible = near && isNear(e, seen, 0);
    e.near = near;
    e.visible = visible;
    if (e.look({ near, visible, now: true }) === true) unwatch(e);
  }
  for (const e of batch) {
    if (watched.get(e.el) !== e) continue;
    const o = observerFor(e.root ?? null);
    o.n++;
    e.observer = o;
    o.near.observe(e.el);
    o.visible.observe(e.el);
  }
}

function watch(el: HTMLElement, look: Entry["look"]): () => void {
  const e: Entry = { el, look, near: false, visible: false };
  watched.set(el, e);
  if (noObserver()) {
    // no way to tell what is near (tests, SSR): every block is near and visible
    e.near = true;
    e.visible = true;
    if (look({ near: true, visible: true, now: false }) === true) unwatch(e);
  } else {
    pending.push(e);
    if (!frame) {
      frame = true;
      requestAnimationFrame(checkPending);
    }
  }
  return () => unwatch(e);
}

// ── The hook ──────────────────────────────────────────────

/**
 * A code block's highlighting: rehype-highlight's classes and tokens for its <code> (`className`, `text`) once the
 * highlighter is in and the block (`pre`) is near the viewport; null until then, and for a block not to highlight.
 * In worker mode the work is requested with viewport priority and cancelled (AbortSignal) on unmount or scroll-away;
 * without Worker it runs synchronously here as before. No block is refused for its size.
 */
export function useBlockHighlight(pre: RefObject<HTMLElement | null>, className: string | undefined, text: string): Highlighted | null {
  const wanted = useContext(HighlightWanted) && wantsLanguage(className);
  // The mode this block mounted in: a worker that fails mid-request falls back on the client for that request
  // instead of flipping an existing block to a synchronous path whose grammars were never loaded.
  const [workerMode] = useState(() => markdownWorkerSupported());
  const cacheKey = wanted ? `${className ?? ""}\0${text}` : "";
  const cached = wanted ? cachedHighlight(cacheKey) : undefined;
  // Fallback (no Worker): colored synchronously once the grammars are in and the block is near.
  const [syncShown, setSyncShown] = useState(() => !workerMode && noObserver() && !!grammars.loaded());
  // Worker: the latest result or progressive chunks for the current block key.
  const [asyncState, setAsyncState] = useState<{ key: string; ir: HighlightIr | null } | null>(null);
  const requestRef = useRef<{ controller: AbortController; handle: HighlightRequestHandle; key: string } | null>(null);
  const stopWatchRef = useRef<(() => void) | null>(null);

  const syncLit = useMemo(() => {
    if (!wanted || workerMode || !syncShown) return null;
    const lowlight = grammars.loaded();
    return lowlight ? highlightCode(lowlight, className, text) : null;
  }, [wanted, workerMode, syncShown, className, text]);

  const ir = cached ?? (asyncState && asyncState.key === cacheKey ? asyncState.ir : undefined);
  const workerLit = useMemo(() => (wanted && workerMode && ir ? highlightedFromIr(ir) : null), [wanted, workerMode, ir]);

  useLayoutEffect(() => {
    if (!wanted) return;
    const el = pre.current;
    if (!el) return;
    if (!workerMode) {
      if (syncShown) return;
      const stop = watch(el, ({ near, now }) => {
        if (!near || !grammars.loaded()) return false;
        if (now) flushSync(() => setSyncShown(true));
        else setSyncShown(true);
        return true;
      });
      return stop;
    }
    if (cached) return;
    let mounted = true;
    const clear = (key: string) => {
      if (mounted) setAsyncState((current) => (current?.key === key ? null : current));
    };
    const cancel = (key: string, reset: boolean) => {
      const request = requestRef.current;
      if (!request || request.key !== key) return;
      requestRef.current = null;
      request.controller.abort();
      if (reset) clear(key);
    };
    const start = (priority: HighlightPriority) => {
      const key = cacheKey;
      const controller = new AbortController();
      const handle = requestHighlight({
        className: className ?? "",
        text,
        priority,
        signal: controller.signal,
        onProgress: (partial) => {
          if (!mounted || controller.signal.aborted) return;
          setAsyncState({ key, ir: partial });
        },
      });
      requestRef.current = { controller, handle, key };
      void handle.done.then(
        (result) => {
          if (requestRef.current?.controller === controller) requestRef.current = null;
          // Remember the finished result even if the block unmounted just now, so a remount draws from cache.
          if (result) rememberHighlight(key, result);
          if (mounted) {
            if (result) setAsyncState({ key, ir: result });
            else setAsyncState({ key, ir: null });
            stopWatchRef.current?.();
          }
        },
        () => {
          if (requestRef.current?.controller === controller) requestRef.current = null;
        },
      );
    };
    const stop = watch(el, ({ near, visible }) => {
      const priority: HighlightPriority = visible ? "visible" : "near";
      if (!near) {
        // Scrolled away before the result was in: abort the request so the worker drops the work.
        cancel(cacheKey, true);
        return false;
      }
      if (requestRef.current?.key === cacheKey) {
        requestRef.current.handle.setPriority(priority);
        return false;
      }
      if (cachedHighlight(cacheKey)) return true;
      start(priority);
      return false;
    });
    stopWatchRef.current = stop;
    return () => {
      mounted = false;
      stop();
      stopWatchRef.current = null;
      cancel(cacheKey, false);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pre, wanted, workerMode, cacheKey, syncShown]);

  if (!wanted) return null;
  return workerMode ? workerLit : syncLit;
}
