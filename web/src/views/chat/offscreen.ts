// Height-change compensation helpers for the chat's virtualizer (docs/web/web.md "Long chats"): before paint, a row
// above the viewport that changed height (measured vs estimated slot, or an inner fold) moves what is on screen by the
// change above the view's top. The chat sets `overflow-anchor: none` (#1124), so the browser does not do this itself.

export interface SizeChange {
  /** Its top on screen now (px). */
  top: number;
  was: number;
  now: number;
}

/** The exchanges among `entries` whose height changed since the last time (`heights`, kept up to date here; ChatView
 *  puts in the height each one had when it started being watched). One without a height there yet counts from its
 *  first size on. */
export function segmentChanges(entries: readonly ResizeObserverEntry[], heights: WeakMap<Element, number>): SizeChange[] {
  const out: SizeChange[] = [];
  for (const e of entries) {
    const el = e.target;
    if (!el.hasAttribute("data-segment")) continue;
    const now = e.borderBoxSize?.[0]?.blockSize ?? e.contentRect.height;
    const was = heights.get(el);
    heights.set(el, now);
    if (was !== undefined && el.isConnected && Math.abs(now - was) >= 0.5) out.push({ top: el.getBoundingClientRect().top, was, now });
  }
  return out;
}

/** How far what is on screen moved down (px) when exchanges that start above the view's top (`viewTop`) changed
 *  height: their ends moved, and what follows them. One first drawn as the view's top reaches it keeps its end where it
 *  was, so the rows under it stay put; one that starts on screen moves only what is under it, as before. Any order. */
export function shiftAbove(changes: readonly SizeChange[], viewTop: number): number {
  let shift = 0;
  for (const c of [...changes].sort((a, b) => a.top - b.top)) {
    // its top before: the ones above it that changed moved it by `shift`
    if (c.top - shift >= viewTop - 0.5) break;
    shift += c.now - c.was;
  }
  return shift;
}
