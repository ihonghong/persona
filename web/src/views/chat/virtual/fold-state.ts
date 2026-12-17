// A segment's fold state for the measured height cache: the expansion keys opened for this exchange (work summaries,
// folded rows, review panels, sources) plus the expanded fold ranges that cover its steps. A chat's other exchanges'
// expansions do not change it.
import type { Segment } from "../../../lib/turns";
import { expandedEntries, foldRangesFor } from "../expanded";

/** Stable string describing how this segment is folded. Keys in the expansion store are scoped by `${scope}` and
 *  name the group/turn/item they opened; only those relating to this exchange (id/identity/item id, or a fold range
 *  covering its seq span) are included, sorted, so cap eviction does not change the string. */
export function segmentFoldState(scope: string, seg: Segment, identity = seg.id): string {
  const opened = expandedEntries(scope);
  const ranges = foldRangesFor(scope);
  if (!opened.length && !ranges.length) return "";
  const ids = new Set([seg.id, identity]);
  let first = Infinity, last = -Infinity;
  const include = (item: { id: string; seq?: number }) => {
    ids.add(item.id);
    if (item.seq !== undefined) {
      first = Math.min(first, item.seq);
      last = Math.max(last, item.seq);
    }
  };
  if (seg.user) {
    ids.add(seg.user.id);
    seg.user.rawInput?.forEach(include);
    seg.user.images.forEach(include);
  }
  for (const step of seg.steps) include(step.kind === "tool" ? step.use : step.item);
  if (seg.answer) include(seg.answer);
  for (const fold of seg.folds) ids.add(fold.id);
  const keys: string[] = [];
  for (const [key, open] of opened) {
    if (!open) continue;
    for (const id of ids) {
      if (id && key.includes(id)) {
        keys.push(key);
        break;
      }
    }
  }
  for (const [from, through] of ranges) {
    if (first <= through && last >= from) keys.push(`range:${from}-${through}`);
  }
  return keys.sort().join(",");
}
