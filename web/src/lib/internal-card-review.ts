import { parseAPIError } from "./api-errors";
import { receiptOf } from "./main-chat-fold";
import { readPersonaToolCall } from "./persona-tool-call";
import type { Item } from "./types";
import type { ChatLine, UserMessage } from "./turns";

export interface InternalCardReview {
  source: string;
}

// Canonical routed-card prompts from server/internal/prompts/assistant/routed_card.md across en, zh-Hans, and ja,
// with optional leading @mention prefix.
const ROUTED_CARD_PATTERNS: readonly RegExp[] = [
  /^(?:@\S+\s+)?请审核这张内部卡片[（(]([^）)]+)[）)]/u, // i18n-ignore: canonical server routed_card prompt
  /^(?:@\S+\s+)?(?:Non-owner card|Card)\s*\(([^)]+)\)\s*routed to you for a decision\./i,
  /^(?:@\S+\s+)?この内部カード[（(]([^）)]+)[）)]を審査してください/u, // i18n-ignore: canonical server routed_card prompt
];

/** Detects a background internal card-review turn routed into Main chat so it can fold into a compact activity row. */
export function parseInternalCardReview(user: Pick<UserMessage, "text" | "injected"> | undefined): InternalCardReview | null {
  if (!user) return null;
  const candidate = (user.text || user.injected?.line || "").trim();
  if (!candidate) return null;
  for (const pattern of ROUTED_CARD_PATTERNS) {
    const match = pattern.exec(candidate);
    if (match?.[1]) return { source: match[1].trim() };
  }
  return null;
}

/** Any segment whose prompt is a routed internal card review, regardless of its turn state. Used by the nav rail so an
 *  internal automated turn never becomes a dead target once its row is folded into a group. */
export function isInternalCardReviewLine(line: ChatLine): boolean {
  return line.kind === "segment" && parseInternalCardReview(line.seg.user) !== null;
}

/** A settled, answerable card-review segment that is safe to aggregate into one completed count. It must not be the
 *  live turn, a segment a later turn continues, an unanswered turn still offered Retry (`emptyResponse`, which owns
 *  `retryEmpty`), or an interrupted/error-cut turn (`cut`, whose retry/error card must stay on its own row). Mirrors
 *  SegmentView's `turnDone = !live && !seg.turnContinues` plus the fail-visible guards the aggregation must not bury. */
export function completedInternalCardReview(line: ChatLine): InternalCardReview | null {
  if (line.kind !== "segment" || line.live || line.seg.turnContinues) return null;
  const seg = line.seg;
  if (seg.emptyResponse || seg.cut) return null;
  return parseInternalCardReview(seg.user);
}

/** Distinct card sources in first-seen order, for the aggregate bar's source summary. */
export function distinctReviewSources(reviews: readonly InternalCardReview[]): string[] {
  const sources: string[] = [];
  for (const review of reviews) {
    if (review.source && !sources.includes(review.source)) sources.push(review.source);
  }
  return sources;
}

function isErrorLine(line: ChatLine): boolean {
  if (line.kind === "apiError") return true;
  // A notice-form API error that foldAPIErrors did not convert yet.
  return line.kind === "notice" && parseAPIError(line.item.text ?? "") !== null;
}

/** Terminal Persona review/decision tool names that can complete a silent card review with no assistant text.
 *  Named without a `tools` suffix so the Core UI placement heuristic does not read the set as a registered UI list. */
export const REVIEW_CLOSURE_TOOL_BARE_NAMES = new Set(["interaction_answer", "supervision_finish", "task_review"]);

type ToolStep = Extract<ChatLine, { kind: "segment" }>["seg"]["steps"][number] & { kind: "tool" };

function terminalReviewTool(step: ToolStep): boolean {
  const bareName = readPersonaToolCall(step.use).bareName;
  return Boolean(bareName && REVIEW_CLOSURE_TOOL_BARE_NAMES.has(bareName));
}

/** A real terminal reply body: an assistant text item that is non-empty and not a folded narration /
 *  heartbeat-quiet line (turns.isAnswerText). System text can be promoted to `answer` by the segment scan but is
 *  never the agent's own reply. */
function isRealAnswer(item: Item | undefined): item is Item {
  if (!item || item.role !== "assistant" || item.kind !== "text" || !item.text?.trim()) return false;
  return !item.narration && !item.codex_heartbeat_quiet;
}

/** Whether a terminal review-tool receipt explicitly records no disposition. The server's supervision_finish path
 *  for a call that matched no active hold returns a non-error `{"ok":true,"noop":true}` receipt (with no visibility
 *  field): it closes nothing, so it must neither count as positive closure nor exempt the turn from No-response/Retry. */
export function isNoopReviewReceipt(result: Item | undefined): boolean {
  return receiptOf(result)?.noop === true;
}

function seqOf(item: { seq?: number } | undefined): number {
  return typeof item?.seq === "number" ? item.seq : Number.NEGATIVE_INFINITY;
}

/**
 * Positive closure for a card review. A progress/narration text promoted to `answer` BEFORE unresolved terminal
 * tool(s) must not count. Closure is therefore:
 *  - a successful non-error terminal review-tool receipt that is not an explicit no-op; or
 *  - a real (non-narration assistant text) final reply whose sequence is strictly after the GLOBAL maximum sequence
 *    of ALL unresolved terminal tools (failed, missing receipt, or explicit no-op), which also covers out-of-order
 *    parallel receipts.
 * With no terminal tool at all, any real answer closes the turn (normal text reply).
 */
function reviewHasClosure(line: Extract<ChatLine, { kind: "segment" }>): boolean {
  const seg = line.seg;
  const answer = seg.answer;
  const terminalSteps = seg.steps.filter((s): s is ToolStep => s.kind === "tool" && terminalReviewTool(s));
  if (terminalSteps.length === 0) return isRealAnswer(answer);

  if (terminalSteps.some((s) => Boolean(s.result) && s.result!.is_error !== true && !isNoopReviewReceipt(s.result))) return true;

  // Every terminal tool is unresolved (error or missing receipt). Take the global max over all their use/result seqs.
  const globalEndSeq = Math.max(...terminalSteps.flatMap((s) => [seqOf(s.use), seqOf(s.result)]));
  return isRealAnswer(answer) && seqOf(answer) > globalEndSeq;
}

/**
 * Ids of card-review segments that must NOT be counted as clean completed reviews, computed on the error-aware
 * projection BEFORE the display layer clears `emptyResponse`. A review is eligible only with positive closure: a real
 * answer body or a successful terminal review-tool receipt. This single root rule covers every state that suppresses
 * the `emptyResponse` marker (stale, needs_you, pending interactions, stateUnknown, compactingTail, idle without a
 * receipt), plus live/continuing/empty/cut segments and error cards/notices adjacent to the turn. The host passes
 * these as `blockedReviewIds` because later projections strip the `emptyResponse` marker.
 */
export function collectBlockedReviewIds(lines: readonly ChatLine[]): Set<string> {
  const blocked = new Set<string>();
  lines.forEach((line, index) => {
    if (line.kind !== "segment" || !parseInternalCardReview(line.seg.user)) return;
    if (completedInternalCardReview(line) === null) { blocked.add(line.id); return; }
    if (!reviewHasClosure(line)) { blocked.add(line.id); return; }
    for (let j = index + 1; j < lines.length; j++) {
      const next = lines[j]!;
      if (next.kind === "segment") break; // reached the next turn
      if (isErrorLine(next)) { blocked.add(line.id); break; }
    }
  });
  return blocked;
}
