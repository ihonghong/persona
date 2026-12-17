// Shared scroll-element observers for the transcript and long-reply virtualizers. jsdom has no layout: a zero-sized
// viewport falls back to a desktop-sized window so unit tests can still exercise the visible range.
export interface ViewportRect { width: number; height: number }
export const DEFAULT_VIRTUAL_VIEW = { width: 800, height: 900 };

export const observeViewport = (instance: { scrollElement: Element | Window | null }, cb: (rect: ViewportRect) => void) => {
  const el = instance.scrollElement;
  if (!el || !("clientWidth" in el)) return;
  const target = el as HTMLElement;
  const read = () => {
    const width = target.clientWidth || DEFAULT_VIRTUAL_VIEW.width;
    const height = target.clientHeight || DEFAULT_VIRTUAL_VIEW.height;
    cb({ width: Math.round(width), height: Math.round(height) });
  };
  read();
  const win = target.ownerDocument?.defaultView;
  if (win && typeof win.ResizeObserver !== "undefined") {
    const ro = new win.ResizeObserver(read);
    ro.observe(target);
    return () => ro.disconnect();
  }
  return undefined;
};

export const observeOffset = (instance: { scrollElement: Element | Window | null }, cb: (offset: number, isScrolling: boolean) => void, register?: (read?: () => void) => void) => {
  const el = instance.scrollElement;
  if (!el || !("scrollTop" in el)) return;
  const target = el as HTMLElement;
  let last = Number.NaN;
  const read = () => {
    const top = target.scrollTop;
    if (top === last) return;
    last = top;
    cb(top, false);
  };
  read();
  register?.(read);
  target.addEventListener("scroll", read, { passive: true });
  return () => { register?.(); target.removeEventListener("scroll", read); };
};
