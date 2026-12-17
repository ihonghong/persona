// Pin rules for the chat's bidirectional virtualizer: a mounted row that holds a text selection, DOM focus, an open
// menu / popover / form (or another expanded control), the search hit or an active jump target is never unmounted,
// whatever the scroll range says. See docs/web/web.md "Long chats".

/** Open, interactive descendants that make their row/block ineligible for unmount. `[aria-expanded="true"]` covers
 *  menus, popovers, work summaries, inline editors and folded bubbles (their local open state would be lost). A
 *  portaled menu still leaves its expanded trigger inside this row. */
const PIN_ATTRIBUTES = ["aria-expanded", "aria-modal", "open", "data-search-hit", "data-message-overlay"];

export const PIN_OPEN_SELECTOR = [
  '[aria-expanded="true"]',
  "[data-message-overlay]",
  '[aria-modal="true"]',
  '[data-search-hit]',
  '[role="menu"]',
  '[role="listbox"]',
  '[role="dialog"]',
  "form",
  "details[open]",
  "input",
  "textarea",
  "select",
  '[contenteditable="true"]',
].join(", ");

/** Selection intersects this element (or one of its descendants). A collapsed caret is not active text selection;
 *  an input's own selection is covered by focus too. */
export function hasActiveSelection(el: Element): boolean {
  const doc = el.ownerDocument;
  const selection = doc?.getSelection?.();
  if (!selection || selection.isCollapsed || !selection.rangeCount) return false;
  for (let i = 0; i < selection.rangeCount; i++) {
    const range = selection.getRangeAt(i);
    if (range.intersectsNode(el)) return true;
    if (el.contains(range.startContainer) || el.contains(range.endContainer)) return true;
  }
  return false;
}

/** DOM focus is inside the element (body focus is no anchor for any row). */
export function hasDomFocus(el: Element): boolean {
  const doc = el.ownerDocument;
  const active = doc?.activeElement;
  if (!active || active === doc?.body || active === doc?.documentElement) return false;
  return el.contains(active);
}

/** The element contains an open menu/popover/form/expanded control or the search-hit marker. */
export function hasOpenOverlayOrForm(el: Element): boolean {
  return Boolean(el.querySelector(PIN_OPEN_SELECTOR));
}

/** Whether a mounted row (segment section or block wrapper) must stay mounted. */
export function isPinnedRow(el: Element): boolean {
  return hasActiveSelection(el) || hasDomFocus(el) || hasOpenOverlayOrForm(el);
}

/** Why an element is pinned (tests, diagnostics). */
export function pinReason(el: Element): "selection" | "focus" | "overlay" | "none" {
  if (hasActiveSelection(el)) return "selection";
  if (hasDomFocus(el)) return "focus";
  if (hasOpenOverlayOrForm(el)) return "overlay";
  return "none";
}

/** Calls `onChange` when something that can change a pin happens outside React's render (selection, focus, clicks
 *  that open menus/forms, attribute changes of expanded controls). Returns the unsubscribe. */
export function observePinChanges(root: Element | Document, onChange: () => void): () => void {
  const doc = root instanceof Document ? root : root.ownerDocument;
  if (!doc) return () => {};
  let disposed = false;
  let scheduled = false;
  const bump = () => {
    if (scheduled) return;
    scheduled = true;
    const schedule = typeof requestAnimationFrame === "function" ? requestAnimationFrame : (fn: FrameRequestCallback) => setTimeout(() => fn(0), 0) as unknown as number;
    schedule(() => {
      scheduled = false;
      if (!disposed) onChange();
    });
  };
  const events: Array<keyof DocumentEventMap> = ["selectionchange", "focusin", "focusout", "click", "input", "toggle"];
  for (const ev of events) doc.addEventListener(ev, bump, true);
  const target = root instanceof Document ? root.documentElement : root;
  let observer: MutationObserver | null = null;
  if (typeof MutationObserver !== "undefined" && target) {
    observer = new MutationObserver(bump);
    observer.observe(target, {
      subtree: true,
      attributes: true,
      attributeFilter: PIN_ATTRIBUTES,
      childList: false,
    });
  }
  return () => {
    disposed = true;
    for (const ev of events) doc.removeEventListener(ev, bump, true);
    observer?.disconnect();
  };
}
