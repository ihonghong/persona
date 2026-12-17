// Semantic reading anchors for virtualized history: the row (segment identity) and transcript item under the view's
// top, plus the offset into that item. Unlike a raw scrollTop (which changes when older pages are prepended or rows
// above are measured/unmounted), the pair stays meaningful across virtual row recycling, search reveals, glide jumps
// and fold toggles.

export interface SemanticAnchor {
  sessionKey: string;
  /** The reading row’s stable data-line id. */
  segmentId: string;
  /** Transcript item id (`[data-items]`) under the view's top when one is there. */
  itemId?: string;
  /** Offset from the anchor element's top to the viewport top, in px (negative when the top is scrolled past). */
  offset: number;
  /** Offset from the segment's top to the anchor element's top, in px (what is kept when the row remounts). */
  intraOffset: number;
  /** The scroller's scrollTop when captured (fallback for an empty viewport). */
  scrollTop: number;
}

export interface AnchorLocator {
  /** Content-coordinate top (px from the scroller's content start) of a row (mounted or not): the virtualizer's
   *  slot cache, which stays accurate while DOM transforms lag a measurement commit. */
  offsetOfLine?: (lineId: string) => number | undefined;
}

/** Flow wrappers use display: contents. Measure the same inner box in both layouts. */
export function chatLineRow(scroller: HTMLElement | null, line: string): HTMLElement | null {
  const key = typeof CSS !== "undefined" && typeof CSS.escape === "function" ? CSS.escape(line) : line.replace(/["\\]/g, "\\$&");
  const row = scroller?.querySelector(`[data-line="${key}"]`)?.firstElementChild;
  return row instanceof HTMLElement ? row : null;
}

/** ChatView already found the visible row. Reuse its slot and read only local item offsets:
 *  a virtual row's transform can still show its previous position during a measurement commit. */
export function captureSemanticAnchor(
  row: HTMLElement | null,
  { session, line, contentTop }: { session: string; line: string; contentTop: number },
  scrollTop: number,
): SemanticAnchor {
  const anchor: SemanticAnchor = { sessionKey: session, segmentId: line, offset: contentTop - scrollTop, intraOffset: 0, scrollTop };
  if (!row) return anchor;
  const top = row.getBoundingClientRect().top;
  for (const item of row.querySelectorAll<HTMLElement>("[data-items]")) {
    const rect = item.getBoundingClientRect();
    if (contentTop + (rect.bottom - top) <= scrollTop) continue;
    if (anchor.itemId && contentTop + (rect.top - top) > scrollTop) continue;
    anchor.itemId = item.dataset.items?.split(/\s+/)[0];
    anchor.intraOffset = rect.top - top;
    anchor.offset = contentTop + anchor.intraOffset - scrollTop;
    if (anchor.offset <= 0) break;
  }
  return anchor;
}

/** The slot wins over a stale DOM transform. An unmounted row keeps its last known local item offset. */
export function anchorContentTop(scroller: HTMLElement, anchor: SemanticAnchor, locator?: AnchorLocator): number | undefined {
  const row = chatLineRow(scroller, anchor.segmentId);
  const slot = locator?.offsetOfLine?.(anchor.segmentId);
  if (!row) return slot === undefined ? undefined : slot + anchor.intraOffset;
  const top = row.getBoundingClientRect().top;
  const item = anchor.itemId && [...row.querySelectorAll<HTMLElement>("[data-items]")].find((el) =>
    el.dataset.items?.split(/\s+/).includes(anchor.itemId!));
  const intra = item ? item.getBoundingClientRect().top - top : anchor.intraOffset;
  return (slot ?? top - scroller.getBoundingClientRect().top + scroller.scrollTop) + intra;
}

/** Restores the anchor to its captured viewport offset after layout moved its content, while keeping any scroll the
 *  reader made since capture (compensation only absorbs the layout delta, never undoes the reader's scroll). Returns
 *  whether a scrollTop write happened. */
export function restoreSemanticAnchor(scroller: HTMLElement, anchor: SemanticAnchor, locator?: AnchorLocator, write?: (top: number) => void): boolean {
  const contentTop = anchorContentTop(scroller, anchor, locator);
  if (contentTop === undefined) return false;
  // anchorContentTop is a content coordinate (px from the scroller's content start); the item's offset under the
  // view's top is that minus scrollTop.
  const currentViewportOffset = contentTop - scroller.scrollTop;
  // Where the anchor should sit now: its captured offset, moved only by whatever the reader scrolled since capture.
  const expected = anchor.offset - (scroller.scrollTop - anchor.scrollTop);
  const delta = currentViewportOffset - expected;
  const next = Math.max(0, scroller.scrollTop + delta);
  if (Math.abs(delta) >= 0.5) {
    if (write) write(next);
    else scroller.scrollTop = next;
  }
  // A following compensation counts from here: the layout is absorbed and the reader's movement is the new baseline.
  anchor.scrollTop = scroller.scrollTop;
  anchor.offset = expected;
  return Math.abs(delta) >= 0.5;
}
