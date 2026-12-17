/**
 * Pure domain logic for aggregating consecutive internal card reviews (#33817, #33514):
 * - Matches canonical routed-card prompts across en, zh-Hans, and ja (with optional @mention)
 * - Enforces positive closure (`interaction_answer` / `supervision_finish` / `task_review` non-noop
 *   receipt OR real non-narration assistant answer strictly after max unresolved tool seq)
 * - Aggregates runs of >= 2 clean completed reviews while leaving singletons, live, interrupted,
 *   empty/cut, and error-accompanied reviews standalone
 *
 * Zero ArkUI or platform imports so Node `node --test` suites can import directly.
 */
import type { JsonObject, JsonValue, TranscriptItem } from './Domain';

export const REVIEW_CLOSURE_TOOL_NAMES: readonly string[] = [
  'interaction_answer',
  'supervision_finish',
  'task_review'
];

const ROUTED_CARD_PATTERNS: readonly RegExp[] = [
  /^(?:@\S+\s+)?请审核这张内部卡片[（(]([^）)]+)[）)]/u, // i18n-ignore: canonical server routed_card prompt
  /^(?:@\S+\s+)?(?:Non-owner card|Card)\s*\(([^)]+)\)\s*routed to you for a decision\./i,
  /^(?:@\S+\s+)?この内部カード[（(]([^）)]+)[）)]を審査してください/u // i18n-ignore: canonical server routed_card prompt
];

export interface InternalCardReviewInfo {
  readonly source: string;
}

export interface InternalCardReviewSegment {
  readonly id: string;
  readonly source: string;
  readonly completedClean: boolean;
  readonly hasFailureAnchor?: boolean;
}

export interface InternalReviewGroupSummary {
  readonly key: 'chat_review_group_same' | 'chat_review_group_mixed';
  readonly count: number;
  readonly source: string;
}

export interface InternalReviewDisplayEntry {
  readonly kind: 'single' | 'group' | 'day';
  readonly id: string;
  readonly items: readonly InternalCardReviewSegment[];
  readonly summary?: InternalReviewGroupSummary;
}

export interface InternalReviewClosureInput {
  readonly live: boolean;
  readonly turnContinues: boolean;
  readonly emptyResponse: boolean;
  readonly cut: boolean;
  readonly hasAdjacentError: boolean;
  readonly items: readonly TranscriptItem[];
  readonly resultsByToolId: ReadonlyMap<string, TranscriptItem>;
}

function asRec(val: JsonValue | Object | undefined): JsonObject | undefined {
  if (!val || typeof val !== 'object' || Array.isArray(val)) return undefined;
  return val as JsonObject;
}

function barePersonaToolName(raw: JsonValue | undefined): string {
  if (typeof raw !== 'string') return '';
  const single = /^mcp_(?:persona|nexus)(?:_[0-9a-f]{8,16})?_([a-z][a-z0-9_]*)$/i.exec(raw);
  if (single) return single[1];
  if (!raw.startsWith('mcp__')) return raw;
  const pluginMatch = /^mcp__(?:plugin_)?(?:persona|nexus)__([a-z][a-z0-9_]*)$/.exec(raw);
  return pluginMatch ? pluginMatch[1] : '';
}

function parseJsonObject(text: string | undefined): JsonObject | undefined {
  if (!text) return undefined;
  const start = text.indexOf('{');
  const end = text.lastIndexOf('}');
  if (start < 0 || end < start) return undefined;
  try {
    return asRec(JSON.parse(text.slice(start, end + 1)) as JsonValue);
  } catch (_) {
    return undefined;
  }
}

export function parseInternalCardReviewText(text: string | undefined | null): InternalCardReviewInfo | null {
  const clean = typeof text === 'string' ? text.trim() : '';
  if (!clean) return null;
  for (const pattern of ROUTED_CARD_PATTERNS) {
    const match = pattern.exec(clean);
    if (match && match[1] && match[1].trim()) {
      return { source: match[1].trim() };
    }
  }
  return null;
}

export function parseInternalCardReviewItem(item: TranscriptItem | undefined): InternalCardReviewInfo | null {
  if (!item) return null;
  const injected = asRec(item.injected);
  const injectedLine = injected && typeof injected['line'] === 'string' ? (injected['line'] as string) : '';
  return parseInternalCardReviewText(item.text || injectedLine);
}

/**
 * A `supervision_finish` call returning `{"ok":true,"noop":true}` matched no active hold
 * and must neither close a background round nor exempt an unanswered card review.
 */
export function isNoopReviewReceipt(result: TranscriptItem | undefined): boolean {
  const receipt = parseJsonObject(result?.text);
  return receipt ? receipt['noop'] === true : false;
}

export function isRealReviewAnswer(item: TranscriptItem | undefined): boolean {
  if (!item || item.role !== 'assistant' || item.kind !== 'text') return false;
  const text = typeof item.text === 'string' ? item.text.trim() : '';
  if (!text) return false;
  const obj = item as Object as Record<string, Object>;
  if (obj['narration'] === true || obj['codex_heartbeat_quiet'] === true) return false;
  return true;
}

function seqOfItem(item: TranscriptItem | undefined): number {
  if (!item) return Number.NEGATIVE_INFINITY;
  const seq = (item as Object as Record<string, Object>)['seq'];
  return typeof seq === 'number' && Number.isFinite(seq) ? seq : Number.NEGATIVE_INFINITY;
}

export function evaluateInternalCardReviewClosure(input: InternalReviewClosureInput): boolean {
  if (input.live || input.turnContinues || input.emptyResponse || input.cut || input.hasAdjacentError) {
    return false;
  }

  let hasTerminalTool = false;
  let maxUnresolvedSeq = Number.NEGATIVE_INFINITY;
  let latestAnswer: TranscriptItem | undefined = undefined;

  for (const item of input.items) {
    if (isRealReviewAnswer(item)) {
      latestAnswer = item;
    }
    if (item.kind !== 'tool_use') continue;
    const bare = barePersonaToolName(item.tool_name);
    if (!REVIEW_CLOSURE_TOOL_NAMES.includes(bare)) continue;
    hasTerminalTool = true;
    const toolId = item.tool_use_id || item.toolUseId || '';
    const result = toolId ? input.resultsByToolId.get(toolId) : undefined;
    if (result && result.is_error !== true && !isNoopReviewReceipt(result)) {
      return true;
    }
    const useSeq = seqOfItem(item);
    const resSeq = seqOfItem(result);
    if (useSeq > maxUnresolvedSeq) maxUnresolvedSeq = useSeq;
    if (resSeq > maxUnresolvedSeq) maxUnresolvedSeq = resSeq;
  }

  if (!hasTerminalTool) {
    return isRealReviewAnswer(latestAnswer);
  }
  return isRealReviewAnswer(latestAnswer) && seqOfItem(latestAnswer) > maxUnresolvedSeq;
}

export function distinctReviewSources(reviews: readonly InternalCardReviewInfo[]): string[] {
  const sources: string[] = [];
  for (const review of reviews) {
    const clean = review.source.trim();
    if (clean && !sources.includes(clean)) sources.push(clean);
  }
  return sources;
}

export function summarizeInternalReviewGroup(sources: readonly string[], count: number): InternalReviewGroupSummary {
  const cleanSources: string[] = [];
  for (const s of sources) {
    const trimmed = s.trim();
    if (trimmed && !cleanSources.includes(trimmed)) cleanSources.push(trimmed);
  }
  if (cleanSources.length === 1) {
    return {
      key: 'chat_review_group_same',
      count,
      source: cleanSources[0]
    };
  }
  return {
    key: 'chat_review_group_mixed',
    count,
    source: ''
  };
}

/**
 * Aggregates runs of >= 2 consecutive cleanly completed internal card reviews into fold groups.
 * Singletons, incomplete/failed/live/unresolved entries, and day dividers before non-reviews
 * stay standalone. Intermediate day dividers between grouped reviews are bridged without losing trailing dividers.
 */
export function aggregateConsecutiveInternalCardReviews(
  segments: readonly InternalCardReviewSegment[],
  dayDividerBeforeIndices: ReadonlySet<number> = new Set<number>()
): InternalReviewDisplayEntry[] {
  const out: InternalReviewDisplayEntry[] = [];
  let i = 0;

  while (i < segments.length) {
    if (dayDividerBeforeIndices.has(i)) {
      out.push({ kind: 'day', id: 'day:' + String(i), items: [] });
    }
    const cur = segments[i];
    if (cur.completedClean) {
      const grouped: InternalCardReviewSegment[] = [cur];
      let j = i + 1;
      let bridgedDayIdx = -1;

      while (j < segments.length) {
        const next = segments[j];
        if (!next.completedClean || next.hasFailureAnchor === true) break;
        if (dayDividerBeforeIndices.has(j)) {
          bridgedDayIdx = j;
        }
        grouped.push(next);
        j++;
      }

      if (grouped.length >= 2) {
        const sources: string[] = [];
        for (const g of grouped) {
          if (g.source && !sources.includes(g.source)) sources.push(g.source);
        }
        out.push({
          kind: 'group',
          id: 'review-group:' + grouped[0].id,
          items: grouped,
          summary: summarizeInternalReviewGroup(sources, grouped.length)
        });
        if (bridgedDayIdx >= 0 && j < segments.length && !dayDividerBeforeIndices.has(j)) {
          out.push({ kind: 'day', id: 'day:' + String(bridgedDayIdx), items: [] });
        }
        i = j;
        continue;
      }
    }

    out.push({
      kind: 'single',
      id: cur.id,
      items: [cur]
    });
    i++;
  }

  return out;
}
