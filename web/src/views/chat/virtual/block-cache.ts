// Measured block heights for a single oversized Markdown reply, keyed by the owning segment and block start plus the
// column width bucket and fold state. A block scrolled out of the reply's virtual window keeps its slot height here.
const MAX_ENTRIES = 4_000;
const measured = new Map<string, number>();

export interface BlockCacheParts {
  sessionKey: string;
  segmentIdentity: string;
  blockStart: number;
  widthBucket: number;
  foldState: string;
}

export function blockCacheKey(parts: BlockCacheParts): string {
  return [parts.sessionKey, parts.segmentIdentity, String(parts.blockStart), String(parts.widthBucket), parts.foldState].join("\u001f");
}

export function getBlockHeight(key: string): number | undefined {
  const value = measured.get(key);
  if (value === undefined) return undefined;
  measured.delete(key);
  measured.set(key, value);
  return value;
}

export function setBlockHeight(key: string, height: number): void {
  if (!key || !Number.isFinite(height) || height <= 0) return;
  const rounded = Math.round(height * 2) / 2;
  if (measured.has(key)) measured.delete(key);
  measured.set(key, rounded);
  while (measured.size > MAX_ENTRIES) {
    const oldest = measured.keys().next().value;
    if (oldest === undefined) break;
    measured.delete(oldest);
  }
}

export function forgetBlockHeights(): void {
  measured.clear();
}
