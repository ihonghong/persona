// Measured exchange heights for the chat's bidirectional virtualizer. A row that leaves the DOM keeps its measured
// height here, so remounting it (or reserving its slot while it is unmounted) does not move the reader. The cache is
// keyed by (sessionKey, segmentIdentity, widthBucket, foldState): the same exchange in another conversation, at another
// column width or with another fold state has a different height and is measured under its own key.

/** Width buckets are 64 CSS px wide: a column that crosses one can reflow, while subpixel and small window changes
 *  inside a bucket reuse the measured height. A zero/unknown width is bucket 0 (the estimate only). */
export function widthBucket(width: number): number {
  if (!Number.isFinite(width) || width <= 0) return 0;
  return Math.max(1, Math.round(width / 64));
}

export interface HeightCacheParts {
  sessionKey: string;
  segmentIdentity: string;
  widthBucket: number;
  foldState: string;
}

/** The unambiguous string form of the tuple key. Unit separators cannot appear in the ids or fold signatures we
 *  build (fold signatures are sorted expansion keys joined with commas, ids come from the transcript). */
export function heightCacheKey(parts: HeightCacheParts): string {
  return [parts.sessionKey, parts.segmentIdentity, String(parts.widthBucket), parts.foldState].join("\u001f");
}

/** Keep the most recently used keys; a long conversation measures a few hundred rows, a multi-session session a few
 *  thousand. Eviction only loses precision for an offscreen row, never correctness. */
const MAX_ENTRIES = 4_000;
const measured = new Map<string, number>();

export function getMeasuredHeight(key: string): number | undefined {
  const value = measured.get(key);
  if (value === undefined) return undefined;
  // touch the LRU order
  measured.delete(key);
  measured.set(key, value);
  return value;
}

export function setMeasuredHeight(key: string, height: number): void {
  if (!key || !Number.isFinite(height) || height <= 0) return;
  // Keep fractional CSS pixels. Rounding each row accumulates a visible error on prepend.
  if (measured.has(key)) measured.delete(key);
  measured.set(key, height);
  while (measured.size > MAX_ENTRIES) {
    const oldest = measured.keys().next().value;
    if (oldest === undefined) break;
    measured.delete(oldest);
  }
}

/** Tests: forget every measured height. */
export function forgetMeasuredHeights(): void {
  measured.clear();
}

/** Number of cached keys (tests and diagnostics). */
export function measuredHeightCount(): number {
  return measured.size;
}
