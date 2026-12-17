// A smooth jump the chat drives itself, frame by frame (docs/web/web.md "Long chats"). The browser's own smooth scroll
// aims once, at where the row was when it set off: exchanges mounted and measured on the way (virtualizer)
// then move the row, and setting scrollTop to keep the view still stops it. This one asks `aim()` each frame. Its pace
// is Chromium's own (measured): √distance × 15 ms, at most 1.5 s, easing out.

export function glideMs(distance: number): number {
  return Math.min(1500, 15 * Math.sqrt(Math.abs(distance)));
}

export interface GlideOptions {
  /** Caps glide duration in milliseconds (defaults to 1500). */
  maxMs?: number;
  /** When gliding downward toward the bottom, never let `scrollTop` reverse upward under live height growth. */
  monotonicDown?: boolean;
  /** Called synchronously after every programmatic `scrollTop` write so the caller can keep `lastTop` aligned. */
  onWrite?: (top: number) => void;
}

/** Moves `el` to `aim()`, read again each frame; `done` once there. Returns a stop. */
export function glide(el: HTMLElement, aim: () => number, done: () => void, options?: GlideOptions): () => void {
  const d0 = aim() - el.scrollTop;
  const maxMs = options?.maxMs ?? 1500;
  const ms = Math.min(maxMs, glideMs(d0));
  const t0 = performance.now();
  let prevP = 0;
  let id = 0;
  let stopped = false;
  const write = (value: number) => {
    el.scrollTop = value;
    options?.onWrite?.(el.scrollTop);
  };
  const step = () => {
    if (stopped) return;
    const p = ms > 0 ? Math.min(1, (performance.now() - t0) / ms) : 1;
    const target = aim();
    if (p >= 1) {
      write(target);
      done();
      return;
    }
    const prevE = 1 - (1 - prevP) ** 3;
    const nextE = 1 - (1 - p) ** 3;
    const frac = prevE < 1 ? Math.min(1, Math.max(0, (nextE - prevE) / (1 - prevE))) : 1;
    let nextTop = el.scrollTop + (target - el.scrollTop) * frac;
    if (options?.monotonicDown) {
      nextTop = target >= el.scrollTop ? Math.max(el.scrollTop, nextTop) : target;
    }
    write(nextTop);
    prevP = p;
    id = requestAnimationFrame(step);
  };
  id = requestAnimationFrame(step);
  return () => {
    stopped = true;
    cancelAnimationFrame(id);
  };
}
